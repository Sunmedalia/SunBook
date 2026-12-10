package git

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSanitizeWorktreeSlug(t *testing.T) {
	validSlug := regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: "lane"},
		{name: "whitespace only", raw: "   \t\n  ", want: "lane"},
		{name: "punctuation only", raw: "---___...///", want: "lane"},
		{name: "unicode only", raw: "中文标题🚀", want: "lane"},
		{name: "mixed unicode and ascii", raw: "Fix 中文 UI 渲染 bug!", want: "fix-ui-bug"},
		{name: "path traversal", raw: "../evil", want: "evil"},
		{name: "nested traversal and backslashes", raw: `../../etc\passwd\..\shadow`, want: "etc-passwd-shadow"},
		{name: "spaces and case", raw: "  Add   ADE Mode  V2  ", want: "add-ade-mode-v2"},
		{name: "underscores preserved", raw: "feat_ade_lane_1", want: "feat_ade_lane_1"},
		{name: "leading and trailing dashes", raw: "---leading-and-trailing---", want: "leading-and-trailing"},
		{name: "leading and trailing underscores", raw: "___under_score___", want: "under_score"},
		{name: "mixed leading separators", raw: "-_-alpha-_-", want: "alpha"},
		{name: "collapsed dash runs", raw: "a---b   c...d", want: "a-b-c-d"},
		{name: "git invalid ref chars", raw: "feat@{1}~^:?*[]\\end", want: "feat-1-end"},
		{name: "long string truncated to 40", raw: strings.Repeat("a", 55), want: strings.Repeat("a", 40)},
		{name: "long string trims trailing dash after cut", raw: strings.Repeat("a", 39) + "-bbb", want: strings.Repeat("a", 39)},
		{name: "long string trims trailing underscore after cut", raw: strings.Repeat("b", 39) + "_ccc", want: strings.Repeat("b", 39)},
		{name: "long leading separators trimmed before cut", raw: strings.Repeat("_", 50) + "valid-slug", want: "valid-slug"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeWorktreeSlug(tc.raw)
			if got != tc.want {
				t.Fatalf("SanitizeWorktreeSlug(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			if len(got) > 40 {
				t.Fatalf("slug %q exceeds 40 chars (%d)", got, len(got))
			}
			if !validSlug.MatchString(got) {
				t.Fatalf("slug %q does not match [a-z0-9][a-z0-9_-]*", got)
			}
			for _, forbidden := range []string{"..", "/", `\`, "--"} {
				if strings.Contains(got, forbidden) {
					t.Fatalf("slug %q contains forbidden substring %q", got, forbidden)
				}
			}
		})
	}
}

func TestParseWorktreeListPorcelain(t *testing.T) {
	raw := strings.Join([]string{
		"worktree /repo/main path",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/main",
		"",
		"worktree /repo/wt locked",
		"HEAD 2222222222222222222222222222222222222222",
		"branch refs/heads/feat/lane-1",
		"locked maintenance in progress",
		"",
		"worktree /repo/wt detached",
		"HEAD 3333333333333333333333333333333333333333",
		"detached",
		"locked",
		"prunable gitdir file points to non-existent location",
		"",
		"worktree /repo/bare.git",
		"bare",
		"",
	}, "\r\n")

	list := parseWorktreeList(raw)
	if len(list) != 4 {
		t.Fatalf("got %d worktrees, want 4: %+v", len(list), list)
	}

	if !list[0].IsMain || list[0].Path != filepath.Clean(filepath.FromSlash("/repo/main path")) || list[0].Branch != "main" || list[0].HEAD != "1111111111111111111111111111111111111111" {
		t.Fatalf("unexpected main entry: %+v", list[0])
	}
	if list[1].IsMain || list[1].Branch != "feat/lane-1" || !list[1].Locked || list[1].LockedReason != "maintenance in progress" {
		t.Fatalf("unexpected locked entry: %+v", list[1])
	}
	if list[2].IsMain || !list[2].Detached || list[2].Branch != "" || !list[2].Locked || list[2].LockedReason != "" || !list[2].Prunable {
		t.Fatalf("unexpected detached/prunable entry: %+v", list[2])
	}
	if list[3].IsMain || !list[3].Bare {
		t.Fatalf("unexpected bare entry: %+v", list[3])
	}
}

func TestWorktreeLifecycle(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "base.txt", "base\n")
	if err := StageAll(ctx, root); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, root, "initial"); err != nil {
		t.Fatal(err)
	}
	baseHash := mustRun(t, ctx, root, "rev-parse", "HEAD")

	// Initially only the main worktree exists.
	list, err := ListWorktrees(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].IsMain || list[0].Branch != "main" || list[0].HEAD != baseHash || !samePath(list[0].Path, root) {
		t.Fatalf("unexpected initial worktrees: %+v", list)
	}

	// Input validation on AddWorktree.
	if _, err := AddWorktree(ctx, root, filepath.Join(t.TempDir(), "bad"), "-invalid", ""); err == nil {
		t.Fatal("expected AddWorktree to reject leading-dash branch")
	}
	if _, err := AddWorktree(ctx, root, "", "feat/valid", ""); err == nil {
		t.Fatal("expected AddWorktree to reject empty targetPath")
	}

	// 1. AddWorktree creating a brand-new branch inside nested parent dirs with spaces.
	wtParent := t.TempDir()
	wt1Path := filepath.Join(wtParent, "nested dir", "lane one")
	wt1, err := AddWorktree(ctx, root, wt1Path, "feat/lane-one", "")
	if err != nil {
		t.Fatalf("AddWorktree new branch failed: %v", err)
	}
	if wt1.IsMain || wt1.Branch != "feat/lane-one" || wt1.HEAD != baseHash || !samePath(wt1.Path, wt1Path) {
		t.Fatalf("unexpected wt1: %+v", wt1)
	}

	// 2. AddWorktree checking out an existing local branch.
	if err := CreateBranch(ctx, root, "feat/existing", "refs/heads/main", false, false); err != nil {
		t.Fatal(err)
	}
	wt2Path := filepath.Join(wtParent, "lane-two")
	wt2, err := AddWorktree(ctx, root, wt2Path, "feat/existing", "HEAD")
	if err != nil {
		t.Fatalf("AddWorktree existing branch failed: %v", err)
	}
	if wt2.IsMain || wt2.Branch != "feat/existing" || !samePath(wt2.Path, wt2Path) {
		t.Fatalf("unexpected wt2: %+v", wt2)
	}

	// Verify real git locked worktree metadata is parsed by ListWorktrees.
	mustRun(t, ctx, root, "worktree", "lock", "--reason", "in use by lane", "--", wt2.Path)
	list, err = ListWorktrees(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 worktrees, got %d: %+v", len(list), list)
	}
	mainCount := 0
	foundLocked := false
	for _, wt := range list {
		if wt.IsMain {
			mainCount++
		}
		if samePath(wt.Path, wt2.Path) && wt.Locked && wt.LockedReason == "in use by lane" {
			foundLocked = true
		}
	}
	if mainCount != 1 {
		t.Fatalf("expected exactly 1 main worktree, got %d", mainCount)
	}
	if !foundLocked {
		t.Fatalf("expected locked metadata for wt2 in %+v", list)
	}
	mustRun(t, ctx, root, "worktree", "unlock", "--", wt2.Path)

	// 3. WorktreeDirty: clean -> modified -> modified + untracked -> clean after commit.
	dirty, count, err := WorktreeDirty(ctx, wt1.Path)
	if err != nil || dirty || count != 0 {
		t.Fatalf("expected clean wt1, got dirty=%v count=%d err=%v", dirty, count, err)
	}

	writeFile(t, wt1.Path, "base.txt", "modified\n")
	dirty, count, err = WorktreeDirty(ctx, wt1.Path)
	if err != nil || !dirty || count != 1 {
		t.Fatalf("expected 1 modified file, got dirty=%v count=%d err=%v", dirty, count, err)
	}

	writeFile(t, wt1.Path, "untracked.txt", "hello\n")
	dirty, count, err = WorktreeDirty(ctx, wt1.Path)
	if err != nil || !dirty || count != 2 {
		t.Fatalf("expected 2 changed files, got dirty=%v count=%d err=%v", dirty, count, err)
	}

	// 4. RemoveWorktree refuses main worktree.
	if err := RemoveWorktree(ctx, root, root, true, false); err == nil || !strings.Contains(strings.ToLower(err.Error()), "main") {
		t.Fatalf("expected refusal to remove main worktree, got %v", err)
	}

	// 5. RemoveWorktree refuses dirty worktree when !force.
	if err := RemoveWorktree(ctx, root, wt1.Path, false, false); err == nil || !strings.Contains(strings.ToLower(err.Error()), "uncommitted") {
		t.Fatalf("expected refusal to remove dirty worktree without force, got %v", err)
	}
	if _, err := os.Stat(wt1.Path); err != nil {
		t.Fatalf("dirty worktree should still exist after refused removal: %v", err)
	}

	// 6. RemoveWorktree removes clean worktree without deleting branch.
	if err := RemoveWorktree(ctx, root, wt2Path, false, false); err != nil {
		t.Fatalf("RemoveWorktree clean failed: %v", err)
	}
	if _, err := os.Stat(wt2.Path); !os.IsNotExist(err) {
		t.Fatalf("expected wt2 directory to be removed, stat err=%v", err)
	}
	if _, err := Run(ctx, root, "rev-parse", "--verify", "--quiet", "refs/heads/feat/existing"); err != nil {
		t.Fatalf("branch feat/existing should still exist when deleteBranch=false: %v", err)
	}

	// 7. Commit in wt1 (unmerged relative to main), dirty it again, then force-remove + deleteBranch.
	if err := StageAll(ctx, wt1.Path); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, wt1.Path, "lane one work"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt1.Path, "scratch.txt", "dirty again\n")

	if err := RemoveWorktree(ctx, root, wt1Path, true, true); err != nil {
		t.Fatalf("RemoveWorktree force+deleteBranch failed: %v", err)
	}
	if _, err := os.Stat(wt1.Path); !os.IsNotExist(err) {
		t.Fatalf("expected wt1 directory to be removed, stat err=%v", err)
	}
	if _, err := Run(ctx, root, "rev-parse", "--verify", "--quiet", "refs/heads/feat/lane-one"); err == nil {
		t.Fatal("expected branch feat/lane-one to be deleted")
	}

	list, err = ListWorktrees(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].IsMain {
		t.Fatalf("expected only main worktree remaining, got %+v", list)
	}
}

func TestInspectWorktreeMergeAndMergeBranch(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "shared.txt", "line1\n")
	if err := StageAll(ctx, root); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, root, "base"); err != nil {
		t.Fatal(err)
	}

	wtBase := t.TempDir()

	// Create a clean feature worktree with 2 commits ahead.
	cleanWT, err := AddWorktree(ctx, root, filepath.Join(wtBase, "clean-wt"), "feat/clean", "main")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, cleanWT.Path, "clean1.txt", "one\n")
	if err := StageAll(ctx, cleanWT.Path); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, cleanWT.Path, "clean commit 1"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, cleanWT.Path, "clean2.txt", "two\n")
	if err := StageAll(ctx, cleanWT.Path); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, cleanWT.Path, "clean commit 2"); err != nil {
		t.Fatal(err)
	}

	// Create a second feature worktree for squash merge testing.
	squashWT, err := AddWorktree(ctx, root, filepath.Join(wtBase, "squash-wt"), "feat/squash", "main")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, squashWT.Path, "squash1.txt", "s1\n")
	if err := StageAll(ctx, squashWT.Path); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, squashWT.Path, "squash commit 1"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, squashWT.Path, "squash2.txt", "s2\n")
	if err := StageAll(ctx, squashWT.Path); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, squashWT.Path, "squash commit 2"); err != nil {
		t.Fatal(err)
	}

	// Create a conflicting worktree modifying shared.txt.
	conflictWT, err := AddWorktree(ctx, root, filepath.Join(wtBase, "conflict-wt"), "feat/conflict", "main")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, conflictWT.Path, "shared.txt", "conflict from lane\n")
	if err := StageAll(ctx, conflictWT.Path); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, conflictWT.Path, "conflicting lane edit"); err != nil {
		t.Fatal(err)
	}

	// Advance main by 1 commit touching shared.txt so all lanes are 1 behind main,
	// clean-wt merges cleanly, and conflict-wt conflicts.
	writeFile(t, root, "shared.txt", "main edit\n")
	if err := StageAll(ctx, root); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, root, "main advance"); err != nil {
		t.Fatal(err)
	}

	// Inspect clean worktree (default baseRef -> HEAD/main).
	st, err := InspectWorktreeMerge(ctx, root, cleanWT.Path, "feat/clean", "")
	if err != nil {
		t.Fatalf("InspectWorktreeMerge clean failed: %v", err)
	}
	if st.Branch != "feat/clean" || st.BaseBranch != "main" || st.Ahead != 2 || st.Behind != 1 || st.Dirty || st.ChangedFiles != 0 || st.MergeConflicts {
		t.Fatalf("unexpected clean merge status: %+v", st)
	}

	// Dirty the clean worktree and verify InspectWorktreeMerge reports Dirty and ChangedFiles.
	writeFile(t, cleanWT.Path, "uncommitted.txt", "wip\n")
	stDirty, err := InspectWorktreeMerge(ctx, root, cleanWT.Path, "feat/clean", "main")
	if err != nil {
		t.Fatalf("InspectWorktreeMerge dirty failed: %v", err)
	}
	if !stDirty.Dirty || stDirty.ChangedFiles != 1 || stDirty.Ahead != 2 || stDirty.Behind != 1 {
		t.Fatalf("unexpected dirty merge status: %+v", stDirty)
	}
	if err := os.Remove(filepath.Join(cleanWT.Path, "uncommitted.txt")); err != nil {
		t.Fatal(err)
	}

	// Inspect conflicting worktree and ensure probe is non-mutating.
	stConflict, err := InspectWorktreeMerge(ctx, root, conflictWT.Path, "feat/conflict", "main")
	if err != nil {
		t.Fatalf("InspectWorktreeMerge conflict failed: %v", err)
	}
	if stConflict.Ahead != 1 || stConflict.Behind != 1 || stConflict.Dirty {
		t.Fatalf("unexpected conflict ahead/behind/dirty: %+v", stConflict)
	}
	// If this git supports `merge-tree --write-tree`, MergeConflicts must be true.
	if _, probeErr := Run(ctx, root, "merge-tree", "--write-tree", "main", "feat/clean"); probeErr == nil {
		if !stConflict.MergeConflicts {
			t.Fatalf("expected MergeConflicts=true for conflicting branch, got %+v", stConflict)
		}
	}
	if mainDirty, _, err := WorktreeDirty(ctx, root); err != nil || mainDirty {
		t.Fatalf("conflict probe mutated main worktree: dirty=%v err=%v", mainDirty, err)
	}

	// MergeWorktreeBranch validation.
	if _, err := MergeWorktreeBranch(ctx, root, "", false); err == nil {
		t.Fatal("expected MergeWorktreeBranch to reject empty branch")
	}
	if _, err := MergeWorktreeBranch(ctx, root, "--abort", false); err == nil {
		t.Fatal("expected MergeWorktreeBranch to reject leading-dash branch")
	}

	// Clean normal merge (`squash == false`).
	out, err := MergeWorktreeBranch(ctx, root, "feat/clean", false)
	if err != nil {
		t.Fatalf("MergeWorktreeBranch clean failed: %v", err)
	}
	if out == "" {
		t.Fatal("expected non-empty merge output")
	}
	for _, name := range []string{"clean1.txt", "clean2.txt"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("expected merged file %s in main worktree: %v", name, err)
		}
	}
	if mainDirty, _, err := WorktreeDirty(ctx, root); err != nil || mainDirty {
		t.Fatalf("expected clean main worktree after normal merge, dirty=%v err=%v", mainDirty, err)
	}

	// Remove merged clean worktree with deleteBranch=true (non-force -d should succeed now).
	if err := RemoveWorktree(ctx, root, cleanWT.Path, false, true); err != nil {
		t.Fatalf("expected clean removal + -d branch delete of merged worktree: %v", err)
	}
	if _, err := Run(ctx, root, "rev-parse", "--verify", "--quiet", "refs/heads/feat/clean"); err == nil {
		t.Fatal("expected merged branch feat/clean to be deleted")
	}

	// Clean squash merge (`squash == true`).
	headBeforeSquash := mustRun(t, ctx, root, "rev-parse", "HEAD")
	squashOut, err := MergeWorktreeBranch(ctx, root, "feat/squash", true)
	if err != nil {
		t.Fatalf("MergeWorktreeBranch squash failed: %v", err)
	}
	if squashOut == "" {
		t.Fatal("expected non-empty squash merge output")
	}
	headAfterSquash := mustRun(t, ctx, root, "rev-parse", "HEAD")
	if headAfterSquash != headBeforeSquash {
		t.Fatalf("squash merge should not advance HEAD before commit: before=%s after=%s", headBeforeSquash, headAfterSquash)
	}
	staged := mustRun(t, ctx, root, "diff", "--cached", "--name-only")
	if !strings.Contains(staged, "squash1.txt") || !strings.Contains(staged, "squash2.txt") {
		t.Fatalf("expected squashed files staged in index, got %q", staged)
	}
	if err := Commit(ctx, root, "squash feat/squash"); err != nil {
		t.Fatalf("commit after squash merge failed: %v", err)
	}
	if mainDirty, _, err := WorktreeDirty(ctx, root); err != nil || mainDirty {
		t.Fatalf("expected clean main worktree after committing squash merge, dirty=%v err=%v", mainDirty, err)
	}
}
