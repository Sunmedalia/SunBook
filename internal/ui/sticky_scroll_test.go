package ui

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/text"
)

func buildLargeGoStickySource(bodyLines int) string {
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	sb.WriteString("func Outer() {\n")
	sb.WriteString("\tinner := func() {\n")
	for i := 0; i < bodyLines; i++ {
		sb.WriteString(fmt.Sprintf("\t\tval := %d // 中文注释 line %d\n", i, i))
	}
	sb.WriteString("\t}\n")
	sb.WriteString("\tinner()\n")
	sb.WriteString("}\n")
	return sb.String()
}

func waitSyntaxParsed(t *testing.T, a *App) {
	t.Helper()
	d := a.view().Doc
	a.runHighlight(d)
	waitUIUntil(t, a, 3*time.Second, func() bool {
		st := a.syntaxDocs[d]
		return st != nil && st.doc != nil && st.docVersion == d.Buffer.Version && !a.highlightRunning[d]
	})
}

func TestStickyScrollRenderJumpRevealAndCopyMode(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, buildLargeGoStickySource(260))
	waitSyntaxParsed(t, a)

	v := a.view()
	p := a.activeEditorPane()

	// At top of file (v.Top = 0), Outer header is visible -> 0 sticky lines.
	v.Top = 0
	a.draw()
	if len(p.StickyLines) != 0 {
		t.Fatalf("expected 0 sticky lines at top of file, got %+v", p.StickyLines)
	}

	// Scroll deep (> 200 lines past viewport highlight margin!) into inner func.
	v.Top = 240
	v.Set(d.Buffer.LineStart(245), false)
	a.draw()
	if len(p.StickyLines) != 2 {
		t.Fatalf("expected 2 sticky lines (Outer + inner), got %+v", p.StickyLines)
	}
	if p.StickyLines[0].LogicalRow != 2 || p.StickyLines[1].LogicalRow != 3 {
		t.Fatalf("unexpected sticky logical rows: %+v", p.StickyLines)
	}

	// Cross-viewport syntax spans for line 2 (>200 lines above v.Top=240) must be populated and cached.
	spans := a.stickyLineSpans(d, 2)
	if len(spans) == 0 {
		t.Fatalf("expected cross-viewport Tree-sitter syntax spans for sticky header line 2")
	}

	// Verify Copy Mode editorContentRect excludes the 2 sticky header rows.
	cr := a.editorContentRect(p)
	if cr.Y != p.BodyRect.Y+2 || cr.H != p.BodyRect.H-2 {
		t.Fatalf("editorContentRect did not offset by sticky rows: cr=%+v body=%+v sticky=%d", cr, p.BodyRect, len(p.StickyLines))
	}

	// Verify reveal() top-margin compensation: move cursor onto row 240 (covered by sticky row 0)
	// and call reveal() -> v.Top must scroll up so cursor is below the sticky header!
	v.Top = 240
	v.Set(d.Buffer.LineStart(240), false)
	a.reveal()
	if v.Top > 238 {
		t.Fatalf("reveal() failed to scroll up for sticky header compensation: v.Top=%d (want <= 238)", v.Top)
	}

	// Click first sticky line (Outer at line 2) -> jumps to line 2 and records jumplist!
	v.Top = 240
	v.Set(d.Buffer.LineStart(245), false)
	a.draw()
	click(a, p.BodyRect.X+a.gutter(v)+2, p.StickyLines[0].Y)
	row, _ := d.Buffer.Position(v.Head())
	if row != 2 {
		t.Fatalf("clicking sticky row 0 jumped to row %d, want 2", row)
	}
	// Jump Back returns to line 245!
	a.jumpBack()
	backRow, _ := d.Buffer.Position(v.Head())
	if backRow != 245 {
		t.Fatalf("jumpBack after sticky click returned to row %d, want 245", backRow)
	}

	// Boundary oscillation check around closing '}' (lines 264, 265, 266):
	// Must monotonically peel off without panic or negative/invalid rows.
	for top := 260; top <= 267; top++ {
		v.Top = top
		a.draw()
		if len(p.StickyLines) > a.cfg.EffectiveStickyScrollMaxLines() {
			t.Fatalf("sticky lines exceeded max at top=%d: %d", top, len(p.StickyLines))
		}
	}

	// Terminal-default + ASCII rendering works cleanly.
	v.Top = 240
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.cfg.ActivityIcons = "ascii"
	a.draw()

	// Toggle off persists to config.json and clears StickyLines.
	a.toggleStickyScroll()
	if a.cfg.StickyScrollEnabled() {
		t.Fatal("expected stickyScroll disabled after toggle")
	}
	a.draw()
	if len(p.StickyLines) != 0 {
		t.Fatalf("expected 0 sticky lines when disabled, got %d", len(p.StickyLines))
	}
	loaded, err := config.Load(a.cfg.FilePath)
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if loaded.StickyScrollEnabled() {
		t.Fatal("expected persisted stickyScroll=false")
	}
}

