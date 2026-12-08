package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/lsp"
)

func TestTerminalFullSGRHyperlinksAndCursorStyle(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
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
	a.cfg.Shell = testShell()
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
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	attachRecordingBackend(t, a, a.terminalActive)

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
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	attachRecordingBackend(t, a, a.terminalActive)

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
	a.cfg.Shell = testShell()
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
	attachRecordingBackend(t, a, a.terminalActive)
	if !a.panelMaximized {
		t.Fatal("panel did not maximize")
	}

	// Report OSC 7 CWD to sub/ and render relative path:line:col + Python traceback.
	a.feedTerminalTab(a.terminalActive, []byte("\x1b]7;"+lsp.URI(subDir)+"\x07\x1b[2J\x1b[Hdemo.go:7:4\r\nFile \"demo.go\", line 4\r\n"))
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
	a.cfg.Shell = testShell()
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
	waitWindowsShellReady(t, a, first)
	exitCmd := "exit 7\n"
	if runtime.GOOS == "windows" {
		exitCmd = "exit 7\r"
	}
	first.session.Paste(exitCmd)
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
	a.cfg.Shell = testShell()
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

func TestTerminalDrainContinuationDoesNotDeadlockWhenUpdatesFull(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh python3 burst test")
	}
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	tab := a.terminalActive

	// Emit >200 KiB from the PTY so a single 128 KiB drain leaves more buffered bytes.
	tab.session.Paste("python3 -c 'import sys; sys.stdout.write(\"A\"*200000 + \"\\nDRAIN_END\\n\")'\n")
	deadline := time.After(4 * time.Second)
	for !tab.session.HasPendingOutput() {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for PTY output")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	// Let the PTY buffer accumulate more than one drain slice.
	time.Sleep(80 * time.Millisecond)

	// Fill a.updates completely to simulate saturated producers.
	for len(a.updates) < cap(a.updates) {
		a.updates <- func() {}
	}

	// Drain directly on the UI goroutine: must NOT block/deadlock on full a.updates.
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.drainTerminalTab(tab)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("drainTerminalTab deadlocked when a.updates was full")
	}

	// Clear dummy queue entries and drain remaining output via termWake/drainPendingTerminals.
	for len(a.updates) > 0 {
		<-a.updates
	}
	waitDeadline := time.After(4 * time.Second)
	for !strings.Contains(tab.session.VT.String(), "DRAIN_END") {
		select {
		case <-a.termWake:
			a.drainPendingTerminals()
		case u := <-a.updates:
			u()
		case <-waitDeadline:
			t.Fatal("failed to finish draining remaining terminal output")
		}
	}
}

func TestTerminalAsyncPasteCancelledOnSessionSwitchOrRestart(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	first := a.terminalActive
	a.newTerminal()
	second := a.terminalActive
	a.selectTerminal(first)
	for len(a.updates) > 0 {
		(<-a.updates)()
	}

	// 1. Switch from first to second while clipboard read is in flight.
	a.clipboard.SetInternal("echo WRONG_TARGET_SWITCH\n")
	a.message = ""
	a.readClipboard()
	a.selectTerminal(second)
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Paste cancelled") })
	time.Sleep(80 * time.Millisecond)
	for len(a.updates) > 0 {
		(<-a.updates)()
	}
	if strings.Contains(second.session.VT.String(), "WRONG_TARGET_SWITCH") {
		t.Fatal("async paste leaked into newly switched terminal session")
	}

	// 2. Restart active terminal while clipboard read is in flight.
	a.clipboard.SetInternal("echo WRONG_TARGET_RESTART\n")
	a.message = ""
	a.readClipboard()
	a.restartTerminal(second)
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Paste cancelled") })
	time.Sleep(80 * time.Millisecond)
	for len(a.updates) > 0 {
		(<-a.updates)()
	}
	if strings.Contains(second.session.VT.String(), "WRONG_TARGET_RESTART") {
		t.Fatal("async paste leaked into restarted terminal session")
	}
}

