package ui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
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
	for _, act := range a.modal.pluginStore().Actions {
		if act.ID == "update" {
			updateAct = act
		}
		if act.ID == "manage" {
			manageAct = act
		}
	}
	if updateAct.Rect.W == 0 || !updateAct.Primary || manageAct.Rect.W == 0 || manageAct.Primary {
		t.Fatalf("expected primary Update and secondary Manage actions, got %+v", a.modal.pluginStore().Actions)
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
	for _, act := range a.modal.pluginStore().Actions {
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

func TestPluginStoreUpdateReviewFixesEdgeCases(t *testing.T) {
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

	otherPlugin := plugin.StorePlugin{
		ID:          "text-tools",
		Name:        "Text Tools",
		Version:     "1.0.4",
		Description: "Count words.",
		Author:      "Sunmedalia",
		Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
		Runtime:     "Python 3.9+ (python3)",
		URL:         "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/text-tools-1.0.4.zip",
		SHA256:      strings.Repeat("b", 64),
	}

	t.Run("OpenStoreSyncsAfterUpdateAndKeepsOtherInstallLabelAndClearsLastResult", func(t *testing.T) {
		a, mt := testApp(t)
		mt.SetSize(vt.Coord{X: 120, Y: 34})
		a.screen.Sync()
		a.plugins.Close()
		a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
		a.plugins = plugin.NewManager(a.ctx, a.pluginDirectory())

		downloadStarted := make(chan struct{}, 1)
		releaseDownload := make(chan struct{})
		a.pluginStoreHTTP = &http.Client{Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case url100:
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(pkg100)), Header: make(http.Header), Request: r}, nil
			case url110:
				select {
				case downloadStarted <- struct{}{}:
				default:
				}
				<-releaseDownload
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(pkg110)), Header: make(http.Header), Request: r}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
			}
		})}

		if _, err := a.pluginStoreClient().Install(a.ctx, a.plugins, p100); err != nil {
			t.Fatal(err)
		}
		a.refreshPlugins()
		waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && len(a.pluginStatuses) == 1 })
		a.lastPluginResult = &pluginOutcome{id: "send-to-terminal", name: "Send to Terminal"}

		// Kick off update, then re-open Store while download is in progress.
		a.pluginCatalog = []plugin.StorePlugin{p110, otherPlugin}
		a.updateStorePlugin(p110, "1.0.0")
		<-downloadStarted

		a.showPluginStore()
		// Highlight uninstalled Text Tools while Send to Terminal is updating:
		// its button must stay "Install" (disabled), NOT "Installing…".
		a.modal.Selected = 1
		a.draw()
		for _, act := range a.modal.pluginStore().Actions {
			if act.ID == "install" && (act.Label != "Install" || !act.Disabled) {
				t.Fatalf("unrelated plugin button during another plugin's update = %+v, want disabled 'Install'", act)
			}
		}

		// Filter to Send to Terminal and keep Store open until update completes.
		a.modal.Input = "Send"
		a.modal.Cursor = len(a.modal.Input)
		a.filterModal()
		a.modal.Selected = 0
		a.draw()
		if !strings.Contains(fullScreenDump(a), "Updating…") {
			t.Fatalf("expected Updating… while update in progress:\n%s", fullScreenDump(a))
		}

		close(releaseDownload)
		waitPluginUI(t, a, func() bool {
			return !a.pluginStoreInstalling && !a.pluginRefreshing &&
				a.modal != nil && a.modal.pluginStore() != nil &&
				a.modal.pluginStore().Counts.Updates == 0
		})
		if a.modal.Input != "Send" {
			t.Fatalf("Store refresh lost search query: %q", a.modal.Input)
		}
		if a.lastPluginResult != nil {
			t.Fatalf("stale lastPluginResult for updated plugin was not cleared: %+v", a.lastPluginResult)
		}
		a.draw()
		dump := fullScreenDump(a)
		if strings.Contains(dump, "Update available") || !strings.Contains(dump, "Installed 1.1.0") {
			t.Fatalf("open Store modal did not refresh to v1.1.0:\n%s", dump)
		}
		for _, act := range a.modal.pluginStore().Actions {
			if act.ID == "update" {
				t.Fatalf("stale Update button remained after update completed: %+v", a.modal.pluginStore().Actions)
			}
		}
	})

	t.Run("InvalidAndMissingDirectoryPluginsNeverMisclassifiedAsUpdatable", func(t *testing.T) {
		if storeHasUpdate("", "1.1.0") || storeHasUpdate("1.0.0", "") {
			t.Fatal("storeHasUpdate must return false for empty version")
		}

		a, mt := testApp(t)
		mt.SetSize(vt.Coord{X: 120, Y: 34})
		a.screen.Sync()
		a.plugins.Close()
		a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
		a.plugins = plugin.NewManager(a.ctx, a.pluginDirectory())
		a.pluginStoreHTTP = &http.Client{Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == url110 {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(pkg110)), Header: make(http.Header), Request: r}, nil
			}
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
		})}
		a.pluginCatalog = []plugin.StorePlugin{p110}

		// Case 1: Missing directory for an enabled plugin -> treated as available to reinstall.
		a.cfg.Plugins = map[string]plugin.Preference{"send-to-terminal": {Enabled: true, Fingerprint: "old"}}
		a.refreshPlugins()
		waitPluginUI(t, a, func() bool {
			return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Invalid
		})

		a.showPluginStore()
		a.draw()
		if a.modal.pluginStore().Counts.Installed != 0 || a.modal.pluginStore().Counts.Updates != 0 || a.modal.pluginStore().Counts.Available != 1 {
			t.Fatalf("missing-dir plugin misclassified in Store counts: %+v", a.modal.pluginStore().Counts)
		}
		a.storePluginDetails(p110)
		if a.modal.Items[0].Label != "Install from GitHub" {
			t.Fatalf("missing-dir plugin details should offer Install from GitHub, got %+v", a.modal.Items)
		}
		a.modal = nil
		a.pluginSelected = 0
		a.pluginDetails()
		for _, it := range a.modal.Items {
			if strings.Contains(it.Label, "Update to") {
				t.Fatalf("Invalid missing-dir pluginDetails unexpectedly offered Update: %+v", a.modal.Items)
			}
		}
		a.modal = nil

		// Clicking Install from Store succeeds and reinstalls cleanly.
		a.installStorePlugin(p110)
		waitPluginUI(t, a, func() bool {
			return !a.pluginStoreInstalling && !a.pluginRefreshing &&
				len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Disabled &&
				a.pluginStatuses[0].Entry.Manifest.Version == "1.1.0"
		})

		// Case 2: Corrupted plugin.json on disk (folder exists, Version == "") ->
		// counted as installed, NOT updatable, and no broken empty-version strings.
		if err := os.WriteFile(filepath.Join(a.pluginDirectory(), "send-to-terminal", "plugin.json"), []byte("{bad"), 0600); err != nil {
			t.Fatal(err)
		}
		a.refreshPlugins()
		waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Invalid })

		a.showPluginStore()
		a.draw()
		if a.modal.pluginStore().Counts.Installed != 1 || a.modal.pluginStore().Counts.Updates != 0 {
			t.Fatalf("corrupt-manifest plugin misclassified in Store counts: %+v", a.modal.pluginStore().Counts)
		}
		dump := fullScreenDump(a)
		if !strings.Contains(dump, "Installed (invalid)") || strings.Contains(dump, "Installed  ↑") || strings.Contains(dump, "v · invalid") {
			t.Fatalf("unexpected Store rendering for invalid plugin:\n%s", dump)
		}
		a.storePluginDetails(p110)
		if !strings.Contains(a.modal.Subtitle, "Status: Installed (invalid)") || a.modal.Items[0].Label != "Manage installed plugin" {
			t.Fatalf("unexpected details modal for invalid plugin: sub=%q items=%+v", a.modal.Subtitle, a.modal.Items)
		}
	})

	t.Run("ConfigSaveFailurePreservedInUpdateNotification", func(t *testing.T) {
		a, _ := testApp(t)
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
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
			}
		})}

		if _, err := a.pluginStoreClient().Install(a.ctx, a.plugins, p100); err != nil {
			t.Fatal(err)
		}
		a.refreshPlugins()
		waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && len(a.pluginStatuses) == 1 })

		// Break config.json so config.SavePlugins fails after the update swap succeeds.
		if err := os.WriteFile(a.cfg.FilePath, []byte(`{"broken":`), 0600); err != nil {
			t.Fatal(err)
		}
		a.updateStorePlugin(p110, "1.0.0")
		waitPluginUI(t, a, func() bool {
			return !a.pluginStoreInstalling && !a.pluginRefreshing &&
				len(a.pluginStatuses) == 1 && a.pluginStatuses[0].Entry.Manifest.Version == "1.1.0"
		})
		if !strings.Contains(a.message, "could not save config") || !strings.Contains(a.message, "Updated Send to Terminal to 1.1.0") {
			t.Fatalf("config save failure was overwritten in notification: %q", a.message)
		}
	})

	t.Run("SchemaV2PlatformMetadataAndUnavailableGuard", func(t *testing.T) {
		a, mt := testApp(t)
		mt.SetSize(vt.Coord{X: 120, Y: 34})
		a.screen.Sync()
		curPlat := runtime.GOOS + "/" + runtime.GOARCH
		a.pluginCatalog = []plugin.StorePlugin{
			{
				ID:          "native-go",
				Name:        "Native Go Plugin",
				Version:     "2.0.0",
				Description: "Zero-dependency Go binary plugin.",
				Author:      "Sunmedalia",
				Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
				Runtime:     "Native Go binary",
				Platforms: map[string]plugin.StoreArtifact{
					curPlat: {
						URL:     "https://github.com/Sunmedalia/SunBook-plugins/releases/download/v2/native-go.zip",
						SHA256:  strings.Repeat("a", 64),
						Runtime: "Native Go (" + curPlat + ")",
					},
				},
			},
			{
				ID:          "other-arch",
				Name:        "Other Arch Plugin",
				Version:     "2.0.0",
				Description: "Unsupported host arch plugin.",
				Author:      "Sunmedalia",
				Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
				Runtime:     "Native Go binary",
				Platforms: map[string]plugin.StoreArtifact{
					"plan9/mips": {
						URL:    "https://github.com/Sunmedalia/SunBook-plugins/releases/download/v2/other.zip",
						SHA256: strings.Repeat("b", 64),
					},
				},
			},
		}
		a.showPluginStore()
		a.draw()
		dump := fullScreenDump(a)
		if !strings.Contains(dump, "Native Go ("+curPlat+")") || !strings.Contains(dump, "Platforms") {
			t.Fatalf("expected v2 platform runtime and platforms list in preview:\n%s", dump)
		}

		// Select the unsupported-platform plugin and confirm Install is disabled and guarded.
		a.modal.Selected = 1
		a.draw()
		dump = fullScreenDump(a)
		if !strings.Contains(dump, "Unavailable for "+curPlat) {
			t.Fatalf("expected unavailable status banner for unsupported arch:\n%s", dump)
		}
		a.triggerStorePrimaryAction(a.modal)
		if !strings.Contains(a.message, "has no package for "+curPlat) || a.pluginStoreInstalling {
			t.Fatalf("expected unavailable guard notification, got msg=%q installing=%v", a.message, a.pluginStoreInstalling)
		}
	})

	t.Run("PlatformAwareUpdateChecksAcrossStoreListInstalledDetailsAndUniversalFallback", func(t *testing.T) {
		a, mt := testApp(t)
		mt.SetSize(vt.Coord{X: 120, Y: 34})
		a.screen.Sync()
		a.plugins.Close()
		a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
		a.plugins = plugin.NewManager(a.ctx, a.pluginDirectory())
		a.pluginStoreHTTP = &http.Client{Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == url100 {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(pkg100)), Header: make(http.Header), Request: r}, nil
			}
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
		})}

		// Install v1.0.0 of send-to-terminal locally.
		if _, err := a.pluginStoreClient().Install(a.ctx, a.plugins, p100); err != nil {
			t.Fatal(err)
		}
		a.refreshPlugins()
		waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && len(a.pluginStatuses) == 1 })

		// Case 1: Store v2.0.0 only provides another platform -> NOT updatable anywhere.
		otherOnlyV2 := plugin.StorePlugin{
			ID:          "send-to-terminal",
			Name:        "Send to Terminal",
			Version:     "2.0.0",
			Description: "Native Go binary.",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Native Go binary",
			Platforms: map[string]plugin.StoreArtifact{
				"plan9/mips": {
					URL:    "https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.0.0/send-to-terminal-2.0.0-plan9-mips.zip",
					SHA256: strings.Repeat("c", 64),
				},
			},
		}
		a.pluginCatalog = []plugin.StorePlugin{otherOnlyV2}
		if _, ok := a.storeUpdateForPlugin("send-to-terminal", "1.0.0"); ok {
			t.Fatal("storeUpdateForPlugin must return false when newer version lacks current-platform artifact")
		}

		a.showPluginStore()
		a.draw()
		if a.modal.pluginStore().Counts.Installed != 1 || a.modal.pluginStore().Counts.Updates != 0 {
			t.Fatalf("expected Installed=1 Updates=0 for unavailable platform update, got %+v", a.modal.pluginStore().Counts)
		}
		if a.modal.Items[0].Badge == "↑" || strings.Contains(a.modal.Items[0].Detail, "↑") {
			t.Fatalf("store list must not show update badge for unavailable platform: %+v", a.modal.Items[0])
		}
		dump := fullScreenDump(a)
		curPlat := runtime.GOOS + "/" + runtime.GOARCH
		if !strings.Contains(dump, "unavailable for "+curPlat) {
			t.Fatalf("expected unavailable banner in preview:\n%s", dump)
		}

		// Store details modal must not offer Update and must explain unavailability.
		a.storePluginDetails(otherOnlyV2)
		for _, it := range a.modal.Items {
			if strings.HasPrefix(it.Label, "Update to ") {
				t.Fatalf("storePluginDetails unexpectedly offered update: %+v", it)
			}
		}
		if !strings.Contains(a.modal.Subtitle, "unavailable for "+curPlat) {
			t.Fatalf("storePluginDetails subtitle missing platform unavailability: %q", a.modal.Subtitle)
		}

		// Installed plugin details modal (plugins.go) must not offer Update either.
		a.modal = nil
		a.pluginSelected = 0
		a.pluginDetails()
		for _, it := range a.modal.Items {
			if strings.HasPrefix(it.Label, "Update to ") {
				t.Fatalf("installed pluginDetails unexpectedly offered unavailable update: %+v", it)
			}
		}

		// Case 2: Store v2.0.0 has another platform entry PLUS top-level universal fallback -> updatable everywhere!
		withUniversalFallback := otherOnlyV2
		withUniversalFallback.URL = url110
		withUniversalFallback.SHA256 = hex.EncodeToString(sum110[:])
		a.pluginCatalog = []plugin.StorePlugin{withUniversalFallback}

		if got, ok := a.storeUpdateForPlugin("send-to-terminal", "1.0.0"); !ok || got.Version != "2.0.0" {
			t.Fatalf("expected universal fallback to be updatable, got ok=%v ver=%q", ok, got.Version)
		}
		a.showPluginStore()
		a.draw()
		if a.modal.pluginStore().Counts.Installed != 1 || a.modal.pluginStore().Counts.Updates != 1 {
			t.Fatalf("expected Installed=1 Updates=1 for universal fallback update, got %+v", a.modal.pluginStore().Counts)
		}
		if a.modal.Items[0].Badge != "↑" || !strings.Contains(a.modal.Items[0].Detail, "Installed 1.0.0 ↑") {
			t.Fatalf("expected update badge in store list for universal fallback, got %+v", a.modal.Items[0])
		}
		a.modal = nil
		a.pluginSelected = 0
		a.pluginDetails()
		foundUpdate := false
		for _, it := range a.modal.Items {
			if it.Label == "Update to 2.0.0…" {
				foundUpdate = true
				break
			}
		}
		if !foundUpdate {
			t.Fatalf("installed pluginDetails missing Update action for universal fallback: %+v", a.modal.Items)
		}
	})

	t.Run("LegacyWasmPluginOffersStoreUpdateInStoreAndDetailsAndPreservesSettings", func(t *testing.T) {
		a, _ := testApp(t)
		a.plugins.Close()
		a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
		a.plugins = plugin.NewManager(a.ctx, a.pluginDirectory())
		a.pluginStoreHTTP = &http.Client{Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == url110 {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(pkg110)), Header: make(http.Header), Request: r}, nil
			}
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
		})}

		// Pre-populate an installed legacy WASI v1.0.0 package (with module, no command)
		// plus user plugin settings and enabled preference from before upgrading SunBook.
		wasmDir := filepath.Join(a.pluginDirectory(), "send-to-terminal")
		if err := os.MkdirAll(wasmDir, 0700); err != nil {
			t.Fatal(err)
		}
		legacyManifest := `{
			"module": "plugin.wasm",
			"id": "send-to-terminal",
			"name": "Send to Terminal",
			"version": "1.0.0",
			"apiVersion": 1,
			"runtime": "wasm",
			"permissions": ["document.read"],
			"commands": [{"id": "send", "title": "Send"}]
		}`
		if err := os.WriteFile(filepath.Join(wasmDir, "plugin.json"), []byte(legacyManifest), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wasmDir, "plugin.wasm"), []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, 0600); err != nil {
			t.Fatal(err)
		}
		if err := config.SavePluginSettings(a.cfg.FilePath, map[string]map[string]any{
			"send-to-terminal": {"agent-patterns": "legacy-agent", "target-strategy": "prefer-agent"},
		}); err != nil {
			t.Fatal(err)
		}
		a.cfg.Plugins = map[string]plugin.Preference{"send-to-terminal": {Enabled: true, Fingerprint: "legacy-fp"}}
		a.pluginCatalog = []plugin.StorePlugin{p110}

		a.refreshPlugins()
		waitPluginUI(t, a, func() bool {
			return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Invalid
		})
		if !strings.Contains(a.pluginStatuses[0].Error, "WebAssembly WASI") {
			t.Fatalf("expected explicit WASI removal error, got %q", a.pluginStatuses[0].Error)
		}

		// Store recognizes the installed v1.0.0 legacy package as updatable to v1.1.0.
		a.showPluginStore()
		a.draw()
		if a.modal.pluginStore().Counts.Installed != 1 || a.modal.pluginStore().Counts.Updates != 1 {
			t.Fatalf("expected Installed=1 Updates=1 for legacy WASI plugin, got %+v", a.modal.pluginStore().Counts)
		}
		a.modal = nil

		// Installed plugin details modal must still expose the Store update action alongside the error.
		a.pluginSelected = 0
		a.pluginDetails()
		if a.modal == nil || len(a.modal.Items) == 0 || a.modal.Items[0].Label != "Update to 1.1.0…" {
			t.Fatalf("expected pluginDetails to offer Update to 1.1.0… for legacy WASI plugin, got %+v", a.modal)
		}
		bodyText := strings.Join(a.modal.Body, "\n")
		if !strings.Contains(bodyText, "WebAssembly WASI") {
			t.Fatalf("expected pluginDetails body to explain WASI removal, got %q", bodyText)
		}

		// Accepting the Update item replaces the legacy WASI package with v1.1.0, preserves settings, and opens review.
		a.modalAccept()
		waitPluginUI(t, a, func() bool {
			return !a.pluginStoreInstalling && !a.pluginRefreshing &&
				len(a.pluginStatuses) == 1 &&
				a.pluginStatuses[0].Entry.Manifest.Version == "1.1.0" &&
				a.pluginStatuses[0].State == plugin.Disabled &&
				a.modal != nil && a.modal.Title == "Enable Send to Terminal?"
		})
		cfgAfter, err := config.Load(a.cfg.FilePath)
		if err != nil {
			t.Fatal(err)
		}
		if cfgAfter.Plugins["send-to-terminal"].Enabled {
			t.Fatal("migrated plugin must remain disabled until re-approved")
		}
		if cfgAfter.PluginSettings["send-to-terminal"]["agent-patterns"] != "legacy-agent" ||
			cfgAfter.PluginSettings["send-to-terminal"]["target-strategy"] != "prefer-agent" {
			t.Fatalf("migration update did not preserve plugin settings: %+v", cfgAfter.PluginSettings)
		}
	})
}
