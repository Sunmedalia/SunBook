package ui

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

type mockUXLSPHandler struct {
	mu       sync.Mutex
	onMethod func(method string, params json.RawMessage) (any, error)
}

func (h *mockUXLSPHandler) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	switch req.Method {
	case "initialize":
		_ = conn.Reply(ctx, req.ID, map[string]any{
			"capabilities": map[string]any{
				"textDocumentSync":          2,
				"documentHighlightProvider": true,
				"implementationProvider":    true,
				"typeDefinitionProvider":    true,
				"definitionProvider":        true,
			},
		})
	case "shutdown":
		_ = conn.Reply(ctx, req.ID, nil)
	case "exit":
		_ = conn.Close()
	default:
		if !req.Notif {
			var raw json.RawMessage
			if req.Params != nil {
				raw = *req.Params
			}
			h.mu.Lock()
			fn := h.onMethod
			h.mu.Unlock()
			if fn != nil {
				res, err := fn(req.Method, raw)
				if err != nil {
					_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: jsonrpc2.CodeInternalError, Message: err.Error()})
					return
				}
				_ = conn.Reply(ctx, req.ID, res)
				return
			}
			_ = conn.Reply(ctx, req.ID, nil)
		}
	}
}

func attachMockUXLSP(t *testing.T, a *App, serverKey string, onMethod func(string, json.RawMessage) (any, error)) (*lsp.Client, *jsonrpc2.Conn) {
	t.Helper()
	clientSide, serverSide := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = clientSide.Close()
		_ = serverSide.Close()
	})
	handler := &mockUXLSPHandler{onMethod: onMethod}
	srvConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverSide, jsonrpc2.VSCodeObjectCodec{}), handler)
	t.Cleanup(func() { _ = srvConn.Close() })

	client, err := lsp.StartStream(ctx, a.root, config.Server{Command: "mock-lsp"}, clientSide, nil, nil, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream failed: %v", err)
	}
	t.Cleanup(func() { client.Close() })

	a.ensureLSPStateMaps()
	a.clients[serverKey] = client
	client.SetProgressEventHandler(func(ev lsp.ProgressEvent) {
		a.postQuiet(func() {
			a.handleLSPProgress(serverKey, ev)
		})
	})
	d := a.view().Doc
	client.OpenBuffer(d.Path, serverKey, d.Buffer)
	a.bindDocLSP(d, resolvedLanguage{ServerKey: serverKey, LanguageID: serverKey}, client)
	return client, srvConn
}

func TestLSPProgressStatusBarSpinnerAndCleanup(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "package main\nfunc main() {}\n")

	_, srvConn := attachMockUXLSP(t, a, "go", nil)

	// Zero idle wakeups before any progress notification.
	if wake := a.nextLSPProgressWake(time.Now()); !wake.IsZero() {
		t.Fatalf("expected zero progress wake when idle, got %v", wake)
	}

	// Send $/progress begin + report over JSON-RPC.
	_ = srvConn.Notify(context.Background(), "$/progress", map[string]any{
		"token": "idx-1",
		"value": map[string]any{"kind": "begin", "title": "Indexing workspace", "percentage": 25},
	})
	waitUIUntil(t, a, 2*time.Second, func() bool {
		return strings.Contains(a.lspProgressLabel(), "Indexing workspace") && strings.Contains(a.lspProgressLabel(), "25%")
	})

	// Spinner advances on scheduled tick and draws cleanly in status bar (both Unicode and ASCII).
	firstLabel := a.lspProgressLabel()
	a.runScheduledLSPProgress(time.Now().Add(time.Second))
	if a.lspProgressLabel() == firstLabel {
		t.Fatalf("expected spinner frame to advance: before=%q after=%q", firstLabel, a.lspProgressLabel())
	}
	a.draw()
	_, h := a.screen.Size()
	statusText := screenRowText(a, h-1)
	if !strings.Contains(statusText, "Indexing") {
		t.Fatalf("expected status bar to render LSP progress, got %q", strings.TrimSpace(statusText))
	}

	// Report updates percentage & message.
	_ = srvConn.Notify(context.Background(), "$/progress", map[string]any{
		"token": "idx-1",
		"value": map[string]any{"kind": "report", "message": "pkg/ui", "percentage": 80},
	})
	waitUIUntil(t, a, 2*time.Second, func() bool {
		lbl := a.lspProgressLabel()
		return strings.Contains(lbl, "pkg/ui") && strings.Contains(lbl, "80%")
	})

	// End clears progress and returns to zero idle wakeups.
	_ = srvConn.Notify(context.Background(), "$/progress", map[string]any{
		"token": "idx-1",
		"value": map[string]any{"kind": "end"},
	})
	waitUIUntil(t, a, 2*time.Second, func() bool {
		return a.lspProgressLabel() == ""
	})
	if wake := a.nextLSPProgressWake(time.Now()); !wake.IsZero() {
		t.Fatalf("expected zero progress wake after end, got %v", wake)
	}

	// Unfinished progress is cleared when language server stops.
	a.handleLSPProgress("go", lsp.ProgressEvent{Token: "stuck", Kind: "begin", Title: "Loading"})
	if a.lspProgressLabel() == "" {
		t.Fatal("expected active progress before stopLanguageServer")
	}
	a.stopLanguageServer("go")
	if a.lspProgressLabel() != "" {
		t.Fatalf("expected progress cleared on server stop, got %q", a.lspProgressLabel())
	}
}

