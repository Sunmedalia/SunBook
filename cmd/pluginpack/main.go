// Command pluginpack builds and packages SunBook's native Go plugins into
// runnable local directories or reproducible multi-platform ZIP bundles with
// a Schema v2 catalog (index-v2.json).
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"sunbook/internal/plugin"
)

const (
	defaultRepository = "https://github.com/Sunmedalia/SunBook-plugins"
	defaultAuthor     = "Sunmedalia"
)

var deterministicZipTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

type targetPlatform struct {
	GOOS   string
	GOARCH string
}

func (t targetPlatform) Key() string { return t.GOOS + "/" + t.GOARCH }

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pluginpack:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: pluginpack <build|package|merge-catalog|verify-catalog> [flags]")
	}
	switch args[0] {
	case "build":
		return runBuild(args[1:])
	case "package":
		return runPackage(args[1:])
	case "merge-catalog":
		return runMergeCatalog(args[1:])
	case "verify-catalog":
		return runVerifyCatalog(args[1:])
	default:
		return fmt.Errorf("unknown subcommand %q; expected build, package, merge-catalog, or verify-catalog", args[0])
	}
}

func runBuild(args []string) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	pluginsDir := fs.String("plugins-dir", "plugins", "directory containing native Go plugin packages")
	outputDir := fs.String("output", filepath.Join("dist", "plugins"), "output directory for runnable plugin bundles")
	onlyPlugin := fs.String("plugin", "", "optional single plugin ID to build")
	targetOS := fs.String("os", runtime.GOOS, "target GOOS")
	targetArch := fs.String("arch", runtime.GOARCH, "target GOARCH")
	darwinCGo := fs.Bool("darwin-cgo", runtime.GOOS == "darwin", "enable CGo for system-monitor when building darwin targets on macOS")
	if err := fs.Parse(args); err != nil {
		return err
	}

	absPlugins, err := filepath.Abs(*pluginsDir)
	if err != nil {
		return err
	}
	absOutput, err := filepath.Abs(*outputDir)
	if err != nil {
		return err
	}
	ids, err := discoverPluginIDs(absPlugins, *onlyPlugin)
	if err != nil {
		return err
	}
	target := targetPlatform{GOOS: *targetOS, GOARCH: *targetArch}
	for _, id := range ids {
		dest := filepath.Join(absOutput, id)
		if err := buildPluginBundle(absPlugins, id, target, *darwinCGo, dest); err != nil {
			return fmt.Errorf("build %s (%s): %w", id, target.Key(), err)
		}
		fmt.Printf("Built %s (%s) -> %s\n", id, target.Key(), dest)
	}
	return nil
}

