package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3/vt"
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

func totalCoveredBytes(ranges []syntax.ByteRange) int {
	total := 0
	for _, r := range ranges {
		total += r.End - r.Start
	}
	return total
}

func assertSpansWithinRange(t *testing.T, hl highlights) {
	t.Helper()
	if hl.Start < 0 || hl.End < hl.Start {
		t.Fatalf("invalid highlight coverage [%d, %d)", hl.Start, hl.End)
	}
	ranges := hl.coveredRanges()
	for i, r := range ranges {
		if r.Start < 0 || r.End <= r.Start {
			t.Fatalf("invalid range[%d]=%+v", i, r)
		}
		if i > 0 && r.Start <= ranges[i-1].End {
			t.Fatalf("ranges not strictly disjoint/merged: %+v vs %+v", ranges[i-1], r)
		}
	}
	if len(ranges) > 0 && (hl.Start != ranges[0].Start || hl.End != ranges[len(ranges)-1].End) {
		t.Fatalf("highlight bounds [%d, %d) != ranges envelope [%d, %d)", hl.Start, hl.End, ranges[0].Start, ranges[len(ranges)-1].End)
	}
	for i, sp := range hl.Spans {
		if sp.End <= sp.Start || !byteRangesContain(ranges, sp.Start, sp.End) {
			t.Fatalf("span[%d]=%+v outside covered ranges %+v", i, sp, ranges)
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
	waitHighlightUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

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
	waitHighlightUpdates(t, a, func() bool {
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
	waitHighlightUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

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
	waitHighlightUpdates(t, a, func() bool {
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
	waitHighlightUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

	st := a.syntaxDocs[d]
	origDoc := st.doc
	if st.parseCount != 1 {
		t.Fatalf("parseCount = %d, want 1", st.parseCount)
	}

	// Scroll to row 1500 and do a query-only refresh first.
	a.view().Top = 1500
	a.draw()
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool {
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
	waitHighlightUpdates(t, a, func() bool { return !a.highlightRunning[d] && st.parseCount == 2 })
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
	waitHighlightUpdates(t, a, func() bool { return !a.highlightRunning[d] && a.highlight[d].Version == d.Buffer.Version })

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
	insertSource(a, makeLargeGoSource(20000))

	a.splitEditor()
	panes := a.editorPanes()
	if len(panes) != 2 {
		t.Fatalf("expected 2 editor panes after split, got %d", len(panes))
	}
	b := d.Buffer
	bottomRow := b.LineCount() - 30
	panes[0].activeView().Top = 0
	panes[1].activeView().Top = bottomRow
	a.draw()

	a.scheduleHighlight(d)
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool { return a.highlight[d].Version == b.Version })

	hl := a.highlight[d]
	assertSpansWithinRange(t, hl)
	if len(hl.Ranges) != 2 {
		t.Fatalf("expected 2 disjoint ranges for split panes at file ends, got %d: %+v", len(hl.Ranges), hl.Ranges)
	}
	covered := totalCoveredBytes(hl.Ranges)
	if covered >= b.Len()/5 {
		t.Fatalf("split ends queried too much of file: covered=%d bytes, total=%d bytes (want < 20%%)", covered, b.Len())
	}
	if !hasSpanCoveringOffset(hl.Spans, b.LineStart(0)) || !hasSpanCoveringOffset(hl.Spans, b.LineStart(bottomRow)) {
		t.Fatal("expected spans covering both split pane viewports")
	}
	midOff := b.LineStart(10000)
	if byteRangesContain(hl.Ranges, midOff, b.LineEnd(10000)) || hasSpanCoveringOffset(hl.Spans, midOff) {
		t.Fatalf("middle row 10000 should not be queried or highlighted between split ends: ranges=%+v", hl.Ranges)
	}

	// Re-drawing without scrolling must not schedule a redundant requery.
	a.draw()
	if !a.highlightDue[d].IsZero() {
		t.Fatal("draw scheduled redundant requery when both split viewports were already covered")
	}

	// Editing at the top must shift every disjoint coverage interval cleanly.
	st := a.syntaxDocs[d]
	origDoc := st.doc
	if !a.apply([]text.Edit{{Start: 0, End: 0, Text: "// top\n"}}) {
		t.Fatal("apply edit failed")
	}
	shifted := a.highlight[d]
	if len(shifted.Ranges) != 2 {
		t.Fatalf("expected 2 shifted ranges after edit, got %+v", shifted.Ranges)
	}
	if shifted.Ranges[0].Start != len("// top\n") || shifted.Ranges[1].Start != hl.Ranges[1].Start+len("// top\n") {
		t.Fatalf("unexpected shifted ranges: got %+v from %+v", shifted.Ranges, hl.Ranges)
	}

	// Flush incremental edit, then scroll pane 1 into the unqueried middle:
	// must trigger a query-only refresh without reparsing.
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool { return !a.highlightRunning[d] && st.parseCount == 2 })
	panes[1].activeView().Top = 10000
	a.draw()
	if a.highlightDue[d].IsZero() {
		t.Fatal("scrolling second split into uncovered middle did not schedule range requery")
	}
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool {
		return byteRangesContain(a.highlight[d].coveredRanges(), b.LineStart(10000), b.LineEnd(10000))
	})
	if st.doc != origDoc || st.parseCount != 2 {
		t.Fatalf("split scroll requery reparsed document: sameDoc=%v parseCount=%d", st.doc == origDoc, st.parseCount)
	}
	if !hasSpanCoveringOffset(a.highlight[d].Spans, b.LineStart(10000)) {
		t.Fatal("expected highlight span at newly scrolled middle row 10000")
	}
}

func TestViewportHighlightFoldedViewAndChromaFull(t *testing.T) {
	// Large collapsed fold must exclude its hidden interior from HighlightRange queries
	// while still highlighting visible lines both before and after the fold.
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "folded.go")
	insertSource(a, makeLargeGoSource(20000))
	if !a.view().Folds.Fold(10, 15000) {
		t.Fatal("Fold(10, 15000) failed")
	}
	a.draw()

	a.scheduleHighlight(d)
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool { return a.highlight[d].Version == d.Buffer.Version })

	b := d.Buffer
	hl := a.highlight[d]
	assertSpansWithinRange(t, hl)
	if len(hl.Ranges) != 2 {
		t.Fatalf("expected 2 disjoint ranges around large fold, got %d: %+v", len(hl.Ranges), hl.Ranges)
	}
	if covered := totalCoveredBytes(hl.Ranges); covered >= b.Len()/5 {
		t.Fatalf("large fold queried too much of file: covered=%d bytes, total=%d bytes (want < 20%%)", covered, b.Len())
	}
	if !hasSpanCoveringOffset(hl.Spans, b.LineStart(0)) {
		t.Fatal("expected highlight span before large fold at row 0")
	}
	if !hasSpanCoveringOffset(hl.Spans, b.LineStart(15005)) {
		t.Fatal("expected highlight span on visible post-fold row 15005")
	}
	hiddenMid := b.LineStart(7500)
	if byteRangesContain(hl.Ranges, hiddenMid, b.LineEnd(7500)) || hasSpanCoveringOffset(hl.Spans, hiddenMid) {
		t.Fatalf("hidden fold interior row 7500 should not be queried or highlighted: ranges=%+v", hl.Ranges)
	}

	// Re-drawing the folded view must NOT schedule a redundant requery loop.
	a.draw()
	if !a.highlightDue[d].IsZero() {
		t.Fatal("folded draw scheduled redundant requery despite all visible segments being covered")
	}

	// Unfolding and scrolling into the previously hidden middle triggers a query-only refresh.
	st := a.syntaxDocs[d]
	origDoc := st.doc
	if !a.view().Folds.UnfoldAt(10) {
		t.Fatal("UnfoldAt(10) failed")
	}
	a.view().Top = 7500
	a.draw()
	if a.highlightDue[d].IsZero() {
		t.Fatal("unfolding and scrolling into previously hidden interior did not schedule requery")
	}
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool {
		return byteRangesContain(a.highlight[d].coveredRanges(), b.LineStart(7500), b.LineEnd(7500))
	})
	if st.doc != origDoc || st.parseCount != 1 {
		t.Fatalf("post-unfold scroll reparsed document: sameDoc=%v parseCount=%d", st.doc == origDoc, st.parseCount)
	}
	if !hasSpanCoveringOffset(a.highlight[d].Spans, b.LineStart(7500)) {
		t.Fatal("expected highlight span at unfolded row 7500")
	}

	// Fold extending to EOF at Top=0 must not include hidden tail lines.
	a.view().Top = 0
	if !a.view().Folds.Fold(10, b.LineCount()-1) {
		t.Fatal("Fold(10, EOF) failed")
	}
	a.draw()
	segs, _ := a.paneVisibleLineSegments(a.activeEditorPane(), a.view(), b)
	if len(segs) != 1 || segs[0] != (lineRange{start: 0, end: 10}) {
		t.Fatalf("paneVisibleLineSegments with fold-to-EOF = %+v, want [{0 10}]", segs)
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
	waitHighlightUpdates(t, a2, func() bool { return a2.highlight[d2].Version == d2.Buffer.Version })

	hl2 := a2.highlight[d2]
	if hl2.Start != 0 || hl2.End != d2.Buffer.Len() || len(hl2.Ranges) != 1 || hl2.Ranges[0] != (syntax.ByteRange{Start: 0, End: d2.Buffer.Len()}) {
		t.Fatalf("Chroma highlight coverage = [%d, %d) ranges=%+v, want [0, %d)", hl2.Start, hl2.End, hl2.Ranges, d2.Buffer.Len())
	}
	if len(hl2.Spans) == 0 {
		t.Fatal("expected non-empty Chroma spans")
	}
}

func TestViewportHighlightFoldToEOFNoTrailingNewlineConverges(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "eof_fold.go")
	src := strings.TrimSuffix(makeLargeGoSource(20000), "\n")
	insertSource(a, src)

	b := d.Buffer
	lastRow := b.LineCount() - 1
	if b.Line(lastRow) == "" {
		t.Fatalf("expected non-empty last line without trailing newline")
	}
	if !a.view().Folds.Fold(10, lastRow) {
		t.Fatalf("Fold(10, %d) failed", lastRow)
	}
	a.view().Top = 0
	a.draw()

	a.scheduleHighlight(d)
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool { return a.highlight[d].Version == b.Version })

	st := a.syntaxDocs[d]
	origDoc := st.doc
	if st.parseCount != 1 || st.queryCount != 1 {
		t.Fatalf("initial counts: parseCount=%d queryCount=%d, want 1/1", st.parseCount, st.queryCount)
	}

	// Scroll Top inside the collapsed EOF fold: BuildVisibleRows renders lastRow.
	a.view().Top = 5000
	a.draw()
	p := a.activeEditorPane()
	if len(p.EditorRows) == 0 || p.EditorRows[0].LogicalRow != lastRow {
		t.Fatalf("expected BuildVisibleRows to render lastRow=%d, got %+v", lastRow, p.EditorRows)
	}
	if a.highlightDue[d].IsZero() {
		t.Fatal("scrolling into fold-to-EOF did not schedule range requery for rendered last line")
	}

	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool {
		return !a.highlightRunning[d] && st.queryCount == 2
	})
	if st.doc != origDoc || st.parseCount != 1 {
		t.Fatalf("fold-to-EOF requery reparsed document: sameDoc=%v parseCount=%d", st.doc == origDoc, st.parseCount)
	}
	hl := a.highlight[d]
	assertSpansWithinRange(t, hl)
	if !byteRangesContain(hl.coveredRanges(), b.LineStart(lastRow), lineByteEnd(b, lastRow)) {
		t.Fatalf("lastRow %d [%d,%d) still uncovered after requery: ranges=%+v", lastRow, b.LineStart(lastRow), lineByteEnd(b, lastRow), hl.Ranges)
	}
	if !hasSpanCoveringOffset(hl.Spans, b.LineStart(lastRow)) {
		t.Fatalf("expected syntax highlight span on rendered lastRow %d", lastRow)
	}

	// Stationary redraws must converge cleanly with zero further background queries.
	for round := range 5 {
		a.draw()
		if !a.highlightDue[d].IsZero() {
			t.Fatalf("round %d: stationary redraw rescheduled highlight query", round)
		}
		a.flushHighlights()
		if a.highlightRunning[d] {
			t.Fatalf("round %d: stationary flush launched unexpected worker", round)
		}
		if st.queryCount != 2 {
			t.Fatalf("round %d: queryCount=%d, want 2", round, st.queryCount)
		}
	}

	// Defense-in-depth dedup guard: even if called directly with an unsatisfied
	// range while the computed viewport query matches lastQueryRanges, do not loop.
	a.ensureHighlightViewportRanges(d, []syntax.ByteRange{{Start: 0, End: 7}})
	if !a.highlightDue[d].IsZero() {
		t.Fatal("anti-requery guard failed to block duplicate scheduling of identical query")
	}
}

