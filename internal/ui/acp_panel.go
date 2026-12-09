package ui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

// reserveACPPanelWidth carves out the right-docked ACP Agent panel from the
// available work area width, returning the remaining width for editor/terminal panes.
func (a *App) reserveACPPanelWidth(startX, topY, availW, workH int) int {
	if a.acp == nil || !a.acp.open || availW < acpMinPanelWidth+20 {
		if a.acp != nil {
			a.acp.panelRect = rect{}
			a.acp.dividerRect = rect{}
			a.acp.headerRect = rect{}
			a.acp.bodyRect = rect{}
			a.acp.composerRect = rect{}
			a.acp.inputRect = rect{}
		}
		return availW
	}
	st := a.acp
	if st.maximized {
		st.dividerRect = rect{}
		st.panelRect = rect{startX, topY, availW, workH}
		a.layoutACPSubRects(st)
		return 0
	}
	pw := st.width
	if pw <= 0 {
		pw = availW * acpDefaultPanelWidthPct / 100
	}
	pw = max(acpMinPanelWidth, min(pw, availW-20))
	workW := availW - pw - 1
	st.dividerRect = rect{startX + workW, topY, 1, workH}
	st.panelRect = rect{startX + workW + 1, topY, pw, workH}
	a.layoutACPSubRects(st)
	return workW
}

func (a *App) layoutACPSubRects(st *acpState) {
	r := st.panelRect
	if r.W <= 0 || r.H < 6 {
		st.headerRect, st.bodyRect, st.composerRect, st.inputRect = rect{}, rect{}, rect{}, rect{}
		return
	}
	st.headerRect = rect{r.X, r.Y, r.W, 2}
	inputLines := max(1, min(4, strings.Count(st.input, "\n")+1))
	composerH := inputLines + 2 // chips row + input lines + action hint row
	if composerH > r.H/2 {
		composerH = max(3, r.H/2)
	}
	bodyH := max(1, r.H-st.headerRect.H-composerH)
	st.bodyRect = rect{r.X, r.Y + st.headerRect.H, r.W, bodyH}
	st.composerRect = rect{r.X, st.bodyRect.Y + st.bodyRect.H, r.W, composerH}
	st.inputRect = rect{st.composerRect.X + 1, st.composerRect.Y + 1, max(1, st.composerRect.W-2), max(1, composerH-2)}
}

