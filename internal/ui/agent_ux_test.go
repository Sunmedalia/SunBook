package ui

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

func agentPanelRowText(a *App, y, x0, x1 int) string {
	var sb strings.Builder
	for x := x0; x < x1; x++ {
		str, _, _ := a.screen.Get(x, y)
		if str == "" {
			sb.WriteByte(' ')
		} else {
			sb.WriteString(str)
		}
	}
	return sb.String()
}

func flattenMarkdownLines(lines []markdownLine) string {
	var sb strings.Builder
	for i, l := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		for _, r := range l {
			sb.WriteString(r.Text)
		}
	}
	return sb.String()
}

func TestAgentUXCleanComposerAndFooterPills(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.DefaultAgent = config.NativeAgentID
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = config.NativeAgentID
	st.agentName = "SunBook Native"
	st.attachActiveFile = false
	st.attachSelection = false
	st.attachDiagnostics = false
	st.pinnedChips = nil
	a.syncNativeAgentIdleMetadata()
	a.draw()

	// Without chips, composer hides the redundant "Context: none..." row so input starts at composerRect.Y.
	if st.inputRect.Y != st.composerRect.Y {
		t.Fatalf("expected inputRect.Y == composerRect.Y (%d) when no chips, got %d", st.composerRect.Y, st.inputRect.Y)
	}
	var panelBuf strings.Builder
	for y := st.panelRect.Y; y < st.panelRect.Y+st.panelRect.H; y++ {
		panelBuf.WriteString(agentPanelRowText(a, y, st.panelRect.X, st.panelRect.X+st.panelRect.W))
		panelBuf.WriteByte('\n')
	}
	rendered := panelBuf.String()
	if strings.Contains(rendered, "Context: none") {
		t.Fatalf("composer should not render 'Context: none' clutter:\n%s", rendered)
	}
	if strings.Contains(rendered, "Ctrl+J Newline") || strings.Contains(rendered, "Enter Send") {
		t.Fatalf("composer footer should not render verbose shortcut hints:\n%s", rendered)
	}
	if !strings.Contains(rendered, "Ask agent…") {
		t.Fatalf("expected concise 'Ask agent…' placeholder in empty composer:\n%s", rendered)
	}

	// Mode, Model, Effort, and Context controls must live on the footer row below the input box.
	footerY := st.composerRect.Y + st.composerRect.H - 1
	found := map[string]bool{}
	for _, qh := range st.quickHits {
		if qh.Y == footerY {
			found[qh.Command] = true
		}
		if qh.Command == "acp.mode" || qh.Command == "acp.modeDropdown" {
			if qh.Y != footerY {
				t.Fatalf("expected Mode pill on footer row %d, got row %d", footerY, qh.Y)
			}
		}
	}
	for _, want := range []string{"acp.modeDropdown", "agent.chooseModel", "agent.effortDropdown"} {
		if !found[want] {
			t.Fatalf("expected footer pill %q on row %d, got quickHits=%+v", want, footerY, st.quickHits)
		}
	}

	// Pinning a chip dynamically allocates the top chips row again.
	st.pinnedChips = append(st.pinnedChips, acpContextChip{Kind: "skill", SkillID: "demo", Label: "skill:demo", Pinned: true})
	a.draw()
	if st.inputRect.Y != st.composerRect.Y+1 {
		t.Fatalf("expected inputRect.Y == composerRect.Y+1 (%d) with active chip, got %d", st.composerRect.Y+1, st.inputRect.Y)
	}
}

