package ui

import (
	"fmt"
	"math"

	"sunbook/internal/editor"
)

type splitAxis uint8

const (
	splitNone       splitAxis = iota
	splitHorizontal           // Left | Right (vertical divider '│')
	splitVertical             // Top / Bottom (horizontal divider '─')
)

type paneKind uint8

const (
	paneEditor paneKind = iota
	paneTerminal
	paneProblems
)

const (
	maxTotalPanes      = 8
	minEditorPaneW     = 14
	minEditorPaneH     = 4
	minTerminalPaneW   = 20
	minTerminalPaneH   = 4
	minRootRightDockW  = 64
	minRootRightPanelW = 28
	minSplitRatio      = 0.15
	maxSplitRatio      = 0.85
)

type pane struct {
	ID        int
	Kind      paneKind
	Hidden    bool
	PanelKind string // "Terminal" or "Problems" for panel panes

	// Computed every frame by layoutWorkArea:
	Rect       rect
	TabBarRect rect
	HeaderRect rect
	BodyRect   rect
	ScrollRect rect
	Collapsed  bool

	// Editor pane state:
	Tabs         []*editor.Document
	ActiveDoc    *editor.Document
	ViewCache    map[*editor.Document]*editor.View
	TabScroll    int
	EditorRows   []editor.DisplayRow
	StickyLines  []stickyRenderedRow
	GhostVirtual ghostVirtualSpan

	// Terminal / panel pane state:
	Terms      []*terminalTab
	ActiveTerm *terminalTab
	ScrollTop  int
}

func (p *pane) isPanel() bool {
	return p != nil && (p.Kind == paneTerminal || p.Kind == paneProblems)
}

func (p *pane) activeView() *editor.View {
	if p == nil || p.Kind != paneEditor || p.ActiveDoc == nil {
		return nil
	}
	if p.ViewCache == nil {
		p.ViewCache = map[*editor.Document]*editor.View{}
	}
	v := p.ViewCache[p.ActiveDoc]
	if v == nil {
		v = editor.NewView(p.ActiveDoc)
		p.ViewCache[p.ActiveDoc] = v
	}
	return v
}

func (p *pane) hasDoc(d *editor.Document) bool {
	if p == nil || d == nil {
		return false
	}
	for _, tab := range p.Tabs {
		if tab == d {
			return true
		}
	}
	return false
}

func (p *pane) hasTerm(t *terminalTab) bool {
	if p == nil || t == nil {
		return false
	}
	for _, candidate := range p.Terms {
		if candidate == t {
			return true
		}
	}
	return false
}

func (p *pane) pruneClosedTerms() {
	if p == nil || !p.isPanel() {
		return
	}
	live := p.Terms[:0]
	for _, tab := range p.Terms {
		if tab != nil && !tab.closed {
			live = append(live, tab)
		}
	}
	p.Terms = live
	if p.ActiveTerm != nil && (p.ActiveTerm.closed || !p.hasTerm(p.ActiveTerm)) {
		p.ActiveTerm = nil
	}
	if p.ActiveTerm == nil && len(p.Terms) > 0 {
		p.ActiveTerm = p.Terms[0]
	}
}

func (p *pane) minSize(zen bool) (int, int) {
	if p == nil {
		return minEditorPaneW, minEditorPaneH
	}
	if p.isPanel() {
		return minTerminalPaneW, minTerminalPaneH
	}
	if zen {
		return 12, 3
	}
	return minEditorPaneW, minEditorPaneH
}

type paneNode struct {
	Axis       splitAxis
	Ratio      float64
	First      *paneNode
	Second     *paneNode
	Pane       *pane
	PanelSplit bool // True for root panel dock splits tracking panelWidth / panelHeight
}

func (n *paneNode) isLeaf() bool {
	return n != nil && n.Pane != nil
}

type paneDivider struct {
	Node   *paneNode
	Axis   splitAxis
	Rect   rect
	Bounds rect
}

type paneTabHit struct {
	rect
	PaneID  int
	Doc     *editor.Document // nil represents a special tab (diff or settings)
	Special string           // "" (doc) | "diff" | "settings"
}

type paneActionHit struct {
	rect
	PaneID int
	Action string // "splitRight" | "splitDown" | "closePane" | "maximize"
	Label  string
	Hint   string
}

func (a *App) newPane(kind paneKind) *pane {
	a.nextPaneID++
	p := &pane{
		ID:        a.nextPaneID,
		Kind:      kind,
		ViewCache: map[*editor.Document]*editor.View{},
	}
	if kind == paneTerminal {
		p.PanelKind = "Terminal"
	} else if kind == paneProblems {
		p.PanelKind = "Problems"
	}
	return p
}

func (a *App) initPaneTree() {
	p := a.newPane(paneEditor)
	a.paneRoot = &paneNode{Pane: p}
	a.activePaneID = p.ID
	a.activeEditorID = p.ID
	a.maximizedPaneID = 0
	a.lastMirroredSplitRatio = a.splitRatio
}

func (a *App) ensurePaneTree() *pane {
	if a.paneRoot == nil {
		a.initPaneTree()
	}
	ed := a.activeEditorPane()
	if ed == nil {
		eds := a.editorPanes()
		if len(eds) > 0 {
			ed = eds[0]
			a.activeEditorID = ed.ID
		} else {
			a.initPaneTree()
			ed = a.paneRoot.Pane
		}
	}
	if a.findPane(a.activePaneID) == nil {
		a.activePaneID = ed.ID
	}
	return ed
}

func (a *App) walkPanes(fn func(*pane)) {
	var walk func(*paneNode)
	walk = func(n *paneNode) {
		if n == nil {
			return
		}
		if n.isLeaf() {
			fn(n.Pane)
			return
		}
		walk(n.First)
		walk(n.Second)
	}
	walk(a.paneRoot)
}

func (a *App) allPanes() []*pane {
	var out []*pane
	a.walkPanes(func(p *pane) {
		out = append(out, p)
	})
	return out
}

func (a *App) editorPanes() []*pane {
	var out []*pane
	a.walkPanes(func(p *pane) {
		if p.Kind == paneEditor && !p.Hidden {
			out = append(out, p)
		}
	})
	return out
}

