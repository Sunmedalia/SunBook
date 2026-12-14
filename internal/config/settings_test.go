package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sunbook/internal/plugin"
	"sunbook/internal/terminal"
	"testing"
)

func TestIconSettingsPreserveThemeAndUnrelatedValuesAcrossReloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	initial := `{"tabSize":2,"shell":"/bin/sh","future":{"enabled":true},"theme":{"name":"nord","accent":"#123456"}}`
	if err := os.WriteFile(path, []byte(initial), 0640); err != nil {
		t.Fatal(err)
	}
	for _, files := range []string{"auto", "nerd", "classic", "expressive"} {
		for _, buttons := range []string{"auto", "ascii", "unicode", "nerd"} {
			if err := SaveIcons(path, files, buttons); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil || cfg.FileIcons != files || cfg.ActivityIcons != buttons || cfg.TabSize != 2 || cfg.Shell != "/bin/sh" || cfg.Theme.Name != "nord" || cfg.Theme.Accent != "#123456" {
				t.Fatal("icons did not persist independently of other settings", cfg, err)
			}
		}
	}
	if err := SaveTheme(path, "github-light"); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.FileIcons != "expressive" || cfg.ActivityIcons != "nerd" || cfg.Theme.Name != "github-light" {
		t.Fatal("theme save replaced icon settings", cfg, err)
	}
	data, _ := os.ReadFile(path)
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil || len(values["future"]) == 0 {
		t.Fatal("icon settings dropped unknown config values", err)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0640) {
		t.Fatal("icon settings changed config permissions", err)
	}
}

func TestIconSettingsValidateAndKeepInvalidConfigIntact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	bad := []byte(`{"unfinished":`)
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	if err := SaveIcons(path, "classic", "nerd"); err == nil {
		t.Fatal("invalid config was overwritten")
	}
	data, _ := os.ReadFile(path)
	if string(data) != string(bad) {
		t.Fatal("failed save changed invalid config")
	}
	for _, input := range []string{`{"fileIcons":"unknown"}`, `{"fileIcons":""}`, `{"activityIcons":"unknown"}`, `{"activityIcons":""}`} {
		os.WriteFile(path, []byte(input), 0600)
		if _, err := Load(path); err == nil {
			t.Fatal("invalid icon theme accepted", input)
		}
	}
	if err := SaveIcons(path, "unknown", "nerd"); err == nil {
		t.Fatal("unknown file icons saved")
	}
	if err := SaveIcons(path, "classic", "unknown"); err == nil {
		t.Fatal("unknown action icons saved")
	}
	missing := filepath.Join(t.TempDir(), "SunBook", "config.json")
	if err := SaveIcons(missing, "classic", "unicode"); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked.json")
	if err := os.Symlink(missing, link); err != nil {
		t.Fatal(err)
	}
	if err := SaveIcons(link, "expressive", "nerd"); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(missing)
	if err != nil || cfg.FileIcons != "expressive" || cfg.ActivityIcons != "nerd" {
		t.Fatal("saving icons through a symlink failed", cfg, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("icon save replaced the config symlink", err)
	}
}

