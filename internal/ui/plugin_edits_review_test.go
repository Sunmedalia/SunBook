package ui

import (
	"testing"

	"sunbook/internal/text"
)

func TestDiffLineEditsAndSelectiveHunkAcceptReject(t *testing.T) {
	source := "line1\nline2\nline3\nline4\nline5\n"
	target := "LINE1\nline2\nline3\nline4\nLINE5\n"
	hunks := reviewablePluginEdits(source, []text.Edit{{Start: 0, End: len(source), Text: target}})
	if len(hunks) != 2 {
		t.Fatalf("expected 2 independent hunks from whole-file edit, got %d: %+v", len(hunks), hunks)
	}
	if got := pluginEditedText(source, hunks); got != target {
		t.Fatalf("reconstructed %q != %q", got, target)
	}

	a, _ := testApp(t)
	insertSource(a, source)
	d := a.view().Doc
	out := &pluginOutcome{
		name:    "Formatter",
		doc:     d,
		buffer:  d.Buffer,
		version: d.Buffer.Version,
		edits:   []text.Edit{{Start: 0, End: len(source), Text: target}},
	}
	a.lastPluginResult = out
	a.openPluginEditReview(out)
	if a.modal == nil || len(a.modal.Items) != 5 {
		t.Fatalf("expected 5 items (apply + 2 hunks + toggle all + cancel), got %+v", a.modal)
	}

	// Deselect Hunk 2 (index 2 -> item index 2 is Hunk 2 because 0=Apply, 1=Hunk1, 2=Hunk2).
	a.modal.Selected = 2
	a.modalAccept()
	// Now apply selected (item 0): only Hunk 1 should be applied!
	a.modal.Selected = 0
	a.modalAccept()

	want := "LINE1\nline2\nline3\nline4\nline5\n"
	if got := d.Buffer.String(); got != want {
		t.Fatalf("after selective apply = %q, want %q", got, want)
	}
	// Single-step undo restores original completely.
	if !a.view().Undo(false) || d.Buffer.String() != source {
		t.Fatalf("selective hunk apply not single-step undoable: %q", d.Buffer.String())
	}
}
