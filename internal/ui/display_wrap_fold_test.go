package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/config"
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
