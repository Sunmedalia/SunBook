package ui

import (
	"fmt"
	"path/filepath"
	"strings"

	"sunbook/internal/editor"
	"sunbook/internal/text"
)

type dragKind uint8

const (
	dragEditorTab dragKind = iota
	dragPane
	dragTerminalTab
	dragExplorerFile
)

type tabDragState struct {
	Kind           dragKind
	Doc, Previous  *editor.Document
	TermTab        *terminalTab
	ExplorerPath   string
	Label          string
	SourcePaneID   int
	SourceGroup    int // Legacy mirror
	StartX, StartY int
	CursorX        int
	CursorY        int
	Moving         bool

	TargetPaneID int
	Slot         int
	Group        int    // Legacy mirror
	Edge         string // "left"|"right"|"top"|"bottom"|"center"|"tabbar"|"rootLeft"|"rootRight"|"rootTop"|"rootBottom"
	ActionLabel  string
	Preview      rect
	RootDock     bool
}

func (a *App) legacyGroupIndex(p *pane) int {
	if p == nil || p.Kind != paneEditor {
		return -1
	}
	eds := a.editorPanes()
	for i, ed := range eds {
		if ed.ID == p.ID {
			if i == 0 {
				return 0
			}
			return 1
		}
	}
	return -1
}

func (a *App) cancelTabDrag() {
	d := a.tabDrag
	if d == nil {
		return
	}
	a.tabDrag = nil
	a.hoverHint = ""
	if (d.Kind == dragEditorTab || d.Kind == dragExplorerFile) && d.Previous != nil && d.Previous != d.Doc {
		if src := a.findPane(d.SourcePaneID); src != nil && src.Kind == paneEditor && src.hasDoc(d.Previous) {
			if d.Kind == dragExplorerFile && d.Doc != nil && a.isPreviewDoc(d.Doc) && src.hasDoc(d.Doc) {
				a.removeTabFromPaneOnly(src, d.Doc)
				if a.docOpenPaneCount(d.Doc) == 0 {
					a.closeDocument(d.Doc)
				}
			}
			a.activateDocInPane(src, d.Previous)
		}
	}
}

func (a *App) moveTabDrag(x, y int, pressed bool) {
	d := a.tabDrag
	if d == nil {
		return
	}
	d.CursorX, d.CursorY = x, y
	if !d.Moving && abs(x-d.StartX)+abs(y-d.StartY) >= 2 {
		if d.Kind == dragEditorTab && d.Doc != nil {
			a.keepDocument(d.Doc)
		}
		d.Moving = true
	}
	if !d.Moving {
		if !pressed {
			a.tabDrag = nil
			// A plain click on a terminal session button opens the session menu.
			if d.Kind == dragTerminalTab {
				if src := a.findPane(d.SourcePaneID); src != nil {
					a.setActivePane(src)
				}
				a.chooseTerminal()
			}
		}
		return
	}

	a.updateDragTarget(x, y)

	if pressed {
		return
	}
	a.tabDrag = nil
	a.hoverHint = ""
	a.commitTabDrag(d)
}

