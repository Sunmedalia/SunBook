package acpserver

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
			Version:       "0.6.3-test",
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
	if newRes.Modes == nil || len(newRes.Modes.AvailableModes) != 4 {
		t.Fatalf("expected 4 modes, got %+v", newRes.Modes)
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
