package ui

import (
	"encoding/base64"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
)

type recordingTermBackend struct {
	mu      sync.Mutex
	written []byte
	notify  chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func newRecordingTermBackend() *recordingTermBackend {
	return &recordingTermBackend{
		notify: make(chan struct{}, 1),
		closed: make(chan struct{}),
	}
}

func (b *recordingTermBackend) Read(p []byte) (int, error) {
	<-b.closed
	return 0, io.EOF
}

func (b *recordingTermBackend) Write(p []byte) (int, error) {
	b.mu.Lock()
	b.written = append(b.written, p...)
	b.mu.Unlock()
	select {
	case b.notify <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (b *recordingTermBackend) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func (b *recordingTermBackend) Resize(w, h int) error { return nil }
func (b *recordingTermBackend) Wait() error           { <-b.closed; return nil }
func (b *recordingTermBackend) Inspect(string, string) (terminal.Inspection, bool) {
	return terminal.Inspection{}, false
}

func (b *recordingTermBackend) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.written)
}

func (b *recordingTermBackend) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		if strings.Contains(b.String(), want) {
			return
		}
		select {
		case <-b.notify:
		case <-deadline.C:
			t.Fatalf("timed out waiting for backend bytes %q; got %q", want, b.String())
		}
	}
}

const vtDSRFence = "\x1b[?0n"

// flushVT injects a DSR status query (\x1b[5n) into the session's VT and waits
// for the \x1b[?0n reply on the backend. Because VT replies and mouse reports
// share the same single VT-copy goroutine in FIFO order, returning from flushVT
// guarantees every prior Mouse() report has already been written to the backend.
// The returned string excludes the synthetic fence sequences.
func (b *recordingTermBackend) flushVT(t *testing.T, s *terminal.Session) string {
	t.Helper()
	before := strings.Count(b.String(), vtDSRFence)
	s.Feed([]byte("\x1b[5n"))
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		got := b.String()
		if strings.Count(got, vtDSRFence) > before {
			return strings.ReplaceAll(got, vtDSRFence, "")
		}
		select {
		case <-b.notify:
		case <-deadline.C:
			t.Fatalf("timed out waiting for VT DSR fence; got %q", b.String())
		}
	}
}

func attachRecordingBackend(t testing.TB, a *App, tab *terminalTab) *recordingTermBackend {
	t.Helper()
	old := tab.session
	w, h := 80, 12
	if old != nil {
		if old.Width > 0 {
			w = old.Width
		}
		if old.Height > 0 {
			h = old.Height
		}
	}
	rec := newRecordingTermBackend()
	sess, err := terminal.StartBackendWithOptions(rec, terminal.StartOptions{
		Width:  w,
		Height: h,
		OnClipboard: func(copied string) {
			if !tab.closed && copied != "" {
				a.copyTerminalText(copied)
			}
		},
	})
	if err != nil {
		t.Fatalf("StartBackendWithOptions: %v", err)
	}
	if a.termFocusedSession == old {
		a.termFocusedSession = sess
	}
	tab.session = sess
	if a.terminalActive == tab {
		a.term = sess
	}
	if old != nil {
		old.Close()
	}
	return rec
}

func TestTerminalSelectModeCopiesFromAltScreenMouseReportingAgent(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	attachRecordingBackend(t, a, a.terminalActive)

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
	if a.activeTerminalSelectMode() || a.drag != "" || a.termMouseDrag.buttons != 0 {
		t.Fatalf("right-click copy did not cleanly reset state: select=%v drag=%q btns=%v", a.activeTerminalSelectMode(), a.drag, a.termMouseDrag.buttons)
	}
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "中文" {
		t.Fatalf("right-click copied %q, want %q", a.clipboard.Text, "中文")
	}
}

func TestTerminalSelectModeWheelScrollsAltScreenAndDoesNotLeakStrayRelease(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	rec := attachRecordingBackend(t, a, a.terminalActive)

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

	// Flush the VT output pipe: only the WheelUp report must appear (no stray right-click release).
	got := rec.flushVT(t, a.term)
	want := "\x1b[<64;3;2M"
	if got != want {
		t.Fatalf("backend bytes = %q, want %q", got, want)
	}
}

