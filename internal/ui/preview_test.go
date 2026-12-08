package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

func previewFixtures(t *testing.T, a *App) []string {
	t.Helper()
	var paths []string
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		path := filepath.Join(a.root, name)
		writeOpenFixture(t, path, "中 needle 👩‍💻\n"+name+" needle")
		paths = append(paths, path)
		a.tree = append(a.tree, treeEntry{Path: path, Name: name})
	}
	a.treeAll = append([]treeEntry(nil), a.tree...)
	a.draw()
	return paths
}

func clickTreeFile(a *App, index int) {
	a.draw()
	click(a, a.sideRect.X+8, a.sideRect.Y+3+index)
}

func hasDocument(a *App, d *editor.Document) bool {
	for _, open := range a.docs {
		if open == d {
			return true
		}
	}
	return false
}

func TestExplorerClickOpensReadOnlyPreviewAndReclickUnlocksEditing(t *testing.T) {
	a, _ := testApp(t)
	paths := previewFixtures(t, a)
	clickTreeFile(a, 0)
	first := a.view().Doc
	if first.Path != paths[0] || a.preview != first || len(a.docs) != 2 {
		t.Fatal("single click did not create a preview")
	}
	a.draw()
	tab := a.tabs[1]
	_, style, _ := a.screen.Get(tab.X+2+a.fileIconSpan(first.Path, false, false), tab.Y)
	if !style.HasItalic() {
		t.Fatal("preview filename is not italic")
	}
	_, h := a.screen.Size()
	statusLine := screenRowText(a, h-1)
	if !strings.Contains(statusLine, "READ-ONLY") || !strings.Contains(statusLine, "PREVIEW") {
		t.Fatalf("status bar missing READ-ONLY / PREVIEW indicators: %q", statusLine)
	}
	breadcrumbLine := screenRowText(a, a.editorHeaderRow())
	if !strings.Contains(breadcrumbLine, "Read-Only") {
		t.Fatalf("breadcrumb bar missing Read-Only badge: %q", breadcrumbLine)
	}
	hintLine := screenRowText(a, h-2)
	if !strings.Contains(hintLine, "Read-only preview") {
		t.Fatalf("hint bar missing Read-only preview hint: %q", hintLine)
	}

	a.highlight[first] = highlights{Version: first.Buffer.Version}
	a.diagnostics[lsp.URI(first.Path)] = lsp.Diagnostics{}
	clickTreeFile(a, 1)
	second := a.view().Doc
	if second.Path != paths[1] || a.preview != second || len(a.docs) != 2 || a.docs[1] != second || hasDocument(a, first) {
		t.Fatal("preview did not reuse its tab slot")
	}
	if a.viewCache[0][first] != nil || a.highlightPending[first] != 0 {
		t.Fatal("replaced preview retained view or highlight work")
	}
	if _, ok := a.highlight[first]; ok {
		t.Fatal("replaced preview retained highlight")
	}
	if _, ok := a.diagnostics[lsp.URI(first.Path)]; ok {
		t.Fatal("replaced preview retained diagnostics")
	}

	// While in preview, editing must be blocked.
	before := second.Buffer.String()
	a.key(tcell.NewEventKey(tcell.KeyRune, "X", 0))
	if second.Buffer.String() != before || second.Dirty() || a.preview != second {
		t.Fatalf("read-only preview accepted edit: content=%q dirty=%v preview=%v", second.Buffer.String(), second.Dirty(), a.preview)
	}

	// Clicking the file a second time unlocks it for editing.
	clickTreeFile(a, 1)
	if a.preview != nil || a.view().Doc != second || len(a.docs) != 2 {
		t.Fatal("second click did not unlock the preview")
	}
	a.draw()
	tab = a.tabs[1]
	_, style, _ = a.screen.Get(tab.X+2+a.fileIconSpan(second.Path, false, false), tab.Y)
	if style.HasItalic() {
		t.Fatal("unlocked tab still looks like a preview")
	}
	statusLine = screenRowText(a, h-1)
	if strings.Contains(statusLine, "READ-ONLY") || !strings.Contains(statusLine, "EDITOR") {
		t.Fatalf("unlocked status bar still shows read-only/preview: %q", statusLine)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "X", 0))
	if second.Buffer.String() != "X"+before || !second.Dirty() {
		t.Fatalf("unlocked page did not accept typing: got %q", second.Buffer.String())
	}

	clickTreeFile(a, 2)
	third := a.preview
	clickTreeFile(a, 1) // Selecting an already open permanent file must not demote it.
	if a.view().Doc != second || a.preview != third || len(a.docs) != 3 {
		t.Fatal("clicking a permanent file changed its status")
	}
	clickTreeFile(a, 0)
	if a.preview.Path != paths[0] || hasDocument(a, third) || !hasDocument(a, second) || len(a.docs) != 3 {
		t.Fatal("browsing previews closed a permanent file")
	}
}

