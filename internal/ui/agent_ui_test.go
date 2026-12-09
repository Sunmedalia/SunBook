package ui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
	"sunbook/internal/workspace"
)

func TestAgentUIThinkingStreamAutoCollapseAndToggle(t *testing.T) {
	a, _ := testApp(t)
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = config.NativeAgentID
	st.agentName = "SunBook Native"

	// 1. Default stream_collapse: thinking expands live while streaming.
	a.applyNativeAgentEvent(harness.Event{
		Kind:      harness.EventThinkingDelta,
		MessageID: "m1",
		Text:      "Line 1 of reasoning\nLine 2 of reasoning\nLine 3 of reasoning",
	})
	if len(st.blocks) != 1 || st.blocks[0].Kind != acpBlockThought {
		t.Fatalf("expected thought block, got %+v", st.blocks)
	}
	thought := st.blocks[0]
	if thought.Collapsed || !thought.Streaming {
		t.Fatalf("expected live streaming thought expanded, collapsed=%v streaming=%v", thought.Collapsed, thought.Streaming)
	}

	// 2. When assistant answer starts, thinking auto-collapses.
	a.applyNativeAgentEvent(harness.Event{
		Kind:      harness.EventTextDelta,
		MessageID: "m1",
		Text:      "Final answer.",
	})
	if !thought.Collapsed || thought.Streaming {
		t.Fatalf("expected thought auto-collapsed once answer started, collapsed=%v streaming=%v", thought.Collapsed, thought.Streaming)
	}

	// 3. Transcript 't' toggles all thinking blocks and marks UserToggled.
	a.focus = "acp"
	a.acpTranscriptKey("t")
	if thought.Collapsed || !thought.UserToggled {
		t.Fatalf("expected 't' to expand thinking block and mark UserToggled")
	}
	a.acpTranscriptKey("t")
	if !thought.Collapsed {
		t.Fatalf("expected second 't' to collapse thinking block")
	}

	// 4. Copy selected assistant block via 'c'.
	st.selectedBlock = 1
	a.acpTranscriptKey("c")
	if got := a.clipboard.Internal(); !strings.Contains(got, "Final answer.") {
		t.Fatalf("expected 'c' to copy assistant text, got %q", got)
	}
	a.draw()
}

func TestAgentUIComposerSoftWrapCJKAndPromptHistory(t *testing.T) {
	a, _ := testApp(t)
	a.openACPPanel()
	st := a.ensureACP()
	a.draw()

	// Verify soft wrap with wide CJK text and cursor position calculation.
	longCJK := "这是一段非常长的中文对话输入测试内容用于验证软换行和光标位置计算准确性"
	vis := wrapComposerInput(longCJK, 20)
	if len(vis) < 3 {
		t.Fatalf("expected CJK input to wrap into >=3 visual lines at width 20, got %d: %+v", len(vis), vis)
	}
	row, col := composerCursorVisualPos(vis, longCJK, len(longCJK))
	if row != len(vis)-1 || col <= 0 {
		t.Fatalf("unexpected end cursor pos (%d, %d) for %d lines", row, col, len(vis))
	}

	// Prompt history Up/Down recall with draft preservation.
	a.pushACPInputHistory("first prompt")
	a.pushACPInputHistory("second prompt")
	st.input = "current draft"
	st.inputCursor = len(st.input)
	a.focus = "acpInput"

	a.acpInputKey(tcell.NewEventKey(tcell.KeyUp, "", 0), "up")
	if st.input != "second prompt" {
		t.Fatalf("Up #1 expected 'second prompt', got %q", st.input)
	}
	a.acpInputKey(tcell.NewEventKey(tcell.KeyUp, "", 0), "up")
	if st.input != "first prompt" {
		t.Fatalf("Up #2 expected 'first prompt', got %q", st.input)
	}
	a.acpInputKey(tcell.NewEventKey(tcell.KeyDown, "", 0), "down")
	if st.input != "second prompt" {
		t.Fatalf("Down #1 expected 'second prompt', got %q", st.input)
	}
	a.acpInputKey(tcell.NewEventKey(tcell.KeyDown, "", 0), "down")
	if st.input != "current draft" {
		t.Fatalf("Down #2 expected restored 'current draft', got %q", st.input)
	}
}

