package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

func TestSendToTerminalPluginReviewShellAgentAndChooser(t *testing.T) {
	a := examplePluginApp(t, "send-to-terminal")
	a.cfg.Shell = "/bin/sh"
	status := a.pluginStatuses[0]
	if status.State != plugin.Disabled || !status.Entry.Manifest.Allows(plugin.ReadDocument) || !status.Entry.Manifest.Allows(plugin.WriteTerminal) || status.Entry.Manifest.Allows(plugin.EditDocument) || status.Entry.Manifest.Allows(plugin.Network) {
		t.Fatalf("unexpected send-to-terminal permissions or state: %+v", status)
	}

	// Verify plugin details exposes Configure… and Enable plugin… with terminal.write disclosure.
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
	if !strings.Contains(reviewBody, "terminal.write") || !strings.Contains(reviewBody, "Terminal:") {
		t.Fatalf("permission review missing terminal.write disclosure:\n%s", reviewBody)
	}
	a.modalAccept()
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	// Create a mock CLI agent executable named "claude" that enables bracketed
	// paste (?2004h) and echoes every received paste payload + whether CR followed.
	agentDir := t.TempDir()
	agentPath := filepath.Join(agentDir, "claude")
	agentScript := `#!/bin/sh
printf '\033]0;Claude Code\007\033[?2004h'
stty raw -echo
printf 'MOCK_AGENT_READY\r\n'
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
	if err := os.WriteFile(agentPath, []byte(agentScript), 0700); err != nil {
		t.Fatal(err)
	}

	// 1. Send & Run with NO terminal open yet: must auto-start Terminal 1 and run.
	cmdSource := "printf 'AUTO_START_%s\\n' OK\n"
	a.view().Doc.Path = filepath.Join(a.root, "cmd.sh")
	a.view().Doc.Buffer = text.New(cmdSource)
	a.view().Selections = []text.Selection{{Anchor: 0, Head: len(cmdSource)}}
	a.focus = "editor"
	a.execute("plugin.send-to-terminal/send-and-run")
	waitPluginUI(t, a, func() bool {
		return len(a.terminals) == 1 && strings.Contains(a.terminals[0].session.VT.String(), "AUTO_START_OK")
	})
	shellTab := a.terminals[0]
	if a.focus != "terminal" || !a.panelVisible {
		t.Fatalf("expected terminal visible and focused after send, focus=%q visible=%v", a.focus, a.panelVisible)
	}

	// 2. Start Terminal 2 and launch the mock Claude Code agent inside it.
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

	// 3. Select Unicode Go code and run "Send Selection to Agent Input".
	// Must automatically target Terminal 2 (Claude Code) and insert code block
	// directly into its input box without pressing Enter.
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

	// 4. Invoking Show Last Result must NOT re-send the payload to the agent.
	a.showLastPluginResult()
	if !strings.Contains(a.message, "Claude Code") {
		t.Fatalf("unexpected Show Last Result message: %q", a.message)
	}
	if strings.Contains(agentTab.session.VT.String(), "AGENT_BOX_2:") {
		t.Fatal("Show Last Result unexpectedly re-sent terminal payload")
	}

	// 5. Send Selection Reference (@file:L2) directly into the agent's input box.
	a.focus = "editor"
	a.execute("plugin.send-to-terminal/send-reference-to-agent")
	waitPluginUI(t, a, func() bool {
		return strings.Contains(agentTab.session.VT.String(), "AGENT_BOX_2:")
	})
	unwrapped := strings.ReplaceAll(strings.ReplaceAll(agentTab.session.VT.String(), "\r", ""), "\n", "")
	if !strings.Contains(unwrapped, "AGENT_BOX_2:@"+a.view().Doc.Path+":L2 |CR=False") {
		t.Fatalf("agent did not receive compact @file:L2 reference:\n%s", agentTab.session.VT.String())
	}

	// 6. Choose Terminal modal lists both terminals and delivers agentText when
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

	a.closeTerminals()
}
