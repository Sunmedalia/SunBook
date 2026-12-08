package ui

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/gdamore/tcell/v3"
	"sunbook/internal/terminal"
)

type termPos struct {
	Row int // absolute virtual row (0 = oldest scrollback line, sbLen = top visible screen row)
	Col int // visual column [0, width)
}

type termSelection struct {
	Active          bool
	Anchor          termPos
	Head            termPos
	Mode            int // 0=char, 1=word, 2=line
	Validated       bool
	ValidatedSeq    uint64
	ValidatedSB     int
	ValidatedAlt    bool
	ValidatedAnchor scrollbackAnchor
	LiveStart       int
	LiveEnd         int
	LiveHash        uint64
}

func (s termSelection) ordered() (termPos, termPos) {
	if s.Anchor.Row < s.Head.Row || (s.Anchor.Row == s.Head.Row && s.Anchor.Col <= s.Head.Col) {
		return s.Anchor, s.Head
	}
	return s.Head, s.Anchor
}

func (s termSelection) contains(row, col int) bool {
	if !s.Active {
		return false
	}
	start, end := s.ordered()
	if row < start.Row || row > end.Row {
		return false
	}
	if row == start.Row && col < start.Col {
		return false
	}
	if row == end.Row && col > end.Col {
		return false
	}
	return true
}

type terminalLineSnapshot struct {
	Text    string
	Width   int
	ColByte []int // len == Width+1; byte offset into Text for each visual column
}

func terminalScrollbackLen(s *terminal.Session) int {
	if s == nil || s.VT == nil || s.AltScreen {
		return 0
	}
	return s.VT.ScrollbackLen()
}

func terminalCellAt(s *terminal.Session, absRow, col int) *uv.Cell {
	if s == nil || s.VT == nil || col < 0 || absRow < 0 {
		return nil
	}
	sbLen := terminalScrollbackLen(s)
	if absRow < sbLen {
		return s.VT.ScrollbackCellAt(col, absRow)
	}
	return s.VT.CellAt(col, absRow-sbLen)
}

func cellConcealed(cell *uv.Cell) bool {
	return cell != nil && cell.Style.Attrs&uv.AttrConceal != 0
}

func snapshotTerminalLine(s *terminal.Session, absRow int) terminalLineSnapshot {
	if s == nil || s.VT == nil {
		return terminalLineSnapshot{}
	}
	w := max(1, s.VT.Width())
	colByte := make([]int, w+1)
	var b strings.Builder
	b.Grow(w)
	lastNonSpace := 0

	for col := 0; col < w; col++ {
		startByte := b.Len()
		colByte[col] = startByte
		cell := terminalCellAt(s, absRow, col)
		if cell == nil {
			b.WriteByte(' ')
			continue
		}
		if cell.Width == 0 {
			// Continuation cell of a preceding wide character.
			if col > 0 {
				colByte[col] = colByte[col-1]
			}
			continue
		}
		if cellConcealed(cell) {
			cw := max(1, cell.Width)
			for k := 0; k < cw && col+k < w; k++ {
				colByte[col+k] = startByte + k
				b.WriteByte(' ')
			}
			col += cw - 1
			continue
		}
		content := cell.Content
		if content == "" {
			content = " "
		}
		b.WriteString(content)
		if content != " " {
			lastNonSpace = b.Len()
		}
		if cell.Width > 1 {
			for k := 1; k < cell.Width && col+k < w; k++ {
				colByte[col+k] = startByte
			}
			col += cell.Width - 1
		}
	}
	colByte[w] = lastNonSpace
	full := b.String()
	trimmed := full[:lastNonSpace]
	for i := 0; i < w; i++ {
		if colByte[i] > lastNonSpace {
			colByte[i] = lastNonSpace
		}
	}
	return terminalLineSnapshot{
		Text:    trimmed,
		Width:   w,
		ColByte: colByte,
	}
}

// extractTerminalLineText appends trimmed visible line text into buf without
// heap allocations, blanking SGR 8 concealed cells while preserving their width.
func extractTerminalLineText(s *terminal.Session, absRow int, buf []byte) []byte {
	buf = buf[:0]
	if s == nil || s.VT == nil || absRow < 0 {
		return buf
	}
	sbLen := terminalScrollbackLen(s)
	lastNonSpace := 0
	if absRow < sbLen {
		line := s.VT.Scrollback().Line(absRow)
		for i := 0; i < len(line); i++ {
			cell := &line[i]
			if cell.Width == 0 {
				continue
			}
			if cellConcealed(cell) {
				cw := max(1, cell.Width)
				for range cw {
					buf = append(buf, ' ')
				}
				i += cw - 1
				continue
			}
			if cell.Content == "" {
				buf = append(buf, ' ')
			} else {
				buf = append(buf, cell.Content...)
				if cell.Content != " " {
					lastNonSpace = len(buf)
				}
			}
			if cell.Width > 1 {
				i += cell.Width - 1
			}
		}
		return buf[:lastNonSpace]
	}
	scrRow := absRow - sbLen
	w := s.VT.Width()
	for col := 0; col < w; col++ {
		cell := s.VT.CellAt(col, scrRow)
		if cell == nil {
			buf = append(buf, ' ')
			continue
		}
		if cell.Width == 0 {
			continue
		}
		if cellConcealed(cell) {
			cw := max(1, cell.Width)
			for range cw {
				buf = append(buf, ' ')
			}
			col += cw - 1
			continue
		}
		if cell.Content == "" {
			buf = append(buf, ' ')
		} else {
			buf = append(buf, cell.Content...)
			if cell.Content != " " {
				lastNonSpace = len(buf)
			}
		}
		if cell.Width > 1 {
			col += cell.Width - 1
		}
	}
	return buf[:lastNonSpace]
}

func isTermWordRune(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		return true
	}
	switch r {
	case '_', '-', '.', '/', ':', '~', '@', '+', '%':
		return true
	}
	return false
}

func cellText(cell *uv.Cell) string {
	if cell == nil || cell.Content == "" || cellConcealed(cell) {
		return " "
	}
	return cell.Content
}

func cellFirstRune(cell *uv.Cell) rune {
	s := cellText(cell)
	for _, r := range s {
		return r
	}
	return ' '
}

