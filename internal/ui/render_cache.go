package ui

import (
	"runtime"
	"slices"
	"sort"
	"sync"
	"weak"

	"github.com/rivo/uniseg"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

const (
	defaultMaxCachedBuffers      = 16
	defaultMaxGraphemeRowsPerBuf = 512
	defaultMaxGraphemesPerBuf    = 131072
	defaultMaxCachedLineBytes    = 16384
	defaultMaxIndentRowsPerBuf   = 512
	defaultMaxIndentScopesPerBuf = 64
	defaultMaxDisplayLayoutsBuf  = 8
)

// cachedGrapheme stores one UAX #29 grapheme cluster's byte range within its
// source line together with its lossless base display width (before tab
// expansion) and fast-path flags matching render.go/putCell semantics.
type cachedGrapheme struct {
	start   int
	end     int
	width   int
	isTab   bool
	hasCtrl bool
}

type renderCacheStats struct {
	graphemeHits     uint64
	graphemeMisses   uint64
	rawSegmentations uint64
	indentHits       uint64
	indentMisses     uint64
	scopeHits        uint64
	scopeMisses      uint64
	layoutHits       uint64
	layoutMisses     uint64
	evictedBuffers   uint64
	evictedRows      uint64
}

func (s renderCacheStats) totalLineSegmentations() uint64 {
	return s.graphemeMisses + s.rawSegmentations
}

type graphemeCacheEntry struct {
	row       int
	graphemes []cachedGrapheme
	lastFrame uint64
	prev      *graphemeCacheEntry
	next      *graphemeCacheEntry
}

type indentCacheEntry struct {
	row       int
	indent    int
	lastFrame uint64
	prev      *indentCacheEntry
	next      *indentCacheEntry
}

type scopeCacheEntry struct {
	cursorRow int
	scope     indentScope
	lastFrame uint64
	prev      *scopeCacheEntry
	next      *scopeCacheEntry
}

type displayLayoutKey struct {
	topLogical int
	height     int
	wrapWidth  int
	tabSize    int
	wrap       bool
}

type cachedDisplayLayout struct {
	key     displayLayoutKey
	folds   []editor.FoldRegion
	rows    []editor.DisplayRow
	lastUse uint64
}

type bufferRenderCache struct {
	buf     *text.Buffer
	version int
	lastUse uint64

	// Per-row grapheme LRU (head = MRU, tail = LRU).
	graphemes      map[int]*graphemeCacheEntry
	graphemeHead   *graphemeCacheEntry
	graphemeTail   *graphemeCacheEntry
	totalGraphemes int

	// Per-row indent and active-scope LRUs (invalidated on version or tabSize change).
	indentTabSize   int
	effectiveIndent map[int]*indentCacheEntry
	indentHead      *indentCacheEntry
	indentTail      *indentCacheEntry

	activeScopes map[int]*scopeCacheEntry
	scopeHead    *scopeCacheEntry
	scopeTail    *scopeCacheEntry

	// Bounded visible display-row layouts (invalidated on version change).
	displayLayouts []cachedDisplayLayout
}

func newBufferRenderCache(b *text.Buffer, tick uint64) *bufferRenderCache {
	return &bufferRenderCache{
		buf:             b,
		version:         b.Version,
		lastUse:         tick,
		graphemes:       make(map[int]*graphemeCacheEntry),
		effectiveIndent: make(map[int]*indentCacheEntry),
		activeScopes:    make(map[int]*scopeCacheEntry),
	}
}

func (e *bufferRenderCache) clearGraphemes() {
	clear(e.graphemes)
	e.graphemeHead = nil
	e.graphemeTail = nil
	e.totalGraphemes = 0
}

func (e *bufferRenderCache) clearIndent() {
	clear(e.effectiveIndent)
	e.indentHead = nil
	e.indentTail = nil
	clear(e.activeScopes)
	e.scopeHead = nil
	e.scopeTail = nil
}

func (e *bufferRenderCache) syncVersion(version int) {
	if e.version == version {
		return
	}
	e.clearGraphemes()
	e.clearIndent()
	e.displayLayouts = e.displayLayouts[:0]
	e.version = version
	e.indentTabSize = 0
}

func (e *bufferRenderCache) syncIndentTabSize(tabSize int) {
	if e.indentTabSize == tabSize {
		return
	}
	e.clearIndent()
	e.indentTabSize = tabSize
}

func (e *bufferRenderCache) moveGraphemeToFront(ent *graphemeCacheEntry) {
	if ent == nil || ent == e.graphemeHead {
		return
	}
	if ent.prev != nil {
		ent.prev.next = ent.next
	}
	if ent.next != nil {
		ent.next.prev = ent.prev
	} else {
		e.graphemeTail = ent.prev
	}
	ent.prev = nil
	ent.next = e.graphemeHead
	if e.graphemeHead != nil {
		e.graphemeHead.prev = ent
	} else {
		e.graphemeTail = ent
	}
	e.graphemeHead = ent
}

func (e *bufferRenderCache) pushGraphemeFront(ent *graphemeCacheEntry) {
	ent.prev = nil
	ent.next = e.graphemeHead
	if e.graphemeHead != nil {
		e.graphemeHead.prev = ent
	} else {
		e.graphemeTail = ent
	}
	e.graphemeHead = ent
	e.graphemes[ent.row] = ent
	e.totalGraphemes += len(ent.graphemes)
}

func (e *bufferRenderCache) removeGraphemeEntry(ent *graphemeCacheEntry) {
	if ent == nil {
		return
	}
	if ent.prev != nil {
		ent.prev.next = ent.next
	} else {
		e.graphemeHead = ent.next
	}
	if ent.next != nil {
		ent.next.prev = ent.prev
	} else {
		e.graphemeTail = ent.prev
	}
	ent.prev = nil
	ent.next = nil
	delete(e.graphemes, ent.row)
	e.totalGraphemes -= len(ent.graphemes)
}

func (e *bufferRenderCache) moveIndentToFront(ent *indentCacheEntry) {
	if ent == nil || ent == e.indentHead {
		return
	}
	if ent.prev != nil {
		ent.prev.next = ent.next
	}
	if ent.next != nil {
		ent.next.prev = ent.prev
	} else {
		e.indentTail = ent.prev
	}
	ent.prev = nil
	ent.next = e.indentHead
	if e.indentHead != nil {
		e.indentHead.prev = ent
	} else {
		e.indentTail = ent
	}
	e.indentHead = ent
}

func (e *bufferRenderCache) pushIndentFront(ent *indentCacheEntry) {
	ent.prev = nil
	ent.next = e.indentHead
	if e.indentHead != nil {
		e.indentHead.prev = ent
	} else {
		e.indentTail = ent
	}
	e.indentHead = ent
	e.effectiveIndent[ent.row] = ent
}

func (e *bufferRenderCache) removeIndentEntry(ent *indentCacheEntry) {
	if ent == nil {
		return
	}
	if ent.prev != nil {
		ent.prev.next = ent.next
	} else {
		e.indentHead = ent.next
	}
	if ent.next != nil {
		ent.next.prev = ent.prev
	} else {
		e.indentTail = ent.prev
	}
	ent.prev = nil
	ent.next = nil
	delete(e.effectiveIndent, ent.row)
}

func (e *bufferRenderCache) moveScopeToFront(ent *scopeCacheEntry) {
	if ent == nil || ent == e.scopeHead {
		return
	}
	if ent.prev != nil {
		ent.prev.next = ent.next
	}
	if ent.next != nil {
		ent.next.prev = ent.prev
	} else {
		e.scopeTail = ent.prev
	}
	ent.prev = nil
	ent.next = e.scopeHead
	if e.scopeHead != nil {
		e.scopeHead.prev = ent
	} else {
		e.scopeTail = ent
	}
	e.scopeHead = ent
}

func (e *bufferRenderCache) pushScopeFront(ent *scopeCacheEntry) {
	ent.prev = nil
	ent.next = e.scopeHead
	if e.scopeHead != nil {
		e.scopeHead.prev = ent
	} else {
		e.scopeTail = ent
	}
	e.scopeHead = ent
	e.activeScopes[ent.cursorRow] = ent
}

func (e *bufferRenderCache) removeScopeEntry(ent *scopeCacheEntry) {
	if ent == nil {
		return
	}
	if ent.prev != nil {
		ent.prev.next = ent.next
	} else {
		e.scopeHead = ent.next
	}
	if ent.next != nil {
		ent.next.prev = ent.prev
	} else {
		e.scopeTail = ent.prev
	}
	ent.prev = nil
	ent.next = nil
	delete(e.activeScopes, ent.cursorRow)
}

// renderCache caches per-buffer grapheme segmentation, display-map wrap
// layouts, and indentation analysis for editor rendering. Each App owns an
// isolated renderCache used on its UI event loop.
type renderCache struct {
	disabled bool

	maxBuffers         int
	maxGraphemeRows    int
	maxGraphemesPerBuf int
	maxLineBytes       int
	maxIndentRows      int
	maxIndentScopes    int
	maxDisplayLayouts  int

	frameID uint64
	clock   uint64
	buffers map[*text.Buffer]*bufferRenderCache
	stats   renderCacheStats
}

func newRenderCache() *renderCache {
	return &renderCache{
		maxBuffers:         defaultMaxCachedBuffers,
		maxGraphemeRows:    defaultMaxGraphemeRowsPerBuf,
		maxGraphemesPerBuf: defaultMaxGraphemesPerBuf,
		maxLineBytes:       defaultMaxCachedLineBytes,
		maxIndentRows:      defaultMaxIndentRowsPerBuf,
		maxIndentScopes:    defaultMaxIndentScopesPerBuf,
		maxDisplayLayouts:  defaultMaxDisplayLayoutsBuf,
		frameID:            1,
		buffers:            make(map[*text.Buffer]*bufferRenderCache),
	}
}

func (rc *renderCache) beginFrame() {
	if rc == nil {
		return
	}
	rc.frameID++
}

func (rc *renderCache) resetStats() {
	if rc == nil {
		return
	}
	rc.stats = renderCacheStats{}
}

func (rc *renderCache) reset() {
	if rc == nil {
		return
	}
	clear(rc.buffers)
	rc.stats = renderCacheStats{}
}

func (rc *renderCache) dropBuffer(b *text.Buffer) {
	if rc == nil || b == nil {
		return
	}
	delete(rc.buffers, b)
}

func (rc *renderCache) pruneBuffers(isLive func(*text.Buffer) bool) {
	if rc == nil || len(rc.buffers) == 0 {
		return
	}
	for b := range rc.buffers {
		if !isLive(b) {
			delete(rc.buffers, b)
		}
	}
}

func (rc *renderCache) entryFor(b *text.Buffer) *bufferRenderCache {
	rc.clock++
	if e := rc.buffers[b]; e != nil {
		e.lastUse = rc.clock
		e.syncVersion(b.Version)
		return e
	}
	if rc.maxBuffers > 0 {
		for len(rc.buffers) >= rc.maxBuffers {
			var oldestBuf *text.Buffer
			var oldestTick uint64
			first := true
			for k, v := range rc.buffers {
				if first || v.lastUse < oldestTick {
					oldestBuf = k
					oldestTick = v.lastUse
					first = false
				}
			}
			if oldestBuf == nil {
				break
			}
			delete(rc.buffers, oldestBuf)
			rc.stats.evictedBuffers++
		}
	}
	e := newBufferRenderCache(b, rc.clock)
	rc.buffers[b] = e
	return e
}

func normalizeRenderTabSize(tabSize int) int {
	if tabSize <= 0 {
		return 4
	}
	return tabSize
}

// segmentLineGraphemes splits line into UAX #29 grapheme clusters and records
// their byte boundaries and lossless base display widths (max(1, uniseg.Width())).
func segmentLineGraphemes(line string) []cachedGrapheme {
	if len(line) == 0 {
		return nil
	}
	// Pure printable ASCII + tab lines have 1-byte grapheme clusters of base
	// width 1 and no control characters (tabs are expanded dynamically by col).
	asciiOnly := true
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c != '\t' && (c < 0x20 || c >= 0x7f) {
			asciiOnly = false
			break
		}
	}
	if asciiOnly {
		out := make([]cachedGrapheme, len(line))
		for i := 0; i < len(line); i++ {
			out[i] = cachedGrapheme{
				start: i,
				end:   i + 1,
				width: 1,
				isTab: line[i] == '\t',
			}
		}
		return out
	}

	out := make([]cachedGrapheme, 0, len(line))
	g := uniseg.NewGraphemes(line)
	for g.Next() {
		lo, hi := g.Positions()
		str := g.Str()
		isTab := str == "\t"
		hasCtrl := false
		if !isTab {
			for _, r := range str {
				if r < 32 || r == 127 {
					hasCtrl = true
					break
				}
			}
		}
		out = append(out, cachedGrapheme{
			start:   lo,
			end:     hi,
			width:   max(1, g.Width()),
			isTab:   isTab,
			hasCtrl: hasCtrl,
		})
	}
	return out
}

