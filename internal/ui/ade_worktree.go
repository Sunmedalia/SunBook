package ui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	gitservice "sunbook/internal/git"
)

type adeWorktreeEntry struct {
	Info      gitservice.WorktreeInfo
	Status    gitservice.WorktreeMergeStatus
	StatusErr string
	HasStatus bool
	LaneID    int
	LaneTitle string
}

func adeCanonicalWorktreePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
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

func adeSameWorktreePath(p1, p2 string) bool {
	c1, c2 := adeCanonicalWorktreePath(p1), adeCanonicalWorktreePath(p2)
	if c1 == "" || c2 == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(c1, c2)
	}
	return c1 == c2
}

func (a *App) validateADEWorktreeAvailable() (string, bool) {
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder before using Git worktree lanes")
		a.promptTrustFolder(a.root, true)
		return "", false
	}
	if a.isRemote() {
		a.notify("Git worktree lanes require a local Git repository")
		return "", false
	}
	if strings.TrimSpace(a.git.Root) == "" {
		a.notify("Current workspace is not a Git repository · initialize Git to use worktree lanes")
		return "", false
	}
	return a.git.Root, true
}

func (a *App) adeWorktreeTargetForSlug(raw string) (slug, branch, targetPath string) {
	slug = gitservice.SanitizeWorktreeSlug(raw)
	branch = "ade/" + slug
	baseDir := a.cfg.ADE.EffectiveWorktreeBaseDir()
	if filepath.IsAbs(baseDir) {
		targetPath = filepath.Join(baseDir, "ade-"+slug)
	} else {
		targetPath = filepath.Join(a.root, baseDir, "ade-"+slug)
	}
	return slug, branch, targetPath
}

func (a *App) adeWorktreeLaneByPath(wtPath string) *adeLane {
	for _, l := range a.allACPLanes() {
		if l != nil && l.Isolation == adeLaneWorktree && adeSameWorktreePath(l.WorkRoot, wtPath) {
			return l
		}
	}
	return nil
}

// adeNewWorktreeLanePrompt opens the input modal for creating an isolated Git Worktree agent lane.
func (a *App) adeNewWorktreeLanePrompt() {
	if _, ok := a.validateADEWorktreeAvailable(); !ok {
		return
	}
	m := a.ensureADEMux()
	if len(m.lanes) >= m.maxLanes {
		a.notify(fmt.Sprintf("Maximum of %d agent lanes reached", m.maxLanes))
		return
	}

	const defaultHint = "Enter creates isolated Git worktree lane · Ctrl+U clears · Esc cancels"
	baseDir := a.cfg.ADE.EffectiveWorktreeBaseDir()
	preview := func(raw string) string {
		if strings.TrimSpace(raw) == "" {
			return fmt.Sprintf("Branch: ade/<slug> · Path: %s/ade-<slug>", baseDir)
		}
		slug, branch, _ := a.adeWorktreeTargetForSlug(raw)
		return fmt.Sprintf("Branch: %s · Path: %s/ade-%s", branch, baseDir, slug)
	}

	dlg := &modal{
		Title:        "New Worktree Agent Lane",
		Subtitle:     preview(""),
		Placeholder:  "Task or branch slug (e.g. fix-auth)",
		InputEnabled: true,
		AutoHeight:   true,
		Hint:         defaultHint,
	}
	dlg.Changed = func(val string) {
		dlg.Subtitle = preview(val)
		dlg.Hint = defaultHint
	}
	dlg.Accept = func(bool) {
		raw := strings.TrimSpace(dlg.Input)
		if raw == "" {
			dlg.Hint = "Enter a task or branch slug, or Esc to cancel"
			return
		}
		a.closeModal(true)
		a.adeCreateWorktreeLane(raw, nil)
	}
	a.setModal(dlg)
}