func terminalWordBounds(s *terminal.Session, absRow, col int) (int, int) {
	if s == nil || s.VT == nil {
		return col, col
	}
	w := max(1, s.VT.Width())
	col = max(0, min(col, w-1))
	// Step left if landing on the trailing half of a wide character.
	if c := terminalCellAt(s, absRow, col); c != nil && c.Width == 0 && col > 0 {
		col--
	}
	target := cellFirstRune(terminalCellAt(s, absRow, col))
	wantWord := isTermWordRune(target)
	wantSpace := unicode.IsSpace(target)
	matches := func(c int) bool {
		cell := terminalCellAt(s, absRow, c)
		if cell != nil && cell.Width == 0 {
			return true
		}
		r := cellFirstRune(cell)
		if wantWord {
			return isTermWordRune(r)
		}
		if wantSpace {
			return unicode.IsSpace(r)
		}
		return r == target
	}

	lo := col
	for lo > 0 && matches(lo-1) {
		lo--
	}
	if c := terminalCellAt(s, absRow, lo); c != nil && c.Width == 0 && lo > 0 {
		lo--
	}
	hi := col
	if c := terminalCellAt(s, absRow, hi); c != nil && c.Width > 1 {
		hi = min(w-1, hi+c.Width-1)
	}
	for hi+1 < w && matches(hi+1) {
		hi++
		if c := terminalCellAt(s, absRow, hi); c != nil && c.Width > 1 {
			hi = min(w-1, hi+c.Width-1)
		}
	}
	return lo, hi
}

func extractTerminalSelection(tab *terminalTab) string {
	if tab == nil || tab.session == nil || tab.session.VT == nil || !tab.selection.Active {
		return ""
	}
	s := tab.session
	w := max(1, s.VT.Width())
	maxRow := terminalScrollbackLen(s) + s.VT.Height() - 1
	if maxRow < 0 {
		return ""
	}
	start, end := tab.selection.ordered()
	start.Row = max(0, min(start.Row, maxRow))
	end.Row = max(0, min(end.Row, maxRow))
	if start.Row > end.Row {
		return ""
	}

	lines := make([]string, 0, end.Row-start.Row+1)
	for row := start.Row; row <= end.Row; row++ {
		c0, c1 := 0, w-1
		if row == start.Row {
			c0 = max(0, min(start.Col, w-1))
		}
		if row == end.Row {
			c1 = max(0, min(end.Col, w-1))
		}
		if c0 > c1 {
			lines = append(lines, "")
			continue
		}
		if c := terminalCellAt(s, row, c0); c != nil && c.Width == 0 && c0 > 0 {
			c0--
		}
		var b strings.Builder
		for col := c0; col <= c1; col++ {
			cell := terminalCellAt(s, row, col)
			if cell == nil {
				b.WriteByte(' ')
				continue
			}
			if cell.Width == 0 {
				continue
			}
			if cellConcealed(cell) {
				cw := max(1, cell.Width)
				blanks := min(cw, c1-col+1)
				for range blanks {
					b.WriteByte(' ')
				}
				col += cw - 1
				continue
			}
			if cell.Content == "" {
				b.WriteByte(' ')
			} else {
				b.WriteString(cell.Content)
			}
			if cell.Width > 1 {
				col += cell.Width - 1
			}
		}
		lines = append(lines, strings.TrimRight(b.String(), " "))
	}
	return strings.Join(lines, "\n")
}

const termMouseBtnMask = tcell.ButtonPrimary | tcell.ButtonMiddle | tcell.ButtonSecondary

type termMouseDragState struct {
	paneID  int
	tab     *terminalTab
	session *terminal.Session
	buttons tcell.ButtonMask
	last    uv.Mouse
}

type termSelectDragState struct {
	paneID    int
	tab       *terminalTab
	session   *terminal.Session
	anchorRow int
	anchorLo  int
	anchorHi  int
	lastX     int
	lastY     int
}

func (a *App) clearTerminalMouseDrag() {
	if held := a.termMouseDrag.buttons & a.lastButtons & termMouseBtnMask; held != 0 {
		// Suppress only buttons that the host still reports as physically held
		// until their release, so a mouse-up that discovers a cancelled drag
		// never masks the next fresh press.
		a.termMouseSuppressed |= held
	}
	if a.drag == "termMouse" {
		a.drag = ""
	}
	a.termMouseDrag = termMouseDragState{}
}

func (a *App) releaseTerminalMouseDrag() {
	d := a.termMouseDrag
	if d.buttons != 0 && d.session != nil && (d.tab == nil || (!d.tab.closed && !d.tab.exited)) && d.session.MouseReporting {
		a.forwardTerminalMouseButtons(d.session, d.last, 0, d.buttons, 0)
	}
	a.clearTerminalMouseDrag()
}

func (a *App) clearTerminalSelectDrag() {
	if a.drag == "termSelect" {
		a.drag = ""
	}
	a.termSelectDrag = termSelectDragState{}
}

func clampTerminalPos(s *terminal.Session, pos termPos) termPos {
	if s == nil || s.VT == nil {
		return termPos{}
	}
	w := max(1, s.VT.Width())
	maxRow := max(0, terminalScrollbackLen(s)+s.VT.Height()-1)
	pos.Row = max(0, min(pos.Row, maxRow))
	pos.Col = max(0, min(pos.Col, w-1))
	return pos
}

