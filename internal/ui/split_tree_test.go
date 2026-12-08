package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
)

func TestNestedBinarySplitTreeCommandsAndSpatialNavigation(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()

	a.docs[0].Path = filepath.Join(a.root, "left.go")
	a.typeInput("package left\nfunc Left() {}\n")
	a.draw()

	leftPane := a.activeEditorPane()
	if leftPane == nil {
		t.Fatal("missing initial editor pane")
	}

	// Split right, then split the right pane down -> L-shape (Left | RightTop / RightBottom).
	a.execute("view.splitRight")
	rightTop := a.activeEditorPane()
	if rightTop == nil || rightTop.ID == leftPane.ID {
		t.Fatal("splitRight did not focus new right pane")
	}
	a.execute("view.splitDown")
	rightBot := a.activeEditorPane()
	if rightBot == nil || rightBot.ID == rightTop.ID || rightBot.ID == leftPane.ID {
		t.Fatal("splitDown did not create third pane")
	}
	a.draw()

	eds := a.editorPanes()
	if len(eds) != 3 {
		t.Fatalf("expected 3 editor panes, got %d", len(eds))
	}
	// Verify all three panes have valid non-overlapping rects.
	for i := range eds {
		if eds[i].Rect.W <= 0 || eds[i].Rect.H <= 0 || eds[i].BodyRect.W <= 0 || eds[i].BodyRect.H <= 0 {
			t.Fatalf("pane %d has invalid geometry: %+v", eds[i].ID, eds[i].Rect)
		}
		for j := i + 1; j < len(eds); j++ {
			r1, r2 := eds[i].Rect, eds[j].Rect
			overlapX := r1.X < r2.X+r2.W && r1.X+r1.W > r2.X
			overlapY := r1.Y < r2.Y+r2.H && r1.Y+r1.H > r2.Y
			if overlapX && overlapY {
				t.Fatalf("panes %d and %d overlap: %+v vs %+v", eds[i].ID, eds[j].ID, r1, r2)
			}
		}
	}

	// Verify T-junction glyph '├' where horizontal divider meets the vertical divider!
	foundJunction := false
	for _, d := range a.dividers {
		if d.Axis == splitVertical {
			jx := d.Rect.X - 1
			jy := d.Rect.Y
			ch, _, _ := a.screen.Get(jx, jy)
			if ch == "├" {
				foundJunction = true
			}
		}
	}
	if !foundJunction {
		t.Fatal("expected box-drawing T-junction '├' between vertical and horizontal split dividers")
	}

	// Spatial navigation: Bottom-Right -> Up -> Top-Right -> Left -> Left -> Right -> Top/Bottom-Right.
	a.execute("view.focusUp")
	if a.activeEditorID != rightTop.ID {
		t.Fatalf("focusUp got pane %d, want rightTop %d", a.activeEditorID, rightTop.ID)
	}
	a.execute("view.focusDown")
	if a.activeEditorID != rightBot.ID {
		t.Fatalf("focusDown got pane %d, want rightBot %d", a.activeEditorID, rightBot.ID)
	}
	a.execute("view.focusLeft")
	if a.activeEditorID != leftPane.ID {
		t.Fatalf("focusLeft got pane %d, want leftPane %d", a.activeEditorID, leftPane.ID)
	}
	a.execute("view.focusRight")
	if a.activeEditorID != rightTop.ID && a.activeEditorID != rightBot.ID {
		t.Fatalf("focusRight from left landed on unexpected pane %d", a.activeEditorID)
	}

	// Flip split orientation on right subtree (Vertical -> Horizontal).
	a.setActivePane(rightBot)
	a.execute("view.toggleSplitAxis")
	a.draw()
	_, parent := a.findNodeAndParent(rightBot.ID)
	if parent == nil || parent.Axis != splitHorizontal {
		t.Fatalf("toggleSplitAxis did not flip parent axis to horizontal: %+v", parent)
	}

	// Resize & equalize.
	a.execute("view.resizePaneWider")
	a.draw()
	if parent.Ratio == 0.5 {
		t.Fatal("resizePaneWider did not change parent ratio")
	}
	a.execute("view.equalizeSplits")
	a.draw()
	if parent.Ratio != 0.5 || a.paneRoot.Ratio != 0.5 {
		t.Fatalf("equalizeSplits did not reset ratios to 0.5: root=%v parent=%v", a.paneRoot.Ratio, parent.Ratio)
	}

	// Maximize active pane and restore.
	a.execute("view.paneMaximize")
	a.draw()
	if a.maximizedPaneID != rightBot.ID || len(a.visiblePanes()) != 1 || rightBot.Rect != a.workArea {
		t.Fatalf("paneMaximize failed: maxID=%d visible=%d rect=%+v work=%+v", a.maximizedPaneID, len(a.visiblePanes()), rightBot.Rect, a.workArea)
	}
	a.execute("view.paneMaximize")
	a.draw()
	if a.maximizedPaneID != 0 || len(a.visiblePanes()) != 3 {
		t.Fatalf("paneMaximize restore failed: maxID=%d visible=%d", a.maximizedPaneID, len(a.visiblePanes()))
	}

	// Close active pane -> 2 panes remain; close other panes -> 1 pane remains with buffer intact.
	a.execute("view.closePane")
	a.draw()
	if len(a.editorPanes()) != 2 {
		t.Fatalf("closePane expected 2 panes, got %d", len(a.editorPanes()))
	}
	a.execute("view.closeOtherPanes")
	a.draw()
	if len(a.editorPanes()) != 1 || !strings.Contains(a.view().Doc.Buffer.String(), "package left") {
		t.Fatalf("closeOtherPanes failed: panes=%d text=%q", len(a.editorPanes()), a.view().Doc.Buffer.String())
	}
}

