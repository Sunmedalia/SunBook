package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/editor"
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

func TestSplitPaneInlayHintsCoverBothViewportsAndOutOfOrderResponses(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "split.go")
	insertSource(a, strings.Repeat("call(1)\n", 450))

	var (
		mu          sync.Mutex
		reqRanges   []lineRange
		releaseTop  = make(chan struct{})
		topEntered  = make(chan struct{}, 1)
		botReturned = make(chan struct{}, 1)
	)
	attachFakeLSP(t, a, map[string]any{"inlayHintProvider": true}, func(method string, raw json.RawMessage) (any, error) {
		if method != "textDocument/inlayHint" {
			return nil, nil
		}
		var params struct {
			Range lsp.Range `json:"range"`
		}
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		r := lineRange{start: params.Range.Start.Line, end: params.Range.End.Line}
		mu.Lock()
		reqRanges = append(reqRanges, r)
		mu.Unlock()

		var hints []lsp.InlayHint
		if r.start <= 15 && r.end >= 15 {
			select {
			case topEntered <- struct{}{}:
			default:
			}
			<-releaseTop
			hints = append(hints, lsp.InlayHint{
				Position: lsp.Position{Line: 15, Character: 5},
				Label:    "top:",
				Kind:     lsp.InlayHintKindParameter,
			})
		}
		if r.start <= 305 && r.end >= 305 {
			hints = append(hints, lsp.InlayHint{
				Position: lsp.Position{Line: 305, Character: 5},
				Label:    "bot:",
				Kind:     lsp.InlayHintKindParameter,
			})
			select {
			case botReturned <- struct{}{}:
			default:
			}
		}
		if r.start <= 385 && r.end >= 385 {
			hints = append(hints, lsp.InlayHint{
				Position: lsp.Position{Line: 385, Character: 5},
				Label:    "deep:",
				Kind:     lsp.InlayHintKindParameter,
			})
		}
		return hints, nil
	})

	// Two distant split panes render in the same draw frame.
	a.onInlayHintsViewport(d, []lineRange{{start: 10, end: 20}})
	a.onInlayHintsViewport(d, []lineRange{{start: 300, end: 310}})
	st := a.inlayHints[d]
	if st == nil || st.reqStart > 10 || st.reqEnd < 310 {
		t.Fatalf("request drops first visible viewport: %+v", st)
	}
	if len(st.reqRanges) != 2 {
		t.Fatalf("expected 2 disjoint padded ranges for distant splits, got %+v", st.reqRanges)
	}

	// Execute scheduled fetch; let bottom response finish BEFORE releasing top response.
	a.runScheduledInlayHints(time.Now().Add(time.Second))
	<-topEntered
	<-botReturned
	waitUpdates(t, a, func() bool {
		return len(d.Buffer.Marks().All(inlayHintNamespace)) == 1
	})
	close(releaseTop)
	waitUpdates(t, a, func() bool {
		cur := a.inlayHints[d]
		return cur != nil && cur.inFlight == 0 && len(d.Buffer.Marks().All(inlayHintNamespace)) == 2
	})

	gotLabels := func() map[string]bool {
		out := map[string]bool{}
		for _, m := range d.Buffer.Marks().All(inlayHintNamespace) {
			if iv, ok := m.Data.(editor.InlineVirtual); ok {
				out[iv.Text] = true
			}
		}
		return out
	}
	labels := gotLabels()
	if !labels["top:"] || !labels["bot:"] {
		t.Fatalf("expected both split-pane hints after out-of-order responses, got %+v", labels)
	}

	// Next frame: top split stays at [10..20] (already covered), bottom split scrolls to [380..390].
	// Top hint must be preserved without re-fetching [0..70].
	mu.Lock()
	beforeCount := len(reqRanges)
	mu.Unlock()
	a.highlightDrawFrame++
	a.onInlayHintsViewport(d, []lineRange{{start: 10, end: 20}})
	a.onInlayHintsViewport(d, []lineRange{{start: 380, end: 390}})
	a.runScheduledInlayHints(time.Now().Add(time.Second))
	waitUpdates(t, a, func() bool {
		cur := a.inlayHints[d]
		return cur != nil && cur.inFlight == 0 && gotLabels()["deep:"]
	})
	labels = gotLabels()
	if !labels["top:"] || !labels["deep:"] {
		t.Fatalf("scrolling second split dropped first split's hints: %+v", labels)
	}
	mu.Lock()
	newReqs := reqRanges[beforeCount:]
	mu.Unlock()
	if len(newReqs) != 1 || newReqs[0].start < 300 {
		t.Fatalf("expected only uncovered bottom range fetched, got %+v", newReqs)
	}
}