func TestAgentUIToolCardArgsInspectorAndActivityBar(t *testing.T) {
	a, _ := testApp(t)
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = config.NativeAgentID
	st.turnActive = true
	st.turnStartedAt = time.Now().Add(-2 * time.Second)

	argsJSON := json.RawMessage(`{"path":"main.go","start_line":1,"end_line":40,"api_key":"secret-value"}`)
	a.applyNativeAgentEvent(harness.Event{
		Kind:       harness.EventToolStart,
		ToolCallID: "t-1",
		ToolName:   "read_file",
		ToolKind:   "read",
		Title:      "read_file",
		Status:     "in_progress",
		RawInput:   argsJSON,
	})
	a.draw()
	if st.activityRect.H != 1 {
		t.Fatalf("expected 1-row live activity bar during active turn, got %+v", st.activityRect)
	}

	a.applyNativeAgentEvent(harness.Event{
		Kind:       harness.EventToolDone,
		ToolCallID: "t-1",
		ToolName:   "read_file",
		ToolKind:   "read",
		Title:      "read_file main.go",
		Status:     "completed",
		RawInput:   argsJSON,
		DurationMs: 145,
		Text:       strings.Repeat("line output\n", 20),
	})
	st.turnActive = false
	blk := st.blocks[len(st.blocks)-1]
	if blk.ArgSummary != "main.go:1-40" {
		t.Fatalf("unexpected ArgSummary: %q", blk.ArgSummary)
	}
	// Secret-like key masked in formatted args lines.
	argLines := strings.Join(formatToolArgsLines(blk.RawInput, 80), "\n")
	if strings.Contains(argLines, "secret-value") || !strings.Contains(argLines, "••••••") {
		t.Fatalf("expected secret arg redacted, got:\n%s", argLines)
	}

	// Open full tool inspector modal via 'o'.
	a.focus = "acp"
	st.selectedBlock = len(st.blocks) - 1
	a.acpTranscriptKey("o")
	if a.modal == nil || !strings.Contains(a.modal.Title, "Tool Details") {
		t.Fatalf("expected Tool Details inspector modal, got %+v", a.modal)
	}
	a.dismissModal()
}

func TestAgentUISkillMentionAndSlashCompletion(t *testing.T) {
	a, _ := testApp(t)
	skillDir := filepath.Join(a.root, ".sunbook", "skills", "perf-audit")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: perf-audit\ndescription: Profile hot loops\n---\nRun pprof benchmarks.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = config.NativeAgentID
	a.refreshAgentSkillsCache()

	// @skill:perf completion pins a skill chip and injects <active_skill>.
	st.input = "@skill:perf"
	st.inputCursor = len(st.input)
	a.updateACPMentionState()
	if !st.mentionOpen || len(st.mentionItems) == 0 || st.mentionItems[0].Kind != "skill" {
		t.Fatalf("expected @skill:perf-audit mention item, got open=%v items=%+v", st.mentionOpen, st.mentionItems)
	}
	if !a.acceptACPMention() || len(st.pinnedChips) != 1 || st.pinnedChips[0].SkillID != "perf-audit" {
		t.Fatalf("expected skill chip pinned, got %+v", st.pinnedChips)
	}
	blocks, labels := a.collectACPContextBlocks("check main.go", true)
	foundChip, foundBody := false, false
	for _, l := range labels {
		if l == "skill:perf-audit" {
			foundChip = true
		}
	}
	for _, b := range blocks {
		if strings.Contains(b.Text, `<active_skill name="perf-audit"`) && strings.Contains(b.Text, "Run pprof benchmarks.") {
			foundBody = true
		}
	}
	if !foundChip || !foundBody {
		t.Fatalf("expected skill chip=%v and injected body=%v", foundChip, foundBody)
	}

	// /perf slash autocomplete discovers user-invocable skill.
	st.input = "/perf"
	st.inputCursor = len(st.input)
	a.updateACPMentionState()
	if !st.mentionOpen || len(st.mentionItems) == 0 || st.mentionItems[0].Label != "/perf-audit" {
		t.Fatalf("expected /perf-audit slash completion, got %+v", st.mentionItems)
	}
}

