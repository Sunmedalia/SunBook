package ui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	xvt "github.com/charmbracelet/x/vt"
	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
)

func (a *App) put(x, y, width int, s string, style tcell.Style) {
	a.putCell(x, y, width, s, a.workbenchStyle(style))
}

// putGrapheme writes a single pre-segmented, pre-sanitized grapheme cluster
// directly to the screen without re-running uniseg segmentation.
func (a *App) putGrapheme(x, y int, s string, style tcell.Style) {
	a.screen.Put(x, y, s, a.workbenchStyle(style))
}

func (a *App) putCell(x, y, width int, s string, style tcell.Style) {
	if width <= 0 {
		return
	}
	g := uniseg.NewGraphemes(s)
	pos := 0
	for g.Next() {
		str := g.Str()
		if str == "\t" {
			str = " "
		}
		for _, r := range str {
			if r < 32 || r == 127 {
				str = " "
				break
			}
		}
		w := max(1, g.Width())
		if pos+w > width {
			break
		}
		a.screen.Put(x+pos, y, str, style)
		pos += w
	}
}
func (a *App) fill(r rect, style tcell.Style) {
	a.screen.FillArea(r.X, r.Y, r.W, r.H, ' ', a.workbenchStyle(style))
}
func (a *App) layout() {
	w, h := a.screen.Size()
	zenEditor := a.zen && !a.comparing() && a.pluginPreview() == nil
	rail := 0
	if !a.zen && w >= 40 {
		rail = 5
	}
	topChrome := 1
	bottomChrome := 2
	if zenEditor {
		topChrome = 0
		bottomChrome = 1
	}
	a.activityRect = rect{0, topChrome, rail, max(0, h-topChrome-bottomChrome)}
	side := 0
	if a.sidebar && w >= 60 {
		side = min(a.sidebarWidth, w/3)
	}
	a.sideRect = rect{rail, topChrome, side, max(0, h-topChrome-bottomChrome)}
	start := rail
	if side > 0 {
		start += side + 1
	}
	width := max(0, w-start)
	workH := max(0, h-topChrome-bottomChrome)
	if a.inADEMode() {
		a.layoutADEWorkArea(start, topChrome, width, workH, h)
	} else {
		workW := a.reserveACPPanelWidth(start, topChrome, width, workH)
		a.layoutWorkArea(rect{start, topChrome, workW, workH}, h)
	}

	if p := a.pluginPreview(); p != nil && (!a.inADEMode() || (a.ade.stageOpen && a.ade.stageTab == adeStageCode)) {
		ed := a.activeEditorPane()
		host := a.editorArea
		if ed != nil && !ed.Collapsed && ed.Rect.W > 0 && ed.Rect.H > 0 {
			host = ed.Rect
		}
		topY := host.Y + 1
		if zenEditor {
			topY = host.Y
		}
		left := max(1, min(host.W-2, int(float64(host.W)*a.splitRatio)))
		p.HostRect = host
		p.SourceRect = rect{host.X, topY + 1, left, max(0, host.Y+host.H-(topY+1))}
		p.Rect = rect{host.X + left + 1, topY + 2, max(0, host.W-left-1), max(0, host.Y+host.H-(topY+2))}
		if ed != nil {
			ed.BodyRect = p.SourceRect
		}
		a.rects = [2]rect{}
		a.rects[a.active] = p.SourceRect
	}

	if a.inADEMode() {
		if sidebarFocus(a.focus) && side == 0 {
			a.focus = "acpInput"
		}
		if a.focus == "terminal" && (!a.ade.stageOpen || a.ade.stageTab != adeStageTerminal) {
			a.focus = "acpInput"
		}
		if (a.focus == "editor" || a.focus == "diff" || a.focus == "settings" || a.focus == "settingsSearch" || a.focus == "markdown") && (!a.ade.stageOpen || a.ade.stageTab != adeStageCode) {
			a.focus = "acpInput"
		}
		if a.focus == "adeOverview" && (!a.ade.stageOpen || a.ade.stageTab != adeStageOverview) {
			a.focus = "acpInput"
		}
		if (a.focus == "agentReview" || a.focus == "agentReviewEdit") && (!a.ade.stageOpen || a.ade.stageTab != adeStageReview) {
			a.focus = "acpInput"
		}
	} else {
		if sidebarFocus(a.focus) && side == 0 {
			a.focus = a.activeEditorPaneFocus()
		}
		if (a.focus == "acp" || a.focus == "acpInput") && (a.acp == nil || !a.acp.open || a.acp.panelRect.W == 0) {
			a.focus = a.activeEditorPaneFocus()
		}
		if a.panelRect.H == 0 && (a.focus == "terminal" || a.focus == "problems") {
			if ed := a.activeEditorPane(); ed != nil {
				a.activePaneID = ed.ID
			}
			a.focus = a.activeEditorPaneFocus()
		}
	}
}
func (a *App) flushScreen() {
	if a.copySheetNeedSync {
		a.copySheetNeedSync = false
		a.screen.Sync()
		return
	}
	a.screen.Show()
}