func (a *App) drawACPPanel() {
	if a.acp == nil || !a.acp.open || a.acp.panelRect.W <= 0 {
		return
	}
	st := a.acp
	r := st.panelRect
	if st.dividerRect.W > 0 {
		divStyle := a.base.Foreground(a.colors.border)
		if a.drag == "acpDivider" {
			divStyle = a.accent
		}
		for y := st.dividerRect.Y; y < st.dividerRect.Y+st.dividerRect.H; y++ {
			a.put(st.dividerRect.X, y, 1, "│", divStyle)
		}
	}
	a.fill(r, a.base)

	// --- Header (2 rows) ---
	hr := st.headerRect
	a.fill(hr, a.chrome)
	focused := a.focus == "acp" || a.focus == "acpInput"
	if focused {
		a.put(hr.X, hr.Y, 1, "▎", a.accent.Background(a.chrome.GetBackground()).Bold(true))
	}
	title := st.agentName
	if title == "" {
		title = "ACP Agent"
	}
	if st.modes != nil && st.modes.CurrentModeID != "" {
		title += " · " + st.modes.CurrentModeID
	}
	badgeText, badgeStyle := acpStatusBadgeStyle(a, st)
	badgeW := text.Width(badgeText, 4)
	titleMax := max(0, hr.W-badgeW-3)
	a.put(hr.X+1, hr.Y, titleMax, fitLabel(title, titleMax), styleChromeHeading(a.accent.Background(a.chrome.GetBackground()), a.fontDisplay()))
	if badgeW > 0 && hr.W > badgeW+4 {
		a.put(hr.X+hr.W-1-badgeW, hr.Y, badgeW, badgeText, badgeStyle)
	}

	// Row 2: Action buttons.
	bx := hr.X + 1
	addBtn := func(lbl, cmd, hint string, active bool) {
		bw := text.Width(lbl, 4) + 2
		if bx+bw > hr.X+hr.W-1 {
			return
		}
		a.drawButton(bx, hr.Y+1, lbl, cmd, hint, active)
		bx += bw + 1
	}
	addBtn("Agent", "acp.chooseAgent", "Select or switch coding agent (Native / ACP)", false)
	if isNativeAgentID(st.agentID) {
		addBtn("Cfg", "agent.configureNative", "Configure SunBook Native Agent (Provider / Model / API Key)", false)
	}
	addBtn("New", "acp.newSession", "Start a fresh agent session", false)
	if st.turnActive {
		addBtn("Stop", "acp.cancel", "Cancel current agent turn (Esc)", true)
	}
	if st.modes != nil && len(st.modes.AvailableModes) > 0 {
		addBtn("Mode", "acp.mode", "Switch ACP session mode", false)
	}
	if sum := a.reviewSummary(); sum.PendingFiles > 0 {
		addBtn(fmt.Sprintf("Review(%d)", sum.PendingFiles), "review.open", "Open multi-file Agent Diff Review", true)
	}
	addBtn("×", "acp.close", "Hide ACP panel (Ctrl+Shift+A)", false)

	// --- Transcript Body ---
	br := st.bodyRect
	contentW := max(1, br.W-2)
	if br.W > 1 {
		contentW = max(1, br.W-3) // leave 1 col padding + 1 col scrollbar
	}
	type renderedRow struct {
		line     markdownLine
		block    *acpTranscriptBlock
		blockIdx int
		rowInBlk int
	}
	var allRows []renderedRow
	st.blockHits = st.blockHits[:0]
	st.chipHits = st.chipHits[:0]
	if len(st.blocks) == 0 {
		muted := a.base.Foreground(a.colors.muted)
		allRows = append(allRows,
			renderedRow{line: markdownLine{{Text: "SunBook Agent Panel (Native Harness + ACP)", Style: &muted}}, blockIdx: -1},
			renderedRow{line: markdownLine{{Text: "Type a prompt below, @ to attach files/diagnostics, / for commands,", Style: &muted}}, blockIdx: -1},
			renderedRow{line: markdownLine{{Text: "or click Agent to pick SunBook Native / Claude / Gemini / Codex.", Style: &muted}}, blockIdx: -1},
		)
	} else {
		for bi, blk := range st.blocks {
			bLines := a.renderACPBlockLines(blk, contentW)
			for ri, ml := range bLines {
				allRows = append(allRows, renderedRow{line: ml, block: blk, blockIdx: bi, rowInBlk: ri})
			}
		}
	}
	st.totalLines = len(allRows)
	maxTop := max(0, st.totalLines-br.H)
	if st.autoFollow {
		st.scrollTop = maxTop
	} else {
		st.scrollTop = max(0, min(st.scrollTop, maxTop))
	}

	var curHit *acpBlockHit
	for rowIdx := 0; rowIdx < br.H && st.scrollTop+rowIdx < len(allRows); rowIdx++ {
		rr := allRows[st.scrollTop+rowIdx]
		y := br.Y + rowIdx
		rowBg := a.base
		if a.focus == "acp" && rr.blockIdx >= 0 && rr.blockIdx == st.selectedBlock && rr.rowInBlk == 0 {
			rowBg = a.base.Background(a.colors.selection)
			a.fill(rect{br.X + 1, y, contentW, 1}, rowBg)
		}
		a.drawMarkdownLine(br.X+1, y, contentW, rr.line, rowBg)
		if rr.block != nil && (rr.block.Kind == acpBlockThought || rr.block.Kind == acpBlockToolCall) {
			action := "toggle"
			path := ""
			lineNo := 0
			if rr.block.Kind == acpBlockToolCall && !rr.block.Collapsed && rr.rowInBlk > 0 {
				locIdx := rr.rowInBlk - 1
				if locIdx >= 0 && locIdx < len(rr.block.Locations) {
					action = "jump"
					path = rr.block.Locations[locIdx].Path
					if rr.block.Locations[locIdx].Line != nil {
						lineNo = *rr.block.Locations[locIdx].Line
					}
				} else if len(rr.block.DiffPaths) > 0 {
					action = "review"
					path = rr.block.DiffPaths[0]
				}
			}
			if curHit == nil || curHit.Block != rr.block || curHit.Action != action || curHit.Path != path || curHit.Line != lineNo {
				st.blockHits = append(st.blockHits, acpBlockHit{
					Y0: y, Y1: y, Block: rr.block, Action: action, Path: path, Line: lineNo,
				})
				curHit = &st.blockHits[len(st.blockHits)-1]
			} else {
				curHit.Y1 = y
			}
		} else {
			curHit = nil
		}
	}
	if !st.autoFollow && st.scrollTop < maxTop && br.H > 1 {
		notice := " ↓ New output (End) "
		nw := text.Width(notice, 4)
		if nw < br.W-2 {
			a.put(br.X+br.W-nw-2, br.Y+br.H-1, nw, notice, a.chrome.Background(a.colors.raised).Foreground(a.accent.GetForeground()))
		}
	}
	a.drawContentScrollbar(br, &st.scrollTop, st.totalLines, "acp", 0)

	// --- Composer (Bottom) ---
	cr := st.composerRect
	a.fill(cr, a.chrome)
	// Row 0: Context Chips bar (clickable to toggle/remove).
	chips := a.activeACPChips()
	cx := cr.X + 1
	if len(chips) == 0 {
		a.put(cx, cr.Y, cr.W-2, fitLabel("Context: none (type @ to attach · click to toggle file)", cr.W-2), a.chrome.Foreground(a.colors.muted))
	} else {
		chipStyle := a.chrome.Background(a.colors.raised).Foreground(a.accent.GetForeground())
		for _, ch := range chips {
			tag := " " + ch.Label + " × "
			tw := text.Width(tag, 4)
			if cx+tw > cr.X+cr.W-1 {
				break
			}
			a.put(cx, cr.Y, tw, tag, chipStyle)
			st.chipHits = append(st.chipHits, acpChipHit{X0: cx, X1: cx + tw, Y: cr.Y, Chip: ch})
			cx += tw + 1
		}
	}

	// Input lines.
	ir := st.inputRect
	inputBg := a.base.Background(a.colors.inset)
	a.fill(ir, inputBg)
	if st.input == "" {
		a.put(ir.X, ir.Y, ir.W, fitLabel("Ask agent… (@ context · Enter send · Ctrl+J newline)", ir.W), inputBg.Foreground(a.colors.muted))
	} else {
		inLines := strings.Split(st.input, "\n")
		curRow, curCol := byteOffsetToLineCol(st.input, st.inputCursor)
		if curRow < st.inputScroll {
			st.inputScroll = curRow
		}
		if curRow >= st.inputScroll+ir.H {
			st.inputScroll = curRow - ir.H + 1
		}
		for i := 0; i < ir.H && st.inputScroll+i < len(inLines); i++ {
			line := inLines[st.inputScroll+i]
			a.put(ir.X, ir.Y+i, ir.W, fitLabel(line, ir.W), inputBg)
		}
		if a.focus == "acpInput" && a.modal == nil && !(acpPermissionOverlay{}).Active(a) {
			visRow := curRow - st.inputScroll
			if visRow >= 0 && visRow < ir.H {
				visCol := min(ir.W-1, text.Width(inLines[curRow][:min(curCol, len(inLines[curRow]))], 4))
				a.screen.ShowCursor(ir.X+visCol, ir.Y+visRow)
			}
		}
	}
	if st.input == "" && a.focus == "acpInput" && a.modal == nil && !(acpPermissionOverlay{}).Active(a) {
		a.screen.ShowCursor(ir.X, ir.Y)
	}

	// Composer footer row.
	footer := "Enter Send · Ctrl+J Newline · @ Context · / Cmds · Tab Scroll · Esc Editor"
	if st.turnActive {
		footer = "Agent working… · Esc Cancel turn · Tab Scroll transcript"
	}
	if strip := formatNativeTelemetryStrip(st); strip != "" {
		footer = strip + " · " + footer
	}
	a.put(cr.X+1, cr.Y+cr.H-1, cr.W-2, fitLabel(footer, cr.W-2), a.chrome.Foreground(a.colors.muted))

	// Draw @mention / /slash popup above composer if open.
	if st.mentionOpen && len(st.mentionItems) > 0 {
		a.drawACPMentionPopup(st)
	}
}