// admitGraphemeRow attempts to insert (row, gs) into e while respecting both
// maxGraphemeRows and maxGraphemesPerBuf. It evicts stale LRU rows (from prior
// frames) one-by-one to make room; if all cached entries were already touched
// in the current frame, it declines admission so an over-budget stationary
// viewport keeps reusing its in-budget cached rows across frames instead of
// thrashing every row on every frame.
func (rc *renderCache) admitGraphemeRow(e *bufferRenderCache, row int, gs []cachedGrapheme) {
	if rc.maxGraphemesPerBuf > 0 && len(gs) > rc.maxGraphemesPerBuf {
		return
	}
	needRows := rc.maxGraphemeRows > 0 && len(e.graphemes) >= rc.maxGraphemeRows
	needGraphemes := rc.maxGraphemesPerBuf > 0 && e.totalGraphemes+len(gs) > rc.maxGraphemesPerBuf
	if needRows || needGraphemes {
		// Check whether enough stale entries (lastFrame < rc.frameID) exist at
		// the LRU tail to satisfy both caps without evicting current-frame rows.
		reclaimRows := 0
		reclaimGraphemes := 0
		for cur := e.graphemeTail; cur != nil && cur.lastFrame < rc.frameID; cur = cur.prev {
			reclaimRows++
			reclaimGraphemes += len(cur.graphemes)
			rowsOK := rc.maxGraphemeRows <= 0 || len(e.graphemes)-reclaimRows < rc.maxGraphemeRows
			graphOK := rc.maxGraphemesPerBuf <= 0 || e.totalGraphemes-reclaimGraphemes+len(gs) <= rc.maxGraphemesPerBuf
			if rowsOK && graphOK {
				for i := 0; i < reclaimRows; i++ {
					e.removeGraphemeEntry(e.graphemeTail)
					rc.stats.evictedRows++
				}
				e.pushGraphemeFront(&graphemeCacheEntry{
					row:       row,
					graphemes: gs,
					lastFrame: rc.frameID,
				})
				return
			}
		}
		// Not enough stale entries: preserve current-frame rows by declining admission.
		return
	}
	e.pushGraphemeFront(&graphemeCacheEntry{
		row:       row,
		graphemes: gs,
		lastFrame: rc.frameID,
	})
}

