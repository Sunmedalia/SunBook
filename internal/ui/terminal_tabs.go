package ui

import (
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/gdamore/tcell/v3"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
)

const (
	maxTerminalDrainBytesPerTick = 128 * 1024
	compactTerminalNameMaxWidth  = 16
)

// Session callbacks retain their tab, so background shells keep receiving output
// and a late exit from a closed shell cannot affect its replacement.
type terminalTab struct {
	id                int
	session           *terminal.Session
	offset            int
	exited            bool
	exitCode          int
	exitErr           string
	closed            bool
	customName        string
	cwd               string
	agent             string
	agentName         string
	foreground        string
	unreadOutput      bool
	bell              bool
	pendingMore       bool
	shortcutsDisabled bool
	selectMode        bool
	selectCursor      termPos
	selection         termSelection
}

type scrollbackAnchor struct {
	valid   bool
	prevSB  int
	prevTop int
	idx     int
	ptr     *uv.Cell
}

func captureScrollbackAnchor(s *terminal.Session, offset int, selectionActive bool) scrollbackAnchor {
	if s == nil || s.VT == nil || s.AltScreen || (offset <= 0 && !selectionActive) {
		return scrollbackAnchor{}
	}
	sb := s.VT.Scrollback()
	if sb == nil {
		return scrollbackAnchor{}
	}
	lines := sb.Lines()
	prevSB := len(lines)
	if prevSB == 0 {
		return scrollbackAnchor{}
	}
	prevTop := prevSB - 1
	if offset > 0 {
		prevTop = max(0, min(prevSB-1, prevSB-offset))
	}
	a := scrollbackAnchor{
		valid:   true,
		prevSB:  prevSB,
		prevTop: prevTop,
		idx:     -1,
	}
	// Anchor on the newest non-empty scrollback line so eviction counts stay
	// exact as long as any pre-existing scrollback line survives.
	for i := prevSB - 1; i >= 0; i-- {
		if len(lines[i]) > 0 {
			a.idx = i
			a.ptr = unsafe.SliceData(lines[i])
			return a
		}
	}
	return a
}

func resolveScrollbackOffset(s *terminal.Session, offset int, a scrollbackAnchor) (newOffset, evicted int, exact bool) {
	if !a.valid || s == nil || s.VT == nil || s.AltScreen {
		return 0, 0, false
	}
	sb := s.VT.Scrollback()
	if sb == nil {
		return 0, 0, false
	}
	newLines := sb.Lines()
	newSB := len(newLines)
	if newSB == 0 {
		return 0, a.prevSB, a.prevSB == 0
	}
	if a.idx >= 0 && a.ptr != nil {
		for i := min(a.idx, newSB-1); i >= 0; i-- {
			if len(newLines[i]) > 0 && unsafe.SliceData(newLines[i]) == a.ptr {
				evicted = a.idx - i
				if offset <= 0 {
					return 0, evicted, true
				}
				newTop := a.prevTop - evicted
				if newTop < 0 {
					return newSB, evicted, true
				}
				return newSB - newTop, evicted, true
			}
		}
		// Anchor was evicted or scrollback was cleared: eviction count is a lower
		// bound only, so report exact=false so selections are cleared rather than shifted.
		if offset <= 0 {
			return 0, 0, false
		}
		return newSB, 0, false
	}
	// All pre-Feed scrollback lines were blank; exact only when buffer stayed below capacity.
	if newSB >= a.prevSB && newSB < sb.MaxLines() {
		if offset <= 0 {
			return 0, 0, true
		}
		return min(newSB, offset+(newSB-a.prevSB)), 0, true
	}
	if offset <= 0 {
		return 0, 0, false
	}
	return newSB, 0, false
}

func scrollbackAnchorUnchanged(s *terminal.Session, a scrollbackAnchor) bool {
	if s == nil || s.VT == nil || s.AltScreen {
		return true
	}
	sb := s.VT.Scrollback()
	if sb == nil {
		return !a.valid
	}
	lines := sb.Lines()
	if len(lines) < a.prevSB {
		return false
	}
	if !a.valid {
		return len(lines) < sb.MaxLines()
	}
	if a.idx >= 0 && a.ptr != nil {
		return a.idx < len(lines) && len(lines[a.idx]) > 0 && unsafe.SliceData(lines[a.idx]) == a.ptr
	}
	return len(lines) < sb.MaxLines()
}