func (a *App) draw() {
	a.highlightDrawFrame++
	a.beginRenderFrame()
	a.layout()
	w, h := a.screen.Size()
	if a.copySheet != nil {
		a.drawCopySheet(w, h)
		return
	}
	a.screen.Fill(' ', a.base)
	a.screen.HideCursor()
	a.resetFrameHitboxes()
	if w < 24 || h < 7 {
		a.terminalMenu = nil
		a.closeACPDropdown()
		a.clearPluginPopover()
		a.clearADELayoutRects()
		a.put(0, 0, w, "SunBook — enlarge terminal", a.accent)
		a.flushScreen()
		return
	}
	zenEditor := a.zen && !a.comparing() && a.pluginPreview() == nil
	if !a.zen {
		a.fill(rect{0, 0, w, 1}, a.chrome)
		a.drawToolbar()
		a.drawActivityBar()
	}
	if a.sideRect.W > 0 {
		a.drawSidebar()
		for y := a.sideRect.Y; y < a.sideRect.Y+a.sideRect.H; y++ {
			a.put(a.sideRect.X+a.sideRect.W, y, 1, "│", a.base.Foreground(a.colors.border))
		}
	}
	if a.inADEMode() {
		a.drawADEWorkArea()
	} else {
		if a.comparing() {
			if a.editorArea.H > 0 {
				if !zenEditor {
					a.fill(rect{a.editorArea.X, a.editorArea.Y, a.editorArea.W, 1}, a.chrome)
					a.drawComparisonTabs(a.editorArea.X, a.editorArea.Y, a.editorArea.W)
				}
				a.drawComparison()
			}
			for _, p := range a.visiblePanes() {
				if rectsOverlap(p.Rect, a.editorArea) {
					continue
				}
				switch p.Kind {
				case paneEditor:
					if !zenEditor && p.TabBarRect.H > 0 {
						a.drawPaneTabs(p)
					}
					if p.HeaderRect.H > 0 {
						a.drawPaneBreadcrumbsFor(p)
					}
					a.drawEditorPane(p)
				case paneTerminal, paneProblems:
					a.drawPanelPane(p)
				}
			}
		} else if a.reviewingAgent() {
			if a.editorArea.H > 0 {
				a.drawAgentReview()
			}
			for _, p := range a.visiblePanes() {
				if rectsOverlap(p.Rect, a.editorArea) {
					continue
				}
				switch p.Kind {
				case paneEditor:
					if !zenEditor && p.TabBarRect.H > 0 {
						a.drawPaneTabs(p)
					}
					if p.HeaderRect.H > 0 {
						a.drawPaneBreadcrumbsFor(p)
					}
					a.drawEditorPane(p)
				case paneTerminal, paneProblems:
					a.drawPanelPane(p)
				}
			}
		} else {
			for _, p := range a.visiblePanes() {
				switch p.Kind {
				case paneEditor:
					if !zenEditor && p.TabBarRect.H > 0 {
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
				case paneTerminal, paneProblems:
					a.drawPanelPane(p)
				}
			}
		}
		a.drawPaneDividers()
		a.drawACPPanel()
	}
	a.drawCopyModeBoundary()
	a.drawTabDrop()
	if !zenEditor {
		hint := "F1 Commands   Ctrl+P Files   Ctrl+S Save   Ctrl+Q Quit"
		if a.focus == "editor" && !a.comparing() && a.editorFind != nil && a.editorFind.FocusedField != findFieldNone {
			if a.editorFind.ReplaceMode {
				hint = "Replace · Enter Replace · Alt+A All · Alt+Enter Multi-cursor · Alt+C/W/R/L Options · Tab Field · Esc Close"
			} else {
				hint = "Find · Enter/⇧Enter Next/Prev · Alt+Enter Multi-cursor · Alt+C/W/R/L Options · Ctrl+H Replace · Esc Close"
			}
		} else if a.focus == "editor" && !a.comparing() && a.isActivePreview() && !a.readOnly {
			hint = "Read-only preview · click file or tab again to edit · Ctrl+C Copy · Ctrl+F Find"
		}
		switch a.focus {
		case "plugins":
			hint = "Enter Actions · x/1-9 Run · e Enable/Disable · c Config · s Store · i Local · / Filter · Esc Editor"
		case "pluginFilter":
			hint = "Type to filter plugins · Enter List · Ctrl+U Clear · Esc Clear filter"
		case "git":
			hint = "Enter Diff/Fold · ←/→ Fold · s Stage · u Unstage · c Message · b Branches · / Filter"
		case "gitMessage":
			hint = "Enter Commit staged · Ctrl+J New line · Tab Filter · Ctrl+U Clear · Esc File list"
		case "gitFilter":
			hint = "Type to filter changes · Enter File list · Esc Clear filter"
		case "terminal":
			shortcutsDisabled := a.activeTerminalShortcutsDisabled()
			selectMode := a.activeTerminalSelectMode()
			switch {
			case a.termFind != nil:
				hint = "Terminal Find · Enter/⇧Enter Next/Prev · Alt+C Case · Esc Close"
			case selectMode && a.terminalActive != nil && a.terminalActive.selection.Active:
				hint = "Select Mode · Enter / y / Right-click / Copy to copy · Drag / Arrows adjust · Esc exit"
			case selectMode:
				hint = "Select Mode · Drag / 2x / 3x or Arrows+Space/v select · y/Enter copy line · Ctrl+A all · Esc exit"
			case a.termExited:
				codeInfo := ""
				if a.terminalActive != nil && a.terminalActive.exitCode != 0 {
					codeInfo = fmt.Sprintf(" (code %d)", a.terminalActive.exitCode)
				}
				hint = fmt.Sprintf("Shell exited%s · Enter/R Restart · Kill Close · Drag Select", codeInfo)
			case a.terminalActive != nil && a.terminalActive.selection.Active:
				if shortcutsDisabled {
					hint = "Terminal selection · Right-click or Copy button · Click Clear"
				} else {
					hint = "Terminal selection · Ctrl+Shift+C / Right-click Copy · Click Clear"
				}
			case a.termOffset > 0 && a.term != nil:
				if shortcutsDisabled {
					hint = fmt.Sprintf("Scrollback ↑ %d/%d · Wheel/Scrollbar Scroll · Click End for Bottom", a.termOffset, terminalScrollbackLen(a.term))
				} else {
					hint = fmt.Sprintf("Scrollback ↑ %d/%d · Shift+PgUp/PgDn Scroll · Shift+End Bottom · Find Output", a.termOffset, terminalScrollbackLen(a.term))
				}
			case shortcutsDisabled:
				hint = "Terminal (SunBook shortcuts disabled) · All keys sent to shell · Click Keys Off to re-enable"
			case a.term != nil && a.term.MouseReporting:
				hint = "Terminal (app mouse) · Click Select or Ctrl+Shift+C to select & copy · F4 Editor · Ctrl+J Panel"
			default:
				hint = "Terminal · F4 Editor · Ctrl+J Panel · Shift+PgUp/PgDn Scroll · Ctrl+Shift+C/V Copy/Paste · Alt+Click Path"
			}
		}
		if a.comparing() && (a.focus == "diff" || a.focus == "editor") {
			hint = "Diff · ↑/↓ Scroll · n/p Change · s Stage/Unstage hunk · r Discard hunk · o Open · Esc Close"
		}
		if a.focus == "markdown" {
			if p := a.pluginPreview(); p != nil && p.StaticBuffer != nil {
				hint = "Explanation · a Refresh · v Source/Read · c Copy · g Config · Tab Editor · Esc Close"
			} else {
				hint = "Live preview · a Format · s Sync · v Source/Read · c Copy · Tab Editor · Esc Close"
			}
		}
		if a.focus == "gitLog" {
			hint = "Git log · ↑/↓ Select · Enter Commit · Tab Changes · Esc Editor"
		}
		if a.focus == "acpInput" {
			if a.inADEMode() {
				hint = "ADE Agent · Enter Send · Alt+1..6 Lanes · Alt+Shift+S Layout · Ctrl+K 1-4 Stage · Alt+Shift+A IDE"
			} else {
				hint = "Agent · Enter Send · Ctrl+J Newline · ↑/↓ History · @ Files/Skills/MCP · / Cmds · Tab Scroll · Esc Editor/Cancel"
			}
		}
		if a.focus == "acp" {
			hint = "Agent Transcript · ↑/↓ Scroll · Tab Cards · Enter Fold/Jump · t Thoughts · o Output · c Copy · h History · d Review · i Input"
		}
		if a.focus == "adeOverview" {
			hint = "ADE Overview · ↑/↓ Scroll · r Review · c Code · t Terminal · F6 Next Panel · Esc Agent Input"
		}
		if a.focus == "adeSessions" {
			hint = "Sessions & Lanes · Enter Switch/Resume · s Split · o New Lane · x Close · f Fork · F2/r Rename · d Delete · h Preview · / Filter"
		}
		if a.focus == "adeSessionsFilter" {
			hint = "Sessions Filter · Type to filter lanes & history · Enter/↓ List · Ctrl+U Clear · Esc Clear/Back"
		}
		if a.reviewingAgent() && (a.focus == "agentReview" || a.focus == "editor") {
			hint = "Agent Review · n/p Next/Prev Hunk · ]/[ File · y Accept · r Reject · i Edit In-Place · v Unified/Split · Esc Close"
		}
		if a.reviewingAgent() && a.focus == "agentReviewEdit" {
			hint = "Agent Review (In-Place Edit) · Type to edit live buffer · Ctrl+Z Undo · Ctrl+S Save · Esc Return to Review"
		}
		if a.focus == "settings" {
			hint = "Settings · ↑/↓ Select · Space/←/→ Change · Enter Open/Toggle · Tab/1-6 Category · / Search · m Modified · r Reset · e JSON · f Expand · Esc Close"
		}
		if a.focus == "settingsSearch" {
			hint = "Settings Search · Type to filter all categories · Enter/↓ Results · Ctrl+U Clear · Esc Done"
		}
		if a.copyMode {
			hint = "Copy Mode · Drag / 2x / 3x inside content boxes to select & copy · Ctrl+C / Right-click / Enter re-copy · " + a.copyModeToggleHint() + " / Esc exit"
		}
		if a.hoverHint != "" {
			hint = a.hoverHint
		}
		style := a.muted
		if a.message != "" && time.Now().Before(a.messageUntil) {
			hint = a.message
			style = a.accent
		}
		a.fill(rect{0, h - 2, w, 1}, a.base)
		a.put(1, h-2, w-2, hint, style)
	}
	a.drawStatus(w, h-1)
	if a.focus != "terminal" || a.modal != nil || a.terminalMenu != nil || a.pluginPopover != nil || a.termFind != nil || (a.termExited && !a.activeTerminalSelectMode()) || (a.termOffset > 0 && !a.activeTerminalSelectMode()) {
		a.setCursorStyle(tcell.CursorStyleSteadyBar)
	}
	a.overlays.Render(a)
	a.flushScreen()
}

type explorerHeaderAction struct {
	id, label, hint string
}

type placedExplorerHeaderAction struct {
	x     int
	w     int
	label string
	act   explorerHeaderAction
}

func (a *App) placeExplorerHeaderActions(r rect) []placedExplorerHeaderAction {
	leftActions := []explorerHeaderAction{
		{"file.new", "New", "New file in selected folder (Ctrl+N)"},
		{"file.newFolder", "New Folder", "New folder in selected folder (Ctrl+Shift+N)"},
	}
	rightActions := []explorerHeaderAction{
		{"explorer.delete", "Delete", "Delete selected file (Delete in Explorer)"},
		{"explorer.refresh", "Refresh", "Refresh Explorer"},
	}
	measure := func(actions []explorerHeaderAction) []placedExplorerHeaderAction {
		out := make([]placedExplorerHeaderAction, len(actions))
		for i, act := range actions {
			lbl := a.actionLabel(act.id, act.label, true)
			out[i] = placedExplorerHeaderAction{
				w:     text.Width(lbl, 4) + 2,
				label: lbl,
				act:   act,
			}
		}
		return out
	}
	left := measure(leftActions)
	right := measure(rightActions)
	groupWidth := func(items []placedExplorerHeaderAction, gap int) int {
		total := 0
		for i, it := range items {
			if i > 0 {
				total += gap
			}
			total += it.w
		}
		return total
	}
	placeSplit := func(start, end, gap, minBetween int) ([]placedExplorerHeaderAction, bool) {
		lw := groupWidth(left, gap)
		rw := groupWidth(right, gap)
		if start+lw+minBetween+rw > end {
			return nil, false
		}
		placed := make([]placedExplorerHeaderAction, 0, len(left)+len(right))
		x := start
		for i, it := range left {
			if i > 0 {
				x += gap
			}
			it.x = x
			placed = append(placed, it)
			x += it.w
		}
		x = end - rw
		for i, it := range right {
			if i > 0 {
				x += gap
			}
			it.x = x
			placed = append(placed, it)
			x += it.w
		}
		return placed, true
	}

	// With no EXPLORER title, group creation buttons on the left and delete /
	// refresh on the right so all 4 actions stay balanced and visible with
	// 1-cell gaps at every supported sidebar width (layout minimum is 20 cols).
	if placed, ok := placeSplit(r.X+2, r.X+r.W-1, 1, 1); ok {
		return placed
	}
	if placed, ok := placeSplit(r.X+1, r.X+r.W, 1, 1); ok {
		return placed
	}
	return nil
}

func (a *App) drawTree() {
	r := a.sideRect
	a.fill(r, a.chrome)
	placed := a.placeExplorerHeaderActions(r)
	a.drawSidebarHeader("", 0)
	for _, p := range placed {
		a.drawButton(p.x, r.Y, p.label, p.act.id, p.act.hint, false)
	}
	rootStyle := a.sidebarBand(r.Y + 1)
	if a.treePath == a.root {
		rootStyle = a.drawFileSelection(rect{r.X, r.Y + 1, r.W, 1}, a.focus == "tree")
	}
	countX := a.sidebarCount(r.X+r.W-1, r.Y+1, fmt.Sprint(len(a.tree)), rootStyle)
	rootNameX := r.X + 1
	if countX-rootNameX >= 6 {
		rootNameX += a.drawFileIcon(rootNameX, r.Y+1, countX-rootNameX-1, a.root, true, true, rootStyle)
	}
	a.put(rootNameX, r.Y+1, max(0, countX-rootNameX-1), fitLabel(a.pathBase(a.root), max(0, countX-rootNameX-1)), styleChromeHeading(rootStyle, a.fontDisplay()))
	a.treeFilterRect = rect{r.X + 1, r.Y + 2, max(1, r.W-6), 1}
	field := a.treeFilterRect
	a.treeQueryOffset = a.drawSidebarInput(field, a.treeQuery, a.treeQueryCursor, "Filter files (/)", "filter")
	if a.treeQuery != "" {
		a.drawButton(r.X+r.W-4, field.Y, a.actionLabel("explorer.clearFilter", "Clear", true), "explorer.clearFilter", "Clear Explorer filter (Esc)", false)
	}
	available := max(1, r.H-3)
	if a.focus == "tree" {
		if a.treeSelected < a.treeTop {
			a.treeTop = a.treeSelected
		}
		if a.treeSelected >= a.treeTop+available {
			a.treeTop = a.treeSelected - available + 1
		}
	}
	a.treeTop = max(0, min(a.treeTop, max(0, len(a.tree)-1)))
	if len(a.tree) == 0 && a.treeQuery != "" {
		label := "No matching files"
		if a.treeIndexLoading {
			label = "Searching files…"
		}
		a.put(r.X+1, r.Y+3, r.W-2, label, a.muted)
	}
	gitBadges := a.explorerGitBadges()
	for i := 0; i < available && i+a.treeTop < len(a.tree); i++ {
		idx := i + a.treeTop
		e := a.tree[idx]
		prefix := "  "
		if e.Dir {
			prefix = "▸ "
			if a.expanded[e.Path] {
				prefix = "▾ "
			}
		}
		style := a.chrome
		quiet := isQuietExplorerEntry(e.Name, e.Dir)
		if e.Dir {
			if quiet {
				style = style.Foreground(a.colors.muted)
			} else {
				style = style.Foreground(a.colors.folder).Bold(true)
			}
		} else if quiet {
			style = style.Foreground(a.colors.muted)
		}
		if idx == a.treeSelected {
			style = a.drawFileSelection(rect{r.X, r.Y + 3 + i, r.W, 1}, a.focus == "tree" || a.focus == "filter")
		}
		for depth := 0; depth < e.Depth; depth++ {
			gx := r.X + 1 + depth*2
			if gx < r.X+r.W-1 {
				a.put(gx, r.Y+3+i, 1, indentGuideGlyph, style.Foreground(a.colors.border))
			}
		}
		x := r.X + 1 + e.Depth*2
		end := r.X + r.W - 1
		a.put(x, r.Y+3+i, max(0, min(2, end-x)), prefix, style.Foreground(a.colors.muted))
		x += 2
		x += a.drawFileIcon(x, r.Y+3+i, end-x, e.Path, e.Dir, a.expanded[e.Path], style)
		rowStyle, nameEnd := style, end
		if badge, ok := a.explorerGitBadgeFor(e, gitBadges); ok {
			rowStyle, nameEnd = a.drawExplorerGitBadge(x, r.Y+3+i, end, e, style, badge)
		}
		a.put(x, r.Y+3+i, max(0, nameEnd-x), fitLabel(e.Name, max(0, nameEnd-x)), rowStyle)
	}
	a.sidebarScroll(rect{r.X, r.Y + 3, r.W, max(0, r.H-3)}, a.treeTop, len(a.tree))
}
func (a *App) drawEditor(group int) {
	eds := a.editorPanes()
	if group >= 0 && group < len(eds) {
		a.drawEditorPane(eds[group])
	}
}

func (a *App) syncEditorRenderMirror(p *pane) {
	if p == nil || p.Kind != paneEditor {
		return
	}
	if g := a.legacyGroupIndex(p); g >= 0 && g < 2 {
		a.editorRows[g] = p.EditorRows
		a.ghostVirtual[g] = p.GhostVirtual
	}
}

func (a *App) docTabSize(d *editor.Document) int {
	if d != nil && d.Settings.TabSize > 0 {
		return d.Settings.TabSize
	}
	if a.cfg.TabSize <= 0 {
		return 4
	}
	return a.cfg.TabSize
}

func (a *App) docIndentSize(d *editor.Document) int {
	if d != nil && d.Settings.IndentSize > 0 {
		return d.Settings.IndentSize
	}
	return a.docTabSize(d)
}

func (a *App) docInsertSpaces(d *editor.Document) bool {
	if d != nil && d.Settings.FromEditorConfig {
		return d.Settings.InsertSpaces
	}
	return a.cfg.InsertSpaces
}

func (a *App) displayConfigForPane(p *pane, v *editor.View) editor.DisplayConfig {
	wrapWidth := 80
	if p != nil && v != nil && p.BodyRect.W > 0 {
		sbW := a.editorScrollbarWidthForPane(p)
		gutter := a.gutter(v)
		wrapWidth = max(1, p.BodyRect.W-sbW-gutter)
	}
	var folds *editor.FoldSet
	var doc *editor.Document
	if v != nil {
		folds = &v.Folds
		doc = v.Doc
	}
	return editor.DisplayConfig{
		WrapWidth: wrapWidth,
		TabSize:   a.docTabSize(doc),
		Wrap:      a.cfg.WordWrap == "on",
		Folds:     folds,
		Inlays:    a.inlayProviderForDoc(doc),
	}
}

func (a *App) drawEditorPane(p *pane) {
	if p == nil || p.Kind != paneEditor {
		return
	}
	v := p.activeView()
	r := p.BodyRect
	if v == nil || r.W <= 0 || r.H <= 0 {
		p.EditorRows = nil
		p.StickyLines = nil
		a.syncEditorRenderMirror(p)
		return
	}
	isActivePane := p.ID == a.activeEditorID
	multiEditor := len(a.editorPanes()) > 1
	b := v.Doc.Buffer
	sbW := a.editorScrollbarWidthForPane(p)
	textRight := r.X + r.W - sbW
	gutter := a.gutter(v)
	tabSize := a.docTabSize(v.Doc)
	wrap := a.cfg.WordWrap == "on"
	wrapWidth := max(1, textRight-r.X-gutter)
	left := v.Left
	if wrap {
		left = 0
	}

	head := v.Head()
	current, currentColByte := b.Position(head)
	var ghostSpec *editor.GhostBlockSpec
	if ghostLines, hasGhost := a.activeGhostLinesForPane(p); hasGhost {
		ghostSpec = &editor.GhostBlockSpec{
			Row:       current,
			ByteInRow: currentColByte,
			Lines:     ghostLines,
		}
	}

	dispCfg := editor.DisplayConfig{
		WrapWidth: wrapWidth,
		TabSize:   tabSize,
		Wrap:      wrap,
		Folds:     &v.Folds,
		Inlays:    a.inlayProviderForDoc(v.Doc),
	}
	rows := editor.BuildVisibleRowsInto(p.EditorRows[:0], editor.ViewportRequest{
		Buffer:     b,
		TopLogical: v.Top,
		TopSubRow:  v.TopSubRow,
		Height:     r.H,
		Config:     dispCfg,
		Ghost:      ghostSpec,
	})
	p.EditorRows = rows
	p.GhostVirtual = ghostVirtualSpan{}

	hl := a.highlight[v.Doc]
	if hl.Version != b.Version {
		hl.Spans = nil
	}
	diags := a.cachedDiagnostics(v.Doc)
	gutterDiff := a.editorGitGutter(v.Doc)
	edFind := a.editorFindForDoc(v.Doc)
	snipActive, snipInactive := a.snippetSpansForDoc(v.Doc)
	docHL := a.activeDocHighlightSpans(v.Doc)
	var findScopes []text.Mark
	if edFind != nil && edFind.InSelection && b.Marks().HasMarks() {
		findScopes = b.Marks().All(editorFindScopeNamespace)
	}
	blameText := ""
	if isActivePane {
		blameText = a.editorInlineBlameText(v.Doc, current, gutterDiff)
	}
	// The bracket search is limited to 10000 steps, so a window that wide
	// on each side gives the same answer without copying the document.
	windowStart := max(0, head-10001)
	matchA, matchB := matchingBrackets(b.Slice(windowStart, head+10001), head-windowStart)
	if matchA >= 0 {
		matchA, matchB = matchA+windowStart, matchB+windowStart
	}

	var visible, rowSelections []text.Selection
	if len(rows) > 0 {
		first := b.LineStart(rows[0].LogicalRow)
		last := b.LineEnd(rows[len(rows)-1].LogicalRow)
		segs := displayRowsLineSegments(rows)
		a.onEditorViewportRendered(p, v, segs, r.H, wrap, wrapWidth)
		for _, sel := range v.Selections {
			if lo, hi := sel.Range(); hi >= first && lo <= last {
				visible = append(visible, sel)
			}
		}
	}

	rc := a.renderCache()
	scope := a.activeIndentScopeForPaneWithCache(rc, p, isActivePane, multiEditor)
	cursorX, cursorY := -1, -1
	for dy := 0; dy < r.H; dy++ {
		y := r.Y + dy
		if dy >= len(rows) {
			a.put(r.X, y, gutter, "  ·", a.base.Foreground(a.colors.border))
			continue
		}
		dr := rows[dy]
		if dr.Kind == editor.DisplayRowVirtualBlock {
			if !p.GhostVirtual.Active {
				p.GhostVirtual.Active = true
			}
			if p.GhostVirtual.Count == 0 {
				p.GhostVirtual.StartDY = dy
			}
			p.GhostVirtual.Count++
			p.GhostVirtual.CursorOffset = dr.BlockAnchorOff
			a.put(r.X+gutter-1, y, 1, "┆", a.base.Foreground(a.colors.border))
			ghostStyle := a.inlineGhostStyle(a.base)
			col := a.drawVirtualTextRun(r, y, gutter, 0, left, textRight, tabSize, dr.BlockText, ghostStyle)
			if dr.BlockTail != "" {
				p.GhostVirtual.LastVirtualDY = dy
				p.GhostVirtual.LastRowEndOffset = dr.BlockTailOffset + len(dr.BlockTail)
				a.drawVirtualTextRun(r, y, gutter, col, left, textRight, tabSize, dr.BlockTail, a.base)
			} else if dr.BlockTruncated > 0 {
				rem := fmt.Sprintf(" … (+%d lines)", dr.BlockTruncated)
				rx := r.X + gutter + col - left
				if rx >= r.X+gutter && rx < textRight {
					a.put(rx, y, textRight-rx, fitLabel(rem, textRight-rx), a.base.Foreground(a.colors.muted).Dim(true))
				}
			}
			continue
		}

		row := dr.LogicalRow
		lineStyle := a.base
		if isActivePane && row == current {
			lineStyle = lineStyle.Background(a.colors.line)
			a.fill(rect{r.X, y, r.W, 1}, lineStyle)
		}
		rowDiagnostics := diags.row(row)
		if !dr.Continuation {
			numberStyle := a.lineNumberStyleForPane(isActivePane, multiEditor, row == current, lineStyle)
			a.put(r.X, y, gutter-1, lineNumber(row+1, gutter-2), numberStyle)
			if rowDiagnostics.marker {
				glyph, color := a.diagnosticMarker(rowDiagnostics.markerSeverity)
				a.put(r.X+gutter-1, y, 1, glyph, lineStyle.Foreground(color))
			} else if dr.FoldedLines > 0 {
				a.put(r.X+gutter-1, y, 1, "▸", lineStyle.Foreground(a.accent.GetForeground()))
			} else {
				a.drawGitGutterMarker(r.X+gutter-1, y, row, lineStyle, gutterDiff)
			}
		} else {
			contX := r.X + max(0, gutter-3)
			contStyle := lineStyle.Foreground(a.colors.border)
			if multiEditor && !isActivePane {
				contStyle = a.lineNumberStyleForPane(isActivePane, multiEditor, false, lineStyle)
			} else if row == current && isActivePane {
				contStyle = lineStyle.Foreground(a.colors.muted)
			} else if a.usesTerminalPalette() {
				contStyle = lineStyle.Foreground(a.colors.border).Dim(true)
			}
			a.put(contX, y, 1, "↪", contStyle)
			a.drawGitGutterContinuation(r.X+gutter-1, y, row, lineStyle, gutterDiff)
		}

		line := b.Line(row)
		lineOffset := b.LineStart(row)
		lineEnd := b.LineEnd(row)
		segOffset := lineOffset + dr.StartByte
		segEndOffset := lineOffset + dr.EndByte

		rowSelections = rowSelections[:0]
		for _, sel := range visible {
			if lo, hi := sel.Range(); hi >= segOffset && lo <= segEndOffset {
				rowSelections = append(rowSelections, sel)
			}
		}

		hasNextBufCont := dy+1 < len(rows) && rows[dy+1].Kind == editor.DisplayRowBuffer && rows[dy+1].LogicalRow == row && rows[dy+1].Continuation
		inCursorSeg := row == current && currentColByte >= dr.StartByte && (currentColByte < dr.EndByte || (!hasNextBufCont && currentColByte <= dr.EndByte))
		rowHasGhost := dr.HasInlineGhost()
		if rowHasGhost {
			p.GhostVirtual.Active = true
			p.GhostVirtual.CursorDY = dy
			p.GhostVirtual.CursorOffset = head
			p.GhostVirtual.CursorRowEndOffset = segEndOffset
		}

		col := 0
		inLeadingWS := !dr.Continuation && dr.StartByte == 0
		inlayIdx := 0
		hasInlays := len(dr.Inlays) > 0
		it := newGraphemeIter(rc, b, row, line, dr.StartByte, dr.EndByte)
		spanIdx := sort.Search(len(hl.Spans), func(i int) bool { return hl.Spans[i].End > segOffset })
		findIdx := 0
		if edFind != nil && len(edFind.Matches) > 0 {
			findIdx = sort.Search(len(edFind.Matches), func(i int) bool {
				m := edFind.Matches[i]
				return m.End > segOffset || (m.Start == m.End && m.Start >= segOffset)
			})
		}
		scopeIdx := 0
		if len(findScopes) > 0 {
			scopeIdx = sort.Search(len(findScopes), func(i int) bool { return findScopes[i].End > segOffset })
		}
		snipActIdx := 0
		if len(snipActive) > 0 {
			snipActIdx = sort.Search(len(snipActive), func(i int) bool { return snipActive[i].End > segOffset })
		}
		snipInactIdx := 0
		if len(snipInactive) > 0 {
			snipInactIdx = sort.Search(len(snipInactive), func(i int) bool { return snipInactive[i].End > segOffset })
		}
		docHLIdx := 0
		if len(docHL) > 0 {
			docHLIdx = sort.Search(len(docHL), func(i int) bool { return docHL[i].End > segOffset })
		}

		for it.next() {
			lo, hi := it.lo, it.hi
			pos := lineOffset + lo
			if hasInlays {
				// Draw inlay hints strictly before this character, plus non-EOL inlay hints at lo.
				for inlayIdx < len(dr.Inlays) {
					iv := dr.Inlays[inlayIdx]
					if iv.ByteOffset > lo {
						break
					}
					if iv.ByteOffset == lo && (iv.Kind != editor.InlineVirtualInlayHint || lo >= len(line)) {
						break
					}
					col = a.drawInlineVirtualItem(r, y, gutter, col, left, textRight, tabSize, iv, lineStyle)
					inlayIdx++
				}
				if inCursorSeg && cursorX < 0 && lo == currentColByte {
					cursorX = r.X + gutter + col - left
					cursorY = y
				}
				// Draw remaining inline virtual items at lo (e.g. inline ghost text after cursor).
				for inlayIdx < len(dr.Inlays) && dr.Inlays[inlayIdx].ByteOffset <= lo {
					col = a.drawInlineVirtualItem(r, y, gutter, col, left, textRight, tabSize, dr.Inlays[inlayIdx], lineStyle)
					inlayIdx++
				}
			}

			str := line[lo:hi]
			gw := it.width
			tab := it.isTab
			if tab {
				gw = tabSize - col%tabSize
			}
			if str != " " && str != "\t" {
				inLeadingWS = false
			}
			screenX := r.X + gutter + col - left
			style := lineStyle
			for spanIdx < len(hl.Spans) && hl.Spans[spanIdx].End <= pos {
				spanIdx++
			}
			if spanIdx < len(hl.Spans) && hl.Spans[spanIdx].Start <= pos {
				style = hl.Spans[spanIdx].Style
				if row == current && isActivePane {
					style = style.Background(a.colors.line)
				}
			}
			if len(findScopes) > 0 && editorFindScopeAt(findScopes, pos, &scopeIdx) && !a.usesTerminalPalette() {
				style = style.Background(mix(style.GetBackground(), a.colors.info, 8))
			}
			if len(docHL) > 0 {
				if kind := docHighlightKindAt(docHL, pos, lineOffset+hi, &docHLIdx); kind > 0 {
					style = a.applyDocHighlightStyle(style, kind)
				}
			}
			if edFind != nil {
				if matched, active := editorFindMatchAt(edFind, pos, lineOffset+hi, &findIdx); matched {
					style = a.applyFindMatchStyle(style, active, edFind.ReplaceMode && edFind.RegexErr == "")
				}
			}
			if len(snipActive) > 0 && snippetSpanAt(snipActive, pos, lineOffset+hi, &snipActIdx) {
				style = a.applySnippetStopStyle(style, true)
			} else if len(snipInactive) > 0 && snippetSpanAt(snipInactive, pos, lineOffset+hi, &snipInactIdx) {
				style = a.applySnippetStopStyle(style, false)
			}
			if sev := rowDiagnostics.severityAt(pos); sev > 0 {
				style = style.Underline(tcell.UnderlineStyleCurly, a.diagnosticColor(sev))
			}
			if pos == matchA || pos == matchB {
				style = style.Background(a.colors.selection).Bold(true)
			}
			for _, sel := range rowSelections {
				loSel, z := sel.Range()
				if pos < z && lineOffset+hi > loSel {
					style = style.Background(a.colors.selection)
				}
				if sel.Head == pos && (!isActivePane || a.focus != "editor" || sel.Head != head) {
					style = style.Reverse(true)
				}
			}
			if tab {
				for dx := 0; dx < gw; dx++ {
					xx := screenX + dx
					if xx >= r.X+gutter && xx < textRight {
						ch := " "
						cellStyle := style
						if inLeadingWS && (col+dx)%tabSize == 0 {
							ch = indentGuideGlyph
							cellStyle = a.indentGuideStyle(style, scope.activeAt(row, col+dx))
						}
						if !it.useRaw {
							a.putGrapheme(xx, y, ch, cellStyle)
						} else {
							a.put(xx, y, 1, ch, cellStyle)
						}
					}
				}
			} else if screenX >= r.X+gutter && screenX+gw <= textRight {
				ch := str
				cellStyle := style
				if inLeadingWS && str == " " && col%tabSize == 0 {
					ch = indentGuideGlyph
					cellStyle = a.indentGuideStyle(style, scope.activeAt(row, col))
				} else if !it.useRaw && it.hasCtrl {
					ch = " "
				}
				if !it.useRaw {
					a.putGrapheme(screenX, y, ch, cellStyle)
				} else {
					a.put(screenX, y, gw, ch, cellStyle)
				}
			}
			col += gw
			if screenX >= textRight {
				break
			}
		}

		if inCursorSeg && cursorX < 0 {
			if !hasInlays {
				var relCol int
				if dr.StartByte == 0 && dr.EndByte == len(line) {
					relCol = rc.lineColumn(b, row, line, currentColByte, tabSize)
				} else {
					relCol = rc.segmentColumn(b, row, line, dr.StartByte, dr.EndByte, currentColByte-dr.StartByte, tabSize)
				}
				cursorX = r.X + gutter + relCol - left
			} else if currentColByte == dr.EndByte {
				cursorX = r.X + gutter + col - left
			} else {
				cursorX = r.X + gutter + editor.VisualColForOffset(line, dr, currentColByte, tabSize) - left
			}
			cursorY = y
		}

		if hasInlays {
			for inlayIdx < len(dr.Inlays) {
				col = a.drawInlineVirtualItem(r, y, gutter, col, left, textRight, tabSize, dr.Inlays[inlayIdx], lineStyle)
				inlayIdx++
			}
		}

		if inLeadingWS && !dr.GhostSplit && dr.EndByte == len(line) && !rowHasGhost {
			a.drawBlankIndentGuidesWithCacheTab(rc, b, row, y, r.X, gutter, left, textRight, col, tabSize, lineStyle, scope)
		}

		if dr.FoldedLines > 0 {
			badge := fmt.Sprintf(" … (%d lines) ", dr.FoldedLines)
			bx := r.X + gutter + col - left
			if col > 0 {
				bx++
			}
			if bx >= r.X+gutter && bx < textRight {
				pillStyle := a.base.Background(a.colors.raised).Foreground(a.colors.muted)
				if a.usesTerminalPalette() {
					pillStyle = a.muted.Reverse(true)
				}
				label := fitLabel(badge, textRight-bx)
				a.put(bx, y, text.Width(label, 4), label, pillStyle)
			}
		}

		if !dr.GhostSplit && dr.EndByte == len(line) {
			for _, sel := range rowSelections {
				loSel, z := sel.Range()
				if loSel <= lineEnd && z > lineEnd {
					xx := r.X + gutter + col - left
					if xx >= r.X+gutter && xx < textRight {
						a.put(xx, y, 1, " ", a.selected)
					}
				}
				if sel.Head == lineEnd && (len(v.Selections) > 1 || !isActivePane) {
					xx := r.X + gutter + col - left
					if xx >= r.X+gutter && xx < textRight {
						a.put(xx, y, 1, " ", a.base.Reverse(true))
					}
				}
			}
			if isActivePane && row == current && dr.FoldedLines == 0 && !rowHasGhost {
				if !a.drawInlineDiagnostic(r, y, gutter, col, left, textRight, lineStyle, diags, row) && blameText != "" {
					a.drawInlineBlame(r.X+gutter, r.X+gutter+col-left, textRight, y, lineStyle, blameText)
				}
			}
		}
	}

	stickyScopes := a.computeStickyScopes(v, r.H, rows)
	a.drawStickyScroll(p, v, r, gutter, tabSize, left, textRight, stickyScopes)

	if sbW > 0 {
		a.drawEditorScrollbarWithOverview(r, v, max(0, a.legacyGroupIndex(p)), p.ID, diags, gutterDiff, edFind)
	}
	a.syncEditorRenderMirror(p)
	findFocused := a.editorFind != nil && a.editorFind.FocusedField != findFieldNone
	stickyH := len(p.StickyLines)
	if isActivePane && a.focus == "editor" && a.modal == nil && !findFocused && cursorX >= r.X+gutter && cursorX < textRight && cursorY >= r.Y+stickyH && cursorY < r.Y+r.H {
		a.screen.ShowCursor(cursorX, cursorY)
	}
}

func (a *App) drawInlineVirtualItem(r rect, y, gutter, col, left, textRight, tabSize int, iv editor.InlineVirtual, lineStyle tcell.Style) int {
	if iv.Kind == editor.InlineVirtualGhost {
		return a.drawVirtualTextRun(r, y, gutter, col, left, textRight, tabSize, iv.Text, a.inlineGhostStyle(lineStyle))
	}
	if iv.Kind == editor.InlineVirtualReplacePreview {
		return a.drawVirtualTextRun(r, y, gutter, col, left, textRight, tabSize, iv.Text, a.replacePreviewStyle(lineStyle))
	}
	if iv.PaddingLeft {
		xx := r.X + gutter + col - left
		if xx >= r.X+gutter && xx < textRight {
			a.put(xx, y, 1, " ", lineStyle)
		}
		col++
	}
	col = a.drawVirtualTextRun(r, y, gutter, col, left, textRight, tabSize, iv.Text, a.inlayHintStyle(lineStyle, iv.HintKind))
	if iv.PaddingRight {
		xx := r.X + gutter + col - left
		if xx >= r.X+gutter && xx < textRight {
			a.put(xx, y, 1, " ", lineStyle)
		}
		col++
	}
	return col
}

func (a *App) drawVirtualTextRun(r rect, y, gutter, col, left, textRight, tabSize int, s string, style tcell.Style) int {
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		str := g.Str()
		gw := max(1, g.Width())
		if str == "\t" {
			gw = tabSize - col%tabSize
			for dx := 0; dx < gw; dx++ {
				xx := r.X + gutter + col - left + dx
				if xx >= r.X+gutter && xx < textRight {
					a.put(xx, y, 1, " ", style)
				}
			}
		} else {
			xx := r.X + gutter + col - left
			if xx >= r.X+gutter && xx+gw <= textRight {
				a.put(xx, y, gw, str, style)
			}
		}
		col += gw
		if r.X+gutter+col-left >= textRight {
			break
		}
	}
	return col
}

