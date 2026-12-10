package ui

import (
	"fmt"
	"path/filepath"
	"strings"

	"sunbook/internal/editor"
	"sunbook/internal/text"
)

func (a *App) docOpenPaneCount(d *editor.Document) int {
	if d == nil {
		return 0
	}
	count := 0
	for _, p := range a.editorPanes() {
		if p.hasDoc(d) {
			count++
		}
	}
	return count
}

func (a *App) docVisibleInOtherEditorPane(d *editor.Document, excludePaneID int) bool {
	if d == nil {
		return false
	}
	for _, p := range a.editorPanes() {
		if p.ID != excludePaneID && p.ActiveDoc == d {
			return true
		}
	}
	return false
}

func (a *App) ensureDocInMasterList(d *editor.Document) {
	if d == nil {
		return
	}
	for _, existing := range a.docs {
		if existing == d {
			return
		}
	}
	a.docs = append(a.docs, d)
}

// syncMasterDocsFromSinglePane keeps a.docs aligned with tab reorder operations
// when there is a single editor pane, preserving backward compatibility.
func (a *App) syncMasterDocsFromSinglePane() {
	eds := a.editorPanes()
	if len(eds) != 1 || len(eds[0].Tabs) == 0 {
		return
	}
	inPane := make(map[*editor.Document]bool, len(eds[0].Tabs))
	ordered := make([]*editor.Document, 0, len(a.docs))
	for _, d := range eds[0].Tabs {
		if d != nil && !inPane[d] {
			inPane[d] = true
			ordered = append(ordered, d)
		}
	}
	for _, d := range a.docs {
		if d != nil && !inPane[d] {
			ordered = append(ordered, d)
		}
	}
	a.docs = ordered
}

func (a *App) activateDocInPane(p *pane, d *editor.Document) {
	if d == nil {
		return
	}
	if p == nil || p.Kind != paneEditor {
		p = a.ensurePaneTree()
	}
	a.ensureDocInMasterList(d)
	a.cancelCompletion()
	a.clearLSPFloats()
	a.semanticSel = semanticSelectionState{}
	if a.docVisibleInOtherEditorPane(d, p.ID) {
		a.keepDocument(d)
	}
	a.rememberFile(d.Path)
	a.gitViewSeq++
	if a.comparison != nil {
		a.comparison.Active = false
	}
	if a.settingsTab != nil && a.settingsTab.Open && a.settingsTab.PaneID == p.ID {
		a.settingsTab.Active = false
	}
	if !p.hasDoc(d) {
		p.Tabs = append(p.Tabs, d)
	}
	p.ActiveDoc = d
	_ = p.activeView()
	a.activeEditorID = p.ID
	a.activePaneID = p.ID
	a.focus = "editor"
	a.dismissCompletion()
	if a.panelMaximized {
		a.panelMaximized = false
		if mp := a.findPane(a.maximizedPaneID); mp != nil && mp.isPanel() {
			a.maximizedPaneID = 0
		}
	}
	a.syncLegacyMirrors()
	a.onActiveEditorViewChanged(p)
	a.onGitDocumentActivated(d)
}

func (a *App) reorderTabInPane(p *pane, doc *editor.Document, slot int) {
	if p == nil || p.Kind != paneEditor || doc == nil {
		return
	}
	from := -1
	for i, d := range p.Tabs {
		if d == doc {
			from = i
			break
		}
	}
	if from < 0 {
		return
	}
	slot = max(0, min(slot, len(p.Tabs)))
	if slot > from {
		slot--
	}
	if slot == from {
		return
	}
	p.Tabs = append(p.Tabs[:from], p.Tabs[from+1:]...)
	p.Tabs = append(p.Tabs, nil)
	copy(p.Tabs[slot+1:], p.Tabs[slot:len(p.Tabs)-1])
	p.Tabs[slot] = doc
	a.syncMasterDocsFromSinglePane()
}

func (a *App) insertTabInPane(p *pane, doc *editor.Document, slot int) {
	if p == nil || p.Kind != paneEditor || doc == nil {
		return
	}
	if p.hasDoc(doc) {
		if slot >= 0 {
			a.reorderTabInPane(p, doc, slot)
		}
		return
	}
	if slot < 0 || slot > len(p.Tabs) {
		slot = len(p.Tabs)
	}
	p.Tabs = append(p.Tabs, nil)
	copy(p.Tabs[slot+1:], p.Tabs[slot:len(p.Tabs)-1])
	p.Tabs[slot] = doc
}

func (a *App) removeTabFromPaneOnly(p *pane, doc *editor.Document) (emptied bool) {
	if p == nil || p.Kind != paneEditor || doc == nil {
		return false
	}
	idx := -1
	for i, d := range p.Tabs {
		if d == doc {
			idx = i
			break
		}
	}
	if idx < 0 {
		return len(p.Tabs) == 0
	}
	p.Tabs = append(p.Tabs[:idx], p.Tabs[idx+1:]...)
	removedView := p.ViewCache[doc]
	delete(p.ViewCache, doc)
	if removedView != nil {
		stillUsed := false
		for _, other := range a.editorPanes() {
			if other != p && other.ViewCache != nil && other.ViewCache[doc] == removedView {
				stillUsed = true
				break
			}
		}
		if !stillUsed {
			removedView.Close()
		}
	}
	if p.ActiveDoc == doc {
		if len(p.Tabs) > 0 {
			nextIdx := min(idx, len(p.Tabs)-1)
			p.ActiveDoc = p.Tabs[nextIdx]
		} else {
			p.ActiveDoc = nil
		}
	}
	return len(p.Tabs) == 0
}

