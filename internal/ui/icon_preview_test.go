package ui

import (
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	gitservice "sunbook/internal/git"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
)

func isSafeBMPNerdRune(r rune) bool {
	switch {
	case r >= 0xE5FA && r <= 0xE634: // Classic Seti + Custom
		return true
	case r >= 0xE700 && r <= 0xE7C5: // Devicons
		return true
	case r >= 0xEA60 && r <= 0xEC1E: // Codicons
		return true
	case r >= 0xF000 && r <= 0xF4FF: // FontAwesome 4 + Font Logos + Octicons
		return true
	default:
		return false
	}
}

func TestIconGlyphSafetyAndWidthInvariants(t *testing.T) {
	a, _ := testApp(t)

	sampleFiles := []string{
		"main.go", "go.mod", "go.sum", "go.work", "app.py", "pyproject.toml", "requirements.txt",
		"index.js", "App.jsx", "index.ts", "App.tsx", "types.d.ts", "lib.rs", "Cargo.toml", "Cargo.lock",
		"main.c", "engine.cpp", "Program.cs", "Main.java", "App.kt", "App.swift", "app.rb", "Gemfile",
		"index.php", "init.lua", "main.dart", "App.scala", "plot.r", "calc.jl", "app.ex", "srv.erl",
		"Main.hs", "App.fs", "core.clj", "ast.ml", "script.pl", "build.zig", "Token.sol", "index.html",
		"layout.xml", "App.vue", "App.svelte", "index.astro", "site.css", "theme.scss", "base.less",
		"config.json", "package.json", "package-lock.json", "ci.yaml", "settings.toml", "app.ini",
		"README.md", "CHANGELOG.md", "LICENSE", "AGENTS.md", "notes.mdx", "guide.rst", "notes.txt",
		"run.sh", "env.zsh", "init.fish", "build.ps1", "run.bat", "schema.sql", "api.graphql",
		"rpc.proto", "infra.tf", "flake.nix", "schema.prisma", "mod.wasm", "paper.tex", "Dockerfile",
		"docker-compose.yml", "Makefile", "CMakeLists.txt", "Justfile", "Taskfile.yml", ".gitignore",
		".env", ".env.local", ".eslintrc.json", "notebook.ipynb", "logo.svg", "photo.png", "song.mp3",
		"clip.mp4", "archive.tar.gz", "app.sqlite", "manual.pdf", "metrics.csv", "spec.docx",
		"server.log", "mono.woff2", "fix.patch", "cert.pem", "unknown.xyz",
	}
	sampleFolders := []string{
		".git", ".github", "src", "internal", "cmd", "docs", "tests", ".config",
		"scripts", "assets", "node_modules", "vendor", "dist", "build", "plugins",
		"examples", ".hidden", "plain",
	}

	// 1. Nerd Font: strictly 1 rune in BMP safe NF core (no removed v2 MDI, no Plane 15).
	for _, f := range sampleFiles {
		g, _ := a.fileIconForMode("nerd", f, false, false)
		if utf8.RuneCountInString(g) != 1 {
			t.Fatalf("nerd file icon %q for %s must be 1 rune", g, f)
		}
		r, _ := utf8.DecodeRuneInString(g)
		if !isSafeBMPNerdRune(r) {
			t.Fatalf("nerd file icon U+%04X for %s is outside safe BMP core", r, f)
		}
	}
	for _, dir := range sampleFolders {
		for _, open := range []bool{false, true} {
			g, _ := a.fileIconForMode("nerd", dir, true, open)
			if utf8.RuneCountInString(g) != 1 {
				t.Fatalf("nerd folder icon %q for %s (open=%v) must be 1 rune", g, dir, open)
			}
			r, _ := utf8.DecodeRuneInString(g)
			if !isSafeBMPNerdRune(r) {
				t.Fatalf("nerd folder icon U+%04X for %s (open=%v) is outside safe BMP core", r, dir, open)
			}
		}
	}

	// 2. Expressive: zero U+FE0F variation selectors and strictly width 2.
	for _, f := range sampleFiles {
		g, _ := a.fileIconForMode("expressive", f, false, false)
		if strings.ContainsRune(g, '\ufe0f') || text.Width(g, 4) != 2 {
			t.Fatalf("expressive file icon %q for %s has FE0F or width=%d (want 2)", g, f, text.Width(g, 4))
		}
	}
	for _, dir := range sampleFolders {
		for _, open := range []bool{false, true} {
			g, _ := a.fileIconForMode("expressive", dir, true, open)
			if strings.ContainsRune(g, '\ufe0f') || text.Width(g, 4) != 2 {
				t.Fatalf("expressive folder icon %q for %s (open=%v) has FE0F or width=%d (want 2)", g, dir, open, text.Width(g, 4))
			}
		}
	}

	// 3. Classic: zero PUA and zero high-plane emoji; width 1..3.
	for _, f := range sampleFiles {
		g, _ := a.fileIconForMode("classic", f, false, false)
		w := text.Width(g, 4)
		if w < 1 || w > 3 {
			t.Fatalf("classic file icon %q for %s has invalid width %d", g, f, w)
		}
		for _, r := range g {
			if (r >= 0xE000 && r <= 0xF8FF) || r >= 0x1F000 {
				t.Fatalf("classic file icon %q for %s contains PUA or emoji rune U+%04X", g, f, r)
			}
		}
	}

	// 4. Action icons across nerd / unicode / ascii.
	actionIDs := []struct{ id, label string }{
		{"activity.explorer", "Explorer"}, {"activity.search", "Search"}, {"activity.git", "Git"},
		{"activity.plugins", "Plugins"}, {"activity.remote", "Remote"}, {"app.settings", "Settings"},
		{"file.new", "New"}, {"file.newFolder", "New Folder"}, {"file.open", "Open"},
		{"file.save", "Save"}, {"search.find", "Find"}, {"edit.undo", "Undo"}, {"edit.redo", "Redo"},
		{"view.split", "Split"}, {"view.showTerminal", "Terminal"}, {"app.commands", "More"},
		{"app.help", "Help"}, {"file.rename", "Rename"}, {"explorer.move", "Move"},
		{"search.workspaceReplace", "Replace"}, {"view.theme", "Theme"}, {"view.fontDisplay", "Font"},
		{"view.problems", "Problems"}, {"view.hidePanel", "Hide"}, {"terminal.kill", "Kill"},
		{"explorer.delete", "Delete"}, {"terminal.new", "New"}, {"view.panelDock", "Right"},
		{"terminal.copy", "Copy"}, {"terminal.copyScreen", "Copy Screen"}, {"terminal.paste", "Paste"},
		{"terminal.selectMode", "Select"}, {"terminal.selectMode", "Select On"},
		{"terminal.toggleShortcuts", "Keys"}, {"terminal.toggleShortcuts", "Keys Off"},
		{"view.panelDock", "Bottom"}, {"plugins.manage", "Plugins"}, {"plugins.store", "Store"},
		{"plugins.run", "Run"}, {"plugins.selectedToggle", "Disable"}, {"plugins.selectedToggle", "Enable"},
		{"plugins.selectedLogs", "Logs"}, {"plugins.previewApply", "Format"},
		{"plugins.previewApply", "Refresh"}, {"plugins.previewToggle", "Source"},
		{"plugins.previewCopy", "Copy"}, {"git.branches", "Branches"}, {"git.refresh", "Refresh"},
		{"git.commit", "Commit"}, {"git.history", "Log"}, {"git.stage", "Stage"},
		{"git.unstage", "Unstage"}, {"git.selectedDiff", "Diff"}, {"git.toggleLog", "^"},
		{"git.toggleLog", "v"}, {"search.run", "Go"}, {"search.stop", "Stop"},
	}
	for _, act := range actionIDs {
		ng := a.actionIconForMode("nerd", act.id, act.label)
		if utf8.RuneCountInString(ng) != 1 {
			t.Fatalf("nerd action icon %q for %s must be 1 rune", ng, act.id)
		}
		nr, _ := utf8.DecodeRuneInString(ng)
		if !isSafeBMPNerdRune(nr) {
			t.Fatalf("nerd action icon U+%04X for %s is outside safe BMP core", nr, act.id)
		}
		ug := a.actionIconForMode("unicode", act.id, act.label)
		if ug == "" || isNerdGlyph(ug) || strings.ContainsRune(ug, '\ufe0f') {
			t.Fatalf("unicode action icon %q for %s invalid", ug, act.id)
		}
		ag := a.actionIconForMode("ascii", act.id, act.label)
		if ag == "" {
			t.Fatalf("ascii action icon empty for %s", act.id)
		}
		for _, r := range ag {
			if r < 0x21 || r > 0x7E {
				t.Fatalf("ascii action icon %q for %s contains non-ASCII rune U+%04X", ag, act.id, r)
			}
		}
	}

	// Ensure previously colliding unicode actions now have distinct glyphs.
	if a.actionIconForMode("unicode", "file.open", "Open") == a.actionIconForMode("unicode", "search.find", "Find") {
		t.Fatal("unicode file.open and search.find still share the same glyph")
	}
	if a.actionIconForMode("unicode", "edit.undo", "Undo") == a.actionIconForMode("unicode", "git.history", "Log") {
		t.Fatal("unicode edit.undo and git.history still share the same glyph")
	}
	if a.actionIconForMode("unicode", "file.newFolder", "New Folder") == a.actionIconForMode("unicode", "plugins.store", "Store") {
		t.Fatal("unicode file.newFolder and plugins.store still share the same glyph")
	}
}

