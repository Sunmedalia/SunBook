package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/tools"
	"sunbook/internal/config"
)

type scriptedStep struct {
	text       string
	think      string
	toolCalls  []llm.ContentPart
	usage      llm.Usage
	stopReason string
	err        error
}

type scriptedProvider struct {
	mu       sync.Mutex
	id       string
	steps    []scriptedStep
	requests []llm.StreamRequest
	idx      int
}

func (p *scriptedProvider) ID() string   { return p.id }
func (p *scriptedProvider) Kind() string { return "anthropic" }
func (p *scriptedProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{SupportsPromptCache: true, SupportsThinking: true, SupportsTools: true}
}

func (p *scriptedProvider) Stream(_ context.Context, req llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	if p.idx >= len(p.steps) {
		p.mu.Unlock()
		return llm.Usage{}, "end_turn", nil
	}
	st := p.steps[p.idx]
	p.idx++
	p.mu.Unlock()

	if st.err != nil {
		return llm.Usage{}, "", st.err
	}
	if st.think != "" && onEvent != nil {
		onEvent(llm.StreamEvent{Kind: llm.EventThinkingDelta, Text: st.think, Signature: "sig"})
	}
	if st.text != "" && onEvent != nil {
		onEvent(llm.StreamEvent{Kind: llm.EventTextDelta, Text: st.text})
	}
	for _, tc := range st.toolCalls {
		if onEvent != nil {
			onEvent(llm.StreamEvent{Kind: llm.EventToolCallStart, ToolCallID: tc.ToolCallID, ToolName: tc.ToolName})
			onEvent(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: tc.ToolCallID, ToolName: tc.ToolName, Args: tc.Input})
		}
	}
	stop := st.stopReason
	if stop == "" {
		if len(st.toolCalls) > 0 {
			stop = "tool_use"
		} else {
			stop = "end_turn"
		}
	}
	return st.usage, stop, nil
}

type lspFeedbackHost struct {
	*agent.LocalHostEnv
	mu        sync.Mutex
	failUntil int
	writes    int
}

func (h *lspFeedbackHost) WaitDiagnosticsAfterEdit(_ context.Context, absPath string, _ time.Duration) ([]agent.DiagnosticItem, error) {
	h.mu.Lock()
	h.writes++
	n := h.writes
	h.mu.Unlock()
	if n <= h.failUntil {
		return []agent.DiagnosticItem{{
			Path:     absPath,
			Line:     3,
			Col:      9,
			Severity: "error",
			Message:  "undefined: brokenVar",
		}}, nil
	}
	return nil, nil
}

