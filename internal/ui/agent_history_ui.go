package ui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/agent/harness"
	"sunbook/internal/text"
)

const agentSplitModalMinWidth = 84

type agentModalAction struct {
	ID       string
	Label    string
	Primary  bool
	Active   bool
	Disabled bool
	Rect     rect
}

type agentHistoryPreviewCache struct {
	summary harness.SessionSummary
	entries []harness.SessionPreviewEntry
	err     string
}

type agentHistoryModal struct {
	baseModalContent
	WorkspaceKey  string
	SessionDir    string
	CheckpointDir string
	ActiveID      string
	Sessions      map[string]harness.SessionSummary
	Previews      map[string]agentHistoryPreviewCache
	Actions       []agentModalAction
	DetailRect    rect
	DetailTop     int
	DetailLines   int
}

func newAgentHistoryModal(wsKey, sessDir, cpDir, activeID string, list []harness.SessionSummary) *agentHistoryModal {
	byID := make(map[string]harness.SessionSummary, len(list))
	for _, s := range list {
		byID[s.SessionID] = s
	}
	return &agentHistoryModal{
		baseModalContent: baseModalContent{kind: modalKindAgentHistory},
		WorkspaceKey:     wsKey,
		SessionDir:       sessDir,
		CheckpointDir:    cpDir,
		ActiveID:         activeID,
		Sessions:         byID,
		Previews:         make(map[string]agentHistoryPreviewCache),
	}
}

func (h *agentHistoryModal) ResetFrameGeometry() {
	h.Actions = nil
	h.DetailRect = rect{}
}

func (h *agentHistoryModal) Layout(_ *App, m *modal, w, stH int) modalLayout {
	if m.Compact || w < agentSplitModalMinWidth {
		return modalLayout{}
	}
	l := computeSplitModalLayout(w, stH, 34, 42, 6)
	h.DetailRect = l.RightRect
	return l
}

func (h *agentHistoryModal) SelectionStyle(a *App, _ *modal, row rect) (tcell.Style, bool) {
	return a.drawFileSelection(row, true), true
}

func (h *agentHistoryModal) FormatRowDetail(a *App, _ *modal, it item, _ bool, rowStyle tcell.Style) (string, tcell.Style, bool) {
	st := rowStyle.Foreground(a.colors.muted)
	if it.BadgeKind == "active" {
		st = rowStyle.Foreground(a.colors.success)
	}
	return it.Detail, st, true
}

func (h *agentHistoryModal) EmptyText(m *modal) (string, bool) {
	if m.Empty != "" {
		return m.Empty, true
	}
	return "No matching saved sessions (press Ctrl+N for a new session)", true
}

func (h *agentHistoryModal) OnSelectionChanged(_ *App, _ *modal, changed bool) {
	if changed {
		h.DetailTop = 0
	}
}

func (h *agentHistoryModal) ScrollSecondary(_ *App, _ *modal, delta int) bool {
	if h.DetailRect.H <= 0 {
		return false
	}
	maxTop := max(0, h.DetailLines-max(1, h.DetailRect.H-7))
	h.DetailTop = max(0, min(maxTop, h.DetailTop+delta))
	return true
}

func (h *agentHistoryModal) selectedSummary(m *modal) (harness.SessionSummary, bool) {
	if m == nil || len(m.Visible) == 0 || m.Selected < 0 || m.Selected >= len(m.Visible) {
		return harness.SessionSummary{}, false
	}
	sid := m.Visible[m.Selected].Path
	if sid == "" {
		return harness.SessionSummary{}, false
	}
	sum, ok := h.Sessions[sid]
	return sum, ok
}

func (h *agentHistoryModal) ensurePreview(sid string) agentHistoryPreviewCache {
	if cached, ok := h.Previews[sid]; ok {
		return cached
	}
	sum, entries, err := harness.LoadSessionPreview(h.SessionDir, h.WorkspaceKey, sid, 48)
	res := agentHistoryPreviewCache{summary: sum, entries: entries}
	if err != nil {
		res.err = err.Error()
	}
	h.Previews[sid] = res
	return res
}

