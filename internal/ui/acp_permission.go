package ui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
	"sunbook/internal/review"
	"sunbook/internal/text"
)

// acpPermissionOverlay is a high-priority overlay Layer displaying queued
// ACP session/request_permission prompts without clobbering any active a.modal.
type acpPermissionOverlay struct{}

// acpLanePendingPermCount returns the pending permission count for a specific lane's acpState.
func acpLanePendingPermCount(st *acpState) int {
	if st == nil || st.permQueue == nil {
		return 0
	}
	return st.permQueue.Len()
}

type adePermEntry struct {
	Lane    *adeLane
	ACP     *acpState
	Pending *acp.PendingPermission
}

// frontACPPermission returns the globally oldest pending permission across all lanes,
// honoring adeMux.permOrder (FIFO across lanes) with a timestamp fallback for direct
// permQueue enqueues and a fast path when adeMux is nil.
func (a *App) frontACPPermission() (adePermEntry, bool) {
	if a.adeMux != nil {
		m := a.adeMux
		// 1. Honor global cross-lane FIFO order, pruning stale resolved entries.
		for len(m.permOrder) > 0 {
			ref := m.permOrder[0]
			lane := m.findLane(ref.LaneID)
			if lane != nil && lane.ACP != nil && lane.ACP.permQueue != nil {
				if front := lane.ACP.permQueue.Front(); front != nil && (ref.permID == 0 || front.ID == ref.permID) {
					return adePermEntry{Lane: lane, ACP: lane.ACP, Pending: front}, true
				}
			}
			m.permOrder = m.permOrder[1:]
		}
		// 2. Fallback scan across all lanes by earliest ReceivedAt (handles direct permQueue.Enqueue).
		var best adePermEntry
		found := false
		for _, lane := range m.lanes {
			if lane == nil || lane.ACP == nil || lane.ACP.permQueue == nil {
				continue
			}
			front := lane.ACP.permQueue.Front()
			if front == nil {
				continue
			}
			if !found || front.ReceivedAt.Before(best.Pending.ReceivedAt) {
				best = adePermEntry{Lane: lane, ACP: lane.ACP, Pending: front}
				found = true
			}
		}
		return best, found
	}
	if a.acp == nil || a.acp.permQueue == nil {
		return adePermEntry{}, false
	}
	front := a.acp.permQueue.Front()
	if front == nil {
		return adePermEntry{}, false
	}
	return adePermEntry{ACP: a.acp, Pending: front}, true
}

func (a *App) minimizeAllACPPermissions() {
	for _, l := range a.allACPLanes() {
		if l.ACP != nil && acpLanePendingPermCount(l.ACP) > 0 {
			l.ACP.permMinimized = true
		}
	}
	if a.acp != nil {
		a.acp.permMinimized = true
	}
}

func (acpPermissionOverlay) Active(a *App) bool {
	entry, ok := a.frontACPPermission()
	return ok && entry.ACP != nil && !entry.ACP.permMinimized
}

func (acpPermissionOverlay) Render(a *App) {
	a.drawACPPermissionOverlay()
}

func (acpPermissionOverlay) HandleKey(a *App, _ *tcell.EventKey, name string) bool {
	return a.acpPermissionKey(name)
}

func (acpPermissionOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	return a.acpPermissionMouse(x, y, fresh, wheel)
}

func (a *App) openACPPermissionOverlay() {
	entry, ok := a.frontACPPermission()
	if !ok {
		a.notify("No pending ACP permission requests")
		return
	}
	for _, l := range a.allACPLanes() {
		if l.ACP != nil {
			l.ACP.permMinimized = false
		}
	}
	if a.acp != nil {
		a.acp.permMinimized = false
	}
	entry.ACP.permSelected = 0
	entry.ACP.permBodyTop = 0
	a.invalidate()
}

