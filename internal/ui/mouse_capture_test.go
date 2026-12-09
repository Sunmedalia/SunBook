package ui

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/terminal"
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
	for i, it := range a.settingsTab.Visible {
		if it.Label == "Mouse Capture" {
			if it.Detail != "On" {
				t.Fatalf("Settings shows %q for default mouse capture", it.Detail)
			}
			a.settingsTab.Selected = i
			found = true
		}
	}
	if !found {
		t.Fatal("Settings has no Mouse Capture entry")
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.cfg.MouseCapture || rec.disabled != 1 {
		t.Fatalf("Settings did not turn mouse capture off: capture=%v disabled=%d", a.cfg.MouseCapture, rec.disabled)
	}
	if !strings.Contains(a.message, "alt+shift+m") {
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
	a.key(altShiftM())
	if !a.cfg.MouseCapture || rec.enabled != 1 {
		t.Fatalf("Alt+Shift+M did not re-enable mouse capture from the terminal: capture=%v enabled=%d", a.cfg.MouseCapture, rec.enabled)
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
func altShiftM() *tcell.EventKey {
	return tcell.NewEventKey(tcell.KeyRune, "M", tcell.ModAlt|tcell.ModShift)
}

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

	a.key(altShiftM())
	if a.cfg.MouseCapture || a.drag != "" || a.lastButtons != 0 {
		t.Fatalf("turning capture off kept drag state: capture=%v drag=%q buttons=%v", a.cfg.MouseCapture, a.drag, a.lastButtons)
	}
	// A motion event queued before reporting stopped must be ignored.
	a.mouse(tcell.NewEventMouse(divider+10, 5, tcell.Button1, tcell.ModNone))
	if a.drag != "" || a.lastButtons != 0 || a.sidebarWidth != width {
		t.Fatalf("queued event while capture off revived state: drag=%q buttons=%v width=%d", a.drag, a.lastButtons, a.sidebarWidth)
	}

	a.key(altShiftM())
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
	selected, top := a.settingsTab.Selected, a.settingsTab.Top
	a.key(altShiftM())
	if !a.cfg.MouseCapture {
		t.Fatal("Alt+Shift+M did not restore capture while Settings was open")
	}
	if !a.settingsTabActive() {
		t.Fatal("Alt+Shift+M should toggle capture without closing Settings")
	}
	if a.settingsTab.Selected != selected || a.settingsTab.Top != top {
		t.Fatalf("Alt+Shift+M moved the Settings selection/scroll: %d/%d -> %d/%d", selected, top, a.settingsTab.Selected, a.settingsTab.Top)
	}
	for _, it := range a.settingsTab.Visible {
		if it.Label == "Mouse Capture" && it.Detail != "On" {
			t.Fatalf("open Settings still shows %q after Alt+Shift+M", it.Detail)
		}
	}
	a.draw()
	if screenContains(a, "Off · native") {
		t.Fatal("rendered Settings still shows the old Mouse Capture state")
	}
	a.closeSettingsTab()

	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()
	a.toggleMouseCapture()
	a.openTerminalFind()
	if a.termFind == nil {
		t.Fatal("terminal find did not open")
	}
	query := a.termFind.Query
	a.key(altShiftM())
	if !a.cfg.MouseCapture {
		t.Fatal("Alt+Shift+M did not restore capture while terminal Find was open")
	}
	if a.termFind == nil || a.termFind.Query != query {
		t.Fatal("Alt+Shift+M leaked into the terminal Find input")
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
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh stty test")
	}
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = testShell()
	a.showTerminal()
	tab := a.terminalActive
	tab.session.Paste("stty raw -echo; printf 'RDY_%s\\n' OK; dd bs=1 count=3 2>/dev/null | od -An -tx1 | tr -d ' \\n'; printf '\\nFIN_%s\\n' OK\n")
	waitUpdates(t, a, func() bool { return strings.Contains(tab.session.VT.String(), "RDY_OK") })

	clickCommand(t, a, "terminal.toggleShortcuts")
	if !a.activeTerminalShortcutsDisabled() || a.focus != "terminal" {
		t.Fatal("Keys Off did not engage for the terminal")
	}
	a.bindings["x"] = "view.mouseCapture"
	a.key(altShiftM())
	a.key(tcell.NewEventKey(tcell.KeyRune, "x", tcell.ModNone))
	waitUpdates(t, a, func() bool { return strings.Contains(tab.session.VT.String(), "FIN_OK") })
	if !strings.Contains(tab.session.VT.String(), "1b4d78") {
		t.Fatalf("Alt+Shift+M (1b 4d) and x (78) did not reach the Keys Off shell:\n%s", tab.session.VT.String())
	}
	if !a.cfg.MouseCapture {
		t.Fatal("Keys Off terminal key toggled mouse capture")
	}

	a.toggleMouseCapture()
	a.focus = "terminal"
	a.key(altShiftM())
	if !a.cfg.MouseCapture {
		t.Fatal("Alt+Shift+M did not restore capture from a Keys Off terminal while capture was off")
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
	a.reloadMouseCaptureFromDisk(false)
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
	a.reloadMouseCaptureFromDisk(false)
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

func TestMouseCaptureStartupAndPostSaveConcurrentWritesAreNotSkipped(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture": true}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil || !cfg.MouseCapture {
		t.Fatalf("initial config.Load failed: capture=%v err=%v", cfg.MouseCapture, err)
	}

	// Simulate another instance disabling mouseCapture after config.Load and
	// before ui.New initializes.
	if err := config.SaveMouseCapture(cfgPath, false); err != nil {
		t.Fatal(err)
	}
	mt := vt.NewMockTerm(vt.MockOptSize{X: 110, Y: 32})
	sc, err := tcell.NewTerminfoScreenFromTty(mt)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Fini)
	rec := &mouseRecordingScreen{Screen: sc}
	a, err := New(rec, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	// Next poll must read the file rather than skipping it as already synced.
	a.nextDisk = time.Now().Add(-time.Second)
	a.runScheduled(time.Now())
	if a.cfg.MouseCapture || rec.disabled != 1 {
		t.Fatalf("startup race between config.Load and ui.New was missed: capture=%v disabled=%d", a.cfg.MouseCapture, rec.disabled)
	}

	// After a successful local save, if another instance writes concurrently,
	// the next sync must still read disk and converge instead of blind-caching.
	a.toggleMouseCapture() // saves true
	if !a.cfg.MouseCapture {
		t.Fatal("toggle did not turn mouse capture on")
	}
	if err := config.SaveMouseCapture(cfgPath, false); err != nil {
		t.Fatal(err)
	}
	a.nextDisk = time.Now().Add(-time.Second)
	a.runScheduled(time.Now())
	if a.cfg.MouseCapture || rec.disabled != 2 {
		t.Fatalf("post-save concurrent write was skipped: capture=%v disabled=%d", a.cfg.MouseCapture, rec.disabled)
	}
}

func TestMouseCaptureDelayedReloadPreservesFailedSaveInReadOnlyDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix chmod 0500 read-only dir test")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permission checks")
	}
	root := t.TempDir()
	cfgDir := filepath.Join(t.TempDir(), "readonly-cfg")
	if err := os.MkdirAll(cfgDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfgDir, 0700) })

	cfgPath := filepath.Join(cfgDir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture": true}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	attachCh := make(chan AttachEvent, 2)
	reloadCh := make(chan struct{}, 1)
	shutdownCh := make(chan struct{})
	host := &DaemonHost{
		SelfID:         "d-ro",
		AttachCh:       attachCh,
		ReloadConfigCh: reloadCh,
		ShutdownCh:     shutdownCh,
	}
	a, err := NewDaemon(cfg, root, host)
	if err != nil {
		t.Fatal(err)
	}

	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = a.Run()
	}()
	t.Cleanup(func() {
		close(shutdownCh)
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
			t.Error("daemon Run did not exit")
		}
	})

	newRecScreen := func() *mouseRecordingScreen {
		t.Helper()
		mt := vt.NewMockTerm(vt.MockOptSize{X: 110, Y: 32})
		sc, err := tcell.NewTerminfoScreenFromTty(mt)
		if err != nil {
			t.Fatal(err)
		}
		if err := sc.Init(); err != nil {
			t.Fatal(err)
		}
		return &mouseRecordingScreen{Screen: sc}
	}

	onUI := func(fn func()) {
		t.Helper()
		done := make(chan struct{})
		a.post(func() {
			defer close(done)
			fn()
		})
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for UI loop")
		}
	}

	waitEmpty := func(name string, length func() int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if length() == 0 {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s to be consumed", name)
	}

	rec := newRecScreen()
	attachCh <- AttachEvent{Screen: rec}
	waitEmpty("attachCh (rec)", func() int { return len(attachCh) })
	onUI(func() {}) // ensure attachClient finished

	// Lock the config directory so saving fails while config.json remains valid JSON.
	if err := os.Chmod(cfgDir, 0500); err != nil {
		t.Fatal(err)
	}
	var capture, saveFailed bool
	var enabledBefore, enabledAfter, disabledAfter int
	onUI(func() {
		a.toggleMouseCapture()
		capture = a.cfg.MouseCapture
		saveFailed = a.mouseCaptureSaveFailed
		enabledBefore = rec.enabled
		disabledAfter = rec.disabled
	})
	if capture || !saveFailed || disabledAfter != 1 {
		t.Fatalf("expected failed-save local toggle off: capture=%v saveFailed=%v disabled=%d", capture, saveFailed, disabledAfter)
	}

	// Deliver a delayed reload broadcast through App.Run's event loop, run a
	// scheduled poll, and reattach a new screen while disk still holds V1.
	reloadCh <- struct{}{}
	waitEmpty("reloadCh (stale)", func() int { return len(reloadCh) })
	onUI(func() {
		a.nextDisk = time.Now().Add(-time.Second)
		a.runScheduled(time.Now())
		capture = a.cfg.MouseCapture
		saveFailed = a.mouseCaptureSaveFailed
		enabledAfter = rec.enabled
	})
	if capture || !saveFailed || enabledAfter != enabledBefore {
		t.Fatalf("delayed reload or poll undid failed-save override: capture=%v saveFailed=%v enabled=%d->%d", capture, saveFailed, enabledBefore, enabledAfter)
	}

	rec2 := newRecScreen()
	attachCh <- AttachEvent{Screen: rec2}
	waitEmpty("attachCh (rec2)", func() int { return len(attachCh) })
	var rec2Enabled, rec2Disabled int
	onUI(func() {
		capture = a.cfg.MouseCapture
		saveFailed = a.mouseCaptureSaveFailed
		rec2Enabled = rec2.enabled
		rec2Disabled = rec2.disabled
	})
	if capture || !saveFailed || rec2Enabled != 0 || rec2Disabled != 1 {
		t.Fatalf("reattach undid failed-save override: capture=%v saveFailed=%v enabled=%d disabled=%d", capture, saveFailed, rec2Enabled, rec2Disabled)
	}

	// Once directory is writable and a new version is written to disk, a reload
	// applies the new version and clears the failure flag.
	if err := os.Chmod(cfgDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveMouseCapture(cfgPath, true); err != nil {
		t.Fatal(err)
	}
	reloadCh <- struct{}{}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		onUI(func() {
			capture = a.cfg.MouseCapture
			saveFailed = a.mouseCaptureSaveFailed
			rec2Enabled = rec2.enabled
		})
		if capture && !saveFailed && rec2Enabled == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !capture || saveFailed || rec2Enabled != 1 {
		t.Fatalf("new disk version after failed save did not sync via reloadCh: capture=%v saveFailed=%v enabled=%d", capture, saveFailed, rec2Enabled)
	}
}

func TestMouseCaptureDetachedDaemonSyncsOnScheduledPollWithoutBroadcast(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture": true}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewDaemon(cfg, dir, &DaemonHost{SelfID: "d-detached"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	if !a.isDetached() || !a.cfg.MouseCapture {
		t.Fatalf("expected detached daemon starting with mouseCapture=true, detached=%v capture=%v", a.isDetached(), a.cfg.MouseCapture)
	}
	// Prime initial disk state while detached, then edit config.json externally
	// with no client attached and no reload broadcast.
	a.nextDisk = time.Now().Add(-time.Second)
	a.runScheduled(time.Now())

	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture": false}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.nextDisk = time.Now().Add(-time.Second)
	a.runScheduled(time.Now())

	if a.cfg.MouseCapture {
		t.Fatal("detached daemon did not sync external config.json edit during scheduled poll")
	}
	if a.message != "" {
		t.Fatalf("detached daemon should not queue a stale UI notification, got %q", a.message)
	}
}