func TestTerminalSelectModeKeyboardScrollbackInMainScreen(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	attachRecordingBackend(t, a, a.terminalActive)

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
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	attachRecordingBackend(t, a, a.terminalActive)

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
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	attachRecordingBackend(t, a, a.terminalActive)

	a.feedTerminalTab(a.terminalActive, []byte(
		"\x1b[?1049h\x1b[2J\x1b[H\r\n"+
			"  line one   \r\n"+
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
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	rec := attachRecordingBackend(t, a, a.terminalActive)
	a.term.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h"))

	r := a.panelRect
	// Press inside terminal at (2, 1) -> 1-based (3, 2).
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonPrimary, 0))
	if a.drag != "termMouse" || a.termMouseDrag.buttons != tcell.ButtonPrimary {
		t.Fatalf("expected active termMouse drag, got drag=%q btns=%v", a.drag, a.termMouseDrag.buttons)
	}
	// Drag OUTSIDE panel (above header and left of panel) -> must clamp to (0, 0) => 1-based (1, 1).
	a.mouse(tcell.NewEventMouse(max(0, r.X-3), max(0, r.Y-2), tcell.ButtonPrimary, 0))
	// Release OUTSIDE panel -> must still deliver MouseReleaseEvent at clamped (1, 1) and clear drag.
	a.mouse(tcell.NewEventMouse(max(0, r.X-3), max(0, r.Y-2), 0, 0))
	if a.drag != "" || a.termMouseDrag.buttons != 0 {
		t.Fatalf("release outside panel did not end termMouse drag: drag=%q btns=%v", a.drag, a.termMouseDrag.buttons)
	}

	got := rec.flushVT(t, a.term)
	want := "\x1b[<0;3;2M\x1b[<32;1;1M\x1b[<0;1;1m"
	if got != want {
		t.Fatalf("backend bytes = %q, want %q", got, want)
	}
}

func TestTerminalWheelFollowedByMoveDoesNotSendBogusClick(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	rec := attachRecordingBackend(t, a, a.terminalActive)
	a.term.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h"))

	r := a.panelRect
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.WheelUp, 0))
	a.mouse(tcell.NewEventMouse(r.X+3, r.Y+1, 0, 0))

	got := rec.flushVT(t, a.term)
	// WheelUp + Hover motion; must NOT emit bogus click \x1b[<3;4;2M.
	want := "\x1b[<64;3;2M\x1b[<35;4;2M"
	if got != want {
		t.Fatalf("backend bytes = %q, want %q", got, want)
	}
}

func TestTerminalOSC52CopyEnablesPasteButtonAndSyncsClipboard(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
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
	a.cfg.Shell = testShell()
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

func TestTerminalConcealedCellsExcludedFromRenderAndCopy(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	attachRecordingBackend(t, a, a.terminalActive)

	a.feedTerminalTab(a.terminalActive, []byte(
		"\x1b[?1049h\x1b[2J\x1b[H"+
			"prefix \x1b[8mSECRET\x1b[28m suffix\r\n"+
			"wide \x1b[8m密码\x1b[28m end\r\n"+
			"tail \x1b[8mHIDDEN\x1b[28m",
	))
	a.draw()

	readRenderedRow := func(row int) string {
		r := a.panelRect
		var sb strings.Builder
		for x := 0; x < r.W; x++ {
			ch, _, _ := a.screen.Get(r.X+x, r.Y+row)
			if ch == "" {
				ch = " "
			}
			sb.WriteString(ch)
		}
		return strings.TrimRight(sb.String(), " ")
	}

	wantRow0 := "prefix        suffix" // 1 space + 6 concealed cols + 1 space
	wantRow1 := "wide      end"        // 1 space + 4 concealed wide cols + 1 space
	wantRow2 := "tail"
	if got := readRenderedRow(0); got != wantRow0 {
		t.Fatalf("rendered row 0 = %q, want %q", got, wantRow0)
	}
	if got := readRenderedRow(1); got != wantRow1 {
		t.Fatalf("rendered row 1 = %q, want %q", got, wantRow1)
	}
	if got := readRenderedRow(2); got != wantRow2 {
		t.Fatalf("rendered row 2 = %q, want %q", got, wantRow2)
	}

	// Copy Visible Output must match rendered output and never include concealed plaintext.
	wantVisible := wantRow0 + "\n" + wantRow1 + "\n" + wantRow2
	a.message = ""
	a.execute("terminal.copyScreen")
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != wantVisible {
		t.Fatalf("Copy Visible Output = %q, want %q", a.clipboard.Text, wantVisible)
	}

	// Select Mode copy-current-line must also blank concealed cells while preserving width.
	a.execute("terminal.selectMode")
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", 0))
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyRune, "y", 0))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != wantRow0 {
		t.Fatalf("Select Mode copy-current-line row 0 = %q, want %q", a.clipboard.Text, wantRow0)
	}

	a.execute("terminal.selectMode")
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", 0))
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyRune, "y", 0))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != wantRow1 {
		t.Fatalf("Select Mode copy-current-line row 1 = %q, want %q", a.clipboard.Text, wantRow1)
	}

	// Selection copy across concealed spans must also blank concealed cells.
	a.execute("terminal.selectMode")
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", 0))
	a.key(tcell.NewEventKey(tcell.KeyRune, "V", tcell.ModShift))
	a.key(tcell.NewEventKey(tcell.KeyRune, "j", 0))
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != wantRow0+"\n"+wantRow1 {
		t.Fatalf("Selection copy across concealed rows = %q, want %q", a.clipboard.Text, wantRow0+"\n"+wantRow1)
	}

	// Scrollback rows containing concealed spans must also exclude concealed plaintext.
	var sb strings.Builder
	sb.WriteString("\x1b[?1049l\x1b[2J\x1b[H")
	sb.WriteString("sb_a \x1b[8mTOPSECRET\x1b[28m sb_b\r\n")
	for range 40 {
		sb.WriteString("filler\r\n")
	}
	a.feedTerminalTab(a.terminalActive, []byte(sb.String()))
	a.draw()
	if got := string(extractTerminalLineText(a.term, 0, nil)); got != "sb_a           sb_b" {
		t.Fatalf("scrollback concealed line = %q, want %q", got, "sb_a           sb_b")
	}
}