// moveTabToPane moves doc from srcPane into dstPane at slot (or appends when slot < 0).
// If srcPane becomes empty and another editor pane exists, srcPane collapses automatically.
func (a *App) moveTabToPane(doc *editor.Document, srcPane, dstPane *pane, slot int) {
	if doc == nil || dstPane == nil || dstPane.Kind != paneEditor {
		return
	}
	a.keepDocument(doc)
	if srcPane == dstPane {
		if slot >= 0 {
			a.reorderTabInPane(dstPane, doc, slot)
		}
		a.activateDocInPane(dstPane, doc)
		return
	}
	// Preserve cursor & scroll state when migrating the view to a pane that does not have one yet.
	var carriedView *editor.View
	if srcPane != nil && srcPane.ViewCache != nil {
		carriedView = srcPane.ViewCache[doc]
	}
	if srcPane != nil && srcPane.Kind == paneEditor {
		if emptied := a.removeTabFromPaneOnly(srcPane, doc); emptied && len(a.editorPanes()) > 1 {
			a.removePaneNode(srcPane.ID)
		}
	}
	if dstPane.ViewCache == nil {
		dstPane.ViewCache = map[*editor.Document]*editor.View{}
	}
	if dstPane.ViewCache[doc] == nil && carriedView != nil {
		dstPane.ViewCache[doc] = carriedView
	}
	a.insertTabInPane(dstPane, doc, slot)
	a.activateDocInPane(dstPane, doc)
	a.syncMasterDocsFromSinglePane()
}

// closeTabInPane closes doc inside p. When doc is still open in another editor pane,
// only this pane's copy is closed (no dirty save prompt). Otherwise closeDocument
// handles save confirmation and resource cleanup.
func (a *App) closeTabInPane(p *pane, doc *editor.Document) {
	if doc == nil {
		return
	}
	if p == nil || p.Kind != paneEditor {
		a.closeDocument(doc)
		return
	}
	if a.docOpenPaneCount(doc) > 1 {
		if emptied := a.removeTabFromPaneOnly(p, doc); emptied && len(a.editorPanes()) > 1 {
			a.removePaneNode(p.ID)
		}
		if ed := a.activeEditorPane(); ed != nil && ed.ActiveDoc != nil {
			a.activePaneID = ed.ID
			a.focus = a.activeEditorPaneFocus()
		}
		a.syncLegacyMirrors()
		return
	}
	// Last pane holding doc: confirm and close across the workspace.
	a.closeDocumentFromPane(p, doc)
}

func (a *App) mergeEditorPanes(srcPane, dstPane *pane) {
	if srcPane == nil || dstPane == nil || srcPane.ID == dstPane.ID || srcPane.Kind != paneEditor || dstPane.Kind != paneEditor {
		return
	}
	activeDoc := srcPane.ActiveDoc
	for _, doc := range srcPane.Tabs {
		if dstPane.ViewCache == nil {
			dstPane.ViewCache = map[*editor.Document]*editor.View{}
		}
		if dstPane.ViewCache[doc] == nil && srcPane.ViewCache != nil && srcPane.ViewCache[doc] != nil {
			dstPane.ViewCache[doc] = srcPane.ViewCache[doc]
		}
		if !dstPane.hasDoc(doc) {
			dstPane.Tabs = append(dstPane.Tabs, doc)
		}
	}
	a.removePaneNode(srcPane.ID)
	if activeDoc != nil && dstPane.hasDoc(activeDoc) {
		a.activateDocInPane(dstPane, activeDoc)
	} else if dstPane.ActiveDoc != nil {
		a.activateDocInPane(dstPane, dstPane.ActiveDoc)
	}
	a.syncMasterDocsFromSinglePane()
	a.syncLegacyMirrors()
}

func (a *App) canSplitMore(target *pane, axis splitAxis) (bool, string) {
	if a.nonHiddenPaneCount() >= maxTotalPanes {
		return false, fmt.Sprintf("Maximum of %d panes reached", maxTotalPanes)
	}
	if target != nil && target.Rect.W > 0 && target.Rect.H > 0 {
		if axis == splitHorizontal && target.Rect.W < minEditorPaneW*2+1 {
			return false, "Pane is too narrow to split horizontally"
		}
		if axis == splitVertical && target.Rect.H < minEditorPaneH*2+1 {
			return false, "Pane is too short to split vertically"
		}
	}
	return true, ""
}

func (a *App) splitEditorAxis(axis splitAxis) *pane {
	if a.pluginPreview() != nil {
		a.closePluginSplit()
	}
	if a.comparison != nil {
		a.comparison.Active = false
	}
	src := a.ensurePaneTree()
	if ok, reason := a.canSplitMore(src, axis); !ok {
		a.notify(reason)
		return nil
	}
	doc := src.ActiveDoc
	if doc == nil && len(a.docs) > 0 {
		doc = a.docs[0]
	}
	if doc == nil {
		return nil
	}
	a.keepDocument(doc)
	newP := a.newPane(paneEditor)
	if !a.splitPaneNode(src.ID, axis, false, newP, 0.5) {
		return nil
	}
	a.maximizedPaneID = 0
	a.panelMaximized = false
	a.activateDocInPane(newP, doc)
	if srcView := src.activeView(); srcView != nil {
		nv := newP.activeView()
		nv.Selections = append([]text.Selection(nil), srcView.Selections...)
		nv.Top = srcView.Top
		nv.TopSubRow = srcView.TopSubRow
		nv.Left = srcView.Left
	}
	a.syncLegacyMirrors()
	return newP
}