func (a *App) drawACPMentionPopup(st *acpState) {
	items := st.mentionItems
	ph := min(len(items)+2, max(3, st.bodyRect.H))
	pw := min(st.composerRect.W-2, 56)
	px := st.composerRect.X + 1
	py := max(st.headerRect.Y+st.headerRect.H, st.composerRect.Y-ph)
	mr := rect{px, py, pw, ph}
	st.mentionRect = mr
	a.fill(mr, a.chrome)
	hdr := " Attach Context (@) "
	if st.mentionTrigger == '/' {
		hdr = " Agent Commands (/) "
	}
	a.put(mr.X+1, mr.Y, mr.W-2, fitLabel(hdr, mr.W-2), a.chrome.Foreground(a.accent.GetForeground()).Bold(true))
	vis := max(0, mr.H-2)
	for i := 0; i < vis && i < len(items); i++ {
		it := items[i]
		rowStyle := a.chrome
		if i == st.mentionSelected {
			rowStyle = a.chrome.Background(a.colors.selection).Foreground(a.accent.GetForeground()).Bold(true)
		}
		a.fill(rect{mr.X + 1, mr.Y + 1 + i, mr.W - 2, 1}, rowStyle)
		line := it.Label
		if it.Detail != "" {
			line += "  " + it.Detail
		}
		a.put(mr.X+1, mr.Y+1+i, mr.W-2, fitLabel(line, mr.W-2), rowStyle)
	}
}