func TestAgentUXEffortAndModeDropdownsAndShiftTab(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.DefaultAgent = config.NativeAgentID
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = config.NativeAgentID
	st.modes = harness.AvailableModes("auto")
	a.syncNativeAgentIdleMetadata()
	a.draw()

	findPill := func(cmd string) acpQuickPillHit {
		for _, qh := range st.quickHits {
			if qh.Command == cmd {
				return qh
			}
		}
		t.Fatalf("quick pill %q not found in %+v", cmd, st.quickHits)
		return acpQuickPillHit{}
	}

	// 1. Clicking Effort pill opens anchored dropdown overlay with 5 options.
	effPill := findPill("agent.effortDropdown")
	click(a, effPill.X0+1, effPill.Y)
	a.draw()
	if !(acpDropdownOverlay{}).Active(a) || st.dropdown == nil || st.dropdown.Kind != "effort" || len(st.dropdown.Items) != 5 {
		t.Fatalf("expected effort dropdown with 5 items, got %+v", st.dropdown)
	}
	// Select "high" (index 3) via mouse click on its list row.
	click(a, st.dropdown.List.X+2, st.dropdown.List.Y+3)
	a.draw()
	if st.dropdown != nil {
		t.Fatal("expected effort dropdown to close after selection")
	}
	if a.cfg.NativeAgent.ReasoningEffort != "high" {
		t.Fatalf("ReasoningEffort = %q, want high", a.cfg.NativeAgent.ReasoningEffort)
	}

	// 2. Clicking Mode pill opens dropdown with exactly 3 core modes (Auto, Plan, Bypass).
	modePill := findPill("acp.modeDropdown")
	click(a, modePill.X0+1, modePill.Y)
	a.draw()
	if !(acpDropdownOverlay{}).Active(a) || st.dropdown == nil || st.dropdown.Kind != "mode" || len(st.dropdown.Items) != 3 {
		t.Fatalf("expected mode dropdown with 3 items, got %+v", st.dropdown)
	}
	// Select Bypass (index 2) via keyboard ('3').
	a.overlays.HandleKey(a, tcell.NewEventKey(tcell.KeyRune, "3", 0), "3")
	if st.dropdown != nil {
		t.Fatal("expected mode dropdown closed after selecting item")
	}
	if st.modes.CurrentModeID != "bypass" {
		t.Fatalf("CurrentModeID = %q, want bypass", st.modes.CurrentModeID)
	}

	// 3. Shift+Tab in acpInput cycles modes: bypass -> auto -> plan -> bypass.
	a.focus = "acpInput"
	a.acpInputKey(tcell.NewEventKey(tcell.KeyBacktab, "", 0), "backtab")
	if st.modes.CurrentModeID != "auto" {
		t.Fatalf("after 1st Shift+Tab want auto, got %q", st.modes.CurrentModeID)
	}
	a.acpInputKey(tcell.NewEventKey(tcell.KeyBacktab, "", 0), "backtab")
	if st.modes.CurrentModeID != "plan" {
		t.Fatalf("after 2nd Shift+Tab want plan, got %q", st.modes.CurrentModeID)
	}
	a.acpInputKey(tcell.NewEventKey(tcell.KeyBacktab, "", 0), "backtab")
	if st.modes.CurrentModeID != "bypass" {
		t.Fatalf("after 3rd Shift+Tab want bypass, got %q", st.modes.CurrentModeID)
	}

	// 4. Tiny terminal clears dropdown Rect/List and dismisses overlay cleanly.
	a.openACPEffortDropdown(effPill.X0, effPill.Y)
	a.draw()
	dd := st.dropdown
	if dd == nil || dd.Rect.W == 0 {
		t.Fatal("expected drawn dropdown rect")
	}
	mt.SetSize(vt.Coord{X: 16, Y: 5})
	a.screen.Sync()
	a.draw()
	if dd.Rect != (rect{}) || dd.List != (rect{}) || st.dropdown != nil {
		t.Fatalf("expected tiny terminal to clear and dismiss acpDropdown, got dd=%+v st.dropdown=%v", dd, st.dropdown)
	}
}

