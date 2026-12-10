package ui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
	"sunbook/internal/agent/harness"
	"sunbook/internal/config"
	"sunbook/internal/text"
)

type adeSessionRowKind uint8

const (
	adeSessionRowHeading adeSessionRowKind = iota
	adeSessionRowLane
	adeSessionRowNativeHistory
	adeSessionRowACPHistory
	adeSessionRowEmpty
)

type adeSessionRow struct {
	Kind         adeSessionRowKind
	Heading      bool
	Label        string
	Count        string
	Detail       string
	Hint         string
	LaneID       int
	SourceRoot   string
	WorkspaceKey string
	NativeSum    *harness.SessionSummary
	ACPRec       *acp.SessionRecord
}

type adeSessionRowHit struct {
	rect
	RowIndex int
}

type adeSessionsSidebarState struct {
	filter       string
	filterCursor int
	filterOffset int
	selected     int
	top          int

	// Async saved history cache for the current workspace & active agent.
	dirty          bool
	loading        bool
	loadSeq        uint64
	loadedRoot     string
	loadedWsKey    string
	loadedAgentID  string
	loadedIsNative bool
	nativeHistory  []harness.SessionSummary
	acpHistory     []acp.SessionRecord
	loadErr        string

	// Per-frame transient rects (cleared in clearADELayoutRects / resetADEFrameHitboxes).
	sessionFilterR rect
	sessionListR   rect
	rowHits        []adeSessionRowHit
}

func (s *adeSessionsSidebarState) clearFrameRects() {
	s.sessionFilterR = rect{}
	s.sessionListR = rect{}
	s.rowHits = s.rowHits[:0]
}

func (s *adeSessionsSidebarState) resetForWorkspaceSwitch() {
	s.filter = ""
	s.filterCursor = 0
	s.filterOffset = 0
	s.selected = 0
	s.top = 0
	s.dirty = true
	s.loading = false
	s.loadSeq++
	s.loadedRoot = ""
	s.loadedWsKey = ""
	s.loadedAgentID = ""
	s.nativeHistory = nil
	s.acpHistory = nil
	s.loadErr = ""
	s.clearFrameRects()
}

func (a *App) adeSessionsState() *adeSessionsSidebarState {
	return &a.ensureADE().sessions
}

func (a *App) currentADESessionsAgentID() string {
	if a.acp != nil && strings.TrimSpace(a.acp.agentID) != "" {
		return strings.TrimSpace(a.acp.agentID)
	}
	id, _, _ := a.resolveInitialAgent()
	if strings.TrimSpace(id) == "" {
		return config.NativeAgentID
	}
	return strings.TrimSpace(id)
}

func (a *App) markADESessionsDirty() {
	if a.ade == nil {
		return
	}
	a.ade.sessions.dirty = true
}

func (a *App) refreshADESessionsAsync(force bool) {
	ss := a.adeSessionsState()
	agentID := a.currentADESessionsAgentID()
	isNative := isNativeAgentID(agentID)
	root := a.activeACPEffectiveRoot()
	if !force && !ss.dirty && ss.loadedRoot == root && ss.loadedAgentID == agentID {
		return
	}
	if !force && ss.loading && ss.loadedRoot == root && ss.loadedAgentID == agentID {
		return
	}

	wsGen := a.workspaceGen
	ss.loadSeq++
	seq := ss.loadSeq
	ss.loading = true
	ss.dirty = false
	ss.loadErr = ""
	ss.loadedRoot = root
	ss.loadedAgentID = agentID
	ss.loadedIsNative = isNative

	var wsKey, sessDir, histDir string
	if isNative {
		wsKey, sessDir, _ = a.agentHistoryPathsForRoot(root)
	} else {
		wsKey, histDir = a.acpHistoryPathsForRoot(root)
	}
	ss.loadedWsKey = wsKey

	go func() {
		if isNative {
			list, err := harness.ListWorkspaceSessions(sessDir, wsKey, 60)
			a.post(func() {
				if a.workspaceGen != wsGen || a.ade == nil || a.ade.sessions.loadSeq != seq {
					return
				}
				cur := &a.ade.sessions
				cur.loading = false
				cur.loadedRoot = root
				cur.loadedWsKey = wsKey
				cur.loadedAgentID = agentID
				cur.loadedIsNative = true
				if err != nil {
					cur.loadErr = err.Error()
					cur.nativeHistory = nil
				} else {
					cur.loadErr = ""
					cur.nativeHistory = list
				}
				cur.acpHistory = nil
				a.invalidate()
			})
			return
		}

		recs, err := acp.ListSessionRecords(histDir, wsKey, agentID, 60)
		a.post(func() {
			if a.workspaceGen != wsGen || a.ade == nil || a.ade.sessions.loadSeq != seq {
				return
			}
			cur := &a.ade.sessions
			cur.loading = false
			cur.loadedRoot = root
			cur.loadedWsKey = wsKey
			cur.loadedAgentID = agentID
			cur.loadedIsNative = false
			if err != nil {
				cur.loadErr = err.Error()
				cur.acpHistory = nil
			} else {
				cur.loadErr = ""
				cur.acpHistory = recs
			}
			cur.nativeHistory = nil
			a.invalidate()
		})
	}()
}

