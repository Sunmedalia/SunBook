package lsp

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
)

func TestParseHoverFormats(t *testing.T) {
	if h, err := ParseHover(json.RawMessage("null")); err != nil || h.Markdown != "" {
		t.Fatalf("null hover = %+v, err=%v", h, err)
	}

	// MarkupContent with range.
	raw := json.RawMessage(`{
		"contents": {"kind": "markdown", "value": "## Foo\n\n` + "```go\\nfunc Foo() int\\n```" + `"},
		"range": {"start": {"line": 2, "character": 4}, "end": {"line": 2, "character": 7}}
	}`)
	h, err := ParseHover(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.Markdown, "## Foo") || !strings.Contains(h.Markdown, "func Foo() int") {
		t.Fatalf("unexpected markup hover: %q", h.Markdown)
	}
	if h.Range == nil || h.Range.Start != (Position{2, 4}) || h.Range.End != (Position{2, 7}) {
		t.Fatalf("unexpected hover range: %+v", h.Range)
	}

	// MarkedString array (object with language + plain string).
	marked := json.RawMessage(`{
		"contents": [
			{"language": "go", "value": "var x int"},
			"Tracks the current count."
		]
	}`)
	h2, err := ParseHover(marked)
	if err != nil {
		t.Fatal(err)
	}
	want := "```go\nvar x int\n```\n\nTracks the current count."
	if h2.Markdown != want {
		t.Fatalf("marked hover = %q, want %q", h2.Markdown, want)
	}

	// Plain string content.
	plain := json.RawMessage(`{"contents": "simple doc"}`)
	h3, err := ParseHover(plain)
	if err != nil || h3.Markdown != "simple doc" {
		t.Fatalf("plain hover = %+v, err=%v", h3, err)
	}
}

func TestParseSignatureHelpOffsetsStringsAndOverrides(t *testing.T) {
	if got, err := ParseSignatureHelp(json.RawMessage("null")); err != nil || got != nil {
		t.Fatalf("null signatureHelp = %+v, err=%v", got, err)
	}
	if got, err := ParseSignatureHelp(json.RawMessage(`{"signatures":[]}`)); err != nil || got != nil {
		t.Fatalf("empty signatures = %+v, err=%v", got, err)
	}

	// String parameter labels including duplicate parameter types & per-signature activeParameter override.
	raw := json.RawMessage(`{
		"signatures": [
			{
				"label": "add(a int, b int) int",
				"documentation": {"kind": "markdown", "value": "Adds two ints"},
				"parameters": [
					{"label": "a int", "documentation": "first operand"},
					{"label": "b int", "documentation": {"kind": "plaintext", "value": "second operand"}}
				]
			},
			{
				"label": "emoji🔥(x string, y string)",
				"parameters": [
					{"label": [8, 16]},
					{"label": [18, 26]}
				],
				"activeParameter": 1
			}
		],
		"activeSignature": 1,
		"activeParameter": 0
	}`)
	help, err := ParseSignatureHelp(raw)
	if err != nil {
		t.Fatal(err)
	}
	if help == nil || len(help.Signatures) != 2 {
		t.Fatalf("unexpected help: %+v", help)
	}

	// Signature 0 string labels resolved sequentially.
	s0 := help.Signatures[0]
	if s0.Documentation != "Adds two ints" {
		t.Fatalf("sig 0 doc = %q", s0.Documentation)
	}
	if got := s0.Label[s0.Parameters[0].LabelStart:s0.Parameters[0].LabelEnd]; got != "a int" {
		t.Fatalf("param 0 slice = %q", got)
	}
	if got := s0.Label[s0.Parameters[1].LabelStart:s0.Parameters[1].LabelEnd]; got != "b int" || s0.Parameters[1].Documentation != "second operand" {
		t.Fatalf("param 1 = %+v slice=%q", s0.Parameters[1], got)
	}

	// Signature 1 UTF-16 offset labels across surrogate pair "🔥" (2 UTF-16 units, 4 UTF-8 bytes).
	// "emoji" (5) + "🔥" (2) + "(" (1) = 8 UTF-16 units.
	s1 := help.Signatures[1]
	if s1.Parameters[0].Label != "x string" {
		t.Fatalf("utf-16 param 0 = %+v", s1.Parameters[0])
	}
	if s1.Parameters[1].Label != "y string" {
		t.Fatalf("utf-16 param 1 = %+v", s1.Parameters[1])
	}
	if got := help.ActiveParamIndex(); got != 1 {
		t.Fatalf("ActiveParamIndex() = %d, want 1 (per-signature override)", got)
	}
}

