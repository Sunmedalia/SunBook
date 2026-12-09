package ui

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/gdamore/tcell/v3"

	"sunbook/internal/config"
)

type mouseCaptureFileState struct {
	initialized bool
	path        string
	exists      bool
	modTime     time.Time
	size        int64
	info        os.FileInfo
}

func statMouseCaptureFile(cfgPath string) (mouseCaptureFileState, error) {
	resolved := canonicalFSPath(cfgPath)
	info, err := os.Stat(resolved)
	if os.IsNotExist(err) {
		return mouseCaptureFileState{initialized: true, path: resolved, exists: false}, nil
	}
	if err != nil {
		return mouseCaptureFileState{initialized: true, path: resolved}, err
	}
	return mouseCaptureFileState{
		initialized: true,
		path:        resolved,
		exists:      true,
		modTime:     info.ModTime(),
		size:        info.Size(),
		info:        info,
	}, nil
}

func (prev mouseCaptureFileState) sameAs(cur mouseCaptureFileState) bool {
	if !prev.initialized || !cur.initialized || prev.path != cur.path || prev.exists != cur.exists {
		return false
	}
	if !prev.exists {
		return true
	}
	if prev.size != cur.size || !prev.modTime.Equal(cur.modTime) {
		return false
	}
	if prev.info != nil && cur.info != nil && !os.SameFile(prev.info, cur.info) {
		return false
	}
	return true
}

func readMouseCaptureFile(resolvedPath string) (enabled bool, state mouseCaptureFileState, stable bool, err error) {
	f, err := os.Open(resolvedPath)
	if os.IsNotExist(err) {
		return config.Default().MouseCapture, mouseCaptureFileState{
			initialized: true,
			path:        resolvedPath,
			exists:      false,
		}, true, nil
	}
	if err != nil {
		return config.Default().MouseCapture, mouseCaptureFileState{}, false, err
	}
	defer f.Close()

	beforeInfo, err := f.Stat()
	if err != nil {
		return config.Default().MouseCapture, mouseCaptureFileState{}, false, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return config.Default().MouseCapture, mouseCaptureFileState{}, false, err
	}
	afterInfo, afterErr := f.Stat()
	pathInfo, pathErr := os.Stat(resolvedPath)

	state = mouseCaptureFileState{
		initialized: true,
		path:        resolvedPath,
		exists:      true,
		modTime:     beforeInfo.ModTime(),
		size:        beforeInfo.Size(),
		info:        beforeInfo,
	}
	// Only cache the stat snapshot if the opened file was not modified or
	// replaced at the path while we were reading it.
	stable = afterErr == nil && pathErr == nil &&
		beforeInfo.Size() == afterInfo.Size() &&
		beforeInfo.ModTime().Equal(afterInfo.ModTime()) &&
		os.SameFile(beforeInfo, pathInfo) &&
		beforeInfo.Size() == pathInfo.Size() &&
		beforeInfo.ModTime().Equal(pathInfo.ModTime())

	enabled, err = config.ParseMouseCapture(data)
	return enabled, state, stable, err
}

func (a *App) isConfigFilePath(path string) bool {
	if a.isRemote() || path == "" || a.cfg.FilePath == "" {
		return false
	}
	return canonicalFSPath(path) == canonicalFSPath(a.cfg.FilePath)
}

func (a *App) notifyConfigChanged() {
	fn := a.configChangeNotifier
	if fn == nil && a.daemon != nil {
		fn = a.daemon.NotifyConfigChanged
	}
	if fn == nil || a.cfg.FilePath == "" {
		return
	}
	ctx := a.ctx
	go func() {
		callCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		fn(callCtx)
	}()
}

// reloadMouseCaptureFromDisk refreshes a.cfg.MouseCapture from config.json when
// the file has changed on disk (or when force is true). It reports whether the
// in-memory setting changed without modifying screen state yet.
func (a *App) reloadMouseCaptureFromDisk(force bool) bool {
	if a.cfg.FilePath == "" {
		return false
	}
	cur, err := statMouseCaptureFile(a.cfg.FilePath)
	if err != nil {
		return false
	}
	if a.mouseCaptureSaveFailed {
		// Preserve the local session override across polls, focus, delayed
		// reload broadcasts, and daemon reattaches until a new version appears
		// on disk.
		if a.mouseCaptureFailedDisk.sameAs(cur) {
			return false
		}
	} else if !force && a.mouseCaptureSync.sameAs(cur) {
		return false
	}
	enabled, state, stable, err := readMouseCaptureFile(cur.path)
	if err != nil {
		// Keep the current in-memory setting while config.json is malformed or
		// mid-edit; only advance metadata when the file stayed stable during
		// the read.
		if stable {
			if a.mouseCaptureSaveFailed {
				a.mouseCaptureFailedDisk = state
			} else {
				a.mouseCaptureSync = state
			}
		}
		return false
	}
	if stable {
		a.mouseCaptureSync = state
	} else {
		a.mouseCaptureSync = mouseCaptureFileState{}
	}
	a.mouseCaptureSaveFailed = false
	a.mouseCaptureFailedDisk = mouseCaptureFileState{}
	if enabled == a.cfg.MouseCapture {
		return false
	}
	a.cfg.MouseCapture = enabled
	return true
}

