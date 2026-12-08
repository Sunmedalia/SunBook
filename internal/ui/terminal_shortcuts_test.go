package ui

import (
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/tty"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
)

func TestTerminalShortcutToggleDisablesAndRestoresSunBookShortcuts(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	tab := a.terminalActive
	if tab == nil || tab.shortcutsDisabled {
		t.Fatal("expected new terminal tab to start with SunBook shortcuts enabled")
	}

	// Default behavior: Ctrl+B toggles sidebar and Ctrl+J toggles panel.
	sidebarBefore := a.sidebar
	a.key(tcell.NewEventKey(tcell.KeyCtrlB, "", tcell.ModCtrl))
	if a.sidebar == sidebarBefore {
		t.Fatal("expected Ctrl+B to toggle sidebar while shortcuts are enabled")
	}
	a.sidebar = sidebarBefore

	// Click the header toggle button to disable SunBook shortcuts in this terminal.
	clickCommand(t, a, "terminal.toggleShortcuts")
	a.draw()
	if !tab.shortcutsDisabled || !a.activeTerminalShortcutsDisabled() {
		t.Fatal("clicking terminal.toggleShortcuts did not disable shortcuts")
	}
	if a.focus != "terminal" || !a.panelVisible {
		t.Fatalf("expected focus to stay in terminal, got focus=%q visible=%v", a.focus, a.panelVisible)
	}

	// Verify header button shows "Keys Off" and hint/status reflect disabled state.
	var header strings.Builder
	for x := a.panelHeaderRect.X; x < a.panelHeaderRect.X+a.panelHeaderRect.W; x++ {
		ch, _, _ := a.screen.Get(x, a.panelHeaderRect.Y)
		header.WriteString(ch)
	}
	if !strings.Contains(header.String(), "Keys Off") {
		t.Fatalf("terminal header missing Keys Off label: %q", header.String())
	}
	_, h := a.screen.Size()
	var statusRow strings.Builder
	for x := 0; x < a.panelHeaderRect.X+a.panelHeaderRect.W; x++ {
		ch, _, _ := a.screen.Get(x, h-1)
		statusRow.WriteString(ch)
	}
	if !strings.Contains(statusRow.String(), "TERMINAL (KEYS OFF)") {
		t.Fatalf("status bar missing TERMINAL (KEYS OFF): %q", statusRow.String())
	}

	// Configure a terminal-allowed binding to make sure it is also bypassed.
	a.bindings["alt+f"] = "terminal.find"

	// Feed scrollback and selection so we can also verify Shift+PgUp and Ctrl+Shift+C are bypassed.
	tab.session.Feed([]byte(strings.Repeat("scroll line\r\n", 40)))
	a.sidebar = true
	a.sidebarView = "Explorer"
	a.panelVisible = true
	a.modal = nil
	a.termFind = nil

	// Global shortcuts must NOT trigger SunBook actions.
	a.key(tcell.NewEventKey(tcell.KeyF1, "", 0))
	if a.modal != nil {
		t.Fatal("F1 opened Command Palette while terminal shortcuts were disabled")
	}
	a.key(tcell.NewEventKey(tcell.KeyF4, "", 0))
	if a.focus != "terminal" {
		t.Fatalf("F4 changed focus to %q while terminal shortcuts were disabled", a.focus)
	}
	a.key(tcell.NewEventKey(tcell.KeyF6, "", 0))
	if a.focus != "terminal" {
		t.Fatalf("F6 changed focus to %q while terminal shortcuts were disabled", a.focus)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlJ, "", tcell.ModCtrl))
	if !a.panelVisible || a.focus != "terminal" {
		t.Fatal("Ctrl+J toggled panel while terminal shortcuts were disabled")
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlB, "", tcell.ModCtrl))
	if !a.sidebar {
		t.Fatal("Ctrl+B toggled sidebar while terminal shortcuts were disabled")
	}
	for _, ev := range []*tcell.EventKey{
		tcell.NewEventKey(tcell.KeyRune, "G", tcell.ModCtrl|tcell.ModShift),
		tcell.NewEventKey(tcell.KeyRune, "F", tcell.ModCtrl|tcell.ModShift),
		tcell.NewEventKey(tcell.KeyRune, "X", tcell.ModCtrl|tcell.ModShift),
		tcell.NewEventKey(tcell.KeyRune, "R", tcell.ModCtrl|tcell.ModShift),
	} {
		a.key(ev)
		if a.sidebarView != "Explorer" || a.focus != "terminal" {
			t.Fatalf("shortcut %q changed sidebar/focus while disabled: view=%q focus=%q", keyName(ev), a.sidebarView, a.focus)
		}
	}
	// Terminal-allowed custom binding must also be bypassed.
	a.key(tcell.NewEventKey(tcell.KeyRune, "f", tcell.ModAlt))
	if a.termFind != nil {
		t.Fatal("terminal.find binding fired while terminal shortcuts were disabled")
	}
	// Shift+PgUp must NOT scroll SunBook scrollback.
	a.termOffset = 0
	a.key(tcell.NewEventKey(tcell.KeyPgUp, "", tcell.ModShift))
	if a.termOffset != 0 {
		t.Fatalf("Shift+PgUp scrolled terminal while shortcuts were disabled: offset=%d", a.termOffset)
	}
	// Ctrl+Shift+C must NOT copy selection to clipboard.
	tab.selection = termSelection{Active: true, Anchor: termPos{0, 0}, Head: termPos{0, 5}}
	a.clipboard.Text = ""
	a.key(tcell.NewEventKey(tcell.KeyRune, "C", tcell.ModCtrl|tcell.ModShift))
	if a.clipboard.Text != "" {
		t.Fatalf("Ctrl+Shift+C copied selection while shortcuts were disabled: %q", a.clipboard.Text)
	}

	// Overlays opened via mouse still work normally while shortcuts are disabled.
	clickCommand(t, a, "terminal.find")
	if a.termFind == nil {
		t.Fatal("clicking Find button did not open terminal find overlay")
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.termFind != nil {
		t.Fatal("Esc did not close terminal find overlay when shortcuts were disabled")
	}

	// Moving focus to editor restores normal SunBook shortcuts immediately.
	a.focus = "editor"
	a.key(tcell.NewEventKey(tcell.KeyCtrlB, "", tcell.ModCtrl))
	if a.sidebar {
		t.Fatal("Ctrl+B did not work in editor while terminal tab had shortcuts disabled")
	}
	a.sidebar = true
	a.focus = "terminal"

	// Re-enabling via header toggle restores F4, Ctrl+J, and Shift+PgUp in terminal.
	clickCommand(t, a, "terminal.toggleShortcuts")
	if tab.shortcutsDisabled {
		t.Fatal("second click did not re-enable terminal shortcuts")
	}
	a.key(tcell.NewEventKey(tcell.KeyPgUp, "", tcell.ModShift))
	if a.termOffset == 0 {
		t.Fatal("Shift+PgUp did not work after re-enabling terminal shortcuts")
	}
	a.key(tcell.NewEventKey(tcell.KeyF4, "", 0))
	if a.focus != "editor" {
		t.Fatalf("F4 did not return to editor after re-enabling shortcuts: focus=%q", a.focus)
	}
}