func (a *App) adeLanePendingReviewCount(l *adeLane) int {
	if l == nil {
		return 0
	}
	if l.Isolation == adeLaneWorktree && l.Review != nil && l.Review.Session != nil {
		return l.Review.Session.Summary().PendingFiles
	}
	if a.agentReview == nil || a.agentReview.Session == nil {
		return 0
	}
	n := 0
	for _, rf := range a.agentReview.Session.Files {
		if rf != nil && rf.Pending() && rf.LaneID == l.ID {
			n++
		}
	}
	return n
}

func adeSessionFilterMatches(query string, fields ...string) bool {
	q := strings.TrimSpace(query)
	if q == "" {
		return true
	}
	combined := strings.Join(fields, " ")
	return searchWordsMatch(combined, q) || fuzzy(combined, q)
}

func (a *App) adeSessionRows() []adeSessionRow {
	ss := a.adeSessionsState()
	q := strings.TrimSpace(ss.filter)

	lanes := a.allACPLanes()
	var laneRows []adeSessionRow
	for _, l := range lanes {
		if l == nil {
			continue
		}
		agentShort := "Native"
		if l.ACP != nil {
			agentShort = shortADEAgentLabel(l.ACP.agentName)
		}
		title := strings.TrimSpace(l.Title)
		if title == "" {
			title = agentShort
		}
		display := fmt.Sprintf("#%d %s", l.ID, title)
		if !adeSessionFilterMatches(q, display, title, agentShort, l.Branch, l.WorkRoot, fmt.Sprintf("lane %d", l.ID)) {
			continue
		}
		hint := a.laneDisplayName(l)
		if l.Isolation == adeLaneWorktree && l.Branch != "" {
			hint += " · wt:" + l.Branch
		}
		hint += " · Enter switch · s split · x close · r rename"
		laneRows = append(laneRows, adeSessionRow{
			Kind:   adeSessionRowLane,
			Label:  display,
			Detail: agentShort,
			Hint:   hint,
			LaneID: l.ID,
		})
	}

	var rows []adeSessionRow
	rows = append(rows, adeSessionRow{
		Kind:    adeSessionRowHeading,
		Heading: true,
		Label:   "ACTIVE LANES",
		Count:   fmt.Sprintf("%d", len(laneRows)),
	})
	if len(laneRows) == 0 {
		msg := "No matching lanes"
		if q == "" {
			msg = "No active lanes"
		}
		rows = append(rows, adeSessionRow{
			Kind:  adeSessionRowEmpty,
			Label: msg,
		})
	} else {
		rows = append(rows, laneRows...)
	}

	// Section 2: Saved History for the active agent type (Native vs External ACP).
	agentID := a.currentADESessionsAgentID()
	isNative := isNativeAgentID(agentID)
	var histRows []adeSessionRow
	if isNative {
		for i := range ss.nativeHistory {
			s := ss.nativeHistory[i]
			title := strings.TrimSpace(s.Title)
			if title == "" {
				title = "Session " + shortID(s.SessionID)
			}
			if !adeSessionFilterMatches(q, title, s.SessionID, s.Model, s.PreviewSnippet) {
				continue
			}
			detParts := []string{}
			if s.TurnCount > 0 {
				detParts = append(detParts, fmt.Sprintf("%dt", s.TurnCount))
			}
			if rel := formatRelativeTime(s.UpdatedAt); rel != "" {
				detParts = append(detParts, rel)
			}
			sCopy := s
			histRows = append(histRows, adeSessionRow{
				Kind:         adeSessionRowNativeHistory,
				Label:        title,
				Detail:       strings.Join(detParts, " "),
				Hint:         title + " · Enter resume · o new lane · f fork · F2/r rename · d delete · h preview",
				SourceRoot:   ss.loadedRoot,
				WorkspaceKey: ss.loadedWsKey,
				NativeSum:    &sCopy,
			})
		}
	} else {
		for i := range ss.acpHistory {
			rec := ss.acpHistory[i]
			title := strings.TrimSpace(rec.Title)
			if title == "" {
				title = "Session " + shortID(rec.SessionID)
			}
			if !adeSessionFilterMatches(q, title, rec.SessionID, rec.Model, rec.AgentName) {
				continue
			}
			detParts := []string{}
			if rec.TurnCount > 0 {
				detParts = append(detParts, fmt.Sprintf("%dt", rec.TurnCount))
			}
			if rel := formatRelativeTime(rec.UpdatedAt); rel != "" {
				detParts = append(detParts, rel)
			}
			recCopy := rec
			histRows = append(histRows, adeSessionRow{
				Kind:         adeSessionRowACPHistory,
				Label:        title,
				Detail:       strings.Join(detParts, " "),
				Hint:         title + " · Enter resume · o new lane · F2/r rename · d delete · h preview",
				SourceRoot:   ss.loadedRoot,
				WorkspaceKey: ss.loadedWsKey,
				ACPRec:       &recCopy,
			})
		}
	}

	histCount := fmt.Sprintf("%d", len(histRows))
	if ss.loading && len(histRows) == 0 {
		histCount = "…"
	}
	rows = append(rows, adeSessionRow{
		Kind:    adeSessionRowHeading,
		Heading: true,
		Label:   "SAVED HISTORY",
		Count:   histCount,
	})
	if len(histRows) == 0 {
		msg := "No saved sessions yet"
		switch {
		case ss.loading:
			msg = "Loading saved sessions…"
		case ss.loadErr != "":
			msg = "History error: " + ss.loadErr
		case q != "":
			msg = "No matching saved sessions"
		}
		rows = append(rows, adeSessionRow{
			Kind:  adeSessionRowEmpty,
			Label: msg,
		})
	} else {
		rows = append(rows, histRows...)
	}
	return rows
}