func (a *App) resolveCurrentACPPermission(opt acp.PermissionOption) {
	entry, ok := a.frontACPPermission()
	if !ok || entry.ACP == nil || entry.Pending == nil {
		return
	}
	st := entry.ACP
	front := entry.Pending
	a.removeADEPermissionOrder(st, front.ID)
	root := a.root
	if entry.Lane != nil {
		root = entry.Lane.effectiveRoot(a.root)
	}
	a.withACPSession(st, func() {
		if opt.Kind == acp.PermissionAllowAlways || opt.Kind == acp.PermissionRejectAlways {
			st.approvals.Record(root, front.Params, opt)
		}
		st.permQueue.Resolve(front.ID, acp.SelectedPermissionResult(opt.OptionID))
		st.permSelected = 0
		st.permBodyTop = 0
		if st.permQueue.Len() == 0 && st.state == acp.StateWaitingPermission {
			if st.turnActive {
				st.state = acp.StatePrompting
			} else {
				st.state = acp.StateReady
			}
		}
		a.appendACPSystemBlock(fmt.Sprintf("Permission [%s]: %s", opt.Name, front.Params.ToolCall.Title))
	})
	a.invalidate()
	a.syncDaemonState(false)
}

func (a *App) acpPermissionKey(name string) bool {
	entry, ok := a.frontACPPermission()
	if !ok || entry.ACP == nil || entry.Pending == nil {
		return false
	}
	st := entry.ACP
	front := entry.Pending
	opts := front.Params.Options
	switch name {
	case "escape":
		// Minimize to status bar badge instead of immediately rejecting long-running work.
		a.minimizeAllACPPermissions()
		a.notify(fmt.Sprintf("ACP permission minimized (%d pending) · Ctrl+K P or click status bar to reopen", a.acpPendingPermissionCount()))
		a.invalidate()
		return true
	case "up", "k":
		if len(opts) > 0 {
			st.permSelected = (st.permSelected - 1 + len(opts)) % len(opts)
		}
		return true
	case "down", "j", "tab":
		if len(opts) > 0 {
			st.permSelected = (st.permSelected + 1) % len(opts)
		}
		return true
	case "pageup":
		st.permBodyTop = max(0, st.permBodyTop-6)
		return true
	case "pagedown":
		st.permBodyTop += 6
		return true
	case "enter":
		if st.permSelected >= 0 && st.permSelected < len(opts) {
			a.resolveCurrentACPPermission(opts[st.permSelected])
		}
		return true
	case "y":
		if opt, ok := findPermissionOptionByKind(opts, acp.PermissionAllowOnce, acp.PermissionAllowAlways); ok {
			a.resolveCurrentACPPermission(opt)
		}
		return true
	case "a":
		if opt, ok := findPermissionOptionByKind(opts, acp.PermissionAllowAlways); ok {
			a.resolveCurrentACPPermission(opt)
		}
		return true
	case "n":
		if opt, ok := findPermissionOptionByKind(opts, acp.PermissionRejectOnce, acp.PermissionRejectAlways); ok {
			a.resolveCurrentACPPermission(opt)
		}
		return true
	case "ctrl+c":
		a.removeADEPermissionOrder(st, front.ID)
		a.withACPSession(st, func() {
			st.permQueue.Resolve(front.ID, acp.CancelledPermissionResult())
			st.permSelected = 0
			st.permBodyTop = 0
			if st.permQueue.Len() == 0 && st.state == acp.StateWaitingPermission {
				if st.turnActive {
					st.state = acp.StatePrompting
				} else {
					st.state = acp.StateReady
				}
			}
			a.appendACPSystemBlock("Permission cancelled: " + front.Params.ToolCall.Title)
		})
		a.invalidate()
		a.syncDaemonState(false)
		return true
	default:
		if len(name) == 1 && name[0] >= '1' && name[0] <= '9' {
			idx := int(name[0] - '1')
			if idx < len(opts) {
				a.resolveCurrentACPPermission(opts[idx])
				return true
			}
		}
	}
	return true
}

