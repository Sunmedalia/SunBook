package ui

import (
	"time"

	gitservice "sunbook/internal/git"
)

// gitState owns Source Control status, branches, commit message & filter UI,
// diff comparison, git log tree, and hunk/blame UX state.
type gitState struct {
	git                                  gitservice.Status
	branches                             []gitservice.Branch
	branchBase                           gitservice.Status
	branchSeq                            int
	mergeInProgress                      bool
	gitError                             string
	gitSelected, gitTop                  int
	gitBusy                              bool
	gitReading                           bool
	gitSeq                               int
	gitMessage, gitFilter                string
	gitMessageCursor, gitMessageTop      int
	gitGroupFocus                        string
	gitCollapsed                         map[string]bool
	gitFilterCursor, gitFilterOffset     int
	gitMessageRect, gitFilterRect        rect
	gitListY                             int
	gitOperation                         string
	gitActionError                       string
	gitViewSeq                           int
	comparison                           *gitComparison
	gitLog                               []gitservice.Revision
	gitLogPath, gitLogError              string
	gitLogSelected, gitLogTop, gitLogSeq int
	gitLogNode                           string
	gitLogOpen, gitLogCollapsed          map[string]bool
	gitLogHeight                         int
	gitLogReading, gitLogLoaded          bool
	gitLogExpanded                       bool
	gitLogRefreshed                      time.Time
	gitStatusRefreshed                   time.Time
	gitChangesRect, gitLogRect           rect
	gitLogHeader                         rect
	gitUX                                *gitUXState
}

func (a *App) setGitReadOnly(ro bool) {
	if ro {
		a.gitSeq++
		a.git = gitservice.Status{}
		a.gitError = gitReadOnlyDisabledMessage
		a.gitReading = false
		a.gitViewSeq++
		a.comparison = nil
		a.gitLogSeq++
		a.gitLog = nil
		a.gitLogReading = false
		a.gitLogLoaded = false
		a.gitLogError = ""
		a.resetGitUX()
		if a.focus == "gitMessage" {
			a.focus = "git"
		} else if a.focus == "diff" {
			a.focus = a.activeEditorPaneFocus()
		}
		return
	}
	if a.gitError == gitReadOnlyDisabledMessage {
		a.gitError = ""
	}
}

func (a *App) resetGitForWorkspaceSwitch() {
	a.git = gitservice.Status{}
	a.gitError = ""
	a.gitSelected = 0
	a.gitTop = 0
	a.gitGroupFocus = ""
	a.gitCollapsed = nil
	a.gitMessageTop = 0
	a.gitMessage, a.gitFilter, a.gitActionError = "", "", ""
	a.gitMessageCursor, a.gitFilterCursor = 0, 0
	a.gitViewSeq++
	a.comparison = nil
	a.gitLogSeq++
	a.gitLog = nil
	a.gitLogNode = ""
	a.gitLogOpen = nil
	a.gitLogCollapsed = nil
	a.gitLogPath = ""
	a.gitLogError = ""
	a.gitLogSelected = 0
	a.gitLogTop = 0
	a.gitLogReading = false
	a.gitLogLoaded = false
	a.gitLogRefreshed = zeroTime
	a.gitLogExpanded = false
	a.resetGitUX()
}

func (a *App) finishGitWorkspaceSwitch() {
	a.gitSeq++
	a.gitBusy = false
	a.gitReading = false
	a.refreshGit()
}
