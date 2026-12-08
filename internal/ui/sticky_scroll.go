package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

const stickyScrollMinBodyHeight = 8

type stickyRenderedRow struct {
	Y          int
	LogicalRow int
	EndLine    int
}

func (a *App) stickyScopesAtRow(d *editor.Document, row int) []syntax.StickyScope {
	if d == nil || row < 0 {
		return nil
	}
	st := a.syntaxDocs[d]
	if st == nil {
		return nil
	}
	if st.doc != nil {
		scopes := st.doc.StickyScopesAtRow(row)
		st.lastStickyScopes = scopes
		return scopes
	}
	if a.highlightRunning[d] && len(st.lastStickyScopes) > 0 {
		var filtered []syntax.StickyScope
		for _, sc := range st.lastStickyScopes {
			if sc.StartLine <= row && row <= sc.EndLine {
				filtered = append(filtered, sc)
			}
		}
		return filtered
	}
	return nil
}

// computeStickyScopes resolves the sticky header stack for an editor viewport
// using monotonic fixed-point convergence over rows[k], preventing oscillation
// at scope boundaries and respecting folds and max-line budgets.
func (a *App) computeStickyScopes(v *editor.View, bodyH int, rows []editor.DisplayRow) []syntax.StickyScope {
	if !a.cfg.StickyScrollEnabled() || v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return nil
	}
	if bodyH < stickyScrollMinBodyHeight || len(rows) == 0 {
		return nil
	}
	maxLines := min(a.cfg.EffectiveStickyScrollMaxLines(), bodyH/4)
	if maxLines <= 0 {
		return nil
	}
	st := a.syntaxDocs[v.Doc]
	if st == nil || (st.doc == nil && (!a.highlightRunning[v.Doc] || len(st.lastStickyScopes) == 0)) {
		return nil
	}

	b := v.Doc.Buffer
	lineCount := b.LineCount()
	candidatesAt := func(dr editor.DisplayRow) []syntax.StickyScope {
		anchorRow := dr.LogicalRow
		raw := a.stickyScopesAtRow(v.Doc, anchorRow)
		if len(raw) == 0 {
			return nil
		}
		var out []syntax.StickyScope
		for _, sc := range raw {
			if sc.StartLine < 0 || sc.StartLine >= lineCount {
				continue
			}
			// Stick once the header's first display row has scrolled above this slot
			// (either strictly prior logical line, or a soft-wrapped continuation of the header line).
			headerAbove := sc.StartLine < anchorRow || (sc.StartLine == anchorRow && dr.Continuation)
			if !headerAbove || sc.EndLine < anchorRow {
				continue
			}
			if v.Folds.IsHidden(sc.StartLine) {
				continue
			}
			out = append(out, sc)
			if len(out) >= maxLines {
				break
			}
		}
		return out
	}

	var best []syntax.StickyScope
	for k := 0; k <= maxLines && k < len(rows); k++ {
		cand := candidatesAt(rows[k])
		if len(cand) == k {
			return cand
		}
		if len(cand) < k {
			return best
		}
		best = cand[:k]
	}
	return best
}

// shiftStickyScopesByEdits shifts cached sticky scope line numbers by newline
// deltas from b.LastEdits/LastRemoved so typing Enter/Backspace never causes
// transient 1-line jumps while incremental Tree-sitter reparsing is in flight.
func shiftStickyScopesByEdits(scopes []syntax.StickyScope, b *text.Buffer) []syntax.StickyScope {
	if len(scopes) == 0 || b == nil || len(b.LastEdits) == 0 || len(b.LastRemoved) != len(b.LastEdits) {
		return scopes
	}
	hasLineDelta := false
	for i, e := range b.LastEdits {
		if strings.Count(e.Text, "\n") != strings.Count(b.LastRemoved[i], "\n") {
			hasLineDelta = true
			break
		}
	}
	if !hasLineDelta {
		return scopes
	}
	out := append([]syntax.StickyScope(nil), scopes...)
	byteDelta := 0
	for i, e := range b.LastEdits {
		lineDelta := strings.Count(e.Text, "\n") - strings.Count(b.LastRemoved[i], "\n")
		if lineDelta != 0 {
			startByte := max(0, min(e.Start+byteDelta, b.Len()))
			editRow, editCol := b.Position(startByte)
			for j := range out {
				if out[j].StartLine > editRow || (editCol == 0 && lineDelta > 0 && out[j].StartLine == editRow) {
					out[j].StartLine += lineDelta
				}
				if out[j].EndLine >= editRow {
					out[j].EndLine += lineDelta
				}
			}
		}
		byteDelta += len(e.Text) - (e.End - e.Start)
	}
	kept := out[:0]
	maxLine := max(0, b.LineCount()-1)
	for _, sc := range out {
		if sc.StartLine < 0 {
			sc.StartLine = 0
		}
		if sc.EndLine > maxLine {
			sc.EndLine = maxLine
		}
		if sc.EndLine > sc.StartLine {
			kept = append(kept, sc)
		}
	}
	return kept
}

