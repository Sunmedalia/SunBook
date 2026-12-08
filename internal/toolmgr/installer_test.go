package toolmgr

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sunbook/internal/toolpath"
)

func boolPtr(v bool) *bool { return &v }

func TestMergeRecipesConfigurableCatalog(t *testing.T) {
	// Disable one builtin, override another, add one custom recipe.
	overrides := map[string]RecipeConfig{
		"clangd": {Disabled: boolPtr(true)},
		"pyright": {
			Strategies: []Strategy{{Kind: StrategyUVVenv, Packages: []string{"pyright==1.1.390"}}},
		},
		"yaml-ls": {
			Name:     "YAML Language Server",
			Category: "lsp",
			Binaries: []string{"yaml-language-server"},
			Strategies: []Strategy{
				{Kind: StrategyNPMPrefix, Packages: []string{"yaml-language-server"}},
			},
		},
	}

	active, err := MergeRecipes(overrides, false, false)
	if err != nil {
		t.Fatalf("MergeRecipes failed: %v", err)
	}
	byID := map[string]Recipe{}
	for _, r := range active {
		byID[r.ID] = r
	}
	if _, ok := byID["clangd"]; ok {
		t.Fatal("disabled builtin clangd should be omitted when includeDisabled=false")
	}
	if py, ok := byID["pyright"]; !ok || len(py.Strategies) != 1 || py.Strategies[0].Kind != StrategyUVVenv || py.Strategies[0].Packages[0] != "pyright==1.1.390" {
		t.Fatalf("pyright override not applied: %+v", py)
	}
	if y, ok := byID["yaml-ls"]; !ok || y.Name != "YAML Language Server" || y.Binaries[0] != "yaml-language-server" {
		t.Fatalf("custom yaml-ls missing: %+v", y)
	}

	// disableBuiltin=true yields ONLY custom recipes.
	onlyCustom, err := MergeRecipes(map[string]RecipeConfig{
		"yaml-ls": overrides["yaml-ls"],
	}, true, false)
	if err != nil {
		t.Fatalf("MergeRecipes(disableBuiltin) failed: %v", err)
	}
	if len(onlyCustom) != 1 || onlyCustom[0].ID != "yaml-ls" {
		t.Fatalf("expected only custom yaml-ls, got %+v", onlyCustom)
	}
}

