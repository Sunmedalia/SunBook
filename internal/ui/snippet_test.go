package ui

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
)

func typeSnippetChars(a *App, s string) {
	for _, r := range s {
		a.key(tcell.NewEventKey(tcell.KeyRune, string(r), tcell.ModNone))
	}
}

func acceptTestSnippet(t *testing.T, a *App, label, snippet string) {
	t.Helper()
	v := a.view()
	head := v.Head()
	a.completion = &completionState{
		Doc:       v.Doc,
		Version:   v.Doc.Buffer.Version,
		Head:      head,
		Anchor:    head,
		HasAnchor: true,
		Selected:  0,
		Items: []lsp.Completion{{
			Label:            label,
			InsertText:       snippet,
			InsertTextFormat: 2,
		}},
	}
	a.acceptCompletion()
}

func TestSnippetSessionTabShiftTabAndMirrorSync(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "package main\n\nfunc main() {\n\t\n}\n")
	d := a.view().Doc
	d.Settings.FromEditorConfig = true
	d.Settings.InsertSpaces = false
	d.Settings.TabSize = 4
	a.view().Set(d.Buffer.LineEnd(3), false)

	acceptTestSnippet(t, a, "for", "for ${1:i} := 0; $1 < ${2:n}; $1++ {\n\t$0\n}")
	if !a.snippetActive() {
		t.Fatalf("expected active snippet session after accepting snippet completion")
	}
	if got := len(a.view().Selections); got != 3 {
		t.Fatalf("expected 3 mirrored selections for $1, got %d (%+v)", got, a.view().Selections)
	}
	if hint := a.snippetStatusHint(); hint == "" {
		t.Fatalf("expected non-empty snippet status hint")
	}

	// Typing updates all 3 mirrored sites in one atomic edit.
	typeSnippetChars(a, "idx")
	if got := d.Buffer.Line(3); got != "\tfor idx := 0; idx < n; idx++ {" {
		t.Fatalf("mirrored edit failed, line 3 = %q", got)
	}

	// Tab advances to $2 ("n") and selects it.
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if got := len(a.view().Selections); got != 1 {
		t.Fatalf("expected 1 selection on $2, got %d", got)
	}
	lo, hi := a.view().Selections[0].Range()
	if got := d.Buffer.Slice(lo, hi); got != "n" {
		t.Fatalf("expected $2 to select 'n', got %q", got)
	}
	typeSnippetChars(a, "limit")
	if got := d.Buffer.Line(3); got != "\tfor idx := 0; idx < limit; idx++ {" {
		t.Fatalf("edit on $2 failed, line 3 = %q", got)
	}

	// Shift+Tab navigates back to $1 (and must NOT outdent the line!).
	a.key(tcell.NewEventKey(tcell.KeyBacktab, "", tcell.ModShift))
	if !a.snippetActive() {
		t.Fatalf("snippet should still be active after Shift+Tab")
	}
	if got := len(a.view().Selections); got != 3 {
		t.Fatalf("expected 3 mirrored selections on return to $1, got %d", got)
	}
	lo, hi = a.view().Selections[0].Range()
	if got := d.Buffer.Slice(lo, hi); got != "idx" {
		t.Fatalf("expected $1 to select 'idx', got %q", got)
	}
	if got := d.Buffer.Line(3); got[0] != '\t' {
		t.Fatalf("Shift+Tab unexpectedly outdented line 3: %q", got)
	}

	// Tab -> $2 -> Tab -> $0 exits session cleanly and removes all snippet marks.
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if a.snippetActive() {
		t.Fatalf("expected snippet session to finish at $0")
	}
	if d.Buffer.Marks().HasMarks() {
		t.Fatalf("expected snippet marks to be cleaned up on exit, remaining=%d", d.Buffer.Marks().Len())
	}
	row, col := d.Buffer.Position(a.view().Head())
	if row != 4 || col != 2 { // "\t\t" on line 4
		t.Fatalf("expected cursor at $0 (row 4, col 2), got row=%d col=%d line=%q", row, col, d.Buffer.Line(4))
	}
}

