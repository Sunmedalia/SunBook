package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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

func TestParseWorktreeListZKeepsNewlinesInPaths(t *testing.T) {
	raw := strings.Join([]string{
		"worktree /repo/main",
		"HEAD 1111111111111111111111111111111111111111",
		"branch refs/heads/main",
		"",
		"worktree /repo/odd\nname",
		"HEAD 2222222222222222222222222222222222222222",
		"branch refs/heads/feat/odd",
		"locked reason with\nnewline",
		"prunable",
		"",
	}, "\x00")
	list := parseWorktreeListZ(raw)
	if len(list) != 2 {
		t.Fatalf("got %d worktrees, want 2: %+v", len(list), list)
	}
	if !list[0].IsMain || list[0].Branch != "main" {
		t.Fatalf("unexpected main entry: %+v", list[0])
	}
	odd := list[1]
	if odd.IsMain || odd.Path != filepath.Clean(filepath.FromSlash("/repo/odd\nname")) || odd.Branch != "feat/odd" ||
		!odd.Locked || odd.LockedReason != "reason with\nnewline" || !odd.Prunable {
		t.Fatalf("unexpected odd entry: %+v", odd)
	}
}

func TestCountStatusEntries(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{"", 0},
		{" M a.txt\x00", 1},
		{"R  new.txt\x00old.txt\x00?? b.txt\x00", 2},
		{" C copy.txt\x00src.txt\x00A  line\nbreak.txt\x00", 2},
		{"UU conflict.txt\x00?? R.txt\x00", 2},
	}
	for _, c := range cases {
		if got := countStatusEntries(c.raw); got != c.want {
			t.Errorf("countStatusEntries(%q) = %d, want %d", c.raw, got, c.want)
		}
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		version      string
		major, minor int
		want         bool
	}{
		{"git version 2.50.1 (Apple Git-155)", 2, 38, true},
		{"git version 2.38.0", 2, 38, true},
		{"git version 2.37.9", 2, 38, false},
		{"git version 2.36.0.windows.1", 2, 36, true},
		{"git version 1.9.5", 2, 36, false},
		{"git version 3.0.0", 2, 38, true},
		{"garbage", 2, 38, true},
	}
	for _, c := range cases {
		if got := versionAtLeast(c.version, c.major, c.minor); got != c.want {
			t.Errorf("versionAtLeast(%q, %d, %d) = %v, want %v", c.version, c.major, c.minor, got, c.want)
		}
	}
}

func TestWorktreeNewlinePathAndRenameCounting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("newlines are not valid in Windows paths")
	}
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "content that is long enough to be detected as a rename\n")
	if err := StageAll(ctx, root); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, root, "base"); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(t.TempDir(), "odd\nlane")
	wt, err := AddWorktree(ctx, root, target, "feat/odd", "main")
	if err != nil {
		t.Fatal(err)
	}
	if !samePath(wt.Path, target) || wt.Branch != "feat/odd" {
		t.Fatalf("unexpected worktree info for newline path: %+v", wt)
	}
	list, err := ListWorktrees(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || !samePath(list[1].Path, target) {
		t.Fatalf("newline path not listed intact: %+v", list)
	}

	mustRun(t, ctx, wt.Path, "mv", "a.txt", "b.txt")
	dirty, changed, err := WorktreeDirty(ctx, wt.Path)
	if err != nil || !dirty || changed != 1 {
		t.Fatalf("rename should count once: dirty=%v changed=%d err=%v", dirty, changed, err)
	}

	if err := RemoveWorktree(ctx, root, target, true, true); err != nil {
		t.Fatal(err)
	}
	if list, err := ListWorktrees(ctx, root); err != nil || len(list) != 1 {
		t.Fatalf("worktree not removed: %+v %v", list, err)
	}
}

