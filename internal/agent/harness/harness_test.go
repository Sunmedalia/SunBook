package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/tools"
	"sunbook/internal/config"
	"sunbook/internal/workspace"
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

// ---- Review-fix regression tests ----

type fakeTool struct {
	name string
	ro   bool
}

func (f fakeTool) Name() string            { return f.name }
func (f fakeTool) Description() string     { return f.name }
func (f fakeTool) Kind() string            { return "other" }
func (f fakeTool) ReadOnly() bool          { return f.ro }
func (f fakeTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (f fakeTool) Execute(context.Context, *tools.ExecContext, json.RawMessage) tools.ToolOutput {
	return tools.ToolOutput{Text: "fake " + f.name}
}

func newTestSession(t *testing.T, host agent.HostEnv, prov llm.Provider, cfg config.NativeAgentConfig, onEvent func(Event)) *Session {
	t.Helper()
	sess, err := NewSession(Options{
		SessionDir:    filepath.Join(t.TempDir(), "s"),
		CheckpointDir: filepath.Join(t.TempDir(), "c"),
		Config:        cfg,
		ProviderID:    "mock",
		Provider:      prov,
		Model:         "claude-sonnet-4-5",
		Host:          host,
		OnEvent:       onEvent,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	return sess
}

func TestSubagentRegistryIsStrictWhitelist(t *testing.T) {
	reg := tools.DefaultRegistry()
	reg.Register(fakeTool{name: "mcp__srv__peek", ro: true})
	reg.Register(fakeTool{name: "mcp__srv__mutate", ro: false})
	reg.Register(fakeTool{name: "custom_mutator", ro: false})

	for _, role := range []string{"explore", "review", "verify"} {
		sub := buildSubagentRegistry(reg, role)
		for _, spec := range sub.SpecsForMode("code", true) {
			switch {
			case strings.HasPrefix(spec.Name, "mcp__"),
				spec.Name == "edit_file", spec.Name == "write_file",
				spec.Name == "spawn_subagent", spec.Name == "update_plan",
				spec.Name == "custom_mutator":
				t.Fatalf("role %s: forbidden tool %q leaked into subagent registry", role, spec.Name)
			case spec.Name == "run_command" && role != "verify":
				t.Fatalf("role %s: run_command must only be available to verify", role)
			}
		}
		_, hasCmd := sub.Get("run_command")
		if role == "verify" && !hasCmd {
			t.Fatalf("verify subagent should get run_command")
		}
		if _, ok := sub.Get("read_file"); !ok {
			t.Fatalf("role %s: read_file missing", role)
		}
	}
}

func TestSubagentVerifyRejectedOutsideCodeModeOrReadOnly(t *testing.T) {
	root := t.TempDir()
	prov := &scriptedProvider{id: "mock"}
	sess := newTestSession(t, agent.NewLocalHostEnv(root, false, true), prov, config.DefaultNativeAgentConfig(), nil)
	for _, mode := range []string{"ask", "plan", "review"} {
		if _, err := sess.runSubagent(context.Background(), mode, tools.SubagentRequest{Role: "verify", Prompt: "run tests"}); err == nil {
			t.Fatalf("verify subagent must be rejected in %s mode", mode)
		}
	}
	roSess := newTestSession(t, agent.NewLocalHostEnv(root, true, true), prov, config.DefaultNativeAgentConfig(), nil)
	if _, err := roSess.runSubagent(context.Background(), "code", tools.SubagentRequest{Role: "verify", Prompt: "x"}); err == nil {
		t.Fatalf("verify subagent must be rejected on a read-only host")
	}
	if len(prov.requests) != 0 {
		t.Fatalf("rejected subagents must not call the provider, got %d requests", len(prov.requests))
	}
}

func shHook(event, tool, script string) config.AgentHookConfig {
	return config.AgentHookConfig{Event: event, MatchTool: tool, Command: "/bin/sh", Args: []string{"-c", script}}
}

func TestHookDecisionNormalizationAndFailClosed(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh unavailable")
	}
	root := t.TempDir()
	cases := []struct {
		name, event, script, want string
	}{
		{"json allow but non-zero exit denies", "PreToolUse", `echo '{"decision":"allow"}'; exit 1`, "deny"},
		{"json without decision non-zero exit denies", "PreToolUse", `echo '{"feedback":"x"}'; exit 3`, "deny"},
		{"json without decision exit 0 allows", "PreToolUse", `echo '{}'`, "allow"},
		{"uppercase deny normalized", "PreToolUse", `echo '{"decision":"DENY","reason":"nope"}'`, "deny"},
		{"mixed-case ask normalized", "PreToolUse", `echo '{"decision":" Ask "}'`, "ask"},
		{"unknown decision fails closed", "PreToolUse", `echo '{"decision":"block"}'`, "deny"},
		{"plain non-zero exit denies", "PreToolUse", `echo boom >&2; exit 2`, "deny"},
		{"post hook failure stays advisory", "PostToolUse", `echo '{"decision":"allow"}'; exit 1`, "allow"},
	}
	for _, tc := range cases {
		r := NewHookRunner(root, false, false, []config.AgentHookConfig{shHook(tc.event, "*", tc.script)})
		dec := r.RunEvent(context.Background(), tc.event, "read_file", map[string]any{})
		if dec.Decision != tc.want {
			t.Fatalf("%s: decision = %q, want %q (%+v)", tc.name, dec.Decision, tc.want, dec)
		}
	}
}

func TestPreToolUseAskRequiresHostPermissionAndSubagentHonorsHooks(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh unavailable")
	}
	for _, allow := range []bool{true, false} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("SECRET-CONTENT\n"), 0644); err != nil {
			t.Fatal(err)
		}
		host := agent.NewLocalHostEnv(root, false, false)
		var asked int
		host.PermissionFn = func(_ context.Context, req acp.RequestPermissionParams) (acp.RequestPermissionResult, error) {
			asked++
			if allow {
				return acp.SelectedPermissionResult("allow_once"), nil
			}
			return acp.SelectedPermissionResult("reject_once"), nil
		}
		cfg := config.DefaultNativeAgentConfig()
		cfg.Hooks = []config.AgentHookConfig{shHook("PreToolUse", "read_file", `echo '{"decision":"ASK","reason":"confirm read"}'`)}
		prov := &scriptedProvider{id: "mock", steps: []scriptedStep{
			{toolCalls: []llm.ContentPart{{Type: "tool_use", ToolCallID: "r1", ToolName: "read_file", Input: json.RawMessage(`{"path":"a.txt"}`)}}},
			{text: "done"},
		}}
		sess := newTestSession(t, host, prov, cfg, nil)
		if _, err := sess.Prompt(context.Background(), "read a.txt", nil, nil); err != nil {
			t.Fatal(err)
		}
		if asked != 1 {
			t.Fatalf("allow=%v: expected exactly one permission request, got %d", allow, asked)
		}
		sawContent := false
		for _, m := range prov.requests[1].Messages {
			for _, p := range m.Parts {
				if p.Type == "tool_result" && strings.Contains(p.Text, "SECRET-CONTENT") {
					sawContent = true
				}
			}
		}
		if sawContent != allow {
			t.Fatalf("allow=%v: tool executed=%v", allow, sawContent)
		}
	}

	// Subagent tool calls go through the same PreToolUse gate.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("SECRET-CONTENT\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultNativeAgentConfig()
	cfg.Hooks = []config.AgentHookConfig{shHook("PreToolUse", "read_file", `echo '{"decision":"deny","reason":"no reads"}'`)}
	subProv := &scriptedProvider{id: "sub", steps: []scriptedStep{
		{toolCalls: []llm.ContentPart{{Type: "tool_use", ToolCallID: "s1", ToolName: "read_file", Input: json.RawMessage(`{"path":"a.txt"}`)}}},
		{text: "report"},
	}}
	sess, err := NewSession(Options{
		SessionDir:       filepath.Join(t.TempDir(), "s"),
		CheckpointDir:    filepath.Join(t.TempDir(), "c"),
		Config:           cfg,
		ProviderID:       "mock",
		Provider:         &scriptedProvider{id: "main"},
		Model:            "m",
		SubagentProvider: subProv,
		SubagentModel:    "fast",
		Host:             agent.NewLocalHostEnv(root, false, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if _, err := sess.runSubagent(context.Background(), "code", tools.SubagentRequest{Role: "explore", Prompt: "read"}); err != nil {
		t.Fatal(err)
	}
	for _, m := range subProv.requests[1].Messages {
		for _, p := range m.Parts {
			if p.Type == "tool_result" && (strings.Contains(p.Text, "SECRET-CONTENT") || !strings.Contains(p.Text, "Blocked by PreToolUse hook")) {
				t.Fatalf("subagent bypassed PreToolUse deny hook: %q", p.Text)
			}
		}
	}
}

func TestSessionIDValidationAndScratchCleanupGuard(t *testing.T) {
	for _, bad := range []string{"../evil", "a/b", `a\b`, "..", ".", "x y", strings.Repeat("a", 65), "a.jsonl"} {
		if ValidSessionID(bad) {
			t.Fatalf("ValidSessionID(%q) = true", bad)
		}
		if _, err := OpenSessionStore(t.TempDir(), "/ws", bad); err == nil {
			t.Fatalf("OpenSessionStore accepted %q", bad)
		}
	}
	for _, good := range []string{"20260101-000000-abcd1234", "A_b-9", strings.Repeat("z", 64)} {
		if !ValidSessionID(good) {
			t.Fatalf("ValidSessionID(%q) = false", good)
		}
	}
	if _, err := NewSession(Options{
		SessionID:  "../../etc/passwd",
		SessionDir: t.TempDir(), CheckpointDir: t.TempDir(),
		Host: agent.NewLocalHostEnv(t.TempDir(), false, true),
	}); err == nil {
		t.Fatalf("NewSession accepted traversal session id")
	}

	base := filepath.Join(os.TempDir(), "sunbook-agent-scratch")
	if isStrictChild(base, base) || isStrictChild(base, filepath.Dir(base)) || isStrictChild(base, filepath.Join(base, "..", "x")) || isStrictChild(base, "/") {
		t.Fatalf("isStrictChild accepted a non-child path")
	}
	if !isStrictChild(base, filepath.Join(base, "sess-1")) {
		t.Fatalf("isStrictChild rejected a real child")
	}
	// Explicit ScratchDir overrides are never deleted by Close.
	keep := t.TempDir()
	sess, err := NewSession(Options{
		SessionDir: t.TempDir(), CheckpointDir: t.TempDir(), ScratchDir: keep,
		Host: agent.NewLocalHostEnv(t.TempDir(), false, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	sess.Close()
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("Close removed caller-provided scratch dir: %v", err)
	}
}

type blockingProvider struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingProvider) ID() string   { return "block" }
func (b *blockingProvider) Kind() string { return "anthropic" }
func (b *blockingProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{SupportsTools: true}
}
func (b *blockingProvider) Stream(ctx context.Context, _ llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	b.once.Do(func() { close(b.started) })
	select {
	case <-b.release:
	case <-ctx.Done():
		return llm.Usage{}, "", ctx.Err()
	}
	onEvent(llm.StreamEvent{Kind: llm.EventTextDelta, Text: "ok"})
	return llm.Usage{}, "end_turn", nil
}

func TestPromptRejectsConcurrentTurns(t *testing.T) {
	prov := &blockingProvider{started: make(chan struct{}), release: make(chan struct{})}
	sess := newTestSession(t, agent.NewLocalHostEnv(t.TempDir(), false, true), prov, config.DefaultNativeAgentConfig(), nil)
	done := make(chan error, 1)
	go func() {
		_, err := sess.Prompt(context.Background(), "first", nil, nil)
		done <- err
	}()
	<-prov.started
	if !sess.Busy() {
		t.Fatalf("expected session busy during turn")
	}
	if _, err := sess.Prompt(context.Background(), "second", nil, nil); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("concurrent Prompt err = %v, want ErrSessionBusy", err)
	}
	close(prov.release)
	if err := <-done; err != nil {
		t.Fatalf("first prompt: %v", err)
	}
	if sess.Busy() {
		t.Fatalf("session still busy after turn")
	}
}

func TestCheckpointsAreScopedPerSession(t *testing.T) {
	cpDir := t.TempDir()
	a, err := NewCheckpointStore(cpDir, "/ws", "sessA")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	host := agent.NewLocalHostEnv(root, false, true)
	f := filepath.Join(root, "x.txt")
	_ = os.WriteFile(f, []byte("v1"), 0644)
	a.BeginTurn("t1", "edit", "")
	if err := a.RecordBeforeWrite(context.Background(), host, f); err != nil {
		t.Fatal(err)
	}
	if cp, err := a.CommitTurn(); err != nil || cp == nil {
		t.Fatalf("CommitTurn = (%v, %v)", cp, err)
	}
	b, err := NewCheckpointStore(cpDir, "/ws", "sessB")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(b.List()); n != 0 {
		t.Fatalf("session B sees %d checkpoints from session A", n)
	}
	if _, _, err := b.Rewind(context.Background(), host, a.List()[0].ID, "t", nil); err == nil {
		t.Fatalf("session B must not rewind session A's checkpoint")
	}
	// Read-only hosts refuse rewind before touching files.
	if _, _, err := a.Rewind(context.Background(), agent.NewLocalHostEnv(root, true, true), "", "t", nil); err == nil {
		t.Fatalf("rewind must be refused on read-only host")
	}
	// Missing conversation node is validated before files are touched.
	_ = os.WriteFile(f, []byte("v2"), 0644)
	if _, _, err := a.Rewind(context.Background(), host, "", "t", func(string) bool { return false }); err == nil {
		t.Fatalf("rewind must fail when conversation node is missing")
	}
	if got, _ := os.ReadFile(f); string(got) != "v2" {
		t.Fatalf("file modified despite failed validation: %q", got)
	}
}

// ---- llm stream contract follow-ups (signatures, thinking blocks, invalid args, truncation) ----

type eventProvider struct {
	mu       sync.Mutex
	steps    []func(onEvent func(llm.StreamEvent)) (string, error)
	requests []llm.StreamRequest
}

func (p *eventProvider) ID() string   { return "ev" }
func (p *eventProvider) Kind() string { return "anthropic" }
func (p *eventProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{SupportsTools: true, SupportsThinking: true}
}
func (p *eventProvider) Stream(_ context.Context, req llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	i := len(p.requests) - 1
	p.mu.Unlock()
	if i >= len(p.steps) {
		return llm.Usage{}, "end_turn", nil
	}
	stop, err := p.steps[i](onEvent)
	return llm.Usage{}, stop, err
}

func textStep(text string) func(func(llm.StreamEvent)) (string, error) {
	return func(on func(llm.StreamEvent)) (string, error) {
		on(llm.StreamEvent{Kind: llm.EventTextDelta, Text: text})
		return "end_turn", nil
	}
}

func lastAssistant(t *testing.T, msgs []llm.Message) llm.Message {
	t.Helper()
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == llm.RoleAssistant {
			return msgs[i]
		}
	}
	t.Fatalf("no assistant message in %+v", msgs)
	return llm.Message{}
}

func TestThinkingBlocksAndToolUseSignatureRoundTrip(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("hi\n"), 0644)
	prov := &eventProvider{steps: []func(func(llm.StreamEvent)) (string, error){
		func(on func(llm.StreamEvent)) (string, error) {
			on(llm.StreamEvent{Kind: llm.EventThinkingDelta, Text: "t1"})
			on(llm.StreamEvent{Kind: llm.EventThinkingDelta, Signature: "LEGACY-CONCAT"})
			on(llm.StreamEvent{Kind: llm.EventThinkingBlockDone, Block: &llm.ContentPart{Type: "thinking", Text: "t1", Signature: "s1"}})
			on(llm.StreamEvent{Kind: llm.EventThinkingBlockDone, Block: &llm.ContentPart{Type: "redacted_thinking", Data: "opaque"}})
			on(llm.StreamEvent{Kind: llm.EventThinkingBlockDone, Block: &llm.ContentPart{Type: "thinking", Text: "t2", Signature: "s2"}})
			on(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: "c1", ToolName: "read_file", Args: json.RawMessage(`{"path":"a.txt"}`), Signature: "gemini-sig"})
			return "tool_use", nil
		},
		textStep("done"),
	}}
	sess := newTestSession(t, agent.NewLocalHostEnv(root, false, true), prov, config.DefaultNativeAgentConfig(), nil)
	if _, err := sess.Prompt(context.Background(), "go", nil, nil); err != nil {
		t.Fatal(err)
	}
	am := lastAssistant(t, prov.requests[1].Messages)
	want := []llm.ContentPart{
		{Type: "thinking", Text: "t1", Signature: "s1"},
		{Type: "redacted_thinking", Data: "opaque"},
		{Type: "thinking", Text: "t2", Signature: "s2"},
	}
	if len(am.Parts) != 4 {
		t.Fatalf("assistant parts = %+v", am.Parts)
	}
	for i, w := range want {
		p := am.Parts[i]
		if p.Type != w.Type || p.Text != w.Text || p.Signature != w.Signature || p.Data != w.Data {
			t.Fatalf("part %d = %+v, want %+v", i, p, w)
		}
	}
	if tu := am.Parts[3]; tu.Type != "tool_use" || tu.Signature != "gemini-sig" {
		t.Fatalf("tool_use part lost signature: %+v", tu)
	}
	raw, _ := json.Marshal(sess.Store().Nodes())
	if strings.Contains(string(raw), "LEGACY-CONCAT") {
		t.Fatalf("legacy delta signature must not be persisted")
	}

	// Subagent tool_use parts keep their signature and thinking blocks too.
	subProv := &eventProvider{steps: []func(func(llm.StreamEvent)) (string, error){
		func(on func(llm.StreamEvent)) (string, error) {
			on(llm.StreamEvent{Kind: llm.EventThinkingBlockDone, Block: &llm.ContentPart{Type: "thinking", Text: "st", Signature: "ss"}})
			on(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: "s1", ToolName: "read_file", Args: json.RawMessage(`{"path":"a.txt"}`), Signature: "sub-sig"})
			return "tool_use", nil
		},
		textStep("report"),
	}}
	sess.subagentProvider = subProv
	if _, err := sess.runSubagent(context.Background(), "code", tools.SubagentRequest{Role: "explore", Prompt: "x"}); err != nil {
		t.Fatal(err)
	}
	sm := lastAssistant(t, subProv.requests[1].Messages)
	if len(sm.Parts) != 2 || sm.Parts[0].Signature != "ss" || sm.Parts[1].Signature != "sub-sig" {
		t.Fatalf("subagent assistant parts = %+v", sm.Parts)
	}
}

