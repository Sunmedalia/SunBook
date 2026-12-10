package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/tools"
	"sunbook/internal/config"
)

// funcProvider answers each Stream call via a callback (request index, request).
type funcProvider struct {
	mu       sync.Mutex
	requests []llm.StreamRequest
	fn       func(i int, req llm.StreamRequest) (text string, calls []llm.ContentPart)
	usage    func(i int) llm.Usage // optional per-request usage
}

func (p *funcProvider) ID() string   { return "mock" }
func (p *funcProvider) Kind() string { return "anthropic" }
func (p *funcProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{SupportsTools: true}
}
func (p *funcProvider) Stream(_ context.Context, req llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	i := len(p.requests) - 1
	p.mu.Unlock()
	text, calls := p.fn(i, req)
	if text != "" {
		onEvent(llm.StreamEvent{Kind: llm.EventTextDelta, Text: text})
	}
	for _, c := range calls {
		onEvent(llm.StreamEvent{Kind: llm.EventToolCallStart, ToolCallID: c.ToolCallID, ToolName: c.ToolName})
		onEvent(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: c.ToolCallID, ToolName: c.ToolName, Args: c.Input})
	}
	if len(calls) > 0 {
		return p.usageFor(i), "tool_use", nil
	}
	return p.usageFor(i), "end_turn", nil
}

func (p *funcProvider) usageFor(i int) llm.Usage {
	if p.usage == nil {
		return llm.Usage{}
	}
	return p.usage(i)
}

func (p *funcProvider) reqs() []llm.StreamRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]llm.StreamRequest(nil), p.requests...)
}

// probeTool is a mutating (serial) test tool that runs a hook on each call.
type probeTool struct {
	name   string
	calls  *atomic.Int32
	output string
	hook   func(n int32)
}

func (p probeTool) Name() string            { return p.name }
func (p probeTool) Description() string     { return p.name }
func (p probeTool) Kind() string            { return "other" }
func (p probeTool) ReadOnly() bool          { return false }
func (p probeTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (p probeTool) Execute(context.Context, *tools.ExecContext, json.RawMessage) tools.ToolOutput {
	n := p.calls.Add(1)
	if p.hook != nil {
		p.hook(n)
	}
	out := p.output
	if out == "" {
		out = fmt.Sprintf("probe ok %d", n)
	}
	return tools.ToolOutput{Text: out}
}

func toolCall(id, name, input string) llm.ContentPart {
	return llm.ContentPart{Type: "tool_use", ToolCallID: id, ToolName: name, Input: json.RawMessage(input)}
}

func newProbeSession(t *testing.T, prov llm.Provider, cfg config.NativeAgentConfig, probe probeTool, onEvent func(Event)) *Session {
	t.Helper()
	reg := tools.DefaultRegistry()
	reg.Register(probe)
	sess, err := NewSession(Options{
		SessionDir:    filepath.Join(t.TempDir(), "s"),
		CheckpointDir: filepath.Join(t.TempDir(), "c"),
		Config:        cfg,
		ProviderID:    "mock",
		Provider:      prov,
		Model:         "claude-sonnet-4-5",
		Host:          agent.NewLocalHostEnv(t.TempDir(), false, true),
		Registry:      reg,
		OnEvent:       onEvent,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	return sess
}

func lastUserText(msgs []llm.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == llm.RoleUser {
			return msgs[i].Parts[len(msgs[i].Parts)-1].Text
		}
	}
	return ""
}

func TestConfigMaxStepsDefaultsToUnlimited(t *testing.T) {
	cfg := config.DefaultNativeAgentConfig()
	if cfg.MaxStepsPerTurn != 0 || cfg.EffectiveMaxSteps() != 0 {
		t.Fatalf("default maxStepsPerTurn = %d (effective %d), want 0 = unlimited", cfg.MaxStepsPerTurn, cfg.EffectiveMaxSteps())
	}
	cfg.MaxStepsPerTurn = 250
	if cfg.EffectiveMaxSteps() != 250 {
		t.Fatalf("explicit 250 must no longer be clamped to 100, got %d", cfg.EffectiveMaxSteps())
	}
}

func TestHarnessRunsPastOldStepCeilingByDefault(t *testing.T) {
	root := t.TempDir()
	const n = 40
	for i := 0; i < n; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%d.txt", i)), []byte(fmt.Sprintf("file %d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prov := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
		if i < n {
			return "", []llm.ContentPart{toolCall(fmt.Sprint("r", i), "read_file", fmt.Sprintf(`{"path":"f%d.txt"}`, i))}
		}
		return "Read all files.", nil
	}}
	sess := newTestSession(t, agent.NewLocalHostEnv(root, false, true), prov, config.DefaultNativeAgentConfig(), nil)
	stop, err := sess.Prompt(context.Background(), "read every file", nil, nil)
	if err != nil || stop != acp.StopReasonEndTurn {
		t.Fatalf("Prompt = (%q, %v), want end_turn", stop, err)
	}
	if got := len(prov.reqs()); got != n+1 {
		t.Fatalf("ran %d model steps, want %d (no implicit 30-step ceiling)", got, n+1)
	}
}

