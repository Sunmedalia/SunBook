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
	"sunbook/internal/config"

	"github.com/gdamore/tcell/v3"
)

// uiGatedProvider blocks its first Stream call until released (or the context
// is cancelled) so tests can interact with the composer mid-turn.
type uiGatedProvider struct {
	mu      sync.Mutex
	calls   int
	release chan struct{}
	started chan struct{}
}

func (p *uiGatedProvider) ID() string   { return "anthropic" }
func (p *uiGatedProvider) Kind() string { return "anthropic" }
func (p *uiGatedProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{SupportsTools: true}
}
func (p *uiGatedProvider) Stream(ctx context.Context, _ llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	if n == 1 {
		close(p.started)
		select {
		case <-p.release:
		case <-ctx.Done():
			return llm.Usage{}, "", ctx.Err()
		}
		onEvent(llm.StreamEvent{Kind: llm.EventToolCallStart, ToolCallID: "r1", ToolName: "read_file"})
		onEvent(llm.StreamEvent{Kind: llm.EventToolCallDone, ToolCallID: "r1", ToolName: "read_file", Args: json.RawMessage(`{"path":"x.txt"}`)})
		return llm.Usage{}, "tool_use", nil
	}
	onEvent(llm.StreamEvent{Kind: llm.EventTextDelta, Text: "Adjusted course."})
	return llm.Usage{}, "end_turn", nil
}

func startGatedNativeSession(t *testing.T) (*App, *uiGatedProvider) {
	t.Helper()
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.NativeAgent.DefaultProvider = "anthropic"
	a.cfg.NativeAgent.DefaultModel = "claude-sonnet-4-5"
	a.cfg.AgentSecrets = map[string]string{"anthropic": "sk-test-ui-key"}
	prov := &uiGatedProvider{release: make(chan struct{}), started: make(chan struct{})}
	a.nativeProviderFactory = func(_ string, _ config.LLMProviderConfig, _, _ string) (llm.Provider, error) {
		return prov, nil
	}
	a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})
	if a.acp == nil || a.acp.nativeSession == nil {
		t.Fatalf("native session not started")
	}
	a.acp.input = "do the task"
	a.sendACPPrompt()
	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider never called")
	}
	return a, prov
}

func TestNativeAgentEnterWhileRunningSteers(t *testing.T) {
	a, prov := startGatedNativeSession(t)
	if !a.acp.turnActive {
		t.Fatal("turn should be active")
	}
	if got := acpComposerPlaceholder(a.acp); !strings.Contains(got, "Steer") {
		t.Fatalf("placeholder while running = %q", got)
	}
	a.acp.input = "use plan B instead"
	a.acpInputKey(tcell.NewEventKey(tcell.KeyEnter, "", 0), "enter")
	if a.acp.input != "" {
		t.Fatalf("steering input should be consumed, got %q", a.acp.input)
	}
	if !strings.Contains(formatACPActivityBar(a.acp, true), "1 steer") {
		t.Fatalf("activity bar should show queued steering: %q", formatACPActivityBar(a.acp, true))
	}
	close(prov.release)
	waitNativeAgentUntil(t, a, 5*time.Second, func() bool { return !a.acp.turnActive })

	var steerBlock *acpTranscriptBlock
	for _, b := range a.acp.blocks {
		if b.Kind == acpBlockUser && b.Text.String() == "use plan B instead" {
			steerBlock = b
		}
	}
	if steerBlock == nil || len(steerBlock.Chips) == 0 || steerBlock.Chips[0] != "steer" {
		t.Fatalf("expected injected steering user block tagged 'steer', got %+v", steerBlock)
	}
	a.draw()
}

func TestNativeAgentAltEnterQueuesFollowUpAndCancelRestoresDraft(t *testing.T) {
	a, _ := startGatedNativeSession(t)
	a.acp.input = "then update the docs"
	a.acpInputKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModAlt), "alt+enter")
	if a.acp.input != "" {
		t.Fatalf("follow-up input should be consumed, got %q", a.acp.input)
	}
	if !strings.Contains(formatACPActivityBar(a.acp, true), "1 queued") {
		t.Fatalf("activity bar should show queued follow-up: %q", formatACPActivityBar(a.acp, true))
	}
	a.cancelACPTurn()
	waitNativeAgentUntil(t, a, 5*time.Second, func() bool {
		return a.acp != nil && !a.acp.turnActive && a.acp.state == acp.StateReady
	})
	if a.acp.input != "then update the docs" {
		t.Fatalf("undelivered follow-up should be restored to the composer, got %q", a.acp.input)
	}
}

func TestNativeAgentCancelFollowUpRestoresPinnedAttachments(t *testing.T) {
	a, _ := startGatedNativeSession(t)
	refPath := filepath.Join(a.root, "reference.txt")
	if err := os.WriteFile(refPath, []byte("important reference payload\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.acp.pinnedChips = []acpContextChip{{
		Kind:   "file",
		Path:   refPath,
		Label:  "file:reference.txt",
		Pinned: true,
	}}
	a.acp.input = "check reference"
	a.acpInputKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModAlt), "alt+enter")
	if a.acp.input != "" || len(a.acp.pinnedChips) != 0 {
		t.Fatalf("composer should clear after queueing follow-up: input=%q chips=%+v", a.acp.input, a.acp.pinnedChips)
	}

	a.cancelACPTurn()
	waitNativeAgentUntil(t, a, 5*time.Second, func() bool {
		return a.acp != nil && !a.acp.turnActive && a.acp.state == acp.StateReady
	})

	if a.acp.input != "check reference" {
		t.Fatalf("expected restored follow-up text, got %q", a.acp.input)
	}
	if len(a.acp.pinnedChips) != 1 || a.acp.pinnedChips[0].Path != refPath {
		t.Fatalf("expected pinned attachment restored, got %+v", a.acp.pinnedChips)
	}
	blocks, labels := a.collectACPContextBlocks(a.acp.input, true)
	foundRef := false
	for _, b := range blocks {
		if b.Resource != nil && strings.Contains(b.Resource.Text, "important reference payload") {
			foundRef = true
		}
		if b.Type == "resource_link" && strings.Contains(b.URI, "reference.txt") {
			foundRef = true
		}
	}
	if !foundRef {
		t.Fatalf("re-collecting context for restored draft lost reference.txt (labels=%v, blocks=%+v)", labels, blocks)
	}
	extraCtx, focusPaths := nativePromptExtras(blocks)
	if len(extraCtx) == 0 || !strings.Contains(strings.Join(extraCtx, "\n"), "reference.txt") || len(focusPaths) == 0 {
		t.Fatalf("nativePromptExtras lost restored reference.txt: extra=%v focus=%v", extraCtx, focusPaths)
	}
}

func TestHarnessSettingsShowUnlimitedSteps(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	var found bool
	for _, it := range a.buildHarnessSettingsItems() {
		if it.Path == "h:maxSteps" {
			found = true
			if it.Detail != "off" {
				t.Fatalf("max steps detail = %q, want off (unlimited)", it.Detail)
			}
		}
	}
	if !found {
		t.Fatal("h:maxSteps item missing")
	}
	a.cfg.NativeAgent.MaxStepsPerTurn = 250
	for _, it := range a.buildHarnessSettingsItems() {
		if it.Path == "h:maxSteps" && it.Detail != "250" {
			t.Fatalf("max steps detail = %q, want 250", it.Detail)
		}
	}
}
