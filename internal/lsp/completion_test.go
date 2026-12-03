package lsp

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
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
