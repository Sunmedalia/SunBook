package ui

import (
	"time"

	"sunbook/internal/text"
)

func (a *App) buttonEnabled(id string) bool {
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

func (a *App) drawStoreActionButton(r rect, label string, primary, active, disabled bool) {
	st := a.base.Background(a.colors.raised)
	if primary {
		st = st.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
		if a.usesTerminalPalette() {
			st = a.accent.Reverse(true).Bold(true)
		}
	} else if active {
		st = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
	}
	if disabled {
		st = a.chrome.Foreground(a.colors.disabled)
	}
	a.fill(r, st)
	a.put(r.X+1, r.Y, max(0, r.W-2), label, st.Bold(!disabled))
	if !disabled && r.W >= 3 {
		a.put(r.X, r.Y, 1, "▏", st.Foreground(mix(st.GetBackground(), a.base.GetForeground(), 26)))
		a.put(r.X+r.W-1, r.Y, 1, "▕", st.Foreground(a.colors.shadow))
	}
}

func (a *App) drawButtonParts(x, y int, label, icon, rest string, hasIcon bool, id, hint string, active, interactive bool) int {
	width := text.Width(label, 4) + 2
	enabled := !interactive || a.buttonEnabled(id)
	style := a.base.Background(a.colors.raised)
	primary := id == "file.save" || id == "git.commit" || id == "search.run"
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

func (a *App) showFindButton() bool {
	v := a.view()
	return a.focus == "editor" && !a.comparing() && v != nil &&
		(v.Doc.Path != "" || v.Doc.Buffer.Len() > 0) &&
		a.modal == nil
}

func (a *App) drawToolbar() {
	w, _ := a.screen.Size()
	x := 1
	if w >= 60 {
		a.put(x, 0, 8, "SUNBOOK", a.accent.Bold(true))
		x = 9
	}
	actions := []struct {
		label, id, hint  string
		active, iconOnly bool
	}{
		{"Open", "file.open", "Open file or folder (Ctrl+O)", false, false},
		{"Save", "file.save", "Save file (Ctrl+S)", false, false},
		{"Undo", "edit.undo", "Undo (Ctrl+Z)", false, true},
		{"Redo", "edit.redo", "Redo (Ctrl+Y)", false, true},
		{"Split", "view.split", "Toggle split editor (Ctrl+\\)", a.split, false},
		{"Terminal", "view.showTerminal", "Show terminal", a.panelVisible && a.panel == "Terminal", false},
	}
	helpLabel := a.actionLabel("app.help", "Help", a.cfg.CompactUI || w < 40)
	moreLabel := a.actionLabel("app.commands", "More", true)
	helpX := w - text.Width(helpLabel, 4) - 3
	moreX := helpX - text.Width(moreLabel, 4) - 3
	rightX := moreX
	if a.showFindButton() {
		findLabel := a.actionLabel("search.find", "Find", a.cfg.CompactUI)
		findX := rightX - text.Width(findLabel, 4) - 3
		rightX = findX
		a.drawButton(findX, 0, findLabel, "search.find", "Find text in current file (Ctrl+F)", a.editorFind != nil)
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
