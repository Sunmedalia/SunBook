package ui

import (
	"fmt"
	"maps"
	"strings"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/plugin"
)

func (a *App) configurePlugins() {
	var items []item
	for _, status := range a.pluginStatuses {
		entry := status.Entry
		if len(entry.Manifest.Settings) == 0 || entry.Error != "" {
			continue
		}
		items = append(items, item{Label: entry.Manifest.Name, Detail: "Configure plugin settings", Action: func() { a.configurePlugin(entry.Manifest) }})
	}
	if len(items) == 0 {
		a.notify("No installed plugins declare configurable settings")
		return
	}
	a.setModal(&modal{Title: "Configure Plugin", Compact: true, AutoHeight: true, Items: items, Hint: "↑/↓ choose · Enter configures · Esc closes"})
}

func (a *App) remoteHostSettingsKey() string {
	t := a.workspace().Target()
	if t.IsRemote && t.Authority() != "" {
		return t.Authority()
	}
	return ""
}

func (a *App) effectivePluginSettings(pluginID string) map[string]any {
	base := a.cfg.PluginSettings[pluginID]
	var host map[string]any
	if hostKey := a.remoteHostSettingsKey(); hostKey != "" && a.cfg.HostPluginSettings != nil {
		if byPlugin := a.cfg.HostPluginSettings[hostKey]; byPlugin != nil {
			host = byPlugin[pluginID]
		}
	}
	if len(base) == 0 && len(host) == 0 {
		return nil
	}
	merged := make(map[string]any, len(base)+len(host))
	for k, v := range base {
		merged[k] = v
	}
	for k, v := range host {
		merged[k] = v
	}
	return merged
}

func (a *App) pluginSettingsForScope(pluginID string, editGlobal bool) map[string]any {
	if editGlobal || a.remoteHostSettingsKey() == "" {
		return maps.Clone(a.cfg.PluginSettings[pluginID])
	}
	return a.effectivePluginSettings(pluginID)
}

func (a *App) hostOverrideKeysForPlugin(pluginID string) map[string]bool {
	hostKey := a.remoteHostSettingsKey()
	if hostKey == "" || a.cfg.HostPluginSettings == nil {
		return nil
	}
	byPlugin := a.cfg.HostPluginSettings[hostKey]
	if byPlugin == nil || len(byPlugin[pluginID]) == 0 {
		return nil
	}
	out := make(map[string]bool, len(byPlugin[pluginID]))
	for k := range byPlugin[pluginID] {
		out[k] = true
	}
	return out
}

func (a *App) configurePlugin(manifest plugin.Manifest) {
	a.configurePluginWithScope(manifest, false)
}