func TestTerminalShortcutDisableForwardsKeysToShellAndIsPerSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh stty test")
	}
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	first := a.terminalActive

	// Start a shell command that reads 2 raw bytes and prints their hex values.
	// Use %s substitution so the echoed command text does not prematurely match RDY_OK/FIN_OK.
	first.session.Paste("stty raw -echo; printf 'RDY_%s\\n' OK; dd bs=1 count=2 2>/dev/null | od -An -tx1 | tr -d ' \\n'; printf '\\nFIN_%s\\n' OK\n")
	waitUpdates(t, a, func() bool { return strings.Contains(first.session.VT.String(), "RDY_OK") })

	clickCommand(t, a, "terminal.toggleShortcuts")
	// Send Ctrl+B (0x02) and Ctrl+J (0x0a) — normally intercepted by view.sidebar and view.panel!
	a.key(tcell.NewEventKey(tcell.KeyCtrlB, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyCtrlJ, "", tcell.ModCtrl))
	waitUpdates(t, a, func() bool { return strings.Contains(first.session.VT.String(), "FIN_OK") })
	if !strings.Contains(first.session.VT.String(), "020a") {
		t.Fatalf("expected Ctrl+B (02) and Ctrl+J (0a) to reach PTY, got:\n%s", first.session.VT.String())
	}

	// Second terminal tab starts with shortcuts enabled (per-session isolation).
	clickCommand(t, a, "terminal.new")
	second := a.terminalActive
	if second == first || second.shortcutsDisabled {
		t.Fatal("new terminal session should start with shortcuts enabled")
	}
	a.key(tcell.NewEventKey(tcell.KeyF4, "", 0))
	if a.focus != "editor" {
		t.Fatal("F4 should still work in second terminal session")
	}

	// Switching back to first tab restores shortcutsDisabled state.
	a.selectTerminal(first)
	if !a.activeTerminalShortcutsDisabled() {
		t.Fatal("switching back to first session did not preserve shortcutsDisabled")
	}

	// Custom binding for terminal.toggleShortcuts can toggle off/on from keyboard.
	a.bindings["alt+f12"] = "terminal.toggleShortcuts"
	a.key(tcell.NewEventKey(tcell.KeyF12, "", tcell.ModAlt))
	if first.shortcutsDisabled {
		t.Fatal("custom terminal.toggleShortcuts binding failed to re-enable shortcuts")
	}
	a.key(tcell.NewEventKey(tcell.KeyF12, "", tcell.ModAlt))
	if !first.shortcutsDisabled {
		t.Fatal("custom terminal.toggleShortcuts binding failed to disable shortcuts")
	}

	// Exiting the shell still allows Enter restart and preserves shortcutsDisabled.
	first.session.Paste("exit\n")
	waitUpdates(t, a, func() bool { return first.exited })
	oldSession := first.session
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if first.exited || first.session == oldSession || !first.shortcutsDisabled {
		t.Fatalf("exited restart with shortcuts disabled failed: exited=%v same=%v disabled=%v", first.exited, first.session == oldSession, first.shortcutsDisabled)
	}
}

