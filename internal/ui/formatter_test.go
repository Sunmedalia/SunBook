package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

func TestUIFormatterHelperProcess(t *testing.T) {
	mode := os.Getenv("SUNBOOK_UI_FMT_HELPER")
	if mode == "" {
		return
	}
	in, _ := io.ReadAll(os.Stdin)
	switch mode {
	case "upper":
		_, _ = io.WriteString(os.Stdout, strings.ToUpper(string(in)))
	case "suffix":
		_, _ = io.WriteString(os.Stdout, string(in)+"_END")
	case "fail":
		_, _ = fmt.Fprintln(os.Stderr, "syntax boom")
		os.Exit(1)
	case "spy":
		if marker := os.Getenv("SUNBOOK_UI_FMT_MARKER"); marker != "" {
			_ = os.WriteFile(marker, []byte("ran"), 0o644)
		}
		_, _ = io.WriteString(os.Stdout, strings.ToUpper(string(in)))
	}
	os.Exit(0)
}

func helperFormatterConfig(t *testing.T, mode string, extraEnv map[string]string) config.FormatterConfig {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"SUNBOOK_UI_FMT_HELPER": mode}
	for k, v := range extraEnv {
		env[k] = v
	}
	return config.FormatterConfig{
		Command: exe,
		Args:    []string{"-test.run=^TestUIFormatterHelperProcess$"},
		Env:     env,
	}
}

func TestExternalFormatterFirstAvailableChainConditionAndErrorNoFallback(t *testing.T) {
	a, _ := testApp(t)
	upperCfg := helperFormatterConfig(t, "upper", nil)
	suffixCfg := helperFormatterConfig(t, "suffix", nil)
	failCfg := helperFormatterConfig(t, "fail", nil)

	file := filepath.Join(a.root, "demo.py")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(file); err != nil {
		t.Fatal(err)
	}

	// 1. first_available skips missing formatter #1 and runs formatter #2.
	a.cfg.Formatters["missing_one"] = config.FormatterConfig{Command: "no-such-sunbook-fmt-xyz"}
	a.cfg.Formatters["upper"] = upperCfg
	a.cfg.Formatters["suffix"] = suffixCfg
	a.cfg.Formatters["fail"] = failCfg
	a.cfg.FormatByLang["python"] = config.FormatRule{
		Formatters:  []string{"missing_one", "upper"},
		Mode:        "first_available",
		LSPFallback: "never",
	}

	a.format()
	waitUpdates(t, a, func() bool { return a.view().Doc.Buffer.String() == "HELLO" })

	// 2. chain mode pipes formatter #1 output into formatter #2.
	a.cfg.FormatByLang["python"] = config.FormatRule{
		Formatters:  []string{"upper", "suffix"},
		Mode:        "chain",
		LSPFallback: "never",
	}
	insertSource(a, "abc")
	a.format()
	waitUpdates(t, a, func() bool { return a.view().Doc.Buffer.String() == "ABC_END" })

	// 3. Real failure on formatter #1 must NOT silently fall back to formatter #2.
	a.cfg.FormatByLang["python"] = config.FormatRule{
		Formatters:  []string{"fail", "upper"},
		Mode:        "first_available",
		LSPFallback: "never",
	}
	insertSource(a, "keep")
	a.format()
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "syntax boom") })
	if a.view().Doc.Buffer.String() != "keep" {
		t.Fatalf("failed formatter should not fall back; got %q", a.view().Doc.Buffer.String())
	}

	// 4. ConditionFiles skips formatter when marker file is absent, runs when present.
	gatedCfg := helperFormatterConfig(t, "upper", nil)
	gatedCfg.ConditionFiles = []string{"myfmt.toml"}
	a.cfg.Formatters["gated"] = gatedCfg
	a.cfg.FormatByLang["python"] = config.FormatRule{
		Formatters:  []string{"gated"},
		Mode:        "first_available",
		LSPFallback: "never",
	}
	insertSource(a, "gated")
	a.format()
	waitUpdates(t, a, func() bool { return strings.Contains(a.message, "No matching formatter") })
	if a.view().Doc.Buffer.String() != "gated" {
		t.Fatal("gated formatter should not run without condition file")
	}
	if err := os.WriteFile(filepath.Join(a.root, "myfmt.toml"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	a.format()
	waitUpdates(t, a, func() bool { return a.view().Doc.Buffer.String() == "GATED" })
}

func TestExternalFormatterWorkspaceTrustGateAndLSPFallback(t *testing.T) {
	a, _ := testApp(t)
	scriptDir := t.TempDir()
	marker := filepath.Join(scriptDir, "ran.flag")

	file := filepath.Join(a.root, "app.py")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(file); err != nil {
		t.Fatal(err)
	}
	a.cfg.Formatters["spy"] = helperFormatterConfig(t, "spy", map[string]string{"SUNBOOK_UI_FMT_MARKER": marker})
	a.cfg.FormatByLang["python"] = config.FormatRule{
		Formatters:  []string{"spy"},
		Mode:        "first_available",
		LSPFallback: "never",
	}

	// Untrusted / Read-Only mode MUST refuse formatter execution completely.
	a.setReadOnly(true)
	a.format()
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("external formatter executed in read-only untrusted workspace!")
	}

	// Re-trust workspace and verify missing external formatter falls back to LSP when lspFallback=fallback.
	a.setReadOnly(false)
	a.cfg.Formatters["missing"] = config.FormatterConfig{Command: "missing-sunbook-fmt-xyz"}
	a.cfg.FormatByLang["python"] = config.FormatRule{
		Formatters:  []string{"missing"},
		Mode:        "first_available",
		LSPFallback: "fallback",
	}
	lspCalled := false
	attachFakeLSP(t, a, map[string]any{"documentFormattingProvider": true}, func(method string, _ json.RawMessage) (any, error) {
		if method == "textDocument/formatting" {
			lspCalled = true
			return []lsp.TextEdit{{
				Range:   lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 5}},
				NewText: "LSP_OK",
			}}, nil
		}
		return nil, nil
	})
	a.format()
	waitUpdates(t, a, func() bool { return a.view().Doc.Buffer.String() == "LSP_OK" })
	if !lspCalled {
		t.Fatal("expected LSP fallback to be invoked when external formatter was NotFound")
	}
}

