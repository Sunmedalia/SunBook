package ui

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/text"
)

func TestTerminalSelectModeCopiesFromAltScreenMouseReportingAgent(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	hasButton := func(cmd string) bool {
		a.draw()
		for _, b := range a.buttons {
			if b.Command == cmd {
				return true
			}
		}
		return false
	}

	// Normal shell without mouse reporting does not clutter the header with Select.
	if hasButton("terminal.selectMode") {
		t.Fatal("Select button should stay hidden when child mouse reporting is inactive")
	}

	// Simulate a fullscreen mouse-reporting agent like pi: AltScreen + SGR all-motion mouse.
	a.feedTerminalTab(a.terminalActive, []byte(
		"\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1004h\x1b[?1006h\x1b[2J\x1b[H"+
			"Pi Agent response:\r\n"+
			"hello_pi_token 中文内容\r\n"+
			"second_line_value\r\n",
	))
	a.draw()
	if !a.term.AltScreen || !a.term.MouseReporting {
		t.Fatalf("expected AltScreen + MouseReporting, got alt=%v mouse=%v", a.term.AltScreen, a.term.MouseReporting)
	}
	if !hasButton("terminal.selectMode") {
		t.Fatal("Select button missing when agent enables mouse reporting")
	}

	// Also verify Keys Off works harmoniously with Select Mode.
	clickCommand(t, a, "terminal.toggleShortcuts")
	if !a.activeTerminalShortcutsDisabled() {
		t.Fatal("expected Keys Off to be enabled")
	}

	// Click Select button in header -> enters Select Mode even while Keys Off is active.
	clickCommand(t, a, "terminal.selectMode")
	a.draw()
	if !a.activeTerminalSelectMode() {
		t.Fatal("clicking Select button did not enter Select Mode")
	}

	_, h := a.screen.Size()
	var statusRow strings.Builder
	for x := 0; x < a.panelHeaderRect.X+a.panelHeaderRect.W; x++ {
		ch, _, _ := a.screen.Get(x, h-1)
		statusRow.WriteString(ch)
	}
	if !strings.Contains(statusRow.String(), "TERMINAL (SELECT · KEYS OFF)") {
		t.Fatalf("status bar missing Select + Keys Off badge: %q", statusRow.String())
	}

	// Double-click selects word cleanly despite child MouseReporting.
	r := a.panelRect
	a.clickTime = time.Time{}
	click(a, r.X+2, r.Y+1)
	click(a, r.X+2, r.Y+1)
	if !a.terminalActive.selection.Active {
		t.Fatal("double-click in Select Mode did not create SunBook selection")
	}
	if got := extractTerminalSelection(a.terminalActive); got != "hello_pi_token" {
		t.Fatalf("double-click in Select Mode selected %q, want %q", got, "hello_pi_token")
	}
	if !hasButton("terminal.copy") {
		t.Fatal("Copy button missing while selection is active in Select Mode")
	}

	// Clicking Copy copies selection, clears it, exits Select Mode, and preserves Keys Off.
	a.message = ""
	clickCommand(t, a, "terminal.copy")
	if a.terminalActive.selection.Active || a.activeTerminalSelectMode() {
		t.Fatalf("Copy did not clear selection and exit Select Mode: sel=%v mode=%v", a.terminalActive.selection.Active, a.activeTerminalSelectMode())
	}
	if !a.activeTerminalShortcutsDisabled() {
		t.Fatal("exiting Select Mode unexpectedly turned off Keys Off")
	}
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "hello_pi_token" {
		t.Fatalf("clipboard = %q, want %q", a.clipboard.Text, "hello_pi_token")
	}

	// Re-enable shortcuts and verify Ctrl+Shift+C with no selection in mouse-reporting mode enters Select Mode.
	clickCommand(t, a, "terminal.toggleShortcuts")
	a.key(tcell.NewEventKey(tcell.KeyRune, "C", tcell.ModCtrl|tcell.ModShift))
	if !a.activeTerminalSelectMode() {
		t.Fatal("Ctrl+Shift+C with no selection in mouse-reporting app did not enter Select Mode")
	}

	// Drag across CJK wide characters (starting on trailing half of '中') highlights and copies full glyphs.
	a.clickTime = time.Time{}
	// "hello_pi_token " is 15 cols; '中' is cols 15..16, '文' is cols 17..18.
	a.mouse(tcell.NewEventMouse(r.X+16, r.Y+1, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(r.X+18, r.Y+1, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(r.X+18, r.Y+1, 0, 0))
	a.draw()
	ch, st, _ := a.screen.Get(r.X+15, r.Y+1)
	if ch != "中" || st.GetBackground() != a.colors.selection {
		t.Fatalf("primary cell of selected CJK char not highlighted: ch=%q bg=%v want=%v", ch, st.GetBackground(), a.colors.selection)
	}
	if got := extractTerminalSelection(a.terminalActive); got != "中文" {
		t.Fatalf("drag selection across CJK = %q, want %q", got, "中文")
	}

	// Right-click copies and exits Select Mode, and releasing right-click must NOT send a stray release to child.
	a.message = ""
	a.mouse(tcell.NewEventMouse(r.X+16, r.Y+1, tcell.ButtonSecondary, 0))
	a.mouse(tcell.NewEventMouse(r.X+16, r.Y+1, 0, 0))
	if a.activeTerminalSelectMode() || a.drag != "" || a.termMouseButtons != 0 {
		t.Fatalf("right-click copy did not cleanly reset state: select=%v drag=%q btns=%v", a.activeTerminalSelectMode(), a.drag, a.termMouseButtons)
	}
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "中文" {
		t.Fatalf("right-click copied %q, want %q", a.clipboard.Text, "中文")
	}
}

func TestTerminalSelectModeWheelScrollsAltScreenAndDoesNotLeakStrayRelease(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	// Capture 11 bytes: one WheelUp SGR sequence "\x1b[<64;3;2M" (10 bytes) followed immediately
	// by sentinel 'Z' (0x5a). Any stray right-click release from exiting Select Mode would appear
	// before 'Z' and fail the check.
	a.term.Paste("stty raw -echo; printf 'SW_%s\\n' RDY; dd bs=1 count=11 2>/dev/null | od -An -tx1; stty sane\n")
	waitUpdates(t, a, func() bool { return strings.Contains(a.term.VT.String(), "SW_RDY") })
	a.feedTerminalTab(a.terminalActive, []byte("\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[2J\x1b[Hselect_me_word\r\n"))
	a.draw()

	clickCommand(t, a, "terminal.selectMode")
	r := a.panelRect

	// Select a word, then scroll mouse wheel in AltScreen: must forward wheel to child and clear selection,
	// while keeping Select Mode active.
	a.clickTime = time.Time{}
	click(a, r.X+2, r.Y)
	click(a, r.X+2, r.Y)
	if !a.terminalActive.selection.Active {
		t.Fatal("expected active selection before wheel")
	}
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.WheelUp, 0))
	if !a.activeTerminalSelectMode() || a.terminalActive.selection.Active {
		t.Fatalf("AltScreen wheel in Select Mode: selectMode=%v selActive=%v", a.activeTerminalSelectMode(), a.terminalActive.selection.Active)
	}

	// Re-select and right-click copy + release: must exit Select Mode and send zero stray release bytes.
	a.clickTime = time.Time{}
	click(a, r.X+2, r.Y)
	click(a, r.X+2, r.Y)
	a.message = ""
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y, tcell.ButtonSecondary, 0))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y, 0, 0))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "select_me_word" {
		t.Fatalf("right-click copied %q, want %q", a.clipboard.Text, "select_me_word")
	}

	// Now send sentinel 'Z' to live terminal; od prints the hex onto the active AltScreen.
	a.key(tcell.NewEventKey(tcell.KeyRune, "Z", 0))
	waitUpdates(t, a, func() bool {
		out := strings.Join(strings.Fields(a.term.VT.String()), " ")
		// "\x1b[<64;3;2M" + "Z" = 1b 5b 3c 36 34 3b 33 3b 32 4d 5a
		return strings.Contains(out, "1b 5b 3c 36 34 3b 33 3b 32 4d 5a")
	})
}

