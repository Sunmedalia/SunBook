package ui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/workspace"
)

func writeExecFormatterScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExternalFormatterFirstAvailableChainConditionAndErrorNoFallback(t *testing.T) {
	a, _ := testApp(t)
	scriptDir := t.TempDir()
	upper := writeExecFormatterScript(t, scriptDir, "upper.sh", "tr 'a-z' 'A-Z'")
	suffix := writeExecFormatterScript(t, scriptDir, "suffix.sh", "cat; printf '_END'")
	failFmt := writeExecFormatterScript(t, scriptDir, "fail.sh", "echo 'syntax boom' >&2; exit 1")

	file := filepath.Join(a.root, "demo.py")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(file); err != nil {
		t.Fatal(err)
	}

	// 1. first_available skips missing formatter #1 and runs formatter #2.
	a.cfg.Formatters["missing_one"] = config.FormatterConfig{Command: "no-such-sunbook-fmt-xyz"}
	a.cfg.Formatters["upper"] = config.FormatterConfig{Command: upper}
	a.cfg.Formatters["suffix"] = config.FormatterConfig{Command: suffix}
	a.cfg.Formatters["fail"] = config.FormatterConfig{Command: failFmt}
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
	a.cfg.Formatters["gated"] = config.FormatterConfig{
		Command:        upper,
		ConditionFiles: []string{"myfmt.toml"},
	}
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
	spy := writeExecFormatterScript(t, scriptDir, "spy.sh", "touch "+marker+"; tr 'a-z' 'A-Z'")

	file := filepath.Join(a.root, "app.py")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(file); err != nil {
		t.Fatal(err)
	}
	a.cfg.Formatters["spy"] = config.FormatterConfig{Command: spy}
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
