package ui

import (
	"context"
	"errors"
	"fmt"
	stdpath "path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/toolmgr"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

func (a *App) configureWorkspaceTools() {
	localCfg := a.cfg.ToolResolverConfig("", a.toolProbeDisabled)
	a.localToolResolver().Configure(localCfg)

	ws := a.workspace()
	hostKey := ws.Target().HostKey()
	if ws.Target().IsRemote {
		ws.ConfigureTools(a.cfg.ToolResolverConfig(hostKey, a.toolProbeDisabled), a.cfg.ToolsDir())
	} else {
		ws.ConfigureTools(localCfg, a.cfg.ToolsDir())
	}
}

func (a *App) localToolResolver() *toolpath.Resolver {
	if a.localTools == nil {
		if a.ws != nil && !a.ws.Target().IsRemote {
			if r := a.ws.ToolResolver(); r != nil {
				a.localTools = r
			}
		}
		if a.localTools == nil {
			a.localTools = toolpath.NewResolver(a.cfg.ToolResolverConfig("", a.toolProbeDisabled))
		}
	}
	return a.localTools
}

func (a *App) setToolProbeDisabled(disabled bool) {
	a.toolProbeDisabled = disabled
	a.configureWorkspaceTools()
}

func (a *App) currentToolExecOptions() workspace.ToolExecOptions {
	hostKey := a.workspace().Target().HostKey()
	return workspace.ToolExecOptions{
		Trusted:       !a.readOnly && a.isFolderTrusted(a.root),
		PythonPath:    a.cfg.PythonPath,
		ExtraPaths:    a.cfg.EffectiveExtraPathsForHost(hostKey),
		ToolOverrides: a.cfg.EffectiveToolsForHost(hostKey),
	}
}

func (a *App) retryMissingLanguageServers() {
	a.ensureLSPStateMaps()
	if len(a.serverMissing) == 0 {
		return
	}
	retried := make([]string, 0, len(a.serverMissing))
	for key := range a.serverMissing {
		retried = append(retried, key)
		delete(a.serverMissing, key)
		delete(a.serverErrors, key)
	}
	if a.readOnly {
		return
	}
	for _, d := range a.docs {
		if d == nil || d.Path == "" {
			continue
		}
		for _, rl := range a.resolveLanguages(d.Path) {
			if slices.Contains(retried, rl.ServerKey) {
				a.startLanguageServerForDoc(d, rl)
			}
		}
	}
	a.invalidate()
}

func (a *App) toolsSettingsSummary() string {
	hostKey := a.workspace().Target().HostKey()
	extraCount := len(a.cfg.EffectiveExtraPathsForHost(hostKey))
	recipes, _ := a.cfg.EffectiveToolRecipes()
	if extraCount > 0 {
		return fmt.Sprintf("%d extra path(s) · %d install recipe(s)", extraCount, len(recipes))
	}
	return fmt.Sprintf("%d install recipe(s) · probe: %s", len(recipes), a.cfg.EffectiveToolProbeShell())
}

type managedToolRow struct {
	Kind              string // "builtin-lsp" | "plugin-lsp" | "cli-tool" | "recipe"
	Title             string
	ServerKey         string // for built-in LSP ("go", "python", "typescript")
	ToolID            string // for CLI tool ("ruff", "rg", "git", "ssh")
	Command           string
	Disabled          bool
	AllowProjectLocal bool
	Fallbacks         []toolpath.Candidate
	Resolution        *toolpath.Resolution
	NotFound          *toolpath.NotFoundError
	LookupErr         error
	MatchingRecipes   []toolmgr.ToolInfo
}

func (a *App) openToolsManager() {
	ws := a.workspace()
	target := ws.Target()
	isRemote := target.IsRemote
	remotePOSIX := usesRemotePOSIXTarget(target)
	baseName := func(p string) string {
		if remotePOSIX {
			return stdpath.Base(p)
		}
		return filepath.Base(p)
	}
	authority := target.Authority()
	hostKey := target.HostKey()
	title := "Tools & Language Servers"
	if isRemote {
		title += " · SSH " + authority
	}

	dlg := &modal{
		Title: title,
		Body:  []string{"Inspecting language servers, CLI tools, and managed install catalog…"},
		Hint:  "Esc closes",
	}
	a.setModal(dlg)

	cfgSnapshot := a.cfg
	root := a.root
	execOpts := a.currentToolExecOptions()
	pluginEntries := a.activePluginLanguageServers()
	localResolver := a.localToolResolver()
	wsGen := a.workspaceGen

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()

		activeRecipes, _ := cfgSnapshot.EffectiveToolRecipes()
		managedInfos, managedErr := ws.ListManagedTools(ctx, activeRecipes)
		infoByID := make(map[string]toolmgr.ToolInfo, len(managedInfos))
		for _, info := range managedInfos {
			infoByID[info.Recipe.ID] = info
		}
		recipesFor := func(serverKey string, cmds ...string) []toolmgr.ToolInfo {
			var matched []toolmgr.ToolInfo
			seen := map[string]bool{}
			for _, info := range managedInfos {
				if info.Recipe.Disabled || seen[info.Recipe.ID] {
					continue
				}
				hit := serverKey != "" && info.Recipe.ServerKey == serverKey
				if !hit {
					for _, cmd := range cmds {
						base := baseName(strings.TrimSpace(cmd))
						if base != "" && slices.Contains(info.Recipe.Binaries, base) {
							hit = true
							break
						}
					}
				}
				if hit {
					seen[info.Recipe.ID] = true
					matched = append(matched, info)
				}
			}
			return matched
		}

		resolve := func(req toolpath.ResolveRequest) (*toolpath.Resolution, *toolpath.NotFoundError, error) {
			res, err := ws.ResolveTool(ctx, req)
			if err == nil {
				return &res, nil, nil
			}
			var nf *toolpath.NotFoundError
			if errors.As(err, &nf) {
				return nil, nf, nil
			}
			return nil, nil, err
		}

		var rows []managedToolRow

		// 1. Built-in and configured Multi-LSP servers.
		serverOrder := []string{"go", "python", "typescript"}
		seenServers := map[string]bool{"go": true, "python": true, "typescript": true}
		var extraServerKeys []string
		for key := range cfgSnapshot.Servers {
			if !seenServers[key] {
				seenServers[key] = true
				extraServerKeys = append(extraServerKeys, key)
			}
		}
		if hostKey != "" {
			if hc, ok := cfgSnapshot.SSH.Hosts[hostKey]; ok {
				for key := range hc.Servers {
					if !seenServers[key] {
						seenServers[key] = true
						extraServerKeys = append(extraServerKeys, key)
					}
				}
			}
		}
		slices.Sort(extraServerKeys)
		serverOrder = append(serverOrder, extraServerKeys...)
		for _, key := range serverOrder {
			srv := cfgSnapshot.EffectiveServerForHost(hostKey, key)
			primary, fallbacks := srv.ToCandidates()
			cmdNames := []string{primary.Command}
			for _, fb := range fallbacks {
				cmdNames = append(cmdNames, fb.Command)
			}
			row := managedToolRow{
				Kind:              "builtin-lsp",
				Title:             fmt.Sprintf("LSP: %s (%s)", key, primary.Command),
				ServerKey:         key,
				Command:           primary.Command,
				Disabled:          srv.Disabled || strings.TrimSpace(primary.Command) == "",
				AllowProjectLocal: true,
				Fallbacks:         fallbacks,
				MatchingRecipes:   recipesFor(key, cmdNames...),
			}
			if !row.Disabled {
				row.Resolution, row.NotFound, row.LookupErr = resolve(toolpath.ResolveRequest{
					Primary:           primary,
					Fallbacks:         fallbacks,
					WorkspaceRoot:     root,
					Trusted:           execOpts.Trusted,
					AllowProjectLocal: true,
					PythonPath:        execOpts.PythonPath,
					ExtraPaths:        execOpts.ExtraPaths,
					ToolOverrides:     execOpts.ToolOverrides,
				})
			}
			rows = append(rows, row)
		}

		// 2. Active plugin-contributed LSP servers.
		for _, pe := range pluginEntries {
			if pe.ResolveErr != nil || strings.TrimSpace(pe.Server.Command) == "" {
				continue
			}
			row := managedToolRow{
				Kind:              "plugin-lsp",
				Title:             fmt.Sprintf("Plugin LSP: %s (%s)", pe.PluginName, baseName(pe.Server.Command)),
				ServerKey:         pe.ServerKey,
				Command:           pe.Server.Command,
				AllowProjectLocal: true,
				MatchingRecipes:   recipesFor("", pe.Server.Command),
			}
			row.Resolution, row.NotFound, row.LookupErr = resolve(toolpath.ResolveRequest{
				Primary:           toolpath.Candidate{Command: pe.Server.Command, Args: pe.Server.Args},
				WorkspaceRoot:     root,
				Trusted:           execOpts.Trusted,
				AllowProjectLocal: true,
				PythonPath:        execOpts.PythonPath,
				ExtraPaths:        execOpts.ExtraPaths,
				ToolOverrides:     execOpts.ToolOverrides,
			})
			rows = append(rows, row)
		}

		// 3. Core CLI tools and configured external formatters.
		seenToolCmds := map[string]bool{}
		for _, spec := range []struct {
			id           string
			title        string
			cmd          string
			projectLocal bool
		}{
			{"ruff", "Formatter: ruff", "ruff", true},
			{"rg", "Search: ripgrep (rg)", "rg", false},
			{"git", "VCS: git", "git", false},
			{"ssh", "Remote: ssh", cfgSnapshot.SSH.Binary, false},
		} {
			if strings.TrimSpace(spec.cmd) == "" {
				continue
			}
			seenToolCmds[strings.TrimSpace(spec.cmd)] = true
			row := managedToolRow{
				Kind:              "cli-tool",
				Title:             spec.title,
				ToolID:            spec.id,
				Command:           spec.cmd,
				AllowProjectLocal: spec.projectLocal,
				MatchingRecipes:   recipesFor("", spec.cmd),
			}
			if spec.id == "ssh" && isRemote {
				res, err := localResolver.Resolve(toolpath.ResolveRequest{
					ToolID:            spec.id,
					Primary:           toolpath.Candidate{Command: spec.cmd},
					AllowProjectLocal: false,
					ExtraPaths:        cfgSnapshot.ExtraPaths,
					ToolOverrides:     cfgSnapshot.Tools,
				})
				if err == nil {
					row.Resolution = &res
				} else {
					var nf *toolpath.NotFoundError
					if errors.As(err, &nf) {
						row.NotFound = nf
					} else {
						row.LookupErr = err
					}
				}
			} else {
				wsRoot := ""
				if spec.projectLocal {
					wsRoot = root
				}
				row.Resolution, row.NotFound, row.LookupErr = resolve(toolpath.ResolveRequest{
					ToolID:            spec.id,
					Primary:           toolpath.Candidate{Command: spec.cmd},
					WorkspaceRoot:     wsRoot,
					Trusted:           execOpts.Trusted,
					AllowProjectLocal: spec.projectLocal,
					PythonPath:        execOpts.PythonPath,
					ExtraPaths:        execOpts.ExtraPaths,
					ToolOverrides:     execOpts.ToolOverrides,
				})
			}
			rows = append(rows, row)
		}
		var extraFormatterKeys []string
		for key := range cfgSnapshot.Formatters {
			extraFormatterKeys = append(extraFormatterKeys, key)
		}
		slices.Sort(extraFormatterKeys)
		for _, key := range extraFormatterKeys {
			fc := cfgSnapshot.Formatters[key]
			cmdName := strings.TrimSpace(fc.Command)
			if cmdName == "" || seenToolCmds[cmdName] {
				continue
			}
			seenToolCmds[cmdName] = true
			title := fmt.Sprintf("Formatter: %s", key)
			if filepath.Base(cmdName) != key {
				title = fmt.Sprintf("Formatter: %s (%s)", key, filepath.Base(cmdName))
			}
			row := managedToolRow{
				Kind:              "cli-tool",
				Title:             title,
				ToolID:            cmdName,
				Command:           cmdName,
				AllowProjectLocal: true,
				MatchingRecipes:   recipesFor("", cmdName),
			}
			row.Resolution, row.NotFound, row.LookupErr = resolve(toolpath.ResolveRequest{
				ToolID:            cmdName,
				Primary:           toolpath.Candidate{Command: cmdName},
				WorkspaceRoot:     root,
				Trusted:           execOpts.Trusted,
				AllowProjectLocal: true,
				PythonPath:        execOpts.PythonPath,
				ExtraPaths:        execOpts.ExtraPaths,
				ToolOverrides:     execOpts.ToolOverrides,
			})
			rows = append(rows, row)
		}

		// 4. Extra custom/catalog recipes not already represented above.
		covered := map[string]bool{}
		for _, r := range rows {
			for _, m := range r.MatchingRecipes {
				covered[m.Recipe.ID] = true
			}
		}
		for _, info := range managedInfos {
			if covered[info.Recipe.ID] || info.Recipe.Disabled || len(info.Recipe.Binaries) == 0 {
				continue
			}
			bin := info.Recipe.Binaries[0]
			row := managedToolRow{
				Kind:              "recipe",
				Title:             fmt.Sprintf("Catalog: %s (%s)", info.Recipe.Name, bin),
				Command:           bin,
				AllowProjectLocal: info.Recipe.Category == "lsp" || info.Recipe.Category == "formatter",
				MatchingRecipes:   []toolmgr.ToolInfo{info},
			}
			wsRoot := ""
			if row.AllowProjectLocal {
				wsRoot = root
			}
			row.Resolution, row.NotFound, row.LookupErr = resolve(toolpath.ResolveRequest{
				Primary:           toolpath.Candidate{Command: bin},
				WorkspaceRoot:     wsRoot,
				Trusted:           execOpts.Trusted,
				AllowProjectLocal: row.AllowProjectLocal,
				PythonPath:        execOpts.PythonPath,
				ExtraPaths:        execOpts.ExtraPaths,
				ToolOverrides:     execOpts.ToolOverrides,
			})
			rows = append(rows, row)
		}

		_ = infoByID
		a.post(func() {
			if a.modal != dlg || a.workspaceGen != wsGen {
				return
			}
			var items []item
			extraCount := len(a.cfg.EffectiveExtraPathsForHost(hostKey))
			extraDetail := "none configured"
			if extraCount > 0 {
				extraDetail = fmt.Sprintf("%d dir(s)", extraCount)
			}
			items = append(items,
				item{
					Label:  "Configure Extra PATH Directories…",
					Detail: extraDetail,
					Action: a.manageExtraPaths,
				},
				item{
					Label:  "Configure Install Catalog & Probe Options…",
					Detail: fmt.Sprintf("%d recipe(s) · probe: %s", len(activeRecipes), a.cfg.EffectiveToolProbeShell()),
					Action: a.openToolCatalogOptions,
				},
				item{
					Label:  "Refresh Environment & Retry Missing Tools",
					Detail: "Re-scan shell/toolchain paths",
					Action: a.refreshToolEnvironment,
				},
			)

			for _, row := range rows {
				r := row
				label, detail := formatManagedToolRow(r, managedErr)
				items = append(items, item{
					Label:  label,
					Detail: detail,
					Action: func() { a.openToolActionMenu(r) },
				})
			}

			body := []string{
				"Resolution order: Explicit → Trusted Project (.venv / node_modules) → extraPaths → $PATH → Managed → Probed Toolchains",
			}
			if isRemote && errors.Is(managedErr, workspace.ErrUnsupported) {
				body = append(body, "Note: remote sunbook-server does not support managed installs yet; upgrade remote server or configure paths.")
			}

			dlg.Body = body
			dlg.Items = items
			dlg.Top = 0
			dlg.Selected = 0
			dlg.Hint = "↑/↓ choose · Enter manages · Esc closes"
			a.filterModal()
			a.invalidate()
		})
	}()
}

