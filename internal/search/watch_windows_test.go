//go:build windows

package search

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWindowsDirWatcherInvalidatesCacheOnExternalMutation(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "alpha.go")
	if err := os.WriteFile(f1, []byte("package demo\nconst OldNeedle = 1\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cache := NewWorkspaceCacheWithCapacity(true, 8*1024*1024)
	defer cache.Close()
	ctx := WithCache(context.Background(), cache)

	if !cache.HasActiveWatcher(root) {
		t.Fatal("expected active ReadDirectoryChangesW watcher on Windows")
	}

	hits, _, err := Run(ctx, root, "OldNeedle", Options{Case: true}, nil)
	if err != nil || len(hits) != 1 {
		t.Fatalf("initial watched search = (%d hits, err=%v)", len(hits), err)
	}

	// Mutate file externally without calling InvalidatePath; ReadDirectoryChangesW
	// must invalidate the cache automatically.
	if err := os.WriteFile(f1, []byte("package demo\nconst NewNeedle = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, _, err := Run(ctx, root, "NewNeedle", Options{Case: true}, nil)
		if err == nil && len(got) == 1 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("ReadDirectoryChangesW watcher did not invalidate modified file within 3s")
}
