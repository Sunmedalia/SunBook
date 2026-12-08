package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sunbook/internal/config"
	"sunbook/internal/lsp"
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
