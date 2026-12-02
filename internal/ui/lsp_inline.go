package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

const minInlineDiagnosticWidth = 8

// hoverFloatState holds a cursor-anchored floating Markdown hover card.
type hoverFloatState struct {
	Doc       *editor.Document
	Version   int
	Head      int
	Markdown  string
	Top       int
	Rect      rect
	Lines     []markdownLine
	LastWidth int
	VisibleH  int
}

// signatureFloatState holds a lightweight floating parameter signature bar above the cursor.
type signatureFloatState struct {
	Doc     *editor.Document
	Version int
	Row     int
	Head    int
	Help    *lsp.SignatureHelp
	Rect    rect
}

func (a *App) inlineDiagnosticsEnabled() bool {
	return !a.inlineDiagnosticsDisabled
}

func (a *App) toggleInlineDiagnostics() {
	a.inlineDiagnosticsDisabled = !a.inlineDiagnosticsDisabled
	a.invalidate()
	if a.inlineDiagnosticsEnabled() {
		a.notify("Inline Diagnostics: on")
	} else {
		a.notify("Inline Diagnostics: off")
	}
}

// highestForRow returns the highest-severity diagnostic touching logical row.
func (c *diagnosticCache) highestForRow(row int) (lsp.Diagnostic, bool) {
	if c == nil || len(c.source) == 0 {
		return lsp.Diagnostic{}, false
	}
	var best lsp.Diagnostic
	bestSev := 0
	bestStarts := false
	found := false
	for _, d := range c.source {
		if d.Range.Start.Line > row || row > d.Range.End.Line {
			continue
		}
		if strings.TrimSpace(d.Message) == "" {
			continue
		}
		sev := normalizeSeverity(d.Severity)
		starts := d.Range.Start.Line == row
		if !found || sev < bestSev || (sev == bestSev && starts && !bestStarts) {
			best = d
			bestSev = sev
			bestStarts = starts
			found = true
		}
	}
	return best, found
}

func sanitizeInlineDiagnostic(msg string) string {
	msg = strings.ReplaceAll(msg, "\r\n", "\n")
	for _, line := range strings.Split(msg, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			return strings.Join(fields, " ")
		}
	}
	return ""
}

func (a *App) inlineDiagnosticPrefix(severity int) string {
	switch normalizeSeverity(severity) {
	case 2:
		return "▲ "
	case 3, 4:
		return "· "
	default:
		return "● "
	}
}

func (a *App) inlineDiagnosticStyle(lineStyle tcell.Style, severity int) tcell.Style {
	sevColor := a.diagnosticColor(severity)
	fg := sevColor
	if !a.usesTerminalPalette() {
		fg = mix(a.colors.muted, sevColor, 65)
	}
	return lineStyle.Foreground(fg).Italic(true)
}

// drawInlineDiagnostic renders the highest-severity diagnostic on the cursor line
// as muted/severity-colored virtual text after the line contents. It reports
// whether virtual diagnostic text was drawn so other end-of-line annotations
// (such as inline Git blame) avoid overlapping it.
func (a *App) drawInlineDiagnostic(r rect, y, gutter, lineCols, left, textRight int, lineStyle tcell.Style, diags *diagnosticCache, row int) bool {
	if !a.inlineDiagnosticsEnabled() || diags == nil {
		return false
	}
	diag, ok := diags.highestForRow(row)
	if !ok {
		return false
	}
	msg := sanitizeInlineDiagnostic(diag.Message)
	if msg == "" {
		return false
	}
	endX := r.X + gutter + lineCols - left
	if endX < r.X+gutter {
		endX = r.X + gutter
	}
	vx := endX + 2
	avail := textRight - vx
	if avail < minInlineDiagnosticWidth {
		return false
	}
	label := fitLabel(a.inlineDiagnosticPrefix(diag.Severity)+msg, avail)
	a.put(vx, y, avail, label, a.inlineDiagnosticStyle(lineStyle, diag.Severity))
	return true
}

