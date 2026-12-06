package ui

import (
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

const (
	indentGuideGlyph   = "▏"
	maxBlankIndentScan = 64
	maxScopeRowScan    = 2000
)

// indentScope identifies the active indentation guide column and the vertical
// logical row range belonging to the cursor's enclosing indented block.
type indentScope struct {
	col      int
	startRow int
	endRow   int
}

func (s indentScope) activeAt(row, col int) bool {
	return s.col >= 0 && col == s.col && row >= s.startRow && row <= s.endRow
}

func (a *App) indentTabSize() int {
	if a.cfg.TabSize <= 0 {
		return 4
	}
	return a.cfg.TabSize
}

// lineIndentInfo returns the leading whitespace width (in visual columns) and
// whether the line contains only whitespace.
func lineIndentInfo(line string, tabSize int) (indent int, blank bool) {
	if tabSize <= 0 {
		tabSize = 4
	}
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			indent++
		case '\t':
			indent += tabSize - indent%tabSize
		default:
			return indent, false
		}
	}
	return indent, true
}

func startsWithClosingDelim(trimmed string) bool {
	if trimmed == "" {
		return false
	}
	switch trimmed[0] {
	case '}', ']', ')':
		return true
	}
	return false
}

func endsWithOpeningDelim(trimmed string) bool {
	if trimmed == "" {
		return false
	}
	switch trimmed[len(trimmed)-1] {
	case '{', '[', '(', ':':
		return true
	}
	return false
}

// effectiveLineIndent returns the indent guide level (in visual columns) for
// row. For blank lines inside an indented block, it infers the enclosing block
// indent from neighboring non-blank lines without dangling across top-level
// gaps.
func effectiveLineIndent(b *text.Buffer, row, tabSize int) int {
	if b == nil || row < 0 || row >= b.LineCount() {
		return 0
	}
	ownIndent, blank := lineIndentInfo(b.Line(row), tabSize)
	if !blank {
		return ownIndent
	}
	n := b.LineCount()
	upIndent, upTrim := 0, ""
	hasUp := false
	for r := row - 1; r >= max(0, row-maxBlankIndentScan); r-- {
		line := b.Line(r)
		ind, isBlank := lineIndentInfo(line, tabSize)
		if !isBlank {
			upIndent = ind
			upTrim = strings.TrimSpace(line)
			hasUp = true
			break
		}
	}
	downIndent, downTrim := 0, ""
	hasDown := false
	for r := row + 1; r < min(n, row+1+maxBlankIndentScan); r++ {
		line := b.Line(r)
		ind, isBlank := lineIndentInfo(line, tabSize)
		if !isBlank {
			downIndent = ind
			downTrim = strings.TrimSpace(line)
			hasDown = true
			break
		}
	}
	inferred := 0
	if hasUp && hasDown {
		inferred = min(upIndent, downIndent)
		if upIndent > downIndent && startsWithClosingDelim(downTrim) {
			inferred = upIndent
		} else if downIndent > upIndent && endsWithOpeningDelim(upTrim) {
			inferred = downIndent
		}
	}
	return max(ownIndent, inferred)
}

func nearestNonBlankIndent(b *text.Buffer, fromRow, dir, tabSize int) (row, indent int, ok bool) {
	n := b.LineCount()
	for steps, r := 0, fromRow+dir; steps < maxBlankIndentScan && r >= 0 && r < n; steps, r = steps+1, r+dir {
		ind, blank := lineIndentInfo(b.Line(r), tabSize)
		if !blank {
			return r, ind, true
		}
	}
	return -1, 0, false
}

// computeActiveIndentScope resolves the active indent column and row span for
// cursorRow so only the cursor's enclosing block guide is highlighted.
func computeActiveIndentScope(b *text.Buffer, cursorRow, tabSize int) indentScope {
	return computeActiveIndentScopeWith(b, cursorRow, tabSize, func(row int) int {
		return effectiveLineIndent(b, row, tabSize)
	})
}

func computeActiveIndentScopeWith(b *text.Buffer, cursorRow, tabSize int, effectiveIndent func(row int) int) indentScope {
	none := indentScope{col: -1}
	if b == nil || cursorRow < 0 || cursorRow >= b.LineCount() {
		return none
	}
	if tabSize <= 0 {
		tabSize = 4
	}
	line := b.Line(cursorRow)
	curIndent, curBlank := lineIndentInfo(line, tabSize)
	activeCol := -1
	anchorRow := cursorRow

	if !curBlank {
		if nextRow, nextInd, ok := nearestNonBlankIndent(b, cursorRow, 1, tabSize); ok && nextInd > curIndent {
			activeCol = (curIndent / tabSize) * tabSize
			anchorRow = nextRow
		} else if startsWithClosingDelim(strings.TrimSpace(line)) {
			if prevRow, prevInd, ok := nearestNonBlankIndent(b, cursorRow, -1, tabSize); ok && prevInd > curIndent {
				activeCol = (curIndent / tabSize) * tabSize
				anchorRow = prevRow
			}
		}
		if activeCol < 0 && curIndent > 0 {
			activeCol = ((curIndent - 1) / tabSize) * tabSize
			anchorRow = cursorRow
		}
	} else {
		eff := effectiveIndent(cursorRow)
		if eff > 0 {
			activeCol = ((eff - 1) / tabSize) * tabSize
			anchorRow = cursorRow
		}
	}
	if activeCol < 0 {
		return none
	}

	startRow, endRow := anchorRow, anchorRow
	n := b.LineCount()
	minScan := max(0, anchorRow-maxScopeRowScan)
	for r := anchorRow - 1; r >= minScan; r-- {
		ind, blank := lineIndentInfo(b.Line(r), tabSize)
		if !blank {
			if ind <= activeCol {
				break
			}
			startRow = r
		} else if effectiveIndent(r) > activeCol {
			startRow = r
		}
	}
	maxScan := min(n-1, anchorRow+maxScopeRowScan)
	for r := anchorRow + 1; r <= maxScan; r++ {
		ind, blank := lineIndentInfo(b.Line(r), tabSize)
		if !blank {
			if ind <= activeCol {
				break
			}
			endRow = r
		} else if effectiveIndent(r) > activeCol {
			endRow = r
		}
	}
	return indentScope{col: activeCol, startRow: startRow, endRow: endRow}
}