func TestHarnessExplicitMaxStepsStillPauses(t *testing.T) {
	var calls atomic.Int32
	prov := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
		return "", []llm.ContentPart{toolCall(fmt.Sprint("p", i), "probe", fmt.Sprintf(`{"i":%d}`, i))}
	}}
	cfg := config.DefaultNativeAgentConfig()
	cfg.MaxStepsPerTurn = 3
	sess := newProbeSession(t, prov, cfg, probeTool{name: "probe", calls: &calls}, nil)
	stop, err := sess.Prompt(context.Background(), "go", nil, nil)
	if err != nil || stop != acp.StopReasonMaxTurnRequests {
		t.Fatalf("Prompt = (%q, %v), want max_turn_requests", stop, err)
	}
	if got := len(prov.reqs()); got != 3 {
		t.Fatalf("ran %d steps, want 3", got)
	}
}

func TestHarnessSteeringSkipsRemainingToolsAndRedirects(t *testing.T) {
	var calls atomic.Int32
	var sess *Session
	prov := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
		if i == 0 {
			return "", []llm.ContentPart{
				toolCall("a", "probe", `{"n":1}`),
				toolCall("b", "probe", `{"n":2}`),
				toolCall("c", "probe", `{"n":3}`),
			}
		}
		return "Pivoted as requested.", nil
	}}
	var injected []Event
	var mu sync.Mutex
	probe := probeTool{name: "probe", calls: &calls, hook: func(n int32) {
		if n == 1 && !sess.Steer("stop that, use plan B", nil, []string{"chip"}) {
			t.Errorf("Steer rejected during an active turn")
		}
	}}
	sess = newProbeSession(t, prov, config.DefaultNativeAgentConfig(), probe, func(ev Event) {
		if ev.Kind == EventUserMessageInjected {
			mu.Lock()
			injected = append(injected, ev)
			mu.Unlock()
		}
	})
	stop, err := sess.Prompt(context.Background(), "do three things", nil, nil)
	if err != nil || stop != acp.StopReasonEndTurn {
		t.Fatalf("Prompt = (%q, %v)", stop, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("probe executed %d times; remaining tools must be skipped after steering", calls.Load())
	}
	reqs := prov.reqs()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 model calls, got %d", len(reqs))
	}
	// Every tool_use still has a tool_result (provider protocol), two of them skipped.
	var results, skipped int
	for _, m := range reqs[1].Messages {
		for _, p := range m.Parts {
			if p.Type == "tool_result" {
				results++
				if strings.Contains(p.Text, "Skipped due to queued user steering message") {
					skipped++
				}
			}
		}
	}
	if results != 3 || skipped != 2 {
		t.Fatalf("tool_results=%d skipped=%d, want 3/2", results, skipped)
	}
	if got := lastUserText(reqs[1].Messages); got != "stop that, use plan B" {
		t.Fatalf("steering message not injected before next model call, last user text %q", got)
	}
	if len(injected) != 1 || injected[0].SystemKind != "steering" || injected[0].Labels[0] != "chip" {
		t.Fatalf("unexpected injection events: %+v", injected)
	}
	if sess.Steer("late", nil, nil) || sess.FollowUp("late", nil, nil) {
		t.Fatalf("queues must reject input once the turn has finished")
	}
}

func TestHarnessFollowUpContinuesSameTurn(t *testing.T) {
	var calls atomic.Int32
	var sess *Session
	prov := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
		switch i {
		case 0:
			return "", []llm.ContentPart{toolCall("a", "probe", `{}`)}
		case 1:
			return "First task done.", nil
		default:
			return "Second task done.", nil
		}
	}}
	probe := probeTool{name: "probe", calls: &calls, hook: func(int32) {
		if !sess.FollowUp("now do the second task", nil, nil) {
			t.Errorf("FollowUp rejected during an active turn")
		}
	}}
	sess = newProbeSession(t, prov, config.DefaultNativeAgentConfig(), probe, nil)
	stop, err := sess.Prompt(context.Background(), "first task", nil, nil)
	if err != nil || stop != acp.StopReasonEndTurn {
		t.Fatalf("Prompt = (%q, %v)", stop, err)
	}
	reqs := prov.reqs()
	if len(reqs) != 3 {
		t.Fatalf("follow-up should continue the turn with a 3rd model call, got %d", len(reqs))
	}
	// The follow-up waits for the turn to finish: request 2 must not contain it yet.
	if got := lastUserText(reqs[1].Messages); got == "now do the second task" {
		t.Fatalf("follow-up delivered too early")
	}
	if got := lastUserText(reqs[2].Messages); got != "now do the second task" {
		t.Fatalf("follow-up not delivered, last user text %q", got)
	}
	if s, f := sess.PendingQueueCounts(); s != 0 || f != 0 {
		t.Fatalf("queues not drained: %d/%d", s, f)
	}
}

