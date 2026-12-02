package git

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// Hunk is one unified-diff hunk for a single repository-relative path.
type Hunk struct {
	Path     string
	OldStart int
	OldCount int
	NewStart int
	NewCount int
	Header   string
	Lines    []string
}

// StashEntry represents one entry in `git stash list`.
type StashEntry struct {
	Ref     string
	Message string
}

var hunkRangeRE = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// ParseHunks extracts unified diff hunks for path from raw `git diff` output.
func ParseHunks(path, patch string) []Hunk {
	if strings.TrimSpace(patch) == "" {
		return nil
	}
	var hunks []Hunk
	var current *Hunk
	flush := func() {
		if current != nil && len(current.Lines) > 0 {
			hunks = append(hunks, *current)
		}
		current = nil
	}
	for _, line := range strings.Split(patch, "\n") {
		if m := hunkRangeRE.FindStringSubmatch(line); m != nil {
			flush()
			oldStart, _ := strconv.Atoi(m[1])
			oldCount := 1
			if m[2] != "" {
				oldCount, _ = strconv.Atoi(m[2])
			}
			newStart, _ := strconv.Atoi(m[3])
			newCount := 1
			if m[4] != "" {
				newCount, _ = strconv.Atoi(m[4])
			}
			current = &Hunk{
				Path:     path,
				OldStart: oldStart,
				OldCount: oldCount,
				NewStart: newStart,
				NewCount: newCount,
				Header:   line,
			}
			continue
		}
		if current == nil {
			continue
		}
		if line == "" {
			continue
		}
		switch line[0] {
		case ' ', '+', '-', '\\':
			current.Lines = append(current.Lines, line)
		default:
			flush()
		}
	}
	flush()
	return hunks
}

// FormatHunkPatch wraps a single Hunk into a standalone git-apply patch.
func FormatHunkPatch(h Hunk) string {
	var b strings.Builder
	b.WriteString("diff --git a/")
	b.WriteString(h.Path)
	b.WriteString(" b/")
	b.WriteString(h.Path)
	b.WriteString("\n--- a/")
	b.WriteString(h.Path)
	b.WriteString("\n+++ b/")
	b.WriteString(h.Path)
	b.WriteByte('\n')
	b.WriteString(h.Header)
	b.WriteByte('\n')
	for _, l := range h.Lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String()
}

func runWithInput(ctx context.Context, dir, stdin string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--literal-pathspecs", "-C", dir}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// FileHunks returns the current worktree (staged=false) or index (staged=true)
// diff hunks for a tracked file path.
func FileHunks(ctx context.Context, root, path string, staged bool) ([]Hunk, error) {
	args := []string{"diff", "--no-ext-diff", "--no-color", "--no-textconv", "--unified=3"}
	if staged {
		args = append(args, "--cached")
	}
	args = append(args, "--", path)
	out, err := Run(ctx, root, args...)
	if err != nil {
		return nil, err
	}
	return ParseHunks(path, out), nil
}

// StageHunk stages a single worktree hunk into the Git index.
func StageHunk(ctx context.Context, root string, h Hunk) error {
	return runWithInput(ctx, root, FormatHunkPatch(h), "apply", "--cached", "--unidiff-zero", "-")
}

// UnstageHunk removes a single staged hunk from the Git index.
func UnstageHunk(ctx context.Context, root string, h Hunk) error {
	return runWithInput(ctx, root, FormatHunkPatch(h), "apply", "--cached", "--reverse", "--unidiff-zero", "-")
}

// DiscardHunk reverts a single unstaged hunk from the worktree.
func DiscardHunk(ctx context.Context, root string, h Hunk) error {
	return runWithInput(ctx, root, FormatHunkPatch(h), "apply", "--reverse", "--unidiff-zero", "-")
}

// ListStashes returns entries from `git stash list`.
func ListStashes(ctx context.Context, root string) ([]StashEntry, error) {
	out, err := Run(ctx, root, "stash", "list", "--format=%gd%x00%gs")
	if err != nil {
		return nil, err
	}
	var entries []StashEntry
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		ref, msg, ok := strings.Cut(line, "\x00")
		if !ok {
			continue
		}
		entries = append(entries, StashEntry{Ref: ref, Message: msg})
	}
	return entries, nil
}

// StashPush saves local tracked changes onto the stash stack.
func StashPush(ctx context.Context, root, message string) error {
	args := []string{"stash", "push"}
	if strings.TrimSpace(message) != "" {
		args = append(args, "-m", strings.TrimSpace(message))
	}
	_, err := Run(ctx, root, args...)
	return err
}

// StashPop applies and drops a stash entry (or the latest stash if ref == "").
func StashPop(ctx context.Context, root, ref string) error {
	args := []string{"stash", "pop"}
	if ref != "" {
		args = append(args, ref)
	}
	_, err := Run(ctx, root, args...)
	return err
}

// StashApply applies a stash entry without dropping it.
func StashApply(ctx context.Context, root, ref string) error {
	args := []string{"stash", "apply"}
	if ref != "" {
		args = append(args, ref)
	}
	_, err := Run(ctx, root, args...)
	return err
}

// StashDrop permanently deletes a stash entry.
func StashDrop(ctx context.Context, root, ref string) error {
	_, err := Run(ctx, root, "stash", "drop", ref)
	return err
}
