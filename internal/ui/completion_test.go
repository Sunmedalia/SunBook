package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

type uiFakeCompletionLSP struct {
	caps   map[string]any
	handle func(method string, params json.RawMessage) (any, error)
}

func (s uiFakeCompletionLSP) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Method == "initialize" {
		_ = conn.Reply(ctx, req.ID, map[string]any{"capabilities": s.caps})
		return
	}
	if req.Notif {
		return
	}
	var raw json.RawMessage
	if req.Params != nil {
		raw = *req.Params
	}
	res, err := s.handle(req.Method, raw)
	if err != nil {
		_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: jsonrpc2.CodeInternalError, Message: err.Error()})
		return
	}
	_ = conn.Reply(ctx, req.ID, res)
}

func attachFakeLSP(t *testing.T, a *App, caps map[string]any, handle func(string, json.RawMessage) (any, error)) *lsp.Client {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	srv := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.AsyncHandler(uiFakeCompletionLSP{caps: caps, handle: handle}))
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		_ = serverConn.Close()
	})
	c, err := lsp.StartStream(ctx, a.root, config.Server{Command: "fake-lsp"}, clientConn, nil, nil, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	t.Cleanup(c.Close)
	a.bindTestLSP(a.view().Doc, "test", c)
	return c
}

type uiSyncedCompletionLSP struct {
	caps   map[string]any
	uri    string
	mu     sync.Mutex
	docs   map[string]*text.Buffer
	handle func(method string, params json.RawMessage, docText string) (any, error)
}

func (s *uiSyncedCompletionLSP) applyDidOpen(raw json.RawMessage) {
	var p struct {
		TextDocument struct {
			URI  string `json:"uri"`
			Text string `json:"text"`
		} `json:"textDocument"`
	}
	if json.Unmarshal(raw, &p) != nil || p.TextDocument.URI == "" {
		return
	}
	s.mu.Lock()
	if s.docs == nil {
		s.docs = map[string]*text.Buffer{}
	}
	s.docs[p.TextDocument.URI] = text.New(p.TextDocument.Text)
	s.mu.Unlock()
}

func (s *uiSyncedCompletionLSP) applyDidChange(raw json.RawMessage) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		ContentChanges []lsp.ContentChange `json:"contentChanges"`
	}
	if json.Unmarshal(raw, &p) != nil || p.TextDocument.URI == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.docs == nil {
		s.docs = map[string]*text.Buffer{}
	}
	buf := s.docs[p.TextDocument.URI]
	for _, ch := range p.ContentChanges {
		if ch.Range == nil {
			buf = text.New(ch.Text)
			continue
		}
		if buf == nil {
			buf = text.New("")
		}
		edits, err := lsp.Edits(buf, []lsp.TextEdit{{Range: *ch.Range, NewText: ch.Text}})
		if err != nil || len(edits) == 0 {
			continue
		}
		buf.Apply(edits, nil, nil)
	}
	s.docs[p.TextDocument.URI] = buf
}

// Handle processes didOpen/didChange synchronously in wire arrival order and
// captures the resulting document snapshot before dispatching each request on
// a worker goroutine (matching servers such as rust-analyzer).
func (s *uiSyncedCompletionLSP) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Method == "initialize" {
		_ = conn.Reply(ctx, req.ID, map[string]any{"capabilities": s.caps})
		return
	}
	var raw json.RawMessage
	if req.Params != nil {
		raw = *req.Params
	}
	if req.Notif {
		switch req.Method {
		case "textDocument/didOpen":
			s.applyDidOpen(raw)
		case "textDocument/didChange":
			s.applyDidChange(raw)
		}
		return
	}
	s.mu.Lock()
	snap := ""
	if buf := s.docs[s.uri]; buf != nil {
		snap = buf.String()
	}
	s.mu.Unlock()
	go func() {
		res, err := s.handle(req.Method, raw, snap)
		if err != nil {
			_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: jsonrpc2.CodeInternalError, Message: err.Error()})
			return
		}
		_ = conn.Reply(ctx, req.ID, res)
	}()
}

func attachSyncedFakeLSP(t *testing.T, a *App, lang string, caps map[string]any, handle func(method string, params json.RawMessage, docText string) (any, error)) *lsp.Client {
	t.Helper()
	d := a.view().Doc
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	handler := &uiSyncedCompletionLSP{caps: caps, uri: lsp.URI(d.Path), handle: handle}
	srv := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), handler)
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		_ = serverConn.Close()
	})
	c, err := lsp.StartStream(ctx, a.root, config.Server{Command: "fake-synced-lsp"}, clientConn, nil, nil, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	t.Cleanup(c.Close)
	c.OpenBuffer(d.Path, lang, d.Buffer)
	a.bindTestLSP(d, "test", c)
	return c
}

func TestCompletionContinuousFuzzyFilterAndBackspace(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "fmt.")
	a.view().Set(4, false)
	d := a.view().Doc
	a.completion = &completionState{
		Doc:       d,
		Version:   d.Buffer.Version,
		Head:      4,
		Anchor:    4,
		HasAnchor: true,
		FetchHead: 4,
		FromLSP:   true,
		AllItems: []completionCandidate{
			{Item: lsp.Completion{Label: "Errorf", Kind: 3}, Source: completionSrcLSP},
			{Item: lsp.Completion{Label: "Println", Kind: 3}, Source: completionSrcLSP},
			{Item: lsp.Completion{Label: "Printf", Kind: 3}, Source: completionSrcLSP},
			{Item: lsp.Completion{Label: "Print", Kind: 3}, Source: completionSrcLSP},
			{Item: lsp.Completion{Label: "Format", Kind: 3}, Source: completionSrcLSP},
		},
	}
	a.refilterCompletion()
	if a.completion == nil || len(a.completion.Items) != 5 {
		t.Fatalf("expected 5 items initially, got %+v", a.completion)
	}

	// Type 'P', 'l' -> should stay open without flicker and rank Println first via fuzzy match.
	a.key(tcell.NewEventKey(tcell.KeyRune, "P", tcell.ModNone))
	if a.completion == nil || len(a.completion.Items) != 3 {
		t.Fatalf("expected 3 'P' matches staying open, got %+v", a.completion)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "l", tcell.ModNone))
	if a.completion == nil || len(a.completion.Items) != 1 || a.completion.Items[0].Label != "Println" {
		t.Fatalf("expected fuzzy match 'Println' for 'Pl', got %+v", a.completion)
	}
	if len(a.completion.Matches) != 1 || len(a.completion.Matches[0]) < 2 {
		t.Fatalf("expected fuzzy match highlight positions, got %+v", a.completion.Matches)
	}

	// Backspace 'l' -> widens back to 3 items while staying open.
	a.key(tcell.NewEventKey(tcell.KeyBackspace2, "", tcell.ModNone))
	if a.completion == nil || len(a.completion.Items) != 3 {
		t.Fatalf("expected backspace to widen back to 3 matches, got %+v", a.completion)
	}

	// Accept Print with Tab (exact prefix 'P' -> Print is shortest or first).
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if a.completion != nil {
		t.Fatal("expected completion popup to close after accept")
	}
	if !strings.HasPrefix(d.Buffer.String(), "fmt.Print") {
		t.Fatalf("unexpected accepted text: %q", d.Buffer.String())
	}
}

func TestCompletionTextEditAdjustsEndAfterTyping(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "fmt.P")
	a.view().Set(5, false)
	d := a.view().Doc
	// Simulate LSP response fetched at offset 5 with TextEdit covering [4, 5).
	a.completion = &completionState{
		Doc:       d,
		Version:   d.Buffer.Version,
		Head:      5,
		Anchor:    4,
		HasAnchor: true,
		FetchHead: 5,
		FromLSP:   true,
		AllItems: []completionCandidate{
			{
				Item: lsp.Completion{
					Label: "Println",
					TextEdit: &lsp.CompletionTextEdit{
						Range:   &lsp.Range{Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 5}},
						NewText: "Println",
					},
				},
				Source: completionSrcLSP,
			},
		},
	}
	a.refilterCompletion()
	// User types 'r' and 'i' before accepting.
	a.key(tcell.NewEventKey(tcell.KeyRune, "r", tcell.ModNone))
	a.key(tcell.NewEventKey(tcell.KeyRune, "i", tcell.ModNone))
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if got := d.Buffer.String(); got != "fmt.Println" {
		t.Fatalf("expected TextEdit.End to absorb typed suffix, got %q", got)
	}
}

func TestLocalCompletionASTBufferAndKeywords(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "worker.rs")
	src := "struct TaskRunner {}\nfn execute_job() {\n    let custom_value = 1;\n    ex\n}\n"
	d.Buffer = text.New(src)
	pos := strings.Index(src, "    ex") + len("    ex")
	a.view().Set(pos, false)

	// Populate AST symbols as runHighlight does.
	sdoc := syntax.Open(d.Path, []byte(src))
	if sdoc == nil {
		t.Fatal("expected Tree-sitter Rust document")
	}
	defer sdoc.Close()
	a.syntaxDocs = map[*editor.Document]*docSyntaxState{
		d: {doc: sdoc, path: d.Path, buffer: d.Buffer, symbols: sdoc.CompletionSymbols()},
	}

	// Open a second Rust buffer to test cross-buffer identifiers.
	other := &editor.Document{Path: filepath.Join(a.root, "helper.rs"), Buffer: text.New("fn export_metrics() {}\n")}
	a.docs = append(a.docs, other)

	a.requestCompletion(true)
	if a.completion == nil || len(a.completion.Items) == 0 {
		t.Fatal("expected local completion items without LSP")
	}
	labels := map[string]bool{}
	for _, it := range a.completion.Items {
		labels[it.Label] = true
	}
	if !labels["execute_job"] {
		t.Fatalf("expected AST symbol execute_job, got %+v", a.completion.Items)
	}
	if !labels["extern"] {
		t.Fatalf("expected Rust keyword extern, got %+v", a.completion.Items)
	}
	if !labels["export_metrics"] {
		t.Fatalf("expected cross-buffer symbol export_metrics, got %+v", a.completion.Items)
	}
	// Active-file AST symbol should rank ahead of keyword & cross-buffer word.
	if a.completion.Items[0].Label != "execute_job" {
		t.Fatalf("expected execute_job ranked first, got %q", a.completion.Items[0].Label)
	}
}

