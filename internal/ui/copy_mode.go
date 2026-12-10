package ui

import (
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

type copyBoxKind uint8

const (
	copyBoxNone copyBoxKind = iota
	copyBoxEditor
	copyBoxTerminal
	copyBoxPreview
	copyBoxDiff
	copyBoxProblems
	copyBoxACP
)

const surfaceLineEndCol = 1 << 28

type copyBoxRef struct {
	Kind     copyBoxKind
	PaneID   int
	DiffPane int
}

type copyOwner struct {
	Kind     copyBoxKind
	PaneID   int
	Doc      *editor.Document
	TermTab  *terminalTab
	DiffPane int
}

func (o copyOwner) sameTarget(other copyOwner) bool {
	return o == other
}

type copyEditorDragState struct {
	PaneID    int
	Doc       *editor.Document
	Mode      int // 0=char, 1=word, 2=line
	AnchorLo  int
	AnchorHi  int
	AnchorRow int
	LastX     int
	LastY     int
}

type surfacePos struct {
	Row int // 0-based row in the surface's line list
	Col int // 0-based visual display column (including horizontal scroll offset)
}

type surfaceSelection struct {
	Active        bool
	Kind          copyBoxKind
	PaneID        int
	Preview       *pluginSplitPreview
	Reading       bool
	RenderBuffer  *text.Buffer
	RenderVersion int
	RenderWidth   int
	RenderSeq     uint64
	RenderedHead  *markdownLine
	RenderedLen   int
	DocBuffer     *text.Buffer
	DocVersion    int
	Comparison    *gitComparison
	DiffPane      int
	ProblemLabels []string
	Anchor        surfacePos
	Head          surfacePos
	Mode          int // 0=char, 1=word, 2=line
}

type surfaceDragState struct {
	Kind        copyBoxKind
	PaneID      int
	Preview     *pluginSplitPreview
	Comparison  *gitComparison
	DiffPane    int
	AnchorRow   int
	AnchorLo    int
	AnchorHi    int
	AnchorLabel string
	LastX       int
	LastY       int
}

func (s surfaceSelection) ordered() (surfacePos, surfacePos) {
	if s.Anchor.Row < s.Head.Row || (s.Anchor.Row == s.Head.Row && s.Anchor.Col <= s.Head.Col) {
		return s.Anchor, s.Head
	}
	return s.Head, s.Anchor
}

func (s surfaceSelection) contains(row, col int) bool {
	if !s.Active {
		return false
	}
	start, end := s.ordered()
	if row < start.Row || row > end.Row {
		return false
	}
	if row == start.Row && col < start.Col {
		return false
	}
	if row == end.Row && col > end.Col {
		return false
	}
	return true
}

func (a *App) isCopyDrag() bool {
	if a.drag == "copyEditor" || a.drag == "surfaceSelect" {
		return true
	}
	return a.copyMode && a.drag == "termSelect"
}

func (a *App) clearCopyModeDrags() {
	if a.drag == "copyEditor" || a.drag == "surfaceSelect" {
		a.drag = ""
	}
	a.copyEditorDrag = copyEditorDragState{}
	a.copySurfaceDrag = surfaceDragState{}
	if a.acp != nil {
		a.acp.pendingClick = nil
	}
	a.clearTerminalSelectDrag()
}

func (a *App) clearCopyOwnerSelection() {
	owner := a.copyOwner
	a.copyOwner = copyOwner{}
	a.copySel = surfaceSelection{}
	switch owner.Kind {
	case copyBoxEditor:
		if p := a.findPane(owner.PaneID); p != nil && p.Kind == paneEditor && owner.Doc != nil {
			if v := p.ViewCache[owner.Doc]; v != nil && len(v.Selections) > 0 {
				v.Set(v.Head(), false)
			}
		}
	case copyBoxTerminal:
		if owner.TermTab != nil && !owner.TermTab.selectMode {
			a.clearTerminalSelection(owner.TermTab)
		}
	}
}

func (a *App) clearCopySelectionsExcept(next copyOwner) {
	if a.copySel.Active {
		same := a.copySel.Kind == next.Kind && a.copySel.PaneID == next.PaneID && a.copySel.DiffPane == next.DiffPane
		if !same {
			a.copySel = surfaceSelection{}
		}
	}
	owner := a.copyOwner
	if owner.Kind == copyBoxNone {
		return
	}
	if owner.sameTarget(next) {
		return
	}
	a.clearCopyOwnerSelection()
}

func (a *App) resetCopyModeState() {
	a.clearCopyModeDrags()
	a.clearCopyOwnerSelection()
	a.copyHoverBox = copyBoxRef{}
	a.copyMode = false
	a.copySheetAutoSeq++
}

func (a *App) copyModeToggleHint() string {
	if keys := a.commandKeys("view.copyMode"); len(keys) > 0 {
		return keys[0]
	}
	return "Alt+M"
}

func (a *App) toggleCopyMode() {
	if !a.cfg.MouseCapture {
		a.notify("Mouse capture is off — press " + a.mouseCaptureToggleHint() + " (or Settings → Mouse Capture) to use Content Copy Mode")
		return
	}
	if a.copyMode {
		a.exitCopyMode()
		return
	}
	a.releaseTerminalMouseDrag()
	a.clearCopyModeDrags()
	for _, tab := range a.terminals {
		if tab != nil && tab.selectMode {
			tab.selectMode = false
			a.clearTerminalSelection(tab)
		}
	}
	a.drag = ""
	a.dragDivider = nil
	a.tabDrag = nil
	a.scrollDrag = nil
	a.copyMode = true
	a.copyHoverBox = copyBoxRef{}
	a.invalidate()
	a.notify("Copy Mode on · Drag / 2x / 3x inside content boxes to select & copy · n Native Sheet · " + a.copyModeToggleHint() + " / Esc exit")
}

func (a *App) exitCopyMode() {
	if !a.copyMode {
		return
	}
	a.resetCopyModeState()
	a.invalidate()
	a.notify("Copy Mode off")
}

// copyModeShortcut dispatches view.copyMode ahead of pane focus so Alt+M works
// consistently from Editor, Terminal, Diff, Preview, Problems, and Sidebars.
// When Copy Mode is off, Terminal Keys Off and plain-character typing still take precedence.
func (a *App) copyModeShortcut(e *tcell.EventKey, name string) bool {
	if a.bindings[name] != "view.copyMode" {
		return false
	}
	if a.prefix != "" && a.bindings[a.prefix+" "+name] != "" {
		return false
	}
	if a.focus == "terminal" && a.termPrefix != "" {
		seq := a.termPrefix + " " + name
		if a.bindings[seq] == "terminal.toggleShortcuts" || a.hasTerminalToggleShortcutPrefix(seq) {
			return false
		}
	}
	if !a.copyMode {
		if a.focus == "terminal" && a.activeTerminalShortcutsDisabled() {
			return false
		}
		if e.Key() == tcell.KeyRune && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 {
			return false
		}
		if a.modal != nil {
			return false
		}
	}
	a.prefix = ""
	a.termPrefix = ""
	a.execute("view.copyMode")
	return true
}

func isCopyContentFocus(focus string) bool {
	switch focus {
	case "editor", "terminal", "markdown", "diff", "problems", "acp":
		return true
	default:
		return false
	}
}

func editorHasNonEmptySelection(v *editor.View) bool {
	if v == nil {
		return false
	}
	for _, sel := range v.Selections {
		if !sel.Empty() {
			return true
		}
	}
	return false
}

// editorNonEmptySelectedText extracts only non-empty selections from v, ignoring
// collapsed cursors so multi-cursor Copy Mode copies never expand an empty cursor
// into an unselected whole line.
func editorNonEmptySelectedText(v *editor.View) string {
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return ""
	}
	b := v.Doc.Buffer
	var parts []string
	for _, sel := range v.Selections {
		if sel.Empty() {
			continue
		}
		lo, hi := sel.Range()
		parts = append(parts, b.Slice(lo, hi))
	}
	return strings.Join(parts, "\n")
}

func (a *App) isTerminalTabVisible(paneID int, tab *terminalTab) bool {
	if tab == nil || tab.closed {
		return false
	}
	p := a.findPane(paneID)
	if p == nil || p.Kind != paneTerminal {
		p = a.paneForTerminalTab(tab)
	}
	if p == nil || p.Kind != paneTerminal || p.Hidden || p.Collapsed {
		return false
	}
	return p.ActiveTerm == tab && p.BodyRect.W > 0 && p.BodyRect.H > 0
}

func (a *App) isEditorDocVisible(paneID int, doc *editor.Document) (*pane, bool) {
	if doc == nil {
		return nil, false
	}
	p := a.findPane(paneID)
	if p == nil || p.Kind != paneEditor || p.Hidden || p.Collapsed || p.ActiveDoc != doc {
		return nil, false
	}
	if a.comparing() && rectsOverlap(p.Rect, a.editorArea) {
		return nil, false
	}
	if p.BodyRect.W <= 0 || p.BodyRect.H <= 0 {
		return nil, false
	}
	return p, true
}

func (a *App) validateCopyTerminalSelection(tab *terminalTab) bool {
	if tab == nil || tab.closed || !tab.selection.Active || tab.session == nil || tab.session.VT == nil {
		return false
	}
	s := tab.session
	sel := &tab.selection
	if !sel.Validated || a.drag == "termSelect" {
		return true
	}
	// Fast path: feedTerminalTab already validated this FeedSeq (O(1), 0 B/op).
	if sel.ValidatedSeq == s.FeedSeq && terminalScrollbackLen(s) == sel.ValidatedSB && s.AltScreen == sel.ValidatedAlt {
		return true
	}
	// Direct s.Feed() bypassed feedTerminalTab: validate only AltScreen/scrollback
	// invariants and the bounded live-screen row range (0 B/op, never scanning scrollback).
	if s.AltScreen != sel.ValidatedAlt {
		a.clearTerminalSelection(tab)
		return false
	}
	newSB := terminalScrollbackLen(s)
	if newSB < sel.ValidatedSB || !scrollbackAnchorUnchanged(s, sel.ValidatedAnchor) {
		a.clearTerminalSelection(tab)
		return false
	}
	if sel.LiveStart <= sel.LiveEnd {
		if newSB != sel.ValidatedSB || hashTerminalSelectionRange(s, *sel, sel.LiveStart, sel.LiveEnd) != sel.LiveHash {
			a.clearTerminalSelection(tab)
			return false
		}
	}
	sel.ValidatedSeq = s.FeedSeq
	if newSB != sel.ValidatedSB {
		sel.ValidatedSB = newSB
		sel.ValidatedAnchor = captureScrollbackAnchor(s, 0, true)
	}
	return true
}

