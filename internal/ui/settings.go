package ui

import (
	"fmt"

	"sunbook/internal/config"
	"sunbook/internal/editor"
)

func (a *App) settings() {
	theme := a.cfg.Theme.Name
	if preset, ok := config.FindTheme(theme); ok {
		theme = preset.Label
	} else if theme == "" {
		theme = "Custom"
	}
	files := a.fileIconsSummary()
	buttons := a.activityIconsSummary()
	wrap := "Off"
	if a.cfg.WordWrap == "on" {
		wrap = "On"
	}
	fontDisplay := a.fontDisplayPreset().Label
	compSummary := "Auto"
	if !a.cfg.AutoTriggerCompletion() {
		compSummary = "Manual"
	}
	if a.cfg.LocalCompletionFallback() {
		compSummary += " · Local"
	}
	if a.cfg.InlineCompletionEnabled() && len(a.inlineCompletionProviders()) > 0 {
		compSummary += " · Inline"
	}
	inlayLabel := "On"
	if !a.inlayHintsEnabled() {
		inlayLabel = "Off"
	}
	overviewLabel := "On"
	if !a.cfg.OverviewRulerEnabled() {
		overviewLabel = "Off"
	}
	stickyLabel := fmt.Sprintf("On · max %d lines", a.cfg.EffectiveStickyScrollMaxLines())
	if !a.cfg.StickyScrollEnabled() {
		stickyLabel = "Off"
	}
	mdSyncLabel := "On"
	if !a.markdownPreviewSyncScrollEnabled() {
		mdSyncLabel = "Off"
	}
	a.setModal(&modal{Kind: modalKindSettings, Title: "Settings", Compact: true, Hint: "↑/↓ choose · Enter opens · Esc closes",
		Items: []item{
			{Label: "Theme…", Detail: theme, Action: a.chooseTheme},
			{Label: "File Icons…", Detail: files, Action: a.chooseFileIcons},
			{Label: "Button & Sidebar Icons…", Detail: buttons, Action: a.chooseActionIcons},
			{Label: "Plugin Settings…", Detail: "Configure installed plugins", Action: a.configurePlugins},
			{Label: "Plugins…", Detail: "Install, enable and inspect health", Action: func() { a.showSidebar("Plugins"); a.refreshPlugins() }},
			{Label: "Word Wrap…", Detail: wrap, Action: a.toggleWordWrap},
			{Label: "Font Display…", Detail: fontDisplay, Action: a.chooseFontDisplay},
			{Label: "Mouse Capture", Detail: a.mouseCaptureLabel(), Action: a.toggleMouseCapture},
			{Label: "Copy Mode Native Sheet…", Detail: a.copyModeNativeSheetLabel(), Action: a.chooseCopyModeNativeSheet},
			{Label: "Compact UI", Detail: a.compactUILabel(), Action: a.toggleCompactUI},
			{Label: "Remote-SSH…", Detail: "Server download: " + a.cfg.SSH.ServerDownload, Action: a.remoteSettingsMenu},
			{Label: "ACP Agents & Review…", Detail: a.acpSettingsSummary(), Action: a.acpSettingsMenu},
			{Label: "Code Completion…", Detail: compSummary, Action: a.completionSettingsMenu},
			{Label: "Inlay Hints", Detail: inlayLabel, Action: a.toggleInlayHints},
			{Label: "Scrollbar Overview Ruler", Detail: overviewLabel, Action: a.toggleOverviewRuler},
			{Label: "Sticky Scroll…", Detail: stickyLabel, Action: a.stickyScrollSettingsMenu},
			{Label: "Tools & Language Servers…", Detail: a.toolsSettingsSummary(), Action: a.openToolsManager},
			{Label: "Markdown Preview Sync Scroll", Detail: mdSyncLabel, Action: a.toggleMarkdownPreviewSyncScroll},
			{Label: "Check for Updates…", Detail: a.appUpdateSummary(), Action: a.openAppUpdater},
		}})
}

func (a *App) acpSettingsSummary() string {
	id, name, _ := a.resolveInitialAgent()
	if name == "" {
		name = id
	}
	if name == "" {
		name = "None"
	}
	mode := "Unified"
	if a.cfg.AgentReview.EffectiveViewMode() == "split" {
		mode = "Split"
	}
	return name + " · " + mode
}

func (a *App) acpSettingsMenu() {
	autoSave := "On"
	if !a.cfg.AgentReview.EffectiveAutoSaveOnReject() {
		autoSave = "Off"
	}
	autoCtx := "On"
	if !a.cfg.AgentReview.EffectiveAutoAttachContext() {
		autoCtx = "Off"
	}
	viewMode := a.cfg.AgentReview.EffectiveViewMode()
	a.setModal(&modal{
		Title:      "ACP Agents & Multi-File Review",
		Compact:    true,
		AutoHeight: true,
		Items: []item{
			{Label: "Configure SunBook Native Agent…", Detail: "Built-in Harness · Provider, Model, API Key (0600), Sandbox & Test", Action: a.configureNativeAgent},
			{Label: "Select / Connect Coding Agent…", Detail: a.acpSettingsSummary(), Action: a.chooseACPAgent},
			{Label: "Resume Saved Native Agent Session…", Detail: "Browse workspace JSONL session history", Action: a.chooseNativeAgentSessions},
			{Label: "Rewind to Native Agent Checkpoint…", Detail: "Restore pre-turn files & conversation branch", Action: a.chooseNativeAgentCheckpoints},
			{Label: "Auto-Save Clean Files on Reject Hunk", Detail: autoSave, Action: func() {
				next := !a.cfg.AgentReview.EffectiveAutoSaveOnReject()
				a.cfg.AgentReview.AutoSaveOnReject = config.BoolPtr(next)
				if a.cfg.FilePath != "" {
					_ = config.SaveAgentReview(a.cfg.FilePath, a.cfg.AgentReview)
				}
				a.acpSettingsMenu()
			}},
			{Label: "Auto-Attach Active File & Selection", Detail: autoCtx, Action: func() {
				next := !a.cfg.AgentReview.EffectiveAutoAttachContext()
				a.cfg.AgentReview.AutoAttachContext = config.BoolPtr(next)
				if a.acp != nil {
					a.acp.attachActiveFile = next
					a.acp.attachSelection = next
				}
				if a.cfg.FilePath != "" {
					_ = config.SaveAgentReview(a.cfg.FilePath, a.cfg.AgentReview)
				}
				a.acpSettingsMenu()
			}},
			{Label: "Default Review View Mode", Detail: viewMode, Action: func() {
				if viewMode == "split" {
					a.cfg.AgentReview.DefaultViewMode = "unified"
				} else {
					a.cfg.AgentReview.DefaultViewMode = "split"
				}
				if a.agentReview != nil {
					a.agentReview.ViewMode = a.cfg.AgentReview.EffectiveViewMode()
				}
				if a.cfg.FilePath != "" {
					_ = config.SaveAgentReview(a.cfg.FilePath, a.cfg.AgentReview)
				}
				a.acpSettingsMenu()
			}},
			{Label: "Reset Session ACP Approval Rules", Detail: "Clear allow_always / reject_always rules", Action: a.resetACPApprovals},
			{Label: "View ACP Agent Logs", Detail: "Inspect bounded stderr tail", Action: a.showACPStderr},
		},
		Hint: "↑/↓ choose · Enter toggles or opens · Esc closes",
	})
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
			return
		}
	}
	a.notify("Compact UI: " + state)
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
			return
		}
	}
	a.notify("Word Wrap: " + a.cfg.WordWrap)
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
		return
	}
	a.notify(message)
}
