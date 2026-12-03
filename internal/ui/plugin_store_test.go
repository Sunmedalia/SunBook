package ui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/plugin"
)

func TestPluginStoreSearchAndInstalledDetails(t *testing.T) {
	a := examplePluginApp(t)
	a.pluginCatalog = []plugin.StorePlugin{
		{ID: "text-tools", Name: "Text Tools", Version: "1.0.0", Description: "Count words", Author: "Sunmedalia", Runtime: "Python 3.9+"},
		{ID: "markdown-tools", Name: "Markdown Tools", Version: "1.2.0", Description: "Format Markdown", Author: "Sunmedalia", Runtime: "Python 3.9+"},
	}
	a.showPluginStore()
	if !a.modal.Filter || !a.modal.InputEnabled {
		t.Fatal("store cannot search")
	}
	a.modal.Input = "Markdown"
	a.filterModal()
	if len(a.modal.Visible) != 1 || a.modal.Visible[0].Label != "Markdown Tools" {
		t.Fatal(a.modal.Visible)
	}
	a.storePluginDetails(a.pluginCatalog[0])
	if a.modal.Items[0].Label != "Manage installed plugin" {
		t.Fatal(a.modal.Items)
	}
	a.storePluginDetails(a.pluginCatalog[1])
	if a.modal.Items[0].Label != "Install from GitHub" || !strings.Contains(strings.Join(a.modal.Body, " "), "Python 3.9+") {
		t.Fatal(a.modal)
	}
}