func TestViewportHighlightWordWrapLongLineBeforeLargeFold(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 60, Y: 20})
	a.screen.Sync()
	a.sidebar = false
	a.cfg.WordWrap = "on"

	d := a.view().Doc
	d.Path = filepath.Join(a.root, "wrapped_fold.go")
	var sb strings.Builder
	sb.WriteString("package wrap\n\n")
	sb.WriteString("// " + strings.Repeat("longcommentword ", 250) + "\n")
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&sb, "func fn%d(x int) int { return x + %d }\n", i, i)
	}
	insertSource(a, sb.String())

	b := d.Buffer
	if !a.view().Folds.Fold(10, 15000) {
		t.Fatal("Fold(10, 15000) failed")
	}
	a.view().Top = 0
	a.draw()

	p := a.activeEditorPane()
	if len(p.EditorRows) == 0 {
		t.Fatal("expected rendered wrapped display rows")
	}
	if lastRendered := p.EditorRows[len(p.EditorRows)-1].LogicalRow; lastRendered >= 10 {
		t.Fatalf("test setup expected wrapped long line to fill viewport before fold at row 10, got lastRendered=%d", lastRendered)
	}

	a.scheduleHighlight(d)
	a.highlightDue[d] = time.Time{}
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool { return a.highlight[d].Version == b.Version })

	hl := a.highlight[d]
	assertSpansWithinRange(t, hl)
	if len(hl.Ranges) != 1 {
		t.Fatalf("expected 1 contiguous range when wrapped long line hides fold, got %d: %+v", len(hl.Ranges), hl.Ranges)
	}
	if covered := totalCoveredBytes(hl.Ranges); covered >= b.Len()/10 {
		t.Fatalf("wrapped viewport queried too much of file: covered=%d total=%d", covered, b.Len())
	}
	postFoldOff := b.LineStart(15001)
	if byteRangesContain(hl.Ranges, postFoldOff, b.LineEnd(15001)) || hasSpanCoveringOffset(hl.Spans, postFoldOff) {
		t.Fatalf("invisible post-fold row 15001 should not be queried or highlighted: ranges=%+v", hl.Ranges)
	}
	if !hasSpanCoveringOffset(hl.Spans, 0) {
		t.Fatal("expected highlight span on visible row 0")
	}

	// Redrawing from scratch records the same rendered rows and ranges.
	a.highlightViews = nil
	a.draw()
	recomputed := a.highlightViewportRanges(d)
	if len(recomputed) != len(hl.Ranges) || recomputed[0] != hl.Ranges[0] {
		t.Fatalf("re-rendered wrapped ranges=%+v != rendered ranges=%+v", recomputed, hl.Ranges)
	}

	// Subsequent redraws must remain stationary with no extra scheduling.
	a.draw()
	if !a.highlightDue[d].IsZero() {
		t.Fatal("redraw after wrapped highlight scheduled redundant requery")
	}
}

