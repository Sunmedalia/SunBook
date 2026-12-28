package ui

import (
	"bytes"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

const (
	maxTerminalFindMatches = 5000
	termFindRefreshDelay   = 80 * time.Millisecond
)

type termMatch struct {
	Row      int
	StartCol int
	EndCol   int
}

type terminalFind struct {
	Query         string
	Cursor        int
	Offset        int
	CaseSensitive bool
	Matches       []termMatch
	Current       int
	Rect          rect
	InputRect     rect
	CaseRect      rect
	PrevRect      rect
	NextRect      rect
	CloseRect     rect
}

type terminalFindOverlay struct{}

func (terminalFindOverlay) Active(a *App) bool {
	return a.termFind != nil && a.panelVisible && a.panel == "Terminal" && a.term != nil
}

func (terminalFindOverlay) Render(a *App) {
	a.drawTerminalFind()
}

func (terminalFindOverlay) HandleKey(a *App, e *tcell.EventKey, name string) bool {
	return a.terminalFindKey(e, name)
}

func (terminalFindOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	return a.terminalFindMouse(x, y, fresh, wheel)
}

func (a *App) openTerminalFind() {
	if a.term == nil {
		a.notify("No active terminal session")
		return
	}
	a.panelVisible, a.panel, a.focus = true, "Terminal", "terminal"
	a.terminalMenu = nil
	initial := ""
	if a.termFind != nil {
		initial = a.termFind.Query
	} else if a.terminalActive != nil && a.terminalActive.selection.Active {
		sel := extractTerminalSelection(a.terminalActive)
		if !strings.Contains(sel, "\n") && len(sel) <= 120 {
			initial = sel
		}
	}
	f := &terminalFind{
		Query:  initial,
		Cursor: len(initial),
	}
	if a.termFind != nil {
		f.CaseSensitive = a.termFind.CaseSensitive
	}
	a.termFind = f
	a.refreshTerminalFind(true)
	a.invalidate()
}

func (a *App) closeTerminalFind() {
	a.termFindDue = zeroTime
	if a.termFind != nil {
		a.termFind = nil
		a.invalidate()
	}
}

func (a *App) scheduleTerminalFindRefresh() {
	if a.termFind == nil || a.termFind.Query == "" {
		a.termFindDue = zeroTime
		return
	}
	if a.termFindDue.IsZero() {
		a.termFindDue = time.Now().Add(termFindRefreshDelay)
	}
}

func (a *App) insertTerminalFind(s string) {
	f := a.termFind
	if f == nil {
		return
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")
	if s == "" {
		return
	}
	f.Cursor = max(0, min(f.Cursor, len(f.Query)))
	f.Query = f.Query[:f.Cursor] + s + f.Query[f.Cursor:]
	f.Cursor += len(s)
	a.refreshTerminalFind(true)
}

func (a *App) refreshTerminalFind(jump bool) {
	a.termFindDue = zeroTime
	f := a.termFind
	if f == nil || a.term == nil || a.term.VT == nil {
		return
	}
	f.Matches = nil
	if f.Query == "" {
		f.Current = 0
		return
	}

	needle := f.Query
	if !f.CaseSensitive {
		needle = strings.ToLower(needle)
	}
	needleBytes := []byte(needle)
	needleASCII := isASCIIString(needle)
	sbLen := terminalScrollbackLen(a.term)
	totalRows := sbLen + a.term.VT.Height()
	lineBuf := make([]byte, 0, max(64, a.term.VT.Width()*2))

	for row := 0; row < totalRows && len(f.Matches) < maxTerminalFindMatches; row++ {
		raw := extractTerminalLineText(a.term, row, lineBuf[:0])
		lineBuf = raw
		if len(raw) == 0 {
			continue
		}
		if f.CaseSensitive {
			if bytes.Index(raw, needleBytes) < 0 {
				continue
			}
			snap := snapshotTerminalLine(a.term, row)
			for pos := 0; pos <= len(snap.Text)-len(needle) && len(f.Matches) < maxTerminalFindMatches; {
				idx := strings.Index(snap.Text[pos:], needle)
				if idx < 0 {
					break
				}
				byteStart := pos + idx
				byteEnd := byteStart + len(needle)
				startCol, endCol := byteSpanToTerminalCols(snap, byteStart, byteEnd)
				f.Matches = append(f.Matches, termMatch{Row: row, StartCol: startCol, EndCol: endCol})
				pos = byteStart + max(1, len(needle))
			}
			continue
		}

		// Zero-allocation fast path for ASCII lines with ASCII queries (the common log case).
		if needleASCII && isASCIIBytes(raw) {
			first := indexFoldASCII(raw, 0, needle)
			if first < 0 {
				continue
			}
			snap := snapshotTerminalLine(a.term, row)
			snapBytes := []byte(snap.Text)
			for pos := first; pos >= 0 && pos <= len(snapBytes)-len(needle) && len(f.Matches) < maxTerminalFindMatches; {
				byteStart := pos
				byteEnd := byteStart + len(needle)
				startCol, endCol := byteSpanToTerminalCols(snap, byteStart, byteEnd)
				f.Matches = append(f.Matches, termMatch{Row: row, StartCol: startCol, EndCol: endCol})
				pos = indexFoldASCII(snapBytes, byteStart+max(1, len(needle)), needle)
			}
			continue
		}

		// Unicode fallback: only build origin byte maps when the line actually matches.
		lowered := strings.ToLower(string(raw))
		if !strings.Contains(lowered, needle) {
			continue
		}
		snap := snapshotTerminalLine(a.term, row)
		hay, origStart, origEnd := foldTextWithOriginMap(snap.Text)
		for pos := 0; pos <= len(hay)-len(needle) && len(f.Matches) < maxTerminalFindMatches; {
			idx := strings.Index(hay[pos:], needle)
			if idx < 0 {
				break
			}
			matchStart := pos + idx
			matchEnd := matchStart + len(needle)
			byteStart, byteEnd := matchStart, matchEnd
			if matchEnd > matchStart && matchEnd <= len(origEnd) {
				byteStart = origStart[matchStart]
				byteEnd = origEnd[matchEnd-1]
			}
			startCol, endCol := byteSpanToTerminalCols(snap, byteStart, byteEnd)
			f.Matches = append(f.Matches, termMatch{Row: row, StartCol: startCol, EndCol: endCol})
			pos = matchStart + max(1, len(needle))
		}
	}

	if len(f.Matches) == 0 {
		f.Current = 0
		return
	}
	if jump {
		// Default to the latest match (closest to current prompt / viewport bottom).
		viewBottom := sbLen - a.termOffset + a.term.VT.Height() - 1
		best := len(f.Matches) - 1
		for i := len(f.Matches) - 1; i >= 0; i-- {
			if f.Matches[i].Row <= viewBottom {
				best = i
				break
			}
		}
		f.Current = best
		a.revealTerminalFindMatch()
	} else if f.Current >= len(f.Matches) {
		f.Current = len(f.Matches) - 1
	}
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isASCIIBytes(b []byte) bool {
	for _, c := range b {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func asciiLowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// indexFoldASCII finds lowerNeedle (already lowercased ASCII) inside ASCII hay
// starting at start, with zero allocations.
func indexFoldASCII(hay []byte, start int, lowerNeedle string) int {
	n := len(lowerNeedle)
	if n == 0 {
		return start
	}
	limit := len(hay) - n
	if start < 0 || start > limit {
		return -1
	}
	firstLo := lowerNeedle[0]
	firstHi := firstLo
	if firstLo >= 'a' && firstLo <= 'z' {
		firstHi = firstLo - ('a' - 'A')
	}
	for i := start; i <= limit; i++ {
		c := hay[i]
		if c != firstLo && c != firstHi {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			if asciiLowerByte(hay[i+j]) != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

// indexFoldASCIIString finds lowerNeedle (already lowercased ASCII) inside
// ASCII hay starting at start without allocating a []byte copy.
func indexFoldASCIIString(hay string, start int, lowerNeedle string) int {
	n := len(lowerNeedle)
	if n == 0 {
		return start
	}
	limit := len(hay) - n
	if start < 0 || start > limit {
		return -1
	}
	firstLo := lowerNeedle[0]
	firstHi := firstLo
	if firstLo >= 'a' && firstLo <= 'z' {
		firstHi = firstLo - ('a' - 'A')
	}
	for i := start; i <= limit; i++ {
		c := hay[i]
		if c != firstLo && c != firstHi {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			if asciiLowerByte(hay[i+j]) != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func foldTextWithOriginMap(src string) (folded string, origStart, origEnd []int) {
	var b strings.Builder
	b.Grow(len(src))
	origStart = make([]int, 0, len(src))
	origEnd = make([]int, 0, len(src))
	for i := 0; i < len(src); {
		if src[i] < utf8.RuneSelf {
			c := src[i]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			b.WriteByte(c)
			origStart = append(origStart, i)
			origEnd = append(origEnd, i+1)
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(src[i:])
		low := strings.ToLower(src[i : i+size])
		b.WriteString(low)
		for range len(low) {
			origStart = append(origStart, i)
			origEnd = append(origEnd, i+size)
		}
		i += size
	}
	return b.String(), origStart, origEnd
}

func byteSpanToTerminalCols(snap terminalLineSnapshot, byteStart, byteEnd int) (int, int) {
	w := snap.Width
	if w <= 0 || len(snap.ColByte) < w+1 {
		return 0, 0
	}
	startCol := 0
	for c := 0; c < w; c++ {
		if snap.ColByte[c] <= byteStart {
			// Preserve the leading primary cell when wide characters share ColByte across continuation cells.
			if c == 0 || snap.ColByte[c] > snap.ColByte[startCol] {
				startCol = c
			}
		} else {
			break
		}
	}
	endCol := startCol
	for c := startCol; c < w; c++ {
		if snap.ColByte[c] < byteEnd {
			endCol = c
		} else {
			break
		}
	}
	return startCol, endCol
}

func (a *App) stepTerminalFind(dir int) {
	f := a.termFind
	if f == nil || len(f.Matches) == 0 {
		return
	}
	n := len(f.Matches)
	f.Current = (f.Current + dir + n) % n
	a.revealTerminalFindMatch()
}

func (a *App) revealTerminalFindMatch() {
	f := a.termFind
	if f == nil || len(f.Matches) == 0 || a.term == nil || a.term.VT == nil || a.term.AltScreen {
		return
	}
	m := f.Matches[f.Current]
	sbLen := a.term.VT.ScrollbackLen()
	r := a.panelRect
	if p := a.paneForTerminalTab(a.terminalActive); p != nil && p.BodyRect.H > 0 {
		r = p.BodyRect
	}
	h := max(1, r.H)
	targetTop := max(0, min(sbLen, m.Row-h/2))
	a.termOffset = max(0, min(sbLen, sbLen-targetTop))
	a.termScrollTop = max(0, sbLen-a.termOffset)
	if a.terminalActive != nil {
		a.terminalActive.offset = a.termOffset
	}
}

func (a *App) terminalFindHighlightAt(absRow, col int) (matched, active bool) {
	f := a.termFind
	if f == nil || len(f.Matches) == 0 {
		return false, false
	}
	// Matches are sorted by Row ascending; binary search the first match for absRow.
	lo, hi := 0, len(f.Matches)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if f.Matches[mid].Row < absRow {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	for i := lo; i < len(f.Matches) && f.Matches[i].Row == absRow; i++ {
		m := f.Matches[i]
		if col >= m.StartCol && col <= m.EndCol {
			if i == f.Current {
				return true, true
			}
			matched = true
		}
	}
	return matched, false
}

func (a *App) drawTerminalFind() {
	f := a.termFind
	if f == nil || !a.panelVisible || a.panel != "Terminal" || a.term == nil {
		return
	}
	r := a.panelRect
	if p := a.paneForTerminalTab(a.terminalActive); p != nil && p.BodyRect.W > 0 && p.BodyRect.H > 0 {
		r = p.BodyRect
	}
	if r.W < 18 || r.H < 3 {
		return
	}
	boxW := min(48, r.W-2)
	boxH := 3
	x := r.X + r.W - boxW - 1
	y := r.Y
	f.Rect = rect{x, y, boxW, boxH}

	a.fill(f.Rect, a.chrome)
	border := a.chrome.Foreground(a.colors.border)
	a.put(x, y, boxW, "╭"+strings.Repeat("─", max(0, boxW-2))+"╮", border)
	a.put(x, y+1, 1, "│", border)
	a.put(x+boxW-1, y+1, 1, "│", border)
	a.put(x, y+2, boxW, "╰"+strings.Repeat("─", max(0, boxW-2))+"╯", border)

	status := "Find"
	if f.Query != "" {
		if len(f.Matches) == 0 {
			status = "0/0"
		} else {
			status = fmt.Sprintf("%d/%d", f.Current+1, len(f.Matches))
		}
	}
	title := " Find · " + status + " "
	tw := text.Width(title, 4)
	if tw < boxW-4 {
		a.put(x+2, y, tw, title, a.chrome.Foreground(a.accent.GetForeground()))
	}

	// Right-side compact controls on row y+1: [Aa] [↑] [↓] [×]
	right := x + boxW - 2
	f.CloseRect = rect{right - 2, y + 1, 3, 1}
	a.put(f.CloseRect.X, f.CloseRect.Y, 3, " × ", a.chrome.Foreground(a.colors.muted))
	right -= 3
	f.NextRect = rect{right - 2, y + 1, 3, 1}
	a.put(f.NextRect.X, f.NextRect.Y, 3, " ↓ ", a.chrome)
	right -= 3
	f.PrevRect = rect{right - 2, y + 1, 3, 1}
	a.put(f.PrevRect.X, f.PrevRect.Y, 3, " ↑ ", a.chrome)
	right -= 3
	f.CaseRect = rect{right - 3, y + 1, 4, 1}
	caseStyle := a.chrome.Foreground(a.colors.muted)
	if f.CaseSensitive {
		caseStyle = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
	}
	a.put(f.CaseRect.X, f.CaseRect.Y, 4, " Aa ", caseStyle)
	right -= 5

	inputW := max(1, right-(x+2)+1)
	f.InputRect = rect{x + 2, y + 1, inputW, 1}
	f.Cursor = max(0, min(f.Cursor, len(f.Query)))
	curCol := text.Column(f.Query, f.Cursor, 4)
	if curCol < f.Offset {
		f.Offset = curCol
	}
	if curCol >= f.Offset+inputW {
		f.Offset = curCol - inputW + 1
	}
	focused := a.modal == nil && a.terminalMenu == nil
	inStyle := a.inputStyle(focused)
	a.fill(f.InputRect, inStyle)
	if f.Query == "" {
		a.put(f.InputRect.X, f.InputRect.Y, inputW, fitLabel("Find in terminal…", inputW), inStyle.Foreground(a.colors.muted))
	} else {
		start := text.Offset(f.Query, f.Offset, 4)
		a.put(f.InputRect.X, f.InputRect.Y, inputW, f.Query[start:], inStyle)
	}
	if focused {
		a.setCursorStyle(tcell.CursorStyleSteadyBar)
		a.screen.ShowCursor(f.InputRect.X+max(0, min(inputW-1, curCol-f.Offset)), f.InputRect.Y)
	}
}

func (a *App) terminalFindKey(e *tcell.EventKey, name string) bool {
	f := a.termFind
	if f == nil {
		return false
	}
	if a.modal != nil || a.terminalMenu != nil {
		return false
	}
	switch name {
	case "escape":
		a.closeTerminalFind()
	case "enter", "down":
		a.stepTerminalFind(1)
	case "shift+enter", "up":
		a.stepTerminalFind(-1)
	case "alt+c":
		f.CaseSensitive = !f.CaseSensitive
		a.refreshTerminalFind(true)
	case "ctrl+u":
		f.Query, f.Cursor, f.Offset = "", 0, 0
		a.refreshTerminalFind(false)
	case "ctrl+v":
		a.readClipboard()
	case "backspace":
		if f.Cursor > 0 {
			prev := text.Prev(f.Query, f.Cursor)
			f.Query = f.Query[:prev] + f.Query[f.Cursor:]
			f.Cursor = prev
			a.refreshTerminalFind(true)
		}
	case "delete":
		if f.Cursor < len(f.Query) {
			next := text.Next(f.Query, f.Cursor)
			f.Query = f.Query[:f.Cursor] + f.Query[next:]
			a.refreshTerminalFind(true)
		}
	case "left":
		f.Cursor = text.Prev(f.Query, f.Cursor)
	case "right":
		f.Cursor = text.Next(f.Query, f.Cursor)
	case "home":
		f.Cursor = 0
	case "end":
		f.Cursor = len(f.Query)
	default:
		if name == "f1" || name == "f4" || name == "f6" || a.bindings[name] == "view.panel" || a.bindings[name] == "view.hidePanel" {
			return false
		}
		if e.Key() == tcell.KeyRune && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 && e.Str() != "" {
			a.insertTerminalFind(e.Str())
		}
	}
	return true
}

func (a *App) terminalFindMouse(x, y int, fresh bool, wheel int) bool {
	f := a.termFind
	if f == nil || a.modal != nil || a.terminalMenu != nil {
		return false
	}
	if !f.Rect.contains(x, y) {
		return false
	}
	if wheel != 0 {
		if wheel > 0 {
			a.stepTerminalFind(1)
		} else {
			a.stepTerminalFind(-1)
		}
		return true
	}
	if !fresh {
		return true
	}
	switch {
	case f.CloseRect.contains(x, y):
		a.closeTerminalFind()
	case f.CaseRect.contains(x, y):
		f.CaseSensitive = !f.CaseSensitive
		a.refreshTerminalFind(true)
	case f.PrevRect.contains(x, y):
		a.stepTerminalFind(-1)
	case f.NextRect.contains(x, y):
		a.stepTerminalFind(1)
	case f.InputRect.contains(x, y):
		f.Cursor = text.Offset(f.Query, f.Offset+max(0, x-f.InputRect.X), 4)
	}
	return true
}
