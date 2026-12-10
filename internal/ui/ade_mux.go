package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/agent/harness"
	"sunbook/internal/config"
)

type adeLaneIsolation uint8

const (
	adeLaneShared adeLaneIsolation = iota
	adeLaneWorktree
)

type adeMuxLayout uint8

const (
	adeMuxFocused adeMuxLayout = iota
	adeMuxSplitH
	adeMuxSplitV
	adeMuxGrid
)

const (
	adeDefaultMaxLanes = 6
	adeMaxVisibleLanes = 4
)

type adePermRef struct {
	LaneID    int
	RequestID string
	permID    uint64
}

type adeLaneDivider struct {
	Axis   splitAxis // splitHorizontal (vertical bar │) or splitVertical (horizontal bar ─)
	Rect   rect
	Bounds rect
}

type adeLane struct {
	ID           int
	Title        string
	Isolation    adeLaneIsolation
	WorkRoot     string
	Branch       string
	BaseRef      string
	ACP          *acpState
	Review       *agentReviewState // nil for Shared lanes (reuse a.agentReview); non-nil for Worktree lanes
	BoundTermID  int
	Unread       bool
	LastActivity time.Time
	LastStage    adeStageTab

	// Transient per-frame layout rects (cleared in resetFrameHitboxes / clearADELayoutRects).
	TabRect  rect
	PaneRect rect
}

func (l *adeLane) effectiveRoot(fallback string) string {
	if l != nil && strings.TrimSpace(l.WorkRoot) != "" {
		return l.WorkRoot
	}
	return fallback
}

type adeMuxState struct {
	lanes          []*adeLane
	activeLaneID   int
	visibleLaneIDs []int // up to 4
	layout         adeMuxLayout
	splitRatioH    float64 // default 0.5
	splitRatioV    float64 // default 0.5
	zoomedLaneID   int
	nextLaneID     int
	maxLanes       int // default 6
	permOrder      []adePermRef

	// Transient per-frame geometry (cleared in resetFrameHitboxes / clearADELayoutRects).
	laneBarRect   rect
	laneDividers  []adeLaneDivider
	newLaneRect   rect
	newWtBtnR     rect
	broadcastBtnR rect
	layoutBtnR    rect
	zoomBtnR      rect

	// Divider double-click tracking.
	divClickTime time.Time
	divClickAxis splitAxis
}

func (m *adeMuxState) findLane(id int) *adeLane {
	if m == nil || id <= 0 {
		return nil
	}
	for _, l := range m.lanes {
		if l != nil && l.ID == id {
			return l
		}
	}
	return nil
}

func (m *adeMuxState) layoutCapacity() int {
	if m == nil {
		return 1
	}
	switch m.layout {
	case adeMuxSplitH, adeMuxSplitV:
		return 2
	case adeMuxGrid:
		return adeMaxVisibleLanes
	default:
		return 1
	}
}

func adeMuxLayoutLabel(l adeMuxLayout) string {
	switch l {
	case adeMuxSplitH:
		return "SplitH"
	case adeMuxSplitV:
		return "SplitV"
	case adeMuxGrid:
		return "Grid"
	default:
		return "Focused"
	}
}

func adeMuxLayoutFullName(l adeMuxLayout) string {
	switch l {
	case adeMuxSplitH:
		return "Split Horizontal"
	case adeMuxSplitV:
		return "Split Vertical"
	case adeMuxGrid:
		return "Grid (2×2)"
	default:
		return "Focused"
	}
}

func (a *App) newACPStateForAgent(agentID string) *acpState {
	autoCtx := a.cfg.AgentReview.EffectiveAutoAttachContext()
	st := &acpState{
		state:             acp.StateStopped,
		approvals:         acp.NewApprovalMemory(),
		permQueue:         acp.NewPermissionQueue(),
		execApproved:      make(map[string]time.Time),
		terms:             make(map[string]*acpManagedTerminal),
		autoFollow:        true,
		selectedBlock:     -1,
		historyIdx:        -1,
		attachActiveFile:  autoCtx,
		attachSelection:   autoCtx,
		attachDiagnostics: false,
	}
	agentID = strings.TrimSpace(agentID)
	switch {
	case agentID == "":
		st.agentID, st.agentName, st.agentCfg = a.resolveInitialAgent()
	case isNativeAgentID(agentID):
		st.agentID = config.NativeAgentID
		st.agentName = "SunBook Native"
	default:
		agents := a.cfg.Agents
		if len(agents) == 0 {
			agents = config.DefaultAgents()
		}
		if ag, ok := agents[agentID]; ok && !ag.Disabled && ag.Command != "" {
			st.agentID = agentID
			st.agentName = ag.EffectiveName(agentID)
			st.agentCfg = ag
		} else {
			st.agentID, st.agentName, st.agentCfg = a.resolveInitialAgent()
		}
	}
	if isNativeAgentID(st.agentID) {
		st.modes = harness.AvailableModes(a.cfg.NativeAgent.EffectiveMode())
		st.availableCommands = harness.AvailableCommands()
		a.withACPSession(st, a.syncNativeAgentIdleMetadata)
	}
	return st
}

