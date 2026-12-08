package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

func TestFindLiveFloatingBarNavigationAndRepeat(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "first needle\n中文 needle\nlast")
	a.focus = "tree"
	a.find(false)
	a.paste("needle")
	a.draw()
	assertMatch := func(want string, start int) {
		t.Helper()
		lo, hi := a.view().Selections[0].Range()
		if a.view().Doc.Buffer.String()[lo:hi] != want || lo != start {
			t.Fatalf("selection %d:%d (%q), want %d (%q)", lo, hi, a.view().Doc.Buffer.String()[lo:hi], start, want)
		}
	}
	if a.modal != nil {
		t.Fatal("in-file find should be a non-blocking floating bar, not a modal")
	}
	if a.editorFind == nil || a.editorFind.FocusedField != findFieldQuery || a.focus != "editor" {
		t.Fatalf("unexpected find state: %+v focus=%q", a.editorFind, a.focus)
	}
	assertMatch("needle", 6)
	row, _ := a.view().Doc.Buffer.Position(a.view().Head())
	matchY := a.rects[a.active].Y + row - a.view().Top
	if matchY >= a.editorFind.Rect.Y && matchY < a.editorFind.Rect.Y+a.editorFind.Rect.H {
		t.Fatalf("floating find covers its live match: matchY=%d rect=%+v", matchY, a.editorFind.Rect)
	}
	if a.editorFind.Rect.H != 3 || a.editorFind.Rect.W > 64 || len(a.editorFind.Matches) != 2 || a.editorFind.Current != 0 {
		t.Fatalf("find layout/state: rect=%+v matches=%d cur=%d", a.editorFind.Rect, len(a.editorFind.Matches), a.editorFind.Current)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	assertMatch("needle", len("first needle\n中文 "))
	if a.editorFind == nil || a.editorFind.Current != 1 {
		t.Fatal("find closed or wrong current index")
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModShift))
	assertMatch("needle", 6)
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.editorFind != nil {
		t.Fatal("Esc did not close floating find bar")
	}
	a.key(tcell.NewEventKey(tcell.KeyF3, "", 0))
	assertMatch("needle", len("first needle\n中文 "))
	a.key(tcell.NewEventKey(tcell.KeyF3, "", tcell.ModShift))
	assertMatch("needle", 6)
	a.key(tcell.NewEventKey(tcell.KeyF3, "", tcell.ModShift))
	assertMatch("needle", len("first needle\n中文 "))
}

func TestFindNoMatchEmptyAndCombiningGrapheme(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "é\nneedle")
	a.find(false)
	a.paste("missing")
	if len(a.editorFind.Matches) != 0 || a.editorFind.Current != -1 {
		t.Fatalf("expected 0 matches, got %d cur=%d", len(a.editorFind.Matches), a.editorFind.Current)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	if a.editorFind.Query != "" || len(a.editorFind.Matches) != 0 {
		t.Fatalf("Ctrl+U did not clear query: %+v", a.editorFind)
	}
	a.paste("e")
	lo, hi := a.view().Selections[0].Range()
	if a.view().Doc.Buffer.String()[lo:hi] != "é" {
		t.Fatalf("split combining grapheme: got %q", a.view().Doc.Buffer.String()[lo:hi])
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.findNext("") {
		t.Fatal("empty find matched")
	}
}

func TestFindWrapIncludesMatchSpanningOriginalCursor(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "needle tail")
	a.view().Set(3, false)
	if !a.findNext("needle") || a.view().Head() != 6 {
		t.Fatal("wrap lost a match crossing the original cursor")
	}
}

func TestEditorFindNonBlockingEditCaseWordRegexAndViewportHighlight(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "foo Foo foobar FOO\nbar foo\n")
	a.find(false)
	a.paste("foo")
	a.draw()

	// Default case-insensitive: matches foo, Foo, foo(bar), FOO, foo = 5 matches.
	if len(a.editorFind.Matches) != 5 {
		t.Fatalf("case-insensitive matches = %d, want 5", len(a.editorFind.Matches))
	}

	// Alt+C toggles Case Sensitive: foo, foo(bar), foo = 3 matches.
	a.key(tcell.NewEventKey(tcell.KeyRune, "c", tcell.ModAlt))
	if !a.editorFind.CaseSensitive || len(a.editorFind.Matches) != 3 {
		t.Fatalf("case-sensitive matches = %d, want 3", len(a.editorFind.Matches))
	}

	// Alt+W toggles Whole Word: excludes foobar -> 2 matches.
	a.key(tcell.NewEventKey(tcell.KeyRune, "w", tcell.ModAlt))
	if !a.editorFind.WholeWord || len(a.editorFind.Matches) != 2 {
		t.Fatalf("whole-word matches = %d, want 2", len(a.editorFind.Matches))
	}

	// Click into editor body outside floating bar -> bar stays open unfocused, editor accepts typing!
	r := a.rects[a.active]
	click(a, r.X+a.gutter(a.view()), r.Y+1)
	if a.editorFind == nil || a.editorFind.FocusedField != findFieldNone {
		t.Fatalf("clicking editor should unfocus find bar without closing it: %+v", a.editorFind)
	}
	a.view().Set(a.view().Doc.Buffer.Len(), false)
	a.typeInput("foo ")
	if len(a.editorFind.Matches) != 3 {
		t.Fatalf("live match count did not update on non-blocking edit: got %d, want 3", len(a.editorFind.Matches))
	}

	// Esc in editor with single empty caret dismisses unfocused floating find bar.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.editorFind != nil {
		t.Fatal("Esc should close unfocused floating find bar when selection is empty")
	}
}