func TestInvalidToolArgsAreNotExecuted(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "a.txt"), []byte("SECRET-CONTENT\n"), 0644)
	prov := &eventProvider{steps: []func(func(llm.StreamEvent)) (string, error){
		func(on func(llm.StreamEvent)) (string, error) {
			on(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: "c1", ToolName: "read_file",
				Args: json.RawMessage(`{"path":"a.txt"}`), ArgsInvalid: true, ArgsError: "tool call arguments are not valid JSON"})
			return "tool_use", nil
		},
		textStep("ok"),
	}}
	sess := newTestSession(t, agent.NewLocalHostEnv(root, false, true), prov, config.DefaultNativeAgentConfig(), nil)
	if _, err := sess.Prompt(context.Background(), "go", nil, nil); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range prov.requests[1].Messages {
		for _, p := range m.Parts {
			if p.Type == "tool_result" {
				found = true
				if !p.IsError || strings.Contains(p.Text, "SECRET-CONTENT") || !strings.Contains(p.Text, "not valid JSON") || !strings.Contains(p.Text, "NOT executed") {
					t.Fatalf("invalid-args call must not execute and must explain: %+v", p)
				}
			}
		}
	}
	if !found {
		t.Fatalf("no tool_result for invalid-args call")
	}
}

func TestTruncatedStreamDiscardsPartialAndRetries(t *testing.T) {
	old := streamRetryBackoff
	streamRetryBackoff = 0
	defer func() { streamRetryBackoff = old }()
	truncated := func(on func(llm.StreamEvent)) (string, error) {
		on(llm.StreamEvent{Kind: llm.EventTextDelta, Text: "PARTIAL-GARBAGE"})
		on(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: "x", ToolName: "read_file", Args: json.RawMessage(`{"path":"a"}`)})
		return "", &llm.APIError{Provider: "ev", Message: "truncated", Kind: llm.ErrStreamTruncated}
	}

	var notices int
	prov := &eventProvider{steps: []func(func(llm.StreamEvent)) (string, error){truncated, truncated, textStep("complete answer")}}
	sess := newTestSession(t, agent.NewLocalHostEnv(t.TempDir(), false, true), prov, config.DefaultNativeAgentConfig(), func(e Event) {
		if e.Kind == EventSystemNotice && strings.Contains(e.Text, "retrying") {
			notices++
		}
	})
	stop, err := sess.Prompt(context.Background(), "go", nil, nil)
	if err != nil || stop != acp.StopReasonEndTurn {
		t.Fatalf("Prompt = (%q, %v)", stop, err)
	}
	if notices != 2 || len(prov.requests) != 3 {
		t.Fatalf("notices=%d requests=%d, want 2 retries", notices, len(prov.requests))
	}
	raw, _ := json.Marshal(sess.Store().Nodes())
	if strings.Contains(string(raw), "PARTIAL-GARBAGE") || strings.Contains(string(raw), `"toolCallId":"x"`) {
		t.Fatalf("partial output of truncated step was persisted")
	}

	// Retries are bounded: the third consecutive truncation fails the turn.
	prov2 := &eventProvider{steps: []func(func(llm.StreamEvent)) (string, error){truncated, truncated, truncated, textStep("never")}}
	sess2 := newTestSession(t, agent.NewLocalHostEnv(t.TempDir(), false, true), prov2, config.DefaultNativeAgentConfig(), nil)
	if _, err := sess2.Prompt(context.Background(), "go", nil, nil); !errors.Is(err, llm.ErrStreamTruncated) {
		t.Fatalf("expected ErrStreamTruncated after bounded retries, got %v", err)
	}
	if len(prov2.requests) != 3 {
		t.Fatalf("expected 3 attempts, got %d", len(prov2.requests))
	}
}