func TestCollapsedSoleDiagnosticStaysGoneAcrossEdits(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "diag.txt")
	insertSource(a, "bad rest")
	uri := lsp.URI(d.Path)
	a.diagnostics[uri] = lsp.Diagnostics{
		URI: uri,
		Diagnostics: []lsp.Diagnostic{{
			Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 3}},
			Severity: 1,
			Message:  "bad token",
		}},
	}
	if len(a.cachedDiagnostics(d).spans) != 1 {
		t.Fatal("expected initial diagnostic")
	}

	// Delete the entire diagnostic range when no other marks exist in the buffer.
	a.apply([]text.Edit{{Start: 0, End: 3}})
	if d.Buffer.Marks().HasMarks() {
		t.Fatal("expected buffer MarkSet to be empty after collapsing sole diagnostic")
	}
	if c := a.cachedDiagnostics(d); len(c.spans) != 0 {
		t.Fatalf("deleted diagnostic resurrected over unrelated text: %+v", c.spans)
	}

	// Subsequent edits under the same published batch must not resurrect it either.
	a.apply([]text.Edit{{Start: 0, End: 0, Text: "ok"}})
	if c := a.cachedDiagnostics(d); len(c.spans) != 0 {
		t.Fatalf("deleted diagnostic resurrected after subsequent edit: %+v", c.spans)
	}

	// Publishing a fresh diagnostic batch re-anchors normally.
	a.diagnostics[uri] = lsp.Diagnostics{
		URI: uri,
		Diagnostics: []lsp.Diagnostic{{
			Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 2}},
			Severity: 2,
			Message:  "fresh warning",
		}},
	}
	if c := a.cachedDiagnostics(d); len(c.spans) != 1 || c.spans[0].diag.Message != "fresh warning" {
		t.Fatalf("fresh diagnostic batch was not applied: %+v", c.spans)
	}
}