// hashTerminalSelectionRange hashes the trimmed visible text of selected cells
// within [rowLo, rowHi] using FNV-1a with zero heap allocations. Callers restrict
// [rowLo, rowHi] to live screen rows so scrollback selections stay O(1) / 0 B/op.
func hashTerminalSelectionRange(s *terminal.Session, sel termSelection, rowLo, rowHi int) uint64 {
	const (
		offset64   = 14695981039346656037
		fnvPrime64 = 1099511628211
	)
	h := uint64(offset64)
	if s == nil || s.VT == nil || !sel.Active || rowLo > rowHi {
		return h
	}
	w := max(1, s.VT.Width())
	maxRow := terminalScrollbackLen(s) + s.VT.Height() - 1
	if maxRow < 0 {
		return h
	}
	start, end := sel.ordered()
	rowLo = max(0, max(rowLo, start.Row))
	rowHi = min(maxRow, min(rowHi, end.Row))
	if rowLo > rowHi {
		return h
	}
	for row := rowLo; row <= rowHi; row++ {
		c0, c1 := 0, w-1
		if row == start.Row {
			c0 = max(0, min(start.Col, w-1))
		}
		if row == end.Row {
			c1 = max(0, min(end.Col, w-1))
		}
		if c0 > c1 {
			h ^= '\n'
			h *= fnvPrime64
			continue
		}
		if c := terminalCellAt(s, row, c0); c != nil && c.Width == 0 && c0 > 0 {
			c0--
		}
		pendingSpaces := 0
		for col := c0; col <= c1; col++ {
			cell := terminalCellAt(s, row, col)
			if cell == nil {
				pendingSpaces++
				continue
			}
			if cell.Width == 0 {
				continue
			}
			if cellConcealed(cell) {
				cw := max(1, cell.Width)
				pendingSpaces += min(cw, c1-col+1)
				col += cw - 1
				continue
			}
			if cell.Content == "" || cell.Content == " " {
				pendingSpaces++
			} else {
				for range pendingSpaces {
					h ^= ' '
					h *= fnvPrime64
				}
				pendingSpaces = 0
				for i := 0; i < len(cell.Content); i++ {
					h ^= uint64(cell.Content[i])
					h *= fnvPrime64
				}
			}
			if cell.Width > 1 {
				col += cell.Width - 1
			}
		}
		h ^= '\n'
		h *= fnvPrime64
	}
	return h
}

func (a *App) recordTerminalSelectionValidation(tab *terminalTab) {
	if tab == nil || tab.session == nil || tab.session.VT == nil || !tab.selection.Active {
		return
	}
	s := tab.session
	sbLen := terminalScrollbackLen(s)
	start, end := tab.selection.ordered()
	liveLo := max(start.Row, sbLen)
	liveHi := min(end.Row, sbLen+s.VT.Height()-1)
	tab.selection.Validated = true
	tab.selection.ValidatedSeq = s.FeedSeq
	tab.selection.ValidatedSB = sbLen
	tab.selection.ValidatedAlt = s.AltScreen
	tab.selection.ValidatedAnchor = captureScrollbackAnchor(s, 0, true)
	tab.selection.LiveStart = liveLo
	tab.selection.LiveEnd = liveHi
	if liveLo <= liveHi {
		tab.selection.LiveHash = hashTerminalSelectionRange(s, tab.selection, liveLo, liveHi)
	} else {
		tab.selection.LiveHash = 0
	}
}

func (a *App) clearTerminalSelection(tab *terminalTab) {
	if tab != nil {
		tab.selection = termSelection{}
		if a.termSelectDrag.tab == tab {
			a.clearTerminalSelectDrag()
		}
		if a.copyOwner.Kind == copyBoxTerminal && a.copyOwner.TermTab == tab {
			a.copyOwner = copyOwner{}
		}
	}
}

func (a *App) copyTerminalText(text string) bool {
	if text == "" {
		return false
	}
	// Only offer Paste once the latest write has landed, so an immediate click
	// cannot read the previous clipboard contents. Hide it while any newer copy
	// is still in flight; an older write finishing must not re-enable it.
	a.termCopySeq++
	seq := a.termCopySeq
	a.termPasteReady = false
	a.writeClipboardThen(text, false, func() {
		if seq == a.termCopySeq {
			a.termPasteReady = true
		}
	})
	return true
}

func (a *App) copyTerminalSelectionFor(tab *terminalTab) bool {
	if tab == nil || !tab.selection.Active {
		return false
	}
	selected := extractTerminalSelection(tab)
	if selected == "" {
		a.clearTerminalSelection(tab)
		return false
	}
	a.copyTerminalText(selected)
	a.clearTerminalSelection(tab)
	if tab.selectMode {
		tab.selectMode = false
	}
	return true
}

// copyTerminalSelectionKeepFor copies the active terminal selection while
// preserving the visual highlight (used by Content Copy Mode).
func (a *App) copyTerminalSelectionKeepFor(tab *terminalTab) bool {
	if !a.validateCopyTerminalSelection(tab) {
		return false
	}
	selected := extractTerminalSelection(tab)
	if selected == "" {
		a.clearTerminalSelection(tab)
		return false
	}
	a.commitCopyModeCopy(selected, "Terminal", true)
	return true
}

func (a *App) copyTerminalSelection() bool {
	return a.copyTerminalSelectionFor(a.terminalActive)
}

func (a *App) copyTerminalCommand() {
	tab := a.terminalActive
	if tab == nil || a.term == nil {
		return
	}
	if tab.selection.Active {
		if a.copyMode {
			if a.validateCopyTerminalSelection(tab) {
				a.copyTerminalSelectionKeepFor(tab)
			}
			return
		}
		a.copyTerminalSelection()
		return
	}
	if tab.selectMode {
		a.copyTerminalSelectCursorLine()
		return
	}
	if a.term.MouseReporting && !a.termExited {
		a.enterTerminalSelectMode()
	}
}

func extractTerminalVisibleText(s *terminal.Session, offset int) string {
	if s == nil || s.VT == nil {
		return ""
	}
	sbLen := terminalScrollbackLen(s)
	if s.AltScreen {
		offset = 0
	} else {
		offset = max(0, min(offset, sbLen))
	}
	h := max(1, s.VT.Height())
	startRow := max(0, sbLen-offset)
	maxRow := sbLen + h - 1
	lines := make([]string, 0, h)
	var lineBuf []byte
	for y := 0; y < h; y++ {
		row := startRow + y
		if row > maxRow {
			break
		}
		raw := extractTerminalLineText(s, row, lineBuf[:0])
		lineBuf = raw
		lines = append(lines, string(raw))
	}
	lo := 0
	for lo < len(lines) && lines[lo] == "" {
		lo++
	}
	hi := len(lines)
	for hi > lo && lines[hi-1] == "" {
		hi--
	}
	if lo >= hi {
		return ""
	}
	return strings.Join(lines[lo:hi], "\n")
}

