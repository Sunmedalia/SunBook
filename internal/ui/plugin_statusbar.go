package ui

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

const maxStatusBarPluginItems = 4

type pluginStatusBarKey struct {
	PluginID string
	ItemID   string
}

type pluginStatusBarState struct {
	Text       string
	ShortText  string
	Tooltip    string
	Tone       string
	HasValue   bool
	InFlight   bool
	NextPoll   time.Time
	Interval   time.Duration
	Generation uint64
	FailCount  int
}

func (a *App) ensurePluginStatusBarsMap() {
	if a.pluginStatusBars == nil {
		a.pluginStatusBars = make(map[pluginStatusBarKey]*pluginStatusBarState)
	}
}

func (a *App) pluginSettingsGen(pluginID string) uint64 {
	return a.pluginSettingsVersion[pluginID]
}

func (a *App) syncPluginStatusBars() {
	a.ensurePluginStatusBarsMap()
	active := make(map[pluginStatusBarKey]plugin.StatusBarItem)
	for _, s := range a.pluginStatuses {
		if s.State != plugin.Ready && s.State != plugin.Busy {
			continue
		}
		for _, sb := range s.Entry.Manifest.StatusBar {
			active[pluginStatusBarKey{PluginID: s.Entry.Manifest.ID, ItemID: sb.ID}] = sb
		}
	}
	changed := false
	for key, st := range a.pluginStatusBars {
		if _, ok := active[key]; !ok {
			if st.HasValue && st.Text != "" {
				changed = true
			}
			delete(a.pluginStatusBars, key)
		}
	}
	now := time.Now()
	for key, sb := range active {
		if existing, ok := a.pluginStatusBars[key]; ok {
			if existing.Interval <= 0 {
				existing.Interval = sb.EffectiveInterval()
			}
			continue
		}
		a.pluginStatusBars[key] = &pluginStatusBarState{
			Interval:   sb.EffectiveInterval(),
			NextPoll:   now,
			Generation: 1,
		}
		if sb.Placeholder != "" {
			changed = true
		}
	}
	if changed {
		a.invalidate()
	}
	a.syncPluginPopoverWithStatuses()
}

func (a *App) refreshPluginStatusBarsFor(pluginID string) {
	a.refreshPluginPopoverForSettings(pluginID)
	if len(a.pluginStatusBars) == 0 {
		return
	}
	now := time.Now()
	for key, st := range a.pluginStatusBars {
		if key.PluginID != pluginID {
			continue
		}
		st.Generation++
		st.InFlight = false
		st.FailCount = 0
		st.NextPoll = now
	}
}

// resetPluginStatusBars clears rendered values and forces an immediate fresh
// poll on workspace switch or SSH connect/disconnect/reconnect so metrics or
// host-scoped widgets from a previous host never remain visible.
func (a *App) resetPluginStatusBars() {
	if len(a.pluginStatusBars) == 0 {
		return
	}
	now := time.Now()
	changed := false
	for _, st := range a.pluginStatusBars {
		if st.HasValue || st.Text != "" {
			changed = true
		}
		st.Text = ""
		st.ShortText = ""
		st.Tooltip = ""
		st.Tone = ""
		st.HasValue = false
		st.InFlight = false
		st.FailCount = 0
		st.Generation++
		st.NextPoll = now
	}
	if changed {
		a.invalidate()
	}
}

func (a *App) applyPluginStatusBarResult(pluginID, command string, settingsGen uint64, sb *plugin.StatusBarResult) {
	if sb == nil || settingsGen != a.pluginSettingsGen(pluginID) {
		return
	}
	a.ensurePluginStatusBarsMap()
	var manifest plugin.Manifest
	found := false
	for _, s := range a.pluginStatuses {
		if s.Entry.Manifest.ID == pluginID && (s.State == plugin.Ready || s.State == plugin.Busy) {
			manifest = s.Entry.Manifest
			found = true
			break
		}
	}
	if !found || len(manifest.StatusBar) == 0 {
		return
	}
	now := time.Now()
	matched := false
	updateItem := func(item plugin.StatusBarItem) {
		key := pluginStatusBarKey{PluginID: pluginID, ItemID: item.ID}
		st := a.pluginStatusBars[key]
		if st == nil {
			st = &pluginStatusBarState{Interval: item.EffectiveInterval(), Generation: 1}
			a.pluginStatusBars[key] = st
		}
		interval := item.EffectiveInterval()
		if sb.IntervalSeconds > 0 {
			interval = time.Duration(sb.IntervalSeconds) * time.Second
		}
		changed := !st.HasValue || st.Text != sb.Text || st.ShortText != sb.ShortText || st.Tooltip != sb.Tooltip || st.Tone != sb.Tone
		st.Text = sb.Text
		st.ShortText = sb.ShortText
		st.Tooltip = sb.Tooltip
		st.Tone = sb.Tone
		st.HasValue = true
		st.FailCount = 0
		st.Interval = interval
		st.NextPoll = now.Add(interval)
		if changed {
			a.invalidate()
		}
	}
	for _, item := range manifest.StatusBar {
		if item.Command == command {
			updateItem(item)
			matched = true
		}
	}
	if !matched && len(manifest.StatusBar) == 1 {
		updateItem(manifest.StatusBar[0])
	}
}

