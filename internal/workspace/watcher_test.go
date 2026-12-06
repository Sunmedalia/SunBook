package workspace

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalWatcherCoalescingPriorityLimitAndAtomicSave(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()

	w, err := NewLocalWatcherWithOptions(2, 30*time.Millisecond)
	if err != nil {
		t.Fatalf("NewLocalWatcherWithOptions: %v", err)
	}
	defer w.Close()

	// Priority cap: only first 2 dirs watched, degraded=true.
	watched, degraded := w.SyncDirs([]string{dirA, dirB, dirC})
	if watched != 2 || !degraded {
		t.Fatalf("SyncDirs(3 with cap 2) = (%d, %v), want (2, true)", watched, degraded)
	}

	// Atomic rename save inside dirA must fire a coalesced event.
	tmp := filepath.Join(dirA, ".tmp-file")
	target := filepath.Join(dirA, "hello.txt")
	if err := os.WriteFile(tmp, []byte("v1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, target); err != nil {
		t.Fatal(err)
	}

	seenTarget := false
	deadline := time.After(2 * time.Second)
	for !seenTarget {
		select {
		case batch := <-w.Events():
			for _, ev := range batch.Events {
				if filepath.Clean(ev.Path) == filepath.Clean(target) {
					seenTarget = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for watch event on %s", target)
		}
	}

	// Shrinking watch list clears degraded flag.
	watched, degraded = w.SyncDirs([]string{dirA})
	if watched != 1 || degraded {
		t.Fatalf("SyncDirs(1) = (%d, %v), want (1, false)", watched, degraded)
	}
}

func TestResolveGitWatchDirsStandardAndWorktree(t *testing.T) {
	repo := t.TempDir()
	heads := filepath.Join(repo, ".git", "refs", "heads")
	if err := os.MkdirAll(heads, 0755); err != nil {
		t.Fatal(err)
	}
	dirs := ResolveGitWatchDirs(repo)
	if len(dirs) < 3 {
		t.Fatalf("expected >=3 standard git dirs, got %+v", dirs)
	}

	// Linked worktree with .git file pointing to gitdir + commondir.
	wt := t.TempDir()
	wtGit := filepath.Join(repo, ".git", "worktrees", "wt1")
	if err := os.MkdirAll(wtGit, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGit, "commondir"), []byte("../..\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+wtGit+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wtDirs := ResolveGitWatchDirs(wt)
	foundWT, foundHeads := false, false
	for _, d := range wtDirs {
		if d == filepath.Clean(wtGit) {
			foundWT = true
		}
		if d == filepath.Clean(heads) {
			foundHeads = true
		}
	}
	if !foundWT || !foundHeads {
		t.Fatalf("worktree git dirs missing expected entries: %+v", wtDirs)
	}
}
