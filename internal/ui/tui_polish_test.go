package ui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

func screenRowText(a *App, y int) string {
	w, _ := a.screen.Size()
	return screenRowSlice(a, 0, y, w)
}

func screenRowSlice(a *App, x0, y, width int) string {
	w, _ := a.screen.Size()
	var sb strings.Builder
	for x := x0; x < min(w, x0+width); x++ {
		ch, _, _ := a.screen.Get(x, y)
		if ch == "" {
			sb.WriteByte(' ')
		} else {
			sb.WriteString(ch)
		}
	}
	return sb.String()
}

func TestIndentGuidesAndActiveScopeHighlight(t *testing.T) {
	a, _ := testApp(t)
	src := strings.Join([]string{
		"func demo() {",
		"    if first {",
		"        a := 1",
		"",
		"        b := 2",
		"    }",
		"    if second {",
		"        c := 3",
		"    }",
		"}",
		"",
		"func other() {}",
	}, "\n") + "\n"
	insertSource(a, src)
	d := a.view().Doc

	// Place cursor inside first inner block (row 2: "        a := 1").
	a.view().Set(d.Buffer.LineStart(2)+8, false)
	a.draw()

	r := a.rects[0]
	gutter := a.gutter(a.view())
	x0 := r.X + gutter + 0
	x4 := r.X + gutter + 4

	// Row 0 ("func demo() {") has no leading whitespace -> no indent guide at col 0.
	if ch, _, _ := a.screen.Get(x0, r.Y+0); ch != "f" {
		t.Fatalf("row 0 col 0 = %q, want 'f'", ch)
	}
	// Row 2 ("        a := 1"): guides at col 0 (subtle) and col 4 (active scope).
	ch0, st0, _ := a.screen.Get(x0, r.Y+2)
	ch4, st4, _ := a.screen.Get(x4, r.Y+2)
	if ch0 != indentGuideGlyph || ch4 != indentGuideGlyph {
		t.Fatalf("row 2 guides = (%q, %q), want %q at both col 0 and col 4", ch0, ch4, indentGuideGlyph)
	}
	if st0.GetForeground() == st4.GetForeground() {
		t.Fatalf("expected active scope guide col 4 to differ from outer col 0, both got %v", st0.GetForeground())
	}

	// Row 3 (blank line inside first if-block): renders inferred guides at col 0 and col 4 (active).
	bch0, bst0, _ := a.screen.Get(x0, r.Y+3)
	bch4, bst4, _ := a.screen.Get(x4, r.Y+3)
	if bch0 != indentGuideGlyph || bch4 != indentGuideGlyph {
		t.Fatalf("blank row 3 guides = (%q, %q), want %q", bch0, bch4, indentGuideGlyph)
	}
	if bst4.GetForeground() != st4.GetForeground() || bst0.GetForeground() != st0.GetForeground() {
		t.Fatalf("blank row 3 guide colors (%v, %v) should match active scope (%v, %v)", bst0.GetForeground(), bst4.GetForeground(), st0.GetForeground(), st4.GetForeground())
	}

	// Row 7 ("        c := 3") is in a sibling block: col 4 must be subtle, NOT active.
	sch4, sst4, _ := a.screen.Get(x4, r.Y+7)
	if sch4 != indentGuideGlyph {
		t.Fatalf("sibling row 7 col 4 = %q, want %q", sch4, indentGuideGlyph)
	}
	if sst4.GetForeground() != st0.GetForeground() {
		t.Fatalf("sibling block guide color = %v, want subtle %v", sst4.GetForeground(), st0.GetForeground())
	}

	// Row 10 (top-level blank line between functions) must NOT render a dangling guide.
	if topBlank, _, _ := a.screen.Get(x0, r.Y+10); topBlank == indentGuideGlyph {
		t.Fatalf("top-level blank row 10 unexpectedly rendered an indent guide")
	}

	// Tab-indented lines also render indent guides in display-map mode (word wrap on).
	a.toggleWordWrap()
	insertSource(a, "func t() {\n\tif ok {\n\t\tx := 1\n\t}\n}\n")
	a.view().Set(a.view().Doc.Buffer.LineStart(2)+2, false)
	a.draw()
	r = a.rects[0]
	gutter = a.gutter(a.view())
	tch0, tst0, _ := a.screen.Get(r.X+gutter+0, r.Y+2)
	tch4, tst4, _ := a.screen.Get(r.X+gutter+4, r.Y+2)
	if tch0 != indentGuideGlyph || tch4 != indentGuideGlyph || tst0.GetForeground() == tst4.GetForeground() {
		t.Fatalf("display-map tab guides = (%q/%v, %q/%v), want distinct subtle/active guides", tch0, tst0.GetForeground(), tch4, tst4.GetForeground())
	}

	// Terminal Default compatibility: non-RGB ANSI foregrounds and default backgrounds,
	// while still distinguishing active vs subtle indent guides.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)
	_, tdSubtle, _ := a.screen.Get(r.X+gutter+0, r.Y+2)
	_, tdActive, _ := a.screen.Get(r.X+gutter+4, r.Y+2)
	if tdSubtle.GetForeground() == tdActive.GetForeground() {
		t.Fatalf("terminal-default active and subtle guides should be distinct, both got %v", tdSubtle.GetForeground())
	}
}

