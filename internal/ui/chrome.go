package ui

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

func fitLabel(s string, width int) string {
	if width <= 0 {
		return ""
	}
	ascii := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c >= 0x7f {
			ascii = false
			break
		}
	}
	if ascii {
		if len(s) <= width {
			return s
		}
		if width == 1 {
			return "…"
		}
		return s[:width-1] + "…"
	}
	if text.Width(s, 4) <= width {
		return s
	}
	end, used := 0, 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		if used+max(1, g.Width()) > width-1 {
			break
		}
		used += max(1, g.Width())
		_, end = g.Positions()
	}
	return s[:end] + "…"
}

func (a *App) drawTabs(start, width int) {
	if ed := a.activeEditorPane(); ed != nil {
		orig := ed.TabBarRect
		ed.TabBarRect = rect{start, 1, width, 1}
		a.drawPaneTabs(ed)
		ed.TabBarRect = orig
	}
}

func (a *App) drawComparisonTabs(start, y, width int) {
	a.drawTabList(0, rect{start, y, width, 1}, a.docs, nil, true, true, a.settingsTabOpen(), false)
}

func (a *App) drawPaneTabs(p *pane) {
	if p == nil || p.Kind != paneEditor || p.TabBarRect.W <= 0 || p.TabBarRect.H <= 0 {
		return
	}
	r := p.TabBarRect
	a.fill(r, a.chrome)

	// Reserve compact right-aligned pane controls when width is comfortable.
	tabLimit := r.X + r.W
	if r.W >= 40 && !a.comparing() {
		ascii := a.effectiveActivityIcons() == "ascii"
		splitRIcon, splitDIcon, closeIcon := "◫", "⬓", "×"
		if ascii {
			splitRIcon, splitDIcon, closeIcon = "|", "-", "x"
		}
		type pAct struct {
			action, glyph, hint string
		}
		acts := []pAct{
			{"splitRight", splitRIcon, "Split pane right (Ctrl+K \\)"},
			{"splitDown", splitDIcon, "Split pane down (Ctrl+K -)"},
		}
		if len(a.editorPanes()) > 1 {
			acts = append(acts, pAct{"closePane", closeIcon, "Close pane (Ctrl+K W)"})
		}
		// Place right-to-left leaving a 1-col margin on the far right.
		rx := r.X + r.W
		placed := make([]paneActionHit, 0, len(acts))
		for i := len(acts) - 1; i >= 0; i-- {
			act := acts[i]
			w := text.Width(act.glyph, 4) + 2
			if rx-w <= r.X+18 {
				break
			}
			rx -= w
			placed = append(placed, paneActionHit{
				rect:   rect{rx, r.Y, w, 1},
				PaneID: p.ID,
				Action: act.action,
				Label:  act.glyph,
				Hint:   act.hint,
			})
		}
		for i := len(placed) - 1; i >= 0; i-- {
			hit := placed[i]
			st := a.chrome.Foreground(a.colors.muted)
			key := fmt.Sprintf("%d:%s", hit.PaneID, hit.Action)
			if a.hoverPaneAction == key {
				st = a.base.Background(a.colors.hover).Foreground(a.accent.GetForeground()).Bold(true)
			}
			a.fill(hit.rect, st)
			a.put(hit.X+1, hit.Y, hit.W-2, hit.Label, st)
			a.registerPaneAction(hit)
		}
		if len(placed) > 0 {
			tabLimit = rx - 1
		}
	}

	isFocusedPane := p.ID == a.activeEditorID && (a.focus == "editor" || a.focus == "settings" || a.focus == "settingsSearch" || len(a.editorPanes()) == 1)
	includeComparison := a.comparison != nil && p.ID == a.activeEditorID
	includeSettings := a.settingsTabOpenInPane(p.ID)
	a.drawTabList(p.ID, rect{r.X, r.Y, max(0, tabLimit-r.X), 1}, p.Tabs, p.ActiveDoc, isFocusedPane, includeComparison, includeSettings, true)
}

