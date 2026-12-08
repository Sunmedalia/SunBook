package ui

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net"
	"os"
	stdpath "path"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/terminal"
	"sunbook/internal/workspace"
)

type stubRemotePathOp struct {
	src string
	dst string
}

type stubPOSIXRemoteBackend struct {
	workspace.Backend
	target workspace.Target

	mu            sync.Mutex
	dirs          map[string]bool
	files         map[string]string
	statPaths     []string
	evalPaths     []string
	openPaths     []string
	readDirPaths  []string
	savedContents map[string]string
	renameOps     []stubRemotePathOp
	copyOps       []stubRemotePathOp
}

func newStubPOSIXRemoteBackend(home string, dirs []string, files map[string]string) *stubPOSIXRemoteBackend {
	b := &stubPOSIXRemoteBackend{
		Backend: workspace.NewLocalBackend(),
		target: workspace.Target{
			IsRemote:    true,
			Host:        "devbox",
			DisplayHost: "devbox",
			OS:          "linux",
			Arch:        "amd64",
			Home:        home,
		},
		dirs:          make(map[string]bool, len(dirs)+2),
		files:         make(map[string]string, len(files)),
		savedContents: make(map[string]string),
	}
	b.dirs["/"] = true
	for _, d := range dirs {
		b.dirs[d] = true
	}
	for p, content := range files {
		b.files[p] = content
		for cur := stdpath.Dir(p); cur != "" && cur != "."; cur = stdpath.Dir(cur) {
			b.dirs[cur] = true
			if cur == "/" {
				break
			}
		}
	}
	return b
}

func (b *stubPOSIXRemoteBackend) Target() workspace.Target                { return b.target }
func (b *stubPOSIXRemoteBackend) ConnState() workspace.ConnState          { return workspace.StateConnected }
func (b *stubPOSIXRemoteBackend) Close() error                            { return nil }
func (b *stubPOSIXRemoteBackend) HomeDir(context.Context) (string, error) { return b.target.Home, nil }
func (b *stubPOSIXRemoteBackend) NewWatcher() (workspace.Watcher, error)  { return nil, nil }
func (b *stubPOSIXRemoteBackend) FileStore() editor.FileStore             { return b }

func (b *stubPOSIXRemoteBackend) Stat(_ context.Context, p string) (workspace.FileInfo, error) {
	b.mu.Lock()
	b.statPaths = append(b.statPaths, p)
	content, isFile := b.files[p]
	isDir := b.dirs[p]
	b.mu.Unlock()
	if isDir {
		return workspace.FileInfo{Name: stdpath.Base(p), IsDir: true, Mode: os.ModeDir | 0755}, nil
	}
	if isFile {
		return workspace.FileInfo{Name: stdpath.Base(p), Size: int64(len(content)), IsRegular: true, Mode: 0644}, nil
	}
	return workspace.FileInfo{}, os.ErrNotExist
}

func (b *stubPOSIXRemoteBackend) Lstat(ctx context.Context, p string) (workspace.FileInfo, error) {
	return b.Stat(ctx, p)
}

func (b *stubPOSIXRemoteBackend) Rename(_ context.Context, src, dst string, _ *workspace.FileInfo) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.renameOps = append(b.renameOps, stubRemotePathOp{src: src, dst: dst})
	content, ok := b.files[src]
	if !ok {
		return os.ErrNotExist
	}
	delete(b.files, src)
	b.files[dst] = content
	return nil
}

func (b *stubPOSIXRemoteBackend) Copy(_ context.Context, src, dst string, _ *workspace.FileInfo) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.copyOps = append(b.copyOps, stubRemotePathOp{src: src, dst: dst})
	content, ok := b.files[src]
	if !ok {
		return os.ErrNotExist
	}
	b.files[dst] = content
	return nil
}

func (b *stubPOSIXRemoteBackend) StartTerminalWithOptions(_ context.Context, opts terminal.StartOptions) (*terminal.Session, error) {
	if opts.TargetOS == "" {
		opts.TargetOS = b.target.OS
	}
	if opts.TargetHost == "" {
		opts.TargetHost = b.target.Host
	}
	rec := newRecordingTermBackend()
	return terminal.StartBackendWithOptions(rec, opts)
}

func (b *stubPOSIXRemoteBackend) EvalSymlinks(_ context.Context, p string) (string, error) {
	b.mu.Lock()
	b.evalPaths = append(b.evalPaths, p)
	_, isFile := b.files[p]
	isDir := b.dirs[p]
	b.mu.Unlock()
	if isFile || isDir {
		return p, nil
	}
	return "", os.ErrNotExist
}

