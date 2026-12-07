package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/plugin"
	"sunbook/internal/sysmetrics"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

type pluginCommandHit struct {
	rect
	PluginID  string
	CommandID string
	Title     string
}

func (a *App) localPluginInstallBase() string {
	if !a.isRemote() && a.root != "" {
		return a.root
	}
	if a.localRoot != "" {
		return a.localRoot
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		return wd
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	return "."
}

func (a *App) pluginDirectory() string {
	if a.cfg.FilePath != "" {
		return filepath.Join(filepath.Dir(a.cfg.FilePath), "plugins")
	}
	return filepath.Join(a.localPluginInstallBase(), ".sunbook-plugins")
}

const hostMetricsCacheTTL = 800 * time.Millisecond

func (a *App) clearHostMetricsCache() {
	a.hostMetricsMu.Lock()
	a.hostMetricsEpoch++
	a.hostMetricsCache = nil
	a.hostMetricsMu.Unlock()
}

func (a *App) bumpWorkspaceGeneration() {
	a.workspaceGen++
	a.clearHostMetricsCache()
	a.resetPluginStatusBars()
	a.onWorkspaceGenChangePluginPopover()
	a.clearInlineCompletion()
}

func (a *App) workspaceContextForPlugin() *plugin.WorkspaceContext {
	t := a.workspace().Target()
	if !t.IsRemote {
		return &plugin.WorkspaceContext{
			IsRemote:   false,
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Root:       a.root,
			Generation: a.workspaceGen,
		}
	}
	return &plugin.WorkspaceContext{
		IsRemote:   true,
		Host:       t.Authority(),
		OS:         t.OS,
		Arch:       t.Arch,
		Root:       a.root,
		Generation: a.workspaceGen,
	}
}

func (a *App) fetchHostMetricsForPlugin(ctx context.Context, ws workspace.Backend, wsGen uint64, manifest plugin.Manifest, values map[string]any, bypassCache bool) (*sysmetrics.Snapshot, string) {
	return a.fetchHostMetricsForPluginWithOptions(ctx, ws, wsGen, manifest, values, bypassCache, false)
}

func (a *App) fetchHostMetricsForPluginWithOptions(ctx context.Context, ws workspace.Backend, wsGen uint64, manifest plugin.Manifest, values map[string]any, bypassCache, includeLocal bool) (*sysmetrics.Snapshot, string) {
	if ws == nil || !manifest.Allows(plugin.SystemMetrics) {
		return nil, ""
	}
	// Preserve native local plugins' lightweight status-bar polling while
	// providing full host metrics (including sanitized top processes) for
	// Remote-SSH workspaces, Wasm plugins, and explicit detail/popover calls.
	if !ws.Target().IsRemote && !manifest.IsWasm() && !includeLocal {
		return nil, ""
	}
	var diskPaths []string
	if manifest.SystemMetrics != nil && manifest.SystemMetrics.DiskPathsSetting != "" {
		if raw, ok := values[manifest.SystemMetrics.DiskPathsSetting].(string); ok {
			diskPaths = sysmetrics.ParseDiskPathsCSV(raw)
		}
	}
	cacheKey := hostMetricsCacheKey{
		ws:        ws,
		wsGen:     wsGen,
		diskPaths: strings.Join(diskPaths, "\x00"),
	}
	a.hostMetricsMu.Lock()
	epoch := a.hostMetricsEpoch
	if !bypassCache {
		if entry, ok := a.hostMetricsCache[cacheKey]; ok && time.Since(entry.fetchedAt) < hostMetricsCacheTTL {
			a.hostMetricsMu.Unlock()
			if entry.err != nil {
				return nil, formatHostMetricsError(entry.err)
			}
			snapCopy := entry.snap
			return &snapCopy, ""
		}
	}
	a.hostMetricsSeq++
	reqSeq := a.hostMetricsSeq
	a.hostMetricsMu.Unlock()

	mctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	reqPaths := diskPaths
	var diskErrs []sysmetrics.DiskSnapshot
	if ws.Target().IsRemote && len(diskPaths) > 0 {
		reqPaths, diskErrs = sysmetrics.SanitizeDiskPathsPartial(diskPaths)
	}
	snap, err := ws.SystemMetrics(mctx, reqPaths)
	if ctx.Err() != nil {
		return nil, ctx.Err().Error()
	}
	if err == nil && len(diskErrs) > 0 {
		if len(reqPaths) == 0 {
			snap.Disks = append([]sysmetrics.DiskSnapshot(nil), diskErrs...)
		} else {
			snap.Disks = append(snap.Disks, diskErrs...)
		}
	}
	a.hostMetricsMu.Lock()
	if a.hostMetricsEpoch == epoch && ctx.Err() == nil {
		if a.hostMetricsCache == nil {
			a.hostMetricsCache = make(map[hostMetricsCacheKey]hostMetricsCacheEntry)
		}
		if prev, ok := a.hostMetricsCache[cacheKey]; !ok || reqSeq >= prev.seq {
			a.hostMetricsCache[cacheKey] = hostMetricsCacheEntry{
				snap:      snap,
				err:       err,
				fetchedAt: time.Now(),
				seq:       reqSeq,
			}
		}
	}
	a.hostMetricsMu.Unlock()
	if err != nil {
		return nil, formatHostMetricsError(err)
	}
	return &snap, ""
}

func formatHostMetricsError(err error) string {
	if errors.Is(err, workspace.ErrUnsupported) {
		return "Remote SunBook server does not support system metrics; update or restart the remote server."
	}
	return err.Error()
}

func (a *App) resolvePluginNetworkProxy(ctx context.Context, ws workspace.Backend, manifest plugin.Manifest, values map[string]any) string {
	if ws == nil || !ws.Target().IsRemote || !manifest.Allows(plugin.Network) {
		return ""
	}
	if !pluginOptedIntoSSHNetwork(values) {
		return ""
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	proxyURL, err := ws.RemoteProxyURL(pctx)
	if err != nil {
		return ""
	}
	return proxyURL
}

func pluginOptedIntoSSHNetwork(values map[string]any) bool {
	if values == nil {
		return false
	}
	raw, ok := values["use-ssh-network"]
	if !ok || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		return s == "yes" || s == "true" || s == "1" || s == "on"
	default:
		return false
	}
}
func (a *App) pluginPreferences() map[string]plugin.Preference {
	copy := make(map[string]plugin.Preference)
	for id, p := range a.cfg.Plugins {
		copy[id] = p
	}
	return copy
}
func (a *App) refreshPlugins() {
	if a.pluginRefreshing {
		a.pluginRefreshPending = true
		return
	}
	a.pluginRefreshing = true
	prefs := a.pluginPreferences()
	go func() {
		err := a.plugins.Refresh(prefs)
		a.postQuiet(func() {
			a.pluginRefreshing = false
			if err != nil {
				a.showError(err)
			}
			a.updatePluginCommands()
			if a.pluginRefreshPending {
				a.pluginRefreshPending = false
				a.refreshPlugins()
				return
			}
			if a.modal != nil && a.modal.Store != nil {
				a.refreshOpenPluginStore()
			}
			if a.pluginReviewAfterRefresh != "" {
				reviewID := a.pluginReviewAfterRefresh
				a.pluginReviewAfterRefresh = ""
				if a.modal == nil {
					for _, s := range a.pluginStatuses {
						if s.Entry.Manifest.ID == reviewID && (s.State == plugin.Disabled || s.State == plugin.Review) && s.Entry.Error == "" {
							a.reviewPlugin(s)
							break
						}
					}
				}
			}
		})
	}()
}
func (a *App) updatePluginCommands() {
	snapshot := a.plugins.Snapshot()
	if reflect.DeepEqual(snapshot, a.pluginStatuses) {
		if a.pluginSelectID != "" {
			for i, status := range snapshot {
				if status.Entry.Manifest.ID == a.pluginSelectID {
					if q := strings.TrimSpace(a.pluginFilter); q != "" && !pluginStatusMatches(status, q) {
						a.setPluginFilter("")
						a.invalidate()
					}
					if a.pluginSelected != i {
						a.pluginSelected = i
						a.invalidate()
					}
					a.pluginSelectID = ""
					break
				}
			}
		}
		return
	}
	explicitSelect := a.pluginSelectID != ""
	selectedID := a.pluginSelectID
	if selectedID == "" && a.pluginSelected >= 0 && a.pluginSelected < len(a.pluginStatuses) {
		selectedID = a.pluginStatuses[a.pluginSelected].Entry.Manifest.ID
	}
	a.pluginStatuses = snapshot
	for i, s := range snapshot {
		if s.Entry.Manifest.ID == selectedID {
			if explicitSelect {
				if q := strings.TrimSpace(a.pluginFilter); q != "" && !pluginStatusMatches(s, q) {
					a.setPluginFilter("")
				}
			}
			a.pluginSelected = i
			a.pluginSelectID = ""
			break
		}
	}
	commands := a.commands[:0]
	for _, c := range a.commands {
		if !strings.HasPrefix(c.ID, "plugin.") {
			commands = append(commands, c)
		}
	}
	clear(a.commands[len(commands):])
	a.commands = commands
	for _, status := range a.pluginStatuses {
		if status.State == plugin.Disabled || status.State == plugin.Review || status.State == plugin.Invalid {
			continue
		}
		for _, c := range status.Entry.Manifest.Commands {
			id, contribution := status.Entry.Manifest.ID, c
			label := status.Entry.Manifest.Name + ": " + contribution.Title
			if status.State != plugin.Ready && status.State != plugin.Busy {
				label += " [" + string(status.State) + "]"
			}
			a.commands = append(a.commands, command{ID: pluginCommandID(id, contribution.ID), Label: label, Run: func() { a.runPluginCommand(id, contribution.ID) }})
		}
	}
	a.pluginSelected = max(0, min(a.pluginSelected, len(a.pluginStatuses)-1))
	a.syncPluginStatusBars()
	a.syncPluginLanguageServers()
	a.invalidate()
}
func pluginCommandID(id, command string) string { return "plugin." + id + "/" + command }
func (a *App) readyPluginCount() int {
	ready := 0
	for _, s := range a.pluginStatuses {
		if s.State == plugin.Ready || s.State == plugin.Busy {
			ready++
		}
	}
	return ready
}

func (a *App) visiblePlugins() []int {
	q := strings.TrimSpace(a.pluginFilter)
	out := make([]int, 0, len(a.pluginStatuses))
	for i, s := range a.pluginStatuses {
		if q == "" || pluginStatusMatches(s, q) {
			out = append(out, i)
		}
	}
	return out
}

func pluginStatusMatches(s plugin.Status, query string) bool {
	if fuzzy(s.Entry.Manifest.Name, query) || fuzzy(s.Entry.Manifest.ID, query) || fuzzy(string(s.State), query) || searchWordsMatch(s.Entry.Manifest.Description, query) {
		return true
	}
	for _, c := range s.Entry.Manifest.Commands {
		if fuzzy(c.Title, query) || fuzzy(c.ID, query) {
			return true
		}
	}
	for _, ls := range s.Entry.Manifest.LanguageServers {
		if fuzzy(ls.ID, query) || fuzzy(ls.Command, query) || fuzzy(ls.LanguageID, query) {
			return true
		}
		for _, ext := range ls.Extensions {
			if fuzzy(ext, query) {
				return true
			}
		}
		for _, fn := range ls.FileNames {
			if fuzzy(fn, query) {
				return true
			}
		}
	}
	return false
}

func (a *App) ensurePluginSelectionVisible() {
	visible := a.visiblePlugins()
	if len(visible) == 0 {
		return
	}
	for _, idx := range visible {
		if idx == a.pluginSelected {
			return
		}
	}
	a.pluginSelected = visible[0]
}

func (a *App) selectedPlugin() (plugin.Status, bool) {
	if strings.TrimSpace(a.pluginFilter) != "" {
		a.ensurePluginSelectionVisible()
		visible := a.visiblePlugins()
		if len(visible) == 0 {
			return plugin.Status{}, false
		}
	}
	if a.pluginSelected >= 0 && a.pluginSelected < len(a.pluginStatuses) {
		return a.pluginStatuses[a.pluginSelected], true
	}
	return plugin.Status{}, false
}

func pluginRunnableCommands(m plugin.Manifest) []plugin.Command {
	var primary, tests []plugin.Command
	for _, c := range m.Commands {
		if m.IsInlineCompletionCommand(c.ID) {
			continue
		}
		if m.IsSettingsTest(c.ID) {
			tests = append(tests, c)
		} else {
			primary = append(primary, c)
		}
	}
	return append(primary, tests...)
}

func pluginPermissionSummary(m plugin.Manifest) string {
	if len(m.Permissions) == 0 {
		return "none"
	}
	short := make([]string, 0, len(m.Permissions))
	for _, p := range m.Permissions {
		switch p {
		case plugin.ReadDocument:
			short = append(short, "read")
		case plugin.EditDocument:
			short = append(short, "edit")
		case plugin.Network:
			short = append(short, "network")
		case plugin.WriteTerminal:
			short = append(short, "terminal")
		case plugin.InlineCompletion:
			short = append(short, "inline-complete")
		case plugin.LSPServer:
			short = append(short, "lsp")
		case plugin.SystemMetrics:
			short = append(short, "metrics")
		default:
			short = append(short, p)
		}
	}
	return strings.Join(short, ", ")
}

func (a *App) focusPluginFilter() {
	if len(a.pluginStatuses) == 0 {
		return
	}
	a.focus = "pluginFilter"
	a.pluginFilterCursor = len(a.pluginFilter)
}

func (a *App) setPluginFilter(q string) {
	a.pluginFilter = q
	a.pluginFilterCursor = text.Snap(q, min(a.pluginFilterCursor, len(q)))
	a.pluginFilterOffset = 0
	a.pluginTop = 0
	a.ensurePluginSelectionVisible()
}

func (a *App) insertPluginFilter(s string) {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")
	a.pluginFilterCursor = text.Snap(a.pluginFilter, min(a.pluginFilterCursor, len(a.pluginFilter)))
	a.pluginFilter = a.pluginFilter[:a.pluginFilterCursor] + s + a.pluginFilter[a.pluginFilterCursor:]
	a.pluginFilterCursor += len(s)
	a.pluginTop = 0
	a.ensurePluginSelectionVisible()
}

func (a *App) pluginFilterKey(e *tcell.EventKey, name string) {
	switch name {
	case "escape":
		if a.pluginFilter != "" {
			a.setPluginFilter("")
		}
		a.focus = "plugins"
	case "enter", "down", "tab":
		a.focus = "plugins"
		a.ensurePluginSelectionVisible()
	case "up":
		a.focus = "plugins"
		a.movePluginSelection(-1)
	case "ctrl+v":
		a.readClipboard()
	case "ctrl+u":
		a.setPluginFilter("")
	case "left":
		a.pluginFilterCursor = text.Prev(a.pluginFilter, a.pluginFilterCursor)
	case "right":
		a.pluginFilterCursor = text.Next(a.pluginFilter, a.pluginFilterCursor)
	case "home", "ctrl+a":
		a.pluginFilterCursor = 0
	case "end", "ctrl+e":
		a.pluginFilterCursor = len(a.pluginFilter)
	case "backspace", "backspace2":
		p := text.Prev(a.pluginFilter, a.pluginFilterCursor)
		a.pluginFilter = a.pluginFilter[:p] + a.pluginFilter[a.pluginFilterCursor:]
		a.pluginFilterCursor = p
		a.pluginFilterOffset = text.Snap(a.pluginFilter, min(a.pluginFilterOffset, len(a.pluginFilter)))
		a.pluginTop = 0
		a.ensurePluginSelectionVisible()
	case "delete":
		p := text.Next(a.pluginFilter, a.pluginFilterCursor)
		a.pluginFilter = a.pluginFilter[:a.pluginFilterCursor] + a.pluginFilter[p:]
		a.pluginFilterOffset = text.Snap(a.pluginFilter, min(a.pluginFilterOffset, len(a.pluginFilter)))
		a.pluginTop = 0
		a.ensurePluginSelectionVisible()
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.insertPluginFilter(e.Str())
		}
	}
}

