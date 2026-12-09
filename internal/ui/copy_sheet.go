package ui

import (
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"

	"sunbook/internal/clipboard"
	"sunbook/internal/config"
	"sunbook/internal/text"
)

type copySheetVisualLine struct {
	Text    string
	Wrapped bool
}

// copySheetState holds the full-screen borderless Native Copy Sheet shown for
// terminals without OSC 52 support (such as browser SSH consoles). While open,
// terminal mouse reporting is temporarily disabled without altering the user's
// saved mouseCapture preference so the browser can select pure text natively.
type copySheetState struct {
	Raw             string
	Source          string
	RawLines        []string
	MaxLineW        int
	VisualLines     []copySheetVisualLine
	WrappedRows     int
	Top             int
	Left            int
	Wrap            bool
	ExitCopyOnClose bool
	Dirty           bool
	NeedsClear      bool
	LastW           int
	LastH           int
	LastWrap        bool
	LastThemeSeq    int
}

func expandCopySheetTabs(line string, tabSize int) string {
	if tabSize < 1 {
		tabSize = 4
	}
	var b strings.Builder
	b.Grow(len(line))
	g := uniseg.NewGraphemes(line)
	col := 0
	for g.Next() {
		str := g.Str()
		if str == "\t" {
			spaces := tabSize - (col % tabSize)
			for range spaces {
				b.WriteByte(' ')
			}
			col += spaces
			continue
		}
		sanitized := str
		for _, r := range str {
			if r < 32 || r == 127 || (r >= 0x80 && r <= 0x9f) {
				sanitized = " "
				break
			}
		}
		b.WriteString(sanitized)
		col += max(1, g.Width())
	}
	return b.String()
}

func normalizeCopySheetLines(raw string, tabSize int) ([]string, int) {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.TrimSuffix(normalized, "\n")
	parts := strings.Split(normalized, "\n")
	out := make([]string, len(parts))
	maxW := 0
	for i, p := range parts {
		expanded := expandCopySheetTabs(p, tabSize)
		out[i] = expanded
		if w := text.Width(expanded, tabSize); w > maxW {
			maxW = w
		}
	}
	return out, maxW
}

func wrapCopySheetLine(line string, width int) []copySheetVisualLine {
	if width <= 0 || line == "" {
		return []copySheetVisualLine{{Text: line}}
	}
	var res []copySheetVisualLine
	var cur strings.Builder
	curW := 0
	wrapped := false
	g := uniseg.NewGraphemes(line)
	for g.Next() {
		str := g.Str()
		gw := max(1, g.Width())
		if curW > 0 && curW+gw > width {
			res = append(res, copySheetVisualLine{Text: cur.String(), Wrapped: wrapped})
			cur.Reset()
			curW = 0
			wrapped = true
		}
		cur.WriteString(str)
		curW += gw
	}
	res = append(res, copySheetVisualLine{Text: cur.String(), Wrapped: wrapped})
	return res
}

func sliceCopySheetColumns(line string, left, width int) string {
	if width <= 0 || line == "" {
		return ""
	}
	if left < 0 {
		left = 0
	}
	var b strings.Builder
	col := 0
	outW := 0
	g := uniseg.NewGraphemes(line)
	for g.Next() {
		str := g.Str()
		gw := max(1, g.Width())
		nextCol := col + gw
		if nextCol <= left {
			col = nextCol
			continue
		}
		if col < left && nextCol > left {
			// A wide grapheme straddles the left viewport edge; emit a single
			// space so subsequent columns stay aligned.
			if outW+1 > width {
				break
			}
			b.WriteByte(' ')
			outW++
			col = nextCol
			continue
		}
		if outW+gw > width {
			break
		}
		b.WriteString(str)
		outW += gw
		col = nextCol
	}
	return b.String()
}

func (s *copySheetState) rebuildVisualLines(width int) {
	s.WrappedRows = 0
	if !s.Wrap {
		lines := make([]copySheetVisualLine, len(s.RawLines))
		for i, l := range s.RawLines {
			lines[i] = copySheetVisualLine{Text: l}
		}
		s.VisualLines = lines
		s.LastWrap = false
		return
	}
	var lines []copySheetVisualLine
	for _, l := range s.RawLines {
		chunks := wrapCopySheetLine(l, width)
		if len(chunks) > 1 {
			s.WrappedRows += len(chunks) - 1
		}
		lines = append(lines, chunks...)
	}
	if len(lines) == 0 {
		lines = []copySheetVisualLine{{}}
	}
	s.VisualLines = lines
	s.LastWrap = true
}