func (a *App) inlayHintStyle(lineStyle tcell.Style, hintKind int) tcell.Style {
	if a.usesTerminalPalette() {
		return lineStyle.Foreground(a.colors.muted).Dim(true)
	}
	fg := a.colors.muted
	if hintKind == 1 { // Type hint
		fg = mix(a.colors.muted, a.colors.info, 45)
	}
	bg := mix(lineStyle.GetBackground(), a.colors.raised, 55)
	st := lineStyle.Foreground(fg).Background(bg)
	font := a.fontDisplay()
	if font.AllowItalic && font.InlineMetaItalic {
		st = st.Italic(true)
	}
	return st
}

func (a *App) applyFindMatchStyle(style tcell.Style, active, replacing bool) tcell.Style {
	if a.usesTerminalPalette() {
		if active {
			st := style.Foreground(a.colors.warning).Bold(true).Reverse(true)
			if replacing {
				st = st.StrikeThrough(true)
			}
			return st
		}
		return style.Underline(tcell.UnderlineStyleDotted, a.colors.warning)
	}
	bg := style.GetBackground()
	if active {
		tint := a.colors.warning
		if replacing {
			tint = a.colors.danger
			style = style.StrikeThrough(true)
		}
		return style.Background(mix(bg, tint, 36)).Bold(true)
	}
	return style.Background(mix(bg, a.colors.warning, 20))
}