// splitPaneWithDoc creates a new editor pane split off targetPane on the given
// axis/side and places doc inside it. If srcPane != nil and srcPane has multiple
// tabs, doc is moved out of srcPane; if srcPane has only doc (or is nil), doc is
// shared/duplicated so source remains open.
func (a *App) splitPaneWithDoc(targetPane *pane, axis splitAxis, before bool, doc *editor.Document, srcPane *pane, rootDock bool) *pane {
	if doc == nil {
		return nil
	}
	if !rootDock {
		if ok, reason := a.canSplitMore(targetPane, axis); !ok {
			a.notify(reason)
			return nil
		}
	} else if a.nonHiddenPaneCount() >= maxTotalPanes {
		a.notify(fmt.Sprintf("Maximum of %d panes reached", maxTotalPanes))
		return nil
	}
	a.keepDocument(doc)
	a.ensureDocInMasterList(doc)

	var carriedView *editor.View
	moveOut := false
	collapseSrc := false
	if srcPane != nil && srcPane.Kind == paneEditor && srcPane.hasDoc(doc) {
		if len(srcPane.Tabs) > 1 {
			moveOut = true
		} else if (rootDock && len(a.editorPanes()) > 1) || (!rootDock && targetPane != nil && srcPane.ID != targetPane.ID) {
			moveOut = true
			collapseSrc = true
		}
	}
	if moveOut {
		if srcPane.ViewCache != nil {
			carriedView = srcPane.ViewCache[doc]
		}
		a.removeTabFromPaneOnly(srcPane, doc)
		if collapseSrc && len(a.editorPanes()) > 1 {
			a.removePaneNode(srcPane.ID)
		}
	}

	newP := a.newPane(paneEditor)
	if carriedView != nil {
		newP.ViewCache[doc] = carriedView
	}
	if rootDock {
		a.splitRootNode(axis, before, newP, 0.5, false)
	} else {
		if targetPane == nil {
			targetPane = a.ensurePaneTree()
		}
		a.splitPaneNode(targetPane.ID, axis, before, newP, 0.5)
	}
	a.maximizedPaneID = 0
	a.panelMaximized = false
	a.activateDocInPane(newP, doc)
	a.syncLegacyMirrors()
	return newP
}

func (a *App) closeActivePane() {
	p := a.activePane()
	if p == nil {
		return
	}
	a.closePaneByID(p.ID)
}

func (a *App) closePaneByID(paneID int) {
	p := a.findPane(paneID)
	if p == nil {
		return
	}
	if p.isPanel() {
		// Closing the only panel pane hides it (preserving its sessions); closing an
		// extra split panel pane closes all sessions it owns regardless of whether it
		// currently displays Terminal or Problems.
		if len(a.panelPanes()) <= 1 {
			a.hidePanel()
			return
		}
		wasActive := a.activePaneID == p.ID
		if a.maximizedPaneID == p.ID {
			a.maximizedPaneID = 0
			a.panelMaximized = false
		}
		tabs := append([]*terminalTab(nil), p.Terms...)
		for _, tab := range tabs {
			a.closeTerminalSession(tab)
		}
		if a.findPane(p.ID) != nil {
			a.removePaneNode(p.ID)
		}
		var survivingPanel *pane
		for _, sp := range a.panelPanes() {
			if !sp.Hidden {
				survivingPanel = sp
				break
			}
		}
		if survivingPanel == nil {
			a.panelVisible = false
			a.panelMaximized = false
		}
		if wasActive || a.findPane(a.activePaneID) == nil {
			if survivingPanel != nil {
				a.setActivePane(survivingPanel)
			} else if ed := a.activeEditorPane(); ed != nil {
				a.setActivePane(ed)
			} else {
				a.focus = a.activeEditorPaneFocus()
			}
		}
		if a.terminalActive == nil {
			if survivingPanel != nil && survivingPanel.Kind == paneTerminal && survivingPanel.ActiveTerm != nil {
				a.syncActiveTerminalFromPane(survivingPanel)
			} else if len(a.terminals) > 0 {
				next := a.terminals[len(a.terminals)-1]
				a.terminalActive = next
				a.term, a.termOffset, a.termExited = next.session, next.offset, next.exited
			}
		}
		a.syncLegacyMirrors()
		a.syncTerminalFocus()
		return
	}
	eds := a.editorPanes()
	if len(eds) <= 1 {
		a.notify("Cannot close the last editor pane")
		return
	}
	// Pick a surviving editor pane and merge unique tabs into it so no unsaved edits are lost.
	var dst *pane
	for _, ed := range eds {
		if ed.ID != p.ID {
			dst = ed
			break
		}
	}
	if dst == nil {
		return
	}
	// Move any tab that only lives in p into dst (or drop copies already open elsewhere).
	for _, doc := range p.Tabs {
		if !dst.hasDoc(doc) && a.docOpenPaneCount(doc) <= 1 {
			if dst.ViewCache == nil {
				dst.ViewCache = map[*editor.Document]*editor.View{}
			}
			if dst.ViewCache[doc] == nil && p.ViewCache != nil && p.ViewCache[doc] != nil {
				dst.ViewCache[doc] = p.ViewCache[doc]
			}
			dst.Tabs = append(dst.Tabs, doc)
		}
	}
	a.removePaneNode(p.ID)
	a.activateDocInPane(dst, dst.ActiveDoc)
	a.syncMasterDocsFromSinglePane()
	a.syncLegacyMirrors()
}