func TestAgentHistoryModalPreviewReplayRenameForkDeleteAndTinyTerminal(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.NativeAgent.DefaultProvider = "anthropic"
	a.cfg.NativeAgent.DefaultModel = "claude-sonnet-4-5"
	a.cfg.AgentSecrets = map[string]string{"anthropic": "sk-test-hist"}

	// Seed a rich saved session containing user, thinking, tool_use + tool_result, assistant, and usage.
	wsKey, sessDir, _ := a.agentHistoryPaths()
	store, err := harness.OpenSessionStore(sessDir, wsKey, "sess-rich-1")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.Append(harness.SessionNode{
		Kind: harness.NodeMessage, Provider: "anthropic", Model: "claude-sonnet-4-5", Mode: "code",
		Message: &llm.Message{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: "text", Text: "Inspect foo.go"}}},
	})
	_, _ = store.Append(harness.SessionNode{
		Kind: harness.NodeMessage, Provider: "anthropic", Model: "claude-sonnet-4-5", Mode: "code",
		Usage: &llm.Usage{InputTokens: 300, OutputTokens: 80, EstimatedCostNano: 2500000},
		Message: &llm.Message{
			Role: llm.RoleAssistant,
			Parts: []llm.ContentPart{
				{Type: "thinking", Text: "Need to read foo.go first"},
				{Type: "tool_use", ToolCallID: "call-1", ToolName: "read_file", Input: json.RawMessage(`{"path":"foo.go"}`)},
			},
		},
	})
	_, _ = store.Append(harness.SessionNode{
		Kind: harness.NodeMessage, Mode: "code",
		Message: &llm.Message{
			Role:  llm.RoleTool,
			Parts: []llm.ContentPart{{Type: "tool_result", ToolCallID: "call-1", ToolName: "read_file", Text: "1:abcd| package foo"}},
		},
	})
	_, _ = store.Append(harness.SessionNode{
		Kind: harness.NodeMessage, Provider: "anthropic", Model: "claude-sonnet-4-5", Mode: "code",
		Usage:   &llm.Usage{InputTokens: 400, OutputTokens: 60, EstimatedCostNano: 2000000},
		Message: &llm.Message{Role: llm.RoleAssistant, Parts: []llm.ContentPart{{Type: "text", Text: "foo.go defines package foo."}}},
	})

	a.nativeProviderFactory = func(_ string, _ config.LLMProviderConfig, _, _ string) (llm.Provider, error) {
		return &uiMockProvider{}, nil
	}

	// Open split-pane History modal and draw.
	a.chooseNativeAgentSessions()
	if a.modal == nil || modalKindOf(a.modal) != modalKindAgentHistory {
		t.Fatalf("expected modalKindAgentHistory, got %+v", a.modal)
	}
	a.draw()
	hm := a.modal.agentHistory()
	if hm == nil || hm.DetailRect.W <= 0 || len(hm.Actions) == 0 {
		t.Fatalf("expected split-pane history detail rect & action buttons, got rect=%+v actions=%d", hm.DetailRect, len(hm.Actions))
	}

	// Resume session and verify lossless replay of User, Thinking, ToolCall (with output), Assistant, and Usage!
	a.modalAccept()
	if a.acp == nil || a.acp.sessionID != "sess-rich-1" {
		t.Fatalf("expected resumed session sess-rich-1, got %+v", a.acp)
	}
	var sawUser, sawThink, sawToolWithOut, sawAssistant bool
	for _, b := range a.acp.blocks {
		switch b.Kind {
		case acpBlockUser:
			if strings.Contains(b.Text.String(), "Inspect foo.go") {
				sawUser = true
			}
		case acpBlockThought:
			if strings.Contains(b.Text.String(), "Need to read foo.go") {
				sawThink = true
			}
		case acpBlockToolCall:
			if b.ToolName == "read_file" && strings.Contains(b.Text.String(), "package foo") {
				sawToolWithOut = true
			}
		case acpBlockAssistant:
			if strings.Contains(b.Text.String(), "defines package foo") {
				sawAssistant = true
			}
		}
	}
	if !sawUser || !sawThink || !sawToolWithOut || !sawAssistant {
		t.Fatalf("lossless replay incomplete: user=%v think=%v tool=%v assistant=%v", sawUser, sawThink, sawToolWithOut, sawAssistant)
	}
	if a.acp.nativeUsage.OutputTokens != 140 {
		t.Fatalf("expected restored cumulative OutputTokens=140, got %d", a.acp.nativeUsage.OutputTokens)
	}

	// Verify tiny-terminal ResetFrameGeometry guard on History modal.
	a.openAgentHistoryModal("sess-rich-1")
	mt.SetSize(vt.Coord{X: 16, Y: 5})
	a.screen.Sync()
	a.draw()
	if a.modal.agentHistory().DetailRect != (rect{}) || len(a.modal.agentHistory().Actions) != 0 {
		t.Fatalf("expected History modal frame rects reset on tiny terminal")
	}
}