func TestPreviewPageIsReadOnlyUntilReclicked(t *testing.T) {
	a, _ := testApp(t)
	paths := previewFixtures(t, a)
	clickTreeFile(a, 0)
	d := a.preview
	if d == nil || d.Path != paths[0] {
		t.Fatal("expected preview document")
	}
	orig := d.Buffer.String()

	// All direct editor key mutations must be blocked and leave the preview clean.
	for _, ev := range []*tcell.EventKey{
		tcell.NewEventKey(tcell.KeyRune, "a", 0),
		tcell.NewEventKey(tcell.KeyEnter, "", 0),
		tcell.NewEventKey(tcell.KeyBackspace2, "", 0),
		tcell.NewEventKey(tcell.KeyDelete, "", 0),
		tcell.NewEventKey(tcell.KeyTab, "", 0),
		tcell.NewEventKey(tcell.KeyBacktab, "", 0),
	} {
		a.message = ""
		a.key(ev)
		if d.Buffer.String() != orig || d.Dirty() || a.preview != d {
			t.Fatalf("key %v modified read-only preview", ev.Key())
		}
		if a.message != previewReadOnlyNotice {
			t.Fatalf("expected preview read-only notice for key %v, got %q", ev.Key(), a.message)
		}
	}

	// typeInput, paste in editor, save, and edit commands must be blocked.
	a.typeInput("draft")
	a.paste("pasted")
	a.save(d, nil)
	for _, cmd := range []string{
		"file.save",
		"edit.undo", "edit.redo", "edit.cut", "edit.paste",
		"edit.comment", "edit.indent", "edit.outdent", "edit.moveUp", "edit.moveDown",
		"search.replace",
		"language.complete", "language.codeAction", "language.rename", "language.format",
		"inlineCompletion.trigger", "inlineCompletion.accept", "inlineCompletion.acceptWord",
		"plugins.reviewEdits",
	} {
		a.message = ""
		a.execute(cmd)
		if d.Buffer.String() != orig || d.Dirty() || a.preview != d {
			t.Fatalf("command %q modified or unlocked read-only preview", cmd)
		}
		if a.message != previewReadOnlyNotice {
			t.Fatalf("command %q did not show preview read-only notice, got %q", cmd, a.message)
		}
		if a.buttonEnabled(cmd) {
			t.Fatalf("toolbar button %q unexpectedly enabled in read-only preview", cmd)
		}
	}
	if !a.buttonEnabled("file.new") || !a.buttonEnabled("file.open") || !a.buttonEnabled("file.saveAs") || !a.buttonEnabled("search.find") {
		t.Fatal("non-editing toolbar actions should remain enabled in read-only preview")
	}

	// edit.paste button state tracks focus just like execute("edit.paste").
	a.focus = "filter"
	if !a.buttonEnabled("edit.paste") {
		t.Fatal("edit.paste should stay enabled when focus is outside editor")
	}
	a.focus = "editor"
	if a.buttonEnabled("edit.paste") {
		t.Fatal("edit.paste should be disabled when focus is in read-only preview editor")
	}

	// Read-only navigation, selection, Find, and sidebar pasting still work.
	a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModShift))
	if a.view().Selections[0].Empty() {
		t.Fatal("selection failed in read-only preview")
	}
	a.execute("search.find")
	if a.editorFind == nil || a.editorFind.FocusedField != findFieldQuery || a.modal != nil {
		t.Fatalf("Find in File should work in read-only preview, got editorFind=%+v modal=%+v", a.editorFind, a.modal)
	}
	a.closeEditorFind()
	a.focus = "filter"
	a.paste("b.txt")
	if a.treeQuery != "b.txt" || d.Buffer.String() != orig {
		t.Fatalf("pasting into sidebar filter failed while preview active: query=%q doc=%q", a.treeQuery, d.Buffer.String())
	}
	a.setTreeQuery("")
	a.focus = "editor"

	// Reloading from disk updates content without promoting preview to editable.
	updated := "disk update\n" + orig
	if err := os.WriteFile(paths[0], []byte(updated), 0644); err != nil {
		t.Fatal(err)
	}
	a.execute("file.reload")
	if d.Buffer.String() != updated || a.preview != d {
		t.Fatalf("file.reload promoted preview or failed to reload: content=%q preview=%v", d.Buffer.String(), a.preview)
	}

	// Other already-open permanent tabs remain editable while a preview exists.
	other := a.docs[0]
	a.activate(other)
	a.typeInput("ok")
	if other.Buffer.String() != "ok" || a.preview != d {
		t.Fatalf("permanent tab should remain editable while another tab is preview: other=%q preview=%v", other.Buffer.String(), a.preview)
	}

	// Returning to the preview tab keeps it read-only until clicked again.
	a.activate(d)
	a.typeInput("blocked")
	if d.Buffer.String() != updated || a.preview != d {
		t.Fatal("returning to preview tab unexpectedly unlocked it")
	}

	// Clicking the file again in Explorer unlocks editing and saving.
	clickTreeFile(a, 0)
	if a.preview != nil || !a.buttonEnabled("file.save") {
		t.Fatal("re-clicking file in Explorer did not unlock editing")
	}
	a.typeInput("edited ")
	if !strings.HasPrefix(d.Buffer.String(), "edited ") || !d.Dirty() {
		t.Fatalf("unlocked file did not accept edits: %q", d.Buffer.String())
	}
	a.save(d, nil)
	if d.Dirty() {
		t.Fatal("unlocked file did not save")
	}
}

