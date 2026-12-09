package ui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

func lspScreenRowText(a *App, y, x0, x1 int) string {
	var sb strings.Builder
	for x := x0; x < x1; x++ {
		ch, _, _ := a.screen.Get(x, y)
		if ch == "" {
			sb.WriteByte(' ')
		} else {
			sb.WriteString(ch)
		}
	}
	return sb.String()
}

func TestInlineVirtualDiagnosticsRenderTruncateToggleAndTheme(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "inline.go")
	longCode := strings.Repeat("x", 90)
	d.Buffer = text.New("alpha()\nbeta()\n" + longCode + "\n")
	uri := lsp.URI(d.Path)
	a.diagnostics[uri] = lsp.Diagnostics{Diagnostics: []lsp.Diagnostic{
		{
			Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 5}},
			Severity: 2,
			Message:  "unused warning on row 0",
		},
		{
			Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 2}, End: lsp.Position{Line: 0, Character: 5}},
			Severity: 1,
			Message:  "undefined: alpha\nsecond detail line",
		},
		{
			Range:    lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 4}},
			Severity: 2,
			Message:  "deprecated call beta with a very long explanatory diagnostic message that must truncate cleanly inside viewport width",
		},
		{
			Range:    lsp.Range{Start: lsp.Position{Line: 2, Character: 0}, End: lsp.Position{Line: 2, Character: 10}},
			Severity: 1,
			Message:  "should skip on cramped line",
		},
	}}

	// Default enabled: row 0 is cursor line, highest severity (Error) wins and sanitizes to first line.
	if !a.inlineDiagnosticsEnabled() {
		t.Fatal("inline diagnostics should be enabled by default")
	}
	a.draw()
	r := a.rects[0]
	row0 := lspScreenRowText(a, r.Y, r.X, r.X+r.W)
	row1 := lspScreenRowText(a, r.Y+1, r.X, r.X+r.W)
	if !strings.Contains(row0, "undefined: alpha") || strings.Contains(row0, "unused warning") || strings.Contains(row0, "second detail") {
		t.Fatalf("unexpected row 0 inline diagnostic: %q", row0)
	}
	if strings.Contains(row1, "deprecated call") {
		t.Fatalf("non-cursor row 1 should not render inline diagnostic: %q", row1)
	}

	// Move cursor to row 1: warning renders truncated with ellipsis inside viewport.
	a.view().Set(d.Buffer.LineStart(1), false)
	a.draw()
	row0 = lspScreenRowText(a, r.Y, r.X, r.X+r.W)
	row1 = lspScreenRowText(a, r.Y+1, r.X, r.X+r.W)
	if strings.Contains(row0, "undefined: alpha") {
		t.Fatalf("row 0 still showed inline diagnostic after cursor moved: %q", row0)
	}
	if !strings.Contains(row1, "deprecated call") || !strings.Contains(row1, "…") {
		t.Fatalf("row 1 should show truncated warning diagnostic: %q", row1)
	}

	// Move cursor to row 2 (long code line): not enough space, cleanly skipped.
	a.view().Set(d.Buffer.LineStart(2), false)
	a.draw()
	row2 := lspScreenRowText(a, r.Y+2, r.X, r.X+r.W)
	if strings.Contains(row2, "should skip") {
		t.Fatalf("cramped row 2 should skip inline diagnostic: %q", row2)
	}

	// Toggle off via command ID, then back on.
	a.view().Set(0, false)
	a.execute("view.inlineDiagnostics")
	if a.inlineDiagnosticsEnabled() {
		t.Fatal("view.inlineDiagnostics did not toggle off")
	}
	a.draw()
	if got := lspScreenRowText(a, r.Y, r.X, r.X+r.W); strings.Contains(got, "undefined: alpha") {
		t.Fatalf("inline diagnostic still rendered when disabled: %q", got)
	}
	a.execute("view.inlineDiagnostics")
	if !a.inlineDiagnosticsEnabled() {
		t.Fatal("view.inlineDiagnostics did not toggle back on")
	}

	// Word-wrap mode also renders inline diagnostic on cursor line.
	a.cfg.WordWrap = "on"
	a.draw()
	if got := lspScreenRowText(a, r.Y, r.X, r.X+r.W); !strings.Contains(got, "undefined: alpha") {
		t.Fatalf("inline diagnostic missing in word-wrap mode: %q", got)
	}
	a.cfg.WordWrap = "off"

	// Terminal Default theme keeps safe non-RGB backgrounds.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)
}