func TestHarnessLoadSkillSlashCommandAndSessionLifecycle(t *testing.T) {
	ws := t.TempDir()
	cfgDir := t.TempDir()
	sessDir := t.TempDir()
	cpDir := t.TempDir()

	// Create a user-global skill (outside workspace root!) to confirm load_skill can read it safely.
	userSkillDir := filepath.Join(cfgDir, "skills", "deploy-check")
	if err := os.MkdirAll(userSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userSkillDir, "SKILL.md"), []byte(`---
name: deploy-check
description: Verify deployment checklist
---
Always verify migrations and smoke tests before deploying.
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		sawThinkDone bool
		sawToolArgs  bool
	)
	prov := &eventProvider{
		steps: []func(func(llm.StreamEvent)) (string, error){
			func(on func(llm.StreamEvent)) (string, error) {
				on(llm.StreamEvent{Kind: llm.EventThinkingDelta, Text: "Checking deploy-check skill"})
				on(llm.StreamEvent{Kind: llm.EventThinkingBlockDone, Block: &llm.ContentPart{Type: "thinking", Text: "Checking deploy-check skill"}})
				on(llm.StreamEvent{Kind: llm.EventToolCallStart, ToolCallID: "sk1", ToolName: "load_skill"})
				on(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: "sk1", ToolName: "load_skill", Args: json.RawMessage(`{"name":"deploy-check"}`)})
				return "tool_use", nil
			},
			textStep("Checklist verified."),
			textStep("Direct slash skill executed."),
		},
	}

	sess, err := NewSession(Options{
		WorkspaceKey:  ws,
		SessionDir:    sessDir,
		CheckpointDir: cpDir,
		ConfigDir:     cfgDir,
		HomeDir:       t.TempDir(),
		Config:        config.DefaultNativeAgentConfig(),
		ProviderID:    "anthropic",
		Provider:      prov,
		Model:         "claude-sonnet-4-5",
		Host:          agent.NewLocalHostEnv(ws, false, true),
		OnEvent: func(ev Event) {
			if ev.Kind == EventThinkingDone {
				sawThinkDone = true
			}
			if ev.Kind == EventToolDone && ev.ToolName == "load_skill" && strings.Contains(string(ev.RawInput), "deploy-check") {
				sawToolArgs = true
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	if _, err := sess.Prompt(context.Background(), "help deploy", nil, nil); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	if !sawThinkDone || !sawToolArgs {
		t.Fatalf("expected thinkingDone=%v and toolArgs=%v", sawThinkDone, sawToolArgs)
	}
	// Verify second step received the loaded skill body via tool_result.
	sawLoaded := false
	for _, m := range prov.requests[1].Messages {
		for _, p := range m.Parts {
			if p.Type == "tool_result" && strings.Contains(p.Text, "Always verify migrations") {
				sawLoaded = true
			}
		}
	}
	if !sawLoaded {
		t.Fatal("expected load_skill tool_result to contain global SKILL.md body")
	}

	// Direct /deploy-check slash invocation injects <active_skill>.
	if _, err := sess.Prompt(context.Background(), "/deploy-check check staging", nil, nil); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	lastReq := prov.requests[len(prov.requests)-1]
	lastUser := lastReq.Messages[len(lastReq.Messages)-1]
	if len(lastUser.Parts) == 0 || !strings.Contains(lastUser.Parts[len(lastUser.Parts)-1].Text, `<active_skill name="deploy-check"`) {
		t.Fatalf("expected /deploy-check to inject active_skill block, got %+v", lastUser.Parts)
	}

	// Rename, preview, and delete session lifecycle.
	sid := sess.SessionID()
	if err := RenameSession(sessDir, ws, sid, "Staging Deployment Audit"); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	sum, preview, err := LoadSessionPreview(sessDir, ws, sid, 20)
	if err != nil {
		t.Fatalf("LoadSessionPreview: %v", err)
	}
	if sum.Title != "Staging Deployment Audit" || !sum.CustomTitle || sum.TurnCount < 2 {
		t.Fatalf("unexpected summary after rename: %+v", sum)
	}
	if len(preview) < 3 {
		t.Fatalf("expected preview entries for user/thinking/tool/assistant, got %+v", preview)
	}
	if err := DeleteSession(sessDir, ws, sid, cpDir); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	exists, err := SessionExists(sessDir, ws, sid)
	if err != nil || exists {
		t.Fatalf("expected session deleted, exists=%v err=%v", exists, err)
	}
}

func TestDeleteSessionRemovesCheckpointIndexAndPropagatesError(t *testing.T) {
	ws := t.TempDir()
	targetFile := filepath.Join(ws, "hello.txt")
	_ = os.WriteFile(targetFile, []byte("before\n"), 0o644)
	host := agent.NewLocalHostEnv(ws, false, true)

	// 1. Explicit checkpointDir: real CheckpointStore creates <cpDir>/<wsHash>/sessions/<sid>.json.
	t.Run("explicit_checkpoint_dir", func(t *testing.T) {
		sessDir := t.TempDir()
		cpDir := t.TempDir()
		st, err := OpenSessionStore(sessDir, ws, "sess-del-explicit")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = st.Append(SessionNode{Kind: NodeMessage, Message: &llm.Message{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: "text", Text: "hi"}}}})
		cp, err := NewCheckpointStore(cpDir, ws, st.SessionID())
		if err != nil {
			t.Fatal(err)
		}
		cp.BeginTurn("t1", "edit", "")
		if err := cp.RecordBeforeWrite(context.Background(), host, targetFile); err != nil {
			t.Fatal(err)
		}
		if _, err := cp.CommitTurn(); err != nil {
			t.Fatal(err)
		}
		cpIndex := checkpointSessionIndexPath(cpDir, ws, st.SessionID())
		if _, err := os.Stat(cpIndex); err != nil {
			t.Fatalf("expected checkpoint index on disk at %s: %v", cpIndex, err)
		}

		if err := DeleteSession(sessDir, ws, st.SessionID(), cpDir); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		if _, err := os.Stat(cpIndex); !os.IsNotExist(err) {
			t.Fatalf("expected checkpoint index %s removed, stat err=%v", cpIndex, err)
		}
		if exists, _ := SessionExists(sessDir, ws, st.SessionID()); exists {
			t.Fatal("expected session jsonl removed")
		}
	})

	// 2. Empty checkpointDir uses os.UserCacheDir() — verify default path matches NewCheckpointStore.
	t.Run("default_cache_dir", func(t *testing.T) {
		cacheRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cacheRoot)
		t.Setenv("HOME", cacheRoot)
		t.Setenv("LocalAppData", cacheRoot)

		sessDir := t.TempDir()
		st, err := OpenSessionStore(sessDir, ws, "sess-del-default")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = st.Append(SessionNode{Kind: NodeMessage, Message: &llm.Message{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: "text", Text: "hi"}}}})
		cp, err := NewCheckpointStore("", ws, st.SessionID())
		if err != nil {
			t.Fatal(err)
		}
		cp.BeginTurn("t1", "edit", "")
		if err := cp.RecordBeforeWrite(context.Background(), host, targetFile); err != nil {
			t.Fatal(err)
		}
		if _, err := cp.CommitTurn(); err != nil {
			t.Fatal(err)
		}
		cpIndex := checkpointSessionIndexPath("", ws, st.SessionID())
		if _, err := os.Stat(cpIndex); err != nil {
			t.Fatalf("expected default checkpoint index at %s: %v", cpIndex, err)
		}
		if err := DeleteSession(sessDir, ws, st.SessionID(), ""); err != nil {
			t.Fatalf("DeleteSession default cache: %v", err)
		}
		if _, err := os.Stat(cpIndex); !os.IsNotExist(err) {
			t.Fatalf("expected default checkpoint index %s removed, stat err=%v", cpIndex, err)
		}
	})

	// 3. Removal error on checkpoint index must be returned (not swallowed) so UI can alert user.
	t.Run("delete_error_propagated", func(t *testing.T) {
		sessDir := t.TempDir()
		cpDir := t.TempDir()
		st, err := OpenSessionStore(sessDir, ws, "sess-del-fail")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = st.Append(SessionNode{Kind: NodeMessage, Message: &llm.Message{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: "text", Text: "hi"}}}})
		cpIndex := checkpointSessionIndexPath(cpDir, ws, st.SessionID())
		// Make cpIndex a non-empty directory so os.Remove deterministically fails across OSes/root.
		if err := os.MkdirAll(filepath.Join(cpIndex, "blocker"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := DeleteSession(sessDir, ws, st.SessionID(), cpDir); err == nil {
			t.Fatal("expected DeleteSession to return error when checkpoint index cannot be removed")
		}
		// Session file stays intact when checkpoint removal fails first, avoiding silent partial state.
		if exists, _ := SessionExists(sessDir, ws, st.SessionID()); !exists {
			t.Fatal("expected session file to remain when checkpoint deletion failed")
		}
	})
}

type harnessRoundTripper func(*http.Request) (*http.Response, error)

func (fn harnessRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestHarnessMCPPromptPreservesMixedCaseServerAndPrompt(t *testing.T) {
	var (
		mu             sync.Mutex
		gotPromptNames []string
		gotArgs        []map[string]string
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string            `json:"name"`
				Arguments map[string]string `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		reply := func(res any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
		}
		switch req.Method {
		case "initialize":
			reply(map[string]any{
				"protocolVersion": "2025-03-26",
				"serverInfo":      map[string]any{"name": "MixedCaseMCP", "version": "1.0"},
				"capabilities":    map[string]any{"prompts": map[string]any{}},
			})
		case "prompts/list":
			reply(map[string]any{
				"prompts": []map[string]any{{"name": "SummarizePR", "description": "Summarize pull request"}},
			})
		case "prompts/get":
			mu.Lock()
			gotPromptNames = append(gotPromptNames, req.Params.Name)
			gotArgs = append(gotArgs, req.Params.Arguments)
			mu.Unlock()
			if req.Params.Name != "SummarizePR" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"error": map[string]any{"code": -32602, "message": "unknown prompt " + req.Params.Name},
				})
				return
			}
			reply(map[string]any{
				"messages": []map[string]any{
					{"role": "user", "content": map[string]any{"type": "text", "text": "Review PR #" + req.Params.Arguments["pr"]}},
				},
			})
		default:
			reply(map[string]any{})
		}
	})

	ws := t.TempDir()
	cfg := config.DefaultNativeAgentConfig()
	cfg.MCPServers = map[string]config.MCPServerConfig{
		"GitHubMCP": {Transport: "http", URL: "https://mixedcase.local/rpc"},
	}
	prov := &eventProvider{steps: []func(func(llm.StreamEvent)) (string, error){
		textStep("summary 1"),
		textStep("summary 2"),
	}}
	sess, err := NewSession(Options{
		WorkspaceKey:  ws,
		SessionDir:    t.TempDir(),
		CheckpointDir: t.TempDir(),
		ConfigDir:     t.TempDir(),
		HomeDir:       t.TempDir(),
		Config:        cfg,
		ProviderID:    "anthropic",
		Provider:      prov,
		Model:         "claude-sonnet-4-5",
		Host:          agent.NewLocalHostEnv(ws, false, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	sess.SetMCPHTTPTransport(harnessRoundTripper(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec.Result(), nil
	}))
	sess.ConnectMCPServers(context.Background())

	// Invoke with exact mixed-case server & prompt name, and with uppercase /MCP: prefix.
	for _, cmd := range []string{"/mcp:GitHubMCP:SummarizePR pr=54", "/MCP:GitHubMCP:SummarizePR pr=55"} {
		if _, err := sess.Prompt(context.Background(), cmd, nil, nil); err != nil {
			t.Fatalf("Prompt(%q): %v", cmd, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gotPromptNames) != 2 || gotPromptNames[0] != "SummarizePR" || gotPromptNames[1] != "SummarizePR" {
		t.Fatalf("expected exact mixed-case prompt name SummarizePR twice, got %v", gotPromptNames)
	}
	if gotArgs[0]["pr"] != "54" || gotArgs[1]["pr"] != "55" {
		t.Fatalf("unexpected prompt args: %+v", gotArgs)
	}
	lastUser := prov.requests[len(prov.requests)-1].Messages
	if !strings.Contains(lastUser[len(lastUser)-1].Parts[0].Text, "Review PR #55") {
		t.Fatalf("expected expanded MCP prompt in LLM request, got %+v", lastUser)
	}
}

func TestHarnessSkillDisableModelInvocationEnforced(t *testing.T) {
	ws := t.TempDir()
	skillDir := filepath.Join(ws, ".sunbook", "skills", "release-prod")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(`---
name: release-prod
description: Production release runbook
disable-model-invocation: true
---
SENSITIVE-RELEASE-INSTRUCTIONS: Only run after explicit human sign-off.
`), 0o644); err != nil {
		t.Fatal(err)
	}

	prov := &eventProvider{steps: []func(func(llm.StreamEvent)) (string, error){
		// Turn 1: model tries to autonomously invoke load_skill on a disable-model-invocation skill.
		func(on func(llm.StreamEvent)) (string, error) {
			on(llm.StreamEvent{Kind: llm.EventToolCallStart, ToolCallID: "sk-deny", ToolName: "load_skill"})
			on(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: "sk-deny", ToolName: "load_skill", Args: json.RawMessage(`{"name":"release-prod"}`)})
			return "tool_use", nil
		},
		textStep("Cannot load autonomously."),
		// Turn 2: user explicitly runs /skill release-prod.
		textStep("Explicit /skill loaded."),
		// Turn 3: user explicitly runs /release-prod.
		textStep("Explicit /release-prod loaded."),
	}}

	sess, err := NewSession(Options{
		WorkspaceKey:  ws,
		SessionDir:    t.TempDir(),
		CheckpointDir: t.TempDir(),
		ConfigDir:     t.TempDir(),
		HomeDir:       t.TempDir(),
		Config:        config.DefaultNativeAgentConfig(),
		ProviderID:    "anthropic",
		Provider:      prov,
		Model:         "claude-sonnet-4-5",
		Host:          agent.NewLocalHostEnv(ws, false, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	// 1. Model tool call must be blocked.
	if _, err := sess.Prompt(context.Background(), "ship prod", nil, nil); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	sawBlockedErr := false
	for _, m := range prov.requests[1].Messages {
		for _, p := range m.Parts {
			if p.Type == "tool_result" && p.ToolCallID == "sk-deny" {
				if !p.IsError || !strings.Contains(p.Text, "disables model invocation") || strings.Contains(p.Text, "SENSITIVE-RELEASE-INSTRUCTIONS") {
					t.Fatalf("expected model load_skill blocked without leaking body, got %+v", p)
				}
				sawBlockedErr = true
			}
		}
	}
	if !sawBlockedErr {
		t.Fatal("missing tool_result for blocked load_skill call")
	}

	// 2. Explicit user /skill release-prod must succeed and inject skill instructions.
	if _, err := sess.Prompt(context.Background(), "/skill release-prod check tag", nil, nil); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	req2 := prov.requests[2].Messages
	if !strings.Contains(req2[len(req2)-1].Parts[0].Text, "SENSITIVE-RELEASE-INSTRUCTIONS") {
		t.Fatalf("expected explicit /skill to inject body, got %+v", req2[len(req2)-1].Parts)
	}

	// 3. Explicit user /release-prod must also succeed.
	if _, err := sess.Prompt(context.Background(), "/release-prod verify", nil, nil); err != nil {
		t.Fatalf("Prompt 3: %v", err)
	}
	req3 := prov.requests[3].Messages
	if !strings.Contains(req3[len(req3)-1].Parts[0].Text, "SENSITIVE-RELEASE-INSTRUCTIONS") {
		t.Fatalf("expected explicit /release-prod to inject body, got %+v", req3[len(req3)-1].Parts)
	}
}

type blockingPreviewBackend struct {
	workspace.Backend
	entered   chan struct{}
	release   chan struct{}
	blockOnce atomic.Bool
	ignoreCtx bool
}

func (b *blockingPreviewBackend) ReadPreview(ctx context.Context, path string, maxBytes int64) (workspace.PreviewData, error) {
	if b.blockOnce.CompareAndSwap(false, true) {
		close(b.entered)
		if b.ignoreCtx {
			<-b.release
		} else {
			select {
			case <-b.release:
			case <-ctx.Done():
				return workspace.PreviewData{}, ctx.Err()
			}
		}
	}
	return b.Backend.ReadPreview(ctx, path, maxBytes)
}

type hostWithCustomBackend struct {
	*agent.LocalHostEnv
	backend workspace.Backend
}

func (h *hostWithCustomBackend) Backend() workspace.Backend { return h.backend }

func TestHarnessStaleMCPReconcileAndStartupNeverOverwriteNewerConfig(t *testing.T) {
	mockMCPHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var res any
		switch req.Method {
		case "initialize":
			res = map[string]any{
				"protocolVersion": "2025-03-26",
				"serverInfo":      map[string]any{"name": "order-mcp", "version": "1.0"},
				"capabilities":    map[string]any{"tools": map[string]any{}},
			}
		case "tools/list":
			res = map[string]any{"tools": []any{}}
		default:
			res = map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
	})
	rt := harnessRoundTripper(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		mockMCPHandler.ServeHTTP(rec, r)
		return rec.Result(), nil
	})

	t.Run("slow_first_reconcile_cannot_overwrite_newer_disable_or_delete", func(t *testing.T) {
		ws := t.TempDir()
		be := &blockingPreviewBackend{
			Backend: workspace.NewLocalBackend(),
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		host := &hostWithCustomBackend{
			LocalHostEnv: agent.NewLocalHostEnv(ws, false, true),
			backend:      be,
		}
		cfgEnabled := config.DefaultNativeAgentConfig()
		cfgEnabled.MCPServers = map[string]config.MCPServerConfig{
			"srv": {Transport: "http", URL: "https://order.local/rpc"},
		}
		cfgDisabled := config.DefaultNativeAgentConfig()
		cfgDisabled.MCPServers = map[string]config.MCPServerConfig{
			"srv": {Transport: "http", URL: "https://order.local/rpc", Disabled: true},
		}

		sess, err := NewSession(Options{
			WorkspaceKey:        ws,
			SessionDir:          t.TempDir(),
			CheckpointDir:       t.TempDir(),
			ConfigDir:           t.TempDir(),
			HomeDir:             t.TempDir(),
			Config:              cfgEnabled,
			WorkspaceMCPTrusted: true,
			ProviderID:          "anthropic",
			Provider:            &eventProvider{},
			Model:               "claude-sonnet-4-5",
			Host:                host,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close()
		sess.SetMCPHTTPTransport(rt)

		// Save #1 (enabled) blocks during workspace ReadPreview.
		rev1 := sess.AllocateMCPRevision()
		done1 := make(chan bool, 1)
		go func() {
			_, applied := sess.ReconcileMCPServersWithRevision(context.Background(), rev1, cfgEnabled, nil)
			done1 <- applied
		}()
		<-be.entered

		// Save #2 (disabled) completes quickly while Save #1 is still blocked in discovery.
		rev2 := sess.AllocateMCPRevision()
		if _, applied := sess.ReconcileMCPServersWithRevision(context.Background(), rev2, cfgDisabled, nil); !applied {
			t.Fatal("expected newer rev2 reconcile applied")
		}
		snaps := sess.MCPStatus()
		if len(snaps) != 1 || snaps[0].State != tools.MCPStateDisabled {
			t.Fatalf("expected disabled after rev2, got %+v", snaps)
		}

		// Release Save #1's blocked ReadPreview; it must NOT revert rev2 back to enabled/connected.
		close(be.release)
		if applied1 := <-done1; applied1 {
			t.Fatal("expected stale rev1 reconcile to be rejected")
		}
		snaps = sess.MCPStatus()
		if len(snaps) != 1 || snaps[0].State != tools.MCPStateDisabled {
			t.Fatalf("stale rev1 overwrote newer rev2 state: %+v", snaps)
		}
	})

	t.Run("slow_startup_discovery_cannot_overwrite_newer_delete", func(t *testing.T) {
		ws := t.TempDir()
		be := &blockingPreviewBackend{
			Backend: workspace.NewLocalBackend(),
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		host := &hostWithCustomBackend{
			LocalHostEnv: agent.NewLocalHostEnv(ws, false, true),
			backend:      be,
		}
		cfgInitial := config.DefaultNativeAgentConfig()
		cfgInitial.MCPServers = map[string]config.MCPServerConfig{
			"srv": {Transport: "http", URL: "https://order.local/rpc"},
		}
		cfgRemoved := config.DefaultNativeAgentConfig()
		cfgRemoved.MCPServers = map[string]config.MCPServerConfig{}

		sess, err := NewSession(Options{
			WorkspaceKey:        ws,
			SessionDir:          t.TempDir(),
			CheckpointDir:       t.TempDir(),
			ConfigDir:           t.TempDir(),
			HomeDir:             t.TempDir(),
			Config:              cfgInitial,
			WorkspaceMCPTrusted: true,
			ProviderID:          "anthropic",
			Provider:            &eventProvider{},
			Model:               "claude-sonnet-4-5",
			Host:                host,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close()
		sess.SetMCPHTTPTransport(rt)

		initRev := sess.AllocateMCPRevision()
		doneInit := make(chan bool, 1)
		go func() {
			_, applied := sess.ConnectMCPServersWithRevision(context.Background(), initRev)
			doneInit <- applied
		}()
		<-be.entered

		// User deletes server before startup discovery finishes.
		rev2 := sess.AllocateMCPRevision()
		if _, applied := sess.ReconcileMCPServersWithRevision(context.Background(), rev2, cfgRemoved, nil); !applied {
			t.Fatal("expected delete reconcile applied")
		}

		close(be.release)
		if applied := <-doneInit; applied {
			t.Fatal("expected stale startup connect to be rejected")
		}
		if snaps := sess.MCPStatus(); len(snaps) != 0 {
			t.Fatalf("stale startup discovery resurrected removed server: %+v", snaps)
		}
	})
}

func TestHarnessSessionCloseAndCancelDiscardInFlightMCPDiscovery(t *testing.T) {
	t.Run("close_during_blocked_discovery_does_not_repopulate_disabled_global", func(t *testing.T) {
		ws := t.TempDir()
		be := &blockingPreviewBackend{
			Backend:   workspace.NewLocalBackend(),
			entered:   make(chan struct{}),
			release:   make(chan struct{}),
			ignoreCtx: true, // force post-CloseAll return to verify lifecycle check
		}
		host := &hostWithCustomBackend{
			LocalHostEnv: agent.NewLocalHostEnv(ws, false, true),
			backend:      be,
		}
		cfg := config.DefaultNativeAgentConfig()
		cfg.MCPServers = map[string]config.MCPServerConfig{
			"disabled-srv": {Transport: "http", URL: "https://disabled.local/rpc", Disabled: true},
		}
		var postCloseEvents atomic.Int32
		var closedFlag atomic.Bool
		sess, err := NewSession(Options{
			WorkspaceKey:        ws,
			SessionDir:          t.TempDir(),
			CheckpointDir:       t.TempDir(),
			ConfigDir:           t.TempDir(),
			HomeDir:             t.TempDir(),
			Config:              cfg,
			WorkspaceMCPTrusted: true,
			ProviderID:          "anthropic",
			Provider:            &eventProvider{},
			Model:               "claude-sonnet-4-5",
			Host:                host,
			OnEvent: func(ev Event) {
				if closedFlag.Load() && ev.Kind == EventMCPStatusChanged {
					postCloseEvents.Add(1)
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		done := make(chan struct{})
		go func() {
			sess.ConnectMCPServers(context.Background())
			close(done)
		}()
		<-be.entered

		// Close session completely while discovery is blocked.
		sess.Close()
		closedFlag.Store(true)
		close(be.release)
		<-done

		if snaps := sess.MCPStatus(); len(snaps) != 0 {
			t.Fatalf("expected MCPStatus empty after Session.Close, got %+v", snaps)
		}
		if n := postCloseEvents.Load(); n != 0 {
			t.Fatalf("expected 0 EventMCPStatusChanged after Close, got %d", n)
		}
	})

	t.Run("cancelled_context_during_discovery_discards_merge", func(t *testing.T) {
		ws := t.TempDir()
		be := &blockingPreviewBackend{
			Backend: workspace.NewLocalBackend(),
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		host := &hostWithCustomBackend{
			LocalHostEnv: agent.NewLocalHostEnv(ws, false, true),
			backend:      be,
		}
		cfg := config.DefaultNativeAgentConfig()
		cfg.MCPServers = map[string]config.MCPServerConfig{
			"disabled-srv": {Transport: "http", URL: "https://disabled.local/rpc", Disabled: true},
		}
		sess, err := NewSession(Options{
			WorkspaceKey:        ws,
			SessionDir:          t.TempDir(),
			CheckpointDir:       t.TempDir(),
			ConfigDir:           t.TempDir(),
			HomeDir:             t.TempDir(),
			Config:              config.DefaultNativeAgentConfig(),
			WorkspaceMCPTrusted: true,
			ProviderID:          "anthropic",
			Provider:            &eventProvider{},
			Model:               "claude-sonnet-4-5",
			Host:                host,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close()

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan bool, 1)
		go func() {
			rev := sess.AllocateMCPRevision()
			_, applied := sess.ReconcileMCPServersWithRevision(ctx, rev, cfg, nil)
			done <- applied
		}()
		<-be.entered
		cancel()
		close(be.release)
		if applied := <-done; applied {
			t.Fatal("expected cancelled reconcile not applied")
		}
		if snaps := sess.MCPStatus(); len(snaps) != 0 {
			t.Fatalf("expected cancelled discovery not to populate MCPStatus, got %+v", snaps)
		}
	})
}

func TestHarnessPromptPrefixStabilityAcrossFocusChangesAndMultiStepReads(t *testing.T) {
	ws := t.TempDir()
	bigA := strings.Repeat("func alpha() {}\n", 150) // > 2048 bytes so old MicroCompact would have mutated it!
	bigB := strings.Repeat("func beta() {}\n", 150)
	_ = os.WriteFile(filepath.Join(ws, "a.go"), []byte("package demo\n"+bigA), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "b.go"), []byte("package demo\n"+bigB), 0o644)

	host := agent.NewLocalHostEnv(ws, false, true)
	var steps []scriptedStep
	for i := 0; i < 6; i++ {
		steps = append(steps, scriptedStep{
			toolCalls: []llm.ContentPart{{
				Type:       "tool_use",
				ToolCallID: fmt.Sprintf("r-%d", i),
				ToolName:   "read_file",
				// Distinct windows: identical no-progress re-reads would (correctly) trip the loop guardrail.
				Input: json.RawMessage(fmt.Sprintf(`{"path":"a.go","start_line":%d}`, i+1)),
			}},
		})
	}
	steps = append(steps, scriptedStep{text: "Turn 1 done."})
	steps = append(steps, scriptedStep{text: "Turn 2 done."})
	prov := &scriptedProvider{id: "anthropic", steps: steps}

	cfg := config.DefaultNativeAgentConfig()
	sess := newTestSession(t, host, prov, cfg, nil)

	if _, err := sess.Prompt(context.Background(), "Inspect a.go repeatedly", nil, []string{filepath.Join(ws, "a.go")}); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.Prompt(context.Background(), "Now follow up while focused on b.go", nil, []string{filepath.Join(ws, "b.go")}); err != nil {
		t.Fatal(err)
	}
	if len(prov.requests) < 8 {
		t.Fatalf("expected >=8 requests, got %d", len(prov.requests))
	}
	// Static system prefix (Section 0 + Section 1 with pinned RepoMap) must remain byte-identical across ALL steps and turns.
	refSys0 := prov.requests[0].SystemSections[0].Text
	refSys1 := prov.requests[0].SystemSections[1].Text
	if prov.requests[0].SystemSections[0].CachePoint || !prov.requests[0].SystemSections[1].CachePoint {
		t.Fatalf("expected single cache point on section 1, got %+v", prov.requests[0].SystemSections)
	}
	for i, req := range prov.requests[1:] {
		if req.SystemSections[0].Text != refSys0 || req.SystemSections[1].Text != refSys1 {
			t.Fatalf("request %d mutated static system prefix; breaks KV cache", i+1)
		}
	}
	// Early tool_result message (index 2) must stay byte-identical across steps while well below context budget.
	refToolMsg := prov.requests[1].Messages[2].Parts[0].Text
	lastReq := prov.requests[len(prov.requests)-1]
	if lastReq.Messages[2].Parts[0].Text != refToolMsg {
		t.Fatalf("early tool_result mutated prematurely before context pressure; breaks KV cache")
	}
}

func TestHarnessTailPreservingAutoCompactFallbackAndContextSlashCommand(t *testing.T) {
	ws := t.TempDir()
	host := agent.NewLocalHostEnv(ws, false, true)

	// Configure a small explicit context window (10000) so proactive AutoCompact triggers cleanly.
	cfg := config.DefaultNativeAgentConfig()
	cfg.ContextWindow = 10000
	cfg.MaxOutputTokens = 2048
	cfg.CompactionThreshold = 0.50
	noRepoMap := false
	cfg.EnableRepoMap = &noRepoMap

	prov := &scriptedProvider{
		id: "mock",
		steps: []scriptedStep{
			{text: strings.Repeat("assistant response alpha ", 400)},
			{text: strings.Repeat("assistant response beta ", 400)},
			// Turn 3 triggers Stage-2 AutoCompact: make the LLM compaction call fail so extractive fallback kicks in!
			{err: errors.New("temporary compaction network hiccup")},
			{text: "Continued seamlessly after extractive fallback!"},
		},
	}
	var sawCompacted bool
	sess := newTestSession(t, host, prov, cfg, func(ev Event) {
		if ev.Kind == EventCompacted {
			sawCompacted = true
		}
	})

	if _, err := sess.Prompt(context.Background(), "Goal: refactor parser "+strings.Repeat("x", 4000), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.Prompt(context.Background(), "Step 2 details "+strings.Repeat("y", 4000), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.Prompt(context.Background(), "Step 3 final question", nil, nil); err != nil {
		t.Fatalf("Turn 3 should succeed via fallback compaction: %v", err)
	}
	if !sawCompacted {
		t.Fatalf("expected EventCompacted to fire")
	}
	msgs := sess.Store().ActiveMessages()
	if len(msgs) < 2 || !strings.Contains(msgs[0].Parts[0].Text, "Compacted Session Context Handoff") {
		t.Fatalf("expected compacted handoff + preserved recent tail, got %d msgs: %+v", len(msgs), msgs)
	}
	// Verify current user turn ("Step 3 final question") was preserved verbatim after compaction!
	foundStep3 := false
	for _, m := range msgs {
		for _, p := range m.Parts {
			if strings.Contains(p.Text, "Step 3 final question") {
				foundStep3 = true
			}
		}
	}
	if !foundStep3 {
		t.Fatalf("expected preserved tail to retain Step 3 user prompt, got %+v", msgs)
	}

	// Verify /context command updates live session context window.
	if _, err := sess.Prompt(context.Background(), "/context 400k", nil, nil); err != nil {
		t.Fatalf("/context 400k failed: %v", err)
	}
	_, _, win := sess.Telemetry()
	if win != 400000 {
		t.Fatalf("expected context window 400000 after /context 400k, got %d", win)
	}

	// Verify /code legacy alias switches to auto and /bypass switches to bypass.
	if _, err := sess.Prompt(context.Background(), "/plan", nil, nil); err != nil {
		t.Fatal(err)
	}
	if sess.Mode() != "plan" {
		t.Fatalf("mode = %q, want plan", sess.Mode())
	}
	if _, err := sess.Prompt(context.Background(), "/code", nil, nil); err != nil {
		t.Fatal(err)
	}
	if sess.Mode() != "auto" {
		t.Fatalf("legacy /code should switch to auto, got %q", sess.Mode())
	}
	if _, err := sess.Prompt(context.Background(), "/bypass", nil, nil); err != nil {
		t.Fatal(err)
	}
	if sess.Mode() != "bypass" {
		t.Fatalf("mode = %q, want bypass", sess.Mode())
	}
}

func TestHarnessBypassModeSkipsPreToolUseAskHookAndRefusesReadOnly(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "note.txt"), []byte("hello\n"), 0o644)

	// Read-only host must reject bypass mode.
	roHost := agent.NewLocalHostEnv(ws, true, true)
	roSess := newTestSession(t, roHost, &scriptedProvider{id: "mock"}, config.DefaultNativeAgentConfig(), nil)
	if err := roSess.SetMode("bypass"); err == nil {
		t.Fatal("read-only workspace must reject bypass mode")
	}

	// Writable host in bypass mode skips hook "ask" confirmation without calling PermissionFn.
	host := agent.NewLocalHostEnv(ws, false, false)
	permCalled := 0
	host.PermissionFn = func(_ context.Context, _ acp.RequestPermissionParams) (acp.RequestPermissionResult, error) {
		permCalled++
		return acp.SelectedPermissionResult("reject_once"), nil
	}
	cfg := config.DefaultNativeAgentConfig()
	cfg.DefaultMode = "bypass"
	cfg.Hooks = []config.AgentHookConfig{{
		Event:     "PreToolUse",
		MatchTool: "read_file",
		Command:   "/bin/sh",
		Args:      []string{"-c", `printf '{"decision":"ask","reason":"needs review"}'`},
	}}
	prov := &scriptedProvider{
		id: "mock",
		steps: []scriptedStep{
			{toolCalls: []llm.ContentPart{{Type: "tool_use", ToolCallID: "r1", ToolName: "read_file", Input: json.RawMessage(`{"path":"note.txt"}`)}}},
			{text: "Read succeeded in bypass mode."},
		},
	}
	sess := newTestSession(t, host, prov, cfg, nil)
	if _, err := sess.Prompt(context.Background(), "read note.txt", nil, nil); err != nil {
		t.Fatal(err)
	}
	if permCalled != 0 {
		t.Fatalf("bypass mode should skip PreToolUse ask confirmation, permCalled=%d", permCalled)
	}
}

func TestHarnessConcurrentUpdateRuntimeConfigNoRace(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "b.go"), []byte("package b\n"), 0o644)

	host := agent.NewLocalHostEnv(ws, false, true)
	cfg := config.DefaultNativeAgentConfig()
	noRepo := false
	cfg.EnableRepoMap = &noRepo

	prov := &scriptedProvider{
		id: "mock",
		steps: []scriptedStep{
			{toolCalls: []llm.ContentPart{
				{Type: "tool_use", ToolCallID: "r1", ToolName: "read_file", Input: json.RawMessage(`{"path":"a.go"}`)},
				{Type: "tool_use", ToolCallID: "r2", ToolName: "read_file", Input: json.RawMessage(`{"path":"b.go"}`)},
			}},
			{text: "Read both files."},
		},
	}
	sess := newTestSession(t, host, prov, cfg, nil)

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				next := config.DefaultNativeAgentConfig()
				next.SandboxCommands = i%2 == 0
				if i%2 == 0 {
					next.SensitiveFilePolicy = "confirm"
				} else {
					next.SensitiveFilePolicy = "block"
				}
				next.ContextWindow = 100000 + (i%4)*10000
				on := i%2 == 0
				next.AutoCompact = &on
				next.AutoLSPVerify = &on
				next.RequireCommandPermission = &on
				sess.UpdateRuntimeConfig(next, config.LLMProviderConfig{})
			}
		}
	}()

	if _, err := sess.Prompt(context.Background(), "Read a.go and b.go", nil, nil); err != nil {
		close(stop)
		<-done
		t.Fatalf("Prompt failed during concurrent UpdateRuntimeConfig: %v", err)
	}
	close(stop)
	<-done
}

type cancellingCompactionProvider struct {
	cancel context.CancelFunc
	calls  int
}

func (p *cancellingCompactionProvider) ID() string   { return "cancel-mock" }
func (p *cancellingCompactionProvider) Kind() string { return "mock" }
func (p *cancellingCompactionProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{}
}
func (p *cancellingCompactionProvider) Stream(ctx context.Context, _ llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	p.calls++
	if p.cancel != nil {
		p.cancel()
	}
	return llm.Usage{}, "", context.Canceled
}

func TestHarnessAutoCompactCancelledDoesNotAppendCompactionNode(t *testing.T) {
	ws := t.TempDir()
	host := agent.NewLocalHostEnv(ws, false, true)
	cfg := config.DefaultNativeAgentConfig()
	cfg.ContextWindow = 10000
	cfg.MaxOutputTokens = 2048

	ctx, cancel := context.WithCancel(context.Background())
	prov := &cancellingCompactionProvider{cancel: cancel}
	sess := newTestSession(t, host, prov, cfg, nil)

	// Seed 4 conversation nodes so compactInternal reaches provider.Stream.
	for i := 0; i < 2; i++ {
		uMsg := llm.Message{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: "text", Text: "User prompt " + strings.Repeat("u", 200)}}}
		aMsg := llm.Message{Role: llm.RoleAssistant, Parts: []llm.ContentPart{{Type: "text", Text: "Assistant answer " + strings.Repeat("a", 200)}}}
		_, _ = sess.Store().Append(SessionNode{Kind: NodeMessage, Message: &uMsg})
		_, _ = sess.Store().Append(SessionNode{Kind: NodeMessage, Message: &aMsg})
	}
	beforeLeaf := sess.Store().LeafID()
	beforeNodes := len(sess.Store().ActiveMessages())

	_, err := sess.compactInternal(ctx, "", true, false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from cancelled auto-compact, got %v", err)
	}
	if sess.Store().LeafID() != beforeLeaf {
		t.Fatalf("cancelled compaction mutated LeafID: got %q want %q", sess.Store().LeafID(), beforeLeaf)
	}
	if len(sess.Store().ActiveMessages()) != beforeNodes {
		t.Fatalf("cancelled compaction altered ActiveMessages count: got %d want %d", len(sess.Store().ActiveMessages()), beforeNodes)
	}
}

func TestHarnessEffectiveOutputBudgetMatchesStreamRequest(t *testing.T) {
	// 1. Direct unit check: 8192 window with 4096 maxOutput (> win/4) keeps input + output == 8192.
	inB, outCap := effectiveBudgets(llm.ModelInfo{ContextWindow: 8192, MaxOutputTokens: 4096})
	if inB != 4096 || outCap != 4096 || inB+outCap != 8192 {
		t.Fatalf("effectiveBudgets(8192, 4096) = (%d, %d), want (4096, 4096)", inB, outCap)
	}
	// 2. Oversized maxOutput (6000 on 8192 window) clamps consistently for both input budget & request.
	inB2, outCap2 := effectiveBudgets(llm.ModelInfo{ContextWindow: 8192, MaxOutputTokens: 6000})
	if inB2 != 4096 || outCap2 != 4096 || inB2+outCap2 != 8192 {
		t.Fatalf("effectiveBudgets(8192, 6000) = (%d, %d), want (4096, 4096)", inB2, outCap2)
	}

	// 3. End-to-end Prompt sends the exact clamped MaxOutputTokens matching effectiveBudgets.
	ws := t.TempDir()
	host := agent.NewLocalHostEnv(ws, false, true)
	cfg := config.DefaultNativeAgentConfig()
	cfg.ContextWindow = 8192
	cfg.MaxOutputTokens = 6000
	noRepo := false
	cfg.EnableRepoMap = &noRepo
	prov := &scriptedProvider{id: "mock", steps: []scriptedStep{{text: "ok"}}}
	sess := newTestSession(t, host, prov, cfg, nil)
	if _, err := sess.Prompt(context.Background(), "hello", nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(prov.requests) != 1 || prov.requests[0].MaxOutputTokens != outCap2 {
		t.Fatalf("StreamRequest.MaxOutputTokens = %d, want %d (matching effectiveBudgets)", prov.requests[0].MaxOutputTokens, outCap2)
	}
}