func findPermissionOptionByKind(opts []acp.PermissionOption, kinds ...string) (acp.PermissionOption, bool) {
	for _, k := range kinds {
		for _, o := range opts {
			if o.Kind == k {
				return o, true
			}
		}
	}
	return acp.PermissionOption{}, false
}

func (a *App) acpPermissionMouse(x, y int, fresh bool, wheel int) bool {
	entry, ok := a.frontACPPermission()
	if !ok || entry.ACP == nil || entry.Pending == nil {
		return false
	}
	st := entry.ACP
	front := entry.Pending
	r := st.permOverlayR
	if !r.contains(x, y) {
		if fresh {
			a.minimizeAllACPPermissions()
			n := a.acpPendingPermissionCount()
			a.notify(fmt.Sprintf("Permission minimized (%d pending) · click Perm(%d), status bar, or press Ctrl+K P to reopen", n, n))
			a.invalidate()
		}
		return true
	}
	if wheel != 0 {
		st.permBodyTop = max(0, st.permBodyTop+wheel)
		return true
	}
	opts := front.Params.Options
	optStartY := r.Y + r.H - 2 - len(opts)
	if fresh && y >= optStartY && y < optStartY+len(opts) {
		idx := y - optStartY
		st.permSelected = idx
		a.resolveCurrentACPPermission(opts[idx])
	}
	return true
}