func (a *App) clearLSPFloats() {
	a.hoverFloat = nil
	a.clearSignatureHelp()
}

func (a *App) clearSignatureHelp() {
	if a.sigCancel != nil {
		a.sigCancel()
		a.sigCancel = nil
	}
	a.sigFloat = nil
}

func (a *App) cancelLSPNavigation() {
	a.clearSignatureHelp()
	if a.wsSymbolCancel != nil {
		a.wsSymbolCancel()
		a.wsSymbolCancel = nil
	}
}

// editorCursorScreenPos returns the active editor cursor's screen coordinates.
func (a *App) editorCursorScreenPos() (int, int, bool) {
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return 0, 0, false
	}
	r := a.rects[a.active]
	if r.W <= 0 || r.H <= 0 {
		return 0, 0, false
	}
	b := v.Doc.Buffer
	gutter := a.gutter(v)
	textRight := r.X + r.W - a.editorScrollbarWidth(a.active)
	row, colByte := b.Position(v.Head())
	var cx, cy int
	found := false
	if rows := a.editorRows[a.active]; len(rows) > 0 {
		left := v.Left
		if a.cfg.WordWrap == "on" {
			left = 0
		}
		line := b.Line(row)
		for dy, dr := range rows {
			if dr.LogicalRow != row {
				continue
			}
			hasNextCont := dy+1 < len(rows) && rows[dy+1].LogicalRow == row && rows[dy+1].Continuation
			inSeg := colByte >= dr.StartByte && (colByte < dr.EndByte || (!hasNextCont && colByte <= dr.EndByte))
			if inSeg {
				seg := line[dr.StartByte:dr.EndByte]
				relCol := text.Column(seg, colByte-dr.StartByte, a.cfg.TabSize)
				cx = r.X + gutter + relCol - left
				cy = r.Y + dy
				found = true
				break
			}
		}
	}
	if !found {
		cx = r.X + gutter + text.Column(b.Line(row), colByte, a.cfg.TabSize) - v.Left
		cy = r.Y + row - v.Top
	}
	if cy < r.Y || cy >= r.Y+r.H {
		return 0, 0, false
	}
	cx = max(r.X+gutter, min(cx, max(r.X+gutter, textRight-1)))
	return cx, cy, true
}

func (a *App) hover() {
	head := a.view().Head()
	a.request("textDocument/hover", "hoverProvider", nil, func(d *editor.Document, raw json.RawMessage) {
		if a.view() == nil || a.view().Doc != d || a.view().Head() != head {
			return
		}
		h, err := lsp.ParseHover(raw)
		if err != nil {
			a.showError(err)
			return
		}
		if strings.TrimSpace(h.Markdown) == "" {
			a.notify("No hover information")
			return
		}
		a.hoverFloat = &hoverFloatState{
			Doc:      d,
			Version:  d.Buffer.Version,
			Head:     head,
			Markdown: h.Markdown,
		}
		a.invalidate()
	})
}

func trimEmptyMarkdownLines(lines []markdownLine) []markdownLine {
	start := 0
	for start < len(lines) && len(lines[start]) == 0 {
		start++
	}
	end := len(lines)
	for end > start && len(lines[end-1]) == 0 {
		end--
	}
	return lines[start:end]
}

func (a *App) drawMarkdownLine(x, y, maxW int, line markdownLine, baseStyle tcell.Style) {
	col := 0
	for _, run := range line {
		if col >= maxW {
			break
		}
		style := baseStyle
		if run.Role&mdMuted != 0 {
			style = baseStyle.Foreground(a.colors.muted)
		}
		if run.Role&mdHeading != 0 {
			style = style.Foreground(a.accent.GetForeground())
		}
		if run.Role&mdLink != 0 {
			style = style.Foreground(a.accent.GetForeground()).Underline(tcell.UnderlineStyleSolid, a.accent.GetForeground())
		}
		if run.Role&mdCode != 0 {
			style = style.Background(a.colors.inset)
		}
		if run.Role&mdBold != 0 {
			style = style.Bold(true)
		}
		if run.Role&mdItalic != 0 {
			style = style.Italic(true)
		}
		if run.Role&mdStrike != 0 {
			style = style.StrikeThrough(true)
		}
		a.put(x+col, y, maxW-col, run.Text, style)
		col += text.Width(run.Text, 4)
	}
}