func (a *App) updateDragTarget(x, y int) {
	d := a.tabDrag
	d.TargetPaneID = 0
	d.Slot = -1
	d.Group = -1
	d.Edge = ""
	d.ActionLabel = ""
	d.Preview = rect{}
	d.RootDock = false

	itemLabel := d.Label
	if itemLabel == "" {
		switch d.Kind {
		case dragEditorTab:
			if d.Doc != nil {
				itemLabel = d.Doc.Name()
			}
		case dragPane:
			itemLabel = paneDisplayLabel(a.findPane(d.SourcePaneID), a.effectiveShell())
		case dragTerminalTab:
			if d.TermTab != nil {
				itemLabel = fmt.Sprintf("%d · %s", d.TermTab.id, d.TermTab.displayName(a.effectiveShell()))
			}
		case dragExplorerFile:
			itemLabel = filepath.Base(d.ExplorerPath)
		}
	}

	srcPane := a.findPane(d.SourcePaneID)
	vis := a.visiblePanes()

	// 1. Check per-pane tab bars (editor tabs / explorer file insertion, or editor pane merge).
	if d.Kind == dragEditorTab || d.Kind == dragExplorerFile || (d.Kind == dragPane && srcPane != nil && srcPane.Kind == paneEditor) {
		for _, p := range vis {
			if p.Kind != paneEditor || p.TabBarRect.H == 0 || !p.TabBarRect.contains(x, y) {
				continue
			}
			if d.Kind == dragPane {
				if p.ID == d.SourcePaneID {
					a.hoverHint = "Drag pane to another pane or edge to move, split, or merge · Esc cancels"
					return
				}
				d.TargetPaneID = p.ID
				d.Edge = "tabbar"
				d.Preview = p.Rect
				d.ActionLabel = fmt.Sprintf("⊞ Merge %s into pane", itemLabel)
				a.hoverHint = "Drop on tab bar to merge all tabs into this pane · Esc cancels"
				return
			}
			slot, caretX := a.tabInsertSlotInPane(p, x)
			d.TargetPaneID = p.ID
			d.Slot = slot
			d.Edge = "tabbar"
			d.Preview = rect{caretX, p.TabBarRect.Y, 1, 1}
			if p.ID == d.SourcePaneID {
				a.hoverHint = "Drop to reorder tab · drag onto pane edge to split · Esc cancels"
			} else {
				a.hoverHint = fmt.Sprintf("Drop to move %s into this pane's tab bar · Esc cancels", itemLabel)
			}
			return
		}
	}

	// 2. Check terminal pane headers for merging a dragged terminal pane or moving a terminal tab.
	if d.Kind == dragTerminalTab || (d.Kind == dragPane && srcPane != nil && srcPane.Kind == paneTerminal) {
		for _, p := range vis {
			if p.Kind != paneTerminal || p.ID == d.SourcePaneID || !p.HeaderRect.contains(x, y) {
				continue
			}
			d.TargetPaneID = p.ID
			d.Edge = "tabbar"
			d.Preview = p.Rect
			if d.Kind == dragPane {
				d.ActionLabel = "⊞ Merge Terminals"
				a.hoverHint = "Drop on terminal header to merge sessions · Esc cancels"
			} else {
				d.ActionLabel = fmt.Sprintf("⇥ Move %s Here", itemLabel)
				a.hoverHint = "Drop on terminal header to move session here · Esc cancels"
			}
			return
		}
	}

	// 3. Check outer workspace root-dock edges when >= 2 panes are already visible.
	if len(vis) >= 2 && a.workArea.contains(x, y) && a.nonHiddenPaneCount() < maxTotalPanes || (len(vis) >= 2 && d.Kind == dragPane && a.workArea.contains(x, y)) {
		if rootEdge, preview := a.detectRootDockEdge(x, y); rootEdge != "" {
			d.Edge = rootEdge
			d.RootDock = true
			d.Preview = preview
			d.ActionLabel = formatDropAction(rootEdge, itemLabel, true)
			a.hoverHint = "Drop at workspace edge for full-span dock · move inward to split a pane · Esc cancels"
			return
		}
	}

	// 4. Check individual visible panes using 5-zone hit testing.
	target := a.paneAt(x, y)
	if target == nil {
		a.hoverHint = "Drag onto a pane or edge to split / combine · Esc cancels"
		return
	}

	zone := a.detectPaneZone(target, x, y)
	canSplitH, _ := a.canSplitMore(target, splitHorizontal)
	canSplitV, _ := a.canSplitMore(target, splitVertical)
	// Relocating an existing pane does not increase total pane count.
	if d.Kind == dragPane {
		canSplitH = target.Rect.W >= minEditorPaneW*2+1
		canSplitV = target.Rect.H >= minEditorPaneH*2+1
	}

	// Enforce splittability along chosen edge.
	if (zone == "left" || zone == "right") && !canSplitH {
		zone = "center"
	}
	if (zone == "top" || zone == "bottom") && !canSplitV {
		zone = "center"
	}

	// Cross-kind center drops automatically snap to the nearest splittable edge.
	if zone == "center" {
		crossKind := false
		switch d.Kind {
		case dragEditorTab, dragExplorerFile:
			crossKind = target.Kind != paneEditor
		case dragTerminalTab:
			crossKind = target.Kind != paneTerminal
		}
		if crossKind {
			zone = a.nearestSplittableEdge(target, x, y, canSplitH, canSplitV)
			if zone == "" {
				a.hoverHint = "Pane is too small to split further · Esc cancels"
				return
			}
		}
	}

	// Dragging a pane onto itself (non-root) is a no-op.
	if d.Kind == dragPane && target.ID == d.SourcePaneID {
		a.hoverHint = "Drag pane to another pane or outer workspace edge · Esc cancels"
		return
	}

	d.TargetPaneID = target.ID
	d.Edge = zone
	if zone == "center" {
		if target.Kind == paneEditor {
			d.Group = a.legacyGroupIndex(target)
		}
		d.Preview = target.Rect
		switch d.Kind {
		case dragPane:
			d.ActionLabel = "⇄ Swap Panes"
			a.hoverHint = "Drop in center to swap panes · drop on edge to split · tab bar to merge · Esc cancels"
		case dragTerminalTab:
			d.ActionLabel = fmt.Sprintf("⇥ Move %s Here", itemLabel)
			a.hoverHint = "Drop to move terminal session into this pane · Esc cancels"
		case dragExplorerFile:
			d.ActionLabel = fmt.Sprintf("Open %s Here", itemLabel)
			a.hoverHint = "Drop to open file in this pane · drop on edge to split · Esc cancels"
		default: // dragEditorTab
			if target.ID == d.SourcePaneID {
				d.ActionLabel = fmt.Sprintf("Keep %s in pane", itemLabel)
				a.hoverHint = "Drag to an edge to split · drag to another pane to move · Esc cancels"
			} else {
				d.ActionLabel = fmt.Sprintf("⇥ Move %s Here", itemLabel)
				a.hoverHint = "Drop in center to move tab · drop on edge to split · Esc cancels"
			}
		}
		return
	}

	d.Preview = splitPreviewRect(target.Rect, zone)
	d.ActionLabel = formatDropAction(zone, itemLabel, false)
	a.hoverHint = "Drop to split · center moves/swaps · workspace outer edge for full dock · Esc cancels"
}