func formatManagedToolRow(row managedToolRow, managedErr error) (string, string) {
	if row.Disabled {
		return "○ " + row.Title, "disabled"
	}
	if row.Resolution != nil {
		res := row.Resolution
		detail := res.Tag()
		if res.UsedFallback {
			detail = fmt.Sprintf("fallback %s · %s", res.Command, detail)
		}
		return "✓ " + row.Title, detail
	}
	if row.LookupErr != nil {
		return "! " + row.Title, row.LookupErr.Error()
	}
	if managedErr == nil && len(row.MatchingRecipes) > 0 {
		for _, info := range row.MatchingRecipes {
			if info.AvailableStrategy != "" {
				return "✗ " + row.Title, "missing · installable (" + string(info.AvailableStrategy) + ")"
			}
		}
		return "✗ " + row.Title, "missing · " + row.MatchingRecipes[0].UnavailableReason
	}
	return "✗ " + row.Title, "missing"
}

func (a *App) openToolActionMenu(row managedToolRow) {
	ws := a.workspace()
	isRemote := ws.Target().IsRemote
	hostKey := ws.Target().HostKey()

	var body []string
	if row.Disabled {
		body = append(body, "Status: disabled in configuration")
	} else if row.Resolution != nil {
		body = append(body, "Status: found "+row.Resolution.Tag())
		body = append(body, "Path:   "+row.Resolution.Path)
		if row.Resolution.UsedFallback {
			body = append(body, "Fallback binary: "+row.Resolution.Command)
		}
	} else if row.NotFound != nil {
		body = append(body, "Status: not found ("+row.NotFound.Error()+")")
	} else if row.LookupErr != nil {
		body = append(body, "Status: error ("+row.LookupErr.Error()+")")
	}

	var items []item

	// 1. Install / Reinstall / Uninstall actions for matching managed recipes.
	for _, info := range row.MatchingRecipes {
		inf := info
		if inf.Installed {
			detail := string(inf.Meta.Strategy)
			if inf.Meta.Version != "" {
				detail += " · " + inf.Meta.Version
			}
			items = append(items, item{
				Label:  "Reinstall " + inf.Recipe.Name + " (Managed)",
				Detail: detail,
				Action: func() { a.startManagedToolInstall(inf.Recipe, row.ServerKey) },
			})
			items = append(items, item{
				Label:  "Uninstall " + inf.Recipe.Name + " (Managed)",
				Detail: "Remove from SunBook managed tools",
				Action: func() { a.runManagedToolUninstall(inf.Recipe, row.ServerKey) },
			})
		} else if inf.AvailableStrategy != "" {
			items = append(items, item{
				Label:  "Install " + inf.Recipe.Name + " to SunBook Managed Tools",
				Detail: "via " + string(inf.AvailableStrategy) + " (isolated; does not touch system PATH)",
				Action: func() { a.startManagedToolInstall(inf.Recipe, row.ServerKey) },
			})
		} else {
			items = append(items, item{
				Label:  "Install " + inf.Recipe.Name + " (Unavailable)",
				Detail: inf.UnavailableReason,
				Action: func() { a.notify("Cannot install " + inf.Recipe.ID + ": " + inf.UnavailableReason) },
			})
		}
	}

	// 2. Custom binary path override (built-in LSP or CLI tool).
	if row.Kind == "builtin-lsp" {
		scope := "local config.json"
		if isRemote {
			scope = "SSH host " + hostKey
		}
		items = append(items, item{
			Label:  "Set Custom Command / Path…",
			Detail: "Saves to " + scope,
			Action: func() { a.promptCustomServerCommand(row.ServerKey, row.Command) },
		})
		toggleLabel := "Disable Language Server"
		if row.Disabled {
			toggleLabel = "Re-enable Language Server"
		}
		items = append(items, item{
			Label:  toggleLabel,
			Detail: "Toggle servers." + row.ServerKey + ".disabled",
			Action: func() { a.toggleServerDisabled(row.ServerKey, !row.Disabled) },
		})
	} else if row.Kind == "cli-tool" && row.ToolID != "" {
		scope := "local config.json"
		if isRemote && row.ToolID != "ssh" {
			scope = "SSH host " + hostKey
		}
		items = append(items, item{
			Label:  "Set Custom Binary Path…",
			Detail: "Saves tools." + row.ToolID + " to " + scope,
			Action: func() { a.promptCustomToolPath(row.ToolID, row.Command) },
		})
	}

	// 3. Resolution trace inspection.
	items = append(items, item{
		Label:  "Inspect Resolution Trace",
		Detail: "Show all searched tiers and candidates",
		Action: func() { a.showToolResolutionTrace(row) },
	})

	items = append(items, item{
		Label:  "Back to Tools & Language Servers",
		Action: a.openToolsManager,
	})

	a.setModal(&modal{
		Title:      row.Title,
		AutoHeight: true,
		Body:       body,
		Items:      items,
		Hint:       "↑/↓ choose · Enter runs · Esc closes",
	})
}

