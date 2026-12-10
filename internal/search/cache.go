package search

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultMaxCacheContentBytes = 32 * 1024 * 1024 // 32 MiB across 16 shards
	maxSingleCachedFileBytes    = 512 * 1024       // 512 KiB per cached file
	maxCachedTreeEntries        = 50_000
	maxWatchedRoots             = 8
	cacheShardCount             = 16
	maxClockRef                 = 3
	binarySentinelCostBytes     = 256
)

type cacheCtxKey struct{}

// WithCache attaches a WorkspaceCache to ctx so search.Run and search.ListFiles
// can serve warm in-memory results without altering their function signatures.
func WithCache(ctx context.Context, c *WorkspaceCache) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, cacheCtxKey{}, c)
}

// CacheFromContext retrieves the WorkspaceCache attached to ctx, if any.
func CacheFromContext(ctx context.Context) *WorkspaceCache {
	if ctx == nil {
		return nil
	}
	if c, ok := ctx.Value(cacheCtxKey{}).(*WorkspaceCache); ok {
		return c
	}
	return nil
}

// SearchReadKind describes the result of a content cache lookup during search.
type SearchReadKind uint8

const (
	SearchReadBytes SearchReadKind = iota
	SearchReadSkipBinary
	SearchReadStreamFromDisk
)

// SearchReadResult holds the outcome of reading a file through WorkspaceCache.
type SearchReadResult struct {
	Kind SearchReadKind
	Data []byte
}

type treeKey struct {
	rootKey       string
	includeHidden bool
}

type treeRecord struct {
	root         string
	files        []string
	watcherID    uint64
	watcherEpoch uint64
	builtAt      time.Time
}

type treeInFlight struct {
	done chan struct{}
	rec  *treeRecord
	err  error
}

type contentEntry struct {
	size         int64
	mtimeNs      int64
	watcherID    uint64
	contentEpoch uint64
	genNum       uint64
	isBinary     bool
	refCount     atomic.Uint32
	data         []byte
}

func (e *contentEntry) costBytes() int {
	if e.isBinary {
		return binarySentinelCostBytes
	}
	return len(e.data)
}

type clockNode struct {
	key string
	gen uint64
}

type contentShard struct {
	mu         sync.RWMutex
	entries    map[string]*contentEntry
	ring       []clockNode
	nextGen    uint64
	totalBytes int
	maxBytes   int
	hits       atomic.Uint64
	misses     atomic.Uint64
}

func newContentShard(maxBytes int) *contentShard {
	return &contentShard{
		entries:  make(map[string]*contentEntry, 64),
		maxBytes: maxBytes,
	}
}

func touchContentEntry(e *contentEntry) {
	for {
		cur := e.refCount.Load()
		if cur >= maxClockRef {
			return
		}
		if e.refCount.CompareAndSwap(cur, cur+1) {
			return
		}
	}
}

func (s *contentShard) compactLocked() {
	if len(s.ring) <= len(s.entries)*2+128 {
		return
	}
	kept := s.ring[:0]
	for _, n := range s.ring {
		if e, ok := s.entries[n.key]; ok && e.genNum == n.gen {
			kept = append(kept, n)
		}
	}
	s.ring = kept
}