func TestFixedColumnAlignmentAndSemanticFoldersAcrossThemes(t *testing.T) {
	a, _ := testApp(t)
	// Create a variety of semantic folders and files whose classic marks have widths 1, 2, and 3.
	dirs := []string{".github", "internal", "docs", "tests", ".config", "plugins", "dist"}
	files := []string{"a.c", "b.go", "c.tsx", "Dockerfile"}
	for _, d := range dirs {
		writeOpenFixture(t, filepath.Join(a.root, d, "keep.txt"), "ok\n")
	}
	for _, f := range files {
		writeOpenFixture(t, filepath.Join(a.root, f), "src\n")
	}
	a.scanTree()
	waitUpdates(t, a, func() bool { return len(a.treeAll) == len(dirs)+len(files) })

	for _, theme := range []string{"nerd", "expressive", "classic"} {
		a.cfg.FileIcons = theme
		a.draw()
		r := a.sideRect
		wantNameX := r.X + 3 + a.fileIconSlotWidth()
		for i, entry := range a.tree {
			y := r.Y + 3 + i
			firstRune, _ := utf8.DecodeRuneInString(entry.Name)
			cell, _, _ := a.screen.Get(wantNameX, y)
			if cell != string(firstRune) {
				t.Fatalf("theme %s row %d (%s): filename did not start at aligned col %d (got %q, row=%q)",
					theme, i, entry.Name, wantNameX, cell, screenRowSlice(a, r.X, y, r.W))
			}
		}
		// Semantic folders use distinct colors.
		_, gitCol := a.fileIconForMode(theme, ".git", true, false)
		_, srcCol := a.fileIconForMode(theme, "internal", true, false)
		_, testCol := a.fileIconForMode(theme, "tests", true, false)
		_, cfgCol := a.fileIconForMode(theme, ".config", true, false)
		_, depCol := a.fileIconForMode(theme, "node_modules", true, false)
		if gitCol == srcCol || srcCol == testCol || testCol == cfgCol || cfgCol == depCol {
			t.Fatalf("theme %s semantic folders did not get distinct colors: git=%v src=%v test=%v cfg=%v dep=%v",
				theme, gitCol, srcCol, testCol, cfgCol, depCol)
		}
	}

	// Open modal also keeps filenames strictly aligned across different icon widths.
	a.fileOpen()
	waitPicker(t, a)
	for _, theme := range []string{"nerd", "expressive", "classic"} {
		a.cfg.FileIcons = theme
		a.draw()
		m := a.modal
		wantNameX := a.modalRect.X + 2 + a.fileIconSlotWidth()
		for i := 0; i < min(len(m.Visible), m.ListH); i++ {
			firstRune, _ := utf8.DecodeRuneInString(m.Visible[i].Label)
			cell, _, _ := a.screen.Get(wantNameX, m.ListY+i)
			if cell != string(firstRune) {
				t.Fatalf("Open modal theme %s row %d (%s): label misaligned at col %d (got %q)",
					theme, i, m.Visible[i].Label, wantNameX, cell)
			}
		}
	}
	a.modal = nil

	// Git sidebar also aligns filenames vertically.
	a.sidebarView = "Git"
	a.git = gitservice.Status{
		Root: a.root, Branch: "main",
		Files: []gitservice.File{
			{Path: "a.c", Index: " ", Worktree: "M"},
			{Path: "b.go", Index: " ", Worktree: "M"},
			{Path: "c.tsx", Index: " ", Worktree: "M"},
		},
	}
	for _, theme := range []string{"nerd", "expressive", "classic"} {
		a.cfg.FileIcons = theme
		a.draw()
		wantNameX := a.sideRect.X + 3 + a.fileIconSlotWidth()
		// First row is "CHANGES" group header; files start at a.gitListY+1.
		for i, wantFirst := range []string{"a", "b", "c"} {
			cell, _, _ := a.screen.Get(wantNameX, a.gitListY+1+i)
			if cell != wantFirst {
				t.Fatalf("Git sidebar theme %s row %d: filename misaligned at col %d (got %q)",
					theme, i, wantNameX, cell)
			}
		}
	}
}

