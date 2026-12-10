package ui

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
	gitservice "sunbook/internal/git"
)

func TestADEReviewFix1_ForceRemoveDirtyWorktreePreservesUnmergedBranch(t *testing.T) {
	a, _ := testApp(t)
	repoRoot := initTempGitRepoForADETest(t, a)
	a.enterADEMode()

	var (
		mu      sync.Mutex
		created *adeLane
		createE error
		done    bool
	)
	a.adeCreateWorktreeLane("wt-keep-branch", func(l *adeLane, err error) {
		mu.Lock()
		created = l
		createE = err
		done = true
		mu.Unlock()
	})
	waitForUIUpdate(t, a, 15*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return done
	})
	if createE != nil || created == nil {
		t.Fatalf("adeCreateWorktreeLane failed: lane=%v err=%v", created, createE)
	}

	// Add an unmerged commit AND an uncommitted dirty file in the worktree.
	if err := os.WriteFile(filepath.Join(created.WorkRoot, "unique.txt"), []byte("unmerged work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmdForTest(t, created.WorkRoot, "add", "unique.txt")
	runGitCmdForTest(t, created.WorkRoot, "commit", "-m", "unmerged commit")
	if err := os.WriteFile(filepath.Join(created.WorkRoot, "dirty.tmp"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Step 1: Select "Remove Worktree & Delete Branch" (deleteBranch=true, force=false).
	ent := adeWorktreeEntry{
		Info: gitservice.WorktreeInfo{
			Path:   created.WorkRoot,
			Branch: created.Branch,
		},
	}
	a.adeRemoveWorktreePrompt(repoRoot, ent)
	if a.modal == nil {
		t.Fatal("expected Remove Worktree prompt modal")
	}
	var deleteBranchAction func()
	for _, it := range a.modal.Items {
		if strings.Contains(it.Label, "Delete Branch") {
			deleteBranchAction = it.Action
			break
		}
	}
	if deleteBranchAction == nil {
		t.Fatalf("missing Remove Worktree & Delete Branch option: %+v", a.modal.Items)
	}
	a.closeModal(true)
	deleteBranchAction()

	// Dirty guard blocks safe removal and opens the Force confirmation modal.
	waitForUIUpdate(t, a, 15*time.Second, func() bool {
		return a.modal != nil && strings.Contains(a.modal.Title, "Uncommitted Changes")
	})

	// Confirm the modal offers separate options for force-remove-worktree vs force-delete-branch.
	var forceWorktreeOnly, forceBoth func()
	for _, it := range a.modal.Items {
		switch {
		case strings.Contains(it.Label, "Force Delete Branch"):
			forceBoth = it.Action
		case strings.Contains(it.Label, "Force Remove Worktree & Close Lane"):
			forceWorktreeOnly = it.Action
		}
	}
	if forceWorktreeOnly == nil || forceBoth == nil {
		t.Fatalf("expected separate Force Worktree and Force Delete Branch items, got %+v", a.modal.Items)
	}

	// Step 2: Confirm "Force Remove Worktree & Close Lane" — must remove worktree
	// and close lane, while KEEPING the unmerged branch intact via safe `git branch -d`.
	a.closeModal(true)
	forceWorktreeOnly()
	waitForUIUpdate(t, a, 15*time.Second, func() bool {
		return a.findADELane(created.ID) == nil
	})

	if _, statErr := os.Stat(created.WorkRoot); !os.IsNotExist(statErr) {
		t.Fatalf("expected worktree dir to be removed, statErr=%v", statErr)
	}
	branchList := runGitCmdForTest(t, repoRoot, "branch", "--list", created.Branch)
	if !strings.Contains(branchList, created.Branch) {
		t.Fatalf("expected unmerged branch %q to be preserved after force-removing dirty worktree, got %q", created.Branch, branchList)
	}
	if !strings.Contains(a.message, "kept unmerged branch") {
		t.Fatalf("expected notification mentioning kept unmerged branch, got %q", a.message)
	}
}

func TestADEReviewFix2_WorktreeLaneIsolatedReviewAndTwoWorktreesSameFilename(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()
	repoRoot := initTempGitRepoForADETest(t, a)
	if err := os.WriteFile(filepath.Join(repoRoot, "shared.go"), []byte("package demo\nvar who = \"main\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmdForTest(t, repoRoot, "add", "shared.go")
	runGitCmdForTest(t, repoRoot, "commit", "-m", "add shared.go")
	a.enterADEMode()
	sharedLane := a.activeADELane()

	createWT := func(title, branch string) *adeLane {
		var (
			mu   sync.Mutex
			l    *adeLane
			err  error
			done bool
		)
		a.adeCreateWorktreeLane(title, func(created *adeLane, e error) {
			mu.Lock()
			l, err, done = created, e, true
			mu.Unlock()
		})
		waitForUIUpdate(t, a, 15*time.Second, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return done
		})
		if err != nil || l == nil {
			t.Fatalf("createWT %s failed: %v", branch, err)
		}
		return l
	}

	wtA := createWT("WT-A", "feat/wt-a")
	wtB := createWT("WT-B", "feat/wt-b")

	// 1. Relative path in onACPToolDiff from wtA must resolve against wtA.WorkRoot (NEVER a.root)
	// and populate wtA.Review without polluting main a.agentReview.Session.
	a.withACPSession(wtA.ACP, func() {
		a.onACPTurnStarted("Claude", "turn-a1")
		a.onACPToolDiff("shared.go", "package demo\nvar who = \"main\"\n", true, "package demo\nvar who = \"wtA\"\n", "Claude")
	})

	if a.agentReview != nil && a.agentReview.Session != nil && len(a.agentReview.Session.Files) != 0 {
		t.Fatalf("main workspace agentReview.Session must not be polluted by worktree edit, got %+v", a.agentReview.Session.Files)
	}
	if got := a.adeLanePendingReviewCount(wtA); got != 1 {
		t.Fatalf("expected wtA pending review count = 1, got %d", got)
	}
	if got := a.adeLanePendingReviewCount(wtB); got != 0 {
		t.Fatalf("expected wtB pending review count = 0, got %d", got)
	}
	if got := a.adeLanePendingReviewCount(sharedLane); got != 0 {
		t.Fatalf("expected sharedLane pending review count = 0, got %d", got)
	}
	rfA := wtA.Review.Session.FileByPath(a.canonicalReviewPath(filepath.Join(wtA.WorkRoot, "shared.go")))
	if rfA == nil {
		t.Fatalf("expected wtA.Review to record %s, got %+v", filepath.Join(wtA.WorkRoot, "shared.go"), wtA.Review.Session.Files)
	}
	if rfA.RelPath != "shared.go" || rfA.LaneID != wtA.ID {
		t.Fatalf("unexpected wtA review file metadata: rel=%q laneID=%d want=%d", rfA.RelPath, rfA.LaneID, wtA.ID)
	}

	// 2. Second worktree wtB modifies the SAME filename shared.go on disk and finishes a turn
	// (exercising worktree-scoped Git scan in onACPTurnFinished).
	wtBFile := filepath.Join(wtB.WorkRoot, "shared.go")
	a.withACPSession(wtB.ACP, func() {
		a.onACPTurnStarted("Codex", "turn-b1")
	})
	if err := os.WriteFile(wtBFile, []byte("package demo\nvar who = \"wtB\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.withACPSession(wtB.ACP, func() {
		a.onACPTurnFinished("Codex")
	})
	waitForUIUpdate(t, a, 10*time.Second, func() bool {
		return a.adeLanePendingReviewCount(wtB) == 1
	})

	rfB := wtB.Review.Session.FileByPath(a.canonicalReviewPath(wtBFile))
	if rfB == nil || rfB.RelPath != "shared.go" || rfB.LaneID != wtB.ID {
		t.Fatalf("expected wtB.Review to record shared.go for lane %d, got %+v", wtB.ID, wtB.Review.Session.Files)
	}
	if a.agentReview != nil && a.agentReview.Session != nil && len(a.agentReview.Session.Files) != 0 {
		t.Fatalf("main workspace agentReview.Session must still be empty, got %+v", a.agentReview.Session.Files)
	}

	// 3. All Lanes review aggregates BOTH worktrees' shared.go without collision!
	if sum := a.reviewSummary(); sum.PendingFiles != 2 {
		t.Fatalf("expected aggregate reviewSummary PendingFiles=2, got %+v", sum)
	}
	a.openAgentReview()
	a.draw()
	if !a.reviewingAgent() {
		t.Fatal("expected Review view to open for aggregated worktree changes")
	}
	allRefs := a.reviewDisplayFiles()
	if len(allRefs) != 2 {
		t.Fatalf("expected 2 distinct shared.go entries in All Lanes view, got %d", len(allRefs))
	}
	if sameCanonicalPath(allRefs[0].File.AbsPath, allRefs[1].File.AbsPath) {
		t.Fatalf("expected distinct canonical paths for two worktrees, got %q and %q", allRefs[0].File.AbsPath, allRefs[1].File.AbsPath)
	}

	// 4. Current Lane filter isolates wtA's shared.go, and accepting it only resolves wtA.Review.
	a.switchADELane(wtA.ID)
	a.openAgentReview()
	a.agentReview.LaneFilterID = wtA.ID
	a.rebuildReviewRows()
	a.clampReviewSelection()
	vis := reviewVisibleFileIndices(a.agentReview)
	if len(vis) != 1 || a.agentReview.DisplayFiles[vis[0]].File.LaneID != wtA.ID {
		t.Fatalf("expected Current Lane filter to show only wtA's shared.go, got vis=%v", vis)
	}
	a.reviewAcceptCurrentFile()
	if got := a.adeLanePendingReviewCount(wtA); got != 0 {
		t.Fatalf("expected wtA pending review count = 0 after accept, got %d", got)
	}
	if got := a.adeLanePendingReviewCount(wtB); got != 1 {
		t.Fatalf("expected wtB pending review count to remain 1, got %d", got)
	}
	if sum := a.reviewSummary(); sum.PendingFiles != 1 {
		t.Fatalf("expected aggregate PendingFiles=1 after accepting wtA, got %+v", sum)
	}
}

func TestADEReviewFix3_SwitchBetweenTwoWorktreeLanesBothOnTerminalStageRebindsPTY(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()
	initTempGitRepoForADETest(t, a)
	a.enterADEMode()

	createWT := func(title, branch string) *adeLane {
		var (
			mu   sync.Mutex
			l    *adeLane
			err  error
			done bool
		)
		a.adeCreateWorktreeLane(title, func(created *adeLane, e error) {
			mu.Lock()
			l, err, done = created, e, true
			mu.Unlock()
		})
		waitForUIUpdate(t, a, 15*time.Second, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return done
		})
		if err != nil || l == nil {
			t.Fatalf("createWT %s failed: %v", branch, err)
		}
		return l
	}

	wtA := createWT("TermA", "feat/term-a")
	wtB := createWT("TermB", "feat/term-b")

	// Open Terminal Stage on wtA -> starts PTY bound to wtA.WorkRoot.
	a.switchADELane(wtA.ID)
	a.adeSetStage(adeStageTerminal, false)
	if wtA.BoundTermID == 0 {
		t.Fatal("expected wtA to bind a live PTY terminal")
	}
	termA := a.terminalActive
	if termA == nil || termA.id != wtA.BoundTermID || !adeSameWorktreePath(termA.cwd, wtA.WorkRoot) {
		t.Fatalf("expected active terminal bound to wtA (%q), got %+v", wtA.WorkRoot, termA)
	}

	// Switch to wtB and open Terminal Stage on wtB -> binds wtB's own PTY so both
	// lanes remember adeStageTerminal.
	a.switchADELane(wtB.ID)
	a.adeSetStage(adeStageTerminal, false)
	if a.ade.stageTab != adeStageTerminal {
		t.Fatalf("expected stage to be Terminal on wtB, got %q", a.ade.stageTab)
	}
	if wtB.BoundTermID == 0 || wtB.BoundTermID == wtA.BoundTermID {
		t.Fatalf("expected distinct BoundTermID for wtB: wtA=%d wtB=%d", wtA.BoundTermID, wtB.BoundTermID)
	}
	termB := a.terminalActive
	if termB == nil || termB.id != wtB.BoundTermID || !adeSameWorktreePath(termB.cwd, wtB.WorkRoot) {
		t.Fatalf("expected active terminal bound to wtB (%q), got %+v", wtB.WorkRoot, termB)
	}

	// Switch back from wtB to wtA while BOTH lanes remember adeStageTerminal!
	// Active PTY must rebind to termA while keeping termB's shell alive.
	countBefore := len(a.terminals)
	a.switchADELane(wtA.ID)
	if a.terminalActive == nil || a.terminalActive.id != wtA.BoundTermID {
		t.Fatalf("switching wtB->wtA on Terminal stage did not rebind PTY to wtA (want id=%d, got %+v)", wtA.BoundTermID, a.terminalActive)
	}
	if termB.closed || termB.session == nil {
		t.Fatal("switching back to wtA must keep wtB's shell process alive")
	}
	if len(a.terminals) != countBefore {
		t.Fatalf("switching back to wtA should reuse existing PTYs, count %d -> %d", countBefore, len(a.terminals))
	}

	// Switch back to wtB again -> rebinds to termB without spawning extra shells.
	a.switchADELane(wtB.ID)
	if a.terminalActive == nil || a.terminalActive.id != wtB.BoundTermID {
		t.Fatalf("switching wtA->wtB on Terminal stage did not rebind PTY to wtB (want id=%d, got %+v)", wtB.BoundTermID, a.terminalActive)
	}
	if len(a.terminals) != countBefore {
		t.Fatalf("switching back to wtB should reuse existing PTYs, count %d -> %d", countBefore, len(a.terminals))
	}

	// When Right Stage is pinned, switching lanes must NOT override the pinned terminal.
	a.ade.stagePinned = true
	a.switchADELane(wtA.ID)
	if a.terminalActive == nil || a.terminalActive.id != wtB.BoundTermID {
		t.Fatalf("pinned Terminal stage should keep wtB's terminal active across lane switch, got %+v", a.terminalActive)
	}
}

func TestADEReviewFix4_NativeWorktreeSavedSessionAppearsInADEHistoryAndActions(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()
	initTempGitRepoForADETest(t, a)
	configureMockNativeProvider(t, a, func(string) llm.Provider {
		return &adeStreamingMockProvider{reply: "ok"}
	})
	a.enterADEMode()
	a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})
	sharedLane := a.activeADELane()

	var (
		mu   sync.Mutex
		wt   *adeLane
		err  error
		done bool
	)
	a.adeCreateWorktreeLane("WT-Hist", func(l *adeLane, e error) {
		mu.Lock()
		wt, err, done = l, e, true
		mu.Unlock()
	})
	waitForUIUpdate(t, a, 15*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return done
	})
	if err != nil || wt == nil {
		t.Fatalf("adeCreateWorktreeLane failed: %v", err)
	}

	// Save a Native session under the Worktree lane's session key (matching native_agent.go).
	wtKey, sessDir, _ := a.agentHistoryPathsForRoot(wt.WorkRoot)
	store, err := harness.OpenSessionStore(sessDir, wtKey, "sess-wt-1")
	if err != nil {
		t.Fatalf("OpenSessionStore: %v", err)
	}
	if _, err := store.Append(harness.SessionNode{
		Kind:     harness.NodeMeta,
		Label:    "Worktree Feature Plan",
		Provider: "anthropic",
		Model:    "claude-sonnet-4-5",
	}); err != nil {
		t.Fatalf("Append meta: %v", err)
	}
	if _, err := store.Append(harness.SessionNode{
		Kind: harness.NodeMessage,
		Message: &llm.Message{
			Role:  llm.RoleUser,
			Parts: []llm.ContentPart{{Type: "text", Text: "Implement worktree feature"}},
		},
	}); err != nil {
		t.Fatalf("Append msg: %v", err)
	}

	// Activate Worktree lane & refresh ADE Sessions sidebar -> must list the worktree session!
	a.switchADELane(wt.ID)
	a.showSidebar("Sessions")
	a.refreshADESessionsAsync(true)
	waitForUIUpdate(t, a, 5*time.Second, func() bool {
		return !a.adeSessionsState().loading
	})

	findHistoryRow := func(id string) (adeSessionRow, bool) {
		for _, r := range a.adeSessionRows() {
			if r.Kind == adeSessionRowNativeHistory && r.NativeSum != nil && r.NativeSum.SessionID == id {
				return r, true
			}
		}
		return adeSessionRow{}, false
	}
	row, ok := findHistoryRow("sess-wt-1")
	if !ok {
		t.Fatalf("expected Worktree saved session sess-wt-1 in ADE Sessions sidebar, got rows=%+v", a.adeSessionRows())
	}
	if !adeSameWorktreePath(row.SourceRoot, wt.WorkRoot) || row.WorkspaceKey != wtKey {
		t.Fatalf("expected row sourceRoot=%q wsKey=%q, got root=%q key=%q", wt.WorkRoot, wtKey, row.SourceRoot, row.WorkspaceKey)
	}

	// Open in New Lane must preserve the worktree source root so the session loads from wtKey!
	a.adeSessionsOpenInNewLane(row)
	openedLane := a.activeADELane()
	if openedLane == nil || openedLane.ID == wt.ID || openedLane.Isolation != adeLaneWorktree || !adeSameWorktreePath(openedLane.WorkRoot, wt.WorkRoot) {
		t.Fatalf("expected Open in New Lane to create a Worktree lane bound to %q, got %+v", wt.WorkRoot, openedLane)
	}

	// Rename & Fork must target the worktree session's WorkspaceKey!
	rows := a.adeSessionRows()
	for idx, r := range rows {
		if r.Kind == adeSessionRowNativeHistory && r.NativeSum != nil && r.NativeSum.SessionID == "sess-wt-1" {
			a.adeSessionsState().selected = idx
			break
		}
	}
	a.adeSessionsRenameSelected()
	if a.modal == nil {
		t.Fatal("expected Rename Session prompt modal")
	}
	a.modal.Input = "Renamed Worktree Plan"
	a.modalAccept()
	waitForUIUpdate(t, a, 5*time.Second, func() bool {
		r, found := findHistoryRow("sess-wt-1")
		return found && r.Label == "Renamed Worktree Plan"
	})

	// Fork operates on wtKey and creates a second worktree session.
	rows = a.adeSessionRows()
	for idx, r := range rows {
		if r.Kind == adeSessionRowNativeHistory && r.NativeSum != nil && r.NativeSum.SessionID == "sess-wt-1" {
			a.adeSessionsState().selected = idx
			break
		}
	}
	a.adeSessionsForkSelected()
	waitForUIUpdate(t, a, 5*time.Second, func() bool {
		return !a.adeSessionsState().loading && len(a.adeSessionsState().nativeHistory) >= 2
	})

	// Delete removes the selected worktree session from wtKey.
	rows = a.adeSessionRows()
	for idx, r := range rows {
		if r.Kind == adeSessionRowNativeHistory && r.NativeSum != nil && r.NativeSum.SessionID == "sess-wt-1" {
			a.adeSessionsState().selected = idx
			break
		}
	}
	a.adeSessionsDeleteSelected()
	if a.modal == nil || len(a.modal.Items) == 0 {
		t.Fatal("expected Delete Saved Session confirmation modal")
	}
	a.modal.Items[0].Action()
	a.closeModal(true)
	waitForUIUpdate(t, a, 5*time.Second, func() bool {
		_, found := findHistoryRow("sess-wt-1")
		return !a.adeSessionsState().loading && !found
	})

	// Switching to the main Shared lane refreshes history to a.root (not wt.WorkRoot).
	a.switchADELane(sharedLane.ID)
	waitForUIUpdate(t, a, 5*time.Second, func() bool {
		return !a.adeSessionsState().loading && adeSameWorktreePath(a.adeSessionsState().loadedRoot, a.root)
	})
}

