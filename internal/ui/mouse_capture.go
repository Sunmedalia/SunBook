package ui

import (
	"github.com/gdamore/tcell/v3"

	"sunbook/internal/config"
)

// applyMouseCapture turns terminal mouse reporting on or off to match the
// mouseCapture setting. With capture off, the host terminal keeps mouse
// selection for itself, so browser terminals that ignore OSC 52 can still
// select and copy text natively.
func (a *App) applyMouseCapture() {
	if a.screen == nil {
		return
	}
	if a.cfg.MouseCapture {
		a.screen.EnableMouse(tcell.MouseMotionEvents, tcell.MouseButtonEvents, tcell.MouseDragEvents)
		return
	}
	a.screen.DisableMouse()
	// No further mouse events will arrive to finish an in-progress gesture.
	// Reset every drag and button state too: the release happens in the host
	// terminal, so a later re-enable must not treat the next click as the
	// continuation of a stale drag.
	a.drag = ""
	a.lastButtons = 0
	a.tabDrag = nil
	a.scrollDrag = nil
	a.fileClick = fileClick{}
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
			a.notify("Mouse capture " + state + " (could not save: " + err.Error() + ")")
			return
		}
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
// the shortcut toggles capture. Rendering reads m.Visible, which holds copies
// of m.Items, so both are updated; selection and scroll stay where they are.
func (a *App) refreshSettingsMouseCapture() {
	m := a.modal
	if m == nil || m.Title != "Settings" {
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