func (a *App) replacePreviewStyle(lineStyle tcell.Style) tcell.Style {
	if a.usesTerminalPalette() {
		return lineStyle.Foreground(a.colors.success).Bold(true).Underline(true)
	}
	bg := mix(lineStyle.GetBackground(), a.colors.success, 20)
	return lineStyle.Foreground(a.colors.success).Background(bg).Bold(true)
}

// inlayProviderForDoc returns an editor.InlayProvider backed by Buffer.Marks("lsp.inlay")
// plus any active inline Find/Replace preview on d.
// Returns nil when neither is present so DisplayMap takes the fast path.
func (a *App) inlayProviderForDoc(d *editor.Document) editor.InlayProvider {
	if d == nil || d.Buffer == nil {
		return nil
	}
	hasHints := false
	marks := d.Buffer.Marks()
	if a.inlayHintsEnabled() && marks.HasMarks() && len(marks.All("lsp.inlay")) > 0 {
		hasHints = true
	}
	hasReplacePreview := a.editorFind != nil && a.editorFind.Doc == d && a.editorFind.ReplaceMode && a.editorFind.resultsFresh(d.Buffer) && a.editorFind.hasActiveMatch() && a.editorFind.RegexErr == ""
	if !hasHints && !hasReplacePreview {
		return nil
	}
	b := d.Buffer
	return func(row int) []editor.InlineVirtual {
		var out []editor.InlineVirtual
		if hasHints {
			start := b.LineStart(row)
			end := b.LineEnd(row)
			found := marks.Query(start, end, "lsp.inlay")
			if len(found) > 0 {
				out = make([]editor.InlineVirtual, 0, len(found)+1)
				for _, m := range found {
					iv, ok := m.Data.(editor.InlineVirtual)
					if !ok {
						continue
					}
					iv.ByteOffset = max(0, min(m.Start-start, end-start))
					out = append(out, iv)
				}
			}
		}
		if hasReplacePreview {
			if prev, ok := a.editorFindReplacePreviewForRow(d, row); ok {
				out = append(out, prev)
			}
		}
		if len(out) == 0 {
			return nil
		}
		sort.SliceStable(out, func(i, j int) bool {
			return out[i].ByteOffset < out[j].ByteOffset
		})
		return out
	}
}