func TestHarnessUndeliveredQueueRecoverableAfterPause(t *testing.T) {
	var calls atomic.Int32
	var sess *Session
	prov := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
		return "", []llm.ContentPart{toolCall(fmt.Sprint("p", i), "probe", fmt.Sprintf(`{"i":%d}`, i))}
	}}
	cfg := config.DefaultNativeAgentConfig()
	cfg.MaxStepsPerTurn = 1
	probe := probeTool{name: "probe", calls: &calls, hook: func(int32) {
		sess.FollowUp("later please", nil, nil)
	}}
	sess = newProbeSession(t, prov, cfg, probe, nil)
	stop, err := sess.Prompt(context.Background(), "go", nil, nil)
	if err != nil || stop != acp.StopReasonMaxTurnRequests {
		t.Fatalf("Prompt = (%q, %v)", stop, err)
	}
	steer, follow := sess.ClearQueues()
	if len(steer) != 0 || len(follow) != 1 || follow[0].Text != "later please" {
		t.Fatalf("undelivered follow-up should be recoverable, got %+v / %+v", steer, follow)
	}
	// A new turn starts with clean queues.
	if s, f := sess.PendingQueueCounts(); s != 0 || f != 0 {
		t.Fatalf("ClearQueues left %d/%d", s, f)
	}
}

func TestHarnessCompactionThrashGuardPausesTurn(t *testing.T) {
	var calls atomic.Int32
	big := strings.Repeat("large tool output line that keeps refilling the context window\n", 400)
	prov := &funcProvider{fn: func(i int, req llm.StreamRequest) (string, []llm.ContentPart) {
		if len(req.Tools) == 0 { // compaction summary request
			return "## 1. User Goal\nKeep exploring.", nil
		}
		if i > 60 {
			return "giving up", nil // safety valve so a broken guard fails instead of hanging
		}
		return "", []llm.ContentPart{toolCall(fmt.Sprint("p", i), "probe", fmt.Sprintf(`{"i":%d}`, i))}
	}}
	cfg := config.DefaultNativeAgentConfig()
	cfg.ContextWindow = 10000
	cfg.MaxOutputTokens = 2048
	cfg.CompactionThreshold = 0.50
	noRepoMap := false
	cfg.EnableRepoMap = &noRepoMap
	var notices []string
	var mu sync.Mutex
	sess := newProbeSession(t, prov, cfg, probeTool{name: "probe", calls: &calls, output: big}, func(ev Event) {
		if ev.Kind == EventSystemNotice {
			mu.Lock()
			notices = append(notices, ev.Text)
			mu.Unlock()
		}
	})
	stop, err := sess.Prompt(context.Background(), "explore everything", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopReasonMaxTurnRequests {
		t.Fatalf("stop = %q, want max_turn_requests from compaction thrash guard", stop)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "asked the agent to converge") || !strings.Contains(joined, "fully compacted 5 times") {
		t.Fatalf("expected converge nudge then pause notices, got:\n%s", joined)
	}
}

func TestSubagentSoftWrapUpWhenStepBudgetExhausted(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 4; i++ {
		_ = os.WriteFile(filepath.Join(root, fmt.Sprintf("s%d.go", i)), []byte("package s\n"), 0o644)
	}
	subProv := &funcProvider{fn: func(i int, req llm.StreamRequest) (string, []llm.ContentPart) {
		if len(req.Tools) == 0 {
			return "Final report: s0.go and s1.go inspected; s2.go still unchecked.", nil
		}
		return "", []llm.ContentPart{toolCall(fmt.Sprint("s", i), "read_file", fmt.Sprintf(`{"path":"s%d.go"}`, i))}
	}}
	sess, err := NewSession(Options{
		SessionDir:       filepath.Join(t.TempDir(), "s"),
		CheckpointDir:    filepath.Join(t.TempDir(), "c"),
		Config:           config.DefaultNativeAgentConfig(),
		ProviderID:       "mock",
		Provider:         &funcProvider{fn: func(int, llm.StreamRequest) (string, []llm.ContentPart) { return "", nil }},
		Model:            "claude-sonnet-4-5",
		SubagentProvider: subProv,
		SubagentModel:    "fast",
		Host:             agent.NewLocalHostEnv(root, false, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	report, err := sess.runSubagent(context.Background(), "auto", tools.SubagentRequest{Role: "explore", Prompt: "inspect", MaxSteps: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report, "Final report") {
		t.Fatalf("expected tool-free wrap-up report, got %q", report)
	}
	reqs := subProv.reqs()
	if len(reqs) != 3 || len(reqs[2].Tools) != 0 {
		t.Fatalf("expected 2 tool steps + 1 tool-free wrap-up, got %d requests", len(reqs))
	}
}