func (a *App) tabInsertSlotInPane(p *pane, x int) (int, int) {
	slot := len(p.Tabs)
	caret := p.TabBarRect.X + max(0, p.TabBarRect.W-1)
	matchedAny := false
	for _, tab := range a.paneTabHits {
		if tab.PaneID != p.ID || tab.Doc == nil {
			continue
		}
		matchedAny = true
		index := len(p.Tabs)
		for i, doc := range p.Tabs {
			if doc == tab.Doc {
				index = i
				break
			}
		}
		if x < tab.X+tab.W/2 {
			return index, tab.X
		}
		slot = index + 1
		caret = min(p.TabBarRect.X+max(0, p.TabBarRect.W-1), tab.X+tab.W-1)
	}
	if !matchedAny {
		return 0, p.TabBarRect.X
	}
	return slot, caret
}

func (a *App) detectRootDockEdge(x, y int) (string, rect) {
	wa := a.workArea
	if wa.W < 36 || wa.H < 10 {
		return "", rect{}
	}
	const marginX = 2
	const marginY = 1
	onLeft := x < wa.X+marginX
	onRight := x >= wa.X+wa.W-marginX
	onTop := y < wa.Y+marginY
	onBottom := y >= wa.Y+wa.H-marginY

	if !onLeft && !onRight && !onTop && !onBottom {
		return "", rect{}
	}
	// Resolve corner by pixel closeness.
	dl := x - wa.X
	dr := wa.X + wa.W - 1 - x
	dt := y - wa.Y
	db := wa.Y + wa.H - 1 - y
	best := ""
	bestDist := 9999
	if onLeft && dl < bestDist {
		best, bestDist = "rootLeft", dl
	}
	if onRight && dr < bestDist {
		best, bestDist = "rootRight", dr
	}
	if onTop && dt < bestDist {
		best, bestDist = "rootTop", dt
	}
	if onBottom && db < bestDist {
		best, bestDist = "rootBottom", db
	}
	switch best {
	case "rootLeft":
		w := max(14, wa.W/3)
		return best, rect{wa.X, wa.Y, w, wa.H}
	case "rootRight":
		w := max(14, wa.W/3)
		return best, rect{wa.X + wa.W - w, wa.Y, w, wa.H}
	case "rootTop":
		h := max(4, wa.H/3)
		return best, rect{wa.X, wa.Y, wa.W, h}
	case "rootBottom":
		h := max(4, wa.H/3)
		return best, rect{wa.X, wa.Y + wa.H - h, wa.W, h}
	}
	return "", rect{}
}

