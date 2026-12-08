package ui

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

const pluginStoreSplitMinWidth = 86

func parseSemver(v string) (major, minor, patch int, pre string, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	core, pre, _ := strings.Cut(v, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return 0, 0, 0, "", false
	}
	var err error
	if major, err = strconv.Atoi(parts[0]); err != nil || major < 0 {
		return 0, 0, 0, "", false
	}
	if minor, err = strconv.Atoi(parts[1]); err != nil || minor < 0 {
		return 0, 0, 0, "", false
	}
	if patch, err = strconv.Atoi(parts[2]); err != nil || patch < 0 {
		return 0, 0, 0, "", false
	}
	return major, minor, patch, pre, true
}

func compareSemver(a, b string) int {
	amaj, amin, apat, apre, aok := parseSemver(a)
	bmaj, bmin, bpat, bpre, bok := parseSemver(b)
	if !aok || !bok {
		return strings.Compare(a, b)
	}
	if amaj != bmaj {
		return cmp.Compare(amaj, bmaj)
	}
	if amin != bmin {
		return cmp.Compare(amin, bmin)
	}
	if apat != bpat {
		return cmp.Compare(apat, bpat)
	}
	if apre == bpre {
		return 0
	}
	if apre == "" {
		return 1
	}
	if bpre == "" {
		return -1
	}
	ap, bp := strings.Split(apre, "."), strings.Split(bpre, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		if ap[i] == bp[i] {
			continue
		}
		an, aerr := strconv.Atoi(ap[i])
		bn, berr := strconv.Atoi(bp[i])
		switch {
		case aerr == nil && berr == nil:
			return cmp.Compare(an, bn)
		case aerr == nil:
			return -1
		case berr == nil:
			return 1
		default:
			return strings.Compare(ap[i], bp[i])
		}
	}
	return cmp.Compare(len(ap), len(bp))
}

func storeHasUpdate(installedVersion, storeVersion string) bool {
	if strings.TrimSpace(installedVersion) == "" || strings.TrimSpace(storeVersion) == "" {
		return false
	}
	return compareSemver(storeVersion, installedVersion) > 0
}

func storePluginHasUpdate(installedVersion string, p plugin.StorePlugin) bool {
	return storeHasUpdate(installedVersion, p.Version) && p.SupportsCurrentPlatform()
}

func pluginInstalledOnDisk(status plugin.Status) bool {
	if status.State != plugin.Invalid {
		return true
	}
	if status.Entry.Directory == "" {
		return false
	}
	_, err := os.Lstat(status.Entry.Directory)
	return err == nil
}

type pluginStoreTab struct {
	ID    string // "all", "available", "installed", "updates"
	Label string
	Rect  rect
}

type pluginStoreAction struct {
	ID       string // "install", "update", "manage", "proxy", "refresh"
	Label    string
	Primary  bool
	Active   bool
	Disabled bool
	Rect     rect
}

type pluginStoreModal struct {
	baseModalContent
	Filter      string
	Tabs        []pluginStoreTab
	Actions     []pluginStoreAction
	DetailRect  rect
	DetailTop   int
	DetailLines int
	Error       string
	Plugins     map[string]plugin.StorePlugin
	Installed   map[string]plugin.Status
	Counts      struct {
		All       int
		Available int
		Installed int
		Updates   int
	}
}

func (s *pluginStoreModal) ResetFrameGeometry() {
	s.Tabs = nil
	s.Actions = nil
	s.DetailRect = rect{}
}

func (s *pluginStoreModal) Layout(_ *App, m *modal, w, h int) modalLayout {
	if m.Compact || w < pluginStoreSplitMinWidth {
		return modalLayout{}
	}
	l := computeSplitModalLayout(w, h, 34, 44, 6)
	s.DetailRect = l.RightRect
	return l
}

func (s *pluginStoreModal) RenderHeader(a *App, m *modal, box rect, contentY, leftTextW int, border tcell.Style) int {
	if contentY-1 < box.Y+box.H-3 {
		a.drawPluginStoreTabs(m, rect{box.X + 2, contentY - 1, leftTextW, 1})
		if box.H >= 16 && contentY < box.Y+box.H-3 {
			a.put(box.X+2, contentY, leftTextW, strings.Repeat("─", max(0, leftTextW)), border)
			contentY++
		}
	}
	return contentY
}

func (s *pluginStoreModal) SelectionStyle(a *App, _ *modal, row rect) (tcell.Style, bool) {
	return a.drawFileSelection(row, true), true
}

func (s *pluginStoreModal) FormatRowDetail(a *App, _ *modal, it item, _ bool, rowStyle tcell.Style) (string, tcell.Style, bool) {
	detailStyle := rowStyle.Foreground(a.colors.muted)
	switch it.BadgeKind {
	case "ready":
		detailStyle = rowStyle.Foreground(a.colors.success)
	case "update":
		detailStyle = rowStyle.Foreground(a.colors.warning)
	}
	return it.Detail, detailStyle, true
}

func (s *pluginStoreModal) EmptyText(m *modal) (string, bool) {
	if m.Empty != "" {
		return m.Empty, true
	}
	return "No matches", true
}

func (s *pluginStoreModal) RenderRightPane(a *App, m *modal, area rect) {
	a.drawPluginStorePreview(m, area)
}

func (s *pluginStoreModal) HandleKey(a *App, m *modal, e *tcell.EventKey, name string) bool {
	return a.pluginStoreKey(m, e, name)
}

