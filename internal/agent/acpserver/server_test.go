package acpserver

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

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/acp"
	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/tools"
	"sunbook/internal/config"
)

type pipeConn struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p pipeConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p pipeConn) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p pipeConn) Close() error {
	_ = p.r.Close()
	_ = p.w.Close()
	return nil
}

type mockACPProvider struct {
	mu   sync.Mutex
	turn int
}

func (m *mockACPProvider) ID() string   { return "mock" }
func (m *mockACPProvider) Kind() string { return "anthropic" }
func (m *mockACPProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{SupportsTools: true}
}

func (m *mockACPProvider) Stream(_ context.Context, _ llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	m.mu.Lock()
	t := m.turn
	m.turn++
	m.mu.Unlock()
	if t == 0 {
		onEvent(llm.StreamEvent{Kind: llm.EventThinkingDelta, Text: "inspecting"})
		onEvent(llm.StreamEvent{Kind: llm.EventToolCallStart, ToolCallID: "t1", ToolName: "write_file"})
		onEvent(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: "t1", ToolName: "write_file", Args: json.RawMessage(`{"path":"hello.txt","content":"hello from acpserver\n"}`)})
		return llm.Usage{InputTokens: 50, OutputTokens: 20}, "tool_use", nil
	}
	onEvent(llm.StreamEvent{Kind: llm.EventTextDelta, Text: "Created hello.txt."})
	return llm.Usage{InputTokens: 80, OutputTokens: 10}, "end_turn", nil
}

type captureHostHandler struct {
	mu      sync.Mutex
	updates []acp.ParsedUpdate
}

func (h *captureHostHandler) OnSessionUpdate(_ string, u acp.ParsedUpdate) {
	h.mu.Lock()
	h.updates = append(h.updates, u)
	h.mu.Unlock()
}
func (h *captureHostHandler) RequestPermission(_ context.Context, req acp.RequestPermissionParams) (acp.RequestPermissionResult, error) {
	return acp.SelectedPermissionResult(req.Options[0].OptionID), nil
}
func (h *captureHostHandler) ReadTextFile(_ context.Context, _ acp.ReadTextFileParams) (string, error) {
	return "", nil
}
func (h *captureHostHandler) WriteTextFile(_ context.Context, _ acp.WriteTextFileParams) error {
	return nil
}
func (h *captureHostHandler) CreateTerminal(_ context.Context, _ acp.TerminalCreateParams) (string, error) {
	return "", nil
}
func (h *captureHostHandler) TerminalOutput(_ context.Context, _, _ string) (acp.TerminalOutputResult, error) {
	return acp.TerminalOutputResult{}, nil
}
func (h *captureHostHandler) TerminalWaitForExit(_ context.Context, _, _ string) (acp.TerminalWaitForExitResult, error) {
	return acp.TerminalWaitForExitResult{}, nil
}
func (h *captureHostHandler) TerminalKill(_ context.Context, _, _ string) error    { return nil }
func (h *captureHostHandler) TerminalRelease(_ context.Context, _, _ string) error { return nil }
func (h *captureHostHandler) OnProcessExit(_ error, _ string)                      {}

func TestACPServerRoundTripWithSunBookACPClient(t *testing.T) {
	root := t.TempDir()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	clientEnd := pipeConn{r: s2cR, w: c2sW}
	serverEnd := pipeConn{r: c2sR, w: s2cW}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srvDone := make(chan error, 1)
	go func() {
		srvDone <- ServeStream(ctx, serverEnd, Options{
			Version:       "0.6.5-test",
			Config:        config.DefaultNativeAgentConfig(),
			ProviderID:    "mock",
			Provider:      &mockACPProvider{},
			Model:         "mock-model",
			AutoApprove:   true,
			SessionDir:    filepath.Join(t.TempDir(), "s"),
			CheckpointDir: filepath.Join(t.TempDir(), "c"),
		})
	}()

	handler := &captureHostHandler{}
	client, err := acp.StartStreamWithStderr(ctx, acp.StartOptions{
		AgentID: "sunbook-native",
		Name:    "SunBook Native",
		Root:    root,
	}, clientEnd, acp.NewTailBuffer(1024), nil, nil, handler)
	if err != nil {
		t.Fatalf("StartStreamWithStderr: %v", err)
	}
	defer client.Close()

	if client.InitResult().AgentInfo == nil || client.InitResult().AgentInfo.Name != "sunbook-native" {
		t.Fatalf("unexpected agent info: %+v", client.InitResult())
	}
	newRes, err := client.NewSession(ctx, root, nil)
	if err != nil || newRes.SessionID == "" {
		t.Fatalf("NewSession = (%+v, %v)", newRes, err)
	}
	if newRes.Modes == nil || len(newRes.Modes.AvailableModes) != 4 || newRes.Modes.CurrentModeID != "auto" {
		t.Fatalf("expected 4 primary modes (auto/plan/ask/bypass), got %+v", newRes.Modes)
	}

	promptRes, err := client.Prompt(ctx, newRes.SessionID, []acp.ContentBlock{{Type: "text", Text: "Create hello.txt"}})
	if err != nil || promptRes.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("Prompt = (%+v, %v)", promptRes, err)
	}

	data, err := os.ReadFile(filepath.Join(root, "hello.txt"))
	if err != nil || string(data) != "hello from acpserver\n" {
		t.Fatalf("hello.txt = (%q, %v)", string(data), err)
	}

	// Ensure streaming message & diff updates were received by the ACP client.
	handler.mu.Lock()
	updates := append([]acp.ParsedUpdate(nil), handler.updates...)
	handler.mu.Unlock()
	var sawText, sawDiff bool
	for _, u := range updates {
		if u.Kind == acp.UpdateAgentMessageChunk && u.Content != nil && strings.Contains(u.Content.Text, "Created hello.txt.") {
			sawText = true
		}
		if u.ToolCall != nil {
			for _, c := range u.ToolCall.Content {
				if c.Type == "diff" && strings.HasSuffix(c.Path, "hello.txt") {
					sawDiff = true
				}
			}
		}
	}
	if !sawText || !sawDiff {
		t.Fatalf("expected text and diff updates over ACP, got sawText=%v sawDiff=%v (n=%d)", sawText, sawDiff, len(updates))
	}
	_ = tools.LineHash("") // keep package linked cleanly
}