func copySurfaceSourceLabel(sel surfaceSelection) string {
	switch sel.Kind {
	case copyBoxPreview:
		return "Preview"
	case copyBoxDiff:
		if sel.DiffPane == 1 {
			return "Diff (New)"
		}
		return "Diff (Old)"
	case copyBoxProblems:
		return "Problems"
	case copyBoxACP:
		return "Agent"
	default:
		return "Selection"
	}
}

func (a *App) commitCopyModeCopy(selected, source string, isTerminal bool) {
	if selected == "" {
		return
	}
	a.copySheetAutoSeq++
	sheetSeq := a.copySheetAutoSeq
	originGen := a.clientGen
	originScreen := a.screen
	a.maybeAutoOpenCopySheetImmediate(selected, source)
	if isTerminal {
		a.termCopySeq++
		termSeq := a.termCopySeq
		a.termPasteReady = false
		a.writeClipboardWithOutcome(selected, false, func(outcome clipboardWriteOutcome) {
			if termSeq == a.termCopySeq {
				a.termPasteReady = true
			}
			a.maybeAutoOpenCopySheetAfterWrite(selected, source, sheetSeq, originGen, originScreen, outcome)
		})
		return
	}
	a.writeClipboardWithOutcome(selected, false, func(outcome clipboardWriteOutcome) {
		a.maybeAutoOpenCopySheetAfterWrite(selected, source, sheetSeq, originGen, originScreen, outcome)
	})
}

func (a *App) extractActiveCopySelection() (string, string, bool) {
	a.validateCopySurfaceSelection()
	switch a.focus {
	case "editor":
		if a.comparing() {
			if a.copySel.Active {
				if sel := a.extractSurfaceSelection(a.copySel); sel != "" {
					return sel, copySurfaceSourceLabel(a.copySel), true
				}
			}
			return "", "", false
		}
		if sel := editorNonEmptySelectedText(a.view()); sel != "" {
			return sel, "Editor", true
		}
	case "terminal":
		if a.validateCopyTerminalSelection(a.terminalActive) && a.isTerminalTabVisible(0, a.terminalActive) {
			if sel := extractTerminalSelection(a.terminalActive); sel != "" {
				return sel, "Terminal", true
			}
		}
	case "markdown", "diff", "problems", "acp":
		if a.copySel.Active {
			if sel := a.extractSurfaceSelection(a.copySel); sel != "" {
				return sel, copySurfaceSourceLabel(a.copySel), true
			}
		}
	}
	// Fallback to whichever currently visible content box owns an active Copy Mode selection.
	if a.copySel.Active {
		if sel := a.extractSurfaceSelection(a.copySel); sel != "" {
			return sel, copySurfaceSourceLabel(a.copySel), true
		}
	}
	if a.copyOwner.Kind == copyBoxTerminal &&
		a.isTerminalTabVisible(a.copyOwner.PaneID, a.copyOwner.TermTab) &&
		a.validateCopyTerminalSelection(a.copyOwner.TermTab) {
		if sel := extractTerminalSelection(a.copyOwner.TermTab); sel != "" {
			return sel, "Terminal", true
		}
	}
	if a.copyOwner.Kind == copyBoxEditor {
		if p, ok := a.isEditorDocVisible(a.copyOwner.PaneID, a.copyOwner.Doc); ok {
			if sel := editorNonEmptySelectedText(p.activeView()); sel != "" {
				return sel, "Editor", true
			}
		}
	}
	return "", "", false
}

func (a *App) copyActiveSelectionForFocus() bool {
	a.validateCopySurfaceSelection()
	switch a.focus {
	case "editor":
		if a.comparing() {
			return a.copySurfaceSelectionNow()
		}
		if sel := editorNonEmptySelectedText(a.view()); sel != "" {
			a.commitCopyModeCopy(sel, "Editor", false)
			return true
		}
	case "terminal":
		if a.validateCopyTerminalSelection(a.terminalActive) && a.isTerminalTabVisible(0, a.terminalActive) {
			return a.copyTerminalSelectionKeepFor(a.terminalActive)
		}
	case "markdown", "diff", "problems", "acp":
		if a.copySel.Active {
			return a.copySurfaceSelectionNow()
		}
	}
	// Fallback to whichever currently visible content box owns an active Copy Mode selection.
	if a.copySel.Active {
		return a.copySurfaceSelectionNow()
	}
	if a.copyOwner.Kind == copyBoxTerminal &&
		a.isTerminalTabVisible(a.copyOwner.PaneID, a.copyOwner.TermTab) &&
		a.validateCopyTerminalSelection(a.copyOwner.TermTab) {
		return a.copyTerminalSelectionKeepFor(a.copyOwner.TermTab)
	}
	if a.copyOwner.Kind == copyBoxEditor {
		if p, ok := a.isEditorDocVisible(a.copyOwner.PaneID, a.copyOwner.Doc); ok {
			if sel := editorNonEmptySelectedText(p.activeView()); sel != "" {
				a.commitCopyModeCopy(sel, "Editor", false)
				return true
			}
		}
	}
	return false
}

// handleCopyModeKey intercepts Esc (to exit Copy Mode without closing Diff/Preview),
// n (to open the Native Copy Sheet), and Ctrl+C / Ctrl+Shift+C / Enter (to re-copy
// an active selection without mutating editor buffers or sending ^C / CR to terminals)
// when focus is on a content box.
func (a *App) handleCopyModeKey(e *tcell.EventKey, name string) bool {
	if !a.copyMode {
		return false
	}
	// Do not intercept keys while a terminal has its own Select Mode active.
	if a.focus == "terminal" && a.activeTerminalSelectMode() {
		return false
	}
	if name == "escape" {
		a.exitCopyMode()
		return true
	}
	if !isCopyContentFocus(a.focus) {
		return false
	}
	if name == "n" {
		if sel, src, ok := a.extractActiveCopySelection(); ok {
			a.openCopySheet(sel, src, true)
		} else if clip := a.clipboard.Internal(); clip != "" {
			a.openCopySheet(clip, "Clipboard", true)
		} else {
			a.notify("Nothing selected or copied yet")
		}
		return true
	}
	if name == "ctrl+c" || name == "ctrl+shift+c" || name == "enter" {
		// Always consume Ctrl+C / Ctrl+Shift+C / Enter inside content boxes while
		// Copy Mode is active so an empty or cleared selection never falls through
		// to edit.copy on a background editor, inserts a newline in the editor,
		// jumps away in Problems, or sends ^C / CR to a terminal.
		a.copyActiveSelectionForFocus()
		return true
	}
	return false
}

// Strict content-box rectangles (excluding gutters, headers, tab bars, dividers, and scrollbars).

func (a *App) editorContentRect(p *pane) rect {
	if p == nil || p.Kind != paneEditor || p.Hidden || p.Collapsed || p.BodyRect.W <= 0 || p.BodyRect.H <= 0 {
		return rect{}
	}
	v := p.activeView()
	if v == nil {
		return rect{}
	}
	gutter := a.gutter(v)
	sbW := a.editorScrollbarWidthForPane(p)
	w := p.BodyRect.W - gutter - sbW
	if w <= 0 {
		return rect{}
	}
	stickyH := len(p.StickyLines)
	y := p.BodyRect.Y + stickyH
	h := p.BodyRect.H - stickyH
	if h <= 0 {
		return rect{}
	}
	return rect{X: p.BodyRect.X + gutter, Y: y, W: w, H: h}
}

func (a *App) terminalContentRect(p *pane) rect {
	if p == nil || p.Kind != paneTerminal || p.Hidden || p.Collapsed || p.BodyRect.W <= 0 || p.BodyRect.H <= 0 {
		return rect{}
	}
	return p.BodyRect
}

func (a *App) previewContentRect(p *pluginSplitPreview) rect {
	if p == nil || p.Rect.W <= 0 || p.Rect.H <= 0 {
		return rect{}
	}
	if p.Reading {
		w := p.Rect.W - 2
		if w <= 0 {
			return rect{}
		}
		return rect{X: p.Rect.X + 1, Y: p.Rect.Y, W: w, H: p.Rect.H}
	}
	gutter := min(6, max(2, p.Rect.W/4))
	w := p.Rect.W - gutter - 1
	if w <= 0 {
		return rect{}
	}
	return rect{X: p.Rect.X + gutter, Y: p.Rect.Y, W: w, H: p.Rect.H}
}

func (a *App) diffContentRect(c *gitComparison, diffPane int) rect {
	if c == nil || !c.Active || diffPane < 0 || diffPane > 1 {
		return rect{}
	}
	pr := c.Rects[diffPane]
	if pr.W <= 0 || pr.H <= 0 {
		return rect{}
	}
	contentWidth := pr.W
	if len(c.Rows) > pr.H && pr.W > 1 {
		contentWidth--
	}
	gutter := len(strconv.Itoa(max(c.OldLines, c.NewLines))) + 2
	gutter = min(gutter, max(1, pr.W/3))
	w := contentWidth - gutter
	if w <= 0 {
		return rect{}
	}
	return rect{X: pr.X + gutter, Y: pr.Y, W: w, H: pr.H}
}

