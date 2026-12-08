package ui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

func TestACPBlockedInReadOnlyAndStoppedOnRevoke(t *testing.T) {
	root := t.TempDir()
	app, _ := testAppAt(t, root, "")
	app.setReadOnly(true)

	// Attempting to open ACP panel via command dispatch (Ctrl+Shift+A / Activity Bar)
	// in Read-Only mode must prompt workspace trust instead of silently blocking.
	app.execute("acp.toggle")
	if app.acp != nil && app.acp.open {
		t.Fatalf("ACP panel must not open while workspace is read-only")
	}
	if app.modal == nil || !strings.Contains(app.modal.Title, "Trust folder") {
		t.Fatalf("expected Trust folder modal via execute(acp.toggle), got %+v", app.modal)
	}
	app.modal = nil

	// Trust folder -> open ACP -> simulate active state & queued permission -> revoke trust.
	app.setReadOnly(false)
	app.execute("acp.toggle")
	if app.acp == nil || !app.acp.open {
		t.Fatalf("expected ACP panel open after trusting folder")
	}
	app.acp.state = acp.StateWaitingPermission
	perm := app.acp.permQueue.Enqueue("Claude", acp.RequestPermissionParams{
		SessionID: "s1",
		ToolCall:  acp.ToolCallSummary{ToolCallID: "tc1", Title: "Edit file", Kind: "edit"},
		Options:   []acp.PermissionOption{{OptionID: "allow", Name: "Allow", Kind: acp.PermissionAllowOnce}},
	})

	app.setReadOnly(true)
	if app.acp.state != acp.StateStopped {
		t.Fatalf("expected ACP stopped on read-only switch, got %q", app.acp.state)
	}
	if app.acp.open || app.focus == "acp" || app.focus == "acpInput" {
		t.Fatalf("expected ACP panel closed and focus reset on read-only switch, open=%v focus=%q", app.acp.open, app.focus)
	}
	res := <-perm.ResultChan()
	if res.Outcome.Outcome != acp.OutcomeCancelled {
		t.Fatalf("expected queued permission cancelled on read-only switch, got %+v", res)
	}

	// Workspace switch must clear stale transcript and pinned chips.
	app.setReadOnly(false)
	app.openACPPanel()
	app.appendACPUserBlock("old workspace prompt", nil)
	app.acp.pinnedChips = append(app.acp.pinnedChips, acpContextChip{Kind: "file", Path: filepath.Join(root, "a.go"), Label: "file:a.go", Pinned: true})
	nextRoot := t.TempDir()
	app.applySwitchWorkspaceNoSave(nextRoot, false, nil)
	if len(app.acp.blocks) != 0 || len(app.acp.pinnedChips) != 0 || app.acp.open {
		t.Fatalf("expected workspace switch to reset ACP transcript, chips, and open state")
	}
}

