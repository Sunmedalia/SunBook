package ui

import (
	"fmt"

	"sunbook/internal/config"
	"sunbook/internal/editor"
)

func (a *App) settings() {
	a.openSettingsTab()
}

func (a *App) stickyScrollSettingsMenu() {
	enabled := a.cfg.StickyScrollEnabled()
	toggleDetail := "On"
	if !enabled {
		toggleDetail = "Off"
	}
	curMax := a.cfg.EffectiveStickyScrollMaxLines()
	items := []item{
		{
			Label:  "Toggle Sticky Scroll",
			Detail: toggleDetail,
			Action: a.toggleStickyScroll,
		},
	}
	for _, n := range []int{1, 2, 3, 4, 5, 6, 7, 8} {
		n := n
		label := fmt.Sprintf("Max Sticky Lines: %d", n)
		detail := ""
		if n == curMax {
			detail = "current"
		}
		items = append(items, item{
			Label:  label,
			Detail: detail,
			Action: func() { a.setStickyScrollMaxLines(n) },
		})
	}
	a.setModal(&modal{
		Title:   "Sticky Scroll",
		Compact: true,
		Hint:    "↑/↓ choose · Enter applies & saves · Esc closes",
		Items:   items,
	})
}

func (a *App) compactUILabel() string {
	if a.cfg.CompactUI {
		return "On · icons & short labels"
	}
	return "Off · full text labels"
}

