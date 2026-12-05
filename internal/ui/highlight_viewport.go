package ui

import (
	"sort"
	"time"

	"sunbook/internal/editor"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

const (
	highlightViewportMarginLines  = 200
	highlightDefaultViewportLines = 40
)

type lineRange struct {
	start, end int
}

// lineByteEnd returns the exclusive UTF-8 byte offset immediately after row's
// content (including its trailing newline when row is not the last line).
func lineByteEnd(b *text.Buffer, row int) int {
	if b == nil || b.Len() == 0 {
		return 0
	}
	lineCount := b.LineCount()
	if row < 0 {
		row = 0
	}
	if row+1 < lineCount {
		return b.LineStart(row + 1)
	}
	return b.Len()
}

// mergeByteRanges sorts non-empty byte ranges by Start and merges overlapping
// or adjacent intervals so the returned slice is strictly disjoint and ordered.
func mergeByteRanges(ranges []syntax.ByteRange) []syntax.ByteRange {
	if len(ranges) == 0 {
		return nil
	}
	out := make([]syntax.ByteRange, 0, len(ranges))
	for _, r := range ranges {
		if r.End > r.Start {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		return out[i].End < out[j].End
	})
	merged := out[:1]
	for _, r := range out[1:] {
		last := &merged[len(merged)-1]
		if r.Start <= last.End {
			if r.End > last.End {
				last.End = r.End
			}
		} else {
			merged = append(merged, r)
		}
	}
	return merged
}

func byteRangesBounds(ranges []syntax.ByteRange) (int, int) {
	if len(ranges) == 0 {
		return 0, 0
	}
	return ranges[0].Start, ranges[len(ranges)-1].End
}

// byteRangesContain reports whether [start, end) is completely contained in one
// of the sorted, merged intervals in covered.
func byteRangesContain(covered []syntax.ByteRange, start, end int) bool {
	if end <= start {
		return true
	}
	i := sort.Search(len(covered), func(i int) bool { return covered[i].End > start })
	return i < len(covered) && covered[i].Start <= start && end <= covered[i].End
}

func byteRangesContainAll(covered, needed []syntax.ByteRange) bool {
	for _, r := range needed {
		if !byteRangesContain(covered, r.Start, r.End) {
			return false
		}
	}
	return true
}

func shiftByteRanges(ranges []syntax.ByteRange, edits []text.Edit, bufLen int) []syntax.ByteRange {
	if len(ranges) == 0 {
		return nil
	}
	m := offsetMapper{edits: edits}
	out := make([]syntax.ByteRange, 0, len(ranges))
	for _, r := range ranges {
		s := max(0, min(m.at(r.Start), bufLen))
		e := max(s, min(m.at(r.End), bufLen))
		if e > s {
			out = append(out, syntax.ByteRange{Start: s, End: e})
		}
	}
	return mergeByteRanges(out)
}

func (h highlights) coveredRanges() []syntax.ByteRange {
	if len(h.Ranges) > 0 {
		return h.Ranges
	}
	if h.End > h.Start {
		return []syntax.ByteRange{{Start: h.Start, End: h.End}}
	}
	return nil
}

// visibleLogicalLineSegments returns contiguous runs of visible logical lines
// that can appear in a viewport of height rows starting at v.Top, splitting
// around collapsed folds so hidden fold interiors are excluded.
func visibleLogicalLineSegments(b *text.Buffer, v *editor.View, height int) []lineRange {
	lineCount := b.LineCount()
	if lineCount <= 0 {
		return nil
	}
	if height <= 0 {
		height = highlightDefaultViewportLines
	}
	top := 0
	if v != nil {
		top = v.Top
	}
	if top < 0 {
		top = 0
	}
	if top >= lineCount {
		top = lineCount - 1
	}
	if v == nil || len(v.Folds.Folds) == 0 {
		return []lineRange{{start: top, end: min(lineCount-1, top+height-1)}}
	}
	row := v.Folds.NextVisibleLine(top, lineCount)
	if v.Folds.IsHidden(row) {
		return nil
	}
	segStart, cur := row, row
	var segs []lineRange
	for shown := 1; shown < height; shown++ {
		next := cur + 1
		if folded := v.Folds.FoldedCount(cur); folded > 0 {
			next = cur + folded + 1
		}
		if next >= lineCount {
			break
		}
		next = v.Folds.NextVisibleLine(next, lineCount)
		if next <= cur || v.Folds.IsHidden(next) {
			break
		}
		if next > cur+1 {
			segs = append(segs, lineRange{start: segStart, end: cur})
			segStart = next
		}
		cur = next
	}
	segs = append(segs, lineRange{start: segStart, end: cur})
	return segs
}

// displayRowsByteRanges groups rendered DisplayRows into sorted, merged
// contiguous logical-line byte intervals so folded gaps are not required to be
// covered by highlights.
func displayRowsByteRanges(b *text.Buffer, rows []editor.DisplayRow) []syntax.ByteRange {
	if b == nil || b.Len() == 0 || len(rows) == 0 {
		return nil
	}
	var out []syntax.ByteRange
	segStart, segEnd := rows[0].LogicalRow, rows[0].LogicalRow
	for _, dr := range rows[1:] {
		if dr.LogicalRow == segEnd || dr.LogicalRow == segEnd+1 {
			segEnd = dr.LogicalRow
			continue
		}
		out = append(out, syntax.ByteRange{Start: b.LineStart(segStart), End: lineByteEnd(b, segEnd)})
		segStart, segEnd = dr.LogicalRow, dr.LogicalRow
	}
	out = append(out, syntax.ByteRange{Start: b.LineStart(segStart), End: lineByteEnd(b, segEnd)})
	return mergeByteRanges(out)
}

func (a *App) defaultHighlightViewportHeight() int {
	if a.screen != nil {
		_, sh := a.screen.Size()
		if sh > 0 {
			return max(24, sh)
		}
	}
	return highlightDefaultViewportLines
}

// highlightVisibleRanges returns the sorted, merged unpadded visible byte
// intervals across all currently visible editor panes displaying d.
// Must run on the UI thread.
func (a *App) highlightVisibleRanges(d *editor.Document) []syntax.ByteRange {
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 {
		return nil
	}
	b := d.Buffer
	var raw []syntax.ByteRange
	for _, p := range a.visiblePanes() {
		if p.Kind != paneEditor || p.ActiveDoc != d || p.BodyRect.H <= 0 {
			continue
		}
		v := p.activeView()
		for _, seg := range visibleLogicalLineSegments(b, v, p.BodyRect.H) {
			raw = append(raw, syntax.ByteRange{
				Start: b.LineStart(seg.start),
				End:   lineByteEnd(b, seg.end),
			})
		}
	}
	return mergeByteRanges(raw)
}

// highlightViewportRanges computes the sorted, merged UTF-8 byte intervals to
// query for Tree-sitter syntax highlighting across all views displaying d.
// Each visible line segment (split by splits and folds) is padded independently
// before merging so large gaps between split viewports or inside collapsed folds
// are not queried. Must run on the UI thread before launching a worker.
func (a *App) highlightViewportRanges(d *editor.Document) []syntax.ByteRange {
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 {
		return nil
	}
	b := d.Buffer
	lineCount := b.LineCount()
	fallbackH := a.defaultHighlightViewportHeight()

	var raw []syntax.ByteRange
	found := false
	includeView := func(v *editor.View, height int) {
		if height <= 0 {
			height = fallbackH
		}
		margin := max(highlightViewportMarginLines, height)
		segs := visibleLogicalLineSegments(b, v, height)
		for _, seg := range segs {
			lo := max(0, seg.start-margin)
			hi := min(lineCount-1, seg.end+margin)
			raw = append(raw, syntax.ByteRange{
				Start: b.LineStart(lo),
				End:   lineByteEnd(b, hi),
			})
			found = true
		}
	}

	// Prefer all currently visible editor panes showing d.
	for _, p := range a.visiblePanes() {
		if p.Kind != paneEditor || p.ActiveDoc != d {
			continue
		}
		includeView(p.activeView(), p.BodyRect.H)
	}
	// Fall back to any non-hidden editor pane with d active (e.g. before first layout).
	if !found {
		for _, p := range a.editorPanes() {
			if p.ActiveDoc == d {
				includeView(p.activeView(), p.BodyRect.H)
			}
		}
	}
	// Fall back to cached views of d (e.g. background tab).
	if !found {
		for _, p := range a.editorPanes() {
			if v := p.ViewCache[d]; v != nil {
				includeView(v, p.BodyRect.H)
			}
		}
	}
	// Last resort: top of buffer plus margin.
	if !found {
		includeView(nil, fallbackH)
	}
	return mergeByteRanges(raw)
}

func (a *App) isDocumentOpen(d *editor.Document) bool {
	if d == nil {
		return false
	}
	for _, open := range a.docs {
		if open == d {
			return true
		}
	}
	return false
}

// highlightViewportNeedsRequery reports whether any currently visible segment
// of d is not contained in the cached highlight coverage for d's buffer.
func (a *App) highlightViewportNeedsRequery(d *editor.Document) bool {
	needed := a.highlightVisibleRanges(d)
	if len(needed) == 0 {
		return false
	}
	hl, exists := a.highlight[d]
	if !exists || hl.Version != d.Buffer.Version {
		return false
	}
	return !byteRangesContainAll(hl.coveredRanges(), needed)
}

// ensureHighlightViewport schedules a query-only background highlight refresh
// when scrolling, jumping, folding, or resizing moves a visible range outside
// the cached Tree-sitter highlight coverage while the document version is unchanged.
func (a *App) ensureHighlightViewport(d *editor.Document, visStart, visEnd int) {
	if visEnd <= visStart {
		return
	}
	a.ensureHighlightViewportRanges(d, []syntax.ByteRange{{Start: visStart, End: visEnd}})
}

func (a *App) ensureHighlightViewportRanges(d *editor.Document, needed []syntax.ByteRange) {
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 || len(needed) == 0 {
		return
	}
	if !syntax.Supported(d.Path) || d.Buffer.Len() > syntax.MaxFileBytes {
		return
	}
	st := a.syntaxDocs[d]
	if st == nil || st.closed {
		return
	}
	hl, ok := a.highlight[d]
	if !ok || hl.Version != d.Buffer.Version {
		return
	}
	if byteRangesContainAll(hl.coveredRanges(), needed) {
		return
	}
	// Do not bypass pending document edits/reloads or path changes; those run
	// through the regular parse/incremental highlight path.
	if d.Buffer != st.buffer || d.Path != st.path || st.needsFull || len(st.pendingEdits) > 0 {
		return
	}
	if a.highlightRunning[d] {
		// Worker currently owns st.doc; follow up once it finishes.
		st.rangePending = true
		return
	}
	if st.doc == nil || st.docBuffer != d.Buffer || st.docVersion != d.Buffer.Version {
		return
	}
	if a.highlightDue[d].IsZero() {
		a.highlightDue[d] = time.Now()
	}
}