func (a *App) problemsContentRect(p *pane) rect {
	if p == nil || p.Kind != paneProblems || p.Hidden || p.Collapsed || p.BodyRect.W <= 0 || p.BodyRect.H <= 0 {
		return rect{}
	}
	w := p.BodyRect.W - 2
	if w <= 0 {
		return rect{}
	}
	return rect{X: p.BodyRect.X + 1, Y: p.BodyRect.Y, W: w, H: p.BodyRect.H}
}

func (a *App) acpStateForCopyPane(paneID int) *acpState {
	if paneID > 0 && a.adeMux != nil {
		if l := a.findADELane(paneID); l != nil && l.ACP != nil {
			return l.ACP
		}
	}
	return a.acp
}

func (a *App) acpContentRectFor(st *acpState) rect {
	if st == nil || !st.open || st.bodyRect.W <= 3 || st.bodyRect.H <= 0 {
		return rect{}
	}
	w := st.bodyRect.W - 3
	if w <= 0 {
		return rect{}
	}
	return rect{X: st.bodyRect.X + 1, Y: st.bodyRect.Y, W: w, H: st.bodyRect.H}
}

func (a *App) acpContentRect() rect {
	return a.acpContentRectFor(a.acp)
}

func (a *App) acpLaneAtContentPoint(x, y int) (int, *acpState, rect) {
	if a.inADEMode() && a.adeMux != nil {
		for _, l := range a.effectiveVisibleADELanes() {
			if l == nil || l.ACP == nil {
				continue
			}
			cr := a.acpContentRectFor(l.ACP)
			if cr.contains(x, y) {
				return l.ID, l.ACP, cr
			}
		}
		return 0, nil, rect{}
	}
	cr := a.acpContentRect()
	if cr.contains(x, y) {
		return a.currentACPCopyPaneID(), a.acp, cr
	}
	return 0, nil, rect{}
}

// Editor Copy Mode selection (strictly bounded to editorContentRect).

func (a *App) offsetAtPaneClamped(p *pane, cr rect, x, y int) int {
	cx := max(cr.X, min(x, cr.X+cr.W))
	cy := max(cr.Y, min(y, cr.Y+max(1, cr.H)-1))
	return a.offsetAtPane(p, cx, cy)
}

func advanceInlineVirtualCol(col, tabSize int, iv editor.InlineVirtual) int {
	if iv.Kind != editor.InlineVirtualGhost && iv.PaddingLeft {
		col++
	}
	state := -1
	rest := iv.Text
	for len(rest) > 0 {
		var str string
		var boundaries int
		str, rest, boundaries, state = uniseg.StepString(rest, state)
		gw := max(1, boundaries>>uniseg.ShiftWidth)
		if str == "\t" {
			gw = tabSize - col%tabSize
		}
		col += gw
	}
	if iv.Kind != editor.InlineVirtualGhost && iv.PaddingRight {
		col++
	}
	return col
}

type editorCopyPoint struct {
	pos           int  // clamped buffer byte offset bounded by the resolved row's rendered graphemes
	hitPos        int  // start byte offset of the rendered buffer grapheme at (cx, cy) when dragHit == true
	hit           bool // true iff exact (x, y) landed on a rendered buffer grapheme inside the row
	dragHit       bool // true iff clamped (cx, cy) landed on a rendered buffer grapheme on the resolved row
	rowHasVisible bool // true iff exact row y has at least one rendered buffer grapheme
	visStartOff   int  // byte start of first rendered buffer grapheme on the resolved row
	visEndOff     int  // byte end of last rendered buffer grapheme on the resolved row
	hasVisBounds  bool // true iff visStartOff/visEndOff represent rendered graphemes on the resolved row
}

// editorCopyPointAt resolves both the visible grapheme hit and the viewport-bounded
// byte offset for screen coordinate (x, y) in cr, matching drawEditorPane's horizontal
// clipping rules so double-click, word-drag, and char-drag never include unrendered
// clipped characters while keeping the last visible character selectable.
func (a *App) editorCopyPointAt(p *pane, v *editor.View, cr rect, x, y int) editorCopyPoint {
	pos := a.offsetAtPaneClamped(p, cr, x, y)
	if p == nil || v == nil || v.Doc == nil || v.Doc.Buffer == nil || cr.W <= 0 || cr.H <= 0 {
		return editorCopyPoint{pos: pos}
	}
	b := v.Doc.Buffer
	tabSize := max(1, a.docTabSize(v.Doc))
	left := v.Left
	if a.cfg.WordWrap == "on" {
		left = 0
	}

	cx := max(cr.X, min(x, cr.X+cr.W-1))
	cy := max(cr.Y, min(y, cr.Y+max(1, cr.H)-1))
	exactX := x >= cr.X && x < cr.X+cr.W

	var logicalRow, startByte, endByte int
	var inlays []editor.InlineVirtual
	var exactRowInRange bool
	bodyY := p.BodyRect.Y
	if rows := p.EditorRows; len(rows) > 0 {
		rawDY := y - bodyY
		exactRowInRange = y >= cr.Y && y < cr.Y+cr.H && rawDY >= 0 && rawDY < len(rows)
		dy := max(0, min(cy-bodyY, len(rows)-1))
		dr := rows[dy]
		if dr.Kind == editor.DisplayRowVirtualBlock {
			return editorCopyPoint{pos: pos}
		}
		logicalRow, startByte, endByte, inlays = dr.LogicalRow, dr.StartByte, dr.EndByte, dr.Inlays
	} else {
		rawRow := v.Top + (y - bodyY)
		exactRowInRange = y >= cr.Y && y < cr.Y+cr.H && rawRow >= 0 && rawRow < b.LineCount()
		logicalRow = max(0, min(v.Top+(cy-bodyY), b.LineCount()-1))
		startByte = 0
		endByte = len(b.Line(logicalRow))
	}
	if logicalRow < 0 || logicalRow >= b.LineCount() {
		return editorCopyPoint{pos: pos}
	}
	line := b.Line(logicalRow)
	startByte = max(0, min(startByte, len(line)))
	endByte = max(startByte, min(endByte, len(line)))
	lineOffset := b.LineStart(logicalRow)
	clampedRawCol := left + (cx - cr.X)

	col := 0
	inlayIdx := 0
	byteOff := startByte
	state := -1
	rest := line[startByte:endByte]
	visLo, visHi := -1, -1
	var hitPos int
	var dragHit bool

	for len(rest) > 0 {
		for inlayIdx < len(inlays) && inlays[inlayIdx].ByteOffset <= byteOff {
			col = advanceInlineVirtualCol(col, tabSize, inlays[inlayIdx])
			inlayIdx++
		}
		var str string
		var boundaries int
		str, rest, boundaries, state = uniseg.StepString(rest, state)
		gw := max(1, boundaries>>uniseg.ShiftWidth)
		if str == "\t" {
			gw = tabSize - col%tabSize
		}
		endCol := col + gw - 1
		if col-left >= cr.W {
			break
		}
		visible := endCol >= left
		if visible && str != "\t" {
			if (left > 0 && col < left) || col-left+gw > cr.W {
				visible = false
			}
		}
		if visible {
			if visLo < 0 {
				visLo = byteOff
			}
			visHi = byteOff + len(str)
			if clampedRawCol >= col && clampedRawCol <= endCol {
				dragHit = true
				hitPos = lineOffset + byteOff
			}
		}
		col += gw
		byteOff += len(str)
	}

	var visStartOff, visEndOff int
	hasVisBounds := visLo >= 0
	if hasVisBounds {
		visStartOff = lineOffset + visLo
		visEndOff = lineOffset + visHi
		pos = max(visStartOff, min(pos, visEndOff))
	} else {
		if left > 0 {
			pos = lineOffset + endByte
		} else {
			pos = lineOffset + startByte
		}
		visStartOff, visEndOff = pos, pos
	}
	return editorCopyPoint{
		pos:           pos,
		hitPos:        hitPos,
		hit:           exactRowInRange && exactX && dragHit,
		dragHit:       dragHit,
		rowHasVisible: exactRowInRange && hasVisBounds,
		visStartOff:   visStartOff,
		visEndOff:     visEndOff,
		hasVisBounds:  hasVisBounds,
	}
}

func (a *App) startCopyEditorSelect(p *pane, e *tcell.EventMouse) bool {
	if p == nil || p.Kind != paneEditor {
		return false
	}
	cr := a.editorContentRect(p)
	x, y := e.Position()
	if !cr.contains(x, y) {
		return false
	}
	v := p.activeView()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return false
	}
	b := v.Doc.Buffer
	a.clearCopySelectionsExcept(copyOwner{Kind: copyBoxEditor, PaneID: p.ID, Doc: v.Doc})
	a.setActivePane(p)
	a.dismissCompletion()
	a.clearInlineCompletion()

	pt := a.editorCopyPointAt(p, v, cr, x, y)
	pos := pt.pos
	if time.Since(a.clickTime) < 400*time.Millisecond && abs(x-a.clickX) <= 1 && y == a.clickY {
		a.clickCount = a.clickCount%3 + 1
	} else {
		a.clickCount = 1
	}
	a.clickTime = time.Now()
	a.clickX = x
	a.clickY = y

	mode := 0
	anchorLo, anchorHi := pos, pos
	anchorRow, _ := b.Position(pos)
	switch a.clickCount {
	case 2:
		if pt.hit {
			lo, hi := b.WordRange(pt.hitPos)
			if a.cfg.WordWrap != "on" && pt.hasVisBounds {
				lo = max(lo, pt.visStartOff)
				hi = min(hi, pt.visEndOff)
			}
			if lo < hi {
				v.Selections = []text.Selection{{Anchor: lo, Head: hi}}
				mode = 1
				anchorLo, anchorHi = lo, hi
				anchorRow, _ = b.Position(lo)
			} else {
				v.Set(pos, false)
			}
		} else {
			v.Set(pos, false)
		}
	case 3:
		if pt.rowHasVisible {
			lo, hi := b.LineStart(anchorRow), b.LineEnd(anchorRow)
			if hi < b.Len() {
				hi++
			}
			v.Selections = []text.Selection{{Anchor: lo, Head: hi}}
			mode = 2
			anchorLo, anchorHi = lo, hi
		} else {
			v.Set(pos, false)
		}
	default:
		v.Set(pos, e.Modifiers()&tcell.ModShift != 0)
		if len(v.Selections) > 0 {
			anchorLo = v.Selections[0].Anchor
			anchorHi = v.Selections[0].Anchor
		}
	}

	a.drag = "copyEditor"
	a.dragPaneID = p.ID
	a.dragGroup = max(0, a.legacyGroupIndex(p))
	a.copyEditorDrag = copyEditorDragState{
		PaneID:    p.ID,
		Doc:       v.Doc,
		Mode:      mode,
		AnchorLo:  anchorLo,
		AnchorHi:  anchorHi,
		AnchorRow: anchorRow,
		LastX:     x,
		LastY:     y,
	}
	a.copyOwner = copyOwner{Kind: copyBoxEditor, PaneID: p.ID, Doc: v.Doc}
	return true
}