func (a *App) panelPanes() []*pane {
	var out []*pane
	a.walkPanes(func(p *pane) {
		if p.isPanel() {
			out = append(out, p)
		}
	})
	return out
}

func (a *App) visiblePanes() []*pane {
	var out []*pane
	a.walkPanes(func(p *pane) {
		if !p.Hidden && !p.Collapsed && p.Rect.W > 0 && p.Rect.H > 0 {
			out = append(out, p)
		}
	})
	return out
}

func (a *App) visibleTerminalPanes() []*pane {
	var out []*pane
	a.walkPanes(func(p *pane) {
		if p.Kind == paneTerminal && !p.Hidden && !p.Collapsed && p.Rect.W > 0 && p.Rect.H > 0 {
			out = append(out, p)
		}
	})
	return out
}

func (a *App) nonHiddenPaneCount() int {
	count := 0
	a.walkPanes(func(p *pane) {
		if !p.Hidden {
			count++
		}
	})
	return count
}

// tryUnhidePane reveals a hidden pane only if doing so stays within maxTotalPanes.
// Already-visible panes return true immediately.
func (a *App) tryUnhidePane(p *pane) bool {
	if p == nil {
		return false
	}
	if !p.Hidden {
		return true
	}
	if a.nonHiddenPaneCount() >= maxTotalPanes {
		a.notify(fmt.Sprintf("Maximum of %d panes reached", maxTotalPanes))
		return false
	}
	p.Hidden = false
	return true
}

func (a *App) findPane(id int) *pane {
	if id == 0 || a.paneRoot == nil {
		return nil
	}
	var found *pane
	a.walkPanes(func(p *pane) {
		if p.ID == id {
			found = p
		}
	})
	return found
}

func (a *App) activePane() *pane {
	if p := a.findPane(a.activePaneID); p != nil && !p.Hidden {
		return p
	}
	return a.activeEditorPane()
}

func (a *App) activeEditorPane() *pane {
	if p := a.findPane(a.activeEditorID); p != nil && p.Kind == paneEditor && !p.Hidden {
		return p
	}
	eds := a.editorPanes()
	if len(eds) > 0 {
		a.activeEditorID = eds[0].ID
		return eds[0]
	}
	return nil
}

func (a *App) activePanelPane() *pane {
	if p := a.findPane(a.activePaneID); p != nil && p.isPanel() {
		return p
	}
	panels := a.panelPanes()
	for _, p := range panels {
		if !p.Hidden {
			return p
		}
	}
	if len(panels) > 0 {
		return panels[0]
	}
	return nil
}

func (a *App) paneForTerminalTab(tab *terminalTab) *pane {
	if tab == nil {
		return nil
	}
	var found *pane
	a.walkPanes(func(p *pane) {
		if found == nil && p.isPanel() && p.hasTerm(tab) {
			found = p
		}
	})
	return found
}

func (a *App) setActivePane(p *pane) bool {
	if p == nil {
		return false
	}
	if p.isPanel() && !a.tryUnhidePane(p) {
		return false
	}
	a.activePaneID = p.ID
	switch p.Kind {
	case paneEditor:
		a.activeEditorID = p.ID
		if a.settingsTabActiveInPane(p) {
			a.focus = "settings"
		} else {
			a.focus = "editor"
		}
		if a.panelMaximized {
			a.panelMaximized = false
			if mp := a.findPane(a.maximizedPaneID); mp != nil && mp.isPanel() {
				a.maximizedPaneID = 0
			}
		}
	case paneTerminal:
		a.panel = "Terminal"
		a.panelVisible = true
		a.focus = "terminal"
		if p.ActiveTerm != nil {
			a.syncActiveTerminalFromPane(p)
		}
	case paneProblems:
		a.panel = "Problems"
		a.panelVisible = true
		a.focus = "problems"
	}
	a.syncLegacyMirrors()
	if p.Kind == paneEditor {
		a.onActiveEditorViewChanged(p)
	}
	return true
}

func (a *App) onActiveEditorViewChanged(p *pane) {
	if p == nil || p.Kind != paneEditor {
		return
	}
	v := p.activeView()
	a.clearSnippetsNotForView(v)
	if a.docHighlight != nil && (v == nil || a.docHighlight.Doc != v.Doc) {
		a.clearDocHighlights()
	}
	if v != nil {
		a.scheduleDocHighlight()
	}
	if a.editorFind != nil {
		a.editorFind.PaneID = p.ID
		a.syncEditorFindToActiveDoc()
	}
}

func (a *App) findNodeAndParent(targetID int) (node, parent *paneNode) {
	var search func(cur, par *paneNode) bool
	search = func(cur, par *paneNode) bool {
		if cur == nil {
			return false
		}
		if cur.isLeaf() {
			if cur.Pane.ID == targetID {
				node, parent = cur, par
				return true
			}
			return false
		}
		return search(cur.First, cur) || search(cur.Second, cur)
	}
	search(a.paneRoot, nil)
	return node, parent
}

func (a *App) splitPaneNode(targetID int, axis splitAxis, before bool, newP *pane, ratio float64) bool {
	if newP == nil || (axis != splitHorizontal && axis != splitVertical) {
		return false
	}
	target, parent := a.findNodeAndParent(targetID)
	if target == nil {
		return false
	}
	if ratio < minSplitRatio || ratio > maxSplitRatio {
		ratio = 0.5
	}
	newLeaf := &paneNode{Pane: newP}
	var branch *paneNode
	if before {
		branch = &paneNode{Axis: axis, Ratio: ratio, First: newLeaf, Second: target}
	} else {
		branch = &paneNode{Axis: axis, Ratio: ratio, First: target, Second: newLeaf}
	}
	if parent == nil {
		a.paneRoot = branch
	} else if parent.First == target {
		parent.First = branch
	} else {
		parent.Second = branch
	}
	return true
}