func (a *App) copyTerminalVisible() {
	if a.term == nil {
		a.notify("No active terminal session")
		return
	}
	text := extractTerminalVisibleText(a.term, a.termOffset)
	if text == "" {
		a.notify("Terminal output is empty")
		return
	}
	a.copyTerminalText(text)
	if a.terminalActive != nil {
		a.clearTerminalSelection(a.terminalActive)
		a.terminalActive.selectMode = false
	}
}

func (a *App) defaultTerminalSelectCursor(s *terminal.Session) termPos {
	if s == nil || s.VT == nil {
		return termPos{}
	}
	sbLen := terminalScrollbackLen(s)
	offset := a.termOffset
	if s.AltScreen {
		offset = 0
	}
	viewTop := max(0, sbLen-offset)
	h := max(1, s.VT.Height())
	if !s.AltScreen && offset == 0 {
		cp := s.VT.CursorPosition()
		return clampTerminalPos(s, termPos{Row: sbLen + cp.Y, Col: cp.X})
	}
	var buf []byte
	for y := h - 1; y >= 0; y-- {
		row := viewTop + y
		if len(extractTerminalLineText(s, row, buf[:0])) > 0 {
			return clampTerminalPos(s, termPos{Row: row, Col: 0})
		}
	}
	return clampTerminalPos(s, termPos{Row: viewTop, Col: 0})
}

func (a *App) enterTerminalSelectMode() {
	tab := a.terminalActive
	if tab == nil || tab.closed || a.term == nil {
		a.notify("No active terminal session")
		return
	}
	if a.copyMode {
		a.resetCopyModeState()
	}
	a.releaseTerminalMouseDrag()
	a.clearTerminalSelectDrag()
	if p := a.paneForTerminalTab(tab); p != nil {
		a.selectTerminalInPane(p, tab)
	} else {
		a.panelVisible, a.panel, a.focus = true, "Terminal", "terminal"
	}
	a.terminalMenu = nil
	a.termFind = nil
	tab.selectMode = true
	if tab.selection.Active {
		tab.selectCursor = clampTerminalPos(a.term, tab.selection.Head)
	} else {
		tab.selectCursor = a.defaultTerminalSelectCursor(a.term)
	}
	a.notify("Select Mode · drag / 2x / 3x or arrows+Space to select · Enter / Right-click / Copy · Esc exit")
	a.invalidate()
}

func (a *App) exitTerminalSelectMode(clearSel bool) {
	tab := a.terminalActive
	if tab == nil {
		return
	}
	tab.selectMode = false
	if clearSel {
		a.clearTerminalSelection(tab)
	}
	a.invalidate()
}

func (a *App) toggleTerminalSelectMode() {
	tab := a.terminalActive
	if tab == nil || tab.closed || a.term == nil {
		a.notify("No active terminal session")
		return
	}
	if tab.selectMode {
		a.exitTerminalSelectMode(true)
		a.notify("Select Mode off")
		return
	}
	a.enterTerminalSelectMode()
}

func (a *App) copyTerminalSelectCursorLine() bool {
	tab := a.terminalActive
	if tab == nil || a.term == nil || a.term.VT == nil {
		return false
	}
	cur := clampTerminalPos(a.term, tab.selectCursor)
	line := string(extractTerminalLineText(a.term, cur.Row, nil))
	if line == "" {
		a.notify("Current line is empty")
		return false
	}
	a.copyTerminalText(line)
	a.clearTerminalSelection(tab)
	tab.selectMode = false
	return true
}

func terminalLineNonSpaceBounds(s *terminal.Session, absRow int) (firstCol, lastCol int) {
	if s == nil || s.VT == nil {
		return 0, 0
	}
	w := max(1, s.VT.Width())
	firstCol = -1
	lastCol = 0
	for col := 0; col < w; col++ {
		cell := terminalCellAt(s, absRow, col)
		if cell == nil || cell.Width == 0 {
			continue
		}
		if !cellConcealed(cell) && cell.Content != "" && cell.Content != " " {
			if firstCol < 0 {
				firstCol = col
			}
			lastCol = col
		}
		if cell.Width > 1 {
			col += cell.Width - 1
		}
	}
	if firstCol < 0 {
		return 0, 0
	}
	return firstCol, lastCol
}

func stepTerminalSelectWord(s *terminal.Session, pos termPos, dir int) termPos {
	if s == nil || s.VT == nil || dir == 0 {
		return pos
	}
	w := max(1, s.VT.Width())
	maxRow := max(0, terminalScrollbackLen(s)+s.VT.Height()-1)
	row, col := pos.Row, pos.Col
	if dir > 0 {
		_, hi := terminalWordBounds(s, row, col)
		c := hi + 1
		for {
			for c < w {
				cell := terminalCellAt(s, row, c)
				if cell != nil && cell.Width == 0 {
					c++
					continue
				}
				if !unicode.IsSpace(cellFirstRune(cell)) {
					return clampTerminalPos(s, termPos{Row: row, Col: c})
				}
				c++
			}
			if row >= maxRow {
				_, last := terminalLineNonSpaceBounds(s, row)
				return clampTerminalPos(s, termPos{Row: row, Col: last})
			}
			row++
			c = 0
		}
	}
	lo, _ := terminalWordBounds(s, row, col)
	c := lo - 1
	for {
		for c >= 0 {
			cell := terminalCellAt(s, row, c)
			if cell != nil && cell.Width == 0 {
				c--
				continue
			}
			if !unicode.IsSpace(cellFirstRune(cell)) {
				wlo, _ := terminalWordBounds(s, row, c)
				return clampTerminalPos(s, termPos{Row: row, Col: wlo})
			}
			c--
		}
		if row <= 0 {
			return clampTerminalPos(s, termPos{Row: 0, Col: 0})
		}
		row--
		c = w - 1
	}
}

func (a *App) revealTerminalSelectCursor(row int) {
	if a.term == nil || a.term.VT == nil || a.term.AltScreen {
		return
	}
	sbLen := a.term.VT.ScrollbackLen()
	h := max(1, a.term.VT.Height())
	viewTop := max(0, sbLen-a.termOffset)
	viewBottom := viewTop + h - 1
	if row < viewTop {
		a.termOffset = max(0, min(sbLen, sbLen-row))
	} else if row > viewBottom {
		newTop := max(0, row-h+1)
		a.termOffset = max(0, min(sbLen, sbLen-newTop))
	}
	a.termScrollTop = max(0, sbLen-a.termOffset)
	if a.terminalActive != nil {
		a.terminalActive.offset = a.termOffset
		if p := a.paneForTerminalTab(a.terminalActive); p != nil {
			p.ScrollTop = a.termScrollTop
		}
	}
}

