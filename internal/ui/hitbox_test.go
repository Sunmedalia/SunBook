package ui

import (
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
)

func TestHitboxRegistryZOrderAndOpaqueBarriers(t *testing.T) {
	var reg HitboxRegistry

	reg.Add(Hitbox{Rect: rect{0, 0, 20, 5}, Layer: hitLayerChrome, Kind: hitPaneTab, ID: "tab", Opaque: true})
	reg.Add(Hitbox{Rect: rect{5, 0, 5, 1}, Layer: hitLayerControl, Kind: hitButton, ID: "btn1", Opaque: true, WheelPass: true})
	reg.Add(Hitbox{Rect: rect{5, 0, 5, 1}, Layer: hitLayerControl, Kind: hitButton, ID: "btn2", Opaque: true, WheelPass: true})
	reg.Add(Hitbox{Rect: rect{6, 0, 1, 5}, Layer: hitLayerScrollbar, Kind: hitScrollbar, ID: "editor", Opaque: true})
	reg.Add(Hitbox{Rect: rect{6, 0, 1, 5}, Layer: hitLayerModalScrollbar, Kind: hitScrollbar, ID: "modal", Opaque: true})

	// Highest Z-layer wins.
	top, ok := reg.HitTop(6, 0, nil)
	if !ok || top.ID != "modal" {
		t.Fatalf("HitTop(6,0) = (%+v, %v), want modal scrollbar", top, ok)
	}

	// Same-layer painter's order: later-registered btn2 beats btn1.
	ctrl, ok := reg.HitTop(5, 0, func(hb Hitbox) bool { return hb.Layer == hitLayerControl })
	if !ok || ctrl.ID != "btn2" {
		t.Fatalf("HitTop(5,0, control) = (%+v, %v), want btn2", ctrl, ok)
	}

	// Non-wheel walk stops at Opaque control barrier (does not reach chrome tab).
	var visited []string
	reg.Walk(5, 0, false, func(hb Hitbox) bool {
		visited = append(visited, hb.ID)
		return false
	})
	if len(visited) != 1 || visited[0] != "btn2" {
		t.Fatalf("non-wheel Walk(5,0) = %v, want [btn2]", visited)
	}

	// Wheel walk passes through WheelPass buttons down to tab.
	visited = visited[:0]
	reg.Walk(5, 0, true, func(hb Hitbox) bool {
		visited = append(visited, hb.ID)
		return false
	})
	if len(visited) != 3 || visited[0] != "btn2" || visited[1] != "btn1" || visited[2] != "tab" {
		t.Fatalf("wheel Walk(5,0) = %v, want [btn2 btn1 tab]", visited)
	}

	// Reset clears hitboxes and anchors cleanly.
	reg.AddAnchor("plugin.statusbar:demo", rect{10, 20, 8, 1})
	if got, ok := reg.Anchor("plugin.statusbar:demo"); !ok || got.W != 8 {
		t.Fatalf("Anchor lookup failed: (%+v, %v)", got, ok)
	}
	reg.Reset()
	if _, ok := reg.HitTop(6, 0, nil); ok {
		t.Fatal("expected HitTop to return false after Reset")
	}
	if _, ok := reg.Anchor("plugin.statusbar:demo"); ok {
		t.Fatal("expected Anchor to be cleared after Reset")
	}
}

func TestHitboxRegistrySteadyStateZeroAllocs(t *testing.T) {
	var reg HitboxRegistry
	b := button{rect: rect{1, 0, 8, 1}, Command: "file.open", Hint: "Open"}
	tab := paneTabHit{rect: rect{10, 1, 12, 1}, PaneID: 1}
	act := paneActionHit{rect: rect{24, 1, 3, 1}, PaneID: 1, Action: "splitRight", Hint: "Split Right"}

	// Warm up backing slice capacities.
	reg.AddButton(b)
	reg.AddPaneTab(tab)
	reg.AddPaneAction(act)
	reg.Reset()

	allocs := testing.AllocsPerRun(200, func() {
		reg.Reset()
		reg.AddButton(b)
		reg.AddPaneTab(tab)
		reg.AddPaneAction(act)
		_, _ = reg.HitTop(2, 0, nil)
	})
	if allocs > 0 {
		t.Fatalf("HitboxRegistry steady-state Reset+Add+HitTop allocated %.1f times/op, want 0", allocs)
	}
}

func TestHitboxHoverOpaquePreservesButtonAndPaneActionHint(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 32})
	a.screen.Sync()
	a.splitEditor()
	a.showTerminal()
	a.draw()

	// Hovering over a pane action inside an editor's TabBarRect must NOT have its
	// hoverHint clobbered by the empty tab bar drag hint underneath.
	var splitAct Hitbox
	found := false
	for _, hb := range a.hitboxes.boxes {
		if hb.Kind == hitPaneAction {
			splitAct = hb
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected paneAction hitbox in split workspace")
	}
	a.mouse(tcell.NewEventMouse(splitAct.Rect.X, splitAct.Rect.Y, tcell.ButtonNone, tcell.ModNone))
	if a.hoverHint != splitAct.Hint {
		t.Fatalf("paneAction hoverHint clobbered: got %q, want %q", a.hoverHint, splitAct.Hint)
	}

	// Hovering over a terminal panel header button must NOT have its hoverHint
	// clobbered by the panel header drag hint underneath.
	var hideBtn Hitbox
	foundBtn := false
	for _, hb := range a.hitboxes.boxes {
		if hb.Kind == hitButton && hb.ID == "view.hidePanel" {
			hideBtn = hb
			foundBtn = true
			break
		}
	}
	if !foundBtn {
		t.Fatal("expected view.hidePanel button hitbox")
	}
	a.mouse(tcell.NewEventMouse(hideBtn.Rect.X, hideBtn.Rect.Y, tcell.ButtonNone, tcell.ModNone))
	if a.hoverHint != hideBtn.Hint {
		t.Fatalf("panel header button hoverHint clobbered: got %q, want %q", a.hoverHint, hideBtn.Hint)
	}
}
