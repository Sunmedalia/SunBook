package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

type composerVisualLine struct {
	text      string
	startByte int
	endByte   int
}

func wrapComposerInput(input string, width int) []composerVisualLine {
	if width <= 2 {
		return []composerVisualLine{{text: input, startByte: 0, endByte: len(input)}}
	}
	if input == "" {
		return []composerVisualLine{{text: "", startByte: 0, endByte: 0}}
	}
	var out []composerVisualLine
	offset := 0
	for offset <= len(input) {
		nl := strings.IndexByte(input[offset:], '\n')
		lineEnd := len(input)
		hasNL := false
		if nl >= 0 {
			lineEnd = offset + nl
			hasNL = true
		}
		seg := input[offset:lineEnd]
		if seg == "" {
			out = append(out, composerVisualLine{text: "", startByte: offset, endByte: offset})
		} else {
			segOff := 0
			for segOff < len(seg) {
				rem := seg[segOff:]
				if text.Width(rem, 4) <= width {
					out = append(out, composerVisualLine{
						text:      rem,
						startByte: offset + segOff,
						endByte:   offset + len(seg),
					})
					break
				}
				cut := text.Offset(rem, width, 4)
				if cut <= 0 {
					cut = nextRuneOffset(rem, 0)
				}
				out = append(out, composerVisualLine{
					text:      rem[:cut],
					startByte: offset + segOff,
					endByte:   offset + segOff + cut,
				})
				segOff += cut
			}
		}
		if !hasNL {
			break
		}
		offset = lineEnd + 1
		if offset == len(input) {
			out = append(out, composerVisualLine{text: "", startByte: offset, endByte: offset})
			break
		}
	}
	if len(out) == 0 {
		out = append(out, composerVisualLine{})
	}
	return out
}

func composerCursorVisualPos(vis []composerVisualLine, input string, cursor int) (row int, col int) {
	if len(vis) == 0 {
		return 0, 0
	}
	cursor = max(0, min(cursor, len(input)))
	for i, vl := range vis {
		// Cursor falls on this visual line when within [startByte, endByte], preferring
		// the next line if another wrapped segment starts at the exact same byte (except end of logical line).
		if cursor >= vl.startByte && cursor <= vl.endByte {
			if cursor == vl.endByte && i+1 < len(vis) && vis[i+1].startByte == cursor {
				continue
			}
			return i, text.Width(input[vl.startByte:cursor], 4)
		}
	}
	last := vis[len(vis)-1]
	return len(vis) - 1, text.Width(last.text, 4)
}