// ensureADEMux lazily initializes a.adeMux wrapping the existing a.acp (or creating
// one via ensureACP) as Lane #1 so a.acp == a.activeADELane().ACP is always preserved.
func (a *App) ensureADEMux() *adeMuxState {
	if a.adeMux == nil {
		st := a.ensureACP()
		lane1 := &adeLane{
			ID:           1,
			Isolation:    adeLaneShared,
			ACP:          st,
			LastActivity: time.Now(),
		}
		a.adeMux = &adeMuxState{
			lanes:          []*adeLane{lane1},
			activeLaneID:   1,
			visibleLaneIDs: []int{1},
			layout:         adeMuxFocused,
			splitRatioH:    0.5,
			splitRatioV:    0.5,
			nextLaneID:     2,
			maxLanes:       a.cfg.ADE.EffectiveMaxActiveLanes(),
		}
		a.acp = lane1.ACP
		return a.adeMux
	}
	m := a.adeMux
	if m.maxLanes <= 0 {
		m.maxLanes = a.cfg.ADE.EffectiveMaxActiveLanes()
	}
	if m.splitRatioH < 0.2 || m.splitRatioH > 0.8 {
		m.splitRatioH = 0.5
	}
	if m.splitRatioV < 0.2 || m.splitRatioV > 0.8 {
		m.splitRatioV = 0.5
	}
	if len(m.lanes) == 0 {
		id := m.nextLaneID
		if id <= 0 {
			id = 1
		}
		m.nextLaneID = id + 1
		st := a.ensureACP()
		lane1 := &adeLane{
			ID:           id,
			Isolation:    adeLaneShared,
			ACP:          st,
			LastActivity: time.Now(),
		}
		m.lanes = []*adeLane{lane1}
		m.activeLaneID = id
		m.visibleLaneIDs = []int{id}
		m.zoomedLaneID = 0
		a.acp = lane1.ACP
		return m
	}
	if al := m.findLane(m.activeLaneID); al == nil {
		m.activeLaneID = m.lanes[0].ID
		a.acp = m.lanes[0].ACP
	} else if a.acp != al.ACP {
		// Re-establish invariant if a.acp drifted while outside withACPSession.
		a.acp = al.ACP
	}
	a.reconcileADEVisibleLanes()
	return m
}

// withACPSession temporarily projects st onto a.acp on the UI event loop, runs fn,
// and restores the previous a.acp unless fn explicitly switched the active ADE lane.
func (a *App) withACPSession(st *acpState, fn func()) {
	if fn == nil {
		return
	}
	if st == nil || a.acp == st {
		fn()
		return
	}
	prev := a.acp
	prevActiveID := 0
	if a.adeMux != nil {
		prevActiveID = a.adeMux.activeLaneID
	}
	a.acp = st
	defer func() {
		if a.adeMux != nil && a.adeMux.activeLaneID != prevActiveID {
			if al := a.activeADELane(); al != nil && al.ACP != nil {
				a.acp = al.ACP
			}
			return
		}
		if a.acp == st {
			a.acp = prev
		}
	}()
	fn()
}

