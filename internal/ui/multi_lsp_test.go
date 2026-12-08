package ui

import (
	"context"
	"encoding/json"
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
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

func (a *App) bindTestLSP(d *editor.Document, serverKey string, c *lsp.Client) {
	if serverKey == "" {
		serverKey = "test"
	}
	a.bindDocLSP(d, resolvedLanguage{ServerKey: serverKey}, c)
}

type fakeMultiLSPServer struct {
	name    string
	caps    map[string]any
	handler func(method string, params json.RawMessage) (any, error)

	mu            sync.Mutex
	methods       []string
	codeActDiags  [][]lsp.Diagnostic
	resolveCount  int
	compResolves  int
	renameCount   int
	formatCount   int
	conn          *jsonrpc2.Conn
	onDiagnostics func(lsp.Diagnostics)
}

func (s *fakeMultiLSPServer) recordMethod(m string) {
	s.mu.Lock()
	s.methods = append(s.methods, m)
	s.mu.Unlock()
}

func (s *fakeMultiLSPServer) hasMethod(m string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, got := range s.methods {
		if got == m {
			return true
		}
	}
	return false
}

func (s *fakeMultiLSPServer) methodCount(m string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, got := range s.methods {
		if got == m {
			n++
		}
	}
	return n
}

func (s *fakeMultiLSPServer) publishDiagnostics(uri string, version *int, diags []lsp.Diagnostic) {
	s.mu.Lock()
	cb := s.onDiagnostics
	s.mu.Unlock()
	if cb != nil {
		cb(lsp.Diagnostics{URI: uri, Version: version, Diagnostics: diags})
	}
}

type multiLSPBackend struct {
	*workspace.LocalBackend
	servers map[string]*fakeMultiLSPServer // keyed by server.Command
}

func (b *multiLSPBackend) StartLSPWithOptions(ctx context.Context, root string, server config.Server, _ workspace.ToolExecOptions, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	return b.StartLSP(ctx, root, server, onDiagnostics, onMessage)
}

func (b *multiLSPBackend) StartLSP(ctx context.Context, root string, server config.Server, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	fs, ok := b.servers[server.Command]
	if !ok {
		return nil, os.ErrNotExist
	}
	fs.mu.Lock()
	fs.onDiagnostics = onDiagnostics
	fs.mu.Unlock()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	srvConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(testStdio{c2sR, s2cW}, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		fs.recordMethod(req.Method)
		var raw json.RawMessage
		if req.Params != nil {
			raw = *req.Params
		}
		switch req.Method {
		case "initialize":
			caps := map[string]any{
				"positionEncoding": "utf-16",
				"textDocumentSync": 2,
			}
			for k, v := range fs.caps {
				caps[k] = v
			}
			return map[string]any{"capabilities": caps}, nil
		case "shutdown":
			return nil, nil
		}
		if fs.handler != nil {
			return fs.handler(req.Method, raw)
		}
		return nil, nil
	}))
	fs.mu.Lock()
	fs.conn = srvConn
	fs.mu.Unlock()
	closeExtra := func() {
		_ = srvConn.Close()
		_ = c2sR.Close()
		_ = c2sW.Close()
		_ = s2cR.Close()
		_ = s2cW.Close()
	}
	return lsp.StartStream(ctx, root, server, testStdio{s2cR, c2sW}, nil, closeExtra, onDiagnostics, onMessage)
}