func TestTerminalShortcutChordRestoresAndTogglesWithoutMatchingOtherChords(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	tab := a.terminalActive

	a.bindings["ctrl+k ctrl+k"] = "terminal.toggleShortcuts"

	// Enter Keys Off via header button, then press Ctrl+K twice to re-enable.
	clickCommand(t, a, "terminal.toggleShortcuts")
	if !tab.shortcutsDisabled {
		t.Fatal("expected shortcutsDisabled after button click")
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	if !tab.shortcutsDisabled || a.termPrefix != "ctrl+k" {
		t.Fatalf("first chord key did not arm termPrefix: disabled=%v prefix=%q", tab.shortcutsDisabled, a.termPrefix)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	if tab.shortcutsDisabled || a.termPrefix != "" {
		t.Fatalf("Ctrl+K Ctrl+K did not restore shortcuts: disabled=%v prefix=%q", tab.shortcutsDisabled, a.termPrefix)
	}

	// Press Ctrl+K twice again from normal mode to disable shortcuts.
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	if !tab.shortcutsDisabled {
		t.Fatal("Ctrl+K Ctrl+K did not disable shortcuts from normal terminal mode")
	}

	// Non-toggle chord (default "ctrl+k z" -> view.zen) must NOT fire in terminal.
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyRune, "z", 0))
	if a.zen || a.termPrefix != "" || !tab.shortcutsDisabled {
		t.Fatalf("non-toggle chord fired or left stale prefix: zen=%v prefix=%q disabled=%v", a.zen, a.termPrefix, tab.shortcutsDisabled)
	}

	// Aborted prefix followed by Ctrl+J in Keys Off must not toggle panel.
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyCtrlJ, "", tcell.ModCtrl))
	if !a.panelVisible || a.focus != "terminal" || a.termPrefix != "" {
		t.Fatalf("aborted chord followed by Ctrl+J toggled panel: visible=%v focus=%q prefix=%q", a.panelVisible, a.focus, a.termPrefix)
	}

	// Switching focus away clears pending terminal prefix.
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	a.focus = "editor"
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	if a.termPrefix != "" || !tab.shortcutsDisabled {
		t.Fatalf("terminal chord triggered while editor had focus: prefix=%q disabled=%v", a.termPrefix, tab.shortcutsDisabled)
	}
}