func (tab *terminalTab) displayName(defaultShell string) string {
	if tab == nil {
		return filepath.Base(defaultShell)
	}
	if tab.customName != "" {
		return tab.customName
	}
	if tab.agentName != "" {
		return tab.agentName
	}
	shellBase := filepath.Base(defaultShell)
	if tab.session != nil && tab.session.Title != "" && !strings.EqualFold(tab.session.Title, shellBase) {
		return tab.session.Title
	}
	if tab.foreground != "" && !strings.EqualFold(tab.foreground, shellBase) {
		return tab.foreground
	}
	return shellBase
}

// abbreviateTerminalName keeps long shell titles concise in the panel header.
// Path-like titles (including "user@host:/path/to/dir") prefer their trailing
// directory segments so the project/folder stays recognizable instead of being
// cut off after the host prefix.
func abbreviateTerminalName(name string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	name = strings.TrimSpace(name)
	if text.Width(name, 4) <= maxWidth {
		return name
	}
	if isWindowsDrivePrefix(name) {
		return abbreviateTerminalPath(name, maxWidth)
	}
	if idx := strings.IndexByte(name, ':'); idx > 0 && idx < len(name)-1 {
		hostPart := strings.TrimSpace(name[:idx])
		pathPart := strings.TrimSpace(name[idx+1:])
		if !strings.ContainsAny(hostPart, " \t") && isTerminalPathLike(pathPart) {
			return abbreviateTerminalPath(pathPart, maxWidth)
		}
	}
	if isTerminalPathLike(name) {
		return abbreviateTerminalPath(name, maxWidth)
	}
	return fitLabel(name, maxWidth)
}