func TestMultiLSPLifecycleDiagnosticsAndRouting(t *testing.T) {
	app, _ := testApp(t)
	pyPath := filepath.Join(app.root, "demo.py")
	initial := "import os\n\nx = 1\ny = 2\nz = 3\n"
	if err := os.WriteFile(pyPath, []byte(initial), 0644); err != nil {
		t.Fatal(err)
	}
	uri := lsp.URI(pyPath)

	var srvPyright, srvRuff *fakeMultiLSPServer

	srvPyright = &fakeMultiLSPServer{
		name: "pyright",
		caps: map[string]any{
			"hoverProvider":              true,
			"definitionProvider":         true,
			"renameProvider":             true,
			"documentFormattingProvider": true, // will be disabled via DisabledCapabilities
			"codeActionProvider":         map[string]any{"resolveProvider": true},
			"completionProvider": map[string]any{
				"resolveProvider":   true,
				"triggerCharacters": []string{"."},
			},
		},
		handler: func(method string, params json.RawMessage) (any, error) {
			switch method {
			case "textDocument/hover":
				return map[string]any{"contents": map[string]any{"kind": "markdown", "value": "**Pyright**: `x: int`"}}, nil
			case "textDocument/definition":
				return []map[string]any{
					{"uri": uri, "range": map[string]any{"start": map[string]int{"line": 2, "character": 0}, "end": map[string]int{"line": 2, "character": 1}}},
				}, nil
			case "textDocument/rename":
				srvPyright.mu.Lock()
				srvPyright.renameCount++
				srvPyright.mu.Unlock()
				return map[string]any{"changes": map[string]any{
					uri: []map[string]any{{
						"range":   map[string]any{"start": map[string]int{"line": 2, "character": 0}, "end": map[string]int{"line": 2, "character": 1}},
						"newText": "renamed_x",
					}},
				}}, nil
			case "textDocument/formatting":
				srvPyright.mu.Lock()
				srvPyright.formatCount++
				srvPyright.mu.Unlock()
				return nil, nil
			case "textDocument/codeAction":
				var p struct {
					Context struct {
						Diagnostics []lsp.Diagnostic `json:"diagnostics"`
					} `json:"context"`
				}
				_ = json.Unmarshal(params, &p)
				srvPyright.mu.Lock()
				srvPyright.codeActDiags = append(srvPyright.codeActDiags, p.Context.Diagnostics)
				srvPyright.mu.Unlock()
				return []map[string]any{{
					"title": "Pyright action",
					"kind":  "quickfix",
					"data":  map[string]any{"owner": "pyright"},
				}}, nil
			case "codeAction/resolve":
				srvPyright.mu.Lock()
				srvPyright.resolveCount++
				srvPyright.mu.Unlock()
				return map[string]any{
					"title": "Pyright action",
					"edit": map[string]any{"changes": map[string]any{
						uri: []map[string]any{{
							"range":   map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 0}},
							"newText": "# pyright\n",
						}},
					}},
				}, nil
			case "textDocument/completion":
				return map[string]any{
					"isIncomplete": false,
					"items": []map[string]any{
						{"label": "shared_sym", "kind": 6, "detail": "from-pyright"},
						{"label": "pyright_only", "kind": 6},
					},
				}, nil
			case "completionItem/resolve":
				srvPyright.mu.Lock()
				srvPyright.compResolves++
				srvPyright.mu.Unlock()
				return map[string]any{"label": "pyright_only", "detail": "resolved-by-pyright"}, nil
			}
			return nil, nil
		},
	}

	srvRuff = &fakeMultiLSPServer{
		name: "ruff",
		caps: map[string]any{
			"hoverProvider":              true,
			"definitionProvider":         true,
			"renameProvider":             true,
			"documentFormattingProvider": true,
			"codeActionProvider":         map[string]any{"resolveProvider": true},
			"completionProvider": map[string]any{
				"resolveProvider":   true,
				"triggerCharacters": []string{":"},
			},
		},
		handler: func(method string, params json.RawMessage) (any, error) {
			switch method {
			case "textDocument/hover":
				return map[string]any{"contents": map[string]any{"kind": "markdown", "value": "**Ruff**: unused import `os`"}}, nil
			case "textDocument/definition":
				// Returns one duplicate location (line 2) + one unique location (line 3).
				return []map[string]any{
					{"uri": uri, "range": map[string]any{"start": map[string]int{"line": 2, "character": 0}, "end": map[string]int{"line": 2, "character": 1}}},
					{"uri": uri, "range": map[string]any{"start": map[string]int{"line": 3, "character": 0}, "end": map[string]int{"line": 3, "character": 1}}},
				}, nil
			case "textDocument/rename":
				srvRuff.mu.Lock()
				srvRuff.renameCount++
				srvRuff.mu.Unlock()
				return nil, nil
			case "textDocument/formatting":
				srvRuff.mu.Lock()
				srvRuff.formatCount++
				srvRuff.mu.Unlock()
				return []map[string]any{{
					"range":   map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 0}},
					"newText": "# formatted-by-ruff-lsp\n",
				}}, nil
			case "textDocument/codeAction":
				var p struct {
					Context struct {
						Diagnostics []lsp.Diagnostic `json:"diagnostics"`
					} `json:"context"`
				}
				_ = json.Unmarshal(params, &p)
				srvRuff.mu.Lock()
				srvRuff.codeActDiags = append(srvRuff.codeActDiags, p.Context.Diagnostics)
				srvRuff.mu.Unlock()
				return []map[string]any{{
					"title":       "Ruff fix unused import",
					"kind":        "quickfix",
					"isPreferred": true,
					"data":        map[string]any{"owner": "ruff"},
				}}, nil
			case "codeAction/resolve":
				srvRuff.mu.Lock()
				srvRuff.resolveCount++
				srvRuff.mu.Unlock()
				return map[string]any{
					"title": "Ruff fix unused import",
					"edit": map[string]any{"changes": map[string]any{
						uri: []map[string]any{{
							"range":   map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 1, "character": 0}},
							"newText": "",
						}},
					}},
				}, nil
			case "textDocument/completion":
				return map[string]any{
					"isIncomplete": true,
					"items": []map[string]any{
						{"label": "shared_sym", "kind": 6, "detail": "from-ruff-duplicate"},
						{"label": "ruff_rule", "kind": 6, "data": map[string]any{"from": "ruff"}},
					},
				}, nil
			case "completionItem/resolve":
				srvRuff.mu.Lock()
				srvRuff.compResolves++
				srvRuff.mu.Unlock()
				return map[string]any{
					"label":  "ruff_rule",
					"detail": "resolved-by-ruff",
					"additionalTextEdits": []map[string]any{{
						"range":   map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 0}},
						"newText": "# ruff-resolve-edit\n",
					}},
				}, nil
			}
			return nil, nil
		},
	}

	app.ws = &multiLSPBackend{
		LocalBackend: workspace.NewLocalBackend(),
		servers: map[string]*fakeMultiLSPServer{
			"fake-pyright": srvPyright,
			"fake-ruff":    srvRuff,
		},
	}
	app.cfg.Servers = map[string]config.Server{
		"python": {
			Command:              "fake-pyright",
			Priority:             20,
			DisabledCapabilities: []string{"documentFormattingProvider"},
		},
		"ruff": {
			Command:    "fake-ruff",
			Extensions: []string{".py"},
			LanguageID: "python",
			Priority:   10,
		},
	}
	// Configure Python formatting rule to prefer LSP so format() exercises Multi-LSP capability routing.
	app.cfg.FormatByLang = map[string]config.FormatRule{
		"python": {LSPFallback: "prefer"},
	}

	if err := app.open(pyPath); err != nil {
		t.Fatal(err)
	}
	doc := app.view().Doc

	// 1. Both servers launch and attach in priority order (python before ruff).
	waitUIUntil(t, app, 3*time.Second, func() bool {
		bs := app.docLSPBindings(doc)
		return len(bs) == 2 && bs[0].ServerKey == "python" && bs[1].ServerKey == "ruff"
	})
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return srvPyright.hasMethod("textDocument/didOpen") && srvRuff.hasMethod("textDocument/didOpen")
	})

	// 2. Partitioned diagnostics + MarkSet edit-shift preservation across independent server refreshes.
	v1 := doc.Buffer.Version
	srvPyright.publishDiagnostics(uri, &v1, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 2, Character: 0}, End: lsp.Position{Line: 2, Character: 1}},
		Severity: 1,
		Source:   "pyright",
		Message:  "type mismatch on x",
	}})
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return len(app.diagnostics[uri].Diagnostics) == 1
	})

	// Insert two lines at top -> both servers receive didChange, and pyright's MarkSet shifts line 2 -> line 4.
	app.apply([]text.Edit{{Start: 0, End: 0, Text: "# line0\n# line1\n"}})
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return srvPyright.hasMethod("textDocument/didChange") && srvRuff.hasMethod("textDocument/didChange")
	})

	// Now ruff publishes a diagnostic at line 2 ("import os") at buffer version v2.
	v2 := doc.Buffer.Version
	srvRuff.publishDiagnostics(uri, &v2, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 2, Character: 0}, End: lsp.Position{Line: 2, Character: 9}},
		Severity: 2,
		Source:   "ruff",
		Message:  "F401 unused import os",
	}})
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return len(app.diagnostics[uri].Diagnostics) == 2
	})
	cache := app.cachedDiagnostics(doc)
	var pyrightLine, ruffLine int = -1, -1
	for _, sp := range cache.spans {
		if sp.diag.Source == "pyright" {
			pyrightLine = sp.first
		}
		if sp.diag.Source == "ruff" {
			ruffLine = sp.first
		}
	}
	if pyrightLine != 4 || ruffLine != 2 {
		t.Fatalf("expected pyright shifted to line 4 and ruff at line 2, got pyright=%d ruff=%d", pyrightLine, ruffLine)
	}

	// 3. Fan-out codeAction sends each server ONLY its own overlapping diagnostics and routes resolve to originating server.
	// Select across lines 0..5 so both diagnostics overlap.
	app.view().Selections = []text.Selection{{Anchor: 0, Head: doc.Buffer.Len()}}
	app.codeActions()
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return app.modal != nil && app.modal.Title == "Code Actions"
	})
	srvPyright.mu.Lock()
	pDiags := srvPyright.codeActDiags
	srvPyright.mu.Unlock()
	srvRuff.mu.Lock()
	rDiags := srvRuff.codeActDiags
	srvRuff.mu.Unlock()
	if len(pDiags) != 1 || len(pDiags[0]) != 1 || pDiags[0][0].Source != "pyright" {
		t.Fatalf("pyright should receive only its own diagnostics, got %+v", pDiags)
	}
	if len(rDiags) != 1 || len(rDiags[0]) != 1 || rDiags[0][0].Source != "ruff" {
		t.Fatalf("ruff should receive only its own diagnostics, got %+v", rDiags)
	}
	// Preferred ruff action is sorted first and tagged with server name "ruff".
	if len(app.modal.Visible) != 2 || app.modal.Visible[0].Label != "Ruff fix unused import" || !strings.Contains(app.modal.Visible[0].Detail, "ruff") {
		t.Fatalf("unexpected multi-LSP code actions: %+v", app.modal.Visible)
	}
	// Accepting Ruff's action must resolve ONLY via srvRuff (not srvPyright).
	app.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	waitUIUntil(t, app, 2*time.Second, func() bool {
		srvRuff.mu.Lock()
		defer srvRuff.mu.Unlock()
		return srvRuff.resolveCount == 1
	})
	srvPyright.mu.Lock()
	if srvPyright.resolveCount != 0 {
		t.Fatalf("expected pyright codeAction/resolve count 0, got %d", srvPyright.resolveCount)
	}
	srvPyright.mu.Unlock()
	// Undo so buffer stays predictable for subsequent checks.
	app.view().Undo(false)
	app.view().Set(doc.Buffer.LineStart(4), false)

	// 4. Fan-out hover merges Markdown from both servers with horizontal rule.
	app.hover()
	waitUIUntil(t, app, 2*time.Second, func() bool { return app.hoverFloat != nil })
	if !strings.Contains(app.hoverFloat.Markdown, "**Pyright**") ||
		!strings.Contains(app.hoverFloat.Markdown, "\n\n---\n\n") ||
		!strings.Contains(app.hoverFloat.Markdown, "**Ruff**") {
		t.Fatalf("unexpected merged hover markdown:\n%s", app.hoverFloat.Markdown)
	}
	app.hoverFloat = nil

	// 5. Fan-out definition merges and deduplicates locations across servers (2 unique from 3 raw).
	app.definition(false)
	waitUIUntil(t, app, 2*time.Second, func() bool { return app.modal != nil && app.modal.Title == "Locations" })
	if len(app.modal.Items) != 2 {
		t.Fatalf("expected 2 deduplicated definition locations, got %d: %+v", len(app.modal.Items), app.modal.Items)
	}
	app.dismissModal()

	// 6. Fan-out completion: union trigger chars, OR isIncomplete, dedupe with priority winner, and resolve routing to ruff.
	trigs := allCompletionTriggerChars(app.completionLSPBindings(doc), doc.Path)
	if !matchesTriggerChar(trigs, ".") || !matchesTriggerChar(trigs, ":") {
		t.Fatalf("expected unioned trigger chars '.' and ':', got %v", trigs)
	}
	endPos := doc.Buffer.Len()
	app.apply([]text.Edit{{Start: endPos, End: endPos, Text: "ru"}})
	app.view().Set(doc.Buffer.Len(), false)
	app.requestCompletion(true)
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return app.completion != nil && app.completion.FromLSP
	})
	if !app.completion.Incomplete {
		t.Fatal("expected OR'd IsIncomplete == true across servers")
	}
	// Verify shared_sym deduplicated with pyright (higher priority) winning.
	sharedCount := 0
	for _, cand := range app.completion.AllItems {
		if cand.Item.Label == "shared_sym" {
			sharedCount++
			if cand.Item.Detail != "from-pyright" {
				t.Fatalf("expected pyright detail to win dedupe, got %q", cand.Item.Detail)
			}
		}
	}
	if sharedCount != 1 {
		t.Fatalf("expected shared_sym deduplicated to 1 item, got %d", sharedCount)
	}
	// Current prefix "ru" filters to "ruff_rule" -> accepting must invoke completionItem/resolve on srvRuff ONLY.
	if len(app.completion.Items) != 1 || app.completion.Items[0].Label != "ruff_rule" {
		t.Fatalf("expected ruff_rule filtered item, got %+v", app.completion.Items)
	}
	app.acceptCompletion()
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return strings.Contains(doc.Buffer.String(), "# ruff-resolve-edit\n")
	})
	srvRuff.mu.Lock()
	ruffCompRes := srvRuff.compResolves
	srvRuff.mu.Unlock()
	srvPyright.mu.Lock()
	pyCompRes := srvPyright.compResolves
	srvPyright.mu.Unlock()
	if ruffCompRes != 1 || pyCompRes != 0 {
		t.Fatalf("expected completionItem/resolve routed only to ruff (ruff=%d, pyright=%d)", ruffCompRes, pyCompRes)
	}

	// 7. Single-owner formatting respects DisabledCapabilities on pyright -> routes to ruff.
	app.format()
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return strings.Contains(doc.Buffer.String(), "# formatted-by-ruff-lsp\n")
	})
	srvPyright.mu.Lock()
	if srvPyright.formatCount != 0 {
		t.Fatalf("pyright had documentFormattingProvider disabled, formatCount=%d", srvPyright.formatCount)
	}
	srvPyright.mu.Unlock()
	srvRuff.mu.Lock()
	if srvRuff.formatCount != 1 {
		t.Fatalf("expected ruff formatCount=1, got %d", srvRuff.formatCount)
	}
	srvRuff.mu.Unlock()

	// 8. Single-owner rename routes ONLY to primary server (pyright).
	app.renameSymbol()
	if app.modal == nil {
		t.Fatal("expected rename prompt modal")
	}
	app.paste("renamed_x")
	app.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	waitUIUntil(t, app, 2*time.Second, func() bool {
		srvPyright.mu.Lock()
		defer srvPyright.mu.Unlock()
		return srvPyright.renameCount == 1
	})
	srvRuff.mu.Lock()
	if srvRuff.renameCount != 0 {
		t.Fatalf("expected single-owner rename to skip secondary server ruff, count=%d", srvRuff.renameCount)
	}
	srvRuff.mu.Unlock()
	app.dismissModal()

	// 9. Save broadcasts didSave to BOTH servers.
	app.save(doc, nil)
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return srvPyright.hasMethod("textDocument/didSave") && srvRuff.hasMethod("textDocument/didSave")
	})

	// 10. Empty diagnostics from ruff must NOT wipe pyright's diagnostics.
	vNow := doc.Buffer.Version
	srvPyright.publishDiagnostics(uri, &vNow, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 0}, End: lsp.Position{Line: 0, Character: 1}},
		Severity: 1,
		Source:   "pyright",
		Message:  "keep me",
	}})
	srvRuff.publishDiagnostics(uri, &vNow, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 1}, End: lsp.Position{Line: 1, Character: 1}},
		Severity: 2,
		Source:   "ruff",
		Message:  "clear me",
	}})
	waitUIUntil(t, app, 2*time.Second, func() bool { return len(app.diagnostics[uri].Diagnostics) == 2 })
	srvRuff.publishDiagnostics(uri, &vNow, nil)
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return len(app.diagnostics[uri].Diagnostics) == 1 && app.diagnostics[uri].Diagnostics[0].Source == "pyright"
	})

	// 11. Stopping pyright preserves ruff's diagnostics and binding.
	srvRuff.publishDiagnostics(uri, &vNow, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 1}, End: lsp.Position{Line: 1, Character: 1}},
		Severity: 2,
		Source:   "ruff",
		Message:  "survives pyright stop",
	}})
	waitUIUntil(t, app, 2*time.Second, func() bool { return len(app.diagnostics[uri].Diagnostics) == 2 })
	app.stopLanguageServer("python")
	if len(app.docLSPBindings(doc)) != 1 || app.docLSPBindings(doc)[0].ServerKey != "ruff" {
		t.Fatalf("expected ruff binding preserved after stopping python, got %+v", app.docLSPBindings(doc))
	}
	if len(app.diagnostics[uri].Diagnostics) != 1 || app.diagnostics[uri].Diagnostics[0].Source != "ruff" {
		t.Fatalf("expected ruff diagnostics preserved after stopping python, got %+v", app.diagnostics[uri].Diagnostics)
	}

	// 12. Status bar partial degradation vs full unavailable.
	app.serverErrors["python"] = "exited"
	if st := app.status(); !strings.Contains(st, "LSP partial (1/2)") {
		t.Fatalf("expected partial LSP status, got %q", st)
	}
	savedRuff := app.clients["ruff"]
	delete(app.clients, "ruff")
	app.serverErrors["ruff"] = "exited"
	if st := app.status(); !strings.Contains(st, "LSP unavailable") {
		t.Fatalf("expected unavailable LSP status when all errored, got %q", st)
	}
	app.clients["ruff"] = savedRuff
	delete(app.serverErrors, "python")
	delete(app.serverErrors, "ruff")

	// 13. Closing document broadcasts didClose to bound server.
	app.closeDocument(doc)
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return srvRuff.hasMethod("textDocument/didClose")
	})
}