func (a *App) drawTabList(paneID int, bar rect, docList []*editor.Document, activeDoc *editor.Document, focusedPane, includeComparison, includeSettings, trackScroll bool) {
	if bar.W <= 0 || bar.H <= 0 {
		return
	}
	type tabEntry struct {
		doc     *editor.Document
		special string // "" | "diff" | "settings"
	}
	entries := make([]tabEntry, 0, len(docList)+2)
	for _, d := range docList {
		entries = append(entries, tabEntry{doc: d})
	}
	if includeComparison && a.comparison != nil {
		entries = append(entries, tabEntry{special: "diff"})
	}
	if includeSettings && a.settingsTabOpen() {
		entries = append(entries, tabEntry{special: "settings"})
	}
	if len(entries) == 0 {
		return
	}
	settingsActiveHere := !a.comparing() && ((paneID == 0 && a.settingsTabActive()) || (paneID != 0 && a.settingsTabActive() && a.settingsTabHostPaneID() == paneID))
	settingsGlyph := a.actionIcon("app.settings", "Settings")
	if settingsGlyph == "" {
		settingsGlyph = "⚙"
	}
	name := func(e tabEntry) string {
		switch e.special {
		case "diff":
			return "Diff · " + filepath.Base(a.comparison.Pair.Path)
		case "settings":
			return "Settings"
		default:
			return e.doc.Name()
		}
	}
	path := func(e tabEntry) string {
		if e.doc != nil {
			return e.doc.Path
		}
		if e.special == "diff" && a.comparison != nil {
			return a.comparison.Pair.Path
		}
		return ""
	}
	iconSpan := func(e tabEntry) int {
		if e.special == "settings" {
			return text.Width(settingsGlyph, 4) + 1
		}
		return a.fileIconSpan(path(e), false, false)
	}
	twidth := func(e tabEntry) int {
		return min(bar.W, 28, text.Width(name(e), 4)+6+iconSpan(e))
	}
	isActive := func(e tabEntry) bool {
		switch e.special {
		case "diff":
			return a.comparing()
		case "settings":
			return settingsActiveHere
		default:
			return !a.comparing() && !settingsActiveHere && e.doc == activeDoc
		}
	}
	activeIndex := 0
	for i, e := range entries {
		if isActive(e) {
			activeIndex = i
		}
	}
	first := 0
	if trackScroll {
		if p := a.findPane(paneID); p != nil {
			first = max(0, min(p.TabScroll, max(0, len(entries)-1)))
		}
	}
	if activeIndex < first {
		first = activeIndex
	}
	// Ensure activeIndex fits within bar.W starting from first.
	for first < activeIndex {
		used := 0
		for i := first; i <= activeIndex; i++ {
			used += twidth(entries[i])
		}
		if used <= bar.W {
			break
		}
		first++
	}
	// If there is spare room on the right, pull earlier tabs back in.
	for first > 0 {
		used := 0
		for i := first - 1; i < len(entries); i++ {
			used += twidth(entries[i])
		}
		if used <= bar.W {
			first--
		} else {
			break
		}
	}
	if trackScroll {
		if p := a.findPane(paneID); p != nil {
			p.TabScroll = first
		}
	}

	x := bar.X
	endX := bar.X + bar.W
	if first > 0 && bar.W >= 6 {
		a.put(x, bar.Y, 1, "‹", a.chrome.Foreground(a.colors.muted))
		x++
	}
	overflowRight := false
	for idx := first; idx < len(entries); idx++ {
		e := entries[idx]
		d := e.doc
		tw := twidth(e)
		if x+tw > endX {
			if idx == first && endX-x >= 5 {
				tw = endX - x
			} else {
				overflowRight = true
				break
			}
		}
		active := isActive(e)
		font := a.fontDisplay()
		style := a.chrome.Foreground(a.colors.muted)
		if active {
			if focusedPane {
				style = styleActiveTab(a.base, a.accent.GetForeground(), font)
			} else {
				style = a.base.Foreground(a.colors.muted)
			}
		}
		a.fill(rect{x, bar.Y, tw, 1}, style)
		if active {
			if focusedPane {
				a.put(x, bar.Y, 1, "▎", a.accent)
			} else {
				a.put(x, bar.Y, 1, "▎", style.Foreground(a.colors.border))
			}
		}
		n := 0
		if e.special == "settings" {
			gw := text.Width(settingsGlyph, 4)
			if max(0, tw-6) >= gw+1 {
				gStyle := style
				if active {
					gStyle = style.Foreground(a.accent.GetForeground())
				}
				a.put(x+2, bar.Y, gw, settingsGlyph, gStyle)
				n = gw + 1
			}
		} else {
			n = a.drawTabFileIcon(x+2, bar.Y, max(0, tw-6), path(e), false, false, style)
		}
		labelStyle := style
		if d != nil && d == a.preview {
			labelStyle = stylePreviewTab(labelStyle, a.colors.muted, font)
		}
		a.put(x+2+n, bar.Y, max(0, tw-6-n), fitLabel(name(e), max(0, tw-6-n)), labelStyle)
		if d != nil && d.Dirty() && tw >= 6 {
			a.put(x+tw-4, bar.Y, 1, "•", style.Foreground(a.accent.GetForeground()))
		}
		if tw >= 4 {
			a.put(x+tw-2, bar.Y, 1, "×", style.Foreground(a.colors.muted))
		}
		hitRect := rect{x, bar.Y, tw, 1}
		a.registerPaneTab(paneTabHit{rect: hitRect, PaneID: paneID, Doc: d, Special: e.special})
		x += tw
	}
	if overflowRight && endX > bar.X {
		a.put(endX-1, bar.Y, 1, "›", a.chrome.Foreground(a.colors.muted))
	}
}