func (h *agentHistoryModal) RenderRightPane(a *App, m *modal, area rect) {
	if area.W <= 6 || area.H <= 4 {
		return
	}
	h.DetailRect = area
	h.Actions = nil
	a.fill(area, a.base)

	sum, ok := h.selectedSummary(m)
	if !ok {
		a.put(area.X+2, area.Y+1, area.W-4, fitLabel("Agent Session History", area.W-4), a.accent.Background(a.base.GetBackground()).Bold(true))
		a.put(area.X+2, area.Y+3, area.W-4, fitLabel("No saved Native Agent sessions yet for this workspace.", area.W-4), a.muted)
		a.put(area.X+2, area.Y+4, area.W-4, fitLabel("Start a conversation in the Agent panel or press Ctrl+N.", area.W-4), a.muted)
		h.drawActionBar(a, area, harness.SessionSummary{}, false)
		return
	}

	preview := h.ensurePreview(sum.SessionID)
	if preview.summary.SessionID != "" {
		sum = preview.summary
	}

	y := area.Y
	innerW := max(4, area.W-3)
	titleStyle := a.accent.Background(a.base.GetBackground()).Bold(true)
	if sum.SessionID == h.ActiveID {
		a.put(area.X+1, y, innerW, fitLabel("● "+sum.Title+" (Active)", innerW), a.base.Foreground(a.colors.success).Bold(true))
	} else {
		a.put(area.X+1, y, innerW, fitLabel(sum.Title, innerW), titleStyle)
	}
	y++

	// Metadata header line.
	metaParts := []string{shortID(sum.SessionID)}
	if sum.Model != "" {
		metaParts = append(metaParts, sum.Model)
	}
	if sum.Mode != "" {
		metaParts = append(metaParts, strings.ToUpper(sum.Mode))
	}
	if sum.TurnCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d turn(s)", sum.TurnCount))
	}
	if sum.TotalCostUSD > 0 {
		metaParts = append(metaParts, fmt.Sprintf("$%.4f", sum.TotalCostUSD))
	}
	if !sum.UpdatedAt.IsZero() {
		metaParts = append(metaParts, sum.UpdatedAt.Local().Format("2006-01-02 15:04"))
	}
	if y < area.Y+area.H-2 {
		a.put(area.X+1, y, innerW, fitLabel(strings.Join(metaParts, " · "), innerW), a.muted)
		y++
	}
	if y < area.Y+area.H-2 {
		a.put(area.X+1, y, innerW, strings.Repeat("─", innerW), a.base.Foreground(a.colors.border))
		y++
	}

	// Build scrollable transcript preview lines.
	type prevLine struct {
		text  string
		style tcell.Style
	}
	var lines []prevLine
	if preview.err != "" {
		lines = append(lines, prevLine{text: "Preview error: " + preview.err, style: a.base.Foreground(a.colors.danger)})
	} else if len(preview.entries) == 0 {
		lines = append(lines, prevLine{text: "Empty conversation.", style: a.muted})
	} else {
		for _, e := range preview.entries {
			ts := ""
			if !e.Timestamp.IsZero() {
				ts = " " + e.Timestamp.Local().Format("15:04")
			}
			switch e.Role {
			case "user":
				lines = append(lines, prevLine{text: "▎ You" + ts, style: a.accent.Background(a.base.GetBackground()).Bold(true)})
				for _, wl := range wrapPlainText(e.Text, max(8, innerW-2)) {
					lines = append(lines, prevLine{text: "  " + wl, style: a.base})
				}
			case "thinking":
				lines = append(lines, prevLine{text: "  ▸ Thinking · " + e.Text, style: a.muted.Italic(true)})
			case "tool":
				lines = append(lines, prevLine{text: "  ⚙ " + e.Title + ": " + e.Text, style: a.base.Foreground(a.colors.folder)})
			case "assistant":
				lines = append(lines, prevLine{text: "✦ Assistant" + ts, style: a.base.Foreground(a.colors.info).Bold(true)})
				for _, wl := range wrapPlainText(e.Text, max(8, innerW-2)) {
					lines = append(lines, prevLine{text: "  " + wl, style: a.base})
				}
			case "compaction":
				lines = append(lines, prevLine{text: "── ⊟ " + e.Title + " ──", style: a.base.Foreground(a.colors.info)})
			case "checkpoint":
				lines = append(lines, prevLine{text: "⚑ " + e.Title + " · " + e.Text, style: a.base.Foreground(a.colors.warning)})
			}
			lines = append(lines, prevLine{text: "", style: a.base})
		}
	}

	actionRowY := area.Y + area.H - 1
	bodyH := max(0, actionRowY-y-1)
	h.DetailLines = len(lines)
	maxTop := max(0, len(lines)-max(1, bodyH))
	h.DetailTop = max(0, min(h.DetailTop, maxTop))

	for i := 0; i < bodyH && h.DetailTop+i < len(lines); i++ {
		pl := lines[h.DetailTop+i]
		a.put(area.X+1, y+i, innerW, fitLabel(pl.text, innerW), pl.style)
	}
	if bodyH > 1 {
		a.put(area.X+1, actionRowY-1, innerW, strings.Repeat("─", innerW), a.base.Foreground(a.colors.border))
	}
	h.drawActionBar(a, area, sum, true)
}

