package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
	"sunbook/internal/text"
)

type acpHistoryModal struct {
	baseModalContent
	WorkspaceKey   string
	HistoryDir     string
	AgentID        string
	AgentName      string
	ActiveID       string
	Loadable       bool
	Loading        bool
	RemoteSynced   bool
	UserInteracted bool
	Records        map[string]acp.SessionRecord
	Actions        []agentModalAction
	DetailRect     rect
	DetailTop      int
	DetailLines    int
	DetailCopy     string
}

func newACPHistoryModal(wsKey, histDir, agentID, agentName, activeID string, loadable, loading bool, list []acp.SessionRecord) *acpHistoryModal {
	byID := make(map[string]acp.SessionRecord, len(list))
	for _, r := range list {
		byID[r.SessionID] = r
	}
	return &acpHistoryModal{
		baseModalContent: baseModalContent{kind: modalKindAgentHistory},
		WorkspaceKey:     wsKey,
		HistoryDir:       histDir,
		AgentID:          agentID,
		AgentName:        agentName,
		ActiveID:         activeID,
		Loadable:         loadable,
		Loading:          loading,
		Records:          byID,
	}
}

func (h *acpHistoryModal) ResetFrameGeometry() {
	h.Actions = nil
	h.DetailRect = rect{}
}

func (h *acpHistoryModal) Layout(_ *App, m *modal, w, stH int) modalLayout {
	if m.Compact || w < agentSplitModalMinWidth {
		return modalLayout{}
	}
	l := computeSplitModalLayout(w, stH, 34, 42, 6)
	h.DetailRect = l.RightRect
	return l
}

func (h *acpHistoryModal) SelectionStyle(a *App, _ *modal, row rect) (tcell.Style, bool) {
	return a.drawFileSelection(row, true), true
}

func (h *acpHistoryModal) FormatRowDetail(a *App, _ *modal, it item, _ bool, rowStyle tcell.Style) (string, tcell.Style, bool) {
	st := rowStyle.Foreground(a.colors.muted)
	switch it.BadgeKind {
	case "active":
		st = rowStyle.Foreground(a.colors.success)
	case "info":
		st = rowStyle.Foreground(a.colors.info)
	}
	return it.Detail, st, true
}

func (h *acpHistoryModal) EmptyText(m *modal) (string, bool) {
	if h.Loading {
		return "Loading sessions from " + nonEmpty(h.AgentName, "ACP agent") + "…", true
	}
	if m.Empty != "" {
		return m.Empty, true
	}
	return "No saved sessions yet for " + nonEmpty(h.AgentName, "this ACP agent") + " (Ctrl+N starts a new session)", true
}

func (h *acpHistoryModal) OnSelectionChanged(_ *App, _ *modal, changed bool) {
	if changed {
		h.DetailTop = 0
		h.UserInteracted = true
	}
}

func (h *acpHistoryModal) ScrollSecondary(_ *App, _ *modal, delta int) bool {
	if h.DetailRect.H <= 0 {
		return false
	}
	maxTop := max(0, h.DetailLines-max(1, h.DetailRect.H-7))
	h.DetailTop = max(0, min(maxTop, h.DetailTop+delta))
	return true
}

func (h *acpHistoryModal) selectedRecord(m *modal) (acp.SessionRecord, bool) {
	if m == nil || len(m.Visible) == 0 || m.Selected < 0 || m.Selected >= len(m.Visible) {
		return acp.SessionRecord{}, false
	}
	sid := m.Visible[m.Selected].Path
	if sid == "" {
		return acp.SessionRecord{}, false
	}
	rec, ok := h.Records[sid]
	return rec, ok
}

