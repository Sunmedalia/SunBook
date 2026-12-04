package ui

import (
	"fmt"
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

func (a *App) configurePlugin(manifest plugin.Manifest) {
	values, err := manifest.ResolveSettings(a.cfg.PluginSettings[manifest.ID])
	if err != nil {
		// Permit repairing an invalid stored field without exposing its value.
		values, _ = manifest.ResolveSettings(nil)
		for _, field := range manifest.Settings {
			if v, ok := a.cfg.PluginSettings[manifest.ID][field.ID]; ok {
				if valid, e := field.Validate(v); e == nil {
					values[field.ID] = valid
				}
			}
		}
	}
	var items []item
	for _, field := range manifest.Settings {
		field := field
		curVal := values[field.ID]
		detail := fmt.Sprint(curVal)
		if field.Type == "boolean" {
			if b, ok := curVal.(bool); ok && b {
				detail = "On"
			} else {
				detail = "Off"
			}
			items = append(items, item{Label: field.Title, Detail: detail, Action: func() {
				next := true
				if b, ok := curVal.(bool); ok {
					next = !b
				}
				if err := a.savePluginSetting(manifest, field.ID, next); err != nil {
					a.notify("Could not save plugin settings: " + err.Error())
					return
				}
				a.configurePlugin(manifest)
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
				detail = "•••••• · configured"
			}
		} else if detail == "" {
			detail = "Not set"
		}
		items = append(items, item{Label: field.Title + "…", Detail: detail, Action: func() { a.editPluginSetting(manifest, field, curVal) }})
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
		items = append(items, item{Label: "Check Language Server…", Detail: "Verify binary path, runtime state and stderr", Action: func() { a.checkPluginLanguageServers(matchedEntry) }})
	}
	if manifest.SettingsTestCommand != "" {
		items = append(items, item{Label: "Test Connection…", Detail: "Check saved settings; sends no document", Action: func() { a.testPluginConfiguration(manifest) }})
	}
	for _, command := range manifest.Commands {
		if command.SettingsTest && command.ID != manifest.SettingsTestCommand {
			items = append(items, item{Label: command.Title + "…", Detail: "Send a fixed prompt; sends no document", Action: func() { a.testPluginConfigurationCommand(manifest, command.ID) }})
		}
	}
	hint := "Enter edits and saves · Esc closes · applies on next command"
	if manifest.HasLanguageServers() {
		hint = "Enter edits/toggles and saves · Esc closes · updates active LSP"
	}
	a.setModal(&modal{Title: manifest.Name + " · Configure", Compact: true, AutoHeight: true, Items: items,
		Hint: hint})
}

func (a *App) editPluginSetting(manifest plugin.Manifest, field plugin.Setting, current any) {
	initial := fmt.Sprint(current)
	placeholder := field.Description
	if field.Secret {
		initial = ""
		placeholder = "New API key (hidden); empty keeps current key"
	} else if placeholder == "" && field.Type == "integer" {
		placeholder = fmt.Sprintf("Integer (%d–%d)", field.Minimum, field.Maximum)
	}
	m := &modal{Title: manifest.Name + " · " + field.Title, Input: initial, Placeholder: placeholder,
		InputEnabled: true, Secret: field.Secret, Compact: true,
		Hint: "Enter saves · Esc cancels"}
	m.Accept = func(bool) {
		if field.Secret && m.Input == "" {
			a.configurePlugin(manifest)
			return
		}
		value, err := field.Parse(m.Input)
		if err != nil {
			m.Hint = err.Error()
			return
		}
		if err = a.savePluginSetting(manifest, field.ID, value); err != nil {
			m.Hint = "Could not save plugin settings"
			return
		}
		a.configurePlugin(manifest)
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
			if err := a.savePluginSetting(manifest, field.ID, ""); err != nil {
				m.Hint = "Could not clear saved key"
				return
			}
			a.configurePlugin(manifest)
		}
	}
	a.setModal(m)
}

func (a *App) savePluginSetting(manifest plugin.Manifest, key string, value any) error {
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
		if err := config.SavePluginSettings(a.cfg.FilePath, all); err != nil {
			return err
		}
	}
	a.cfg.PluginSettings = all
	if a.pluginSettingsVersion == nil {
		a.pluginSettingsVersion = make(map[string]uint64)
	}
	a.pluginSettingsVersion[manifest.ID]++
	a.refreshPluginStatusBarsFor(manifest.ID)
	if manifest.HasLanguageServers() {
		a.syncPluginLanguageServers()
	}
	return nil
}

// Poll only while this exact dialog is open. Configuration is captured once so
// changing settings elsewhere cannot mix requests from different test runs.
func (a *App) testPluginConfiguration(manifest plugin.Manifest) {
	a.testPluginConfigurationCommand(manifest, manifest.SettingsTestCommand)
}

func (a *App) testPluginConfigurationCommand(manifest plugin.Manifest, command string) {
	title := "Connection Test"
	if command != manifest.SettingsTestCommand {
		for _, c := range manifest.Commands {
			if c.ID == command {
				title = c.Title
			}
		}
	}
	ready := false
	for _, status := range a.pluginStatuses {
		if status.Entry.Manifest.ID == manifest.ID && (status.State == plugin.Ready || status.State == plugin.Busy) {
			ready = true
		}
	}
	if !ready {
		a.setModal(&modal{Title: manifest.Name + " · " + title, Compact: true, AutoHeight: true,
			Body:  []string{"Enable the reviewed plugin before testing its connection."},
			Items: []item{{Label: "Back to Configure", Action: func() { a.configurePlugin(manifest) }}}, Hint: "Enter returns · Esc closes"})
		return
	}
	values, err := manifest.ResolveSettings(a.cfg.PluginSettings[manifest.ID])
	if err != nil {
		a.notify(err.Error())
		return
	}
	m := &modal{Title: manifest.Name + " · " + title, AutoHeight: true,
		Body: []string{"Testing saved configuration…", "No document content is sent."}, Hint: "Esc closes; the current request may finish in the background"}
	a.setModal(m)
	deadline := time.Now().Add(130 * time.Second)
	var poll func()
	finish := func(body string) {
		m.Body = strings.Split(body, "\n")
		m.BodyTop, m.Top = 0, 0
		m.Items = []item{{Label: "Test Again", Action: func() { a.testPluginConfigurationCommand(manifest, command) }},
			{Label: "Back to Configure", Action: func() { a.configurePlugin(manifest) }}}
		m.Hint = "↑/↓ choose · Enter opens · Esc closes"
		a.filterModal()
		a.invalidate()
	}
	poll = func() {
		if a.modal != m {
			return
		}
		go func() {
			result, err := a.plugins.Invoke(a.ctx, manifest.ID, plugin.Invocation{Command: command, Settings: values})
			a.post(func() {
				if a.modal != m {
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
