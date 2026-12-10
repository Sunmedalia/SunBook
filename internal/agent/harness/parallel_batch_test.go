package harness

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/tools"
	"sunbook/internal/config"
)

type parallelCmdMockHost struct {
	*agent.LocalHostEnv
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	barrier     chan struct{}
	arrived     atomic.Int32
	target      int32
}

func (h *parallelCmdMockHost) RunHostCommand(ctx context.Context, req agent.CommandRequest, _ func([]byte)) (agent.CommandResult, error) {
	cur := h.inFlight.Add(1)
	defer h.inFlight.Add(-1)
	for {
		prev := h.maxInFlight.Load()
		if cur <= prev || h.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	if h.target > 0 && h.arrived.Add(1) == h.target {
		close(h.barrier)
	}
	if h.barrier != nil {
		select {
		case <-h.barrier:
		case <-ctx.Done():
			return agent.CommandResult{ExitCode: -1, TimedOut: true}, nil
		case <-time.After(2 * time.Second):
		}
	}
	return agent.CommandResult{Output: "ran: " + req.Command, ExitCode: 0, Duration: time.Millisecond}, nil
}

func TestHarnessParallelizesLowRiskRunCommandsAndSerializesMutating(t *testing.T) {
	root := t.TempDir()
	host := &parallelCmdMockHost{
		LocalHostEnv: agent.NewLocalHostEnv(root, false, true),
		barrier:      make(chan struct{}),
		target:       3,
	}
	lowCalls := []llm.ContentPart{
		{Type: "tool_use", ToolCallID: "c1", ToolName: "run_command", Input: json.RawMessage(`{"command":"git status"}`)},
		{Type: "tool_use", ToolCallID: "c2", ToolName: "run_command", Input: json.RawMessage(`{"command":"go version"}`)},
		{Type: "tool_use", ToolCallID: "c3", ToolName: "run_command", Input: json.RawMessage(`{"command":"dir"}`)},
	}
	prov := &scriptedProvider{
		id: "anthropic",
		steps: []scriptedStep{
			{toolCalls: lowCalls},
			{text: "all checks done"},
		},
	}
	sess, err := NewSession(Options{
		Host:          host,
		Provider:      prov,
		Model:         "claude-sonnet-4-5",
		SessionDir:    t.TempDir(),
		CheckpointDir: t.TempDir(),
		ScratchDir:    t.TempDir(),
		Config:        config.DefaultNativeAgentConfig(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	stop, err := sess.Prompt(context.Background(), "run 3 read-only checks", nil, nil)
	if err != nil || stop != "end_turn" {
		t.Fatalf("Prompt = (%q, %v)", stop, err)
	}
	if got := host.maxInFlight.Load(); got < 3 {
		t.Fatalf("expected 3 low-risk run_command calls to run concurrently, maxInFlight=%d", got)
	}

	// Medium/mutating commands must remain strictly serial.
	reg := tools.DefaultRegistry()
	if isParallelSafeToolCall(reg, llm.ContentPart{ToolName: "run_command", Input: json.RawMessage(`{"command":"go test ./..."}`)}, "") {
		t.Fatal("medium-risk command must not be marked parallel-safe")
	}
	if isParallelSafeToolCall(reg, llm.ContentPart{ToolName: "run_command", Input: json.RawMessage(`{"command":"rm -rf dist"}`)}, "") {
		t.Fatal("high-risk command must not be marked parallel-safe")
	}
	if !isParallelSafeToolCall(reg, llm.ContentPart{ToolName: "run_command", Input: json.RawMessage(`{"command":"git.exe log -n 5"}`)}, "") {
		t.Fatal("low-risk git.exe log must be parallel-safe")
	}
}