func (h *acpHistoryModal) RenderRightPane(a *App, m *modal, area rect) {
	if area.W <= 6 || area.H <= 4 {
		return
	}
	h.DetailRect = area
	h.Actions = nil
	a.fill(area, a.base)

	rec, ok := h.selectedRecord(m)
	if !ok {
		a.put(area.X+2, area.Y+1, area.W-4, fitLabel(nonEmpty(h.AgentName, "ACP")+" Session History", area.W-4), a.accent.Background(a.base.GetBackground()).Bold(true))
		if h.Loading {
			a.put(area.X+2, area.Y+3, area.W-4, fitLabel("Querying ACP agent session/list…", area.W-4), a.muted)
		} else {
			a.put(area.X+2, area.Y+3, area.W-4, fitLabel("No saved sessions yet for this ACP agent in this workspace.", area.W-4), a.muted)
			a.put(area.X+2, area.Y+4, area.W-4, fitLabel("Send a message in the Agent panel to save history automatically.", area.W-4), a.muted)
		}
		h.drawActionBar(a, area, false)
		return
	}

	y := area.Y
	innerW := max(4, area.W-3)
	titleStyle := a.accent.Background(a.base.GetBackground()).Bold(true)
	if rec.SessionID == h.ActiveID {
		a.put(area.X+1, y, innerW, fitLabel("● "+rec.Title+" (Active)", innerW), a.base.Foreground(a.colors.success).Bold(true))
	} else {
		a.put(area.X+1, y, innerW, fitLabel(rec.Title, innerW), titleStyle)
	}
	y++

	metaParts := []string{shortID(rec.SessionID)}
	if rec.Model != "" {
		metaParts = append(metaParts, shortModelLabel(rec.Model))
	}
	if rec.Mode != "" {
		metaParts = append(metaParts, strings.ToUpper(rec.Mode))
	}
	if rec.TurnCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d turn(s)", rec.TurnCount))
	}
	if rec.Loadable || h.Loadable {
		metaParts = append(metaParts, "session/load")
	} else {
		metaParts = append(metaParts, "local snapshot")
	}
	if !rec.UpdatedAt.IsZero() {
		metaParts = append(metaParts, rec.UpdatedAt.Local().Format("2006-01-02 15:04"))
	}
	if y < area.Y+area.H-2 {
		a.put(area.X+1, y, innerW, fitLabel(strings.Join(metaParts, " · "), innerW), a.muted)
		y++
	}
	if y < area.Y+area.H-2 {
		a.put(area.X+1, y, innerW, strings.Repeat("─", innerW), a.base.Foreground(a.colors.border))
		y++
	}

	type prevLine struct {
		text  string
		style tcell.Style
	}
	var lines []prevLine
	var copyBuf strings.Builder
	copyBuf.WriteString(rec.Title)
	copyBuf.WriteByte('\n')
	if len(rec.Messages) == 0 {
		if rec.Remote {
			lines = append(lines, prevLine{text: "Remote ACP session discovered via session/list.", style: a.base})
			lines = append(lines, prevLine{text: "Press Enter or click Resume to load its history from the agent.", style: a.muted})
		} else {
			lines = append(lines, prevLine{text: "No cached transcript preview for this session.", style: a.muted})
		}
	} else {
		for _, msg := range rec.Messages {
			ts := ""
			if !msg.Timestamp.IsZero() {
				ts = " " + msg.Timestamp.Local().Format("15:04")
			}
			switch msg.Role {
			case "user":
				lines = append(lines, prevLine{text: "▎ You" + ts, style: a.accent.Background(a.base.GetBackground()).Bold(true)})
				copyBuf.WriteString("You: " + msg.Text + "\n")
				for _, wl := range wrapPlainText(msg.Text, max(8, innerW-2)) {
					lines = append(lines, prevLine{text: "  " + wl, style: a.base})
				}
			case "thought":
				lines = append(lines, prevLine{text: "  ▸ Thought · " + fitLabel(strings.ReplaceAll(msg.Text, "\n", " "), max(8, innerW-14)), style: a.muted.Italic(true)})
			case "tool":
				tLbl := nonEmpty(msg.Title, "tool")
				lines = append(lines, prevLine{text: "  ⚙ " + tLbl, style: a.base.Foreground(a.colors.folder)})
			case "assistant":
				lines = append(lines, prevLine{text: "✦ " + nonEmpty(h.AgentName, "Agent") + ts, style: a.base.Foreground(a.colors.info).Bold(true)})
				copyBuf.WriteString("Agent: " + msg.Text + "\n")
				for _, wl := range wrapPlainText(msg.Text, max(8, innerW-2)) {
					lines = append(lines, prevLine{text: "  " + wl, style: a.base})
				}
			}
			lines = append(lines, prevLine{text: "", style: a.base})
		}
	}
	h.DetailCopy = strings.TrimSpace(copyBuf.String())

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
	h.drawActionBar(a, area, true)
}

