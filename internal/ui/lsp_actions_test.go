package ui

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
)

type testStdio struct {
	io.Reader
	io.Writer
}

func (testStdio) Close() error { return nil }

type mockLSPActionsServer struct{}

func (mockLSPActionsServer) Handle(ctx context.Context, c *jsonrpc2.Conn, r *jsonrpc2.Request) {
	var result any
	switch r.Method {
	case "initialize":
		result = map[string]any{"capabilities": map[string]any{
			"positionEncoding":       "utf-16",
			"textDocumentSync":       2,
			"codeActionProvider":     map[string]any{"resolveProvider": true},
			"documentSymbolProvider": true,
		}}
	case "textDocument/codeAction":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		_ = json.Unmarshal(*r.Params, &p)
		result = []any{
			map[string]any{
				"title": "Resolve rename foo to bar",
				"kind":  "refactor",
				"data":  map[string]string{"uri": p.TextDocument.URI},
			},
			map[string]any{
				"title":       "Fix typo",
				"kind":        "quickfix",
				"isPreferred": true,
				"edit": map[string]any{
					"changes": map[string]any{
						p.TextDocument.URI: []map[string]any{{
							"range":   map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 3}},
							"newText": "fmt",
						}},
					},
				},
			},
		}
	case "codeAction/resolve":
		var act lsp.CodeAction
		_ = json.Unmarshal(*r.Params, &act)
		var data struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(act.Data, &data)
		act.Edit = &lsp.WorkspaceEdit{
			Changes: map[string][]lsp.TextEdit{
				data.URI: {{
					Range:   lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 8}},
					NewText: "bar",
				}},
			},
		}
		result = act
	case "textDocument/documentSymbol":
		result = []lsp.DocumentSymbol{{
			Name:           "App",
			Kind:           23,
			Range:          lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 2, Character: 1}},
			SelectionRange: lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 3}},
			Children: []lsp.DocumentSymbol{{
				Name:           "Run",
				Kind:           6,
				Range:          lsp.Range{Start: lsp.Position{Line: 2, Character: 0}, End: lsp.Position{Line: 2, Character: 10}},
				SelectionRange: lsp.Range{Start: lsp.Position{Line: 2, Character: 5}, End: lsp.Position{Line: 2, Character: 8}},
			}},
		}}
	case "shutdown":
	case "exit":
		os.Exit(0)
	}
	if !r.Notif {
		_ = c.Reply(ctx, r.ID, result)
	}
}

func TestUILSPActionsHelper(t *testing.T) {
	if os.Getenv("SUNBOOK_UI_LSP_HELPER") != "1" {
		return
	}
	ctx := context.Background()
	c := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(testStdio{os.Stdin, os.Stdout}, jsonrpc2.VSCodeObjectCodec{}), mockLSPActionsServer{})
	<-c.DisconnectNotify()
	os.Exit(0)
}

func TestLSPCodeActionsAndDocumentSymbolsUI(t *testing.T) {
	t.Setenv("SUNBOOK_UI_LSP_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "sample.go")
	insertSource(a, "fnt\nfunc foo()\nfunc Run()\n")

	client, err := lsp.Start(a.ctx, a.root, config.Server{Command: exe, Args: []string{"-test.run=TestUILSPActionsHelper"}}, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	a.bindTestLSP(d, "test", client)

	// 1. Code Actions: preferred item must be sorted first and apply cleanly with one-step undo.
	a.codeActions()
	waitUpdates(t, a, func() bool { return a.modal != nil && a.modal.Title == "Code Actions" })
	if len(a.modal.Visible) != 2 || a.modal.Visible[0].Label != "Fix typo" {
		t.Fatalf("unexpected code action order: %+v", a.modal.Visible)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if got := d.Buffer.Line(0); got != "fmt" {
		t.Fatalf("line 0 after quickfix = %q, want %q", got, "fmt")
	}
	if !a.view().Undo(false) || d.Buffer.Line(0) != "fnt" {
		t.Fatalf("quickfix was not single-step undoable: %q", d.Buffer.Line(0))
	}

	// 2. Lazy codeAction/resolve flow.
	a.codeActions()
	waitUpdates(t, a, func() bool { return a.modal != nil && a.modal.Title == "Code Actions" })
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	waitUpdates(t, a, func() bool { return d.Buffer.Line(1) == "func bar()" })

	// 3. Document Symbols: filter and jump to child method selectionRange.
	a.documentSymbols()
	waitUpdates(t, a, func() bool { return a.modal != nil && a.modal.Title == "Go to Symbol" })
	a.paste("Run")
	if len(a.modal.Visible) != 1 || a.modal.Visible[0].Label != "App.Run" {
		t.Fatalf("unexpected filtered symbols: %+v", a.modal.Visible)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	row, col := d.Buffer.Position(a.view().Head())
	if row != 2 || col != 5 {
		t.Fatalf("symbol jump position = (%d,%d), want (2,5)", row, col)
	}
}
