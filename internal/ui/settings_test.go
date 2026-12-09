package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/text"
)

func TestSettingsSwitchIconsPersistsAndPreservesEditorState(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":2,"theme":{"name":"nord"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.typeInput("draft 👩‍💻")
	doc, head := a.view().Doc, a.view().Head()
	clickCommand(t, a, "app.settings")
	if !a.settingsTabActive() {
		t.Fatal("activity gear did not open Settings tab")
	}
	a.settingsTab.Selected = 1
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.modal == nil || a.modal.Title != "File Icon Theme" {
		t.Fatal("Settings did not open file icons")
	}
	// File Icon Theme choices: 0=Auto, 1=Nerd Font, 2=Expressive, 3=Classic.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.cfg.FileIcons != "classic" || a.modal != nil {
		t.Fatal("Classic selection did not apply", a.cfg.FileIcons)
	}
	if !a.settingsTabActive() {
		t.Fatal("returning from File Icon Theme should stay on Settings tab")
	}
	cfg, err := config.Load(a.cfg.FilePath)
	if err != nil || cfg.FileIcons != "classic" || cfg.ActivityIcons != a.cfg.ActivityIcons || cfg.Theme.Name != "nord" || cfg.TabSize != 2 {
		t.Fatal("icon settings did not persist or overwrote theme/editor settings", cfg, err)
	}
	if mark, _ := a.fileIcon("main.py", false, false); mark != "Py" {
		t.Fatal("Classic no longer contains the original Python icon", mark)
	}
	clickCommand(t, a, "app.settings")
	a.settingsTab.Selected = 2
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	// Button & Sidebar Icons choices: 0=Auto, 1=Nerd Font, 2=Unicode, 3=ASCII.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	cfg, err = config.Load(a.cfg.FilePath)
	if err != nil || cfg.FileIcons != "classic" || cfg.ActivityIcons != "unicode" || a.actionIcon("app.settings", "Settings") != "⚙" {
		t.Fatal("action icons cannot be saved independently", cfg, err)
	}
	a.execute("view.fileIcons")
	// Currently selected is 3 (Classic); move up once to 2 (Expressive).
	a.key(tcell.NewEventKey(tcell.KeyUp, "", 0))
	a.modalAccept()
	if a.cfg.FileIcons != "expressive" || a.cfg.ActivityIcons != "unicode" {
		t.Fatal("changing file icons changed button icons", a.cfg.FileIcons, a.cfg.ActivityIcons)
	}
	if a.view().Doc != doc || a.view().Head() != head || doc.Buffer.String() != "draft 👩‍💻" || !doc.Dirty() {
		t.Fatal("switching icon settings changed the editor")
	}
	a.execute("view.fileIcons")
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.cfg.FileIcons != "expressive" {
		t.Fatal("cancelling icon picker applied an unconfirmed selection")
	}
}

