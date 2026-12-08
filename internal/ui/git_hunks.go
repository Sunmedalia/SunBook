package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	gitservice "sunbook/internal/git"
)

func (c *gitComparison) activeHunkIndex() int {
	if len(c.Hunks) == 0 {
		return -1
	}
	height := max(1, c.Rects[0].H)
	// Prefer the first hunk visible in the viewport; otherwise fall back to the
	// nearest hunk starting at or before the top of the viewport.
	for i, row := range c.HunkRows {
		if i < len(c.Hunks) && row >= c.Top && row < c.Top+height {
			return i
		}
	}
	idx := 0
	for i, row := range c.HunkRows {
		if i < len(c.Hunks) && row <= c.Top {
			idx = i
		}
	}
	return idx
}

func (a *App) comparisonHunkAction(discard bool) {
	if a.requireWritable() {
		return
	}
	c := a.comparison
	if c == nil || !c.Active || c.Pair.Binary {
		return
	}
	staged := c.Pair.OldLabel == "HEAD" && c.Pair.NewLabel == "INDEX"
	worktree := c.Pair.OldLabel == "INDEX" && c.Pair.NewLabel == "WORKTREE"
	if !staged && !worktree {
		a.notify("Hunk actions apply to working tree or staged diffs only")
		return
	}
	if discard && !worktree {
		a.notify("Discard hunk is only available for unstaged working tree changes")
		return
	}
	idx := c.activeHunkIndex()
	if idx < 0 || idx >= len(c.Hunks) {
		a.notify("No hunk available")
		return
	}
	hunk := c.Hunks[idx]
	path := c.Pair.Path
	root := c.Pair.Root
	ws := a.workspace()
	reopen := func() {
		a.readGitComparison(root, func(ctx context.Context, r string) (gitservice.Comparison, error) {
			status, err := ws.GitReadStatus(ctx, r)
			if err != nil {
				return gitservice.Comparison{}, err
			}
			for _, f := range status.Files {
				if f.Path == path {
					return ws.GitCompare(ctx, r, f, staged)
				}
			}
			return gitservice.Comparison{Root: r, Path: path, OldLabel: c.Pair.OldLabel, NewLabel: c.Pair.NewLabel}, nil
		})
	}
	if discard {
		a.choose(fmt.Sprintf("Discard hunk %d/%d in %s?", idx+1, len(c.Hunks), path), []item{
			{Label: "Discard hunk from worktree", Detail: hunk.Header, Action: func() {
				a.ensureAgentReview().SelfWrites.RecordPathWindow(filepath.Join(root, filepath.FromSlash(path)), 4*time.Second)
				a.mutateGit("Discarding hunk in "+path, func(ctx context.Context, r string) error {
					return ws.GitDiscardHunk(ctx, r, hunk)
				}, func() {
					a.checkFiles()
					reopen()
				})
			}},
			{Label: "Cancel"},
		})
		return
	}
	if staged {
		a.mutateGit("Unstaging hunk in "+path, func(ctx context.Context, r string) error {
			return ws.GitUnstageHunk(ctx, r, hunk)
		}, reopen)
		return
	}
	a.mutateGit("Staging hunk in "+path, func(ctx context.Context, r string) error {
		return ws.GitStageHunk(ctx, r, hunk)
	}, reopen)
}

func (a *App) stashManager() {
	if a.requireWritable() {
		return
	}
	if a.git.Root == "" {
		a.notify("Open a Git repository first")
		return
	}
	root, workspace := a.git.Root, a.root
	ws := a.workspace()
	a.notify("Loading stashes…")
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		stashes, err := ws.GitListStashes(ctx, root)
		a.post(func() {
			if a.root != workspace {
				return
			}
			if err != nil {
				a.showError(err)
				return
			}
			a.message = ""
			items := []item{
				{Label: "Stash Current Changes…", Detail: "git stash push", Action: func() {
					a.prompt("Stash Message (optional)", "", func(msg string) {
						a.mutateGit("Stashing changes", func(ctx context.Context, r string) error {
							return ws.GitStashPush(ctx, r, msg)
						}, func() { a.checkFiles() })
					})
				}},
			}
			for _, st := range stashes {
				st := st
				items = append(items, item{
					Label:  st.Ref + " · " + strings.TrimSpace(st.Message),
					Detail: "pop / apply / drop",
					Action: func() { a.stashActions(st) },
				})
			}
			a.setModal(&modal{
				Title:      "Git Stashes",
				Compact:    true,
				AutoHeight: true,
				Items:      items,
				Hint:       "↑/↓ choose · Enter opens actions · Esc closes",
			})
		})
	}()
}

func (a *App) stashActions(st gitservice.StashEntry) {
	ws := a.workspace()
	a.choose(st.Ref+" · "+st.Message, []item{
		{Label: "Pop stash", Detail: "apply and drop", Action: func() {
			a.mutateGit("Popping "+st.Ref, func(ctx context.Context, r string) error {
				return ws.GitStashPop(ctx, r, st.Ref)
			}, func() { a.checkFiles() })
		}},
		{Label: "Apply stash", Detail: "keep stash entry", Action: func() {
			a.mutateGit("Applying "+st.Ref, func(ctx context.Context, r string) error {
				return ws.GitStashApply(ctx, r, st.Ref)
			}, func() { a.checkFiles() })
		}},
		{Label: "Drop stash", Detail: "permanently delete", Action: func() {
			a.choose("Permanently drop "+st.Ref+"?", []item{
				{Label: "Drop " + st.Ref, Action: func() {
					a.mutateGit("Dropping "+st.Ref, func(ctx context.Context, r string) error {
						return ws.GitStashDrop(ctx, r, st.Ref)
					}, nil)
				}},
				{Label: "Cancel"},
			})
		}},
		{Label: "Back", Action: a.stashManager},
	})
}