func (a *App) configurePluginWithScope(manifest plugin.Manifest, editGlobal bool) {
	hostKey := a.remoteHostSettingsKey()
	if hostKey == "" {
		editGlobal = true
	}
	var rawSource map[string]any
	if editGlobal {
		rawSource = a.cfg.PluginSettings[manifest.ID]
	} else {
		rawSource = a.effectivePluginSettings(manifest.ID)
	}
	values, err := manifest.ResolveSettings(rawSource)
	if err != nil {
		// Permit repairing an invalid stored field without exposing its value.
		values, _ = manifest.ResolveSettings(nil)
		for _, field := range manifest.Settings {
			if v, ok := rawSource[field.ID]; ok {
				if valid, e := field.Validate(v); e == nil {
					values[field.ID] = valid
				}
			}
		}
	}
	hostOverrides := a.hostOverrideKeysForPlugin(manifest.ID)
	var items []item
	if hostKey != "" {
		if !editGlobal {
			items = append(items, item{
				Label:  "Scope: SSH " + hostKey + " (overrides global)",
				Detail: "Enter switches to Global defaults",
				Action: func() { a.configurePluginWithScope(manifest, true) },
			})
		} else {
			items = append(items, item{
				Label:  "Scope: Global (all workspaces)",
				Detail: "Enter switches to SSH " + hostKey,
				Action: func() { a.configurePluginWithScope(manifest, false) },
			})
		}
	}
	for _, field := range manifest.Settings {
		field := field
		curVal := values[field.ID]
		detail := fmt.Sprint(curVal)
		isHostOverride := !editGlobal && hostOverrides[field.ID]
		if field.Type == "boolean" {
			if b, ok := curVal.(bool); ok && b {
				detail = "On"
			} else {
				detail = "Off"
			}
			if isHostOverride {
				detail += " · host"
			}
			items = append(items, item{Label: field.Title, Detail: detail, Action: func() {
				next := true
				if b, ok := curVal.(bool); ok {
					next = !b
				}
				if err := a.savePluginSettingForScope(manifest, field.ID, next, editGlobal); err != nil {
					a.notify("Could not save plugin settings: " + err.Error())
					return
				}
				a.configurePluginWithScope(manifest, editGlobal)
				if manifest.HasLanguageServers() {
					a.notify("LSP setting updated; language server restarted if active")
				} else {
					a.notify("Plugin settings saved; used on next command / Refresh")
				}
			}})
			continue
		}
		if field.Secret {
			detail = "Not set"
			if curVal != "" {
				if isHostOverride {
					detail = "•••••• · host"
				} else {
					detail = "•••••• · configured"
				}
			}
		} else if detail == "" {
			detail = "Not set"
			if isHostOverride {
				detail += " · host"
			}
		} else if isHostOverride {
			detail += " · host"
		}
		items = append(items, item{Label: field.Title + "…", Detail: detail, Action: func() { a.editPluginSettingForScope(manifest, field, curVal, editGlobal) }})
	}
	if hostKey != "" && !editGlobal && len(hostOverrides) > 0 {
		items = append(items, item{
			Label:  "Reset SSH Host Overrides",
			Detail: "Clear overrides for " + hostKey + " and inherit global",
			Action: func() {
				if err := a.resetPluginHostOverrides(manifest); err != nil {
					a.notify("Could not reset SSH host overrides: " + err.Error())
					return
				}
				a.configurePluginWithScope(manifest, false)
				a.notify("Cleared SSH host overrides for " + hostKey)
			},
		})
	}
	if manifest.HasLanguageServers() {
		var matchedEntry plugin.Entry
		matchedEntry.Manifest = manifest
		for _, s := range a.pluginStatuses {
			if s.Entry.Manifest.ID == manifest.ID {
				matchedEntry = s.Entry
				break
			}
		}
		items = append(items, item{Label: "Check Language Server…", Detail: "Verify binary path, runtime state and stderr", Action: func() { a.checkPluginLanguageServersWithScope(matchedEntry, editGlobal, true) }})
	}
	if manifest.SettingsTestCommand != "" {
		items = append(items, item{Label: "Test Connection…", Detail: "Check saved settings; sends no document", Action: func() { a.testPluginConfigurationCommandWithScope(manifest, manifest.SettingsTestCommand, editGlobal) }})
	}
	for _, command := range manifest.Commands {
		if command.SettingsTest && command.ID != manifest.SettingsTestCommand {
			cmdID := command.ID
			items = append(items, item{Label: command.Title + "…", Detail: "Send a fixed prompt; sends no document", Action: func() { a.testPluginConfigurationCommandWithScope(manifest, cmdID, editGlobal) }})
		}
	}
	hint := "Enter edits and saves · Esc closes · applies on next command"
	if manifest.HasLanguageServers() {
		hint = "Enter edits/toggles and saves · Esc closes · updates active LSP"
	}
	title := manifest.Name + " · Configure"
	subtitle := ""
	if hostKey != "" {
		if editGlobal {
			subtitle = "Editing global defaults"
		} else {
			subtitle = "Editing SSH host overrides (" + hostKey + ")"
		}
	}
	a.setModal(&modal{Title: title, Subtitle: subtitle, Compact: true, AutoHeight: true, Items: items,
		Hint: hint})
}

func (a *App) editPluginSetting(manifest plugin.Manifest, field plugin.Setting, current any) {
	a.editPluginSettingForScope(manifest, field, current, a.remoteHostSettingsKey() == "")
}

func (a *App) editPluginSettingForScope(manifest plugin.Manifest, field plugin.Setting, current any, editGlobal bool) {
	initial := fmt.Sprint(current)
	placeholder := field.Description
	if field.Secret {
		initial = ""
		placeholder = "New API key (hidden); empty keeps current key"
	} else if placeholder == "" && field.Type == "integer" {
		placeholder = fmt.Sprintf("Integer (%d–%d)", field.Minimum, field.Maximum)
	}
	subtitle := ""
	if hostKey := a.remoteHostSettingsKey(); hostKey != "" {
		if editGlobal {
			subtitle = "Scope: Global"
		} else {
			subtitle = "Scope: SSH " + hostKey
		}
	}
	m := &modal{Title: manifest.Name + " · " + field.Title, Subtitle: subtitle, Input: initial, Placeholder: placeholder,
		InputEnabled: true, Secret: field.Secret, Compact: true,
		Hint: "Enter saves · Esc cancels"}
	m.Accept = func(bool) {
		if field.Secret && m.Input == "" {
			a.configurePluginWithScope(manifest, editGlobal)
			return
		}
		value, err := field.Parse(m.Input)
		if err != nil {
			m.Hint = err.Error()
			return
		}
		if err = a.savePluginSettingForScope(manifest, field.ID, value, editGlobal); err != nil {
			m.Hint = "Could not save plugin settings"
			return
		}
		a.configurePluginWithScope(manifest, editGlobal)
		if manifest.HasLanguageServers() {
			a.notify("LSP settings saved; active language server updated")
		} else {
			a.notify("Plugin settings saved; used on next command / Refresh")
		}
	}
	if field.Secret {
		m.Hint = "Enter saves · empty keeps key · Ctrl+D clears saved key · plaintext (0600)"
		m.ClearSecret = func() {
			m.Input = ""
			if err := a.savePluginSettingForScope(manifest, field.ID, "", editGlobal); err != nil {
				m.Hint = "Could not clear saved key"
				return
			}
			a.configurePluginWithScope(manifest, editGlobal)
		}
	}
	a.setModal(m)
}