// lineGraphemes returns the cached grapheme segmentation for (b, b.Version, row).
// It returns (nil, false) when caching is disabled, b is nil, or the line exceeds
// maxLineBytes (so very long lines keep streaming with early viewport exit).
func (rc *renderCache) lineGraphemes(b *text.Buffer, row int, line string) ([]cachedGrapheme, bool) {
	if rc == nil || rc.disabled || b == nil {
		return nil, false
	}
	if len(line) == 0 {
		return nil, true
	}
	if rc.maxLineBytes > 0 && len(line) > rc.maxLineBytes {
		return nil, false
	}
	e := rc.entryFor(b)
	if ent := e.graphemes[row]; ent != nil {
		ent.lastFrame = rc.frameID
		e.moveGraphemeToFront(ent)
		rc.stats.graphemeHits++
		return ent.graphemes, true
	}
	rc.stats.graphemeMisses++
	gs := segmentLineGraphemes(line)
	rc.admitGraphemeRow(e, row, gs)
	return gs, true
}

func (rc *renderCache) effectiveLineIndentInEntry(e *bufferRenderCache, b *text.Buffer, row, tabSize int) int {
	if ent := e.effectiveIndent[row]; ent != nil {
		ent.lastFrame = rc.frameID
		e.moveIndentToFront(ent)
		rc.stats.indentHits++
		return ent.indent
	}
	rc.stats.indentMisses++
	ind := effectiveLineIndent(b, row, tabSize)
	if rc.maxIndentRows > 0 && len(e.effectiveIndent) >= rc.maxIndentRows {
		if e.indentTail != nil && e.indentTail.lastFrame < rc.frameID {
			e.removeIndentEntry(e.indentTail)
		} else {
			return ind
		}
	}
	e.pushIndentFront(&indentCacheEntry{
		row:       row,
		indent:    ind,
		lastFrame: rc.frameID,
	})
	return ind
}

