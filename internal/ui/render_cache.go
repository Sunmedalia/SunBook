package ui

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	"sunbook/internal/text"
)

const (
	defaultMaxCachedBuffers      = 16
	defaultMaxGraphemeRowsPerBuf = 512
	defaultMaxGraphemesPerBuf    = 131072
	defaultMaxCachedLineBytes    = 16384
	defaultMaxIndentRowsPerBuf   = 512
	defaultMaxIndentScopesPerBuf = 64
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
	evictedBuffers   uint64
	evictedRows      uint64
}

func (s renderCacheStats) totalLineSegmentations() uint64 {
	return s.graphemeMisses + s.rawSegmentations
}

type graphemeCacheEntry struct {
	row       int
	graphemes []cachedGrapheme
	asciiOnly bool
	asciiLen  int
	lastFrame uint64
	prev      *graphemeCacheEntry
	next      *graphemeCacheEntry
}

func (g *graphemeCacheEntry) count() int {
	if g.asciiOnly {
		return g.asciiLen
	}
	return len(g.graphemes)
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

type lineIndentMeta struct {
	indent     int
	blank      bool
	closeStart bool
	openEnd    bool
}

func computeLineIndentMeta(line string, tabSize int) lineIndentMeta {
	indent, blank := lineIndentInfo(line, tabSize)
	if blank {
		return lineIndentMeta{indent: indent, blank: true}
	}
	trimmed := strings.TrimSpace(line)
	return lineIndentMeta{
		indent:     indent,
		blank:      false,
		closeStart: startsWithClosingDelim(trimmed),
		openEnd:    endsWithOpeningDelim(trimmed),
	}
}

func computeLineIndentMetaParts(prefix, middle, suffix string, tabSize int) lineIndentMeta {
	if tabSize <= 0 {
		tabSize = 4
	}
	parts := [3]string{prefix, middle, suffix}
	indent := 0
	blank := true
	var firstNonSpace byte
	for _, s := range parts {
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c == ' ' {
				indent++
			} else if c == '\t' {
				indent += tabSize - indent%tabSize
			} else {
				blank = false
				goto foundFirst
			}
		}
	}
foundFirst:
	if blank {
		return lineIndentMeta{indent: indent, blank: true}
	}
	// Find first non-whitespace byte (for startsWithClosingDelim) and last
	// non-whitespace byte (for endsWithOpeningDelim), matching strings.TrimSpace.
	for _, s := range parts {
		for i := 0; i < len(s); {
			r, sz := utf8.DecodeRuneInString(s[i:])
			if !unicode.IsSpace(r) {
				if sz == 1 {
					firstNonSpace = s[i]
				}
				goto foundStart
			}
			i += sz
		}
	}
foundStart:
	var lastNonSpace byte
	for p := 2; p >= 0; p-- {
		s := parts[p]
		for i := len(s); i > 0; {
			r, sz := utf8.DecodeLastRuneInString(s[:i])
			if !unicode.IsSpace(r) {
				if sz == 1 {
					lastNonSpace = s[i-1]
				}
				goto foundEnd
			}
			i -= sz
		}
	}
foundEnd:
	closeStart := firstNonSpace == '}' || firstNonSpace == ']' || firstNonSpace == ')'
	openEnd := lastNonSpace == '{' || lastNonSpace == '[' || lastNonSpace == '(' || lastNonSpace == ':'
	return lineIndentMeta{
		indent:     indent,
		blank:      false,
		closeStart: closeStart,
		openEnd:    openEnd,
	}
}