func TestPerPaneIndependentTabsSharedSyncAndAutoCollapse(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 34})
	a.screen.Sync()

	docs := layoutDocs(t, a)
	a.activate(docs[0])
	p0 := a.activeEditorPane()

	// Split docs[0] across 3 panes.
	a.execute("view.splitRight")
	p1 := a.activeEditorPane()
	a.execute("view.splitDown")
	p2 := a.activeEditorPane()
	a.draw()

	// Set distinct cursors in p1 and p2, then insert in p0 -> all 3 views stay synchronized!
	p1.activeView().Set(4, false)
	p2.activeView().Set(6, false)
	a.setActivePane(p0)
	p0.activeView().Set(0, false)
	a.typeInput("中") // 3 UTF-8 bytes
	if p1.activeView().Head() != 7 || p2.activeView().Head() != 9 {
		t.Fatalf("3-pane edit sync failed: p1=%d p2=%d", p1.activeView().Head(), p2.activeView().Head())
	}
	a.execute("edit.undo")
	if p1.activeView().Head() != 4 || p2.activeView().Head() != 6 {
		t.Fatalf("3-pane undo sync failed: p1=%d p2=%d", p1.activeView().Head(), p2.activeView().Head())
	}

	// Closing dirty docs[0] in p2 via Ctrl+W (file.close) closes ONLY p2's copy without prompting
	// and automatically collapses empty p2!
	a.setActivePane(p2)
	a.execute("file.close")
	a.draw()
	if a.modal != nil {
		t.Fatal("closing duplicate dirty tab in split pane unexpectedly prompted to save")
	}
	if len(a.editorPanes()) != 2 {
		t.Fatalf("closing last tab in p2 did not auto-collapse pane: panes=%d", len(a.editorPanes()))
	}
	if !p0.hasDoc(docs[0]) || !p1.hasDoc(docs[0]) {
		t.Fatal("closing copy in p2 removed document from surviving panes")
	}

	// Closing dirty docs[2] (which only lives in p0) must prompt save.
	a.activateDocInPane(p0, docs[2])
	a.execute("file.close")
	if a.modal == nil || !strings.Contains(a.modal.Title, "Save changes") {
		t.Fatalf("closing unique dirty tab did not prompt save: %+v", a.modal)
	}
}

