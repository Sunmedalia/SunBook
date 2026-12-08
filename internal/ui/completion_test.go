package ui

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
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
					TextEdit: &struct {
						Range   *lsp.Range `json:"range"`
						Insert  *lsp.Range `json:"insert"`
						Replace *lsp.Range `json:"replace"`
						NewText string     `json:"newText"`
					}{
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
	newTextEdit := func(startChar, endChar int, newText string) *struct {
		Range   *lsp.Range `json:"range"`
		Insert  *lsp.Range `json:"insert"`
		Replace *lsp.Range `json:"replace"`
		NewText string     `json:"newText"`
	} {
		return &struct {
			Range   *lsp.Range `json:"range"`
			Insert  *lsp.Range `json:"insert"`
			Replace *lsp.Range `json:"replace"`
			NewText string     `json:"newText"`
		}{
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
