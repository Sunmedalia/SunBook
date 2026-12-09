package ui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

func settingsGlobalCommandAllowed(id string) bool {
	switch id {
	case "app.commands", "app.quit", "app.help", "app.settings", "app.openConfig", "app.doctor", "app.checkUpdate",
		"file.open", "file.quickOpen", "file.folder", "file.close",
		"view.sidebar", "view.explorer", "view.terminal", "view.problems", "view.zen",
		"view.nextTab", "view.previousTab", "view.mouseCapture", "view.copyMode", "view.copySheet",
		"view.split", "view.splitRight", "view.splitDown", "view.closePane", "view.other",
		"view.focusLeft", "view.focusRight", "view.focusUp", "view.focusDown", "view.paneMaximize",
		"activity.explorer", "activity.search", "activity.git", "activity.plugins", "activity.remote", "activity.acp",
		"plugins.manage", "plugins.store", "acp.toggle", "acp.focus":
		return true
	}
	return false
}

func (a *App) settingsTabKey(e *tcell.EventKey, name string) {
	st := a.settingsTab
	if st == nil || !st.Open {
		a.focus = "editor"
		return
	}
	if a.prefix != "" {
		id := a.bindings[a.prefix+" "+name]
		a.prefix = ""
		if id != "" {
			a.execute(id)
			return
		}
	}
	if name == "ctrl+k" {
		a.prefix = name
		a.notify(name + " …")
		return
	}
	if name == "ctrl+f" || name == "/" {
		a.focusSettingsSearch()
		return
	}
	if name == "ctrl+w" {
		a.closeSettingsTab()
		return
	}
	if id := a.bindings[name]; id != "" && settingsGlobalCommandAllowed(id) {
		a.execute(id)
		return
	}

	// Inspect raw uppercase runes before case-insensitive keyName dispatch so
	// legacy terminals that report uppercase characters without ModShift do not
	// accidentally trigger lowercase shortcuts (e.g., R triggering Reset Default
	// instead of Reload, or E opening config.json in-place instead of Split JSON).
	if e != nil && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 {
		switch e.Str() {
		case "E":
			a.openConfigJSON(true)
			return
		case "R":
			a.reloadSettingsFromDisk()
			return
		case "D":
			a.showDoctor()
			return
		case " ":
			if a.settingsSelectionCanMutate(st) {
				if entry, ok := a.selectedSettingsEntry(); ok {
					a.adjustSettingsEntry(*entry, 1)
				}
			}
			return
		}
	}

	switch name {
	case "escape":
		if st.Query != "" {
			st.Query = ""
			st.Cursor = 0
			st.InputOffset = 0
			st.Selected = 0
			st.Top = 0
			st.DetailTop = 0
			st.ensureSelectedVisible = true
			a.filterSettingsTab()
			return
		}
		if st.OnlyModified {
			st.OnlyModified = false
			st.Selected = 0
			st.Top = 0
			st.DetailTop = 0
			st.ensureSelectedVisible = true
			a.filterSettingsTab()
			return
		}
		a.closeSettingsTab()
		return
	case "up", "k":
		if len(st.Visible) > 0 && st.Selected > 0 {
			st.Selected--
			st.DetailTop = 0
			st.ensureSelectedVisible = true
		}
		return
	case "down", "j":
		if len(st.Visible) > 0 && st.Selected < len(st.Visible)-1 {
			st.Selected++
			st.DetailTop = 0
			st.ensureSelectedVisible = true
		}
		return
	case "pageup":
		if len(st.Visible) > 0 {
			step := max(5, st.ListRect.H-1)
			st.Selected = max(0, st.Selected-step)
			st.DetailTop = 0
			st.ensureSelectedVisible = true
		}
		return
	case "pagedown":
		if len(st.Visible) > 0 {
			step := max(5, st.ListRect.H-1)
			st.Selected = min(len(st.Visible)-1, st.Selected+step)
			st.DetailTop = 0
			st.ensureSelectedVisible = true
		}
		return
	case "home":
		if len(st.Visible) > 0 {
			st.Selected = 0
			st.Top = 0
			st.DetailTop = 0
			st.ensureSelectedVisible = true
		}
		return
	case "end":
		if len(st.Visible) > 0 {
			st.Selected = len(st.Visible) - 1
			st.DetailTop = 0
			st.ensureSelectedVisible = true
		}
		return
	case "ctrl+up":
		if st.DetailBodyRect.H > 0 {
			st.DetailTop = max(0, st.DetailTop-1)
		}
		return
	case "ctrl+down":
		if st.DetailBodyRect.H > 0 {
			maxTop := max(0, st.DetailLines-st.DetailBodyRect.H)
			st.DetailTop = min(maxTop, st.DetailTop+1)
		}
		return
	case "tab", "]":
		a.cycleSettingsCategory(1)
		return
	case "shift+tab", "[":
		a.cycleSettingsCategory(-1)
		return
	case "1", "2", "3", "4", "5", "6":
		idx := int(name[0] - '1')
		if idx >= 0 && idx < len(settingsCategories) {
			a.selectSettingsCategory(settingsCategories[idx].ID, true)
		}
		return
	case "enter":
		if a.settingsSelectionCanMutate(st) {
			if entry, ok := a.selectedSettingsEntry(); ok {
				a.activateSettingsEntry(*entry)
			}
		}
		return
	case " ", "space":
		if a.settingsSelectionCanMutate(st) {
			if entry, ok := a.selectedSettingsEntry(); ok {
				a.adjustSettingsEntry(*entry, 1)
			}
		}
		return
	case "left", "-":
		if a.settingsSelectionCanMutate(st) {
			if entry, ok := a.selectedSettingsEntry(); ok {
				a.adjustSettingsEntry(*entry, -1)
			}
		}
		return
	case "right", "+", "=":
		if a.settingsSelectionCanMutate(st) {
			if entry, ok := a.selectedSettingsEntry(); ok {
				a.adjustSettingsEntry(*entry, 1)
			}
		}
		return
	case "r", "backspace", "backspace2":
		if a.settingsSelectionCanMutate(st) {
			a.resetSelectedSetting()
		}
		return
	case "m":
		a.toggleSettingsOnlyModified()
		return
	case "e":
		a.openConfigJSON(false)
		return
	case "E", "shift+e":
		a.openConfigJSON(true)
		return
	case "R", "shift+r":
		a.reloadSettingsFromDisk()
		return
	case "D", "shift+d":
		a.showDoctor()
		return
	case "f":
		a.toggleSettingsExpand()
		return
	}
}