// adeCreateWorktreeLane asynchronously creates a linked Git worktree for rawTitle
// and attaches an isolated ADE Worktree lane with its own dedicated review state.
func (a *App) adeCreateWorktreeLane(rawTitle string, onDone func(*adeLane, error)) {
	repoRoot, ok := a.validateADEWorktreeAvailable()
	if !ok {
		if onDone != nil {
			onDone(nil, fmt.Errorf("git worktree lanes are unavailable in this workspace"))
		}
		return
	}
	mux := a.ensureADEMux()
	if len(mux.lanes) >= mux.maxLanes {
		err := fmt.Errorf("maximum of %d agent lanes reached", mux.maxLanes)
		a.notify(err.Error())
		if onDone != nil {
			onDone(nil, err)
		}
		return
	}

	title := strings.TrimSpace(rawTitle)
	slug, branch, targetPath := a.adeWorktreeTargetForSlug(title)
	if title == "" {
		title = slug
	}

	wsGen := a.workspaceGen
	baseCtx := a.ctx
	a.notify("Creating Git worktree " + branch + "…")

	go func() {
		ctx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		wt, err := gitservice.AddWorktree(ctx, repoRoot, targetPath, branch, "HEAD")
		a.post(func() {
			if a.workspaceGen != wsGen || a.readOnly {
				if onDone != nil {
					onDone(nil, fmt.Errorf("workspace changed before worktree creation finished"))
				}
				return
			}
			if err != nil {
				a.notify("Worktree creation failed: " + err.Error())
				if onDone != nil {
					onDone(nil, err)
				}
				return
			}

			wtPath := strings.TrimSpace(wt.Path)
			if wtPath == "" {
				wtPath = targetPath
			}
			wtBranch := strings.TrimSpace(wt.Branch)
			if wtBranch == "" {
				wtBranch = branch
			}

			// Enter ADE mode before adding the lane so IDE state snapshots cleanly.
			if !a.inADEMode() {
				a.enterADEMode()
			}
			lane, createErr := a.createADELane(title, "", adeLaneWorktree, wtPath, wtBranch, wt.HEAD)
			if createErr != nil {
				a.notify("Worktree created, but lane failed: " + createErr.Error())
				if onDone != nil {
					onDone(nil, createErr)
				}
				return
			}
			if lane.Review == nil {
				lane.Review = a.newAgentReviewState()
			}
			if lane.Review.Session != nil {
				lane.Review.Session.ID = wtPath
			}
			a.focus = "acpInput"
			a.markADESessionsDirty()
			a.refreshGit()
			a.notify(fmt.Sprintf("Created Worktree lane %s (%s)", a.laneDisplayName(lane), wtBranch))
			a.invalidate()
			if onDone != nil {
				onDone(lane, nil)
			}
		})
	}()
}

func inspectADEWorktrees(ctx context.Context, repoRoot string) ([]adeWorktreeEntry, error) {
	wts, err := gitservice.ListWorktrees(ctx, repoRoot)
	if err != nil {
		return nil, err
	}
	entries := make([]adeWorktreeEntry, 0, len(wts))
	for _, wt := range wts {
		if wt.IsMain {
			continue
		}
		ent := adeWorktreeEntry{Info: wt}
		if wt.Branch != "" && !wt.Detached {
			st, stErr := gitservice.InspectWorktreeMerge(ctx, repoRoot, wt.Path, wt.Branch, "HEAD")
			if stErr != nil {
				ent.StatusErr = stErr.Error()
			} else {
				ent.Status = st
				ent.HasStatus = true
			}
		} else {
			dirty, changed, dErr := gitservice.WorktreeDirty(ctx, wt.Path)
			if dErr != nil {
				ent.StatusErr = dErr.Error()
			} else {
				ent.Status = gitservice.WorktreeMergeStatus{
					Branch:       "(detached)",
					Dirty:        dirty,
					ChangedFiles: changed,
				}
				ent.HasStatus = true
			}
		}
		entries = append(entries, ent)
	}
	return entries, nil
}