func TestTwoToneButtonsPUASpacingAndDynamicExplorerHeader(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.ActivityIcons = "nerd"
	a.cfg.CompactUI = false
	a.draw()

	// 1. Resting icon+text button ("file.open") uses two-tone color and 2-space PUA gap.
	var openBtn, saveBtn, moreBtn button
	for _, b := range a.buttons {
		if b.Y != 0 {
			continue
		}
		switch b.Command {
		case "file.open":
			openBtn = b
		case "file.save":
			saveBtn = b
		case "app.commands":
			moreBtn = b
		}
	}
	if openBtn.W == 0 || saveBtn.W == 0 || moreBtn.W == 0 {
		t.Fatalf("missing top toolbar buttons: open=%+v save=%+v more=%+v", openBtn, saveBtn, moreBtn)
	}
	iconCh, iconSt, _ := a.screen.Get(openBtn.X+1, 0)
	sp1, _, _ := a.screen.Get(openBtn.X+2, 0)
	sp2, _, _ := a.screen.Get(openBtn.X+3, 0)
	txtCh, txtSt, _ := a.screen.Get(openBtn.X+4, 0)
	if iconCh != "\uf07c" || sp1 != " " || sp2 != " " || txtCh != "O" {
		t.Fatalf("Open button PUA spacing unexpected: %q %q %q %q", iconCh, sp1, sp2, txtCh)
	}
	if iconSt.GetForeground() != a.colors.folder || txtSt.GetForeground() == iconSt.GetForeground() {
		t.Fatalf("Open button lacks two-tone hierarchy: icon=%v text=%v", iconSt.GetForeground(), txtSt.GetForeground())
	}

	// 2. Primary button ("file.save") keeps uniform high-contrast onAccent foreground and right bevel.
	_, saveIconSt, _ := a.screen.Get(saveBtn.X+1, 0)
	_, saveTxtSt, _ := a.screen.Get(saveBtn.X+4, 0)
	saveEdge, _, _ := a.screen.Get(saveBtn.X+saveBtn.W-1, 0)
	if saveIconSt.GetForeground() != a.colors.onAccent || saveTxtSt.GetForeground() != a.colors.onAccent || saveEdge != "▕" {
		t.Fatalf("Save primary button style unexpected: icon=%v text=%v edge=%q", saveIconSt.GetForeground(), saveTxtSt.GetForeground(), saveEdge)
	}

	// 3. Compact PUA button ("app.commands") leaves right cell blank to prevent clipping proportional Nerd Font glyphs.
	moreLeft, _, _ := a.screen.Get(moreBtn.X, 0)
	moreRight, _, _ := a.screen.Get(moreBtn.X+moreBtn.W-1, 0)
	if moreLeft != "▏" || moreRight != " " {
		t.Fatalf("compact PUA button edges = (%q, %q), want ('▏', ' ')", moreLeft, moreRight)
	}

	// 4. Unicode mode shows icons alongside text and keeps right bevel on compact buttons.
	a.cfg.ActivityIcons = "unicode"
	a.draw()
	for _, b := range a.buttons {
		if b.Y == 0 && b.Command == "file.open" {
			openBtn = b
		}
		if b.Y == 0 && b.Command == "app.commands" {
			moreBtn = b
		}
	}
	uIcon, _, _ := a.screen.Get(openBtn.X+1, 0)
	uGap, _, _ := a.screen.Get(openBtn.X+2, 0)
	uText, _, _ := a.screen.Get(openBtn.X+3, 0)
	if uIcon != "▤" || uGap != " " || uText != "O" {
		t.Fatalf("unicode Open button unexpected: %q %q %q", uIcon, uGap, uText)
	}
	uRight, _, _ := a.screen.Get(moreBtn.X+moreBtn.W-1, 0)
	if uRight != "▕" {
		t.Fatalf("unicode compact button lost right bevel: %q", uRight)
	}

	// 5. Dynamic Explorer header never overlaps across all action modes and sidebar widths.
	for _, mode := range []string{"auto", "nerd", "unicode", "ascii"} {
		a.cfg.ActivityIcons = mode
		for _, sideW := range []int{18, 20, 22, 24, 26, 32} {
			a.sidebarWidth = sideW
			mt.SetSize(vt.Coord{X: 110, Y: 32})
			a.screen.Sync()
			a.draw()
			assertButtonsValid(t, a, mode)
		}
	}

	// 6. Command Palette fuzzy matching stays unpolluted across nerd, unicode, and ascii.
	for _, mode := range []string{"nerd", "unicode", "ascii"} {
		a.cfg.ActivityIcons = mode
		a.palette()
		a.modalInsert("toggle split")
		if len(a.modal.Visible) != 1 || a.modal.Visible[0].Label != "View: Toggle Split Editor" {
			t.Fatalf("mode %s palette fuzzy match polluted: %+v", mode, a.modal.Visible)
		}
		a.modal = nil
	}
}