func (a *App) focusSettingsSearch() {
	if a.settingsTab == nil || !a.settingsTab.Open {
		return
	}
	a.focus = "settingsSearch"
	a.settingsTab.Cursor = len(a.settingsTab.Query)
}

func (a *App) insertSettingsSearch(s string) {
	st := a.settingsTab
	if st == nil || !st.Open {
		return
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")
	if s == "" {
		return
	}
	st.Cursor = max(0, min(st.Cursor, len(st.Query)))
	st.Query = st.Query[:st.Cursor] + s + st.Query[st.Cursor:]
	st.Cursor += len(s)
	st.Selected = 0
	st.Top = 0
	st.DetailTop = 0
	a.filterSettingsTab()
}

func (a *App) settingsSearchKey(e *tcell.EventKey, name string) {
	st := a.settingsTab
	if st == nil || !st.Open {
		a.focus = "editor"
		return
	}
	if name == "ctrl+w" {
		a.closeSettingsTab()
		return
	}
	if id := a.bindings[name]; id != "" && (id == "app.commands" || id == "app.quit" || id == "file.quickOpen" || id == "view.nextTab" || id == "view.previousTab") {
		a.execute(id)
		return
	}
	switch name {
	case "escape":
		if st.Query != "" {
			st.Query = ""
			st.Cursor = 0
			st.InputOffset = 0
			st.Selected = 0
			st.Top = 0
			st.DetailTop = 0
			a.filterSettingsTab()
		}
		a.focus = "settings"
		return
	case "enter", "down":
		a.focus = "settings"
		return
	case "up":
		if len(st.Visible) > 0 && st.Selected > 0 {
			st.Selected--
			st.DetailTop = 0
			st.ensureSelectedVisible = true
		}
		return
	case "tab":
		a.cycleSettingsCategory(1)
		a.focus = "settings"
		return
	case "shift+tab":
		a.cycleSettingsCategory(-1)
		a.focus = "settings"
		return
	case "ctrl+u":
		st.Query = ""
		st.Cursor = 0
		st.InputOffset = 0
		st.Selected = 0
		st.Top = 0
		st.DetailTop = 0
		a.filterSettingsTab()
		return
	case "ctrl+v":
		a.readClipboard()
		return
	case "left":
		st.Cursor = text.Prev(st.Query, st.Cursor)
		return
	case "right":
		st.Cursor = text.Next(st.Query, st.Cursor)
		return
	case "home", "ctrl+a":
		st.Cursor = 0
		return
	case "end", "ctrl+e":
		st.Cursor = len(st.Query)
		return
	case "backspace", "backspace2":
		p := text.Prev(st.Query, st.Cursor)
		st.Query = st.Query[:p] + st.Query[st.Cursor:]
		st.Cursor = p
		st.Selected = 0
		st.Top = 0
		st.DetailTop = 0
		a.filterSettingsTab()
		return
	case "delete":
		p := text.Next(st.Query, st.Cursor)
		st.Query = st.Query[:st.Cursor] + st.Query[p:]
		st.Selected = 0
		st.Top = 0
		st.DetailTop = 0
		a.filterSettingsTab()
		return
	default:
		if e != nil && e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 {
			a.insertSettingsSearch(e.Str())
		}
	}
}

func (a *App) settingsTabMouse(x, y, wheel int, fresh bool) bool {
	st := a.settingsTab
	if !a.settingsTabActive() || !st.AreaRect.contains(x, y) {
		return false
	}

	// Mouse wheel scrolling inside Settings Tab.
	if wheel != 0 {
		if st.DetailRect.W > 0 && st.DetailRect.contains(x, y) && st.DetailBodyRect.H > 0 {
			maxTop := max(0, st.DetailLines-st.DetailBodyRect.H)
			st.DetailTop = max(0, min(maxTop, st.DetailTop+wheel))
			return true
		}
		if st.ListRect.contains(x, y) && len(st.Visible) > 0 {
			maxTop := max(0, len(st.Visible)-max(1, st.ListRect.H))
			st.Top = max(0, min(maxTop, st.Top+wheel))
			st.ensureSelectedVisible = false
			a.syncSettingsSelectionForNoDetailPane(st)
			return true
		}
		return true
	}

	// Hover hints when not clicking.
	if !fresh {
		for _, btn := range st.UtilityButtons {
			if btn.Rect.contains(x, y) {
				a.hoverHint = btn.Hint
				return true
			}
		}
		if st.SearchClearRect.W > 0 && st.SearchClearRect.contains(x, y) {
			a.hoverHint = "Clear search query"
			return true
		}
		if st.SearchRect.contains(x, y) {
			a.hoverHint = "Click to search settings, keys, and values (/ or Ctrl+F)"
			return true
		}
		if st.ModifiedBtnRect.W > 0 && st.ModifiedBtnRect.contains(x, y) {
			a.hoverHint = "Toggle showing only modified settings (m)"
			return true
		}
		for _, tab := range st.CategoryTabs {
			if tab.Rect.contains(x, y) {
				a.hoverHint = tab.Hint
				return true
			}
		}
		for _, opt := range st.OptionHits {
			if opt.Rect.contains(x, y) {
				a.hoverHint = opt.Hint
				return true
			}
		}
		for _, btn := range st.DetailButtons {
			if btn.Rect.contains(x, y) {
				a.hoverHint = btn.Hint
				return true
			}
		}
		for _, row := range st.ListRows {
			if row.RowRect.contains(x, y) && row.Index >= 0 && row.Index < len(st.Visible) {
				entry := st.Visible[row.Index]
				switch {
				case row.DecRect.W > 0 && row.DecRect.contains(x, y):
					a.hoverHint = "Decrease " + entry.Label
				case row.IncRect.W > 0 && row.IncRect.contains(x, y):
					a.hoverHint = "Increase " + entry.Label
				case row.ControlRect.W > 0 && row.ControlRect.contains(x, y) && (entry.Kind == settingToggle || entry.Kind == settingEnum):
					a.hoverHint = "Click to change " + entry.Label
				default:
					a.hoverHint = fmt.Sprintf("%s (%s) · %s", entry.Label, entry.ConfigKey, entry.Detail)
				}
				return true
			}
		}
		return true
	}

	// Fresh click: activate host pane & focus Settings.
	if paneID := a.settingsTabHostPaneID(); paneID != 0 {
		a.activeEditorID = paneID
		a.activePaneID = paneID
	}
	a.focus = "settings"

	// 1. Header utility buttons.
	for _, btn := range st.UtilityButtons {
		if btn.Rect.contains(x, y) {
			if !btn.Disabled && btn.Run != nil {
				btn.Run()
			}
			return true
		}
	}

	// 2. Search clear & search box.
	if st.SearchClearRect.W > 0 && st.SearchClearRect.contains(x, y) {
		st.Query = ""
		st.Cursor = 0
		st.InputOffset = 0
		st.Selected = 0
		st.Top = 0
		st.DetailTop = 0
		a.filterSettingsTab()
		return true
	}
	if st.SearchRect.contains(x, y) {
		a.focus = "settingsSearch"
		prefixW := 2
		inputX := st.SearchRect.X + prefixW
		col := max(0, x-inputX)
		st.Cursor = st.InputOffset + text.Offset(st.Query[st.InputOffset:], col, a.cfg.TabSize)
		return true
	}

	// 3. Modified-only toggle button.
	if st.ModifiedBtnRect.W > 0 && st.ModifiedBtnRect.contains(x, y) {
		a.toggleSettingsOnlyModified()
		return true
	}

	// 4. Category tab scroll arrows & category tabs.
	if st.TabPrevRect.W > 0 && st.TabPrevRect.contains(x, y) {
		st.TabScroll = max(0, st.TabScroll-1)
		st.ensureActiveTabVisible = false
		return true
	}
	if st.TabNextRect.W > 0 && st.TabNextRect.contains(x, y) {
		st.TabScroll = min(len(settingsCategories)-1, st.TabScroll+1)
		st.ensureActiveTabVisible = false
		return true
	}
	for _, tab := range st.CategoryTabs {
		if tab.Rect.contains(x, y) {
			a.selectSettingsCategory(tab.ID, true)
			return true
		}
	}

	// 5. Right inspector direct options / controls & action buttons.
	for _, opt := range st.OptionHits {
		if opt.Rect.contains(x, y) {
			if opt.Run != nil {
				opt.Run()
			}
			return true
		}
	}
	for _, btn := range st.DetailButtons {
		if btn.Rect.contains(x, y) {
			if !btn.Disabled && btn.Run != nil {
				btn.Run()
			}
			return true
		}
	}

	// 6. Left settings list rows & inline widgets.
	for _, row := range st.ListRows {
		if !row.RowRect.contains(x, y) || row.Index < 0 || row.Index >= len(st.Visible) {
			continue
		}
		wasSelected := st.Selected == row.Index
		st.Selected = row.Index
		if !wasSelected {
			st.DetailTop = 0
		}
		entry := st.Visible[row.Index]
		if row.DecRect.W > 0 && row.DecRect.contains(x, y) {
			a.adjustSettingsEntry(entry, -1)
			return true
		}
		if row.IncRect.W > 0 && row.IncRect.contains(x, y) {
			a.adjustSettingsEntry(entry, 1)
			return true
		}
		if row.ControlRect.W > 0 && row.ControlRect.contains(x, y) {
			switch entry.Kind {
			case settingToggle:
				a.activateSettingsEntry(entry)
				return true
			case settingEnum:
				a.cycleSettingsEnum(entry, 1)
				return true
			case settingPicker, settingAction:
				a.activateSettingsEntry(entry)
				return true
			}
		}
		if wasSelected {
			a.activateSettingsEntry(entry)
		}
		return true
	}
	return true
}