func (a *App) dragCopyEditor(x, y int) {
	a.dragCopyEditorAt(x, y, true)
}

func (a *App) refreshEditorVisibleRows(p *pane, v *editor.View, cfg editor.DisplayConfig) {
	if p == nil || v == nil || v.Doc == nil || v.Doc.Buffer == nil || p.BodyRect.H <= 0 {
		return
	}
	var ghostSpec *editor.GhostBlockSpec
	if ghostLines, hasGhost := a.activeGhostLinesForPane(p); hasGhost {
		current, currentColByte := v.Doc.Buffer.Position(v.Head())
		ghostSpec = &editor.GhostBlockSpec{
			Row:       current,
			ByteInRow: currentColByte,
			Lines:     ghostLines,
		}
	}
	p.EditorRows = editor.BuildVisibleRowsInto(p.EditorRows[:0], editor.ViewportRequest{
		Buffer:     v.Doc.Buffer,
		TopLogical: v.Top,
		TopSubRow:  v.TopSubRow,
		Height:     p.BodyRect.H,
		Config:     cfg,
		Ghost:      ghostSpec,
	})
}

func (a *App) dragCopyEditorAt(x, y int, allowScroll bool) {
	d := a.copyEditorDrag
	p := a.findPane(d.PaneID)
	if p == nil || p.Kind != paneEditor || p.Hidden || p.Collapsed || p.ActiveDoc != d.Doc {
		a.drag = ""
		a.copyEditorDrag = copyEditorDragState{}
		return
	}
	v := p.activeView()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return
	}
	cr := a.editorContentRect(p)
	if cr.W <= 0 || cr.H <= 0 {
		return
	}
	a.copyEditorDrag.LastX, a.copyEditorDrag.LastY = x, y
	a.setActivePane(p)
	if allowScroll && (y < cr.Y || y >= cr.Y+cr.H) {
		cfg := a.displayConfigForPane(p, v)
		delta := 1
		if y < cr.Y {
			delta = -1
		}
		prevTop, prevSub := v.Top, v.TopSubRow
		v.Top, v.TopSubRow = editor.ScrollByDisplayRows(v.Doc.Buffer, v.Top, v.TopSubRow, delta, cfg)
		if v.Top != prevTop || v.TopSubRow != prevSub {
			a.refreshEditorVisibleRows(p, v, cfg)
		}
	}
	b := v.Doc.Buffer
	pt := a.editorCopyPointAt(p, v, cr, x, y)
	pos := pt.pos
	switch d.Mode {
	case 1:
		wlo, whi := pos, pos
		if pt.dragHit {
			wlo, whi = b.WordRange(pt.hitPos)
			if a.cfg.WordWrap != "on" && pt.hasVisBounds {
				wlo = max(wlo, pt.visStartOff)
				whi = min(whi, pt.visEndOff)
				if wlo > whi {
					wlo, whi = pos, pos
				}
			}
		}
		if wlo < d.AnchorLo {
			v.Selections = []text.Selection{{Anchor: d.AnchorHi, Head: wlo}}
		} else {
			v.Selections = []text.Selection{{Anchor: d.AnchorLo, Head: max(whi, d.AnchorHi)}}
		}
	case 2:
		row, _ := b.Position(pos)
		minRow, maxRow := min(d.AnchorRow, row), max(d.AnchorRow, row)
		lo := b.LineStart(minRow)
		hi := b.LineEnd(maxRow)
		if hi < b.Len() {
			hi++
		}
		if row < d.AnchorRow {
			v.Selections = []text.Selection{{Anchor: hi, Head: lo}}
		} else {
			v.Selections = []text.Selection{{Anchor: lo, Head: hi}}
		}
	default:
		v.Set(pos, true)
	}
}

func (a *App) finishCopyEditorDrag() {
	d := a.copyEditorDrag
	a.copyEditorDrag = copyEditorDragState{}
	p := a.findPane(d.PaneID)
	if p == nil || p.Kind != paneEditor || p.ActiveDoc != d.Doc {
		return
	}
	v := p.activeView()
	if v == nil {
		return
	}
	if selected := editorNonEmptySelectedText(v); selected != "" {
		a.copyOwner = copyOwner{Kind: copyBoxEditor, PaneID: p.ID, Doc: v.Doc}
		a.commitCopyModeCopy(selected, "Editor", false)
		return
	}
	if a.copyOwner.Kind == copyBoxEditor && a.copyOwner.PaneID == p.ID {
		a.copyOwner = copyOwner{}
	}
}

func (a *App) finishCopyTerminalDrag(tab *terminalTab) {
	if tab == nil || tab.closed || !tab.selection.Active {
		if a.copyOwner.Kind == copyBoxTerminal && a.copyOwner.TermTab == tab {
			a.copyOwner = copyOwner{}
		}
		return
	}
	selected := extractTerminalSelection(tab)
	if selected == "" {
		a.clearTerminalSelection(tab)
		return
	}
	a.recordTerminalSelectionValidation(tab)
	a.commitCopyModeCopy(selected, "Terminal", true)
}

// Unified read-only surface selection engine (Markdown/Plugin Preview, Git Diff, Problems).

func surfaceGraphemeClass(r rune) (uint8, rune) {
	if isTermWordRune(r) {
		return 1, 0
	}
	if unicode.IsSpace(r) {
		return 2, 0
	}
	return 3, r
}

// surfaceWordBounds finds the contiguous word/whitespace/punctuation run containing
// targetCol in a single zero-allocation pass, stopping as soon as the matched run ends
// or leaves the visible viewport [left, left+width). Unrendered graphemes clipped at
// the left or right viewport edge break runs so highlight and copied text always match.
func surfaceWordBounds(line string, tabSize, left, width, targetCol int) (int, int, bool) {
	if line == "" || targetCol < 0 {
		return 0, 0, false
	}
	if left < 0 {
		left = 0
	}
	if width > 0 && (targetCol < left || targetCol >= left+width) {
		return 0, 0, false
	}
	if tabSize <= 0 {
		tabSize = 4
	}
	var (
		col     int
		state   = -1
		rest    = line
		hasRun  bool
		runKind uint8
		runRune rune
		runLo   int
		runHi   int
		found   bool
	)
	for len(rest) > 0 {
		var str string
		var boundaries int
		str, rest, boundaries, state = uniseg.StepString(rest, state)
		gw := max(1, boundaries>>uniseg.ShiftWidth)
		if str == "\t" {
			gw = tabSize - col%tabSize
		}
		endCol := col + gw - 1
		if width > 0 && col-left >= width {
			break
		}
		visible := endCol >= left
		if visible && str != "\t" {
			if (left > 0 && col < left) || (width > 0 && col-left+gw > width) {
				visible = false
			}
		}
		if !visible {
			if found {
				break
			}
			hasRun = false
			if width > 0 && col-left+gw > width {
				break
			}
			col += gw
			continue
		}

		visLo := max(col, left)
		visHi := endCol
		if width > 0 && visHi >= left+width {
			visHi = left + width - 1
		}
		first := ' '
		for _, r := range str {
			first = r
			break
		}
		kind, ch := surfaceGraphemeClass(first)
		if hasRun && kind == runKind && ch == runRune {
			runHi = visHi
		} else {
			if found {
				break
			}
			hasRun = true
			runKind = kind
			runRune = ch
			runLo = visLo
			runHi = visHi
		}
		if targetCol >= visLo && targetCol <= visHi {
			found = true
		}
		col += gw
	}
	if !found {
		return 0, 0, false
	}
	return runLo, runHi, true
}

func extractSurfaceLineRange(line string, tabSize, c0, c1 int) string {
	if line == "" || (c1 >= 0 && c0 > c1) {
		return ""
	}
	if tabSize <= 0 {
		tabSize = 4
	}
	var b strings.Builder
	col := 0
	state := -1
	rest := line
	for len(rest) > 0 {
		var str string
		var boundaries int
		str, rest, boundaries, state = uniseg.StepString(rest, state)
		gw := max(1, boundaries>>uniseg.ShiftWidth)
		if str == "\t" {
			gw = tabSize - col%tabSize
		}
		endCol := col + gw - 1
		if c1 >= 0 && col > c1 {
			break
		}
		if endCol >= c0 {
			b.WriteString(str)
		}
		col += gw
	}
	return b.String()
}

func markdownLinePlainText(line markdownLine) string {
	if len(line) == 0 {
		return ""
	}
	var b strings.Builder
	for _, run := range line {
		b.WriteString(run.Text)
	}
	return b.String()
}

type surfaceViewInfo struct {
	contentRect rect
	top         int
	left        int
	lineCount   int
	tabSize     int
	lineAt      func(row int) (line string, skip bool)
	scrollBy    func(delta int)
}