func (a *App) stickyLineSpans(d *editor.Document, row int) []tokenSpan {
	if d == nil || d.Buffer == nil || row < 0 || row >= d.Buffer.LineCount() {
		return nil
	}
	b := d.Buffer
	lineStart := b.LineStart(row)
	lineEnd := b.LineEnd(row)
	if lineEnd <= lineStart {
		return nil
	}
	// Fast path: viewport highlight cache already covers this header line.
	if hl := a.highlight[d]; hl.Version == b.Version && len(hl.Spans) > 0 && byteRangesContain(hl.coveredRanges(), lineStart, lineEnd) {
		lo := sort.Search(len(hl.Spans), func(i int) bool { return hl.Spans[i].End > lineStart })
		hi := lo
		for hi < len(hl.Spans) && hl.Spans[hi].Start < lineEnd {
			hi++
		}
		if hi > lo {
			return hl.Spans[lo:hi]
		}
		return nil
	}
	st := a.syntaxDocs[d]
	if st == nil {
		return nil
	}
	if st.stickySpanCacheVersion != b.Version || st.stickySpanCacheThemeSeq != a.themeSeq {
		st.stickySpanCache = nil
		st.stickySpanCacheVersion = b.Version
		st.stickySpanCacheThemeSeq = a.themeSeq
	}
	if st.stickySpanCache != nil {
		if cached, ok := st.stickySpanCache[row]; ok {
			return cached
		}
	}
	if st.doc == nil || a.highlightRunning[d] || st.docBuffer != b || st.docVersion != b.Version {
		return nil
	}
	raw := st.doc.HighlightRange(lineStart, lineEnd)
	styled := styleSyntaxSpansWithFont(raw, a.base, a.themeSyntax, a.fontDisplay())
	if st.stickySpanCache == nil {
		st.stickySpanCache = map[int][]tokenSpan{}
	}
	if len(st.stickySpanCache) > 64 {
		clear(st.stickySpanCache)
	}
	st.stickySpanCache[row] = styled
	return styled
}

func (a *App) drawStickyScroll(p *pane, v *editor.View, r rect, gutter, tabSize, left, textRight int, scopes []syntax.StickyScope) {
	if p == nil {
		return
	}
	p.StickyLines = p.StickyLines[:0]
	if len(scopes) == 0 || v == nil || v.Doc == nil || v.Doc.Buffer == nil || textRight <= r.X {
		return
	}
	b := v.Doc.Buffer
	rc := a.renderCache()
	termPalette := a.usesTerminalPalette()
	isActivePane := p.ID == a.activeEditorID
	multiEditor := len(a.editorPanes()) > 1

	baseBg := a.base.Background(mix(a.base.GetBackground(), a.colors.raised, 72))
	if termPalette {
		baseBg = a.base
	}

	for i, sc := range scopes {
		y := r.Y + i
		if y >= r.Y+r.H {
			break
		}
		row := sc.StartLine
		if row < 0 || row >= b.LineCount() {
			continue
		}
		isLast := i == len(scopes)-1
		rowBg := baseBg
		if isLast {
			rowBg = rowBg.Underline(tcell.UnderlineStyleSolid, a.colors.border)
		}
		a.fill(rect{r.X, y, textRight - r.X, 1}, rowBg)

		// Gutter line number and subtle accent/border bar.
		numStyle := a.lineNumberStyleForPane(isActivePane, multiEditor, false, rowBg)
		if termPalette {
			numStyle = rowBg.Foreground(a.colors.muted)
		}
		a.put(r.X, y, gutter-1, lineNumber(row+1, gutter-2), numStyle)
		sepGlyph := "▏"
		if a.effectiveActivityIcons() == "ascii" {
			sepGlyph = "|"
		}
		a.put(r.X+gutter-1, y, 1, sepGlyph, rowBg.Foreground(a.colors.border))

		// Syntax-highlighted line content respecting CJK wide graphemes & tabs.
		line := b.Line(row)
		lineOffset := b.LineStart(row)
		spans := a.stickyLineSpans(v.Doc, row)
		spanIdx := 0
		col := 0
		it := newGraphemeIter(rc, b, row, line, 0, len(line))
		for it.next() {
			lo, hi := it.lo, it.hi
			pos := lineOffset + lo
			str := line[lo:hi]
			gw := it.width
			tab := it.isTab
			if tab {
				gw = tabSize - col%tabSize
			}
			screenX := r.X + gutter + col - left
			style := rowBg
			for spanIdx < len(spans) && spans[spanIdx].End <= pos {
				spanIdx++
			}
			if spanIdx < len(spans) && spans[spanIdx].Start <= pos {
				style = spans[spanIdx].Style.Background(rowBg.GetBackground())
				if isLast {
					style = style.Underline(tcell.UnderlineStyleSolid, a.colors.border)
				}
			}
			if termPalette {
				style = style.Bold(true)
			}
			if tab {
				for dx := 0; dx < gw; dx++ {
					xx := screenX + dx
					if xx >= r.X+gutter && xx < textRight {
						a.put(xx, y, 1, " ", style)
					}
				}
			} else if screenX >= r.X+gutter && screenX+gw <= textRight {
				ch := str
				if !it.useRaw && it.hasCtrl {
					ch = " "
				}
				if !it.useRaw {
					a.putGrapheme(screenX, y, ch, style)
				} else {
					a.put(screenX, y, gw, ch, style)
				}
			}
			col += gw
			if screenX >= textRight {
				break
			}
		}

		p.StickyLines = append(p.StickyLines, stickyRenderedRow{
			Y:          y,
			LogicalRow: row,
			EndLine:    sc.EndLine,
		})
	}
}