func TestAgentControlCenterTabsSkillsMCPAndTinyTerminalGuard(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()

	// Seed a workspace skill so Skills tab has an item.
	skillDir := filepath.Join(a.root, ".sunbook", "skills", "go-check")
	_ = os.MkdirAll(skillDir, 0o755)
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: go-check\ndescription: Run go vet and tests\n---\nRun go test ./...\n"), 0o644)

	a.configureNativeAgent()
	if a.modal == nil || modalKindOf(a.modal) != modalKindAgentConfig || !strings.Contains(a.modal.Title, "Configure SunBook Native Agent") {
		t.Fatalf("expected Agent Control Center modal, got %+v", a.modal)
	}
	a.draw()
	cm := a.modal.agentConfig()
	if cm == nil || cm.ActiveTab != agentTabProviders || len(cm.Tabs) < 5 || cm.DetailRect.W <= 0 {
		t.Fatalf("expected 5 tabs & split detail pane, got tab=%q tabs=%d rect=%+v", cm.ActiveTab, len(cm.Tabs), cm.DetailRect)
	}

	// Switch through tabs via keyboard ('2' Harness, '3' Skills, '4' MCP, '5' ACP).
	for _, tc := range []struct {
		key  string
		want string
	}{
		{"2", agentTabHarness},
		{"3", agentTabSkills},
		{"4", agentTabMCP},
		{"5", agentTabACP},
	} {
		a.modalKey(tcell.NewEventKey(tcell.KeyRune, tc.key, 0), tc.key)
		a.draw()
		if a.modal.agentConfig().ActiveTab != tc.want {
			t.Fatalf("key %q expected tab %q, got %q", tc.key, tc.want, a.modal.agentConfig().ActiveTab)
		}
	}

	// Skills tab: toggle disable/enable persists to config.
	a.openAgentConfigModal(agentTabSkills, "go-check")
	a.toggleSkillDisabled("go-check")
	if !a.cfg.NativeAgent.Skills.IsDisabled("go-check") {
		t.Fatal("expected go-check skill disabled after toggle")
	}
	a.toggleSkillDisabled("go-check")
	if a.cfg.NativeAgent.Skills.IsDisabled("go-check") {
		t.Fatal("expected go-check skill re-enabled after second toggle")
	}

	// MCP tab: save & remove MCP server + save 0600 MCP secret.
	a.saveAndReconcileMCPServer("my-mcp", config.MCPServerConfig{
		Transport: "http",
		URL:       "https://mcp.example.com/rpc",
	})
	if _, ok := a.cfg.NativeAgent.MCPServers["my-mcp"]; !ok {
		t.Fatal("expected my-mcp saved in config")
	}
	a.editMCPServerSecret("my-mcp")
	if a.modal == nil || !a.modal.Secret || a.modal.Submit == nil {
		t.Fatal("expected secret input modal for MCP auth")
	}
	a.modal.Submit("Bearer mcp-tok-99", 0)
	bundle, err := config.LoadAllAgentSecrets(a.cfg.FilePath)
	myMCPEntry := config.DiscoveredMCPServer{
		ID:     "my-mcp",
		Source: "global",
		Config: a.cfg.NativeAgent.MCPServers["my-mcp"],
	}
	resolvedSec, rebindReq := config.ResolveBoundMCPSecrets(myMCPEntry, bundle.MCPSecrets)
	if err != nil || rebindReq || resolvedSec["Authorization"] != "Bearer mcp-tok-99" {
		t.Fatalf("expected bound MCP secret persisted to 0600 sidecar, got (%v, rebind=%v, err=%v)", resolvedSec, rebindReq, err)
	}
	// Editing URL breaks credential binding until re-bound.
	changedEntry := myMCPEntry
	changedEntry.Config.URL = "https://other.example.com/rpc"
	if sec, needsRebind := config.ResolveBoundMCPSecrets(changedEntry, bundle.MCPSecrets); len(sec) != 0 || !needsRebind {
		t.Fatalf("expected URL change to require credential re-binding, got (%v, rebind=%v)", sec, needsRebind)
	}
	a.removeMCPServer("my-mcp")
	if _, ok := a.cfg.NativeAgent.MCPServers["my-mcp"]; ok {
		t.Fatal("expected my-mcp removed")
	}

	// Tiny terminal ResetFrameGeometry guard on Control Center modal.
	a.openAgentConfigModal(agentTabProviders, "")
	mt.SetSize(vt.Coord{X: 16, Y: 5})
	a.screen.Sync()
	a.draw()
	if a.modal.agentConfig().DetailRect != (rect{}) || len(a.modal.agentConfig().Tabs) != 0 || len(a.modal.agentConfig().Actions) != 0 {
		t.Fatalf("expected Agent Control Center rects cleared on tiny terminal")
	}
}

