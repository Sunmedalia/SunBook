package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/text"
)

func TestWordWrapToggleRenderClickAndPersistence(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":4}`), 0600); err != nil {
		t.Fatal(err)
	}
	longLine := strings.Repeat("word ", 40) + "TAIL"
	insertSource(a, longLine+"\nsecond\n")

	a.toggleWordWrap()
	if a.cfg.WordWrap != "on" {
		t.Fatalf("WordWrap = %q, want on", a.cfg.WordWrap)
	}
	loaded, err := config.Load(a.cfg.FilePath)
	if err != nil || loaded.WordWrap != "on" {
		t.Fatalf("persisted WordWrap = %q err=%v", loaded.WordWrap, err)
	}

	a.draw()
	rows := a.editorRows[0]
	if len(rows) < 3 || rows[0].LogicalRow != 0 || !rows[1].Continuation || rows[1].LogicalRow != 0 {
		t.Fatalf("expected wrapped continuation rows for long line, got %+v", rows[:min(4, len(rows))])
	}

	// Clicking on the wrapped continuation row must land inside logical line 0 at rows[1].StartByte.
	r := a.rects[0]
	gutter := a.gutter(a.view())
	click(a, r.X+gutter, r.Y+1)
	if got := a.view().Head(); got != rows[1].StartByte {
		t.Fatalf("wrapped click offset = %d, want %d", got, rows[1].StartByte)
	}

	a.toggleWordWrap()
	if a.cfg.WordWrap != "off" {
		t.Fatalf("WordWrap after second toggle = %q, want off", a.cfg.WordWrap)
	}
}

func TestCodeFoldingASTIndentNavigationAndAutoUnfold(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "fold.go")
	insertSource(a, "package main\n\nfunc alpha() {\n\tx := 1\n\ty := 2\n}\n\nfunc beta() {}\n")
	// Populate AST folds through incremental syntax worker.
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

	// Put cursor inside func alpha (line 3) and fold.
	a.view().Set(d.Buffer.LineStart(3), false)
	a.toggleFold()
	if !a.view().Folds.IsHidden(3) || !a.view().Folds.IsHidden(5) {
		t.Fatalf("expected lines 3..5 folded, got %+v", a.view().Folds.Folds)
	}
	// Cursor should have moved to fold header line 2.
	if row, _ := d.Buffer.Position(a.view().Head()); row != 2 {
		t.Fatalf("cursor after folding = line %d, want 2", row)
	}

	a.draw()
	// Row 2 renders with fold marker '▸' in gutter, and next visible row skips to line 6.
	rows := a.editorRows[0]
	if len(rows) < 4 || rows[2].LogicalRow != 2 || rows[2].FoldedLines != 3 || rows[3].LogicalRow != 6 {
		t.Fatalf("unexpected display rows after fold: %+v", rows[:min(5, len(rows))])
	}

	// Moving cursor down from line 2 must skip hidden lines 3..5 and land on line 6.
	a.view().Move(0, 1, false, false, a.cfg.TabSize)
	if row, _ := d.Buffer.Position(a.view().Head()); row != 6 {
		t.Fatalf("down arrow across fold landed on line %d, want 6", row)
	}

	// Jumping directly to hidden line 4 + reveal() must auto-unfold.
	a.view().Set(d.Buffer.LineStart(4), false)
	a.reveal()
	if a.view().Folds.IsHidden(4) {
		t.Fatal("reveal did not auto-unfold containing fold")
	}

	// UnfoldAll clears any active folds.
	a.view().Set(d.Buffer.LineStart(2), false)
	a.toggleFold()
	a.unfoldAll()
	if len(a.view().Folds.Folds) != 0 {
		t.Fatalf("unfoldAll left folds: %+v", a.view().Folds.Folds)
	}
}

func TestSoftWrapSubRowRevealAndFoldRemapInUI(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.WordWrap = "on"
	// Create a long line that wraps into many visual rows taller than a short viewport.
	longLine := strings.Repeat("abcdefghi ", 80) + "END"
	insertSource(a, longLine+"\nsecond line\n")
	a.draw()

	// Move cursor to the end of line 0 and reveal: TopSubRow must advance so cursor is visible.
	d := a.view().Doc
	a.view().Set(d.Buffer.LineEnd(0), false)
	a.reveal()
	a.draw()
	if a.view().Top != 0 || a.view().TopSubRow <= 0 {
		// Only assert TopSubRow > 0 if the line wrapped taller than viewport height.
		ed := a.activeEditorPane()
		if ed != nil && len(ed.EditorRows) > 0 && ed.EditorRows[len(ed.EditorRows)-1].LogicalRow == 0 {
			t.Fatalf("expected TopSubRow > 0 when revealing end of tall wrapped line, got top=%d sub=%d", a.view().Top, a.view().TopSubRow)
		}
	}

	// Fold remapping across edits above the fold.
	a.cfg.WordWrap = "off"
	a.view().Top, a.view().TopSubRow = 0, 0
	d.Buffer = a.view().Doc.Buffer
	insertSource(a, "top\nfunc f() {\n\treturn\n}\n")
	a.view().Folds.UnfoldAll()
	if !a.view().Folds.Fold(1, 3) {
		t.Fatal("Fold(1, 3) failed")
	}
	// Insert two lines above the fold header.
	a.view().Set(0, false)
	a.apply([]text.Edit{{Start: 0, End: 0, Text: "// a\n// b\n"}})
	if len(a.view().Folds.Folds) != 1 || a.view().Folds.Folds[0].StartLine != 3 || a.view().Folds.Folds[0].EndLine != 5 {
		t.Fatalf("fold did not remap after edit above it: %+v", a.view().Folds.Folds)
	}
}

func TestDirtyInlineBlamePreservesLineMapping(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "blame.go")
	insertSource(a, "line0\nline1\nline2\n")
	a.git.Root = a.root
	a.git.Head = "abc1234"
	ux := a.ensureGitUX()
	ux.blameEnabled = true
	now := time.Now().Add(-2 * time.Hour)
	ux.blameDocs[d] = &gitBlameDoc{
		root:          a.root,
		relPath:       "blame.go",
		head:          "abc1234",
		saveGen:       d.SaveGeneration(),
		buffer:        d.Buffer,
		bufferVersion: d.Buffer.Version,
		trackedVer:    d.Buffer.Version,
		loaded:        true,
		lines: []gitservice.BlameLine{
			{Hash: "11111111", Author: "Alice", AuthorTime: now, Summary: "first"},
			{Hash: "22222222", Author: "Bob", AuthorTime: now, Summary: "second"},
			{Hash: "33333333", Author: "Carol", AuthorTime: now, Summary: "third"},
		},
		tracker: editor.NewLineTracker(d.Buffer.LineCount()),
	}

	// Insert 2 new lines at line 0 without saving.
	a.apply([]text.Edit{{Start: 0, End: 0, Text: "// new0\n// new1\n"}})
	if got := a.editorInlineBlameText(d, 0, gitservice.GutterDiff{}); got != "Uncommitted changes" {
		t.Fatalf("new row 0 blame = %q, want Uncommitted changes", got)
	}
	if got := a.editorInlineBlameText(d, 3, gitservice.GutterDiff{}); !strings.Contains(got, "Bob") {
		t.Fatalf("shifted row 3 (orig line 1) blame = %q, want Bob", got)
	}
	if got := a.editorInlineBlameText(d, 4, gitservice.GutterDiff{}); !strings.Contains(got, "Carol") {
		t.Fatalf("shifted row 4 (orig line 2) blame = %q, want Carol", got)
	}
}
