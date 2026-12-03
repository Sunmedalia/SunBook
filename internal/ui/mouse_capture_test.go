package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
)

type mouseRecordingScreen struct {
	tcell.Screen
	enabled  int
	disabled int
}

func (s *mouseRecordingScreen) EnableMouse(flags ...tcell.MouseFlags) {
	s.enabled++
	s.Screen.EnableMouse(flags...)
}

func (s *mouseRecordingScreen) DisableMouse() {
	s.disabled++
	s.Screen.DisableMouse()
}

func TestMouseCaptureSettingTogglesPersistsAndShowsStatus(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	rec := &mouseRecordingScreen{Screen: a.screen}
	a.screen = rec
	if !a.cfg.MouseCapture {
		t.Fatal("mouse capture must default to on")
	}

	a.settings()
	found := false
	for i, it := range a.modal.Items {
		if it.Label == "Mouse Capture" {
			if it.Detail != "On" {
				t.Fatalf("Settings shows %q for default mouse capture", it.Detail)
			}
			a.modal.Selected = i
			found = true
		}
	}
	if !found {
		t.Fatal("Settings has no Mouse Capture entry")
	}
	a.modalAccept()
	if a.cfg.MouseCapture || rec.disabled != 1 {
		t.Fatalf("Settings did not turn mouse capture off: capture=%v disabled=%d", a.cfg.MouseCapture, rec.disabled)
	}
	if !strings.Contains(a.message, "alt+m") {
		t.Fatalf("notice should say how to turn capture back on, got %q", a.message)
	}
	cfg, err := config.Load(a.cfg.FilePath)
	if err != nil || cfg.MouseCapture || cfg.TabSize != 2 {
		t.Fatal("mouse capture did not persist or overwrote other settings", cfg.MouseCapture, cfg.TabSize, err)
	}
	a.draw()
	if !strings.Contains(statusBarRowText(a), "MOUSE OFF") {
		t.Fatal("status bar does not show that mouse capture is off")
	}

	// The shortcut must work even while the terminal has focus, because the
	// mouse can no longer be used to leave it.
	a.focus = "terminal"
	a.key(tcell.NewEventKey(tcell.KeyRune, "m", tcell.ModAlt))
	if !a.cfg.MouseCapture || rec.enabled != 1 {
		t.Fatalf("Alt+M did not re-enable mouse capture from the terminal: capture=%v enabled=%d", a.cfg.MouseCapture, rec.enabled)
	}
	cfg, _ = config.Load(a.cfg.FilePath)
	if !cfg.MouseCapture {
		t.Fatal("re-enabled mouse capture did not persist")
	}
}

func TestMouseCaptureOffIsAppliedOnStartup(t *testing.T) {
	data := []byte(`{"mouseCapture": false}`)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil || cfg.MouseCapture {
		t.Fatal("mouseCapture=false not loaded", err)
	}
	a, _ := testApp(t)
	a.cfg.MouseCapture = cfg.MouseCapture
	rec := &mouseRecordingScreen{Screen: a.screen}
	a.screen = rec
	a.applyMouseCapture()
	if rec.disabled != 1 || rec.enabled != 0 {
		t.Fatalf("startup with capture off enabled the mouse: enabled=%d disabled=%d", rec.enabled, rec.disabled)
	}
}

func altM() *tcell.EventKey { return tcell.NewEventKey(tcell.KeyRune, "m", tcell.ModAlt) }

// A drag started before capture is turned off ends in the host terminal, so
// SunBook never sees the release. Re-enabling capture must not turn the next
// click into a continuation of that drag.
func TestMouseCaptureOffDropsStaleDragAndQueuedEvents(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	if !a.sidebar {
		a.toggleSidebar()
	}
	a.draw()
	width := a.sidebarWidth
	divider := a.sideRect.X + a.sideRect.W
	a.mouse(tcell.NewEventMouse(divider, 5, tcell.Button1, tcell.ModNone))
	if a.drag != "sidebar" {
		t.Fatalf("pressing the divider did not start a sidebar drag (drag=%q)", a.drag)
	}

	a.key(altM())
	if a.cfg.MouseCapture || a.drag != "" || a.lastButtons != 0 {
		t.Fatalf("turning capture off kept drag state: capture=%v drag=%q buttons=%v", a.cfg.MouseCapture, a.drag, a.lastButtons)
	}
	// A motion event queued before reporting stopped must be ignored.
	a.mouse(tcell.NewEventMouse(divider+10, 5, tcell.Button1, tcell.ModNone))
	if a.drag != "" || a.lastButtons != 0 || a.sidebarWidth != width {
		t.Fatalf("queued event while capture off revived state: drag=%q buttons=%v width=%d", a.drag, a.lastButtons, a.sidebarWidth)
	}

	a.key(altM())
	a.draw()
	clicks := a.mouseClicks
	click(a, divider+10, 5)
	if a.sidebarWidth != width {
		t.Fatalf("click after re-enabling capture resized the sidebar from %d to %d", width, a.sidebarWidth)
	}
	if a.mouseClicks != clicks+1 {
		t.Fatalf("click after re-enabling capture was not counted as a fresh press (%d -> %d)", clicks, a.mouseClicks)
	}
}

