package ui

import (
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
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

const acpSingleRowTelemetryMinPanelW = 44

func acpComposerFooterHeight(st *acpState, panelW, panelH int) int {
	// Keep Mode, Model, Effort, CTX bar, and Cache bar on one single row whenever
	// the panel has >= 44 cols; only wrap telemetry to a 2nd row on ultra-narrow panels
	// so CTX/Cache gauges never disappear completely.
	if st != nil && isNativeAgentID(st.agentID) && panelW > 0 && panelW < acpSingleRowTelemetryMinPanelW && panelH >= 8 {
		return 2
	}
	return 1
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
	minInputLines := 2
	if r.H < 10 {
		minInputLines = 1
	}
	inputLines := max(minInputLines, min(7, len(vis)))
	chipsH := 0
	if len(a.activeACPChips()) > 0 {
		chipsH = 1
	}
	footerH := acpComposerFooterHeight(st, r.W, r.H)
	composerH := inputLines + chipsH + footerH // optional chips row + wrapped input lines + bottom control/telemetry bar(s)
	if composerH > r.H/2 {
		composerH = max(minInputLines+chipsH+footerH, r.H/2)
	}
	activityH := 0
	lanePerms := acpLanePendingPermCount(st)
	if !a.inADEMode() {
		lanePerms = a.acpPendingPermissionCount()
	}
	if (st.turnActive || (lanePerms > 0 && st.permMinimized)) && r.H >= 10 {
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
	st.inputRect = rect{st.composerRect.X + 2, st.composerRect.Y + chipsH, max(1, st.composerRect.W-3), max(1, composerH-chipsH-footerH)}
}

func (a *App) drawACPPanel() {
	a.drawACPPanelWithLane(nil, true)
}

func (a *App) drawACPPanelForLane(lane *adeLane, isActive bool) {
	a.drawACPPanelWithLane(lane, isActive)
}

func (a *App) drawACPPanelWithLane(lane *adeLane, isActive bool) {
	if a.acp == nil || !a.acp.open || a.acp.panelRect.W <= 0 {
		return
	}
	st := a.acp
	r := st.panelRect
	inADE := lane != nil && a.inADEMode()
	copyPaneID := 0
	if lane != nil {
		copyPaneID = lane.ID
	}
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
	focused := isActive && (a.focus == "acp" || a.focus == "acpInput")
	if focused {
		a.put(hr.X, hr.Y, 1, "▎", a.accent.Background(a.chrome.GetBackground()).Bold(true))
	} else if inADE {
		a.put(hr.X, hr.Y, 1, "│", a.chrome.Foreground(a.colors.border))
	}
	title := st.agentName
	if title == "" {
		title = "ACP Agent"
	}
	if inADE && a.adeMux != nil && len(a.adeMux.lanes) > 1 {
		title = a.laneDisplayName(lane)
	}
	badgeText, badgeStyle := acpStatusBadgeStyle(a, st)
	badgeW := text.Width(badgeText, 4)

	titleMax := max(0, hr.W-badgeW-3)
	titleStr := fitLabel(title, titleMax)
	titleStyle := styleChromeHeading(a.accent.Background(a.chrome.GetBackground()), a.fontDisplay())
	if inADE && !isActive {
		titleStyle = a.chrome.Foreground(a.colors.muted)
	}
	a.put(hr.X+1, hr.Y, titleMax, titleStr, titleStyle)
	permCountHere := acpLanePendingPermCount(st)
	if !inADE {
		permCountHere = a.acpPendingPermissionCount()
	}
	if badgeW > 0 && hr.W > badgeW+4 {
		badgeX := hr.X + hr.W - 1 - badgeW
		a.put(badgeX, hr.Y, badgeW, badgeText, badgeStyle)
		if permCountHere > 0 {
			st.quickHits = append(st.quickHits, acpQuickPillHit{
				X0: badgeX, X1: badgeX + badgeW, Y: hr.Y,
				Command: "acp.permission",
				Hint:    "Reopen pending permission approval (Ctrl+K P)",
			})
		}
	}

	// Row 2: Action buttons (right-pin Maximize & Close in IDE mode; in ADE mode lane chrome owns close/zoom).
	rightBound := hr.X + hr.W - 1
	if !inADE {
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
		if hr.W > closeW+maxW+8 {
			closeX := rightBound - closeW
			maxX := closeX - 1 - maxW
			a.drawButton(maxX, hr.Y+1, maxGlyph, "acp.maximize", "Maximize / Restore Agent Panel", st.maximized)
			a.drawButton(closeX, hr.Y+1, closeLbl, "acp.close", "Hide Agent panel (Ctrl+Shift+A)", false)
			rightBound = maxX - 1
		}
	}

	bx := hr.X + 1
	addBtn := func(lbl, cmd, hint string, active bool) {
		bw := text.Width(lbl, 4) + 2
		if bx+bw > rightBound {
			return
		}
		if isActive {
			a.drawButton(bx, hr.Y+1, lbl, cmd, hint, active)
		} else {
			a.drawButtonForMode(a.effectiveActivityIcons(), bx, hr.Y+1, lbl, cmd, hint, active, false)
		}
		bx += bw + 1
	}
	if permCountHere > 0 {
		addBtn(fmt.Sprintf("Perm(%d)", permCountHere), "acp.permission", "Open pending permission approval (Ctrl+K P)", true)
	}
	addBtn("Agent", "acp.chooseAgent", "Select or switch coding agent (Native / ACP)", false)
	addBtn("History", "agent.sessions", "Browse & resume saved sessions (History)", false)
	addBtn("New", "acp.newSession", "Start a fresh agent session", false)
	if st.turnActive {
		addBtn("Stop", "acp.cancel", "Cancel current agent turn (Esc)", true)
	}
	if sum := a.reviewSummary(); sum.PendingFiles > 0 {
		addBtn(fmt.Sprintf("Review(%d)", sum.PendingFiles), "review.open", "Open multi-file Agent Diff Review", true)
	}
	if !isNativeAgentID(st.agentID) && (len(st.configOptions) > 0 || (st.models != nil && len(st.models.AvailableModels) > 0)) {
		addBtn("Opts", "acp.configOption", "Configure ACP session options (Model / Effort / Config)", false)
	}
	if isNativeAgentID(st.agentID) {
		addBtn("Cfg", "agent.configureNative", "Open SunBook Native Agent Control Center", false)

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
	// Snapshot rendered plain-text lines for direct drag-select & Copy Mode,
	// bumping renderedSeq only when transcript content or wrap width changed.
	h := fnv.New64a()
	var buf8 [8]byte
	putU64 := func(v uint64) {
		buf8[0] = byte(v)
		buf8[1] = byte(v >> 8)
		buf8[2] = byte(v >> 16)
		buf8[3] = byte(v >> 24)
		buf8[4] = byte(v >> 32)
		buf8[5] = byte(v >> 40)
		buf8[6] = byte(v >> 48)
		buf8[7] = byte(v >> 56)
		_, _ = h.Write(buf8[:])
	}
	putU64(uint64(contentW))
	putU64(uint64(len(allRows)))
	for _, rr := range allRows {
		for _, run := range rr.line {
			_, _ = h.Write([]byte(run.Text))
		}
		_, _ = h.Write([]byte{'\n'})
	}
	sig := h.Sum64()
	if sig != st.renderedSig || contentW != st.renderedWidth || len(allRows) != len(st.renderedLines) {
		lines := make([]markdownLine, len(allRows))
		for i, rr := range allRows {
			lines[i] = rr.line
		}
		st.renderedLines = lines
		st.renderedWidth = contentW
		st.renderedSig = sig
		st.renderedSeq++
	}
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
		if isActive && a.focus == "acp" && rr.blockIdx >= 0 && rr.blockIdx == st.selectedBlock && rr.rowInBlk == 0 {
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
	a.highlightACPSelectionFor(st, copyPaneID)
	if !st.autoFollow && st.scrollTop < maxTop && br.H > 1 {
		notice := " ↓ New output (End) "
		nw := text.Width(notice, 4)
		if nw < br.W-2 {
			a.put(br.X+br.W-nw-2, br.Y+br.H-1, nw, notice, a.chrome.Background(a.colors.raised).Foreground(a.accent.GetForeground()))
		}
	}
	a.drawContentScrollbarForPane(br, &st.scrollTop, st.totalLines, "acp", 0, copyPaneID)

	// --- Live Activity Bar / Minimized Permission Banner ---
	if st.activityRect.H > 0 {
		ar := st.activityRect
		actBg := a.chrome.Background(a.colors.raised)
		if a.usesTerminalPalette() {
			actBg = a.chrome
		}
		a.fill(ar, actBg)
		if permCountHere > 0 && st.permMinimized {
			icon := "⚠"
			if ascii {
				icon = "!"
			}
			banner := fmt.Sprintf("%s Permission pending (%d) · Click to review (Ctrl+K P)", icon, permCountHere)
			a.put(ar.X+1, ar.Y, max(1, ar.W-2), fitLabel(banner, max(1, ar.W-2)), actBg.Foreground(a.colors.warning).Bold(true))
			st.quickHits = append(st.quickHits, acpQuickPillHit{
				X0: ar.X, X1: ar.X + ar.W, Y: ar.Y,
				Command: "acp.permission",
				Hint:    "Reopen pending permission approval (Ctrl+K P)",
			})
		} else {
			summary := formatACPActivityBar(st, ascii)
			cancelHint := "Esc Cancel"
			chW := text.Width(cancelHint, 4)
			leftW := max(4, ar.W-chW-3)
			a.put(ar.X+1, ar.Y, leftW, fitLabel(summary, leftW), actBg.Foreground(a.accent.GetForeground()).Bold(true))
			if ar.W > chW+6 {
				a.put(ar.X+ar.W-chW-1, ar.Y, chW, cancelHint, actBg.Foreground(a.colors.muted))
			}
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
	if isActive && a.focus == "acpInput" {
		railStyle = a.accent.Background(a.chrome.GetBackground()).Bold(true)
	}
	for row := 0; row < ir.H; row++ {
		a.put(cr.X+1, ir.Y+row, 1, "▎", railStyle)
	}
	a.fill(ir, inputBg)
	cursorAllowed := isActive && a.focus == "acpInput" && a.modal == nil && !(acpPermissionOverlay{}).Active(a) && !(acpDropdownOverlay{}).Active(a)
	if st.input == "" {
		a.put(ir.X, ir.Y, ir.W, fitLabel(acpComposerPlaceholder(st), ir.W), inputBg.Foreground(a.colors.muted))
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

	// Bottom control & telemetry footer bar(s):
	// Normal/wide panels render Mode + Model + Effort + CTX & Cache bars on one single row.
	// Ultra-narrow panels (< 44 cols) wrap CTX & Cache bars onto a 2nd row so they stay visible.
	footerH := acpComposerFooterHeight(st, r.W, r.H)
	if footerH == 2 {
		a.drawACPComposerFooter(st, rect{cr.X + 1, cr.Y + cr.H - 2, max(1, cr.W-2), 1}, ascii, false)
		a.drawACPNativeTelemetryInline(st, cr.X+1, cr.Y+cr.H-1, max(1, cr.W-2), ascii)
	} else {
		a.drawACPComposerFooter(st, rect{cr.X + 1, cr.Y + cr.H - 1, max(1, cr.W-2), 1}, ascii, true)
	}

	// Draw @mention / /slash popup above composer if open on active lane.
	if isActive && st.mentionOpen && len(st.mentionItems) > 0 {
		a.drawACPMentionPopup(st)
	}
}

func formatACPActivityBar(st *acpState, ascii bool) string {
	s := formatACPActivityStatus(st, ascii)
	if st.nativeSession != nil {
		if steer, follow := st.nativeSession.PendingQueueCounts(); steer+follow > 0 {
			if steer > 0 {
				s += fmt.Sprintf(" · %d steer", steer)
			}
			if follow > 0 {
				s += fmt.Sprintf(" · %d queued", follow)
			}
		}
	}
	return s
}

// acpComposerPlaceholder hints Pi-style steering keys while the built-in
// Native Agent is running.
func acpComposerPlaceholder(st *acpState) string {
	if st.turnActive && st.nativeSession != nil && st.state != acp.StateCancelling {
		return "Steer agent (Enter) · Queue follow-up (Alt+Enter)…"
	}
	return "Ask agent…"
}

func formatACPActivityStatus(st *acpState, ascii bool) string {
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

func renderMeterBar(pct, width int, ascii bool) (string, string) {
	if width <= 0 {
		return "", ""
	}
	pct = max(0, min(100, pct))
	fillN := (pct*width + 50) / 100
	if pct > 0 && fillN == 0 {
		fillN = 1
	}
	fillN = max(0, min(width, fillN))
	fillCh, emptyCh := "█", "░"
	if ascii {
		fillCh, emptyCh = "#", "-"
	}
	return strings.Repeat(fillCh, fillN), strings.Repeat(emptyCh, width-fillN)
}

func acpConfigOptionKind(opt acp.SessionConfigOption) string {
	cat := strings.ToLower(strings.TrimSpace(opt.Category))
	id := strings.ToLower(strings.TrimSpace(opt.ID))
	name := strings.ToLower(strings.TrimSpace(opt.Name))
	switch {
	case cat == "mode" || id == "mode":
		return "mode"
	case cat == "model" || id == "model":
		return "model"
	case cat == "thought_level" || strings.Contains(id, "effort") || strings.Contains(id, "thought") || strings.Contains(id, "reasoning") || strings.Contains(name, "effort") || strings.Contains(name, "thought"):
		return "effort"
	default:
		return "other"
	}
}

func acpConfigOptionPriority(opt acp.SessionConfigOption) int {
	switch acpConfigOptionKind(opt) {
	case "mode":
		return 0
	case "model":
		return 1
	case "effort":
		return 2
	default:
		return 3
	}
}

func (a *App) drawACPNativeTelemetryInline(st *acpState, x, y, availW int, ascii bool) {
	if availW <= 0 || !isNativeAgentID(st.agentID) {
		return
	}
	if st.nativeCtxWindow <= 0 {
		a.syncNativeAgentIdleMetadata()
	}
	cx := x
	endX := x + availW
	muted := a.chrome.Foreground(a.colors.muted)
	emptySt := a.chrome.Foreground(a.colors.border)

	// Choose bar width and label verbosity adaptively so both CTX and Cache bars
	// fit cleanly to the right of Effort across narrow and wide panels.
	ctxPct := 0
	if st.nativeCtxWindow > 0 {
		ctxPct = min(100, max(0, st.nativeLastPrompt*100/st.nativeCtxWindow))
	}
	hitPct := max(0, min(100, int(math.Round(st.nativeUsage.CacheHitRatio()*100))))

	type telSpec struct {
		barW        int
		ctxPrefix   string
		ctxSep      string
		gap         int
		cachePrefix string
		cacheSep    string
	}
	tiers := []telSpec{
		{barW: 6, ctxPrefix: "CTX ", ctxSep: " ", gap: 2, cachePrefix: "Cache ", cacheSep: " "},
		{barW: 5, ctxPrefix: "CTX ", ctxSep: " ", gap: 2, cachePrefix: "Cache ", cacheSep: " "},
		{barW: 4, ctxPrefix: "CTX ", ctxSep: " ", gap: 1, cachePrefix: "Cache ", cacheSep: " "},
		{barW: 4, ctxPrefix: "CTX ", ctxSep: " ", gap: 1, cachePrefix: "C ", cacheSep: " "},
		{barW: 3, ctxPrefix: "CTX ", ctxSep: "", gap: 1, cachePrefix: "C ", cacheSep: ""},
		{barW: 2, ctxPrefix: "CTX", ctxSep: "", gap: 1, cachePrefix: "C", cacheSep: ""},
		{barW: 1, ctxPrefix: "CTX", ctxSep: "", gap: 1, cachePrefix: "C", cacheSep: ""},
	}
	chosen := tiers[len(tiers)-1]
	for _, t := range tiers {
		ctxW := text.Width(t.ctxPrefix, 4) + t.barW + text.Width(fmt.Sprintf("%s%d%%", t.ctxSep, ctxPct), 4)
		cacheW := text.Width(t.cachePrefix, 4) + t.barW + text.Width(fmt.Sprintf("%s%d%%", t.cacheSep, hitPct), 4)
		if ctxW+t.gap+cacheW <= availW {
			chosen = t
			break
		}
	}

	// 1. Context window usage bar chart (clickable -> agent.contextSettings).
	if st.nativeCtxWindow > 0 {
		barColor := a.colors.success
		if ctxPct >= 85 {
			barColor = a.colors.danger
		} else if ctxPct >= 65 {
			barColor = a.colors.warning
		}
		suffix := fmt.Sprintf("%s%d%%", chosen.ctxSep, ctxPct)
		filled, empty := renderMeterBar(ctxPct, chosen.barW, ascii)
		pw := text.Width(chosen.ctxPrefix, 4)
		sw := text.Width(suffix, 4)
		totalW := pw + chosen.barW + sw
		if cx+totalW <= endX {
			x0 := cx
			a.put(cx, y, pw, chosen.ctxPrefix, muted)
			cx += pw
			if len(filled) > 0 {
				fw := text.Width(filled, 4)
				a.put(cx, y, fw, filled, a.chrome.Foreground(barColor))
				cx += fw
			}
			if len(empty) > 0 {
				ew := text.Width(empty, 4)
				a.put(cx, y, ew, empty, emptySt)
				cx += ew
			}
			a.put(cx, y, sw, suffix, a.chrome.Foreground(barColor))
			cx += sw
			st.quickHits = append(st.quickHits, acpQuickPillHit{
				X0: x0, X1: cx, Y: y,
				Command: "agent.contextSettings",
				Hint:    "Configure context window or compact conversation",
			})
			cx += chosen.gap
		}
	}

	// 2. Prompt Cache hit rate bar chart (positioned directly right of CTX).
	hasCacheData := st.nativeUsage.TotalPromptTokens() > 0
	cacheColor := a.colors.muted
	if hasCacheData {
		switch {
		case hitPct >= 75:
			cacheColor = a.colors.success
		case hitPct >= 40:
			cacheColor = a.colors.info
		default:
			cacheColor = a.colors.warning
		}
	}
	cacheSuffix := fmt.Sprintf("%s%d%%", chosen.cacheSep, hitPct)
	cFilled, cEmpty := renderMeterBar(hitPct, chosen.barW, ascii)
	cpw := text.Width(chosen.cachePrefix, 4)
	csw := text.Width(cacheSuffix, 4)
	cTotalW := cpw + chosen.barW + csw
	if cx+cTotalW <= endX {
		a.put(cx, y, cpw, chosen.cachePrefix, muted)
		cx += cpw
		if len(cFilled) > 0 {
			fw := text.Width(cFilled, 4)
			a.put(cx, y, fw, cFilled, a.chrome.Foreground(cacheColor))
			cx += fw
		}
		if len(cEmpty) > 0 {
			ew := text.Width(cEmpty, 4)
			a.put(cx, y, ew, cEmpty, emptySt)
			cx += ew
		}
		a.put(cx, y, csw, cacheSuffix, a.chrome.Foreground(cacheColor))
		cx += csw + 2
	}

	// 3. Optional session cost indicator after Cache when room allows.
	if cost := st.nativeUsage.EstimatedCostUSD(); cost > 0 {
		s := fmt.Sprintf("$%.3f", cost)
		sw := text.Width(s, 4)
		if cx+sw <= endX {
			a.put(cx, y, sw, s, muted)
		}
	}
}

func (a *App) drawACPComposerFooter(st *acpState, r rect, ascii bool, inlineTelemetry bool) {
	if r.W <= 0 {
		return
	}
	cx := r.X
	endX := r.X + r.W
	caret := "▾"
	if ascii {
		caret = "v"
	}

	// 1. Mode dropdown pill (Auto / Plan / Ask / Bypass, or external ACP mode).
	hasModePill := false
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
				Hint:    "Switch Agent mode (Auto / Plan / Ask / Bypass · Shift+Tab)",
			})
			cx += pw + 1
			hasModePill = true
		}
	}

	if isNativeAgentID(st.agentID) {
		// Pre-measure Effort pill + telemetry reserve so Mode, Model, Effort, CTX bar,
		// and Cache bar all share the same row in left-to-right order.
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
		microEffPill := " " + effShort + caret
		fullEffW := text.Width(fullEffPill, 4)
		compactEffW := text.Width(compactEffPill, 4)
		microEffW := text.Width(microEffPill, 4)

		// 2. Model selector pill below input box (size adapts to keep Effort + CTX + Cache visible).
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
		useMicroPills := false
		if remW >= 6 {
			const (
				wideTelReserve    = 32 // CTX ██████ 30%  Cache █████░ 90%
				medTelReserve     = 23 // CTX ████ 30% C ████ 90%
				compactTelReserve = 17 // CTX██100% C██100%
			)
			maxModPillW := remW
			switch {
			case !inlineTelemetry:
				if remW >= 16+fullEffW+1 {
					maxModPillW = min(24, remW-fullEffW-1)
				} else if remW >= 8+compactEffW+1 {
					maxModPillW = min(20, remW-compactEffW-1)
				}
			case remW >= 16+fullEffW+1+wideTelReserve+1:
				maxModPillW = min(24, remW-fullEffW-1-wideTelReserve-1)
			case remW >= 10+fullEffW+1+medTelReserve+1:
				maxModPillW = min(18, remW-fullEffW-1-medTelReserve-1)
			case remW >= 8+compactEffW+1+compactTelReserve+1:
				maxModPillW = min(14, remW-compactEffW-1-compactTelReserve-1)
			case remW >= 6+microEffW+1+compactTelReserve+1:
				useMicroPills = true
				maxModPillW = min(10, remW-microEffW-1-compactTelReserve-1)
			case remW >= 8+compactEffW+1:
				maxModPillW = min(20, remW-compactEffW-1)
			}
			var modPill string
			if useMicroPills {
				innerMax := max(3, maxModPillW-3) // " " + label + caret + " "
				modPill = " " + fitLabel(modDisp, innerMax) + caret + " "
			} else {
				innerMax := max(4, maxModPillW-4) // " " + label + " " + caret + " "
				modPill = " " + fitLabel(modDisp, innerMax) + " " + caret + " "
			}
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
		if useMicroPills {
			effPill = microEffPill
			ew = microEffW
		} else if inlineTelemetry && cx+ew+1+17 > endX && cx+compactEffW <= endX {
			effPill = compactEffPill
			ew = compactEffW
		}
		if cx+ew > endX {
			effPill = compactEffPill
			ew = compactEffW
		}
		if cx+ew > endX {
			effPill = microEffPill
			ew = microEffW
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

		// 4. CTX and Cache bar charts directly to the right of Effort on the same row.
		if inlineTelemetry && endX-cx >= 8 {
			a.drawACPNativeTelemetryInline(st, cx, r.Y, endX-cx, ascii)
		}
		return
	}

	// External ACP session options (e.g. Codex ACP model / reasoning_effort / approval_policy,
	// Claude Agent ACP, OpenCode, Gemini) rendered as interactive dropdown pills below the input box.
	var opts []acp.SessionConfigOption
	hasModelOpt := false
	for _, opt := range st.configOptions {
		if len(opt.Options) == 0 {
			continue
		}
		kind := acpConfigOptionKind(opt)
		if kind == "mode" && hasModePill {
			continue
		}
		if kind == "model" {
			hasModelOpt = true
		}
		opts = append(opts, opt)
	}
	sort.SliceStable(opts, func(i, j int) bool {
		return acpConfigOptionPriority(opts[i]) < acpConfigOptionPriority(opts[j])
	})

	// Reserve space for an effort pill if both model and effort exist so narrow panels keep both visible.
	hasEffortOpt := false
	for _, opt := range opts {
		if acpConfigOptionKind(opt) == "effort" {
			hasEffortOpt = true
			break
		}
	}

	overflow := false
	for _, opt := range opts {
		kind := acpConfigOptionKind(opt)
		valLbl := strings.TrimSpace(opt.EffectiveValueLabel())
		if valLbl == "" {
			valLbl = "set"
		}
		optName := strings.TrimSpace(opt.Name)
		if optName == "" {
			optName = opt.ID
		}
		fg := a.colors.info
		bold := false
		var fullPill, compactPill string
		switch kind {
		case "mode":
			fg = a.colors.success
			bold = true
			fullPill = " " + fitLabel(valLbl, 14) + " " + caret + " "
			compactPill = " " + fitLabel(valLbl, 8) + " " + caret + " "
		case "model":
			fg = a.base.GetForeground()
			disp := shortModelLabel(valLbl)
			maxW := 24
			if hasEffortOpt && endX-cx < 38 {
				maxW = max(8, (endX-cx)-14)
			}
			fullPill = " " + fitLabel(disp, maxW) + " " + caret + " "
			compactPill = " " + fitLabel(disp, 10) + " " + caret + " "
		case "effort":
			shortVal := strings.ToLower(valLbl)
			switch shortVal {
			case "medium":
				shortVal = "med"
			case "minimal":
				shortVal = "min"
			}
			if shortVal == "off" || shortVal == "none" {
				fg = a.colors.muted
			} else {
				fg = a.colors.info
			}
			fullPill = " Effort:" + fitLabel(shortVal, 10) + " " + caret + " "
			compactPill = " " + fitLabel(shortVal, 8) + " " + caret + " "
		default:
			fg = a.colors.info
			fullPill = " " + fitLabel(optName, 10) + ":" + fitLabel(valLbl, 12) + " " + caret + " "
			compactPill = " " + fitLabel(valLbl, 10) + " " + caret + " "
		}
		pill := fullPill
		pw := text.Width(pill, 4)
		if cx+pw > endX {
			pill = compactPill
			pw = text.Width(pill, 4)
		}
		if cx+pw > endX {
			overflow = true
			continue
		}
		pStyle := a.chrome.Background(a.colors.raised).Foreground(fg)
		if bold {
			pStyle = pStyle.Bold(true)
		}
		if st.dropdown != nil && st.dropdown.Kind == "cfg:"+opt.ID {
			pStyle = a.selected.Foreground(fg).Bold(true)
		}
		a.put(cx, r.Y, pw, pill, pStyle)
		st.quickHits = append(st.quickHits, acpQuickPillHit{
			X0: cx, X1: cx + pw, Y: r.Y,
			Command: "acp.cfgDropdown:" + opt.ID,
			Hint:    fmt.Sprintf("Change %s (%s)", optName, valLbl),
		})
		cx += pw + 1
	}

	// Legacy ACP model selector fallback when agent advertises `models` instead of a `model` configOption.
	if !hasModelOpt && st.models != nil && len(st.models.AvailableModels) > 0 {
		curName := st.models.CurrentModelID
		for _, m := range st.models.AvailableModels {
			if m.ModelID == st.models.CurrentModelID && m.Name != "" {
				curName = m.Name
				break
			}
		}
		disp := shortModelLabel(curName)
		if disp == "" {
			disp = "model"
		}
		remW := endX - cx
		if remW >= 8 {
			innerMax := max(4, min(26, remW-4))
			pill := " " + fitLabel(disp, innerMax) + " " + caret + " "
			mw := text.Width(pill, 4)
			if cx+mw <= endX {
				mStyle := a.chrome.Background(a.colors.raised).Foreground(a.base.GetForeground())
				if st.dropdown != nil && st.dropdown.Kind == "model" {
					mStyle = a.selected.Foreground(a.base.GetForeground()).Bold(true)
				}
				a.put(cx, r.Y, mw, pill, mStyle)
				st.quickHits = append(st.quickHits, acpQuickPillHit{
					X0: cx, X1: cx + mw, Y: r.Y,
					Command: "acp.modelDropdown",
					Hint:    "Switch ACP session model",
				})
				cx += mw + 1
			}
		}
	}

	// If any configOptions didn't fit on narrow panels, show a compact "Opts ▾" launcher.
	if overflow {
		pill := " Opts " + caret + " "
		ow := text.Width(pill, 4)
		if cx+ow <= endX {
			a.put(cx, r.Y, ow, pill, a.chrome.Background(a.colors.raised).Foreground(a.colors.muted))
			st.quickHits = append(st.quickHits, acpQuickPillHit{
				X0: cx, X1: cx + ow, Y: r.Y,
				Command: "acp.configOption",
				Hint:    "Open all ACP session configuration options",
			})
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
	case "alt+enter":
		a.sendACPFollowUp()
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
	case "ctrl+c", "ctrl+shift+c":
		if a.copySel.Active && a.copySel.Kind == copyBoxACP && a.copySurfaceSelectionNow() {
			return
		}
		if st.input != "" {
			a.writeClipboard(st.input, false)
			a.notify("Copied prompt draft to clipboard")
		}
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
	case "ctrl+c", "ctrl+shift+c", "c", "y":
		if a.copySel.Active && a.copySel.Kind == copyBoxACP && a.copySurfaceSelectionNow() {
			return
		}
		a.copySelectedACPBlock()
	case "h":
		a.chooseNativeAgentSessions()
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

func (a *App) executeACPBlockClick(hit acpBlockHit) {
	if hit.Block == nil {
		return
	}
	switch hit.Action {
	case "jump":
		if hit.Path != "" {
			a.jump(hit.Path, max(0, hit.Line-1), 0)
		}
	case "review":
		a.openAgentReview()
	case "inspect":
		a.inspectACPToolBlock(hit.Block)
	case "checkpoint":
		a.chooseNativeAgentCheckpoints()
	case "toggle":
		hit.Block.Collapsed = !hit.Block.Collapsed
		hit.Block.UserToggled = true
		hit.Block.Rev++
	}
}

func (a *App) acpMouse(x, y, wheel int, press, fresh bool, mod tcell.ModMask) bool {
	if a.inADEMode() && a.adeMux != nil {
		for _, lane := range a.effectiveVisibleADELanes() {
			if lane == nil || lane.ACP == nil || !lane.ACP.open || lane.ACP.panelRect.W <= 0 {
				continue
			}
			st := lane.ACP
			inMention := st.mentionOpen && st.mentionRect.contains(x, y)
			if !inMention && !st.panelRect.contains(x, y) {
				continue
			}
			if fresh && lane.ID != a.adeMux.activeLaneID {
				a.switchADELane(lane.ID)
			}
			handled := false
			a.withACPSession(st, func() {
				handled = a.acpMouseActive(lane, x, y, wheel, press, fresh, mod)
			})
			return handled
		}
		return false
	}
	return a.acpMouseActive(nil, x, y, wheel, press, fresh, mod)
}

func (a *App) acpMouseActive(lane *adeLane, x, y, wheel int, press, fresh bool, mod tcell.ModMask) bool {
	if a.acp == nil || !a.acp.open || a.acp.panelRect.W <= 0 {
		return false
	}
	st := a.acp
	copyPaneID := 0
	if lane != nil {
		copyPaneID = lane.ID
	}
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
				switch {
				case qh.Command == "acp.modeDropdown":
					a.openACPModeDropdown(qh.X0, qh.Y)
				case qh.Command == "acp.modelDropdown":
					a.openACPModelDropdown(qh.X0, qh.Y)
				case strings.HasPrefix(qh.Command, "acp.cfgDropdown:"):
					a.openACPConfigOptionDropdown(strings.TrimPrefix(qh.Command, "acp.cfgDropdown:"), qh.X0, qh.Y)
				case qh.Command == "agent.effortDropdown", qh.Command == "agent.cycleEffort":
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
			st.pendingClick = nil
			var matchedHit *acpBlockHit
			for i := range st.blockHits {
				hit := &st.blockHits[i]
				if y >= hit.Y0 && y <= hit.Y1 {
					matchedHit = hit
					for bi, blk := range st.blocks {
						if blk == hit.Block {
							st.selectedBlock = bi
							break
						}
					}
					break
				}
			}
			if a.acpContentRectFor(st).contains(x, y) && a.startSurfaceSelect(copyBoxACP, copyPaneID, nil, nil, 0, x, y, mod) {
				// Defer single-click block action (toggle/jump/inspect) until mouse release
				// so dragging, double-clicking, or triple-clicking cleanly selects & copies text.
				if !a.copyMode && a.clickCount == 1 && mod&tcell.ModShift == 0 && matchedHit != nil && matchedHit.Action != "" && matchedHit.Action != "select" {
					cp := *matchedHit
					st.pendingClick = &cp
				}
				return true
			}
			if !a.copyMode && matchedHit != nil {
				a.executeACPBlockClick(*matchedHit)
				return true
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
	if st.modes != nil && len(st.modes.AvailableModes) > 0 {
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
		return
	}
	// Fallback: cycle a "mode" session configOption for external ACP agents that expose mode via configOptions.
	for _, opt := range st.configOptions {
		if acpConfigOptionKind(opt) == "mode" && len(opt.Options) > 0 {
			nextIdx := 0
			for i, val := range opt.Options {
				if val.Value == opt.CurrentValue {
					nextIdx = (i + 1) % len(opt.Options)
					break
				}
			}
			next := opt.Options[nextIdx]
			optName := opt.Name
			if optName == "" {
				optName = opt.ID
			}
			valLbl := next.Name
			if valLbl == "" {
				valLbl = next.Value
			}
			a.applyACPConfigOption(opt.ID, optName, next.Value, valLbl)
			return
		}
	}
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