func (a *App) reconcileADEVisibleLanes() {
	m := a.adeMux
	if m == nil || len(m.lanes) == 0 {
		return
	}
	capSlots := m.layoutCapacity()
	seen := make(map[int]bool, len(m.visibleLaneIDs)+1)
	cleaned := make([]int, 0, min(capSlots, len(m.lanes)))
	for _, id := range m.visibleLaneIDs {
		if !seen[id] && m.findLane(id) != nil {
			seen[id] = true
			cleaned = append(cleaned, id)
			if len(cleaned) >= capSlots {
				break
			}
		}
	}
	if m.activeLaneID > 0 && m.findLane(m.activeLaneID) != nil && !seen[m.activeLaneID] {
		if len(cleaned) >= capSlots {
			cleaned[len(cleaned)-1] = m.activeLaneID
		} else {
			cleaned = append(cleaned, m.activeLaneID)
		}
		seen[m.activeLaneID] = true
	}
	// Fill remaining visible slots with other available lanes for Split/Grid layouts.
	if len(cleaned) < capSlots {
		for _, l := range m.lanes {
			if len(cleaned) >= capSlots {
				break
			}
			if !seen[l.ID] {
				seen[l.ID] = true
				cleaned = append(cleaned, l.ID)
			}
		}
	}
	m.visibleLaneIDs = cleaned
	if m.zoomedLaneID != 0 && m.findLane(m.zoomedLaneID) == nil {
		m.zoomedLaneID = 0
	}
}

func (a *App) createADELane(title, agentID string, isolation adeLaneIsolation, workRoot, branch, baseRef string) (*adeLane, error) {
	if a.readOnly {
		return nil, fmt.Errorf("workspace is read-only")
	}
	m := a.ensureADEMux()
	if len(m.lanes) >= m.maxLanes {
		return nil, fmt.Errorf("maximum of %d agent lanes reached", m.maxLanes)
	}
	id := m.nextLaneID
	if id <= 0 {
		id = len(m.lanes) + 1
	}
	m.nextLaneID = id + 1

	st := a.newACPStateForAgent(agentID)
	st.open = a.inADEMode() || (a.acp != nil && a.acp.open)

	var rev *agentReviewState
	if isolation == adeLaneWorktree {
		rev = a.newAgentReviewState()
		if rev != nil && rev.Session != nil && strings.TrimSpace(workRoot) != "" {
			rev.Session.ID = strings.TrimSpace(workRoot)
		}
	}

	lane := &adeLane{
		ID:           id,
		Title:        strings.TrimSpace(title),
		Isolation:    isolation,
		WorkRoot:     strings.TrimSpace(workRoot),
		Branch:       strings.TrimSpace(branch),
		BaseRef:      strings.TrimSpace(baseRef),
		ACP:          st,
		Review:       rev,
		LastActivity: time.Now(),
	}
	m.lanes = append(m.lanes, lane)

	// Place the new lane into visible slots without losing the prior active lane in Split/Grid.
	capSlots := m.layoutCapacity()
	if capSlots == 1 {
		m.visibleLaneIDs = []int{id}
	} else if len(m.visibleLaneIDs) < capSlots {
		m.visibleLaneIDs = append(m.visibleLaneIDs, id)
	} else if len(m.visibleLaneIDs) > 0 {
		// Replace the last non-active slot so the newly created lane is immediately visible.
		replaced := false
		for i := len(m.visibleLaneIDs) - 1; i >= 0; i-- {
			if m.visibleLaneIDs[i] != m.activeLaneID {
				m.visibleLaneIDs[i] = id
				replaced = true
				break
			}
		}
		if !replaced {
			m.visibleLaneIDs[len(m.visibleLaneIDs)-1] = id
		}
	}

	a.switchADELane(id)
	a.syncDaemonState(false)
	return lane, nil
}