func TestDocumentHighlightDebounceRenderOverviewAndClear(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "hl.go")
	insertSource(a, "package main\nvar count = 1\nfunc f() { count = count + 1 }\n"+strings.Repeat("// filler\n", 80))

	reqCount := 0
	attachMockUXLSP(t, a, "go", func(method string, _ json.RawMessage) (any, error) {
		if method == "textDocument/documentHighlight" {
			reqCount++
			return []lsp.DocumentHighlight{
				{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 4}, End: lsp.Position{Line: 1, Character: 9}}, Kind: lsp.HighlightWrite},
				{Range: lsp.Range{Start: lsp.Position{Line: 2, Character: 11}, End: lsp.Position{Line: 2, Character: 16}}, Kind: lsp.HighlightWrite},
				{Range: lsp.Range{Start: lsp.Position{Line: 2, Character: 19}, End: lsp.Position{Line: 2, Character: 24}}, Kind: lsp.HighlightRead},
			}, nil
		}
		return nil, nil
	})

	// Place caret on "count" on line 1 col 5 and trigger debounce.
	a.view().Set(d.Buffer.LineStart(1)+5, false)
	a.scheduleDocHighlight()
	a.runScheduledDocHighlight(time.Now().Add(time.Second))
	waitUIUntil(t, a, 2*time.Second, func() bool {
		return len(a.activeDocHighlightSpans(d)) == 3
	})

	// Moving cursor within the same highlighted span ("count") preserves highlights without re-requesting.
	beforeReq := reqCount
	a.view().Set(d.Buffer.LineStart(1)+7, false)
	a.scheduleDocHighlight()
	if len(a.activeDocHighlightSpans(d)) != 3 || reqCount != beforeReq {
		t.Fatalf("expected highlights preserved without re-query inside same span: len=%d req=%d/%d", len(a.activeDocHighlightSpans(d)), reqCount, beforeReq)
	}

	// Overview ruler projects document highlights into scrollbar buckets.
	slots := computeOverviewRuler(a.view(), 20, nil, a.editorGitGutter(d), nil, a.docHighlightsForDoc(d))
	b0 := overviewBucket(1, d.Buffer.LineCount(), 20)
	if slots[b0].Counts[overviewDocHighlight] < 3 {
		t.Fatalf("expected 3 doc highlights projected into overview bucket %d, got %d", b0, slots[b0].Counts[overviewDocHighlight])
	}

	// Render in both default theme and terminal-default without panic.
	a.draw()
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()

	// Moving cursor outside highlighted spans clears immediately.
	a.view().Set(0, false)
	a.scheduleDocHighlight()
	if len(a.activeDocHighlightSpans(d)) != 0 {
		t.Fatalf("expected highlights cleared immediately on moving outside spans")
	}
}