func (rc *renderCache) effectiveLineIndent(b *text.Buffer, row, tabSize int) int {
	if b == nil || row < 0 || row >= b.LineCount() {
		return 0
	}
	tabSize = normalizeRenderTabSize(tabSize)
	if rc == nil || rc.disabled {
		return effectiveLineIndent(b, row, tabSize)
	}
	e := rc.entryFor(b)
	e.syncIndentTabSize(tabSize)
	return rc.effectiveLineIndentInEntry(e, b, row, tabSize)
}

func (rc *renderCache) activeIndentScope(b *text.Buffer, cursorRow, tabSize int) indentScope {
	if b == nil || cursorRow < 0 || cursorRow >= b.LineCount() {
		return indentScope{col: -1}
	}
	tabSize = normalizeRenderTabSize(tabSize)
	if rc == nil || rc.disabled {
		return computeActiveIndentScope(b, cursorRow, tabSize)
	}
	e := rc.entryFor(b)
	e.syncIndentTabSize(tabSize)
	if ent := e.activeScopes[cursorRow]; ent != nil {
		ent.lastFrame = rc.frameID
		e.moveScopeToFront(ent)
		rc.stats.scopeHits++
		return ent.scope
	}
	rc.stats.scopeMisses++
	sc := computeActiveIndentScopeWith(b, cursorRow, tabSize, func(row int) int {
		return rc.effectiveLineIndentInEntry(e, b, row, tabSize)
	})
	if rc.maxIndentScopes > 0 && len(e.activeScopes) >= rc.maxIndentScopes {
		if e.scopeTail != nil && e.scopeTail.lastFrame < rc.frameID {
			e.removeScopeEntry(e.scopeTail)
		} else {
			return sc
		}
	}
	e.pushScopeFront(&scopeCacheEntry{
		cursorRow: cursorRow,
		scope:     sc,
		lastFrame: rc.frameID,
	})
	return sc
}