func (a *App) moveTerminalSelectCursor(tab *terminalTab, next termPos, extendShift bool) {
	if tab == nil || a.term == nil || a.term.VT == nil {
		return
	}
	w := max(1, a.term.VT.Width())
	prev := clampTerminalPos(a.term, tab.selectCursor)
	next = clampTerminalPos(a.term, next)
	tab.selectCursor = next
	a.revealTerminalSelectCursor(next.Row)

	sel := &tab.selection
	if extendShift && !sel.Active {
		*sel = termSelection{
			Active: true,
			Anchor: prev,
			Head:   next,
			Mode:   0,
		}
		return
	}
	if !sel.Active {
		return
	}
	if sel.Mode == 2 {
		if next.Row < sel.Anchor.Row {
			sel.Anchor.Col = w - 1
			sel.Head = termPos{Row: next.Row, Col: 0}
		} else {
			sel.Anchor.Col = 0
			sel.Head = termPos{Row: next.Row, Col: w - 1}
		}
		return
	}
	sel.Head = next
}

func (a *App) handleTerminalSelectKey(e *tcell.EventKey, name string) bool {
	tab := a.terminalActive
	if tab == nil || !tab.selectMode || a.term == nil || a.term.VT == nil {
		return false
	}
	if a.bindings[name] == "terminal.selectMode" {
		a.exitTerminalSelectMode(true)
		a.notify("Select Mode off")
		return true
	}
	if a.bindings[name] == "terminal.copyScreen" {
		a.copyTerminalVisible()
		return true
	}
	if !a.activeTerminalShortcutsDisabled() {
		if name == "f1" || name == "f4" || name == "f6" || a.bindings[name] == "view.panel" || a.bindings[name] == "view.hidePanel" {
			return false
		}
	}

	s := a.term
	w := max(1, s.VT.Width())
	h := max(1, s.VT.Height())
	sbLen := terminalScrollbackLen(s)
	maxRow := max(0, sbLen+h-1)
	cur := clampTerminalPos(s, tab.selectCursor)
	tab.selectCursor = cur

	switch {
	case name == "escape" || name == "q":
		a.exitTerminalSelectMode(true)
		a.notify("Select Mode off")
		return true
	case name == "enter" || name == "y" || name == "c" || name == "ctrl+c" || name == "ctrl+shift+c":
		if tab.selection.Active {
			a.copyTerminalSelection()
		} else {
			a.copyTerminalSelectCursorLine()
		}
		return true
	case name == "space" || (name == "v" && e.Str() != "V"):
		if tab.selection.Active && tab.selection.Mode == 0 {
			a.clearTerminalSelection(tab)
		} else {
			tab.selection = termSelection{
				Active: true,
				Anchor: cur,
				Head:   cur,
				Mode:   0,
			}
		}
		return true
	case name == "shift+v" || e.Str() == "V":
		if tab.selection.Active && tab.selection.Mode == 2 {
			a.clearTerminalSelection(tab)
		} else {
			tab.selection = termSelection{
				Active: true,
				Anchor: termPos{Row: cur.Row, Col: 0},
				Head:   termPos{Row: cur.Row, Col: w - 1},
				Mode:   2,
			}
		}
		return true
	case name == "ctrl+a":
		viewTop := max(0, sbLen-a.termOffset)
		viewBottom := min(maxRow, viewTop+h-1)
		tab.selection = termSelection{
			Active: true,
			Anchor: termPos{Row: viewTop, Col: 0},
			Head:   termPos{Row: viewBottom, Col: w - 1},
			Mode:   2,
		}
		tab.selectCursor = tab.selection.Head
		return true
	case name == "up" || name == "k" || name == "shift+up":
		a.moveTerminalSelectCursor(tab, termPos{Row: cur.Row - 1, Col: cur.Col}, name == "shift+up")
		return true
	case name == "down" || name == "j" || name == "shift+down":
		a.moveTerminalSelectCursor(tab, termPos{Row: cur.Row + 1, Col: cur.Col}, name == "shift+down")
		return true
	case name == "left" || name == "h" || name == "shift+left":
		nc := cur.Col - 1
		if nc > 0 {
			if cell := terminalCellAt(s, cur.Row, nc); cell != nil && cell.Width == 0 {
				nc--
			}
		}
		a.moveTerminalSelectCursor(tab, termPos{Row: cur.Row, Col: nc}, name == "shift+left")
		return true
	case name == "right" || name == "l" || name == "shift+right":
		step := 1
		if cell := terminalCellAt(s, cur.Row, cur.Col); cell != nil && cell.Width > 1 {
			step = cell.Width
		}
		a.moveTerminalSelectCursor(tab, termPos{Row: cur.Row, Col: cur.Col + step}, name == "shift+right")
		return true
	case name == "home" || name == "0" || name == "shift+home":
		a.moveTerminalSelectCursor(tab, termPos{Row: cur.Row, Col: 0}, name == "shift+home")
		return true
	case e.Str() == "^":
		first, _ := terminalLineNonSpaceBounds(s, cur.Row)
		a.moveTerminalSelectCursor(tab, termPos{Row: cur.Row, Col: first}, false)
		return true
	case name == "end" || e.Str() == "$" || name == "shift+end":
		_, last := terminalLineNonSpaceBounds(s, cur.Row)
		a.moveTerminalSelectCursor(tab, termPos{Row: cur.Row, Col: last}, name == "shift+end")
		return true
	case name == "w" || name == "ctrl+right" || name == "alt+right":
		a.moveTerminalSelectCursor(tab, stepTerminalSelectWord(s, cur, 1), false)
		return true
	case name == "b" || name == "ctrl+left" || name == "alt+left":
		a.moveTerminalSelectCursor(tab, stepTerminalSelectWord(s, cur, -1), false)
		return true
	case name == "pageup" || name == "ctrl+u" || name == "shift+pageup":
		delta := max(1, h-1)
		if name == "ctrl+u" {
			delta = max(1, h/2)
		}
		a.moveTerminalSelectCursor(tab, termPos{Row: cur.Row - delta, Col: cur.Col}, name == "shift+pageup")
		return true
	case name == "pagedown" || name == "ctrl+d" || name == "shift+pagedown":
		delta := max(1, h-1)
		if name == "ctrl+d" {
			delta = max(1, h/2)
		}
		a.moveTerminalSelectCursor(tab, termPos{Row: cur.Row + delta, Col: cur.Col}, name == "shift+pagedown")
		return true
	case name == "g" && e.Str() != "G":
		a.moveTerminalSelectCursor(tab, termPos{Row: 0, Col: 0}, false)
		return true
	case name == "shift+g" || e.Str() == "G":
		a.moveTerminalSelectCursor(tab, termPos{Row: maxRow, Col: 0}, false)
		return true
	}
	// Consume other keys so stray keystrokes never leak into the child app while selecting.
	return true
}

