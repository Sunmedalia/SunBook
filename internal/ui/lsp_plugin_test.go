package ui

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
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
		return app.clients[rsKey] != nil && app.opened[app.view().Doc] == app.clients[rsKey]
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
		return mockWS.startCount() == 2 && app.clients[rsKey] != nil && app.opened[doc] == app.clients[rsKey]
	})
	if len(mockWS.lastStarted().Args) != 2 || mockWS.lastStarted().Args[0] != "--log-file" {
		t.Fatalf("expected updated args on hot restart, got %#v", mockWS.lastStarted().Args)
	}

	// Disabling the plugin shuts down the LSP client and detaches the document.
	app.pluginStatuses[0].State = plugin.Disabled
	app.syncPluginLanguageServers()
	if app.clients[rsKey] != nil || app.opened[doc] != nil {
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
