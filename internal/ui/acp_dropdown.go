package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
	"sunbook/internal/text"
)

type acpDropdownItem struct {
	ID       string
	Label    string
	Detail   string
	Active   bool
	Tone     string // "" | "success" | "info" | "warning" | "danger"
	OnSelect func()
}

// acpDropdownMenu renders an anchored popup list directly above a composer footer pill
// (Effort selector or Mode selector), avoiding heavy full-screen modals for quick choices.
type acpDropdownMenu struct {
	Kind     string // "effort" | "mode"
	Title    string
	AnchorX  int
	AnchorY  int
	Rect     rect
	List     rect
	Items    []acpDropdownItem
	Selected int
	Top      int
}

type acpDropdownOverlay struct{}

func (acpDropdownOverlay) Active(a *App) bool {
	return a.acp != nil && a.acp.open && a.acp.dropdown != nil && len(a.acp.dropdown.Items) > 0
}

func (acpDropdownOverlay) Render(a *App) {
	a.drawACPDropdown()
}

func (acpDropdownOverlay) HandleKey(a *App, _ *tcell.EventKey, name string) bool {
	return a.acpDropdownKey(name)
}

func (acpDropdownOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	a.clearWorkbenchHover()
	a.acpDropdownMouse(x, y, fresh, wheel)
	if fresh {
		a.drag = "acpDropdown"
	}
	return true
}

func (a *App) closeACPDropdown() {
	if a.acp != nil {
		a.acp.dropdown = nil
	}
}

func (a *App) openACPEffortDropdown(anchorX, anchorY int) {
	st := a.ensureACP()
	if st.dropdown != nil && st.dropdown.Kind == "effort" {
		st.dropdown = nil
		a.invalidate()
		return
	}
	cur := strings.ToLower(strings.TrimSpace(a.cfg.NativeAgent.ReasoningEffort))
	opts := []struct {
		id, label, detail string
	}{
		{"", "off", "Disabled (fastest)"},
		{"low", "low", "Light (~2k thinking)"},
		{"medium", "medium", "Balanced (~4k thinking)"},
		{"high", "high", "Deep (~8k thinking)"},
		{"max", "max", "Maximum (~16k thinking)"},
	}
	items := make([]acpDropdownItem, 0, len(opts))
	selected := 0
	for i, o := range opts {
		o := o
		active := cur == o.id
		if active {
			selected = i
		}
		items = append(items, acpDropdownItem{
			ID:     o.id,
			Label:  o.label,
			Detail: o.detail,
			Active: active,
			OnSelect: func() {
				a.setNativeAgentEffort(o.id)
			},
		})
	}
	st.dropdown = &acpDropdownMenu{
		Kind:     "effort",
		Title:    "Reasoning Effort",
		AnchorX:  anchorX,
		AnchorY:  anchorY,
		Items:    items,
		Selected: selected,
	}
	a.invalidate()
}

func (a *App) setNativeAgentEffort(effort string) {
	effort = strings.ToLower(strings.TrimSpace(effort))
	a.cfg.NativeAgent.ReasoningEffort = effort
	a.persistNativeAgentConfig()
	if a.acp != nil && a.acp.nativeSession != nil {
		a.acp.nativeSession.SetReasoningEffort(effort)
	}
	lbl := effort
	if lbl == "" {
		lbl = "off"
	}
	a.notify("Reasoning Effort: " + lbl)
	a.invalidate()
}

func (a *App) openACPModeDropdown(anchorX, anchorY int) {
	st := a.ensureACP()
	if st.dropdown != nil && st.dropdown.Kind == "mode" {
		st.dropdown = nil
		a.invalidate()
		return
	}
	if st.modes == nil || len(st.modes.AvailableModes) == 0 {
		a.notify("Active agent does not advertise switchable modes")
		return
	}
	items := make([]acpDropdownItem, 0, len(st.modes.AvailableModes))
	selected := 0
	for i, m := range st.modes.AvailableModes {
		m := m
		active := m.ID == st.modes.CurrentModeID
		if active {
			selected = i
		}
		tone := ""
		switch strings.ToLower(m.ID) {
		case "auto", "code":
			tone = "success"
		case "plan":
			tone = "info"
		case "ask":
			tone = "folder"
		case "bypass":
			tone = "danger"
		}
		items = append(items, acpDropdownItem{
			ID:     m.ID,
			Label:  m.Name,
			Detail: m.Description,
			Active: active,
			Tone:   tone,
			OnSelect: func() {
				a.applyACPModeChoice(m.ID, m.Name)
			},
		})
	}
	st.dropdown = &acpDropdownMenu{
		Kind:     "mode",
		Title:    "Agent Mode",
		AnchorX:  anchorX,
		AnchorY:  anchorY,
		Items:    items,
		Selected: selected,
	}
	a.invalidate()
}