func TestValidateRecipeConfigRejectsUnsafeInputs(t *testing.T) {
	cases := []struct {
		name     string
		id       string
		cfg      RecipeConfig
		override bool
	}{
		{"bad id", "Bad/ID", RecipeConfig{Binaries: []string{"x"}, Strategies: []Strategy{{Kind: StrategyNPMPrefix, Packages: []string{"x"}}}}, false},
		{"path sep binary", "mytool", RecipeConfig{Binaries: []string{"../evil"}, Strategies: []Strategy{{Kind: StrategyNPMPrefix, Packages: []string{"x"}}}}, false},
		{"flag package", "mytool", RecipeConfig{Binaries: []string{"x"}, Strategies: []Strategy{{Kind: StrategyNPMPrefix, Packages: []string{"--registry=http://evil"}}}}, false},
		{"bad repo", "mytool", RecipeConfig{Binaries: []string{"x"}, Strategies: []Strategy{{Kind: StrategyGitHubRelease, Repo: "not-a-repo", AssetPatterns: map[string]string{"darwin/arm64": "*.tar.gz"}}}}, false},
		{"bad sha256", "mytool", RecipeConfig{Binaries: []string{"x"}, Strategies: []Strategy{{Kind: StrategyGitHubRelease, Repo: "a/b", AssetPatterns: map[string]string{"darwin/arm64": "*.tar.gz"}, SHA256: map[string]string{"darwin/arm64": "short"}}}}, false},
		{"missing binaries custom", "mytool", RecipeConfig{Strategies: []Strategy{{Kind: StrategyNPMPrefix, Packages: []string{"x"}}}}, false},
		{"missing strategies custom", "mytool", RecipeConfig{Binaries: []string{"x"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateRecipeConfig(tc.id, tc.cfg, tc.override); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestInstallAndUninstallNPMPrefixHermetic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell stub test")
	}
	tmp := t.TempDir()
	fakeBinDir := filepath.Join(tmp, "fake-runtime")
	if err := os.MkdirAll(fakeBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	// Fake npm creates <prefix>/node_modules/.bin/pyright-langserver
	npmStub := filepath.Join(fakeBinDir, "npm")
	script := `#!/bin/sh
prefix=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--prefix" ]; then
    shift
    prefix="$1"
  fi
  shift
done
/bin/mkdir -p "$prefix/node_modules/.bin"
cat <<'EOF' > "$prefix/node_modules/.bin/pyright-langserver"
#!/bin/sh
echo "pyright-stub 1.0"
EOF
/bin/chmod +x "$prefix/node_modules/.bin/pyright-langserver"
`
	if err := os.WriteFile(npmStub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	toolsDir := filepath.Join(tmp, "tools")
	t.Setenv("PATH", t.TempDir()) // Empty PATH: npm only exists in ExtraPaths!
	resolver := toolpath.NewResolver(toolpath.ResolverConfig{
		ManagedBinDir:      filepath.Join(toolsDir, "bin"),
		ExtraPaths:         []string{fakeBinDir},
		DisableSystemProbe: true,
	})
	recipes, err := MergeRecipes(nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(toolsDir, resolver, recipes, false)

	var stages []string
	meta, err := mgr.Install(context.Background(), "pyright", func(ev ProgressEvent) {
		stages = append(stages, ev.Stage)
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if meta.ID != "pyright" || meta.Strategy != StrategyNPMPrefix {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if len(stages) == 0 || stages[len(stages)-1] != "done" {
		t.Fatalf("expected progress ending in done, got %v", stages)
	}

	// Tier 5 resolver must now resolve pyright-langserver as [managed].
	res, err := resolver.Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "pyright-langserver"}})
	if err != nil {
		t.Fatalf("resolver failed to find managed pyright-langserver: %v", err)
	}
	if res.Source != toolpath.SourceManaged {
		t.Fatalf("expected SourceManaged, got %+v", res)
	}

	// ListTools must mark pyright installed.
	foundInstalled := false
	for _, info := range mgr.ListTools() {
		if info.Recipe.ID == "pyright" && info.Installed {
			foundInstalled = true
		}
	}
	if !foundInstalled {
		t.Fatal("ListTools did not report pyright as installed")
	}

	// Uninstall removes symlink & package cleanly.
	if err := mgr.Uninstall("pyright"); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if _, err := resolver.Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "pyright-langserver"}}); err == nil {
		t.Fatal("expected pyright-langserver to be gone after Uninstall")
	}
}

func TestInstallGitHubReleaseTarGzAndSHA256(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable test")
	}
	// Build an in-memory .tar.gz containing ripgrep-14.1.0/rg
	var archive bytes.Buffer
	gzw := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gzw)
	body := []byte("#!/bin/sh\necho rg-stub\n")
	if err := tw.WriteHeader(&tar.Header{
		Name: "ripgrep-14.1.0/rg",
		Mode: 0755,
		Size: int64(len(body)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gzw.Close()
	archiveBytes := archive.Bytes()
	sum := sha256.Sum256(archiveBytes)
	validSHA := hex.EncodeToString(sum[:])

	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/repos/BurntSushi/ripgrep/releases/latest":
			payload, _ := json.Marshal(map[string]any{
				"tag_name": "14.1.0",
				"assets": []map[string]any{
					{
						"name":                 "ripgrep-14.1.0-aarch64-apple-darwin.tar.gz",
						"browser_download_url": "https://github.com/BurntSushi/ripgrep/releases/download/14.1.0/rg.tar.gz",
					},
				},
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(payload)),
				Header:     make(http.Header),
			}, nil
		case "/BurntSushi/ripgrep/releases/download/14.1.0/rg.tar.gz":
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(archiveBytes)),
				Header:     make(http.Header),
			}, nil
		default:
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Body:       io.NopCloser(strings.NewReader("not found")),
				Header:     make(http.Header),
			}, nil
		}
	})

	toolsDir := filepath.Join(t.TempDir(), "tools")
	t.Setenv("PATH", t.TempDir())
	recipe := Recipe{
		ID:       "ripgrep",
		Name:     "ripgrep",
		Category: "search",
		Binaries: []string{"rg"},
		Strategies: []Strategy{{
			Kind:          StrategyGitHubRelease,
			Repo:          "BurntSushi/ripgrep",
			AssetPatterns: map[string]string{"darwin/arm64": "ripgrep-*-aarch64-apple-darwin.tar.gz"},
			SHA256:        map[string]string{"darwin/arm64": validSHA},
		}},
	}
	mgr := &Manager{
		ToolsDir:      toolsDir,
		Resolver:      toolpath.NewResolver(toolpath.ResolverConfig{ManagedBinDir: filepath.Join(toolsDir, "bin"), DisableSystemProbe: true}),
		Recipes:       []Recipe{recipe},
		HTTPClient:    &http.Client{Transport: transport},
		GitHubAPIBase: "https://api.github.com",
		GOOS:          "darwin",
		GOARCH:        "arm64",
	}

	meta, err := mgr.Install(context.Background(), "ripgrep", nil)
	if err != nil {
		t.Fatalf("github-release install failed: %v", err)
	}
	if meta.Version != "14.1.0" {
		t.Fatalf("expected version 14.1.0, got %+v", meta)
	}
	res, err := mgr.Resolver.Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "rg"}})
	if err != nil || res.Source != toolpath.SourceManaged {
		t.Fatalf("expected managed rg, got res=%+v err=%v", res, err)
	}

	// Tampered SHA-256 must fail atomically and leave existing installation untouched.
	mgr.Recipes[0].Strategies[0].SHA256["darwin/arm64"] = strings.Repeat("0", 64)
	if _, err := mgr.Install(context.Background(), "ripgrep", nil); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got %v", err)
	}
	if _, err := mgr.Resolver.Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "rg"}}); err != nil {
		t.Fatalf("previous install should remain intact after failed update: %v", err)
	}
}

func TestExtractZipRejectsZipSlip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("../../escape.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("evil"))
	zw.Close()

	if err := extractZip(t.TempDir(), buf.Bytes()); err == nil || !strings.Contains(err.Error(), "escapes destination") {
		t.Fatalf("expected ZipSlip error, got %v", err)
	}
}