func (a *App) detectPaneZone(p *pane, x, y int) string {
	r := p.Rect
	body := p.BodyRect
	if body.W == 0 || body.H == 0 {
		body = r
	}

	edgeW := max(4, min(16, r.W/4))
	if r.W < 24 {
		edgeW = max(2, r.W/4)
	}
	// Top zone covers HeaderRect + top 2 rows of BodyRect so BodyRect.Y+2 stays in
	// the generous center zone (comfortable for TUI 2:1 cell aspect ratio).
	topLimit := body.Y + min(2, max(1, body.H/4))
	bottomStart := body.Y + body.H - min(3, max(1, body.H/4))

	inLeft := x < r.X+edgeW
	inRight := x >= r.X+r.W-edgeW
	inTop := y < topLimit && (p.TabBarRect.H == 0 || y >= p.TabBarRect.Y+1)
	inBottom := y >= bottomStart

	if !inLeft && !inRight && !inTop && !inBottom {
		return "center"
	}

	// Pick the edge with smallest normalized distance in corners.
	best := "center"
	bestNorm := 2.0
	if inLeft {
		n := float64(x-r.X) / float64(max(1, edgeW))
		if n < bestNorm {
			best, bestNorm = "left", n
		}
	}
	if inRight {
		n := float64(r.X+r.W-1-x) / float64(max(1, edgeW))
		if n < bestNorm {
			best, bestNorm = "right", n
		}
	}
	if inTop {
		topSpan := max(1, topLimit-r.Y)
		n := float64(max(0, y-r.Y)) / float64(topSpan)
		if n < bestNorm {
			best, bestNorm = "top", n
		}
	}
	if inBottom {
		botSpan := max(1, (r.Y+r.H)-bottomStart)
		n := float64(max(0, r.Y+r.H-1-y)) / float64(botSpan)
		if n < bestNorm {
			best, bestNorm = "bottom", n
		}
	}
	return best
}

func (a *App) nearestSplittableEdge(p *pane, x, y int, canH, canV bool) string {
	r := p.Rect
	if !canH && !canV {
		return ""
	}
	best := ""
	bestNorm := 2.0
	if canH {
		dl := float64(x-r.X) / float64(max(1, r.W))
		dr := float64(r.X+r.W-1-x) / float64(max(1, r.W))
		if dl < bestNorm {
			best, bestNorm = "left", dl
		}
		if dr < bestNorm {
			best, bestNorm = "right", dr
		}
	}
	if canV {
		dt := float64(y-r.Y) / float64(max(1, r.H))
		db := float64(r.Y+r.H-1-y) / float64(max(1, r.H))
		if dt < bestNorm {
			best, bestNorm = "top", dt
		}
		if db < bestNorm {
			best, bestNorm = "bottom", db
		}
	}
	return best
}

func splitPreviewRect(r rect, edge string) rect {
	switch edge {
	case "left":
		half := max(1, (r.W-1)/2)
		return rect{r.X, r.Y, half, r.H}
	case "right":
		half := max(1, (r.W-1)/2)
		return rect{r.X + half + 1, r.Y, max(1, r.W-half-1), r.H}
	case "top":
		half := max(1, (r.H-1)/2)
		return rect{r.X, r.Y, r.W, half}
	case "bottom":
		half := max(1, (r.H-1)/2)
		return rect{r.X, r.Y + half + 1, r.W, max(1, r.H-half-1)}
	default:
		return r
	}
}

func formatDropAction(edge, name string, rootDock bool) string {
	verb := ""
	switch edge {
	case "left":
		verb = "◧ Split Left"
	case "right":
		verb = "◫ Split Right"
	case "top":
		verb = "⬒ Split Up"
	case "bottom":
		verb = "⬓ Split Down"
	case "rootLeft":
		verb = "◧ Dock Full Left"
	case "rootRight":
		verb = "◫ Dock Full Right"
	case "rootTop":
		verb = "⬒ Dock Full Top"
	case "rootBottom":
		verb = "⬓ Dock Full Bottom"
	default:
		verb = "Drop"
	}
	if name == "" {
		return verb
	}
	return verb + " · " + name
}