func TestLSPTriggerCharacterAndMemberNoLocalPollution(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "localNoise := 1\nobj")
	a.view().Set(d.Buffer.Len(), false)

	var gotTriggerKind float64
	var gotTriggerChar string
	attachFakeLSP(t, a, map[string]any{
		"completionProvider": map[string]any{
			"triggerCharacters": []string{".", ":"},
		},
	}, func(method string, params json.RawMessage) (any, error) {
		if method == "textDocument/completion" {
			var p struct {
				Context struct {
					TriggerKind      float64 `json:"triggerKind"`
					TriggerCharacter string  `json:"triggerCharacter"`
				} `json:"context"`
			}
			_ = json.Unmarshal(params, &p)
			gotTriggerKind = p.Context.TriggerKind
			gotTriggerChar = p.Context.TriggerCharacter
			// Return empty list on member access -> must NOT pollute with localNoise!
			return []lsp.Completion{}, nil
		}
		return nil, nil
	})

	a.key(tcell.NewEventKey(tcell.KeyRune, ".", tcell.ModNone))
	if a.completionDue.IsZero() {
		t.Fatal("expected trigger character '.' to schedule completion")
	}
	if a.completionTriggerKind != 2 || a.completionTriggerChar != "." {
		t.Fatalf("expected triggerKind=2 triggerChar='.', got %d %q", a.completionTriggerKind, a.completionTriggerChar)
	}
	a.runScheduledCompletion()

	// Drain posted callback.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case fn := <-a.updates:
			fn()
			goto done
		case <-time.After(10 * time.Millisecond):
		}
	}
done:
	if gotTriggerKind != 2 || gotTriggerChar != "." {
		t.Fatalf("LSP did not receive trigger context: kind=%v char=%q", gotTriggerKind, gotTriggerChar)
	}
	if a.completion != nil {
		t.Fatalf("expected no local buffer pollution on empty member completion, got %+v", a.completion.Items)
	}
}

func TestCompletionMouseWheelAndClick(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "fmt.")
	a.view().Set(4, false)
	d := a.view().Doc
	a.completion = &completionState{
		Doc:       d,
		Version:   d.Buffer.Version,
		Head:      4,
		Anchor:    4,
		HasAnchor: true,
		FetchHead: 4,
		Items: []lsp.Completion{
			{Label: "Print"},
			{Label: "Printf"},
			{Label: "Println"},
		},
	}
	a.draw()
	r := a.completion.Rect
	if r.W == 0 || r.H == 0 {
		t.Fatal("expected completion Rect to be populated on draw")
	}
	// Wheel down inside popup moves selection.
	if !a.handleCompletionMouse(r.X+2, r.Y+1, false, 3) {
		t.Fatal("expected mouse wheel inside completion popup to be handled")
	}
	if a.completion.Selected != 1 {
		t.Fatalf("expected Selected=1 after wheel down, got %d", a.completion.Selected)
	}
	// Click third row (Println) accepts it.
	if !a.handleCompletionMouse(r.X+2, r.Y+3, true, 0) {
		t.Fatal("expected click inside completion popup to be handled")
	}
	if a.completion != nil {
		t.Fatal("expected popup to close after click accept")
	}
	if d.Buffer.String() != "fmt.Println" {
		t.Fatalf("expected fmt.Println after click, got %q", d.Buffer.String())
	}
}

func drainCompletionUpdate(t *testing.T, a *App, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		select {
		case fn := <-a.updates:
			fn()
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !cond() {
		t.Fatal("timed out waiting for completion update")
	}
}

func TestLSPCompletionEditMappingBackspaceInsertAndSameLineAdditionalEdits(t *testing.T) {
	newTextEdit := func(startChar, endChar int, newText string) *lsp.CompletionTextEdit {
		return &lsp.CompletionTextEdit{
			Range:   &lsp.Range{Start: lsp.Position{Line: 0, Character: startChar}, End: lsp.Position{Line: 0, Character: endChar}},
			NewText: newText,
		}
	}

	t.Run("backspace_preserves_closing_paren", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "fo)")
		a.view().Set(2, false)
		attachFakeLSP(t, a, map[string]any{"completionProvider": map[string]any{}}, func(method string, _ json.RawMessage) (any, error) {
			if method == "textDocument/completion" {
				return []lsp.Completion{{Label: "foo", TextEdit: newTextEdit(0, 2, "foo")}}, nil
			}
			return nil, nil
		})
		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool { return a.completion != nil })

		// Backspace from "fo|)" to "f|)" then accept with Tab -> must preserve ')'.
		a.key(tcell.NewEventKey(tcell.KeyBackspace2, "", tcell.ModNone))
		if a.completion == nil {
			t.Fatal("expected completion popup to stay open after backspace inside prefix")
		}
		a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		if got := d.Buffer.String(); got != "foo)" {
			t.Fatalf("backspace + Tab ate text after caret: got %q, want %q", got, "foo)")
		}
	})

	t.Run("insert_preserves_closing_paren", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "fo)")
		a.view().Set(2, false)
		attachFakeLSP(t, a, map[string]any{"completionProvider": map[string]any{}}, func(method string, _ json.RawMessage) (any, error) {
			if method == "textDocument/completion" {
				return []lsp.Completion{{Label: "foobar", TextEdit: newTextEdit(0, 2, "foobar")}}, nil
			}
			return nil, nil
		})
		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool { return a.completion != nil })

		a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone))
		a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		if got := d.Buffer.String(); got != "foobar)" {
			t.Fatalf("insert + Tab corrupted suffix: got %q, want %q", got, "foobar)")
		}
	})

	t.Run("same_line_additional_edit_after_cursor_shifts_with_backspace_and_insert", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "fo) // old")
		a.view().Set(2, false)
		attachFakeLSP(t, a, map[string]any{"completionProvider": map[string]any{}}, func(method string, _ json.RawMessage) (any, error) {
			if method == "textDocument/completion" {
				return []lsp.Completion{{
					Label:    "foobar",
					TextEdit: newTextEdit(0, 2, "foobar"),
					AdditionalTextEdits: []lsp.TextEdit{{
						Range:   lsp.Range{Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 10}},
						NewText: "// new",
					}},
				}}, nil
			}
			return nil, nil
		})
		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool { return a.completion != nil })

		// Backspace -> "f|) // old", then insert 'o', 'b' -> "fob|) // old", then Tab.
		a.key(tcell.NewEventKey(tcell.KeyBackspace2, "", tcell.ModNone))
		a.key(tcell.NewEventKey(tcell.KeyRune, "o", tcell.ModNone))
		a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone))
		a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		if got := d.Buffer.String(); got != "foobar) // new" {
			t.Fatalf("same-line additionalTextEdit shifted wrongly: got %q, want %q", got, "foobar) // new")
		}
	})

	t.Run("in_flight_typing_maps_request_version_ranges", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "fo) // old")
		a.view().Set(2, false)
		gate := make(chan struct{})
		attachFakeLSP(t, a, map[string]any{"completionProvider": map[string]any{}}, func(method string, _ json.RawMessage) (any, error) {
			if method == "textDocument/completion" {
				<-gate
				return []lsp.Completion{{
					Label:    "foobar",
					TextEdit: newTextEdit(0, 2, "foobar"),
					AdditionalTextEdits: []lsp.TextEdit{{
						Range:   lsp.Range{Start: lsp.Position{Line: 0, Character: 4}, End: lsp.Position{Line: 0, Character: 10}},
						NewText: "// new",
					}},
				}}, nil
			}
			return nil, nil
		})
		a.requestCompletion(true)
		// Type 'b' while request is still in-flight -> buffer becomes "fob) // old".
		a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone))
		close(gate)
		drainCompletionUpdate(t, a, func() bool { return a.completion != nil })

		a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		if got := d.Buffer.String(); got != "foobar) // new" {
			t.Fatalf("in-flight range mapping failed: got %q, want %q", got, "foobar) // new")
		}
	})

	t.Run("in_flight_consecutive_typing_replays_per_transaction", func(t *testing.T) {
		// Reviewer repro: at "f|)" request range [0,1) -> "fobaz", type 'o' then 'b'
		// before LSP replies -> popup must stay valid and Tab must produce "fobaz) // new".
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "f) // old")
		a.view().Set(1, false)
		gate := make(chan struct{})
		attachFakeLSP(t, a, map[string]any{"completionProvider": map[string]any{}}, func(method string, _ json.RawMessage) (any, error) {
			if method == "textDocument/completion" {
				<-gate
				return []lsp.Completion{{
					Label:    "fobaz",
					TextEdit: newTextEdit(0, 1, "fobaz"),
					AdditionalTextEdits: []lsp.TextEdit{{
						Range:   lsp.Range{Start: lsp.Position{Line: 0, Character: 3}, End: lsp.Position{Line: 0, Character: 9}},
						NewText: "// new",
					}},
				}}, nil
			}
			return nil, nil
		})
		a.requestCompletion(true)
		a.key(tcell.NewEventKey(tcell.KeyRune, "o", tcell.ModNone))
		a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone))
		close(gate)
		drainCompletionUpdate(t, a, func() bool { return a.completion != nil })

		a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		if got := d.Buffer.String(); got != "fobaz) // new" {
			t.Fatalf("consecutive in-flight typing failed: got %q, want %q", got, "fobaz) // new")
		}
	})

	t.Run("unmappable_edit_discards_stale_and_schedules_refetch", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "ab)")
		a.view().Set(2, false)
		attachFakeLSP(t, a, map[string]any{"completionProvider": map[string]any{}}, func(method string, _ json.RawMessage) (any, error) {
			if method == "textDocument/completion" {
				// TextEdit starts at byte 1 (not 0), so backspacing past byte 1 is unmappable.
				return []lsp.Completion{{Label: "abc", TextEdit: newTextEdit(1, 2, "bc")}}, nil
			}
			return nil, nil
		})
		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool { return a.completion != nil })

		// First backspace deletes 'b' ([1,2) -> [1,1)), still valid.
		a.key(tcell.NewEventKey(tcell.KeyBackspace2, "", tcell.ModNone))
		// Second backspace deletes 'a' ([0,1)), which is before mStart=1 -> unmappable!
		a.key(tcell.NewEventKey(tcell.KeyBackspace2, "", tcell.ModNone))
		if a.completion != nil {
			t.Fatalf("expected unmappable completion to be discarded, got %+v", a.completion.Items)
		}
		if a.completionDue.IsZero() {
			t.Fatal("expected unmappable completion to schedule a refetch")
		}
	})
}

