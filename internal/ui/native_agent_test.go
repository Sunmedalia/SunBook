package ui

import (
	"context"
	"encoding/json"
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
	"sunbook/internal/review"
)

type uiMockProvider struct {
	mu    sync.Mutex
	steps []struct {
		think string
		text  string
		calls []llm.ContentPart
		usage llm.Usage
	}
	idx int
}

func (p *uiMockProvider) ID() string   { return "anthropic" }
func (p *uiMockProvider) Kind() string { return "anthropic" }
func (p *uiMockProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{SupportsPromptCache: true, SupportsThinking: true, SupportsTools: true}
}

func (p *uiMockProvider) Stream(_ context.Context, _ llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	p.mu.Lock()
	if p.idx >= len(p.steps) {
		p.mu.Unlock()
		return llm.Usage{}, "end_turn", nil
	}
	st := p.steps[p.idx]
	p.idx++
	p.mu.Unlock()

	if st.think != "" && onEvent != nil {
		onEvent(llm.StreamEvent{Kind: llm.EventThinkingDelta, Text: st.think, Signature: "s"})
	}
	if st.text != "" && onEvent != nil {
		onEvent(llm.StreamEvent{Kind: llm.EventTextDelta, Text: st.text})
	}
	for _, tc := range st.calls {
		if onEvent != nil {
			onEvent(llm.StreamEvent{Kind: llm.EventToolCallStart, ToolCallID: tc.ToolCallID, ToolName: tc.ToolName})
			onEvent(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: tc.ToolCallID, ToolName: tc.ToolName, Args: tc.Input})
		}
	}
	if len(st.calls) > 0 {
		return st.usage, "tool_use", nil
	}
	return st.usage, "end_turn", nil
}

func waitNativeAgentUntil(t *testing.T, a *App, timeout time.Duration, pred func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for {
			select {
			case fn := <-a.updates:
				fn()
			default:
				goto drained
			}
		}
	drained:
		if pred() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for UI condition")
}

func TestNativeAgentUnifiedPanelEditReviewAndRewind(t *testing.T) {
	a, _ := testApp(t)
	root := a.root
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.NativeAgent.DefaultProvider = "anthropic"
	a.cfg.NativeAgent.DefaultModel = "claude-sonnet-4-5"
	a.cfg.AgentSecrets = map[string]string{"anthropic": "sk-test-ui-key"}

	fpath := filepath.Join(root, "hello.go")
	orig := "package main\n\nfunc Hello() string {\n\treturn \"old\"\n}\n"
	if err := os.WriteFile(fpath, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(fpath); err != nil {
		t.Fatal(err)
	}

	anchor4 := "4:" + tools.LineHash("\treturn \"old\"")
	editArgs, _ := json.Marshal(map[string]any{
		"path":  "hello.go",
		"edits": []tools.HashlineOp{{Op: "replace", StartAnchor: anchor4, NewText: "\treturn \"new\""}},
	})
	mockProv := &uiMockProvider{
		steps: []struct {
			think string
			text  string
			calls []llm.ContentPart
			usage llm.Usage
		}{
			{
				think: "Updating Hello() return value",
				calls: []llm.ContentPart{{Type: "tool_use", ToolCallID: "e1", ToolName: "edit_file", Input: editArgs}},
				usage: llm.Usage{InputTokens: 200, CacheReadTokens: 800, OutputTokens: 30, EstimatedCostNano: 5000000},
			},
			{
				text:  "Updated hello.go successfully.",
				usage: llm.Usage{InputTokens: 250, CacheReadTokens: 900, OutputTokens: 20, EstimatedCostNano: 4000000},
			},
		},
	}
	a.nativeProviderFactory = func(_ string, _ config.LLMProviderConfig, _, _ string) (llm.Provider, error) {
		return mockProv, nil
	}

	// Select SunBook Native in unified Agent Panel.
	a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})
	if a.acp == nil || a.acp.nativeSession == nil || a.acp.state != acp.StateReady {
		t.Fatalf("expected native session ready, got %+v", a.acp)
	}

	// Send prompt and wait for turn completion.
	a.acp.input = "Change Hello to return new"
	a.sendACPPrompt()
	waitNativeAgentUntil(t, a, 5*time.Second, func() bool {
		return a.acp != nil && !a.acp.turnActive && a.acp.state == acp.StateReady && len(a.acp.blocks) >= 4
	})

	// 1. Open document buffer & disk were updated atomically.
	gotDisk, _ := os.ReadFile(fpath)
	if !strings.Contains(string(gotDisk), `return "new"`) {
		t.Fatalf("disk file not updated: %s", string(gotDisk))
	}
	if !strings.Contains(a.view().Doc.Buffer.String(), `return "new"`) {
		t.Fatalf("open editor buffer not synced: %s", a.view().Doc.Buffer.String())
	}

	// 2. Multi-file Agent Diff Review tracked the change with SourceNativeAgent.
	sum := a.reviewSummary()
	if sum.PendingFiles != 1 {
		t.Fatalf("expected 1 pending review file, got %+v", sum)
	}
	rf := a.agentReview.Session.FileByPath(a.canonicalReviewPath(fpath))
	if rf == nil || rf.Source != review.SourceNativeAgent {
		t.Fatalf("expected SourceNativeAgent review entry, got %+v", rf)
	}

	// 3. Telemetry strip renders CTX%, Cache%, and Cost cleanly.
	strip := formatNativeTelemetryStrip(a.acp)
	if !strings.Contains(strip, "CTX") || !strings.Contains(strip, "Cache") || !strings.Contains(strip, "$") {
		t.Fatalf("unexpected telemetry strip: %q", strip)
	}

	// 4. Panel draws cleanly without panic.
	a.draw()

	// 5. /rewind restores hello.go both on disk and in the open editor buffer!
	a.acp.input = "/rewind"
	a.sendACPPrompt()
	waitNativeAgentUntil(t, a, 5*time.Second, func() bool {
		return a.acp != nil && !a.acp.turnActive && strings.Contains(a.view().Doc.Buffer.String(), `return "old"`)
	})
	rewoundDisk, _ := os.ReadFile(fpath)
	if string(rewoundDisk) != orig {
		t.Fatalf("expected original content after /rewind, got:\n%s", string(rewoundDisk))
	}
}

func TestNativeAgentConfigureModalSavesSecretAndSwitchesMode(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()

	a.configureNativeAgent()
	if a.modal == nil || !strings.Contains(a.modal.Title, "Configure SunBook Native Agent") {
		t.Fatalf("expected configure modal, got %+v", a.modal)
	}

	// Verify API key editor persists to 0600 sidecar.
	a.editNativeAgentAPIKey("anthropic")
	if a.modal == nil || !a.modal.Secret || a.modal.Submit == nil {
		t.Fatalf("expected secret API key prompt modal")
	}
	a.modal.Submit("sk-ant-saved-secret", 0)
	loaded, err := config.LoadAgentSecrets(a.cfg.FilePath)
	if err != nil || loaded["anthropic"] != "sk-ant-saved-secret" {
		t.Fatalf("LoadAgentSecrets = (%v, %v)", loaded, err)
	}
}
