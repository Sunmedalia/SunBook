package toolmgr

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sunbook/internal/toolpath"
)

const (
	ghProxyPrefix       = "https://gh-proxy.com/"
	defaultGitHubAPI    = "https://api.github.com"
	maxArchiveBytes     = 128 * 1024 * 1024 // 128 MiB
	maxExtractedFile    = 128 * 1024 * 1024
	maxExtractedEntries = 2048
)

// ProgressEvent streams installation status updates to the UI or RPC client.
type ProgressEvent struct {
	ToolID  string `json:"toolID"`
	Stage   string `json:"stage"` // "prepare" | "download" | "install" | "verify" | "done" | "error"
	Message string `json:"message"`
}

// InstalledMeta is persisted in <toolsDir>/packages/<id>/meta.json.
type InstalledMeta struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Strategy    StrategyKind      `json:"strategy"`
	Version     string            `json:"version,omitempty"`
	ReleaseID   string            `json:"releaseID,omitempty"`
	InstalledAt time.Time         `json:"installedAt"`
	Binaries    []string          `json:"binaries"`
	RelBinaries map[string]string `json:"relBinaries,omitempty"`
}

// ToolInfo combines a catalog Recipe with its local installation state and
// runtime readiness for the Tools Manager UI and RPC layer.
type ToolInfo struct {
	Recipe            Recipe         `json:"recipe"`
	Installed         bool           `json:"installed"`
	Meta              *InstalledMeta `json:"meta,omitempty"`
	AvailableStrategy StrategyKind   `json:"availableStrategy,omitempty"`
	UnavailableReason string         `json:"unavailableReason,omitempty"`
}

// Manager installs, lists, and uninstalls isolated tools under ToolsDir.
type Manager struct {
	ToolsDir      string
	Resolver      *toolpath.Resolver
	UseGHProxy    bool
	Recipes       []Recipe
	HTTPClient    *http.Client
	GitHubAPIBase string
	GOOS          string
	GOARCH        string

	// Optional test seams for injecting failures during activation.
	linkBinaryFn func(target, linkPath string) error
	writeMetaFn  func(path string, data []byte, perm os.FileMode) error
}

// NewManager constructs a Manager for toolsDir with the given resolver and recipes.
func NewManager(toolsDir string, resolver *toolpath.Resolver, recipes []Recipe, useGHProxy bool) *Manager {
	if resolver == nil {
		resolver = toolpath.NewResolver(toolpath.ResolverConfig{DisableSystemProbe: true})
	}
	return &Manager{
		ToolsDir:      toolsDir,
		Resolver:      resolver,
		UseGHProxy:    useGHProxy,
		Recipes:       recipes,
		GitHubAPIBase: defaultGitHubAPI,
		GOOS:          runtime.GOOS,
		GOARCH:        runtime.GOARCH,
	}
}

// BinDir returns <ToolsDir>/bin, which is wired into Tier 5 of toolpath.Resolver.
func (m *Manager) BinDir() string {
	if strings.TrimSpace(m.ToolsDir) == "" {
		return ""
	}
	return filepath.Join(m.ToolsDir, "bin")
}

func (m *Manager) packagesDir() string { return filepath.Join(m.ToolsDir, "packages") }
func (m *Manager) locksDir() string    { return filepath.Join(m.ToolsDir, ".locks") }

func (m *Manager) platformKey() string {
	goos := m.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := m.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return goos + "/" + goarch
}

