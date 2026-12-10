package ui

import (
	"context"
	"os"
	"os/exec"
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

func waitForUIUpdate(t *testing.T, a *App, timeout time.Duration, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		drainUIUpdates(a)
		if done() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	drainUIUpdates(a)
	if !done() {
		t.Fatalf("timed out after %v waiting for UI condition", timeout)
	}
}

func runGitCmdForTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=SunBook Test",
		"GIT_AUTHOR_EMAIL=test@sunbook.local",
		"GIT_COMMITTER_NAME=SunBook Test",
		"GIT_COMMITTER_EMAIL=test@sunbook.local",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTempGitRepoForADETest(t *testing.T, a *App) string {
	t.Helper()
	runGitCmdForTest(t, a.root, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(a.root, "README.md"), []byte("# test repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.root, ".gitignore"), []byte(".worktrees/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmdForTest(t, a.root, "add", "README.md", ".gitignore")
	runGitCmdForTest(t, a.root, "commit", "-m", "initial commit")
	a.git.Root = a.root
	a.readOnly = false
	return a.root
}

func TestADESessionsSidebarActivityBarFilterSwitchSplitAndTinyRectReset(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()

	configureMockNativeProvider(t, a, func(string) llm.Provider {
		return &adeStreamingMockProvider{reply: "ok"}
	})
	a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})

	// Seed a real saved Native Agent session in the isolated temp config dir.
	wsKey, sessDir, _ := a.agentHistoryPaths()
	store, err := harness.OpenSessionStore(sessDir, wsKey, "sess-auth-refactor")
	if err != nil {
		t.Fatalf("OpenSessionStore: %v", err)
	}
	if _, err := store.Append(harness.SessionNode{
		Kind:     harness.NodeMeta,
		Label:    "Refactor auth middleware",
		Provider: "anthropic",
		Model:    "claude-sonnet-4-5",
	}); err != nil {
		t.Fatalf("Append meta: %v", err)
	}
	if _, err := store.Append(harness.SessionNode{
		Kind: harness.NodeMessage,
		Message: &llm.Message{
			Role:  llm.RoleUser,
			Parts: []llm.ContentPart{{Type: "text", Text: "Audit token expiry handling"}},
		},
	}); err != nil {
		t.Fatalf("Append user: %v", err)
	}

	// IDE mode Activity Bar must NOT show activity.adeSessions.
	a.draw()
	for _, b := range a.buttons {
		if b.Command == "activity.adeSessions" {
			t.Fatalf("IDE Activity Bar should not expose activity.adeSessions")
		}
	}

	// Enter ADE mode on wide screen: Sessions sidebar opens by default and Activity Bar shows it.
	a.enterADEMode()
	if !a.sidebar || a.sidebarView != "Sessions" {
		t.Fatalf("expected ADE mode to open Sessions sidebar on wide terminal, got sidebar=%v view=%q", a.sidebar, a.sidebarView)
	}

	// Create a second lane so we can test switch & split from the sidebar.
	lane1 := a.activeADELane()
	lane2, err := a.createADELane("Docs Audit", config.NativeAgentID, adeLaneShared, "", "", "")
	if err != nil {
		t.Fatalf("createADELane: %v", err)
	}
	a.switchADELane(lane1.ID)

	// Wait for async saved history load to populate the sidebar.
	a.refreshADESessionsAsync(true)
	waitForUIUpdate(t, a, 3*time.Second, func() bool {
		ss := a.adeSessionsState()
		return !ss.loading && len(ss.nativeHistory) == 1
	})

	a.draw()
	foundActivityBtn := false
	for _, b := range a.buttons {
		if b.Command == "activity.adeSessions" {
			foundActivityBtn = true
			break
		}
	}
	if !foundActivityBtn {
		t.Fatalf("ADE Activity Bar should contain activity.adeSessions button")
	}

	ss := a.adeSessionsState()
	if ss.sessionFilterR.W <= 0 || ss.sessionListR.H <= 0 || len(ss.rowHits) == 0 {
		t.Fatalf("expected populated Sessions sidebar geometry, got filterR=%+v listR=%+v hits=%d", ss.sessionFilterR, ss.sessionListR, len(ss.rowHits))
	}

	// Verify rows include both active lanes and the saved Native history record.
	rows := a.adeSessionRows()
	var laneRows, histRows int
	var lane2RowIdx = -1
	for i, row := range rows {
		switch row.Kind {
		case adeSessionRowLane:
			laneRows++
			if row.LaneID == lane2.ID {
				lane2RowIdx = i
			}
		case adeSessionRowNativeHistory:
			histRows++
		}
	}
	if laneRows != 2 || histRows != 1 {
		t.Fatalf("expected 2 lane rows and 1 native history row, got lanes=%d history=%d", laneRows, histRows)
	}
	if lane2RowIdx < 0 {
		t.Fatalf("expected lane2 row in Sessions sidebar")
	}

	// Pressing 's' on lane2 in Sessions sidebar switches Focused -> SplitH.
	a.focus = "adeSessions"
	ss.selected = lane2RowIdx
	a.key(tcell.NewEventKey(tcell.KeyRune, "s", tcell.ModNone))
	if a.adeMux.layout != adeMuxSplitH {
		t.Fatalf("expected 's' in Sessions sidebar to switch layout to SplitH, got %v", a.adeMux.layout)
	}

	// Pressing Enter on lane2 switches active lane and focuses acpInput.
	a.focus = "adeSessions"
	ss.selected = lane2RowIdx
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if a.activeADELane().ID != lane2.ID {
		t.Fatalf("expected Enter to switch to lane %d, got %d", lane2.ID, a.activeADELane().ID)
	}
	if a.focus != "acpInput" {
		t.Fatalf("expected Enter on lane row to focus acpInput, got %q", a.focus)
	}

	// Inline filter narrows to matching saved history and hides non-matching lanes.
	a.focusADESessionsFilter()
	if a.focus != "adeSessionsFilter" {
		t.Fatalf("expected focus adeSessionsFilter, got %q", a.focus)
	}
	a.insertADESessionsFilter("auth")
	filtered := a.adeSessionRows()
	var filteredLanes, filteredHist int
	for _, row := range filtered {
		if row.Kind == adeSessionRowLane {
			filteredLanes++
		}
		if row.Kind == adeSessionRowNativeHistory {
			filteredHist++
		}
	}
	if filteredLanes != 0 || filteredHist != 1 {
		t.Fatalf("expected filter 'auth' to leave 0 lanes and 1 history row, got lanes=%d hist=%d", filteredLanes, filteredHist)
	}

	// Esc clears filter while remaining usable.
	a.key(tcell.NewEventKey(tcell.KeyEscape, "", tcell.ModNone))
	if ss.filter != "" {
		t.Fatalf("expected Esc to clear sessions filter, got %q", ss.filter)
	}

	// Tiny terminal (16x5) must cleanly zero all Sessions sidebar transient hitboxes.
	mt.SetSize(vt.Coord{X: 16, Y: 5})
	a.screen.Sync()
	a.draw()
	if ss.sessionFilterR != (rect{}) || ss.sessionListR != (rect{}) || len(ss.rowHits) != 0 {
		t.Fatalf("expected tiny 16x5 draw to zero Sessions sidebar rects, got filterR=%+v listR=%+v hits=%d", ss.sessionFilterR, ss.sessionListR, len(ss.rowHits))
	}
}

func TestADEWorktreeLaneLifecycleDirtyGuardAndMerge(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()
	repoRoot := initTempGitRepoForADETest(t, a)

	configureMockNativeProvider(t, a, func(string) llm.Provider {
		return &adeStreamingMockProvider{reply: "worktree ok"}
	})
	a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})

	// 1. Create an isolated Worktree lane asynchronously.
	var (
		mu         sync.Mutex
		created    *adeLane
		createErr  error
		createDone bool
	)
	a.adeCreateWorktreeLane("Fix Cache Bug", func(l *adeLane, err error) {
		mu.Lock()
		created = l
		createErr = err
		createDone = true
		mu.Unlock()
	})
	waitForUIUpdate(t, a, 15*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return createDone
	})
	if createErr != nil {
		t.Fatalf("adeCreateWorktreeLane failed: %v", createErr)
	}
	if created == nil || created.Isolation != adeLaneWorktree {
		t.Fatalf("expected adeLaneWorktree, got %+v", created)
	}
	if created.Branch != "ade/fix-cache-bug" {
		t.Fatalf("unexpected branch %q", created.Branch)
	}
	if created.WorkRoot == "" || !strings.Contains(filepath.ToSlash(created.WorkRoot), ".worktrees/ade-fix-cache-bug") {
		t.Fatalf("unexpected WorkRoot %q", created.WorkRoot)
	}
	if created.Review == nil || created.Review == a.agentReview {
		t.Fatalf("expected dedicated review state for worktree lane")
	}
	if !a.inADEMode() {
		t.Fatalf("expected creating worktree lane to enter ADE mode")
	}

	// 2. Make a committed change in the worktree branch and verify inspect + merge into main repo.
	wtFile := filepath.Join(created.WorkRoot, "feature.txt")
	if err := os.WriteFile(wtFile, []byte("from worktree lane\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmdForTest(t, created.WorkRoot, "add", "feature.txt")
	runGitCmdForTest(t, created.WorkRoot, "commit", "-m", "feat: add feature.txt in worktree")

	entries, err := inspectADEWorktrees(context.Background(), repoRoot)
	if err != nil {
		t.Fatalf("inspectADEWorktrees: %v", err)
	}
	var targetEntry adeWorktreeEntry
	found := false
	for _, ent := range entries {
		if adeSameWorktreePath(ent.Info.Path, created.WorkRoot) {
			targetEntry = ent
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected worktree %s in inspectADEWorktrees output", created.WorkRoot)
	}
	if !targetEntry.HasStatus || targetEntry.Status.Ahead != 1 || targetEntry.Status.Dirty {
		t.Fatalf("expected clean worktree ahead by 1, got %+v", targetEntry.Status)
	}

	var (
		mergeDone bool
		mergeErr  error
	)
	a.adeMergeWorktree(repoRoot, targetEntry, false, func(_ string, err error) {
		mu.Lock()
		mergeErr = err
		mergeDone = true
		mu.Unlock()
	})
	waitForUIUpdate(t, a, 15*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return mergeDone
	})
	if mergeErr != nil {
		t.Fatalf("adeMergeWorktree failed: %v", mergeErr)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "feature.txt")); err != nil {
		t.Fatalf("expected merged feature.txt in main repo: %v", err)
	}

	// 3. Make the worktree dirty and verify non-force remove fails closed and prompts Force Remove.
	if err := os.WriteFile(filepath.Join(created.WorkRoot, "uncommitted.tmp"), []byte("dirty"), 0o644); err != nil {
		t.Fatal(err)
	}
	var (
		rmDone bool
		rmErr  error
	)
	a.adeRemoveWorktree(repoRoot, created.WorkRoot, created.Branch, false, false, func(err error) {
		mu.Lock()
		rmErr = err
		rmDone = true
		mu.Unlock()
	})
	waitForUIUpdate(t, a, 15*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return rmDone
	})
	if rmErr == nil {
		t.Fatalf("expected non-force remove of dirty worktree to fail closed")
	}
	if a.modal == nil || !strings.Contains(a.modal.Title, "Uncommitted Changes") {
		t.Fatalf("expected Force Remove confirmation modal, got %+v", a.modal)
	}
	if a.findADELane(created.ID) == nil {
		t.Fatalf("lane must remain open when non-force worktree removal is blocked")
	}

	// 4. Force remove cleans up worktree directory and closes the associated ADE lane.
	a.closeModal(true)
	rmDone = false
	rmErr = nil
	a.adeRemoveWorktree(repoRoot, created.WorkRoot, created.Branch, true, true, func(err error) {
		mu.Lock()
		rmErr = err
		rmDone = true
		mu.Unlock()
	})
	waitForUIUpdate(t, a, 15*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return rmDone
	})
	if rmErr != nil {
		t.Fatalf("force adeRemoveWorktree failed: %v", rmErr)
	}
	if a.findADELane(created.ID) != nil {
		t.Fatalf("expected worktree lane %d to be closed after worktree removal", created.ID)
	}
	wts, err := gitservice.ListWorktrees(context.Background(), repoRoot)
	if err != nil {
		t.Fatalf("ListWorktrees: %v", err)
	}
	for _, wt := range wts {
		if adeSameWorktreePath(wt.Path, created.WorkRoot) {
			t.Fatalf("expected worktree %s to be removed from git worktree list", created.WorkRoot)
		}
	}
}