func TestLSPImplementationAndTypeDefinitionNavigation(t *testing.T) {
	a, _ := testApp(t)
	implPath := filepath.Join(a.root, "impl.go")
	typePath := filepath.Join(a.root, "types.go")
	if err := os.WriteFile(implPath, []byte("package main\n\ntype Concrete struct{}\nfunc (Concrete) Run() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(typePath, []byte("package main\n\ntype Runner interface { Run() }\n"), 0644); err != nil {
		t.Fatal(err)
	}

	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "package main\nfunc use(r Runner) { r.Run() }\n")
	a.view().Set(d.Buffer.LineStart(1)+11, false)

	attachMockUXLSP(t, a, "go", func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "textDocument/implementation":
			// Return LocationLink with targetRange fallback (no targetSelectionRange).
			return []map[string]any{{
				"targetUri":   lsp.URI(implPath),
				"targetRange": lsp.Range{Start: lsp.Position{Line: 3, Character: 0}, End: lsp.Position{Line: 3, Character: 20}},
			}}, nil
		case "textDocument/typeDefinition":
			return []lsp.Location{{
				URI:   lsp.URI(typePath),
				Range: lsp.Range{Start: lsp.Position{Line: 2, Character: 5}, End: lsp.Position{Line: 2, Character: 11}},
			}}, nil
		}
		return nil, nil
	})

	// Ctrl+K I -> Go to Implementation jumps directly to impl.go:4.
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyRune, "i", tcell.ModNone))
	waitUIUntil(t, a, 2*time.Second, func() bool {
		return a.view().Doc.Path == implPath
	})
	row, _ := a.view().Doc.Buffer.Position(a.view().Head())
	if row != 3 {
		t.Fatalf("implementation jumped to row %d, want 3", row)
	}

	// Jump back to main.go and test Ctrl+K T -> Go to Type Definition.
	a.jumpBack()
	if a.view().Doc.Path != d.Path {
		t.Fatalf("jumpBack did not return to main.go: %q", a.view().Doc.Path)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyRune, "t", tcell.ModNone))
	waitUIUntil(t, a, 2*time.Second, func() bool {
		return a.view().Doc.Path == typePath
	})
	row, col := a.view().Doc.Buffer.Position(a.view().Head())
	if row != 2 || col != 5 {
		t.Fatalf("typeDefinition jumped to row=%d col=%d, want row=2 col=5", row, col)
	}
}