// wrapLineFromGraphemes produces the exact same visual wrap segments as
// editor.WrapLine while reusing pre-segmented cachedGrapheme entries.
func wrapLineFromGraphemes(line string, gs []cachedGrapheme, width, tabSize int) []editor.WrapSegment {
	if width <= 0 || line == "" {
		return []editor.WrapSegment{{StartByte: 0, EndByte: len(line)}}
	}
	if tabSize <= 0 {
		tabSize = 4
	}
	var segs []editor.WrapSegment
	segStartIdx := 0
	segStart := 0
	col := 0
	lastSpaceIdx := -1
	lastSpaceByte := -1
	lastSpaceWidth := 0

	for i, gr := range gs {
		lo, hi := gr.start, gr.end
		gw := gr.width
		if gr.isTab {
			gw = tabSize - col%tabSize
		}
		if col > 0 && col+gw > width {
			breakIdx := i
			breakAt := lo
			breakW := col
			if lastSpaceByte > segStart && lastSpaceWidth*2 >= width {
				breakIdx = lastSpaceIdx
				breakAt = lastSpaceByte
				breakW = lastSpaceWidth
			}
			segs = append(segs, editor.WrapSegment{StartByte: segStart, EndByte: breakAt, Width: breakW})
			segStartIdx = breakIdx
			segStart = breakAt
			lastSpaceIdx = -1
			lastSpaceByte = -1
			lastSpaceWidth = 0
			col = 0
			for k := segStartIdx; k < i; k++ {
				if gs[k].isTab {
					col += tabSize - col%tabSize
				} else {
					col += gs[k].width
				}
			}
			if gr.isTab {
				gw = tabSize - col%tabSize
			}
		}
		col += gw
		if gr.isTab || (hi-lo == 1 && line[lo] == ' ') {
			lastSpaceIdx = i + 1
			lastSpaceByte = hi
			lastSpaceWidth = col
		}
	}
	segs = append(segs, editor.WrapSegment{StartByte: segStart, EndByte: len(line), Width: col})
	return segs
}