func TestSettingsThemeEntryShowsCurrentThemeAndPersistsSelection(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.typeInput("keep my draft")
	doc := a.view().Doc
	clickCommand(t, a, "app.settings")
	if !a.settingsTabActive() || a.settingsTab.Visible[0].Label != "Theme…" || a.settingsTab.Visible[0].Detail != "SunBook" {
		t.Fatal("Settings must expose the current theme as its first entry", a.settingsTab)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.modal == nil || a.modal.Title != "Color Theme" {
		t.Fatal("Theme in Settings did not open the theme picker")
	}
	a.paste("GitHub Light")
	a.modalAccept()
	cfg, err := config.Load(a.cfg.FilePath)
	if err != nil || cfg.Theme.Name != "github-light" || a.view().Doc != doc || doc.Buffer.String() != "keep my draft" {
		t.Fatal("Settings did not save the chosen theme or changed the document", err)
	}
	if !a.settingsTabActive() || a.settingsTab.Visible[0].Detail != "GitHub Light" {
		t.Fatal("Settings tab did not stay open and refresh the current theme name")
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	for _, name := range []string{"Auto", "Terminal Default"} {
		found := false
		for _, choice := range a.modal.Visible {
			if strings.HasPrefix(choice.Label, name) {
				found = true
			}
		}
		if !found {
			t.Fatal("Settings theme picker is missing a terminal theme", name)
		}
	}
}

func TestFileIconThemesKeepOriginalAndRenderDistinctMeasuredMascots(t *testing.T) {
	a, _ := testApp(t)
	cases := []struct{ path, classic, expressive, nerd string }{
		{"main.PY", "Py", "🐍", "\ue73c"}, {"stub.pyi", "Py", "🐍", "\ue73c"}, {"main.rs", "Rs", "🦀", "\ue7a8"},
		{"app.go", "Go", "🐹", "\ue627"}, {"App.java", "Jav", "☕", "\ue738"}, {"app.rb", "Rb", "💎", "\ue739"},
		{"app.php", "PHP", "🐘", "\ue73d"}, {"App.swift", "Sw", "🐦", "\ue755"}, {"Dockerfile", "Dkr", "🐳", "\uf308"},
		{"Cargo.toml", "Tom", "🦀", "\ue7a8"}, {"pyproject.toml", "Tom", "🐍", "\ue73c"},
		{"README.md", "Md", "📖", "\uf02d"}, {"package.json", "{}", "📦", "\ue71e"}, {"package-lock.json", "{}", "🔒", "\uf023"},
		{"index.ts", "TS", "🔷", "\ue628"}, {"index.tsx", "TSX", "🌊", "\ue628"}, {"types.d.ts", "dTS", "📐", "\ue628"},
		{"data.sqlite", "DB", "💾", "\uf1c0"}, {"report.csv", "CSV", "📊", "\uf1c3"}, {"unknown.bin", "▤", "📄", "\uf15b"},
	}
	for _, tc := range cases {
		for _, theme := range []string{"classic", "expressive", "nerd"} {
			a.cfg.FileIcons = theme
			mark, _ := a.fileIcon(tc.path, false, false)
			want := tc.classic
			if theme == "expressive" {
				want = tc.expressive
			} else if theme == "nerd" {
				want = tc.nerd
			}
			wantSpan := text.Width(mark, 4) + 1
			if theme == "nerd" {
				wantSpan = 3
			}
			if mark != want || a.fileIconSpan(tc.path, false, false) != wantSpan || text.Width(mark, 4) > fileIconWidth-1 {
				t.Fatal("icon theme lost a file mapping or overlaps its filename", tc.path, theme, mark, want)
			}
		}
	}
	for _, mark := range expressiveLanguageMarks {
		if strings.ContainsRune(mark, '\ufe0f') || text.Width(mark, 4) != 2 {
			t.Fatal("expressive language icon must be pure width-2 without FE0F", mark)
		}
	}
}

func TestIconSettingsSaveFailureStillAppliesForSession(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	a.chooseFileIcons()
	a.modal.Selected = 3
	a.modalAccept()
	if a.cfg.FileIcons != "classic" || !strings.Contains(a.message, "could not save") {
		t.Fatal("save failure lost the chosen icons or did not report persistence failure")
	}
	raw, _ := os.ReadFile(a.cfg.FilePath)
	if string(raw) != "invalid" {
		t.Fatal("icon picker overwrote an invalid config")
	}
}

func TestSettingsWorkspaceTabLifecycleSwitchingAndClose(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 34})
	a.screen.Sync()
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.typeInput("hello world")
	doc := a.view().Doc

	// Open Settings as an editor workspace tab alongside the file tab.
	clickCommand(t, a, "app.settings")
	a.draw()
	if !a.settingsTabActive() || a.focus != "settings" {
		t.Fatalf("expected active Settings workspace tab, active=%v focus=%q", a.settingsTabActive(), a.focus)
	}
	if a.modal != nil {
		t.Fatal("Settings should open as a workspace tab, not a modal")
	}
	// Must occupy full editor pane area (reclaiming breadcrumbs height) and show two columns on 120 cols.
	if a.settingsTab.AreaRect.W < 80 || a.settingsTab.AreaRect.H < 24 {
		t.Fatalf("Settings tab area too small: %+v", a.settingsTab.AreaRect)
	}
	if a.settingsTab.DetailRect.W < 30 {
		t.Fatalf("expected wide two-column inspector pane, got DetailRect=%+v", a.settingsTab.DetailRect)
	}

	// Verify ⚙ Settings tab sits in the editor tab bar alongside the document tab.
	var docTab, settingsTab paneTabHit
	for _, h := range a.paneTabHits {
		if h.Special == "settings" {
			settingsTab = h
		} else if h.Doc == doc {
			docTab = h
		}
	}
	if settingsTab.W == 0 || docTab.W == 0 {
		t.Fatalf("expected both doc tab and Settings tab in paneTabHits: %+v", a.paneTabHits)
	}

	// Clicking the file tab deactivates Settings while keeping the Settings tab pinned in the tab bar.
	click(a, docTab.X+2, docTab.Y)
	if a.settingsTabActive() || !a.settingsTabOpen() || a.focus != "editor" {
		t.Fatalf("clicking file tab did not switch cleanly: open=%v active=%v focus=%q", a.settingsTabOpen(), a.settingsTabActive(), a.focus)
	}

	// Ctrl+Tab cycles back to the Settings tab.
	a.execute("view.nextTab")
	if !a.settingsTabActive() || a.focus != "settings" {
		t.Fatalf("Ctrl+Tab did not cycle back to Settings tab: active=%v focus=%q", a.settingsTabActive(), a.focus)
	}

	// Clicking the file tab and then clicking the Settings tab body re-activates it.
	a.draw()
	click(a, docTab.X+2, docTab.Y)
	a.draw()
	click(a, settingsTab.X+2, settingsTab.Y)
	if !a.settingsTabActive() || a.focus != "settings" {
		t.Fatal("clicking Settings tab did not re-activate it")
	}

	// Clicking × on the Settings tab closes it and returns focus to the editor without touching doc.
	a.draw()
	for _, h := range a.paneTabHits {
		if h.Special == "settings" {
			settingsTab = h
		}
	}
	click(a, settingsTab.X+settingsTab.W-2, settingsTab.Y)
	if a.settingsTabOpen() || a.focus != "editor" || a.view().Doc != doc || doc.Buffer.String() != "hello world" {
		t.Fatalf("closing Settings tab failed: open=%v focus=%q text=%q", a.settingsTabOpen(), a.focus, doc.Buffer.String())
	}

	// Re-open and close with Ctrl+W.
	a.settings()
	a.key(tcell.NewEventKey(tcell.KeyCtrlW, "", tcell.ModCtrl))
	if a.settingsTabOpen() || a.focus != "editor" {
		t.Fatalf("Ctrl+W did not close Settings tab: open=%v focus=%q", a.settingsTabOpen(), a.focus)
	}
}