func (a *App) surfaceInfoFor(kind copyBoxKind, paneID int, preview *pluginSplitPreview, comp *gitComparison, diffPane int) (surfaceViewInfo, bool) {
	switch kind {
	case copyBoxPreview:
		p := a.pluginPreview()
		if p == nil || (preview != nil && p != preview) {
			return surfaceViewInfo{}, false
		}
		cr := a.previewContentRect(p)
		if cr.W <= 0 || cr.H <= 0 {
			return surfaceViewInfo{}, false
		}
		total := a.pluginSplitTotal()
		if p.Reading {
			return surfaceViewInfo{
				contentRect: cr,
				top:         p.Top,
				left:        0,
				lineCount:   len(p.Rendered),
				tabSize:     4,
				lineAt: func(row int) (string, bool) {
					if row < 0 || row >= len(p.Rendered) {
						return "", true
					}
					return markdownLinePlainText(p.Rendered[row]), false
				},
				scrollBy: func(delta int) {
					p.Top = max(0, min(max(0, total-cr.H), p.Top+delta))
				},
			}, true
		}
		buf := p.contentBuffer()
		return surfaceViewInfo{
			contentRect: cr,
			top:         p.Top,
			left:        p.Left,
			lineCount:   buf.LineCount(),
			tabSize:     a.cfg.TabSize,
			lineAt: func(row int) (string, bool) {
				if row < 0 || row >= buf.LineCount() {
					return "", true
				}
				return buf.Line(row), false
			},
			scrollBy: func(delta int) {
				p.Top = max(0, min(max(0, total-cr.H), p.Top+delta))
			},
		}, true

	case copyBoxDiff:
		if !a.comparing() || a.comparison == nil || (comp != nil && a.comparison != comp) {
			return surfaceViewInfo{}, false
		}
		c := a.comparison
		cr := a.diffContentRect(c, diffPane)
		if cr.W <= 0 || cr.H <= 0 {
			return surfaceViewInfo{}, false
		}
		return surfaceViewInfo{
			contentRect: cr,
			top:         c.Top,
			left:        c.Left[diffPane],
			lineCount:   len(c.Rows),
			tabSize:     a.cfg.TabSize,
			lineAt: func(row int) (string, bool) {
				if row < 0 || row >= len(c.Rows) {
					return "", true
				}
				r := c.Rows[row]
				if diffPane == 1 {
					if r.NewNumber == 0 && !c.Pair.Binary {
						return "", true
					}
					return r.New, false
				}
				if r.OldNumber == 0 && !c.Pair.Binary {
					return "", true
				}
				return r.Old, false
			},
			scrollBy: func(delta int) {
				c.Top = max(0, min(max(0, len(c.Rows)-cr.H), c.Top+delta))
			},
		}, true

	case copyBoxProblems:
		p := a.findPane(paneID)
		if p == nil || p.Kind != paneProblems || p.Hidden || p.Collapsed {
			return surfaceViewInfo{}, false
		}
		cr := a.problemsContentRect(p)
		if cr.W <= 0 || cr.H <= 0 {
			return surfaceViewInfo{}, false
		}
		items := a.problems()
		return surfaceViewInfo{
			contentRect: cr,
			top:         a.problemTop,
			left:        0,
			lineCount:   len(items),
			// drawProblemsPane renders via putCell, which draws each tab as a single-cell space.
			tabSize: 1,
			lineAt: func(row int) (string, bool) {
				if row < 0 || row >= len(items) {
					return "", true
				}
				return items[row].Label, false
			},
			scrollBy: func(delta int) {
				a.problemTop = max(0, min(max(0, len(items)-cr.H), a.problemTop+delta))
			},
		}, true

	case copyBoxACP:
		st := a.acpStateForCopyPane(paneID)
		if st == nil || !st.open {
			return surfaceViewInfo{}, false
		}
		cr := a.acpContentRectFor(st)
		if cr.W <= 0 || cr.H <= 0 {
			return surfaceViewInfo{}, false
		}
		return surfaceViewInfo{
			contentRect: cr,
			top:         st.scrollTop,
			left:        0,
			lineCount:   len(st.renderedLines),
			tabSize:     4,
			lineAt: func(row int) (string, bool) {
				if row < 0 || row >= len(st.renderedLines) {
					return "", true
				}
				return markdownLinePlainText(st.renderedLines[row]), false
			},
			scrollBy: func(delta int) {
				maxTop := max(0, len(st.renderedLines)-cr.H)
				next := max(0, min(maxTop, st.scrollTop+delta))
				st.scrollTop = next
				st.autoFollow = next >= maxTop
			},
		}, true
	}
	return surfaceViewInfo{}, false
}

func (a *App) validateCopySurfaceSelection() bool {
	s := a.copySel
	if !s.Active {
		return false
	}
	invalidate := func() bool {
		kind := a.copySel.Kind
		a.copySel = surfaceSelection{}
		if a.copyOwner.Kind == kind {
			a.copyOwner = copyOwner{}
		}
		return false
	}
	switch s.Kind {
	case copyBoxPreview:
		p := a.pluginPreview()
		if p == nil || p != s.Preview || p.Reading != s.Reading {
			return invalidate()
		}
		if p.Reading {
			var curHead *markdownLine
			if len(p.Rendered) > 0 {
				curHead = &p.Rendered[0]
			}
			if p.RenderSeq != s.RenderSeq || len(p.Rendered) != s.RenderedLen || curHead != s.RenderedHead {
				return invalidate()
			}
			return true
		}
		buf := p.contentBuffer()
		if buf == nil || buf != s.DocBuffer || buf.Version != s.DocVersion {
			return invalidate()
		}
		return true
	case copyBoxDiff:
		if !a.comparing() || a.comparison == nil || a.comparison != s.Comparison {
			return invalidate()
		}
		return true
	case copyBoxProblems:
		p := a.findPane(s.PaneID)
		if p == nil || p.Kind != paneProblems || p.Hidden || p.Collapsed {
			return invalidate()
		}
		items := a.problems()
		start, end := s.ordered()
		if len(items) == 0 || start.Row < 0 || end.Row >= len(items) {
			return invalidate()
		}
		if len(s.ProblemLabels) != end.Row-start.Row+1 {
			return invalidate()
		}
		for row := start.Row; row <= end.Row; row++ {
			if items[row].Label != s.ProblemLabels[row-start.Row] {
				return invalidate()
			}
		}
		return true
	case copyBoxACP:
		st := a.acpStateForCopyPane(s.PaneID)
		if st == nil || !st.open || st.bodyRect.W <= 3 || st.bodyRect.H <= 0 ||
			st.renderedSeq != s.RenderSeq || len(st.renderedLines) != s.RenderedLen || st.renderedWidth != s.RenderWidth {
			return invalidate()
		}
		return true
	default:
		return invalidate()
	}
}

func snapshotProblemSelection(sel *surfaceSelection, info surfaceViewInfo) {
	if sel == nil || sel.Kind != copyBoxProblems {
		return
	}
	if !sel.Active || info.lineCount == 0 {
		sel.ProblemLabels = nil
		return
	}
	start, end := sel.ordered()
	start.Row = max(0, min(start.Row, info.lineCount-1))
	end.Row = max(0, min(end.Row, info.lineCount-1))
	if start.Row > end.Row {
		sel.ProblemLabels = nil
		return
	}
	labels := make([]string, 0, end.Row-start.Row+1)
	for row := start.Row; row <= end.Row; row++ {
		line, _ := info.lineAt(row)
		labels = append(labels, line)
	}
	sel.ProblemLabels = labels
}

func (a *App) clearProblemsCopySelection() {
	if a.copySel.Kind == copyBoxProblems {
		a.copySel = surfaceSelection{}
	}
	if a.copySurfaceDrag.Kind == copyBoxProblems {
		if a.drag == "surfaceSelect" {
			a.drag = ""
		}
		a.copySurfaceDrag = surfaceDragState{}
	}
	if a.copyOwner.Kind == copyBoxProblems {
		a.copyOwner = copyOwner{}
	}
}

// reconcileProblemsCopySelection preserves an active Problems selection or in-progress
// drag when an LSP diagnostic update leaves the selected rows and drag anchor intact,
// and clears/cancels it when any tracked row shifted, changed, or disappeared.
func (a *App) reconcileProblemsCopySelection() {
	draggingProblems := a.drag == "surfaceSelect" && a.copySurfaceDrag.Kind == copyBoxProblems
	hasProblemsSel := a.copySel.Active && a.copySel.Kind == copyBoxProblems
	if !draggingProblems && !hasProblemsSel {
		return
	}
	if draggingProblems {
		items := a.problems()
		row := a.copySurfaceDrag.AnchorRow
		if row < 0 || row >= len(items) || items[row].Label != a.copySurfaceDrag.AnchorLabel {
			a.clearProblemsCopySelection()
			return
		}
	}
	if hasProblemsSel && !a.validateCopySurfaceSelection() {
		a.clearProblemsCopySelection()
	}
}

func (a *App) clearPreviewCopySelection() {
	if a.copySel.Kind == copyBoxPreview {
		a.copySel = surfaceSelection{}
	}
	if a.copySurfaceDrag.Kind == copyBoxPreview {
		if a.drag == "surfaceSelect" {
			a.drag = ""
		}
		a.copySurfaceDrag = surfaceDragState{}
	}
	if a.copyOwner.Kind == copyBoxPreview {
		a.copyOwner = copyOwner{}
	}
}

func (a *App) clearDiffCopySelection() {
	if a.copySel.Kind == copyBoxDiff {
		a.copySel = surfaceSelection{}
	}
	if a.copySurfaceDrag.Kind == copyBoxDiff {
		if a.drag == "surfaceSelect" {
			a.drag = ""
		}
		a.copySurfaceDrag = surfaceDragState{}
	}
	if a.copyOwner.Kind == copyBoxDiff {
		a.copyOwner = copyOwner{}
	}
}

func (a *App) clearACPCopySelection() {
	if a.copySel.Kind == copyBoxACP {
		a.copySel = surfaceSelection{}
	}
	if a.copySurfaceDrag.Kind == copyBoxACP {
		if a.drag == "surfaceSelect" {
			a.drag = ""
		}
		a.copySurfaceDrag = surfaceDragState{}
	}
	if a.copyOwner.Kind == copyBoxACP {
		a.copyOwner = copyOwner{}
	}
	if a.acp != nil {
		a.acp.pendingClick = nil
	}
}