func TestResolveLanguagesPriorityAndExclusive(t *testing.T) {
	app, _ := testApp(t)
	pyPath := filepath.Join(app.root, "app.py")
	app.cfg.Servers = map[string]config.Server{
		"python": {Command: "pyright-langserver", Priority: 10},
		"ruff":   {Command: "ruff", Extensions: []string{".py"}, LanguageID: "python", Priority: 20},
		"mypy":   {Command: "mypy-lsp", Extensions: []string{".py"}, LanguageID: "python", Priority: 5},
	}

	rls := app.resolveLanguages(pyPath)
	if len(rls) != 3 || rls[0].ServerKey != "ruff" || rls[1].ServerKey != "python" || rls[2].ServerKey != "mypy" {
		t.Fatalf("unexpected priority ordering: %+v", rls)
	}

	// Setting Exclusive on python stops lower-priority mypy while keeping higher-priority ruff.
	s := app.cfg.Servers["python"]
	s.Exclusive = true
	app.cfg.Servers["python"] = s
	rls = app.resolveLanguages(pyPath)
	if len(rls) != 2 || rls[0].ServerKey != "ruff" || rls[1].ServerKey != "python" {
		t.Fatalf("unexpected exclusive truncation: %+v", rls)
	}

	// Setting Exclusive on highest-priority ruff keeps only ruff.
	r := app.cfg.Servers["ruff"]
	r.Exclusive = true
	app.cfg.Servers["ruff"] = r
	rls = app.resolveLanguages(pyPath)
	if len(rls) != 1 || rls[0].ServerKey != "ruff" {
		t.Fatalf("expected only exclusive ruff, got %+v", rls)
	}
}