func TestMinimalWholeDocEditUTF8Boundaries(t *testing.T) {
	edit, changed := minimalWholeDocEdit("你好世界\nkeep", "你好Go世界\nkeep")
	if !changed {
		t.Fatal("expected change")
	}
	got := "你好世界\nkeep"[:edit.Start] + edit.Text + "你好世界\nkeep"[edit.End:]
	if got != "你好Go世界\nkeep" {
		t.Fatalf("applied edit produced %q, want %q", got, "你好Go世界\nkeep")
	}
	if edit.Start != len("你好") || edit.End != len("你好") {
		t.Fatalf("expected minimal insertion at rune boundary %d, got [%d,%d]", len("你好"), edit.Start, edit.End)
	}
}

type blockingFormatBackend struct {
	*workspace.LocalBackend
	mu        sync.Mutex
	calls     int
	firstDone chan struct{}
	firstCtx  context.Context
	release1  chan struct{}
}

func (b *blockingFormatBackend) FormatExternal(ctx context.Context, req workspace.FormatRequest) (workspace.FormatResult, error) {
	b.mu.Lock()
	b.calls++
	callNum := b.calls
	if callNum == 1 {
		b.firstCtx = ctx
	}
	b.mu.Unlock()
	if callNum == 1 {
		select {
		case <-ctx.Done():
			close(b.firstDone)
			return workspace.FormatResult{}, ctx.Err()
		case <-b.release1:
			close(b.firstDone)
			return workspace.FormatResult{Output: "FIRST_STALE", Changed: true}, nil
		}
	}
	return workspace.FormatResult{Output: "SECOND_FRESH", Changed: true}, nil
}