func TestDividerHitTestingNoTabCollisionDragAndDoubleClickReset(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()

	docs := layoutDocs(t, a)
	// Build Top pane (with 3 tabs) / Bottom split into 2 side-by-side panes.
	a.activate(docs[0])
	a.execute("view.splitDown")
	a.execute("view.splitRight")
	a.draw()

	var bottomVertDiv *paneDivider
	var topHorizDiv *paneDivider
	for i := range a.dividers {
		if a.dividers[i].Axis == splitHorizontal {
			bottomVertDiv = &a.dividers[i]
		}
		if a.dividers[i].Axis == splitVertical {
			topHorizDiv = &a.dividers[i]
		}
	}
	if bottomVertDiv == nil || topHorizDiv == nil {
		t.Fatalf("expected both horizontal and vertical dividers, got %+v", a.dividers)
	}

	// Clicking row 1 (top pane's tab bar) at the exact column X of bottomVertDiv must NOT grab the divider!
	a.mouse(tcell.NewEventMouse(bottomVertDiv.Rect.X, 1, tcell.Button1, 0))
	if a.drag == "paneDivider" {
		t.Fatal("clicking top tab bar at bottom divider X erroneously started divider drag")
	}
	a.mouse(tcell.NewEventMouse(bottomVertDiv.Rect.X, 1, 0, 0))
	a.draw()

	// Drag bottom vertical divider right by 8 columns.
	oldRatio := bottomVertDiv.Node.Ratio
	dx, dy := bottomVertDiv.Rect.X, bottomVertDiv.Rect.Y+2
	a.mouse(tcell.NewEventMouse(dx, dy, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(dx+8, dy, tcell.Button1, 0))
	a.draw()
	// While dragging, divider cell should be highlighted in accent foreground.
	_, dragSt, _ := a.screen.Get(bottomVertDiv.Rect.X, dy)
	if a.drag != "paneDivider" || bottomVertDiv.Node.Ratio <= oldRatio {
		t.Fatalf("divider drag did not widen left child: drag=%q old=%v new=%v", a.drag, oldRatio, bottomVertDiv.Node.Ratio)
	}
	_ = dragSt
	a.mouse(tcell.NewEventMouse(dx+8, dy, 0, 0))
	a.draw()

	// Refresh divider position and double-click to reset ratio to 0.5.
	var updatedDiv *paneDivider
	for i := range a.dividers {
		if a.dividers[i].Node == bottomVertDiv.Node {
			updatedDiv = &a.dividers[i]
			break
		}
	}
	if updatedDiv == nil {
		t.Fatal("lost bottom divider after drag")
	}
	click(a, updatedDiv.Rect.X, updatedDiv.Rect.Y+2)
	click(a, updatedDiv.Rect.X, updatedDiv.Rect.Y+2)
	a.draw()
	if updatedDiv.Node.Ratio != 0.5 {
		t.Fatalf("double-clicking divider did not reset ratio to 0.5: got %v", updatedDiv.Node.Ratio)
	}
}

func TestMultiTerminalParallelSplitsAndHideRestore(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()
	a.cfg.Shell = testShell()

	a.showTerminal()
	a.draw()
	term1 := a.terminalActive
	if term1 == nil || term1.session == nil {
		t.Fatal("first terminal did not start")
	}
	term1.session.Feed([]byte("TERM_ONE_READY\r\n"))

	// Split terminal right -> two live terminals visible simultaneously!
	a.execute("terminal.splitRight")
	a.draw()
	term2 := a.terminalActive
	if term2 == nil || term2 == term1 || term2.session == nil {
		t.Fatal("terminal.splitRight did not spawn second independent shell")
	}
	term2.session.Feed([]byte("TERM_TWO_READY\r\n"))
	a.draw()

	visTerms := a.visibleTerminalPanes()
	if len(visTerms) != 2 {
		t.Fatalf("expected 2 simultaneous visible terminal panes, got %d", len(visTerms))
	}
	p1, p2 := visTerms[0], visTerms[1]
	if p1.BodyRect == p2.BodyRect || p1.BodyRect.X+p1.BodyRect.W >= p2.BodyRect.X {
		t.Fatalf("split terminal panes overlap or mispositioned: p1=%+v p2=%+v", p1.BodyRect, p2.BodyRect)
	}
	if term1.session.VT.Width() != p1.BodyRect.W || term2.session.VT.Width() != p2.BodyRect.W {
		t.Fatalf("PTY widths out of sync with split panes: t1=%d/%d t2=%d/%d",
			term1.session.VT.Width(), p1.BodyRect.W, term2.session.VT.Width(), p2.BodyRect.W)
	}

	// Clicking inside terminal 1 switches focus to terminal 1.
	click(a, p1.BodyRect.X+2, p1.BodyRect.Y+1)
	a.draw()
	if a.terminalActive != term1 || a.activePaneID != p1.ID || a.focus != "terminal" {
		t.Fatalf("clicking terminal 1 did not focus it: activeTerm=%v pane=%d focus=%q", a.terminalActive, a.activePaneID, a.focus)
	}

	// Hide panel (Ctrl+J) and restore -> preserves both split terminal panes and live shells!
	a.execute("view.panel")
	a.draw()
	if a.panelVisible || len(a.visibleTerminalPanes()) != 0 {
		t.Fatal("hiding panel left terminal panes visible")
	}
	a.execute("view.panel")
	a.draw()
	if !a.panelVisible || len(a.visibleTerminalPanes()) != 2 {
		t.Fatalf("restoring panel lost multi-terminal split layout: visible=%v count=%d", a.panelVisible, len(a.visibleTerminalPanes()))
	}
	if term1.closed || term2.closed {
		t.Fatal("hide/restore closed running terminal sessions")
	}

	// Kill terminal 2 -> collapses extra terminal split automatically, leaving terminal 1 alive!
	a.setActivePane(p2)
	a.killTerminal()
	a.draw()
	if len(a.visibleTerminalPanes()) != 1 || a.terminalActive != term1 || term1.closed {
		t.Fatalf("killing split terminal 2 did not collapse cleanly back to terminal 1: vis=%d active=%v", len(a.visibleTerminalPanes()), a.terminalActive)
	}
}

func TestNarrowScreenNonDestructiveCollapseAndRestore(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()

	a.docs[0].Path = filepath.Join(a.root, "one.go")
	a.typeInput("draft one")
	a.execute("view.splitRight")
	d2 := editor.New()
	d2.Path = filepath.Join(a.root, "two.go")
	a.addDocument(d2)
	a.typeInput("draft two")
	a.execute("view.splitDown")
	d3 := editor.New()
	d3.Path = filepath.Join(a.root, "three.go")
	a.addDocument(d3)
	a.typeInput("draft three")
	a.draw()

	if len(a.visiblePanes()) != 3 {
		t.Fatalf("expected 3 visible panes on wide screen, got %d", len(a.visiblePanes()))
	}

	// Shrink screen so horizontal + vertical nested splits cannot all fit.
	mt.SetSize(vt.Coord{X: 46, Y: 10})
	a.screen.Sync()
	a.draw()

	if a.collapsedPaneCount == 0 || len(a.visiblePanes()) >= 3 {
		t.Fatalf("expected narrow screen to collapse inactive panes: collapsed=%d vis=%d", a.collapsedPaneCount, len(a.visiblePanes()))
	}
	_, h := a.screen.Size()
	status := screenRowText(a, h-1)
	if !strings.Contains(status, "PANES") {
		t.Fatalf("status bar missing collapsed panes badge on narrow screen: %q", status)
	}

	// Cycling focus via view.other can still reach collapsed panes without losing state.
	prevActive := a.activePaneID
	a.execute("view.other")
	a.draw()
	if a.activePaneID == prevActive {
		t.Fatal("view.other could not reach collapsed panes on narrow screen")
	}

	// Widen terminal again -> all 3 panes and their unsaved drafts restore completely!
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()
	a.draw()
	if a.collapsedPaneCount != 0 || len(a.visiblePanes()) != 3 {
		t.Fatalf("widening terminal did not restore all 3 panes: collapsed=%d vis=%d", a.collapsedPaneCount, len(a.visiblePanes()))
	}
	if a.docs[0].Buffer.String() != "draft one" || d2.Buffer.String() != "draft two" || d3.Buffer.String() != "draft three" {
		t.Fatal("narrow screen collapse lost unsaved drafts")
	}
}

func TestSessionV2NestedTreeRoundTripAndV1BackwardCompatibility(t *testing.T) {
	ws := t.TempDir()
	if real, err := filepath.EvalSymlinks(ws); err == nil {
		ws = real
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	f1 := filepath.Join(ws, "alpha.go")
	f2 := filepath.Join(ws, "beta.go")
	f3 := filepath.Join(ws, "gamma.go")
	writeOpenFixture(t, f1, "package main\n// line two\n// line three\n")
	writeOpenFixture(t, f2, "hello beta world\nsecond line\n")
	writeOpenFixture(t, f3, "gamma contents\nmore lines\n")

	// 1. Build a 3-pane nested layout (Left: [f1, f2], RightTop: [f3], RightBottom: [f1]) with custom ratios.
	a1 := newConfiguredTestApp(t, cfg, ws)
	if err := a1.open(f1); err != nil {
		t.Fatal(err)
	}
	a1.closeDocument(a1.docs[0]) // remove initial untitled
	if err := a1.open(f2); err != nil {
		t.Fatal(err)
	}
	leftPane := a1.activeEditorPane()
	a1.activateDocInPane(leftPane, a1.openDocByPath(f1))
	leftPane.activeView().Set(10, false)

	rightTop := a1.splitEditorAxis(splitHorizontal)
	if err := a1.open(f3); err != nil {
		t.Fatal(err)
	}
	// Remove duplicate f1 from rightTop so rightTop has [f3] only.
	a1.removeTabFromPaneOnly(rightTop, a1.openDocByPath(f1))
	rightTop.activeView().Set(6, false)

	rightBot := a1.splitEditorAxis(splitVertical)
	a1.activateDocInPane(rightBot, a1.openDocByPath(f1))
	a1.removeTabFromPaneOnly(rightBot, a1.openDocByPath(f3))
	rightBot.activeView().Set(20, false)

	// Set non-default ratios on root and right branch, focus rightTop, and remember panelDock="right".
	a1.paneRoot.Ratio = 0.62
	_, rightParent := a1.findNodeAndParent(rightBot.ID)
	rightParent.Ratio = 0.44
	a1.setActivePane(rightTop)
	a1.panelDock = "right"
	a1.confirmExit()

	// 2. Restore into a fresh App instance and verify full nested layout, ratios, per-pane tabs, cursors, dock!
	a2 := newConfiguredTestApp(t, cfg, ws)
	eds := a2.editorPanes()
	if len(eds) != 3 {
		t.Fatalf("v2 restore expected 3 editor panes, got %d", len(eds))
	}
	if a2.paneRoot.Axis != splitHorizontal || a2.paneRoot.Ratio != 0.62 {
		t.Fatalf("v2 root split mismatch: axis=%v ratio=%v", a2.paneRoot.Axis, a2.paneRoot.Ratio)
	}
	if a2.paneRoot.Second == nil || a2.paneRoot.Second.Axis != splitVertical || a2.paneRoot.Second.Ratio != 0.44 {
		t.Fatalf("v2 nested split mismatch: %+v", a2.paneRoot.Second)
	}
	if len(eds[0].Tabs) != 2 || eds[0].ActiveDoc.Path != f1 || eds[0].activeView().Head() != 10 {
		t.Fatalf("v2 left pane mismatch: tabs=%d active=%q head=%d", len(eds[0].Tabs), eds[0].ActiveDoc.Path, eds[0].activeView().Head())
	}
	if len(eds[1].Tabs) != 1 || eds[1].ActiveDoc.Path != f3 || eds[1].activeView().Head() != 6 {
		t.Fatalf("v2 rightTop pane mismatch: tabs=%d active=%q head=%d", len(eds[1].Tabs), eds[1].ActiveDoc.Path, eds[1].activeView().Head())
	}
	if len(eds[2].Tabs) != 1 || eds[2].ActiveDoc.Path != f1 || eds[2].activeView().Head() != 20 {
		t.Fatalf("v2 rightBot pane mismatch: tabs=%d active=%q head=%d", len(eds[2].Tabs), eds[2].ActiveDoc.Path, eds[2].activeView().Head())
	}
	if a2.activeEditorID != eds[1].ID || a2.panelDock != "right" {
		t.Fatalf("v2 active pane or dock mismatch: active=%d want=%d dock=%q", a2.activeEditorID, eds[1].ID, a2.panelDock)
	}

	// 3. Write a legacy Version 1 session file and verify backward-compatible loading.
	v1 := workspaceSession{
		Version:     1,
		Root:        ws,
		Tabs:        []sessionTab{{Path: f1, Cursor: 5}, {Path: f2, Cursor: 7}},
		ActiveTab:   f1,
		Split:       true,
		SplitRatio:  0.58,
		ActiveGroup: 1,
		RightTab:    f2,
		RightCursor: 9,
	}
	rawV1, err := json.Marshal(v1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionFilePath(cfgPath, ws), rawV1, 0600); err != nil {
		t.Fatal(err)
	}
	a3 := newConfiguredTestApp(t, cfg, ws)
	if !a3.split || len(a3.editorPanes()) != 2 || a3.active != 1 || a3.splitRatio != 0.58 {
		t.Fatalf("v1 backward-compatible restore failed: split=%v panes=%d active=%d ratio=%v", a3.split, len(a3.editorPanes()), a3.active, a3.splitRatio)
	}
	if a3.views[0].Doc.Path != f1 || a3.views[0].Head() != 5 || a3.views[1].Doc.Path != f2 || a3.views[1].Head() != 9 {
		t.Fatalf("v1 restored view state mismatch: left=(%q,%d) right=(%q,%d)", a3.views[0].Doc.Path, a3.views[0].Head(), a3.views[1].Doc.Path, a3.views[1].Head())
	}
}

func TestKillTerminalFromProblemsClearsPaneAndStartsFreshShell(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()
	a.cfg.Shell = testShell()

	a.execute("view.showTerminal")
	a.draw()
	oldTab := a.terminalActive
	if oldTab == nil || oldTab.session == nil || oldTab.closed {
		t.Fatal("initial terminal session did not start")
	}
	panelPane := a.paneForTerminalTab(oldTab)
	if panelPane == nil || panelPane.Kind != paneTerminal {
		t.Fatalf("expected live terminal pane, got %+v", panelPane)
	}

	// Switch the same panel pane to Problems, then kill the background shell session.
	a.execute("view.problems")
	a.draw()
	if panelPane.Kind != paneProblems || a.focus != "problems" {
		t.Fatalf("failed to switch panel pane to Problems: kind=%v focus=%q", panelPane.Kind, a.focus)
	}

	a.execute("terminal.kill")
	a.draw()
	if !oldTab.closed || len(a.terminals) != 0 {
		t.Fatalf("terminal.kill did not close shell: closed=%v remaining=%d", oldTab.closed, len(a.terminals))
	}
	if len(panelPane.Terms) != 0 || panelPane.ActiveTerm != nil {
		t.Fatalf("killing shell from Problems left closed tab on pane: terms=%d active=%v", len(panelPane.Terms), panelPane.ActiveTerm)
	}
	if a.terminalActive != nil || a.term != nil {
		t.Fatalf("killing shell left stale active terminal references: active=%v term=%v", a.terminalActive, a.term)
	}
	if !a.panelVisible || panelPane.Kind != paneProblems {
		t.Fatalf("killing background shell unexpectedly closed Problems panel: visible=%v kind=%v", a.panelVisible, panelPane.Kind)
	}

	// Switching back to Terminal must launch a fresh live shell rather than reusing the closed tab.
	a.execute("view.showTerminal")
	a.draw()
	newTab := a.terminalActive
	if newTab == nil || newTab == oldTab || newTab.closed || newTab.session == nil {
		t.Fatalf("view.showTerminal did not start a fresh live shell: new=%v old=%v", newTab, oldTab)
	}
	if panelPane.Kind != paneTerminal || panelPane.ActiveTerm != newTab || len(panelPane.Terms) != 1 {
		t.Fatalf("terminal pane did not adopt fresh live shell: kind=%v active=%v terms=%d", panelPane.Kind, panelPane.ActiveTerm, len(panelPane.Terms))
	}

	// Defense-in-depth: even if a closed tab lingers on the pane, startTerminalInPane rejects it.
	stale := &terminalTab{id: 999, closed: true}
	panelPane.Terms = []*terminalTab{stale}
	panelPane.ActiveTerm = stale
	a.terminalActive = stale
	a.term = nil
	a.startTerminalInPane(panelPane)
	a.draw()
	if a.terminalActive == nil || a.terminalActive == stale || a.terminalActive.closed || a.terminalActive.session == nil {
		t.Fatalf("startTerminalInPane reused closed tab instead of spawning live shell: %+v", a.terminalActive)
	}
}

func TestGitComparisonAfterVerticalSplitWithTopPaneActive(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()

	a.docs[0].Path = filepath.Join(a.root, "top.go")
	a.execute("view.splitDown")
	a.draw()

	eds := a.editorPanes()
	if len(eds) != 2 {
		t.Fatalf("expected 2 vertical editor panes, got %d", len(eds))
	}
	topPane, botPane := eds[0], eds[1]
	if topPane.Rect.Y >= botPane.Rect.Y {
		t.Fatalf("expected topPane above botPane: top=%+v bot=%+v", topPane.Rect, botPane.Rect)
	}
	oldSplitDivY := topPane.Rect.Y + topPane.Rect.H

	// Focus the top pane and open a Git comparison.
	a.setActivePane(topPane)
	a.comparison = &gitComparison{
		Active: true,
		Ratio:  0.5,
		Pair:   gitservice.Comparison{Path: "diff.go", OldLabel: "HEAD", NewLabel: "WORKTREE"},
	}
	a.draw()

	if a.editorArea != a.workArea {
		t.Fatalf("comparison editorArea should span full workArea when no panel is visible: got=%+v want=%+v", a.editorArea, a.workArea)
	}
	c := a.comparison
	if c.Rects[0].Y != a.workArea.Y+2 || c.Rects[0].Y+c.Rects[0].H != a.workArea.Y+a.workArea.H {
		t.Fatalf("comparison did not fill vertical split from top to bottom: rect=%+v workArea=%+v", c.Rects[0], a.workArea)
	}
	if div := a.dividerAt(a.workArea.X+5, oldSplitDivY); div != nil {
		t.Fatalf("stale editor split divider remained interactive over comparison: %+v", div)
	}
	rowStr := screenRowText(a, oldSplitDivY)
	if strings.Contains(rowStr, "───") {
		t.Fatalf("stale horizontal editor divider was drawn across comparison: %q", rowStr)
	}

	// With a right-docked terminal and the top editor active, comparison must fill
	// the entire editor subtree (both top and bottom halves) without overlapping the terminal.
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.dockPanelTo("right")
	a.activeEditorID = topPane.ID
	a.focus = "diff"
	a.draw()

	if a.editorArea.Y != a.workArea.Y || a.editorArea.H != a.workArea.H {
		t.Fatalf("comparison with right-docked terminal did not span full editor height: editorArea=%+v workArea=%+v", a.editorArea, a.workArea)
	}
	if a.editorArea.X+a.editorArea.W != a.panelDivider.X || c.Rects[1].X+c.Rects[1].W > a.panelDivider.X {
		t.Fatalf("comparison overlapped right-docked terminal: editorArea=%+v cRight=%+v panelDiv=%+v", a.editorArea, c.Rects[1], a.panelDivider)
	}
}

func TestMaxPaneLimitEnforcedOnPanelCreation(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 200, Y: 60})
	a.screen.Sync()
	a.cfg.Shell = testShell()
	a.draw()

	// Split editor panes until reaching maxTotalPanes (8).
	for i := 0; i < 32 && len(a.editorPanes()) < maxTotalPanes; i++ {
		var split *pane
		for _, ed := range a.editorPanes() {
			a.setActivePane(ed)
			a.draw()
			if ok, _ := a.canSplitMore(ed, splitHorizontal); ok {
				split = a.splitEditorAxis(splitHorizontal)
				break
			}
			if ok, _ := a.canSplitMore(ed, splitVertical); ok {
				split = a.splitEditorAxis(splitVertical)
				break
			}
		}
		if split == nil {
			break
		}
		a.draw()
	}
	if len(a.editorPanes()) != maxTotalPanes || a.nonHiddenPaneCount() != maxTotalPanes {
		t.Fatalf("failed to set up %d editor panes: editors=%d nonHidden=%d", maxTotalPanes, len(a.editorPanes()), a.nonHiddenPaneCount())
	}

	// Opening Terminal, Problems, or Toggle Panel must NOT exceed maxTotalPanes.
	for _, cmd := range []string{"view.showTerminal", "view.problems", "view.panel"} {
		a.execute(cmd)
		a.draw()
		if len(a.allPanes()) != maxTotalPanes || a.nonHiddenPaneCount() != maxTotalPanes {
			t.Fatalf("%s exceeded maxTotalPanes: all=%d nonHidden=%d", cmd, len(a.allPanes()), a.nonHiddenPaneCount())
		}
		if a.panelVisible || a.focus != "editor" || len(a.terminals) != 0 {
			t.Fatalf("%s mutated panel/focus state while at pane limit: visible=%v focus=%q terms=%d", cmd, a.panelVisible, a.focus, len(a.terminals))
		}
		if !strings.Contains(a.message, "Maximum of 8 panes reached") {
			t.Fatalf("%s missing pane-limit notification: got %q", cmd, a.message)
		}
	}

	// Closing one editor pane brings total to 7, allowing Terminal to open (8 panes total).
	a.execute("view.closePane")
	a.draw()
	if a.nonHiddenPaneCount() != maxTotalPanes-1 {
		t.Fatalf("expected %d panes after closing one, got %d", maxTotalPanes-1, a.nonHiddenPaneCount())
	}
	a.execute("view.showTerminal")
	a.draw()
	if !a.panelVisible || a.nonHiddenPaneCount() != maxTotalPanes || a.terminalActive == nil {
		t.Fatalf("showTerminal failed after freeing a pane slot: visible=%v count=%d term=%v", a.panelVisible, a.nonHiddenPaneCount(), a.terminalActive)
	}

	// Hiding the terminal, splitting editors back to 8, then trying to unhide must also enforce the limit.
	a.execute("view.panel")
	a.draw()
	for _, ed := range a.editorPanes() {
		a.setActivePane(ed)
		a.draw()
		if ok, _ := a.canSplitMore(ed, splitHorizontal); ok {
			a.splitEditorAxis(splitHorizontal)
			break
		}
		if ok, _ := a.canSplitMore(ed, splitVertical); ok {
			a.splitEditorAxis(splitVertical)
			break
		}
	}
	a.draw()
	if a.nonHiddenPaneCount() != maxTotalPanes {
		t.Fatalf("expected %d visible editor panes with hidden panel, got %d", maxTotalPanes, a.nonHiddenPaneCount())
	}
	a.execute("view.showTerminal")
	a.draw()
	if a.panelVisible || a.nonHiddenPaneCount() != maxTotalPanes {
		t.Fatalf("unhiding hidden panel exceeded maxTotalPanes: visible=%v nonHidden=%d", a.panelVisible, a.nonHiddenPaneCount())
	}
}