func (h *agentHistoryModal) drawActionBar(a *App, area rect, sum harness.SessionSummary, hasSel bool) {
	actionRow := area.Y + area.H - 1
	if actionRow < area.Y {
		return
	}
	btns := []agentModalAction{
		{ID: "resume", Label: "Resume", Primary: true, Disabled: !hasSel},
		{ID: "fork", Label: "Fork", Disabled: !hasSel},
		{ID: "rename", Label: "Rename", Disabled: !hasSel},
		{ID: "delete", Label: "Delete", Disabled: !hasSel},
		{ID: "new", Label: "New"},
	}
	x := area.X + 1
	endX := area.X + area.W - 1
	for _, b := range btns {
		bw := text.Width(b.Label, 4) + 2
		if x+bw > endX {
			break
		}
		b.Rect = rect{x, actionRow, bw, 1}
		a.drawStoreActionButton(b.Rect, b.Label, b.Primary, b.Active, b.Disabled)
		h.Actions = append(h.Actions, b)
		x += bw + 1
	}
	_ = sum
}

func (h *agentHistoryModal) HandleKey(a *App, m *modal, _ *tcell.EventKey, name string) bool {
	sum, ok := h.selectedSummary(m)
	switch name {
	case "ctrl+n":
		a.closeModal(true)
		a.startFreshNativeAgentSession()
		return true
	case "ctrl+f":
		if ok {
			a.forkNativeAgentSessionFromHistory(h, sum)
		}
		return true
	case "f2":
		if ok {
			a.renameNativeAgentSessionFromHistory(h, sum)
		}
		return true
	case "ctrl+d":
		if ok {
			a.confirmDeleteNativeAgentSession(h, sum)
		}
		return true
	}
	return false
}

func (h *agentHistoryModal) HandleMouse(a *App, m *modal, x, y int, fresh bool, wheel int) bool {
	if h.DetailRect.contains(x, y) {
		if wheel != 0 {
			return h.ScrollSecondary(a, m, wheel*2)
		}
		if fresh {
			sum, ok := h.selectedSummary(m)
			for _, act := range h.Actions {
				if !act.Disabled && act.Rect.contains(x, y) {
					switch act.ID {
					case "resume":
						if ok {
							a.closeModal(true)
							a.resumeNativeAgentSessionByID(sum.SessionID)
						}
					case "fork":
						if ok {
							a.forkNativeAgentSessionFromHistory(h, sum)
						}
					case "rename":
						if ok {
							a.renameNativeAgentSessionFromHistory(h, sum)
						}
					case "delete":
						if ok {
							a.confirmDeleteNativeAgentSession(h, sum)
						}
					case "new":
						a.closeModal(true)
						a.startFreshNativeAgentSession()
					}
					return true
				}
			}
		}
		return true
	}
	return false
}

// activeACPEffectiveRoot returns the effective workspace root for the active
// ACP state (a Worktree lane's WorkRoot when applicable, otherwise a.root).
func (a *App) activeACPEffectiveRoot() string {
	if a.acp != nil {
		if lane := a.laneForACPState(a.acp); lane != nil {
			if r := lane.effectiveRoot(a.root); r != "" {
				return r
			}
		}
	}
	if lane := a.activeADELane(); lane != nil {
		if r := lane.effectiveRoot(a.root); r != "" {
			return r
		}
	}
	return a.root
}

func (a *App) agentHistoryPathsForRoot(root string) (wsKey, sessDir, cpDir string) {
	if strings.TrimSpace(root) == "" {
		root = a.root
	}
	wsKey = a.workspace().SessionKey(root)
	if wsKey == "" {
		wsKey = root
	}
	if a.cfg.FilePath != "" {
		dir := filepath.Dir(a.cfg.FilePath)
		sessDir = filepath.Join(dir, "agent-sessions")
		cpDir = filepath.Join(dir, "agent-checkpoints")
	}
	return wsKey, sessDir, cpDir
}

func (a *App) agentHistoryPaths() (wsKey, sessDir, cpDir string) {
	return a.agentHistoryPathsForRoot(a.activeACPEffectiveRoot())
}