func TestLocalCompletionExcludesOtherLanguagesCommentsStringsAndCJK(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "service.go")
	src := `package app

// CommentUselessToken 中文说明字符
func loadProfile() string {
	_ = "StringUselessToken"
	lo
	return ""
}
`
	d.Buffer = text.New(src)
	pos := strings.Index(src, "\tlo\n") + len("\tlo")
	a.view().Set(pos, false)

	sdoc := syntax.Open(d.Path, []byte(src))
	if sdoc == nil {
		t.Fatal("expected Go Tree-sitter document")
	}
	defer sdoc.Close()
	a.syntaxDocs = map[*editor.Document]*docSyntaxState{
		d: {doc: sdoc, path: d.Path, buffer: d.Buffer, symbols: sdoc.CompletionSymbols()},
	}

	// Open unrelated files (Markdown, JSON, Python) that previously polluted completion.
	a.docs = append(a.docs,
		&editor.Document{Path: filepath.Join(a.root, "README.md"), Buffer: text.New("# Readme\nloadMarkdownNoise lorem ipsum\n")},
		&editor.Document{Path: filepath.Join(a.root, "config.json"), Buffer: text.New(`{"loadJsonNoise": "loremJson"}`)},
		&editor.Document{Path: filepath.Join(a.root, "helper.py"), Buffer: text.New("def loadPythonNoise():\n    pass\n")},
	)

	a.requestCompletion(true)
	if a.completion == nil || len(a.completion.Items) == 0 {
		t.Fatal("expected local completion items")
	}
	labels := map[string]bool{}
	for _, it := range a.completion.Items {
		labels[it.Label] = true
	}
	if !labels["loadProfile"] {
		t.Fatalf("expected loadProfile in completions, got %+v", a.completion.Items)
	}
	for _, bad := range []string{"loadMarkdownNoise", "lorem", "loadJsonNoise", "loremJson", "loadPythonNoise", "CommentUselessToken", "StringUselessToken", "中文说明字符"} {
		if labels[bad] {
			t.Fatalf("useless cross-file/comment/string token %q polluted completions: %+v", bad, a.completion.Items)
		}
	}
}

func TestCompletionMatchingPrecisionEliminatesNoise(t *testing.T) {
	items := []completionCandidate{
		{Item: lsp.Completion{Label: "assistant", Kind: 1}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "request", Kind: 3}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "startServer", Kind: 3}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "getStatus", Kind: 2}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "build", Kind: 3}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "kind", Kind: 5}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "userId", Kind: 5}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "user_id", Kind: 5}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "bar", Kind: 6}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "alpha", Kind: 6}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "refilterCompletion", Kind: 2}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "Println", Kind: 3}, Source: completionSrcLSP},
	}

	matchSet := func(prefix string) map[string]bool {
		lp := strings.ToLower(prefix)
		out := map[string]bool{}
		for i := range items {
			cand := &items[i]
			if _, _, _, ok := matchCompletionCandidate(cand, prefix, lp, nil); ok {
				out[cand.Item.Label] = true
			}
		}
		return out
	}

	// Single letter "a" must only match prefix ("alpha", "assistant"), never mid-word "bar".
	mA := matchSet("a")
	if !mA["alpha"] || mA["bar"] || mA["startServer"] {
		t.Fatalf("single-char 'a' matched mid-word noise: %+v", mA)
	}

	// "st" must match prefix ("startServer") and boundary ("getStatus"), NEVER mid-word "assistant"/"request".
	mSt := matchSet("st")
	if !mSt["startServer"] || !mSt["getStatus"] {
		t.Fatalf("expected 'st' to match startServer & getStatus, got %+v", mSt)
	}
	if mSt["assistant"] || mSt["request"] {
		t.Fatalf("'st' matched unanchored mid-word noise: %+v", mSt)
	}

	// "id" must match camel/snake boundaries ("userId", "user_id"), NEVER mid-word "build"/"kind".
	mId := matchSet("id")
	if !mId["userId"] || !mId["user_id"] {
		t.Fatalf("expected 'id' to match userId & user_id, got %+v", mId)
	}
	if mId["build"] || mId["kind"] {
		t.Fatalf("'id' matched unanchored mid-word noise: %+v", mId)
	}

	// CamelCase initials ("rfC") and anchored fuzzy ("Pl") still match cleanly.
	if !matchSet("rfC")["refilterCompletion"] {
		t.Fatal("expected camelCase 'rfC' to match refilterCompletion")
	}
	if !matchSet("Pl")["Println"] {
		t.Fatal("expected anchored fuzzy 'Pl' to match Println")
	}
}

func TestLSPSortTextPreservedWithinMatchTierAndDeprecatedDemoted(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "svc.Get")
	a.view().Set(7, false)
	d := a.view().Doc
	a.completion = &completionState{
		Doc:       d,
		Version:   d.Buffer.Version,
		Head:      7,
		Anchor:    4,
		HasAnchor: true,
		FetchHead: 7,
		FromLSP:   true,
		AllItems: []completionCandidate{
			{Item: lsp.Completion{Label: "Getwd", Kind: 3, SortText: "00050"}, Source: completionSrcLSP},
			{Item: lsp.Completion{Label: "GetOld", Kind: 2, SortText: "00001", Tags: []int{1}}, Source: completionSrcLSP},
			{Item: lsp.Completion{Label: "GetUserProfile", Kind: 2, SortText: "00000"}, Source: completionSrcLSP},
			{Item: lsp.Completion{Label: " GetName(id int)", Kind: 2, SortText: "00010"}, Source: completionSrcLSP},
		},
	}
	a.refilterCompletion()
	if a.completion == nil || len(a.completion.Items) != 4 {
		t.Fatalf("expected 4 items, got %+v", a.completion)
	}
	// Longer local method with better SortText ("00000") must beat shorter unimported symbol ("00050").
	if a.completion.Items[0].Label != "GetUserProfile" {
		t.Fatalf("expected GetUserProfile first via SortText, got order: %+v", a.completion.Items)
	}
	// Leading-space clangd label (" GetName(id int)") matches prefix tier and follows SortText "00010".
	if a.completion.Items[1].Label != " GetName(id int)" {
		t.Fatalf("expected clangd leading-space method second, got order: %+v", a.completion.Items)
	}
	// Deprecated item (tags:[1]) must be demoted to the bottom.
	if a.completion.Items[3].Label != "GetOld" {
		t.Fatalf("expected deprecated GetOld last, got order: %+v", a.completion.Items)
	}
}

func TestLSPStrictIsolationNoLocalFallbackOnEmpty(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "localNoiseSymbol := 1\nloc")
	a.view().Set(d.Buffer.Len(), false)

	attachFakeLSP(t, a, map[string]any{
		"completionProvider": map[string]any{"triggerCharacters": []string{"."}},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "textDocument/completion" {
			return lsp.CompletionList{IsIncomplete: false, Items: nil}, nil
		}
		return nil, nil
	})

	a.requestCompletion(true)
	// Drain callback.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case fn := <-a.updates:
			fn()
			goto checked
		case <-time.After(10 * time.Millisecond):
		}
	}
checked:
	if a.completion != nil {
		t.Fatalf("expected strict LSP isolation (no local fallback pollution when LSP is active), got %+v", a.completion.Items)
	}
}

func TestLSPIncompleteInFlightAndBackspaceRefetch(t *testing.T) {
	t.Run("in_flight_typing_with_isIncomplete_schedules_refetch", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "app.")
		a.view().Set(4, false)

		gate := make(chan struct{})
		calls := 0
		attachFakeLSP(t, a, map[string]any{
			"completionProvider": map[string]any{"triggerCharacters": []string{"."}},
		}, func(method string, _ json.RawMessage) (any, error) {
			if method == "textDocument/completion" {
				calls++
				if calls == 1 {
					<-gate
					// Simulated truncated top-100 response that does NOT include WriteConfig.
					return lsp.CompletionList{
						IsIncomplete: true,
						Items:        []lsp.Completion{{Label: "AlphaField", Kind: 5}},
					}, nil
				}
				return lsp.CompletionList{
					IsIncomplete: false,
					Items:        []lsp.Completion{{Label: "WriteConfig", Kind: 2}},
				}, nil
			}
			return nil, nil
		})

		a.requestCompletionWithTrigger(false, 2, ".")
		// User types "Wr" while initial "." request is still in flight.
		a.key(tcell.NewEventKey(tcell.KeyRune, "W", tcell.ModNone))
		a.key(tcell.NewEventKey(tcell.KeyRune, "r", tcell.ModNone))
		close(gate)

		// Drain first (truncated) response -> must schedule a refetch even though 0 items matched "Wr".
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if !a.completionDue.IsZero() && a.completionReq == nil {
				break
			}
			select {
			case fn := <-a.updates:
				fn()
			case <-time.After(10 * time.Millisecond):
			}
		}
		if a.completionDue.IsZero() {
			t.Fatal("expected in-flight typing on isIncomplete response to schedule refetch")
		}

		// Execute scheduled refetch -> WriteConfig must now appear!
		a.runScheduledCompletion()
		drainCompletionUpdate(t, a, func() bool {
			return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "WriteConfig"
		})
	})

	t.Run("backspace_before_FetchHead_schedules_refetch", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "app.wor")
		a.view().Set(7, false)

		calls := 0
		attachFakeLSP(t, a, map[string]any{
			"completionProvider": map[string]any{"triggerCharacters": []string{"."}},
		}, func(method string, _ json.RawMessage) (any, error) {
			if method == "textDocument/completion" {
				calls++
				if calls == 1 {
					// Server already filtered to "wor" and returned isIncomplete=false.
					return lsp.CompletionList{
						IsIncomplete: false,
						Items:        []lsp.Completion{{Label: "workspace", Kind: 2}},
					}, nil
				}
				return lsp.CompletionList{
					IsIncomplete: false,
					Items: []lsp.Completion{
						{Label: "workspace", Kind: 2},
						{Label: "width", Kind: 5},
					},
				}, nil
			}
			return nil, nil
		})

		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool { return a.completion != nil && len(a.completion.Items) == 1 })

		// Backspace "r" and "o" -> "app.w" (head < FetchHead): must schedule refetch!
		a.key(tcell.NewEventKey(tcell.KeyBackspace2, "", tcell.ModNone))
		a.key(tcell.NewEventKey(tcell.KeyBackspace2, "", tcell.ModNone))
		if a.completionDue.IsZero() {
			t.Fatal("expected backspace before FetchHead to schedule LSP refetch")
		}
		a.runScheduledCompletion()
		drainCompletionUpdate(t, a, func() bool {
			if a.completion == nil {
				return false
			}
			for _, it := range a.completion.Items {
				if it.Label == "width" {
					return true
				}
			}
			return false
		})
	})
}

