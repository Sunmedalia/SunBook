package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTerminalWritePermissionGatingAndValidation(t *testing.T) {
	// Without terminal.write permission, host must omit Terminals and reject Result.Terminal.
	m1, entry1 := fixture(t, "terminal-only-count", []string{ReadDocument})
	enable(t, m1, entry1)
	res, err := m1.Invoke(context.Background(), "demo", Invocation{
		Command:   "run",
		Document:  &Document{Text: "hello"},
		Terminals: []TerminalInfo{{ID: 1, Active: true, Agent: "claude", AgentName: "Claude Code"}},
	})
	if err != nil || res.Message != "terminals=0" {
		t.Fatalf("expected terminals omitted without terminal.write, got res=%+v err=%v", res, err)
	}

	m2, entry2 := fixture(t, "terminal-echo", []string{ReadDocument})
	enable(t, m2, entry2)
	if _, err := m2.Invoke(context.Background(), "demo", Invocation{Command: "run"}); err == nil || !strings.Contains(err.Error(), "terminal.write") {
		t.Fatalf("expected terminal.write permission error, got %v", err)
	}

	// With terminal.write permission, Terminals are forwarded and Result.Terminal succeeds.
	m3, entry3 := fixture(t, "terminal-echo", []string{ReadDocument, WriteTerminal})
	enable(t, m3, entry3)
	res, err = m3.Invoke(context.Background(), "demo", Invocation{
		Command:   "run",
		Terminals: []TerminalInfo{{ID: 2, Active: true, Agent: "claude", AgentName: "Claude Code", BracketedPaste: true}},
	})
	if err != nil {
		t.Fatalf("expected terminal action to succeed, got %v", err)
	}
	if res.Message != "terminals=1:claude" || res.Terminal == nil || res.Terminal.Text != "echo hi" || res.Terminal.AgentText != "```go\nhi\n```" || res.Terminal.ShellTexts["powershell"] != "'hi'" || res.Terminal.ShellErrors["cmd"] != "unsafe cmd path" {
		t.Fatalf("unexpected terminal result: %+v", res)
	}

	// Disallow combining terminal action with edits.
	m4, entry4 := fixture(t, "terminal-with-edits", []string{ReadDocument, EditDocument, WriteTerminal})
	enable(t, m4, entry4)
	if _, err := m4.Invoke(context.Background(), "demo", Invocation{Command: "run"}); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("expected combination error, got %v", err)
	}

	// Reject malformed terminal actions (empty, NUL, oversized, invalid targetMode/agentTerminalIds/shellTexts/shellErrors).
	for _, mode := range []string{"terminal-empty", "terminal-nul", "terminal-large", "terminal-bad-mode", "terminal-bad-agent-ids", "terminal-bad-shell-texts-key", "terminal-bad-shell-texts-nul", "terminal-bad-shell-errors-key", "terminal-bad-shell-errors-ctrl"} {
		t.Run(mode, func(t *testing.T) {
			m, entry := fixture(t, mode, []string{WriteTerminal})
			enable(t, m, entry)
			if _, err := m.Invoke(context.Background(), "demo", Invocation{Command: "run"}); err == nil {
				t.Fatalf("mode %s unexpectedly succeeded", mode)
			}
		})
	}
}

func TestValidShellTextsAndErrorsBounds(t *testing.T) {
	if !validShellTexts(nil) || !validShellTexts(map[string]string{"posix": "'a'", "powershell": "'a'", "cmd": `"a"`}) {
		t.Fatal("expected nil and valid shellTexts map to pass")
	}
	if validShellTexts(map[string]string{"fish": "a"}) || validShellTexts(map[string]string{"": "a"}) {
		t.Fatal("unknown shell family key should be rejected")
	}
	if validShellTexts(map[string]string{"posix": ""}) {
		t.Fatal("empty shell text should be rejected")
	}
	if validShellTexts(map[string]string{"posix": "a\x00b"}) {
		t.Fatal("NUL byte in shellTexts should be rejected")
	}
	if validShellTexts(map[string]string{"posix": strings.Repeat("a", MaxTerminalText+1)}) {
		t.Fatal("entry exceeding MaxTerminalText should be rejected")
	}

	if !validShellErrors(nil) || !validShellErrors(map[string]string{"cmd": "unsafe cmd path"}) {
		t.Fatal("expected nil and valid shellErrors map to pass")
	}
	if validShellErrors(map[string]string{"unknown": "err"}) {
		t.Fatal("unknown shellErrors key should be rejected")
	}
	if validShellErrors(map[string]string{"cmd": ""}) || validShellErrors(map[string]string{"cmd": "bad\nmsg"}) || validShellErrors(map[string]string{"cmd": strings.Repeat("x", MaxShellErrorBytes+1)}) {
		t.Fatal("empty, control-char, or oversized shellErrors entry should be rejected")
	}
}