func (a *App) toggleCompactUI() {
	a.cfg.CompactUI = !a.cfg.CompactUI
	a.hoverCommand, a.hoverHint = "", ""
	a.pressedCommand = ""
	a.invalidate()
	state := "on"
	if !a.cfg.CompactUI {
		state = "off"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveCompactUI(a.cfg.FilePath, a.cfg.CompactUI); err != nil {
			a.notify("Compact UI " + state + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
	}
	a.notify("Compact UI: " + state)
	a.refreshSettingsTab()
}

func (a *App) hintBarLabel() string {
	if a.cfg.ShowHintBar {
		return "On · dedicated bottom bar"
	}
	return "Off · merged into status bar"
}

func (a *App) toggleHintBar() {
	a.cfg.ShowHintBar = !a.cfg.ShowHintBar
	a.hoverCommand, a.hoverHint = "", ""
	a.pressedCommand = ""
	a.invalidate()
	state := "on"
	if !a.cfg.ShowHintBar {
		state = "off"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveShowHintBar(a.cfg.FilePath, a.cfg.ShowHintBar); err != nil {
			a.notify("Hint Bar " + state + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
	}
	if a.cfg.ShowHintBar {
		a.message = ""
	} else {
		a.notify("Hint Bar: off")
	}
	a.refreshSettingsTab()
}

func (a *App) toggleWordWrap() {
	if a.cfg.WordWrap == "on" {
		a.cfg.WordWrap = "off"
	} else {
		a.cfg.WordWrap = "on"
		for _, p := range a.editorPanes() {
			for _, v := range p.ViewCache {
				if v != nil {
					v.Left = 0
				}
			}
		}
	}
	a.invalidate()
	if a.cfg.FilePath != "" {
		if err := config.SaveWordWrap(a.cfg.FilePath, a.cfg.WordWrap); err != nil {
			a.notify("Word Wrap " + a.cfg.WordWrap + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
	}
	a.notify("Word Wrap: " + a.cfg.WordWrap)
	a.refreshSettingsTab()
}

func (a *App) toggleFold() {
	v := a.view()
	if v == nil {
		return
	}
	b := v.Doc.Buffer
	row, _ := b.Position(v.Head())
	if v.Folds.UnfoldAt(row) {
		a.invalidate()
		return
	}
	// Prefer innermost AST fold range containing row; fall back to indent folding.
	var best editor.FoldRegion
	found := false
	if st := a.syntaxDocs[v.Doc]; st != nil {
		if st.doc != nil && st.docBuffer == b && st.docVersion == b.Version && st.foldsVersion != st.docVersion {
			st.folds = st.doc.FoldRanges()
			st.foldsVersion = st.docVersion
		}
		for _, f := range st.folds {
			if f.StartLine <= row && row <= f.EndLine && f.EndLine > f.StartLine {
				if !found || (f.EndLine-f.StartLine) < (best.EndLine-best.StartLine) {
					best = editor.FoldRegion{StartLine: f.StartLine, EndLine: f.EndLine}
					found = true
				}
			}
		}
	}
	if !found {
		best, found = editor.IndentFoldRange(b, row)
	}
	if !found {
		a.notify("No foldable region at cursor")
		return
	}
	if v.Folds.Fold(best.StartLine, best.EndLine) {
		if row > best.StartLine {
			v.Set(b.LineStart(best.StartLine), false)
		}
		a.invalidate()
	}
}

func (a *App) unfoldAll() {
	v := a.view()
	if v == nil {
		return
	}
	if v.Folds.UnfoldAll() {
		a.invalidate()
		a.notify("Unfolded all regions")
	}
}

func (a *App) fileIconsSummary() string {
	if a.iconCaps.ExplicitOverride {
		return fileIconModeLabel(a.effectiveFileIcons()) + " (" + a.iconCaps.Reason + ")"
	}
	switch a.cfg.FileIcons {
	case "auto":
		return "Auto → " + fileIconModeLabel(a.effectiveFileIcons())
	case "nerd":
		return "Nerd Font · Devicons"
	case "classic":
		return "Classic · Go Py Rs"
	default:
		return "Expressive · 🐍 🦀"
	}
}

func (a *App) activityIconsSummary() string {
	if a.iconCaps.ExplicitOverride {
		return actionIconModeLabel(a.effectiveActivityIcons()) + " (" + a.iconCaps.Reason + ")"
	}
	switch a.cfg.ActivityIcons {
	case "auto":
		return "Auto → " + actionIconModeLabel(a.effectiveActivityIcons())
	case "nerd":
		return "Nerd Font"
	case "ascii":
		return "ASCII · 7-bit safe"
	default:
		return "Unicode · BMP"
	}
}

func (a *App) iconPickerText(subtitle, effective string) (string, string) {
	if a.iconCaps.ExplicitOverride {
		return effective + " via " + a.iconCaps.Reason, "↑/↓ preview · Ctrl+↑/↓ scroll · Enter saves · Esc cancels"
	}
	return subtitle, "↑/↓ preview · Ctrl+↑/↓ scroll · Enter applies & saves · Esc cancels"
}

func (a *App) chooseFileIcons() {
	subtitle, hint := a.iconPickerText("Files & semantic folders · live preview", fileIconModeLabel(a.effectiveFileIcons()))
	var choices []item
	selected := 0
	autoDetail := "Smart · " + fileIconModeLabel(a.resolveFileIconMode("auto"))
	for _, choice := range []struct{ name, label, detail string }{
		{"auto", "Auto", autoDetail},
		{"nerd", "Nerd Font", "Devicons & Seti"},
		{"expressive", "Expressive", "Pure width-2 Emoji"},
		{"classic", "Classic", "Universal text"},
	} {
		choice := choice
		label, detail := choice.label, choice.detail
		if a.cfg.FileIcons == choice.name {
			if a.iconCaps.ExplicitOverride {
				detail = "Saved · " + detail
			} else {
				label += " · current"
			}
			selected = len(choices)
		}
		choices = append(choices, item{
			Label:     label,
			Detail:    detail,
			IconTheme: choice.name,
			Action: func() {
				a.cfg.FileIcons = choice.name
				a.rememberIcons("File icons: " + fileIconModeLabel(choice.name))
			},
		})
	}
	a.setModal(&modal{
		Title:    "File Icon Theme",
		Subtitle: subtitle,
		Items:    choices,
		Selected: selected,
		Content:  newIconPreview("file"),
		Hint:     hint,
	})
}

func (a *App) chooseActionIcons() {
	subtitle, hint := a.iconPickerText("Toolbar, activity bar & panels · live preview", actionIconModeLabel(a.effectiveActivityIcons()))
	var choices []item
	selected := 0
	autoDetail := "Smart · " + actionIconModeLabel(a.resolveActivityIconMode("auto"))
	for _, choice := range []struct{ name, label, detail string }{
		{"auto", "Auto", autoDetail},
		{"nerd", "Nerd Font", "Patched-font BMP"},
		{"unicode", "Unicode", "Standard BMP"},
		{"ascii", "ASCII", "7-bit safe"},
	} {
		choice := choice
		label, detail := choice.label, choice.detail
		if a.cfg.ActivityIcons == choice.name {
			if a.iconCaps.ExplicitOverride {
				detail = "Saved · " + detail
			} else {
				label += " · current"
			}
			selected = len(choices)
		}
		choices = append(choices, item{
			Label:     label,
			Detail:    detail,
			IconTheme: choice.name,
			Action: func() {
				a.cfg.ActivityIcons = choice.name
				a.rememberIcons("Button and sidebar icons: " + actionIconModeLabel(choice.name))
			},
		})
	}
	a.setModal(&modal{
		Title:    "Button & Sidebar Icons",
		Subtitle: subtitle,
		Items:    choices,
		Selected: selected,
		Content:  newIconPreview("action"),
		Hint:     hint,
	})
}

func (a *App) rememberIcons(message string) {
	a.hoverCommand, a.hoverHint = "", ""
	a.pressedCommand = ""
	if a.cfg.FilePath != "" {
		if err := config.SaveIcons(a.cfg.FilePath, a.cfg.FileIcons, a.cfg.ActivityIcons); err != nil {
			if a.iconCaps.ExplicitOverride {
				a.notify("Could not save icon preferences: " + err.Error())
				return
			}
			a.notify("Icons applied for this session; could not save: " + err.Error())
			return
		}
	}
	if a.iconCaps.ExplicitOverride {
		a.notify(message + " (saved; " + a.iconCaps.Reason + " active in this session)")
		a.refreshSettingsTab()
		return
	}
	a.notify(message)
	a.refreshSettingsTab()
}