func TestLocalMemberCompletionAndSameDirSiblingASTCache(t *testing.T) {
	a, _ := testApp(t)
	// Write an unopened sibling Go file and an unrelated Markdown file in the same directory.
	siblingSrc := `package demo

type AppState struct {
	WorkspaceRoot string
}

func (st *AppState) ReloadConfig() error { return nil }
`
	if err := os.WriteFile(filepath.Join(a.root, "state.go"), []byte(siblingSrc), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.root, "README.md"), []byte("# Docs\nReloadMarkdownGarbage\n"), 0644); err != nil {
		t.Fatal(err)
	}

	d := a.view().Doc
	d.Path = filepath.Join(a.root, "handler.go")
	src := `package demo

func handle(st *AppState) {
	localOnlyVar := 42
	_ = localOnlyVar
	st.
}
`
	d.Buffer = text.New(src)
	pos := strings.Index(src, "st.") + len("st.")
	a.view().Set(pos, false)

	sdoc := syntax.Open(d.Path, []byte(src))
	if sdoc == nil {
		t.Fatal("expected Go syntax doc")
	}
	defer sdoc.Close()
	a.syntaxDocs = map[*editor.Document]*docSyntaxState{
		d: {doc: sdoc, path: d.Path, buffer: d.Buffer, symbols: sdoc.CompletionSymbols()},
	}

	// Trigger local completion after `st.` (no LSP attached).
	// Do NOT call requestCompletion a second time: the pending cold-cache request
	// must automatically populate completions once the sibling AST scan finishes.
	a.requestCompletion(true)
	drainCompletionUpdate(t, a, func() bool {
		if a.completion == nil {
			return false
		}
		labels := map[string]bool{}
		for _, it := range a.completion.Items {
			labels[it.Label] = true
		}
		return labels["WorkspaceRoot"] && labels["ReloadConfig"]
	})

	labels := map[string]bool{}
	for _, it := range a.completion.Items {
		labels[it.Label] = true
	}
	// Member access must NOT include keywords, non-member local vars, or README words.
	for _, forbidden := range []string{"return", "func", "localOnlyVar", "ReloadMarkdownGarbage"} {
		if labels[forbidden] {
			t.Fatalf("member completion leaked non-member/unrelated item %q: %+v", forbidden, a.completion.Items)
		}
	}
	if a.completion.SourceLabel != "Local" {
		t.Fatalf("expected SourceLabel=Local, got %q", a.completion.SourceLabel)
	}
}

func TestLSPSortTextMixedWithOmittedIsPermutationInvariant(t *testing.T) {
	items := []completionCandidate{
		{Item: lsp.Completion{Label: "GetAlpha", Kind: 6, SortText: "1"}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "GetGamma", Kind: 5, SortText: "2"}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "GetBeta", Kind: 2}, Source: completionSrcLSP}, // SortText omitted -> defaults to Label
	}
	perms := [][3]int{
		{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0},
	}
	want := []string{"GetAlpha", "GetGamma", "GetBeta"}
	for _, p := range perms {
		a, _ := testApp(t)
		insertSource(a, "svc.Get")
		a.view().Set(7, false)
		d := a.view().Doc
		a.completion = &completionState{
			Doc:       d,
			Version:   d.Buffer.Version,
			Head:      7,
			Anchor:    4,
			HasAnchor: true,
			FetchHead: 7,
			FromLSP:   true,
			AllItems:  []completionCandidate{items[p[0]], items[p[1]], items[p[2]]},
		}
		a.refilterCompletion()
		if a.completion == nil || len(a.completion.Items) != 3 {
			t.Fatalf("perm %v: expected 3 items, got %+v", p, a.completion)
		}
		for i, w := range want {
			if a.completion.Items[i].Label != w {
				t.Fatalf("perm %v: item[%d] = %q, want %q (all=%+v)", p, i, a.completion.Items[i].Label, w, a.completion.Items)
			}
		}
	}
}

func TestLocalCompletionColdDirCacheRefreshesAndHonorsCancellation(t *testing.T) {
	setup := func(t *testing.T) (*App, *editor.Document) {
		t.Helper()
		a, _ := testApp(t)
		siblingSrc := "package demo\ntype AppState struct { WorkspaceRoot string }\nfunc (st *AppState) ReloadConfig() error { return nil }\n"
		if err := os.WriteFile(filepath.Join(a.root, "state.go"), []byte(siblingSrc), 0644); err != nil {
			t.Fatal(err)
		}
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "handler.go")
		src := "package demo\nfunc handle(st *AppState) {\n\tst.Reload\n}\n"
		d.Buffer = text.New(src)
		pos := strings.Index(src, "st.Reload") + len("st.Reload")
		a.view().Set(pos, false)
		return a, d
	}

	t.Run("first_miss_refreshes_automatically_when_dir_index_finishes", func(t *testing.T) {
		a, _ := setup(t)
		// Single request on cold cache: active file has no Reload* member, so
		// popup starts nil while pendingLocalComp waits for async sibling indexing.
		a.requestCompletion(true)
		if a.completion != nil {
			t.Fatalf("expected empty initial completion before async sibling index finishes, got %+v", a.completion.Items)
		}
		drainCompletionUpdate(t, a, func() bool {
			return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "ReloadConfig"
		})
	})

	t.Run("cursor_move_cancels_pending_cold_cache_refresh", func(t *testing.T) {
		a, _ := setup(t)
		a.requestCompletion(true)
		// Move cursor away before sibling indexing finishes.
		a.view().Set(0, false)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if !a.dirSymbolsLoading(a.view().Doc) {
				break
			}
			select {
			case fn := <-a.updates:
				fn()
			case <-time.After(10 * time.Millisecond):
			}
		}
		if a.completion != nil {
			t.Fatalf("expected moved cursor to cancel pending local completion, got %+v", a.completion.Items)
		}
	})

	t.Run("escape_cancels_pending_cold_cache_refresh", func(t *testing.T) {
		a, _ := setup(t)
		a.requestCompletion(true)
		a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if !a.dirSymbolsLoading(a.view().Doc) {
				break
			}
			select {
			case fn := <-a.updates:
				fn()
			case <-time.After(10 * time.Millisecond):
			}
		}
		if a.completion != nil {
			t.Fatalf("expected Esc to cancel pending local completion, got %+v", a.completion.Items)
		}
	})
}

func TestLocalCompletionWindowIgnoresBlockCommentStartingBeforeWindow(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "large_comment.go")

	// Construct a >128 KiB block comment that opens before winStart and contains
	// ReviewLeakIdentifier inside the active ±128 KiB window.
	var sb strings.Builder
	sb.WriteString("package demo\n/*\n")
	sb.WriteString(strings.Repeat("comment padding line for crossing 128KiB window boundary\n", 2600))
	sb.WriteString("ReviewLeakIdentifier should never be suggested\n")
	sb.WriteString("*/\nfunc RevisePlan() {}\nfunc run() {\n\tRevi\n}\n")
	src := sb.String()
	d.Buffer = text.New(src)
	pos := strings.Index(src, "\tRevi\n") + len("\tRevi")
	a.view().Set(pos, false)

	// Verify both BEFORE Tree-sitter syntaxDocs finishes parsing (lexical state path)
	// AND AFTER syntaxDocs is synced (lexical state + AST NonCodeRanges path).
	for _, withAST := range []bool{false, true} {
		a.dismissCompletion()
		if withAST {
			sdoc := syntax.Open(d.Path, []byte(src))
			if sdoc == nil {
				t.Fatal("failed to parse Go syntax doc")
			}
			defer sdoc.Close()
			a.syntaxDocs = map[*editor.Document]*docSyntaxState{
				d: {doc: sdoc, docBuffer: d.Buffer, docVersion: d.Buffer.Version, path: d.Path, buffer: d.Buffer, symbols: sdoc.CompletionSymbols()},
			}
		} else {
			a.syntaxDocs = map[*editor.Document]*docSyntaxState{}
		}
		a.requestCompletion(true)
		if a.completion == nil || len(a.completion.Items) == 0 {
			t.Fatalf("withAST=%v: expected RevisePlan in completions", withAST)
		}
		labels := map[string]bool{}
		for _, it := range a.completion.Items {
			labels[it.Label] = true
		}
		if labels["ReviewLeakIdentifier"] {
			t.Fatalf("withAST=%v: block comment identifier starting before winStart leaked into completion: %+v", withAST, a.completion.Items)
		}
		if !labels["RevisePlan"] {
			t.Fatalf("withAST=%v: expected RevisePlan after closing block comment, got %+v", withAST, a.completion.Items)
		}
	}
}

func TestCompletionPopupSourceBadgeAndLSPStatus(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "fmt.")
	a.view().Set(4, false)

	// Starting state appears in status bar.
	a.starting["go"] = true
	if st := a.status(); !strings.Contains(st, "LSP starting…") {
		t.Fatalf("expected status to show 'LSP starting…', got %q", st)
	}
	delete(a.starting, "go")

	a.completion = &completionState{
		Doc:         d,
		Version:     d.Buffer.Version,
		Head:        4,
		Anchor:      4,
		HasAnchor:   true,
		FetchHead:   4,
		FromLSP:     true,
		SourceLabel: "LSP",
		Items: []lsp.Completion{
			{Label: "Print", LabelDetails: &lsp.CompletionLabelDetails{Detail: "(a ...any)"}},
			{Label: "Println", Detail: "func(a ...any)"},
		},
	}
	a.draw()
	r := a.completion.Rect
	bottomRow := lspScreenRowText(a, r.Y+r.H-1, r.X, r.X+r.W)
	if !strings.Contains(bottomRow, "LSP") {
		t.Fatalf("expected bottom border of completion popup to show LSP source badge, got %q", bottomRow)
	}
	firstRow := lspScreenRowText(a, r.Y+1, r.X, r.X+r.W)
	if !strings.Contains(firstRow, "(a ...any)") {
		t.Fatalf("expected completion row to display EffectiveDetail from LabelDetails, got %q", firstRow)
	}

	// Verify terminal-default theme stays palette-safe with source badge.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)
}