func TestTerminalEnterSelectModeCompletesActiveChildMouseDrag(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	rec := attachRecordingBackend(t, a, a.terminalActive)
	a.term.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1006h"))

	r := a.panelRect
	// Hold Left button inside terminal and drag to (4, 1).
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonPrimary, 0))
	a.mouse(tcell.NewEventMouse(r.X+4, r.Y+1, tcell.ButtonPrimary, 0))
	if a.drag != "termMouse" || a.termMouseDrag.buttons != tcell.ButtonPrimary {
		t.Fatalf("expected active termMouse drag, got drag=%q btns=%v", a.drag, a.termMouseDrag.buttons)
	}

	// Press Ctrl+Shift+C while Left button is still held -> enters Select Mode and releases child drag.
	a.key(tcell.NewEventKey(tcell.KeyRune, "C", tcell.ModCtrl|tcell.ModShift))
	if !a.activeTerminalSelectMode() {
		t.Fatal("Ctrl+Shift+C did not enter Select Mode")
	}
	if a.drag != "" || a.termMouseDrag.buttons != 0 {
		t.Fatalf("entering Select Mode did not clear drag capture: drag=%q btns=%v", a.drag, a.termMouseDrag.buttons)
	}

	// Move while still holding Left, then physically release Left: must neither select nor emit duplicate release.
	a.mouse(tcell.NewEventMouse(r.X+6, r.Y+1, tcell.ButtonPrimary, 0))
	a.mouse(tcell.NewEventMouse(r.X+6, r.Y+1, 0, 0))
	if !a.activeTerminalSelectMode() || a.terminalActive.selection.Active {
		t.Fatalf("physical mouse-up after entering Select Mode mutated state: select=%v selActive=%v", a.activeTerminalSelectMode(), a.terminalActive.selection.Active)
	}

	got := rec.flushVT(t, a.term)
	want := "\x1b[<0;3;2M\x1b[<32;5;2M\x1b[<0;5;2m"
	if got != want {
		t.Fatalf("backend bytes = %q, want %q", got, want)
	}
}