func (a *App) closeOtherPanes() {
	ed := a.activeEditorPane()
	if ed == nil {
		return
	}
	others := a.editorPanes()
	if len(others) <= 1 {
		return
	}
	keepDoc := ed.ActiveDoc
	for _, other := range others {
		if other.ID == ed.ID {
			continue
		}
		for _, doc := range other.Tabs {
			if ed.ViewCache == nil {
				ed.ViewCache = map[*editor.Document]*editor.View{}
			}
			if ed.ViewCache[doc] == nil && other.ViewCache != nil && other.ViewCache[doc] != nil {
				ed.ViewCache[doc] = other.ViewCache[doc]
			}
			if !ed.hasDoc(doc) {
				ed.Tabs = append(ed.Tabs, doc)
			}
		}
		a.removePaneNode(other.ID)
	}
	if keepDoc != nil {
		a.activateDocInPane(ed, keepDoc)
	}
	a.syncMasterDocsFromSinglePane()
	a.syncLegacyMirrors()
}

func (a *App) focusPaneDirection(dir string) {
	cur := a.activePane()
	if cur == nil {
		return
	}
	if next := a.spatialNeighborPane(cur, dir); next != nil {
		a.setActivePane(next)
		a.syncTerminalFocus()
		return
	}
	// Fallback when panes are collapsed on narrow terminals.
	if a.collapsedPaneCount > 0 {
		step := 1
		if dir == "left" || dir == "up" {
			step = -1
		}
		a.cycleVisiblePane(step)
		a.syncTerminalFocus()
	}
}

func (a *App) swapActivePane() {
	cur := a.activePane()
	if cur == nil {
		return
	}
	vis := a.visiblePanes()
	if len(vis) <= 1 {
		return
	}
	idx := 0
	for i, p := range vis {
		if p.ID == cur.ID {
			idx = i
			break
		}
	}
	next := vis[(idx+1)%len(vis)]
	if a.swapPaneNodes(cur.ID, next.ID) {
		a.syncLegacyMirrors()
		a.notify("Swapped panes")
	}
}

func (a *App) toggleSplitAxis() {
	cur := a.activePane()
	if cur == nil {
		return
	}
	if a.flipParentSplitAxis(cur.ID) {
		a.syncLegacyMirrors()
		a.notify("Flipped split orientation")
	} else {
		a.notify("Split a pane first to flip orientation")
	}
}

func (a *App) equalizeSplits() {
	equalizePaneTree(a.paneRoot)
	a.splitRatio = 0.5
	a.panelWidth = 40
	a.panelHeight = 12
	a.syncLegacyMirrors()
	a.notify("Reset split sizes")
}

func (a *App) toggleMaximizePane() {
	if a.inADEMode() && (a.focus == "acpInput" || a.focus == "acp") {
		a.toggleADELaneZoom()
		return
	}
	cur := a.activePane()
	if cur == nil {
		return
	}
	if a.maximizedPaneID == cur.ID {
		a.maximizedPaneID = 0
		a.panelMaximized = false
		a.notify("Restored split layout")
	} else {
		if a.nonHiddenPaneCount() <= 1 && !cur.isPanel() {
			a.notify("Only one pane is open")
			return
		}
		a.maximizedPaneID = cur.ID
		a.panelMaximized = cur.isPanel()
		a.notify("Maximized active pane · Ctrl+K M to restore")
	}
	a.syncLegacyMirrors()
}

func (a *App) resizeActivePane(axis splitAxis, delta float64) {
	cur := a.activePane()
	if cur == nil {
		return
	}
	// Walk upward from cur to find the nearest ancestor with the requested axis.
	var findAncestor func(n *paneNode) *paneNode
	findAncestor = func(n *paneNode) *paneNode {
		if n == nil || n.isLeaf() {
			return nil
		}
		var deeper *paneNode
		if nodeContainsPane(n.First, cur.ID) {
			deeper = findAncestor(n.First)
		} else if nodeContainsPane(n.Second, cur.ID) {
			deeper = findAncestor(n.Second)
		} else {
			return nil
		}
		if deeper != nil {
			return deeper
		}
		if n.Axis == axis {
			return n
		}
		return nil
	}
	anc := findAncestor(a.paneRoot)
	if anc == nil {
		return
	}
	sign := 1.0
	if nodeContainsPane(anc.Second, cur.ID) {
		sign = -1.0
	}
	anc.Ratio = clampRatio(anc.Ratio + sign*delta)
	if anc.PanelSplit {
		if axis == splitHorizontal {
			if nodeAllPanels(anc.Second, true) {
				a.panelWidth = max(minRootRightPanelW, int(float64(a.workArea.W)*(1.0-anc.Ratio)))
			} else {
				a.panelWidth = max(minRootRightPanelW, int(float64(a.workArea.W)*anc.Ratio))
			}
		} else {
			if nodeAllPanels(anc.Second, true) {
				a.panelHeight = max(3, int(float64(a.workArea.H)*(1.0-anc.Ratio))-1)
			} else {
				a.panelHeight = max(3, int(float64(a.workArea.H)*anc.Ratio)-1)
			}
		}
	}
	a.syncLegacyMirrors()
}