func (a *App) movePluginSelection(delta int) {
	visible := a.visiblePlugins()
	if len(visible) == 0 {
		return
	}
	pos := 0
	for i, idx := range visible {
		if idx == a.pluginSelected {
			pos = i
			break
		}
	}
	pos = max(0, min(len(visible)-1, pos+delta))
	a.pluginSelected = visible[pos]
}

func (a *App) runPluginLauncher() {
	var items []item
	readyPlugins, readyCmds := 0, 0
	var disabled []plugin.Status
	hasSettings := false
	for _, status := range a.pluginStatuses {
		if len(status.Entry.Manifest.Settings) > 0 && status.Entry.Error == "" {
			hasSettings = true
		}
		if status.State != plugin.Ready && status.State != plugin.Busy {
			if status.State == plugin.Disabled || status.State == plugin.Review {
				disabled = append(disabled, status)
			}
			continue
		}
		readyPlugins++
		id := status.Entry.Manifest.ID
		name := status.Entry.Manifest.Name
		for _, c := range pluginRunnableCommands(status.Entry.Manifest) {
			cmd := c
			readyCmds++
			badge, kind, detail := "▶", "ready", "run command"
			if status.Entry.Manifest.IsSettingsTest(cmd.ID) {
				badge, kind, detail = "⚙", "muted", "settings test"
			}
			items = append(items, item{
				Label:     name + ": " + cmd.Title,
				Detail:    detail,
				Search:    id + " " + cmd.ID + " " + status.Entry.Manifest.Description,
				Badge:     badge,
				BadgeKind: kind,
				Action:    func() { a.runPluginCommand(id, cmd.ID) },
			})
		}
	}
	if readyCmds == 0 {
		for _, s := range disabled {
			st := s
			items = append(items, item{
				Label:     "Enable " + st.Entry.Manifest.Name + "…",
				Detail:    string(st.State) + " · review permissions",
				Search:    st.Entry.Manifest.ID + " " + st.Entry.Manifest.Description,
				Badge:     "●",
				BadgeKind: "warn",
				Action:    func() { a.reviewPlugin(st) },
			})
		}
	}
	items = append(items,
		item{Label: "Browse Plugin Store…", Detail: "discover & install from GitHub", Badge: "⊞", BadgeKind: "accent", Action: a.openPluginStore},
		item{Label: "Manage Installed Plugins", Detail: fmt.Sprintf("%d installed", len(a.pluginStatuses)), Badge: "◇", BadgeKind: "muted", Action: func() { a.showSidebar("Plugins") }},
	)
	if hasSettings {
		items = append(items, item{Label: "Configure Plugin…", Detail: "endpoints, models and keys", Badge: "⚙", BadgeKind: "muted", Action: a.configurePlugins})
	}
	sub := fmt.Sprintf("%d ready plugin(s) · %d command(s)", readyPlugins, readyCmds)
	if readyCmds == 0 {
		if len(a.pluginStatuses) == 0 {
			sub = "No plugins installed · browse Store or install a local folder"
		} else {
			sub = "No enabled plugins ready · enable a plugin or browse Store"
		}
	}
	a.setModal(&modal{
		Title:        "Plugin Commands",
		Subtitle:     sub,
		Items:        items,
		InputEnabled: true,
		Filter:       true,
		Placeholder:  "Search plugin commands…",
		Hint:         "↑/↓ choose · Enter runs · Esc closes",
	})
}