func runPackage(args []string) error {
	fs := flag.NewFlagSet("package", flag.ContinueOnError)
	pluginsDir := fs.String("plugins-dir", "plugins", "directory containing native Go plugin packages")
	outputDir := fs.String("output", filepath.Join("dist", "marketplace"), "output directory for ZIPs, index-v2.json, and SHA256SUMS")
	onlyPlugin := fs.String("plugin", "", "optional single plugin ID to package")
	targetsRaw := fs.String("targets", "darwin/arm64,darwin/amd64,linux/arm64,linux/amd64,windows/amd64,windows/arm64", "comma-separated GOOS/GOARCH targets")
	baseURL := fs.String("base-url", defaultRepository+"/releases/download/plugins-v2.0.0", "base HTTPS GitHub URL where ZIP archives will be hosted")
	repository := fs.String("repository", defaultRepository, "source repository HTTPS URL")
	author := fs.String("author", defaultAuthor, "catalog plugin author")
	darwinCGo := fs.Bool("darwin-cgo", runtime.GOOS == "darwin", "enable CGo for system-monitor when building darwin targets on a macOS host (required for native Mach per-core CPU metrics)")
	allowDarwinNoCGo := fs.Bool("allow-darwin-nocgo", false, "explicitly allow packaging darwin system-monitor without Mach CGo (degrades CPU to load-average estimate)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	targets, err := parseTargets(*targetsRaw)
	if err != nil {
		return err
	}
	absPlugins, err := filepath.Abs(*pluginsDir)
	if err != nil {
		return err
	}
	absOutput, err := filepath.Abs(*outputDir)
	if err != nil {
		return err
	}
	ids, err := discoverPluginIDs(absPlugins, *onlyPlugin)
	if err != nil {
		return err
	}
	if err := validateDarwinCGoPolicy(ids, targets, *darwinCGo, *allowDarwinNoCGo); err != nil {
		return err
	}

	packagesDir := filepath.Join(absOutput, "packages")
	if err := os.MkdirAll(packagesDir, 0755); err != nil {
		return err
	}

	stageRoot, err := os.MkdirTemp("", "sunbook-pluginpack-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageRoot)

	trimmedBaseURL := strings.TrimRight(*baseURL, "/")
	var storeEntries []plugin.StorePlugin
	var checksumLines []string

	for _, id := range ids {
		manifest, err := readRawManifest(filepath.Join(absPlugins, id, "plugin.json"))
		if err != nil {
			return fmt.Errorf("read %s manifest: %w", id, err)
		}
		if manifest.IsDeclarative() {
			bundleDir := filepath.Join(stageRoot, "universal", id)
			if err := buildPluginBundle(absPlugins, id, targets[0], *darwinCGo, bundleDir); err != nil {
				return fmt.Errorf("build %s (declarative): %w", id, err)
			}
			zipName := fmt.Sprintf("%s-%s.zip", manifest.ID, manifest.Version)
			zipPath := filepath.Join(packagesDir, zipName)
			sha, err := writeDeterministicZip(bundleDir, manifest.ID, zipPath)
			if err != nil {
				return fmt.Errorf("zip %s: %w", zipName, err)
			}
			checksumLines = append(checksumLines, fmt.Sprintf("%s  packages/%s", sha, zipName))
			fmt.Printf("Packaged %s (universal declarative) sha256=%s\n", zipName, sha[:12])
			storeEntries = append(storeEntries, plugin.StorePlugin{
				ID:          manifest.ID,
				Name:        manifest.Name,
				Version:     manifest.Version,
				Description: manifest.Description,
				Author:      *author,
				Repository:  *repository,
				Runtime:     "Declarative LSP (uses system language server)",
				URL:         trimmedBaseURL + "/" + zipName,
				SHA256:      sha,
			})
			continue
		}
		platforms := make(map[string]plugin.StoreArtifact, len(targets))
		for _, target := range targets {
			bundleDir := filepath.Join(stageRoot, target.GOOS+"-"+target.GOARCH, id)
			if err := buildPluginBundle(absPlugins, id, target, *darwinCGo, bundleDir); err != nil {
				return fmt.Errorf("build %s (%s): %w", id, target.Key(), err)
			}
			zipName := fmt.Sprintf("%s-%s-%s-%s.zip", manifest.ID, manifest.Version, target.GOOS, target.GOARCH)
			zipPath := filepath.Join(packagesDir, zipName)
			sha, err := writeDeterministicZip(bundleDir, manifest.ID, zipPath)
			if err != nil {
				return fmt.Errorf("zip %s: %w", zipName, err)
			}
			platforms[target.Key()] = plugin.StoreArtifact{
				URL:     trimmedBaseURL + "/" + zipName,
				SHA256:  sha,
				Runtime: fmt.Sprintf("Native Go (%s)", target.Key()),
			}
			checksumLines = append(checksumLines, fmt.Sprintf("%s  packages/%s", sha, zipName))
			fmt.Printf("Packaged %s (%s) sha256=%s\n", zipName, target.Key(), sha[:12])
		}
		storeEntries = append(storeEntries, plugin.StorePlugin{
			ID:          manifest.ID,
			Name:        manifest.Name,
			Version:     manifest.Version,
			Description: manifest.Description,
			Author:      *author,
			Repository:  *repository,
			Runtime:     "Native Go binary (zero external runtime)",
			Platforms:   platforms,
		})
	}

	catalog := plugin.Catalog{
		SchemaVersion: 2,
		Plugins:       storeEntries,
	}
	if err := writeCatalogFile(filepath.Join(absOutput, "index-v2.json"), catalog); err != nil {
		return err
	}
	sort.Strings(checksumLines)
	if err := os.WriteFile(filepath.Join(absOutput, "SHA256SUMS"), []byte(strings.Join(checksumLines, "\n")+"\n"), 0644); err != nil {
		return err
	}
	return nil
}

func runMergeCatalog(args []string) error {
	fs := flag.NewFlagSet("merge-catalog", flag.ContinueOnError)
	inputsRaw := fs.String("inputs", "", "comma-separated index-v2.json files to merge")
	outputPath := fs.String("output", "", "output merged index-v2.json path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*inputsRaw) == "" || strings.TrimSpace(*outputPath) == "" {
		return errors.New("merge-catalog requires --inputs and --output")
	}

	mergedByID := make(map[string]plugin.StorePlugin)
	for _, rawPath := range strings.Split(*inputsRaw, ",") {
		p := strings.TrimSpace(rawPath)
		if p == "" {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var cat plugin.Catalog
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cat); err != nil {
			return fmt.Errorf("parse %s: %w", p, err)
		}
		if cat.SchemaVersion != 2 {
			return fmt.Errorf("%s: expected schemaVersion 2, got %d", p, cat.SchemaVersion)
		}
		for _, item := range cat.Plugins {
			existing, ok := mergedByID[item.ID]
			if !ok {
				copied := item
				if len(item.Platforms) > 0 {
					copied.Platforms = make(map[string]plugin.StoreArtifact, len(item.Platforms))
					for k, v := range item.Platforms {
						copied.Platforms[k] = v
					}
				} else {
					copied.Platforms = nil
				}
				mergedByID[item.ID] = copied
				continue
			}
			if existing.Version != item.Version || existing.Name != item.Name {
				return fmt.Errorf("conflicting metadata for plugin %s (%s vs %s)", item.ID, existing.Version, item.Version)
			}
			if item.URL != "" || item.SHA256 != "" {
				if (existing.URL != "" || existing.SHA256 != "") && (existing.URL != item.URL || existing.SHA256 != item.SHA256) {
					return fmt.Errorf("conflicting universal artifact for %s", item.ID)
				}
				existing.URL = item.URL
				existing.SHA256 = item.SHA256
			}
			if len(item.Platforms) > 0 && existing.Platforms == nil {
				existing.Platforms = make(map[string]plugin.StoreArtifact, len(item.Platforms))
			}
			for k, v := range item.Platforms {
				if prev, dup := existing.Platforms[k]; dup && prev != v {
					return fmt.Errorf("conflicting artifact for %s (%s)", item.ID, k)
				}
				existing.Platforms[k] = v
			}
			mergedByID[item.ID] = existing
		}
	}

	ids := make([]string, 0, len(mergedByID))
	for id := range mergedByID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	outPlugins := make([]plugin.StorePlugin, 0, len(ids))
	for _, id := range ids {
		outPlugins = append(outPlugins, mergedByID[id])
	}
	return writeCatalogFile(*outputPath, plugin.Catalog{SchemaVersion: 2, Plugins: outPlugins})
}

func runVerifyCatalog(args []string) error {
	fs := flag.NewFlagSet("verify-catalog", flag.ContinueOnError)
	catalogPath := fs.String("catalog", filepath.Join("dist", "marketplace", "index-v2.json"), "path to Schema v2 index-v2.json")
	packagesDir := fs.String("packages-dir", filepath.Join("dist", "marketplace", "packages"), "directory containing packaged ZIP archives")
	checksumsPath := fs.String("checksums", "", "optional path to SHA256SUMS to verify against catalog and packages")
	requirePlatformsRaw := fs.String("require-platforms", "", "optional comma-separated GOOS/GOARCH platforms required on every native plugin")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var requiredPlatforms []targetPlatform
	if strings.TrimSpace(*requirePlatformsRaw) != "" {
		var err error
		requiredPlatforms, err = parseTargets(*requirePlatformsRaw)
		if err != nil {
			return err
		}
	}

	raw, err := os.ReadFile(*catalogPath)
	if err != nil {
		return fmt.Errorf("read catalog: %w", err)
	}
	var cat plugin.Catalog
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cat); err != nil {
		return fmt.Errorf("parse catalog: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("catalog must contain a single JSON object")
	}
	if cat.SchemaVersion != 2 {
		return fmt.Errorf("expected schemaVersion 2, got %d", cat.SchemaVersion)
	}
	if len(cat.Plugins) == 0 {
		return errors.New("catalog contains no plugins")
	}

	expectedChecksums := make(map[string]string)
	seenPluginIDs := make(map[string]bool, len(cat.Plugins))
	for _, p := range cat.Plugins {
		if p.ID == "" || seenPluginIDs[p.ID] {
			return fmt.Errorf("invalid or duplicate plugin id %q", p.ID)
		}
		seenPluginIDs[p.ID] = true

		if len(p.Platforms) == 0 {
			if p.URL == "" || p.SHA256 == "" {
				return fmt.Errorf("plugin %s missing universal url/sha256", p.ID)
			}
			zipName, err := verifyCatalogArchive(*packagesDir, p, "", plugin.StoreArtifact{URL: p.URL, SHA256: p.SHA256})
			if err != nil {
				return err
			}
			expectedChecksums["packages/"+zipName] = strings.ToLower(p.SHA256)
			continue
		}

		for _, req := range requiredPlatforms {
			if _, ok := p.Platforms[req.Key()]; !ok {
				return fmt.Errorf("plugin %s missing required platform %s", p.ID, req.Key())
			}
		}
		platKeys := make([]string, 0, len(p.Platforms))
		for k := range p.Platforms {
			platKeys = append(platKeys, k)
		}
		sort.Strings(platKeys)
		for _, plat := range platKeys {
			art := p.Platforms[plat]
			zipName, err := verifyCatalogArchive(*packagesDir, p, plat, art)
			if err != nil {
				return err
			}
			expectedChecksums["packages/"+zipName] = strings.ToLower(art.SHA256)
		}
	}

	if strings.TrimSpace(*checksumsPath) != "" {
		if err := verifyChecksumsFile(*checksumsPath, expectedChecksums); err != nil {
			return err
		}
	}
	fmt.Printf("Verified catalog %s: %d plugins, %d archives OK\n", *catalogPath, len(cat.Plugins), len(expectedChecksums))
	return nil
}

func verifyCatalogArchive(packagesDir string, p plugin.StorePlugin, platformKey string, art plugin.StoreArtifact) (string, error) {
	parsedURL, err := url.Parse(art.URL)
	if err != nil || parsedURL.Scheme != "https" || parsedURL.Path == "" {
		return "", fmt.Errorf("plugin %s (%s): invalid artifact URL %q", p.ID, platformKey, art.URL)
	}
	zipName := path.Base(parsedURL.Path)
	zipPath := filepath.Join(packagesDir, zipName)
	rawZip, err := os.ReadFile(zipPath)
	if err != nil {
		return "", fmt.Errorf("plugin %s (%s): read archive %s: %w", p.ID, platformKey, zipName, err)
	}
	sum := sha256.Sum256(rawZip)
	gotSHA := hex.EncodeToString(sum[:])
	if !strings.EqualFold(gotSHA, art.SHA256) {
		return "", fmt.Errorf("plugin %s (%s): SHA-256 mismatch for %s (got %s, catalog has %s)", p.ID, platformKey, zipName, gotSHA, art.SHA256)
	}

	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		return "", fmt.Errorf("plugin %s (%s): open zip %s: %w", p.ID, platformKey, zipName, err)
	}
	manifestEntryName := p.ID + "/plugin.json"
	wantBin := ""
	isWindows := strings.HasPrefix(platformKey, "windows/")
	if platformKey != "" {
		wantBin = p.ID + "/" + p.ID
		if isWindows {
			wantBin += ".exe"
		}
	}

	var (
		foundManifest bool
		manifest      plugin.Manifest
		foundBin      bool
	)
	for _, f := range zr.File {
		switch f.Name {
		case manifestEntryName:
			rc, err := f.Open()
			if err != nil {
				return "", fmt.Errorf("plugin %s (%s): open manifest in %s: %w", p.ID, platformKey, zipName, err)
			}
			data, rErr := io.ReadAll(rc)
			_ = rc.Close()
			if rErr != nil {
				return "", fmt.Errorf("plugin %s (%s): read manifest in %s: %w", p.ID, platformKey, zipName, rErr)
			}
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&manifest); err != nil {
				return "", fmt.Errorf("plugin %s (%s): invalid manifest in %s: %w", p.ID, platformKey, zipName, err)
			}
			foundManifest = true
		case wantBin:
			if wantBin == "" {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return "", fmt.Errorf("plugin %s (%s): open binary in %s: %w", p.ID, platformKey, zipName, err)
			}
			var magic [2]byte
			_, rErr := io.ReadFull(rc, magic[:])
			_ = rc.Close()
			if rErr != nil {
				return "", fmt.Errorf("plugin %s (%s): binary %s too small in %s: %w", p.ID, platformKey, wantBin, zipName, rErr)
			}
			if isWindows {
				if magic[0] != 'M' || magic[1] != 'Z' {
					return "", fmt.Errorf("plugin %s (%s): %s missing Windows PE MZ header", p.ID, platformKey, wantBin)
				}
			} else if f.Mode().Perm()&0111 == 0 {
				return "", fmt.Errorf("plugin %s (%s): %s missing executable bit in %s", p.ID, platformKey, wantBin, zipName)
			}
			foundBin = true
		}
	}
	if !foundManifest {
		return "", fmt.Errorf("plugin %s (%s): %s missing %s", p.ID, platformKey, zipName, manifestEntryName)
	}
	if manifest.ID != p.ID || manifest.Version != p.Version || manifest.Name != p.Name {
		return "", fmt.Errorf("plugin %s (%s): %s manifest identity/version mismatch (archive id=%q name=%q version=%q vs catalog id=%q name=%q version=%q)",
			p.ID, platformKey, zipName, manifest.ID, manifest.Name, manifest.Version, p.ID, p.Name, p.Version)
	}
	if platformKey == "" && !manifest.IsDeclarative() {
		return "", fmt.Errorf("plugin %s: universal archive %s must be declarative", p.ID, zipName)
	}
	if wantBin != "" && !foundBin {
		return "", fmt.Errorf("plugin %s (%s): %s missing expected binary %s", p.ID, platformKey, zipName, wantBin)
	}
	return zipName, nil
}