func TestSettingsTabCategoriesSearchInPlaceControlsAndReset(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 124, Y: 36})
	a.screen.Sync()
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")

	a.settings()
	a.draw()

	// 1. Switch category tabs via keyboard (1..6, Tab, Shift+Tab) and mouse click.
	a.key(tcell.NewEventKey(tcell.KeyRune, "3", 0)) // Editor category
	if a.settingsTab.Category != settingsCatEditor || len(a.settingsTab.Visible) == 0 {
		t.Fatalf("key '3' did not switch to Editor tab: cat=%q count=%d", a.settingsTab.Category, len(a.settingsTab.Visible))
	}
	for _, e := range a.settingsTab.Visible {
		if e.Category != settingsCatEditor {
			t.Fatalf("non-editor entry %q leaked into Editor tab", e.Label)
		}
	}
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if a.settingsTab.Category != settingsCatCodeAI {
		t.Fatalf("Tab did not advance to Code & AI, got %q", a.settingsTab.Category)
	}
	a.draw()
	// Click "Tools & Remote" category tab.
	clickedTools := false
	for _, tab := range a.settingsTab.CategoryTabs {
		if tab.ID == settingsCatToolsRemote {
			click(a, tab.Rect.X+2, tab.Rect.Y)
			clickedTools = true
			break
		}
	}
	if !clickedTools || a.settingsTab.Category != settingsCatToolsRemote {
		t.Fatalf("clicking Tools & Remote tab failed: clicked=%v cat=%q", clickedTools, a.settingsTab.Category)
	}

	// 2. Real-time cross-category search via '/' finds Tab Size even while on Tools & Remote tab!
	a.key(tcell.NewEventKey(tcell.KeyRune, "/", 0))
	if a.focus != "settingsSearch" {
		t.Fatalf("'/' did not focus settingsSearch, got %q", a.focus)
	}
	a.paste("tabSize")
	if len(a.settingsTab.Visible) != 1 || a.settingsTab.Visible[0].ID != "tabSize" {
		t.Fatalf("cross-category search for tabSize failed: %+v", a.settingsTab.Visible)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.focus != "settings" {
		t.Fatalf("Enter in settingsSearch should move focus to settings list, got %q", a.focus)
	}

	// 3. In-place stepper adjustment via keyboard (←/→) and inline mouse [+]/[-] without closing Settings.
	a.key(tcell.NewEventKey(tcell.KeyLeft, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyLeft, "", 0))
	if a.cfg.TabSize != 2 || !a.settingsTabActive() {
		t.Fatalf("← on Tab Size failed: tabSize=%d active=%v", a.cfg.TabSize, a.settingsTabActive())
	}
	a.draw()
	if len(a.settingsTab.ListRows) == 0 || a.settingsTab.ListRows[0].IncRect.W == 0 {
		t.Fatalf("missing inline stepper hit rects on Tab Size row: %+v", a.settingsTab.ListRows)
	}
	inc := a.settingsTab.ListRows[0].IncRect
	click(a, inc.X+1, inc.Y)
	if a.cfg.TabSize != 3 {
		t.Fatalf("clicking inline [+] did not increment tabSize to 3, got %d", a.cfg.TabSize)
	}
	// Click preset chip "8" in the right inspector!
	a.draw()
	clickedPreset := false
	for _, opt := range a.settingsTab.OptionHits {
		if opt.Value == "8" {
			click(a, opt.Rect.X+1, opt.Rect.Y)
			clickedPreset = true
			break
		}
	}
	if !clickedPreset || a.cfg.TabSize != 8 {
		t.Fatalf("clicking right-pane preset 8 failed: clicked=%v tabSize=%d", clickedPreset, a.cfg.TabSize)
	}
	saved, err := config.Load(a.cfg.FilePath)
	if err != nil || saved.TabSize != 8 {
		t.Fatalf("TabSize=8 did not persist: cfg=%+v err=%v", saved, err)
	}

	// 4. Modified-only filter shows Tab Size, and 'r' resets it back to default 4!
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0)) // clears search query, stays open
	if !a.settingsTabActive() || a.settingsTab.Query != "" {
		t.Fatalf("Esc with active query should clear query without closing tab: active=%v q=%q", a.settingsTabActive(), a.settingsTab.Query)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "m", 0))
	if !a.settingsTab.OnlyModified || len(a.settingsTab.Visible) != 1 || a.settingsTab.Visible[0].ID != "tabSize" {
		t.Fatalf("Modified filter did not isolate tabSize: onlyMod=%v vis=%+v", a.settingsTab.OnlyModified, a.settingsTab.Visible)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "r", 0))
	if a.cfg.TabSize != config.Default().TabSize {
		t.Fatalf("'r' did not reset TabSize to default 4, got %d", a.cfg.TabSize)
	}
	if len(a.settingsTab.Visible) != 0 {
		t.Fatalf("expected 0 modified entries after reset, got %d", len(a.settingsTab.Visible))
	}
	// Esc clears OnlyModified filter without closing Settings.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if !a.settingsTabActive() || a.settingsTab.OnlyModified {
		t.Fatalf("Esc should clear OnlyModified first: active=%v mod=%v", a.settingsTabActive(), a.settingsTab.OnlyModified)
	}

	// 5. Right-pane 1-click enum option card (Tool Probe Shell: interactive) applies immediately.
	a.setSettingsCategory(settingsCatToolsRemote)
	for i, e := range a.settingsTab.Visible {
		if e.ID == "toolProbeShell" {
			a.settingsTab.Selected = i
			break
		}
	}
	a.draw()
	clickedOpt := false
	for _, opt := range a.settingsTab.OptionHits {
		if opt.Value == "interactive" {
			click(a, opt.Rect.X+2, opt.Rect.Y)
			clickedOpt = true
			break
		}
	}
	if !clickedOpt || a.cfg.EffectiveToolProbeShell() != "interactive" {
		t.Fatalf("clicking interactive option card failed: clicked=%v got=%q", clickedOpt, a.cfg.EffectiveToolProbeShell())
	}
}