func (a *App) moveActiveTabToNextPane() {
	src := a.activeEditorPane()
	if src == nil || src.ActiveDoc == nil {
		return
	}
	doc := src.ActiveDoc
	eds := a.editorPanes()
	if len(eds) <= 1 {
		a.splitPaneWithDoc(src, splitHorizontal, false, doc, src, false)
		return
	}
	idx := 0
	for i, ed := range eds {
		if ed.ID == src.ID {
			idx = i
			break
		}
	}
	dst := eds[(idx+1)%len(eds)]
	a.moveTabToPane(doc, src, dst, -1)
}

func (a *App) executePaneAction(paneID int, action string) {
	p := a.findPane(paneID)
	if p == nil {
		return
	}
	a.setActivePane(p)
	switch action {
	case "splitRight":
		if p.Kind == paneEditor {
			a.splitEditorAxis(splitHorizontal)
		} else if p.Kind == paneTerminal {
			a.splitTerminalPane(splitHorizontal)
		}
	case "splitDown":
		if p.Kind == paneEditor {
			a.splitEditorAxis(splitVertical)
		} else if p.Kind == paneTerminal {
			a.splitTerminalPane(splitVertical)
		}
	case "maximize":
		a.toggleMaximizePane()
	case "closePane":
		a.closePaneByID(p.ID)
	}
}

// relocatePane moves an existing pane to a new split position (either relative to
// targetPane or docked along an outer root edge of the workspace).
func (a *App) relocatePane(src *pane, target *pane, edge string) {
	if src == nil {
		return
	}
	axis := splitHorizontal
	before := false
	rootDock := false
	switch edge {
	case "left":
		axis, before = splitHorizontal, true
	case "right":
		axis, before = splitHorizontal, false
	case "top":
		axis, before = splitVertical, true
	case "bottom":
		axis, before = splitVertical, false
	case "rootLeft":
		axis, before, rootDock = splitHorizontal, true, true
	case "rootRight":
		axis, before, rootDock = splitHorizontal, false, true
	case "rootTop":
		axis, before, rootDock = splitVertical, true, true
	case "rootBottom":
		axis, before, rootDock = splitVertical, false, true
	case "center":
		if target != nil && target.ID != src.ID {
			a.swapPaneNodes(src.ID, target.ID)
			a.setActivePane(src)
			a.syncLegacyMirrors()
		}
		return
	case "tabbar":
		if target == nil || target.ID == src.ID {
			return
		}
		if src.Kind == paneEditor && target.Kind == paneEditor {
			a.mergeEditorPanes(src, target)
		} else if src.Kind == paneTerminal && target.Kind == paneTerminal {
			a.mergeTerminalPanes(src, target)
		}
		return
	default:
		return
	}

	if !rootDock && (target == nil || target.ID == src.ID) {
		return
	}
	if a.paneRoot == nil || a.paneRoot.isLeaf() {
		return
	}
	if !a.removePaneNode(src.ID) {
		return
	}
	ratio := 0.5
	panelSplit := false
	if rootDock && src.isPanel() {
		panelSplit = true
		switch edge {
		case "rootLeft":
			a.panelDock = "left"
			ratio = 0.35
		case "rootRight":
			a.panelDock = "right"
			ratio = 0.65
		case "rootTop":
			a.panelDock = "top"
			ratio = 0.35
		case "rootBottom":
			a.panelDock = "bottom"
			ratio = 0.65
		}
	}
	if rootDock {
		a.splitRootNode(axis, before, src, ratio, panelSplit)
	} else {
		a.splitPaneNode(target.ID, axis, before, src, 0.5)
	}
	a.maximizedPaneID = 0
	a.panelMaximized = false
	a.setActivePane(src)
	a.syncLegacyMirrors()
	a.resizeAllVisibleTerminals()
}

// --- Terminal & Panel Pane Operations ---

func (a *App) attachNewPanelPane(kind paneKind) *pane {
	a.ensurePaneTree()
	if a.nonHiddenPaneCount() >= maxTotalPanes {
		a.notify(fmt.Sprintf("Maximum of %d panes reached", maxTotalPanes))
		return nil
	}
	p := a.newPane(kind)
	axis := splitVertical
	before := false
	ratio := 0.65
	switch a.panelDock {
	case "right":
		axis, before, ratio = splitHorizontal, false, 0.62
	case "left":
		axis, before, ratio = splitHorizontal, true, 0.38
	case "top":
		axis, before, ratio = splitVertical, true, 0.35
	default:
		axis, before, ratio = splitVertical, false, 0.65
	}
	a.splitRootNode(axis, before, p, ratio, true)
	return p
}