func TestInspectWorktreeMergeRejectsUnknownRefs(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "a\n")
	if err := StageAll(ctx, root); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, root, "base"); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectWorktreeMerge(ctx, root, "", "does-not-exist", "main"); err == nil {
		t.Fatal("expected error for unknown branch")
	}
	if _, err := probeMergeTreeConflicts(ctx, root, "main", "does-not-exist"); err == nil {
		t.Fatal("merge-tree probe must report an unknown ref as an error, not as a clean merge or conflict")
	} else if gitAtLeast(ctx, root, 2, 38) && errors.Is(err, ErrMergeTreeUnsupported) {
		t.Fatalf("modern git must not be reported as unsupported: %v", err)
	}
}

// commitAll stages everything in dir and commits it with message.
func commitAll(t *testing.T, dir, message string) {
	t.Helper()
	ctx := context.Background()
	if err := StageAll(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, dir, message); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveWorktreeKeepsUntrackedFilesWhenStatusHidesThem(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "a\n")
	commitAll(t, root, "base")
	mustRun(t, ctx, root, "config", "status.showUntrackedFiles", "no")

	wt, err := AddWorktree(ctx, root, filepath.Join(t.TempDir(), "lane"), "lane", "main")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt.Path, "only-copy.txt", "precious\n")
	dirty, changed, err := WorktreeDirty(ctx, wt.Path)
	if err != nil || !dirty || changed != 1 {
		t.Fatalf("untracked file must be dirty despite config: dirty=%v changed=%d err=%v", dirty, changed, err)
	}
	if err := RemoveWorktree(ctx, root, wt.Path, false, false); err == nil {
		t.Fatal("non-force removal deleted a worktree with untracked files")
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "only-copy.txt")); err != nil {
		t.Fatalf("untracked file lost: %v", err)
	}
	// git's own check inside `worktree remove` must also refuse, so a stale
	// cleanliness decision on our side can never delete the file.
	if _, err := Run(ctx, root, "-c", "status.showUntrackedFiles=all", "worktree", "remove", "--", wt.Path); err == nil {
		t.Fatal("git worktree remove ignored untracked files")
	}
}

func TestMergeAndInspectPreferLocalBranchOverSameNamedTag(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "a\n")
	commitAll(t, root, "base")

	wt, err := AddWorktree(ctx, root, filepath.Join(t.TempDir(), "lane"), "lane", "main")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt.Path, "from-branch.txt", "branch\n")
	commitAll(t, wt.Path, "branch work")

	// A tag named like the branch, pointing at a different commit.
	mustRun(t, ctx, root, "checkout", "-q", "-b", "tagsrc")
	writeFile(t, root, "from-tag.txt", "tag\n")
	commitAll(t, root, "tag work")
	mustRun(t, ctx, root, "tag", "lane")
	mustRun(t, ctx, root, "checkout", "-q", "main")
	// Also a tag named like the base branch.
	mustRun(t, ctx, root, "tag", "main", "tagsrc")

	st, err := InspectWorktreeMerge(ctx, root, wt.Path, "lane", "main")
	if err != nil {
		t.Fatalf("inspect with ambiguous names failed: %v", err)
	}
	if st.Ahead != 1 || st.Behind != 0 || st.MergeConflicts {
		t.Fatalf("inspect used the tags instead of the branches: %+v", st)
	}

	for _, squash := range []bool{false, true} {
		before := mustRun(t, ctx, root, "rev-parse", "HEAD")
		if _, err := MergeWorktreeBranch(ctx, root, "lane", squash); err != nil {
			t.Fatalf("merge squash=%v: %v", squash, err)
		}
		if _, err := os.Stat(filepath.Join(root, "from-tag.txt")); err == nil {
			t.Fatalf("merge squash=%v merged the tag instead of the branch", squash)
		}
		if _, err := os.Stat(filepath.Join(root, "from-branch.txt")); err != nil {
			t.Fatalf("merge squash=%v did not merge the branch: %v", squash, err)
		}
		if !squash {
			if msg := mustRun(t, ctx, root, "log", "-1", "--format=%s"); strings.Contains(msg, "tag") {
				t.Fatalf("unexpected merge subject %q", msg)
			}
			mustRun(t, ctx, root, "reset", "-q", "--hard", before)
		}
	}
	if _, err := MergeWorktreeBranch(ctx, root, "no-such-branch", false); err == nil {
		t.Fatal("expected error for missing local branch")
	}
}

