package ui

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/toolpath"
)

const (
	settingsCatAll           = "all"
	settingsCatAppearance    = "appearance"
	settingsCatEditor        = "editor"
	settingsCatCodeAI        = "codeAI"
	settingsCatToolsRemote   = "toolsRemote"
	settingsCatPluginsSystem = "pluginsSystem"

	settingsSplitMinWidth = 78
)

type settingsCategoryDef struct {
	ID         string
	Label      string
	MedLabel   string
	ShortLabel string
	Icon       string
	ASCII      string
	Key        string
}

var settingsCategories = []settingsCategoryDef{
	{ID: settingsCatAll, Label: "All", MedLabel: "All", ShortLabel: "All", Icon: "◈", ASCII: "*", Key: "1"},
	{ID: settingsCatAppearance, Label: "Appearance", MedLabel: "Appearance", ShortLabel: "Look", Icon: "◐", ASCII: "A", Key: "2"},
	{ID: settingsCatEditor, Label: "Editor", MedLabel: "Editor", ShortLabel: "Edit", Icon: "✎", ASCII: "E", Key: "3"},
	{ID: settingsCatCodeAI, Label: "Code & AI", MedLabel: "Code & AI", ShortLabel: "AI", Icon: "✦", ASCII: "C", Key: "4"},
	{ID: settingsCatToolsRemote, Label: "Tools & Remote", MedLabel: "Tools", ShortLabel: "Tools", Icon: "⇄", ASCII: "T", Key: "5"},
	{ID: settingsCatPluginsSystem, Label: "Plugins & System", MedLabel: "System", ShortLabel: "Sys", Icon: "⚙", ASCII: "S", Key: "6"},
}

type settingsControlKind uint8

const (
	settingToggle settingsControlKind = iota
	settingEnum
	settingStepper
	settingPicker
	settingAction
)

type settingsEnumOption struct {
	Value       string
	Label       string
	Description string
}

type settingsSecondaryAction struct {
	ID    string
	Label string
	Hint  string
	Run   func()
}

type settingsEntry struct {
	ID               string
	Category         string
	Label            string
	Search           string
	ConfigKey        string
	Description      string
	Note             string
	CommandID        string
	Kind             settingsControlKind
	Detail           string
	DefaultLabel     string
	Modified         bool
	BoolValue        bool
	TrueLabel        string
	FalseLabel       string
	StringValue      string
	IntValue         int
	IntMin           int
	IntMax           int
	IntStep          int
	IntUnit          string
	IntPresets       []int
	Options          []settingsEnumOption
	Matches          []int
	PrimaryLabel     string
	Swatch           [3]string
	SecondaryActions []settingsSecondaryAction
	OnToggle         func()
	OnSetString      func(string)
	OnSetInt         func(int)
	OnOpen           func()
	OnReset          func()
}

type settingsTabHit struct {
	ID   string
	Rect rect
	Hint string
}

type settingsHitButton struct {
	ID       string
	Label    string
	Hint     string
	Primary  bool
	Active   bool
	Disabled bool
	Rect     rect
	Run      func()
}

type settingsRowHit struct {
	Index       int
	RowRect     rect
	ControlRect rect
	DecRect     rect
	IncRect     rect
}

type settingsOptionHit struct {
	Value string
	Rect  rect
	Hint  string
	Run   func()
}

type settingsTabState struct {
	Open                   bool
	Active                 bool
	PaneID                 int
	Category               string
	TabScroll              int
	Query                  string
	Cursor                 int
	InputOffset            int
	OnlyModified           bool
	AllEntries             []settingsEntry
	Visible                []settingsEntry
	Selected               int
	Top                    int
	DetailTop              int
	DetailLines            int
	ensureActiveTabVisible bool
	ensureSelectedVisible  bool

	// Expand-view restore state.
	Expanded         bool
	savedSidebar     bool
	savedPanelVis    bool
	savedMaximizedID int

	// Transient per-frame geometry cleared in ResetFrameGeometry().
	AreaRect        rect
	HeaderRect      rect
	SearchRect      rect
	SearchClearRect rect
	ModifiedBtnRect rect
	TabPrevRect     rect
	TabNextRect     rect
	UtilityButtons  []settingsHitButton
	CategoryTabs    []settingsTabHit
	ListRect        rect
	ListRows        []settingsRowHit
	DetailRect      rect
	DetailBodyRect  rect
	OptionHits      []settingsOptionHit
	DetailButtons   []settingsHitButton
}

func (s *settingsTabState) ResetFrameGeometry() {
	if s == nil {
		return
	}
	s.AreaRect = rect{}
	s.HeaderRect = rect{}
	s.SearchRect = rect{}
	s.SearchClearRect = rect{}
	s.ModifiedBtnRect = rect{}
	s.TabPrevRect = rect{}
	s.TabNextRect = rect{}
	s.UtilityButtons = nil
	s.CategoryTabs = nil
	s.ListRect = rect{}
	s.ListRows = nil
	s.DetailRect = rect{}
	s.DetailBodyRect = rect{}
	s.OptionHits = nil
	s.DetailButtons = nil
}

func (a *App) settingsTabOpen() bool {
	return a.settingsTab != nil && a.settingsTab.Open
}

func (a *App) settingsTabActive() bool {
	return a.settingsTab != nil && a.settingsTab.Open && a.settingsTab.Active
}

func (a *App) settingsTabHostPaneID() int {
	if !a.settingsTabOpen() {
		return 0
	}
	if a.settingsTab.PaneID != 0 {
		if p := a.findPane(a.settingsTab.PaneID); p != nil && p.Kind == paneEditor {
			return p.ID
		}
	}
	if ed := a.activeEditorPane(); ed != nil {
		a.settingsTab.PaneID = ed.ID
		return ed.ID
	}
	return 0
}

func (a *App) settingsTabOpenInPane(paneID int) bool {
	if !a.settingsTabOpen() || paneID == 0 {
		return false
	}
	return a.settingsTabHostPaneID() == paneID
}

func (a *App) settingsTabActiveInPane(p *pane) bool {
	if p == nil || p.Kind != paneEditor || !a.settingsTabActive() {
		return false
	}
	return a.settingsTabHostPaneID() == p.ID
}

// settingsTabRect returns the full-pane rectangle owned by the Settings tab
// inside p, reclaiming p.HeaderRect (file breadcrumbs) so Settings gets maximum
// vertical space.
func (a *App) settingsTabRect(p *pane) rect {
	if p == nil || p.Collapsed || p.Rect.W <= 0 || p.Rect.H <= 0 {
		return rect{}
	}
	topY := p.Rect.Y
	if p.TabBarRect.H > 0 {
		topY = p.TabBarRect.Y + p.TabBarRect.H
	}
	h := p.Rect.Y + p.Rect.H - topY
	if h <= 0 {
		return rect{}
	}
	return rect{X: p.Rect.X, Y: topY, W: p.Rect.W, H: h}
}

// activeEditorPaneFocus returns the proper focus target for the active editor
// pane so closing sidebars, panels, or auxiliary views always hands keyboard
// focus back to what is actually displayed in the active editor pane.
func (a *App) activeEditorPaneFocus() string {
	if a.comparing() {
		return "diff"
	}
	if a.reviewingAgent() {
		return "agentReview"
	}
	if a.settingsTabActiveInPane(a.activeEditorPane()) {
		return "settings"
	}
	return "editor"
}

// activeEditorShowsSettings reports whether the active editor pane is currently
// displaying the Settings tab (regardless of whether keyboard focus is inside
// Settings, a sidebar like Explorer/Git, or a panel), so document-targeted
// commands and toolbar actions cannot mutate or save a hidden file behind it.
func (a *App) activeEditorShowsSettings() bool {
	return a.focus == "settings" || a.focus == "settingsSearch" ||
		a.settingsTabActiveInPane(a.activeEditorPane())
}

// syncSettingsSelectionForNoDetailPane keeps Selected inside the scrolled list
// viewport when neither the right inspector nor the compact footer is rendered
// (e.g., short/narrow panes), ensuring there is always visible selection
// feedback and off-screen entries cannot be mutated blindly.
func (a *App) syncSettingsSelectionForNoDetailPane(st *settingsTabState) {
	if st == nil || st.DetailRect.W > 0 || st.ListRect.H <= 0 || len(st.Visible) == 0 {
		return
	}
	if st.Selected < st.Top {
		st.Selected = st.Top
		st.DetailTop = 0
	} else if st.Selected >= st.Top+st.ListRect.H {
		st.Selected = min(len(st.Visible)-1, st.Top+st.ListRect.H-1)
		st.DetailTop = 0
	}
}

func (a *App) settingsSelectionCanMutate(st *settingsTabState) bool {
	if st == nil || len(st.Visible) == 0 {
		return false
	}
	if st.DetailRect.W > 0 || st.ListRect.H <= 0 {
		return true
	}
	if st.Selected >= st.Top && st.Selected < st.Top+st.ListRect.H {
		return true
	}
	a.syncSettingsSelectionForNoDetailPane(st)
	return false
}

func (a *App) openSettingsTab() {
	a.openSettingsTabCategory("")
}

func (a *App) openSettingsTabCategory(category string) {
	host := a.ensurePaneTree()
	if a.settingsTab == nil {
		a.settingsTab = &settingsTabState{Category: settingsCatAll}
	}
	st := a.settingsTab
	wasOpen := st.Open
	st.Open = true
	st.Active = true
	if !wasOpen || st.PaneID == 0 || a.findPane(st.PaneID) == nil {
		st.PaneID = host.ID
	}
	if !wasOpen {
		st.Category = settingsCatAll
		st.TabScroll = 0
		st.Query = ""
		st.Cursor = 0
		st.InputOffset = 0
		st.OnlyModified = false
		st.Selected = 0
		st.Top = 0
		st.DetailTop = 0
		st.ensureActiveTabVisible = true
		st.ensureSelectedVisible = true
	}
	if category != "" {
		st.Category = category
		st.Query = ""
		st.Cursor = 0
		st.InputOffset = 0
		st.OnlyModified = false
		st.Selected = 0
		st.Top = 0
		st.DetailTop = 0
		st.ensureActiveTabVisible = true
		st.ensureSelectedVisible = true
	}
	if st.Category == "" {
		st.Category = settingsCatAll
	}
	a.focusSettingsHostPane(st.PaneID)
}

func (a *App) activateSettingsTab() {
	if !a.settingsTabOpen() {
		a.openSettingsTab()
		return
	}
	st := a.settingsTab
	paneID := a.settingsTabHostPaneID()
	if paneID == 0 {
		paneID = a.ensurePaneTree().ID
		st.PaneID = paneID
	}
	st.Active = true
	a.focusSettingsHostPane(paneID)
}