// visibleRows returns the visible display rows matching editor.BuildVisibleRows,
// reusing both a bounded per-buffer layout cache and cached grapheme arrays
// when wrapping lines.
func (rc *renderCache) visibleRows(b *text.Buffer, topLogical, height, wrapWidth, tabSize int, wrap bool, folds *editor.FoldSet) []editor.DisplayRow {
	if b == nil || height <= 0 {
		return nil
	}
	tabSize = normalizeRenderTabSize(tabSize)
	if rc == nil || rc.disabled {
		if rc != nil {
			rc.stats.layoutMisses++
		}
		return editor.BuildVisibleRows(b, topLogical, height, wrapWidth, tabSize, wrap, folds)
	}
	var foldSlice []editor.FoldRegion
	if folds != nil {
		foldSlice = folds.Folds
	}
	key := displayLayoutKey{
		topLogical: topLogical,
		height:     height,
		wrapWidth:  wrapWidth,
		tabSize:    tabSize,
		wrap:       wrap,
	}
	e := rc.entryFor(b)
	for i := range e.displayLayouts {
		if e.displayLayouts[i].key == key && slices.Equal(e.displayLayouts[i].folds, foldSlice) {
			e.displayLayouts[i].lastUse = rc.clock
			rc.stats.layoutHits++
			return e.displayLayouts[i].rows
		}
	}
	rc.stats.layoutMisses++
	rows := rc.buildVisibleRows(b, topLogical, height, wrapWidth, tabSize, wrap, folds)

	if rc.maxDisplayLayouts > 0 {
		var foldCopy []editor.FoldRegion
		if len(foldSlice) > 0 {
			foldCopy = append([]editor.FoldRegion(nil), foldSlice...)
		}
		entry := cachedDisplayLayout{
			key:     key,
			folds:   foldCopy,
			rows:    rows,
			lastUse: rc.clock,
		}
		if len(e.displayLayouts) < rc.maxDisplayLayouts {
			e.displayLayouts = append(e.displayLayouts, entry)
		} else {
			oldestIdx := 0
			for i := 1; i < len(e.displayLayouts); i++ {
				if e.displayLayouts[i].lastUse < e.displayLayouts[oldestIdx].lastUse {
					oldestIdx = i
				}
			}
			e.displayLayouts[oldestIdx] = entry
		}
	}
	return rows
}