func TestMultiLSPFanOutGraceTimeoutDoesNotBlockFastServer(t *testing.T) {
	origFanOut := multiLSPFanOutGrace
	origComp := multiLSPCompletionGrace
	multiLSPFanOutGrace = 40 * time.Millisecond
	multiLSPCompletionGrace = 40 * time.Millisecond
	t.Cleanup(func() {
		multiLSPFanOutGrace = origFanOut
		multiLSPCompletionGrace = origComp
	})

	app, _ := testApp(t)
	pyPath := filepath.Join(app.root, "slow_peer.py")
	if err := os.WriteFile(pyPath, []byte("value = 1\nval\n"), 0644); err != nil {
		t.Fatal(err)
	}
	uri := lsp.URI(pyPath)

	blockGate := make(chan struct{})
	t.Cleanup(func() { close(blockGate) })

	fastSrv := &fakeMultiLSPServer{
		name: "fast",
		caps: map[string]any{
			"hoverProvider":      true,
			"definitionProvider": true,
			"completionProvider": map[string]any{"triggerCharacters": []string{"."}},
		},
		handler: func(method string, _ json.RawMessage) (any, error) {
			switch method {
			case "textDocument/hover":
				return map[string]any{"contents": map[string]any{"kind": "markdown", "value": "**Fast**: `value: int`"}}, nil
			case "textDocument/definition":
				return []map[string]any{{
					"uri":   uri,
					"range": map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 5}},
				}}, nil
			case "textDocument/completion":
				return map[string]any{
					"isIncomplete": false,
					"items":        []map[string]any{{"label": "value", "kind": 6}},
				}, nil
			}
			return nil, nil
		},
	}

	slowSrv := &fakeMultiLSPServer{
		name: "slow",
		caps: map[string]any{
			"hoverProvider":      true,
			"definitionProvider": true,
			"completionProvider": map[string]any{"triggerCharacters": []string{":"}},
		},
		handler: func(method string, _ json.RawMessage) (any, error) {
			switch method {
			case "textDocument/hover", "textDocument/definition", "textDocument/completion":
				<-blockGate
				return nil, nil
			}
			return nil, nil
		},
	}

	app.ws = &multiLSPBackend{
		LocalBackend: workspace.NewLocalBackend(),
		servers: map[string]*fakeMultiLSPServer{
			"fast-lsp": fastSrv,
			"slow-lsp": slowSrv,
		},
	}
	app.cfg.Servers = map[string]config.Server{
		"python": {Command: "fast-lsp", Priority: 20},
		"slow":   {Command: "slow-lsp", Extensions: []string{".py"}, LanguageID: "python", Priority: 10},
	}

	if err := app.open(pyPath); err != nil {
		t.Fatal(err)
	}
	doc := app.view().Doc
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return len(app.docLSPBindings(doc)) == 2
	})

	// 1. Hover returns fast server result well before the 8s RPC timeout.
	app.view().Set(doc.Buffer.LineStart(1)+3, false)
	start := time.Now()
	app.hover()
	waitUIUntil(t, app, 1*time.Second, func() bool { return app.hoverFloat != nil })
	if elapsed := time.Since(start); elapsed > 1*time.Second {
		t.Fatalf("hover took %v, expected grace fallback well under 1s", elapsed)
	}
	if !strings.Contains(app.hoverFloat.Markdown, "**Fast**") {
		t.Fatalf("unexpected hover markdown: %q", app.hoverFloat.Markdown)
	}
	app.hoverFloat = nil

	// 2. Completion returns fast server result and marks list Incomplete because slow server timed out.
	start = time.Now()
	app.requestCompletion(true)
	waitUIUntil(t, app, 1*time.Second, func() bool {
		return app.completion != nil && app.completion.FromLSP && len(app.completion.Items) == 1
	})
	if elapsed := time.Since(start); elapsed > 1*time.Second {
		t.Fatalf("completion took %v, expected grace fallback well under 1s", elapsed)
	}
	if !app.completion.Incomplete {
		t.Fatal("expected Incomplete=true when sibling completion server missed grace window")
	}
	app.dismissCompletion()

	// 3. Definition jumps immediately via fast server without hanging on slow server.
	start = time.Now()
	app.definition(false)
	waitUIUntil(t, app, 1*time.Second, func() bool {
		row, _ := doc.Buffer.Position(app.view().Head())
		return row == 0
	})
	if elapsed := time.Since(start); elapsed > 1*time.Second {
		t.Fatalf("definition took %v, expected grace fallback well under 1s", elapsed)
	}
}

