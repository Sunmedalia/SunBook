package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sunbook/internal/plugin"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPluginPackDeterministicZipAndStoreV2RoundTrip(t *testing.T) {
	pluginsDir, err := filepath.Abs("../../plugins")
	if err != nil {
		t.Fatal(err)
	}
	curTarget := runtime.GOOS + "/" + runtime.GOARCH
	out1 := filepath.Join(t.TempDir(), "mp1")
	out2 := filepath.Join(t.TempDir(), "mp2")
	const baseURL = "https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.0.0"

	for _, out := range []string{out1, out2} {
		if err := run([]string{
			"package",
			"--plugins-dir", pluginsDir,
			"--plugin", "text-tools",
			"--targets", curTarget,
			"--base-url", baseURL,
			"--output", out,
		}); err != nil {
			t.Fatalf("pluginpack package failed: %v", err)
		}
	}

	index1, err := os.ReadFile(filepath.Join(out1, "index-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	index2, err := os.ReadFile(filepath.Join(out2, "index-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(index1, index2) {
		t.Fatalf("non-deterministic index-v2.json:\n---1---\n%s\n---2---\n%s", string(index1), string(index2))
	}

	// Verify Store.Fetch + Store.Install consumes the generated index-v2.json and ZIP seamlessly.
	store := plugin.Store{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == plugin.DefaultCatalogURL {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(index1)), Header: make(http.Header), Request: r}, nil
		}
		if strings.HasPrefix(r.URL.String(), baseURL+"/") {
			name := strings.TrimPrefix(r.URL.String(), baseURL+"/")
			data, rErr := os.ReadFile(filepath.Join(out1, "packages", name))
			if rErr != nil {
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header), Request: r}, nil
		}
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header), Request: r}, nil
	})}}

	cat, err := store.Fetch(context.Background(), plugin.DefaultCatalogURL)
	if err != nil || cat.SchemaVersion != 2 || len(cat.Plugins) != 1 {
		t.Fatalf("Store.Fetch failed on generated v2 catalog: cat=%+v err=%v", cat, err)
	}
	mgr := plugin.NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
	defer mgr.Close()
	id, err := store.Install(context.Background(), mgr, cat.Plugins[0])
	if err != nil || id != "text-tools" {
		t.Fatalf("Store.Install failed on generated Go plugin zip: id=%q err=%v", id, err)
	}
	binName := "text-tools"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binInfo, err := os.Stat(filepath.Join(mgr.Directory, "text-tools", binName))
	if err != nil || (runtime.GOOS != "windows" && binInfo.Mode().Perm()&0100 == 0) {
		t.Fatalf("installed native Go binary missing executable permission: info=%v err=%v", binInfo, err)
	}
}

