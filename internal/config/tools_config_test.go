package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sunbook/internal/toolmgr"
	"sunbook/internal/toolpath"
)

func TestServerFallbacksAndOverrideSemantics(t *testing.T) {
	// Setting only python.settings keeps built-in command AND built-in fallbacks.
	p1 := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p1, []byte(`{"servers":{"python":{"settings":{"python":{"analysis":{"typeCheckingMode":"strict"}}}}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	c1, err := Load(p1)
	if err != nil {
		t.Fatal(err)
	}
	if c1.Servers["python"].Command != "pyright-langserver" || len(c1.Servers["python"].Fallbacks) < 2 {
		t.Fatalf("expected built-in python fallbacks preserved, got %+v", c1.Servers["python"])
	}

	// Explicitly overriding python.command clears default fallbacks unless fallbacks are also specified.
	p2 := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p2, []byte(`{"servers":{"python":{"command":"/opt/custom-pyright"}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	c2, err := Load(p2)
	if err != nil {
		t.Fatal(err)
	}
	if c2.Servers["python"].Command != "/opt/custom-pyright" || len(c2.Servers["python"].Fallbacks) != 0 {
		t.Fatalf("expected default fallbacks cleared when command explicitly overridden, got %+v", c2.Servers["python"])
	}
}

func TestToolConfigValidationAndRecipes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"toolProbeShell":"bogus"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("expected invalid toolProbeShell to fail")
	}

	if err := os.WriteFile(p, []byte(`{"toolRecipes":{"Bad/ID":{"binaries":["x"],"strategies":[{"kind":"npm-prefix","packages":["x"]}]}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("expected invalid toolRecipes to fail")
	}

	valid := `{
		"extraPaths": ["/custom/bin"],
		"tools": {"ruff": "/opt/ruff"},
		"toolProbeShell": "interactive",
		"toolDetectMason": false,
		"toolRecipes": {
			"clangd": {"disabled": true},
			"yaml-ls": {
				"name": "YAML LS",
				"category": "lsp",
				"binaries": ["yaml-language-server"],
				"strategies": [{"kind": "npm-prefix", "packages": ["yaml-language-server"]}]
			}
		}
	}`
	if err := os.WriteFile(p, []byte(valid), 0644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatalf("valid tool config failed to load: %v", err)
	}
	if c.EffectiveToolProbeShell() != toolpath.ShellProbeInteractive || c.EffectiveToolDetectMason() {
		t.Fatalf("unexpected probe settings: shell=%s mason=%v", c.EffectiveToolProbeShell(), c.EffectiveToolDetectMason())
	}
	if len(c.ExtraPaths) != 1 || c.ExtraPaths[0] != "/custom/bin" {
		t.Fatalf("unexpected extraPaths: %v", c.ExtraPaths)
	}
	if tools := c.EffectiveTools(); tools["ruff"] != "/opt/ruff" {
		t.Fatalf("expected tool override, got %+v", tools)
	}
	recipes, err := c.EffectiveToolRecipes()
	if err != nil {
		t.Fatalf("EffectiveToolRecipes failed: %v", err)
	}
	hasYAML := false
	for _, r := range recipes {
		if r.ID == "clangd" {
			t.Fatal("disabled clangd should not appear in EffectiveToolRecipes")
		}
		if r.ID == "yaml-ls" {
			hasYAML = true
		}
	}
	if !hasYAML {
		t.Fatal("custom yaml-ls recipe missing from EffectiveToolRecipes")
	}
}

func TestSaveToolSettingsRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := SaveExtraPaths(p, []string{"~/my-bin"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveTools(p, map[string]string{"ruff": "/opt/ruff"}); err != nil {
		t.Fatal(err)
	}
	if err := SaveToolRecipes(p, map[string]toolmgr.RecipeConfig{
		"clangd": {Disabled: BoolPtr(true)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := SaveToolCatalogDisableBuiltin(p, false); err != nil {
		t.Fatal(err)
	}
	if err := SaveToolProbeShell(p, toolpath.ShellProbeOff); err != nil {
		t.Fatal(err)
	}
	if err := SaveToolDetectMason(p, false); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ExtraPaths) != 1 || c.ExtraPaths[0] != "~/my-bin" || c.Tools["ruff"] != "/opt/ruff" || c.EffectiveToolProbeShell() != toolpath.ShellProbeOff || c.EffectiveToolDetectMason() {
		t.Fatalf("roundtrip mismatch: %+v", c)
	}
	if c.ToolRecipes["clangd"].Disabled == nil || !*c.ToolRecipes["clangd"].Disabled {
		t.Fatalf("expected clangd disabled recipe preserved, got %+v", c.ToolRecipes)
	}
}

func TestDoctorWithOptionsReportsTierAndFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission test")
	}
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "project")
	venvBin := filepath.Join(ws, ".venv", "bin")
	if err := os.MkdirAll(venvBin, 0755); err != nil {
		t.Fatal(err)
	}
	fbPath := filepath.Join(venvBin, "basedpyright-langserver")
	if err := os.WriteFile(fbPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("VIRTUAL_ENV", "")
	t.Setenv("CONDA_PREFIX", "")

	c := Default()
	c.FilePath = filepath.Join(tmp, "config.json")
	r := toolpath.NewResolver(c.ToolResolverConfig(true))
	out := DoctorWithOptions(c, DoctorOptions{
		WorkspaceRoot: ws,
		Trusted:       true,
		Resolver:      r,
	})
	if !strings.Contains(out, fbPath) || !strings.Contains(out, "[project: .venv/bin]") || !strings.Contains(out, "fallback: basedpyright-langserver") {
		t.Fatalf("DoctorWithOptions output missing fallback/tier details:\n%s", out)
	}
}

func TestRelativeToolOverrideRejectedConsistentlyInConfigAndDoctor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission test")
	}
	// 1. config.Load rejects relative overrides for non-project-local tools.
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"tools":{"rg":"./bin/rg"}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "relative paths are not allowed") {
		t.Fatalf("expected Load to reject relative tools.rg, got %v", err)
	}

	// Bare command names, ~/paths, absolute paths, and project-local ruff remain valid.
	if err := os.WriteFile(p, []byte(`{"tools":{"rg":"custom-rg","git":"~/bin/git","ruff":"./.venv/bin/ruff"}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err != nil {
		t.Fatalf("expected valid tools overrides to load cleanly, got %v", err)
	}

	// 2. Even if constructed directly in memory, DoctorWithOptions must reject relative tools.rg
	// so diagnostics match search.Run / search.ListFiles execution.
	ws := filepath.Join(t.TempDir(), "ws")
	relBinDir := filepath.Join(ws, "bin")
	if err := os.MkdirAll(relBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relBinDir, "rg"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("VIRTUAL_ENV", "")
	t.Setenv("CONDA_PREFIX", "")

	c := Default()
	c.Tools = map[string]string{"rg": "./bin/rg"}
	r := toolpath.NewResolver(c.ToolResolverConfig(true))
	out := DoctorWithOptions(c, DoctorOptions{
		WorkspaceRoot: ws,
		Trusted:       true,
		Resolver:      r,
	})
	if !strings.Contains(out, "rg                          MISSING") {
		t.Fatalf("expected DoctorWithOptions to report relative tools.rg as MISSING (matching execution), got:\n%s", out)
	}
}
