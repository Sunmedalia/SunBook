package ui

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

func fullScreenDump(a *App) string {
	_, h := a.screen.Size()
	var b strings.Builder
	for y := 0; y < h; y++ {
		b.WriteString(screenRowText(a, y))
		b.WriteByte('\n')
	}
	return b.String()
}

func assertButtonsValid(t *testing.T, a *App, label string) {
	t.Helper()
	w, h := a.screen.Size()
	for i, b := range a.buttons {
		if b.X < 0 || b.Y < 0 || b.X+b.W > w || b.Y >= h {
			t.Fatalf("%s: button out of bounds (%dx%d): %+v", label, w, h, b)
		}
		for _, other := range a.buttons[:i] {
			if b.Y == other.Y && b.X < other.X+other.W && b.X+b.W > other.X {
				t.Fatalf("%s: overlapping buttons (%dx%d): %+v vs %+v", label, w, h, b, other)
			}
		}
	}
}

func samplePluginStatuses() []plugin.Status {
	return []plugin.Status{
		{
			Entry: plugin.Entry{
				Manifest: plugin.Manifest{
					ID:          "ai-explain",
					Name:        "AI Explain",
					Version:     "1.3.1",
					Description: "Explain code with AI in a read-only split beside the original source.",
					Permissions: []string{plugin.ReadDocument, plugin.Network},
					Commands: []plugin.Command{
						{ID: "explain-file", Title: "Explain File / Refresh"},
						{ID: "explain-selection", Title: "Explain Selection / Refresh"},
						{ID: "test-connection", Title: "Test Connection"},
					},
					Settings: []plugin.Setting{
						{ID: "model", Title: "Model", Type: "string", Default: "qwen2.5-coder:7b"},
					},
					SettingsTestCommand: "test-connection",
				},
			},
			State: plugin.Ready,
		},
		{
			Entry: plugin.Entry{
				Manifest: plugin.Manifest{
					ID:          "markdown-tools",
					Name:        "Markdown Tools",
					Version:     "1.2.3",
					Description: "Live Markdown preview beside the editable source, formatting and tasks.",
					Permissions: []string{plugin.ReadDocument, plugin.EditDocument},
					Commands: []plugin.Command{
						{ID: "format-preview", Title: "Format Markdown in Split Preview"},
						{ID: "update-toc", Title: "Update Table of Contents"},
					},
				},
			},
			State: plugin.Disabled,
		},
		{
			Entry: plugin.Entry{
				Manifest: plugin.Manifest{
					ID:          "legacy-lint",
					Name:        "Legacy Lint",
					Version:     "0.9.0",
					Description: "Static analyzer.",
					Permissions: []string{plugin.ReadDocument},
					Commands:    []plugin.Command{{ID: "check", Title: "Run Lint"}},
				},
			},
			State: plugin.Quarantined,
			Error: "process exited unexpectedly",
		},
	}
}