func TestADEReviewFix5_AutoSwitchReviewBadgeAutoOffAndPin(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()
	a.enterADEMode()
	a.adeSetStage(adeStageOverview, false)

	f1 := filepath.Join(a.root, "one.go")
	f2 := filepath.Join(a.root, "two.go")
	f3 := filepath.Join(a.root, "three.go")
	f4 := filepath.Join(a.root, "four.go")

	// 1. "badge" (default): shows Review (1) badge, does NOT auto-switch Stage.
	a.ade.autoSwitchReview = config.ADEAutoSwitchReviewBadge
	a.onACPFileWritten(f1, "package a\n", true, "package a\n// edit 1\n", "SunBook Native")
	a.draw()
	if a.ade.stageTab != adeStageOverview {
		t.Fatalf("autoSwitchReview=badge must not auto-switch Stage, got %q", a.ade.stageTab)
	}
	stageBar := screenRowText(a, a.ade.stageBarRect.Y)
	if !strings.Contains(stageBar, "Review (1)") && !strings.Contains(stageBar, "Rev(1)") {
		t.Fatalf("autoSwitchReview=badge should display pending count badge, got %q", stageBar)
	}

	// 2. "off": suppresses Review count badge AND does NOT auto-switch Stage.
	a.ade.autoSwitchReview = config.ADEAutoSwitchReviewOff
	a.onACPFileWritten(f2, "package a\n", true, "package a\n// edit 2\n", "SunBook Native")
	a.draw()
	if a.ade.stageTab != adeStageOverview {
		t.Fatalf("autoSwitchReview=off must not auto-switch Stage, got %q", a.ade.stageTab)
	}
	stageBarOff := screenRowText(a, a.ade.stageBarRect.Y)
	if strings.Contains(stageBarOff, "Review (") || strings.Contains(stageBarOff, "Rev(") {
		t.Fatalf("autoSwitchReview=off must suppress Review count badge, got %q", stageBarOff)
	}

	// 3. "auto" with stagePinned=true: keeps pinned Stage (Overview), does NOT switch.
	a.ade.autoSwitchReview = config.ADEAutoSwitchReviewAuto
	a.ade.stagePinned = true
	a.onACPFileWritten(f3, "package a\n", true, "package a\n// edit 3\n", "SunBook Native")
	a.draw()
	if a.ade.stageTab != adeStageOverview {
		t.Fatalf("autoSwitchReview=auto must respect stagePinned=true, got %q", a.ade.stageTab)
	}

	// 4. "auto" with stagePinned=false: automatically switches Stage to Review and activates Review view.
	a.ade.stagePinned = false
	a.onACPFileWritten(f4, "package a\n", true, "package a\n// edit 4\n", "SunBook Native")
	a.draw()
	if a.ade.stageTab != adeStageReview || !a.reviewingAgent() {
		t.Fatalf("autoSwitchReview=auto should switch Stage to Review and activate reviewingAgent, got stage=%q active=%v",
			a.ade.stageTab, a.reviewingAgent())
	}
}

