package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

func mockAgentScript(dir, name, title, readyMarker string) (string, error) {
	agentPath := filepath.Join(dir, name)
	script := `#!/bin/sh
printf '\033]0;` + title + `\007\033[?2004h'
stty raw -echo
printf '` + readyMarker + `\r\n'
exec python3 -u -c '
import os, sys
buf = bytearray()
count = 0
while True:
    chunk = os.read(0, 4096)
    if not chunk:
        break
    buf.extend(chunk)
    while b"\x1b[200~" in buf and b"\x1b[201~" in buf:
        start = buf.index(b"\x1b[200~") + 6
        end = buf.index(b"\x1b[201~", start)
        pasted = buf[start:end].decode("utf-8", "replace")
        del buf[:end+6]
        count += 1
        submitted = b"\r" in buf
        if submitted:
            buf.clear()
        flat = pasted.replace("\n", "\\n")
        sys.stdout.write(f"AGENT_BOX_{count}:{flat}|CR={submitted}\r\n")
'
`
	return agentPath, os.WriteFile(agentPath, []byte(script), 0700)
}

func TestSendToTerminalPluginReviewShellAgentAndChooser(t *testing.T) {
	a := examplePluginApp(t, "send-to-terminal")
	a.cfg.Shell = "/bin/sh"
	status := a.pluginStatuses[0]
	if status.State != plugin.Disabled || !status.Entry.Manifest.Allows(plugin.ReadDocument) || !status.Entry.Manifest.Allows(plugin.WriteTerminal) || status.Entry.Manifest.Allows(plugin.EditDocument) || status.Entry.Manifest.Allows(plugin.Network) {
		t.Fatalf("unexpected send-to-terminal permissions or state: %+v", status)
	}

	// Verify plugin details exposes Configure… and Enable plugin… with strong terminal.write disclosure.
	a.showSidebar("Plugins")
	a.pluginDetails()
	if a.modal == nil {
		t.Fatal("expected plugin details modal")
	}
	enableIdx := -1
	hasConfigure := false
	for i, it := range a.modal.Items {
		if it.Label == "Configure…" {
			hasConfigure = true
		}
		if it.Label == "Enable plugin…" {
			enableIdx = i
		}
	}
	if !hasConfigure || enableIdx < 0 {
		t.Fatalf("expected Configure… and Enable plugin… in plugin details: %+v", a.modal.Items)
	}
	a.modal.Selected = enableIdx
	a.modalAccept()
	if a.modal == nil {
		t.Fatal("expected permission review modal")
	}
	reviewBody := strings.Join(a.modal.Body, "\n")
	if !strings.Contains(reviewBody, "terminal.write") || !strings.Contains(reviewBody, "unsandboxed shells") || !strings.Contains(reviewBody, "require confirmation") {
		t.Fatalf("permission review missing terminal.write security disclosure:\n%s", reviewBody)
	}
	a.modalAccept()
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	agentDir := t.TempDir()
	agentPath, err := mockAgentScript(agentDir, "claude", "Claude Code", "MOCK_AGENT_READY")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Send & Run with NO terminal open yet: must prompt confirmation before
	// opening an unsandboxed shell and submitting.
	cmdSource := "printf 'AUTO_START_%s\\n' OK\n"
	a.view().Doc.Path = filepath.Join(a.root, "cmd.sh")
	a.view().Doc.Buffer = text.New(cmdSource)
	a.view().Selections = []text.Selection{{Anchor: 0, Head: len(cmdSource)}}
	a.focus = "editor"
	a.execute("plugin.send-to-terminal/send-and-run")
	waitPluginUI(t, a, func() bool { return a.modal != nil && strings.Contains(a.modal.Title, "Confirm New Terminal & Run") })
	if len(a.terminals) != 0 {
		t.Fatal("shell started before user confirmed")
	}
	a.modalAccept()
	waitPluginUI(t, a, func() bool {
		return len(a.terminals) == 1 && strings.Contains(a.terminals[0].session.VT.String(), "AUTO_START_OK")
	})
	shellTab := a.terminals[0]
	if a.focus != "terminal" || !a.panelVisible {
		t.Fatalf("expected terminal visible and focused after send, focus=%q visible=%v", a.focus, a.panelVisible)
	}

	// 2. Unbracketed multi-line send with submit=false to plain /bin/sh must
	// prompt confirmation rather than silently executing lines.
	multiSource := "printf 'MULTI_1\\n'\nprintf 'MULTI_2\\n'\n"
	a.view().Doc.Buffer = text.New(multiSource)
	a.view().Selections = []text.Selection{{Anchor: 0, Head: len(multiSource)}}
	a.focus = "editor"
	a.execute("plugin.send-to-terminal/send-selection")
	waitPluginUI(t, a, func() bool { return a.modal != nil && strings.Contains(a.modal.Title, "Confirm Multi-Line") })
	if strings.Contains(shellTab.session.VT.String(), "MULTI_1") {
		t.Fatal("multi-line payload executed in unbracketed shell before confirmation")
	}
	a.modal = nil // Cancel without executing.

	// 3. Start Terminal 2 and launch the mock Claude Code agent inside it.
	a.newTerminal()
	agentTab := a.terminalActive
	if agentTab == shellTab || len(a.terminals) != 2 {
		t.Fatal("expected a second independent terminal tab for the agent")
	}
	agentTab.session.Paste(agentPath + "\n")
	waitUpdates(t, a, func() bool { return strings.Contains(agentTab.session.VT.String(), "MOCK_AGENT_READY") })
	if !agentTab.session.BracketedPaste {
		t.Fatal("mock agent did not enable bracketed paste mode")
	}

	// Switch active terminal BACK to the plain shell (Terminal 1) and return to editor.
	a.selectTerminal(shellTab)
	a.focus = "editor"

	// 4. Select Unicode Go code and run "Send Selection to Agent Input".
	// Because the target agent has bracketed paste (?2004) enabled and submit=false,
	// it must deliver directly into the agent's input box with zero extra prompt.
	goCode := "package demo\nfunc greet() { println(\"中 👩‍💻\") }\n// end\n"
	a.view().Doc.Path = filepath.Join(a.root, "main.go")
	a.view().Doc.Buffer = text.New(goCode)
	line2Start := strings.Index(goCode, "func greet")
	line2End := strings.Index(goCode, "// end")
	a.view().Selections = []text.Selection{{Anchor: line2End, Head: line2Start}} // Reverse selection

	a.execute("plugin.send-to-terminal/send-to-agent")
	waitPluginUI(t, a, func() bool {
		return strings.Contains(agentTab.session.VT.String(), "AGENT_BOX_1:")
	})
	vtOut := agentTab.session.VT.String()
	if a.terminalActive != agentTab || a.focus != "terminal" {
		t.Fatalf("expected focus switched to agent tab, active=%v focus=%q", a.terminalActive == agentTab, a.focus)
	}
	if !strings.Contains(vtOut, "main.go:L2") || !strings.Contains(vtOut, "```go") || !strings.Contains(vtOut, "中 👩‍💻") || !strings.Contains(vtOut, "CR=False") {
		t.Fatalf("agent input box did not receive formatted bracketed paste without submit:\n%s", vtOut)
	}

	// 5. Invoking Show Last Result must NOT re-send the payload to the agent.
	a.showLastPluginResult()
	if !strings.Contains(a.message, "Claude Code") {
		t.Fatalf("unexpected Show Last Result message: %q", a.message)
	}
	if strings.Contains(agentTab.session.VT.String(), "AGENT_BOX_2:") {
		t.Fatal("Show Last Result unexpectedly re-sent terminal payload")
	}

	// 6. Send Selection Reference (@file:L2) directly into the agent's input box.
	a.focus = "editor"
	a.execute("plugin.send-to-terminal/send-reference-to-agent")
	waitPluginUI(t, a, func() bool {
		return strings.Contains(agentTab.session.VT.String(), "AGENT_BOX_2:")
	})
	unwrapped := strings.ReplaceAll(strings.ReplaceAll(agentTab.session.VT.String(), "\r", ""), "\n", "")
	if !strings.Contains(unwrapped, "AGENT_BOX_2:@"+a.view().Doc.Path+":L2 |CR=False") {
		t.Fatalf("agent did not receive compact @file:L2 reference:\n%s", agentTab.session.VT.String())
	}

	// 7. Choose Terminal modal lists both terminals and delivers agentText when
	// the agent is chosen.
	a.selectTerminal(shellTab)
	a.focus = "editor"
	a.execute("plugin.send-to-terminal/choose-terminal")
	waitPluginUI(t, a, func() bool { return a.modal != nil && strings.Contains(a.modal.Title, "Choose Terminal") })
	agentChoice := -1
	for i, it := range a.modal.Items {
		if strings.Contains(it.Label, "Claude Code") && strings.Contains(it.Detail, "Agent input box") {
			agentChoice = i
			break
		}
	}
	if agentChoice < 0 {
		t.Fatalf("chooser modal did not list Claude Code agent: %+v", a.modal.Items)
	}
	a.modal.Selected = agentChoice
	a.modalAccept()
	waitPluginUI(t, a, func() bool {
		return strings.Contains(agentTab.session.VT.String(), "AGENT_BOX_3:")
	})
	unwrapped = strings.ReplaceAll(strings.ReplaceAll(agentTab.session.VT.String(), "\r", ""), "\n", "")
	if !strings.Contains(unwrapped, "AGENT_BOX_3:`"+a.view().Doc.Path+":L2`") {
		t.Fatalf("chooser did not deliver agentText to chosen agent:\n%s", agentTab.session.VT.String())
	}

	// 8. Start Terminal 3 running a custom agent ("my-bot") matching plugin
	// setting `agent-patterns`. Verify:
	// (a) prefer-agent with 2 agents (Claude Code + my-bot) and 1 shell lists
	//     ONLY the 2 agents in the agent chooser (shell excluded).
	// (b) choosing custom my-bot delivers formatted agentText.
	customAgentPath, err := mockAgentScript(agentDir, "my-bot", "my-bot", "CUSTOM_BOT_READY")
	if err != nil {
		t.Fatal(err)
	}
	a.newTerminal()
	customTab := a.terminalActive
	customTab.session.Paste(customAgentPath + "\n")
	waitUpdates(t, a, func() bool { return strings.Contains(customTab.session.VT.String(), "CUSTOM_BOT_READY") })

	if a.cfg.PluginSettings == nil {
		a.cfg.PluginSettings = map[string]map[string]any{}
	}
	a.cfg.PluginSettings["send-to-terminal"] = map[string]any{
		"agent-patterns":  "my-bot",
		"target-strategy": "prefer-agent",
	}
	a.selectTerminal(shellTab)
	a.focus = "editor"
	a.execute("plugin.send-to-terminal/send-selection")
	waitPluginUI(t, a, func() bool { return a.modal != nil && strings.Contains(a.modal.Title, "Agent Input") })
	customChoice := -1
	for i, it := range a.modal.Items {
		if strings.Contains(it.Label, "1 · sh") {
			t.Fatalf("agent-only chooser unexpectedly included plain shell: %+v", a.modal.Items)
		}
		if strings.Contains(it.Label, "my-bot") && strings.Contains(it.Detail, "Agent input box") {
			customChoice = i
		}
	}
	if customChoice < 0 {
		t.Fatalf("agent chooser missing custom agent-patterns terminal: %+v", a.modal.Items)
	}
	a.modal.Selected = customChoice
	a.modalAccept()
	waitPluginUI(t, a, func() bool {
		return strings.Contains(customTab.session.VT.String(), "AGENT_BOX_1:")
	})
	unwrapped = strings.ReplaceAll(strings.ReplaceAll(customTab.session.VT.String(), "\r", ""), "\n", "")
	if !strings.Contains(unwrapped, "AGENT_BOX_1:`"+a.view().Doc.Path+":L2`") {
		t.Fatalf("custom agent did not receive agentText:\n%s", customTab.session.VT.String())
	}

	a.closeTerminals()
}

func TestStartAndDeliverPreservesFocusFalse(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.Shell = "/bin/sh"
	a.focus = "editor"
	out := &pluginOutcome{
		id:   "send-to-terminal",
		name: "Send to Terminal",
		result: plugin.Result{
			Terminal: &plugin.TerminalAction{
				Text:          "echo hello",
				Focus:         false,
				StartIfNeeded: true,
			},
		},
	}
	a.executePluginTerminalAction(out)
	if a.modal == nil || !strings.Contains(a.modal.Title, "Confirm New Terminal") {
		t.Fatalf("expected new-terminal confirmation modal, got %+v", a.modal)
	}
	a.modalAccept()
	if len(a.terminals) != 1 {
		t.Fatal("expected new terminal to start after confirmation")
	}
	if a.focus != "editor" {
		t.Fatalf("focus: false did not preserve editor focus after starting terminal; got %q", a.focus)
	}
	a.closeTerminals()
}