type mockLSPNavServer struct {
	root string
}

func (s mockLSPNavServer) Handle(ctx context.Context, c *jsonrpc2.Conn, r *jsonrpc2.Request) {
	var result any
	switch r.Method {
	case "initialize":
		result = map[string]any{"capabilities": map[string]any{
			"positionEncoding":        "utf-16",
			"textDocumentSync":        2,
			"hoverProvider":           true,
			"definitionProvider":      true,
			"referencesProvider":      true,
			"documentSymbolProvider":  true,
			"workspaceSymbolProvider": true,
			"signatureHelpProvider": map[string]any{
				"triggerCharacters": []string{"(", ","},
			},
		}}
	case "textDocument/hover":
		var lines []string
		lines = append(lines, "## Printf", "", "```go", "func Printf(format string, a ...any) (int, error)", "```", "", "Formats **values** with `format`.")
		for i := 0; i < 18; i++ {
			lines = append(lines, "- Detail line "+string(rune('A'+i)))
		}
		result = map[string]any{
			"contents": map[string]any{
				"kind":  "markdown",
				"value": strings.Join(lines, "\n"),
			},
		}
	case "textDocument/signatureHelp":
		result = map[string]any{
			"signatures": []any{
				map[string]any{
					"label": "Fprintf(w io.Writer, format string, a ...any) (int, error)",
					"parameters": []any{
						map[string]any{"label": "w io.Writer"},
						map[string]any{"label": "format string"},
						map[string]any{"label": "a ...any"},
					},
				},
				map[string]any{
					"label": "FprintfAlt(msg string)",
					"parameters": []any{
						map[string]any{"label": "msg string"},
					},
				},
			},
			"activeSignature": 0,
			"activeParameter": 1,
		}
	case "workspace/symbol":
		var p struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(*r.Params, &p)
		all := []map[string]any{
			{
				"name":          "Serve",
				"kind":          12,
				"containerName": "http",
				"location": map[string]any{
					"uri":   lsp.URI(filepath.Join(s.root, "a.go")),
					"range": lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 10}},
				},
			},
			{
				"name": "Target",
				"kind": 12,
				"location": map[string]any{
					"uri":   lsp.URI(filepath.Join(s.root, "b.go")),
					"range": lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 11}},
				},
			},
		}
		var out []map[string]any
		for _, entry := range all {
			if p.Query == "" || strings.Contains(strings.ToLower(entry["name"].(string)), strings.ToLower(p.Query)) {
				out = append(out, entry)
			}
		}
		result = out
	case "textDocument/definition":
		result = lsp.Location{
			URI:   lsp.URI(filepath.Join(s.root, "b.go")),
			Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 11}},
		}
	case "textDocument/references":
		result = []lsp.Location{
			{
				URI:   lsp.URI(filepath.Join(s.root, "c.go")),
				Range: lsp.Range{Start: lsp.Position{Line: 2, Character: 1}, End: lsp.Position{Line: 2, Character: 7}},
			},
			{
				URI:   lsp.URI(filepath.Join(s.root, "a.go")),
				Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 5}},
			},
		}
	case "textDocument/documentSymbol":
		result = []lsp.DocumentSymbol{{
			Name:           "Helper",
			Kind:           12,
			Range:          lsp.Range{Start: lsp.Position{Line: 4, Character: 0}, End: lsp.Position{Line: 4, Character: 14}},
			SelectionRange: lsp.Range{Start: lsp.Position{Line: 4, Character: 5}, End: lsp.Position{Line: 4, Character: 11}},
		}}
	case "shutdown":
	case "exit":
		os.Exit(0)
	}
	if !r.Notif {
		_ = c.Reply(ctx, r.ID, result)
	}
}

func TestUILSPNavHelper(t *testing.T) {
	if os.Getenv("SUNBOOK_UI_LSP_NAV_HELPER") != "1" {
		return
	}
	ctx := context.Background()
	c := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(testStdio{os.Stdin, os.Stdout}, jsonrpc2.VSCodeObjectCodec{}), mockLSPNavServer{root: os.Getenv("SUNBOOK_UI_LSP_NAV_ROOT")})
	<-c.DisconnectNotify()
	os.Exit(0)
}