func (a *App) scrollTerminal(delta int) {
	if a.term == nil || a.term.AltScreen {
		a.termOffset = 0
		if a.terminalActive != nil {
			a.terminalActive.offset = 0
		}
		return
	}
	sbLen := a.term.VT.ScrollbackLen()
	a.termOffset = max(0, min(sbLen, a.termOffset+delta))
	a.termScrollTop = max(0, sbLen-a.termOffset)
	if a.terminalActive != nil {
		a.terminalActive.offset = a.termOffset
		if p := a.paneForTerminalTab(a.terminalActive); p != nil {
			p.ScrollTop = a.termScrollTop
		}
	}
}

func (a *App) scrollTerminalToBottom() {
	a.termOffset = 0
	if a.term != nil {
		a.termScrollTop = terminalScrollbackLen(a.term)
	} else {
		a.termScrollTop = 0
	}
	if a.terminalActive != nil {
		a.terminalActive.offset = 0
	}
}

func (a *App) scrollTerminalToTop() {
	if a.term == nil || a.term.AltScreen {
		return
	}
	sbLen := a.term.VT.ScrollbackLen()
	a.termOffset = sbLen
	a.termScrollTop = 0
	if a.terminalActive != nil {
		a.terminalActive.offset = a.termOffset
	}
}

func terminalMouseEventBase(e *tcell.EventMouse, x, y int, r rect) uv.Mouse {
	cx := max(r.X, min(x, r.X+max(1, r.W)-1))
	cy := max(r.Y, min(y, r.Y+max(1, r.H)-1))
	m := uv.Mouse{X: cx - r.X, Y: cy - r.Y}
	if e.Modifiers()&tcell.ModCtrl != 0 {
		m.Mod |= uv.ModCtrl
	}
	if e.Modifiers()&tcell.ModAlt != 0 {
		m.Mod |= uv.ModAlt
	}
	if e.Modifiers()&tcell.ModShift != 0 {
		m.Mod |= uv.ModShift
	}
	return m
}

func (a *App) scrollTerminalTab(p *pane, tab *terminalTab, delta int) {
	if tab == nil || tab.session == nil || tab.session.VT == nil {
		return
	}
	sess := tab.session
	if sess.AltScreen {
		tab.offset = 0
		if p != nil {
			p.ScrollTop = 0
		}
		if tab == a.terminalActive {
			a.termOffset = 0
			a.termScrollTop = 0
		}
		return
	}
	sbLen := sess.VT.ScrollbackLen()
	offset := tab.offset
	if tab == a.terminalActive {
		offset = a.termOffset
	}
	offset = max(0, min(sbLen, offset+delta))
	scrollTop := max(0, sbLen-offset)
	tab.offset = offset
	if p != nil {
		p.ScrollTop = scrollTop
	}
	if tab == a.terminalActive {
		a.termOffset = offset
		a.termScrollTop = scrollTop
	}
}

func (a *App) forwardTerminalMouseButtons(sess *terminal.Session, base uv.Mouse, curBtns, prevBtns tcell.ButtonMask, wheel int) {
	if sess == nil {
		return
	}
	if wheel != 0 {
		wm := base
		if wheel < 0 {
			wm.Button = uv.MouseWheelUp
		} else {
			wm.Button = uv.MouseWheelDown
		}
		sess.Mouse(uv.MouseWheelEvent(wm))
	}
	released := prevBtns &^ curBtns
	pressed := curBtns &^ prevBtns
	buttons := [...]struct {
		mask tcell.ButtonMask
		btn  uv.MouseButton
	}{
		{tcell.ButtonPrimary, uv.MouseLeft},
		{tcell.ButtonMiddle, uv.MouseMiddle},
		{tcell.ButtonSecondary, uv.MouseRight},
	}
	for _, b := range buttons {
		if released&b.mask != 0 {
			rm := base
			rm.Button = b.btn
			sess.Mouse(uv.MouseReleaseEvent(rm))
		}
	}
	for _, b := range buttons {
		if pressed&b.mask != 0 {
			pm := base
			pm.Button = b.btn
			sess.Mouse(uv.MouseClickEvent(pm))
		}
	}
	if wheel == 0 && released == 0 && pressed == 0 {
		mm := base
		switch {
		case curBtns&tcell.ButtonPrimary != 0:
			mm.Button = uv.MouseLeft
		case curBtns&tcell.ButtonMiddle != 0:
			mm.Button = uv.MouseMiddle
		case curBtns&tcell.ButtonSecondary != 0:
			mm.Button = uv.MouseRight
		}
		sess.Mouse(uv.MouseMotionEvent(mm))
	}
}

func (a *App) resolveCapturedTerminalRect(paneID int, tab *terminalTab) (rect, *pane, bool) {
	if paneID != 0 {
		p := a.findPane(paneID)
		if p == nil || p.Kind != paneTerminal || p.Hidden || p.ActiveTerm != tab || p.BodyRect.W <= 0 || p.BodyRect.H <= 0 {
			return rect{}, nil, false
		}
		return p.BodyRect, p, true
	}
	if !a.panelVisible || a.panel != "Terminal" || a.terminalActive != tab || a.panelRect.W <= 0 || a.panelRect.H <= 0 {
		return rect{}, nil, false
	}
	return a.panelRect, nil, true
}

