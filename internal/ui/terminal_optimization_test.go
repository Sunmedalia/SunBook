package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
)

func TestTerminalFullSGRHyperlinksAndCursorStyle(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	// Clear screen and write cells exercising Dim, StrikeThrough, Curly+colored underline, Conceal, OSC 8 URL, and DECSCUSR.
	seq := "\x1b[2J\x1b[H" +
		"\x1b[2mD\x1b[0m" +
		"\x1b[9mS\x1b[0m" +
		"\x1b[4:3;58:2::255:0:0mU\x1b[0m" +
		"\x1b[8mX\x1b[0m" +
		"\x1b]8;;https://example.com/doc\x07L\x1b]8;;\x07" +
		"\x1b[2 q" // Steady block cursor
	a.term.Feed([]byte(seq))
	a.draw()

	r := a.panelRect
	ch, st, _ := a.screen.Get(r.X, r.Y)
	if ch != "D" || st.GetAttributes()&tcell.AttrDim == 0 {
		t.Fatalf("Dim attribute missing: ch=%q attrs=%v", ch, st.GetAttributes())
	}
	ch, st, _ = a.screen.Get(r.X+1, r.Y)
	if ch != "S" || st.GetAttributes()&tcell.AttrStrikeThrough == 0 {
		t.Fatalf("StrikeThrough attribute missing: ch=%q attrs=%v", ch, st.GetAttributes())
	}
	ch, st, _ = a.screen.Get(r.X+2, r.Y)
	if ch != "U" || st.GetUnderlineStyle() != tcell.UnderlineStyleCurly || !st.GetUnderlineColor().Valid() {
		t.Fatalf("Curly/colored underline missing: ch=%q ul=%v col=%v", ch, st.GetUnderlineStyle(), st.GetUnderlineColor())
	}
	ch, _, _ = a.screen.Get(r.X+3, r.Y)
	if ch != " " {
		t.Fatalf("Conceal should render space, got %q", ch)
	}
	ch, st, _ = a.screen.Get(r.X+4, r.Y)
	_, gotURL := st.GetUrl()
	if ch != "L" || gotURL != "https://example.com/doc" {
		t.Fatalf("OSC 8 hyperlink missing: ch=%q url=%q", ch, gotURL)
	}
	if a.lastCursorStyle != tcell.CursorStyleSteadyBlock {
		t.Fatalf("expected steady block cursor in terminal, got %v", a.lastCursorStyle)
	}

	// Switching back to editor must restore steady bar cursor.
	a.toggleTerminal()
	a.draw()
	if a.focus != "editor" || a.lastCursorStyle != tcell.CursorStyleSteadyBar {
		t.Fatalf("editor focus did not restore steady bar cursor: focus=%q cursor=%v", a.focus, a.lastCursorStyle)
	}
}

func TestTerminalAltScreenWheelAndScrollbackIsolation(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	a.term.Feed([]byte(strings.Repeat("main line\r\n", 40)))
	a.draw()
	if a.term.VT.ScrollbackLen() == 0 {
		t.Fatal("expected non-empty main scrollback")
	}

	// Enter AltScreen: offset must clamp to 0 and wheel must not expose main scrollback.
	a.termOffset = 10
	a.term.Feed([]byte("\x1b[?1049h\x1b[2J\x1b[HALT_CONTENT"))
	a.draw()
	if !a.term.AltScreen || a.termOffset != 0 {
		t.Fatalf("alt screen did not reset scrollback offset: alt=%v offset=%d", a.term.AltScreen, a.termOffset)
	}
	r := a.panelRect
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.WheelUp, 0))
	a.draw()
	if a.termOffset != 0 {
		t.Fatalf("wheel up leaked main scrollback into alt screen: offset=%d", a.termOffset)
	}

	// Leave AltScreen: scrollback works normally again.
	a.term.Feed([]byte("\x1b[?1049l"))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.WheelUp, 0))
	if a.termOffset == 0 {
		t.Fatal("wheel up did not scroll main screen after leaving alt screen")
	}
}