func TestStickyScrollSkipsNonTreeSitterFilesAndFoldedHeaders(t *testing.T) {
	// Non-Tree-sitter plain text file must NEVER guess scopes by indentation.
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "notes.txt")
	insertSource(a, "Section:\n"+strings.Repeat("    indented line\n", 80))
	a.view().Top = 40
	a.draw()
	if len(a.activeEditorPane().StickyLines) != 0 {
		t.Fatalf("plain text file unexpectedly showed sticky lines: %+v", a.activeEditorPane().StickyLines)
	}

	// Folded outer scope header must not stick if hidden inside another fold.
	b, _ := testApp(t)
	bd := b.view().Doc
	bd.Path = filepath.Join(b.root, "fold.go")
	insertSource(b, buildLargeGoStickySource(60))
	waitSyntaxParsed(t, b)
	// Fold line 2..20 so line 3 (`inner := func() {`) is hidden inside fold.
	b.view().Folds.Fold(2, 20)
	b.view().Top = 30
	b.draw()
	for _, sr := range b.activeEditorPane().StickyLines {
		if b.view().Folds.IsHidden(sr.LogicalRow) {
			t.Fatalf("sticky scroll stuck a folded/hidden header line %d", sr.LogicalRow)
		}
	}
}

func TestStickyScrollSoftWrapEditShiftAndMaxLinesSetting(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "wrap.go")

	// Long function signature that wraps across multiple display rows when WordWrap is on.
	longSig := "func VeryLongSignature(" + strings.Repeat("paramName int, ", 12) + "last int) {\n"
	src := "package main\n\n" + longSig + strings.Repeat("\tx := 1\n", 40) + "}\n"
	insertSource(a, src)
	waitSyntaxParsed(t, a)

	a.cfg.WordWrap = "on"
	v := a.view()
	p := a.activeEditorPane()
	// TopLogical = 2 (the signature line), TopSubRow = 1 (continuation row at top of viewport).
	v.Top = 2
	v.TopSubRow = 1
	a.draw()
	if len(p.StickyLines) != 1 || p.StickyLines[0].LogicalRow != 2 {
		t.Fatalf("expected wrapped signature continuation to stick line 2, got %+v", p.StickyLines)
	}

	// Edit-shift anti-flicker: simulate async reparse running while inserting 2 newlines above line 2.
	st := a.syntaxDocs[d]
	if st == nil || len(st.lastStickyScopes) == 0 {
		t.Fatal("expected cached lastStickyScopes")
	}
	st.doc = nil
	a.highlightRunning[d] = true
	a.apply([]text.Edit{{Start: 0, End: 0, Text: "// top1\n// top2\n"}})
	if st.lastStickyScopes[0].StartLine != 4 {
		t.Fatalf("edit-shift did not move cached sticky StartLine from 2 -> 4, got %+v", st.lastStickyScopes)
	}
	delete(a.highlightRunning, d)

	// Settings submenu & setStickyScrollMaxLines persists to config.json.
	a.stickyScrollSettingsMenu()
	if a.modal == nil || a.modal.Title != "Sticky Scroll" || len(a.modal.Items) != 9 {
		t.Fatalf("unexpected sticky scroll settings menu: %+v", a.modal)
	}
	a.setStickyScrollMaxLines(6)
	if a.cfg.EffectiveStickyScrollMaxLines() != 6 {
		t.Fatalf("EffectiveStickyScrollMaxLines = %d, want 6", a.cfg.EffectiveStickyScrollMaxLines())
	}
	loaded, err := config.Load(a.cfg.FilePath)
	if err != nil || loaded.EffectiveStickyScrollMaxLines() != 6 {
		t.Fatalf("persisted stickyScrollMaxLines = %d, err=%v", loaded.EffectiveStickyScrollMaxLines(), err)
	}
}