func (a *App) switchADELane(id int) bool {
	m := a.ensureADEMux()
	target := m.findLane(id)
	if target == nil || target.ACP == nil {
		return false
	}
	prevLane := m.findLane(m.activeLaneID)
	if a.inADEMode() && a.ade != nil && prevLane != nil && !a.ade.stagePinned {
		prevLane.LastStage = a.ade.stageTab
	}
	a.closeACPDropdown()

	m.activeLaneID = target.ID
	a.acp = target.ACP
	target.Unread = false
	if a.inADEMode() {
		target.ACP.open = true
	}
	if m.zoomedLaneID != 0 {
		m.zoomedLaneID = target.ID
	}

	// Ensure target.ID is present in visibleLaneIDs while preserving existing slot order
	// when clicking between already-visible lanes in Split/Grid.
	alreadyVisible := false
	for _, vid := range m.visibleLaneIDs {
		if vid == target.ID {
			alreadyVisible = true
			break
		}
	}
	if !alreadyVisible {
		capSlots := m.layoutCapacity()
		if capSlots <= 1 || len(m.visibleLaneIDs) == 0 {
			m.visibleLaneIDs = []int{target.ID}
		} else if len(m.visibleLaneIDs) < capSlots {
			m.visibleLaneIDs = append(m.visibleLaneIDs, target.ID)
		} else {
			m.visibleLaneIDs[len(m.visibleLaneIDs)-1] = target.ID
		}
	}
	a.reconcileADEVisibleLanes()

	// Keep active Review lane filter synchronized when filtered to current lane.
	if a.agentReview != nil && a.agentReview.LaneFilterID > 0 && a.agentReview.LaneFilterID != target.ID {
		a.agentReview.LaneFilterID = target.ID
		if a.agentReview.Active {
			a.rebuildReviewRows()
			a.clampReviewSelection()
		}
	}

	// Restore target lane's remembered stage when Right Stage is not pinned.
	if a.inADEMode() && a.ade != nil && !a.ade.stagePinned {
		if target.LastStage != "" && target.LastStage != a.ade.stageTab {
			a.adeSetStage(target.LastStage, false)
		} else if a.ade.stageOpen && a.ade.stageTab == adeStageTerminal {
			// Even when both lanes are on the Terminal stage, rebind the visible
			// terminal pane to the target lane's PTY without restarting any shell.
			p := a.ensureADETerminalPane()
			a.startADETerminalInPane(p)
		}
	}

	if a.sidebar && a.sidebarView == "Sessions" {
		a.refreshADESessionsAsync(false)
	}

	a.invalidate()
	return true
}

func (a *App) resetLaneTranscript(lane *adeLane) {
	if lane == nil || lane.ACP == nil {
		return
	}
	st := lane.ACP
	st.blocks = nil
	st.transcriptSize = 0
	st.scrollTop = 0
	st.autoFollow = true
	st.selectedBlock = -1
	st.blockHits = nil
	st.chipHits = nil
	st.quickHits = nil
	st.renderedLines = nil
	st.renderedWidth = 0
	st.renderedSig = 0
	st.renderedSeq++
	st.pendingClick = nil
	st.input = ""
	st.inputCursor = 0
	st.inputScroll = 0
	st.pinnedChips = nil
	st.mentionOpen = false
	st.mentionItems = nil
	st.lastError = ""
	st.stderrTail = ""
	lane.Unread = false
	lane.LastActivity = time.Now()
}

func (a *App) closeADELane(id int, force bool) {
	m := a.ensureADEMux()
	idx := -1
	var target *adeLane
	for i, l := range m.lanes {
		if l.ID == id {
			idx = i
			target = l
			break
		}
	}
	if target == nil {
		return
	}

	// Refuse closing the last remaining lane; reset to a fresh session instead.
	if len(m.lanes) <= 1 {
		if target.ACP != nil && target.ACP.turnActive && !force {
			a.choose("Reset running "+a.laneDisplayName(target)+"?", []item{
				{Label: "Reset Session", Detail: "Cancel running turn and start fresh", Action: func() {
					a.closeADELane(id, true)
				}},
				{Label: "Cancel"},
			})
			return
		}
		a.withACPSession(target.ACP, func() {
			a.saveACPSessionSnapshot()
			a.stopACPSession(true)
		})
		a.removeAllADEPermissionsForLane(target.ID)
		a.resetLaneTranscript(target)
		a.notify("Reset " + a.laneDisplayName(target))
		a.invalidate()
		a.syncDaemonState(false)
		return
	}

	if target.ACP != nil && target.ACP.turnActive && !force {
		a.choose("Close running "+a.laneDisplayName(target)+"?", []item{
			{Label: "Close & Stop Lane", Detail: "Cancel running turn and close lane", Action: func() {
				a.closeADELane(id, true)
			}},
			{Label: "Cancel"},
		})
		return
	}

	label := a.laneDisplayName(target)
	a.withACPSession(target.ACP, func() {
		a.saveACPSessionSnapshot()
		a.stopACPSession(true)
	})
	a.removeAllADEPermissionsForLane(target.ID)

	m.lanes = append(m.lanes[:idx], m.lanes[idx+1:]...)
	filteredVis := m.visibleLaneIDs[:0]
	for _, vid := range m.visibleLaneIDs {
		if vid != id {
			filteredVis = append(filteredVis, vid)
		}
	}
	m.visibleLaneIDs = filteredVis
	if m.zoomedLaneID == id {
		m.zoomedLaneID = 0
	}
	if len(m.lanes) <= 1 && m.layout != adeMuxFocused {
		m.layout = adeMuxFocused
		m.zoomedLaneID = 0
	}
	if m.activeLaneID == id && len(m.lanes) > 0 {
		nextIdx := min(idx, len(m.lanes)-1)
		a.switchADELane(m.lanes[nextIdx].ID)
	} else {
		a.reconcileADEVisibleLanes()
	}
	a.notify("Closed " + label)
	a.invalidate()
	a.syncDaemonState(false)
}