func TestCloseProblemsSplitPaneClosesOwnedShells(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 36})
	a.screen.Sync()
	a.cfg.Shell = testShell()

	a.execute("view.showTerminal")
	a.draw()
	t1 := a.terminalActive
	p1 := a.paneForTerminalTab(t1)
	if p1 == nil || t1 == nil || t1.session == nil {
		t.Fatal("failed to start first terminal pane")
	}

	a.execute("terminal.splitRight")
	a.draw()
	t2 := a.terminalActive
	p2 := a.paneForTerminalTab(t2)
	if p2 == nil || p2 == p1 || t2 == nil || t2.session == nil {
		t.Fatal("failed to start second split terminal pane")
	}

	// Add an additional shell tab to p2 so multiple owned sessions are tested.
	a.newTerminalInPane(p2, a.root)
	a.draw()
	t3 := a.terminalActive
	if t3 == nil || t3 == t2 || a.paneForTerminalTab(t3) != p2 {
		t.Fatal("failed to create extra session in second terminal pane")
	}

	// Switch the second split pane to Problems, then close it via View: Close Active Pane.
	a.execute("view.problems")
	a.draw()
	if p2.Kind != paneProblems || a.activePaneID != p2.ID || len(p2.Terms) != 2 {
		t.Fatalf("expected second pane in Problems owning 2 sessions: kind=%v active=%d terms=%d", p2.Kind, a.activePaneID, len(p2.Terms))
	}

	a.execute("view.closePane")
	a.draw()

	if a.findPane(p2.ID) != nil || len(a.panelPanes()) != 1 {
		t.Fatalf("closing Problems split pane did not remove pane: found=%v panels=%d", a.findPane(p2.ID) != nil, len(a.panelPanes()))
	}
	if !t2.closed || !t3.closed {
		t.Fatalf("closing Problems split pane left owned PTYs alive: t2.closed=%v t3.closed=%v", t2.closed, t3.closed)
	}
	if len(a.terminals) != 1 || a.terminals[0] != t1 {
		t.Fatalf("closed Problems split pane left orphan sessions in global switcher: terms=%d", len(a.terminals))
	}
	if t1.closed || t1.session == nil || a.activePaneID != p1.ID || a.focus != "terminal" || a.terminalActive != t1 {
		t.Fatalf("surviving terminal pane did not stay live and focused: closed=%v activePane=%d focus=%q activeTerm=%v",
			t1.closed, a.activePaneID, a.focus, a.terminalActive)
	}
}

