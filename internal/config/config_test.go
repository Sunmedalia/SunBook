package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPartialOverrides(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{"tabSize":2,"insertSpaces":false,"servers":{"typescript":{"initializationOptions":{"tsserver":{"path":"/custom/tsserver.js"}}},"python":{"settings":{"python":{"analysis":{"typeCheckingMode":"strict"}}}}},"keybindings":{"f8":"language.format"}}`), 0644)
	c, e := Load(p)
	if e != nil {
		t.Fatal(e)
	}
	if c.TabSize != 2 || c.InsertSpaces || c.Servers["typescript"].Command != "typescript-language-server" || len(c.Servers["typescript"].Args) != 1 || c.Servers["python"].Command != "pyright-langserver" || c.Servers["go"].Command != "gopls" || c.Theme.Background == "" {
		t.Fatal("defaults lost", c)
	}
	os.WriteFile(p, []byte(`{"tabSize":0}`), 0644)
	if _, e = Load(p); e == nil {
		t.Fatal("invalid tab size")
	}
}

func TestTerminalConfigOptions(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"shellArgs":["-l"],"terminalScrollback":25000}`), 0644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.TerminalScrollback != 25000 || len(c.ShellArgs) != 1 || c.ShellArgs[0] != "-l" {
		t.Fatalf("unexpected terminal config: scrollback=%d args=%v", c.TerminalScrollback, c.ShellArgs)
	}
	if err := os.WriteFile(p, []byte(`{"terminalScrollback":0}`), 0644); err != nil {
		t.Fatal(err)
	}
	c, err = Load(p)
	if err != nil || c.TerminalScrollback != 10000 {
		t.Fatalf("expected 0 scrollback to default to 10000, got %d err=%v", c.TerminalScrollback, err)
	}
	for _, raw := range []string{`{"terminalScrollback":100}`, `{"terminalScrollback":200000}`} {
		if err := os.WriteFile(p, []byte(raw), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil {
			t.Fatalf("expected error for %s", raw)
		}
	}
}

func TestBuiltinRustClangdJavaDefaults(t *testing.T) {
	c := Default()
	for _, key := range []string{"rust", "clangd", "java"} {
		srv, ok := c.Servers[key]
		if !ok || srv.Command == "" {
			t.Fatalf("missing built-in default server %q: %+v", key, srv)
		}
	}
	for _, tc := range []struct {
		file, wantKey, wantLang string
	}{
		{"main.rs", "rust", "rust"},
		{"foo.c", "clangd", "c"},
		{"foo.hpp", "clangd", "cpp"},
		{"App.java", "java", "java"},
	} {
		key, lang := Language(tc.file)
		if key != tc.wantKey || lang != tc.wantLang {
			t.Fatalf("Language(%q) = (%q, %q), want (%q, %q)", tc.file, key, lang, tc.wantKey, tc.wantLang)
		}
	}
}

func TestServerMultiLSPMatcherAndFields(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	raw := `{
		"servers": {
			"ruff": {
				"command": "ruff",
				"args": ["server"],
				"extensions": [".py", ".pyi"],
				"fileNames": ["SConstruct"],
				"languageId": "python",
				"languageIds": {".pyi": "python-stub"},
				"priority": 10,
				"exclusive": false,
				"disabledCapabilities": ["documentFormattingProvider"]
			}
		}
	}`
	if err := os.WriteFile(p, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	s := c.Servers["ruff"]
	if !s.HasPathMatchers() || s.Priority != 10 || s.Exclusive || len(s.DisabledCapabilities) != 1 || s.DisabledCapabilities[0] != "documentFormattingProvider" {
		t.Fatalf("unexpected server config: %+v", s)
	}
	if lid, ok := s.MatchesPath("/proj/app.py"); !ok || lid != "python" {
		t.Fatalf("MatchesPath(.py) = (%q, %v)", lid, ok)
	}
	if lid, ok := s.MatchesPath("/proj/types.PYI"); !ok || lid != "python-stub" {
		t.Fatalf("MatchesPath(.PYI) = (%q, %v)", lid, ok)
	}
	if lid, ok := s.MatchesPath("/proj/sconstruct"); !ok || lid != "python" {
		t.Fatalf("MatchesPath(sconstruct) = (%q, %v)", lid, ok)
	}
	if _, ok := s.MatchesPath("/proj/main.go"); ok {
		t.Fatal("expected .go not to match ruff")
	}
	if c.Servers["python"].HasPathMatchers() {
		t.Fatal("built-in python server should not declare explicit path matchers by default")
	}
}

func BenchmarkConfigLoad(b *testing.B) {
	dir := b.TempDir()
	p := filepath.Join(dir, "config.json")
	raw := `{
		"theme": {"name": "catppuccin-mocha"},
		"tabSize": 4,
		"insertSpaces": true,
		"wordWrap": "off",
		"keybindings": {"ctrl+p": "file.quickOpen", "ctrl+k ctrl+b": "view.sidebar"},
		"servers": {
			"go": {"command": "gopls", "args": ["serve"]}
		}
	}`
	if err := os.WriteFile(p, []byte(raw), 0644); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := Load(p); err != nil {
			b.Fatal(err)
		}
	}
}