func adeSessionRowSelectable(row adeSessionRow) bool {
	return !row.Heading && row.Kind != adeSessionRowEmpty
}

func (a *App) clampADESessionsSelection(rows []adeSessionRow) {
	ss := a.adeSessionsState()
	if len(rows) == 0 {
		ss.selected = 0
		return
	}
	if ss.selected < 0 {
		ss.selected = 0
	}
	if ss.selected >= len(rows) {
		ss.selected = len(rows) - 1
	}
	if adeSessionRowSelectable(rows[ss.selected]) {
		return
	}
	for i := ss.selected + 1; i < len(rows); i++ {
		if adeSessionRowSelectable(rows[i]) {
			ss.selected = i
			return
		}
	}
	for i := ss.selected - 1; i >= 0; i-- {
		if adeSessionRowSelectable(rows[i]) {
			ss.selected = i
			return
		}
	}
}

func (a *App) drawADESessionsSidebar() {
	r := a.sideRect
	ss := a.adeSessionsState()
	ss.clearFrameRects()
	if r.W < 6 || r.H < 4 {
		return
	}

	// Ensure saved history is loaded for the active workspace & agent.
	curAgentID := a.currentADESessionsAgentID()
	if !ss.loading && (ss.dirty || ss.loadedRoot != a.root || ss.loadedAgentID != curAgentID) {
		a.refreshADESessionsAsync(false)
	}

	ascii := a.effectiveActivityIcons() == "ascii"

	// Row 0: Sidebar header + right-aligned Refresh & History preview buttons.
	refreshLbl := a.actionLabel("ade.sessionsRefresh", "Refresh", true)
	refreshW := text.Width(refreshLbl, 4) + 2
	histLbl := a.actionLabel("agent.sessions", "History", true)
	histW := text.Width(histLbl, 4) + 2
	reserved := refreshW + 1
	showHistBtn := r.W >= 18
	if showHistBtn {
		reserved += histW + 1
	}
	a.drawSidebarHeader("SESSIONS", reserved)
	rx := r.X + r.W - 1
	if rx-refreshW > r.X+5 {
		rx -= refreshW
		a.drawButton(rx, r.Y, refreshLbl, "ade.sessionsRefresh", "Refresh saved sessions (Shift+R)", false)
		rx--
	}
	if showHistBtn && rx-histW > r.X+5 {
		rx -= histW
		a.drawButton(rx, r.Y, histLbl, "agent.sessions", "Open full Session History preview modal (h)", false)
	}

	// Row 1: Action button band (+ Lane, + Wt, Cast).
	a.sidebarBand(r.Y + 1)
	actX := r.X + 1
	actEnd := r.X + r.W - 1
	type quickBtn struct {
		full, compact, id, hint string
	}
	qBtns := []quickBtn{
		{"+ Lane", "+L", "ade.newLane", "Create new shared Agent lane (n)"},
		{"+ Wt", "+W", "ade.newWorktreeLane", "Create new Git Worktree Agent lane (w)"},
		{"Cast", "»", "ade.broadcast", "Broadcast prompt to multiple lanes (b)"},
	}
	totalFull := 0
	for i, qb := range qBtns {
		if i > 0 {
			totalFull++
		}
		totalFull += text.Width(qb.full, 4) + 2
	}
	useCompact := actX+totalFull > actEnd
	for _, qb := range qBtns {
		lbl := qb.full
		if useCompact {
			lbl = qb.compact
		}
		bw := text.Width(lbl, 4) + 2
		if actX+bw > actEnd {
			break
		}
		actX += a.drawButton(actX, r.Y+1, lbl, qb.id, qb.hint, false) + 1
	}

	// Row 2: Inline filter box.
	filterW := max(1, r.W-2)
	if ss.filter != "" && r.W >= 12 {
		filterW = max(1, r.W-6)
	}
	ss.sessionFilterR = rect{r.X + 1, r.Y + 2, filterW, 1}
	ss.filterOffset = a.drawSidebarInput(ss.sessionFilterR, ss.filter, ss.filterCursor, "Filter lanes & history (/)", "adeSessionsFilter")
	if ss.filter != "" && r.W >= 12 {
		clrLbl := "×"
		if ascii {
			clrLbl = "x"
		}
		a.drawButton(r.X+r.W-4, r.Y+2, clrLbl, "ade.sessionsClearFilter", "Clear filter (Esc)", false)
	}

	// Rows 3..H-1: Active Lanes + Saved History list.
	listY := r.Y + 3
	listH := max(0, r.Y+r.H-listY)
	ss.sessionListR = rect{r.X, listY, r.W, listH}
	if listH <= 0 {
		return
	}

	rows := a.adeSessionRows()
	a.clampADESessionsSelection(rows)
	if ss.selected < ss.top {
		ss.top = ss.selected
	}
	if ss.selected >= ss.top+listH {
		ss.top = ss.selected - listH + 1
	}
	ss.top = max(0, min(ss.top, max(0, len(rows)-listH)))

	activeLaneID := 0
	visSet := map[int]bool{}
	splitActive := false
	if a.adeMux != nil {
		activeLaneID = a.adeMux.activeLaneID
		splitActive = a.adeMux.layout != adeMuxFocused && a.adeMux.zoomedLaneID == 0
		for _, vid := range a.adeMux.visibleLaneIDs {
			visSet[vid] = true
		}
	}
	activeSessionID := ""
	if a.acp != nil {
		activeSessionID = a.acp.sessionID
	}

	needsScroll := len(rows) > listH
	rightMargin := 1
	if needsScroll {
		rightMargin = 2
	}

	for i := 0; i < listH && ss.top+i < len(rows); i++ {
		idx := ss.top + i
		row := rows[idx]
		y := listY + i
		if row.Heading {
			a.sidebarGroup(y, row.Label, row.Count, 0)
			continue
		}
		if row.Kind == adeSessionRowEmpty {
			a.put(r.X+2, y, max(0, r.W-3), fitLabel(row.Label, max(0, r.W-3)), a.chrome.Foreground(a.colors.muted))
			continue
		}

		st := a.chrome
		isSelected := idx == ss.selected
		if isSelected {
			st = a.drawFileSelection(rect{r.X, y, r.W, 1}, a.focus == "adeSessions" || a.focus == "adeSessionsFilter")
		}
		endX := r.X + r.W - rightMargin

		switch row.Kind {
		case adeSessionRowLane:
			lane := a.findADELane(row.LaneID)
			if lane == nil {
				for _, l := range a.allACPLanes() {
					if l != nil && l.ID == row.LaneID {
						lane = l
						break
					}
				}
			}
			isActive := row.LaneID == activeLaneID
			isSplitVis := splitActive && visSet[row.LaneID]
			if isActive {
				a.put(r.X, y, 1, "▎", st.Foreground(a.accent.GetForeground()).Bold(true))
			} else if isSplitVis {
				a.put(r.X, y, 1, "▎", st.Foreground(a.colors.border))
			}

			glyph, glyphColor := a.adeLaneStatusGlyph(lane, ascii)
			gx := r.X + 1
			gw := text.Width(glyph, 4)
			if gx+gw <= endX {
				a.put(gx, y, gw, glyph, st.Foreground(glyphColor))
			}

			// Right-aligned badges: perm count, review count, unread, split marker.
			bx := endX
			if lane != nil {
				if pn := acpLanePendingPermCount(lane.ACP); pn > 0 {
					badge := fmt.Sprintf("⚠%d", pn)
					if ascii {
						badge = fmt.Sprintf("!%d", pn)
					}
					bw := text.Width(badge, 4)
					if bx-bw > gx+gw+6 {
						bx -= bw
						a.put(bx, y, bw, badge, st.Foreground(a.colors.warning).Bold(true))
						bx--
					}
				}
				if rn := a.adeLanePendingReviewCount(lane); rn > 0 {
					badge := fmt.Sprintf("±%d", rn)
					if ascii {
						badge = fmt.Sprintf("~%d", rn)
					}
					bw := text.Width(badge, 4)
					if bx-bw > gx+gw+6 {
						bx -= bw
						a.put(bx, y, bw, badge, st.Foreground(a.accent.GetForeground()))
						bx--
					}
				}
				if lane.Unread {
					uGlyph := "●"
					if ascii {
						uGlyph = "*"
					}
					uw := text.Width(uGlyph, 4)
					if bx-uw > gx+gw+6 {
						bx -= uw
						a.put(bx, y, uw, uGlyph, st.Foreground(a.colors.info).Bold(true))
						bx--
					}
				}
				if isSplitVis {
					sGlyph := "◫"
					if ascii {
						sGlyph = "|"
					}
					sw := text.Width(sGlyph, 4)
					if bx-sw > gx+gw+8 {
						bx -= sw
						a.put(bx, y, sw, sGlyph, st.Foreground(a.colors.muted))
						bx--
					}
				}
			}

			tx := gx + gw + 1
			avail := max(0, bx-tx)
			if avail > 0 {
				labelStyle := st
				if isActive {
					labelStyle = st.Foreground(a.accent.GetForeground()).Bold(true)
				}
				if lane != nil && lane.Isolation == adeLaneWorktree && lane.Branch != "" {
					wtTag := " ⎇" + lane.Branch
					if ascii {
						wtTag = " wt:" + lane.Branch
					}
					wtW := text.Width(wtTag, 4)
					baseW := text.Width(row.Label, 4)
					if baseW+wtW <= avail {
						a.put(tx, y, baseW, row.Label, labelStyle)
						a.put(tx+baseW, y, wtW, wtTag, st.Foreground(a.colors.folder))
					} else if avail > 10 {
						nameSpace := max(5, avail/2)
						nameShown := fitLabel(row.Label, nameSpace)
						nw := text.Width(nameShown, 4)
						a.put(tx, y, nw, nameShown, labelStyle)
						rem := avail - nw
						if rem > 3 {
							a.put(tx+nw, y, rem, fitLabel(wtTag, rem), st.Foreground(a.colors.folder))
						}
					} else {
						a.put(tx, y, avail, fitLabel(row.Label+wtTag, avail), labelStyle)
					}
				} else {
					mainText := row.Label
					if lane != nil && strings.TrimSpace(lane.Title) != "" && row.Detail != "" {
						agentTag := " · " + row.Detail
						if text.Width(mainText+agentTag, 4) <= avail {
							bw := text.Width(mainText, 4)
							a.put(tx, y, bw, mainText, labelStyle)
							a.put(tx+bw, y, avail-bw, agentTag, st.Foreground(a.colors.muted))
							mainText = ""
						}
					}
					if mainText != "" {
						a.put(tx, y, avail, fitLabel(mainText, avail), labelStyle)
					}
				}
			}

		case adeSessionRowNativeHistory, adeSessionRowACPHistory:
			sid := ""
			if row.NativeSum != nil {
				sid = row.NativeSum.SessionID
			} else if row.ACPRec != nil {
				sid = row.ACPRec.SessionID
			}
			isCurrent := activeSessionID != "" && sid == activeSessionID
			tx := r.X + 1
			if isCurrent {
				dot := "● "
				if ascii {
					dot = "* "
				}
				a.put(tx, y, 2, dot, st.Foreground(a.colors.success).Bold(true))
				tx += 2
			} else {
				tx++
			}
			avail := max(0, endX-tx)
			if row.Detail != "" && avail > 10 {
				detW := min(avail/3, text.Width(row.Detail, 4))
				if detW > 0 {
					a.put(endX-detW, y, detW, fitLabel(row.Detail, detW), st.Foreground(a.colors.muted))
					avail -= detW + 1
				}
			}
			if avail > 0 {
				a.put(tx, y, avail, fitLabel(row.Label, avail), st)
			}
		}

		ss.rowHits = append(ss.rowHits, adeSessionRowHit{
			rect:     rect{r.X, y, r.W, 1},
			RowIndex: idx,
		})
	}
	a.sidebarScroll(ss.sessionListR, ss.top, len(rows))
}