func TestCompletionResolvePreservesMappedMainEditAndMapsAdditionalEdits(t *testing.T) {
	t.Run("accept_resolve_preserves_mapped_itemDefaults_editRange_and_maps_additional_edits", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "package main\n\nobj.a // tail")
		pos := strings.Index(d.Buffer.String(), "obj.a") + len("obj.a")
		a.view().Set(pos, false)

		attachSyncedFakeLSP(t, a, "go", map[string]any{
			"textDocumentSync": 2,
			"completionProvider": map[string]any{
				"triggerCharacters": []string{"."},
				"resolveProvider":   true,
			},
		}, func(method string, params json.RawMessage, docText string) (any, error) {
			switch method {
			case "textDocument/completion":
				return map[string]any{
					"isIncomplete": false,
					"itemDefaults": map[string]any{
						"editRange": map[string]any{
							"start": map[string]int{"line": 2, "character": 4},
							"end":   map[string]int{"line": 2, "character": 5},
						},
						"data": map[string]any{"id": "alpha-1"},
					},
					"items": []map[string]any{{
						"label": "alpha",
						"kind":  2,
					}},
				}, nil
			case "completionItem/resolve":
				// Server computes same-line trailing range against its synced
				// post-didChange document (where obj.alpha has replaced obj.al),
				// without repeating inherited itemDefaults.editRange.
				lines := strings.Split(docText, "\n")
				col := strings.Index(lines[2], "// tail")
				return map[string]any{
					"label":  "alpha",
					"detail": "func()",
					"additionalTextEdits": []map[string]any{
						{
							"range":   map[string]any{"start": map[string]int{"line": 1, "character": 0}, "end": map[string]int{"line": 1, "character": 0}},
							"newText": "import \"alpha\"\n",
						},
						{
							"range":   map[string]any{"start": map[string]int{"line": 2, "character": col}, "end": map[string]int{"line": 2, "character": col + len("// tail")}},
							"newText": "// ok",
						},
					},
				}, nil
			}
			return nil, nil
		})

		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool {
			return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "alpha"
		})

		// User types 'l' while popup is open -> "obj.al // tail".
		// MainEdit maps from [4,5) -> [4,6).
		a.key(tcell.NewEventKey(tcell.KeyRune, "l", tcell.ModNone))
		if a.completion == nil {
			t.Fatal("expected completion popup to stay open after typing 'l'")
		}

		// Accept immediately: primary edit commits synchronously, then deferred
		// completionItem/resolve maps and applies additionalTextEdits.
		a.acceptCompletion()
		if !strings.Contains(d.Buffer.String(), "obj.alpha") {
			t.Fatalf("expected synchronous primary edit 'obj.alpha', got %q", d.Buffer.String())
		}
		drainCompletionUpdate(t, a, func() bool {
			return strings.Contains(d.Buffer.String(), `import "alpha"`)
		})
		got := d.Buffer.String()
		want := "package main\nimport \"alpha\"\n\nobj.alpha // ok"
		if got != want {
			t.Fatalf("after accept-resolve:\n got: %q\nwant: %q", got, want)
		}
	})

	t.Run("display_resolve_preserves_mapped_main_edit", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.go")
		insertSource(a, "obj.a")
		a.view().Set(5, false)

		attachFakeLSP(t, a, map[string]any{
			"completionProvider": map[string]any{
				"triggerCharacters": []string{"."},
				"resolveProvider":   true,
			},
		}, func(method string, _ json.RawMessage) (any, error) {
			switch method {
			case "textDocument/completion":
				return map[string]any{
					"isIncomplete": false,
					"itemDefaults": map[string]any{
						"editRange": map[string]any{
							"start": map[string]int{"line": 0, "character": 4},
							"end":   map[string]int{"line": 0, "character": 5},
						},
						"data": map[string]any{"id": "alpha-2"},
					},
					"items": []map[string]any{{
						"label": "alpha",
						"kind":  2,
					}},
				}, nil
			case "completionItem/resolve":
				return map[string]any{
					"label":  "alpha",
					"detail": "func() error",
				}, nil
			}
			return nil, nil
		})

		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool {
			return a.completion != nil && len(a.completion.Items) == 1
		})

		// Type 'l' -> "obj.al", then trigger display resolve.
		a.key(tcell.NewEventKey(tcell.KeyRune, "l", tcell.ModNone))
		if a.completion == nil {
			t.Fatal("expected popup open after typing 'l'")
		}
		a.completion.ResolveDue = time.Now().Add(-time.Millisecond)
		a.runScheduledCompletionResolve(time.Now())
		drainCompletionUpdate(t, a, func() bool {
			return a.completion != nil && len(a.completion.VisibleCandidates) == 1 && a.completion.VisibleCandidates[0].ItemResolved
		})

		// Accept already-resolved item -> must replace full "al", NOT produce "obj.alphal".
		a.acceptCompletion()
		if got := d.Buffer.String(); got != "obj.alpha" {
			t.Fatalf("after display-resolve + accept = %q, want %q", got, "obj.alpha")
		}
	})
}

func TestAcceptCompletionResolvesDeferredAdditionalEditsWithoutData(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "package main\n\nBuf")
	a.view().Set(d.Buffer.Len(), false)

	var resolveCalls atomic.Int32
	attachFakeLSP(t, a, map[string]any{
		"completionProvider": map[string]any{
			"resolveProvider": true,
		},
	}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "textDocument/completion":
			// Item has detail, omits data completely, and defers import to resolve.
			return map[string]any{
				"isIncomplete": false,
				"items": []map[string]any{{
					"label":  "Buffer",
					"kind":   22,
					"detail": "bytes.Buffer",
				}},
			}, nil
		case "completionItem/resolve":
			resolveCalls.Add(1)
			return map[string]any{
				"label":  "Buffer",
				"detail": "bytes.Buffer",
				"additionalTextEdits": []map[string]any{{
					"range":   map[string]any{"start": map[string]int{"line": 1, "character": 0}, "end": map[string]int{"line": 1, "character": 0}},
					"newText": "import \"bytes\"\n",
				}},
			}, nil
		}
		return nil, nil
	})

	a.requestCompletion(true)
	drainCompletionUpdate(t, a, func() bool {
		return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "Buffer"
	})

	// Immediately accept without waiting for display resolve.
	a.acceptCompletion()
	drainCompletionUpdate(t, a, func() bool {
		return strings.Contains(d.Buffer.String(), `import "bytes"`)
	})
	if resolveCalls.Load() == 0 {
		t.Fatal("expected completionItem/resolve to be called for item without data")
	}
	want := "package main\nimport \"bytes\"\n\nBuffer"
	if got := d.Buffer.String(); got != want {
		t.Fatalf("buffer after accept without data = %q, want %q", got, want)
	}
}

func TestLocalCompletionSkipsUnknownLexStateOverPrefixLimit(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	// Java has no bundled Tree-sitter grammar.
	d.Path = filepath.Join(a.root, "LargeService.java")

	// Build a >4 MiB file whose block comment starts well before winStart (> 4 MiB)
	// and contains ReviewLeakIdentifier inside the active ±128 KiB window.
	var sb strings.Builder
	sb.Grow(completionLexStateMaxPrefix + 512*1024)
	sb.WriteString("public class LargeService {\n/*\n")
	padLine := strings.Repeat("x", 100) + "\n"
	for sb.Len() < completionLexStateMaxPrefix+256*1024 {
		sb.WriteString(padLine)
	}
	sb.WriteString("ReviewLeakIdentifier must never leak from >4MiB block comment\n")
	sb.WriteString("*/\nvoid run() {\n    Revi\n}\n}\n")
	src := sb.String()
	d.Buffer = text.New(src)
	pos := strings.Index(src, "    Revi\n") + len("    Revi")
	a.view().Set(pos, false)

	a.requestCompletion(true)
	if a.completion != nil {
		for _, it := range a.completion.Items {
			if it.Label == "ReviewLeakIdentifier" {
				t.Fatalf("block comment identifier leaked when winStart > completionLexStateMaxPrefix: %+v", a.completion.Items)
			}
		}
	}
}

func TestHoverOnlyLSPPreservesPendingLocalCompletionAndDynamicRegistrationSwitches(t *testing.T) {
	a, _ := testApp(t)
	siblingSrc := "package demo\ntype AppState struct { WorkspaceRoot string }\nfunc (st *AppState) ReloadConfig() error { return nil }\n"
	if err := os.WriteFile(filepath.Join(a.root, "state.go"), []byte(siblingSrc), 0644); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "handler.go")
	src := "package demo\nfunc handle(st *AppState) {\n\tst.Reload\n}\n"
	d.Buffer = text.New(src)
	pos := strings.Index(src, "st.Reload") + len("st.Reload")
	a.view().Set(pos, false)

	// Start a hover-only LSP client (no completionProvider) with a handle to trigger dynamic registration later.
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			return map[string]any{"capabilities": map[string]any{"hoverProvider": true}}, nil
		case "textDocument/completion":
			return lsp.CompletionList{Items: []lsp.Completion{{Label: "ReloadFromLSP", Kind: 2}}}, nil
		default:
			return nil, nil
		}
	}))
	defer func() {
		_ = srvConn.Close()
		_ = serverConn.Close()
	}()
	hoverClient, err := lsp.StartStream(ctx, a.root, config.Server{Command: "hover-only"}, clientConn, nil, nil, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	defer hoverClient.Close()

	// Cold-cache request triggers async dir indexing and records pendingLocalComp.
	a.requestCompletion(true)
	if a.pendingLocalComp == nil {
		t.Fatal("expected pendingLocalComp to be recorded on cold cache")
	}

	// Attach hover-only LSP before dir indexing completes -> must NOT clear pendingLocalComp.
	a.ensureLSPStateMaps()
	a.clients["go"] = hoverClient
	hoverClient.SetCapabilityChangeHandler(func() {
		a.postQuiet(func() {
			for _, doc := range a.docsBoundToLSPClient(hoverClient) {
				a.syncCompletionForLSPClient(doc, hoverClient)
			}
		})
	})
	a.startLanguage(d)
	if a.pendingLocalComp == nil {
		t.Fatal("hover-only LSP must NOT clear pendingLocalComp")
	}

	// Once sibling dir indexing finishes, ReloadConfig must pop up via local completion.
	drainCompletionUpdate(t, a, func() bool {
		return a.completion != nil && !a.completion.FromLSP && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "ReloadConfig"
	})

	// Now dynamically register textDocument/completion on the same server -> must switch cleanly to LSP.
	var regOut any
	if err := srvConn.Call(ctx, "client/registerCapability", map[string]any{
		"registrations": []map[string]any{{
			"id":     "dyn-go-comp",
			"method": "textDocument/completion",
			"registerOptions": map[string]any{
				"documentSelector": []map[string]any{{"language": "go"}},
			},
		}},
	}, &regOut); err != nil {
		t.Fatalf("registerCapability failed: %v", err)
	}
	drainCompletionUpdate(t, a, func() bool {
		return a.completion == nil && !a.completionDue.IsZero()
	})
	a.runScheduledCompletion()
	drainCompletionUpdate(t, a, func() bool {
		return a.completion != nil && a.completion.FromLSP && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "ReloadFromLSP"
	})
}

