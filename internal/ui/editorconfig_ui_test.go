package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/workspace"
)

func TestEditorConfigPerDocumentIndentStatusSaveNormalizeAndWatchRefresh(t *testing.T) {
	a, _ := testApp(t)
	ecPath := filepath.Join(a.root, ".editorconfig")
	ec := `root = true

[*]
indent_style = space
indent_size = 4
trim_trailing_whitespace = true
insert_final_newline = true

[*.ts]
indent_size = 2

[Makefile]
indent_style = tab
indent_size = tab
tab_width = 8

[*.md]
trim_trailing_whitespace = false
`
	if err := os.WriteFile(ecPath, []byte(ec), 0600); err != nil {
		t.Fatal(err)
	}

	tsPath := filepath.Join(a.root, "app.ts")
	mkPath := filepath.Join(a.root, "Makefile")
	mdPath := filepath.Join(a.root, "notes.md")
	if err := os.WriteFile(tsPath, []byte("const a = 1   \nconst b = 2\t "), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mkPath, []byte("all:\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mdPath, []byte("line  \n"), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Open app.ts -> Spaces: 2, Tab inserts 2 spaces.
	if err := a.open(tsPath); err != nil {
		t.Fatal(err)
	}
	tsDoc := a.view().Doc
	if a.docIndentSize(tsDoc) != 2 || !a.docInsertSpaces(tsDoc) {
		t.Fatalf("ts settings mismatch: %+v", tsDoc.Settings)
	}
	if st := a.status(); !strings.Contains(st, "Spaces: 2") {
		t.Fatalf("expected status bar to show 'Spaces: 2', got %q", st)
	}
	a.view().Set(0, false)
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if !strings.HasPrefix(tsDoc.Buffer.String(), "  const a = 1") {
		t.Fatalf("Tab in .ts did not insert 2 spaces: %q", tsDoc.Buffer.String())
	}

	// Saving app.ts must trim trailing spaces/tabs and append a final newline.
	a.save(tsDoc, nil)
	if tsDoc.Dirty() {
		t.Fatal("tsDoc still dirty after normalized save")
	}
	gotTS, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatal(err)
	}
	wantTS := "  const a = 1\nconst b = 2\n"
	if string(gotTS) != wantTS || tsDoc.Buffer.String() != wantTS {
		t.Fatalf("normalized .ts save mismatch:\ndisk=%q\nbuf =%q\nwant=%q", string(gotTS), tsDoc.Buffer.String(), wantTS)
	}

	// 2. Open Makefile -> Tabs: 8, Tab inserts '\t'.
	if err := a.open(mkPath); err != nil {
		t.Fatal(err)
	}
	mkDoc := a.view().Doc
	if a.docTabSize(mkDoc) != 8 || a.docInsertSpaces(mkDoc) {
		t.Fatalf("Makefile settings mismatch: %+v", mkDoc.Settings)
	}
	if st := a.status(); !strings.Contains(st, "Tabs: 8") {
		t.Fatalf("expected status bar to show 'Tabs: 8', got %q", st)
	}
	a.view().Set(mkDoc.Buffer.Len(), false)
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	if !strings.HasSuffix(mkDoc.Buffer.String(), "\n\t") {
		t.Fatalf("Tab in Makefile did not insert literal tab: %q", mkDoc.Buffer.String())
	}

	// 3. Open notes.md -> trim_trailing_whitespace=false preserves trailing spaces on save.
	if err := a.open(mdPath); err != nil {
		t.Fatal(err)
	}
	mdDoc := a.view().Doc
	a.save(mdDoc, nil)
	gotMD, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotMD) != "line  \n" {
		t.Fatalf("markdown trailing spaces were trimmed despite .editorconfig: %q", string(gotMD))
	}

	// 4. Updating .editorconfig on disk + watcher batch refreshes open docs' settings live.
	ecUpdated := "root = true\n[*.ts]\nindent_style = space\nindent_size = 6\n"
	if err := os.WriteFile(ecPath, []byte(ecUpdated), 0600); err != nil {
		t.Fatal(err)
	}
	a.handleWatchBatch(workspace.WatchBatch{
		Events: []workspace.WatchEvent{{Path: ecPath, Op: workspace.WatchWrite}},
	})
	if a.docIndentSize(tsDoc) != 6 {
		t.Fatalf("expected .editorconfig watch refresh to update ts indent to 6, got %d", a.docIndentSize(tsDoc))
	}
}
