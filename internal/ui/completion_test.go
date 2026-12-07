package ui

import (
	"context"
	"encoding/json"
	"net"
	"os"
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
	a.opened[a.view().Doc] = c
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
		for _, cand := range items {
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