func (a *App) showToolResolutionTrace(row managedToolRow) {
	var b strings.Builder
	fmt.Fprintf(&b, "Tool: %s\n", row.Title)
	if row.Resolution != nil {
		fmt.Fprintf(&b, "Resolved: %s %s\n", row.Resolution.Path, row.Resolution.Tag())
		if row.Resolution.UsedFallback {
			fmt.Fprintf(&b, "Matched Fallback: %s\n", row.Resolution.Command)
		}
		if row.Resolution.EnvPATH != "" {
			var parts []string
			if a.usesRemotePOSIXPaths() {
				parts = strings.Split(row.Resolution.EnvPATH, ":")
			} else {
				parts = filepath.SplitList(row.Resolution.EnvPATH)
			}
			preview := parts
			if len(preview) > 8 {
				preview = append(preview[:8], fmt.Sprintf("… (+%d more)", len(parts)-8))
			}
			fmt.Fprintf(&b, "Child PATH head:\n  %s\n", strings.Join(preview, "\n  "))
		}
		if len(row.Resolution.Attempts) > 0 {
			b.WriteString("\nResolution trace:\n")
			for _, att := range row.Resolution.Attempts {
				mark := "✗"
				if att.Found {
					mark = "✓"
				}
				fmt.Fprintf(&b, "  %s [%s] %s (%s)\n", mark, att.Tier, att.Command, att.Detail)
			}
		}
	} else if row.NotFound != nil {
		fmt.Fprintf(&b, "Status: MISSING\nError:  %s\n", row.NotFound.Error())
		if len(row.NotFound.Attempts) > 0 {
			b.WriteString("\nSearched tiers:\n")
			for _, att := range row.NotFound.Attempts {
				fmt.Fprintf(&b, "  ✗ [%s] %s (%s)\n", att.Tier, att.Command, att.Detail)
			}
		}
	} else if row.LookupErr != nil {
		fmt.Fprintf(&b, "Error: %v\n", row.LookupErr)
	}
	a.showText(row.Title+" · Resolution Trace", strings.TrimRight(b.String(), "\n"))
}