func formatADEWorktreeStatusDetail(ent adeWorktreeEntry) string {
	var parts []string
	if ent.HasStatus {
		if ent.Status.Ahead > 0 || ent.Status.Behind > 0 {
			parts = append(parts, fmt.Sprintf("+%d/-%d", ent.Status.Ahead, ent.Status.Behind))
		} else {
			parts = append(parts, "up-to-date")
		}
		if ent.Status.Dirty {
			parts = append(parts, fmt.Sprintf("dirty(%d)", ent.Status.ChangedFiles))
		} else {
			parts = append(parts, "clean")
		}
		if ent.Status.MergeConflicts {
			parts = append(parts, "CONFLICT")
		}
	} else if ent.StatusErr != "" {
		parts = append(parts, "inspect err")
	}
	if ent.LaneID > 0 {
		parts = append(parts, fmt.Sprintf("Lane #%d", ent.LaneID))
	}
	parts = append(parts, filepath.Base(ent.Info.Path))
	return strings.Join(parts, " · ")
}

// adeManageWorktrees asynchronously inspects linked Git worktrees and opens the Worktree Manager modal.
func (a *App) adeManageWorktrees() {
	repoRoot, ok := a.validateADEWorktreeAvailable()
	if !ok {
		return
	}

	wsGen := a.workspaceGen
	baseCtx := a.ctx
	dlg := &modal{
		Title:        "Manage Worktree Lanes",
		Subtitle:     "Scanning linked worktrees in " + filepath.Base(repoRoot) + "…",
		InputEnabled: true,
		Filter:       true,
		Placeholder:  "Filter worktrees by branch, lane, or path…",
		Empty:        "Scanning Git worktrees…",
		AutoHeight:   true,
		Hint:         "Loading worktree status… · Esc closes",
	}
	a.setModal(dlg)

	go func() {
		ctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
		defer cancel()
		entries, err := inspectADEWorktrees(ctx, repoRoot)
		a.post(func() {
			if a.workspaceGen != wsGen || a.modal != dlg {
				return
			}
			if err != nil {
				dlg.Subtitle = "Failed to inspect worktrees"
				dlg.Empty = err.Error()
				dlg.Hint = "Esc closes"
				a.invalidate()
				return
			}

			// Annotate each worktree with its associated live ADE lane, if any.
			for i := range entries {
				if lane := a.adeWorktreeLaneByPath(entries[i].Info.Path); lane != nil {
					entries[i].LaneID = lane.ID
					entries[i].LaneTitle = a.laneDisplayName(lane)
				}
			}

			items := make([]item, 0, len(entries)+1)
			for _, ent := range entries {
				ent := ent
				label := ent.Info.Branch
				if label == "" {
					label = "(detached) " + filepath.Base(ent.Info.Path)
				}
				if ent.LaneID > 0 {
					label = fmt.Sprintf("%s  [Lane #%d]", label, ent.LaneID)
				}
				badge, badgeKind := "CLEAN", "ready"
				switch {
				case ent.HasStatus && ent.Status.MergeConflicts:
					badge, badgeKind = "CONFLICT", "danger"
				case ent.HasStatus && ent.Status.Dirty:
					badge, badgeKind = "DIRTY", "warn"
				case ent.LaneID > 0:
					badge, badgeKind = "LANE", "accent"
				}
				items = append(items, item{
					Label:     label,
					Detail:    formatADEWorktreeStatusDetail(ent),
					Badge:     badge,
					BadgeKind: badgeKind,
					Search:    ent.Info.Branch + " " + ent.Info.Path + " " + ent.LaneTitle,
					Action: func() {
						a.openADEWorktreeActionsModal(repoRoot, ent)
					},
				})
			}
			items = append(items, item{
				Label:  "+ New Worktree Agent Lane…",
				Detail: "Create an isolated branch & Git worktree",
				Action: a.adeNewWorktreeLanePrompt,
			})

			dlg.Subtitle = fmt.Sprintf("%d linked worktree(s) in %s", len(entries), filepath.Base(repoRoot))
			dlg.Empty = "No matching worktrees"
			dlg.Items = items
			dlg.Selected = 0
			dlg.Hint = "Enter Actions · Type to filter · Esc closes"
			a.filterModal()
			a.invalidate()
		})
	}()
}