// focusSettingsHostPane routes all Settings Tab activation through one path:
// clears any competing maximized pane (editor or panel) so the host pane is
// guaranteed visible, deactivates overlapping full-editor modes, focuses the
// host pane, and refreshes live settings values.
func (a *App) focusSettingsHostPane(paneID int) {
	if a.comparison != nil {
		a.comparison.Active = false
	}
	if a.agentReview != nil {
		a.agentReview.Active = false
	}
	if a.maximizedPaneID != 0 && a.maximizedPaneID != paneID {
		a.maximizedPaneID = 0
		a.panelMaximized = false
	} else if a.panelMaximized {
		a.panelMaximized = false
		if mp := a.findPane(a.maximizedPaneID); mp != nil && mp.isPanel() {
			a.maximizedPaneID = 0
		}
	}
	a.activeEditorID = paneID
	a.activePaneID = paneID
	a.focus = "settings"
	a.cancelCompletion()
	a.dismissCompletion()
	a.clearLSPFloats()
	a.syncLegacyMirrors()
	a.refreshSettingsTab()
	a.invalidate()
}

func (a *App) closeSettingsTab() {
	if a.settingsTab == nil {
		return
	}
	st := a.settingsTab
	if st.Expanded {
		a.restoreSettingsExpand()
	}
	wasFocused := a.focus == "settings" || a.focus == "settingsSearch"
	st.Open = false
	st.Active = false
	st.ResetFrameGeometry()
	if wasFocused {
		a.focus = "editor"
		if ed := a.activeEditorPane(); ed != nil {
			a.activePaneID = ed.ID
		}
	}
	a.invalidate()
}

func (a *App) toggleSettingsExpand() {
	st := a.settingsTab
	if st == nil || !st.Open {
		return
	}
	if st.Expanded {
		a.restoreSettingsExpand()
		a.notify("Settings view restored")
		return
	}
	st.savedSidebar = a.sidebar
	st.savedPanelVis = a.panelVisible
	st.savedMaximizedID = a.maximizedPaneID
	st.Expanded = true
	a.sidebar = false
	a.panelVisible = false
	if paneID := a.settingsTabHostPaneID(); paneID != 0 && len(a.editorPanes()) > 1 {
		a.maximizedPaneID = paneID
	}
	a.invalidate()
	a.notify("Settings expanded to full workspace")
}

func (a *App) restoreSettingsExpand() {
	st := a.settingsTab
	if st == nil || !st.Expanded {
		return
	}
	st.Expanded = false
	a.sidebar = st.savedSidebar
	a.panelVisible = st.savedPanelVis
	if st.savedMaximizedID != 0 && a.findPane(st.savedMaximizedID) != nil {
		a.maximizedPaneID = st.savedMaximizedID
	} else {
		a.maximizedPaneID = 0
	}
	a.invalidate()
}

func (a *App) setSettingsCategory(catID string) {
	a.selectSettingsCategory(catID, false)
}

func (a *App) selectSettingsCategory(catID string, clearFilters bool) {
	st := a.settingsTab
	if st == nil {
		return
	}
	valid := false
	for _, c := range settingsCategories {
		if c.ID == catID {
			valid = true
			break
		}
	}
	if !valid {
		catID = settingsCatAll
	}
	filtersChanged := false
	if clearFilters {
		if st.Query != "" || st.Cursor != 0 || st.InputOffset != 0 || st.OnlyModified {
			filtersChanged = true
		}
		st.Query = ""
		st.Cursor = 0
		st.InputOffset = 0
		st.OnlyModified = false
	}
	catChanged := st.Category != catID
	if !catChanged && !filtersChanged {
		st.ensureActiveTabVisible = true
		return
	}
	st.Category = catID
	st.Selected = 0
	st.Top = 0
	st.DetailTop = 0
	st.ensureActiveTabVisible = true
	st.ensureSelectedVisible = true
	a.filterSettingsTab()
	a.invalidate()
}

func (a *App) cycleSettingsCategory(dir int) {
	if a.settingsTab == nil {
		return
	}
	idx := 0
	for i, c := range settingsCategories {
		if c.ID == a.settingsTab.Category {
			idx = i
			break
		}
	}
	next := settingsCategories[(idx+dir+len(settingsCategories))%len(settingsCategories)]
	a.selectSettingsCategory(next.ID, true)
}

func (a *App) toggleSettingsOnlyModified() {
	if a.settingsTab == nil {
		return
	}
	a.settingsTab.OnlyModified = !a.settingsTab.OnlyModified
	a.settingsTab.Selected = 0
	a.settingsTab.Top = 0
	a.settingsTab.DetailTop = 0
	a.settingsTab.ensureSelectedVisible = true
	a.filterSettingsTab()
	a.invalidate()
}

func (a *App) selectedSettingsEntry() (*settingsEntry, bool) {
	st := a.settingsTab
	if st == nil || st.Selected < 0 || st.Selected >= len(st.Visible) {
		return nil, false
	}
	return &st.Visible[st.Selected], true
}

func (a *App) refreshSettingsTab() {
	st := a.settingsTab
	if st == nil || !st.Open {
		return
	}
	prevID := ""
	prevSel := st.Selected
	prevTop := st.Top
	if prevSel >= 0 && prevSel < len(st.Visible) {
		prevID = st.Visible[prevSel].ID
	}
	st.AllEntries = a.buildSettingsEntries()
	a.filterSettingsTab()
	if prevID != "" {
		for i := range st.Visible {
			if st.Visible[i].ID == prevID {
				st.Selected = i
				break
			}
		}
	} else if len(st.Visible) > 0 {
		st.Selected = max(0, min(prevSel, len(st.Visible)-1))
	}
	if len(st.Visible) > 0 {
		st.Top = max(0, min(prevTop, len(st.Visible)-1))
	} else {
		st.Top = 0
	}
	a.invalidate()
}

func (a *App) filterSettingsTab() {
	st := a.settingsTab
	if st == nil {
		return
	}
	q := strings.TrimSpace(st.Query)
	qLower := strings.ToLower(q)
	terms := strings.Fields(qLower)

	type scoredEntry struct {
		entry settingsEntry
		rank  int
	}
	scored := make([]scoredEntry, 0, len(st.AllEntries))
	for _, entry := range st.AllEntries {
		if st.OnlyModified && !entry.Modified {
			continue
		}
		// When neither searching nor viewing Modified-only, filter by active category tab.
		// When searching or viewing Modified-only, inspect across ALL categories so
		// matches and the global "• Modified N" badge stay consistent.
		if q == "" && !st.OnlyModified && st.Category != settingsCatAll && entry.Category != st.Category {
			continue
		}
		rank := 0
		if len(terms) > 0 {
			lblLower := strings.ToLower(entry.Label)
			keyLower := strings.ToLower(entry.ConfigKey)
			shortHay := lblLower + " " + keyLower
			fullHay := shortHay + " " +
				strings.ToLower(entry.Description) + " " +
				strings.ToLower(entry.Search) + " " +
				strings.ToLower(entry.Detail) + " " +
				strings.ToLower(settingsCategoryLabel(entry.Category))
			matched := true
			bestRank := 4
			for _, term := range terms {
				switch {
				case keyLower == term || strings.HasPrefix(lblLower, term) || strings.HasPrefix(keyLower, term):
					bestRank = min(bestRank, 0)
				case strings.Contains(shortHay, term):
					bestRank = min(bestRank, 1)
				case strings.Contains(fullHay, term):
					bestRank = min(bestRank, 2)
				case fuzzyLower(shortHay, term):
					bestRank = min(bestRank, 3)
				default:
					matched = false
				}
				if !matched {
					break
				}
			}
			if !matched {
				continue
			}
			rank = bestRank
			entry.Matches = fuzzyMatchPositions(entry.Label, q)
		} else {
			entry.Matches = nil
		}
		scored = append(scored, scoredEntry{entry: entry, rank: rank})
	}
	// Stable bucket sort by relevance rank (0..3) when searching.
	filtered := make([]settingsEntry, 0, len(scored))
	if len(terms) > 0 {
		for r := 0; r <= 4; r++ {
			for _, s := range scored {
				if s.rank == r {
					filtered = append(filtered, s.entry)
				}
			}
		}
	} else {
		for _, s := range scored {
			filtered = append(filtered, s.entry)
		}
	}
	st.Visible = filtered
	if len(st.Visible) == 0 {
		st.Selected = 0
		st.Top = 0
		return
	}
	if st.Selected < 0 {
		st.Selected = 0
	}
	if st.Selected >= len(st.Visible) {
		st.Selected = len(st.Visible) - 1
	}
	if st.Top > st.Selected {
		st.Top = st.Selected
	}
}

func settingsCategoryLabel(id string) string {
	for _, c := range settingsCategories {
		if c.ID == id {
			return c.Label
		}
	}
	return "All"
}

func (a *App) settingsCategoryCounts() (counts map[string]int, modifiedCounts map[string]int, totalModified int) {
	counts = make(map[string]int, len(settingsCategories))
	modifiedCounts = make(map[string]int, len(settingsCategories))
	if a.settingsTab == nil {
		return counts, modifiedCounts, 0
	}
	for _, e := range a.settingsTab.AllEntries {
		counts[settingsCatAll]++
		counts[e.Category]++
		if e.Modified {
			totalModified++
			modifiedCounts[settingsCatAll]++
			modifiedCounts[e.Category]++
		}
	}
	return counts, modifiedCounts, totalModified
}