func TestEditorFindRegexZeroWidthInvalidAndCaptureReplace(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "func alpha()\nfunc beta()\n")
	a.find(true)
	a.key(tcell.NewEventKey(tcell.KeyRune, "r", tcell.ModAlt)) // Regex ON

	// Invalid regex displays error gracefully without crashing.
	a.paste("func (")
	if a.editorFind.RegexErr == "" || len(a.editorFind.Matches) != 0 {
		t.Fatalf("expected regex error for unclosed group, got err=%q matches=%d", a.editorFind.RegexErr, len(a.editorFind.Matches))
	}

	// Zero-width regex "^" must not infinite-loop and steps cleanly across lines.
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("^")
	if a.editorFind.RegexErr != "" || len(a.editorFind.Matches) != 3 {
		t.Fatalf("zero-width ^ matches = %d err=%q, want 3", len(a.editorFind.Matches), a.editorFind.RegexErr)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.editorFind.Current != 1 {
		t.Fatalf("zero-width Enter did not advance: cur=%d", a.editorFind.Current)
	}

	// Regex capture group + live inline preview + Replace Current + Replace All + Undo.
	a.view().Set(0, false)
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste(`func (\w+)\(\)`)
	if len(a.editorFind.Matches) != 2 {
		t.Fatalf("regex matches = %d, want 2", len(a.editorFind.Matches))
	}
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if a.editorFind.FocusedField != findFieldReplace {
		t.Fatalf("Tab did not focus replace field: %v", a.editorFind.FocusedField)
	}
	a.paste(`fn $1()\t// ok`)
	a.draw()
	prev, ok := a.editorFindReplacePreviewForRow(a.view().Doc, 0)
	if !ok || !strings.Contains(prev.Text, "fn alpha()") {
		t.Fatalf("unexpected inline replace preview: ok=%v iv=%+v", ok, prev)
	}

	// Enter in Replace replaces current match and advances to beta.
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if !strings.HasPrefix(a.view().Doc.Buffer.String(), "fn alpha()\t// ok\n") {
		t.Fatalf("single regex replace failed: %q", a.view().Doc.Buffer.String())
	}
	if len(a.editorFind.Matches) != 1 {
		t.Fatalf("remaining matches after single replace = %d, want 1", len(a.editorFind.Matches))
	}

	// Undo restores original, then Alt+A replaces all atomically in one undo transaction.
	a.execute("edit.undo")
	if a.view().Doc.Buffer.String() != "func alpha()\nfunc beta()\n" {
		t.Fatalf("undo after single replace failed: %q", a.view().Doc.Buffer.String())
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "a", tcell.ModAlt))
	wantAll := "fn alpha()\t// ok\nfn beta()\t// ok\n"
	if a.view().Doc.Buffer.String() != wantAll {
		t.Fatalf("replace all got %q, want %q", a.view().Doc.Buffer.String(), wantAll)
	}
	a.execute("edit.undo")
	if a.view().Doc.Buffer.String() != "func alpha()\nfunc beta()\n" {
		t.Fatalf("single undo did not revert replace all: %q", a.view().Doc.Buffer.String())
	}
}

