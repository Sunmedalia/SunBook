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
		},
		"ssh": {
			"extraPaths": ["/srv/shared/bin"],
			"hosts": {
				"devbox": {
					"extraPaths": ["/home/dev/bin"],
					"tools": {"ruff": "/home/dev/.venv/bin/ruff"},
					"servers": {"python": {"command": "/home/dev/.venv/bin/basedpyright-langserver", "args": ["--stdio"]}}
				}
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
	hostPaths := c.EffectiveExtraPathsForHost("devbox")
	if len(hostPaths) != 3 || hostPaths[0] != "/home/dev/bin" || hostPaths[1] != "/srv/shared/bin" || hostPaths[2] != "/custom/bin" {
		t.Fatalf("unexpected host extraPaths order: %v", hostPaths)
	}
	hostTools := c.EffectiveToolsForHost("devbox")
	if hostTools["ruff"] != "/home/dev/.venv/bin/ruff" {
		t.Fatalf("expected host tool override, got %+v", hostTools)
	}
	hostPy := c.EffectiveServerForHost("devbox", "python")
	if hostPy.Command != "/home/dev/.venv/bin/basedpyright-langserver" || len(hostPy.Fallbacks) != 0 {
		t.Fatalf("unexpected host python server: %+v", hostPy)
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
	r := toolpath.NewResolver(c.ToolResolverConfig("", true))
	out := DoctorWithOptions(c, DoctorOptions{
		WorkspaceRoot: ws,
		Trusted:       true,
		Resolver:      r,
	})
	if !strings.Contains(out, fbPath) || !strings.Contains(out, "[project: .venv/bin]") || !strings.Contains(out, "fallback: basedpyright-langserver") {
		t.Fatalf("DoctorWithOptions output missing fallback/tier details:\n%s", out)
	}
}

func TestSSHHostServerDisabledTriStateAndReload(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	raw := `{
		"servers": {
			"python": {"disabled": true}
		},
		"ssh": {
			"hosts": {
				"inherit-host": {
					"servers": {
						"python": {"args": ["--stdio"]}
					}
				},
				"enable-host": {
					"servers": {
						"python": {"disabled": false}
					}
				},
				"disable-go": {
					"servers": {
						"go": {"disabled": true}
					}
				}
			}
		}
	}`
	if err := os.WriteFile(p, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	// Global python is disabled.
	if !c.EffectiveServerForHost("", "python").Disabled {
		t.Fatal("expected local/global python server to be disabled")
	}
	// Host omitting disabled inherits global disabled=true.
	if !c.EffectiveServerForHost("inherit-host", "python").Disabled {
		t.Fatal("expected inherit-host python server to inherit global disabled=true")
	}
	// Host setting disabled=false explicitly re-enables python while inheriting command.
	reEnabled := c.EffectiveServerForHost("enable-host", "python")
	if reEnabled.Disabled || reEnabled.Command != "pyright-langserver" {
		t.Fatalf("expected enable-host python to be re-enabled with default command, got %+v", reEnabled)
	}
	// Host setting disabled=true disables globally enabled gopls.
	if !c.EffectiveServerForHost("disable-go", "go").Disabled {
		t.Fatal("expected disable-go go server to be disabled")
	}

	// Round-trip through SaveSSHConfig + Load must preserve explicit "disabled": false.
	if err := SaveSSHConfig(p, c.SSH); err != nil {
		t.Fatalf("SaveSSHConfig failed: %v", err)
	}
	savedRaw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(savedRaw), `"disabled": false`) {
		t.Fatalf("expected saved config.json to retain explicit \"disabled\": false, got:\n%s", string(savedRaw))
	}
	reloaded, err := Load(p)
	if err != nil {
		t.Fatalf("reload Load failed: %v", err)
	}
	if reloaded.EffectiveServerForHost("enable-host", "python").Disabled {
		t.Fatal("expected enable-host python to remain enabled after SaveSSHConfig + Load")
	}
	if !reloaded.EffectiveServerForHost("inherit-host", "python").Disabled {
		t.Fatal("expected inherit-host python to remain disabled after SaveSSHConfig + Load")
	}
}

func TestSSHHostServerEmptyArgsPreservedAcrossRecentSaveAndReload(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	raw := `{
		"ssh": {
			"hosts": {
				"pylsp-host": {
					"servers": {
						"python": {"command": "pylsp", "args": []}
					}
				},
				"inherit-host": {
					"servers": {
						"python": {"command": "pyright-langserver"}
					}
				}
			}
		}
	}`
	if err := os.WriteFile(p, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	pylspSrv := c.EffectiveServerForHost("pylsp-host", "python")
	if pylspSrv.Command != "pylsp" || len(pylspSrv.Args) != 0 {
		t.Fatalf("expected pylsp with empty args on initial load, got %+v", pylspSrv)
	}
	inheritSrv := c.EffectiveServerForHost("inherit-host", "python")
	if len(inheritSrv.Args) != 1 || inheritSrv.Args[0] != "--stdio" {
		t.Fatalf("expected omitted args to inherit --stdio, got %+v", inheritSrv)
	}

	// Simulate recordRecentRemote saving SSH config on connect.
	c.SSH.RecentTargets = append(c.SSH.RecentTargets, SSHRecentTarget{
		Host: "pylsp-host",
		Path: "/srv/app",
	})
	if err := SaveSSHConfig(p, c.SSH); err != nil {
		t.Fatalf("SaveSSHConfig failed: %v", err)
	}
	savedRaw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(savedRaw), `"args": []`) {
		t.Fatalf("expected saved config.json to retain explicit \"args\": [], got:\n%s", string(savedRaw))
	}

	reloaded, err := Load(p)
	if err != nil {
		t.Fatalf("reload Load failed: %v", err)
	}
	reloadedPylsp := reloaded.EffectiveServerForHost("pylsp-host", "python")
	if reloadedPylsp.Command != "pylsp" || len(reloadedPylsp.Args) != 0 {
		t.Fatalf("expected pylsp empty args preserved after recent-target save + reload, got %+v", reloadedPylsp)
	}
	reloadedInherit := reloaded.EffectiveServerForHost("inherit-host", "python")
	if len(reloadedInherit.Args) != 1 || reloadedInherit.Args[0] != "--stdio" {
		t.Fatalf("expected omitted args to still inherit --stdio after reload, got %+v", reloadedInherit)
	}
}

func TestSSHHostServerEmptyFallbacksClearsInheritedAndSurvivesReload(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	raw := `{
		"ssh": {
			"hosts": {
				"no-fb": {
					"servers": {
						"python": {"fallbacks": []}
					}
				},
				"inherit-fb": {
					"servers": {
						"python": {"args": ["--stdio"]}
					}
				},
				"custom-fb": {
					"servers": {
						"python": {"fallbacks": [{"command": "my-py-lsp", "args": ["--stdio"]}]}
					}
				}
			}
		}
	}`
	if err := os.WriteFile(p, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	noFB := c.EffectiveServerForHost("no-fb", "python")
	if noFB.Command != "pyright-langserver" || len(noFB.Fallbacks) != 0 {
		t.Fatalf("expected explicit fallbacks: [] to clear inherited python fallbacks while keeping command, got %+v", noFB)
	}
	inheritFB := c.EffectiveServerForHost("inherit-fb", "python")
	if len(inheritFB.Fallbacks) < 2 {
		t.Fatalf("expected omitted fallbacks to inherit default python fallbacks, got %+v", inheritFB)
	}
	customFB := c.EffectiveServerForHost("custom-fb", "python")
	if len(customFB.Fallbacks) != 1 || customFB.Fallbacks[0].Command != "my-py-lsp" {
		t.Fatalf("expected custom fallback preserved, got %+v", customFB)
	}

	// SaveSSHConfig + Load round-trip must preserve explicit "fallbacks": [].
	if err := SaveSSHConfig(p, c.SSH); err != nil {
		t.Fatalf("SaveSSHConfig failed: %v", err)
	}
	savedRaw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(savedRaw), `"fallbacks": []`) {
		t.Fatalf("expected saved config.json to retain explicit \"fallbacks\": [], got:\n%s", string(savedRaw))
	}

	reloaded, err := Load(p)
	if err != nil {
		t.Fatalf("reload Load failed: %v", err)
	}
	if got := reloaded.EffectiveServerForHost("no-fb", "python"); len(got.Fallbacks) != 0 {
		t.Fatalf("expected no-fb fallbacks to remain empty after SaveSSHConfig + Load, got %+v", got)
	}
	if got := reloaded.EffectiveServerForHost("inherit-fb", "python"); len(got.Fallbacks) < 2 {
		t.Fatalf("expected inherit-fb fallbacks to still inherit after reload, got %+v", got)
	}
	if got := reloaded.EffectiveServerForHost("custom-fb", "python"); len(got.Fallbacks) != 1 || got.Fallbacks[0].Command != "my-py-lsp" {
		t.Fatalf("expected custom-fb fallbacks preserved after reload, got %+v", got)
	}
}

func TestRelativeToolOverrideRejectedConsistentlyInConfigAndDoctor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission test")
	}
	// 1. config.Load rejects relative overrides for non-project-local tools (global & per-SSH-host).
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"tools":{"rg":"./bin/rg"}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "relative paths are not allowed") {
		t.Fatalf("expected Load to reject relative tools.rg, got %v", err)
	}
	if err := os.WriteFile(p, []byte(`{"ssh":{"hosts":{"devbox":{"tools":{"git":"bin/git"}}}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "relative paths are not allowed") {
		t.Fatalf("expected Load to reject relative ssh.hosts.devbox.tools.git, got %v", err)
	}

	// Bare command names, ~/paths, absolute paths, and project-local ruff remain valid.
	if err := os.WriteFile(p, []byte(`{"tools":{"rg":"custom-rg","git":"~/bin/git","ssh":"/usr/bin/ssh","ruff":"./.venv/bin/ruff"}}`), 0644); err != nil {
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
	r := toolpath.NewResolver(c.ToolResolverConfig("", true))
	out := DoctorWithOptions(c, DoctorOptions{
		WorkspaceRoot: ws,
		Trusted:       true,
		Resolver:      r,
	})
	if !strings.Contains(out, "rg                          MISSING") {
		t.Fatalf("expected DoctorWithOptions to report relative tools.rg as MISSING (matching execution), got:\n%s", out)
	}
}