func TestLSPUXMultiLocationPickerNoFallbackAndStaleProgressReap(t *testing.T) {
	// 1. Multi-location implementation opens picker modal with preview.
	a, _ := testApp(t)
	implA := filepath.Join(a.root, "impl_a.go")
	implB := filepath.Join(a.root, "impl_b.go")
	_ = os.WriteFile(implA, []byte("package p\ntype A struct{}\n"), 0644)
	_ = os.WriteFile(implB, []byte("package p\ntype B struct{}\n"), 0644)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "iface.go")
	insertSource(a, "package p\ntype I interface{}\n")
	attachMockUXLSP(t, a, "go", func(method string, _ json.RawMessage) (any, error) {
		if method == "textDocument/implementation" {
			return []lsp.Location{
				{URI: lsp.URI(implA), Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 6}}},
				{URI: lsp.URI(implB), Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 6}}},
			}, nil
		}
		return nil, nil
	})
	a.implementation()
	waitUIUntil(t, a, 2*time.Second, func() bool {
		return a.modal != nil && a.modal.Title == "Implementations" && len(a.modal.Items) == 2 && a.modal.Content != nil
	})
	a.modal = nil

	// 2. Document without LSP produces zero document highlights (no local lexical fallback).
	noLSPDoc := editor.New()
	noLSPDoc.Path = filepath.Join(a.root, "plain.txt")
	noLSPDoc.Buffer = text.New("alpha beta alpha")
	a.addDocument(noLSPDoc)
	a.view().Set(2, false)
	a.scheduleDocHighlight()
	a.runScheduledDocHighlight(time.Now().Add(time.Second))
	if len(a.activeDocHighlightSpans(noLSPDoc)) != 0 {
		t.Fatal("expected zero document highlights without LSP (LSP-only policy)")
	}

	// 3. Multi-server progress label shows server prefix and stale tokens reap cleanly.
	a.handleLSPProgress("go", lsp.ProgressEvent{Token: "t1", Kind: "begin", Title: "Indexing"})
	a.handleLSPProgress("python", lsp.ProgressEvent{Token: "t2", Kind: "begin", Title: "Analyzing"})
	lbl := a.lspProgressLabel()
	if !strings.Contains(lbl, "python:") || !strings.Contains(lbl, "(+1)") {
		t.Fatalf("expected multi-server prefix & count in progress label, got %q", lbl)
	}
	// Advance clock past stale timeout: both stale tokens must be reaped and wake timer cleared.
	a.runScheduledLSPProgress(time.Now().Add(lspProgressStaleTimeout + time.Second))
	if a.lspProgressLabel() != "" || !a.nextLSPProgressWake(time.Now()).IsZero() {
		t.Fatalf("expected stale progress tokens reaped: label=%q wake=%v", a.lspProgressLabel(), a.nextLSPProgressWake(time.Now()))
	}
}

func TestLSPStartupEarlyProgressNotDropped(t *testing.T) {
	// Review #7: $/progress begin emitted right after initialized must not be lost
	// before UI registers SetProgressHandler, even when server later sends only end.
	a, _ := testApp(t)
	clientSide, serverSide := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = clientSide.Close()
		_ = serverSide.Close()
	})
	earlySent := make(chan struct{})
	handler := jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			return map[string]any{"capabilities": map[string]any{}}, nil
		case "initialized":
			_ = conn.Notify(ctx, "$/progress", map[string]any{
				"token": "startup-index",
				"value": map[string]any{"kind": "begin", "title": "Indexing workspace"},
			})
			close(earlySent)
			return nil, nil
		case "shutdown":
			return nil, nil
		}
		return nil, nil
	})
	srvConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverSide, jsonrpc2.VSCodeObjectCodec{}), handler)
	t.Cleanup(func() { _ = srvConn.Close() })

	client, err := lsp.StartStream(ctx, a.root, config.Server{Command: "mock-lsp"}, clientSide, nil, nil, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream failed: %v", err)
	}
	t.Cleanup(func() { client.Close() })

	<-earlySent
	time.Sleep(30 * time.Millisecond)

	a.ensureLSPStateMaps()
	a.clients["go"] = client
	client.SetProgressEventHandler(func(ev lsp.ProgressEvent) {
		a.postQuiet(func() {
			a.handleLSPProgress("go", ev)
		})
	})

	waitUIUntil(t, a, 2*time.Second, func() bool {
		return strings.Contains(a.lspProgressLabel(), "Indexing workspace")
	})

	// Server later sends ONLY end -> progress must clear cleanly.
	if err := srvConn.Notify(ctx, "$/progress", map[string]any{
		"token": "startup-index",
		"value": map[string]any{"kind": "end"},
	}); err != nil {
		t.Fatalf("notify end failed: %v", err)
	}
	waitUIUntil(t, a, 2*time.Second, func() bool {
		return a.lspProgressLabel() == ""
	})
}