func TestAgentUXAPIKeyAutoFetchModelsAndSelect(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()

	var gotKey string
	a.nativeModelsFetcher = func(_ context.Context, provID string, _ config.LLMProviderConfig, apiKey, _ string) ([]llm.RemoteModel, error) {
		gotKey = apiKey
		return []llm.RemoteModel{
			{ID: "claude-sonnet-4-6", ContextWindow: 1000000, MaxOutputTokens: 32000},
			{ID: "claude-haiku-4-5", ContextWindow: 200000, MaxOutputTokens: 16384},
		}, nil
	}

	// Saving an API key automatically triggers /models fetch and opens the searchable model picker.
	a.editNativeAgentAPIKey("anthropic")
	if a.modal == nil || a.modal.Submit == nil {
		t.Fatal("expected API key modal")
	}
	a.modal.Submit("sk-ant-live-key", 0)

	waitNativeAgentUntil(t, a, 2*time.Second, func() bool {
		return a.modal != nil && strings.Contains(a.modal.Title, "Select Model") && len(a.fetchedNativeModels["anthropic"]) == 2
	})
	if gotKey != "sk-ant-live-key" {
		t.Fatalf("fetcher received apiKey=%q, want sk-ant-live-key", gotKey)
	}
	if !a.modal.InputEnabled || !a.modal.Filter {
		t.Fatal("expected searchable filterable model picker modal")
	}

	// Locate and select the fetched claude-sonnet-4-6 model directly from the picker.
	picked := false
	for _, it := range a.modal.Items {
		if strings.HasPrefix(it.Label, "claude-sonnet-4-6") && strings.Contains(it.Detail, "live") {
			it.Action()
			picked = true
			break
		}
	}
	if !picked {
		t.Fatalf("fetched model claude-sonnet-4-6 not found in picker items: %+v", a.modal.Items)
	}
	if a.cfg.NativeAgent.DefaultModel != "claude-sonnet-4-6" {
		t.Fatalf("DefaultModel = %q, want claude-sonnet-4-6", a.cfg.NativeAgent.DefaultModel)
	}
	mi := llm.ResolveModelInfoWithOverrides("claude-sonnet-4-6", a.cfg.NativeAgent.Providers["anthropic"], a.cfg.NativeAgent.ContextWindow, a.cfg.NativeAgent.MaxOutputTokens)
	if mi.ContextWindow != 1000000 || mi.MaxOutputTokens != 32000 {
		t.Fatalf("expected server-reported model metadata saved, got %+v", mi)
	}
}

func TestAgentUXLiveContextWindowAndAutoCompactUpdate(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.NativeAgent.DefaultProvider = "anthropic"
	a.cfg.NativeAgent.DefaultModel = "claude-sonnet-4-5"
	a.cfg.AgentSecrets = map[string]string{"anthropic": "sk-test-ctx"}
	a.nativeProviderFactory = func(_ string, _ config.LLMProviderConfig, _, _ string) (llm.Provider, error) {
		return &uiMockProvider{}, nil
	}

	a.startNativeAgentSession("")
	if a.acp == nil || a.acp.nativeSession == nil {
		t.Fatal("expected live native session")
	}
	defer a.stopACPSessionSync(true)
	origSess := a.acp.nativeSession

	// Open context quick menu and set Context Window to 400K without restarting session.
	a.openNativeAgentContextQuickMenu()
	if a.modal == nil || !strings.Contains(a.modal.Title, "Context") {
		t.Fatalf("expected context quick menu, got %+v", a.modal)
	}
	a.modal.Items[0].Action() // Context Window picker
	applied400K := false
	for _, it := range a.modal.Items {
		if strings.HasPrefix(it.Label, "400K") {
			it.Action()
			applied400K = true
			break
		}
	}
	if !applied400K {
		t.Fatal("400K preset not found in context window picker")
	}
	if a.acp.nativeSession != origSess {
		t.Fatal("updating context window should hot-apply without restarting native session")
	}
	if a.acp.nativeCtxWindow != 400000 {
		t.Fatalf("nativeCtxWindow = %d, want 400000", a.acp.nativeCtxWindow)
	}

	// Toggle Auto-Compact off live via quick menu.
	a.openNativeAgentContextQuickMenu()
	a.modal.Items[2].Action()
	if a.cfg.NativeAgent.EffectiveAutoCompact() {
		t.Fatal("expected AutoCompact toggled off")
	}
	if a.acp.nativeSession != origSess {
		t.Fatal("toggling AutoCompact should not restart native session")
	}
}