func TestTerminalSelectModeKeyboardScrollbackInMainScreen(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	var lines strings.Builder
	lines.WriteString("OLDEST_SCROLLBACK_TARGET\r\n")
	for range 40 {
		lines.WriteString("middle_filler_line\r\n")
	}
	a.feedTerminalTab(a.terminalActive, []byte(lines.String()))
	a.draw()
	if a.term.VT.ScrollbackLen() == 0 {
		t.Fatal("expected non-empty scrollback")
	}

	a.execute("terminal.selectMode")
	// Jump to oldest scrollback row with 'g' -> viewport scrolls up to reveal row 0.
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", 0))
	if a.termOffset != a.term.VT.ScrollbackLen() {
		t.Fatalf("g in MainScreen did not scroll to top: offset=%d sb=%d", a.termOffset, a.term.VT.ScrollbackLen())
	}
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyRune, "y", 0))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "OLDEST_SCROLLBACK_TARGET" {
		t.Fatalf("copied scrollback line = %q, want %q", a.clipboard.Text, "OLDEST_SCROLLBACK_TARGET")
	}
}

func TestTerminalSelectModeKeyboardNavigationAndCopy(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	a.feedTerminalTab(a.terminalActive, []byte(
		"\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[2J\x1b[H"+
			"alpha beta gamma\r\n"+
			"中文 测试\r\n"+
			"final_line_output",
	))
	a.draw()

	// Enter Select Mode via command.
	a.execute("terminal.selectMode")
	if !a.activeTerminalSelectMode() {
		t.Fatal("terminal.selectMode command did not activate Select Mode")
	}

	// Jump to top with 'g', step to next word 'w' -> lands on "beta", start char selection 'v', move right 3 chars -> "beta".
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", 0))
	if a.terminalActive.selectCursor != (termPos{Row: 0, Col: 0}) {
		t.Fatalf("g cursor = %+v, want {0,0}", a.terminalActive.selectCursor)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "w", 0))
	if a.terminalActive.selectCursor != (termPos{Row: 0, Col: 6}) {
		t.Fatalf("w cursor = %+v, want {0,6}", a.terminalActive.selectCursor)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "v", 0))
	for range 3 {
		a.key(tcell.NewEventKey(tcell.KeyRight, "", 0))
	}
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.activeTerminalSelectMode() {
		t.Fatal("Enter copy did not exit Select Mode")
	}
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "beta" {
		t.Fatalf("keyboard char copy = %q, want %q", a.clipboard.Text, "beta")
	}

	// Re-enter Select Mode, navigate to row 1 (CJK wide chars), press 'y' with no selection -> copies whole line.
	a.execute("terminal.selectMode")
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", 0))
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	// Pressing Right once from col 0 ('中', width 2) should step directly to col 2 ('文').
	a.key(tcell.NewEventKey(tcell.KeyRight, "", 0))
	if a.terminalActive.selectCursor != (termPos{Row: 1, Col: 2}) {
		t.Fatalf("right over CJK char landed at %+v, want {1,2}", a.terminalActive.selectCursor)
	}
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyRune, "y", 0))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "中文 测试" {
		t.Fatalf("line copy = %q, want %q", a.clipboard.Text, "中文 测试")
	}

	// Re-enter Select Mode, select lines 0..1 with 'V' + 'j', copy with Ctrl+C.
	a.execute("terminal.selectMode")
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", 0))
	a.key(tcell.NewEventKey(tcell.KeyRune, "V", tcell.ModShift))
	a.key(tcell.NewEventKey(tcell.KeyRune, "j", 0))
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "alpha beta gamma\n中文 测试" {
		t.Fatalf("line-mode selection copy = %q, want %q", a.clipboard.Text, "alpha beta gamma\n中文 测试")
	}

	// Esc exits Select Mode without copying.
	a.execute("terminal.selectMode")
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.activeTerminalSelectMode() {
		t.Fatal("Esc did not exit Select Mode")
	}
}

