package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestSettingsValidation(t *testing.T) {
	for _, fields := range []string{
		`[{"id":"model","title":"Model","type":"string","default":"demo"}]`,
		`[{"id":"tokens","title":"Tokens","type":"integer","default":100,"minimum":1,"maximum":200}]`,
		`[{"id":"api-key","title":"API Key","type":"string","default":"","secret":true}]`,
	} {
		var m Manifest
		if err := json.Unmarshal([]byte(`{"settings":`+fields+`}`), &m); err != nil {
			t.Fatal(err)
		}
		if err := m.validateSettings(); err != nil {
			t.Fatal(err)
		}
	}
	for _, fields := range []string{
		`[{"id":"model","title":"Model","type":"string","default":100}]`,
		`[{"id":"model","title":"Model","type":"unknown","default":""}]`,
		`[{"id":"tokens","title":"Tokens","type":"integer","default":100,"minimum":200,"maximum":300}]`,
		`[{"id":"tokens","title":"Tokens","type":"integer","default":1.5,"minimum":1,"maximum":10}]`,
		`[{"id":"key","title":"Key","type":"string","default":"secret","secret":true}]`,
		`[{"id":"x","title":"X","type":"string","default":""},{"id":"x","title":"Y","type":"string","default":""}]`,
	} {
		var m Manifest
		if err := json.Unmarshal([]byte(`{"settings":`+fields+`}`), &m); err != nil {
			t.Fatal(err)
		}
		if err := m.validateSettings(); err == nil {
			t.Fatal("invalid settings accepted", fields)
		}
	}
}

func TestResolveSettingsBoundsAndIsolation(t *testing.T) {
	m := Manifest{Settings: []Setting{{ID: "model", Title: "Model", Type: "string", Default: "default"}, {ID: "tokens", Title: "Tokens", Type: "integer", Default: 100, Minimum: 1, Maximum: 200}}}
	values, err := m.ResolveSettings(map[string]any{"model": "custom", "other-plugin-key": "private"})
	if err != nil || values["model"] != "custom" || values["tokens"] != 100 || len(values) != 2 {
		t.Fatal(values, err)
	}
	for _, bad := range []any{201, -1, true, 1.5, "100"} {
		if _, err := m.ResolveSettings(map[string]any{"tokens": bad}); err == nil {
			t.Fatal("invalid number accepted")
		}
	}
	field := m.Settings[0]
	if _, err := field.Validate("key\nprivate"); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("invalid string accepted or value exposed")
	}
	if _, err := m.Settings[1].Parse("oops"); err == nil {
		t.Fatal("invalid input accepted")
	}
	if _, err := m.Settings[1].Parse("999"); err == nil || !strings.Contains(err.Error(), "1–200") {
		t.Fatalf("expected out-of-range integer error to include bounds (1–200), got %v", err)
	}
}

func TestManagerOnlyForwardsDeclaredSettings(t *testing.T) {
	m, entry := fixture(t, "settings", nil)
	entry.Manifest.Settings = []Setting{{ID: "model", Title: "Model", Type: "string", Default: "default"}}
	raw, _ := json.Marshal(entry.Manifest)
	if err := os.WriteFile(filepath.Join(entry.Directory, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	entry, err = ReadManifest(entry.Directory)
	if err != nil {
		t.Fatal(err)
	}
	enable(t, m, entry)
	result, err := m.Invoke(context.Background(), "demo", Invocation{Command: "run", Settings: map[string]any{"model": "configured", "another-plugin-secret": "hidden"}})
	if err != nil || result.Message != "configured" {
		t.Fatal("settings forwarding failed", result, err)
	}
}

func TestConfigurationTestManifestReference(t *testing.T) {
	fields := []Setting{{ID: "model", Title: "Model", Type: "string", Default: "demo"}}
	for _, m := range []Manifest{
		{SettingsTestCommand: "missing", Settings: fields, Commands: []Command{{ID: "run"}}},
		{SettingsTestCommand: "run", Commands: []Command{{ID: "run"}}},
	} {
		if err := m.validateSettings(); err == nil {
			t.Fatal("invalid test command reference accepted")
		}
	}
	m := Manifest{SettingsTestCommand: "run", Settings: fields, Commands: []Command{{ID: "run"}, {ID: "prompt", SettingsTest: true}}}
	if !m.IsSettingsTest("prompt") || !m.IsSettingsTest("run") || m.IsSettingsTest("unknown") {
		t.Fatal("wrong diagnostic command classification")
	}
	if err := m.validateSettings(); err != nil {
		t.Fatal(err)
	}
}

func TestConfigurationTestsStripDocumentAndRejectChanges(t *testing.T) {
	for _, mode := range []string{"settings", "edits", "preview"} {
		t.Run(mode, func(t *testing.T) {
			m, entry := fixture(t, mode, []string{ReadDocument, EditDocument})
			entry.Manifest.Settings = []Setting{{ID: "model", Title: "Model", Type: "string", Default: "configured"}}
			entry.Manifest.SettingsTestCommand = "run"
			raw, _ := json.Marshal(entry.Manifest)
			if err := os.WriteFile(filepath.Join(entry.Directory, "plugin.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			entry, err := ReadManifest(entry.Directory)
			if err != nil {
				t.Fatal(err)
			}
			enable(t, m, entry)
			result, err := m.Invoke(context.Background(), "demo", Invocation{Command: "run", Document: &Document{Path: "private.py", Text: "private code"}})
			if mode == "settings" {
				if err != nil || result.Message != "configured" {
					t.Fatal("document-free diagnostic failed", result, err)
				}
			} else if err == nil {
				t.Fatal("diagnostic edits/preview accepted")
			}
			waitState(t, m, Ready)
		})
	}
}