func (a *App) openADEWorktreeActionsModal(repoRoot string, ent adeWorktreeEntry) {
	branchName := nonEmpty(ent.Info.Branch, "(detached)")
	sub := ent.Info.Path
	if det := formatADEWorktreeStatusDetail(ent); det != "" {
		sub = det + " · " + ent.Info.Path
	}

	var items []item
	if ent.LaneID > 0 {
		items = append(items, item{
			Label:  fmt.Sprintf("Switch to ADE Lane #%d", ent.LaneID),
			Detail: "Focus existing worktree lane in ADE Mode",
			Action: func() {
				if !a.inADEMode() {
					a.enterADEMode()
				}
				a.switchADELane(ent.LaneID)
				a.focus = "acpInput"
			},
		})
	} else {
		items = append(items, item{
			Label:  "Attach as ADE Lane",
			Detail: "Create an isolated ADE lane bound to this worktree",
			Action: func() {
				if !a.inADEMode() {
					a.enterADEMode()
				}
				title := strings.TrimPrefix(ent.Info.Branch, "ade/")
				if title == "" {
					title = filepath.Base(ent.Info.Path)
				}
				lane, err := a.createADELane(title, "", adeLaneWorktree, ent.Info.Path, ent.Info.Branch, ent.Info.HEAD)
				if err != nil {
					a.notify(err.Error())
					return
				}
				if lane.Review != nil && lane.Review.Session != nil {
					lane.Review.Session.ID = ent.Info.Path
				}
				a.focus = "acpInput"
				a.markADESessionsDirty()
				a.notify("Attached " + a.laneDisplayName(lane))
			},
		})
	}

	if ent.Info.Branch != "" && !ent.Info.Detached {
		mergeDet := "git merge --no-edit " + ent.Info.Branch
		if ent.HasStatus && ent.Status.MergeConflicts {
			mergeDet = "⚠ merge-tree detected conflicts"
		} else if ent.HasStatus && ent.Status.Dirty {
			mergeDet = fmt.Sprintf("⚠ %d uncommitted file(s) in worktree", ent.Status.ChangedFiles)
		}
		items = append(items,
			item{
				Label:  "Merge Branch into Main Repo",
				Detail: mergeDet,
				Action: func() {
					a.adeMergeWorktree(repoRoot, ent, false, nil)
				},
			},
			item{
				Label:  "Squash Merge into Main Repo",
				Detail: "git merge --squash " + ent.Info.Branch,
				Action: func() {
					a.adeMergeWorktree(repoRoot, ent, true, nil)
				},
			},
		)
	}

	items = append(items,
		item{
			Label:  "Open Worktree in IDE",
			Detail: ent.Info.Path,
			Action: func() {
				if err := a.openWorkspaceFolder(ent.Info.Path); err != nil {
					a.showError(err)
				}
			},
		},
		item{
			Label:     "Remove Worktree",
			Detail:    "Fail-closed when dirty · closes associated ADE lane",
			Badge:     "DEL",
			BadgeKind: "danger",
			Action: func() {
				a.adeRemoveWorktreePrompt(repoRoot, ent)
			},
		},
		item{
			Label:  "← Back to Worktree List",
			Action: a.adeManageWorktrees,
		},
	)

	a.setModal(&modal{
		Title:      "Worktree: " + branchName,
		Subtitle:   sub,
		AutoHeight: true,
		Items:      items,
		Hint:       "↑/↓ choose · Enter runs · Esc cancels",
	})
}