func (a *App) toggleZenMode() {
	if !a.zen {
		a.releaseTerminalMouseDrag()
		a.clearTerminalSelectDrag()
		a.zen = true
		a.zenSavedSidebar = a.sidebar
		a.zenSavedPanel = a.panelVisible
		a.sidebar = false
		a.panelVisible = false
		if sidebarFocus(a.focus) || a.focus == "terminal" || a.focus == "problems" {
			a.focus = a.activeEditorPaneFocus()
		}
		a.notify("Zen Mode enabled · Ctrl+K Z to exit")
		return
	}
	a.zen = false
	a.sidebar = a.zenSavedSidebar
	a.panelVisible = a.zenSavedPanel
	a.notify("Zen Mode disabled")
}

func (a *App) diagnosticCounts() (errors, warnings int) {
	for _, list := range a.diagnostics {
		for _, d := range list.Diagnostics {
			switch normalizeSeverity(d.Severity) {
			case 1:
				errors++
			case 2:
				warnings++
			}
		}
	}
	return errors, warnings
}

func selectionStatusSummary(v *editor.View) string {
	if v == nil || v.Doc == nil || len(v.Selections) == 0 {
		return ""
	}
	b := v.Doc.Buffer
	nCursors := len(v.Selections)
	totalChars := 0
	totalBytes := 0
	for _, sel := range v.Selections {
		lo, hi := sel.Range()
		if hi <= lo {
			continue
		}
		segBytes := hi - lo
		totalBytes += segBytes
		if totalBytes <= 64*1024 {
			totalChars += utf8.RuneCountInString(b.Slice(lo, hi))
		} else {
			totalChars += segBytes
		}
	}
	if nCursors > 1 {
		if totalChars > 0 {
			return fmt.Sprintf("%d cursors, %d chars", nCursors, totalChars)
		}
		return fmt.Sprintf("%d cursors", nCursors)
	}
	if totalChars == 0 {
		return ""
	}
	lo, hi := v.Selections[0].Range()
	startRow, _ := b.Position(lo)
	endRow, _ := b.Position(hi)
	if hi > lo && hi == b.LineStart(endRow) {
		endRow--
	}
	lines := max(1, endRow-startRow+1)
	charLabel := fmt.Sprintf("%d chars", totalChars)
	if totalChars == 1 {
		charLabel = "1 char"
	}
	if lines > 1 {
		return fmt.Sprintf("%d lines, %s", lines, charLabel)
	}
	return charLabel
}