func TestMouseCaptureCaseAliasConfigToggleSaveAndHotReload(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mousecapture": false}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfgA, err := config.Load(cfgPath)
	if err != nil || cfgA.MouseCapture {
		t.Fatalf("initial Load with alias failed: capture=%v err=%v", cfgA.MouseCapture, err)
	}
	cfgB, err := config.Load(cfgPath)
	if err != nil || cfgB.MouseCapture {
		t.Fatalf("sibling Load with alias failed: capture=%v err=%v", cfgB.MouseCapture, err)
	}

	newApp := func(cfg config.Config) (*App, *mouseRecordingScreen) {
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
		rec := &mouseRecordingScreen{Screen: sc}
		app, err := New(rec, cfg, dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.Close)
		return app, rec
	}

	a, recA := newApp(cfgA)
	b, recB := newApp(cfgB)

	// Toggle ON via Alt+Shift+M in instance A; saving must strip "mousecapture" so
	// subsequent polls in A, hot reloads in B, and fresh config.Load all see true.
	a.key(altShiftM())
	if !a.cfg.MouseCapture || recA.enabled != 1 {
		t.Fatalf("Alt+Shift+M did not enable mouse capture on alias config: capture=%v enabled=%d", a.cfg.MouseCapture, recA.enabled)
	}

	a.nextDisk = time.Now().Add(-time.Second)
	a.runScheduled(time.Now())
	if !a.cfg.MouseCapture || recA.disabled != 0 {
		t.Fatalf("poll reverted mouseCapture back to false due to stale alias: capture=%v disabled=%d", a.cfg.MouseCapture, recA.disabled)
	}

	if !b.syncMouseCaptureFromDisk(true, true) || !b.cfg.MouseCapture || recB.enabled != 1 {
		t.Fatalf("sibling hot reload did not observe mouseCapture=true: capture=%v enabled=%d", b.cfg.MouseCapture, recB.enabled)
	}

	reloaded, err := config.Load(cfgPath)
	if err != nil || !reloaded.MouseCapture {
		t.Fatalf("config.Load after alias toggle = (%v, %v), want true", reloaded.MouseCapture, err)
	}
}