func (a *App) splitRootNode(axis splitAxis, before bool, newP *pane, ratio float64, panelSplit bool) {
	if newP == nil || (axis != splitHorizontal && axis != splitVertical) {
		return
	}
	if ratio < minSplitRatio || ratio > maxSplitRatio {
		ratio = 0.5
	}
	newLeaf := &paneNode{Pane: newP}
	if a.paneRoot == nil {
		a.paneRoot = newLeaf
		return
	}
	if before {
		a.paneRoot = &paneNode{Axis: axis, Ratio: ratio, First: newLeaf, Second: a.paneRoot, PanelSplit: panelSplit}
	} else {
		a.paneRoot = &paneNode{Axis: axis, Ratio: ratio, First: a.paneRoot, Second: newLeaf, PanelSplit: panelSplit}
	}
}

func (a *App) removePaneNode(targetID int) bool {
	target, parent := a.findNodeAndParent(targetID)
	if target == nil || parent == nil {
		return false
	}
	sibling := parent.Second
	if parent.Second == target {
		sibling = parent.First
	}
	// Replace parent in grandparent (or root).
	var replace func(cur **paneNode) bool
	replace = func(cur **paneNode) bool {
		if *cur == nil {
			return false
		}
		if *cur == parent {
			*cur = sibling
			return true
		}
		if (*cur).isLeaf() {
			return false
		}
		return replace(&(*cur).First) || replace(&(*cur).Second)
	}
	if !replace(&a.paneRoot) {
		return false
	}
	if a.maximizedPaneID == targetID {
		a.maximizedPaneID = 0
		a.panelMaximized = false
	}
	if a.dragDivider == parent {
		a.dragDivider = nil
		a.drag = ""
	}
	if a.hoverDivider == parent {
		a.hoverDivider = nil
	}
	if a.settingsTab != nil && a.settingsTab.Open && a.settingsTab.PaneID == targetID {
		a.closeSettingsTab()
	}
	if a.activeEditorID == targetID {
		eds := a.editorPanes()
		if len(eds) > 0 {
			a.activeEditorID = eds[0].ID
		}
	}
	if a.activePaneID == targetID {
		a.activePaneID = a.activeEditorID
		if p := a.findPane(a.activePaneID); p != nil && p.Kind == paneEditor {
			a.focus = a.activeEditorPaneFocus()
		}
	}
	return true
}

func (a *App) swapPaneNodes(idA, idB int) bool {
	if idA == idB {
		return false
	}
	nodeA, _ := a.findNodeAndParent(idA)
	nodeB, _ := a.findNodeAndParent(idB)
	if nodeA == nil || nodeB == nil || !nodeA.isLeaf() || !nodeB.isLeaf() {
		return false
	}
	nodeA.Pane, nodeB.Pane = nodeB.Pane, nodeA.Pane
	return true
}

func (a *App) flipParentSplitAxis(paneID int) bool {
	_, parent := a.findNodeAndParent(paneID)
	if parent == nil {
		return false
	}
	if parent.Axis == splitHorizontal {
		parent.Axis = splitVertical
	} else if parent.Axis == splitVertical {
		parent.Axis = splitHorizontal
	}
	parent.PanelSplit = false
	return true
}

func equalizePaneTree(n *paneNode) {
	if n == nil || n.isLeaf() {
		return
	}
	n.Ratio = 0.5
	equalizePaneTree(n.First)
	equalizePaneTree(n.Second)
}

func nodeContainsPane(n *paneNode, paneID int) bool {
	if n == nil || paneID == 0 {
		return false
	}
	if n.isLeaf() {
		return n.Pane.ID == paneID
	}
	return nodeContainsPane(n.First, paneID) || nodeContainsPane(n.Second, paneID)
}

func nodeHasVisible(n *paneNode, allowPanels bool) bool {
	if n == nil {
		return false
	}
	if n.isLeaf() {
		if n.Pane.Hidden {
			return false
		}
		if n.Pane.isPanel() && !allowPanels {
			return false
		}
		return true
	}
	return nodeHasVisible(n.First, allowPanels) || nodeHasVisible(n.Second, allowPanels)
}

func nodeAllPanels(n *paneNode, allowPanels bool) bool {
	if n == nil {
		return false
	}
	if n.isLeaf() {
		if n.Pane.Hidden || (n.Pane.isPanel() && !allowPanels) {
			return true
		}
		return n.Pane.isPanel()
	}
	return nodeAllPanels(n.First, allowPanels) && nodeAllPanels(n.Second, allowPanels)
}

func nodeAllEditors(n *paneNode, allowPanels bool) bool {
	if n == nil {
		return false
	}
	if n.isLeaf() {
		if n.Pane.Hidden || (n.Pane.isPanel() && !allowPanels) {
			return true
		}
		return n.Pane.Kind == paneEditor
	}
	return nodeAllEditors(n.First, allowPanels) && nodeAllEditors(n.Second, allowPanels)
}

func nodeMinSize(n *paneNode, allowPanels, zen bool) (int, int) {
	if n == nil {
		return 0, 0
	}
	if n.isLeaf() {
		if n.Pane.Hidden || (n.Pane.isPanel() && !allowPanels) {
			return 0, 0
		}
		return n.Pane.minSize(zen)
	}
	vis1 := nodeHasVisible(n.First, allowPanels)
	vis2 := nodeHasVisible(n.Second, allowPanels)
	if !vis1 && !vis2 {
		return 0, 0
	}
	if !vis1 {
		return nodeMinSize(n.Second, allowPanels, zen)
	}
	if !vis2 {
		return nodeMinSize(n.First, allowPanels, zen)
	}
	w1, h1 := nodeMinSize(n.First, allowPanels, zen)
	w2, h2 := nodeMinSize(n.Second, allowPanels, zen)
	if n.Axis == splitHorizontal {
		return w1 + 1 + w2, max(h1, h2)
	}
	return max(w1, w2), h1 + 1 + h2
}

func markSubtreeCollapsed(n *paneNode) {
	if n == nil {
		return
	}
	if n.isLeaf() {
		p := n.Pane
		p.Collapsed = true
		p.Rect = rect{}
		p.TabBarRect = rect{}
		p.HeaderRect = rect{}
		p.BodyRect = rect{}
		p.ScrollRect = rect{}
		return
	}
	markSubtreeCollapsed(n.First)
	markSubtreeCollapsed(n.Second)
}