// --- Filter input helpers ---

func (a *App) focusADESessionsFilter() {
	a.showSidebar("Sessions")
	ss := a.adeSessionsState()
	a.focus = "adeSessionsFilter"
	ss.filterCursor = len(ss.filter)
}

func (a *App) setADESessionsFilter(s string) {
	ss := a.adeSessionsState()
	ss.filter = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s)
	ss.filterCursor = len(ss.filter)
	ss.selected = 0
	ss.top = 0
}

func (a *App) insertADESessionsFilter(s string) {
	ss := a.adeSessionsState()
	p := min(ss.filterCursor, len(ss.filter))
	tail := len(ss.filter) - p
	a.setADESessionsFilter(ss.filter[:p] + s + ss.filter[p:])
	ss.filterCursor = text.Snap(ss.filter, len(ss.filter)-tail)
}

func (a *App) adeSessionsFilterKey(e *tcell.EventKey, name string) {
	ss := a.adeSessionsState()
	switch name {
	case "escape":
		if ss.filter != "" {
			a.setADESessionsFilter("")
		} else {
			a.focus = "adeSessions"
		}
	case "enter", "down", "tab":
		a.focus = "adeSessions"
		a.clampADESessionsSelection(a.adeSessionRows())
	case "ctrl+u":
		a.setADESessionsFilter("")
	case "left":
		ss.filterCursor = text.Prev(ss.filter, ss.filterCursor)
	case "right":
		ss.filterCursor = text.Next(ss.filter, ss.filterCursor)
	case "home":
		ss.filterCursor = 0
	case "end", "ctrl+e":
		ss.filterCursor = len(ss.filter)
	case "backspace", "backspace2":
		if ss.filterCursor > 0 {
			prev := text.Prev(ss.filter, ss.filterCursor)
			ss.filter = ss.filter[:prev] + ss.filter[ss.filterCursor:]
			ss.filterCursor = prev
			ss.selected = 0
			ss.top = 0
		}
	case "delete":
		if ss.filterCursor < len(ss.filter) {
			next := text.Next(ss.filter, ss.filterCursor)
			ss.filter = ss.filter[:ss.filterCursor] + ss.filter[next:]
			ss.selected = 0
			ss.top = 0
		}
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.insertADESessionsFilter(e.Str())
		}
	}
}