func (a *App) inlayHintsEnabled() bool {
	if a.inlayHintsDisabled {
		return false
	}
	return a.cfg.InlayHints == nil || *a.cfg.InlayHints
}

// lineNumber right-aligns n like fmt.Sprintf("%*d", width, n) with one
// allocation; it runs for every visible row of every frame.
func lineNumber(n, width int) string {
	var buf [64]byte
	if width < 0 || width > len(buf) {
		return fmt.Sprintf("%*d", width, n)
	}
	digits := strconv.AppendInt(buf[width:width], int64(n), 10)
	if len(digits) >= width {
		return string(digits)
	}
	for i := range width - len(digits) {
		buf[i] = ' '
	}
	copy(buf[width-len(digits):], digits)
	return string(buf[:width])
}

// bracketPair returns the matching bracket and the direction to search.
func bracketPair(c byte) (byte, int) {
	switch c {
	case '(':
		return ')', 1
	case '[':
		return ']', 1
	case '{':
		return '}', 1
	case ')':
		return '(', -1
	case ']':
		return '[', -1
	case '}':
		return '{', -1
	}
	return 0, 0
}
func matchingBrackets(s string, head int) (int, int) {
	if len(s) == 0 {
		return -1, -1
	}
	p := head
	if p >= len(s) || !strings.ContainsRune("()[]{}", rune(s[p])) {
		p = head - 1
	}
	if p < 0 || p >= len(s) {
		return -1, -1
	}
	target, dir := bracketPair(s[p])
	if dir == 0 {
		return -1, -1
	}
	depth := 0
	for q, steps := p, 0; q >= 0 && q < len(s) && steps < 10000; q, steps = q+dir, steps+1 {
		if s[q] == s[p] {
			depth++
		}
		if s[q] == target {
			depth--
			if depth == 0 {
				return p, q
			}
		}
	}
	return -1, -1
}
func (a *App) drawPanelPane(p *pane) {
	if p == nil || p.HeaderRect.W <= 0 {
		return
	}
	r := p.HeaderRect
	a.fill(r, a.chrome)
	isTerm := p.Kind == paneTerminal
	tab := p.ActiveTerm
	var sess *terminal.Session
	if tab != nil {
		sess = tab.session
	}
	panelFocused := p.ID == a.activePaneID && ((isTerm && a.focus == "terminal") || (!isTerm && a.focus == "problems"))
	if panelFocused && len(a.visiblePanes()) > 1 {
		a.put(r.X, r.Y, 1, "▎", a.accent.Background(a.chrome.GetBackground()).Bold(true))
	}

	right := r.X + r.W - 1
	action := func(label, id, hint string, compact, active bool, minLeft int) bool {
		label = a.actionLabel(id, label, compact)
		width := text.Width(label, 4) + 2
		if right-width < r.X+minLeft {
			return false
		}
		right -= width
		a.drawPaneButton(p.ID, right, r.Y, label, id, hint, active)
		right--
		return true
	}
	action("Hide", "view.hidePanel", "Hide panel; keep shell sessions running", true, false, 2)
	if isTerm && sess != nil {
		action("Kill", "terminal.kill", "Close the current shell session", true, false, 2)
	}
	label, hint := "Right", "Right: move panel to the right; keep the shell session"
	if a.panelDock == "right" {
		label, hint = "Bottom", "Bottom: move panel below the editor; keep the shell session"
	}
	action(label, "view.panelDock", hint, a.cfg.CompactUI || r.W < 45, false, 2)
	// Extra panel controls are placed to the left of Dock so existing Hide/Kill/Dock coordinates stay stable.
	minLeft := 14
	if isTerm {
		minLeft = 18
	}
	maxLabel, maxHint := "Maximize", "Maximize panel"
	if a.maximizedPaneID == p.ID || a.panelMaximized {
		maxLabel, maxHint = "Restore", "Restore panel size"
	}
	action(maxLabel, "view.panelMaximize", maxHint, true, false, minLeft)
	if isTerm && sess != nil {
		action("Find", "terminal.find", "Find in terminal output and scrollback", true, false, minLeft)
		keysDisabled := tab != nil && !tab.closed && tab.shortcutsDisabled
		selectMode := tab != nil && !tab.closed && tab.selectMode
		exited := tab != nil && tab.exited
		isActiveTerm := tab == a.terminalActive
		if exited {
			action("Restart", "terminal.restart", "Restart exited shell session in-place (Enter/R)", true, false, minLeft)
		} else if tab != nil && tab.selection.Active {
			copyHint := "Copy terminal selection (Ctrl+Shift+C)"
			if selectMode {
				copyHint = "Copy selection and exit Select Mode (Enter / Right-click)"
			} else if keysDisabled {
				copyHint = "Copy terminal selection"
			}
			action("Copy", "terminal.copy", copyHint, true, false, minLeft)
		} else if a.termPasteReady && (!isActiveTerm || a.termFind == nil) && !selectMode {
			pasteHint := "Paste clipboard into terminal (Ctrl+Shift+V)"
			if keysDisabled {
				pasteHint = "Paste clipboard into terminal"
			}
			action("Paste", "terminal.paste", pasteHint, true, false, minLeft)
		}
		keysLabel := "Keys"
		keysHint := "Disable SunBook shortcuts in this terminal (send all keys to shell/agent)"
		if keysDisabled {
			keysLabel = "Keys Off"
			keysHint = "SunBook shortcuts disabled in this terminal · click to re-enable"
		}
		tryFullKeys := keysDisabled || (!a.cfg.CompactUI && r.W >= 64)
		if !tryFullKeys || !action(keysLabel, "terminal.toggleShortcuts", keysHint, false, keysDisabled, minLeft) {
			action(keysLabel, "terminal.toggleShortcuts", keysHint, true, keysDisabled, min(minLeft, 14))
		}
		if selectMode || (!exited && sess.MouseReporting) {
			selLabel := "Select"
			selHint := "Select Mode: select and copy terminal output (bypasses app mouse reporting)"
			if selectMode {
				selLabel = "Select On"
				selHint = "Select Mode active · drag or arrows+Space to select · Enter/Copy · click or Esc to exit"
			}
			tryFullSelect := selectMode || (!a.cfg.CompactUI && r.W >= 76)
			if !tryFullSelect || !action(selLabel, "terminal.selectMode", selHint, false, selectMode, minLeft) {
				action(selLabel, "terminal.selectMode", selHint, true, selectMode, min(minLeft, 10))
			}
		}
	}
	x := r.X + 1
	limit := right
	if isTerm {
		limit -= 4 // Keep the new-session button accessible in narrow docks.
		if len(a.terminals) > 1 {
			limit -= 4
		}
	}
	type panelChoice struct {
		name, id, label string
		width           int
	}
	makeChoice := func(name, id string, compact bool) panelChoice {
		lbl := a.actionLabel(id, name, compact)
		return panelChoice{name: name, id: id, label: lbl, width: text.Width(lbl, 4) + 2}
	}
	probChoice := makeChoice("Problems", "view.problems", a.cfg.CompactUI)
	termChoice := makeChoice("Terminal", "view.showTerminal", a.cfg.CompactUI)
	availChoices := max(0, limit-x)

	var choices []panelChoice
	if probChoice.width+1+termChoice.width <= availChoices {
		choices = []panelChoice{probChoice, termChoice}
	} else if !a.cfg.CompactUI && r.W >= 60 {
		termCompact := makeChoice("Terminal", "view.showTerminal", true)
		if probChoice.width+1+termCompact.width <= availChoices {
			choices = []panelChoice{probChoice, termCompact}
		}
	}
	if len(choices) == 0 {
		active := probChoice
		if isTerm {
			active = termChoice
		}
		if active.width > availChoices && !a.cfg.CompactUI {
			active = makeChoice(active.name, active.id, true)
		}
		if active.width <= availChoices {
			choices = []panelChoice{active}
		}
	}
	activeName := "Problems"
	if isTerm {
		activeName = "Terminal"
	}
	for _, v := range choices {
		x += a.drawPaneButton(p.ID, x, r.Y, v.label, v.id, "Show "+v.name, activeName == v.name) + 1
	}
	if isTerm {
		newTermLabel := a.actionLabel("terminal.new", "New", true)
		if x+text.Width(newTermLabel, 4)+2 <= right {
			x += a.drawPaneButton(p.ID, x, r.Y, newTermLabel, "terminal.new", "New terminal session", false) + 1
		}
		if tab != nil && right-x >= 3 {
			fullName := tab.displayName(a.effectiveShell())
			alert := ""
			if a.hasBackgroundTerminalAlert() {
				alert = "•"
			}
			displayText := fullName
			if tab.exited {
				if tab.exitCode != 0 {
					displayText = fmt.Sprintf("exit %d", tab.exitCode)
				} else {
					displayText = "exited"
				}
			}
			shownText := displayText
			if a.cfg.CompactUI && !tab.exited {
				shownText = abbreviateTerminalName(displayText, compactTerminalNameMaxWidth)
			}
			showsFullName := !tab.exited && shownText == fullName
			label := fmt.Sprintf("%d · %s%s ▾", tab.id, shownText, alert)
			if text.Width(label, 4)+2 > right-x {
				maxName := right - x - text.Width(fmt.Sprintf("%d · %s ▾", tab.id, alert), 4) - 2
				if maxName >= 4 {
					if tab.exited {
						shownText = fitLabel(displayText, maxName)
					} else {
						shownText = abbreviateTerminalName(displayText, maxName)
					}
					showsFullName = !tab.exited && shownText == fullName
					label = fmt.Sprintf("%d · %s%s ▾", tab.id, shownText, alert)
				} else {
					showsFullName = false
					label = fmt.Sprintf("%d%s▾", tab.id, alert)
					if text.Width(label, 4)+2 > right-x {
						label = fitLabel(fmt.Sprint(tab.id), right-x-2)
					}
				}
			}
			switchHint := "Switch terminal session · drag to split or move"
			if fullName != "" && !showsFullName {
				switchHint = fmt.Sprintf("Terminal %d: %s · click to switch · drag to split", tab.id, fullName)
			}
			a.drawPaneButton(p.ID, x, r.Y, label, "terminal.switch", switchHint, a.terminalMenu != nil && a.activePaneID == p.ID)
		}
	}
	if x == r.X+1 {
		a.put(x, r.Y, max(0, right-x), fitLabel(activeName, right-x), styleChromeHeading(a.accent, a.fontDisplay()))
	}
	if isTerm {
		a.drawTerminalPane(p)
	} else {
		a.drawProblemsPane(p)
	}
}