func (a *App) assignLeafRects(p *pane, r rect, zen bool, multiEditor bool) {
	p.Collapsed = false
	p.Rect = r
	p.TabBarRect = rect{}
	p.HeaderRect = rect{}
	p.BodyRect = rect{}
	p.ScrollRect = rect{}
	if r.W <= 0 || r.H <= 0 {
		p.Collapsed = true
		return
	}
	if p.Kind == paneEditor {
		if zen {
			if multiEditor && r.H >= 3 {
				p.HeaderRect = rect{r.X, r.Y, r.W, 1}
				p.BodyRect = rect{r.X, r.Y + 1, r.W, max(0, r.H-1)}
			} else {
				p.BodyRect = r
			}
			return
		}
		switch {
		case r.H >= 5:
			p.TabBarRect = rect{r.X, r.Y, r.W, 1}
			p.HeaderRect = rect{r.X, r.Y + 1, r.W, 1}
			p.BodyRect = rect{r.X, r.Y + 2, r.W, r.H - 2}
		case r.H >= 3:
			p.TabBarRect = rect{r.X, r.Y, r.W, 1}
			p.BodyRect = rect{r.X, r.Y + 1, r.W, r.H - 1}
		default:
			p.BodyRect = r
		}
		return
	}

	// Terminal or Problems pane: 1-row header + body (plus 1-col terminal scrollbar).
	p.HeaderRect = rect{r.X, r.Y, r.W, 1}
	bodyH := max(0, r.H-1)
	if p.Kind == paneTerminal && r.W > 2 {
		p.BodyRect = rect{r.X, r.Y + 1, r.W - 1, bodyH}
		p.ScrollRect = rect{r.X + r.W - 1, r.Y + 1, 1, bodyH}
	} else {
		p.BodyRect = rect{r.X, r.Y + 1, r.W, bodyH}
	}
}

func (a *App) reconcileLegacyMutations() {
	a.ensurePaneTree()

	// 1. Legacy direct mutation of a.active (0 or 1) in tests:
	eds := a.editorPanes()
	if a.active != a.lastMirroredActive && a.active >= 0 && a.active < len(eds) {
		a.activeEditorID = eds[a.active].ID
		if a.focus == "editor" {
			a.activePaneID = a.activeEditorID
		}
	}

	// 2. Legacy direct mutation of a.splitRatio in tests:
	if a.splitRatio != a.lastMirroredSplitRatio && a.splitRatio >= minSplitRatio && a.splitRatio <= maxSplitRatio {
		if n := a.primaryEditorSplitNode(); n != nil {
			n.Ratio = a.splitRatio
		}
	}

	// 3. Legacy direct mutation of a.panelVisible / a.panel / a.panelDock in tests:
	if a.panelVisible != a.lastMirroredPanelVis {
		if a.panelVisible {
			kind := paneTerminal
			if a.panel == "Problems" {
				kind = paneProblems
			}
			p := a.activePanelPane()
			if p == nil {
				if a.attachNewPanelPane(kind) == nil {
					a.panelVisible = false
				}
			} else {
				anyVisible := !p.Hidden
				if p.Hidden && a.nonHiddenPaneCount() < maxTotalPanes {
					p.Hidden = false
					anyVisible = true
				}
				for _, pp := range a.panelPanes() {
					if pp.Hidden && a.nonHiddenPaneCount() < maxTotalPanes {
						pp.Hidden = false
						anyVisible = true
					}
				}
				if !anyVisible {
					a.panelVisible = false
					a.notify(fmt.Sprintf("Maximum of %d panes reached", maxTotalPanes))
				} else {
					p.Kind = kind
					p.PanelKind = a.panel
				}
			}
		} else {
			for _, pp := range a.panelPanes() {
				pp.Hidden = true
			}
		}
	}
	if a.panel != a.lastMirroredPanel && a.panelVisible {
		if p := a.activePanelPane(); p != nil {
			if a.panel == "Problems" {
				p.Kind = paneProblems
				p.PanelKind = "Problems"
			} else {
				p.Kind = paneTerminal
				p.PanelKind = "Terminal"
			}
		}
	}
	if a.panelDock != a.lastMirroredPanelDock && a.panelDock != "" {
		if len(a.panelPanes()) > 0 {
			a.dockPanelTo(a.panelDock)
		}
	}
	if a.panelMaximized != a.lastMirroredPanelMax {
		if a.panelMaximized {
			if p := a.activePanelPane(); p != nil && !p.Hidden {
				a.maximizedPaneID = p.ID
			}
		} else if mp := a.findPane(a.maximizedPaneID); mp != nil && mp.isPanel() {
			a.maximizedPaneID = 0
		}
	}
}

func (a *App) primaryEditorSplitNode() *paneNode {
	var found *paneNode
	var walk func(*paneNode)
	walk = func(n *paneNode) {
		if n == nil || n.isLeaf() || found != nil {
			return
		}
		if nodeAllEditors(n.First, false) && nodeAllEditors(n.Second, false) &&
			nodeHasVisible(n.First, false) && nodeHasVisible(n.Second, false) {
			found = n
			return
		}
		walk(n.First)
		walk(n.Second)
	}
	walk(a.paneRoot)
	return found
}

