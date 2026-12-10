package ui

import (
	"strconv"

	"sunbook/internal/editor"
)

// hitLayer defines explicit Z-order layers for frame-registered hitboxes.
// Higher layers win hit-testing over lower layers; within the same layer,
// later-registered hitboxes (painter's order) win over earlier ones.
type hitLayer uint8

const (
	hitLayerBase hitLayer = iota
	hitLayerChrome
	hitLayerDivider
	hitLayerControl
	hitLayerScrollbar
	hitLayerFloat
	hitLayerModal
	hitLayerModalScrollbar
	hitLayerTopMenu
	hitLayerCount
)

type hitKind uint8

const (
	hitNone hitKind = iota
	hitButton
	hitPaneAction
	hitPaneTab
	hitScrollbar
	hitSidebarInput
	hitSidebarRow
	hitSearchGroup
	hitPluginCommand
	hitModalBackdrop
	hitFloatSurface
)

// Hitbox is a compact, allocation-free frame target registered during draw().
type Hitbox struct {
	Rect      rect
	Layer     hitLayer
	Kind      hitKind
	Opaque    bool // stops lower-layer hover/press propagation when hit
	WheelPass bool // allows wheel events to continue to scrollable regions beneath
	Disabled  bool
	ID        string
	SubID     string
	Hint      string
	PaneID    int
	Index     int
	Doc       *editor.Document
	ScrollIdx int // index into HitboxRegistry.scrollbars, or -1
}

// HitboxRegistry collects all interactive regions emitted during a single draw()
// pass, replacing scattered hit slices and per-frame manual clearing.
type HitboxRegistry struct {
	boxes      []Hitbox
	layers     [hitLayerCount][]int
	scrollbars []contentScrollbar
	anchors    map[string]rect
}

// Reset clears all frame-scoped hitboxes while retaining backing slice capacity
// so steady-state frames incur zero heap allocations.
func (r *HitboxRegistry) Reset() {
	for i := range r.boxes {
		r.boxes[i] = Hitbox{}
	}
	r.boxes = r.boxes[:0]
	for l := range r.layers {
		r.layers[l] = r.layers[l][:0]
	}
	for i := range r.scrollbars {
		r.scrollbars[i] = contentScrollbar{}
	}
	r.scrollbars = r.scrollbars[:0]
	if r.anchors != nil {
		clear(r.anchors)
	}
}

// Add appends hb to the registry and indexes it under its Z-layer.
func (r *HitboxRegistry) Add(hb Hitbox) int {
	if hb.Rect.W <= 0 || hb.Rect.H <= 0 || hb.Layer >= hitLayerCount {
		return -1
	}
	idx := len(r.boxes)
	r.boxes = append(r.boxes, hb)
	r.layers[hb.Layer] = append(r.layers[hb.Layer], idx)
	return idx
}

func (r *HitboxRegistry) AddButton(b button) int {
	idx := r.Add(Hitbox{
		Rect:      b.rect,
		Layer:     hitLayerControl,
		Kind:      hitButton,
		Opaque:    true,
		WheelPass: true,
		Disabled:  b.Disabled,
		ID:        b.Command,
		Hint:      b.Hint,
		PaneID:    b.PaneID,
		ScrollIdx: -1,
	})
	if b.Command == "terminal.switch" {
		if b.PaneID != 0 {
			r.AddAnchor(paneCommandAnchorKey(b.Command, b.PaneID), b.rect)
		}
		if _, exists := r.Anchor(commandAnchorKey(b.Command)); !exists {
			r.AddAnchor(commandAnchorKey(b.Command), b.rect)
		}
	}
	return idx
}

func (r *HitboxRegistry) SetButtonPaneID(idx, paneID int) {
	if idx < 0 || idx >= len(r.boxes) {
		return
	}
	r.boxes[idx].PaneID = paneID
	if r.boxes[idx].Kind == hitButton && r.boxes[idx].ID == "terminal.switch" && paneID != 0 {
		r.AddAnchor(paneCommandAnchorKey(r.boxes[idx].ID, paneID), r.boxes[idx].Rect)
	}
}

func (r *HitboxRegistry) AddPaneAction(act paneActionHit) int {
	return r.Add(Hitbox{
		Rect:      act.rect,
		Layer:     hitLayerControl,
		Kind:      hitPaneAction,
		Opaque:    true,
		WheelPass: true,
		ID:        act.Action,
		SubID:     act.Label,
		Hint:      act.Hint,
		PaneID:    act.PaneID,
		ScrollIdx: -1,
	})
}