func TestAbortWorktreeMergeRecoversSquashConflict(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "shared.txt", "base\n")
	writeFile(t, root, "local.txt", "base\n")
	commitAll(t, root, "base")

	wt, err := AddWorktree(ctx, root, filepath.Join(t.TempDir(), "lane"), "lane", "main")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt.Path, "shared.txt", "lane\n")
	commitAll(t, wt.Path, "lane edit")
	writeFile(t, root, "shared.txt", "main\n")
	commitAll(t, root, "main edit")
	head := mustRun(t, ctx, root, "rev-parse", "HEAD")

	// Unrelated, unstaged local work in the target must survive the abort.
	writeFile(t, root, "local.txt", "wip\n")

	for _, squash := range []bool{true, false} {
		if _, err := MergeWorktreeBranch(ctx, root, "lane", squash); err == nil {
			t.Fatalf("squash=%v: expected a conflict", squash)
		}
		if !WorktreeMergeInProgress(ctx, root) {
			t.Fatalf("squash=%v: merge should be reported in progress", squash)
		}
		if err := AbortWorktreeMerge(ctx, root); err != nil {
			t.Fatalf("squash=%v: abort failed: %v", squash, err)
		}
		if WorktreeMergeInProgress(ctx, root) {
			t.Fatalf("squash=%v: merge still in progress after abort", squash)
		}
		if got := mustRun(t, ctx, root, "rev-parse", "HEAD"); got != head {
			t.Fatalf("squash=%v: HEAD moved: %s", squash, got)
		}
		if b, _ := os.ReadFile(filepath.Join(root, "shared.txt")); string(b) != "main\n" {
			t.Fatalf("squash=%v: conflicted file not restored: %q", squash, b)
		}
		if b, _ := os.ReadFile(filepath.Join(root, "local.txt")); string(b) != "wip\n" {
			t.Fatalf("squash=%v: local work lost: %q", squash, b)
		}
		if got := mustRun(t, ctx, root, "status", "--porcelain"); got != "M local.txt" {
			t.Fatalf("squash=%v: unexpected status after abort: %q", squash, got)
		}
	}
	if err := AbortWorktreeMerge(ctx, root); err == nil {
		t.Fatal("expected error when no merge is in progress")
	}
}

func TestAddWorktreeReportsRegisteredWorktreeWhenHookFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hooks are not portable to Windows")
	}
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "a\n")
	commitAll(t, root, "base")
	hooks := t.TempDir()
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, ctx, root, "config", "core.hooksPath", hooks)

	target := filepath.Join(t.TempDir(), "lane")
	wt, err := AddWorktree(ctx, root, target, "lane", "main")
	if !errors.Is(err, ErrWorktreePartiallyCreated) {
		t.Fatalf("expected ErrWorktreePartiallyCreated, got %v", err)
	}
	if !samePath(wt.Path, target) || wt.Branch != "lane" {
		t.Fatalf("partial result must describe the registered worktree: %+v", wt)
	}
	mustRun(t, ctx, root, "config", "core.hooksPath", "/dev/null")
	if err := RemoveWorktree(ctx, root, wt.Path, true, true); err != nil {
		t.Fatalf("caller should be able to clean up the partial worktree: %v", err)
	}
}

func TestAddWorktreeKeepsTrailingSpaceInPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows strips trailing spaces from path names")
	}
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "a\n")
	commitAll(t, root, "base")
	target := filepath.Join(t.TempDir(), "lane ")
	wt, err := AddWorktree(ctx, root, target, "lane", "main")
	if err != nil {
		t.Fatal(err)
	}
	if !samePath(wt.Path, target) {
		t.Fatalf("path changed: got %q want %q", wt.Path, target)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("worktree not created at the requested path: %v", err)
	}
	if err := RemoveWorktree(ctx, root, target, false, false); err != nil {
		t.Fatalf("lookup by the original path failed: %v", err)
	}
	if _, err := AddWorktree(ctx, root, "   ", "other", "main"); err == nil {
		t.Fatal("blank path must be rejected")
	}
}