func TestTerminalShortcutButtonNarrow31ColClickRoundTrip(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.Shell = testShell()
	a.cfg.ActivityIcons = "ascii"
	a.panelDock = "right"
	a.panelWidth = 31
	mt.SetSize(vt.Coord{X: 110, Y: 32})
	a.screen.Sync()
	a.showTerminal()
	a.draw()

	hasButton := func(cmd string) bool {
		for _, b := range a.buttons {
			if b.Command == cmd {
				return true
			}
		}
		return false
	}

	// At 31 columns in ASCII mode, clicking to disable must keep the button visible so clicking again re-enables.
	if !hasButton("terminal.toggleShortcuts") {
		t.Fatal("expected toggle button to be visible at 31-col ASCII right dock")
	}
	clickCommand(t, a, "terminal.toggleShortcuts")
	a.draw()
	if !a.terminalActive.shortcutsDisabled {
		t.Fatal("clicking toggle at 31 cols did not disable shortcuts")
	}
	if !hasButton("terminal.toggleShortcuts") {
		t.Fatal("toggle button disappeared after disabling shortcuts at 31-col ASCII right dock")
	}
	clickCommand(t, a, "terminal.toggleShortcuts")
	a.draw()
	if a.terminalActive.shortcutsDisabled {
		t.Fatal("second click at 31 cols did not re-enable shortcuts")
	}

	// Compact icon widths must be identical for enabled and disabled states across all icon modes.
	for _, mode := range []string{"nerd", "unicode", "ascii"} {
		on := a.actionLabelForMode(mode, "terminal.toggleShortcuts", "Keys", true)
		off := a.actionLabelForMode(mode, "terminal.toggleShortcuts", "Keys Off", true)
		if on == "" || off == "" {
			t.Fatalf("empty compact icon in mode %s: on=%q off=%q", mode, on, off)
		}
		if text.Width(on, 4) != text.Width(off, 4) {
			t.Fatalf("compact icon widths differ in mode %s: on=%q (%d) off=%q (%d)", mode, on, text.Width(on, 4), off, text.Width(off, 4))
		}
		// Ensure every right-dock width where Keys is shown also keeps Keys Off shown.
		a.cfg.ActivityIcons = mode
		for pw := 28; pw <= 64; pw++ {
			a.panelWidth = pw
			a.terminalActive.shortcutsDisabled = false
			a.draw()
			shownBefore := hasButton("terminal.toggleShortcuts")
			a.terminalActive.shortcutsDisabled = true
			a.draw()
			shownAfter := hasButton("terminal.toggleShortcuts")
			if shownBefore && !shownAfter {
				t.Fatalf("toggle button vanished after disabling (mode=%s panelWidth=%d)", mode, pw)
			}
		}
	}
}

func TestTerminalHeaderPreservesCopyRestartPasteAt42ColRightDock(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.Shell = testShell()
	a.panelDock = "right"
	a.panelWidth = 42
	mt.SetSize(vt.Coord{X: 110, Y: 32})
	a.screen.Sync()
	a.showTerminal()

	assertButtonPresentAndNoOverlap := func(ctx, wantCmd string) {
		t.Helper()
		a.draw()
		foundWant := false
		foundToggle := false
		w, h := a.screen.Size()
		for i, b := range a.buttons {
			if b.Command == wantCmd {
				foundWant = true
			}
			if b.Command == "terminal.toggleShortcuts" {
				foundToggle = true
			}
			if b.X < 0 || b.Y < 0 || b.X+b.W > w || b.Y >= h {
				t.Fatalf("%s: button outside screen: %+v", ctx, b)
			}
			for _, other := range a.buttons[:i] {
				if b.Y == other.Y && b.X < other.X+other.W && b.X+b.W > other.X {
					t.Fatalf("%s: overlapping buttons %+v vs %+v", ctx, b, other)
				}
			}
		}
		if !foundWant {
			t.Fatalf("%s: expected button %q at 42-col right dock", ctx, wantCmd)
		}
		if !foundToggle {
			t.Fatalf("%s: expected toggle button alongside %q at 42-col right dock", ctx, wantCmd)
		}
	}

	for _, mode := range []string{"ascii", "unicode", "nerd"} {
		a.cfg.ActivityIcons = mode
		for _, disabled := range []bool{false, true} {
			a.terminalActive.shortcutsDisabled = disabled

			// Selection state -> Copy button must stay available.
			a.termExited = false
			a.terminalActive.exited = false
			a.termPasteReady = false
			a.terminalActive.selection = termSelection{Active: true, Anchor: termPos{0, 0}, Head: termPos{0, 4}}
			assertButtonPresentAndNoOverlap("copy/"+mode, "terminal.copy")

			// Clipboard ready state -> Paste button must stay available.
			a.terminalActive.selection = termSelection{}
			a.termPasteReady = true
			a.termFind = nil
			assertButtonPresentAndNoOverlap("paste/"+mode, "terminal.paste")

			// Exited shell state -> Restart button must stay available.
			a.termPasteReady = false
			a.termExited = true
			a.terminalActive.exited = true
			assertButtonPresentAndNoOverlap("restart/"+mode, "terminal.restart")
		}
	}
}

