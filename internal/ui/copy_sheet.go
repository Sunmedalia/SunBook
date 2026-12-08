package ui

import (
	"fmt"
	"strings"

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
			if r < 32 || r == 127 {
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
	m := a.modal
	if m == nil || m.Title != "Settings" {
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
	maxTop := max(0, len(s.VisualLines)-bodyH)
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
		step := max(1, bodyH-1)
		next := max(0, s.Top-step)
		if next != s.Top {
			s.Top = next
			markChanged()
		}
	case name == "pagedown" || name == "space" || name == "ctrl+d":
		step := max(1, bodyH-1)
		next := min(maxTop, s.Top+step)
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

// drawCopySheet renders the borderless full-screen Native Copy Sheet and
// reports whether the screen buffer actually changed and needs Show().
func (a *App) drawCopySheet(w, h int) bool {
	s := a.copySheet
	if s == nil || w <= 0 || h <= 0 {
		return false
	}
	resized := s.LastW != w || s.LastH != h
	themeChanged := s.LastThemeSeq != a.themeSeq
	if !s.Dirty && !resized && !themeChanged && s.VisualLines != nil {
		// Emit zero bytes on background redraws (e.g. streaming terminal output
		// or timers) so the host browser's active text selection stays intact.
		return false
	}
	if s.VisualLines == nil || s.LastW != w || s.LastWrap != s.Wrap {
		s.rebuildVisualLines(w)
	}
	bodyH := a.copySheetBodyHeight(h)
	maxTop := max(0, len(s.VisualLines)-bodyH)
	if s.Top > maxTop {
		s.Top = maxTop
	}
	if s.Top < 0 {
		s.Top = 0
	}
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

	// Rows 0 .. bodyH-1: pure content starting strictly at X=0 with zero borders,
	// gutters, sidebars, or scrollbars so browser drag-select captures clean text.
	for row := 0; row < bodyH; row++ {
		idx := s.Top + row
		if idx >= len(s.VisualLines) {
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
	if h >= 2 {
		footerStyle := a.chrome.Foreground(a.colors.muted)
		badgeStyle := a.chrome.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
		if a.usesTerminalPalette() {
			badgeStyle = a.chrome.Foreground(a.accent.GetForeground()).Reverse(true).Bold(true)
		}
		y := h - 1
		a.fill(rect{0, y, w, 1}, footerStyle)
		badge := " NATIVE COPY "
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
		meta := fmt.Sprintf("%s · %dL", s.Source, len(s.RawLines))
		if len(s.VisualLines) > bodyH {
			endRow := min(len(s.VisualLines), s.Top+bodyH)
			meta += fmt.Sprintf(" (%d-%d/%d)", s.Top+1, endRow, len(s.VisualLines))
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
		textLine := meta + " · " + controls
		if x < w {
			a.put(x, y, w-x, fitLabel(textLine, w-x), footerStyle)
		}
	}

	s.Dirty = false
	s.NeedsClear = false
	s.LastW = w
	s.LastH = h
	s.LastThemeSeq = a.themeSeq
	return true
}

func (a *App) maybeAutoOpenCopySheetImmediate(selected, source string) bool {
	if !a.copyMode || selected == "" || a.cfg.EffectiveCopyModeNativeSheet() != config.CopyModeNativeSheetAlways {
		return false
	}
	return a.openCopySheet(selected, source, true)
}

func (a *App) maybeAutoOpenCopySheetAfterWrite(selected, source string, seq uint64, originGen uint64, originScreen tcell.Screen, systemOK bool, sent osc52Support) {
	if selected == "" || a.cfg.EffectiveCopyModeNativeSheet() != config.CopyModeNativeSheetUnconfirmed {
		return
	}
	if systemOK || sent == osc52Confirmed {
		return
	}
	if !a.copyMode || seq != a.copySheetAutoSeq || a.clientGen != originGen || a.screen != originScreen {
		return
	}
	a.openCopySheet(selected, source, true)
}