func (a *App) drawHoverFloat() {
	h := a.hoverFloat
	if h == nil || a.modal != nil || a.focus != "editor" || a.view() == nil {
		return
	}
	v := a.view()
	if v.Doc != h.Doc || v.Doc.Buffer.Version != h.Version || v.Head() != h.Head {
		a.hoverFloat = nil
		return
	}
	cx, cy, ok := a.editorCursorScreenPos()
	if !ok {
		a.hoverFloat = nil
		return
	}
	w, sh := a.screen.Size()
	if w < 16 || sh < 6 {
		return
	}
	maxInnerW := max(12, min(72, w-6))
	if h.LastWidth != maxInnerW || h.Lines == nil {
		lines := trimEmptyMarkdownLines(markdownLines(h.Markdown, maxInnerW))
		if len(lines) == 0 {
			lines = []markdownLine{{{Text: strings.TrimSpace(h.Markdown)}}}
		}
		h.Lines = lines
		h.LastWidth = maxInnerW
	}
	naturalW := 0
	for _, line := range h.Lines {
		naturalW = max(naturalW, markdownLineWidth(line))
	}
	innerW := max(min(20, maxInnerW), min(maxInnerW, naturalW))
	boxW := min(w-2, innerW+4)
	innerW = max(1, boxW-4)

	maxContentH := max(1, min(14, sh-6))
	contentH := min(len(h.Lines), maxContentH)
	boxH := contentH + 2

	topBound := 1
	bottomBound := sh - 2
	if a.zen {
		topBound = 0
		bottomBound = sh - 1
	}
	spaceAbove := max(0, cy-topBound)
	spaceBelow := max(0, bottomBound-(cy+1))
	preferBelow := a.sigFloat != nil
	var y int
	switch {
	case preferBelow && spaceBelow >= boxH:
		y = cy + 1
	case !preferBelow && spaceAbove >= boxH:
		y = cy - boxH
	case spaceBelow >= boxH:
		y = cy + 1
	case spaceAbove >= boxH:
		y = cy - boxH
	case spaceAbove >= spaceBelow && spaceAbove >= 3:
		boxH = spaceAbove
		contentH = boxH - 2
		y = cy - boxH
	case spaceBelow >= 3:
		boxH = spaceBelow
		contentH = boxH - 2
		y = cy + 1
	default:
		boxH = min(boxH, max(3, bottomBound-topBound))
		contentH = max(1, boxH-2)
		y = max(topBound, min(cy+1, bottomBound-boxH))
	}
	x := max(1, min(cx, w-boxW-1))
	h.Rect = rect{X: x, Y: y, W: boxW, H: boxH}
	h.VisibleH = contentH
	h.Top = max(0, min(h.Top, max(0, len(h.Lines)-contentH)))

	// Soft shadow, card fill, and rounded border.
	if !a.usesTerminalPalette() && x+1+boxW <= w && y+1+boxH <= sh-1 {
		a.fill(rect{x + 1, y + 1, boxW, boxH}, a.base.Background(a.colors.shadow))
	}
	a.fill(h.Rect, a.chrome)
	border := a.chrome.Foreground(a.colors.border)
	a.put(x, y, boxW, "╭"+strings.Repeat("─", max(0, boxW-2))+"╮", border)
	a.put(x, y+boxH-1, boxW, "╰"+strings.Repeat("─", max(0, boxW-2))+"╯", border)
	for row := y + 1; row < y+boxH-1; row++ {
		a.put(x, row, 1, "│", border)
		a.put(x+boxW-1, row, 1, "│", border)
	}
	if boxW >= 12 {
		a.put(x+2, y, boxW-4, " Hover ", a.accent.Background(a.chrome.GetBackground()).Bold(true))
	}
	for i := 0; i < contentH && h.Top+i < len(h.Lines); i++ {
		a.drawMarkdownLine(x+2, y+1+i, innerW, h.Lines[h.Top+i], a.chrome)
	}
	if len(h.Lines) > contentH {
		footer := fmt.Sprintf(" %d–%d/%d · PgUp/PgDn · Esc ", h.Top+1, min(len(h.Lines), h.Top+contentH), len(h.Lines))
		if text.Width(footer, 4) > boxW-4 {
			footer = fmt.Sprintf(" %d/%d · Esc ", h.Top+1, len(h.Lines))
		}
		if text.Width(footer, 4) <= boxW-4 {
			a.put(x+boxW-2-text.Width(footer, 4), y+boxH-1, text.Width(footer, 4), footer, a.chrome.Foreground(a.colors.muted))
		}
	} else if boxW >= 12 {
		footer := " Esc "
		a.put(x+boxW-2-len(footer), y+boxH-1, len(footer), footer, a.chrome.Foreground(a.colors.muted))
	}
}