func (a *App) copySheetToggleHint() string {
	if keys := a.commandKeys("view.copySheet"); len(keys) > 0 {
		return keys[0]
	}
	return "Alt+C"
}

func (a *App) copyModeNativeSheetLabel() string {
	switch a.cfg.EffectiveCopyModeNativeSheet() {
	case config.CopyModeNativeSheetUnconfirmed:
		return "Unconfirmed · auto-open on Web SSH / no OSC 52"
	case config.CopyModeNativeSheetAlways:
		return "Always · auto-open on Alt+M copy"
	default:
		return "Off · manual via " + a.copySheetToggleHint() + " or n in Copy Mode"
	}
}

func (a *App) refreshSettingsCopyModeNativeSheet() {
	if a.settingsTabOpen() {
		a.refreshSettingsTab()
	}
	m := a.modal
	if modalKindOf(m) != modalKindSettings {
		return
	}
	detail := a.copyModeNativeSheetLabel()
	for _, items := range [][]item{m.Items, m.Visible} {
		for i := range items {
			if items[i].Label == "Copy Mode Native Sheet…" {
				items[i].Detail = detail
			}
		}
	}
}

func (a *App) chooseCopyModeNativeSheet() {
	cur := a.cfg.EffectiveCopyModeNativeSheet()
	mark := func(mode, desc string) string {
		if cur == mode {
			return "Current · " + desc
		}
		return desc
	}
	items := []item{
		{
			Label:  "Off",
			Detail: mark(config.CopyModeNativeSheetOff, "Manual only ("+a.copySheetToggleHint()+" or n in Copy Mode)"),
			Action: func() { a.setCopyModeNativeSheet(config.CopyModeNativeSheetOff) },
		},
		{
			Label:  "Unconfirmed (Recommended for Web SSH)",
			Detail: mark(config.CopyModeNativeSheetUnconfirmed, "Auto-open on Alt+M copy when system/OSC 52 clipboard is unconfirmed"),
			Action: func() { a.setCopyModeNativeSheet(config.CopyModeNativeSheetUnconfirmed) },
		},
		{
			Label:  "Always",
			Detail: mark(config.CopyModeNativeSheetAlways, "Always auto-open on Alt+M copy"),
			Action: func() { a.setCopyModeNativeSheet(config.CopyModeNativeSheetAlways) },
		},
	}
	sel := 0
	switch cur {
	case config.CopyModeNativeSheetUnconfirmed:
		sel = 1
	case config.CopyModeNativeSheetAlways:
		sel = 2
	}
	a.setModal(&modal{
		Title:    "Copy Mode Native Sheet",
		Compact:  true,
		Hint:     "↑/↓ choose · Enter applies · Esc cancels",
		Items:    items,
		Selected: sel,
	})
}

func (a *App) setCopyModeNativeSheet(mode string) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if !config.ValidCopyModeNativeSheet(mode) {
		return
	}
	a.cfg.CopyModeNativeSheet = mode
	a.invalidate()
	a.refreshSettingsCopyModeNativeSheet()
	if a.cfg.FilePath != "" {
		if err := config.SaveCopyModeNativeSheet(a.cfg.FilePath, mode); err != nil {
			a.notify("Copy Mode Native Sheet: " + mode + " (could not save: " + err.Error() + ")")
			return
		}
		a.notifyConfigChanged()
	}
	a.notify("Copy Mode Native Sheet: " + mode)
}

func (a *App) openCopySheet(raw, source string, exitCopyOnClose bool) bool {
	if raw == "" {
		a.notify("Nothing selected or copied yet")
		return false
	}
	if source == "" {
		source = "Clipboard"
	}
	// Cancel any in-progress mouse gestures before temporarily disabling mouse
	// reporting so no stale drag survives when reporting turns back on.
	a.releaseTerminalMouseDrag()
	a.clearCopyModeDrags()
	a.termMouseSuppressed = 0
	a.drag = ""
	a.dragDivider = nil
	a.hoverDivider = nil
	a.hoverPaneAction = ""
	a.lastButtons = 0
	a.tabDrag = nil
	a.scrollDrag = nil
	a.hoverCommand, a.hoverHint = "", ""
	a.pressedCommand = ""
	a.terminalMenu = nil
	a.clearPluginPopover()

	rawLines, maxW := normalizeCopySheetLines(raw, a.cfg.TabSize)
	a.copySheet = &copySheetState{
		Raw:             raw,
		Source:          source,
		RawLines:        rawLines,
		MaxLineW:        maxW,
		Wrap:            true,
		ExitCopyOnClose: exitCopyOnClose,
		Dirty:           true,
		NeedsClear:      true,
	}
	a.applyMouseCapture()
	a.invalidate()
	return true
}