func TestViewportHighlightViewSnapshotsDoNotLeakAcrossSplits(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "leak.go")
	insertSource(a, makeLargeGoSource(500))
	a.draw()
	for range 10 {
		a.splitEditor()
		a.draw()
		a.closeActivePane()
		a.draw()
	}
	live := 0
	for _, p := range a.editorPanes() {
		live += len(p.ViewCache)
		if p.activeView() != nil {
			live++
		}
	}
	if len(a.highlightViews) > live {
		t.Fatalf("highlightViews holds %d snapshots, only %d views are attached to panes", len(a.highlightViews), live)
	}
}

func TestViewportHighlightSkipsDocumentsWithoutVisibleView(t *testing.T) {
	a, _ := testApp(t)
	bg := filepath.Join(a.root, "background.go")
	fg := filepath.Join(a.root, "foreground.go")
	for _, p := range []string{bg, fg} {
		if err := os.WriteFile(p, []byte(makeLargeGoSource(2000)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.open(bg); err != nil {
		t.Fatal(err)
	}
	dBg := a.view().Doc
	if err := a.open(fg); err != nil {
		t.Fatal(err)
	}
	a.draw()

	// A theme change reschedules every open document, including background tabs.
	a.scheduleHighlight(dBg)
	a.highlightDue[dBg] = time.Time{}
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool {
		st := a.syntaxDocs[dBg]
		return st != nil && !a.highlightRunning[dBg] && st.parseCount >= 1
	})
	if st := a.syntaxDocs[dBg]; st.queryCount != 0 || len(a.highlight[dBg].Spans) != 0 {
		t.Fatalf("background tab was queried: queryCount=%d spans=%d", st.queryCount, len(a.highlight[dBg].Spans))
	}

	// Showing it again queries its visible ranges without reparsing.
	if err := a.open(bg); err != nil {
		t.Fatal(err)
	}
	a.draw()
	a.flushHighlights()
	waitHighlightUpdates(t, a, func() bool {
		a.draw()
		a.flushHighlights()
		return len(a.highlight[dBg].Spans) > 0
	})
	if st := a.syntaxDocs[dBg]; st.parseCount != 1 {
		t.Fatalf("reparsed when the background tab became visible: parseCount=%d", st.parseCount)
	}
}

func TestViewportHighlightSkipsEditorsCoveredByGitCompare(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "covered.go")
	insertSource(a, makeLargeGoSource(500))
	a.draw()
	if r := a.highlightViewportRanges(d); len(r) == 0 {
		t.Fatal("expected ranges for the drawn editor")
	}
	// Simulate a draw in which the editor pane keeps its layout rectangle but
	// is not rendered (Git compare covers it, or the window is too small).
	a.highlightDrawFrame++
	if r := a.highlightViewportRanges(d); len(r) != 0 {
		t.Fatalf("editor not rendered in the latest draw still got query ranges %v", r)
	}
}

func TestViewportHighlightSkipsWhileDaemonDetached(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "detached.go")
	insertSource(a, makeLargeGoSource(500))
	a.draw()
	if r := a.highlightViewportRanges(d); len(r) == 0 {
		t.Fatal("expected ranges for the drawn editor")
	}
	// Detach without a new draw: the scheduler skips painting but still
	// flushes pending highlights.
	a.daemon = &DaemonHost{}
	a.attached = false
	if r := a.highlightViewportRanges(d); len(r) != 0 {
		t.Fatalf("detached daemon still got query ranges %v", r)
	}
}