// surfaceHitColForScreenX maps a screen x-offset dx inside a horizontally scrolled
// surface to a visual column matching drawComparisonLineWithDiffs. hit reports
// whether dx landed on a rendered grapheme cell (false for cells past line end or
// blank cells left by a wide grapheme clipped at the left or right viewport edge).
func surfaceHitColForScreenX(line string, tabSize, left, dx, width int) (int, bool) {
	rawCol := left + max(0, dx)
	if line == "" {
		return rawCol, false
	}
	if tabSize <= 0 {
		tabSize = 4
	}
	col := 0
	state := -1
	rest := line
	for len(rest) > 0 {
		var str string
		var boundaries int
		str, rest, boundaries, state = uniseg.StepString(rest, state)
		gw := max(1, boundaries>>uniseg.ShiftWidth)
		if str == "\t" {
			gw = tabSize - col%tabSize
		}
		endCol := col + gw - 1
		if rawCol <= endCol {
			if str != "\t" {
				if left > 0 && col < left {
					return endCol + 1, false
				}
				if width > 0 && col-left+gw > width {
					return max(left, col-1), false
				}
			}
			return rawCol, true
		}
		col += gw
	}
	return rawCol, false
}

func surfaceColForScreenX(line string, tabSize, left, dx, width int) int {
	col, _ := surfaceHitColForScreenX(line, tabSize, left, dx, width)
	return col
}

// surfaceLineHasVisibleContent reports whether at least one grapheme of line is
// rendered inside the horizontal viewport [left, left+width), matching the
// clipping rules of drawComparisonLineWithDiffs and surfaceHitColForScreenX.
func surfaceLineHasVisibleContent(line string, tabSize, left, width int) bool {
	if line == "" || width <= 0 {
		return false
	}
	if tabSize <= 0 {
		tabSize = 4
	}
	col := 0
	state := -1
	rest := line
	for len(rest) > 0 {
		var str string
		var boundaries int
		str, rest, boundaries, state = uniseg.StepString(rest, state)
		gw := max(1, boundaries>>uniseg.ShiftWidth)
		if str == "\t" {
			gw = tabSize - col%tabSize
		}
		endCol := col + gw - 1
		if col-left >= width {
			break
		}
		if endCol >= left {
			if str == "\t" {
				return true
			}
			if !(left > 0 && col < left) && col-left+gw <= width {
				return true
			}
		}
		col += gw
	}
	return false
}

func (a *App) startSurfaceSelect(kind copyBoxKind, paneID int, preview *pluginSplitPreview, comp *gitComparison, diffPane int, x, y int, mod tcell.ModMask) bool {
	info, ok := a.surfaceInfoFor(kind, paneID, preview, comp, diffPane)
	if !ok || !info.contentRect.contains(x, y) || info.lineCount == 0 {
		return false
	}

	a.clearCopySelectionsExcept(copyOwner{Kind: kind, PaneID: paneID, DiffPane: diffPane})

	row := info.top + (y - info.contentRect.Y)
	if row < 0 || row >= info.lineCount {
		a.copySel = surfaceSelection{}
		return true
	}
	line, skip := info.lineAt(row)
	col, hit := surfaceHitColForScreenX(line, info.tabSize, info.left, x-info.contentRect.X, info.contentRect.W)

	if time.Since(a.clickTime) < 400*time.Millisecond && abs(x-a.clickX) <= 1 && y == a.clickY {
		a.clickCount = a.clickCount%3 + 1
	} else {
		a.clickCount = 1
	}
	a.clickTime = time.Now()
	a.clickX = x
	a.clickY = y

	sel := surfaceSelection{
		Kind:       kind,
		PaneID:     paneID,
		Preview:    preview,
		Comparison: comp,
		DiffPane:   diffPane,
	}
	if preview != nil {
		buf := preview.contentBuffer()
		sel.Reading = preview.Reading
		sel.RenderBuffer = preview.RenderBuffer
		sel.RenderVersion = preview.RenderVersion
		sel.RenderWidth = preview.RenderWidth
		sel.RenderSeq = preview.RenderSeq
		sel.RenderedLen = len(preview.Rendered)
		if len(preview.Rendered) > 0 {
			sel.RenderedHead = &preview.Rendered[0]
		}
		sel.DocBuffer = buf
		if buf != nil {
			sel.DocVersion = buf.Version
		}
	}
	if kind == copyBoxACP {
		if st := a.acpStateForCopyPane(paneID); st != nil {
			sel.RenderSeq = st.renderedSeq
			sel.RenderedLen = len(st.renderedLines)
			sel.RenderWidth = st.renderedWidth
		}
	}

	pos := surfacePos{Row: row, Col: col}
	anchorLo, anchorHi := col, col
	switch a.clickCount {
	case 2:
		if !skip && hit && line != "" {
			if lo, hi, ok := surfaceWordBounds(line, info.tabSize, info.left, info.contentRect.W, col); ok {
				sel.Active = true
				sel.Anchor = surfacePos{Row: row, Col: lo}
				sel.Head = surfacePos{Row: row, Col: hi}
				sel.Mode = 1
				anchorLo, anchorHi = lo, hi
			}
		}
		if !sel.Active {
			sel.Anchor = pos
			sel.Head = pos
			sel.Mode = 0
		}
	case 3:
		if !skip && surfaceLineHasVisibleContent(line, info.tabSize, info.left, info.contentRect.W) {
			sel.Active = true
			sel.Anchor = surfacePos{Row: row, Col: 0}
			sel.Head = surfacePos{Row: row, Col: surfaceLineEndCol}
			sel.Mode = 2
			anchorLo, anchorHi = 0, surfaceLineEndCol
		} else {
			sel.Anchor = pos
			sel.Head = pos
			sel.Mode = 0
		}
	default:
		if mod&tcell.ModShift != 0 && a.validateCopySurfaceSelection() &&
			a.copySel.Kind == kind && a.copySel.PaneID == paneID && a.copySel.DiffPane == diffPane && a.copySel.Preview == preview && a.copySel.Comparison == comp {
			sel = a.copySel
			sel.Active = true
			sel.Head = pos
			sel.Mode = 0
		} else {
			sel.Active = false
			sel.Anchor = pos
			sel.Head = pos
			sel.Mode = 0
		}
	}

	snapshotProblemSelection(&sel, info)
	anchorRow := row
	if sel.Anchor.Row >= 0 && sel.Anchor.Row < info.lineCount {
		anchorRow = sel.Anchor.Row
	}
	var anchorLabel string
	if kind == copyBoxProblems {
		anchorLabel, _ = info.lineAt(anchorRow)
	}
	a.copySel = sel
	a.copyOwner = copyOwner{Kind: kind, PaneID: paneID, DiffPane: diffPane}
	a.drag = "surfaceSelect"
	a.copySurfaceDrag = surfaceDragState{
		Kind:        kind,
		PaneID:      paneID,
		Preview:     preview,
		Comparison:  comp,
		DiffPane:    diffPane,
		AnchorRow:   anchorRow,
		AnchorLo:    anchorLo,
		AnchorHi:    anchorHi,
		AnchorLabel: anchorLabel,
		LastX:       x,
		LastY:       y,
	}
	return true
}

func (a *App) dragSurfaceSelection(x, y int) {
	a.dragSurfaceSelectionAt(x, y, true)
}

func (a *App) dragSurfaceSelectionAt(x, y int, allowScroll bool) {
	d := a.copySurfaceDrag
	info, ok := a.surfaceInfoFor(d.Kind, d.PaneID, d.Preview, d.Comparison, d.DiffPane)
	if !ok || info.lineCount == 0 {
		a.drag = ""
		a.copySurfaceDrag = surfaceDragState{}
		return
	}
	if d.Kind == copyBoxProblems {
		if d.AnchorRow < 0 || d.AnchorRow >= info.lineCount {
			a.clearProblemsCopySelection()
			return
		}
		if anchorLine, _ := info.lineAt(d.AnchorRow); anchorLine != d.AnchorLabel {
			a.clearProblemsCopySelection()
			return
		}
	}
	a.copySurfaceDrag.LastX, a.copySurfaceDrag.LastY = x, y
	cr := info.contentRect
	if allowScroll {
		if y < cr.Y {
			info.scrollBy(-1)
			info, ok = a.surfaceInfoFor(d.Kind, d.PaneID, d.Preview, d.Comparison, d.DiffPane)
			if !ok {
				return
			}
			cr = info.contentRect
		} else if y >= cr.Y+cr.H {
			info.scrollBy(1)
			info, ok = a.surfaceInfoFor(d.Kind, d.PaneID, d.Preview, d.Comparison, d.DiffPane)
			if !ok {
				return
			}
			cr = info.contentRect
		}
	}

	cx := max(cr.X, min(x, cr.X+cr.W-1))
	cy := max(cr.Y, min(y, cr.Y+cr.H-1))
	row := max(0, min(info.top+(cy-cr.Y), info.lineCount-1))
	line, _ := info.lineAt(row)
	col, hit := surfaceHitColForScreenX(line, info.tabSize, info.left, cx-cr.X, cr.W)

	sel := &a.copySel
	switch sel.Mode {
	case 1:
		wlo, whi := col, col
		if hit {
			if lo, hi, ok := surfaceWordBounds(line, info.tabSize, info.left, cr.W, col); ok {
				wlo, whi = lo, hi
			}
		}
		if row < d.AnchorRow || (row == d.AnchorRow && wlo < d.AnchorLo) {
			sel.Anchor = surfacePos{Row: d.AnchorRow, Col: d.AnchorHi}
			sel.Head = surfacePos{Row: row, Col: wlo}
		} else {
			sel.Anchor = surfacePos{Row: d.AnchorRow, Col: d.AnchorLo}
			headCol := whi
			if row == d.AnchorRow && headCol < d.AnchorHi {
				headCol = d.AnchorHi
			}
			sel.Head = surfacePos{Row: row, Col: headCol}
		}
		sel.Active = true
	case 2:
		if row < d.AnchorRow {
			sel.Anchor = surfacePos{Row: d.AnchorRow, Col: surfaceLineEndCol}
			sel.Head = surfacePos{Row: row, Col: 0}
		} else {
			sel.Anchor = surfacePos{Row: d.AnchorRow, Col: 0}
			sel.Head = surfacePos{Row: row, Col: surfaceLineEndCol}
		}
		sel.Active = true
	default:
		pos := surfacePos{Row: row, Col: col}
		sel.Head = pos
		if pos != sel.Anchor {
			sel.Active = true
		}
	}
	if d.Kind == copyBoxProblems {
		a.problemSelected = row
	}
	snapshotProblemSelection(sel, info)
}