func (a *App) closeCopySheet(exitCopyMode bool) {
	if a.copySheet == nil {
		return
	}
	a.copySheet = nil
	a.copySheetAutoSeq++
	a.copySheetNeedSync = true
	if exitCopyMode && a.copyMode {
		a.resetCopyModeState()
	}
	a.applyMouseCapture()
	if a.screen != nil {
		a.screen.Clear()
	}
	a.invalidate()
}

func (a *App) openCopySheetCommand() {
	if a.copySheet != nil {
		a.closeCopySheet(a.copySheet.ExitCopyOnClose)
		return
	}
	if a.copyMode {
		if sel, src, ok := a.extractActiveCopySelection(); ok {
			a.openCopySheet(sel, src, true)
			return
		}
	}
	if a.focus == "terminal" && a.terminalActive != nil && a.terminalActive.selection.Active {
		if sel := extractTerminalSelection(a.terminalActive); sel != "" {
			a.openCopySheet(sel, "Terminal", false)
			return
		}
	}
	if a.focus == "editor" && !a.comparing() {
		if sel := editorNonEmptySelectedText(a.view()); sel != "" {
			a.openCopySheet(sel, "Editor", false)
			return
		}
	}
	if clip := a.clipboard.Internal(); clip != "" {
		a.openCopySheet(clip, "Clipboard", a.copyMode)
		return
	}
	a.notify("Nothing selected or copied yet")
}

// copySheetShortcut dispatches view.copySheet ahead of pane focus so Alt+C
// works consistently from Editor, Terminal, Diff, Preview, Problems, and Sidebars.
func (a *App) copySheetShortcut(e *tcell.EventKey, name string) bool {
	if a.bindings[name] != "view.copySheet" {
		return false
	}
	if a.prefix != "" && a.bindings[a.prefix+" "+name] != "" {
		return false
	}
	if a.focus == "terminal" && a.termPrefix != "" {
		seq := a.termPrefix + " " + name
		if a.bindings[seq] == "terminal.toggleShortcuts" || a.hasTerminalToggleShortcutPrefix(seq) {
			return false
		}
	}
	if a.copySheet == nil {
		if a.focus == "terminal" && a.activeTerminalShortcutsDisabled() {
			return false
		}
		if e.Key() == tcell.KeyRune && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 {
			return false
		}
		if a.modal != nil {
			return false
		}
	}
	a.prefix = ""
	a.termPrefix = ""
	a.execute("view.copySheet")
	return true
}

func (a *App) copySheetBodyHeight(h int) int {
	return max(1, h-1)
}

func (s *copySheetState) visiblePageEnd(start, w, bodyH int) int {
	n := len(s.VisualLines)
	if n == 0 || start >= n {
		return n
	}
	if start < 0 {
		start = 0
	}
	if bodyH < 1 {
		bodyH = 1
	}
	if !s.Wrap || bodyH < 2 {
		return min(n, start+bodyH)
	}
	usedMaxRows := 0
	emittedLine := false
	idx := start
	for idx < n {
		lineEnd := idx + 1
		for lineEnd < n && s.VisualLines[lineEnd].Wrapped {
			lineEnd++
		}
		counter := copySheetHostRowCounter{w: w, rows: 1}
		chunkEnd := idx
		for i := idx; i < lineEnd; i++ {
			next := counter
			next.advance(s.VisualLines[i].Text)
			if emittedLine && usedMaxRows+next.rows > bodyH {
				break
			}
			if !emittedLine && i > idx && next.rows > bodyH {
				break
			}
			counter = next
			chunkEnd = i + 1
		}
		if chunkEnd == idx {
			break
		}
		emittedLine = true
		usedMaxRows += counter.rows
		idx = chunkEnd
		if chunkEnd < lineEnd || usedMaxRows >= bodyH {
			break
		}
	}
	return idx
}