func TestTerminalMouseSelectionScrollbarKeyboardAndPinOnRead(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	var lines strings.Builder
	for i := 1; i <= 50; i++ {
		lines.WriteString("token_alpha beta_word line\r\n")
	}
	a.term.Feed([]byte(lines.String()))
	a.draw()

	// Keyboard scrollback: Shift+PageUp scrolls up, Shift+End returns to bottom.
	a.key(tcell.NewEventKey(tcell.KeyPgUp, "", tcell.ModShift))
	if a.termOffset == 0 {
		t.Fatal("Shift+PgUp did not scroll terminal history")
	}
	beforeOffset := a.termOffset
	// New output arriving while scrolled up must keep the viewport pinned.
	a.feedTerminalTab(a.terminalActive, []byte("new_1\r\nnew_2\r\nnew_3\r\n"))
	if a.termOffset != beforeOffset+3 {
		t.Fatalf("scrollback was not pinned on output: before=%d after=%d", beforeOffset, a.termOffset)
	}

	// Dragging the terminal scrollbar moves termOffset smoothly.
	a.draw()
	var termBar *contentScrollbar
	for i := range a.scrollbars {
		if a.scrollbars[i].Kind == "terminal" {
			termBar = &a.scrollbars[i]
			break
		}
	}
	if termBar == nil {
		t.Fatal("expected terminal scrollbar when scrollback > 0")
	}
	a.mouse(tcell.NewEventMouse(termBar.X, termBar.Y, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(termBar.X, termBar.Y, 0, 0))
	if a.termOffset != a.term.VT.ScrollbackLen() {
		t.Fatalf("clicking top of terminal scrollbar did not scroll to top: offset=%d sb=%d", a.termOffset, a.term.VT.ScrollbackLen())
	}

	// Shift+End returns to bottom.
	a.key(tcell.NewEventKey(tcell.KeyEnd, "", tcell.ModShift))
	if a.termOffset != 0 {
		t.Fatalf("Shift+End did not return to bottom: offset=%d", a.termOffset)
	}

	// Double-click word selection and Ctrl+Shift+C copy.
	a.term.Feed([]byte("\x1b[2J\x1b[Hhello_world second_word"))
	a.draw()
	r := a.panelRect
	click(a, r.X+2, r.Y)
	click(a, r.X+2, r.Y)
	if !a.terminalActive.selection.Active {
		t.Fatal("double click did not activate terminal selection")
	}
	if got := extractTerminalSelection(a.terminalActive); got != "hello_world" {
		t.Fatalf("double click selected %q, want %q", got, "hello_world")
	}
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyRune, "C", tcell.ModCtrl|tcell.ModShift))
	if a.terminalActive.selection.Active {
		t.Fatal("Ctrl+Shift+C did not clear selection after copy")
	}
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "hello_world" {
		t.Fatalf("copied text mismatch: got %q, want %q", a.clipboard.Text, "hello_world")
	}

	// Drag char selection across columns.
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(r.X+12, r.Y, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(r.X+17, r.Y, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(r.X+17, r.Y, 0, 0))
	if got := extractTerminalSelection(a.terminalActive); got != "second" {
		t.Fatalf("drag selection = %q, want %q", got, "second")
	}
}

func TestTerminalFindOverlaySearchJumpCaseAndHighlight(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	a.term.Feed([]byte("FIRST Error: alpha\r\n" + strings.Repeat("filler line\r\n", 30) + "SECOND error: beta\r\n"))
	a.draw()

	a.openTerminalFind()
	a.draw()
	if a.termFind == nil {
		t.Fatal("terminal find did not open")
	}
	for _, ch := range "error" {
		a.key(tcell.NewEventKey(tcell.KeyRune, string(ch), 0))
	}
	if len(a.termFind.Matches) != 2 {
		t.Fatalf("expected 2 case-insensitive matches, got %d", len(a.termFind.Matches))
	}
	// Step to previous match in scrollback and verify viewport scrolled to reveal it.
	a.key(tcell.NewEventKey(tcell.KeyUp, "", 0))
	if a.termFind.Current != 0 || a.termOffset == 0 {
		t.Fatalf("expected jump to earlier scrollback match: current=%d offset=%d", a.termFind.Current, a.termOffset)
	}
	m := a.termFind.Matches[0]
	if matched, active := a.terminalFindHighlightAt(m.Row, m.StartCol); !matched || !active {
		t.Fatalf("expected active highlight at match: matched=%v active=%v", matched, active)
	}

	// Toggle case sensitivity with Alt+C -> only lowercase "error" remains.
	a.key(tcell.NewEventKey(tcell.KeyRune, "c", tcell.ModAlt))
	if !a.termFind.CaseSensitive || len(a.termFind.Matches) != 1 {
		t.Fatalf("Alt+C case toggle failed: case=%v matches=%d", a.termFind.CaseSensitive, len(a.termFind.Matches))
	}

	// Escape closes find overlay while preserving scroll offset.
	savedOffset := a.termOffset
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.termFind != nil || a.termOffset != savedOffset {
		t.Fatalf("Esc did not cleanly close terminal find: find=%v offset=%d want=%d", a.termFind, a.termOffset, savedOffset)
	}
}

func TestTerminalAltClickOpensFileAtLineColAndOSC7CWD(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	subDir := filepath.Join(a.root, "sub")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(subDir, "demo.go")
	content := "line1\nline2\nline3\nline4\nline5\nline6\nabcdefgh\n"
	if err := os.WriteFile(target, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	a.showTerminal()
	a.togglePanelMaximize()
	a.draw()
	if !a.panelMaximized {
		t.Fatal("panel did not maximize")
	}

	// Report OSC 7 CWD to sub/ and render relative path:line:col + Python traceback.
	a.feedTerminalTab(a.terminalActive, []byte("\x1b]7;file://"+subDir+"\x07\x1b[2J\x1b[Hdemo.go:7:4\r\nFile \"demo.go\", line 4\r\n"))
	a.draw()

	r := a.panelRect
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y, tcell.Button1, tcell.ModAlt))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y, 0, 0))
	if a.focus != "editor" || a.panelMaximized {
		t.Fatalf("Alt+Click did not focus editor and unmaximize panel: focus=%q max=%v", a.focus, a.panelMaximized)
	}
	if a.view().Doc.Path != target {
		t.Fatalf("opened %q, want %q", a.view().Doc.Path, target)
	}
	row, col := a.view().Doc.Buffer.Position(a.view().Head())
	if row != 6 || col != 3 {
		t.Fatalf("cursor at (%d,%d), want (6,3)", row, col)
	}

	// Verify Python traceback line parsing too.
	a.focus = "terminal"
	a.draw()
	r = a.panelRect
	a.mouse(tcell.NewEventMouse(r.X+8, r.Y+1, tcell.Button1, tcell.ModAlt))
	a.mouse(tcell.NewEventMouse(r.X+8, r.Y+1, 0, 0))
	row, _ = a.view().Doc.Buffer.Position(a.view().Head())
	if row != 3 {
		t.Fatalf("Python trace jump cursor row = %d, want 3", row)
	}
}