func (a *App) applyACPModeChoice(modeID, modeName string) {
	if a.acp == nil {
		return
	}
	st := a.acp
	if st.nativeSession == nil && st.client == nil {
		// Allow setting default mode even before first session start for Native Agent.
		if isNativeAgentID(st.agentID) {
			a.cfg.NativeAgent.DefaultMode = modeID
			a.persistNativeAgentConfig()
			if st.modes != nil {
				st.modes.CurrentModeID = modeID
			}
			a.notify("Agent mode: " + modeName)
			a.invalidate()
			return
		}
		a.notify("Agent session is no longer active")
		return
	}
	if st.nativeSession != nil {
		if err := st.nativeSession.SetMode(modeID); err != nil {
			a.notify("Switch mode failed: " + err.Error())
			return
		}
		if a.acp != nil && a.acp.modes != nil {
			a.acp.modes.CurrentModeID = st.nativeSession.Mode()
		}
		a.notify("Mode: " + modeName)
		a.invalidate()
		return
	}
	cl, sid, seq := st.client, st.sessionID, st.connectSeq
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
		defer cancel()
		err := cl.SetMode(ctx, sid, modeID)
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != seq {
					return
				}
				if err != nil {
					a.notify("Switch mode failed: " + err.Error())
					return
				}
				if a.acp.modes != nil {
					a.acp.modes.CurrentModeID = modeID
				}
				a.notify("Mode: " + modeName)
				a.invalidate()
			})
		})
	}()
}

func (a *App) openACPConfigOptionDropdown(configID string, anchorX, anchorY int) {
	st := a.ensureACP()
	kind := "cfg:" + configID
	if st.dropdown != nil && st.dropdown.Kind == kind {
		st.dropdown = nil
		a.invalidate()
		return
	}
	var target *acp.SessionConfigOption
	for i := range st.configOptions {
		if st.configOptions[i].ID == configID {
			target = &st.configOptions[i]
			break
		}
	}
	if target == nil || len(target.Options) == 0 {
		a.notify("No selectable values advertised for option " + configID)
		return
	}
	optID := target.ID
	optName := target.Name
	if optName == "" {
		optName = optID
	}
	items := make([]acpDropdownItem, 0, len(target.Options))
	selected := 0
	for i, val := range target.Options {
		val := val
		active := val.Value == target.CurrentValue
		if active {
			selected = i
		}
		lbl := val.Name
		if lbl == "" {
			lbl = val.Value
		}
		det := val.Description
		if val.Group != "" {
			if det != "" {
				det = "[" + val.Group + "] " + det
			} else {
				det = val.Group
			}
		}
		items = append(items, acpDropdownItem{
			ID:     val.Value,
			Label:  lbl,
			Detail: det,
			Active: active,
			OnSelect: func() {
				a.applyACPConfigOption(optID, optName, val.Value, lbl)
			},
		})
	}
	st.dropdown = &acpDropdownMenu{
		Kind:     kind,
		Title:    optName,
		AnchorX:  anchorX,
		AnchorY:  anchorY,
		Items:    items,
		Selected: selected,
	}
	a.invalidate()
}

func (a *App) applyACPConfigOption(configID, configName, value, valueLabel string) {
	if a.acp == nil || a.acp.client == nil || a.acp.sessionID == "" {
		a.notify("ACP session is not connected")
		return
	}
	st := a.acp
	cl, sid, seq := st.client, st.sessionID, st.connectSeq
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		res, err := cl.SetConfigOption(ctx, sid, configID, value)
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != seq {
					return
				}
				if err != nil {
					a.notify(fmt.Sprintf("Set %s failed: %v", configName, err))
					return
				}
				if len(res.ConfigOptions) > 0 {
					a.acp.configOptions = res.ConfigOptions
				} else {
					for i := range a.acp.configOptions {
						if a.acp.configOptions[i].ID == configID {
							a.acp.configOptions[i].CurrentValue = value
							break
						}
					}
				}
				// Keep st.modes aligned if the agent represents mode via a config option.
				if strings.EqualFold(configID, "mode") && a.acp.modes != nil {
					a.acp.modes.CurrentModeID = value
				}
				disp := valueLabel
				if disp == "" {
					disp = value
				}
				a.notify(configName + ": " + disp)
				a.invalidate()
			})
		})
	}()
}

