package ui

import (
	"slices"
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

// renderedHighlightView caches the exact logical-line segments produced when
// render.go drew a view so highlight queries and coverage checks share the
// rendered viewport instead of re-estimating wrapped or folded rows.
type renderedHighlightView struct {
	doc       *editor.Document
	buffer    *text.Buffer
	version   int
	top       int
	topSubRow int
	height    int
	wrap      bool
	wrapWidth int
	tabSize   int
	folds     []editor.FoldRegion
	segments  []lineRange
	// frame is the draw in which the view was rendered; only views rendered
	// in the latest draw are on screen.
	frame uint64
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

// displayRowsLineSegments groups rendered DisplayRows into contiguous logical
// line segments so wrapped continuations collapse and folded gaps stay split.
func displayRowsLineSegments(rows []editor.DisplayRow) []lineRange {
	if len(rows) == 0 {
		return nil
	}
	var segs []lineRange
	segStart, segEnd := rows[0].LogicalRow, rows[0].LogicalRow
	for _, dr := range rows[1:] {
		if dr.LogicalRow == segEnd || dr.LogicalRow == segEnd+1 {
			segEnd = dr.LogicalRow
			continue
		}
		segs = append(segs, lineRange{start: segStart, end: segEnd})
		segStart, segEnd = dr.LogicalRow, dr.LogicalRow
	}
	segs = append(segs, lineRange{start: segStart, end: segEnd})
	return segs
}

func lineSegmentsToByteRanges(b *text.Buffer, segs []lineRange) []syntax.ByteRange {
	if b == nil || b.Len() == 0 || len(segs) == 0 {
		return nil
	}
	out := make([]syntax.ByteRange, 0, len(segs))
	for _, seg := range segs {
		out = append(out, syntax.ByteRange{
			Start: b.LineStart(seg.start),
			End:   lineByteEnd(b, seg.end),
		})
	}
	return mergeByteRanges(out)
}

func (a *App) clearHighlightViews(d *editor.Document) {
	if d == nil || len(a.highlightViews) == 0 {
		return
	}
	for v, rec := range a.highlightViews {
		if rec.doc == d {
			delete(a.highlightViews, v)
		}
	}
}

func (a *App) paneHighlightWrapWidth(p *pane, v *editor.View) int {
	if p == nil || v == nil || p.BodyRect.W <= 0 {
		return 1
	}
	sbW := a.editorScrollbarWidthForPane(p)
	textRight := p.BodyRect.X + p.BodyRect.W - sbW
	gutter := a.gutter(v)
	return max(1, textRight-p.BodyRect.X-gutter)
}

// onEditorViewportRendered records the exact logical-line segments rendered by
// drawEditorPane or drawEditorDisplayMapPane and triggers a query-only refresh
// when any rendered segment lies outside cached highlight coverage.
func (a *App) onEditorViewportRendered(p *pane, v *editor.View, segs []lineRange, height int, wrap bool, wrapWidth int) {
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return
	}
	b := v.Doc.Buffer
	if a.highlightViews == nil {
		a.highlightViews = map[*editor.View]renderedHighlightView{}
	}
	if _, known := a.highlightViews[v]; !known {
		// New views appear only when panes or tabs are created, so pruning
		// here bounds the cache to views still attached to a pane (closed
		// splits leave their views behind while the document stays open).
		a.pruneHighlightViews()
	}
	var foldsCopy []editor.FoldRegion
	if len(v.Folds.Folds) > 0 {
		foldsCopy = append([]editor.FoldRegion(nil), v.Folds.Folds...)
	}
	a.highlightViews[v] = renderedHighlightView{
		doc:       v.Doc,
		buffer:    b,
		version:   b.Version,
		top:       v.Top,
		topSubRow: v.TopSubRow,
		height:    height,
		wrap:      wrap,
		wrapWidth: wrapWidth,
		tabSize:   a.docTabSize(v.Doc),
		folds:     foldsCopy,
		segments:  append([]lineRange(nil), segs...),
		frame:     a.highlightDrawFrame,
	}
	a.ensureHighlightViewportRanges(v.Doc, lineSegmentsToByteRanges(b, segs))
	a.onInlayHintsViewport(v.Doc, segs)
}

// paneVisibleLineSegments returns the rendered logical-line segments for pane p
// and view v. When the cached render snapshot matches current pane/view state it
// is returned directly; otherwise it computes the exact same display rows using
// the same layout, wrap, tab, and fold parameters as render.go.
func (a *App) paneVisibleLineSegments(p *pane, v *editor.View, b *text.Buffer) ([]lineRange, int) {
	if b == nil || b.LineCount() <= 0 {
		return nil, 0
	}
	if p == nil || p.BodyRect.W <= 0 || p.BodyRect.H <= 0 || v == nil {
		h := a.defaultHighlightViewportHeight()
		return []lineRange{{start: 0, end: min(b.LineCount()-1, h-1)}}, h
	}
	height := p.BodyRect.H
	wrap := a.cfg.WordWrap == "on"
	useDisplayMap := wrap || len(v.Folds.Folds) > 0
	wrapWidth := 0
	if useDisplayMap {
		wrapWidth = a.paneHighlightWrapWidth(p, v)
	}
	tabSize := a.docTabSize(v.Doc)
	if rec, ok := a.highlightViews[v]; ok &&
		rec.doc == v.Doc &&
		rec.buffer == b &&
		rec.version == b.Version &&
		rec.top == v.Top &&
		rec.topSubRow == v.TopSubRow &&
		rec.height == height &&
		rec.wrap == wrap &&
		(!useDisplayMap || rec.wrapWidth == wrapWidth) &&
		rec.tabSize == tabSize &&
		slices.Equal(rec.folds, v.Folds.Folds) {
		return rec.segments, height
	}
	if useDisplayMap {
		rows := editor.BuildVisibleRowsInto(nil, editor.ViewportRequest{
			Buffer:     b,
			TopLogical: v.Top,
			TopSubRow:  v.TopSubRow,
			Height:     height,
			Config: editor.DisplayConfig{
				WrapWidth: wrapWidth,
				TabSize:   tabSize,
				Wrap:      wrap,
				Folds:     &v.Folds,
				Inlays:    a.inlayProviderForDoc(v.Doc),
			},
		})
		return displayRowsLineSegments(rows), height
	}
	lastRow := min(v.Top+height, b.LineCount()) - 1
	if lastRow < v.Top {
		return nil, height
	}
	return []lineRange{{start: max(0, v.Top), end: lastRow}}, height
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
		segs, _ := a.paneVisibleLineSegments(p, v, b)
		for _, seg := range segs {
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
// Visible line segments come from the rendered display rows (or identical
// BuildVisibleRows calculation), padded independently before merging so large
// gaps between split viewports or inside collapsed folds are not queried.
// Must run on the UI thread before launching a worker.
func (a *App) highlightViewportRanges(d *editor.Document) []syntax.ByteRange {
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 {
		return nil
	}
	// A detached daemon draws nothing, so snapshots from the last attached
	// frame no longer describe a visible viewport.
	if a.isDetached() {
		return nil
	}
	b := d.Buffer
	lineCount := b.LineCount()

	var raw []syntax.ByteRange
	includeSegments := func(segs []lineRange, height int) {
		if len(segs) == 0 {
			return
		}
		if height <= 0 {
			height = a.defaultHighlightViewportHeight()
		}
		margin := max(highlightViewportMarginLines, height)
		for _, seg := range segs {
			if seg.start >= lineCount {
				continue
			}
			lo := max(0, seg.start-margin)
			hi := min(lineCount-1, seg.end+margin)
			raw = append(raw, syntax.ByteRange{
				Start: b.LineStart(lo),
				End:   lineByteEnd(b, hi),
			})
		}
	}

	// Use the views actually rendered in the latest draw. Layout alone is not
	// enough: Git compare covers editor panes that keep their rectangles, and
	// tiny windows or collapsed splits draw nothing.
	for v, rec := range a.highlightViews {
		if rec.doc != d || rec.buffer != b || rec.frame != a.highlightDrawFrame {
			continue
		}
		if rec.version == b.Version {
			includeSegments(rec.segments, rec.height)
			continue
		}
		// The document changed since the draw, so the snapshot's folds and
		// wrapping describe the old text. The view is still on screen;
		// recompute its rows from the current state.
		for _, p := range a.visiblePanes() {
			if p.Kind == paneEditor && p.ActiveDoc == d && p.activeView() == v {
				segs, height := a.paneVisibleLineSegments(p, v, b)
				includeSegments(segs, height)
				break
			}
		}
	}
	// A document shown in no visible pane (background tab, a split collapsed
	// by a narrow window, or before the first layout) is parsed but not
	// queried; drawing it later requests its visible ranges through
	// onEditorViewportRendered.
	return mergeByteRanges(raw)
}

// pruneHighlightViews drops snapshots for views no longer attached to any
// editor pane as the active view or a cached tab view.
func (a *App) pruneHighlightViews() {
	live := map[*editor.View]bool{}
	for _, p := range a.editorPanes() {
		if v := p.activeView(); v != nil {
			live[v] = true
		}
		for _, v := range p.ViewCache {
			live[v] = true
		}
	}
	for v := range a.highlightViews {
		if !live[v] {
			delete(a.highlightViews, v)
		}
	}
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

// highlightQueryMatchesLast reports whether the next query-only viewport request
// for d is identical to the last completed query for the same buffer, version,
// path, and theme, preventing repeated scheduling on a stationary viewport.
func (a *App) highlightQueryMatchesLast(d *editor.Document, st *docSyntaxState) bool {
	if d == nil || d.Buffer == nil || st == nil {
		return false
	}
	if st.lastQueryBuffer != d.Buffer ||
		st.lastQueryVersion != d.Buffer.Version ||
		st.lastQueryPath != d.Path ||
		st.lastQueryThemeSeq != a.themeSeq {
		return false
	}
	return slices.Equal(st.lastQueryRanges, a.highlightViewportRanges(d))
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

func (a *App) ensureHighlightViewportRanges(d *editor.Document, needed []syntax.ByteRange) {
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 || len(needed) == 0 {
		return
	}
	if !syntax.Supported(d.Path) {
		if d.Buffer.Len() <= 64*1024 || d.Buffer.Len() > 2*1024*1024 || a.highlightRunning[d] {
			return
		}
		hl, ok := a.highlight[d]
		if !ok || hl.Version != d.Buffer.Version || byteRangesContainAll(hl.coveredRanges(), needed) {
			return
		}
		if a.highlightDue[d].IsZero() {
			a.highlightDue[d] = time.Now()
		}
		return
	}
	if d.Buffer.Len() > syntax.MaxFileBytes {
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
	if a.highlightQueryMatchesLast(d, st) {
		return
	}
	if a.highlightDue[d].IsZero() {
		a.highlightDue[d] = time.Now()
	}
}