func (a *App) selectedPluginRun() {
	status, ok := a.selectedPlugin()
	if !ok {
		return
	}
	if status.State == plugin.Disabled || status.State == plugin.Review {
		a.reviewPlugin(status)
		return
	}
	if status.State != plugin.Ready && status.State != plugin.Busy {
		a.pluginDetails()
		return
	}
	cmds := pluginRunnableCommands(status.Entry.Manifest)
	if len(cmds) == 0 {
		if status.Entry.Manifest.HasLanguageServers() {
			a.checkPluginLanguageServers(status.Entry)
			return
		}
		a.notify(status.Entry.Manifest.Name + " declares no commands")
		return
	}
	id := status.Entry.Manifest.ID
	if len(cmds) == 1 {
		a.runPluginCommand(id, cmds[0].ID)
		return
	}
	items := make([]item, 0, len(cmds))
	for _, c := range cmds {
		cmd := c
		badge, kind, detail := "▶", "ready", "run command"
		if status.Entry.Manifest.IsSettingsTest(cmd.ID) {
			badge, kind, detail = "⚙", "muted", "settings test"
		}
		items = append(items, item{
			Label:     cmd.Title,
			Detail:    detail,
			Badge:     badge,
			BadgeKind: kind,
			Action:    func() { a.runPluginCommand(id, cmd.ID) },
		})
	}
	a.setModal(&modal{
		Title:      status.Entry.Manifest.Name + " · Run Command",
		Subtitle:   fmt.Sprintf("%d command(s) · %s", len(cmds), status.Entry.Manifest.Version),
		Items:      items,
		AutoHeight: true,
		Hint:       "↑/↓ choose · Enter runs · Esc cancels",
	})
}

func (a *App) selectedPluginToggle() {
	status, ok := a.selectedPlugin()
	if !ok {
		return
	}
	id := status.Entry.Manifest.ID
	if status.State == plugin.Invalid {
		if a.cfg.Plugins[id].Enabled {
			a.setPluginEnabled(status, false)
		}
		return
	}
	if status.State == plugin.Disabled || status.State == plugin.Review {
		a.reviewPlugin(status)
		return
	}
	a.setPluginEnabled(status, false)
}

func (a *App) selectedPluginConfigure() {
	status, ok := a.selectedPlugin()
	if !ok {
		return
	}
	if len(status.Entry.Manifest.Settings) == 0 || status.Entry.Error != "" {
		a.notify(status.Entry.Manifest.Name + " has no configurable settings")
		return
	}
	a.configurePlugin(status.Entry.Manifest)
}

func (a *App) selectedPluginRestart() {
	status, ok := a.selectedPlugin()
	if !ok {
		return
	}
	if status.State == plugin.Disabled || status.State == plugin.Review || status.State == plugin.Invalid {
		return
	}
	id := status.Entry.Manifest.ID
	if status.Entry.Manifest.IsDeclarative() {
		a.restartPluginLanguageServers(id)
		a.notify("Restarted language server(s) for " + status.Entry.Manifest.Name)
		return
	}
	if status.Entry.Manifest.HasLanguageServers() {
		a.restartPluginLanguageServers(id)
	}
	a.notify("Restarting " + status.Entry.Manifest.Name + "…")
	go func() {
		err := a.plugins.Restart(id)
		a.post(func() {
			a.showError(err)
			a.updatePluginCommands()
		})
	}()
}

func (a *App) selectedPluginLogs() {
	status, ok := a.selectedPlugin()
	if !ok {
		return
	}
	body := fmt.Sprintf("Version: %s\nState: %s\nIsolation: %s\nRecent failures: %d\nNext restart: %v\nDirectory: %s", status.Entry.Manifest.Version, status.State, plugin.IsolationDescription(status.Entry.Manifest), status.Failures, status.RetryAt, status.Entry.Directory)
	if status.Error != "" {
		body += "\n\nError: " + status.Error
	}
	if lspSection := a.pluginLanguageServerLogSection(status); lspSection != "" {
		body += "\n\n" + strings.TrimRight(lspSection, "\n")
	}
	if !status.Entry.Manifest.IsDeclarative() {
		body += "\n\nRecent stderr (up to 16 KiB):\n" + status.Log
	}
	a.showText(status.Entry.Manifest.Name+" · "+string(status.State), body)
}

func (a *App) selectedPluginRemove() {
	status, ok := a.selectedPlugin()
	if !ok {
		return
	}
	if status.State != plugin.Disabled && status.State != plugin.Invalid && status.State != plugin.Review {
		a.notify("Disable " + status.Entry.Manifest.Name + " before removing it")
		return
	}
	id := status.Entry.Manifest.ID
	a.choose("Remove "+status.Entry.Manifest.Name+"?", []item{{Label: "Remove local plugin files", Detail: "only the installed copy", Action: func() {
		go func() {
			err := a.plugins.Remove(id)
			a.post(func() {
				a.showError(err)
				a.updatePluginCommands()
			})
		}()
	}}, {Label: "Cancel"}})
	a.modal.AutoHeight = true
}

