package ui

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

func makeLargeGoSource(lines int) string {
	var sb strings.Builder
	sb.Grow(lines * 48)
	sb.WriteString("package big\n\n")
	for i := 0; i < lines-2; i++ {
		fmt.Fprintf(&sb, "func fn%d(x int) int { return x + %d }\n", i, i)
	}
	return sb.String()
}

func assertSpansWithinRange(t *testing.T, hl highlights) {
	t.Helper()
	if hl.Start < 0 || hl.End < hl.Start {
		t.Fatalf("invalid highlight coverage [%d, %d)", hl.Start, hl.End)
	}
	for i, sp := range hl.Spans {
		if sp.Start < hl.Start || sp.End > hl.End || sp.End <= sp.Start {
			t.Fatalf("span[%d]=%+v outside coverage [%d, %d)", i, sp, hl.Start, hl.End)
		}
		if i > 0 && sp.Start < hl.Spans[i-1].End {
			t.Fatalf("overlapping/unsorted spans: %+v vs %+v", hl.Spans[i-1], sp)
		}
	}
}

func hasSpanCoveringOffset(spans []tokenSpan, off int) bool {
	for _, sp := range spans {
		if sp.Start <= off && off < sp.End {
			return true
		}
	}
	return false
}

func TestViewportHighlightLargeFileInitialAndScrollRequery(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "big.go")
	src := makeLargeGoSource(20000)
	insertSource(a, src)

	a.scheduleHighlight(d)
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

	b := d.Buffer
	hl := a.highlight[d]
	if hl.Start != 0 {
		t.Fatalf("initial viewport highlight Start = %d, want 0", hl.Start)
	}
	if hl.End <= b.LineStart(200) || hl.End >= b.Len()/4 {
		t.Fatalf("initial viewport highlight End = %d (file len = %d), expected bounded viewport+margin range", hl.End, b.Len())
	}
	if len(hl.Spans) == 0 {
		t.Fatal("expected non-empty initial spans")
	}
	assertSpansWithinRange(t, hl)
	if !hasSpanCoveringOffset(hl.Spans, 0) {
		t.Fatal("expected span covering 'package' at offset 0")
	}

	st := a.syntaxDocs[d]
	if st == nil || st.doc == nil {
		t.Fatal("expected parsed syntax.Document after initial highlight")
	}
	origDoc := st.doc
	if st.parseCount != 1 {
		t.Fatalf("initial parseCount = %d, want 1", st.parseCount)
	}
	origFolds := len(st.folds)
	origSymbols := len(st.symbols)

	// Scroll far past initial coverage; draw must not panic and must schedule
	// a query-only highlight without reparsing.
	targetRow := 15000
	a.view().Top = targetRow
	a.draw()
	if a.highlightDue[d].IsZero() {
		t.Fatal("scrolling outside highlight coverage did not schedule range requery")
	}
	a.flushHighlights()
	waitUpdates(t, a, func() bool {
		cur := a.highlight[d]
		return cur.Version == b.Version && cur.Start <= b.LineStart(targetRow) && cur.End >= b.LineEnd(targetRow)
	})

	hl2 := a.highlight[d]
	assertSpansWithinRange(t, hl2)
	if hl2.Start == 0 || hl2.End >= b.Len() {
		t.Fatalf("scrolled highlight [%d, %d) should stay bounded inside file len %d", hl2.Start, hl2.End, b.Len())
	}
	if !hasSpanCoveringOffset(hl2.Spans, b.LineStart(targetRow)) {
		t.Fatalf("expected highlighted keyword span at scrolled row %d (offset %d)", targetRow, b.LineStart(targetRow))
	}
	if st.doc != origDoc {
		t.Fatal("scroll requery replaced syntax.Document instead of reusing it")
	}
	if st.parseCount != 1 {
		t.Fatalf("scroll requery reparsed document: parseCount = %d, want 1", st.parseCount)
	}
	if len(st.folds) != origFolds || len(st.symbols) != origSymbols {
		t.Fatalf("scroll requery altered folds/symbols: folds=%d/%d symbols=%d/%d", len(st.folds), origFolds, len(st.symbols), origSymbols)
	}
}

