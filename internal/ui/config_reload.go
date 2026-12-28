package ui

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"sunbook/internal/config"
	"sunbook/internal/editor"
)

// reloadConfigFromDisk reloads config.json when changed on disk (or when force
// is true) and live-applies all hot-reloadable settings to the running App
// without restarting.
func (a *App) reloadConfigFromDisk(force, notifyUser bool) bool {
	return a.reloadConfigFromDiskWith(force, notifyUser, true)
}

func (a *App) reloadConfigFromDiskWith(force, notifyUser, applyMouse bool) bool {
	changed, _ := a.reloadConfigFromDiskStatus(force, notifyUser, applyMouse)
	return changed
}

func (a *App) reloadConfigFromDiskStatus(force, notifyUser, applyMouse bool) (bool, error) {
	if a.cfg.FilePath == "" {
		return false, nil
	}
	curCfg, cfgErr := statMouseCaptureFile(a.cfg.FilePath)
	if cfgErr != nil {
		return false, cfgErr
	}

	if !force && a.configSync.sameAs(curCfg) {
		return false, nil
	}
	// If config.json had a parse/validation error on this exact file version,
	// stay silent until the file actually changes again on disk.
	if !force && a.configReloadFailedDisk.initialized && a.configReloadFailedDisk.sameAs(curCfg) {
		return false, nil
	}

	next, err := config.Load(a.cfg.FilePath)
	if err != nil {
		if force || !a.configReloadFailedDisk.sameAs(curCfg) {
			a.configReloadFailedDisk = curCfg
			if notifyUser && !a.isDetached() {
				a.notify("Config reload skipped (" + filepath.Base(a.cfg.FilePath) + "): " + err.Error())
			}
		}
		return false, err
	}
	a.configSync = curCfg
	a.configReloadFailedDisk = mouseCaptureFileState{}
	if len(next.LoadWarnings) > 0 && notifyUser && !a.isDetached() {
		a.notify("Config reload warning: " + strings.Join(next.LoadWarnings, "; "))
	}

	// Respect the session-local mouseCapture override if an earlier in-editor
	// save of mouseCapture failed and the on-disk file hasn't changed since.
	if a.mouseCaptureSaveFailed && a.mouseCaptureFailedDisk.sameAs(curCfg) {
		next.MouseCapture = a.cfg.MouseCapture
	} else {
		a.mouseCaptureSaveFailed = false
		a.mouseCaptureFailedDisk = mouseCaptureFileState{}
		a.mouseCaptureSync = curCfg
	}

	return a.applyReloadedConfig(next, notifyUser, applyMouse), nil
}