func TestTerminalCopyVisibleOutputCommand(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	a.feedTerminalTab(a.terminalActive, []byte(
		"\x1b[?1049h\x1b[2J\x1b[H\r\n" +
			"  line one   \r\n" +
			"line two\r\n\r\n",
	))
	a.draw()

	a.message = ""
	a.execute("terminal.copyScreen")
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "  line one\nline two" {
		t.Fatalf("copyScreen = %q, want %q", a.clipboard.Text, "  line one\nline two")
	}
	if !a.termPasteReady {
		t.Fatal("copyScreen did not mark termPasteReady")
	}
}

func TestTerminalChildMouseDragClampsAndReleasesOutsidePanel(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	// Capture 3 SGR mouse events (press + clamped drag + release) in raw hex.
	// "\x1b[<0;3;2M" (9 bytes) + "\x1b[<32;1;1M" (10 bytes) + "\x1b[<0;1;1m" (9 bytes) = 28 bytes.
	a.term.Paste("stty raw -echo; printf 'DRAG_%s\\n' RDY; dd bs=1 count=28 2>/dev/null | od -An -tx1; stty sane\n")
	waitUpdates(t, a, func() bool { return strings.Contains(a.term.VT.String(), "DRAG_RDY") })
	a.term.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h"))

	r := a.panelRect
	// Press inside terminal at (2, 1) -> 1-based (3, 2).
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonPrimary, 0))
	if a.drag != "termMouse" || a.termMouseButtons != tcell.ButtonPrimary {
		t.Fatalf("expected active termMouse drag, got drag=%q btns=%v", a.drag, a.termMouseButtons)
	}
	// Drag OUTSIDE panel (above header and left of panel) -> must clamp to (0, 0) => 1-based (1, 1).
	a.mouse(tcell.NewEventMouse(max(0, r.X-3), max(0, r.Y-2), tcell.ButtonPrimary, 0))
	// Release OUTSIDE panel -> must still deliver MouseReleaseEvent at clamped (1, 1) and clear drag.
	a.mouse(tcell.NewEventMouse(max(0, r.X-3), max(0, r.Y-2), 0, 0))
	if a.drag != "" || a.termMouseButtons != 0 {
		t.Fatalf("release outside panel did not end termMouse drag: drag=%q btns=%v", a.drag, a.termMouseButtons)
	}

	waitUpdates(t, a, func() bool {
		out := strings.Join(strings.Fields(a.term.VT.String()), " ")
		// \x1b[<0;3;2M = 1b 5b 3c 30 3b 33 3b 32 4d
		// \x1b[<32;1;1M = 1b 5b 3c 33 32 3b 31 3b 31 4d
		// \x1b[<0;1;1m = 1b 5b 3c 30 3b 31 3b 31 6d
		return strings.Contains(out, "1b 5b 3c 30 3b 33 3b 32 4d") &&
			strings.Contains(out, "1b 5b 3c 33 32 3b 31 3b 31 4d") &&
			strings.Contains(out, "1b 5b 3c 30 3b 31 3b 31 6d")
	})
}

