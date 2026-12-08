package ui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

// renderACPBlockLines returns cached markdownLine rows for blk, re-rendering
// ONLY when blk.Rev, panel width, or themeSeq changes (O(1) for completed blocks).
func (a *App) renderACPBlockLines(blk *acpTranscriptBlock, width int) []markdownLine {
	if blk == nil || width <= 0 {
		return nil
	}
	if blk.cachedWidth == width && blk.cachedThemeSeq == a.themeSeq && blk.cachedRev == blk.Rev && blk.cachedLines != nil {
		return blk.cachedLines
	}

	var lines []markdownLine
	accentStyle := a.accent.Background(a.base.GetBackground()).Bold(true)
	mutedStyle := a.base.Foreground(a.colors.muted)
	successStyle := a.base.Foreground(a.colors.success)
	warnStyle := a.base.Foreground(a.colors.warning)
	dangerStyle := a.base.Foreground(a.colors.danger)

	switch blk.Kind {
	case acpBlockUser:
		header := "▸ You"
		if len(blk.Chips) > 0 {
			header += "  " + strings.Join(blk.Chips, " · ")
		}
		lines = append(lines, markdownLine{{Text: fitLabel(header, width), Style: &accentStyle}})
		for _, wrapped := range wrapPlainText(blk.Text.String(), max(8, width-2)) {
			lines = append(lines, markdownLine{{Text: "  " + wrapped}})
		}
		lines = append(lines, markdownLine{})

	case acpBlockThought:
		raw := strings.TrimSpace(blk.Text.String())
		nLines := strings.Count(raw, "\n") + 1
		if raw == "" {
			nLines = 0
		}
		if blk.Collapsed {
			lbl := fmt.Sprintf("▸ Thinking (%d lines · Enter/click to expand)", nLines)
			lines = append(lines, markdownLine{{Text: fitLabel(lbl, width), Style: &mutedStyle}})
		} else {
			lbl := fmt.Sprintf("▾ Thinking (%d lines · Enter/click to collapse)", nLines)
			lines = append(lines, markdownLine{{Text: fitLabel(lbl, width), Style: &mutedStyle}})
			for _, wrapped := range wrapPlainText(raw, max(8, width-3)) {
				lines = append(lines, markdownLine{{Text: "│ " + wrapped, Style: &mutedStyle}})
			}
		}
		lines = append(lines, markdownLine{})

	case acpBlockAssistant:
		src := blk.Text.String()
		if len(src) > 64*1024 {
			// Guard syntax highlighting cost for very large assistant messages.
			for _, wrapped := range wrapPlainText(src, width) {
				lines = append(lines, markdownLine{{Text: wrapped}})
			}
		} else {
			opts := markdownRenderOptions{
				Base:            a.base,
				Colors:          a.colors,
				Accent:          a.accent.GetForeground(),
				Syntax:          a.themeSyntax,
				Font:            a.fontDisplay(),
				TerminalPalette: a.usesTerminalPalette(),
				HighlightCode:   true,
			}
			doc := renderMarkdownDocument(src, width, opts)
			lines = append(lines, doc.Lines...)
		}
		lines = append(lines, markdownLine{})

	case acpBlockPlan:
		lines = append(lines, markdownLine{{Text: "Plan:", Style: &accentStyle}})
		for _, e := range blk.Plan {
			mark := "○ "
			st := &mutedStyle
			switch e.Status {
			case "in_progress":
				mark = "◐ "
				st = &warnStyle
			case "completed":
				mark = "● "
				st = &successStyle
			}
			lines = append(lines, markdownLine{{Text: fitLabel("  "+mark+e.Content, width), Style: st}})
		}
		lines = append(lines, markdownLine{})

	case acpBlockToolCall:
		icon := "⏳"
		st := &warnStyle
		switch blk.Status {
		case "completed":
			icon = "✓"
			st = &successStyle
		case "failed":
			icon = "✗"
			st = &dangerStyle
		}
		arrow := "▸"
		if !blk.Collapsed {
			arrow = "▾"
		}
		title := blk.Title
		if title == "" {
			title = blk.ToolKind
		}
		if title == "" {
			title = "Tool call"
		}
		summary := fmt.Sprintf("%s %s %s", arrow, icon, title)
		if blk.DiffAdded > 0 || blk.DiffRem > 0 {
			summary += fmt.Sprintf("  (+%d -%d · [Review])", blk.DiffAdded, blk.DiffRem)
		}
		lines = append(lines, markdownLine{{Text: fitLabel(summary, width), Style: st}})
		if !blk.Collapsed {
			for _, loc := range blk.Locations {
				locLbl := "  ↳ " + a.workspaceRelPath(loc.Path)
				if loc.Line != nil && *loc.Line > 0 {
					locLbl += fmt.Sprintf(":%d", *loc.Line)
				}
				lines = append(lines, markdownLine{{Text: fitLabel(locLbl, width), Style: &accentStyle}})
			}
			if blk.TermTail != "" {
				for _, tl := range strings.Split(blk.TermTail, "\n") {
					lines = append(lines, markdownLine{{Text: fitLabel("  $ "+tl, width), Style: &mutedStyle}})
				}
			}
			if blk.Text.Len() > 0 {
				preview := tailLines(blk.Text.String(), 8)
				for _, pl := range strings.Split(preview, "\n") {
					lines = append(lines, markdownLine{{Text: fitLabel("  "+pl, width), Style: &mutedStyle}})
				}
			}
		}

	case acpBlockSystem:
		msg := strings.TrimSpace(blk.Text.String())
		st := &mutedStyle
		if strings.Contains(strings.ToLower(msg), "fail") || strings.Contains(strings.ToLower(msg), "error") {
			st = &dangerStyle
		}
		for _, wrapped := range wrapPlainText("· "+msg, width) {
			lines = append(lines, markdownLine{{Text: wrapped, Style: st}})
		}
	}

	blk.cachedWidth = width
	blk.cachedThemeSeq = a.themeSeq
	blk.cachedRev = blk.Rev
	blk.cachedLines = lines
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
	switch st.state {
	case "starting", "initializing":
		return " STARTING… ", base.Foreground(a.colors.warning).Bold(true)
	case "ready":
		return " READY ", base.Foreground(a.colors.success).Bold(true)
	case "prompting":
		return " WORKING… ", base.Foreground(a.accent.GetForeground()).Bold(true)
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
