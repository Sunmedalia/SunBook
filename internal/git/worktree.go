package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode"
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
func ListWorktrees(ctx context.Context, root string) ([]WorktreeInfo, error) {
	out, err := Run(ctx, root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return parseWorktreeList(out), nil
}

func parseWorktreeList(raw string) []WorktreeInfo {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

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
		line = strings.TrimSuffix(line, "\r")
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
	targetPath = strings.TrimSpace(targetPath)
	if targetPath == "" {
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

	_, branchErr := Run(ctx, repoRoot, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if ctx.Err() != nil {
		return WorktreeInfo{}, ctx.Err()
	}

	var err error
	if branchErr == nil {
		_, err = Run(ctx, repoRoot, "worktree", "add", "--", cleanTarget, branch)
	} else {
		_, err = Run(ctx, repoRoot, "worktree", "add", "-b", branch, "--", cleanTarget, baseRef)
	}
	if err != nil {
		return WorktreeInfo{}, err
	}

	if worktrees, listErr := ListWorktrees(ctx, repoRoot); listErr == nil {
		for _, wt := range worktrees {
			if samePath(wt.Path, cleanTarget) {
				return wt, nil
			}
		}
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
// changes according to `git status --porcelain`.
func WorktreeDirty(ctx context.Context, worktreePath string) (dirty bool, changedCount int, err error) {
	if strings.TrimSpace(worktreePath) == "" {
		return false, 0, errors.New("worktree path is empty")
	}
	out, err := Run(ctx, worktreePath, "--no-optional-locks", "status", "--porcelain")
	if err != nil {
		return false, 0, err
	}
	count := 0
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.TrimRight(line, "\r") != "" {
			count++
		}
	}
	return count > 0, count, nil
}

// RemoveWorktree removes a linked worktree and prunes stale worktree metadata.
// It refuses to remove the main worktree, and refuses dirty worktrees unless
// force is true. When deleteBranch is true and the worktree checked out a local
// branch, that branch is deleted (-d, or -D when force is true).
func RemoveWorktree(ctx context.Context, repoRoot, worktreePath string, force, deleteBranch bool) error {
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
	if !force {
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

	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--", target.Path)
	if _, err := Run(ctx, repoRoot, args...); err != nil {
		return err
	}
	if _, err := Run(ctx, repoRoot, "worktree", "prune"); err != nil {
		return err
	}

	if deleteBranch && target.Branch != "" && !target.Detached {
		flag := "-d"
		if force {
			flag = "-D"
		}
		if _, err := Run(ctx, repoRoot, "branch", flag, "--", target.Branch); err != nil {
			return err
		}
	}
	return nil
}

// InspectWorktreeMerge inspects dirty state in worktreePath, ahead/behind
// commit counts between baseRef (defaulting to HEAD) and branch, and performs a
// non-mutating conflict probe via `git merge-tree --write-tree` when supported.
func InspectWorktreeMerge(ctx context.Context, repoRoot, worktreePath, branch, baseRef string) (WorktreeMergeStatus, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" && strings.TrimSpace(worktreePath) != "" {
		if out, err := Run(ctx, worktreePath, "symbolic-ref", "--short", "HEAD"); err == nil {
			branch = strings.TrimSpace(out)
		}
	}
	if branch == "" || strings.HasPrefix(branch, "-") || strings.IndexFunc(branch, unicode.IsControl) >= 0 {
		return WorktreeMergeStatus{}, errors.New("enter a valid branch name")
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
		Branch:     strings.TrimPrefix(branch, "refs/heads/"),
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

	counts, err := Run(ctx, repoRoot, "rev-list", "--left-right", "--count", baseRef+"..."+branch, "--")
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

	conflicts, err := probeMergeTreeConflicts(ctx, repoRoot, baseRef, branch)
	if err != nil {
		return WorktreeMergeStatus{}, err
	}
	status.MergeConflicts = conflicts
	return status, nil
}

func probeMergeTreeConflicts(ctx context.Context, repoRoot, baseRef, branch string) (bool, error) {
	_, err := Run(ctx, repoRoot, "merge-tree", "--write-tree", baseRef, branch)
	if err == nil {
		return false, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return isMergeTreeConflictErr(err), nil
}

func isMergeTreeConflictErr(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return false
	}
	msg := strings.ToLower(strings.TrimPrefix(err.Error(), "git: "))
	if strings.HasPrefix(msg, "usage:") ||
		strings.HasPrefix(msg, "error: unknown option") ||
		strings.HasPrefix(msg, "fatal:") ||
		strings.HasPrefix(msg, "merge-tree:") {
		return false
	}
	return true
}

// MergeWorktreeBranch merges branch into the current HEAD of repoRoot using
// either `git merge --squash` or `git merge --no-edit`.
func MergeWorktreeBranch(ctx context.Context, repoRoot, branch string, squash bool) (string, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" || strings.HasPrefix(branch, "-") || strings.IndexFunc(branch, unicode.IsControl) >= 0 {
		return "", errors.New("enter a valid branch name")
	}
	args := []string{"merge", "--no-edit", "--", branch}
	if squash {
		args = []string{"merge", "--squash", "--", branch}
	}
	out, err := Run(ctx, repoRoot, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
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
