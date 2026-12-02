package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHunkStageUnstageDiscardAndStashWorkflow(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "SunBook"},
		{"config", "user.email", "sunbook@example.com"},
	} {
		if _, err := Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}

	// Build a file with two widely separated regions so git produces 2 distinct hunks.
	var base []string
	for i := 1; i <= 25; i++ {
		base = append(base, "line-"+string(rune('A'+i-1)))
	}
	file := filepath.Join(dir, "multi.txt")
	origText := strings.Join(base, "\n") + "\n"
	if err := os.WriteFile(file, []byte(origText), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, dir, "add", "multi.txt"); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, dir, "initial"); err != nil {
		t.Fatal(err)
	}

	// Edit line 1 and line 25 -> 2 distinct hunks.
	edited := append([]string(nil), base...)
	edited[0] = "line-A-CHANGED"
	edited[24] = "line-Y-CHANGED"
	if err := os.WriteFile(file, []byte(strings.Join(edited, "\n")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	hunks, err := FileHunks(ctx, dir, "multi.txt", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(hunks) != 2 {
		t.Fatalf("expected 2 worktree hunks, got %d: %+v", len(hunks), hunks)
	}

	// 1. Stage ONLY the first hunk -> index has hunk 1, worktree still has hunk 2!
	if err := StageHunk(ctx, dir, hunks[0]); err != nil {
		t.Fatal(err)
	}
	stagedHunks, err := FileHunks(ctx, dir, "multi.txt", true)
	if err != nil || len(stagedHunks) != 1 {
		t.Fatalf("expected 1 staged hunk, got %d err=%v", len(stagedHunks), err)
	}
	remHunks, err := FileHunks(ctx, dir, "multi.txt", false)
	if err != nil || len(remHunks) != 1 {
		t.Fatalf("expected 1 remaining unstaged hunk, got %d err=%v", len(remHunks), err)
	}

	// 2. Unstage the staged hunk -> back to 2 unstaged hunks.
	if err := UnstageHunk(ctx, dir, stagedHunks[0]); err != nil {
		t.Fatal(err)
	}
	hunks2, err := FileHunks(ctx, dir, "multi.txt", false)
	if err != nil || len(hunks2) != 2 {
		t.Fatalf("expected 2 unstaged hunks after unstage, got %d err=%v", len(hunks2), err)
	}

	// 3. Discard ONLY the second hunk -> worktree retains first hunk only!
	if err := DiscardHunk(ctx, dir, hunks2[1]); err != nil {
		t.Fatal(err)
	}
	afterDiscard, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(afterDiscard), "line-A-CHANGED") || strings.Contains(string(afterDiscard), "line-Y-CHANGED") {
		t.Fatalf("unexpected file content after discarding hunk 2: %q", string(afterDiscard))
	}

	// 4. Stash push, list, and pop!
	if err := StashPush(ctx, dir, "wip-hunk1"); err != nil {
		t.Fatal(err)
	}
	stashes, err := ListStashes(ctx, dir)
	if err != nil || len(stashes) != 1 || !strings.Contains(stashes[0].Message, "wip-hunk1") {
		t.Fatalf("unexpected stashes: %+v err=%v", stashes, err)
	}
	cleanData, _ := os.ReadFile(file)
	if string(cleanData) != origText {
		t.Fatal("worktree was not clean after stash push")
	}
	if err := StashPop(ctx, dir, stashes[0].Ref); err != nil {
		t.Fatal(err)
	}
	restored, _ := os.ReadFile(file)
	if !strings.Contains(string(restored), "line-A-CHANGED") {
		t.Fatal("stash pop did not restore change")
	}
}
