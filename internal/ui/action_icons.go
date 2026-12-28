package ui

import (
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
)

func (a *App) effectiveActivityIcons() string {
	return config.ResolveActivityIcons(a.cfg.ActivityIcons, a.iconCaps)
}

func (a *App) resolveActivityIconMode(mode string) string {
	switch mode {
	case "nerd", "unicode", "ascii":
		return mode
	}
	return config.ResolveActivityIcons("auto", a.iconCaps)
}

func isNerdGlyph(s string) bool {
	for _, r := range s {
		if r >= 0xE000 && r <= 0xF8FF {
			return true
		}
	}
	return false
}

// Proportional Nerd Fonts (such as Maple Mono NF, Ghostty, and WezTerm built-in
// symbols) expand PUA glyphs across a single trailing space. Using two spaces
// after a PUA glyph reserves one cell for expansion plus one clear visual gap.
func iconGap(icon string) string {
	if isNerdGlyph(icon) {
		return "  "
	}
	return " "
}

func iconWithLabel(icon, label string) string {
	if icon == "" {
		return label
	}
	if label == "" {
		return icon
	}
	return icon + iconGap(icon) + label
}

// Keep all action and sidebar symbols in one place so toolbar, activity bar,
// sidebar headers, panels, status bar, and command palette share the same
// vocabulary across Nerd Font, Unicode, and 7-bit ASCII modes.
func (a *App) actionIcon(id, label string) string {
	return a.actionIconForMode(a.effectiveActivityIcons(), id, label)
}

func (a *App) actionIconForMode(mode, id, label string) string {
	nerd, uni, asc := "", "", ""
	switch id {
	case "activity.explorer":
		nerd, uni, asc = "\uf07b", "≡", "E"
	case "activity.search":
		nerd, uni, asc = "\uf002", "⌕", "/"
	case "activity.git":
		nerd, uni, asc = "\uf126", "⎇", "G"
	case "file.new", "file.newUntitled":
		nerd, uni, asc = "\uea7f", "+", "+"
	case "file.newFolder":
		nerd, uni, asc = "\uea80", "⊞", "D"
	case "file.open", "file.quickOpen", "git.open":
		nerd, uni, asc = "\uf07c", "▤", "O"
	case "file.save", "file.saveAs", "file.saveAll":
		nerd, uni, asc = "\uf0c7", "↓", "S"
	case "search.find", "search.workspace":
		nerd, uni, asc = "\uf002", "⌕", "/"
	case "edit.undo":
		nerd, uni, asc = "\uf0e2", "↶", "<"
	case "edit.redo":
		nerd, uni, asc = "\uf01e", "↷", ">"
	case "view.split", "view.splitRight", "terminal.splitRight":
		nerd, uni, asc = "\uf0db", "◫", "|"
	case "view.splitDown", "terminal.splitDown":
		nerd, uni, asc = "\uf0db", "⬓", "-"
	case "view.swapPane", "view.toggleSplitAxis":
		nerd, uni, asc = "\uf0ec", "⇄", "<>"
	case "view.equalizeSplits":
		nerd, uni, asc = "\uf009", "⊞", "="
	case "view.paneMaximize":
		nerd, uni, asc = "\uf065", "⤢", "M"
	case "view.closePane", "view.closeOtherPanes":
		nerd, uni, asc = "\uf00d", "×", "x"
	case "view.terminal", "view.showTerminal":
		nerd, uni, asc = "\uf120", ">_", ">_"
	case "app.commands", "git.more":
		nerd, uni, asc = "\uf141", "…", ".."
	case "app.help":
		nerd, uni, asc = "\uf059", "?", "?"
	case "view.hintBar":
		nerd, uni, asc = "\uf05a", "ⓘ", "i"
	case "app.settings", "view.fileIcons", "view.actionIcons", "view.compactUI":
		nerd, uni, asc = "\uf013", "⚙", "*"
	case "file.editPreview":
		nerd, uni, asc = "\uf040", "✎", "E"
	case "file.rename", "language.rename", "explorer.rename":
		nerd, uni, asc = "\uf040", "✎", "R"
	case "explorer.move":
		nerd, uni, asc = "\uf07e", "⇄", "M"
	case "search.workspaceReplace":
		nerd, uni, asc = "\uf0ec", "⇄", "<>"
	case "view.theme":
		nerd, uni, asc = "\uf1fc", "◐", "T"
	case "view.fontDisplay":
		nerd, uni, asc = "\uf031", "Aa", "Aa"
	case "view.problems", "search.error":
		nerd, uni, asc = "\uf071", "⚠", "!"
	case "view.hidePanel", "explorer.clearFilter", "search.clear":
		nerd, uni, asc = "\uf00d", "×", "x"
	case "terminal.kill":
		nerd, uni, asc = "\uf1f8", "⌫", "X"
	case "file.delete", "explorer.delete":
		nerd, uni, asc = "\uf1f8", "⌫", "x"
	case "terminal.new":
		nerd, uni, asc = "\uf067", "+", "+"
	case "terminal.find":
		nerd, uni, asc = "\uf002", "⌕", "/"
	case "terminal.restart":
		nerd, uni, asc = "\uf021", "↻", "r"
	case "terminal.copy", "terminal.copyScreen":
		nerd, uni, asc = "\uf0c5", "⧉", "C"
	case "terminal.selectMode":
		nerd, uni, asc = "\uf246", "⬚", "S"
		if label == "Select On" {
			nerd, uni, asc = "\uf245", "▣", "S"
		}
	case "terminal.paste":
		nerd, uni, asc = "\uf0ea", "⎘", "V"
	case "terminal.clear":
		nerd, uni, asc = "\uf12d", "⌫", "c"
	case "terminal.rename":
		nerd, uni, asc = "\uf040", "✎", "R"
	case "terminal.toggleShortcuts":
		nerd, uni, asc = "\uf11c", "⌘", "K"
		if label == "Keys Off" {
			nerd, uni, asc = "\uf05e", "⊘", "~"
		}
	case "view.panelMaximize":
		nerd, uni, asc = "\uf077", "⤢", "^"
		if label == "Restore" {
			nerd, uni, asc = "\uf078", "⤡", "v"
		}
	case "view.panelDock":
		nerd, uni, asc = "\uf061", "→", ">"
		if label == "Bottom" {
			nerd, uni, asc = "\uf063", "↓", "v"
		}
	case "app.checkUpdate":
		nerd, uni, asc = "\uf0aa", "↑", "U"
	case "git.branches":
		nerd, uni, asc = "\uf126", "⎇", "B"
	case "git.refresh", "explorer.refresh", "file.reload":
		nerd, uni, asc = "\uf021", "↻", "r"
	case "git.commit":
		nerd, uni, asc = "\uf00c", "✓", "ok"
	case "git.history", "git.fileHistory":
		nerd, uni, asc = "\uf1da", "↺", "H"
	case "git.stage", "git.stageAll", "git.stageCHANGES", "git.stageUNTRACKED", "git.stageCONFLICTS":
		nerd, uni, asc = "\uf067", "+", "+"
	case "git.unstage", "git.unstageAll":
		nerd, uni, asc = "\uf068", "−", "-"
	case "git.selectedDiff", "git.diff", "git.stagedDiff":
		nerd, uni, asc = "\uf440", "±", "~"
	case "git.toggleLog":
		nerd, uni, asc = "\uf077", "▴", "^"
		if label == "v" {
			nerd, uni, asc = "\uf078", "▾", "v"
		}
	case "search.run":
		nerd, uni, asc = "\uf04b", "▶", ">"
	case "search.stop":
		nerd, uni, asc = "\uf04d", "■", "#"
	}
	switch a.resolveActivityIconMode(mode) {
	case "unicode":
		return uni
	case "ascii":
		return asc
	default:
		return nerd
	}
}