func TestTerminalSplitPanesChildMouseDragAndReleaseTargetOriginatingPane(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 140, Y: 36})
	a.screen.Sync()
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	a.execute("terminal.splitRight")
	a.draw()

	panes := a.visibleTerminalPanes()
	if len(panes) != 2 {
		t.Fatalf("expected 2 visible terminal panes, got %d", len(panes))
	}
	pane1, pane2 := panes[0], panes[1]
	if pane1.BodyRect.X > pane2.BodyRect.X {
		pane1, pane2 = pane2, pane1
	}
	tab1, tab2 := pane1.ActiveTerm, pane2.ActiveTerm
	if tab1 == nil || tab2 == nil || tab1.session == nil || tab2.session == nil || tab1 == tab2 {
		t.Fatalf("expected two distinct active terminal sessions in split panes")
	}

	rec1 := attachRecordingBackend(t, a, tab1)
	rec2 := attachRecordingBackend(t, a, tab2)
	tab1.session.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h"))
	tab2.session.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h"))

	// Start with pane1 active, then press Left button in pane2 at (2, 1) -> 1-based (3, 2).
	a.setActivePane(pane1)
	a.draw()
	r1, r2 := pane1.BodyRect, pane2.BodyRect
	a.mouse(tcell.NewEventMouse(r2.X+2, r2.Y+1, tcell.ButtonPrimary, 0))
	if a.drag != "termMouse" || a.termMouseDrag.paneID != pane2.ID || a.termMouseDrag.session != tab2.session {
		t.Fatalf("termMouseDrag did not capture originating pane2: %+v", a.termMouseDrag)
	}

	// Even if active pane changes mid-drag and cursor drags into pane1, drag and release
	// must stay clamped to pane2 and target pane2's session.
	a.setActivePane(pane1)
	a.mouse(tcell.NewEventMouse(r1.X+1, r2.Y+1, tcell.ButtonPrimary, 0))
	a.mouse(tcell.NewEventMouse(r1.X+1, r2.Y+1, 0, 0))
	if a.drag != "" || a.termMouseDrag.buttons != 0 {
		t.Fatalf("release over pane1 did not finish pane2 drag: drag=%q state=%+v", a.drag, a.termMouseDrag)
	}

	if got1 := rec1.flushVT(t, tab1.session); got1 != "" {
		t.Fatalf("pane1 unexpectedly received mouse bytes: %q", got1)
	}
	want2 := "\x1b[<0;3;2M\x1b[<32;1;2M\x1b[<0;1;2m"
	if got2 := rec2.flushVT(t, tab2.session); got2 != want2 {
		t.Fatalf("pane2 bytes = %q, want %q", got2, want2)
	}
}

func TestTerminalSplitPanesSelectDragReleaseAndCopyTargetOriginatingPane(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 140, Y: 36})
	a.screen.Sync()
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	a.execute("terminal.splitRight")
	a.draw()

	panes := a.visibleTerminalPanes()
	if len(panes) != 2 {
		t.Fatalf("expected 2 visible terminal panes, got %d", len(panes))
	}
	pane1, pane2 := panes[0], panes[1]
	if pane1.BodyRect.X > pane2.BodyRect.X {
		pane1, pane2 = pane2, pane1
	}
	tab1, tab2 := pane1.ActiveTerm, pane2.ActiveTerm
	attachRecordingBackend(t, a, tab1)
	attachRecordingBackend(t, a, tab2)

	a.feedTerminalTab(tab1, []byte("\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[2J\x1b[HPANE_ONE_ALPHA\r\n"))
	a.feedTerminalTab(tab2, []byte("\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[2J\x1b[HPANE_TWO_OMEGA\r\n"))
	a.draw()

	// Click pane2's Select button while pane1 is active -> enters Select Mode on pane2 only.
	a.setActivePane(pane1)
	a.draw()
	clickPaneBtn := func(paneID int, cmd string) {
		t.Helper()
		a.draw()
		for _, b := range a.buttons {
			if b.PaneID == paneID && b.Command == cmd {
				click(a, b.X+b.W/2, b.Y)
				return
			}
		}
		t.Fatalf("button %q for pane %d not found", cmd, paneID)
	}
	clickPaneBtn(pane2.ID, "terminal.selectMode")
	if !tab2.selectMode || tab1.selectMode {
		t.Fatalf("expected selectMode only on pane2, got tab1=%v tab2=%v", tab1.selectMode, tab2.selectMode)
	}

	// Switch focus back to pane1, then drag-select in pane2 from col 13 leftward across divider into pane1
	// and release over pane1. Selection must clamp to col 0 of pane2 and leave pane1 untouched.
	a.setActivePane(pane1)
	a.draw()
	r1, r2 := pane1.BodyRect, pane2.BodyRect
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(r2.X+13, r2.Y, tcell.ButtonPrimary, 0))
	if a.drag != "termSelect" || a.termSelectDrag.paneID != pane2.ID || a.termSelectDrag.tab != tab2 {
		t.Fatalf("termSelectDrag did not capture originating pane2: %+v", a.termSelectDrag)
	}
	// Even if active pane flips mid-drag, drag continues targeting pane2.
	a.setActivePane(pane1)
	a.mouse(tcell.NewEventMouse(r1.X+2, r2.Y, tcell.ButtonPrimary, 0))
	a.mouse(tcell.NewEventMouse(r1.X+2, r2.Y, 0, 0))
	if a.drag != "" || a.termSelectDrag.tab != nil {
		t.Fatalf("release over pane1 did not end termSelect drag: drag=%q state=%+v", a.drag, a.termSelectDrag)
	}
	if tab1.selection.Active {
		t.Fatal("dragging from pane2 over pane1 unexpectedly created selection in pane1")
	}
	if got := extractTerminalSelection(tab2); got != "PANE_TWO_OMEGA" {
		t.Fatalf("pane2 clamped drag selection = %q, want %q", got, "PANE_TWO_OMEGA")
	}

	// With pane1 active, clicking pane2's header Copy button copies pane2's selection.
	a.setActivePane(pane1)
	a.message = ""
	clickPaneBtn(pane2.ID, "terminal.copy")
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "PANE_TWO_OMEGA" {
		t.Fatalf("pane2 header Copy copied %q, want %q", a.clipboard.Text, "PANE_TWO_OMEGA")
	}
	if tab2.selectMode || tab2.selection.Active {
		t.Fatalf("pane2 Copy did not exit Select Mode and clear selection: mode=%v sel=%v", tab2.selectMode, tab2.selection.Active)
	}

	// Re-enter Select Mode on pane2, double-click word in pane2, focus pane1, then right-click pane2 to copy.
	clickPaneBtn(pane2.ID, "terminal.selectMode")
	a.clickTime = time.Time{}
	click(a, r2.X+2, r2.Y)
	click(a, r2.X+2, r2.Y)
	a.setActivePane(pane1)
	a.clipboard.Text = ""
	a.message = ""
	a.mouse(tcell.NewEventMouse(r2.X+2, r2.Y, tcell.ButtonSecondary, 0))
	a.mouse(tcell.NewEventMouse(r2.X+2, r2.Y, 0, 0))
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "Copied") })
	if a.clipboard.Text != "PANE_TWO_OMEGA" {
		t.Fatalf("right-click on pane2 copied %q, want %q", a.clipboard.Text, "PANE_TWO_OMEGA")
	}
}

