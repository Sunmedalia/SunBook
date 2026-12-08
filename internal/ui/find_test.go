package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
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
