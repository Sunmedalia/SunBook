package ui

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/plugin"
)

// reloadConfigFromDisk reloads config.json (and its sibling plugin-settings file)
// when changed on disk (or when force is true) and live-applies all hot-reloadable
// settings to the running App without restarting.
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
	pluginSettingsPath := config.PluginSettingsPath(a.cfg.FilePath)
	curPS, _ := statMouseCaptureFile(pluginSettingsPath)

	if !force && a.configSync.sameAs(curCfg) && a.pluginSettingsSync.sameAs(curPS) {
		return false, nil
	}
	// If config.json had a parse/validation error on this exact file version,
	// stay silent until the file actually changes again on disk.
	if !force && a.configReloadFailedDisk.initialized && a.configReloadFailedDisk.sameAs(curCfg) && a.pluginSettingsSync.sameAs(curPS) {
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
	a.pluginSettingsSync = curPS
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

func samePluginPrefs(a, b map[string]plugin.Preference) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func samePluginSettings(a, b map[string]map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func sameHostPluginSettings(a, b map[string]map[string]map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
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
	mdSyncChanged := prev.MarkdownPreviewSyncScrollEnabled() != next.MarkdownPreviewSyncScrollEnabled()
	compactChanged := prev.CompactUI != next.CompactUI
	scrollbackChanged := prev.TerminalScrollback != next.TerminalScrollback
	pluginsChanged := !samePluginPrefs(prev.Plugins, next.Plugins) ||
		!samePluginSettings(prev.PluginSettings, next.PluginSettings) ||
		!sameHostPluginSettings(prev.HostPluginSettings, next.HostPluginSettings)
	trustedChanged := !slices.Equal(prev.TrustedFolders, next.TrustedFolders)
	acpChanged := prev.DefaultAgent != next.DefaultAgent ||
		!reflect.DeepEqual(prev.Agents, next.Agents) ||
		!reflect.DeepEqual(prev.AgentReview, next.AgentReview) ||
		!reflect.DeepEqual(prev.NativeAgent, next.NativeAgent) ||
		!maps.Equal(prev.AgentSecrets, next.AgentSecrets) ||
		!reflect.DeepEqual(prev.AgentMCPSecrets, next.AgentMCPSecrets)
	workspaceModeChanged := prev.EffectiveWorkspaceMode() != next.EffectiveWorkspaceMode()
	adeChanged := !reflect.DeepEqual(prev.ADE, next.ADE)
	remoteWatcherChanged := prev.EffectiveSSHRemoteWatcher() != next.EffectiveSSHRemoteWatcher()
	autoForwardChanged := prev.EffectiveSSHAutoForwardPorts() != next.EffectiveSSHAutoForwardPorts()
	toolsChanged := !slices.Equal(prev.ExtraPaths, next.ExtraPaths) ||
		!maps.Equal(prev.Tools, next.Tools) ||
		!reflect.DeepEqual(prev.ToolsUseGHProxy, next.ToolsUseGHProxy) ||
		prev.ToolProbeShell != next.ToolProbeShell ||
		!reflect.DeepEqual(prev.ToolDetectMason, next.ToolDetectMason) ||
		prev.ToolCatalogDisableBuiltin != next.ToolCatalogDisableBuiltin ||
		!reflect.DeepEqual(prev.ToolRecipes, next.ToolRecipes) ||
		!slices.Equal(prev.SSH.ExtraPaths, next.SSH.ExtraPaths) ||
		!reflect.DeepEqual(prev.SSH.Hosts, next.SSH.Hosts)
	otherChanged := prev.AutoPairs != next.AutoPairs ||
		prev.RestoreSession != next.RestoreSession ||
		prev.OverviewRulerEnabled() != next.OverviewRulerEnabled() ||
		prev.StickyScrollEnabled() != next.StickyScrollEnabled() ||
		prev.EffectiveStickyScrollMaxLines() != next.EffectiveStickyScrollMaxLines() ||
		prev.AutoTriggerCompletion() != next.AutoTriggerCompletion() ||
		prev.LocalCompletionFallback() != next.LocalCompletionFallback() ||
		prev.InlineCompletionEnabled() != next.InlineCompletionEnabled() ||
		prev.InlineCompletionDebounceMs != next.InlineCompletionDebounceMs ||
		!slices.Equal(prev.InlineCompletionExclude, next.InlineCompletionExclude) ||
		prev.InlineCompletionPlugin != next.InlineCompletionPlugin ||
		prev.PythonPath != next.PythonPath ||
		prev.Shell != next.Shell ||
		!slices.Equal(prev.ShellArgs, next.ShellArgs) ||
		prev.PluginUseGHProxy != next.PluginUseGHProxy ||
		!reflect.DeepEqual(prev.UpdateUseGHProxy, next.UpdateUseGHProxy) ||
		prev.PluginCatalogURL != next.PluginCatalogURL ||
		!reflect.DeepEqual(prev.Formatters, next.Formatters) ||
		!reflect.DeepEqual(prev.FormatByLang, next.FormatByLang) ||
		!reflect.DeepEqual(prev.SSH, next.SSH)

	hostKey := a.workspace().Target().HostKey()
	changedServers := diffConfigServers(
		effectiveBuiltinServers(prev, hostKey),
		effectiveBuiltinServers(next, hostKey),
	)
	anyChanged := themeChanged || fontChanged || iconsChanged || wrapChanged || indentChanged ||
		keysChanged || mouseChanged || copySheetChanged || inlayChanged || mdSyncChanged || compactChanged || scrollbackChanged ||
		pluginsChanged || trustedChanged || acpChanged || workspaceModeChanged || adeChanged || toolsChanged || otherChanged || len(changedServers) > 0

	if !anyChanged {
		return false
	}

	a.cfg = next

	if adeChanged {
		if a.ade != nil {
			if prev.ADE.EffectiveAutoSwitchReview() != next.ADE.EffectiveAutoSwitchReview() {
				a.ade.autoSwitchReview = next.ADE.EffectiveAutoSwitchReview()
			}
			if prev.ADE.EffectiveAgentRatio() != next.ADE.EffectiveAgentRatio() {
				a.ade.agentRatio = clampADEAgentRatio(next.ADE.EffectiveAgentRatio())
			}
		}
		if a.adeMux != nil {
			if prev.ADE.EffectiveMaxActiveLanes() != next.ADE.EffectiveMaxActiveLanes() {
				a.adeMux.maxLanes = next.ADE.EffectiveMaxActiveLanes()
			}
		}
	}

	if acpChanged && a.acp != nil {
		agents := a.cfg.Agents
		if len(agents) == 0 {
			agents = config.DefaultAgents()
		}
		if isNativeAgentID(a.acp.agentID) {
			if a.acp.nativeSession != nil {
				a.acp.nativeSession.SetReasoningEffort(a.cfg.NativeAgent.ReasoningEffort)
				a.onNativeAgentConfigReloaded()
			}
		} else if ag, ok := agents[a.acp.agentID]; ok && !ag.Disabled && ag.Command != "" {
			a.acp.agentCfg = ag
			a.acp.agentName = ag.EffectiveName(a.acp.agentID)
		} else if a.acp.client == nil && a.acp.nativeSession == nil {
			a.acp.agentID, a.acp.agentName, a.acp.agentCfg = a.resolveInitialAgent()
		}
		if a.agentReview != nil && a.agentReview.ViewMode == "" {
			a.agentReview.ViewMode = a.cfg.AgentReview.EffectiveViewMode()
		}
	}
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
	if mdSyncChanged && a.markdownPreviewSyncScrollEnabled() {
		if p := a.pluginPreview(); p != nil && p.StaticBuffer == nil {
			a.syncMarkdownPreviewFromEditor(p, false)
		}
	}
	if compactChanged {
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
	}
	if pluginsChanged {
		a.clearHostMetricsCache()
		a.resetPluginStatusBars()
		a.syncPluginLanguageServers()
		if a.plugins != nil {
			a.refreshPlugins()
		}
	} else if len(changedServers) > 0 {
		a.syncOpenDocLSPBindings()
	}
	if toolsChanged || prev.PythonPath != next.PythonPath {
		a.retryMissingLanguageServers()
	}
	if a.isRemote() && remoteWatcherChanged {
		if a.cfg.EffectiveSSHRemoteWatcher() {
			a.initWorkspaceWatcher()
		} else {
			a.closeWorkspaceWatcher()
			a.tightenFallbackPollDeadline()
		}
	}
	if a.isRemote() && autoForwardChanged {
		a.scheduleNextPortDetect(time.Now().Add(500 * time.Millisecond))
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

func effectiveBuiltinServers(cfg config.Config, authority string) map[string]config.Server {
	keys := make(map[string]struct{}, len(cfg.Servers))
	for k := range cfg.Servers {
		keys[k] = struct{}{}
	}
	if authority != "" {
		if hc, ok := cfg.SSH.Hosts[authority]; ok {
			for k := range hc.Servers {
				keys[k] = struct{}{}
			}
		}
	}
	out := make(map[string]config.Server, len(keys))
	for k := range keys {
		out[k] = cfg.EffectiveServerForHost(authority, k)
	}
	return out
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