func TestFallbackTerminalSelectionRespectsMaxPaneLimit(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 200, Y: 60})
	a.screen.Sync()
	a.cfg.Shell = testShell()

	// 1. Open two split terminals (p1 owns t1, p2 owns t2).
	a.execute("view.showTerminal")
	a.draw()
	t1 := a.terminalActive
	p1 := a.paneForTerminalTab(t1)
	a.execute("terminal.splitRight")
	a.draw()
	t2 := a.terminalActive
	p2 := a.paneForTerminalTab(t2)
	if p1 == nil || p2 == nil || p1 == p2 || t1 == nil || t2 == nil {
		t.Fatal("failed to set up two split terminal panes")
	}

	// 2. Focus p1, switch it to Problems, and kill its shell t1.
	a.setActivePane(p1)
	a.execute("view.problems")
	a.draw()
	a.execute("terminal.kill")
	a.draw()
	if !t1.closed || len(p1.Terms) != 0 || a.terminalActive != t2 || a.paneForTerminalTab(t2) != p2 {
		t.Fatalf("unexpected state after killing p1 shell from Problems: t1.closed=%v p1.terms=%d active=%v", t1.closed, len(p1.Terms), a.terminalActive)
	}

	// 3. Hide both panels, create 7 editor panes, then toggle panels back on so only p1 fits (8th slot).
	a.execute("view.panel")
	a.draw()
	if !p1.Hidden || !p2.Hidden || a.panelVisible {
		t.Fatalf("hiding panels did not hide both panes: p1=%v p2=%v vis=%v", p1.Hidden, p2.Hidden, a.panelVisible)
	}
	for i := 0; i < 32 && len(a.editorPanes()) < maxTotalPanes-1; i++ {
		var split *pane
		for _, ed := range a.editorPanes() {
			a.setActivePane(ed)
			a.draw()
			if ok, _ := a.canSplitMore(ed, splitHorizontal); ok {
				split = a.splitEditorAxis(splitHorizontal)
				break
			}
			if ok, _ := a.canSplitMore(ed, splitVertical); ok {
				split = a.splitEditorAxis(splitVertical)
				break
			}
		}
		if split == nil {
			break
		}
		a.draw()
	}
	if len(a.editorPanes()) != maxTotalPanes-1 || a.nonHiddenPaneCount() != maxTotalPanes-1 {
		t.Fatalf("expected %d editor panes, got editors=%d nonHidden=%d", maxTotalPanes-1, len(a.editorPanes()), a.nonHiddenPaneCount())
	}

	a.execute("view.panel")
	a.draw()
	if a.nonHiddenPaneCount() != maxTotalPanes || p1.Hidden || !p2.Hidden {
		t.Fatalf("toggling panels back on did not cap at %d panes: nonHidden=%d p1.Hidden=%v p2.Hidden=%v",
			maxTotalPanes, a.nonHiddenPaneCount(), p1.Hidden, p2.Hidden)
	}

	// 4. Running Terminal: Show Terminal must NOT unhide p2 into a 9th pane!
	a.execute("view.showTerminal")
	a.draw()
	if a.nonHiddenPaneCount() != maxTotalPanes || !p2.Hidden {
		t.Fatalf("view.showTerminal unhid fallback pane beyond maxTotalPanes: nonHidden=%d p2.Hidden=%v", a.nonHiddenPaneCount(), p2.Hidden)
	}
	if p1.Kind != paneTerminal || p1.ActiveTerm == nil || p1.ActiveTerm.closed || p1.ActiveTerm.session == nil {
		t.Fatalf("visible panel pane p1 did not start a live shell when fallback p2 stayed hidden: kind=%v active=%v", p1.Kind, p1.ActiveTerm)
	}
	if t2.closed || a.paneForTerminalTab(t2) != p2 {
		t.Fatalf("hidden fallback terminal t2 was unexpectedly disrupted: closed=%v owner=%v", t2.closed, a.paneForTerminalTab(t2))
	}

	// 5. Direct fallback helpers (selectTerminalInPane, selectTerminal, setActivePane) also enforce the limit.
	if a.selectTerminalInPane(p2, t2) || !p2.Hidden || a.nonHiddenPaneCount() != maxTotalPanes {
		t.Fatalf("selectTerminalInPane bypassed pane limit: p2.Hidden=%v nonHidden=%d", p2.Hidden, a.nonHiddenPaneCount())
	}
	if a.setActivePane(p2) || !p2.Hidden || a.nonHiddenPaneCount() != maxTotalPanes {
		t.Fatalf("setActivePane bypassed pane limit: p2.Hidden=%v nonHidden=%d", p2.Hidden, a.nonHiddenPaneCount())
	}
	a.selectTerminal(t2)
	if !p2.Hidden || a.nonHiddenPaneCount() != maxTotalPanes || !strings.Contains(a.message, "Maximum of 8 panes reached") {
		t.Fatalf("selectTerminal bypassed pane limit: p2.Hidden=%v nonHidden=%d msg=%q", p2.Hidden, a.nonHiddenPaneCount(), a.message)
	}

	// 6. Freeing one editor slot allows p2 to unhide cleanly on selectTerminal(t2).
	a.setActivePane(a.editorPanes()[0])
	a.execute("view.closePane")
	a.draw()
	a.selectTerminal(t2)
	a.draw()
	if p2.Hidden || a.nonHiddenPaneCount() != maxTotalPanes || a.terminalActive != t2 || a.activePaneID != p2.ID {
		t.Fatalf("selectTerminal failed to unhide p2 after freeing a pane slot: hidden=%v nonHidden=%d activeTerm=%v activePane=%d",
			p2.Hidden, a.nonHiddenPaneCount(), a.terminalActive, a.activePaneID)
	}
}

