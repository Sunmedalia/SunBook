package ui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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
	"sunbook/internal/plugin"
	"sunbook/internal/text"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

type mockLSPBackend struct {
	*workspace.LocalBackend
	remote bool

	mu       sync.Mutex
	started  []config.Server
	conns    []*jsonrpc2.Conn
	resolved int
}

func (m *mockLSPBackend) Target() workspace.Target {
	t := m.LocalBackend.Target()
	if m.remote {
		t.IsRemote = true
		t.Host = "devbox"
	}
	return t
}

func (m *mockLSPBackend) StartLSPWithOptions(ctx context.Context, root string, server config.Server, _ workspace.ToolExecOptions, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	return m.StartLSP(ctx, root, server, onDiagnostics, onMessage)
}

func (m *mockLSPBackend) StartLSP(ctx context.Context, root string, server config.Server, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	m.mu.Lock()
	m.started = append(m.started, server)
	m.mu.Unlock()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	srvConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(testStdio{c2sR, s2cW}, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			return map[string]any{
				"capabilities": map[string]any{
					"positionEncoding": "utf-16",
					"textDocumentSync": 2,
					"completionProvider": map[string]any{
						"resolveProvider":   true,
						"triggerCharacters": []string{".", ":"},
					},
				},
			}, nil
		case "textDocument/completion":
			return map[string]any{
				"isIncomplete": false,
				"items": []map[string]any{
					{
						"label":            "println!",
						"kind":             3,
						"insertText":       "println!($1)$0",
						"insertTextFormat": 2,
					},
					{
						"label": "HashMap",
						"kind":  7,
						"data":  map[string]any{"import": "std::collections::HashMap"},
					},
				},
			}, nil
		case "completionItem/resolve":
			m.mu.Lock()
			m.resolved++
			m.mu.Unlock()
			var item map[string]any
			if req.Params != nil {
				_ = json.Unmarshal(*req.Params, &item)
			}
			if label, _ := item["label"].(string); label != "HashMap" {
				return item, nil
			}
			return map[string]any{
				"label":  "HashMap",
				"detail": "use std::collections::HashMap",
				"additionalTextEdits": []map[string]any{{
					"range":   map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 0}},
					"newText": "use std::collections::HashMap;\n",
				}},
			}, nil
		case "shutdown":
			return nil, nil
		default:
			return nil, nil
		}
	}))
	m.mu.Lock()
	m.conns = append(m.conns, srvConn)
	m.mu.Unlock()
	closeExtra := func() {
		_ = srvConn.Close()
		_ = c2sR.Close()
		_ = c2sW.Close()
		_ = s2cR.Close()
		_ = s2cW.Close()
	}
	return lsp.StartStream(ctx, root, server, testStdio{s2cR, c2sW}, nil, closeExtra, onDiagnostics, onMessage)
}

func (m *mockLSPBackend) startCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.started)
}

func (m *mockLSPBackend) lastStarted() config.Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.started[len(m.started)-1]
}

func (m *mockLSPBackend) resolveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.resolved
}

func waitUIUntil(t *testing.T, a *App, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for {
			select {
			case fn := <-a.updates:
				fn()
			default:
				goto checked
			}
		}
	checked:
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for UI condition")
}

func TestStripLSPSnippet(t *testing.T) {
	cases := []struct {
		in         string
		wantPlain  string
		wantCursor int
	}{
		{"println!($1)$0", "println!()", 9},
		{"vec![$0]", "vec![]", 5},
		{"foo(${1:arg}, ${2:other})$0", "foo(arg, other)", 7},
		{"fmt(${1|alpha,beta,gamma|})$0", "fmt(alpha)", 9},
		{"outer(${1:inner(${2:x})})$0", "outer(inner(x))", 14},
		{`price \$100 \\ end`, `price $100 \ end`, 16},
		{"${UNKNOWN_VAR:fallback}!", "fallback!", 9},
		{"$SHELL_VAR", "$SHELL_VAR", 10},
		{"plain", "plain", 5},
	}
	for _, tc := range cases {
		gotPlain, gotCursor := stripLSPSnippet(tc.in)
		if gotPlain != tc.wantPlain || gotCursor != tc.wantCursor {
			t.Errorf("stripLSPSnippet(%q) = (%q, %d), want (%q, %d)", tc.in, gotPlain, gotCursor, tc.wantPlain, tc.wantCursor)
		}
	}
}

