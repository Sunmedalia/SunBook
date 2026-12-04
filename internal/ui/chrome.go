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
	"sunbook/internal/workspace"
)

func fitLabel(s string, width int) string {
	if width <= 0 {
		return ""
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
	a.tabs = nil
	docs := append([]*editor.Document(nil), a.docs...)
	if a.comparison != nil {
		docs = append(docs, nil)
	}
	name := func(d *editor.Document) string {
		if d == nil {
			return "Diff · " + filepath.Base(a.comparison.Pair.Path)
		}
		return d.Name()
	}
	path := func(d *editor.Document) string {
		if d != nil {
			return d.Path
		}
		return a.comparison.Pair.Path
	}
	twidth := func(d *editor.Document) int {
		return min(width, 28, text.Width(name(d), 4)+6+a.fileIconSpan(path(d), false, false))
	}
	activeIndex := 0
	for i, d := range docs {
		if d == nil && a.comparing() || d != nil && !a.comparing() && d == a.view().Doc {
			activeIndex = i
		}
	}
	first, used := 0, 0
	for i := activeIndex; i >= 0; i-- {
		tw := twidth(docs[i])
		if used+tw > width {
			first = i + 1
			break
		}
		used += tw
	}
	x := start
	for _, d := range docs[first:] {
		tw := twidth(d)
		if x+tw > start+width {
			break
		}
		active := d == nil && a.comparing() || d != nil && !a.comparing() && d == a.view().Doc
		font := a.fontDisplay()
		style := a.chrome.Foreground(a.colors.muted)
		if active {
			style = styleActiveTab(a.base, a.accent.GetForeground(), font)
		}
		a.fill(rect{x, 1, tw, 1}, style)
		if active {
			a.put(x, 1, 1, "▎", a.accent)
		}
		n := a.drawTabFileIcon(x+2, 1, max(0, tw-6), path(d), false, false, style)
		labelStyle := style
		if d != nil && d == a.preview {
			labelStyle = stylePreviewTab(labelStyle, a.colors.muted, font)
		}
		a.put(x+2+n, 1, tw-6-n, fitLabel(name(d), tw-6-n), labelStyle)
		if d != nil && d.Dirty() {
			a.put(x+tw-4, 1, 1, "•", style.Foreground(a.accent.GetForeground()))
		}
		a.put(x+tw-2, 1, 1, "×", style.Foreground(a.colors.muted))
		a.tabs = append(a.tabs, struct {
			rect
			Doc *editor.Document
		}{rect{x, 1, tw, 1}, d})
		x += tw
	}
}

func (a *App) toggleZenMode() {
	if !a.zen {
		a.zen = true
		a.zenSavedSidebar = a.sidebar
		a.zenSavedPanel = a.panelVisible
		a.sidebar = false
		a.panelVisible = false
		if sidebarFocus(a.focus) || a.focus == "terminal" || a.focus == "problems" {
			a.focus = "editor"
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
	branch := a.git.Branch
	if branch == "" {
		branch = "workspace"
	}
	right := a.status()
	if a.comparing() {
		right = fmt.Sprintf("+%d / −%d lines   Read-only diff", a.comparison.Added, a.comparison.Removed)
	}
	if text.Width(right, 4) > width-20 {
		v := a.view()
		row, col := v.Doc.Buffer.Position(v.Head())
		right = positionLabel(row, text.Column(v.Doc.Buffer.Line(row), col, a.cfg.TabSize))
		if summary := selectionStatusSummary(v); summary != "" {
			right += " · " + summary
		}
		if a.comparing() {
			right = "Read-only diff"
		}
	}
	right = fitLabel(right, max(0, width-2))
	rightX := max(1, width-text.Width(right, 4)-1)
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
	case "pluginFilter":
		focus = "PLUGIN FILTER"
	case "remote":
		focus = "REMOTE"
	case "remoteFilter":
		focus = "REMOTE FILTER"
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
	leftX := 0
	// VS Code-style bottom-left Remote-SSH indicator badge.
	{
		ws := a.workspace()
		t := ws.Target()
		remoteLabel := " >< "
		remoteHint := "Open a Remote-SSH window (connect to SSH host)"
		remoteStyle := style.Background(a.colors.raised).Foreground(a.accent.GetForeground()).Bold(true)
		if t.IsRemote {
			st := ws.ConnState()
			hostText := " >< SSH: " + t.Authority() + " "
			remoteStyle = style.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
			remoteHint = "SSH: " + t.Authority() + " (" + string(st) + ") · click for remote actions"
			switch st {
			case workspace.StateReconnecting:
				hostText = " >< SSH: " + t.Authority() + " (Reconnecting…) "
				remoteStyle = style.Background(a.colors.warning).Foreground(a.colors.onAccent).Bold(true)
			case workspace.StateDisconnected:
				hostText = " >< SSH: " + t.Authority() + " (Disconnected) "
				remoteStyle = style.Background(a.colors.danger).Foreground(a.colors.onAccent).Bold(true)
			}
			maxRemoteW := max(6, min(32, rightX-14))
			remoteLabel = fitLabel(hostText, maxRemoteW)
		} else if a.remote != nil && a.remote.connecting {
			remoteLabel = fitLabel(" >< SSH: "+a.remote.connectHost+"… ", max(6, min(28, rightX-14)))
			remoteStyle = style.Background(a.colors.warning).Foreground(a.colors.onAccent).Bold(true)
			remoteHint = "Connecting to SSH host…"
		}
		rw := text.Width(remoteLabel, 4)
		if rw > 0 && leftX+rw < rightX-1 {
			a.put(leftX, y, rw, remoteLabel, remoteStyle)
			a.buttons = append(a.buttons, button{rect: rect{leftX, y, rw, 1}, Command: "remote.menu", Hint: remoteHint})
			leftX += rw + 1
		} else {
			leftX = 1
		}
	}
	if a.readOnly {
		roLabel := "READ-ONLY"
		roW := text.Width(roLabel, 4)
		if leftX+roW < rightX-1 {
			a.put(leftX, y, roW, roLabel, style.Foreground(a.colors.warning).Bold(true))
			a.buttons = append(a.buttons, button{rect: rect{leftX, y, roW, 1}, Command: "workspace.trust", Hint: "Read-Only workspace · click to trust and enable editing"})
			leftX += roW + 2
		}
	} else if !a.comparing() && a.isActivePreview() {
		roLabel := "READ-ONLY"
		roW := text.Width(roLabel, 4)
		if leftX+roW < rightX-1 {
			a.put(leftX, y, roW, roLabel, style.Foreground(a.colors.warning).Bold(true))
			a.buttons = append(a.buttons, button{rect: rect{leftX, y, roW, 1}, Command: "file.editPreview", Hint: "Read-only preview · click here, the file, or the tab again to edit"})
			leftX += roW + 2
		}
	}
	leftAvail := max(0, rightX-leftX-2)
	leftShown := fitLabel(left, leftAvail)
	a.put(leftX, y, leftAvail, leftShown, style.Foreground(a.colors.muted))
	if branchIcon != "" && strings.HasPrefix(leftShown, branchIcon) && leftAvail > 0 {
		iconW := text.Width(branchIcon, 4)
		a.put(leftX, y, min(iconW, leftAvail), branchIcon, style.Foreground(a.colors.folder))
	}
	a.put(rightX, y, width-rightX-1, right, style)
	if a.git.Root != "" && leftAvail > 6 {
		branchWidth := min(text.Width(branchPrefix+branch, 4), leftAvail)
		a.buttons = append(a.buttons, button{rect: rect{leftX, y, branchWidth, 1}, Command: "git.branches", Hint: "Manage Git branches", Disabled: a.gitBusy})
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
			a.buttons = append(a.buttons, button{rect: rect{badgeX, y, diagW, 1}, Command: "view.problems", Hint: "Diagnostics; click to open Problems"})
			badgeX += diagW + 2
		}
	}
	badge, failed := a.pluginStatusLabel()
	badgeW := text.Width(badge, 4)
	if badgeW > 0 && badgeX+badgeW < rightX-1 {
		badgeStyle := style.Foreground(a.colors.muted)
		if failed {
			badgeStyle = badgeStyle.Foreground(a.colors.danger).Bold(true)
		} else if a.readyPluginCount() > 0 {
			badgeStyle = badgeStyle.Foreground(a.colors.success)
		}
		a.put(badgeX, y, badgeW, badge, badgeStyle)
		a.buttons = append(a.buttons, button{rect: rect{badgeX, y, badgeW, 1}, Command: "plugins.manage", Hint: "Plugins health; click to manage (Ctrl+Shift+X)"})
		badgeX += badgeW + 2
	}
	statusRightX := a.drawPluginStatusBarItems(y, badgeX, rightX, style)
	if a.zen && !a.comparing() && a.pluginPreview() == nil && a.message != "" && time.Now().Before(a.messageUntil) && badgeX < statusRightX-2 {
		a.put(badgeX, y, statusRightX-2-badgeX, fitLabel(a.message, statusRightX-2-badgeX), style.Foreground(a.accent.GetForeground()))
	}
}