// adeMergeWorktree merges the worktree branch into the main repository asynchronously.
func (a *App) adeMergeWorktree(repoRoot string, ent adeWorktreeEntry, squash bool, onDone func(string, error)) {
	branch := strings.TrimSpace(ent.Info.Branch)
	if branch == "" || ent.Info.Detached {
		err := fmt.Errorf("cannot merge detached worktree HEAD")
		a.notify(err.Error())
		if onDone != nil {
			onDone("", err)
		}
		return
	}

	wsGen := a.workspaceGen
	baseCtx := a.ctx
	verb := "Merging"
	if squash {
		verb = "Squash-merging"
	}
	a.notify(fmt.Sprintf("%s %s into main repo…", verb, branch))

	go func() {
		ctx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		out, err := gitservice.MergeWorktreeBranch(ctx, repoRoot, branch, squash)
		a.post(func() {
			if a.workspaceGen != wsGen {
				if onDone != nil {
					onDone(out, err)
				}
				return
			}
			a.refreshGit()
			a.scanTree()
			if err != nil {
				a.notify("Merge failed: " + err.Error())
			} else if squash {
				a.notify("Squash-merged " + branch + " · changes staged in main repo ready to commit")
			} else {
				a.notify("Merged " + branch + " into main repo")
			}
			a.invalidate()
			if onDone != nil {
				onDone(out, err)
			}
		})
	}()
}

func (a *App) adeRemoveWorktreePrompt(repoRoot string, ent adeWorktreeEntry) {
	branch := strings.TrimSpace(ent.Info.Branch)
	wtPath := ent.Info.Path
	items := []item{
		{
			Label:  "Remove Worktree (keep branch)",
			Detail: "Safe remove · blocks if uncommitted changes exist",
			Action: func() {
				a.adeRemoveWorktree(repoRoot, wtPath, branch, false, false, nil)
			},
		},
	}
	if branch != "" && !ent.Info.Detached {
		items = append(items, item{
			Label:  "Remove Worktree & Delete Branch (" + branch + ")",
			Detail: "Safe remove + git branch -d · blocks if dirty or unmerged",
			Action: func() {
				a.adeRemoveWorktree(repoRoot, wtPath, branch, false, true, nil)
			},
		})
	}
	items = append(items, item{
		Label:  "Cancel",
		Action: func() { a.openADEWorktreeActionsModal(repoRoot, ent) },
	})

	a.setModal(&modal{
		Title:      "Remove Worktree?",
		Subtitle:   wtPath,
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter confirms · Esc cancels",
	})
}

func isDirtyWorktreeRemoveError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "uncommitted change") ||
		strings.Contains(msg, "contains modified or untracked") ||
		strings.Contains(msg, "dirty")
}

// adeRemoveWorktree removes a linked worktree (fail-closed when dirty unless
// force=true) and closes any associated ADE worktree lane upon successful
// removal. Even when force=true discards uncommitted worktree files, branch
// deletion still uses safe `git branch -d` so unmerged commits are preserved;
// force-deleting an unmerged branch requires ForceDeleteBranch=true via
// adeRemoveWorktreeWithOptions.
func (a *App) adeRemoveWorktree(repoRoot, wtPath, branch string, force, deleteBranch bool, onDone func(error)) {
	a.adeRemoveWorktreeWithOptions(repoRoot, wtPath, branch, gitservice.RemoveWorktreeOptions{
		ForceWorktree:     force,
		DeleteBranch:      deleteBranch,
		ForceDeleteBranch: false,
	}, onDone)
}

