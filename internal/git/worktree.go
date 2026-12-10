package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode"
)

// ErrMergeTreeUnsupported is returned (wrapped) by InspectWorktreeMerge when the
// installed git predates `git merge-tree --write-tree` (git 2.38). All other
// fields of the returned WorktreeMergeStatus are still populated; only
// MergeConflicts is unknown.
var ErrMergeTreeUnsupported = errors.New("git merge-tree --write-tree requires git 2.38 or newer")

// ErrWorktreePartiallyCreated is returned (wrapped) by AddWorktree when git
// failed after registering the worktree, e.g. because a post-checkout hook
// failed. The returned WorktreeInfo describes the registered worktree.
var ErrWorktreePartiallyCreated = errors.New("worktree partially created")

// ErrWorktreeExists is returned (wrapped) by AddWorktree when the target path
// is already registered as a worktree.
var ErrWorktreeExists = errors.New("worktree already registered")

// ErrStagedChanges is returned by MergeWorktreeBranch when the target worktree
// has staged changes.
var ErrStagedChanges = errors.New("target worktree has staged changes; commit or unstage them before merging")

var (
	gitVersionPattern = regexp.MustCompile(`(\d+)\.(\d+)`)
	objectIDPattern   = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

const maxWorktreeSlugLen = 40

// WorktreeInfo describes a single entry returned by `git worktree list --porcelain`.
type WorktreeInfo struct {
	Path         string
	HEAD         string
	Branch       string
	Bare         bool
	Detached     bool
	Locked       bool
	LockedReason string
	Prunable     bool
	IsMain       bool
}

// WorktreeMergeStatus summarizes merge readiness for a worktree branch against
// its base ref.
type WorktreeMergeStatus struct {
	Branch         string
	BaseBranch     string
	Ahead          int
	Behind         int
	Dirty          bool
	ChangedFiles   int
	MergeConflicts bool
}

// SanitizeWorktreeSlug converts an arbitrary user title or prompt into a safe
// lowercase slug matching [a-z0-9][a-z0-9_-]* (max 40 chars, collapses runs of
// '-', trims leading/trailing '-' and '_', falls back to "lane").
func SanitizeWorktreeSlug(raw string) string {
	var b strings.Builder
	b.Grow(min(len(raw), maxWorktreeSlugLen))
	prevDash := false
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteByte(byte(r))
			prevDash = false
		case r >= 'A' && r <= 'Z':
			b.WriteByte(byte(r + ('a' - 'A')))
			prevDash = false
		case r == '_':
			b.WriteByte('_')
			prevDash = false
		default:
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-_")
	if len(slug) > maxWorktreeSlugLen {
		slug = strings.TrimRight(slug[:maxWorktreeSlugLen], "-_")
	}
	if slug == "" {
		return "lane"
	}
	return slug
}

// ListWorktrees returns all worktrees registered for the repository at root.
// It prefers NUL-delimited output (git 2.36+) so paths containing newlines stay
// intact, and falls back to line-based output on older git.
func ListWorktrees(ctx context.Context, root string) ([]WorktreeInfo, error) {
	out, err := runStdout(ctx, root, "worktree", "list", "--porcelain", "-z")
	if err == nil {
		return parseWorktreeListZ(out), nil
	}
	if ctx.Err() != nil || gitAtLeast(ctx, root, 2, 36) {
		return nil, err
	}
	out, err = runStdout(ctx, root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return parseWorktreeList(out), nil
}

// parseWorktreeListZ parses `git worktree list --porcelain -z`: every attribute
// is NUL-terminated and an empty field ends a stanza.
func parseWorktreeListZ(raw string) []WorktreeInfo {
	return parseWorktreeFields(strings.Split(raw, "\x00"))
}

// parseWorktreeList parses the line-based `git worktree list --porcelain`.
func parseWorktreeList(raw string) []WorktreeInfo {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return parseWorktreeFields(lines)
}

func parseWorktreeFields(lines []string) []WorktreeInfo {
	var list []WorktreeInfo
	var cur *WorktreeInfo
	flush := func() {
		if cur == nil || cur.Path == "" {
			cur = nil
			return
		}
		if len(list) == 0 {
			cur.IsMain = true
		}
		list = append(list, *cur)
		cur = nil
	}

	for _, line := range lines {
		if line == "" {
			flush()
			continue
		}
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			flush()
			cur = &WorktreeInfo{Path: filepath.Clean(filepath.FromSlash(path))}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "HEAD "):
			cur.HEAD = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		case line == "bare":
			cur.Bare = true
		case line == "detached":
			cur.Detached = true
		case line == "locked":
			cur.Locked = true
		case strings.HasPrefix(line, "locked "):
			cur.Locked = true
			cur.LockedReason = strings.TrimPrefix(line, "locked ")
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			cur.Prunable = true
		}
	}
	flush()
	return list
}

