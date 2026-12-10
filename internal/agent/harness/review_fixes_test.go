package harness

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

// Regression tests for PR #57 review findings.

func userTexts(msgs []llm.Message) []string {
	var out []string
	for _, m := range msgs {
		if m.Role != llm.RoleUser {
			continue
		}
		for _, p := range m.Parts {
			if p.Type == "text" {
				out = append(out, p.Text)
			}
		}
	}
	return out
}

// [P2] Steering after the last allowed text-only reply must not bypass the
// explicit step cap, and the undelivered steer must stay recoverable.
func TestReviewSteerCannotBypassExplicitStepCap(t *testing.T) {
	var calls atomic.Int32
	var sess *Session
	prov := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
		if i == 0 {
			if !sess.Steer("one more thing", []string{"ctx block"}, nil) {
				t.Errorf("Steer rejected during active turn")
			}
			return "Done.", nil
		}
		return "", []llm.ContentPart{toolCall(fmt.Sprint("x", i), "probe", `{}`)}
	}}
	cfg := config.DefaultNativeAgentConfig()
	cfg.MaxStepsPerTurn = 1
	sess = newProbeSession(t, prov, cfg, probeTool{name: "probe", calls: &calls}, nil)
	stop, err := sess.Prompt(context.Background(), "go", nil, nil)
	if err != nil || stop != acp.StopReasonMaxTurnRequests {
		t.Fatalf("Prompt = (%q, %v), want max_turn_requests", stop, err)
	}
	if n := len(prov.reqs()); n != 1 || calls.Load() != 0 {
		t.Fatalf("step cap bypassed: %d model calls, %d tool runs", n, calls.Load())
	}
	steer, _ := sess.ClearQueues()
	if len(steer) != 1 || steer[0].Text != "one more thing" || steer[0].ExtraContext[0] != "ctx block" {
		t.Fatalf("undelivered steer not preserved: %+v", steer)
	}
}

// [P2] Same for the cost budget.
func TestReviewSteerCannotBypassCostBudget(t *testing.T) {
	var calls atomic.Int32
	var sess *Session
	prov := &funcProvider{
		fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
			if i == 0 {
				sess.Steer("keep going", nil, nil)
				return "Done.", nil
			}
			return "", []llm.ContentPart{toolCall(fmt.Sprint("x", i), "probe", `{}`)}
		},
		usage: func(int) llm.Usage { return llm.Usage{EstimatedCostNano: 1_500_000_000} },
	}
	cfg := config.DefaultNativeAgentConfig()
	cfg.MaxCostUSDPerTurn = 1
	sess = newProbeSession(t, prov, cfg, probeTool{name: "probe", calls: &calls}, nil)
	stop, err := sess.Prompt(context.Background(), "go", nil, nil)
	if err != nil || stop != acp.StopReasonMaxTurnRequests {
		t.Fatalf("Prompt = (%q, %v), want max_turn_requests", stop, err)
	}
	if n := len(prov.reqs()); n != 1 || calls.Load() != 0 {
		t.Fatalf("cost budget bypassed: %d model calls, %d tool runs", n, calls.Load())
	}
	if steer, _ := sess.ClearQueues(); len(steer) != 1 {
		t.Fatalf("undelivered steer not preserved: %+v", steer)
	}
}

