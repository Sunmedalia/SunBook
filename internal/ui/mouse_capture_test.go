package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/text"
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

func TestMouseCaptureSyncsFromExternalConfigAndScheduledPoll(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"tabSize":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg.FilePath = cfgPath
	a.initMouseCaptureSync()
	rec := &mouseRecordingScreen{Screen: a.screen}
	a.screen = rec

	// Open Settings so we verify cross-instance sync also refreshes it in place.
	a.settings()
	a.draw()

	if err := config.SaveMouseCapture(cfgPath, false); err != nil {
		t.Fatal(err)
	}
	a.nextDisk = time.Now().Add(-time.Second)
	a.runScheduled(time.Now())

	if a.cfg.MouseCapture || rec.disabled != 1 {
		t.Fatalf("scheduled poll did not sync mouseCapture=false: capture=%v disabled=%d", a.cfg.MouseCapture, rec.disabled)
	}
	if !strings.Contains(a.message, "synced from config") {
		t.Fatalf("expected sync notification, got %q", a.message)
	}
	a.draw()
	if !strings.Contains(statusBarRowText(a), "MOUSE OFF") {
		t.Fatal("status bar did not update to MOUSE OFF after external config sync")
	}
	if !screenContains(a, "Off · native") {
		t.Fatal("open Settings dialog did not refresh after external config sync")
	}

	// Malformed JSON mid-edit must not clobber the active setting.
	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture":`), 0600); err != nil {
		t.Fatal(err)
	}
	if a.syncMouseCaptureFromDisk(false, true) || a.cfg.MouseCapture {
		t.Fatalf("malformed config.json changed mouseCapture unexpectedly: capture=%v", a.cfg.MouseCapture)
	}

	// Removing config.json restores the default (on) cleanly.
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	if !a.syncMouseCaptureFromDisk(false, true) || !a.cfg.MouseCapture || rec.enabled != 1 {
		t.Fatalf("removing config.json did not restore default mouseCapture=true: capture=%v enabled=%d", a.cfg.MouseCapture, rec.enabled)
	}
}

func TestMouseCaptureSyncsWhenSavingConfigFileInEditorAndNotifiesSiblings(t *testing.T) {
	a, _ := testApp(t)
	dir := a.root
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte("{\n  \"mouseCapture\": true\n}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg.FilePath = cfgPath
	a.initMouseCaptureSync()
	rec := &mouseRecordingScreen{Screen: a.screen}
	a.screen = rec

	notified := make(chan struct{}, 2)
	a.SetConfigChangeNotifier(func(context.Context) {
		select {
		case notified <- struct{}{}:
		default:
		}
	})

	if err := a.open(cfgPath); err != nil {
		t.Fatal(err)
	}
	doc := a.view().Doc
	doc.Buffer.Apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: "{\n  \"mouseCapture\": false\n}\n"}}, nil, nil)
	a.save(doc, nil)

	if a.cfg.MouseCapture || rec.disabled != 1 {
		t.Fatalf("saving config.json in editor did not disable mouse capture: capture=%v disabled=%d", a.cfg.MouseCapture, rec.disabled)
	}
	select {
	case <-notified:
	case <-time.After(time.Second):
		t.Fatal("saving config.json in editor did not notify sibling daemons")
	}
}

func TestMouseCaptureReloadsOnDaemonAttachAndPreservesFailedSaveOverride(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture": true}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	host := &DaemonHost{SelfID: "d-attach"}
	a, err := NewDaemon(cfg, dir, host)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	// Another SunBook instance turns mouseCapture off in config.json while this
	// daemon is running detached in the background.
	if err := config.SaveMouseCapture(cfgPath, false); err != nil {
		t.Fatal(err)
	}

	newTestScreen := func() *mouseRecordingScreen {
		t.Helper()
		mt := vt.NewMockTerm(vt.MockOptSize{X: 110, Y: 32})
		sc, err := tcell.NewTerminfoScreenFromTty(mt)
		if err != nil {
			t.Fatal(err)
		}
		if err := sc.Init(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(sc.Fini)
		return &mouseRecordingScreen{Screen: sc}
	}

	rec := newTestScreen()
	a.attachClient(AttachEvent{Screen: rec})

	if a.cfg.MouseCapture {
		t.Fatal("daemon attach did not reload mouseCapture=false from config.json")
	}
	if rec.disabled != 1 || rec.enabled != 0 {
		t.Fatalf("expected exactly one DisableMouse call on attach, got enabled=%d disabled=%d", rec.enabled, rec.disabled)
	}

	// If config.json becomes malformed so saving fails on toggle, keep the
	// session toggle across polls and re-attaches until disk changes again.
	if err := os.WriteFile(cfgPath, []byte(`{broken`), 0600); err != nil {
		t.Fatal(err)
	}
	notified := make(chan struct{}, 1)
	host.NotifyConfigChanged = func(context.Context) {
		select {
		case notified <- struct{}{}:
		default:
		}
	}
	a.toggleMouseCapture()
	if !a.cfg.MouseCapture || !a.mouseCaptureSaveFailed {
		t.Fatalf("expected session toggle on with save failure recorded: capture=%v saveFailed=%v", a.cfg.MouseCapture, a.mouseCaptureSaveFailed)
	}
	select {
	case <-notified:
		t.Fatal("failed save must not notify sibling daemons")
	case <-time.After(50 * time.Millisecond):
	}

	rec2 := newTestScreen()
	a.attachClient(AttachEvent{Screen: rec2})
	if !a.cfg.MouseCapture || rec2.enabled != 1 || rec2.disabled != 0 {
		t.Fatalf("failed-save session toggle was clobbered on reattach: capture=%v enabled=%d disabled=%d", a.cfg.MouseCapture, rec2.enabled, rec2.disabled)
	}

	// Once config.json is replaced with valid JSON, reattach syncs again.
	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture": false}`), 0600); err != nil {
		t.Fatal(err)
	}
	rec3 := newTestScreen()
	a.attachClient(AttachEvent{Screen: rec3})
	if a.cfg.MouseCapture || rec3.disabled != 1 || rec3.enabled != 0 {
		t.Fatalf("reattach after valid disk update did not sync: capture=%v enabled=%d disabled=%d", a.cfg.MouseCapture, rec3.enabled, rec3.disabled)
	}
}
