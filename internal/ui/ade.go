package ui

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

type adeStageTab string

const (
	adeStageReview   adeStageTab = "review"
	adeStageCode     adeStageTab = "code"
	adeStageTerminal adeStageTab = "terminal"
	adeStageOverview adeStageTab = "overview"
)

const (
	adeDefaultAgentRatio = 0.52
	adeMinAgentRatio     = 0.25
	adeMaxAgentRatio     = 0.78
	adeNarrowThreshold   = 72
)

type adeStageTabHit struct {
	rect
	Tab   adeStageTab
	Label string
	Hint  string
}

type adeOverviewHit struct {
	rect
	Kind    string // "lane" | "file" | "diag" | "command"
	LaneID  int
	Path    string
	Line    int
	LineIdx int
	Command string
	Hint    string
}

type adeNarrowHit struct {
	rect
	Kind  string // "agent" | "stage"
	Stage adeStageTab
	Label string
}

type adeState struct {
	active      bool
	stageTab    adeStageTab
	stageOpen   bool
	stagePinned bool
	agentRatio  float64 // default 0.52, clamped [0.25, 0.78]

	// IDE snapshot captured when entering ADE mode, restored verbatim on exit.
	savedSidebar     bool
	savedSidebarView string
	savedPanelVis    bool
	savedPanel       string
	savedACPOpen     bool
	savedACPMax      bool
	savedZen         bool
	hasIDESnapshot   bool

	// ADE preferences remembered across IDE <-> ADE switches.
	adeSidebar       bool
	adeSidebarView   string
	hasADEPrefs      bool
	autoSwitchReview string // default "badge"
	narrowFocusStage bool

	// Overview scroll & hitboxes.
	overviewTop      int
	overviewTotal    int
	overviewSelected int
	overviewHits     []adeOverviewHit
	overviewNavHits  []adeOverviewHit

	// Sessions & Lanes sidebar state (rects cleared in clearADELayoutRects / resetADEFrameHitboxes).
	sessions adeSessionsSidebarState

	// Optional Wave 2 hook for custom Overview renderer.
	adeOverviewCustomRenderer func(*App, rect)

	// Per-frame transient rects (cleared in clearADELayoutRects / resetADEFrameHitboxes).
	stageBarRect     rect
	stageBodyRect    rect
	stageDividerRect rect
	stageTabHits     []adeStageTabHit
	stagePinRect     rect
	stageCloseRect   rect
	overviewRect     rect
	narrowBarRect    rect
	narrowHits       []adeNarrowHit
	modeToggleIDE    rect
	modeToggleADE    rect

	// Work area bounds remembered for divider dragging.
	workBounds        rect
	stageDivClickTime time.Time
}

func clampADEAgentRatio(r float64) float64 {
	if r < adeMinAgentRatio {
		return adeMinAgentRatio
	}
	if r > adeMaxAgentRatio {
		return adeMaxAgentRatio
	}
	return r
}

func adeStageLabel(tab adeStageTab) string {
	switch tab {
	case adeStageReview:
		return "Review"
	case adeStageCode:
		return "Code"
	case adeStageTerminal:
		return "Terminal"
	default:
		return "Overview"
	}
}

func (a *App) ensureADE() *adeState {
	if a.ade == nil {
		a.ade = &adeState{
			stageTab:         adeStageOverview,
			stageOpen:        true,
			agentRatio:       adeDefaultAgentRatio,
			autoSwitchReview: "badge",
		}
	}
	if a.ade.agentRatio < adeMinAgentRatio || a.ade.agentRatio > adeMaxAgentRatio {
		a.ade.agentRatio = adeDefaultAgentRatio
	}
	if a.ade.autoSwitchReview == "" {
		a.ade.autoSwitchReview = "badge"
	}
	if a.ade.stageTab == "" {
		a.ade.stageTab = adeStageOverview
	}
	return a.ade
}

func (a *App) inADEMode() bool {
	return a.ade != nil && a.ade.active
}

func (a *App) toggleADEMode() {
	if a.inADEMode() {
		a.exitADEMode()
	} else {
		a.enterADEMode()
	}
}

func (a *App) enterADEMode() {
	if a.inADEMode() {
		a.focus = "acpInput"
		a.invalidate()
		return
	}
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder to enter ADE Mode")
		a.promptTrustFolder(a.root, true)
		return
	}
	ade := a.ensureADE()

	// Snapshot IDE layout verbatim so exitADEMode restores it identically.
	ade.savedSidebar = a.sidebar
	ade.savedSidebarView = a.sidebarView
	ade.savedPanelVis = a.panelVisible
	ade.savedPanel = a.panel
	ade.savedACPOpen = a.acp != nil && a.acp.open
	ade.savedACPMax = a.acp != nil && a.acp.maximized
	ade.savedZen = a.zen
	ade.hasIDESnapshot = true

	// Temporarily leave Zen while in ADE so top chrome & status bar remain accessible.
	if a.zen {
		a.zen = false
	}

	// Apply ADE sidebar preferences (default to Sessions sidebar when terminal >= 115 cols).
	w, _ := a.screen.Size()
	if ade.hasADEPrefs {
		a.sidebar = ade.adeSidebar
		if ade.adeSidebarView != "" {
			a.sidebarView = ade.adeSidebarView
		} else {
			a.sidebarView = "Sessions"
		}
	} else {
		a.sidebarView = "Sessions"
		ade.adeSidebarView = "Sessions"
		a.sidebar = a.cfg.ADE.EffectiveShowSessionsSidebar() && w >= 115
		ade.adeSidebar = a.sidebar
	}
	if a.sidebar && a.sidebarView == "Sessions" {
		a.refreshADESessionsAsync(false)
	}

	a.drag = ""
	a.dragDivider = nil
	a.tabDrag = nil
	a.scrollDrag = nil
	a.closeACPDropdown()

	m := a.ensureADEMux()
	if a.acp != nil {
		a.acp.open = true
		a.acp.maximized = false
	}
	for _, l := range a.effectiveVisibleADELanes() {
		if l.ACP != nil {
			l.ACP.open = true
			l.ACP.maximized = false
		}
	}
	_ = m

	ade.active = true
	ade.stageOpen = true
	ade.narrowFocusStage = false

	// Smart initial Stage: surface pending review diffs immediately (unless
	// autoSwitchReview is "off"), otherwise last/default overview.
	if ade.autoSwitchReview != config.ADEAutoSwitchReviewOff && a.reviewSummary().PendingFiles > 0 {
		ade.stageTab = adeStageReview
		st := a.ensureAgentReview()
		st.Active = true
		a.syncReviewDocsWithOpenBuffers()
		a.rebuildReviewRows()
		a.clampReviewSelection()
	} else if ade.stageTab == "" {
		ade.stageTab = adeStageOverview
	} else if ade.stageTab == adeStageReview && a.agentReview != nil {
		a.agentReview.Active = false
	}

	a.focus = "acpInput"
	a.updateWindowTitle()
	a.syncDaemonState(false)
	a.notify("ADE Mode · Alt+Shift+A or Ctrl+K A to return to IDE Mode")
	a.invalidate()
}

func (a *App) exitADEMode() {
	if !a.inADEMode() {
		return
	}
	ade := a.ade
	ade.adeSidebar = a.sidebar
	ade.adeSidebarView = a.sidebarView
	ade.hasADEPrefs = true

	// Safely finish any in-place Review edit before returning to IDE buffers.
	a.exitReviewInlineEdit()
	if a.agentReview != nil {
		a.agentReview.Active = false
	}

	a.drag = ""
	a.dragDivider = nil
	a.tabDrag = nil
	a.scrollDrag = nil
	a.closeACPDropdown()

	ade.active = false

	if ade.hasIDESnapshot {
		a.zen = ade.savedZen
		a.sidebar = ade.savedSidebar
		if ade.savedSidebarView != "" {
			a.sidebarView = ade.savedSidebarView
		} else if a.sidebarView == "Sessions" {
			a.sidebarView = "Explorer"
		}
		a.panelVisible = ade.savedPanelVis
		if ade.savedPanel != "" {
			a.panel = ade.savedPanel
		}
		for _, pp := range a.panelPanes() {
			pp.Hidden = !a.panelVisible
		}
		a.lastMirroredPanelVis = a.panelVisible
		a.lastMirroredPanel = a.panel
		if a.acp != nil {
			a.acp.open = ade.savedACPOpen
			a.acp.maximized = ade.savedACPMax
		}
	}
	if a.sidebarView == "Sessions" {
		a.sidebarView = "Explorer"
	}

	a.clearADELayoutRects()
	a.focus = a.activeEditorPaneFocus()
	a.updateWindowTitle()
	a.syncDaemonState(false)
	a.notify("IDE Mode · background agent sessions kept running")
	a.invalidate()
}