func TestTerminalWheelFollowedByMoveDoesNotSendBogusClick(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	// "\x1b[<64;3;2M" (10 bytes) + "\x1b[<35;4;2M" (10 bytes) = 20 bytes.
	a.term.Paste("stty raw -echo; printf 'WHL_%s\\n' RDY; dd bs=1 count=20 2>/dev/null | od -An -tx1; stty sane\n")
	waitUpdates(t, a, func() bool { return strings.Contains(a.term.VT.String(), "WHL_RDY") })
	a.term.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h"))

	r := a.panelRect
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.WheelUp, 0))
	a.mouse(tcell.NewEventMouse(r.X+3, r.Y+1, 0, 0))

	waitUpdates(t, a, func() bool {
		out := strings.Join(strings.Fields(a.term.VT.String()), " ")
		// WheelUp: \x1b[<64;3;2M = 1b 5b 3c 36 34 3b 33 3b 32 4d
		// Hover:   \x1b[<35;4;2M = 1b 5b 3c 33 35 3b 34 3b 32 4d
		// Must NOT emit bogus click \x1b[<3;4;2M (1b 5b 3c 33 3b 34 3b 32 4d).
		if strings.Contains(out, "1b 5b 3c 33 3b 34 3b 32 4d") {
			t.Fatalf("bogus MouseClickEvent(MouseNone) emitted after wheel scroll: %s", out)
		}
		return strings.Contains(out, "1b 5b 3c 36 34 3b 33 3b 32 4d") &&
			strings.Contains(out, "1b 5b 3c 33 35 3b 34 3b 32 4d")
	})
}