func TestMouseCaptureAndCopyModeRawByteShortcuts(t *testing.T) {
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

	// Both legacy ESC M and Kitty extended sequences must decode to alt+shift+m.
	for _, tc := range []struct {
		name string
		seq  string
		want string
	}{
		{"legacy Alt+Shift+M", "\x1bM", "alt+shift+m"},
		{"kitty Alt+Shift+m", "\x1b[109;4u", "alt+shift+m"},
		{"kitty Alt+Shift+M", "\x1b[77;4u", "alt+shift+m"},
		{"legacy Alt+m", "\x1bm", "alt+m"},
		{"kitty Alt+m", "\x1b[109;3u", "alt+m"},
	} {
		ev := readKey(tc.seq)
		if got := keyName(ev); got != tc.want {
			t.Fatalf("%s (%q): keyName = %q (key=%v str=%q mod=%v), want %q", tc.name, tc.seq, got, ev.Key(), ev.Str(), ev.Modifiers(), tc.want)
		}
	}

	a, _ := testApp(t)
	a.cfg.FilePath = ""
	rec := &mouseRecordingScreen{Screen: a.screen}
	a.screen = rec

	// Turn global Mouse Capture off, then re-enable it using legacy raw ESC M bytes.
	a.toggleMouseCapture()
	if a.cfg.MouseCapture {
		t.Fatal("expected MouseCapture to be off")
	}
	a.key(readKey("\x1bM"))
	if !a.cfg.MouseCapture || a.copyMode || rec.enabled != 1 {
		t.Fatalf("legacy ESC M did not re-enable mouse capture: capture=%v copyMode=%v enabled=%d", a.cfg.MouseCapture, a.copyMode, rec.enabled)
	}

	// Toggle off with legacy ESC M and back on with Kitty CSI 109;4u.
	a.key(readKey("\x1bM"))
	if a.cfg.MouseCapture {
		t.Fatal("legacy ESC M did not disable mouse capture")
	}
	a.key(readKey("\x1b[109;4u"))
	if !a.cfg.MouseCapture {
		t.Fatal("kitty CSI 109;4u did not re-enable mouse capture")
	}

	// Legacy ESC m toggles per-window Content Copy Mode without disabling mouse capture.
	disabledBefore := rec.disabled
	a.key(readKey("\x1bm"))
	if !a.copyMode || !a.cfg.MouseCapture || rec.disabled != disabledBefore {
		t.Fatalf("legacy ESC m did not toggle Copy Mode cleanly: copyMode=%v capture=%v disabled=%d->%d", a.copyMode, a.cfg.MouseCapture, disabledBefore, rec.disabled)
	}
	a.key(readKey("\x1bm"))
	if a.copyMode {
		t.Fatal("second legacy ESC m did not exit Copy Mode")
	}
}