func (h *acpHistoryModal) drawActionBar(a *App, area rect, hasSel bool) {
	actionRow := area.Y + area.H - 1
	if actionRow < area.Y {
		return
	}
	btns := []agentModalAction{
		{ID: "resume", Label: "Resume", Primary: true, Disabled: !hasSel},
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
}

func (h *acpHistoryModal) HandleKey(a *App, m *modal, _ *tcell.EventKey, name string) bool {
	rec, ok := h.selectedRecord(m)
	switch name {
	case "ctrl+n":
		a.closeModal(true)
		a.newACPSession()
		return true
	case "f2":
		if ok {
			a.renameACPSessionFromHistory(h, rec)
		}
		return true
	case "ctrl+d":
		if ok {
			a.confirmDeleteACPSession(h, rec)
		}
		return true
	case "ctrl+c", "ctrl+shift+c":
		if ok && h.DetailCopy != "" {
			a.writeClipboard(h.DetailCopy, false)
			a.notify("Copied session preview to clipboard")
			return true
		}
	}
	return false
}

func (h *acpHistoryModal) HandleMouse(a *App, m *modal, x, y int, fresh bool, wheel int) bool {
	if h.DetailRect.contains(x, y) {
		if wheel != 0 {
			return h.ScrollSecondary(a, m, wheel*2)
		}
		if fresh {
			rec, ok := h.selectedRecord(m)
			for _, act := range h.Actions {
				if !act.Disabled && act.Rect.contains(x, y) {
					switch act.ID {
					case "resume":
						if ok {
							a.closeModal(true)
							a.resumeACPSessionFromHistory(rec)
						}
					case "rename":
						if ok {
							a.renameACPSessionFromHistory(h, rec)
						}
					case "delete":
						if ok {
							a.confirmDeleteACPSession(h, rec)
						}
					case "new":
						a.closeModal(true)
						a.newACPSession()
					}
					return true
				}
			}
		}
		return true
	}
	return false
}

func (a *App) acpHistoryPathsForRoot(root string) (wsKey, histDir string) {
	if strings.TrimSpace(root) == "" {
		root = a.root
	}
	wsKey = a.workspace().SessionKey(root)
	if wsKey == "" {
		wsKey = root
	}
	if a.cfg.FilePath != "" {
		histDir = filepath.Join(filepath.Dir(a.cfg.FilePath), "acp-sessions")
	}
	return wsKey, histDir
}

func (a *App) acpHistoryPaths() (wsKey, histDir string) {
	return a.acpHistoryPathsForRoot(a.activeACPEffectiveRoot())
}

func (a *App) saveACPSessionSnapshot() {
	if a.acp == nil || isNativeAgentID(a.acp.agentID) {
		return
	}
	st := a.acp
	if st.viewingSnapshot || st.sessionLoading || strings.TrimSpace(st.sessionID) == "" || st.deletedSessionID == st.sessionID {
		return
	}
	wsKey, histDir := a.acpHistoryPaths()
	if histDir == "" {
		return
	}
	var msgs []acp.SessionPreviewMessage
	turns := 0
	firstPrompt := ""
	for _, blk := range st.blocks {
		switch blk.Kind {
		case acpBlockUser:
			txt := strings.TrimSpace(blk.Text.String())
			if txt == "" {
				continue
			}
			turns++
			if firstPrompt == "" {
				firstPrompt = txt
			}
			msgs = append(msgs, acp.SessionPreviewMessage{
				Role:      "user",
				Text:      txt,
				Timestamp: blk.CreatedAt,
			})
		case acpBlockAssistant:
			txt := strings.TrimSpace(blk.Text.String())
			if txt == "" {
				continue
			}
			msgs = append(msgs, acp.SessionPreviewMessage{
				Role:      "assistant",
				Text:      txt,
				Timestamp: blk.CreatedAt,
			})
		case acpBlockThought:
			txt := strings.TrimSpace(blk.Text.String())
			if txt == "" {
				continue
			}
			if len(txt) > 300 {
				txt = txt[:300] + "…"
			}
			msgs = append(msgs, acp.SessionPreviewMessage{
				Role:      "thought",
				Text:      txt,
				Timestamp: blk.CreatedAt,
			})
		case acpBlockToolCall:
			tLbl := strings.TrimSpace(blk.Title)
			if tLbl == "" {
				tLbl = strings.TrimSpace(blk.ToolName)
			}
			if tLbl == "" {
				continue
			}
			msgs = append(msgs, acp.SessionPreviewMessage{
				Role:      "tool",
				Title:     tLbl,
				Timestamp: blk.CreatedAt,
			})
		}
	}
	if len(msgs) == 0 {
		return
	}

	existing, hasExisting := acp.LoadSessionRecord(histDir, wsKey, st.agentID, st.sessionID)
	title := ""
	if hasExisting && strings.TrimSpace(existing.Title) != "" {
		title = existing.Title
	}
	if title == "" {
		title = deriveACPSessionTitle(firstPrompt, st.sessionID)
	}
	model := ""
	for _, opt := range st.configOptions {
		if acpConfigOptionKind(opt) == "model" {
			model = opt.EffectiveValueLabel()
			break
		}
	}
	if model == "" && st.models != nil {
		model = st.models.CurrentModelID
	}
	mode := ""
	if st.modes != nil {
		mode = st.modes.CurrentModeID
	}
	loadable := st.client != nil && st.client.InitResult().AgentCapabilities.LoadSession
	rec := acp.SessionRecord{
		SessionID:    st.sessionID,
		AgentID:      st.agentID,
		AgentName:    nonEmpty(st.agentName, st.agentID),
		WorkspaceKey: wsKey,
		CWD:          a.root,
		Title:        title,
		Model:        model,
		Mode:         mode,
		TurnCount:    turns,
		Loadable:     loadable || existing.Loadable,
		Remote:       existing.Remote,
		CreatedAt:    existing.CreatedAt,
		UpdatedAt:    time.Now(),
		Messages:     msgs,
	}
	_ = acp.SaveSessionRecord(histDir, rec)
}

func deriveACPSessionTitle(firstPrompt, sessionID string) string {
	s := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(firstPrompt, "\r\n", " "), "\n", " "))
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	if s == "" {
		return "Session " + shortID(sessionID)
	}
	runes := []rune(s)
	if len(runes) > 64 {
		return string(runes[:63]) + "…"
	}
	return s
}

