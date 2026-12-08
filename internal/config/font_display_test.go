package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFontDisplayPresetsAndLoadValidation(t *testing.T) {
	presets := FontDisplayPresets()
	if len(presets) < 6 {
		t.Fatalf("expected at least 6 font display presets, got %d", len(presets))
	}
	seen := map[string]bool{}
	for _, p := range presets {
		if p.Name == "" || p.Label == "" || p.Badge == "" || p.Description == "" || p.Tagline == "" || p.Summary == "" || p.Specimen == "" {
			t.Fatalf("incomplete preset metadata: %+v", p)
		}
		if seen[p.Name] {
			t.Fatalf("duplicate preset name %q", p.Name)
		}
		seen[p.Name] = true
		found, ok := FindFontDisplay(p.Name)
		if !ok || found != p {
			t.Fatalf("FindFontDisplay(%q) = %+v, %v", p.Name, found, ok)
		}
	}
	if ResolveFontDisplay("nonexistent") != DefaultFontDisplay() {
		t.Fatal("ResolveFontDisplay did not fall back to default")
	}

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"tabSize":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.FontDisplay != "default" {
		t.Fatalf("missing fontDisplay should default to \"default\", got %q err=%v", cfg.FontDisplay, err)
	}
	for _, p := range presets {
		raw, _ := json.Marshal(map[string]any{"fontDisplay": p.Name})
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil || cfg.FontDisplay != p.Name {
			t.Fatalf("Load(%q) = %q, err=%v", p.Name, cfg.FontDisplay, err)
		}
	}
	for _, bad := range []string{`{"fontDisplay":""}`, `{"fontDisplay":"missing"}`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Fatalf("invalid fontDisplay accepted: %s", bad)
		}
	}
}

func TestSaveFontDisplayPreservesUnrelatedSettingsAndSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	initial := `{"tabSize":2,"theme":{"name":"nord","accent":"#123456"},"fileIcons":"classic","future":{"keep":true}}`
	if err := os.WriteFile(path, []byte(initial), 0640); err != nil {
		t.Fatal(err)
	}
	if err := SaveFontDisplay(path, "editorial"); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.FontDisplay != "editorial" || cfg.TabSize != 2 || cfg.Theme.Name != "nord" || cfg.Theme.Accent != "#123456" || cfg.FileIcons != "classic" {
		t.Fatalf("SaveFontDisplay altered unrelated settings: %+v err=%v", cfg, err)
	}
	data, _ := os.ReadFile(path)
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil || len(values["future"]) == 0 {
		t.Fatalf("SaveFontDisplay dropped unknown keys: %v", err)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0640) {
		t.Fatalf("SaveFontDisplay altered permissions: %v %v", info.Mode(), err)
	}
	if err := SaveFontDisplay(path, "unknown"); err == nil {
		t.Fatal("unknown fontDisplay saved")
	}

	// Follow symlinks without replacing the link itself.
	link := filepath.Join(dir, "linked.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := SaveFontDisplay(link, "reading"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("SaveFontDisplay replaced symlink")
	}
	cfg, err = Load(path)
	if err != nil || cfg.FontDisplay != "reading" {
		t.Fatalf("SaveFontDisplay via symlink did not update target: %+v err=%v", cfg, err)
	}

	// Never overwrite invalid JSON.
	badPath := filepath.Join(dir, "bad.json")
	bad := []byte(`{"broken":`)
	if err := os.WriteFile(badPath, bad, 0600); err != nil {
		t.Fatal(err)
	}
	if err := SaveFontDisplay(badPath, "crisp"); err == nil {
		t.Fatal("SaveFontDisplay overwrote invalid JSON")
	}
	got, _ := os.ReadFile(badPath)
	if string(got) != string(bad) {
		t.Fatal("invalid JSON content changed")
	}
}