func (a *App) cycleADEMuxLayout() {
	m := a.ensureADEMux()
	next := (m.layout + 1) % 4
	a.setADEMuxLayout(next)
}

func (a *App) setADEMuxLayout(layout adeMuxLayout) {
	m := a.ensureADEMux()
	m.zoomedLaneID = 0
	if layout != adeMuxFocused && len(m.lanes) < 2 {
		if !a.readOnly {
			prevActive := m.activeLaneID
			if newLane, err := a.createADELane("", "", adeLaneShared, "", "", ""); err == nil && newLane != nil {
				// Keep lane 1 in slot 0 and the newly created lane 2 in slot 1.
				m.visibleLaneIDs = []int{prevActive, newLane.ID}
			}
		}
	}
	m.layout = layout
	a.reconcileADEVisibleLanes()
	for _, l := range a.effectiveVisibleADELanes() {
		if l.ACP != nil && a.inADEMode() {
			l.ACP.open = true
		}
	}
	a.notify("ADE Layout: " + adeMuxLayoutFullName(layout))
	a.invalidate()
}

func (a *App) toggleADELaneZoom() {
	m := a.ensureADEMux()
	if m.layout == adeMuxFocused {
		a.notify("Lane zoom applies in Split or Grid layout")
		return
	}
	if m.zoomedLaneID != 0 {
		m.zoomedLaneID = 0
		a.notify("Restored " + adeMuxLayoutFullName(m.layout) + " layout")
	} else {
		m.zoomedLaneID = m.activeLaneID
		a.notify("Maximized " + a.laneDisplayName(a.activeADELane()))
	}
	a.invalidate()
}

func (a *App) broadcastADEPrompt(laneIDs []int, prompt string) {
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return
	}
	m := a.ensureADEMux()
	targets := laneIDs
	if len(targets) == 0 {
		targets = make([]int, 0, len(m.lanes))
		for _, l := range m.lanes {
			targets = append(targets, l.ID)
		}
	}
	sent := 0
	for _, id := range targets {
		lane := m.findLane(id)
		if lane == nil || lane.ACP == nil {
			continue
		}
		a.withACPSession(lane.ACP, func() {
			lane.ACP.input = prompt
			lane.ACP.inputCursor = len(prompt)
			a.sendACPPrompt()
		})
		sent++
	}
	if sent > 0 {
		a.notify(fmt.Sprintf("Broadcast prompt to %d lane(s)", sent))
	}
	a.invalidate()
}

func (a *App) allACPLanes() []*adeLane {
	if a.adeMux != nil && len(a.adeMux.lanes) > 0 {
		return a.adeMux.lanes
	}
	if a.acp != nil {
		return []*adeLane{{
			ID:        1,
			Isolation: adeLaneShared,
			ACP:       a.acp,
		}}
	}
	return nil
}

func (a *App) activeADELane() *adeLane {
	if a.adeMux == nil || len(a.adeMux.lanes) == 0 {
		return nil
	}
	if l := a.adeMux.findLane(a.adeMux.activeLaneID); l != nil {
		return l
	}
	return a.adeMux.lanes[0]
}

func (a *App) findADELane(id int) *adeLane {
	if a.adeMux == nil {
		return nil
	}
	return a.adeMux.findLane(id)
}

func (a *App) laneForACPState(st *acpState) *adeLane {
	if st == nil || a.adeMux == nil {
		return nil
	}
	for _, l := range a.adeMux.lanes {
		if l != nil && l.ACP == st {
			return l
		}
	}
	return nil
}

func shortADEAgentLabel(name string) string {
	name = strings.TrimSpace(name)
	switch name {
	case "", "SunBook Native":
		return "Native"
	case "Claude Code":
		return "Claude"
	default:
		return name
	}
}