func (a *App) buildACPHistoryItems(records []acp.SessionRecord, activeID, selectID string) ([]item, int) {
	items := make([]item, 0, len(records))
	selected := 0
	for i, rec := range records {
		rec := rec
		lbl := rec.Title
		if lbl == "" {
			lbl = "Session " + shortID(rec.SessionID)
		}
		badgeKind := ""
		if rec.SessionID == activeID {
			lbl = "● " + lbl
			badgeKind = "active"
		} else if rec.Remote {
			badgeKind = "info"
		}
		var detParts []string
		if rec.Model != "" {
			detParts = append(detParts, shortModelLabel(rec.Model))
		}
		if rec.TurnCount > 0 {
			detParts = append(detParts, fmt.Sprintf("%dt", rec.TurnCount))
		} else if rec.Remote {
			detParts = append(detParts, "remote")
		}
		if rel := formatRelativeTime(rec.UpdatedAt); rel != "" {
			detParts = append(detParts, rel)
		}
		if selectID != "" && rec.SessionID == selectID {
			selected = i
		} else if selectID == "" && rec.SessionID == activeID {
			selected = i
		}
		items = append(items, item{
			Label:     lbl,
			Detail:    strings.Join(detParts, " · "),
			Search:    rec.Title + " " + rec.SessionID + " " + rec.Model,
			Path:      rec.SessionID,
			BadgeKind: badgeKind,
			Action: func() {
				a.resumeACPSessionFromHistory(rec)
			},
		})
	}
	return items, selected
}

