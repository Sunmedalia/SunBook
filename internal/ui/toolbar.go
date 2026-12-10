package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/rivo/uniseg"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

func (a *App) buttonEnabled(id string) bool {
	if id == "plugins.previewApply" {
		p := a.pluginPreview()
		return p != nil && !p.ApplyWhenReady && (!a.isDocumentReadOnly(p.Outcome.doc) || p.StaticBuffer != nil)
	}
	if id == "plugins.previewSyncScroll" {
		p := a.pluginPreview()
		return p != nil && p.StaticBuffer == nil
	}
	if id == "plugins.previewToggle" || id == "plugins.previewClose" || id == "plugins.previewCopy" {
		return a.pluginPreview() != nil
	}
	if id == "plugins.previewConfigure" {
		return a.pluginPreviewHasSettings()
	}
	if a.comparing() && comparisonReadOnlyCommand(id) {
		return false
	}
	if a.activeEditorShowsSettings() && settingsBlockedDocumentCommand(id) {
		return false
	}
	if a.readOnly && readOnlyBlockedCommand(id) {
		return false
	}
	if a.isPreviewCommandBlocked(id) {
		return false
	}
	switch id {
	case "plugins.refresh":
		return !a.pluginRefreshing
	case "plugins.clearFilter":
		return a.pluginFilter != ""
	case "plugins.selectedRun":
		s, ok := a.selectedPlugin()
		return ok && (s.State == plugin.Ready || s.State == plugin.Busy) && len(s.Entry.Manifest.Commands) > 0
	case "plugins.selectedToggle":
		s, ok := a.selectedPlugin()
		return ok && (s.State != plugin.Invalid || a.cfg.Plugins[s.Entry.Manifest.ID].Enabled)
	case "plugins.selectedConfigure":
		s, ok := a.selectedPlugin()
		return ok && len(s.Entry.Manifest.Settings) > 0 && s.Entry.Error == ""
	case "plugins.selectedRestart":
		s, ok := a.selectedPlugin()
		return ok && s.State != plugin.Disabled && s.State != plugin.Review && s.State != plugin.Invalid
	case "plugins.selectedLogs", "plugins.selectedDetails":
		_, ok := a.selectedPlugin()
		return ok
	case "plugins.selectedRemove":
		s, ok := a.selectedPlugin()
		return ok && (s.State == plugin.Disabled || s.State == plugin.Invalid || s.State == plugin.Review)
	case "explorer.delete":
		return a.treeSelected >= 0 && a.treeSelected < len(a.tree)
	case "file.delete":
		return a.view().Doc.Path != ""
	case "edit.undo":
		return a.view().Doc.Buffer.CanUndo()
	case "edit.redo":
		return a.view().Doc.Buffer.CanRedo()
	case "search.stop":
		return a.search.running || !a.search.due.IsZero()
	case "search.run", "search.clear":
		return a.search.query != ""
	case "git.stage", "git.unstage", "git.selectedDiff", "git.open":
		entry, ok := a.selectedGitEntry()
		if !ok || a.gitBusy {
			return false
		}
		f := a.git.Files[entry.File]
		if id == "git.open" && (f.Worktree == "D" || f.Index == "D" && f.Worktree == " ") {
			return false
		}
		return id != "git.stage" && id != "git.unstage" || (id == "git.unstage") == entry.Staged
	case "git.commit":
		staged, _, conflicts := a.gitCounts()
		return !a.gitBusy && staged > 0 && conflicts == 0
	case "git.stageAll":
		_, changed, _ := a.gitCounts()
		return !a.gitBusy && changed > 0
	case "git.unstageAll":
		staged, _, _ := a.gitCounts()
		return !a.gitBusy && staged > 0
	case "git.stageCHANGES", "git.stageUNTRACKED", "git.stageCONFLICTS":
		if a.gitBusy {
			return false
		}
		for _, f := range a.git.Files {
			if f.Changed() && "git.stage"+gitGroup(f, false) == id {
				return true
			}
		}
		return false
	case "git.branches":
		return a.git.Root != "" && !a.gitBusy
	case "git.more":
		return a.git.Root != ""
	case "git.refresh":
		return !a.gitBusy
	}
	return true
}

func (a *App) drawButton(x, y int, label, id, hint string, active bool) int {
	return a.drawButtonForMode(a.effectiveActivityIcons(), x, y, label, id, hint, active, true)
}