func (a *App) drawACPPermissionOverlay() {
	entry, ok := a.frontACPPermission()
	if !ok || entry.ACP == nil || entry.Pending == nil {
		return
	}
	st := entry.ACP
	front := entry.Pending
	w, h := a.screen.Size()
	boxW := max(44, min(84, w-6))
	opts := front.Params.Options
	bodyLines := formatACPPermissionBody(front.Params.ToolCall, boxW-4)
	maxBodyH := max(3, min(len(bodyLines), h-10-len(opts)))
	boxH := min(h-4, 4+maxBodyH+len(opts)+2)
	if boxH < 8 {
		boxH = min(h-2, 8)
	}
	x := max(1, (w-boxW)/2)
	y := max(1, (h-boxH)/2)
	r := rect{x, y, boxW, boxH}
	st.permOverlayR = r
	if a.acp != nil {
		a.acp.permOverlayR = r
	}

	bg := a.chrome
	borderStyle := bg.Foreground(a.colors.warning)
	a.fill(r, bg)
	// Draw crisp box border.
	a.put(r.X, r.Y, 1, "╭", borderStyle)
	a.put(r.X+r.W-1, r.Y, 1, "╮", borderStyle)
	a.put(r.X, r.Y+r.H-1, 1, "╰", borderStyle)
	a.put(r.X+r.W-1, r.Y+r.H-1, 1, "╯", borderStyle)
	for cx := r.X + 1; cx < r.X+r.W-1; cx++ {
		a.put(cx, r.Y, 1, "─", borderStyle)
		a.put(cx, r.Y+r.H-1, 1, "─", borderStyle)
	}
	for cy := r.Y + 1; cy < r.Y+r.H-1; cy++ {
		a.put(r.X, cy, 1, "│", borderStyle)
		a.put(r.X+r.W-1, cy, 1, "│", borderStyle)
	}

	// Title row with source lane badge when adeMux is active.
	queueLen := a.acpPendingPermissionCount()
	var title string
	if entry.Lane != nil && a.adeMux != nil {
		laneBadge := a.laneDisplayName(entry.Lane)
		if entry.Lane.Title == "" && front.AgentName != "" {
			laneBadge = fmt.Sprintf("Lane #%d (%s)", entry.Lane.ID, front.AgentName)
		}
		if queueLen > 1 {
			title = fmt.Sprintf(" Permission Request · %s [1/%d pending] ", laneBadge, queueLen)
		} else {
			title = fmt.Sprintf(" Permission Request · %s ", laneBadge)
		}
	} else {
		title = fmt.Sprintf(" Permission Required · %s ", front.AgentName)
		if queueLen > 1 {
			title = fmt.Sprintf(" Permission Required (1/%d) · %s ", queueLen, front.AgentName)
		}
	}
	a.put(r.X+2, r.Y, r.W-4, fitLabel(title, r.W-4), bg.Foreground(a.colors.warning).Bold(true))

	// Tool kind badge + summary title.
	kindTag := strings.ToUpper(front.Params.ToolCall.Kind)
	if kindTag == "" {
		kindTag = "TOOL"
	}
	kindColor := a.accent.GetForeground()
	if kindTag == "DELETE" || kindTag == "EXECUTE" {
		kindColor = a.colors.danger
	} else if kindTag == "EDIT" {
		kindColor = a.colors.warning
	}
	badge := " " + kindTag + " "
	badgeW := text.Width(badge, 4)
	a.put(r.X+2, r.Y+1, badgeW, badge, bg.Background(a.colors.raised).Foreground(kindColor).Bold(true))
	a.put(r.X+3+badgeW, r.Y+1, r.W-5-badgeW, fitLabel(front.Params.ToolCall.Title, r.W-5-badgeW), bg.Bold(true))

	// Scrollable detail / diff preview area (with word-level diff span highlights).
	bodyY := r.Y + 3
	bodyH := max(1, r.H-5-len(opts))
	maxTop := max(0, len(bodyLines)-bodyH)
	if st.permBodyTop > maxTop {
		st.permBodyTop = maxTop
	}
	for i := 0; i < bodyH && st.permBodyTop+i < len(bodyLines); i++ {
		bl := bodyLines[st.permBodyTop+i]
		bStyle := bg.Foreground(a.colors.muted)
		var wordStyle tcell.Style
		switch bl.kind {
		case "add":
			bStyle = bg.Background(mix(bg.GetBackground(), a.colors.success, 14)).Foreground(a.colors.success)
			wordStyle = bg.Background(mix(bg.GetBackground(), a.colors.success, 32)).Foreground(a.colors.success).Bold(true)
		case "del":
			bStyle = bg.Background(mix(bg.GetBackground(), a.colors.danger, 14)).Foreground(a.colors.danger)
			wordStyle = bg.Background(mix(bg.GetBackground(), a.colors.danger, 32)).Foreground(a.colors.danger).Bold(true)
		case "header":
			bStyle = bg.Foreground(a.base.GetForeground()).Bold(true)
		}
		a.fill(rect{r.X + 2, bodyY + i, r.W - 4, 1}, bStyle)
		if len(bl.spans) > 0 && (bl.kind == "add" || bl.kind == "del") {
			a.drawPermissionDiffLine(r.X+2, bodyY+i, r.W-4, bl.prefix, bl.text, bl.spans, bStyle, wordStyle)
		} else {
			a.put(r.X+2, bodyY+i, r.W-4, fitLabel(bl.prefix+bl.text, r.W-4), bStyle)
		}
	}

	// Options list.
	optY := r.Y + r.H - 2 - len(opts)
	for i, opt := range opts {
		rowStyle := bg
		prefix := fmt.Sprintf(" %d. ", i+1)
		if i == st.permSelected {
			rowStyle = bg.Background(a.colors.selection).Foreground(a.accent.GetForeground()).Bold(true)
			prefix = fmt.Sprintf("▸%d. ", i+1)
		}
		a.fill(rect{r.X + 2, optY + i, r.W - 4, 1}, rowStyle)
		line := prefix + opt.Name
		if opt.Kind != "" {
			line += "  [" + opt.Kind + "]"
		}
		a.put(r.X+2, optY+i, r.W-4, fitLabel(line, r.W-4), rowStyle)
	}

	// Footer hint.
	hint := "y Allow · a Always (session) · n Reject · 1-9 Choose · Esc Minimize"
	a.put(r.X+2, r.Y+r.H-1, r.W-4, fitLabel(" "+hint+" ", r.W-4), bg.Foreground(a.colors.muted))
}