func startMockNavLSP(t *testing.T, a *App) *lsp.Client {
	t.Helper()
	t.Setenv("SUNBOOK_UI_LSP_NAV_HELPER", "1")
	t.Setenv("SUNBOOK_UI_LSP_NAV_ROOT", a.root)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := lsp.Start(a.ctx, a.root, config.Server{Command: exe, Args: []string{"-test.run=TestUILSPNavHelper"}}, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

func TestCursorAnchoredMarkdownHoverFloatAndDismissal(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "hover.go")
	insertSource(a, "package main\n\nfunc main() {\n\tfmt.Printf(\"hi\")\n}\n")
	client := startMockNavLSP(t, a)
	a.bindTestLSP(d, "test", client)

	// Put cursor on Printf (line 3) with a non-empty selection so we can verify Esc keeps selection.
	lineStart := d.Buffer.LineStart(3)
	a.view().Selections = []text.Selection{{Anchor: lineStart + 5, Head: lineStart + 11}}
	a.draw()

	// Alt+H triggers cursor-anchored floating Markdown hover card (NOT a centered modal).
	a.key(tcell.NewEventKey(tcell.KeyRune, "h", tcell.ModAlt))
	waitUpdates(t, a, func() bool { return a.hoverFloat != nil })
	if a.modal != nil {
		t.Fatal("hover should render as floating card, not centered modal")
	}
	a.draw()
	hr := a.hoverFloat.Rect
	if hr.W < 16 || hr.H < 4 {
		t.Fatalf("unexpected hover card rect: %+v", hr)
	}
	_, cy, ok := a.editorCursorScreenPos()
	if !ok {
		t.Fatal("expected visible cursor")
	}
	if cy >= hr.Y && cy < hr.Y+hr.H {
		t.Fatalf("hover card %+v should not cover cursor row %d", hr, cy)
	}
	topBorder := lspScreenRowText(a, hr.Y, hr.X, hr.X+hr.W)
	if !strings.HasPrefix(topBorder, "╭") || !strings.HasSuffix(topBorder, "╮") || !strings.Contains(topBorder, "Hover") {
		t.Fatalf("unexpected hover card top border: %q", topBorder)
	}
	var cardText strings.Builder
	for y := hr.Y + 1; y < hr.Y+hr.H-1; y++ {
		cardText.WriteString(lspScreenRowText(a, y, hr.X+1, hr.X+hr.W-1))
		cardText.WriteByte('\n')
	}
	rendered := cardText.String()
	if !strings.Contains(rendered, "Printf") || !strings.Contains(rendered, "Formats values with format.") {
		t.Fatalf("markdown hover card missing rendered content:\n%s", rendered)
	}
	if strings.Contains(rendered, "**values**") || strings.Contains(rendered, "```go") {
		t.Fatalf("markdown syntax was not rendered:\n%s", rendered)
	}

	// PageDown scrolls the hover card without dismissing it.
	a.key(tcell.NewEventKey(tcell.KeyPgDn, "", 0))
	if a.hoverFloat == nil || a.hoverFloat.Top == 0 {
		t.Fatalf("PageDown did not scroll hover card: %+v", a.hoverFloat)
	}

	// Esc dismisses hover card without clearing editor selection.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.hoverFloat != nil {
		t.Fatal("Esc did not dismiss hover float")
	}
	if a.view().Selections[0].Empty() {
		t.Fatal("Esc dismissing hover should preserve editor selection")
	}

	// Re-open hover, then move cursor: must dismiss hover AND move cursor.
	a.key(tcell.NewEventKey(tcell.KeyRune, "h", tcell.ModAlt))
	waitUpdates(t, a, func() bool { return a.hoverFloat != nil })
	a.draw()
	prevHead := a.view().Head()
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	if a.hoverFloat != nil {
		t.Fatal("cursor movement did not dismiss hover float")
	}
	if a.view().Head() == prevHead {
		t.Fatal("cursor movement key was swallowed instead of moving cursor")
	}
}

