package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

func TestInstalledPluginTUISettingsPersistenceAndMasking(t *testing.T) {
	a := examplePluginApp(t, "ai-explain")
	status := a.pluginStatuses[0]
	fingerprint := status.Entry.Fingerprint
	source := a.view().Doc.Buffer.String()
	a.pluginDetails()
	if !strings.Contains(a.modal.Visible[0].Label, "Configure") {
		t.Fatal("no configuration entry")
	}
	a.modalAccept()
	if !strings.Contains(a.modal.Title, "Configure") {
		t.Fatal("did not open plugin settings")
	}
	// Configure without enabling or changing package files.
	a.modal.Selected = 1 // model
	a.modalAccept()
	a.modalKey(tcell.NewEventKey(tcell.KeyCtrlU, "", 0), "ctrl+u")
	a.modalInsert("custom-model")
	a.modalAccept()
	if a.cfg.PluginSettings["ai-explain"]["model"] != "custom-model" {
		t.Fatal("model did not save")
	}
	a.modal.Selected = 2 // API key
	a.modalAccept()
	if !a.modal.Secret || a.modal.Input != "" {
		t.Fatal("key editor must be masked and empty")
	}
	key := "private-test-key-123"
	a.modalInsert(key)
	a.draw()
	// Inspect the actual rendered terminal cell buffer, not only menu metadata.
	w, h := a.screen.Size()
	var screen strings.Builder
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			cell, _, _ := a.screen.Get(x, y)
			screen.WriteString(cell)
		}
	}
	if strings.Contains(screen.String(), key) || !strings.Contains(screen.String(), "*****") {
		t.Fatal("key was exposed or not masked")
	}
	a.modalAccept()
	if strings.Contains(a.modal.Items[2].Detail, key) {
		t.Fatal("key exposed in list")
	}
	// Empty confirms without overwriting; Escape discards newly entered input.
	a.modal.Selected = 2
	a.modalAccept()
	a.modalAccept()
	if a.cfg.PluginSettings["ai-explain"]["api-key"] != key {
		t.Fatal("empty input removed key")
	}
	a.modal.Selected = 2
	a.modalAccept()
	a.modalInsert("discard-me")
	a.modalKey(tcell.NewEventKey(tcell.KeyEsc, "", 0), "escape")
	if a.cfg.PluginSettings["ai-explain"]["api-key"] != key {
		t.Fatal("cancel saved key")
	}
	// Invalid numeric input stays in the editor and cannot overwrite stored data.
	a.configurePlugin(status.Entry.Manifest)
	a.modal.Selected = 4
	a.modalAccept()
	a.modalKey(tcell.NewEventKey(tcell.KeyCtrlU, "", 0), "ctrl+u")
	a.modalInsert("999")
	a.modalAccept()
	if !a.modal.InputEnabled || !strings.Contains(a.modal.Hint, "invalid value") {
		t.Fatal("invalid timeout accepted")
	}
	a.modalKey(tcell.NewEventKey(tcell.KeyCtrlU, "", 0), "ctrl+u")
	a.modalInsert("30")
	a.modalAccept()
	loaded, err := config.Load(a.cfg.FilePath)
	if err != nil || loaded.PluginSettings["ai-explain"]["model"] != "custom-model" || loaded.PluginSettings["ai-explain"]["api-key"] != key {
		t.Fatal("settings failed to persist")
	}
	entry, err := plugin.ReadManifest(status.Entry.Directory)
	if err != nil || entry.Fingerprint != fingerprint || a.view().Doc.Buffer.String() != source {
		t.Fatal("configuration modified package or document")
	}
	// Explicit clear removes the saved key and persists across reload.
	a.modal.Selected = 2
	a.modalAccept()
	a.modalKey(tcell.NewEventKey(tcell.KeyCtrlD, "", 0), "ctrl+d")
	loaded, err = config.Load(a.cfg.FilePath)
	if err != nil || loaded.PluginSettings["ai-explain"]["api-key"] != "" {
		t.Fatal("clear did not persist")
	}
	a.modal = nil
	a.execute("plugins.configure")
	if a.modal == nil || a.modal.Title != "Configure Plugin" {
		t.Fatal("missing F1 settings entry")
	}
	a.modalAccept()
	if !strings.Contains(a.modal.Title, "AI Explain") {
		t.Fatal("F1 did not select plugin")
	}
	info, _ := os.Stat(config.PluginSettingsPath(a.cfg.FilePath))
	if info.Mode().Perm() != 0600 {
		t.Fatal("unsafe credential file mode")
	}
}