func verifyChecksumsFile(checksumsPath string, expected map[string]string) error {
	raw, err := os.ReadFile(checksumsPath)
	if err != nil {
		return fmt.Errorf("read checksums %s: %w", checksumsPath, err)
	}
	seen := make(map[string]string, len(expected))
	for i, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		parts := strings.Fields(trimmed)
		if len(parts) != 2 {
			return fmt.Errorf("%s:%d: malformed checksum line %q", checksumsPath, i+1, line)
		}
		sum, rel := strings.ToLower(parts[0]), parts[1]
		if prev, dup := seen[rel]; dup {
			return fmt.Errorf("%s:%d: duplicate checksum entry for %s (prev=%s, cur=%s)", checksumsPath, i+1, rel, prev, sum)
		}
		seen[rel] = sum
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("%s: entry count mismatch (got %d, catalog references %d archives)", checksumsPath, len(seen), len(expected))
	}
	for rel, wantSum := range expected {
		gotSum, ok := seen[rel]
		if !ok {
			return fmt.Errorf("%s: missing checksum entry for %s", checksumsPath, rel)
		}
		if gotSum != wantSum {
			return fmt.Errorf("%s: checksum mismatch for %s (got %s, catalog has %s)", checksumsPath, rel, gotSum, wantSum)
		}
	}
	return nil
}