func (s *contentShard) insertLocked(key string, size, mtimeNs int64, watcherID, contentEpoch uint64, isBinary bool, data []byte) {
	blen := len(data)
	if isBinary {
		blen = binarySentinelCostBytes
		data = nil
	}
	if (!isBinary && blen > maxSingleCachedFileBytes) || blen > s.maxBytes {
		s.removeLocked(key)
		return
	}
	if existing, ok := s.entries[key]; ok {
		newTotal := s.totalBytes - existing.costBytes() + blen
		if newTotal <= s.maxBytes {
			existing.size = size
			existing.mtimeNs = mtimeNs
			existing.watcherID = watcherID
			existing.contentEpoch = contentEpoch
			existing.isBinary = isBinary
			existing.data = data
			touchContentEntry(existing)
			s.totalBytes = newTotal
			return
		}
		s.totalBytes -= existing.costBytes()
		delete(s.entries, key)
	}

	maxSpins := len(s.ring)*(maxClockRef+1) + 4
	for spins := 0; s.totalBytes+blen > s.maxBytes && spins < maxSpins && len(s.ring) > 0; spins++ {
		head := s.ring[0]
		s.ring = s.ring[1:]
		e, ok := s.entries[head.key]
		if !ok || e.genNum != head.gen {
			continue
		}
		if rc := e.refCount.Load(); rc > 0 {
			e.refCount.Store(rc - 1)
			s.ring = append(s.ring, head)
			continue
		}
		s.totalBytes -= e.costBytes()
		delete(s.entries, head.key)
	}
	if s.totalBytes+blen > s.maxBytes {
		return
	}
	s.nextGen++
	gen := s.nextGen
	s.totalBytes += blen
	s.ring = append(s.ring, clockNode{key: key, gen: gen})
	s.entries[key] = &contentEntry{
		size:         size,
		mtimeNs:      mtimeNs,
		watcherID:    watcherID,
		contentEpoch: contentEpoch,
		genNum:       gen,
		isBinary:     isBinary,
		data:         data,
	}
	s.compactLocked()
}

func (s *contentShard) removeLocked(key string) {
	if old, ok := s.entries[key]; ok {
		s.totalBytes -= old.costBytes()
		delete(s.entries, key)
		s.compactLocked()
	}
}

func (s *contentShard) removeUnderLocked(prefixClean, prefixSlash string) {
	if len(s.entries) == 0 || prefixClean == "" {
		return
	}
	removedAny := false
	for k, e := range s.entries {
		if k == prefixClean || strings.HasPrefix(k, prefixSlash) {
			s.totalBytes -= e.costBytes()
			delete(s.entries, k)
			removedAny = true
		}
	}
	if removedAny {
		s.compactLocked()
	}
}

func (s *contentShard) clearLocked() {
	clear(s.entries)
	s.ring = s.ring[:0]
	s.totalBytes = 0
}

type dirWatcher interface {
	ID() uint64
	Active() bool
	TreeEpoch() uint64
	ContentEpoch() uint64
	BumpTreeEpoch()
	BumpContentEpoch()
	Stop()
}

type watchedRoot struct {
	root     string
	keyClean string
	keySlash string
	watcher  dirWatcher
}

// WorkspaceCache maintains a bounded, 16-shard CLOCK file-content cache and
// workspace file-tree cache invalidated by OS directory change watchers (single-
// handle recursive ReadDirectoryChangesW on Windows) and explicit write-through
// calls on all platforms.
type WorkspaceCache struct {
	enabled atomic.Bool
	closed  atomic.Bool

	treeMu       sync.RWMutex
	trees        map[treeKey]*treeRecord
	inFlightMu   sync.Mutex
	inFlightTree map[treeKey]*treeInFlight

	watchMu  sync.RWMutex
	watchers []watchedRoot

	shards [cacheShardCount]*contentShard

	treeHits   atomic.Uint64
	treeMisses atomic.Uint64
}

// NewWorkspaceCache constructs a WorkspaceCache honoring SUNBOOK_NO_SEARCH_CACHE.
func NewWorkspaceCache() *WorkspaceCache {
	disabled := isSearchCacheDisabledEnv()
	return NewWorkspaceCacheWithCapacity(!disabled, defaultMaxCacheContentBytes)
}

// NewWorkspaceCacheWithCapacity constructs a WorkspaceCache with an explicit
// enable flag and total content byte cap (primarily for tests).
func NewWorkspaceCacheWithCapacity(enabled bool, maxContentBytes int) *WorkspaceCache {
	perShard := 0
	if maxContentBytes > 0 {
		perShard = max(1, maxContentBytes/cacheShardCount)
	}
	c := &WorkspaceCache{
		trees:        make(map[treeKey]*treeRecord, 8),
		inFlightTree: make(map[treeKey]*treeInFlight, 4),
	}
	c.enabled.Store(enabled)
	for i := range c.shards {
		c.shards[i] = newContentShard(perShard)
	}
	return c
}

func isSearchCacheDisabledEnv() bool {
	v := strings.TrimSpace(os.Getenv("SUNBOOK_NO_SEARCH_CACHE"))
	return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
}

