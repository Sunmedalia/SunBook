package ui

import (
	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

// Layer is a Helix-style composable UI overlay drawn above the base workbench.
// Layers render bottom-to-top and intercept keyboard/mouse events top-to-bottom.
type Layer interface {
	Active(a *App) bool
	Render(a *App)
	HandleKey(a *App, e *tcell.EventKey, name string) bool
	HandleMouse(a *App, x, y int, fresh bool, wheel int) bool
}

// overlayCompositor manages both built-in overlays (completion, modal,
// terminal session menu) and dynamically pushed transient layers.
type overlayCompositor struct {
	builtin []Layer
	custom  []Layer
}

func newOverlayCompositor() overlayCompositor {
	return overlayCompositor{
		builtin: []Layer{
			completionOverlay{},
			snippetChoiceOverlay{},
			signatureFloatOverlay{},
			hoverFloatOverlay{},
			editorFindOverlay{},
			terminalFindOverlay{},
			pluginPopoverOverlay{},
			modalOverlay{},
			terminalMenuOverlay{},
		},
	}
}

func (c *overlayCompositor) Push(l Layer) {
	if l != nil {
		c.custom = append(c.custom, l)
	}
}

func (c *overlayCompositor) Pop() Layer {
	if len(c.custom) == 0 {
		return nil
	}
	l := c.custom[len(c.custom)-1]
	c.custom[len(c.custom)-1] = nil
	c.custom = c.custom[:len(c.custom)-1]
	return l
}

func (c *overlayCompositor) Render(a *App) {
	for _, l := range c.builtin {
		if l.Active(a) {
			l.Render(a)
		}
	}
	for _, l := range c.custom {
		if l.Active(a) {
			l.Render(a)
		}
	}
}

func (c *overlayCompositor) HandleKey(a *App, e *tcell.EventKey, name string) bool {
	for i := len(c.custom) - 1; i >= 0; i-- {
		if c.custom[i].Active(a) && c.custom[i].HandleKey(a, e, name) {
			return true
		}
	}
	for i := len(c.builtin) - 1; i >= 0; i-- {
		if c.builtin[i].Active(a) && c.builtin[i].HandleKey(a, e, name) {
			return true
		}
	}
	return false
}

// HandleMouse dispatches mouse events to active overlays top-to-bottom.
// Built-in overlays below the scrollbar check (such as modal) are invoked
// after scrollbar hit-testing so modal body scrollbars remain draggable.
func (c *overlayCompositor) HandleTopMouse(a *App, x, y int, fresh bool, wheel int) bool {
	for i := len(c.custom) - 1; i >= 0; i-- {
		if c.custom[i].Active(a) && c.custom[i].HandleMouse(a, x, y, fresh, wheel) {
			return true
		}
	}
	if a.terminalMenu != nil {
		return (terminalMenuOverlay{}).HandleMouse(a, x, y, fresh, wheel)
	}
	if a.modal == nil {
		if (pluginPopoverOverlay{}).Active(a) && (pluginPopoverOverlay{}).HandleMouse(a, x, y, fresh, wheel) {
			return true
		}
		if (terminalFindOverlay{}).Active(a) && (terminalFindOverlay{}).HandleMouse(a, x, y, fresh, wheel) {
			return true
		}
		if (editorFindOverlay{}).Active(a) && (editorFindOverlay{}).HandleMouse(a, x, y, fresh, wheel) {
			return true
		}
		if (hoverFloatOverlay{}).Active(a) && (hoverFloatOverlay{}).HandleMouse(a, x, y, fresh, wheel) {
			return true
		}
		if (signatureFloatOverlay{}).Active(a) && (signatureFloatOverlay{}).HandleMouse(a, x, y, fresh, wheel) {
			return true
		}
		if (snippetChoiceOverlay{}).Active(a) && (snippetChoiceOverlay{}).HandleMouse(a, x, y, fresh, wheel) {
			return true
		}
		if (completionOverlay{}).Active(a) && (completionOverlay{}).HandleMouse(a, x, y, fresh, wheel) {
			return true
		}
	}
	return false
}

func (c *overlayCompositor) HandleModalMouse(a *App, x, y int, fresh bool, wheel int) bool {
	if a.modal != nil {
		return (modalOverlay{}).HandleMouse(a, x, y, fresh, wheel)
	}
	return false
}

type completionOverlay struct{}

func (completionOverlay) Active(a *App) bool { return a.completion != nil }
func (completionOverlay) Render(a *App)      { a.drawCompletion() }
func (completionOverlay) HandleKey(a *App, _ *tcell.EventKey, _ string) bool {
	// Completion keys are handled within editorKey so typing updates the buffer.
	return false
}
func (completionOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	return a.handleCompletionMouse(x, y, fresh, wheel)
}

type modalOverlay struct{}

func (modalOverlay) Active(a *App) bool { return a.modal != nil }
func (modalOverlay) Render(a *App)      { a.drawModal() }
func (modalOverlay) HandleKey(a *App, e *tcell.EventKey, name string) bool {
	a.modalKey(e, name)
	return true
}
func (modalOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	m := a.modal
	if a.openNavigationMouse(m, x, y, fresh) {
		return true
	}
	if a.pluginStoreMouse(m, x, y, fresh, wheel) {
		return true
	}
	if a.appUpdateMouse(m, x, y, fresh, wheel) {
		return true
	}
	if fresh && m.InputEnabled && m.InputRect.contains(x, y) {
		if m.Secret {
			m.Cursor = text.Snap(m.Input, min(len(m.Input), m.InputOffset+max(0, x-m.InputRect.X)))
		} else {
			m.Cursor = m.InputOffset + text.Offset(m.Input[m.InputOffset:], x-m.InputRect.X, a.cfg.TabSize)
		}
		return true
	}
	if wheel != 0 {
		if m.Preview != nil && m.Preview.Rect.contains(x, y) {
			a.scrollPickerPreview(m, wheel)
			return true
		}
		if m.FontPreview != nil && m.FontPreview.Rect.contains(x, y) {
			a.scrollFontPreview(m, wheel)
			return true
		}
		if m.IconPreview != nil && m.IconPreview.Rect.contains(x, y) {
			a.scrollIconPreview(m, wheel)
			return true
		}
		if m.ThemePreview != nil && m.ThemePreview.Rect.contains(x, y) {
			a.scrollThemePreview(m, wheel)
			return true
		}
		if len(m.Body) > 0 && len(m.Items) > 0 {
			m.BodyTop = max(0, min(max(0, len(m.Body)-max(1, m.BodyH)), m.BodyTop+wheel))
		} else if len(m.Visible) > 0 {
			prev := m.Selected
			m.Selected = max(0, min(m.Selected+wheel, len(m.Visible)-1))
			if m.Store != nil && m.Selected != prev {
				m.Store.DetailTop = 0
			}
			a.syncPickerPreview(m)
			if m.Selected != prev {
				resetFontPreviewScroll(m)
				resetIconPreviewScroll(m)
				a.syncThemePreview(m)
			}
		} else {
			m.Top = max(0, min(m.Top+wheel, max(0, len(m.Body)-1)))
		}
	}
	listRight := a.modalRect.X + a.modalRect.W - 1
	if m.ListW > 0 {
		listRight = a.modalRect.X + m.ListW
	}
	if fresh && x > a.modalRect.X && x < listRight && y >= m.ListY && y < m.ListY+m.ListH {
		idx := y - m.ListY + m.Top
		if idx >= 0 && idx < len(m.Visible) {
			m.Selected = idx
			if m.Open != nil {
				m.Open.EditingPath = false
				m.Open.SelectPath = false
			}
			a.modalAccept()
		}
	}
	return true
}

type terminalMenuOverlay struct{}

func (terminalMenuOverlay) Active(a *App) bool { return a.terminalMenu != nil }
func (terminalMenuOverlay) Render(a *App)      { a.drawTerminalMenu() }
func (terminalMenuOverlay) HandleKey(a *App, _ *tcell.EventKey, name string) bool {
	return a.terminalMenuKey(name)
}
func (terminalMenuOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	a.terminalMenuMouse(x, y, fresh, wheel)
	if fresh {
		// Consume the matching release too, even after selection closes the
		// menu: it must not become a mouse event in the shell underneath.
		a.drag = "terminalMenu"
	}
	return true
}