func TestStructuredBreadcrumbsWithTreeSitterAndFallback(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "pkg", "core", "worker.go")
	goSrc := strings.Join([]string{
		"package core",
		"",
		"type Worker struct {",
		"\tname string",
		"}",
		"",
		"func (w *Worker) Run() {",
		"\tstep := 1",
		"\t_ = step",
		"}",
		"",
		"func helper() {",
		"\tx := 2",
		"\t_ = x",
		"}",
	}, "\n") + "\n"
	insertSource(a, goSrc)

	// Before AST parse finishes, breadcrumbs gracefully show structured path segments.
	a.draw()
	row2 := screenRowText(a, 2)
	if !strings.Contains(row2, "pkg › core › worker.go") {
		t.Fatalf("fallback path breadcrumbs missing in row 2: %q", row2)
	}

	// Run incremental Tree-sitter highlight worker to populate syntax tree.
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

	// Move cursor inside method Run() (row 7).
	a.view().Set(d.Buffer.LineStart(7)+2, false)
	a.draw()
	row2 = screenRowText(a, 2)
	if !strings.Contains(row2, "pkg › core › worker.go › Worker.Run()") {
		t.Fatalf("method breadcrumb missing in row 2: %q", row2)
	}

	// Move cursor inside function helper() (row 12).
	a.view().Set(d.Buffer.LineStart(12)+2, false)
	a.draw()
	row2 = screenRowText(a, 2)
	if !strings.Contains(row2, "pkg › core › worker.go › helper()") {
		t.Fatalf("function breadcrumb missing in row 2: %q", row2)
	}

	// Move cursor inside struct Worker (row 3).
	a.view().Set(d.Buffer.LineStart(3)+2, false)
	a.draw()
	row2 = screenRowText(a, 2)
	if !strings.Contains(row2, "pkg › core › worker.go › Worker") {
		t.Fatalf("struct breadcrumb missing in row 2: %q", row2)
	}

	// Unsupported file type gracefully falls back to path-only breadcrumbs.
	d.Path = filepath.Join(a.root, "docs", "notes.txt")
	delete(a.syntaxDocs, d)
	insertSource(a, "plain text content\n")
	a.draw()
	row2 = screenRowText(a, 2)
	if !strings.Contains(row2, "docs › notes.txt") {
		t.Fatalf("plain-text fallback breadcrumb missing in row 2: %q", row2)
	}

	// Narrow width collapses leading directories while keeping file name and innermost symbol.
	narrow := fitBreadcrumbSegments([]breadcrumbSegment{
		{text: "very", kind: "dir"},
		{text: "deeply", kind: "dir"},
		{text: "nested", kind: "dir"},
		{text: "worker.go", kind: "file"},
		{text: "Worker.Run()", kind: "symbol"},
	}, 28)
	var parts []string
	for _, s := range narrow {
		parts = append(parts, s.text)
	}
	joined := strings.Join(parts, breadcrumbSeparator)
	if !strings.Contains(joined, "worker.go") || !strings.Contains(joined, "Worker.Run()") {
		t.Fatalf("narrow breadcrumb lost file or innermost symbol: %q", joined)
	}
}