func (a *App) startManagedToolInstall(recipe toolmgr.Recipe, serverKey string) {
	ws := a.workspace()
	recipes, err := a.cfg.EffectiveToolRecipes()
	if err != nil {
		a.showError(err)
		return
	}
	useGHProxy := a.cfg.EffectiveToolsUseGHProxy()
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Minute)

	lines := []string{
		fmt.Sprintf("Installing %s (%s)…", recipe.Name, strings.Join(recipe.Binaries, ", ")),
	}
	dlg := &modal{
		Title:      "Install Tool · " + recipe.Name,
		AutoHeight: true,
		Body:       append([]string(nil), lines...),
		Hint:       "Esc cancels",
		Cancel:     cancel,
	}
	a.setModal(dlg)
	wsGen := a.workspaceGen

	go func() {
		defer cancel()
		meta, installErr := ws.InstallManagedTool(ctx, recipe.ID, recipes, useGHProxy, func(ev toolmgr.ProgressEvent) {
			a.post(func() {
				if a.modal != dlg {
					return
				}
				if strings.TrimSpace(ev.Message) != "" {
					dlg.Body = append(dlg.Body, "• "+ev.Message)
					if len(dlg.Body) > 16 {
						dlg.Body = dlg.Body[len(dlg.Body)-16:]
					}
					a.invalidate()
				}
			})
		})
		a.post(func() {
			if a.workspaceGen != wsGen {
				return
			}
			if installErr != nil {
				if a.modal == dlg {
					dlg.Cancel = nil
					dlg.Body = append(dlg.Body, "", "Failed: "+installErr.Error())
					dlg.Items = []item{
						{Label: "Retry Install", Action: func() { a.startManagedToolInstall(recipe, serverKey) }},
						{Label: "Back to Tools & Language Servers", Action: a.openToolsManager},
					}
					dlg.Hint = "↑/↓ choose · Enter runs · Esc closes"
					a.invalidate()
				}
				a.notify("Tool install failed (" + recipe.ID + "): " + installErr.Error())
				return
			}
			// Clear cached missing-server errors and restart affected LSP automatically.
			if serverKey != "" {
				a.stopLanguageServer(serverKey)
			}
			a.retryMissingLanguageServers()
			if !a.readOnly && serverKey != "" {
				for _, d := range a.docs {
					if d != nil && d.Path != "" {
						if rl, ok := a.resolveLanguage(d.Path); ok && rl.ServerKey == serverKey {
							a.startLanguage(d)
						}
					}
				}
			}
			summary := fmt.Sprintf("Installed %s via %s", meta.Name, meta.Strategy)
			if meta.Version != "" {
				summary += " (" + meta.Version + ")"
			}
			if a.modal == dlg {
				dlg.Cancel = nil
				dlg.Body = append(dlg.Body, "", "✓ "+summary)
				dlg.Items = []item{
					{Label: "Back to Tools & Language Servers", Action: a.openToolsManager},
				}
				dlg.Hint = "Enter returns · Esc closes"
				a.invalidate()
			}
			a.notify(summary)
		})
	}()
}