func (a *App) buildSettingsEntries() []settingsEntry {
	def := config.Default()

	themeName := a.cfg.Theme.Name
	themeLabel := themeName
	var themeSwatch [3]string
	if preset, ok := config.FindTheme(themeName); ok {
		themeLabel = preset.Label
		if preset.Theme.Name != "auto" && preset.Theme.Name != "terminal-default" {
			themeSwatch = [3]string{preset.Theme.Background, preset.Theme.Foreground, preset.Theme.Accent}
		}
	} else if themeLabel == "" {
		themeLabel = "Custom"
		if a.cfg.Theme.Background != "" {
			themeSwatch = [3]string{a.cfg.Theme.Background, a.cfg.Theme.Foreground, a.cfg.Theme.Accent}
		}
	}
	themeDefault := config.ThemePresets()[0]
	themeModified := a.cfg.Theme != themeDefault.Theme

	themeQuickOpts := []settingsEnumOption{
		{Value: "sunbook", Label: "SunBook", Description: "Balanced slate dark default"},
		{Value: "auto", Label: "Auto", Description: "Matches host terminal palette"},
		{Value: "terminal-default", Label: "Terminal Default", Description: "Native ANSI terminal colors"},
		{Value: "catppuccin-mocha", Label: "Catppuccin Mocha", Description: "Warm pastel dark theme"},
		{Value: "github-light", Label: "GitHub Light", Description: "Crisp high-legibility light theme"},
		{Value: "nord", Label: "Nord", Description: "Arctic cool blue palette"},
	}

	filesSummary := a.fileIconsSummary()
	buttonsSummary := a.activityIconsSummary()
	iconOverrideNote := ""
	if a.iconCaps.ExplicitOverride {
		iconOverrideNote = "Active session overridden via " + a.iconCaps.Reason + "; changes still save to config.json."
	}

	configurablePlugins := 0
	for _, status := range a.pluginStatuses {
		if len(status.Entry.Manifest.Settings) > 0 && status.Entry.Error == "" {
			configurablePlugins++
		}
	}
	pluginSettingsDetail := "Configure installed plugins"
	if configurablePlugins > 0 {
		pluginSettingsDetail = fmt.Sprintf("%d configurable", configurablePlugins)
	}

	wrapOn := a.cfg.WordWrap == "on"
	wrapDetail := "Off"
	if wrapOn {
		wrapDetail = "On"
	}

	fontPreset := a.fontDisplayPreset()
	fontDefault := config.DefaultFontDisplay()
	fontOpts := make([]settingsEnumOption, 0, len(config.FontDisplayPresets()))
	for _, fp := range config.FontDisplayPresets() {
		fontOpts = append(fontOpts, settingsEnumOption{
			Value:       fp.Name,
			Label:       fp.Label,
			Description: fp.Description,
		})
	}

	tabSize := a.cfg.TabSize
	if tabSize <= 0 {
		tabSize = def.TabSize
	}
	insertSpacesLabel := "Spaces"
	if !a.cfg.InsertSpaces {
		insertSpacesLabel = "Tabs"
	}

	scrollback := a.cfg.TerminalScrollback
	if scrollback <= 0 {
		scrollback = def.TerminalScrollback
	}

	stickyOn := a.cfg.StickyScrollEnabled()
	stickyMax := a.cfg.EffectiveStickyScrollMaxLines()
	stickyDetail := fmt.Sprintf("On · max %d lines", stickyMax)
	if !stickyOn {
		stickyDetail = "Off"
	}

	providers := a.inlineCompletionProviders()
	providerDetail := "Auto (none enabled)"
	if len(providers) > 0 {
		active := providers[0]
		for _, p := range providers {
			if p.Entry.Manifest.ID == a.cfg.InlineCompletionPlugin {
				active = p
				break
			}
		}
		providerDetail = active.Entry.Manifest.Name
		if a.cfg.InlineCompletionPlugin == "" {
			providerDetail = "Auto · " + providerDetail
		}
	}

	acpViewMode := a.cfg.AgentReview.EffectiveViewMode()
	acpAutoSave := a.cfg.AgentReview.EffectiveAutoSaveOnReject()
	acpAutoCtx := a.cfg.AgentReview.EffectiveAutoAttachContext()

	workspaceMode := a.cfg.EffectiveWorkspaceMode()
	adeDefaultStage := a.cfg.ADE.EffectiveDefaultStage()
	adeAutoSwitch := a.cfg.ADE.EffectiveAutoSwitchReview()
	adeDefaultMux := a.cfg.ADE.EffectiveDefaultMuxLayout()
	adeMaxLanes := a.cfg.ADE.EffectiveMaxActiveLanes()
	adeRatioPct := int(math.Round(a.cfg.ADE.EffectiveAgentRatio() * 100))
	defADERatioPct := int(math.Round(config.DefaultADEAgentRatio * 100))
	adeShowSidebar := a.cfg.ADE.EffectiveShowSessionsSidebar()
	adeWorktreeBaseDir := a.cfg.ADE.EffectiveWorktreeBaseDir()

	probeShell := a.cfg.EffectiveToolProbeShell()
	detectMason := a.cfg.EffectiveToolDetectMason()
	toolsGHProxy := a.cfg.EffectiveToolsUseGHProxy()

	remoteWatcher := a.cfg.EffectiveSSHRemoteWatcher()
	remoteAutoFwd := a.cfg.EffectiveSSHAutoForwardPorts()
	remoteDownload := a.cfg.SSH.ServerDownload
	if remoteDownload == "" {
		remoteDownload = "auto"
	}
	remoteGHProxy := a.cfg.EffectiveSSHUseGHProxy()
	remoteControlMaster := a.cfg.EffectiveSSHControlMaster()
	remoteCrossBuild := a.cfg.EffectiveSSHAllowDevCrossBuild()

	updateGHProxy := a.cfg.EffectiveUpdateUseGHProxy()
	inlayOn := a.inlayHintsEnabled()
	overviewOn := a.cfg.OverviewRulerEnabled()
	mdSyncOn := a.markdownPreviewSyncScrollEnabled()
	autoTriggerOn := a.cfg.AutoTriggerCompletion()
	localFallbackOn := a.cfg.LocalCompletionFallback()
	inlineCompOn := a.cfg.InlineCompletionEnabled()

	onOff := func(v bool) string {
		if v {
			return "On"
		}
		return "Off"
	}

	// Preserve canonical All-tab ordering:
	// [0..6]: Theme, File Icons, Button & Sidebar Icons, Plugin Settings, Plugins, Word Wrap, Font Display
	// [7..8]: Mouse Capture, Copy Mode Native Sheet
	// [len-2..len-1]: Markdown Preview Sync Scroll, Check for Updates
	return []settingsEntry{
		{
			ID:           "theme",
			Category:     settingsCatAppearance,
			Label:        "Theme…",
			Search:       "color palette dark light syntax appearance",
			ConfigKey:    "theme.name",
			Description:  "Choose the color palette and syntax highlighting theme for the entire SunBook workbench. Open the live preview picker to browse all themes side by side.",
			CommandID:    "view.theme",
			Kind:         settingPicker,
			Detail:       themeLabel,
			DefaultLabel: themeDefault.Label,
			Modified:     themeModified,
			StringValue:  a.cfg.Theme.Name,
			Swatch:       themeSwatch,
			Options:      themeQuickOpts,
			PrimaryLabel: "Open Theme Preview…",
			OnOpen:       a.chooseTheme,
			OnSetString:  a.applyAndSaveThemePreset,
			OnReset:      func() { a.applyAndSaveThemePreset(themeDefault.Theme.Name) },
		},
		{
			ID:           "fileIcons",
			Category:     settingsCatAppearance,
			Label:        "File Icons…",
			Search:       "icons explorer tabs nerd emoji classic devicons",
			ConfigKey:    "fileIcons",
			Description:  "Icon set used for files and semantic folders across Explorer, editor tabs, and pickers.",
			Note:         iconOverrideNote,
			CommandID:    "view.fileIcons",
			Kind:         settingPicker,
			Detail:       filesSummary,
			DefaultLabel: "auto",
			Modified:     a.cfg.FileIcons != def.FileIcons,
			StringValue:  a.cfg.FileIcons,
			PrimaryLabel: "Open Icon Preview…",
			Options: []settingsEnumOption{
				{Value: "auto", Label: "Auto", Description: "Smart terminal detection (" + fileIconModeLabel(a.resolveFileIconMode("auto")) + ")"},
				{Value: "nerd", Label: "Nerd Font", Description: "Devicons & Seti glyphs (requires patched font)"},
				{Value: "expressive", Label: "Expressive", Description: "Pure width-2 Emoji pictograms"},
				{Value: "classic", Label: "Classic", Description: "Universal ASCII/text abbreviations (Go, Py, Rs)"},
			},
			OnOpen:      a.chooseFileIcons,
			OnSetString: a.setFileIconsMode,
			OnReset:     func() { a.setFileIconsMode(def.FileIcons) },
		},
		{
			ID:           "activityIcons",
			Category:     settingsCatAppearance,
			Label:        "Button & Sidebar Icons…",
			Search:       "action toolbar sidebar activity nerd unicode ascii",
			ConfigKey:    "activityIcons",
			Description:  "Glyph family for the activity bar, top toolbar, pane controls, and sidebar buttons.",
			Note:         iconOverrideNote,
			CommandID:    "view.actionIcons",
			Kind:         settingPicker,
			Detail:       buttonsSummary,
			DefaultLabel: "auto",
			Modified:     a.cfg.ActivityIcons != def.ActivityIcons,
			StringValue:  a.cfg.ActivityIcons,
			PrimaryLabel: "Open Icon Preview…",
			Options: []settingsEnumOption{
				{Value: "auto", Label: "Auto", Description: "Smart terminal detection (" + actionIconModeLabel(a.resolveActivityIconMode("auto")) + ")"},
				{Value: "nerd", Label: "Nerd Font", Description: "Patched-font BMP glyphs"},
				{Value: "unicode", Label: "Unicode", Description: "Standard Unicode BMP symbols"},
				{Value: "ascii", Label: "ASCII", Description: "7-bit safe plain characters"},
			},
			OnOpen:      a.chooseActionIcons,
			OnSetString: a.setActivityIconsMode,
			OnReset:     func() { a.setActivityIconsMode(def.ActivityIcons) },
		},
		{
			ID:           "pluginSettings",
			Category:     settingsCatPluginsSystem,
			Label:        "Plugin Settings…",
			Search:       "extensions configure api key model provider plugin",
			ConfigKey:    "plugin-settings.json",
			Description:  "Configure per-plugin parameters, API keys, endpoints, and SSH per-host overrides for installed plugins.",
			CommandID:    "plugins.configure",
			Kind:         settingAction,
			Detail:       pluginSettingsDetail,
			DefaultLabel: "Per plugin",
			PrimaryLabel: "Configure Plugins…",
			OnOpen:       a.configurePlugins,
		},
		{
			ID:           "plugins",
			Category:     settingsCatPluginsSystem,
			Label:        "Plugins…",
			Search:       "extensions store marketplace install enable health",
			ConfigKey:    "plugins",
			Description:  "Browse installed plugins, inspect runtime health and logs, review permissions, or install extensions from the GitHub Store.",
			CommandID:    "plugins.manage",
			Kind:         settingAction,
			Detail:       "Install, enable and inspect health",
			DefaultLabel: "Managed",
			PrimaryLabel: "Open Plugins Sidebar",
			OnOpen: func() {
				a.showSidebar("Plugins")
				a.refreshPlugins()
			},
			SecondaryActions: []settingsSecondaryAction{
				{ID: "pluginStore", Label: "Plugin Store…", Hint: "Browse GitHub plugin marketplace", Run: a.openPluginStore},
			},
		},
		{
			ID:           "wordWrap",
			Category:     settingsCatEditor,
			Label:        "Word Wrap…",
			Search:       "soft wrap lines viewport editor",
			ConfigKey:    "wordWrap",
			Description:  "Soft-wrap long lines at the editor viewport boundary instead of scrolling horizontally.",
			CommandID:    "view.wordWrap",
			Kind:         settingToggle,
			Detail:       wrapDetail,
			DefaultLabel: "Off",
			Modified:     a.cfg.WordWrap != def.WordWrap,
			BoolValue:    wrapOn,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     a.toggleWordWrap,
			OnReset: func() {
				if a.cfg.WordWrap != def.WordWrap {
					a.toggleWordWrap()
				}
			},
		},
		{
			ID:           "fontDisplay",
			Category:     settingsCatAppearance,
			Label:        "Font Display…",
			Search:       "typography italic bold underline readability font",
			ConfigKey:    "fontDisplay",
			Description:  "Typography attribute profile controlling bold, italic, dim, and underline emphasis across code, markdown, and UI chrome.",
			CommandID:    "view.fontDisplay",
			Kind:         settingPicker,
			Detail:       fontPreset.Label,
			DefaultLabel: fontDefault.Label,
			Modified:     fontPreset.Name != fontDefault.Name,
			StringValue:  fontPreset.Name,
			Options:      fontOpts,
			PrimaryLabel: "Open Font Preview…",
			OnOpen:       a.chooseFontDisplay,
			OnSetString:  a.setFontDisplayPreset,
			OnReset:      func() { a.setFontDisplayPreset(fontDefault.Name) },
		},
		{
			ID:           "mouseCapture",
			Category:     settingsCatPluginsSystem,
			Label:        "Mouse Capture",
			Search:       "mouse selection copy terminal native click drag",
			ConfigKey:    "mouseCapture",
			Description:  "Capture mouse clicks, scrolling, and pane drags inside SunBook. Turn this switch to Off when you want your host terminal to handle text selection directly.",
			CommandID:    "view.mouseCapture",
			Kind:         settingToggle,
			Detail:       a.mouseCaptureLabel(),
			DefaultLabel: "On",
			Modified:     a.cfg.MouseCapture != def.MouseCapture,
			BoolValue:    a.cfg.MouseCapture,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     a.toggleMouseCapture,
			OnReset: func() {
				if a.cfg.MouseCapture != def.MouseCapture {
					a.toggleMouseCapture()
				}
			},
		},
		{
			ID:           "copyModeNativeSheet",
			Category:     settingsCatPluginsSystem,
			Label:        "Copy Mode Native Sheet…",
			Search:       "copy sheet web ssh osc52 clipboard browser select",
			ConfigKey:    "copyModeNativeSheet",
			Description:  "Control when Content Copy Mode (Alt+M) automatically opens the full-screen borderless Native Copy Sheet for browser/web SSH terminals without OSC 52.",
			CommandID:    "view.copyModeNativeSheet",
			Kind:         settingPicker,
			Detail:       a.copyModeNativeSheetLabel(),
			DefaultLabel: "Off",
			Modified:     a.cfg.EffectiveCopyModeNativeSheet() != config.CopyModeNativeSheetOff,
			StringValue:  a.cfg.EffectiveCopyModeNativeSheet(),
			PrimaryLabel: "Open Mode Picker…",
			Options: []settingsEnumOption{
				{Value: config.CopyModeNativeSheetOff, Label: "Off", Description: "Manual only (" + a.copySheetToggleHint() + " or n in Copy Mode)"},
				{Value: config.CopyModeNativeSheetUnconfirmed, Label: "Unconfirmed", Description: "Auto-open on Alt+M copy when OSC 52 / clipboard is unconfirmed (Web SSH)"},
				{Value: config.CopyModeNativeSheetAlways, Label: "Always", Description: "Always auto-open Native Copy Sheet on Alt+M copy"},
			},
			OnOpen:      a.chooseCopyModeNativeSheet,
			OnSetString: a.setCopyModeNativeSheet,
			OnReset:     func() { a.setCopyModeNativeSheet(config.CopyModeNativeSheetOff) },
		},
		{
			ID:           "compactUI",
			Category:     settingsCatAppearance,
			Label:        "Compact UI",
			Search:       "toolbar panel icons labels compact density chrome",
			ConfigKey:    "compactUI",
			Description:  "Use compact icon-first toolbar and panel labels with abbreviated terminal titles to maximize editing space.",
			CommandID:    "view.compactUI",
			Kind:         settingToggle,
			Detail:       a.compactUILabel(),
			DefaultLabel: "On",
			Modified:     a.cfg.CompactUI != def.CompactUI,
			BoolValue:    a.cfg.CompactUI,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     a.toggleCompactUI,
			OnReset: func() {
				if a.cfg.CompactUI != def.CompactUI {
					a.toggleCompactUI()
				}
			},
		},
		{
			ID:           "tabSize",
			Category:     settingsCatEditor,
			Label:        "Tab Size",
			Search:       "indent width spaces tabsize editor formatting",
			ConfigKey:    "tabSize",
			Description:  "Number of columns per indentation level and rendered tab stop across open documents.",
			Note:         "Per-project .editorconfig files take precedence over this global default when present.",
			Kind:         settingStepper,
			Detail:       fmt.Sprintf("%d spaces", tabSize),
			DefaultLabel: fmt.Sprintf("%d", def.TabSize),
			Modified:     tabSize != def.TabSize,
			IntValue:     tabSize,
			IntMin:       1,
			IntMax:       16,
			IntStep:      1,
			IntUnit:      "cols",
			IntPresets:   []int{2, 4, 8},
			OnSetInt:     a.setTabSize,
			OnReset:      func() { a.setTabSize(def.TabSize) },
		},
		{
			ID:           "insertSpaces",
			Category:     settingsCatEditor,
			Label:        "Indent Mode (Spaces / Tabs)",
			Search:       "insertSpaces spaces tabs indentation editor",
			ConfigKey:    "insertSpaces",
			Description:  "Insert spaces when pressing Tab instead of literal tab characters.",
			Note:         "Per-project .editorconfig files override indent_style per directory.",
			Kind:         settingToggle,
			Detail:       insertSpacesLabel,
			DefaultLabel: "Spaces",
			Modified:     a.cfg.InsertSpaces != def.InsertSpaces,
			BoolValue:    a.cfg.InsertSpaces,
			TrueLabel:    "Spaces",
			FalseLabel:   "Tabs",
			OnToggle:     func() { a.setInsertSpaces(!a.cfg.InsertSpaces) },
			OnReset:      func() { a.setInsertSpaces(def.InsertSpaces) },
		},
		{
			ID:           "autoPairs",
			Category:     settingsCatEditor,
			Label:        "Auto-Pairs",
			Search:       "brackets quotes parentheses auto close typing",
			ConfigKey:    "autoPairs",
			Description:  "Automatically insert matching closing brackets, parentheses, and quotes while typing.",
			CommandID:    "edit.autoPairs",
			Kind:         settingToggle,
			Detail:       onOff(a.cfg.AutoPairs),
			DefaultLabel: "On",
			Modified:     a.cfg.AutoPairs != def.AutoPairs,
			BoolValue:    a.cfg.AutoPairs,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleAutoPairs()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if a.cfg.AutoPairs != def.AutoPairs {
					a.toggleAutoPairs()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "restoreSession",
			Category:     settingsCatEditor,
			Label:        "Restore Workspace Session",
			Search:       "session tabs layout remember reopen startup",
			ConfigKey:    "restoreSession",
			Description:  "Save and restore open file tabs, pane splits, cursor positions, and panel layout per workspace.",
			CommandID:    "app.restoreSession",
			Kind:         settingToggle,
			Detail:       onOff(a.cfg.RestoreSession),
			DefaultLabel: "On",
			Modified:     a.cfg.RestoreSession != def.RestoreSession,
			BoolValue:    a.cfg.RestoreSession,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleRestoreSession()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if a.cfg.RestoreSession != def.RestoreSession {
					a.toggleRestoreSession()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "overviewRuler",
			Category:     settingsCatEditor,
			Label:        "Scrollbar Overview Ruler",
			Search:       "scrollbar markers diagnostics search git overview ruler",
			ConfigKey:    "overviewRuler",
			Description:  "Render diagnostic, search match, and git diff overview markers directly along the editor scrollbar track.",
			CommandID:    "view.overviewRuler",
			Kind:         settingToggle,
			Detail:       onOff(overviewOn),
			DefaultLabel: "On",
			Modified:     !overviewOn,
			BoolValue:    overviewOn,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleOverviewRuler()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if !a.cfg.OverviewRulerEnabled() {
					a.toggleOverviewRuler()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "stickyScroll",
			Category:     settingsCatEditor,
			Label:        "Sticky Scroll",
			Search:       "sticky header scope function class context top lines",
			ConfigKey:    "stickyScroll",
			Description:  "Pin enclosing function, type, and block headers at the top of the editor viewport as you scroll.",
			CommandID:    "view.stickyScroll",
			Kind:         settingToggle,
			Detail:       stickyDetail,
			DefaultLabel: "On",
			Modified:     !stickyOn,
			BoolValue:    stickyOn,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleStickyScroll()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if !a.cfg.StickyScrollEnabled() {
					a.toggleStickyScroll()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "stickyScrollMaxLines",
			Category:     settingsCatEditor,
			Label:        "Sticky Scroll Max Lines",
			Search:       "sticky scroll depth header count limit",
			ConfigKey:    "stickyScrollMaxLines",
			Description:  "Maximum number of nested scope header lines pinned simultaneously by Sticky Scroll (1–8).",
			Kind:         settingStepper,
			Detail:       fmt.Sprintf("%d lines", stickyMax),
			DefaultLabel: fmt.Sprintf("%d", def.EffectiveStickyScrollMaxLines()),
			Modified:     stickyMax != def.EffectiveStickyScrollMaxLines(),
			IntValue:     stickyMax,
			IntMin:       1,
			IntMax:       8,
			IntStep:      1,
			IntUnit:      "lines",
			IntPresets:   []int{1, 2, 4, 6, 8},
			OnSetInt: func(n int) {
				a.setStickyScrollMaxLines(n)
				a.refreshSettingsTab()
			},
			OnReset: func() {
				a.setStickyScrollMaxLines(def.EffectiveStickyScrollMaxLines())
				a.refreshSettingsTab()
			},
		},
		{
			ID:           "completionAutoTrigger",
			Category:     settingsCatCodeAI,
			Label:        "Completion: Auto-Trigger Popup",
			Search:       "autocomplete lsp suggest popup trigger typing",
			ConfigKey:    "completionAutoTrigger",
			Description:  "Automatically display the code completion popup while typing identifiers or member access triggers.",
			Kind:         settingToggle,
			Detail:       onOff(autoTriggerOn),
			DefaultLabel: "On",
			Modified:     !autoTriggerOn,
			BoolValue:    autoTriggerOn,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleAutoTriggerCompletion()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if !a.cfg.AutoTriggerCompletion() {
					a.toggleAutoTriggerCompletion()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "completionLocalFallback",
			Category:     settingsCatCodeAI,
			Label:        "Completion: Local Fallback",
			Search:       "ast buffer keywords local completion fallback lsp",
			ConfigKey:    "completionLocalFallback",
			Description:  "Fall back to tree-sitter AST symbols, buffer words, and language keywords when no LSP server responds.",
			Kind:         settingToggle,
			Detail:       onOff(localFallbackOn),
			DefaultLabel: "On",
			Modified:     !localFallbackOn,
			BoolValue:    localFallbackOn,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleLocalCompletionFallback()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if !a.cfg.LocalCompletionFallback() {
					a.toggleLocalCompletionFallback()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "inlineCompletion",
			Category:     settingsCatCodeAI,
			Label:        "Completion: Inline Ghost Text",
			Search:       "ai copilot ghost text inline completion plugin",
			ConfigKey:    "inlineCompletion",
			Description:  "Show inline ghost-text suggestions from enabled AI/inline completion plugins as you edit.",
			Kind:         settingToggle,
			Detail:       onOff(inlineCompOn),
			DefaultLabel: "On",
			Modified:     !inlineCompOn,
			BoolValue:    inlineCompOn,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleInlineCompletion()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if !a.cfg.InlineCompletionEnabled() {
					a.toggleInlineCompletion()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "inlineCompletionProvider",
			Category:     settingsCatCodeAI,
			Label:        "Completion: Inline Provider…",
			Search:       "ai complete plugin inline provider model",
			ConfigKey:    "inlineCompletionPlugin",
			Description:  "Choose which installed inline completion plugin supplies ghost-text suggestions.",
			Kind:         settingPicker,
			Detail:       providerDetail,
			DefaultLabel: "Auto",
			Modified:     a.cfg.InlineCompletionPlugin != "",
			StringValue:  a.cfg.InlineCompletionPlugin,
			PrimaryLabel: "Choose Provider…",
			OnOpen:       a.chooseInlineCompletionProvider,
			OnReset: func() {
				a.cfg.InlineCompletionPlugin = ""
				if a.cfg.FilePath != "" {
					_ = config.SaveInlineCompletionPlugin(a.cfg.FilePath, "")
				}
				a.notify("Inline Completion Provider: Auto")
				a.refreshSettingsTab()
			},
		},
		{
			ID:           "inlayHints",
			Category:     settingsCatCodeAI,
			Label:        "Inlay Hints",
			Search:       "lsp type parameter hints inline annotations",
			ConfigKey:    "inlayHints",
			Description:  "Display LSP inline type and parameter name annotations directly inside code lines.",
			CommandID:    "language.toggleInlayHints",
			Kind:         settingToggle,
			Detail:       onOff(inlayOn),
			DefaultLabel: "On",
			Modified:     !inlayOn,
			BoolValue:    inlayOn,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleInlayHints()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if !a.inlayHintsEnabled() {
					a.toggleInlayHints()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "acpAgent",
			Category:     settingsCatCodeAI,
			Label:        "ACP Agent: Select / Connect…",
			Search:       "acp ai coding agent claude codex gemini connect review",
			ConfigKey:    "defaultAgent",
			Description:  "Select or connect a native ACP coding agent for interactive multi-file edits and diff review.",
			Kind:         settingAction,
			Detail:       a.acpSettingsSummary(),
			DefaultLabel: "Auto",
			Modified:     strings.TrimSpace(a.cfg.DefaultAgent) != "",
			PrimaryLabel: "Select / Connect Agent…",
			OnOpen:       a.chooseACPAgent,
			SecondaryActions: []settingsSecondaryAction{
				{ID: "nativeAgentCfg", Label: "Agent Config", Hint: "Configure Native Agent Providers, Harness, Skills & MCP", Run: a.configureNativeAgent},
				{ID: "agentSkills", Label: "Skills", Hint: "Manage workspace & user Skills", Run: a.openAgentSkillsManager},
				{ID: "agentMCP", Label: "MCP", Hint: "Manage MCP servers, tools, resources & prompts", Run: a.openAgentMCPManager},
				{ID: "agentHistory", Label: "History", Hint: "Browse, preview, resume, fork & rename sessions", Run: a.chooseNativeAgentSessions},
				{ID: "acpLogs", Label: "Agent Logs", Hint: "Inspect bounded ACP stderr logs", Run: a.showACPStderr},
				{ID: "acpResetRules", Label: "Reset Approvals", Hint: "Clear session allow_always / reject_always rules", Run: a.resetACPApprovals},
			},
		},
		{
			ID:           "acpViewMode",
			Category:     settingsCatCodeAI,
			Label:        "ACP Review: Default View Mode",
			Search:       "agent review diff unified split side by side",
			ConfigKey:    "agentReview.defaultViewMode",
			Description:  "Default layout used when opening the multi-file Agent Diff Review workspace.",
			Kind:         settingEnum,
			Detail:       acpViewMode,
			DefaultLabel: "unified",
			Modified:     acpViewMode != "unified",
			StringValue:  acpViewMode,
			Options: []settingsEnumOption{
				{Value: "unified", Label: "Unified", Description: "Compact single-column hunk diff view"},
				{Value: "split", Label: "Split", Description: "Side-by-side before/after comparison"},
			},
			OnSetString: a.setACPViewMode,
			OnReset:     func() { a.setACPViewMode("unified") },
		},
		{
			ID:           "acpAutoSaveOnReject",
			Category:     settingsCatCodeAI,
			Label:        "ACP Review: Auto-Save on Reject",
			Search:       "agent review reject hunk auto save clean file",
			ConfigKey:    "agentReview.autoSaveOnReject",
			Description:  "Automatically save previously clean files to disk after rejecting an agent hunk.",
			Kind:         settingToggle,
			Detail:       onOff(acpAutoSave),
			DefaultLabel: "On",
			Modified:     !acpAutoSave,
			BoolValue:    acpAutoSave,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setACPAutoSaveOnReject(!acpAutoSave) },
			OnReset:      func() { a.setACPAutoSaveOnReject(true) },
		},
		{
			ID:           "acpAutoAttachContext",
			Category:     settingsCatCodeAI,
			Label:        "ACP Agent: Auto-Attach Context",
			Search:       "agent prompt active file selection attach context",
			ConfigKey:    "agentReview.autoAttachContext",
			Description:  "Automatically attach the active editor file and current text selection to new ACP prompts.",
			Kind:         settingToggle,
			Detail:       onOff(acpAutoCtx),
			DefaultLabel: "On",
			Modified:     !acpAutoCtx,
			BoolValue:    acpAutoCtx,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setACPAutoAttachContext(!acpAutoCtx) },
			OnReset:      func() { a.setACPAutoAttachContext(true) },
		},
		{
			ID:           "workspaceMode",
			Category:     settingsCatCodeAI,
			Label:        "Workspace Mode (IDE / ADE)",
			Search:       "workspaceMode workspace mode ide ade agentic development environment startup last",
			ConfigKey:    "workspaceMode",
			Description:  "Default top-level workbench mode on startup: classic code-first IDE, Agentic Development Environment (ADE), or restore whichever mode was last active in each workspace.",
			Note:         "Switch live at any time with Alt+Shift+A or Ctrl+K A, or override per launch with --ade / --ide.",
			CommandID:    "view.toggleADE",
			Kind:         settingEnum,
			Detail:       workspaceMode,
			DefaultLabel: config.WorkspaceModeIDE,
			Modified:     workspaceMode != config.WorkspaceModeIDE,
			StringValue:  workspaceMode,
			Options: []settingsEnumOption{
				{Value: config.WorkspaceModeIDE, Label: "IDE", Description: "Classic code-first editor workbench (default)"},
				{Value: config.WorkspaceModeADE, Label: "ADE", Description: "Agent-first workbench with multi-lane multiplexing and right Context Stage"},
				{Value: config.WorkspaceModeLast, Label: "Last", Description: "Restore the last active mode saved in each workspace session"},
			},
			SecondaryActions: []settingsSecondaryAction{
				{ID: "toggleADEModeNow", Label: "Switch Mode Now", Hint: "Toggle IDE / ADE mode immediately (Alt+Shift+A)", Run: a.toggleADEMode},
			},
			OnSetString: a.setWorkspaceMode,
			OnReset:     func() { a.setWorkspaceMode(config.WorkspaceModeIDE) },
		},
		{
			ID:           "adeDefaultStage",
			Category:     settingsCatCodeAI,
			Label:        "ADE: Default Right Stage",
			Search:       "ade defaultStage stage overview review code terminal context",
			ConfigKey:    "ade.defaultStage",
			Description:  "Default view opened in the Right Context Stage when entering ADE Mode without pending review diffs.",
			Kind:         settingEnum,
			Detail:       adeDefaultStage,
			DefaultLabel: config.ADEStageOverview,
			Modified:     adeDefaultStage != config.ADEStageOverview,
			StringValue:  adeDefaultStage,
			Options: []settingsEnumOption{
				{Value: config.ADEStageOverview, Label: "Overview", Description: "Mission control showing active lanes, plan, diffs, diagnostics, and tools"},
				{Value: config.ADEStageReview, Label: "Review", Description: "Multi-file Agent Diff Review stage"},
				{Value: config.ADEStageCode, Label: "Code", Description: "Multi-pane Code Editor stage"},
				{Value: config.ADEStageTerminal, Label: "Terminal", Description: "Integrated PTY Terminal stage"},
			},
			OnSetString: a.setADEDefaultStage,
			OnReset:     func() { a.setADEDefaultStage(config.ADEStageOverview) },
		},
		{
			ID:           "adeAutoSwitchReview",
			Category:     settingsCatCodeAI,
			Label:        "ADE: Auto-Switch to Review",
			Search:       "ade autoSwitchReview review diff badge auto off edits",
			ConfigKey:    "ade.autoSwitchReview",
			Description:  "How the Right Context Stage reacts when an agent produces new file edits in ADE Mode.",
			Kind:         settingEnum,
			Detail:       adeAutoSwitch,
			DefaultLabel: config.ADEAutoSwitchReviewBadge,
			Modified:     adeAutoSwitch != config.ADEAutoSwitchReviewBadge,
			StringValue:  adeAutoSwitch,
			Options: []settingsEnumOption{
				{Value: config.ADEAutoSwitchReviewBadge, Label: "Badge", Description: "Highlight the Review tab badge without interrupting the active stage (default)"},
				{Value: config.ADEAutoSwitchReviewAuto, Label: "Auto", Description: "Automatically switch the Right Stage to Review when new edits arrive"},
				{Value: config.ADEAutoSwitchReviewOff, Label: "Off", Description: "Do not auto-switch or prompt for review on new edits"},
			},
			OnSetString: a.setADEAutoSwitchReview,
			OnReset:     func() { a.setADEAutoSwitchReview(config.ADEAutoSwitchReviewBadge) },
		},
		{
			ID:           "adeDefaultMuxLayout",
			Category:     settingsCatCodeAI,
			Label:        "ADE: Default Multi-Lane Layout",
			Search:       "ade defaultMuxLayout mux multiplexer layout focused split-h split-v grid lanes",
			ConfigKey:    "ade.defaultMuxLayout",
			Description:  "Default viewport layout for the ADE Agent Multiplexer when working with concurrent agent lanes.",
			Kind:         settingEnum,
			Detail:       adeDefaultMux,
			DefaultLabel: config.ADEMuxLayoutFocused,
			Modified:     adeDefaultMux != config.ADEMuxLayoutFocused,
			StringValue:  adeDefaultMux,
			Options: []settingsEnumOption{
				{Value: config.ADEMuxLayoutFocused, Label: "Focused", Description: "Single full-width active lane with tab switching (default)"},
				{Value: config.ADEMuxLayoutSplitH, Label: "Split Horizontal", Description: "Two agent lanes side by side"},
				{Value: config.ADEMuxLayoutSplitV, Label: "Split Vertical", Description: "Two agent lanes stacked vertically"},
				{Value: config.ADEMuxLayoutGrid, Label: "Grid (2×2)", Description: "Up to four visible agent lanes in a 2×2 grid"},
			},
			OnSetString: a.setADEDefaultMuxLayout,
			OnReset:     func() { a.setADEDefaultMuxLayout(config.ADEMuxLayoutFocused) },
		},
		{
			ID:           "adeMaxActiveLanes",
			Category:     settingsCatCodeAI,
			Label:        "ADE: Max Active Lanes",
			Search:       "ade maxActiveLanes lanes concurrency limit multiplexer",
			ConfigKey:    "ade.maxActiveLanes",
			Description:  "Maximum number of concurrent ADE agent lanes allowed per workspace (1–12).",
			Kind:         settingStepper,
			Detail:       fmt.Sprintf("%d lanes", adeMaxLanes),
			DefaultLabel: fmt.Sprintf("%d", config.DefaultADEMaxActiveLanes),
			Modified:     adeMaxLanes != config.DefaultADEMaxActiveLanes,
			IntValue:     adeMaxLanes,
			IntMin:       config.MinADEMaxActiveLanes,
			IntMax:       config.MaxADEMaxActiveLanes,
			IntStep:      1,
			IntUnit:      "lanes",
			IntPresets:   []int{2, 4, 6, 8, 12},
			OnSetInt:     a.setADEMaxActiveLanes,
			OnReset:      func() { a.setADEMaxActiveLanes(config.DefaultADEMaxActiveLanes) },
		},
		{
			ID:           "adeAgentRatio",
			Category:     settingsCatCodeAI,
			Label:        "ADE: Agent Pane Width Ratio",
			Search:       "ade agentRatio agent ratio width split stage divider percentage",
			ConfigKey:    "ade.agentRatio",
			Description:  "Default horizontal width percentage allocated to the Agent Multiplexer versus the Right Context Stage (25%–78%).",
			Kind:         settingStepper,
			Detail:       fmt.Sprintf("%d%%", adeRatioPct),
			DefaultLabel: fmt.Sprintf("%d%%", defADERatioPct),
			Modified:     adeRatioPct != defADERatioPct,
			IntValue:     adeRatioPct,
			IntMin:       int(math.Round(config.MinADEAgentRatio * 100)),
			IntMax:       int(math.Round(config.MaxADEAgentRatio * 100)),
			IntStep:      5,
			IntUnit:      "%",
			IntPresets:   []int{35, 45, 52, 60, 70},
			OnSetInt:     a.setADEAgentRatioPercent,
			OnReset:      func() { a.setADEAgentRatioPercent(defADERatioPct) },
		},
		{
			ID:           "adeShowSessionsSidebar",
			Category:     settingsCatCodeAI,
			Label:        "ADE: Show Sessions Sidebar",
			Search:       "ade showSessionsSidebar sessions lanes sidebar toggle",
			ConfigKey:    "ade.showSessionsSidebar",
			Description:  "Show the Sessions & Lanes sidebar by default when entering ADE Mode.",
			Kind:         settingToggle,
			Detail:       onOff(adeShowSidebar),
			DefaultLabel: "On",
			Modified:     !adeShowSidebar,
			BoolValue:    adeShowSidebar,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setADEShowSessionsSidebar(!adeShowSidebar) },
			OnReset:      func() { a.setADEShowSessionsSidebar(true) },
		},
		{
			ID:           "adeWorktreeBaseDir",
			Category:     settingsCatCodeAI,
			Label:        "ADE: Worktree Base Directory…",
			Search:       "ade worktreeBaseDir worktree base dir folder path git isolation",
			ConfigKey:    "ade.worktreeBaseDir",
			Description:  "Directory where isolated ADE Git worktrees are created (relative to workspace root or an absolute path without '..').",
			Kind:         settingAction,
			Detail:       adeWorktreeBaseDir,
			DefaultLabel: config.DefaultADEWorktreeBaseDir,
			Modified:     adeWorktreeBaseDir != config.DefaultADEWorktreeBaseDir,
			PrimaryLabel: "Edit Path…",
			OnOpen:       a.promptADEWorktreeBaseDir,
			OnReset:      func() { a.setADEWorktreeBaseDir(config.DefaultADEWorktreeBaseDir) },
		},
		{
			ID:           "toolsManager",
			Category:     settingsCatToolsRemote,
			Label:        "Tools & Language Servers…",
			Search:       "lsp gopls pyright ruff rg git managed installer recipes extraPaths",
			ConfigKey:    "tools / servers / extraPaths",
			Description:  "Inspect resolved language servers and CLI tools across all 6 lookup tiers, manage extraPaths, and install missing tools into SunBook's isolated directory.",
			Kind:         settingAction,
			Detail:       a.toolsSettingsSummary(),
			DefaultLabel: "Managed",
			PrimaryLabel: "Open Tools Manager…",
			OnOpen:       a.openToolsManager,
		},
		{
			ID:           "toolProbeShell",
			Category:     settingsCatToolsRemote,
			Label:        "Tools: Shell PATH Probe Mode",
			Search:       "toolProbeShell login interactive off path resolution",
			ConfigKey:    "toolProbeShell",
			Description:  "How SunBook probes your shell environment when discovering language servers and CLI toolchains outside default PATH.",
			Kind:         settingEnum,
			Detail:       probeShell,
			DefaultLabel: toolpath.ShellProbeLogin,
			Modified:     probeShell != toolpath.ShellProbeLogin,
			StringValue:  probeShell,
			Options: []settingsEnumOption{
				{Value: toolpath.ShellProbeLogin, Label: "Login", Description: "Probe login shell PATH (recommended, fast and clean)"},
				{Value: toolpath.ShellProbeInteractive, Label: "Interactive", Description: "Probe interactive login shell (picks up .zshrc/.bashrc)"},
				{Value: toolpath.ShellProbeOff, Label: "Off", Description: "Skip shell probing; use process PATH, extraPaths, and managed bin only"},
			},
			OnSetString: a.setToolProbeShell,
			OnReset:     func() { a.setToolProbeShell(toolpath.ShellProbeLogin) },
		},
		{
			ID:           "toolDetectMason",
			Category:     settingsCatToolsRemote,
			Label:        "Tools: Detect Mason Toolchains",
			Search:       "neovim mason lsp bin autodetect",
			ConfigKey:    "toolDetectMason",
			Description:  "Automatically detect language servers and formatters already installed in Neovim's Mason bin directory.",
			Kind:         settingToggle,
			Detail:       onOff(detectMason),
			DefaultLabel: "On",
			Modified:     !detectMason,
			BoolValue:    detectMason,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setToolDetectMason(!detectMason) },
			OnReset:      func() { a.setToolDetectMason(true) },
		},
		{
			ID:           "toolsUseGHProxy",
			Category:     settingsCatToolsRemote,
			Label:        "Tools: Use gh-proxy",
			Search:       "toolsUseGHProxy mirror github proxy managed install",
			ConfigKey:    "toolsUseGHProxy",
			Description:  "Route GitHub download URLs for managed tool installs through gh-proxy.com when GitHub is slow or unreachable.",
			Kind:         settingToggle,
			Detail:       onOff(toolsGHProxy),
			DefaultLabel: "Off",
			Modified:     toolsGHProxy,
			BoolValue:    toolsGHProxy,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setToolsUseGHProxy(!toolsGHProxy) },
			OnReset:      func() { a.setToolsUseGHProxy(false) },
		},
		{
			ID:           "terminalScrollback",
			Category:     settingsCatToolsRemote,
			Label:        "Terminal Scrollback Lines",
			Search:       "terminal buffer history scrollback lines pty",
			ConfigKey:    "terminalScrollback",
			Description:  "Maximum number of scrollback history lines retained per integrated terminal session (500–100,000).",
			Kind:         settingStepper,
			Detail:       fmt.Sprintf("%d lines", scrollback),
			DefaultLabel: fmt.Sprintf("%d", def.TerminalScrollback),
			Modified:     scrollback != def.TerminalScrollback,
			IntValue:     scrollback,
			IntMin:       500,
			IntMax:       100000,
			IntStep:      1000,
			IntUnit:      "lines",
			IntPresets:   []int{2000, 5000, 10000, 25000, 50000},
			OnSetInt:     a.setTerminalScrollback,
			OnReset:      func() { a.setTerminalScrollback(def.TerminalScrollback) },
		},
		{
			ID:           "remoteWatcher",
			Category:     settingsCatToolsRemote,
			Label:        "Remote-SSH: File Watcher",
			Search:       "ssh remote watcher notify reload",
			ConfigKey:    "ssh.remoteWatcher",
			Description:  "Push live remote filesystem change notifications over SSH so Explorer, Git, and open files refresh automatically.",
			Kind:         settingToggle,
			Detail:       onOff(remoteWatcher),
			DefaultLabel: "On",
			Modified:     !remoteWatcher,
			BoolValue:    remoteWatcher,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleRemoteWatcher()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if !a.cfg.EffectiveSSHRemoteWatcher() {
					a.toggleRemoteWatcher()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "remoteAutoForward",
			Category:     settingsCatToolsRemote,
			Label:        "Remote-SSH: Port Auto-Detection…",
			Search:       "ssh ports forward listening notify auto",
			ConfigKey:    "ssh.autoForwardPorts",
			Description:  "Automatically detect listening user ports on connected Remote-SSH hosts.",
			Kind:         settingPicker,
			Detail:       a.effectiveAutoForwardLabel(),
			DefaultLabel: "notify",
			Modified:     remoteAutoFwd != "notify",
			StringValue:  remoteAutoFwd,
			PrimaryLabel: "Open Mode Picker…",
			Options: []settingsEnumOption{
				{Value: "notify", Label: "Notify", Description: "Detect listening ports and notify without auto-binding (recommended)"},
				{Value: "auto", Label: "Auto-Forward", Description: "Automatically forward newly detected user ports in trusted workspaces"},
				{Value: "off", Label: "Off", Description: "Manual port detection only"},
			},
			OnOpen:      a.chooseRemoteAutoForwardMode,
			OnSetString: a.setRemoteAutoForwardMode,
			OnReset:     func() { a.setRemoteAutoForwardMode("notify") },
		},
		{
			ID:           "remoteServerDownload",
			Category:     settingsCatToolsRemote,
			Label:        "Remote-SSH: Server Download Strategy…",
			Search:       "ssh sunbook-server download upload strategy remote local",
			ConfigKey:    "ssh.serverDownload",
			Description:  "How sunbook-server is provisioned on remote SSH hosts when not yet installed.",
			Kind:         settingPicker,
			Detail:       remoteDownload,
			DefaultLabel: "auto",
			Modified:     remoteDownload != "auto",
			StringValue:  remoteDownload,
			PrimaryLabel: "Open Strategy Picker…",
			Options: []settingsEnumOption{
				{Value: "auto", Label: "Auto", Description: "Remote download with local download/upload fallback (recommended)"},
				{Value: "local", Label: "Local Upload", Description: "Always prepare server binary locally and upload over SSH"},
				{Value: "remote", Label: "Remote Only", Description: "Download from GitHub Releases directly on the remote host"},
				{Value: "off", Label: "Off", Description: "Require pre-installed ~/.sunbook-server binary on remote"},
			},
			OnOpen:      a.chooseRemoteDownloadStrategy,
			OnSetString: a.setRemoteServerDownload,
			OnReset:     func() { a.setRemoteServerDownload("auto") },
		},
		{
			ID:           "remoteUseGHProxy",
			Category:     settingsCatToolsRemote,
			Label:        "Remote-SSH: Use gh-proxy",
			Search:       "ssh proxy mirror server download github",
			ConfigKey:    "ssh.useGHProxy",
			Description:  "Use gh-proxy.com mirror when downloading sunbook-server release binaries.",
			Kind:         settingToggle,
			Detail:       onOff(remoteGHProxy),
			DefaultLabel: "Off",
			Modified:     remoteGHProxy,
			BoolValue:    remoteGHProxy,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setRemoteGHProxy(!remoteGHProxy) },
			OnReset:      func() { a.setRemoteGHProxy(false) },
		},
		{
			ID:           "remoteControlMaster",
			Category:     settingsCatToolsRemote,
			Label:        "Remote-SSH: OpenSSH ControlMaster",
			Search:       "ssh multiplex connection reuse controlmaster",
			ConfigKey:    "ssh.useControlMaster",
			Description:  "Reuse OpenSSH multiplexed master connections to speed up reconnects, port forwards, and auxiliary channels.",
			Kind:         settingToggle,
			Detail:       onOff(remoteControlMaster),
			DefaultLabel: "On",
			Modified:     !remoteControlMaster,
			BoolValue:    remoteControlMaster,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setRemoteControlMaster(!remoteControlMaster) },
			OnReset:      func() { a.setRemoteControlMaster(true) },
		},
		{
			ID:           "remoteDevCrossBuild",
			Category:     settingsCatToolsRemote,
			Label:        "Remote-SSH: Dev Cross-Compile Fallback",
			Search:       "ssh dev build cross compile server fallback",
			ConfigKey:    "ssh.allowDevCrossBuild",
			Description:  "Allow local Go cross-compilation of sunbook-server when running a dev build without published release assets.",
			Kind:         settingToggle,
			Detail:       onOff(remoteCrossBuild),
			DefaultLabel: "On",
			Modified:     !remoteCrossBuild,
			BoolValue:    remoteCrossBuild,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setRemoteDevCrossBuild(!remoteCrossBuild) },
			OnReset:      func() { a.setRemoteDevCrossBuild(true) },
		},
		{
			ID:           "remoteOpenSSHConfig",
			Category:     settingsCatToolsRemote,
			Label:        "Remote-SSH: Open SSH Config…",
			Search:       "ssh config hosts file edit",
			ConfigKey:    "ssh.configFile",
			Description:  "Open your local OpenSSH config file in the editor to add or adjust Host aliases.",
			CommandID:    "remote.openConfig",
			Kind:         settingAction,
			Detail:       a.effectiveSSHConfigPath(),
			DefaultLabel: "~/.ssh/config",
			PrimaryLabel: "Open SSH Config…",
			OnOpen:       a.openSSHConfig,
		},
		{
			ID:           "pluginUseGHProxy",
			Category:     settingsCatPluginsSystem,
			Label:        "Plugins: Use gh-proxy",
			Search:       "plugin store proxy mirror github downloads",
			ConfigKey:    "pluginUseGHProxy",
			Description:  "Route Plugin Store catalog fetches and package downloads through gh-proxy.com.",
			Kind:         settingToggle,
			Detail:       onOff(a.cfg.PluginUseGHProxy),
			DefaultLabel: "Off",
			Modified:     a.cfg.PluginUseGHProxy,
			BoolValue:    a.cfg.PluginUseGHProxy,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setPluginGHProxy(!a.cfg.PluginUseGHProxy) },
			OnReset:      func() { a.setPluginGHProxy(false) },
		},
		{
			ID:           "updateUseGHProxy",
			Category:     settingsCatPluginsSystem,
			Label:        "Updates: Use gh-proxy",
			Search:       "self update release github proxy mirror",
			ConfigKey:    "updateUseGHProxy",
			Description:  "Route SunBook self-update release checks and binary downloads through gh-proxy.com.",
			Kind:         settingToggle,
			Detail:       onOff(updateGHProxy),
			DefaultLabel: "Off",
			Modified:     updateGHProxy,
			BoolValue:    updateGHProxy,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle:     func() { a.setUpdateGHProxy(!updateGHProxy) },
			OnReset:      func() { a.setUpdateGHProxy(false) },
		},
		{
			ID:           "markdownSyncScroll",
			Category:     settingsCatEditor,
			Label:        "Markdown Preview Sync Scroll",
			Search:       "markdown preview split bidirectional sync scroll",
			ConfigKey:    "markdownPreviewSyncScroll",
			Description:  "Synchronize scroll positions bidirectionally between Markdown source and rendered live preview panes.",
			CommandID:    "plugins.previewSyncScroll",
			Kind:         settingToggle,
			Detail:       onOff(mdSyncOn),
			DefaultLabel: "On",
			Modified:     !mdSyncOn,
			BoolValue:    mdSyncOn,
			TrueLabel:    "On",
			FalseLabel:   "Off",
			OnToggle: func() {
				a.toggleMarkdownPreviewSyncScroll()
				a.refreshSettingsTab()
			},
			OnReset: func() {
				if !a.markdownPreviewSyncScrollEnabled() {
					a.toggleMarkdownPreviewSyncScroll()
					a.refreshSettingsTab()
				}
			},
		},
		{
			ID:           "checkForUpdates",
			Category:     settingsCatPluginsSystem,
			Label:        "Check for Updates…",
			Search:       "version release upgrade update online self-update",
			ConfigKey:    "update",
			Description:  "Check GitHub Releases for newer SunBook versions, verify signatures and SHA-256 checksums, and upgrade safely.",
			CommandID:    "app.checkUpdate",
			Kind:         settingAction,
			Detail:       a.appUpdateSummary(),
			DefaultLabel: "Online",
			PrimaryLabel: "Check for Updates…",
			OnOpen:       a.openAppUpdater,
		},
	}
}