func (a *App) pluginDetails() {
	status, ok := a.selectedPlugin()
	if !ok {
		return
	}
	id := status.Entry.Manifest.ID
	var items []item
	if status.State != plugin.Invalid {
		if upd, ok := a.storeUpdateForPlugin(id, status.Entry.Manifest.Version); ok {
			items = append(items, item{
				Label:     "Update to " + upd.Version + "…",
				Detail:    fmt.Sprintf("Store %s → %s · verify SHA-256 & keep settings", status.Entry.Manifest.Version, upd.Version),
				Badge:     "↑",
				BadgeKind: "update",
				Action:    func() { a.updateStorePlugin(upd, status.Entry.Manifest.Version) },
			})
		}
	}
	if len(status.Entry.Manifest.Settings) > 0 && status.Entry.Error == "" {
		items = append(items, item{Label: "Configure…", Detail: "Service, model and plugin settings", Badge: "⚙", BadgeKind: "accent", Action: func() { a.configurePlugin(status.Entry.Manifest) }})
	}
	if status.Entry.Manifest.HasLanguageServers() && status.Entry.Error == "" {
		entryCopy := status.Entry
		items = append(items, item{Label: "Check Language Server…", Detail: "Verify binary path, runtime state and stderr", Badge: "✓", BadgeKind: "ready", Action: func() { a.checkPluginLanguageServers(entryCopy) }})
	}
	if status.State == plugin.Invalid && a.cfg.Plugins[id].Enabled {
		items = append(items, item{Label: "Disable configured plugin", Badge: "⏸", BadgeKind: "warn", Action: func() { a.setPluginEnabled(status, false) }})
	}
	if status.State == plugin.Disabled || status.State == plugin.Review {
		items = append(items, item{Label: "Enable plugin…", Detail: "review local code and permissions", Badge: "▶", BadgeKind: "ready", Action: func() { a.reviewPlugin(status) }})
	} else if status.State != plugin.Invalid {
		restartLabel, restartDetail := "Restart plugin", "reset failure circuit"
		if status.Entry.Manifest.IsDeclarative() {
			restartLabel, restartDetail = "Restart language server(s)", "reconnect LSP process(es)"
		}
		items = append(items,
			item{Label: "Disable plugin", Badge: "⏸", BadgeKind: "muted", Action: func() { a.setPluginEnabled(status, false) }},
			item{Label: restartLabel, Detail: restartDetail, Badge: "↻", BadgeKind: "muted", Action: func() {
				if status.Entry.Manifest.IsDeclarative() {
					a.restartPluginLanguageServers(id)
					a.notify("Restarted language server(s) for " + status.Entry.Manifest.Name)
					return
				}
				if status.Entry.Manifest.HasLanguageServers() {
					a.restartPluginLanguageServers(id)
				}
				go func() { err := a.plugins.Restart(id); a.post(func() { a.showError(err) }) }()
			}},
		)
	}
	if status.State == plugin.Ready || status.State == plugin.Busy {
		for _, command := range status.Entry.Manifest.Commands {
			c := command
			detail, badge, kind := "run command", "▶", "ready"
			if status.Entry.Manifest.IsSettingsTest(c.ID) {
				detail, badge, kind = "settings test", "⚙", "muted"
			}
			items = append(items, item{Label: c.Title, Detail: detail, Badge: badge, BadgeKind: kind, Action: func() { a.runPluginCommand(id, c.ID) }})
		}
	}
	items = append(items, item{Label: "Health and logs", Badge: "ℹ", BadgeKind: "muted", Action: a.selectedPluginLogs})
	if status.State == plugin.Disabled || status.State == plugin.Invalid || status.State == plugin.Review {
		items = append(items, item{Label: "Remove plugin…", Badge: "⌫", BadgeKind: "danger", Action: a.selectedPluginRemove})
	}
	if a.lastPluginResult != nil && a.lastPluginResult.id == id {
		items = append(items, item{Label: "Last command result", Badge: "◇", BadgeKind: "accent", Action: a.showLastPluginResult})
	}
	a.choose(status.Entry.Manifest.Name, items)
	a.modal.AutoHeight = true
	a.modal.Subtitle = string(status.State) + " · " + status.Entry.Manifest.Version
	var body []string
	if status.Entry.Manifest.Description != "" {
		body = append(body, status.Entry.Manifest.Description)
	}
	body = append(body, "Permissions: "+pluginPermissionSummary(status.Entry.Manifest)+" · "+plugin.IsolationDescription(status.Entry.Manifest))
	if status.Entry.Manifest.HasLanguageServers() {
		var parts []string
		for _, ls := range status.Entry.Manifest.LanguageServers {
			st, _, _ := a.languageServerStateText(pluginLSPServerKey(id, ls.ID))
			parts = append(parts, fmt.Sprintf("%s (%s) [%s]", ls.Command, formatLSPTargetPatterns(ls), st))
		}
		body = append(body, "LSP: "+strings.Join(parts, "; "))
		if conflicts := a.pluginLanguageServerConflicts()[id]; len(conflicts) > 0 {
			body = append(body, "Conflicts: "+strings.Join(conflicts, "; "))
		}
	}
	if status.Error != "" {
		body = append(body, "Error: "+status.Error)
	}
	a.modal.Body = body
}
func (a *App) reviewPlugin(status plugin.Status) {
	permissions := strings.Join(status.Entry.Manifest.Permissions, ", ")
	if permissions == "" {
		permissions = "No document access"
	}
	confirmLabel := "Enable trusted local plugin"
	confirmDetail := "starts a separate process"
	if status.Entry.Manifest.IsDeclarative() {
		confirmLabel = "Enable trusted language server plugin"
		confirmDetail = "runs external LSP with your permissions in trusted workspaces"
	}
	a.choose("Enable "+status.Entry.Manifest.Name+"?", []item{{Label: confirmLabel, Detail: confirmDetail, Action: func() { a.setPluginEnabled(status, true) }}, {Label: "Cancel"}})
	a.modal.AutoHeight = true
	a.modal.Subtitle = "v" + status.Entry.Manifest.Version + " · review permissions before enabling"
	body := []string{plugin.IsolationDescription(status.Entry.Manifest), "Permissions: " + permissions}
	if !status.Entry.Manifest.IsDeclarative() {
		body = append(body, plugin.FileAccessDescription())
	}
	if status.Entry.Manifest.Allows(plugin.LSPServer) {
		body = append(body, "Language Server (unsandboxed): launches external LSP command(s) directly with your user permissions in trusted workspaces (never runs in Read-Only mode):")
		for _, ls := range status.Entry.Manifest.LanguageServers {
			cmdLine := ls.Command
			if len(ls.Args) > 0 {
				cmdLine += " " + strings.Join(ls.Args, " ")
			}
			body = append(body, fmt.Sprintf("  • %s → %s (%s)", ls.ID, cmdLine, formatLSPTargetPatterns(ls)))
		}
	}
	if status.Entry.Manifest.Allows(plugin.WriteTerminal) {
		body = append(body, "Terminal: can inspect terminals, open new unsandboxed shells, and send/submit commands (submit & new shells require confirmation)")
	}
	if status.Entry.Manifest.Allows(plugin.SystemMetrics) {
		body = append(body, "System Metrics: receives CPU, memory, disk, and top-process usage snapshots from the active workspace host (including Remote-SSH servers)")
	}
	if status.Entry.Manifest.Allows(plugin.InlineCompletion) {
		note := "Inline Completion: receives a bounded window of code around the cursor automatically after typing pauses to suggest ghost text (never edits files without Tab/accept)"
		if status.Entry.Manifest.Allows(plugin.Network) {
			note += "; with network enabled, cursor snippets may be sent to your configured AI service"
		}
		body = append(body, note)
	}
	body = append(body, status.Entry.Manifest.Description, "Package changes require review. Enable trusted code only.")
	a.modal.Body = body
}
func (a *App) setPluginEnabled(status plugin.Status, enabled bool) {
	prefs := a.pluginPreferences()
	prefs[status.Entry.Manifest.ID] = plugin.Preference{Enabled: enabled, Fingerprint: status.Entry.Fingerprint}
	if a.cfg.FilePath != "" {
		if err := config.SavePlugins(a.cfg.FilePath, prefs); err != nil {
			a.showError(err)
			return
		}
	}
	a.cfg.Plugins = prefs
	a.refreshPlugins()
}
func (a *App) installPlugin() {
	placeholder := "Path to a folder containing plugin.json"
	if a.isRemote() {
		placeholder = "Local path to a folder containing plugin.json"
	}
	a.compactPrompt("Install Plugin Folder", "", placeholder, func(source string) {
		source = openPath(a.localPluginInstallBase(), strings.TrimSpace(source))
		a.notify("Installing plugin…")
		go func() {
			id, err := a.plugins.Install(source)
			a.post(func() {
				if err != nil {
					a.showError(err)
					return
				}
				a.setPluginFilter("")
				a.pluginSelectID = id
				a.notify("Installed " + id + "; review and enable it in Plugins")
				a.showSidebar("Plugins")
				a.refreshPlugins()
			})
		}()
	})
}
func (a *App) runPluginCommand(id, command string) { a.invokePluginCommand(id, command, nil) }

