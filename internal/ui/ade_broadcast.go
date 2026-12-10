package ui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
)

const adeBroadcastDefaultHint = "Enter Broadcast · Space/Click Toggle lane · Ctrl+A All · Tab Input/List · Esc Cancel"

type adeBroadcastModal struct {
	baseModalContent
	laneIDs     []int
	checked     map[int]bool
	listFocused bool
}

func newADEBroadcastModal(lanes []*adeLane) *adeBroadcastModal {
	ids := make([]int, 0, len(lanes))
	checked := make(map[int]bool, len(lanes))
	for _, l := range lanes {
		if l == nil {
			continue
		}
		ids = append(ids, l.ID)
		checked[l.ID] = true
	}
	return &adeBroadcastModal{
		baseModalContent: baseModalContent{kind: modalKindGeneric},
		laneIDs:          ids,
		checked:          checked,
	}
}

func (b *adeBroadcastModal) InputFocused() bool {
	return !b.listFocused
}

func (b *adeBroadcastModal) checkedCount() int {
	n := 0
	for _, id := range b.laneIDs {
		if b.checked[id] {
			n++
		}
	}
	return n
}

func (b *adeBroadcastModal) selectedLaneIDs() []int {
	out := make([]int, 0, len(b.laneIDs))
	for _, id := range b.laneIDs {
		if b.checked[id] {
			out = append(out, id)
		}
	}
	return out
}

func (b *adeBroadcastModal) syncItems(a *App, m *modal) {
	if m == nil {
		return
	}
	ascii := a.effectiveActivityIcons() == "ascii"
	items := make([]item, 0, len(b.laneIDs))
	for _, id := range b.laneIDs {
		l := a.findADELane(id)
		if l == nil {
			continue
		}
		badge, badgeKind := "[ ]", ""
		if b.checked[id] {
			badge = "[✓]"
			if ascii {
				badge = "[x]"
			}
			badgeKind = "ready"
		}
		lbl := a.laneDisplayName(l)
		if l.Isolation == adeLaneWorktree && l.Branch != "" {
			if ascii {
				lbl += " (wt:" + l.Branch + ")"
			} else {
				lbl += " · ⎇" + l.Branch
			}
		}
		det := "Idle"
		if l.ACP != nil {
			switch {
			case l.ACP.turnActive || l.ACP.state.Busy():
				det = "Running…"
			case l.ACP.state == acp.StateReady:
				det = "Ready"
			case l.ACP.state == acp.StateError:
				det = "Error"
			}
		}
		if l.Isolation == adeLaneWorktree {
			det = "Worktree · " + det
		}
		items = append(items, item{
			Label:     lbl,
			Detail:    det,
			Badge:     badge,
			BadgeKind: badgeKind,
		})
	}
	m.Items = items
	m.Visible = items
	if len(m.Visible) > 0 {
		m.Selected = max(0, min(m.Selected, len(m.Visible)-1))
	} else {
		m.Selected = 0
	}
	m.Subtitle = fmt.Sprintf("%d of %d lane(s) selected", b.checkedCount(), len(b.laneIDs))
}

func (b *adeBroadcastModal) toggleIndex(a *App, m *modal, idx int) {
	if idx < 0 || idx >= len(b.laneIDs) {
		return
	}
	id := b.laneIDs[idx]
	b.checked[id] = !b.checked[id]
	m.Hint = adeBroadcastDefaultHint
	b.syncItems(a, m)
}

func (b *adeBroadcastModal) toggleAll(a *App, m *modal) {
	allChecked := len(b.laneIDs) > 0 && b.checkedCount() == len(b.laneIDs)
	next := !allChecked
	for _, id := range b.laneIDs {
		b.checked[id] = next
	}
	m.Hint = adeBroadcastDefaultHint
	b.syncItems(a, m)
}

func (b *adeBroadcastModal) HandleKey(a *App, m *modal, e *tcell.EventKey, name string) bool {
	switch name {
	case "ctrl+a":
		b.toggleAll(a, m)
		return true
	case "tab":
		b.listFocused = !b.listFocused
		return true
	case "up":
		if len(m.Visible) > 0 {
			m.Selected = max(0, m.Selected-1)
			b.listFocused = true
		}
		return true
	case "down":
		if len(m.Visible) > 0 {
			m.Selected = min(len(m.Visible)-1, m.Selected+1)
			b.listFocused = true
		}
		return true
	case "space":
		if b.listFocused || strings.TrimSpace(m.Input) == "" {
			b.toggleIndex(a, m, m.Selected)
			return true
		}
		return false
	case "left", "right", "home", "end", "ctrl+e", "backspace", "backspace2", "delete", "ctrl+u":
		b.listFocused = false
		return false
	default:
		if e.Str() != "" && e.Str() != " " && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 {
			b.listFocused = false
			m.Hint = adeBroadcastDefaultHint
		}
		return false
	}
}

