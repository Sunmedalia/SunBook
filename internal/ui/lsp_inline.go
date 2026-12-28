package ui

import (
	"context"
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

// highestForRow returns the highest-severity diagnostic touching logical row,
// using the live MarkSet-shifted spans so inline diagnostics move smoothly with edits.
func (c *diagnosticCache) highestForRow(row int) (lsp.Diagnostic, bool) {
	if c == nil || len(c.spans) == 0 {
		return lsp.Diagnostic{}, false
	}
	var best lsp.Diagnostic
	bestSev := 0
	bestStarts := false
	found := false
	for _, sp := range c.spans {
		if sp.first > row || row > sp.last {
			continue
		}
		if strings.TrimSpace(sp.diag.Message) == "" {
			continue
		}
		sev := sp.severity
		starts := sp.first == row
		if !found || sev < bestSev || (sev == bestSev && starts && !bestStarts) {
			best = sp.diag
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
	return styleInlineDiagnostic(lineStyle.Foreground(fg), a.fontDisplay())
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
	a.cancelLSPMethodRequests()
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
	ed := a.activeEditorPane()
	r := a.rects[a.active]
	var rows []editor.DisplayRow
	sbW := a.editorScrollbarWidth(a.active)
	if ed != nil && ed.BodyRect.W > 0 {
		r = ed.BodyRect
		rows = ed.EditorRows
		sbW = a.editorScrollbarWidthForPane(ed)
	} else {
		rows = a.editorRows[a.active]
	}
	if r.W <= 0 || r.H <= 0 {
		return 0, 0, false
	}
	b := v.Doc.Buffer
	gutter := a.gutter(v)
	textRight := r.X + r.W - sbW
	row, colByte := b.Position(v.Head())
	var cx, cy int
	found := false
	tabSize := a.docTabSize(v.Doc)
	if len(rows) > 0 {
		left := v.Left
		if a.cfg.WordWrap == "on" {
			left = 0
		}
		line := b.Line(row)
		for dy, dr := range rows {
			if dr.Kind != editor.DisplayRowBuffer || dr.LogicalRow != row {
				continue
			}
			hasNextCont := dy+1 < len(rows) && rows[dy+1].Kind == editor.DisplayRowBuffer && rows[dy+1].LogicalRow == row && rows[dy+1].Continuation
			inSeg := colByte >= dr.StartByte && (colByte < dr.EndByte || (!hasNextCont && colByte <= dr.EndByte))
			if inSeg {
				relCol := editor.VisualColForOffset(line, dr, colByte, tabSize)
				cx = r.X + gutter + relCol - left
				cy = r.Y + dy
				found = true
				break
			}
		}
	}
	if !found {
		cx = r.X + gutter + text.Column(b.Line(row), colByte, tabSize) - v.Left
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
	a.requestFanOut("textDocument/hover", "hoverProvider", nil, func(d *editor.Document, results []lspFanOutResult) {
		if a.view() == nil || a.view().Doc != d || a.view().Head() != head {
			return
		}
		var sections []string
		seen := map[string]bool{}
		var firstErr error
		succeeded := 0
		for _, res := range results {
			if res.Err != nil {
				if firstErr == nil {
					firstErr = res.Err
				}
				continue
			}
			h, err := lsp.ParseHover(res.Raw)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			succeeded++
			md := strings.TrimSpace(h.Markdown)
			if md == "" || seen[md] {
				continue
			}
			seen[md] = true
			sections = append(sections, md)
		}
		if succeeded == 0 && firstErr != nil {
			a.showError(firstErr)
			return
		}
		if len(sections) == 0 {
			a.notify("No hover information")
			return
		}
		a.hoverFloat = &hoverFloatState{
			Doc:      d,
			Version:  d.Buffer.Version,
			Head:     head,
			Markdown: strings.Join(sections, "\n\n---\n\n"),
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
	font := a.fontDisplay()
	accentFg := a.accent.GetForeground()
	for _, run := range line {
		if col >= maxW {
			break
		}
		var style tcell.Style
		if run.Style != nil {
			style = *run.Style
		} else {
			style = styleMarkdownRunWithPalette(baseStyle, run.Role, a.colors, accentFg, font, a.usesTerminalPalette())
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
	if a.zen {
		topBound = 0
	}
	bottomBound := sh - a.bottomChromeHeight()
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
	if len(a.docLSPBindings(d)) == 0 {
		a.notify("Language server unavailable. Run sunbook --doctor or Restart Language Servers.")
		return
	}
	if len(a.capableLSPBindings(d, "signatureHelpProvider")) == 0 {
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
	bindings := a.capableLSPBindings(d, "signatureHelpProvider")
	if len(bindings) == 0 {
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
	pos := lsp.At(d.Buffer, head)
	type sigResp struct {
		help *lsp.SignatureHelp
		err  error
	}
	reqCtx, reqCancel := context.WithCancel(ctx)
	collector := newFanOutCollector(len(bindings), multiLSPFanOutGrace, reqCancel, func(resps []sigResp, arrived []bool, _ bool) {
		a.post(func() {
			if ctx.Err() != nil {
				return
			}
			if a.view() == nil || a.view().Doc != d || d.Buffer.Version != version || a.view().Head() != head || a.modal != nil || a.focus != "editor" {
				return
			}
			var best *lsp.SignatureHelp
			var firstErr error
			succeeded := 0
			for i, r := range resps {
				if !arrived[i] {
					continue
				}
				if r.err != nil {
					if firstErr == nil {
						firstErr = r.err
					}
					continue
				}
				succeeded++
				if best == nil && r.help != nil && len(r.help.Signatures) > 0 {
					best = r.help
				}
			}
			if succeeded == 0 && firstErr != nil {
				if manual {
					a.showError(firstErr)
				}
				return
			}
			if best == nil {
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
				Help:    best,
			}
		})
	})
	for i, b := range bindings {
		i, b := i, b
		b.Client.SignatureHelp(reqCtx, d.Path, pos, triggerKind, triggerChar, isRetrigger, func(help *lsp.SignatureHelp, err error) {
			collector.Record(i, sigResp{help: help, err: err}, err == nil && help != nil && len(help.Signatures) > 0)
		})
	}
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
	bindings := a.capableLSPBindings(d, "signatureHelpProvider")
	if len(bindings) == 0 {
		return
	}
	for _, trig := range allSignatureTriggerChars(bindings) {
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
	if a.zen {
		topBound = 0
	}
	maxY := sh - a.bottomChromeHeight() - 1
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