func (r *HitboxRegistry) AddPaneTab(tab paneTabHit) int {
	return r.Add(Hitbox{
		Rect:      tab.rect,
		Layer:     hitLayerChrome,
		Kind:      hitPaneTab,
		Opaque:    true,
		WheelPass: false,
		ID:        tab.Special,
		PaneID:    tab.PaneID,
		Doc:       tab.Doc,
		ScrollIdx: -1,
	})
}

func (r *HitboxRegistry) AddScrollbar(bar contentScrollbar) int {
	sbIdx := len(r.scrollbars)
	r.scrollbars = append(r.scrollbars, bar)
	layer := hitLayerScrollbar
	if isModalScrollbarKind(bar.Kind) {
		layer = hitLayerModalScrollbar
	}
	r.Add(Hitbox{
		Rect:      bar.rect,
		Layer:     layer,
		Kind:      hitScrollbar,
		Opaque:    true,
		WheelPass: false,
		ID:        bar.Kind,
		PaneID:    bar.PaneID,
		Index:     bar.Group,
		ScrollIdx: sbIdx,
	})
	return sbIdx
}

func (r *HitboxRegistry) SetScrollbarPaneID(sbIdx, paneID int) {
	if sbIdx < 0 || sbIdx >= len(r.scrollbars) {
		return
	}
	r.scrollbars[sbIdx].PaneID = paneID
	for i := len(r.boxes) - 1; i >= 0; i-- {
		if r.boxes[i].Kind == hitScrollbar && r.boxes[i].ScrollIdx == sbIdx {
			r.boxes[i].PaneID = paneID
			break
		}
	}
}

func (r *HitboxRegistry) AddSidebarRow(h sideHit) int {
	return r.Add(Hitbox{
		Rect:      h.rect,
		Layer:     hitLayerChrome,
		Kind:      hitSidebarRow,
		Opaque:    false,
		WheelPass: true,
		Index:     h.Index,
		ScrollIdx: -1,
	})
}

func (r *HitboxRegistry) AddSearchGroup(g searchGroupHit) int {
	return r.Add(Hitbox{
		Rect:      g.rect,
		Layer:     hitLayerChrome,
		Kind:      hitSearchGroup,
		Opaque:    false,
		WheelPass: true,
		ID:        g.Path,
		ScrollIdx: -1,
	})
}

func (r *HitboxRegistry) AddPluginCommand(h pluginCommandHit) int {
	return r.Add(Hitbox{
		Rect:      h.rect,
		Layer:     hitLayerChrome,
		Kind:      hitPluginCommand,
		Opaque:    true,
		WheelPass: true,
		ID:        h.PluginID,
		SubID:     h.CommandID,
		Hint:      h.Title,
		ScrollIdx: -1,
	})
}

func (r *HitboxRegistry) AddAnchor(key string, area rect) {
	if key == "" || area.W <= 0 || area.H <= 0 {
		return
	}
	if r.anchors == nil {
		r.anchors = make(map[string]rect, 8)
	}
	r.anchors[key] = area
}

func (r *HitboxRegistry) Anchor(key string) (rect, bool) {
	if r.anchors == nil {
		return rect{}, false
	}
	area, ok := r.anchors[key]
	return area, ok
}

func (r *HitboxRegistry) Scrollbars() []contentScrollbar {
	return r.scrollbars
}

// HitTop returns the topmost hitbox at (x, y) matching pred (nil matches any).
// Layers are searched from hitLayerTopMenu down to hitLayerBase; within each
// layer, hits are checked in reverse registration order (painter's order).
func (r *HitboxRegistry) HitTop(x, y int, pred func(Hitbox) bool) (Hitbox, bool) {
	for layer := int(hitLayerCount) - 1; layer >= 0; layer-- {
		idxs := r.layers[layer]
		for i := len(idxs) - 1; i >= 0; i-- {
			hb := r.boxes[idxs[i]]
			if !hb.Rect.contains(x, y) {
				continue
			}
			if pred != nil && !pred(hb) {
				continue
			}
			return hb, true
		}
	}
	return Hitbox{}, false
}

// Walk visits all hitboxes at (x, y) top-to-bottom across layers until fn
// returns true or an opaque barrier is encountered (for wheel events, hitboxes
// with WheelPass=true do not block propagation).
func (r *HitboxRegistry) Walk(x, y int, isWheel bool, fn func(Hitbox) bool) {
	for layer := int(hitLayerCount) - 1; layer >= 0; layer-- {
		idxs := r.layers[layer]
		for i := len(idxs) - 1; i >= 0; i-- {
			hb := r.boxes[idxs[i]]
			if !hb.Rect.contains(x, y) {
				continue
			}
			if fn(hb) {
				return
			}
			if hb.Opaque && (!isWheel || !hb.WheelPass) {
				return
			}
		}
	}
}

func commandAnchorKey(cmd string) string {
	return "cmd:" + cmd
}