func TestPluginPackMergeCatalog(t *testing.T) {
	dir := t.TempDir()
	catA := `{"schemaVersion":2,"plugins":[{"id":"text-tools","name":"Text Tools","version":"2.0.0","description":"Desc","author":"Sunmedalia","repository":"https://github.com/Sunmedalia/SunBook-plugins","runtime":"Native Go","platforms":{"linux/amd64":{"url":"https://github.com/Sunmedalia/SunBook-plugins/releases/download/v2/a.zip","sha256":"` + strings.Repeat("a", 64) + `"}}}]}`
	catB := `{"schemaVersion":2,"plugins":[{"id":"text-tools","name":"Text Tools","version":"2.0.0","description":"Desc","author":"Sunmedalia","repository":"https://github.com/Sunmedalia/SunBook-plugins","runtime":"Native Go","platforms":{"darwin/arm64":{"url":"https://github.com/Sunmedalia/SunBook-plugins/releases/download/v2/b.zip","sha256":"` + strings.Repeat("b", 64) + `"}}}]}`
	pA := filepath.Join(dir, "a.json")
	pB := filepath.Join(dir, "b.json")
	out := filepath.Join(dir, "merged.json")
	_ = os.WriteFile(pA, []byte(catA), 0644)
	_ = os.WriteFile(pB, []byte(catB), 0644)
	if err := run([]string{"merge-catalog", "--inputs", pA + "," + pB, "--output", out}); err != nil {
		t.Fatalf("merge-catalog failed: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "linux/amd64") || !strings.Contains(string(raw), "darwin/arm64") {
		t.Fatalf("merged catalog missing platforms:\n%s", string(raw))
	}
}

func TestPluginPackDeclarativeLSPUniversalZipAndStoreRoundTrip(t *testing.T) {
	pluginsDir, err := filepath.Abs("../../plugins")
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(t.TempDir(), "mp-lsp")
	const baseURL = "https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.1.0"

	for _, id := range []string{"lsp-rust", "lsp-clangd", "lsp-java"} {
		subOut := filepath.Join(outDir, id)
		if err := run([]string{
			"package",
			"--plugins-dir", pluginsDir,
			"--plugin", id,
			"--targets", "darwin/arm64,linux/amd64",
			"--base-url", baseURL,
			"--output", subOut,
		}); err != nil {
			t.Fatalf("pluginpack package %s failed: %v", id, err)
		}
	}

	mergedPath := filepath.Join(outDir, "merged-index-v2.json")
	if err := run([]string{
		"merge-catalog",
		"--inputs", strings.Join([]string{
			filepath.Join(outDir, "lsp-rust", "index-v2.json"),
			filepath.Join(outDir, "lsp-clangd", "index-v2.json"),
			filepath.Join(outDir, "lsp-java", "index-v2.json"),
		}, ","),
		"--output", mergedPath,
	}); err != nil {
		t.Fatalf("merge-catalog failed: %v", err)
	}

	mergedRaw, err := os.ReadFile(mergedPath)
	if err != nil {
		t.Fatal(err)
	}

	store := plugin.Store{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == plugin.DefaultCatalogURL {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(mergedRaw)), Header: make(http.Header), Request: r}, nil
		}
		if strings.HasPrefix(r.URL.String(), baseURL+"/") {
			name := strings.TrimPrefix(r.URL.String(), baseURL+"/")
			for _, id := range []string{"lsp-rust", "lsp-clangd", "lsp-java"} {
				if data, rErr := os.ReadFile(filepath.Join(outDir, id, "packages", name)); rErr == nil {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header), Request: r}, nil
				}
			}
		}
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header), Request: r}, nil
	})}}

	cat, err := store.Fetch(context.Background(), plugin.DefaultCatalogURL)
	if err != nil || cat.SchemaVersion != 2 || len(cat.Plugins) != 3 {
		t.Fatalf("Store.Fetch failed: cat=%+v err=%v", cat, err)
	}

	mgr := plugin.NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
	defer mgr.Close()

	for _, sp := range cat.Plugins {
		if len(sp.Platforms) != 0 || sp.URL == "" || sp.SHA256 == "" {
			t.Fatalf("expected universal declarative artifact without platforms for %s, got %+v", sp.ID, sp)
		}
		id, err := store.Install(context.Background(), mgr, sp)
		if err != nil || id != sp.ID {
			t.Fatalf("Store.Install(%s) failed: id=%q err=%v", sp.ID, id, err)
		}
		if err := plugin.Check(context.Background(), filepath.Join(mgr.Directory, id)); err != nil {
			t.Fatalf("plugin.Check(%s) failed after store install: %v", id, err)
		}
	}
}