// --- List navigation & row actions ---

func (a *App) adeSessionsSelectedRow() (adeSessionRow, bool) {
	ss := a.adeSessionsState()
	rows := a.adeSessionRows()
	a.clampADESessionsSelection(rows)
	if ss.selected < 0 || ss.selected >= len(rows) {
		return adeSessionRow{}, false
	}
	row := rows[ss.selected]
	if !adeSessionRowSelectable(row) {
		return adeSessionRow{}, false
	}
	return row, true
}

func (a *App) moveADESessionsSelection(dir int) {
	ss := a.adeSessionsState()
	rows := a.adeSessionRows()
	if len(rows) == 0 {
		return
	}
	idx := ss.selected + dir
	for idx >= 0 && idx < len(rows) && !adeSessionRowSelectable(rows[idx]) {
		if dir >= 0 {
			idx++
		} else {
			idx--
		}
	}
	if idx >= 0 && idx < len(rows) && adeSessionRowSelectable(rows[idx]) {
		ss.selected = idx
	}
}

func (a *App) adeSessionHistorySource(row adeSessionRow) (sourceRoot, wsKey, sessDir, cpDir, histDir string) {
	sourceRoot = strings.TrimSpace(row.SourceRoot)
	if sourceRoot == "" {
		sourceRoot = a.activeACPEffectiveRoot()
	}
	wsKey, sessDir, cpDir = a.agentHistoryPathsForRoot(sourceRoot)
	_, histDir = a.acpHistoryPathsForRoot(sourceRoot)
	if strings.TrimSpace(row.WorkspaceKey) != "" {
		wsKey = row.WorkspaceKey
	}
	return sourceRoot, wsKey, sessDir, cpDir, histDir
}