func TestNarrowViewportLeadingInlayKeepsSourceCursorAndClickConsistent(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.WordWrap = "on"
	insertSource(a, "Q")
	v := a.view()
	v.Set(0, false)
	p := a.activeEditorPane()
	gutter := a.gutter(v)
	p.BodyRect.W = gutter + a.editorScrollbarWidthForPane(p) + 3
	v.Doc.Buffer.Marks().ReplaceNamespace(inlayHintNamespace, buildInlayHintMarks(v.Doc.Buffer, []lsp.InlayHint{
		{Position: lsp.Position{}, Label: "XXXX"},
	}))

	a.drawEditorPane(p)
	got := screenRowSlice(a, p.BodyRect.X+gutter, p.BodyRect.Y, 3)
	if !strings.Contains(got, "Q") || got != "X…Q" {
		t.Fatalf("narrow 3-col viewport = %q, want %q with source Q visible", got, "X…Q")
	}
	if len(p.EditorRows) != 1 {
		t.Fatalf("expected 1 non-empty DisplayRow, got %+v", p.EditorRows)
	}
	// Cursor for byte 0 ('Q') must sit at visual col 2 (right on 'Q'), matching rendered cells.
	if col := editor.VisualColForOffset("Q", p.EditorRows[0], 0, a.docTabSize(v.Doc)); col != 2 {
		t.Fatalf("VisualColForOffset(0) = %d, want 2", col)
	}
	// Clicking truncated hint (cols 0..1) or 'Q' (col 2) maps to byte 0; col 3 maps to byte 1.
	for col := 0; col <= 2; col++ {
		if off := a.offsetAtPane(p, p.BodyRect.X+gutter+col, p.BodyRect.Y); off != 0 {
			t.Fatalf("click col %d mapped to %d, want 0", col, off)
		}
	}
	if off := a.offsetAtPane(p, p.BodyRect.X+gutter+3, p.BodyRect.Y); off != 1 {
		t.Fatalf("click col 3 mapped to %d, want 1", off)
	}

	// Width 1 reserves the single cell for 'Q' and omits the leading inlay completely.
	p.BodyRect.W = gutter + a.editorScrollbarWidthForPane(p) + 1
	a.drawEditorPane(p)
	if got1 := screenRowSlice(a, p.BodyRect.X+gutter, p.BodyRect.Y, 1); got1 != "Q" {
		t.Fatalf("narrow 1-col viewport = %q, want %q", got1, "Q")
	}
	if col := editor.VisualColForOffset("Q", p.EditorRows[0], 0, a.docTabSize(v.Doc)); col != 0 {
		t.Fatalf("1-col VisualColForOffset(0) = %d, want 0", col)
	}

	// 3-cell (U+2E3A) and 4-cell (U+2E3B) glyphs must also remain visible after a leading inlay.
	for _, tc := range []struct {
		glyph     string
		textWidth int
		wantCol   int
	}{
		{glyph: "\u2e3a", textWidth: 4, wantCol: 1},
		{glyph: "\u2e3b", textWidth: 5, wantCol: 1},
	} {
		a2, _ := testApp(t)
		a2.cfg.WordWrap = "on"
		insertSource(a2, tc.glyph)
		v2 := a2.view()
		v2.Set(0, false)
		p2 := a2.activeEditorPane()
		g2 := a2.gutter(v2)
		p2.BodyRect.W = g2 + a2.editorScrollbarWidthForPane(p2) + tc.textWidth
		v2.Doc.Buffer.Marks().ReplaceNamespace(inlayHintNamespace, buildInlayHintMarks(v2.Doc.Buffer, []lsp.InlayHint{
			{Position: lsp.Position{}, Label: "XX"},
		}))
		a2.drawEditorPane(p2)
		gotWide := screenRowSlice(a2, p2.BodyRect.X+g2, p2.BodyRect.Y, tc.textWidth)
		if !strings.Contains(gotWide, tc.glyph) {
			t.Fatalf("%d-col row hid wide source glyph %U: %q", tc.textWidth, []rune(tc.glyph)[0], gotWide)
		}
		if col := editor.VisualColForOffset(tc.glyph, p2.EditorRows[0], 0, a2.docTabSize(v2.Doc)); col != tc.wantCol {
			t.Fatalf("wide glyph %U VisualColForOffset(0) = %d, want %d", []rune(tc.glyph)[0], col, tc.wantCol)
		}
		if off := a2.offsetAtPane(p2, p2.BodyRect.X+g2+tc.wantCol, p2.BodyRect.Y); off != 0 {
			t.Fatalf("click on wide glyph %U mapped to %d, want 0", []rune(tc.glyph)[0], off)
		}
	}

	// Tabs inside LSP inlay hint labels must be normalized so non-zero column wrap,
	// rendering, cursor position, and click hit-testing all agree and never hide source text.
	atab, _ := testApp(t)
	atab.cfg.WordWrap = "on"
	insertSource(atab, "aQ")
	vtab := atab.view()
	ptab := atab.activeEditorPane()
	gtab := atab.gutter(vtab)
	vtab.Doc.Buffer.Marks().ReplaceNamespace(inlayHintNamespace, buildInlayHintMarks(vtab.Doc.Buffer, []lsp.InlayHint{
		{Position: lsp.Position{Character: 1}, Label: "abc\t"},
	}))
	// Width 6: "a" (1) + "abc " (4) + "Q" (1) fits on one row with Q at col 5.
	ptab.BodyRect.W = gtab + atab.editorScrollbarWidthForPane(ptab) + 6
	atab.drawEditorPane(ptab)
	if got := screenRowSlice(atab, ptab.BodyRect.X+gtab, ptab.BodyRect.Y, 6); got != "aabc Q" {
		t.Fatalf("width-6 tab hint rendered %q, want %q", got, "aabc Q")
	}
	if col := editor.VisualColForOffset("aQ", ptab.EditorRows[0], 1, atab.docTabSize(vtab.Doc)); col != 5 {
		t.Fatalf("width-6 tab hint VisualColForOffset(1) = %d, want 5", col)
	}
	if off := atab.offsetAtPane(ptab, ptab.BodyRect.X+gtab+5, ptab.BodyRect.Y); off != 1 {
		t.Fatalf("width-6 click on Q mapped to %d, want 1", off)
	}
	// Width 5: wraps cleanly onto row 1 ("abc Q") with click on row 1 col 4 -> byte 1 ('Q').
	ptab.BodyRect.W = gtab + atab.editorScrollbarWidthForPane(ptab) + 5
	atab.drawEditorPane(ptab)
	if len(ptab.EditorRows) != 2 {
		t.Fatalf("width-5 tab hint expected 2 wrapped rows, got %+v", ptab.EditorRows)
	}
	row0 := screenRowSlice(atab, ptab.BodyRect.X+gtab, ptab.BodyRect.Y, 5)
	row1 := screenRowSlice(atab, ptab.BodyRect.X+gtab, ptab.BodyRect.Y+1, 5)
	if !strings.HasPrefix(row0, "a") || row1 != "abc Q" {
		t.Fatalf("width-5 wrapped tab hint rendered %q | %q, want a | abc Q", row0, row1)
	}
	if off := atab.offsetAtPane(ptab, ptab.BodyRect.X+gtab+4, ptab.BodyRect.Y+1); off != 1 {
		t.Fatalf("width-5 wrapped click on Q mapped to %d, want 1", off)
	}
	if off := atab.offsetAtPane(ptab, ptab.BodyRect.X+gtab+5, ptab.BodyRect.Y+1); off != 2 {
		t.Fatalf("width-5 wrapped click after Q mapped to %d, want 2", off)
	}
}