func TestManifestEditorToolbarValidation(t *testing.T) {
	writeManifest := func(t *testing.T, id string, m Manifest) (Entry, error) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), id)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		return ReadManifest(dir)
	}

	valid := Manifest{
		ID:         "toolbar-ok",
		Name:       "Toolbar OK",
		Version:    "1.0.0",
		APIVersion: 1,
		Command:    []string{"/bin/true"},
		Commands: []Command{
			{ID: "send", Title: "Send", Toolbar: &ToolbarAction{Location: "editor", Label: "Send", Icon: "send"}},
			{ID: "run", Title: "Run", Toolbar: &ToolbarAction{Location: "editor", Label: "发送到终端", Icon: "terminal"}},
		},
	}
	entry, err := writeManifest(t, "toolbar-ok", valid)
	if err != nil {
		t.Fatalf("valid editor toolbar manifest rejected: %v", err)
	}
	if entry.Manifest.Commands[0].Toolbar == nil || entry.Manifest.Commands[0].Toolbar.Label != "Send" {
		t.Fatalf("unexpected parsed toolbar: %+v", entry.Manifest.Commands[0].Toolbar)
	}

	cases := []struct {
		name     string
		manifest Manifest
		wantErr  string
	}{
		{
			name: "unsupported location",
			manifest: Manifest{
				ID: "bad-loc", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Commands: []Command{{ID: "send", Title: "Send", Toolbar: &ToolbarAction{Location: "status", Label: "Send"}}},
			},
			wantErr: "unsupported toolbar location",
		},
		{
			name: "empty label",
			manifest: Manifest{
				ID: "bad-label", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Commands: []Command{{ID: "send", Title: "Send", Toolbar: &ToolbarAction{Location: "editor", Label: "   "}}},
			},
			wantErr: "invalid toolbar button label",
		},
		{
			name: "too long label",
			manifest: Manifest{
				ID: "long-label", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Commands: []Command{{ID: "send", Title: "Send", Toolbar: &ToolbarAction{Location: "editor", Label: "123456789012345678901"}}},
			},
			wantErr: "invalid toolbar button label",
		},
		{
			name: "wide cjk label exceeds display width",
			manifest: Manifest{
				ID: "wide-cjk", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Commands: []Command{{ID: "send", Title: "Send", Toolbar: &ToolbarAction{Location: "editor", Label: "一二三四五六七八九十一"}}},
			},
			wantErr: "invalid toolbar button label",
		},
		{
			name: "zero-width format char label",
			manifest: Manifest{
				ID: "zwsp-label", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Commands: []Command{{ID: "send", Title: "Send", Toolbar: &ToolbarAction{Location: "editor", Label: "\u200b"}}},
			},
			wantErr: "invalid toolbar button label",
		},
		{
			name: "bidi override format char label",
			manifest: Manifest{
				ID: "bidi-label", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Commands: []Command{{ID: "send", Title: "Send", Toolbar: &ToolbarAction{Location: "editor", Label: "\u202eSend"}}},
			},
			wantErr: "invalid toolbar button label",
		},
		{
			name: "unsupported icon",
			manifest: Manifest{
				ID: "bad-icon", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Commands: []Command{{ID: "send", Title: "Send", Toolbar: &ToolbarAction{Location: "editor", Label: "Send", Icon: "rocket"}}},
			},
			wantErr: "unsupported toolbar icon",
		},
		{
			name: "settings test command cannot declare toolbar",
			manifest: Manifest{
				ID: "test-toolbar", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Settings: []Setting{{ID: "k", Title: "K", Type: "string", Default: ""}},
				Commands: []Command{{ID: "diag", Title: "Diag", SettingsTest: true, Toolbar: &ToolbarAction{Location: "editor", Label: "Diag"}}},
			},
			wantErr: "settings test commands cannot declare editor toolbar buttons",
		},
		{
			name: "top-level settingsTestCommand cannot declare toolbar",
			manifest: Manifest{
				ID: "test-cmd-toolbar", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Settings:            []Setting{{ID: "k", Title: "K", Type: "string", Default: ""}},
				SettingsTestCommand: "diag",
				Commands:            []Command{{ID: "diag", Title: "Diag", Toolbar: &ToolbarAction{Location: "editor", Label: "Diag"}}},
			},
			wantErr: "settings test commands cannot declare editor toolbar buttons",
		},
		{
			name: "more than two editor toolbar buttons",
			manifest: Manifest{
				ID: "too-many", Name: "Bad", Version: "1.0.0", APIVersion: 1, Command: []string{"/bin/true"},
				Commands: []Command{
					{ID: "a", Title: "A", Toolbar: &ToolbarAction{Location: "editor", Label: "A"}},
					{ID: "b", Title: "B", Toolbar: &ToolbarAction{Location: "editor", Label: "B"}},
					{ID: "c", Title: "C", Toolbar: &ToolbarAction{Location: "editor", Label: "C"}},
				},
			},
			wantErr: "at most 2 editor toolbar buttons",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := writeManifest(t, tc.manifest.ID, tc.manifest); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("case %s: err = %v, want substring %q", tc.name, err, tc.wantErr)
			}
		})
	}
}