func TestMultiLSPStopServerPreservesSurvivingServerCompletionAndReconcilesProblems(t *testing.T) {
	app, _ := testApp(t)
	pyPath := filepath.Join(app.root, "survive.py")
	if err := os.WriteFile(pyPath, []byte("x = 1\ny = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	uri := lsp.URI(pyPath)

	srvA := &fakeMultiLSPServer{
		name: "pyright",
		caps: map[string]any{"hoverProvider": true},
	}
	srvB := &fakeMultiLSPServer{
		name: "ruff",
		caps: map[string]any{
			"completionProvider": map[string]any{"resolveProvider": true},
		},
	}
	app.ws = &multiLSPBackend{
		LocalBackend: workspace.NewLocalBackend(),
		servers: map[string]*fakeMultiLSPServer{
			"srv-a": srvA,
			"srv-b": srvB,
		},
	}
	app.cfg.Servers = map[string]config.Server{
		"python": {Command: "srv-a", Priority: 20},
		"ruff":   {Command: "srv-b", Extensions: []string{".py"}, LanguageID: "python", Priority: 10},
	}
	if err := app.open(pyPath); err != nil {
		t.Fatal(err)
	}
	doc := app.view().Doc
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return len(app.docLSPBindings(doc)) == 2
	})
	clientB := app.clients["ruff"]

	// Publish diagnostics from both servers and set an out-of-range Problems copy selection for row 1.
	v := doc.Buffer.Version
	srvA.publishDiagnostics(uri, &v, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 0}, End: lsp.Position{Line: 0, Character: 1}},
		Severity: 1,
		Source:   "pyright",
		Message:  "err A",
	}})
	srvB.publishDiagnostics(uri, &v, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 1}, End: lsp.Position{Line: 1, Character: 1}},
		Severity: 2,
		Source:   "ruff",
		Message:  "warn B",
	}})
	waitUIUntil(t, app, 2*time.Second, func() bool { return len(app.diagnostics[uri].Diagnostics) == 2 })

	// Simulate an active completion popup & pending accept resolve owned strictly by surviving clientB.
	canceledB := false
	app.pendingAcceptResolves = []*pendingAcceptResolve{{
		Seq:    1,
		Doc:    doc,
		Buffer: doc.Buffer,
		Client: clientB,
		Cancel: func() { canceledB = true },
	}}
	app.completion = &completionState{
		Doc:     doc,
		FromLSP: true,
		AllItems: []completionCandidate{{
			Item:      lsp.Completion{Label: "ruff_item"},
			Source:    completionSrcLSP,
			ServerKey: "ruff",
			Client:    clientB,
		}},
		Items: []lsp.Completion{{Label: "ruff_item"}},
	}

	// Stopping python (srvA) must NOT cancel clientB's pending resolve or dismiss clientB's popup.
	app.stopLanguageServer("python")
	if canceledB || len(app.pendingAcceptResolves) != 1 {
		t.Fatalf("stopping unrelated server canceled surviving server's pending resolve: canceled=%v len=%d", canceledB, len(app.pendingAcceptResolves))
	}
	if app.completion == nil {
		t.Fatal("stopping unrelated server dismissed surviving server's completion popup")
	}
	if len(app.diagnostics[uri].Diagnostics) != 1 || app.diagnostics[uri].Diagnostics[0].Source != "ruff" {
		t.Fatalf("expected only ruff diagnostics remaining, got %+v", app.diagnostics[uri].Diagnostics)
	}

	// Stopping ruff (srvB) must cancel clientB's pending resolve and dismiss clientB's popup.
	app.stopLanguageServer("ruff")
	if !canceledB || len(app.pendingAcceptResolves) != 0 {
		t.Fatalf("stopping owning server did not cancel its pending resolve: canceled=%v len=%d", canceledB, len(app.pendingAcceptResolves))
	}
	if app.completion != nil {
		t.Fatal("stopping owning server did not dismiss its completion popup")
	}
}