func TestSnippetAdjacentEmptyTabstopsDynamicGravity(t *testing.T) {
	a, _ := testApp(t)
	acceptTestSnippet(t, a, "call", "fn($1$2)$0")
	if !a.snippetActive() {
		t.Fatalf("expected active snippet")
	}
	typeSnippetChars(a, "first")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	typeSnippetChars(a, ", second")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if a.snippetActive() {
		t.Fatalf("expected snippet to exit at $0")
	}
	if got := a.view().Doc.Buffer.String(); got != "fn(first, second)" {
		t.Fatalf("got %q, want %q", got, "fn(first, second)")
	}
	if head := a.view().Head(); head != len("fn(first, second)") {
		t.Fatalf("expected cursor at end ($0=%d), got %d", len("fn(first, second)"), head)
	}
}

func TestSnippetNestedPlaceholderKeepAndPrune(t *testing.T) {
	// Case A: Tab without editing outer placeholder steps into nested $2.
	a, _ := testApp(t)
	acceptTestSnippet(t, a, "nest", "call(${1:prefix ${2:inner}})$0")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if !a.snippetActive() {
		t.Fatalf("expected session active at nested $2")
	}
	lo, hi := a.view().Selections[0].Range()
	if got := a.view().Doc.Buffer.Slice(lo, hi); got != "inner" {
		t.Fatalf("expected nested $2 to select 'inner', got %q", got)
	}
	typeSnippetChars(a, "val")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if a.snippetActive() {
		t.Fatalf("expected exit at $0")
	}
	if got := a.view().Doc.Buffer.String(); got != "call(prefix val)" {
		t.Fatalf("got %q, want %q", got, "call(prefix val)")
	}

	// Case B: Overwriting outer $1 prunes nested $2 so Tab jumps straight to $0.
	b, _ := testApp(t)
	acceptTestSnippet(t, b, "nest", "call(${1:prefix ${2:inner}})$0")
	typeSnippetChars(b, "replaced")
	b.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if b.snippetActive() {
		t.Fatalf("expected pruned nested $2 to be skipped and exit directly to $0")
	}
	if got := b.view().Doc.Buffer.String(); got != "call(replaced)" {
		t.Fatalf("got %q, want %q", got, "call(replaced)")
	}
	if head := b.view().Head(); head != len("call(replaced)") {
		t.Fatalf("expected cursor at $0 (%d), got %d", len("call(replaced)"), head)
	}
}

func TestSnippetChoicePopupNavigationAndOverride(t *testing.T) {
	a, _ := testApp(t)
	acceptTestSnippet(t, a, "log", "console.${1|log,warn,error|}(${2:msg})$0")
	if !a.snippetActive() {
		t.Fatalf("expected active snippet")
	}
	if !(snippetChoiceOverlay{}).Active(a) {
		t.Fatalf("expected choice popup active on $1")
	}
	a.draw() // verify choice popup renders cleanly in default theme

	// Down switches live to "warn".
	a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone))
	if got := a.view().Doc.Buffer.String(); got != "console.warn(msg)" {
		t.Fatalf("after Down got %q, want %q", got, "console.warn(msg)")
	}
	// Down again switches live to "error".
	a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone))
	if got := a.view().Doc.Buffer.String(); got != "console.error(msg)" {
		t.Fatalf("after second Down got %q, want %q", got, "console.error(msg)")
	}
	// Enter confirms choice and advances to $2 ("msg").
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if (snippetChoiceOverlay{}).Active(a) {
		t.Fatalf("expected choice popup closed after Enter")
	}
	lo, hi := a.view().Selections[0].Range()
	if got := a.view().Doc.Buffer.Slice(lo, hi); got != "msg" {
		t.Fatalf("expected $2 selected ('msg'), got %q", got)
	}

	// Verify terminal-default rendering with active snippet + choice popup does not panic.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()

	// Typing overrides a choice stop and closes the popup.
	b, _ := testApp(t)
	acceptTestSnippet(t, b, "log", "console.${1|log,warn|}$0")
	if !(snippetChoiceOverlay{}).Active(b) {
		t.Fatalf("expected choice popup open")
	}
	typeSnippetChars(b, "debug")
	if (snippetChoiceOverlay{}).Active(b) {
		t.Fatalf("expected choice popup closed after custom typing")
	}
	if got := b.view().Doc.Buffer.String(); got != "console.debug" {
		t.Fatalf("got %q, want %q", got, "console.debug")
	}
}