func mapTerminalCursorStyle(cs xvt.CursorStyle, blink bool) tcell.CursorStyle {
	switch cs {
	case xvt.CursorUnderline:
		if blink {
			return tcell.CursorStyleBlinkingUnderline
		}
		return tcell.CursorStyleSteadyUnderline
	case xvt.CursorBar:
		if blink {
			return tcell.CursorStyleBlinkingBar
		}
		return tcell.CursorStyleSteadyBar
	default:
		if blink {
			return tcell.CursorStyleBlinkingBlock
		}
		return tcell.CursorStyleSteadyBlock
	}
}

func mapTerminalUnderline(ul uv.Underline) tcell.UnderlineStyle {
	switch ul {
	case uv.UnderlineSingle:
		return tcell.UnderlineStyleSolid
	case uv.UnderlineDouble:
		return tcell.UnderlineStyleDouble
	case uv.UnderlineCurly:
		return tcell.UnderlineStyleCurly
	case uv.UnderlineDotted:
		return tcell.UnderlineStyleDotted
	case uv.UnderlineDashed:
		return tcell.UnderlineStyleDashed
	default:
		return tcell.UnderlineStyleNone
	}
}

func sanitizeTerminalCellContent(s string) string {
	if len(s) == 0 {
		return " "
	}
	if len(s) == 1 {
		if s[0] < 0x20 || s[0] == 0x7f {
			return " "
		}
		return s
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return " "
		}
	}
	return s
}

func (a *App) drawTerminalPane(p *pane) {
	r := p.BodyRect
	if r.W <= 0 || r.H <= 0 {
		return
	}
	tab := p.ActiveTerm
	if tab == nil || tab.session == nil {
		a.put(r.X+1, r.Y+1, r.W-2, "Start a shell with Terminal +", a.muted)
		return
	}
	sess := tab.session
	_ = sess.Resize(max(1, r.W), max(1, r.H))
	vt := sess.VT
	sbLen := terminalScrollbackLen(sess)
	isActiveTerm := tab == a.terminalActive
	offset := tab.offset
	if isActiveTerm {
		offset = a.termOffset
	}
	if sess.AltScreen {
		offset = 0
	} else {
		offset = max(0, min(offset, sbLen))
	}
	tab.offset = offset
	p.ScrollTop = max(0, sbLen-offset)
	if isActiveTerm {
		a.termOffset = offset
		a.termScrollTop = p.ScrollTop
	}

	hasScrollbar := sbLen > 0 && !sess.AltScreen && p.ScrollRect.W == 1
	contentW := r.W

	selActive := tab.selection.Active
	if selActive && a.copyMode {
		selActive = a.validateCopyTerminalSelection(tab)
	}
	selectMode := !tab.closed && tab.selectMode
	var selCur termPos
	if selectMode {
		selCur = clampTerminalPos(sess, tab.selectCursor)
	}
	findActive := isActiveTerm && a.termFind != nil && len(a.termFind.Matches) > 0
	useTermPalette := a.usesTerminalPalette()
	matchBg := mix(a.base.GetBackground(), a.colors.warning, 28)
	activeMatchStyle := a.base.Background(a.colors.warning).Foreground(a.colors.onAccent)
	selectCursorStyle := a.base.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)

	for y := 0; y < r.H; y++ {
		absRow := sbLen - offset + y
		inSB := absRow < sbLen
		scrRow := absRow - sbLen
		for x := 0; x < contentW; x++ {
			var cell *uv.Cell
			if inSB {
				cell = vt.ScrollbackCellAt(x, absRow)
			} else {
				cell = vt.CellAt(x, scrRow)
			}
			isSel := selActive && (tab.selection.contains(absRow, x) || (cell != nil && cell.Width > 1 && tab.selection.contains(absRow, x+cell.Width-1)))
			isSelCur := selectMode && absRow == selCur.Row && (x == selCur.Col || (cell != nil && cell.Width > 1 && selCur.Col > x && selCur.Col < x+cell.Width))
			isMatch, isCurMatch := false, false
			if findActive {
				isMatch, isCurMatch = a.terminalFindHighlightAt(absRow, x)
			}
			if cell == nil {
				if !isSel && !isMatch && !isSelCur {
					continue
				}
				st := a.base
				if isCurMatch {
					st = activeMatchStyle
				} else if isMatch {
					if useTermPalette {
						st = st.Reverse(true)
					} else {
						st = st.Background(matchBg)
					}
				}
				if isSel {
					if useTermPalette {
						st = st.Reverse(true)
					} else {
						st = st.Background(a.colors.selection)
					}
				}
				if isSelCur {
					if useTermPalette {
						st = st.Reverse(true).Bold(true)
					} else {
						st = selectCursorStyle
					}
				}
				a.screen.Put(r.X+x, r.Y+y, " ", st)
				continue
			}
			if cell.Width == 0 {
				continue
			}
			content := cell.Content
			if (content == "" || content == " ") &&
				cell.Style.Fg == nil && cell.Style.Bg == nil &&
				cell.Style.Attrs == 0 && cell.Style.Underline == 0 &&
				cell.Link.URL == "" && !isSel && !isMatch && !isSelCur {
				continue
			}
			concealed := cell.Style.Attrs&uv.AttrConceal != 0
			if concealed {
				content = " "
			} else {
				content = sanitizeTerminalCellContent(content)
			}
			style := a.base
			if cell.Style.Fg != nil {
				style = style.Foreground(tcell.FromImageColor(cell.Style.Fg))
			}
			if cell.Style.Bg != nil {
				style = style.Background(tcell.FromImageColor(cell.Style.Bg))
			}
			attrs := cell.Style.Attrs
			if attrs != 0 {
				if attrs&uv.AttrBold != 0 {
					style = style.Bold(true)
				}
				if attrs&uv.AttrFaint != 0 {
					style = style.Dim(true)
				}
				if attrs&uv.AttrItalic != 0 {
					style = style.Italic(true)
				}
				if attrs&(uv.AttrBlink|uv.AttrRapidBlink) != 0 {
					style = style.Blink(true)
				}
				if attrs&uv.AttrReverse != 0 {
					style = style.Reverse(true)
				}
				if attrs&uv.AttrStrikethrough != 0 {
					style = style.StrikeThrough(true)
				}
			}
			if ul := mapTerminalUnderline(cell.Style.Underline); ul != tcell.UnderlineStyleNone {
				if cell.Style.UnderlineColor != nil {
					style = style.Underline(ul, tcell.FromImageColor(cell.Style.UnderlineColor))
				} else {
					style = style.Underline(ul)
				}
			}
			if cell.Link.URL != "" {
				style = style.Url(cell.Link.URL)
			}
			if isCurMatch {
				if useTermPalette {
					style = style.Reverse(true).Bold(true)
				} else {
					style = style.Background(a.colors.warning).Foreground(a.colors.onAccent)
				}
			} else if isMatch {
				if useTermPalette {
					style = style.Reverse(true)
				} else {
					style = style.Background(matchBg)
				}
			}
			if isSel {
				if useTermPalette {
					style = style.Reverse(true)
				} else {
					style = style.Background(a.colors.selection)
				}
			}
			if isSelCur {
				if useTermPalette {
					style = style.Reverse(true).Bold(true)
				} else {
					style = selectCursorStyle
				}
			}
			if cell.Width > 1 && x+cell.Width > contentW {
				a.screen.Put(r.X+x, r.Y+y, " ", style)
				break
			}
			if concealed && cell.Width > 1 {
				for k := 0; k < cell.Width && x+k < contentW; k++ {
					a.screen.Put(r.X+x+k, r.Y+y, " ", style)
				}
			} else {
				a.screen.Put(r.X+x, r.Y+y, content, style)
			}
			if cell.Width > 1 {
				x += cell.Width - 1
			}
		}
	}

	if hasScrollbar {
		a.drawContentScrollbarForPane(rect{r.X, r.Y, r.W + p.ScrollRect.W, r.H}, &p.ScrollTop, sbLen+r.H, "terminal", 0, p.ID)
	}
	if offset > 0 && !sess.AltScreen && (!isActiveTerm || a.termFind == nil) && contentW >= 18 {
		pill := fmt.Sprintf("↑ %d/%d · End", offset, sbLen)
		pw := text.Width(pill, 4) + 2
		if pw < contentW-1 {
			a.drawPaneButton(p.ID, r.X+contentW-pw-1, r.Y, pill, "terminal.scrollToBottom", "Return to bottom of terminal (Shift+End)", false)
		}
	}
	if p.ID == a.activePaneID && a.focus == "terminal" && a.modal == nil && a.terminalMenu == nil && a.termFind == nil {
		if selectMode {
			vy := selCur.Row - (sbLen - offset)
			if vy >= 0 && vy < r.H {
				a.setCursorStyle(tcell.CursorStyleSteadyBlock)
				cx := max(0, min(selCur.Col, max(0, contentW-1)))
				a.screen.ShowCursor(r.X+cx, r.Y+vy)
			}
		} else if !tab.exited && offset == 0 && !vt.CursorHidden() {
			cs, blink := vt.CursorStyle()
			a.setCursorStyle(mapTerminalCursorStyle(cs, blink))
			pos := vt.CursorPosition()
			cx := max(0, min(pos.X, max(0, contentW-1)))
			cy := max(0, min(pos.Y, max(0, r.H-1)))
			a.screen.ShowCursor(r.X+cx, r.Y+cy)
		}
	}
}

