package ui

import (
	"runtime"
	"sort"
	"sync"
	"weak"

	"github.com/rivo/uniseg"
	"sunbook/internal/text"
)

const (
	defaultMaxCachedBuffers      = 16
	defaultMaxGraphemeRowsPerBuf = 512
	defaultMaxGraphemesPerBuf    = 65536
	defaultMaxCachedLineBytes    = 16384
	defaultMaxIndentRowsPerBuf   = 512
	defaultMaxIndentScopesPerBuf = 64
)

// cachedGrapheme stores one UAX #29 grapheme cluster's byte range within its
// source line together with its base display width (before tab expansion) and
// fast-path flags matching render.go/putCell semantics.
type cachedGrapheme struct {
	start   int32
	end     int32
	width   uint8
	isTab   bool
	hasCtrl bool
}

type renderCacheStats struct {
	graphemeHits   uint64
	graphemeMisses uint64
	indentHits     uint64
	indentMisses   uint64
	scopeHits      uint64
	scopeMisses    uint64
	evictedBuffers uint64
}

type bufferRenderCache struct {
	buf     *text.Buffer
	version int
	lastUse uint64

	graphemes      map[int][]cachedGrapheme
	totalGraphemes int

	indentTabSize   int
	effectiveIndent map[int]int
	activeScopes    map[int]indentScope
}

func newBufferRenderCache(b *text.Buffer, tick uint64) *bufferRenderCache {
	return &bufferRenderCache{
		buf:             b,
		version:         b.Version,
		lastUse:         tick,
		graphemes:       make(map[int][]cachedGrapheme),
		effectiveIndent: make(map[int]int),
		activeScopes:    make(map[int]indentScope),
	}
}

func (e *bufferRenderCache) syncVersion(version int) {
	if e.version == version {
		return
	}
	clear(e.graphemes)
	e.totalGraphemes = 0
	clear(e.effectiveIndent)
	clear(e.activeScopes)
	e.version = version
	e.indentTabSize = 0
}

func (e *bufferRenderCache) syncIndentTabSize(tabSize int) {
	if e.indentTabSize == tabSize {
		return
	}
	clear(e.effectiveIndent)
	clear(e.activeScopes)
	e.indentTabSize = tabSize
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
		buffers:            make(map[*text.Buffer]*bufferRenderCache),
	}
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
// their byte boundaries and base display widths (max(1, uniseg.Width())).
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
				start: int32(i),
				end:   int32(i + 1),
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
		w := max(1, g.Width())
		if w > 255 {
			w = 255
		}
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
			start:   int32(lo),
			end:     int32(hi),
			width:   uint8(w),
			isTab:   isTab,
			hasCtrl: hasCtrl,
		})
	}
	return out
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
	if gs, ok := e.graphemes[row]; ok {
		rc.stats.graphemeHits++
		return gs, true
	}
	rc.stats.graphemeMisses++
	gs := segmentLineGraphemes(line)
	if (rc.maxGraphemeRows > 0 && len(e.graphemes) >= rc.maxGraphemeRows) ||
		(rc.maxGraphemesPerBuf > 0 && e.totalGraphemes+len(gs) > rc.maxGraphemesPerBuf) {
		clear(e.graphemes)
		e.totalGraphemes = 0
	}
	if rc.maxGraphemesPerBuf <= 0 || len(gs) <= rc.maxGraphemesPerBuf {
		e.graphemes[row] = gs
		e.totalGraphemes += len(gs)
	}
	return gs, true
}

func (rc *renderCache) effectiveLineIndentInEntry(e *bufferRenderCache, b *text.Buffer, row, tabSize int) int {
	if ind, ok := e.effectiveIndent[row]; ok {
		rc.stats.indentHits++
		return ind
	}
	rc.stats.indentMisses++
	ind := effectiveLineIndent(b, row, tabSize)
	if rc.maxIndentRows > 0 && len(e.effectiveIndent) >= rc.maxIndentRows {
		clear(e.effectiveIndent)
	}
	e.effectiveIndent[row] = ind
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
	if sc, ok := e.activeScopes[cursorRow]; ok {
		rc.stats.scopeHits++
		return sc
	}
	rc.stats.scopeMisses++
	sc := computeActiveIndentScopeWith(b, cursorRow, tabSize, func(row int) int {
		return rc.effectiveLineIndentInEntry(e, b, row, tabSize)
	})
	if rc.maxIndentScopes > 0 && len(e.activeScopes) >= rc.maxIndentScopes {
		clear(e.activeScopes)
	}
	e.activeScopes[cursorRow] = sc
	return sc
}

func sliceCachedGraphemes(gs []cachedGrapheme, startByte, endByte int) ([]cachedGrapheme, bool) {
	if startByte >= endByte {
		return nil, true
	}
	if startByte == 0 && len(gs) > 0 && int(gs[len(gs)-1].end) == endByte {
		return gs, true
	}
	i := sort.Search(len(gs), func(i int) bool { return int(gs[i].start) >= startByte })
	if i >= len(gs) || int(gs[i].start) != startByte {
		return nil, false
	}
	j := sort.Search(len(gs)-i, func(k int) bool { return int(gs[i+k].start) >= endByte }) + i
	if j == i || int(gs[j-1].end) != endByte {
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
		it.lo = int(gr.start)
		it.hi = int(gr.end)
		it.width = int(gr.width)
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

func (a *App) pruneRenderCache() {
	rc := a.peekRenderCache()
	if rc == nil || len(rc.buffers) == 0 {
		return
	}
	rc.pruneBuffers(a.hasLiveBuffer)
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