func TestSyntaxEnclosingSymbolsAcrossLanguages(t *testing.T) {
	cases := []struct {
		name   string
		path   string
		src    string
		needle string
		want   []string
	}{
		{
			name:   "python nested class method",
			path:   "service.py",
			src:    "class Engine:\n    def execute(self):\n        return 42\n",
			needle: "return 42",
			want:   []string{"Engine", "execute()"},
		},
		{
			name:   "rust impl method",
			path:   "lib.rs",
			src:    "struct App;\nimpl App {\n    fn start(&self) {\n        let ok = true;\n    }\n}\n",
			needle: "let ok",
			want:   []string{"impl App", "start()"},
		},
		{
			name:   "typescript class method",
			path:   "store.ts",
			src:    "class Store {\n  load(): number {\n    return 1;\n  }\n}\n",
			needle: "return 1",
			want:   []string{"Store", "load()"},
		},
		{
			name:   "json nested keys",
			path:   "config.json",
			src:    "{\n  \"server\": {\n    \"port\": 8080\n  }\n}\n",
			needle: "8080",
			want:   []string{"server", "port"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := syntax.Open(tc.path, []byte(tc.src))
			if doc == nil {
				t.Fatalf("syntax.Open(%q) returned nil", tc.path)
			}
			defer doc.Close()
			off := strings.Index(tc.src, tc.needle)
			if off < 0 {
				t.Fatalf("needle %q not found", tc.needle)
			}
			got := doc.EnclosingSymbols(off)
			names := make([]string, len(got))
			for i, s := range got {
				names[i] = s.Name
			}
			if strings.Join(names, " > ") != strings.Join(tc.want, " > ") {
				t.Fatalf("EnclosingSymbols = %v, want %v", names, tc.want)
			}
		})
	}
}

func TestRefinedCompletionPopupBorderShadowIconsAndDetails(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "fmt.\n")
	a.view().Set(4, false)
	d := a.view().Doc
	a.completion = &completionState{
		Doc:      d,
		Version:  d.Buffer.Version,
		Head:     4,
		Selected: 0,
		Items: []lsp.Completion{
			{Label: "Println", Kind: 3, Detail: "func(a ...any)"},
			{Label: "Scanner", Kind: 22, Detail: "struct"},
			{Label: "Format", Kind: 2, Detail: "method"},
			{Label: "ErrEOF", Kind: 6, Detail: "error"},
			{Label: "return", Kind: 14, Detail: "keyword"},
		},
	}
	a.draw()

	// Find the top-left rounded corner '╭' of the completion popup.
	w, h := a.screen.Size()
	boxX, boxY, boxW := -1, -1, 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if ch, _, _ := a.screen.Get(x, y); ch == "╭" {
				boxX, boxY = x, y
				break
			}
		}
		if boxX >= 0 {
			break
		}
	}
	if boxX < 0 {
		t.Fatal("completion popup did not render rounded top-left corner ╭")
	}
	for x := boxX + 1; x < w; x++ {
		if ch, _, _ := a.screen.Get(x, boxY); ch == "╮" {
			boxW = x - boxX + 1
			break
		}
	}
	if boxW < 10 {
		t.Fatalf("completion popup missing top-right corner ╮ (width=%d)", boxW)
	}
	boxH := len(a.completion.Items) + 2
	if bl, _, _ := a.screen.Get(boxX, boxY+boxH-1); bl != "╰" {
		t.Fatalf("bottom-left corner = %q, want ╰", bl)
	}
	if br, _, _ := a.screen.Get(boxX+boxW-1, boxY+boxH-1); br != "╯" {
		t.Fatalf("bottom-right corner = %q, want ╯", br)
	}

	// Verify drop shadow exists along the right/bottom outside edge.
	_, shadowStyle, _ := a.screen.Get(boxX+boxW, boxY+1)
	if shadowStyle.GetBackground() != a.colors.shadow {
		t.Fatalf("completion popup shadow bg = %v, want %v", shadowStyle.GetBackground(), a.colors.shadow)
	}

	// Verify compact LSP item kind icons and right-aligned details.
	wantIcons := []string{"ƒ", "S", "M", "v", "K"}
	for i, wantIcon := range wantIcons {
		rowY := boxY + 1 + i
		icon, _, _ := a.screen.Get(boxX+2, rowY)
		if icon != wantIcon {
			t.Fatalf("completion row %d icon = %q, want %q", i, icon, wantIcon)
		}
		line := screenRowSlice(a, boxX, rowY, boxW)
		if !strings.Contains(line, a.completion.Items[i].Label) {
			t.Fatalf("completion row %d missing label %q in %q", i, a.completion.Items[i].Label, line)
		}
		if !strings.Contains(line, a.completion.Items[i].Detail) {
			t.Fatalf("completion row %d missing detail %q in %q", i, a.completion.Items[i].Detail, line)
		}
		// Detail should be right-aligned (ending right before the right border " │").
		if !strings.HasSuffix(line, a.completion.Items[i].Detail+" │") {
			t.Fatalf("completion row %d detail not right-aligned: %q", i, line)
		}
	}

	// Verify terminal-default compatibility for completion popup.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)
}

