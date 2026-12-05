package ui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/workspace"
)

type spyListFilesBackend struct {
	workspace.Backend
	onListFiles func(ctx context.Context, root string) ([]string, error)
	onReadTree  func(ctx context.Context, root string, expanded map[string]bool, limit int) ([]workspace.TreeEntry, bool, error)
}

func (s *spyListFilesBackend) ListFiles(ctx context.Context, root string) ([]string, error) {
	if s.onListFiles != nil {
		return s.onListFiles(ctx, root)
	}
	return s.Backend.ListFiles(ctx, root)
}

func (s *spyListFilesBackend) ReadTree(ctx context.Context, root string, expanded map[string]bool, limit int) ([]workspace.TreeEntry, bool, error) {
	if s.onReadTree != nil {
		return s.onReadTree(ctx, root, expanded, limit)
	}
	return s.Backend.ReadTree(ctx, root, expanded, limit)
}

func blockReadTreeUntilCancel(ctx context.Context, _ string, _ map[string]bool, _ int) ([]workspace.TreeEntry, bool, error) {
	<-ctx.Done()
	return nil, false, ctx.Err()
}

func waitQueuedUpdate(t *testing.T, a *App) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for len(a.updates) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for queued UI update")
		}
		runtime.Gosched()
	}
}

func TestExpandCollapseTreeKeepsReadyIndexWithoutListingFiles(t *testing.T) {
	a, _ := testApp(t)
	dir := filepath.Join(a.root, "sub")
	nested := filepath.Join(dir, "nested.txt")
	rootFile := filepath.Join(a.root, "root.txt")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nested, []byte("nested"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootFile, []byte("root"), 0644); err != nil {
		t.Fatal(err)
	}

	var listCalls atomic.Int32
	base := a.workspace()
	a.ws = &spyListFilesBackend{
		Backend: base,
		onListFiles: func(ctx context.Context, root string) ([]string, error) {
			listCalls.Add(1)
			return base.ListFiles(ctx, root)
		},
	}

	// Initial tree scan with no filter keeps file indexing lazy.
	a.scanTree()
	waitUpdates(t, a, func() bool { return len(a.treeAll) == 2 })
	if listCalls.Load() != 0 || a.treeIndexReady {
		t.Fatalf("expected lazy index before query, listCalls=%d ready=%v", listCalls.Load(), a.treeIndexReady)
	}

	// Populate the file index once.
	a.loadTreeIndex()
	waitUpdates(t, a, func() bool { return a.treeIndexReady })
	if listCalls.Load() != 1 {
		t.Fatalf("expected 1 ListFiles call, got %d", listCalls.Load())
	}
	beforeSeq := a.treeIndexSeq
	beforePaths := append([]string(nil), a.treeFiles.Paths...)
	if len(beforePaths) != 2 {
		t.Fatalf("expected 2 indexed files, got %v", beforePaths)
	}

	findDir := func() int {
		for i, e := range a.tree {
			if e.Path == dir {
				return i
			}
		}
		t.Fatalf("directory %s not found in tree %+v", dir, a.tree)
		return -1
	}

	// Expand directory via toggleTree.
	a.selectTree(findDir())
	a.toggleTree()
	waitUpdates(t, a, func() bool { return len(a.treeAll) == 3 })
	if !a.expanded[dir] {
		t.Fatal("directory not expanded")
	}
	if !a.treeIndexReady || a.treeIndexLoading || a.treeIndexSeq != beforeSeq || !reflect.DeepEqual(a.treeFiles.Paths, beforePaths) || listCalls.Load() != 1 {
		t.Fatalf("expand invalidated index: ready=%v loading=%v seq=%d/%d calls=%d paths=%v",
			a.treeIndexReady, a.treeIndexLoading, a.treeIndexSeq, beforeSeq, listCalls.Load(), a.treeFiles.Paths)
	}

	// Collapse directory via toggleTree.
	a.selectTree(findDir())
	a.toggleTree()
	waitUpdates(t, a, func() bool { return len(a.treeAll) == 2 })
	if a.expanded[dir] {
		t.Fatal("directory not collapsed")
	}
	if !a.treeIndexReady || a.treeIndexLoading || a.treeIndexSeq != beforeSeq || !reflect.DeepEqual(a.treeFiles.Paths, beforePaths) || listCalls.Load() != 1 {
		t.Fatalf("collapse via toggleTree invalidated index: ready=%v loading=%v seq=%d/%d calls=%d",
			a.treeIndexReady, a.treeIndexLoading, a.treeIndexSeq, beforeSeq, listCalls.Load())
	}

	// Expand again, then collapse via Left arrow in tree focus.
	a.selectTree(findDir())
	a.toggleTree()
	waitUpdates(t, a, func() bool { return len(a.treeAll) == 3 })
	a.focus = "tree"
	a.selectTree(findDir())
	a.key(tcell.NewEventKey(tcell.KeyLeft, "", 0))
	waitUpdates(t, a, func() bool { return len(a.treeAll) == 2 })
	if a.expanded[dir] {
		t.Fatal("left key did not collapse directory")
	}
	if !a.treeIndexReady || a.treeIndexLoading || a.treeIndexSeq != beforeSeq || !reflect.DeepEqual(a.treeFiles.Paths, beforePaths) || listCalls.Load() != 1 {
		t.Fatalf("collapse via left key invalidated index: ready=%v loading=%v seq=%d/%d calls=%d",
			a.treeIndexReady, a.treeIndexLoading, a.treeIndexSeq, beforeSeq, listCalls.Load())
	}
}