func TestPluginPackSystemMonitorDarwinMachGuardAndMetrics(t *testing.T) {
	pluginsDir, err := filepath.Abs("../../plugins")
	if err != nil {
		t.Fatal(err)
	}

	// Refuses packaging degraded darwin system-monitor without --darwin-cgo unless explicitly opted in.
	if err := run([]string{
		"package",
		"--plugins-dir", pluginsDir,
		"--plugin", "system-monitor",
		"--targets", "darwin/arm64",
		"--darwin-cgo=false",
		"--output", filepath.Join(t.TempDir(), "blocked"),
	}); err == nil || !strings.Contains(err.Error(), "Mach CGo") {
		t.Fatalf("expected Mach CGo guard error, got %v", err)
	}

	// Explicitly opting in with --allow-darwin-nocgo allows cross-packaging for testing.
	noCGoOut := filepath.Join(t.TempDir(), "nocgo")
	if err := run([]string{
		"package",
		"--plugins-dir", pluginsDir,
		"--plugin", "system-monitor",
		"--targets", "darwin/arm64",
		"--darwin-cgo=false",
		"--allow-darwin-nocgo",
		"--output", noCGoOut,
	}); err != nil {
		t.Fatalf("expected --allow-darwin-nocgo to succeed, got %v", err)
	}

	if runtime.GOOS != "darwin" {
		return
	}

	// On macOS, default pluginpack package enables Mach CGo and produces per-core CPU rows.
	curTarget := runtime.GOOS + "/" + runtime.GOARCH
	machOut := filepath.Join(t.TempDir(), "mach")
	if err := run([]string{
		"package",
		"--plugins-dir", pluginsDir,
		"--plugin", "system-monitor",
		"--targets", curTarget,
		"--output", machOut,
	}); err != nil {
		t.Fatalf("default darwin system-monitor package failed: %v", err)
	}

	rawIndex, err := os.ReadFile(filepath.Join(machOut, "index-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat plugin.Catalog
	if err := json.Unmarshal(rawIndex, &cat); err != nil {
		t.Fatal(err)
	}
	if len(cat.Plugins) != 1 || cat.Plugins[0].ID != "system-monitor" {
		t.Fatalf("unexpected plugins in generated index-v2.json: %+v", cat.Plugins)
	}
	art, ok := cat.Plugins[0].CurrentArtifact()
	if !ok {
		t.Fatalf("generated catalog missing artifact for %s", curTarget)
	}
	parsedURL, err := url.Parse(art.URL)
	if err != nil {
		t.Fatalf("invalid artifact URL %q: %v", art.URL, err)
	}
	zipPath := filepath.Join(machOut, "packages", path.Base(parsedURL.Path))
	rawZip, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rawZip)
	if hex.EncodeToString(sum[:]) != art.SHA256 {
		t.Fatalf("packaged ZIP SHA-256 mismatch: got %x, catalog has %s", sum, art.SHA256)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	extractDir := t.TempDir()
	var binPath string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(extractDir, filepath.FromSlash(f.Name))
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, data, f.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
		if filepath.Base(dest) == "system-monitor" {
			binPath = dest
		}
	}
	if binPath == "" {
		t.Fatal("system-monitor binary missing from packaged ZIP")
	}

	rpcInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"capabilities":["statusbar.v1","preview.markdown","preview.markdown.static"]}}`,
		`{"jsonrpc":"2.0","id":2,"method":"execute","params":{"command":"dashboard"}}`,
	}, "\n") + "\n"
	cmd := exec.Command(binPath)
	cmd.Stdin = strings.NewReader(rpcInput)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("packaged system-monitor failed: %v\n%s", err, string(out))
	}
	output := string(out)
	if !strings.Contains(output, "| CPU 0 |") {
		t.Fatalf("packaged darwin system-monitor missing per-core Mach CPU rows:\n%s", output)
	}
	if strings.Contains(output, "Estimated from 1m load average") {
		t.Fatalf("packaged darwin system-monitor fell back to load-average estimate:\n%s", output)
	}
}

func TestPluginPackWindowsTargetsAndVerifyCatalog(t *testing.T) {
	pluginsDir, err := filepath.Abs("../../plugins")
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(t.TempDir(), "mp-win")
	const baseURL = "https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.1.0"

	if err := run([]string{
		"package",
		"--plugins-dir", pluginsDir,
		"--plugin", "text-tools",
		"--targets", "windows/amd64,windows/arm64",
		"--base-url", baseURL,
		"--output", outDir,
	}); err != nil {
		t.Fatalf("package windows targets failed: %v", err)
	}

	// Verify catalog succeeds when required Windows platforms, PE MZ headers, and checksums match.
	catalogPath := filepath.Join(outDir, "index-v2.json")
	packagesDir := filepath.Join(outDir, "packages")
	checksumsPath := filepath.Join(outDir, "SHA256SUMS")
	if err := run([]string{
		"verify-catalog",
		"--catalog", catalogPath,
		"--packages-dir", packagesDir,
		"--checksums", checksumsPath,
		"--require-platforms", "windows/amd64,windows/arm64",
	}); err != nil {
		t.Fatalf("verify-catalog failed on valid windows bundle: %v", err)
	}

	// Missing required platform must be rejected.
	if err := run([]string{
		"verify-catalog",
		"--catalog", catalogPath,
		"--packages-dir", packagesDir,
		"--require-platforms", "windows/amd64,linux/amd64",
	}); err == nil || !strings.Contains(err.Error(), "missing required platform linux/amd64") {
		t.Fatalf("expected missing required platform error, got %v", err)
	}

	// Duplicate SHA256SUMS entry (like un-deduplicated declarative merges) must be rejected.
	origSums, err := os.ReadFile(checksumsPath)
	if err != nil {
		t.Fatal(err)
	}
	dupSumsPath := filepath.Join(outDir, "SHA256SUMS.dup")
	if err := os.WriteFile(dupSumsPath, append(append([]byte(nil), origSums...), origSums...), 0644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{
		"verify-catalog",
		"--catalog", catalogPath,
		"--packages-dir", packagesDir,
		"--checksums", dupSumsPath,
	}); err == nil || !strings.Contains(err.Error(), "duplicate checksum entry") {
		t.Fatalf("expected duplicate checksum error, got %v", err)
	}

	// Catalog name mismatch error must report both archive and catalog names.
	origCatalog, err := os.ReadFile(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	badNameCatalog := filepath.Join(outDir, "catalog-bad-name.json")
	mutated := strings.Replace(string(origCatalog), `"name": "Text Tools"`, `"name": "Renamed Catalog Demo"`, 1)
	if mutated == string(origCatalog) {
		t.Fatal("failed to mutate catalog name for test")
	}
	if err := os.WriteFile(badNameCatalog, []byte(mutated), 0644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{
		"verify-catalog",
		"--catalog", badNameCatalog,
		"--packages-dir", packagesDir,
	}); err == nil || !strings.Contains(err.Error(), `name="Text Tools"`) || !strings.Contains(err.Error(), `name="Renamed Catalog Demo"`) {
		t.Fatalf("expected manifest name mismatch including both names, got %v", err)
	}
}