func (a *App) invokePluginCommand(id, command string, formatting *pluginSplitPreview) {
	for _, status := range a.pluginStatuses {
		if status.Entry.Manifest.ID == id && status.Entry.Manifest.IsSettingsTest(command) {
			a.testPluginConfigurationCommand(status.Entry.Manifest, command)
			return
		}
	}
	started := false
	defer func() {
		if formatting != nil && !started {
			formatting.ApplyWhenReady = false
		}
	}()
	var status plugin.Status
	found := false
	for _, s := range a.pluginStatuses {
		if s.Entry.Manifest.ID == id {
			status = s
			found = true
			break
		}
	}
	if a.comparing() && (!found || status.Entry.Manifest.Allows(plugin.ReadDocument) || status.Entry.Manifest.Allows(plugin.EditDocument)) {
		a.notify("Open an editable document before running plugin commands")
		return
	}
	if !found {
		a.notify("Plugin not installed")
		return
	}
	var d *editor.Document
	var version int
	var buffer *text.Buffer
	var doc *plugin.Document
	if v := a.view(); v != nil && v.Doc != nil && !a.comparing() {
		d = v.Doc
		version = d.Buffer.Version
		buffer = d.Buffer
		doc = &plugin.Document{Path: d.Path, Version: version}
	}
	if status.Entry.Manifest.Allows(plugin.ReadDocument) {
		if d == nil {
			a.notify("Open an editable document before running plugin commands")
			return
		}
		if d.Buffer.Len() > plugin.MaxMessage-64*1024 {
			a.notify("Document exceeds the plugin snapshot size limit")
			return
		}
		doc.Text = d.Buffer.String()
		for _, sel := range a.view().Selections {
			doc.Selections = append(doc.Selections, plugin.Position{Anchor: sel.Anchor, Head: sel.Head})
		}
	}
	values, settingsErr := status.Entry.Manifest.ResolveSettings(a.effectivePluginSettings(id))
	if settingsErr != nil {
		a.notify(settingsErr.Error())
		return
	}
	settingsGen := a.pluginSettingsGen(id)
	ws := a.workspace()
	wsGen := a.workspaceGen
	wsCtx := a.workspaceContextForPlugin()
	manifest := status.Entry.Manifest
	var termSnaps []pluginTerminalSnapshot
	if manifest.Allows(plugin.WriteTerminal) {
		termSnaps = a.snapshotTerminalsForPlugin()
	}
	a.notify("Running " + manifest.Name + "…")
	started = true
	go func() {
		var terminals []plugin.TerminalInfo
		var inspections map[int]terminal.Inspection
		if len(termSnaps) > 0 {
			terminals, inspections = inspectPluginTerminals(termSnaps)
		}
		hm, hmErr := a.fetchHostMetricsForPluginWithOptions(a.ctx, ws, wsGen, manifest, values, true, true)
		proxyURL := a.resolvePluginNetworkProxy(a.ctx, ws, manifest, values)
		inv := plugin.Invocation{
			Command:          command,
			Document:         doc,
			Settings:         values,
			Workspace:        wsCtx,
			Terminals:        terminals,
			HostMetrics:      hm,
			HostMetricsError: hmErr,
			NetworkProxy:     proxyURL,
			ManualRefresh:    true,
		}
		result, err := a.plugins.Invoke(a.ctx, id, inv)
		var changes []text.Edit
		if err == nil && len(result.Edits) > 0 {
			changes, err = validatePluginEdits(doc.Text, result.Edits)
		}
		if err == nil && result.Preview != nil && len(changes) > 0 {
			// Display the exact candidate that will be applied, never a different
			// plugin-supplied text beside unrelated edits.
			if pluginEditedText(doc.Text, changes) != result.Preview.Text {
				err = fmt.Errorf("plugin preview does not match its proposed edits")
			}
		}
		a.post(func() {
			if a.workspaceGen != wsGen {
				if formatting != nil {
					formatting.ApplyWhenReady = false
					if a.pluginPreview() == formatting {
						a.notify("Workspace connection changed; refresh cancelled. Click Refresh to retry")
					}
				}
				return
			}
			if formatting != nil {
				formatting.ApplyWhenReady = false
				if a.pluginPreview() != formatting {
					return
				}
				docSensitive := formatting.Outcome == nil || !formatting.Outcome.docIndependent
				if (docSensitive && (d.Buffer != buffer || d.Buffer.Version != version)) || a.modal != nil {
					if formatting.StaticBuffer != nil {
						a.notify("Document changed; explanation refresh cancelled. Click Refresh to retry")
					} else {
						a.notify("Document changed; formatting cancelled. Click Format to retry")
					}
					return
				}
			}
			if err != nil {
				a.notify(manifest.Name + ": " + err.Error())
				return
			}
			if result.StatusBar != nil {
				a.applyPluginStatusBarResult(id, command, settingsGen, result.StatusBar)
			}
			docIndependent := !manifest.Allows(plugin.ReadDocument)
			docPath := ""
			if doc != nil {
				docPath = doc.Path
			}
			a.lastPluginResult = &pluginOutcome{id: id, command: command, name: manifest.Name, doc: d, buffer: buffer, version: version, docIndependent: docIndependent, settingsGen: settingsGen, workspaceGen: wsGen, result: result, edits: changes, path: docPath, terminalInspections: inspections}
			if result.Pending && (result.Popover != nil || (result.Preview != nil && result.Preview.Mode == "static")) {
				a.lastPluginResult.invocation = &plugin.Invocation{
					Command:      command,
					Document:     doc,
					Settings:     values,
					Workspace:    wsCtx,
					NetworkProxy: proxyURL,
				}
				a.lastPluginResult.pollDeadline = time.Now().Add(130 * time.Second)
			}
			if formatting != nil {
				if result.Preview == nil {
					a.notify("Plugin did not return a preview")
					return
				}
				if formatting.StaticBuffer != nil || result.Preview.Mode == "static" {
					if result.Preview.Mode != "static" {
						a.notify("Explanation refresh requires a read-only static preview")
						return
					}
					a.openPluginSplit(a.lastPluginResult)
					return
				}
				formatting.Outcome = a.lastPluginResult
				a.applyPluginSplit()
				return
			}
			if len(changes) == 0 && result.Preview == nil && (result.Popover == nil || docIndependent) {
				a.lastPluginResult.doc = nil
				a.lastPluginResult.buffer = nil
			}
			if a.modal != nil {
				a.notify("Plugin result ready; close this dialog, then F1 → Plugins: Show Last Result")
				return
			}
			a.showLastPluginResult()
		})
	}()
}

type pluginOutcome struct {
	invocation              *plugin.Invocation
	pollDeadline            time.Time
	polling                 bool
	id, command, name, path string
	doc                     *editor.Document
	buffer                  *text.Buffer
	version                 int
	docIndependent          bool
	settingsGen             uint64
	workspaceGen            uint64
	result                  plugin.Result
	edits                   []text.Edit
	terminalInspections     map[int]terminal.Inspection
}

func (a *App) showLastPluginResult() {
	out := a.lastPluginResult
	if out == nil {
		a.notify("Run a plugin command to produce a result")
		return
	}
	d, buffer, version, result, changes := out.doc, out.buffer, out.version, out.result, out.edits
	if result.Popover != nil {
		a.openPluginPopover(out)
		return
	}
	if result.Preview != nil {
		if d == nil || a.comparing() || a.view().Doc != d {
			a.notify("Plugin preview ignored: the document or active editor changed")
			return
		}
		a.openPluginSplit(out)
		return
	}
	if result.Terminal != nil {
		a.executePluginTerminalAction(out)
		return
	}
	if len(changes) > 0 {
		if a.requireDocumentWritable(d) {
			return
		}
		if d == nil || a.comparing() || a.view().Doc != d || d.Buffer != buffer || d.Buffer.Version != version {
			a.notify("Plugin result ignored: the document or active editor changed")
			return
		}
		items := []item{{Label: fmt.Sprintf("Apply %d edit(s)", len(changes)), Detail: "one undo step · remains unsaved", Action: func() {
			if a.requireDocumentWritable(d) {
				return
			}
			if d == nil || a.comparing() || a.view().Doc != d || d.Buffer != buffer || d.Buffer.Version != version {
				a.notify("Document changed; plugin edits cancelled")
				return
			}
			if !a.apply(changes) {
				a.notify("Plugin edits could not be applied")
				return
			}
			a.notify("Plugin edits applied; Ctrl+Z undoes them")
		}}}
		if canReviewPluginHunks(d, changes) {
			items = append(items, item{Label: "Review & select hunks…", Detail: "accept or reject individual changes", Action: func() { a.openPluginEditReview(out) }})
		}
		items = append(items, item{Label: "Cancel"})
		a.choose("Apply "+out.name+" edits?", items)
		a.modal.Body = pluginEditPreview(d, changes)
	} else if result.Body != "" {
		title := result.Title
		if title == "" {
			title = out.name
		}
		a.showText(title, result.Body)
		name := filepath.Base(out.path)
		if out.path == "" {
			name = "Untitled"
		}
		a.modal.Subtitle = fmt.Sprintf("%s · snapshot v%d", name, version)
	} else {
		message := result.Message
		if message == "" {
			message = "Command finished"
		}
		a.notify(out.name + ": " + message)
	}
}
func validatePluginEdits(source string, edits []plugin.Edit) ([]text.Edit, error) {
	out := make([]text.Edit, len(edits))
	for i, e := range edits {
		normalized := strings.ReplaceAll(strings.ReplaceAll(e.Text, "\r\n", "\n"), "\r", "\n")
		out[i] = text.Edit{Start: e.Start, End: e.End, Text: normalized}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	// Plugin byte offsets must preserve full user-perceived characters, not just
	// UTF-8 code points. Build the boundary set once for all returned edits.
	boundaries := map[int]bool{0: true}
	total := len(source)
	for i, e := range out {
		if e.Start < 0 || e.End < e.Start || e.End > len(source) || !utf8.ValidString(e.Text) || strings.ContainsRune(e.Text, 0) {
			return nil, fmt.Errorf("plugin returned an invalid edit range")
		}
		if i > 0 && (out[i-1].End > e.Start || out[i-1].Start == e.Start) {
			return nil, fmt.Errorf("plugin returned overlapping edits")
		}
		if e.Start != 0 {
			boundaries[e.Start] = false
		}
		if e.End != 0 {
			boundaries[e.End] = false
		}
		total += len(e.Text) - (e.End - e.Start)
	}
	g := uniseg.NewGraphemes(source)
	for g.Next() {
		_, end := g.Positions()
		if _, needed := boundaries[end]; needed {
			boundaries[end] = true
		}
	}
	for _, valid := range boundaries {
		if !valid {
			return nil, fmt.Errorf("plugin edit splits a Unicode grapheme")
		}
	}
	if total > plugin.MaxMessage {
		return nil, fmt.Errorf("plugin result exceeds the document size limit")
	}
	return out, nil
}
func pluginEditPreview(d *editor.Document, edits []text.Edit) []string {
	body := []string{d.Name() + " · document snapshot v" + fmt.Sprint(d.Buffer.Version)}
	source := d.Buffer.String()
	for i, e := range edits {
		if i >= 20 {
			body = append(body, fmt.Sprintf("… and %d more edit(s)", len(edits)-i))
			break
		}
		row, _ := d.Buffer.Position(e.Start)
		before, after := source[e.Start:e.End], e.Text
		if len(before) > 200 {
			before = before[:text.Snap(before, 200)] + "…"
		}
		if len(after) > 200 {
			after = after[:text.Snap(after, 200)] + "…"
		}
		body = append(body, fmt.Sprintf("L%d: %q → %q", row+1, before, after))
	}
	return body
}
func (a *App) pluginKey(e *tcell.EventKey, name string) {
	switch name {
	case "up":
		a.movePluginSelection(-1)
	case "down":
		a.movePluginSelection(1)
	case "enter":
		a.pluginDetails()
	case "pageup":
		a.movePluginSelection(-max(1, (a.sideRect.H-6)/3))
	case "pagedown":
		a.movePluginSelection(max(1, (a.sideRect.H-6)/3))
	case "home":
		if visible := a.visiblePlugins(); len(visible) > 0 {
			a.pluginSelected = visible[0]
		}
	case "end":
		if visible := a.visiblePlugins(); len(visible) > 0 {
			a.pluginSelected = visible[len(visible)-1]
		}
	case "/", "ctrl+f":
		a.focusPluginFilter()
	case "x", "space":
		a.selectedPluginRun()
	case "e":
		a.selectedPluginToggle()
	case "c":
		a.selectedPluginConfigure()
	case "shift+r":
		a.selectedPluginRestart()
	case "l":
		a.selectedPluginLogs()
	case "d", "delete":
		a.selectedPluginRemove()
	case "r":
		if e.Str() == "R" {
			a.selectedPluginRestart()
		} else {
			a.refreshPlugins()
		}
	case "s":
		a.openPluginStore()
	case "i":
		a.installPlugin()
	case "escape":
		if a.pluginFilter != "" {
			a.setPluginFilter("")
		} else {
			a.focus = "editor"
		}
	default:
		if len(name) == 1 && name[0] >= '1' && name[0] <= '9' && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			if status, ok := a.selectedPlugin(); ok && (status.State == plugin.Ready || status.State == plugin.Busy) {
				cmds := pluginRunnableCommands(status.Entry.Manifest)
				idx := int(name[0] - '1')
				if idx >= 0 && idx < len(cmds) {
					a.runPluginCommand(status.Entry.Manifest.ID, cmds[idx].ID)
				}
			}
		}
	}
}

