package ui

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

type pluginPopoverTabHit struct {
	Rect  rect
	Index int
	ID    string
	Title string
}

type pluginPopoverActionHit struct {
	Rect  rect
	ID    string
	Label string
	Hint  string
}

type pluginPopoverState struct {
	PluginID             string
	Command              string
	Name                 string
	Doc                  *editor.Document
	DocIndependent       bool
	SettingsGen          uint64
	WorkspaceGen         uint64
	Invocation           *plugin.Invocation
	Pending              bool
	PollDeadline         time.Time
	Popover              *plugin.Popover
	ActiveTab            int
	ActiveTabID          string
	TabScroll            int
	Top                  int
	VisibleH             int
	Rect                 rect
	BodyRect             rect
	CloseRect            rect
	AnchorRect           rect
	TabHits              []pluginPopoverTabHit
	ActionHits           []pluginPopoverActionHit
	HoverTab             int
	HoverAction          string
	RenderWidth          int
	RenderedTabs         [][]markdownLine
	RefreshInterval      time.Duration
	NextRefresh          time.Time
	InFlight             bool
	InFlightID           uint64
	InFlightCancel       context.CancelFunc
	PendingManualRefresh bool
	Generation           uint64
	FailCount            int
}

func (p *pluginPopoverState) cancelInFlight() {
	if p == nil || p.InFlightCancel == nil {
		return
	}
	cancel := p.InFlightCancel
	p.InFlightCancel = nil
	cancel()
}

func popoverTabsFor(pop *plugin.Popover) []plugin.PopoverTab {
	if pop == nil {
		return nil
	}
	if len(pop.Tabs) > 0 {
		return pop.Tabs
	}
	return []plugin.PopoverTab{{
		ID:    "main",
		Title: "",
		Kind:  pop.Kind,
		Text:  pop.Text,
	}}
}

func resolvePopoverActiveTab(tabs []plugin.PopoverTab, preferredID string, fallbackIdx int) (int, string) {
	if len(tabs) == 0 {
		return 0, ""
	}
	if preferredID != "" {
		for i, t := range tabs {
			if t.ID == preferredID {
				return i, t.ID
			}
		}
	}
	idx := max(0, min(fallbackIdx, len(tabs)-1))
	return idx, tabs[idx].ID
}

func (a *App) openPluginPopover(out *pluginOutcome) {
	if out == nil || out.result.Popover == nil {
		return
	}
	a.clearLSPFloats()
	a.terminalMenu = nil
	a.cancelCompletion()
	a.completion = nil
	a.completionDue = zeroTime
	a.hoverCommand = ""
	a.hoverHint = ""

	pop := out.result.Popover
	tabs := popoverTabsFor(pop)
	existing := a.pluginPopover
	var p *pluginPopoverState
	if existing != nil && existing.PluginID == out.id && existing.Command == out.command {
		p = existing
		p.cancelInFlight()
		p.PendingManualRefresh = false
		p.Generation++
		p.InFlight = false
		p.InFlightID++
		p.FailCount = 0
		p.ActiveTab, p.ActiveTabID = resolvePopoverActiveTab(tabs, p.ActiveTabID, p.ActiveTab)
	} else {
		if existing != nil {
			existing.cancelInFlight()
			existing.PendingManualRefresh = false
		}
		idx, tabID := resolvePopoverActiveTab(tabs, pop.ActiveTab, 0)
		p = &pluginPopoverState{
			ActiveTab:   idx,
			ActiveTabID: tabID,
			HoverTab:    -1,
			RenderWidth: -1,
			Generation:  1,
		}
		a.pluginPopover = p
	}

	p.PluginID = out.id
	p.Command = out.command
	p.Name = out.name
	p.DocIndependent = out.docIndependent
	if out.docIndependent {
		p.Doc = nil
	} else {
		p.Doc = out.doc
	}
	p.SettingsGen = out.settingsGen
	p.WorkspaceGen = out.workspaceGen
	p.Popover = pop
	p.Pending = out.result.Pending
	if out.result.Pending {
		p.Invocation = out.invocation
		p.PollDeadline = out.pollDeadline
		if p.PollDeadline.IsZero() {
			p.PollDeadline = time.Now().Add(130 * time.Second)
		}
	} else {
		p.Invocation = nil
		p.PollDeadline = zeroTime
	}
	p.RenderWidth = -1
	p.RenderedTabs = nil

	docAvailable := p.DocIndependent || (p.Doc != nil && p.Doc.Buffer != nil && a.isDocumentOpen(p.Doc) && !a.comparing())
	now := time.Now()
	if p.Pending && p.Invocation != nil && docAvailable {
		p.RefreshInterval = 250 * time.Millisecond
		p.NextRefresh = now.Add(p.RefreshInterval)
	} else if pop.RefreshSeconds > 0 && docAvailable {
		p.RefreshInterval = time.Duration(pop.RefreshSeconds) * time.Second
		p.NextRefresh = now.Add(p.RefreshInterval)
	} else {
		p.Pending = false
		p.Invocation = nil
		p.PollDeadline = zeroTime
		p.RefreshInterval = 0
		p.NextRefresh = zeroTime
	}

	if a.message == "Running "+out.name+"…" {
		a.message = ""
		a.messageUntil = zeroTime
	}
	a.invalidate()
}