func TestLSPPluginDynamicLifecycleSnippetAndCompletionResolve(t *testing.T) {
	app, _ := testApp(t)
	dir := app.root
	rsPath := filepath.Join(dir, "main.rs")
	if err := os.WriteFile(rsPath, []byte("fn main() {\n    pr\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfgDir := t.TempDir()
	app.cfg.FilePath = filepath.Join(cfgDir, "config.json")
	app.cfg.PluginSettings = map[string]map[string]any{}

	mockWS := &mockLSPBackend{LocalBackend: workspace.NewLocalBackend()}
	app.ws = mockWS

	if err := app.open(rsPath); err != nil {
		t.Fatal(err)
	}

	// Before enabling any Rust plugin, no LSP starts for .rs.
	if mockWS.startCount() != 0 {
		t.Fatalf("expected 0 LSP starts before plugin enabled, got %d", mockWS.startCount())
	}

	rustManifest := plugin.Manifest{
		ID:          "lsp-rust",
		Name:        "Rust (rust-analyzer)",
		Version:     "1.0.0",
		APIVersion:  1,
		Description: "Rust LSP",
		Runtime:     "declarative",
		Permissions: []string{plugin.LSPServer},
		LanguageServers: []plugin.LanguageServerConfig{{
			ID:                 "rust",
			Command:            "rust-analyzer",
			CommandSetting:     "command",
			ArgsSetting:        "extra-args",
			Extensions:         []string{".rs"},
			LanguageID:         "rust",
			CommentPrefix:      "//",
			InitTimeoutSeconds: 30,
			SettingBindings:    map[string]string{"rust-analyzer.checkOnSave": "check-on-save"},
		}},
		Settings: []plugin.Setting{
			{ID: "command", Title: "Command", Type: "string", Default: "rust-analyzer"},
			{ID: "extra-args", Title: "Extra Args", Type: "string", Default: ""},
			{ID: "check-on-save", Title: "Check on Save", Type: "boolean", Default: true},
		},
	}

	// Verify review disclosure mentions unsandboxed external LSP command and extensions.
	app.reviewPlugin(plugin.Status{Entry: plugin.Entry{Manifest: rustManifest}, State: plugin.Disabled})
	if app.modal == nil {
		t.Fatal("expected reviewPlugin modal")
	}
	reviewText := strings.Join(app.modal.Body, "\n")
	if !strings.Contains(reviewText, "unsandboxed") || !strings.Contains(reviewText, "rust-analyzer") || !strings.Contains(reviewText, ".rs") {
		t.Fatalf("reviewPlugin body missing LSP disclosure:\n%s", reviewText)
	}
	app.modal = nil

	// Enable the declarative LSP plugin -> hot-starts LSP for already-open main.rs.
	app.pluginStatuses = []plugin.Status{{
		Entry: plugin.Entry{Directory: filepath.Join(cfgDir, "plugins", "lsp-rust"), Manifest: rustManifest},
		State: plugin.Ready,
	}}
	app.syncPluginLanguageServers()

	rsKey := pluginLSPServerKey("lsp-rust", "rust")
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.clients[rsKey] != nil && app.docHasLSPClient(app.view().Doc, app.clients[rsKey])
	})
	if mockWS.startCount() != 1 || mockWS.lastStarted().InitTimeoutSec != 30 {
		t.Fatalf("unexpected LSP start config: count=%d srv=%+v", mockWS.startCount(), mockWS.lastStarted())
	}

	// Place cursor right after "pr" on line 1 and trigger manual LSP completion.
	doc := app.view().Doc
	head := doc.Buffer.LineStart(1) + len("    pr")
	app.view().Set(head, false)
	app.requestCompletion(true)

	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.completion != nil && app.completion.FromLSP && len(app.completion.Items) > 0
	})

	// Accept snippet completion "println!($1)$0" -> inserts "println!()" with cursor inside parens!
	if app.completion.Items[0].Label != "println!" {
		t.Fatalf("expected println! first, got %+v", app.completion.Items)
	}
	app.acceptCompletion()
	gotLine1 := doc.Buffer.Line(1)
	if gotLine1 != "    println!()" {
		t.Fatalf("line 1 after snippet completion = %q, want %q", gotLine1, "    println!()")
	}
	wantCursor := doc.Buffer.LineStart(1) + len("    println!(")
	if app.view().Head() != wantCursor {
		t.Fatalf("cursor after snippet completion = %d, want %d", app.view().Head(), wantCursor)
	}

	// Now test completionItem/resolve auto-import on "HashMap".
	endOfLine1 := doc.Buffer.LineStart(1) + len(doc.Buffer.Line(1))
	app.apply([]text.Edit{{Start: endOfLine1, End: endOfLine1, Text: "\n    Ha"}})
	app.view().Set(endOfLine1+len("\n    Ha"), false)
	app.requestCompletion(true)
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.completion != nil && app.completion.FromLSP && len(app.completion.Items) > 0 && app.completion.Items[0].Label == "HashMap"
	})
	app.acceptCompletion()
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return strings.Contains(doc.Buffer.String(), "use std::collections::HashMap;")
	})
	if mockWS.resolveCount() == 0 {
		t.Fatal("expected completionItem/resolve to be invoked")
	}
	if !strings.Contains(doc.Buffer.String(), "    HashMap") {
		t.Fatalf("expected HashMap inserted, got:\n%s", doc.Buffer.String())
	}

	// Updating plugin settings hot-restarts the LSP client with the new args.
	if err := app.savePluginSetting(rustManifest, "extra-args", "--log-file /tmp/ra.log"); err != nil {
		t.Fatalf("savePluginSetting failed: %v", err)
	}
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return mockWS.startCount() == 2 && app.clients[rsKey] != nil && app.docHasLSPClient(doc, app.clients[rsKey])
	})
	if len(mockWS.lastStarted().Args) != 2 || mockWS.lastStarted().Args[0] != "--log-file" {
		t.Fatalf("expected updated args on hot restart, got %#v", mockWS.lastStarted().Args)
	}

	// Disabling the plugin shuts down the LSP client and detaches the document.
	app.pluginStatuses[0].State = plugin.Disabled
	app.syncPluginLanguageServers()
	if app.clients[rsKey] != nil || len(app.docLSPBindings(doc)) != 0 {
		t.Fatalf("expected LSP client closed and detached after disable")
	}

	// Re-enabling in Read-Only mode must NEVER start an external LSP server.
	app.setReadOnly(true)
	app.pluginStatuses[0].State = plugin.Ready
	app.syncPluginLanguageServers()
	if mockWS.startCount() != 2 || app.clients[rsKey] != nil {
		t.Fatalf("expected no LSP start in Read-Only mode, startCount=%d", mockWS.startCount())
	}

	// Conflict detection & deterministic priority between two enabled plugins claiming .rs.
	app.pluginStatuses = []plugin.Status{
		{Entry: plugin.Entry{Manifest: rustManifest}, State: plugin.Ready},
		{
			Entry: plugin.Entry{Manifest: plugin.Manifest{
				ID:          "lsp-alt-rust",
				Name:        "Alt Rust",
				Version:     "1.0.0",
				APIVersion:  1,
				Runtime:     "declarative",
				Permissions: []string{plugin.LSPServer},
				LanguageServers: []plugin.LanguageServerConfig{{
					ID:         "alt",
					Command:    "alt-rust-lsp",
					Extensions: []string{".rs"},
					LanguageID: "rust",
				}},
			}},
			State: plugin.Ready,
		},
	}
	rl, ok := app.resolveLanguage(rsPath)
	if !ok || rl.PluginID != "lsp-alt-rust" {
		t.Fatalf("expected lexicographically first plugin lsp-alt-rust to win, got %+v (ok=%v)", rl, ok)
	}
	conflicts := app.pluginLanguageServerConflicts()
	if len(conflicts["lsp-rust"]) == 0 || len(conflicts["lsp-alt-rust"]) == 0 {
		t.Fatalf("expected conflict notes for both plugins, got %#v", conflicts)
	}

	// Remote-SSH must reject plugin-relative ./command.
	mockWS.remote = true
	app.setReadOnly(false)
	app.pluginStatuses = []plugin.Status{{
		Entry: plugin.Entry{
			Directory: dir,
			Manifest: plugin.Manifest{
				ID:          "lsp-localbin",
				Name:        "Local Bin",
				Version:     "1.0.0",
				APIVersion:  1,
				Runtime:     "declarative",
				Permissions: []string{plugin.LSPServer},
				LanguageServers: []plugin.LanguageServerConfig{{
					ID:         "local",
					Command:    "./fake-lsp",
					Extensions: []string{".rs"},
					LanguageID: "rust",
				}},
			},
		},
		State: plugin.Ready,
	}}
	if err := os.WriteFile(filepath.Join(dir, "fake-lsp"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	app.syncPluginLanguageServers()
	localKey := pluginLSPServerKey("lsp-localbin", "local")
	if !strings.Contains(app.serverErrors[localKey], "Remote-SSH") {
		t.Fatalf("expected Remote-SSH error for relative plugin LSP binary, got %q", app.serverErrors[localKey])
	}
}

type blockingLSPBackend struct {
	*workspace.LocalBackend

	mu            sync.Mutex
	active        int
	maxConcurrent int
	startCalls    int
	startedCh     chan context.Context
	initRelease   chan struct{}
	exitRelease   chan struct{}
	closeRelease  chan struct{}
	resolveGate   chan struct{}
	resolveHit    chan struct{}
	resolveDone   chan struct{}
}

func (b *blockingLSPBackend) StartLSPWithOptions(ctx context.Context, root string, server config.Server, _ workspace.ToolExecOptions, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	return b.StartLSP(ctx, root, server, onDiagnostics, onMessage)
}

func (b *blockingLSPBackend) StartLSP(ctx context.Context, root string, server config.Server, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	b.mu.Lock()
	b.startCalls++
	callNum := b.startCalls
	b.active++
	if b.active > b.maxConcurrent {
		b.maxConcurrent = b.active
	}
	initRel := b.initRelease
	exitRel := b.exitRelease
	closeRel := b.closeRelease
	startedCh := b.startedCh
	b.mu.Unlock()

	if startedCh != nil {
		startedCh <- ctx
	}

	if initRel != nil {
		select {
		case <-initRel:
		case <-ctx.Done():
			if exitRel != nil {
				<-exitRel
			}
			b.mu.Lock()
			b.active--
			b.mu.Unlock()
			return nil, ctx.Err()
		}
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	srvConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(testStdio{c2sR, s2cW}, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			return map[string]any{
				"capabilities": map[string]any{
					"positionEncoding": "utf-16",
					"textDocumentSync": 2,
					"completionProvider": map[string]any{
						"resolveProvider": true,
					},
				},
			}, nil
		case "textDocument/completion":
			return map[string]any{
				"isIncomplete": false,
				"items": []map[string]any{{
					"label": "HashMap",
					"kind":  7,
					"data":  map[string]any{"import": "std::collections::HashMap", "call": callNum},
				}},
			}, nil
		case "completionItem/resolve":
			b.mu.Lock()
			hit := b.resolveHit
			gate := b.resolveGate
			done := b.resolveDone
			b.mu.Unlock()
			if hit != nil {
				select {
				case hit <- struct{}{}:
				default:
				}
			}
			if gate != nil {
				select {
				case <-gate:
				case <-ctx.Done():
					if done != nil {
						select {
						case done <- struct{}{}:
						default:
						}
					}
					return nil, ctx.Err()
				}
			}
			if done != nil {
				select {
				case done <- struct{}{}:
				default:
				}
			}
			return map[string]any{
				"label":  "HashMap",
				"detail": "use std::collections::HashMap",
				"additionalTextEdits": []map[string]any{{
					"range":   map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 0}},
					"newText": "use std::collections::HashMap;\n",
				}},
			}, nil
		case "shutdown":
			return nil, nil
		default:
			return nil, nil
		}
	}))

	var releaseOnce sync.Once
	closeExtra := func() {
		releaseOnce.Do(func() {
			if closeRel != nil {
				<-closeRel
			}
			_ = srvConn.Close()
			_ = c2sR.Close()
			_ = c2sW.Close()
			_ = s2cR.Close()
			_ = s2cW.Close()
			b.mu.Lock()
			b.active--
			b.mu.Unlock()
		})
	}
	client, err := lsp.StartStream(ctx, root, server, testStdio{s2cR, c2sW}, nil, closeExtra, onDiagnostics, onMessage)
	if err != nil {
		closeExtra()
		return nil, err
	}
	return client, nil
}