// Enabled reports whether caching is currently active.
func (c *WorkspaceCache) Enabled() bool {
	return c != nil && c.enabled.Load() && !c.closed.Load()
}

// Close stops all OS directory watchers and releases cached entries.
func (c *WorkspaceCache) Close() {
	if c == nil || !c.closed.CompareAndSwap(false, true) {
		return
	}
	c.watchMu.Lock()
	ws := c.watchers
	c.watchers = nil
	c.watchMu.Unlock()
	for _, w := range ws {
		if w.watcher != nil {
			w.watcher.Stop()
		}
	}
	c.treeMu.Lock()
	clear(c.trees)
	c.treeMu.Unlock()
	for _, sh := range c.shards {
		sh.mu.Lock()
		sh.clearLocked()
		sh.mu.Unlock()
	}
}

func normalizeCacheKey(p string) string {
	clean := filepath.Clean(p)
	if runtime.GOOS == "windows" {
		clean = strings.TrimPrefix(clean, `\\?\`)
		return strings.ToLower(clean)
	}
	return clean
}

func cacheKeyWithSep(clean string) string {
	sep := string(filepath.Separator)
	if strings.HasSuffix(clean, sep) {
		return clean
	}
	return clean + sep
}

func canonicalCacheRoot(root string) string {
	return canonicalCachePath(root)
}

// canonicalCachePath resolves abs + symlinks, walking up to the nearest
// existing ancestor when p itself has already been deleted (or not yet created)
// so macOS /var -> /private/var symlinks and Windows 8.3/junction paths always
// match cached tree and watcher keys.
func canonicalCachePath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if realPath, err := filepath.EvalSymlinks(p); err == nil && realPath != "" {
		return filepath.Clean(realPath)
	}
	cur := p
	var missing []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
		if realAnc, err := filepath.EvalSymlinks(cur); err == nil && realAnc != "" {
			for i := len(missing) - 1; i >= 0; i-- {
				realAnc = filepath.Join(realAnc, missing[i])
			}
			return filepath.Clean(realAnc)
		}
	}
}

func shardIndexForKey(key string) int {
	var h uint64 = 0xcbf29ce484222325
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= 0x00000100000001b3
	}
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 31
	return int(h & (cacheShardCount - 1))
}

func isBinarySample(sample []byte) bool {
	if len(sample) >= 2 && ((sample[0] == 0xFF && sample[1] == 0xFE) || (sample[0] == 0xFE && sample[1] == 0xFF)) {
		return false
	}
	return bytes.IndexByte(sample, 0) >= 0
}

func (c *WorkspaceCache) ensureWatcher(canonRoot string) dirWatcher {
	if !c.Enabled() {
		return nil
	}
	keyClean := normalizeCacheKey(canonRoot)
	c.watchMu.RLock()
	for _, wr := range c.watchers {
		if wr.keyClean == keyClean && wr.watcher != nil && wr.watcher.Active() {
			w := wr.watcher
			c.watchMu.RUnlock()
			return w
		}
	}
	c.watchMu.RUnlock()

	c.watchMu.Lock()
	for _, wr := range c.watchers {
		if wr.keyClean == keyClean && wr.watcher != nil && wr.watcher.Active() {
			w := wr.watcher
			c.watchMu.Unlock()
			return w
		}
	}
	w := startPlatformDirWatcher(canonRoot, c)
	if w == nil {
		c.watchMu.Unlock()
		return nil
	}
	var evicted []dirWatcher
	// Replace inactive entry for same key or evict oldest when full.
	kept := c.watchers[:0]
	for _, wr := range c.watchers {
		if wr.keyClean == keyClean {
			if wr.watcher != nil {
				evicted = append(evicted, wr.watcher)
			}
			continue
		}
		kept = append(kept, wr)
	}
	c.watchers = kept
	for len(c.watchers) >= maxWatchedRoots {
		if c.watchers[0].watcher != nil {
			evicted = append(evicted, c.watchers[0].watcher)
		}
		c.watchers = c.watchers[1:]
	}
	c.watchers = append(c.watchers, watchedRoot{
		root:     canonRoot,
		keyClean: keyClean,
		keySlash: cacheKeyWithSep(keyClean),
		watcher:  w,
	})
	c.watchMu.Unlock()

	for _, old := range evicted {
		old.Stop()
	}
	return w
}

func (c *WorkspaceCache) activeWatcherForKey(pathKey string) dirWatcher {
	c.watchMu.RLock()
	defer c.watchMu.RUnlock()
	for _, wr := range c.watchers {
		if wr.watcher == nil || !wr.watcher.Active() {
			continue
		}
		if pathKey == wr.keyClean || strings.HasPrefix(pathKey, wr.keySlash) {
			return wr.watcher
		}
	}
	return nil
}

// HasActiveWatcher reports whether canonRoot currently has an active recursive
// OS directory watcher keeping zero-syscall cache hits valid.
func (c *WorkspaceCache) HasActiveWatcher(root string) bool {
	if !c.Enabled() {
		return false
	}
	canon := canonicalCacheRoot(root)
	return c.ensureWatcher(canon) != nil
}

// attachWatcherForTest registers a custom dirWatcher for unit testing watched
// tree and content cache semantics on non-Windows platforms.
func (c *WorkspaceCache) attachWatcherForTest(root string, w dirWatcher) {
	canon := canonicalCacheRoot(root)
	keyClean := normalizeCacheKey(canon)
	c.watchMu.Lock()
	c.watchers = append(c.watchers, watchedRoot{
		root:     canon,
		keyClean: keyClean,
		keySlash: cacheKeyWithSep(keyClean),
		watcher:  w,
	})
	c.watchMu.Unlock()
}

// GetOrBuildTree returns a cached workspace file list when an active recursive
// watcher is protecting root (deduplicating concurrent cold walks via
// singleflight). Without an active watcher, build is executed directly so
// external disk changes are never masked.
func (c *WorkspaceCache) GetOrBuildTree(ctx context.Context, root string, includeHidden bool, build func(context.Context, string) ([]string, error)) ([]string, error) {
	if !c.Enabled() {
		return build(ctx, root)
	}
	canon := canonicalCacheRoot(root)
	w := c.ensureWatcher(canon)
	if w == nil || !w.Active() {
		return build(ctx, root)
	}

	tk := treeKey{rootKey: normalizeCacheKey(canon), includeHidden: includeHidden}
	wID := w.ID()
	wEpoch := w.TreeEpoch()

	c.treeMu.RLock()
	rec := c.trees[tk]
	c.treeMu.RUnlock()
	if rec != nil && rec.watcherID == wID && rec.watcherEpoch == wEpoch && w.Active() {
		c.treeHits.Add(1)
		return append([]string(nil), rec.files...), nil
	}

	// Singleflight deduplication across concurrent list_files / search_files / repo_map calls.
	c.inFlightMu.Lock()
	if inflight, ok := c.inFlightTree[tk]; ok {
		c.inFlightMu.Unlock()
		select {
		case <-inflight.done:
			if inflight.err != nil {
				return nil, inflight.err
			}
			if inflight.rec != nil {
				return append([]string(nil), inflight.rec.files...), nil
			}
			return build(ctx, root)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	inflight := &treeInFlight{done: make(chan struct{})}
	c.inFlightTree[tk] = inflight
	c.inFlightMu.Unlock()

	c.treeMisses.Add(1)
	startEpoch := w.TreeEpoch()
	files, err := build(ctx, root)
	if err == nil && len(files) <= maxCachedTreeEntries && w.Active() && w.TreeEpoch() == startEpoch {
		stored := &treeRecord{
			root:         canon,
			files:        append([]string(nil), files...),
			watcherID:    wID,
			watcherEpoch: startEpoch,
			builtAt:      time.Now(),
		}
		c.treeMu.Lock()
		c.trees[tk] = stored
		c.treeMu.Unlock()
		inflight.rec = stored
	}
	inflight.err = err
	close(inflight.done)

	c.inFlightMu.Lock()
	delete(c.inFlightTree, tk)
	c.inFlightMu.Unlock()

	return files, err
}

// ReadForSearch returns cached file bytes (or a binary sentinel) for absPath.
// When an active recursive watcher covers absPath and its content epoch matches,
// cache hits avoid all OS stat/open syscalls. Otherwise hits are validated
// against (size, mtimeNs) so external writes are never served stale.
func (c *WorkspaceCache) ReadForSearch(absPath string) (SearchReadResult, error) {
	if !c.Enabled() {
		return SearchReadResult{Kind: SearchReadStreamFromDisk}, nil
	}
	key := normalizeCacheKey(absPath)
	w := c.activeWatcherForKey(key)
	if w == nil {
		if canonKey := normalizeCacheKey(canonicalCachePath(absPath)); canonKey != "" && canonKey != key {
			if cw := c.activeWatcherForKey(canonKey); cw != nil {
				// Store & look up under the canonical key so OS directory watcher
				// notifications (which emit canonical paths, e.g. long Windows paths
				// instead of 8.3 short paths like RUNNER~1) always evict this entry.
				key = canonKey
				w = cw
			}
		}
	}
	sh := c.shards[shardIndexForKey(key)]

	if w != nil && w.Active() {
		wID := w.ID()
		cEpoch := w.ContentEpoch()
		sh.mu.RLock()
		e, ok := sh.entries[key]
		if ok && e.watcherID == wID && e.contentEpoch == cEpoch {
			touchContentEntry(e)
			isBin := e.isBinary
			data := e.data
			sh.mu.RUnlock()
			sh.hits.Add(1)
			if isBin {
				return SearchReadResult{Kind: SearchReadSkipBinary}, nil
			}
			return SearchReadResult{Kind: SearchReadBytes, Data: data}, nil
		}
		sh.mu.RUnlock()
	}

	st, err := os.Stat(absPath)
	if err != nil {
		return SearchReadResult{}, err
	}
	if !st.Mode().IsRegular() {
		return SearchReadResult{Kind: SearchReadSkipBinary}, nil
	}
	size := st.Size()
	mtimeNs := st.ModTime().UnixNano()
	if size > maxSingleCachedFileBytes {
		return SearchReadResult{Kind: SearchReadStreamFromDisk}, nil
	}

	// Non-watched stat-verified cache hit check.
	sh.mu.RLock()
	if e, ok := sh.entries[key]; ok && e.size == size && e.mtimeNs == mtimeNs {
		touchContentEntry(e)
		isBin := e.isBinary
		data := e.data
		sh.mu.RUnlock()
		sh.hits.Add(1)
		if isBin {
			return SearchReadResult{Kind: SearchReadSkipBinary}, nil
		}
		return SearchReadResult{Kind: SearchReadBytes, Data: data}, nil
	}
	sh.mu.RUnlock()

	sh.misses.Add(1)
	var wID, cEpoch uint64
	if w != nil && w.Active() {
		wID = w.ID()
		cEpoch = w.ContentEpoch()
	}

	f, err := os.Open(absPath)
	if err != nil {
		return SearchReadResult{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSingleCachedFileBytes+1))
	_ = f.Close()
	if err != nil {
		return SearchReadResult{}, err
	}
	if len(data) > maxSingleCachedFileBytes {
		return SearchReadResult{Kind: SearchReadStreamFromDisk}, nil
	}

	sample := data[:min(len(data), 8192)]
	isBin := isBinarySample(sample)
	if w != nil && (!w.Active() || w.ContentEpoch() != cEpoch) {
		wID = 0
		cEpoch = 0
	}

	sh.mu.Lock()
	sh.insertLocked(key, size, mtimeNs, wID, cEpoch, isBin, data)
	sh.mu.Unlock()

	if isBin {
		return SearchReadResult{Kind: SearchReadSkipBinary}, nil
	}
	return SearchReadResult{Kind: SearchReadBytes, Data: data}, nil
}

func cacheKeysForPath(absPath string) []string {
	rawKey := normalizeCacheKey(absPath)
	canonKey := normalizeCacheKey(canonicalCachePath(absPath))
	if canonKey == "" || canonKey == rawKey {
		return []string{rawKey}
	}
	return []string{rawKey, canonKey}
}

// InvalidatePath synchronously evicts absPath (and any nested paths if it was
// a directory) from content shards and marks covering tree caches stale.
func (c *WorkspaceCache) InvalidatePath(absPath string, treeDirty bool) {
	if c == nil || absPath == "" {
		return
	}
	keys := cacheKeysForPath(absPath)
	for _, key := range keys {
		sh := c.shards[shardIndexForKey(key)]
		sh.mu.Lock()
		sh.removeLocked(key)
		sh.mu.Unlock()
	}
	if treeDirty {
		for _, key := range keys {
			c.invalidateTreesCovering(key)
		}
	}
}

// InvalidatePaths evicts a batch of modified paths (e.g. from LocalWatcher or
// ReadDirectoryChangesW) and optionally marks covering trees stale.
func (c *WorkspaceCache) InvalidatePaths(paths []string, treeDirty bool) {
	if c == nil || len(paths) == 0 {
		return
	}
	var byShard [cacheShardCount][]string
	var normKeys []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		for _, k := range cacheKeysForPath(p) {
			normKeys = append(normKeys, k)
			idx := shardIndexForKey(k)
			byShard[idx] = append(byShard[idx], k)
		}
	}
	for i := range byShard {
		if len(byShard[i]) == 0 {
			continue
		}
		sh := c.shards[i]
		sh.mu.Lock()
		for _, k := range byShard[i] {
			sh.removeLocked(k)
		}
		sh.mu.Unlock()
	}
	if treeDirty {
		for _, k := range normKeys {
			c.invalidateTreesCovering(k)
		}
	}
}

// InvalidatePrefix evicts all cached content and trees under dirPath.
func (c *WorkspaceCache) InvalidatePrefix(dirPath string) {
	if c == nil || dirPath == "" {
		return
	}
	for _, clean := range cacheKeysForPath(dirPath) {
		slash := cacheKeyWithSep(clean)
		for _, sh := range c.shards {
			sh.mu.Lock()
			sh.removeUnderLocked(clean, slash)
			sh.mu.Unlock()
		}
		c.invalidateTreesCovering(clean)
	}
}

// InvalidateAll clears every cached tree and content entry.
func (c *WorkspaceCache) InvalidateAll() {
	if c == nil {
		return
	}
	c.watchMu.RLock()
	for _, wr := range c.watchers {
		if wr.watcher != nil {
			wr.watcher.BumpTreeEpoch()
			wr.watcher.BumpContentEpoch()
		}
	}
	c.watchMu.RUnlock()

	c.treeMu.Lock()
	clear(c.trees)
	c.treeMu.Unlock()
	for _, sh := range c.shards {
		sh.mu.Lock()
		sh.clearLocked()
		sh.mu.Unlock()
	}
}

func (c *WorkspaceCache) invalidateTreesCovering(key string) {
	c.watchMu.RLock()
	for _, wr := range c.watchers {
		if wr.watcher != nil && (key == wr.keyClean || strings.HasPrefix(key, wr.keySlash) || strings.HasPrefix(wr.keyClean, cacheKeyWithSep(key))) {
			wr.watcher.BumpTreeEpoch()
		}
	}
	c.watchMu.RUnlock()

	c.treeMu.Lock()
	for tk := range c.trees {
		if key == tk.rootKey || strings.HasPrefix(key, cacheKeyWithSep(tk.rootKey)) || strings.HasPrefix(tk.rootKey, cacheKeyWithSep(key)) {
			delete(c.trees, tk)
		}
	}
	c.treeMu.Unlock()
}

// CacheStats returns lightweight hit/miss telemetry for diagnostics and tests.
type CacheStats struct {
	TreeHits      uint64
	TreeMisses    uint64
	ContentHits   uint64
	ContentMisses uint64
	ContentBytes  int
}

// Stats returns a snapshot of cache counters.
func (c *WorkspaceCache) Stats() CacheStats {
	if c == nil {
		return CacheStats{}
	}
	st := CacheStats{
		TreeHits:   c.treeHits.Load(),
		TreeMisses: c.treeMisses.Load(),
	}
	for _, sh := range c.shards {
		st.ContentHits += sh.hits.Load()
		st.ContentMisses += sh.misses.Load()
		sh.mu.RLock()
		st.ContentBytes += sh.totalBytes
		sh.mu.RUnlock()
	}
	return st
}