func (a *App) openACPModelDropdown(anchorX, anchorY int) {
	st := a.ensureACP()
	if st.dropdown != nil && st.dropdown.Kind == "acpModel" {
		st.dropdown = nil
		a.invalidate()
		return
	}
	if st.models == nil || len(st.models.AvailableModels) == 0 {
		a.notify("Active ACP agent does not advertise selectable models")
		return
	}
	items := make([]acpDropdownItem, 0, len(st.models.AvailableModels))
	selected := 0
	for i, m := range st.models.AvailableModels {
		m := m
		active := m.ModelID == st.models.CurrentModelID
		if active {
			selected = i
		}
		lbl := m.Name
		if lbl == "" {
			lbl = m.ModelID
		}
		items = append(items, acpDropdownItem{
			ID:     m.ModelID,
			Label:  lbl,
			Detail: m.Description,
			Active: active,
			OnSelect: func() {
				a.applyACPModelChoice(m.ModelID, lbl)
			},
		})
	}
	st.dropdown = &acpDropdownMenu{
		Kind:     "acpModel",
		Title:    "Model",
		AnchorX:  anchorX,
		AnchorY:  anchorY,
		Items:    items,
		Selected: selected,
	}
	a.invalidate()
}

func (a *App) applyACPModelChoice(modelID, modelName string) {
	if a.acp == nil || a.acp.client == nil || a.acp.sessionID == "" {
		a.notify("ACP session is not connected")
		return
	}
	st := a.acp
	cl, sid, seq := st.client, st.sessionID, st.connectSeq
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		err := cl.SetModel(ctx, sid, modelID)
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != seq {
					return
				}
				if err != nil {
					a.notify("Switch model failed: " + err.Error())
					return
				}
				if a.acp.models != nil {
					a.acp.models.CurrentModelID = modelID
				}
				a.notify("Model: " + modelName)
				a.invalidate()
			})
		})
	}()
}