func TestPluginSidebarManagementControlsFilterAndDrawer(t *testing.T) {
	a, mt := testApp(t)
	a.pluginStatuses = samplePluginStatuses()
	a.sidebar = true
	a.sidebarView = "Plugins"
	a.sidebarWidth = 30
	a.focus = "plugins"
	a.pluginSelected = 0

	// Verify layout, button bounds, and terminal-default safety across sizes, themes, and icon modes.
	for _, iconMode := range []string{"auto", "nerd", "unicode", "ascii"} {
		a.cfg.ActivityIcons = iconMode
		for _, themeName := range []string{"sunbook", "github-light", "terminal-default"} {
			preset, ok := config.FindTheme(themeName)
			if !ok {
				t.Fatalf("missing theme %s", themeName)
			}
			a.applyTheme(preset.Theme)
			for _, sz := range []vt.Coord{{X: 120, Y: 34}, {X: 80, Y: 24}, {X: 60, Y: 18}, {X: 45, Y: 12}, {X: 24, Y: 7}} {
				mt.SetSize(sz)
				a.screen.Sync()
				a.draw()
				assertButtonsValid(t, a, fmt.Sprintf("%s-%s-%dx%d", iconMode, themeName, sz.X, sz.Y))
				if themeName == "terminal-default" {
					assertTerminalBackgrounds(t, a)
				}
			}
		}
	}
	a.cfg.ActivityIcons = "nerd"

	// Restore comfortable size and default dark theme for interaction checks.
	preset, _ := config.FindTheme("sunbook")
	a.applyTheme(preset.Theme)
	mt.SetSize(vt.Coord{X: 120, Y: 34})
	a.screen.Sync()
	a.draw()

	dump := fullScreenDump(a)
	for _, expected := range []string{"PLUGINS", "AI Explain", "ready · 1.3.1", "COMMANDS", "Explain File", "Filter plugins"} {
		if !strings.Contains(dump, expected) {
			t.Fatalf("plugins sidebar missing %q:\n%s", expected, dump)
		}
	}
	if len(a.pluginCommandHits) < 2 {
		t.Fatalf("expected clickable sidebar commands for ready plugin, got %+v", a.pluginCommandHits)
	}

	// Verify contextual buttons for Ready + configurable plugin.
	hasCmd := func(id string) bool {
		for _, b := range a.buttons {
			if b.Command == id {
				return true
			}
		}
		return false
	}
	for _, id := range []string{"plugins.store", "plugins.install", "plugins.selectedRun", "plugins.selectedConfigure", "plugins.selectedToggle", "plugins.selectedRestart", "plugins.run"} {
		if !hasCmd(id) {
			t.Fatalf("missing expected plugin button %q in %+v", id, a.buttons)
		}
	}

	// Clicking an unselected plugin selects it (updating drawer to DETAILS) without opening a modal.
	if len(a.sideHits) < 2 {
		t.Fatalf("expected plugin cards in sideHits, got %+v", a.sideHits)
	}
	second := a.sideHits[1]
	click(a, second.X+2, second.Y)
	a.draw()
	if a.pluginSelected != 1 || a.modal != nil {
		t.Fatalf("clicking unselected plugin should select it in place: selected=%d modal=%v", a.pluginSelected, a.modal)
	}
	dump = fullScreenDump(a)
	if !strings.Contains(dump, "DETAILS") || !strings.Contains(dump, "read, edit") {
		t.Fatalf("disabled plugin should show DETAILS & permissions drawer:\n%s", dump)
	}
	if !hasCmd("plugins.selectedRemove") || !hasCmd("plugins.selectedToggle") {
		t.Fatalf("disabled plugin missing Enable/Remove actions: %+v", a.buttons)
	}

	// Clicking the already-selected plugin opens its details modal with summary body.
	click(a, second.X+2, second.Y)
	if a.modal == nil || a.modal.Title != "Markdown Tools" || len(a.modal.Body) == 0 {
		t.Fatalf("clicking selected plugin did not open details with summary body: %+v", a.modal)
	}
	a.modal = nil

	// Keyboard shortcuts: '/' focuses pluginFilter, typing filters list, Esc clears.
	a.focus = "plugins"
	a.key(tcell.NewEventKey(tcell.KeyRune, "/", 0))
	if a.focus != "pluginFilter" {
		t.Fatalf("pressing / did not focus pluginFilter, got %q", a.focus)
	}
	a.paste("legacy")
	a.draw()
	if visible := a.visiblePlugins(); len(visible) != 1 || visible[0] != 2 {
		t.Fatalf("filter 'legacy' got visible=%v, want [2]", visible)
	}
	if a.pluginSelected != 2 {
		t.Fatalf("selection did not snap to filtered plugin, got %d", a.pluginSelected)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.pluginFilter != "" || a.focus != "plugins" {
		t.Fatalf("Esc in filter did not clear filter and return to plugins: filter=%q focus=%q", a.pluginFilter, a.focus)
	}

	// Keyboard shortcut 'c' on AI Explain opens Configure modal directly.
	a.pluginSelected = 0
	a.key(tcell.NewEventKey(tcell.KeyRune, "c", 0))
	if a.modal == nil || !strings.Contains(a.modal.Title, "AI Explain · Configure") {
		t.Fatalf("pressing c did not open Configure modal: %+v", a.modal)
	}
	a.modal = nil

	// Keyboard shortcut 'x' on AI Explain (multiple commands) opens focused command picker.
	a.key(tcell.NewEventKey(tcell.KeyRune, "x", 0))
	if a.modal == nil || a.modal.Title != "AI Explain · Run Command" || len(a.modal.Items) != 3 {
		t.Fatalf("pressing x did not open focused command picker: %+v", a.modal)
	}
	a.modal = nil

	// Keyboard shortcut 'l' opens Health & Logs directly.
	a.key(tcell.NewEventKey(tcell.KeyRune, "l", 0))
	if a.modal == nil || !strings.Contains(a.modal.Title, "AI Explain · ready") {
		t.Fatalf("pressing l did not open health & logs: %+v", a.modal)
	}
	a.modal = nil

	// Ctrl+Shift+X focuses Plugins sidebar from editor.
	a.sidebar = false
	a.focus = "editor"
	a.key(tcell.NewEventKeyEx(tcell.KeyRune, "X", tcell.ModCtrl|tcell.ModShift, true, tcell.KeyX, 1))
	if !a.sidebar || a.sidebarView != "Plugins" || a.focus != "plugins" {
		t.Fatalf("Ctrl+Shift+X did not open Plugins sidebar: sidebar=%v view=%q focus=%q", a.sidebar, a.sidebarView, a.focus)
	}
}

func TestToolbarPluginCommandLauncherAndSplitPreviewActions(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 34})
	a.screen.Sync()
	a.pluginStatuses = samplePluginStatuses()
	a.draw()

	// Top toolbar includes clickable plugins.run button showing ready count.
	foundToolbar := false
	for _, b := range a.buttons {
		if b.Y == 0 && b.Command == "plugins.run" {
			foundToolbar = true
			click(a, b.X+1, b.Y)
			break
		}
	}
	if !foundToolbar {
		t.Fatalf("toolbar missing plugins.run button at width 120: %+v", a.buttons)
	}
	if a.modal == nil || a.modal.Title != "Plugin Commands" {
		t.Fatalf("clicking toolbar Plugins button did not open Plugin Commands modal: %+v", a.modal)
	}
	if len(a.modal.Visible) < 3 || !strings.Contains(a.modal.Visible[0].Label, "AI Explain: Explain File") {
		t.Fatalf("Plugin Commands modal missing ready commands: %+v", a.modal.Visible)
	}
	a.modal = nil

	// Split preview for AI Explain shows Refresh, Source/Read, Copy, Config, and Close buttons.
	d := a.view().Doc
	d.Buffer = text.New("package main\nfunc main() {}\n")
	out := &pluginOutcome{
		id:      "ai-explain",
		command: "explain-file",
		name:    "AI Explain",
		doc:     d,
		buffer:  d.Buffer,
		version: d.Buffer.Version,
		result: plugin.Result{
			Title:   "AI Explanation",
			Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: "# Overview\n\nEntry point."},
		},
	}
	a.openPluginSplit(out)
	a.draw()
	assertButtonsValid(t, a, "split-ai-explain")

	foundCopy, foundConfig, foundClose := false, false, false
	for _, b := range a.buttons {
		if b.Y != 3 {
			continue
		}
		switch b.Command {
		case "plugins.previewCopy":
			foundCopy = true
		case "plugins.previewConfigure":
			foundConfig = true
		case "plugins.previewClose":
			foundClose = true
		}
	}
	if !foundCopy || !foundConfig || !foundClose {
		t.Fatalf("split preview missing actions copy=%v config=%v close=%v buttons=%+v", foundCopy, foundConfig, foundClose, a.buttons)
	}

	// Pressing 'g' in preview opens AI Explain Configure dialog; 'c' copies explanation text.
	a.focus = "markdown"
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", 0))
	if a.modal == nil || !strings.Contains(a.modal.Title, "AI Explain · Configure") {
		t.Fatalf("pressing g in preview did not open Configure modal: %+v", a.modal)
	}
	a.modal = nil
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyRune, "c", 0))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if !strings.Contains(a.clipboard.Text, "# Overview") {
		t.Fatalf("pressing c in preview did not copy explanation content: %q", a.clipboard.Text)
	}

	// Narrow terminal layout keeps Close visible and avoids button overlap.
	for _, sz := range []vt.Coord{{X: 60, Y: 20}, {X: 45, Y: 12}, {X: 24, Y: 7}} {
		mt.SetSize(sz)
		a.screen.Sync()
		a.draw()
		assertButtonsValid(t, a, fmt.Sprintf("split-narrow-%dx%d", sz.X, sz.Y))
	}
}