func (a *App) actionLabel(id, label string, compact bool) string {
	return a.actionLabelForMode(a.effectiveActivityIcons(), id, label, compact)
}

func (a *App) actionLabelForMode(mode, id, label string, compact bool) string {
	icon := a.actionIconForMode(mode, id, label)
	if icon == "" {
		return label
	}
	if compact {
		return icon
	}
	return iconWithLabel(icon, label)
}

// actionIconColor gives resting action buttons a subtle semantic accent so
// icons and text form a clear two-tone hierarchy across dark, light, and
// terminal-default themes.
func (a *App) actionIconColor(id string) tcell.Color {
	switch id {
	case "file.open", "file.quickOpen", "git.open", "file.newFolder", "git.branches":
		return a.colors.folder
	case "file.new", "file.newUntitled", "search.find", "search.workspace",
		"view.split", "app.help", "explorer.refresh", "file.reload", "git.refresh",
		"git.selectedDiff",
		"git.diff", "git.stagedDiff", "git.history", "git.fileHistory", "explorer.move",
		"terminal.find", "terminal.copy", "terminal.copyScreen", "terminal.selectMode", "terminal.paste", "terminal.toggleShortcuts", "view.panelMaximize":
		return a.colors.info
	case "file.save", "file.saveAs", "file.saveAll", "view.terminal", "view.showTerminal",
		"terminal.new", "terminal.restart", "git.stage", "git.stageAll", "git.stageCHANGES", "git.stageUNTRACKED",
		"git.stageCONFLICTS", "git.commit", "search.run":
		return a.colors.success
	case "file.delete", "explorer.delete", "terminal.kill", "search.stop":
		return a.colors.danger
	case "view.problems", "search.error", "file.rename", "language.rename", "explorer.rename",
		"terminal.rename", "terminal.clear", "git.unstage", "git.unstageAll", "search.workspaceReplace":
		return a.colors.warning
	case "view.theme", "view.fontDisplay", "app.checkUpdate":
		return a.accent.GetForeground()
	default:
		return a.colors.muted
	}
}

func (a *App) splitButtonIcon(mode, id, label string) (icon, rest string, ok bool) {
	if id == "" || label == "" {
		return "", label, false
	}
	// Resolve dynamic icons whose glyph varies by state label (Bottom/Restore/Keys Off/v).
	candidates := []string{a.actionIconForMode(mode, id, "")}
	switch id {
	case "view.panelDock":
		candidates = append(candidates, a.actionIconForMode(mode, id, "Bottom"))
	case "view.panelMaximize":
		candidates = append(candidates, a.actionIconForMode(mode, id, "Restore"))
	case "terminal.toggleShortcuts":
		candidates = append(candidates, a.actionIconForMode(mode, id, "Keys Off"))
	case "git.toggleLog":
		candidates = append(candidates, a.actionIconForMode(mode, id, "v"))
	}
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if label == cand {
			return cand, "", true
		}
		gap := iconGap(cand)
		if strings.HasPrefix(label, cand+gap) {
			return cand, label[len(cand):], true
		}
	}
	return "", label, false
}