func TestSnippetNestedStackAndAutoExit(t *testing.T) {
	a, _ := testApp(t)
	acceptTestSnippet(t, a, "outer", "outer(${1:a}, ${2:b})$0")
	if len(a.snippetStack) != 1 {
		t.Fatalf("expected stack depth 1, got %d", len(a.snippetStack))
	}

	// Delete "a" inside $1 and accept an inner snippet inside outer's $1.
	a.key(tcell.NewEventKey(tcell.KeyBackspace, "", tcell.ModNone))
	acceptTestSnippet(t, a, "inner", "inner(${1:x})$0")
	if len(a.snippetStack) != 2 {
		t.Fatalf("expected nested snippet stack depth 2, got %d", len(a.snippetStack))
	}
	typeSnippetChars(a, "42")
	// Tab finishes inner snippet -> pops to outer snippet.
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if len(a.snippetStack) != 1 {
		t.Fatalf("expected stack depth 1 after finishing inner snippet, got %d", len(a.snippetStack))
	}
	// Next Tab advances outer snippet to $2 ("b").
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	lo, hi := a.view().Selections[0].Range()
	if got := a.view().Doc.Buffer.Slice(lo, hi); got != "b" {
		t.Fatalf("expected outer $2 ('b') after resuming outer snippet, got %q", got)
	}

	// Esc exits snippet cleanly and clears marks.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
	if a.snippetActive() {
		t.Fatalf("expected Esc to exit snippet")
	}
	if a.view().Doc.Buffer.Marks().HasMarks() {
		t.Fatalf("expected marks cleared on Esc")
	}

	// Moving cursor outside active stop exits session automatically.
	b, _ := testApp(t)
	insertSource(b, "prefix\n\nsuffix\n")
	b.view().Set(b.view().Doc.Buffer.LineStart(1), false)
	acceptTestSnippet(t, b, "fn", "call(${1:arg})$0")
	if !b.snippetActive() {
		t.Fatalf("expected active snippet")
	}
	b.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone))
	if b.snippetActive() {
		t.Fatalf("expected snippet to auto-exit when cursor moves outside active stop")
	}

	// Undo past snippet insertion exits session automatically.
	c, _ := testApp(t)
	acceptTestSnippet(t, c, "fn", "call(${1:arg})$0")
	if !c.snippetActive() {
		t.Fatalf("expected active snippet")
	}
	c.execute("edit.undo")
	if c.snippetActive() {
		t.Fatalf("expected snippet to auto-exit when undone past insertion")
	}
}

func TestSnippetWithAdditionalTextEditsAndLifecycleGuards(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "package main\n\nfunc main() {\n\tfmt.\n}\n")
	d := a.view().Doc
	// Place cursor right after "fmt." on line 3.
	pos := d.Buffer.LineEnd(3)
	a.view().Set(pos, false)

	// Simulate an LSP completion that inserts an auto-import at line 1 AND a snippet at line 3.
	a.completion = &completionState{
		Doc:       d,
		Version:   d.Buffer.Version,
		Head:      pos,
		Anchor:    pos,
		HasAnchor: true,
		Selected:  0,
		Items: []lsp.Completion{{
			Label:            "Printf",
			InsertText:       `Printf("${1:fmt}", ${2:arg})$0`,
			InsertTextFormat: 2,
			AdditionalTextEdits: []lsp.TextEdit{{
				Range:   lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 0}},
				NewText: "import \"fmt\"\n",
			}},
		}},
	}
	a.acceptCompletion()
	if !a.snippetActive() {
		t.Fatal("expected active snippet session with additionalTextEdits")
	}
	lo, hi := a.view().Selections[0].Range()
	if got := d.Buffer.Slice(lo, hi); got != "fmt" {
		t.Fatalf("auto-import shifted tabstop $1 incorrectly: selected %q, want %q (doc=%q)", got, "fmt", d.Buffer.String())
	}
	typeSnippetChars(a, "%s")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	lo, hi = a.view().Selections[0].Range()
	if got := d.Buffer.Slice(lo, hi); got != "arg" {
		t.Fatalf("expected $2 = 'arg' after Tab, got %q", got)
	}
	typeSnippetChars(a, "name")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if a.snippetActive() {
		t.Fatal("expected snippet finished at $0")
	}
	if !strings.Contains(d.Buffer.String(), "import \"fmt\"\n") || !strings.Contains(d.Buffer.String(), `fmt.Printf("%s", name)`) {
		t.Fatalf("unexpected document after auto-import snippet: %q", d.Buffer.String())
	}

	// Choice popup closes when clicking outside ChoiceRect while staying in snippet if click stays in active stop.
	b, _ := testApp(t)
	acceptTestSnippet(t, b, "log", "console.${1|log,warn|}$0")
	b.draw()
	if !(snippetChoiceOverlay{}).Active(b) {
		t.Fatal("expected choice popup open")
	}
	// Click outside ChoiceRect (e.g., on top-left gutter/editor area outside popup).
	outX := b.activeSnippet().ChoiceRect.X + b.activeSnippet().ChoiceRect.W + 5
	outY := b.activeSnippet().ChoiceRect.Y
	b.handleSnippetChoiceMouse(outX, outY, true, 0)
	if (snippetChoiceOverlay{}).Active(b) {
		t.Fatal("expected choice popup closed after clicking outside ChoiceRect")
	}

	// Switching tabs cleans up snippet sessions & marks on the previous document.
	doc2 := editor.New()
	b.addDocument(doc2)
	if len(b.snippetStack) != 0 {
		t.Fatalf("expected tab switch to clear previous snippet sessions, remaining=%d", len(b.snippetStack))
	}

	// Entering read-only mode cleans up active snippet sessions.
	acceptTestSnippet(t, b, "fn", "call(${1:x})$0")
	if !b.snippetActive() {
		t.Fatal("expected active snippet before setReadOnly")
	}
	b.setReadOnly(true)
	if len(b.snippetStack) != 0 {
		t.Fatalf("expected setReadOnly(true) to clear snippet sessions, remaining=%d", len(b.snippetStack))
	}
}

