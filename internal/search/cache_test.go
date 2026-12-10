package search

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeDirWatcher struct {
	id           uint64
	active       atomic.Bool
	treeEpoch    atomic.Uint64
	contentEpoch atomic.Uint64
}

func newFakeDirWatcher(id uint64) *fakeDirWatcher {
	w := &fakeDirWatcher{id: id}
	w.active.Store(true)
	w.treeEpoch.Store(1)
	w.contentEpoch.Store(1)
	return w
}

func (w *fakeDirWatcher) ID() uint64           { return w.id }
func (w *fakeDirWatcher) Active() bool         { return w.active.Load() }
func (w *fakeDirWatcher) TreeEpoch() uint64    { return w.treeEpoch.Load() }
func (w *fakeDirWatcher) ContentEpoch() uint64 { return w.contentEpoch.Load() }
func (w *fakeDirWatcher) BumpTreeEpoch()       { w.treeEpoch.Add(1) }
func (w *fakeDirWatcher) BumpContentEpoch()    { w.contentEpoch.Add(1) }
func (w *fakeDirWatcher) Stop()                { w.active.Store(false) }

func TestWorkspaceCacheTreeSingleflightAndInvalidation(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "a.go")
	if err := os.WriteFile(f1, []byte("package a\nfunc Alpha() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cache := NewWorkspaceCacheWithCapacity(true, 4*1024*1024)
	defer cache.Close()
	cache.attachWatcherForTest(root, newFakeDirWatcher(42))

	var builds atomic.Int32
	gate := make(chan struct{})
	buildFn := func(ctx context.Context, r string) ([]string, error) {
		if builds.Add(1) == 1 {
			<-gate
		}
		return walkSearchFiles(ctx, r)
	}

	// Launch 4 concurrent callers -> singleflight should invoke buildFn only once.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			files, err := cache.GetOrBuildTree(context.Background(), root, false, buildFn)
			if err != nil || len(files) != 1 {
				t.Errorf("GetOrBuildTree = (%v, %v)", files, err)
			}
		}()
	}
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	if got := builds.Load(); got != 1 {
		t.Fatalf("singleflight expected 1 build, got %d", got)
	}

	// Warm hit must not rebuild.
	files, err := cache.GetOrBuildTree(context.Background(), root, false, buildFn)
	if err != nil || len(files) != 1 || builds.Load() != 1 {
		t.Fatalf("warm hit mismatch: files=%v err=%v builds=%d", files, err, builds.Load())
	}

	// Creating a file + write-through invalidation forces rebuild and sees new file.
	f2 := filepath.Join(root, "b.go")
	if err := os.WriteFile(f2, []byte("package a\nfunc Beta() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cache.InvalidatePath(f2, true)
	files2, err := cache.GetOrBuildTree(context.Background(), root, false, buildFn)
	if err != nil || len(files2) != 2 || builds.Load() != 2 {
		t.Fatalf("post-invalidation tree mismatch: files=%v err=%v builds=%d", files2, err, builds.Load())
	}
}

func TestWorkspaceCacheContentEvictionBinarySentinelAndStatValidation(t *testing.T) {
	root := t.TempDir()

	// Small budget (16 KiB -> 1 KiB per shard) to exercise CLOCK eviction.
	cache := NewWorkspaceCacheWithCapacity(true, 16*1024)
	defer cache.Close()

	for i := 0; i < 40; i++ {
		p := filepath.Join(root, fmt.Sprintf("f%02d.txt", i))
		data := []byte(fmt.Sprintf("file-%02d: %s\n", i, string(make([]byte, 400))))
		// Replace NULs with 'x' so it's text.
		for j := range data {
			if data[j] == 0 {
				data[j] = 'x'
			}
		}
		if err := os.WriteFile(p, data, 0644); err != nil {
			t.Fatal(err)
		}
		res, err := cache.ReadForSearch(p)
		if err != nil || res.Kind != SearchReadBytes {
			t.Fatalf("ReadForSearch(%s) = (%v, %v)", p, res.Kind, err)
		}
	}
	if st := cache.Stats(); st.ContentBytes > 16*1024 {
		t.Fatalf("cache exceeded byte budget: %d > %d", st.ContentBytes, 16*1024)
	}

	// Binary sentinel test.
	binPath := filepath.Join(root, "blob.bin")
	if err := os.WriteFile(binPath, []byte{0x89, 'P', 'N', 'G', 0x00, 0x01, 0x02}, 0644); err != nil {
		t.Fatal(err)
	}
	r1, err := cache.ReadForSearch(binPath)
	if err != nil || r1.Kind != SearchReadSkipBinary {
		t.Fatalf("first binary read = (%v, %v), want SkipBinary", r1.Kind, err)
	}
	r2, err := cache.ReadForSearch(binPath)
	if err != nil || r2.Kind != SearchReadSkipBinary {
		t.Fatalf("cached binary read = (%v, %v), want SkipBinary", r2.Kind, err)
	}

	// Non-watched stat-verified freshness: external write must be observed immediately.
	txtPath := filepath.Join(root, "live.txt")
	if err := os.WriteFile(txtPath, []byte("version-one\n"), 0644); err != nil {
		t.Fatal(err)
	}
	v1, err := cache.ReadForSearch(txtPath)
	if err != nil || string(v1.Data) != "version-one\n" {
		t.Fatalf("v1 = (%q, %v)", string(v1.Data), err)
	}
	if err := os.WriteFile(txtPath, []byte("version-two-longer\n"), 0644); err != nil {
		t.Fatal(err)
	}
	v2, err := cache.ReadForSearch(txtPath)
	if err != nil || string(v2.Data) != "version-two-longer\n" {
		t.Fatalf("v2 = (%q, %v), stale read!", string(v2.Data), err)
	}
}

func TestWatchedWarmSearchEquivalenceAndWriteThrough(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "alpha.go")
	f2 := filepath.Join(root, "beta.go")
	_ = os.WriteFile(f1, []byte("package demo\nfunc TargetSymbol() int { return 1 }\n"), 0644)
	_ = os.WriteFile(f2, []byte("package demo\nfunc Other() int { return TargetSymbol() }\n"), 0644)
	_ = os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored.go\n"), 0644)
	_ = os.WriteFile(filepath.Join(root, "ignored.go"), []byte("TargetSymbol should be ignored\n"), 0644)

	cache := NewWorkspaceCacheWithCapacity(true, 4*1024*1024)
	defer cache.Close()
	cache.attachWatcherForTest(root, newFakeDirWatcher(7))
	ctx := WithCache(context.Background(), cache)

	hits1, trunc1, err := Run(ctx, root, "TargetSymbol", Options{Case: true}, nil)
	if err != nil || trunc1 || len(hits1) != 2 {
		t.Fatalf("cold watched Run = (%d hits, trunc=%v, err=%v)", len(hits1), trunc1, err)
	}
	// Second run must hit both tree and content cache cleanly.
	hits2, trunc2, err := Run(ctx, root, "TargetSymbol", Options{Case: true}, nil)
	if err != nil || trunc2 || len(hits2) != 2 {
		t.Fatalf("warm watched Run = (%d hits, trunc=%v, err=%v)", len(hits2), trunc2, err)
	}
	st := cache.Stats()
	if st.TreeHits < 1 || st.ContentHits < 2 {
		t.Fatalf("expected warm cache hits, got stats=%+v", st)
	}

	// Write-through invalidation reflects edits immediately.
	_ = os.WriteFile(f2, []byte("package demo\nfunc Other() int { return 42 }\n"), 0644)
	cache.InvalidatePath(f2, false)
	hits3, _, err := Run(ctx, root, "TargetSymbol", Options{Case: true}, nil)
	if err != nil || len(hits3) != 1 {
		t.Fatalf("post-edit Run = (%d hits, err=%v), want 1", len(hits3), err)
	}
}

