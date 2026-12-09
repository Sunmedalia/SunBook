package ui

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/text"
)

const (
	acpThinkingStreamTailLines = 6
	acpToolPreviewMaxLines     = 12
)

var (
	acpSpinnerUnicode = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	acpSpinnerASCII   = []string{"|", "/", "-", "\\"}
)

func acpSpinnerGlyph(frame int, ascii bool) string {
	if ascii {
		return acpSpinnerASCII[frame%len(acpSpinnerASCII)]
	}
	return acpSpinnerUnicode[frame%len(acpSpinnerUnicode)]
}

func formatBlockDuration(blk *acpTranscriptBlock) string {
	if blk == nil {
		return ""
	}
	if blk.DurationMs > 0 {
		return formatElapsedMs(blk.DurationMs)
	}
	if !blk.StartedAt.IsZero() {
		end := blk.FinishedAt
		if end.IsZero() {
			if blk.Streaming || blk.Status == "in_progress" || blk.Status == "pending" {
				end = time.Now()
			} else {
				return ""
			}
		}
		ms := end.Sub(blk.StartedAt).Milliseconds()
		if ms > 0 {
			return formatElapsedMs(ms)
		}
	}
	return ""
}

func formatElapsedMs(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", max(int64(1), ms))
	}
	secs := float64(ms) / 1000.0
	if secs < 60 {
		return fmt.Sprintf("%.1fs", secs)
	}
	m := int(secs) / 60
	s := int(secs) % 60
	return fmt.Sprintf("%dm%02ds", m, s)
}

func formatCompactTokens(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprintf("%d", n)
}

// summarizeToolArgs extracts a crisp 1-line human preview from raw JSON tool input.
func summarizeToolArgs(toolName string, raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || len(obj) == 0 {
		return ""
	}
	pickStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := obj[k]; ok {
				s := strings.TrimSpace(fmt.Sprint(v))
				if s != "" && s != "<nil>" {
					return s
				}
			}
		}
		return ""
	}
	switch toolName {
	case "read_file", "write_file", "edit_file":
		p := pickStr("path", "file_path")
		if sl, ok := obj["start_line"]; ok {
			if el, ok2 := obj["end_line"]; ok2 {
				return fmt.Sprintf("%s:%v-%v", p, sl, el)
			}
			return fmt.Sprintf("%s:%v", p, sl)
		}
		return p
	case "search_files":
		q := pickStr("pattern", "query")
		if dir := pickStr("path", "glob"); dir != "" {
			return fmt.Sprintf("%q in %s", q, dir)
		}
		if q != "" {
			return fmt.Sprintf("%q", q)
		}
	case "run_command":
		cmd := pickStr("command", "cmd")
		if cmd != "" {
			line, _, _ := strings.Cut(cmd, "\n")
			return "$ " + line
		}
	case "code_intel":
		act := pickStr("action")
		target := pickStr("path", "query")
		if act != "" && target != "" {
			return act + " " + target
		}
		return act
	case "git_inspect":
		act := pickStr("action")
		ref := pickStr("path", "ref")
		if act != "" && ref != "" {
			return act + " " + ref
		}
		return act
	case "load_skill":
		return pickStr("name")
	case "mcp_read_resource":
		srv := pickStr("server")
		uri := pickStr("uri")
		if srv != "" && uri != "" {
			return srv + " " + uri
		}
		return uri
	case "spawn_subagent":
		role := pickStr("role")
		prompt := pickStr("prompt")
		if role != "" && prompt != "" {
			return "[" + role + "] " + prompt
		}
		return prompt
	}
	// Generic fallback: show first 2 compact key=value pairs.
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		if isSensitiveToolArgKey(k) {
			parts = append(parts, k+"=***")
			continue
		}
		val := strings.TrimSpace(fmt.Sprint(obj[k]))
		val, _, _ = strings.Cut(val, "\n")
		if len(val) > 36 {
			val = val[:35] + "…"
		}
		parts = append(parts, k+"="+val)
		if len(parts) >= 2 {
			break
		}
	}
	return strings.Join(parts, " ")
}