func TestHarnessSelfCorrectionCheckpointRewindAndSessionTree(t *testing.T) {
	root := t.TempDir()
	fpath := filepath.Join(root, "calc.go")
	orig := "package calc\n\nfunc Add(a, b int) int {\n\treturn a - b\n}\n"
	if err := os.WriteFile(fpath, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Always run go test."), 0644); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(root, ".sunbook", "skills", "perf")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: perf\ndescription: Profile hot loops carefully\n---\nDetails"), 0644); err != nil {
		t.Fatal(err)
	}

	host := &lspFeedbackHost{LocalHostEnv: agent.NewLocalHostEnv(root, false, true), failUntil: 1}
	anchor4 := "4:" + tools.LineHash("\treturn a - b")
	anchor4Broken := "4:" + tools.LineHash("\treturn brokenVar")

	edit1, _ := json.Marshal(map[string]any{
		"path":  "calc.go",
		"edits": []tools.HashlineOp{{Op: "replace", StartAnchor: anchor4, NewText: "\treturn brokenVar"}},
	})
	edit2, _ := json.Marshal(map[string]any{
		"path":  "calc.go",
		"edits": []tools.HashlineOp{{Op: "replace", StartAnchor: anchor4Broken, NewText: "\treturn a + b"}},
	})

	prov := &scriptedProvider{
		id: "mock",
		steps: []scriptedStep{
			{
				think: "Reading calc.go first",
				toolCalls: []llm.ContentPart{{
					Type: "tool_use", ToolCallID: "c1", ToolName: "read_file", Input: json.RawMessage(`{"path":"calc.go"}`),
				}},
				usage: llm.Usage{InputTokens: 200, OutputTokens: 30},
			},
			{
				toolCalls: []llm.ContentPart{{
					Type: "tool_use", ToolCallID: "c2", ToolName: "edit_file", Input: edit1,
				}},
				usage: llm.Usage{InputTokens: 300, CacheReadTokens: 150, OutputTokens: 40},
			},
			{
				// After seeing LSP error "undefined: brokenVar", model self-corrects!
				toolCalls: []llm.ContentPart{{
					Type: "tool_use", ToolCallID: "c3", ToolName: "edit_file", Input: edit2,
				}},
				usage: llm.Usage{InputTokens: 350, CacheReadTokens: 250, OutputTokens: 40},
			},
			{
				text:  "Fixed Add to return a + b and verified zero diagnostics.",
				usage: llm.Usage{InputTokens: 400, CacheReadTokens: 320, OutputTokens: 20},
			},
		},
	}

	sessDir := filepath.Join(t.TempDir(), "sessions")
	cpDir := filepath.Join(t.TempDir(), "checkpoints")
	var events []Event
	sess, err := NewSession(Options{
		SessionDir:    sessDir,
		CheckpointDir: cpDir,
		Config:        config.DefaultNativeAgentConfig(),
		ProviderID:    "mock",
		Provider:      prov,
		Model:         "claude-sonnet-4-5",
		Host:          host,
		OnEvent:       func(e Event) { events = append(events, e) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	stop, err := sess.Prompt(context.Background(), "Fix Add in calc.go", nil, []string{fpath})
	if err != nil || stop != acp.StopReasonEndTurn {
		t.Fatalf("Prompt = (%q, %v)", stop, err)
	}
	got, _ := os.ReadFile(fpath)
	if !strings.Contains(string(got), "return a + b") {
		t.Fatalf("file not fixed: %s", string(got))
	}

	// Verify AGENTS.md, Skill stub, and RepoMap were injected into SystemSections[1].
	if len(prov.requests) == 0 || len(prov.requests[0].SystemSections) < 2 {
		t.Fatalf("expected 2 system sections")
	}
	sys1 := prov.requests[0].SystemSections[1].Text
	if !strings.Contains(sys1, "Always run go test.") || !strings.Contains(sys1, "Profile hot loops carefully") || !strings.Contains(sys1, "calc.go") {
		t.Fatalf("missing project memory/skill/repomap in system[1]:\n%s", sys1)
	}
	// Verify step 3 saw the LSP error from step 2.
	foundDiag := false
	for _, m := range prov.requests[2].Messages {
		for _, p := range m.Parts {
			if strings.Contains(p.Text, "undefined: brokenVar") {
				foundDiag = true
			}
		}
	}
	if !foundDiag {
		t.Fatalf("expected LSP error diagnostic injected into step 3 messages")
	}

	// Verify checkpoint exists and /rewind restores calc.go to original content!
	cps := sess.Checkpoints()
	if len(cps) != 1 {
		t.Fatalf("expected 1 checkpoint, got %d", len(cps))
	}
	if _, err := sess.Prompt(context.Background(), "/rewind "+cps[0].ID, nil, nil); err != nil {
		t.Fatalf("/rewind failed: %v", err)
	}
	rewound, _ := os.ReadFile(fpath)
	if string(rewound) != orig {
		t.Fatalf("after rewind expected original content, got:\n%s", string(rewound))
	}

	// Verify session listing and fork.
	listed, err := ListWorkspaceSessions(sessDir, root, 10)
	if err != nil || len(listed) != 1 {
		t.Fatalf("ListWorkspaceSessions = (%v, %v)", listed, err)
	}
	if _, err := sess.Prompt(context.Background(), "/fork", nil, nil); err != nil {
		t.Fatalf("/fork failed: %v", err)
	}
	listed2, _ := ListWorkspaceSessions(sessDir, root, 10)
	if len(listed2) != 2 {
		t.Fatalf("expected 2 sessions after fork, got %d", len(listed2))
	}
}

func TestHarnessContextOverflowAutoCompactsAndRetries(t *testing.T) {
	root := t.TempDir()
	host := agent.NewLocalHostEnv(root, false, true)
	prov := &scriptedProvider{
		id: "mock",
		steps: []scriptedStep{
			{text: "Initial answer."},
			// Turn 2 hits ErrContextOverflow -> triggers Compact() -> retries Turn 2!
			{err: &llm.APIError{Provider: "mock", StatusCode: 400, Message: "prompt is too long", Kind: llm.ErrContextOverflow}},
			{text: "## 1. User Goal\nKeep going cleanly."},
			{text: "Recovered after compaction!"},
		},
	}
	sess, err := NewSession(Options{
		SessionDir:    filepath.Join(t.TempDir(), "s"),
		CheckpointDir: filepath.Join(t.TempDir(), "c"),
		Config:        config.DefaultNativeAgentConfig(),
		ProviderID:    "mock",
		Provider:      prov,
		Model:         "claude-sonnet-4-5",
		Host:          host,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	if _, err := sess.Prompt(context.Background(), "turn 1", nil, nil); err != nil {
		t.Fatal(err)
	}
	stop, err := sess.Prompt(context.Background(), "turn 2", nil, nil)
	if err != nil || stop != acp.StopReasonEndTurn {
		t.Fatalf("expected recovery after ErrContextOverflow, got (%q, %v)", stop, err)
	}
	msgs := sess.Store().ActiveMessages()
	if len(msgs) == 0 || !strings.Contains(msgs[0].Parts[0].Text, "Compacted Session Context Handoff") {
		t.Fatalf("expected active branch rooted at compaction handoff, got %+v", msgs)
	}
}

func TestHarnessDoomLoopGuardrailHaltsRunawayRetries(t *testing.T) {
	root := t.TempDir()
	host := agent.NewLocalHostEnv(root, false, true)
	badCall := llm.ContentPart{
		Type: "tool_use", ToolCallID: "bad", ToolName: "read_file", Input: json.RawMessage(`{"path":"missing.go"}`),
	}
	steps := make([]scriptedStep, 7)
	for i := range steps {
		c := badCall
		c.ToolCallID = fmt.Sprintf("bad-%d", i)
		steps[i] = scriptedStep{toolCalls: []llm.ContentPart{c}}
	}
	prov := &scriptedProvider{id: "mock", steps: steps}
	sess, err := NewSession(Options{
		SessionDir:    filepath.Join(t.TempDir(), "s"),
		CheckpointDir: filepath.Join(t.TempDir(), "c"),
		Config:        config.DefaultNativeAgentConfig(),
		ProviderID:    "mock",
		Provider:      prov,
		Model:         "claude-sonnet-4-5",
		Host:          host,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	stop, err := sess.Prompt(context.Background(), "read missing", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stop != acp.StopReasonMaxTurnRequests {
		t.Fatalf("expected doom-loop halt with %q, got %q", acp.StopReasonMaxTurnRequests, stop)
	}
	if len(prov.requests) != 5 {
		t.Fatalf("expected halt after 5 repeated failures, ran %d steps", len(prov.requests))
	}
}

func TestHarnessSubagentIsolationAndFastModelRouting(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.go"), []byte("package app\nfunc Hello() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	host := agent.NewLocalHostEnv(root, false, true)
	subProv := &scriptedProvider{
		id: "fast-sub",
		steps: []scriptedStep{
			{toolCalls: []llm.ContentPart{{Type: "tool_use", ToolCallID: "s1", ToolName: "read_file", Input: json.RawMessage(`{"path":"app.go"}`)}}},
			{text: "Found Hello() in app.go:2"},
		},
	}
	mainProv := &scriptedProvider{
		id: "main",
		steps: []scriptedStep{
			{toolCalls: []llm.ContentPart{{Type: "tool_use", ToolCallID: "m1", ToolName: "spawn_subagent", Input: json.RawMessage(`{"role":"explore","prompt":"find Hello"}`)}}},
			{text: "Subagent confirmed Hello() at app.go:2."},
		},
	}

	var sawSubStart, sawSubDone bool
	sess, err := NewSession(Options{
		SessionDir:       filepath.Join(t.TempDir(), "s"),
		CheckpointDir:    filepath.Join(t.TempDir(), "c"),
		Config:           config.DefaultNativeAgentConfig(),
		ProviderID:       "main",
		Provider:         mainProv,
		Model:            "claude-opus-4",
		SubagentProvider: subProv,
		SubagentModel:    "claude-haiku-4",
		Host:             host,
		OnEvent: func(e Event) {
			if e.Kind == EventSubagentStart {
				sawSubStart = true
			}
			if e.Kind == EventSubagentDone {
				sawSubDone = true
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	stop, err := sess.Prompt(context.Background(), "Where is Hello defined?", nil, nil)
	if err != nil || stop != acp.StopReasonEndTurn {
		t.Fatalf("Prompt = (%q, %v)", stop, err)
	}
	if !sawSubStart || !sawSubDone {
		t.Fatalf("expected subagent lifecycle events (start=%v done=%v)", sawSubStart, sawSubDone)
	}
	if len(subProv.requests) != 2 || subProv.requests[0].Model != "claude-haiku-4" {
		t.Fatalf("expected subagent routed to fast model claude-haiku-4, got %d requests", len(subProv.requests))
	}
	// Subagent must never receive edit_file or spawn_subagent tools.
	for _, ts := range subProv.requests[0].Tools {
		if ts.Name == "edit_file" || ts.Name == "write_file" || ts.Name == "spawn_subagent" {
			t.Fatalf("forbidden tool %q exposed to explore subagent", ts.Name)
		}
	}
}