func TestTerminalScrollbarDoesNotObscureLastColumnOrCursor(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	if a.panelScrollRect.W != 1 || a.term.VT.Width() != a.panelRect.W {
		t.Fatalf("expected dedicated scrollbar column and matching PTY width: scroll=%+v panel=%+v vtW=%d", a.panelScrollRect, a.panelRect, a.term.VT.Width())
	}
	w := a.term.VT.Width()
	// Populate scrollback and fill an entire visible line all the way to the rightmost VT column.
	fullLine := strings.Repeat("a", w-1) + "Z"
	a.term.Feed([]byte(strings.Repeat("scroll line\r\n", 40) + "\x1b[2J\x1b[H" + fullLine))
	a.draw()

	// Verify VT holds 'Z' in its last column and the screen renders 'Z' right there,
	// while the scrollbar occupies its own column immediately to the right.
	cell := a.term.VT.CellAt(w-1, 0)
	if cell == nil || cell.Content != "Z" {
		t.Fatalf("VT last column missing Z: %+v", cell)
	}
	ch, _, _ := a.screen.Get(a.panelRect.X+w-1, a.panelRect.Y)
	if ch != "Z" {
		t.Fatalf("scrollbar obscured VT last column: got %q, want %q", ch, "Z")
	}
	sbCh, _, _ := a.screen.Get(a.panelScrollRect.X, a.panelScrollRect.Y)
	if sbCh != "│" && sbCh != "▐" {
		t.Fatalf("expected scrollbar glyph in dedicated track, got %q", sbCh)
	}
}

func TestTerminalRightClickUsesButtonSecondaryAndForwardsCorrectly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh stty mouse test")
	}
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	a.term.Feed([]byte("\x1b[2J\x1b[Hcopy_target rest"))
	a.draw()
	r := a.panelRect

	// Select "copy_target" via double-click.
	click(a, r.X+2, r.Y)
	click(a, r.X+2, r.Y)
	if !a.terminalActive.selection.Active {
		t.Fatal("double-click did not select word")
	}

	// Middle click (ButtonMiddle) must NOT trigger right-click copy.
	a.message = ""
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y, tcell.ButtonMiddle, 0))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y, 0, 0))
	if !a.terminalActive.selection.Active {
		t.Fatal("middle click unexpectedly triggered right-click copy")
	}

	// Right click (ButtonSecondary) copies selection and clears it.
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y, tcell.ButtonSecondary, 0))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y, 0, 0))
	if a.terminalActive.selection.Active {
		t.Fatal("ButtonSecondary right click did not copy and clear selection")
	}
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "copy_target" {
		t.Fatalf("right click copied %q, want %q", a.clipboard.Text, "copy_target")
	}

	// Child mouse reporting: ButtonSecondary -> SGR right button (2), ButtonMiddle -> middle (1).
	a.term.Paste("stty raw -echo; printf 'MOUSE_%s\\n' READY; dd bs=1 count=18 2>/dev/null | od -An -tx1; stty sane\n")
	waitUpdates(t, a, func() bool { return strings.Contains(a.term.VT.String(), "MOUSE_READY") })
	a.term.Feed([]byte("\x1b[?1000h\x1b[?1006h"))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonSecondary, 0))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, 0, 0))
	waitUpdates(t, a, func() bool {
		out := strings.Join(strings.Fields(a.term.VT.String()), " ")
		// "\x1b[<2;3;2M" = 1b 5b 3c 32 3b 33 3b 32 4d and release "...6d"
		return strings.Contains(out, "1b 5b 3c 32 3b 33 3b 32 4d") && strings.Contains(out, "1b 5b 3c 32 3b 33 3b 32 6d")
	})
}