func (a *App) adeRemoveWorktreeWithOptions(repoRoot, wtPath, branch string, opts gitservice.RemoveWorktreeOptions, onDone func(error)) {
	wsGen := a.workspaceGen
	baseCtx := a.ctx
	a.notify("Removing worktree " + filepath.Base(wtPath) + "…")

	go func() {
		ctx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		err := gitservice.RemoveWorktreeWithOptions(ctx, repoRoot, wtPath, opts)
		a.post(func() {
			if a.workspaceGen != wsGen {
				if onDone != nil {
					onDone(err)
				}
				return
			}
			if err != nil {
				var branchErr *gitservice.WorktreeBranchDeleteError
				if errors.As(err, &branchErr) {
					// The worktree directory was removed, while safe `git branch -d`
					// preserved the unmerged branch. Clean up the lane and notify clearly.
					a.cleanupRemovedWorktreeLane(wtPath)
					a.refreshGit()
					a.markADESessionsDirty()
					keptBranch := branchErr.Branch
					if keptBranch == "" {
						keptBranch = branch
					}
					a.notify("Removed worktree " + filepath.Base(wtPath) + " · kept unmerged branch " + keptBranch)
					a.invalidate()
					if onDone != nil {
						onDone(err)
					}
					return
				}
				if !opts.ForceWorktree && isDirtyWorktreeRemoveError(err) {
					a.notify("Worktree is dirty · removal blocked (choose Force Remove to discard changes)")
					forceDetail := "Permanently discards uncommitted files in " + filepath.Base(wtPath)
					if opts.DeleteBranch && branch != "" {
						forceDetail += "; keeps unmerged branch via git branch -d"
					}
					items := []item{
						{
							Label:     "Force Remove Worktree & Close Lane",
							Detail:    forceDetail,
							Badge:     "FORCE",
							BadgeKind: "danger",
							Action: func() {
								a.adeRemoveWorktreeWithOptions(repoRoot, wtPath, branch, gitservice.RemoveWorktreeOptions{
									ForceWorktree:     true,
									DeleteBranch:      opts.DeleteBranch,
									ForceDeleteBranch: false,
								}, nil)
							},
						},
					}
					if opts.DeleteBranch && branch != "" {
						items = append(items, item{
							Label:     "Force Remove Worktree & Force Delete Branch (" + branch + ")",
							Detail:    "Permanently discards uncommitted files AND unmerged commits via git branch -D",
							Badge:     "DANGER",
							BadgeKind: "danger",
							Action: func() {
								a.adeRemoveWorktreeWithOptions(repoRoot, wtPath, branch, gitservice.RemoveWorktreeOptions{
									ForceWorktree:     true,
									DeleteBranch:      true,
									ForceDeleteBranch: true,
								}, nil)
							},
						})
					}
					items = append(items, item{Label: "Cancel"})
					a.setModal(&modal{
						Title:      "Worktree Has Uncommitted Changes",
						Subtitle:   err.Error(),
						Compact:    true,
						AutoHeight: true,
						Items:      items,
						Hint:       "Enter confirms · Esc keeps worktree intact",
					})
				} else {
					a.notify("Remove worktree failed: " + err.Error())
				}
				a.invalidate()
				if onDone != nil {
					onDone(err)
				}
				return
			}

			// Close any associated ADE lane and clean up bound terminal.
			a.cleanupRemovedWorktreeLane(wtPath)
			a.refreshGit()
			a.markADESessionsDirty()
			a.notify("Removed worktree " + filepath.Base(wtPath))
			a.invalidate()
			if onDone != nil {
				onDone(nil)
			}
		})
	}()
}

func (a *App) cleanupRemovedWorktreeLane(wtPath string) {
	if a.adeMux == nil {
		return
	}
	var matching []*adeLane
	for _, l := range a.adeMux.lanes {
		if l != nil && l.Isolation == adeLaneWorktree && adeSameWorktreePath(l.WorkRoot, wtPath) {
			matching = append(matching, l)
		}
	}
	for _, l := range matching {
		if l.BoundTermID > 0 {
			for _, tab := range a.terminals {
				if tab != nil && !tab.closed && tab.id == l.BoundTermID {
					a.removeTerminal(tab)
					break
				}
			}
			l.BoundTermID = 0
		}
		wasOnlyLane := len(a.adeMux.lanes) <= 1
		a.closeADELane(l.ID, true)
		if wasOnlyLane {
			// The last lane is reset rather than deleted; clear worktree fields
			// so it does not keep pointing at a removed directory.
			l.Isolation = adeLaneShared
			l.WorkRoot = ""
			l.Branch = ""
			l.BaseRef = ""
			l.Review = nil
		}
	}
}

