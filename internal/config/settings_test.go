package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

	trusted := []string{trustedDir}
	if !IsLocalFolderTrusted(trusted, trustedDir) {
		t.Fatalf("expected exact trusted folder %q to be trusted", trustedDir)
	}
	if !IsLocalFolderTrusted(trusted, nestedDir) {
		t.Fatalf("expected nested folder %q to be trusted", nestedDir)
	}
	if IsLocalFolderTrusted(trusted, siblingDir) {
		t.Fatalf("expected sibling folder %q with shared prefix not to be trusted", siblingDir)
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

func TestSaveShowHintBarPersistsAndPreservesOtherSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"tabSize":2,"theme":{"name":"nord"},"future":true}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Missing key defaults to false (hidden hint bar).
	loaded, err := Load(path)
	if err != nil || loaded.ShowHintBar {
		t.Fatalf("expected default ShowHintBar=false, got %+v err=%v", loaded, err)
	}
	for _, enabled := range []bool{true, false} {
		if err := SaveShowHintBar(path, enabled); err != nil {
			t.Fatal(err)
		}
		loaded, err = Load(path)
		if err != nil || loaded.ShowHintBar != enabled || loaded.TabSize != 2 || loaded.Theme.Name != "nord" {
			t.Fatalf("ShowHintBar=%v did not persist or overwrote settings: %+v err=%v", enabled, loaded, err)
		}
		raw, _ := os.ReadFile(path)
		if !strings.Contains(string(raw), `"future": true`) {
			t.Fatal("unrelated config key was lost")
		}
	}
}

func TestUpdateUseGHProxyDefaultAndSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.UpdateUseGHProxy != nil || cfg.EffectiveUpdateUseGHProxy() {
		t.Fatalf("expected UpdateUseGHProxy nil/false by default, got ptr=%v eff=%v", cfg.UpdateUseGHProxy, cfg.EffectiveUpdateUseGHProxy())
	}

	if err := SaveUpdateProxy(path, true); err != nil {
		t.Fatalf("SaveUpdateProxy(true) failed: %v", err)
	}
	cfg2, err := Load(path)
	if err != nil {
		t.Fatalf("Load after SaveUpdateProxy(true) failed: %v", err)
	}
	if cfg2.UpdateUseGHProxy == nil || !*cfg2.UpdateUseGHProxy || !cfg2.EffectiveUpdateUseGHProxy() {
		t.Fatalf("expected UpdateUseGHProxy=true, got ptr=%v eff=%v", cfg2.UpdateUseGHProxy, cfg2.EffectiveUpdateUseGHProxy())
	}

	if err := SaveUpdateProxy(path, false); err != nil {
		t.Fatalf("SaveUpdateProxy(false) failed: %v", err)
	}
	cfg3, err := Load(path)
	if err != nil {
		t.Fatalf("Load after SaveUpdateProxy(false) failed: %v", err)
	}
	if cfg3.UpdateUseGHProxy == nil || *cfg3.UpdateUseGHProxy || cfg3.EffectiveUpdateUseGHProxy() {
		t.Fatalf("expected UpdateUseGHProxy=false, got ptr=%v eff=%v", cfg3.UpdateUseGHProxy, cfg3.EffectiveUpdateUseGHProxy())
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