// syncMouseCaptureFromDisk reloads mouseCapture from config.json and applies
// any change immediately to the active screen, Settings dialog, and status bar.
func (a *App) syncMouseCaptureFromDisk(force bool, notifyUser bool) bool {
	if !a.reloadMouseCaptureFromDisk(force) {
		return false
	}
	a.applyMouseCapture()
	a.invalidate()
	a.refreshSettingsMouseCapture()
	if notifyUser && !a.isDetached() {
		a.notify(a.mouseCaptureSyncNotice())
	}
	return true
}

func (a *App) mouseCaptureSyncNotice() string {
	if !a.cfg.MouseCapture {
		return "Mouse capture off (synced from config): select and copy with your terminal; " + a.mouseCaptureToggleHint() + " turns it back on"
	}
	return "Mouse capture on (synced from config)"
}

// applyMouseCapture turns terminal mouse reporting on or off to match the
// mouseCapture setting. With capture off, the host terminal keeps mouse
// selection for itself, so browser terminals that ignore OSC 52 can still
// select and copy text natively.
func (a *App) applyMouseCapture() {
	if a.screen == nil {
		return
	}
	if a.cfg.MouseCapture && a.copySheet == nil {
		a.screen.EnableMouse(tcell.MouseMotionEvents, tcell.MouseButtonEvents, tcell.MouseDragEvents)
		return
	}
	a.screen.DisableMouse()
	// No further mouse events will arrive to finish an in-progress gesture.
	// Complete any forwarded terminal drag before resetting drag/button state:
	// the physical release happens in the host terminal, so a later re-enable
	// must not treat the next click as the continuation of a stale drag.
	a.releaseTerminalMouseDrag()
	a.clearTerminalSelectDrag()
	if !a.cfg.MouseCapture {
		a.resetCopyModeState()
	}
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
}

func (a *App) mouseCaptureLabel() string {
	if a.cfg.MouseCapture {
		return "On"
	}
	return "Off · native terminal select & copy"
}

func (a *App) toggleMouseCapture() {
	if a.copySheet != nil {
		a.copySheet = nil
		a.copySheetAutoSeq++
		a.copySheetNeedSync = true
		if a.screen != nil {
			a.screen.Clear()
		}
	}
	a.cfg.MouseCapture = !a.cfg.MouseCapture
	a.applyMouseCapture()
	a.invalidate()
	a.refreshSettingsMouseCapture()
	state := "on"
	if !a.cfg.MouseCapture {
		state = "off: select and copy with your terminal; " + a.mouseCaptureToggleHint() + " turns it back on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveMouseCapture(a.cfg.FilePath, a.cfg.MouseCapture); err != nil {
			a.mouseCaptureSaveFailed = true
			if st, statErr := statMouseCaptureFile(a.cfg.FilePath); statErr == nil {
				a.mouseCaptureFailedDisk = st
			} else {
				a.mouseCaptureFailedDisk = mouseCaptureFileState{}
			}
			a.mouseCaptureSync = mouseCaptureFileState{}
			a.notify("Mouse capture " + state + " (could not save: " + err.Error() + ")")
			return
		}
		a.mouseCaptureSaveFailed = false
		a.mouseCaptureFailedDisk = mouseCaptureFileState{}
		// Leave sync metadata uninitialized so the next sync verifies disk by
		// reading instead of blind-statting a concurrent sibling write.
		a.mouseCaptureSync = mouseCaptureFileState{}
		a.notifyConfigChanged()
	}
	a.notify("Mouse capture " + state)
}

// mouseCaptureToggleHint names how to turn capture back on without a mouse.
func (a *App) mouseCaptureToggleHint() string {
	if keys := a.commandKeys("view.mouseCapture"); len(keys) > 0 {
		return keys[0]
	}
	return "F1 → Toggle Mouse Capture"
}

// refreshSettingsMouseCapture updates an open Settings dialog in place when
// the shortcut or a cross-instance sync toggles capture. Rendering reads
// m.Visible, which holds copies of m.Items, so both are updated; selection and
// scroll stay where they are.
func (a *App) refreshSettingsMouseCapture() {
	if a.settingsTabOpen() {
		a.refreshSettingsTab()
	}
	m := a.modal
	if modalKindOf(m) != modalKindSettings {
		return
	}
	detail := a.mouseCaptureLabel()
	for _, items := range [][]item{m.Items, m.Visible} {
		for i := range items {
			if items[i].Label == "Mouse Capture" {
				items[i].Detail = detail
			}
		}
	}
}

// mouseCaptureShortcut runs the view.mouseCapture binding ahead of overlays,
// modals and the terminal when that is the only way back to mouse control.
// With capture off it always wins, so no dialog, terminal Find or Keys Off
// terminal can leave the user without keyboard or mouse. With capture on the
// key keeps its normal routing: a Keys Off terminal receives it, and a plain
// text binding never steals typing from inputs.
func (a *App) mouseCaptureShortcut(e *tcell.EventKey, name string) bool {
	if a.bindings[name] != "view.mouseCapture" {
		return false
	}
	// A pending chord owns its next key.
	if a.prefix != "" && a.bindings[a.prefix+" "+name] != "" {
		return false
	}
	if a.focus == "terminal" && a.termPrefix != "" {
		seq := a.termPrefix + " " + name
		if a.bindings[seq] == "terminal.toggleShortcuts" || a.hasTerminalToggleShortcutPrefix(seq) {
			return false
		}
	}
	if a.cfg.MouseCapture {
		if a.focus == "terminal" && a.activeTerminalShortcutsDisabled() {
			return false
		}
		if e.Key() == tcell.KeyRune && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 {
			return false
		}
	}
	a.prefix = ""
	a.termPrefix = ""
	a.execute("view.mouseCapture")
	return true
}