func (a *App) continueTerminalMouseDrag(e *tcell.EventMouse, wheel int) {
	d := a.termMouseDrag
	if d.session == nil || (d.tab != nil && (d.tab.closed || d.tab.exited || d.tab.selectMode || d.tab.session != d.session)) || !d.session.MouseReporting {
		a.releaseTerminalMouseDrag()
		return
	}
	r, _, ok := a.resolveCapturedTerminalRect(d.paneID, d.tab)
	if !ok {
		a.releaseTerminalMouseDrag()
		return
	}
	x, y := e.Position()
	curBtns := e.Buttons() & termMouseBtnMask &^ a.termMouseSuppressed
	prevBtns := d.buttons
	base := terminalMouseEventBase(e, x, y, r)
	a.forwardTerminalMouseButtons(d.session, base, curBtns, prevBtns, wheel)
	a.termMouseDrag.buttons = curBtns
	a.termMouseDrag.last = base
	if curBtns == 0 {
		a.clearTerminalMouseDrag()
	}
}

func (a *App) terminalMouse(e *tcell.EventMouse, fresh bool, wheel int, previous tcell.ButtonMask) {
	a.terminalPaneMouse(a.activePanelPane(), e, fresh, wheel, previous)
}

func (a *App) terminalPaneMouse(p *pane, e *tcell.EventMouse, fresh bool, wheel int, previous tcell.ButtonMask) {
	x, y := e.Position()
	r := a.panelRect
	paneID := 0
	var tab *terminalTab
	var sess *terminal.Session
	if p != nil && p.Kind == paneTerminal {
		paneID = p.ID
		r = p.BodyRect
		tab = p.ActiveTerm
		if tab != nil {
			sess = tab.session
		}
	} else {
		tab = a.terminalActive
		sess = a.term
	}
	buttons := e.Buttons()
	tabSelectMode := tab != nil && !tab.closed && tab.selectMode
	selectOverride := tabSelectMode || a.copyMode || e.Modifiers()&tcell.ModShift != 0

	// Focusing another visible terminal pane on click/right-click/mouse-forward updates active state.
	activateTarget := func() {
		if p != nil && p.Kind == paneTerminal {
			if tab != nil {
				a.selectTerminalInPane(p, tab)
			} else {
				a.setActivePane(p)
			}
		} else {
			a.focus = "terminal"
		}
	}

	offset := a.termOffset
	exited := a.termExited
	if tab != nil {
		if tab == a.terminalActive {
			offset = a.termOffset
		} else {
			offset = tab.offset
		}
		exited = tab.exited
	}

	// Forward mouse events to child apps when mouse reporting is active, Select Mode
	// and Shift are not overriding selection, and the user is at the live bottom.
	if sess != nil && !exited && sess.MouseReporting && !selectOverride && offset == 0 {
		curBtns := buttons & termMouseBtnMask &^ a.termMouseSuppressed
		if a.termMouseDrag.session != sess {
			// Require a fresh host press to start a new child capture: buttons that
			// were already held before entering this session (e.g. from a cancelled
			// drag or a drag started outside the terminal) stay suppressed until
			// their physical release.
			if staleHeld := curBtns & (previous & termMouseBtnMask); staleHeld != 0 {
				a.termMouseSuppressed |= staleHeld
				curBtns &^= staleHeld
			}
		}
		if curBtns == 0 && wheel == 0 && buttons&termMouseBtnMask != 0 {
			return
		}
		if curBtns != 0 {
			activateTarget()
		}
		if a.termMouseDrag.buttons != 0 && a.termMouseDrag.session != sess {
			a.releaseTerminalMouseDrag()
		}
		prevBtns := tcell.ButtonMask(0)
		if a.termMouseDrag.session == sess {
			prevBtns = a.termMouseDrag.buttons
		}
		base := terminalMouseEventBase(e, x, y, r)
		a.forwardTerminalMouseButtons(sess, base, curBtns, prevBtns, wheel)
		if curBtns != 0 {
			a.drag = "termMouse"
			a.termMouseDrag = termMouseDragState{
				paneID:  paneID,
				tab:     tab,
				session: sess,
				buttons: curBtns,
				last:    base,
			}
		} else {
			a.clearTerminalMouseDrag()
		}
		return
	}

	// Mouse wheel: forward to child/alternate scroll in AltScreen, scrollback in normal screen.
	if wheel != 0 && sess != nil {
		if sess.AltScreen {
			if a.copyMode {
				// Copy Mode freezes the AltScreen view: never forward wheel reports
				// or AltScroll arrow keys to the child app, and preserve any selection.
				return
			}
			a.clearTerminalSelection(tab)
			if !exited && sess.MouseReporting {
				wm := terminalMouseEventBase(e, x, y, r)
				if wheel < 0 {
					wm.Button = uv.MouseWheelUp
				} else {
					wm.Button = uv.MouseWheelDown
				}
				sess.Mouse(uv.MouseWheelEvent(wm))
			} else if !exited && sess.AltScroll {
				keyCode := uv.KeyDown
				if wheel < 0 {
					keyCode = uv.KeyUp
				}
				steps := abs(wheel)
				for range steps {
					sess.Key(uv.Key{Code: keyCode})
				}
			}
			if tab != nil {
				tab.offset = 0
				if p != nil {
					p.ScrollTop = terminalScrollbackLen(sess)
				}
			}
			if tab == a.terminalActive {
				a.scrollTerminalToBottom()
			}
			return
		}
		a.scrollTerminalTab(p, tab, -wheel)
		return
	}

	// Hover hint for OSC 8 hyperlinks and URLs when moving without pressing buttons.
	if buttons == 0 && sess != nil && tab != nil {
		sbLen := terminalScrollbackLen(sess)
		col := max(0, min(x-r.X, max(0, sess.Width-1)))
		absRow := max(0, sbLen-offset+(y-r.Y))
		if cell := terminalCellAt(sess, absRow, col); cell != nil && cell.Link.URL != "" {
			a.hoverHint = fmt.Sprintf("Alt+Click link · %s", cell.Link.URL)
		}
	}

	// Right-click (ButtonSecondary): copy active selection if present, else paste from clipboard
	// (paste is suppressed while in Select Mode or Copy Mode so right-clicking never injects into an agent).
	if buttons&tcell.ButtonSecondary != 0 && previous&tcell.ButtonSecondary == 0 {
		activateTarget()
		if tab != nil && tab.selection.Active {
			if a.copyMode {
				if a.validateCopyTerminalSelection(tab) {
					a.copyTerminalSelectionKeepFor(tab)
				}
			} else {
				a.copyTerminalSelectionFor(tab)
			}
			return
		}
		if tabSelectMode || a.copyMode {
			return
		}
		if sess != nil && !exited {
			a.readClipboard()
		}
		return
	}

	if !fresh {
		return
	}

	activateTarget()
	if sess == nil {
		a.startTerminalInPane(p)
		return
	}
	if tab == nil {
		return
	}

	if a.copyMode {
		a.clearCopySelectionsExcept(copyOwner{Kind: copyBoxTerminal, PaneID: paneID, TermTab: tab})
	}

	sbLen := terminalScrollbackLen(sess)
	col := max(0, min(x-r.X, max(0, sess.Width-1)))
	absRow := max(0, sbLen-offset+(y-r.Y))

	// Ctrl+Click / Alt+Click / Meta+Click opens file:line:col or copies URL (outside Select / Copy Mode).
	if !tab.selectMode && !a.copyMode && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) != 0 {
		if a.tryOpenTerminalLink(tab, absRow, col) {
			return
		}
	}

	if time.Since(a.clickTime) < 400*time.Millisecond && abs(x-a.clickX) <= 1 && y == a.clickY {
		a.clickCount = a.clickCount%3 + 1
	} else {
		a.clickCount = 1
	}
	a.clickTime = time.Now()
	a.clickX = x
	a.clickY = y

	anchorRow, anchorLo, anchorHi := absRow, col, col
	switch a.clickCount {
	case 2:
		lo, hi := terminalWordBounds(sess, absRow, col)
		tab.selection = termSelection{
			Active: true,
			Anchor: termPos{Row: absRow, Col: lo},
			Head:   termPos{Row: absRow, Col: hi},
			Mode:   1,
		}
		anchorLo, anchorHi = lo, hi
	case 3:
		endCol := max(0, sess.Width-1)
		tab.selection = termSelection{
			Active: true,
			Anchor: termPos{Row: absRow, Col: 0},
			Head:   termPos{Row: absRow, Col: endCol},
			Mode:   2,
		}
		anchorLo, anchorHi = 0, endCol
	default:
		pos := termPos{Row: absRow, Col: col}
		if a.copyMode && e.Modifiers()&tcell.ModShift != 0 && tab.selection.Active {
			tab.selection.Head = pos
			tab.selection.Mode = 0
			tab.selection.Validated = false
			anchorRow = tab.selection.Anchor.Row
			anchorLo = tab.selection.Anchor.Col
			anchorHi = tab.selection.Anchor.Col
		} else {
			tab.selection = termSelection{
				Active: false,
				Anchor: pos,
				Head:   pos,
				Mode:   0,
			}
		}
	}
	if tab.selectMode {
		tab.selectCursor = tab.selection.Head
	}
	if a.copyMode {
		a.copyOwner = copyOwner{Kind: copyBoxTerminal, PaneID: paneID, TermTab: tab}
	}
	a.drag = "termSelect"
	a.dragPaneID = paneID
	a.termSelectDrag = termSelectDragState{
		paneID:    paneID,
		tab:       tab,
		session:   sess,
		anchorRow: anchorRow,
		anchorLo:  anchorLo,
		anchorHi:  anchorHi,
		lastX:     x,
		lastY:     y,
	}
}