func TestSettingsTabUtilitiesExpandSplitJSONAndNarrowFallback(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 32})
	a.screen.Sync()
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":4}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.sidebar = true
	a.settings()
	a.draw()
	normalW := a.settingsTab.AreaRect.W

	// Expand mode hides sidebar and gives Settings wider space, then restores cleanly.
	a.key(tcell.NewEventKey(tcell.KeyRune, "f", 0))
	a.draw()
	if !a.settingsTab.Expanded || a.sidebar || a.settingsTab.AreaRect.W <= normalW {
		t.Fatalf("Expand did not enlarge Settings tab: exp=%v sidebar=%v w=%d->%d", a.settingsTab.Expanded, a.sidebar, normalW, a.settingsTab.AreaRect.W)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "f", 0))
	a.draw()
	if a.settingsTab.Expanded || !a.sidebar {
		t.Fatalf("Restore did not restore sidebar: exp=%v sidebar=%v", a.settingsTab.Expanded, a.sidebar)
	}

	// Split JSON opens config.json in a side-by-side pane while keeping Settings tab live!
	a.openConfigJSON(true)
	a.draw()
	if len(a.editorPanes()) != 2 {
		t.Fatalf("Split JSON expected 2 editor panes, got %d", len(a.editorPanes()))
	}
	if !a.settingsTabActive() {
		t.Fatal("Settings tab should remain active in left pane after Split JSON")
	}
	if filepath.Base(a.view().Doc.Path) != "config.json" {
		t.Fatalf("active right split doc = %q, want config.json", a.view().Doc.Path)
	}

	// Narrow/tiny terminal gracefully falls back to single column and clears geometry when tiny.
	mt.SetSize(vt.Coord{X: 60, Y: 22})
	a.screen.Sync()
	a.draw()
	if a.settingsTab.ListRect.W == 0 {
		t.Fatal("narrow fallback did not render Settings list")
	}
	mt.SetSize(vt.Coord{X: 16, Y: 5})
	a.screen.Sync()
	a.draw()
	if a.settingsTab.AreaRect != (rect{}) || len(a.settingsTab.ListRows) != 0 {
		t.Fatalf("tiny terminal did not clear Settings hitboxes: area=%+v rows=%d", a.settingsTab.AreaRect, len(a.settingsTab.ListRows))
	}
}