// ---- Review-fix regression tests ----

type funcProvider struct {
	stream func(ctx context.Context, turn int, onEvent func(llm.StreamEvent)) (llm.Usage, string, error)
	mu     sync.Mutex
	turn   int
}

func (f *funcProvider) ID() string   { return "mock" }
func (f *funcProvider) Kind() string { return "anthropic" }
func (f *funcProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{SupportsTools: true}
}
func (f *funcProvider) Stream(ctx context.Context, _ llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	f.mu.Lock()
	t := f.turn
	f.turn++
	f.mu.Unlock()
	return f.stream(ctx, t, onEvent)
}

type rawClient struct {
	mu          sync.Mutex
	permissions []acp.RequestPermissionParams
	updates     []json.RawMessage
}

func (c *rawClient) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	switch req.Method {
	case acp.MethodSessionRequestPermission:
		var p acp.RequestPermissionParams
		_ = json.Unmarshal(*req.Params, &p)
		c.mu.Lock()
		c.permissions = append(c.permissions, p)
		c.mu.Unlock()
		_ = conn.Reply(ctx, req.ID, acp.SelectedPermissionResult("reject_once"))
	case acp.MethodSessionUpdate:
		if req.Params != nil {
			c.mu.Lock()
			c.updates = append(c.updates, append(json.RawMessage(nil), *req.Params...))
			c.mu.Unlock()
		}
	default:
		if !req.Notif {
			_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: req.Method})
		}
	}
}

func startRawServer(t *testing.T, prov llm.Provider, autoApprove bool) (*jsonrpc2.Conn, *rawClient, string, context.Context) {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	sessDir := filepath.Join(t.TempDir(), "s")
	go func() {
		_ = ServeStream(ctx, pipeConn{r: c2sR, w: s2cW}, Options{
			Config:        config.DefaultNativeAgentConfig(),
			ProviderID:    "mock",
			Provider:      prov,
			Model:         "mock-model",
			AutoApprove:   autoApprove,
			SessionDir:    sessDir,
			CheckpointDir: filepath.Join(t.TempDir(), "c"),
		})
	}()
	h := &rawClient{}
	conn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(pipeConn{r: s2cR, w: c2sW}, acp.NDJSONObjectCodec{}), jsonrpc2.AsyncHandler(h))
	t.Cleanup(func() { _ = conn.Close() })
	return conn, h, sessDir, ctx
}

func rpcCode(err error) int64 {
	var je *jsonrpc2.Error
	if errors.As(err, &je) {
		return je.Code
	}
	return 0
}

func TestRequiresHumanApprovalAndValidateCWD(t *testing.T) {
	mk := func(raw string) acp.RequestPermissionParams {
		return acp.RequestPermissionParams{ToolCall: acp.ToolCallSummary{RawInput: json.RawMessage(raw)}}
	}
	if !requiresHumanApproval(mk(`{"command":"rm -rf /","risk":"high"}`)) || !requiresHumanApproval(mk(`{"risk":"HIGH"}`)) {
		t.Fatalf("high-risk request must require human approval")
	}
	if !requiresHumanApproval(mk(`{"hook":"PreToolUse","tool":"read_file"}`)) {
		t.Fatalf("hook ask must require human approval")
	}
	if requiresHumanApproval(mk(`{"command":"go test ./...","risk":"medium"}`)) || requiresHumanApproval(mk(``)) {
		t.Fatalf("non-high-risk request should be auto-approvable")
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "f.txt")
	_ = os.WriteFile(file, []byte("x"), 0644)
	for _, bad := range []string{"", "relative/dir", "/", file, filepath.Join(dir, "missing")} {
		if _, err := validateCWD(bad); err == nil {
			t.Fatalf("validateCWD(%q) accepted", bad)
		}
	}
	if got, err := validateCWD(dir + string(filepath.Separator)); err != nil || got != filepath.Clean(dir) {
		t.Fatalf("validateCWD(dir) = (%q, %v)", got, err)
	}
}