func writeCatalogFile(dest string, cat plugin.Catalog) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cat); err != nil {
		return err
	}
	return os.WriteFile(dest, buf.Bytes(), 0644)
}

func validateDarwinCGoPolicy(ids []string, targets []targetPlatform, darwinCGo, allowDarwinNoCGo bool) error {
	hasSystemMonitor := false
	for _, id := range ids {
		if id == "system-monitor" {
			hasSystemMonitor = true
			break
		}
	}
	hasDarwin := false
	for _, t := range targets {
		if t.GOOS == "darwin" {
			hasDarwin = true
			break
		}
	}
	if !hasSystemMonitor || !hasDarwin {
		return nil
	}
	if darwinCGo {
		if runtime.GOOS != "darwin" {
			return errors.New("--darwin-cgo requires a macOS host to build darwin system-monitor with Mach per-core metrics; use .github/workflows/plugins-release.yml or package linux targets separately")
		}
		return nil
	}
	if !allowDarwinNoCGo {
		return errors.New("refusing to package darwin system-monitor without Mach CGo (would degrade CPU to load-average estimate); run on macOS with --darwin-cgo, use .github/workflows/plugins-release.yml, or pass --allow-darwin-nocgo for non-release cross-compilation")
	}
	return nil
}

func parseTargets(raw string) ([]targetPlatform, error) {
	var out []targetPlatform
	seen := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		goos, goarch, ok := strings.Cut(part, "/")
		if !ok || goos == "" || goarch == "" {
			return nil, fmt.Errorf("invalid target %q; expected GOOS/GOARCH", part)
		}
		key := goos + "/" + goarch
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, targetPlatform{GOOS: goos, GOARCH: goarch})
	}
	if len(out) == 0 {
		return nil, errors.New("no valid build targets specified")
	}
	return out, nil
}