func TestAgentUXThinkingVsIntermediateVsResultVisualHierarchy(t *testing.T) {
	a, _ := testApp(t)
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = config.NativeAgentID
	st.nativeModel = "claude-sonnet-4-5"

	a.appendACPUserBlock("Fix the bug", nil)
	a.applyNativeAgentEvent(harness.Event{
		Kind:      harness.EventThinkingDelta,
		MessageID: "m1",
		Text:      "Checking the root cause carefully.",
	})
	// Pre-tool narration.
	a.applyNativeAgentEvent(harness.Event{
		Kind:      harness.EventTextDelta,
		MessageID: "m1",
		Text:      "Let me read main.go first.",
	})
	// Tool call marks preceding assistant text as intermediate.
	a.applyNativeAgentEvent(harness.Event{
		Kind:       harness.EventToolStart,
		ToolCallID: "tc-1",
		ToolName:   "read_file",
		ToolKind:   "read",
		Title:      "read_file main.go",
		Status:     "in_progress",
	})
	a.applyNativeAgentEvent(harness.Event{
		Kind:       harness.EventToolDone,
		ToolCallID: "tc-1",
		ToolName:   "read_file",
		ToolKind:   "read",
		Title:      "read_file main.go",
		Status:     "completed",
	})
	// Final result message.
	a.applyNativeAgentEvent(harness.Event{
		Kind:      harness.EventTextDelta,
		MessageID: "m2",
		Text:      "Fixed the bug in main.go.",
	})
	a.finalizeStreamingAssistants()

	if len(st.blocks) != 5 {
		t.Fatalf("expected 5 blocks (user, thought, intermediate, tool, result), got %d", len(st.blocks))
	}
	thought := st.blocks[1]
	inter := st.blocks[2]
	finalRes := st.blocks[4]

	if !thought.Collapsed {
		t.Fatal("expected thought auto-collapsed once text/tool began")
	}
	collapsedThoughtTxt := flattenMarkdownLines(a.renderACPBlockLines(thought, 60))
	if !strings.Contains(collapsedThoughtTxt, "▸ Thought") || strings.Contains(collapsedThoughtTxt, "[click/Enter]") {
		t.Fatalf("unexpected collapsed thought render: %q", collapsedThoughtTxt)
	}
	thought.Collapsed = false
	thought.Rev++
	expandedThoughtTxt := flattenMarkdownLines(a.renderACPBlockLines(thought, 60))
	if !strings.Contains(expandedThoughtTxt, "┆ ") || strings.Contains(expandedThoughtTxt, "╭─") {
		t.Fatalf("expected recessed dotted rail '┆ ' without heavy box for expanded thought, got:\n%s", expandedThoughtTxt)
	}

	if !inter.Intermediate {
		t.Fatal("expected pre-tool assistant narration marked Intermediate=true")
	}
	interTxt := flattenMarkdownLines(a.renderACPBlockLines(inter, 60))
	if !strings.Contains(interTxt, "│ ") || strings.Contains(interTxt, "✦") || strings.Contains(interTxt, "Result") {
		t.Fatalf("expected intermediate narration on quiet rail without Result header, got:\n%s", interTxt)
	}

	if finalRes.Intermediate || !finalRes.HasPriorProcess {
		t.Fatalf("expected final answer Intermediate=false HasPriorProcess=true, got inter=%v prior=%v", finalRes.Intermediate, finalRes.HasPriorProcess)
	}
	finalTxt := flattenMarkdownLines(a.renderACPBlockLines(finalRes, 60))
	if !strings.Contains(finalTxt, "── Result ") || !strings.Contains(finalTxt, "▎ ✦ Result") {
		t.Fatalf("expected clear Result separator and accent header on final output, got:\n%s", finalTxt)
	}
}

func TestAgentUXWaitDiagnosticsSkipsUnattachedFileImmediately(t *testing.T) {
	a, _ := testApp(t)
	fakeClient := attachFakeLSP(t, a, map[string]any{}, func(string, json.RawMessage) (any, error) {
		return nil, nil
	})
	a.clients["go"] = fakeClient
	host := newUIAgentHost(a, 1, "SunBook Native", nil)

	// Drive a.updates in background while WaitDiagnosticsAfterEdit posts its probe.
	stopCh := make(chan struct{})
	go func() {
		for {
			select {
			case fn := <-a.updates:
				fn()
			case <-stopCh:
				return
			}
		}
	}()
	defer close(stopCh)

	start := time.Now()
	_, err := host.WaitDiagnosticsAfterEdit(context.Background(), filepath.Join(a.root, "README.md"), 450*time.Millisecond)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if elapsed >= 150*time.Millisecond {
		t.Fatalf("expected 0ms skip for markdown file with only Go LSP attached, took %v", elapsed)
	}
}

func TestAgentUXHelpShortcutsIncludesAgentPanelSection(t *testing.T) {
	a, _ := testApp(t)
	a.help()
	if a.modal == nil {
		t.Fatal("expected Keyboard Shortcuts modal")
	}
	body := strings.Join(a.modal.Body, "\n")
	for _, needle := range []string{"AI AGENT PANEL", "Ctrl+Shift+A", "Shift+Tab (Composer)", "Footer pills"} {
		if !strings.Contains(body, needle) {
			t.Fatalf("Keyboard Shortcuts help missing %q", needle)
		}
	}
}