// reserveACPPanelWidth carves out the right-docked ACP Agent panel from the
// available work area width, returning the remaining width for editor/terminal panes.
func (a *App) reserveACPPanelWidth(startX, topY, availW, workH int) int {
	if a.acp == nil || !a.acp.open || availW < acpMinPanelWidth+20 {
		if a.acp != nil {
			a.acp.panelRect = rect{}
			a.acp.dividerRect = rect{}
			a.acp.headerRect = rect{}
			a.acp.bodyRect = rect{}
			a.acp.activityRect = rect{}
			a.acp.composerRect = rect{}
			a.acp.inputRect = rect{}
			a.acp.blockHits = a.acp.blockHits[:0]
			a.acp.chipHits = a.acp.chipHits[:0]
			a.acp.quickHits = a.acp.quickHits[:0]
			a.acp.mentionRect = rect{}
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
		st.headerRect, st.bodyRect, st.activityRect, st.composerRect, st.inputRect = rect{}, rect{}, rect{}, rect{}, rect{}
		return
	}
	st.headerRect = rect{r.X, r.Y, r.W, 2}
	inW := max(4, r.W-3)
	vis := wrapComposerInput(st.input, inW)
	inputLines := max(1, min(6, len(vis)))
	chipsH := 0
	if len(a.activeACPChips()) > 0 {
		chipsH = 1
	}
	composerH := inputLines + chipsH + 1 // optional chips row + wrapped input lines + bottom control bar
	if composerH > r.H/2 {
		composerH = max(2+chipsH, r.H/2)
	}
	activityH := 0
	if st.turnActive && r.H >= 10 {
		activityH = 1
	}
	bodyH := max(1, r.H-st.headerRect.H-activityH-composerH)
	st.bodyRect = rect{r.X, r.Y + st.headerRect.H, r.W, bodyH}
	if activityH > 0 {
		st.activityRect = rect{r.X, st.bodyRect.Y + st.bodyRect.H, r.W, 1}
	} else {
		st.activityRect = rect{}
	}
	st.composerRect = rect{r.X, st.bodyRect.Y + st.bodyRect.H + activityH, r.W, composerH}
	st.inputRect = rect{st.composerRect.X + 2, st.composerRect.Y + chipsH, max(1, st.composerRect.W-3), max(1, composerH-chipsH-1)}
}

func (a *App) drawACPPanel() {
	if a.acp == nil || !a.acp.open || a.acp.panelRect.W <= 0 {
		return
	}
	st := a.acp
	r := st.panelRect
	st.blockHits = st.blockHits[:0]
	st.chipHits = st.chipHits[:0]
	st.quickHits = st.quickHits[:0]
	st.mentionRect = rect{}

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

	ascii := a.effectiveActivityIcons() == "ascii"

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
	badgeText, badgeStyle := acpStatusBadgeStyle(a, st)
	badgeW := text.Width(badgeText, 4)

	titleMax := max(0, hr.W-badgeW-3)
	titleStr := fitLabel(title, titleMax)
	a.put(hr.X+1, hr.Y, titleMax, titleStr, styleChromeHeading(a.accent.Background(a.chrome.GetBackground()), a.fontDisplay()))
	if badgeW > 0 && hr.W > badgeW+4 {
		a.put(hr.X+hr.W-1-badgeW, hr.Y, badgeW, badgeText, badgeStyle)
	}

	// Row 2: Action buttons (right-pin Maximize & Close so they stay accessible on narrow widths).
	maxGlyph := "⤢"
	if st.maximized {
		maxGlyph = "⤡"
	}
	if ascii {
		maxGlyph = "^"
		if st.maximized {
			maxGlyph = "v"
		}
	}
	closeLbl := "×"
	closeW := text.Width(closeLbl, 4) + 2
	maxW := text.Width(maxGlyph, 4) + 2
	rightBound := hr.X + hr.W - 1
	if hr.W > closeW+maxW+8 {
		closeX := rightBound - closeW
		maxX := closeX - 1 - maxW
		a.drawButton(maxX, hr.Y+1, maxGlyph, "acp.maximize", "Maximize / Restore Agent Panel", st.maximized)
		a.drawButton(closeX, hr.Y+1, closeLbl, "acp.close", "Hide Agent panel (Ctrl+Shift+A)", false)
		rightBound = maxX - 1
	}

	bx := hr.X + 1
	addBtn := func(lbl, cmd, hint string, active bool) {
		bw := text.Width(lbl, 4) + 2
		if bx+bw > rightBound {
			return
		}
		a.drawButton(bx, hr.Y+1, lbl, cmd, hint, active)
		bx += bw + 1
	}
	addBtn("Agent", "acp.chooseAgent", "Select or switch coding agent (Native / ACP)", false)
	if isNativeAgentID(st.agentID) {
		addBtn("Hist", "agent.sessions", "Browse & resume saved sessions (History)", false)
	}
	addBtn("New", "acp.newSession", "Start a fresh agent session", false)
	if st.turnActive {
		addBtn("Stop", "acp.cancel", "Cancel current agent turn (Esc)", true)
	}
	if sum := a.reviewSummary(); sum.PendingFiles > 0 {
		addBtn(fmt.Sprintf("Review(%d)", sum.PendingFiles), "review.open", "Open multi-file Agent Diff Review", true)
	}
	if isNativeAgentID(st.agentID) {
		skLbl := "Skills"
		if n := a.agentEnabledSkillCount(); n > 0 {
			skLbl = fmt.Sprintf("Skills(%d)", n)
		}
		addBtn(skLbl, "agent.skills", "Manage workspace & user Skills", false)

		mcpConn, mcpTotal := a.agentMCPCounts()
		mcpLbl := "MCP"
		if mcpTotal > 0 {
			mcpLbl = fmt.Sprintf("MCP %d/%d", mcpConn, mcpTotal)
		}
		addBtn(mcpLbl, "agent.mcp", "Manage MCP servers, tools, resources & prompts", mcpConn > 0)
		addBtn("Cfg", "agent.configureNative", "Open SunBook Native Agent Control Center", false)
	}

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
		meta     acpBlockRowMeta
	}
	var allRows []renderedRow
	if len(st.blocks) == 0 {
		for _, wl := range a.renderACPWelcomeLines(st, contentW) {
			allRows = append(allRows, renderedRow{line: wl, blockIdx: -1})
		}
	} else {
		for bi, blk := range st.blocks {
			bLines, bMetas := a.renderACPBlockLinesWithMeta(blk, contentW)
			for ri, ml := range bLines {
				var meta acpBlockRowMeta
				if ri < len(bMetas) {
					meta = bMetas[ri]
				}
				allRows = append(allRows, renderedRow{line: ml, block: blk, blockIdx: bi, rowInBlk: ri, meta: meta})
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
		if rr.block != nil && rr.meta.action != "" {
			if curHit == nil || curHit.Block != rr.block || curHit.Action != rr.meta.action || curHit.Path != rr.meta.path || curHit.Line != rr.meta.line {
				st.blockHits = append(st.blockHits, acpBlockHit{
					Y0: y, Y1: y, Block: rr.block, Action: rr.meta.action, Path: rr.meta.path, Line: rr.meta.line,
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

	// --- Live Activity Bar (visible during active turns) ---
	if st.activityRect.H > 0 {
		ar := st.activityRect
		actBg := a.chrome.Background(a.colors.raised)
		if a.usesTerminalPalette() {
			actBg = a.chrome
		}
		a.fill(ar, actBg)
		summary := formatACPActivityBar(st, ascii)
		cancelHint := "Esc Cancel"
		chW := text.Width(cancelHint, 4)
		leftW := max(4, ar.W-chW-3)
		a.put(ar.X+1, ar.Y, leftW, fitLabel(summary, leftW), actBg.Foreground(a.accent.GetForeground()).Bold(true))
		if ar.W > chW+6 {
			a.put(ar.X+ar.W-chW-1, ar.Y, chW, cancelHint, actBg.Foreground(a.colors.muted))
		}
	}

	// --- Composer (Bottom) ---
	cr := st.composerRect
	a.fill(cr, a.chrome)
	// Optional Row 0: Context Chips bar (shown only when attachments exist).
	chips := a.activeACPChips()
	if len(chips) > 0 {
		cx := cr.X + 1
		for _, ch := range chips {
			tag := " " + ch.Label + " × "
			tw := text.Width(tag, 4)
			if cx+tw > cr.X+cr.W-1 {
				break
			}
			chipFg := a.accent.GetForeground()
			switch ch.Kind {
			case "skill":
				chipFg = a.colors.info
			case "mcp_resource":
				chipFg = a.colors.folder
			case "diagnostics":
				chipFg = a.colors.warning
			}
			chipStyle := a.chrome.Background(a.colors.raised).Foreground(chipFg)
			a.put(cx, cr.Y, tw, tag, chipStyle)
			st.chipHits = append(st.chipHits, acpChipHit{X0: cx, X1: cx + tw, Y: cr.Y, Chip: ch})
			cx += tw + 1
		}
	}

	// Soft-wrapped multi-line Input area with focus rail.
	ir := st.inputRect
	inputBg := a.base.Background(a.colors.inset)
	railStyle := a.chrome.Foreground(a.colors.border)
	if a.focus == "acpInput" {
		railStyle = a.accent.Background(a.chrome.GetBackground()).Bold(true)
	}
	for row := 0; row < ir.H; row++ {
		a.put(cr.X+1, ir.Y+row, 1, "▎", railStyle)
	}
	a.fill(ir, inputBg)
	cursorAllowed := a.focus == "acpInput" && a.modal == nil && !(acpPermissionOverlay{}).Active(a) && !(acpDropdownOverlay{}).Active(a)
	if st.input == "" {
		a.put(ir.X, ir.Y, ir.W, fitLabel("Ask agent…", ir.W), inputBg.Foreground(a.colors.muted))
	} else {
		vis := wrapComposerInput(st.input, ir.W)
		curRow, curCol := composerCursorVisualPos(vis, st.input, st.inputCursor)
		if curRow < st.inputScroll {
			st.inputScroll = curRow
		}
		if curRow >= st.inputScroll+ir.H {
			st.inputScroll = curRow - ir.H + 1
		}
		if st.inputScroll > max(0, len(vis)-ir.H) {
			st.inputScroll = max(0, len(vis)-ir.H)
		}
		for i := 0; i < ir.H && st.inputScroll+i < len(vis); i++ {
			a.put(ir.X, ir.Y+i, ir.W, vis[st.inputScroll+i].text, inputBg)
		}
		if cursorAllowed {
			visRow := curRow - st.inputScroll
			if visRow >= 0 && visRow < ir.H {
				visCol := min(ir.W-1, curCol)
				a.screen.ShowCursor(ir.X+visCol, ir.Y+visRow)
			}
		}
	}
	if st.input == "" && cursorAllowed {
		a.screen.ShowCursor(ir.X, ir.Y)
	}

	// Bottom control bar: Mode + Model + Effort selectors on the left, compact telemetry on the right.
	fy := cr.Y + cr.H - 1
	a.drawACPComposerFooter(st, rect{cr.X + 1, fy, max(1, cr.W-2), 1}, ascii)

	// Draw @mention / /slash popup above composer if open.
	if st.mentionOpen && len(st.mentionItems) > 0 {
		a.drawACPMentionPopup(st)
	}
}

func formatACPActivityBar(st *acpState, ascii bool) string {
	spin := acpSpinnerGlyph(st.animFrame, ascii)
	var runningTools []string
	var thinkingBlk *acpTranscriptBlock
	for i := len(st.blocks) - 1; i >= 0; i-- {
		b := st.blocks[i]
		if b.Kind == acpBlockToolCall && (b.Status == "in_progress" || b.Status == "pending") {
			name := b.ToolName
			if name == "" {
				name = b.Title
			}
			if name == "" {
				name = "tool"
			}
			runningTools = append(runningTools, name)
		} else if b.Kind == acpBlockThought && b.Streaming && thinkingBlk == nil {
			thinkingBlk = b
		}
		if b.Kind == acpBlockUser {
			break
		}
	}
	elapsed := ""
	if !st.turnStartedAt.IsZero() {
		elapsed = " · " + formatElapsedMs(time.Since(st.turnStartedAt).Milliseconds())
	}
	if len(runningTools) > 0 {
		if len(runningTools) == 1 {
			return fmt.Sprintf("%s Running %s%s", spin, runningTools[0], elapsed)
		}
		shown := runningTools
		if len(shown) > 3 {
			shown = shown[:3]
		}
		return fmt.Sprintf("%s Running %d tools (%s)%s", spin, len(runningTools), strings.Join(shown, ", "), elapsed)
	}
	if thinkingBlk != nil {
		return fmt.Sprintf("%s Reasoning…%s", spin, elapsed)
	}
	return fmt.Sprintf("%s Agent working…%s", spin, elapsed)
}

func (a *App) drawACPComposerFooter(st *acpState, r rect, ascii bool) {
	if r.W <= 0 {
		return
	}
	cx := r.X
	endX := r.X + r.W
	muted := a.chrome.Foreground(a.colors.muted)
	caret := "▾"
	if ascii {
		caret = "v"
	}

	// 1. Mode dropdown pill (Auto / Plan / Bypass, or external ACP mode).
	if st.modes != nil && st.modes.CurrentModeID != "" {
		modeID := strings.ToLower(strings.TrimSpace(st.modes.CurrentModeID))
		modeLabel := strings.ToUpper(modeID)
		mc := a.colors.info
		switch modeID {
		case "auto", "code":
			modeLabel = "Auto"
			mc = a.colors.success
		case "plan":
			modeLabel = "Plan"
			mc = a.colors.info
		case "bypass":
			modeLabel = "!Bypass"
			mc = a.colors.danger
		case "ask":
			modeLabel = "Ask"
			mc = a.colors.folder
		case "review":
			modeLabel = "Review"
			mc = a.colors.warning
		}
		pill := " " + modeLabel + " " + caret + " "
		pw := text.Width(pill, 4)
		if cx+pw <= endX {
			pStyle := a.chrome.Background(a.colors.raised).Foreground(mc).Bold(true)
			if st.dropdown != nil && st.dropdown.Kind == "mode" {
				pStyle = a.selected.Foreground(mc).Bold(true)
			}
			a.put(cx, r.Y, pw, pill, pStyle)
			st.quickHits = append(st.quickHits, acpQuickPillHit{
				X0: cx, X1: cx + pw, Y: r.Y,
				Command: "acp.modeDropdown",
				Hint:    "Switch Agent mode (Auto / Plan / Bypass · Shift+Tab)",
			})
			cx += pw + 1
		}
	}

	if isNativeAgentID(st.agentID) {
		// Pre-measure Effort pill so narrow panels always keep Mode + Model + Effort visible.
		eff := strings.ToLower(strings.TrimSpace(a.cfg.NativeAgent.ReasoningEffort))
		if eff == "" {
			eff = "off"
		}
		effShort := eff
		if effShort == "medium" {
			effShort = "med"
		}
		fullEffPill := " Effort:" + effShort + " " + caret + " "
		compactEffPill := " " + effShort + " " + caret + " "
		fullEffW := text.Width(fullEffPill, 4)
		compactEffW := text.Width(compactEffPill, 4)

		// 2. Model selector pill below input box.
		mod := st.nativeModel
		if mod == "" {
			a.syncNativeAgentIdleMetadata()
			mod = st.nativeModel
		}
		modDisp := shortModelLabel(mod)
		if modDisp == "" {
			modDisp = "model"
		}
		remW := endX - cx
		if remW >= 8 {
			maxModPillW := remW
			switch {
			case remW >= 16+fullEffW+1:
				maxModPillW = min(28, remW-fullEffW-1)
			case remW >= 8+compactEffW+1:
				maxModPillW = min(24, remW-compactEffW-1)
			}
			innerMax := max(4, maxModPillW-4) // " " + label + " " + caret + " "
			modPill := " " + fitLabel(modDisp, innerMax) + " " + caret + " "
			mw := text.Width(modPill, 4)
			if cx+mw <= endX {
				mStyle := a.chrome.Background(a.colors.raised).Foreground(a.base.GetForeground())
				a.put(cx, r.Y, mw, modPill, mStyle)
				st.quickHits = append(st.quickHits, acpQuickPillHit{
					X0: cx, X1: cx + mw, Y: r.Y,
					Command: "agent.chooseModel",
					Hint:    "Select or fetch LLM model for active provider",
				})
				cx += mw + 1
			}
		}

		// 3. Effort dropdown pill (opens anchored dropdown list above pill).
		effPill := fullEffPill
		ew := fullEffW
		if cx+ew > endX {
			effPill = compactEffPill
			ew = compactEffW
		}
		if cx+ew <= endX {
			effColor := a.colors.muted
			if eff != "off" {
				effColor = a.colors.info
			}
			eStyle := a.chrome.Background(a.colors.raised).Foreground(effColor)
			if st.dropdown != nil && st.dropdown.Kind == "effort" {
				eStyle = a.selected.Foreground(effColor).Bold(true)
			}
			a.put(cx, r.Y, ew, effPill, eStyle)
			st.quickHits = append(st.quickHits, acpQuickPillHit{
				X0: cx, X1: cx + ew, Y: r.Y,
				Command: "agent.effortDropdown",
				Hint:    "Choose Reasoning Effort (off / low / medium / high / max)",
			})
			cx += ew + 1
		}

		// 4. Right-aligned compact telemetry (CTX %, Cache %, Cost).
		rx := endX
		if cost := st.nativeUsage.EstimatedCostUSD(); cost > 0 {
			s := fmt.Sprintf("$%.3f", cost)
			sw := text.Width(s, 4)
			if rx-sw >= cx+12 { // only show cost when CTX + Cache have room
				rx -= sw
				a.put(rx, r.Y, sw, s, muted)
				rx--
			}
		}
		if hit := st.nativeUsage.CacheHitRatio(); hit > 0 {
			s := fmt.Sprintf("C:%.0f%%", hit*100)
			sw := text.Width(s, 4)
			if rx-sw >= cx+9 {
				rx -= sw
				a.put(rx, r.Y, sw, s, a.chrome.Foreground(a.colors.info))
				rx--
			}
		}
		if st.nativeCtxWindow > 0 {
			pct := min(100, st.nativeLastPrompt*100/st.nativeCtxWindow)
			barColor := a.colors.success
			if pct >= 85 {
				barColor = a.colors.danger
			} else if pct >= 65 {
				barColor = a.colors.warning
			}
			lbl := fmt.Sprintf("CTX %d%%", pct)
			lw := text.Width(lbl, 4)
			if rx-lw >= cx+1 {
				rx -= lw
				a.put(rx, r.Y, lw, lbl, a.chrome.Foreground(barColor))
				st.quickHits = append(st.quickHits, acpQuickPillHit{
					X0: rx, X1: rx + lw, Y: r.Y,
					Command: "agent.contextSettings",
					Hint:    "Configure context window or compact conversation",
				})
			}
		}
	}
}

func (a *App) drawACPMentionPopup(st *acpState) {
	items := st.mentionItems
	maxVis := min(10, max(1, st.bodyRect.H-2))
	vis := min(len(items), maxVis)
	if vis <= 0 {
		return
	}
	ph := vis + 2
	pw := min(st.composerRect.W-2, 62)
	if pw < 20 {
		pw = max(12, st.composerRect.W-2)
	}
	px := st.composerRect.X + 1
	py := max(st.headerRect.Y+st.headerRect.H, st.composerRect.Y-ph)
	mr := rect{px, py, pw, ph}
	st.mentionRect = mr

	bg := a.chrome
	border := bg.Foreground(a.colors.border)
	a.fill(mr, bg)
	a.put(mr.X, mr.Y, mr.W, "╭"+strings.Repeat("─", max(0, mr.W-2))+"╮", border)
	a.put(mr.X, mr.Y+mr.H-1, mr.W, "╰"+strings.Repeat("─", max(0, mr.W-2))+"╯", border)
	for row := mr.Y + 1; row < mr.Y+mr.H-1; row++ {
		a.put(mr.X, row, 1, "│", border)
		a.put(mr.X+mr.W-1, row, 1, "│", border)
	}

	hdr := " Attach Context (@) "
	if st.mentionTrigger == '/' {
		hdr = " Commands & Skills (/) "
	}
	if len(items) > vis {
		hdr = fmt.Sprintf("%s %d/%d ", strings.TrimSpace(hdr), st.mentionSelected+1, len(items))
	}
	a.put(mr.X+2, mr.Y, max(1, mr.W-4), fitLabel(hdr, max(1, mr.W-4)), bg.Foreground(a.accent.GetForeground()).Bold(true))

	// Keep selection inside visible window.
	if st.mentionSelected < st.mentionTop {
		st.mentionTop = st.mentionSelected
	}
	if st.mentionSelected >= st.mentionTop+vis {
		st.mentionTop = st.mentionSelected - vis + 1
	}
	st.mentionTop = max(0, min(st.mentionTop, max(0, len(items)-vis)))

	innerW := max(1, mr.W-2)
	for i := 0; i < vis && st.mentionTop+i < len(items); i++ {
		idx := st.mentionTop + i
		it := items[idx]
		rowStyle := bg
		badgeColor := a.colors.muted
		switch it.Badge {
		case "SKILL":
			badgeColor = a.colors.info
		case "MCP", "PROMPT":
			badgeColor = a.colors.folder
		case "CTX":
			badgeColor = a.colors.warning
		case "CMD":
			badgeColor = a.accent.GetForeground()
		}
		if idx == st.mentionSelected {
			rowStyle = bg.Background(a.colors.selection).Foreground(a.accent.GetForeground()).Bold(true)
		}
		y := mr.Y + 1 + i
		a.fill(rect{mr.X + 1, y, innerW, 1}, rowStyle)
		x := mr.X + 1
		remW := innerW
		if it.Badge != "" && remW > 12 {
			bTxt := fmt.Sprintf("%-6s", it.Badge)
			bSt := rowStyle.Foreground(badgeColor)
			a.put(x, y, 6, bTxt, bSt)
			x += 7
			remW -= 7
		}
		line := it.Label
		if it.Detail != "" {
			line += "  " + it.Detail
		}
		a.put(x, y, max(1, remW), fitLabel(line, max(1, remW)), rowStyle)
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
		case "pageup":
			st.mentionSelected = max(0, st.mentionSelected-5)
			return
		case "pagedown":
			st.mentionSelected = min(len(st.mentionItems)-1, st.mentionSelected+5)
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
	case "shift+tab", "backtab":
		a.cycleACPModeInline()
		return
	case "enter":
		a.sendACPPrompt()
		return
	case "ctrl+j", "shift+enter":
		a.acpInsertText("\n")
		return
	case "up":
		if a.acpMoveComposerVertical(-1) {
			return
		}
		// On top visual line: navigate previous prompt history.
		if len(st.inputHistory) > 0 {
			if st.historyIdx < 0 {
				st.historyDraft = st.input
				st.historyIdx = len(st.inputHistory) - 1
			} else if st.historyIdx > 0 {
				st.historyIdx--
			}
			st.input = st.inputHistory[st.historyIdx]
			st.inputCursor = len(st.input)
			st.mentionOpen = false
		}
		return
	case "down":
		if a.acpMoveComposerVertical(1) {
			return
		}
		// On bottom visual line: step forward through prompt history / restore draft.
		if st.historyIdx >= 0 {
			if st.historyIdx < len(st.inputHistory)-1 {
				st.historyIdx++
				st.input = st.inputHistory[st.historyIdx]
			} else {
				st.historyIdx = -1
				st.input = st.historyDraft
				st.historyDraft = ""
			}
			st.inputCursor = len(st.input)
			st.mentionOpen = false
		}
		return
	case "backspace", "backspace2":
		if st.inputCursor > 0 {
			prev := prevRuneOffset(st.input, st.inputCursor)
			st.input = st.input[:prev] + st.input[st.inputCursor:]
			st.inputCursor = prev
			st.historyIdx = -1
			a.updateACPMentionState()
		} else if len(st.pinnedChips) > 0 {
			st.pinnedChips = st.pinnedChips[:len(st.pinnedChips)-1]
		}
		return
	case "delete":
		if st.inputCursor < len(st.input) {
			next := nextRuneOffset(st.input, st.inputCursor)
			st.input = st.input[:st.inputCursor] + st.input[next:]
			st.historyIdx = -1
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
		st.historyIdx = -1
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

func (a *App) acpMoveComposerVertical(dir int) bool {
	st := a.ensureACP()
	if st.input == "" {
		return false
	}
	w := st.inputRect.W
	if w <= 2 {
		w = max(8, st.panelRect.W-4)
	}
	vis := wrapComposerInput(st.input, w)
	if len(vis) <= 1 {
		return false
	}
	row, col := composerCursorVisualPos(vis, st.input, st.inputCursor)
	nextRow := row + dir
	if nextRow < 0 || nextRow >= len(vis) {
		return false
	}
	target := vis[nextRow]
	relOff := text.Offset(target.text, col, 4)
	st.inputCursor = min(target.endByte, target.startByte+relOff)
	a.updateACPMentionState()
	return true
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
	st.historyIdx = -1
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
		if !a.cycleACPSelectedBlock(1, false) {
			a.focus = "acpInput"
		}
	case "backtab", "shift+tab":
		if !a.cycleACPSelectedBlock(-1, false) {
			a.focus = "acpInput"
		}
	case "n", "]":
		a.cycleACPSelectedBlock(1, true)
	case "p", "[":
		a.cycleACPSelectedBlock(-1, true)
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
	case "t":
		a.toggleAllACPThoughts()
	case "c", "y":
		a.copySelectedACPBlock()
	case "h":
		if isNativeAgentID(st.agentID) {
			a.chooseNativeAgentSessions()
		}
	case "o":
		if target := a.selectedOrLatestToolBlock(); target != nil {
			a.inspectACPToolBlock(target)
		}
	case "enter", "space":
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
			target.UserToggled = true
			target.Rev++
		}
	case "d":
		a.openAgentReview()
	case "r":
		a.restartACPSession()
	}
}

func (a *App) selectedOrLatestToolBlock() *acpTranscriptBlock {
	if a.acp == nil {
		return nil
	}
	st := a.acp
	if st.selectedBlock >= 0 && st.selectedBlock < len(st.blocks) && st.blocks[st.selectedBlock].Kind == acpBlockToolCall {
		return st.blocks[st.selectedBlock]
	}
	for i := len(st.blocks) - 1; i >= 0; i-- {
		if st.blocks[i].Kind == acpBlockToolCall {
			return st.blocks[i]
		}
	}
	return nil
}

func (a *App) cycleACPSelectedBlock(dir int, includeAll bool) bool {
	st := a.ensureACP()
	var indices []int
	for i, b := range st.blocks {
		if includeAll || b.Kind == acpBlockThought || b.Kind == acpBlockToolCall {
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
			if includeAll {
				nextPos = (nextPos + len(indices)) % len(indices)
			} else {
				st.selectedBlock = -1
				return false
			}
		}
		st.selectedBlock = indices[nextPos]
	}
	contentW := max(10, st.bodyRect.W-3)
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
			if p.Kind == chip.Kind && p.Path == chip.Path && p.SkillID == chip.SkillID && p.ServerID == chip.ServerID {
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
		if wheel != 0 && len(st.mentionItems) > 0 {
			st.mentionSelected = max(0, min(len(st.mentionItems)-1, st.mentionSelected+wheel))
			return true
		}
		if fresh {
			idx := st.mentionTop + (y - (st.mentionRect.Y + 1))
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
	if fresh {
		for _, qh := range st.quickHits {
			if y == qh.Y && x >= qh.X0 && x < qh.X1 {
				switch qh.Command {
				case "acp.modeDropdown":
					a.openACPModeDropdown(qh.X0, qh.Y)
				case "agent.effortDropdown":
					a.openACPEffortDropdown(qh.X0, qh.Y)
				case "agent.cycleEffort":
					a.openACPEffortDropdown(qh.X0, qh.Y)
				default:
					a.execute(qh.Command)
				}
				return true
			}
		}
	}
	if st.composerRect.contains(x, y) {
		if fresh {
			if len(st.chipHits) > 0 && y == st.composerRect.Y {
				for _, hit := range st.chipHits {
					if x >= hit.X0 && x < hit.X1 {
						a.removeOrToggleACPChip(hit.Chip)
						return true
					}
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
					// Keep selectedBlock aligned with clicked block.
					for bi, blk := range st.blocks {
						if blk == hit.Block {
							st.selectedBlock = bi
							break
						}
					}
					switch hit.Action {
					case "jump":
						if hit.Path != "" {
							a.jump(hit.Path, max(0, hit.Line-1), 0)
							return true
						}
					case "review":
						a.openAgentReview()
						return true
					case "inspect":
						a.inspectACPToolBlock(hit.Block)
						return true
					case "checkpoint":
						a.chooseNativeAgentCheckpoints()
						return true
					case "toggle":
						hit.Block.Collapsed = !hit.Block.Collapsed
						hit.Block.UserToggled = true
						hit.Block.Rev++
						return true
					case "select":
						return true
					}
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

func (a *App) cycleACPModeInline() {
	st := a.ensureACP()
	if st.modes == nil || len(st.modes.AvailableModes) == 0 {
		return
	}
	cur := st.modes.CurrentModeID
	nextIdx := 0
	for i, m := range st.modes.AvailableModes {
		if m.ID == cur {
			nextIdx = (i + 1) % len(st.modes.AvailableModes)
			break
		}
	}
	next := st.modes.AvailableModes[nextIdx]
	a.applyACPModeChoice(next.ID, next.Name)
}

func (a *App) cycleNativeAgentEffortInline() {
	order := []string{"", "low", "medium", "high", "max"}
	cur := strings.ToLower(strings.TrimSpace(a.cfg.NativeAgent.ReasoningEffort))
	next := order[0]
	for i, v := range order {
		if v == cur {
			next = order[(i+1)%len(order)]
			break
		}
	}
	a.cfg.NativeAgent.ReasoningEffort = next
	a.persistNativeAgentConfig()
	if a.acp != nil && a.acp.nativeSession != nil {
		a.acp.nativeSession.SetReasoningEffort(next)
	}
	lbl := next
	if lbl == "" {
		lbl = "off"
	}
	a.notify("Reasoning Effort: " + lbl)
	a.invalidate()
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