func TestViewportHighlightScrollWhileWorkerRunning(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "scroll_race.go")
	insertSource(a, makeLargeGoSource(5000))

	a.scheduleHighlight(d)
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

	st := a.syntaxDocs[d]
	origDoc := st.doc
	b := d.Buffer

	// Start a range-only worker for row 2000.
	a.view().Top = 2000
	a.draw()
	a.flushHighlights()
	if !a.highlightRunning[d] {
		t.Fatal("expected range worker to be running")
	}
	if st.doc != nil {
		t.Fatal("expected tree ownership transferred to worker while running")
	}

	// While that worker owns st.doc, jump to row 4500 and render.
	// Must not panic, must not touch st.doc, and must queue follow-up.
	a.view().Top = 4500
	a.draw()
	if !st.rangePending {
		t.Fatal("expected rangePending while worker is in flight")
	}

	// Drain first worker completion.
	nextThemeUpdate(t, a)()
	if a.highlightRunning[d] {
		t.Fatal("highlightRunning still set after worker callback")
	}
	if st.doc != origDoc || st.parseCount != 1 {
		t.Fatalf("unexpected tree replacement or reparse after first worker: sameDoc=%v parseCount=%d", st.doc == origDoc, st.parseCount)
	}
	if a.highlightDue[d].IsZero() {
		t.Fatal("expected follow-up range requery queued for row 4500")
	}

	// Run queued follow-up range-only worker.
	a.flushHighlights()
	waitUpdates(t, a, func() bool {
		cur := a.highlight[d]
		return cur.Start <= b.LineStart(4500) && cur.End >= b.LineEnd(4500)
	})
	assertSpansWithinRange(t, a.highlight[d])
	if !hasSpanCoveringOffset(a.highlight[d].Spans, b.LineStart(4500)) {
		t.Fatal("expected span covering row 4500 after follow-up requery")
	}
	if st.doc != origDoc || st.parseCount != 1 {
		t.Fatalf("follow-up requery reparsed document: sameDoc=%v parseCount=%d", st.doc == origDoc, st.parseCount)
	}
}

func TestViewportHighlightIncrementalEditAndStaleRejection(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "edit.go")
	insertSource(a, makeLargeGoSource(3000))

	a.scheduleHighlight(d)
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

	st := a.syntaxDocs[d]
	origDoc := st.doc
	if st.parseCount != 1 {
		t.Fatalf("parseCount = %d, want 1", st.parseCount)
	}

	// Scroll to row 1500 and do a query-only refresh first.
	a.view().Top = 1500
	a.draw()
	a.flushHighlights()
	waitUpdates(t, a, func() bool {
		cur := a.highlight[d]
		return cur.Start <= d.Buffer.LineStart(1500) && cur.End >= d.Buffer.LineEnd(1500)
	})
	if st.parseCount != 1 {
		t.Fatalf("scroll changed parseCount to %d, want 1", st.parseCount)
	}

	// Edit at row 1500: spans shift immediately, debounce is preserved across draw().
	editPos := d.Buffer.LineStart(1500)
	a.view().Set(editPos, false)
	if !a.apply([]text.Edit{{Start: editPos, End: editPos, Text: "// edited\n"}}) {
		t.Fatal("apply edit failed")
	}
	dueAfterEdit := a.highlightDue[d]
	if dueAfterEdit.IsZero() || !dueAfterEdit.After(time.Now()) {
		t.Fatalf("expected debounced highlightDue after edit, got %v", dueAfterEdit)
	}
	a.draw()
	if !a.highlightDue[d].Equal(dueAfterEdit) {
		t.Fatal("draw bypassed edit debounce while pendingEdits existed")
	}

	// Flush incremental update and verify tree was updated incrementally in place.
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return !a.highlightRunning[d] && st.parseCount == 2 })
	if st.doc != origDoc {
		t.Fatal("incremental edit did not reuse syntax.Document")
	}
	hl := a.highlight[d]
	if hl.Version != d.Buffer.Version {
		t.Fatalf("highlight version = %d, want %d", hl.Version, d.Buffer.Version)
	}
	assertSpansWithinRange(t, hl)
	if !hasSpanCoveringOffset(hl.Spans, editPos) {
		t.Fatal("expected comment span at newly inserted '// edited' line")
	}

	// Stale rejection A: version advances while worker is in flight.
	a.runHighlight(d)
	staleVerCB := nextThemeUpdate(t, a)
	prevVersion := d.Buffer.Version
	if !a.apply([]text.Edit{{Start: editPos, End: editPos, Text: "// second\n"}}) {
		t.Fatal("second apply failed")
	}
	staleVerCB()
	if a.highlight[d].Version == prevVersion {
		t.Fatal("stale version highlight overwrote shifted highlight")
	}

	// Drain catch-up highlight so state is clean before next stale test.
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return !a.highlightRunning[d] && a.highlight[d].Version == d.Buffer.Version })

	// Stale rejection B: buffer replaced with a new Buffer carrying the same Version.
	a.runHighlight(d)
	staleBufCB := nextThemeUpdate(t, a)
	reloaded := text.New("package reloaded\nfunc fresh() {}\n")
	reloaded.Version = d.Buffer.Version
	d.Buffer = reloaded
	delete(a.highlight, d)
	staleBufCB()
	if _, ok := a.highlight[d]; ok {
		t.Fatal("stale highlight from replaced Buffer pointer was not discarded")
	}

	// Stale rejection C: themeSeq changes while worker is in flight.
	a.runHighlight(d)
	staleThemeCB := nextThemeUpdate(t, a)
	light, _ := config.FindTheme("github-light")
	a.applyTheme(light.Theme)
	staleThemeCB()
	if _, ok := a.highlight[d]; ok {
		t.Fatal("stale highlight from previous themeSeq was not discarded")
	}

	// Stale rejection D: document closed while worker is in flight.
	if err := d.Save(true); err != nil {
		t.Fatal(err)
	}
	a.runHighlight(d)
	staleClosedCB := nextThemeUpdate(t, a)
	a.closeDocument(d)
	staleClosedCB()
	if _, ok := a.highlight[d]; ok {
		t.Fatal("stale highlight for closed document was written back")
	}
}

