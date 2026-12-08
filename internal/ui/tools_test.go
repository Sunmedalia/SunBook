package ui

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sunbook/internal/config"
	"sunbook/internal/toolmgr"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

func TestMissingLSPNotificationAndHotReloadExtraPathsRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission test")
	}
	a, _ := testApp(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("VIRTUAL_ENV", "")
	t.Setenv("CONDA_PREFIX", "")

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a.cfg.FilePath = cfgPath
	a.configureWorkspaceTools()

	pyFile := filepath.Join(a.root, "main.py")
	if err := os.WriteFile(pyFile, []byte("x = 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(pyFile); err != nil {
		t.Fatal(err)
	}

	waitUpdates(t, a, func() bool {
		return !a.starting["python"] && a.serverErrors["python"] != ""
	})
	if !a.serverMissing["python"] {
		t.Fatalf("expected serverMissing[python]=true, got err=%q", a.serverErrors["python"])
	}
	if !strings.Contains(a.message, "Tools: Manage Language Servers & Tools") {
		t.Fatalf("expected actionable missing-LSP notification, got %q", a.message)
	}

	// Place a stub basedpyright-langserver (fallback) into a custom extraPaths dir
	// and hot-reload config.json; SunBook should clear serverMissing and attempt start.
	extraDir := filepath.Join(t.TempDir(), "custom-bin")
	if err := os.MkdirAll(extraDir, 0755); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(extraDir, "basedpyright-langserver")
	// Exits immediately with non-zero so we can verify resolution hit (non-NotFound error).
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveExtraPaths(cfgPath, []string{extraDir}); err != nil {
		t.Fatal(err)
	}
	if !a.reloadConfigFromDisk(true, false) {
		t.Fatal("expected config reload to detect extraPaths change")
	}
	res, err := a.workspace().ResolveTool(context.Background(), toolpath.ResolveRequest{
		Primary:           toolpath.Candidate{Command: "pyright-langserver", Args: []string{"--stdio"}},
		Fallbacks:         []toolpath.Candidate{{Command: "basedpyright-langserver", Args: []string{"--stdio"}}},
		WorkspaceRoot:     a.root,
		Trusted:           true,
		AllowProjectLocal: true,
	})
	if err != nil {
		t.Fatalf("expected fallback resolution via extraPaths, got %v", err)
	}
	if res.Path != stub || !res.UsedFallback || res.Source != toolpath.SourceExtraPath {
		t.Fatalf("unexpected resolution: %+v", res)
	}
}

func TestProjectLocalRuffRespectsWorkspaceTrust(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission test")
	}
	a, _ := testApp(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("VIRTUAL_ENV", "")
	t.Setenv("CONDA_PREFIX", "")

	venvBin := filepath.Join(a.root, ".venv", "bin")
	if err := os.MkdirAll(venvBin, 0755); err != nil {
		t.Fatal(err)
	}
	ruffPath := filepath.Join(venvBin, "ruff")
	if err := os.WriteFile(ruffPath, []byte("#!/bin/sh\necho 'formatted = 1'\n"), 0755); err != nil {
		t.Fatal(err)
	}

	// Read-only / untrusted workspace must NOT execute project-local .venv/bin/ruff.
	a.readOnly = true
	if _, err := a.workspace().FormatRuffWithOptions(context.Background(), a.root, filepath.Join(a.root, "a.py"), "a=1\n", a.currentToolExecOptions()); err == nil {
		t.Fatal("expected FormatRuff to refuse .venv/bin/ruff in untrusted/read-only workspace")
	}

	// Trusted writable workspace resolves .venv/bin/ruff automatically.
	a.readOnly = false
	out, err := a.workspace().FormatRuffWithOptions(context.Background(), a.root, filepath.Join(a.root, "a.py"), "a=1\n", a.currentToolExecOptions())
	if err != nil {
		t.Fatalf("expected trusted FormatRuff to succeed: %v", err)
	}
	if strings.TrimSpace(out) != "formatted = 1" {
		t.Fatalf("unexpected formatted output: %q", out)
	}
}

func TestToolsManagerModalAndCatalogOptionsPersistence(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a.cfg.FilePath = cfgPath
	a.configureWorkspaceTools()

	// Open Tools & Language Servers modal and wait for async probe completion.
	a.openToolsManager()
	waitUpdates(t, a, func() bool {
		return a.modal != nil && len(a.modal.Items) >= 4
	})
	if a.modal == nil || !strings.Contains(a.modal.Title, "Tools & Language Servers") {
		t.Fatalf("expected Tools & Language Servers modal, got %+v", a.modal)
	}

	// Open Install Catalog & Probe Options modal and toggle built-in catalog + recipe.
	a.openToolCatalogOptions()
	if a.modal == nil || !strings.Contains(a.modal.Title, "Install Catalog") {
		t.Fatalf("expected Install Catalog modal, got %+v", a.modal)
	}
	// Toggle Built-in Install Catalog (item 0).
	a.modal.Items[0].Action()
	if !a.cfg.ToolCatalogDisableBuiltin {
		t.Fatal("expected ToolCatalogDisableBuiltin to toggle true")
	}
	// Toggle back so built-in recipes appear, then disable one recipe ("clangd").
	a.modal.Items[0].Action()
	if a.cfg.ToolCatalogDisableBuiltin {
		t.Fatal("expected ToolCatalogDisableBuiltin to toggle false")
	}

	toggledClangd := false
	for _, it := range a.modal.Items {
		if strings.Contains(it.Label, "Recipe: clangd") {
			it.Action()
			toggledClangd = true
			break
		}
	}
	if !toggledClangd {
		t.Fatal("expected clangd recipe toggle in Install Catalog modal")
	}
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload config after catalog toggle failed: %v", err)
	}
	if rc, ok := reloaded.ToolRecipes["clangd"]; !ok || rc.Disabled == nil || !*rc.Disabled {
		t.Fatalf("expected clangd disabled persisted in config.json, got %+v", reloaded.ToolRecipes)
	}

	// Verify custom recipe added via config.json loads cleanly into manager catalog.
	reloaded.ToolRecipes["my-lsp"] = toolmgr.RecipeConfig{
		Name:     "My Custom LSP",
		Category: "lsp",
		Binaries: []string{"my-lsp"},
		Strategies: []toolmgr.Strategy{
			{Kind: toolmgr.StrategyNPMPrefix, Packages: []string{"my-lsp"}},
		},
	}
	if err := config.SaveToolRecipes(cfgPath, reloaded.ToolRecipes); err != nil {
		t.Fatal(err)
	}
	if !a.reloadConfigFromDisk(true, false) {
		t.Fatal("expected reloadConfigFromDisk to detect custom toolRecipes")
	}
	active, err := a.cfg.EffectiveToolRecipes()
	if err != nil {
		t.Fatal(err)
	}
	foundCustom := false
	for _, r := range active {
		if r.ID == "my-lsp" {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatal("expected custom recipe my-lsp in EffectiveToolRecipes")
	}
}

func TestDaemonAttachToolEnvUpdatesResolver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission test")
	}
	a, _ := testApp(t)
	t.Setenv("PATH", t.TempDir())
	clientDir := filepath.Join(t.TempDir(), "attached-env-bin")
	if err := os.MkdirAll(clientDir, 0755); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(clientDir, "pyright-langserver")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}

	// Simulate daemon attach receiving client ToolEnv.
	r := a.workspace().ToolResolver()
	if r == nil {
		t.Fatal("expected non-nil local tool resolver")
	}
	if !r.SetClientEnv(map[string]string{"PATH": clientDir}) {
		t.Fatal("expected SetClientEnv to detect change")
	}
	res, err := a.workspace().ResolveTool(context.Background(), toolpath.ResolveRequest{
		Primary: toolpath.Candidate{Command: "pyright-langserver"},
	})
	if err != nil || res.Path != binPath || res.Source != toolpath.SourceEnvPATH {
		t.Fatalf("expected attached client PATH to resolve pyright-langserver, got res=%+v err=%v", res, err)
	}
}