func TestLSPPluginDisableCancelsInFlightInitAndReconfigureSerializes(t *testing.T) {
	app, _ := testApp(t)
	rsPath := filepath.Join(app.root, "lib.rs")
	if err := os.WriteFile(rsPath, []byte("fn demo() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfgDir := t.TempDir()
	app.cfg.FilePath = filepath.Join(cfgDir, "config.json")
	app.cfg.PluginSettings = map[string]map[string]any{}

	backend := &blockingLSPBackend{
		LocalBackend: workspace.NewLocalBackend(),
		startedCh:    make(chan context.Context, 4),
		initRelease:  make(chan struct{}),
	}
	app.ws = backend
	if err := app.open(rsPath); err != nil {
		t.Fatal(err)
	}

	rustManifest := plugin.Manifest{
		ID:          "lsp-rust",
		Name:        "Rust",
		Version:     "1.0.0",
		APIVersion:  1,
		Runtime:     "declarative",
		Permissions: []string{plugin.LSPServer},
		LanguageServers: []plugin.LanguageServerConfig{{
			ID:          "rust",
			Command:     "rust-analyzer",
			ArgsSetting: "extra-args",
			Extensions:  []string{".rs"},
			LanguageID:  "rust",
		}},
		Settings: []plugin.Setting{
			{ID: "extra-args", Title: "Extra Args", Type: "string", Default: ""},
		},
	}

	// 1. Disabling plugin must immediately cancel the in-flight StartLSP context.
	app.pluginStatuses = []plugin.Status{{
		Entry: plugin.Entry{Manifest: rustManifest},
		State: plugin.Ready,
	}}
	app.syncPluginLanguageServers()

	var ctx1 context.Context
	select {
	case ctx1 = <-backend.startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StartLSP #1")
	}
	if ctx1.Err() != nil {
		t.Fatalf("expected active start context before disable, got %v", ctx1.Err())
	}

	app.pluginStatuses[0].State = plugin.Disabled
	app.syncPluginLanguageServers()
	select {
	case <-ctx1.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("expected StartLSP #1 context to be cancelled immediately when plugin disabled")
	}

	// 2. Reconfiguring while StartLSP #2 is still initializing must cancel #2 and
	// wait for #2 to exit before launching replacement #3 (no concurrent cache access).
	exitGate2 := make(chan struct{})
	backend.mu.Lock()
	backend.initRelease = make(chan struct{})
	backend.exitRelease = exitGate2
	backend.mu.Unlock()

	app.pluginStatuses[0].State = plugin.Ready
	app.syncPluginLanguageServers()

	var ctx2 context.Context
	select {
	case ctx2 = <-backend.startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StartLSP #2")
	}

	// Allow #3 to complete initialization once it starts, and arm closeGate3 so we
	// can verify #4 waits for #3's Close() to finish on a subsequent reconfigure.
	closeGate3 := make(chan struct{})
	backend.mu.Lock()
	backend.initRelease = nil
	backend.exitRelease = nil
	backend.closeRelease = closeGate3
	backend.mu.Unlock()

	if err := app.savePluginSetting(rustManifest, "extra-args", "--v2"); err != nil {
		t.Fatalf("savePluginSetting failed: %v", err)
	}
	select {
	case <-ctx2.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("expected StartLSP #2 to be cancelled on hot reconfigure")
	}
	// While #2 has not finished exiting, #3 must NOT have started yet.
	select {
	case <-backend.startedCh:
		t.Fatal("replacement StartLSP #3 started before previous instance #2 exited")
	case <-time.After(60 * time.Millisecond):
	}

	// Release #2 exit -> #3 should now start and attach cleanly.
	close(exitGate2)
	select {
	case <-backend.startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for replacement StartLSP #3 after #2 exited")
	}
	rsKey := pluginLSPServerKey("lsp-rust", "rust")
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return app.clients[rsKey] != nil && app.docHasLSPClient(app.view().Doc, app.clients[rsKey])
	})

	// 3. Reconfiguring while #3 is running must wait for #3's Close() before starting #4.
	backend.mu.Lock()
	backend.closeRelease = nil
	backend.mu.Unlock()
	if err := app.savePluginSetting(rustManifest, "extra-args", "--v3"); err != nil {
		t.Fatalf("savePluginSetting(--v3) failed: %v", err)
	}
	select {
	case <-backend.startedCh:
		t.Fatal("replacement StartLSP #4 started before running instance #3 finished closing")
	case <-time.After(60 * time.Millisecond):
	}
	close(closeGate3)
	select {
	case <-backend.startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for replacement StartLSP #4 after #3 closed")
	}
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return app.clients[rsKey] != nil && app.docHasLSPClient(app.view().Doc, app.clients[rsKey])
	})

	backend.mu.Lock()
	maxConc := backend.maxConcurrent
	backend.mu.Unlock()
	if maxConc != 1 {
		t.Fatalf("expected maxConcurrent LSP instances == 1, got %d", maxConc)
	}
}