func TestSignatureHelpFloatingBarOverloadsAndAutoTrigger(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "sig.go")
	insertSource(a, "package main\n\nfunc main() {\n\tfmt.Fprintf(w, )\n}\n")
	client := startMockNavLSP(t, a)
	a.bindTestLSP(d, "test", client)

	// Put cursor inside fmt.Fprintf(w, |) on line 3.
	a.view().Set(d.Buffer.LineStart(3)+len("\tfmt.Fprintf(w, "), false)
	a.draw()

	// Alt+Shift+H triggers Signature Help floating bar above cursor.
	a.key(tcell.NewEventKey(tcell.KeyRune, "H", tcell.ModAlt|tcell.ModShift))
	waitUpdates(t, a, func() bool { return a.sigFloat != nil })
	a.draw()
	_, cy, ok := a.editorCursorScreenPos()
	if !ok {
		t.Fatal("expected visible cursor")
	}
	sr := a.sigFloat.Rect
	if sr.Y != cy-1 || sr.H != 1 {
		t.Fatalf("signature bar rect = %+v, want Y=%d H=1", sr, cy-1)
	}
	barText := lspScreenRowText(a, sr.Y, sr.X, sr.X+sr.W)
	if !strings.Contains(barText, "1/2") || !strings.Contains(barText, "Fprintf(w io.Writer, format string, a ...any)") {
		t.Fatalf("unexpected signature bar text: %q", barText)
	}
	// Active parameter ("format string") must be bold + underlined.
	paramCol := strings.Index(barText, "format string")
	if paramCol < 0 {
		t.Fatalf("active parameter missing from signature bar: %q", barText)
	}
	_, st, _ := a.screen.Get(sr.X+paramCol, sr.Y)
	if !st.HasBold() || !st.HasUnderline() {
		t.Fatalf("active parameter style not emphasized: bold=%v underline=%v", st.HasBold(), st.HasUnderline())
	}

	// Ctrl+Down switches overload signature 1/2 -> 2/2.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModCtrl))
	a.draw()
	barText2 := lspScreenRowText(a, sr.Y, sr.X, a.sigFloat.Rect.X+a.sigFloat.Rect.W)
	if !strings.Contains(barText2, "2/2") || !strings.Contains(barText2, "FprintfAlt") {
		t.Fatalf("overload switch failed: %q", barText2)
	}

	// Terminal Default theme compatibility while signature bar is visible.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)
	sunbookTheme, _ := config.FindTheme("sunbook")
	a.applyTheme(sunbookTheme.Theme)

	// Esc dismisses signature bar.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.sigFloat != nil {
		t.Fatal("Esc did not dismiss signature bar")
	}

	// Typing trigger char '(' auto-requests signature help, and typing ')' dismisses it.
	a.typeInput("(")
	waitUpdates(t, a, func() bool { return a.sigFloat != nil })
	a.typeInput(")")
	if a.sigFloat != nil {
		t.Fatal("typing ')' did not dismiss signature bar")
	}
}