func TestSunbookIconsEnvOverridesSavedConfigAndRevertsWhenUnset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	saved := `{"fileIcons":"expressive","activityIcons":"nerd"}`
	if err := os.WriteFile(path, []byte(saved), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FileIcons != "expressive" || cfg.ActivityIcons != "nerd" {
		t.Fatalf("unexpected loaded icons: %+v", cfg)
	}

	// Explicit SUNBOOK_ICONS overrides saved explicit values in both resolution and Doctor().
	t.Setenv("SUNBOOK_ICONS", "ascii")
	caps := terminal.DetectCurrentIconCapabilities()
	if !caps.ExplicitOverride {
		t.Fatalf("expected ExplicitOverride=true for SUNBOOK_ICONS=ascii, got %+v", caps)
	}
	if got := ResolveFileIcons(cfg.FileIcons, caps); got != "classic" {
		t.Fatalf("ResolveFileIcons = %q, want classic under SUNBOOK_ICONS=ascii", got)
	}
	if got := ResolveActivityIcons(cfg.ActivityIcons, caps); got != "ascii" {
		t.Fatalf("ResolveActivityIcons = %q, want ascii under SUNBOOK_ICONS=ascii", got)
	}
	doc := Doctor(cfg)
	if !strings.Contains(doc, "File icons:     expressive (effective: classic via SUNBOOK_ICONS=ascii)") {
		t.Fatalf("Doctor did not report overridden file icons:\n%s", doc)
	}
	if !strings.Contains(doc, "Button icons:   nerd (effective: ascii via SUNBOOK_ICONS=ascii)") {
		t.Fatalf("Doctor did not report overridden button icons:\n%s", doc)
	}

	// Removing SUNBOOK_ICONS immediately restores the saved config values without modifying disk.
	t.Setenv("SUNBOOK_ICONS", "")
	caps = terminal.DetectCurrentIconCapabilities()
	if caps.ExplicitOverride {
		t.Fatalf("expected ExplicitOverride=false once SUNBOOK_ICONS is unset, got %+v", caps)
	}
	if got := ResolveFileIcons(cfg.FileIcons, caps); got != "expressive" {
		t.Fatalf("ResolveFileIcons did not restore saved expressive mode: %q", got)
	}
	if got := ResolveActivityIcons(cfg.ActivityIcons, caps); got != "nerd" {
		t.Fatalf("ResolveActivityIcons did not restore saved nerd mode: %q", got)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != saved {
		t.Fatalf("config file modified by env override: %q", string(raw))
	}
}

func TestPluginPreferencesPreserveOtherSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"tabSize":2,"custom":{"keep":true},"theme":{"name":"nord"}}`), 0640); err != nil {
		t.Fatal(err)
	}
	prefs := map[string]plugin.Preference{"text-tools": {Enabled: true, Fingerprint: strings.Repeat("a", 64)}}
	if err := SavePlugins(path, prefs); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.TabSize != 2 || cfg.Theme.Name != "nord" || !cfg.Plugins["text-tools"].Enabled {
		t.Fatal(cfg, err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"custom"`) {
		t.Fatal("unknown config was lost")
	}
	info, err := os.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0640) {
		t.Fatal("permissions changed")
	}
}

func TestPluginProxyPersistsAndPreservesSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"tabSize":2,"plugins":{"text-tools":{"enabled":true,"fingerprint":"approved"}},"future":42}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		if err := SavePluginProxy(path, enabled); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil || cfg.PluginUseGHProxy != enabled || cfg.TabSize != 2 || !cfg.Plugins["text-tools"].Enabled {
			t.Fatal(cfg, err)
		}
		raw, _ := os.ReadFile(path)
		if !strings.Contains(string(raw), `"future": 42`) {
			t.Fatal("unrelated configuration lost")
		}
	}
}

func TestPluginSettingsPersistOutsidePackageAndGeneralConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom.json")
	original := []byte(`{"tabSize":2,"future":true}`)
	if err := os.WriteFile(path, original, 0644); err != nil {
		t.Fatal(err)
	}
	values := map[string]map[string]any{"ai-explain": {"endpoint": "https://example.invalid/v1/chat/completions", "api-key": "private-test-key", "max-tokens": 1024}, "other": {"option": "preserved"}}
	if err := SavePluginSettings(path, values); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.PluginSettings["ai-explain"]["api-key"] != "private-test-key" || c.TabSize != 2 {
		t.Fatal("settings did not reload")
	}
	data, _ := os.ReadFile(path)
	if string(data) != string(original) {
		t.Fatal("general config changed")
	}
	info, err := os.Stat(PluginSettingsPath(path))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatal("credential file must be owner-only", err)
	}
	encoded, _ := json.Marshal(c)
	if strings.Contains(string(encoded), "private-test-key") {
		t.Fatal("secrets included in general config serialization")
	}
	// Even an existing permissive settings file is replaced with mode 0600.
	if err := os.Chmod(PluginSettingsPath(path), 0644); err != nil {
		t.Fatal(err)
	}
	if err := SavePluginSettings(path, values); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(PluginSettingsPath(path))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatal("existing settings permissions not restricted")
	}
	// A custom config never shares credentials with an adjacent config.
	other, err := Load(filepath.Join(filepath.Dir(path), "other.json"))
	if err != nil || len(other.PluginSettings) != 0 {
		t.Fatal("settings leaked to another config")
	}
}

func TestPluginSettingsInvalidFileIsPreserved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	malformed := []byte(`{"plugins":{"secret":"private-test-key"}}`)
	if err := os.WriteFile(PluginSettingsPath(path), malformed, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || strings.Contains(err.Error(), "private-test-key") {
		t.Fatal("invalid settings not rejected safely")
	}
	// Bad JSON must never be silently replaced.
	malformed = []byte(`{"plugins":`)
	os.WriteFile(PluginSettingsPath(path), malformed, 0600)
	if err := SavePluginSettings(path, nil); err == nil {
		t.Fatal("invalid JSON overwritten")
	}
	data, _ := os.ReadFile(PluginSettingsPath(path))
	if string(data) != string(malformed) {
		t.Fatal("invalid file changed")
	}
}

func TestSaveTrustedFoldersPreservesOtherSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"tabSize":2,"shell":"/bin/sh","theme":{"name":"nord"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	want := []string{"/tmp/proj-a", "/tmp/proj-b"}
	if err := SaveTrustedFolders(path, want); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.TabSize != 2 || loaded.Shell != "/bin/sh" || loaded.Theme.Name != "nord" {
		t.Fatalf("unrelated settings overwritten: %+v", loaded)
	}
	if len(loaded.TrustedFolders) != 2 || loaded.TrustedFolders[0] != want[0] || loaded.TrustedFolders[1] != want[1] {
		t.Fatalf("TrustedFolders = %v, want %v", loaded.TrustedFolders, want)
	}
	if err := SaveTrustedFolders(path, nil); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.TrustedFolders) != 0 {
		t.Fatalf("expected cleared TrustedFolders, got %v", loaded.TrustedFolders)
	}
}

func TestIsLocalFolderTrusted(t *testing.T) {
	base := t.TempDir()
	trustedDir := filepath.Join(base, "repo")
	nestedDir := filepath.Join(trustedDir, "sub", "pkg")
	siblingDir := filepath.Join(base, "repo-other")
	for _, d := range []string{nestedDir, siblingDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	trusted := []string{trustedDir, "ssh://devbox/srv/app"}
	if !IsLocalFolderTrusted(trusted, trustedDir) {
		t.Fatalf("expected exact trusted folder %q to be trusted", trustedDir)
	}
	if !IsLocalFolderTrusted(trusted, nestedDir) {
		t.Fatalf("expected nested folder %q to be trusted", nestedDir)
	}
	if IsLocalFolderTrusted(trusted, siblingDir) {
		t.Fatalf("expected sibling folder %q with shared prefix not to be trusted", siblingDir)
	}
	if IsLocalFolderTrusted(trusted, "ssh://devbox/srv/app") {
		t.Fatal("expected remote ssh:// path not to match IsLocalFolderTrusted")
	}
	if IsLocalFolderTrusted(nil, trustedDir) || IsLocalFolderTrusted(trusted, "") {
		t.Fatal("expected empty inputs to return false")
	}
}

func TestLoadMouseCaptureAndDoctor(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	// Missing file falls back to default (true).
	got, err := LoadMouseCapture(path)
	if err != nil || !got {
		t.Fatalf("missing file: got (%v, %v), want (true, nil)", got, err)
	}

	// Empty path falls back to default (true).
	got, err = LoadMouseCapture("")
	if err != nil || !got {
		t.Fatalf("empty path: got (%v, %v), want (true, nil)", got, err)
	}

	// Omitted field, case-insensitive keys, and null semantics must match Load.
	parityCases := []struct {
		body string
		want bool
	}{
		{`{}`, true},
		{`{"tabSize":2}`, true},
		{`{"mouseCapture":null}`, true},
		{`{"MouseCapture":false}`, false},
		{`{"MOUSECAPTURE":false}`, false},
		{`{"mouseCapture":false,"mouseCapture":null}`, false},
		{`{"mouseCapture":true,"mouseCapture":null}`, true},
		{`{"MouseCapture":false,"mouseCapture":true}`, true},
	}
	for _, tc := range parityCases {
		if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		loaded, loadErr := Load(path)
		if loadErr != nil {
			t.Fatalf("%s: Load failed: %v", tc.body, loadErr)
		}
		got, err = LoadMouseCapture(path)
		if err != nil || got != tc.want || got != loaded.MouseCapture {
			t.Fatalf("%s: LoadMouseCapture=(%v, %v), Load=%v, want %v", tc.body, got, err, loaded.MouseCapture, tc.want)
		}
	}

	// Explicit false and true persist and reload cleanly, even through symlinks.
	link := filepath.Join(dir, "linked-config.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := SaveMouseCapture(link, false); err != nil {
		t.Fatal(err)
	}
	got, err = LoadMouseCapture(path)
	if err != nil || got {
		t.Fatalf("saved false: got (%v, %v), want (false, nil)", got, err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if doc := Doctor(cfg); !strings.Contains(doc, "Mouse capture:  off (native terminal select & copy)") {
		t.Fatalf("Doctor did not report mouse capture off:\n%s", doc)
	}

	if err := SaveMouseCapture(link, true); err != nil {
		t.Fatal(err)
	}
	got, err = LoadMouseCapture(link)
	if err != nil || !got {
		t.Fatalf("saved true: got (%v, %v), want (true, nil)", got, err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if doc := Doctor(cfg); !strings.Contains(doc, "Mouse capture:  on") {
		t.Fatalf("Doctor did not report mouse capture on:\n%s", doc)
	}

	// Invalid JSON, non-object JSON, and non-boolean values return errors.
	for _, bad := range []string{`{`, `null`, `[]`, `{"mouseCapture":"off"}`, `{"mouseCapture":0}`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadMouseCapture(path); err == nil {
			t.Fatalf("expected error for %s", bad)
		}
	}

	// Saving canonical mouseCapture removes case-folded aliases so sorted JSON
	// output never leaves a trailing alias (e.g. "mousecapture": false) that
	// overrides the newly saved value on reload.
	if err := os.WriteFile(path, []byte(`{"mousecapture":false,"MOUSECAPTURE":false,"tabSize":2,"custom":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := SaveMouseCapture(path, true); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(rawBytes, &rawMap); err != nil {
		t.Fatal(err)
	}
	if _, ok := rawMap["mousecapture"]; ok {
		t.Fatalf("stale lowercase alias survived SaveMouseCapture:\n%s", string(rawBytes))
	}
	if _, ok := rawMap["MOUSECAPTURE"]; ok {
		t.Fatalf("stale uppercase alias survived SaveMouseCapture:\n%s", string(rawBytes))
	}
	if _, ok := rawMap["mouseCapture"]; !ok {
		t.Fatalf("canonical mouseCapture missing after SaveMouseCapture:\n%s", string(rawBytes))
	}
	if _, ok := rawMap["custom"]; !ok {
		t.Fatalf("unrelated unknown key was lost:\n%s", string(rawBytes))
	}
	if loaded, err := Load(path); err != nil || !loaded.MouseCapture || loaded.TabSize != 2 {
		t.Fatalf("Load after alias save = (%+v, %v), want MouseCapture=true TabSize=2", loaded, err)
	}
	if got, err := LoadMouseCapture(path); err != nil || !got {
		t.Fatalf("LoadMouseCapture after alias save = (%v, %v), want (true, nil)", got, err)
	}
}

func TestSaveCompactUIPersistsAndPreservesOtherSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"tabSize":2,"theme":{"name":"nord"},"future":true}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Missing key defaults to true.
	loaded, err := Load(path)
	if err != nil || !loaded.CompactUI {
		t.Fatalf("expected default CompactUI=true, got %+v err=%v", loaded, err)
	}
	for _, enabled := range []bool{false, true} {
		if err := SaveCompactUI(path, enabled); err != nil {
			t.Fatal(err)
		}
		loaded, err = Load(path)
		if err != nil || loaded.CompactUI != enabled || loaded.TabSize != 2 || loaded.Theme.Name != "nord" {
			t.Fatalf("CompactUI=%v did not persist or overwrote settings: %+v err=%v", enabled, loaded, err)
		}
		raw, _ := os.ReadFile(path)
		if !strings.Contains(string(raw), `"future": true`) {
			t.Fatal("unrelated config key was lost")
		}
	}
}

func TestHostPluginSettingsPersistenceAndReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"tabSize":4}`+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	global := map[string]map[string]any{
		"lsp-rust":   {"command": "rust-analyzer"},
		"ai-explain": {"endpoint": "http://127.0.0.1:11434/v1/chat/completions", "api-key": "global-secret"},
	}
	hosts := map[string]map[string]map[string]any{
		"dev@box-a": {
			"lsp-rust":   {"command": "/opt/rust/bin/rust-analyzer"},
			"ai-explain": {"use-ssh-network": "yes", "api-key": "host-a-secret"},
		},
		"dev@box-b": {
			"lsp-rust": {"command": "/usr/local/bin/rust-analyzer"},
		},
	}
	if err := SaveAllPluginSettings(path, global, hosts); err != nil {
		t.Fatalf("SaveAllPluginSettings failed: %v", err)
	}
	info, err := os.Stat(PluginSettingsPath(path))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatalf("plugin settings file mode = %v, err = %v; want 0600", info.Mode().Perm(), err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.PluginSettings["lsp-rust"]["command"] != "rust-analyzer" {
		t.Fatalf("unexpected global settings: %+v", loaded.PluginSettings)
	}
	if loaded.HostPluginSettings["dev@box-a"]["lsp-rust"]["command"] != "/opt/rust/bin/rust-analyzer" ||
		loaded.HostPluginSettings["dev@box-a"]["ai-explain"]["use-ssh-network"] != "yes" ||
		loaded.HostPluginSettings["dev@box-b"]["lsp-rust"]["command"] != "/usr/local/bin/rust-analyzer" {
		t.Fatalf("unexpected host overrides: %+v", loaded.HostPluginSettings)
	}
	// General config serialization must never include host secrets.
	encoded, _ := json.Marshal(loaded)
	if strings.Contains(string(encoded), "host-a-secret") || strings.Contains(string(encoded), "global-secret") {
		t.Fatal("secrets leaked into general config JSON")
	}

	// Saving global settings with SavePluginSettings must preserve hostOverrides on disk.
	global["lsp-rust"]["command"] = "rust-analyzer-v2"
	if err := SavePluginSettings(path, global); err != nil {
		t.Fatalf("SavePluginSettings failed: %v", err)
	}
	loaded2, err := Load(path)
	if err != nil {
		t.Fatalf("Load after SavePluginSettings failed: %v", err)
	}
	if loaded2.PluginSettings["lsp-rust"]["command"] != "rust-analyzer-v2" {
		t.Fatalf("global update did not persist: %+v", loaded2.PluginSettings)
	}
	if loaded2.HostPluginSettings["dev@box-a"]["lsp-rust"]["command"] != "/opt/rust/bin/rust-analyzer" {
		t.Fatalf("SavePluginSettings clobbered hostOverrides: %+v", loaded2.HostPluginSettings)
	}

	// Resetting hostOverrides clears them on disk.
	if err := SaveAllPluginSettings(path, global, nil); err != nil {
		t.Fatalf("SaveAllPluginSettings reset failed: %v", err)
	}
	loaded3, err := Load(path)
	if err != nil {
		t.Fatalf("Load after reset failed: %v", err)
	}
	if len(loaded3.HostPluginSettings) != 0 {
		t.Fatalf("expected empty HostPluginSettings after reset, got %+v", loaded3.HostPluginSettings)
	}
}

func TestUpdateUseGHProxyInheritanceAndSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := SavePluginProxy(path, true); err != nil {
		t.Fatalf("SavePluginProxy failed: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.UpdateUseGHProxy != nil {
		t.Fatalf("expected UpdateUseGHProxy nil by default, got %v", *cfg.UpdateUseGHProxy)
	}
	if !cfg.EffectiveUpdateUseGHProxy() {
		t.Fatal("expected EffectiveUpdateUseGHProxy to inherit pluginUseGHProxy=true")
	}

	// Explicit override to false takes precedence without modifying pluginUseGHProxy.
	if err := SaveUpdateProxy(path, false); err != nil {
		t.Fatalf("SaveUpdateProxy(false) failed: %v", err)
	}
	cfg2, err := Load(path)
	if err != nil {
		t.Fatalf("Load after SaveUpdateProxy(false) failed: %v", err)
	}
	if !cfg2.PluginUseGHProxy {
		t.Fatal("SaveUpdateProxy clobbered pluginUseGHProxy")
	}
	if cfg2.UpdateUseGHProxy == nil || *cfg2.UpdateUseGHProxy || cfg2.EffectiveUpdateUseGHProxy() {
		t.Fatalf("expected UpdateUseGHProxy=false override, got ptr=%v eff=%v", cfg2.UpdateUseGHProxy, cfg2.EffectiveUpdateUseGHProxy())
	}

	if err := SaveUpdateProxy(path, true); err != nil {
		t.Fatalf("SaveUpdateProxy(true) failed: %v", err)
	}
	cfg3, err := Load(path)
	if err != nil {
		t.Fatalf("Load after SaveUpdateProxy(true) failed: %v", err)
	}
	if cfg3.UpdateUseGHProxy == nil || !*cfg3.UpdateUseGHProxy || !cfg3.EffectiveUpdateUseGHProxy() {
		t.Fatalf("expected UpdateUseGHProxy=true, got ptr=%v eff=%v", cfg3.UpdateUseGHProxy, cfg3.EffectiveUpdateUseGHProxy())
	}
}

func TestCopyModeNativeSheetSettingsPersistValidateAndDoctor(t *testing.T) {
	def := Default()
	if def.CopyModeNativeSheet != CopyModeNativeSheetOff || def.EffectiveCopyModeNativeSheet() != CopyModeNativeSheetOff {
		t.Fatalf("default copyModeNativeSheet = %q / %q, want %q", def.CopyModeNativeSheet, def.EffectiveCopyModeNativeSheet(), CopyModeNativeSheetOff)
	}
	if !strings.Contains(Doctor(def), "Copy sheet:     off") {
		t.Fatalf("Doctor output missing default Copy sheet line:\n%s", Doctor(def))
	}

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"tabSize":2,"future":{"keep":true}}`), 0640); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{CopyModeNativeSheetUnconfirmed, CopyModeNativeSheetAlways, CopyModeNativeSheetOff} {
		if err := SaveCopyModeNativeSheet(path, mode); err != nil {
			t.Fatalf("SaveCopyModeNativeSheet(%q) failed: %v", mode, err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load after SaveCopyModeNativeSheet(%q) failed: %v", mode, err)
		}
		if cfg.CopyModeNativeSheet != mode || cfg.EffectiveCopyModeNativeSheet() != mode || cfg.TabSize != 2 {
			t.Fatalf("loaded cfg = %+v, want mode %q and tabSize 2", cfg, mode)
		}
		raw, _ := os.ReadFile(path)
		var values map[string]json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil || len(values["future"]) == 0 {
			t.Fatalf("SaveCopyModeNativeSheet dropped unknown keys: %s", string(raw))
		}
		if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0640) {
			t.Fatalf("SaveCopyModeNativeSheet changed permissions: %v %v", info.Mode().Perm(), err)
		}
		if !strings.Contains(Doctor(cfg), "Copy sheet:     "+mode) {
			t.Fatalf("Doctor output missing Copy sheet=%q:\n%s", mode, Doctor(cfg))
		}
	}

	// Reject invalid mode without touching existing valid config file.
	before, _ := os.ReadFile(path)
	if err := SaveCopyModeNativeSheet(path, "invalid"); err == nil {
		t.Fatal("expected SaveCopyModeNativeSheet to reject invalid mode")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatal("failed SaveCopyModeNativeSheet modified config file")
	}

	// Normalization on Load (mixed case + whitespace) and rejection of invalid values.
	if err := os.WriteFile(path, []byte(`{"copyModeNativeSheet":" UNCONFIRMED "}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfgNorm, err := Load(path)
	if err != nil || cfgNorm.CopyModeNativeSheet != CopyModeNativeSheetUnconfirmed {
		t.Fatalf("normalized Load = %+v, err=%v", cfgNorm, err)
	}
	if err := os.WriteFile(path, []byte(`{"copyModeNativeSheet":"bogus"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected Load to reject invalid copyModeNativeSheet value")
	}
}

func TestSaveEditorAndTerminalNumericSettingsPersistAndValidate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"theme":{"name":"nord"},"shell":"/bin/sh"}`), 0600); err != nil {
		t.Fatal(err)
	}

	if err := SaveTabSize(path, 0); err == nil {
		t.Fatal("expected SaveTabSize(0) to fail")
	}
	if err := SaveTabSize(path, 17); err == nil {
		t.Fatal("expected SaveTabSize(17) to fail")
	}
	if err := SaveTabSize(path, 2); err != nil {
		t.Fatalf("SaveTabSize(2) failed: %v", err)
	}
	if err := SaveInsertSpaces(path, false); err != nil {
		t.Fatalf("SaveInsertSpaces(false) failed: %v", err)
	}
	if err := SaveTerminalScrollback(path, 100); err == nil {
		t.Fatal("expected SaveTerminalScrollback(100) to fail")
	}
	if err := SaveTerminalScrollback(path, 200000); err == nil {
		t.Fatal("expected SaveTerminalScrollback(200000) to fail")
	}
	if err := SaveTerminalScrollback(path, 25000); err != nil {
		t.Fatalf("SaveTerminalScrollback(25000) failed: %v", err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.TabSize != 2 || loaded.InsertSpaces || loaded.TerminalScrollback != 25000 {
		t.Fatalf("unexpected persisted values: tabSize=%d insertSpaces=%v scrollback=%d", loaded.TabSize, loaded.InsertSpaces, loaded.TerminalScrollback)
	}
	if loaded.Theme.Name != "nord" || loaded.Shell != "/bin/sh" {
		t.Fatalf("saving settings clobbered unrelated keys: theme=%q shell=%q", loaded.Theme.Name, loaded.Shell)
	}
}