func TestViewportHighlightRecomputesSnapshotsFromBeforeEdit(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "edited.go")
	insertSource(a, makeLargeGoSource(2000))
	v := a.view()
	v.Top = 1000
	a.draw()
	if r := a.highlightViewportRanges(d); len(r) == 0 {
		t.Fatal("expected ranges for the drawn editor")
	}
	// Insert many lines above the viewport without drawing: the snapshot's
	// rows describe the previous version, so querying them would cover text
	// that has scrolled out of view.
	if !d.Buffer.Apply([]text.Edit{{Start: 0, End: 0, Text: strings.Repeat("// note\n", 600)}}, v.Selections, v.Selections) {
		t.Fatal("edit failed")
	}
	// The edit also scrolled the view (the cursor followed the insertion).
	v.Top = 1600
	got := a.highlightViewportRanges(d)
	want := v.Top
	if want >= d.Buffer.LineCount() {
		t.Fatalf("top %d beyond document", want)
	}
	topByte := d.Buffer.LineStart(want)
	if !byteRangesContainAll(got, []syntax.ByteRange{{Start: topByte, End: topByte + 1}}) {
		t.Fatalf("ranges %v after edit do not cover current top line %d (byte %d)", got, want, topByte)
	}
}

func TestPickerPreviewDoesNotReuseHighlightCoveringOnlyPreviewPrefix(t *testing.T) {
	a, _ := testApp(t)
	src := makeLargeGoSource(20000)
	if len(src) <= 256*1024 {
		t.Skipf("source too small to truncate: %d bytes", len(src))
	}
	path := filepath.Join(a.root, "big_preview.go")
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(path); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc
	b := d.Buffer
	prefixEnd := 256 * 1024
	a.highlight[d] = highlights{Version: b.Version, Spans: []tokenSpan{{Start: 0, End: 4, Style: a.base}}, Start: 0, End: prefixEnd, Ranges: []syntax.ByteRange{{Start: 0, End: prefixEnd}}}
	m := a.openModal(true)
	if m.pickerPreview() == nil {
		t.Skip("picker preview unavailable")
	}
	m.pickerPreview().Enabled = true
	m.Visible = []item{{Label: "big_preview.go", Path: path}}
	m.Selected = 0
	a.syncPickerPreview(m)
	requirePreviewHighlightedIndependently(t, a, m, path, func(sp tokenSpan) bool { return sp.Start == 0 && sp.End == 4 })
}