func (m *Manager) httpClient() *http.Client {
	if m.HTTPClient != nil {
		return m.HTTPClient
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (m *Manager) findRecipe(id string) (Recipe, bool) {
	for _, r := range m.Recipes {
		if r.ID == id {
			return r, true
		}
	}
	return Recipe{}, false
}

// ListInstalled reads metadata for all currently installed managed packages.
func (m *Manager) ListInstalled() (map[string]InstalledMeta, error) {
	out := make(map[string]InstalledMeta)
	if strings.TrimSpace(m.ToolsDir) == "" {
		return out, nil
	}
	entries, err := os.ReadDir(m.packagesDir())
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		metaPath := filepath.Join(m.packagesDir(), ent.Name(), "meta.json")
		data, err := os.ReadFile(metaPath)
		if err != nil {
			continue
		}
		var meta InstalledMeta
		if json.Unmarshal(data, &meta) == nil && meta.ID != "" {
			out[meta.ID] = meta
		}
	}
	return out, nil
}

// ListTools returns the full status list of active catalog recipes.
func (m *Manager) ListTools() []ToolInfo {
	installed, _ := m.ListInstalled()
	out := make([]ToolInfo, 0, len(m.Recipes))
	for _, r := range m.Recipes {
		info := ToolInfo{Recipe: r}
		if meta, ok := installed[r.ID]; ok {
			cp := meta
			info.Installed = true
			info.Meta = &cp
		}
		if st, _, err := m.pickStrategy(r); err == nil {
			info.AvailableStrategy = st.Kind
		} else {
			info.UnavailableReason = err.Error()
		}
		out = append(out, info)
	}
	return out
}

func (m *Manager) pickStrategy(r Recipe) (Strategy, toolpath.Resolution, error) {
	var reasons []string
	overrides := m.Resolver.Config().ToolOverrides
	for _, st := range r.Strategies {
		switch st.Kind {
		case StrategyUVVenv:
			res, err := m.Resolver.Resolve(toolpath.ResolveRequest{
				ToolID:  "uv",
				Primary: toolpath.Candidate{Command: "uv"},
			})
			if err == nil {
				return st, res, nil
			}
			reasons = append(reasons, "uv")
		case StrategyPythonVenv:
			pyToolID := "python3"
			if strings.TrimSpace(overrides["python3"]) == "" && strings.TrimSpace(overrides["python"]) != "" {
				pyToolID = "python"
			}
			res, err := m.Resolver.Resolve(toolpath.ResolveRequest{
				ToolID:    pyToolID,
				Primary:   toolpath.Candidate{Command: "python3"},
				Fallbacks: []toolpath.Candidate{{Command: "python"}},
			})
			if err == nil {
				return st, res, nil
			}
			reasons = append(reasons, "python3")
		case StrategyNPMPrefix:
			res, err := m.Resolver.Resolve(toolpath.ResolveRequest{
				ToolID:  "npm",
				Primary: toolpath.Candidate{Command: "npm"},
			})
			if err == nil {
				return st, res, nil
			}
			reasons = append(reasons, "npm")
		case StrategyGoInstall:
			res, err := m.Resolver.Resolve(toolpath.ResolveRequest{
				ToolID:  "go",
				Primary: toolpath.Candidate{Command: "go"},
			})
			if err == nil {
				return st, res, nil
			}
			reasons = append(reasons, "go")
		case StrategyGitHubRelease:
			plat := m.platformKey()
			if strings.TrimSpace(st.AssetPatterns[plat]) != "" {
				return st, toolpath.Resolution{}, nil
			}
			reasons = append(reasons, "no prebuilt release for "+plat)
		}
	}
	if len(reasons) == 0 {
		return Strategy{}, toolpath.Resolution{}, errors.New("no install strategy configured")
	}
	return Strategy{}, toolpath.Resolution{}, fmt.Errorf("requires %s", strings.Join(reasons, " or "))
}

// Install installs recipe id into an isolated staging directory, verifies all
// declared binaries, atomically activates the package, and symlinks binaries
// into <ToolsDir>/bin.
func (m *Manager) Install(ctx context.Context, id string, onProgress func(ProgressEvent)) (InstalledMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	emit := func(stage, msg string) {
		if onProgress != nil {
			onProgress(ProgressEvent{ToolID: id, Stage: stage, Message: msg})
		}
	}
	if err := ctx.Err(); err != nil {
		emit("error", err.Error())
		return InstalledMeta{}, err
	}
	if strings.TrimSpace(m.ToolsDir) == "" {
		return InstalledMeta{}, errors.New("tools directory is not configured")
	}
	recipe, ok := m.findRecipe(id)
	if !ok {
		return InstalledMeta{}, fmt.Errorf("unknown tool recipe %q", id)
	}
	if recipe.Disabled {
		return InstalledMeta{}, fmt.Errorf("tool recipe %q is disabled in configuration", id)
	}

	unlock, err := m.acquireLock(id)
	if err != nil {
		return InstalledMeta{}, err
	}
	defer unlock()

	if err := ctx.Err(); err != nil {
		emit("error", err.Error())
		return InstalledMeta{}, err
	}

	strategy, runtimeRes, err := m.pickStrategy(recipe)
	if err != nil {
		emit("error", err.Error())
		return InstalledMeta{}, fmt.Errorf("cannot install %s: %w", id, err)
	}

	if err := os.MkdirAll(m.packagesDir(), 0755); err != nil {
		return InstalledMeta{}, err
	}
	if err := os.MkdirAll(m.BinDir(), 0755); err != nil {
		return InstalledMeta{}, err
	}

	pkgDir := filepath.Join(m.packagesDir(), recipe.ID)
	metaPath := filepath.Join(pkgDir, "meta.json")
	var prevMeta InstalledMeta
	hadPrev := false
	if raw, readErr := os.ReadFile(metaPath); readErr == nil {
		if json.Unmarshal(raw, &prevMeta) == nil && prevMeta.ID != "" {
			hadPrev = true
		}
	}

	// Install directly into an immutable versioned release directory so tools
	// that embed absolute paths (such as Python venv entry-point shebangs)
	// never break after activation.
	releaseID := fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102T150405Z"), randomHex(6))
	releasesDir := filepath.Join(pkgDir, "releases")
	releaseDir := filepath.Join(releasesDir, releaseID)
	if err := os.MkdirAll(releaseDir, 0755); err != nil {
		return InstalledMeta{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(releaseDir)
			if !hadPrev {
				// Clean up empty skeleton dirs if this was a failed first install.
				_ = os.Remove(releasesDir)
				_ = os.Remove(pkgDir)
			}
		}
	}()

	emit("prepare", fmt.Sprintf("Installing %s via %s…", recipe.Name, strategy.Kind))
	if err := ctx.Err(); err != nil {
		emit("error", err.Error())
		return InstalledMeta{}, err
	}

	var installedVersion string
	switch strategy.Kind {
	case StrategyUVVenv:
		err = m.installUVVenv(ctx, releaseDir, runtimeRes, strategy.Packages, emit)
	case StrategyPythonVenv:
		err = m.installPythonVenv(ctx, releaseDir, runtimeRes, strategy.Packages, emit)
	case StrategyNPMPrefix:
		err = m.installNPMPrefix(ctx, releaseDir, runtimeRes, strategy.Packages, emit)
	case StrategyGoInstall:
		err = m.installGoInstall(ctx, releaseDir, runtimeRes, strategy.Packages[0], emit)
	case StrategyGitHubRelease:
		installedVersion, err = m.installGitHubRelease(ctx, releaseDir, recipe, strategy, emit)
	default:
		err = fmt.Errorf("unsupported strategy %q", strategy.Kind)
	}
	if err != nil {
		emit("error", err.Error())
		return InstalledMeta{}, err
	}
	if err := ctx.Err(); err != nil {
		emit("error", err.Error())
		return InstalledMeta{}, err
	}

	emit("verify", "Verifying installed binaries…")
	if err := ctx.Err(); err != nil {
		emit("error", err.Error())
		return InstalledMeta{}, err
	}
	relBins := make(map[string]string, len(recipe.Binaries))
	for _, binName := range recipe.Binaries {
		if err := ctx.Err(); err != nil {
			emit("error", err.Error())
			return InstalledMeta{}, err
		}
		rel, findErr := locateStagedBinary(releaseDir, binName)
		if findErr != nil {
			emit("error", findErr.Error())
			return InstalledMeta{}, findErr
		}
		relBins[binName] = rel
	}

	meta := InstalledMeta{
		ID:          recipe.ID,
		Name:        recipe.Name,
		Strategy:    strategy.Kind,
		Version:     installedVersion,
		ReleaseID:   releaseID,
		InstalledAt: time.Now().UTC(),
		Binaries:    append([]string(nil), recipe.Binaries...),
		RelBinaries: relBins,
	}
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return InstalledMeta{}, err
	}

	// Serialize bin/ mutations across recipes (always acquired AFTER the per-recipe
	// lock to maintain strict lock ordering) and preflight every target path before
	// modifying any symlink so user files and other recipes' binaries are never
	// overwritten or removed.
	unlockBin, err := m.acquireBinLock(ctx)
	if err != nil {
		emit("error", err.Error())
		return InstalledMeta{}, err
	}
	defer unlockBin()

	if err := ctx.Err(); err != nil {
		emit("error", err.Error())
		return InstalledMeta{}, err
	}

	type plannedLink struct {
		binName       string
		linkPath      string
		linkTarget    string
		hadOldSymlink bool
		oldTarget     string
	}
	planned := make([]plannedLink, 0, len(recipe.Binaries))
	seenBins := make(map[string]bool, len(recipe.Binaries))
	for _, binName := range recipe.Binaries {
		if seenBins[binName] {
			continue
		}
		seenBins[binName] = true
		linkPath := filepath.Join(m.BinDir(), binName)
		pl := plannedLink{
			binName:    binName,
			linkPath:   linkPath,
			linkTarget: filepath.Join("..", "packages", recipe.ID, "releases", releaseID, relBins[binName]),
		}
		st, statErr := os.Lstat(linkPath)
		if statErr == nil {
			if st.Mode()&os.ModeSymlink == 0 {
				err := fmt.Errorf("cannot link binary %q: %s already exists as a non-symlink file", binName, linkPath)
				emit("error", err.Error())
				return InstalledMeta{}, err
			}
			target, readErr := os.Readlink(linkPath)
			if readErr != nil {
				emit("error", readErr.Error())
				return InstalledMeta{}, fmt.Errorf("read existing symlink %s: %w", linkPath, readErr)
			}
			owner, owned := m.managedSymlinkOwner(target)
			if !owned {
				err := fmt.Errorf("cannot link binary %q: %s is an unmanaged symlink (%s)", binName, linkPath, target)
				emit("error", err.Error())
				return InstalledMeta{}, err
			}
			if owner != recipe.ID {
				err := fmt.Errorf("cannot link binary %q: %s is already managed by recipe %q", binName, linkPath, owner)
				emit("error", err.Error())
				return InstalledMeta{}, err
			}
			pl.hadOldSymlink = true
			pl.oldTarget = target
		} else if !os.IsNotExist(statErr) {
			emit("error", statErr.Error())
			return InstalledMeta{}, fmt.Errorf("inspect %s: %w", linkPath, statErr)
		}
		planned = append(planned, pl)
	}

	// Transactionally switch every bin/<name> symlink before committing meta.json.
	// If any link, cancellation, or metadata commit fails, restore all modified
	// symlinks so the previous version remains completely intact.
	linkFn := m.linkBinaryFn
	if linkFn == nil {
		linkFn = atomicSymlink
	}
	writeMetaFn := m.writeMetaFn
	if writeMetaFn == nil {
		writeMetaFn = writeFileAtomic
	}

	switched := make([]plannedLink, 0, len(planned))
	rollbackLinks := func() {
		for i := len(switched) - 1; i >= 0; i-- {
			sw := switched[i]
			if sw.hadOldSymlink {
				_ = atomicSymlink(sw.oldTarget, sw.linkPath)
			} else {
				_ = os.Remove(sw.linkPath)
			}
		}
	}

	for _, pl := range planned {
		if err := ctx.Err(); err != nil {
			rollbackLinks()
			emit("error", err.Error())
			return InstalledMeta{}, err
		}
		if err := linkFn(pl.linkTarget, pl.linkPath); err != nil {
			rollbackLinks()
			emit("error", fmt.Sprintf("link binary %s: %v", pl.binName, err))
			return InstalledMeta{}, fmt.Errorf("link binary %s: %w", pl.binName, err)
		}
		switched = append(switched, pl)
	}

	if err := ctx.Err(); err != nil {
		rollbackLinks()
		emit("error", err.Error())
		return InstalledMeta{}, err
	}

	if err := writeMetaFn(metaPath, append(metaBytes, '\n'), 0644); err != nil {
		rollbackLinks()
		emit("error", fmt.Sprintf("commit metadata: %v", err))
		return InstalledMeta{}, fmt.Errorf("commit metadata: %w", err)
	}
	committed = true

	// Best-effort cleanup of stale symlinks (when a recipe's binary set shrank)
	// and superseded release directories.
	if hadPrev {
		for _, oldBin := range prevMeta.Binaries {
			if seenBins[oldBin] {
				continue
			}
			p := filepath.Join(m.BinDir(), oldBin)
			if target, readErr := os.Readlink(p); readErr == nil {
				if owner, owned := m.managedSymlinkOwner(target); owned && owner == recipe.ID {
					_ = os.Remove(p)
				}
			}
		}
	}
	if entries, readErr := os.ReadDir(releasesDir); readErr == nil {
		for _, ent := range entries {
			if ent.Name() != releaseID {
				_ = os.RemoveAll(filepath.Join(releasesDir, ent.Name()))
			}
		}
	}

	emit("done", fmt.Sprintf("Installed %s to %s", recipe.Name, m.BinDir()))
	return meta, nil
}