func TestBackspaceToDotRefetchesWithoutDeclaredTriggerCharacters(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "obj.a")
	a.view().Set(5, false)

	var calls atomic.Int32
	// Server returns empty completionProvider: {} (no triggerCharacters declared).
	attachFakeLSP(t, a, map[string]any{
		"completionProvider": map[string]any{},
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "textDocument/completion" {
			n := calls.Add(1)
			if n == 1 {
				return lsp.CompletionList{
					IsIncomplete: false,
					Items:        []lsp.Completion{{Label: "alpha", Kind: 2}},
				}, nil
			}
			return lsp.CompletionList{
				IsIncomplete: false,
				Items: []lsp.Completion{
					{Label: "alpha", Kind: 2},
					{Label: "beta", Kind: 5},
				},
			}, nil
		}
		return nil, nil
	})

	a.requestCompletion(true)
	drainCompletionUpdate(t, a, func() bool {
		return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "alpha"
	})

	// Backspace 'a' -> cursor sits right after '.' ("obj.").
	a.key(tcell.NewEventKey(tcell.KeyBackspace2, "", tcell.ModNone))
	if a.completionDue.IsZero() {
		t.Fatal("expected backspace to '.' to schedule LSP refetch")
	}
	a.runScheduledCompletion()
	drainCompletionUpdate(t, a, func() bool {
		if a.completion == nil || len(a.completion.Items) < 2 {
			return false
		}
		foundBeta := false
		for _, it := range a.completion.Items {
			if it.Label == "beta" {
				foundBeta = true
			}
		}
		return foundBeta
	})
	if calls.Load() < 2 {
		t.Fatalf("expected second LSP completion request after backspace to '.', got %d calls", calls.Load())
	}
}

func TestLocalCompletionOpenSameBasenameOtherDirDoesNotShadowSiblingDirCache(t *testing.T) {
	a, _ := testApp(t)
	authDir := filepath.Join(a.root, "pkg", "auth")
	billingDir := filepath.Join(a.root, "pkg", "billing")
	if err := os.MkdirAll(authDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(billingDir, 0755); err != nil {
		t.Fatal(err)
	}
	// Unopened sibling pkg/auth/service.go defines VerifyToken.
	authSvc := "package auth\ntype AuthService struct{}\nfunc (s *AuthService) VerifyToken() bool { return true }\n"
	if err := os.WriteFile(filepath.Join(authDir, "service.go"), []byte(authSvc), 0644); err != nil {
		t.Fatal(err)
	}

	d := a.view().Doc
	d.Path = filepath.Join(authDir, "handler.go")
	src := "package auth\nfunc handle(s *AuthService) {\n\ts.Ver\n}\n"
	d.Buffer = text.New(src)
	pos := strings.Index(src, "s.Ver") + len("s.Ver")
	a.view().Set(pos, false)

	// Another open file in a DIFFERENT directory shares the basename "service.go".
	billingSvc := "package billing\ntype BillingService struct{}\nfunc (b *BillingService) ChargeCard() error { return nil }\n"
	a.docs = append(a.docs, &editor.Document{
		Path:   filepath.Join(billingDir, "service.go"),
		Buffer: text.New(billingSvc),
	})

	a.requestCompletion(true)
	drainCompletionUpdate(t, a, func() bool {
		if a.completion == nil {
			return false
		}
		for _, it := range a.completion.Items {
			if it.Label == "VerifyToken" {
				return true
			}
		}
		return false
	})
}

func TestCompletionBoundaryAcronymsAndDeprecatedVisuals(t *testing.T) {
	cands := []completionCandidate{
		{Item: lsp.Completion{Label: "HTTPServer", Kind: 22}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "JSONParser", Kind: 22}, Source: completionSrcLSP},
		{Item: lsp.Completion{Label: "utf8Decode", Kind: 3}, Source: completionSrcLSP},
	}
	check := func(prefix, want string) {
		t.Helper()
		lp := strings.ToLower(prefix)
		for i := range cands {
			c := &cands[i]
			if c.Item.Label == want {
				if _, _, _, ok := matchCompletionCandidate(c, prefix, lp, nil); !ok {
					t.Fatalf("expected prefix %q to match acronym/digit boundary in %q", prefix, want)
				}
				return
			}
		}
		t.Fatalf("candidate %q not found", want)
	}
	check("Se", "HTTPServer")
	check("Pa", "JSONParser")
	check("De", "utf8Decode")

	// Deprecated items render with strikethrough.
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "obj.")
	a.view().Set(4, false)
	a.completion = &completionState{
		Doc:         d,
		Version:     d.Buffer.Version,
		Head:        4,
		Anchor:      4,
		HasAnchor:   true,
		FetchHead:   4,
		FromLSP:     true,
		SourceLabel: "LSP",
		Items: []lsp.Completion{
			{Label: "ActiveMethod", Kind: 2},
			{Label: "OldMethod", Kind: 2, Tags: []int{1}},
		},
	}
	a.draw()
	r := a.completion.Rect
	// Row r.Y+2 is the second item ("OldMethod"); label starts at innerX+3 = r.X+4.
	_, st, _ := a.screen.Get(r.X+4, r.Y+2)
	if !st.HasStrikeThrough() {
		t.Fatalf("expected deprecated completion item to render with StrikeThrough style, got %+v", st)
	}
}

func TestDirSymbolCacheLRUSkipsLoadingAndDoesNotCacheReadError(t *testing.T) {
	a, _ := testApp(t)
	cache := a.ensureDirSymbolCache()
	now := time.Now()

	// Seed 7 completed entries with distinct lastUsed timestamps plus 1 active loading entry
	// whose fetchedAt is zero (previously this zero fetchedAt caused it to be evicted first).
	oldestKey := dirSymbolCacheKey{dir: filepath.Join(a.root, "d0"), langFamily: "go"}
	loadingKey := dirSymbolCacheKey{dir: filepath.Join(a.root, "d-loading"), langFamily: "go"}
	for i := 0; i < dirSymbolCacheMaxDirs-1; i++ {
		k := dirSymbolCacheKey{dir: filepath.Join(a.root, "d"+string(rune('0'+i))), langFamily: "go"}
		cache.entries[k] = &dirSymbolCacheEntry{
			fetchedAt: now.Add(-time.Duration(10-i) * time.Second),
			lastUsed:  now.Add(-time.Duration(10-i) * time.Second),
		}
	}
	cache.entries[loadingKey] = &dirSymbolCacheEntry{
		loading:  true,
		lastUsed: now,
		gen:      1,
	}

	// Trigger warming an additional (non-existent) directory:
	// 1. Eviction must evict oldestKey (oldest lastUsed) and KEEP loadingKey intact.
	// 2. ReadDir error for missingDir must NOT cache an empty entry for the full TTL.
	missingDir := filepath.Join(a.root, "does-not-exist")
	a.warmDirSymbols(missingDir, "go")

	if _, ok := cache.entries[oldestKey]; ok {
		t.Fatal("expected oldest non-loading LRU entry to be evicted")
	}
	if ent, ok := cache.entries[loadingKey]; !ok || !ent.loading || ent.gen != 1 {
		t.Fatalf("expected active loading entry to NOT be evicted, got ok=%v ent=%+v", ok, ent)
	}

	missingKey := dirSymbolCacheKey{dir: missingDir, langFamily: "go"}
	drainCompletionUpdate(t, a, func() bool {
		ent, ok := cache.entries[missingKey]
		return !ok || !ent.loading
	})
	if _, ok := cache.entries[missingKey]; ok {
		t.Fatal("expected failed ReadDir entry to be removed instead of cached empty for TTL")
	}
}

func TestLocalCompletionSharesPackageLevelVarsButExcludesFunctionLocals(t *testing.T) {
	registrySrc := `package demo

var GlobalRegistry = map[string]bool{}

func initRegistry(paramToken int) {
	localSecretVar := paramToken
	_ = localSecretVar
}
`
	for _, registryOpen := range []bool{true, false} {
		name := "sibling_unopened"
		if registryOpen {
			name = "sibling_open"
		}
		t.Run(name, func(t *testing.T) {
			a, _ := testApp(t)
			regPath := filepath.Join(a.root, "registry.go")
			if err := os.WriteFile(regPath, []byte(registrySrc), 0644); err != nil {
				t.Fatal(err)
			}
			if registryOpen {
				a.docs = append(a.docs, &editor.Document{
					Path:   regPath,
					Buffer: text.New(registrySrc),
				})
			}

			d := a.view().Doc
			d.Path = filepath.Join(a.root, "main.go")
			mainSrc := "package demo\nfunc run() {\n\tGlobalReg\n\tlocalSec\n}\n"
			d.Buffer = text.New(mainSrc)

			// Package-level var GlobalRegistry must be suggested across files.
			globalPos := strings.Index(mainSrc, "\tGlobalReg\n") + len("\tGlobalReg")
			a.view().Set(globalPos, false)
			a.requestCompletion(true)
			drainCompletionUpdate(t, a, func() bool {
				if a.completion == nil {
					return false
				}
				for _, it := range a.completion.Items {
					if it.Label == "GlobalRegistry" {
						return true
					}
				}
				return false
			})

			// Function-local variable localSecretVar must NOT leak across files.
			a.dismissCompletion()
			localPos := strings.Index(mainSrc, "\tlocalSec\n") + len("\tlocalSec")
			a.view().Set(localPos, false)
			a.requestCompletion(true)
			if a.completion != nil {
				for _, it := range a.completion.Items {
					if it.Label == "localSecretVar" {
						t.Fatalf("function-local variable leaked across files: %+v", a.completion.Items)
					}
				}
			}
		})
	}
}

func TestLocalCompletionPreservesUnicodeIdentifiersWithoutSplitting(t *testing.T) {
	src := "package demo\n\nvar 客户Limit = 10\n\nfunc run() {\n\t客户L\n\tLim\n}\n"
	for _, withAST := range []bool{false, true} {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "unicode.go")
		d.Buffer = text.New(src)
		if withAST {
			sdoc := syntax.Open(d.Path, []byte(src))
			if sdoc == nil {
				t.Fatal("failed to open Go syntax doc")
			}
			defer sdoc.Close()
			a.syntaxDocs = map[*editor.Document]*docSyntaxState{
				d: {doc: sdoc, docBuffer: d.Buffer, docVersion: d.Buffer.Version, path: d.Path, buffer: d.Buffer, symbols: sdoc.CompletionSymbols()},
			}
		}

		// Prefix "客户L" must suggest the intact identifier "客户Limit".
		uPos := strings.Index(src, "\t客户L\n") + len("\t客户L")
		a.view().Set(uPos, false)
		a.requestCompletion(true)
		foundFull := false
		if a.completion != nil {
			for _, it := range a.completion.Items {
				if it.Label == "客户Limit" {
					foundFull = true
				}
			}
		}
		if !foundFull {
			t.Fatalf("withAST=%v: expected 客户Limit for prefix 客户L, got %+v", withAST, a.completion)
		}

		// Prefix "Lim" must NOT suggest an undeclared split identifier "Limit".
		a.dismissCompletion()
		lPos := strings.Index(src, "\tLim\n") + len("\tLim")
		a.view().Set(lPos, false)
		a.requestCompletion(true)
		if a.completion != nil {
			for _, it := range a.completion.Items {
				if it.Label == "Limit" {
					t.Fatalf("withAST=%v: undeclared split identifier 'Limit' polluted completions: %+v", withAST, a.completion.Items)
				}
			}
		}
	}
}