func (b *stubPOSIXRemoteBackend) ReadDir(_ context.Context, dir string) ([]workspace.DirEntry, error) {
	b.mu.Lock()
	b.readDirPaths = append(b.readDirPaths, dir)
	if !b.dirs[dir] {
		b.mu.Unlock()
		return nil, os.ErrNotExist
	}
	seen := map[string]workspace.DirEntry{}
	for d := range b.dirs {
		if d != dir && stdpath.Dir(d) == dir {
			name := stdpath.Base(d)
			seen[name] = workspace.DirEntry{Name: name, IsDir: true, Mode: os.ModeDir | 0755}
		}
	}
	for f := range b.files {
		if stdpath.Dir(f) == dir {
			name := stdpath.Base(f)
			seen[name] = workspace.DirEntry{Name: name, IsDir: false, Mode: 0644}
		}
	}
	b.mu.Unlock()
	out := make([]workspace.DirEntry, 0, len(seen))
	for _, e := range seen {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (b *stubPOSIXRemoteBackend) ListFiles(_ context.Context, root string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	prefix := strings.TrimRight(root, "/") + "/"
	var out []string
	for p := range b.files {
		if strings.HasPrefix(p, prefix) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (b *stubPOSIXRemoteBackend) ReadPreview(_ context.Context, p string, _ int64) (workspace.PreviewData, error) {
	b.mu.Lock()
	content, ok := b.files[p]
	b.mu.Unlock()
	if !ok {
		return workspace.PreviewData{}, os.ErrNotExist
	}
	return workspace.PreviewData{Data: []byte(content), Size: int64(len(content))}, nil
}

func (b *stubPOSIXRemoteBackend) OpenData(p string) (string, []byte, bool, editor.DiskState, error) {
	b.mu.Lock()
	b.openPaths = append(b.openPaths, p)
	content, ok := b.files[p]
	b.mu.Unlock()
	if !ok {
		return p, nil, false, editor.DiskState{}, nil
	}
	data := []byte(content)
	state := editor.NewDiskState(editor.FileMeta{Present: true, Size: int64(len(data)), Mode: 0644}, sha256.Sum256(data))
	return p, data, true, state, nil
}

func (b *stubPOSIXRemoteBackend) InspectDisk(p string, prev editor.DiskState, _ bool) (editor.DiskState, error) {
	b.mu.Lock()
	content, ok := b.files[p]
	b.mu.Unlock()
	if !ok {
		return editor.DiskState{}, os.ErrNotExist
	}
	data := []byte(content)
	return editor.NewDiskState(editor.FileMeta{Present: true, Size: int64(len(data)), Mode: 0644}, sha256.Sum256(data)), nil
}

func (b *stubPOSIXRemoteBackend) SaveData(p string, content []byte, _ [32]byte, _ bool, _ bool) (editor.DiskState, error) {
	b.mu.Lock()
	b.files[p] = string(content)
	b.savedContents[p] = string(content)
	b.mu.Unlock()
	return editor.NewDiskState(editor.FileMeta{Present: true, Size: int64(len(content)), Mode: 0644}, sha256.Sum256(content)), nil
}

func TestRemoteOpenModalAndResolveKeepPOSIXPaths(t *testing.T) {
	a, _ := testApp(t)
	stub := newStubPOSIXRemoteBackend("/home/dev", []string{"/srv/project"}, map[string]string{
		"/srv/project/main.go": "package main\nfunc main() {}\n",
	})
	a.ws = stub
	a.root = "/srv/project"

	// Open via the Open modal directory browser (exercises ReadDir, acceptOpen parent Stat, resolveOpenDocPath, and OpenFile).
	a.fileOpen()
	waitPicker(t, a)
	if a.modal == nil || len(a.modal.Visible) != 1 || a.modal.Visible[0].Path != "/srv/project/main.go" {
		t.Fatalf("unexpected Open modal entries: modal=%+v", a.modal)
	}
	a.modalAccept()
	if a.modal != nil {
		t.Fatalf("Open modal failed to open remote file; hint=%q", a.modal.Hint)
	}
	if a.view().Doc.Path != "/srv/project/main.go" || a.view().Doc.Buffer.String() != "package main\nfunc main() {}\n" {
		t.Fatalf("unexpected opened remote doc: path=%q content=%q", a.view().Doc.Path, a.view().Doc.Buffer.String())
	}

	stub.mu.Lock()
	stats := append([]string(nil), stub.statPaths...)
	evals := append([]string(nil), stub.evalPaths...)
	opens := append([]string(nil), stub.openPaths...)
	stub.mu.Unlock()

	sawParentStat := false
	for _, p := range stats {
		if strings.Contains(p, `\`) {
			t.Fatalf("remote Stat received non-POSIX backslash path %q (all=%v)", p, stats)
		}
		if p == "/srv/project" {
			sawParentStat = true
		}
	}
	if !sawParentStat {
		t.Fatalf("expected acceptOpen to Stat POSIX parent /srv/project, got %v", stats)
	}
	if len(opens) == 0 {
		t.Fatalf("expected OpenFile call for /srv/project/main.go, got none")
	}
	for _, p := range opens {
		if p != "/srv/project/main.go" {
			t.Fatalf("expected exact POSIX OpenFile path /srv/project/main.go, got %q (opens=%v)", p, opens)
		}
	}
	sawFileEval := false
	for _, p := range evals {
		if strings.Contains(p, `\`) {
			t.Fatalf("remote EvalSymlinks received non-POSIX backslash path %q (evals=%v)", p, evals)
		}
		if p == "/srv/project/main.go" {
			sawFileEval = true
			continue
		}
		if p != "/srv/project" {
			t.Fatalf("unexpected remote EvalSymlinks path %q (evals=%v)", p, evals)
		}
	}
	if !sawFileEval {
		t.Fatalf("expected EvalSymlinks for /srv/project/main.go, got %v", evals)
	}
}

func TestRemoteOpenAndQuickOpenPreserveLiteralBackslashes(t *testing.T) {
	a, _ := testApp(t)
	literalFile := `/srv/project/docs\draft.txt`
	tildeLiteral := `/srv/project/~\note.txt`
	homeFile := `/home/dev/notes\a.txt`
	stub := newStubPOSIXRemoteBackend("/home/dev", []string{"/srv/project"}, map[string]string{
		literalFile:  "literal backslash content\n",
		tildeLiteral: "literal tilde backslash\n",
		homeFile:     "home literal backslash\n",
	})
	a.ws = stub
	a.root = "/srv/project"

	if got := a.resolveOpenPath("/srv/project", literalFile); got != literalFile {
		t.Fatalf("resolveOpenPath corrupted literal backslash: got %q want %q", got, literalFile)
	}
	if got := a.resolveOpenPath("/srv/project", `~/notes\a.txt`); got != homeFile {
		t.Fatalf("resolveOpenPath home expansion corrupted backslash: got %q want %q", got, homeFile)
	}
	if got := a.resolveOpenPath("/srv/project", `~\note.txt`); got != tildeLiteral {
		t.Fatalf("resolveOpenPath wrongly treated ~\\ as remote home prefix: got %q want %q", got, tildeLiteral)
	}

	// Open modal direct input preserves literal backslash in Stat and OpenData.
	a.fileOpen()
	waitPicker(t, a)
	openInput(a, literalFile)
	a.modalAccept()
	if a.modal != nil {
		t.Fatalf("Open modal failed for remote literal backslash file; hint=%q", a.modal.Hint)
	}
	if a.view().Doc.Path != literalFile || a.view().Doc.Buffer.String() != "literal backslash content\n" {
		t.Fatalf("opened wrong doc for literal backslash: path=%q content=%q", a.view().Doc.Path, a.view().Doc.Buffer.String())
	}

	// Quick Open indexing and exact match preserve literal backslash without splitting on '\'.
	idx := newFileIndexFor(a.root, []string{literalFile}, true)
	if len(idx.Rel) != 1 || idx.Rel[0] != `docs\draft.txt` || idx.Names[0] != `docs\draft.txt` {
		t.Fatalf("remote fileIndex mangled literal backslash: %+v", idx)
	}
	a.setTreeIndex(idx)
	a.quickOpen()
	openInput(a, `docs\draft.txt`)
	if a.modal == nil || len(a.modal.Visible) != 1 || a.modal.Visible[0].Path != literalFile {
		t.Fatalf("Quick Open did not match remote literal backslash file: %+v", a.modal)
	}
	a.modalAccept()
	if a.modal != nil || a.view().Doc.Path != literalFile {
		t.Fatalf("Quick Open accept failed for literal backslash: modal=%v path=%q", a.modal, a.view().Doc.Path)
	}
}

func TestRemoteLSPDefinitionAndWorkspaceEditUseRemoteOSURIs(t *testing.T) {
	a, _ := testApp(t)
	mainPath := "/srv/project/main.go"
	targetPath := "/srv/project/target.go"
	bsPath := `/srv/project/docs\draft.txt`
	stub := newStubPOSIXRemoteBackend("/home/dev", []string{"/srv/project"}, map[string]string{
		mainPath:   "package main\nfunc main() { helper() }\n",
		targetPath: "package main\nfunc helper() {}\n",
		bsPath:     "old_token\n",
	})
	a.ws = stub
	a.root = "/srv/project"

	if err := a.open(mainPath); err != nil {
		t.Fatalf("open remote main.go failed: %v", err)
	}
	doc := a.view().Doc
	if doc.Path != mainPath {
		t.Fatalf("doc.Path = %q, want %q", doc.Path, mainPath)
	}

	clientConn, serverConn := net.Pipe()
	defer serverConn.Close()

	var mu sync.Mutex
	var gotRootURI, gotDefReqURI string
	handler := jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			var p struct {
				RootURI string `json:"rootUri"`
			}
			_ = json.Unmarshal(*req.Params, &p)
			mu.Lock()
			gotRootURI = p.RootURI
			mu.Unlock()
			return map[string]any{
				"capabilities": map[string]any{
					"definitionProvider": true,
					"renameProvider":     true,
				},
			}, nil
		case "textDocument/definition":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(*req.Params, &p)
			mu.Lock()
			gotDefReqURI = p.TextDocument.URI
			mu.Unlock()
			return []map[string]any{{
				"uri": "file:///srv/project/target.go",
				"range": map[string]any{
					"start": map[string]int{"line": 1, "character": 5},
					"end":   map[string]int{"line": 1, "character": 11},
				},
			}}, nil
		case "shutdown":
			return nil, nil
		}
		return nil, nil
	})
	srv := jsonrpc2.NewConn(a.ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), handler)
	defer srv.Close()

	client, err := lsp.StartStreamWithOS(a.ctx, a.root, "linux", config.Server{Command: "mock-linux-lsp"}, clientConn, nil, nil, nil, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStreamWithOS failed: %v", err)
	}
	defer client.Close()

	a.clients["go"] = client
	a.bindDocLSP(doc, resolvedLanguage{ServerKey: "go", LanguageID: "go"}, client)
	a.view().Set(strings.Index(doc.Buffer.String(), "helper"), false)

	// 1. Definition jump from a Linux language server must decode file:///srv/project/target.go
	// as POSIX /srv/project/target.go even when the SunBook client runs on Windows.
	a.definition(false)
	waitUpdates(t, a, func() bool { return a.view().Doc.Path == targetPath })

	mu.Lock()
	rootURI, defReqURI := gotRootURI, gotDefReqURI
	mu.Unlock()
	if rootURI != "file:///srv/project" {
		t.Fatalf("LSP initialize rootUri = %q, want file:///srv/project", rootURI)
	}
	if defReqURI != "file:///srv/project/main.go" {
		t.Fatalf("LSP definition request uri = %q, want file:///srv/project/main.go", defReqURI)
	}
	row, col := a.view().Doc.Buffer.Position(a.view().Head())
	if row != 1 || col != 5 {
		t.Fatalf("definition jump landed at (%d,%d), want (1,5)", row, col)
	}

	// 2. WorkspaceEdit (e.g. rename) returning POSIX URIs (including percent-encoded backslash)
	// must decode to exact POSIX paths and apply edits cleanly.
	a.previewWorkspaceEditTitled("Rename", lsp.WorkspaceEdit{
		Changes: map[string][]lsp.TextEdit{
			"file:///srv/project/target.go": {{
				Range:   lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 11}},
				NewText: "renamedHelper",
			}},
			"file:///srv/project/docs%5Cdraft.txt": {{
				Range:   lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 9}},
				NewText: "new_token",
			}},
		},
	})
	if a.modal == nil {
		t.Fatalf("expected Rename preview modal, got message=%q", a.message)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.modal != nil {
		t.Fatalf("Rename accept did not close modal; hint=%q", a.modal.Hint)
	}
	if !strings.Contains(a.view().Doc.Buffer.String(), "func renamedHelper()") {
		t.Fatalf("target.go not renamed: %q", a.view().Doc.Buffer.String())
	}
	var bsDoc *editor.Document
	for _, d := range a.docs {
		if d.Path == bsPath {
			bsDoc = d
			break
		}
	}
	if bsDoc == nil || bsDoc.Buffer.String() != "new_token\n" {
		t.Fatalf("workspace edit did not open/edit remote backslash file %q: doc=%v", bsPath, bsDoc)
	}
	a.save(bsDoc, nil)
	stub.mu.Lock()
	savedBS := stub.savedContents[bsPath]
	stub.mu.Unlock()
	if savedBS != "new_token\n" {
		t.Fatalf("saving renamed remote backslash file wrote %q, want %q", savedBS, "new_token\n")
	}
}

func TestRemoteExplorerMoveCopyRenameAndSaveAsKeepPOSIXPaths(t *testing.T) {
	a, _ := testApp(t)
	stub := newStubPOSIXRemoteBackend("/home/dev", []string{
		"/srv/project",
		"/srv/project/dest",
		"/srv/project/copybox",
		"/srv/project/sub",
	}, map[string]string{
		"/srv/project/main.go":  "package main\n",
		"/srv/project/other.go": "package other\n",
	})
	a.ws = stub
	a.root = "/srv/project"
	a.readOnly = false

	// 1. Move main.go into trailing-slash remote directory "dest/".
	a.tree = []treeEntry{{Path: "/srv/project/main.go", Name: "main.go"}}
	a.treeSelected = 0
	a.openExplorerMoveModal(false)
	if a.modal == nil {
		t.Fatalf("expected move modal, got message=%q", a.message)
	}
	a.modal.Input = "dest/"
	a.modal.Accept(false)
	if a.modal != nil {
		t.Fatalf("move to trailing-slash dir failed: hint=%q message=%q", a.modal.Hint, a.message)
	}

	// 2. Move other.go into existing remote directory "dest" (without trailing slash).
	a.tree = []treeEntry{{Path: "/srv/project/other.go", Name: "other.go"}}
	a.treeSelected = 0
	a.openExplorerMoveModal(false)
	a.modal.Input = "dest"
	a.modal.Accept(false)
	if a.modal != nil {
		t.Fatalf("move to existing dir failed: hint=%q message=%q", a.modal.Hint, a.message)
	}

	// 3. Copy /srv/project/dest/main.go into remote directory "copybox/".
	a.tree = []treeEntry{{Path: "/srv/project/dest/main.go", Name: "main.go"}}
	a.treeSelected = 0
	a.openExplorerMoveModal(true)
	a.modal.Input = "copybox/"
	a.modal.Accept(false)
	if a.modal != nil {
		t.Fatalf("copy to dir failed: hint=%q message=%q", a.modal.Hint, a.message)
	}

	// 4. Rename /srv/project/dest/other.go -> renamed.go inside /srv/project/dest.
	a.tree = []treeEntry{{Path: "/srv/project/dest/other.go", Name: "other.go"}}
	a.treeSelected = 0
	a.renameExplorerSelected()
	if a.modal == nil {
		t.Fatalf("expected rename modal, got message=%q", a.message)
	}
	a.modal.Input = "renamed.go"
	a.modal.Accept(false)
	if a.modal != nil {
		t.Fatalf("explorer rename failed: hint=%q message=%q", a.modal.Hint, a.message)
	}

	// 5. Save As with relative POSIX path "sub/saved.go" and absolute "/srv/project/abs.go".
	if err := a.open("/srv/project/dest/main.go"); err != nil {
		t.Fatalf("open moved file failed: %v", err)
	}
	a.saveAs(a.view().Doc, nil)
	if a.modal == nil || a.modal.Accept == nil {
		t.Fatalf("expected Save As modal")
	}
	a.modal.Input = "sub/saved.go"
	a.modal.Accept(false)
	if a.view().Doc.Path != "/srv/project/sub/saved.go" {
		t.Fatalf("Save As relative path = %q, want %q", a.view().Doc.Path, "/srv/project/sub/saved.go")
	}
	a.saveAs(a.view().Doc, nil)
	a.modal.Input = "/srv/project/abs.go"
	a.modal.Accept(false)
	if a.view().Doc.Path != "/srv/project/abs.go" {
		t.Fatalf("Save As absolute path = %q, want %q", a.view().Doc.Path, "/srv/project/abs.go")
	}

	stub.mu.Lock()
	renames := append([]stubRemotePathOp(nil), stub.renameOps...)
	copies := append([]stubRemotePathOp(nil), stub.copyOps...)
	savedSub, okSub := stub.savedContents["/srv/project/sub/saved.go"]
	savedAbs, okAbs := stub.savedContents["/srv/project/abs.go"]
	stub.mu.Unlock()

	wantRenames := []stubRemotePathOp{
		{src: "/srv/project/main.go", dst: "/srv/project/dest/main.go"},
		{src: "/srv/project/other.go", dst: "/srv/project/dest/other.go"},
		{src: "/srv/project/dest/other.go", dst: "/srv/project/dest/renamed.go"},
	}
	if len(renames) != len(wantRenames) {
		t.Fatalf("rename ops = %+v, want %+v", renames, wantRenames)
	}
	for i := range wantRenames {
		if renames[i] != wantRenames[i] {
			t.Fatalf("rename[%d] = %+v, want %+v", i, renames[i], wantRenames[i])
		}
	}
	wantCopies := []stubRemotePathOp{
		{src: "/srv/project/dest/main.go", dst: "/srv/project/copybox/main.go"},
	}
	if len(copies) != len(wantCopies) || copies[0] != wantCopies[0] {
		t.Fatalf("copy ops = %+v, want %+v", copies, wantCopies)
	}
	if !okSub || savedSub != "package main\n" {
		t.Fatalf("expected Save As relative remote file at /srv/project/sub/saved.go, ok=%v content=%q", okSub, savedSub)
	}
	if !okAbs || savedAbs != "package main\n" {
		t.Fatalf("expected Save As absolute remote file at /srv/project/abs.go, ok=%v content=%q", okAbs, savedAbs)
	}
}

func TestRemoteTerminalOSC7AndOSC8OpenPOSIXPaths(t *testing.T) {
	a, _ := testApp(t)
	stub := newStubPOSIXRemoteBackend("/home/dev", []string{
		"/srv/project",
		"/srv/project/sub",
	}, map[string]string{
		"/srv/project/sub/note.txt":  "line one\nline two\n",
		"/srv/project/sub/linked.go": "package sub\n",
	})
	a.ws = stub
	a.root = "/srv/project"

	a.newTerminal()
	if a.terminalActive == nil || a.terminalActive.session == nil {
		t.Fatalf("expected remote terminal tab to start, message=%q", a.message)
	}
	tab := a.terminalActive

	// Remote POSIX shell emits OSC 7 changing working directory to /srv/project/sub,
	// then prints a relative file:line:col reference and an OSC 8 file: hyperlink.
	a.feedTerminalTab(tab, []byte("\x1b]7;file:///srv/project/sub\x07note.txt:2:3\r\n\x1b]8;;file:///srv/project/sub/linked.go\x07linked\x1b]8;;\x07\r\n"))
	if tab.session.CWD != "/srv/project/sub" {
		t.Fatalf("session.CWD = %q, want %q", tab.session.CWD, "/srv/project/sub")
	}
	if tab.cwd != "/srv/project/sub" {
		t.Fatalf("tab.cwd = %q, want %q", tab.cwd, "/srv/project/sub")
	}

	// Clicking the relative path "note.txt:2:3" on row 0 must resolve against tab.cwd (/srv/project/sub).
	if !a.tryOpenTerminalLink(tab, 0, 2) {
		t.Fatalf("tryOpenTerminalLink failed for relative file after POSIX OSC 7 (cwd=%q)", tab.cwd)
	}
	if a.view().Doc.Path != "/srv/project/sub/note.txt" {
		t.Fatalf("opened relative path = %q, want %q", a.view().Doc.Path, "/srv/project/sub/note.txt")
	}
	row, col := a.view().Doc.Buffer.Position(a.view().Head())
	if row != 1 || col != 2 {
		t.Fatalf("relative link cursor = (%d,%d), want (1,2)", row, col)
	}

	// Clicking the OSC 8 file: hyperlink on row 1 must decode POSIX file:///srv/project/sub/linked.go.
	if !a.tryOpenTerminalLink(tab, 1, 2) {
		t.Fatalf("tryOpenTerminalLink failed for POSIX OSC 8 file: hyperlink")
	}
	if a.view().Doc.Path != "/srv/project/sub/linked.go" {
		t.Fatalf("opened OSC 8 file = %q, want %q", a.view().Doc.Path, "/srv/project/sub/linked.go")
	}
}