func discoverPluginIDs(pluginsDir, only string) ([]string, error) {
	entries, err := os.ReadDir(pluginsDir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if only != "" && e.Name() != only {
			continue
		}
		if _, err := os.Stat(filepath.Join(pluginsDir, e.Name(), "plugin.json")); err == nil {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		if only != "" {
			return nil, fmt.Errorf("plugin %q not found in %s", only, pluginsDir)
		}
		return nil, fmt.Errorf("no plugins with plugin.json found in %s", pluginsDir)
	}
	return ids, nil
}

func readRawManifest(manifestPath string) (plugin.Manifest, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return plugin.Manifest{}, err
	}
	var m plugin.Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return plugin.Manifest{}, err
	}
	return m, nil
}

func buildPluginBundle(pluginsDir, id string, target targetPlatform, darwinCGo bool, destDir string) error {
	srcDir := filepath.Join(pluginsDir, id)
	manifest, err := readRawManifest(filepath.Join(srcDir, "plugin.json"))
	if err != nil {
		return err
	}
	if manifest.ID != id {
		return fmt.Errorf("manifest id %q does not match directory %q", manifest.ID, id)
	}
	if err := os.RemoveAll(destDir); err != nil {
		return err
	}
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return err
	}

	if !manifest.IsDeclarative() {
		binName := id
		if target.GOOS == "windows" {
			binName += ".exe"
		}
		binOut := filepath.Join(destDir, binName)

		useCGo := darwinCGo && id == "system-monitor" && target.GOOS == "darwin" && runtime.GOOS == "darwin"
		env := filteredEnv(os.Environ(), "GOOS", "GOARCH", "CGO_ENABLED", "CGO_CFLAGS", "CGO_LDFLAGS")
		env = append(env, "GOOS="+target.GOOS, "GOARCH="+target.GOARCH)
		if useCGo {
			env = append(env, "CGO_ENABLED=1")
			clangArch := "arm64"
			if target.GOARCH == "amd64" {
				clangArch = "x86_64"
			}
			env = append(env, "CGO_CFLAGS=-arch "+clangArch, "CGO_LDFLAGS=-arch "+clangArch)
		} else {
			env = append(env, "CGO_ENABLED=0")
		}

		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", binOut, "./"+id)
		cmd.Dir = pluginsDir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go build failed: %w\n%s", err, string(out))
		}
		if err := os.Chmod(binOut, 0755); err != nil {
			return err
		}
	}

	for _, name := range []string{"plugin.json", "README.md", "CHANGELOG.md"} {
		srcFile := filepath.Join(srcDir, name)
		data, err := os.ReadFile(srcFile)
		if os.IsNotExist(err) && name != "plugin.json" {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(destDir, name), data, 0644); err != nil {
			return err
		}
	}

	// Verify the built bundle passes SunBook's exact manifest & package fingerprint rules.
	if _, err := plugin.ReadManifest(destDir); err != nil {
		return fmt.Errorf("bundle manifest validation failed: %w", err)
	}
	return nil
}