func TestLSPPluginRemoteSSHRelativeCommandRecoversAfterSettingFix(t *testing.T) {
	app, _ := testApp(t)
	rsPath := filepath.Join(app.root, "main.rs")
	if err := os.WriteFile(rsPath, []byte("fn main() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfgDir := t.TempDir()
	app.cfg.FilePath = filepath.Join(cfgDir, "config.json")
	app.cfg.PluginSettings = map[string]map[string]any{}

	mockWS := &mockLSPBackend{LocalBackend: workspace.NewLocalBackend(), remote: true}
	app.ws = mockWS
	if err := app.open(rsPath); err != nil {
		t.Fatal(err)
	}

	pluginDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pluginDir, "fake-lsp"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	manifest := plugin.Manifest{
		ID:          "lsp-localbin",
		Name:        "Local Bin",
		Version:     "1.0.0",
		APIVersion:  1,
		Runtime:     "declarative",
		Permissions: []string{plugin.LSPServer},
		LanguageServers: []plugin.LanguageServerConfig{{
			ID:             "local",
			Command:        "./fake-lsp",
			CommandSetting: "command",
			ArgsSetting:    "extra-args",
			Extensions:     []string{".rs"},
			LanguageID:     "rust",
		}},
		Settings: []plugin.Setting{
			{ID: "command", Title: "Command", Type: "string", Default: "./fake-lsp"},
			{ID: "extra-args", Title: "Extra Args", Type: "string", Default: ""},
		},
	}

	app.pluginStatuses = []plugin.Status{{
		Entry: plugin.Entry{Directory: pluginDir, Manifest: manifest},
		State: plugin.Ready,
	}}
	app.syncPluginLanguageServers()

	key := pluginLSPServerKey("lsp-localbin", "local")
	if !strings.Contains(app.serverErrors[key], "Remote-SSH") {
		t.Fatalf("expected Remote-SSH error initially, got %q", app.serverErrors[key])
	}
	if mockWS.startCount() != 0 {
		t.Fatalf("expected 0 starts while relative command rejected, got %d", mockWS.startCount())
	}

	// Updating command setting to a valid remote binary must clear the old error and start immediately.
	if err := app.savePluginSetting(manifest, "command", "rust-analyzer"); err != nil {
		t.Fatalf("savePluginSetting(command) failed: %v", err)
	}
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.clients[key] != nil && app.docHasLSPClient(app.view().Doc, app.clients[key]) && app.serverErrors[key] == ""
	})
	if mockWS.startCount() != 1 || mockWS.lastStarted().Command != "rust-analyzer" {
		t.Fatalf("expected remote rust-analyzer started after fix, count=%d srv=%+v", mockWS.startCount(), mockWS.lastStarted())
	}

	// Introducing a ResolveErr (bad quotes in extra-args) and then fixing it must also recover automatically.
	if err := app.savePluginSetting(manifest, "extra-args", `"unclosed`); err != nil {
		t.Fatalf("savePluginSetting(bad extra-args) failed: %v", err)
	}
	if app.serverErrors[key] == "" || app.clients[key] != nil {
		t.Fatalf("expected resolve error and stopped client, err=%q client=%v", app.serverErrors[key], app.clients[key])
	}
	if err := app.savePluginSetting(manifest, "extra-args", "--stdio"); err != nil {
		t.Fatalf("savePluginSetting(fixed extra-args) failed: %v", err)
	}
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return mockWS.startCount() == 2 && app.clients[key] != nil && app.serverErrors[key] == ""
	})
}

