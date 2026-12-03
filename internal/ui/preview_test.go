package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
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
		"file.save", "file.saveAs",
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
	if !a.buttonEnabled("file.new") || !a.buttonEnabled("file.open") || !a.buttonEnabled("search.find") {
		t.Fatal("non-editing toolbar actions should remain enabled in read-only preview")
	}

	// Read-only navigation, selection, Find, and sidebar pasting still work.
	a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModShift))
	if a.view().Selections[0].Empty() {
		t.Fatal("selection failed in read-only preview")
	}
	a.execute("search.find")
	if a.modal == nil || a.modal.Title != "Find in File" {
		t.Fatalf("Find in File should work in read-only preview, got modal=%+v", a.modal)
	}
	a.modal = nil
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
	a.searchResults = []searchHit{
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
	a.searchSelected = 2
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