func TestSettingsIconLivePreviewScrollCancelAndThemes(t *testing.T) {
	a, mt := testApp(t)
	a.iconCaps = terminal.DetectIconCapabilities(func(k string) string {
		if k == "TERM_PROGRAM" {
			return "Apple_Terminal"
		}
		return ""
	}, "darwin")

	// Open File Icon Theme picker on a wide screen -> live split preview activates.
	a.chooseFileIcons()
	a.draw()
	if a.modal == nil || a.modal.iconPreview() == nil || a.modal.iconPreview().Rect.W <= 0 {
		t.Fatalf("expected wide File Icon Theme live preview, got %+v", a.modal)
	}
	dump := fullScreenDump(a)
	for _, want := range []string{"Auto → Expressive", "Apple Terminal", "TERMINAL COMPATIBILITY", "FILES & SEMANTIC FOLDERS", "LANGUAGES & SPECIAL FILES"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("file icon preview missing %q:\n%s", want, dump)
		}
	}
	if a.modal.iconPreview().MaxScroll > 0 {
		a.scrollIconPreview(a.modal, a.modal.iconPreview().MaxScroll)
		a.draw()
		if !strings.Contains(fullScreenDump(a), "EDITOR TABS") {
			t.Fatalf("scrolled file icon preview missing EDITOR TABS:\n%s", fullScreenDump(a))
		}
		a.scrollIconPreview(a.modal, -a.modal.iconPreview().MaxScroll)
	}

	// Highlighting Nerd Font updates preview live without changing a.cfg.FileIcons.
	origFileIcons := a.cfg.FileIcons
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0)) // Select Nerd Font
	a.draw()
	if a.cfg.FileIcons != origFileIcons {
		t.Fatalf("preview mutated cfg.FileIcons before Enter: got %q, want %q", a.cfg.FileIcons, origFileIcons)
	}
	dump = fullScreenDump(a)
	if !strings.Contains(dump, "PREVIEW") || !strings.Contains(dump, "If boxes") {
		t.Fatalf("Nerd Font live preview missing compatibility guidance:\n%s", dump)
	}

	// Compact height makes preview scrollable via Ctrl+Down, wheel, and scrollbar click; changing selection resets ScrollTop.
	mt.SetSize(vt.Coord{X: 100, Y: 16})
	a.screen.Sync()
	a.draw()
	if a.modal.iconPreview().MaxScroll <= 0 {
		t.Fatalf("expected scrollable icon preview at 100x16, MaxScroll=%d", a.modal.iconPreview().MaxScroll)
	}
	a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModCtrl))
	a.draw()
	if a.modal.iconPreview().ScrollTop != 1 {
		t.Fatalf("Ctrl+Down did not scroll icon preview: ScrollTop=%d", a.modal.iconPreview().ScrollTop)
	}
	px := a.modal.iconPreview().Rect.X + 2
	py := a.modal.iconPreview().Rect.Y + 2
	a.mouse(tcell.NewEventMouse(px, py, tcell.WheelDown, 0))
	a.draw()
	if a.modal.iconPreview().ScrollTop <= 1 {
		t.Fatalf("wheel down did not scroll icon preview: ScrollTop=%d", a.modal.iconPreview().ScrollTop)
	}
	// Changing selection resets ScrollTop to 0.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.draw()
	if a.modal.iconPreview().ScrollTop != 0 {
		t.Fatalf("selection change did not reset icon preview ScrollTop: %d", a.modal.iconPreview().ScrollTop)
	}

	// Narrow screen disables split preview gracefully without crashing.
	mt.SetSize(vt.Coord{X: 70, Y: 16})
	a.screen.Sync()
	a.draw()
	if a.modal.iconPreview().Rect.W != 0 {
		t.Fatalf("expected narrow screen to collapse split icon preview, got %+v", a.modal.iconPreview().Rect)
	}

	// Esc cancels without mutating config.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.modal != nil || a.cfg.FileIcons != origFileIcons {
		t.Fatalf("Esc did not cancel cleanly: modal=%v fileIcons=%q", a.modal, a.cfg.FileIcons)
	}

	// Button & Sidebar Icons live preview + terminal-default safety across themes and sizes.
	mt.SetSize(vt.Coord{X: 110, Y: 32})
	a.screen.Sync()
	a.chooseActionIcons()
	a.draw()
	dump = fullScreenDump(a)
	for _, want := range []string{"Auto → Unicode", "TOP TOOLBAR", "ACTIVITY BAR & FILE ACTIONS", "SOURCE CONTROL & PANEL", "TERMINAL COMPATIBILITY"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("action icon preview missing %q:\n%s", want, dump)
		}
	}
	for _, themeName := range []string{"sunbook", "github-light", "terminal-default"} {
		preset, _ := config.FindTheme(themeName)
		a.applyTheme(preset.Theme)
		for idx := 0; idx < len(a.modal.Visible); idx++ {
			a.modal.Selected = idx
			a.draw()
			assertButtonsValid(t, a, themeName)
			if themeName == "terminal-default" {
				assertTerminalBackgrounds(t, a)
			}
		}
	}
}

