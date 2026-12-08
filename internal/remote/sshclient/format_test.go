package sshclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/workspace"
)

type formatRPCTestHandler func(ctx context.Context, method string, params json.RawMessage) (any, *jsonrpc2.Error)

func (h formatRPCTestHandler) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	var raw json.RawMessage
	if req.Params != nil {
		raw = *req.Params
	}
	res, rpcErr := h(ctx, req.Method, raw)
	if rpcErr != nil {
		_ = conn.ReplyWithError(ctx, req.ID, rpcErr)
		return
	}
	_ = conn.Reply(ctx, req.ID, res)
}

func newPipeRemoteBackend(t *testing.T, handler formatRPCTestHandler) *RemoteBackend {
	t.Helper()
	cSide, sSide := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	srv := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(sSide, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.AsyncHandler(handler), jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))
	cli := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(cSide, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.AsyncHandler(jsonrpc2.HandlerWithError(func(context.Context, *jsonrpc2.Conn, *jsonrpc2.Request) (any, error) {
		return nil, nil
	})), jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))
	t.Cleanup(func() {
		cancel()
		// Close underlying pipe endpoints instead of calling jsonrpc2.Conn.Close
		// concurrently with readMessages (matches retireTransport's workaround for
		// sourcegraph/jsonrpc2@v0.2.1 send-on-closed-channel race).
		_ = cSide.Close()
		_ = sSide.Close()
		<-cli.DisconnectNotify()
		<-srv.DisconnectNotify()
	})
	return &RemoteBackend{
		rpcConn: cli,
		state:   workspace.StateConnected,
		closeCh: make(chan struct{}),
		target:  workspace.Target{IsRemote: true, Host: "devbox", DisplayHost: "devbox"},
	}
}

func TestRemoteBackendFormatExternalAndLegacyRuffFallback(t *testing.T) {
	// 1. Modern remote server supporting format.external.
	modern := newPipeRemoteBackend(t, func(_ context.Context, method string, params json.RawMessage) (any, *jsonrpc2.Error) {
		if method != protocol.MethodFormatExternal {
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown: " + method}
		}
		var req protocol.FormatExternalParams
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: err.Error()}
		}
		return protocol.FormatExternalResult{
			Output:   "FORMATTED:" + req.Command + ":" + req.Content,
			Changed:  true,
			ExitCode: 0,
		}, nil
	})
	res, err := modern.FormatExternal(context.Background(), workspace.FormatRequest{
		Root:     "/srv/repo",
		Filename: "/srv/repo/a.ts",
		Content:  "const x=1",
		Command:  "prettier",
		Args:     []string{"--stdin-filepath", "/srv/repo/a.ts"},
	})
	if err != nil {
		t.Fatalf("modern FormatExternal failed: %v", err)
	}
	if res.Output != "FORMATTED:prettier:const x=1" || !res.Changed {
		t.Fatalf("unexpected modern FormatExternal result: %+v", res)
	}

	// 2. Legacy remote server supporting only format.ruff (format.external -> CodeMethodNotFound).
	legacy := newPipeRemoteBackend(t, func(_ context.Context, method string, params json.RawMessage) (any, *jsonrpc2.Error) {
		if method == protocol.MethodFormatRuff {
			var req protocol.FormatRuffParams
			_ = json.Unmarshal(params, &req)
			return protocol.StringResult{Value: "RUFF_LEGACY:" + req.Content}, nil
		}
		return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown method: " + method}
	})

	// Legacy ruff request transparently degrades to format.ruff.
	ruffRes, err := legacy.FormatExternal(context.Background(), workspace.FormatRequest{
		Root:     "/srv/repo",
		Filename: "/srv/repo/a.py",
		Content:  "x=1\n",
		Command:  "ruff",
		Args:     []string{"format", "--stdin-filename", "/srv/repo/a.py", "-"},
	})
	if err != nil {
		t.Fatalf("expected legacy ruff fallback to succeed, got %v", err)
	}
	if ruffRes.Output != "RUFF_LEGACY:x=1\n" || !ruffRes.Changed {
		t.Fatalf("unexpected legacy ruff result: %+v", ruffRes)
	}

	// Non-ruff generic formatter against legacy server returns ErrUnsupported.
	_, err = legacy.FormatExternal(context.Background(), workspace.FormatRequest{
		Root:     "/srv/repo",
		Filename: "/srv/repo/a.ts",
		Content:  "const x=1",
		Command:  "prettier",
	})
	if !errors.Is(err, workspace.ErrUnsupported) {
		t.Fatalf("expected workspace.ErrUnsupported for non-ruff on legacy server, got %v", err)
	}
}