func (a *App) ensurePanelPane(kind paneKind) *pane {
	a.ensurePaneTree()
	panelName := "Problems"
	if kind == paneTerminal {
		panelName = "Terminal"
	}
	// Prefer currently active panel pane, or first panel pane matching kind, or any panel pane.
	if ap := a.findPane(a.activePaneID); ap != nil && ap.isPanel() {
		if !a.tryUnhidePane(ap) {
			return nil
		}
		ap.Kind = kind
		ap.PanelKind = panelName
		a.panelVisible = true
		return ap
	}
	panels := a.panelPanes()
	if len(panels) > 0 {
		var chosen *pane
		for _, pp := range panels {
			if !pp.Hidden && pp.Kind == kind {
				chosen = pp
				break
			}
		}
		if chosen == nil {
			for _, pp := range panels {
				if !pp.Hidden {
					chosen = pp
					break
				}
			}
		}
		if chosen == nil {
			for _, pp := range panels {
				if pp.Kind == kind {
					chosen = pp
					break
				}
			}
		}
		if chosen == nil {
			chosen = panels[0]
		}
		if !a.tryUnhidePane(chosen) {
			return nil
		}
		for _, pp := range panels {
			if pp.Hidden && a.nonHiddenPaneCount() < maxTotalPanes {
				pp.Hidden = false
			}
		}
		chosen.Kind = kind
		chosen.PanelKind = panelName
		a.panelVisible = true
		return chosen
	}
	p := a.attachNewPanelPane(kind)
	if p == nil {
		return nil
	}
	a.panelVisible = true
	return p
}

func (a *App) showPanelPanes() {
	panels := a.panelPanes()
	if len(panels) == 0 {
		kind := paneTerminal
		if a.panel == "Problems" {
			kind = paneProblems
		}
		if a.attachNewPanelPane(kind) == nil {
			a.syncLegacyMirrors()
			return
		}
		a.panelVisible = true
	} else {
		anyVisible := false
		for _, pp := range panels {
			if !pp.Hidden {
				anyVisible = true
			}
		}
		for _, pp := range panels {
			if pp.Hidden {
				if a.nonHiddenPaneCount() >= maxTotalPanes {
					break
				}
				pp.Hidden = false
				anyVisible = true
			}
		}
		if !anyVisible {
			a.notify(fmt.Sprintf("Maximum of %d panes reached", maxTotalPanes))
			a.syncLegacyMirrors()
			return
		}
		a.panelVisible = true
	}
	a.syncLegacyMirrors()
}

func (a *App) hidePanelPanes() {
	a.termPrefix = ""
	a.releaseTerminalMouseDrag()
	a.clearTerminalSelectDrag()
	a.panelVisible = false
	a.panelMaximized = false
	if mp := a.findPane(a.maximizedPaneID); mp != nil && mp.isPanel() {
		a.maximizedPaneID = 0
	}
	a.termFind = nil
	for _, pp := range a.panelPanes() {
		pp.Hidden = true
	}
	if a.focus == "terminal" || a.focus == "problems" {
		if ed := a.activeEditorPane(); ed != nil {
			a.activePaneID = ed.ID
		}
		a.focus = a.activeEditorPaneFocus()
	}
	a.syncLegacyMirrors()
	a.syncTerminalFocus()
}

// dockPanelTo moves the panel pane (or panel subtree) to the specified workspace
// root edge ("bottom", "right", "left", "top") without restarting any shell sessions.
func (a *App) dockPanelTo(edge string) {
	if edge != "bottom" && edge != "right" && edge != "left" && edge != "top" {
		return
	}
	a.panelDock = edge
	panels := a.panelPanes()
	if len(panels) == 0 {
		a.syncLegacyMirrors()
		return
	}
	// If root already separates all editors from all panels, simply adjust its axis/order!
	if a.paneRoot != nil && !a.paneRoot.isLeaf() {
		fEd, sPan := nodeAllEditors(a.paneRoot.First, true), nodeAllPanels(a.paneRoot.Second, true)
		fPan, sEd := nodeAllPanels(a.paneRoot.First, true), nodeAllEditors(a.paneRoot.Second, true)
		if (fEd && sPan) || (fPan && sEd) {
			edSub := a.paneRoot.First
			panSub := a.paneRoot.Second
			if fPan && sEd {
				panSub, edSub = a.paneRoot.First, a.paneRoot.Second
			}
			a.paneRoot.PanelSplit = true
			switch edge {
			case "right":
				a.paneRoot.Axis = splitHorizontal
				a.paneRoot.First, a.paneRoot.Second = edSub, panSub
				a.paneRoot.Ratio = 0.62
			case "left":
				a.paneRoot.Axis = splitHorizontal
				a.paneRoot.First, a.paneRoot.Second = panSub, edSub
				a.paneRoot.Ratio = 0.38
			case "top":
				a.paneRoot.Axis = splitVertical
				a.paneRoot.First, a.paneRoot.Second = panSub, edSub
				a.paneRoot.Ratio = 0.35
			default: // "bottom"
				a.paneRoot.Axis = splitVertical
				a.paneRoot.First, a.paneRoot.Second = edSub, panSub
				a.paneRoot.Ratio = 0.65
			}
			a.syncLegacyMirrors()
			a.layout()
			a.resizeAllVisibleTerminals()
			return
		}
	}

	// Otherwise extract the active panel pane and re-dock it at the root edge.
	target := a.activePanelPane()
	if target == nil {
		return
	}
	rootEdge := "rootBottom"
	switch edge {
	case "right":
		rootEdge = "rootRight"
	case "left":
		rootEdge = "rootLeft"
	case "top":
		rootEdge = "rootTop"
	}
	a.relocatePane(target, nil, rootEdge)
}