func TestTerminalOSC52CopyEnablesPasteButtonAndSyncsClipboard(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	const want = "copied from pi via osc52"
	encoded := base64.StdEncoding.EncodeToString([]byte(want))
	a.message = ""
	a.feedTerminalTab(a.terminalActive, []byte("\x1b]52;c;"+encoded+"\x07"))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != want {
		t.Fatalf("clipboard = %q, want %q", a.clipboard.Text, want)
	}
	if !a.termPasteReady {
		t.Fatal("OSC 52 copy did not enable terminal Paste button")
	}
}

func TestTerminalSelectButtonLayoutAcrossSizesDocksAndIcons(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.terminalActive.customName = "pi-agent-session-long-name"
	a.term.Feed([]byte("\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h"))

	for _, mode := range []string{"nerd", "unicode", "ascii"} {
		off := a.actionLabelForMode(mode, "terminal.selectMode", "Select", true)
		on := a.actionLabelForMode(mode, "terminal.selectMode", "Select On", true)
		if off == "" || on == "" {
			t.Fatalf("empty compact select icon in mode %s: off=%q on=%q", mode, off, on)
		}
		if text.Width(off, 4) != text.Width(on, 4) {
			t.Fatalf("compact select icon widths differ in mode %s: off=%q (%d) on=%q (%d)", mode, off, text.Width(off, 4), on, text.Width(on, 4))
		}
	}

	for _, size := range []vt.Coord{{X: 140, Y: 40}, {X: 110, Y: 32}, {X: 80, Y: 24}, {X: 60, Y: 14}, {X: 45, Y: 10}, {X: 24, Y: 7}} {
		mt.SetSize(size)
		a.screen.Sync()
		for _, selMode := range []bool{false, true} {
			a.terminalActive.selectMode = selMode
			for _, icons := range []string{"nerd", "unicode", "ascii"} {
				a.cfg.ActivityIcons = icons
				for _, dock := range []string{"bottom", "right"} {
					a.panelDock = dock
					for _, maximized := range []bool{false, true} {
						a.panelMaximized = maximized
						a.draw()
						w, h := a.screen.Size()
						foundSelect := false
						for i, b := range a.buttons {
							if b.Command == "terminal.selectMode" {
								foundSelect = true
							}
							if b.X < 0 || b.Y < 0 || b.X+b.W > w || b.Y >= h {
								t.Fatalf("button outside screen (sel=%v icons=%s dock=%s max=%v size=%v): %+v", selMode, icons, dock, maximized, size, b)
							}
							for _, other := range a.buttons[:i] {
								if b.Y == other.Y && b.X < other.X+other.W && b.X+b.W > other.X {
									t.Fatalf("overlapping buttons (sel=%v icons=%s dock=%s max=%v size=%v): %+v vs %+v", selMode, icons, dock, maximized, size, b, other)
								}
							}
						}
						if size.X >= 110 && !foundSelect {
							t.Fatalf("select button missing (sel=%v icons=%s dock=%s max=%v size=%v)", selMode, icons, dock, maximized, size)
						}
					}
				}
			}
		}
	}
}
