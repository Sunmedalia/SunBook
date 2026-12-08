package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

func selectExplorerEntry(t *testing.T, a *App, path string) {
	t.Helper()
	for i, entry := range a.tree {
		if entry.Path == path {
			a.selectTree(i)
			a.focus = "tree"
			return
		}
	}
	t.Fatalf("explorer entry not found: %s (tree=%+v)", path, a.tree)
}

func workflowScreenRowText(a *App, r rect, dy int) string {
	var sb strings.Builder
	y := r.Y + dy
	for x := r.X; x < r.X+r.W; x++ {
		ch, _, _ := a.screen.Get(x, y)
		if ch == "" {
			ch = " "
		}
		sb.WriteString(ch)
	}
	return sb.String()
}

func TestExplorerRenameFileAndFolderUpdatesOpenDocuments(t *testing.T) {
	a, _ := testApp(t)
	fileA := filepath.Join(a.root, "alpha.txt")
	fileB := filepath.Join(a.root, "existing.txt")
	writeOpenFixture(t, fileA, "hello alpha")
	writeOpenFixture(t, fileB, "keep existing")
	if err := a.open(fileA); err != nil {
		t.Fatal(err)
	}
	docA := a.view().Doc
	a.typeInput("edited ")
	a.scanTree()
	waitUpdates(t, a, func() bool { return treeContains(a, fileA) && treeContains(a, fileB) })

	// F2 in editor still dispatches LSP symbol rename, not Explorer rename.
	a.focus = "editor"
	a.key(tcell.NewEventKey(tcell.KeyF2, "", 0))
	if a.modal == nil || a.modal.Title != "Rename Symbol" {
		t.Fatalf("F2 in editor opened %+v, want Rename Symbol", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// F2 in Explorer opens Rename for the selected file and rejects collisions.
	selectExplorerEntry(t, a, fileA)
	a.key(tcell.NewEventKey(tcell.KeyF2, "", 0))
	if a.modal == nil || a.modal.Title != "Rename alpha.txt" || a.modal.Input != "alpha.txt" {
		t.Fatalf("unexpected rename modal: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("existing.txt")
	a.modalAccept()
	if a.modal == nil || !strings.Contains(a.modal.Hint, "already exists") {
		t.Fatalf("rename did not reject colliding target: %+v", a.modal)
	}
	if data, err := os.ReadFile(fileB); err != nil || string(data) != "keep existing" {
		t.Fatalf("colliding file was modified: %q %v", data, err)
	}

	// Valid rename updates disk and open document path while keeping edits.
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("beta.txt")
	a.modalAccept()
	renamedFile := filepath.Join(a.root, "beta.txt")
	if a.modal != nil || docA.Path != renamedFile || docA.Buffer.String() != "edited hello alpha" {
		t.Fatalf("rename did not update open document cleanly: modal=%v path=%q buf=%q", a.modal, docA.Path, docA.Buffer.String())
	}
	if _, err := os.Stat(fileA); !os.IsNotExist(err) {
		t.Fatalf("old file still exists: %v", err)
	}
	if _, err := os.Stat(renamedFile); err != nil {
		t.Fatalf("renamed file missing: %v", err)
	}

	// Folder rename remaps all open documents under the folder.
	dir := filepath.Join(a.root, "pkg")
	child1 := filepath.Join(dir, "one.go")
	child2 := filepath.Join(dir, "sub", "two.go")
	writeOpenFixture(t, child1, "package pkg\n")
	writeOpenFixture(t, child2, "package sub\n")
	if err := a.open(child1); err != nil {
		t.Fatal(err)
	}
	doc1 := a.view().Doc
	if err := a.open(child2); err != nil {
		t.Fatal(err)
	}
	doc2 := a.view().Doc
	a.expanded[dir] = true
	a.scanTree()
	waitUpdates(t, a, func() bool { return treeContains(a, dir) })

	selectExplorerEntry(t, a, dir)
	a.execute("explorer.rename")
	if a.modal == nil || a.modal.Title != "Rename pkg" {
		t.Fatalf("folder rename modal missing: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("pkg/nested-self")
	a.modalAccept()
	if a.modal == nil || !strings.Contains(a.modal.Hint, "into itself") {
		t.Fatalf("renaming folder into itself was not rejected: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("core")
	a.modalAccept()

	newDir := filepath.Join(a.root, "core")
	want1 := filepath.Join(newDir, "one.go")
	want2 := filepath.Join(newDir, "sub", "two.go")
	if a.modal != nil || doc1.Path != want1 || doc2.Path != want2 {
		t.Fatalf("folder rename failed to remap open docs: doc1=%q doc2=%q", doc1.Path, doc2.Path)
	}
	if !a.expanded[newDir] || a.expanded[dir] {
		t.Fatalf("folder rename did not remap expanded state: %+v", a.expanded)
	}
}

func TestExplorerMoveAndCopyFileAndFolderSafely(t *testing.T) {
	a, _ := testApp(t)
	srcFile := filepath.Join(a.root, "notes.txt")
	destDir := filepath.Join(a.root, "archive")
	existing := filepath.Join(destDir, "taken.txt")
	writeOpenFixture(t, srcFile, "move me")
	writeOpenFixture(t, existing, "do not overwrite")
	if err := a.open(srcFile); err != nil {
		t.Fatal(err)
	}
	doc := a.view().Doc
	a.scanTree()
	waitUpdates(t, a, func() bool { return treeContains(a, srcFile) && treeContains(a, destDir) })

	// Reject workspace escape and existing target collisions.
	selectExplorerEntry(t, a, srcFile)
	a.execute("explorer.move")
	if a.modal == nil || a.modal.Title != "Move notes.txt" {
		t.Fatalf("move modal did not open: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("../outside.txt")
	a.modalAccept()
	if a.modal == nil || !strings.Contains(a.modal.Hint, "inside the workspace") {
		t.Fatalf("move outside workspace was not rejected: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("archive/taken.txt")
	a.modalAccept()
	if a.modal == nil || !strings.Contains(a.modal.Hint, "already exists") {
		t.Fatalf("move collision was not rejected: %+v", a.modal)
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "do not overwrite" {
		t.Fatalf("collision modified existing file: %q %v", data, err)
	}

	// Moving into an existing folder places the file inside it and remaps open doc.
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("archive")
	a.modalAccept()
	movedFile := filepath.Join(destDir, "notes.txt")
	if a.modal != nil || doc.Path != movedFile {
		t.Fatalf("move into folder failed: modal=%v path=%q", a.modal, doc.Path)
	}
	if _, err := os.Stat(srcFile); !os.IsNotExist(err) {
		t.Fatalf("moved source still exists")
	}
	if data, err := os.ReadFile(movedFile); err != nil || string(data) != "move me" {
		t.Fatalf("moved file content mismatch: %q %v", data, err)
	}

	// Copy a folder recursively using Tab inside explorer.move without modifying source.
	srcDir := filepath.Join(a.root, "lib")
	srcNested := filepath.Join(srcDir, "sub", "util.go")
	writeOpenFixture(t, srcNested, "package sub\n")
	a.scanTree()
	waitUpdates(t, a, func() bool { return treeContains(a, srcDir) })

	selectExplorerEntry(t, a, srcDir)
	a.execute("explorer.move")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if a.modal == nil || a.modal.Title != "Copy lib" {
		t.Fatalf("Tab did not toggle Move to Copy: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("lib-copy")
	a.modalAccept()
	copiedNested := filepath.Join(a.root, "lib-copy", "sub", "util.go")
	if a.modal != nil {
		t.Fatalf("copy failed: %+v", a.modal)
	}
	if data, err := os.ReadFile(copiedNested); err != nil || string(data) != "package sub\n" {
		t.Fatalf("copied nested file missing or wrong: %q %v", data, err)
	}
	if _, err := os.Stat(srcNested); err != nil {
		t.Fatalf("copy removed source file: %v", err)
	}
}

func TestExplorerFolderDeleteEmptyNonEmptyAndDirtyTabs(t *testing.T) {
	a, _ := testApp(t)
	emptyDir := filepath.Join(a.root, "empty-dir")
	if err := os.MkdirAll(emptyDir, 0755); err != nil {
		t.Fatal(err)
	}
	fullDir := filepath.Join(a.root, "bundle")
	cleanFile := filepath.Join(fullDir, "clean.txt")
	dirtyFile := filepath.Join(fullDir, "sub", "dirty.txt")
	outsideFile := filepath.Join(a.root, "outside.txt")
	writeOpenFixture(t, cleanFile, "clean content")
	writeOpenFixture(t, dirtyFile, "dirty original")
	writeOpenFixture(t, outsideFile, "keep outside")

	// Symlink to a folder must unlink only the symlink, preserving target contents.
	targetDir := filepath.Join(a.root, "real-dir")
	targetChild := filepath.Join(targetDir, "safe.txt")
	writeOpenFixture(t, targetChild, "safe")
	dirLink := filepath.Join(a.root, "link-dir")
	if err := os.Symlink(targetDir, dirLink); err != nil {
		t.Fatal(err)
	}

	if err := a.open(outsideFile); err != nil {
		t.Fatal(err)
	}
	outsideDoc := a.view().Doc
	if err := a.open(cleanFile); err != nil {
		t.Fatal(err)
	}
	cleanDoc := a.view().Doc
	a.splitEditor() // Clean file open in both split panes.
	if err := a.open(dirtyFile); err != nil {
		t.Fatal(err)
	}
	dirtyDoc := a.view().Doc
	a.typeInput("unsaved ")

	a.scanTree()
	waitUpdates(t, a, func() bool {
		return treeContains(a, emptyDir) && treeContains(a, fullDir) && treeContains(a, dirLink)
	})

	// 1. Delete empty folder (cancel first, then confirm).
	selectExplorerEntry(t, a, emptyDir)
	if !a.buttonEnabled("explorer.delete") {
		t.Fatal("explorer.delete button disabled for folder")
	}
	a.key(tcell.NewEventKey(tcell.KeyDelete, "", 0))
	if a.modal == nil || !strings.Contains(a.modal.Title, "empty-dir") {
		t.Fatalf("empty folder delete confirmation missing: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if _, err := os.Stat(emptyDir); err != nil {
		t.Fatal("Esc still deleted empty folder")
	}
	a.key(tcell.NewEventKey(tcell.KeyDelete, "", 0))
	a.modalAccept()
	if _, err := os.Stat(emptyDir); !os.IsNotExist(err) {
		t.Fatalf("empty folder was not deleted: %v", err)
	}

	// 2. Delete non-empty folder: clean tabs closed, dirty tabs kept, outside untouched.
	selectExplorerEntry(t, a, fullDir)
	a.execute("explorer.delete")
	if a.modal == nil || len(a.modal.Visible) < 2 || !strings.Contains(a.modal.Visible[0].Label, "items from disk") {
		t.Fatalf("non-empty folder confirmation missing item count: %+v", a.modal)
	}
	if !strings.Contains(a.modal.Hint, "Unsaved edits stay open") {
		t.Fatalf("dirty tab hint missing: %q", a.modal.Hint)
	}
	a.modalAccept()
	if _, err := os.Stat(fullDir); !os.IsNotExist(err) {
		t.Fatalf("non-empty folder was not deleted: %v", err)
	}
	if hasDocument(a, cleanDoc) || a.views[0].Doc == cleanDoc || (a.views[1] != nil && a.views[1].Doc == cleanDoc) {
		t.Fatal("clean tab under deleted folder stayed open")
	}
	if !hasDocument(a, dirtyDoc) || !dirtyDoc.Dirty() || dirtyDoc.Exists || dirtyDoc.Buffer.String() != "unsaved dirty original" {
		t.Fatalf("dirty tab under deleted folder was lost: has=%v dirty=%v exists=%v buf=%q",
			hasDocument(a, dirtyDoc), dirtyDoc.Dirty(), dirtyDoc.Exists, dirtyDoc.Buffer.String())
	}
	if !hasDocument(a, outsideDoc) {
		t.Fatal("unrelated open tab was closed")
	}

	// 3. Symlink to directory only unlinks symlink.
	waitUpdates(t, a, func() bool { return treeContains(a, dirLink) })
	selectExplorerEntry(t, a, dirLink)
	a.execute("explorer.delete")
	a.modalAccept()
	if _, err := os.Lstat(dirLink); !os.IsNotExist(err) {
		t.Fatalf("directory symlink was not removed: %v", err)
	}
	if data, err := os.ReadFile(targetChild); err != nil || string(data) != "safe" {
		t.Fatalf("deleting directory symlink damaged target directory: %q %v", data, err)
	}
}

type mockWorkflowLSPServer struct{}

func (mockWorkflowLSPServer) Handle(ctx context.Context, c *jsonrpc2.Conn, r *jsonrpc2.Request) {
	var result any
	switch r.Method {
	case "initialize":
		result = map[string]any{"capabilities": map[string]any{
			"positionEncoding":       "utf-16",
			"textDocumentSync":       2,
			"documentSymbolProvider": true,
			"referencesProvider":     true,
		}}
	case "textDocument/documentSymbol":
		result = []lsp.DocumentSymbol{
			{
				Name:           "FirstFunc",
				Kind:           12,
				Range:          lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 16}},
				SelectionRange: lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 14}},
			},
			{
				Name:           "SecondFunc",
				Kind:           12,
				Range:          lsp.Range{Start: lsp.Position{Line: 4, Character: 0}, End: lsp.Position{Line: 4, Character: 17}},
				SelectionRange: lsp.Range{Start: lsp.Position{Line: 4, Character: 5}, End: lsp.Position{Line: 4, Character: 15}},
			},
		}
	case "textDocument/references":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		_ = json.Unmarshal(*r.Params, &p)
		dir := filepath.Dir(lsp.Path(p.TextDocument.URI))
		other := filepath.Join(dir, "other.go")
		result = []lsp.Location{
			{URI: p.TextDocument.URI, Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 14}}},
			{URI: lsp.URI(other), Range: lsp.Range{Start: lsp.Position{Line: 2, Character: 1}, End: lsp.Position{Line: 2, Character: 10}}},
		}
	case "shutdown":
	case "exit":
		os.Exit(0)
	}
	if !r.Notif {
		_ = c.Reply(ctx, r.ID, result)
	}
}

func TestUIWorkflowLSPHelper(t *testing.T) {
	if os.Getenv("SUNBOOK_UI_WORKFLOW_LSP") != "1" {
		return
	}
	ctx := context.Background()
	c := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(testStdio{os.Stdin, os.Stdout}, jsonrpc2.VSCodeObjectCodec{}), mockWorkflowLSPServer{})
	<-c.DisconnectNotify()
	os.Exit(0)
}

func TestSplitPickerLivePreviewWideNarrowCacheAndLSP(t *testing.T) {
	a, mt := testApp(t)
	mainGo := filepath.Join(a.root, "main.go")
	otherGo := filepath.Join(a.root, "other.go")
	binFile := filepath.Join(a.root, "blob.bin")
	bigFile := filepath.Join(a.root, "big.txt")
	writeOpenFixture(t, mainGo, "package main\nfunc FirstFunc() {}\n// middle\n\nfunc SecondFunc() {}\n")
	writeOpenFixture(t, otherGo, "package main\nfunc caller() {\n\tFirstFunc()\n}\n")
	writeOpenFixture(t, binFile, "abc\x00def")
	writeOpenFixture(t, bigFile, strings.Repeat("0123456789abcdef\n", 20000)) // > 256 KiB

	// 1. Quick Open on wide terminal (110x32) renders split preview with syntax colors and caching.
	a.setTreeIndex(newFileIndex(a.root, []string{bigFile, binFile, mainGo, otherGo}))
	a.quickOpen()
	openInput(a, "main.go:5")
	a.draw()
	m := a.modal
	if m == nil || m.pickerPreview() == nil || m.pickerPreview().Rect.W <= 0 || m.ListW <= 0 {
		t.Fatalf("expected split preview on wide terminal: modal=%+v", m)
	}
	waitUpdates(t, a, func() bool { return m.pickerPreview().Data != nil && !m.pickerPreview().Loading })
	a.draw()
	if m.pickerPreview().TargetLine != 5 || len(m.pickerPreview().Data.Spans) == 0 {
		t.Fatalf("expected line 5 highlight and syntax spans: target=%d spans=%d", m.pickerPreview().TargetLine, len(m.pickerPreview().Data.Spans))
	}
	previewText := ""
	for dy := 0; dy < m.pickerPreview().Rect.H; dy++ {
		previewText += workflowScreenRowText(a, m.pickerPreview().Rect, dy) + "\n"
	}
	if !strings.Contains(previewText, "SecondFunc") || !strings.Contains(previewText, "▸") {
		t.Fatalf("preview pane did not render target line with marker:\n%s", previewText)
	}

	// Switch to binary file, then oversized file, then back to cached main.go (synchronous cache hit).
	openInput(a, "blob.bin")
	waitUpdates(t, a, func() bool {
		return m.pickerPreview().Data != nil && m.pickerPreview().Data.Path == binFile && !m.pickerPreview().Loading
	})
	if !strings.Contains(m.pickerPreview().Data.Err, "Binary") {
		t.Fatalf("expected binary preview error, got %+v", m.pickerPreview().Data)
	}

	openInput(a, "big.txt")
	waitUpdates(t, a, func() bool {
		return m.pickerPreview().Data != nil && m.pickerPreview().Data.Path == bigFile && !m.pickerPreview().Loading
	})
	if !m.pickerPreview().Data.Truncated {
		t.Fatalf("expected oversized preview to be bounded/truncated")
	}

	seqBefore := m.pickerPreview().Seq
	openInput(a, "main.go")
	if m.pickerPreview().Loading || m.pickerPreview().Seq != seqBefore || m.pickerPreview().Data == nil || m.pickerPreview().Data.Path != mainGo {
		t.Fatalf("expected instant cached hit for main.go: loading=%v seq=%d/%d data=%+v", m.pickerPreview().Loading, m.pickerPreview().Seq, seqBefore, m.pickerPreview().Data)
	}

	// Narrow terminal (< 100 cols) gracefully falls back to single column.
	mt.SetSize(vt.Coord{X: 84, Y: 24})
	a.screen.Sync()
	a.draw()
	if m.ListW != 0 || m.pickerPreview().Rect.W != 0 {
		t.Fatalf("expected single-column fallback on narrow terminal: listW=%d rect=%+v", m.ListW, m.pickerPreview().Rect)
	}
	mt.SetSize(vt.Coord{X: 110, Y: 32})
	a.screen.Sync()
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// 2. Go to Symbol and Find References render live split preview with target line.
	t.Setenv("SUNBOOK_UI_WORKFLOW_LSP", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.open(mainGo); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc
	client, err := lsp.Start(a.ctx, a.root, config.Server{Command: exe, Args: []string{"-test.run=TestUIWorkflowLSPHelper"}}, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	a.bindTestLSP(d, "test", client)

	a.documentSymbols()
	waitUpdates(t, a, func() bool { return a.modal != nil && a.modal.Title == "Go to Symbol" })
	a.draw()
	if a.modal.pickerPreview() == nil || a.modal.pickerPreview().Rect.W <= 0 || a.modal.pickerPreview().TargetLine != 2 {
		t.Fatalf("Go to Symbol split preview not active: %+v", a.modal.pickerPreview())
	}
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.draw()
	if a.modal.pickerPreview().TargetLine != 5 {
		t.Fatalf("Go to Symbol preview did not track selection: line=%d", a.modal.pickerPreview().TargetLine)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	a.definition(true)
	waitUpdates(t, a, func() bool { return a.modal != nil && a.modal.Title == "Locations" })
	a.draw()
	if a.modal.pickerPreview() == nil || a.modal.pickerPreview().Rect.W <= 0 || a.modal.pickerPreview().TargetPath != mainGo || a.modal.pickerPreview().TargetLine != 2 {
		t.Fatalf("Find References split preview not active: %+v", a.modal.pickerPreview())
	}
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	waitUpdates(t, a, func() bool {
		return a.modal.pickerPreview().Data != nil && a.modal.pickerPreview().Data.Path == otherGo && !a.modal.pickerPreview().Loading
	})
	a.draw()
	if a.modal.pickerPreview().TargetPath != otherGo || a.modal.pickerPreview().TargetLine != 3 {
		t.Fatalf("Find References preview did not switch to other.go:3: %+v", a.modal.pickerPreview())
	}

	// Ensure terminal-default mode renders preview with zero RGB colors.
	a.cfg.Theme.Name = "terminal-default"
	a.initTheme()
	a.draw()
	waitUpdates(t, a, func() bool {
		return a.modal.pickerPreview().Data != nil && a.modal.pickerPreview().Data.ThemeSyntax == a.themeSyntax && !a.modal.pickerPreview().Loading
	})
	a.draw()
	for y := a.modalRect.Y; y < a.modalRect.Y+a.modalRect.H; y++ {
		for x := a.modalRect.X; x < a.modalRect.X+a.modalRect.W; x++ {
			_, st, _ := a.screen.Get(x, y)
			if st.GetForeground().IsRGB() || st.GetBackground().IsRGB() {
				t.Fatalf("terminal-default preview used RGB at (%d,%d): %+v", x, y, st)
			}
		}
	}
}

func TestWorkspaceSearchAndReplaceLiteralRegexAndDirtySafety(t *testing.T) {
	a, _ := testApp(t)
	cleanOpenPath := filepath.Join(a.root, "clean.go")
	dirtyOpenPath := filepath.Join(a.root, "dirty.go")
	unopenedCRLF := filepath.Join(a.root, "sub", "disk.txt")
	ignoredPath := filepath.Join(a.root, "ignored.log")

	writeOpenFixture(t, filepath.Join(a.root, ".gitignore"), "*.log\n")
	writeOpenFixture(t, cleanOpenPath, "foo_one := foo_two\n")
	writeOpenFixture(t, dirtyOpenPath, "foo_disk := 1\n")
	if err := os.MkdirAll(filepath.Dir(unopenedCRLF), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unopenedCRLF, []byte("\ufefffoo_three\r\nfoo_four\r\n"), 0750); err != nil {
		t.Fatal(err)
	}
	writeOpenFixture(t, ignoredPath, "foo_ignored\n")

	if err := a.open(cleanOpenPath); err != nil {
		t.Fatal(err)
	}
	cleanDoc := a.view().Doc
	if err := a.open(dirtyOpenPath); err != nil {
		t.Fatal(err)
	}
	dirtyDoc := a.view().Doc
	a.typeInput("// local ") // Make dirtyDoc dirty with unsaved edits.

	// 1. Regex workspace replace with capture group; preview shows summary & keeps dirty safe by default.
	a.search.options = searchOptions{Regex: true, Case: true}
	a.setSearchQuery(`foo_(\w+)`)
	a.stopWorkspaceSearch()
	a.execute("search.workspaceReplace")
	if a.modal == nil || !strings.Contains(a.modal.Title, "Replace") {
		t.Fatalf("replace prompt missing: %+v", a.modal)
	}
	a.paste("bar_$1")
	a.modalAccept()
	waitUpdates(t, a, func() bool {
		return a.modal != nil && strings.Contains(a.modal.Title, "Replace 5 match(es) in 3 file(s)?")
	})
	bodyJoined := strings.Join(a.modal.Body, "\n")
	if !strings.Contains(bodyJoined, "clean.go") || !strings.Contains(bodyJoined, "dirty.go") || !strings.Contains(bodyJoined, "sub/disk.txt") {
		t.Fatalf("preview body missing expected files:\n%s", bodyJoined)
	}
	if strings.Contains(bodyJoined, "ignored.log") {
		t.Fatalf("preview body included ignored file:\n%s", bodyJoined)
	}

	// Default item (0) applies to clean files and keeps dirty buffer completely safe.
	a.modalAccept()
	if cleanDoc.Buffer.String() != "bar_one := bar_two\n" || cleanDoc.Dirty() {
		t.Fatalf("clean open buffer not updated cleanly: dirty=%v content=%q", cleanDoc.Dirty(), cleanDoc.Buffer.String())
	}
	if data, err := os.ReadFile(cleanOpenPath); err != nil || string(data) != "bar_one := bar_two\n" {
		t.Fatalf("clean open file not saved on disk: %q %v", data, err)
	}
	// Verify BOM, CRLF, and mode preserved on unopened file.
	diskBytes, err := os.ReadFile(unopenedCRLF)
	if err != nil || !bytes.Equal(diskBytes, []byte("\ufeffbar_three\r\nbar_four\r\n")) {
		t.Fatalf("unopened BOM/CRLF replacement mismatch: %q %v", diskBytes, err)
	}
	if st, err := os.Stat(unopenedCRLF); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0750) {
		t.Fatalf("unopened file permissions changed: %v %v", st, err)
	}
	// Dirty buffer and its disk file must remain untouched.
	if dirtyDoc.Buffer.String() != "// local foo_disk := 1\n" || !dirtyDoc.Dirty() {
		t.Fatalf("dirty buffer was altered: %q", dirtyDoc.Buffer.String())
	}
	if data, err := os.ReadFile(dirtyOpenPath); err != nil || string(data) != "foo_disk := 1\n" {
		t.Fatalf("dirty file on disk was overwritten: %q %v", data, err)
	}
	// Ignored file must remain untouched.
	if data, err := os.ReadFile(ignoredPath); err != nil || string(data) != "foo_ignored\n" {
		t.Fatalf("ignored file was modified: %q %v", data, err)
	}

	// 2. Literal mode must NOT expand $1 and can update dirty buffer in-memory when explicitly chosen.
	a.search.options = searchOptions{Regex: false, Case: true}
	a.setSearchQuery("foo_disk")
	a.stopWorkspaceSearch()
	a.execute("search.workspaceReplace")
	a.paste("$1_lit")
	a.modalAccept()
	waitUpdates(t, a, func() bool {
		return a.modal != nil && strings.Contains(a.modal.Title, "Replace 1 match(es) in 1 file(s)?")
	})
	// Item 1 explicitly updates dirty buffer in-memory only.
	a.modal.Selected = 1
	a.modalAccept()
	if dirtyDoc.Buffer.String() != "// local $1_lit := 1\n" || !dirtyDoc.Dirty() {
		t.Fatalf("literal in-memory dirty replace failed: %q", dirtyDoc.Buffer.String())
	}
	if data, err := os.ReadFile(dirtyOpenPath); err != nil || string(data) != "foo_disk := 1\n" {
		t.Fatalf("in-memory dirty replace touched disk: %q %v", data, err)
	}

	// 3. External disk modification after preview is detected and skipped safely.
	a.search.options = searchOptions{Regex: false, Case: true}
	a.setSearchQuery("bar_three")
	a.stopWorkspaceSearch()
	a.execute("search.workspaceReplace")
	a.paste("baz_three")
	a.modalAccept()
	waitUpdates(t, a, func() bool { return a.modal != nil && strings.Contains(a.modal.Title, "Replace 1 match(es)") })
	if err := os.WriteFile(unopenedCRLF, []byte("external edit\n"), 0750); err != nil {
		t.Fatal(err)
	}
	a.modalAccept()
	if data, err := os.ReadFile(unopenedCRLF); err != nil || string(data) != "external edit\n" {
		t.Fatalf("stale replace overwrote external disk edit: %q %v", data, err)
	}
}

func TestAutoPairsInsertSkipWrapBackspaceAndToggle(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if !a.cfg.AutoPairs {
		t.Fatal("AutoPairs should default to true")
	}

	// 1. Auto-insert matching pairs and skip over closing delimiter.
	for _, pair := range [][2]string{{"(", ")"}, {"[", "]"}, {"{", "}"}, {"\"", "\""}, {"'", "'"}} {
		insertSource(a, "")
		a.typeInput(pair[0])
		if got := a.view().Doc.Buffer.String(); got != pair[0]+pair[1] || a.view().Head() != 1 {
			t.Fatalf("auto-pair %q -> %q head=%d", pair[0], got, a.view().Head())
		}
		a.typeInput("x")
		a.typeInput(pair[1])
		if got := a.view().Doc.Buffer.String(); got != pair[0]+"x"+pair[1] || a.view().Head() != 3 {
			t.Fatalf("skip-over %q -> %q head=%d", pair[1], got, a.view().Head())
		}
	}

	// 2. Single-quote apostrophe heuristic & escaped quote heuristic.
	insertSource(a, "don")
	a.view().Set(3, false)
	a.typeInput("'")
	if got := a.view().Doc.Buffer.String(); got != "don'" {
		t.Fatalf("apostrophe auto-paired unexpectedly: %q", got)
	}
	insertSource(a, `"hello `)
	a.view().Set(len(`"hello `), false)
	a.typeInput(`"`)
	if got := a.view().Doc.Buffer.String(); got != `"hello "` {
		t.Fatalf("closing unclosed quote inserted extra quote: %q", got)
	}
	insertSource(a, `\"`)
	a.view().Set(1, false)
	a.typeInput(`"`)
	if got := a.view().Doc.Buffer.String(); got != `\""` {
		t.Fatalf("escaped quote skipped instead of inserting: %q", got)
	}

	// 3. Wrap non-empty selections (including multi-cursor) and keep inner text selected.
	insertSource(a, "foo bar")
	a.view().Selections = []text.Selection{{Anchor: 0, Head: 3}, {Anchor: 4, Head: 7}}
	a.typeInput("(")
	if got := a.view().Doc.Buffer.String(); got != "(foo) (bar)" {
		t.Fatalf("multi-cursor wrap failed: %q", got)
	}
	if a.view().SelectedText() != "foo\nbar" {
		t.Fatalf("wrapped inner selection not preserved: %q", a.view().SelectedText())
	}
	a.typeInput(`"`)
	if got := a.view().Doc.Buffer.String(); got != `("foo") ("bar")` {
		t.Fatalf("chained wrap failed: %q", got)
	}
	a.execute("edit.undo")
	if got := a.view().Doc.Buffer.String(); got != "(foo) (bar)" {
		t.Fatalf("wrap undo failed: %q", got)
	}

	// 4. Delete empty pair on Backspace.
	insertSource(a, "()")
	a.view().Set(1, false)
	a.key(tcell.NewEventKey(tcell.KeyBackspace, "", 0))
	if got := a.view().Doc.Buffer.String(); got != "" {
		t.Fatalf("backspace did not delete empty pair: %q", got)
	}

	// 5. Toggle Auto-Pairs off via command persists to config and disables all pair behaviors.
	a.execute("edit.autoPairs")
	if a.cfg.AutoPairs {
		t.Fatal("edit.autoPairs did not turn AutoPairs off")
	}
	loaded, err := config.Load(a.cfg.FilePath)
	if err != nil || loaded.AutoPairs {
		t.Fatalf("config did not persist autoPairs=false: cfg=%+v err=%v", loaded, err)
	}
	insertSource(a, "")
	a.typeInput("(")
	if got := a.view().Doc.Buffer.String(); got != "(" {
		t.Fatalf("disabled auto-pairs still inserted closing paren: %q", got)
	}
	insertSource(a, "()")
	a.view().Set(1, false)
	a.key(tcell.NewEventKey(tcell.KeyBackspace, "", 0))
	if got := a.view().Doc.Buffer.String(); got != ")" {
		t.Fatalf("disabled auto-pairs still deleted closing pair on backspace: %q", got)
	}
	insertSource(a, "foo")
	a.view().Selections = []text.Selection{{Anchor: 0, Head: 3}}
	a.typeInput("(")
	if got := a.view().Doc.Buffer.String(); got != "(" {
		t.Fatalf("disabled auto-pairs still wrapped selection: %q", got)
	}

	// Toggle back on.
	a.execute("edit.autoPairs")
	if !a.cfg.AutoPairs {
		t.Fatal("second edit.autoPairs did not re-enable AutoPairs")
	}
}

func newConfiguredTestApp(t *testing.T, cfg config.Config, arg string) *App {
	t.Helper()
	mt := vt.NewMockTerm(vt.MockOptSize{X: 110, Y: 32})
	screen, err := tcell.NewTerminfoScreenFromTty(mt)
	if err != nil {
		t.Fatal(err)
	}
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	app, err := New(screen, cfg, arg)
	if err != nil {
		screen.Fini()
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(); screen.Fini() })
	app.draw()
	return app
}

func TestWorkspaceSessionSaveRestoreAndIsolation(t *testing.T) {
	ws := t.TempDir()
	if real, err := filepath.EvalSymlinks(ws); err == nil {
		ws = real
	}
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "config.json")

	file1 := filepath.Join(ws, "first.go")
	file2 := filepath.Join(ws, "second.txt")
	file3 := filepath.Join(ws, "vanish.txt")
	writeOpenFixture(t, file1, "package main\nfunc main() {\n\tprintln(\"hi\")\n}\n")
	writeOpenFixture(t, file2, "hello 中👩‍💻 world\nsecond line\n")
	writeOpenFixture(t, file3, "temporary\n")

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.RestoreSession {
		t.Fatal("RestoreSession should default to true")
	}

	// 1. Open files, set cursors and split state, then clean-exit to persist session.
	a1 := newConfiguredTestApp(t, cfg, ws)
	if err := a1.open(file1); err != nil {
		t.Fatal(err)
	}
	a1.view().Set(18, false)
	if err := a1.open(file2); err != nil {
		t.Fatal(err)
	}
	a1.view().Set(len("hello 中👩‍💻"), false)
	if err := a1.open(file3); err != nil {
		t.Fatal(err)
	}
	// Close initial untitled tab so session records named tabs cleanly.
	a1.closeDocument(a1.docs[0])
	// Activate file1 on left, split and show file2 on right at specific cursor.
	a1.active = 0
	a1.activate(a1.openDocByPath(file1))
	a1.view().Set(18, false)
	a1.splitEditor()
	a1.splitRatio = 0.6
	a1.activate(a1.openDocByPath(file2))
	a1.view().Set(len("hello 中👩‍💻"), false)
	a1.active = 1
	a1.confirmExit()
	if !a1.quit {
		t.Fatal("confirmExit did not mark clean exit")
	}
	sessFile := sessionFilePath(cfgPath, ws)
	if _, err := os.Stat(sessFile); err != nil {
		t.Fatalf("session file not written under config dir: %v", err)
	}

	// 2. Restarting with explicit file argument must NOT restore session.
	aExplicit := newConfiguredTestApp(t, cfg, file1)
	if len(aExplicit.docs) != 1 || aExplicit.docs[0].Path != file1 || aExplicit.split {
		t.Fatalf("explicit file startup restored session unexpectedly: docs=%d split=%v", len(aExplicit.docs), aExplicit.split)
	}

	// 3. Restarting with --no-session / RestoreSession=false must NOT restore session.
	noSessCfg := cfg
	noSessCfg.RestoreSession = false
	aDisabled := newConfiguredTestApp(t, noSessCfg, ws)
	if len(aDisabled.docs) != 1 || aDisabled.docs[0].Path != "" || aDisabled.split {
		t.Fatalf("disabled session still restored tabs: docs=%d path=%q split=%v", len(aDisabled.docs), aDisabled.docs[0].Path, aDisabled.split)
	}

	// 4. Delete one file and shrink another, then restart on workspace directory -> restores remaining tabs safely.
	if err := os.Remove(file3); err != nil {
		t.Fatal(err)
	}
	a2 := newConfiguredTestApp(t, cfg, ws)
	if len(a2.docs) != 2 || a2.docs[0].Path != file1 || a2.docs[1].Path != file2 {
		t.Fatalf("session restore tabs mismatch: %+v", a2.docs)
	}
	if !a2.split || a2.active != 1 || a2.splitRatio != 0.6 {
		t.Fatalf("session restore split mismatch: split=%v active=%d ratio=%v", a2.split, a2.active, a2.splitRatio)
	}
	if a2.views[0].Doc.Path != file1 || a2.views[0].Head() != 18 {
		t.Fatalf("left view not restored: path=%q head=%d", a2.views[0].Doc.Path, a2.views[0].Head())
	}
	if a2.views[1].Doc.Path != file2 || a2.views[1].Head() != len("hello 中👩‍💻") {
		t.Fatalf("right view not restored: path=%q head=%d", a2.views[1].Doc.Path, a2.views[1].Head())
	}

	// 5. testApp (empty cfg.FilePath) stays completely isolated and never creates session files.
	aIso, _ := testApp(t)
	if aIso.sessionEnabled() {
		t.Fatal("testApp should have session persistence disabled when FilePath is empty")
	}
	aIso.confirmExit()
	if _, err := os.Stat(filepath.Join(aIso.root, "sessions")); !os.IsNotExist(err) {
		t.Fatal("testApp created session files inside workspace")
	}
}