func (a *App) splitTerminalPane(axis splitAxis) *pane {
	target := a.activePane()
	if target == nil {
		target = a.ensurePaneTree()
	}
	if ok, reason := a.canSplitMore(target, axis); !ok {
		a.notify(reason)
		return nil
	}
	newP := a.newPane(paneTerminal)
	if !a.splitPaneNode(target.ID, axis, false, newP, 0.5) {
		return nil
	}
	a.panelVisible = true
	a.panel = "Terminal"
	a.maximizedPaneID = 0
	a.panelMaximized = false
	a.setActivePane(newP)
	a.layout()
	// Start a fresh shell session inside newP.
	a.newTerminalInPane(newP, a.root)
	return newP
}

// splitTerminalPaneWithExisting detaches an existing running terminalTab from srcPane
// and places it in a newly split paneTerminal at targetPane (or root edge) without restarting the shell.
func (a *App) splitTerminalPaneWithExisting(tab *terminalTab, srcPane, targetPane *pane, axis splitAxis, before, rootDock bool) *pane {
	if tab == nil || tab.closed {
		return nil
	}
	if !rootDock {
		if ok, reason := a.canSplitMore(targetPane, axis); !ok {
			a.notify(reason)
			return nil
		}
	} else if a.nonHiddenPaneCount() >= maxTotalPanes {
		a.notify(fmt.Sprintf("Maximum of %d panes reached", maxTotalPanes))
		return nil
	}
	// If srcPane only owns this single terminalTab, simply relocate srcPane instead of duplicating!
	if srcPane != nil && srcPane.Kind == paneTerminal && len(srcPane.Terms) <= 1 && srcPane.hasTerm(tab) {
		edge := "right"
		switch {
		case rootDock && axis == splitHorizontal && before:
			edge = "rootLeft"
		case rootDock && axis == splitHorizontal && !before:
			edge = "rootRight"
		case rootDock && axis == splitVertical && before:
			edge = "rootTop"
		case rootDock && axis == splitVertical && !before:
			edge = "rootBottom"
		case axis == splitHorizontal && before:
			edge = "left"
		case axis == splitHorizontal && !before:
			edge = "right"
		case axis == splitVertical && before:
			edge = "top"
		case axis == splitVertical && !before:
			edge = "bottom"
		}
		a.relocatePane(srcPane, targetPane, edge)
		return srcPane
	}
	if srcPane != nil {
		a.removeTermFromPaneOnly(srcPane, tab)
	}
	newP := a.newPane(paneTerminal)
	newP.Terms = []*terminalTab{tab}
	newP.ActiveTerm = tab
	if rootDock {
		a.splitRootNode(axis, before, newP, 0.65, true)
	} else {
		if targetPane == nil {
			targetPane = a.ensurePaneTree()
		}
		a.splitPaneNode(targetPane.ID, axis, before, newP, 0.5)
	}
	a.panelVisible = true
	a.panel = "Terminal"
	a.maximizedPaneID = 0
	a.panelMaximized = false
	a.setActivePane(newP)
	a.layout()
	a.resizeAllVisibleTerminals()
	a.syncTerminalFocus()
	return newP
}

func (a *App) removeTermFromPaneOnly(p *pane, tab *terminalTab) bool {
	if p == nil || !p.isPanel() || tab == nil {
		return false
	}
	idx := -1
	for i, candidate := range p.Terms {
		if candidate == tab {
			idx = i
			break
		}
	}
	if idx < 0 {
		p.pruneClosedTerms()
		return len(p.Terms) == 0
	}
	p.Terms = append(p.Terms[:idx], p.Terms[idx+1:]...)
	if p.ActiveTerm == tab {
		if len(p.Terms) > 0 {
			p.ActiveTerm = p.Terms[min(idx, len(p.Terms)-1)]
		} else {
			p.ActiveTerm = nil
		}
	}
	p.pruneClosedTerms()
	return len(p.Terms) == 0
}

func (a *App) moveTerminalTabToPane(tab *terminalTab, srcPane, dstPane *pane) {
	if tab == nil || tab.closed || dstPane == nil || dstPane.Kind != paneTerminal {
		return
	}
	if srcPane == dstPane {
		a.selectTerminalInPane(dstPane, tab)
		return
	}
	if srcPane != nil {
		if emptied := a.removeTermFromPaneOnly(srcPane, tab); emptied && len(a.panelPanes()) > 1 {
			a.removePaneNode(srcPane.ID)
		}
	}
	if !dstPane.hasTerm(tab) {
		dstPane.Terms = append(dstPane.Terms, tab)
	}
	a.selectTerminalInPane(dstPane, tab)
	a.layout()
	a.resizeAllVisibleTerminals()
}