func (a *App) acpInputKey(e *tcell.EventKey, name string) {
	st := a.ensureACP()
	if st.mentionOpen {
		switch name {
		case "up":
			st.mentionSelected = (st.mentionSelected - 1 + len(st.mentionItems)) % len(st.mentionItems)
			return
		case "down":
			st.mentionSelected = (st.mentionSelected + 1) % len(st.mentionItems)
			return
		case "enter", "tab":
			if a.acceptACPMention() {
				return
			}
		case "escape":
			st.mentionOpen = false
			return
		}
	}

	switch name {
	case "escape":
		if st.turnActive {
			a.cancelACPTurn()
			return
		}
		a.focus = a.activeEditorPaneFocus()
		return
	case "tab":
		a.focus = "acp"
		return
	case "enter":
		a.sendACPPrompt()
		return
	case "ctrl+j", "shift+enter":
		a.acpInsertText("\n")
		return
	case "backspace", "backspace2":
		if st.inputCursor > 0 {
			prev := prevRuneOffset(st.input, st.inputCursor)
			st.input = st.input[:prev] + st.input[st.inputCursor:]
			st.inputCursor = prev
			a.updateACPMentionState()
		} else if len(st.pinnedChips) > 0 {
			st.pinnedChips = st.pinnedChips[:len(st.pinnedChips)-1]
		}
		return
	case "delete":
		if st.inputCursor < len(st.input) {
			next := nextRuneOffset(st.input, st.inputCursor)
			st.input = st.input[:st.inputCursor] + st.input[next:]
			a.updateACPMentionState()
		}
		return
	case "left":
		if st.inputCursor > 0 {
			st.inputCursor = prevRuneOffset(st.input, st.inputCursor)
			a.updateACPMentionState()
		}
		return
	case "right":
		if st.inputCursor < len(st.input) {
			st.inputCursor = nextRuneOffset(st.input, st.inputCursor)
			a.updateACPMentionState()
		}
		return
	case "home", "ctrl+a":
		st.inputCursor = 0
		a.updateACPMentionState()
		return
	case "end", "ctrl+e":
		st.inputCursor = len(st.input)
		a.updateACPMentionState()
		return
	case "ctrl+u":
		st.input = ""
		st.inputCursor = 0
		st.mentionOpen = false
		return
	case "ctrl+v":
		a.readClipboard()
		return
	case "pageup":
		st.autoFollow = false
		st.scrollTop = max(0, st.scrollTop-max(1, st.bodyRect.H-2))
		return
	case "pagedown":
		maxTop := max(0, st.totalLines-max(1, st.bodyRect.H))
		st.scrollTop = min(maxTop, st.scrollTop+max(1, st.bodyRect.H-2))
		if st.scrollTop >= maxTop {
			st.autoFollow = true
		}
		return
	}

	if e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 && e.Str() != "" {
		a.acpInsertText(e.Str())
	}
}