func (s *copySheetState) maxTop(w, bodyH int) int {
	n := len(s.VisualLines)
	if n == 0 {
		return 0
	}
	if bodyH < 1 {
		bodyH = 1
	}
	if !s.Wrap || bodyH < 2 {
		return max(0, n-bodyH)
	}
	// Each rendered visual chunk consumes at least 1 worst-case host row, so
	// visiblePageEnd(t) <= t+bodyH; the smallest start whose page reaches n
	// always lies in [max(0, n-bodyH), n-1].
	lo := max(0, n-bodyH)
	for t := lo; t < n; t++ {
		if s.visiblePageEnd(t, w, bodyH) >= n {
			return t
		}
	}
	return n - 1
}

func (s *copySheetState) nextPageTop(w, bodyH int) int {
	maxTop := s.maxTop(w, bodyH)
	if s.Top >= maxTop {
		return maxTop
	}
	pageEnd := s.visiblePageEnd(s.Top, w, bodyH)
	next := pageEnd - 1
	if next <= s.Top {
		next = s.Top + 1
	}
	return min(maxTop, next)
}

func (s *copySheetState) prevPageTop(w, bodyH int) int {
	if s.Top <= 0 {
		return 0
	}
	if bodyH < 1 {
		bodyH = 1
	}
	if !s.Wrap || bodyH < 2 {
		return max(0, s.Top-max(1, bodyH-1))
	}
	// Find the earliest start whose rendered page overlaps the current Top row
	// (matching nextPageTop's 1-chunk overlap), always moving up at least 1.
	target := min(len(s.VisualLines), s.Top+1)
	lo := max(0, s.Top-bodyH)
	for t := lo; t < s.Top; t++ {
		if s.visiblePageEnd(t, w, bodyH) >= target {
			return t
		}
	}
	return s.Top - 1
}

func (a *App) handleCopySheetKey(e *tcell.EventKey, name string) bool {
	s := a.copySheet
	if s == nil {
		return false
	}
	w, h := 0, 0
	if a.screen != nil {
		w, h = a.screen.Size()
	}
	if w > 0 && (s.VisualLines == nil || s.LastW != w || s.LastWrap != s.Wrap) {
		s.rebuildVisualLines(w)
	}
	bodyH := a.copySheetBodyHeight(h)
	maxTop := s.maxTop(w, bodyH)
	maxLeft := max(0, s.MaxLineW-w)

	if name == "escape" || name == "enter" || name == "q" ||
		a.bindings[name] == "view.copyMode" || a.bindings[name] == "view.copySheet" {
		a.closeCopySheet(s.ExitCopyOnClose)
		return true
	}
	if (name == "backspace" || name == "backspace2" || name == "b") && a.copyMode {
		a.closeCopySheet(false)
		return true
	}
	// Safely swallow Ctrl+C / Ctrl+Shift+C so browser users who miss a selection
	// never leak ^C to an embedded terminal or unexpectedly dismiss the sheet.
	if name == "ctrl+c" || name == "ctrl+shift+c" {
		return true
	}

	markChanged := func() {
		s.Dirty = true
		s.NeedsClear = true
		a.invalidate()
	}

	switch {
	case name == "up" || name == "k":
		if s.Top > 0 {
			s.Top--
			markChanged()
		}
	case name == "down" || name == "j":
		if s.Top < maxTop {
			s.Top++
			markChanged()
		}
	case name == "pageup" || name == "ctrl+u":
		next := s.prevPageTop(w, bodyH)
		if next != s.Top {
			s.Top = next
			markChanged()
		}
	case name == "pagedown" || name == "space" || name == "ctrl+d":
		next := s.nextPageTop(w, bodyH)
		if next != s.Top {
			s.Top = next
			markChanged()
		}
	case name == "home" || (name == "g" && e.Str() != "G"):
		if s.Top != 0 || s.Left != 0 {
			s.Top = 0
			s.Left = 0
			markChanged()
		}
	case name == "end" || name == "shift+g" || e.Str() == "G":
		if s.Top != maxTop {
			s.Top = maxTop
			markChanged()
		}
	case name == "left" || name == "h":
		if !s.Wrap && s.Left > 0 {
			s.Left = max(0, s.Left-8)
			markChanged()
		}
	case name == "right" || name == "l":
		if !s.Wrap && s.Left < maxLeft {
			s.Left = min(maxLeft, s.Left+8)
			markChanged()
		}
	case name == "w":
		s.Wrap = !s.Wrap
		s.Top = 0
		s.Left = 0
		s.VisualLines = nil
		markChanged()
	case name == "y":
		if support := a.osc52Capability(); support != osc52Unsupported && clipboard.CanOSC52(s.Raw) {
			a.emitOSC52(s.Raw, support)
		}
	}
	// Always consume every key while the sheet is open so nothing leaks into
	// editors, terminals, or dialogs underneath.
	return true
}

func sanitizeCopySheetControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || (r >= 0x80 && r <= 0x9f) {
			return ' '
		}
		return r
	}, s)
}

func writeCopySheetStyleSGR(b *strings.Builder, st tcell.Style) {
	b.WriteString("\x1b[0m")
	if fg := st.GetForeground(); fg.IsRGB() {
		r, g, bl := fg.RGB()
		fmt.Fprintf(b, "\x1b[38;2;%d;%d;%dm", r, g, bl)
	} else if fg.Valid() && fg != tcell.ColorReset {
		idx := fg & 0xffffff
		if idx < 8 {
			fmt.Fprintf(b, "\x1b[3%dm", idx)
		} else if idx < 256 {
			fmt.Fprintf(b, "\x1b[38;5;%dm", idx)
		}
	}
	if bg := st.GetBackground(); bg.IsRGB() {
		r, g, bl := bg.RGB()
		fmt.Fprintf(b, "\x1b[48;2;%d;%d;%dm", r, g, bl)
	} else if bg.Valid() && bg != tcell.ColorReset {
		idx := bg & 0xffffff
		if idx < 8 {
			fmt.Fprintf(b, "\x1b[4%dm", idx)
		} else if idx < 256 {
			fmt.Fprintf(b, "\x1b[48;5;%dm", idx)
		}
	}
	if st.HasBold() {
		b.WriteString("\x1b[1m")
	}
	if st.HasReverse() {
		b.WriteString("\x1b[7m")
	}
}

// copySheetHostRowCounter tracks a conservative upper bound on how many screen
// rows a wrapped logical line can occupy across host terminals with differing
// Unicode width tables (e.g. xterm.js default Unicode 6 vs Unicode 11/15, where
// multi-codepoint ZWJ emoji sequences may be rendered unjoined).
type copySheetHostRowCounter struct {
	w    int
	rows int
	col  int
}

func (c *copySheetHostRowCounter) advance(s string) {
	if c.w <= 0 || s == "" {
		return
	}
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		str := g.Str()
		if len(str) == 1 && str[0] < 0x80 {
			if c.col+1 > c.w {
				c.rows++
				c.col = 0
			}
			c.col++
			continue
		}
		if utf8.RuneCountInString(str) == 1 {
			gw := max(1, g.Width())
			if c.col > 0 && c.col+gw > c.w {
				c.rows++
				c.col = 0
			}
			c.col += gw
			continue
		}
		// Multi-rune cluster (ZWJ emoji, flags, skin-tone modifiers): estimate
		// width as if an older host terminal renders each non-zero-width rune
		// separately so emitting additional lines never scrolls line 0 off top.
		advanced := false
		for _, r := range str {
			if r == '\u200d' || r == '\ufe0e' || r == '\ufe0f' || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
				continue
			}
			rw := max(1, uniseg.StringWidth(string(r)))
			if c.col > 0 && c.col+rw > c.w {
				c.rows++
				c.col = 0
			}
			c.col += rw
			advanced = true
		}
		if !advanced {
			gw := max(1, g.Width())
			if c.col > 0 && c.col+gw > c.w {
				c.rows++
				c.col = 0
			}
			c.col += gw
		}
	}
}

