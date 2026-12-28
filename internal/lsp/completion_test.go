package lsp

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/text"
)

type completionTestServer struct {
	caps   map[string]any
	handle func(method string, params json.RawMessage) (any, error)
}

func (s completionTestServer) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Method == "initialize" {
		_ = conn.Reply(ctx, req.ID, map[string]any{"capabilities": s.caps})
		return
	}
	if req.Notif {
		return
	}
	var raw json.RawMessage
	if req.Params != nil {
		raw = *req.Params
	}
	res, err := s.handle(req.Method, raw)
	if err != nil {
		_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: jsonrpc2.CodeInternalError, Message: err.Error()})
		return
	}
	_ = conn.Reply(ctx, req.ID, res)
}

func startInMemoryClient(t *testing.T, caps map[string]any, handle func(string, json.RawMessage) (any, error)) *Client {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	srv := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), completionTestServer{caps: caps, handle: handle})
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		_ = serverConn.Close()
	})
	c, err := StartStream(ctx, t.TempDir(), config.Server{Command: "fake-lsp"}, clientConn, nil, nil, func(Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream failed: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestParseCompletionListAndFields(t *testing.T) {
	rawObj := json.RawMessage(`{
		"isIncomplete": true,
		"items": [
			{
				"label": "Println",
				"kind": 3,
				"detail": "func(a ...any)",
				"filterText": "Println",
				"sortText": "0001",
				"preselect": true,
				"deprecated": false
			}
		]
	}`)
	list, err := ParseCompletionList(rawObj)
	if err != nil {
		t.Fatalf("ParseCompletionList object error: %v", err)
	}
	if !list.IsIncomplete {
		t.Fatal("expected isIncomplete=true")
	}
	if len(list.Items) != 1 || list.Items[0].Label != "Println" || !list.Items[0].Preselect || list.Items[0].SortText != "0001" || list.Items[0].FilterText != "Println" {
		t.Fatalf("unexpected items: %+v", list.Items)
	}

	rawArr := json.RawMessage(`[{"label":"Alpha","deprecated":true}]`)
	arrList, err := ParseCompletionList(rawArr)
	if err != nil {
		t.Fatalf("ParseCompletionList array error: %v", err)
	}
	if arrList.IsIncomplete {
		t.Fatal("expected isIncomplete=false for array response")
	}
	if len(arrList.Items) != 1 || !arrList.Items[0].Deprecated {
		t.Fatalf("unexpected array items: %+v", arrList.Items)
	}
}

func TestCompletionTriggerCharactersAndContext(t *testing.T) {
	var gotParams map[string]any
	c := startInMemoryClient(t, map[string]any{
		"completionProvider": map[string]any{
			"triggerCharacters": []string{".", ":", ".", ">"},
		},
	}, func(method string, params json.RawMessage) (any, error) {
		if method == "textDocument/completion" {
			_ = json.Unmarshal(params, &gotParams)
			return map[string]any{
				"isIncomplete": true,
				"items":        []Completion{{Label: "Format", Kind: 2, SortText: "01"}},
			}, nil
		}
		return nil, nil
	})

	triggers := c.CompletionTriggerCharacters()
	if len(triggers) != 3 || triggers[0] != "." || triggers[1] != ":" || triggers[2] != ">" {
		t.Fatalf("unexpected trigger characters: %+v", triggers)
	}

	done := make(chan CompletionList, 1)
	c.Completion(context.Background(), "/tmp/main.go", Position{Line: 1, Character: 4}, 2, ".", func(list CompletionList, err error) {
		if err != nil {
			t.Errorf("Completion failed: %v", err)
		}
		done <- list
	})
	list := <-done
	if !list.IsIncomplete || len(list.Items) != 1 || list.Items[0].Label != "Format" {
		t.Fatalf("unexpected completion list: %+v", list)
	}
	ctxObj, ok := gotParams["context"].(map[string]any)
	if !ok {
		t.Fatalf("missing context in completion params: %+v", gotParams)
	}
	if ctxObj["triggerKind"] != float64(2) || ctxObj["triggerCharacter"] != "." {
		t.Fatalf("unexpected completion context: %+v", ctxObj)
	}
}

func TestParseCompletionListItemDefaultsTagsLabelDetailsAndDoc(t *testing.T) {
	raw := json.RawMessage(`{
		"isIncomplete": false,
		"itemDefaults": {
			"editRange": {
				"insert":  {"start": {"line": 2, "character": 4}, "end": {"line": 2, "character": 6}},
				"replace": {"start": {"line": 2, "character": 4}, "end": {"line": 2, "character": 8}}
			},
			"insertTextFormat": 2,
			"data": {"source": "default-import"}
		},
		"items": [
			{
				"label": "GetUser",
				"kind": 2,
				"labelDetails": {"detail": "(id string)", "description": "user.Service"},
				"documentation": {"kind": "markdown", "value": "Fetches a user by ID."},
				"textEditText": "GetUser($1)"
			},
			{
				"label": "LegacyCall",
				"kind": 2,
				"tags": [1]
			}
		]
	}`)
	list, err := ParseCompletionList(raw)
	if err != nil {
		t.Fatalf("ParseCompletionList failed: %v", err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(list.Items))
	}
	first := list.Items[0]
	if first.EffectiveDetail() != "(id string) · user.Service" {
		t.Fatalf("EffectiveDetail = %q", first.EffectiveDetail())
	}
	if first.Documentation != "Fetches a user by ID." {
		t.Fatalf("Documentation = %q", first.Documentation)
	}
	if first.InsertTextFormat != 2 {
		t.Fatalf("expected inherited insertTextFormat=2, got %d", first.InsertTextFormat)
	}
	if string(first.Data) != `{"source": "default-import"}` {
		t.Fatalf("expected inherited data, got %s", string(first.Data))
	}
	if first.TextEdit == nil || first.TextEdit.Replace == nil || first.TextEdit.Insert == nil || first.TextEdit.NewText != "GetUser($1)" {
		t.Fatalf("expected inherited itemDefaults editRange, got %+v", first.TextEdit)
	}

	second := list.Items[1]
	if !second.IsDeprecated() || !second.Deprecated {
		t.Fatalf("expected tags:[1] to mark item deprecated: %+v", second)
	}
	if second.TextEdit == nil || second.TextEdit.NewText != "LegacyCall" {
		t.Fatalf("expected itemDefaults textEdit fallback to label, got %+v", second.TextEdit)
	}
}

func TestEditsLSP317ClampingAndSurrogateSafety(t *testing.T) {
	b := text.New("abc\ndef")
	// Character past line length clamps to line end (LSP 3.17).
	edits, err := Edits(b, []TextEdit{{
		Range:   Range{Start: Position{Line: 0, Character: 1}, End: Position{Line: 0, Character: 999999}},
		NewText: "XYZ",
	}})
	if err != nil || len(edits) != 1 || edits[0].Start != 1 || edits[0].End != 3 {
		t.Fatalf("expected line-end clamping to [1,3), got %+v err=%v", edits, err)
	}

	// (LineCount, 0) maps cleanly to EOF.
	eofEdits, err := Edits(b, []TextEdit{{
		Range:   Range{Start: Position{Line: 2, Character: 0}, End: Position{Line: 2, Character: 0}},
		NewText: "\nend",
	}})
	if err != nil || len(eofEdits) != 1 || eofEdits[0].Start != b.Len() || eofEdits[0].End != b.Len() {
		t.Fatalf("expected EOF mapping to %d, got %+v err=%v", b.Len(), eofEdits, err)
	}

	// Still rejects out-of-range line and middle-of-surrogate offsets.
	if _, err := Edits(b, []TextEdit{{Range: Range{Start: Position{Line: 3, Character: 0}, End: Position{Line: 3, Character: 0}}}}); err == nil {
		t.Fatal("expected error for line > LineCount")
	}
	surrogateBuf := text.New("a🔥b")
	if _, err := Edits(surrogateBuf, []TextEdit{{Range: Range{Start: Position{Line: 0, Character: 2}, End: Position{Line: 0, Character: 3}}}}); err == nil {
		t.Fatal("expected error for offset inside UTF-16 surrogate pair")
	}
}

func TestResolveCompletionMergesInheritedItemDefaultsData(t *testing.T) {
	var resolvedParams map[string]any
	c := startInMemoryClient(t, map[string]any{
		"completionProvider": map[string]any{
			"resolveProvider": true,
		},
	}, func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "textDocument/completion":
			return map[string]any{
				"isIncomplete": false,
				"itemDefaults": map[string]any{
					"data": map[string]any{"import": "fmt", "slot": 7},
				},
				"items": []map[string]any{{
					"label":             "Println",
					"kind":              3,
					"customVendorField": "preserve-me",
				}},
			}, nil
		case "completionItem/resolve":
			_ = json.Unmarshal(params, &resolvedParams)
			return map[string]any{
				"label":  "Println",
				"detail": "func(a ...any) (int, error)",
				"additionalTextEdits": []map[string]any{{
					"range":   map[string]any{"start": map[string]int{"line": 1, "character": 0}, "end": map[string]int{"line": 1, "character": 0}},
					"newText": "import \"fmt\"\n",
				}},
			}, nil
		}
		return nil, nil
	})

	listCh := make(chan CompletionList, 1)
	c.Completion(context.Background(), "/tmp/main.go", Position{Line: 3, Character: 4}, 1, "", func(l CompletionList, err error) {
		if err != nil {
			t.Errorf("Completion error: %v", err)
		}
		listCh <- l
	})
	list := <-listCh
	if len(list.Items) != 1 {
		t.Fatalf("expected 1 completion item, got %+v", list.Items)
	}

	resCh := make(chan Completion, 1)
	c.ResolveCompletion(context.Background(), list.Items[0], func(res Completion, err error) {
		if err != nil {
			t.Errorf("ResolveCompletion error: %v", err)
		}
		resCh <- res
	})
	res := <-resCh
	if len(res.AdditionalTextEdits) != 1 {
		t.Fatalf("expected resolved additionalTextEdits, got %+v", res)
	}
	if resolvedParams == nil {
		t.Fatal("server did not receive completionItem/resolve params")
	}
	if resolvedParams["customVendorField"] != "preserve-me" {
		t.Fatalf("expected unknown vendor field preserved in resolve params, got %#v", resolvedParams)
	}
	dataObj, ok := resolvedParams["data"].(map[string]any)
	if !ok || dataObj["import"] != "fmt" || dataObj["slot"] != float64(7) {
		t.Fatalf("expected inherited itemDefaults.data merged into resolve RPC params, got %#v", resolvedParams["data"])
	}
}