func (a *App) resetADEForWorkspaceSwitch(readOnly bool) {
	if a.ade == nil {
		return
	}
	a.ade.overviewTop = 0
	a.ade.overviewTotal = 0
	a.ade.overviewSelected = 0
	a.ade.overviewHits = a.ade.overviewHits[:0]
	a.ade.overviewNavHits = a.ade.overviewNavHits[:0]
	a.ade.stageTabHits = a.ade.stageTabHits[:0]
	a.ade.narrowHits = a.ade.narrowHits[:0]
	a.ade.narrowFocusStage = false
	a.ade.sessions.resetForWorkspaceSwitch()
	a.clearADELayoutRects()
	if readOnly && a.ade.active {
		a.exitADEMode()
	} else if a.ade.active {
		// Re-seed Lane #1 wrapping the fresh workspace ACP state.
		a.ensureADEMux()
		if a.acp != nil {
			a.acp.open = true
			a.acp.maximized = false
		}
		if a.ade.stageTab == adeStageReview {
			a.ade.stageTab = adeStageOverview
		}
		a.focus = "acpInput"
	}
}

func (a *App) clearADELayoutRects() {
	if a.ade != nil {
		a.ade.stageBarRect = rect{}
		a.ade.stageBodyRect = rect{}
		a.ade.stageDividerRect = rect{}
		a.ade.overviewRect = rect{}
		a.ade.narrowBarRect = rect{}
		a.ade.workBounds = rect{}
		a.ade.stageTabHits = a.ade.stageTabHits[:0]
		a.ade.stagePinRect = rect{}
		a.ade.stageCloseRect = rect{}
		a.ade.overviewHits = a.ade.overviewHits[:0]
		a.ade.overviewNavHits = a.ade.overviewNavHits[:0]
		a.ade.narrowHits = a.ade.narrowHits[:0]
		a.ade.modeToggleIDE = rect{}
		a.ade.modeToggleADE = rect{}
		a.ade.sessions.clearFrameRects()
	}
	if a.adeMux != nil {
		a.adeMux.laneBarRect = rect{}
		a.adeMux.laneDividers = a.adeMux.laneDividers[:0]
		a.adeMux.newLaneRect = rect{}
		a.adeMux.newWtBtnR = rect{}
		a.adeMux.broadcastBtnR = rect{}
		a.adeMux.layoutBtnR = rect{}
		a.adeMux.zoomBtnR = rect{}
		for _, l := range a.adeMux.lanes {
			if l == nil {
				continue
			}
			l.TabRect = rect{}
			l.PaneRect = rect{}
			if l.ACP != nil {
				clearACPLayoutRects(l.ACP)
			}
		}
	}
}

func clearACPLayoutRects(st *acpState) {
	if st == nil {
		return
	}
	st.panelRect = rect{}
	st.dividerRect = rect{}
	st.headerRect = rect{}
	st.bodyRect = rect{}
	st.activityRect = rect{}
	st.composerRect = rect{}
	st.inputRect = rect{}
	st.mentionRect = rect{}
	st.blockHits = st.blockHits[:0]
	st.chipHits = st.chipHits[:0]
	st.quickHits = st.quickHits[:0]
	if st.dropdown != nil {
		st.dropdown.Rect = rect{}
		st.dropdown.List = rect{}
	}
}

func (a *App) resetADEFrameHitboxes() {
	if a.ade != nil {
		a.ade.stageTabHits = a.ade.stageTabHits[:0]
		a.ade.stagePinRect = rect{}
		a.ade.stageCloseRect = rect{}
		a.ade.overviewHits = a.ade.overviewHits[:0]
		a.ade.overviewNavHits = a.ade.overviewNavHits[:0]
		a.ade.narrowHits = a.ade.narrowHits[:0]
		a.ade.modeToggleIDE = rect{}
		a.ade.modeToggleADE = rect{}
		a.ade.sessions.clearFrameRects()
	}
	if a.adeMux != nil {
		a.adeMux.newLaneRect = rect{}
		a.adeMux.newWtBtnR = rect{}
		a.adeMux.broadcastBtnR = rect{}
		a.adeMux.layoutBtnR = rect{}
		a.adeMux.zoomBtnR = rect{}
		for _, l := range a.adeMux.lanes {
			if l == nil {
				continue
			}
			l.TabRect = rect{}
			if l.ACP != nil && l.ACP.dropdown != nil {
				l.ACP.dropdown.Rect = rect{}
				l.ACP.dropdown.List = rect{}
			}
		}
	}
}

// --- Stage Management ---

func (a *App) adeCommandStage(tab adeStageTab) {
	if !a.inADEMode() {
		if a.readOnly {
			a.promptTrustFolder(a.root, true)
			return
		}
		a.enterADEMode()
		if !a.inADEMode() {
			return
		}
	}
	a.adeSetStage(tab, true)
}

func (a *App) adeEnsureStage(tab adeStageTab) {
	if !a.inADEMode() {
		return
	}
	ade := a.ensureADE()
	if a.focus == "agentReviewEdit" && tab != adeStageReview {
		a.exitReviewInlineEdit()
	}
	ade.stageOpen = true
	ade.stageTab = tab
	ade.narrowFocusStage = true
	if !ade.stagePinned {
		if l := a.activeADELane(); l != nil {
			l.LastStage = tab
		}
	}
	if tab != adeStageReview && a.agentReview != nil {
		a.agentReview.Active = false
	}
	a.invalidate()
}

// handleADENewPendingReview applies ade.autoSwitchReview when newly pending
// review files arrive while in ADE Mode:
//   - "auto": switches the Right Context Stage to Review unless pinned or editing.
//   - "badge": highlights the Review tab badge without interrupting the active stage.
//   - "off": suppresses both auto-switch and Review tab badge highlights.
func (a *App) handleADENewPendingReview(lane *adeLane) {
	if !a.inADEMode() || a.ade == nil {
		return
	}
	mode := a.ade.autoSwitchReview
	if mode == "" {
		mode = a.cfg.ADE.EffectiveAutoSwitchReview()
	}
	if mode != config.ADEAutoSwitchReviewAuto {
		return
	}
	if a.ade.stagePinned || a.focus == "agentReviewEdit" {
		return
	}
	if a.ade.stageTab != adeStageReview || !a.ade.stageOpen || !a.reviewingAgent() {
		a.adeSetStage(adeStageReview, false)
	}
	_ = lane
}

func (a *App) adeSetStage(tab adeStageTab, focusStage bool) {
	ade := a.ensureADE()
	if a.focus == "agentReviewEdit" && tab != adeStageReview {
		a.exitReviewInlineEdit()
	}
	ade.stageOpen = true
	ade.stageTab = tab
	ade.narrowFocusStage = true
	if !ade.stagePinned {
		if l := a.activeADELane(); l != nil {
			l.LastStage = tab
		}
	}
	switch tab {
	case adeStageReview:
		a.reviewPruneAllClean()
		if a.reviewSummary().TotalFiles > 0 {
			if a.comparison != nil {
				a.comparison.Active = false
			}
			st := a.ensureAgentReview()
			st.Active = true
			a.syncReviewDocsWithOpenBuffers()
			a.rebuildReviewRows()
			a.clampReviewSelection()
		} else if a.agentReview != nil {
			a.agentReview.Active = false
		}
		if focusStage {
			if a.reviewingAgent() {
				a.focus = "agentReview"
			} else {
				a.focus = "acpInput"
			}
		}
	case adeStageCode:
		if a.agentReview != nil {
			a.agentReview.Active = false
		}
		if focusStage {
			a.focus = a.activeEditorPaneFocus()
		}
	case adeStageTerminal:
		if a.agentReview != nil {
			a.agentReview.Active = false
		}
		p := a.ensureADETerminalPane()
		if p != nil {
			a.startADETerminalInPane(p)
			if focusStage {
				a.activePaneID = p.ID
				a.panel = "Terminal"
				a.focus = "terminal"
				a.syncTerminalFocus()
			}
		}
	case adeStageOverview:
		if a.agentReview != nil {
			a.agentReview.Active = false
		}
		if focusStage {
			a.focus = "adeOverview"
		}
	}
	a.invalidate()
}

func (a *App) ensureADETerminalPane() *pane {
	a.ensurePaneTree()
	for _, pp := range a.panelPanes() {
		if pp.Kind == paneTerminal {
			pp.Hidden = false
			return pp
		}
	}
	for _, pp := range a.panelPanes() {
		pp.Kind = paneTerminal
		pp.PanelKind = "Terminal"
		pp.Hidden = false
		return pp
	}
	p := a.attachNewPanelPane(paneTerminal)
	if p != nil {
		p.Hidden = false
	}
	return p
}