func TestTerminalSessionRenameBellExitedRestartClearAndMaximize(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	first := a.terminalActive
	first.customName = "build"

	// Create second terminal and trigger bell on background first terminal.
	a.newTerminal()
	second := a.terminalActive
	a.feedTerminalTab(first, []byte("\a"))
	if !first.bell || !a.hasBackgroundTerminalAlert() {
		t.Fatal("background bell did not set alert")
	}
	a.selectTerminal(first)
	if first.bell {
		t.Fatal("selecting terminal did not clear bell")
	}

	// Dropdown keyboard delete closes the highlighted session.
	a.chooseTerminal()
	a.draw()
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyRune, "d", 0))
	if !second.closed || len(a.terminals) != 1 {
		t.Fatal("pressing d in terminal dropdown did not close selected session")
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// Exit with non-zero status: clicking keeps output intact; Enter restarts in-place preserving ID and customName.
	first.session.Paste("exit 7\n")
	waitUpdates(t, a, func() bool { return first.exited })
	if first.exitCode != 7 {
		t.Fatalf("exitCode = %d, want 7", first.exitCode)
	}
	a.draw()
	r := a.panelRect
	click(a, r.X+2, r.Y+1)
	if a.terminalActive != first || !first.exited || len(a.terminals) != 1 {
		t.Fatal("clicking exited terminal must retain its output instead of opening a new tab")
	}
	oldSession := first.session
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.terminalActive != first || first.exited || first.session == oldSession || first.customName != "build" || first.id != 1 {
		t.Fatalf("in-place restart failed: exited=%v sameSession=%v name=%q id=%d", first.exited, first.session == oldSession, first.customName, first.id)
	}

	// Clear buffer resets scrollback and offset.
	first.session.Feed([]byte(strings.Repeat("clear me\r\n", 40)))
	a.termOffset = 10
	a.clearTerminal()
	if a.termOffset != 0 || first.session.VT.ScrollbackLen() != 0 {
		t.Fatalf("clearTerminal did not wipe scrollback: offset=%d sb=%d", a.termOffset, first.session.VT.ScrollbackLen())
	}

	// Maximize expands panel over editor area and restores cleanly.
	a.draw()
	normalH := a.panelRect.H
	a.togglePanelMaximize()
	a.draw()
	if !a.panelMaximized || a.panelRect.H <= normalH || a.editorArea.H != 0 {
		t.Fatalf("maximize failed: max=%v panelH=%d normalH=%d editorH=%d", a.panelMaximized, a.panelRect.H, normalH, a.editorArea.H)
	}
	a.togglePanelMaximize()
	a.draw()
	if a.panelMaximized || a.editorArea.H == 0 {
		t.Fatal("restore panel failed")
	}
}

func TestTerminalHeaderButtonsNoOverlapAcrossAllSizesAndStates(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.terminalActive.customName = "very-long-terminal-session-name-for-layout"
	a.terminalActive.selection = termSelection{Active: true, Anchor: termPos{0, 0}, Head: termPos{0, 4}}

	for _, icons := range []string{"nerd", "unicode"} {
		a.cfg.ActivityIcons = icons
		for _, dock := range []string{"bottom", "right"} {
			a.panelDock = dock
			for _, maximized := range []bool{false, true} {
				a.panelMaximized = maximized
				for _, size := range []vt.Coord{{X: 140, Y: 40}, {X: 110, Y: 32}, {X: 80, Y: 24}, {X: 60, Y: 14}, {X: 45, Y: 10}, {X: 24, Y: 7}} {
					mt.SetSize(size)
					a.screen.Sync()
					a.draw()
					w, h := a.screen.Size()
					for i, b := range a.buttons {
						if b.X < 0 || b.Y < 0 || b.X+b.W > w || b.Y >= h {
							t.Fatalf("button outside screen (icons=%s dock=%s max=%v size=%v): %+v", icons, dock, maximized, size, b)
						}
						for _, other := range a.buttons[:i] {
							if b.Y == other.Y && b.X < other.X+other.W && b.X+b.W > other.X {
								t.Fatalf("overlapping buttons (icons=%s dock=%s max=%v size=%v): %+v vs %+v", icons, dock, maximized, size, b, other)
							}
						}
					}
				}
			}
		}
	}
}