func TestSettingsTabSidebarAndPanelCloseReturnsFocusToSettingsNotHiddenFile(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 32})
	a.screen.Sync()
	filePath := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(filePath, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.open(filePath); err != nil {
		t.Fatal(err)
	}
	doc := a.view().Doc

	// Open Settings tab, focus Explorer (Ctrl+Shift+E), then collapse sidebar (Ctrl+B).
	a.settings()
	a.draw()
	a.execute("view.explorer")
	if a.focus != "tree" {
		t.Fatalf("expected tree focus, got %q", a.focus)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlB, "", tcell.ModCtrl))
	if a.sidebar || a.focus != "settings" {
		t.Fatalf("closing sidebar while Settings is active must focus settings: sidebar=%v focus=%q", a.sidebar, a.focus)
	}

	// Pressing 'j' and Ctrl+S must navigate Settings and never modify or save the hidden file.
	prevSel := a.settingsTab.Selected
	a.key(tcell.NewEventKey(tcell.KeyRune, "j", 0))
	a.key(tcell.NewEventKey(tcell.KeyCtrlS, "", tcell.ModCtrl))
	if a.settingsTab.Selected != prevSel+1 {
		t.Fatalf("'j' did not move Settings selection: %d -> %d", prevSel, a.settingsTab.Selected)
	}
	if doc.Buffer.String() != "original" || doc.Dirty() {
		t.Fatalf("hidden document was modified while Settings was visible: %q dirty=%v", doc.Buffer.String(), doc.Dirty())
	}
	disk, err := os.ReadFile(filePath)
	if err != nil || string(disk) != "original" {
		t.Fatalf("hidden file on disk was modified: %q err=%v", string(disk), err)
	}

	// Esc from Explorer and closing Problems/Zen also return focus to Settings.
	a.execute("view.explorer")
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.focus != "settings" {
		t.Fatalf("Esc from Explorer returned focus %q, want settings", a.focus)
	}
	a.execute("view.problems")
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.focus != "settings" {
		t.Fatalf("Esc from Problems returned focus %q, want settings", a.focus)
	}

	// Defense in depth: even if focus is coerced to "editor" while Settings is active, keys stay in Settings.
	a.focus = "editor"
	a.key(tcell.NewEventKey(tcell.KeyRune, "j", 0))
	a.key(tcell.NewEventKey(tcell.KeyCtrlS, "", tcell.ModCtrl))
	if a.focus != "settings" || doc.Buffer.String() != "original" {
		t.Fatalf("editor fallback leaked input into hidden doc: focus=%q text=%q", a.focus, doc.Buffer.String())
	}
}

func TestSettingsTabReopenUnmaximizesCompetingEditorPane(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 32})
	a.screen.Sync()
	a.settings()
	leftPaneID := a.settingsTabHostPaneID()
	a.draw()

	// Split editor right and maximize the right pane, hiding the left Settings host pane.
	rightPane := a.splitEditorAxis(splitHorizontal)
	if rightPane == nil || rightPane.ID == leftPaneID {
		t.Fatalf("expected distinct right split pane, left=%d right=%+v", leftPaneID, rightPane)
	}
	a.maximizedPaneID = rightPane.ID
	a.draw()
	if !a.findPane(leftPaneID).Collapsed {
		t.Fatal("expected left Settings host pane to be collapsed while right pane is maximized")
	}

	// Re-invoking app.settings must clear the competing maximize and reveal Settings.
	a.execute("app.settings")
	a.draw()
	if a.maximizedPaneID != 0 {
		t.Fatalf("expected competing maximizedPaneID to clear, got %d", a.maximizedPaneID)
	}
	if a.findPane(leftPaneID).Collapsed || a.settingsTab.AreaRect.W == 0 {
		t.Fatalf("Settings host pane remained hidden after reopen: collapsed=%v area=%+v", a.findPane(leftPaneID).Collapsed, a.settingsTab.AreaRect)
	}
	if a.activeEditorID != leftPaneID || a.focus != "settings" {
		t.Fatalf("unexpected focus/pane after reopen: editorID=%d focus=%q", a.activeEditorID, a.focus)
	}
}