// [P2] Subagent spend counts against the parent request's cost budget.
func TestReviewCostBudgetIncludesSubagentSpend(t *testing.T) {
	root := t.TempDir()
	mainProv := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
		if i == 0 {
			return "", []llm.ContentPart{toolCall("sa", "spawn_subagent", `{"role":"explore","prompt":"look around"}`)}
		}
		return "", []llm.ContentPart{toolCall(fmt.Sprint("r", i), "read_file", `{"path":"nope.txt"}`)}
	}}
	subProv := &funcProvider{
		fn:    func(int, llm.StreamRequest) (string, []llm.ContentPart) { return "Report: nothing found.", nil },
		usage: func(int) llm.Usage { return llm.Usage{EstimatedCostNano: 2_000_000_000} },
	}
	cfg := config.DefaultNativeAgentConfig()
	cfg.MaxCostUSDPerTurn = 1
	sess, err := NewSession(Options{
		SessionDir:       filepath.Join(t.TempDir(), "s"),
		CheckpointDir:    filepath.Join(t.TempDir(), "c"),
		Config:           cfg,
		ProviderID:       "mock",
		Provider:         mainProv,
		Model:            "claude-sonnet-4-5",
		SubagentProvider: subProv,
		SubagentModel:    "fast",
		Host:             agent.NewLocalHostEnv(root, false, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	stop, err := sess.Prompt(context.Background(), "investigate", nil, nil)
	if err != nil || stop != acp.StopReasonMaxTurnRequests {
		t.Fatalf("Prompt = (%q, %v), want max_turn_requests", stop, err)
	}
	if n := len(mainProv.reqs()); n != 1 {
		t.Fatalf("parent kept calling the model after subagent overspent: %d calls", n)
	}
}

// breakSessionStore makes subsequent SessionStore appends fail.
func breakSessionStore(t *testing.T, sess *Session) {
	t.Helper()
	p := sess.Store().path
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

// [P2] If persisting a dequeued steer / follow-up fails, the original batch
// (text and attached context) must remain recoverable.
func TestReviewQueuedInputSurvivesPersistFailure(t *testing.T) {
	for _, followUp := range []bool{false, true} {
		t.Run(fmt.Sprintf("followUp=%v", followUp), func(t *testing.T) {
			var calls atomic.Int32
			var sess *Session
			prov := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
				if i == 0 {
					if followUp {
						sess.FollowUp("queued text", []string{"attached ctx"}, []string{"chip"})
					} else {
						sess.Steer("queued text", []string{"attached ctx"}, []string{"chip"})
					}
					breakSessionStore(t, sess)
				}
				return "", nil // empty reply: nothing to persist before the injection
			}}
			sess = newProbeSession(t, prov, config.DefaultNativeAgentConfig(), probeTool{name: "probe", calls: &calls}, nil)
			if _, err := sess.Prompt(context.Background(), "go", nil, nil); err == nil {
				t.Fatalf("expected persist failure")
			}
			steer, follow := sess.ClearQueues()
			got := append(steer, follow...)
			if len(got) != 1 || got[0].Text != "queued text" || len(got[0].ExtraContext) != 1 || got[0].ExtraContext[0] != "attached ctx" {
				t.Fatalf("accepted input lost after persist failure: steer=%+v follow=%+v", steer, follow)
			}
		})
	}
}

// [P3] A steer queued while a previous steer is being injected must still be
// part of the very next model request.
func TestReviewSecondSteerMakesNextRequest(t *testing.T) {
	var calls atomic.Int32
	var sess *Session
	prov := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
		if i == 0 {
			return "", []llm.ContentPart{toolCall("a", "probe", `{}`)}
		}
		return "ok", nil
	}}
	probe := probeTool{name: "probe", calls: &calls, hook: func(int32) { sess.Steer("first", nil, nil) }}
	sess = newProbeSession(t, prov, config.DefaultNativeAgentConfig(), probe, func(ev Event) {
		if ev.Kind == EventUserMessageInjected && ev.Text == "first" {
			sess.Steer("second", nil, nil)
		}
	})
	if _, err := sess.Prompt(context.Background(), "go", nil, nil); err != nil {
		t.Fatal(err)
	}
	reqs := prov.reqs()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 model calls, got %d", len(reqs))
	}
	joined := strings.Join(userTexts(reqs[1].Messages), "\n")
	if !strings.Contains(joined, "first") || !strings.Contains(joined, "second") {
		t.Fatalf("second steer missed the next request; user texts: %q", joined)
	}
}

// [P2] run_command failures with different diagnostics are different errors,
// even though the output always starts with "Command: …".
func TestReviewCommandFailureSignatureUsesDiagnostics(t *testing.T) {
	cmdOut := func(test string, ms int) string {
		return fmt.Sprintf("Command: go test ./...\nExit code: 1 (elapsed: %dms)\n\nOutput:\n--- FAIL: %s (0.%02ds)\n    x_test.go:12: got 1 want 2\nFAIL\nFAIL\tdemo\t0.%03ds\n", ms, test, ms%100, ms)
	}
	testArgs := args(t, map[string]any{"command": "go test ./..."})

	// Progress: each round edits a different file and a different test fails.
	d := &DoomLoopDetector{}
	for i := 0; i < 8; i++ {
		d.ObserveCall("edit_file", args(t, map[string]any{"path": fmt.Sprintf("f%d.go", i)}), false, true, false, "")
		if n, h := d.ObserveCall("run_command", testArgs, false, false, true, cmdOut(fmt.Sprintf("TestCase%d", i), 100+i)); n != "" || h {
			t.Fatalf("round %d: progressing test fixes flagged as repeated failure: %q", i, n)
		}
	}

	// No progress: the same test fails identically (only timings change).
	d2 := &DoomLoopDetector{}
	var halted bool
	for i := 1; i <= 5; i++ {
		d2.ObserveCall("edit_file", args(t, map[string]any{"path": "a.go", "try": i}), false, true, false, "")
		_, h := d2.ObserveCall("run_command", testArgs, false, false, true, cmdOut("TestSame", 100+i*7))
		halted = h
	}
	if !halted {
		t.Fatalf("identical failure repeated 5 times should halt")
	}

	// Exit status is part of the signature.
	if failureSignature("run_command", testArgs, "Command: x\nExit code: 1 (elapsed: 1ms)\n\nOutput:\nboom") ==
		failureSignature("run_command", testArgs, "Command: x\nExit code: 2 (elapsed: 1ms)\n\nOutput:\nboom") {
		t.Fatalf("exit status should distinguish failures")
	}
	// Random temp-dir suffixes are normalized.
	if failureSignature("run_command", testArgs, "open /tmp/go-build1234567890/x: denied") !=
		failureSignature("run_command", testArgs, "open /tmp/go-build9876543210/x: denied") {
		t.Fatalf("temp dir suffixes should be normalized")
	}
}