func TestTerminalShortcutButtonLayoutAcrossSizesDocksAndIcons(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.terminalActive.customName = "claude-agent-session-long-name"
	a.terminalActive.selection = termSelection{Active: true, Anchor: termPos{0, 0}, Head: termPos{0, 4}}

	for _, size := range []vt.Coord{{X: 140, Y: 40}, {X: 110, Y: 32}, {X: 80, Y: 24}, {X: 60, Y: 14}, {X: 45, Y: 10}, {X: 24, Y: 7}} {
		mt.SetSize(size)
		a.screen.Sync()
		for _, disabled := range []bool{false, true} {
			a.terminalActive.shortcutsDisabled = disabled
			for _, icons := range []string{"nerd", "unicode", "ascii"} {
				a.cfg.ActivityIcons = icons
				for _, dock := range []string{"bottom", "right"} {
					a.panelDock = dock
					for _, maximized := range []bool{false, true} {
						a.panelMaximized = maximized
						a.draw()
						w, h := a.screen.Size()
						foundToggle := false
						for i, b := range a.buttons {
							if b.Command == "terminal.toggleShortcuts" {
								foundToggle = true
							}
							if b.X < 0 || b.Y < 0 || b.X+b.W > w || b.Y >= h {
								t.Fatalf("button outside screen (disabled=%v icons=%s dock=%s max=%v size=%v): %+v", disabled, icons, dock, maximized, size, b)
							}
							for _, other := range a.buttons[:i] {
								if b.Y == other.Y && b.X < other.X+other.W && b.X+b.W > other.X {
									t.Fatalf("overlapping buttons (disabled=%v icons=%s dock=%s max=%v size=%v): %+v vs %+v", disabled, icons, dock, maximized, size, b, other)
								}
							}
						}
						// Default right dock (panelWidth=40) and wide bottom panel must expose the toggle button.
						if size.X >= 110 && !foundToggle {
							t.Fatalf("toggle button missing (disabled=%v icons=%s dock=%s max=%v size=%v)", disabled, icons, dock, maximized, size)
						}
					}
				}
			}
		}
	}
}

type legacyAltPipeTTY struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p *legacyAltPipeTTY) Start() error             { return nil }
func (p *legacyAltPipeTTY) Stop() error              { return nil }
func (p *legacyAltPipeTTY) Drain() error             { _ = p.w.Close(); return nil }
func (p *legacyAltPipeTTY) Close() error             { _ = p.r.Close(); return p.w.Close() }
func (p *legacyAltPipeTTY) NotifyResize(chan<- bool) {}
func (p *legacyAltPipeTTY) WindowSize() (tty.WindowSize, error) {
	return tty.WindowSize{Width: 110, Height: 32}, nil
}
func (p *legacyAltPipeTTY) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *legacyAltPipeTTY) Write(b []byte) (int, error) { return len(b), nil }