func TestSettingsTabLegacyUppercaseShortcutsWithoutShiftMod(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  tcell.ModMask
	}{
		{"legacy_no_shift_mod", 0},
		{"modern_with_shift_mod", tcell.ModShift},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, mt := testApp(t)
			mt.SetSize(vt.Coord{X: 120, Y: 32})
			a.screen.Sync()
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(cfgPath, []byte(`{"tabSize":2}`+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			a.cfg.FilePath = cfgPath
			a.cfg.TabSize = 2

			a.settings()
			// Select Tab Size (modified from default 4 -> 2).
			for i, e := range a.settingsTab.Visible {
				if e.ID == "tabSize" {
					a.settingsTab.Selected = i
					break
				}
			}

			// Uppercase 'R' must reload from disk, NOT reset Tab Size back to 4!
			a.key(tcell.NewEventKey(tcell.KeyRune, "R", tc.mod))
			if a.cfg.TabSize != 2 {
				t.Fatalf("'R' (mod=%v) reset tabSize to %d instead of reloading", tc.mod, a.cfg.TabSize)
			}
			if !strings.Contains(a.message, "up to date") && !strings.Contains(a.message, "Reloaded") {
				t.Fatalf("'R' (mod=%v) did not trigger reload notice, got %q", tc.mod, a.message)
			}

			// Uppercase 'D' must open Dependency Check modal.
			a.key(tcell.NewEventKey(tcell.KeyRune, "D", tc.mod))
			if a.modal == nil {
				t.Fatalf("'D' (mod=%v) did not open Doctor modal", tc.mod)
			}
			a.dismissModal()

			// Uppercase 'E' must open config.json in a side-by-side split pane while keeping Settings active.
			a.key(tcell.NewEventKey(tcell.KeyRune, "E", tc.mod))
			if len(a.editorPanes()) != 2 {
				t.Fatalf("'E' (mod=%v) opened in same pane instead of split: panes=%d", tc.mod, len(a.editorPanes()))
			}
			if !a.settingsTabActive() || filepath.Base(a.view().Doc.Path) != "config.json" {
				t.Fatalf("'E' (mod=%v) split state unexpected: settingsActive=%v doc=%q", tc.mod, a.settingsTabActive(), a.view().Doc.Path)
			}
		})
	}
}

func TestSettingsTabReloadReportsInvalidConfigError(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{`), 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg.FilePath = cfgPath
	a.settings()

	// Invalid JSON must report failure, never "already up to date", even on repeated presses.
	for attempt := 0; attempt < 2; attempt++ {
		a.reloadSettingsFromDisk()
		if !strings.Contains(a.message, "Config reload failed") {
			t.Fatalf("attempt %d: invalid config reported %q, want failure message", attempt, a.message)
		}
		if strings.Contains(a.message, "up to date") {
			t.Fatalf("attempt %d: invalid config falsely reported up to date: %q", attempt, a.message)
		}
	}

	// Fixing config.json reloads cleanly and applies new setting, then second reload reports up to date.
	if err := os.WriteFile(cfgPath, []byte(`{"tabSize":2}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.reloadSettingsFromDisk()
	if a.cfg.TabSize != 2 || !strings.Contains(a.message, "Reloaded") {
		t.Fatalf("valid reload failed: tabSize=%d msg=%q", a.cfg.TabSize, a.message)
	}
	a.reloadSettingsFromDisk()
	if !strings.Contains(a.message, "already up to date") {
		t.Fatalf("no-op reload msg = %q, want already up to date", a.message)
	}
}

func TestSettingsTabReselectSameCategoryClearsSearchResults(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 32})
	a.screen.Sync()
	a.settings()
	total := len(a.settingsTab.AllEntries)

	// Search "tabSize" on All tab, press Enter, then press '1' (All again).
	a.key(tcell.NewEventKey(tcell.KeyRune, "/", 0))
	a.paste("tabSize")
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if len(a.settingsTab.Visible) != 1 {
		t.Fatalf("expected 1 search result, got %d", len(a.settingsTab.Visible))
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "1", 0))
	if a.settingsTab.Query != "" || len(a.settingsTab.Visible) != total {
		t.Fatalf("pressing '1' on All did not restore full list: query=%q visible=%d want=%d", a.settingsTab.Query, len(a.settingsTab.Visible), total)
	}

	// Same via mouse click on the active All category tab pill.
	a.key(tcell.NewEventKey(tcell.KeyRune, "/", 0))
	a.paste("tabSize")
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	a.draw()
	clickedAll := false
	for _, tab := range a.settingsTab.CategoryTabs {
		if tab.ID == settingsCatAll {
			click(a, tab.Rect.X+1, tab.Rect.Y)
			clickedAll = true
			break
		}
	}
	if !clickedAll || a.settingsTab.Query != "" || len(a.settingsTab.Visible) != total {
		t.Fatalf("clicking All tab did not clear search results: clicked=%v query=%q visible=%d want=%d", clickedAll, a.settingsTab.Query, len(a.settingsTab.Visible), total)
	}
}