func TestCompletionAsyncResolvePreservesMovedCursorAndViewChanges(t *testing.T) {
	app, _ := testApp(t)
	rsPath := filepath.Join(app.root, "main.rs")
	initialSrc := "fn main() {\n    Ha\n}\n"
	if err := os.WriteFile(rsPath, []byte(initialSrc), 0644); err != nil {
		t.Fatal(err)
	}
	cfgDir := t.TempDir()
	app.cfg.FilePath = filepath.Join(cfgDir, "config.json")
	app.cfg.PluginSettings = map[string]map[string]any{}

	backend := &blockingLSPBackend{
		LocalBackend: workspace.NewLocalBackend(),
		resolveHit:   make(chan struct{}, 4),
		resolveDone:  make(chan struct{}, 4),
	}
	app.ws = backend
	if err := app.open(rsPath); err != nil {
		t.Fatal(err)
	}

	rustManifest := plugin.Manifest{
		ID:          "lsp-rust",
		Name:        "Rust",
		Version:     "1.0.0",
		APIVersion:  1,
		Runtime:     "declarative",
		Permissions: []string{plugin.LSPServer},
		LanguageServers: []plugin.LanguageServerConfig{{
			ID:         "rust",
			Command:    "rust-analyzer",
			Extensions: []string{".rs"},
			LanguageID: "rust",
		}},
	}
	app.pluginStatuses = []plugin.Status{{
		Entry: plugin.Entry{Manifest: rustManifest},
		State: plugin.Ready,
	}}
	app.syncPluginLanguageServers()

	rsKey := pluginLSPServerKey("lsp-rust", "rust")
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.clients[rsKey] != nil && app.docHasLSPClient(app.view().Doc, app.clients[rsKey])
	})

	doc := app.view().Doc
	haEnd := doc.Buffer.LineStart(1) + len("    Ha")

	// Case A: User presses Left arrow while deferred completionItem/resolve is in flight.
	// The primary edit ("HashMap") commits synchronously; deferred import must NOT pull the moved caret back.
	gateA := make(chan struct{})
	backend.mu.Lock()
	backend.resolveGate = gateA
	backend.mu.Unlock()

	app.view().Set(haEnd, false)
	app.requestCompletion(true)
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.completion != nil && app.completion.FromLSP && len(app.completion.Items) == 1
	})
	app.acceptCompletion()
	if got := doc.Buffer.Line(1); got != "    HashMap" {
		t.Fatalf("expected primary edit to commit synchronously, got line 1 = %q", got)
	}
	afterPrimary := doc.Buffer.LineStart(1) + len("    HashMap")
	select {
	case <-backend.resolveHit:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for completionItem/resolve #1")
	}

	// User presses Left arrow -> cursor moves from HashMap| to HashMa|p.
	app.key(tcell.NewEventKey(tcell.KeyLeft, "", 0))
	movedPos := app.view().Head()
	if movedPos != afterPrimary-1 {
		t.Fatalf("expected cursor at %d after Left key, got %d", afterPrimary-1, movedPos)
	}
	close(gateA)
	select {
	case <-backend.resolveDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for resolve #1 finish")
	}
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return strings.Contains(doc.Buffer.String(), "use std::collections::HashMap;\n")
	})
	importPrefix := "use std::collections::HashMap;\n"
	if app.view().Head() != movedPos+len(importPrefix) {
		t.Fatalf("deferred import pulled moved cursor from logical HashMa|p (%d) to %d", movedPos+len(importPrefix), app.view().Head())
	}

	// Case B: Cursor moved programmatically via view.Set(0) while deferred resolve is in flight.
	doc.Buffer = text.New(initialSrc)
	haEnd = doc.Buffer.LineStart(1) + len("    Ha")
	gateB := make(chan struct{})
	backend.mu.Lock()
	backend.resolveGate = gateB
	backend.mu.Unlock()

	app.view().Set(haEnd, false)
	app.requestCompletion(true)
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.completion != nil && app.completion.FromLSP && len(app.completion.Items) == 1
	})
	app.acceptCompletion()
	select {
	case <-backend.resolveHit:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for completionItem/resolve #2")
	}
	app.view().Set(0, false)
	close(gateB)
	select {
	case <-backend.resolveDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for resolve #2 finish")
	}
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return strings.Contains(doc.Buffer.String(), importPrefix)
	})
	if app.view().Head() != 0 {
		t.Fatalf("deferred import pulled programmatically moved cursor from 0 to %d", app.view().Head())
	}

	// Case C: Undoing the accepted primary edit cancels the in-flight deferred import.
	doc.Buffer = text.New(initialSrc)
	haEnd = doc.Buffer.LineStart(1) + len("    Ha")
	gateC := make(chan struct{})
	backend.mu.Lock()
	backend.resolveGate = gateC
	backend.mu.Unlock()

	app.view().Set(haEnd, false)
	app.requestCompletion(true)
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.completion != nil && app.completion.FromLSP && len(app.completion.Items) == 1
	})
	app.acceptCompletion()
	select {
	case <-backend.resolveHit:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for completionItem/resolve #3")
	}
	app.cancelCompletionAcceptForDoc(doc)
	if !app.view().Undo(false) {
		t.Fatal("expected Undo to revert primary completion edit")
	}
	app.changed(doc)
	close(gateC)
	select {
	case <-backend.resolveDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for resolve #3 finish")
	}
	time.Sleep(30 * time.Millisecond)
	for {
		select {
		case fn := <-app.updates:
			fn()
		default:
			goto afterC
		}
	}