func filteredEnv(base []string, drop ...string) []string {
	dropSet := make(map[string]bool, len(drop))
	for _, k := range drop {
		dropSet[k] = true
	}
	out := make([]string, 0, len(base))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !dropSet[k] {
			out = append(out, kv)
		}
	}
	return out
}

func writeDeterministicZip(bundleDir, pluginID, zipPath string) (string, error) {
	var files []string
	err := filepath.WalkDir(bundleDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed in plugin packages: %s", p)
		}
		if d.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("special file not allowed: %s", p)
		}
		rel, err := filepath.Rel(bundleDir, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, rel := range files {
		full := filepath.Join(bundleDir, filepath.FromSlash(rel))
		info, err := os.Stat(full)
		if err != nil {
			_ = zw.Close()
			return "", err
		}
		data, err := os.ReadFile(full)
		if err != nil {
			_ = zw.Close()
			return "", err
		}
		hdr := &zip.FileHeader{
			Name:     path.Join(pluginID, rel),
			Method:   zip.Deflate,
			Modified: deterministicZipTime,
		}
		mode := os.FileMode(0644)
		if info.Mode().Perm()&0111 != 0 || rel == pluginID || rel == pluginID+".exe" {
			mode = 0755
		}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			return "", err
		}
		if _, err := io.Copy(w, bytes.NewReader(data)); err != nil {
			_ = zw.Close()
			return "", err
		}
	}
	if err := zw.Close(); err != nil {
		return "", err
	}

	rawZip := buf.Bytes()
	sum := sha256.Sum256(rawZip)
	if err := os.WriteFile(zipPath, rawZip, 0644); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}