func TestSettingsTabNarrowCategoryArrowAndListScrollbarStayScrolled(t *testing.T) {
	// 1. Narrow 36-col terminal: clicking the category bar right arrow scrolls and stays scrolled.
	a, mt := testApp(t)
	a.sidebar = false
	mt.SetSize(vt.Coord{X: 36, Y: 24})
	a.screen.Sync()
	a.settings()
	a.draw()
	if a.settingsTab.TabNextRect.W == 0 {
		t.Fatalf("expected category right scroll arrow on 36-col terminal, area=%+v tabs=%+v", a.settingsTab.AreaRect, a.settingsTab.CategoryTabs)
	}
	click(a, a.settingsTab.TabNextRect.X, a.settingsTab.TabNextRect.Y)
	a.draw()
	if a.settingsTab.TabScroll != 1 {
		t.Fatalf("category right arrow snapped back to %d, want 1", a.settingsTab.TabScroll)
	}
	if a.settingsTab.TabPrevRect.W == 0 {
		t.Fatal("expected category left scroll arrow after scrolling right")
	}

	// 2. Clicking near the bottom of the Settings list scrollbar keeps Top scrolled on next frame.
	mt.SetSize(vt.Coord{X: 110, Y: 22})
	a.screen.Sync()
	a.draw()
	var listBar contentScrollbar
	foundBar := false
	for _, sb := range a.scrollbars {
		if sb.Kind == "settingsList" {
			listBar = sb
			foundBar = true
			break
		}
	}
	if !foundBar {
		t.Fatal("expected settingsList scrollbar on 110x22 terminal")
	}
	click(a, listBar.X, listBar.Y+listBar.H-1)
	scrolledTop := a.settingsTab.Top
	if scrolledTop == 0 {
		t.Fatal("clicking bottom of settingsList scrollbar did not scroll Top")
	}
	a.draw()
	if a.settingsTab.Top != scrolledTop {
		t.Fatalf("settingsList scrollbar jumped back on redraw: %d -> %d", scrolledTop, a.settingsTab.Top)
	}

	// Pressing Down reveals the active selection smoothly again.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.draw()
	if a.settingsTab.Selected < a.settingsTab.Top || a.settingsTab.Selected >= a.settingsTab.Top+a.settingsTab.ListRect.H {
		t.Fatalf("keyboard Down did not bring Selected=%d into viewport [%d, %d)", a.settingsTab.Selected, a.settingsTab.Top, a.settingsTab.Top+a.settingsTab.ListRect.H)
	}
}

