package sshclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/acp"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/remote/server"
	"sunbook/internal/terminal"
	"sunbook/internal/workspace"
)

type pipeAddr string

func (p pipeAddr) Network() string { return "pipe" }
func (p pipeAddr) String() string  { return string(p) }

type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn, 4), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr("in-memory") }

func (l *pipeListener) Dial() net.Conn {
	c1, c2 := net.Pipe()
	l.conns <- c2
	return c1
}

type remoteTestACPHelperHandler struct{}

func (remoteTestACPHelperHandler) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	switch req.Method {
	case acp.MethodInitialize:
		_ = conn.Reply(ctx, req.ID, acp.InitializeResult{
			ProtocolVersion: acp.ProtocolVersion,
			AgentInfo:       &acp.ClientInfo{Name: "remote-mock-acp", Version: "0.1.0"},
		})
	case acp.MethodSessionNew:
		_ = conn.Reply(ctx, req.ID, acp.SessionNewResult{SessionID: "remote-sess-1"})
	case acp.MethodSessionPrompt:
		var p acp.SessionPromptParams
		_ = json.Unmarshal(*req.Params, &p)
		_ = conn.Notify(ctx, acp.MethodSessionUpdate, map[string]any{
			"sessionId": p.SessionID,
			"update": map[string]any{
				"sessionUpdate": acp.UpdateAgentMessageChunk,
				"content":       map[string]any{"type": "text", "text": "hello from remote acp"},
			},
		})
		_ = conn.Reply(ctx, req.ID, acp.SessionPromptResult{StopReason: acp.StopReasonEndTurn})
	}
}

type helperStdio struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (h helperStdio) Read(p []byte) (int, error)  { return h.r.Read(p) }
func (h helperStdio) Write(p []byte) (int, error) { return h.w.Write(p) }
func (h helperStdio) Close() error                { _ = h.w.Close(); return h.r.Close() }

func TestHelperRemoteACPSubprocess(t *testing.T) {
	if os.Getenv("SUNBOOK_TEST_REMOTE_ACP_HELPER") != "1" {
		return
	}
	_, _ = os.Stderr.WriteString("remote-acp-stderr-ready\n")
	conn := jsonrpc2.NewConn(
		context.Background(),
		jsonrpc2.NewBufferedStream(helperStdio{r: os.Stdin, w: os.Stdout}, acp.NDJSONObjectCodec{}),
		jsonrpc2.AsyncHandler(remoteTestACPHelperHandler{}),
		jsonrpc2.SetLogger(log.New(io.Discard, "", 0)),
	)
	<-conn.DisconnectNotify()
	os.Exit(0)
}

type remoteTestHost struct {
	mu   sync.Mutex
	text strings.Builder
}

func (h *remoteTestHost) OnSessionUpdate(_ string, u acp.ParsedUpdate) {
	if u.Kind == acp.UpdateAgentMessageChunk && u.Content != nil {
		h.mu.Lock()
		h.text.WriteString(u.Content.Text)
		h.mu.Unlock()
	}
}
func (h *remoteTestHost) RequestPermission(context.Context, acp.RequestPermissionParams) (acp.RequestPermissionResult, error) {
	return acp.CancelledPermissionResult(), nil
}
func (h *remoteTestHost) ReadTextFile(context.Context, acp.ReadTextFileParams) (string, error) {
	return "", nil
}
func (h *remoteTestHost) WriteTextFile(context.Context, acp.WriteTextFileParams) error { return nil }
func (h *remoteTestHost) CreateTerminal(context.Context, acp.TerminalCreateParams) (string, error) {
	return "", nil
}
func (h *remoteTestHost) TerminalOutput(context.Context, string, string) (acp.TerminalOutputResult, error) {
	return acp.TerminalOutputResult{}, nil
}
func (h *remoteTestHost) TerminalWaitForExit(context.Context, string, string) (acp.TerminalWaitForExitResult, error) {
	return acp.TerminalWaitForExitResult{}, nil
}
func (h *remoteTestHost) TerminalKill(context.Context, string, string) error    { return nil }
func (h *remoteTestHost) TerminalRelease(context.Context, string, string) error { return nil }
func (h *remoteTestHost) OnProcessExit(error, string)                           {}

func TestRemoteBackendStartACPEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ln := newPipeListener()
	srv, err := server.StartWithListener(ctx, server.Options{
		Token:        "test-token",
		Version:      "0.5.7",
		BuildID:      "test-build",
		SkipEnvProbe: true,
	}, ln)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	rb, err := NewRemoteBackendFromConn(ctx, ln.Dial(), "test-token", "test-build", workspace.Target{
		IsRemote: true,
		Host:     "devbox",
	})
	if err != nil {
		t.Fatalf("NewRemoteBackendFromConn failed: %v", err)
	}
	defer rb.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	host := &remoteTestHost{}
	client, err := rb.StartACP(ctx, acp.StartOptions{
		AgentID: "remote-helper",
		Command: exe,
		Args:    []string{"-test.run=^TestHelperRemoteACPSubprocess$"},
		Env:     map[string]string{"SUNBOOK_TEST_REMOTE_ACP_HELPER": "1"},
		Root:    t.TempDir(),
	}, host)
	if err != nil {
		t.Fatalf("RemoteBackend.StartACP failed: %v", err)
	}
	defer client.Close()

	if client.InitResult().AgentInfo == nil || client.InitResult().AgentInfo.Name != "remote-mock-acp" {
		t.Fatalf("unexpected remote init result: %+v", client.InitResult())
	}
	sess, err := client.NewSession(ctx, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("remote NewSession failed: %v", err)
	}
	res, err := client.Prompt(ctx, sess.SessionID, []acp.ContentBlock{{Type: "text", Text: "ping"}})
	if err != nil || res.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("remote Prompt failed: res=%+v err=%v", res, err)
	}

	host.mu.Lock()
	gotMsg := host.text.String()
	host.mu.Unlock()
	if gotMsg != "hello from remote acp" {
		t.Fatalf("expected streamed remote response, got %q", gotMsg)
	}

	// Wait briefly for async acp.stderr notification delivery.
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(client.RecentStderr(), "remote-acp-stderr-ready") {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(client.RecentStderr(), "remote-acp-stderr-ready") {
		t.Fatalf("expected remote acp.stderr forwarded, got %q", client.RecentStderr())
	}

	client.Close()
	select {
	case <-client.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("remote ACP client did not finish after Close")
	}
}

func TestRemoteBackendACPSecurityEnvDisconnectAndUnsupported(t *testing.T) {
	// 1. Old server returning CodeMethodNotFound decodes cleanly to workspace.ErrUnsupported.
	if err := protocol.DecodeError(&jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "method not found"}); !errors.Is(err, workspace.ErrUnsupported) {
		t.Fatalf("expected CodeMethodNotFound -> ErrUnsupported, got %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ln := newPipeListener()
	srv, err := server.StartWithListener(ctx, server.Options{
		Token:        "test-token",
		Version:      "0.5.7",
		BuildID:      "test-build",
		SkipEnvProbe: true,
	}, ln)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	rb, err := NewRemoteBackendFromConn(ctx, ln.Dial(), "test-token", "test-build", workspace.Target{
		IsRemote: true,
		Host:     "devbox",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Remote acp.open rejects disallowed loader env injection (LD_PRELOAD).
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rb.StartACP(ctx, acp.StartOptions{
		AgentID: "bad-env",
		Command: exe,
		Args:    []string{"-test.run=^TestHelperRemoteACPSubprocess$"},
		Env:     map[string]string{"LD_PRELOAD": "/tmp/evil.so"},
		Root:    t.TempDir(),
	}, &remoteTestHost{}); err == nil {
		t.Fatal("expected remote acp.open to reject LD_PRELOAD env var")
	}

	// 3. Remote terminal with custom Env passes env variable through PTYOpenParams.Env (Unix only).
	t.Run("RemotePTYEnv", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("remote server PTY is only supported on Unix hosts")
		}
		var outMu sync.Mutex
		var termOut strings.Builder
		exitDone := make(chan struct{})
		sess, err := rb.StartTerminalWithOptions(ctx, terminal.StartOptions{
			Shell:  "/bin/sh",
			Args:   []string{"-c", `printf "VAL=%s" "$SUNBOOK_REMOTE_ACP_TEST_VAR"`},
			Env:    []string{"SUNBOOK_REMOTE_ACP_TEST_VAR=remote-ok-42"},
			Dir:    t.TempDir(),
			Width:  80,
			Height: 24,
			OnOutput: func(p []byte) {
				outMu.Lock()
				termOut.Write(p)
				outMu.Unlock()
			},
			OnExited: func(terminal.ExitInfo) {
				close(exitDone)
			},
		})
		if err != nil {
			t.Fatalf("remote StartTerminalWithOptions with Env failed: %v", err)
		}
		select {
		case <-exitDone:
		case <-time.After(3 * time.Second):
			t.Fatal("remote terminal did not exit")
		}
		sess.Close()
		outMu.Lock()
		gotTerm := termOut.String()
		outMu.Unlock()
		if !strings.Contains(gotTerm, "VAL=remote-ok-42") {
			t.Fatalf("expected remote terminal to receive custom Env, got %q", gotTerm)
		}
	})

	// 4. SSH disconnect tears down remote ACP client cleanly.
	client, err := rb.StartACP(ctx, acp.StartOptions{
		AgentID: "remote-disconnect",
		Command: exe,
		Args:    []string{"-test.run=^TestHelperRemoteACPSubprocess$"},
		Env:     map[string]string{"SUNBOOK_TEST_REMOTE_ACP_HELPER": "1"},
		Root:    t.TempDir(),
	}, &remoteTestHost{})
	if err != nil {
		t.Fatalf("StartACP failed: %v", err)
	}
	_ = rb.Close()
	select {
	case <-client.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("expected remote ACP client to finish promptly when SSH backend closes")
	}
}