func (a *App) drawStatus(width, y int) {
	style := a.chrome
	a.fill(rect{0, y, width, 1}, style)
	zenEditor := a.zen && !a.comparing()

	hintBtnLabel := ""
	if !zenEditor {
		switch {
		case width >= 52:
			hintBtnLabel = " Hints "
		case width >= 38:
			if a.effectiveActivityIcons() == "ascii" {
				hintBtnLabel = " i "
			} else {
				hintBtnLabel = " ⓘ "
			}
		}
	}
	hintBtnW := text.Width(hintBtnLabel, 4)
	rightLimit := width - 1
	hintBtnX := 0
	if hintBtnW > 0 {
		hintBtnX = width - 1 - hintBtnW
		rightLimit = hintBtnX - 1
	}

	branch := a.git.Branch
	if branch == "" {
		branch = "workspace"
	}
	fullRight := a.status()
	var compactRight string
	if a.comparing() {
		fullRight = fmt.Sprintf("+%d / −%d lines   Read-only diff", a.comparison.Added, a.comparison.Removed)
		compactRight = "Read-only diff"
	} else {
		v := a.view()
		row, col := v.Doc.Buffer.Position(v.Head())
		compactRight = positionLabel(row, text.Column(v.Doc.Buffer.Line(row), col, a.docTabSize(v.Doc)))
		if summary := selectionStatusSummary(v); summary != "" {
			compactRight += " · " + summary
		}
	}
	right := fullRight
	if text.Width(right, 4) > rightLimit-20 {
		right = compactRight
	}
	right = fitLabel(right, max(0, rightLimit-1))
	rightX := max(1, rightLimit-text.Width(right, 4))

	focus := strings.ToUpper(a.focus)
	switch a.focus {
	case "editor":
		if a.preview != nil && a.view().Doc == a.preview {
			focus = "PREVIEW"
		}
	case "gitMessage":
		focus = "COMMIT"
	case "gitFilter":
		focus = "GIT FILTER"
	case "searchInput":
		focus = "SEARCH"
	case "tree":
		focus = "EXPLORER"
	case "filter":
		focus = "FILE FILTER"
	case "terminal":
		switch {
		case a.activeTerminalSelectMode() && a.activeTerminalShortcutsDisabled():
			focus = "TERMINAL (SELECT · KEYS OFF)"
		case a.activeTerminalSelectMode():
			focus = "TERMINAL (SELECT)"
		case a.activeTerminalShortcutsDisabled():
			focus = "TERMINAL (KEYS OFF)"
		}
	}
	branchIcon := ""
	branchPrefix := "git: "
	if a.effectiveActivityIcons() != "ascii" {
		branchIcon = a.actionIcon("git.branches", "Branches")
		branchPrefix = branchIcon + iconGap(branchIcon)
	}
	left := branchPrefix + branch + "   " + focus
	if a.zen {
		left += "   ZEN"
	}
	if !a.cfg.MouseCapture {
		left += "   MOUSE OFF"
	}
	leftX := 1
	if a.readOnly {
		roLabel := "READ-ONLY"
		roW := text.Width(roLabel, 4)
		if leftX+roW < rightX-1 {
			a.put(leftX, y, roW, roLabel, style.Foreground(a.colors.warning).Bold(true))
			a.registerButton(button{rect: rect{leftX, y, roW, 1}, Command: "workspace.trust", Hint: "Read-Only workspace · click to trust and enable editing"})
			leftX += roW + 2
		}
	} else if !a.comparing() && a.isActivePreview() {
		roLabel := "READ-ONLY"
		roW := text.Width(roLabel, 4)
		if leftX+roW < rightX-1 {
			a.put(leftX, y, roW, roLabel, style.Foreground(a.colors.warning).Bold(true))
			a.registerButton(button{rect: rect{leftX, y, roW, 1}, Command: "file.editPreview", Hint: "Read-only preview · click here, the file, or the tab again to edit"})
			leftX += roW + 2
		}
	}
	if a.copyMode {
		cmLabel := " COPY MODE "
		cmW := text.Width(cmLabel, 4)
		if leftX+cmW < rightX-1 {
			cmStyle := style.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
			if a.usesTerminalPalette() {
				cmStyle = style.Foreground(a.accent.GetForeground()).Reverse(true).Bold(true)
			}
			a.put(leftX, y, cmW, cmLabel, cmStyle)
			a.registerButton(button{rect: rect{leftX, y, cmW, 1}, Command: "view.copyMode", Hint: "Copy Mode active · Drag inside content boxes to select & copy · click or " + a.copyModeToggleHint() + " / Esc to exit"})
			leftX += cmW + 1
		}
		shLabel := " SHEET "
		shW := text.Width(shLabel, 4)
		if leftX+shW < rightX-1 {
			shStyle := style.Foreground(a.accent.GetForeground()).Bold(true)
			a.put(leftX, y, shW, shLabel, shStyle)
			a.registerButton(button{rect: rect{leftX, y, shW, 1}, Command: "view.copySheet", Hint: "Open Native Copy Sheet for clean browser drag-select (" + a.copySheetToggleHint() + " or n)"})
			leftX += shW + 1
		}
	}
	if a.maximizedPaneID != 0 {
		zLabel := "ZOOM"
		zW := text.Width(zLabel, 4)
		if leftX+zW < rightX-1 {
			a.put(leftX, y, zW, zLabel, style.Foreground(a.accent.GetForeground()).Bold(true))
			a.registerButton(button{rect: rect{leftX, y, zW, 1}, Command: "view.paneMaximize", Hint: "Pane maximized · click or Ctrl+K M to restore split layout"})
			leftX += zW + 2
		}
	} else if a.collapsedPaneCount > 0 {
		visN := len(a.visiblePanes())
		pLabel := fmt.Sprintf("%d/%d PANES", visN, visN+a.collapsedPaneCount)
		if leftX+text.Width(pLabel, 4) >= rightX-1 {
			pLabel = fmt.Sprintf("%d/%d", visN, visN+a.collapsedPaneCount)
		}
		pW := text.Width(pLabel, 4)
		if leftX+pW < rightX-1 {
			a.put(leftX, y, pW, pLabel, style.Foreground(a.accent.GetForeground()).Bold(true))
			a.registerButton(button{rect: rect{leftX, y, pW, 1}, Command: "view.other", Hint: "Some panes collapsed on narrow screen · click or Ctrl+K Ctrl+O to switch pane"})
			leftX += pW + 2
		}
	}
	leftAvail := max(0, rightX-leftX-2)
	leftShown := fitLabel(left, leftAvail)
	a.put(leftX, y, leftAvail, leftShown, style.Foreground(a.colors.muted))
	if branchIcon != "" && strings.HasPrefix(leftShown, branchIcon) && leftAvail > 0 {
		iconW := text.Width(branchIcon, 4)
		a.put(leftX, y, min(iconW, leftAvail), branchIcon, style.Foreground(a.colors.folder))
	}
	if a.git.Root != "" && leftAvail > 6 {
		branchWidth := min(text.Width(branchPrefix+branch, 4), leftAvail)
		a.registerButton(button{rect: rect{leftX, y, branchWidth, 1}, Command: "git.branches", Hint: "Manage Git branches", Disabled: a.gitBusy})
	}
	badgeX := leftX + text.Width(leftShown, 4) + 2
	if errCount, warnCount := a.diagnosticCounts(); errCount > 0 || warnCount > 0 {
		errPart, warnPart := "", ""
		errW, warnW, gapW := 0, 0, 0
		errPrefix, warnPrefix := "✕ ", "⚠ "
		if a.effectiveActivityIcons() == "ascii" {
			errPrefix, warnPrefix = "E ", "W "
		}
		if errCount > 0 {
			errPart = errPrefix + strconv.Itoa(errCount)
			errW = text.Width(errPart, 4)
		}
		if warnCount > 0 {
			warnPart = warnPrefix + strconv.Itoa(warnCount)
			warnW = text.Width(warnPart, 4)
		}
		if errW > 0 && warnW > 0 {
			gapW = 2
		}
		diagW := errW + gapW + warnW
		if diagW > 0 && badgeX+diagW < rightX-1 {
			dx := badgeX
			if errW > 0 {
				a.put(dx, y, errW, errPart, style.Foreground(a.colors.danger).Bold(true))
				dx += errW + gapW
			}
			if warnW > 0 {
				a.put(dx, y, warnW, warnPart, style.Foreground(a.colors.warning))
			}
			a.registerButton(button{rect: rect{badgeX, y, diagW, 1}, Command: "view.problems", Hint: "Diagnostics; click to open Problems"})
			badgeX += diagW + 2
		}
	}
	statusRightX := rightX
	if prog := a.lspProgressLabel(); prog != "" && statusRightX-badgeX >= 10 {
		progAvail := statusRightX - badgeX - 2
		progShown := fitLabel(prog, progAvail)
		a.put(badgeX, y, progAvail, progShown, style.Foreground(a.colors.info))
		badgeX += text.Width(progShown, 4) + 2
	}

	// When the dedicated bottom hint bar is hidden, active notifications get
	// priority in the status bar middle area, compacting or yielding right-side
	// cursor/encoding info temporarily if needed so messages remain readable.
	activeMsg := !a.showHintBar() && a.message != "" && time.Now().Before(a.messageUntil)
	if activeMsg {
		needEnd := badgeX + text.Width(a.message, 4) + 2
		if needEnd > rightX {
			cRight := fitLabel(compactRight, max(0, rightLimit-1))
			cX := max(1, rightLimit-text.Width(cRight, 4))
			if cX > rightX {
				right = cRight
				rightX = cX
			}
			if needEnd > rightX {
				right = ""
				rightX = rightLimit
			}
		}
	}

	if right != "" && rightX >= badgeX && rightX < rightLimit {
		a.put(rightX, y, rightLimit-rightX, right, style)
	}

	if hintBtnW > 0 && hintBtnX > badgeX {
		hintBtnStyle := style.Foreground(a.colors.muted)
		hovered := a.hoverCommand == "view.hintBar"
		if a.cfg.ShowHintBar {
			hintBtnStyle = style.Foreground(a.accent.GetForeground()).Bold(true)
			if hovered {
				if a.usesTerminalPalette() {
					hintBtnStyle = hintBtnStyle.Reverse(true)
				} else {
					hintBtnStyle = hintBtnStyle.Background(a.colors.hover)
				}
			}
		} else if hovered {
			if a.usesTerminalPalette() {
				hintBtnStyle = style.Foreground(a.base.GetForeground()).Bold(true)
			} else {
				hintBtnStyle = style.Background(a.colors.hover).Foreground(a.base.GetForeground())
			}
		}
		hintBtnHint := "Show bottom hint bar"
		if a.cfg.ShowHintBar {
			hintBtnHint = "Hide bottom hint bar"
		}
		a.put(hintBtnX, y, hintBtnW, hintBtnLabel, hintBtnStyle)
		a.registerButton(button{rect: rect{hintBtnX, y, hintBtnW, 1}, Command: "view.hintBar", Hint: hintBtnHint})
	}

	if !a.showHintBar() {
		avail := rightLimit - badgeX
		if right != "" {
			avail = rightX - 2 - badgeX
		}
		if avail > 0 {
			if activeMsg {
				a.put(badgeX, y, avail, fitLabel(a.message, avail), style.Foreground(a.accent.GetForeground()))
			} else if a.hoverHint != "" {
				a.put(badgeX, y, avail, fitLabel(a.hoverHint, avail), style.Foreground(a.colors.muted))
			}
		}
	}
}

