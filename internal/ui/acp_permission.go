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

func (acpPermissionOverlay) Active(a *App) bool {
	return a.acp != nil && a.acp.permQueue != nil && a.acp.permQueue.Len() > 0 && !a.acp.permMinimized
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
	if a.acp == nil || a.acp.permQueue == nil || a.acp.permQueue.Len() == 0 {
		a.notify("No pending ACP permission requests")
		return
	}
	a.acp.permMinimized = false
	a.acp.permSelected = 0
	a.acp.permBodyTop = 0
	a.invalidate()
}

func (a *App) resolveCurrentACPPermission(opt acp.PermissionOption) {
	if a.acp == nil || a.acp.permQueue == nil {
		return
	}
	front := a.acp.permQueue.Front()
	if front == nil {
		return
	}
	if opt.Kind == acp.PermissionAllowAlways || opt.Kind == acp.PermissionRejectAlways {
		a.acp.approvals.Record(a.root, front.Params, opt)
	}
	a.acp.permQueue.Resolve(front.ID, acp.SelectedPermissionResult(opt.OptionID))
	a.acp.permSelected = 0
	a.acp.permBodyTop = 0
	a.appendACPSystemBlock(fmt.Sprintf("Permission [%s]: %s", opt.Name, front.Params.ToolCall.Title))
	a.invalidate()
	a.syncDaemonState(false)
}

func (a *App) acpPermissionKey(name string) bool {
	if a.acp == nil || a.acp.permQueue == nil {
		return false
	}
	front := a.acp.permQueue.Front()
	if front == nil {
		return false
	}
	opts := front.Params.Options
	switch name {
	case "escape":
		// Minimize to status bar badge instead of immediately rejecting long-running work.
		a.acp.permMinimized = true
		a.notify(fmt.Sprintf("ACP permission minimized (%d pending) · Ctrl+K P or click status bar to reopen", a.acp.permQueue.Len()))
		a.invalidate()
		return true
	case "up", "k":
		if len(opts) > 0 {
			a.acp.permSelected = (a.acp.permSelected - 1 + len(opts)) % len(opts)
		}
		return true
	case "down", "j", "tab":
		if len(opts) > 0 {
			a.acp.permSelected = (a.acp.permSelected + 1) % len(opts)
		}
		return true
	case "pageup":
		a.acp.permBodyTop = max(0, a.acp.permBodyTop-6)
		return true
	case "pagedown":
		a.acp.permBodyTop += 6
		return true
	case "enter":
		if a.acp.permSelected >= 0 && a.acp.permSelected < len(opts) {
			a.resolveCurrentACPPermission(opts[a.acp.permSelected])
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
		a.acp.permQueue.Resolve(front.ID, acp.CancelledPermissionResult())
		a.acp.permSelected = 0
		a.invalidate()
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
	if a.acp == nil || a.acp.permQueue == nil {
		return false
	}
	front := a.acp.permQueue.Front()
	if front == nil {
		return false
	}
	r := a.acp.permOverlayR
	if !r.contains(x, y) {
		if fresh {
			a.acp.permMinimized = true
			a.notify(fmt.Sprintf("Permission minimized (%d pending) · click Perm(%d), status bar, or press Ctrl+K P to reopen", a.acp.permQueue.Len(), a.acp.permQueue.Len()))
			a.invalidate()
		}
		return true
	}
	if wheel != 0 {
		a.acp.permBodyTop = max(0, a.acp.permBodyTop+wheel)
		return true
	}
	opts := front.Params.Options
	optStartY := r.Y + r.H - 2 - len(opts)
	if fresh && y >= optStartY && y < optStartY+len(opts) {
		idx := y - optStartY
		a.acp.permSelected = idx
		a.resolveCurrentACPPermission(opts[idx])
	}
	return true
}

func (a *App) drawACPPermissionOverlay() {
	front := a.acp.permQueue.Front()
	if front == nil {
		return
	}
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
	a.acp.permOverlayR = r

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

	// Title row.
	queueLen := a.acp.permQueue.Len()
	title := fmt.Sprintf(" Permission Required · %s ", front.AgentName)
	if queueLen > 1 {
		title = fmt.Sprintf(" Permission Required (1/%d) · %s ", queueLen, front.AgentName)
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
	if a.acp.permBodyTop > maxTop {
		a.acp.permBodyTop = maxTop
	}
	for i := 0; i < bodyH && a.acp.permBodyTop+i < len(bodyLines); i++ {
		bl := bodyLines[a.acp.permBodyTop+i]
		st := bg.Foreground(a.colors.muted)
		var wordStyle tcell.Style
		switch bl.kind {
		case "add":
			st = bg.Background(mix(bg.GetBackground(), a.colors.success, 14)).Foreground(a.colors.success)
			wordStyle = bg.Background(mix(bg.GetBackground(), a.colors.success, 32)).Foreground(a.colors.success).Bold(true)
		case "del":
			st = bg.Background(mix(bg.GetBackground(), a.colors.danger, 14)).Foreground(a.colors.danger)
			wordStyle = bg.Background(mix(bg.GetBackground(), a.colors.danger, 32)).Foreground(a.colors.danger).Bold(true)
		case "header":
			st = bg.Foreground(a.base.GetForeground()).Bold(true)
		}
		a.fill(rect{r.X + 2, bodyY + i, r.W - 4, 1}, st)
		if len(bl.spans) > 0 && (bl.kind == "add" || bl.kind == "del") {
			a.drawPermissionDiffLine(r.X+2, bodyY+i, r.W-4, bl.prefix, bl.text, bl.spans, st, wordStyle)
		} else {
			a.put(r.X+2, bodyY+i, r.W-4, fitLabel(bl.prefix+bl.text, r.W-4), st)
		}
	}

	// Options list.
	optY := r.Y + r.H - 2 - len(opts)
	for i, opt := range opts {
		rowStyle := bg
		prefix := fmt.Sprintf(" %d. ", i+1)
		if i == a.acp.permSelected {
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
