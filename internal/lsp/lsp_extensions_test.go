package lsp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
)

type pipeRWC struct {
	io.ReadCloser
	io.WriteCloser
}

func (p pipeRWC) Close() error {
	_ = p.WriteCloser.Close()
	return p.ReadCloser.Close()
}

func TestExpandServerTemplatesAndTailBuffer(t *testing.T) {
	base := t.TempDir()
	srv := config.Server{
		Command:  "jdtls",
		Args:     []string{"-data", "${cacheDir}", "--root=${workspaceRoot}"},
		CacheKey: "lsp-java/java",
	}
	exp1, cache1, err := config.ExpandServerTemplates("/tmp/ws-a", srv, base)
	if err != nil {
		t.Fatal(err)
	}
	exp2, cache2, err := config.ExpandServerTemplates("/tmp/ws-b", srv, base)
	if err != nil {
		t.Fatal(err)
	}
	if cache1 == "" || cache2 == "" || cache1 == cache2 {
		t.Fatalf("expected distinct workspace cache dirs, got %q and %q", cache1, cache2)
	}
	if exp1.Args[1] != cache1 || exp1.Args[2] != "--root=/tmp/ws-a" || exp2.Args[1] != cache2 || exp2.Args[2] != "--root=/tmp/ws-b" {
		t.Fatalf("unexpected expanded args: %#v / %#v", exp1.Args, exp2.Args)
	}
	if srv.Args[1] != "${cacheDir}" {
		t.Fatal("ExpandServerTemplates mutated input Server.Args")
	}

	tb := NewTailBuffer(8)
	_, _ = tb.Write([]byte("12345"))
	_, _ = tb.Write([]byte("67890"))
	if got := tb.String(); got != "34567890" {
		t.Fatalf("tailBuffer = %q, want 34567890", got)
	}
}

func TestCompletionResolveLosslessRawAndDynamicRegisterAck(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	registerAcked := make(chan bool, 1)
	var sawExtraField bool

	serverConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(pipeRWC{c2sR, s2cW}, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			return map[string]any{
				"capabilities": map[string]any{
					"completionProvider": map[string]any{
						"resolveProvider": true,
					},
				},
			}, nil
		case "initialized":
			// Simulate jdtls calling client/registerCapability right after initialized.
			go func() {
				var out any
				err := conn.Call(ctx, "client/registerCapability", map[string]any{"registrations": []any{}}, &out)
				registerAcked <- (err == nil)
			}()
			return nil, nil
		case "textDocument/completion":
			return map[string]any{
				"isIncomplete": false,
				"items": []map[string]any{
					{
						"label":        "HashMap",
						"kind":         7,
						"data":         map[string]any{"import": "std::collections::HashMap"},
						"customServer": "preserved",
					},
				},
			}, nil
		case "completionItem/resolve":
			var raw map[string]any
			if req.Params != nil {
				_ = json.Unmarshal(*req.Params, &raw)
			}
			sawExtraField = raw["customServer"] == "preserved"
			return map[string]any{
				"label":  "HashMap",
				"detail": "use std::collections::HashMap",
				"additionalTextEdits": []map[string]any{
					{
						"range":   map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 0}},
						"newText": "use std::collections::HashMap;\n",
					},
				},
			}, nil
		case "shutdown":
			return nil, nil
		default:
			return nil, nil
		}
	}))
	defer serverConn.Close()

	client, err := StartStream(ctx, "/tmp/demo", config.Server{Command: "fake-lsp", InitTimeoutSec: 10}, pipeRWC{s2cR, c2sW}, nil, nil, func(Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream failed: %v", err)
	}
	defer client.Close()

	if !client.SupportsCompletionResolve() {
		t.Fatal("expected SupportsCompletionResolve() == true")
	}
	select {
	case ok := <-registerAcked:
		if !ok {
			t.Fatal("client/registerCapability returned an error instead of ack")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for client/registerCapability ack")
	}

	listCh := make(chan CompletionList, 1)
	client.Completion(ctx, "/tmp/demo/main.rs", Position{Line: 1, Character: 4}, 1, "", func(l CompletionList, err error) {
		if err != nil {
			t.Errorf("Completion failed: %v", err)
		}
		listCh <- l
	})
	list := <-listCh
	if len(list.Items) != 1 || len(list.Items[0].Raw) == 0 || len(list.Items[0].Data) == 0 {
		t.Fatalf("expected Raw and Data preserved on Completion item: %+v", list.Items)
	}

	resCh := make(chan Completion, 1)
	client.ResolveCompletion(ctx, list.Items[0], func(resolved Completion, err error) {
		if err != nil {
			t.Errorf("ResolveCompletion failed: %v", err)
		}
		resCh <- resolved
	})
	resolved := <-resCh
	if !sawExtraField {
		t.Fatal("ResolveCompletion did not preserve original extra JSON fields")
	}
	if resolved.Detail != "use std::collections::HashMap" || len(resolved.AdditionalTextEdits) != 1 {
		t.Fatalf("unexpected resolved completion: %+v", resolved)
	}
}

func TestStartCapturesStderrOnInitFailure(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "fail-lsp.sh")
	body := "#!/bin/sh\necho 'missing JDK 17 runtime' >&2\nexit 1\n"
	if runtime.GOOS == "windows" {
		script = filepath.Join(root, "fail-lsp.cmd")
		body = "@echo off\r\necho missing JDK 17 runtime 1>&2\r\nexit /b 1\r\n"
	}
	if err := os.WriteFile(script, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
	_, err := Start(context.Background(), root, config.Server{Command: script, InitTimeoutSec: 5}, func(Diagnostics) {}, func(string) {})
	if err == nil {
		t.Fatal("expected Start to fail")
	}
	if !strings.Contains(err.Error(), "missing JDK 17 runtime") {
		t.Fatalf("expected stderr hint in init error, got: %v", err)
	}
}