func TestPreviewUnlocksOnExplicitUserActions(t *testing.T) {
	actions := []string{
		"reclick explorer",
		"reclick explorer after reading",
		"click active tab",
		"double-click tab",
		"click inactive tab twice",
		"reclick explorer when inactive",
		"drag inactive tab",
		"status READ-ONLY badge",
		"breadcrumb Read-Only badge",
		"Enter",
		"open",
	}
	for _, action := range actions {
		t.Run(action, func(t *testing.T) {
			a, _ := testApp(t)
			paths := previewFixtures(t, a)
			clickTreeFile(a, 0)
			d := a.preview
			if d == nil {
				t.Fatal("single click did not open preview")
			}
			switch action {
			case "reclick explorer":
				clickTreeFile(a, 0)
			case "reclick explorer after reading":
				a.key(tcell.NewEventKey(tcell.KeyRight, "", 0))
				a.mouse(tcell.NewEventMouse(a.sideRect.X+8, a.sideRect.Y+3, tcell.WheelUp, 0))
				click(a, a.treeFilterRect.X, a.treeFilterRect.Y)
				click(a, a.rects[0].X+4, a.rects[0].Y)
				if a.preview != d {
					t.Fatal("reading actions unexpectedly unlocked preview")
				}
				clickTreeFile(a, 0)
			case "click active tab":
				x, y := tabPoint(t, a, d)
				click(a, x, y)
			case "double-click tab":
				x, y := tabPoint(t, a, d)
				click(a, x, y)
				click(a, x, y)
			case "click inactive tab twice":
				a.activate(a.docs[0])
				x, y := tabPoint(t, a, d)
				click(a, x, y)
				if a.preview != d || a.view().Doc != d {
					t.Fatal("first click on inactive preview tab should activate it in read-only preview")
				}
				a.typeInput("blocked")
				if d.Dirty() {
					t.Fatal("inactive preview tab became editable on first activation click")
				}
				click(a, x, y)
			case "reclick explorer when inactive":
				a.activate(a.docs[0])
				clickTreeFile(a, 0)
				if a.preview != d || a.view().Doc != d {
					t.Fatal("first Explorer click on inactive preview should bring it into view as read-only preview")
				}
				clickTreeFile(a, 0)
			case "drag inactive tab":
				a.activate(a.docs[0])
				x, y := tabPoint(t, a, d)
				a.mouse(tcell.NewEventMouse(x, y, tcell.Button1, 0))
				if a.preview != d {
					t.Fatal("press on inactive preview tab unlocked before dragging")
				}
				dragTo(a, a.editorArea.X, y)
			case "status READ-ONLY badge":
				a.draw()
				_, h := a.screen.Size()
				clicked := false
				for _, b := range a.buttons {
					if b.Y == h-1 && b.Command == "file.editPreview" {
						click(a, b.X+1, b.Y)
						clicked = true
						break
					}
				}
				if !clicked {
					t.Fatal("status bar READ-ONLY preview button not found")
				}
			case "breadcrumb Read-Only badge":
				a.draw()
				headerY := a.editorHeaderRow()
				clicked := false
				for _, b := range a.buttons {
					if b.Y == headerY && b.Command == "file.editPreview" {
						click(a, b.X+1, b.Y)
						clicked = true
						break
					}
				}
				if !clicked {
					t.Fatal("breadcrumb Read-Only button not found")
				}
			case "Enter":
				a.focus = "tree"
				a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
			case "open":
				if err := a.open(paths[0]); err != nil {
					t.Fatal(err)
				}
			}
			if a.preview != nil {
				t.Fatal("user action did not unlock the preview")
			}
			a.typeInput("draft")
			if !d.Dirty() || !strings.Contains(d.Buffer.String(), "draft") {
				t.Fatal("unlocked preview did not accept edits")
			}
			if err := a.openFile(paths[1], true); err != nil {
				t.Fatal(err)
			}
			if !hasDocument(a, d) || len(a.docs) != 3 || a.preview.Path != paths[1] {
				t.Fatal("next preview replaced the unlocked file")
			}
		})
	}
}