func TestADEBroadcastModalSubsetFanOutAndSplitLayout(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()

	var (
		mu        sync.Mutex
		providers []*adeStreamingMockProvider
	)
	configureMockNativeProvider(t, a, func(string) llm.Provider {
		p := &adeStreamingMockProvider{reply: "broadcast reply", delay: 15 * time.Millisecond}
		mu.Lock()
		providers = append(providers, p)
		mu.Unlock()
		return p
	})

	a.enterADEMode()
	a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})
	lane1 := a.activeADELane()

	// With only 1 lane, openADEBroadcastModal should offer creating a 2nd lane.
	a.openADEBroadcastModal()
	if a.modal == nil || len(a.modal.Items) == 0 || !strings.Contains(a.modal.Items[0].Label, "2nd") {
		t.Fatalf("expected <2 lanes broadcast prompt to offer creating 2nd lane, got %+v", a.modal)
	}
	a.closeModal(true)

	// Add 2 more lanes (total 3), stay in Focused layout.
	lane2, err := a.createADELane("Lane Two", config.NativeAgentID, adeLaneShared, "", "", "")
	if err != nil {
		t.Fatalf("create lane2: %v", err)
	}
	lane3, err := a.createADELane("Lane Three", config.NativeAgentID, adeLaneShared, "", "", "")
	if err != nil {
		t.Fatalf("create lane3: %v", err)
	}
	a.switchADELane(lane1.ID)
	a.adeMux.layout = adeMuxFocused

	// Open broadcast modal, toggle all off/on with Ctrl+A, then uncheck lane2 (index 1).
	a.openADEBroadcastModal()
	if a.modal == nil {
		t.Fatalf("expected broadcast modal to open")
	}
	bm, ok := a.modal.Content.(*adeBroadcastModal)
	if !ok {
		t.Fatalf("expected *adeBroadcastModal content, got %T", a.modal.Content)
	}
	if bm.checkedCount() != 3 {
		t.Fatalf("expected all 3 lanes initially checked, got %d", bm.checkedCount())
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlA, "", tcell.ModCtrl))
	if bm.checkedCount() != 0 {
		t.Fatalf("expected Ctrl+A to uncheck all lanes, got %d", bm.checkedCount())
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlA, "", tcell.ModCtrl))
	if bm.checkedCount() != 3 {
		t.Fatalf("expected second Ctrl+A to re-check all lanes, got %d", bm.checkedCount())
	}

	// Switch focus to lane list (Tab), move down to lane2, press Space to uncheck it.
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	a.modal.Selected = 1
	a.key(tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone))
	selected := bm.selectedLaneIDs()
	if len(selected) != 2 || selected[0] != lane1.ID || selected[1] != lane3.ID {
		t.Fatalf("expected selected lanes [%d, %d], got %v", lane1.ID, lane3.ID, selected)
	}

	// Type prompt and press Enter to broadcast only to lane1 and lane3.
	a.modal.Input = "Compare error handling strategies"
	a.modal.Cursor = len([]rune(a.modal.Input))
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))

	if a.modal != nil {
		t.Fatalf("expected broadcast modal to close on submit")
	}
	if a.adeMux.layout != adeMuxSplitH {
		t.Fatalf("expected broadcasting to 2 lanes from Focused to auto-switch to SplitH, got %v", a.adeMux.layout)
	}

	// Wait for lane1 and lane3 turns to finish.
	waitForUIUpdate(t, a, 5*time.Second, func() bool {
		return !lane1.ACP.turnActive && !lane3.ACP.turnActive &&
			len(lane1.ACP.blocks) >= 2 && len(lane3.ACP.blocks) >= 2
	})

	// Lane1 and Lane3 must have received the prompt; Lane2 must NOT have received it.
	hasPrompt := func(l *adeLane) bool {
		for _, blk := range l.ACP.blocks {
			if strings.Contains(blk.Text.String(), "Compare error handling strategies") {
				return true
			}
		}
		return false
	}
	if !hasPrompt(lane1) || !hasPrompt(lane3) {
		t.Fatalf("expected lane1 and lane3 to receive broadcast prompt")
	}
	if hasPrompt(lane2) {
		t.Fatalf("unchecked lane2 must NOT receive broadcast prompt")
	}
}