func TestACPContextInjectionAndMentions(t *testing.T) {
	root := t.TempDir()
	filePath := filepath.Join(root, "main.go")
	if err := os.WriteFile(filePath, []byte("package main\n\nfunc main() {\n\tprintln(\"hi\")\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	app, _ := testAppAt(t, root, "")
	if err := app.open(filePath); err != nil {
		t.Fatal(err)
	}
	// Make unsaved edit and select line 3.
	v := app.view()
	v.Doc.Buffer.Apply([]text.Edit{{Start: v.Doc.Buffer.Len(), End: v.Doc.Buffer.Len(), Text: "// unsaved\n"}}, nil, nil)
	start := v.Doc.Buffer.LineStart(2)
	end := v.Doc.Buffer.LineEnd(2)
	v.Selections = []text.Selection{{Anchor: start, Head: end}}

	// Attach LSP diagnostic.
	app.diagnostics[lsp.URI(filePath)] = lsp.Diagnostics{
		URI: lsp.URI(filePath),
		Diagnostics: []lsp.Diagnostic{{
			Range:    lsp.Range{Start: lsp.Position{Line: 2, Character: 0}, End: lsp.Position{Line: 2, Character: 4}},
			Severity: 1,
			Source:   "gopls",
			Message:  "undefined symbol",
		}},
	}

	st := app.ensureACP()
	st.attachActiveFile = true
	st.attachSelection = true
	st.attachDiagnostics = true

	// Embedded context mode.
	blocks, labels := app.collectACPContextBlocks("fix error", true)
	if len(labels) < 3 {
		t.Fatalf("expected file, selection, and diagnostic chips, got %#v", labels)
	}
	sawResource := false
	sawDiag := false
	sawSel := false
	for _, b := range blocks {
		if b.Type == "resource" && b.Resource != nil && strings.Contains(b.Resource.Text, "// unsaved") {
			sawResource = true
		}
		if b.Type == "text" && strings.Contains(b.Text, "undefined symbol") {
			sawDiag = true
		}
		if b.Type == "text" && strings.Contains(b.Text, "Selection in main.go") {
			sawSel = true
		}
	}
	if !sawResource || !sawDiag || !sawSel {
		t.Fatalf("missing injected context blocks: resource=%v diag=%v sel=%v", sawResource, sawDiag, sawSel)
	}

	// Verify @diagnostics mention completion.
	st.attachDiagnostics = false
	st.input = "@diag"
	st.inputCursor = len(st.input)
	app.updateACPMentionState()
	if !st.mentionOpen || len(st.mentionItems) == 0 {
		t.Fatalf("expected @diag mention popup open")
	}
	if !app.acceptACPMention() || !st.attachDiagnostics {
		t.Fatalf("expected accepting @diagnostics to enable diagnostics chip")
	}
}

func TestACPPermissionOverlayPreservesModalAndSupportsMinimize(t *testing.T) {
	root := t.TempDir()
	app, _ := testAppAt(t, root, "")

	// Open an unrelated modal (e.g. Command Palette) first.
	existingModal := &modal{Title: "Quick Open"}
	app.setModal(existingModal)

	st := app.ensureACP()
	perm := st.permQueue.Enqueue("Claude", acp.RequestPermissionParams{
		SessionID: "s1",
		ToolCall: acp.ToolCallSummary{
			ToolCallID: "tc-exec",
			Title:      "Run go test",
			Kind:       "execute",
			RawInput:   json.RawMessage(`{"command":"go test ./..."}`),
		},
		Options: []acp.PermissionOption{
			{OptionID: "allow_once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
			{OptionID: "allow_always", Name: "Allow always", Kind: acp.PermissionAllowAlways},
			{OptionID: "reject_once", Name: "Reject", Kind: acp.PermissionRejectOnce},
		},
	})
	app.draw()

	// Esc minimizes permission overlay without rejecting and leaves existing modal intact.
	if !app.overlays.HandleKey(app, tcell.NewEventKey(tcell.KeyEsc, "", 0), "escape") {
		t.Fatal("expected permission overlay to consume Esc")
	}
	if !st.permMinimized || app.modal != existingModal {
		t.Fatalf("expected permission minimized and existing modal preserved")
	}
	if st.permQueue.Len() != 1 {
		t.Fatalf("minimizing must not drop queued permission")
	}

	// Reopen via Ctrl+K P chord and approve always via 'a'.
	app.openACPPermissionOverlay()
	if st.permMinimized {
		t.Fatal("expected permission overlay restored")
	}
	app.overlays.HandleKey(app, tcell.NewEventKey(tcell.KeyRune, "a", 0), "a")
	res := <-perm.ResultChan()
	if res.Outcome.Outcome != acp.OutcomeSelected || res.Outcome.OptionID != "allow_always" {
		t.Fatalf("expected allow_always outcome, got %+v", res)
	}
	if st.approvals.Count() != 1 {
		t.Fatalf("expected session approval rule recorded")
	}
}

func TestACPStreamingTranscriptAndRender(t *testing.T) {
	root := t.TempDir()
	app, _ := testAppAt(t, root, "")
	app.openACPPanel()

	title := "Edit hello.go"
	status := "completed"
	oldTxt := "package main\n"
	app.appendACPUserBlock("Refactor hello.go", []string{"file:hello.go"})
	app.applyACPSessionUpdate("s1", acp.ParsedUpdate{
		Kind:      acp.UpdateAgentThoughtChunk,
		MessageID: "th1",
		Content:   &acp.ContentBlock{Type: "text", Text: "Planning change\nStep 2"},
	})
	app.applyACPSessionUpdate("s1", acp.ParsedUpdate{
		Kind: acp.UpdatePlan,
		Plan: []acp.PlanEntry{{Content: "Update hello.go", Status: "completed"}},
	})
	app.applyACPSessionUpdate("s1", acp.ParsedUpdate{
		Kind: acp.UpdateToolCallUpdate,
		ToolCall: &acp.ToolCallUpdatePayload{
			ToolCallID: "tc-1",
			Title:      &title,
			Status:     &status,
			Content: []acp.ToolCallContent{{
				Type:    "diff",
				Path:    filepath.Join(root, "hello.go"),
				OldText: &oldTxt,
				NewText: "package main\nfunc Hi() {}\n",
			}},
		},
	})
	app.applyACPSessionUpdate("s1", acp.ParsedUpdate{
		Kind:      acp.UpdateAgentMessageChunk,
		MessageID: "m1",
		Content:   &acp.ContentBlock{Type: "text", Text: "Done! Added `Hi()`."},
	})

	app.draw()
	if len(app.acp.blocks) != 5 {
		t.Fatalf("expected 5 transcript blocks, got %d", len(app.acp.blocks))
	}
	// Verify tool diff was automatically ingested into multi-file Agent Review session.
	if sum := app.reviewSummary(); sum.PendingFiles != 1 || sum.Added != 1 {
		t.Fatalf("expected tool diff ingested into review session, got %+v", sum)
	}
	// Verify block cache is reused on subsequent draw at same width.
	blk := app.acp.blocks[4]
	cachedPtr := &blk.cachedLines[0]
	app.draw()
	if &blk.cachedLines[0] != cachedPtr {
		t.Fatalf("expected cached markdown lines reused without re-render")
	}
}

func TestACPComposerCtrlJMultiCursorAndLazyMentions(t *testing.T) {
	root := t.TempDir()
	mainPath := filepath.Join(root, "main.go")
	otherPath := filepath.Join(root, "sub", "helper.go")
	if err := os.MkdirAll(filepath.Dir(otherPath), 0755); err != nil {
		t.Fatal(err)
	}
	bigBody := strings.Repeat("func line() {}\n", 10_000) // > 128 KiB
	if err := os.WriteFile(mainPath, []byte(bigBody), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, []byte("package sub\nfunc Helper() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	if err := app.open(mainPath); err != nil {
		t.Fatal(err)
	}
	// Multi-cursor selections on line 1 and line 3.
	v := app.view()
	v.Selections = []text.Selection{
		{Anchor: v.Doc.Buffer.LineStart(0), Head: v.Doc.Buffer.LineEnd(0)},
		{Anchor: v.Doc.Buffer.LineStart(2), Head: v.Doc.Buffer.LineEnd(2)},
	}

	app.openACPPanel()
	app.focus = "acpInput"
	// Verify Ctrl+J inserts a newline in acpInput instead of toggling bottom panel.
	app.acpInsertText("hello")
	app.key(tcell.NewEventKey(tcell.KeyCtrlJ, "", tcell.ModCtrl))
	app.acpInsertText("world")
	if app.acp.input != "hello\nworld" {
		t.Fatalf("expected Ctrl+J to insert newline in acpInput, got %q (panelVisible=%v)", app.acp.input, app.panelVisible)
	}

	// Verify 128 KiB truncation & multi-cursor selection injection.
	blocks, _ := app.collectACPContextBlocks("check", false)
	sawTrunc := false
	sawMultiSel := false
	for _, b := range blocks {
		if b.Type == "text" && strings.Contains(b.Text, "truncated around line") {
			sawTrunc = true
		}
		if b.Type == "text" && strings.Contains(b.Text, "L1:") && strings.Contains(b.Text, "L3:") {
			sawMultiSel = true
		}
	}
	if !sawTrunc || !sawMultiSel {
		t.Fatalf("expected 128KiB truncation=%v and multi-cursor selection=%v", sawTrunc, sawMultiSel)
	}

	// Verify @ mention triggers lazy tree index load and finds unopened helper.go.
	app.acp.input = "@helper"
	app.acp.inputCursor = len(app.acp.input)
	app.updateACPMentionState()
	deadline := time.Now().Add(2 * time.Second)
	for !app.treeIndexReady && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !app.acp.mentionOpen {
		t.Fatalf("expected @helper mention popup open after lazy tree index load (treeIndexReady=%v paths=%d)", app.treeIndexReady, len(app.treeFiles.Paths))
	}
	if !app.acceptACPMention() || len(app.acp.pinnedChips) != 1 {
		t.Fatalf("expected accepting @helper to pin file chip, got %+v", app.acp.pinnedChips)
	}
	// Verify clean pinned @file uses resource_link when fs/read_text_file is enabled.
	blocks2, _ := app.collectACPContextBlocks("use helper", true)
	sawLink := false
	for _, b := range blocks2 {
		if b.Type == "resource_link" && strings.Contains(b.Name, "helper.go") {
			sawLink = true
		}
	}
	if !sawLink {
		t.Fatalf("expected clean @mentioned file to emit lightweight resource_link, got %+v", blocks2)
	}

	// Backspace at cursor 0 pops pinned chip.
	app.acp.input = ""
	app.acp.inputCursor = 0
	app.acpInputKey(tcell.NewEventKey(tcell.KeyBackspace2, "", 0), "backspace2")
	if len(app.acp.pinnedChips) != 0 {
		t.Fatalf("expected Backspace at empty prompt to remove pinned chip")
	}

	// Slash command autocomplete.
	app.acp.availableCommands = []acp.AvailableCommand{{Name: "review", Description: "Review changes"}}
	app.acp.input = "/rev"
	app.acp.inputCursor = len(app.acp.input)
	app.updateACPMentionState()
	if !app.acp.mentionOpen || !app.acceptACPMention() || app.acp.input != "/review " {
		t.Fatalf("expected /review slash completion, got %q", app.acp.input)
	}
}

func TestACPTranscriptTabCardsStickyScrollThrottleAndEviction(t *testing.T) {
	root := t.TempDir()
	app, _ := testAppAt(t, root, "")
	app.openACPPanel()

	// 66ms render throttle check.
	app.applyACPSessionUpdate("s1", acp.ParsedUpdate{
		Kind:      acp.UpdateAgentThoughtChunk,
		MessageID: "t1",
		Content:   &acp.ContentBlock{Type: "text", Text: "thinking line 1\nthinking line 2"},
	})
	if app.nextACPWake().IsZero() {
		t.Fatal("expected 66ms render debounce scheduled on streaming chunk")
	}
	app.flushACPScheduled(time.Now().Add(100 * time.Millisecond))
	if !app.nextACPWake().IsZero() {
		t.Fatal("expected render debounce cleared after flush")
	}

	// Unknown sessionUpdate kind degrades gracefully to collapsible event card.
	app.applyACPSessionUpdate("s1", acp.ParsedUpdate{
		Kind: "vendor_custom_event",
		Raw:  json.RawMessage(`{"sessionUpdate":"vendor_custom_event","ok":true}`),
	})
	app.draw()

	// Tab cycles collapsible blocks in transcript & Enter toggles collapse.
	app.focus = "acp"
	app.acpTranscriptKey("tab")
	if app.acp.selectedBlock < 0 {
		t.Fatal("expected Tab to select first collapsible block")
	}
	selBlk := app.acp.blocks[app.acp.selectedBlock]
	wasCollapsed := selBlk.Collapsed
	app.acpTranscriptKey("enter")
	if selBlk.Collapsed == wasCollapsed {
		t.Fatal("expected Enter on selected thought/event card to toggle collapse")
	}

	// Sticky auto-scroll pauses when scrolling up and resumes on End.
	app.acp.totalLines = 100
	app.acp.scrollTop = 50
	app.acp.autoFollow = true
	app.acpTranscriptKey("up")
	if app.acp.autoFollow {
		t.Fatal("expected scrolling up to pause sticky autoFollow")
	}
	app.acpTranscriptKey("end")
	if !app.acp.autoFollow {
		t.Fatal("expected End to resume sticky autoFollow")
	}

	// 8 MiB transcript cap evicts oldest blocks instead of dropping new output.
	app.acp.blocks = nil
	app.acp.transcriptSize = 0
	oldBlk := app.newACPBlock(acpBlockAssistant)
	app.appendToACPBlock(oldBlk, strings.Repeat("A", 5<<20))
	midBlk := app.newACPBlock(acpBlockAssistant)
	app.appendToACPBlock(midBlk, strings.Repeat("B", 2<<20))
	newBlk := app.newACPBlock(acpBlockAssistant)
	app.appendToACPBlock(newBlk, strings.Repeat("C", 2<<20)+"FINAL-MARKER")
	if !strings.Contains(newBlk.Text.String(), "FINAL-MARKER") {
		t.Fatal("expected live streaming output preserved via oldest-block eviction")
	}
	if app.acp.transcriptSize > acpMaxTranscriptBytes {
		t.Fatalf("expected transcriptSize <= 8 MiB after eviction, got %d", app.acp.transcriptSize)
	}
}

func TestACPSensitiveFileReadPolicyAndFIFOChords(t *testing.T) {
	root := t.TempDir()
	envFile := filepath.Join(root, ".env.local")
	if err := os.WriteFile(envFile, []byte("SECRET_TOKEN=12345\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app, _ := testAppAt(t, root, "")
	st := app.ensureACP()

	// Policy "block" refuses reading .env.local outright.
	bridgeBlock := &acpHostBridge{
		app:       app,
		seq:       st.connectSeq,
		root:      root,
		agentName: "Claude",
		agentCfg:  config.AgentConfig{SensitiveFilePolicy: "block"},
	}
	if _, err := bridgeBlock.ReadTextFile(context.Background(), acp.ReadTextFileParams{Path: ".env.local"}); err == nil {
		t.Fatal("expected sensitiveFilePolicy=block to reject .env.local read")
	}

	// Pre-approved execute token prevents double permission prompt.
	bridgeConfirm := &acpHostBridge{
		app:       app,
		seq:       st.connectSeq,
		root:      root,
		agentName: "Claude",
		agentCfg:  config.AgentConfig{SensitiveFilePolicy: "confirm"},
	}
	execReq := acp.RequestPermissionParams{
		ToolCall: acp.ToolCallSummary{Kind: "execute", Title: "Run echo", RawInput: json.RawMessage(`{"command":"echo hi"}`)},
		Options:  []acp.PermissionOption{{OptionID: "allow_once", Kind: acp.PermissionAllowOnce}},
	}
	bridgeConfirm.recordApprovedExec(execReq, acp.SelectedPermissionResult("allow_once"))
	if !bridgeConfirm.consumeApprovedExec("echo", "echo hi") {
		t.Fatal("expected pre-approved execute token to be consumed once without double-prompt")
	}
	if bridgeConfirm.consumeApprovedExec("echo", "echo hi") {
		t.Fatal("expected single-use execute token not reusable twice")
	}

	// FIFO 2-item permission queue + Ctrl+K P reopen directly from ACP input focus.
	p1 := st.permQueue.Enqueue("Claude", acp.RequestPermissionParams{
		ToolCall: acp.ToolCallSummary{ToolCallID: "1", Title: "First", Kind: "edit"},
		Options:  []acp.PermissionOption{{OptionID: "o1", Name: "Allow", Kind: acp.PermissionAllowOnce}},
	})
	p2 := st.permQueue.Enqueue("Claude", acp.RequestPermissionParams{
		ToolCall: acp.ToolCallSummary{ToolCallID: "2", Title: "Second", Kind: "execute"},
		Options:  []acp.PermissionOption{{OptionID: "o2", Name: "Allow", Kind: acp.PermissionAllowOnce}},
	})
	st.permMinimized = true
	app.openACPPanel()
	app.focus = "acpInput"
	app.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	app.key(tcell.NewEventKey(tcell.KeyRune, "p", 0))
	if st.permMinimized {
		t.Fatal("expected Ctrl+K P chord from acpInput to reopen minimized permission overlay")
	}
	app.overlays.HandleKey(app, tcell.NewEventKey(tcell.KeyRune, "y", 0), "y")
	if r1 := <-p1.ResultChan(); r1.Outcome.OptionID != "o1" {
		t.Fatalf("expected FIFO first item resolved first, got %+v", r1)
	}
	app.overlays.HandleKey(app, tcell.NewEventKey(tcell.KeyRune, "y", 0), "y")
	if r2 := <-p2.ResultChan(); r2.Outcome.OptionID != "o2" {
		t.Fatalf("expected FIFO second item resolved second, got %+v", r2)
	}
}