func (a *App) clearPluginPopover() {
	if a.pluginPopover == nil {
		return
	}
	a.pluginPopover.cancelInFlight()
	a.pluginPopover.PendingManualRefresh = false
	a.pluginPopover = nil
}

func (a *App) closePluginPopover() {
	if a.pluginPopover == nil {
		return
	}
	a.clearPluginPopover()
	a.invalidate()
}

func (a *App) stopPluginPopoverRefresh(p *pluginPopoverState) {
	if p == nil {
		return
	}
	p.cancelInFlight()
	p.PendingManualRefresh = false
	wasLive := p.Pending || p.RefreshInterval > 0 || !p.NextRefresh.IsZero()
	p.Pending = false
	p.Invocation = nil
	p.PollDeadline = zeroTime
	p.RefreshInterval = 0
	p.NextRefresh = zeroTime
	if wasLive {
		a.invalidate()
	}
}

func (a *App) popoverDocumentAvailableError(p *pluginPopoverState) error {
	if a.comparing() {
		return errors.New("Open an editable document before refreshing this popover")
	}
	if p == nil || p.Doc == nil || p.Doc.Buffer == nil || !a.isDocumentOpen(p.Doc) {
		return errors.New("Original document is no longer available")
	}
	return nil
}

func (a *App) snapshotPopoverDocument(p *pluginPopoverState) (*plugin.Document, error) {
	if err := a.popoverDocumentAvailableError(p); err != nil {
		return nil, err
	}
	d := p.Doc
	if d.Buffer.Len() > plugin.MaxMessage-64*1024 {
		return nil, errors.New("Document exceeds the plugin snapshot size limit")
	}
	doc := &plugin.Document{
		Path:    d.Path,
		Version: d.Buffer.Version,
		Text:    d.Buffer.String(),
	}
	var srcView *editor.View
	if v := a.view(); v != nil && v.Doc == d {
		srcView = v
	} else {
		for _, v := range a.views {
			if v != nil && v.Doc == d {
				srcView = v
				break
			}
		}
	}
	if srcView != nil {
		for _, sel := range srcView.Selections {
			doc.Selections = append(doc.Selections, plugin.Position{Anchor: sel.Anchor, Head: sel.Head})
		}
	}
	return doc, nil
}

func (a *App) syncPluginPopoverWithStatuses() {
	p := a.pluginPopover
	if p == nil {
		return
	}
	for _, s := range a.pluginStatuses {
		if s.Entry.Manifest.ID == p.PluginID && (s.State == plugin.Ready || s.State == plugin.Busy) {
			return
		}
	}
	a.closePluginPopover()
}

func (a *App) onWorkspaceGenChangePluginPopover() {
	p := a.pluginPopover
	if p == nil {
		return
	}
	m, ok := a.pluginPopoverManifest()
	if !ok || !p.DocIndependent || !m.Allows(plugin.SystemMetrics) {
		a.closePluginPopover()
		return
	}
	p.WorkspaceGen = a.workspaceGen
	p.Generation++
	p.cancelInFlight()
	p.PendingManualRefresh = false
	p.FailCount = 0
	p.NextRefresh = time.Now()
	a.invalidate()
}

func (a *App) refreshPluginPopoverForSettings(pluginID string) {
	p := a.pluginPopover
	if p == nil || p.PluginID != pluginID {
		return
	}
	if p.Pending {
		// Pending live sessions retain their captured invocation settings snapshot;
		// status bar protection still enforces settingsGen checks.
		return
	}
	p.Generation++
	p.cancelInFlight()
	p.PendingManualRefresh = false
	p.FailCount = 0
	p.NextRefresh = time.Now()
}

func (a *App) pluginPopoverManifest() (plugin.Manifest, bool) {
	p := a.pluginPopover
	if p == nil || p.PluginID == "" {
		return plugin.Manifest{}, false
	}
	for _, s := range a.pluginStatuses {
		if s.Entry.Manifest.ID == p.PluginID && s.Entry.Error == "" {
			return s.Entry.Manifest, true
		}
	}
	return plugin.Manifest{}, false
}

func (a *App) pluginPopoverHasSettings() bool {
	m, ok := a.pluginPopoverManifest()
	return ok && len(m.Settings) > 0
}

func (a *App) configurePluginPopover() {
	m, ok := a.pluginPopoverManifest()
	if !ok || len(m.Settings) == 0 {
		a.notify("This plugin declares no configurable settings")
		return
	}
	a.configurePlugin(m)
}