func TestParseWorkspaceSymbols(t *testing.T) {
	if got, err := ParseWorkspaceSymbols(json.RawMessage("null")); err != nil || len(got) != 0 {
		t.Fatalf("null symbols = %+v, err=%v", got, err)
	}
	raw := json.RawMessage(`[
		{
			"name": "Serve",
			"kind": 12,
			"containerName": "http",
			"location": {
				"uri": "file:///work/server.go",
				"range": {"start": {"line": 14, "character": 5}, "end": {"line": 14, "character": 10}}
			}
		},
		{
			"name": "Config",
			"kind": 23,
			"location": {"uri": "file:///work/config.go"}
		}
	]`)
	syms, err := ParseWorkspaceSymbols(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(syms) != 2 {
		t.Fatalf("got %d symbols, want 2", len(syms))
	}
	if syms[0].Name != "Serve" || syms[0].Container != "http" || syms[0].URI != "file:///work/server.go" || syms[0].Range.Start != (Position{14, 5}) {
		t.Fatalf("unexpected sym[0]: %+v", syms[0])
	}
	if syms[1].Name != "Config" || syms[1].Kind != 23 || syms[1].Range != (Range{}) {
		t.Fatalf("unexpected sym[1]: %+v", syms[1])
	}
}

func TestSignatureTriggerCharacters(t *testing.T) {
	c := &Client{Capabilities: map[string]json.RawMessage{
		"signatureHelpProvider": json.RawMessage(`{"triggerCharacters":["(",","],"retriggerCharacters":[",",")"]}`),
	}}
	got := c.SignatureTriggerCharacters()
	if len(got) != 3 || got[0] != "(" || got[1] != "," || got[2] != ")" {
		t.Fatalf("trigger chars = %v", got)
	}
}

type extraFakeServer struct{}

func (extraFakeServer) Handle(ctx context.Context, c *jsonrpc2.Conn, r *jsonrpc2.Request) {
	var result any
	switch r.Method {
	case "initialize":
		result = map[string]any{"capabilities": map[string]any{
			"positionEncoding": "utf-16",
			"textDocumentSync": 1,
			"signatureHelpProvider": map[string]any{
				"triggerCharacters": []string{"(", ","},
			},
			"workspaceSymbolProvider": true,
		}}
	case "textDocument/signatureHelp":
		result = map[string]any{
			"signatures": []any{
				map[string]any{
					"label": "printf(format string, args ...any) int",
					"parameters": []any{
						map[string]any{"label": "format string"},
						map[string]any{"label": "args ...any"},
					},
				},
			},
			"activeSignature": 0,
			"activeParameter": 1,
		}
	case "workspace/symbol":
		var p struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(*r.Params, &p)
		all := []map[string]any{
			{"name": "Alpha", "kind": 12, "location": map[string]any{"uri": "file:///work/a.go", "range": Range{Start: Position{1, 0}, End: Position{1, 5}}}},
			{"name": "Beta", "kind": 23, "containerName": "core", "location": map[string]any{"uri": "file:///work/b.go", "range": Range{Start: Position{3, 2}, End: Position{3, 6}}}},
		}
		var filtered []map[string]any
		for _, item := range all {
			if p.Query == "" || strings.Contains(strings.ToLower(item["name"].(string)), strings.ToLower(p.Query)) {
				filtered = append(filtered, item)
			}
		}
		result = filtered
	case "shutdown":
	case "exit":
		os.Exit(0)
	}
	if !r.Notif {
		_ = c.Reply(ctx, r.ID, result)
	}
}

func TestExtraLSPHelper(t *testing.T) {
	if os.Getenv("SUNBOOK_LSP_EXTRA_HELPER") != "1" {
		return
	}
	ctx := context.Background()
	c := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(stdio{os.Stdin, os.Stdout}, jsonrpc2.VSCodeObjectCodec{}), extraFakeServer{})
	<-c.DisconnectNotify()
	os.Exit(0)
}

