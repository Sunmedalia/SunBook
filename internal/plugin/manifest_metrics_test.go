package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestManifestDir(t *testing.T, id string, manifest map[string]any, extraFiles map[string][]byte) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	for name, content := range extraFiles {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestManifestSystemMetricsValidation(t *testing.T) {
	t.Run("valid-process-plugin", func(t *testing.T) {
		dir := writeTestManifestDir(t, "metrics-ok", map[string]any{
			"id":          "metrics-ok",
			"name":        "Metrics OK",
			"version":     "1.0.0",
			"apiVersion":  1,
			"command":     []string{"/bin/true"},
			"permissions": []string{"system.metrics"},
			"commands":    []map[string]any{{"id": "show", "title": "Show"}},
			"systemMetrics": map[string]any{
				"diskPathsSetting": "disk-paths",
			},
			"settings": []map[string]any{
				{"id": "disk-paths", "title": "Disk Paths", "type": "string", "default": ""},
			},
		}, nil)
		entry, err := ReadManifest(dir)
		if err != nil {
			t.Fatalf("expected valid manifest, got: %v", err)
		}
		if !entry.Manifest.Allows(SystemMetrics) || entry.Manifest.SystemMetrics == nil || entry.Manifest.SystemMetrics.DiskPathsSetting != "disk-paths" {
			t.Fatalf("unexpected parsed manifest: %+v", entry.Manifest)
		}
	})

	t.Run("valid-wasm-plugin", func(t *testing.T) {
		dir := writeTestManifestDir(t, "metrics-wasm", map[string]any{
			"id":          "metrics-wasm",
			"name":        "Metrics Wasm",
			"version":     "1.0.0",
			"apiVersion":  1,
			"runtime":     "wasm",
			"module":      "plugin.wasm",
			"permissions": []string{"system.metrics"},
			"commands":    []map[string]any{{"id": "show", "title": "Show"}},
		}, map[string][]byte{
			"plugin.wasm": {0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00},
		})
		if _, err := ReadManifest(dir); err != nil {
			t.Fatalf("expected wasm system.metrics manifest to pass, got: %v", err)
		}
	})

	t.Run("reject-declarative-system-metrics", func(t *testing.T) {
		dir := writeTestManifestDir(t, "decl-metrics", map[string]any{
			"id":          "decl-metrics",
			"name":        "Decl Metrics",
			"version":     "1.0.0",
			"apiVersion":  1,
			"runtime":     "declarative",
			"permissions": []string{"lsp.server", "system.metrics"},
			"languageServers": []map[string]any{
				{"id": "srv", "command": "gopls", "extensions": []string{".go"}, "languageId": "go"},
			},
		}, nil)
		if _, err := ReadManifest(dir); err == nil {
			t.Fatal("expected declarative plugin with system.metrics to be rejected")
		}
	})

	t.Run("reject-systemMetrics-without-permission", func(t *testing.T) {
		dir := writeTestManifestDir(t, "missing-perm", map[string]any{
			"id":          "missing-perm",
			"name":        "Missing Perm",
			"version":     "1.0.0",
			"apiVersion":  1,
			"command":     []string{"/bin/true"},
			"permissions": []string{},
			"commands":    []map[string]any{{"id": "show", "title": "Show"}},
			"systemMetrics": map[string]any{
				"diskPathsSetting": "disk-paths",
			},
			"settings": []map[string]any{
				{"id": "disk-paths", "title": "Disk Paths", "type": "string", "default": ""},
			},
		}, nil)
		if _, err := ReadManifest(dir); err == nil || !strings.Contains(err.Error(), "system.metrics") {
			t.Fatalf("expected missing system.metrics permission error, got: %v", err)
		}
	})

	t.Run("reject-undeclared-diskPathsSetting", func(t *testing.T) {
		dir := writeTestManifestDir(t, "bad-setting-ref", map[string]any{
			"id":          "bad-setting-ref",
			"name":        "Bad Setting Ref",
			"version":     "1.0.0",
			"apiVersion":  1,
			"command":     []string{"/bin/true"},
			"permissions": []string{"system.metrics"},
			"commands":    []map[string]any{{"id": "show", "title": "Show"}},
			"systemMetrics": map[string]any{
				"diskPathsSetting": "nonexistent",
			},
		}, nil)
		if _, err := ReadManifest(dir); err == nil || !strings.Contains(err.Error(), "undeclared setting") {
			t.Fatalf("expected undeclared diskPathsSetting error, got: %v", err)
		}
	})

	t.Run("reject-non-string-diskPathsSetting", func(t *testing.T) {
		dir := writeTestManifestDir(t, "int-setting-ref", map[string]any{
			"id":          "int-setting-ref",
			"name":        "Int Setting Ref",
			"version":     "1.0.0",
			"apiVersion":  1,
			"command":     []string{"/bin/true"},
			"permissions": []string{"system.metrics"},
			"commands":    []map[string]any{{"id": "show", "title": "Show"}},
			"systemMetrics": map[string]any{
				"diskPathsSetting": "interval",
			},
			"settings": []map[string]any{
				{"id": "interval", "title": "Interval", "type": "integer", "default": 2, "minimum": 1, "maximum": 10},
			},
		}, nil)
		if _, err := ReadManifest(dir); err == nil || !strings.Contains(err.Error(), "string setting") {
			t.Fatalf("expected non-string diskPathsSetting error, got: %v", err)
		}
	})
}