// writeCopySheetFrameToTTY writes the Native Copy Sheet directly to the host
// TTY so wrapped logical lines rely on host-terminal soft wrapping (DECAWM,
// CSI ?7h) and relative CR+LF flow inside DECSTBM (CSI 1;bodyHr) rather than
// absolute per-line cursor row coordinates predicted by uniseg. That keeps
// xterm.js isWrapped=true on continuation rows and prevents blank gaps or
// overwritten continuation text when the host terminal's Unicode width table
// disagrees with Go's uniseg (such as xterm.js default Unicode 6).
func (a *App) writeCopySheetFrameToTTY(tty io.Writer, w, h, pageEnd int, footerBadge, footerText string, footerStyle, badgeStyle tcell.Style) error {
	s := a.copySheet
	if s == nil || tty == nil || w <= 0 || h <= 0 {
		return nil
	}
	bodyH := a.copySheetBodyHeight(h)
	pageEnd = max(s.Top, min(pageEnd, len(s.VisualLines)))

	var b strings.Builder
	b.Grow(w*h + 256)
	b.WriteString("\x1b[?2026h") // begin synchronized update
	b.WriteString("\x1b[?25l")   // hide cursor
	writeCopySheetStyleSGR(&b, a.workbenchStyle(a.base))
	b.WriteString("\x1b[2J\x1b[H") // clear screen with base style and home cursor

	if s.Wrap && bodyH >= 2 {
		fmt.Fprintf(&b, "\x1b[1;%dr", bodyH) // DECSTBM: protect footer row h
		b.WriteString("\x1b[1;1H")
		b.WriteString("\x1b[?7h") // enable DECAWM for true host-terminal soft wrap
		emittedLine := false
		for idx := s.Top; idx < pageEnd; {
			lineEnd := idx + 1
			for lineEnd < pageEnd && s.VisualLines[lineEnd].Wrapped {
				lineEnd++
			}
			if emittedLine {
				b.WriteString("\r\n")
			}
			for i := idx; i < lineEnd; i++ {
				b.WriteString(s.VisualLines[i].Text)
			}
			emittedLine = true
			idx = lineEnd
		}
		b.WriteString("\x1b[?7l") // restore DECAWM disabled for tcell
		b.WriteString("\x1b[r")   // restore full-screen scroll margins
	} else {
		b.WriteString("\x1b[?7l")
		for idx := s.Top; idx < pageEnd; idx++ {
			row := idx - s.Top
			line := sliceCopySheetColumns(s.VisualLines[idx].Text, s.Left, w)
			if line == "" {
				continue
			}
			fmt.Fprintf(&b, "\x1b[%d;1H", row+1)
			b.WriteString(line)
		}
	}

	if h >= 2 {
		fmt.Fprintf(&b, "\x1b[%d;1H", h)
		writeCopySheetStyleSGR(&b, a.workbenchStyle(footerStyle))
		b.WriteString("\x1b[2K")
		used := 0
		if bw := text.Width(footerBadge, 4); bw > 0 && bw < w {
			writeCopySheetStyleSGR(&b, a.workbenchStyle(badgeStyle))
			b.WriteString(footerBadge)
			writeCopySheetStyleSGR(&b, a.workbenchStyle(footerStyle))
			b.WriteByte(' ')
			used = bw + 1
		}
		if used < w && footerText != "" {
			fitted := fitLabel(sanitizeCopySheetControl(footerText), w-used)
			b.WriteString(fitted)
			used += text.Width(fitted, 4)
		}
		if used < w {
			b.WriteString(strings.Repeat(" ", w-used))
		}
	}

	b.WriteString("\x1b[0m")
	b.WriteString("\x1b[?2026l") // end synchronized update
	_, err := io.WriteString(tty, b.String())
	return err
}