func TestTerminalScrollbackAnchorStableAtMaxCapacity(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	// Use a small scrollback cap to exercise full-buffer eviction deterministically.
	a.term.VT.SetScrollbackSize(10)
	var initLines strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&initLines, "HIST_%02d\r\n", i)
	}
	a.feedTerminalTab(a.terminalActive, []byte(initLines.String()))
	if a.term.VT.ScrollbackLen() != 10 {
		t.Fatalf("expected full scrollback of 10, got %d", a.term.VT.ScrollbackLen())
	}

	// Pin viewport top at scrollback index 6 (offset = 10 - 6 = 4).
	a.termOffset = 4
	a.terminalActive.offset = 4
	wantTop := snapshotTerminalLine(a.term, 6).Text
	if wantTop == "" {
		t.Fatal("expected non-empty line at scrollback index 6")
	}

	// Append 1 line while scrollback is full: line 0 evicts, target moves to index 5, offset must become 5.
	a.feedTerminalTab(a.terminalActive, []byte("HIST_30\r\n"))
	viewTop := a.term.VT.ScrollbackLen() - a.termOffset
	if got := snapshotTerminalLine(a.term, viewTop).Text; got != wantTop {
		t.Fatalf("viewport jumped after 1 full-buffer line: got %q at row %d, want %q", got, viewTop, wantTop)
	}

	// Append 3 more lines: viewport must remain pinned on the exact same line.
	a.feedTerminalTab(a.terminalActive, []byte("HIST_31\r\nHIST_32\r\nHIST_33\r\n"))
	viewTop = a.term.VT.ScrollbackLen() - a.termOffset
	if got := snapshotTerminalLine(a.term, viewTop).Text; got != wantTop {
		t.Fatalf("viewport jumped after 3 more lines: got %q at row %d, want %q", got, viewTop, wantTop)
	}

	// Append 20 more lines to evict the anchored line completely: offset must clamp to oldest row (0).
	var burst strings.Builder
	for i := 34; i < 54; i++ {
		fmt.Fprintf(&burst, "HIST_%02d\r\n", i)
	}
	a.feedTerminalTab(a.terminalActive, []byte(burst.String()))
	if a.termOffset != a.term.VT.ScrollbackLen() {
		t.Fatalf("evicted anchor did not clamp to oldest visible line: offset=%d sb=%d", a.termOffset, a.term.VT.ScrollbackLen())
	}
}

func TestTerminalFindCaseInsensitiveUnicodeByteLengthChange(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	// '\u212a' (Kelvin Sign 'K', 3 UTF-8 bytes) folds to 'k' (1 byte).
	// '\u0130' (Latin Capital I With Dot Above 'İ', 2 UTF-8 bytes) folds to "i\u0307" (3 bytes).
	a.term.Feed([]byte("\x1b[2J\x1b[H\u212aX\r\n\u0130X\r\n"))
	a.draw()

	a.openTerminalFind()
	a.insertTerminalFind("x")
	if len(a.termFind.Matches) != 2 {
		t.Fatalf("expected 2 matches for 'x', got %d: %+v", len(a.termFind.Matches), a.termFind.Matches)
	}
	for i, m := range a.termFind.Matches {
		if m.StartCol != 1 || m.EndCol != 1 {
			t.Fatalf("match %d highlighted wrong columns (%d..%d), want (1..1) for 'X'", i, m.StartCol, m.EndCol)
		}
	}

	// Searching 'k' must match '\u212a' at col 0.
	a.termFind.Query, a.termFind.Cursor = "", 0
	a.insertTerminalFind("k")
	if len(a.termFind.Matches) != 1 || a.termFind.Matches[0].StartCol != 0 || a.termFind.Matches[0].EndCol != 0 {
		t.Fatalf("expected 'k' to match Kelvin sign at col 0..0, got %+v", a.termFind.Matches)
	}
}