// AddWorktree creates a new linked worktree at targetPath for branch. If branch
// already exists locally it is checked out directly; otherwise a new branch is
// created from baseRef (defaulting to HEAD).
func AddWorktree(ctx context.Context, repoRoot, targetPath, branch, baseRef string) (WorktreeInfo, error) {
	if err := ValidateBranch(ctx, repoRoot, branch); err != nil {
		return WorktreeInfo{}, err
	}
	if strings.TrimSpace(targetPath) == "" {
		return WorktreeInfo{}, errors.New("worktree target path is empty")
	}
	cleanTarget := filepath.Clean(targetPath)
	if !filepath.IsAbs(cleanTarget) {
		cleanTarget = filepath.Join(repoRoot, cleanTarget)
	}
	if abs, err := filepath.Abs(cleanTarget); err == nil {
		cleanTarget = abs
	}

	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		baseRef = "HEAD"
	}
	if strings.HasPrefix(baseRef, "-") || strings.IndexFunc(baseRef, unicode.IsControl) >= 0 {
		return WorktreeInfo{}, errors.New("enter a valid base ref")
	}

	if err := os.MkdirAll(filepath.Dir(cleanTarget), 0o755); err != nil {
		return WorktreeInfo{}, fmt.Errorf("create worktree parent directory: %w", err)
	}

	before, err := ListWorktrees(ctx, repoRoot)
	if err != nil {
		return WorktreeInfo{}, err
	}
	for _, wt := range before {
		if samePath(wt.Path, cleanTarget) {
			return WorktreeInfo{}, fmt.Errorf("%w: %q is already registered (branch %q)", ErrWorktreeExists, wt.Path, wt.Branch)
		}
	}

	_, branchErr := Run(ctx, repoRoot, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if ctx.Err() != nil {
		return WorktreeInfo{}, ctx.Err()
	}

	if branchErr == nil {
		_, err = Run(ctx, repoRoot, "worktree", "add", "--", cleanTarget, branch)
	} else {
		base, resolveErr := resolveCommit(ctx, repoRoot, baseRef)
		if resolveErr != nil {
			return WorktreeInfo{}, resolveErr
		}
		_, err = Run(ctx, repoRoot, "worktree", "add", "-b", branch, "--", cleanTarget, base)
	}

	// Git can fail after it has already created the branch and registered the
	// worktree, e.g. when a post-checkout hook exits non-zero. Report what was
	// created so the caller can adopt it or clean it up instead of retrying
	// into an "already exists" error. The path was verified unregistered above,
	// and the entry must carry the requested branch, so a worktree owned by
	// another lane is never reported as ours.
	if worktrees, listErr := ListWorktrees(ctx, repoRoot); listErr == nil {
		for _, wt := range worktrees {
			if samePath(wt.Path, cleanTarget) {
				if err != nil {
					if wt.Branch != branch {
						return WorktreeInfo{}, err
					}
					return wt, fmt.Errorf("%w: worktree %q was registered (branch %q) but git reported an error: %w", ErrWorktreePartiallyCreated, wt.Path, wt.Branch, err)
				}
				return wt, nil
			}
		}
	}
	if err != nil {
		return WorktreeInfo{}, err
	}

	info := WorktreeInfo{
		Path:   canonicalPath(cleanTarget),
		Branch: branch,
	}
	if head, headErr := Run(ctx, cleanTarget, "rev-parse", "HEAD"); headErr == nil {
		info.HEAD = strings.TrimSpace(head)
	}
	return info, nil
}