// buildOfflineTestWheel creates a minimal, valid pure-Python .whl file in dir
// containing a console_scripts entry point ("demo-entry") so pip can install it
// completely offline without network access.
func buildOfflineTestWheel(t *testing.T, dir string) string {
	t.Helper()
	whlPath := filepath.Join(dir, "demo_tool-1.0.0-py3-none-any.whl")
	f, err := os.Create(whlPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	files := map[string]string{
		"demo_tool/__init__.py":                      "def main():\n    print('demo-entry 1.0.0')\n",
		"demo_tool-1.0.0.dist-info/METADATA":         "Metadata-Version: 2.1\nName: demo-tool\nVersion: 1.0.0\n",
		"demo_tool-1.0.0.dist-info/WHEEL":            "Wheel-Version: 1.0\nGenerator: sunbook-test\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
		"demo_tool-1.0.0.dist-info/entry_points.txt": "[console_scripts]\ndemo-entry = demo_tool:main\n",
		"demo_tool-1.0.0.dist-info/RECORD":           "",
	}
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return whlPath
}

func TestInstallPythonVenvEntryPointExecutableAfterActivation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shebang test")
	}
	pythonPath, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	tmp := t.TempDir()
	whlPath := buildOfflineTestWheel(t, tmp)
	toolsDir := filepath.Join(tmp, "tools")

	recipe := Recipe{
		ID:       "demo-py",
		Name:     "Demo Python Tool",
		Category: "tool",
		Binaries: []string{"demo-entry"},
		Strategies: []Strategy{{
			Kind:     StrategyPythonVenv,
			Packages: []string{whlPath},
		}},
	}
	t.Setenv("PATH", t.TempDir())
	resolver := toolpath.NewResolver(toolpath.ResolverConfig{
		ManagedBinDir:      filepath.Join(toolsDir, "bin"),
		ExtraPaths:         []string{filepath.Dir(pythonPath)},
		DisableSystemProbe: true,
	})
	mgr := NewManager(toolsDir, resolver, []Recipe{recipe}, false)
	if _, err := mgr.Install(context.Background(), "demo-py", nil); err != nil {
		t.Fatalf("python-venv Install failed: %v", err)
	}

	// Resolving and executing the installed entry-point script must succeed
	// (proving its venv shebang points to the permanent release directory).
	res, err := resolver.Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "demo-entry"}})
	if err != nil || res.Source != toolpath.SourceManaged {
		t.Fatalf("expected managed demo-entry, got res=%+v err=%v", res, err)
	}
	out, err := exec.Command(res.Path).CombinedOutput()
	if err != nil {
		t.Fatalf("executing python-venv entry point %s failed: %v\noutput: %s", res.Path, err, string(out))
	}
	if strings.TrimSpace(string(out)) != "demo-entry 1.0.0" {
		t.Fatalf("unexpected entry point output: %q", string(out))
	}
}

func TestInstallUVVenvEntryPointExecutableAfterActivation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shebang test")
	}
	tmp, err := os.MkdirTemp("", "sb-uv-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmp)
	fakeRuntime := filepath.Join(tmp, "fake-uv")
	if err := os.MkdirAll(fakeRuntime, 0755); err != nil {
		t.Fatal(err)
	}
	// Stub uv mimics real uv venv + uv pip install: symlinks a real Mach-O/ELF
	// interpreter (/bin/sh) at <venv>/bin/python and writes an entry script
	// whose shebang embeds the exact <venv>/bin/python path.
	uvStub := filepath.Join(fakeRuntime, "uv")
	uvScript := `#!/bin/sh
if [ "$1" = "venv" ]; then
  venv="$2"
  /bin/mkdir -p "$venv/bin"
  /bin/ln -sf /bin/sh "$venv/bin/python"
  exit 0
fi
if [ "$1" = "pip" ] && [ "$2" = "install" ] && [ "$3" = "--python" ]; then
  py="$4"
  bindir="$(/usr/bin/dirname "$py")"
  /bin/cat <<EOF > "$bindir/uv-entry"
#!$py
echo "uv-entry-ran:$py"
EOF
  /bin/chmod +x "$bindir/uv-entry"
  exit 0
fi
exit 1
`
	if err := os.WriteFile(uvStub, []byte(uvScript), 0755); err != nil {
		t.Fatal(err)
	}

	toolsDir := filepath.Join(tmp, "tools")
	recipe := Recipe{
		ID:       "demo-uv",
		Name:     "Demo UV Tool",
		Category: "tool",
		Binaries: []string{"uv-entry"},
		Strategies: []Strategy{{
			Kind:     StrategyUVVenv,
			Packages: []string{"demo-uv"},
		}},
	}
	t.Setenv("PATH", t.TempDir())
	resolver := toolpath.NewResolver(toolpath.ResolverConfig{
		ManagedBinDir:      filepath.Join(toolsDir, "bin"),
		ExtraPaths:         []string{fakeRuntime},
		DisableSystemProbe: true,
	})
	mgr := NewManager(toolsDir, resolver, []Recipe{recipe}, false)
	if _, err := mgr.Install(context.Background(), "demo-uv", nil); err != nil {
		t.Fatalf("uv-venv Install failed: %v", err)
	}

	res, err := resolver.Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "uv-entry"}})
	if err != nil || res.Source != toolpath.SourceManaged {
		t.Fatalf("expected managed uv-entry, got res=%+v err=%v", res, err)
	}
	out, err := exec.Command(res.Path).CombinedOutput()
	if err != nil {
		t.Fatalf("executing uv-venv entry point %s failed: %v\noutput: %s", res.Path, err, string(out))
	}
	if !strings.HasPrefix(strings.TrimSpace(string(out)), "uv-entry-ran:") {
		t.Fatalf("unexpected uv-entry output: %q", string(out))
	}
}