func (a *App) runManagedToolUninstall(recipe toolmgr.Recipe, serverKey string) {
	ws := a.workspace()
	a.notify("Removing managed " + recipe.ID + "…")
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()
		err := ws.UninstallManagedTool(ctx, recipe.ID)
		a.post(func() {
			if err != nil {
				a.showError(err)
				return
			}
			if serverKey != "" {
				a.stopLanguageServer(serverKey)
			}
			a.notify("Uninstalled managed " + recipe.Name)
			a.openToolsManager()
		})
	}()
}

func (a *App) promptCustomServerCommand(serverKey, current string) {
	a.prompt("Custom Command for "+serverKey+" LSP (supports ~/path)", current, func(val string) {
		val = strings.TrimSpace(val)
		if val == "" {
			return
		}
		hostKey := a.workspace().Target().HostKey()
		if a.isRemote() && hostKey != "" {
			if a.cfg.SSH.Hosts == nil {
				a.cfg.SSH.Hosts = map[string]config.SSHHostConfig{}
			}
			hc := a.cfg.SSH.Hosts[hostKey]
			if hc.Servers == nil {
				hc.Servers = map[string]config.ServerOverride{}
			}
			ov := hc.Servers[serverKey]
			ov.Command = val
			ov.Disabled = config.BoolPtr(false)
			ov.Fallbacks = nil
			hc.Servers[serverKey] = ov
			a.cfg.SSH.Hosts[hostKey] = hc
			if a.cfg.FilePath != "" {
				if err := config.SaveSSHConfig(a.cfg.FilePath, a.cfg.SSH); err != nil {
					a.showError(err)
					return
				}
				a.notifyConfigChanged()
			}
		} else {
			if a.cfg.Servers == nil {
				a.cfg.Servers = map[string]config.Server{}
			}
			srv := a.cfg.Servers[serverKey]
			srv.Command = val
			srv.Disabled = false
			srv.Fallbacks = nil
			a.cfg.Servers[serverKey] = srv
			if a.cfg.FilePath != "" {
				if err := config.SaveServers(a.cfg.FilePath, a.cfg.Servers); err != nil {
					a.showError(err)
					return
				}
				a.notifyConfigChanged()
			}
		}
		a.stopLanguageServer(serverKey)
		if !a.readOnly {
			for _, d := range a.docs {
				if d != nil && d.Path != "" {
					if rl, ok := a.resolveLanguage(d.Path); ok && rl.ServerKey == serverKey {
						a.startLanguage(d)
					}
				}
			}
		}
		a.notify("Updated " + serverKey + " LSP command to " + val)
	})
}