func (a *App) mergeTerminalPanes(srcPane, dstPane *pane) {
	if srcPane == nil || dstPane == nil || srcPane.ID == dstPane.ID || srcPane.Kind != paneTerminal || dstPane.Kind != paneTerminal {
		return
	}
	activeTab := srcPane.ActiveTerm
	for _, tab := range srcPane.Terms {
		if !dstPane.hasTerm(tab) {
			dstPane.Terms = append(dstPane.Terms, tab)
		}
	}
	srcPane.Terms = nil
	srcPane.ActiveTerm = nil
	a.removePaneNode(srcPane.ID)
	if activeTab != nil {
		a.selectTerminalInPane(dstPane, activeTab)
	} else if dstPane.ActiveTerm != nil {
		a.selectTerminalInPane(dstPane, dstPane.ActiveTerm)
	}
	a.layout()
	a.resizeAllVisibleTerminals()
}

func (a *App) selectTerminalInPane(p *pane, tab *terminalTab) bool {
	if p == nil || !p.isPanel() || tab == nil || tab.closed {
		return false
	}
	if !a.tryUnhidePane(p) {
		return false
	}
	p.Kind = paneTerminal
	p.PanelKind = "Terminal"
	p.pruneClosedTerms()
	if !p.hasTerm(tab) {
		p.Terms = append(p.Terms, tab)
	}
	// If this pane is switching away from a tab that currently owns a mouse or
	// selection drag, complete/clear that drag before changing ActiveTerm.
	if a.termMouseDrag.paneID == p.ID && a.termMouseDrag.tab != nil && a.termMouseDrag.tab != tab {
		a.releaseTerminalMouseDrag()
	}
	if a.termSelectDrag.paneID == p.ID && a.termSelectDrag.tab != nil && a.termSelectDrag.tab != tab {
		a.clearTerminalSelectDrag()
	}
	// Persist previous active terminal's offset before switching.
	if a.terminalActive != nil {
		a.terminalActive.offset = a.termOffset
	}
	p.ActiveTerm = tab
	tab.unreadOutput = false
	tab.bell = false
	a.termPrefix = ""
	a.terminalMenu = nil
	a.panelVisible = true
	a.panel = "Terminal"
	a.activePaneID = p.ID
	a.focus = "terminal"
	a.syncActiveTerminalFromPane(p)
	if a.termFind != nil {
		a.refreshTerminalFind(false)
	}
	a.syncLegacyMirrors()
	a.syncTerminalFocus()
	return true
}

func (a *App) resizeAllVisibleTerminals() {
	for _, p := range a.visibleTerminalPanes() {
		if p.ActiveTerm != nil && p.ActiveTerm.session != nil && p.BodyRect.W > 0 && p.BodyRect.H > 0 {
			_ = p.ActiveTerm.session.Resize(max(1, p.BodyRect.W), max(1, p.BodyRect.H))
		}
	}
}

// openFileInTargetPane opens raw path as an editable tab inside targetPane (or split off it).
func (a *App) openFileInTargetPane(raw string, targetPane *pane, edge string, slot int, rootDock bool) {
	resolved := a.resolveOpenDocPath(raw)
	// Reuse already-open document if present in a.docs.
	var doc *editor.Document
	for _, d := range a.docs {
		if d.Path == resolved {
			doc = d
			break
		}
	}
	freshlyOpened := false
	if doc == nil {
		ws := a.workspace()
		opened, err := editor.OpenWith(ws.FileStore(), resolved)
		if err != nil {
			a.showError(err)
			return
		}
		doc = opened
		freshlyOpened = true
		a.docs = append(a.docs, doc)
		a.scheduleHighlight(doc)
		a.startLanguage(doc)
	}
	a.keepDocument(doc)

	switch edge {
	case "left", "right", "top", "bottom", "rootLeft", "rootRight", "rootTop", "rootBottom":
		axis := splitHorizontal
		before := false
		switch edge {
		case "left", "rootLeft":
			axis, before = splitHorizontal, true
		case "right", "rootRight":
			axis, before = splitHorizontal, false
		case "top", "rootTop":
			axis, before = splitVertical, true
		case "bottom", "rootBottom":
			axis, before = splitVertical, false
		}
		if a.splitPaneWithDoc(targetPane, axis, before, doc, nil, rootDock) == nil {
			if freshlyOpened && a.docOpenPaneCount(doc) == 0 {
				a.closeDocument(doc)
			}
			return
		}
	default:
		if targetPane == nil || targetPane.Kind != paneEditor {
			targetPane = a.ensurePaneTree()
		}
		a.insertTabInPane(targetPane, doc, slot)
		a.activateDocInPane(targetPane, doc)
	}
	a.reveal()
	a.notify("Opened " + filepath.Base(doc.Name()))
}

func paneDisplayLabel(p *pane, defaultShell string) string {
	if p == nil {
		return "Pane"
	}
	switch p.Kind {
	case paneEditor:
		if len(p.Tabs) > 1 {
			name := "Editor"
			if p.ActiveDoc != nil {
				name = p.ActiveDoc.Name()
			}
			return fmt.Sprintf("%s (+%d)", name, len(p.Tabs)-1)
		}
		if p.ActiveDoc != nil {
			return p.ActiveDoc.Name()
		}
		return "Editor"
	case paneTerminal:
		if p.ActiveTerm != nil {
			return fmt.Sprintf("%d · %s", p.ActiveTerm.id, p.ActiveTerm.displayName(defaultShell))
		}
		return "Terminal"
	case paneProblems:
		return "Problems"
	}
	return strings.TrimSpace(p.PanelKind)
}