func TestPluginStoreTwoPaneShowcaseTabsActionsAndThemes(t *testing.T) {
	a, mt := testApp(t)
	a.pluginStatuses = samplePluginStatuses()
	a.pluginCatalog = []plugin.StorePlugin{
		{
			ID:          "ai-explain",
			Name:        "AI Explain",
			Version:     "1.3.1",
			Description: "Explain code with AI in a read-only split beside the original source. Supports local and relayed chat completion services.",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Python 3.9+ (python3)",
			URL:         "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/ai-explain-1.3.1.zip",
			SHA256:      "75b44deb518787bca0b469a25a71eaf7ea44733d0e2268ad23e35d0b284312c1",
		},
		{
			ID:          "markdown-tools",
			Name:        "Markdown Tools",
			Version:     "1.3.0", // Newer than installed 1.2.3 -> triggers Updates tab!
			Description: "Live Markdown preview beside the editable source, explicit formatting, contents and tasks.",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Python 3.9+ (python3)",
			URL:         "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/markdown-tools-1.3.0.zip",
			SHA256:      "824cc083cbed41581ca8234e02a3c6a816a9d89d0f3fa6a9aa6f2123222b4a37",
		},
		{
			ID:          "text-tools",
			Name:        "Text Tools",
			Version:     "1.0.3",
			Description: "Count words and uppercase selections, including Unicode text.",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Python 3.9+ (python3)",
			URL:         "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/text-tools-1.0.3.zip",
			SHA256:      "21883d035a2b710e7dc36831b0f7016f4eee627d936faa5b0addc7e53a86d40e",
		},
	}
	// Mirror installed snapshot in plugin manager via installed map override check:
	// install example text-tools or test via direct store state. Let's use real examplePluginApp for installed checks!
	a2 := examplePluginApp(t, "markdown-tools")
	a2.pluginCatalog = a.pluginCatalog
	a2.pluginCatalog[1].Version = "1.3.0" // newer than example markdown-tools 1.2.3

	mt2 := a2.screen
	_ = mt2
	a2.showPluginStore()
	a2.draw()
	dump := fullScreenDump(a2)
	if a2.modal == nil || a2.modal.pluginStore() == nil {
		t.Fatal("store modal missing Store state")
	}
	if a2.modal.pluginStore().DetailRect.W == 0 {
		t.Fatalf("expected two-pane store showcase on 110x32 screen, got rect=%+v", a2.modal.pluginStore().DetailRect)
	}
	// Verify rich showcase content on initial load (first plugin AI Explain selected immediately).
	for _, want := range []string{"Plugin Store", "All 3", "Avail 2", "Inst 1", "Upd 1", "AI Explain", "Sunmedalia", "Python 3.9+", "Install", "Proxy: Off", "Refresh"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("store showcase missing %q:\n%s", want, dump)
		}
	}

	// Clicking second plugin row selects & previews it in right pane without leaving the Store.
	m := a2.modal
	click(a2, a2.modalRect.X+4, m.ListY+1)
	a2.draw()
	if a2.modal != m || m.Selected != 1 {
		t.Fatalf("clicking unselected plugin row should preview it: modalSame=%v sel=%d", a2.modal == m, m.Selected)
	}
	dump = fullScreenDump(a2)
	if !strings.Contains(dump, "Update available") || !strings.Contains(dump, "Update") || !strings.Contains(dump, "Manage") {
		t.Fatalf("previewing installed plugin with newer store version missing update banner/Update/Manage:\n%s", dump)
	}

	// Pressing Tab cycles filter tabs: all -> available -> installed -> updates -> all.
	a2.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if a2.modal.pluginStore().Filter != "available" || len(a2.modal.Visible) != 2 {
		t.Fatalf("Tab to available failed: filter=%q visible=%d", a2.modal.pluginStore().Filter, len(a2.modal.Visible))
	}
	a2.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if a2.modal.pluginStore().Filter != "installed" || len(a2.modal.Visible) != 1 || a2.modal.Visible[0].Label != "Markdown Tools" {
		t.Fatalf("Tab to installed failed: filter=%q visible=%+v", a2.modal.pluginStore().Filter, a2.modal.Visible)
	}
	a2.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if a2.modal.pluginStore().Filter != "updates" || len(a2.modal.Visible) != 1 || a2.modal.Visible[0].Label != "Markdown Tools" {
		t.Fatalf("Tab to updates failed: filter=%q visible=%+v", a2.modal.pluginStore().Filter, a2.modal.Visible)
	}
	a2.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if a2.modal.pluginStore().Filter != "all" {
		t.Fatalf("Tab wrap to all failed: filter=%q", a2.modal.pluginStore().Filter)
	}

	// Clicking a filter tab with mouse switches directly.
	a2.draw()
	for _, tab := range a2.modal.pluginStore().Tabs {
		if tab.ID == "available" {
			click(a2, tab.Rect.X+1, tab.Rect.Y)
			break
		}
	}
	if a2.modal.pluginStore().Filter != "available" {
		t.Fatalf("clicking Available tab failed: filter=%q", a2.modal.pluginStore().Filter)
	}

	// Description search works in addition to Name search.
	a2.setPluginStoreFilter("all")
	a2.modal.Input = "Unicode"
	a2.filterModal()
	if len(a2.modal.Visible) != 1 || a2.modal.Visible[0].Label != "Text Tools" {
		t.Fatalf("description search 'Unicode' failed: %+v", a2.modal.Visible)
	}

	// Verify narrow fallback and all themes (including terminal-default) render cleanly.
	a.showPluginStore()
	for _, themeName := range []string{"sunbook", "github-light", "terminal-default"} {
		preset, _ := config.FindTheme(themeName)
		a.applyTheme(preset.Theme)
		for _, sz := range []vt.Coord{{X: 120, Y: 34}, {X: 90, Y: 24}, {X: 70, Y: 20}, {X: 45, Y: 12}} {
			mt.SetSize(sz)
			a.screen.Sync()
			a.draw()
			if themeName == "terminal-default" {
				assertTerminalBackgrounds(t, a)
			}
			if sz.X >= pluginStoreSplitMinWidth && a.modal.pluginStore().DetailRect.W == 0 {
				t.Fatalf("wide screen %v lost split showcase", sz)
			}
			if sz.X < pluginStoreSplitMinWidth && a.modal.pluginStore().DetailRect.W != 0 {
				t.Fatalf("narrow screen %v did not collapse to single-pane", sz)
			}
		}
	}
}