func (e *bufferRenderCache) syncVersion(b *text.Buffer) {
	if e.version == b.Version {
		return
	}
	if e.version == b.Version-1 && len(b.LastEdits) > 0 && len(b.LastRemoved) == len(b.LastEdits) {
		singleLine := true
		for i, ed := range b.LastEdits {
			if strings.IndexByte(ed.Text, '\n') >= 0 || strings.IndexByte(b.LastRemoved[i], '\n') >= 0 {
				singleLine = false
				break
			}
		}
		if singleLine {
			indentChanged := e.indentTabSize <= 0 || len(b.LastEdits) > 1
			delta := 0
			for i, ed := range b.LastEdits {
				newStart := ed.Start + delta
				row, colByte := b.Position(newStart)
				if ent := e.graphemes[row]; ent != nil {
					e.removeGraphemeEntry(ent)
				}
				if !indentChanged {
					newLine := b.Line(row)
					endCol := colByte + len(ed.Text)
					if colByte >= 0 && endCol <= len(newLine) {
						newMeta := computeLineIndentMeta(newLine, e.indentTabSize)
						oldMeta := computeLineIndentMetaParts(newLine[:colByte], b.LastRemoved[i], newLine[endCol:], e.indentTabSize)
						if newMeta != oldMeta {
							indentChanged = true
						}
					} else {
						indentChanged = true
					}
				}
				delta += len(ed.Text) - (ed.End - ed.Start)
			}
			if indentChanged {
				e.clearIndent()
			}
			e.version = b.Version
			return
		}
	}
	e.clearGraphemes()
	e.clearIndent()
	e.version = b.Version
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
	e.totalGraphemes += ent.count()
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
	e.totalGraphemes -= ent.count()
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

// renderCache caches per-buffer grapheme segmentation and indentation analysis
// for editor rendering. Each App owns an isolated renderCache used on its UI
// event loop.
type renderCache struct {
	disabled bool

	maxBuffers         int
	maxGraphemeRows    int
	maxGraphemesPerBuf int
	maxLineBytes       int
	maxIndentRows      int
	maxIndentScopes    int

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
		e.syncVersion(b)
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

func isPureASCIILine(line string) bool {
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c != '\t' && (c < 0x20 || c >= 0x7f) {
			return false
		}
	}
	return true
}

// segmentLineGraphemes splits line into UAX #29 grapheme clusters and records
// their byte boundaries and lossless base display widths (max(1, uniseg.Width())).
func segmentLineGraphemes(line string) []cachedGrapheme {
	if len(line) == 0 {
		return nil
	}
	// Pure printable ASCII + tab lines have 1-byte grapheme clusters of base
	// width 1 and no control characters (tabs are expanded dynamically by col).
	if isPureASCIILine(line) {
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
	// out was sized for one grapheme per byte; combining-heavy lines hold far
	// fewer graphemes, and the cache budget counts graphemes, so keep only
	// what is used.
	if cap(out) > len(out) {
		out = append(make([]cachedGrapheme, 0, len(out)), out...)
	}
	return out
}

// admitGraphemeRow attempts to insert (row, gs) into e while respecting both
// maxGraphemeRows and maxGraphemesPerBuf. It evicts stale LRU rows (from prior
// frames) one-by-one to make room; if all cached entries were already touched
// in the current frame, it declines admission so an over-budget stationary
// viewport keeps reusing its in-budget cached rows across frames instead of
// thrashing every row on every frame.
func (rc *renderCache) admitGraphemeEntry(e *bufferRenderCache, ent *graphemeCacheEntry) {
	n := ent.count()
	if rc.maxGraphemesPerBuf > 0 && n > rc.maxGraphemesPerBuf {
		return
	}
	needRows := rc.maxGraphemeRows > 0 && len(e.graphemes) >= rc.maxGraphemeRows
	needGraphemes := rc.maxGraphemesPerBuf > 0 && e.totalGraphemes+n > rc.maxGraphemesPerBuf
	if needRows || needGraphemes {
		// Check whether enough stale entries (lastFrame < rc.frameID) exist at
		// the LRU tail to satisfy both caps without evicting current-frame rows.
		reclaimRows := 0
		reclaimGraphemes := 0
		for cur := e.graphemeTail; cur != nil && cur.lastFrame < rc.frameID; cur = cur.prev {
			reclaimRows++
			reclaimGraphemes += cur.count()
			rowsOK := rc.maxGraphemeRows <= 0 || len(e.graphemes)-reclaimRows < rc.maxGraphemeRows
			graphOK := rc.maxGraphemesPerBuf <= 0 || e.totalGraphemes-reclaimGraphemes+n <= rc.maxGraphemesPerBuf
			if rowsOK && graphOK {
				for i := 0; i < reclaimRows; i++ {
					e.removeGraphemeEntry(e.graphemeTail)
					rc.stats.evictedRows++
				}
				e.pushGraphemeFront(ent)
				return
			}
		}
		// Not enough stale entries: preserve current-frame rows by declining admission.
		return
	}
	e.pushGraphemeFront(ent)
}

func (rc *renderCache) admitGraphemeRow(e *bufferRenderCache, row int, gs []cachedGrapheme) {
	rc.admitGraphemeEntry(e, &graphemeCacheEntry{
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
		if ent.asciiOnly && ent.graphemes == nil {
			ent.graphemes = segmentLineGraphemes(line)
		}
		return ent.graphemes, true
	}
	// A line has at most len(line) graphemes. When even that bound may not fit
	// without evicting rows drawn this frame, segmenting would build an array
	// only to reject it; stream the line instead, stopping at the viewport edge.
	if !rc.graphemeRoomFor(e, len(line)) {
		return nil, false
	}
	rc.stats.graphemeMisses++
	gs := segmentLineGraphemes(line)
	rc.admitGraphemeRow(e, row, gs)
	return gs, true
}

// lineGraphemeEntry returns a cached or newly admitted graphemeCacheEntry without
// allocating a []cachedGrapheme slice for pure-ASCII lines.
func (rc *renderCache) lineGraphemeEntry(b *text.Buffer, row int, line string) (*graphemeCacheEntry, bool) {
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
		return ent, true
	}
	if !rc.graphemeRoomFor(e, len(line)) {
		return nil, false
	}
	rc.stats.graphemeMisses++
	if isPureASCIILine(line) {
		ent := &graphemeCacheEntry{
			row:       row,
			asciiOnly: true,
			asciiLen:  len(line),
			lastFrame: rc.frameID,
		}
		rc.admitGraphemeEntry(e, ent)
		return ent, true
	}
	gs := segmentLineGraphemes(line)
	ent := &graphemeCacheEntry{
		row:       row,
		graphemes: gs,
		lastFrame: rc.frameID,
	}
	rc.admitGraphemeEntry(e, ent)
	return ent, true
}

// graphemeRoomFor reports whether a row of n graphemes can be admitted into e,
// counting stale (previous-frame) LRU rows as reclaimable, without changing e.
func (rc *renderCache) graphemeRoomFor(e *bufferRenderCache, n int) bool {
	if rc.maxGraphemesPerBuf > 0 && n > rc.maxGraphemesPerBuf {
		return false
	}
	rows, total := len(e.graphemes), e.totalGraphemes
	fits := func() bool {
		return (rc.maxGraphemeRows <= 0 || rows < rc.maxGraphemeRows) &&
			(rc.maxGraphemesPerBuf <= 0 || total+n <= rc.maxGraphemesPerBuf)
	}
	for cur := e.graphemeTail; !fits(); cur = cur.prev {
		if cur == nil || cur.lastFrame >= rc.frameID {
			return false
		}
		rows--
		total -= cur.count()
	}
	return true
}

// cachedLineGraphemeEntry returns the cached entry for (b, b.Version, row) only
// when it is already cached; it never segments or admits a line.
func (rc *renderCache) cachedLineGraphemeEntry(b *text.Buffer, row int, line string) (*graphemeCacheEntry, bool) {
	if rc == nil || rc.disabled || b == nil {
		return nil, false
	}
	if len(line) == 0 {
		return nil, true
	}
	e := rc.entryFor(b)
	if ent := e.graphemes[row]; ent != nil {
		ent.lastFrame = rc.frameID
		e.moveGraphemeToFront(ent)
		rc.stats.graphemeHits++
		return ent, true
	}
	return nil, false
}

func columnFromASCII(seg string, relOffset, tab int) int {
	if relOffset <= 0 {
		return 0
	}
	tab = max(1, tab)
	limit := min(relOffset, len(seg))
	col := 0
	for i := 0; i < limit; i++ {
		if seg[i] == '\t' {
			col += tab - col%tab
		} else {
			col++
		}
	}
	return col
}

func columnFromGraphemes(gs []cachedGrapheme, startByte, relOffset, tab int) int {
	if relOffset <= 0 {
		return 0
	}
	tab = max(1, tab)
	limit := startByte + relOffset
	col := 0
	for _, gr := range gs {
		if gr.start >= limit {
			break
		}
		if gr.isTab {
			col += tab - col%tab
		} else {
			col += gr.width
		}
	}
	return col
}

// segmentColumn computes the visual column at byte offset relOffset within
// line[startByte:endByte], matching text.Column semantics while reusing cached
// line graphemes. When caching is disabled, the line exceeds maxLineBytes, or
// the slice is not aligned to grapheme boundaries, it falls back to text.Column
// and records a raw segmentation.
func (rc *renderCache) segmentColumn(b *text.Buffer, row int, line string, startByte, endByte, relOffset, tab int) int {
	if relOffset <= 0 || startByte >= endByte {
		return 0
	}
	// Reuse the row only if drawing already cached it; a row that was not
	// admitted falls back to text.Column, which scans just the prefix.
	if ent, ok := rc.cachedLineGraphemeEntry(b, row, line); ok {
		if ent == nil {
			return 0
		}
		if ent.asciiOnly {
			return columnFromASCII(line[startByte:endByte], relOffset, tab)
		}
		if sub, aligned := sliceCachedGraphemes(ent.graphemes, startByte, endByte); aligned {
			return columnFromGraphemes(sub, startByte, relOffset, tab)
		}
	}
	if rc != nil {
		rc.stats.rawSegmentations++
	}
	return text.Column(line[startByte:endByte], relOffset, tab)
}

func (rc *renderCache) lineColumn(b *text.Buffer, row int, line string, offset, tab int) int {
	return rc.segmentColumn(b, row, line, 0, len(line), offset, tab)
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
	endByte   int
	cached    []cachedGrapheme
	idx       int
	g         *uniseg.Graphemes
	ascii     bool
	useRaw    bool

	lo      int
	hi      int
	width   int
	isTab   bool
	hasCtrl bool
}

func newGraphemeIter(rc *renderCache, b *text.Buffer, row int, line string, startByte, endByte int) graphemeIter {
	if ent, ok := rc.lineGraphemeEntry(b, row, line); ok {
		if ent == nil {
			return graphemeIter{line: line, startByte: startByte, endByte: startByte}
		}
		if ent.asciiOnly {
			return graphemeIter{
				line:      line,
				startByte: startByte,
				endByte:   endByte,
				idx:       startByte,
				ascii:     true,
			}
		}
		if sub, aligned := sliceCachedGraphemes(ent.graphemes, startByte, endByte); aligned {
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
	if it.ascii {
		if it.idx >= it.endByte {
			return false
		}
		i := it.idx
		it.idx = i + 1
		it.lo = i
		it.hi = i + 1
		it.width = 1
		it.isTab = it.line[i] == '\t'
		it.hasCtrl = false
		return true
	}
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

func (a *App) renderCache() *renderCache {
	if a == nil {
		return nil
	}
	if a.rc == nil {
		a.rc = newRenderCache()
	}
	return a.rc
}

func (a *App) peekRenderCache() *renderCache {
	if a == nil {
		return nil
	}
	return a.rc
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