func (a *App) applyReloadedConfig(next config.Config, notifyUser, applyMouse bool) bool {
	prev := a.cfg

	themeChanged := prev.Theme != next.Theme
	fontChanged := prev.FontDisplay != next.FontDisplay
	iconsChanged := prev.ActivityIcons != next.ActivityIcons || prev.FileIcons != next.FileIcons
	wrapChanged := prev.WordWrap != next.WordWrap
	indentChanged := prev.TabSize != next.TabSize || prev.InsertSpaces != next.InsertSpaces
	keysChanged := !maps.Equal(prev.Keybindings, next.Keybindings)
	mouseChanged := prev.MouseCapture != next.MouseCapture
	copySheetChanged := prev.EffectiveCopyModeNativeSheet() != next.EffectiveCopyModeNativeSheet()
	inlayChanged := prev.InlayHintsEnabled() != next.InlayHintsEnabled()
	compactChanged := prev.CompactUI != next.CompactUI
	hintBarChanged := prev.ShowHintBar != next.ShowHintBar
	scrollbackChanged := prev.TerminalScrollback != next.TerminalScrollback
	trustedChanged := !slices.Equal(prev.TrustedFolders, next.TrustedFolders)
	toolsChanged := !slices.Equal(prev.ExtraPaths, next.ExtraPaths) ||
		!maps.Equal(prev.Tools, next.Tools) ||
		!reflect.DeepEqual(prev.ToolsUseGHProxy, next.ToolsUseGHProxy) ||
		prev.ToolProbeShell != next.ToolProbeShell ||
		!reflect.DeepEqual(prev.ToolDetectMason, next.ToolDetectMason) ||
		prev.ToolCatalogDisableBuiltin != next.ToolCatalogDisableBuiltin ||
		!reflect.DeepEqual(prev.ToolRecipes, next.ToolRecipes)
	otherChanged := prev.AutoPairs != next.AutoPairs ||
		prev.RestoreSession != next.RestoreSession ||
		prev.OverviewRulerEnabled() != next.OverviewRulerEnabled() ||
		prev.StickyScrollEnabled() != next.StickyScrollEnabled() ||
		prev.EffectiveStickyScrollMaxLines() != next.EffectiveStickyScrollMaxLines() ||
		prev.AutoTriggerCompletion() != next.AutoTriggerCompletion() ||
		prev.LocalCompletionFallback() != next.LocalCompletionFallback() ||
		prev.PythonPath != next.PythonPath ||
		prev.Shell != next.Shell ||
		!slices.Equal(prev.ShellArgs, next.ShellArgs) ||
		!reflect.DeepEqual(prev.UpdateUseGHProxy, next.UpdateUseGHProxy) ||
		!reflect.DeepEqual(prev.Formatters, next.Formatters) ||
		!reflect.DeepEqual(prev.FormatByLang, next.FormatByLang)

	changedServers := diffConfigServers(prev.Servers, next.Servers)
	anyChanged := themeChanged || fontChanged || iconsChanged || wrapChanged || indentChanged ||
		keysChanged || mouseChanged || copySheetChanged || inlayChanged || compactChanged || hintBarChanged || scrollbackChanged ||
		trustedChanged || toolsChanged || otherChanged || len(changedServers) > 0

	if !anyChanged {
		return false
	}

	a.cfg = next

	if themeChanged {
		a.applyTheme(a.cfg.Theme)
	} else if fontChanged {
		a.themeSeq++
		for _, d := range a.docs {
			a.scheduleHighlight(d)
		}
	}
	if wrapChanged && a.cfg.WordWrap == "on" {
		for _, p := range a.editorPanes() {
			for _, v := range p.ViewCache {
				if v != nil {
					v.Left = 0
				}
			}
		}
	}
	if indentChanged {
		a.renderCache().reset()
		a.refreshAllDocSettings()
	}
	if keysChanged {
		a.registerCommands()
	}
	if mouseChanged {
		if applyMouse {
			a.applyMouseCapture()
		}
		a.refreshSettingsMouseCapture()
	}
	if copySheetChanged {
		a.refreshSettingsCopyModeNativeSheet()
	}
	if inlayChanged {
		a.inlayHintsDisabled = !a.cfg.InlayHintsEnabled()
		if !a.inlayHintsEnabled() {
			for _, d := range a.docs {
				a.clearInlayHints(d)
			}
		} else {
			a.refreshAllInlayHints()
		}
	}
	if compactChanged || hintBarChanged {
		a.hoverCommand, a.hoverHint = "", ""
		a.pressedCommand = ""
	}
	if scrollbackChanged && a.cfg.TerminalScrollback > 0 {
		for _, tab := range a.terminals {
			a.setTerminalTabScrollbackSize(tab, a.cfg.TerminalScrollback)
		}
	}
	if toolsChanged || prev.PythonPath != next.PythonPath {
		a.configureWorkspaceTools()
	}
	if len(changedServers) > 0 {
		for _, key := range changedServers {
			a.stopLanguageServer(key)
		}
		a.syncOpenDocLSPBindings()
	}
	if toolsChanged || prev.PythonPath != next.PythonPath {
		a.retryMissingLanguageServers()
	}

	if a.settingsTabOpen() {
		a.refreshSettingsTab()
	}
	a.invalidate()
	if notifyUser && !a.isDetached() {
		if mouseChanged {
			a.notify(a.mouseCaptureSyncNotice())
		} else {
			a.notify("Reloaded " + filepath.Base(a.cfg.FilePath))
		}
	}
	return true
}

func diffConfigServers(oldServers, newServers map[string]config.Server) []string {
	var changed []string
	seen := make(map[string]struct{}, len(oldServers)+len(newServers))
	for k := range oldServers {
		seen[k] = struct{}{}
	}
	for k := range newServers {
		seen[k] = struct{}{}
	}
	for k := range seen {
		aBytes, _ := json.Marshal(oldServers[k])
		bBytes, _ := json.Marshal(newServers[k])
		_, inOld := oldServers[k]
		_, inNew := newServers[k]
		if inOld != inNew || string(aBytes) != string(bBytes) {
			changed = append(changed, k)
		}
	}
	slices.Sort(changed)
	return changed
}

// refreshAllDocSettings resolves per-document .editorconfig / indentation
// settings for every open document and returns true if any document changed.
func (a *App) refreshAllDocSettings() bool {
	changed := false
	tabChanged := false
	for _, d := range a.docs {
		if d == nil {
			continue
		}
		oldTab := d.Settings.TabSize
		if a.applyDocSettings(d) {
			changed = true
			if d.Settings.TabSize != oldTab {
				tabChanged = true
			}
		}
	}
	if tabChanged {
		a.renderCache().reset()
	}
	return changed
}

func (a *App) applyDocSettings(d *editor.Document) bool {
	if d == nil {
		return false
	}
	return a.resolveEditorConfigForDoc(d)
}