func TestMergeWorktreeBranchRefusesStagedTargetSoAbortCannotLoseIt(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "a\n")
	commitAll(t, root, "base")
	wt, err := AddWorktree(ctx, root, filepath.Join(t.TempDir(), "lane"), "lane", "main")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt.Path, "lane.txt", "lane\n")
	commitAll(t, wt.Path, "lane work")

	// The lane is a fast-forward of main, which git would happily squash on
	// top of staged work; `reset --merge` on abort would then delete it.
	writeFile(t, root, "wip.txt", "staged before merge\n")
	if err := Stage(ctx, root, "wip.txt"); err != nil {
		t.Fatal(err)
	}
	for _, squash := range []bool{true, false} {
		if _, err := MergeWorktreeBranch(ctx, root, "lane", squash); !errors.Is(err, ErrStagedChanges) {
			t.Fatalf("squash=%v: expected ErrStagedChanges, got %v", squash, err)
		}
		if WorktreeMergeInProgress(ctx, root) {
			t.Fatalf("squash=%v: refused merge must not leave merge state", squash)
		}
	}
	if b, err := os.ReadFile(filepath.Join(root, "wip.txt")); err != nil || string(b) != "staged before merge\n" {
		t.Fatalf("staged file changed: %q %v", b, err)
	}

	// Once the target is clean, a fast-forward squash can be aborted without
	// touching unstaged edits.
	mustRun(t, ctx, root, "reset", "-q", "--", "wip.txt")
	if _, err := MergeWorktreeBranch(ctx, root, "lane", true); err != nil {
		t.Fatal(err)
	}
	if err := AbortWorktreeMerge(ctx, root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "lane.txt")); err == nil {
		t.Fatal("aborted squash left lane.txt behind")
	}
	if b, err := os.ReadFile(filepath.Join(root, "wip.txt")); err != nil || string(b) != "staged before merge\n" {
		t.Fatalf("untracked file lost on abort: %q %v", b, err)
	}
}

func TestAddWorktreeDoesNotClaimAnotherLanesWorktree(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "a\n")
	commitAll(t, root, "base")
	target := filepath.Join(t.TempDir(), "lane")
	if _, err := AddWorktree(ctx, root, target, "first-lane", "main"); err != nil {
		t.Fatal(err)
	}
	wt, err := AddWorktree(ctx, root, target, "second-lane", "main")
	if err == nil || errors.Is(err, ErrWorktreePartiallyCreated) || !errors.Is(err, ErrWorktreeExists) {
		t.Fatalf("expected ErrWorktreeExists, got %v", err)
	}
	if wt != (WorktreeInfo{}) {
		t.Fatalf("must not return another lane's worktree: %+v", wt)
	}
	if _, err := Run(ctx, root, "rev-parse", "--verify", "--quiet", "refs/heads/second-lane"); err == nil {
		t.Fatal("rejected request must not create its branch")
	}
	list, err := ListWorktrees(ctx, root)
	if err != nil || len(list) != 2 || list[1].Branch != "first-lane" {
		t.Fatalf("first lane disturbed: %+v %v", list, err)
	}
}

func TestLaneMustBeExistingLocalBranch(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "a\n")
	commitAll(t, root, "base")
	mustRun(t, ctx, root, "checkout", "-q", "-b", "tagsrc")
	writeFile(t, root, "from-tag.txt", "tag\n")
	commitAll(t, root, "tag work")
	mustRun(t, ctx, root, "tag", "only-tag")
	mustRun(t, ctx, root, "checkout", "-q", "main")
	mustRun(t, ctx, root, "branch", "-q", "-D", "tagsrc")
	mustRun(t, ctx, root, "branch", "-q", "lane")
	head := mustRun(t, ctx, root, "rev-parse", "HEAD")

	for _, lane := range []string{"refs/tags/only-tag", "only-tag", "refs/remotes/origin/main", "HEAD~0", "@{-1}", "lane^{commit}"} {
		if _, err := InspectWorktreeMerge(ctx, root, "", lane, "main"); err == nil {
			t.Errorf("InspectWorktreeMerge accepted non-branch lane %q", lane)
		}
		for _, squash := range []bool{false, true} {
			if _, err := MergeWorktreeBranch(ctx, root, lane, squash); err == nil {
				t.Errorf("MergeWorktreeBranch(squash=%v) accepted non-branch lane %q", squash, lane)
			}
		}
	}
	if got := mustRun(t, ctx, root, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD moved to %s", got)
	}
	if _, err := os.Stat(filepath.Join(root, "from-tag.txt")); err == nil {
		t.Fatal("tag content merged")
	}

	// Full local refs and tag bases stay supported.
	st, err := InspectWorktreeMerge(ctx, root, "", "refs/heads/lane", "refs/tags/only-tag")
	if err != nil || st.Branch != "lane" || st.Behind != 1 || st.Ahead != 0 {
		t.Fatalf("refs/heads lane with tag base: %+v %v", st, err)
	}
	if _, err := MergeWorktreeBranch(ctx, root, "refs/heads/lane", false); err != nil {
		t.Fatalf("refs/heads lane must merge: %v", err)
	}
}