// WorktreeDirty reports whether worktreePath has uncommitted or untracked
// changes according to `git status --porcelain -z`. changedCount is the number
// of status entries (a rename or copy counts once).
func WorktreeDirty(ctx context.Context, worktreePath string) (dirty bool, changedCount int, err error) {
	if strings.TrimSpace(worktreePath) == "" {
		return false, 0, errors.New("worktree path is empty")
	}
	out, err := runStdout(ctx, worktreePath, "--no-optional-locks", "status", "--porcelain", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return false, 0, err
	}
	count := countStatusEntries(out)
	return count > 0, count, nil
}

// countStatusEntries counts entries in `git status --porcelain -z` output.
// Renames and copies carry the original path as an extra NUL-terminated field.
func countStatusEntries(raw string) int {
	fields := strings.Split(raw, "\x00")
	count := 0
	for i := 0; i < len(fields); i++ {
		entry := fields[i]
		if entry == "" {
			continue
		}
		count++
		if len(entry) >= 2 && strings.ContainsAny(entry[:2], "RC") {
			i++
		}
	}
	return count
}

// RemoveWorktreeOptions separates forcing worktree removal (discarding
// uncommitted files via `git worktree remove --force`) from forcing branch
// deletion (`git branch -D` instead of safe `git branch -d`).
type RemoveWorktreeOptions struct {
	ForceWorktree     bool
	DeleteBranch      bool
	ForceDeleteBranch bool
}

// WorktreeBranchDeleteError indicates that the worktree itself was removed and
// pruned, but deleting its branch failed (for example, `git branch -d` refused
// to delete an unmerged branch).
type WorktreeBranchDeleteError struct {
	Branch string
	Err    error
}

func (e *WorktreeBranchDeleteError) Error() string {
	if e == nil {
		return ""
	}
	if e.Branch != "" {
		return fmt.Sprintf("worktree removed, but branch %q was kept: %v", e.Branch, e.Err)
	}
	return fmt.Sprintf("worktree removed, but branch deletion failed: %v", e.Err)
}