func (a *App) pluginStateColor(state plugin.State) tcell.Color {
	switch state {
	case plugin.Ready:
		return a.colors.success
	case plugin.Busy, plugin.Starting, plugin.Restarting, plugin.Review:
		return a.accent.GetForeground()
	case plugin.Quarantined, plugin.Invalid:
		return a.colors.danger
	default:
		return a.colors.muted
	}
}

// wrapText wraps s into lines that each fit within maxWidth display cells,
// preserving grapheme clusters and breaking cleanly on spaces or wide glyphs.
func wrapText(s string, maxWidth int) []string {
	if maxWidth <= 0 {
		return nil
	}
	if s == "" {
		return []string{""}
	}
	var lines []string
	for _, para := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if para == "" {
			lines = append(lines, "")
			continue
		}
		var cur strings.Builder
		curW := 0
		lastSpaceIdx := -1
		lastSpaceW := 0
		g := uniseg.NewGraphemes(para)
		for g.Next() {
			ch := g.Str()
			if ch == "\t" {
				ch = " "
			}
			w := max(1, g.Width())
			if curW+w > maxWidth && curW > 0 {
				textSoFar := cur.String()
				if lastSpaceIdx > 0 && curW-lastSpaceW < maxWidth/2+4 {
					lines = append(lines, strings.TrimRight(textSoFar[:lastSpaceIdx], " "))
					rem := strings.TrimLeft(textSoFar[lastSpaceIdx:], " ")
					cur.Reset()
					cur.WriteString(rem)
					curW = text.Width(rem, 4)
				} else {
					lines = append(lines, strings.TrimRight(textSoFar, " "))
					cur.Reset()
					curW = 0
				}
				lastSpaceIdx = -1
				lastSpaceW = 0
				if ch == " " && curW == 0 {
					continue
				}
			}
			if ch == " " {
				lastSpaceIdx = cur.Len()
				lastSpaceW = curW
			}
			cur.WriteString(ch)
			curW += w
		}
		if cur.Len() > 0 || len(lines) == 0 {
			lines = append(lines, strings.TrimRight(cur.String(), " "))
		}
	}
	return lines
}

func (a *App) drawFittedButton(x, y, maxRight int, id, fullLabel, plainLabel, hint string, active bool) int {
	if maxRight-x < 3 {
		return 0
	}
	candidates := []string{
		a.actionLabel(id, fullLabel, false),
		plainLabel,
		a.actionLabel(id, fullLabel, true),
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		w := text.Width(c, 4) + 2
		if x+w <= maxRight {
			return a.drawButton(x, y, c, id, hint, active)
		}
	}
	return 0
}