func TestTerminalSelectionClearedWhenEvictionCountUnknown(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	// Fill a 5-line scrollback buffer with distinct lines ending in "5".
	a.term.VT.SetScrollbackSize(5)
	var initLines strings.Builder
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&initLines, "%d\r\n", i)
	}
	a.feedTerminalTab(a.terminalActive, []byte(initLines.String()))
	if a.term.VT.ScrollbackLen() != 5 {
		t.Fatalf("expected 5 scrollback lines, got %d", a.term.VT.ScrollbackLen())
	}

	// Scroll to top (anchor at row 0) and select text on row 4 (the newest scrollback row).
	a.termOffset = 5
	a.terminalActive.offset = 5
	origText := snapshotTerminalLine(a.term, 4).Text
	a.terminalActive.selection = termSelection{
		Active: true,
		Anchor: termPos{Row: 4, Col: 0},
		Head:   termPos{Row: 4, Col: max(0, len(origText)-1)},
	}
	if got := extractTerminalSelection(a.terminalActive); got != origText {
		t.Fatalf("initial selection = %q, want %q", got, origText)
	}

	// Exact 1-line eviction shifts selection cleanly from row 4 to row 3, preserving exact text.
	a.feedTerminalTab(a.terminalActive, []byte("next_one\r\n"))
	if !a.terminalActive.selection.Active {
		t.Fatal("exact 1-line eviction unexpectedly cleared still-present selection")
	}
	if got := extractTerminalSelection(a.terminalActive); got != origText {
		t.Fatalf("selection after 1-line eviction = %q, want %q", got, origText)
	}

	// Replace the entire 5-line scrollback in one batch (anchor evicted -> exact count unknown).
	var replace strings.Builder
	for i := 0; i < 15; i++ {
		fmt.Fprintf(&replace, "new_line_%d\r\n", i)
	}
	a.feedTerminalTab(a.terminalActive, []byte(replace.String()))
	if a.terminalActive.selection.Active {
		t.Fatalf("selection remained active with overwritten text %q after full eviction", extractTerminalSelection(a.terminalActive))
	}
	if a.copyTerminalSelection() {
		t.Fatal("copyTerminalSelection should not copy anything after selection cleared")
	}
}

func TestTerminalFindHighlightsWideCharacters(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	a.term.Feed([]byte("\x1b[2J\x1b[H中X\r\na中X\r\n😀X\r\n"))
	a.draw()

	// Search single CJK wide character "中": primary cell must be highlighted on screen.
	a.openTerminalFind()
	a.insertTerminalFind("中")
	if len(a.termFind.Matches) != 2 {
		t.Fatalf("expected 2 matches for '中', got %d: %+v", len(a.termFind.Matches), a.termFind.Matches)
	}
	if m0 := a.termFind.Matches[0]; m0.StartCol != 0 || m0.EndCol != 1 {
		t.Fatalf("row 0 '中' match cols = %d..%d, want 0..1", m0.StartCol, m0.EndCol)
	}
	if m1 := a.termFind.Matches[1]; m1.StartCol != 1 || m1.EndCol != 2 {
		t.Fatalf("row 1 'a中X' match cols = %d..%d, want 1..2", m1.StartCol, m1.EndCol)
	}

	// Draw and verify the primary cell of "中" on row 0 actually receives highlight styling.
	a.termFind.Current = 0
	a.draw()
	r := a.panelRect
	ch, st, _ := a.screen.Get(r.X, r.Y)
	if ch != "中" || st.GetBackground() != a.colors.warning {
		t.Fatalf("primary cell of '中' was not highlighted: ch=%q bg=%v want=%v", ch, st.GetBackground(), a.colors.warning)
	}

	// Search trailing ASCII "X" after wide char: must land on col 2 (not col 1).
	a.termFind.Query, a.termFind.Cursor = "", 0
	a.insertTerminalFind("x")
	if len(a.termFind.Matches) != 3 || a.termFind.Matches[0].StartCol != 2 || a.termFind.Matches[0].EndCol != 2 {
		t.Fatalf("unexpected matches for 'x' after wide chars: %+v", a.termFind.Matches)
	}

	// Search wide Emoji "😀": must cover cols 0..1.
	a.termFind.Query, a.termFind.Cursor = "", 0
	a.insertTerminalFind("😀")
	if len(a.termFind.Matches) != 1 || a.termFind.Matches[0].StartCol != 0 || a.termFind.Matches[0].EndCol != 1 {
		t.Fatalf("emoji match cols = %+v, want 0..1", a.termFind.Matches)
	}
}