func (a *App) layoutWorkArea(workArea rect, screenH int) {
	a.reconcileLegacyMutations()
	a.workArea = workArea
	a.dividers = nil
	a.collapsedPaneCount = 0

	zenEditor := a.zen && !a.comparing() && a.pluginPreview() == nil
	allowPanels := a.panelVisible && !zenEditor && screenH >= 14

	// Clear maximized state if user focused an editor while a panel was maximized.
	if a.maximizedPaneID != 0 {
		mp := a.findPane(a.maximizedPaneID)
		if mp == nil || mp.Hidden || (mp.isPanel() && !allowPanels) {
			a.maximizedPaneID = 0
			a.panelMaximized = false
		} else if mp.isPanel() && (a.focus == "editor" || a.focus == "diff" || a.focus == "markdown" || a.focus == "settings" || a.focus == "settingsSearch") {
			a.maximizedPaneID = 0
			a.panelMaximized = false
		}
	}

	if a.maximizedPaneID != 0 {
		mp := a.findPane(a.maximizedPaneID)
		markSubtreeCollapsed(a.paneRoot)
		a.assignLeafRects(mp, workArea, zenEditor, false)
		a.editorArea = workArea
		if mp.isPanel() {
			a.editorArea = rect{workArea.X, workArea.Y, workArea.W, 0}
		}
		a.countCollapsedPanes(allowPanels)
		a.syncLegacyMirrors()
		return
	}

	// Count total visible editors to decide whether Zen mode shows compact headers.
	multiEditor := len(a.editorPanes()) > 1

	// Record each laid-out node's bounds so editorArea (used by Git comparison
	// and legacy callers) can be derived explicitly after layout completes.
	nodeRects := make(map[*paneNode]rect, 16)

	// Track root panel divider for backward-compatible a.panelDivider mirror.
	var rootPanelDivider rect

	var layoutNode func(n *paneNode, r rect, isRoot bool)
	layoutNode = func(n *paneNode, r rect, isRoot bool) {
		if n == nil {
			return
		}
		nodeRects[n] = r
		if n.isLeaf() {
			p := n.Pane
			if p.Hidden || (p.isPanel() && !allowPanels) {
				markSubtreeCollapsed(n)
				return
			}
			a.assignLeafRects(p, r, zenEditor, multiEditor)
			return
		}
		vis1 := nodeHasVisible(n.First, allowPanels)
		vis2 := nodeHasVisible(n.Second, allowPanels)
		if !vis1 && !vis2 {
			markSubtreeCollapsed(n)
			return
		}
		if !vis1 {
			markSubtreeCollapsed(n.First)
			layoutNode(n.Second, r, isRoot)
			return
		}
		if !vis2 {
			markSubtreeCollapsed(n.Second)
			layoutNode(n.First, r, isRoot)
			return
		}

		// Determine effective axis (with non-destructive narrow-screen fallback for right-docked panels).
		effAxis := n.Axis
		firstIsPanels := nodeAllPanels(n.First, allowPanels)
		secondIsPanels := nodeAllPanels(n.Second, allowPanels)
		firstIsEditors := nodeAllEditors(n.First, allowPanels)
		secondIsEditors := nodeAllEditors(n.Second, allowPanels)
		isRootPanelEdge := isRoot && ((firstIsEditors && secondIsPanels) || (firstIsPanels && secondIsEditors))

		// Preserve existing right-dock fallback: when root panel is docked right and
		// workspace width < 64, temporarily stack panel at the bottom without losing
		// the user's preferred panelDock = "right".
		rightFallbackToBottom := false
		if isRootPanelEdge && effAxis == splitHorizontal && secondIsPanels && n.PanelSplit && r.W < minRootRightDockW {
			effAxis = splitVertical
			rightFallbackToBottom = true
		}

		// Check if both children fit in r along effAxis; if not, gracefully collapse
		// the inactive sibling branch without losing its state.
		w1Min, h1Min := nodeMinSize(n.First, allowPanels, zenEditor)
		w2Min, h2Min := nodeMinSize(n.Second, allowPanels, zenEditor)
		if effAxis == splitHorizontal {
			minLeft := w1Min
			minRight := w2Min
			if firstIsEditors && secondIsEditors {
				// Match legacy 30-col threshold for 2 side-by-side editors.
				minLeft = max(12, minLeft)
				minRight = max(13, minRight)
				if minLeft+1+minRight < 30 {
					minLeft, minRight = 14, 15
				}
			}
			if r.W < minLeft+1+minRight {
				keepFirst := a.preferFirstBranch(n, allowPanels)
				if keepFirst {
					markSubtreeCollapsed(n.Second)
					layoutNode(n.First, r, isRoot)
				} else {
					markSubtreeCollapsed(n.First)
					layoutNode(n.Second, r, isRoot)
				}
				return
			}
			firstW := int(math.Round(float64(r.W-1) * clampRatio(n.Ratio)))
			if isRootPanelEdge && n.PanelSplit {
				if secondIsPanels {
					pw := max(minRootRightPanelW, min(a.panelWidth, r.W-31))
					firstW = r.W - 1 - pw
				} else if firstIsPanels {
					pw := max(minRootRightPanelW, min(a.panelWidth, r.W-31))
					firstW = pw
				}
			}
			firstW = max(minLeft, min(r.W-1-minRight, firstW))
			secondW := r.W - 1 - firstW
			r1 := rect{r.X, r.Y, firstW, r.H}
			divRect := rect{r.X + firstW, r.Y, 1, r.H}
			r2 := rect{r.X + firstW + 1, r.Y, secondW, r.H}

			if isRootPanelEdge {
				rootPanelDivider = divRect
			}
			a.dividers = append(a.dividers, paneDivider{Node: n, Axis: effAxis, Rect: divRect, Bounds: r})
			layoutNode(n.First, r1, false)
			layoutNode(n.Second, r2, false)
			return
		}

		// Vertical split (Top / Bottom)
		minTop := max(3, h1Min)
		minBottom := max(3, h2Min)
		if r.H < minTop+1+minBottom {
			keepFirst := a.preferFirstBranch(n, allowPanels)
			if keepFirst {
				markSubtreeCollapsed(n.Second)
				layoutNode(n.First, r, isRoot)
			} else {
				markSubtreeCollapsed(n.First)
				layoutNode(n.Second, r, isRoot)
			}
			return
		}
		firstH := int(math.Round(float64(r.H-1) * clampRatio(n.Ratio)))
		if isRootPanelEdge && (n.PanelSplit || rightFallbackToBottom) {
			// panelHeight tracks panel body height; total panel height = body + 1 header row.
			ph := max(3, min(a.panelHeight, max(3, r.H-minTop-2)))
			panelTotalH := ph + 1
			if secondIsPanels {
				firstH = r.H - 1 - panelTotalH
			} else if firstIsPanels {
				firstH = panelTotalH
			}
		}
		firstH = max(minTop, min(r.H-1-minBottom, firstH))
		secondH := r.H - 1 - firstH
		r1 := rect{r.X, r.Y, r.W, firstH}
		divRect := rect{r.X, r.Y + firstH, r.W, 1}
		r2 := rect{r.X, r.Y + firstH + 1, r.W, secondH}

		if isRootPanelEdge {
			rootPanelDivider = divRect
		}
		a.dividers = append(a.dividers, paneDivider{Node: n, Axis: effAxis, Rect: divRect, Bounds: r})
		layoutNode(n.First, r1, false)
		layoutNode(n.Second, r2, false)
	}

	layoutNode(a.paneRoot, workArea, true)

	// Fallback: if the active pane somehow got collapsed, ensure an active visible pane is tracked.
	if ap := a.findPane(a.activePaneID); ap == nil || ap.Hidden || ap.Collapsed {
		if ed := a.activeEditorPane(); ed != nil && !ed.Collapsed {
			a.activePaneID = ed.ID
		} else if vis := a.visiblePanes(); len(vis) > 0 {
			a.activePaneID = vis[0].ID
			if vis[0].Kind == paneEditor {
				a.activeEditorID = vis[0].ID
			}
		}
	}

	a.editorArea = deriveEditorArea(a.paneRoot, nodeRects, a.activeEditorID, workArea)
	a.panelDivider = rootPanelDivider
	a.countCollapsedPanes(allowPanels)
	a.syncLegacyMirrors()
}

