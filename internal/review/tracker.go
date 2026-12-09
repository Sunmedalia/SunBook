package review

import (
	"crypto/sha256"
	"sync"
	"time"
)

const (
	defaultSelfWriteTTL    = 4 * time.Second
	defaultSnapshotCapByte = 32 << 20 // 32 MiB bounded pre-turn baseline cache
)

type selfWriteEntry struct {
	hash      [32]byte
	anyHash   bool
	expiresAt time.Time
}

// SelfWriteTracker records recent writes performed by SunBook itself (user Ctrl+S,
// workspace replace, review reject auto-save) so fsnotify callbacks do not
// misclassify SunBook's own saves as external AI agent edits.
type SelfWriteTracker struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]selfWriteEntry
}

func NewSelfWriteTracker(ttl time.Duration) *SelfWriteTracker {
	if ttl <= 0 {
		ttl = defaultSelfWriteTTL
	}
	return &SelfWriteTracker{
		ttl:     ttl,
		entries: make(map[string]selfWriteEntry),
	}
}

// Record registers that SunBook just wrote content to path.
func (t *SelfWriteTracker) Record(path string, content []byte) {
	if t == nil || path == "" {
		return
	}
	t.RecordHash(path, sha256.Sum256(content))
}

// RecordHash registers a precomputed SHA-256 content hash written by SunBook.
func (t *SelfWriteTracker) RecordHash(path string, hash [32]byte) {
	if t == nil || path == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	if t.entries == nil {
		t.entries = make(map[string]selfWriteEntry)
	}
	t.pruneLocked(now)
	t.entries[cleanKey(path)] = selfWriteEntry{
		hash:      hash,
		expiresAt: now.Add(t.ttl),
	}
	t.mu.Unlock()
}

// RecordPathWindow registers a short path-level self-write window for external
// SunBook operations (such as git apply --reverse hunk discard) whose final
// post-write bytes are not known in advance.
func (t *SelfWriteTracker) RecordPathWindow(path string, window time.Duration) {
	if t == nil || path == "" {
		return
	}
	if window <= 0 {
		window = t.ttl
	}
	now := time.Now()
	t.mu.Lock()
	if t.entries == nil {
		t.entries = make(map[string]selfWriteEntry)
	}
	t.pruneLocked(now)
	t.entries[cleanKey(path)] = selfWriteEntry{
		anyHash:   true,
		expiresAt: now.Add(window),
	}
	t.mu.Unlock()
}

// IsSelfWrite reports whether diskHash at path matches a non-expired SunBook write.
func (t *SelfWriteTracker) IsSelfWrite(path string, diskHash [32]byte) bool {
	if t == nil || path == "" {
		return false
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(now)
	e, ok := t.entries[cleanKey(path)]
	if !ok {
		return false
	}
	return e.anyHash || e.hash == diskHash
}

// HasRecentWrite reports whether SunBook wrote to path within TTL (fast path before hashing).
func (t *SelfWriteTracker) HasRecentWrite(path string) bool {
	if t == nil || path == "" {
		return false
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(now)
	_, ok := t.entries[cleanKey(path)]
	return ok
}

func (t *SelfWriteTracker) pruneLocked(now time.Time) {
	for k, e := range t.entries {
		if now.After(e.expiresAt) {
			delete(t.entries, k)
		}
	}
}

type cachedBaseline struct {
	text   string
	exists bool
	bytes  int
	order  uint64
}

// BaselineCache stores bounded pre-turn file baselines so changes introduced by an
// agent turn can be separated cleanly from a user's pre-existing unstaged edits.
type BaselineCache struct {
	mu         sync.Mutex
	maxBytes   int
	totalBytes int
	seq        uint64
	entries    map[string]cachedBaseline
}

func NewBaselineCache(maxBytes int) *BaselineCache {
	if maxBytes <= 0 {
		maxBytes = defaultSnapshotCapByte
	}
	return &BaselineCache{
		maxBytes: maxBytes,
		entries:  make(map[string]cachedBaseline),
	}
}

// Capture stores a baseline for path if none is already captured (preserving the
// earliest pre-edit state for the current turn).
func (c *BaselineCache) Capture(path, text string, exists bool) bool {
	if c == nil || path == "" {
		return false
	}
	size := len(text)
	if size > c.maxBytes/4 {
		return false
	}
	key := cleanKey(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; ok {
		return true
	}
	for c.totalBytes+size > c.maxBytes && len(c.entries) > 0 {
		c.evictOldestLocked()
	}
	c.seq++
	c.entries[key] = cachedBaseline{
		text:   text,
		exists: exists,
		bytes:  size,
		order:  c.seq,
	}
	c.totalBytes += size
	return true
}

// Set stores or overwrites the baseline for path (used to advance a baseline after
// an accepted hunk/turn or restore one during UndoAccept).
func (c *BaselineCache) Set(path, text string, exists bool) bool {
	if c == nil || path == "" {
		return false
	}
	size := len(text)
	if size > c.maxBytes/4 {
		c.Delete(path)
		return false
	}
	key := cleanKey(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if prev, ok := c.entries[key]; ok {
		c.totalBytes -= prev.bytes
		delete(c.entries, key)
	}
	for c.totalBytes+size > c.maxBytes && len(c.entries) > 0 {
		c.evictOldestLocked()
	}
	c.seq++
	c.entries[key] = cachedBaseline{
		text:   text,
		exists: exists,
		bytes:  size,
		order:  c.seq,
	}
	c.totalBytes += size
	return true
}

// Delete removes any cached baseline for path (e.g. once all changes for the file
// are accepted so a subsequent agent turn captures a fresh post-accept baseline).
func (c *BaselineCache) Delete(path string) {
	if c == nil || path == "" {
		return
	}
	key := cleanKey(path)
	c.mu.Lock()
	if prev, ok := c.entries[key]; ok {
		c.totalBytes -= prev.bytes
		delete(c.entries, key)
	}
	c.mu.Unlock()
}

// Get retrieves a previously captured pre-turn baseline for path and refreshes
// its LRU recency order.
func (c *BaselineCache) Get(path string) (text string, exists bool, ok bool) {
	if c == nil || path == "" {
		return "", false, false
	}
	key := cleanKey(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	e, found := c.entries[key]
	if !found {
		return "", false, false
	}
	c.seq++
	e.order = c.seq
	c.entries[key] = e
	return e.text, e.exists, true
}

// Clear discards all cached pre-turn baselines (e.g. on workspace switch or reset).
func (c *BaselineCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.entries)
	c.totalBytes = 0
	c.mu.Unlock()
}

func (c *BaselineCache) evictOldestLocked() {
	var oldestKey string
	var oldestOrder uint64
	first := true
	for k, e := range c.entries {
		if first || e.order < oldestOrder {
			oldestKey = k
			oldestOrder = e.order
			first = false
		}
	}
	if !first {
		c.totalBytes -= c.entries[oldestKey].bytes
		delete(c.entries, oldestKey)
	}
}