type hoverFloatOverlay struct{}

func (hoverFloatOverlay) Active(a *App) bool {
	return a.hoverFloat != nil && a.modal == nil && a.focus == "editor"
}

func (hoverFloatOverlay) Render(a *App) { a.drawHoverFloat() }

func (hoverFloatOverlay) HandleKey(a *App, _ *tcell.EventKey, name string) bool {
	h := a.hoverFloat
	if h == nil {
		return false
	}
	if name == "escape" {
		a.hoverFloat = nil
		return true
	}
	maxTop := max(0, len(h.Lines)-max(1, h.VisibleH))
	if maxTop > 0 {
		switch name {
		case "ctrl+up":
			h.Top = max(0, h.Top-1)
			return true
		case "ctrl+down":
			h.Top = min(maxTop, h.Top+1)
			return true
		case "pageup":
			h.Top = max(0, h.Top-max(1, h.VisibleH-1))
			return true
		case "pagedown":
			h.Top = min(maxTop, h.Top+max(1, h.VisibleH-1))
			return true
		}
	}
	// Any cursor movement, edit, or other command dismisses the hover card and runs normally.
	a.hoverFloat = nil
	return false
}

func (hoverFloatOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	h := a.hoverFloat
	if h == nil {
		return false
	}
	if h.Rect.contains(x, y) {
		if wheel != 0 && len(h.Lines) > max(1, h.VisibleH) {
			maxTop := max(0, len(h.Lines)-max(1, h.VisibleH))
			h.Top = max(0, min(maxTop, h.Top+wheel))
			return true
		}
		if fresh {
			return true
		}
		return false
	}
	if fresh {
		a.hoverFloat = nil
	}
	return false
}

// signatureHelp triggers LSP textDocument/signatureHelp manually (Alt+Shift+H).
func (a *App) signatureHelp() {
	if a.view() == nil {
		return
	}
	d := a.view().Doc
	c := a.opened[d]
	if c == nil {
		a.notify("Language server unavailable. Run sunbook --doctor or Restart Language Servers.")
		return
	}
	if !c.Supports("signatureHelpProvider") {
		a.notify("Language server does not support textDocument/signatureHelp")
		return
	}
	a.requestSignatureHelp(true, "")
}