func TestEditorFindInSelectionAnchoredAcrossEditsAndAltEnterMultiCursor(t *testing.T) {
	a, _ := testApp(t)
	src := "hit outside top\nhit inside 1\nhit inside 2\nhit outside bottom\n"
	insertSource(a, src)
	b := a.view().Doc.Buffer
	// Multi-line selection covering lines 1..2 automatically enables Find in Selection.
	a.view().Selections = []text.Selection{{Anchor: b.LineStart(1), Head: b.LineEnd(2)}}
	a.find(true)
	if !a.editorFind.InSelection {
		t.Fatal("multi-line selection should auto-enable Find in Selection")
	}
	a.paste("hit")
	if len(a.editorFind.Matches) != 2 {
		t.Fatalf("matches in selection = %d, want 2", len(a.editorFind.Matches))
	}

	// Replace first match with longer text; MarkSet scope expands so second match stays inside scope.
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	a.paste("REPLACED_LONGER")
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if len(a.editorFind.Matches) != 1 || !a.editorFind.InSelection {
		t.Fatalf("scope drifted after edit: matches=%d inSel=%v", len(a.editorFind.Matches), a.editorFind.InSelection)
	}
	// Replace remaining in-selection match; outside matches must remain untouched.
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	got := b.String()
	if !strings.HasPrefix(got, "hit outside top\n") || !strings.HasSuffix(got, "hit outside bottom\n") || strings.Count(got, "REPLACED_LONGER") != 2 {
		t.Fatalf("Find-in-Selection leaked outside scope: %q", got)
	}

	// Now test Alt+Enter multi-cursor with collapsed fold auto-unfolding.
	insertSource(a, "item 1\n{\n  item 2\n  item 3\n}\nitem 4\n")
	v := a.view()
	if !v.Folds.Fold(1, 4) {
		t.Fatal("expected fold on lines 1..4")
	}
	a.find(false)
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("item")
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModAlt))
	if len(v.Selections) != 4 {
		t.Fatalf("Alt+Enter selections = %d, want 4", len(v.Selections))
	}
	if v.Folds.IsHidden(2) || v.Folds.IsHidden(3) {
		t.Fatal("Alt+Enter did not unfold hidden lines containing selected matches")
	}
	if a.editorFind.FocusedField != findFieldNone {
		t.Fatal("Alt+Enter should return keyboard focus to editor")
	}
	// Typing replaces all 4 matches simultaneously.
	a.typeInput("ENTRY")
	if strings.Count(v.Doc.Buffer.String(), "ENTRY") != 4 {
		t.Fatalf("multi-cursor typing after Alt+Enter failed: %q", v.Doc.Buffer.String())
	}
}

func TestEditorFindReadOnlyAndTerminalPaletteAndAsyncLargeFile(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "alpha beta alpha")
	a.setReadOnly(true)
	a.find(true)
	a.paste("alpha")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	a.paste("GAMMA")
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.view().Doc.Buffer.String() != "alpha beta alpha" {
		t.Fatal("replace mutated a read-only document")
	}
	a.setReadOnly(false)

	// Terminal-default palette renders cleanly without panic or RGB backgrounds.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()

	// Large file (> 256 KiB) uses async snapshot search without blocking.
	big := strings.Repeat("ordinary line of code here\n", 11000) + "UNIQUE_ASYNC_TOKEN\n"
	insertSource(a, big)
	a.find(false)
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("UNIQUE_ASYNC_TOKEN")
	waitUIUntil(t, a, 3*time.Second, func() bool {
		return a.editorFind != nil && !a.editorFind.Searching && len(a.editorFind.Matches) == 1
	})
	if a.editorFind.Current != 0 {
		t.Fatalf("async find did not select unique match: cur=%d", a.editorFind.Current)
	}
}

func TestTextPromptsUseCompactLayout(t *testing.T) {
	a, _ := testApp(t)
	a.prompt("Replace With", "", func(string) {})
	a.draw()
	if a.modalRect.H != 4 || a.modalRect.W > 64 {
		t.Fatal(a.modalRect)
	}
}