func (a *App) drawACPDropdown() {
	if a.acp == nil || !a.acp.open || a.acp.dropdown == nil || len(a.acp.dropdown.Items) == 0 {
		return
	}
	dd := a.acp.dropdown
	w, h := a.screen.Size()
	if w < 24 || h < 8 {
		a.acp.dropdown = nil
		return
	}

	maxRows := min(len(dd.Items), max(1, min(8, dd.AnchorY-2)))
	if maxRows < 1 {
		a.acp.dropdown = nil
		return
	}

	// Compute compact natural width clamped to panel / screen width.
	maxLabel := 0
	maxDetail := 0
	for _, it := range dd.Items {
		if lw := text.Width(it.Label, 4); lw > maxLabel {
			maxLabel = lw
		}
		if dw := text.Width(it.Detail, 4); dw > maxDetail {
			maxDetail = dw
		}
	}
	wantW := 6 + maxLabel + 2 + min(34, maxDetail) + 2
	maxAvailW := w - 2
	if a.acp.panelRect.W > 12 {
		maxAvailW = min(maxAvailW, max(28, a.acp.panelRect.W-2))
	}
	width := max(22, min(wantW, min(56, maxAvailW)))
	boxH := maxRows + 2

	x := dd.AnchorX
	if x+width > w-1 {
		x = w - 1 - width
	}
	if a.acp.panelRect.W > 0 && x < a.acp.panelRect.X+1 {
		x = a.acp.panelRect.X + 1
	}
	if x < 1 {
		x = 1
	}
	y := dd.AnchorY - boxH
	if y < 1 {
		y = 1
	}

	dd.Rect = rect{x, y, width, boxH}
	dd.List = rect{x + 1, y + 1, width - 2, maxRows}
	dd.Selected = max(0, min(dd.Selected, len(dd.Items)-1))
	dd.Top = max(0, min(dd.Top, len(dd.Items)-maxRows))
	if dd.Selected < dd.Top {
		dd.Top = dd.Selected
	} else if dd.Selected >= dd.Top+maxRows {
		dd.Top = dd.Selected - maxRows + 1
	}

	a.screen.HideCursor()
	bg := a.chrome
	border := bg.Foreground(a.colors.border)
	a.fill(dd.Rect, bg)
	a.put(x, y, width, "╭"+strings.Repeat("─", max(0, width-2))+"╮", border)
	a.put(x, y+boxH-1, width, "╰"+strings.Repeat("─", max(0, width-2))+"╯", border)
	if dd.Title != "" && width > 6 {
		hdr := " " + dd.Title + " "
		a.put(x+2, y, max(1, width-4), fitLabel(hdr, max(1, width-4)), bg.Foreground(a.accent.GetForeground()).Bold(true))
	}
	for row := 0; row < maxRows; row++ {
		idx := dd.Top + row
		it := dd.Items[idx]
		rowY := y + 1 + row
		rowStyle := bg
		if idx == dd.Selected {
			rowStyle = a.selected
		}
		a.fill(rect{x + 1, rowY, width - 2, 1}, rowStyle)
		a.put(x, rowY, 1, "│", border)
		a.put(x+width-1, rowY, 1, "│", border)

		mark := " "
		markStyle := rowStyle.Foreground(a.accent.GetForeground()).Bold(true)
		if it.Active {
			mark = "✓"
		}
		a.put(x+2, rowY, 1, mark, markStyle)

		lblStyle := rowStyle
		if idx == dd.Selected {
			lblStyle = lblStyle.Bold(true)
		}
		switch it.Tone {
		case "success":
			lblStyle = lblStyle.Foreground(a.colors.success)
		case "info":
			lblStyle = lblStyle.Foreground(a.colors.info)
		case "folder":
			lblStyle = lblStyle.Foreground(a.colors.folder)
		case "warning":
			lblStyle = lblStyle.Foreground(a.colors.warning)
		case "danger":
			lblStyle = lblStyle.Foreground(a.colors.danger)
		}
		lblColW := min(maxLabel+1, max(6, (width-6)/2))
		a.put(x+4, rowY, lblColW, fitLabel(it.Label, lblColW), lblStyle)
		detX := x + 4 + lblColW + 1
		detW := (x + width - 2) - detX
		if detW > 3 && it.Detail != "" {
			a.put(detX, rowY, detW, fitLabel(it.Detail, detW), rowStyle.Foreground(a.colors.muted))
		}
	}
}

func (a *App) acpDropdownKey(name string) bool {
	if a.acp == nil || a.acp.dropdown == nil {
		return false
	}
	dd := a.acp.dropdown
	if len(dd.Items) == 0 {
		a.acp.dropdown = nil
		return false
	}
	switch name {
	case "escape":
		a.acp.dropdown = nil
		a.invalidate()
	case "up", "k", "shift+tab", "backtab":
		dd.Selected = (dd.Selected - 1 + len(dd.Items)) % len(dd.Items)
	case "down", "j", "tab":
		dd.Selected = (dd.Selected + 1) % len(dd.Items)
	case "enter", "space":
		it := dd.Items[max(0, min(dd.Selected, len(dd.Items)-1))]
		a.acp.dropdown = nil
		if it.OnSelect != nil {
			it.OnSelect()
		}
	default:
		if len(name) == 1 && name[0] >= '1' && name[0] <= '9' {
			idx := int(name[0] - '1')
			if idx < len(dd.Items) {
				it := dd.Items[idx]
				a.acp.dropdown = nil
				if it.OnSelect != nil {
					it.OnSelect()
				}
			}
		}
	}
	return true
}

func (a *App) acpDropdownMouse(x, y int, fresh bool, wheel int) {
	if a.acp == nil || a.acp.dropdown == nil {
		return
	}
	dd := a.acp.dropdown
	if wheel != 0 && dd.Rect.contains(x, y) {
		dd.Selected = max(0, min(len(dd.Items)-1, dd.Selected+wheel))
		return
	}
	if dd.List.contains(x, y) {
		idx := dd.Top + (y - dd.List.Y)
		if idx >= 0 && idx < len(dd.Items) {
			dd.Selected = idx
			if fresh {
				it := dd.Items[idx]
				a.acp.dropdown = nil
				if it.OnSelect != nil {
					it.OnSelect()
				}
			}
		}
		return
	}
	if fresh && !dd.Rect.contains(x, y) {
		a.acp.dropdown = nil
		a.invalidate()
	}
}