func (a *App) toggleADEStage() {
	if !a.inADEMode() {
		return
	}
	ade := a.ensureADE()
	ade.stageOpen = !ade.stageOpen
	if !ade.stageOpen {
		a.exitReviewInlineEdit()
		if a.focus != "acp" && a.focus != "acpInput" && !sidebarFocus(a.focus) {
			a.focus = "acpInput"
		}
		a.notify("Right Context Stage hidden")
	} else {
		a.notify("Right Context Stage shown")
	}
	a.invalidate()
}

func (a *App) toggleADEStagePin() {
	if !a.inADEMode() {
		return
	}
	ade := a.ensureADE()
	ade.stagePinned = !ade.stagePinned
	if ade.stagePinned {
		a.notify("Right Stage pinned to " + adeStageLabel(ade.stageTab))
	} else {
		a.notify("Right Stage unpinned")
	}
	a.invalidate()
}

func (a *App) focusADEStage() {
	if !a.inADEMode() || !a.ade.stageOpen {
		return
	}
	switch a.ade.stageTab {
	case adeStageReview:
		if a.reviewingAgent() {
			a.focus = "agentReview"
		} else {
			a.focus = "acpInput"
		}
	case adeStageCode:
		a.focus = a.activeEditorPaneFocus()
	case adeStageTerminal:
		p := a.ensureADETerminalPane()
		if p != nil {
			a.startADETerminalInPane(p)
			a.activePaneID = p.ID
			a.panel = "Terminal"
		}
		a.focus = "terminal"
		a.syncTerminalFocus()
	default:
		a.focus = "adeOverview"
	}
}

// --- Dual-Mode Layout Engine ---

func (a *App) layoutADEWorkArea(start, topChrome, width, workH, screenH int) {
	w, h := a.screen.Size()
	if w < 24 || h < 7 || width <= 0 || workH <= 0 {
		a.clearADELayoutRects()
		a.workArea = rect{}
		a.editorArea = rect{}
		a.dividers = nil
		a.panelRect = rect{}
		a.panelHeaderRect = rect{}
		a.panelScrollRect = rect{}
		a.panelDivider = rect{}
		markSubtreeCollapsed(a.paneRoot)
		return
	}

	ade := a.ensureADE()
	m := a.ensureADEMux()
	ade.workBounds = rect{start, topChrome, width, workH}

	// Zero out all lanes' transient layout rects before placing visible ones.
	m.laneBarRect = rect{}
	m.laneDividers = m.laneDividers[:0]
	for _, l := range m.lanes {
		if l == nil {
			continue
		}
		l.PaneRect = rect{}
		if l.ACP != nil {
			clearACPLayoutRects(l.ACP)
		}
	}

	// Narrow terminal mode (< 72 cols): 1-row switcher bar + full-width active view.
	if width < adeNarrowThreshold {
		ade.narrowBarRect = rect{start, topChrome, width, 1}
		ade.stageBarRect = rect{}
		ade.stageDividerRect = rect{}
		ade.overviewRect = rect{}
		body := rect{start, topChrome + 1, width, max(0, workH-1)}
		if !ade.narrowFocusStage {
			ade.stageBodyRect = rect{}
			a.workArea = body
			a.editorArea = rect{}
			a.dividers = nil
			a.panelRect = rect{}
			a.panelHeaderRect = rect{}
			a.panelScrollRect = rect{}
			a.panelDivider = rect{}
			markSubtreeCollapsed(a.paneRoot)

			laneArea := body
			if len(m.lanes) > 1 && body.H >= 8 {
				m.laneBarRect = rect{body.X, body.Y, body.W, 1}
				laneArea = rect{body.X, body.Y + 1, body.W, body.H - 1}
			}
			if al := a.activeADELane(); al != nil && al.ACP != nil {
				al.PaneRect = laneArea
				al.ACP.open = true
				al.ACP.maximized = false
				al.ACP.panelRect = laneArea
				a.withACPSession(al.ACP, func() {
					a.layoutACPSubRects(al.ACP)
				})
			}
			return
		}
		ade.stageBodyRect = body
		a.layoutADEStageBody(body, screenH)
		return
	}

	// Wide / Medium terminal mode (>= 72 cols).
	ade.narrowBarRect = rect{}
	var agentArea, stageArea rect
	if ade.stageOpen {
		minAgentW, minStageW := 32, 30
		if width < minAgentW+1+minStageW {
			minAgentW = max(20, width/2)
			minStageW = max(18, width-minAgentW-1)
		}
		agentW := int(math.Round(float64(width-1) * clampADEAgentRatio(ade.agentRatio)))
		agentW = max(minAgentW, min(width-1-minStageW, agentW))
		stageW := max(0, width-1-agentW)
		agentArea = rect{start, topChrome, agentW, workH}
		ade.stageDividerRect = rect{start + agentW, topChrome, 1, workH}
		stageArea = rect{start + agentW + 1, topChrome, stageW, workH}
	} else {
		agentArea = rect{start, topChrome, width, workH}
		ade.stageDividerRect = rect{}
		ade.stageBarRect = rect{}
		ade.stageBodyRect = rect{}
		ade.overviewRect = rect{}
		a.workArea = rect{}
		a.editorArea = rect{}
		a.dividers = nil
		a.panelRect = rect{}
		a.panelHeaderRect = rect{}
		a.panelScrollRect = rect{}
		a.panelDivider = rect{}
		markSubtreeCollapsed(a.paneRoot)
	}

	// Lay out Left/Center Agent Multiplexer area.
	if agentArea.W > 0 && agentArea.H > 0 {
		m.laneBarRect = rect{agentArea.X, agentArea.Y, agentArea.W, 1}
		lanesArea := rect{agentArea.X, agentArea.Y + 1, agentArea.W, max(0, agentArea.H-1)}
		a.layoutADELanesInRect(lanesArea)
	}

	// Lay out Right Context Stage area.
	if ade.stageOpen && stageArea.W > 0 && stageArea.H > 0 {
		ade.stageBarRect = rect{stageArea.X, stageArea.Y, stageArea.W, 1}
		ade.stageBodyRect = rect{stageArea.X, stageArea.Y + 1, stageArea.W, max(0, stageArea.H-1)}
		a.layoutADEStageBody(ade.stageBodyRect, screenH)
	}
}