func TestDynamicCompletionCapabilityRegistrationAndProgress(t *testing.T) {
	root := t.TempDir()
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var serverRPC *jsonrpc2.Conn
	registered := make(chan bool, 1)
	var negotiatedDynReg bool

	serverRPC = jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			var p struct {
				Capabilities struct {
					TextDocument struct {
						Completion struct {
							DynamicRegistration bool `json:"dynamicRegistration"`
						} `json:"completion"`
					} `json:"textDocument"`
				} `json:"capabilities"`
			}
			if req.Params != nil {
				_ = json.Unmarshal(*req.Params, &p)
			}
			negotiatedDynReg = p.Capabilities.TextDocument.Completion.DynamicRegistration
			// Empty static capabilities: server relies on negotiated dynamic registration.
			return map[string]any{"capabilities": map[string]any{}}, nil
		case "initialized":
			if negotiatedDynReg {
				go func() {
					var out any
					err := conn.Call(ctx, "client/registerCapability", map[string]any{
						"registrations": []map[string]any{{
							"id":     "comp-java",
							"method": "textDocument/completion",
							"registerOptions": map[string]any{
								"documentSelector": []map[string]any{{
									"language": "java",
									"scheme":   "file",
									"pattern":  "**/*.java",
								}},
								"triggerCharacters": []string{".", "@"},
								"resolveProvider":   true,
							},
						}},
					}, &out)
					registered <- (err == nil)
				}()
			} else {
				registered <- false
			}
			return nil, nil
		case "shutdown":
			return nil, nil
		default:
			return nil, nil
		}
	}))
	defer func() {
		_ = serverRPC.Close()
		_ = serverConn.Close()
	}()

	c, err := StartStream(ctx, root, config.Server{Command: "fake-jdtls"}, clientConn, nil, nil, func(Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	defer c.Close()

	if !negotiatedDynReg {
		t.Fatal("expected initialize handshake to advertise textDocument.completion.dynamicRegistration = true")
	}
	select {
	case ok := <-registered:
		if !ok {
			t.Fatal("dynamic completion registration failed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for dynamic completion registration")
	}

	javaPath := root + "/src/Main.java"
	mdPath := root + "/README.md"
	c.Open(javaPath, "java", "class Main {}", 1)
	c.Open(mdPath, "markdown", "# Readme", 1)

	if !c.SupportsCompletion(javaPath) {
		t.Fatal("expected SupportsCompletion true for matching Java document")
	}
	if !c.SupportsCompletionResolveFor(javaPath) {
		t.Fatal("expected SupportsCompletionResolveFor true for matching Java document")
	}
	trigs := c.CompletionTriggerCharactersFor(javaPath)
	if len(trigs) != 2 || trigs[0] != "." || trigs[1] != "@" {
		t.Fatalf("unexpected dynamic triggerCharacters for Java doc: %+v", trigs)
	}

	// Non-matching documentSelector must NOT inherit Java's dynamic registration.
	if c.SupportsCompletion(mdPath) {
		t.Fatal("expected SupportsCompletion false for non-matching markdown document")
	}
	if c.SupportsCompletionResolveFor(mdPath) {
		t.Fatal("expected SupportsCompletionResolveFor false for non-matching markdown document")
	}
	if mdTrigs := c.CompletionTriggerCharactersFor(mdPath); len(mdTrigs) != 0 {
		t.Fatalf("expected no triggerCharacters for non-matching doc, got %+v", mdTrigs)
	}

	// Verify $/progress begin -> end updates ProgressStatus and notifies handler.
	progressChanged := make(chan struct{}, 4)
	c.SetProgressHandler(func() {
		select {
		case progressChanged <- struct{}{}:
		default:
		}
	})
	if err := serverRPC.Notify(ctx, "$/progress", map[string]any{
		"token": "idx-1",
		"value": map[string]any{"kind": "begin", "title": "Indexing workspace"},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-progressChanged:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for progress begin")
	}
	if got := c.ProgressStatus(); got != "Indexing workspace" {
		t.Fatalf("ProgressStatus = %q, want %q", got, "Indexing workspace")
	}
	if err := serverRPC.Notify(ctx, "$/progress", map[string]any{
		"token": "idx-1",
		"value": map[string]any{"kind": "end"},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-progressChanged:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for progress end")
	}
	if got := c.ProgressStatus(); got != "" {
		t.Fatalf("expected empty ProgressStatus after end, got %q", got)
	}

	// Verify capability-change handler fires on unregister as well as register.
	capChanged := make(chan struct{}, 4)
	c.SetCapabilityChangeHandler(func() {
		select {
		case capChanged <- struct{}{}:
		default:
		}
	})

	// Unregister dynamic completion capability.
	var out any
	err = serverRPC.Call(ctx, "client/unregisterCapability", map[string]any{
		"unregisterations": []map[string]any{{
			"id":     "comp-java",
			"method": "textDocument/completion",
		}},
	}, &out)
	if err != nil {
		t.Fatalf("unregisterCapability failed: %v", err)
	}
	select {
	case <-capChanged:
	case <-time.After(2 * time.Second):
		t.Fatal("expected capability-change handler notification on unregisterCapability")
	}
	if c.SupportsCompletion(javaPath) {
		t.Fatal("expected SupportsCompletion false after unregisterCapability")
	}
}

func TestParseCompletionListItemDefaultsEditRangeIgnoresInsertTextAndNullData(t *testing.T) {
	raw := json.RawMessage(`{
		"isIncomplete": false,
		"itemDefaults": {
			"editRange": {"start": {"line": 0, "character": 4}, "end": {"line": 0, "character": 5}},
			"data": {"pkg": "fmt"}
		},
		"items": [
			{
				"label": "Println",
				"insertText": "LegacyPrintln()",
				"data": null
			},
			{
				"label": "Printf",
				"insertText": "LegacyPrintf()",
				"textEditText": "Printf"
			}
		]
	}`)
	list, err := ParseCompletionList(raw)
	if err != nil {
		t.Fatalf("ParseCompletionList failed: %v", err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(list.Items))
	}
	// Per LSP 3.17, itemDefaults.editRange uses textEditText and falls back directly to label (not insertText).
	if list.Items[0].TextEdit == nil || list.Items[0].TextEdit.NewText != "Println" {
		t.Fatalf("expected itemDefaults.editRange to fall back to label 'Println' (ignoring insertText), got %+v", list.Items[0].TextEdit)
	}
	// Explicit "data": null must inherit itemDefaults.data; ResolveCompletion merges it lazily into Raw.
	if string(list.Items[0].Data) != `{"pkg": "fmt"}` {
		t.Fatalf("expected null item data to inherit itemDefaults.data, got %q", string(list.Items[0].Data))
	}
	mergedRaw := mergeRawJSONField(list.Items[0].Raw, "data", list.Items[0].Data)
	var mergedObj map[string]any
	if err := json.Unmarshal(mergedRaw, &mergedObj); err != nil {
		t.Fatalf("unmarshal merged Raw: %v", err)
	}
	if _, ok := mergedObj["data"].(map[string]any); !ok {
		t.Fatalf("expected inherited data merged into Raw JSON on resolve, got %#v", mergedObj)
	}
	if list.Items[1].TextEdit == nil || list.Items[1].TextEdit.NewText != "Printf" {
		t.Fatalf("expected textEditText 'Printf', got %+v", list.Items[1].TextEdit)
	}

	// Null itemDefaults.data must NOT populate non-empty Data on items.
	nullDefRaw := json.RawMessage(`{
		"isIncomplete": false,
		"itemDefaults": {"data": null},
		"items": [{"label": "NoData", "data": null}]
	}`)
	nullList, err := ParseCompletionList(nullDefRaw)
	if err != nil {
		t.Fatalf("ParseCompletionList(null defaults): %v", err)
	}
	if len(nullList.Items) != 1 || len(nullList.Items[0].Data) != 0 {
		t.Fatalf("expected nil Data when both item and defaults have null data, got %q", string(nullList.Items[0].Data))
	}
}

func TestDynamicCompletionDocumentSelectorNegatedCharClass(t *testing.T) {
	root := t.TempDir()
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serverRPC := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			return map[string]any{"capabilities": map[string]any{}}, nil
		default:
			return nil, nil
		}
	}))
	defer func() {
		_ = serverRPC.Close()
		_ = serverConn.Close()
	}()

	c, err := StartStream(ctx, root, config.Server{Command: "fake-glob"}, clientConn, nil, nil, func(Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	defer c.Close()

	var out any
	if err := serverRPC.Call(ctx, "client/registerCapability", map[string]any{
		"registrations": []map[string]any{{
			"id":     "neg-glob",
			"method": "textDocument/completion",
			"registerOptions": map[string]any{
				"documentSelector": []map[string]any{{
					"language": "go",
					"scheme":   "file",
					"pattern":  "**/example.[!0-9].go",
				}},
			},
		}},
	}, &out); err != nil {
		t.Fatalf("registerCapability failed: %v", err)
	}

	alphaPath := root + "/pkg/example.a.go"
	digitPath := root + "/pkg/example.1.go"
	c.Open(alphaPath, "go", "package pkg", 1)
	c.Open(digitPath, "go", "package pkg", 1)

	if !c.SupportsCompletion(alphaPath) {
		t.Fatalf("expected pattern **/example.[!0-9].go to MATCH %s", alphaPath)
	}
	if c.SupportsCompletion(digitPath) {
		t.Fatalf("expected pattern **/example.[!0-9].go to EXCLUDE %s", digitPath)
	}
}