func TestScanTreeStaleWhileRevalidateKeepsOldIndexUntilRefreshCompletes(t *testing.T) {
	a, _ := testApp(t)
	first := filepath.Join(a.root, "alpha.txt")
	second := filepath.Join(a.root, "alpha_new.txt")
	if err := os.WriteFile(first, []byte("one"), 0644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	calls := 0
	secondStarted := make(chan struct{})
	releaseSecond := make(chan struct{})
	base := a.workspace()
	a.ws = &spyListFilesBackend{
		Backend: base,
		onListFiles: func(ctx context.Context, root string) ([]string, error) {
			mu.Lock()
			calls++
			call := calls
			mu.Unlock()
			if call == 2 {
				close(secondStarted)
				select {
				case <-releaseSecond:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return base.ListFiles(ctx, root)
		},
	}

	// Build initial ready index.
	a.loadTreeIndex()
	waitUpdates(t, a, func() bool { return a.treeIndexReady })
	a.setTreeQuery("alpha")
	if len(a.tree) != 1 || a.tree[0].Path != first {
		t.Fatalf("initial filter mismatch: %+v", a.tree)
	}

	// Simulate saving/creating a new file followed by scanTree().
	if err := os.WriteFile(second, []byte("two"), 0644); err != nil {
		t.Fatal(err)
	}
	a.scanTree()
	select {
	case <-secondStarted:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for background index refresh to start")
	}

	// While refresh is in flight, old index remains ready and usable.
	if !a.treeIndexReady || !a.treeIndexLoading {
		t.Fatalf("expected ready=true loading=true during refresh, got ready=%v loading=%v", a.treeIndexReady, a.treeIndexLoading)
	}
	a.applyTreeFilter()
	if len(a.tree) != 1 || a.tree[0].Path != first {
		t.Fatalf("stale index unavailable during refresh: %+v", a.tree)
	}
	a.quickOpen()
	if a.modal == nil || a.modal.Open == nil || a.modal.Open.Loading {
		t.Fatalf("Quick Open should serve stale index without Loading state: %+v", a.modal)
	}
	if len(a.modal.Visible) != 1 || a.modal.Visible[0].Path != first {
		t.Fatalf("Quick Open did not show stale index entry: %+v", a.modal.Visible)
	}

	// Complete the refresh and verify atomic replacement + filter/Quick Open update.
	close(releaseSecond)
	waitUpdates(t, a, func() bool { return !a.treeIndexLoading })
	if !a.treeIndexReady {
		t.Fatal("index not ready after refresh")
	}
	wantPaths := []string{first, second}
	if !reflect.DeepEqual(a.treeFiles.Paths, wantPaths) {
		t.Fatalf("refreshed index paths = %v, want %v", a.treeFiles.Paths, wantPaths)
	}
	if len(a.tree) != 2 || a.tree[0].Path != first || a.tree[1].Path != second {
		t.Fatalf("Explorer filter did not update with new file: %+v", a.tree)
	}
	if len(a.modal.Visible) != 2 {
		t.Fatalf("Quick Open modal did not refresh with new file: %+v", a.modal.Visible)
	}
}

func TestScanTreeDiscardsStaleSeqAndRootResults(t *testing.T) {
	t.Run("serializes refreshes and ignores superseded seq", func(t *testing.T) {
		a, _ := testApp(t)
		initial := filepath.Join(a.root, "initial.txt")
		stalePath := filepath.Join(a.root, "stale.txt")
		freshPath := filepath.Join(a.root, "fresh.txt")
		if err := os.WriteFile(initial, []byte("init"), 0644); err != nil {
			t.Fatal(err)
		}
		a.setTreeIndex(newFileIndex(a.root, []string{initial}))

		var mu sync.Mutex
		calls := 0
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		var firstCanceled atomic.Bool
		secondStarted := make(chan struct{})
		releaseSecond := make(chan struct{})
		releaseThird := make(chan struct{})

		base := a.workspace()
		a.ws = &spyListFilesBackend{
			Backend:    base,
			onReadTree: blockReadTreeUntilCancel,
			onListFiles: func(ctx context.Context, root string) ([]string, error) {
				mu.Lock()
				calls++
				call := calls
				mu.Unlock()
				switch call {
				case 1:
					close(firstStarted)
					<-releaseFirst
					firstCanceled.Store(ctx.Err() != nil)
					return []string{stalePath}, nil
				case 2:
					close(secondStarted)
					<-releaseSecond
					return []string{stalePath}, nil
				default:
					<-releaseThird
					return []string{freshPath}, nil
				}
			},
		}

		// Call 1 blocks in-flight; call 2 queues behind it instead of canceling it.
		a.scanTree()
		select {
		case <-firstStarted:
		case <-time.After(4 * time.Second):
			t.Fatal("first refresh did not start")
		}

		a.scanTree()
		select {
		case <-secondStarted:
			t.Fatal("second refresh started while the first enumeration was running")
		case <-time.After(100 * time.Millisecond):
		}
		close(releaseFirst)
		select {
		case <-secondStarted:
		case <-time.After(4 * time.Second):
			t.Fatal("second refresh did not start")
		}
		if firstCanceled.Load() {
			t.Fatal("queued refresh canceled the in-flight enumeration")
		}
		// The worker starts call 2 only after call 1's callback was queued, and
		// ReadTree is blocked, so the single queued update is call 1's stale one.
		select {
		case fn := <-a.updates:
			fn()
		case <-time.After(4 * time.Second):
			t.Fatal("missing call 1 callback")
		}
		if !a.treeIndexLoading || !reflect.DeepEqual(a.treeFiles.Paths, []string{initial}) {
			t.Fatalf("superseded call 1 callback mutated state: loading=%v paths=%v", a.treeIndexLoading, a.treeFiles.Paths)
		}

		// Let call 2 finish and queue its UI callback (ReadTree is isolated so the
		// queued callback is guaranteed to be call 2's index update), then supersede its seq.
		close(releaseSecond)
		waitQueuedUpdate(t, a)
		a.scanTree()

		// Execute the queued stale callback from call 2; it must not overwrite index or clear loading.
		select {
		case fn := <-a.updates:
			fn()
		case <-time.After(4 * time.Second):
			t.Fatal("missing queued callback")
		}
		if !a.treeIndexLoading || !reflect.DeepEqual(a.treeFiles.Paths, []string{initial}) {
			t.Fatalf("superseded seq callback mutated state: loading=%v paths=%v", a.treeIndexLoading, a.treeFiles.Paths)
		}

		// Now let call 3 complete and verify the fresh index is installed.
		close(releaseThird)
		waitUpdates(t, a, func() bool { return !a.treeIndexLoading })
		want := []string{freshPath}
		if !reflect.DeepEqual(a.treeFiles.Paths, want) {
			t.Fatalf("fresh seq index not applied: got %v, want %v", a.treeFiles.Paths, want)
		}
	})

	t.Run("ignores result when workspace root changed", func(t *testing.T) {
		a, _ := testApp(t)
		oldRoot := a.root
		oldFile := filepath.Join(oldRoot, "old.txt")
		if err := os.WriteFile(oldFile, []byte("old"), 0644); err != nil {
			t.Fatal(err)
		}
		a.setTreeIndex(newFileIndex(oldRoot, []string{oldFile}))

		listStarted := make(chan struct{})
		releaseList := make(chan struct{})
		base := a.workspace()
		a.ws = &spyListFilesBackend{
			Backend:    base,
			onReadTree: blockReadTreeUntilCancel,
			onListFiles: func(ctx context.Context, root string) ([]string, error) {
				close(listStarted)
				<-releaseList
				return []string{filepath.Join(root, "from_old_root.txt")}, nil
			},
		}

		a.scanTree()
		select {
		case <-listStarted:
		case <-time.After(4 * time.Second):
			t.Fatal("ListFiles did not start")
		}

		// Simulate root change while keeping treeIndexSeq identical to exercise root guard directly.
		newRoot := t.TempDir()
		newFile := filepath.Join(newRoot, "new_root.txt")
		a.root = newRoot
		a.setTreeIndex(newFileIndex(newRoot, []string{newFile}))
		a.treeIndexLoading = false

		close(releaseList)
		select {
		case fn := <-a.updates:
			fn()
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for stale root callback")
		}
		want := []string{newFile}
		if !reflect.DeepEqual(a.treeFiles.Paths, want) {
			t.Fatalf("old root refresh overwrote new root index: got %v, want %v", a.treeFiles.Paths, want)
		}
	})

	t.Run("refresh error preserves existing ready index", func(t *testing.T) {
		a, _ := testApp(t)
		keep := filepath.Join(a.root, "keep.txt")
		a.setTreeIndex(newFileIndex(a.root, []string{keep}))

		base := a.workspace()
		a.ws = &spyListFilesBackend{
			Backend: base,
			onListFiles: func(ctx context.Context, root string) ([]string, error) {
				return nil, errors.New("temporary list error")
			},
		}

		a.scanTree()
		waitUpdates(t, a, func() bool { return !a.treeIndexLoading })
		if !a.treeIndexReady || !reflect.DeepEqual(a.treeFiles.Paths, []string{keep}) {
			t.Fatalf("refresh error damaged ready index: ready=%v paths=%v", a.treeIndexReady, a.treeFiles.Paths)
		}
	})
}

func TestScanTreeUnreadyIndexWithQuickOpen(t *testing.T) {
	t.Run("idle quick open after error does not trigger ListFiles", func(t *testing.T) {
		a, _ := testApp(t)
		file := filepath.Join(a.root, "notes.txt")
		if err := os.WriteFile(file, []byte("hello"), 0644); err != nil {
			t.Fatal(err)
		}

		var listCalls atomic.Int32
		base := a.workspace()
		a.ws = &spyListFilesBackend{
			Backend: base,
			onListFiles: func(ctx context.Context, root string) ([]string, error) {
				listCalls.Add(1)
				return nil, errors.New("initial list failed")
			},
		}

		a.quickOpen()
		waitUpdates(t, a, func() bool { return !a.treeIndexLoading })
		if a.modal == nil || a.modal.Open == nil || !a.modal.Open.Quick || a.modal.Open.Loading {
			t.Fatalf("expected Quick Open settled in error state, modal=%+v", a.modal)
		}
		if a.modal.Open.Error == "" || a.treeIndexReady || a.treeIndexLoading || listCalls.Load() != 1 {
			t.Fatalf("unexpected pre-scan state: err=%q ready=%v loading=%v calls=%d",
				a.modal.Open.Error, a.treeIndexReady, a.treeIndexLoading, listCalls.Load())
		}

		// Explorer query is empty, index is unready, and no load is in flight: scanTree must not call ListFiles.
		a.scanTree()
		waitUpdates(t, a, func() bool { return len(a.treeAll) == 1 })
		if listCalls.Load() != 1 || a.treeIndexReady || a.treeIndexLoading {
			t.Fatalf("scanTree triggered unexpected ListFiles for idle Quick Open: calls=%d ready=%v loading=%v",
				listCalls.Load(), a.treeIndexReady, a.treeIndexLoading)
		}
	})

	t.Run("in-flight initial quick open load restarts on scanTree and settles", func(t *testing.T) {
		a, _ := testApp(t)
		first := filepath.Join(a.root, "first.txt")
		second := filepath.Join(a.root, "second.txt")
		if err := os.WriteFile(first, []byte("1"), 0644); err != nil {
			t.Fatal(err)
		}

		var listCalls atomic.Int32
		firstStarted := make(chan struct{})
		firstCanceled := make(chan struct{})
		secondStarted := make(chan struct{})
		base := a.workspace()
		a.ws = &spyListFilesBackend{
			Backend: base,
			onListFiles: func(ctx context.Context, root string) ([]string, error) {
				call := listCalls.Add(1)
				if call == 1 {
					close(firstStarted)
					<-ctx.Done()
					close(firstCanceled)
					return nil, ctx.Err()
				}
				if call == 2 {
					close(secondStarted)
				}
				return base.ListFiles(ctx, root)
			},
		}

		a.quickOpen()
		select {
		case <-firstStarted:
		case <-time.After(4 * time.Second):
			t.Fatal("initial Quick Open ListFiles did not start")
		}
		if a.treeIndexReady || !a.treeIndexLoading || a.modal == nil || a.modal.Open == nil || !a.modal.Open.Loading {
			t.Fatalf("expected Quick Open loading before scanTree: ready=%v loading=%v modal=%+v",
				a.treeIndexReady, a.treeIndexLoading, a.modal)
		}

		if err := os.WriteFile(second, []byte("2"), 0644); err != nil {
			t.Fatal(err)
		}
		a.scanTree()
		select {
		case <-firstCanceled:
		case <-time.After(4 * time.Second):
			t.Fatal("scanTree did not cancel in-flight Quick Open ListFiles")
		}
		select {
		case <-secondStarted:
		case <-time.After(4 * time.Second):
			t.Fatal("scanTree did not restart canceled in-flight ListFiles")
		}

		waitUpdates(t, a, func() bool {
			return a.treeIndexReady && !a.treeIndexLoading && a.modal != nil && a.modal.Open != nil && !a.modal.Open.Loading
		})
		if listCalls.Load() != 2 {
			t.Fatalf("expected exactly 2 ListFiles calls, got %d", listCalls.Load())
		}
		want := []string{first, second}
		if !reflect.DeepEqual(a.treeFiles.Paths, want) || !reflect.DeepEqual(a.modal.Open.Index.Paths, want) {
			t.Fatalf("Quick Open did not receive refreshed index: treeFiles=%v modalIndex=%v want=%v",
				a.treeFiles.Paths, a.modal.Open.Index.Paths, want)
		}
		if a.modal.Open.Error != "" || len(a.modal.Visible) != 2 {
			t.Fatalf("unexpected Quick Open state after restart: err=%q visible=%+v", a.modal.Open.Error, a.modal.Visible)
		}
	})
}

func TestScanTreeCoalescesPendingRefreshesAndCancelsBlockedPublish(t *testing.T) {
	t.Run("bounds concurrency to one and coalesces queued refreshes to latest", func(t *testing.T) {
		a, _ := testApp(t)
		initial := filepath.Join(a.root, "initial.txt")
		latest := filepath.Join(a.root, "latest.txt")
		a.setTreeIndex(newFileIndex(a.root, []string{initial}))

		var active atomic.Int32
		var maxActive atomic.Int32
		var calls atomic.Int32
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		var firstCanceled atomic.Bool

		base := a.workspace()
		a.ws = &spyListFilesBackend{
			Backend:    base,
			onReadTree: blockReadTreeUntilCancel,
			onListFiles: func(ctx context.Context, root string) ([]string, error) {
				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer active.Add(-1)

				call := calls.Add(1)
				if call == 1 {
					close(firstStarted)
					<-releaseFirst
					firstCanceled.Store(ctx.Err() != nil)
					return []string{filepath.Join(root, "stale.txt")}, nil
				}
				return []string{latest}, nil
			},
		}

		// First refresh starts and blocks; consecutive scanTree calls coalesce to
		// the latest and wait for it instead of canceling it, because a remote
		// server keeps enumerating after a client-side cancel.
		a.scanTree()
		select {
		case <-firstStarted:
		case <-time.After(4 * time.Second):
			t.Fatal("first refresh did not start")
		}
		for range 5 {
			a.scanTree()
		}
		// While the first enumeration is still running, old index remains readable.
		if !a.treeIndexReady || !reflect.DeepEqual(a.treeFiles.Paths, []string{initial}) {
			t.Fatalf("stale index unavailable while coalesced refresh pending: ready=%v paths=%v", a.treeIndexReady, a.treeFiles.Paths)
		}

		close(releaseFirst)
		waitUpdates(t, a, func() bool { return !a.treeIndexLoading })
		if firstCanceled.Load() {
			t.Fatal("background refresh canceled the in-flight enumeration")
		}
		if maxActive.Load() != 1 {
			t.Fatalf("expected bounded concurrency of 1, got maxActive=%d", maxActive.Load())
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 5 queued refreshes to coalesce into 1 follow-up ListFiles (total 2), got %d", calls.Load())
		}
		if !reflect.DeepEqual(a.treeFiles.Paths, []string{latest}) {
			t.Fatalf("coalesced latest refresh not applied: got %v, want [%s]", a.treeFiles.Paths, latest)
		}
	})

	t.Run("canceled refresh aborts blocked publish when updates channel is full", func(t *testing.T) {
		a, _ := testApp(t)
		initial := filepath.Join(a.root, "initial.txt")
		stale := filepath.Join(a.root, "stale.txt")
		fresh := filepath.Join(a.root, "fresh.txt")
		a.setTreeIndex(newFileIndex(a.root, []string{initial}))

		var calls atomic.Int32
		firstReturned := make(chan struct{})
		secondStarted := make(chan struct{})
		releaseSecond := make(chan struct{})

		base := a.workspace()
		a.ws = &spyListFilesBackend{
			Backend:    base,
			onReadTree: blockReadTreeUntilCancel,
			onListFiles: func(ctx context.Context, root string) ([]string, error) {
				if calls.Add(1) == 1 {
					defer close(firstReturned)
					return []string{stale}, nil
				}
				close(secondStarted)
				<-releaseSecond
				return []string{fresh}, nil
			},
		}

		// Fill a.updates completely so publishing the first result blocks.
		filled := 0
		for len(a.updates) < cap(a.updates) {
			a.updates <- func() {}
			filled++
		}

		a.scanTree()
		select {
		case <-firstReturned:
		case <-time.After(4 * time.Second):
			t.Fatal("first ListFiles did not finish")
		}

		// Invalidate (as a workspace change does) while a.updates is still
		// completely full. The single worker can only start the next load if the
		// first aborts its blocked publish on cancellation.
		a.invalidateTreeIndex()
		select {
		case <-secondStarted:
		case <-time.After(4 * time.Second):
			t.Fatal("canceled refresh failed to abort blocked publish before starting next refresh")
		}

		// The canceled worker must exit while a.updates is still full, which
		// only happens if its blocked publish aborted on cancellation.
		deadline := time.Now().Add(4 * time.Second)
		for {
			treeIndexRunnersMu.Lock()
			n := treeIndexAbandoned[a]
			treeIndexRunnersMu.Unlock()
			if n == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("canceled refresh stayed blocked publishing into the full updates channel")
			}
			time.Sleep(5 * time.Millisecond)
		}

		// Drain the dummy fillers, release the second refresh, and confirm only fresh arrives.
		for range filled {
			(<-a.updates)()
		}
		close(releaseSecond)
		waitUpdates(t, a, func() bool { return !a.treeIndexLoading })
		if !reflect.DeepEqual(a.treeFiles.Paths, []string{fresh}) {
			t.Fatalf("unexpected final index after canceled publish: got %v, want [%s]", a.treeFiles.Paths, fresh)
		}
	})
}

func TestScanTreeRefreshKeepsQuickOpenSelection(t *testing.T) {
	for _, failRefresh := range []bool{false, true} {
		name := "refresh succeeds"
		if failRefresh {
			name = "refresh fails"
		}
		t.Run(name, func(t *testing.T) {
			a, _ := testApp(t)
			for _, n := range []string{"bravo.txt", "charlie.txt", "delta.txt"} {
				if err := os.WriteFile(filepath.Join(a.root, n), []byte(n), 0644); err != nil {
					t.Fatal(err)
				}
			}
			var mu sync.Mutex
			calls := 0
			base := a.workspace()
			a.ws = &spyListFilesBackend{
				Backend:    base,
				onReadTree: blockReadTreeUntilCancel,
				onListFiles: func(ctx context.Context, root string) ([]string, error) {
					mu.Lock()
					calls++
					call := calls
					mu.Unlock()
					if call > 1 && failRefresh {
						return nil, errors.New("refresh failed")
					}
					return base.ListFiles(ctx, root)
				},
			}
			a.loadTreeIndex()
			waitUpdates(t, a, func() bool { return a.treeIndexReady })
			a.quickOpen()
			m := a.modal
			if m == nil || m.Open == nil || len(m.Visible) < 3 {
				t.Fatalf("Quick Open entries = %+v", m)
			}
			m.Selected = len(m.Visible) - 1
			selected := m.Visible[m.Selected].Path

			// A new file that ranks first would shift indices if selection were reset or kept by index.
			if err := os.WriteFile(filepath.Join(a.root, "alpha.txt"), []byte("a"), 0644); err != nil {
				t.Fatal(err)
			}
			a.scanTree()
			waitUpdates(t, a, func() bool { return !a.treeIndexLoading })
			if a.modal != m {
				t.Fatal("Quick Open closed by refresh")
			}
			if m.Selected < 0 || m.Selected >= len(m.Visible) || m.Visible[m.Selected].Path != selected {
				t.Fatalf("selection moved after background refresh: selected=%d visible=%+v want %s", m.Selected, m.Visible, selected)
			}
			if failRefresh && m.Open.Error != "" {
				t.Fatalf("failed refresh replaced usable index with error %q", m.Open.Error)
			}
		})
	}
}

func TestTreeIndexCancelStopsRunningBackgroundRefresh(t *testing.T) {
	a, _ := testApp(t)
	a.setTreeIndex(newFileIndex(a.root, []string{filepath.Join(a.root, "initial.txt")}))
	started := make(chan struct{})
	canceled := make(chan struct{})
	var calls atomic.Int32
	base := a.workspace()
	a.ws = &spyListFilesBackend{
		Backend:    base,
		onReadTree: blockReadTreeUntilCancel,
		onListFiles: func(ctx context.Context, root string) ([]string, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-ctx.Done()
				close(canceled)
				return nil, ctx.Err()
			}
			return nil, nil
		},
	}
	a.scanTree()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("first enumeration did not start")
	}
	// A second refresh queues behind the running one without canceling it.
	a.scanTree()
	select {
	case <-canceled:
		t.Fatal("queued refresh canceled the running enumeration")
	case <-time.After(100 * time.Millisecond):
	}
	// Workspace switches and shutdown cancel through treeIndexCancel; that must
	// stop the running build too, not only the latest queued request.
	a.treeIndexCancel()
	select {
	case <-canceled:
	case <-time.After(4 * time.Second):
		t.Fatal("treeIndexCancel did not cancel the running enumeration")
	}
}