func TestTerminalSessionSwitchWhileButtonHeldDoesNotClickDestination(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	tab1 := a.terminalActive

	a.newTerminal()
	a.draw()
	tab2 := a.terminalActive
	if tab1 == nil || tab2 == nil || tab1 == tab2 || tab1.session == nil || tab2.session == nil {
		t.Fatalf("expected two distinct sessions in the same pane")
	}

	rec1 := attachRecordingBackend(t, a, tab1)
	rec2 := attachRecordingBackend(t, a, tab2)
	tab1.session.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h"))
	tab2.session.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h"))

	a.selectTerminal(tab1)
	a.draw()
	r := a.panelRect

	// Press and hold Left in tab1 at (2, 1) -> 1-based (3, 2).
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonPrimary, 0))
	if a.drag != "termMouse" || a.termMouseDrag.session != tab1.session || a.termMouseDrag.buttons != tcell.ButtonPrimary {
		t.Fatalf("expected active termMouse drag on tab1, got drag=%q state=%+v", a.drag, a.termMouseDrag)
	}

	// Switch to tab2 in the same pane while Left is still physically held.
	a.execute("terminal.next")
	if a.terminalActive != tab2 {
		t.Fatalf("terminal.next did not switch to tab2")
	}
	if a.drag != "" || a.termMouseDrag.buttons != 0 || a.termMouseSuppressed != tcell.ButtonPrimary {
		t.Fatalf("session switch did not release and suppress held Left: drag=%q state=%+v suppressed=%v", a.drag, a.termMouseDrag, a.termMouseSuppressed)
	}

	// Move while Left is still held, then release Left without pressing again.
	a.mouse(tcell.NewEventMouse(r.X+4, r.Y+1, tcell.ButtonPrimary, 0))
	a.mouse(tcell.NewEventMouse(r.X+5, r.Y+1, tcell.ButtonPrimary, 0))
	if a.drag != "" || a.termMouseDrag.buttons != 0 {
		t.Fatalf("moving with held Left after session switch started drag on tab2: drag=%q state=%+v", a.drag, a.termMouseDrag)
	}
	a.mouse(tcell.NewEventMouse(r.X+5, r.Y+1, 0, 0))
	if a.termMouseSuppressed != 0 {
		t.Fatalf("physical Left release did not clear suppression: %v", a.termMouseSuppressed)
	}

	// Flush both VT pipes BEFORE issuing a fresh click: proves tab1 received exactly press+release
	// and tab2 received ZERO mouse bytes while Left remained held and released.
	if got1 := rec1.flushVT(t, tab1.session); got1 != "\x1b[<0;3;2M\x1b[<0;3;2m" {
		t.Fatalf("tab1 bytes = %q, want press+release", got1)
	}
	if got2 := rec2.flushVT(t, tab2.session); got2 != "" {
		t.Fatalf("tab2 received unexpected bytes before fresh click: %q", got2)
	}

	// Now verify a subsequent fresh physical click + release works normally in tab2.
	a.mouse(tcell.NewEventMouse(r.X+3, r.Y+1, tcell.ButtonPrimary, 0))
	a.mouse(tcell.NewEventMouse(r.X+3, r.Y+1, 0, 0))
	want2 := "\x1b[<0;4;2M\x1b[<0;4;2m"
	if got2 := rec2.flushVT(t, tab2.session); got2 != want2 {
		t.Fatalf("tab2 bytes after fresh click = %q, want %q", got2, want2)
	}
}