func (a *App) extractSurfaceSelection(sel surfaceSelection) string {
	if !sel.Active {
		return ""
	}
	info, ok := a.surfaceInfoFor(sel.Kind, sel.PaneID, sel.Preview, sel.Comparison, sel.DiffPane)
	if !ok || info.lineCount == 0 {
		return ""
	}
	start, end := sel.ordered()
	start.Row = max(0, min(start.Row, info.lineCount-1))
	end.Row = max(0, min(end.Row, info.lineCount-1))
	if start.Row > end.Row {
		return ""
	}
	lines := make([]string, 0, end.Row-start.Row+1)
	for row := start.Row; row <= end.Row; row++ {
		line, skip := info.lineAt(row)
		if skip {
			continue
		}
		c0, c1 := 0, -1
		if row == start.Row {
			c0 = max(0, start.Col)
		}
		if row == end.Row {
			if end.Col >= surfaceLineEndCol {
				c1 = -1
			} else {
				c1 = max(0, end.Col)
			}
		}
		lines = append(lines, extractSurfaceLineRange(line, info.tabSize, c0, c1))
	}
	return strings.Join(lines, "\n")
}

func (a *App) copySurfaceSelectionNow() bool {
	if !a.validateCopySurfaceSelection() {
		return false
	}
	selected := a.extractSurfaceSelection(a.copySel)
	if selected == "" {
		return false
	}
	a.commitCopyModeCopy(selected, copySurfaceSourceLabel(a.copySel), false)
	return true
}

func (a *App) finishSurfaceSelectDrag() {
	endedKind := a.copySurfaceDrag.Kind
	endedPaneID := a.copySurfaceDrag.PaneID
	a.copySurfaceDrag = surfaceDragState{}
	var pendingACPClick *acpBlockHit
	var pendingACPState *acpState
	if endedKind == copyBoxACP {
		pendingACPState = a.acpStateForCopyPane(endedPaneID)
		if pendingACPState != nil {
			pendingACPClick = pendingACPState.pendingClick
			pendingACPState.pendingClick = nil
		}
	}
	if !a.validateCopySurfaceSelection() {
		if pendingACPClick != nil && !a.copyMode {
			a.withACPSession(pendingACPState, func() {
				a.executeACPBlockClick(*pendingACPClick)
			})
		}
		return
	}
	if selected := a.extractSurfaceSelection(a.copySel); selected != "" {
		a.commitCopyModeCopy(selected, copySurfaceSourceLabel(a.copySel), false)
	} else {
		a.copySel = surfaceSelection{}
		if a.copyOwner.Kind == copyBoxPreview || a.copyOwner.Kind == copyBoxDiff || a.copyOwner.Kind == copyBoxProblems || a.copyOwner.Kind == copyBoxACP {
			a.copyOwner = copyOwner{}
		}
		if pendingACPClick != nil && !a.copyMode {
			a.withACPSession(pendingACPState, func() {
				a.executeACPBlockClick(*pendingACPClick)
			})
		}
	}
}

// Rendering helpers: strictly clipped highlight inside contentRect + zero-layout-shift boundary cue.

func (a *App) highlightSurfaceSelection(info surfaceViewInfo, sel surfaceSelection) {
	contentRect := info.contentRect
	if !sel.Active || contentRect.W <= 0 || contentRect.H <= 0 || info.lineCount <= 0 {
		return
	}
	start, end := sel.ordered()
	for dy := 0; dy < contentRect.H; dy++ {
		row := info.top + dy
		if row < start.Row || row > end.Row || row >= info.lineCount {
			continue
		}
		if _, skip := info.lineAt(row); skip {
			continue
		}
		y := contentRect.Y + dy
		for dx := 0; dx < contentRect.W; dx++ {
			col := info.left + dx
			x := contentRect.X + dx
			str, st, w := a.screen.Get(x, y)
			if w == 0 {
				continue
			}
			if w < 1 {
				w = 1
			}
			inSel := sel.contains(row, col) || (w > 1 && sel.contains(row, col+w-1))
			if !inSel {
				if w > 1 {
					dx += w - 1
				}
				continue
			}
			if str == "" {
				str = " "
			}
			a.screen.Put(x, y, str, a.workbenchStyle(st.Background(a.colors.selection)))
			if w > 1 {
				dx += w - 1
			}
		}
	}
}

func (a *App) highlightPreviewSelection(p *pluginSplitPreview) {
	if !a.validateCopySurfaceSelection() || a.copySel.Kind != copyBoxPreview || a.copySel.Preview != p {
		return
	}
	info, ok := a.surfaceInfoFor(copyBoxPreview, 0, p, nil, 0)
	if !ok {
		return
	}
	a.highlightSurfaceSelection(info, a.copySel)
}

func (a *App) highlightDiffSelection(c *gitComparison, diffPane int) {
	if !a.validateCopySurfaceSelection() || a.copySel.Kind != copyBoxDiff || a.copySel.Comparison != c || a.copySel.DiffPane != diffPane {
		return
	}
	info, ok := a.surfaceInfoFor(copyBoxDiff, 0, nil, c, diffPane)
	if !ok {
		return
	}
	a.highlightSurfaceSelection(info, a.copySel)
}

func (a *App) highlightProblemsSelection(p *pane) {
	if !a.validateCopySurfaceSelection() || a.copySel.Kind != copyBoxProblems || a.copySel.PaneID != p.ID {
		return
	}
	info, ok := a.surfaceInfoFor(copyBoxProblems, p.ID, nil, nil, 0)
	if !ok {
		return
	}
	a.highlightSurfaceSelection(info, a.copySel)
}

func (a *App) highlightACPSelection() {
	a.highlightACPSelectionFor(a.acp, a.currentACPCopyPaneID())
}

func (a *App) highlightACPSelectionFor(st *acpState, paneID int) {
	if st == nil || !a.validateCopySurfaceSelection() || a.copySel.Kind != copyBoxACP || a.copySel.PaneID != paneID {
		return
	}
	info, ok := a.surfaceInfoFor(copyBoxACP, paneID, nil, nil, 0)
	if !ok {
		return
	}
	a.highlightSurfaceSelection(info, a.copySel)
}

func (a *App) copyBoxAt(x, y int) (copyBoxRef, string) {
	if a.modal != nil || a.terminalMenu != nil || a.termFind != nil {
		return copyBoxRef{}, ""
	}
	if laneID, st, _ := a.acpLaneAtContentPoint(x, y); st != nil {
		return copyBoxRef{Kind: copyBoxACP, PaneID: laneID}, "Agent content · Drag / 2x / 3x to select & copy · Right-click re-copy"
	}
	// In ADE mode, skip hidden Stage panes so invisible code/terminal/diff surfaces never capture Copy Mode hits.
	if a.inADEMode() {
		if !a.ade.stageOpen {
			return copyBoxRef{}, ""
		}
		switch a.ade.stageTab {
		case adeStageTerminal:
			for _, p := range a.visibleTerminalPanes() {
				if a.terminalContentRect(p).contains(x, y) {
					return copyBoxRef{Kind: copyBoxTerminal, PaneID: p.ID}, "Terminal content · Drag / 2x / 3x to select & copy · Right-click re-copy"
				}
			}
			return copyBoxRef{}, ""
		case adeStageCode:
			if p := a.pluginPreview(); p != nil && a.previewContentRect(p).contains(x, y) {
				return copyBoxRef{Kind: copyBoxPreview}, "Preview content · Drag / 2x / 3x to select & copy · Right-click re-copy"
			}
			if a.comparing() && a.comparison != nil {
				for dp := 0; dp < 2; dp++ {
					if a.diffContentRect(a.comparison, dp).contains(x, y) {
						side := "Old"
						if dp == 1 {
							side = "New"
						}
						return copyBoxRef{Kind: copyBoxDiff, DiffPane: dp}, "Diff (" + side + ") · Drag / 2x / 3x to select & copy · Right-click re-copy"
					}
				}
			}
			for _, p := range a.visiblePanes() {
				if p.Kind != paneEditor {
					continue
				}
				if a.comparing() && rectsOverlap(p.Rect, a.editorArea) {
					continue
				}
				if a.editorContentRect(p).contains(x, y) {
					return copyBoxRef{Kind: copyBoxEditor, PaneID: p.ID}, "Editor content · Drag / 2x / 3x to select & copy · Right-click re-copy"
				}
			}
			return copyBoxRef{}, ""
		default:
			// Review / Overview stages do not expose hidden editor or terminal boxes.
			return copyBoxRef{}, ""
		}
	}
	for _, p := range a.visiblePanes() {
		if p.Kind == paneTerminal && a.terminalContentRect(p).contains(x, y) {
			return copyBoxRef{Kind: copyBoxTerminal, PaneID: p.ID}, "Terminal content · Drag / 2x / 3x to select & copy · Right-click re-copy"
		}
		if p.Kind == paneProblems && a.problemsContentRect(p).contains(x, y) {
			return copyBoxRef{Kind: copyBoxProblems, PaneID: p.ID}, "Problems content · Drag / 2x / 3x to select & copy · Right-click re-copy"
		}
	}
	if p := a.pluginPreview(); p != nil && a.previewContentRect(p).contains(x, y) {
		return copyBoxRef{Kind: copyBoxPreview}, "Preview content · Drag / 2x / 3x to select & copy · Right-click re-copy"
	}
	if a.comparing() && a.comparison != nil {
		for dp := 0; dp < 2; dp++ {
			if a.diffContentRect(a.comparison, dp).contains(x, y) {
				side := "Old"
				if dp == 1 {
					side = "New"
				}
				return copyBoxRef{Kind: copyBoxDiff, DiffPane: dp}, "Diff (" + side + ") · Drag / 2x / 3x to select & copy · Right-click re-copy"
			}
		}
	}
	for _, p := range a.visiblePanes() {
		if p.Kind != paneEditor {
			continue
		}
		if a.comparing() && rectsOverlap(p.Rect, a.editorArea) {
			continue
		}
		if a.editorContentRect(p).contains(x, y) {
			return copyBoxRef{Kind: copyBoxEditor, PaneID: p.ID}, "Editor content · Drag / 2x / 3x to select & copy · Right-click re-copy"
		}
	}
	return copyBoxRef{}, ""
}