func TestWrapContinuationMarkerAndRaisedFoldPill(t *testing.T) {
	a, _ := testApp(t)
	longLine := strings.Repeat("alpha ", 30) + "OMEGA"
	insertSource(a, longLine+"\nfunc foldMe() {\n    x := 1\n    y := 2\n}\n")
	a.toggleWordWrap()
	a.draw()

	r := a.rects[0]
	gutter := a.gutter(a.view())
	rows := a.editorRows[0]
	if len(rows) < 2 || !rows[1].Continuation {
		t.Fatalf("expected wrapped continuation row at display index 1, got %+v", rows)
	}
	contX := r.X + max(0, gutter-3)
	ch, _, _ := a.screen.Get(contX, r.Y+1)
	if ch != "↪" {
		t.Fatalf("wrapped continuation gutter marker = %q at (%d,%d), want ↪", ch, contX, r.Y+1)
	}

	// Fold lines 1..4 ("func foldMe() { ... }") and verify raised pill badge.
	a.toggleWordWrap() // turn off wrap so line 1 is cleanly at display row 1
	a.view().Folds.Fold(1, 4)
	a.draw()
	rowText := screenRowText(a, r.Y+1)
	if !strings.Contains(rowText, "… (3 lines)") {
		t.Fatalf("fold badge text missing in %q", rowText)
	}
	// Check raised pill background at the ellipsis cell.
	foundPill := false
	w, _ := a.screen.Size()
	for x := r.X + gutter; x < min(w, r.X+r.W); x++ {
		cell, st, _ := a.screen.Get(x, r.Y+1)
		if cell == "…" {
			if st.GetBackground() != a.colors.raised {
				t.Fatalf("fold pill background = %v, want raised %v", st.GetBackground(), a.colors.raised)
			}
			foundPill = true
			break
		}
	}
	if !foundPill {
		t.Fatal("could not locate fold pill ellipsis cell")
	}

	// Terminal Default compatibility for wrap & fold pills.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)
}

func TestSplitFocusDistinctionHeaderAndDimmedLineNumbers(t *testing.T) {
	a, _ := testApp(t)
	a.docs[0].Path = filepath.Join(a.root, "left.go")
	insertSource(a, "line1\nline2\nline3\n")
	a.splitEditor() // active is now 1
	a.draw()

	if !a.split || a.active != 1 || a.rects[1].W == 0 {
		t.Fatalf("split view not active: split=%v active=%d rects=%+v", a.split, a.active, a.rects)
	}

	// Active pane (1) header should have accent marker '▎'; inactive pane (0) should not.
	chActive, stActive, _ := a.screen.Get(a.rects[1].X, 2)
	chInactive, _, _ := a.screen.Get(a.rects[0].X, 2)
	if chActive != "▎" || stActive.GetForeground() != a.accent.GetForeground() {
		t.Fatalf("active split header marker = %q color=%v, want '▎' %v", chActive, stActive.GetForeground(), a.accent.GetForeground())
	}
	if chInactive == "▎" {
		t.Fatalf("inactive split header should not show active accent bar")
	}

	// Inactive pane line numbers (pane 0, row 1) must be dimmer than active pane non-current line numbers (pane 1, row 1).
	_, stInactiveNum, _ := a.screen.Get(a.rects[0].X, a.rects[0].Y+1)
	_, stActiveNum, _ := a.screen.Get(a.rects[1].X, a.rects[1].Y+1)
	if stInactiveNum.GetForeground() != a.colors.disabled {
		t.Fatalf("inactive pane line number fg = %v, want disabled %v", stInactiveNum.GetForeground(), a.colors.disabled)
	}
	if stActiveNum.GetForeground() != a.colors.muted {
		t.Fatalf("active pane line number fg = %v, want muted %v", stActiveNum.GetForeground(), a.colors.muted)
	}

	// Clicking inactive pane breadcrumb header switches focus to pane 0.
	click(a, a.rects[0].X+3, 2)
	a.draw()
	if a.active != 0 {
		t.Fatalf("clicking pane 0 header left active=%d, want 0", a.active)
	}
	if ch, _, _ := a.screen.Get(a.rects[0].X, 2); ch != "▎" {
		t.Fatalf("pane 0 header did not gain active marker after focus switch: %q", ch)
	}
}