func BenchmarkTerminalFindNoMatch10KASCII(b *testing.B) {
	a, _ := testApp(b)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	var logData strings.Builder
	for i := 0; i < 10050; i++ {
		fmt.Fprintf(&logData, "2026-12-03T12:00:00Z INFO worker=%02d processed request id=%06d latency=1.2ms\r\n", i%16, i)
	}
	a.term.Feed([]byte(logData.String()))
	a.openTerminalFind()
	a.termFind.Query = "nonexistent_needle_xyz"

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		a.refreshTerminalFind(false)
	}
}

func TestTerminalPasteButtonAppearsAfterCopy(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	waitWindowsShellReady(t, a, a.terminalActive)

	findButton := func(id string) *button {
		a.draw()
		for i := range a.buttons {
			if a.buttons[i].Command == id {
				return &a.buttons[i]
			}
		}
		return nil
	}
	if findButton("terminal.paste") != nil {
		t.Fatal("paste button shown before anything was copied")
	}

	const marker = "pastemarker7f3q"
	a.term.Feed([]byte("\x1b[2J\x1b[H" + marker + " other"))
	a.draw()
	r := a.panelRect
	click(a, r.X+2, r.Y)
	click(a, r.X+2, r.Y)
	if findButton("terminal.copy") == nil || findButton("terminal.paste") != nil {
		t.Fatal("expected Copy (not Paste) while a selection is active")
	}
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyRune, "C", tcell.ModCtrl|tcell.ModShift))
	// The clipboard write is asynchronous: Paste must not be offered until it
	// has completed, or an immediate click could read the previous contents.
	if findButton("terminal.paste") != nil {
		t.Fatal("paste button shown before the clipboard write completed")
	}
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	b := findButton("terminal.paste")
	if b == nil {
		t.Fatal("paste button missing after copy")
	}
	if b.rect.Y != a.panelRect.Y-1 || b.rect.X < a.panelRect.X+a.panelRect.W/2 {
		t.Fatalf("paste button not in the panel's top-right header: %+v panel=%+v", b.rect, a.panelRect)
	}

	// While terminal Find is open, paste would go into the search query, so the
	// button is hidden.
	a.openTerminalFind()
	if findButton("terminal.paste") != nil {
		t.Fatal("paste button shown while terminal Find is open")
	}
	a.closeTerminalFind()

	// Clicking Paste must deliver the copied text to the shell, which echoes it.
	a.term.Feed([]byte("\x1b[2J\x1b[H"))
	if strings.Contains(a.term.VT.String(), marker) {
		t.Fatal("screen still shows the marker before pasting")
	}
	b = findButton("terminal.paste")
	if b == nil {
		t.Fatal("paste button missing after closing Find")
	}
	a.message = ""
	a.focus = "editor"
	click(a, b.rect.X+1, b.rect.Y)
	if a.focus != "terminal" {
		t.Fatalf("clicking paste did not focus terminal: %q", a.focus)
	}
	waitUpdates(t, a, func() bool {
		if strings.Contains(a.message, "cancelled") {
			t.Fatalf("paste was cancelled: %q", a.message)
		}
		return strings.Contains(a.term.VT.String(), marker)
	})
}