func (a *App) switchPluginPopoverTab(index int) {
	p := a.pluginPopover
	if p == nil || p.Popover == nil {
		return
	}
	tabs := popoverTabsFor(p.Popover)
	if len(tabs) == 0 {
		return
	}
	next := ((index % len(tabs)) + len(tabs)) % len(tabs)
	if next == p.ActiveTab && p.ActiveTabID == tabs[next].ID {
		return
	}
	p.ActiveTab = next
	p.ActiveTabID = tabs[next].ID
	p.Top = 0
	a.invalidate()
}

func (a *App) refreshPluginPopover(manual bool) {
	p := a.pluginPopover
	if p == nil || a.plugins == nil {
		return
	}
	if manual {
		p.Generation++
		p.FailCount = 0
		if p.InFlight {
			// Coalesce concurrent manual refreshes into one queued follow-up
			// and cancel the in-flight host fetch so a superseded request
			// cannot write stale metrics into host cache or plugin state.
			p.PendingManualRefresh = true
			p.cancelInFlight()
			return
		}
		a.dispatchPluginPopoverRefresh(p, true)
		return
	}
	a.dispatchPluginPopoverRefresh(p, false)
}

func (a *App) nextPluginPopoverWake(now time.Time) time.Time {
	p := a.pluginPopover
	if p == nil || a.modal != nil || p.InFlight || p.NextRefresh.IsZero() {
		return zeroTime
	}
	for _, s := range a.pluginStatuses {
		if s.Entry.Manifest.ID == p.PluginID {
			if s.State != plugin.Ready {
				return zeroTime
			}
			return p.NextRefresh
		}
	}
	return zeroTime
}

func (a *App) runScheduledPluginPopover(now time.Time) {
	p := a.pluginPopover
	if p == nil || a.modal != nil || p.InFlight || p.NextRefresh.IsZero() || now.Before(p.NextRefresh) {
		return
	}
	ready := false
	for _, s := range a.pluginStatuses {
		if s.Entry.Manifest.ID == p.PluginID {
			ready = s.State == plugin.Ready
			break
		}
	}
	if !ready {
		return
	}
	a.dispatchPluginPopoverRefresh(p, false)
}