func (a *App) openACPHistoryModal(selectID string) {
	st := a.ensureACP()
	a.saveACPSessionSnapshot()
	wsKey, histDir := a.acpHistoryPaths()
	localRecs, _ := acp.ListSessionRecords(histDir, wsKey, st.agentID, 80)

	agentName := nonEmpty(st.agentName, st.agentID)
	activeID := st.sessionID
	loadable := st.client != nil && st.client.InitResult().AgentCapabilities.LoadSession
	canQueryRemote := st.client != nil && (st.client.InitResult().AgentCapabilities.SessionCapabilities.List != nil || loadable)

	merged := acp.MergeRemoteSessions(localRecs, nil, st.agentID, agentName, wsKey, loadable)
	hist := newACPHistoryModal(wsKey, histDir, st.agentID, agentName, activeID, loadable, canQueryRemote, merged)
	items, selected := a.buildACPHistoryItems(merged, activeID, selectID)

	sub := fmt.Sprintf("%d saved session(s) in %s", len(merged), filepath.Base(a.root))
	if canQueryRemote {
		sub += " · syncing live…"
	}
	m := &modal{
		Kind:         modalKindAgentHistory,
		Content:      hist,
		Title:        agentName + " Session History",
		Subtitle:     sub,
		InputEnabled: true,
		Filter:       true,
		Placeholder:  "Search ACP sessions by title, model, or ID…",
		Items:        items,
		Selected:     selected,
		Hint:         "Enter Resume · F2 Rename · Ctrl+D Delete · Ctrl+N New · Ctrl+C Copy · Esc Close",
	}
	a.setModal(m)
	hist.UserInteracted = false

	if canQueryRemote {
		cl := st.client
		root := a.root
		agentID := st.agentID
		go func() {
			ctx, cancel := context.WithTimeout(a.ctx, 3*time.Second)
			defer cancel()
			res, err := cl.ListSessions(ctx, root, "")
			a.post(func() {
				if a.modal != m || a.modal == nil || a.modal.Content != hist {
					return
				}
				hist.Loading = false
				if err == nil {
					hist.RemoteSynced = true
					combined := acp.MergeRemoteSessions(localRecs, res.Sessions, agentID, agentName, wsKey, loadable)
					hist.Records = make(map[string]acp.SessionRecord, len(combined))
					for _, r := range combined {
						hist.Records[r.SessionID] = r
					}
					curSelID := selectID
					if hist.UserInteracted {
						if cur, ok := hist.selectedRecord(m); ok {
							curSelID = cur.SessionID
						}
					}
					newItems, newSel := a.buildACPHistoryItems(combined, activeID, curSelID)
					m.Items = newItems
					m.Selected = newSel
					m.Subtitle = fmt.Sprintf("%d session(s) in %s · synced with %s", len(combined), filepath.Base(root), agentName)
					wasInteracted := hist.UserInteracted
					a.filterModal()
					hist.UserInteracted = wasInteracted
				} else {
					m.Subtitle = fmt.Sprintf("%d saved session(s) in %s", len(merged), filepath.Base(root))
				}
				a.invalidate()
			})
		}()
	}
}

func (a *App) restoreACPLocalTranscript(rec acp.SessionRecord) {
	if a.acp == nil {
		return
	}
	st := a.acp
	for _, msg := range rec.Messages {
		st.blockSeq++
		switch msg.Role {
		case "user":
			blk := &acpTranscriptBlock{
				ID:        fmt.Sprintf("hist-%d", st.blockSeq),
				Kind:      acpBlockUser,
				CreatedAt: msg.Timestamp,
				Rev:       1,
			}
			blk.Text.WriteString(msg.Text)
			st.blocks = append(st.blocks, blk)
		case "thought":
			blk := &acpTranscriptBlock{
				ID:        fmt.Sprintf("hist-%d", st.blockSeq),
				Kind:      acpBlockThought,
				Collapsed: true,
				CreatedAt: msg.Timestamp,
				Rev:       1,
			}
			blk.Text.WriteString(msg.Text)
			st.blocks = append(st.blocks, blk)
		case "tool":
			blk := &acpTranscriptBlock{
				ID:        fmt.Sprintf("hist-%d", st.blockSeq),
				Kind:      acpBlockToolCall,
				Title:     msg.Title,
				ToolName:  msg.Title,
				Status:    "completed",
				Collapsed: true,
				CreatedAt: msg.Timestamp,
				Rev:       1,
			}
			st.blocks = append(st.blocks, blk)
		case "assistant":
			blk := &acpTranscriptBlock{
				ID:        fmt.Sprintf("hist-%d", st.blockSeq),
				Kind:      acpBlockAssistant,
				Model:     rec.Model,
				CreatedAt: msg.Timestamp,
				Rev:       1,
			}
			blk.Text.WriteString(msg.Text)
			st.blocks = append(st.blocks, blk)
		}
	}
	st.autoFollow = true
}