func TestStatusBarDiagnosticBadgesAndSelectionStats(t *testing.T) {
	a, mt := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "app.go")
	insertSource(a, "hello world\nsecond line\nthird line\n")

	// Inject 2 errors and 1 warning.
	uri := lsp.URI(d.Path)
	a.diagnostics[uri] = lsp.Diagnostics{Diagnostics: []lsp.Diagnostic{
		{Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 5}}, Severity: 1, Message: "err1"},
		{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 6}}, Severity: 1, Message: "err2"},
		{Range: lsp.Range{Start: lsp.Position{Line: 2, Character: 0}, End: lsp.Position{Line: 2, Character: 5}}, Severity: 2, Message: "warn1"},
	}}

	// Single-line selection ("hello" -> 5 chars).
	a.view().Selections = []text.Selection{{Anchor: 0, Head: 5}}
	a.draw()

	_, h := a.screen.Size()
	statusLine := screenRowText(a, h-1)
	if !strings.Contains(statusLine, "✕ 2") || !strings.Contains(statusLine, "⚠ 1") {
		t.Fatalf("status bar missing diagnostic badges: %q", statusLine)
	}
	if !strings.Contains(statusLine, "5 chars") {
		t.Fatalf("status bar missing single-line selection stats: %q", statusLine)
	}

	// Multi-line selection (lines 0..1: "hello world\nsecond" -> 2 lines, 18 chars).
	a.view().Selections = []text.Selection{{Anchor: 0, Head: len("hello world\nsecond")}}
	a.draw()
	statusLine = screenRowText(a, h-1)
	if !strings.Contains(statusLine, "2 lines, 18 chars") {
		t.Fatalf("status bar missing multi-line selection stats: %q", statusLine)
	}

	// Multi-cursor selection (2 cursors with non-empty ranges -> "2 cursors, 10 chars").
	a.view().Selections = []text.Selection{
		{Anchor: 0, Head: 5},
		{Anchor: 6, Head: 11},
	}
	a.draw()
	statusLine = screenRowText(a, h-1)
	if !strings.Contains(statusLine, "2 cursors, 10 chars") {
		t.Fatalf("status bar missing multi-cursor selection stats: %q", statusLine)
	}

	// Clicking the diagnostic badge on the status bar opens Problems panel.
	diagBtnFound := false
	for _, b := range a.buttons {
		if b.Command == "view.problems" && b.Y == h-1 {
			diagBtnFound = true
			click(a, b.X+1, b.Y)
			break
		}
	}
	if !diagBtnFound {
		t.Fatalf("status bar missing clickable view.problems button: %+v", a.buttons)
	}
	if !a.panelVisible || a.panel != "Problems" || a.focus != "problems" {
		t.Fatalf("clicking diagnostic badge did not open Problems: visible=%v panel=%q focus=%q", a.panelVisible, a.panel, a.focus)
	}

	// Verify no status button overlaps or goes out of bounds across narrow sizes.
	a.git.Root = a.root
	a.git.Branch = "feat/tui-visual-polish"
	for _, sz := range []vt.Coord{{X: 110, Y: 32}, {X: 60, Y: 14}, {X: 35, Y: 10}, {X: 24, Y: 7}} {
		mt.SetSize(sz)
		a.screen.Sync()
		a.draw()
		w, hh := a.screen.Size()
		for i, b := range a.buttons {
			if b.X < 0 || b.Y < 0 || b.X+b.W > w || b.Y >= hh {
				t.Fatalf("button out of bounds at %v: %+v", sz, b)
			}
			for _, other := range a.buttons[:i] {
				if b.Y == other.Y && b.X < other.X+other.W && b.X+b.W > other.X {
					t.Fatalf("overlapping buttons at %v: %+v vs %+v", sz, b, other)
				}
			}
		}
	}
}

