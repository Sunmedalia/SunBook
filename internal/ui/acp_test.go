package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

func TestACPBlockedInReadOnlyAndStoppedOnRevoke(t *testing.T) {
	root := t.TempDir()
	app, _ := testAppAt(t, root, "")
	app.setReadOnly(true)

	// Attempting to open ACP panel in Read-Only mode should prompt workspace trust instead.
	app.toggleACPPanel()
	if app.acp != nil && app.acp.open {
		t.Fatalf("ACP panel must not open while workspace is read-only")
	}
	if app.modal == nil || !strings.Contains(app.modal.Title, "Trust folder") {
		t.Fatalf("expected Trust folder modal, got %+v", app.modal)
	}
	app.modal = nil

	// Trust folder -> open ACP -> simulate active state & queued permission -> revoke trust.
	app.setReadOnly(false)
	app.toggleACPPanel()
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
	res := <-perm.ResultChan()
	if res.Outcome.Outcome != acp.OutcomeCancelled {
		t.Fatalf("expected queued permission cancelled on read-only switch, got %+v", res)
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

	// Reopen via Alt+P and approve always via 'a'.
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