func TestClientSignatureHelpAndWorkspaceSymbols(t *testing.T) {
	t.Setenv("SUNBOOK_LSP_EXTRA_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, err := Start(ctx, t.TempDir(), config.Server{Command: exe, Args: []string{"-test.run=TestExtraLSPHelper"}}, func(Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if !c.Supports("signatureHelpProvider") || !c.Supports("workspaceSymbolProvider") {
		t.Fatal("expected signatureHelpProvider and workspaceSymbolProvider capabilities")
	}

	sigCh := make(chan *SignatureHelp, 1)
	c.SignatureHelp(ctx, "/work/a.go", Position{Line: 0, Character: 10}, 1, "", false, func(h *SignatureHelp, err error) {
		if err != nil {
			t.Errorf("SignatureHelp error: %v", err)
		}
		sigCh <- h
	})
	select {
	case h := <-sigCh:
		if h == nil || len(h.Signatures) != 1 || h.ActiveParamIndex() != 1 || h.Signatures[0].Parameters[1].Label != "args ...any" {
			t.Fatalf("unexpected signature help: %+v", h)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for signatureHelp")
	}

	symCh := make(chan []WorkspaceSymbol, 1)
	c.WorkspaceSymbols(ctx, "bet", func(syms []WorkspaceSymbol, err error) {
		if err != nil {
			t.Errorf("WorkspaceSymbols error: %v", err)
		}
		symCh <- syms
	})
	select {
	case syms := <-symCh:
		if len(syms) != 1 || syms[0].Name != "Beta" || syms[0].Container != "core" {
			t.Fatalf("unexpected workspace symbols: %+v", syms)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for workspace/symbol")
	}
}

func TestParseProgressDocumentHighlightAndLocationLinkFallback(t *testing.T) {
	// String progress token.
	ev1, ok := ParseProgressEvent(json.RawMessage(`{"token":"gopls-1","value":{"kind":"begin","title":"Indexing","message":"pkg/a","percentage":42}}`))
	if !ok || ev1.Token != "gopls-1" || ev1.Kind != "begin" || ev1.Title != "Indexing" || ev1.Message != "pkg/a" || ev1.Percentage == nil || *ev1.Percentage != 42 {
		t.Fatalf("unexpected string token progress: ok=%v ev=%+v", ok, ev1)
	}
	// Numeric progress token.
	ev2, ok := ParseProgressEvent(json.RawMessage(`{"token":99,"value":{"kind":"end"}}`))
	if !ok || ev2.Token != "99" || ev2.Kind != "end" {
		t.Fatalf("unexpected numeric token progress: ok=%v ev=%+v", ok, ev2)
	}
	// DocumentHighlight parsing (null + Read/Write + default kind).
	if items, err := ParseDocumentHighlights(json.RawMessage("null")); err != nil || len(items) != 0 {
		t.Fatalf("null highlights = %+v, err=%v", items, err)
	}
	items, err := ParseDocumentHighlights(json.RawMessage(`[
		{"range":{"start":{"line":1,"character":2},"end":{"line":1,"character":5}},"kind":3},
		{"range":{"start":{"line":3,"character":0},"end":{"line":3,"character":3}}}
	]`))
	if err != nil || len(items) != 2 {
		t.Fatalf("highlights = %+v, err=%v", items, err)
	}
	if items[0].Kind != HighlightWrite || items[1].Kind != HighlightText {
		t.Fatalf("unexpected highlight kinds: %+v", items)
	}
	// LocationLink fallback to targetRange when targetSelectionRange is absent.
	locs, err := ParseLocations(json.RawMessage(`[{
		"targetUri":"file:///work/impl.go",
		"targetRange":{"start":{"line":10,"character":0},"end":{"line":12,"character":1}}
	}]`))
	if err != nil || len(locs) != 1 || locs[0].URI != "file:///work/impl.go" || locs[0].Range.Start.Line != 10 {
		t.Fatalf("targetRange fallback failed: locs=%+v err=%v", locs, err)
	}
}

func TestDocumentHighlightUsesClientTargetOSURI(t *testing.T) {
	cases := []struct {
		name     string
		targetOS string
		root     string
		path     string
		wantURI  string
	}{
		{
			name:     "windows_server",
			targetOS: "windows",
			root:     `C:\work`,
			path:     `C:\work\main.go`,
			wantURI:  "file:///C:/work/main.go",
		},
		{
			name:     "linux_server_backslash_name",
			targetOS: "linux",
			root:     "/srv/work",
			path:     `/srv/work/docs\main.go`,
			wantURI:  "file:///srv/work/docs%5Cmain.go",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			clientConn, serverConn := net.Pipe()
			defer serverConn.Close()

			openCh := make(chan string, 1)
			hlCh := make(chan string, 1)

			handler := jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
				switch req.Method {
				case "initialize":
					return map[string]any{"capabilities": map[string]any{
						"documentHighlightProvider": true,
					}}, nil
				case "textDocument/didOpen":
					var p struct {
						TextDocument struct {
							URI string `json:"uri"`
						} `json:"textDocument"`
					}
					_ = json.Unmarshal(*req.Params, &p)
					select {
					case openCh <- p.TextDocument.URI:
					default:
					}
					return nil, nil
				case "textDocument/documentHighlight":
					var p struct {
						TextDocument struct {
							URI string `json:"uri"`
						} `json:"textDocument"`
					}
					_ = json.Unmarshal(*req.Params, &p)
					select {
					case hlCh <- p.TextDocument.URI:
					default:
					}
					return []map[string]any{
						{"range": Range{Start: Position{0, 0}, End: Position{0, 3}}, "kind": HighlightRead},
					}, nil
				case "shutdown":
					return nil, nil
				}
				return nil, nil
			})
			srv := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), handler)
			defer srv.Close()

			c, err := StartStreamWithOS(ctx, tc.root, tc.targetOS, config.Server{Command: "mock"}, clientConn, nil, nil, nil, func(Diagnostics) {}, func(string) {})
			if err != nil {
				t.Fatalf("StartStreamWithOS failed: %v", err)
			}
			defer c.Close()

			c.Open(tc.path, "go", "pkg\n", 1)
			var didOpenURI string
			select {
			case didOpenURI = <-openCh:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for didOpen")
			}

			done := make(chan error, 1)
			c.DocumentHighlight(ctx, tc.path, Position{Line: 0, Character: 1}, func(items []DocumentHighlight, err error) {
				if err != nil {
					done <- err
					return
				}
				if len(items) != 1 {
					done <- os.ErrInvalid
					return
				}
				done <- nil
			})

			var hlURI string
			select {
			case hlURI = <-hlCh:
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for textDocument/documentHighlight")
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("DocumentHighlight callback error: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for DocumentHighlight callback")
			}

			if didOpenURI != tc.wantURI {
				t.Fatalf("didOpen URI = %q, want %q", didOpenURI, tc.wantURI)
			}
			if hlURI != didOpenURI {
				t.Fatalf("documentHighlight URI = %q, want didOpen URI %q", hlURI, didOpenURI)
			}
		})
	}
}