func (a *App) adeWorktreeMetaForRoot(sourceRoot string) (branch, baseRef string) {
	if a.adeMux == nil || strings.TrimSpace(sourceRoot) == "" {
		return "", ""
	}
	for _, l := range a.adeMux.lanes {
		if l != nil && l.Isolation == adeLaneWorktree && adeSameWorktreePath(l.WorkRoot, sourceRoot) {
			return l.Branch, l.BaseRef
		}
	}
	return "", ""
}

func (a *App) adeEnsureActiveLaneMatchesRoot(sourceRoot string) {
	if strings.TrimSpace(sourceRoot) == "" {
		return
	}
	if adeSameWorktreePath(a.activeACPEffectiveRoot(), sourceRoot) {
		return
	}
	if a.adeMux != nil {
		for _, l := range a.adeMux.lanes {
			if l != nil && adeSameWorktreePath(l.effectiveRoot(a.root), sourceRoot) {
				a.switchADELane(l.ID)
				return
			}
		}
	}
}

func (a *App) adeSessionsActivateRow(row adeSessionRow) {
	switch row.Kind {
	case adeSessionRowLane:
		a.switchADELane(row.LaneID)
		a.focus = "acpInput"
	case adeSessionRowNativeHistory:
		if row.NativeSum != nil {
			a.adeEnsureActiveLaneMatchesRoot(row.SourceRoot)
			a.resumeNativeAgentSessionByID(row.NativeSum.SessionID)
			a.focus = "acpInput"
		}
	case adeSessionRowACPHistory:
		if row.ACPRec != nil {
			a.adeEnsureActiveLaneMatchesRoot(row.SourceRoot)
			a.resumeACPSessionFromHistory(*row.ACPRec)
			a.focus = "acpInput"
		}
	}
}

func (a *App) adeSessionsOpenInNewLane(row adeSessionRow) {
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder before opening a new agent lane")
		a.promptTrustFolder(a.root, true)
		return
	}
	sourceRoot, _, _, _, _ := a.adeSessionHistorySource(row)
	iso := adeLaneShared
	workRoot, branch, baseRef := "", "", ""
	if sourceRoot != "" && !adeSameWorktreePath(sourceRoot, a.root) {
		iso = adeLaneWorktree
		workRoot = sourceRoot
		branch, baseRef = a.adeWorktreeMetaForRoot(sourceRoot)
	}
	switch row.Kind {
	case adeSessionRowNativeHistory:
		if row.NativeSum == nil {
			return
		}
		sum := *row.NativeSum
		title := fitLabel(strings.TrimSpace(sum.Title), 20)
		lane, err := a.createADELane(title, config.NativeAgentID, iso, workRoot, branch, baseRef)
		if err != nil {
			a.notify(err.Error())
			return
		}
		if iso == adeLaneWorktree && lane.Review != nil && lane.Review.Session != nil {
			lane.Review.Session.ID = workRoot
		}
		a.resumeNativeAgentSessionByID(sum.SessionID)
		a.focus = "acpInput"
		a.notify("Opened session in " + a.laneDisplayName(lane))
	case adeSessionRowACPHistory:
		if row.ACPRec == nil {
			return
		}
		rec := *row.ACPRec
		title := fitLabel(strings.TrimSpace(rec.Title), 20)
		lane, err := a.createADELane(title, rec.AgentID, iso, workRoot, branch, baseRef)
		if err != nil {
			a.notify(err.Error())
			return
		}
		if iso == adeLaneWorktree && lane.Review != nil && lane.Review.Session != nil {
			lane.Review.Session.ID = workRoot
		}
		a.resumeACPSessionFromHistory(rec)
		a.focus = "acpInput"
		a.notify("Opened session in " + a.laneDisplayName(lane))
	}
}