func (a *App) commitTabDrag(d *tabDragState) {
	if d == nil || d.Edge == "" {
		return
	}
	srcPane := a.findPane(d.SourcePaneID)
	targetPane := a.findPane(d.TargetPaneID)

	switch d.Kind {
	case dragPane:
		a.relocatePane(srcPane, targetPane, d.Edge)
		return

	case dragTerminalTab:
		if d.TermTab == nil || d.TermTab.closed {
			return
		}
		if d.Edge == "tabbar" || d.Edge == "center" {
			if targetPane != nil && targetPane.Kind == paneTerminal {
				a.moveTerminalTabToPane(d.TermTab, srcPane, targetPane)
			}
			return
		}
		axis, before := edgeToSplit(d.Edge)
		a.splitTerminalPaneWithExisting(d.TermTab, srcPane, targetPane, axis, before, d.RootDock)
		return

	case dragExplorerFile:
		if d.ExplorerPath == "" {
			return
		}
		// If the mousedown opened a transient preview in the source pane, restore the
		// source pane's previous document before opening/splitting at the drop target.
		if d.Previous != nil && d.Doc != nil && d.Previous != d.Doc {
			if src := a.findPane(d.SourcePaneID); src != nil && src.Kind == paneEditor && src.hasDoc(d.Previous) {
				droppingElsewhere := d.RootDock ||
					(d.Edge != "center" && d.Edge != "tabbar") ||
					(targetPane != nil && targetPane.ID != src.ID)
				if droppingElsewhere {
					a.removeTabFromPaneOnly(src, d.Doc)
					src.ActiveDoc = d.Previous
				}
			}
		}
		a.openFileInTargetPane(d.ExplorerPath, targetPane, d.Edge, d.Slot, d.RootDock)
		return

	case dragEditorTab:
		if d.Doc == nil {
			return
		}
		if d.Slot >= 0 && targetPane != nil && targetPane.Kind == paneEditor {
			if targetPane.ID == d.SourcePaneID {
				a.reorderTabInPane(targetPane, d.Doc, d.Slot)
				a.activateDocInPane(targetPane, d.Doc)
				return
			}
			// Restore previous active tab in source pane before moving d.Doc out.
			if srcPane != nil && d.Previous != nil && d.Previous != d.Doc && srcPane.hasDoc(d.Previous) {
				srcPane.ActiveDoc = d.Previous
			}
			a.moveTabToPane(d.Doc, srcPane, targetPane, d.Slot)
			a.reveal()
			return
		}
		if d.Edge == "center" && targetPane != nil && targetPane.Kind == paneEditor {
			if targetPane.ID == d.SourcePaneID {
				a.activateDocInPane(targetPane, d.Doc)
				a.reveal()
				return
			}
			if srcPane != nil && d.Previous != nil && d.Previous != d.Doc && srcPane.hasDoc(d.Previous) {
				srcPane.ActiveDoc = d.Previous
			}
			a.moveTabToPane(d.Doc, srcPane, targetPane, -1)
			a.reveal()
			return
		}
		// Split edge (local or root dock).
		if srcPane != nil && d.Previous != nil && d.Previous != d.Doc && srcPane.hasDoc(d.Previous) {
			srcPane.ActiveDoc = d.Previous
		}
		axis, before := edgeToSplit(d.Edge)
		a.splitPaneWithDoc(targetPane, axis, before, d.Doc, srcPane, d.RootDock)
		a.reveal()
	}
}

func edgeToSplit(edge string) (splitAxis, bool) {
	switch edge {
	case "left", "rootLeft":
		return splitHorizontal, true
	case "right", "rootRight":
		return splitHorizontal, false
	case "top", "rootTop":
		return splitVertical, true
	case "bottom", "rootBottom":
		return splitVertical, false
	default:
		return splitHorizontal, false
	}
}