// Uninstall removes the isolated package directory and any managed bin symlinks
// pointing into it.
func (m *Manager) Uninstall(id string) error {
	if strings.TrimSpace(m.ToolsDir) == "" {
		return errors.New("tools directory is not configured")
	}
	if !recipeIDPattern.MatchString(id) {
		return fmt.Errorf("invalid tool id %q", id)
	}
	unlock, err := m.acquireLock(id)
	if err != nil {
		return err
	}
	defer unlock()

	bctx, bcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer bcancel()
	unlockBin, err := m.acquireBinLock(bctx)
	if err != nil {
		return err
	}
	defer unlockBin()

	// Remove any symlinks in bin/ pointing into packages/<id>/.
	if entries, err := os.ReadDir(m.BinDir()); err == nil {
		for _, ent := range entries {
			p := filepath.Join(m.BinDir(), ent.Name())
			if target, err := os.Readlink(p); err == nil {
				if owner, owned := m.managedSymlinkOwner(target); owned && owner == id {
					_ = os.Remove(p)
				}
			}
		}
	}
	pkgDir := filepath.Join(m.packagesDir(), id)
	if err := os.RemoveAll(pkgDir); err != nil {
		return err
	}
	return nil
}

func (m *Manager) runToolCmd(ctx context.Context, res toolpath.Resolution, dir string, extraEnv map[string]string, args ...string) error {
	if err := toolpath.ValidateBatchExec(res.Path, args); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, res.Path, args...)
	cmd.Dir = dir
	cmd.Env = toolpath.ApplyEnv(os.Environ(), res.EnvPATH, m.Resolver.ClientEnv(), extraEnv)
	configureCommandCancellation(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tail := lastLines(out.String(), 6)
		if tail != "" {
			return fmt.Errorf("%s %s failed: %w\n%s", filepath.Base(res.Path), strings.Join(args, " "), err, tail)
		}
		return fmt.Errorf("%s %s failed: %w", filepath.Base(res.Path), strings.Join(args, " "), err)
	}
	return nil
}