func (e *WorktreeBranchDeleteError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// RemoveWorktree removes a linked worktree and prunes stale worktree metadata.
// It refuses to remove the main worktree, and refuses dirty worktrees unless
// force is true. When deleteBranch is true and the worktree checked out a local
// branch, that branch is deleted (-d, or -D when force is true).
func RemoveWorktree(ctx context.Context, repoRoot, worktreePath string, force, deleteBranch bool) error {
	return RemoveWorktreeWithOptions(ctx, repoRoot, worktreePath, RemoveWorktreeOptions{
		ForceWorktree:     force,
		DeleteBranch:      deleteBranch,
		ForceDeleteBranch: force,
	})
}

// RemoveWorktreeWithOptions removes a linked worktree with independent force
// controls for uncommitted worktree files vs. unmerged branch deletion.
func RemoveWorktreeWithOptions(ctx context.Context, repoRoot, worktreePath string, opts RemoveWorktreeOptions) error {
	if strings.TrimSpace(worktreePath) == "" {
		return errors.New("worktree path is empty")
	}
	worktrees, err := ListWorktrees(ctx, repoRoot)
	if err != nil {
		return err
	}
	resolvedTarget := filepath.Clean(worktreePath)
	if !filepath.IsAbs(resolvedTarget) {
		resolvedTarget = filepath.Join(repoRoot, resolvedTarget)
	}
	var target *WorktreeInfo
	for i := range worktrees {
		if samePath(worktrees[i].Path, resolvedTarget) {
			target = &worktrees[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("worktree %q not found", worktreePath)
	}
	if target.IsMain {
		return fmt.Errorf("cannot remove main worktree %q", target.Path)
	}
	if !opts.ForceWorktree {
		if _, statErr := os.Stat(target.Path); statErr == nil {
			dirty, changed, dirtyErr := WorktreeDirty(ctx, target.Path)
			if dirtyErr != nil {
				return dirtyErr
			}
			if dirty {
				return fmt.Errorf("worktree %q has %d uncommitted change(s); commit or stash changes, or force removal", target.Path, changed)
			}
		}
	}

	// Force git's own last-moment cleanliness check to see untracked files even
	// when the user configured status.showUntrackedFiles=no.
	args := []string{"-c", "status.showUntrackedFiles=all", "worktree", "remove"}
	if opts.ForceWorktree {
		args = append(args, "--force")
	}
	args = append(args, "--", target.Path)
	if _, err := Run(ctx, repoRoot, args...); err != nil {
		return err
	}
	if _, err := Run(ctx, repoRoot, "worktree", "prune"); err != nil {
		return err
	}

	if opts.DeleteBranch && target.Branch != "" && !target.Detached {
		flag := "-d"
		if opts.ForceDeleteBranch {
			flag = "-D"
		}
		if _, err := Run(ctx, repoRoot, "branch", flag, "--", target.Branch); err != nil {
			return &WorktreeBranchDeleteError{Branch: target.Branch, Err: err}
		}
	}
	return nil
}

// InspectWorktreeMerge inspects dirty state in worktreePath, ahead/behind
// commit counts between baseRef (defaulting to HEAD) and branch, and performs a
// non-mutating conflict probe via `git merge-tree --write-tree`. On git older
// than 2.38 it returns the otherwise complete status together with an error
// wrapping ErrMergeTreeUnsupported.
func InspectWorktreeMerge(ctx context.Context, repoRoot, worktreePath, branch, baseRef string) (WorktreeMergeStatus, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" && strings.TrimSpace(worktreePath) != "" {
		if out, err := Run(ctx, worktreePath, "symbolic-ref", "--short", "HEAD"); err == nil {
			branch = strings.TrimSpace(out)
		}
	}
	branch, branchCommit, err := resolveLocalBranch(ctx, repoRoot, branch)
	if err != nil {
		return WorktreeMergeStatus{}, err
	}

	baseRef = strings.TrimSpace(baseRef)
	baseBranch := strings.TrimPrefix(baseRef, "refs/heads/")
	if baseRef == "" {
		baseRef = "HEAD"
		baseBranch = "HEAD"
		if out, err := Run(ctx, repoRoot, "symbolic-ref", "--short", "HEAD"); err == nil {
			if b := strings.TrimSpace(out); b != "" {
				baseBranch = b
			}
		}
	}
	if strings.HasPrefix(baseRef, "-") || strings.IndexFunc(baseRef, unicode.IsControl) >= 0 {
		return WorktreeMergeStatus{}, errors.New("enter a valid base ref")
	}

	status := WorktreeMergeStatus{
		Branch:     branch,
		BaseBranch: baseBranch,
	}

	if strings.TrimSpace(worktreePath) != "" {
		dirty, changed, err := WorktreeDirty(ctx, worktreePath)
		if err != nil {
			return WorktreeMergeStatus{}, err
		}
		status.Dirty = dirty
		status.ChangedFiles = changed
	}

	baseCommit, err := resolveCommit(ctx, repoRoot, baseRef)
	if err != nil {
		return WorktreeMergeStatus{}, err
	}

	counts, err := runStdout(ctx, repoRoot, "rev-list", "--left-right", "--count", baseCommit+"..."+branchCommit, "--")
	if err != nil {
		return WorktreeMergeStatus{}, err
	}
	fields := strings.Fields(counts)
	if len(fields) != 2 {
		return WorktreeMergeStatus{}, fmt.Errorf("unexpected rev-list count output: %q", strings.TrimSpace(counts))
	}
	behind, err := strconv.Atoi(fields[0])
	if err != nil {
		return WorktreeMergeStatus{}, fmt.Errorf("parse behind count: %w", err)
	}
	ahead, err := strconv.Atoi(fields[1])
	if err != nil {
		return WorktreeMergeStatus{}, fmt.Errorf("parse ahead count: %w", err)
	}
	status.Behind = behind
	status.Ahead = ahead

	conflicts, err := probeMergeTreeConflicts(ctx, repoRoot, baseCommit, branchCommit)
	if errors.Is(err, ErrMergeTreeUnsupported) {
		return status, err
	}
	if err != nil {
		return WorktreeMergeStatus{}, err
	}
	status.MergeConflicts = conflicts
	return status, nil
}

// probeMergeTreeConflicts decides by exit status and output shape rather than
// by error text: `merge-tree --write-tree` exits 1 and still prints the
// resulting tree OID on its first stdout line when the merge has conflicts,
// while bad refs, unrelated histories and usage errors print no tree OID.
func probeMergeTreeConflicts(ctx context.Context, repoRoot, baseRef, branch string) (bool, error) {
	out, err := runStdout(ctx, repoRoot, "merge-tree", "--write-tree", "--name-only", "--no-messages", baseRef, branch)
	if err == nil {
		return false, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		first, _, _ := strings.Cut(out, "\n")
		if objectIDPattern.MatchString(strings.TrimSpace(first)) {
			return true, nil
		}
	}
	if !gitAtLeast(ctx, repoRoot, 2, 38) {
		return false, fmt.Errorf("%w (%v)", ErrMergeTreeUnsupported, err)
	}
	return false, err
}

// MergeWorktreeBranch merges the local branch into the current HEAD of
// repoRoot using either `git merge --squash` or `git merge --no-edit`. branch
// must name an existing local branch (short name or refs/heads/<name>); tags,
// remote refs and other revisions are rejected, and a same-named tag cannot be
// picked up by mistake.
//
// The merge is refused while repoRoot has staged changes, so that
// AbortWorktreeMerge can always roll the index back to HEAD without losing work
// staged beforehand. Unstaged edits to files the merge does not touch are kept.
//
// On a conflict git leaves repoRoot mid-merge (for squash merges there is no
// MERGE_HEAD, only SQUASH_MSG and unmerged index entries). Callers should
// resolve it or call AbortWorktreeMerge, which handles both modes.
func MergeWorktreeBranch(ctx context.Context, repoRoot, branch string, squash bool) (string, error) {
	branch, _, err := resolveLocalBranch(ctx, repoRoot, branch)
	if err != nil {
		return "", err
	}
	if staged, err := hasStagedChanges(ctx, repoRoot); err != nil {
		return "", err
	} else if staged {
		return "", ErrStagedChanges
	}
	ref := "refs/heads/" + branch
	args := []string{"merge", "--no-edit", "--", ref}
	if squash {
		args = []string{"merge", "--squash", "--", ref}
	}
	out, err := Run(ctx, repoRoot, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// hasStagedChanges reports whether the index of repoRoot differs from HEAD.
func hasStagedChanges(ctx context.Context, repoRoot string) (bool, error) {
	_, err := runStdout(ctx, repoRoot, "diff", "--cached", "--quiet", "--ignore-submodules=none", "HEAD", "--")
	if err == nil {
		return false, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && ctx.Err() == nil {
		return true, nil
	}
	return false, err
}

// WorktreeMergeInProgress reports whether repoRoot has an unfinished regular
// merge (MERGE_HEAD) or squash merge (SQUASH_MSG) that AbortWorktreeMerge can
// undo. A squash merge counts as in progress until it is committed.
func WorktreeMergeInProgress(ctx context.Context, repoRoot string) bool {
	return MergeInProgress(ctx, repoRoot) || squashInProgress(ctx, repoRoot)
}

// AbortWorktreeMerge undoes a merge started by MergeWorktreeBranch. A regular
// merge is aborted with `git merge --abort`. A squash merge has no MERGE_HEAD,
// so it is rolled back with `git reset --merge`, which restores files the
// merge touched (including conflicted ones) to HEAD while keeping unrelated
// local modifications. MergeWorktreeBranch refuses to start with staged
// changes, so none predate the merge; anything staged after the squash merge
// started is reset too. A squash state left by some other tool is rolled back
// the same way.
func AbortWorktreeMerge(ctx context.Context, repoRoot string) error {
	if MergeInProgress(ctx, repoRoot) {
		return AbortMerge(ctx, repoRoot)
	}
	if !squashInProgress(ctx, repoRoot) {
		return errors.New("no merge in progress")
	}
	if _, err := Run(ctx, repoRoot, "reset", "--merge"); err != nil {
		return err
	}
	if path, err := gitPath(ctx, repoRoot, "SQUASH_MSG"); err == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func squashInProgress(ctx context.Context, repoRoot string) bool {
	path, err := gitPath(ctx, repoRoot, "SQUASH_MSG")
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

func gitPath(ctx context.Context, repoRoot, name string) (string, error) {
	out, err := runStdout(ctx, repoRoot, "rev-parse", "--git-path", name)
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(out)
	if !filepath.IsAbs(path) {
		path = filepath.Join(repoRoot, path)
	}
	return path, nil
}

// resolveLocalBranch accepts a short branch name or refs/heads/<name>, checks
// that it is a valid branch name and that the local branch exists, and returns
// the short name and its commit OID. Any other ref (tags, remotes, revisions)
// is rejected.
func resolveLocalBranch(ctx context.Context, repoRoot, branch string) (string, string, error) {
	name := strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	if strings.HasPrefix(name, "refs/") {
		return "", "", fmt.Errorf("%q is not a local branch", branch)
	}
	if err := ValidateBranch(ctx, repoRoot, name); err != nil {
		return "", "", err
	}
	out, err := runStdout(ctx, repoRoot, "rev-parse", "--verify", "--quiet", "--end-of-options", "refs/heads/"+name+"^{commit}")
	if err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return "", "", fmt.Errorf("local branch %q not found", name)
	}
	oid := strings.TrimSpace(out)
	if !objectIDPattern.MatchString(oid) {
		return "", "", fmt.Errorf("unexpected rev-parse output for %q: %q", name, oid)
	}
	return name, oid, nil
}

// resolveCommit resolves ref to a commit OID. A short name that matches a
// local branch is resolved as that branch, because git's own lookup order
// would otherwise prefer a tag with the same name.
func resolveCommit(ctx context.Context, repoRoot, ref string) (string, error) {
	if ref != "HEAD" && !strings.HasPrefix(ref, "refs/") {
		if out, err := runStdout(ctx, repoRoot, "rev-parse", "--verify", "--quiet", "--end-of-options", "refs/heads/"+ref+"^{commit}"); err == nil {
			return strings.TrimSpace(out), nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	out, err := runStdout(ctx, repoRoot, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(out)
	if !objectIDPattern.MatchString(oid) {
		return "", fmt.Errorf("unexpected rev-parse output for %q: %q", ref, oid)
	}
	return oid, nil
}

func canonicalPath(p string) string {
	p = filepath.Clean(filepath.FromSlash(p))
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	parent := filepath.Dir(p)
	if parent != p {
		if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Clean(filepath.Join(resolvedParent, filepath.Base(p)))
		}
	}
	return p
}

func samePath(a, b string) bool {
	ca, cb := canonicalPath(a), canonicalPath(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// runStdout runs git like Run but returns only stdout, so warnings git writes
// to stderr cannot corrupt machine-readable output. Even on failure the stdout
// produced so far is returned, and stderr is folded into the error message.
func runStdout(ctx context.Context, dir string, args ...string) (string, error) {
	prefix := []string{"--literal-pathspecs", "-c", "core.fsmonitor=false", "-c", "core.pager=cat", "-C", dir}
	cmd := gitCommand(ctx, append(prefix, args...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("git: %s (%w)", strings.TrimSpace(stderr.String()), err)
	}
	return string(out), nil
}

// gitAtLeast reports whether the git used for dir is at least major.minor. An
// unreadable version is treated as new enough so callers surface the original
// error instead of a misleading compatibility message.
func gitAtLeast(ctx context.Context, dir string, major, minor int) bool {
	out, err := Run(ctx, dir, "version")
	if err != nil {
		return true
	}
	return versionAtLeast(out, major, minor)
}

func versionAtLeast(version string, major, minor int) bool {
	m := gitVersionPattern.FindStringSubmatch(version)
	if m == nil {
		return true
	}
	gotMajor, _ := strconv.Atoi(m[1])
	gotMinor, _ := strconv.Atoi(m[2])
	return gotMajor > major || gotMajor == major && gotMinor >= minor
}