func TestScanTreeSupersedesHungEnumerationAfterDeadline(t *testing.T) {
	old := treeIndexSupersedeAfter
	treeIndexSupersedeAfter = 50 * time.Millisecond
	t.Cleanup(func() { treeIndexSupersedeAfter = old })

	a, _ := testApp(t)
	a.setTreeIndex(newFileIndex(a.root, []string{filepath.Join(a.root, "initial.txt")}))
	latest := filepath.Join(a.root, "latest.txt")
	started := make(chan struct{})
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	var calls atomic.Int32
	base := a.workspace()
	a.ws = &spyListFilesBackend{
		Backend:    base,
		onReadTree: blockReadTreeUntilCancel,
		onListFiles: func(ctx context.Context, root string) ([]string, error) {
			if calls.Add(1) == 1 {
				// Hung enumeration (e.g. a read blocked on an unresponsive
				// mount) that does not return even when canceled.
				close(started)
				<-unblock
				return nil, ctx.Err()
			}
			return []string{latest}, nil
		},
	}
	a.scanTree()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("first enumeration did not start")
	}
	a.scanTree()
	waitUpdates(t, a, func() bool { return !a.treeIndexLoading })
	if !reflect.DeepEqual(a.treeFiles.Paths, []string{latest}) {
		t.Fatalf("latest refresh blocked behind hung enumeration: %v", a.treeFiles.Paths)
	}
	if calls.Load() != 2 {
		t.Fatalf("ListFiles calls = %d, want 2", calls.Load())
	}
}