func (a *App) dispatchPluginPopoverRefresh(p *pluginPopoverState, manual bool) {
	if p == nil || p.InFlight || a.plugins == nil {
		return
	}
	var status plugin.Status
	found := false
	for _, s := range a.pluginStatuses {
		if s.Entry.Manifest.ID == p.PluginID {
			status = s
			found = true
			break
		}
	}
	if !found || (status.State != plugin.Ready && (!manual || status.State != plugin.Busy)) {
		return
	}
	manifest := status.Entry.Manifest
	if p.Pending && !p.PollDeadline.IsZero() && time.Now().After(p.PollDeadline) {
		p.Pending = false
		p.Invocation = nil
		p.PollDeadline = zeroTime
		p.RefreshInterval = 0
		p.NextRefresh = zeroTime
		if !manual {
			a.invalidate()
			return
		}
	}

	var baseInv plugin.Invocation
	settingsGen := a.pluginSettingsGen(p.PluginID)
	ws := a.workspace()
	wsGen := a.workspaceGen
	wsCtx := a.workspaceContextForPlugin()

	if p.Pending && p.Invocation != nil {
		if manifest.Allows(plugin.ReadDocument) {
			if docErr := a.popoverDocumentAvailableError(p); docErr != nil {
				a.stopPluginPopoverRefresh(p)
				if manual {
					a.notify(docErr.Error())
				}
				return
			}
		}
		baseInv = *p.Invocation
		settingsGen = p.SettingsGen
		baseInv.Workspace = wsCtx
	} else {
		var doc *plugin.Document
		if manifest.Allows(plugin.ReadDocument) {
			var docErr error
			doc, docErr = a.snapshotPopoverDocument(p)
			if docErr != nil {
				a.stopPluginPopoverRefresh(p)
				if manual {
					a.notify(docErr.Error())
				}
				return
			}
		}
		values, err := manifest.ResolveSettings(a.effectivePluginSettings(p.PluginID))
		if err != nil {
			p.FailCount++
			if manual {
				a.notify(err.Error())
			}
			if p.RefreshInterval > 0 {
				p.NextRefresh = time.Now().Add(statusBarBackoff(p.RefreshInterval, p.FailCount))
			} else {
				p.NextRefresh = zeroTime
			}
			return
		}
		p.SettingsGen = settingsGen
		baseInv = plugin.Invocation{
			Command:   p.Command,
			Document:  doc,
			Settings:  values,
			Workspace: wsCtx,
		}
	}

	p.InFlight = true
	p.InFlightID++
	reqID := p.InFlightID
	reqCtx, cancel := context.WithCancel(a.ctx)
	p.InFlightCancel = cancel
	gen := p.Generation
	id := p.PluginID
	cmd := p.Command
	wasPending := p.Pending
	liveMetrics := manifest.Allows(plugin.SystemMetrics) && p.DocIndependent

	go func() {
		defer cancel()
		if !wasPending && manifest.Allows(plugin.Network) {
			baseInv.NetworkProxy = a.resolvePluginNetworkProxy(reqCtx, ws, manifest, baseInv.Settings)
		}
		var (
			res plugin.Result
			err error
		)
		if reqCtx.Err() == nil {
			hm, hmErr := a.fetchHostMetricsForPluginWithOptions(reqCtx, ws, wsGen, manifest, baseInv.Settings, manual, true)
			if reqCtx.Err() == nil {
				inv := baseInv
				inv.HostMetrics = hm
				inv.HostMetricsError = hmErr
				inv.ManualRefresh = manual
				if manual {
					res, err = a.plugins.Invoke(a.ctx, id, inv)
				} else {
					res, err = a.plugins.InvokePopoverRefreshWithContext(a.ctx, id, inv)
				}
			}
		}
		a.postQuiet(func() {
			if a.pluginPopover == p && p.InFlightID == reqID {
				p.InFlight = false
				p.InFlightCancel = nil
				if p.PendingManualRefresh {
					p.PendingManualRefresh = false
					p.FailCount = 0
					a.dispatchPluginPopoverRefresh(p, true)
					return
				}
			}
			if a.pluginPopover != p || p.Generation != gen || p.InFlightID != reqID {
				return
			}
			if !p.DocIndependent && (a.comparing() || p.Doc == nil || p.Doc.Buffer == nil || !a.isDocumentOpen(p.Doc)) {
				a.stopPluginPopoverRefresh(p)
				return
			}
			if a.workspaceGen != wsGen {
				if liveMetrics {
					p.WorkspaceGen = a.workspaceGen
					p.NextRefresh = time.Now()
					return
				}
				a.closePluginPopover()
				return
			}
			if !wasPending && settingsGen != a.pluginSettingsGen(id) {
				p.NextRefresh = time.Now()
				return
			}
			if errors.Is(err, plugin.ErrPluginBusy) {
				retry := p.RefreshInterval
				if retry <= 0 || retry > time.Second {
					retry = time.Second
				}
				p.NextRefresh = time.Now().Add(retry)
				return
			}
			if err != nil {
				p.FailCount++
				if manual {
					a.notify(p.Name + ": " + err.Error())
				}
				if p.RefreshInterval > 0 {
					p.NextRefresh = time.Now().Add(statusBarBackoff(p.RefreshInterval, p.FailCount))
				} else {
					p.NextRefresh = zeroTime
				}
				return
			}
			p.FailCount = 0
			if res.StatusBar != nil {
				a.applyPluginStatusBarResult(id, cmd, settingsGen, res.StatusBar)
			}
			if res.Popover == nil {
				wasLive := p.Pending || p.RefreshInterval > 0
				p.Pending = false
				p.Invocation = nil
				p.PollDeadline = zeroTime
				p.RefreshInterval = 0
				p.NextRefresh = zeroTime
				if manual && res.Message != "" {
					a.notify(res.Message)
				}
				if wasLive {
					a.invalidate()
				}
				return
			}
			changed := !reflect.DeepEqual(p.Popover, res.Popover) || p.Pending != res.Pending
			p.Popover = res.Popover
			p.Pending = res.Pending
			now := time.Now()
			if p.Pending {
				if !wasPending || p.Invocation == nil {
					saved := baseInv
					p.Invocation = &saved
					p.PollDeadline = now.Add(130 * time.Second)
				} else if p.PollDeadline.IsZero() {
					p.PollDeadline = now.Add(130 * time.Second)
				}
			} else {
				p.Invocation = nil
				p.PollDeadline = zeroTime
			}
			tabs := popoverTabsFor(p.Popover)
			p.ActiveTab, p.ActiveTabID = resolvePopoverActiveTab(tabs, p.ActiveTabID, p.ActiveTab)
			if p.Pending && p.Invocation != nil {
				p.RefreshInterval = 250 * time.Millisecond
				p.NextRefresh = now.Add(p.RefreshInterval)
			} else if p.Popover.RefreshSeconds > 0 {
				p.RefreshInterval = time.Duration(p.Popover.RefreshSeconds) * time.Second
				p.NextRefresh = now.Add(p.RefreshInterval)
			} else {
				p.RefreshInterval = 0
				p.NextRefresh = zeroTime
			}
			if changed {
				p.RenderWidth = -1
				p.RenderedTabs = nil
				a.invalidate()
			}
		})
	}()
}

func (a *App) ensurePopoverLayout(p *pluginPopoverState, innerW int) {
	tabs := popoverTabsFor(p.Popover)
	if p.RenderWidth == innerW && len(p.RenderedTabs) == len(tabs) {
		return
	}
	rendered := make([][]markdownLine, len(tabs))
	for i, tab := range tabs {
		lines := trimEmptyMarkdownLines(markdownLines(tab.Text, innerW))
		if len(lines) == 0 {
			trimmed := strings.TrimSpace(tab.Text)
			if trimmed != "" {
				lines = []markdownLine{{{Text: trimmed}}}
			} else {
				lines = []markdownLine{{{Text: "No data available.", Role: mdMuted}}}
			}
		}
		rendered[i] = lines
	}
	p.RenderedTabs = rendered
	p.RenderWidth = innerW
}