func formatToolArgsLines(raw json.RawMessage, maxW int) []string {
	if len(raw) == 0 {
		return nil
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || len(obj) == 0 {
		return nil
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var lines []string
	for _, k := range keys {
		val := ""
		if isSensitiveToolArgKey(k) {
			val = "••••••"
		} else {
			switch v := obj[k].(type) {
			case string:
				line, _, hasNL := strings.Cut(v, "\n")
				if hasNL {
					val = fmt.Sprintf("%q (+%d lines)", truncatePlain(line, 44), strings.Count(v, "\n"))
				} else {
					val = truncatePlain(line, max(16, maxW-len(k)-6))
				}
			default:
				b, _ := json.Marshal(v)
				val = truncatePlain(string(b), max(16, maxW-len(k)-6))
			}
		}
		lines = append(lines, fmt.Sprintf("%s: %s", k, val))
		if len(lines) >= 5 {
			if len(keys) > 5 {
				lines = append(lines, fmt.Sprintf("… +%d more arg(s)", len(keys)-5))
			}
			break
		}
	}
	return lines
}

func isSensitiveToolArgKey(k string) bool {
	low := strings.ToLower(strings.TrimSpace(k))
	for _, needle := range []string{"secret", "token", "password", "passwd", "apikey", "api_key", "authorization", "credential", "private_key"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func truncatePlain(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if maxBytes <= 3 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes - 1
	for cut > 0 && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// acpBlockRowMeta maps rendered rows inside a block to interactive mouse actions.
type acpBlockRowMeta struct {
	action string // "toggle" | "jump" | "review" | "inspect" | "checkpoint" | "select"
	path   string
	line   int
}

// renderACPBlockLines returns cached markdownLine rows for blk, re-rendering
// ONLY when blk.Rev, panel width, or themeSeq changes (O(1) for completed blocks).
func (a *App) renderACPBlockLines(blk *acpTranscriptBlock, width int) []markdownLine {
	lines, _ := a.renderACPBlockLinesWithMeta(blk, width)
	return lines
}

func (a *App) renderACPBlockLinesWithMeta(blk *acpTranscriptBlock, width int) ([]markdownLine, []acpBlockRowMeta) {
	if blk == nil || width <= 0 {
		return nil, nil
	}
	if blk.cachedWidth == width && blk.cachedThemeSeq == a.themeSeq && blk.cachedRev == blk.Rev && blk.cachedLines != nil {
		return blk.cachedLines, a.computeACPBlockRowMeta(blk, len(blk.cachedLines))
	}

	var (
		lines []markdownLine
		metas []acpBlockRowMeta
	)
	addRow := func(ml markdownLine, meta acpBlockRowMeta) {
		lines = append(lines, ml)
		metas = append(metas, meta)
	}

	ascii := a.effectiveActivityIcons() == "ascii"
	termPal := a.usesTerminalPalette()
	showTS := a.cfg.NativeAgent.UI.EffectiveShowTimestamps()
	showArgs := a.cfg.NativeAgent.UI.EffectiveShowToolArgs()
	thinkMode := a.cfg.NativeAgent.UI.EffectiveThinkingDisplay()
	animFrame := 0
	if a.acp != nil {
		animFrame = a.acp.animFrame
	}

	baseBg := a.base.GetBackground()
	accentStyle := a.accent.Background(baseBg).Bold(true)
	mutedStyle := a.base.Foreground(a.colors.muted)
	dimBorderStyle := a.base.Foreground(a.colors.border)
	infoStyle := a.base.Foreground(a.colors.info)
	folderStyle := a.base.Foreground(a.colors.folder)
	successStyle := a.base.Foreground(a.colors.success)
	warnStyle := a.base.Foreground(a.colors.warning)
	dangerStyle := a.base.Foreground(a.colors.danger)

	userBg := baseBg
	if !termPal {
		userBg = mix(baseBg, a.accent.GetForeground(), 8)
	}
	userTextStyle := a.base.Background(userBg)
	userHeaderStyle := a.accent.Background(userBg).Bold(true)
	userMutedStyle := a.base.Background(userBg).Foreground(a.colors.muted)
	userChipStyle := a.base.Background(a.colors.raised).Foreground(a.colors.info)

	thoughtBg := baseBg
	thoughtFg := a.colors.muted
	thoughtHdrFg := a.colors.muted
	interFg := a.colors.muted
	if !termPal {
		thoughtBg = mix(baseBg, a.colors.inset, 55)
		thoughtFg = mix(baseBg, a.base.GetForeground(), 44)
		thoughtHdrFg = mix(baseBg, a.colors.muted, 72)
		interFg = mix(baseBg, a.base.GetForeground(), 76)
	} else {
		thoughtFg = a.colors.disabled
	}
	thoughtBgStyle := a.base.Background(thoughtBg)
	thoughtRailStyle := thoughtBgStyle.Foreground(a.colors.border)
	thoughtHdrStyle := thoughtBgStyle.Foreground(thoughtHdrFg)
	thoughtTextStyle := thoughtBgStyle.Foreground(thoughtFg).Italic(true)
	thoughtDimStyle := a.base.Foreground(thoughtFg)
	interTextStyle := a.base.Foreground(interFg)
	resultHeaderStyle := successStyle.Bold(true)

	switch blk.Kind {
	case acpBlockUser:
		rail := "▎ "
		if ascii {
			rail = "> "
		}
		ts := ""
		if showTS && !blk.CreatedAt.IsZero() {
			ts = blk.CreatedAt.Local().Format("15:04")
		}
		headerRuns := markdownLine{
			{Text: rail, Style: &userHeaderStyle},
			{Text: "You", Style: &userHeaderStyle},
		}
		usedW := text.Width(rail+"You", 4)
		for _, ch := range blk.Chips {
			tag := " [" + ch + "]"
			tw := text.Width(tag, 4)
			if usedW+tw+len(ts)+2 > width {
				break
			}
			st := userChipStyle
			if strings.HasPrefix(ch, "skill:") {
				st = a.base.Background(userBg).Foreground(a.colors.info)
			} else if strings.HasPrefix(ch, "mcp:") {
				st = a.base.Background(userBg).Foreground(a.colors.folder)
			} else if strings.HasPrefix(ch, "diag:") {
				st = a.base.Background(userBg).Foreground(a.colors.warning)
			} else {
				st = a.base.Background(userBg).Foreground(a.colors.muted)
			}
			headerRuns = append(headerRuns, markdownRun{Text: tag, Style: &st})
			usedW += tw
		}
		if ts != "" {
			pad := width - usedW - text.Width(ts, 4)
			if pad >= 1 {
				headerRuns = append(headerRuns,
					markdownRun{Text: strings.Repeat(" ", pad), Style: &userTextStyle},
					markdownRun{Text: ts, Style: &userMutedStyle},
				)
			}
		} else if pad := width - usedW; pad > 0 {
			headerRuns = append(headerRuns, markdownRun{Text: strings.Repeat(" ", pad), Style: &userTextStyle})
		}
		addRow(headerRuns, acpBlockRowMeta{action: "select"})

		bodyW := max(8, width-text.Width(rail, 4)-1)
		for _, wrapped := range wrapPlainText(blk.Text.String(), bodyW) {
			pad := max(0, width-text.Width(rail, 4)-text.Width(wrapped, 4))
			addRow(markdownLine{
				{Text: rail, Style: &userHeaderStyle},
				{Text: wrapped + strings.Repeat(" ", pad), Style: &userTextStyle},
			}, acpBlockRowMeta{action: "select"})
		}
		addRow(markdownLine{}, acpBlockRowMeta{})

	case acpBlockThought:
		if blk.RedactedThinking {
			lockIcon := "🔒"
			if ascii {
				lockIcon = "[*]"
			}
			lbl := fmt.Sprintf("  ▸ %s Encrypted reasoning preserved", lockIcon)
			addRow(markdownLine{{Text: fitLabel(lbl, width), Style: &thoughtDimStyle}}, acpBlockRowMeta{action: "toggle"})
			break
		}
		raw := strings.TrimSpace(blk.Text.String())
		nLines := 0
		if raw != "" {
			nLines = strings.Count(raw, "\n") + 1
		}
		dur := formatBlockDuration(blk)
		metaParts := []string{}
		if dur != "" {
			metaParts = append(metaParts, dur)
		}
		if nLines > 0 {
			metaParts = append(metaParts, fmt.Sprintf("%d lines", nLines))
		}
		metaSuffix := ""
		if len(metaParts) > 0 {
			metaSuffix = " · " + strings.Join(metaParts, " · ")
		}

		if blk.Collapsed {
			icon := "▸"
			lbl := "Thought"
			if blk.Streaming {
				lbl = acpSpinnerGlyph(animFrame, ascii) + " Thinking…"
			}
			textRow := fmt.Sprintf("  %s %s%s", icon, lbl, metaSuffix)
			addRow(markdownLine{{Text: fitLabel(textRow, width), Style: &thoughtDimStyle}}, acpBlockRowMeta{action: "toggle"})
		} else {
			isRollingPreview := blk.Streaming && !blk.UserToggled && thinkMode == config.ThinkingDisplayStreamCollapse
			rail := "  ┆ "
			if ascii {
				rail = "  . "
			}
			railW := text.Width(rail, 4)
			innerW := max(8, width-railW)
			titleText := "▾ Thought"
			if blk.Streaming {
				titleText = acpSpinnerGlyph(animFrame, ascii) + " Thinking…"
			}
			hdrLine := titleText + metaSuffix
			if isRollingPreview {
				hdrLine += " · live"
			}
			fitHdr := fitLabel(hdrLine, innerW)
			hdrPad := max(0, width-railW-text.Width(fitHdr, 4))
			addRow(markdownLine{
				{Text: rail, Style: &thoughtRailStyle},
				{Text: fitHdr + strings.Repeat(" ", hdrPad), Style: &thoughtHdrStyle},
			}, acpBlockRowMeta{action: "toggle"})

			wrappedAll := wrapPlainText(raw, innerW)
			displayLines := wrappedAll
			if isRollingPreview && len(wrappedAll) > acpThinkingStreamTailLines {
				omitted := len(wrappedAll) - acpThinkingStreamTailLines
				omitTxt := fitLabel(fmt.Sprintf("… %d earlier lines", omitted), innerW)
				omitPad := max(0, width-railW-text.Width(omitTxt, 4))
				addRow(markdownLine{
					{Text: rail, Style: &thoughtRailStyle},
					{Text: omitTxt + strings.Repeat(" ", omitPad), Style: &thoughtHdrStyle},
				}, acpBlockRowMeta{action: "toggle"})
				displayLines = wrappedAll[len(wrappedAll)-acpThinkingStreamTailLines:]
			}
			for _, wl := range displayLines {
				pad := max(0, width-railW-text.Width(wl, 4))
				addRow(markdownLine{
					{Text: rail, Style: &thoughtRailStyle},
					{Text: wl + strings.Repeat(" ", pad), Style: &thoughtTextStyle},
				}, acpBlockRowMeta{action: "toggle"})
			}
			addRow(markdownLine{}, acpBlockRowMeta{})
		}

	case acpBlockAssistant:
		// Layer 2: Intermediate narration emitted before tool/subagent calls renders
		// softly on the vertical process rail so it visually groups with execution steps.
		if blk.Intermediate {
			rail := "  │ "
			if ascii {
				rail = "  | "
			}
			railW := text.Width(rail, 4)
			bodyW := max(8, width-railW)
			for _, wrapped := range wrapPlainText(strings.TrimSpace(blk.Text.String()), bodyW) {
				addRow(markdownLine{
					{Text: rail, Style: &dimBorderStyle},
					{Text: wrapped, Style: &interTextStyle},
				}, acpBlockRowMeta{action: "select"})
			}
			break
		}

		// Layer 3: Final output / result with a single clean header (no duplicated Result lines).
		bar := "▎ "
		star := "✦ "
		dash := "─"
		if ascii {
			bar = "| "
			star = "* "
			dash = "-"
		}
		modelTag := ""
		if blk.Model != "" {
			modelTag = " · " + shortModelLabel(blk.Model)
		} else if a.acp != nil && a.acp.agentName != "" && !isNativeAgentID(a.acp.agentID) {
			modelTag = " · " + a.acp.agentName
		}
		ts := ""
		if showTS && !blk.CreatedAt.IsZero() {
			ts = blk.CreatedAt.Local().Format("15:04")
		}
		if blk.HasPriorProcess {
			// Single unified separator-header clearly dividing prior thinking/tools from the final result.
			leftDash := dash + dash + " "
			title := star + "Result"
			hdrRuns := markdownLine{
				{Text: leftDash, Style: &dimBorderStyle},
				{Text: title, Style: &resultHeaderStyle},
			}
			used := text.Width(leftDash+title, 4)
			tsW := 0
			if ts != "" {
				tsW = text.Width(" "+ts, 4)
			}
			if modelTag != "" {
				avail := max(0, width-used-tsW-4)
				if avail > 4 {
					fitMod := fitLabel(modelTag, avail)
					hdrRuns = append(hdrRuns, markdownRun{Text: fitMod, Style: &mutedStyle})
					used += text.Width(fitMod, 4)
				}
			}
			rem := width - used - tsW
			if rem >= 2 {
				hdrRuns = append(hdrRuns, markdownRun{Text: " " + strings.Repeat(dash, rem-1), Style: &dimBorderStyle})
			} else if rem == 1 {
				hdrRuns = append(hdrRuns, markdownRun{Text: " "})
			}
			if ts != "" && width-used >= tsW {
				hdrRuns = append(hdrRuns, markdownRun{Text: " " + ts, Style: &mutedStyle})
			}
			addRow(hdrRuns, acpBlockRowMeta{action: "select"})
		} else {
			heading := "Assistant"
			hdrRuns := markdownLine{
				{Text: bar, Style: &resultHeaderStyle},
				{Text: star + heading, Style: &resultHeaderStyle},
			}
			used := text.Width(bar+star+heading, 4)
			if modelTag != "" {
				avail := max(0, width-used-text.Width(ts, 4)-2)
				if avail > 4 {
					fitMod := fitLabel(modelTag, avail)
					hdrRuns = append(hdrRuns, markdownRun{Text: fitMod, Style: &mutedStyle})
					used += text.Width(fitMod, 4)
				}
			}
			if ts != "" {
				if pad := width - used - text.Width(ts, 4); pad >= 1 {
					hdrRuns = append(hdrRuns,
						markdownRun{Text: strings.Repeat(" ", pad)},
						markdownRun{Text: ts, Style: &mutedStyle},
					)
				}
			}
			addRow(hdrRuns, acpBlockRowMeta{action: "select"})
		}

		src := blk.Text.String()
		bodyW := max(8, width-2)
		var mdLines []markdownLine
		if len(src) > 64*1024 {
			for _, wrapped := range wrapPlainText(src, bodyW) {
				mdLines = append(mdLines, markdownLine{{Text: wrapped}})
			}
		} else {
			opts := markdownRenderOptions{
				Base:            a.base,
				Colors:          a.colors,
				Accent:          a.accent.GetForeground(),
				Syntax:          a.themeSyntax,
				Font:            a.fontDisplay(),
				TerminalPalette: termPal,
				HighlightCode:   true,
			}
			doc := renderMarkdownDocument(src, bodyW, opts)
			mdLines = doc.Lines
		}
		if blk.Streaming {
			cursor := " ▍"
			if ascii {
				cursor = " _"
			}
			if len(mdLines) == 0 {
				mdLines = append(mdLines, markdownLine{{Text: cursor, Style: &accentStyle}})
			} else {
				last := len(mdLines) - 1
				mdLines[last] = append(mdLines[last], markdownRun{Text: cursor, Style: &accentStyle})
			}
		}
		for _, ml := range mdLines {
			prefixed := make(markdownLine, 0, len(ml)+1)
			prefixed = append(prefixed, markdownRun{Text: "  "})
			prefixed = append(prefixed, ml...)
			addRow(prefixed, acpBlockRowMeta{action: "select"})
		}
		if !blk.Streaming && blk.Usage != nil && (blk.Usage.TotalPromptTokens() > 0 || blk.Usage.OutputTokens > 0) {
			var parts []string
			parts = append(parts, fmt.Sprintf("%s in / %s out",
				formatCompactTokens(blk.Usage.TotalPromptTokens()),
				formatCompactTokens(blk.Usage.OutputTokens)))
			if hit := blk.Usage.CacheHitRatio(); hit > 0 {
				parts = append(parts, fmt.Sprintf("cache %.0f%%", hit*100))
			}
			if cost := blk.Usage.EstimatedCostUSD(); cost > 0 {
				parts = append(parts, fmt.Sprintf("$%.4f", cost))
			}
			if dur := formatBlockDuration(blk); dur != "" {
				parts = append(parts, dur)
			}
			footer := "  ↳ " + strings.Join(parts, " · ")
			addRow(markdownLine{{Text: fitLabel(footer, width), Style: &mutedStyle}}, acpBlockRowMeta{action: "select"})
		}
		addRow(markdownLine{}, acpBlockRowMeta{})

	case acpBlockPlan:
		doneCount := 0
		for _, e := range blk.Plan {
			if e.Status == "completed" {
				doneCount++
			}
		}
		totalCount := len(blk.Plan)
		barW := 10
		filled := 0
		if totalCount > 0 {
			filled = (doneCount * barW) / totalCount
		}
		barFull := "━"
		barEmpty := "─"
		if ascii {
			barFull, barEmpty = "=", "-"
		}
		hdr := fmt.Sprintf("▎ Plan  %d/%d  ", doneCount, totalCount)
		addRow(markdownLine{
			{Text: hdr, Style: &accentStyle},
			{Text: strings.Repeat(barFull, filled), Style: &successStyle},
			{Text: strings.Repeat(barEmpty, max(0, barW-filled)), Style: &dimBorderStyle},
		}, acpBlockRowMeta{action: "select"})
		for _, e := range blk.Plan {
			mark := "○ "
			st := &mutedStyle
			if ascii {
				mark = "[ ] "
			}
			switch e.Status {
			case "in_progress":
				mark = "◐ "
				if ascii {
					mark = "[~] "
				}
				wBold := warnStyle.Bold(true)
				st = &wBold
			case "completed":
				mark = "● "
				if ascii {
					mark = "[x] "
				}
				st = &successStyle
			}
			addRow(markdownLine{
				{Text: "│ ", Style: &dimBorderStyle},
				{Text: fitLabel(mark+e.Content, max(6, width-2)), Style: st},
			}, acpBlockRowMeta{action: "select"})
		}
		addRow(markdownLine{}, acpBlockRowMeta{})

	case acpBlockToolCall:
		statusIcon := acpSpinnerGlyph(animFrame, ascii)
		statusStyle := warnStyle
		switch blk.Status {
		case "completed":
			statusIcon = "✓"
			if ascii {
				statusIcon = "+"
			}
			statusStyle = successStyle
		case "failed":
			statusIcon = "✗"
			if ascii {
				statusIcon = "!"
			}
			statusStyle = dangerStyle
		}
		catIcon, catStyle := a.acpToolCategoryGlyph(blk, ascii)
		arrow := "▸"
		if !blk.Collapsed {
			arrow = "▾"
		}
		title := blk.Title
		if title == "" {
			title = blk.ToolName
		}
		if title == "" {
			title = blk.ToolKind
		}
		if title == "" {
			title = "Tool call"
		}
		argInline := blk.ArgSummary
		if argInline != "" && strings.Contains(title, argInline) {
			argInline = ""
		}
		dur := formatBlockDuration(blk)

		// Build structured header line with semantic colors.
		var hdrRuns markdownLine
		prefix := arrow + " "
		if !blk.Collapsed {
			if ascii {
				prefix = "+- v "
			} else {
				prefix = "╭─ ▾ "
			}
		}
		hdrRuns = append(hdrRuns,
			markdownRun{Text: prefix, Style: &dimBorderStyle},
			markdownRun{Text: statusIcon + " ", Style: &statusStyle},
			markdownRun{Text: catIcon + " ", Style: &catStyle},
		)
		usedW := text.Width(prefix+statusIcon+" "+catIcon+" ", 4)
		if blk.MCPServer != "" {
			badge := "[MCP:" + blk.MCPServer + "] "
			hdrRuns = append(hdrRuns, markdownRun{Text: badge, Style: &folderStyle})
			usedW += text.Width(badge, 4)
		} else if blk.SubagentRole != "" {
			badge := "[Sub:" + blk.SubagentRole + "] "
			hdrRuns = append(hdrRuns, markdownRun{Text: badge, Style: &accentStyle})
			usedW += text.Width(badge, 4)
		}
		rightReserve := 0
		diffTag := ""
		if blk.DiffAdded > 0 || blk.DiffRem > 0 {
			diffTag = fmt.Sprintf(" +%d -%d", blk.DiffAdded, blk.DiffRem)
			rightReserve += text.Width(diffTag, 4)
		}
		if dur != "" {
			rightReserve += text.Width("  "+dur, 4)
		}
		titleAvail := max(6, width-usedW-rightReserve)
		titleText := title
		if argInline != "" && text.Width(titleText+"  "+argInline, 4) <= titleAvail+12 {
			hdrRuns = append(hdrRuns,
				markdownRun{Text: fitLabel(titleText, titleAvail), Style: &catStyle},
			)
			rem := titleAvail - text.Width(fitLabel(titleText, titleAvail), 4)
			if rem > 4 {
				hdrRuns = append(hdrRuns, markdownRun{Text: fitLabel("  "+argInline, rem), Style: &mutedStyle})
			}
		} else {
			hdrRuns = append(hdrRuns, markdownRun{Text: fitLabel(titleText, titleAvail), Style: &catStyle})
		}
		if diffTag != "" {
			addPart := fmt.Sprintf(" +%d", blk.DiffAdded)
			remPart := fmt.Sprintf(" -%d", blk.DiffRem)
			hdrRuns = append(hdrRuns,
				markdownRun{Text: addPart, Style: &successStyle},
				markdownRun{Text: remPart, Style: &dangerStyle},
			)
		}
		if dur != "" {
			hdrRuns = append(hdrRuns, markdownRun{Text: "  " + dur, Style: &mutedStyle})
		}
		addRow(hdrRuns, acpBlockRowMeta{action: "toggle"})

		if !blk.Collapsed {
			rail := "│ "
			botLine := "╰" + strings.Repeat("─", max(0, min(width-1, 24)))
			if ascii {
				rail = "| "
				botLine = "+-" + strings.Repeat("-", max(0, min(width-2, 22)))
			}
			innerW := max(8, width-3)
			if showArgs && len(blk.RawInput) > 0 {
				for _, argLine := range formatToolArgsLines(blk.RawInput, innerW) {
					addRow(markdownLine{
						{Text: rail, Style: &dimBorderStyle},
						{Text: fitLabel(argLine, innerW), Style: &mutedStyle},
					}, acpBlockRowMeta{action: "toggle"})
				}
			}
			for _, loc := range blk.Locations {
				locLbl := "↳ " + a.workspaceRelPath(loc.Path)
				lineNo := 0
				if loc.Line != nil && *loc.Line > 0 {
					lineNo = *loc.Line
					locLbl += fmt.Sprintf(":%d", lineNo)
				}
				addRow(markdownLine{
					{Text: rail, Style: &dimBorderStyle},
					{Text: fitLabel(locLbl, innerW), Style: &accentStyle},
				}, acpBlockRowMeta{action: "jump", path: loc.Path, line: lineNo})
			}
			if len(blk.DiffPaths) > 0 {
				reviewLbl := fmt.Sprintf("± +%d -%d across %d file(s) · [Open Diff Review]", blk.DiffAdded, blk.DiffRem, len(blk.DiffPaths))
				addRow(markdownLine{
					{Text: rail, Style: &dimBorderStyle},
					{Text: fitLabel(reviewLbl, innerW), Style: &warnStyle},
				}, acpBlockRowMeta{action: "review", path: blk.DiffPaths[0]})
			}
			if blk.TermTail != "" {
				for _, tl := range strings.Split(tailLines(blk.TermTail, 8), "\n") {
					addRow(markdownLine{
						{Text: rail, Style: &dimBorderStyle},
						{Text: fitLabel("$ "+tl, innerW), Style: &mutedStyle},
					}, acpBlockRowMeta{action: "inspect"})
				}
			}
			if blk.Text.Len() > 0 {
				rawOut := strings.TrimRight(strings.ReplaceAll(blk.Text.String(), "\r\n", "\n"), "\n")
				outLines := strings.Split(rawOut, "\n")
				truncated := len(outLines) > acpToolPreviewMaxLines || blk.SpillPath != ""
				showLines := outLines
				if len(showLines) > acpToolPreviewMaxLines {
					showLines = showLines[len(showLines)-acpToolPreviewMaxLines:]
				}
				outStyle := mutedStyle
				if blk.IsError || blk.Status == "failed" {
					outStyle = dangerStyle
				}
				for _, pl := range showLines {
					addRow(markdownLine{
						{Text: rail, Style: &dimBorderStyle},
						{Text: fitLabel(pl, innerW), Style: &outStyle},
					}, acpBlockRowMeta{action: "inspect"})
				}
				if truncated {
					lbl := fmt.Sprintf("[View Full Output (%d lines) · Enter/o/click]", len(outLines))
					if blk.SpillPath != "" {
						lbl = "[View Full Spilled Output · Enter/o/click]"
					}
					addRow(markdownLine{
						{Text: rail, Style: &dimBorderStyle},
						{Text: fitLabel(lbl, innerW), Style: &infoStyle},
					}, acpBlockRowMeta{action: "inspect"})
				}
			}
			addRow(markdownLine{{Text: fitLabel(botLine, width), Style: &dimBorderStyle}}, acpBlockRowMeta{action: "toggle"})
		}

	case acpBlockSystem:
		msg := strings.TrimSpace(blk.Text.String())
		prefix := "· "
		st := &mutedStyle
		action := "select"
		switch blk.SystemKind {
		case "error":
			prefix = "✗ "
			if ascii {
				prefix = "! "
			}
			st = &dangerStyle
		case "checkpoint":
			prefix = "⚑ "
			if ascii {
				prefix = "# "
			}
			st = &warnStyle
			action = "checkpoint"
			if !strings.Contains(strings.ToLower(msg), "rewind") {
				msg += "  [Rewind]"
			}
		case "compaction":
			prefix = "⊟ "
			if ascii {
				prefix = "= "
			}
			st = &infoStyle
		case "skill":
			prefix = "◆ "
			if ascii {
				prefix = "* "
			}
			st = &infoStyle
		case "mcp":
			prefix = "⬡ "
			if ascii {
				prefix = "@ "
			}
			st = &folderStyle
		default:
			if strings.Contains(strings.ToLower(msg), "fail") || strings.Contains(strings.ToLower(msg), "error") {
				st = &dangerStyle
			}
		}
		for _, wrapped := range wrapPlainText(prefix+msg, width) {
			addRow(markdownLine{{Text: wrapped, Style: st}}, acpBlockRowMeta{action: action})
		}
	}

	blk.cachedWidth = width
	blk.cachedThemeSeq = a.themeSeq
	blk.cachedRev = blk.Rev
	blk.cachedLines = lines
	return lines, metas
}

func (a *App) acpToolCategoryGlyph(blk *acpTranscriptBlock, ascii bool) (string, tcell.Style) {
	baseBg := a.base.GetBackground()
	if blk.MCPServer != "" {
		if ascii {
			return "M", a.base.Foreground(a.colors.folder).Bold(true)
		}
		return "⬡", a.base.Foreground(a.colors.folder).Bold(true)
	}
	if blk.SubagentRole != "" {
		if ascii {
			return "S", a.accent.Background(baseBg).Bold(true)
		}
		return "◈", a.accent.Background(baseBg).Bold(true)
	}
	switch blk.ToolKind {
	case "edit":
		if ascii {
			return "E", a.base.Foreground(a.colors.warning).Bold(true)
		}
		return "✎", a.base.Foreground(a.colors.warning).Bold(true)
	case "execute":
		return "$", a.accent.Background(baseBg).Bold(true)
	case "search":
		if ascii {
			return "/", a.base.Foreground(a.colors.folder)
		}
		return "⌕", a.base.Foreground(a.colors.folder)
	case "read":
		if ascii {
			return "R", a.base.Foreground(a.colors.info)
		}
		return "◇", a.base.Foreground(a.colors.info)
	case "delete":
		if ascii {
			return "X", a.base.Foreground(a.colors.danger)
		}
		return "⌫", a.base.Foreground(a.colors.danger)
	default:
		if ascii {
			return "*", a.base.Foreground(a.colors.info)
		}
		return "⚙", a.base.Foreground(a.colors.info)
	}
}

func (a *App) computeACPBlockRowMeta(blk *acpTranscriptBlock, n int) []acpBlockRowMeta {
	metas := make([]acpBlockRowMeta, n)
	if blk == nil || n == 0 {
		return metas
	}
	switch blk.Kind {
	case acpBlockThought:
		for i := range metas {
			metas[i] = acpBlockRowMeta{action: "toggle"}
		}
	case acpBlockSystem:
		act := "select"
		if blk.SystemKind == "checkpoint" {
			act = "checkpoint"
		}
		for i := range metas {
			metas[i] = acpBlockRowMeta{action: act}
		}
	case acpBlockToolCall:
		metas[0] = acpBlockRowMeta{action: "toggle"}
		if blk.Collapsed {
			return metas
		}
		row := 1
		if a.cfg.NativeAgent.UI.EffectiveShowToolArgs() && len(blk.RawInput) > 0 {
			argLines := formatToolArgsLines(blk.RawInput, 80)
			for i := 0; i < len(argLines) && row < n; i++ {
				metas[row] = acpBlockRowMeta{action: "toggle"}
				row++
			}
		}
		for _, loc := range blk.Locations {
			if row >= n {
				break
			}
			lineNo := 0
			if loc.Line != nil {
				lineNo = *loc.Line
			}
			metas[row] = acpBlockRowMeta{action: "jump", path: loc.Path, line: lineNo}
			row++
		}
		if len(blk.DiffPaths) > 0 && row < n {
			metas[row] = acpBlockRowMeta{action: "review", path: blk.DiffPaths[0]}
			row++
		}
		for ; row < n-1; row++ {
			metas[row] = acpBlockRowMeta{action: "inspect"}
		}
		if n > 1 {
			metas[n-1] = acpBlockRowMeta{action: "toggle"}
		}
	default:
		for i := range metas {
			metas[i] = acpBlockRowMeta{action: "select"}
		}
	}
	return metas
}

func (a *App) renderACPWelcomeLines(st *acpState, width int) []markdownLine {
	accent := a.accent.Background(a.base.GetBackground()).Bold(true)
	muted := a.base.Foreground(a.colors.muted)
	info := a.base.Foreground(a.colors.info)
	folder := a.base.Foreground(a.colors.folder)
	border := a.base.Foreground(a.colors.border)
	ascii := a.effectiveActivityIcons() == "ascii"

	star := "✦ "
	rule := strings.Repeat("─", max(4, min(width, 44)))
	if ascii {
		star = "* "
		rule = strings.Repeat("-", max(4, min(width, 44)))
	}

	agentLbl := st.agentName
	if agentLbl == "" {
		agentLbl = "SunBook Native Agent"
	}
	modeLbl := "auto"
	if st.modes != nil && st.modes.CurrentModeID != "" {
		modeLbl = st.modes.CurrentModeID
	}
	skillCount := a.agentEnabledSkillCount()
	mcpConn, mcpTotal := a.agentMCPCounts()

	lines := []markdownLine{
		{},
		{{Text: fitLabel(star+"SunBook Agent Workspace", width), Style: &accent}},
		{{Text: rule, Style: &border}},
		{
			{Text: "Agent:  ", Style: &muted},
			{Text: fitLabel(agentLbl+" · "+modeLbl, max(6, width-8)), Style: &info},
		},
		{
			{Text: "Skills: ", Style: &muted},
			{Text: fmt.Sprintf("%d enabled", skillCount), Style: &info},
			{Text: "   MCP: ", Style: &muted},
			{Text: fmt.Sprintf("%d/%d connected", mcpConn, mcpTotal), Style: &folder},
		},
		{},
		{{Text: fitLabel("Quick Start:", width), Style: &accent}},
		{{Text: fitLabel("  @file / @selection / @diagnostics / @skill: / @mcp:", width), Style: &muted}},
		{{Text: fitLabel("  /auto  /plan  /ask  /bypass  /context  /compact", width), Style: &muted}},
		{{Text: fitLabel("  Shortcuts: F1 → Help: Keyboard Shortcuts", width), Style: &muted}},
	}
	return lines
}

func wrapPlainText(s string, width int) []string {
	if width <= 4 {
		return []string{s}
	}
	rawLines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	var out []string
	for _, rl := range rawLines {
		if rl == "" {
			out = append(out, "")
			continue
		}
		for len(rl) > 0 {
			if text.Width(rl, 4) <= width {
				out = append(out, rl)
				break
			}
			cut := text.Offset(rl, width, 4)
			if cut <= 0 {
				cut = text.Snap(rl, min(len(rl), 1))
				if cut == 0 {
					cut = len(rl)
				}
			}
			// Try breaking cleanly on whitespace when possible.
			if sp := strings.LastIndexAny(rl[:cut], " \t"); sp > cut/2 {
				cut = sp + 1
			}
			out = append(out, strings.TrimRight(rl[:cut], " "))
			rl = rl[cut:]
		}
	}
	return out
}

func acpStatusBadgeStyle(a *App, st *acpState) (string, tcell.Style) {
	base := a.chrome.Background(a.colors.raised)
	if st == nil {
		return " STOPPED ", base.Foreground(a.colors.muted)
	}
	if st.permQueue != nil && st.permQueue.Len() > 0 {
		return fmt.Sprintf(" PERM (%d) ", st.permQueue.Len()), base.Foreground(a.colors.warning).Bold(true)
	}
	if st.viewingSnapshot {
		return " SNAPSHOT ", base.Foreground(a.colors.info).Bold(true)
	}
	ascii := a.effectiveActivityIcons() == "ascii"
	switch st.state {
	case "starting", "initializing":
		return " " + acpSpinnerGlyph(st.animFrame, ascii) + " STARTING ", base.Foreground(a.colors.warning).Bold(true)
	case "ready":
		dot := "●"
		if ascii {
			dot = "*"
		}
		return " " + dot + " READY ", base.Foreground(a.colors.success).Bold(true)
	case "prompting":
		elapsed := ""
		if !st.turnStartedAt.IsZero() {
			ms := time.Since(st.turnStartedAt).Milliseconds()
			if ms >= 1000 {
				elapsed = " " + formatElapsedMs(ms)
			}
		}
		return " " + acpSpinnerGlyph(st.animFrame, ascii) + " WORKING" + elapsed + " ", base.Foreground(a.accent.GetForeground()).Bold(true)
	case "waiting_permission":
		return fmt.Sprintf(" PERM (%d) ", st.permQueue.Len()), base.Foreground(a.colors.warning).Bold(true)
	case "cancelling":
		return " STOPPING… ", base.Foreground(a.colors.warning)
	case "auth_required":
		return " AUTH ", base.Foreground(a.colors.warning).Bold(true)
	case "error":
		return " ERROR ", base.Foreground(a.colors.danger).Bold(true)
	default:
		return " IDLE ", base.Foreground(a.colors.muted)
	}
}

func acpChipSummaryPath(p string) string {
	return filepath.Base(p)
}