// --- Direct mutators for in-place Settings Tab operations ---

func (a *App) applyAndSaveThemePreset(name string) {
	preset, ok := config.FindTheme(name)
	if !ok {
		return
	}
	a.applyTheme(preset.Theme)
	if a.cfg.FilePath != "" {
		if err := config.SaveTheme(a.cfg.FilePath, preset.Theme.Name); err != nil {
			a.notify("Theme applied for this session; could not save: " + err.Error())
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("Theme: " + preset.Label)
	a.refreshSettingsTab()
}

func (a *App) setFileIconsMode(mode string) {
	if !config.ValidFileIconMode(mode) {
		return
	}
	a.cfg.FileIcons = mode
	a.rememberIcons("File icons: " + fileIconModeLabel(mode))
	a.refreshSettingsTab()
}

func (a *App) setActivityIconsMode(mode string) {
	if !config.ValidActivityIconMode(mode) {
		return
	}
	a.cfg.ActivityIcons = mode
	a.rememberIcons("Button and sidebar icons: " + actionIconModeLabel(mode))
	a.refreshSettingsTab()
}

func (a *App) setFontDisplayPreset(name string) {
	preset := config.ResolveFontDisplay(name)
	a.applyFontDisplay(preset.Name)
	if a.cfg.FilePath != "" {
		if err := config.SaveFontDisplay(a.cfg.FilePath, preset.Name); err != nil {
			a.notify("Font Display applied for this session; could not save: " + err.Error())
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("Font Display: " + preset.Label)
	a.refreshSettingsTab()
}

func (a *App) setTabSize(size int) {
	size = max(1, min(16, size))
	a.cfg.TabSize = size
	a.renderCache().reset()
	a.refreshAllDocSettings()
	a.invalidate()
	if a.cfg.FilePath != "" {
		if err := config.SaveTabSize(a.cfg.FilePath, size); err != nil {
			a.notify(fmt.Sprintf("Tab Size %d (could not save: %v)", size, err))
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify(fmt.Sprintf("Tab Size: %d", size))
	a.refreshSettingsTab()
}

func (a *App) setInsertSpaces(enabled bool) {
	a.cfg.InsertSpaces = enabled
	a.renderCache().reset()
	a.refreshAllDocSettings()
	a.invalidate()
	label := "Spaces"
	if !enabled {
		label = "Tabs"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveInsertSpaces(a.cfg.FilePath, enabled); err != nil {
			a.notify("Indent Mode " + label + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("Indent Mode: " + label)
	a.refreshSettingsTab()
}

func (a *App) setTerminalScrollback(lines int) {
	lines = max(500, min(100000, lines))
	a.cfg.TerminalScrollback = lines
	for _, tab := range a.terminals {
		a.setTerminalTabScrollbackSize(tab, lines)
	}
	a.invalidate()
	if a.cfg.FilePath != "" {
		if err := config.SaveTerminalScrollback(a.cfg.FilePath, lines); err != nil {
			a.notify(fmt.Sprintf("Terminal Scrollback %d (could not save: %v)", lines, err))
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify(fmt.Sprintf("Terminal Scrollback: %d lines", lines))
	a.refreshSettingsTab()
}

func (a *App) setToolProbeShell(mode string) {
	if !config.ValidToolProbeShell(mode) {
		return
	}
	a.cfg.ToolProbeShell = mode
	if a.cfg.FilePath != "" {
		if err := config.SaveToolProbeShell(a.cfg.FilePath, mode); err != nil {
			a.notify("Tool Shell Probe " + mode + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.configureWorkspaceTools()
	a.notify("Tool Shell Probe: " + mode)
	a.refreshSettingsTab()
}

func (a *App) setToolDetectMason(enabled bool) {
	a.cfg.ToolDetectMason = config.BoolPtr(enabled)
	state := "off"
	if enabled {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveToolDetectMason(a.cfg.FilePath, enabled); err != nil {
			a.notify("Detect Mason " + state + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.configureWorkspaceTools()
	a.notify("Detect Mason Toolchains: " + state)
	a.refreshSettingsTab()
}

func (a *App) setToolsUseGHProxy(enabled bool) {
	a.cfg.ToolsUseGHProxy = config.BoolPtr(enabled)
	state := "off"
	if enabled {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveToolsUseGHProxy(a.cfg.FilePath, enabled); err != nil {
			a.notify("Tools gh-proxy " + state + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("Tools gh-proxy: " + state)
	a.refreshSettingsTab()
}

func (a *App) setRemoteAutoForwardMode(mode string) {
	switch mode {
	case "off", "notify", "auto":
	default:
		return
	}
	a.cfg.SSH.AutoForwardPorts = mode
	a.saveSSHConfigNotice("Remote-SSH port auto-detection: " + mode)
	if mode != "off" && a.isRemote() && !a.readOnly {
		a.scheduleNextPortDetect(time.Now().Add(200 * time.Millisecond))
	}
	a.refreshSettingsTab()
}

func (a *App) setRemoteServerDownload(mode string) {
	switch mode {
	case "auto", "local", "remote", "off":
	default:
		return
	}
	a.cfg.SSH.ServerDownload = mode
	a.saveSSHConfigNotice("Remote-SSH server download: " + mode)
	a.refreshSettingsTab()
}

func (a *App) setRemoteGHProxy(enabled bool) {
	a.cfg.SSH.UseGHProxy = config.BoolPtr(enabled)
	state := "off"
	if enabled {
		state = "on"
	}
	a.saveSSHConfigNotice("Remote-SSH gh-proxy: " + state)
	a.refreshSettingsTab()
}

func (a *App) setRemoteControlMaster(enabled bool) {
	a.cfg.SSH.UseControlMaster = config.BoolPtr(enabled)
	state := "off"
	if enabled {
		state = "on"
	}
	a.saveSSHConfigNotice("OpenSSH ControlMaster: " + state)
	a.refreshSettingsTab()
}

func (a *App) setRemoteDevCrossBuild(enabled bool) {
	a.cfg.SSH.AllowDevCrossBuild = config.BoolPtr(enabled)
	state := "off"
	if enabled {
		state = "on"
	}
	a.saveSSHConfigNotice("Dev cross-compile fallback: " + state)
	a.refreshSettingsTab()
}

func (a *App) setACPViewMode(mode string) {
	if mode != "split" {
		mode = "unified"
	}
	a.cfg.AgentReview.DefaultViewMode = mode
	if a.agentReview != nil {
		a.agentReview.ViewMode = a.cfg.AgentReview.EffectiveViewMode()
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveAgentReview(a.cfg.FilePath, a.cfg.AgentReview); err != nil {
			a.notify("ACP Review View Mode " + mode + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("ACP Review View Mode: " + mode)
	a.refreshSettingsTab()
}

func (a *App) setACPAutoSaveOnReject(enabled bool) {
	a.cfg.AgentReview.AutoSaveOnReject = config.BoolPtr(enabled)
	state := "off"
	if enabled {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveAgentReview(a.cfg.FilePath, a.cfg.AgentReview); err != nil {
			a.notify("ACP Auto-Save on Reject " + state + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("ACP Auto-Save on Reject: " + state)
	a.refreshSettingsTab()
}

func (a *App) setACPAutoAttachContext(enabled bool) {
	a.cfg.AgentReview.AutoAttachContext = config.BoolPtr(enabled)
	if a.acp != nil {
		a.acp.attachActiveFile = enabled
		a.acp.attachSelection = enabled
	}
	state := "off"
	if enabled {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveAgentReview(a.cfg.FilePath, a.cfg.AgentReview); err != nil {
			a.notify("ACP Auto-Attach Context " + state + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("ACP Auto-Attach Context: " + state)
	a.refreshSettingsTab()
}

func (a *App) saveADEConfigNotice(msg string) {
	if a.cfg.FilePath != "" {
		if err := config.SaveADEConfig(a.cfg.FilePath, a.cfg.ADE); err != nil {
			a.notify(msg + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify(msg)
	a.refreshSettingsTab()
}

func (a *App) setWorkspaceMode(mode string) {
	norm := strings.ToLower(strings.TrimSpace(mode))
	if !config.ValidWorkspaceMode(norm) {
		return
	}
	a.cfg.WorkspaceMode = norm
	if a.cfg.FilePath != "" {
		if err := config.SaveWorkspaceMode(a.cfg.FilePath, norm); err != nil {
			a.notify("Workspace Mode " + norm + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("Workspace Mode: " + norm)
	a.refreshSettingsTab()
}

func (a *App) setADEDefaultStage(stage string) {
	norm := strings.ToLower(strings.TrimSpace(stage))
	if !config.ValidADEStage(norm) {
		return
	}
	a.cfg.ADE.DefaultStage = norm
	a.saveADEConfigNotice("ADE Default Stage: " + norm)
}

func (a *App) setADEAutoSwitchReview(mode string) {
	norm := strings.ToLower(strings.TrimSpace(mode))
	if !config.ValidADEAutoSwitchReview(norm) {
		return
	}
	a.cfg.ADE.AutoSwitchReview = norm
	if a.ade != nil {
		a.ade.autoSwitchReview = norm
	}
	a.saveADEConfigNotice("ADE Auto-Switch to Review: " + norm)
}

func (a *App) setADEDefaultMuxLayout(layout string) {
	norm := strings.ToLower(strings.TrimSpace(layout))
	if !config.ValidADEMuxLayout(norm) {
		return
	}
	a.cfg.ADE.DefaultMuxLayout = norm
	a.saveADEConfigNotice("ADE Default Multi-Lane Layout: " + norm)
}

func (a *App) setADEMaxActiveLanes(n int) {
	n = max(config.MinADEMaxActiveLanes, min(config.MaxADEMaxActiveLanes, n))
	a.cfg.ADE.MaxActiveLanes = n
	if a.adeMux != nil {
		a.adeMux.maxLanes = n
	}
	a.saveADEConfigNotice(fmt.Sprintf("ADE Max Active Lanes: %d", n))
}

func (a *App) setADEAgentRatioPercent(pct int) {
	minPct := int(math.Round(config.MinADEAgentRatio * 100))
	maxPct := int(math.Round(config.MaxADEAgentRatio * 100))
	pct = max(minPct, min(maxPct, pct))
	ratio := float64(pct) / 100.0
	a.cfg.ADE.AgentRatio = ratio
	if a.ade != nil {
		a.ade.agentRatio = clampADEAgentRatio(ratio)
	}
	a.invalidate()
	a.saveADEConfigNotice(fmt.Sprintf("ADE Agent Width Ratio: %d%%", pct))
}

func (a *App) setADEShowSessionsSidebar(enabled bool) {
	a.cfg.ADE.ShowSessionsSidebar = config.BoolPtr(enabled)
	state := "off"
	if enabled {
		state = "on"
	}
	a.saveADEConfigNotice("ADE Sessions Sidebar: " + state)
}

func (a *App) promptADEWorktreeBaseDir() {
	a.prompt("ADE Worktree Base Directory", a.cfg.ADE.EffectiveWorktreeBaseDir(), func(val string) {
		a.setADEWorktreeBaseDir(val)
	})
}

func (a *App) setADEWorktreeBaseDir(dir string) {
	dir = strings.TrimSpace(dir)
	if !config.ValidADEWorktreeBaseDir(dir) {
		a.notify("Invalid worktreeBaseDir (must be non-empty and cannot contain '..')")
		return
	}
	a.cfg.ADE.WorktreeBaseDir = filepath.Clean(dir)
	a.saveADEConfigNotice("ADE Worktree Base Dir: " + a.cfg.ADE.WorktreeBaseDir)
}

func (a *App) setPluginGHProxy(enabled bool) {
	a.cfg.PluginUseGHProxy = enabled
	state := "off"
	if enabled {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SavePluginProxy(a.cfg.FilePath, enabled); err != nil {
			a.notify("Plugin gh-proxy " + state + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("Plugin gh-proxy: " + state)
	a.refreshSettingsTab()
}

func (a *App) setUpdateGHProxy(enabled bool) {
	a.cfg.UpdateUseGHProxy = config.BoolPtr(enabled)
	state := "off"
	if enabled {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveUpdateProxy(a.cfg.FilePath, enabled); err != nil {
			a.notify("Update gh-proxy " + state + " (could not save: " + err.Error() + ")")
			a.refreshSettingsTab()
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("Update gh-proxy: " + state)
	a.refreshSettingsTab()
}

func (a *App) openConfigJSON(split bool) {
	cfgPath := a.cfg.FilePath
	if cfgPath == "" {
		cfgPath = config.Path()
	}
	if cfgPath == "" {
		a.notify("Could not determine config.json path")
		return
	}
	if a.isRemote() {
		a.notify("Disconnect from remote host first to edit local " + cfgPath)
		return
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0755); err != nil {
		a.showError(err)
		return
	}
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		if err := os.WriteFile(cfgPath, []byte("{}\n"), 0600); err != nil {
			a.showError(err)
			return
		}
	}
	if split {
		host := a.findPane(a.settingsTabHostPaneID())
		if host == nil {
			host = a.ensurePaneTree()
		}
		if a.settingsTab != nil && a.settingsTab.Expanded {
			a.restoreSettingsExpand()
		}
		a.openFileInTargetPane(cfgPath, host, "right", -1, false)
		return
	}
	if err := a.open(cfgPath); err != nil {
		a.showError(err)
		return
	}
	a.notify("Opened " + cfgPath)
}

func (a *App) reloadSettingsFromDisk() {
	if a.cfg.FilePath == "" {
		a.refreshSettingsTab()
		a.notify("No config.json path configured for this session")
		return
	}
	changed, err := a.reloadConfigFromDiskStatus(true, false, true)
	a.refreshSettingsTab()
	if err != nil {
		a.notify("Config reload failed (" + filepath.Base(a.cfg.FilePath) + "): " + err.Error())
		return
	}
	if changed {
		a.notify("Reloaded " + filepath.Base(a.cfg.FilePath))
	} else {
		a.notify("Settings already up to date with " + filepath.Base(a.cfg.FilePath))
	}
}

func (a *App) resetSelectedSetting() {
	entry, ok := a.selectedSettingsEntry()
	if !ok {
		return
	}
	if entry.OnReset == nil {
		a.notify(entry.Label + " has no resettable default")
		return
	}
	if !entry.Modified {
		a.notify(entry.Label + " is already at default")
		return
	}
	entry.OnReset()
}

func (a *App) activateSettingsEntry(entry settingsEntry) {
	switch entry.Kind {
	case settingToggle:
		if entry.OnToggle != nil {
			entry.OnToggle()
		}
	case settingStepper:
		a.stepSettingsEntry(entry, 1, true)
	case settingEnum:
		a.cycleSettingsEnum(entry, 1)
	case settingPicker, settingAction:
		if entry.OnOpen != nil {
			entry.OnOpen()
		} else if entry.OnToggle != nil {
			entry.OnToggle()
		}
	}
}

func (a *App) adjustSettingsEntry(entry settingsEntry, dir int) {
	switch entry.Kind {
	case settingToggle:
		if entry.OnToggle != nil {
			entry.OnToggle()
		}
	case settingStepper:
		a.stepSettingsEntry(entry, dir, false)
	case settingEnum, settingPicker:
		if len(entry.Options) > 0 && entry.OnSetString != nil {
			a.cycleSettingsEnum(entry, dir)
		} else if entry.OnOpen != nil {
			entry.OnOpen()
		}
	case settingAction:
		if entry.OnOpen != nil {
			entry.OnOpen()
		}
	}
}

func (a *App) cycleSettingsEnum(entry settingsEntry, dir int) {
	if len(entry.Options) == 0 || entry.OnSetString == nil {
		return
	}
	idx := 0
	for i, opt := range entry.Options {
		if opt.Value == entry.StringValue {
			idx = i
			break
		}
	}
	next := entry.Options[(idx+dir+len(entry.Options))%len(entry.Options)]
	entry.OnSetString(next.Value)
}

func (a *App) stepSettingsEntry(entry settingsEntry, dir int, cyclePresets bool) {
	if entry.OnSetInt == nil {
		return
	}
	if cyclePresets && len(entry.IntPresets) > 0 {
		for _, p := range entry.IntPresets {
			if p > entry.IntValue {
				entry.OnSetInt(p)
				return
			}
		}
		entry.OnSetInt(entry.IntPresets[0])
		return
	}
	step := entry.IntStep
	if step <= 0 {
		step = 1
	}
	next := max(entry.IntMin, min(entry.IntMax, entry.IntValue+dir*step))
	if next != entry.IntValue {
		entry.OnSetInt(next)
	}
}