func TestDocHighlightDiscardsQueuedResponseAfterServerStop(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "stop_hl.go")
	insertSource(a, "package p\nvar target = target + 1\n")
	a.view().Set(len("package p\nvar "), false)

	replied := make(chan struct{})
	attachMockUXLSP(t, a, "go", func(method string, _ json.RawMessage) (any, error) {
		if method == "textDocument/documentHighlight" {
			defer close(replied)
			return []lsp.DocumentHighlight{
				{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 4}, End: lsp.Position{Line: 1, Character: 10}}, Kind: lsp.HighlightWrite},
				{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 13}, End: lsp.Position{Line: 1, Character: 19}}, Kind: lsp.HighlightRead},
			}, nil
		}
		return nil, nil
	})
	if a.docHighlight != nil {
		t.Fatal("expected nil docHighlight before first request")
	}

	// Trigger the first documentHighlight request and wait until its response is queued in a.updates.
	a.scheduleDocHighlight()
	a.runScheduledDocHighlight(time.Now().Add(time.Second))
	<-replied
	deadline := time.Now().Add(2 * time.Second)
	for len(a.updates) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(a.updates) == 0 {
		t.Fatal("documentHighlight callback was not queued onto a.updates")
	}

	// Stop the language server BEFORE processing the queued UI callback.
	a.stopLanguageServer("go")
	for len(a.updates) > 0 {
		fn := <-a.updates
		fn()
	}

	if spans := a.activeDocHighlightSpans(d); len(spans) != 0 {
		t.Fatalf("stopped LSP server highlights leaked into editor: %+v", spans)
	}
}

func TestDocHighlightPreservedWhenSecondaryServerDetaches(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "multi_hl.go")
	insertSource(a, "package p\nvar target = target + 1\n")
	a.view().Set(len("package p\nvar "), false)

	primaryClient, _ := attachMockUXLSP(t, a, "alpha-primary", func(method string, _ json.RawMessage) (any, error) {
		if method == "textDocument/documentHighlight" {
			return []lsp.DocumentHighlight{
				{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 4}, End: lsp.Position{Line: 1, Character: 10}}, Kind: lsp.HighlightWrite},
				{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 13}, End: lsp.Position{Line: 1, Character: 19}}, Kind: lsp.HighlightRead},
			}, nil
		}
		return nil, nil
	})
	attachMockUXLSP(t, a, "beta-secondary", func(method string, _ json.RawMessage) (any, error) {
		if method == "textDocument/documentHighlight" {
			return []lsp.DocumentHighlight{
				{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 4}, End: lsp.Position{Line: 1, Character: 10}}, Kind: lsp.HighlightText},
			}, nil
		}
		return nil, nil
	})
	fallbackClient, _ := attachMockUXLSP(t, a, "gamma-fallback", func(method string, _ json.RawMessage) (any, error) {
		if method == "textDocument/documentHighlight" {
			return []lsp.DocumentHighlight{
				{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 13}, End: lsp.Position{Line: 1, Character: 19}}, Kind: lsp.HighlightRead},
			}, nil
		}
		return nil, nil
	})

	// 1. Primary server populates highlights.
	a.scheduleDocHighlight()
	a.runScheduledDocHighlight(time.Now().Add(time.Second))
	waitUIUntil(t, a, 2*time.Second, func() bool {
		return a.docHighlight != nil && a.docHighlight.Client == primaryClient && len(a.activeDocHighlightSpans(d)) == 2
	})

	// 2. Stopping secondary server must preserve primary server's active highlights.
	a.stopLanguageServer("beta-secondary")
	if a.docHighlight == nil || a.docHighlight.Client != primaryClient || len(a.activeDocHighlightSpans(d)) != 2 {
		t.Fatalf("stopping secondary server cleared primary highlights: state=%+v", a.docHighlight)
	}

	// 3. Stopping primary server clears primary highlights and reschedules from the remaining provider.
	a.stopLanguageServer("alpha-primary")
	if a.docHighlight != nil {
		t.Fatalf("expected primary highlights cleared after stopping primary server, got %+v", a.docHighlight)
	}
	if a.docHighlightDue.IsZero() {
		t.Fatal("expected highlight refresh scheduled for remaining provider after primary stopped")
	}
	a.runScheduledDocHighlight(time.Now().Add(time.Second))
	waitUIUntil(t, a, 2*time.Second, func() bool {
		return a.docHighlight != nil && a.docHighlight.Client == fallbackClient && len(a.activeDocHighlightSpans(d)) == 1
	})
}