// requirePreviewHighlightedIndependently checks that the picker built preview
// data for path without reusing the sentinel editor span, and that the
// fallback preview highlight actually produced spans.
func requirePreviewHighlightedIndependently(t *testing.T, a *App, m *modal, path string, isSentinel func(tokenSpan) bool) {
	t.Helper()
	data := m.pickerPreview().Data
	if data == nil || data.Path != path || !data.FromDoc || len(data.Lines) == 0 {
		t.Fatalf("picker preview did not build document data for %s: %+v", path, data)
	}
	if len(data.Spans) == 1 && isSentinel(data.Spans[0]) {
		t.Fatal("picker preview reused a partial editor highlight")
	}
	waitHighlightUpdates(t, a, func() bool {
		d := m.pickerPreview().Data
		return d != nil && d.Path == path && len(d.Spans) > 1
	})
}

func TestPickerPreviewDoesNotReusePartialEditorHighlight(t *testing.T) {
	a, _ := testApp(t)
	path := filepath.Join(a.root, "preview.go")
	if err := os.WriteFile(path, []byte(makeLargeGoSource(2000)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(path); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc
	b := d.Buffer
	// The editor highlighted only a far viewport range.
	far := b.LineStart(1500)
	a.highlight[d] = highlights{Version: b.Version, Spans: []tokenSpan{{Start: far, End: far + 4, Style: a.base}}, Start: far, End: b.Len(), Ranges: []syntax.ByteRange{{Start: far, End: b.Len()}}}
	m := a.openModal(true)
	if m.pickerPreview() == nil {
		t.Skip("picker preview unavailable")
	}
	m.pickerPreview().Enabled = true
	m.Visible = []item{{Label: "preview.go", Path: path}}
	m.Selected = 0
	a.syncPickerPreview(m)
	requirePreviewHighlightedIndependently(t, a, m, path, func(sp tokenSpan) bool { return sp.Start == far && sp.End == far+4 })
}

func TestPickerPreviewRestartsHighlightAfterDocumentChangesMidLoad(t *testing.T) {
	a, _ := testApp(t)
	path := filepath.Join(a.root, "reload.go")
	if err := os.WriteFile(path, []byte(makeLargeGoSource(2000)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(path); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc
	m := a.openModal(true)
	if m.pickerPreview() == nil {
		t.Skip("picker preview unavailable")
	}
	m.pickerPreview().Enabled = true
	m.Visible = []item{{Label: "reload.go", Path: path}}
	m.Selected = 0
	// Start from a clean preview so exactly one request is in flight.
	m.pickerPreview().Data = nil
	m.pickerPreview().Loading = false
	a.syncPickerPreview(m)
	if !m.pickerPreview().Loading {
		t.Fatal("expected an in-flight preview highlight")
	}
	firstSeq := m.pickerPreview().Seq
	// The document changes (e.g. reloaded from disk) before that request
	// finishes; the next sync must not treat the old request as current.
	v := a.view()
	if !d.Buffer.Apply([]text.Edit{{Start: 0, End: 0, Text: "// reloaded\n"}}, v.Selections, v.Selections) {
		t.Fatal("edit failed")
	}
	a.syncPickerPreview(m)
	if m.pickerPreview().Seq == firstSeq {
		t.Fatal("preview kept the request started for the previous document version")
	}
	waitHighlightUpdates(t, a, func() bool {
		pd := m.pickerPreview().Data
		return !m.pickerPreview().Loading && pd != nil && pd.DocVersion == d.Buffer.Version && len(pd.Spans) > 0
	})
}

// waitHighlightUpdates is waitUpdates with a longer deadline: these tests parse
// and query multi-thousand-line files under -race, which on loaded CI runners
// can exceed the shared 4-second limit.
func waitHighlightUpdates(t *testing.T, a *App, ready func() bool) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for !ready() {
		select {
		case update := <-a.updates:
			update()
		case <-deadline:
			t.Fatal("background update timed out")
		}
	}
}