func TestPreviewFailedOpenAndDirtyFallbackPreserveDocument(t *testing.T) {
	a, _ := testApp(t)
	paths := previewFixtures(t, a)
	clickTreeFile(a, 0)
	d := a.preview
	v := a.view()
	v.Set(4, false)
	bad := filepath.Join(a.root, "binary.dat")
	writeOpenFixture(t, bad, "\x00\x00")
	if err := a.openFile(bad, true); err == nil {
		t.Fatal("binary preview unexpectedly succeeded")
	}
	if a.preview != d || a.view() != v || v.Head() != 4 || len(a.docs) != 2 {
		t.Fatal("failed preview changed the current file")
	}
	// Defend against a buffer changed outside the usual changed() edit hook.
	d.Buffer.Apply([]text.Edit{{Start: 0, End: d.Buffer.Len(), Text: "unsaved"}}, nil, nil)
	if !d.Dirty() {
		t.Fatal("fixture is not dirty")
	}
	if err := a.openFile(paths[1], true); err != nil {
		t.Fatal(err)
	}
	if !hasDocument(a, d) || d.Buffer.String() != "unsaved" || a.modal != nil || len(a.docs) != 3 {
		t.Fatal("dirty preview was replaced or prompted during navigation")
	}
	current := a.preview
	a.closeDocument(current)
	if a.preview != nil || hasDocument(a, current) {
		t.Fatal("closing a preview left a stale tab")
	}
}

func TestPreviewProtectsFilesVisibleInOtherGroup(t *testing.T) {
	a, _ := testApp(t)
	paths := previewFixtures(t, a)
	clickTreeFile(a, 0)
	first := a.preview
	a.splitEditor()
	if a.preview != nil || a.views[0].Doc != first || a.views[1].Doc != first {
		t.Fatal("split did not keep the shared preview")
	}
	if err := a.openFile(paths[1], true); err != nil {
		t.Fatal(err)
	}
	second := a.preview
	a.active = 0
	if err := a.openFile(paths[2], true); err != nil {
		t.Fatal(err)
	}
	if a.views[1].Doc != second || !hasDocument(a, second) || a.preview.Path != paths[2] {
		t.Fatal("previewing in the left group replaced the right group's file")
	}
	third := a.preview
	a.active = 1
	a.activate(third)
	if a.preview != nil || a.views[0].Doc != third || a.views[1].Doc != third {
		t.Fatal("showing a preview in both groups did not keep it")
	}
}

