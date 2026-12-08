package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestExpandFormatterArgsNoShellAndAllPlaceholders(t *testing.T) {
	vars := FormatterTemplateVars{
		File:          "/work/repo/pkg/main.py",
		WorkspaceRoot: "/work/repo",
		TabSize:       4,
		IndentSize:    2,
		InsertSpaces:  true,
	}
	got := ExpandFormatterArgs([]string{
		"--stdin-filename", "${file}",
		"--base=${fileBasename}",
		"--dir=${fileDirname}",
		"--root=${workspaceRoot}",
		"--tab=${tabSize}",
		"--indent=${indentSize}",
		"--spaces=${insertSpaces}",
		"$(whoami);rm -rf /",
	}, vars)
	want := []string{
		"--stdin-filename", "/work/repo/pkg/main.py",
		"--base=main.py",
		"--dir=/work/repo/pkg",
		"--root=/work/repo",
		"--tab=4",
		"--indent=2",
		"--spaces=true",
		"$(whoami);rm -rf /",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExpandFormatterArgs() = %#v, want %#v", got, want)
	}

	// Explicit FileDir/FileBase overrides are honored verbatim (e.g. Windows/Remote-SSH paths).
	overrideGot := ExpandFormatterArgs([]string{"${fileDirname}", "${fileBasename}"}, FormatterTemplateVars{
		File:     `C:\work\repo\main.py`,
		FileDir:  `C:\work\repo`,
		FileBase: "main.py",
	})
	overrideWant := []string{`C:\work\repo`, "main.py"}
	if !reflect.DeepEqual(overrideGot, overrideWant) {
		t.Fatalf("ExpandFormatterArgs(explicit) = %#v, want %#v", overrideGot, overrideWant)
	}
}

func TestValidateFormatterSpecRejectsUnsafeInputsAndClampsTimeout(t *testing.T) {
	if timeout, err := ValidateFormatterSpec("ruff", []string{"format", "-"}, nil, 0); err != nil || timeout != DefaultFormatterTimeoutSec {
		t.Fatalf("default timeout: got (%d, %v)", timeout, err)
	}
	if timeout, err := ValidateFormatterSpec("ruff", nil, nil, 999); err != nil || timeout != MaxFormatterTimeoutSec {
		t.Fatalf("clamped max timeout: got (%d, %v)", timeout, err)
	}
	if _, err := ValidateFormatterSpec("", nil, nil, 8); err == nil {
		t.Fatal("expected error for empty command")
	}
	if _, err := ValidateFormatterSpec("ruff\n--evil", nil, nil, 8); err == nil {
		t.Fatal("expected error for control char in command")
	}
	if _, err := ValidateFormatterSpec("ruff", []string{"a\x00b"}, nil, 8); err == nil {
		t.Fatal("expected error for NUL in arg")
	}
	if _, err := ValidateFormatterSpec("ruff", nil, map[string]string{"A=B": "1"}, 8); err == nil {
		t.Fatal("expected error for '=' in env key")
	}
}

func TestLoadMergesFormatterDefaultsAndValidates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{
		"formatters": {
			"prettier": {
				"command": "prettier",
				"args": ["--stdin-filepath", "${file}"],
				"timeoutSec": 12
			}
		},
		"formatByLanguage": {
			".ts": {"formatters": ["prettier"], "mode": "first_available", "lspFallback": "fallback"}
		}
	}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	// Built-in ruff default must be preserved alongside custom prettier.
	if _, ok := cfg.Formatters["ruff"]; !ok {
		t.Fatal("default ruff formatter missing after Load")
	}
	if got := cfg.Formatters["prettier"]; got.Command != "prettier" || got.TimeoutSec != 12 {
		t.Fatalf("custom prettier formatter mismatch: %+v", got)
	}
	// Extension match beats language match.
	if rule, ok := ResolveFormatRule(cfg, "/repo/a.ts", "typescript"); !ok || len(rule.Formatters) != 1 || rule.Formatters[0] != "prettier" {
		t.Fatalf("ResolveFormatRule(.ts) = (%+v, %v)", rule, ok)
	}
	if rule, ok := ResolveFormatRule(cfg, "/repo/a.py", "python"); !ok || len(rule.Formatters) != 1 || rule.Formatters[0] != "ruff" {
		t.Fatalf("ResolveFormatRule(.py) = (%+v, %v)", rule, ok)
	}

	// Non-stdin formatter must be rejected cleanly.
	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"formatters":{"bad":{"command":"x","stdin":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(badPath); err == nil || !strings.Contains(err.Error(), "stdin") {
		t.Fatalf("expected stdin validation error, got %v", err)
	}
}