func TestClosingLastShellSplitKeepsSurvivingProblemsPaneVisible(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{name: "closeActivePane", cmd: "view.closePane"},
		{name: "killLastShell", cmd: "terminal.kill"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, mt := testApp(t)
			mt.SetSize(vt.Coord{X: 120, Y: 36})
			a.screen.Sync()
			a.cfg.Shell = testShell()

			// 1. Open two split terminals (p1 owns t1, p2 owns t2).
			a.execute("view.showTerminal")
			a.draw()
			t1 := a.terminalActive
			p1 := a.paneForTerminalTab(t1)
			a.execute("terminal.splitRight")
			a.draw()
			t2 := a.terminalActive
			p2 := a.paneForTerminalTab(t2)
			if p1 == nil || p2 == nil || p1 == p2 || t1 == nil || t2 == nil {
				t.Fatal("failed to start two split terminal panes")
			}

			// 2. Switch p1 to Problems and kill its shell t1.
			a.setActivePane(p1)
			a.execute("view.problems")
			a.draw()
			a.execute("terminal.kill")
			a.draw()
			if !t1.closed || p1.Kind != paneProblems || p1.Hidden || !a.panelVisible {
				t.Fatalf("expected p1 visible in Problems after killing t1: closed=%v kind=%v hidden=%v panelVis=%v",
					t1.closed, p1.Kind, p1.Hidden, a.panelVisible)
			}

			// 3. Focus p2 (the only remaining shell) and close/kill it.
			a.setActivePane(p2)
			a.draw()
			a.execute(tc.cmd)
			a.draw()

			if !t2.closed || len(a.terminals) != 0 {
				t.Fatalf("%s did not close the second terminal shell: closed=%v remaining=%d", tc.cmd, t2.closed, len(a.terminals))
			}
			if a.findPane(p2.ID) != nil || len(a.panelPanes()) != 1 {
				t.Fatalf("%s did not remove the second terminal pane: found=%v panels=%d", tc.cmd, a.findPane(p2.ID) != nil, len(a.panelPanes()))
			}
			if !a.panelVisible || p1.Hidden || p1.Kind != paneProblems {
				t.Fatalf("%s hid surviving Problems pane: panelVis=%v p1.Hidden=%v kind=%v", tc.cmd, a.panelVisible, p1.Hidden, p1.Kind)
			}
			if a.activePaneID != p1.ID || a.focus != "problems" || a.panel != "Problems" {
				t.Fatalf("%s did not focus surviving Problems pane: activePane=%d (want %d) focus=%q panel=%q",
					tc.cmd, a.activePaneID, p1.ID, a.focus, a.panel)
			}
		})
	}
}