func TestViewportHighlightSplitViewsUnion(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "split.go")
	insertSource(a, makeLargeGoSource(4000))

	a.splitEditor()
	panes := a.editorPanes()
	if len(panes) != 2 {
		t.Fatalf("expected 2 editor panes after split, got %d", len(panes))
	}
	panes[0].activeView().Top = 0
	panes[1].activeView().Top = 3000
	a.draw()

	a.scheduleHighlight(d)
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

	b := d.Buffer
	hl := a.highlight[d]
	assertSpansWithinRange(t, hl)
	if hl.Start != 0 || hl.End < b.LineEnd(3000) {
		t.Fatalf("split union coverage [%d, %d) failed to cover both viewports (row 3000 end=%d)", hl.Start, hl.End, b.LineEnd(3000))
	}
	if !hasSpanCoveringOffset(hl.Spans, b.LineStart(0)) || !hasSpanCoveringOffset(hl.Spans, b.LineStart(3000)) {
		t.Fatal("expected spans covering both split pane viewports")
	}
}

func TestViewportHighlightFoldedViewAndChromaFull(t *testing.T) {
	// Folded Tree-sitter view must include lines made visible after a large collapsed fold.
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "folded.go")
	insertSource(a, makeLargeGoSource(3000))
	if !a.view().Folds.Fold(10, 2500) {
		t.Fatal("Fold(10, 2500) failed")
	}
	a.draw()

	a.scheduleHighlight(d)
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

	b := d.Buffer
	hl := a.highlight[d]
	assertSpansWithinRange(t, hl)
	if hl.End < b.LineEnd(2505) {
		t.Fatalf("folded viewport coverage [%d, %d) missed visible post-fold row 2505 (end=%d)", hl.Start, hl.End, b.LineEnd(2505))
	}
	if !hasSpanCoveringOffset(hl.Spans, b.LineStart(2505)) {
		t.Fatal("expected highlight span on visible post-fold row 2505")
	}

	// Non-Tree-sitter (Chroma) files keep full-document highlighting with 0..len coverage.
	a2, _ := testApp(t)
	d2 := a2.view().Doc
	d2.Path = filepath.Join(a2.root, "style.css")
	if syntax.Supported(d2.Path) {
		t.Fatalf("expected %s to use Chroma fallback, not Tree-sitter", d2.Path)
	}
	var css strings.Builder
	for i := range 600 {
		fmt.Fprintf(&css, ".cls%d { color: #112233; }\n", i)
	}
	insertSource(a2, css.String())
	a2.scheduleHighlight(d2)
	a2.highlightDue[d2] = time.Time{}
	a2.flushHighlights()
	waitUpdates(t, a2, func() bool { return a2.highlight[d2].Version == d2.Buffer.Version })

	hl2 := a2.highlight[d2]
	if hl2.Start != 0 || hl2.End != d2.Buffer.Len() {
		t.Fatalf("Chroma highlight coverage = [%d, %d), want [0, %d)", hl2.Start, hl2.End, d2.Buffer.Len())
	}
	if len(hl2.Spans) == 0 {
		t.Fatal("expected non-empty Chroma spans")
	}
}