func TestPluginProxyCheckboxPersists(t *testing.T) {
	a := examplePluginApp(t)
	p := plugin.StorePlugin{ID: "markdown-tools", Name: "Markdown Tools", Version: "1.2.0"}
	for _, enabled := range []bool{true, false} {
		a.storePluginDetails(p)
		checkbox := a.modal.Items[1]
		if !strings.Contains(checkbox.Label, "Use gh-proxy") {
			t.Fatal(checkbox)
		}
		checkbox.Action()
		cfg, err := config.Load(a.cfg.FilePath)
		if err != nil || cfg.PluginUseGHProxy != enabled || a.pluginStoreClient().UseGHProxy != enabled {
			t.Fatal(cfg, err)
		}
		expected := "[ ]"
		if enabled {
			expected = "[x]"
		}
		if !strings.HasPrefix(a.modal.Items[1].Label, expected) {
			t.Fatal(a.modal.Items)
		}
	}
}
func TestPluginProxySaveFailureKeepsSelection(t *testing.T) {
	a := examplePluginApp(t)
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"broken":`), 0600); err != nil {
		t.Fatal(err)
	}
	a.pluginProxyItem(func() { t.Fatal("applied failed setting") }).Action()
	if a.cfg.PluginUseGHProxy {
		t.Fatal("failed save changed proxy")
	}
}

type uiStoreRoundTrip func(*http.Request) (*http.Response, error)

func (f uiStoreRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPluginStoreOneClickUpdatePreservesSettingsReviewsAndHandlesFailure(t *testing.T) {
	pkg100, err := os.ReadFile("../../marketplace/packages/send-to-terminal-1.0.0.zip")
	if err != nil {
		t.Fatal(err)
	}
	pkg110, err := os.ReadFile("../../marketplace/packages/send-to-terminal-1.1.0.zip")
	if err != nil {
		t.Fatal(err)
	}
	sum100 := sha256.Sum256(pkg100)
	sum110 := sha256.Sum256(pkg110)

	const url100 = "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/send-to-terminal-1.0.0.zip"
	const url110 = "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/send-to-terminal-1.1.0.zip"

	p100 := plugin.StorePlugin{
		ID:          "send-to-terminal",
		Name:        "Send to Terminal",
		Version:     "1.0.0",
		Description: "Send selected code to terminal.",
		Author:      "Sunmedalia",
		Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
		Runtime:     "Python 3.9+ (python3)",
		URL:         url100,
		SHA256:      hex.EncodeToString(sum100[:]),
	}
	p110 := p100
	p110.Version = "1.1.0"
	p110.URL = url110
	p110.SHA256 = hex.EncodeToString(sum110[:])

	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 34})
	a.screen.Sync()
	a.plugins.Close()
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.plugins = plugin.NewManager(a.ctx, a.pluginDirectory())
	a.pluginStoreHTTP = &http.Client{Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case url100:
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(pkg100)), Header: make(http.Header), Request: r}, nil
		case url110:
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(pkg110)), Header: make(http.Header), Request: r}, nil
		default:
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header), Request: r}, nil
		}
	})}

	// 1. Install v1.0.0 via Store, enable it, and persist custom user settings.
	if _, err := a.pluginStoreClient().Install(a.ctx, a.plugins, p100); err != nil {
		t.Fatal(err)
	}
	a.refreshPlugins()
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && len(a.pluginStatuses) == 1 })
	if a.pluginStatuses[0].Entry.Manifest.Version != "1.0.0" {
		t.Fatalf("expected v1.0.0 installed, got %+v", a.pluginStatuses[0])
	}
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	savedSettings := map[string]map[string]any{
		"send-to-terminal": {
			"agent-patterns":  "my-custom-agent",
			"target-strategy": "prefer-agent",
		},
	}
	if err := config.SavePluginSettings(a.cfg.FilePath, savedSettings); err != nil {
		t.Fatal(err)
	}
	a.cfg.PluginSettings = savedSettings

	// 2. Failed update (bad SHA-256) must preserve running v1.0.0, config, and settings.
	bad110 := p110
	bad110.SHA256 = strings.Repeat("0", 64)
	a.pluginCatalog = []plugin.StorePlugin{bad110}
	a.showPluginStore()
	a.draw()

	// Two-pane Store shows Update (primary) and Manage (secondary).
	var updateAct, manageAct pluginStoreAction
	for _, act := range a.modal.Store.Actions {
		if act.ID == "update" {
			updateAct = act
		}
		if act.ID == "manage" {
			manageAct = act
		}
	}
	if updateAct.Rect.W == 0 || !updateAct.Primary || manageAct.Rect.W == 0 || manageAct.Primary {
		t.Fatalf("expected primary Update and secondary Manage actions, got %+v", a.modal.Store.Actions)
	}

	// Clicking Manage opens plugin details with Update entry at top.
	click(a, manageAct.Rect.X+1, manageAct.Rect.Y)
	if a.modal == nil || a.modal.Title != "Send to Terminal" || len(a.modal.Items) == 0 || !strings.Contains(a.modal.Items[0].Label, "Update to 1.1.0") {
		t.Fatalf("expected Manage details to offer Update to 1.1.0: %+v", a.modal)
	}
	a.modal = nil

	// Trigger failed update via Store Ctrl+D.
	a.showPluginStore()
	a.draw()
	a.key(tcell.NewEventKey(tcell.KeyCtrlD, "", tcell.ModCtrl))
	waitPluginUI(t, a, func() bool { return !a.pluginStoreInstalling && strings.Contains(a.message, "SHA-256") })
	if a.pluginStatuses[0].State != plugin.Ready || a.pluginStatuses[0].Entry.Manifest.Version != "1.0.0" {
		t.Fatalf("failed update disrupted running v1.0.0: %+v", a.pluginStatuses[0])
	}
	cfgAfterFail, err := config.Load(a.cfg.FilePath)
	if err != nil || !cfgAfterFail.Plugins["send-to-terminal"].Enabled {
		t.Fatalf("failed update altered enabled preference: %+v err=%v", cfgAfterFail.Plugins, err)
	}

	// 3. Valid one-click update from Store button replaces v1.0.0 -> v1.1.0,
	// persists disabled state, preserves .plugin-settings.json, and opens permission review.
	a.pluginCatalog = []plugin.StorePlugin{p110}
	a.storePluginDetails(p110)
	if len(a.modal.Items) < 2 || !strings.Contains(a.modal.Items[0].Label, "Update to 1.1.0 from GitHub") || a.modal.Items[1].Label != "Manage installed plugin" {
		t.Fatalf("unexpected details modal items for updateable plugin: %+v", a.modal.Items)
	}
	a.modal = nil

	a.showPluginStore()
	a.draw()
	updateAct = pluginStoreAction{}
	for _, act := range a.modal.Store.Actions {
		if act.ID == "update" {
			updateAct = act
			break
		}
	}
	click(a, updateAct.Rect.X+1, updateAct.Rect.Y)

	// Wait until update finishes, refreshes, and opens the permission review modal for v1.1.0.
	waitPluginUI(t, a, func() bool {
		return !a.pluginStoreInstalling && !a.pluginRefreshing &&
			len(a.pluginStatuses) == 1 &&
			a.pluginStatuses[0].Entry.Manifest.Version == "1.1.0" &&
			a.pluginStatuses[0].State == plugin.Disabled &&
			a.modal != nil && a.modal.Title == "Enable Send to Terminal?"
	})
	if !strings.Contains(a.modal.Subtitle, "v1.1.0") {
		t.Fatalf("expected v1.1.0 in review subtitle, got %q", a.modal.Subtitle)
	}

	// Verify disabled state persisted on disk and user plugin settings were preserved.
	cfgAfterUpdate, err := config.Load(a.cfg.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if cfgAfterUpdate.Plugins["send-to-terminal"].Enabled {
		t.Fatal("updated plugin must remain disabled on disk until reviewed")
	}
	if cfgAfterUpdate.PluginSettings["send-to-terminal"]["agent-patterns"] != "my-custom-agent" ||
		cfgAfterUpdate.PluginSettings["send-to-terminal"]["target-strategy"] != "prefer-agent" {
		t.Fatalf("update did not preserve user plugin settings: %+v", cfgAfterUpdate.PluginSettings)
	}

	// 4. Accepting the review modal enables v1.1.0 and exposes the new toolbar Send button beside Find.
	a.modalAccept()
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	filePath := filepath.Join(a.root, "demo.go")
	writeOpenFixture(t, filePath, "package demo\n")
	if err := a.openFile(filePath, false); err != nil {
		t.Fatal(err)
	}
	a.draw()
	foundSend := false
	for _, b := range a.buttons {
		if b.Y == 0 && b.Command == "plugin.send-to-terminal/send" {
			foundSend = true
			break
		}
	}
	if !foundSend {
		t.Fatalf("updated send-to-terminal v1.1.0 did not expose editor toolbar Send button: %+v", a.buttons)
	}

	// 5. While an update finishes, an unrelated open modal must not be interrupted.
	a.pluginReviewAfterRefresh = "send-to-terminal"
	a.setPluginEnabled(a.pluginStatuses[0], false)
	a.palette()
	paletteModal := a.modal
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Disabled })
	if a.modal != paletteModal {
		t.Fatalf("background refresh interrupted open modal: got %+v", a.modal)
	}
}