type fakeRemoteTargetBackend struct {
	*workspace.LocalBackend
	target workspace.Target
}

func (b *fakeRemoteTargetBackend) Target() workspace.Target { return b.target }
func (b *fakeRemoteTargetBackend) TrustKey(dir string) string {
	return "ssh://" + b.target.Authority() + filepath.ToSlash(filepath.Clean(dir))
}

func TestRemoteToggleServerDisabledPersistsExplicitFalseAcrossReload(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"servers":{"python":{"disabled":true}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	a.cfg = loaded
	a.readOnly = true // prevent spawning a real pyright subprocess during unit test
	a.ws = &fakeRemoteTargetBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target: workspace.Target{
			IsRemote:    true,
			Host:        "devbox",
			DisplayHost: "devbox",
		},
	}

	if !a.cfg.EffectiveServerForHost("devbox", "python").Disabled {
		t.Fatal("expected python to start disabled on devbox via global config")
	}

	// Re-enable python on devbox only; global python must stay disabled.
	a.toggleServerDisabled("python", false)
	if a.cfg.EffectiveServerForHost("devbox", "python").Disabled {
		t.Fatal("expected python enabled on devbox after toggleServerDisabled(false)")
	}
	if !a.cfg.Servers["python"].Disabled {
		t.Fatal("expected global servers.python.disabled to remain true")
	}

	// Reload from disk and verify explicit false persisted.
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.EffectiveServerForHost("devbox", "python").Disabled {
		t.Fatal("expected devbox python re-enable to persist across config.Load")
	}
	a.reloadConfigFromDisk(true, false)
	if a.cfg.EffectiveServerForHost("devbox", "python").Disabled {
		t.Fatal("expected devbox python to remain enabled after reloadConfigFromDisk")
	}

	// Toggle back to disabled on devbox.
	a.toggleServerDisabled("python", true)
	reloaded2, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded2.EffectiveServerForHost("devbox", "python").Disabled {
		t.Fatal("expected devbox python disabled after toggling back to true")
	}
}