func (a *App) isWorktreeBoundTerminal(termID int) bool {
	if termID <= 0 || a.adeMux == nil {
		return false
	}
	for _, l := range a.adeMux.lanes {
		if l != nil && l.Isolation == adeLaneWorktree && l.BoundTermID == termID {
			return true
		}
	}
	return false
}

// startADETerminalInPane starts or reuses a terminal inside the ADE Terminal Stage.
// When the active lane is a Worktree lane with a WorkRoot, the shell starts in
// lane.WorkRoot and binds lane.BoundTermID so subsequent switches reuse it.
// Switching back to a Shared lane rebinds a non-worktree shell while keeping
// every existing worktree PTY process alive.
func (a *App) startADETerminalInPane(p *pane) {
	if p == nil {
		return
	}
	p.pruneClosedTerms()
	lane := a.activeADELane()
	if lane != nil && lane.Isolation == adeLaneWorktree && strings.TrimSpace(lane.WorkRoot) != "" {
		if lane.BoundTermID > 0 {
			for _, tab := range a.terminals {
				if tab != nil && !tab.closed && tab.id == lane.BoundTermID && tab.session != nil {
					if !p.hasTerm(tab) {
						p.Terms = append(p.Terms, tab)
					}
					p.ActiveTerm = tab
					a.syncActiveTerminalFromPane(p)
					return
				}
			}
			lane.BoundTermID = 0
		}
		origFocus := a.focus
		a.newTerminalInPane(p, lane.WorkRoot)
		if p.ActiveTerm != nil && !p.ActiveTerm.closed && adeSameWorktreePath(p.ActiveTerm.cwd, lane.WorkRoot) {
			lane.BoundTermID = p.ActiveTerm.id
			if lane.Branch != "" && p.ActiveTerm.customName == "" {
				p.ActiveTerm.customName = lane.Branch
			}
		}
		a.focus = origFocus
		return
	}
	if lane != nil && lane.BoundTermID > 0 {
		for _, tab := range a.terminals {
			if tab != nil && !tab.closed && tab.id == lane.BoundTermID && tab.session != nil {
				if !p.hasTerm(tab) {
					p.Terms = append(p.Terms, tab)
				}
				p.ActiveTerm = tab
				a.syncActiveTerminalFromPane(p)
				return
			}
		}
		lane.BoundTermID = 0
	}
	if p.ActiveTerm != nil && !p.ActiveTerm.closed && a.isWorktreeBoundTerminal(p.ActiveTerm.id) {
		for _, tab := range a.terminals {
			if tab != nil && !tab.closed && tab.session != nil && !a.isWorktreeBoundTerminal(tab.id) {
				if !p.hasTerm(tab) {
					p.Terms = append(p.Terms, tab)
				}
				p.ActiveTerm = tab
				a.syncActiveTerminalFromPane(p)
				if lane != nil {
					lane.BoundTermID = tab.id
				}
				return
			}
		}
		origFocus := a.focus
		a.newTerminalInPane(p, a.root)
		if lane != nil && p.ActiveTerm != nil && !p.ActiveTerm.closed {
			lane.BoundTermID = p.ActiveTerm.id
		}
		a.focus = origFocus
		return
	}
	a.startTerminalInPane(p)
	if lane != nil && p.ActiveTerm != nil && !p.ActiveTerm.closed && !a.isWorktreeBoundTerminal(p.ActiveTerm.id) {
		lane.BoundTermID = p.ActiveTerm.id
	}
}