func TestEditorFindHardeningEdgeCases(t *testing.T) {
	// 1. Word-level input editing (Ctrl+Left, Ctrl+Right, Ctrl+W, Ctrl+C).
	a, _ := testApp(t)
	insertSource(a, "hello_world foo bar")
	a.find(false)
	a.paste("hello_world foo")
	a.key(tcell.NewEventKey(tcell.KeyCtrlW, "", tcell.ModCtrl))
	if a.editorFind.Query != "hello_world " {
		t.Fatalf("Ctrl+W in find query = %q, want %q", a.editorFind.Query, "hello_world ")
	}
	a.key(tcell.NewEventKey(tcell.KeyLeft, "", tcell.ModCtrl))
	if a.editorFind.QueryCursor != 0 {
		t.Fatalf("Ctrl+Left cursor = %d, want 0", a.editorFind.QueryCursor)
	}
	a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModCtrl))
	if a.editorFind.QueryCursor != len("hello_world") {
		t.Fatalf("Ctrl+Right cursor = %d, want %d", a.editorFind.QueryCursor, len("hello_world"))
	}

	// 2. Zero-width regex with empty replacement advances strictly past current line.
	a.closeEditorFind()
	a.findQuery = ""
	a.findReplace = ""
	insertSource(a, "line0\nline1\nline2")
	a.view().Set(0, false)
	a.find(true)
	a.key(tcell.NewEventKey(tcell.KeyRune, "r", tcell.ModAlt)) // Regex on
	a.paste("^")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0)) // focus Replace (empty)
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.editorFind.Current != 1 {
		t.Fatalf("zero-width empty replace did not advance to match 1: cur=%d", a.editorFind.Current)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.editorFind.Current != 2 {
		t.Fatalf("second zero-width empty replace did not advance to match 2: cur=%d", a.editorFind.Current)
	}

	// 3. Literal Replace All beyond 10,000 matches replaces ALL occurrences atomically.
	many := strings.Repeat("x ", 10050)
	insertSource(a, many)
	a.closeEditorFind()
	a.findQuery = ""
	a.findReplace = ""
	a.find(true)
	a.key(tcell.NewEventKey(tcell.KeyRune, "r", tcell.ModAlt)) // Regex off
	a.paste("x")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	a.paste("y")
	a.ensureEditorFindSync()
	if !a.editorFind.Truncated {
		t.Fatal("expected match list to report Truncated for 10050 matches")
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "a", tcell.ModAlt))
	if strings.Contains(a.view().Doc.Buffer.String(), "x") {
		t.Fatalf("literal Replace All left unreplaced occurrences beyond 10,000 cap")
	}

	// 4. Split pane switch retargets editorFind PaneID & Doc cleanly without mis-anchoring.
	a.closeEditorFind()
	insertSource(a, "alpha one\nalpha two")
	a.splitEditor()
	panes := a.editorPanes()
	if len(panes) != 2 {
		t.Fatalf("expected 2 split panes, got %d", len(panes))
	}
	docB := editorNewDocWithContent("beta one\nbeta two")
	a.activateDocInPane(panes[1], docB)
	a.setActivePane(panes[0])
	a.find(false)
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("one")
	a.draw()
	if a.editorFind.PaneID != panes[0].ID || a.editorFind.Doc != panes[0].ActiveDoc {
		t.Fatalf("expected find anchored to pane 0")
	}
	a.setActivePane(panes[1])
	a.draw()
	if a.editorFind.PaneID != panes[1].ID || a.editorFind.Doc != docB {
		t.Fatalf("switching split pane did not retarget find bar: pane=%d want=%d docMatch=%v", a.editorFind.PaneID, panes[1].ID, a.editorFind.Doc == docB)
	}
	if !panes[1].BodyRect.contains(a.editorFind.Rect.X, a.editorFind.Rect.Y) {
		t.Fatalf("find bar rect %+v not inside active pane 1 body %+v", a.editorFind.Rect, panes[1].BodyRect)
	}

	// 5. Workspace switch closes editorFind cleanly.
	a.applySwitchWorkspaceNoSave(t.TempDir(), false, nil)
	if a.editorFind != nil {
		t.Fatal("applySwitchWorkspaceNoSave left stale editorFind open")
	}
}

func editorNewDocWithContent(s string) *editor.Document {
	d := editor.New()
	d.Buffer = text.New(s)
	return d
}