func TestSnippetReviewRegressions(t *testing.T) {
	// Review #5: Coincident empty mirror placeholders fn($1$1)$0 must duplicate input and undo atomically.
	a, _ := testApp(t)
	acceptTestSnippet(t, a, "dup", "fn($1$1)$0")
	typeSnippetChars(a, "x")
	if got := a.view().Doc.Buffer.String(); got != "fn(xx)" {
		t.Fatalf("fn($1$1)$0 after typing 'x' = %q, want %q", got, "fn(xx)")
	}
	if len(a.view().Selections) != 2 {
		t.Fatalf("expected 2 cursors after expanding coincident mirrors, got %+v", a.view().Selections)
	}
	typeSnippetChars(a, "y")
	if got := a.view().Doc.Buffer.String(); got != "fn(xyxy)" {
		t.Fatalf("fn($1$1)$0 after typing 'y' = %q, want %q", got, "fn(xyxy)")
	}
	// Move left to start of each mirror and insert 'z' -> both mirrors keep exact boundaries.
	a.key(tcell.NewEventKey(tcell.KeyLeft, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyLeft, "", 0))
	typeSnippetChars(a, "z")
	if got := a.view().Doc.Buffer.String(); got != "fn(zxyzxy)" {
		t.Fatalf("fn($1$1)$0 after moving left and typing 'z' = %q, want %q", got, "fn(zxyzxy)")
	}
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if a.snippetActive() || a.view().Head() != len("fn(zxyzxy)") {
		t.Fatalf("Tab to $0 failed: active=%v head=%d", a.snippetActive(), a.view().Head())
	}

	// Single Undo reverts coincident expansion fn($1$1)$0 atomically.
	a2, _ := testApp(t)
	acceptTestSnippet(t, a2, "dup", "fn($1$1)$0")
	typeSnippetChars(a2, "x")
	if got := a2.view().Doc.Buffer.String(); got != "fn(xx)" {
		t.Fatalf("got %q, want %q", got, "fn(xx)")
	}
	a2.key(tcell.NewEventKey(tcell.KeyCtrlZ, "", tcell.ModCtrl))
	if got := a2.view().Doc.Buffer.String(); got != "fn()" {
		t.Fatalf("single undo after fn($1$1)$0 typing 'x' = %q, want %q", got, "fn()")
	}

	// Triple coincident mirrors fn($1$1$1)$0.
	a3, _ := testApp(t)
	acceptTestSnippet(t, a3, "tri", "fn($1$1$1)$0")
	typeSnippetChars(a3, "a")
	if got := a3.view().Doc.Buffer.String(); got != "fn(aaa)" {
		t.Fatalf("fn($1$1$1)$0 after typing 'a' = %q, want %q", got, "fn(aaa)")
	}

	// Review #6: Editing a nested placeholder syncs its outer placeholder mirrors in the same undo step.
	b, _ := testApp(t)
	acceptTestSnippet(t, b, "nested", "fn(${1:${2:key}}) = $1$0")
	b.key(tcell.NewEventKey(tcell.KeyTab, "", 0)) // jump to $2 ("key")
	typeSnippetChars(b, "value")
	if got := b.view().Doc.Buffer.String(); got != "fn(value) = value" {
		t.Fatalf("nested edit did not sync outer $1 mirror: got %q, want %q", got, "fn(value) = value")
	}
	b.key(tcell.NewEventKey(tcell.KeyBackspace2, "", 0))
	if got := b.view().Doc.Buffer.String(); got != "fn(valu) = valu" {
		t.Fatalf("backspace inside nested $2 did not sync outer $1 mirror: got %q, want %q", got, "fn(valu) = valu")
	}

	// Atomic undo/redo of nested placeholder + outer mirror edit.
	b2, _ := testApp(t)
	acceptTestSnippet(t, b2, "nested", "fn(${1:${2:key}}) = $1$0")
	b2.key(tcell.NewEventKey(tcell.KeyTab, "", 0)) // focus $2 ("key")
	b2.paste("value")
	if got := b2.view().Doc.Buffer.String(); got != "fn(value) = value" {
		t.Fatalf("paste into nested $2 = %q, want %q", got, "fn(value) = value")
	}
	b2.key(tcell.NewEventKey(tcell.KeyCtrlZ, "", tcell.ModCtrl))
	if got := b2.view().Doc.Buffer.String(); got != "fn(key) = key" {
		t.Fatalf("single undo did not revert both nested $2 and outer $1 mirror: got %q", got)
	}
	b2.key(tcell.NewEventKey(tcell.KeyCtrlY, "", tcell.ModCtrl))
	if got := b2.view().Doc.Buffer.String(); got != "fn(value) = value" {
		t.Fatalf("single redo did not replay both nested $2 and outer $1 mirror: got %q", got)
	}

	// Leading mirror before nested placeholder ($1 = fn(${1:${2:key}})$0) keeps cursor aligned.
	b3, _ := testApp(t)
	acceptTestSnippet(t, b3, "lead", "$1 = fn(${1:${2:key}})$0")
	b3.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	b3.paste("value")
	if got := b3.view().Doc.Buffer.String(); got != "value = fn(value)" {
		t.Fatalf("leading outer mirror sync = %q, want %q", got, "value = fn(value)")
	}
	if !b3.snippetActive() || b3.view().Head() != len("value = fn(value") {
		t.Fatalf("cursor shifted out of nested placeholder after leading mirror sync: active=%v head=%d", b3.snippetActive(), b3.view().Head())
	}

	// Adjacent touching mirror (${1:${2:key}}$1$0) does not swallow mirror text into active placeholder.
	b4, _ := testApp(t)
	acceptTestSnippet(t, b4, "adj", "${1:${2:key}}$1$0")
	b4.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	b4.paste("value")
	if got := b4.view().Doc.Buffer.String(); got != "valuevalue" {
		t.Fatalf("adjacent outer mirror sync = %q, want %q", got, "valuevalue")
	}
	if !b4.snippetActive() || b4.view().Head() != len("value") {
		t.Fatalf("cursor shifted after adjacent outer mirror sync: active=%v head=%d", b4.snippetActive(), b4.view().Head())
	}
}