func rectsOverlap(a, b rect) bool {
	if a.W <= 0 || a.H <= 0 || b.W <= 0 || b.H <= 0 {
		return false
	}
	return a.X < b.X+b.W && a.X+a.W > b.X && a.Y < b.Y+b.H && a.Y+a.H > b.Y
}

func nodeHasLaidOutKind(n *paneNode, panel bool) bool {
	if n == nil {
		return false
	}
	if n.isLeaf() {
		p := n.Pane
		if p == nil || p.Hidden || p.Collapsed || p.Rect.W <= 0 || p.Rect.H <= 0 {
			return false
		}
		return p.isPanel() == panel
	}
	return nodeHasLaidOutKind(n.First, panel) || nodeHasLaidOutKind(n.Second, panel)
}

func nodeContainsLaidOutPane(n *paneNode, id int) bool {
	if n == nil || id == 0 {
		return false
	}
	if n.isLeaf() {
		p := n.Pane
		return p != nil && p.ID == id && !p.Hidden && !p.Collapsed && p.Rect.W > 0 && p.Rect.H > 0
	}
	return nodeContainsLaidOutPane(n.First, id) || nodeContainsLaidOutPane(n.Second, id)
}

// deriveEditorArea returns the bounds of the largest laid-out editor-only
// subtree containing activeEditorID. With no visible panels this is workArea;
// with a root-docked panel this is the full editor subtree; in mixed nested
// layouts this stays inside the active editor subtree without overlapping any
// visible panel.
func deriveEditorArea(root *paneNode, nodeRects map[*paneNode]rect, activeEditorID int, fallback rect) rect {
	if root == nil {
		return fallback
	}
	var find func(n *paneNode, requireActive bool) (rect, bool)
	find = func(n *paneNode, requireActive bool) (rect, bool) {
		if n == nil || !nodeHasLaidOutKind(n, false) {
			return rect{}, false
		}
		if r, ok := nodeRects[n]; ok && r.W > 0 && r.H > 0 {
			if !nodeHasLaidOutKind(n, true) && (!requireActive || activeEditorID == 0 || nodeContainsLaidOutPane(n, activeEditorID)) {
				return r, true
			}
		}
		if n.isLeaf() {
			return rect{}, false
		}
		if r, ok := find(n.First, requireActive); ok {
			return r, true
		}
		if r, ok := find(n.Second, requireActive); ok {
			return r, true
		}
		return rect{}, false
	}
	if r, ok := find(root, true); ok {
		return r
	}
	if activeEditorID != 0 {
		if r, ok := find(root, false); ok {
			return r
		}
	}
	return fallback
}

func (a *App) preferFirstBranch(n *paneNode, allowPanels bool) bool {
	if nodeContainsPane(n.First, a.activePaneID) {
		return true
	}
	if nodeContainsPane(n.Second, a.activePaneID) {
		return false
	}
	if nodeContainsPane(n.First, a.activeEditorID) {
		return true
	}
	if nodeContainsPane(n.Second, a.activeEditorID) {
		return false
	}
	return nodeHasVisible(n.First, false)
}

func (a *App) countCollapsedPanes(allowPanels bool) {
	collapsed := 0
	a.walkPanes(func(p *pane) {
		if !p.Hidden && (!p.isPanel() || allowPanels) && p.Collapsed {
			collapsed++
		}
	})
	a.collapsedPaneCount = collapsed
}

func clampRatio(r float64) float64 {
	if r < minSplitRatio {
		return minSplitRatio
	}
	if r > maxSplitRatio {
		return maxSplitRatio
	}
	return r
}