func TestDaemonToolEnvPreservedAcrossSSHSwitchAndDisconnect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission test")
	}
	a, _ := testApp(t)
	t.Setenv("PATH", t.TempDir())

	dir1 := filepath.Join(t.TempDir(), "attached-term-1")
	dir2 := filepath.Join(t.TempDir(), "attached-term-2")
	for _, d := range []string{dir1, dir2} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	tool1 := filepath.Join(dir1, "attached-tool-1")
	tool2 := filepath.Join(dir2, "attached-tool-2")
	for _, p := range []string{tool1, tool2} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Daemon client attaches while local workspace is active.
	a.attachClient(AttachEvent{
		Screen:  newDetachedScreen(110, 32),
		ToolEnv: map[string]string{"PATH": dir1},
	})
	res, err := a.localToolResolver().Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "attached-tool-1"}})
	if err != nil || res.Path != tool1 {
		t.Fatalf("expected attached-tool-1 on local resolver after attach, got res=%+v err=%v", res, err)
	}

	// 2. Switch to a remote SSH workspace: localToolResolver must retain ToolEnv.
	a.ws = &fakeRemoteTargetBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target: workspace.Target{
			IsRemote:    true,
			Host:        "devbox",
			DisplayHost: "devbox",
		},
	}
	a.configureWorkspaceTools()
	res, err = a.localToolResolver().Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "attached-tool-1"}})
	if err != nil || res.Path != tool1 {
		t.Fatalf("expected attached-tool-1 still resolvable while remote workspace is active, got res=%+v err=%v", res, err)
	}

	// 3. New daemon client attaches while remote workspace is active with updated ToolEnv.
	a.attachClient(AttachEvent{
		Screen:  newDetachedScreen(110, 32),
		ToolEnv: map[string]string{"PATH": dir2},
	})
	res, err = a.localToolResolver().Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "attached-tool-2"}})
	if err != nil || res.Path != tool2 {
		t.Fatalf("expected updated attached-tool-2 accepted while remote workspace is active, got res=%+v err=%v", res, err)
	}

	// 4. Disconnect from SSH back to local workspace: new LocalBackend must keep ToolEnv.
	a.disconnectRemote()
	if a.isRemote() {
		t.Fatal("expected local workspace after disconnectRemote")
	}
	res, err = a.workspace().ResolveTool(context.Background(), toolpath.ResolveRequest{
		Primary: toolpath.Candidate{Command: "attached-tool-2"},
	})
	if err != nil || res.Path != tool2 {
		t.Fatalf("expected attached-tool-2 preserved on local workspace after disconnectRemote, got res=%+v err=%v", res, err)
	}
}