func TestTerminalLegacyAltEnterReachesLegacyAndKittyChildrenRegardlessOfShortcutsToggle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh stty test")
	}
	pr, pw := io.Pipe()
	raw := &legacyAltPipeTTY{r: pr, w: pw}
	inputTTY := terminal.NewInputTty(raw, "xterm-256color")
	colorTTY := terminal.NewColorTty(inputTTY)
	scr, err := tcell.NewTerminfoScreenFromTty(colorTTY, tcell.OptNegotiation(false))
	if err != nil {
		t.Fatal(err)
	}
	if err := scr.Init(); err != nil {
		t.Fatal(err)
	}
	defer scr.Fini()

	readKey := func(seq string) *tcell.EventKey {
		t.Helper()
		go func() { _, _ = pw.Write([]byte(seq)) }()
		deadline := time.After(time.Second)
		for {
			select {
			case ev := <-scr.EventQ():
				if ke, ok := ev.(*tcell.EventKey); ok {
					return ke
				}
			case <-deadline:
				t.Fatalf("timed out reading key for %q", seq)
			}
		}
	}

	evAltEnter := readKey("\x1b\r")
	if keyName(evAltEnter) != "alt+enter" {
		t.Fatalf("legacy ESC+CR keyName = %q, want %q", keyName(evAltEnter), "alt+enter")
	}
	evAltBackslash := readKey("\x1b\\")
	if keyName(evAltBackslash) != `alt+\` {
		t.Fatalf("legacy ESC+\\ keyName = %q, want %q", keyName(evAltBackslash), `alt+\`)
	}

	// Verify both Keys On and Keys Off forward legacy Alt+Enter properly to both
	// legacy shells (\x1b\r) and Kitty-enabled agents like Claude Code/Codex (\x1b[13;3u).
	for _, disableShortcuts := range []bool{false, true} {
		a, _ := testApp(t)
		a.cfg.Shell = testShell()
		a.showTerminal()
		tab := a.terminalActive
		tab.shortcutsDisabled = disableShortcuts

		// 1. Legacy shell mode expects 1b 0d (\x1b\r).
		tab.session.Paste("stty raw -echo; printf 'LEG_%s\\n' RDY; dd bs=1 count=2 2>/dev/null | od -An -tx1 | tr -d ' \\n'; printf '\\nLEG_%s\\n' END\n")
		waitUpdates(t, a, func() bool { return strings.Contains(tab.session.VT.String(), "LEG_RDY") })
		a.key(readKey("\x1b\r"))
		waitUpdates(t, a, func() bool { return strings.Contains(tab.session.VT.String(), "LEG_END") })
		if !strings.Contains(tab.session.VT.String(), "1b0d") {
			t.Fatalf("disabled=%v legacy Alt+Enter did not reach legacy shell as 1b0d:\n%s", disableShortcuts, tab.session.VT.String())
		}

		// 2. Kitty mode (CSI > 5 u, matching Claude Code / Codex) expects \x1b[13;3u (1b 5b 31 33 3b 33 75).
		tab.session.Feed([]byte("\x1b[>5u"))
		tab.session.Paste("printf 'KIT_%s\\n' RDY; dd bs=1 count=7 2>/dev/null | od -An -tx1 | tr -d ' \\n'; printf '\\nKIT_%s\\n' END\n")
		waitUpdates(t, a, func() bool { return strings.Contains(tab.session.VT.String(), "KIT_RDY") })
		a.key(readKey("\x1b\r"))
		waitUpdates(t, a, func() bool { return strings.Contains(tab.session.VT.String(), "KIT_END") })
		if !strings.Contains(tab.session.VT.String(), "1b5b31333b3375") {
			t.Fatalf("disabled=%v legacy Alt+Enter did not reach Kitty child as \\x1b[13;3u:\n%s", disableShortcuts, tab.session.VT.String())
		}
	}
}

func TestTerminalKeyHandlesWin32AltAndIgnoresLoneModifierKeys(t *testing.T) {
	// Win32 input mode reports Alt+A with Uc=0 as KeyCtrlA + ModAlt (without ModCtrl).
	winAltA := tcell.NewEventKey(tcell.KeyCtrlA, "", tcell.ModAlt)
	if got := keyName(winAltA); got != "alt+a" {
		t.Fatalf("Win32 Alt+A keyName = %q, want %q", got, "alt+a")
	}
	uk := terminalKey(winAltA)
	if uk.Code != 'a' || uk.Mod != uv.ModAlt {
		t.Fatalf("Win32 Alt+A terminalKey = %+v, want {Code:'a' Mod:ModAlt}", uk)
	}
	if seq := terminal.EncodeKey(uk, terminal.KeyEncodingState{}); seq != "\x1ba" {
		t.Fatalf("Win32 Alt+A legacy encode = %q, want %q", seq, "\x1ba")
	}
	if seq := terminal.EncodeKey(uk, terminal.KeyEncodingState{KittyFlags: 1}); seq != "\x1b[97;3u" {
		t.Fatalf("Win32 Alt+A kitty encode = %q, want %q", seq, "\x1b[97;3u")
	}

	// Lone modifier keys must not decode "" to utf8.RuneError or emit bytes to the PTY.
	for _, k := range []tcell.Key{tcell.KeyAlt, tcell.KeyShift, tcell.KeyCtrl, tcell.KeyMeta, tcell.KeyHyper} {
		uk := terminalKey(tcell.NewEventKey(k, "", tcell.ModAlt))
		if seq := terminal.EncodeKey(uk, terminal.KeyEncodingState{}); seq != "" {
			t.Fatalf("lone modifier key %v emitted %q, want empty", k, seq)
		}
	}
}