func (s *pluginStoreModal) HandleMouse(a *App, m *modal, x, y int, fresh bool, wheel int) bool {
	return a.pluginStoreMouse(m, x, y, fresh, wheel)
}

func (s *pluginStoreModal) OnSelectionChanged(_ *App, _ *modal, changed bool) {
	if changed {
		s.DetailTop = 0
	}
}

func (a *App) pluginStoreSplitActive(m *modal, w int) bool {
	return m != nil && m.pluginStore() != nil && !m.Compact && w >= pluginStoreSplitMinWidth
}

func (a *App) pluginStoreClient() plugin.Store {
	return plugin.Store{Client: a.pluginStoreHTTP, UseGHProxy: a.cfg.PluginUseGHProxy}
}

func (a *App) storeUpdateForPlugin(id, installedVersion string) (plugin.StorePlugin, bool) {
	for _, p := range a.pluginCatalog {
		if p.ID == id && storePluginHasUpdate(installedVersion, p) {
			return p, true
		}
	}
	return plugin.StorePlugin{}, false
}

func (a *App) openPluginStore() {
	if a.pluginStoreCancel != nil {
		a.pluginStoreCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.pluginStoreCancel = cancel
	a.pluginStoreGeneration++
	generation := a.pluginStoreGeneration
	a.pluginStoreLoading = true
	a.pluginStoreError = ""
	source := a.cfg.PluginCatalogURL
	if source == "" {
		source = plugin.DefaultCatalogURL
	}
	store := a.pluginStoreClient()
	a.showPluginStore()
	a.notify("Loading plugins from GitHub…")
	go func() {
		defer cancel()
		catalog, err := store.Fetch(ctx, source)
		a.post(func() {
			if generation != a.pluginStoreGeneration {
				return
			}
			a.pluginStoreLoading = false
			a.pluginStoreCancel = nil
			ownModal := modalKindOf(a.modal) == modalKindPluginStore
			if err != nil {
				a.pluginStoreError = err.Error()
				if ownModal {
					a.modal.Subtitle = "Download failed · toggle gh-proxy or refresh to retry"
					if st := a.modal.pluginStore(); st != nil {
						st.Error = err.Error()
					}
				}
				a.notify("Plugin store: " + err.Error())
				return
			}
			a.pluginStoreError = ""
			a.pluginCatalog = append([]plugin.StorePlugin{}, catalog.Plugins...)
			if !ownModal {
				a.notify("Store loaded; F1 → Plugins: Show Store")
				return
			}
			input := a.modal.Input
			a.showPluginStore()
			a.modal.Input = input
			a.modal.Cursor = len(input)
			a.filterModal()
		})
	}()
}

func (a *App) togglePluginProxy(after func()) {
	enabled := !a.cfg.PluginUseGHProxy
	if a.cfg.FilePath != "" {
		if err := config.SavePluginProxy(a.cfg.FilePath, enabled); err != nil {
			a.showError(err)
			return
		}
	}
	a.cfg.PluginUseGHProxy = enabled
	if after != nil {
		after()
	}
}

func (a *App) pluginProxyItem(after func()) item {
	check := "[ ]"
	if a.cfg.PluginUseGHProxy {
		check = "[x]"
	}
	return item{
		Label:     check + " Use gh-proxy for downloads",
		Detail:    "gh-proxy.com · catalog and packages",
		Search:    "gh-proxy proxy mirror download",
		Badge:     "⇄",
		BadgeKind: "muted",
		Action:    func() { a.togglePluginProxy(after) },
	}
}

func (a *App) showPluginStore() {
	if a.pluginCatalog == nil && !a.pluginStoreLoading {
		a.openPluginStore()
		return
	}
	filter := a.pluginStoreFilter
	if filter == "" {
		filter = "all"
	}
	installedPlugins := a.plugins.Snapshot()
	installedMap := make(map[string]plugin.Status, len(installedPlugins))
	for _, s := range installedPlugins {
		if !pluginInstalledOnDisk(s) {
			continue
		}
		installedMap[s.Entry.Manifest.ID] = s
	}
	storeState := &pluginStoreModal{
		Filter:    filter,
		Error:     a.pluginStoreError,
		Plugins:   make(map[string]plugin.StorePlugin, len(a.pluginCatalog)),
		Installed: installedMap,
	}
	for _, p := range a.pluginCatalog {
		storeState.Plugins[p.ID] = p
		storeState.Counts.All++
		if inst, ok := installedMap[p.ID]; ok {
			storeState.Counts.Installed++
			if storePluginHasUpdate(inst.Entry.Manifest.Version, p) {
				storeState.Counts.Updates++
			}
		} else {
			storeState.Counts.Available++
		}
	}
	if storeState.Filter == "updates" && storeState.Counts.Updates == 0 {
		storeState.Filter = "all"
		a.pluginStoreFilter = "all"
	}

	items := make([]item, 0, len(a.pluginCatalog)+2)
	for _, p := range a.pluginCatalog {
		pluginEntry := p
		inst, isInstalled := installedMap[p.ID]
		switch storeState.Filter {
		case "available":
			if isInstalled {
				continue
			}
		case "installed":
			if !isInstalled {
				continue
			}
		case "updates":
			if !isInstalled || !storePluginHasUpdate(inst.Entry.Manifest.Version, p) {
				continue
			}
		}
		badge, badgeKind := "◇", "available"
		detail := "v" + p.Version + " · " + p.Author
		if isInstalled {
			if inst.Entry.Manifest.Version == "" {
				badge, badgeKind = "!", "danger"
				detail = fmt.Sprintf("Installed (%s)", inst.State)
			} else if storePluginHasUpdate(inst.Entry.Manifest.Version, p) {
				badge, badgeKind = "↑", "update"
				detail = "Installed " + inst.Entry.Manifest.Version + " ↑"
			} else {
				badge, badgeKind = "●", "ready"
				detail = "Installed " + inst.Entry.Manifest.Version
			}
		}
		items = append(items, item{
			Label:     p.Name,
			Detail:    detail,
			Search:    p.ID + " " + p.Author + " " + p.EffectiveRuntime() + " " + p.Description,
			Badge:     badge,
			BadgeKind: badgeKind,
			Path:      p.ID,
			Action:    func() { a.storePluginDetails(pluginEntry) },
		})
	}
	if storeState.Filter == "all" || len(a.pluginCatalog) == 0 {
		proxyItem := a.pluginProxyItem(a.openPluginStore)
		proxyItem.Detail = "mirror"
		items = append(items,
			proxyItem,
			item{
				Label:     "Refresh GitHub catalog",
				Detail:    "reload",
				Search:    "refresh reload github catalog",
				Badge:     "↻",
				BadgeKind: "muted",
				Action:    a.openPluginStore,
			},
		)
	}

	subtitle := fmt.Sprintf("GitHub · %d plugins", storeState.Counts.All)
	if storeState.Counts.Installed > 0 {
		subtitle += fmt.Sprintf(" · %d installed", storeState.Counts.Installed)
	}
	if storeState.Counts.Updates > 0 {
		subtitle += fmt.Sprintf(" · %d upd", storeState.Counts.Updates)
	}
	if a.cfg.PluginUseGHProxy {
		subtitle += " · proxy"
	}
	if a.pluginStoreLoading {
		subtitle = "Loading catalog… · gh-proxy can be toggled below"
	} else if a.pluginStoreError != "" {
		subtitle = "Download failed · toggle gh-proxy or refresh to retry"
	}
	empty := "No matching plugins"
	switch storeState.Filter {
	case "available":
		empty = "All store plugins are already installed"
	case "installed":
		empty = "No store plugins installed yet"
	case "updates":
		empty = "All installed store plugins are up to date"
	}
	storeState.kind = modalKindPluginStore
	a.setModal(&modal{
		Title:        "Plugin Store",
		Subtitle:     subtitle,
		Items:        items,
		InputEnabled: true,
		Filter:       true,
		Placeholder:  "Search name, author, description…",
		Empty:        empty,
		Hint:         "↑/↓ select · Enter details · Tab filter · Ctrl+D install/update · Ctrl+G proxy · Ctrl+R refresh · Esc close",
		Content:      storeState,
	})
}

func (a *App) refreshOpenPluginStore() {
	if a.modal.pluginStore() == nil {
		return
	}
	input := a.modal.Input
	cursor := a.modal.Cursor
	selectedID := ""
	if p, ok := a.selectedStorePlugin(a.modal); ok {
		selectedID = p.ID
	}
	a.showPluginStore()
	if a.modal == nil {
		return
	}
	a.modal.Input = input
	a.modal.Cursor = min(cursor, len(input))
	a.filterModal()
	if selectedID != "" {
		for i, it := range a.modal.Visible {
			if it.Path == selectedID {
				a.modal.Selected = i
				break
			}
		}
	}
}

func (a *App) setPluginStoreFilter(filter string) {
	if a.modal.pluginStore() == nil {
		return
	}
	input := a.modal.Input
	cursor := a.modal.Cursor
	a.pluginStoreFilter = filter
	a.showPluginStore()
	if a.modal != nil {
		a.modal.Input = input
		a.modal.Cursor = min(cursor, len(input))
		a.filterModal()
	}
}

func (a *App) cyclePluginStoreFilter(m *modal, dir int) {
	st := m.pluginStore()
	if st == nil {
		return
	}
	order := []string{"all", "available", "installed"}
	if st.Counts.Updates > 0 {
		order = append(order, "updates")
	}
	idx := 0
	for i, id := range order {
		if id == st.Filter {
			idx = i
			break
		}
	}
	next := order[(idx+dir+len(order))%len(order)]
	a.setPluginStoreFilter(next)
}

func (a *App) selectedStorePlugin(m *modal) (plugin.StorePlugin, bool) {
	st := m.pluginStore()
	if st == nil || m.Selected < 0 || m.Selected >= len(m.Visible) {
		return plugin.StorePlugin{}, false
	}
	id := m.Visible[m.Selected].Path
	if id == "" {
		return plugin.StorePlugin{}, false
	}
	p, ok := st.Plugins[id]
	return p, ok
}

func (a *App) openInstalledPluginFromStore(id string) {
	a.closeModal(true)
	a.setPluginFilter("")
	a.pluginSelectID = id
	a.showSidebar("Plugins")
	a.updatePluginCommands()
	a.pluginDetails()
}

func (a *App) triggerStorePrimaryAction(m *modal) {
	p, ok := a.selectedStorePlugin(m)
	if !ok {
		return
	}
	st := m.pluginStore()
	if st == nil {
		return
	}
	if inst, installed := st.Installed[p.ID]; installed {
		if storePluginHasUpdate(inst.Entry.Manifest.Version, p) {
			if a.pluginStoreInstalling {
				a.notify("A store operation is already in progress")
				return
			}
			a.closeModal(true)
			a.updateStorePlugin(p, inst.Entry.Manifest.Version)
			return
		}
		if storeHasUpdate(inst.Entry.Manifest.Version, p.Version) && !p.SupportsCurrentPlatform() {
			a.notify(fmt.Sprintf("%s %s has no package for %s/%s", p.Name, p.Version, runtime.GOOS, runtime.GOARCH))
			return
		}
		a.openInstalledPluginFromStore(p.ID)
		return
	}
	if !p.SupportsCurrentPlatform() {
		a.notify(fmt.Sprintf("%s has no package for %s/%s", p.Name, runtime.GOOS, runtime.GOARCH))
		return
	}
	if a.pluginStoreInstalling {
		a.notify("A store operation is already in progress")
		return
	}
	a.closeModal(true)
	a.installStorePlugin(p)
}

func (a *App) pluginStoreKey(m *modal, _ *tcell.EventKey, name string) bool {
	st := m.pluginStore()
	if st == nil {
		return false
	}
	switch name {
	case "tab":
		a.cyclePluginStoreFilter(m, 1)
		return true
	case "shift+tab":
		a.cyclePluginStoreFilter(m, -1)
		return true
	case "ctrl+d", "alt+i":
		a.triggerStorePrimaryAction(m)
		return true
	case "ctrl+g":
		a.togglePluginProxy(a.openPluginStore)
		return true
	case "ctrl+r":
		a.openPluginStore()
		return true
	case "ctrl+up":
		if st.DetailRect.H > 0 {
			st.DetailTop = max(0, st.DetailTop-1)
			return true
		}
	case "ctrl+down":
		if st.DetailRect.H > 0 {
			maxTop := max(0, st.DetailLines-max(1, st.DetailRect.H-5))
			st.DetailTop = min(maxTop, st.DetailTop+1)
			return true
		}
	case "up", "down", "pageup", "pagedown":
		st.DetailTop = 0
	}
	return false
}

func (a *App) pluginStoreMouse(m *modal, x, y int, fresh bool, wheel int) bool {
	s := m.pluginStore()
	if s == nil {
		return false
	}
	if wheel != 0 && s.DetailRect.contains(x, y) {
		bodyH := max(1, s.DetailRect.H-5)
		maxTop := max(0, s.DetailLines-bodyH)
		s.DetailTop = max(0, min(maxTop, s.DetailTop+wheel))
		return true
	}
	if !fresh {
		return false
	}
	for _, tab := range s.Tabs {
		if tab.Rect.contains(x, y) {
			a.setPluginStoreFilter(tab.ID)
			return true
		}
	}
	for _, act := range s.Actions {
		if act.Rect.contains(x, y) {
			if act.Disabled {
				return true
			}
			switch act.ID {
			case "install", "update":
				a.triggerStorePrimaryAction(m)
			case "manage":
				if p, ok := a.selectedStorePlugin(m); ok {
					a.openInstalledPluginFromStore(p.ID)
				}
			case "proxy":
				a.togglePluginProxy(a.openPluginStore)
			case "refresh":
				a.openPluginStore()
			}
			return true
		}
	}
	// In two-pane mode, clicking a different plugin selects and previews it;
	// clicking the already-selected plugin or a utility row activates it.
	if s.DetailRect.W > 0 {
		listRight := a.modalRect.X + a.modalRect.W - 1
		if m.ListW > 0 {
			listRight = a.modalRect.X + m.ListW
		}
		if x > a.modalRect.X && x < listRight && y >= m.ListY && y < m.ListY+m.ListH {
			idx := y - m.ListY + m.Top
			if idx >= 0 && idx < len(m.Visible) {
				if m.Visible[idx].Path != "" && idx != m.Selected {
					m.Selected = idx
					s.DetailTop = 0
					return true
				}
			}
		}
	}
	return false
}

func (a *App) drawPluginStoreTabs(m *modal, r rect) {
	s := m.pluginStore()
	if s == nil || r.W <= 4 || r.H <= 0 {
		return
	}
	s.Tabs = nil
	tabs := []struct {
		id    string
		label string
	}{
		{"all", fmt.Sprintf("All %d", s.Counts.All)},
		{"available", fmt.Sprintf("Avail %d", s.Counts.Available)},
		{"installed", fmt.Sprintf("Inst %d", s.Counts.Installed)},
	}
	if s.Counts.Updates > 0 {
		tabs = append(tabs, struct {
			id    string
			label string
		}{"updates", fmt.Sprintf("Upd %d", s.Counts.Updates)})
	}
	x := r.X
	end := r.X + r.W
	for _, t := range tabs {
		pill := " " + t.label + " "
		w := text.Width(pill, 4)
		if x+w > end {
			break
		}
		st := a.chrome.Background(a.colors.raised).Foreground(a.colors.muted)
		if s.Filter == t.id {
			st = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
			if a.usesTerminalPalette() {
				st = a.accent.Reverse(true).Bold(true)
			}
		}
		tabRect := rect{x, r.Y, w, 1}
		a.fill(tabRect, st)
		a.put(x, r.Y, w, pill, st)
		s.Tabs = append(s.Tabs, pluginStoreTab{ID: t.id, Label: t.label, Rect: tabRect})
		x += w + 1
	}
}

func (a *App) drawStoreActionButton(r rect, label string, primary, active, disabled bool) {
	st := a.base.Background(a.colors.raised)
	if primary {
		st = st.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
		if a.usesTerminalPalette() {
			st = a.accent.Reverse(true).Bold(true)
		}
	} else if active {
		st = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
	}
	if disabled {
		st = a.chrome.Foreground(a.colors.disabled)
	}
	a.fill(r, st)
	a.put(r.X+1, r.Y, max(0, r.W-2), label, st.Bold(!disabled))
	if !disabled && r.W >= 3 {
		a.put(r.X, r.Y, 1, "▏", st.Foreground(mix(st.GetBackground(), a.base.GetForeground(), 26)))
		a.put(r.X+r.W-1, r.Y, 1, "▕", st.Foreground(a.colors.shadow))
	}
}

func shortSHA256(digest string) string {
	if len(digest) <= 20 {
		return digest
	}
	return digest[:12] + "…" + digest[len(digest)-8:]
}

func shortRepoLabel(repo string) string {
	repo = strings.TrimPrefix(repo, "https://")
	repo = strings.TrimPrefix(repo, "http://")
	return repo
}

func (a *App) drawPluginStorePreview(m *modal, r rect) {
	s := m.pluginStore()
	if s == nil || r.W <= 4 || r.H <= 2 {
		return
	}
	s.Actions = nil
	s.DetailLines = 0
	a.fill(r, a.base)

	type detailLine struct {
		key   string
		value string
		meta  bool
		style tcell.Style
	}
	var lines []detailLine
	p, hasPlugin := a.selectedStorePlugin(m)

	// Top showcase header band.
	headerStyle := a.chrome.Background(a.colors.inset)
	a.fill(rect{r.X, r.Y, r.W, 1}, headerStyle)

	if hasPlugin {
		inst, installed := s.Installed[p.ID]
		verPill := " v" + p.Version + " "
		verW := text.Width(verPill, 4)
		titleMax := max(0, r.W-3-verW)
		icon := a.actionIcon("plugins.store", "Store")
		if icon == "" {
			icon = "◇"
		}
		headerTitle := iconWithLabel(icon, p.Name)
		a.put(r.X+1, r.Y, titleMax, fitLabel(headerTitle, titleMax), headerStyle.Foreground(a.accent.GetForeground()).Bold(true))
		if verW < r.W-4 {
			a.put(r.X+r.W-1-verW, r.Y, verW, verPill, headerStyle.Background(a.colors.raised).Foreground(a.base.GetForeground()).Bold(true))
		}

		// Status banner on r.Y+1.
		supported := p.SupportsCurrentPlatform()
		statusText := "◇ Available from GitHub · SHA-256 verified"
		statusStyle := a.base.Foreground(a.colors.info)
		if !supported {
			if installed && inst.Entry.Manifest.Version != "" && storeHasUpdate(inst.Entry.Manifest.Version, p.Version) {
				statusText = fmt.Sprintf("● Installed %s · Store %s unavailable for %s/%s", inst.Entry.Manifest.Version, p.Version, runtime.GOOS, runtime.GOARCH)
				statusStyle = a.base.Foreground(a.colors.warning).Bold(true)
			} else {
				statusText = fmt.Sprintf("✕ Unavailable for %s/%s", runtime.GOOS, runtime.GOARCH)
				statusStyle = a.base.Foreground(a.colors.danger).Bold(true)
			}
		} else if a.pluginStoreInstalling && a.pluginStoreInstallingID == p.ID {
			if installed {
				statusText = "◌ Downloading update and verifying SHA-256…"
			} else {
				statusText = "◌ Downloading and verifying SHA-256…"
			}
			statusStyle = a.accent.Bold(true)
		} else if installed {
			if inst.Entry.Manifest.Version == "" {
				statusText = fmt.Sprintf("● Installed (%s) · open Manage to inspect or remove", inst.State)
				statusStyle = a.base.Foreground(a.pluginStateColor(inst.State)).Bold(true)
			} else if storePluginHasUpdate(inst.Entry.Manifest.Version, p) {
				statusText = fmt.Sprintf("↑ Update available · Installed %s → Store %s", inst.Entry.Manifest.Version, p.Version)
				statusStyle = a.base.Foreground(a.colors.warning).Bold(true)
			} else if compareSemver(inst.Entry.Manifest.Version, p.Version) > 0 {
				statusText = fmt.Sprintf("● Installed %s (newer than Store %s) · State: %s", inst.Entry.Manifest.Version, p.Version, inst.State)
				statusStyle = a.base.Foreground(a.pluginStateColor(inst.State)).Bold(true)
			} else {
				statusText = fmt.Sprintf("● Installed %s · State: %s", inst.Entry.Manifest.Version, inst.State)
				statusStyle = a.base.Foreground(a.pluginStateColor(inst.State)).Bold(true)
			}
		}
		if r.H > 2 {
			a.put(r.X+1, r.Y+1, r.W-2, fitLabel(statusText, r.W-2), statusStyle)
		}
		if r.H > 3 {
			a.put(r.X+1, r.Y+2, r.W-2, strings.Repeat("─", max(0, r.W-2)), a.base.Foreground(a.colors.border))
		}

		// Wrapped description + structured metadata table.
		descW := max(1, r.W-3)
		for _, dl := range wrapText(p.Description, descW) {
			lines = append(lines, detailLine{value: dl, style: a.base})
		}
		lines = append(lines, detailLine{style: a.base})

		metaW := max(1, r.W-14)
		addMeta := func(key, val string, st tcell.Style) {
			if val == "" {
				return
			}
			wrapped := wrapText(val, metaW)
			for i, wline := range wrapped {
				k := ""
				if i == 0 {
					k = key
				}
				lines = append(lines, detailLine{key: k, value: wline, meta: true, style: st})
			}
		}
		addMeta("Author", p.Author, a.base)
		addMeta("ID", p.ID, a.muted)
		addMeta("Runtime", p.EffectiveRuntime(), a.base)
		if plats := p.SupportedPlatforms(); len(plats) > 0 {
			addMeta("Platforms", strings.Join(plats, ", "), a.muted)
		}
		addMeta("Source", shortRepoLabel(p.Repository), a.base.Foreground(a.colors.info))
		if sha := p.CurrentSHA256(); sha != "" {
			addMeta("SHA-256", shortSHA256(sha), a.muted)
		}
		if installed {
			localMeta := string(inst.State)
			if inst.Entry.Manifest.Version != "" {
				localMeta = fmt.Sprintf("v%s · %s", inst.Entry.Manifest.Version, inst.State)
			}
			addMeta("Local", localMeta, a.base.Foreground(a.pluginStateColor(inst.State)))
			if len(inst.Entry.Manifest.Permissions) > 0 {
				addMeta("Perms", pluginPermissionSummary(inst.Entry.Manifest), a.muted)
			}
			if len(inst.Entry.Manifest.Commands) > 0 {
				var names []string
				for _, c := range inst.Entry.Manifest.Commands {
					names = append(names, c.Title)
				}
				addMeta("Commands", strings.Join(names, " · "), a.muted)
			}
			if len(inst.Entry.Manifest.LanguageServers) > 0 {
				var servers []string
				for _, ls := range inst.Entry.Manifest.LanguageServers {
					servers = append(servers, fmt.Sprintf("%s (%s) → %s", ls.ID, formatLSPTargetPatterns(ls), ls.Command))
				}
				addMeta("LSP", strings.Join(servers, " · "), a.muted)
			}
		}
		lines = append(lines, detailLine{style: a.base})
		securityNote := "Installs disabled; review local code and permissions before enabling."
		if installed && storePluginHasUpdate(inst.Entry.Manifest.Version, p) {
			securityNote = "Verifies SHA-256 first; keeps settings; review permissions before enabling."
		}
		addMeta("Security", securityNote, a.muted)
	} else {
		// Store overview / connection card when a utility row is highlighted or catalog is empty.
		a.put(r.X+1, r.Y, r.W-2, fitLabel("⊞ GitHub Plugin Marketplace", r.W-2), headerStyle.Foreground(a.accent.GetForeground()).Bold(true))
		statusText := fmt.Sprintf("● Connected · %d plugin(s) · %d installed", s.Counts.All, s.Counts.Installed)
		statusStyle := a.base.Foreground(a.colors.success).Bold(true)
		if a.pluginStoreLoading {
			statusText = "◌ Fetching plugin catalog from GitHub…"
			statusStyle = a.accent.Bold(true)
		} else if s.Error != "" {
			statusText = "✕ Catalog download failed"
			statusStyle = a.base.Foreground(a.colors.danger).Bold(true)
		}
		if r.H > 2 {
			a.put(r.X+1, r.Y+1, r.W-2, fitLabel(statusText, r.W-2), statusStyle)
		}
		if r.H > 3 {
			a.put(r.X+1, r.Y+2, r.W-2, strings.Repeat("─", max(0, r.W-2)), a.base.Foreground(a.colors.border))
		}
		descW := max(1, r.W-3)
		if s.Error != "" {
			for _, dl := range wrapText(s.Error, descW) {
				lines = append(lines, detailLine{value: dl, style: a.base.Foreground(a.colors.danger)})
			}
			lines = append(lines, detailLine{style: a.base})
			for _, dl := range wrapText("Tip: Toggle gh-proxy (Ctrl+G) if GitHub is slow or unreachable, then press Refresh (Ctrl+R).", descW) {
				lines = append(lines, detailLine{value: dl, style: a.muted})
			}
		} else {
			for _, dl := range wrapText("Browse verified community and official extensions hosted on GitHub. Every package is checked against its SHA-256 digest before extraction.", descW) {
				lines = append(lines, detailLine{value: dl, style: a.base})
			}
		}
		lines = append(lines, detailLine{style: a.base})
		route := "Direct HTTPS (GitHub)"
		if a.cfg.PluginUseGHProxy {
			route = "gh-proxy.com mirror (enabled)"
		}
		source := a.cfg.PluginCatalogURL
		if source == "" {
			source = plugin.DefaultCatalogURL
		}
		metaW := max(1, r.W-14)
		for _, pair := range []struct {
			k, v string
			st   tcell.Style
		}{
			{"Route", route, a.base.Foreground(a.accent.GetForeground())},
			{"Catalog", shortRepoLabel(source), a.muted},
			{"Security", "All downloaded plugins remain disabled until you review permissions.", a.muted},
		} {
			for i, wl := range wrapText(pair.v, metaW) {
				k := ""
				if i == 0 {
					k = pair.k
				}
				lines = append(lines, detailLine{key: k, value: wl, meta: true, style: pair.st})
			}
		}
	}

	// Render scrollable detail body between r.Y+3 and actionRow-1.
	bodyY := r.Y + 3
	actionRow := r.Y + r.H - 1
	bodyH := max(0, actionRow-bodyY-1)
	s.DetailLines = len(lines)
	if bodyH > 0 {
		s.DetailTop = max(0, min(s.DetailTop, max(0, len(lines)-bodyH)))
		textW := r.W - 2
		needScroll := len(lines) > bodyH
		if needScroll {
			textW = max(1, r.W-3)
		}
		for i := 0; i < bodyH && i+s.DetailTop < len(lines); i++ {
			dl := lines[i+s.DetailTop]
			y := bodyY + i
			if dl.key != "" {
				a.put(r.X+1, y, min(9, textW), fitLabel(dl.key, 9), a.muted.Bold(true))
				if textW > 10 {
					a.put(r.X+11, y, textW-10, fitLabel(dl.value, textW-10), dl.style)
				}
			} else if dl.value != "" {
				col := r.X + 1
				w := textW
				// Indent continuation lines of metadata rows.
				if dl.meta {
					col = r.X + 11
					w = max(0, textW-10)
				}
				a.put(col, y, w, fitLabel(dl.value, w), dl.style)
			}
		}
		if needScroll {
			a.drawScrollTrack(rect{r.X, bodyY, r.W, bodyH}, s.DetailTop, bodyH, len(lines), a.base)
		}
	}

	// Bottom interactive action bar inside the right showcase pane.
	if actionRow > bodyY {
		a.put(r.X+1, actionRow-1, r.W-2, strings.Repeat("─", max(0, r.W-2)), a.base.Foreground(a.colors.border))
		var buttons []pluginStoreAction
		if hasPlugin {
			supported := p.SupportsCurrentPlatform()
			if inst, installed := s.Installed[p.ID]; installed {
				if storeHasUpdate(inst.Entry.Manifest.Version, p.Version) {
					lbl := "Update"
					if !supported {
						lbl = "Unavailable"
					} else if a.pluginStoreInstalling && a.pluginStoreInstallingID == p.ID {
						lbl = "Updating…"
					}
					buttons = append(buttons,
						pluginStoreAction{ID: "update", Label: lbl, Primary: supported, Disabled: a.pluginStoreInstalling || !supported},
						pluginStoreAction{ID: "manage", Label: "Manage", Primary: !supported},
					)
				} else {
					buttons = append(buttons, pluginStoreAction{ID: "manage", Label: "Manage", Primary: true})
				}
			} else {
				lbl := "Install"
				if !supported {
					lbl = "Unavailable"
				} else if a.pluginStoreInstalling && a.pluginStoreInstallingID == p.ID {
					lbl = "Installing…"
				}
				buttons = append(buttons, pluginStoreAction{ID: "install", Label: lbl, Primary: supported, Disabled: a.pluginStoreInstalling || !supported})
			}
		}
		proxyLbl := "Proxy: Off"
		if a.cfg.PluginUseGHProxy {
			proxyLbl = "Proxy: On"
		}
		buttons = append(buttons,
			pluginStoreAction{ID: "proxy", Label: proxyLbl, Active: a.cfg.PluginUseGHProxy},
			pluginStoreAction{ID: "refresh", Label: "Refresh", Disabled: a.pluginStoreLoading},
		)
		x := r.X + 1
		end := r.X + r.W - 1
		for _, btn := range buttons {
			bw := text.Width(btn.Label, 4) + 2
			if x+bw > end {
				break
			}
			btn.Rect = rect{x, actionRow, bw, 1}
			a.drawStoreActionButton(btn.Rect, btn.Label, btn.Primary, btn.Active, btn.Disabled)
			s.Actions = append(s.Actions, btn)
			x += bw + 1
		}
	}
}

func (a *App) storePluginDetails(p plugin.StorePlugin) {
	items := []item{}
	var inst plugin.Status
	installed := false
	for _, s := range a.plugins.Snapshot() {
		if s.Entry.Manifest.ID == p.ID && pluginInstalledOnDisk(s) {
			inst = s
			installed = true
			break
		}
	}
	hasUpdate := installed && storePluginHasUpdate(inst.Entry.Manifest.Version, p)
	supported := p.SupportsCurrentPlatform()
	if !installed {
		if supported {
			items = append(items, item{Label: "Install from GitHub", Detail: "download and verify; remains disabled", Badge: "↓", BadgeKind: "ready", Action: func() { a.installStorePlugin(p) }})
		}
	} else {
		if hasUpdate {
			items = append(items, item{
				Label:     "Update to " + p.Version + " from GitHub",
				Detail:    "verify SHA-256, replace safely, keep settings, review before enabling",
				Badge:     "↑",
				BadgeKind: "update",
				Action:    func() { a.updateStorePlugin(p, inst.Entry.Manifest.Version) },
			})
		}
		items = append(items, item{Label: "Manage installed plugin", Detail: "view commands, settings, logs or remove", Badge: "◇", BadgeKind: "accent", Action: func() {
			a.openInstalledPluginFromStore(p.ID)
		}})
	}
	items = append(items, a.pluginProxyItem(func() { a.storePluginDetails(p) }), item{Label: "Back to store", Badge: "←", BadgeKind: "muted", Action: a.showPluginStore})
	a.choose(p.Name+" · "+p.Version, items)
	a.modal.AutoHeight = true
	statusLine := "Status: Not installed"
	if !supported {
		statusLine = fmt.Sprintf("Status: Unavailable for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if installed {
		if inst.Entry.Manifest.Version == "" {
			statusLine = fmt.Sprintf("Status: Installed (%s)", inst.State)
		} else {
			statusLine = fmt.Sprintf("Status: Installed %s (%s)", inst.Entry.Manifest.Version, inst.State)
			if hasUpdate {
				statusLine += " · Update " + p.Version
			} else if !supported && storeHasUpdate(inst.Entry.Manifest.Version, p.Version) {
				statusLine += fmt.Sprintf(" · Store %s unavailable for %s/%s", p.Version, runtime.GOOS, runtime.GOARCH)
			} else if compareSemver(inst.Entry.Manifest.Version, p.Version) > 0 {
				statusLine += " · Store " + p.Version
			}
		}
	}
	a.modal.Subtitle = statusLine + " · " + p.Author
	footer := "Review installed code and permissions before enabling."
	if hasUpdate {
		footer = "Verifies SHA-256 before replacing; keeps plugin settings; requires permission review before enabling."
	}
	bodyLines := []string{
		p.Description,
		"Author: " + p.Author + " · Requires: " + p.EffectiveRuntime(),
	}
	if plats := p.SupportedPlatforms(); len(plats) > 0 {
		bodyLines = append(bodyLines, "Platforms: "+strings.Join(plats, ", "))
	}
	bodyLines = append(bodyLines, "Source: "+p.Repository)
	if sha := p.CurrentSHA256(); sha != "" {
		bodyLines = append(bodyLines, "SHA-256: "+sha)
	}
	bodyLines = append(bodyLines, footer)
	a.modal.Body = bodyLines
}

func (a *App) installStorePlugin(p plugin.StorePlugin) {
	if !p.SupportsCurrentPlatform() {
		a.notify(fmt.Sprintf("%s has no package for %s/%s", p.Name, runtime.GOOS, runtime.GOARCH))
		return
	}
	if a.pluginStoreInstalling {
		a.notify("A store operation is already in progress")
		return
	}
	for _, status := range a.plugins.Snapshot() {
		if status.Entry.Manifest.ID == p.ID && pluginInstalledOnDisk(status) {
			a.notify("Plugin already installed; use Update in Store or disable and remove it first")
			return
		}
	}
	// Reinstalling the same bytes must still require fresh approval, including
	// after an editor restart. Persist disabled state before downloading.
	prefs := a.pluginPreferences()
	prefs[p.ID] = plugin.Preference{}
	if a.cfg.FilePath != "" {
		if err := config.SavePlugins(a.cfg.FilePath, prefs); err != nil {
			a.showError(err)
			return
		}
	}
	a.cfg.Plugins = prefs
	a.pluginStoreInstalling = true
	a.pluginStoreInstallingID = p.ID
	a.notify("Downloading and verifying " + p.Name + "…")
	store := a.pluginStoreClient()
	go func() {
		id, err := store.Install(a.ctx, a.plugins, p)
		a.post(func() {
			a.pluginStoreInstalling = false
			a.pluginStoreInstallingID = ""
			if err != nil {
				a.showError(err)
				return
			}
			a.setPluginFilter("")
			a.pluginSelectID = id
			if a.modal == nil {
				a.showSidebar("Plugins")
			} else {
				a.refreshPlugins()
			}
			a.notify("Installed " + p.Name + "; review permissions to enable it")
		})
	}()
}

func (a *App) updateStorePlugin(p plugin.StorePlugin, installedVersion string) {
	if !p.SupportsCurrentPlatform() {
		a.notify(fmt.Sprintf("%s %s has no package for %s/%s", p.Name, p.Version, runtime.GOOS, runtime.GOARCH))
		return
	}
	if a.pluginStoreInstalling {
		a.notify("A store operation is already in progress")
		return
	}
	found := false
	for _, status := range a.plugins.Snapshot() {
		if status.Entry.Manifest.ID == p.ID && pluginInstalledOnDisk(status) {
			found = true
			if installedVersion == "" {
				installedVersion = status.Entry.Manifest.Version
			}
			break
		}
	}
	if !found {
		a.installStorePlugin(p)
		return
	}
	a.pluginStoreInstalling = true
	a.pluginStoreInstallingID = p.ID
	if installedVersion != "" {
		a.notify(fmt.Sprintf("Updating %s (%s → %s)…", p.Name, installedVersion, p.Version))
	} else {
		a.notify(fmt.Sprintf("Updating %s to %s…", p.Name, p.Version))
	}
	store := a.pluginStoreClient()
	go func() {
		id, err := store.Update(a.ctx, a.plugins, p)
		a.post(func() {
			a.pluginStoreInstalling = false
			a.pluginStoreInstallingID = ""
			if err != nil {
				a.showError(err)
				return
			}
			if a.lastPluginResult != nil && a.lastPluginResult.id == id {
				a.lastPluginResult = nil
			}
			// Keep existing config intact until the update succeeds; once the
			// new package is swapped in, persist disabled state so fresh
			// permission approval is required even across restarts.
			prefs := a.pluginPreferences()
			prefs[id] = plugin.Preference{}
			var saveErr error
			if a.cfg.FilePath != "" {
				saveErr = config.SavePlugins(a.cfg.FilePath, prefs)
			}
			a.cfg.Plugins = prefs
			a.setPluginFilter("")
			a.pluginSelectID = id
			a.pluginReviewAfterRefresh = id
			if a.modal == nil {
				a.showSidebar("Plugins")
			} else {
				a.refreshPlugins()
			}
			if saveErr != nil {
				a.notify(fmt.Sprintf("Updated %s to %s (could not save config: %v); review permissions to enable it", p.Name, p.Version, saveErr))
			} else {
				a.notify(fmt.Sprintf("Updated %s to %s; review permissions to enable it", p.Name, p.Version))
			}
		})
	}()
}