// With capture off, Alt+M is the only way back, so open dialogs and the
// terminal Find bar must not swallow it.
func TestMouseCaptureShortcutWorksInsideOverlays(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.toggleMouseCapture()

	a.settings()
	a.draw()
	if !screenContains(a, "Off · native") {
		t.Fatal("Settings does not show mouse capture as off")
	}
	selected, top := a.modal.Selected, a.modal.Top
	a.key(altM())
	if !a.cfg.MouseCapture {
		t.Fatal("Alt+M did not restore capture while Settings was open")
	}
	if a.modal == nil || a.modal.Title != "Settings" {
		t.Fatal("Alt+M should toggle capture without closing Settings")
	}
	if a.modal.Selected != selected || a.modal.Top != top {
		t.Fatalf("Alt+M moved the Settings selection/scroll: %d/%d -> %d/%d", selected, top, a.modal.Selected, a.modal.Top)
	}
	for _, it := range a.modal.Visible {
		if it.Label == "Mouse Capture" && it.Detail != "On" {
			t.Fatalf("open Settings still shows %q after Alt+M", it.Detail)
		}
	}
	a.draw()
	if screenContains(a, "Off · native") {
		t.Fatal("rendered Settings still shows the old Mouse Capture state")
	}
	a.modal = nil

	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()
	a.toggleMouseCapture()
	a.openTerminalFind()
	if a.termFind == nil {
		t.Fatal("terminal find did not open")
	}
	query := a.termFind.Query
	a.key(altM())
	if !a.cfg.MouseCapture {
		t.Fatal("Alt+M did not restore capture while terminal Find was open")
	}
	if a.termFind == nil || a.termFind.Query != query {
		t.Fatal("Alt+M leaked into the terminal Find input")
	}

	// A custom single-key binding is dispatched ahead of overlays as well.
	a.bindings["f9"] = "view.mouseCapture"
	a.key(tcell.NewEventKey(tcell.KeyF9, "", tcell.ModNone))
	if a.cfg.MouseCapture {
		t.Fatal("custom binding did not toggle capture while terminal Find was open")
	}
}

// With mouse capture on, a Keys Off terminal owns every key: the default
// Alt+M and a custom plain-character binding both reach the shell. With
// capture off the shortcut stays the one way back to mouse control.
func TestMouseCaptureShortcutRespectsTerminalKeysOff(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	tab := a.terminalActive
	tab.session.Paste("stty raw -echo; printf 'RDY_%s\\n' OK; dd bs=1 count=3 2>/dev/null | od -An -tx1 | tr -d ' \\n'; printf '\\nFIN_%s\\n' OK\n")
	waitUpdates(t, a, func() bool { return strings.Contains(tab.session.VT.String(), "RDY_OK") })

	clickCommand(t, a, "terminal.toggleShortcuts")
	if !a.activeTerminalShortcutsDisabled() || a.focus != "terminal" {
		t.Fatal("Keys Off did not engage for the terminal")
	}
	a.bindings["x"] = "view.mouseCapture"
	a.key(altM())
	a.key(tcell.NewEventKey(tcell.KeyRune, "x", tcell.ModNone))
	waitUpdates(t, a, func() bool { return strings.Contains(tab.session.VT.String(), "FIN_OK") })
	if !strings.Contains(tab.session.VT.String(), "1b6d78") {
		t.Fatalf("Alt+M (1b 6d) and x (78) did not reach the Keys Off shell:\n%s", tab.session.VT.String())
	}
	if !a.cfg.MouseCapture {
		t.Fatal("Keys Off terminal key toggled mouse capture")
	}

	a.toggleMouseCapture()
	a.focus = "terminal"
	a.key(altM())
	if !a.cfg.MouseCapture {
		t.Fatal("Alt+M did not restore capture from a Keys Off terminal while capture was off")
	}
}

// With capture on, a plain-character binding must not steal typing from an
// input, and a pending chord keeps its second key.
func TestMouseCaptureShortcutLeavesTypingAndChordsAlone(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.bindings["x"] = "view.mouseCapture"
	a.bindings["z"] = "view.mouseCapture"

	a.palette()
	a.key(tcell.NewEventKey(tcell.KeyRune, "x", tcell.ModNone))
	if !a.cfg.MouseCapture || a.modal == nil || a.modal.Input != "x" {
		t.Fatalf("plain binding stole palette typing: capture=%v input=%q", a.cfg.MouseCapture, a.modal.Input)
	}
	a.modal = nil

	a.focus = "editor"
	zen := a.zen
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyRune, "z", tcell.ModNone))
	if a.zen == zen || !a.cfg.MouseCapture {
		t.Fatalf("Ctrl+K Z chord lost its second key: zen %v -> %v, capture=%v", zen, a.zen, a.cfg.MouseCapture)
	}
}