func TestInstallMultiBinaryUpdateRollsBackOnLinkFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink rollback test")
	}
	tmp := t.TempDir()
	fakeRuntime := filepath.Join(tmp, "fake-npm")
	if err := os.MkdirAll(fakeRuntime, 0755); err != nil {
		t.Fatal(err)
	}
	versionFile := filepath.Join(tmp, "ver.txt")
	if err := os.WriteFile(versionFile, []byte("v1"), 0644); err != nil {
		t.Fatal(err)
	}
	npmStub := filepath.Join(fakeRuntime, "npm")
	npmScript := `#!/bin/sh
prefix=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--prefix" ]; then
    shift
    prefix="$1"
  fi
  shift
done
ver="$(/bin/cat "` + versionFile + `")"
/bin/mkdir -p "$prefix/node_modules/.bin"
for b in tool-a tool-b; do
  /bin/cat <<EOF > "$prefix/node_modules/.bin/$b"
#!/bin/sh
echo "$b-$ver"
EOF
  /bin/chmod +x "$prefix/node_modules/.bin/$b"
done
`
	if err := os.WriteFile(npmStub, []byte(npmScript), 0755); err != nil {
		t.Fatal(err)
	}

	toolsDir := filepath.Join(tmp, "tools")
	recipe := Recipe{
		ID:       "multi-tool",
		Name:     "Multi Binary Tool",
		Category: "tool",
		Binaries: []string{"tool-a", "tool-b"},
		Strategies: []Strategy{{
			Kind:     StrategyNPMPrefix,
			Packages: []string{"multi-tool"},
		}},
	}
	t.Setenv("PATH", t.TempDir())
	resolver := toolpath.NewResolver(toolpath.ResolverConfig{
		ManagedBinDir:      filepath.Join(toolsDir, "bin"),
		ExtraPaths:         []string{fakeRuntime},
		DisableSystemProbe: true,
	})
	mgr := NewManager(toolsDir, resolver, []Recipe{recipe}, false)

	// 1. Install v1 cleanly.
	v1Meta, err := mgr.Install(context.Background(), "multi-tool", nil)
	if err != nil {
		t.Fatalf("v1 install failed: %v", err)
	}
	if out, err := exec.Command(filepath.Join(toolsDir, "bin", "tool-a")).Output(); err != nil || strings.TrimSpace(string(out)) != "tool-a-v1" {
		t.Fatalf("v1 tool-a check failed: out=%q err=%v", string(out), err)
	}

	// 2. Replace bin/tool-b with a directory so linking the 2nd binary fails mid-update.
	toolBPath := filepath.Join(toolsDir, "bin", "tool-b")
	if err := os.Remove(toolBPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(toolBPath, "blocker"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(versionFile, []byte("v2"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.Install(context.Background(), "multi-tool", nil); err == nil {
		t.Fatal("expected v2 install to fail when bin/tool-b is a directory")
	}

	// 3. Verify rollback: tool-a still executes v1, ListInstalled still reports v1,
	// and failed v2 release dir has been cleaned up.
	out, err := exec.Command(filepath.Join(toolsDir, "bin", "tool-a")).Output()
	if err != nil || strings.TrimSpace(string(out)) != "tool-a-v1" {
		t.Fatalf("expected tool-a rolled back to v1, got out=%q err=%v", string(out), err)
	}
	installed, err := mgr.ListInstalled()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := installed["multi-tool"]; !ok || got.ReleaseID != v1Meta.ReleaseID {
		t.Fatalf("expected ListInstalled to remain on v1 (%s), got %+v", v1Meta.ReleaseID, got)
	}
	releases, err := os.ReadDir(filepath.Join(toolsDir, "packages", "multi-tool", "releases"))
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) != 1 || releases[0].Name() != v1Meta.ReleaseID {
		t.Fatalf("expected failed v2 release cleaned up, remaining releases: %v", releases)
	}
}

func TestInstallCanceledDuringVerifyDoesNotActivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell stub test")
	}
	tmp := t.TempDir()
	fakeRuntime := filepath.Join(tmp, "fake-npm")
	if err := os.MkdirAll(fakeRuntime, 0755); err != nil {
		t.Fatal(err)
	}
	npmStub := filepath.Join(fakeRuntime, "npm")
	script := `#!/bin/sh
prefix=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--prefix" ]; then
    shift
    prefix="$1"
  fi
  shift
done
/bin/mkdir -p "$prefix/node_modules/.bin"
for b in tool-a tool-b; do
  /bin/cat <<'EOF' > "$prefix/node_modules/.bin/$b"
#!/bin/sh
echo "stub"
EOF
  /bin/chmod +x "$prefix/node_modules/.bin/$b"
done
`
	if err := os.WriteFile(npmStub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	toolsDir := filepath.Join(tmp, "tools")
	recipe := Recipe{
		ID:       "cancel-verify-tool",
		Name:     "Cancel Verify Tool",
		Category: "tool",
		Binaries: []string{"tool-a", "tool-b"},
		Strategies: []Strategy{{
			Kind:     StrategyNPMPrefix,
			Packages: []string{"cancel-verify-pkg"},
		}},
	}
	t.Setenv("PATH", t.TempDir())
	resolver := toolpath.NewResolver(toolpath.ResolverConfig{
		ManagedBinDir:      filepath.Join(toolsDir, "bin"),
		ExtraPaths:         []string{fakeRuntime},
		DisableSystemProbe: true,
	})
	mgr := NewManager(toolsDir, resolver, []Recipe{recipe}, false)

	// 1. Cancel inside the "verify" progress callback before activation.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := mgr.Install(ctx, "cancel-verify-tool", func(ev ProgressEvent) {
		if ev.Stage == "verify" {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled when canceled in verify stage, got %v", err)
	}
	installed, err := mgr.ListInstalled()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := installed["cancel-verify-tool"]; ok {
		t.Fatalf("canceled tool must not appear in ListInstalled, got %+v", installed)
	}
	for _, b := range recipe.Binaries {
		if _, err := os.Lstat(filepath.Join(toolsDir, "bin", b)); !os.IsNotExist(err) {
			t.Fatalf("expected no symlink for %s after verify-stage cancel, got err=%v", b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(toolsDir, "packages", "cancel-verify-tool")); !os.IsNotExist(err) {
		t.Fatalf("expected staged package dir cleaned up after cancel, got err=%v", err)
	}

	// 2. Cancel mid-activation (after first symlink is switched, before second) must roll back cleanly.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	linkedCount := 0
	mgr.linkBinaryFn = func(target, linkPath string) error {
		linkedCount++
		if err := atomicSymlink(target, linkPath); err != nil {
			return err
		}
		if linkedCount == 1 {
			cancel2()
		}
		return nil
	}
	_, err = mgr.Install(ctx2, "cancel-verify-tool", nil)
	mgr.linkBinaryFn = nil
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled during multi-binary activation, got %v", err)
	}
	for _, b := range recipe.Binaries {
		if _, err := os.Lstat(filepath.Join(toolsDir, "bin", b)); !os.IsNotExist(err) {
			t.Fatalf("expected symlink %s rolled back after mid-activation cancel, got err=%v", b, err)
		}
	}
	installed, _ = mgr.ListInstalled()
	if _, ok := installed["cancel-verify-tool"]; ok {
		t.Fatalf("mid-activation canceled tool must not appear in ListInstalled")
	}
}

func TestInstallPreservesRegularFilesUnmanagedSymlinksAndOtherRecipes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	fakeRuntime := filepath.Join(tmp, "fake-npm")
	if err := os.MkdirAll(fakeRuntime, 0755); err != nil {
		t.Fatal(err)
	}
	npmStub := filepath.Join(fakeRuntime, "npm")
	script := `#!/bin/sh
prefix=""
pkg=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--prefix" ]; then
    shift
    prefix="$1"
  else
    pkg="$1"
  fi
  shift
done
/bin/mkdir -p "$prefix/node_modules/.bin"
for b in tool-a tool-b shared-bin; do
  /bin/cat <<EOF > "$prefix/node_modules/.bin/$b"
#!/bin/sh
echo "$pkg:$b"
EOF
  /bin/chmod +x "$prefix/node_modules/.bin/$b"
done
`
	if err := os.WriteFile(npmStub, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	toolsDir := filepath.Join(tmp, "tools")
	binDir := filepath.Join(toolsDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	recipes := []Recipe{
		{
			ID:         "multi-a",
			Name:       "Multi A",
			Category:   "tool",
			Binaries:   []string{"tool-a", "tool-b"},
			Strategies: []Strategy{{Kind: StrategyNPMPrefix, Packages: []string{"pkg-multi-a"}}},
		},
		{
			ID:         "recipe-a",
			Name:       "Recipe A",
			Category:   "tool",
			Binaries:   []string{"shared-bin"},
			Strategies: []Strategy{{Kind: StrategyNPMPrefix, Packages: []string{"pkg-recipe-a"}}},
		},
		{
			ID:         "recipe-b",
			Name:       "Recipe B",
			Category:   "tool",
			Binaries:   []string{"shared-bin"},
			Strategies: []Strategy{{Kind: StrategyNPMPrefix, Packages: []string{"pkg-recipe-b"}}},
		},
	}
	t.Setenv("PATH", t.TempDir())
	resolver := toolpath.NewResolver(toolpath.ResolverConfig{
		ManagedBinDir:      binDir,
		ExtraPaths:         []string{fakeRuntime},
		DisableSystemProbe: true,
	})
	mgr := NewManager(toolsDir, resolver, recipes, false)

	// 1. Pre-existing regular file in bin/tool-a must never be overwritten or deleted.
	regFile := filepath.Join(binDir, "tool-a")
	const sentinel = "#!/bin/sh\necho user-regular-file\n"
	if err := os.WriteFile(regFile, []byte(sentinel), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Install(context.Background(), "multi-a", nil); err == nil || !strings.Contains(err.Error(), "non-symlink") {
		t.Fatalf("expected non-symlink conflict error, got %v", err)
	}
	st, err := os.Lstat(regFile)
	if err != nil || st.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected regular file preserved at %s, stat=%v err=%v", regFile, st, err)
	}
	if got, _ := os.ReadFile(regFile); string(got) != sentinel {
		t.Fatalf("regular file contents modified: got %q", string(got))
	}
	if _, err := os.Lstat(filepath.Join(binDir, "tool-b")); !os.IsNotExist(err) {
		t.Fatalf("expected tool-b untouched when preflight fails on tool-a, got err=%v", err)
	}

	// 2. Pre-existing unmanaged symlink in bin/tool-a must never be overwritten or deleted.
	if err := os.Remove(regFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/local/bin/user-custom-tool", regFile); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Install(context.Background(), "multi-a", nil); err == nil || !strings.Contains(err.Error(), "unmanaged symlink") {
		t.Fatalf("expected unmanaged symlink conflict error, got %v", err)
	}
	if target, err := os.Readlink(regFile); err != nil || target != "/usr/local/bin/user-custom-tool" {
		t.Fatalf("expected unmanaged symlink preserved, got target=%q err=%v", target, err)
	}
	_ = os.Remove(regFile)

	// 3. Cross-recipe binary collision: recipe-a installs shared-bin, recipe-b must be rejected
	// without disturbing recipe-a's symlink or installed state.
	if _, err := mgr.Install(context.Background(), "recipe-a", nil); err != nil {
		t.Fatalf("recipe-a install failed: %v", err)
	}
	if _, err := mgr.Install(context.Background(), "recipe-b", nil); err == nil || !strings.Contains(err.Error(), `managed by recipe "recipe-a"`) {
		t.Fatalf("expected conflict citing recipe-a, got %v", err)
	}
	out, err := exec.Command(filepath.Join(binDir, "shared-bin")).Output()
	if err != nil || strings.TrimSpace(string(out)) != "pkg-recipe-a:shared-bin" {
		t.Fatalf("recipe-a binary damaged after recipe-b conflict: out=%q err=%v", string(out), err)
	}
	installed, err := mgr.ListInstalled()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := installed["recipe-a"]; !ok {
		t.Fatal("expected recipe-a to remain installed")
	}
	if _, ok := installed["recipe-b"]; ok {
		t.Fatal("conflicting recipe-b must not be installed")
	}

	// 4. Mid-activation link failure and meta.json write failure both roll back v2 to v1 cleanly.
	v1Meta, err := mgr.Install(context.Background(), "multi-a", nil)
	if err != nil {
		t.Fatalf("multi-a v1 install failed: %v", err)
	}
	origLinkA, err := os.Readlink(filepath.Join(binDir, "tool-a"))
	if err != nil {
		t.Fatal(err)
	}
	origLinkB, err := os.Readlink(filepath.Join(binDir, "tool-b"))
	if err != nil {
		t.Fatal(err)
	}

	linkCalls := 0
	mgr.linkBinaryFn = func(target, linkPath string) error {
		linkCalls++
		if linkCalls == 2 {
			return errors.New("injected second link failure")
		}
		return atomicSymlink(target, linkPath)
	}
	if _, err := mgr.Install(context.Background(), "multi-a", nil); err == nil || !strings.Contains(err.Error(), "injected second link failure") {
		t.Fatalf("expected injected link failure, got %v", err)
	}
	mgr.linkBinaryFn = nil
	if got, _ := os.Readlink(filepath.Join(binDir, "tool-a")); got != origLinkA {
		t.Fatalf("expected tool-a rolled back to %q, got %q", origLinkA, got)
	}
	if got, _ := os.Readlink(filepath.Join(binDir, "tool-b")); got != origLinkB {
		t.Fatalf("expected tool-b unchanged at %q, got %q", origLinkB, got)
	}

	mgr.writeMetaFn = func(string, []byte, os.FileMode) error {
		return errors.New("injected meta commit failure")
	}
	if _, err := mgr.Install(context.Background(), "multi-a", nil); err == nil || !strings.Contains(err.Error(), "injected meta commit failure") {
		t.Fatalf("expected injected meta failure, got %v", err)
	}
	mgr.writeMetaFn = nil
	if got, _ := os.Readlink(filepath.Join(binDir, "tool-a")); got != origLinkA {
		t.Fatalf("expected tool-a rolled back after meta failure to %q, got %q", origLinkA, got)
	}
	if got, _ := os.Readlink(filepath.Join(binDir, "tool-b")); got != origLinkB {
		t.Fatalf("expected tool-b rolled back after meta failure to %q, got %q", origLinkB, got)
	}
	installed, _ = mgr.ListInstalled()
	if installed["multi-a"].ReleaseID != v1Meta.ReleaseID {
		t.Fatalf("expected ListInstalled still on v1 %s, got %+v", v1Meta.ReleaseID, installed["multi-a"])
	}
}

func TestInstallAndListToolsHonorRuntimeToolOverrides(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell stub test")
	}
	tmp := t.TempDir()
	overrideDir := filepath.Join(tmp, "custom-runtimes")
	if err := os.MkdirAll(overrideDir, 0755); err != nil {
		t.Fatal(err)
	}

	customNPM := filepath.Join(overrideDir, "my-custom-npm")
	npmScript := `#!/bin/sh
prefix=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--prefix" ]; then
    shift
    prefix="$1"
  fi
  shift
done
/bin/mkdir -p "$prefix/node_modules/.bin"
/bin/cat <<'EOF' > "$prefix/node_modules/.bin/pyright-langserver"
#!/bin/sh
echo "pyright-via-override"
EOF
/bin/chmod +x "$prefix/node_modules/.bin/pyright-langserver"
`
	if err := os.WriteFile(customNPM, []byte(npmScript), 0755); err != nil {
		t.Fatal(err)
	}
	customUV := filepath.Join(overrideDir, "my-custom-uv")
	customPy := filepath.Join(overrideDir, "my-custom-python")
	customGo := filepath.Join(overrideDir, "my-custom-go")
	for _, p := range []string{customUV, customPy, customGo} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	// Empty PATH and no ExtraPaths: runtimes exist ONLY via ToolOverrides!
	t.Setenv("PATH", t.TempDir())
	toolsDir := filepath.Join(tmp, "tools")
	resolver := toolpath.NewResolver(toolpath.ResolverConfig{
		ManagedBinDir:      filepath.Join(toolsDir, "bin"),
		DisableSystemProbe: true,
		ToolOverrides: map[string]string{
			"npm":    customNPM,
			"uv":     customUV,
			"python": customPy,
			"go":     customGo,
		},
	})
	recipes := []Recipe{
		{
			ID:         "npm-tool",
			Name:       "NPM Tool",
			Category:   "lsp",
			Binaries:   []string{"pyright-langserver"},
			Strategies: []Strategy{{Kind: StrategyNPMPrefix, Packages: []string{"pyright"}}},
		},
		{
			ID:         "uv-tool",
			Name:       "UV Tool",
			Category:   "tool",
			Binaries:   []string{"ruff"},
			Strategies: []Strategy{{Kind: StrategyUVVenv, Packages: []string{"ruff"}}},
		},
		{
			ID:         "py-tool",
			Name:       "Python Tool",
			Category:   "tool",
			Binaries:   []string{"pylsp"},
			Strategies: []Strategy{{Kind: StrategyPythonVenv, Packages: []string{"python-lsp-server"}}},
		},
		{
			ID:         "go-tool",
			Name:       "Go Tool",
			Category:   "lsp",
			Binaries:   []string{"gopls"},
			Strategies: []Strategy{{Kind: StrategyGoInstall, Packages: []string{"golang.org/x/tools/gopls@latest"}}},
		},
	}

	mgr := NewManager(toolsDir, resolver, recipes, false)
	want := map[string]StrategyKind{
		"npm-tool": StrategyNPMPrefix,
		"uv-tool":  StrategyUVVenv,
		"py-tool":  StrategyPythonVenv,
		"go-tool":  StrategyGoInstall,
	}
	for _, info := range mgr.ListTools() {
		if info.AvailableStrategy != want[info.Recipe.ID] {
			t.Fatalf("recipe %s: expected AvailableStrategy=%q via ToolOverrides, got %q (reason=%q)",
				info.Recipe.ID, want[info.Recipe.ID], info.AvailableStrategy, info.UnavailableReason)
		}
	}

	// Executing Install for npm-prefix must actually invoke tools.npm and activate the binary.
	meta, err := mgr.Install(context.Background(), "npm-tool", nil)
	if err != nil {
		t.Fatalf("Install via tools.npm override failed: %v", err)
	}
	if meta.Strategy != StrategyNPMPrefix {
		t.Fatalf("expected StrategyNPMPrefix, got %+v", meta)
	}
	res, err := resolver.Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "pyright-langserver"}})
	if err != nil || res.Source != toolpath.SourceManaged {
		t.Fatalf("expected managed pyright-langserver after install via tools.npm, got res=%+v err=%v", res, err)
	}
}