func (m *Manager) installUVVenv(ctx context.Context, stagingDir string, uvRes toolpath.Resolution, pkgs []string, emit func(string, string)) error {
	venvDir := filepath.Join(stagingDir, "venv")
	emit("install", "Creating isolated uv virtualenv…")
	if err := m.runToolCmd(ctx, uvRes, stagingDir, nil, "venv", venvDir); err != nil {
		return err
	}
	pyBin := venvPythonPath(venvDir)
	emit("install", "Installing Python packages with uv: "+strings.Join(pkgs, ", "))
	args := append([]string{"pip", "install", "--python", pyBin}, pkgs...)
	return m.runToolCmd(ctx, uvRes, stagingDir, nil, args...)
}

func (m *Manager) installPythonVenv(ctx context.Context, stagingDir string, pyRes toolpath.Resolution, pkgs []string, emit func(string, string)) error {
	venvDir := filepath.Join(stagingDir, "venv")
	emit("install", "Creating isolated Python virtualenv…")
	if err := m.runToolCmd(ctx, pyRes, stagingDir, nil, "-m", "venv", venvDir); err != nil {
		return err
	}
	pipBin := filepath.Join(venvBinDir(venvDir), "pip")
	if runtime.GOOS == "windows" {
		pipBin += ".exe"
	}
	emit("install", "Installing Python packages with pip: "+strings.Join(pkgs, ", "))
	pipRes := toolpath.Resolution{Path: pipBin, EnvPATH: venvBinDir(venvDir) + string(os.PathListSeparator) + pyRes.EnvPATH}
	args := append([]string{"install", "--disable-pip-version-check"}, pkgs...)
	return m.runToolCmd(ctx, pipRes, stagingDir, nil, args...)
}

