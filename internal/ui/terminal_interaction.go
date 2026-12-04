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
	Active bool
	Anchor termPos
	Head   termPos
	Mode   int // 0=char, 1=word, 2=line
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

// extractTerminalLineText appends trimmed line text into buf without heap allocations
// so scrollback searches can skip non-matching rows cheaply.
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
	if cell == nil || cell.Content == "" {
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

func (a *App) clearTerminalSelection(tab *terminalTab) {
	if tab != nil {
		tab.selection = termSelection{}
	}
}

func (a *App) copyTerminalSelection() bool {
	tab := a.terminalActive
	if tab == nil || !tab.selection.Active {
		return false
	}
	selected := extractTerminalSelection(tab)
	if selected == "" {
		a.clearTerminalSelection(tab)
		return false
	}
	// Only offer Paste once the latest write has landed, so an immediate click
	// cannot read the previous clipboard contents. Hide it while any newer copy
	// is still in flight; an older write finishing must not re-enable it.
	a.termCopySeq++
	seq := a.termCopySeq
	a.termPasteReady = false
	a.writeClipboardThen(selected, false, func() {
		if seq == a.termCopySeq {
			a.termPasteReady = true
		}
	})
	a.clearTerminalSelection(tab)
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

func (a *App) terminalMouse(e *tcell.EventMouse, fresh bool, wheel int, previous tcell.ButtonMask) {
	a.terminalPaneMouse(a.activePanelPane(), e, fresh, wheel, previous)
}

func (a *App) terminalPaneMouse(p *pane, e *tcell.EventMouse, fresh bool, wheel int, previous tcell.ButtonMask) {
	x, y := e.Position()
	r := a.panelRect
	var tab *terminalTab
	var sess *terminal.Session
	if p != nil && p.Kind == paneTerminal {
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

	// Forward mouse events to child apps when mouse reporting is active, Shift is
	// not held, and the user is at the live bottom of the terminal.
	if sess != nil && !exited && sess.MouseReporting && e.Modifiers()&tcell.ModShift == 0 && offset == 0 {
		if fresh || buttons&(tcell.ButtonPrimary|tcell.ButtonMiddle|tcell.ButtonSecondary) != 0 {
			activateTarget()
		}
		m := uv.Mouse{X: x - r.X, Y: y - r.Y}
		if e.Modifiers()&tcell.ModCtrl != 0 {
			m.Mod |= uv.ModCtrl
		}
		if e.Modifiers()&tcell.ModAlt != 0 {
			m.Mod |= uv.ModAlt
		}
		switch {
		case buttons&tcell.ButtonPrimary != 0:
			m.Button = uv.MouseLeft
		case buttons&tcell.ButtonMiddle != 0:
			m.Button = uv.MouseMiddle
		case buttons&tcell.ButtonSecondary != 0:
			m.Button = uv.MouseRight
		case wheel < 0:
			m.Button = uv.MouseWheelUp
		case wheel > 0:
			m.Button = uv.MouseWheelDown
		}
		switch {
		case wheel != 0:
			sess.Mouse(uv.MouseWheelEvent(m))
		case buttons == 0 && previous&(tcell.ButtonPrimary|tcell.ButtonMiddle|tcell.ButtonSecondary) != 0:
			if previous&tcell.ButtonPrimary != 0 {
				m.Button = uv.MouseLeft
			} else if previous&tcell.ButtonMiddle != 0 {
				m.Button = uv.MouseMiddle
			} else {
				m.Button = uv.MouseRight
			}
			sess.Mouse(uv.MouseReleaseEvent(m))
		case fresh || buttons != previous:
			sess.Mouse(uv.MouseClickEvent(m))
		default:
			sess.Mouse(uv.MouseMotionEvent(m))
		}
		return
	}

	// Mouse wheel: alternate scroll in AltScreen, scrollback in normal screen.
	if wheel != 0 && sess != nil {
		if sess.AltScreen {
			if !exited && sess.AltScroll {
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
		if tab == a.terminalActive {
			a.scrollTerminal(-wheel)
			if p != nil {
				p.ScrollTop = a.termScrollTop
			}
		} else if tab != nil {
			sbLen := sess.VT.ScrollbackLen()
			tab.offset = max(0, min(sbLen, tab.offset-wheel))
			if p != nil {
				p.ScrollTop = max(0, sbLen-tab.offset)
			}
		}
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

	// Right-click (ButtonSecondary): copy active selection if present, else paste from clipboard.
	if buttons&tcell.ButtonSecondary != 0 && previous&tcell.ButtonSecondary == 0 {
		activateTarget()
		if tab != nil && tab.selection.Active {
			a.copyTerminalSelection()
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

	sbLen := terminalScrollbackLen(sess)
	col := max(0, min(x-r.X, max(0, sess.Width-1)))
	absRow := max(0, sbLen-offset+(y-r.Y))

	// Ctrl+Click / Alt+Click / Meta+Click opens file:line:col or copies URL.
	if e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) != 0 {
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

	switch a.clickCount {
	case 2:
		lo, hi := terminalWordBounds(sess, absRow, col)
		tab.selection = termSelection{
			Active: true,
			Anchor: termPos{Row: absRow, Col: lo},
			Head:   termPos{Row: absRow, Col: hi},
			Mode:   1,
		}
	case 3:
		tab.selection = termSelection{
			Active: true,
			Anchor: termPos{Row: absRow, Col: 0},
			Head:   termPos{Row: absRow, Col: max(0, sess.Width-1)},
			Mode:   2,
		}
	default:
		pos := termPos{Row: absRow, Col: col}
		tab.selection = termSelection{
			Active: false,
			Anchor: pos,
			Head:   pos,
			Mode:   0,
		}
	}
	a.drag = "termSelect"
	if p != nil {
		a.dragPaneID = p.ID
	}
}

func (a *App) dragTerminalSelection(x, y int) {
	p := a.findPane(a.dragPaneID)
	tab := a.terminalActive
	r := a.panelRect
	if p != nil && p.Kind == paneTerminal {
		tab = p.ActiveTerm
		r = p.BodyRect
	}
	if tab == nil || tab.session == nil || tab.session.VT == nil {
		return
	}
	sess := tab.session
	if r.W <= 0 || r.H <= 0 {
		return
	}
	if !sess.AltScreen {
		if y < r.Y {
			a.scrollTerminal(1)
		} else if y >= r.Y+r.H {
			a.scrollTerminal(-1)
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
		if absRow < sel.Anchor.Row || (absRow == sel.Anchor.Row && lo < sel.Anchor.Col) {
			sel.Head = termPos{Row: absRow, Col: lo}
		} else {
			sel.Head = termPos{Row: absRow, Col: hi}
		}
		sel.Active = true
	case 2:
		if absRow < sel.Anchor.Row {
			sel.Anchor.Col = w - 1
			sel.Head = termPos{Row: absRow, Col: 0}
		} else {
			sel.Anchor.Col = 0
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
}