func (a *App) adeSessionsForkSelected() {
	row, ok := a.adeSessionsSelectedRow()
	if !ok {
		return
	}
	if row.Kind != adeSessionRowNativeHistory || row.NativeSum == nil {
		if row.Kind == adeSessionRowACPHistory {
			a.notify("Fork is currently supported for SunBook Native sessions")
		}
		return
	}
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	sum := *row.NativeSum
	sourceRoot, wsKey, sessDir, _, _ := a.adeSessionHistorySource(row)
	st, err := harness.OpenSessionStore(sessDir, wsKey, sum.SessionID)
	if err != nil {
		a.notify("Fork failed: " + err.Error())
		return
	}
	forked, err := st.Fork(sessDir, wsKey, "")
	if err != nil {
		a.notify("Fork failed: " + err.Error())
		return
	}
	_ = harness.RenameSession(sessDir, wsKey, forked.SessionID(), sum.Title+" (fork)")
	a.adeEnsureActiveLaneMatchesRoot(sourceRoot)
	a.refreshADESessionsAsync(true)
	a.resumeNativeAgentSessionByID(forked.SessionID())
	a.focus = "acpInput"
	a.notify("Forked session into " + shortID(forked.SessionID()))
}

func (a *App) adeSessionsRenameSelected() {
	row, ok := a.adeSessionsSelectedRow()
	if !ok {
		return
	}
	switch row.Kind {
	case adeSessionRowLane:
		lane := a.findADELane(row.LaneID)
		if lane == nil {
			return
		}
		a.prompt("Rename Lane", lane.Title, func(val string) {
			lane.Title = strings.TrimSpace(val)
			a.invalidate()
		})
	case adeSessionRowNativeHistory:
		if row.NativeSum == nil {
			return
		}
		sum := *row.NativeSum
		_, wsKey, sessDir, _, _ := a.adeSessionHistorySource(row)
		a.prompt("Rename Session", sum.Title, func(val string) {
			val = strings.TrimSpace(val)
			if val == "" {
				return
			}
			if err := harness.RenameSession(sessDir, wsKey, sum.SessionID, val); err != nil {
				a.notify("Rename failed: " + err.Error())
			} else {
				a.notify("Session renamed to " + val)
			}
			a.refreshADESessionsAsync(true)
		})
	case adeSessionRowACPHistory:
		if row.ACPRec == nil {
			return
		}
		rec := *row.ACPRec
		_, wsKey, _, _, histDir := a.adeSessionHistorySource(row)
		a.prompt("Rename Session", rec.Title, func(val string) {
			val = strings.TrimSpace(val)
			if val == "" {
				return
			}
			if err := acp.RenameSessionRecord(histDir, wsKey, rec.AgentID, rec.SessionID, val); err != nil {
				a.notify("Rename failed: " + err.Error())
			} else {
				a.notify("Session renamed to " + val)
			}
			a.refreshADESessionsAsync(true)
		})
	}
}