func TestSearchMousePreviewsReadOnlyAndUnlocksOnSameMatchReclick(t *testing.T) {
	a, _ := testApp(t)
	paths := previewFixtures(t, a)
	clickTreeFile(a, 0)
	first := a.preview
	a.workspaceSearch()
	a.search.results = []searchHit{
		{Path: paths[1], Line: 0, Text: "中 needle 👩‍💻", Column: len("中 "), End: len("中 needle")},
		{Path: paths[1], Line: 1, Text: "b.txt needle", Column: len("b.txt "), End: len("b.txt needle")},
		{Path: paths[2], Line: 0, Text: "中 needle 👩‍💻", Column: len("中 "), End: len("中 needle")},
	}
	a.draw()
	hit0 := a.sideHits[0]
	hit1 := a.sideHits[1]
	click(a, hit0.X+3, hit0.Y)
	d := a.view().Doc
	lo, hi := a.view().Selections[0].Range()
	if d.Path != paths[1] || a.preview != d || hasDocument(a, first) || d.Buffer.String()[lo:hi] != "needle" || d.Dirty() {
		t.Fatal("search result did not reuse preview and select match")
	}
	// Editing the preview opened from search must be blocked.
	a.typeInput("blocked")
	if d.Dirty() || a.preview != d {
		t.Fatal("search preview was unexpectedly editable")
	}
	// Clicking a different match in the same file jumps without unlocking.
	a.draw()
	click(a, hit1.X+3, hit1.Y)
	row, _ := d.Buffer.Position(a.view().Head())
	if a.preview != d || row != 1 {
		t.Fatalf("clicking second match in same file should jump and stay preview: preview=%v row=%d", a.preview == d, row)
	}
	// Clicking the same match again unlocks the file for editing.
	a.draw()
	click(a, hit1.X+3, hit1.Y)
	if a.preview != nil || a.view().Doc != d {
		t.Fatal("re-clicking search match did not unlock file")
	}
	a.typeInput("ok")
	if !d.Dirty() {
		t.Fatal("unlocked search file did not accept edits")
	}
	a.focus = "search"
	a.search.selected = 2
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.preview != nil || a.view().Doc.Path != paths[2] || !hasDocument(a, d) {
		t.Fatal("search Enter did not open permanently")
	}
}

func TestPreviewOtherFileResetsToReadOnly(t *testing.T) {
	a, _ := testApp(t)
	paths := previewFixtures(t, a)
	clickTreeFile(a, 0)
	if a.preview == nil || a.preview.Path != paths[0] {
		t.Fatal("first click did not preview a.txt")
	}
	clickTreeFile(a, 1)
	if a.preview == nil || a.preview.Path != paths[1] {
		t.Fatal("clicking b.txt did not replace preview")
	}
	clickTreeFile(a, 0)
	if a.preview == nil || a.preview.Path != paths[0] {
		t.Fatal("returning to a.txt after previewing b.txt should open a.txt as read-only preview again")
	}
	a.typeInput("blocked")
	if a.view().Doc.Dirty() {
		t.Fatal("re-opened preview was unexpectedly editable on first click")
	}
}

func TestPreviewReclickInReadOnlyWorkspaceKeepsWorkspaceProtection(t *testing.T) {
	a, _ := testApp(t)
	paths := previewFixtures(t, a)
	a.setReadOnly(true)

	clickTreeFile(a, 0)
	d := a.preview
	if d == nil || d.Path != paths[0] {
		t.Fatal("single click in read-only workspace did not open preview")
	}
	a.draw()
	_, h := a.screen.Size()
	// Workspace READ-ONLY badge must still route to workspace.trust, not file.editPreview.
	foundTrust := false
	for _, b := range a.buttons {
		if b.Y == h-1 && b.Command == "workspace.trust" {
			foundTrust = true
		}
		if b.Command == "file.editPreview" {
			t.Fatal("file.editPreview badge must not appear while entire workspace is read-only")
		}
	}
	if !foundTrust {
		t.Fatal("workspace.trust READ-ONLY badge missing")
	}

	// Re-clicking pins the tab, while workspace read-only still blocks edits.
	clickTreeFile(a, 0)
	if a.preview != nil || a.view().Doc != d {
		t.Fatal("re-clicking preview in read-only workspace did not keep tab open")
	}
	a.typeInput("blocked")
	if d.Dirty() {
		t.Fatal("unpinning preview bypassed workspace read-only protection")
	}
}