// [P2] A subagent must stop making further model requests (steps, retries, and
// wrap-up) as soon as the shared per-turn cost budget is exhausted.
func TestReviewSubagentStopsImmediatelyWhenSharedCostBudgetExhausted(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 4; i++ {
		_ = os.WriteFile(filepath.Join(root, fmt.Sprintf("f%d.go", i)), []byte("package demo\n"), 0o644)
	}
	mainProv := &funcProvider{fn: func(i int, _ llm.StreamRequest) (string, []llm.ContentPart) {
		if i == 0 {
			return "", []llm.ContentPart{toolCall("sa", "spawn_subagent", `{"role":"explore","prompt":"read all files","max_steps":4}`)}
		}
		return "should not run", nil
	}}
	subProv := &funcProvider{
		fn: func(i int, req llm.StreamRequest) (string, []llm.ContentPart) {
			if len(req.Tools) == 0 {
				return "unexpected wrap-up", nil
			}
			return "", []llm.ContentPart{toolCall(fmt.Sprint("r", i), "read_file", fmt.Sprintf(`{"path":"f%d.go"}`, i))}
		},
		usage: func(int) llm.Usage { return llm.Usage{EstimatedCostNano: 1_000_000_000} },
	}
	cfg := config.DefaultNativeAgentConfig()
	cfg.MaxCostUSDPerTurn = 1
	sess, err := NewSession(Options{
		SessionDir:       filepath.Join(t.TempDir(), "s"),
		CheckpointDir:    filepath.Join(t.TempDir(), "c"),
		Config:           cfg,
		ProviderID:       "mock",
		Provider:         mainProv,
		Model:            "claude-sonnet-4-5",
		SubagentProvider: subProv,
		SubagentModel:    "fast",
		Host:             agent.NewLocalHostEnv(root, false, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	stop, err := sess.Prompt(context.Background(), "explore", nil, nil)
	if err != nil || stop != acp.StopReasonMaxTurnRequests {
		t.Fatalf("Prompt = (%q, %v), want max_turn_requests", stop, err)
	}
	if n := len(subProv.reqs()); n != 1 {
		t.Fatalf("subagent made %d requests under $1 budget ($1/req), want 1 (no extra steps or wrap-up)", n)
	}
	if n := len(mainProv.reqs()); n != 1 {
		t.Fatalf("parent made %d requests after subagent hit budget, want 1", n)
	}
}

// [P2] Both proactive Stage-2 AutoCompact and emergency overflow compaction
// must charge their cost to the current turn's budget and pause before the
// next main model request when the budget is spent.
func TestReviewAutoCompactCostCountsAgainstBudget(t *testing.T) {
	t.Run("proactive-stage2", func(t *testing.T) {
		var calls atomic.Int32
		big := strings.Repeat("context filler line for compaction budget test\n", 450)
		var mainCalls, compactCalls int
		prov := &funcProvider{
			fn: func(i int, req llm.StreamRequest) (string, []llm.ContentPart) {
				if len(req.Tools) == 0 {
					compactCalls++
					return "## 1. User Goal\nSummary.", nil
				}
				mainCalls++
				return "", []llm.ContentPart{toolCall(fmt.Sprint("p", i), "probe", fmt.Sprintf(`{"i":%d}`, i))}
			},
			usage: func(i int) llm.Usage {
				// Main calls cost $0; compaction call spends the entire $1 budget.
				if compactCalls > 0 {
					return llm.Usage{EstimatedCostNano: 1_000_000_000}
				}
				return llm.Usage{}
			},
		}
		cfg := config.DefaultNativeAgentConfig()
		cfg.ContextWindow = 10000
		cfg.MaxOutputTokens = 2048
		cfg.CompactionThreshold = 0.50
		cfg.MaxCostUSDPerTurn = 1
		noRepoMap := false
		cfg.EnableRepoMap = &noRepoMap
		sess := newProbeSession(t, prov, cfg, probeTool{name: "probe", calls: &calls, output: big}, nil)

		stop, err := sess.Prompt(context.Background(), "big task", nil, nil)
		if err != nil || stop != acp.StopReasonMaxTurnRequests {
			t.Fatalf("Prompt = (%q, %v), want max_turn_requests", stop, err)
		}
		if compactCalls != 1 {
			t.Fatalf("expected 1 Stage-2 compaction call, got %d", compactCalls)
		}
		// The final provider request must be the compaction call itself, NOT a subsequent main model call.
		reqs := prov.reqs()
		if len(reqs[len(reqs)-1].Tools) != 0 {
			t.Fatalf("main model was called again after Stage-2 compaction spent the $1 budget (total reqs=%d, main=%d)", len(reqs), mainCalls)
		}
	})

	t.Run("emergency-overflow", func(t *testing.T) {
		root := t.TempDir()
		prov := &scriptedProvider{
			id: "mock",
			steps: []scriptedStep{
				{text: "Turn 1 answer."},
				{err: &llm.APIError{Provider: "mock", StatusCode: 400, Message: "prompt too long", Kind: llm.ErrContextOverflow}},
				// Emergency compaction spends the $1 budget.
				{text: "## 1. User Goal\nEmergency handoff.", usage: llm.Usage{EstimatedCostNano: 1_000_000_000}},
				// Retry main call must NOT execute.
				{text: "should not execute after budget spent"},
			},
		}
		cfg := config.DefaultNativeAgentConfig()
		cfg.MaxCostUSDPerTurn = 1
		sess := newTestSession(t, agent.NewLocalHostEnv(root, false, true), prov, cfg, nil)
		if _, err := sess.Prompt(context.Background(), "turn 1", nil, nil); err != nil {
			t.Fatal(err)
		}
		stop, err := sess.Prompt(context.Background(), "turn 2", nil, nil)
		if err != nil || stop != acp.StopReasonMaxTurnRequests {
			t.Fatalf("Prompt = (%q, %v), want max_turn_requests", stop, err)
		}
		// 1 (turn 1) + 1 (overflow error) + 1 (emergency compaction) = 3; no 4th retry call.
		if len(prov.requests) != 3 {
			t.Fatalf("expected 3 provider requests (no post-compaction retry), got %d", len(prov.requests))
		}
	})
}

// [P3] A steer queued while Stage-2 AutoCompact is running must be included in
// the very next main model request rather than waiting an extra round.
func TestReviewSteerDuringAutoCompactDeliveredInNextMainRequest(t *testing.T) {
	var calls atomic.Int32
	var sess *Session
	big := strings.Repeat("context filler line for steering during compaction\n", 450)
	var afterCompactReq *llm.StreamRequest
	var sawCompact bool

	prov := &funcProvider{fn: func(i int, req llm.StreamRequest) (string, []llm.ContentPart) {
		if len(req.Tools) == 0 {
			sawCompact = true
			if !sess.Steer("steer sent during compaction", nil, nil) {
				t.Errorf("Steer rejected during compaction")
			}
			return "## 1. User Goal\nCompacted summary.", nil
		}
		if sawCompact {
			r := req
			afterCompactReq = &r
			return "Followed steering immediately after compaction.", nil
		}
		return "", []llm.ContentPart{toolCall(fmt.Sprint("p", i), "probe", fmt.Sprintf(`{"i":%d}`, i))}
	}}
	cfg := config.DefaultNativeAgentConfig()
	cfg.ContextWindow = 10000
	cfg.MaxOutputTokens = 2048
	cfg.CompactionThreshold = 0.50
	noRepoMap := false
	cfg.EnableRepoMap = &noRepoMap
	sess = newProbeSession(t, prov, cfg, probeTool{name: "probe", calls: &calls, output: big}, nil)

	stop, err := sess.Prompt(context.Background(), "explore", nil, nil)
	if err != nil || stop != acp.StopReasonEndTurn {
		t.Fatalf("Prompt = (%q, %v), want end_turn", stop, err)
	}
	if !sawCompact || afterCompactReq == nil {
		t.Fatalf("expected Stage-2 compaction followed by a main model request (sawCompact=%v, after=%v)", sawCompact, afterCompactReq != nil)
	}
	joined := strings.Join(userTexts(afterCompactReq.Messages), "\n")
	if !strings.Contains(joined, "Compacted Session Context Handoff") {
		t.Fatalf("post-compaction request missing handoff summary: %q", joined)
	}
	if !strings.Contains(joined, "steer sent during compaction") {
		t.Fatalf("steer queued during compaction missed the very next main model request; user texts:\n%s", joined)
	}
}