func (a *App) laneDisplayName(l *adeLane) string {
	if l == nil {
		return "Lane"
	}
	if strings.TrimSpace(l.Title) != "" {
		return fmt.Sprintf("Lane #%d (%s)", l.ID, strings.TrimSpace(l.Title))
	}
	if l.ACP != nil && strings.TrimSpace(l.ACP.agentName) != "" {
		return fmt.Sprintf("Lane #%d (%s)", l.ID, strings.TrimSpace(l.ACP.agentName))
	}
	return fmt.Sprintf("Lane #%d", l.ID)
}

func (a *App) laneTabLabel(l *adeLane) string {
	if l == nil {
		return "Lane"
	}
	name := strings.TrimSpace(l.Title)
	if name == "" && l.ACP != nil {
		name = shortADEAgentLabel(l.ACP.agentName)
	}
	if name == "" {
		name = "Agent"
	}
	lbl := fmt.Sprintf("#%d %s", l.ID, name)
	if l.Isolation == adeLaneWorktree && l.Branch != "" {
		lbl += " ⎇" + l.Branch
	}
	return lbl
}

func (a *App) effectiveVisibleADELanes() []*adeLane {
	if a.adeMux == nil || len(a.adeMux.lanes) == 0 {
		return nil
	}
	m := a.adeMux
	if m.zoomedLaneID != 0 {
		if zl := m.findLane(m.zoomedLaneID); zl != nil {
			return []*adeLane{zl}
		}
	}
	a.reconcileADEVisibleLanes()
	capSlots := m.layoutCapacity()
	out := make([]*adeLane, 0, min(capSlots, len(m.visibleLaneIDs)))
	for _, id := range m.visibleLaneIDs {
		if l := m.findLane(id); l != nil {
			out = append(out, l)
			if len(out) >= capSlots {
				break
			}
		}
	}
	if len(out) == 0 {
		if al := a.activeADELane(); al != nil {
			out = append(out, al)
		}
	}
	return out
}

func (a *App) acpRunningLaneCount() int {
	n := 0
	for _, l := range a.allACPLanes() {
		if l.ACP != nil && (l.ACP.turnActive || l.ACP.state.Busy()) {
			n++
		}
	}
	return n
}

func (a *App) acpLaneCount() int {
	if a.adeMux != nil && len(a.adeMux.lanes) > 0 {
		return len(a.adeMux.lanes)
	}
	if a.acp != nil {
		return 1
	}
	return 0
}

func (a *App) stopAllADELanes(keepFirst bool) {
	a.stopAllADELanesInternal(keepFirst, false)
}

func (a *App) stopAllADELanesSync(keepFirst bool) {
	a.stopAllADELanesInternal(keepFirst, true)
}

func (a *App) stopAllADELanesInternal(keepFirst, syncClose bool) {
	if a.adeMux == nil {
		a.stopACPSessionInternal(true, syncClose)
		return
	}
	m := a.adeMux
	for _, l := range m.lanes {
		if l == nil || l.ACP == nil {
			continue
		}
		if l.ACP.nativeHost != nil {
			l.ACP.nativeHost.readOnly.Store(a.readOnly)
		}
		a.withACPSession(l.ACP, func() {
			a.stopACPSessionInternal(true, syncClose)
		})
	}
	m.permOrder = nil
	if keepFirst && len(m.lanes) > 0 {
		first := m.lanes[0]
		m.lanes = []*adeLane{first}
		m.activeLaneID = first.ID
		m.visibleLaneIDs = []int{first.ID}
		m.layout = adeMuxFocused
		m.zoomedLaneID = 0
		a.acp = first.ACP
		return
	}
	if al := a.activeADELane(); al != nil && al.ACP != nil {
		a.acp = al.ACP
	}
	a.adeMux = nil
}

// --- Cross-lane permission FIFO ordering & activity helpers ---

func (a *App) recordADEPermissionEnqueued(st *acpState, permID uint64) {
	if st == nil || permID == 0 || a.adeMux == nil {
		return
	}
	lane := a.laneForACPState(st)
	if lane == nil {
		return
	}
	reqID := strconv.FormatUint(permID, 10)
	for _, existing := range a.adeMux.permOrder {
		if existing.LaneID == lane.ID && existing.permID == permID {
			return
		}
	}
	a.adeMux.permOrder = append(a.adeMux.permOrder, adePermRef{
		LaneID:    lane.ID,
		RequestID: reqID,
		permID:    permID,
	})
}