func (a *App) drawPluginPopover() {
	p := a.pluginPopover
	if p == nil || p.Popover == nil || a.modal != nil {
		return
	}
	w, h := a.screen.Size()
	if w < 24 || h < 8 {
		a.clearPluginPopover()
		return
	}
	p.AnchorRect = a.pluginStatusBarRects[p.PluginID]

	tabs := popoverTabsFor(p.Popover)
	p.ActiveTab, p.ActiveTabID = resolvePopoverActiveTab(tabs, p.ActiveTabID, p.ActiveTab)

	prefW := p.Popover.Width
	if prefW <= 0 {
		prefW = 60
	}
	boxW := min(max(36, prefW), w-2)
	if boxW < 22 {
		boxW = max(1, w-2)
	}
	innerW := max(1, boxW-4)
	a.ensurePopoverLayout(p, innerW)

	maxTabLines := 0
	for _, lines := range p.RenderedTabs {
		if len(lines) > maxTabLines {
			maxTabLines = len(lines)
		}
	}

	hasTabRow := len(p.Popover.Tabs) > 1 || p.Popover.Subtitle != ""
	chromeRows := 3 // top border + footer action row + bottom border
	if hasTabRow {
		chromeRows = 5 // + tab/subtitle row + divider
	}
	topBound := 1
	if a.zen {
		topBound = 0
	}
	availH := max(chromeRows+1, h-1-topBound)
	prefMaxH := p.Popover.MaxHeight
	if prefMaxH <= 0 {
		prefMaxH = 19
	}
	maxBoxH := min(prefMaxH, availH)
	maxContentH := max(1, maxBoxH-chromeRows)
	minContentH := min(maxContentH, 6)
	contentH := min(maxContentH, max(minContentH, maxTabLines))
	boxH := contentH + chromeRows

	// Position directly above the bottom-right status bar.
	y := max(topBound, h-1-boxH)
	x := max(1, w-boxW-1)
	if p.AnchorRect.W > 0 && p.AnchorRect.X+p.AnchorRect.W <= x+2 {
		anchorRight := p.AnchorRect.X + p.AnchorRect.W
		x = max(1, min(x, anchorRight-min(boxW, max(12, p.AnchorRect.W))))
	}

	p.Rect = rect{X: x, Y: y, W: boxW, H: boxH}
	bodyY := y + 1
	if hasTabRow {
		bodyY = y + 3
	}
	p.BodyRect = rect{X: x + 2, Y: bodyY, W: innerW, H: contentH}
	p.VisibleH = contentH
	p.TabHits = p.TabHits[:0]
	p.ActionHits = p.ActionHits[:0]

	a.screen.HideCursor()
	// Subtle vertical drop shadow along the right edge, never overlapping the status bar row.
	if !a.usesTerminalPalette() && x+boxW < w && y+1 < h-1 {
		shadowH := min(boxH, h-1-(y+1))
		if shadowH > 0 {
			a.fill(rect{x + boxW, y + 1, 1, shadowH}, a.base.Background(a.colors.shadow))
		}
	}

	a.fill(p.Rect, a.chrome)
	border := a.chrome.Foreground(a.colors.border)
	a.put(x, y, boxW, "╭"+strings.Repeat("─", max(0, boxW-2))+"╮", border)
	a.put(x, y+boxH-1, boxW, "╰"+strings.Repeat("─", max(0, boxW-2))+"╯", border)
	for row := y + 1; row < y+boxH-1; row++ {
		a.put(x, row, 1, "│", border)
		a.put(x+boxW-1, row, 1, "│", border)
	}

	// Top border: title on the left, live indicator + clickable close glyph on the right.
	rightLimit := x + boxW - 2
	if boxW >= 12 {
		closeRect := rect{X: x + boxW - 4, Y: y, W: 3, H: 1}
		p.CloseRect = closeRect
		closeStyle := a.chrome.Foreground(a.colors.muted)
		if p.HoverAction == "close" {
			closeStyle = a.chrome.Background(a.colors.hover).Foreground(a.colors.danger).Bold(true)
			if a.usesTerminalPalette() {
				closeStyle = a.accent.Reverse(true).Bold(true)
			}
		}
		a.put(closeRect.X, closeRect.Y, closeRect.W, " × ", closeStyle)
		rightLimit = closeRect.X - 1
	} else {
		p.CloseRect = rect{}
	}

	if p.RefreshInterval > 0 || p.Pending {
		badge := " ● LIVE "
		badgeStyle := a.chrome.Foreground(a.colors.success)
		if p.InFlight {
			badgeStyle = a.chrome.Foreground(a.accent.GetForeground())
		}
		bw := text.Width(badge, 4)
		if rightLimit-bw > x+12 {
			a.put(rightLimit-bw, y, bw, badge, badgeStyle)
			rightLimit -= bw + 1
		}
	}

	title := p.Popover.Title
	if title == "" {
		title = p.Name
	}
	if title == "" {
		title = "Details"
	}
	titleAvail := max(0, rightLimit-(x+2)-2)
	if titleAvail > 0 {
		font := a.fontDisplay()
		titleText := " " + fitLabel(title, titleAvail) + " "
		a.put(x+2, y, min(rightLimit-(x+2), text.Width(titleText, 4)), titleText, styleChromeHeading(a.accent.Background(a.chrome.GetBackground()), font))
	}

	// Tab strip + compact right-aligned subtitle + horizontal divider.
	if hasTabRow {
		tabY := y + 1
		tx := x + 2
		endX := x + boxW - 2
		tabsOverflowed := false
		if len(p.Popover.Tabs) > 1 {
			popTabs := p.Popover.Tabs
			avail := max(0, endX-tx)
			pillWidths := make([]int, len(popTabs))
			totalTabsW := 0
			for i, tab := range popTabs {
				pw := text.Width(" "+tab.Title+" ", 4)
				pillWidths[i] = pw
				if i > 0 {
					totalTabsW++
				}
				totalTabsW += pw
			}

			drawTabPill := func(i int, tab plugin.PopoverTab, xPos, maxW int) int {
				pill := " " + tab.Title + " "
				tw := text.Width(pill, 4)
				if tw > maxW {
					if maxW >= 3 {
						pill = " " + fitLabel(tab.Title, maxW-2) + " "
					} else {
						pill = fitLabel(tab.Title, maxW)
					}
					tw = min(maxW, text.Width(pill, 4))
				}
				if tw <= 0 {
					return 0
				}
				st := a.chrome.Background(a.colors.raised).Foreground(a.colors.muted)
				if i == p.ActiveTab {
					st = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
					if a.usesTerminalPalette() {
						st = a.accent.Reverse(true).Bold(true)
					}
				} else if i == p.HoverTab {
					st = a.chrome.Background(a.colors.hover).Foreground(a.base.GetForeground())
					if a.usesTerminalPalette() {
						st = a.base.Underline(true)
					}
				}
				tabRect := rect{X: xPos, Y: tabY, W: tw, H: 1}
				a.fill(tabRect, st)
				a.put(xPos, tabY, tw, pill, st)
				p.TabHits = append(p.TabHits, pluginPopoverTabHit{
					Rect:  tabRect,
					Index: i,
					ID:    tab.ID,
					Title: tab.Title,
				})
				return tw
			}

			if totalTabsW <= avail {
				p.TabScroll = 0
				for i, tab := range popTabs {
					tw := drawTabPill(i, tab, tx, endX-tx)
					tx += tw + 1
				}
			} else {
				tabsOverflowed = true
				prevLbl, nextLbl := " ‹ ", " › "
				btnW, gap := 3, 1
				if avail < 12 {
					prevLbl, nextLbl = "‹", "›"
					btnW, gap = 1, 0
				}
				stripX := tx + btnW + gap
				rightBtnX := endX - btnW
				stripAvail := max(1, rightBtnX-gap-stripX)

				visibleEnd := func(start int) int {
					used := 0
					end := start
					for i := start; i < len(popTabs); i++ {
						need := pillWidths[i]
						if i > start {
							need++
						}
						if i > start && used+need > stripAvail {
							break
						}
						used += need
						end = i + 1
						if used >= stripAvail {
							break
						}
					}
					if end <= start {
						end = min(len(popTabs), start+1)
					}
					return end
				}

				start := max(0, min(p.TabScroll, len(popTabs)-1))
				if p.ActiveTab < start {
					start = p.ActiveTab
				}
				for visibleEnd(start) <= p.ActiveTab && start < p.ActiveTab {
					start++
				}
				for start > 0 && visibleEnd(start-1) == len(popTabs) {
					start--
				}
				p.TabScroll = start
				end := visibleEnd(start)

				drawNavBtn := func(bx int, id, lbl, hint string, hasMore bool) {
					st := a.chrome.Background(a.colors.raised).Foreground(a.colors.muted)
					if hasMore {
						st = a.chrome.Background(a.colors.raised).Foreground(a.base.GetForeground())
					}
					if p.HoverAction == id {
						st = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
						if a.usesTerminalPalette() {
							st = a.accent.Reverse(true).Bold(true)
						}
					} else if a.usesTerminalPalette() && hasMore {
						st = a.chrome.Underline(true)
					}
					r := rect{X: bx, Y: tabY, W: btnW, H: 1}
					a.fill(r, st)
					a.put(bx, tabY, btnW, lbl, st)
					p.ActionHits = append(p.ActionHits, pluginPopoverActionHit{
						Rect:  r,
						ID:    id,
						Label: strings.TrimSpace(lbl),
						Hint:  hint,
					})
				}

				drawNavBtn(tx, "tab-prev", prevLbl, "Previous tab (Shift+Tab)", start > 0)
				curX := stripX
				for i := start; i < end; i++ {
					rem := (rightBtnX - gap) - curX
					if rem <= 0 {
						break
					}
					tw := drawTabPill(i, popTabs[i], curX, rem)
					curX += tw + 1
				}
				counter := fmt.Sprintf("%d/%d", p.ActiveTab+1, len(popTabs))
				cw := text.Width(counter, 4)
				if curX+cw <= rightBtnX-gap {
					a.put(rightBtnX-gap-cw, tabY, cw, counter, a.chrome.Foreground(a.colors.muted))
				}
				drawNavBtn(rightBtnX, "tab-next", nextLbl, "Next tab (Tab)", end < len(popTabs))
				tx = endX
			}
		}
		if p.Popover.Subtitle != "" && !tabsOverflowed {
			subAvail := endX - tx
			if len(p.Popover.Tabs) > 1 {
				subAvail--
			}
			if subAvail >= 8 {
				subText := fitLabel(p.Popover.Subtitle, subAvail)
				sw := text.Width(subText, 4)
				sx := endX - sw
				if len(p.Popover.Tabs) <= 1 {
					sx = x + 2
				}
				a.put(sx, tabY, sw, subText, a.chrome.Foreground(a.colors.muted))
			}
		}
		a.put(x, y+2, boxW, "├"+strings.Repeat("─", max(0, boxW-2))+"┤", border)
	}

	// Scrollable Markdown body for active tab.
	var activeLines []markdownLine
	if p.ActiveTab >= 0 && p.ActiveTab < len(p.RenderedTabs) {
		activeLines = p.RenderedTabs[p.ActiveTab]
	}
	maxTop := max(0, len(activeLines)-contentH)
	p.Top = max(0, min(p.Top, maxTop))

	scrollable := len(activeLines) > contentH
	drawW := innerW
	if scrollable && innerW > 4 {
		drawW = innerW - 1
	}
	for i := 0; i < contentH && p.Top+i < len(activeLines); i++ {
		a.drawMarkdownLine(x+2, bodyY+i, drawW, activeLines[p.Top+i], a.chrome)
	}
	if scrollable && contentH > 0 {
		sbX := x + boxW - 2
		thumbH := max(1, (contentH*contentH)/len(activeLines))
		thumbY := 0
		if maxTop > 0 && contentH > thumbH {
			thumbY = (p.Top * (contentH - thumbH)) / maxTop
		}
		for i := 0; i < contentH; i++ {
			glyph := "│"
			st := a.chrome.Foreground(a.colors.border)
			if i >= thumbY && i < thumbY+thumbH {
				glyph = "┃"
				st = a.chrome.Foreground(a.colors.muted)
			}
			a.put(sbX, bodyY+i, 1, glyph, st)
		}
	}

	// Footer action bar (Refresh / Config on the left, compact hint / scroll position on the right).
	footerY := y + boxH - 2
	fx := x + 2
	fEnd := x + boxW - 2

	type footerBtn struct {
		id, label, hint string
	}
	var btns []footerBtn
	refreshLbl := "Refresh"
	if p.InFlight {
		refreshLbl = "Refreshing…"
	}
	btns = append(btns, footerBtn{"refresh", refreshLbl, "Refresh details (a)"})
	if a.pluginPopoverHasSettings() {
		btns = append(btns, footerBtn{"config", "Config", "Configure plugin settings (g)"})
	}
	for _, b := range btns {
		pill := " " + b.label + " "
		bw := text.Width(pill, 4)
		if fx+bw > fEnd {
			break
		}
		st := a.chrome.Background(a.colors.raised).Foreground(a.base.GetForeground())
		if p.HoverAction == b.id {
			st = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
			if a.usesTerminalPalette() {
				st = a.accent.Reverse(true).Bold(true)
			}
		} else if a.usesTerminalPalette() {
			st = a.chrome.Underline(true)
		}
		r := rect{X: fx, Y: footerY, W: bw, H: 1}
		a.fill(r, st)
		a.put(fx, footerY, bw, pill, st)
		p.ActionHits = append(p.ActionHits, pluginPopoverActionHit{
			Rect:  r,
			ID:    b.id,
			Label: b.label,
			Hint:  b.hint,
		})
		fx += bw + 1
	}

	var hintCandidates []string
	if scrollable {
		pos := fmt.Sprintf("%d–%d/%d", p.Top+1, min(len(activeLines), p.Top+contentH), len(activeLines))
		if len(p.Popover.Tabs) > 1 {
			hintCandidates = append(hintCandidates, pos+" · Tab ⇄ · Esc", pos+" · Esc", pos)
		} else {
			hintCandidates = append(hintCandidates, pos+" · Esc", pos)
		}
	} else if p.Popover.Footer != "" {
		hintCandidates = append(hintCandidates, p.Popover.Footer)
	} else if len(p.Popover.Tabs) > 1 {
		hintCandidates = append(hintCandidates, "Tab ⇄ · Esc Close", "Tab · Esc", "Esc")
	} else {
		hintCandidates = append(hintCandidates, "Esc Close", "Esc")
	}
	hintAvail := fEnd - fx - 1
	for _, cand := range hintCandidates {
		cw := text.Width(cand, 4)
		if cw <= hintAvail && cw > 0 {
			a.put(fEnd-cw, footerY, cw, cand, a.chrome.Foreground(a.colors.muted))
			break
		}
	}
}