// drawCopySheet renders the borderless full-screen Native Copy Sheet. When
// nothing changed since the previous frame, it emits zero bytes to keep any
// active browser text selection intact.
func (a *App) drawCopySheet(w, h int) {
	s := a.copySheet
	if s == nil || w <= 0 || h <= 0 {
		return
	}
	resized := s.LastW != w || s.LastH != h
	themeChanged := s.LastThemeSeq != a.themeSeq
	if !s.Dirty && !resized && !themeChanged && s.VisualLines != nil {
		// Emit zero bytes on background redraws (e.g. streaming terminal output
		// or timers) so the host browser's active text selection stays intact.
		return
	}
	if s.VisualLines == nil || s.LastW != w || s.LastWrap != s.Wrap {
		s.rebuildVisualLines(w)
	}
	bodyH := a.copySheetBodyHeight(h)
	maxTop := s.maxTop(w, bodyH)
	if s.Top > maxTop {
		s.Top = maxTop
	}
	if s.Top < 0 {
		s.Top = 0
	}
	pageEnd := s.visiblePageEnd(s.Top, w, bodyH)
	maxLeft := max(0, s.MaxLineW-w)
	if s.Left > maxLeft {
		s.Left = maxLeft
	}
	if s.Left < 0 {
		s.Left = 0
	}

	if s.NeedsClear || resized || themeChanged {
		a.screen.Clear()
	}
	a.screen.Fill(' ', a.base)
	a.screen.HideCursor()

	// Populate tcell's cell buffer so headless/detached screens and cell
	// inspections remain accurate alongside direct TTY soft-wrap rendering.
	for idx := s.Top; idx < pageEnd; idx++ {
		row := idx - s.Top
		if row >= bodyH {
			break
		}
		line := s.VisualLines[idx].Text
		if !s.Wrap && s.Left > 0 {
			line = sliceCopySheetColumns(line, s.Left, w)
		}
		if line != "" {
			a.put(0, row, w, line, a.base)
		}
	}

	// Bottom row (h-1): static footer bar (no ticking clock/dynamic text).
	footerStyle := a.chrome.Foreground(a.colors.muted)
	badgeStyle := a.chrome.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
	if a.usesTerminalPalette() {
		badgeStyle = a.chrome.Foreground(a.accent.GetForeground()).Reverse(true).Bold(true)
	}
	badge := " NATIVE COPY "
	textLine := ""
	if h >= 2 {
		y := h - 1
		a.fill(rect{0, y, w, 1}, footerStyle)
		bw := text.Width(badge, 4)
		x := 0
		if bw < w {
			a.put(0, y, bw, badge, badgeStyle)
			x = bw + 1
		}
		wrapLabel := "Wrap:On"
		if !s.Wrap {
			wrapLabel = "Wrap:Off"
		}
		meta := fmt.Sprintf("%s · %dL", sanitizeCopySheetControl(s.Source), len(s.RawLines))
		if s.Top > 0 || pageEnd < len(s.VisualLines) {
			meta += fmt.Sprintf(" (%d-%d/%d)", s.Top+1, pageEnd, len(s.VisualLines))
		}
		if s.Wrap && s.WrappedRows > 0 {
			meta += fmt.Sprintf(" · %s (%d wrapped)", wrapLabel, s.WrappedRows)
		} else if !s.Wrap && s.Left > 0 {
			meta += fmt.Sprintf(" · %s col %d", wrapLabel, s.Left+1)
		} else {
			meta += " · " + wrapLabel
		}
		backHint := "Esc/Enter Close"
		if s.ExitCopyOnClose && a.copyMode {
			backHint = "Esc/Enter Done · b Copy Mode"
		}
		controls := "Drag in browser & Copy · ↑/↓ Scroll · w Wrap · " + backHint
		if !s.Wrap {
			controls = "Drag in browser & Copy · ↑/↓/←/→ Scroll · w Wrap · " + backHint
		}
		textLine = meta + " · " + controls
		if x < w {
			a.put(x, y, w-x, fitLabel(textLine, w-x), footerStyle)
		}
	}

	if tty, ok := a.screen.Tty(); ok {
		if err := a.writeCopySheetFrameToTTY(tty, w, h, pageEnd, badge, textLine, footerStyle, badgeStyle); err == nil {
			a.copySheetNeedSync = true
		} else {
			a.screen.Show()
		}
	} else {
		a.screen.Show()
	}

	s.Dirty = false
	s.NeedsClear = false
	s.LastW = w
	s.LastH = h
	s.LastThemeSeq = a.themeSeq
}

func (a *App) maybeAutoOpenCopySheetImmediate(selected, source string) bool {
	if !a.copyMode || selected == "" || a.cfg.EffectiveCopyModeNativeSheet() != config.CopyModeNativeSheetAlways {
		return false
	}
	return a.openCopySheet(selected, source, true)
}

func (a *App) maybeAutoOpenCopySheetAfterWrite(selected, source string, seq uint64, originGen uint64, originScreen tcell.Screen, outcome clipboardWriteOutcome) {
	if selected == "" || a.cfg.EffectiveCopyModeNativeSheet() != config.CopyModeNativeSheetUnconfirmed {
		return
	}
	if outcome.clientConfirmed() {
		return
	}
	if !a.copyMode || seq != a.copySheetAutoSeq || a.clientGen != originGen || a.screen != originScreen {
		return
	}
	a.openCopySheet(selected, source, true)
}