func paneCommandAnchorKey(cmd string, paneID int) string {
	return "cmd:" + cmd + ":" + strconv.Itoa(paneID)
}

func pluginStatusBarAnchorKey(pluginID string) string {
	return "plugin.statusbar:" + pluginID
}

// App bridge helpers keep legacy slice mirrors synchronized during incremental
// test migration while routing all production hit-testing through a.hitboxes.
func (a *App) registerButton(b button) int {
	a.buttons = append(a.buttons, b)
	return a.hitboxes.AddButton(b)
}

func (a *App) registerPaneAction(act paneActionHit) {
	a.paneActions = append(a.paneActions, act)
	a.hitboxes.AddPaneAction(act)
}

func (a *App) registerPaneTab(tab paneTabHit) {
	a.paneTabHits = append(a.paneTabHits, tab)
	a.tabs = append(a.tabs, struct {
		rect
		Doc *editor.Document
	}{tab.rect, tab.Doc})
	a.hitboxes.AddPaneTab(tab)
}

func (a *App) registerScrollbar(bar contentScrollbar) int {
	a.scrollbars = append(a.scrollbars, bar)
	return a.hitboxes.AddScrollbar(bar)
}

func (a *App) registerSidebarRow(h sideHit) {
	a.sideHits = append(a.sideHits, h)
	a.hitboxes.AddSidebarRow(h)
}

func (a *App) registerSearchGroup(g searchGroupHit) {
	a.search.groupHits = append(a.search.groupHits, g)
	a.hitboxes.AddSearchGroup(g)
}

func (a *App) registerPluginCommand(h pluginCommandHit) {
	a.pluginCommandHits = append(a.pluginCommandHits, h)
	a.hitboxes.AddPluginCommand(h)
}

func (a *App) clearWorkbenchHover() {
	a.hoverCommand = ""
	a.hoverHint = ""
	a.hoverPaneAction = ""
	a.hoverDivider = nil
	a.pluginCommandHover = ""
	a.copyHoverBox = copyBoxRef{}
}

// resetFrameHitboxes clears all frame-scoped hitboxes and transient geometry
// in one place at the start of draw(), preventing stale hits on early returns.
func (a *App) resetFrameHitboxes() {
	a.hitboxes.Reset()
	a.buttons = a.buttons[:0]
	a.tabs = a.tabs[:0]
	a.paneTabHits = a.paneTabHits[:0]
	a.paneActions = a.paneActions[:0]
	a.scrollbars = a.scrollbars[:0]
	a.treeFilterRect = rect{}
	a.search.inputRect = rect{}
	a.search.includeRect = rect{}
	a.search.excludeRect = rect{}
	a.search.groupHits = a.search.groupHits[:0]
	a.gitMessageRect = rect{}
	a.gitFilterRect = rect{}
	a.gitChangesRect = rect{}
	a.gitLogRect = rect{}
	a.gitLogHeader = rect{}
	a.pluginFilterRect = rect{}
	a.pluginListRect = rect{}
	a.pluginListSlots = 0
	a.pluginCommandHits = a.pluginCommandHits[:0]
	a.sideHits = a.sideHits[:0]
	a.modalRect = rect{}
	if a.settingsTab != nil {
		a.settingsTab.ResetFrameGeometry()
	}
	if a.remote != nil {
		a.remote.filterRect = rect{}
		a.remote.listRect = rect{}
	}
	if a.termFind != nil {
		a.termFind.Rect = rect{}
		a.termFind.InputRect = rect{}
		a.termFind.CaseRect = rect{}
		a.termFind.PrevRect = rect{}
		a.termFind.NextRect = rect{}
		a.termFind.CloseRect = rect{}
	}
	if a.hoverFloat != nil {
		a.hoverFloat.Rect = rect{}
	}
	if a.sigFloat != nil {
		a.sigFloat.Rect = rect{}
	}
	if a.completion != nil {
		a.completion.Rect = rect{}
	}
	if a.pluginPopover != nil {
		a.pluginPopover.Rect = rect{}
		a.pluginPopover.BodyRect = rect{}
		a.pluginPopover.CloseRect = rect{}
		a.pluginPopover.AnchorRect = rect{}
	}
	if a.terminalMenu != nil {
		a.terminalMenu.rect = rect{}
		a.terminalMenu.List = rect{}
	}
	if a.acp != nil && a.acp.dropdown != nil {
		a.acp.dropdown.Rect = rect{}
		a.acp.dropdown.List = rect{}
	}
	a.resetADEFrameHitboxes()
	if m := a.modal; m != nil {
		m.InputRect = rect{}
		m.ListY = 0
		m.ListH = 0
		m.ListW = 0
		if m.Content != nil {
			m.Content.ResetFrameGeometry()
		}
	}
}