func (a *App) resumeACPSessionFromHistory(rec acp.SessionRecord) {
	st := a.ensureACP()
	if st.turnActive || st.sessionLoading {
		a.notify("Wait for the current turn or session load to finish before switching sessions")
		return
	}
	a.saveACPSessionSnapshot()
	st.open = true
	a.focus = "acpInput"

	// Already on this active live session? Just ensure panel is focused.
	if st.client != nil && !st.viewingSnapshot && st.sessionID == rec.SessionID && st.state == acp.StateReady {
		if len(st.blocks) == 0 && len(rec.Messages) > 0 {
			a.restoreACPLocalTranscript(rec)
		}
		a.notify("Already viewing session " + shortID(rec.SessionID))
		a.invalidate()
		return
	}

	// Case 1: Live ACP connection supports session/load -> call session/load directly!
	if st.client != nil && st.state == acp.StateReady && st.client.InitResult().AgentCapabilities.LoadSession {
		prevBlocks := st.blocks
		prevTranscriptSize := st.transcriptSize
		prevScrollTop := st.scrollTop
		prevSessionID := st.sessionID
		prevLastSessionID := st.lastSessionID
		prevViewingSnapshot := st.viewingSnapshot
		prevSnapshotTitle := st.snapshotTitle
		prevModes := st.modes
		prevModels := st.models
		prevConfigOptions := st.configOptions

		cl, seq, root := st.client, st.connectSeq, a.root
		if lane := a.laneForACPState(st); lane != nil {
			root = lane.effectiveRoot(a.root)
		}
		st.loadSeq++
		loadSeq := st.loadSeq
		st.sessionLoading = true
		st.loadingSessionID = rec.SessionID
		st.viewingSnapshot = false
		st.snapshotTitle = ""
		st.state = acp.StateStarting
		st.blocks = nil
		st.transcriptSize = 0
		st.scrollTop = 0
		st.autoFollow = true
		a.appendACPSystemBlock("Loading session " + shortID(rec.SessionID) + "…")
		a.invalidate()
		go func() {
			ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
			defer cancel()
			loadRes, err := cl.LoadSession(ctx, rec.SessionID, root, nil)
			a.post(func() {
				a.withACPSession(st, func() {
					if a.acp == nil || a.acp.connectSeq != seq || a.acp.loadSeq != loadSeq {
						return
					}
					a.acp.sessionLoading = false
					a.acp.loadingSessionID = ""
					if err != nil {
						if len(rec.Messages) > 0 {
							// Enter explicit read-only snapshot mode detached from prevSessionID so
							// prompts cannot accidentally go to the old session or pollute its history.
							a.acp.blocks = nil
							a.acp.transcriptSize = 0
							a.acp.scrollTop = 0
							a.acp.sessionID = ""
							a.acp.lastSessionID = ""
							a.acp.viewingSnapshot = true
							a.acp.snapshotTitle = rec.Title
							a.acp.state = acp.StateReady
							a.restoreACPLocalTranscript(rec)
							a.appendACPSystemBlock(fmt.Sprintf("Viewing read-only local snapshot of %q (session/load failed: %v) · click New for a live chat", rec.Title, err))
						} else {
							// No local snapshot available: restore the previous live session intact.
							a.acp.blocks = prevBlocks
							a.acp.transcriptSize = prevTranscriptSize
							a.acp.scrollTop = prevScrollTop
							a.acp.sessionID = prevSessionID
							a.acp.lastSessionID = prevLastSessionID
							a.acp.viewingSnapshot = prevViewingSnapshot
							a.acp.snapshotTitle = prevSnapshotTitle
							a.acp.modes = prevModes
							a.acp.models = prevModels
							a.acp.configOptions = prevConfigOptions
							a.acp.state = acp.StateReady
							a.appendACPSystemBlock("Failed to load session " + shortID(rec.SessionID) + ": " + err.Error())
						}
						a.invalidate()
						return
					}
					a.acp.viewingSnapshot = false
					a.acp.snapshotTitle = ""
					a.acp.deletedSessionID = ""
					a.acp.sessionID = rec.SessionID
					a.acp.lastSessionID = rec.SessionID
					a.acp.state = acp.StateReady
					if loadRes.Modes != nil {
						a.acp.modes = loadRes.Modes
					}
					if loadRes.Models != nil {
						a.acp.models = loadRes.Models
					}
					if len(loadRes.ConfigOptions) > 0 {
						a.acp.configOptions = loadRes.ConfigOptions
					}
					hasReplayed := false
					for _, b := range a.acp.blocks {
						if b.Kind == acpBlockUser || b.Kind == acpBlockAssistant {
							hasReplayed = true
							break
						}
					}
					if !hasReplayed && len(rec.Messages) > 0 {
						a.restoreACPLocalTranscript(rec)
					}
					a.appendACPSystemBlock("Resumed session " + shortID(rec.SessionID) + " (" + rec.Title + ")")
					a.invalidate()
				})
			})
		}()
		return
	}

	// Case 2: Live ACP connection does NOT support session/load -> display local snapshot read-only.
	if st.client != nil && st.state == acp.StateReady {
		if len(rec.Messages) > 0 {
			st.blocks = nil
			st.transcriptSize = 0
			st.scrollTop = 0
			st.autoFollow = true
			st.sessionID = ""
			st.lastSessionID = ""
			st.viewingSnapshot = true
			st.snapshotTitle = rec.Title
			a.restoreACPLocalTranscript(rec)
			a.appendACPSystemBlock(fmt.Sprintf("Viewing read-only local snapshot of %q (%s does not advertise session/load) · click New for a live chat", rec.Title, nonEmpty(st.agentName, st.agentID)))
		} else {
			a.notify(fmt.Sprintf("%s does not advertise session/load and no local snapshot is saved", nonEmpty(st.agentName, st.agentID)))
		}
		a.invalidate()
		return
	}

	// Case 3: Not connected yet -> start ACP with resume=true and fall back to read-only snapshot on failure.
	st.blocks = nil
	st.transcriptSize = 0
	st.scrollTop = 0
	st.autoFollow = true
	st.lastSessionID = rec.SessionID
	cp := rec
	st.pendingResumeSnapshot = &cp
	a.startACPSession(true)
}