func TestSplitPaneInlayPartialFailureRetriesBoundedAndStopsOnPermanentError(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "retry.go")
	insertSource(a, strings.Repeat("call(1)\n", 450))

	var (
		mu             sync.Mutex
		topRequests    int
		bottomRequests int
		bottomFailLeft = 1
		releaseBottom  = make(chan struct{})
	)
	defer func() {
		select {
		case <-releaseBottom:
		default:
			close(releaseBottom)
		}
	}()

	attachFakeLSP(t, a, map[string]any{"inlayHintProvider": true}, func(method string, raw json.RawMessage) (any, error) {
		if method != "textDocument/inlayHint" {
			return nil, nil
		}
		var params struct {
			Range lsp.Range `json:"range"`
		}
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		if params.Range.Start.Line > 100 {
			<-releaseBottom
			mu.Lock()
			bottomRequests++
			shouldFail := bottomFailLeft > 0
			if shouldFail {
				bottomFailLeft--
			}
			mu.Unlock()
			if shouldFail {
				return nil, errors.New("transient LSP error")
			}
			return []lsp.InlayHint{{Position: lsp.Position{Line: 305, Character: 5}, Label: "bot:"}}, nil
		}
		mu.Lock()
		topRequests++
		mu.Unlock()
		return []lsp.InlayHint{{Position: lsp.Position{Line: 15, Character: 5}, Label: "top:"}}, nil
	})

	top, bottom := []lineRange{{start: 10, end: 20}}, []lineRange{{start: 300, end: 310}}
	a.onInlayHintsViewport(d, top)
	a.onInlayHintsViewport(d, bottom)
	a.runScheduledInlayHints(time.Now().Add(time.Second))
	st := a.inlayHints[d]
	waitUpdates(t, a, func() bool { return st.inFlight == 1 && st.covered })

	// Redraw occurs while bottom is still in flight; then bottom fails with a transient error.
	a.highlightDrawFrame++
	a.onInlayHintsViewport(d, top)
	a.onInlayHintsViewport(d, bottom)
	a.repaint = false
	close(releaseBottom)
	waitUpdates(t, a, func() bool { return st.inFlight == 0 })

	if st.due.IsZero() {
		t.Fatalf("failed visible split was not scheduled for retry; covered=%+v desired=%+v", st.coveredRanges, st.desiredRanges)
	}
	if len(d.Buffer.Marks().All(inlayHintNamespace)) != 1 {
		t.Fatalf("expected successful top hint preserved during retry backoff, got %d marks", len(d.Buffer.Marks().All(inlayHintNamespace)))
	}

	// Advancing to the retry deadline retries ONLY the failed bottom segment and recovers it.
	a.runScheduledInlayHints(st.due.Add(time.Millisecond))
	waitUpdates(t, a, func() bool { return st.inFlight == 0 && len(d.Buffer.Marks().All(inlayHintNamespace)) == 2 })
	mu.Lock()
	gotTop, gotBot := topRequests, bottomRequests
	mu.Unlock()
	if gotTop != 1 || gotBot != 2 {
		t.Fatalf("unexpected request counts after partial retry: top=%d (want 1), bottom=%d (want 2)", gotTop, gotBot)
	}

	// Bounded retry cap: persistent transient errors stop after inlayHintRetryMaxCount retries.
	a2, _ := testApp(t)
	d2 := a2.view().Doc
	d2.Path = filepath.Join(a2.root, "cap.go")
	insertSource(a2, strings.Repeat("call(1)\n", 450))
	var capReqs int
	var capMu sync.Mutex
	attachFakeLSP(t, a2, map[string]any{"inlayHintProvider": true}, func(method string, raw json.RawMessage) (any, error) {
		if method != "textDocument/inlayHint" {
			return nil, nil
		}
		var params struct {
			Range lsp.Range `json:"range"`
		}
		_ = json.Unmarshal(raw, &params)
		if params.Range.Start.Line > 100 {
			capMu.Lock()
			capReqs++
			capMu.Unlock()
			return nil, errors.New("persistent transient error")
		}
		return []lsp.InlayHint{{Position: lsp.Position{Line: 15, Character: 5}, Label: "top:"}}, nil
	})
	a2.onInlayHintsViewport(d2, top)
	a2.onInlayHintsViewport(d2, bottom)
	a2.runScheduledInlayHints(time.Now().Add(time.Second))
	st2 := a2.inlayHints[d2]
	waitUpdates(t, a2, func() bool { return st2.inFlight == 0 })
	for i := 0; i < inlayHintRetryMaxCount+2 && !st2.due.IsZero(); i++ {
		a2.runScheduledInlayHints(st2.due.Add(time.Millisecond))
		waitUpdates(t, a2, func() bool { return st2.inFlight == 0 })
	}
	if !st2.due.IsZero() {
		t.Fatalf("expected bounded backoff to stop retrying after %d retries", inlayHintRetryMaxCount)
	}
	capMu.Lock()
	totalCapReqs := capReqs
	capMu.Unlock()
	if totalCapReqs != inlayHintRetryMaxCount+1 {
		t.Fatalf("bottom retry count = %d attempts, want %d (1 initial + %d retries)", totalCapReqs, inlayHintRetryMaxCount+1, inlayHintRetryMaxCount)
	}
	// Further redraws on the same version must not restart an infinite retry loop.
	a2.highlightDrawFrame++
	a2.onInlayHintsViewport(d2, top)
	a2.onInlayHintsViewport(d2, bottom)
	if !st2.due.IsZero() {
		t.Fatal("exhausted segment re-scheduled retry on redraw")
	}
	if len(d2.Buffer.Marks().All(inlayHintNamespace)) != 1 {
		t.Fatal("expected top hint preserved after bottom retries exhausted")
	}

	// Permanent JSON-RPC error (MethodNotFound) must NOT retry at all.
	a3, _ := testApp(t)
	d3 := a3.view().Doc
	d3.Path = filepath.Join(a3.root, "perm.go")
	insertSource(a3, strings.Repeat("call(1)\n", 100))
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	var permReqs int
	var permMu sync.Mutex
	srv := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.AsyncHandler(jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		if req.Method == "initialize" {
			return map[string]any{"capabilities": map[string]any{"inlayHintProvider": true}}, nil
		}
		if req.Method == "textDocument/inlayHint" {
			permMu.Lock()
			permReqs++
			permMu.Unlock()
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "method not found"}
		}
		return nil, nil
	})))
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		_ = serverConn.Close()
	})
	c3, err := lsp.StartStream(ctx, a3.root, config.Server{Command: "fake-lsp"}, clientConn, nil, nil, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c3.Close)
	a3.bindTestLSP(d3, "test", c3)
	a3.onInlayHintsViewport(d3, top)
	a3.runScheduledInlayHints(time.Now().Add(time.Second))
	st3 := a3.inlayHints[d3]
	waitUpdates(t, a3, func() bool { return st3.inFlight == 0 })
	if !st3.due.IsZero() {
		t.Fatal("permanent MethodNotFound error scheduled retry")
	}
	a3.highlightDrawFrame++
	a3.onInlayHintsViewport(d3, top)
	if !st3.due.IsZero() {
		t.Fatal("permanent MethodNotFound error re-scheduled on redraw")
	}
	permMu.Lock()
	if permReqs != 1 {
		t.Fatalf("permanent error sent %d requests, want 1", permReqs)
	}
	permMu.Unlock()
}

func BenchmarkPaintUnwrappedLongLineWithHints(b *testing.B) {
	a, _ := testApp(b)
	a.cfg.WordWrap = "off"
	line := strings.Repeat("x", 1<<20)
	insertSource(a, line)
	d := a.view().Doc
	d.Buffer.Marks().ReplaceNamespace(inlayHintNamespace, buildInlayHintMarks(d.Buffer, []lsp.InlayHint{
		{Position: lsp.Position{Character: 0}, Label: "first:"},
		{Position: lsp.Position{Character: len(line)}, Label: "last:"},
	}))
	p := a.activeEditorPane()
	a.drawEditorPane(p)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a.drawEditorPane(p)
	}
}