type pluginPopoverOverlay struct{}

func (pluginPopoverOverlay) Active(a *App) bool {
	return a.pluginPopover != nil && a.modal == nil
}

func (pluginPopoverOverlay) Render(a *App) { a.drawPluginPopover() }

func (pluginPopoverOverlay) HandleKey(a *App, e *tcell.EventKey, name string) bool {
	p := a.pluginPopover
	if p == nil || p.Popover == nil {
		return false
	}
	tabs := popoverTabsFor(p.Popover)
	var lineCount int
	if p.ActiveTab >= 0 && p.ActiveTab < len(p.RenderedTabs) {
		lineCount = len(p.RenderedTabs[p.ActiveTab])
	}
	maxTop := max(0, lineCount-max(1, p.VisibleH))

	switch name {
	case "escape":
		a.closePluginPopover()
		return true
	case "tab", "right", "l":
		if len(tabs) > 1 {
			a.switchPluginPopoverTab(p.ActiveTab + 1)
			return true
		}
	case "shift+tab", "left", "h":
		if len(tabs) > 1 {
			a.switchPluginPopoverTab(p.ActiveTab - 1)
			return true
		}
	case "up", "k":
		p.Top = max(0, p.Top-1)
		return true
	case "down", "j":
		p.Top = min(maxTop, p.Top+1)
		return true
	case "pageup":
		p.Top = max(0, p.Top-max(1, p.VisibleH-1))
		return true
	case "pagedown":
		p.Top = min(maxTop, p.Top+max(1, p.VisibleH-1))
		return true
	case "home":
		p.Top = 0
		return true
	case "end":
		p.Top = maxTop
		return true
	case "a", "r":
		a.refreshPluginPopover(true)
		return true
	case "g":
		if a.pluginPopoverHasSettings() {
			a.configurePluginPopover()
			return true
		}
	default:
		if len(tabs) > 1 && len(name) == 1 && name[0] >= '1' && name[0] <= '8' && e != nil && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			idx := int(name[0] - '1')
			if idx < len(tabs) {
				a.switchPluginPopoverTab(idx)
				return true
			}
		}
	}
	// Any other key (e.g. typing, command palette, global shortcuts) dismisses the
	// popover cleanly and passes through to the underlying editor/workbench.
	a.closePluginPopover()
	return false
}