func (a *App) renameACPSessionFromHistory(h *acpHistoryModal, rec acp.SessionRecord) {
	a.prompt("Rename Session", rec.Title, func(val string) {
		val = strings.TrimSpace(val)
		if val == "" {
			a.openACPHistoryModal(rec.SessionID)
			return
		}
		if err := acp.RenameSessionRecord(h.HistoryDir, h.WorkspaceKey, h.AgentID, rec.SessionID, val); err != nil {
			a.notify("Rename failed: " + err.Error())
		} else {
			a.notify("Session renamed to " + val)
		}
		a.openACPHistoryModal(rec.SessionID)
	})
}

func (a *App) confirmDeleteACPSession(h *acpHistoryModal, rec acp.SessionRecord) {
	a.setModal(&modal{
		Title:      "Delete Saved ACP Session?",
		Subtitle:   fmt.Sprintf("%s (%s)", rec.Title, shortID(rec.SessionID)),
		Compact:    true,
		AutoHeight: true,
		Items: []item{
			{
				Label:  "Delete local record",
				Detail: "Removes SunBook's locally saved transcript snapshot for this session",
				Action: func() {
					if err := acp.DeleteSessionRecord(h.HistoryDir, h.WorkspaceKey, h.AgentID, rec.SessionID); err != nil {
						a.notify("Delete failed: " + err.Error())
					} else {
						if a.acp != nil && a.acp.sessionID == rec.SessionID {
							a.acp.deletedSessionID = rec.SessionID
						}
						a.notify("Deleted local record for " + shortID(rec.SessionID))
					}
					a.openACPHistoryModal("")
				},
			},
			{
				Label:  "Cancel",
				Detail: "Return to Session History",
				Action: func() { a.openACPHistoryModal(rec.SessionID) },
			},
		},
		Hint: "Enter confirms · Esc cancels",
	})
}