func (a *App) dragTerminalSelection(x, y int) {
	a.dragTerminalSelectionAt(x, y, true)
}

func (a *App) dragTerminalSelectionAt(x, y int, allowScroll bool) {
	d := a.termSelectDrag
	tab := d.tab
	sess := d.session
	if tab == nil || tab.closed || sess == nil || tab.session != sess || sess.VT == nil {
		a.clearTerminalSelectDrag()
		return
	}
	r, p, ok := a.resolveCapturedTerminalRect(d.paneID, tab)
	if !ok {
		a.clearTerminalSelectDrag()
		return
	}
	a.termSelectDrag.lastX, a.termSelectDrag.lastY = x, y
	if allowScroll && !sess.AltScreen {
		if y < r.Y {
			a.scrollTerminalTab(p, tab, 1)
		} else if y >= r.Y+r.H {
			a.scrollTerminalTab(p, tab, -1)
		}
	}
	sbLen := terminalScrollbackLen(sess)
	w := max(1, sess.Width)
	col := max(0, min(x-r.X, w-1))
	vy := max(0, min(y-r.Y, r.H-1))
	offset := tab.offset
	if tab == a.terminalActive {
		offset = a.termOffset
	}
	absRow := max(0, sbLen-offset+vy)
	sel := &tab.selection

	switch sel.Mode {
	case 1:
		lo, hi := terminalWordBounds(sess, absRow, col)
		if absRow < d.anchorRow || (absRow == d.anchorRow && lo < d.anchorLo) {
			sel.Anchor = termPos{Row: d.anchorRow, Col: d.anchorHi}
			sel.Head = termPos{Row: absRow, Col: lo}
		} else {
			sel.Anchor = termPos{Row: d.anchorRow, Col: d.anchorLo}
			headCol := hi
			if absRow == d.anchorRow && headCol < d.anchorHi {
				headCol = d.anchorHi
			}
			sel.Head = termPos{Row: absRow, Col: headCol}
		}
		sel.Active = true
	case 2:
		if absRow < d.anchorRow {
			sel.Anchor = termPos{Row: d.anchorRow, Col: w - 1}
			sel.Head = termPos{Row: absRow, Col: 0}
		} else {
			sel.Anchor = termPos{Row: d.anchorRow, Col: 0}
			sel.Head = termPos{Row: absRow, Col: w - 1}
		}
		sel.Active = true
	default:
		pos := termPos{Row: absRow, Col: col}
		sel.Head = pos
		if pos != sel.Anchor {
			sel.Active = true
		}
	}
	if tab.selectMode {
		tab.selectCursor = sel.Head
	}
}