func (m *Manager) installNPMPrefix(ctx context.Context, stagingDir string, npmRes toolpath.Resolution, pkgs []string, emit func(string, string)) error {
	emit("install", "Installing npm packages in isolated prefix: "+strings.Join(pkgs, ", "))
	args := append([]string{"install", "--prefix", stagingDir, "--no-audit", "--no-fund"}, pkgs...)
	return m.runToolCmd(ctx, npmRes, stagingDir, nil, args...)
}

func (m *Manager) installGoInstall(ctx context.Context, stagingDir string, goRes toolpath.Resolution, pkg string, emit func(string, string)) error {
	binDir := filepath.Join(stagingDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return err
	}
	emit("install", "Building "+pkg+" with go install…")
	return m.runToolCmd(ctx, goRes, stagingDir, map[string]string{"GOBIN": binDir}, "install", pkg)
}

type githubReleaseResponse struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
		Digest             string `json:"digest,omitempty"`
	} `json:"assets"`
}

func parseGitHubAssetSHA256(digest string) string {
	d := strings.TrimSpace(digest)
	if d == "" {
		return ""
	}
	hexPart, ok := strings.CutPrefix(strings.ToLower(d), "sha256:")
	if !ok {
		return ""
	}
	hexPart = strings.TrimSpace(hexPart)
	if !sha256HexPattern.MatchString(hexPart) {
		return ""
	}
	return hexPart
}

