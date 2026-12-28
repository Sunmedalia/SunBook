package ui

import (
	"time"

	gitservice "sunbook/internal/git"
)

const frameInterval = 16 * time.Millisecond

func (a *App) invalidate() {
	a.repaint = true
	a.layoutReadyForDraw = false
}

// Deadlines share one timer. Periodic maintenance does not itself request paint.
func (a *App) nextWake(now time.Time) time.Time {
	var due time.Time
	add := func(t time.Time) {
		if !t.IsZero() && (due.IsZero() || t.Before(due)) {
			due = t
		}
	}
	add(a.nextDisk)
	add(a.watchGitDue)
	add(a.watchTreeDue)
	for d, t := range a.maintenanceDue {
		if !a.maintenanceRunning[d.Buffer] {
			add(t)
		}
	}
	add(a.search.due)
	add(a.nextEditorFindWake())
	if a.termFind != nil {
		add(a.termFindDue)
	}
	add(a.completionDue)
	add(a.nextCompletionResolveWake())
	add(a.nextInlayHintsWake(now))
	add(a.nextLSPProgressWake(now))
	add(a.nextDocHighlightWake())
	if a.message != "" {
		add(a.messageUntil)
	}
	if a.pressedCommand != "" {
		add(a.pressedUntil)
	}
	for d, t := range a.highlightDue {
		if !a.highlightRunning[d] {
			add(t)
		}
	}
	add(a.nextGitUXWake(now))
	if !a.isDetached() {
		if a.repaint {
			add(maxTime(now, a.lastDraw.Add(frameInterval)))
		}
	}
	if due.IsZero() {
		if a.isDetached() {
			return now.Add(15 * time.Second)
		}
		return now.Add(2 * time.Second)
	}
	return due
}
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (a *App) runScheduled(now time.Time) {
	if !a.watchGitDue.IsZero() && !now.Before(a.watchGitDue) {
		a.watchGitDue = zeroTime
		a.refreshGit()
	}
	if !a.watchTreeDue.IsZero() && !now.Before(a.watchTreeDue) {
		a.watchTreeDue = zeroTime
		a.scanTree()
	}
	if !a.nextDisk.IsZero() && !now.Before(a.nextDisk) {
		healthyWatch := a.watcherActiveHealthy()
		needECPoll := !healthyWatch && (a.lastEditorConfigPoll.IsZero() || now.Sub(a.lastEditorConfigPoll) >= watcherDiskPollInterval)
		if a.isDetached() {
			if healthyWatch {
				a.nextDisk = now.Add(watcherDetachedPollDelay)
			} else {
				a.nextDisk = now.Add(15 * time.Second)
			}
			a.reloadConfigFromDisk(false, false)
			if needECPoll {
				a.lastEditorConfigPoll = now
				a.invalidateEditorConfigCache()
				a.refreshAllDocSettings()
			}
			a.pollFiles(false)
		} else {
			if healthyWatch {
				a.nextDisk = now.Add(watcherDiskPollInterval)
			} else {
				a.nextDisk = now.Add(2 * time.Second)
			}
			a.reloadConfigFromDisk(false, true)
			if needECPoll {
				a.lastEditorConfigPoll = now
				a.invalidateEditorConfigCache()
				if a.refreshAllDocSettings() {
					a.invalidate()
				}
			}
			a.requestTerminalColors()
			a.refreshTerminalTheme()
			a.pollFiles(false)
			gitInterval := 10 * time.Second
			if root := a.resolvedGitRoot(); root != "" && gitservice.IsSlowRepo(root) {
				gitInterval = watcherDiskPollInterval
			}
			if a.gitStatusRefreshed.IsZero() || now.Sub(a.gitStatusRefreshed) >= gitInterval {
				a.refreshGit()
			}
			if a.panelVisible && a.panel == "Terminal" && len(a.terminals) > 0 {
				a.refreshTerminalMetadata()
			}
		}
	}
	a.flushHighlights()
	a.runScheduledGitUX(now)
	a.flushMaintenance(now)
	if !a.search.due.IsZero() && !now.Before(a.search.due) {
		a.startWorkspaceSearch()
	}
	a.runScheduledEditorFind(now)
	if !a.termFindDue.IsZero() && !now.Before(a.termFindDue) {
		a.termFindDue = zeroTime
		if a.termFind != nil && a.termFind.Query != "" {
			a.refreshTerminalFind(false)
			a.invalidate()
		}
	}
	if !a.completionDue.IsZero() && !now.Before(a.completionDue) {
		a.runScheduledCompletion()
	}
	a.runScheduledCompletionResolve(now)
	a.runScheduledInlayHints(now)
	a.runScheduledLSPProgress(now)
	a.runScheduledDocHighlight(now)
	if a.message != "" && !now.Before(a.messageUntil) {
		a.message = ""
		a.invalidate()
	}
	if a.pressedCommand != "" && !now.Before(a.pressedUntil) {
		a.pressedCommand = ""
		a.invalidate()
	}
}
func (a *App) paintIfDue(now time.Time) bool {
	if a.isDetached() {
		a.repaint = false
		return false
	}
	if !a.repaint || now.Before(a.lastDraw.Add(frameInterval)) {
		return false
	}
	a.draw()
	a.repaint = false
	a.lastDraw = now
	return true
}

// Quiet posts are used by polling workers; they explicitly invalidate only when
// their result changes visible state. All callbacks still run on the UI thread.
func (a *App) postQuiet(f func()) {
	select {
	case a.updates <- f:
	case <-a.ctx.Done():
	}
}