func (rc *renderCache) buildVisibleRows(b *text.Buffer, topLogical, height, wrapWidth, tabSize int, wrap bool, folds *editor.FoldSet) []editor.DisplayRow {
	lineCount := b.LineCount()
	row := folds.NextVisibleLine(topLogical, lineCount)
	out := make([]editor.DisplayRow, 0, height)
	for len(out) < height && row < lineCount {
		line := b.Line(row)
		folded := folds.FoldedCount(row)
		if !wrap || wrapWidth <= 0 {
			out = append(out, editor.DisplayRow{
				LogicalRow:  row,
				StartByte:   0,
				EndByte:     len(line),
				FoldedLines: folded,
			})
		} else {
			var segs []editor.WrapSegment
			if gs, ok := rc.lineGraphemes(b, row, line); ok {
				segs = wrapLineFromGraphemes(line, gs, wrapWidth, tabSize)
			} else {
				if len(line) > 0 {
					rc.stats.rawSegmentations++
				}
				segs = editor.WrapLine(line, wrapWidth, tabSize)
			}
			for i, seg := range segs {
				if len(out) >= height {
					break
				}
				dr := editor.DisplayRow{
					LogicalRow:   row,
					StartByte:    seg.StartByte,
					EndByte:      seg.EndByte,
					Continuation: i > 0,
				}
				if i == len(segs)-1 {
					dr.FoldedLines = folded
				}
				out = append(out, dr)
			}
		}
		if folded > 0 {
			row += folded + 1
		} else {
			row++
		}
		if row < lineCount {
			row = folds.NextVisibleLine(row, lineCount)
		}
	}
	return out
}

func sliceCachedGraphemes(gs []cachedGrapheme, startByte, endByte int) ([]cachedGrapheme, bool) {
	if startByte >= endByte {
		return nil, true
	}
	if startByte == 0 && len(gs) > 0 && gs[len(gs)-1].end == endByte {
		return gs, true
	}
	i := sort.Search(len(gs), func(i int) bool { return gs[i].start >= startByte })
	if i >= len(gs) || gs[i].start != startByte {
		return nil, false
	}
	j := sort.Search(len(gs)-i, func(k int) bool { return gs[i+k].start >= endByte }) + i
	if j == i || gs[j-1].end != endByte {
		return nil, false
	}
	return gs[i:j], true
}

// graphemeIter iterates graphemes of line[startByte:endByte], reporting lo/hi
// as byte offsets in line. When cached graphemes are available, it iterates the
// cached slice without allocating a uniseg iterator; otherwise it streams via
// uniseg.NewGraphemes directly.
type graphemeIter struct {
	line      string
	startByte int
	cached    []cachedGrapheme
	idx       int
	g         *uniseg.Graphemes
	useRaw    bool

	lo      int
	hi      int
	width   int
	isTab   bool
	hasCtrl bool
}

func newGraphemeIter(rc *renderCache, b *text.Buffer, row int, line string, startByte, endByte int) graphemeIter {
	if gs, ok := rc.lineGraphemes(b, row, line); ok {
		if sub, aligned := sliceCachedGraphemes(gs, startByte, endByte); aligned {
			return graphemeIter{
				line:      line,
				startByte: startByte,
				cached:    sub,
			}
		}
	}
	if rc != nil && startByte < endByte {
		rc.stats.rawSegmentations++
	}
	return graphemeIter{
		line:      line,
		startByte: startByte,
		g:         uniseg.NewGraphemes(line[startByte:endByte]),
		useRaw:    true,
	}
}