func TestSettingsTabBlocksDocumentMutatingCommandsFromPalette(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 32})
	a.screen.Sync()
	filePath := filepath.Join(t.TempDir(), "draft.txt")
	if err := os.WriteFile(filePath, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.open(filePath); err != nil {
		t.Fatal(err)
	}
	doc := a.view().Doc
	a.typeInput("edited ")
	if doc.Buffer.String() != "edited original" || !doc.Dirty() {
		t.Fatalf("expected dirty modified buffer, got %q dirty=%v", doc.Buffer.String(), doc.Dirty())
	}

	a.settings()
	a.draw()
	if !a.settingsTabActive() || a.focus != "settings" {
		t.Fatalf("expected active Settings tab, active=%v focus=%q", a.settingsTabActive(), a.focus)
	}

	// Run "Edit: Undo" and "File: Save" via Command Palette (F1) while Settings is active.
	runPaletteCmd := func(query string) {
		a.key(tcell.NewEventKey(tcell.KeyF1, "", 0))
		if a.modal == nil || a.modal.Title != "Command Palette" {
			t.Fatalf("F1 did not open Command Palette: %+v", a.modal)
		}
		a.paste(query)
		a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	}
	runPaletteCmd("Edit: Undo")
	if doc.Buffer.String() != "edited original" {
		t.Fatalf("Edit: Undo from palette mutated hidden document: %q", doc.Buffer.String())
	}
	runPaletteCmd("File: Save")
	disk, err := os.ReadFile(filePath)
	if err != nil || string(disk) != "original" {
		t.Fatalf("File: Save from palette wrote hidden document to disk: %q err=%v", string(disk), err)
	}
	if !doc.Dirty() {
		t.Fatal("File: Save cleared dirty state of hidden document")
	}

	// Moving focus to Explorer (Ctrl+Shift+E) or Git while Settings stays visible
	// in the active editor pane must still block Undo and Save via Command Palette.
	for _, focusCmd := range []string{"view.explorer", "view.git", "view.problems"} {
		a.execute(focusCmd)
		runPaletteCmd("Edit: Undo")
		if doc.Buffer.String() != "edited original" {
			t.Fatalf("after %s, Edit: Undo from palette mutated hidden document: %q", focusCmd, doc.Buffer.String())
		}
		runPaletteCmd("File: Save")
		disk, err = os.ReadFile(filePath)
		if err != nil || string(disk) != "original" || !doc.Dirty() {
			t.Fatalf("after %s, File: Save from palette wrote hidden document: disk=%q dirty=%v err=%v", focusCmd, string(disk), doc.Dirty(), err)
		}
	}

	// Return focus to Settings; global preference toggle and tab switching must still work.
	a.activateSettingsTab()
	prevAutoPairs := a.cfg.AutoPairs
	runPaletteCmd("Edit: Toggle Auto-Pairs")
	if a.cfg.AutoPairs == prevAutoPairs {
		t.Fatal("Edit: Toggle Auto-Pairs should remain allowed while Settings is active")
	}

	// Splitting so a visible file pane is active while Settings stays open in the
	// sibling pane must allow Edit: Undo and File: Save on the active file pane.
	right := a.splitEditorAxis(splitHorizontal)
	if right == nil {
		t.Fatal("failed to split editor pane")
	}
	a.activateDocInPane(right, doc)
	a.execute("view.explorer")
	runPaletteCmd("File: Save")
	disk, err = os.ReadFile(filePath)
	if err != nil || string(disk) != "edited original" || doc.Dirty() {
		t.Fatalf("File: Save should succeed when active editor pane displays the file: disk=%q dirty=%v err=%v", string(disk), doc.Dirty(), err)
	}

	// Switch back to Settings pane and verify View: Next Tab still switches away cleanly.
	a.activateSettingsTab()
	runPaletteCmd("View: Next Tab")
	if a.settingsTabActive() || a.focus != "editor" {
		t.Fatalf("View: Next Tab should still switch away from Settings: active=%v focus=%q", a.settingsTabActive(), a.focus)
	}
}

func TestSettingsTabShortPaneScrollPreventsOffScreenMutation(t *testing.T) {
	a, mt := testApp(t)
	a.sidebar = false
	mt.SetSize(vt.Coord{X: 62, Y: 12})
	a.screen.Sync()
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.settings()
	a.draw()

	if a.settingsTab.DetailRect.W != 0 {
		t.Fatalf("expected no detail pane on 62x12 terminal, got DetailRect=%+v", a.settingsTab.DetailRect)
	}
	if a.settingsTab.Selected != 0 || a.cfg.Theme.Name != "sunbook" {
		t.Fatalf("unexpected initial state: sel=%d theme=%q", a.settingsTab.Selected, a.cfg.Theme.Name)
	}

	// Scroll list down with mouse wheel away from row 0 (Theme).
	a.mouse(tcell.NewEventMouse(a.settingsTab.ListRect.X+2, a.settingsTab.ListRect.Y+1, tcell.WheelDown, tcell.ModNone))
	a.draw()
	if a.settingsTab.Top == 0 {
		t.Fatal("mouse wheel did not scroll short Settings list")
	}
	if a.settingsTab.Selected < a.settingsTab.Top || a.settingsTab.Selected >= a.settingsTab.Top+a.settingsTab.ListRect.H {
		t.Fatalf("short pane scroll left Selected=%d outside visible range [%d, %d)", a.settingsTab.Selected, a.settingsTab.Top, a.settingsTab.Top+a.settingsTab.ListRect.H)
	}

	// Pressing Space must NOT mutate off-screen Theme (row 0)!
	a.key(tcell.NewEventKey(tcell.KeyRune, " ", 0))
	if a.cfg.Theme.Name != "sunbook" {
		t.Fatalf("pressing Space after scrolling short pane mutated off-screen Theme to %q", a.cfg.Theme.Name)
	}

	// Defense-in-depth: even if Selected is forced off-screen without redraw, Space reveals instead of mutating!
	a.modal = nil
	a.settingsTab.Selected = 0
	a.settingsTab.Top = 6
	a.key(tcell.NewEventKey(tcell.KeyRune, " ", 0))
	if a.cfg.Theme.Name != "sunbook" {
		t.Fatalf("off-screen Space mutated Theme to %q instead of clamping selection", a.cfg.Theme.Name)
	}
	if a.settingsTab.Selected != 6 {
		t.Fatalf("expected off-screen Space guard to move Selected to visible Top=6, got %d", a.settingsTab.Selected)
	}
}