func (a *App) forEachPollableStatusBar(fn func(status plugin.Status, item plugin.StatusBarItem, key pluginStatusBarKey, st *pluginStatusBarState)) {
	if a.plugins == nil || len(a.pluginStatusBars) == 0 {
		return
	}
	for _, s := range a.pluginStatuses {
		if s.State != plugin.Ready {
			continue
		}
		id := s.Entry.Manifest.ID
		for _, item := range s.Entry.Manifest.StatusBar {
			key := pluginStatusBarKey{PluginID: id, ItemID: item.ID}
			st := a.pluginStatusBars[key]
			if st == nil || st.InFlight || st.NextPoll.IsZero() {
				continue
			}
			fn(s, item, key, st)
		}
	}
}

func (a *App) nextPluginStatusBarWake(now time.Time) time.Time {
	var due time.Time
	a.forEachPollableStatusBar(func(_ plugin.Status, _ plugin.StatusBarItem, _ pluginStatusBarKey, st *pluginStatusBarState) {
		if due.IsZero() || st.NextPoll.Before(due) {
			due = st.NextPoll
		}
	})
	return due
}

func (a *App) runScheduledPluginStatusBars(now time.Time) {
	a.forEachPollableStatusBar(func(s plugin.Status, item plugin.StatusBarItem, key pluginStatusBarKey, st *pluginStatusBarState) {
		if now.Before(st.NextPoll) {
			return
		}
		id := s.Entry.Manifest.ID
		manifest := s.Entry.Manifest
		values, err := manifest.ResolveSettings(a.effectivePluginSettings(id))
		if err != nil {
			st.FailCount++
			st.NextPoll = now.Add(statusBarBackoff(item.EffectiveInterval(), st.FailCount))
			return
		}
		st.InFlight = true
		gen := st.Generation
		settingsGen := a.pluginSettingsGen(id)
		wsGen := a.workspaceGen
		ws := a.workspace()
		wsCtx := a.workspaceContextForPlugin()
		defaultInterval := item.EffectiveInterval()
		cmd := item.Command
		go func() {
			hm, hmErr := a.fetchHostMetricsForPlugin(a.ctx, ws, wsGen, manifest, values, false)
			res, invokeErr := a.plugins.InvokeStatusBarWithContext(a.ctx, id, plugin.Invocation{
				Command:          cmd,
				Settings:         values,
				Workspace:        wsCtx,
				HostMetrics:      hm,
				HostMetricsError: hmErr,
			})
			a.postQuiet(func() {
				if a.workspaceGen != wsGen {
					return
				}
				cur := a.pluginStatusBars[key]
				if cur == nil || cur.Generation != gen {
					return
				}
				cur.InFlight = false
				if settingsGen != a.pluginSettingsGen(id) {
					cur.NextPoll = time.Now()
					return
				}
				if errors.Is(invokeErr, plugin.ErrPluginBusy) {
					retry := cur.Interval
					if retry <= 0 || retry > 2*time.Second {
						retry = 2 * time.Second
					}
					cur.NextPoll = time.Now().Add(retry)
					return
				}
				if invokeErr != nil || res.StatusBar == nil {
					cur.FailCount++
					cur.NextPoll = time.Now().Add(statusBarBackoff(defaultInterval, cur.FailCount))
					if cur.FailCount >= 3 && cur.HasValue {
						cur.HasValue = false
						cur.Text = ""
						cur.ShortText = ""
						cur.Tooltip = ""
						cur.Tone = ""
						a.invalidate()
					}
					return
				}
				sb := res.StatusBar
				cur.FailCount = 0
				interval := defaultInterval
				if sb.IntervalSeconds > 0 {
					interval = time.Duration(sb.IntervalSeconds) * time.Second
				}
				cur.Interval = interval
				cur.NextPoll = time.Now().Add(interval)
				changed := !cur.HasValue || cur.Text != sb.Text || cur.ShortText != sb.ShortText || cur.Tooltip != sb.Tooltip || cur.Tone != sb.Tone
				cur.Text = sb.Text
				cur.ShortText = sb.ShortText
				cur.Tooltip = sb.Tooltip
				cur.Tone = sb.Tone
				cur.HasValue = true
				if changed {
					a.invalidate()
				}
			})
		}()
	})
}

func statusBarBackoff(base time.Duration, fails int) time.Duration {
	if base <= 0 {
		base = 2 * time.Second
	}
	shift := min(max(fails-1, 0), 4)
	d := base << shift
	if d > 60*time.Second {
		return 60 * time.Second
	}
	return d
}

type statusBarCandidate struct {
	pluginID   string
	pluginName string
	itemID     string
	onClick    string
	clickTitle string
	priority   int
	text       string
	shortText  string
	tooltip    string
	tone       string
}