func (b *adeBroadcastModal) HandleMouse(a *App, m *modal, x, y int, fresh bool, wheel int) bool {
	_ = wheel
	if fresh && m.InputEnabled && m.InputRect.contains(x, y) {
		b.listFocused = false
		return false
	}
	listRight := a.modalRect.X + a.modalRect.W - 1
	if m.ListW > 0 {
		listRight = a.modalRect.X + m.ListW
	}
	if fresh && x > a.modalRect.X && x < listRight && y >= m.ListY && y < m.ListY+m.ListH {
		idx := y - m.ListY + m.Top
		if idx >= 0 && idx < len(m.Visible) {
			m.Selected = idx
			b.listFocused = true
			b.toggleIndex(a, m, idx)
			return true
		}
	}
	return false
}

func (b *adeBroadcastModal) submit(a *App, m *modal) {
	selectedIDs := b.selectedLaneIDs()
	if len(selectedIDs) == 0 {
		m.Hint = "Select at least one lane (Space, Click, or Ctrl+A)"
		return
	}
	prompt := strings.TrimSpace(m.Input)
	if prompt == "" {
		b.listFocused = false
		m.Hint = "Type a prompt to broadcast, or Esc to cancel"
		return
	}
	a.closeModal(true)
	a.executeADEBroadcast(selectedIDs, prompt)
}

func (a *App) executeADEBroadcast(selectedIDs []int, prompt string) {
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" || len(selectedIDs) == 0 {
		return
	}
	if !a.inADEMode() {
		a.enterADEMode()
	}
	m := a.ensureADEMux()

	// Ensure at least 2 targeted lanes are visible side-by-side when broadcasting from Focused mode.
	if len(selectedIDs) >= 2 && m.layout == adeMuxFocused {
		m.zoomedLaneID = 0
		if len(selectedIDs) >= 3 {
			m.layout = adeMuxGrid
		} else {
			m.layout = adeMuxSplitH
		}
		capSlots := m.layoutCapacity()
		vis := make([]int, 0, min(capSlots, len(selectedIDs)))
		for _, id := range selectedIDs {
			if m.findLane(id) != nil {
				vis = append(vis, id)
				if len(vis) >= capSlots {
					break
				}
			}
		}
		if len(vis) > 0 {
			m.visibleLaneIDs = vis
			activeInVis := false
			for _, id := range vis {
				if id == m.activeLaneID {
					activeInVis = true
					break
				}
			}
			if !activeInVis {
				a.switchADELane(vis[0])
			}
		}
		a.reconcileADEVisibleLanes()
		for _, l := range a.effectiveVisibleADELanes() {
			if l != nil && l.ACP != nil {
				l.ACP.open = true
			}
		}
	}

	a.broadcastADEPrompt(selectedIDs, prompt)
	a.focus = "acpInput"
	a.invalidate()
}

// openADEBroadcastModal opens the Multi-Lane Broadcast modal, or offers creating
// a second lane when fewer than 2 lanes exist.
func (a *App) openADEBroadcastModal() {
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder before broadcasting prompts")
		a.promptTrustFolder(a.root, true)
		return
	}
	m := a.ensureADEMux()
	if len(m.lanes) < 2 {
		items := []item{
			{
				Label:  "Create 2nd Shared Lane & Open Broadcast",
				Detail: "Adds a second parallel agent lane and opens the broadcast composer",
				Action: func() {
					if !a.inADEMode() {
						a.enterADEMode()
					}
					if _, err := a.createADELane("", "", adeLaneShared, "", "", ""); err != nil {
						a.notify(err.Error())
						return
					}
					a.openADEBroadcastModal()
				},
			},
		}
		if !a.isRemote() && strings.TrimSpace(a.git.Root) != "" {
			items = append(items, item{
				Label:  "Create 2nd Worktree Lane…",
				Detail: "Creates an isolated Git worktree branch and lane",
				Action: a.adeNewWorktreeLanePrompt,
			})
		}
		items = append(items, item{Label: "Cancel"})
		a.setModal(&modal{
			Title:      "Broadcast Requires 2+ Lanes",
			Subtitle:   "Only 1 agent lane is active. Create another lane to broadcast prompts in parallel.",
			AutoHeight: true,
			Items:      items,
			Hint:       "Enter chooses · Esc closes",
		})
		return
	}

	bm := newADEBroadcastModal(m.lanes)
	dlg := &modal{
		Content:      bm,
		Title:        "Broadcast Prompt to Multiple Lanes",
		Placeholder:  "Type prompt to broadcast to checked lanes…",
		InputEnabled: true,
		Filter:       false,
		AutoHeight:   true,
		Hint:         adeBroadcastDefaultHint,
	}
	dlg.Accept = func(bool) {
		bm.submit(a, dlg)
	}
	bm.syncItems(a, dlg)
	a.setModal(dlg)
}
