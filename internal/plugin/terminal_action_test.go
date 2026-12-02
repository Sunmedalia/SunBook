package plugin

import (
	"context"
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
	if res.Message != "terminals=1:claude" || res.Terminal == nil || res.Terminal.Text != "echo hi" || res.Terminal.AgentText != "```go\nhi\n```" {
		t.Fatalf("unexpected terminal result: %+v", res)
	}

	// Disallow combining terminal action with edits.
	m4, entry4 := fixture(t, "terminal-with-edits", []string{ReadDocument, EditDocument, WriteTerminal})
	enable(t, m4, entry4)
	if _, err := m4.Invoke(context.Background(), "demo", Invocation{Command: "run"}); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("expected combination error, got %v", err)
	}

	// Reject malformed terminal actions (empty, NUL, oversized, invalid targetMode).
	for _, mode := range []string{"terminal-empty", "terminal-nul", "terminal-large", "terminal-bad-mode"} {
		t.Run(mode, func(t *testing.T) {
			m, entry := fixture(t, mode, []string{WriteTerminal})
			enable(t, m, entry)
			if _, err := m.Invoke(context.Background(), "demo", Invocation{Command: "run"}); err == nil {
				t.Fatalf("mode %s unexpectedly succeeded", mode)
			}
		})
	}
}