func TestPreviewNavigationDoesNotUnlockPreview(t *testing.T) {
	a, _ := testApp(t)
	bPath := filepath.Join(a.root, "b.go")
	writeOpenFixture(t, bPath, "package main\nfunc Helper() {}\nfunc Caller() { Helper() }\n")
	a.tree = append(a.tree, treeEntry{Path: bPath, Name: "b.go"})
	a.treeAll = append([]treeEntry(nil), a.tree...)
	a.draw()

	// Single-click b.go -> read-only preview.
	clickTreeFile(a, 0)
	d := a.preview
	if d == nil || d.Path != bPath {
		t.Fatalf("expected b.go as read-only preview, got %+v", d)
	}

	// 1. Same-file LSP Go to Definition must jump without unlocking preview.
	client := startMockNavLSP(t, a)
	a.bindTestLSP(d, "test", client)
	a.view().Set(d.Buffer.LineStart(2), false)
	a.execute("language.definition")
	waitUpdates(t, a, func() bool {
		row, _ := d.Buffer.Position(a.view().Head())
		return row == 1
	})
	if a.preview != d || a.view().Doc != d {
		t.Fatalf("same-file definition unexpectedly unlocked preview: preview=%v", a.preview)
	}

	// 2. Jump Back / Forward returning to the preview must keep it read-only.
	a.execute("navigate.back")
	if a.preview != d {
		t.Fatal("navigate.back unlocked preview")
	}
	a.execute("navigate.forward")
	if a.preview != d {
		t.Fatal("navigate.forward unlocked preview")
	}

	// 3. Problems panel jump to the preview file must keep it read-only.
	a.diagnostics[lsp.URI(d.Path)] = lsp.Diagnostics{
		URI: lsp.URI(d.Path),
		Diagnostics: []lsp.Diagnostic{{
			Range:    lsp.Range{Start: lsp.Position{Line: 2, Character: 0}, End: lsp.Position{Line: 2, Character: 4}},
			Severity: 1,
			Message:  "sample error",
		}},
	}
	probs := a.problems()
	if len(probs) == 0 {
		t.Fatal("expected problem entry")
	}
	probs[0].Action()
	if row, _ := d.Buffer.Position(a.view().Head()); row != 2 || a.preview != d {
		t.Fatalf("Problems jump unlocked preview or missed line: row=%d preview=%v", row, a.preview == d)
	}

	// 4. Terminal file:line link targeting the preview file must keep it read-only.
	if !a.openResolvedTerminalFile(d.Path, 1, 1) {
		t.Fatal("openResolvedTerminalFile returned false")
	}
	if row, _ := d.Buffer.Position(a.view().Head()); row != 0 || a.preview != d {
		t.Fatalf("terminal link jump unlocked preview or missed line: row=%d preview=%v", row, a.preview == d)
	}
}

func TestPreviewTabClickFromNonEditorFocusOnlyFocuses(t *testing.T) {
	for _, startFocus := range []string{"terminal", "problems", "tree"} {
		t.Run(startFocus, func(t *testing.T) {
			a, _ := testApp(t)
			previewFixtures(t, a)
			clickTreeFile(a, 0)
			d := a.preview
			if d == nil {
				t.Fatal("expected preview")
			}
			switch startFocus {
			case "terminal":
				a.panelVisible = true
				a.panel = "Terminal"
			case "problems":
				a.panelVisible = true
				a.panel = "Problems"
			}
			a.focus = startFocus
			x, y := tabPoint(t, a, d)
			if a.focus != startFocus {
				t.Fatalf("test fixture did not preserve focus %q (got %q)", startFocus, a.focus)
			}

			// First click while focus is outside editor only focuses the editor.
			click(a, x, y)
			if a.focus != "editor" || a.preview != d {
				t.Fatalf("first tab click from %s should only focus editor: focus=%q preview=%v", startFocus, a.focus, a.preview == d)
			}
			a.typeInput("blocked")
			if d.Dirty() {
				t.Fatal("preview became editable after focus-only tab click")
			}

			// Second click while already focused in editor unlocks editing.
			click(a, x, y)
			if a.preview != nil {
				t.Fatal("second tab click did not unlock preview")
			}
			a.typeInput("ok")
			if !d.Dirty() {
				t.Fatal("unlocked preview did not accept edits")
			}
		})
	}
}