func TestInvalidateTreeIndexDoesNotWaitForBlockedEnumeration(t *testing.T) {
	a, _ := testApp(t)
	fresh := filepath.Join(a.root, "fresh.txt")
	started := make(chan struct{})
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	var calls atomic.Int32
	base := a.workspace()
	a.ws = &spyListFilesBackend{
		Backend:    base,
		onReadTree: blockReadTreeUntilCancel,
		onListFiles: func(ctx context.Context, root string) ([]string, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-unblock // ignores cancellation
				return nil, ctx.Err()
			}
			return []string{fresh}, nil
		},
	}
	a.setTreeQuery("fresh")
	waitStarted := func() {
		select {
		case <-started:
		case <-time.After(4 * time.Second):
			t.Fatal("first enumeration did not start")
		}
	}
	waitStarted()
	// A workspace change invalidates the index; the new load must start on a
	// fresh worker instead of queueing behind the blocked read.
	a.invalidateTreeIndex()
	waitUpdates(t, a, func() bool { return a.treeIndexReady })
	if !reflect.DeepEqual(a.treeFiles.Paths, []string{fresh}) {
		t.Fatalf("index after invalidation = %v, want [%s]", a.treeFiles.Paths, fresh)
	}
}

func TestTreeIndexAbandonedWorkersAreBounded(t *testing.T) {
	old := treeIndexSupersedeAfter
	treeIndexSupersedeAfter = 10 * time.Millisecond
	t.Cleanup(func() { treeIndexSupersedeAfter = old })

	a, _ := testApp(t)
	unblock := make(chan struct{})
	var blocked, maxBlocked atomic.Int32
	base := a.workspace()
	a.ws = &spyListFilesBackend{
		Backend:    base,
		onReadTree: blockReadTreeUntilCancel,
		onListFiles: func(ctx context.Context, root string) ([]string, error) {
			n := blocked.Add(1)
			for {
				m := maxBlocked.Load()
				if n <= m || maxBlocked.CompareAndSwap(m, n) {
					break
				}
			}
			<-unblock // a read that never honors cancellation
			blocked.Add(-1)
			return nil, ctx.Err()
		},
	}
	a.setTreeIndex(newFileIndex(a.root, nil))
	// Keep refreshing and invalidating while every read hangs.
	for range 20 {
		a.scanTree()
		time.Sleep(15 * time.Millisecond)
		a.setTreeQuery("x")
		a.invalidateTreeIndex()
	}
	if got := maxBlocked.Load(); got > maxAbandonedTreeIndexWorkers+1 {
		t.Fatalf("blocked ListFiles goroutines = %d, want <= %d", got, maxAbandonedTreeIndexWorkers+1)
	}
	close(unblock)
	deadline := time.Now().Add(4 * time.Second)
	for blocked.Load() != 0 || func() bool {
		treeIndexRunnersMu.Lock()
		defer treeIndexRunnersMu.Unlock()
		return treeIndexAbandoned[a] != 0
	}() {
		if time.Now().After(deadline) {
			t.Fatal("abandoned workers did not exit after reads returned")
		}
		for len(a.updates) > 0 {
			(<-a.updates)()
		}
		time.Sleep(5 * time.Millisecond)
	}
}