func (a *App) toggleServerDisabled(serverKey string, disabled bool) {
	hostKey := a.workspace().Target().HostKey()
	if a.isRemote() && hostKey != "" {
		if a.cfg.SSH.Hosts == nil {
			a.cfg.SSH.Hosts = map[string]config.SSHHostConfig{}
		}
		hc := a.cfg.SSH.Hosts[hostKey]
		if hc.Servers == nil {
			hc.Servers = map[string]config.ServerOverride{}
		}
		ov := hc.Servers[serverKey]
		ov.Disabled = config.BoolPtr(disabled)
		hc.Servers[serverKey] = ov
		a.cfg.SSH.Hosts[hostKey] = hc
		if a.cfg.FilePath != "" {
			if err := config.SaveSSHConfig(a.cfg.FilePath, a.cfg.SSH); err != nil {
				a.showError(err)
				return
			}
			a.notifyConfigChanged()
		}
	} else {
		if a.cfg.Servers == nil {
			a.cfg.Servers = map[string]config.Server{}
		}
		srv := a.cfg.Servers[serverKey]
		srv.Disabled = disabled
		a.cfg.Servers[serverKey] = srv
		if a.cfg.FilePath != "" {
			if err := config.SaveServers(a.cfg.FilePath, a.cfg.Servers); err != nil {
				a.showError(err)
				return
			}
			a.notifyConfigChanged()
		}
	}
	a.stopLanguageServer(serverKey)
	if disabled {
		a.notify("Disabled " + serverKey + " language server")
	} else {
		if !a.readOnly {
			for _, d := range a.docs {
				if d != nil && d.Path != "" {
					if rl, ok := a.resolveLanguage(d.Path); ok && rl.ServerKey == serverKey {
						a.startLanguage(d)
					}
				}
			}
		}
		a.notify("Re-enabled " + serverKey + " language server")
	}
}

