package ui

import (
	"testing"

	"github.com/gdamore/tcell/v3"
)

type probeLayer struct {
	active      bool
	rendered    int
	keys        []string
	mouseHits   int
	consumeKeys bool
}

func (l *probeLayer) Active(*App) bool { return l.active }
func (l *probeLayer) Render(*App)      { l.rendered++ }
func (l *probeLayer) HandleKey(_ *App, _ *tcell.EventKey, name string) bool {
	l.keys = append(l.keys, name)
	return l.consumeKeys
}
func (l *probeLayer) HandleMouse(*App, int, int, bool, int) bool {
	l.mouseHits++
	return true
}

func TestOverlayCompositorDispatchesTopToBottomAndRendersBottomToTop(t *testing.T) {
	a, _ := testApp(t)
	a.help() // activates built-in modal overlay
	custom := &probeLayer{active: true, consumeKeys: true}
	a.overlays.Push(custom)

	a.draw()
	if custom.rendered != 1 {
		t.Fatalf("custom layer rendered %d times, want 1", custom.rendered)
	}

	// Escape should be intercepted by custom layer and NOT close underlying modal.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if len(custom.keys) != 1 || custom.keys[0] != "escape" || a.modal == nil {
		t.Fatalf("custom layer did not intercept key above modal: keys=%v modal=%v", custom.keys, a.modal)
	}

	// Mouse click should also hit custom layer first.
	click(a, 10, 10)
	if custom.mouseHits == 0 {
		t.Fatal("custom layer did not intercept mouse event")
	}

	// After popping custom layer, Escape closes the built-in modal normally.
	a.overlays.Pop()
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.modal != nil {
		t.Fatal("modal should close after custom overlay is popped")
	}
}