func (a *App) drawPaneButton(paneID, x, y int, label, id, hint string, active bool) int {
	n := len(a.buttons)
	hbBefore := len(a.hitboxes.boxes)
	w := a.drawButton(x, y, label, id, hint, active)
	if len(a.buttons) > n {
		a.buttons[len(a.buttons)-1].PaneID = paneID
	}
	if len(a.hitboxes.boxes) > hbBefore {
		a.hitboxes.SetButtonPaneID(len(a.hitboxes.boxes)-1, paneID)
	}
	return w
}

func (a *App) drawButtonForMode(mode string, x, y int, label, id, hint string, active, interactive bool) int {
	icon, rest, hasIcon := a.splitButtonIcon(mode, id, label)
	return a.drawButtonParts(x, y, label, icon, rest, hasIcon, id, hint, active, interactive)
}

func (a *App) drawPluginButton(x, y int, glyph, textLabel, id, hint string, active bool) int {
	label := textLabel
	icon, rest, hasIcon := "", textLabel, false
	if glyph != "" {
		if textLabel == "" {
			label = glyph
			icon, rest, hasIcon = glyph, "", true
		} else {
			gap := iconGap(glyph)
			label = glyph + gap + textLabel
			icon, rest, hasIcon = glyph, gap+textLabel, true
		}
	}
	return a.drawButtonParts(x, y, label, icon, rest, hasIcon, id, hint, active, true)
}

func (a *App) drawButtonParts(x, y int, label, icon, rest string, hasIcon bool, id, hint string, active, interactive bool) int {
	width := text.Width(label, 4) + 2
	enabled := !interactive || a.buttonEnabled(id)
	style := a.base.Background(a.colors.raised)
	primary := id == "file.save" || id == "git.commit" || id == "search.run" ||
		id == "plugins.previewApply" || id == "plugins.selectedRun" ||
		(id == "plugins.selectedToggle" && strings.Contains(label, "Enable")) ||
		(id == "plugins.store" && len(a.pluginStatuses) == 0)
	if id == "plugins.selectedRestart" {
		if s, ok := a.selectedPlugin(); ok && s.State == plugin.Quarantined {
			primary = true
		}
	}
	if primary {
		style = style.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
	}
	if active {
		style = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
	}
	hovered := interactive && a.hoverCommand == id && enabled
	if hovered {
		style = style.Background(a.colors.hover).Bold(true)
		if primary {
			style = style.Background(mix(a.accent.GetForeground(), a.base.GetForeground(), 20))
		}
	}
	pressed := interactive && enabled && a.pressedCommand == id && time.Now().Before(a.pressedUntil)
	if pressed {
		style = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
	}
	if !enabled {
		style = a.chrome.Foreground(a.colors.disabled)
		hint += " · unavailable"
	}
	a.fill(rect{x, y, width, 1}, style)
	if hasIcon && enabled && !primary && !active && !pressed {
		iconColor := a.actionIconColor(id)
		if hovered && iconColor == a.colors.muted {
			iconColor = a.base.GetForeground()
		}
		iconW := text.Width(icon, 4)
		a.put(x+1, y, min(width-2, iconW), icon, style.Foreground(iconColor))
		if rest != "" && width-2-iconW > 0 {
			a.put(x+1+iconW, y, width-2-iconW, rest, style)
		}
	} else {
		a.put(x+1, y, width-2, label, style)
	}
	// Thin opposing edges suggest a raised face without taking another row.
	// Compact icon-only Nerd Font buttons keep their trailing cell blank so
	// proportional Nerd Font glyphs expand naturally instead of colliding with ▕.
	if enabled {
		left, right := mix(style.GetBackground(), a.base.GetForeground(), 26), a.colors.shadow
		if pressed {
			left, right = right, left
		}
		a.put(x, y, 1, "▏", style.Foreground(left))
		compactNerd := hasIcon && rest == "" && isNerdGlyph(icon)
		if !compactNerd {
			a.put(x+width-1, y, 1, "▕", style.Foreground(right))
		}
	}
	if interactive {
		a.registerButton(button{rect: rect{x, y, width, 1}, Command: id, Hint: hint, Disabled: !enabled})
	}
	return width
}

type editorToolbarPluginButton struct {
	CommandID string
	Label     string
	Icon      string
	Hint      string
	Active    bool
}

const maxEditorToolbarPluginButtons = 3