func (pluginPopoverOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	p := a.pluginPopover
	if p == nil || p.Popover == nil {
		return false
	}
	if p.Rect.contains(x, y) {
		if wheel != 0 {
			if y == p.Rect.Y+1 && len(p.Popover.Tabs) > 1 {
				if wheel > 0 {
					a.switchPluginPopoverTab(p.ActiveTab + 1)
				} else {
					a.switchPluginPopoverTab(p.ActiveTab - 1)
				}
				return true
			}
			var lineCount int
			if p.ActiveTab >= 0 && p.ActiveTab < len(p.RenderedTabs) {
				lineCount = len(p.RenderedTabs[p.ActiveTab])
			}
			maxTop := max(0, lineCount-max(1, p.VisibleH))
			p.Top = max(0, min(maxTop, p.Top+wheel))
			return true
		}
		p.HoverTab = -1
		p.HoverAction = ""
		a.hoverHint = ""
		if p.CloseRect.W > 0 && p.CloseRect.contains(x, y) {
			p.HoverAction = "close"
			a.hoverHint = "Close popover (Esc)"
			if fresh {
				a.closePluginPopover()
				a.drag = "pluginPopover"
			}
			return true
		}
		for _, tab := range p.TabHits {
			if tab.Rect.contains(x, y) {
				p.HoverTab = tab.Index
				a.hoverHint = "Switch to " + tab.Title
				if fresh {
					a.switchPluginPopoverTab(tab.Index)
					a.drag = "pluginPopover"
				}
				return true
			}
		}
		for _, act := range p.ActionHits {
			if act.Rect.contains(x, y) {
				p.HoverAction = act.ID
				a.hoverHint = act.Hint
				if fresh {
					a.drag = "pluginPopover"
					switch act.ID {
					case "tab-prev":
						a.switchPluginPopoverTab(p.ActiveTab - 1)
					case "tab-next":
						a.switchPluginPopoverTab(p.ActiveTab + 1)
					case "refresh":
						a.refreshPluginPopover(true)
					case "config":
						a.configurePluginPopover()
					}
				}
				return true
			}
		}
		if fresh {
			a.drag = "pluginPopover"
		}
		return true
	}

	p.HoverTab = -1
	p.HoverAction = ""
	if fresh {
		// Clicking the status bar anchor toggles the popover closed without reopening.
		if p.AnchorRect.W > 0 && p.AnchorRect.contains(x, y) {
			a.closePluginPopover()
			a.drag = "pluginPopover"
			return true
		}
		// Clicking anywhere else automatically dismisses the popover and lets the click proceed.
		a.closePluginPopover()
	}
	return false
}