func (a *App) adeSessionsDeleteSelected() {
	row, ok := a.adeSessionsSelectedRow()
	if !ok {
		return
	}
	switch row.Kind {
	case adeSessionRowNativeHistory:
		if row.NativeSum == nil {
			return
		}
		sum := *row.NativeSum
		_, wsKey, sessDir, cpDir, _ := a.adeSessionHistorySource(row)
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
						if err := harness.DeleteSession(sessDir, wsKey, sum.SessionID, cpDir); err != nil {
							a.notify("Delete failed: " + err.Error())
						} else {
							for _, l := range a.allACPLanes() {
								if l != nil && l.ACP != nil && l.ACP.sessionID == sum.SessionID {
									a.withACPSession(l.ACP, func() {
										a.stopACPSession(true)
										a.resetLaneTranscript(l)
									})
								}
							}
							a.notify("Deleted session " + shortID(sum.SessionID))
						}
						a.refreshADESessionsAsync(true)
					},
				},
				{Label: "Cancel"},
			},
			Hint: "Enter confirms · Esc cancels",
		})
	case adeSessionRowACPHistory:
		if row.ACPRec == nil {
			return
		}
		rec := *row.ACPRec
		_, wsKey, _, _, histDir := a.adeSessionHistorySource(row)
		a.setModal(&modal{
			Title:      "Delete Saved ACP Session?",
			Subtitle:   fmt.Sprintf("%s (%s)", rec.Title, shortID(rec.SessionID)),
			Compact:    true,
			AutoHeight: true,
			Items: []item{
				{
					Label:  "Delete local record",
					Detail: "Removes SunBook's locally saved transcript snapshot",
					Action: func() {
						if err := acp.DeleteSessionRecord(histDir, wsKey, rec.AgentID, rec.SessionID); err != nil {
							a.notify("Delete failed: " + err.Error())
						} else {
							for _, l := range a.allACPLanes() {
								if l != nil && l.ACP != nil && l.ACP.sessionID == rec.SessionID {
									l.ACP.deletedSessionID = rec.SessionID
								}
							}
							a.notify("Deleted local record for " + shortID(rec.SessionID))
						}
						a.refreshADESessionsAsync(true)
					},
				},
				{Label: "Cancel"},
			},
			Hint: "Enter confirms · Esc cancels",
		})
	}
}

func (a *App) adeSessionsKey(e *tcell.EventKey, name string) {
	ss := a.adeSessionsState()
	rows := a.adeSessionRows()
	a.clampADESessionsSelection(rows)
	page := max(1, ss.sessionListR.H-1)
	switch name {
	case "up", "k":
		a.moveADESessionsSelection(-1)
	case "down", "j":
		a.moveADESessionsSelection(1)
	case "pageup":
		for i := 0; i < page; i++ {
			a.moveADESessionsSelection(-1)
		}
	case "pagedown":
		for i := 0; i < page; i++ {
			a.moveADESessionsSelection(1)
		}
	case "home":
		ss.selected = 0
		a.clampADESessionsSelection(rows)
	case "end":
		for i := len(rows) - 1; i >= 0; i-- {
			if adeSessionRowSelectable(rows[i]) {
				ss.selected = i
				break
			}
		}
	case "/", "ctrl+f":
		a.focusADESessionsFilter()
	case "enter":
		if row, ok := a.adeSessionsSelectedRow(); ok {
			a.adeSessionsActivateRow(row)
		}
	case "s":
		if row, ok := a.adeSessionsSelectedRow(); ok && row.Kind == adeSessionRowLane {
			a.toggleADELaneInSplit(row.LaneID)
		}
	case "x", "delete":
		if row, ok := a.adeSessionsSelectedRow(); ok && row.Kind == adeSessionRowLane {
			a.closeADELane(row.LaneID, false)
		}
	case "o":
		if row, ok := a.adeSessionsSelectedRow(); ok {
			a.adeSessionsOpenInNewLane(row)
		}
	case "f":
		a.adeSessionsForkSelected()
	case "f2", "r":
		a.adeSessionsRenameSelected()
	case "shift+r":
		a.refreshADESessionsAsync(true)
		a.notify("Refreshing saved agent sessions…")
	case "d":
		a.adeSessionsDeleteSelected()
	case "h":
		a.execute("agent.sessions")
	case "n", "+":
		a.execute("ade.newLane")
	case "w":
		a.execute("ade.newWorktreeLane")
	case "b":
		a.execute("ade.broadcast")
	case "escape":
		if ss.filter != "" {
			a.setADESessionsFilter("")
		} else if a.inADEMode() {
			a.focus = "acpInput"
		} else {
			a.focus = a.activeEditorPaneFocus()
		}
	default:
		_ = e
	}
}

func (a *App) adeSessionsMouse(x, y, wheel int, fresh bool) {
	ss := a.adeSessionsState()
	if fresh && ss.sessionFilterR.contains(x, y) {
		a.focus = "adeSessionsFilter"
		offset := text.Snap(ss.filter, min(ss.filterOffset, len(ss.filter)))
		ss.filterOffset = offset
		ss.filterCursor = offset + text.Offset(ss.filter[offset:], max(0, x-ss.sessionFilterR.X), a.cfg.TabSize)
		return
	}
	rows := a.adeSessionRows()
	if wheel != 0 && ss.sessionListR.contains(x, y) {
		maxTop := max(0, len(rows)-max(1, ss.sessionListR.H))
		ss.top = max(0, min(ss.top+wheel, maxTop))
		return
	}
	if fresh {
		a.focus = "adeSessions"
	}
	for _, hit := range ss.rowHits {
		if !hit.contains(x, y) {
			continue
		}
		if hit.RowIndex < 0 || hit.RowIndex >= len(rows) {
			return
		}
		row := rows[hit.RowIndex]
		if row.Hint != "" {
			a.hoverHint = row.Hint
		}
		if !fresh || !adeSessionRowSelectable(row) {
			return
		}
		ss.selected = hit.RowIndex
		a.adeSessionsActivateRow(row)
		return
	}
}