afterC:
	if doc.Buffer.String() != initialSrc {
		t.Fatalf("canceled deferred import unexpectedly mutated undone buffer:\n%s", doc.Buffer.String())
	}
}

type mockRemoteLookPathBackend struct {
	*mockLSPBackend
	host        string
	lookPaths   map[string]string
	lookErr     error
	lookGate    chan struct{}
	lookEntered chan struct{}
	lastProbed  string
	probeMu     sync.Mutex
}

func (m *mockRemoteLookPathBackend) Target() workspace.Target {
	return workspace.Target{
		IsRemote: true,
		User:     "dev",
		Host:     m.host,
		OS:       "linux",
		Arch:     "amd64",
	}
}

func (m *mockRemoteLookPathBackend) ResolveTool(_ context.Context, _ toolpath.ResolveRequest) (toolpath.Resolution, error) {
	return toolpath.Resolution{}, workspace.ErrUnsupported
}

func (m *mockRemoteLookPathBackend) LookPath(_ context.Context, cmd string) (string, error) {
	m.probeMu.Lock()
	m.lastProbed = cmd
	gate := m.lookGate
	entered := m.lookEntered
	m.probeMu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		<-gate
	}
	if m.lookErr != nil {
		return "", m.lookErr
	}
	if found, ok := m.lookPaths[cmd]; ok {
		return found, nil
	}
	return "", errors.New("executable file not found in $PATH")
}