func TestMultiLSPConfigReloadExclusiveSyncsOpenDocBindings(t *testing.T) {
	app, _ := testApp(t)
	pyPath := filepath.Join(app.root, "reload_exclusive.py")
	if err := os.WriteFile(pyPath, []byte("x = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	uri := app.lspURI(pyPath)

	srvPyright := &fakeMultiLSPServer{
		name: "pyright",
		caps: map[string]any{"hoverProvider": true},
	}
	srvRuff := &fakeMultiLSPServer{
		name: "ruff",
		caps: map[string]any{"hoverProvider": true},
	}
	app.ws = &multiLSPBackend{
		LocalBackend: workspace.NewLocalBackend(),
		servers: map[string]*fakeMultiLSPServer{
			"srv-pyright": srvPyright,
			"srv-ruff":    srvRuff,
		},
	}
	app.cfg.Servers = map[string]config.Server{
		"python": {Command: "srv-pyright", Priority: 20, Exclusive: false},
		"ruff":   {Command: "srv-ruff", Extensions: []string{".py"}, LanguageID: "python", Priority: 10},
	}

	if err := app.open(pyPath); err != nil {
		t.Fatal(err)
	}
	doc := app.view().Doc
	waitUIUntil(t, app, 3*time.Second, func() bool {
		return len(app.docLSPBindings(doc)) == 2 &&
			srvPyright.methodCount("textDocument/didOpen") == 1 &&
			srvRuff.methodCount("textDocument/didOpen") == 1
	})

	// Publish diagnostics from both servers.
	v := doc.Buffer.Version
	srvPyright.publishDiagnostics(uri, &v, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 0}, End: lsp.Position{Line: 0, Character: 1}},
		Severity: 1,
		Source:   "pyright",
		Message:  "pyright err",
	}})
	srvRuff.publishDiagnostics(uri, &v, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 2}, End: lsp.Position{Line: 0, Character: 3}},
		Severity: 2,
		Source:   "ruff",
		Message:  "ruff warn",
	}})
	waitUIUntil(t, app, 2*time.Second, func() bool { return len(app.diagnostics[uri].Diagnostics) == 2 })

	// 1. Hot-reload: ONLY python changes to Exclusive=true (ruff config untouched).
	// Ruff must be unbound from doc, sent didClose, have its diagnostics cleared,
	// and receive no subsequent didChange notifications.
	nextExclusive := app.cfg
	nextExclusive.Servers = map[string]config.Server{
		"python": {Command: "srv-pyright", Priority: 20, Exclusive: true},
		"ruff":   {Command: "srv-ruff", Extensions: []string{".py"}, LanguageID: "python", Priority: 10},
	}
	if !app.applyReloadedConfig(nextExclusive, false, false) {
		t.Fatal("expected applyReloadedConfig to detect Exclusive=true change")
	}
	waitUIUntil(t, app, 3*time.Second, func() bool {
		bindings := app.docLSPBindings(doc)
		return len(bindings) == 1 && bindings[0].ServerKey == "python" &&
			srvRuff.methodCount("textDocument/didClose") == 1
	})
	if len(app.diagnostics[uri].Diagnostics) != 0 {
		t.Fatalf("expected ruff diagnostics cleared after exclusive reload, got %+v", app.diagnostics[uri].Diagnostics)
	}
	// Late diagnostic published by still-alive unbound ruff client must be ignored.
	v = doc.Buffer.Version
	srvRuff.publishDiagnostics(uri, &v, []lsp.Diagnostic{{
		Range:    lsp.Range{Start: lsp.Position{Line: 0}, End: lsp.Position{Line: 0, Character: 1}},
		Severity: 2,
		Source:   "ruff",
		Message:  "stale ruff warn",
	}})
	drainUpdates(app, 50*time.Millisecond, func() bool { return false })
	if len(app.diagnostics[uri].Diagnostics) != 0 {
		t.Fatalf("expected late diagnostic from unbound ruff server to be ignored, got %+v", app.diagnostics[uri].Diagnostics)
	}

	ruffChangesBefore := srvRuff.methodCount("textDocument/didChange")
	pyrightChangesBefore := srvPyright.methodCount("textDocument/didChange")
	app.apply([]text.Edit{{Start: 0, End: 0, Text: "# edit1\n"}})
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return srvPyright.methodCount("textDocument/didChange") > pyrightChangesBefore
	})
	if srvRuff.methodCount("textDocument/didChange") != ruffChangesBefore {
		t.Fatalf("excluded ruff server received didChange: before=%d after=%d", ruffChangesBefore, srvRuff.methodCount("textDocument/didChange"))
	}

	// 2. Reverse hot-reload: ONLY python changes back to Exclusive=false (ruff still untouched).
	// Untouched ruff must automatically rebind to doc, receive didOpen, and receive subsequent didChange.
	nextShared := app.cfg
	nextShared.Servers = map[string]config.Server{
		"python": {Command: "srv-pyright", Priority: 20, Exclusive: false},
		"ruff":   {Command: "srv-ruff", Extensions: []string{".py"}, LanguageID: "python", Priority: 10},
	}
	if !app.applyReloadedConfig(nextShared, false, false) {
		t.Fatal("expected applyReloadedConfig to detect Exclusive=false change")
	}
	waitUIUntil(t, app, 3*time.Second, func() bool {
		bindings := app.docLSPBindings(doc)
		return len(bindings) == 2 &&
			bindings[0].ServerKey == "python" &&
			bindings[1].ServerKey == "ruff" &&
			srvRuff.methodCount("textDocument/didOpen") == 2
	})

	ruffChangesBefore = srvRuff.methodCount("textDocument/didChange")
	app.apply([]text.Edit{{Start: 0, End: 0, Text: "# edit2\n"}})
	waitUIUntil(t, app, 2*time.Second, func() bool {
		return srvRuff.methodCount("textDocument/didChange") > ruffChangesBefore
	})
}