func TestWorkspaceSymbolsAndJumpListAcrossAllSources(t *testing.T) {
	a, _ := testApp(t)
	fileA := filepath.Join(a.root, "a.go")
	fileB := filepath.Join(a.root, "b.go")
	fileC := filepath.Join(a.root, "c.go")
	writeOpenFixture(t, fileA, "package demo\nfunc Serve() {}\nline3\nline4\n")
	writeOpenFixture(t, fileB, "package demo\nfunc Target() {}\nline3\nline4\n")
	writeOpenFixture(t, fileC, "package demo\nline2\n\tTarget()\nline4\nfunc Helper() {}\n")

	if err := a.open(fileA); err != nil {
		t.Fatal(err)
	}
	docA := a.view().Doc
	client := startMockNavLSP(t, a)
	a.clients["go"] = client
	a.bindTestLSP(docA, "go", client)

	assertPos := func(wantPath string, wantLine, wantCol int) {
		t.Helper()
		v := a.view()
		r, c := v.Doc.Buffer.Position(v.Head())
		if v.Doc.Path != wantPath || r != wantLine || c != wantCol {
			t.Fatalf("at %s:%d:%d, want %s:%d:%d", filepath.Base(v.Doc.Path), r, c, filepath.Base(wantPath), wantLine, wantCol)
		}
	}

	// Start at a.go:0:0.
	assertPos(fileA, 0, 0)

	// 1. Go to Line -> a.go:3:0.
	a.execute("navigate.line")
	a.paste("4:1")
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	assertPos(fileA, 3, 0)

	// 2. Go to Definition -> b.go:1:5.
	a.execute("language.definition")
	waitUpdates(t, a, func() bool { return a.view().Doc.Path == fileB })
	assertPos(fileB, 1, 5)
	a.bindTestLSP(a.view().Doc, "go", client)

	// 3. Find References -> picker -> first result c.go:2:1.
	a.execute("language.references")
	waitUpdates(t, a, func() bool { return a.modal != nil && a.modal.Title == "Locations" })
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	assertPos(fileC, 2, 1)
	a.bindTestLSP(a.view().Doc, "go", client)

	// 4. Document Symbols -> c.go:4:5.
	a.execute("language.symbols")
	waitUpdates(t, a, func() bool { return a.modal != nil && a.modal.Title == "Go to Symbol" })
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	assertPos(fileC, 4, 5)

	// 5. Workspace Symbols (Ctrl+T) with live query filtering -> a.go:1:5.
	a.key(tcell.NewEventKey(tcell.KeyCtrlT, "", tcell.ModCtrl))
	waitUpdates(t, a, func() bool {
		return a.modal != nil && a.modal.Title == "Go to Symbol in Workspace" && len(a.modal.Visible) == 2
	})
	a.paste("Serve")
	waitUpdates(t, a, func() bool {
		return a.modal != nil && len(a.modal.Visible) == 1 && a.modal.Visible[0].Label == "http.Serve"
	})
	if len(a.modal.Visible[0].Matches) == 0 {
		t.Fatalf("expected fuzzy match highlights on workspace symbol: %+v", a.modal.Visible[0])
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	assertPos(fileA, 1, 5)

	// 6. Quick Open -> b.go:3:0 (line 4 col 1).
	a.quickOpen()
	a.paste("b.go:4:1")
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	assertPos(fileB, 3, 0)

	// Walk all the way BACK with Alt+Left through every single jump!
	altLeft := tcell.NewEventKey(tcell.KeyLeft, "", tcell.ModAlt)
	altRight := tcell.NewEventKey(tcell.KeyRight, "", tcell.ModAlt)

	a.key(altLeft)
	assertPos(fileA, 1, 5)
	a.key(altLeft)
	assertPos(fileC, 4, 5)
	a.key(altLeft)
	assertPos(fileC, 2, 1)
	a.key(altLeft)
	assertPos(fileB, 1, 5)
	a.key(altLeft)
	assertPos(fileA, 3, 0)
	a.key(altLeft)
	assertPos(fileA, 0, 0)

	// Extra Alt+Left at oldest entry notifies cleanly without crashing.
	a.key(altLeft)
	assertPos(fileA, 0, 0)

	// Walk FORWARD with Alt+Right!
	a.key(altRight)
	assertPos(fileA, 3, 0)
	a.key(altRight)
	assertPos(fileB, 1, 5)
	a.key(altRight)
	assertPos(fileC, 2, 1)

	// Branching from the middle truncates forward history.
	a.execute("navigate.line")
	a.paste("1:1")
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	assertPos(fileC, 0, 0)
	a.key(altRight)
	assertPos(fileC, 0, 0) // forward history was truncated
	a.key(altLeft)
	assertPos(fileC, 2, 1)
	a.key(altRight)
	assertPos(fileC, 0, 0)

	// Closing a file and jumping back to it reopens it cleanly.
	a.key(altLeft) // c.go:2:1
	a.key(altLeft) // b.go:1:5
	assertPos(fileB, 1, 5)
	a.closeDocument(a.view().Doc)
	a.key(altRight) // back to c.go:2:1
	a.key(altLeft)  // reopens b.go:1:5
	assertPos(fileB, 1, 5)
}

func TestTreeSitterSemanticSelectionExpandAndShrink(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "select.go")
	src := "package main\n\nfunc calc(alpha, beta int) int {\n\treturn add(alpha, beta)\n}\n"
	insertSource(a, src)

	// Place cursor inside "alpha" in "return add(alpha, beta)".
	idx := strings.Index(src, "add(alpha") + len("add(") + 2
	a.view().Set(idx, false)

	expandKey := tcell.NewEventKey(tcell.KeyRight, "", tcell.ModAlt|tcell.ModShift)
	shrinkKey := tcell.NewEventKey(tcell.KeyLeft, "", tcell.ModAlt|tcell.ModShift)

	selected := func() string {
		lo, hi := a.view().Selections[0].Range()
		return d.Buffer.Slice(lo, hi)
	}

	var chain []string
	for i := 0; i < 12; i++ {
		before := selected()
		a.key(expandKey)
		after := selected()
		if after == before {
			break
		}
		if len(after) <= len(before) {
			t.Fatalf("expansion did not strictly grow: %q -> %q", before, after)
		}
		chain = append(chain, after)
	}
	if len(chain) < 5 {
		t.Fatalf("expected multi-level AST expansion chain, got %q", chain)
	}
	if chain[0] != "alpha" {
		t.Fatalf("first AST expansion = %q, want %q (full chain: %q)", chain[0], "alpha", chain)
	}
	hasCall, hasReturn, hasFunc := false, false, false
	for _, s := range chain {
		if s == "add(alpha, beta)" {
			hasCall = true
		}
		if s == "return add(alpha, beta)" {
			hasReturn = true
		}
		if strings.HasPrefix(s, "func calc(") && strings.HasSuffix(s, "}") {
			hasFunc = true
		}
	}
	if !hasCall || !hasReturn || !hasFunc {
		t.Fatalf("AST chain missing expected syntactic levels (call=%v return=%v func=%v): %q", hasCall, hasReturn, hasFunc, chain)
	}

	// Shrink step by step must replay exact reverse chain back to empty cursor.
	for i := len(chain) - 2; i >= 0; i-- {
		a.key(shrinkKey)
		if got := selected(); got != chain[i] {
			t.Fatalf("shrink step %d = %q, want %q", i, got, chain[i])
		}
	}
	a.key(shrinkKey)
	if !a.view().Selections[0].Empty() || a.view().Head() != idx {
		t.Fatalf("final shrink = %+v, want empty cursor at %d", a.view().Selections[0], idx)
	}

	// Fallback test on plain text file (no Tree-sitter grammar): word -> bracket -> outer bracket -> line -> doc.
	plain := filepath.Join(a.root, "plain.txt")
	writeOpenFixture(t, plain, "  hello (world [inner])  \nsecond line\n")
	if err := a.open(plain); err != nil {
		t.Fatal(err)
	}
	pb := a.view().Doc.Buffer
	innerPos := strings.Index(pb.String(), "inner") + 2
	a.view().Set(innerPos, false)

	plainSelected := func() string {
		lo, hi := a.view().Selections[0].Range()
		return pb.Slice(lo, hi)
	}
	var plainChain []string
	for i := 0; i < 12; i++ {
		before := plainSelected()
		a.key(expandKey)
		after := plainSelected()
		if after == before {
			break
		}
		plainChain = append(plainChain, after)
	}
	wantSub := []string{"inner", "[inner]", "world [inner]", "(world [inner])", "hello (world [inner])"}
	for _, want := range wantSub {
		found := false
		for _, got := range plainChain {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("fallback expansion chain missing %q; got %q", want, plainChain)
		}
	}
	if plainChain[len(plainChain)-1] != pb.String() {
		t.Fatalf("fallback expansion did not reach full document: %q", plainChain[len(plainChain)-1])
	}
	// Shrink back to original cursor in plain text fallback.
	for range plainChain {
		a.key(shrinkKey)
	}
	if !a.view().Selections[0].Empty() || a.view().Head() != innerPos {
		t.Fatalf("plain text shrink did not restore original cursor: %+v want %d", a.view().Selections[0], innerPos)
	}
}