func TestInstallGitHubReleaseGHProxyRequiresTrustedSHA256(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable test")
	}
	var archive bytes.Buffer
	gzw := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gzw)
	body := []byte("#!/bin/sh\necho rg-proxy-test\n")
	if err := tw.WriteHeader(&tar.Header{
		Name: "ripgrep-14.1.0/rg",
		Mode: 0755,
		Size: int64(len(body)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gzw.Close()
	archiveBytes := archive.Bytes()
	sum := sha256.Sum256(archiveBytes)
	validSHA := hex.EncodeToString(sum[:])

	const assetURL = "https://github.com/BurntSushi/ripgrep/releases/download/14.1.0/rg.tar.gz"

	runCase := func(t *testing.T, recipeSHA, apiDigest string, proxyPayload []byte) ([]string, []string, error, *Manager) {
		t.Helper()
		var requestedURLs []string
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			requestedURLs = append(requestedURLs, u)
			switch u {
			case "https://api.github.com/repos/BurntSushi/ripgrep/releases/latest":
				asset := map[string]any{
					"name":                 "ripgrep-14.1.0-aarch64-apple-darwin.tar.gz",
					"browser_download_url": assetURL,
				}
				if apiDigest != "" {
					asset["digest"] = apiDigest
				}
				payload, _ := json.Marshal(map[string]any{
					"tag_name": "14.1.0",
					"assets":   []map[string]any{asset},
				})
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(payload)), Header: make(http.Header)}, nil
			case ghProxyPrefix + assetURL:
				data := archiveBytes
				if proxyPayload != nil {
					data = proxyPayload
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header)}, nil
			case assetURL:
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(archiveBytes)), Header: make(http.Header)}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header)}, nil
			}
		})

		toolsDir := filepath.Join(t.TempDir(), "tools")
		t.Setenv("PATH", t.TempDir())
		var shaMap map[string]string
		if recipeSHA != "" {
			shaMap = map[string]string{"darwin/arm64": recipeSHA}
		}
		recipe := Recipe{
			ID:       "ripgrep",
			Name:     "ripgrep",
			Category: "search",
			Binaries: []string{"rg"},
			Strategies: []Strategy{{
				Kind:          StrategyGitHubRelease,
				Repo:          "BurntSushi/ripgrep",
				AssetPatterns: map[string]string{"darwin/arm64": "ripgrep-*-aarch64-apple-darwin.tar.gz"},
				SHA256:        shaMap,
			}},
		}
		mgr := &Manager{
			ToolsDir:      toolsDir,
			Resolver:      toolpath.NewResolver(toolpath.ResolverConfig{ManagedBinDir: filepath.Join(toolsDir, "bin"), DisableSystemProbe: true}),
			UseGHProxy:    true,
			Recipes:       []Recipe{recipe},
			HTTPClient:    &http.Client{Transport: transport},
			GitHubAPIBase: "https://api.github.com",
			GOOS:          "darwin",
			GOARCH:        "arm64",
		}
		var msgs []string
		_, err := mgr.Install(context.Background(), "ripgrep", func(ev ProgressEvent) {
			msgs = append(msgs, ev.Message)
		})
		return requestedURLs, msgs, err, mgr
	}

	// 1. Without a trusted SHA-256 digest (neither pinned nor in GitHub API), gh-proxy must be bypassed.
	t.Run("bypasses gh-proxy when no trusted digest exists", func(t *testing.T) {
		urls, msgs, err, _ := runCase(t, "", "", nil)
		if err != nil {
			t.Fatalf("expected direct GitHub install to succeed, got %v", err)
		}
		for _, u := range urls {
			if strings.HasPrefix(u, ghProxyPrefix) {
				t.Fatalf("must not download unverified binary via gh-proxy, saw request %s", u)
			}
		}
		if !strings.Contains(strings.Join(msgs, "\n"), "bypassing gh-proxy") {
			t.Fatalf("expected progress message explaining gh-proxy bypass, got %v", msgs)
		}
	})

	// 2. Malformed/non-sha256 API digest is untrusted and must also bypass gh-proxy.
	t.Run("bypasses gh-proxy on untrusted non-sha256 digest", func(t *testing.T) {
		urls, _, err, _ := runCase(t, "", "md5:deadbeef", nil)
		if err != nil {
			t.Fatalf("expected direct fallback install to succeed, got %v", err)
		}
		for _, u := range urls {
			if strings.HasPrefix(u, ghProxyPrefix) {
				t.Fatalf("must not use gh-proxy with non-sha256 digest, saw request %s", u)
			}
		}
	})

	// 3. Trusted GitHub API sha256 digest allows gh-proxy and verifies payload before activation.
	t.Run("uses gh-proxy when official GitHub API supplies sha256 digest", func(t *testing.T) {
		urls, _, err, _ := runCase(t, "", "sha256:"+validSHA, nil)
		if err != nil {
			t.Fatalf("expected verified gh-proxy install to succeed, got %v", err)
		}
		usedProxy := false
		for _, u := range urls {
			if u == ghProxyPrefix+assetURL {
				usedProxy = true
			}
		}
		if !usedProxy {
			t.Fatalf("expected download via gh-proxy when API supplies sha256 digest, urls=%v", urls)
		}
	})

	// 4. Tampered bytes from gh-proxy are rejected before activation when verified against API or recipe digest.
	t.Run("rejects tampered gh-proxy payload before activation", func(t *testing.T) {
		_, _, err, mgr := runCase(t, "", "sha256:"+validSHA, []byte("tampered-archive-bytes"))
		if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
			t.Fatalf("expected SHA-256 mismatch error on tampered proxy response, got %v", err)
		}
		if installed, _ := mgr.ListInstalled(); len(installed) != 0 {
			t.Fatalf("tampered install must not activate tool, got %+v", installed)
		}
		if _, err := os.Lstat(filepath.Join(mgr.BinDir(), "rg")); !os.IsNotExist(err) {
			t.Fatalf("tampered install must not create bin symlink, err=%v", err)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