func TestTerminalMouseUpDiscoveringCancelledCaptureDoesNotMaskNextClick(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	rec := attachRecordingBackend(t, a, a.terminalActive)
	a.term.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1006h"))

	r := a.panelRect
	// Press Left with mouse reporting on.
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonPrimary, 0))
	if a.drag != "termMouse" || a.termMouseDrag.buttons != tcell.ButtonPrimary {
		t.Fatalf("expected active termMouse drag, got drag=%q state=%+v", a.drag, a.termMouseDrag)
	}

	// Child turns DEC mouse reporting off, then host delivers mouse-up without moving.
	a.term.Feed([]byte("\x1b[?1000l\x1b[?1002l\x1b[?1006l"))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, 0, 0))
	if a.drag != "" || a.termMouseDrag.buttons != 0 || a.termMouseSuppressed != 0 {
		t.Fatalf("mouse-up discovering cancelled capture left stale state: drag=%q state=%+v suppressed=%v", a.drag, a.termMouseDrag, a.termMouseSuppressed)
	}

	// Child turns mouse reporting back on; next fresh Left click without intervening move must succeed.
	a.term.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1006h"))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonPrimary, 0))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, 0, 0))

	want := "\x1b[<0;3;2M\x1b[<0;3;2M\x1b[<0;3;2m"
	if got := rec.flushVT(t, a.term); got != want {
		t.Fatalf("backend bytes = %q, want %q", got, want)
	}

	// Chorded case: hold Left+Right, disable reporting, release ONLY Left (Right still held).
	// Left must not be suppressed, while Right must remain suppressed until its physical release.
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonPrimary, 0))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonPrimary|tcell.ButtonSecondary, 0))
	a.term.Feed([]byte("\x1b[?1000l\x1b[?1002l\x1b[?1006l"))
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.ButtonSecondary, 0))
	if a.termMouseSuppressed != tcell.ButtonSecondary {
		t.Fatalf("chorded partial release suppressed = %v, want %v", a.termMouseSuppressed, tcell.ButtonSecondary)
	}
	a.term.Feed([]byte("\x1b[?1000h\x1b[?1002h\x1b[?1006h"))
	a.mouse(tcell.NewEventMouse(r.X+3, r.Y+1, tcell.ButtonPrimary|tcell.ButtonSecondary, 0))
	a.mouse(tcell.NewEventMouse(r.X+3, r.Y+1, 0, 0))
	if a.termMouseSuppressed != 0 {
		t.Fatalf("final release did not clear suppression: %v", a.termMouseSuppressed)
	}
	// After the first flush: Left press (3,2), Right press (3,2), [reporting off],
	// then fresh Left press (4,2) + Left release (4,2) with no bogus Right press/release.
	wantChord := want + "\x1b[<0;3;2M\x1b[<2;3;2M\x1b[<0;4;2M\x1b[<0;4;2m"
	if got := rec.flushVT(t, a.term); got != wantChord {
		t.Fatalf("chorded backend bytes = %q, want %q", got, wantChord)
	}
}