func TestACPServerAutoApproveNeverCoversHighRiskCommands(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(root, "build")
	if err := os.MkdirAll(victim, 0755); err != nil {
		t.Fatal(err)
	}
	prov := &funcProvider{stream: func(_ context.Context, turn int, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
		if turn == 0 {
			onEvent(llm.StreamEvent{Kind: llm.EventToolCallStart, ToolCallID: "c1", ToolName: "run_command"})
			onEvent(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: "c1", ToolName: "run_command", Args: json.RawMessage(`{"command":"rm -rf build"}`)})
			return llm.Usage{}, "tool_use", nil
		}
		onEvent(llm.StreamEvent{Kind: llm.EventTextDelta, Text: "done"})
		return llm.Usage{}, "end_turn", nil
	}}
	conn, h, _, ctx := startRawServer(t, prov, true)
	var newRes acp.SessionNewResult
	if err := conn.Call(ctx, acp.MethodSessionNew, acp.SessionNewParams{CWD: root}, &newRes); err != nil {
		t.Fatal(err)
	}
	var pr acp.SessionPromptResult
	if err := conn.Call(ctx, acp.MethodSessionPrompt, acp.SessionPromptParams{SessionID: newRes.SessionID, Prompt: []acp.ContentBlock{{Type: "text", Text: "clean"}}}, &pr); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	perms := append([]acp.RequestPermissionParams(nil), h.permissions...)
	h.mu.Unlock()
	if len(perms) != 1 || !strings.Contains(string(perms[0].ToolCall.RawInput), `"risk":"high"`) {
		t.Fatalf("high-risk command must be forwarded to the client despite AutoApprove, got %+v", perms)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("rejected high-risk command still ran: %v", err)
	}
}

func TestACPServerRejectsConcurrentPromptAndBadSessions(t *testing.T) {
	root := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	prov := &funcProvider{stream: func(ctx context.Context, _ int, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
			return llm.Usage{}, "", ctx.Err()
		}
		onEvent(llm.StreamEvent{Kind: llm.EventTextDelta, Text: "hi"})
		return llm.Usage{}, "end_turn", nil
	}}
	conn, h, _, ctx := startRawServer(t, prov, false)

	for _, cwd := range []string{"/", "relative", filepath.Join(root, "nope")} {
		var r acp.SessionNewResult
		if err := conn.Call(ctx, acp.MethodSessionNew, acp.SessionNewParams{CWD: cwd}, &r); err == nil {
			t.Fatalf("session/new accepted cwd %q", cwd)
		}
	}
	var lr acp.SessionLoadResult
	if err := conn.Call(ctx, acp.MethodSessionLoad, acp.SessionLoadParams{SessionID: "../../etc/passwd", CWD: root}, &lr); rpcCode(err) != jsonrpc2.CodeInvalidParams {
		t.Fatalf("session/load traversal id: err = %v", err)
	}
	if err := conn.Call(ctx, acp.MethodSessionLoad, acp.SessionLoadParams{SessionID: "does-not-exist", CWD: root}, &lr); err == nil {
		t.Fatalf("session/load of a missing session must fail")
	}

	var newRes acp.SessionNewResult
	if err := conn.Call(ctx, acp.MethodSessionNew, acp.SessionNewParams{CWD: root}, &newRes); err != nil {
		t.Fatal(err)
	}
	params := acp.SessionPromptParams{SessionID: newRes.SessionID, Prompt: []acp.ContentBlock{{Type: "text", Text: "first"}}}
	first, err := conn.DispatchCall(ctx, acp.MethodSessionPrompt, params)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	var pr acp.SessionPromptResult
	if err := conn.Call(ctx, acp.MethodSessionPrompt, params, &pr); rpcCode(err) != jsonrpc2.CodeInvalidRequest {
		t.Fatalf("concurrent session/prompt: err = %v, want JSON-RPC InvalidRequest", err)
	}
	close(release)
	if err := first.Wait(ctx, &pr); err != nil || pr.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("first prompt = (%+v, %v)", pr, err)
	}

	// Loading the live session reuses it and replays history before responding.
	h.mu.Lock()
	h.updates = nil
	h.mu.Unlock()
	if err := conn.Call(ctx, acp.MethodSessionLoad, acp.SessionLoadParams{SessionID: newRes.SessionID, CWD: root}, &lr); err != nil {
		t.Fatalf("session/load existing: %v", err)
	}
	h.mu.Lock()
	var sawUser, sawAgent bool
	for _, u := range h.updates {
		s := string(u)
		if strings.Contains(s, acp.UpdateUserMessageChunk) && strings.Contains(s, "first") {
			sawUser = true
		}
		if strings.Contains(s, acp.UpdateAgentMessageChunk) && strings.Contains(s, "hi") {
			sawAgent = true
		}
	}
	h.mu.Unlock()
	if !sawUser || !sawAgent {
		t.Fatalf("session/load did not replay history (user=%v agent=%v)", sawUser, sawAgent)
	}
}