func TestConfigurationConnectionTestReportsResultsWithoutSource(t *testing.T) {
	var status atomic.Int32
	status.Store(200)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var payload struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.Model != "test-model" || len(payload.Messages) != 1 || payload.Messages[0].Content != "Connection test. Reply with OK only." {
			t.Error("test leaked document or used wrong configuration")
		}
		if r.Header.Get("Authorization") != "Bearer test-secret-key" {
			t.Error("configured key not used")
		}
		w.WriteHeader(int(status.Load()))
		fmt.Fprint(w, `{"choices":[{"message":{"content":"test-secret-key reflected by service"}}]}`)
	}))
	defer server.Close()
	a := examplePluginApp(t, "ai-explain")
	entry := a.pluginStatuses[0].Entry
	a.configurePlugin(entry.Manifest)
	if a.modal.Items[len(a.modal.Items)-2].Label != "Test Connection…" {
		t.Fatal("missing configuration test action")
	}
	a.modal.Selected = len(a.modal.Items) - 2
	a.modalAccept()
	if !strings.Contains(strings.Join(a.modal.Body, "\n"), "Enable the reviewed plugin") {
		t.Fatal("disabled plugin was executed")
	}
	if requests.Load() != 0 {
		t.Fatal("disabled plugin sent request")
	}
	for key, value := range map[string]any{"endpoint": server.URL + "/v1/chat/completions", "model": "test-model", "api-key": "test-secret-key"} {
		if err := a.savePluginSetting(entry.Manifest, key, value); err != nil {
			t.Fatal(err)
		}
	}
	a.modal = nil
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })
	d := a.view().Doc
	source := "private document content 中文"
	d.Buffer = text.New(source)
	version := d.Buffer.Version
	a.openPluginSplit(&pluginOutcome{doc: d, buffer: d.Buffer, version: version, result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: "Existing explanation"}}})
	preview := a.pluginPreview()
	a.runPluginCommand("ai-explain", "test-connection") // Same path used by F1.
	waitPluginUI(t, a, func() bool {
		return a.modal != nil && strings.Contains(strings.Join(a.modal.Body, "\n"), "Connection test passed")
	})
	body := strings.Join(a.modal.Body, "\n")
	if !strings.Contains(body, "Elapsed:") || strings.Contains(body, "test-secret-key") {
		t.Fatal("unsafe or incomplete diagnostic", body)
	}
	if requests.Load() != 1 {
		t.Fatal("polling restarted test", requests.Load())
	}
	if a.pluginPreview() != preview || d.Buffer.String() != source || d.Buffer.Version != version {
		t.Fatal("test changed document or explanation")
	}
	// Test Again makes a fresh request and reports an actionable authentication error.
	status.Store(401)
	a.modal.Selected = 0
	a.modalAccept()
	waitPluginUI(t, a, func() bool { return a.modal != nil && strings.Contains(strings.Join(a.modal.Body, "\n"), "HTTP 401") })
	if requests.Load() != 2 {
		t.Fatal("retry did not run exactly once")
	}
	// Close a pending test: its result cannot reopen or replace another dialog.
	a.modal.Selected = 0
	a.modalAccept()
	waitPluginUI(t, a, func() bool { return requests.Load() >= 3 })
	a.modal = nil
	a.showText("Other dialog", "keep this dialog")
	current := a.modal
	settled := false
	time.AfterFunc(350*time.Millisecond, func() { a.post(func() { settled = true }) })
	waitPluginUI(t, a, func() bool { return settled })
	if a.modal != current {
		t.Fatal("late result replaced another dialog")
	}
}

func TestPromptDiagnosticShowsReplyAndRetriesSameCommand(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var payload struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if len(payload.Messages) != 1 || payload.Messages[0].Content != "What is 1 + 1? Reply with the digit only." {
			t.Error("unexpected prompt or leaked document")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"2"}}]}`)
	}))
	defer server.Close()
	a := examplePluginApp(t, "ai-explain")
	manifest := a.pluginStatuses[0].Entry.Manifest
	if err := a.savePluginSetting(manifest, "endpoint", server.URL+"/v1/chat/completions"); err != nil {
		t.Fatal(err)
	}
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })
	source := a.view().Doc.Buffer.String()
	a.configurePlugin(manifest)
	a.modal.Selected = len(a.modal.Items) - 1
	if a.modal.Items[a.modal.Selected].Label != "Test Prompt…" {
		t.Fatal("missing prompt test entry")
	}
	a.modalAccept()
	waitPluginUI(t, a, func() bool {
		return a.modal != nil && strings.Contains(strings.Join(a.modal.Body, "\n"), "Prompt test passed")
	})
	if a.modal.Title != "AI Explain · Test Prompt" || !strings.Contains(strings.Join(a.modal.Body, "\n"), "Reply: 2") {
		t.Fatal("prompt reply missing")
	}
	a.modal.Selected = 0
	a.modalAccept()
	waitPluginUI(t, a, func() bool {
		return a.modal != nil && strings.Contains(strings.Join(a.modal.Body, "\n"), "Prompt test passed")
	})
	if calls.Load() != 2 || a.view().Doc.Buffer.String() != source {
		t.Fatal("retry ran wrong test or changed source")
	}
}