func TestRemoteSSHHostPluginSettingsIsolationLookPathAndLocalInstall(t *testing.T) {
	app, _ := testApp(t)
	cfgDir := t.TempDir()
	app.cfg.FilePath = filepath.Join(cfgDir, "config.json")
	app.cfg.PluginSettings = map[string]map[string]any{}
	app.plugins.Close()
	app.plugins = plugin.NewManager(app.ctx, app.pluginDirectory())

	manifest := plugin.Manifest{
		ID:          "lsp-rust",
		Name:        "Rust",
		Version:     "1.0.0",
		APIVersion:  1,
		Runtime:     "declarative",
		Permissions: []string{plugin.LSPServer},
		LanguageServers: []plugin.LanguageServerConfig{{
			ID:             "rust",
			Command:        "rust-analyzer",
			CommandSetting: "command",
			Extensions:     []string{".rs"},
			LanguageID:     "rust",
		}},
		Settings: []plugin.Setting{
			{ID: "command", Title: "Command", Type: "string", Default: "rust-analyzer"},
		},
	}
	entry := plugin.Entry{Directory: cfgDir, Manifest: manifest}
	app.pluginStatuses = []plugin.Status{{Entry: entry, State: plugin.Ready}}

	// Save global default locally.
	if err := app.savePluginSetting(manifest, "command", "/usr/bin/global-ra"); err != nil {
		t.Fatal(err)
	}
	if got := app.effectivePluginSettings("lsp-rust")["command"]; got != "/usr/bin/global-ra" {
		t.Fatalf("local effective command = %v, want /usr/bin/global-ra", got)
	}

	// Switch to SSH host-a and save host-scoped override.
	wsA := &mockRemoteLookPathBackend{
		mockLSPBackend: &mockLSPBackend{LocalBackend: workspace.NewLocalBackend(), remote: true},
		host:           "box-a",
		lookPaths:      map[string]string{"/opt/box-a/rust-analyzer": "/opt/box-a/rust-analyzer"},
	}
	app.localRoot = app.root
	app.root = "/srv/remote-project"
	app.ws = wsA
	app.bumpWorkspaceGeneration()

	// Configure modal on SSH defaults to SSH host scope with scope switcher.
	app.configurePlugin(manifest)
	if app.modal == nil || !strings.Contains(app.modal.Items[0].Label, "Scope: SSH box-a") {
		t.Fatalf("expected SSH scope switcher as first configure item, got %+v", app.modal)
	}
	if err := app.savePluginSetting(manifest, "command", "/opt/box-a/rust-analyzer"); err != nil {
		t.Fatal(err)
	}
	if got := app.effectivePluginSettings("lsp-rust")["command"]; got != "/opt/box-a/rust-analyzer" {
		t.Fatalf("box-a effective command = %v, want /opt/box-a/rust-analyzer", got)
	}
	if got := app.cfg.PluginSettings["lsp-rust"]["command"]; got != "/usr/bin/global-ra" {
		t.Fatalf("global command was clobbered by host override: %v", got)
	}

	// Switch to SSH host-b: must inherit global default, not host-a override.
	wsB := &mockRemoteLookPathBackend{
		mockLSPBackend: &mockLSPBackend{LocalBackend: workspace.NewLocalBackend(), remote: true},
		host:           "box-b",
		lookErr:        workspace.ErrUnsupported,
	}
	app.ws = wsB
	app.bumpWorkspaceGeneration()
	if got := app.effectivePluginSettings("lsp-rust")["command"]; got != "/usr/bin/global-ra" {
		t.Fatalf("box-b inherited wrong command: %v", got)
	}

	// Switch back to host-a and test async Check Language Server remote LookPath.
	app.ws = wsA
	app.bumpWorkspaceGeneration()
	app.clientStderrs = map[string]string{pluginLSPServerKey("lsp-rust", "rust"): "remote rust-analyzer panic detail"}
	app.checkPluginLanguageServers(entry)
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.modal != nil && strings.Contains(strings.Join(app.modal.Body, "\n"), "Binary:  OK (/opt/box-a/rust-analyzer)")
	})
	bodyA := strings.Join(app.modal.Body, "\n")
	if !strings.Contains(bodyA, "remote rust-analyzer panic detail") {
		t.Fatalf("expected remote LSP stderr in Check Language Server dialog:\n%s", bodyA)
	}

	// Older remote server (ErrUnsupported) degrades cleanly without error.
	app.ws = wsB
	app.bumpWorkspaceGeneration()
	app.checkPluginLanguageServers(entry)
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.modal != nil && strings.Contains(strings.Join(app.modal.Body, "\n"), "Resolved on remote host PATH when opened")
	})

	// Reset host-a overrides and verify reload from disk.
	app.ws = wsA
	app.bumpWorkspaceGeneration()
	if err := app.resetPluginHostOverrides(manifest); err != nil {
		t.Fatal(err)
	}
	if got := app.effectivePluginSettings("lsp-rust")["command"]; got != "/usr/bin/global-ra" {
		t.Fatalf("expected global fallback after reset, got %v", got)
	}
	reloaded, err := config.Load(app.cfg.FilePath)
	if err != nil || len(reloaded.HostPluginSettings) != 0 {
		t.Fatalf("reloaded host settings = %+v err=%v", reloaded.HostPluginSettings, err)
	}

	// Install Plugin Folder while connected to Remote-SSH must resolve relative paths against localRoot.
	localPlugDir := filepath.Join(app.localRoot, "rel-plugin")
	if err := os.MkdirAll(localPlugDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localPlugDir, "plugin.json"), []byte(`{
		"id": "rel-plugin",
		"name": "Rel Plugin",
		"version": "1.0.0",
		"apiVersion": 1,
		"runtime": "declarative",
		"permissions": ["lsp.server"],
		"languageServers": [{"id": "s", "command": "gopls", "extensions": [".go"], "languageId": "go"}]
	}`), 0600); err != nil {
		t.Fatal(err)
	}
	app.installPlugin()
	if app.modal == nil || !strings.Contains(app.modal.Placeholder, "Local path") {
		t.Fatalf("expected local path placeholder on Remote-SSH, got %+v", app.modal)
	}
	app.modal.Input = "rel-plugin"
	app.modalAccept()
	waitUIUntil(t, app, 3*time.Second, func() bool {
		for _, s := range app.pluginStatuses {
			if s.Entry.Manifest.ID == "rel-plugin" {
				return true
			}
		}
		return false
	})
}