func TestExternalFormatterCancelSupersedesInFlightAndGuardsWorkspaceSwitch(t *testing.T) {
	a, _ := testApp(t)
	file := filepath.Join(a.root, "demo.py")
	if err := os.WriteFile(file, []byte("orig"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(file); err != nil {
		t.Fatal(err)
	}
	bf := &blockingFormatBackend{
		LocalBackend: workspace.NewLocalBackend(),
		firstDone:    make(chan struct{}),
		release1:     make(chan struct{}),
	}
	a.ws = bf
	a.cfg.Formatters["mock"] = config.FormatterConfig{Command: "mock-fmt"}
	a.cfg.FormatByLang["python"] = config.FormatRule{
		Formatters:  []string{"mock"},
		Mode:        "first_available",
		LSPFallback: "never",
	}

	// Start format #1 (blocks on bf), then immediately invoke format #2.
	a.format()
	waitUIUntil(t, a, 2*time.Second, func() bool {
		bf.mu.Lock()
		defer bf.mu.Unlock()
		return bf.calls == 1
	})
	a.format()
	select {
	case <-bf.firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("format #2 did not cancel in-flight format #1")
	}
	waitUpdates(t, a, func() bool { return a.view().Doc.Buffer.String() == "SECOND_FRESH" })

	// Now start another blocking format and switch to Read-Only before it returns.
	bf.mu.Lock()
	bf.calls = 0
	bf.firstDone = make(chan struct{})
	bf.release1 = make(chan struct{})
	bf.mu.Unlock()

	a.format()
	waitUIUntil(t, a, 2*time.Second, func() bool {
		bf.mu.Lock()
		defer bf.mu.Unlock()
		return bf.calls == 1
	})
	a.setReadOnly(true)
	select {
	case <-bf.firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("setReadOnly(true) did not cancel in-flight external formatter")
	}
	if got := a.view().Doc.Buffer.String(); got != "SECOND_FRESH" {
		t.Fatalf("cancelled formatter modified buffer: %q", got)
	}
}

func TestExternalFormatterConditionFilesBoundedToWorkspaceRoot(t *testing.T) {
	parent := t.TempDir()
	wsRoot := filepath.Join(parent, "repo")
	outsideDir := filepath.Join(parent, "outside")
	if err := os.MkdirAll(wsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Put marker files ONLY outside the workspace root (parent and sibling outsideDir).
	if err := os.WriteFile(filepath.Join(parent, "marker.toml"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "marker.toml"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := workspace.NewLocalBackend()
	// File inside workspace must NOT climb above wsRoot to parent.
	if formatterConditionMatched(context.Background(), ws, wsRoot, filepath.Join(wsRoot, "sub", "a.py"), []string{"marker.toml"}) {
		t.Fatal("conditionFiles matched marker file above workspace root")
	}
	// File outside workspace must NOT probe outsideDir; must stay bounded to wsRoot.
	if formatterConditionMatched(context.Background(), ws, wsRoot, filepath.Join(outsideDir, "a.py"), []string{"marker.toml"}) {
		t.Fatal("conditionFiles probed marker file in directory outside workspace root")
	}
	// Once marker exists inside wsRoot, both match cleanly.
	if err := os.WriteFile(filepath.Join(wsRoot, "marker.toml"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if !formatterConditionMatched(context.Background(), ws, wsRoot, filepath.Join(wsRoot, "sub", "a.py"), []string{"marker.toml"}) {
		t.Fatal("expected conditionFiles to match marker inside workspace root")
	}
}

func TestMinimalWholeDocEditBoundariesAndEOFAppend(t *testing.T) {
	cases := []struct {
		name      string
		oldText   string
		newText   string
		wantEdit  text.Edit
		wantApply bool
	}{
		{
			name:      "identical",
			oldText:   "x = 1\n",
			newText:   "x = 1\n",
			wantApply: false,
		},
		{
			name:      "eof append newline",
			oldText:   "x = 1",
			newText:   "x = 1\n",
			wantEdit:  text.Edit{Start: 5, End: 5, Text: "\n"},
			wantApply: true,
		},
		{
			name:      "eof append utf8 text",
			oldText:   "msg = \"你好\"",
			newText:   "msg = \"你好\"\n",
			wantEdit:  text.Edit{Start: len("msg = \"你好\""), End: len("msg = \"你好\""), Text: "\n"},
			wantApply: true,
		},
		{
			name:      "eof delete newline",
			oldText:   "x = 1\n",
			newText:   "x = 1",
			wantEdit:  text.Edit{Start: 5, End: 6, Text: ""},
			wantApply: true,
		},
		{
			name:      "bof insert newline",
			oldText:   "x = 1",
			newText:   "\nx = 1",
			wantEdit:  text.Edit{Start: 0, End: 0, Text: "\n"},
			wantApply: true,
		},
		{
			name:      "bof delete newline",
			oldText:   "\nx = 1",
			newText:   "x = 1",
			wantEdit:  text.Edit{Start: 0, End: 1, Text: ""},
			wantApply: true,
		},
		{
			name:      "empty to non-empty",
			oldText:   "",
			newText:   "x = 1\n",
			wantEdit:  text.Edit{Start: 0, End: 0, Text: "x = 1\n"},
			wantApply: true,
		},
		{
			name:      "non-empty to empty",
			oldText:   "x = 1\n",
			newText:   "",
			wantEdit:  text.Edit{Start: 0, End: 6, Text: ""},
			wantApply: true,
		},
		{
			name:      "utf8 shared prefix and suffix bytes stay rune-aligned",
			oldText:   "a一b",
			newText:   "a乀b",
			wantEdit:  text.Edit{Start: 1, End: 4, Text: "乀"},
			wantApply: true,
		},
		{
			name:      "utf8 partial prefix bytes stay rune-aligned",
			oldText:   "中",
			newText:   "串",
			wantEdit:  text.Edit{Start: 0, End: 3, Text: "串"},
			wantApply: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			edit, changed := minimalWholeDocEdit(tc.oldText, tc.newText)
			if changed != tc.wantApply {
				t.Fatalf("changed = %v, want %v", changed, tc.wantApply)
			}
			if !changed {
				return
			}
			if edit != tc.wantEdit {
				t.Fatalf("edit = %+v, want %+v", edit, tc.wantEdit)
			}
			got := tc.oldText[:edit.Start] + edit.Text + tc.oldText[edit.End:]
			if got != tc.newText {
				t.Fatalf("applied edit produced %q, want %q", got, tc.newText)
			}
		})
	}
}

type funcFormatBackend struct {
	*workspace.LocalBackend
	fn func(context.Context, workspace.FormatRequest) (workspace.FormatResult, error)
}

func (b *funcFormatBackend) FormatExternal(ctx context.Context, req workspace.FormatRequest) (workspace.FormatResult, error) {
	return b.fn(ctx, req)
}

func TestExternalFormatterEOFAppendNewlineEndToEnd(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Formatters["eof-newline"] = config.FormatterConfig{Command: "eof-newline", Args: []string{"-"}}
	a.cfg.FormatByLang["python"] = config.FormatRule{Formatters: []string{"eof-newline"}, LSPFallback: "never"}

	pyPath := filepath.Join(a.root, "sample.py")
	if err := os.WriteFile(pyPath, []byte("x = 1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(pyPath); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc

	a.ws = &funcFormatBackend{
		LocalBackend: workspace.NewLocalBackend(),
		fn: func(_ context.Context, req workspace.FormatRequest) (workspace.FormatResult, error) {
			return workspace.FormatResult{Output: req.Content + "\n", Changed: true, ExitCode: 0}, nil
		},
	}

	a.formatDocument(d)
	waitUpdates(t, a, func() bool { return d.Buffer.String() == "x = 1\n" })

	if got := d.Buffer.String(); got != "x = 1\n" {
		t.Fatalf("buffer after EOF-append format = %q, want %q", got, "x = 1\\n")
	}
}

func TestNativeMarkdownFormatOutOfTheBoxAndUndo(t *testing.T) {
	a, _ := testApp(t)
	mdPath := filepath.Join(a.root, "README.md")
	orig := "# Title ###\nBody  \n* item\n- [X] done\n"
	if err := os.WriteFile(mdPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(mdPath); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc

	// Native Markdown formatting runs synchronously out-of-the-box without external formatters or LSP.
	a.format()
	want := "# Title\n\nBody  \n- item\n- [x] done\n"
	if got := d.Buffer.String(); got != want {
		t.Fatalf("native Markdown format = %q, want %q", got, want)
	}

	// Running format again reports already formatted without disturbing undo history.
	a.message = ""
	a.format()
	if !strings.Contains(a.message, "already formatted") {
		t.Fatalf("expected already-formatted message, got %q", a.message)
	}

	// Single Undo restores exact original text.
	if !a.view().Undo(false) {
		t.Fatal("Undo failed")
	}
	if got := d.Buffer.String(); got != orig {
		t.Fatalf("after single Undo = %q, want %q", got, orig)
	}

	// Even in an untrusted writable buffer, native in-process Markdown formatting
	// executes without spawning external tools, while Read-Only buffers stay blocked.
	a.cfg.TrustedFolders = nil
	a.sessionTrusted = nil
	a.format()
	if got := d.Buffer.String(); got != want {
		t.Fatalf("native Markdown format in writable untrusted folder = %q, want %q", got, want)
	}
	a.setReadOnly(true)
	insertSource(a, orig)
	a.format()
	if got := a.view().Doc.Buffer.String(); got != orig {
		t.Fatalf("read-only mode should block native Markdown mutation, got %q", got)
	}
}

func TestNativeMarkdownFormatUnclosedFenceReportsErrorWithoutMutation(t *testing.T) {
	a, _ := testApp(t)
	mdPath := filepath.Join(a.root, "draft.markdown")
	orig := "# Draft\n```go\nfunc main() {}\n"
	if err := os.WriteFile(mdPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(mdPath); err != nil {
		t.Fatal(err)
	}
	a.format()
	if a.view().Doc.Buffer.String() != orig {
		t.Fatalf("expected buffer unchanged on fence error, got %q", a.view().Doc.Buffer.String())
	}
	if !strings.Contains(a.message, "fenced code block") {
		t.Fatalf("expected fenced code block warning, got %q", a.message)
	}
}

func TestNativeMarkdownFormatRespectsExternalOverrideAndFallback(t *testing.T) {
	a, _ := testApp(t)
	mdPath := filepath.Join(a.root, "notes.md")
	orig := "# Title\n* item\n"
	if err := os.WriteFile(mdPath, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(mdPath); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc

	// 1. Configured external formatter overrides native Markdown formatter.
	a.cfg.Formatters["upper"] = helperFormatterConfig(t, "upper", nil)
	a.cfg.FormatByLang["markdown"] = config.FormatRule{
		Formatters:  []string{"upper"},
		Mode:        "first_available",
		LSPFallback: "fallback",
	}
	a.format()
	waitUpdates(t, a, func() bool { return d.Buffer.String() == strings.ToUpper(orig) })

	// 2. Missing external formatter with default lspFallback="fallback" falls back to native Markdown formatter.
	insertSource(a, orig)
	a.cfg.Formatters["missing_md"] = config.FormatterConfig{Command: "missing-sunbook-md-fmt-xyz"}
	a.cfg.FormatByLang["markdown"] = config.FormatRule{
		Formatters:  []string{"missing_md"},
		Mode:        "first_available",
		LSPFallback: "fallback",
	}
	a.format()
	wantNative := "# Title\n\n- item\n"
	waitUpdates(t, a, func() bool { return d.Buffer.String() == wantNative })

	// 3. Explicit disable rule (formatters:[], lspFallback:"never") disables formatting for markdown.
	insertSource(a, orig)
	a.cfg.FormatByLang["markdown"] = config.FormatRule{
		Formatters:  []string{},
		LSPFallback: "never",
	}
	a.message = ""
	a.format()
	if d.Buffer.String() != orig || !strings.Contains(a.message, "Formatting disabled") {
		t.Fatalf("expected disabled formatting for markdown, buf=%q msg=%q", d.Buffer.String(), a.message)
	}
}