func TestWorkspaceCacheInvalidatesViaCanonicalPathWhenReadThroughAlias(t *testing.T) {
	base := t.TempDir()
	realRoot := filepath.Join(base, "real")
	if err := os.MkdirAll(realRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	aliasRoot := filepath.Join(base, "alias")
	if err := os.Symlink(realRoot, aliasRoot); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	realFile := filepath.Join(realRoot, "alpha.go")
	aliasFile := filepath.Join(aliasRoot, "alpha.go")
	if err := os.WriteFile(realFile, []byte("package demo\nconst OldNeedle = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cache := NewWorkspaceCacheWithCapacity(true, 4*1024*1024)
	defer cache.Close()
	cache.attachWatcherForTest(realRoot, newFakeDirWatcher(7))

	// Populate cache via the non-canonical alias path (mirrors Windows 8.3 short paths).
	r1, err := cache.ReadForSearch(aliasFile)
	if err != nil || r1.Kind != SearchReadBytes || string(r1.Data) != "package demo\nconst OldNeedle = 1\n" {
		t.Fatalf("initial alias read = (%+v, %v)", r1, err)
	}

	// Mutate disk and invalidate using only the canonical path emitted by the OS watcher.
	if err := os.WriteFile(realFile, []byte("package demo\nconst NewNeedle = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cache.InvalidatePaths([]string{canonicalCachePath(realFile)}, false)

	r2, err := cache.ReadForSearch(aliasFile)
	if err != nil || r2.Kind != SearchReadBytes || string(r2.Data) != "package demo\nconst NewNeedle = 2\n" {
		t.Fatalf("post-invalidation alias read = (%+v, %v), want NewNeedle", r2, err)
	}
}

func TestSearchCacheDisabledByEnv(t *testing.T) {
	t.Setenv("SUNBOOK_NO_SEARCH_CACHE", "1")
	cache := NewWorkspaceCache()
	defer cache.Close()
	if cache.Enabled() {
		t.Fatal("expected cache disabled when SUNBOOK_NO_SEARCH_CACHE=1")
	}
}

func BenchmarkRunWarmCache(b *testing.B) {
	root := b.TempDir()
	for i := 0; i < 200; i++ {
		sub := filepath.Join(root, fmt.Sprintf("pkg%02d", i%10))
		_ = os.MkdirAll(sub, 0755)
		body := fmt.Sprintf("package p%d\n// line padding for benchmark\nfunc Handler%d() string { return \"needle_%d\" }\n", i, i, i%5)
		_ = os.WriteFile(filepath.Join(sub, fmt.Sprintf("file_%03d.go", i)), []byte(body), 0644)
	}
	cache := NewWorkspaceCacheWithCapacity(true, 16*1024*1024)
	defer cache.Close()
	cache.attachWatcherForTest(root, newFakeDirWatcher(99))
	ctx := WithCache(context.Background(), cache)

	// Warm up.
	if _, _, err := Run(ctx, root, "needle_3", Options{Case: true}, nil); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for range b.N {
		hits, _, err := Run(ctx, root, "needle_3", Options{Case: true}, nil)
		if err != nil || len(hits) == 0 {
			b.Fatalf("unexpected benchmark result: hits=%d err=%v", len(hits), err)
		}
	}
}