func TestRemoteFormatExternalForwardsToolExecOptions(t *testing.T) {
	wantOpts := workspace.ToolExecOptions{
		Trusted:       true,
		PythonPath:    "/srv/venv/bin/python",
		ExtraPaths:    []string{"/opt/tools/bin"},
		ToolOverrides: map[string]string{"ruff": "/opt/ruff/bin/ruff"},
	}

	var gotModern workspace.ToolExecOptions
	modern := newPipeRemoteBackend(t, func(_ context.Context, method string, params json.RawMessage) (any, *jsonrpc2.Error) {
		if method != protocol.MethodFormatExternal {
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown"}
		}
		var req protocol.FormatExternalParams
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: err.Error()}
		}
		gotModern = req.Options
		return protocol.FormatExternalResult{Output: req.Content, Changed: false, ExitCode: 0}, nil
	})
	if _, err := modern.FormatExternal(context.Background(), workspace.FormatRequest{
		Root:     "/srv/repo",
		Filename: "/srv/repo/a.py",
		Content:  "x = 1\n",
		Command:  "ruff",
		Args:     []string{"format", "--stdin-filename", "/srv/repo/a.py", "-"},
		Options:  wantOpts,
	}); err != nil {
		t.Fatalf("modern FormatExternal failed: %v", err)
	}
	if !gotModern.Trusted || gotModern.PythonPath != wantOpts.PythonPath || len(gotModern.ExtraPaths) != 1 || gotModern.ToolOverrides["ruff"] != wantOpts.ToolOverrides["ruff"] {
		t.Fatalf("modern format.external dropped ToolExecOptions: got %+v, want %+v", gotModern, wantOpts)
	}

	var gotLegacy workspace.ToolExecOptions
	legacy := newPipeRemoteBackend(t, func(_ context.Context, method string, params json.RawMessage) (any, *jsonrpc2.Error) {
		if method == protocol.MethodFormatRuff {
			var req protocol.FormatRuffParams
			_ = json.Unmarshal(params, &req)
			gotLegacy = req.Options
			return protocol.StringResult{Value: req.Content}, nil
		}
		return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown"}
	})
	if _, err := legacy.FormatExternal(context.Background(), workspace.FormatRequest{
		Root:     "/srv/repo",
		Filename: "/srv/repo/a.py",
		Content:  "x = 1\n",
		Command:  "ruff",
		Args:     []string{"format", "--stdin-filename", "/srv/repo/a.py", "-"},
		Options:  wantOpts,
	}); err != nil {
		t.Fatalf("legacy FormatExternal fallback failed: %v", err)
	}
	if !gotLegacy.Trusted || gotLegacy.PythonPath != wantOpts.PythonPath || len(gotLegacy.ExtraPaths) != 1 || gotLegacy.ToolOverrides["ruff"] != wantOpts.ToolOverrides["ruff"] {
		t.Fatalf("legacy format.ruff fallback dropped ToolExecOptions: got %+v, want %+v", gotLegacy, wantOpts)
	}
}

func TestRemoteFormatExternalCancelSendsFormatCancelRPC(t *testing.T) {
	var (
		mu             sync.Mutex
		startedID      uint64
		canceledID     uint64
		formatStarted  = make(chan struct{})
		cancelReceived = make(chan struct{})
	)
	backend := newPipeRemoteBackend(t, func(_ context.Context, method string, params json.RawMessage) (any, *jsonrpc2.Error) {
		switch method {
		case protocol.MethodFormatExternal:
			var req protocol.FormatExternalParams
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: err.Error()}
			}
			mu.Lock()
			startedID = req.FormatID
			mu.Unlock()
			close(formatStarted)
			// Block server handler until format.cancel arrives.
			select {
			case <-cancelReceived:
				return nil, protocol.EncodeError(context.Canceled)
			case <-time.After(5 * time.Second):
				return protocol.FormatExternalResult{Output: "TIMED_OUT"}, nil
			}
		case protocol.MethodFormatCancel:
			var req protocol.FormatCancelParams
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: err.Error()}
			}
			mu.Lock()
			canceledID = req.FormatID
			mu.Unlock()
			select {
			case <-cancelReceived:
			default:
				close(cancelReceived)
			}
			return protocol.BoolResult{Value: true}, nil
		default:
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown: " + method}
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := backend.FormatExternal(ctx, workspace.FormatRequest{
			Root:       "/srv/repo",
			Filename:   "/srv/repo/a.py",
			Content:    "x = 1\n",
			Command:    "ruff",
			TimeoutSec: 10,
		})
		done <- err
	}()

	select {
	case <-formatStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive format.external request")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from FormatExternal, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("FormatExternal did not return after cancel")
	}

	select {
	case <-cancelReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive format.cancel RPC")
	}
	mu.Lock()
	gotStart, gotCancel := startedID, canceledID
	mu.Unlock()
	if gotStart == 0 || gotCancel != gotStart {
		t.Fatalf("format.cancel FormatID mismatch: started=%d canceled=%d", gotStart, gotCancel)
	}
}