func TestZenModeToggleRestoresChromeAndPreservesInvariants(t *testing.T) {
	a, _ := testApp(t)
	// Verify hard invariants: file.new first in commands, Settings 0..4 intact.
	if len(a.commands) == 0 || a.commands[0].ID != "file.new" {
		t.Fatalf("first command must remain file.new, got %+v", a.commands[0])
	}
	a.settings()
	if !a.settingsTabActive() || len(a.settingsTab.AllEntries) < 5 || a.settingsTab.AllEntries[0].Label != "Theme…" || a.settingsTab.AllEntries[3].Label != "Word Wrap…" {
		t.Fatalf("Settings tab indices 0..4 altered: %+v", a.settingsTab)
	}
	a.closeSettingsTab()

	a.sidebar = true
	a.panelVisible = true
	a.panel = "Problems"
	a.draw()
	normalRect := a.rects[0]
	w, h := a.screen.Size()

	// Toggle Zen Mode via command ID.
	a.execute("view.zen")
	a.draw()
	if !a.zen || a.sidebar || a.panelVisible {
		t.Fatalf("Zen mode did not hide chrome: zen=%v sidebar=%v panel=%v", a.zen, a.sidebar, a.panelVisible)
	}
	if a.activityRect.W != 0 || a.sideRect.W != 0 || len(a.tabs) != 0 {
		t.Fatalf("Zen mode left chrome active: activity=%+v side=%+v tabs=%d", a.activityRect, a.sideRect, len(a.tabs))
	}
	if a.rects[0] != (rect{0, 0, w, h - 1}) {
		t.Fatalf("Zen mode editor rect = %+v, want {0 0 %d %d}", a.rects[0], w, h-1)
	}
	if a.rects[0].W <= normalRect.W || a.rects[0].H <= normalRect.H {
		t.Fatalf("Zen mode did not expand editor space: zen=%+v normal=%+v", a.rects[0], normalRect)
	}
	if status := screenRowText(a, h-1); !strings.Contains(status, "ZEN") {
		t.Fatalf("Zen mode indicator missing from status bar: %q", status)
	}

	// Terminal Default compatibility in Zen Mode.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)

	// Toggle Zen Mode off via Ctrl+K z chord and verify prior sidebar/panel state is restored.
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyRune, "z", 0))
	a.draw()
	if a.zen || !a.sidebar || !a.panelVisible {
		t.Fatalf("exiting Zen mode did not restore state: zen=%v sidebar=%v panel=%v", a.zen, a.sidebar, a.panelVisible)
	}
	if a.rects[0] != normalRect {
		t.Fatalf("exiting Zen mode rect = %+v, want %+v", a.rects[0], normalRect)
	}

	// Split view in Zen Mode keeps split pane headers on row 0 and expands both panes.
	a.splitEditor()
	a.execute("view.zen")
	a.draw()
	if a.rects[0].Y != 1 || a.rects[1].Y != 1 || a.rects[0].H != h-2 {
		t.Fatalf("Zen split rects unexpected: %+v", a.rects)
	}
	if ch, _, _ := a.screen.Get(a.rects[a.active].X, 0); ch != "▎" {
		t.Fatalf("Zen split active header missing at row 0: %q", ch)
	}
}