func (a *App) drawPlugins() {
	r := a.sideRect
	if r.W <= 0 || r.H <= 0 {
		return
	}
	a.drawSidebarHeader("PLUGINS", 4)
	if r.W >= 6 {
		a.drawButton(r.X+r.W-4, r.Y, a.actionLabel("plugins.refresh", "Refresh", true), "plugins.refresh", "Reload installed plugin manifests (r)", false)
	}
	if r.H <= 1 {
		return
	}

	visible := a.visiblePlugins()
	a.ensurePluginSelectionVisible()

	// Row r.Y+1: Semantic health summary band + right-aligned count pill.
	band := a.sidebarBand(r.Y + 1)
	ready, review, failed := 0, 0, 0
	for _, s := range a.pluginStatuses {
		switch s.State {
		case plugin.Ready, plugin.Busy:
			ready++
		case plugin.Review:
			review++
		case plugin.Invalid, plugin.Quarantined:
			failed++
		}
	}
	countLabel := fmt.Sprint(len(a.pluginStatuses))
	if strings.TrimSpace(a.pluginFilter) != "" {
		countLabel = fmt.Sprintf("%d/%d", len(visible), len(a.pluginStatuses))
	}
	countX := r.X + r.W - 1
	if r.W >= 12 {
		countX = a.sidebarCount(r.X+r.W-1, r.Y+1, countLabel, band)
	}
	summaryStyle := band.Foreground(a.colors.muted)
	summary := "No plugins installed"
	switch {
	case a.pluginRefreshing:
		summary = "Refreshing plugins…"
		summaryStyle = band.Foreground(a.accent.GetForeground())
	case failed > 0:
		noun := "issue"
		if failed > 1 {
			noun = "issues"
		}
		summary = fmt.Sprintf("%d ready · !%d %s", ready, failed, noun)
		summaryStyle = band.Foreground(a.colors.danger)
	case review > 0:
		summary = fmt.Sprintf("%d ready · %d review", ready, review)
		summaryStyle = band.Foreground(a.colors.warning)
	case len(a.pluginStatuses) > 0:
		if ready == len(a.pluginStatuses) {
			summary = fmt.Sprintf("%d ready", ready)
			summaryStyle = band.Foreground(a.colors.success)
		} else {
			summary = fmt.Sprintf("%d ready · %d off", ready, len(a.pluginStatuses)-ready)
			if ready > 0 {
				summaryStyle = band.Foreground(a.colors.success)
			}
		}
	}
	a.put(r.X+1, r.Y+1, max(0, countX-r.X-2), fitLabel(summary, max(0, countX-r.X-2)), summaryStyle)

	curY := r.Y + 2
	// Row r.Y+2: Top action bar (Store, Local, Run launcher).
	if curY < r.Y+r.H {
		x := r.X + 1
		maxRight := r.X + r.W
		if w := a.drawFittedButton(x, curY, maxRight, "plugins.store", "Store", "Store", "Browse GitHub plugin store (s)", a.modal != nil && a.modal.Store != nil); w > 0 {
			x += w + 1
		}
		if w := a.drawFittedButton(x, curY, maxRight, "plugins.install", "Local", "Local", "Install a local plugin folder (i)", false); w > 0 {
			x += w + 1
		}
		if ready > 0 {
			runLabel := a.actionLabel("plugins.run", "Cmds", true)
			if x+text.Width(a.actionLabel("plugins.run", "Cmds", false), 4)+2 <= maxRight {
				runLabel = a.actionLabel("plugins.run", "Cmds", false)
			}
			if x+text.Width(runLabel, 4)+2 <= maxRight {
				a.drawButton(x, curY, runLabel, "plugins.run", "Run a command from any ready plugin", a.modal != nil && a.modal.Title == "Plugin Commands")
			}
		}
		curY++
	}

	if len(a.pluginStatuses) == 0 {
		if curY+1 < r.Y+r.H {
			a.put(r.X+1, curY+1, r.W-2, fitLabel("◇ No plugins installed", r.W-2), a.accent.Bold(true))
		}
		if curY+3 < r.Y+r.H {
			a.put(r.X+1, curY+3, r.W-2, fitLabel("Browse Store (s) or install", r.W-2), a.muted)
		}
		if curY+4 < r.Y+r.H {
			a.put(r.X+1, curY+4, r.W-2, fitLabel("a local folder (i), then", r.W-2), a.muted)
		}
		if curY+5 < r.Y+r.H {
			a.put(r.X+1, curY+5, r.W-2, fitLabel("review permissions to enable.", r.W-2), a.muted)
		}
		return
	}

	// Filter input row when sidebar has vertical room.
	if r.H >= 14 && curY < r.Y+r.H {
		filterW := r.W - 2
		if a.pluginFilter != "" && r.W >= 8 {
			filterW = r.W - 6
			a.drawButton(r.X+r.W-4, curY, a.actionLabel("plugins.clearFilter", "Clear", true), "plugins.clearFilter", "Clear plugin filter (Esc)", false)
		}
		a.pluginFilterRect = rect{r.X + 1, curY, max(1, filterW), 1}
		a.pluginFilterOffset = a.drawSidebarInput(a.pluginFilterRect, a.pluginFilter, a.pluginFilterCursor, "Filter plugins… (/)", "pluginFilter")
		curY++
	} else if a.focus == "pluginFilter" {
		a.focus = "plugins"
	}

	// Contextual action bar for the currently selected plugin.
	sel, hasSel := a.selectedPlugin()
	if hasSel && r.H >= 11 && curY < r.Y+r.H {
		x := r.X + 1
		maxRight := r.X + r.W
		configurable := len(sel.Entry.Manifest.Settings) > 0 && sel.Entry.Error == ""
		name := sel.Entry.Manifest.Name
		switch sel.State {
		case plugin.Ready, plugin.Busy:
			runLbl, runPlain, runHint := "Run", "Run", "Run command from "+name+" (x)"
			if sel.Entry.Manifest.IsDeclarative() && sel.Entry.Manifest.HasLanguageServers() {
				runLbl, runPlain, runHint = "Check", "Check", "Check language server status for "+name+" (x)"
			}
			if w := a.drawFittedButton(x, curY, maxRight, "plugins.selectedRun", runLbl, runPlain, runHint, false); w > 0 {
				x += w + 1
			}
			if configurable {
				if w := a.drawFittedButton(x, curY, maxRight, "plugins.selectedConfigure", "Config", "", "Configure "+name+" (c)", false); w > 0 {
					x += w + 1
				}
			}
			if lbl := a.actionLabel("plugins.selectedToggle", "Disable", true); x+text.Width(lbl, 4)+2 <= maxRight {
				x += a.drawButton(x, curY, lbl, "plugins.selectedToggle", "Disable "+name+" (e)", false) + 1
			}
			if lbl := a.actionLabel("plugins.selectedRestart", "Restart", true); x+text.Width(lbl, 4)+2 <= maxRight {
				x += a.drawButton(x, curY, lbl, "plugins.selectedRestart", "Restart "+name+" (R)", false) + 1
			}
			if lbl := a.actionLabel("plugins.selectedDetails", "More", true); x+text.Width(lbl, 4)+2 <= maxRight {
				a.drawButton(x, curY, lbl, "plugins.selectedDetails", "All actions & logs (Enter)", false)
			}
		case plugin.Disabled, plugin.Review:
			if w := a.drawFittedButton(x, curY, maxRight, "plugins.selectedToggle", "Enable", "Enable", "Review permissions and enable "+name+" (e)", false); w > 0 {
				x += w + 1
			}
			if configurable {
				if w := a.drawFittedButton(x, curY, maxRight, "plugins.selectedConfigure", "Config", "", "Configure "+name+" (c)", false); w > 0 {
					x += w + 1
				}
			}
			if lbl := a.actionLabel("plugins.selectedLogs", "Logs", true); x+text.Width(lbl, 4)+2 <= maxRight {
				x += a.drawButton(x, curY, lbl, "plugins.selectedLogs", "Health and logs (l)", false) + 1
			}
			if lbl := a.actionLabel("plugins.selectedRemove", "Remove", true); x+text.Width(lbl, 4)+2 <= maxRight {
				a.drawButton(x, curY, lbl, "plugins.selectedRemove", "Remove local plugin files (d)", false)
			}
		case plugin.Quarantined, plugin.Starting, plugin.Restarting:
			if w := a.drawFittedButton(x, curY, maxRight, "plugins.selectedRestart", "Restart", "Restart", "Restart "+name+" and reset retry circuit (R)", false); w > 0 {
				x += w + 1
			}
			if lbl := a.actionLabel("plugins.selectedToggle", "Disable", true); x+text.Width(lbl, 4)+2 <= maxRight {
				x += a.drawButton(x, curY, lbl, "plugins.selectedToggle", "Disable "+name+" (e)", false) + 1
			}
			if lbl := a.actionLabel("plugins.selectedLogs", "Logs", true); x+text.Width(lbl, 4)+2 <= maxRight {
				a.drawButton(x, curY, lbl, "plugins.selectedLogs", "Health and logs (l)", false)
			}
		default: // Invalid
			if w := a.drawFittedButton(x, curY, maxRight, "plugins.selectedLogs", "Logs", "Logs", "Inspect manifest error (l)", false); w > 0 {
				x += w + 1
			}
			if w := a.drawFittedButton(x, curY, maxRight, "plugins.selectedRemove", "Remove", "Del", "Remove broken plugin files (d)", false); w > 0 {
				x += w + 1
			}
			if lbl := a.actionLabel("plugins.selectedToggle", "Disable", true); a.cfg.Plugins[sel.Entry.Manifest.ID].Enabled && x+text.Width(lbl, 4)+2 <= maxRight {
				a.drawButton(x, curY, lbl, "plugins.selectedToggle", "Disable configured plugin (e)", false)
			}
		}
		curY++
	}

	if len(visible) == 0 {
		if curY+1 < r.Y+r.H {
			a.put(r.X+1, curY+1, r.W-2, fitLabel("No matching plugins", r.W-2), a.muted)
		}
		if curY+2 < r.Y+r.H {
			a.put(r.X+1, curY+2, r.W-2, fitLabel("Press Esc to clear filter", r.W-2), a.muted)
		}
		return
	}

	// Reserve a bottom inspector / quick-commands drawer when height allows.
	listY := curY + 1
	if r.Y+r.H-curY < 6 {
		listY = curY
	}
	availH := max(0, r.Y+r.H-listY)
	drawerH := 0
	if hasSel && availH >= 10 {
		if sel.State == plugin.Ready || sel.State == plugin.Busy {
			cmds := pluginRunnableCommands(sel.Entry.Manifest)
			if len(cmds) > 0 {
				desired := 1 + min(len(cmds), 5)
				drawerH = min(desired, max(3, availH-4))
			} else if sel.Entry.Manifest.HasLanguageServers() {
				desired := 1 + min(len(sel.Entry.Manifest.LanguageServers), 4)
				drawerH = min(desired, max(3, availH-4))
			}
		} else {
			drawerH = min(5, max(4, availH-4))
		}
	}
	listH := max(0, availH-drawerH)
	rowStride := 3
	if listH < 6 {
		rowStride = 2
	}
	visibleSlots := max(1, (listH+rowStride-2)/rowStride)
	a.pluginListRect = rect{r.X, listY, r.W, listH}
	a.pluginListSlots = visibleSlots

	// Keep selected plugin scrolled into view.
	selPos := 0
	for i, idx := range visible {
		if idx == a.pluginSelected {
			selPos = i
			break
		}
	}
	if selPos < a.pluginTop {
		a.pluginTop = selPos
	}
	if selPos >= a.pluginTop+visibleSlots {
		a.pluginTop = selPos - visibleSlots + 1
	}
	maxTop := max(0, len(visible)-visibleSlots)
	a.pluginTop = max(0, min(a.pluginTop, maxTop))

	needScroll := len(visible) > visibleSlots && listH >= 2
	cardW := r.W
	if needScroll {
		cardW = max(1, r.W-1)
	}
	for pos, y := a.pluginTop, listY; pos < len(visible) && y+1 < listY+listH; pos, y = pos+1, y+rowStride {
		idx := visible[pos]
		s := a.pluginStatuses[idx]
		style := a.chrome
		if idx == a.pluginSelected {
			style = a.drawFileSelection(rect{r.X, y, cardW, 2}, a.focus == "plugins")
		}
		color := a.pluginStateColor(s.State)
		a.put(r.X+1, y, 1, "●", style.Foreground(color))

		// Right-aligned compact tags (command count / settings gear / wasm / LSP).
		rightTag := ""
		if s.Entry.Manifest.IsDeclarative() && s.Entry.Manifest.HasLanguageServers() {
			rightTag = "LSP"
			if len(s.Entry.Manifest.Settings) > 0 && s.Entry.Error == "" && cardW >= 24 {
				rightTag = "⚙ LSP"
			}
		} else if (s.State == plugin.Ready || s.State == plugin.Busy) && len(s.Entry.Manifest.Commands) > 0 {
			rightTag = fmt.Sprintf("▶%d", len(s.Entry.Manifest.Commands))
			if len(s.Entry.Manifest.Settings) > 0 && s.Entry.Error == "" && cardW >= 24 {
				rightTag = "⚙ " + rightTag
			}
		} else if len(s.Entry.Manifest.Settings) > 0 && s.Entry.Error == "" {
			rightTag = "⚙"
		} else if s.Entry.Manifest.IsWasm() {
			rightTag = "wasm"
		}
		nameLimit := cardW - 4
		if rightTag != "" && cardW >= 16 {
			tw := text.Width(rightTag, 4)
			if tw+8 <= cardW-4 {
				tagStyle := style.Foreground(a.colors.muted)
				if s.State == plugin.Ready || s.State == plugin.Busy {
					tagStyle = style.Foreground(a.accent.GetForeground())
				}
				a.put(r.X+cardW-1-tw, y, tw, rightTag, tagStyle)
				nameLimit = cardW - 5 - tw
			}
		}
		a.put(r.X+3, y, max(0, nameLimit), fitLabel(s.Entry.Manifest.Name, max(0, nameLimit)), style.Bold(true))

		meta := string(s.State) + " · " + s.Entry.Manifest.Version
		if s.State == plugin.Review {
			meta += " · changed"
		} else if s.Error != "" {
			meta += " · !"
		}
		a.put(r.X+3, y+1, max(0, cardW-4), fitLabel(meta, max(0, cardW-4)), style.Foreground(color))
		a.sideHits = append(a.sideHits, sideHit{rect: rect{r.X, y, cardW, 2}, Index: idx})
	}
	if needScroll {
		a.drawScrollTrack(rect{r.X, listY, r.W, listH}, a.pluginTop, visibleSlots, len(visible), a.chrome)
	}

	if drawerH > 0 && hasSel {
		a.drawSelectedPluginDrawer(rect{r.X, listY + listH, r.W, drawerH}, sel)
	}
}