func (a *App) savePluginSetting(manifest plugin.Manifest, key string, value any) error {
	return a.savePluginSettingForScope(manifest, key, value, a.remoteHostSettingsKey() == "")
}

func (a *App) savePluginSettingForScope(manifest plugin.Manifest, key string, value any, editGlobal bool) error {
	hostKey := a.remoteHostSettingsKey()
	if hostKey == "" {
		editGlobal = true
	}
	if !editGlobal {
		// Validate the effective merged settings before recording the per-host override.
		effective := a.effectivePluginSettings(manifest.ID)
		values := make(map[string]any, len(manifest.Settings))
		for _, field := range manifest.Settings {
			v, ok := effective[field.ID]
			if !ok {
				v = field.Default
			}
			if checked, e := field.Validate(v); e == nil {
				values[field.ID] = checked
			} else {
				values[field.ID] = field.Default
			}
		}
		values[key] = value
		checked, err := manifest.ResolveSettings(values)
		if err != nil {
			return err
		}
		nextHosts := cloneHostPluginSettings(a.cfg.HostPluginSettings)
		if nextHosts[hostKey] == nil {
			nextHosts[hostKey] = make(map[string]map[string]any)
		}
		if nextHosts[hostKey][manifest.ID] == nil {
			nextHosts[hostKey][manifest.ID] = make(map[string]any)
		}
		nextHosts[hostKey][manifest.ID][key] = checked[key]
		if a.cfg.FilePath != "" {
			if err := config.SaveAllPluginSettings(a.cfg.FilePath, a.cfg.PluginSettings, nextHosts); err != nil {
				return err
			}
		}
		a.cfg.HostPluginSettings = nextHosts
		a.afterPluginSettingChanged(manifest)
		return nil
	}

	all := make(map[string]map[string]any, len(a.cfg.PluginSettings)+1)
	for id, values := range a.cfg.PluginSettings {
		all[id] = values
	}
	values := make(map[string]any)
	for _, field := range manifest.Settings {
		v, ok := a.cfg.PluginSettings[manifest.ID][field.ID]
		if !ok {
			v = field.Default
		}
		if checked, e := field.Validate(v); e == nil {
			values[field.ID] = checked
		} else {
			values[field.ID] = field.Default
		}
	}
	values[key] = value
	// Validate and filter this plugin's fields, leaving other plugins intact.
	checked, err := manifest.ResolveSettings(values)
	if err != nil {
		return err
	}
	all[manifest.ID] = checked
	if a.cfg.FilePath != "" {
		if len(a.cfg.HostPluginSettings) > 0 {
			if err := config.SaveAllPluginSettings(a.cfg.FilePath, all, a.cfg.HostPluginSettings); err != nil {
				return err
			}
		} else if err := config.SavePluginSettings(a.cfg.FilePath, all); err != nil {
			return err
		}
	}
	a.cfg.PluginSettings = all
	a.afterPluginSettingChanged(manifest)
	return nil
}

func (a *App) resetPluginHostOverrides(manifest plugin.Manifest) error {
	hostKey := a.remoteHostSettingsKey()
	if hostKey == "" {
		return nil
	}
	nextHosts := cloneHostPluginSettings(a.cfg.HostPluginSettings)
	if byPlugin := nextHosts[hostKey]; byPlugin != nil {
		delete(byPlugin, manifest.ID)
		if len(byPlugin) == 0 {
			delete(nextHosts, hostKey)
		}
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveAllPluginSettings(a.cfg.FilePath, a.cfg.PluginSettings, nextHosts); err != nil {
			return err
		}
	}
	a.cfg.HostPluginSettings = nextHosts
	a.afterPluginSettingChanged(manifest)
	return nil
}

func (a *App) afterPluginSettingChanged(manifest plugin.Manifest) {
	if a.pluginSettingsVersion == nil {
		a.pluginSettingsVersion = make(map[string]uint64)
	}
	a.pluginSettingsVersion[manifest.ID]++
	if manifest.Allows(plugin.SystemMetrics) {
		a.clearHostMetricsCache()
	}
	a.refreshPluginStatusBarsFor(manifest.ID)
	if manifest.HasLanguageServers() {
		a.syncPluginLanguageServers()
	}
}