func TestPreviewSaveAsSavesCopyWithoutModifyingOriginal(t *testing.T) {
	a, _ := testApp(t)
	paths := previewFixtures(t, a)
	clickTreeFile(a, 0)
	d := a.preview
	origContent, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}

	// Save As onto the same path must be refused while preview is read-only.
	a.execute("file.saveAs")
	if a.modal == nil || a.modal.Title != "Save As" {
		t.Fatalf("expected Save As modal in read-only preview, got %+v", a.modal)
	}
	a.modalAccept() // pre-filled with d.Path
	if a.preview != d || d.Path != paths[0] {
		t.Fatalf("Save As onto same path unexpectedly unlocked or moved preview: preview=%v path=%q", a.preview == d, d.Path)
	}

	// Save As to a new path writes the copy and leaves original untouched.
	copyPath := filepath.Join(a.root, "a-copy.txt")
	a.execute("file.saveAs")
	a.modal.Input = copyPath
	a.modal.Cursor = len(copyPath)
	a.modalAccept()
	if a.preview != nil || d.Path != copyPath {
		t.Fatalf("Save As to new path did not promote copy: preview=%v path=%q", a.preview, d.Path)
	}
	gotCopy, err := os.ReadFile(copyPath)
	if err != nil || string(gotCopy) != string(origContent) {
		t.Fatalf("Save As copy mismatch: err=%v got=%q", err, string(gotCopy))
	}
	gotOrig, err := os.ReadFile(paths[0])
	if err != nil || string(gotOrig) != string(origContent) {
		t.Fatalf("original preview file changed: err=%v got=%q", err, string(gotOrig))
	}

	// In a read-only workspace, file.saveAs stays blocked.
	a.setReadOnly(true)
	a.modal = nil
	a.execute("file.saveAs")
	if a.modal != nil {
		t.Fatal("file.saveAs should remain blocked in Read-Only workspace")
	}
}

func TestPreviewSplitInactiveGroupStillBlocksAsyncWrites(t *testing.T) {
	a, _ := testApp(t)
	paths := previewFixtures(t, a)
	if err := a.open(paths[0]); err != nil {
		t.Fatal(err)
	}
	docA := a.view().Doc
	a.splitEditor()
	a.active = 1
	if err := a.openFile(paths[1], true); err != nil {
		t.Fatal(err)
	}
	docB := a.preview
	if docB == nil || a.views[1].Doc != docB {
		t.Fatal("expected docB as read-only preview in right split group")
	}
	// Focus left group (permanent editable docA); docB is only visible in inactive group 1.
	a.active = 0
	if a.view().Doc != docA {
		t.Fatal("expected docA active in left group")
	}
	origB := docB.Buffer.String()

	// Document-scoped write guard must still block writes targeting inactive preview docB.
	if !a.requireDocumentWritable(docB) {
		t.Fatal("requireDocumentWritable allowed write to inactive split preview")
	}
	// Async LSP code action targeting docB must be blocked.
	a.runCodeAction(docB, nil, docB.Buffer.Version, lsp.CodeAction{
		Title: "edit preview",
		Edit: &lsp.WorkspaceEdit{Changes: map[string][]lsp.TextEdit{
			lsp.URI(docB.Path): {{Range: lsp.Range{}, NewText: "mutated"}},
		}},
	})
	// Plugin edit review / split apply targeting docB must be blocked.
	out := &pluginOutcome{
		name:    "TestPlugin",
		doc:     docB,
		buffer:  docB.Buffer,
		version: docB.Buffer.Version,
		edits:   []text.Edit{{Start: 0, End: 0, Text: "mutated"}},
	}
	a.openPluginEditReview(out)
	if a.modal != nil {
		t.Fatal("openPluginEditReview opened modal for inactive read-only preview")
	}
	a.markdownPreview = &pluginSplitPreview{Outcome: out}
	a.applyPluginSplit()
	a.markdownPreview = nil

	if docB.Buffer.String() != origB || docB.Dirty() || a.preview != docB {
		t.Fatalf("inactive split preview was modified or unlocked: content=%q dirty=%v preview=%v", docB.Buffer.String(), docB.Dirty(), a.preview == docB)
	}
}

