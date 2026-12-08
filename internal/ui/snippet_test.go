package ui

import (
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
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