type countingPreviewBackend struct {
	workspace.Backend
	previewCalls atomic.Int32
}

func (b *countingPreviewBackend) ReadPreview(ctx context.Context, path string, maxBytes int64) (workspace.PreviewData, error) {
	b.previewCalls.Add(1)
	return b.Backend.ReadPreview(ctx, path, maxBytes)
}

func TestAgentMCPBadgeCachesEmptyAndPopulatedWorkspaceDiscovery(t *testing.T) {
	a, _ := testApp(t)
	spy := &countingPreviewBackend{Backend: a.workspace()}
	a.ws = spy
	a.openACPPanel()
	a.ensureACP().agentID = config.NativeAgentID

	// 1. Empty workspace: calling agentMCPCounts/draw must NOT read workspace MCP files synchronously on UI thread,
	// and once the single background refresh completes, repeated redraws must reuse the cached empty result.
	conn, tot := a.agentMCPCounts()
	if conn != 0 || tot != 0 {
		t.Fatalf("initial counts = (%d, %d), want (0, 0)", conn, tot)
	}
	if !drainUpdates(a, 2*time.Second, func() bool {
		return a.acp != nil && a.acp.mcpWorkspaceLoaded && !a.acp.mcpWorkspaceLoading
	}) {
		t.Fatal("background workspace MCP discovery did not settle")
	}
	afterFirst := spy.previewCalls.Load()
	if afterFirst != 2 {
		t.Fatalf("expected exactly 2 ReadPreview calls (.mcp.json + .sunbook/mcp.json), got %d", afterFirst)
	}
	for i := 0; i < 5; i++ {
		a.agentMCPCounts()
		a.draw()
	}
	if got := spy.previewCalls.Load(); got != afterFirst {
		t.Fatalf("expected cached empty workspace MCP result with 0 extra reads during redraws, got %d -> %d", afterFirst, got)
	}

	// 2. Adding .sunbook/mcp.json + config reload triggers one background refresh and caches populated result.
	if err := os.MkdirAll(filepath.Join(a.root, ".sunbook"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.root, ".sunbook", "mcp.json"), []byte(`{"mcpServers":{"proj":{"transport":"http","url":"https://proj.local/rpc"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a.onNativeAgentConfigReloaded()
	if !drainUpdates(a, 2*time.Second, func() bool {
		return a.acp != nil && a.acp.mcpWorkspaceLoaded && len(a.acp.mcpWorkspaceCache) == 1
	}) {
		t.Fatal("background workspace MCP reload did not populate cache")
	}
	afterReload := spy.previewCalls.Load()
	conn, tot = a.agentMCPCounts()
	if conn != 0 || tot != 1 {
		t.Fatalf("counts after reload = (%d, %d), want (0, 1)", conn, tot)
	}
	for i := 0; i < 4; i++ {
		a.agentMCPCounts()
		a.draw()
	}
	if got := spy.previewCalls.Load(); got != afterReload {
		t.Fatalf("expected cached populated workspace MCP result with 0 extra reads, got %d -> %d", afterReload, got)
	}
}

func TestReconcileActiveNativeMCPAsyncClonesMutableMaps(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.AgentSecrets = map[string]string{"anthropic": "sk-test-race"}
	a.nativeProviderFactory = func(_ string, _ config.LLMProviderConfig, _, _ string) (llm.Provider, error) {
		return &uiMockProvider{}, nil
	}
	a.startNativeAgentSession("")
	if a.acp == nil || a.acp.nativeSession == nil {
		t.Fatal("expected native session started")
	}
	defer a.stopACPSessionSync(true)

	// Concurrently fire background reconciles while mutating MCPServers and AgentMCPSecrets maps in place on UI thread.
	for i := 0; i < 25; i++ {
		id := "srv"
		cfg := config.MCPServerConfig{
			Transport: "http",
			URL:       "https://disabled.local/rpc",
			Headers:   map[string]string{"X-Iter": string(rune('a' + (i % 26)))},
			Disabled:  true,
		}
		if a.cfg.NativeAgent.MCPServers == nil {
			a.cfg.NativeAgent.MCPServers = map[string]config.MCPServerConfig{}
		}
		a.cfg.NativeAgent.MCPServers[id] = cfg
		entry := config.DiscoveredMCPServer{ID: id, Source: "global", Config: cfg}
		a.cfg.AgentMCPSecrets = config.SetBoundMCPSecret(a.cfg.AgentMCPSecrets, entry, "Authorization", "Bearer tok")
		a.reconcileActiveNativeMCPAsync()
		// Immediately mutate maps in place while background goroutine enumerates its snapshot.
		cfg.Headers["X-Mut"] = "mutated"
		a.cfg.NativeAgent.MCPServers["extra"] = config.MCPServerConfig{Transport: "http", URL: "https://extra.local/rpc", Disabled: true}
		delete(a.cfg.NativeAgent.MCPServers, "extra")
		config.DeleteBoundMCPSecret(a.cfg.AgentMCPSecrets, entry)
	}
	drainUpdates(a, 500*time.Millisecond, func() bool { return false })
}

func TestAgentMCPWorkspaceWatcherRefreshesIdleCacheOnCreateWriteDelete(t *testing.T) {
	a, _ := testApp(t)
	spy := &countingPreviewBackend{Backend: a.workspace()}
	a.ws = spy
	a.openACPPanel()
	a.ensureACP().agentID = config.NativeAgentID

	// 1. Prime idle cache with an empty workspace.
	a.agentMCPCounts()
	if !drainUpdates(a, 2*time.Second, func() bool {
		return a.acp != nil && a.acp.mcpWorkspaceLoaded && !a.acp.mcpWorkspaceLoading
	}) {
		t.Fatal("initial empty workspace MCP discovery did not settle")
	}
	if _, tot := a.agentMCPCounts(); tot != 0 {
		t.Fatalf("expected 0 servers initially, got %d", tot)
	}

	// 2. Create .mcp.json and deliver normal watcher WatchCreate event (no config.json reload).
	rootMCP := filepath.Join(a.root, ".mcp.json")
	if err := os.WriteFile(rootMCP, []byte(`{"mcpServers":{"from-root":{"transport":"http","url":"https://root.local/rpc"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a.handleWatchBatch(workspace.WatchBatch{
		Events: []workspace.WatchEvent{{Path: rootMCP, Op: workspace.WatchCreate}},
	})
	if !drainUpdates(a, 2*time.Second, func() bool {
		return a.acp != nil && a.acp.mcpWorkspaceLoaded && len(a.acp.mcpWorkspaceCache) == 1
	}) {
		t.Fatal("watcher WatchCreate on .mcp.json did not refresh idle MCP cache")
	}
	a.openAgentConfigModal(agentTabMCP, "")
	if _, tot := a.agentMCPCounts(); tot != 1 {
		t.Fatalf("expected 1 MCP server after .mcp.json create, got %d", tot)
	}

	// 3. Modify .mcp.json (WatchWrite) to add a second server.
	if err := os.WriteFile(rootMCP, []byte(`{"mcpServers":{"from-root":{"transport":"http","url":"https://root.local/rpc"},"second":{"transport":"http","url":"https://second.local/rpc"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a.handleWatchBatch(workspace.WatchBatch{
		Events: []workspace.WatchEvent{{Path: rootMCP, Op: workspace.WatchWrite}},
	})
	if !drainUpdates(a, 2*time.Second, func() bool {
		return a.acp != nil && a.acp.mcpWorkspaceLoaded && len(a.acp.mcpWorkspaceCache) == 2
	}) {
		t.Fatal("watcher WatchWrite on .mcp.json did not refresh idle MCP cache")
	}

	// 4. Create .sunbook/mcp.json and deliver WatchCreate event.
	sbDir := filepath.Join(a.root, ".sunbook")
	if err := os.MkdirAll(sbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sbMCP := filepath.Join(sbDir, "mcp.json")
	if err := os.WriteFile(sbMCP, []byte(`{"mcpServers":{"from-sunbook":{"transport":"http","url":"https://sb.local/rpc"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a.handleWatchBatch(workspace.WatchBatch{
		Events: []workspace.WatchEvent{{Path: sbMCP, Op: workspace.WatchCreate}},
	})
	if !drainUpdates(a, 2*time.Second, func() bool {
		return a.acp != nil && a.acp.mcpWorkspaceLoaded && len(a.acp.mcpWorkspaceCache) == 3
	}) {
		t.Fatal("watcher WatchCreate on .sunbook/mcp.json did not refresh idle MCP cache")
	}

	// 5. Delete both files and deliver WatchRemove events.
	_ = os.Remove(rootMCP)
	_ = os.Remove(sbMCP)
	a.handleWatchBatch(workspace.WatchBatch{
		Events: []workspace.WatchEvent{
			{Path: rootMCP, Op: workspace.WatchRemove},
			{Path: sbMCP, Op: workspace.WatchRemove},
		},
	})
	if !drainUpdates(a, 2*time.Second, func() bool {
		return a.acp != nil && a.acp.mcpWorkspaceLoaded && len(a.acp.mcpWorkspaceCache) == 0
	}) {
		t.Fatal("watcher WatchRemove on workspace MCP files did not clear idle MCP cache")
	}
	if _, tot := a.agentMCPCounts(); tot != 0 {
		t.Fatalf("expected 0 servers after removal, got %d", tot)
	}
}