func TestAcceptCompletionTabFollowedByImmediateKeystrokePreservesCompletionAndDeferredImport(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "package main\n\nBuff")
	a.view().Set(d.Buffer.Len(), false)

	resolveHit := make(chan struct{}, 1)
	resolveGate := make(chan struct{})
	attachFakeLSP(t, a, map[string]any{
		"completionProvider": map[string]any{
			"resolveProvider": true,
		},
	}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "textDocument/completion":
			// Item has detail, omits data, and delays import to completionItem/resolve.
			return map[string]any{
				"isIncomplete": false,
				"items": []map[string]any{{
					"label":  "Buffer",
					"kind":   22,
					"detail": "bytes.Buffer",
				}},
			}, nil
		case "completionItem/resolve":
			select {
			case resolveHit <- struct{}{}:
			default:
			}
			<-resolveGate
			return map[string]any{
				"label":  "Buffer",
				"detail": "bytes.Buffer",
				"additionalTextEdits": []map[string]any{{
					"range":   map[string]any{"start": map[string]int{"line": 1, "character": 0}, "end": map[string]int{"line": 1, "character": 0}},
					"newText": "import \"bytes\"\n",
				}},
			}, nil
		}
		return nil, nil
	})

	a.requestCompletion(true)
	drainCompletionUpdate(t, a, func() bool {
		return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "Buffer"
	})

	// Press Tab to accept "Buffer", then immediately type "X" BEFORE resolve returns.
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	select {
	case <-resolveHit:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for deferred completionItem/resolve")
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "X", tcell.ModNone))

	// Primary completion + keystroke must already be present in order ("BufferX", never "BuffX").
	if got := d.Buffer.String(); got != "package main\n\nBufferX" {
		t.Fatalf("buffer right after Tab -> X = %q, want %q", got, "package main\n\nBufferX")
	}

	// Release delayed resolve -> deferred import must still apply cleanly without disturbing "BufferX".
	close(resolveGate)
	drainCompletionUpdate(t, a, func() bool {
		return strings.Contains(d.Buffer.String(), `import "bytes"`)
	})
	want := "package main\nimport \"bytes\"\n\nBufferX"
	if got := d.Buffer.String(); got != want {
		t.Fatalf("buffer after delayed resolve = %q, want %q", got, want)
	}
	if a.view().Head() != len(want) {
		t.Fatalf("cursor after delayed import = %d, want %d (at end of BufferX)", a.view().Head(), len(want))
	}
}

func TestUnregisterCompletionCapabilityInvalidatesInFlightRequest(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "obj.a")
	a.view().Set(5, false)

	compHit := make(chan struct{}, 1)
	compGate := make(chan struct{})
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srvConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.AsyncHandler(jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			return map[string]any{"capabilities": map[string]any{}}, nil
		case "textDocument/completion":
			select {
			case compHit <- struct{}{}:
			default:
			}
			<-compGate
			return lsp.CompletionList{
				Items: []lsp.Completion{{Label: "StaleAfterUnregister", Kind: 2}},
			}, nil
		default:
			return nil, nil
		}
	})))
	defer func() {
		_ = srvConn.Close()
		_ = serverConn.Close()
	}()

	client, err := lsp.StartStream(ctx, a.root, config.Server{Command: "dyn-unreg"}, clientConn, nil, nil, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	defer client.Close()

	a.ensureLSPStateMaps()
	a.clients["go"] = client
	client.SetCapabilityChangeHandler(func() {
		a.postQuiet(func() {
			for _, doc := range a.docsBoundToLSPClient(client) {
				a.syncCompletionForLSPClient(doc, client)
			}
		})
	})
	a.startLanguage(d)

	// 1. Dynamically register textDocument/completion.
	var regOut any
	if err := srvConn.Call(ctx, "client/registerCapability", map[string]any{
		"registrations": []map[string]any{{
			"id":     "dyn-comp",
			"method": "textDocument/completion",
			"registerOptions": map[string]any{
				"documentSelector": []map[string]any{{"language": "go"}},
			},
		}},
	}, &regOut); err != nil {
		t.Fatalf("registerCapability failed: %v", err)
	}
	if !client.SupportsCompletion(d.Path) {
		t.Fatal("expected SupportsCompletion true after dynamic registration")
	}

	// 2. Start an LSP completion request and hold its response on the server.
	a.requestCompletion(true)
	select {
	case <-compHit:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight completion request")
	}

	// 3. Unregister the only completion provider BEFORE the in-flight response returns.
	var unregOut any
	if err := srvConn.Call(ctx, "client/unregisterCapability", map[string]any{
		"unregisterations": []map[string]any{{
			"id":     "dyn-comp",
			"method": "textDocument/completion",
		}},
	}, &unregOut); err != nil {
		t.Fatalf("unregisterCapability failed: %v", err)
	}
	// Drain capability-change callback so syncCompletionForLSPClient runs on UI thread.
	drainCompletionUpdate(t, a, func() bool {
		return a.completionReq == nil
	})
	if client.SupportsCompletion(d.Path) {
		t.Fatal("expected SupportsCompletion false after unregisterCapability")
	}

	// 4. Release the stale response and drain updates -> popup MUST NOT open.
	close(compGate)
	time.Sleep(40 * time.Millisecond)
	for {
		select {
		case fn := <-a.updates:
			fn()
		default:
			goto done
		}
	}
done:
	if a.completion != nil {
		t.Fatalf("stale completion response after unregisterCapability must not open popup, got %+v", a.completion.Items)
	}
}

func TestDeferredCompletionImportShiftsInactiveSplitPaneCursorOnce(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "package main\n\nBuf")

	// Split editor so two panes show the same document, both with cursor at offset 15.
	a.splitEditor()
	panes := a.editorPanes()
	if len(panes) < 2 {
		t.Fatalf("expected 2 split editor panes, got %d", len(panes))
	}
	activeView := a.view()
	var inactiveView *editor.View
	for _, p := range panes {
		if v := p.ViewCache[d]; v != nil && v != activeView {
			inactiveView = v
			break
		}
	}
	if inactiveView == nil {
		t.Fatal("expected inactive split pane to have a view for the same document")
	}
	activeView.Set(15, false)
	inactiveView.Set(15, false)

	imp := "import \"fmt\"\n" // 13 bytes
	if !a.applyDeferredCompletionEdits(d, []text.Edit{{Start: 13, End: 13, Text: imp}}, false) {
		t.Fatal("applyDeferredCompletionEdits failed")
	}
	wantOffset := 15 + len(imp) // 28
	if activeView.Head() != wantOffset {
		t.Fatalf("active split cursor = %d, want %d", activeView.Head(), wantOffset)
	}
	if inactiveView.Head() != wantOffset {
		t.Fatalf("inactive split cursor = %d, want %d (must not be shifted twice)", inactiveView.Head(), wantOffset)
	}
}

func TestDeferredCompletionImportMergesIntoSingleUndoRedoWhenNoSubsequentEdit(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	orig := "package main\n\nBuf"
	d.Buffer = text.New(orig)
	a.view().Set(len(orig), false)

	attachFakeLSP(t, a, map[string]any{
		"completionProvider": map[string]any{
			"resolveProvider": true,
		},
	}, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "textDocument/completion":
			return map[string]any{
				"isIncomplete": false,
				"items": []map[string]any{{
					"label":  "Buffer",
					"kind":   22,
					"detail": "bytes.Buffer",
				}},
			}, nil
		case "completionItem/resolve":
			return map[string]any{
				"label":  "Buffer",
				"detail": "bytes.Buffer",
				"additionalTextEdits": []map[string]any{{
					"range":   map[string]any{"start": map[string]int{"line": 1, "character": 0}, "end": map[string]int{"line": 1, "character": 0}},
					"newText": "import \"bytes\"\n",
				}},
			}, nil
		}
		return nil, nil
	})

	a.requestCompletion(true)
	drainCompletionUpdate(t, a, func() bool {
		return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "Buffer"
	})

	// Accept completion with no subsequent keystrokes; wait for deferred import.
	a.acceptCompletion()
	wantDone := "package main\nimport \"bytes\"\n\nBuffer"
	drainCompletionUpdate(t, a, func() bool {
		return d.Buffer.String() == wantDone
	})

	// Single edit.undo must revert BOTH import and Buffer back to orig.
	a.execute("edit.undo")
	if got := d.Buffer.String(); got != orig {
		t.Fatalf("after single edit.undo = %q, want %q", got, orig)
	}
	if a.view().Head() != len(orig) {
		t.Fatalf("cursor after undo = %d, want %d", a.view().Head(), len(orig))
	}

	// Single edit.redo must restore BOTH Buffer and import.
	a.execute("edit.redo")
	if got := d.Buffer.String(); got != wantDone {
		t.Fatalf("after single edit.redo = %q, want %q", got, wantDone)
	}
	if a.view().Head() != len(wantDone) {
		t.Fatalf("cursor after redo = %d, want %d", a.view().Head(), len(wantDone))
	}
}