func (a *App) removeADEPermissionOrder(st *acpState, permID uint64) {
	if a.adeMux == nil || len(a.adeMux.permOrder) == 0 {
		return
	}
	lane := a.laneForACPState(st)
	laneID := 0
	if lane != nil {
		laneID = lane.ID
	}
	kept := a.adeMux.permOrder[:0]
	for _, ref := range a.adeMux.permOrder {
		if (laneID == 0 || ref.LaneID == laneID) && ref.permID == permID {
			continue
		}
		kept = append(kept, ref)
	}
	a.adeMux.permOrder = kept
}

func (a *App) removeAllADEPermissionsForLane(laneID int) {
	if a.adeMux == nil || len(a.adeMux.permOrder) == 0 {
		return
	}
	kept := a.adeMux.permOrder[:0]
	for _, ref := range a.adeMux.permOrder {
		if ref.LaneID == laneID {
			continue
		}
		kept = append(kept, ref)
	}
	a.adeMux.permOrder = kept
}

func (a *App) touchADELaneActivity(st *acpState, markUnread bool) {
	if st == nil || a.adeMux == nil {
		return
	}
	lane := a.laneForACPState(st)
	if lane == nil {
		return
	}
	lane.LastActivity = time.Now()
	if markUnread && lane.ID != a.adeMux.activeLaneID {
		lane.Unread = true
	}
	if markUnread && !st.turnActive {
		a.markADESessionsDirty()
	}
}

// toggleADELaneInSplit adds or removes laneID from visible Split/Grid slots,
// auto-switching from Focused to SplitH when at least 2 lanes exist.
func (a *App) toggleADELaneInSplit(laneID int) {
	m := a.ensureADEMux()
	target := m.findLane(laneID)
	if target == nil {
		return
	}
	if len(m.lanes) < 2 {
		a.notify("Create a second lane to use Split/Grid view")
		return
	}
	m.zoomedLaneID = 0

	// If currently Focused, switch to SplitH pairing active lane and target lane.
	if m.layout == adeMuxFocused {
		m.layout = adeMuxSplitH
		if m.activeLaneID != laneID && m.findLane(m.activeLaneID) != nil {
			m.visibleLaneIDs = []int{m.activeLaneID, laneID}
		} else {
			otherID := 0
			for _, l := range m.lanes {
				if l != nil && l.ID != laneID {
					otherID = l.ID
					break
				}
			}
			if otherID != 0 {
				m.visibleLaneIDs = []int{laneID, otherID}
			} else {
				m.visibleLaneIDs = []int{laneID}
			}
		}
		a.reconcileADEVisibleLanes()
		for _, l := range a.effectiveVisibleADELanes() {
			if l.ACP != nil && a.inADEMode() {
				l.ACP.open = true
			}
		}
		a.notify("Split view: " + adeMuxLayoutFullName(m.layout))
		a.invalidate()
		return
	}

	// Check if laneID is currently in visibleLaneIDs.
	visIdx := -1
	for i, vid := range m.visibleLaneIDs {
		if vid == laneID {
			visIdx = i
			break
		}
	}

	if visIdx >= 0 {
		// Remove target from visible slots.
		remaining := make([]int, 0, len(m.visibleLaneIDs)-1)
		for _, vid := range m.visibleLaneIDs {
			if vid != laneID {
				remaining = append(remaining, vid)
			}
		}
		if len(remaining) <= 1 {
			m.layout = adeMuxFocused
			if len(remaining) == 1 {
				m.visibleLaneIDs = remaining
				if m.activeLaneID == laneID {
					a.switchADELane(remaining[0])
				}
			}
			a.reconcileADEVisibleLanes()
			a.notify("Removed " + a.laneDisplayName(target) + " from split · Focused view")
			a.invalidate()
			return
		}
		if m.layout == adeMuxGrid && len(remaining) == 2 {
			m.layout = adeMuxSplitH
		}
		m.visibleLaneIDs = remaining
		if m.activeLaneID == laneID {
			a.switchADELane(remaining[0])
		} else {
			a.reconcileADEVisibleLanes()
		}
		a.notify("Removed " + a.laneDisplayName(target) + " from split view")
		a.invalidate()
		return
	}

	// Add target into visible slots (upgrading Split -> Grid if >=3 lanes).
	if len(m.visibleLaneIDs) >= m.layoutCapacity() {
		if m.layout != adeMuxGrid {
			m.layout = adeMuxGrid
			m.visibleLaneIDs = append(m.visibleLaneIDs, laneID)
		} else if len(m.visibleLaneIDs) > 0 {
			// Replace last non-active slot in a full 4-slot grid.
			replaced := false
			for i := len(m.visibleLaneIDs) - 1; i >= 0; i-- {
				if m.visibleLaneIDs[i] != m.activeLaneID {
					m.visibleLaneIDs[i] = laneID
					replaced = true
					break
				}
			}
			if !replaced {
				m.visibleLaneIDs[len(m.visibleLaneIDs)-1] = laneID
			}
		}
	} else {
		m.visibleLaneIDs = append(m.visibleLaneIDs, laneID)
	}
	a.reconcileADEVisibleLanes()
	for _, l := range a.effectiveVisibleADELanes() {
		if l.ACP != nil && a.inADEMode() {
			l.ACP.open = true
		}
	}
	a.notify("Added " + a.laneDisplayName(target) + " to " + adeMuxLayoutFullName(m.layout))
	a.invalidate()
}