func TestPreviewVisualRenderingAcrossThemesAndNarrowTerminal(t *testing.T) {
	for _, theme := range []string{"sunbook", "github-light"} {
		preset, ok := config.FindTheme(theme)
		if !ok {
			t.Fatalf("theme %q not found", theme)
		}
		for _, size := range [][2]int{{80, 24}, {60, 24}} {
			t.Run(theme+"_"+string(rune('0'+size[0]/10))+"0", func(t *testing.T) {
				a, screen := testApp(t)
				screen.SetSize(vt.Coord{X: vt.Col(size[0]), Y: vt.Row(size[1])})
				a.cfg.Theme = preset.Theme
				a.applyTheme(preset.Theme)
				previewFixtures(t, a)
				clickTreeFile(a, 0)
				a.draw()

				statusLine := screenRowText(a, size[1]-1)
				if !strings.Contains(statusLine, "READ-ONLY") {
					t.Fatalf("%s %dx%d status bar missing READ-ONLY: %q", theme, size[0], size[1], statusLine)
				}
				breadcrumbLine := screenRowText(a, a.editorHeaderRow())
				if !strings.Contains(breadcrumbLine, "Read-Only") {
					t.Fatalf("%s %dx%d breadcrumb missing short Read-Only badge: %q", theme, size[0], size[1], breadcrumbLine)
				}
				if strings.Contains(breadcrumbLine, "click file again") {
					t.Fatalf("%s %dx%d breadcrumb should stay concise, got: %q", theme, size[0], size[1], breadcrumbLine)
				}
				if a.colors.warning == a.base.GetBackground() || a.colors.warning == a.chrome.GetBackground() {
					t.Fatalf("%s warning badge color collides with surface background", theme)
				}
				// At 60-col terminal width, layout clamps Explorer to minimum 20 columns;
				// verify all 4 Explorer header buttons render without overlap in every icon mode.
				if size[0] == 60 {
					if a.sideRect.W != 20 {
						t.Fatalf("expected 60-col terminal to give 20-col Explorer, got %d", a.sideRect.W)
					}
					for _, mode := range []string{"auto", "nerd", "unicode", "ascii"} {
						a.cfg.ActivityIcons = mode
						a.draw()
						var newBtn, folderBtn, delBtn, refBtn button
						for _, b := range a.buttons {
							if b.Y != a.sideRect.Y {
								continue
							}
							switch b.Command {
							case "file.new":
								newBtn = b
							case "file.newFolder":
								folderBtn = b
							case "explorer.delete":
								delBtn = b
							case "explorer.refresh":
								refBtn = b
							}
						}
						if newBtn.W == 0 || folderBtn.W == 0 || delBtn.W == 0 || refBtn.W == 0 {
							t.Fatalf("%s 60x24 mode=%s missing Explorer buttons: new=%+v folder=%+v del=%+v ref=%+v",
								theme, mode, newBtn, folderBtn, delBtn, refBtn)
						}
						if newBtn.X+newBtn.W >= folderBtn.X || folderBtn.X+folderBtn.W >= delBtn.X || delBtn.X+delBtn.W >= refBtn.X {
							t.Fatalf("%s 60x24 mode=%s overlapping Explorer buttons: new=%+v folder=%+v del=%+v ref=%+v",
								theme, mode, newBtn, folderBtn, delBtn, refBtn)
						}
					}
				}
			})
		}
	}
}