func (a *App) requestSignatureHelp(manual bool, triggerChar string) {
	if a.focus != "editor" || a.modal != nil || a.view() == nil {
		return
	}
	d := a.view().Doc
	c := a.opened[d]
	if c == nil || !c.Supports("signatureHelpProvider") {
		return
	}
	head := a.view().Head()
	row, _ := d.Buffer.Position(head)
	version := d.Buffer.Version
	isRetrigger := a.sigFloat != nil && a.sigFloat.Doc == d
	triggerKind := 1 // Invoked
	if !manual {
		if triggerChar != "" {
			triggerKind = 2 // TriggerCharacter
		} else {
			triggerKind = 3 // ContentChange
		}
	}
	if a.sigCancel != nil {
		a.sigCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.sigCancel = cancel
	c.SignatureHelp(ctx, d.Path, lsp.At(d.Buffer, head), triggerKind, triggerChar, isRetrigger, func(help *lsp.SignatureHelp, err error) {
		a.post(func() {
			if err != nil {
				if manual {
					a.showError(err)
				}
				return
			}
			if a.view() == nil || a.view().Doc != d || d.Buffer.Version != version || a.view().Head() != head || a.modal != nil || a.focus != "editor" {
				return
			}
			if help == nil || len(help.Signatures) == 0 {
				a.sigFloat = nil
				if manual {
					a.notify("No signature help available")
				}
				return
			}
			a.sigFloat = &signatureFloatState{
				Doc:     d,
				Version: version,
				Row:     row,
				Head:    head,
				Help:    help,
			}
		})
	})
}

func (a *App) handleSignatureAfterType(typed string) {
	if a.focus != "editor" || a.modal != nil || a.view() == nil {
		return
	}
	if typed == ")" {
		a.clearSignatureHelp()
		return
	}
	d := a.view().Doc
	c := a.opened[d]
	if c == nil || !c.Supports("signatureHelpProvider") {
		return
	}
	for _, trig := range c.SignatureTriggerCharacters() {
		if typed == trig {
			a.requestSignatureHelp(false, typed)
			return
		}
	}
	if a.sigFloat != nil && a.sigFloat.Doc == d {
		row, _ := d.Buffer.Position(a.view().Head())
		a.sigFloat.Version = d.Buffer.Version
		a.sigFloat.Head = a.view().Head()
		a.sigFloat.Row = row
		a.requestSignatureHelp(false, "")
	}
}

func (a *App) drawSignatureFloat() {
	s := a.sigFloat
	if s == nil || s.Help == nil || len(s.Help.Signatures) == 0 || a.modal != nil || a.focus != "editor" || a.view() == nil {
		return
	}
	v := a.view()
	if v.Doc != s.Doc {
		a.sigFloat = nil
		return
	}
	row, _ := v.Doc.Buffer.Position(v.Head())
	if row != s.Row {
		a.sigFloat = nil
		return
	}
	cx, cy, ok := a.editorCursorScreenPos()
	if !ok {
		a.sigFloat = nil
		return
	}
	w, sh := a.screen.Size()
	if w < 16 || sh < 5 {
		return
	}
	sigIdx := s.Help.ActiveSignature
	if sigIdx < 0 || sigIdx >= len(s.Help.Signatures) {
		sigIdx = 0
	}
	sig := s.Help.Signatures[sigIdx]
	label := sanitizeInlineDiagnostic(sig.Label)
	if label == "" {
		return
	}
	// Resolve active parameter byte range inside the sanitized label.
	paramLo, paramHi := -1, -1
	if pIdx := s.Help.ActiveParamIndex(); pIdx >= 0 && pIdx < len(sig.Parameters) {
		p := sig.Parameters[pIdx]
		if label == sig.Label && p.LabelStart >= 0 && p.LabelEnd <= len(label) && p.LabelStart < p.LabelEnd {
			paramLo, paramHi = p.LabelStart, p.LabelEnd
		} else if p.Label != "" {
			if idx := strings.Index(label, p.Label); idx >= 0 {
				paramLo, paramHi = idx, idx+len(p.Label)
			}
		}
	}

	prefix := ""
	if len(s.Help.Signatures) > 1 {
		prefix = fmt.Sprintf("%d/%d ", sigIdx+1, len(s.Help.Signatures))
	}
	maxBarW := max(12, min(w-2, 88))
	prefixW := text.Width(prefix, 4)
	labelW := text.Width(label, 4)
	// Bar layout: "▎ " + prefix + label + " "
	barW := min(maxBarW, 2+prefixW+labelW+1)
	x := max(1, min(cx, w-barW-1))
	topBound := 1
	maxY := sh - 3
	if a.zen {
		topBound = 0
		maxY = sh - 2
	}
	y := cy - 1
	if y < topBound {
		y = min(maxY, cy+1)
	}
	s.Rect = rect{X: x, Y: y, W: barW, H: 1}

	barStyle := a.chrome.Background(a.colors.raised)
	a.fill(s.Rect, barStyle)
	a.put(x, y, 1, "▎", barStyle.Foreground(a.accent.GetForeground()).Bold(true))
	curX := x + 2
	limitX := x + barW - 1
	if prefix != "" && curX < limitX {
		a.put(curX, y, limitX-curX, prefix, barStyle.Foreground(a.colors.muted))
		curX += prefixW
	}
	avail := limitX - curX
	if avail <= 0 {
		return
	}
	// If the full label fits, render before / highlighted active parameter / after cleanly.
	if labelW <= avail && paramLo >= 0 && paramHi > paramLo {
		before := label[:paramLo]
		active := label[paramLo:paramHi]
		after := label[paramHi:]
		if before != "" {
			a.put(curX, y, limitX-curX, before, barStyle)
			curX += text.Width(before, 4)
		}
		activeStyle := barStyle.Foreground(a.accent.GetForeground()).Bold(true).Underline(true)
		a.put(curX, y, limitX-curX, active, activeStyle)
		curX += text.Width(active, 4)
		if after != "" && curX < limitX {
			a.put(curX, y, limitX-curX, after, barStyle)
		}
		return
	}
	// Otherwise fit into avail while keeping active parameter highlighted if still within visible prefix.
	fitted := fitLabel(label, avail)
	if paramLo >= 0 && paramHi <= len(fitted) && !strings.HasSuffix(fitted, "…") {
		a.put(curX, y, limitX-curX, fitted[:paramLo], barStyle)
		curX += text.Width(fitted[:paramLo], 4)
		activeStyle := barStyle.Foreground(a.accent.GetForeground()).Bold(true).Underline(true)
		a.put(curX, y, limitX-curX, fitted[paramLo:paramHi], activeStyle)
		curX += text.Width(fitted[paramLo:paramHi], 4)
		if curX < limitX {
			a.put(curX, y, limitX-curX, fitted[paramHi:], barStyle)
		}
		return
	}
	a.put(curX, y, avail, fitted, barStyle)
}

type signatureFloatOverlay struct{}

func (signatureFloatOverlay) Active(a *App) bool {
	return a.sigFloat != nil && a.modal == nil && a.focus == "editor"
}

func (signatureFloatOverlay) Render(a *App) { a.drawSignatureFloat() }

func (signatureFloatOverlay) HandleKey(a *App, _ *tcell.EventKey, name string) bool {
	s := a.sigFloat
	if s == nil {
		return false
	}
	switch name {
	case "escape":
		a.clearSignatureHelp()
		return true
	case "ctrl+up":
		if s.Help != nil && len(s.Help.Signatures) > 1 {
			n := len(s.Help.Signatures)
			s.Help.ActiveSignature = (s.Help.ActiveSignature - 1 + n) % n
			return true
		}
	case "ctrl+down":
		if s.Help != nil && len(s.Help.Signatures) > 1 {
			n := len(s.Help.Signatures)
			s.Help.ActiveSignature = (s.Help.ActiveSignature + 1) % n
			return true
		}
	case "up", "down", "left", "right", "home", "end", "pageup", "pagedown", "enter":
		a.clearSignatureHelp()
	}
	return false
}

func (signatureFloatOverlay) HandleMouse(a *App, x, y int, fresh bool, _ int) bool {
	s := a.sigFloat
	if s == nil {
		return false
	}
	if fresh && s.Rect.contains(x, y) {
		if s.Help != nil && len(s.Help.Signatures) > 1 {
			s.Help.ActiveSignature = (s.Help.ActiveSignature + 1) % len(s.Help.Signatures)
		}
		return true
	}
	if fresh {
		a.clearSignatureHelp()
	}
	return false
}