func (it *graphemeIter) next() bool {
	if !it.useRaw {
		if it.idx >= len(it.cached) {
			return false
		}
		gr := it.cached[it.idx]
		it.idx++
		it.lo = gr.start
		it.hi = gr.end
		it.width = gr.width
		it.isTab = gr.isTab
		it.hasCtrl = gr.hasCtrl
		return true
	}
	if it.g == nil || !it.g.Next() {
		return false
	}
	lo, hi := it.g.Positions()
	it.lo = it.startByte + lo
	it.hi = it.startByte + hi
	it.width = max(1, it.g.Width())
	it.isTab = it.hi-it.lo == 1 && it.line[it.lo] == '\t'
	it.hasCtrl = false
	return true
}

// appRenderCacheRegistry associates each live App with its own renderCache
// using weak pointers + runtime.AddCleanup so neither App nor cached buffers
// leak after an App becomes unreachable.
var appRenderCacheRegistry struct {
	mu      sync.Mutex
	entries map[weak.Pointer[App]]*renderCache
}

func cleanupAppRenderCache(wp weak.Pointer[App]) {
	appRenderCacheRegistry.mu.Lock()
	delete(appRenderCacheRegistry.entries, wp)
	appRenderCacheRegistry.mu.Unlock()
}

func (a *App) renderCache() *renderCache {
	if a == nil {
		return nil
	}
	wp := weak.Make(a)
	appRenderCacheRegistry.mu.Lock()
	if appRenderCacheRegistry.entries == nil {
		appRenderCacheRegistry.entries = make(map[weak.Pointer[App]]*renderCache)
	}
	rc := appRenderCacheRegistry.entries[wp]
	if rc == nil {
		rc = newRenderCache()
		appRenderCacheRegistry.entries[wp] = rc
		runtime.AddCleanup(a, cleanupAppRenderCache, wp)
	}
	appRenderCacheRegistry.mu.Unlock()
	return rc
}

func (a *App) peekRenderCache() *renderCache {
	if a == nil {
		return nil
	}
	wp := weak.Make(a)
	appRenderCacheRegistry.mu.Lock()
	rc := appRenderCacheRegistry.entries[wp]
	appRenderCacheRegistry.mu.Unlock()
	return rc
}

func (a *App) setRenderCacheDisabled(disabled bool) {
	rc := a.renderCache()
	if rc != nil {
		rc.disabled = disabled
	}
}

func (a *App) beginRenderFrame() {
	rc := a.peekRenderCache()
	if rc == nil {
		return
	}
	rc.beginFrame()
	if len(rc.buffers) > 0 {
		rc.pruneBuffers(a.hasLiveBuffer)
	}
}

func (a *App) hasLiveBuffer(b *text.Buffer) bool {
	if a == nil || b == nil {
		return false
	}
	for _, d := range a.docs {
		if d != nil && d.Buffer == b {
			return true
		}
	}
	if a.preview != nil && a.preview.Buffer == b {
		return true
	}
	if p := a.pluginPreview(); p != nil {
		if p.StaticBuffer == b {
			return true
		}
		if p.Outcome.doc != nil && p.Outcome.doc.Buffer == b {
			return true
		}
	}
	for _, v := range a.views {
		if v != nil && v.Doc != nil && v.Doc.Buffer == b {
			return true
		}
	}
	return paneNodeHasBuffer(a.paneRoot, b)
}

func paneNodeHasBuffer(n *paneNode, b *text.Buffer) bool {
	if n == nil {
		return false
	}
	if p := n.Pane; p != nil {
		if p.ActiveDoc != nil && p.ActiveDoc.Buffer == b {
			return true
		}
		for _, d := range p.Tabs {
			if d != nil && d.Buffer == b {
				return true
			}
		}
		return false
	}
	return paneNodeHasBuffer(n.First, b) || paneNodeHasBuffer(n.Second, b)
}