func TestSunbookIconsEnvOverrideAppliesOverSavedConfigWithoutBreakingPreview(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.FileIcons = "expressive"
	a.cfg.ActivityIcons = "nerd"
	a.iconCaps = terminal.DetectIconCapabilities(func(k string) string {
		if k == "SUNBOOK_ICONS" {
			return "ascii"
		}
		return ""
	}, "darwin")

	if got, _ := a.fileIcon("main.go", false, false); got != "Go" {
		t.Fatalf("expected SUNBOOK_ICONS=ascii to override saved expressive file icons to Go, got %q", got)
	}
	if got := a.actionIcon("view.showTerminal", "Terminal"); got != ">_" {
		t.Fatalf("expected SUNBOOK_ICONS=ascii to override saved nerd action icons to >_, got %q", got)
	}
	if got := a.actionIcon("file.open", "Open"); got != "O" {
		t.Fatalf("expected SUNBOOK_ICONS=ascii to override saved nerd file.open to O, got %q", got)
	}
	// Settings live preview still accurately renders concrete themes like Nerd Font or Expressive.
	if got, _ := a.fileIconForMode("expressive", "main.go", false, false); got != "🐹" {
		t.Fatalf("previewing expressive under SUNBOOK_ICONS=ascii failed: got %q", got)
	}
	if got := a.actionIconForMode("nerd", "file.open", "Open"); got != "\uf07c" {
		t.Fatalf("previewing nerd under SUNBOOK_ICONS=ascii failed: got %q", got)
	}

	pickers := []struct {
		open      func()
		saved     string
		effective string
	}{
		{a.chooseFileIcons, "Expressive", "Classic"},
		{a.chooseActionIcons, "Nerd Font", "ASCII"},
	}
	for _, size := range []vt.Coord{{X: 110, Y: 32}, {X: 70, Y: 16}} {
		mt.SetSize(size)
		a.screen.Sync()
		for _, picker := range pickers {
			picker.open()
			a.draw()
			dump := fullScreenDump(a)
			for _, want := range []string{picker.effective + " via SUNBOOK_ICONS=ascii", "Enter saves"} {
				if !strings.Contains(dump, want) {
					t.Fatalf("picker at %dx%d is missing %q:\n%s", size.X, size.Y, want, dump)
				}
			}
			y := a.modal.ListY + a.modal.Selected - a.modal.Top
			row := screenRowText(a, y)
			if !strings.Contains(row, picker.saved) || !strings.Contains(row, "Saved ·") {
				t.Fatalf("selected row does not identify the saved mode: %q", row)
			}
			if r := a.modal.iconPreview().Rect; r.W > 0 {
				header := screenRowSlice(a, r.X, r.Y, r.W)
				if !strings.Contains(header, " SAVED ") || strings.Contains(header, " ACTIVE ") {
					t.Fatalf("preview header mislabels saved mode: %q", header)
				}
			}
			a.modal = nil
		}
	}

	// Clearing SUNBOOK_ICONS restores the saved explicit settings.
	a.iconCaps = terminal.DetectIconCapabilities(func(string) string { return "" }, "darwin")
	if got, _ := a.fileIcon("main.go", false, false); got != "🐹" {
		t.Fatalf("unsetting SUNBOOK_ICONS did not restore expressive file icon: got %q", got)
	}
	if got := a.actionIcon("file.open", "Open"); got != "\uf07c" {
		t.Fatalf("unsetting SUNBOOK_ICONS did not restore nerd action icon: got %q", got)
	}
}