func TestADEQuickUXFixesCtrlKMOverviewNavWorktreeDirAndCtrlQ(t *testing.T) {
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"shell":"/bin/sh"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	a, mt := testApp(t)
	a.cfg.FilePath = cfgPath
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()
	a.enterADEMode()
	lane1 := a.activeADELane()
	lane2, err := a.createADELane("Second", config.NativeAgentID, adeLaneShared, "", "", "")
	if err != nil {
		t.Fatalf("createADELane: %v", err)
	}
	a.setADEMuxLayout(adeMuxSplitH)
	a.focus = "acpInput"

	// 1. Ctrl+K M in ADE acpInput zooms/unzooms the active lane.
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyRune, "m", tcell.ModNone))
	if a.adeMux.zoomedLaneID != lane2.ID {
		t.Fatalf("expected Ctrl+K M in ADE acpInput to zoom lane %d, got %d", lane2.ID, a.adeMux.zoomedLaneID)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyRune, "m", tcell.ModNone))
	if a.adeMux.zoomedLaneID != 0 {
		t.Fatalf("expected second Ctrl+K M to unzoom, got %d", a.adeMux.zoomedLaneID)
	}

	// 2 & 3. Overview keyboard navigation selects items and Enter on a Changed File
	// jumps directly to that file in Agent Review.
	fA := filepath.Join(a.root, "alpha.go")
	fZ := filepath.Join(a.root, "zebra.go")
	a.onACPFileWritten(fA, "package a\n", true, "package a\n// alpha\n", "SunBook Native")
	a.onACPFileWritten(fZ, "package a\n", true, "package a\n// zebra\n", "SunBook Native")
	a.adeSetStage(adeStageOverview, true)
	a.draw()
	if len(a.ade.overviewNavHits) < 4 {
		t.Fatalf("expected interactive Overview hits (lanes + files + tools), got %d", len(a.ade.overviewNavHits))
	}
	targetIdx := -1
	for i, h := range a.ade.overviewNavHits {
		if h.Command == "review.open" && sameCanonicalPath(h.Path, fZ) {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		t.Fatalf("expected Overview hit for %s, got %+v", fZ, a.ade.overviewNavHits)
	}
	a.ade.overviewSelected = 0
	for i := 0; i < targetIdx; i++ {
		a.adeOverviewKey("down")
	}
	if a.ade.overviewSelected != targetIdx {
		t.Fatalf("expected overviewSelected=%d, got %d", targetIdx, a.ade.overviewSelected)
	}
	a.adeOverviewKey("enter")
	if !a.reviewingAgent() {
		t.Fatal("Enter on Overview Changed File did not open Agent Review")
	}
	rfSel, _ := a.reviewFileAt(a.agentReview.SelectedFile)
	if rfSel == nil || !sameCanonicalPath(rfSel.AbsPath, fZ) {
		t.Fatalf("expected Agent Review to jump directly to %s, got %+v", fZ, rfSel)
	}

	// 4. Settings Tab exposes ade.worktreeBaseDir and saves valid paths while rejecting "..".
	var wtEntry *settingsEntry
	for _, e := range a.buildSettingsEntries() {
		if e.ID == "adeWorktreeBaseDir" {
			ec := e
			wtEntry = &ec
			break
		}
	}
	if wtEntry == nil || wtEntry.ConfigKey != "ade.worktreeBaseDir" {
		t.Fatalf("expected adeWorktreeBaseDir entry in Settings Tab, got %+v", wtEntry)
	}
	a.setADEWorktreeBaseDir("../escape")
	if a.cfg.ADE.EffectiveWorktreeBaseDir() != config.DefaultADEWorktreeBaseDir {
		t.Fatalf("invalid traversal worktreeBaseDir must be rejected, got %q", a.cfg.ADE.EffectiveWorktreeBaseDir())
	}
	a.setADEWorktreeBaseDir("custom-wt")
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if loaded.ADE.EffectiveWorktreeBaseDir() != "custom-wt" {
		t.Fatalf("expected saved worktreeBaseDir=custom-wt, got %q", loaded.ADE.EffectiveWorktreeBaseDir())
	}

	// 5. Ctrl+Q works directly from acpInput in ADE mode without requiring F1 or exiting ADE.
	a.switchADELane(lane1.ID)
	a.focus = "acpInput"
	a.quit = false
	a.key(tcell.NewEventKey(tcell.KeyCtrlQ, "", tcell.ModCtrl))
	if !a.quit && a.modal == nil {
		t.Fatal("expected Ctrl+Q in ADE acpInput to invoke app.quit (exit or exit modal)")
	}
}