func cloneHostPluginSettings(src map[string]map[string]map[string]any) map[string]map[string]map[string]any {
	out := make(map[string]map[string]map[string]any, len(src))
	for host, byPlugin := range src {
		pMap := make(map[string]map[string]any, len(byPlugin))
		for pluginID, fields := range byPlugin {
			fMap := make(map[string]any, len(fields))
			for k, v := range fields {
				fMap[k] = v
			}
			pMap[pluginID] = fMap
		}
		out[host] = pMap
	}
	return out
}

// Poll only while this exact dialog is open. Configuration is captured once so
// changing settings elsewhere cannot mix requests from different test runs.
func (a *App) testPluginConfiguration(manifest plugin.Manifest) {
	a.testPluginConfigurationCommandWithScope(manifest, manifest.SettingsTestCommand, false)
}

func (a *App) testPluginConfigurationCommand(manifest plugin.Manifest, command string) {
	a.testPluginConfigurationCommandWithScope(manifest, command, false)
}

func (a *App) testPluginConfigurationCommandWithScope(manifest plugin.Manifest, command string, editGlobal bool) {
	hostKey := a.remoteHostSettingsKey()
	if hostKey == "" {
		editGlobal = true
	}
	title := "Connection Test"
	if command != manifest.SettingsTestCommand {
		for _, c := range manifest.Commands {
			if c.ID == command {
				title = c.Title
			}
		}
	}
	subtitle := ""
	if hostKey != "" {
		if editGlobal {
			subtitle = "Scope: Global defaults"
		} else {
			subtitle = "Scope: SSH " + hostKey
		}
	}
	ready := false
	for _, status := range a.pluginStatuses {
		if status.Entry.Manifest.ID == manifest.ID && (status.State == plugin.Ready || status.State == plugin.Busy) {
			ready = true
		}
	}
	if !ready {
		a.setModal(&modal{Title: manifest.Name + " · " + title, Subtitle: subtitle, Compact: true, AutoHeight: true,
			Body:  []string{"Enable the reviewed plugin before testing its connection."},
			Items: []item{{Label: "Back to Configure", Action: func() { a.configurePluginWithScope(manifest, editGlobal) }}}, Hint: "Enter returns · Esc closes"})
		return
	}
	values, err := manifest.ResolveSettings(a.pluginSettingsForScope(manifest.ID, editGlobal))
	if err != nil {
		a.notify(err.Error())
		return
	}
	ws := a.workspace()
	wsGen := a.workspaceGen
	wsCtx := a.workspaceContextForPlugin()
	m := &modal{Title: manifest.Name + " · " + title, Subtitle: subtitle, AutoHeight: true,
		Body: []string{"Testing saved configuration…", "No document content is sent."}, Hint: "Esc closes; the current request may finish in the background"}
	a.setModal(m)
	deadline := time.Now().Add(130 * time.Second)
	var poll func()
	finish := func(body string) {
		m.Body = strings.Split(body, "\n")
		m.BodyTop, m.Top = 0, 0
		m.Items = []item{{Label: "Test Again", Action: func() { a.testPluginConfigurationCommandWithScope(manifest, command, editGlobal) }},
			{Label: "Back to Configure", Action: func() { a.configurePluginWithScope(manifest, editGlobal) }}}
		m.Hint = "↑/↓ choose · Enter opens · Esc closes"
		a.filterModal()
		a.invalidate()
	}
	poll = func() {
		if a.modal != m {
			return
		}
		if a.workspaceGen != wsGen {
			finish(title + " cancelled\n\nWorkspace connection changed while testing. Choose Test Again to retry.")
			return
		}
		go func() {
			proxyURL := a.resolvePluginNetworkProxy(a.ctx, ws, manifest, values)
			result, err := a.plugins.Invoke(a.ctx, manifest.ID, plugin.Invocation{
				Command:      command,
				Settings:     values,
				Workspace:    wsCtx,
				NetworkProxy: proxyURL,
			})
			a.post(func() {
				if a.modal != m {
					return
				}
				if a.workspaceGen != wsGen {
					finish(title + " cancelled\n\nWorkspace connection changed while testing. Choose Test Again to retry.")
					return
				}
				if err != nil {
					finish(title + " failed\n\n" + err.Error())
					return
				}
				if result.Pending {
					if time.Now().After(deadline) {
						finish(title + " timed out. Check the service, then Test Again.")
						return
					}
					time.AfterFunc(250*time.Millisecond, func() { a.post(poll) })
					return
				}
				body := result.Body
				if body == "" {
					body = result.Message
				}
				if body == "" {
					body = "Connection test finished without details."
				}
				finish(body)
			})
		}()
	}
	poll()
}