func TestRemoteLSPCheckScopePreservationAndReconnectInterruption(t *testing.T) {
	app, _ := testApp(t)
	cfgDir := t.TempDir()
	app.cfg.FilePath = filepath.Join(cfgDir, "config.json")
	app.cfg.PluginSettings = map[string]map[string]any{}

	manifest := plugin.Manifest{
		ID:          "lsp-rust",
		Name:        "Rust",
		Version:     "1.0.0",
		APIVersion:  1,
		Runtime:     "declarative",
		Permissions: []string{plugin.LSPServer},
		LanguageServers: []plugin.LanguageServerConfig{{
			ID:             "rust",
			Command:        "rust-analyzer",
			CommandSetting: "command",
			Extensions:     []string{".rs"},
			LanguageID:     "rust",
		}},
		Settings: []plugin.Setting{
			{ID: "command", Title: "Command", Type: "string", Default: "rust-analyzer"},
		},
	}
	entry := plugin.Entry{Directory: cfgDir, Manifest: manifest}
	app.pluginStatuses = []plugin.Status{{Entry: entry, State: plugin.Ready}}

	// Save global command locally, then SSH host override on box-a.
	if err := app.savePluginSetting(manifest, "command", "/usr/bin/global-ra"); err != nil {
		t.Fatal(err)
	}
	wsA := &mockRemoteLookPathBackend{
		mockLSPBackend: &mockLSPBackend{LocalBackend: workspace.NewLocalBackend(), remote: true},
		host:           "box-a",
		lookPaths: map[string]string{
			"/usr/bin/global-ra":       "/usr/bin/global-ra",
			"/opt/box-a/rust-analyzer": "/opt/box-a/rust-analyzer",
		},
	}
	app.ws = wsA
	app.bumpWorkspaceGeneration()
	if err := app.savePluginSetting(manifest, "command", "/opt/box-a/rust-analyzer"); err != nil {
		t.Fatal(err)
	}

	// Open Configure on SSH, switch to Global scope, then run Check Language Server…
	app.configurePlugin(manifest)
	app.modal.Selected = 0 // Scope switcher -> switches to Global
	app.modalAccept()
	if app.modal == nil || !strings.Contains(app.modal.Subtitle, "global") {
		t.Fatalf("expected Global scope in Configure modal, got %+v", app.modal)
	}
	checkIdx := -1
	for i, it := range app.modal.Items {
		if it.Label == "Check Language Server…" {
			checkIdx = i
			break
		}
	}
	if checkIdx < 0 {
		t.Fatal("missing Check Language Server… item")
	}
	app.modal.Selected = checkIdx
	app.modalAccept()

	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.modal != nil && strings.Contains(strings.Join(app.modal.Body, "\n"), "Binary:  OK (/usr/bin/global-ra)")
	})
	body := strings.Join(app.modal.Body, "\n")
	if !strings.Contains(body, "Scope:  Global defaults") || strings.Contains(body, "/opt/box-a/rust-analyzer") {
		t.Fatalf("Global scope LSP check leaked SSH override:\n%s", body)
	}
	// Back to Configure must preserve Global scope.
	backIdx := -1
	for i, it := range app.modal.Items {
		if it.Label == "Back to Configure" {
			backIdx = i
			break
		}
	}
	if backIdx < 0 {
		t.Fatal("missing Back to Configure item on Check modal")
	}
	app.modal.Selected = backIdx
	app.modalAccept()
	if app.modal == nil || !strings.Contains(app.modal.Subtitle, "global") {
		t.Fatalf("Back to Configure lost Global scope: %+v", app.modal)
	}

	// Reconnect during an in-flight remote LookPath must transition from "Checking…" to retryable INTERRUPTED.
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	wsA.probeMu.Lock()
	wsA.lookGate = gate
	wsA.lookEntered = entered
	wsA.probeMu.Unlock()

	app.checkPluginLanguageServersWithScope(entry, true, true)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for remote LookPath to start")
	}
	app.bumpWorkspaceGeneration()
	close(gate)

	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.modal != nil && strings.Contains(strings.Join(app.modal.Body, "\n"), "INTERRUPTED")
	})
	if strings.Contains(strings.Join(app.modal.Body, "\n"), "Checking on remote host") {
		t.Fatalf("interrupted LSP check stayed stuck on Checking:\n%s", strings.Join(app.modal.Body, "\n"))
	}
	if len(app.modal.Items) < 2 || app.modal.Items[0].Label != "Check Again" || app.modal.Items[1].Label != "Back to Configure" {
		t.Fatalf("expected Check Again and Back to Configure items after interrupt, got %+v", app.modal.Items)
	}
}

func TestRemoteLSPCheckDiscardsStaleResultOnConfigHotReload(t *testing.T) {
	app, _ := testApp(t)
	cfgDir := t.TempDir()
	app.cfg.FilePath = filepath.Join(cfgDir, "config.json")
	app.cfg.PluginSettings = map[string]map[string]any{}

	manifest := plugin.Manifest{
		ID:          "lsp-rust",
		Name:        "Rust",
		Version:     "1.0.0",
		APIVersion:  1,
		Runtime:     "declarative",
		Permissions: []string{plugin.LSPServer},
		LanguageServers: []plugin.LanguageServerConfig{{
			ID:             "rust",
			Command:        "rust-analyzer",
			CommandSetting: "command",
			Extensions:     []string{".rs"},
			LanguageID:     "rust",
		}},
		Settings: []plugin.Setting{
			{ID: "command", Title: "Command", Type: "string", Default: "rust-analyzer"},
		},
	}
	entry := plugin.Entry{Directory: cfgDir, Manifest: manifest}
	app.pluginStatuses = []plugin.Status{{Entry: entry, State: plugin.Ready}}
	if err := app.savePluginSetting(manifest, "command", "/usr/bin/global-ra"); err != nil {
		t.Fatal(err)
	}

	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	wsA := &mockRemoteLookPathBackend{
		mockLSPBackend: &mockLSPBackend{LocalBackend: workspace.NewLocalBackend(), remote: true},
		host:           "box-a",
		lookPaths: map[string]string{
			"/usr/bin/global-ra":   "/usr/bin/global-ra",
			"/usr/bin/reloaded-ra": "/usr/bin/reloaded-ra",
		},
		lookGate:    gate,
		lookEntered: entered,
	}
	app.ws = wsA
	app.bumpWorkspaceGeneration()

	// Start remote check with global scope while LookPath is blocked on gate.
	app.checkPluginLanguageServersWithScope(entry, true, false)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for remote LookPath to start")
	}

	// Hot-reload config changing the global command while the probe is in flight.
	nextCfg := app.cfg
	nextCfg.PluginSettings = map[string]map[string]any{
		"lsp-rust": {"command": "/usr/bin/reloaded-ra"},
	}
	if !app.applyReloadedConfig(nextCfg, false, false) {
		t.Fatal("expected applyReloadedConfig to detect plugin settings change")
	}
	close(gate)

	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.modal != nil && !strings.Contains(strings.Join(app.modal.Body, "\n"), "Checking on remote host")
	})
	body := strings.Join(app.modal.Body, "\n")
	if !strings.Contains(body, "Command: /usr/bin/reloaded-ra") || !strings.Contains(body, "OUTDATED") {
		t.Fatalf("expected outdated check modal with reloaded command, got:\n%s", body)
	}
	if strings.Contains(body, "OK (/usr/bin/global-ra)") {
		t.Fatalf("stale LookPath result leaked alongside reloaded command:\n%s", body)
	}
	if len(app.modal.Items) == 0 || app.modal.Items[0].Label != "Check Again" {
		t.Fatalf("expected Check Again button on outdated check modal, got %+v", app.modal.Items)
	}

	// Choosing Check Again probes the newly reloaded command and reports OK.
	wsA.probeMu.Lock()
	wsA.lookGate = nil
	wsA.lookEntered = nil
	wsA.probeMu.Unlock()
	app.modal.Selected = 0
	app.modalAccept()
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return app.modal != nil && strings.Contains(strings.Join(app.modal.Body, "\n"), "Binary:  OK (/usr/bin/reloaded-ra)")
	})
}