func (a *App) editorToolbarPluginButtons() []editorToolbarPluginButton {
	var out []editorToolbarPluginButton
	for _, s := range a.pluginStatuses {
		if s.State != plugin.Ready && s.State != plugin.Busy {
			continue
		}
		for _, c := range s.Entry.Manifest.Commands {
			if c.Toolbar == nil || c.Toolbar.Location != "editor" || s.Entry.Manifest.IsSettingsTest(c.ID) {
				continue
			}
			lbl := strings.TrimSpace(c.Toolbar.Label)
			if uniseg.StringWidth(lbl) < 1 {
				continue
			}
			cmdID := pluginCommandID(s.Entry.Manifest.ID, c.ID)
			hint := s.Entry.Manifest.Name + ": " + c.Title
			if keys := a.commandKeys(cmdID); len(keys) > 0 {
				hint += " (" + strings.Join(keys, " / ") + ")"
			}
			out = append(out, editorToolbarPluginButton{
				CommandID: cmdID,
				Label:     lbl,
				Icon:      c.Toolbar.Icon,
				Hint:      hint,
				Active:    s.State == plugin.Busy,
			})
			if len(out) >= maxEditorToolbarPluginButtons {
				return out
			}
		}
	}
	return out
}

type placedPluginToolbarButton struct {
	button  editorToolbarPluginButton
	glyph   string
	text    string
	label   string
	width   int
	compact bool
}

func (a *App) placeEditorToolbarPluginButtons(w, leftFullX, leftCoreX, findX int) ([]placedPluginToolbarButton, int) {
	pluginButtons := a.editorToolbarPluginButtons()
	if len(pluginButtons) == 0 {
		return nil, 0
	}
	fitPrefix := func(budget int, compact bool) ([]placedPluginToolbarButton, int) {
		if budget <= 0 {
			return nil, 0
		}
		placed := make([]placedPluginToolbarButton, 0, len(pluginButtons))
		total := 0
		for _, pb := range pluginButtons {
			glyph := a.pluginToolbarIcon(pb.Icon)
			textLabel := strings.TrimSpace(pb.Label)
			if compact {
				textLabel = ""
			}
			label := a.pluginToolbarLabel(pb.Icon, pb.Label, compact)
			btnW := text.Width(label, 4) + 2
			need := btnW + 1
			if total+need > budget {
				break
			}
			placed = append(placed, placedPluginToolbarButton{button: pb, glyph: glyph, text: textLabel, label: label, width: btnW, compact: compact})
			total += need
		}
		return placed, total
	}

	nonCrowdingBudget := max(0, findX-leftFullX)
	if w >= 64 {
		if placed, total := fitPrefix(nonCrowdingBudget, false); len(placed) == len(pluginButtons) {
			return placed, total
		}
	}
	if placed, total := fitPrefix(nonCrowdingBudget, true); len(placed) == len(pluginButtons) {
		return placed, total
	}
	coreSafeBudget := max(0, findX-leftCoreX)
	return fitPrefix(coreSafeBudget, true)
}

func (a *App) showFindButton() bool {
	v := a.view()
	return a.focus == "editor" && !a.comparing() && v != nil &&
		(v.Doc.Path != "" || v.Doc.Buffer.Len() > 0) &&
		a.modal == nil
}