func (a *App) promptCustomToolPath(toolID, current string) {
	a.prompt("Custom Path for "+toolID+" (supports ~/path)", current, func(val string) {
		val = strings.TrimSpace(val)
		hostKey := a.workspace().Target().HostKey()
		isRemoteTool := a.isRemote() && hostKey != "" && toolID != "ssh"
		var validateErr error
		if isRemoteTool && a.usesRemotePOSIXPaths() {
			validateErr = config.ValidateRemoteToolOverridePath(toolID, val)
		} else {
			validateErr = config.ValidateToolOverridePath(toolID, val)
		}
		if validateErr != nil {
			a.showError(validateErr)
			return
		}
		if isRemoteTool {
			if a.cfg.SSH.Hosts == nil {
				a.cfg.SSH.Hosts = map[string]config.SSHHostConfig{}
			}
			hc := a.cfg.SSH.Hosts[hostKey]
			if hc.Tools == nil {
				hc.Tools = map[string]string{}
			}
			if val == "" {
				delete(hc.Tools, toolID)
			} else {
				hc.Tools[toolID] = val
			}
			a.cfg.SSH.Hosts[hostKey] = hc
			if a.cfg.FilePath != "" {
				if err := config.SaveSSHConfig(a.cfg.FilePath, a.cfg.SSH); err != nil {
					a.showError(err)
					return
				}
				a.notifyConfigChanged()
			}
		} else {
			if a.cfg.Tools == nil {
				a.cfg.Tools = map[string]string{}
			}
			if val == "" {
				delete(a.cfg.Tools, toolID)
			} else {
				a.cfg.Tools[toolID] = val
			}
			if a.cfg.FilePath != "" {
				if err := config.SaveTools(a.cfg.FilePath, a.cfg.Tools); err != nil {
					a.showError(err)
					return
				}
				a.notifyConfigChanged()
			}
		}
		a.configureWorkspaceTools()
		a.notify("Updated tools." + toolID)
	})
}

func (a *App) manageExtraPaths() {
	isRemote := a.isRemote()
	target := a.workspace().Target()
	hostKey := target.HostKey()

	var current []string
	title := "Extra PATH Directories (Local)"
	if isRemote && hostKey != "" {
		title = "Extra PATH Directories (SSH " + hostKey + ")"
		current = append([]string(nil), a.cfg.SSH.Hosts[hostKey].ExtraPaths...)
	} else {
		current = append([]string(nil), a.cfg.ExtraPaths...)
	}

	saveList := func(updated []string) {
		if isRemote && hostKey != "" {
			if a.cfg.SSH.Hosts == nil {
				a.cfg.SSH.Hosts = map[string]config.SSHHostConfig{}
			}
			hc := a.cfg.SSH.Hosts[hostKey]
			hc.ExtraPaths = updated
			a.cfg.SSH.Hosts[hostKey] = hc
			if a.cfg.FilePath != "" {
				if err := config.SaveSSHConfig(a.cfg.FilePath, a.cfg.SSH); err != nil {
					a.showError(err)
					return
				}
				a.notifyConfigChanged()
			}
		} else {
			a.cfg.ExtraPaths = updated
			if a.cfg.FilePath != "" {
				if err := config.SaveExtraPaths(a.cfg.FilePath, a.cfg.ExtraPaths); err != nil {
					a.showError(err)
					return
				}
				a.notifyConfigChanged()
			}
		}
		a.configureWorkspaceTools()
		a.retryMissingLanguageServers()
		a.manageExtraPaths()
	}

	items := []item{
		{
			Label:  "+ Add Directory…",
			Detail: "Supports ~/path (searched before system $PATH)",
			Action: func() {
				a.prompt("Add Extra PATH Directory", "", func(dir string) {
					dir = strings.TrimSpace(dir)
					if dir == "" {
						return
					}
					if slices.Contains(current, dir) {
						a.notify("Directory already in extraPaths")
						return
					}
					saveList(append(append([]string(nil), current...), dir))
				})
			},
		},
	}
	for i, dir := range current {
		idx, d := i, dir
		items = append(items, item{
			Label:  d,
			Detail: "Enter removes",
			Action: func() {
				next := make([]string, 0, len(current)-1)
				next = append(next, current[:idx]...)
				next = append(next, current[idx+1:]...)
				saveList(next)
			},
		})
	}
	items = append(items, item{
		Label:  "Back to Tools & Language Servers",
		Action: a.openToolsManager,
	})

	a.setModal(&modal{
		Title:      title,
		AutoHeight: true,
		Body:       []string{"Directories added here are searched for all LSPs, formatters, and CLI tools."},
		Items:      items,
		Hint:       "↑/↓ choose · Enter adds/removes · Esc closes",
	})
}