func (a *App) drawSelectedPluginDrawer(r rect, sel plugin.Status) {
	if r.H <= 0 || r.W <= 2 {
		return
	}
	if sel.State == plugin.Ready || sel.State == plugin.Busy {
		cmds := pluginRunnableCommands(sel.Entry.Manifest)
		if len(cmds) == 0 && sel.Entry.Manifest.HasLanguageServers() {
			servers := sel.Entry.Manifest.LanguageServers
			a.sidebarGroup(r.Y, "LSP SERVERS", fmt.Sprint(len(servers)), 0)
			rows := r.H - 1
			for i := 0; i < min(len(servers), rows); i++ {
				ls := servers[i]
				y := r.Y + 1 + i
				key := pluginLSPServerKey(sel.Entry.Manifest.ID, ls.ID)
				stText, _, isErr := a.languageServerStateText(key)
				dotColor := a.colors.muted
				switch {
				case stText == "running":
					dotColor = a.colors.success
				case stText == "starting":
					dotColor = a.accent.GetForeground()
				case isErr:
					dotColor = a.colors.danger
				}
				a.put(r.X+1, y, 1, "●", a.chrome.Foreground(dotColor))
				label := fmt.Sprintf("%s (%s) · %s", ls.ID, formatLSPTargetPatterns(ls), stText)
				a.put(r.X+3, y, max(0, r.W-4), fitLabel(label, max(0, r.W-4)), a.chrome)
			}
			return
		}
		a.sidebarGroup(r.Y, "COMMANDS", fmt.Sprint(len(cmds)), 0)
		rows := r.H - 1
		if rows <= 0 {
			return
		}
		id := sel.Entry.Manifest.ID
		overflow := len(cmds) > rows
		shownCount := min(len(cmds), rows)
		if overflow && rows > 1 {
			shownCount = rows - 1
		}
		for i := 0; i < shownCount; i++ {
			c := cmds[i]
			y := r.Y + 1 + i
			hitKey := id + "/" + c.ID
			st := a.chrome
			if a.pluginCommandHover == hitKey {
				st = a.chrome.Background(a.colors.hover)
				a.fill(rect{r.X, y, r.W, 1}, st)
			}
			prefix := fmt.Sprintf("%d", i+1)
			icon := "▶"
			iconColor := a.colors.success
			if sel.Entry.Manifest.IsSettingsTest(c.ID) {
				icon = "⚙"
				iconColor = a.colors.muted
			}
			if i < 9 {
				a.put(r.X+1, y, 1, prefix, st.Foreground(a.colors.muted))
				a.put(r.X+3, y, 1, icon, st.Foreground(iconColor))
				a.put(r.X+5, y, max(0, r.W-6), fitLabel(c.Title, max(0, r.W-6)), st)
			} else {
				a.put(r.X+1, y, 1, icon, st.Foreground(iconColor))
				a.put(r.X+3, y, max(0, r.W-4), fitLabel(c.Title, max(0, r.W-4)), st)
			}
			a.pluginCommandHits = append(a.pluginCommandHits, pluginCommandHit{
				rect:      rect{r.X, y, r.W, 1},
				PluginID:  id,
				CommandID: c.ID,
				Title:     c.Title,
			})
		}
		if overflow && rows > 1 {
			moreY := r.Y + r.H - 1
			moreLabel := fmt.Sprintf("… +%d more (Enter)", len(cmds)-shownCount)
			a.put(r.X+1, moreY, r.W-2, fitLabel(moreLabel, r.W-2), a.chrome.Foreground(a.colors.muted))
			a.buttons = append(a.buttons, button{rect: rect{r.X, moreY, r.W, 1}, Command: "plugins.selectedDetails", Hint: "Open all actions and commands for " + sel.Entry.Manifest.Name})
		}
		return
	}

	// Non-ready plugin inspector drawer: permissions, description/error, and next step.
	a.sidebarGroup(r.Y, "DETAILS", string(sel.State), 0)
	y := r.Y + 1
	endY := r.Y + r.H
	if y < endY {
		runtimeTag := "sandbox"
		if sel.Entry.Manifest.IsWasm() {
			runtimeTag = "wasm"
		} else if sel.Entry.Manifest.IsDeclarative() {
			runtimeTag = "lsp"
		}
		permLine := pluginPermissionSummary(sel.Entry.Manifest) + " · " + runtimeTag
		a.put(r.X+1, y, r.W-2, fitLabel(permLine, r.W-2), a.chrome.Foreground(a.colors.muted))
		y++
	}
	if sel.Error != "" {
		for _, line := range wrapText(sel.Error, max(1, r.W-2)) {
			if y >= endY-1 {
				break
			}
			a.put(r.X+1, y, r.W-2, fitLabel(line, r.W-2), a.chrome.Foreground(a.colors.danger))
			y++
		}
	} else if sel.Entry.Manifest.Description != "" {
		for _, line := range wrapText(sel.Entry.Manifest.Description, max(1, r.W-2)) {
			if y >= endY-1 {
				break
			}
			a.put(r.X+1, y, r.W-2, fitLabel(line, r.W-2), a.chrome)
			y++
		}
	}
	if y < endY {
		actionHint := "e Enable · Enter Actions"
		switch sel.State {
		case plugin.Review:
			actionHint = "Changed · e Review"
		case plugin.Quarantined, plugin.Starting, plugin.Restarting:
			actionHint = "R Restart · l Logs"
		case plugin.Invalid:
			actionHint = "l Logs · d Remove"
		}
		a.put(r.X+1, endY-1, r.W-2, fitLabel(actionHint, r.W-2), a.chrome.Foreground(a.accent.GetForeground()))
	}
}

func (a *App) pluginStatusLabel() (string, bool) {
	ready, failed := 0, 0
	for _, s := range a.pluginStatuses {
		if s.State == plugin.Ready || s.State == plugin.Busy {
			ready++
		}
		if s.State == plugin.Invalid || s.State == plugin.Quarantined {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Sprintf("plugins !%d", failed), true
	}
	return fmt.Sprintf("plugins %d/%d", ready, len(a.pluginStatuses)), false
}