func TestSnippetRedoRestoresSplitCoincidentMirrors(t *testing.T) {
	a, _ := testApp(t)
	acceptTestSnippet(t, a, "dup2", "fn($1$1,${2:n})$0")
	typeSnippetChars(a, "x")
	if got := a.view().Doc.Buffer.String(); got != "fn(xx,n)" {
		t.Fatalf("after typing x = %q, want %q", got, "fn(xx,n)")
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlZ, "", tcell.ModCtrl))
	if got := a.view().Doc.Buffer.String(); got != "fn(,n)" {
		t.Fatalf("after undo = %q, want %q", got, "fn(,n)")
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlY, "", tcell.ModCtrl))
	if got := a.view().Doc.Buffer.String(); got != "fn(xx,n)" {
		t.Fatalf("after redo = %q, want %q", got, "fn(xx,n)")
	}
	// Tab to $2 ("n") then Shift+Tab back to $1: both adjacent mirrors must keep separate spans [3,4] and [4,5].
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyBacktab, "", tcell.ModShift))
	if len(a.view().Selections) != 2 {
		t.Fatalf("expected 2 separate selections for $1 after redo+Tab+Shift+Tab, got %+v", a.view().Selections)
	}
	typeSnippetChars(a, "y")
	if got := a.view().Doc.Buffer.String(); got != "fn(yy,n)" {
		t.Fatalf("typing y after redo+Shift+Tab = %q, want %q", got, "fn(yy,n)")
	}
}