func TestDeferredCompletionImportReissuesInvalidatedMemberRequest(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	insertSource(a, "package main\n\nBuf")
	a.view().Set(d.Buffer.Len(), false)

	resolveHit := make(chan struct{}, 1)
	resolveGate := make(chan struct{})
	resolveClosed := false
	closeResolve := func() {
		if !resolveClosed {
			resolveClosed = true
			close(resolveGate)
		}
	}
	defer closeResolve()
	memberReq1Hit := make(chan struct{}, 1)
	memberReq1Gate := make(chan struct{})
	member1Closed := false
	closeMember1 := func() {
		if !member1Closed {
			member1Closed = true
			close(memberReq1Gate)
		}
	}
	defer closeMember1()

	var compCalls atomic.Int32
	var memberReq2Line atomic.Int32
	memberReq2Line.Store(-1)

	attachFakeLSP(t, a, map[string]any{
		"completionProvider": map[string]any{
			"triggerCharacters": []string{"."},
			"resolveProvider":   true,
		},
	}, func(method string, params json.RawMessage) (any, error) {
		switch method {
		case "textDocument/completion":
			var p struct {
				Position lsp.Position `json:"position"`
			}
			_ = json.Unmarshal(params, &p)
			n := compCalls.Add(1)
			switch n {
			case 1:
				return map[string]any{
					"isIncomplete": false,
					"items": []map[string]any{{
						"label":  "Buffer",
						"kind":   22,
						"detail": "bytes.Buffer",
					}},
				}, nil
			case 2:
				// First member completion request (at line 2 before import arrives) blocks.
				select {
				case memberReq1Hit <- struct{}{}:
				default:
				}
				<-memberReq1Gate
				return lsp.CompletionList{
					Items: []lsp.Completion{{Label: "StaleMemberBeforeImport", Kind: 2}},
				}, nil
			default:
				// Re-issued member completion request must carry the shifted line (3).
				memberReq2Line.Store(int32(p.Position.Line))
				return lsp.CompletionList{
					Items: []lsp.Completion{{Label: "WriteString", Kind: 2}},
				}, nil
			}
		case "completionItem/resolve":
			select {
			case resolveHit <- struct{}{}:
			default:
			}
			<-resolveGate
			return map[string]any{
				"label":  "Buffer",
				"detail": "bytes.Buffer",
				"additionalTextEdits": []map[string]any{{
					"range":   map[string]any{"start": map[string]int{"line": 1, "character": 0}, "end": map[string]int{"line": 1, "character": 0}},
					"newText": "import \"bytes\"\n",
				}},
			}, nil
		}
		return nil, nil
	})

	// 1. Trigger and accept "Buffer" (primary commits synchronously; resolve is held).
	a.requestCompletion(true)
	drainCompletionUpdate(t, a, func() bool {
		return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "Buffer"
	})
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	select {
	case <-resolveHit:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for deferred resolve")
	}

	// 2. Immediately type '.' and dispatch the scheduled member completion request.
	a.key(tcell.NewEventKey(tcell.KeyRune, ".", tcell.ModNone))
	if a.completionDue.IsZero() {
		t.Fatal("expected '.' after Buffer to schedule member completion")
	}
	a.runScheduledCompletion()
	select {
	case <-memberReq1Hit:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight member completion request #1")
	}

	// 3. While member request #1 is in flight, let the earlier resolve insert the top import.
	//    Request #1 is invalidated and must automatically be re-issued at the updated line.
	closeResolve()
	drainCompletionUpdate(t, a, func() bool {
		return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "WriteString"
	})
	closeMember1()

	if gotLine := memberReq2Line.Load(); gotLine != 3 {
		t.Fatalf("re-issued member completion request line = %d, want 3 (shifted after top import)", gotLine)
	}
	wantBuf := "package main\nimport \"bytes\"\n\nBuffer."
	if got := d.Buffer.String(); got != wantBuf {
		t.Fatalf("buffer = %q, want %q", got, wantBuf)
	}
}

func TestDeferredCompletionResolveMatchesSyncedServerDocumentForSameLineTrailingEdits(t *testing.T) {
	makeUseMergeEdits := func(docText string) ([]map[string]any, error) {
		idx := strings.Index(docText, "BTreeMap")
		if idx < 0 {
			return nil, fmt.Errorf("server doc missing BTreeMap: %q", docText)
		}
		return []map[string]any{
			{
				"range": map[string]any{
					"start": map[string]int{"line": 0, "character": idx},
					"end":   map[string]int{"line": 0, "character": idx},
				},
				"newText": "{",
			},
			{
				"range": map[string]any{
					"start": map[string]int{"line": 0, "character": idx + len("BTreeMap")},
					"end":   map[string]int{"line": 0, "character": idx + len("BTreeMap")},
				},
				"newText": ", HashMap}",
			},
		}, nil
	}

	t.Run("accept_resolve_after_primary_didChange_same_line_trailing_use_edits", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.rs")
		orig := "fn main() { let _: HashMa; } use std::collections::BTreeMap;"
		d.Buffer = text.New(orig)
		startCol := strings.Index(orig, "HashMa")
		endCol := startCol + len("HashMa")
		a.view().Set(endCol, false)

		var seenResolveDoc atomic.Value
		attachSyncedFakeLSP(t, a, "rust", map[string]any{
			"textDocumentSync": 2,
			"completionProvider": map[string]any{
				"resolveProvider": true,
			},
		}, func(method string, _ json.RawMessage, docText string) (any, error) {
			switch method {
			case "textDocument/completion":
				return map[string]any{
					"isIncomplete": false,
					"items": []map[string]any{{
						"label": "HashMap",
						"kind":  22,
						"textEdit": map[string]any{
							"range": map[string]any{
								"start": map[string]int{"line": 0, "character": startCol},
								"end":   map[string]int{"line": 0, "character": endCol},
							},
							"newText": "HashMap",
						},
						"data": map[string]any{"import": "std::collections::HashMap"},
					}},
				}, nil
			case "completionItem/resolve":
				seenResolveDoc.Store(docText)
				edits, err := makeUseMergeEdits(docText)
				if err != nil {
					return nil, err
				}
				return map[string]any{
					"label":               "HashMap",
					"additionalTextEdits": edits,
				}, nil
			}
			return nil, nil
		})

		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool {
			return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "HashMap"
		})

		a.acceptCompletion()
		want := "fn main() { let _: HashMap; } use std::collections::{BTreeMap, HashMap};"
		drainCompletionUpdate(t, a, func() bool {
			return strings.Contains(d.Buffer.String(), "{BTreeMap, HashMap}")
		})
		wantResolveDoc := "fn main() { let _: HashMap; } use std::collections::BTreeMap;"
		if gotResolveDoc, _ := seenResolveDoc.Load().(string); gotResolveDoc != wantResolveDoc {
			t.Fatalf("server doc at completionItem/resolve = %q, want %q", gotResolveDoc, wantResolveDoc)
		}
		if got := d.Buffer.String(); got != want {
			t.Fatalf("buffer after accept-resolve:\n got: %q\nwant: %q", got, want)
		}

		// No subsequent edits occurred, so single Undo/Redo reverts/restores both.
		a.execute("edit.undo")
		if got := d.Buffer.String(); got != orig {
			t.Fatalf("after single edit.undo = %q, want %q", got, orig)
		}
		a.execute("edit.redo")
		if got := d.Buffer.String(); got != want {
			t.Fatalf("after single edit.redo = %q, want %q", got, want)
		}
	})

	t.Run("accept_resolve_replays_only_transactions_after_resolve_snapshot", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.rs")
		orig := "fn main() { let _: HashMa; } use std::collections::BTreeMap;"
		d.Buffer = text.New(orig)
		startCol := strings.Index(orig, "HashMa")
		endCol := startCol + len("HashMa")
		a.view().Set(endCol, false)

		resolveHit := make(chan struct{}, 1)
		resolveGate := make(chan struct{})
		gateClosed := false
		closeGate := func() {
			if !gateClosed {
				gateClosed = true
				close(resolveGate)
			}
		}
		defer closeGate()

		attachSyncedFakeLSP(t, a, "rust", map[string]any{
			"textDocumentSync": 2,
			"completionProvider": map[string]any{
				"resolveProvider": true,
			},
		}, func(method string, _ json.RawMessage, docText string) (any, error) {
			switch method {
			case "textDocument/completion":
				return map[string]any{
					"isIncomplete": false,
					"items": []map[string]any{{
						"label": "HashMap",
						"kind":  22,
						"textEdit": map[string]any{
							"range": map[string]any{
								"start": map[string]int{"line": 0, "character": startCol},
								"end":   map[string]int{"line": 0, "character": endCol},
							},
							"newText": "HashMap",
						},
					}},
				}, nil
			case "completionItem/resolve":
				select {
				case resolveHit <- struct{}{}:
				default:
				}
				<-resolveGate
				edits, err := makeUseMergeEdits(docText)
				if err != nil {
					return nil, err
				}
				return map[string]any{
					"label":               "HashMap",
					"additionalTextEdits": edits,
				}, nil
			}
			return nil, nil
		})

		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool {
			return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "HashMap"
		})

		// Press Tab: primary edit syncs didChange, then resolve starts on post-primary snapshot.
		a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		select {
		case <-resolveHit:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for completionItem/resolve")
		}

		// User types "<u8, u8>" AFTER Tab while resolve is still in flight.
		for _, r := range "<u8, u8>" {
			a.key(tcell.NewEventKey(tcell.KeyRune, string(r), tcell.ModNone))
		}
		closeGate()

		want := "fn main() { let _: HashMap<u8, u8>; } use std::collections::{BTreeMap, HashMap};"
		drainCompletionUpdate(t, a, func() bool {
			return strings.Contains(d.Buffer.String(), "{BTreeMap, HashMap}")
		})
		if got := d.Buffer.String(); got != want {
			t.Fatalf("buffer after Tab + typing + delayed resolve:\n got: %q\nwant: %q", got, want)
		}
	})

	t.Run("display_resolve_after_typing_parses_against_synced_document", func(t *testing.T) {
		a, _ := testApp(t)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "main.rs")
		orig := "fn main() { let _: HashM; } use std::collections::BTreeMap;"
		d.Buffer = text.New(orig)
		startCol := strings.Index(orig, "HashM")
		endCol := startCol + len("HashM")
		a.view().Set(endCol, false)

		attachSyncedFakeLSP(t, a, "rust", map[string]any{
			"textDocumentSync": 2,
			"completionProvider": map[string]any{
				"resolveProvider": true,
			},
		}, func(method string, _ json.RawMessage, docText string) (any, error) {
			switch method {
			case "textDocument/completion":
				return map[string]any{
					"isIncomplete": false,
					"items": []map[string]any{{
						"label": "HashMap",
						"kind":  22,
						"textEdit": map[string]any{
							"range": map[string]any{
								"start": map[string]int{"line": 0, "character": startCol},
								"end":   map[string]int{"line": 0, "character": endCol},
							},
							"newText": "HashMap",
						},
					}},
				}, nil
			case "completionItem/resolve":
				edits, err := makeUseMergeEdits(docText)
				if err != nil {
					return nil, err
				}
				return map[string]any{
					"label":               "HashMap",
					"detail":              "std::collections::HashMap",
					"additionalTextEdits": edits,
				}, nil
			}
			return nil, nil
		})

		a.requestCompletion(true)
		drainCompletionUpdate(t, a, func() bool {
			return a.completion != nil && len(a.completion.Items) == 1 && a.completion.Items[0].Label == "HashMap"
		})

		// User types 'a' while popup stays open -> sends incremental didChange("HashMa").
		a.key(tcell.NewEventKey(tcell.KeyRune, "a", tcell.ModNone))
		if a.completion == nil {
			t.Fatal("expected completion popup to stay open after typing 'a'")
		}

		// Trigger display resolve: server computes trailing use edits against post-didChange "HashMa".
		a.completion.ResolveDue = time.Now().Add(-time.Millisecond)
		a.runScheduledCompletionResolve(time.Now())
		drainCompletionUpdate(t, a, func() bool {
			return a.completion != nil && len(a.completion.VisibleCandidates) == 1 && a.completion.VisibleCandidates[0].ItemResolved
		})

		// Accept already-resolved item: both primary edit and trailing use edits apply cleanly.
		a.acceptCompletion()
		want := "fn main() { let _: HashMap; } use std::collections::{BTreeMap, HashMap};"
		if got := d.Buffer.String(); got != want {
			t.Fatalf("buffer after typing + display-resolve + accept:\n got: %q\nwant: %q", got, want)
		}
	})
}
