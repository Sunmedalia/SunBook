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

func TestMarkdownPreviewSyncScrollConfigPersistence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.MarkdownPreviewSyncScrollEnabled() {
		t.Fatal("markdownPreviewSyncScroll should default to true")
	}
	if err := SaveMarkdownPreviewSyncScroll(p, false); err != nil {
		t.Fatal(err)
	}
	c, err = Load(p)
	if err != nil || c.MarkdownPreviewSyncScrollEnabled() {
		t.Fatalf("expected persisted false, got enabled=%v err=%v", c.MarkdownPreviewSyncScrollEnabled(), err)
	}
	if err := SaveMarkdownPreviewSyncScroll(p, true); err != nil {
		t.Fatal(err)
	}
	c, err = Load(p)
	if err != nil || !c.MarkdownPreviewSyncScrollEnabled() {
		t.Fatalf("expected persisted true, got enabled=%v err=%v", c.MarkdownPreviewSyncScrollEnabled(), err)
	}
}

func TestSSHWatcherAndPortForwardConfigOptions(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.EffectiveSSHRemoteWatcher() {
		t.Fatal("ssh.remoteWatcher should default to true")
	}
	if c.EffectiveSSHAutoForwardPorts() != "notify" {
		t.Fatalf("ssh.autoForwardPorts default = %q, want notify", c.EffectiveSSHAutoForwardPorts())
	}

	raw := `{"ssh":{"remoteWatcher":false,"autoForwardPorts":"auto","hosts":{"devbox":{"forwardedPorts":[{"localPort":8080,"remoteHost":"127.0.0.1","remotePort":3000,"label":"Vite","protocol":"http"}]}}}}`
	if err := os.WriteFile(p, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	c, err = Load(p)
	if err != nil {
		t.Fatalf("valid ssh config failed: %v", err)
	}
	if c.EffectiveSSHRemoteWatcher() || c.EffectiveSSHAutoForwardPorts() != "auto" {
		t.Fatalf("unexpected ssh watcher/ports config: watch=%v auto=%q", c.EffectiveSSHRemoteWatcher(), c.EffectiveSSHAutoForwardPorts())
	}
	fps := c.SSH.Hosts["devbox"].ForwardedPorts
	if len(fps) != 1 || fps[0].LocalPort != 8080 || fps[0].RemotePort != 3000 || fps[0].Label != "Vite" {
		t.Fatalf("unexpected host forwarded ports: %+v", fps)
	}

	for _, bad := range []string{
		`{"ssh":{"autoForwardPorts":"invalid"}}`,
		`{"ssh":{"hosts":{"devbox":{"forwardedPorts":[{"remotePort":0}]}}}}`,
		`{"ssh":{"hosts":{"devbox":{"forwardedPorts":[{"remotePort":70000}]}}}}`,
		`{"ssh":{"hosts":{"devbox":{"forwardedPorts":[{"remotePort":3000,"localPort":70000}]}}}}`,
	} {
		if err := os.WriteFile(p, []byte(bad), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil {
			t.Fatalf("expected validation error for %s", bad)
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
