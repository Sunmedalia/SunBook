package ui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
)

func TestArchitectureGuardMouseZOrderAndModalBarrier(t *testing.T) {
	a, mt := testApp(t)
	body := strings.Repeat("line of text for modal scrolling\n", 40)
	a.showText("Long Help", body)
	a.draw()

	if a.modal == nil || a.modalRect.W == 0 {
		t.Fatal("expected modal to be drawn")
	}

	// Find the modal scrollbar and confirm dragging it works above the modal barrier.
	var modalBar *contentScrollbar
	for i := range a.scrollbars {
		if a.scrollbars[i].Kind == "modal" {
			modalBar = &a.scrollbars[i]
			break
		}
	}
	if modalBar == nil {
		t.Fatal("expected draggable modal scrollbar to be registered")
	}
	a.mouse(tcell.NewEventMouse(modalBar.X, modalBar.Y+modalBar.H-1, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(modalBar.X, modalBar.Y+modalBar.H-1, 0, tcell.ModNone))
	if a.modal.Top == 0 {
		t.Fatal("clicking bottom of modal scrollbar should scroll modal body")
	}

	// Clicking a toolbar button outside the modal must be blocked by the modal barrier.
	if len(a.buttons) == 0 {
		t.Fatal("expected toolbar/workbench buttons")
	}
	btn := a.buttons[0]
	beforeTitle := a.modal.Title
	click(a, btn.X, btn.Y)
	if a.modal == nil || a.modal.Title != beforeTitle {
		t.Fatalf("modal should block underlying button clicks; got modal=%v", a.modal)
	}

	// Open folder modal on tiny terminal must clear FolderRect cleanly.
	a.openFolder()
	a.draw()
	if a.modal == nil || a.modal.openPicker() == nil {
		t.Fatal("expected open folder modal")
	}
	mt.SetSize(vt.Coord{X: 16, Y: 5})
	a.screen.Sync()
	a.draw()
	if a.modal.openPicker().FolderRect != (rect{}) {
		t.Fatalf("expected FolderRect to be zeroed on tiny terminal, got %+v", a.modal.openPicker().FolderRect)
	}
}

func TestArchitectureGuardQuickOpenPreviewComposition(t *testing.T) {
	a, _ := testApp(t)
	dir := a.root
	p1 := filepath.Join(dir, "alpha.go")
	p2 := filepath.Join(dir, "beta.go")
	if err := os.WriteFile(p1, []byte(strings.Repeat("package main\n", 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, []byte("package main\nfunc beta() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, _ := buildFileIndex(context.Background(), dir, []string{p1, p2})
	a.setTreeIndex(idx)

	a.quickOpen()
	a.draw()
	if a.modal == nil || a.modal.openPicker() == nil || a.modal.pickerPreview() == nil {
		t.Fatalf("expected Quick Open to compose Open + Preview, got modal=%+v", a.modal)
	}

	// Simulate manual preview scroll and ensure background index refresh preserves it.
	a.modal.pickerPreview().HasManual = true
	a.modal.pickerPreview().ManualTop = 7
	a.refreshOpenModalKeepingSelection(a.modal)
	if a.modal.pickerPreview() == nil || !a.modal.pickerPreview().HasManual || a.modal.pickerPreview().ManualTop != 7 {
		t.Fatalf("expected manual preview scroll to survive index refresh, got %+v", a.modal.pickerPreview())
	}
}

func TestArchitectureGuardWorkspaceSwitchResetsDomains(t *testing.T) {
	a, _ := testApp(t)
	otherDir := a.canonicalFolderPath(t.TempDir())
	a.sessionTrusted = append(a.sessionTrusted, otherDir)

	// Seed transient state across domains.
	a.search.query = "needle"
	a.search.results = []searchHit{{Path: filepath.Join(a.root, "a.go"), Line: 1, Text: "needle"}}
	a.gitError = "stale git error"
	a.gitFilter = "mod"
	a.treeQuery = "abc"
	a.treeSelected = 3
	a.completion = &completionState{Doc: a.view().Doc}
	a.jumpList.push(jumpLocation{Path: filepath.Join(a.root, "a.go")})

	a.applySwitchWorkspaceNoSave(otherDir, false, nil)

	if a.root != a.canonicalFolderPath(otherDir) {
		t.Fatalf("root did not switch: got %q", a.root)
	}
	if a.search.query != "" || len(a.search.results) != 0 {
		t.Fatalf("search state not reset: query=%q len=%d", a.search.query, len(a.search.results))
	}
	if a.gitFilter != "" || a.gitError != "" {
		t.Fatalf("git state not reset: filter=%q err=%q", a.gitFilter, a.gitError)
	}
	if a.treeQuery != "" || a.treeSelected != 0 {
		t.Fatalf("explorer state not reset: query=%q selected=%d", a.treeQuery, a.treeSelected)
	}
	if a.completion != nil {
		t.Fatal("completion state not cleared on workspace switch")
	}
}

func TestArchitectureGuardLSPCleanupOnStopAndRename(t *testing.T) {
	a, _ := testApp(t)
	oldPath := filepath.Join(a.root, "old.go")
	newPath := filepath.Join(a.root, "renamed.go")
	if err := os.WriteFile(oldPath, []byte("package main\nfunc f() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(oldPath); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc

	// Seed diagnostic cache and inlay hints for document.
	a.diagnostics[lsp.URI(oldPath)] = lsp.Diagnostics{
		URI: lsp.URI(oldPath),
		Diagnostics: []lsp.Diagnostic{{
			Message:  "err",
			Severity: 1,
		}},
	}
	_ = a.cachedDiagnostics(d)
	a.inlayHints = map[*editor.Document]*inlayHintDocState{
		d: {buffer: d.Buffer},
	}

	// Rename file via renameFile prompt and confirm caches are cleared.
	a.renameFile()
	if a.modal == nil {
		t.Fatal("expected Rename File modal")
	}
	a.modal.Input = newPath
	a.modalAccept()

	if _, exists := a.diagnosticCache[d]; exists {
		t.Fatal("renameFile should clear diagnosticCache for renamed doc")
	}
	if a.inlayHints[d] != nil {
		t.Fatal("renameFile should clear inlayHints for renamed doc")
	}

	// Seed inlayHints + client binding and verify stopLanguageServer clears inlayHints.
	fakeClient := attachFakeLSP(t, a, map[string]any{}, func(string, json.RawMessage) (any, error) {
		return nil, nil
	})
	a.clients["go"] = fakeClient
	a.inlayHints[d] = &inlayHintDocState{buffer: d.Buffer, client: fakeClient}
	a.stopLanguageServer("go")
	if a.inlayHints[d] != nil {
		t.Fatal("stopLanguageServer should clear inlayHints for unbound doc")
	}
}

func TestArchitectureGuardFloatRectsResetAndSettingsKindRefresh(t *testing.T) {
	a, mt := testApp(t)

	// Seed transient rects on every overlay float and verify tiny-terminal early return zeroes them all.
	a.hoverFloat = &hoverFloatState{Doc: a.view().Doc, Rect: rect{1, 1, 10, 4}}
	a.sigFloat = &signatureFloatState{Doc: a.view().Doc, Rect: rect{2, 2, 12, 1}}
	a.completion = &completionState{Doc: a.view().Doc, Rect: rect{3, 3, 20, 6}}
	pop := &pluginPopoverState{Rect: rect{4, 4, 20, 6}, BodyRect: rect{5, 5, 18, 4}, CloseRect: rect{22, 4, 1, 1}, AnchorRect: rect{4, 10, 8, 1}}
	tm := &terminalMenu{rect: rect{5, 5, 15, 5}, List: rect{6, 6, 13, 3}}
	a.pluginPopover = pop
	a.terminalMenu = tm

	mt.SetSize(vt.Coord{X: 16, Y: 5})
	a.screen.Sync()
	a.draw()

	if a.hoverFloat.Rect != (rect{}) || a.sigFloat.Rect != (rect{}) || a.completion.Rect != (rect{}) {
		t.Fatalf("float rects not cleared on tiny terminal: hover=%+v sig=%+v comp=%+v", a.hoverFloat.Rect, a.sigFloat.Rect, a.completion.Rect)
	}
	if pop.Rect != (rect{}) || pop.BodyRect != (rect{}) || pop.CloseRect != (rect{}) || pop.AnchorRect != (rect{}) {
		t.Fatalf("pluginPopover rects not cleared by resetFrameHitboxes: %+v", pop)
	}
	if tm.rect != (rect{}) || tm.List != (rect{}) {
		t.Fatalf("terminalMenu rects not cleared by resetFrameHitboxes: %+v", tm)
	}
	if a.pluginPopover != nil || a.terminalMenu != nil {
		t.Fatalf("expected tiny terminal draw to dismiss pluginPopover and terminalMenu, got pop=%v tm=%v", a.pluginPopover, a.terminalMenu)
	}

	// Verify refreshSettingsCopyModeNativeSheet matches via modalKindSettings rather than literal Title.
	a.setModal(&modal{
		Kind:  modalKindSettings,
		Title: "Localized Settings Title",
		Items: []item{{Label: "Copy Mode Native Sheet…", Detail: "old"}},
	})
	a.refreshSettingsCopyModeNativeSheet()
	if a.modal.Items[0].Detail == "old" {
		t.Fatal("refreshSettingsCopyModeNativeSheet did not match via modalKindSettings")
	}
}

func TestArchitectureGuardADEMuxTinyTerminalAndModalBarrier(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()

	// Enter ADE mode, create 2 lanes in SplitH layout, and render on a normal screen
	// (including with the Sessions sidebar open, where lane bar width is tighter).
	a.enterADEMode()
	a.sidebar = true
	a.sidebarView = "Sessions"
	lane1 := a.activeADELane()
	lane2, err := a.createADELane("Lane Two", "", adeLaneShared, "", "", "")
	if err != nil {
		t.Fatalf("createADELane: %v", err)
	}
	a.toggleADELaneInSplit(lane2.ID)
	a.adeSetStage(adeStageOverview, false)
	a.draw()

	if !a.inADEMode() {
		t.Fatal("expected app to be in ADE mode")
	}
	if a.adeMux.laneBarRect.W == 0 || len(a.adeMux.laneDividers) == 0 {
		t.Fatalf("expected non-empty lane bar and split dividers, got bar=%+v dividers=%d", a.adeMux.laneBarRect, len(a.adeMux.laneDividers))
	}
	if lane1.PaneRect.W == 0 || lane2.PaneRect.W == 0 || lane1.TabRect.W == 0 || lane2.TabRect.W == 0 {
		t.Fatalf("expected non-empty lane rects in SplitH, got lane1=%+v/%+v lane2=%+v/%+v", lane1.TabRect, lane1.PaneRect, lane2.TabRect, lane2.PaneRect)
	}
	if a.ade.stageBarRect.W == 0 || a.ade.stageBodyRect.W == 0 || a.ade.stageDividerRect.H == 0 {
		t.Fatalf("expected non-empty stage rects, got bar=%+v body=%+v div=%+v", a.ade.stageBarRect, a.ade.stageBodyRect, a.ade.stageDividerRect)
	}

	// Modal Z-order barrier: clicking the IDE/ADE mode toggle or a stage tab must be blocked while modal is open.
	modeBtn := a.ade.modeToggleIDE
	var stageBtn rect
	for _, h := range a.ade.stageTabHits {
		if h.Tab == adeStageCode {
			stageBtn = h.rect
			break
		}
	}
	a.showText("Guard Modal", "modal blocks ADE chrome clicks")
	a.draw()
	if modeBtn.W > 0 {
		click(a, modeBtn.X, modeBtn.Y)
		if !a.inADEMode() {
			t.Fatal("modal barrier failed: clicking mode toggle exited ADE mode")
		}
	}
	if stageBtn.W > 0 {
		click(a, stageBtn.X, stageBtn.Y)
		if a.ade.stageTab == adeStageCode {
			t.Fatal("modal barrier failed: clicking stage tab switched stage behind modal")
		}
	}
	a.closeModal(true)

	// Resizing to tiny terminal 16x5 must zero ALL ADE & Mux transient rects.
	mt.SetSize(vt.Coord{X: 16, Y: 5})
	a.screen.Sync()
	a.draw()
	if a.ade.stageBarRect != (rect{}) || a.ade.stageBodyRect != (rect{}) || a.ade.stageDividerRect != (rect{}) ||
		a.ade.overviewRect != (rect{}) || a.ade.narrowBarRect != (rect{}) ||
		a.ade.modeToggleIDE != (rect{}) || a.ade.modeToggleADE != (rect{}) {
		t.Fatalf("ADE stage/chrome rects not zeroed on tiny terminal: %+v", a.ade)
	}
	if a.ade.sessions.sessionFilterR != (rect{}) || a.ade.sessions.sessionListR != (rect{}) || len(a.ade.sessions.rowHits) != 0 {
		t.Fatalf("ADE sessions sidebar rects not zeroed on tiny terminal: %+v", a.ade.sessions)
	}
	if a.adeMux.laneBarRect != (rect{}) || len(a.adeMux.laneDividers) != 0 ||
		a.adeMux.newLaneRect != (rect{}) || a.adeMux.newWtBtnR != (rect{}) ||
		a.adeMux.broadcastBtnR != (rect{}) || a.adeMux.layoutBtnR != (rect{}) || a.adeMux.zoomBtnR != (rect{}) {
		t.Fatalf("ADE mux rects not zeroed on tiny terminal: bar=%+v divs=%d", a.adeMux.laneBarRect, len(a.adeMux.laneDividers))
	}
	for _, l := range a.adeMux.lanes {
		if l.TabRect != (rect{}) || l.PaneRect != (rect{}) {
			t.Fatalf("lane %d rects not zeroed on tiny terminal: tab=%+v pane=%+v", l.ID, l.TabRect, l.PaneRect)
		}
	}

	// Switching workspace resets adeMux cleanly back to a single clean lane.
	otherDir := a.canonicalFolderPath(t.TempDir())
	a.sessionTrusted = append(a.sessionTrusted, otherDir)
	a.applySwitchWorkspaceNoSave(otherDir, false, nil)
	if a.acpLaneCount() != 1 {
		t.Fatalf("expected workspace switch to reset adeMux to 1 lane, got %d", a.acpLaneCount())
	}
	if a.adeMux.layout != adeMuxFocused {
		t.Fatalf("expected workspace switch to reset adeMux layout to Focused, got %v", a.adeMux.layout)
	}
}