func (a *App) layoutADELanesInRect(area rect) {
	if area.W <= 0 || area.H <= 0 {
		return
	}
	m := a.ensureADEMux()
	vis := a.effectiveVisibleADELanes()
	if len(vis) == 0 {
		return
	}
	assignLane := func(l *adeLane, r rect) {
		if l == nil || l.ACP == nil {
			return
		}
		l.PaneRect = r
		l.ACP.open = true
		l.ACP.maximized = false
		l.ACP.panelRect = r
		l.ACP.dividerRect = rect{}
		a.withACPSession(l.ACP, func() {
			a.layoutACPSubRects(l.ACP)
		})
	}

	effLayout := m.layout
	if m.zoomedLaneID != 0 || len(vis) == 1 {
		effLayout = adeMuxFocused
	}
	// Graceful narrow/short fallbacks so split panes stay usable.
	const minSplitLaneW = 22
	const minSplitLaneH = 7
	switch effLayout {
	case adeMuxSplitH:
		if area.W < minSplitLaneW*2+1 {
			effLayout = adeMuxFocused
		}
	case adeMuxSplitV:
		if area.H < minSplitLaneH*2+1 {
			effLayout = adeMuxFocused
		}
	case adeMuxGrid:
		canH := area.W >= minSplitLaneW*2+1
		canV := area.H >= minSplitLaneH*2+1
		switch {
		case canH && canV && len(vis) >= 3:
			// Full grid fits.
		case canH && len(vis) >= 2:
			effLayout = adeMuxSplitH
		case canV && len(vis) >= 2:
			effLayout = adeMuxSplitV
		default:
			effLayout = adeMuxFocused
		}
	}

	switch effLayout {
	case adeMuxFocused:
		target := a.activeADELane()
		if m.zoomedLaneID != 0 {
			if zl := m.findLane(m.zoomedLaneID); zl != nil {
				target = zl
			}
		}
		if target == nil {
			target = vis[0]
		}
		assignLane(target, area)

	case adeMuxSplitH:
		leftW := int(math.Round(float64(area.W-1) * clampLaneRatio(m.splitRatioH)))
		leftW = max(minSplitLaneW, min(area.W-1-minSplitLaneW, leftW))
		rightW := area.W - 1 - leftW
		r1 := rect{area.X, area.Y, leftW, area.H}
		divR := rect{area.X + leftW, area.Y, 1, area.H}
		r2 := rect{area.X + leftW + 1, area.Y, rightW, area.H}
		m.laneDividers = append(m.laneDividers, adeLaneDivider{Axis: splitHorizontal, Rect: divR, Bounds: area})
		assignLane(vis[0], r1)
		assignLane(vis[1], r2)

	case adeMuxSplitV:
		topH := int(math.Round(float64(area.H-1) * clampLaneRatio(m.splitRatioV)))
		topH = max(minSplitLaneH, min(area.H-1-minSplitLaneH, topH))
		botH := area.H - 1 - topH
		r1 := rect{area.X, area.Y, area.W, topH}
		divR := rect{area.X, area.Y + topH, area.W, 1}
		r2 := rect{area.X, area.Y + topH + 1, area.W, botH}
		m.laneDividers = append(m.laneDividers, adeLaneDivider{Axis: splitVertical, Rect: divR, Bounds: area})
		assignLane(vis[0], r1)
		assignLane(vis[1], r2)

	case adeMuxGrid:
		leftW := int(math.Round(float64(area.W-1) * clampLaneRatio(m.splitRatioH)))
		leftW = max(minSplitLaneW, min(area.W-1-minSplitLaneW, leftW))
		rightW := area.W - 1 - leftW

		topH := int(math.Round(float64(area.H-1) * clampLaneRatio(m.splitRatioV)))
		topH = max(minSplitLaneH, min(area.H-1-minSplitLaneH, topH))
		botH := area.H - 1 - topH

		divH := rect{area.X + leftW, area.Y, 1, area.H}
		divV := rect{area.X, area.Y + topH, area.W, 1}
		if len(vis) == 3 {
			// Top row splits Left | Right; bottom row spans full width.
			divH = rect{area.X + leftW, area.Y, 1, topH}
			m.laneDividers = append(m.laneDividers,
				adeLaneDivider{Axis: splitHorizontal, Rect: divH, Bounds: rect{area.X, area.Y, area.W, topH}},
				adeLaneDivider{Axis: splitVertical, Rect: divV, Bounds: area},
			)
			assignLane(vis[0], rect{area.X, area.Y, leftW, topH})
			assignLane(vis[1], rect{area.X + leftW + 1, area.Y, rightW, topH})
			assignLane(vis[2], rect{area.X, area.Y + topH + 1, area.W, botH})
			return
		}
		m.laneDividers = append(m.laneDividers,
			adeLaneDivider{Axis: splitHorizontal, Rect: divH, Bounds: area},
			adeLaneDivider{Axis: splitVertical, Rect: divV, Bounds: area},
		)
		assignLane(vis[0], rect{area.X, area.Y, leftW, topH})
		assignLane(vis[1], rect{area.X + leftW + 1, area.Y, rightW, topH})
		assignLane(vis[2], rect{area.X, area.Y + topH + 1, leftW, botH})
		assignLane(vis[3], rect{area.X + leftW + 1, area.Y + topH + 1, rightW, botH})
	}
}

func clampLaneRatio(r float64) float64 {
	if r < 0.2 {
		return 0.2
	}
	if r > 0.8 {
		return 0.8
	}
	return r
}

func (a *App) layoutADEStageBody(body rect, screenH int) {
	ade := a.ensureADE()
	ade.overviewRect = rect{}
	if body.W <= 0 || body.H <= 0 {
		a.workArea = rect{}
		a.editorArea = rect{}
		a.dividers = nil
		a.panelRect = rect{}
		a.panelHeaderRect = rect{}
		a.panelScrollRect = rect{}
		a.panelDivider = rect{}
		markSubtreeCollapsed(a.paneRoot)
		return
	}

	switch ade.stageTab {
	case adeStageCode:
		// Suppress bottom/right panel panes inside Code stage so Code gets full height
		// without mutating panel Hidden state or tearing down PTYs.
		origPanelVis := a.panelVisible
		origLastVis := a.lastMirroredPanelVis
		a.panelVisible = false
		a.lastMirroredPanelVis = false
		a.layoutWorkArea(body, screenH)
		a.panelVisible = origPanelVis
		a.lastMirroredPanelVis = origLastVis

	case adeStageReview:
		markSubtreeCollapsed(a.paneRoot)
		a.workArea = body
		a.editorArea = body
		a.dividers = nil
		a.panelRect = rect{}
		a.panelHeaderRect = rect{}
		a.panelScrollRect = rect{}
		a.panelDivider = rect{}
		if a.reviewSummary().TotalFiles > 0 {
			st := a.ensureAgentReview()
			st.Active = true
			if len(st.Rows) == 0 {
				a.rebuildReviewRows()
				a.clampReviewSelection()
			}
		} else if a.agentReview != nil {
			a.agentReview.Active = false
		}

	case adeStageTerminal:
		markSubtreeCollapsed(a.paneRoot)
		a.workArea = body
		a.editorArea = rect{}
		a.dividers = nil
		a.panelDivider = rect{}
		p := a.ensureADETerminalPane()
		if p != nil {
			a.assignLeafRects(p, body, false, false)
			a.panelRect = p.BodyRect
			a.panelHeaderRect = p.HeaderRect
			a.panelScrollRect = p.ScrollRect
			a.panel = "Terminal"
			if p.ActiveTerm != nil {
				a.syncActiveTerminalFromPane(p)
			}
		} else {
			a.panelRect = rect{}
			a.panelHeaderRect = rect{}
			a.panelScrollRect = rect{}
		}

	default: // adeStageOverview
		markSubtreeCollapsed(a.paneRoot)
		a.workArea = body
		a.editorArea = rect{}
		a.dividers = nil
		a.panelRect = rect{}
		a.panelHeaderRect = rect{}
		a.panelScrollRect = rect{}
		a.panelDivider = rect{}
		ade.overviewRect = body
	}
}

// --- ADE Drawing ---

func (a *App) drawADEWorkArea() {
	ade := a.ensureADE()
	m := a.ensureADEMux()

	// Narrow terminal mode (< 72 cols).
	if ade.narrowBarRect.H > 0 {
		a.drawADENarrowBar()
		if !ade.narrowFocusStage {
			if m.laneBarRect.H > 0 {
				a.drawADELaneBar()
			}
			if al := a.activeADELane(); al != nil && al.ACP != nil && al.PaneRect.W > 0 {
				a.withACPSession(al.ACP, func() {
					a.drawACPPanelForLane(al, true)
				})
			}
		} else {
			a.drawADEStageBody()
		}
		return
	}

	// Wide / Medium mode.
	if m.laneBarRect.H > 0 {
		a.drawADELaneBar()
	}

	vis := a.effectiveVisibleADELanes()
	for _, l := range vis {
		if l == nil || l.ACP == nil || l.PaneRect.W <= 0 || l.PaneRect.H <= 0 {
			continue
		}
		isActive := l.ID == m.activeLaneID
		a.withACPSession(l.ACP, func() {
			a.drawACPPanelForLane(l, isActive)
		})
	}

	// Draw lane dividers between Split/Grid lanes.
	for _, div := range m.laneDividers {
		st := a.base.Foreground(a.colors.border)
		if (div.Axis == splitHorizontal && a.drag == "adeLaneDividerH") ||
			(div.Axis == splitVertical && a.drag == "adeLaneDividerV") {
			st = a.accent
		}
		if div.Axis == splitHorizontal {
			for y := div.Rect.Y; y < div.Rect.Y+div.Rect.H; y++ {
				a.put(div.Rect.X, y, 1, "│", st)
			}
		} else {
			for x := div.Rect.X; x < div.Rect.X+div.Rect.W; x++ {
				a.put(x, div.Rect.Y, 1, "─", st)
			}
		}
	}

	// Draw main Agent | Stage vertical divider.
	if ade.stageDividerRect.W > 0 && ade.stageDividerRect.H > 0 {
		divStyle := a.base.Foreground(a.colors.border)
		if a.drag == "adeStageDivider" {
			divStyle = a.accent
		}
		for y := ade.stageDividerRect.Y; y < ade.stageDividerRect.Y+ade.stageDividerRect.H; y++ {
			a.put(ade.stageDividerRect.X, y, 1, "│", divStyle)
		}
	}

	// Draw Right Context Stage.
	if ade.stageOpen && ade.stageBarRect.H > 0 {
		a.drawADEStageBar()
		a.drawADEStageBody()
	}
}

