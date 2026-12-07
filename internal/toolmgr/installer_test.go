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
	"io"
	"net/http"
	"os"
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