func (a *App) problems() []item {
	var items []item
	uris := make([]string, 0, len(a.diagnostics))
	for uri := range a.diagnostics {
		uris = append(uris, uri)
	}
	sort.Strings(uris)
	for _, uri := range uris {
		for _, d := range a.diagnostics[uri].Diagnostics {
			path := a.lspPath(uri)
			diag := d
			rel, _ := a.pathRel(a.root, path)
			severity := "error"
			if d.Severity == 2 {
				severity = "warning"
			} else if d.Severity >= 3 {
				severity = "info"
			}
			items = append(items, item{Label: fmt.Sprintf("%s  %s:%d:%d  %s", severity, rel, d.Range.Start.Line+1, d.Range.Start.Character+1, d.Message), Action: func() {
				if a.openNavigate(path) == nil {
					a.view().Set(lsp.Offset(a.view().Doc.Buffer, diag.Range.Start), false)
					a.reveal()
				}
			}})
		}
	}
	return items
}
func (a *App) drawProblemsPane(p *pane) {
	r := p.BodyRect
	if r.W <= 0 || r.H <= 0 {
		return
	}
	items := a.problems()
	if len(items) == 0 {
		a.put(r.X+1, r.Y+1, r.W-2, "No problems reported.", a.muted)
		return
	}
	draggingProblems := a.copyMode && a.drag == "surfaceSelect" && a.copySurfaceDrag.Kind == copyBoxProblems
	if a.focus == "problems" && !draggingProblems {
		if a.problemSelected < a.problemTop {
			a.problemTop = a.problemSelected
		}
		if a.problemSelected >= a.problemTop+r.H {
			a.problemTop = a.problemSelected - r.H + 1
		}
	}
	a.problemTop = max(0, min(a.problemTop, max(0, len(items)-r.H)))
	hasCopySel := a.copyMode && a.validateCopySurfaceSelection() && a.copySel.Kind == copyBoxProblems && a.copySel.PaneID == p.ID
	for i := 0; i < r.H && i+a.problemTop < len(items); i++ {
		idx := i + a.problemTop
		style := a.base
		if idx == a.problemSelected {
			if hasCopySel {
				style = a.base.Background(a.colors.line)
			} else {
				style = a.selected
			}
			a.fill(rect{r.X, r.Y + i, r.W, 1}, style)
		}
		label := items[idx].Label
		if strings.HasPrefix(label, "error  ") {
			a.put(r.X+1, r.Y+i, min(5, r.W-2), "error", style.Foreground(a.colors.danger))
			a.put(r.X+6, r.Y+i, r.W-7, label[5:], style)
		} else if strings.HasPrefix(label, "warning  ") {
			a.put(r.X+1, r.Y+i, min(7, r.W-2), "warning", style.Foreground(a.colors.warning))
			a.put(r.X+8, r.Y+i, r.W-9, label[7:], style)
		} else if strings.HasPrefix(label, "info  ") {
			a.put(r.X+1, r.Y+i, min(4, r.W-2), "info", style.Foreground(a.colors.info))
			a.put(r.X+5, r.Y+i, r.W-6, label[4:], style)
		} else {
			a.put(r.X+1, r.Y+i, r.W-2, label, style)
		}
	}
	a.highlightProblemsSelection(p)
}
func (a *App) completionKindIcon(kind int) (string, tcell.Color) {
	switch kind {
	case 1: // Text
		return "T", a.colors.muted
	case 2: // Method
		return "M", a.accent.GetForeground()
	case 3: // Function
		return "ƒ", a.accent.GetForeground()
	case 4: // Constructor
		return "ƒ", a.colors.warning
	case 5: // Field
		return "f", a.colors.folder
	case 6: // Variable
		return "v", a.colors.folder
	case 7: // Class
		return "C", a.colors.warning
	case 8: // Interface
		return "I", a.colors.info
	case 9: // Module
		return "m", a.colors.warning
	case 10: // Property
		return "p", a.colors.folder
	case 11: // Unit
		return "u", a.colors.muted
	case 12: // Value
		return "V", a.colors.success
	case 13: // Enum
		return "E", a.colors.warning
	case 14: // Keyword
		return "K", a.colors.danger
	case 15: // Snippet
		return "s", a.colors.success
	case 16: // Color
		return "◆", a.colors.info
	case 17: // File
		return "F", a.colors.muted
	case 18: // Reference
		return "R", a.colors.info
	case 19: // Folder
		return "D", a.colors.folder
	case 20: // EnumMember
		return "e", a.colors.success
	case 21: // Constant
		return "c", a.colors.warning
	case 22: // Struct
		return "S", a.colors.warning
	case 23: // Event
		return "E", a.colors.danger
	case 24: // Operator
		return "O", a.colors.info
	case 25: // TypeParameter
		return "P", a.colors.info
	default:
		return "·", a.colors.muted
	}
}

