package ui

import "strings"

// Keep action symbols in one place so toolbar, sidebar, panel, and palette use
// the same visual vocabulary. Unicode mode also applies to these controls.
func (a *App) actionIcon(id, label string) string {
	nerd, plain := "", ""
	switch id {
	case "file.new", "file.newUntitled":
		nerd, plain = "\uf016", "+"
	case "file.newFolder":
		nerd, plain = "\uf114", "⊞"
	case "file.open", "file.quickOpen", "git.open":
		nerd, plain = "\uf07c", "/"
	case "file.save", "file.saveAs", "file.saveAll":
		nerd, plain = "\uf0c7", "↓"
	case "search.find", "search.workspace":
		nerd, plain = "\uf002", "/"
	case "edit.undo":
		nerd, plain = "\uf0e2", "<"
	case "edit.redo":
		nerd, plain = "\uf01e", ">"
	case "view.split":
		nerd, plain = "\uf0db", "||"
	case "view.terminal", "view.showTerminal":
		nerd, plain = "\uf120", ">_"
	case "app.commands", "git.more":
		nerd, plain = "\uf141", "…"
	case "app.help":
		nerd, plain = "\uf059", "?"
	case "app.settings", "view.fileIcons", "view.actionIcons":
		nerd, plain = "\uf013", "⚙"
	case "file.rename", "language.rename", "explorer.rename":
		nerd, plain = "\uf040", "✎"
	case "explorer.move", "search.workspaceReplace":
		nerd, plain = "\uf0ec", "⇄"
	case "view.theme":
		nerd, plain = "\uf1fc", "◐"
	case "view.fontDisplay":
		nerd, plain = "\uf031", "Aa"
	case "view.problems", "search.error":
		nerd, plain = "\uf071", "!"
	case "view.hidePanel", "explorer.clearFilter", "search.clear", "plugins.clearFilter", "plugins.previewClose":
		nerd, plain = "\uf00d", "×"
	case "terminal.kill":
		nerd, plain = "\uf1f8", "DEL"
	case "file.delete", "explorer.delete", "plugins.selectedRemove":
		nerd, plain = "\uf1f8", "⌫"
	case "terminal.new":
		nerd, plain = "+", "+"
	case "terminal.find":
		nerd, plain = "\uf002", "/"
	case "terminal.restart":
		nerd, plain = "\uf021", "↻"
	case "terminal.copy":
		nerd, plain = "\uf0c5", "⧉"
	case "terminal.clear":
		nerd, plain = "\uf12d", "⌫"
	case "terminal.rename":
		nerd, plain = "\uf040", "✎"
	case "view.panelMaximize":
		nerd, plain = "\uf077", "⤢"
		if label == "Restore" {
			nerd, plain = "\uf078", "⤡"
		}
	case "view.panelDock":
		nerd, plain = "\uf061", "→"
		if label == "Bottom" {
			nerd, plain = "\uf063", "↓"
		}
	case "plugins.manage", "plugins.install", "activity.plugins":
		nerd, plain = "\uf12e", "◇"
	case "plugins.store", "plugins.store.show":
		nerd, plain = "\uf290", "⊞"
	case "plugins.run", "plugins.selectedRun":
		nerd, plain = "\uf0e7", "▶"
	case "plugins.configure", "plugins.selectedConfigure", "plugins.previewConfigure":
		nerd, plain = "\uf013", "⚙"
	case "plugins.selectedToggle":
		nerd, plain = "\uf04c", "⏸"
		if label == "Enable" {
			nerd, plain = "\uf04b", "▶"
		}
	case "plugins.selectedLogs":
		nerd, plain = "\uf05a", "ℹ"
	case "plugins.selectedDetails":
		nerd, plain = "\uf141", "…"
	case "plugins.previewApply":
		nerd, plain = "\uf0d0", "✦"
		if label == "Refresh" || label == "Working…" {
			nerd, plain = "\uf021", "↻"
		}
	case "plugins.previewToggle":
		nerd, plain = "\uf06e", "◫"
	case "plugins.previewCopy":
		nerd, plain = "\uf0c5", "⧉"
	case "git.branches":
		nerd, plain = "\uf126", "⎇"
	case "plugins.refresh", "plugins.selectedRestart", "git.refresh", "explorer.refresh", "file.reload":
		nerd, plain = "\uf021", "↻"
	case "git.commit":
		nerd, plain = "\uf00c", "✓"
	case "git.history", "git.fileHistory":
		nerd, plain = "\uf1da", "<"
	case "git.stage", "git.stageAll", "git.stageCHANGES", "git.stageUNTRACKED", "git.stageCONFLICTS":
		nerd, plain = "\uf067", "+"
	case "git.unstage", "git.unstageAll":
		nerd, plain = "\uf068", "−"
	case "git.selectedDiff", "git.diff", "git.stagedDiff":
		nerd, plain = "\uf0ec", "="
	case "git.toggleLog":
		nerd, plain = "\uf077", "⌃"
		if label == "v" {
			nerd, plain = "\uf078", "⌄"
		}
	case "search.run":
		nerd, plain = "\uf04b", "▶"
	case "search.stop":
		nerd, plain = "\uf04d", "■"
	case "activity.remote", "remote.sidebar", "remote.menu":
		nerd, plain = "\uf233", "⇄"
	case "remote.connect":
		nerd, plain = "+", "+"
	case "remote.refresh":
		nerd, plain = "\uf021", "↻"
	case "remote.openConfig", "remote.settings":
		nerd, plain = "\uf013", "⚙"
	case "remote.disconnect":
		nerd, plain = "\uf00d", "×"
	case "remote.reconnect":
		nerd, plain = "\uf021", "↻"
	case "remote.log":
		nerd, plain = "\uf05a", "ℹ"
	case "remote.killServer":
		nerd, plain = "\uf1f8", "⌫"
	}
	if a.cfg.ActivityIcons == "unicode" {
		return plain
	}
	return nerd
}
func (a *App) actionLabel(id, label string, compact bool) string {
	if a.cfg.ActivityIcons == "unicode" && !compact {
		return label
	}
	icon := a.actionIcon(id, label)
	if icon == "" {
		return label
	}
	if compact {
		return icon
	}
	return icon + " " + label
}

func (a *App) pluginToolbarIcon(icon string) string {
	nerd, plain := "\uf0e7", "▶"
	switch icon {
	case "terminal":
		nerd, plain = "\uf120", ">_"
	case "send":
		nerd, plain = "\uf1d8", "↗"
	case "play":
		nerd, plain = "\uf04b", "▶"
	case "spark":
		nerd, plain = "\uf0d0", "✦"
	case "code":
		nerd, plain = "\uf121", "<>"
	case "file":
		nerd, plain = "\uf016", "▤"
	case "search":
		nerd, plain = "\uf002", "/"
	}
	if a.cfg.ActivityIcons == "unicode" {
		return plain
	}
	return nerd
}

func (a *App) pluginToolbarLabel(icon, label string, compact bool) string {
	label = strings.TrimSpace(label)
	if a.cfg.ActivityIcons == "unicode" && !compact {
		return label
	}
	glyph := a.pluginToolbarIcon(icon)
	if glyph == "" {
		return label
	}
	if compact {
		return glyph
	}
	return glyph + " " + label
}
