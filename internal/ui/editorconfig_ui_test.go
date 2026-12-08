package ui

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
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

func TestSaveConflictAndFailedSavePreserveBufferAndUndo(t *testing.T) {
	a, _ := testApp(t)
	path := filepath.Join(a.root, "test.txt")
	if err := os.WriteFile(path, []byte("keep  "), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.open(path); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc
	d.Settings.TrimTrailingWhitespace = true
	d.Settings.InsertFinalNewline = true

	// External disk edit creates a save conflict.
	if err := os.WriteFile(path, []byte("external change"), 0600); err != nil {
		t.Fatal(err)
	}
	before, version := d.Buffer.String(), d.Buffer.Version
	a.save(d, nil)
	if a.modal == nil || a.modal.Title != "File changed on disk" {
		t.Fatalf("expected conflict dialog, got modal=%+v msg=%q", a.modal, a.message)
	}
	if d.Buffer.String() != before || d.Buffer.Version != version {
		t.Fatalf("conflicting save mutated buffer: got %q v%d, want %q v%d", d.Buffer.String(), d.Buffer.Version, before, version)
	}
	// Disk still has the external change and Cancel leaves buffer untouched.
	a.modal = nil
	if d.Buffer.String() != before || d.Buffer.Version != version {
		t.Fatalf("canceled conflict mutated buffer: got %q v%d", d.Buffer.String(), d.Buffer.Version)
	}

	// Explicit overwrite writes normalized text, updates buffer cleanly, and preserves undo.
	a.saveForce(d, nil)
	gotDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotDisk) != "keep\n" || d.Buffer.String() != "keep\n" || d.Dirty() {
		t.Fatalf("overwrite normalized save mismatch: disk=%q buf=%q dirty=%v", string(gotDisk), d.Buffer.String(), d.Dirty())
	}
	if _, ok := d.Buffer.Undo(); !ok || d.Buffer.String() != before || !d.Dirty() {
		t.Fatalf("undo after normalized save failed: buf=%q dirty=%v", d.Buffer.String(), d.Dirty())
	}
}

func TestSaveAsFailureRollsBackMetadataAndSuccessSyncsCleanly(t *testing.T) {
	a, _ := testApp(t)
	ecPath := filepath.Join(a.root, ".editorconfig")
	ec := "root = true\n\n[*.crlf]\nindent_size = 2\nend_of_line = crlf\ncharset = utf-8-bom\ntrim_trailing_whitespace = true\ninsert_final_newline = true\n"
	if err := os.WriteFile(ecPath, []byte(ec), 0600); err != nil {
		t.Fatal(err)
	}
	srcPath := filepath.Join(a.root, "src.txt")
	if err := os.WriteFile(srcPath, []byte("hello   "), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.open(srcPath); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc

	var (
		mu         sync.Mutex
		didChanges []string
		didCloses  []string
		closedCh   = make(chan string, 2)
	)
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	srv := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.AsyncHandler(jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		if req.Method == "initialize" {
			return map[string]any{"capabilities": map[string]any{}}, nil
		}
		var payload struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		if req.Params != nil {
			_ = json.Unmarshal(*req.Params, &payload)
		}
		mu.Lock()
		switch req.Method {
		case "textDocument/didChange":
			didChanges = append(didChanges, payload.TextDocument.URI)
		case "textDocument/didClose":
			didCloses = append(didCloses, payload.TextDocument.URI)
			select {
			case closedCh <- payload.TextDocument.URI:
			default:
			}
		}
		mu.Unlock()
		return nil, nil
	})))
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		_ = serverConn.Close()
	})
	lspClient, err := lsp.StartStream(ctx, a.root, config.Server{Command: "fake-lsp"}, clientConn, nil, nil, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	t.Cleanup(lspClient.Close)
	a.bindTestLSP(d, "test", lspClient)

	oldPath := d.Path
	oldExists := d.Exists
	oldSettings := d.Settings
	oldCRLF := d.CRLF
	oldBOM := d.BOM
	oldBuf := d.Buffer.String()
	oldVer := d.Buffer.Version

	// Saving into a path whose parent is a regular file always fails on disk.
	badDest := filepath.Join(srcPath, "cannot.crlf")
	a.saveAs(d, nil)
	if a.modal == nil {
		t.Fatal("expected Save As modal")
	}
	a.modal.Input = badDest
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))

	if d.Path != oldPath || d.Exists != oldExists || d.Settings != oldSettings || d.CRLF != oldCRLF || d.BOM != oldBOM {
		t.Fatalf("failed Save As leaked metadata: path=%q exists=%v settings=%+v crlf=%v bom=%v",
			d.Path, d.Exists, d.Settings, d.CRLF, d.BOM)
	}
	if d.Buffer.String() != oldBuf || d.Buffer.Version != oldVer {
		t.Fatalf("failed Save As mutated buffer: got %q v%d, want %q v%d",
			d.Buffer.String(), d.Buffer.Version, oldBuf, oldVer)
	}
	mu.Lock()
	if len(didChanges) != 0 || len(didCloses) != 0 {
		t.Fatalf("failed Save As sent LSP notifications: changes=%v closes=%v", didChanges, didCloses)
	}
	mu.Unlock()

	// Successful Save As writes normalized CRLF+BOM text, updates buffer/settings,
	// closes the old LSP document, and never sends didChange for the new path to the old client.
	goodDest := filepath.Join(a.root, "dest.crlf")
	a.saveAs(d, nil)
	a.modal.Input = goodDest
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))

	if d.Path != goodDest || !d.Exists || !d.CRLF || !d.BOM || d.Settings.IndentSize != 2 {
		t.Fatalf("successful Save As metadata mismatch: path=%q exists=%v crlf=%v bom=%v settings=%+v",
			d.Path, d.Exists, d.CRLF, d.BOM, d.Settings)
	}
	if d.Buffer.String() != "hello\n" || d.Dirty() {
		t.Fatalf("successful Save As buffer mismatch: buf=%q dirty=%v", d.Buffer.String(), d.Dirty())
	}
	rawDisk, err := os.ReadFile(goodDest)
	if err != nil {
		t.Fatal(err)
	}
	wantDisk := "\ufeffhello\r\n"
	if string(rawDisk) != wantDisk {
		t.Fatalf("Save As disk content = %q, want %q", string(rawDisk), wantDisk)
	}
	select {
	case gotURI := <-closedCh:
		if gotURI != lsp.URI(oldPath) {
			t.Fatalf("didClose URI = %q, want %q", gotURI, lsp.URI(oldPath))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for textDocument/didClose")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(didChanges) != 0 {
		t.Fatalf("Save As sent unexpected didChange to previous LSP client: %v", didChanges)
	}
}