func (a *App) drawADENarrowBar() {
	ade := a.ensureADE()
	r := ade.narrowBarRect
	if r.W <= 0 || r.H <= 0 {
		return
	}
	a.fill(r, a.chrome)
	ascii := a.effectiveActivityIcons() == "ascii"
	spark := "✦"
	if ascii {
		spark = "*"
	}
	sum := a.reviewSummary()
	revLabel := "Review"
	if sum.PendingFiles > 0 {
		revLabel = fmt.Sprintf("Rev(%d)", sum.PendingFiles)
	}
	tabs := []struct {
		kind  string
		stage adeStageTab
		label string
	}{
		{"agent", "", spark + " Agent"},
		{"stage", adeStageReview, revLabel},
		{"stage", adeStageCode, "Code"},
		{"stage", adeStageTerminal, "Term"},
		{"stage", adeStageOverview, "Plan"},
	}
	x := r.X + 1
	endX := r.X + r.W
	for _, t := range tabs {
		txt := " " + t.label + " "
		tw := text.Width(txt, 4)
		if x+tw > endX {
			break
		}
		active := (t.kind == "agent" && !ade.narrowFocusStage) || (t.kind == "stage" && ade.narrowFocusStage && ade.stageTab == t.stage)
		st := a.chrome.Foreground(a.colors.muted)
		if active {
			st = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
		}
		a.put(x, r.Y, tw, txt, st)
		ade.narrowHits = append(ade.narrowHits, adeNarrowHit{
			rect:  rect{x, r.Y, tw, 1},
			Kind:  t.kind,
			Stage: t.stage,
			Label: t.label,
		})
		x += tw + 1
	}
}

func (a *App) drawADELaneBar() {
	m := a.ensureADEMux()
	r := m.laneBarRect
	if r.W <= 0 || r.H <= 0 {
		return
	}
	a.fill(r, a.chrome)
	ascii := a.effectiveActivityIcons() == "ascii"

	// Right-aligned controls: [Zoom] [Layout] [+]
	rx := r.X + r.W - 1
	if m.layout != adeMuxFocused {
		zLbl := "⤢"
		if m.zoomedLaneID != 0 {
			zLbl = "⤡"
		}
		if ascii {
			zLbl = "Z"
		}
		zw := text.Width(zLbl, 4) + 2
		if rx-zw > r.X+14 {
			rx -= zw
			a.drawButton(rx, r.Y, zLbl, "ade.toggleLaneZoom", "Toggle maximize active lane", m.zoomedLaneID != 0)
			m.zoomBtnR = rect{rx, r.Y, zw, 1}
			rx--
		}
	}
	layLbl := adeMuxLayoutLabel(m.layout)
	layW := text.Width(layLbl, 4) + 2
	if rx-layW > r.X+12 {
		rx -= layW
		a.drawButton(rx, r.Y, layLbl, "ade.cycleLayout", "Cycle multi-lane layout: Focused / SplitH / SplitV / Grid (Alt+Shift+S)", m.layout != adeMuxFocused)
		m.layoutBtnR = rect{rx, r.Y, layW, 1}
		rx--
	}
	newLbl := "+"
	newW := text.Width(newLbl, 4) + 2
	if rx-newW > r.X+8 {
		rx -= newW
		a.drawButton(rx, r.Y, newLbl, "ade.newLane", "New shared Agent lane", false)
		m.newLaneRect = rect{rx, r.Y, newW, 1}
		rx--
	}
	// Compact quick buttons (+Wt, Cast) shown only when width allows without crowding lane tabs.
	minTabsSpace := max(16, min(len(m.lanes)*10, 26))
	if r.W >= 48 {
		wtLbl := "+Wt"
		wtW := text.Width(wtLbl, 4) + 2
		if rx-wtW > r.X+minTabsSpace {
			rx -= wtW
			a.drawButton(rx, r.Y, wtLbl, "ade.newWorktreeLane", "New isolated Git Worktree agent lane", false)
			m.newWtBtnR = rect{rx, r.Y, wtW, 1}
			rx--
		}
		castLbl := "Cast"
		castW := text.Width(castLbl, 4) + 2
		if rx-castW > r.X+minTabsSpace {
			rx -= castW
			a.drawButton(rx, r.Y, castLbl, "ade.broadcast", "Broadcast prompt to multiple agent lanes", false)
			m.broadcastBtnR = rect{rx, r.Y, castW, 1}
			rx--
		}
	}

	visSet := make(map[int]bool, len(m.visibleLaneIDs))
	for _, vid := range m.visibleLaneIDs {
		visSet[vid] = true
	}

	// Left-to-right clickable lane tabs. When total ideal widths exceed the
	// remaining bar width, share space fairly across tabs so sibling lanes stay
	// visible and clickable instead of clipping off the rightmost tab.
	x := r.X
	tabLimit := max(r.X, rx)
	availTabsW := max(0, tabLimit-r.X)
	maxTabW := 24
	if len(m.lanes) > 1 && availTabsW > 0 {
		totalIdeal := 0
		for _, l := range m.lanes {
			if l == nil {
				continue
			}
			glyph, _ := a.adeLaneStatusGlyph(l, ascii)
			inner := glyph + " " + a.laneTabLabel(l)
			totalIdeal += min(24, text.Width(inner, 4)+5)
		}
		if totalIdeal > availTabsW {
			maxTabW = max(6, availTabsW/len(m.lanes))
		}
	}
	for _, l := range m.lanes {
		if l == nil {
			continue
		}
		glyph, glyphColor := a.adeLaneStatusGlyph(l, ascii)
		lbl := a.laneTabLabel(l)
		showClose := len(m.lanes) > 1
		inner := glyph + " " + lbl
		extra := 3 // leading bar + padding
		if showClose {
			extra += 2
		}
		tw := min(maxTabW, text.Width(inner, 4)+extra)
		if x+tw > tabLimit {
			rem := tabLimit - x
			if rem < 6 {
				break
			}
			tw = rem
		}
		isActive := l.ID == m.activeLaneID
		isVis := visSet[l.ID] && m.zoomedLaneID == 0 && m.layout != adeMuxFocused
		tabSt := a.chrome.Foreground(a.colors.muted)
		if isActive {
			tabSt = styleActiveTab(a.base, a.accent.GetForeground(), a.fontDisplay())
		} else if isVis {
			tabSt = a.base.Foreground(a.colors.muted)
		}
		a.fill(rect{x, r.Y, tw, 1}, tabSt)
		if isActive {
			a.put(x, r.Y, 1, "▎", a.accent)
		} else if isVis {
			a.put(x, r.Y, 1, "▎", tabSt.Foreground(a.colors.border))
		}
		gw := text.Width(glyph, 4)
		if tw > 2 {
			a.put(x+1, r.Y, min(gw, tw-2), glyph, tabSt.Foreground(glyphColor))
		}
		labelAvail := tw - 2 - gw - 1
		if showClose && tw >= 8 {
			labelAvail -= 2
		}
		if labelAvail > 0 {
			a.put(x+2+gw, r.Y, labelAvail, fitLabel(lbl, labelAvail), tabSt)
		}
		if showClose && tw >= 8 {
			a.put(x+tw-2, r.Y, 1, "×", tabSt.Foreground(a.colors.muted))
		}
		l.TabRect = rect{x, r.Y, tw, 1}
		x += tw
	}
}

func (a *App) adeLaneStatusGlyph(l *adeLane, ascii bool) (string, tcell.Color) {
	if l == nil || l.ACP == nil {
		if ascii {
			return "o", a.colors.muted
		}
		return "○", a.colors.muted
	}
	if acpLanePendingPermCount(l.ACP) > 0 {
		if ascii {
			return "!", a.colors.warning
		}
		return "⚠", a.colors.warning
	}
	if l.ACP.turnActive || l.ACP.state.Busy() {
		return acpSpinnerGlyph(l.ACP.animFrame, ascii), a.accent.GetForeground()
	}
	if l.Unread {
		if ascii {
			return "*", a.colors.info
		}
		return "●", a.colors.info
	}
	switch l.ACP.state {
	case acp.StateReady:
		if ascii {
			return "+", a.colors.success
		}
		return "✓", a.colors.success
	case acp.StateError:
		if ascii {
			return "x", a.colors.danger
		}
		return "✕", a.colors.danger
	default:
		if ascii {
			return "o", a.colors.muted
		}
		return "○", a.colors.muted
	}
}