type permBodyLine struct {
	kind   string // "" | "header" | "add" | "del"
	prefix string
	text   string
	spans  []review.ByteSpan
}

func (a *App) drawPermissionDiffLine(x, y, width int, prefix, content string, spans []review.ByteSpan, baseSt, hiSt tcell.Style) {
	if width <= 0 {
		return
	}
	cx := x
	maxX := x + width
	if prefix != "" {
		pw := text.Width(prefix, 4)
		a.put(cx, y, min(pw, maxX-cx), prefix, baseSt)
		cx += pw
	}
	cur := 0
	for _, sp := range spans {
		if cx >= maxX {
			break
		}
		s := max(cur, min(sp.Start, len(content)))
		e := max(s, min(sp.End, len(content)))
		if s > cur {
			seg := content[cur:s]
			sw := text.Width(seg, 4)
			a.put(cx, y, min(sw, maxX-cx), fitLabel(seg, maxX-cx), baseSt)
			cx += sw
		}
		if e > s && cx < maxX {
			seg := content[s:e]
			sw := text.Width(seg, 4)
			a.put(cx, y, min(sw, maxX-cx), fitLabel(seg, maxX-cx), hiSt)
			cx += sw
		}
		cur = e
	}
	if cur < len(content) && cx < maxX {
		seg := content[cur:]
		a.put(cx, y, maxX-cx, fitLabel(seg, maxX-cx), baseSt)
	}
}

func formatACPPermissionBody(tc acp.ToolCallSummary, maxWidth int) []permBodyLine {
	var out []permBodyLine
	for _, loc := range tc.Locations {
		if loc.Path == "" {
			continue
		}
		if loc.Line != nil && *loc.Line > 0 {
			out = append(out, permBodyLine{kind: "header", text: fmt.Sprintf("File: %s:%d", loc.Path, *loc.Line)})
		} else {
			out = append(out, permBodyLine{kind: "header", text: "File: " + loc.Path})
		}
	}
	if len(tc.RawInput) > 0 {
		var obj map[string]any
		if json.Unmarshal(tc.RawInput, &obj) == nil {
			if cmd, ok := obj["command"].(string); ok && cmd != "" {
				out = append(out, permBodyLine{kind: "header", text: "$ " + cmd})
			}
			if cwd, ok := obj["cwd"].(string); ok && cwd != "" {
				out = append(out, permBodyLine{text: "cwd: " + cwd})
			}
			if p, ok := obj["path"].(string); ok && p != "" && len(tc.Locations) == 0 {
				out = append(out, permBodyLine{kind: "header", text: "File: " + p})
			}
		}
	}
	for _, item := range tc.Content {
		if item.Type == "diff" {
			oldText := ""
			if item.OldText != nil {
				oldText = *item.OldText
			}
			res := review.ComputeDiff(oldText, item.NewText, 1)
			out = append(out, permBodyLine{kind: "header", text: fmt.Sprintf("Diff %s (+%d -%d):", item.Path, res.Added, res.Removed)})
			shown := 0
			for _, h := range res.Hunks {
				for _, r := range h.Rows {
					if r.Removed && shown < 12 {
						out = append(out, permBodyLine{kind: "del", prefix: "- ", text: r.OldLine, spans: r.OldSpans})
						shown++
					}
					if r.Added && shown < 12 {
						out = append(out, permBodyLine{kind: "add", prefix: "+ ", text: r.NewLine, spans: r.NewSpans})
						shown++
					}
				}
			}
		}
	}
	if len(out) == 0 {
		out = append(out, permBodyLine{text: "Allow this agent tool action?"})
	}
	_ = maxWidth
	return out
}
