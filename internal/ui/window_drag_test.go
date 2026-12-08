package ui

import (
	"path/filepath"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
)

func paneTabPoint(t *testing.T, a *App, paneID int, docPath string) (int, int) {
	t.Helper()
	a.draw()
	for _, tab := range a.paneTabHits {
		if (paneID == 0 || tab.PaneID == paneID) && tab.Doc != nil && tab.Doc.Path == docPath {
			return tab.X + 2, tab.Y
		}
	}
	t.Fatalf("tab %q not visible in pane %d", docPath, paneID)
	return 0, 0
}

func performDrag(a *App, startX, startY, endX, endY int) {
	a.mouse(tcell.NewEventMouse(startX, startY, tcell.Button1, 0))
	a.draw()
	midX := (startX + endX) / 2
	midY := (startY + endY) / 2
	a.mouse(tcell.NewEventMouse(midX, midY, tcell.Button1, 0))
	a.draw()
	a.mouse(tcell.NewEventMouse(endX, endY, tcell.Button1, 0))
	a.draw()
	a.mouse(tcell.NewEventMouse(endX, endY, 0, 0))
	a.draw()
}

func TestEditorTabFourWayDragSplitCrossPaneMoveAndEscCancel(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()

	docs := layoutDocs(t, a)
	a.activate(docs[0])
	a.draw()
	p0 := a.activeEditorPane()

	// 1. Drag docs[2] to the BOTTOM edge of p0 -> creates vertical split (Top / Bottom).
	sx, sy := paneTabPoint(t, a, p0.ID, docs[2].Path)
	performDrag(a, sx, sy, p0.BodyRect.X+p0.BodyRect.W/2, p0.BodyRect.Y+p0.BodyRect.H-1)
	if len(a.editorPanes()) != 2 || a.paneRoot.Axis != splitVertical {
		t.Fatalf("bottom edge drop did not create vertical split: panes=%d axis=%v", len(a.editorPanes()), a.paneRoot.Axis)
	}
	botPane := a.activeEditorPane()
	if botPane.ActiveDoc != docs[2] || p0.ActiveDoc != docs[0] || p0.hasDoc(docs[2]) {
		t.Fatalf("bottom edge split did not move docs[2] cleanly: top=%q bot=%q", p0.ActiveDoc.Name(), botPane.ActiveDoc.Name())
	}

	// 2. Drag docs[1] from p0 onto the LEFT edge of botPane -> nested 3-pane split!
	sx, sy = paneTabPoint(t, a, p0.ID, docs[1].Path)
	performDrag(a, sx, sy, botPane.BodyRect.X+2, botPane.BodyRect.Y+botPane.BodyRect.H/2)
	if len(a.editorPanes()) != 3 {
		t.Fatalf("dragging tab to left edge of already-split pane expected 3 panes, got %d", len(a.editorPanes()))
	}
	botLeft := a.activeEditorPane()
	if botLeft.ActiveDoc != docs[1] || botLeft.Rect.X >= botPane.Rect.X {
		t.Fatalf("left-edge nested split geometry wrong: botLeft=%+v botPane=%+v", botLeft.Rect, botPane.Rect)
	}

	// 3. Drag docs[1] (sole tab of botLeft) into p0's tab bar at slot 0 -> moves tab & auto-collapses botLeft!
	sx, sy = paneTabPoint(t, a, botLeft.ID, docs[1].Path)
	performDrag(a, sx, sy, p0.TabBarRect.X+1, p0.TabBarRect.Y)
	if len(a.editorPanes()) != 2 {
		t.Fatalf("moving sole tab across panes did not auto-collapse source pane: panes=%d", len(a.editorPanes()))
	}
	if len(p0.Tabs) != 2 || p0.Tabs[0] != docs[1] || p0.Tabs[1] != docs[0] {
		t.Fatalf("cross-pane tab drop at slot 0 produced wrong tab order: %+v", p0.Tabs)
	}

	// 4. Start dragging docs[0] from p0 (currently on docs[1]), then press Esc -> cancels AND restores docs[1]!
	a.activateDocInPane(p0, docs[1])
	a.draw()
	sx, sy = paneTabPoint(t, a, p0.ID, docs[0].Path)
	a.mouse(tcell.NewEventMouse(sx, sy, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(botPane.BodyRect.X+botPane.BodyRect.W/2, botPane.BodyRect.Y+botPane.BodyRect.H/2, tcell.Button1, 0))
	a.draw()
	if a.tabDrag == nil || !a.tabDrag.Moving {
		t.Fatal("tab drag did not activate before Esc")
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	a.mouse(tcell.NewEventMouse(botPane.BodyRect.X+botPane.BodyRect.W/2, botPane.BodyRect.Y+botPane.BodyRect.H/2, 0, 0))
	a.draw()
	if a.tabDrag != nil || p0.ActiveDoc != docs[1] || len(a.editorPanes()) != 2 {
		t.Fatalf("Esc cancel did not restore previous active tab in source pane: drag=%v active=%q panes=%d", a.tabDrag, p0.ActiveDoc.Name(), len(a.editorPanes()))
	}
}

func TestPaneHeaderDragSwapMergeAndRootDock(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()

	docs := layoutDocs(t, a)
	a.activate(docs[0])
	p0 := a.activeEditorPane()
	p1 := a.splitPaneWithDoc(p0, splitHorizontal, false, docs[2], p0, false)
	a.draw()

	origP0X := p0.Rect.X
	origP1X := p1.Rect.X
	if origP0X >= origP1X {
		t.Fatalf("expected p0 left of p1: %d vs %d", origP0X, origP1X)
	}

	// 1. Drag p1's breadcrumb header onto p0's center -> swaps p0 and p1!
	performDrag(a, p1.HeaderRect.X+4, p1.HeaderRect.Y, p0.BodyRect.X+p0.BodyRect.W/2, p0.BodyRect.Y+p0.BodyRect.H/2)
	if p1.Rect.X >= p0.Rect.X {
		t.Fatalf("pane header center drop did not swap panes: p1.X=%d p0.X=%d", p1.Rect.X, p0.Rect.X)
	}

	// 2. Drag p0's empty tab bar to workspace outer bottom edge (rootBottom) -> root-level vertical dock!
	performDrag(a, p0.HeaderRect.X+4, p0.HeaderRect.Y, a.workArea.X+a.workArea.W/2, a.workArea.Y+a.workArea.H-1)
	if a.paneRoot.Axis != splitVertical || p0.Rect.Y <= p1.Rect.Y {
		t.Fatalf("outer workspace bottom edge drop did not root-dock p0 below p1: axis=%v p0=%+v p1=%+v", a.paneRoot.Axis, p0.Rect, p1.Rect)
	}

	// 3. Drag p0's breadcrumb header onto p1's tab bar -> merges all tabs from p0 into p1!
	performDrag(a, p0.HeaderRect.X+4, p0.HeaderRect.Y, p1.TabBarRect.X+2, p1.TabBarRect.Y)
	if len(a.editorPanes()) != 1 || len(p1.Tabs) != 3 {
		t.Fatalf("dropping pane onto another pane's tab bar did not merge tabs: panes=%d tabs=%d", len(a.editorPanes()), len(p1.Tabs))
	}
}

func TestTerminalHeaderAndSessionDragCombineWithEditors(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()
	a.cfg.Shell = testShell()

	a.showTerminal()
	a.draw()
	term1 := a.terminalActive
	a.newTerminal()
	a.draw()
	term2 := a.terminalActive
	if term1 == nil || term2 == nil || term1 == term2 {
		t.Fatal("failed to start two terminal sessions")
	}
	sess1, sess2 := term1.session, term2.session
	edPane := a.activeEditorPane()
	bottomTermPane := a.paneForTerminalTab(term2)

	// 1. Drag terminal 2's session switcher button onto editor's right edge -> splits terminal 2 beside editor!
	var switchBtn button
	for _, b := range a.buttons {
		if b.Command == "terminal.switch" && b.PaneID == bottomTermPane.ID {
			switchBtn = b
			break
		}
	}
	if switchBtn.W == 0 {
		t.Fatal("terminal.switch button not found")
	}
	performDrag(a, switchBtn.X+2, switchBtn.Y, edPane.BodyRect.X+edPane.BodyRect.W-2, edPane.BodyRect.Y+edPane.BodyRect.H/2)

	rightTermPane := a.paneForTerminalTab(term2)
	if rightTermPane == nil || rightTermPane.ID == bottomTermPane.ID {
		t.Fatal("dragging terminal session button onto editor edge did not detach into new terminal pane")
	}
	if len(a.visibleTerminalPanes()) != 2 {
		t.Fatalf("expected 2 simultaneous visible terminal panes, got %d", len(a.visibleTerminalPanes()))
	}
	if term1.session != sess1 || term2.session != sess2 || term1.closed || term2.closed {
		t.Fatal("dragging terminal session restarted or closed PTYs")
	}
	if rightTermPane.Rect.X <= edPane.Rect.X {
		t.Fatalf("expected detached terminal to be right of editor: term=%+v ed=%+v", rightTermPane.Rect, edPane.Rect)
	}

	// 2. Drag right terminal's empty header space onto bottom terminal's header -> merges sessions back without restart!
	dragStartX := rightTermPane.HeaderRect.X + rightTermPane.HeaderRect.W/2
	// Pick an x on rightTermPane.HeaderRect that is not covered by a button.
	for cx := rightTermPane.HeaderRect.X + 1; cx < rightTermPane.HeaderRect.X+rightTermPane.HeaderRect.W-1; cx++ {
		hitBtn := false
		for _, b := range a.buttons {
			if b.contains(cx, rightTermPane.HeaderRect.Y) {
				hitBtn = true
				break
			}
		}
		if !hitBtn {
			dragStartX = cx
			break
		}
	}
	performDrag(a, dragStartX, rightTermPane.HeaderRect.Y, bottomTermPane.HeaderRect.X+bottomTermPane.HeaderRect.W/2, bottomTermPane.HeaderRect.Y)
	if len(a.visibleTerminalPanes()) != 1 || len(bottomTermPane.Terms) != 2 {
		t.Fatalf("merging terminal panes failed: vis=%d terms=%d", len(a.visibleTerminalPanes()), len(bottomTermPane.Terms))
	}
	if term1.session != sess1 || term2.session != sess2 {
		t.Fatal("merging terminal panes restarted shell sessions")
	}

	// 3. Drag bottom terminal pane header to editor's LEFT edge -> docks terminal on the left!
	dragStartX = bottomTermPane.HeaderRect.X + bottomTermPane.HeaderRect.W/2
	for cx := bottomTermPane.HeaderRect.X + 1; cx < bottomTermPane.HeaderRect.X+bottomTermPane.HeaderRect.W-1; cx++ {
		hitBtn := false
		for _, b := range a.buttons {
			if b.contains(cx, bottomTermPane.HeaderRect.Y) {
				hitBtn = true
				break
			}
		}
		if !hitBtn {
			dragStartX = cx
			break
		}
	}
	performDrag(a, dragStartX, bottomTermPane.HeaderRect.Y, edPane.BodyRect.X+2, edPane.BodyRect.Y+edPane.BodyRect.H/2)
	if bottomTermPane.Rect.X >= edPane.Rect.X {
		t.Fatalf("dragging terminal header to editor left edge did not dock left: term=%+v ed=%+v", bottomTermPane.Rect, edPane.Rect)
	}
	if term1.session != sess1 || term2.session != sess2 {
		t.Fatal("docking terminal left restarted shell sessions")
	}
}

func TestExplorerFileDragToSplitPreservesSourcePaneAndCancelsCleanly(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()

	f1 := filepath.Join(a.root, "alpha.go")
	f2 := filepath.Join(a.root, "beta.go")
	f3 := filepath.Join(a.root, "gamma.go")
	writeOpenFixture(t, f1, "package alpha\n")
	writeOpenFixture(t, f2, "package beta\n")
	writeOpenFixture(t, f3, "package gamma\n")

	if err := a.open(f1); err != nil {
		t.Fatal(err)
	}
	a.closeDocument(a.docs[0]) // remove initial untitled
	a.view().Set(8, false)
	a.scanTree()
	waitUpdates(t, a, func() bool { return treeContains(a, f2) && treeContains(a, f3) })
	a.draw()

	p0 := a.activeEditorPane()
	origDoc := p0.ActiveDoc
	origHead := p0.activeView().Head()

	explorerRowFor := func(targetPath string) (int, int) {
		a.draw()
		for i, entry := range a.tree {
			if entry.Path == targetPath {
				return a.sideRect.X + 6, a.sideRect.Y + 3 + (i - a.treeTop)
			}
		}
		t.Fatalf("file %q not found in Explorer tree", targetPath)
		return 0, 0
	}

	// 1. Drag beta.go from Explorer to right edge of p0 -> splits right, keeps alpha.go untouched on left!
	sx, sy := explorerRowFor(f2)
	performDrag(a, sx, sy, p0.BodyRect.X+p0.BodyRect.W-2, p0.BodyRect.Y+p0.BodyRect.H/2)
	if len(a.editorPanes()) != 2 {
		t.Fatalf("explorer drag to right edge did not create split: panes=%d", len(a.editorPanes()))
	}
	rightPane := a.activeEditorPane()
	if rightPane.ActiveDoc == nil || rightPane.ActiveDoc.Path != f2 || a.isPreviewDoc(rightPane.ActiveDoc) {
		t.Fatalf("dropped explorer file should open editable in right pane: doc=%v preview=%v", rightPane.ActiveDoc, a.isPreviewDoc(rightPane.ActiveDoc))
	}
	if p0.ActiveDoc != origDoc || p0.activeView().Head() != origHead || p0.hasDoc(rightPane.ActiveDoc) {
		t.Fatalf("explorer drag polluted source pane: active=%q head=%d tabs=%d", p0.ActiveDoc.Name(), p0.activeView().Head(), len(p0.Tabs))
	}

	// 2. Start dragging gamma.go from Explorer and press Esc -> cancels and restores rightPane to beta.go!
	sx, sy = explorerRowFor(f3)
	a.mouse(tcell.NewEventMouse(sx, sy, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(rightPane.BodyRect.X+rightPane.BodyRect.W/2, rightPane.BodyRect.Y+rightPane.BodyRect.H/2, tcell.Button1, 0))
	a.draw()
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	a.mouse(tcell.NewEventMouse(rightPane.BodyRect.X+rightPane.BodyRect.W/2, rightPane.BodyRect.Y+rightPane.BodyRect.H/2, 0, 0))
	a.draw()
	if a.tabDrag != nil || rightPane.ActiveDoc.Path != f2 || len(a.editorPanes()) != 2 {
		t.Fatalf("Esc cancel on Explorer drag did not restore previous state: drag=%v active=%q panes=%d", a.tabDrag, rightPane.ActiveDoc.Path, len(a.editorPanes()))
	}
}

func TestExplorerDragDefersPreviewAndPreservesPreviousPreviewOnEsc(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()

	alphaPath := filepath.Join(a.root, "alpha.txt")
	betaPath := filepath.Join(a.root, "beta.txt")
	writeOpenFixture(t, alphaPath, "alpha preview line one\nline two\n")
	writeOpenFixture(t, betaPath, "beta file contents\n")

	a.scanTree()
	waitUpdates(t, a, func() bool { return treeContains(a, alphaPath) && treeContains(a, betaPath) })
	a.draw()

	explorerRowFor := func(targetPath string) (int, int) {
		a.draw()
		for i, entry := range a.tree {
			if entry.Path == targetPath {
				return a.sideRect.X + 6, a.sideRect.Y + 3 + (i - a.treeTop)
			}
		}
		t.Fatalf("file %q not found in Explorer tree", targetPath)
		return 0, 0
	}

	// 1. Plain click alpha.txt -> opens preview on mouse-up, then move cursor inside preview.
	ax, ay := explorerRowFor(alphaPath)
	click(a, ax, ay)
	a.draw()
	alphaDoc := a.preview
	if alphaDoc == nil || alphaDoc.Path != alphaPath || a.view().Doc != alphaDoc {
		t.Fatalf("clicking alpha.txt did not open preview: preview=%v active=%v", alphaDoc, a.view().Doc)
	}
	a.view().Set(7, false)
	if a.view().Head() != 7 {
		t.Fatalf("failed to set preview cursor: head=%d", a.view().Head())
	}

	// 2. Mouse-down on beta.txt and drag past threshold -> must NOT replace alpha.txt preview yet!
	bx, by := explorerRowFor(betaPath)
	p0 := a.activeEditorPane()
	a.mouse(tcell.NewEventMouse(bx, by, tcell.Button1, 0))
	if a.preview != alphaDoc || a.view().Doc != alphaDoc || a.view().Head() != 7 || a.openDocByPath(betaPath) != nil {
		t.Fatalf("mouse-down on beta.txt prematurely replaced alpha preview: preview=%v active=%v head=%d betaOpen=%v",
			a.preview, a.view().Doc, a.view().Head(), a.openDocByPath(betaPath) != nil)
	}

	a.mouse(tcell.NewEventMouse(p0.BodyRect.X+p0.BodyRect.W/2, p0.BodyRect.Y+p0.BodyRect.H/2, tcell.Button1, 0))
	a.draw()
	if a.tabDrag == nil || !a.tabDrag.Moving {
		t.Fatalf("expected active moving drag for beta.txt, got %+v", a.tabDrag)
	}
	if a.preview != alphaDoc || a.view().Doc != alphaDoc || a.view().Head() != 7 {
		t.Fatalf("dragging beta.txt disturbed alpha preview: preview=%v active=%v head=%d", a.preview, a.view().Doc, a.view().Head())
	}

	// 3. Cancel with Esc and release mouse -> alpha.txt preview and cursor remain intact, beta.txt never opened!
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	a.mouse(tcell.NewEventMouse(p0.BodyRect.X+p0.BodyRect.W/2, p0.BodyRect.Y+p0.BodyRect.H/2, 0, 0))
	a.draw()
	if a.tabDrag != nil {
		t.Fatalf("Esc did not cancel Explorer drag: %+v", a.tabDrag)
	}
	if a.preview != alphaDoc || a.view().Doc != alphaDoc || a.view().Head() != 7 {
		t.Fatalf("Esc cancel lost alpha preview or cursor: preview=%v active=%v head=%d", a.preview, a.view().Doc, a.view().Head())
	}
	if a.openDocByPath(betaPath) != nil {
		t.Fatal("cancelled Explorer drag left beta.txt open in workspace")
	}

	// 4. Plain click on beta.txt still opens beta.txt preview on mouse-up.
	bx, by = explorerRowFor(betaPath)
	click(a, bx, by)
	a.draw()
	if a.preview == nil || a.preview.Path != betaPath || a.view().Doc != a.preview {
		t.Fatalf("plain click on beta.txt did not open preview on mouse-up: preview=%v active=%v", a.preview, a.view().Doc)
	}
}