func TestPR7ReviewRegressions(t *testing.T) {
	t.Run("StoreShortcutCtrlDAndAltIDoNotConflictWithTabAndGuardInstalling", func(t *testing.T) {
		a := examplePluginApp(t, "markdown-tools")
		a.pluginCatalog = []plugin.StorePlugin{
			{ID: "ai-explain", Name: "AI Explain", Version: "1.3.1", Description: "Explain code", Author: "Sunmedalia", Runtime: "Python 3.9+"},
			{ID: "markdown-tools", Name: "Markdown Tools", Version: "1.2.3", Description: "Format Markdown", Author: "Sunmedalia", Runtime: "Python 3.9+"},
		}
		a.showPluginStore()
		a.draw()
		if strings.Contains(a.modal.Hint, "Ctrl+I") || !strings.Contains(a.modal.Hint, "Ctrl+D") {
			t.Fatalf("store hint should advertise Ctrl+D rather than Ctrl+I: %q", a.modal.Hint)
		}
		// While an install is already running, Ctrl+D must not close the Store modal.
		a.pluginStoreInstalling = true
		storeModal := a.modal
		a.key(tcell.NewEventKey(tcell.KeyCtrlD, "", tcell.ModCtrl))
		if a.modal != storeModal || !strings.Contains(a.message, "already in progress") {
			t.Fatalf("Ctrl+D closed store during active install: modalSame=%v msg=%q", a.modal == storeModal, a.message)
		}
		a.pluginStoreInstalling = false

		// Tab still cycles filter tabs without triggering install/manage.
		a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
		if a.modal == nil || a.modal.pluginStore() == nil || a.modal.pluginStore().Filter != "available" {
			t.Fatalf("Tab did not cycle filter tab: %+v", a.modal)
		}

		// Alt+I on installed plugin (with stale non-matching sidebar filter!) clears filter and opens correct plugin.
		a.setPluginStoreFilter("installed")
		a.setPluginFilter("nonexistent-filter")
		a.key(tcell.NewEventKey(tcell.KeyRune, "i", tcell.ModAlt))
		if a.pluginFilter != "" {
			t.Fatalf("Manage via Alt+I did not clear stale pluginFilter: %q", a.pluginFilter)
		}
		if a.modal == nil || a.modal.Title != "Markdown Tools" {
			t.Fatalf("Manage opened wrong plugin modal: %+v", a.modal)
		}
	})

	t.Run("ManageAndSelectByIDClearNonMatchingPluginFilter", func(t *testing.T) {
		a := examplePluginApp(t, "markdown-tools")
		a.pluginStatuses = append(a.pluginStatuses, plugin.Status{
			Entry: plugin.Entry{Manifest: plugin.Manifest{ID: "ai-explain", Name: "AI Explain", Version: "1.3.1"}},
			State: plugin.Ready,
		})
		a.setPluginFilter("ai")
		a.pluginSelected = 1
		a.storePluginDetails(plugin.StorePlugin{ID: "markdown-tools", Name: "Markdown Tools", Version: "1.2.3"})
		// Items[0] is "Manage installed plugin".
		a.modalAccept()
		if a.pluginFilter != "" {
			t.Fatalf("Manage installed plugin left stale filter %q", a.pluginFilter)
		}
		if a.modal == nil || a.modal.Title != "Markdown Tools" {
			t.Fatalf("Manage opened wrong plugin: %+v", a.modal)
		}
	})

	t.Run("SelectedPluginRunDoesNotOverlapSubtitle", func(t *testing.T) {
		a, _ := testApp(t)
		a.pluginStatuses = samplePluginStatuses()
		a.pluginSelected = 0
		a.selectedPluginRun()
		if a.modal == nil || a.modal.Compact || !a.modal.AutoHeight || a.modal.Subtitle == "" {
			t.Fatalf("unexpected selectedPluginRun modal config: %+v", a.modal)
		}
		a.draw()
		if a.modal.ListY <= a.modalRect.Y+1 {
			t.Fatalf("ListY=%d overlaps subtitle row %d", a.modal.ListY, a.modalRect.Y+1)
		}
		a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
		a.draw()
		subRow := screenRowSlice(a, a.modalRect.X, a.modalRect.Y+1, a.modalRect.W)
		firstItemRow := screenRowSlice(a, a.modalRect.X, a.modal.ListY, a.modalRect.W)
		if !strings.Contains(subRow, "3 command(s)") || strings.Contains(subRow, "Explain File") {
			t.Fatalf("subtitle row corrupted: %q", subRow)
		}
		if !strings.Contains(firstItemRow, "Explain File") || strings.Contains(firstItemRow, "3 command(s)") {
			t.Fatalf("first command row overlapped with subtitle: %q", firstItemRow)
		}
		// Defense in depth: any Compact modal must suppress Subtitle so y+1 cannot overlap.
		a.setModal(&modal{Title: "Compact Check", Subtitle: "ShouldNotDraw", Compact: true, Items: []item{{Label: "Only Item"}}})
		a.draw()
		row1 := screenRowSlice(a, a.modalRect.X, a.modalRect.Y+1, a.modalRect.W)
		if strings.Contains(row1, "ShouldNotDraw") || !strings.Contains(row1, "Only Item") {
			t.Fatalf("compact modal rendered overlapping subtitle: %q", row1)
		}
	})

	t.Run("PluginSidebarCardScrollbarAndScopedWheel", func(t *testing.T) {
		a, mt := testApp(t)
		mt.SetSize(vt.Coord{X: 110, Y: 28})
		a.screen.Sync()
		for i := 0; i < 8; i++ {
			a.pluginStatuses = append(a.pluginStatuses, plugin.Status{
				Entry: plugin.Entry{Manifest: plugin.Manifest{
					ID:          fmt.Sprintf("plug-%d", i),
					Name:        fmt.Sprintf("Plugin %d", i),
					Version:     "1.0.0",
					Description: "Demo plugin",
					Commands:    []plugin.Command{{ID: "run", Title: "Run"}},
				}},
				State: plugin.Ready,
			})
		}
		a.sidebar = true
		a.sidebarView = "Plugins"
		a.focus = "plugins"
		a.pluginSelected = 0
		a.draw()

		if a.pluginListSlots >= len(a.pluginStatuses) {
			t.Fatalf("test setup expected overflow: slots=%d total=%d", a.pluginListSlots, len(a.pluginStatuses))
		}
		// Verify scrollbar thumb and track actually render on the right edge of pluginListRect.
		foundThumb, foundTrack := false, false
		scrollX := a.pluginListRect.X + a.pluginListRect.W - 1
		for y := a.pluginListRect.Y; y < a.pluginListRect.Y+a.pluginListRect.H; y++ {
			ch, _, _ := a.screen.Get(scrollX, y)
			if ch == "▐" {
				foundThumb = true
			}
			if ch == "│" {
				foundTrack = true
			}
		}
		if !foundThumb || !foundTrack {
			t.Fatalf("plugin card scrollbar missing (thumb=%v track=%v) for rect=%+v slots=%d", foundThumb, foundTrack, a.pluginListRect, a.pluginListSlots)
		}

		// Wheel down inside pluginListRect scrolls smoothly and clamps to len-slots.
		maxTop := len(a.pluginStatuses) - a.pluginListSlots
		for range 10 {
			a.mouse(tcell.NewEventMouse(a.pluginListRect.X+2, a.pluginListRect.Y+1, tcell.WheelDown, 0))
		}
		if a.pluginTop != maxTop {
			t.Fatalf("pluginTop=%d, want clamped maxTop=%d", a.pluginTop, maxTop)
		}

		// Wheel over the bottom COMMANDS drawer must not mutate pluginSelected or pluginTop.
		prevTop, prevSel := a.pluginTop, a.pluginSelected
		drawerY := a.pluginListRect.Y + a.pluginListRect.H + 1
		a.mouse(tcell.NewEventMouse(a.sideRect.X+2, drawerY, tcell.WheelUp, 0))
		if a.pluginTop != prevTop || a.pluginSelected != prevSel {
			t.Fatalf("wheel over drawer changed list state: top %d->%d sel %d->%d", prevTop, a.pluginTop, prevSel, a.pluginSelected)
		}
	})

	t.Run("PluginFilterCtrlVPasteAndOffsetResetSafety", func(t *testing.T) {
		a, mt := testApp(t)
		mt.SetSize(vt.Coord{X: 110, Y: 30})
		a.screen.Sync()
		a.pluginStatuses = samplePluginStatuses()
		a.sidebar = true
		a.sidebarView = "Plugins"
		a.focusPluginFilter()
		a.insertPluginFilter(strings.Repeat("long-filter-query-", 4))
		a.draw()
		if a.pluginFilterOffset == 0 {
			t.Fatal("expected long filter query to scroll pluginFilterOffset > 0")
		}
		a.setPluginFilter("")
		if a.pluginFilterOffset != 0 || a.pluginFilterCursor != 0 {
			t.Fatalf("setPluginFilter did not reset offset/cursor: offset=%d cursor=%d", a.pluginFilterOffset, a.pluginFilterCursor)
		}
		// Even with an artificially stale offset before redraw, clicking filter rect must never panic.
		a.pluginFilterOffset = 42
		click(a, a.pluginFilterRect.X+2, a.pluginFilterRect.Y)
		if a.pluginFilterOffset != 0 || a.pluginFilterCursor != 0 {
			t.Fatalf("stale offset was not clamped on click: offset=%d cursor=%d", a.pluginFilterOffset, a.pluginFilterCursor)
		}
		// Ctrl+V in pluginFilter invokes clipboard paste without dropping focus.
		a.clipboard.SetInternal("markdown")
		a.key(tcell.NewEventKey(tcell.KeyCtrlV, "", tcell.ModCtrl))
		waitUpdates(t, a, func() bool { return a.pluginFilter != "" || a.message != "" })
		if a.focus != "pluginFilter" {
			t.Fatalf("Ctrl+V changed focus to %q", a.focus)
		}
	})

	t.Run("SemverUpdateCheckAndStoreScrollbarAndWheelReset", func(t *testing.T) {
		cases := []struct {
			inst, store string
			wantUpdate  bool
		}{
			{"1.2.3", "1.3.0", true},
			{"1.9.0", "1.10.0", true},
			{"1.2.3-rc.1", "1.2.3", true},
			{"1.2.3-alpha.2", "1.2.3-alpha.10", true},
			{"1.4.0", "1.3.1", false},
			{"1.3.1", "1.3.1", false},
			{"1.2.3", "1.2.3-rc.1", false},
		}
		for _, tc := range cases {
			if got := storeHasUpdate(tc.inst, tc.store); got != tc.wantUpdate {
				t.Fatalf("storeHasUpdate(%q, %q) = %v, want %v", tc.inst, tc.store, got, tc.wantUpdate)
			}
		}

		// Local installed 1.2.3 vs older Store 1.0.0 must NOT report Update available.
		a := examplePluginApp(t, "markdown-tools")
		a.pluginCatalog = []plugin.StorePlugin{
			{
				ID:          "markdown-tools",
				Name:        "Markdown Tools",
				Version:     "1.0.0",
				Description: strings.Repeat("Long markdown description sentence for scrollbar check. ", 12),
				Author:      "Sunmedalia",
				Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
				Runtime:     "Python 3.9+ (python3)",
				SHA256:      "824cc083cbed41581ca8234e02a3c6a816a9d89d0f3fa6a9aa6f2123222b4a37",
			},
			{
				ID:          "text-tools",
				Name:        "Text Tools",
				Version:     "1.0.3",
				Description: "Count words.",
				Author:      "Sunmedalia",
				Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
				Runtime:     "Python 3.9+ (python3)",
				SHA256:      "21883d035a2b710e7dc36831b0f7016f4eee627d936faa5b0addc7e53a86d40e",
			},
		}
		a.showPluginStore()
		a.draw()
		if a.modal.pluginStore().Counts.Updates != 0 {
			t.Fatalf("newer local plugin was misclassified as update: counts=%+v", a.modal.pluginStore().Counts)
		}
		dump := fullScreenDump(a)
		if strings.Contains(dump, "Update available") || !strings.Contains(dump, "newer than Store 1.0.0") {
			t.Fatalf("newer local plugin banner incorrect:\n%s", dump)
		}

		// Right-pane scrollbar uses a.base background (matching detail pane surface).
		dr := a.modal.pluginStore().DetailRect
		if a.modal.pluginStore().DetailLines <= dr.H-4 {
			t.Fatalf("expected detail overflow for scrollbar check: lines=%d rect=%+v", a.modal.pluginStore().DetailLines, dr)
		}
		_, sbStyle, _ := a.screen.Get(dr.X+dr.W-1, dr.Y+3)
		if sbStyle.GetBackground() != a.base.GetBackground() {
			t.Fatalf("store detail scrollbar bg=%v, want base bg=%v", sbStyle.GetBackground(), a.base.GetBackground())
		}

		// Mouse wheel on left list resets right-pane DetailTop to 0.
		a.modal.pluginStore().DetailTop = 3
		a.mouse(tcell.NewEventMouse(a.modalRect.X+4, a.modal.ListY, tcell.WheelDown, 0))
		if a.modal.Selected == 0 || a.modal.pluginStore().DetailTop != 0 {
			t.Fatalf("left-list wheel did not reset DetailTop: sel=%d top=%d", a.modal.Selected, a.modal.pluginStore().DetailTop)
		}
	})
}