func (m *Manager) installGitHubRelease(ctx context.Context, stagingDir string, recipe Recipe, st Strategy, emit func(string, string)) (string, error) {
	plat := m.platformKey()
	pattern := strings.TrimSpace(st.AssetPatterns[plat])
	if pattern == "" {
		return "", fmt.Errorf("no release asset pattern for %s", plat)
	}
	apiBase := strings.TrimRight(m.GitHubAPIBase, "/")
	if apiBase == "" {
		apiBase = defaultGitHubAPI
	}
	relURL := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, st.Repo)
	if strings.TrimSpace(st.Tag) != "" {
		relURL = fmt.Sprintf("%s/repos/%s/releases/tags/%s", apiBase, st.Repo, url.PathEscape(st.Tag))
	}

	emit("download", "Fetching release metadata from "+st.Repo+"…")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, relURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "SunBook-ToolManager")
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch release metadata: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub release metadata HTTP %d", resp.StatusCode)
	}
	var rel githubReleaseResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&rel); err != nil {
		return "", fmt.Errorf("decode release metadata: %w", err)
	}

	var assetName, assetURL, assetDigest string
	for _, a := range rel.Assets {
		if matched, _ := path.Match(pattern, a.Name); matched {
			assetName = a.Name
			assetURL = a.BrowserDownloadURL
			assetDigest = a.Digest
			break
		}
	}
	if assetURL == "" {
		return "", fmt.Errorf("no release asset matching %q in %s %s", pattern, st.Repo, rel.TagName)
	}
	if apiBase == defaultGitHubAPI && !isAllowedGitHubDownloadURL(assetURL) {
		return "", fmt.Errorf("refusing download from untrusted host: %s", assetURL)
	}

	// Only accept a SHA-256 digest pinned in the recipe or published directly by
	// GitHub's official Releases API. Never route executable binary downloads
	// through a third-party proxy without a trusted publisher digest to verify.
	expectedSHA := strings.TrimSpace(st.SHA256[plat])
	if apiSHA := parseGitHubAssetSHA256(assetDigest); apiSHA != "" {
		if expectedSHA != "" && !strings.EqualFold(expectedSHA, apiSHA) {
			return "", fmt.Errorf("SHA-256 conflict for %s: recipe pins %s but release metadata reports %s", assetName, expectedSHA, apiSHA)
		}
		if expectedSHA == "" {
			expectedSHA = apiSHA
		}
	}

	downloadURL := assetURL
	if m.UseGHProxy && strings.HasPrefix(assetURL, "https://github.com/") {
		if expectedSHA != "" {
			downloadURL = ghProxyPrefix + assetURL
		} else {
			emit("download", "No trusted SHA-256 digest available; bypassing gh-proxy and downloading directly from GitHub…")
		}
	}
	emit("download", fmt.Sprintf("Downloading %s (%s)…", assetName, rel.TagName))

	data, err := m.downloadBytes(ctx, downloadURL)
	if err != nil && downloadURL != assetURL {
		emit("download", "gh-proxy failed, falling back to direct GitHub download…")
		data, err = m.downloadBytes(ctx, assetURL)
	}
	if err != nil {
		return "", err
	}

	if expectedSHA != "" {
		sum := sha256.Sum256(data)
		actual := hex.EncodeToString(sum[:])
		if !strings.EqualFold(actual, expectedSHA) {
			return "", fmt.Errorf("SHA-256 mismatch for %s: got %s want %s", assetName, actual, expectedSHA)
		}
	}

	emit("install", "Extracting "+assetName+"…")
	if err := extractAsset(stagingDir, assetName, data, recipe.Binaries); err != nil {
		return "", err
	}
	return rel.TagName, nil
}