func (a *App) drawADEStageBar() {
	ade := a.ensureADE()
	r := ade.stageBarRect
	if r.W <= 0 || r.H <= 0 {
		return
	}
	a.fill(r, a.chrome)
	ascii := a.effectiveActivityIcons() == "ascii"

	// Right-aligned [Pin] and [×] buttons.
	rx := r.X + r.W - 1
	closeLbl := "×"
	if ascii {
		closeLbl = "x"
	}
	closeW := text.Width(closeLbl, 4) + 2
	if rx-closeW > r.X+10 {
		rx -= closeW
		a.drawButton(rx, r.Y, closeLbl, "ade.toggleStage", "Hide Right Context Stage", false)
		ade.stageCloseRect = rect{rx, r.Y, closeW, 1}
		rx--
	}
	pinLbl := "Pin"
	if ade.stagePinned {
		pinLbl = "Pinned"
		if r.W < 44 {
			pinLbl = "Pin*"
		}
	}
	pinW := text.Width(pinLbl, 4) + 2
	if rx-pinW > r.X+12 {
		rx -= pinW
		a.drawButton(rx, r.Y, pinLbl, "ade.toggleStagePin", "Pin / Unpin Right Stage across lane switches", ade.stagePinned)
		ade.stagePinRect = rect{rx, r.Y, pinW, 1}
		rx--
	}

	sum := a.reviewSummary()
	showRevBadge := ade.autoSwitchReview != config.ADEAutoSwitchReviewOff && sum.PendingFiles > 0
	revLbl := "Review"
	if showRevBadge {
		revLbl = fmt.Sprintf("Review (%d)", sum.PendingFiles)
	}
	tabs := []struct {
		tab   adeStageTab
		label string
		hint  string
	}{
		{adeStageReview, revLbl, "Agent Diff Review stage (Ctrl+K 1)"},
		{adeStageCode, "Code", "Code Editor stage (Ctrl+K 2)"},
		{adeStageTerminal, "Terminal", "Integrated Terminal stage (Ctrl+K 3 / F4)"},
		{adeStageOverview, "Overview", "ADE Workspace Overview stage (Ctrl+K 4)"},
	}

	x := r.X
	tabLimit := max(r.X, rx)
	for _, t := range tabs {
		txt := " " + t.label + " "
		tw := text.Width(txt, 4)
		if x+tw > tabLimit {
			// Compact fallback for tight stage width.
			short := t.label
			if t.tab == adeStageReview && showRevBadge {
				short = fmt.Sprintf("Rev(%d)", sum.PendingFiles)
			} else if t.tab == adeStageTerminal {
				short = "Term"
			} else if t.tab == adeStageOverview {
				short = "Info"
			}
			txt = " " + short + " "
			tw = text.Width(txt, 4)
			if x+tw > tabLimit {
				break
			}
		}
		active := ade.stageTab == t.tab
		st := a.chrome.Foreground(a.colors.muted)
		if active {
			st = styleActiveTab(a.base, a.accent.GetForeground(), a.fontDisplay())
		} else if t.tab == adeStageReview && showRevBadge {
			st = a.chrome.Foreground(a.accent.GetForeground())
		}
		a.fill(rect{x, r.Y, tw, 1}, st)
		if active {
			a.put(x, r.Y, 1, "▎", a.accent)
		}
		a.put(x+1, r.Y, max(0, tw-2), strings.TrimSpace(txt), st)
		ade.stageTabHits = append(ade.stageTabHits, adeStageTabHit{
			rect:  rect{x, r.Y, tw, 1},
			Tab:   t.tab,
			Label: t.label,
			Hint:  t.hint,
		})
		x += tw
	}
}

func (a *App) drawADEStageBody() {
	ade := a.ensureADE()
	body := ade.stageBodyRect
	if body.W <= 0 || body.H <= 0 {
		return
	}

	switch ade.stageTab {
	case adeStageCode:
		if a.comparing() {
			if a.editorArea.H > 0 {
				a.fill(rect{a.editorArea.X, a.editorArea.Y, a.editorArea.W, 1}, a.chrome)
				a.drawComparisonTabs(a.editorArea.X, a.editorArea.Y, a.editorArea.W)
				a.drawComparison()
			}
		} else {
			for _, p := range a.visiblePanes() {
				if p.Kind != paneEditor {
					continue
				}
				if p.TabBarRect.H > 0 {
					a.drawPaneTabs(p)
				}
				if a.settingsTabActiveInPane(p) {
					a.drawSettingsTab(p)
				} else if a.pluginPreview() != nil && p.ID == a.activeEditorID {
					a.drawPluginSplitForPane(p)
				} else {
					if p.HeaderRect.H > 0 {
						a.drawPaneBreadcrumbsFor(p)
					}
					a.drawEditorPane(p)
				}
			}
			a.drawPaneDividers()
		}

	case adeStageReview:
		if a.reviewingAgent() {
			a.drawAgentReview()
		} else {
			a.drawADEReviewEmpty(body)
		}

	case adeStageTerminal:
		for _, p := range a.visibleTerminalPanes() {
			a.drawPanelPane(p)
		}

	default: // adeStageOverview
		if ade.adeOverviewCustomRenderer != nil {
			ade.adeOverviewCustomRenderer(a, ade.overviewRect)
		} else {
			a.drawADEOverview(ade.overviewRect)
		}
	}
}

func (a *App) drawADEReviewEmpty(r rect) {
	a.fill(r, a.base)
	if r.W < 10 || r.H < 4 {
		return
	}
	y := r.Y + max(1, min(3, r.H/4))
	x := r.X + 2
	avail := max(1, r.W-4)
	a.put(x, y, avail, fitLabel("✦ Agent Diff Review", avail), a.accent.Bold(true))
	if y+2 < r.Y+r.H {
		a.put(x, y+2, avail, fitLabel("No pending agent file edits to review right now.", avail), a.muted)
	}
	if y+3 < r.Y+r.H {
		a.put(x, y+3, avail, fitLabel("Edits made by Native or ACP agents appear here automatically.", avail), a.muted)
	}
	btnY := y + 5
	if btnY < r.Y+r.H {
		bx := x
		lbl1 := "Review Workspace Git Changes"
		w1 := text.Width(lbl1, 4) + 2
		if bx+w1 <= r.X+r.W-1 {
			bx += a.drawButton(bx, btnY, lbl1, "review.workspace", "Load current Git workspace changes into Review", false) + 2
		}
		lbl2 := "Switch to Code"
		w2 := text.Width(lbl2, 4) + 2
		if bx+w2 <= r.X+r.W-1 {
			a.drawButton(bx, btnY, lbl2, "ade.stageCode", "Switch Right Stage to Code Editor (Ctrl+K 2)", false)
		} else if btnY+2 < r.Y+r.H && x+w2 <= r.X+r.W-1 {
			a.drawButton(x, btnY+2, lbl2, "ade.stageCode", "Switch Right Stage to Code Editor (Ctrl+K 2)", false)
		}
	}
}

type adeOverviewLine struct {
	text  string
	style tcell.Style
	hit   *adeOverviewHit
}