func (a *App) reorderDocument(doc *editor.Document, slot int) {
	if ed := a.activeEditorPane(); ed != nil && ed.hasDoc(doc) {
		a.reorderTabInPane(ed, doc, slot)
		return
	}
	from := -1
	for i, d := range a.docs {
		if d == doc {
			from = i
			break
		}
	}
	if from < 0 {
		return
	}
	slot = max(0, min(slot, len(a.docs)))
	if slot > from {
		slot--
	}
	if slot == from {
		return
	}
	a.docs = append(a.docs[:from], a.docs[from+1:]...)
	a.docs = append(a.docs, nil)
	copy(a.docs[slot+1:], a.docs[slot:len(a.docs)-1])
	a.docs[slot] = doc
}

func (a *App) drawTabDrop() {
	d := a.tabDrag
	if d == nil || !d.Moving {
		return
	}
	r := d.Preview
	if r.W > 0 && r.H > 0 {
		if d.Slot >= 0 {
			st := a.accent.Background(a.colors.inset).Bold(true)
			a.put(r.X, r.Y, 1, "┃", st)
		} else {
			fillStyle := a.base.Background(mix(a.base.GetBackground(), a.accent.GetForeground(), 16))
			borderStyle := fillStyle.Foreground(a.accent.GetForeground()).Bold(true)
			badgeStyle := a.base.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
			if a.usesTerminalPalette() {
				fillStyle = a.base
				borderStyle = a.accent.Bold(true)
				badgeStyle = a.accent.Reverse(true).Bold(true)
			}

			a.fill(r, fillStyle)
			tl, tr, bl, br, hz, vt := "╭", "╮", "╰", "╯", "─", "│"
			if d.RootDock {
				tl, tr, bl, br, hz, vt = "╔", "╗", "╚", "╝", "═", "║"
			}
			if r.W >= 2 && r.H >= 2 {
				topBar := tl + strings.Repeat(hz, max(0, r.W-2)) + tr
				botBar := bl + strings.Repeat(hz, max(0, r.W-2)) + br
				a.put(r.X, r.Y, r.W, topBar, borderStyle)
				a.put(r.X, r.Y+r.H-1, r.W, botBar, borderStyle)
				for y := r.Y + 1; y < r.Y+r.H-1; y++ {
					a.put(r.X, y, 1, vt, borderStyle)
					a.put(r.X+r.W-1, y, 1, vt, borderStyle)
				}
			} else {
				a.put(r.X, r.Y, r.W, strings.Repeat(hz, r.W), borderStyle)
			}

			label := d.ActionLabel
			if label == "" {
				label = "Drop to open in split"
			}
			pill := " " + fitLabel(label, max(1, r.W-4)) + " "
			pw := text.Width(pill, 4)
			px := r.X + max(1, (r.W-pw)/2)
			py := r.Y + r.H/2
			if r.H < 3 {
				py = r.Y
			}
			a.put(px, py, min(pw, max(0, r.X+r.W-px)), pill, badgeStyle)
		}
	}

	// Draw a compact floating ghost chip following the cursor.
	ghost := d.Label
	if ghost == "" {
		switch d.Kind {
		case dragEditorTab:
			if d.Doc != nil {
				ghost = d.Doc.Name()
			}
		case dragExplorerFile:
			ghost = filepath.Base(d.ExplorerPath)
		case dragTerminalTab:
			if d.TermTab != nil {
				ghost = fmt.Sprintf(">_ %d", d.TermTab.id)
			}
		case dragPane:
			ghost = paneDisplayLabel(a.findPane(d.SourcePaneID), a.effectiveShell())
		}
	}
	if ghost != "" {
		w, h := a.screen.Size()
		chip := " ⠿ " + fitLabel(ghost, 22) + " "
		cw := text.Width(chip, 4)
		gx := d.CursorX + 2
		gy := d.CursorY
		if gx+cw >= w {
			gx = max(0, d.CursorX-cw-1)
		}
		if gy >= h-2 {
			gy = max(1, h-3)
		}
		if gx >= 0 && gy >= 0 && gx+cw <= w && gy < h {
			chipStyle := a.chrome.Background(a.colors.raised).Foreground(a.accent.GetForeground()).Bold(true)
			if a.usesTerminalPalette() {
				chipStyle = a.accent.Reverse(true)
			}
			a.put(gx, gy, cw, chip, chipStyle)
		}
	}
}