func isTerminalPathLike(s string) bool {
	if s == "" {
		return false
	}
	if isWindowsDrivePrefix(s) || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, `.\`) || strings.HasPrefix(s, `..\`) {
		return true
	}
	return !strings.ContainsAny(s, " \t") && (strings.Contains(s, "/") || strings.Contains(s, `\`))
}

func abbreviateTerminalPath(p string, maxWidth int) string {
	p = strings.TrimSpace(p)
	if text.Width(p, 4) <= maxWidth {
		return p
	}
	sep := "/"
	if strings.Contains(p, `\`) && !strings.Contains(p, "/") {
		sep = `\`
	}
	norm := strings.ReplaceAll(p, `\`, "/")
	trimmed := strings.TrimRight(norm, "/")
	if trimmed == "" {
		return sep
	}
	if trimmed == "~" {
		return "~"
	}
	if slash := strings.LastIndexByte(trimmed, '/'); slash >= 0 {
		base := trimmed[slash+1:]
		if base != "" {
			rest := trimmed[:slash]
			if prevSlash := strings.LastIndexByte(rest, '/'); prevSlash >= 0 {
				parent := rest[prevSlash+1:]
				if parent != "" {
					cand := parent + sep + base
					if text.Width(cand, 4) <= maxWidth {
						return cand
					}
				}
			} else if rest != "" && rest != "." {
				cand := rest + sep + base
				if text.Width(cand, 4) <= maxWidth {
					return cand
				}
			}
			return fitLabel(base, maxWidth)
		}
	}
	return fitLabel(trimmed, maxWidth)
}

func (a *App) terminalThemeColors() (fg, bg color.Color) {
	fgCol := a.base.GetForeground()
	bgCol := a.base.GetBackground()
	if !fgCol.Valid() || fgCol == tcell.ColorDefault {
		if a.terminalColors.Foreground.Valid() {
			fgCol = a.terminalColors.Foreground
		}
	}
	if !bgCol.Valid() || bgCol == tcell.ColorDefault {
		if a.terminalColors.Background.Valid() {
			bgCol = a.terminalColors.Background
		}
	}
	if fgCol.Valid() && fgCol != tcell.ColorDefault {
		r, g, b := fgCol.RGB()
		fg = color.RGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 0xff}
	} else {
		fg = color.White
	}
	if bgCol.Valid() && bgCol != tcell.ColorDefault {
		r, g, b := bgCol.RGB()
		bg = color.RGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 0xff}
	} else {
		bg = color.Black
	}
	return fg, bg
}

func (a *App) syncTerminalThemeColors() {
	fg, bg := a.terminalThemeColors()
	for _, tab := range a.terminals {
		if tab != nil && !tab.closed && tab.session != nil {
			tab.session.SetDefaultColors(fg, bg)
		}
	}
}

func (a *App) syncTerminalFocus() {
	var desired *terminal.Session
	if a.windowFocused && a.focus == "terminal" && a.panelVisible && a.panel == "Terminal" &&
		a.modal == nil && a.terminalMenu == nil && a.termFind == nil &&
		a.term != nil && !a.termExited {
		desired = a.term
	}
	if desired == a.termFocusedSession {
		return
	}
	if a.termFocusedSession != nil {
		a.termFocusedSession.Blur()
	}
	a.termFocusedSession = desired
	if desired != nil {
		desired.Focus()
	}
}

func (a *App) startSessionForTab(tab *terminalTab, dir string) (*terminal.Session, error) {
	return a.startSessionForTabInRect(tab, dir, a.panelRect)
}

func (a *App) startSessionForTabInRect(tab *terminalTab, dir string, r rect) (*terminal.Session, error) {
	if r.W <= 0 || r.H <= 0 {
		r = a.panelRect
	}
	fg, bg := a.terminalThemeColors()
	if dir == "" {
		dir = a.root
	} else {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			dir = a.root
		}
	}
	tab.cwd = dir

	var sessionRef *terminal.Session
	s, err := a.workspace().StartTerminalWithOptions(a.ctx, terminal.StartOptions{
		Shell:           a.effectiveShell(),
		Args:            a.cfg.ShellArgs,
		Dir:             dir,
		Width:           max(1, r.W),
		Height:          max(1, r.H),
		ScrollbackLines: a.cfg.TerminalScrollback,
		DefaultFG:       fg,
		DefaultBG:       bg,
		OnDataReady: func() {
			a.wakeTerminals()
		},
		OnExited: func(info terminal.ExitInfo) {
			a.post(func() {
				if tab.closed || tab.session != sessionRef {
					return
				}
				// Drain any final bytes buffered before exit so nothing is lost.
				for {
					data, more := tab.session.DrainOutput(maxTerminalDrainBytesPerTick)
					if len(data) > 0 {
						a.feedTerminalTab(tab, data)
					}
					if !more {
						break
					}
				}
				tab.exited = true
				tab.exitCode = info.Code
				if info.Err != nil {
					tab.exitErr = info.Err.Error()
				} else {
					tab.exitErr = ""
				}
				if a.terminalActive == tab {
					a.termExited = true
					if info.Err != nil {
						a.notify("Shell exited: " + info.Err.Error())
					} else {
						a.notify("Shell exited")
					}
				} else {
					tab.unreadOutput = true
				}
				a.syncTerminalFocus()
			})
		},
		OnBell: func() {
			// Invoked on the UI thread during Feed().
			if tab.closed || tab.session != sessionRef {
				return
			}
			if a.terminalActive != tab || !a.panelVisible || a.panel != "Terminal" {
				tab.bell = true
				if a.panelVisible && a.panel == "Terminal" {
					a.invalidate()
				}
			}
		},
		OnClipboard: func(copied string) {
			// Invoked on the UI thread during Feed().
			if tab.closed || tab.session != sessionRef || copied == "" {
				return
			}
			a.copyTerminalText(copied)
		},
	})
	if err != nil {
		return nil, err
	}
	sessionRef = s
	return s, nil
}

func (a *App) wakeTerminals() {
	if a.termWake == nil {
		return
	}
	select {
	case a.termWake <- struct{}{}:
	default:
	}
}

func (a *App) drainPendingTerminals() {
	tabs := append([]*terminalTab(nil), a.terminals...)
	for _, tab := range tabs {
		if tab == nil || tab.closed || tab.session == nil {
			continue
		}
		if tab.pendingMore || tab.session.HasPendingOutput() {
			a.drainTerminalTab(tab)
		}
	}
}

func (a *App) drainTerminalTab(tab *terminalTab) {
	if tab == nil || tab.closed || tab.session == nil {
		return
	}
	data, more := tab.session.DrainOutput(maxTerminalDrainBytesPerTick)
	if len(data) > 0 {
		a.feedTerminalTab(tab, data)
	}
	if more {
		tab.pendingMore = true
		a.wakeTerminals()
	} else {
		tab.pendingMore = false
	}
}

func (a *App) feedTerminalTab(tab *terminalTab, data []byte) {
	s := tab.session
	prevTitle := s.Title
	wasAlt := s.AltScreen
	active := a.terminalActive == tab
	offset := tab.offset
	if active {
		offset = a.termOffset
	}
	dragging := a.drag == "termSelect" && a.termSelectDrag.tab == tab
	trackSel := tab.selection.Active || dragging
	anchor := captureScrollbackAnchor(s, offset, trackSel || tab.selectMode)
	prevSB := terminalScrollbackLen(s)
	hasLiveSel := false
	liveLo, liveHi := 1, 0
	var prevLiveHash uint64
	if trackSel && s.VT != nil {
		selForHash := tab.selection
		selForHash.Active = true
		start, end := selForHash.ordered()
		liveLo = max(start.Row, prevSB)
		liveHi = min(end.Row, prevSB+s.VT.Height()-1)
		if liveLo <= liveHi {
			hasLiveSel = true
			prevLiveHash = hashTerminalSelectionRange(s, selForHash, liveLo, liveHi)
		}
	}

	s.Feed(data)

	if s.CWD != "" {
		tab.cwd = s.CWD
	}

	// Keep the user's viewport pinned to the lines they are reading even when
	// the scrollback buffer is full and evicts older lines.
	evicted := 0
	if s.AltScreen {
		offset = 0
		if !wasAlt {
			a.clearTerminalSelection(tab)
		}
		if tab.selectMode {
			tab.selectCursor = clampTerminalPos(s, tab.selectCursor)
		}
	} else {
		if wasAlt {
			a.clearTerminalSelection(tab)
			if tab.selectMode {
				tab.selectCursor = clampTerminalPos(s, tab.selectCursor)
			}
		}
		if offset > 0 || trackSel || tab.selectMode {
			var newOffset int
			var exact bool
			newOffset, evicted, exact = resolveScrollbackOffset(s, offset, anchor)
			if offset > 0 {
				offset = newOffset
			}
			if tab.selection.Active || (a.drag == "termSelect" && a.termSelectDrag.tab == tab) {
				if !anchor.valid {
					// Scrollback was empty before Feed; if it now hit capacity, eviction
					// may have shifted rows unpredictably, so clear the selection/drag.
					if sb := s.VT.Scrollback(); sb != nil && sb.Len() >= sb.MaxLines() {
						a.clearTerminalSelection(tab)
					}
				} else if !exact {
					// Eviction count cannot be determined exactly; clear selection/drag so
					// copy never returns overwritten new output.
					a.clearTerminalSelection(tab)
				} else if evicted > 0 {
					tab.selection.Anchor.Row -= evicted
					tab.selection.Head.Row -= evicted
					if a.drag == "termSelect" && a.termSelectDrag.tab == tab {
						a.termSelectDrag.anchorRow -= evicted
					}
					if tab.selection.Anchor.Row < 0 || tab.selection.Head.Row < 0 || (a.drag == "termSelect" && a.termSelectDrag.tab == tab && a.termSelectDrag.anchorRow < 0) {
						a.clearTerminalSelection(tab)
					}
				}
			}
			if tab.selectMode {
				if exact && evicted > 0 {
					tab.selectCursor.Row -= evicted
				}
				tab.selectCursor = clampTerminalPos(s, tab.selectCursor)
			}
		}
	}
	if tab.selection.Active || (a.drag == "termSelect" && a.termSelectDrag.tab == tab) {
		newSB := terminalScrollbackLen(s)
		if hasLiveSel {
			newLo := liveLo - evicted
			newHi := liveHi - evicted
			selForHash := tab.selection
			selForHash.Active = true
			if newLo < 0 || hashTerminalSelectionRange(s, selForHash, newLo, newHi) != prevLiveHash {
				// Child output overwrote cells inside the active selection or pending
				// drag anchor (e.g. an AltScreen in-place redraw or carriage-return
				// update); drop the stale selection and cancel any in-progress drag.
				a.clearTerminalSelection(tab)
			} else if tab.selection.Active && tab.selection.Validated {
				if newLo >= newSB {
					// Reuse the verified live hash without scanning a second time.
					tab.selection.ValidatedSeq = s.FeedSeq
					tab.selection.ValidatedSB = newSB
					tab.selection.ValidatedAlt = s.AltScreen
					tab.selection.LiveStart = newLo
					tab.selection.LiveEnd = newHi
					tab.selection.LiveHash = prevLiveHash
					if evicted > 0 || newSB != prevSB {
						tab.selection.ValidatedAnchor = captureScrollbackAnchor(s, 0, true)
					}
				} else {
					// Some or all selected live rows migrated into immutable scrollback;
					// narrow the tracked live range to any remaining live rows.
					a.recordTerminalSelectionValidation(tab)
				}
			}
		} else if tab.selection.Active && tab.selection.Validated {
			// Selection lies strictly in immutable scrollback: O(1), 0 B/op.
			tab.selection.ValidatedSeq = s.FeedSeq
			tab.selection.ValidatedAlt = s.AltScreen
			if evicted > 0 || newSB != prevSB {
				tab.selection.ValidatedSB = newSB
				tab.selection.ValidatedAnchor = captureScrollbackAnchor(s, 0, true)
			}
		}
	}
	tab.offset = offset
	visiblePane := a.paneForTerminalTab(tab)
	isVisible := visiblePane != nil && visiblePane.Kind == paneTerminal && !visiblePane.Hidden && !visiblePane.Collapsed && visiblePane.ActiveTerm == tab
	if isVisible {
		visiblePane.ScrollTop = max(0, terminalScrollbackLen(s)-offset)
	}
	if active {
		a.termOffset = offset
		a.termScrollTop = max(0, terminalScrollbackLen(s)-offset)
		if a.termFind != nil && a.termFind.Query != "" {
			a.scheduleTerminalFindRefresh()
		}
	} else if !isVisible {
		tab.unreadOutput = true
	}

	if a.panelVisible {
		if active || isVisible || prevTitle != s.Title || tab.bell {
			a.invalidate()
		}
	}
}

// setTerminalTabScrollbackSize updates a tab's VT scrollback capacity, bumping
// its validation sequence and shifting or clearing selections/drags affected by
// head-evicted history lines.
func (a *App) setTerminalTabScrollbackSize(tab *terminalTab, maxLines int) {
	if tab == nil || tab.closed || tab.session == nil || tab.session.VT == nil || maxLines <= 0 {
		return
	}
	s := tab.session
	prevSB := terminalScrollbackLen(s)
	s.SetScrollbackSize(maxLines)
	if s.AltScreen {
		if tab.selection.Active && tab.selection.Validated {
			tab.selection.ValidatedSeq = s.FeedSeq
		}
		return
	}
	newSB := terminalScrollbackLen(s)
	evicted := max(0, prevSB-newSB)
	if evicted > 0 {
		if tab.selection.Active || a.termSelectDrag.tab == tab {
			tab.selection.Anchor.Row -= evicted
			tab.selection.Head.Row -= evicted
			if a.termSelectDrag.tab == tab {
				a.termSelectDrag.anchorRow -= evicted
			}
			if tab.selection.Anchor.Row < 0 || tab.selection.Head.Row < 0 || (a.termSelectDrag.tab == tab && a.termSelectDrag.anchorRow < 0) {
				a.clearTerminalSelection(tab)
			} else if tab.selection.Active && tab.selection.Validated {
				a.recordTerminalSelectionValidation(tab)
			}
		}
		if tab.selectMode {
			tab.selectCursor.Row = max(0, tab.selectCursor.Row-evicted)
			tab.selectCursor = clampTerminalPos(s, tab.selectCursor)
		}
	} else if tab.selection.Active && tab.selection.Validated {
		tab.selection.ValidatedSeq = s.FeedSeq
	}
	offset := tab.offset
	if tab == a.terminalActive {
		offset = a.termOffset
	}
	if offset > newSB {
		offset = newSB
	}
	tab.offset = offset
	if p := a.paneForTerminalTab(tab); p != nil && p.Kind == paneTerminal && p.ActiveTerm == tab {
		p.ScrollTop = max(0, newSB-offset)
	}
	if tab == a.terminalActive {
		a.termOffset = offset
		a.termScrollTop = max(0, newSB-offset)
	}
}

func (a *App) newTerminal() {
	a.newTerminalInDir(a.root)
}

func (a *App) newTerminalInDir(dir string) {
	p := a.ensurePanelPane(paneTerminal)
	if p == nil {
		return
	}
	a.newTerminalInPane(p, dir)
}

func (a *App) newTerminalInPane(p *pane, dir string) {
	if p == nil || p.Kind != paneTerminal {
		p = a.ensurePanelPane(paneTerminal)
		if p == nil {
			return
		}
	}
	if !a.tryUnhidePane(p) {
		return
	}
	a.panelVisible, a.panel, a.focus = true, "Terminal", "terminal"
	a.activePaneID = p.ID
	a.layout()
	a.termSeq++
	tab := &terminalTab{id: a.termSeq, cwd: dir}
	s, err := a.startSessionForTabInRect(tab, dir, p.BodyRect)
	if err != nil {
		tab.closed = true
		a.showError(err)
		if len(p.Terms) == 0 && len(a.panelPanes()) > 1 {
			a.removePaneNode(p.ID)
		}
		if ed := a.activeEditorPane(); ed != nil {
			a.activePaneID = ed.ID
		}
		a.focus = a.activeEditorPaneFocus()
		a.syncLegacyMirrors()
		return
	}
	tab.session = s
	a.terminals = append(a.terminals, tab)
	p.Terms = append(p.Terms, tab)
	a.selectTerminalInPane(p, tab)
}

func (a *App) newTerminalInFileDir() {
	dir := a.root
	if v := a.view(); v != nil && v.Doc != nil && v.Doc.Path != "" {
		dir = a.pathDir(v.Doc.Path)
	}
	a.newTerminalInDir(dir)
}

func (a *App) restartTerminal(tab *terminalTab) {
	if tab == nil || tab.closed {
		a.newTerminal()
		return
	}
	old := tab.session
	dir := tab.cwd
	if dir == "" {
		dir = a.root
	}
	p := a.paneForTerminalTab(tab)
	if p == nil {
		p = a.ensurePanelPane(paneTerminal)
		if p == nil {
			return
		}
	} else if !a.tryUnhidePane(p) {
		return
	}
	a.panelVisible, a.panel, a.focus = true, "Terminal", "terminal"
	a.activePaneID = p.ID
	a.layout()
	s, err := a.startSessionForTabInRect(tab, dir, p.BodyRect)
	if err != nil {
		a.showError(err)
		return
	}
	if old != nil {
		if a.termFocusedSession == old {
			a.termFocusedSession = nil
		}
		a.reapTerminalAsync(old)
	}
	tab.session = s
	tab.exited = false
	tab.exitCode = 0
	tab.exitErr = ""
	tab.offset = 0
	tab.unreadOutput = false
	tab.bell = false
	tab.agent, tab.agentName, tab.foreground = "", "", ""
	tab.selectMode = false
	tab.selectCursor = termPos{}
	a.clearTerminalSelection(tab)
	if a.termMouseDrag.tab == tab {
		a.clearTerminalMouseDrag()
	}
	a.termFind = nil
	a.selectTerminal(tab)
	a.notify(fmt.Sprintf("Terminal %d restarted", tab.id))
}

func (a *App) clearTerminal() {
	tab := a.terminalActive
	if tab == nil || tab.session == nil {
		return
	}
	a.clearTerminalSelection(tab)
	tab.selectCursor = termPos{}
	a.termFind = nil
	tab.session.ClearScrollback()
	a.scrollTerminalToBottom()
	if !tab.exited && !tab.session.AltScreen && tab.session.IsShellIdle() {
		tab.session.Key(terminalKeyCtrlL())
	} else if tab.exited {
		tab.session.Feed([]byte("\x1b[2J\x1b[H"))
	}
	a.invalidate()
}

func (a *App) renameTerminal(tab *terminalTab) {
	if tab == nil || tab.closed {
		return
	}
	a.terminalMenu = nil
	a.prompt(fmt.Sprintf("Rename Terminal %d (blank for auto)", tab.id), tab.customName, func(name string) {
		if tab.closed {
			return
		}
		tab.customName = strings.TrimSpace(name)
		a.focus = "terminal"
		a.invalidate()
	})
}

func (a *App) selectTerminal(tab *terminalTab) {
	if tab == nil || tab.closed {
		return
	}
	p := a.paneForTerminalTab(tab)
	if p == nil {
		p = a.ensurePanelPane(paneTerminal)
		if p == nil {
			return
		}
	}
	a.selectTerminalInPane(p, tab)
}

func (a *App) reapTerminalAsync(s *terminal.Session) {
	if s == nil {
		return
	}
	done := s.CloseAsync()
	if a.closingTerminals == nil {
		a.closingTerminals = &sync.WaitGroup{}
	}
	wg := a.closingTerminals
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-done
	}()
}

// closeTerminalSession marks tab closed, removes it from all panel panes and
// a.terminals, clears active terminal mirrors if it was active, and reaps its PTY.
// Callers decide how pane layout, visibility, and focus should update afterwards.
func (a *App) closeTerminalSession(tab *terminalTab) (owner *pane, removedIdx int, removed bool) {
	if tab == nil {
		return nil, -1, false
	}
	a.termPrefix = ""
	if a.termMouseDrag.tab == tab {
		a.clearTerminalMouseDrag()
	}
	if a.termSelectDrag.tab == tab {
		a.clearTerminalSelectDrag()
	}
	tab.closed = true
	if a.termFocusedSession == tab.session {
		a.termFocusedSession = nil
	}
	owner = a.paneForTerminalTab(tab)
	for _, pp := range a.panelPanes() {
		a.removeTermFromPaneOnly(pp, tab)
	}
	removedIdx = -1
	for i, candidate := range a.terminals {
		if candidate != tab {
			continue
		}
		a.terminals = append(a.terminals[:i], a.terminals[i+1:]...)
		removedIdx = i
		removed = true
		break
	}
	if a.terminalActive == tab {
		a.terminalActive = nil
		a.term, a.termOffset, a.termExited, a.termScrollTop = nil, 0, false, 0
		a.termFind = nil
	}
	a.reapTerminalAsync(tab.session)
	a.notify(fmt.Sprintf("Terminal %d closed", tab.id))
	return owner, removedIdx, removed
}

func (a *App) removeTerminal(tab *terminalTab) {
	if tab == nil {
		return
	}
	owner, idx, removed := a.closeTerminalSession(tab)
	if !removed {
		a.syncLegacyMirrors()
		return
	}
	ownerRemoved := false
	ownerWasActive := owner != nil && a.activePaneID == owner.ID
	if owner != nil && owner.Kind == paneTerminal && len(owner.Terms) == 0 && len(a.panelPanes()) > 1 {
		ownerRemoved = a.removePaneNode(owner.ID)
	}
	if a.terminalActive == nil {
		if owner != nil && owner.Kind == paneTerminal && !ownerRemoved && a.findPane(owner.ID) != nil && len(owner.Terms) > 0 {
			a.selectTerminalInPane(owner, owner.ActiveTerm)
		} else if len(a.terminals) > 0 && a.panel == "Terminal" {
			a.selectTerminal(a.terminals[min(idx, len(a.terminals)-1)])
		} else if len(a.terminals) > 0 {
			// Keep a live fallback reference without stealing focus from Problems.
			next := a.terminals[min(idx, len(a.terminals)-1)]
			a.terminalActive = next
			a.term, a.termOffset, a.termExited = next.session, next.offset, next.exited
		} else {
			// If collapsing an extra terminal split leaves a visible Problems pane,
			// keep it visible and focus it rather than hiding the whole panel area.
			var survivingProblems *pane
			if ownerRemoved {
				for _, sp := range a.panelPanes() {
					if !sp.Hidden && sp.Kind == paneProblems {
						survivingProblems = sp
						break
					}
				}
			}
			if survivingProblems != nil {
				if ownerWasActive || a.findPane(a.activePaneID) == nil {
					a.setActivePane(survivingProblems)
				}
			} else if a.panel == "Terminal" {
				a.hidePanel()
			}
		}
	}
	a.syncLegacyMirrors()
	a.syncTerminalFocus()
}

func (a *App) closeTerminals() {
	a.termPrefix = ""
	a.clearTerminalMouseDrag()
	a.clearTerminalSelectDrag()
	a.terminalMenu = nil
	a.termFind = nil
	a.termFocusedSession = nil
	sessions := make([]*terminal.Session, 0, len(a.terminals))
	for _, tab := range a.terminals {
		tab.closed = true
		if tab.session != nil {
			sessions = append(sessions, tab.session)
		}
	}
	for _, p := range a.panelPanes() {
		p.Terms = nil
		p.ActiveTerm = nil
	}
	a.terminals, a.terminalActive = nil, nil
	a.term, a.termOffset, a.termExited, a.termScrollTop = nil, 0, false, 0

	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Add(1)
		go func(sess *terminal.Session) {
			defer wg.Done()
			sess.Close()
		}(s)
	}
	wg.Wait()
	if a.closingTerminals != nil {
		a.closingTerminals.Wait()
	}
}

func (a *App) chooseTerminal() {
	if a.terminalMenu != nil {
		a.terminalMenu = nil
		return
	}
	if len(a.terminals) == 0 {
		a.newTerminal()
		return
	}
	selected := 0
	for i, tab := range a.terminals {
		if tab == a.terminalActive {
			selected = i
		}
	}
	if !a.panelVisible {
		if a.ensurePanelPane(paneTerminal) == nil {
			return
		}
	}
	a.panelVisible, a.panel, a.focus = true, "Terminal", "terminal"
	a.scrollDrag, a.tabDrag = nil, nil
	a.dismissCompletion()
	a.terminalMenu = &terminalMenu{Selected: selected}
	a.refreshTerminalMetadata()
	a.syncTerminalFocus()
}

func (a *App) nextTerminal(dir int) {
	for i, tab := range a.terminals {
		if tab == a.terminalActive {
			a.selectTerminal(a.terminals[(i+len(a.terminals)+dir)%len(a.terminals)])
			return
		}
	}
	a.showTerminal()
}

type terminalMetaSnapshot struct {
	id   int
	meta terminal.MetadataSnapshot
}

func (a *App) snapshotTerminalsForInspection() []terminalMetaSnapshot {
	if len(a.terminals) == 0 {
		return nil
	}
	snaps := make([]terminalMetaSnapshot, 0, len(a.terminals))
	shell := a.effectiveShell()
	shellName := filepath.Base(shell)
	for _, tab := range a.terminals {
		if tab == nil || tab.closed || tab.exited {
			continue
		}
		meta := terminal.MetadataSnapshot{Shell: shellName}
		if tab.session != nil {
			meta = tab.session.SnapshotMetadata(shell)
		}
		snaps = append(snaps, terminalMetaSnapshot{id: tab.id, meta: meta})
	}
	return snaps
}

func inspectTerminals(snaps []terminalMetaSnapshot) map[int]terminal.Inspection {
	inspections := make(map[int]terminal.Inspection, len(snaps))
	for _, s := range snaps {
		inspections[s.id] = terminal.InspectSnapshot(s.meta)
	}
	return inspections
}

func (a *App) refreshTerminalMetadata() {
	if a.termInspecting || len(a.terminals) == 0 {
		return
	}
	snaps := a.snapshotTerminalsForInspection()
	if len(snaps) == 0 {
		return
	}
	a.termInspecting = true
	go func() {
		inspections := inspectTerminals(snaps)
		a.postQuiet(func() {
			a.termInspecting = false
			changed := false
			for _, tab := range a.terminals {
				if tab == nil || tab.closed || tab.exited {
					continue
				}
				insp, ok := inspections[tab.id]
				if !ok {
					continue
				}
				if tab.agent != insp.Agent || tab.agentName != insp.AgentName || tab.foreground != insp.Foreground {
					tab.agent = insp.Agent
					tab.agentName = insp.AgentName
					tab.foreground = insp.Foreground
					changed = true
				}
			}
			if changed && a.panelVisible && a.panel == "Terminal" {
				a.invalidate()
			}
		})
	}()
}

func (a *App) hasBackgroundTerminalAlert() bool {
	for _, tab := range a.terminals {
		if tab != nil && !tab.closed && tab != a.terminalActive && (tab.bell || tab.unreadOutput || tab.exited) {
			return true
		}
	}
	return false
}

func (a *App) activeTerminalShortcutsDisabled() bool {
	return a.terminalActive != nil && !a.terminalActive.closed && a.terminalActive.shortcutsDisabled
}

func (a *App) activeTerminalSelectMode() bool {
	return a.terminalActive != nil && !a.terminalActive.closed && a.terminalActive.selectMode
}

func (a *App) toggleTerminalShortcuts() {
	if a.terminalActive == nil || a.terminalActive.closed {
		a.notify("No active terminal session")
		return
	}
	a.terminalActive.shortcutsDisabled = !a.terminalActive.shortcutsDisabled
	a.panelVisible, a.panel, a.focus = true, "Terminal", "terminal"
	a.syncTerminalFocus()
	if a.terminalActive.shortcutsDisabled {
		a.notify("Terminal shortcuts disabled · all keys sent to shell (click Keys Off to re-enable)")
	} else {
		a.notify("Terminal shortcuts enabled")
	}
	a.invalidate()
}