func TestSSHHostOverridesKeyedByHostAliasNotAuthority(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	raw := `{
		"ssh": {
			"hosts": {
				"devbox": {
					"extraPaths": ["/srv/devbox/bin"],
					"tools": {"rg": "/srv/devbox/bin/rg"},
					"servers": {
						"python": {"command": "/srv/devbox/bin/basedpyright-langserver", "args": ["--stdio"]}
					}
				}
			}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	a.cfg = loaded
	a.readOnly = true
	a.ws = &fakeRemoteTargetBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target: workspace.Target{
			IsRemote:    true,
			Host:        "devbox",
			DisplayHost: "alice@devbox:2222",
			User:        "alice",
			Port:        2222,
		},
	}

	// Verify target keeps full authority for display/trust while HostKey uses SSH alias.
	if got := a.workspace().Target().Authority(); got != "alice@devbox:2222" {
		t.Fatalf("expected Authority()=alice@devbox:2222, got %q", got)
	}
	if got := a.workspace().Target().HostKey(); got != "devbox" {
		t.Fatalf("expected HostKey()=devbox, got %q", got)
	}
	if got := a.trustKey("/srv/proj"); !strings.Contains(got, "alice@devbox:2222") {
		t.Fatalf("expected trustKey to keep full authority, got %q", got)
	}

	// 1. currentToolExecOptions resolves ssh.hosts.devbox extraPaths and tools overrides.
	execOpts := a.currentToolExecOptions()
	if len(execOpts.ExtraPaths) != 1 || execOpts.ExtraPaths[0] != "/srv/devbox/bin" {
		t.Fatalf("expected devbox extraPaths applied for alice@devbox:2222, got %+v", execOpts.ExtraPaths)
	}
	if execOpts.ToolOverrides["rg"] != "/srv/devbox/bin/rg" {
		t.Fatalf("expected devbox tools.rg applied for alice@devbox:2222, got %+v", execOpts.ToolOverrides)
	}

	// 2. resolveLanguage uses ssh.hosts.devbox python server instead of falling back to global pyright.
	rl, ok := a.resolveLanguage("/srv/proj/main.py")
	if !ok || rl.Server.Command != "/srv/devbox/bin/basedpyright-langserver" {
		t.Fatalf("expected devbox python server for alice@devbox:2222, got ok=%v rl=%+v", ok, rl)
	}

	// 3. Tools Manager writes (e.g. toggleServerDisabled) target ssh.hosts.devbox, NOT ssh.hosts["alice@devbox:2222"].
	a.toggleServerDisabled("python", true)
	if _, wrongKey := a.cfg.SSH.Hosts["alice@devbox:2222"]; wrongKey {
		t.Fatal("toggleServerDisabled must not create ssh.hosts entry keyed by user@host:port")
	}
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.EffectiveServerForHost("devbox", "python").Disabled {
		t.Fatal("expected python disabled under ssh.hosts.devbox after save & reload")
	}
	a.reloadConfigFromDisk(true, false)
	rl2, ok := a.resolveLanguage("/srv/proj/main.py")
	if !ok || !rl2.Server.Disabled {
		t.Fatalf("expected reloaded devbox python server to remain disabled, got ok=%v rl=%+v", ok, rl2)
	}
}

func TestToolsManagerListsCustomMultiLSPAndFormatters(t *testing.T) {
	a, _ := testApp(t)
	a.setToolProbeDisabled(true)
	a.cfg.Servers["ruff-lsp"] = config.Server{
		Command:    "ruff-custom-lsp-bin",
		Extensions: []string{".py"},
		LanguageID: "python",
	}
	a.cfg.Formatters["prettier"] = config.FormatterConfig{
		Command: "prettier-custom-fmt-bin",
		Args:    []string{"--stdin-filepath", "${file}"},
	}

	a.openToolsManager()
	waitUpdates(t, a, func() bool {
		if a.modal == nil {
			return false
		}
		for _, it := range a.modal.Items {
			if strings.Contains(it.Label, "ruff-lsp") {
				return true
			}
		}
		return false
	})

	foundLSP := false
	foundFormatter := false
	for _, it := range a.modal.Items {
		if strings.Contains(it.Label, "LSP: ruff-lsp") {
			foundLSP = true
		}
		if strings.Contains(it.Label, "Formatter: prettier") {
			foundFormatter = true
		}
	}
	if !foundLSP {
		t.Fatalf("Tools & Language Servers missing custom Multi-LSP server ruff-lsp: %+v", a.modal.Items)
	}
	if !foundFormatter {
		t.Fatalf("Tools & Language Servers missing custom external formatter prettier: %+v", a.modal.Items)
	}
}