// drawADEOverview renders the default ADE Mission Control overview inside area.
// Wave 2 may replace or augment this via ade.adeOverviewCustomRenderer.
func (a *App) drawADEOverview(area rect) {
	if area.W <= 0 || area.H <= 0 {
		return
	}
	ade := a.ensureADE()
	m := a.ensureADEMux()
	a.fill(area, a.base)
	ascii := a.effectiveActivityIcons() == "ascii"

	var lines []adeOverviewLine
	addHeading := func(title string) {
		if len(lines) > 0 {
			lines = append(lines, adeOverviewLine{text: "", style: a.base})
		}
		lines = append(lines, adeOverviewLine{text: title, style: a.accent.Bold(true)})
	}
	addMuted := func(s string) {
		lines = append(lines, adeOverviewLine{text: "  " + s, style: a.muted})
	}

	// 1. Active Lanes
	addHeading(fmt.Sprintf("ACTIVE LANES (%d · %s)", len(m.lanes), adeMuxLayoutFullName(m.layout)))
	for _, l := range m.lanes {
		if l == nil {
			continue
		}
		glyph, _ := a.adeLaneStatusGlyph(l, ascii)
		iso := "Shared"
		if l.Isolation == adeLaneWorktree {
			iso = "Worktree"
			if l.Branch != "" {
				iso += ":" + l.Branch
			}
		}
		extra := ""
		if pn := acpLanePendingPermCount(l.ACP); pn > 0 {
			extra += fmt.Sprintf(" · %d perm", pn)
		}
		if l.Unread {
			extra += " · unread"
		}
		marker := "  "
		st := a.base
		if l.ID == m.activeLaneID {
			marker = "▸ "
			st = a.base.Foreground(a.accent.GetForeground()).Bold(true)
		}
		lines = append(lines, adeOverviewLine{
			text:  fmt.Sprintf("%s%s %s [%s]%s", marker, glyph, a.laneDisplayName(l), iso, extra),
			style: st,
			hit: &adeOverviewHit{
				Kind:   "lane",
				LaneID: l.ID,
				Hint:   "Switch to " + a.laneDisplayName(l),
			},
		})
	}

	// 2. Latest Plan from active lane
	var latestPlan []acp.PlanEntry
	if a.acp != nil {
		for i := len(a.acp.blocks) - 1; i >= 0; i-- {
			if a.acp.blocks[i].Kind == acpBlockPlan && len(a.acp.blocks[i].Plan) > 0 {
				latestPlan = a.acp.blocks[i].Plan
				break
			}
		}
	}
	if len(latestPlan) > 0 {
		addHeading(fmt.Sprintf("ACTIVE PLAN (%d steps)", len(latestPlan)))
		for _, pe := range latestPlan {
			icon := "○"
			st := a.base
			switch strings.ToLower(pe.Status) {
			case "completed", "done":
				icon = "✓"
				st = a.base.Foreground(a.colors.success)
			case "in_progress", "running":
				icon = "▸"
				st = a.accent.Bold(true)
			}
			if ascii {
				switch icon {
				case "✓":
					icon = "x"
				case "▸":
					icon = ">"
				default:
					icon = "o"
				}
			}
			lines = append(lines, adeOverviewLine{
				text:  fmt.Sprintf("  %s %s", icon, pe.Content),
				style: st,
			})
		}
	}

	// 3. Changed Files from Agent Review (main + all Worktree lanes)
	sum := a.reviewSummary()
	addHeading(fmt.Sprintf("CHANGED FILES (%d pending · +%d -%d)", sum.PendingFiles, sum.Added, sum.Removed))
	if reviewRefs := a.syncReviewDisplayFiles(); len(reviewRefs) > 0 {
		for _, ref := range reviewRefs {
			rf := ref.File
			if rf == nil {
				continue
			}
			tag := ""
			if rf.LaneID > 0 {
				tag = fmt.Sprintf(" [Lane #%d]", rf.LaneID)
			}
			if rf.ExternalConflict {
				tag += " [CONFLICT]"
			}
			lines = append(lines, adeOverviewLine{
				text:  fmt.Sprintf("  %s  +%d -%d (%d hunks)%s", rf.RelPath, rf.Added, rf.Removed, len(rf.Hunks), tag),
				style: a.base,
				hit: &adeOverviewHit{
					Kind:    "command",
					Command: "review.open",
					Path:    rf.AbsPath,
					Hint:    "Open " + rf.RelPath + " in Agent Diff Review",
				},
			})
		}
	} else {
		addMuted("No pending agent changes")
	}

	// 4. Context Chips
	chips := a.activeACPChips()
	addHeading(fmt.Sprintf("CONTEXT CHIPS (%d)", len(chips)))
	if len(chips) > 0 {
		var labels []string
		for _, c := range chips {
			labels = append(labels, "["+c.Label+"]")
		}
		lines = append(lines, adeOverviewLine{
			text:  "  " + strings.Join(labels, " "),
			style: a.base.Foreground(a.colors.info),
		})
	} else {
		addMuted("No active context attachments")
	}

	// 5. Diagnostics
	errs, warns := a.diagnosticCounts()
	addHeading(fmt.Sprintf("DIAGNOSTICS (%d errors · %d warnings)", errs, warns))
	if errs+warns == 0 {
		addMuted("Clean · no LSP errors or warnings")
	} else {
		shown := 0
		for uri, bundle := range a.diagnostics {
			p := lsp.Path(uri)
			if p == "" {
				p = uri
			}
			for _, d := range bundle.Diagnostics {
				if shown >= 8 {
					break
				}
				sev := "W"
				st := a.base.Foreground(a.colors.warning)
				if normalizeSeverity(d.Severity) == 1 {
					sev = "E"
					st = a.base.Foreground(a.colors.danger)
				}
				lines = append(lines, adeOverviewLine{
					text:  fmt.Sprintf("  [%s] %s:%d  %s", sev, filepath.Base(p), d.Range.Start.Line+1, strings.TrimSpace(d.Message)),
					style: st,
					hit: &adeOverviewHit{
						Kind: "diag",
						Path: p,
						Line: d.Range.Start.Line,
						Hint: fmt.Sprintf("Jump to %s:%d", filepath.Base(p), d.Range.Start.Line+1),
					},
				})
				shown++
			}
			if shown >= 8 {
				break
			}
		}
	}

	// 6. Telemetry, Skills & MCP
	addHeading("TELEMETRY & CAPABILITIES")
	if a.acp != nil {
		if strip := formatNativeTelemetryStrip(a.acp); strip != "" {
			lines = append(lines, adeOverviewLine{
				text:  "  Tokens/Cache: " + strip,
				style: a.base.Foreground(a.colors.info),
				hit: &adeOverviewHit{
					Kind:    "command",
					Command: "agent.contextSettings",
					Hint:    "Open context window & compaction settings",
				},
			})
		} else {
			addMuted("Agent: " + nonEmpty(a.acp.agentName, "Unconfigured"))
		}
	}
	skillN := a.agentEnabledSkillCount()
	mcpConn, mcpTotal := a.agentMCPCounts()
	lines = append(lines, adeOverviewLine{
		text:  fmt.Sprintf("  Skills: %d enabled · click to manage", skillN),
		style: a.base,
		hit: &adeOverviewHit{
			Kind:    "command",
			Command: "agent.skills",
			Hint:    "Open Skills Manager",
		},
	})
	lines = append(lines, adeOverviewLine{
		text:  fmt.Sprintf("  MCP Servers: %d/%d connected · click to manage", mcpConn, mcpTotal),
		style: a.base,
		hit: &adeOverviewHit{
			Kind:    "command",
			Command: "agent.mcp",
			Hint:    "Open MCP Manager",
		},
	})

	// Render header + scrollable body.
	hdrRect := rect{area.X, area.Y, area.W, 1}
	a.fill(hdrRect, a.chrome)
	if a.focus == "adeOverview" {
		a.put(area.X, area.Y, 1, "▎", a.accent.Background(a.chrome.GetBackground()).Bold(true))
	}
	hdrTitle := " ✦ ADE Overview · " + a.pathBase(a.root)
	a.put(area.X+1, area.Y, max(0, area.W-2), fitLabel(hdrTitle, max(0, area.W-2)), styleChromeHeading(a.accent.Background(a.chrome.GetBackground()), a.fontDisplay()))

	body := rect{area.X, area.Y + 1, area.W, max(0, area.H-1)}
	if body.H <= 0 {
		return
	}
	ade.overviewTotal = len(lines)
	ade.overviewNavHits = ade.overviewNavHits[:0]
	for idx, ln := range lines {
		if ln.hit != nil {
			h := *ln.hit
			h.LineIdx = idx
			ade.overviewNavHits = append(ade.overviewNavHits, h)
		}
	}
	if len(ade.overviewNavHits) == 0 {
		ade.overviewSelected = 0
	} else {
		ade.overviewSelected = max(0, min(ade.overviewSelected, len(ade.overviewNavHits)-1))
	}
	selectedLineIdx := -1
	if a.focus == "adeOverview" && len(ade.overviewNavHits) > 0 {
		selectedLineIdx = ade.overviewNavHits[ade.overviewSelected].LineIdx
	}
	maxTop := max(0, len(lines)-body.H)
	ade.overviewTop = max(0, min(ade.overviewTop, maxTop))

	contentW := max(1, body.W-2)
	if len(lines) > body.H && body.W > 2 {
		contentW = body.W - 3
	}
	for i := 0; i < body.H && ade.overviewTop+i < len(lines); i++ {
		lineIdx := ade.overviewTop + i
		ln := lines[lineIdx]
		y := body.Y + i
		rowStyle := ln.style
		if lineIdx == selectedLineIdx {
			rowStyle = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
			a.fill(rect{body.X, y, max(1, body.W), 1}, rowStyle)
		}
		a.put(body.X+1, y, contentW, fitLabel(ln.text, contentW), rowStyle)
		if ln.hit != nil {
			h := *ln.hit
			h.LineIdx = lineIdx
			h.rect = rect{body.X + 1, y, contentW, 1}
			ade.overviewHits = append(ade.overviewHits, h)
		}
	}
	a.drawContentScrollbar(body, &ade.overviewTop, len(lines), "adeOverview", 0)
}

func (a *App) ensureADEOverviewSelectionVisible() {
	if a.ade == nil || len(a.ade.overviewNavHits) == 0 {
		return
	}
	bodyH := max(1, a.ade.overviewRect.H-1)
	lineIdx := a.ade.overviewNavHits[a.ade.overviewSelected].LineIdx
	if lineIdx < a.ade.overviewTop {
		a.ade.overviewTop = lineIdx
	} else if lineIdx >= a.ade.overviewTop+bodyH {
		a.ade.overviewTop = max(0, lineIdx-bodyH+1)
	}
}