// syncLegacyMirrors projects the unified pane tree onto the historical 2-pane
// editor and single-panel fields so existing subsystems and tests stay aligned.
func (a *App) syncLegacyMirrors() {
	eds := a.editorPanes()
	a.views = [2]*editor.View{}
	a.rects = [2]rect{}
	a.editorRows = [2][]editor.DisplayRow{}
	a.ghostVirtual = [2]ghostVirtualSpan{}
	a.split = len(eds) > 1

	activeIdx := 0
	for i, ed := range eds {
		if ed.ID == a.activeEditorID {
			activeIdx = i
			break
		}
	}
	// If there are more than 2 editors and the active one is at index >= 2,
	// project active into slot 1 so legacy code using a.rects[a.active] always
	// gets the active editor's real rect.
	var slotPanes [2]*pane
	if len(eds) > 0 {
		slotPanes[0] = eds[0]
	}
	if len(eds) > 1 {
		if activeIdx >= 2 {
			slotPanes[1] = eds[activeIdx]
			activeIdx = 1
		} else {
			slotPanes[1] = eds[1]
		}
	}
	for i, p := range slotPanes {
		if p == nil {
			continue
		}
		a.views[i] = p.activeView()
		if !p.Collapsed {
			a.rects[i] = p.BodyRect
		}
		a.editorRows[i] = p.EditorRows
		a.ghostVirtual[i] = p.GhostVirtual
	}
	if a.rects[1].W == 0 && len(eds) <= 1 {
		activeIdx = 0
	} else if slotPanes[1] != nil && slotPanes[1].Collapsed {
		activeIdx = 0
	}
	a.active = activeIdx
	if n := a.primaryEditorSplitNode(); n != nil {
		if a.splitRatio != a.lastMirroredSplitRatio && a.splitRatio >= minSplitRatio && a.splitRatio <= maxSplitRatio {
			n.Ratio = a.splitRatio
		} else {
			a.splitRatio = n.Ratio
		}
	}

	// Mirror active/primary visible panel pane.
	var panelP *pane
	if ap := a.findPane(a.activePaneID); ap != nil && ap.isPanel() && !ap.Hidden && !ap.Collapsed {
		panelP = ap
	}
	if panelP == nil {
		for _, pp := range a.panelPanes() {
			if !pp.Hidden && !pp.Collapsed {
				panelP = pp
				break
			}
		}
	}
	if panelP != nil {
		a.panelRect = panelP.BodyRect
		a.panelHeaderRect = panelP.HeaderRect
		a.panelScrollRect = panelP.ScrollRect
		if panelP.Kind == paneTerminal {
			a.panel = "Terminal"
			if panelP.ActiveTerm != nil {
				a.syncActiveTerminalFromPane(panelP)
			}
		} else if panelP.Kind == paneProblems {
			a.panel = "Problems"
		}
		// If no root panel divider was recorded (e.g., nested terminal split),
		// pick the divider adjacent to panelP so legacy divider checks still see a valid rect.
		if a.panelDivider.W == 0 && a.panelDivider.H == 0 {
			for _, d := range a.dividers {
				if nodeContainsPane(d.Node, panelP.ID) {
					a.panelDivider = d.Rect
					break
				}
			}
		}
	} else {
		a.panelRect = rect{}
		a.panelHeaderRect = rect{}
		a.panelScrollRect = rect{}
		if !a.panelVisible {
			a.panelDivider = rect{}
		}
	}

	a.lastMirroredActive = a.active
	a.lastMirroredSplitRatio = a.splitRatio
	a.lastMirroredPanelVis = a.panelVisible
	a.lastMirroredPanel = a.panel
	a.lastMirroredPanelDock = a.panelDock
	a.lastMirroredPanelMax = a.panelMaximized
}

func (a *App) syncActiveTerminalFromPane(p *pane) {
	if p == nil || !p.isPanel() {
		return
	}
	p.pruneClosedTerms()
	tab := p.ActiveTerm
	a.terminalActive = tab
	if tab != nil && !tab.closed {
		a.term = tab.session
		a.termOffset = tab.offset
		a.termExited = tab.exited
		if tab.session != nil {
			a.termScrollTop = max(0, terminalScrollbackLen(tab.session)-tab.offset)
			p.ScrollTop = a.termScrollTop
		} else {
			a.termScrollTop = 0
			p.ScrollTop = 0
		}
	} else {
		a.term, a.termOffset, a.termExited, a.termScrollTop = nil, 0, false, 0
		p.ScrollTop = 0
	}
}

func (a *App) paneAt(x, y int) *pane {
	var hit *pane
	a.walkPanes(func(p *pane) {
		if hit == nil && !p.Hidden && !p.Collapsed && p.Rect.contains(x, y) {
			hit = p
		}
	})
	return hit
}

func (a *App) dividerAt(x, y int) *paneDivider {
	for i := range a.dividers {
		if a.comparing() && rectsOverlap(a.dividers[i].Rect, a.editorArea) {
			continue
		}
		if a.dividers[i].Rect.contains(x, y) {
			return &a.dividers[i]
		}
	}
	return nil
}

func (a *App) spatialNeighborPane(from *pane, dir string) *pane {
	if from == nil || from.Rect.W == 0 || from.Rect.H == 0 {
		return nil
	}
	fx := float64(from.Rect.X) + float64(from.Rect.W)/2.0
	fy := float64(from.Rect.Y) + float64(from.Rect.H)/2.0

	var best *pane
	bestScore := math.MaxFloat64
	for _, cand := range a.visiblePanes() {
		if cand.ID == from.ID {
			continue
		}
		cx := float64(cand.Rect.X) + float64(cand.Rect.W)/2.0
		cy := float64(cand.Rect.Y) + float64(cand.Rect.H)/2.0
		var primary, secondary float64
		var overlap int
		switch dir {
		case "left":
			if cand.Rect.X+cand.Rect.W > from.Rect.X {
				continue
			}
			primary = float64(from.Rect.X - (cand.Rect.X + cand.Rect.W))
			overlap = min(from.Rect.Y+from.Rect.H, cand.Rect.Y+cand.Rect.H) - max(from.Rect.Y, cand.Rect.Y)
			secondary = math.Abs(fy - cy)
		case "right":
			if cand.Rect.X < from.Rect.X+from.Rect.W {
				continue
			}
			primary = float64(cand.Rect.X - (from.Rect.X + from.Rect.W))
			overlap = min(from.Rect.Y+from.Rect.H, cand.Rect.Y+cand.Rect.H) - max(from.Rect.Y, cand.Rect.Y)
			secondary = math.Abs(fy - cy)
		case "up":
			if cand.Rect.Y+cand.Rect.H > from.Rect.Y {
				continue
			}
			primary = float64(from.Rect.Y - (cand.Rect.Y + cand.Rect.H))
			overlap = min(from.Rect.X+from.Rect.W, cand.Rect.X+cand.Rect.W) - max(from.Rect.X, cand.Rect.X)
			secondary = math.Abs(fx - cx)
		case "down":
			if cand.Rect.Y < from.Rect.Y+from.Rect.H {
				continue
			}
			primary = float64(cand.Rect.Y - (from.Rect.Y + from.Rect.H))
			overlap = min(from.Rect.X+from.Rect.W, cand.Rect.X+cand.Rect.W) - max(from.Rect.X, cand.Rect.X)
			secondary = math.Abs(fx - cx)
		default:
			continue
		}
		penalty := 0.0
		if overlap <= 0 {
			penalty = 1000.0
		}
		score := primary*10.0 + secondary + penalty
		if score < bestScore {
			bestScore = score
			best = cand
		}
	}
	return best
}