// wrapText wraps s into lines that each fit within maxWidth display cells,
// preserving grapheme clusters and breaking cleanly on spaces or wide glyphs.
func wrapText(s string, maxWidth int) []string {
	if maxWidth <= 0 {
		return nil
	}
	if s == "" {
		return []string{""}
	}
	var lines []string
	for _, para := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if para == "" {
			lines = append(lines, "")
			continue
		}
		var cur strings.Builder
		curW := 0
		lastSpaceIdx := -1
		lastSpaceW := 0
		g := uniseg.NewGraphemes(para)
		for g.Next() {
			ch := g.Str()
			if ch == "\t" {
				ch = " "
			}
			w := max(1, g.Width())
			if curW+w > maxWidth && curW > 0 {
				textSoFar := cur.String()
				if lastSpaceIdx > 0 && curW-lastSpaceW < maxWidth/2+4 {
					lines = append(lines, strings.TrimRight(textSoFar[:lastSpaceIdx], " "))
					rem := strings.TrimLeft(textSoFar[lastSpaceIdx:], " ")
					cur.Reset()
					cur.WriteString(rem)
					curW = text.Width(rem, 4)
				} else {
					lines = append(lines, strings.TrimRight(textSoFar, " "))
					cur.Reset()
					curW = 0
				}
				lastSpaceIdx = -1
				lastSpaceW = 0
				if ch == " " && curW == 0 {
					continue
				}
			}
			if ch == " " {
				lastSpaceIdx = cur.Len()
				lastSpaceW = curW
			}
			cur.WriteString(ch)
			curW += w
		}
		if cur.Len() > 0 || len(lines) == 0 {
			lines = append(lines, strings.TrimRight(cur.String(), " "))
		}
	}
	return lines
}
