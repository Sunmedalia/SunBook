package ui

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/acp"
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

	// Without chips, composer hides the redundant "Context: none..." row so input starts at composerRect.Y,
	// and the input box is 2 rows tall by default.
	if st.inputRect.Y != st.composerRect.Y {
		t.Fatalf("expected inputRect.Y == composerRect.Y (%d) when no chips, got %d", st.composerRect.Y, st.inputRect.Y)
	}
	if st.inputRect.H != 2 {
		t.Fatalf("expected default empty composer input box height == 2 rows, got %d", st.inputRect.H)
	}
	headerRow2 := agentPanelRowText(a, st.headerRect.Y+1, st.headerRect.X, st.headerRect.X+st.headerRect.W)
	if !strings.Contains(headerRow2, "History") || strings.Contains(headerRow2, " Hist ") {
		t.Fatalf("expected Header Row 2 to show 'History' instead of 'Hist', got %q", headerRow2)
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

	// Mode, Model, Effort, and CTX/Cache bar charts all live on the same single footer row
	// when the panel has standard width (>= 40 cols), with CTX and Cache directly right of Effort.
	st.width = 58
	st.nativeLastPrompt = 60000
	st.nativeCtxWindow = 200000
	st.nativeUsage = llm.Usage{InputTokens: 2000, CacheReadTokens: 18000}
	a.draw()

	footerY := st.composerRect.Y + st.composerRect.H - 1
	foundFooter := map[string]acpQuickPillHit{}
	for _, qh := range st.quickHits {
		if qh.Y == footerY {
			foundFooter[qh.Command] = qh
		}
	}
	for _, want := range []string{"acp.modeDropdown", "agent.chooseModel", "agent.effortDropdown", "agent.contextSettings"} {
		if _, ok := foundFooter[want]; !ok {
			t.Fatalf("expected footer control %q on row %d, got quickHits=%+v", want, footerY, st.quickHits)
		}
	}
	effPill := foundFooter["agent.effortDropdown"]
	ctxPill := foundFooter["agent.contextSettings"]
	if ctxPill.Y != effPill.Y || ctxPill.X0 < effPill.X1 {
		t.Fatalf("expected CTX bar chart on same row and right of Effort pill (effort=%+v ctx=%+v)", effPill, ctxPill)
	}
	footerRow := agentPanelRowText(a, footerY, st.composerRect.X+1, st.composerRect.X+st.composerRect.W-1)
	if !strings.Contains(footerRow, "CTX") || !strings.Contains(footerRow, "█") || !strings.Contains(footerRow, "30%") {
		t.Fatalf("expected CTX bar chart on footer row, got %q", footerRow)
	}
	if !strings.Contains(footerRow, "90%") {
		t.Fatalf("expected Cache hit-rate bar chart beside CTX on footer row, got %q", footerRow)
	}
	ctxIdx := strings.Index(footerRow, "CTX")
	cacheIdx := strings.Index(footerRow, "90%")
	if ctxIdx < 0 || cacheIdx <= ctxIdx {
		t.Fatalf("expected Cache bar chart directly right of CTX on same row, got %q (ctxIdx=%d cacheIdx=%d)", footerRow, ctxIdx, cacheIdx)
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

	// 2. Clicking Mode pill opens dropdown with 4 modes (Auto, Plan, Ask, Bypass).
	modePill := findPill("acp.modeDropdown")
	click(a, modePill.X0+1, modePill.Y)
	a.draw()
	if !(acpDropdownOverlay{}).Active(a) || st.dropdown == nil || st.dropdown.Kind != "mode" || len(st.dropdown.Items) != 4 {
		t.Fatalf("expected mode dropdown with 4 items (Auto, Plan, Ask, Bypass), got %+v", st.dropdown)
	}
	// Select Ask (index 2) via keyboard ('3').
	a.overlays.HandleKey(a, tcell.NewEventKey(tcell.KeyRune, "3", 0), "3")
	if st.dropdown != nil {
		t.Fatal("expected mode dropdown closed after selecting Ask")
	}
	if st.modes.CurrentModeID != "ask" {
		t.Fatalf("CurrentModeID = %q, want ask", st.modes.CurrentModeID)
	}
	// Reopen and select Bypass (index 3) via keyboard ('4').
	a.draw()
	modePill = findPill("acp.modeDropdown")
	click(a, modePill.X0+1, modePill.Y)
	a.draw()
	a.overlays.HandleKey(a, tcell.NewEventKey(tcell.KeyRune, "4", 0), "4")
	if st.modes.CurrentModeID != "bypass" {
		t.Fatalf("CurrentModeID = %q, want bypass", st.modes.CurrentModeID)
	}

	// 3. Shift+Tab in acpInput cycles modes: bypass -> auto -> plan -> ask -> bypass.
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
	if st.modes.CurrentModeID != "ask" {
		t.Fatalf("after 3rd Shift+Tab want ask, got %q", st.modes.CurrentModeID)
	}
	a.acpInputKey(tcell.NewEventKey(tcell.KeyBacktab, "", 0), "backtab")
	if st.modes.CurrentModeID != "bypass" {
		t.Fatalf("after 4th Shift+Tab want bypass, got %q", st.modes.CurrentModeID)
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
	if !strings.Contains(finalTxt, "── ✦ Result") {
		t.Fatalf("expected single unified Result header on final output, got:\n%s", finalTxt)
	}
	if strings.Count(finalTxt, "Result") != 1 {
		t.Fatalf("expected Result label to appear exactly once (no duplicate Result), got:\n%s", finalTxt)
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

func TestAgentUXPermissionMinimizeReopenViaStatusBarHeaderAndBanner(t *testing.T) {
	a, _ := testApp(t)
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = config.NativeAgentID
	st.state = acp.StateWaitingPermission
	st.permQueue.Enqueue("SunBook Native", acp.RequestPermissionParams{
		SessionID: "s1",
		ToolCall:  acp.ToolCallSummary{ToolCallID: "tc1", Title: "Run go test", Kind: "execute"},
		Options: []acp.PermissionOption{
			{OptionID: "allow", Name: "Allow once", Kind: acp.PermissionAllowOnce},
			{OptionID: "reject", Name: "Reject", Kind: acp.PermissionRejectOnce},
		},
	})
	a.draw()
	if !(acpPermissionOverlay{}).Active(a) {
		t.Fatal("expected permission overlay active initially")
	}

	// 1. Clicking outside overlay minimizes it cleanly.
	click(a, 0, 0)
	a.draw()
	if !st.permMinimized || (acpPermissionOverlay{}).Active(a) {
		t.Fatal("expected clicking outside permission overlay to minimize it")
	}

	// 2. Clicking status bar "⚠ ACP: 1 perm" badge via real hitboxes reopens overlay.
	var statusPermBtn *button
	_, sh := a.screen.Size()
	for i := range a.buttons {
		if a.buttons[i].Command == "acp.permission" && a.buttons[i].Y == sh-1 {
			statusPermBtn = &a.buttons[i]
			break
		}
	}
	if statusPermBtn == nil {
		t.Fatalf("expected status bar acp.permission button on row %d, got buttons=%+v", sh-1, a.buttons)
	}
	click(a, statusPermBtn.X+1, statusPermBtn.Y)
	a.draw()
	if st.permMinimized || !(acpPermissionOverlay{}).Active(a) {
		t.Fatal("expected clicking status bar permission badge to reopen permission overlay")
	}

	// 3. Minimize again, then reopen via Agent panel Header Row 2 Perm(1) button.
	click(a, 0, 0)
	a.draw()
	if !st.permMinimized {
		t.Fatal("expected permission overlay minimized")
	}
	var hdrPermBtn *button
	for i := range a.buttons {
		if a.buttons[i].Command == "acp.permission" && a.buttons[i].Y == st.headerRect.Y+1 {
			hdrPermBtn = &a.buttons[i]
			break
		}
	}
	if hdrPermBtn == nil {
		t.Fatalf("expected Perm(1) button on header row %d", st.headerRect.Y+1)
	}
	click(a, hdrPermBtn.X+1, hdrPermBtn.Y)
	a.draw()
	if st.permMinimized || !(acpPermissionOverlay{}).Active(a) {
		t.Fatal("expected clicking Header Perm(1) button to reopen permission overlay")
	}

	// 4. Minimize again, then reopen via the minimized permission banner above composer.
	click(a, 0, 0)
	a.draw()
	if !st.permMinimized || st.activityRect.H == 0 {
		t.Fatalf("expected minimized permission activity banner allocated, got permMinimized=%v activityRect=%+v", st.permMinimized, st.activityRect)
	}
	click(a, st.activityRect.X+2, st.activityRect.Y)
	a.draw()
	if st.permMinimized || !(acpPermissionOverlay{}).Active(a) {
		t.Fatal("expected clicking minimized permission banner to reopen permission overlay")
	}
}

func TestAgentUXTranscriptDragSelectCopyAndHarnessModalCopy(t *testing.T) {
	a, _ := testApp(t)
	a.clipboardWriteFn = func(string) bool { return true }
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = config.NativeAgentID
	st.blocks = []*acpTranscriptBlock{
		{ID: "b1", Kind: acpBlockThought, Collapsed: true, Rev: 1},
		{ID: "b2", Kind: acpBlockAssistant, Rev: 1},
	}
	st.blocks[0].Text.WriteString("Internal reasoning note")
	st.blocks[1].Text.WriteString("Check internal/agent/harness/engine.go carefully")
	a.draw()

	// Locate the row containing "engine.go" inside st.renderedLines.
	cr := a.acpContentRect()
	targetRow := -1
	targetColStart := -1
	for i, ml := range st.renderedLines {
		plain := markdownLinePlainText(ml)
		if idx := strings.Index(plain, "engine.go"); idx >= 0 {
			targetRow = i
			targetColStart = idx
			break
		}
	}
	if targetRow < 0 {
		t.Fatalf("expected 'engine.go' in renderedLines, got %d lines", len(st.renderedLines))
	}
	screenY := cr.Y + (targetRow - st.scrollTop)
	x0 := cr.X + targetColStart
	x1 := x0 + len("engine.go") - 1

	// 1. Direct mouse drag-select in normal mode (Copy Mode OFF) copies exact substring.
	a.mouse(tcell.NewEventMouse(x0, screenY, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(x1, screenY, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(x1, screenY, tcell.ButtonNone, 0))
	if !a.copySel.Active || a.copySel.Kind != copyBoxACP {
		t.Fatalf("expected active copyBoxACP selection after drag, got %+v", a.copySel)
	}
	if got := a.clipboard.Internal(); got != "engine.go" {
		t.Fatalf("copied transcript selection = %q, want %q", got, "engine.go")
	}

	// 2. Single click (press + release at same cell) on collapsed thought block still toggles it!
	var thoughtHit *acpBlockHit
	for i := range st.blockHits {
		if st.blockHits[i].Block == st.blocks[0] && st.blockHits[i].Action == "toggle" {
			thoughtHit = &st.blockHits[i]
			break
		}
	}
	if thoughtHit == nil {
		t.Fatalf("expected toggle blockHit for thought block, got %+v", st.blockHits)
	}
	a.mouse(tcell.NewEventMouse(cr.X+1, thoughtHit.Y0, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(cr.X+1, thoughtHit.Y0, tcell.ButtonNone, 0))
	if st.blocks[0].Collapsed {
		t.Fatal("expected single-click on collapsed thought block to expand it")
	}

	// 3. Agent Control Center -> Harness tab supports Ctrl+C detail copy.
	a.openAgentConfigModal(agentTabHarness, "")
	a.draw()
	a.modalKey(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl), "ctrl+c")
	waitNativeAgentUntil(t, a, 2*time.Second, func() bool {
		return strings.Contains(a.clipboard.Internal(), "Harness") || strings.Contains(a.clipboard.Internal(), "Config Key")
	})

	// 4. Read-only text modal (showText) supports Ctrl+C copy.
	a.showText("Tool Details", "line one\nline two")
	a.modalKey(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl), "ctrl+c")
	waitNativeAgentUntil(t, a, 2*time.Second, func() bool {
		return a.clipboard.Internal() == "line one\nline two"
	})
}

type uiTestPipeConn struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (p *uiTestPipeConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *uiTestPipeConn) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *uiTestPipeConn) Close() error {
	_ = p.w.Close()
	return p.r.Close()
}

func TestAgentUXExternalACPConfigOptionsDropdown(t *testing.T) {
	a, _ := testApp(t)
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = "codex"
	st.agentName = "Codex (ACP)"
	st.sessionID = "codex-sess-1"
	st.connectSeq = 1
	st.state = acp.StateReady
	st.modes = &acp.SessionModeState{
		CurrentModeID:  "code",
		AvailableModes: []acp.SessionMode{{ID: "code", Name: "Code"}, {ID: "plan", Name: "Plan"}},
	}
	st.configOptions = []acp.SessionConfigOption{
		{
			ID: "model", Name: "Model", Category: "model", Type: "select", CurrentValue: "gpt-5.4",
			Options: []acp.ConfigOptionValue{
				{Value: "gpt-5.4", Name: "GPT-5.4"},
				{Value: "gpt-5.3-codex", Name: "GPT-5.3 Codex"},
			},
		},
		{
			ID: "reasoning_effort", Name: "Reasoning Effort", Category: "thought_level", Type: "select", CurrentValue: "medium",
			Options: []acp.ConfigOptionValue{
				{Value: "low", Name: "Low"},
				{Value: "medium", Name: "Medium"},
				{Value: "high", Name: "High"},
				{Value: "xhigh", Name: "Extra High"},
			},
		},
	}

	// Wire a live in-memory ACP stream client to verify session/set_config_option RPC!
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	cConn := &uiTestPipeConn{r: r1, w: w2}
	sConn := &uiTestPipeConn{r: r2, w: w1}
	defer cConn.Close()
	defer sConn.Close()

	var mu sync.Mutex
	var gotConfigID, gotValue string
	srv := jsonrpc2.NewConn(context.Background(), jsonrpc2.NewBufferedStream(sConn, acp.NDJSONObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case acp.MethodInitialize:
			return acp.InitializeResult{ProtocolVersion: acp.ProtocolVersion}, nil
		case acp.MethodSessionSetConfigOption:
			var p acp.SessionSetConfigOptionParams
			_ = json.Unmarshal(*req.Params, &p)
			mu.Lock()
			gotConfigID, gotValue = p.ConfigID, p.Value
			mu.Unlock()
			return acp.SessionSetConfigOptionResult{
				ConfigOptions: []acp.SessionConfigOption{
					st.configOptions[0],
					{
						ID: "reasoning_effort", Name: "Reasoning Effort", Category: "thought_level", Type: "select", CurrentValue: p.Value,
						Options: st.configOptions[1].Options,
					},
				},
			}, nil
		}
		return map[string]any{}, nil
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cl, err := acp.StartStreamWithStderr(ctx, acp.StartOptions{Command: "codex-acp"}, cConn, nil, nil, nil, &acpHostBridge{app: a, seq: 1})
	if err != nil {
		t.Fatalf("StartStreamWithStderr failed: %v", err)
	}
	defer cl.Close()
	st.client = cl

	a.draw()

	// Verify footer exposes both model and reasoning_effort pills for Codex ACP.
	var effortPill, modelPill *acpQuickPillHit
	for i := range st.quickHits {
		switch st.quickHits[i].Command {
		case "acp.cfgDropdown:reasoning_effort":
			effortPill = &st.quickHits[i]
		case "acp.cfgDropdown:model":
			modelPill = &st.quickHits[i]
		}
	}
	if modelPill == nil || effortPill == nil {
		t.Fatalf("expected Codex ACP model and reasoning_effort footer pills, got quickHits=%+v", st.quickHits)
	}

	// Click Effort pill -> opens dropdown with 4 levels -> pick "high" (key '3').
	click(a, effortPill.X0+1, effortPill.Y)
	a.draw()
	if !(acpDropdownOverlay{}).Active(a) || st.dropdown == nil || st.dropdown.Kind != "cfg:reasoning_effort" || len(st.dropdown.Items) != 4 {
		t.Fatalf("expected reasoning_effort dropdown with 4 options, got %+v", st.dropdown)
	}
	a.overlays.HandleKey(a, tcell.NewEventKey(tcell.KeyRune, "3", 0), "3")

	waitNativeAgentUntil(t, a, 2*time.Second, func() bool {
		for _, opt := range st.configOptions {
			if opt.ID == "reasoning_effort" && opt.CurrentValue == "high" {
				return true
			}
		}
		return false
	})
	mu.Lock()
	cid, val := gotConfigID, gotValue
	mu.Unlock()
	if cid != "reasoning_effort" || val != "high" {
		t.Fatalf("SetConfigOption RPC got (%q, %q), want (reasoning_effort, high)", cid, val)
	}
}

func TestAgentUXModelPickerDirectClickSelect(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.NativeAgent.DefaultProvider = "anthropic"
	a.cfg.NativeAgent.DefaultModel = "claude-sonnet-4-5"
	a.fetchedNativeModels = map[string][]llm.RemoteModel{
		"anthropic": {
			{ID: "claude-sonnet-4-5", ContextWindow: 200000, MaxOutputTokens: 16384},
			{ID: "claude-opus-4-6", ContextWindow: 1000000, MaxOutputTokens: 32000},
		},
	}
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = config.NativeAgentID
	a.syncNativeAgentIdleMetadata()
	a.draw()

	// Click the Model pill below the composer.
	var modPill *acpQuickPillHit
	for i := range st.quickHits {
		if st.quickHits[i].Command == "agent.chooseModel" {
			modPill = &st.quickHits[i]
			break
		}
	}
	if modPill == nil {
		t.Fatalf("expected agent.chooseModel footer pill, got %+v", st.quickHits)
	}
	click(a, modPill.X0+1, modPill.Y)
	a.draw()

	if a.modal == nil || !strings.Contains(a.modal.Title, "Select Model") {
		t.Fatalf("expected Select Model picker modal, got %+v", a.modal)
	}
	if a.modal.ListH < 2 {
		t.Fatalf("expected clickable model rows rendered (ListH >= 2), got ListH=%d modalRect=%+v", a.modal.ListH, a.modalRect)
	}
	if !strings.HasPrefix(a.modal.Visible[0].Label, "claude-sonnet-4-5") || !strings.HasPrefix(a.modal.Visible[1].Label, "claude-opus-4-6") {
		t.Fatalf("expected selectable models placed at top of picker, got %+v", a.modal.Visible[:min(3, len(a.modal.Visible))])
	}

	// Single-click directly on row 1 (claude-opus-4-6) to select without typing any model ID!
	click(a, a.modalRect.X+4, a.modal.ListY+1)
	if a.modal != nil {
		t.Fatalf("expected model picker to close after direct click selection")
	}
	if a.cfg.NativeAgent.DefaultModel != "claude-opus-4-6" {
		t.Fatalf("DefaultModel = %q, want claude-opus-4-6", a.cfg.NativeAgent.DefaultModel)
	}
}

func TestAgentUXExternalACPHistoryAndSessionListResume(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = "codex"
	st.agentName = "Codex (ACP)"
	st.sessionID = "codex-active"
	st.connectSeq = 1
	st.state = acp.StateReady

	// Save a local ACP session record to disk for this workspace + agent.
	wsKey, histDir := a.acpHistoryPaths()
	if err := acp.SaveSessionRecord(histDir, acp.SessionRecord{
		SessionID:    "codex-local-1",
		AgentID:      "codex",
		AgentName:    "Codex (ACP)",
		WorkspaceKey: wsKey,
		Title:        "Local saved Codex chat",
		TurnCount:    2,
		UpdatedAt:    time.Now().Add(-5 * time.Minute),
		Messages: []acp.SessionPreviewMessage{
			{Role: "user", Text: "Explain auth flow"},
			{Role: "assistant", Text: "Auth uses JWT middleware."},
		},
	}); err != nil {
		t.Fatalf("SaveSessionRecord: %v", err)
	}

	// Attach mock ACP server supporting session/list and session/load.
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	cConn := &uiTestPipeConn{r: r1, w: w2}
	sConn := &uiTestPipeConn{r: r2, w: w1}
	defer cConn.Close()
	defer sConn.Close()

	var mu sync.Mutex
	var loadedSessionID string
	srv := jsonrpc2.NewConn(context.Background(), jsonrpc2.NewBufferedStream(sConn, acp.NDJSONObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case acp.MethodInitialize:
			return acp.InitializeResult{
				ProtocolVersion: acp.ProtocolVersion,
				AgentCapabilities: acp.AgentCapabilities{
					LoadSession:         true,
					SessionCapabilities: acp.SessionCapabilities{List: &acp.SessionListCapabilities{}},
				},
			}, nil
		case acp.MethodSessionList:
			return acp.SessionListResult{
				Sessions: []acp.SessionInfo{
					{SessionID: "codex-remote-9", Title: "Remote Codex session", UpdatedAt: time.Now().UTC().Format(time.RFC3339)},
				},
			}, nil
		case acp.MethodSessionLoad:
			var p acp.SessionLoadParams
			_ = json.Unmarshal(*req.Params, &p)
			mu.Lock()
			loadedSessionID = p.SessionID
			mu.Unlock()
			return acp.SessionLoadResult{}, nil
		}
		return map[string]any{}, nil
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cl, err := acp.StartStreamWithStderr(ctx, acp.StartOptions{Command: "codex-acp"}, cConn, nil, nil, nil, &acpHostBridge{app: a, seq: 1})
	if err != nil {
		t.Fatalf("StartStreamWithStderr: %v", err)
	}
	defer cl.Close()
	st.client = cl
	a.draw()

	// Verify History button is visible on Header Row 2 for external ACP!
	var histBtn *button
	for i := range a.buttons {
		if a.buttons[i].Command == "agent.sessions" && a.buttons[i].Y == st.headerRect.Y+1 {
			histBtn = &a.buttons[i]
			break
		}
	}
	if histBtn == nil {
		t.Fatalf("expected History button on external ACP Header Row 2, got buttons=%+v", a.buttons)
	}
	click(a, histBtn.X+1, histBtn.Y)
	waitNativeAgentUntil(t, a, 2*time.Second, func() bool {
		return a.modal != nil && len(a.modal.Items) == 2
	})
	if a.modal.Items[0].Path != "codex-remote-9" {
		t.Fatalf("expected newest synced remote session first, got %+v", a.modal.Items)
	}

	// Accept to resume remote session via session/load RPC.
	a.modalAccept()
	waitNativeAgentUntil(t, a, 2*time.Second, func() bool {
		return st.sessionID == "codex-remote-9" && st.state == acp.StateReady
	})
	mu.Lock()
	gotLoaded := loadedSessionID
	mu.Unlock()
	if gotLoaded != "codex-remote-9" {
		t.Fatalf("session/load received %q, want codex-remote-9", gotLoaded)
	}
}

func TestAgentUXConfigPageClickInspectAndRightPaneFieldEdit(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.NativeAgent.DefaultProvider = "anthropic"
	a.cfg.AgentSecrets = map[string]string{"anthropic": "sk-ant-ok"}

	a.configureNativeAgent()
	a.draw()
	cm := a.modal.agentConfig()
	if cm == nil {
		t.Fatal("expected agentConfigModal")
	}

	// Locate "openai" in left list (not active, has no API key).
	openaiIdx := -1
	for i, it := range a.modal.Visible {
		if it.Path == "openai" {
			openaiIdx = i
			break
		}
	}
	if openaiIdx < 0 {
		t.Fatalf("openai not found in Providers list: %+v", a.modal.Visible)
	}

	// 1. Clicking unselected "openai" on left inspects it WITHOUT changing active provider!
	click(a, a.modalRect.X+4, a.modal.ListY+openaiIdx)
	a.draw()
	if a.modal.Selected != openaiIdx {
		t.Fatalf("expected Selected=%d after left-list click, got %d", openaiIdx, a.modal.Selected)
	}
	if a.cfg.NativeAgent.DefaultProvider != "anthropic" {
		t.Fatalf("inspecting openai must not change active provider, got %q", a.cfg.NativeAgent.DefaultProvider)
	}

	// 2. Right pane exposes clickable field rows (API Key, Model, Base URL, Context, Max Out, SSH Proxy).
	var modelRowHit *agentModalAction
	for i := range cm.DetailHits {
		if cm.DetailHits[i].ID == "prov.model" {
			modelRowHit = &cm.DetailHits[i]
			break
		}
	}
	if modelRowHit == nil {
		t.Fatalf("expected clickable prov.model row in right pane DetailHits, got %+v", cm.DetailHits)
	}
	click(a, modelRowHit.Rect.X+2, modelRowHit.Rect.Y)
	a.draw()
	if a.modal == nil || !strings.Contains(a.modal.Title, "Select Model") || a.modal.ListH < 2 {
		t.Fatalf("expected clicking Model field row to open clickable Select Model picker, got modal=%+v", a.modal)
	}

	// 3. Pressing Enter on keyless openai guides user directly to API Key setup.
	a.openAgentConfigModal(agentTabProviders, "openai")
	a.draw()
	a.modalAccept()
	if a.modal == nil || !a.modal.Secret || !strings.Contains(a.modal.Title, "API Key") {
		t.Fatalf("expected Enter on unconfigured provider to open API Key prompt, got %+v", a.modal)
	}
}

func TestAgentUXACPResumeFailureReadOnlySnapshotAndActiveDeleteNoResurrect(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.openACPPanel()
	st := a.ensureACP()
	st.agentID = "codex"
	st.agentName = "Codex (ACP)"
	st.sessionID = "codex-old"
	st.lastSessionID = "codex-old"
	st.connectSeq = 1
	st.state = acp.StateReady
	a.appendACPUserBlock("Old session prompt", nil)

	wsKey, histDir := a.acpHistoryPaths()
	a.saveACPSessionSnapshot()

	brokenRec := acp.SessionRecord{
		SessionID:    "codex-broken",
		AgentID:      "codex",
		AgentName:    "Codex (ACP)",
		WorkspaceKey: wsKey,
		Title:        "Broken session snapshot",
		TurnCount:    1,
		UpdatedAt:    time.Now().Add(-10 * time.Minute),
		Messages: []acp.SessionPreviewMessage{
			{Role: "user", Text: "Old broken prompt"},
			{Role: "assistant", Text: "Old broken reply"},
		},
	}
	if err := acp.SaveSessionRecord(histDir, brokenRec); err != nil {
		t.Fatal(err)
	}

	// Mock ACP server that rejects session/load and records any session/prompt calls.
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	cConn := &uiTestPipeConn{r: r1, w: w2}
	sConn := &uiTestPipeConn{r: r2, w: w1}
	defer cConn.Close()
	defer sConn.Close()

	loadRelease := make(chan struct{})
	var mu sync.Mutex
	var promptSessionIDs []string
	srv := jsonrpc2.NewConn(context.Background(), jsonrpc2.NewBufferedStream(sConn, acp.NDJSONObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case acp.MethodInitialize:
			return acp.InitializeResult{
				ProtocolVersion:   acp.ProtocolVersion,
				AgentCapabilities: acp.AgentCapabilities{LoadSession: true},
			}, nil
		case acp.MethodSessionLoad:
			<-loadRelease
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: "session expired"}
		case acp.MethodSessionPrompt:
			var p acp.SessionPromptParams
			_ = json.Unmarshal(*req.Params, &p)
			mu.Lock()
			promptSessionIDs = append(promptSessionIDs, p.SessionID)
			mu.Unlock()
			return acp.SessionPromptResult{StopReason: acp.StopReasonEndTurn}, nil
		}
		return map[string]any{}, nil
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cl, err := acp.StartStreamWithStderr(ctx, acp.StartOptions{Command: "codex-acp"}, cConn, nil, nil, nil, &acpHostBridge{app: a, seq: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	st.client = cl

	// 1. Start resuming codex-broken: sending while loading must be blocked!
	a.resumeACPSessionFromHistory(brokenRec)
	if !st.sessionLoading {
		t.Fatal("expected sessionLoading=true while session/load is in flight")
	}
	st.input = "too early"
	a.sendACPPrompt()
	if st.input != "too early" {
		t.Fatal("sendACPPrompt must not send while session/load is in flight")
	}

	// 2. Release rejected session/load -> falls back to READ-ONLY snapshot detached from codex-old!
	close(loadRelease)
	waitNativeAgentUntil(t, a, 2*time.Second, func() bool {
		return !st.sessionLoading && st.viewingSnapshot
	})
	if st.sessionID != "" {
		t.Fatalf("expected sessionID cleared in read-only snapshot mode, got %q", st.sessionID)
	}
	st.input = "must not go to codex-old"
	a.sendACPPrompt()
	mu.Lock()
	sentCount := len(promptSessionIDs)
	mu.Unlock()
	if sentCount != 0 {
		t.Fatalf("sendACPPrompt leaked prompt to %v while viewing failed-resume snapshot", promptSessionIDs)
	}
	// Verify codex-old's saved snapshot was NOT polluted with brokenRec's transcript!
	oldSaved, ok := acp.LoadSessionRecord(histDir, wsKey, "codex", "codex-old")
	if !ok || len(oldSaved.Messages) != 1 || oldSaved.Messages[0].Text != "Old session prompt" {
		t.Fatalf("codex-old history was corrupted: ok=%v rec=%+v", ok, oldSaved)
	}

	// 3. Deleting the ACTIVE ACP session's local snapshot must NOT recreate it when reopening History!
	st.viewingSnapshot = false
	st.sessionID = "codex-old"
	st.lastSessionID = "codex-old"
	st.blocks = nil
	a.appendACPUserBlock("Old session prompt", nil)
	a.saveACPSessionSnapshot()
	if _, ok := acp.LoadSessionRecord(histDir, wsKey, "codex", "codex-old"); !ok {
		t.Fatal("expected codex-old saved before delete")
	}
	hist := newACPHistoryModal(wsKey, histDir, "codex", "Codex (ACP)", "codex-old", true, false, []acp.SessionRecord{oldSaved})
	a.confirmDeleteACPSession(hist, oldSaved)
	a.modal.Items[0].Action() // "Delete local record" -> deletes & calls openACPHistoryModal("")
	if _, ok := acp.LoadSessionRecord(histDir, wsKey, "codex", "codex-old"); ok {
		t.Fatal("deleting active ACP session local snapshot immediately recreated it on disk")
	}
}