func TestEditorFindReviewRegressions(t *testing.T) {
	// Review #1: Find in Selection must preserve full-document regex anchors (\A).
	a, _ := testApp(t)
	insertSource(a, "before\nfoo\nafter")
	// Select the last two lines ("foo\nafter").
	a.view().Selections = []text.Selection{{Anchor: len("before\n"), Head: len("before\nfoo\nafter")}}
	a.find(true) // auto-enables Find in Selection for multi-line selection
	if !a.editorFind.InSelection {
		t.Fatal("expected Find in Selection enabled for multi-line selection")
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "r", tcell.ModAlt)) // Regex on
	a.paste(`\Afoo`)
	if len(a.editorFind.Matches) != 0 {
		t.Fatalf(`expected 0 matches for \Afoo in second-line selection, got %+v`, a.editorFind.Matches)
	}
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	a.paste("BAR")
	a.key(tcell.NewEventKey(tcell.KeyRune, "a", tcell.ModAlt)) // Replace All
	if got := a.view().Doc.Buffer.String(); got != "before\nfoo\nafter" {
		t.Fatalf(`Replace All with \Afoo in selection mutated second line: got %q`, got)
	}

	// Review #2: Single replace and preview must use original full-document match capture groups.
	a.closeEditorFind()
	a.findQuery = ""
	a.findReplace = ""
	insertSource(a, "foo\nfoo")
	a.view().Set(0, false)
	a.find(true)
	a.paste(`(\Afoo)|(foo)`)
	if len(a.editorFind.Matches) != 2 {
		t.Fatalf("expected 2 matches for (\\Afoo)|(foo), got %d", len(a.editorFind.Matches))
	}
	// Step to line 2 match (matched branch 2, so $1 is empty).
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.editorFind.Current != 1 {
		t.Fatalf("expected Current=1 on second line, got %d", a.editorFind.Current)
	}
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	a.paste("<$1>")
	prev, ok := a.editorFindActivePreview(a.editorFind)
	if !ok || prev != "<>" {
		t.Fatalf("line-2 replace preview = %q (ok=%v), want %q", prev, ok, "<>")
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0)) // single replace on line 2
	if got := a.view().Doc.Buffer.String(); got != "foo\n<>" {
		t.Fatalf("single replace on line 2 = %q, want %q", got, "foo\n<>")
	}

	// Review #3: Navigation (floating bar AND closed-bar F3) must cover matches beyond 10,000 highlight cap.
	a.closeEditorFind()
	a.findQuery = ""
	a.findReplace = ""
	a.findRegex = false
	const totalLines = 10001
	insertSource(a, strings.Repeat("x\n", totalLines))
	lastLineStart := (totalLines - 1) * 2
	a.view().Set(lastLineStart, false)
	a.find(false)
	a.paste("x")
	if !a.editorFind.Truncated {
		t.Fatal("expected match list truncated beyond 10,000 matches")
	}
	lo, hi := a.view().Selections[0].Range()
	if lo != lastLineStart || hi != lastLineStart+1 {
		t.Fatalf("open find at line 10001 jumped to [%d,%d], want [%d,%d]", lo, hi, lastLineStart, lastLineStart+1)
	}
	// Shift+Enter steps back to line 10000 (index 9999); Enter steps forward back to line 10001; Enter wraps to line 1.
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModShift))
	lo, hi = a.view().Selections[0].Range()
	if lo != lastLineStart-2 || hi != lastLineStart-1 || a.editorFind.Current != 9999 {
		t.Fatalf("Shift+Enter from line 10001 got [%d,%d] cur=%d", lo, hi, a.editorFind.Current)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	lo, hi = a.view().Selections[0].Range()
	if lo != lastLineStart || hi != lastLineStart+1 {
		t.Fatalf("Enter from line 10000 got [%d,%d], want [%d,%d]", lo, hi, lastLineStart, lastLineStart+1)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	lo, hi = a.view().Selections[0].Range()
	if lo != 0 || hi != 1 || a.editorFind.Current != 0 {
		t.Fatalf("Enter from line 10001 should wrap to line 1, got [%d,%d] cur=%d", lo, hi, a.editorFind.Current)
	}
	// Close find bar, place cursor at line 10001 start, press F3 -> must select line 10001, not wrap to line 1.
	a.closeEditorFind()
	a.view().Set(lastLineStart, false)
	a.repeatFind(false)
	lo, hi = a.view().Selections[0].Range()
	if lo != lastLineStart || hi != lastLineStart+1 {
		t.Fatalf("closed-bar F3 at line 10001 jumped to [%d,%d], want [%d,%d]", lo, hi, lastLineStart, lastLineStart+1)
	}

	// Review #4: Async search completion must not hijack cursor/scroll if user clicked into editor first.
	a.closeEditorFind()
	a.findQuery = ""
	big := strings.Repeat("ordinary filler line\n", 15000) + "FAR_ASYNC_TARGET\n"
	insertSource(a, big)
	a.view().Set(0, false)
	a.view().Top = 0
	a.find(false)
	a.paste("FAR_ASYNC_TARGET")
	if !a.editorFind.Searching {
		t.Fatal("expected async search active for >256 KiB document")
	}
	// Simulate user clicking into the editor before the async search callback runs on the UI thread.
	userPos := 25
	a.editorFind.FocusedField = findFieldNone
	a.view().Set(userPos, false)
	a.view().Top = 0
	waitUIUntil(t, a, 3*time.Second, func() bool {
		return a.editorFind != nil && !a.editorFind.Searching && len(a.editorFind.Matches) == 1
	})
	lo, hi = a.view().Selections[0].Range()
	if lo != userPos || hi != userPos {
		t.Fatalf("async search completion overwrote user cursor: got [%d,%d], want [%d,%d]", lo, hi, userPos, userPos)
	}
	if a.view().Top != 0 {
		t.Fatalf("async search completion scrolled viewport unexpectedly: top=%d", a.view().Top)
	}
}