func TestPluginUIVisualReview(t *testing.T) {
	if os.Getenv("SUNBOOK_VISUAL_DUMP") == "" {
		t.Skip("set SUNBOOK_VISUAL_DUMP=1 to print rendered screens")
	}
	a, mt := testApp(t)
	a.cfg.ActivityIcons = "unicode"
	a.pluginStatuses = samplePluginStatuses()
	mt.SetSize(vt.Coord{X: 112, Y: 30})
	a.screen.Sync()
	a.sidebar = true
	a.sidebarView = "Plugins"
	a.sidebarWidth = 28
	a.focus = "plugins"
	a.pluginSelected = 0
	a.draw()
	t.Logf("\n=== 1. PLUGINS SIDEBAR (READY SELECTED) ===\n%s", fullScreenDump(a))

	a.pluginSelected = 1
	a.draw()
	t.Logf("\n=== 2. PLUGINS SIDEBAR (DISABLED SELECTED) ===\n%s", fullScreenDump(a))

	d := a.view().Doc
	d.Buffer = text.New("package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n")
	a.openPluginSplit(&pluginOutcome{
		id:      "ai-explain",
		command: "explain-file",
		name:    "AI Explain",
		doc:     d,
		buffer:  d.Buffer,
		version: d.Buffer.Version,
		result: plugin.Result{
			Title:   "AI Explanation",
			Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: "# Overview\n\nPrints `hi` from `main()`."},
		},
	})
	a.sidebar = false
	a.focus = "markdown"
	a.draw()
	t.Logf("\n=== 3. PLUGIN SPLIT PREVIEW (AI EXPLAIN) ===\n%s", fullScreenDump(a))
	a.closePluginSplit()

	a2 := examplePluginApp(t, "markdown-tools")
	a2.cfg.ActivityIcons = "unicode"
	a2.pluginCatalog = []plugin.StorePlugin{
		{
			ID:          "ai-explain",
			Name:        "AI Explain",
			Version:     "1.3.1",
			Description: "Explain code with AI in a read-only split beside the original source. Supports local and relayed chat completion services.",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Python 3.9+ (python3)",
			SHA256:      "75b44deb518787bca0b469a25a71eaf7ea44733d0e2268ad23e35d0b284312c1",
		},
		{
			ID:          "markdown-tools",
			Name:        "Markdown Tools",
			Version:     "1.3.0",
			Description: "Live Markdown preview beside the editable source, explicit formatting, contents and tasks.",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Python 3.9+ (python3)",
			SHA256:      "824cc083cbed41581ca8234e02a3c6a816a9d89d0f3fa6a9aa6f2123222b4a37",
		},
		{
			ID:          "text-tools",
			Name:        "Text Tools",
			Version:     "1.0.3",
			Description: "Count words and uppercase selections, including Unicode text.",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Python 3.9+ (python3)",
			SHA256:      "21883d035a2b710e7dc36831b0f7016f4eee627d936faa5b0addc7e53a86d40e",
		},
	}
	a2.showPluginStore()
	a2.draw()
	t.Logf("\n=== 4. PLUGIN STORE SHOWCASE (WIDE 110x32) ===\n%s", fullScreenDump(a2))

	a2.modal.Selected = 1
	a2.draw()
	t.Logf("\n=== 5. PLUGIN STORE SHOWCASE (UPDATE AVAILABLE) ===\n%s", fullScreenDump(a2))
}