func TestHardConstraintsToolbarCommandsAndSettingsPreserved(t *testing.T) {
	a, _ := testApp(t)

	// 1. file.new must remain first in a.commands.
	if len(a.commands) == 0 || a.commands[0].ID != "file.new" {
		t.Fatalf("first command = %+v, want file.new", a.commands[0])
	}

	// 2. Top toolbar button order must remain unchanged.
	a.draw()
	var topButtons []string
	for _, b := range a.buttons {
		if b.Y == 0 {
			topButtons = append(topButtons, b.Command)
		}
	}
	wantPrefix := []string{"app.commands", "app.help", "file.open", "file.save", "edit.undo", "edit.redo", "view.split", "view.showTerminal"}
	if len(topButtons) != len(wantPrefix) {
		t.Fatalf("top toolbar buttons = %v, want %v", topButtons, wantPrefix)
	}
	for i := range wantPrefix {
		if topButtons[i] != wantPrefix[i] {
			t.Fatalf("toolbar button %d = %q, want %q (all: %v)", i, topButtons[i], wantPrefix[i], topButtons)
		}
	}

	// 3. Settings indices 0..5 must remain intact.
	a.settings()
	wantSettings := []string{"Theme…", "File Icons…", "Button & Sidebar Icons…", "Plugin Settings…", "Plugins…", "Word Wrap…"}
	if !a.settingsTabActive() || len(a.settingsTab.AllEntries) < len(wantSettings) {
		t.Fatalf("unexpected Settings entries: %+v", a.settingsTab)
	}
	for i, want := range wantSettings {
		if a.settingsTab.AllEntries[i].Label != want {
			t.Fatalf("Settings[%d] = %q, want %q", i, a.settingsTab.AllEntries[i].Label, want)
		}
	}
}