func (a *App) handleCopyModeRightClick(x, y int) bool {
	if !a.copyMode {
		return false
	}
	ref, _ := a.copyBoxAt(x, y)
	switch ref.Kind {
	case copyBoxEditor:
		if p := a.findPane(ref.PaneID); p != nil && p.Kind == paneEditor {
			a.setActivePane(p)
			if sel := editorNonEmptySelectedText(p.activeView()); sel != "" {
				a.commitCopyModeCopy(sel, "Editor", false)
				return true
			}
		}
		return true
	case copyBoxPreview:
		a.focus = "markdown"
		if a.validateCopySurfaceSelection() && a.copySel.Kind == copyBoxPreview {
			a.copySurfaceSelectionNow()
		}
		return true
	case copyBoxDiff:
		if a.comparing() && a.comparison != nil {
			a.comparison.Pane = ref.DiffPane
			a.focus = "diff"
			if a.validateCopySurfaceSelection() && a.copySel.Kind == copyBoxDiff && a.copySel.DiffPane == ref.DiffPane {
				a.copySurfaceSelectionNow()
			}
		}
		return true
	case copyBoxProblems:
		if p := a.findPane(ref.PaneID); p != nil && p.Kind == paneProblems {
			a.setActivePane(p)
			if a.validateCopySurfaceSelection() && a.copySel.Kind == copyBoxProblems && a.copySel.PaneID == p.ID {
				a.copySurfaceSelectionNow()
			}
		}
		return true
	case copyBoxACP:
		if ref.PaneID > 0 && a.adeMux != nil && ref.PaneID != a.adeMux.activeLaneID {
			a.switchADELane(ref.PaneID)
		}
		a.focus = "acp"
		if a.validateCopySurfaceSelection() && a.copySel.Kind == copyBoxACP && a.copySel.PaneID == ref.PaneID {
			a.copySurfaceSelectionNow()
		}
		return true
	}
	return false
}

func (a *App) activeCopyBoxRef() copyBoxRef {
	if a.drag == "copyEditor" && a.copyEditorDrag.PaneID != 0 {
		return copyBoxRef{Kind: copyBoxEditor, PaneID: a.copyEditorDrag.PaneID}
	}
	if a.drag == "surfaceSelect" && a.copySurfaceDrag.Kind != copyBoxNone {
		return copyBoxRef{Kind: a.copySurfaceDrag.Kind, PaneID: a.copySurfaceDrag.PaneID, DiffPane: a.copySurfaceDrag.DiffPane}
	}
	if a.drag == "termSelect" && a.termSelectDrag.paneID != 0 {
		return copyBoxRef{Kind: copyBoxTerminal, PaneID: a.termSelectDrag.paneID}
	}
	if a.copyHoverBox.Kind != copyBoxNone {
		return a.copyHoverBox
	}
	if a.copyOwner.Kind != copyBoxNone {
		switch a.copyOwner.Kind {
		case copyBoxTerminal:
			if a.isTerminalTabVisible(a.copyOwner.PaneID, a.copyOwner.TermTab) && a.validateCopyTerminalSelection(a.copyOwner.TermTab) {
				return copyBoxRef{Kind: copyBoxTerminal, PaneID: a.copyOwner.PaneID}
			}
		case copyBoxEditor:
			if _, ok := a.isEditorDocVisible(a.copyOwner.PaneID, a.copyOwner.Doc); ok {
				return copyBoxRef{Kind: copyBoxEditor, PaneID: a.copyOwner.PaneID}
			}
		default:
			if a.validateCopySurfaceSelection() {
				return copyBoxRef{Kind: a.copyOwner.Kind, PaneID: a.copyOwner.PaneID, DiffPane: a.copyOwner.DiffPane}
			}
		}
	}
	switch a.focus {
	case "terminal":
		if p := a.activePanelPane(); p != nil && p.Kind == paneTerminal {
			return copyBoxRef{Kind: copyBoxTerminal, PaneID: p.ID}
		}
	case "problems":
		if p := a.activePanelPane(); p != nil && p.Kind == paneProblems {
			return copyBoxRef{Kind: copyBoxProblems, PaneID: p.ID}
		}
	case "acp":
		if a.acp != nil && a.acp.open {
			return copyBoxRef{Kind: copyBoxACP, PaneID: a.currentACPCopyPaneID()}
		}
	case "markdown":
		if a.pluginPreview() != nil {
			return copyBoxRef{Kind: copyBoxPreview}
		}
	case "diff":
		if a.comparing() && a.comparison != nil {
			return copyBoxRef{Kind: copyBoxDiff, DiffPane: a.comparison.Pane}
		}
	case "editor":
		if a.comparing() && a.comparison != nil {
			return copyBoxRef{Kind: copyBoxDiff, DiffPane: a.comparison.Pane}
		}
		if p := a.activeEditorPane(); p != nil {
			return copyBoxRef{Kind: copyBoxEditor, PaneID: p.ID}
		}
	}
	return copyBoxRef{}
}

func (a *App) resolveCopyBoxFrame(ref copyBoxRef) (contentRect, outerRect rect, hasGutterRail bool, ok bool) {
	switch ref.Kind {
	case copyBoxEditor:
		p := a.findPane(ref.PaneID)
		cr := a.editorContentRect(p)
		if cr.W <= 0 || cr.H <= 0 {
			return rect{}, rect{}, false, false
		}
		return cr, p.Rect, true, true
	case copyBoxTerminal:
		p := a.findPane(ref.PaneID)
		cr := a.terminalContentRect(p)
		if cr.W <= 0 || cr.H <= 0 {
			return rect{}, rect{}, false, false
		}
		return cr, p.Rect, false, true
	case copyBoxPreview:
		p := a.pluginPreview()
		cr := a.previewContentRect(p)
		if cr.W <= 0 || cr.H <= 0 {
			return rect{}, rect{}, false, false
		}
		outer := rect{X: p.Rect.X, Y: max(0, p.Rect.Y-2), W: p.Rect.W, H: p.Rect.H + 2}
		return cr, outer, !p.Reading, true
	case copyBoxDiff:
		if !a.comparing() || a.comparison == nil {
			return rect{}, rect{}, false, false
		}
		cr := a.diffContentRect(a.comparison, ref.DiffPane)
		if cr.W <= 0 || cr.H <= 0 {
			return rect{}, rect{}, false, false
		}
		pr := a.comparison.Rects[ref.DiffPane]
		outer := rect{X: pr.X, Y: max(0, pr.Y-1), W: pr.W, H: pr.H + 1}
		return cr, outer, true, true
	case copyBoxProblems:
		p := a.findPane(ref.PaneID)
		cr := a.problemsContentRect(p)
		if cr.W <= 0 || cr.H <= 0 {
			return rect{}, rect{}, false, false
		}
		return cr, p.Rect, false, true
	case copyBoxACP:
		st := a.acpStateForCopyPane(ref.PaneID)
		cr := a.acpContentRectFor(st)
		if cr.W <= 0 || cr.H <= 0 || st == nil {
			return rect{}, rect{}, false, false
		}
		return cr, st.panelRect, false, true
	}
	return rect{}, rect{}, false, false
}

func isDividerGlyph(s string) bool {
	switch s {
	case "│", "─", "├", "┤", "┬", "┴", "┼", "┌", "┐", "└", "┘":
		return true
	default:
		return false
	}
}

// drawCopyModeBoundary adds a subtle, zero-layout-shift accent boundary cue
// around the active/hovered content box while Copy Mode is active.
func (a *App) drawCopyModeBoundary() {
	if !a.copyMode {
		return
	}
	ref := a.activeCopyBoxRef()
	cr, outer, hasGutterRail, ok := a.resolveCopyBoxFrame(ref)
	if !ok {
		return
	}
	sw, sh := a.screen.Size()
	accentFg := a.accent.GetForeground()

	tintDivider := func(x, y int) {
		if x < 0 || x >= sw || y < 0 || y >= sh {
			return
		}
		str, st, w := a.screen.Get(x, y)
		if w == 1 && isDividerGlyph(str) {
			a.screen.Put(x, y, str, a.workbenchStyle(st.Foreground(accentFg)))
		}
	}

	// Draw a crisp hairline along the gutter boundary (excluding line numbers) without overwriting markers.
	if hasGutterRail && cr.X > 0 {
		gx := cr.X - 1
		for y := cr.Y; y < cr.Y+cr.H && y < sh; y++ {
			if y < 0 {
				continue
			}
			str, st, w := a.screen.Get(gx, y)
			if w == 1 && (str == "" || str == " ") {
				a.screen.Put(gx, y, "▏", a.workbenchStyle(st.Foreground(accentFg)))
			}
		}
	}

	// Highlight existing adjacent vertical dividers.
	for y := outer.Y; y < outer.Y+outer.H; y++ {
		tintDivider(outer.X-1, y)
		tintDivider(outer.X+outer.W, y)
	}
	// Highlight existing adjacent horizontal dividers.
	for x := outer.X - 1; x <= outer.X+outer.W; x++ {
		tintDivider(x, outer.Y-1)
		tintDivider(x, outer.Y+outer.H)
	}
}