// checkSharedLaneWriteConflict detects when a Shared lane writes a file that
// another still-live lane currently owns with unaccepted pending hunks in a.agentReview.
func (a *App) checkSharedLaneWriteConflict(absPath string, writerLaneID int, writerLaneTitle string) string {
	if writerLaneID <= 0 || a.agentReview == nil || a.agentReview.Session == nil {
		return ""
	}
	if writer := a.findADELane(writerLaneID); writer != nil && writer.Isolation == adeLaneWorktree {
		return ""
	}
	canon := a.canonicalReviewPath(absPath)
	rf := a.agentReview.Session.FileByPath(canon)
	if rf == nil || !rf.Pending() || rf.LaneID <= 0 || rf.LaneID == writerLaneID {
		return ""
	}
	// Only flag when the previous owner lane is still alive in adeMux.
	owner := a.findADELane(rf.LaneID)
	if owner == nil {
		return ""
	}
	wName := strings.TrimSpace(writerLaneTitle)
	if wName == "" {
		wName = fmt.Sprintf("Lane #%d", writerLaneID)
	}
	oName := strings.TrimSpace(rf.LaneTitle)
	if oName == "" {
		oName = a.laneDisplayName(owner)
	}
	return fmt.Sprintf("Shared-lane write conflict on %s: %s wrote while %s still has pending unaccepted hunks", rf.RelPath, wName, oName)
}

// --- Command wrappers for lane navigation ---

func (a *App) adeNewSharedLane() {
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder before creating agent lanes")
		a.promptTrustFolder(a.root, true)
		return
	}
	lane, err := a.createADELane("", "", adeLaneShared, "", "", "")
	if err != nil {
		a.notify(err.Error())
		return
	}
	if a.inADEMode() {
		a.focus = "acpInput"
	}
	a.notify("Created " + a.laneDisplayName(lane))
}

func (a *App) adeCloseActiveLane() {
	if a.adeMux == nil {
		return
	}
	if al := a.activeADELane(); al != nil {
		a.closeADELane(al.ID, false)
	}
}

func (a *App) stepADELane(delta int) {
	m := a.ensureADEMux()
	if len(m.lanes) <= 1 {
		return
	}
	curIdx := 0
	for i, l := range m.lanes {
		if l.ID == m.activeLaneID {
			curIdx = i
			break
		}
	}
	nextIdx := (curIdx + delta%len(m.lanes) + len(m.lanes)) % len(m.lanes)
	a.switchADELane(m.lanes[nextIdx].ID)
	if a.inADEMode() {
		a.focus = "acpInput"
	}
}

func (a *App) adeSwitchLaneSlot(slot int) {
	if !a.inADEMode() {
		return
	}
	m := a.ensureADEMux()
	idx := slot - 1
	if idx < 0 || idx >= len(m.lanes) {
		return
	}
	a.switchADELane(m.lanes[idx].ID)
	a.focus = "acpInput"
}

func (a *App) currentACPCopyPaneID() int {
	if a.adeMux == nil {
		return 0
	}
	if l := a.laneForACPState(a.acp); l != nil {
		return l.ID
	}
	if al := a.activeADELane(); al != nil {
		return al.ID
	}
	return 0
}