func TestCommandPaletteRendersMultiCellIconsWithoutTruncation(t *testing.T) {
	a, _ := testApp(t)
	cases := []struct {
		mode      string
		query     string
		wantIcon  string
		wantLabel string
	}{
		{"unicode", "show terminal", ">_", "Terminal: Show Terminal"},
		{"ascii", "show terminal", ">_", "Terminal: Show Terminal"},
		{"unicode", "font display", "Aa", "Preferences: Font Display…"},
		{"ascii", "replace in workspace", "<>", "Search: Replace in Workspace…"},
		{"nerd", "show terminal", "\uf120", "Terminal: Show Terminal"},
	}
	for _, tc := range cases {
		a.cfg.ActivityIcons = tc.mode
		a.palette()
		a.modalInsert(tc.query)
		a.draw()
		if len(a.modal.Visible) == 0 {
			t.Fatalf("mode %s query %q produced no visible commands", tc.mode, tc.query)
		}
		rowY := a.modal.ListY
		line := screenRowSlice(a, a.modalRect.X+1, rowY, a.modalRect.W-2)
		wantIconW := text.Width(tc.wantIcon, 4)
		gotIcon := strings.TrimRight(screenRowSlice(a, a.modalRect.X+2, rowY, wantIconW), " ")
		if gotIcon != tc.wantIcon {
			t.Fatalf("mode %s query %q truncated icon: got %q, want %q (row=%q)", tc.mode, tc.query, gotIcon, tc.wantIcon, line)
		}
		// Ensure at least one gap cell separates icon from command label and full label appears.
		gapCell, _, _ := a.screen.Get(a.modalRect.X+2+wantIconW, rowY)
		if gapCell != " " {
			t.Fatalf("mode %s query %q missing gap after icon %q: cell=%q (row=%q)", tc.mode, tc.query, tc.wantIcon, gapCell, line)
		}
		if !strings.Contains(line, tc.wantLabel) {
			t.Fatalf("mode %s query %q missing command label %q in row %q", tc.mode, tc.query, tc.wantLabel, line)
		}
		a.modal = nil
	}
}