func (m *Manager) downloadBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SunBook-ToolManager")
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download HTTP %d", resp.StatusCode)
	}
	lr := io.LimitReader(resp.Body, maxArchiveBytes+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if len(data) > maxArchiveBytes {
		return nil, fmt.Errorf("download exceeds maximum size (%d bytes)", maxArchiveBytes)
	}
	return data, nil
}

func isAllowedGitHubDownloadURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch u.Host {
	case "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	}
	return false
}

func extractAsset(stagingDir, assetName string, data []byte, binaries []string) error {
	lower := strings.ToLower(assetName)
	switch {
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz"):
		return extractTarGz(stagingDir, data)
	case strings.HasSuffix(lower, ".zip"):
		return extractZip(stagingDir, data)
	case strings.HasSuffix(lower, ".gz"):
		// Single gzipped executable (e.g. rust-analyzer-aarch64-apple-darwin.gz).
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return err
		}
		defer gz.Close()
		binName := "tool"
		if len(binaries) > 0 {
			binName = binaries[0]
		}
		binDir := filepath.Join(stagingDir, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			return err
		}
		outPath := filepath.Join(binDir, binName)
		f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(f, io.LimitReader(gz, maxExtractedFile+1))
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if n > maxExtractedFile {
			return errors.New("extracted binary exceeds size limit")
		}
		return nil
	default:
		// Raw executable binary.
		binName := assetName
		if len(binaries) > 0 {
			binName = binaries[0]
		}
		binDir := filepath.Join(stagingDir, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(binDir, binName), data, 0755)
	}
}

func extractTarGz(dst string, data []byte) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	count := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		count++
		if count > maxExtractedEntries {
			return errors.New("archive has too many entries")
		}
		target, err := safeJoin(dst, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size > maxExtractedFile {
				return fmt.Errorf("archive entry %q exceeds size limit", hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode).Perm()
			if mode == 0 {
				mode = 0644
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, io.LimitReader(tr, maxExtractedFile)); err != nil {
				_ = f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// Ignore symlinks inside archives that attempt to escape staging root.
			if strings.HasPrefix(hdr.Linkname, "/") || strings.Contains(hdr.Linkname, "..") {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			_ = os.Symlink(hdr.Linkname, target)
		}
	}
	return nil
}

func extractZip(dst string, data []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	if len(zr.File) > maxExtractedEntries {
		return errors.New("zip archive has too many entries")
	}
	for _, zf := range zr.File {
		target, err := safeJoin(dst, zf.Name)
		if err != nil {
			return err
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}
		if zf.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		mode := zf.Mode().Perm()
		if mode == 0 {
			mode = 0644
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = rc.Close()
			return err
		}
		n, copyErr := io.Copy(f, io.LimitReader(rc, maxExtractedFile+1))
		_ = rc.Close()
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if n > maxExtractedFile {
			return fmt.Errorf("zip entry %q exceeds size limit", zf.Name)
		}
	}
	return nil
}

func safeJoin(root, name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry %q escapes destination", name)
	}
	full := filepath.Join(root, clean)
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry %q escapes destination", name)
	}
	return full, nil
}