func (a *App) activeIndentScope(group int) indentScope {
	v := a.views[group]
	if v == nil || (a.split && group != a.active) {
		return indentScope{col: -1}
	}
	row, _ := v.Doc.Buffer.Position(v.Head())
	return a.renderCache().activeIndentScope(v.Doc.Buffer, row, a.docTabSize(v.Doc))
}

func (a *App) activeIndentScopeForPane(p *pane, isActivePane, multiEditor bool) indentScope {
	return a.activeIndentScopeForPaneWithCache(a.renderCache(), p, isActivePane, multiEditor)
}

func (a *App) activeIndentScopeForPaneWithCache(rc *renderCache, p *pane, isActivePane, multiEditor bool) indentScope {
	if p == nil || p.Kind != paneEditor {
		return indentScope{col: -1}
	}
	v := p.activeView()
	if v == nil || (multiEditor && !isActivePane) {
		return indentScope{col: -1}
	}
	row, _ := v.Doc.Buffer.Position(v.Head())
	return rc.activeIndentScope(v.Doc.Buffer, row, a.docTabSize(v.Doc))
}

func (a *App) indentGuideStyle(cellStyle tcell.Style, active bool) tcell.Style {
	if a.usesTerminalPalette() {
		if active {
			return cellStyle.Foreground(a.accent.GetForeground())
		}
		return cellStyle.Foreground(a.colors.border).Dim(true)
	}
	if active {
		return cellStyle.Foreground(mix(a.colors.muted, a.accent.GetForeground(), 45))
	}
	return cellStyle.Foreground(a.colors.border)
}

func (a *App) drawBlankIndentGuides(b *text.Buffer, row, y, rX, gutter, left, textRight, startCol int, lineStyle tcell.Style, scope indentScope) {
	a.drawBlankIndentGuidesWithCacheTab(a.renderCache(), b, row, y, rX, gutter, left, textRight, startCol, a.indentTabSize(), lineStyle, scope)
}

func (a *App) drawBlankIndentGuidesWithCache(rc *renderCache, b *text.Buffer, row, y, rX, gutter, left, textRight, startCol int, lineStyle tcell.Style, scope indentScope) {
	a.drawBlankIndentGuidesWithCacheTab(rc, b, row, y, rX, gutter, left, textRight, startCol, a.indentTabSize(), lineStyle, scope)
}

func (a *App) drawBlankIndentGuidesWithCacheTab(rc *renderCache, b *text.Buffer, row, y, rX, gutter, left, textRight, startCol, tabSize int, lineStyle tcell.Style, scope indentScope) {
	if tabSize <= 0 {
		tabSize = a.indentTabSize()
	}
	eff := rc.effectiveLineIndent(b, row, tabSize)
	if eff <= startCol {
		return
	}
	gc := 0
	if startCol > 0 {
		gc = ((startCol + tabSize - 1) / tabSize) * tabSize
	}
	useFastPut := rc != nil && !rc.disabled
	for ; gc < eff; gc += tabSize {
		screenX := rX + gutter + gc - left
		if screenX >= rX+gutter && screenX < textRight {
			st := a.indentGuideStyle(lineStyle, scope.activeAt(row, gc))
			if useFastPut {
				a.putGrapheme(screenX, y, indentGuideGlyph, st)
			} else {
				a.put(screenX, y, 1, indentGuideGlyph, st)
			}
		}
	}
}

func (a *App) lineNumberStyle(group int, isCurrent bool, lineStyle tcell.Style) tcell.Style {
	return a.lineNumberStyleForPane(group == a.active, a.split, isCurrent, lineStyle)
}

func (a *App) lineNumberStyleForPane(isActivePane, multiEditor, isCurrent bool, lineStyle tcell.Style) tcell.Style {
	font := a.fontDisplay()
	if multiEditor && !isActivePane {
		if a.usesTerminalPalette() {
			return a.base.Foreground(a.colors.disabled).Dim(true)
		}
		return styleLineNumber(a.base.Foreground(a.colors.disabled), false, font)
	}
	if isCurrent && isActivePane {
		return styleLineNumber(lineStyle.Foreground(a.accent.GetForeground()), true, font)
	}
	return styleLineNumber(a.muted, false, font)
}