func (a *App) openAgentHistoryModal(selectID string) {
	wsKey, sessDir, cpDir := a.agentHistoryPaths()
	list, err := harness.ListWorkspaceSessions(sessDir, wsKey, 60)
	if err != nil {
		a.notify("Could not read saved sessions: " + err.Error())
		return
	}
	activeID := ""
	if a.acp != nil {
		activeID = a.acp.sessionID
	}
	hist := newAgentHistoryModal(wsKey, sessDir, cpDir, activeID, list)
	items := make([]item, 0, len(list))
	selected := 0
	for i, s := range list {
		s := s
		lbl := s.Title
		badgeKind := ""
		if s.SessionID == activeID {
			lbl = "● " + lbl
			badgeKind = "active"
		}
		detail := fmt.Sprintf("%s · %dt · %s", shortModelLabel(s.Model), max(1, s.TurnCount), formatRelativeTime(s.UpdatedAt))
		if selectID != "" && s.SessionID == selectID {
			selected = i
		} else if selectID == "" && s.SessionID == activeID {
			selected = i
		}
		items = append(items, item{
			Label:     lbl,
			Detail:    detail,
			Search:    s.Title + " " + s.SessionID + " " + s.Model + " " + s.PreviewSnippet,
			Path:      s.SessionID,
			BadgeKind: badgeKind,
			Action: func() {
				a.resumeNativeAgentSessionByID(s.SessionID)
			},
		})
	}
	m := &modal{
		Kind:         modalKindAgentHistory,
		Content:      hist,
		Title:        "Agent Session History",
		Subtitle:     fmt.Sprintf("%d saved session(s) in %s", len(list), filepath.Base(a.activeACPEffectiveRoot())),
		InputEnabled: true,
		Filter:       true,
		Placeholder:  "Search sessions by title, model, or ID…",
		Items:        items,
		Selected:     selected,
		Hint:         "Enter Resume · Ctrl+F Fork · F2 Rename · Ctrl+D Delete · Ctrl+N New · Ctrl+↑/↓ Preview · Esc Close",
	}
	a.setModal(m)
}

func (a *App) startFreshNativeAgentSession() {
	st := a.ensureACP()
	st.open = true
	st.blocks = nil
	st.transcriptSize = 0
	st.scrollTop = 0
	st.autoFollow = true
	st.lastSessionID = ""
	a.focus = "acpInput"
	a.startNativeAgentSession("")
}

func (a *App) resumeNativeAgentSessionByID(sessionID string) {
	st := a.ensureACP()
	st.open = true
	st.blocks = nil
	st.transcriptSize = 0
	st.scrollTop = 0
	st.autoFollow = true
	a.focus = "acpInput"
	a.startNativeAgentSession(sessionID)
}

func (a *App) forkNativeAgentSessionFromHistory(h *agentHistoryModal, sum harness.SessionSummary) {
	st, err := harness.OpenSessionStore(h.SessionDir, h.WorkspaceKey, sum.SessionID)
	if err != nil {
		a.notify("Fork failed: " + err.Error())
		return
	}
	forked, err := st.Fork(h.SessionDir, h.WorkspaceKey, "")
	if err != nil {
		a.notify("Fork failed: " + err.Error())
		return
	}
	_ = harness.RenameSession(h.SessionDir, h.WorkspaceKey, forked.SessionID(), sum.Title+" (fork)")
	a.closeModal(true)
	a.resumeNativeAgentSessionByID(forked.SessionID())
	a.notify("Forked session into " + shortID(forked.SessionID()))
}

func (a *App) renameNativeAgentSessionFromHistory(h *agentHistoryModal, sum harness.SessionSummary) {
	a.prompt("Rename Session", sum.Title, func(val string) {
		val = strings.TrimSpace(val)
		if val == "" {
			a.openAgentHistoryModal(sum.SessionID)
			return
		}
		if err := harness.RenameSession(h.SessionDir, h.WorkspaceKey, sum.SessionID, val); err != nil {
			a.notify("Rename failed: " + err.Error())
		} else {
			a.notify("Session renamed to " + val)
		}
		a.openAgentHistoryModal(sum.SessionID)
	})
}

func (a *App) confirmDeleteNativeAgentSession(h *agentHistoryModal, sum harness.SessionSummary) {
	a.setModal(&modal{
		Title:      "Delete Saved Session?",
		Subtitle:   fmt.Sprintf("%s (%s)", sum.Title, shortID(sum.SessionID)),
		Compact:    true,
		AutoHeight: true,
		Items: []item{
			{
				Label:  "Delete permanently",
				Detail: "Removes saved JSONL transcript and session checkpoints",
				Action: func() {
					if err := harness.DeleteSession(h.SessionDir, h.WorkspaceKey, sum.SessionID, h.CheckpointDir); err != nil {
						a.notify("Delete failed: " + err.Error())
					} else {
						if a.acp != nil && a.acp.sessionID == sum.SessionID {
							a.stopACPSession(true)
							a.acp.blocks = nil
							a.acp.transcriptSize = 0
						}
						a.notify("Deleted session " + shortID(sum.SessionID))
					}
					a.openAgentHistoryModal("")
				},
			},
			{
				Label:  "Cancel",
				Detail: "Return to Session History",
				Action: func() { a.openAgentHistoryModal(sum.SessionID) },
			},
		},
		Hint: "Enter confirms · Esc cancels",
	})
}

func formatRelativeTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "yesterday"
	default:
		return t.Local().Format("01-02")
	}
}

func shortModelLabel(model string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		return "native"
	}
	if len(m) > 20 {
		return m[:19] + "…"
	}
	return m
}