func locateStagedBinary(stagingDir, binName string) (string, error) {
	// Fast check of standard layouts first.
	candidates := []string{
		filepath.Join("bin", binName),
		filepath.Join("venv", "bin", binName),
		filepath.Join("node_modules", ".bin", binName),
	}
	if runtime.GOOS == "windows" {
		for _, ext := range []string{".exe", ".cmd", ".bat"} {
			candidates = append(candidates,
				filepath.Join("bin", binName+ext),
				filepath.Join("venv", "Scripts", binName+ext),
				filepath.Join("node_modules", ".bin", binName+ext),
			)
		}
	}
	for _, rel := range candidates {
		full := filepath.Join(stagingDir, rel)
		if isStagedExec(full) {
			return rel, nil
		}
	}
	// Walk extracted archive trees (e.g., ripgrep-14.1.0-aarch64-apple-darwin/rg or clangd_19/bin/clangd).
	var foundRel string
	_ = filepath.WalkDir(stagingDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || foundRel != "" {
			return nil
		}
		base := d.Name()
		if base == binName || (runtime.GOOS == "windows" && strings.EqualFold(base, binName+".exe")) {
			if st, statErr := os.Stat(p); statErr == nil && !st.IsDir() {
				if runtime.GOOS != "windows" && st.Mode().Perm()&0111 == 0 {
					_ = os.Chmod(p, st.Mode().Perm()|0755)
				}
				if rel, relErr := filepath.Rel(stagingDir, p); relErr == nil {
					foundRel = rel
					return filepath.SkipAll
				}
			}
		}
		return nil
	})
	if foundRel != "" {
		return foundRel, nil
	}
	return "", fmt.Errorf("installed package did not produce executable %q", binName)
}

func isStagedExec(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return st.Mode().Perm()&0111 != 0
}

func atomicSymlink(target, linkPath string) error {
	tmp := linkPath + ".tmp-" + randomHex(6)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, linkPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp-" + randomHex(6)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (m *Manager) acquireLock(id string) (func(), error) {
	if err := os.MkdirAll(m.locksDir(), 0755); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(m.locksDir(), id+".lock")
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		// Reclaim clearly stale locks older than 15 minutes.
		if st, statErr := os.Stat(lockPath); statErr == nil && time.Since(st.ModTime()) > 15*time.Minute {
			_ = os.Remove(lockPath)
			continue
		}
		return nil, fmt.Errorf("another install/uninstall is already in progress for %s", id)
	}
	return nil, fmt.Errorf("could not acquire install lock for %s", id)
}

func (m *Manager) acquireBinLock(ctx context.Context) (func(), error) {
	if err := os.MkdirAll(m.locksDir(), 0755); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(m.locksDir(), "_bin.lock")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		if st, statErr := os.Stat(lockPath); statErr == nil && time.Since(st.ModTime()) > 15*time.Minute {
			_ = os.Remove(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, errors.New("timed out waiting for managed bin lock")
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// managedSymlinkOwner extracts the owning recipe ID if target points inside
// this manager's packages/<id>/ tree. Returns ("", false) for external or
// user-managed symlinks.
func (m *Manager) managedSymlinkOwner(target string) (string, bool) {
	cleaned := filepath.Clean(target)
	slash := filepath.ToSlash(cleaned)
	if rest, ok := strings.CutPrefix(slash, "../packages/"); ok {
		if idx := strings.IndexByte(rest, '/'); idx > 0 {
			owner := rest[:idx]
			if recipeIDPattern.MatchString(owner) {
				return owner, true
			}
		}
	}
	if filepath.IsAbs(cleaned) && strings.TrimSpace(m.ToolsDir) != "" {
		if rel, err := filepath.Rel(m.packagesDir(), cleaned); err == nil {
			relSlash := filepath.ToSlash(rel)
			if !strings.HasPrefix(relSlash, "..") {
				if idx := strings.IndexByte(relSlash, '/'); idx > 0 {
					owner := relSlash[:idx]
					if recipeIDPattern.MatchString(owner) {
						return owner, true
					}
				}
			}
		}
	}
	return "", false
}

func venvBinDir(venvDir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venvDir, "Scripts")
	}
	return filepath.Join(venvDir, "bin")
}

func venvPythonPath(venvDir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venvDir, "Scripts", "python.exe")
	}
	return filepath.Join(venvDir, "bin", "python")
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func lastLines(s string, maxLines int) string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")), "\n")
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[len(lines)-maxLines:], "\n")
}