func TestHintBarHiddenByDefaultExpandsViewportAndTogglesViaStatusButton(t *testing.T) {
	a, mt := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a.cfg.FilePath = cfgPath

	if a.cfg.ShowHintBar {
		t.Fatal("expected ShowHintBar disabled by default")
	}
	a.draw()
	_, h := a.screen.Size()
	defaultEditorRect := a.rects[0]
	defaultSideH := a.sideRect.H
	defaultActH := a.activityRect.H
	if strings.Contains(screenRowText(a, h-2), "F1 Commands") {
		t.Fatalf("expected bottom hint bar hidden by default, got row h-2 = %q", screenRowText(a, h-2))
	}
	statusText := screenRowText(a, h-1)
	if !strings.Contains(statusText, "Hints") {
		t.Fatalf("expected status bar Hints button when hidden, got %q", statusText)
	}

	// Hover hints and long notifications appear cleanly inline in the status bar when hidden.
	a.hoverHint = "Hover tip message"
	a.draw()
	if got := screenRowText(a, h-1); !strings.Contains(got, "Hover tip message") {
		t.Fatalf("expected hoverHint in status bar, got %q", got)
	}
	a.hoverHint = ""

	a.notify(previewReadOnlyNotice)
	a.draw()
	if got := screenRowText(a, h-1); !strings.Contains(got, previewReadOnlyNotice) {
		t.Fatalf("expected untruncated notification in status bar, got %q", got)
	}
	a.message = ""

	// Clicking status-bar Hints button opens the dedicated bottom hint bar, shrinks viewport by 1 row, and persists.
	clickCommand(t, a, "view.hintBar")
	a.mouse(tcell.NewEventMouse(defaultEditorRect.X+1, defaultEditorRect.Y+1, 0, tcell.ModNone))
	a.draw()
	if !a.cfg.ShowHintBar {
		t.Fatal("clicking view.hintBar did not enable ShowHintBar")
	}
	if a.rects[0].H != defaultEditorRect.H-1 || a.sideRect.H != defaultSideH-1 || a.activityRect.H != defaultActH-1 {
		t.Fatalf("showing hint bar did not shrink heights by 1: editor=%d/%d side=%d/%d act=%d/%d",
			a.rects[0].H, defaultEditorRect.H, a.sideRect.H, defaultSideH, a.activityRect.H, defaultActH)
	}
	if got := screenRowText(a, h-2); !strings.Contains(got, "F1 Commands") {
		t.Fatalf("expected hint bar on row h-2 after toggle on, got %q", got)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil || !loaded.ShowHintBar {
		t.Fatalf("ShowHintBar=true did not persist: %+v err=%v", loaded, err)
	}

	// Clicking Hints again hides the bar, restores the +1 viewport row, and persists.
	clickCommand(t, a, "view.hintBar")
	a.draw()
	if a.cfg.ShowHintBar {
		t.Fatal("clicking view.hintBar again did not hide ShowHintBar")
	}
	if a.rects[0].H != defaultEditorRect.H || a.sideRect.H != defaultSideH || a.activityRect.H != defaultActH {
		t.Fatalf("hiding hint bar did not restore +1 height: editor=%d/%d side=%d/%d act=%d/%d",
			a.rects[0].H, defaultEditorRect.H, a.sideRect.H, defaultSideH, a.activityRect.H, defaultActH)
	}
	loaded, err = config.Load(cfgPath)
	if err != nil || loaded.ShowHintBar {
		t.Fatalf("ShowHintBar=false did not persist: %+v err=%v", loaded, err)
	}

	// Zen mode suppresses both the hint bar and status-bar Hints button even when ShowHintBar=true.
	a.execute("view.hintBar")
	a.execute("view.zen")
	a.draw()
	for _, b := range a.buttons {
		if b.Command == "view.hintBar" {
			t.Fatalf("did not expect view.hintBar button in Zen Mode: %+v", b)
		}
	}
	if a.rects[0].H != h-1 {
		t.Fatalf("Zen mode editor height = %d, want %d", a.rects[0].H, h-1)
	}
	a.execute("view.zen")

	// Verify zero status-bar button overlaps or out-of-bounds rects across widths for both states.
	a.git.Root = a.root
	a.git.Branch = "main"
	for _, show := range []bool{false, true} {
		a.cfg.ShowHintBar = show
		for _, sz := range []vt.Coord{{X: 110, Y: 32}, {X: 60, Y: 14}, {X: 38, Y: 12}, {X: 35, Y: 10}, {X: 24, Y: 7}} {
			mt.SetSize(sz)
			a.screen.Sync()
			a.draw()
			w, hh := a.screen.Size()
			for i, b := range a.buttons {
				if b.X < 0 || b.Y < 0 || b.X+b.W > w || b.Y >= hh {
					t.Fatalf("show=%v size=%v button out of bounds: %+v", show, sz, b)
				}
				for _, other := range a.buttons[:i] {
					if b.Y == other.Y && b.X < other.X+other.W && b.X+b.W > other.X {
						t.Fatalf("show=%v size=%v overlapping buttons: %+v vs %+v", show, sz, b, other)
					}
				}
			}
		}
	}
}