func (a *App) drawCompletion() {
	c := a.completion
	if c == nil || len(c.Items) == 0 {
		return
	}
	v := a.view()
	ed := a.activeEditorPane()
	r := a.rects[a.active]
	var rows []editor.DisplayRow
	if ed != nil && ed.BodyRect.W > 0 {
		r = ed.BodyRect
		rows = ed.EditorRows
	} else {
		rows = a.editorRows[a.active]
	}
	w, h := a.screen.Size()
	if w < 6 || h < 4 || r.W <= 0 || r.H <= 0 {
		return
	}
	row, col := v.Doc.Buffer.Position(v.Head())
	tabSize := a.docTabSize(v.Doc)
	cursorX := r.X + a.gutter(v) + text.Column(v.Doc.Buffer.Line(row), col, tabSize) - v.Left
	cursorY := r.Y + row - v.Top
	if len(rows) > 0 {
		left := v.Left
		if a.cfg.WordWrap == "on" {
			left = 0
		}
		line := v.Doc.Buffer.Line(row)
		for dy, dr := range rows {
			if dr.Kind != editor.DisplayRowBuffer || dr.LogicalRow != row {
				continue
			}
			hasNextCont := dy+1 < len(rows) && rows[dy+1].Kind == editor.DisplayRowBuffer && rows[dy+1].LogicalRow == row && rows[dy+1].Continuation
			if col >= dr.StartByte && (col < dr.EndByte || (!hasNextCont && col <= dr.EndByte)) {
				cursorX = r.X + a.gutter(v) + editor.VisualColForOffset(line, dr, col, tabSize) - left
				cursorY = r.Y + dy
				break
			}
		}
	}

	visibleRows := min(8, len(c.Items), max(1, h-4))
	boxH := visibleRows + 2
	sel := max(0, min(c.Selected, len(c.Items)-1))
	c.Selected = sel
	maxTop := max(0, len(c.Items)-visibleRows)
	top := max(0, min(c.Top, maxTop))
	if sel < top {
		top = sel
	} else if sel >= top+visibleRows {
		top = sel - visibleRows + 1
	}
	c.Top = top

	maxW := min(64, max(4, w-2))
	minW := min(28, maxW)
	needW := minW
	for i := 0; i < visibleRows && top+i < len(c.Items); i++ {
		it := c.Items[top+i]
		wItem := 6 + text.Width(it.Label, 4) // borders + left/right pad + icon + space
		if detail := it.EffectiveDetail(); detail != "" {
			wItem += 2 + text.Width(detail, 4)
		}
		if wItem > needW {
			needW = wItem
		}
	}
	width := max(4, min(needW, maxW))

	x := max(0, min(cursorX, w-width-1))
	if x+width > w {
		x = max(0, w-width)
	}
	y := cursorY + 1
	maxBottom := h - 1
	if !a.zen {
		maxBottom = h - 2
	}
	if y+boxH > maxBottom {
		above := cursorY - boxH
		if above >= 1 {
			y = above
		} else {
			y = max(0, maxBottom-boxH)
		}
	}

	if !a.usesTerminalPalette() {
		sw := min(width, max(0, w-(x+1)))
		sh := min(boxH, max(0, h-1-(y+1)))
		if sw > 0 && sh > 0 {
			a.fill(rect{x + 1, y + 1, sw, sh}, a.base.Background(a.colors.shadow))
		}
	}
	c.Rect = rect{x, y, width, boxH}
	a.fill(c.Rect, a.chrome)
	border := a.chrome.Foreground(a.colors.border)
	a.put(x, y, width, "╭"+strings.Repeat("─", max(0, width-2))+"╮", border)
	a.put(x, y+boxH-1, width, "╰"+strings.Repeat("─", max(0, width-2))+"╯", border)
	for rowY := y + 1; rowY < y+boxH-1; rowY++ {
		a.put(x, rowY, 1, "│", border)
		a.put(x+width-1, rowY, 1, "│", border)
	}
	counterW := 0
	if len(c.Items) > 1 && width >= 14 {
		counter := fmt.Sprintf(" %d/%d ", sel+1, len(c.Items))
		cw := text.Width(counter, 4)
		if cw < width-4 {
			a.put(x+width-2-cw, y+boxH-1, cw, counter, a.chrome.Foreground(a.colors.muted))
			counterW = cw
		}
	}
	sourceLabel := c.SourceLabel
	if sourceLabel == "" {
		if c.FromLSP {
			sourceLabel = "LSP"
		} else {
			sourceLabel = "Local"
		}
	}
	badge := " " + sourceLabel + " "
	badgeW := text.Width(badge, 4)
	if width >= 12 && badgeW <= width-4-counterW-1 {
		a.put(x+2, y+boxH-1, badgeW, badge, a.chrome.Foreground(a.colors.muted))
	}

	innerX := x + 1
	innerW := width - 2
	for i := 0; i < visibleRows && top+i < len(c.Items); i++ {
		idx := top + i
		it := c.Items[idx]
		rowY := y + 1 + i
		style := a.chrome
		if idx == sel {
			style = a.selected
			a.fill(rect{innerX, rowY, innerW, 1}, style)
		}
		if innerW < 6 {
			a.put(innerX, rowY, innerW, fitLabel(it.Label, innerW), style)
			continue
		}
		icon, iconColor := a.completionKindIcon(it.Kind)
		a.put(innerX+1, rowY, 1, icon, style.Foreground(iconColor).Bold(idx == sel))
		labelX := innerX + 3
		availW := innerW - 4
		labelW := availW
		if detail := it.EffectiveDetail(); detail != "" && availW >= 10 {
			labelNeed := text.Width(it.Label, 4)
			minLabel := min(labelNeed, max(8, availW/2))
			maxDetail := max(0, availW-minLabel-2)
			detailW := min(maxDetail, text.Width(detail, 4))
			if detailW >= 3 {
				detailText := fitLabel(detail, detailW)
				actualDetailW := text.Width(detailText, 4)
				detailX := innerX + innerW - 1 - actualDetailW
				a.put(detailX, rowY, actualDetailW, detailText, style.Foreground(a.colors.muted))
				labelW = max(0, detailX-labelX-2)
			}
		}
		labelStyle := style
		if idx == sel {
			labelStyle = labelStyle.Bold(true)
		}
		if it.IsDeprecated() {
			labelStyle = labelStyle.StrikeThrough(true)
			if idx != sel {
				labelStyle = labelStyle.Foreground(a.colors.muted)
			}
		}
		var matches []int
		if idx < len(c.Matches) {
			matches = c.Matches[idx]
		}
		if len(matches) > 0 {
			hiStyle := style.Foreground(a.accent.GetForeground()).Bold(true)
			if it.IsDeprecated() {
				hiStyle = hiStyle.StrikeThrough(true)
			}
			a.putMatchedLabel(labelX, rowY, labelW, it.Label, matches, labelStyle, hiStyle)
		} else {
			a.put(labelX, rowY, labelW, fitLabel(it.Label, labelW), labelStyle)
		}
	}
}
func (a *App) drawModal() {
	m := a.modal
	w, h := a.screen.Size()
	var contentLayout modalLayout
	if m.Content != nil {
		contentLayout = m.Content.Layout(a, m, w, h)
	}
	splitModal := contentLayout.RightRect.W > 0 && contentLayout.LeftW > 0
	var x, y, width, height int
	if contentLayout.Box.W > 0 {
		x, y, width, height = contentLayout.Box.X, contentLayout.Box.Y, contentLayout.Box.W, contentLayout.Box.H
	} else {
		width = max(1, min(96, w-4))
		height = min(h-2, 20)
		suppressBody := m.Content != nil && m.Content.SuppressInlineBody(a, m, contentLayout)
		if m.AutoHeight && !m.Compact {
			height = 5 + min(10, len(m.Items))
			if m.InputEnabled {
				height += 2
			}
			if len(m.Body) > 0 && len(m.Items) > 0 && !suppressBody {
				height += min(5, len(m.Body)) + 1
				if len(m.Body) > 5 {
					height++
				}
			}
			height = min(h-2, max(6, height))
		}
		if m.Compact {
			width = max(1, min(64, w-4))
			if m.InputEnabled {
				if len(m.Items) > 0 {
					height = min(h-2, 4+min(10, max(1, len(m.Visible))))
				} else {
					height = min(h-2, 4)
				}
			} else {
				height = min(h-2, 3+min(8, len(m.Visible)))
			}
		}
		if height < 3 {
			height = h
		}
		x = (w - width) / 2
		y = max(1, (h-height)/3)
	}
	a.modalRect = rect{x, y, width, height}
	a.fill(rect{x + 1, y + 1, width, height}, a.base.Background(a.colors.shadow))
	a.fill(a.modalRect, a.chrome)
	border := a.chrome.Foreground(a.colors.border)
	a.put(x, y, width, "╭"+strings.Repeat("─", max(0, width-2))+"╮", border)
	a.put(x, y+height-1, width, "╰"+strings.Repeat("─", max(0, width-2))+"╯", border)
	for row := y + 1; row < y+height-1; row++ {
		a.put(x, row, 1, "│", border)
		a.put(x+width-1, row, 1, "│", border)
	}
	leftTextW := width - 4
	leftFillW := width - 2
	leftDetailRight := x + width - 2
	var rightRect rect
	if splitModal {
		leftW := contentLayout.LeftW
		rightRect = contentLayout.RightRect
		m.ListW = leftW
		leftTextW = max(1, leftW-3)
		leftFillW = max(1, leftW-1)
		leftDetailRight = x + leftW - 1
		a.put(x+leftW, y, 1, "┬", border)
		for row := y + 1; row < y+height-2; row++ {
			a.put(x+leftW, row, 1, "│", border)
		}
	}
	titleWidth := width - 4
	if splitModal {
		titleWidth = max(1, m.ListW-3)
	}
	a.put(x+2, y, titleWidth, " "+fitLabel(m.Title, max(1, titleWidth-2))+" ", styleChromeHeading(a.accent.Background(a.chrome.GetBackground()), a.fontDisplay()))
	subtitle := m.Subtitle
	subTail := false
	hideSub := m.Compact
	if m.Content != nil {
		if ovText, ovTail, ovHide, ok := m.Content.SubtitleOverride(a, m); ok {
			subtitle, subTail, hideSub = ovText, ovTail, ovHide
		}
	}
	if subtitle != "" && !hideSub {
		subText := fitLabel(subtitle, leftTextW)
		if subTail {
			subText = tailLabel(subtitle, leftTextW)
		}
		a.put(x+2, y+1, leftTextW, subText, a.chrome.Foreground(a.colors.muted))
	}
	contentY := y + 2
	if m.Compact {
		contentY = y + 1
	}
	inputFocused := true
	if m.Content != nil {
		inputFocused = m.Content.InputFocused()
	}
	if m.InputEnabled {
		fieldStyle := a.inputStyle(inputFocused)
		a.fill(rect{x + 2, contentY, leftTextW, 1}, fieldStyle)
		inputWidth := max(1, leftTextW)
		display, cursor := m.Input, m.Cursor
		if m.Secret {
			display = strings.Repeat("*", len(m.Input))
		}
		offset := 0
		if text.Width(display[:cursor], a.cfg.TabSize) >= inputWidth {
			offset = text.Offset(display, text.Width(display[:cursor], a.cfg.TabSize)-inputWidth+1, a.cfg.TabSize)
		}
		if m.Input == "" && m.Placeholder != "" {
			a.put(x+2, contentY, inputWidth, m.Placeholder, fieldStyle.Foreground(a.colors.muted))
		} else {
			a.put(x+2, contentY, inputWidth, display[offset:], fieldStyle)
		}
		m.InputRect = rect{x + 2, contentY, inputWidth, 1}
		m.InputOffset = offset
		if inputFocused {
			a.screen.ShowCursor(x+2+text.Width(display[offset:cursor], a.cfg.TabSize), contentY)
		}
		contentY += 2
		if m.Compact {
			contentY--
		}
	} else {
		a.screen.HideCursor()
	}
	if m.Content != nil {
		contentY = m.Content.RenderHeader(a, m, a.modalRect, contentY, leftTextW, border)
	}
	suppressInlineBody := m.Content != nil && m.Content.SuppressInlineBody(a, m, contentLayout)
	if len(m.Body) > 0 && len(m.Items) > 0 && !suppressInlineBody {
		bodySpace := max(0, y+height-5-contentY)
		m.BodyH = min(5, len(m.Body), bodySpace)
		if len(m.Body) > m.BodyH && bodySpace == m.BodyH && m.BodyH > 1 {
			m.BodyH-- // Keep a scroll hint visible above the action list.
		}
		m.BodyTop = max(0, min(m.BodyTop, len(m.Body)-max(1, m.BodyH)))
		for i := 0; i < m.BodyH; i++ {
			line := m.Body[i+m.BodyTop]
			offset := text.Offset(line, m.BodyLeft, a.cfg.TabSize)
			a.put(x+2, contentY, leftTextW, line[offset:], a.muted)
			contentY++
		}
		if len(m.Body) > m.BodyH && bodySpace > m.BodyH {
			a.put(x+2, contentY, leftTextW, "Ctrl+↑/↓ scroll · ←/→ pan", a.muted)
			contentY++
		}
		contentY++
	}
	available := max(0, y+height-3-contentY)
	if m.Compact {
		available = max(0, y+height-2-contentY)
	}
	m.ListY = contentY
	m.ListH = available
	if len(m.Visible) > 0 {
		if m.Selected < m.Top {
			m.Top = m.Selected
		}
		if m.Selected >= m.Top+available && available > 0 {
			m.Top = m.Selected - available + 1
		}
		m.Top = max(0, min(m.Top, len(m.Visible)-1))
		for i := 0; i < available && i+m.Top < len(m.Visible); i++ {
			idx := m.Top + i
			it := m.Visible[idx]
			style := a.chrome
			if idx == m.Selected {
				rowRect := rect{x + 1, contentY + i, leftFillW, 1}
				if m.Content != nil {
					if selStyle, ok := m.Content.SelectionStyle(a, m, rowRect); ok {
						style = selStyle
					} else {
						style = a.selected
						a.fill(rowRect, style)
					}
				} else {
					style = a.selected
					a.fill(rowRect, style)
				}
			}
			labelWidth := leftTextW
			detail := it.Detail
			detailStyle := style.Foreground(a.colors.muted)
			if m.Content != nil {
				if d, ds, ok := m.Content.FormatRowDetail(a, m, it, splitModal, style); ok {
					detail, detailStyle = d, ds
				}
			}
			if detail != "" {
				detailWidth := min(leftTextW/2, text.Width(detail, 4))
				if !splitModal {
					detailWidth = min(width/3, text.Width(detail, 4))
				}
				labelWidth -= detailWidth + 2
				a.put(leftDetailRight-detailWidth, contentY+i, detailWidth, fitLabel(detail, detailWidth), detailStyle)
			}
			labelX := x + 2
			if it.Badge != "" && labelWidth >= 4 {
				badgeColor := a.colors.muted
				switch it.BadgeKind {
				case "ready":
					badgeColor = a.colors.success
				case "update", "warn":
					badgeColor = a.colors.warning
				case "available", "accent":
					badgeColor = a.accent.GetForeground()
				case "danger":
					badgeColor = a.colors.danger
				}
				bw := text.Width(it.Badge, 4)
				a.put(labelX, contentY+i, bw, it.Badge, style.Foreground(badgeColor).Bold(idx == m.Selected))
				labelX += bw + 1
				labelWidth -= bw + 1
			}
			if it.Swatch[0] != "" && labelWidth >= 14 {
				for _, color := range it.Swatch {
					a.put(labelX, contentY+i, 2, "██", style.Foreground(tcell.GetColor(color)))
					labelX += 3
					labelWidth -= 3
				}
			}
			if it.FontPreset != "" && labelWidth >= 10 {
				badge := fontSpecimenBadge(it.FontPreset)
				bw := text.Width(badge, 4)
				a.put(labelX, contentY+i, bw, badge, a.stylePresetSpecimen(style, it.FontPreset))
				labelX += bw + 1
				labelWidth -= bw + 1
			}
			if it.IconSlot > 0 && labelWidth > it.IconSlot {
				if it.Icon != "" {
					iconStyle := style
					if it.IconColor.Valid() && idx != m.Selected {
						iconStyle = style.Foreground(it.IconColor)
					} else if it.IconColor.Valid() {
						iconStyle = style.Foreground(it.IconColor).Bold(true)
					}
					a.put(labelX, contentY+i, min(max(1, it.IconSlot-1), labelWidth), it.Icon, iconStyle)
				}
				labelX += it.IconSlot
				labelWidth -= it.IconSlot
			}
			if m.Content != nil {
				if n := m.Content.RenderRowPrefix(a, m, it, labelX, contentY+i, labelWidth, style); n > 0 {
					labelX += n
					labelWidth -= n
				}
			}
			if len(it.Matches) > 0 {
				hiStyle := style.Foreground(a.accent.GetForeground()).Bold(true)
				a.putMatchedLabel(labelX, contentY+i, labelWidth, it.Label, it.Matches, style, hiStyle)
			} else {
				a.put(labelX, contentY+i, labelWidth, fitLabel(it.Label, labelWidth), style)
			}
		}
	} else if len(m.Body) > 0 {
		bodyWidth := leftTextW
		if len(m.Body) > available {
			bodyWidth--
		}
		isDiff := modalKindOf(m) == modalKindDiffViewer || strings.HasPrefix(m.Title, "Diff:")
		for i := 0; i < available && i+m.Top < len(m.Body); i++ {
			line := m.Body[i+m.Top]
			style := a.chrome
			if isDiff {
				switch {
				case strings.HasPrefix(line, "@@"):
					style = style.Foreground(a.accent.GetForeground())
				case strings.HasPrefix(line, "+"):
					style = style.Foreground(a.colors.success)
				case strings.HasPrefix(line, "-"):
					style = style.Foreground(a.colors.danger)
				}
			}
			line = expandTabs(line, a.cfg.TabSize)
			offset := text.Offset(line, m.BodyLeft, a.cfg.TabSize)
			a.put(x+2, contentY+i, bodyWidth, line[offset:], style)
		}
		a.drawContentScrollbar(rect{x + 2, contentY, leftTextW, available}, &m.Top, len(m.Body), "modal", 0)
	} else if m.Content != nil {
		if empty, ok := m.Content.EmptyText(m); ok {
			a.put(x+2, contentY, leftTextW, fitLabel(empty, leftTextW), a.muted)
		} else if m.Filter {
			a.put(x+2, contentY, leftTextW, "No matches", a.muted)
		}
	} else if m.Filter {
		a.put(x+2, contentY, leftTextW, "No matches", a.muted)
	}
	if splitModal {
		m.Content.RenderRightPane(a, m, rightRect)
	}
	a.put(x+2, y+height-2, width-4, fitLabel(m.Hint, width-4), a.chrome.Foreground(a.colors.muted))
}

func (a *App) putMatchedLabel(x, y, width int, s string, matches []int, base, hi tcell.Style) {
	if width <= 0 {
		return
	}
	truncated := text.Width(s, 4) > width
	limit := width
	if truncated {
		limit = max(0, width-1)
	}
	mi := 0
	col := 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		lo, hiOff := g.Positions()
		gw := max(1, g.Width())
		if col+gw > limit {
			break
		}
		for mi < len(matches) && matches[mi] < lo {
			mi++
		}
		st := base
		if mi < len(matches) && matches[mi] >= lo && matches[mi] < hiOff {
			st = hi
		}
		a.put(x+col, y, gw, g.Str(), st)
		col += gw
	}
	if truncated && col < width {
		a.put(x+col, y, 1, "…", base)
	}
}

func expandTabs(line string, tabSize int) string {
	if !strings.ContainsRune(line, '\t') {
		return line
	}
	var out strings.Builder
	col := 0
	g := uniseg.NewGraphemes(line)
	for g.Next() {
		if g.Str() == "\t" {
			width := tabSize - col%tabSize
			out.WriteString(strings.Repeat(" ", width))
			col += width
		} else {
			out.WriteString(g.Str())
			col += max(1, g.Width())
		}
	}
	return out.String()
}