func (a *App) acpInsertText(s string) {
	st := a.ensureACP()
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	if st.inputCursor < 0 {
		st.inputCursor = 0
	}
	if st.inputCursor > len(st.input) {
		st.inputCursor = len(st.input)
	}
	st.input = st.input[:st.inputCursor] + s + st.input[st.inputCursor:]
	st.inputCursor += len(s)
	a.updateACPMentionState()
}

func (a *App) acpTranscriptKey(name string) {
	st := a.ensureACP()
	page := max(1, st.bodyRect.H-2)
	maxTop := max(0, st.totalLines-max(1, st.bodyRect.H))
	switch name {
	case "escape":
		if st.turnActive {
			a.cancelACPTurn()
			return
		}
		a.focus = a.activeEditorPaneFocus()
	case "i":
		a.focus = "acpInput"
	case "tab":
		if !a.cycleACPSelectedBlock(1) {
			a.focus = "acpInput"
		}
	case "backtab", "shift+tab":
		if !a.cycleACPSelectedBlock(-1) {
			a.focus = "acpInput"
		}
	case "up", "k":
		st.autoFollow = false
		st.scrollTop = max(0, st.scrollTop-1)
	case "down", "j":
		st.scrollTop = min(maxTop, st.scrollTop+1)
		if st.scrollTop >= maxTop {
			st.autoFollow = true
		}
	case "pageup":
		st.autoFollow = false
		st.scrollTop = max(0, st.scrollTop-page)
	case "pagedown":
		st.scrollTop = min(maxTop, st.scrollTop+page)
		if st.scrollTop >= maxTop {
			st.autoFollow = true
		}
	case "home":
		st.autoFollow = false
		st.scrollTop = 0
	case "end":
		st.scrollTop = maxTop
		st.autoFollow = true
	case "enter", "space":
		// Toggle collapse (or jump/open review on expanded tool card) for the selected
		// collapsible block, falling back to the latest thought/tool block.
		var target *acpTranscriptBlock
		if st.selectedBlock >= 0 && st.selectedBlock < len(st.blocks) {
			b := st.blocks[st.selectedBlock]
			if b.Kind == acpBlockThought || b.Kind == acpBlockToolCall {
				target = b
			}
		}
		if target == nil {
			for i := len(st.blocks) - 1; i >= 0; i-- {
				b := st.blocks[i]
				if b.Kind == acpBlockThought || b.Kind == acpBlockToolCall {
					target = b
					st.selectedBlock = i
					break
				}
			}
		}
		if target != nil {
			if name == "enter" && !target.Collapsed && target.Kind == acpBlockToolCall {
				if len(target.Locations) > 0 && target.Locations[0].Path != "" {
					lineNo := 0
					if target.Locations[0].Line != nil {
						lineNo = max(0, *target.Locations[0].Line-1)
					}
					a.jump(target.Locations[0].Path, lineNo, 0)
					return
				}
				if len(target.DiffPaths) > 0 {
					a.openAgentReview()
					return
				}
			}
			target.Collapsed = !target.Collapsed
			target.Rev++
		}
	case "d":
		a.openAgentReview()
	case "r":
		a.restartACPSession()
	}
}

func (a *App) cycleACPSelectedBlock(dir int) bool {
	st := a.ensureACP()
	var indices []int
	for i, b := range st.blocks {
		if b.Kind == acpBlockThought || b.Kind == acpBlockToolCall {
			indices = append(indices, i)
		}
	}
	if len(indices) == 0 {
		st.selectedBlock = -1
		return false
	}
	curPos := -1
	for i, bi := range indices {
		if bi == st.selectedBlock {
			curPos = i
			break
		}
	}
	if curPos < 0 {
		if dir > 0 {
			st.selectedBlock = indices[0]
		} else {
			st.selectedBlock = indices[len(indices)-1]
		}
	} else {
		nextPos := curPos + dir
		if nextPos < 0 || nextPos >= len(indices) {
			st.selectedBlock = -1
			return false
		}
		st.selectedBlock = indices[nextPos]
	}
	contentW := max(10, st.bodyRect.W-2)
	rowOffset := 0
	for i, b := range st.blocks {
		if i == st.selectedBlock {
			st.autoFollow = false
			if rowOffset < st.scrollTop {
				st.scrollTop = rowOffset
			} else if st.bodyRect.H > 0 && rowOffset >= st.scrollTop+st.bodyRect.H {
				st.scrollTop = max(0, rowOffset-st.bodyRect.H/2)
			}
			break
		}
		rowOffset += len(a.renderACPBlockLines(b, contentW))
	}
	return true
}