func TestExplorerSidebarHeaderHasNoTitle(t *testing.T) {
	a, _ := testApp(t)
	a.showSidebar("Explorer")
	a.draw()
	r := a.sideRect
	var row strings.Builder
	for x := r.X; x < r.X+r.W; x++ {
		ch, _, _ := a.screen.Get(x, r.Y)
		row.WriteString(ch)
	}
	if strings.Contains(strings.ToUpper(row.String()), "EXPLORER") {
		t.Fatalf("explorer header still shows title: %q", row.String())
	}
}

func TestTerminalPasteButtonHiddenUntilLatestCopyCompletes(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	hasPaste := func() bool {
		a.draw()
		for _, b := range a.buttons {
			if b.Command == "terminal.paste" {
				return true
			}
		}
		return false
	}
	copyWord := func(word string) {
		a.term.Feed([]byte("\x1b[2J\x1b[H" + word + " other"))
		a.draw()
		r := a.panelRect
		a.clickTime = time.Time{}
		click(a, r.X+2, r.Y)
		click(a, r.X+2, r.Y)
		if got := extractTerminalSelection(a.terminalActive); got != word {
			t.Fatalf("selected %q, want %q", got, word)
		}
		a.key(tcell.NewEventKey(tcell.KeyRune, "C", tcell.ModCtrl|tcell.ModShift))
	}

	// First copy completes: Paste is offered.
	a.message = ""
	copyWord("first_value")
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if !hasPaste() {
		t.Fatal("paste button missing after first copy completed")
	}

	// Second copy: Paste must disappear until this newer write has finished,
	// even though the first copy already enabled it.
	a.message = ""
	copyWord("second_value")
	if hasPaste() {
		t.Fatal("paste button still offered while the second copy is in flight")
	}

	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if !hasPaste() {
		t.Fatal("paste button missing after second copy completed")
	}
	if got := a.clipboard.Text; got != "second_value" {
		t.Fatalf("clipboard = %q, want second_value", got)
	}
}

func TestTerminalPasteUsesLatestOfOverlappingCopies(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix clipboard helper mock test")
	}
	// Use a private system clipboard through the same helpers as the app.
	bin := t.TempDir()
	systemClipboard := filepath.Join(bin, "clipboard")
	t.Setenv("SUNBOOK_TEST_CLIPBOARD", systemClipboard)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("WAYLAND_DISPLAY", "sunbook-test")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CLIENT", "")
	write := "#!/bin/sh\ncat > \"$SUNBOOK_TEST_CLIPBOARD\"\n"
	read := "#!/bin/sh\ncat \"$SUNBOOK_TEST_CLIPBOARD\"\n"
	for name, script := range map[string]string{
		"pbcopy": write, "pbpaste": read, "wl-copy": write, "wl-paste": read,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}

	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()

	const latest = "second_value"
	for _, value := range []string{"first_value", latest} {
		a.term.Feed([]byte("\x1b[2J\x1b[H" + value))
		row := terminalScrollbackLen(a.term)
		a.terminalActive.selection = termSelection{
			Active: true,
			Anchor: termPos{Row: row},
			Head:   termPos{Row: row, Col: len(value) - 1},
		}
		if !a.copyTerminalSelection() {
			t.Fatalf("failed to copy %q", value)
		}
	}

	a.message = ""
	waitUpdates(t, a, func() bool { return a.message == "Copied" })
	if a.termPasteReady {
		t.Fatal("the first copy completion made Paste available")
	}
	a.message = ""
	waitUpdates(t, a, func() bool { return a.message == "Copied" })
	if !a.termPasteReady {
		t.Fatal("Paste unavailable after both copies finished")
	}
	data, err := os.ReadFile(systemClipboard)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != latest {
		t.Fatalf("system clipboard = %q, want %q", data, latest)
	}

	a.term.Feed([]byte("\x1b[2J\x1b[H"))
	if strings.Contains(a.term.VT.String(), latest) {
		t.Fatal("screen still shows the copied text before pasting")
	}
	clickCommand(t, a, "terminal.paste")
	waitUpdates(t, a, func() bool { return strings.Contains(a.term.VT.String(), latest) })
}