func (a *App) drawToolbarModeToggle(x, w int) int {
	ascii := a.effectiveActivityIcons() == "ascii"
	spark := "✦ "
	if ascii {
		spark = "* "
	}
	inADE := a.inADEMode()
	if w >= 90 {
		ideLbl := " IDE "
		adeLbl := " " + spark + "ADE "
		ideW := text.Width(ideLbl, 4)
		adeW := text.Width(adeLbl, 4)
		ideStyle := a.chrome.Foreground(a.colors.muted)
		adeStyle := a.chrome.Foreground(a.colors.muted)
		if !inADE {
			ideStyle = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
		} else {
			adeStyle = a.base.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
		}
		if a.hoverCommand == "view.modeIDE" && inADE {
			ideStyle = a.base.Background(a.colors.hover).Bold(true)
		}
		if a.hoverCommand == "view.modeADE" && !inADE {
			adeStyle = a.base.Background(a.colors.hover).Foreground(a.accent.GetForeground()).Bold(true)
		}
		ideRect := rect{x, 0, ideW, 1}
		sepX := x + ideW
		adeRect := rect{sepX + 1, 0, adeW, 1}
		a.fill(ideRect, ideStyle)
		a.put(ideRect.X, 0, ideW, ideLbl, ideStyle)
		a.put(sepX, 0, 1, "│", a.chrome.Foreground(a.colors.border))
		a.fill(adeRect, adeStyle)
		a.put(adeRect.X, 0, adeW, adeLbl, adeStyle)
		a.hitboxes.AddButton(button{rect: ideRect, Command: "view.modeIDE", Hint: "Switch to IDE Mode (Alt+Shift+A / Ctrl+K A)"})
		a.hitboxes.AddButton(button{rect: adeRect, Command: "view.modeADE", Hint: "Switch to ADE Mode — Agentic Development Environment (Alt+Shift+A / Ctrl+K A)"})
		if a.ade != nil {
			a.ade.modeToggleIDE = ideRect
			a.ade.modeToggleADE = adeRect
		}
		return ideW + 1 + adeW
	}
	// Compact single toggle pill on 60..89 col terminals.
	lbl := " " + spark + "ADE "
	if inADE {
		lbl = " IDE "
	}
	pw := text.Width(lbl, 4)
	st := a.base.Background(a.colors.raised).Foreground(a.accent.GetForeground()).Bold(true)
	if inADE {
		st = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
	}
	if a.hoverCommand == "view.toggleADE" {
		st = a.base.Background(a.colors.hover).Foreground(a.accent.GetForeground()).Bold(true)
	}
	r := rect{x, 0, pw, 1}
	a.fill(r, st)
	a.put(r.X, 0, pw, lbl, st)
	a.hitboxes.AddButton(button{rect: r, Command: "view.toggleADE", Hint: "Toggle IDE ↔ ADE Mode (Alt+Shift+A / Ctrl+K A)"})
	if a.ade != nil {
		if inADE {
			a.ade.modeToggleIDE = r
		} else {
			a.ade.modeToggleADE = r
		}
	}
	return pw
}

func (a *App) drawADEToolbar(x, w int) {
	helpLabel := a.actionLabel("app.help", "Help", a.cfg.CompactUI || w < 40)
	moreLabel := a.actionLabel("app.commands", "More", true)
	helpX := w - text.Width(helpLabel, 4) - 3
	moreX := helpX - text.Width(moreLabel, 4) - 3
	rightX := moreX
	a.drawButton(moreX, 0, moreLabel, "app.commands", "All commands (F1)", false)
	a.drawButton(helpX, 0, helpLabel, "app.help", "Help: keyboard shortcuts", false)

	sum := a.reviewSummary()
	revLabel := "Review"
	if sum.PendingFiles > 0 {
		revLabel = fmt.Sprintf("Review(%d)", sum.PendingFiles)
	}
	skLabel := "Skills"
	if n := a.agentEnabledSkillCount(); n > 0 {
		skLabel = fmt.Sprintf("Skills(%d)", n)
	}
	mcpConn, mcpTotal := a.agentMCPCounts()
	mcpLabel := "MCP"
	if mcpTotal > 0 {
		mcpLabel = fmt.Sprintf("MCP %d/%d", mcpConn, mcpTotal)
	}
	termActive := a.ade != nil && a.ade.stageOpen && a.ade.stageTab == adeStageTerminal
	actions := []struct {
		label, id, hint string
		active          bool
	}{
		{"+ Lane", "ade.newLane", "Create new shared Agent lane", false},
		{"Agent", "acp.chooseAgent", "Select or switch coding agent (Native / ACP)", false},
		{revLabel, "review.open", "Open multi-file Agent Diff Review (Ctrl+K 1)", sum.PendingFiles > 0},
		{"Terminal", "ade.stageTerminal", "Show Terminal stage (Ctrl+K 3 / F4)", termActive},
		{skLabel, "agent.skills", "Manage workspace & user Skills", false},
		{mcpLabel, "agent.mcp", "Manage MCP servers", mcpConn > 0},
		{"Cfg", "agent.configureNative", "Open SunBook Native Agent Control Center", false},
	}
	compact := a.cfg.CompactUI || w < 96
	for _, act := range actions {
		label := act.label
		if act.id != "ade.newLane" {
			label = a.actionLabel(act.id, act.label, compact)
		}
		bw := text.Width(label, 4) + 2
		if x+bw >= rightX {
			continue
		}
		x += a.drawButton(x, 0, label, act.id, act.hint, act.active) + 1
	}
}