func (a *App) removeOrToggleACPChip(chip acpContextChip) {
	st := a.ensureACP()
	if chip.Pinned {
		for i, p := range st.pinnedChips {
			if p.Kind == chip.Kind && p.Path == chip.Path {
				st.pinnedChips = append(st.pinnedChips[:i], st.pinnedChips[i+1:]...)
				break
			}
		}
		a.invalidate()
		return
	}
	switch chip.Kind {
	case "file":
		st.attachActiveFile = false
	case "selection":
		st.attachSelection = false
	case "diagnostics":
		st.attachDiagnostics = false
	}
	a.invalidate()
}

func (a *App) acpMouse(x, y, wheel int, press, fresh bool) bool {
	if a.acp == nil || !a.acp.open || a.acp.panelRect.W <= 0 {
		return false
	}
	st := a.acp
	if st.dividerRect.W > 0 && st.dividerRect.contains(x, y) && fresh {
		a.drag = "acpDivider"
		return true
	}
	if st.mentionOpen && st.mentionRect.contains(x, y) {
		if fresh {
			idx := y - (st.mentionRect.Y + 1)
			if idx >= 0 && idx < len(st.mentionItems) {
				st.mentionSelected = idx
				a.acceptACPMention()
			}
		}
		return true
	}
	if !st.panelRect.contains(x, y) {
		return false
	}
	if st.composerRect.contains(x, y) {
		if fresh {
			if y == st.composerRect.Y {
				for _, hit := range st.chipHits {
					if x >= hit.X0 && x < hit.X1 {
						a.removeOrToggleACPChip(hit.Chip)
						return true
					}
				}
				if len(st.chipHits) == 0 {
					st.attachActiveFile = !st.attachActiveFile
					a.invalidate()
					return true
				}
			}
			a.focus = "acpInput"
		}
		return true
	}
	if st.bodyRect.contains(x, y) {
		if fresh {
			a.focus = "acp"
			for _, hit := range st.blockHits {
				if y >= hit.Y0 && y <= hit.Y1 {
					if hit.Action == "jump" && hit.Path != "" {
						a.jump(hit.Path, max(0, hit.Line-1), 0)
						return true
					}
					if hit.Action == "review" {
						a.openAgentReview()
						return true
					}
					hit.Block.Collapsed = !hit.Block.Collapsed
					hit.Block.Rev++
					return true
				}
			}
		}
		if wheel != 0 {
			maxTop := max(0, st.totalLines-max(1, st.bodyRect.H))
			next := max(0, min(maxTop, st.scrollTop+wheel))
			st.scrollTop = next
			st.autoFollow = next >= maxTop
		}
		return true
	}
	if fresh {
		a.focus = "acp"
	}
	_ = press
	return true
}

func (a *App) dragACPDivider(x int) {
	if a.acp == nil || !a.acp.open {
		return
	}
	w, _ := a.screen.Size()
	nextW := w - x - 1
	a.acp.width = max(acpMinPanelWidth, min(nextW, w-24))
}

func byteOffsetToLineCol(s string, off int) (int, int) {
	if off > len(s) {
		off = len(s)
	}
	line := strings.Count(s[:off], "\n")
	lastNL := strings.LastIndexByte(s[:off], '\n')
	if lastNL < 0 {
		return line, off
	}
	return line, off - lastNL - 1
}

func prevRuneOffset(s string, off int) int {
	if off <= 0 {
		return 0
	}
	off--
	for off > 0 && (s[off]&0xc0) == 0x80 {
		off--
	}
	return off
}

func nextRuneOffset(s string, off int) int {
	if off >= len(s) {
		return len(s)
	}
	off++
	for off < len(s) && (s[off]&0xc0) == 0x80 {
		off++
	}
	return off
}