func (a *App) stickyScrollMouse(p *pane, x, y int, fresh bool) bool {
	if p == nil || len(p.StickyLines) == 0 {
		return false
	}
	sbW := a.editorScrollbarWidthForPane(p)
	if x < p.BodyRect.X || x >= p.BodyRect.X+p.BodyRect.W-sbW {
		return false
	}
	for _, sr := range p.StickyLines {
		if sr.Y != y {
			continue
		}
		if a.copyMode {
			// Sticky header is chrome, not selectable document content.
			return true
		}
		a.hoverHint = fmt.Sprintf("Sticky: line %d · Click to jump", sr.LogicalRow+1)
		if !fresh {
			return true
		}
		v := p.activeView()
		if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
			return true
		}
		a.setActivePane(p)
		origin, hasOrigin := a.currentJumpLocation()
		a.completion = nil
		a.clearInlineCompletion()
		targetRow := max(0, min(sr.LogicalRow, v.Doc.Buffer.LineCount()-1))
		v.Folds.UnfoldContaining(targetRow)
		v.Set(v.Doc.Buffer.LineStart(targetRow), false)
		v.Top = targetRow
		v.TopSubRow = 0
		a.recordJumpFrom(origin, hasOrigin)
		a.onSnippetCursorMoved()
		a.reveal()
		a.invalidate()
		return true
	}
	return false
}

// stickyLineCountAt computes how many sticky lines would overlay the top of
// pane p at view v's current (Top, TopSubRow), used by reveal() to ensure the
// cursor never hides behind Sticky Scroll headers.
func (a *App) stickyLineCountAt(p *pane, v *editor.View, dispCfg editor.DisplayConfig) int {
	if !a.cfg.StickyScrollEnabled() || p == nil || v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return 0
	}
	if p.BodyRect.H < stickyScrollMinBodyHeight {
		return 0
	}
	maxLines := min(a.cfg.EffectiveStickyScrollMaxLines(), p.BodyRect.H/4)
	if maxLines <= 0 {
		return 0
	}
	probeH := min(p.BodyRect.H, maxLines+2)
	rows := editor.BuildVisibleRowsInto(nil, editor.ViewportRequest{
		Buffer:     v.Doc.Buffer,
		TopLogical: v.Top,
		TopSubRow:  v.TopSubRow,
		Height:     probeH,
		Config:     dispCfg,
	})
	return len(a.computeStickyScopes(v, p.BodyRect.H, rows))
}

func (a *App) toggleStickyScroll() {
	enabled := !a.cfg.StickyScrollEnabled()
	a.cfg.StickyScroll = config.BoolPtr(enabled)
	if !enabled {
		for _, p := range a.editorPanes() {
			p.StickyLines = nil
		}
	}
	a.invalidate()
	state := "on"
	if !enabled {
		state = "off"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveStickyScroll(a.cfg.FilePath, enabled); err != nil {
			a.notify("Sticky Scroll " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Sticky Scroll: " + state)
}

func (a *App) setStickyScrollMaxLines(lines int) {
	if lines < 1 {
		lines = 1
	}
	if lines > 8 {
		lines = 8
	}
	a.cfg.StickyScrollMaxLines = lines
	a.invalidate()
	if a.cfg.FilePath != "" {
		if err := config.SaveStickyScrollMaxLines(a.cfg.FilePath, lines); err != nil {
			a.notify(fmt.Sprintf("Sticky Scroll max lines: %d (could not save: %s)", lines, err.Error()))
			return
		}
	}
	a.notify(fmt.Sprintf("Sticky Scroll max lines: %d", lines))
}