func TestRemoveWorktreeWithOptionsForceWorktreeKeepsUnmergedBranch(t *testing.T) {
	ctx, root := repository(t)
	writeFile(t, root, "a.txt", "base\n")
	commitAll(t, root, "base")

	target := filepath.Join(t.TempDir(), "wt-unmerged")
	wt, err := AddWorktree(ctx, root, target, "feat/unmerged-commit", "main")
	if err != nil {
		t.Fatalf("AddWorktree: %v", err)
	}
	// Make a unique unmerged commit AND an uncommitted dirty file in the worktree.
	writeFile(t, wt.Path, "unique.txt", "unmerged commit content\n")
	commitAll(t, wt.Path, "unique unmerged commit")
	writeFile(t, wt.Path, "dirty.tmp", "uncommitted work\n")

	// Force-removing the dirty worktree with ForceDeleteBranch=false must remove the
	// worktree directory, return *WorktreeBranchDeleteError, and KEEP the unmerged branch.
	err = RemoveWorktreeWithOptions(ctx, root, wt.Path, RemoveWorktreeOptions{
		ForceWorktree:     true,
		DeleteBranch:      true,
		ForceDeleteBranch: false,
	})
	var branchErr *WorktreeBranchDeleteError
	if !errors.As(err, &branchErr) {
		t.Fatalf("expected *WorktreeBranchDeleteError, got %v", err)
	}
	if branchErr.Branch != "feat/unmerged-commit" {
		t.Fatalf("expected branch feat/unmerged-commit in error, got %q", branchErr.Branch)
	}
	if _, statErr := os.Stat(wt.Path); !os.IsNotExist(statErr) {
		t.Fatalf("expected worktree directory to be removed, statErr=%v", statErr)
	}
	branches := mustRun(t, ctx, root, "branch", "--list", "feat/unmerged-commit")
	if !strings.Contains(branches, "feat/unmerged-commit") {
		t.Fatalf("expected unmerged branch to be preserved, git branch output=%q", branches)
	}

	// Explicit ForceDeleteBranch=true on another dirty unmerged worktree deletes the branch.
	target2 := filepath.Join(t.TempDir(), "wt-force-branch")
	wt2, err := AddWorktree(ctx, root, target2, "feat/force-del", "main")
	if err != nil {
		t.Fatalf("AddWorktree 2: %v", err)
	}
	writeFile(t, wt2.Path, "unique2.txt", "unmerged\n")
	commitAll(t, wt2.Path, "unmerged 2")
	writeFile(t, wt2.Path, "dirty2.tmp", "dirty\n")
	if err := RemoveWorktreeWithOptions(ctx, root, wt2.Path, RemoveWorktreeOptions{
		ForceWorktree:     true,
		DeleteBranch:      true,
		ForceDeleteBranch: true,
	}); err != nil {
		t.Fatalf("expected ForceDeleteBranch=true to delete unmerged branch, got %v", err)
	}
	if got := mustRun(t, ctx, root, "branch", "--list", "feat/force-del"); strings.TrimSpace(got) != "" {
		t.Fatalf("expected branch feat/force-del to be deleted, got %q", got)
	}
}