func (a *App) cycleVisiblePane(dir int) *pane {
	vis := a.visiblePanes()
	if len(vis) <= 1 {
		// If panes are collapsed due to narrow screen, cycle all non-hidden panes
		// so the user can still reach collapsed panes!
		var all []*pane
		a.walkPanes(func(p *pane) {
			if !p.Hidden {
				all = append(all, p)
			}
		})
		vis = all
	}
	if len(vis) == 0 {
		return nil
	}
	idx := 0
	for i, p := range vis {
		if p.ID == a.activePaneID {
			idx = i
			break
		}
	}
	next := vis[(idx+dir+len(vis))%len(vis)]
	a.setActivePane(next)
	return next
}

// drawPaneDividers renders all split dividers with exact Unicode box-drawing
// junctions ('├', '┤', '┬', '┴', '┼') and hover/drag accent highlighting.
func (a *App) drawPaneDividers() {
	if len(a.dividers) == 0 {
		return
	}
	type cellPos struct{ x, y int }
	const (
		bitUp    = 1 << 0
		bitDown  = 1 << 1
		bitLeft  = 1 << 2
		bitRight = 1 << 3
	)
	masks := make(map[cellPos]uint8, len(a.dividers)*16)
	activeCells := make(map[cellPos]bool)
	hoverCells := make(map[cellPos]bool)

	// Mark every divider cell's primary orientation.
	vertSet := make(map[cellPos]bool, len(a.dividers)*16)
	horizSet := make(map[cellPos]bool, len(a.dividers)*16)
	for _, d := range a.dividers {
		if a.comparing() && rectsOverlap(d.Rect, a.editorArea) {
			continue
		}
		isActive := a.drag == "paneDivider" && a.dragDivider == d.Node
		isHover := a.hoverDivider == d.Node
		if d.Axis == splitHorizontal {
			for y := d.Rect.Y; y < d.Rect.Y+d.Rect.H; y++ {
				pos := cellPos{d.Rect.X, y}
				vertSet[pos] = true
				masks[pos] |= bitUp | bitDown
				if isActive {
					activeCells[pos] = true
				} else if isHover {
					hoverCells[pos] = true
				}
			}
		} else {
			for x := d.Rect.X; x < d.Rect.X+d.Rect.W; x++ {
				pos := cellPos{x, d.Rect.Y}
				horizSet[pos] = true
				masks[pos] |= bitLeft | bitRight
				if isActive {
					activeCells[pos] = true
				} else if isHover {
					hoverCells[pos] = true
				}
			}
		}
	}

	// Connect T-junctions where a vertical divider terminates against a horizontal
	// divider (or vice versa) across adjacent cells.
	for pos := range horizSet {
		if vertSet[cellPos{pos.x, pos.y - 1}] {
			masks[pos] |= bitUp
		}
		if vertSet[cellPos{pos.x, pos.y + 1}] {
			masks[pos] |= bitDown
		}
	}
	for pos := range vertSet {
		if horizSet[cellPos{pos.x - 1, pos.y}] {
			masks[pos] |= bitLeft
		}
		if horizSet[cellPos{pos.x + 1, pos.y}] {
			masks[pos] |= bitRight
		}
	}

	glyphFor := func(mask uint8) string {
		switch mask {
		case bitUp | bitDown | bitLeft | bitRight:
			return "┼"
		case bitUp | bitDown | bitRight:
			return "├"
		case bitUp | bitDown | bitLeft:
			return "┤"
		case bitDown | bitLeft | bitRight:
			return "┬"
		case bitUp | bitLeft | bitRight:
			return "┴"
		case bitLeft | bitRight:
			return "─"
		default:
			return "│"
		}
	}

	normalStyle := a.base.Foreground(a.colors.border)
	hoverStyle := a.base.Foreground(a.colors.muted).Bold(true)
	dragStyle := a.base.Foreground(a.accent.GetForeground()).Bold(true)

	for pos, mask := range masks {
		st := normalStyle
		if activeCells[pos] {
			st = dragStyle
		} else if hoverCells[pos] {
			st = hoverStyle
		}
		a.put(pos.x, pos.y, 1, glyphFor(mask), st)
	}
}

func (a *App) dragPaneDividerTo(x, y int) {
	node := a.dragDivider
	if node == nil {
		return
	}
	var div *paneDivider
	for i := range a.dividers {
		if a.dividers[i].Node == node {
			div = &a.dividers[i]
			break
		}
	}
	if div == nil {
		return
	}
	b := div.Bounds
	if div.Axis == splitHorizontal {
		span := max(1, b.W-1)
		ratio := clampRatio(float64(x-b.X) / float64(span))
		node.Ratio = ratio
		if node.PanelSplit {
			if nodeAllPanels(node.Second, true) {
				a.panelWidth = max(minRootRightPanelW, b.X+b.W-x-1)
			} else if nodeAllPanels(node.First, true) {
				a.panelWidth = max(minRootRightPanelW, x-b.X)
			}
		}
		pct := int(math.Round(ratio * 100))
		a.hoverHint = fmt.Sprintf("Resize split · %d%% / %d%% · Double-click to reset 50/50", pct, 100-pct)
	} else {
		span := max(1, b.H-1)
		ratio := clampRatio(float64(y-b.Y) / float64(span))
		node.Ratio = ratio
		if node.PanelSplit {
			if nodeAllPanels(node.Second, true) {
				// panelHeight is body height (excluding 1-row panel header).
				a.panelHeight = max(3, b.Y+b.H-y-2)
			} else if nodeAllPanels(node.First, true) {
				a.panelHeight = max(3, y-b.Y-1)
			}
		}
		pct := int(math.Round(ratio * 100))
		a.hoverHint = fmt.Sprintf("Resize split · %d%% / %d%% · Double-click to reset 50/50", pct, 100-pct)
	}
	a.syncLegacyMirrors()
}