func (a *App) openToolCatalogOptions() {
	recipes, err := a.cfg.EffectiveAllToolRecipes()
	if err != nil {
		a.showError(err)
		return
	}

	builtinState := "Enabled"
	if a.cfg.ToolCatalogDisableBuiltin {
		builtinState = "Disabled (custom toolRecipes only)"
	}
	proxyState := "Off"
	if a.cfg.EffectiveToolsUseGHProxy() {
		proxyState = "On (gh-proxy.com)"
	}
	masonState := "On"
	if !a.cfg.EffectiveToolDetectMason() {
		masonState = "Off"
	}

	items := []item{
		{
			Label:  "Built-in Install Catalog",
			Detail: builtinState,
			Action: func() {
				a.cfg.ToolCatalogDisableBuiltin = !a.cfg.ToolCatalogDisableBuiltin
				if a.cfg.FilePath != "" {
					if err := config.SaveToolCatalogDisableBuiltin(a.cfg.FilePath, a.cfg.ToolCatalogDisableBuiltin); err != nil {
						a.showError(err)
						return
					}
					a.notifyConfigChanged()
				}
				a.openToolCatalogOptions()
			},
		},
		{
			Label:  "GitHub Proxy for Tool Downloads",
			Detail: proxyState,
			Action: func() {
				next := !a.cfg.EffectiveToolsUseGHProxy()
				a.cfg.ToolsUseGHProxy = config.BoolPtr(next)
				if a.cfg.FilePath != "" {
					if err := config.SaveToolsUseGHProxy(a.cfg.FilePath, next); err != nil {
						a.showError(err)
						return
					}
					a.notifyConfigChanged()
				}
				a.openToolCatalogOptions()
			},
		},
		{
			Label:  "Shell PATH Probe Mode",
			Detail: a.cfg.EffectiveToolProbeShell() + " (Enter cycles login → interactive → off)",
			Action: func() {
				next := toolpath.ShellProbeLogin
				switch a.cfg.EffectiveToolProbeShell() {
				case toolpath.ShellProbeLogin:
					next = toolpath.ShellProbeInteractive
				case toolpath.ShellProbeInteractive:
					next = toolpath.ShellProbeOff
				}
				a.cfg.ToolProbeShell = next
				if a.cfg.FilePath != "" {
					if err := config.SaveToolProbeShell(a.cfg.FilePath, next); err != nil {
						a.showError(err)
						return
					}
					a.notifyConfigChanged()
				}
				a.configureWorkspaceTools()
				a.openToolCatalogOptions()
			},
		},
		{
			Label:  "Auto-detect Neovim Mason Bin",
			Detail: masonState,
			Action: func() {
				next := !a.cfg.EffectiveToolDetectMason()
				a.cfg.ToolDetectMason = config.BoolPtr(next)
				if a.cfg.FilePath != "" {
					if err := config.SaveToolDetectMason(a.cfg.FilePath, next); err != nil {
						a.showError(err)
						return
					}
					a.notifyConfigChanged()
				}
				a.configureWorkspaceTools()
				a.openToolCatalogOptions()
			},
		},
	}

	for _, r := range recipes {
		rec := r
		mark := "✓"
		state := "enabled"
		if rec.Disabled {
			mark = "○"
			state = "disabled"
		}
		origin := "custom"
		if rec.Builtin {
			origin = "built-in"
		}
		items = append(items, item{
			Label:  fmt.Sprintf("%s Recipe: %s (%s)", mark, rec.ID, strings.Join(rec.Binaries, ", ")),
			Detail: origin + " · " + state + " · Enter toggles",
			Action: func() {
				if a.cfg.ToolRecipes == nil {
					a.cfg.ToolRecipes = map[string]toolmgr.RecipeConfig{}
				}
				entry := a.cfg.ToolRecipes[rec.ID]
				nextDisabled := !rec.Disabled
				entry.Disabled = config.BoolPtr(nextDisabled)
				a.cfg.ToolRecipes[rec.ID] = entry
				if a.cfg.FilePath != "" {
					if err := config.SaveToolRecipes(a.cfg.FilePath, a.cfg.ToolRecipes); err != nil {
						a.showError(err)
						return
					}
					a.notifyConfigChanged()
				}
				a.openToolCatalogOptions()
			},
		})
	}

	items = append(items, item{
		Label:  "Back to Tools & Language Servers",
		Action: a.openToolsManager,
	})

	a.setModal(&modal{
		Title:      "Install Catalog & Tool Probe Options",
		AutoHeight: true,
		Body:       []string{"Toggle catalog items here, or add custom/pinned recipes under \"toolRecipes\" in config.json."},
		Items:      items,
		Hint:       "↑/↓ choose · Enter toggles · Esc closes",
	})
}

func (a *App) refreshToolEnvironment() {
	ws := a.workspace()
	a.configureWorkspaceTools()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
		defer cancel()
		_ = ws.RefreshToolEnv(ctx)
		a.post(func() {
			a.retryMissingLanguageServers()
			a.notify("Refreshed tool search environment and retried missing language servers")
		})
	}()
}