func (a *App) activateADEOverviewHit(hit adeOverviewHit) {
	switch hit.Kind {
	case "lane":
		a.switchADELane(hit.LaneID)
		a.focus = "acpInput"
	case "diag":
		if hit.Path != "" {
			a.jump(hit.Path, hit.Line, 0)
		}
	case "command":
		if hit.Command == "review.open" && hit.Path != "" {
			a.openAgentReview()
			a.jumpReviewToPath(hit.Path)
			return
		}
		if hit.Command != "" {
			a.execute(hit.Command)
		}
	}
}

// --- ADE Keyboard & Mouse Handlers ---

func (a *App) adeOverviewKey(name string) {
	ade := a.ensureADE()
	page := max(1, ade.overviewRect.H-3)
	maxTop := max(0, ade.overviewTotal-max(1, ade.overviewRect.H-1))
	if a.prefix != "" {
		id := a.bindings[a.prefix+" "+name]
		a.prefix = ""
		if id != "" {
			a.execute(id)
			return
		}
	}
	if name == "ctrl+k" {
		a.prefix = name
		a.notify(name + " …")
		return
	}
	switch name {
	case "escape":
		a.focus = "acpInput"
	case "up", "k":
		if len(ade.overviewNavHits) > 0 {
			ade.overviewSelected = max(0, ade.overviewSelected-1)
			a.ensureADEOverviewSelectionVisible()
		} else {
			ade.overviewTop = max(0, ade.overviewTop-1)
		}
	case "down", "j":
		if len(ade.overviewNavHits) > 0 {
			ade.overviewSelected = min(len(ade.overviewNavHits)-1, ade.overviewSelected+1)
			a.ensureADEOverviewSelectionVisible()
		} else {
			ade.overviewTop = min(maxTop, ade.overviewTop+1)
		}
	case "enter", "space":
		if len(ade.overviewNavHits) > 0 {
			idx := max(0, min(ade.overviewSelected, len(ade.overviewNavHits)-1))
			a.activateADEOverviewHit(ade.overviewNavHits[idx])
		}
	case "pageup":
		ade.overviewTop = max(0, ade.overviewTop-page)
	case "pagedown":
		ade.overviewTop = min(maxTop, ade.overviewTop+page)
	case "home":
		ade.overviewSelected = 0
		ade.overviewTop = 0
	case "end":
		if len(ade.overviewNavHits) > 0 {
			ade.overviewSelected = len(ade.overviewNavHits) - 1
		}
		ade.overviewTop = maxTop
	case "r":
		a.adeSetStage(adeStageReview, true)
	case "c":
		a.adeSetStage(adeStageCode, true)
	case "t":
		a.adeSetStage(adeStageTerminal, true)
	default:
		if id := a.bindings[name]; id != "" {
			a.execute(id)
		}
	}
}

func (a *App) adeHover(x, y int) bool {
	if !a.inADEMode() {
		return false
	}
	ade := a.ade
	if ade.stageDividerRect.W > 0 && ade.stageDividerRect.contains(x, y) {
		a.hoverHint = "Drag ADE divider to resize Agent / Stage · Double-click to reset"
		return true
	}
	if a.adeMux != nil {
		for _, div := range a.adeMux.laneDividers {
			if div.Rect.contains(x, y) {
				a.hoverHint = "Drag lane divider to resize · Double-click to reset 50/50"
				return true
			}
		}
	}
	for _, tab := range ade.stageTabHits {
		if tab.contains(x, y) {
			a.hoverHint = tab.Hint
			return true
		}
	}
	for _, hit := range ade.overviewHits {
		if hit.contains(x, y) && hit.Hint != "" {
			a.hoverHint = hit.Hint
			return true
		}
	}
	return false
}

func (a *App) adeMouse(x, y, wheel int, press, fresh bool) bool {
	if !a.inADEMode() {
		return false
	}
	ade := a.ensureADE()
	m := a.ensureADEMux()

	// 1. Main Agent | Stage divider drag & double-click reset.
	if ade.stageDividerRect.W > 0 && ade.stageDividerRect.contains(x, y) {
		if fresh {
			if time.Since(ade.stageDivClickTime) < 400*time.Millisecond {
				ade.agentRatio = adeDefaultAgentRatio
				ade.stageDivClickTime = zeroTime
				a.notify("Reset ADE split ratio")
				return true
			}
			ade.stageDivClickTime = time.Now()
			a.drag = "adeStageDivider"
		}
		return true
	}

	// 2. Lane dividers drag & double-click reset.
	for _, div := range m.laneDividers {
		if div.Rect.contains(x, y) {
			if fresh {
				if time.Since(m.divClickTime) < 400*time.Millisecond && m.divClickAxis == div.Axis {
					if div.Axis == splitHorizontal {
						m.splitRatioH = 0.5
					} else {
						m.splitRatioV = 0.5
					}
					m.divClickTime = zeroTime
					a.notify("Reset lane split ratio to 50/50")
					return true
				}
				m.divClickTime = time.Now()
				m.divClickAxis = div.Axis
				if div.Axis == splitHorizontal {
					a.drag = "adeLaneDividerH"
				} else {
					a.drag = "adeLaneDividerV"
				}
			}
			return true
		}
	}

	// 3. Narrow switcher bar.
	if ade.narrowBarRect.H > 0 && ade.narrowBarRect.contains(x, y) {
		if fresh {
			for _, nh := range ade.narrowHits {
				if nh.contains(x, y) {
					if nh.Kind == "agent" {
						ade.narrowFocusStage = false
						a.focus = "acpInput"
					} else {
						a.adeSetStage(nh.Stage, true)
					}
					return true
				}
			}
		}
		return true
	}

	// 4. Lane Tab Bar clicks.
	if m.laneBarRect.H > 0 && m.laneBarRect.contains(x, y) {
		if fresh {
			for _, l := range m.lanes {
				if l == nil || l.TabRect.W <= 0 || !l.TabRect.contains(x, y) {
					continue
				}
				if len(m.lanes) > 1 && l.TabRect.W >= 8 && x >= l.TabRect.X+l.TabRect.W-2 {
					a.closeADELane(l.ID, false)
					return true
				}
				a.switchADELane(l.ID)
				a.focus = "acpInput"
				return true
			}
		}
		return true
	}

	// 5. Stage Tab Bar clicks.
	if ade.stageOpen && ade.stageBarRect.H > 0 && ade.stageBarRect.contains(x, y) {
		if fresh {
			for _, tab := range ade.stageTabHits {
				if tab.contains(x, y) {
					a.adeSetStage(tab.Tab, true)
					return true
				}
			}
		}
		return true
	}

	// 6. Overview Stage body scroll & item clicks.
	if ade.stageOpen && ade.stageTab == adeStageOverview && ade.overviewRect.contains(x, y) {
		if wheel != 0 {
			maxTop := max(0, ade.overviewTotal-max(1, ade.overviewRect.H-1))
			ade.overviewTop = max(0, min(maxTop, ade.overviewTop+wheel))
			return true
		}
		if fresh {
			a.focus = "adeOverview"
			for _, hit := range ade.overviewHits {
				if !hit.contains(x, y) {
					continue
				}
				for navIdx, nh := range ade.overviewNavHits {
					if nh.LineIdx == hit.LineIdx {
						ade.overviewSelected = navIdx
						break
					}
				}
				a.activateADEOverviewHit(hit)
				return true
			}
		}
		return true
	}

	_ = press
	return false
}

func (a *App) dragADEStageDivider(x int) {
	if !a.inADEMode() {
		return
	}
	ade := a.ade
	b := ade.workBounds
	if b.W <= 2 {
		return
	}
	ratio := float64(x-b.X) / float64(b.W-1)
	ade.agentRatio = clampADEAgentRatio(ratio)
}

func (a *App) dragADELaneDivider(axis splitAxis, x, y int) {
	if a.adeMux == nil {
		return
	}
	m := a.adeMux
	for _, div := range m.laneDividers {
		if div.Axis != axis {
			continue
		}
		if axis == splitHorizontal && div.Bounds.W > 2 {
			m.splitRatioH = clampLaneRatio(float64(x-div.Bounds.X) / float64(div.Bounds.W-1))
			return
		}
		if axis == splitVertical && div.Bounds.H > 2 {
			m.splitRatioV = clampLaneRatio(float64(y-div.Bounds.Y) / float64(div.Bounds.H-1))
			return
		}
	}
}