func (a *App) statusBarPluginCandidates() []statusBarCandidate {
	var out []statusBarCandidate
	for _, s := range a.pluginStatuses {
		if s.State != plugin.Ready && s.State != plugin.Busy {
			continue
		}
		m := s.Entry.Manifest
		if len(m.StatusBar) == 0 {
			continue
		}
		titles := make(map[string]string, len(m.Commands))
		for _, c := range m.Commands {
			titles[c.ID] = c.Title
		}
		for _, sb := range m.StatusBar {
			key := pluginStatusBarKey{PluginID: m.ID, ItemID: sb.ID}
			st := a.pluginStatusBars[key]
			var label, shortLabel, tooltip, tone string
			if st != nil && st.HasValue {
				label = st.Text
				shortLabel = st.ShortText
				tooltip = st.Tooltip
				tone = st.Tone
			} else if sb.Placeholder != "" {
				label = sb.Placeholder
				tone = "muted"
			}
			if strings.TrimSpace(label) == "" {
				continue
			}
			out = append(out, statusBarCandidate{
				pluginID:   m.ID,
				pluginName: m.Name,
				itemID:     sb.ID,
				onClick:    sb.OnClick,
				clickTitle: titles[sb.OnClick],
				priority:   sb.Priority,
				text:       label,
				shortText:  shortLabel,
				tooltip:    tooltip,
				tone:       tone,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].priority != out[j].priority {
			return out[i].priority > out[j].priority
		}
		if out[i].pluginID != out[j].pluginID {
			return out[i].pluginID < out[j].pluginID
		}
		return out[i].itemID < out[j].itemID
	})
	if len(out) > maxStatusBarPluginItems {
		out = out[:maxStatusBarPluginItems]
	}
	return out
}

func (a *App) statusBarToneStyle(base tcell.Style, tone string) tcell.Style {
	switch tone {
	case "muted":
		return base.Foreground(a.colors.muted)
	case "accent":
		return base.Foreground(a.accent.GetForeground())
	case "success":
		return base.Foreground(a.colors.success)
	case "warning":
		return base.Foreground(a.colors.warning).Bold(true)
	case "danger":
		return base.Foreground(a.colors.danger).Bold(true)
	default:
		return base.Foreground(a.base.GetForeground())
	}
}

// drawPluginStatusBarItems renders ready plugin status bar widgets right-aligned
// immediately to the left of rightX, leaving minX untouched. It returns the
// leftmost x coordinate occupied by the plugin status bar region (or rightX if
// nothing was drawn).
func (a *App) drawPluginStatusBarItems(y, minX, rightX int, style tcell.Style) int {
	candidates := a.statusBarPluginCandidates()
	if len(candidates) == 0 {
		return rightX
	}
	// Reserve 3 cols (" │ ") before rightX and at least 1 gap after minX.
	budget := rightX - 3 - minX
	if budget <= 0 {
		return rightX
	}
	type placedItem struct {
		cand  statusBarCandidate
		label string
		width int
	}
	var placed []placedItem
	used := 0
	for _, c := range candidates {
		sep := 0
		if len(placed) > 0 {
			sep = 3 // " │ "
		}
		w := text.Width(c.text, 4)
		chosen := c.text
		if w <= 0 || used+sep+w > budget {
			if c.shortText != "" {
				sw := text.Width(c.shortText, 4)
				if sw > 0 && used+sep+sw <= budget {
					chosen = c.shortText
					w = sw
				} else {
					continue
				}
			} else {
				continue
			}
		}
		placed = append(placed, placedItem{cand: c, label: chosen, width: w})
		used += sep + w
	}
	if len(placed) == 0 {
		return rightX
	}
	startX := rightX - 3 - used
	x := startX
	sepStyle := style.Foreground(a.colors.border)
	for i, item := range placed {
		if i > 0 {
			a.put(x+1, y, 1, "│", sepStyle)
			x += 3
		}
		itemStyle := a.statusBarToneStyle(style, item.cand.tone)
		cmdID := ""
		if item.cand.onClick != "" {
			cmdID = pluginCommandID(item.cand.pluginID, item.cand.onClick)
			if a.hoverCommand == cmdID {
				itemStyle = itemStyle.Background(a.colors.hover)
			}
		}
		a.put(x, y, item.width, item.label, itemStyle)
		if a.pluginStatusBarRects == nil {
			a.pluginStatusBarRects = make(map[string]rect)
		}
		a.pluginStatusBarRects[item.cand.pluginID] = rect{x, y, item.width, 1}
		if cmdID != "" {
			hint := item.cand.tooltip
			if hint == "" {
				hint = item.cand.pluginName
				if item.cand.clickTitle != "" {
					hint += ": " + item.cand.clickTitle
				}
			}
			a.buttons = append(a.buttons, button{
				rect:    rect{x, y, item.width, 1},
				Command: cmdID,
				Hint:    hint,
			})
		}
		x += item.width
	}
	a.put(rightX-2, y, 1, "│", sepStyle)
	return startX
}
