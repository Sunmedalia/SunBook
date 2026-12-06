package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

func TestInlayHintsRenderClickShiftAndToggle(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":4}`), 0600); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "foo(42)\nbar()\n")
	a.view().Set(0, false)

	// Anchor a parameter inlay hint right before "42" (line 0, char 4).
	marks := buildInlayHintMarks(d.Buffer, []lsp.InlayHint{{
		Position:     lsp.Position{Line: 0, Character: 4},
		Label:        "n:",
		Kind:         lsp.InlayHintKindParameter,
		PaddingRight: true,
	}})
	d.Buffer.Marks().ReplaceNamespace(inlayHintNamespace, marks)
	a.draw()

	r := a.rects[0]
	row0 := screenRowText(a, r.Y)
	if !strings.Contains(row0, "foo(n: 42)") {
		t.Fatalf("expected rendered row to contain inlay hint 'foo(n: 42)', got %q", strings.TrimSpace(row0))
	}

	// Clicking inside the inlay hint ("n: " at cols 4..6) must snap to byte 4 ('4').
	gutter := a.gutter(a.view())
	if off := a.offsetAt(0, r.X+gutter+5, r.Y); off != 4 {
		t.Fatalf("click inside inlay hint mapped to %d, want 4", off)
	}
	// Clicking on '2' (shifted by 3 cols from 5 -> 8) must map to byte 5.
	if off := a.offsetAt(0, r.X+gutter+8, r.Y); off != 5 {
		t.Fatalf("click on shifted '2' mapped to %d, want 5", off)
	}

	// Insert a line above: inlay hint mark must shift to line 1 automatically without flickering.
	a.apply([]text.Edit{{Start: 0, End: 0, Text: "// header\n"}})
	a.draw()
	row1 := screenRowText(a, r.Y+1)
	if !strings.Contains(row1, "foo(n: 42)") {
		t.Fatalf("inlay hint did not shift with edit above it; row 1 = %q", strings.TrimSpace(row1))
	}

	// Toggle off persists to config.json and clears rendered hints.
	a.toggleInlayHints()
	if a.inlayHintsEnabled() {
		t.Fatal("expected inlay hints disabled after toggle")
	}
	loaded, err := config.Load(a.cfg.FilePath)
	if err != nil || loaded.InlayHintsEnabled() {
		t.Fatalf("persisted InlayHintsEnabled = %v, err=%v", loaded.InlayHintsEnabled(), err)
	}
	a.draw()
	if got := screenRowText(a, r.Y+1); strings.Contains(got, "n: ") {
		t.Fatalf("expected inlay hint hidden after toggle off, got %q", strings.TrimSpace(got))
	}
}

func TestDiagnosticsAndJumpListTrackEditsViaMarkSet(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "diag.go")
	insertSource(a, "package p\nvar bad = 1\nvar ok = 2\n")

	// Publish diagnostic on line 1 ("bad") and populate cache/marks.
	uri := lsp.URI(d.Path)
	a.diagnostics[uri] = lsp.Diagnostics{
		URI: uri,
		Diagnostics: []lsp.Diagnostic{{
			Range:    lsp.Range{Start: lsp.Position{Line: 1, Character: 4}, End: lsp.Position{Line: 1, Character: 7}},
			Severity: 1,
			Message:  "unused bad",
		}},
	}
	c0 := a.cachedDiagnostics(d)
	if !c0.row(1).marker {
		t.Fatal("expected diagnostic marker on line 1 before edit")
	}

	// Record jump location at line 2 ("var ok = 2"), then jump to line 0.
	a.view().Set(d.Buffer.LineStart(2)+4, false)
	origin, hasOrigin := a.currentJumpLocation()
	a.view().Set(0, false)
	a.recordJumpFrom(origin, hasOrigin)

	// Insert 2 lines at the top of the file.
	a.apply([]text.Edit{{Start: 0, End: 0, Text: "// one\n// two\n"}})

	// Diagnostics must NOT vanish on edit; marker & inline message shift from line 1 -> line 3.
	c1 := a.cachedDiagnostics(d)
	if c1.row(1).marker || !c1.row(3).marker {
		t.Fatalf("expected diagnostic to shift from row 1 to row 3; row1=%v row3=%v", c1.row(1).marker, c1.row(3).marker)
	}
	if diag, ok := c1.highestForRow(3); !ok || diag.Message != "unused bad" {
		t.Fatalf("highestForRow(3) = %+v, %v", diag, ok)
	}

	// Jump back must land on shifted line 4 ("ok") instead of stale line 2.
	a.jumpBack()
	gotRow, gotCol := d.Buffer.Position(a.view().Head())
	if gotRow != 4 || gotCol != 4 {
		t.Fatalf("jumpBack landed on (%d, %d), want (4, 4)", gotRow, gotCol)
	}
}