func (a *App) drawToolbar() {
	w, _ := a.screen.Size()
	x := 1
	if w >= 60 {
		a.put(x, 0, 8, "SUNBOOK", a.accent.Bold(true))
		x = 9
	}
	if a.inADEMode() {
		if w >= 60 {
			x += a.drawToolbarModeToggle(x, w) + 1
		}
		a.drawADEToolbar(x, w)
		return
	}
	actions := []struct {
		label, id, hint        string
		active, iconOnly, core bool
	}{
		{"Open", "file.open", "Open file or folder (Ctrl+O)", false, false, true},
		{"Save", "file.save", "Save file (Ctrl+S)", false, false, true},
		{"Undo", "edit.undo", "Undo (Ctrl+Z)", false, true, false},
		{"Redo", "edit.redo", "Redo (Ctrl+Y)", false, true, false},
		{"Split", "view.split", "Toggle split editor (Ctrl+\\)", a.split, false, false},
		{"Terminal", "view.showTerminal", "Show terminal", a.panelVisible && a.panel == "Terminal", false, false},
	}
	if ready := a.readyPluginCount(); ready > 0 {
		pluginLabel := "Plugins"
		if w >= 112 {
			pluginLabel = fmt.Sprintf("Plugins (%d)", ready)
		}
		pluginHint := fmt.Sprintf("Run commands from %d ready plugin(s) or browse store", ready)
		actions = append(actions, struct {
			label, id, hint        string
			active, iconOnly, core bool
		}{pluginLabel, "plugins.run", pluginHint, modalKindOf(a.modal) == modalKindPluginCommands || a.pluginPreview() != nil, false, false})
	}
	helpLabel := a.actionLabel("app.help", "Help", a.cfg.CompactUI || w < 40)
	moreLabel := a.actionLabel("app.commands", "More", true)
	helpX := w - text.Width(helpLabel, 4) - 3
	moreX := helpX - text.Width(moreLabel, 4) - 3
	rightX := moreX
	if w >= 90 {
		x += a.drawToolbarModeToggle(x, w) + 1
	} else if w >= 60 {
		// On 60..89 col IDE terminals, show the compact ADE pill when all built-in
		// IDE actions still fit cleanly alongside Find and any plugin toolbar buttons.
		availRight := rightX
		if a.showFindButton() {
			findLabel := a.actionLabel("search.find", "Find", a.cfg.CompactUI)
			availRight -= text.Width(findLabel, 4) + 3
			availRight -= len(a.editorToolbarPluginButtons()) * 4
		}
		builtInW := 0
		for i, action := range actions {
			if i >= 6 {
				break
			}
			compact := a.cfg.CompactUI || w < 100 || action.iconOnly
			if action.id == "view.split" && !a.cfg.CompactUI {
				compact = false
			}
			builtInW += text.Width(a.actionLabel(action.id, action.label, compact), 4) + 3
		}
		if x+8+builtInW <= availRight {
			x += a.drawToolbarModeToggle(x, w) + 1
		}
	}
	if a.showFindButton() {
		findLabel := a.actionLabel("search.find", "Find", a.cfg.CompactUI)
		findX := rightX - text.Width(findLabel, 4) - 3
		rightX = findX
		a.drawButton(findX, 0, findLabel, "search.find", "Find text in current file (Ctrl+F)", a.editorFind != nil)
		simX, leftCoreX := x, x
		for _, action := range actions {
			compact := a.cfg.CompactUI || w < 100 || action.iconOnly
			if action.id == "view.split" && !a.cfg.CompactUI {
				compact = false
			}
			label := a.actionLabel(action.id, action.label, compact)
			width := text.Width(label, 4) + 2
			if simX+width >= findX {
				continue
			}
			simX += width + 1
			if action.core {
				leftCoreX = simX
			}
		}
		placed, totalW := a.placeEditorToolbarPluginButtons(w, simX, leftCoreX, findX)
		if len(placed) > 0 {
			rightX = findX - totalW
			px := rightX
			for _, item := range placed {
				px += a.drawPluginButton(px, 0, item.glyph, item.text, item.button.CommandID, item.button.Hint, item.button.Active) + 1
			}
		}
	}
	a.drawButton(moreX, 0, moreLabel, "app.commands", "All commands (F1)", false)
	a.drawButton(helpX, 0, helpLabel, "app.help", "Help: keyboard shortcuts", false)
	for _, action := range actions {
		compact := a.cfg.CompactUI || w < 100 || action.iconOnly
		if action.id == "view.split" && !a.cfg.CompactUI {
			compact = false
		}
		label := a.actionLabel(action.id, action.label, compact)
		width := text.Width(label, 4) + 2
		if x+width >= rightX {
			continue
		}
		x += a.drawButton(x, 0, label, action.id, action.hint, action.active) + 1
	}
}
