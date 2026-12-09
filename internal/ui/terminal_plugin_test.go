package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/plugin"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
)

func mockAgentScript(dir, name, title, readyMarker string) (string, error) {
	agentPath := filepath.Join(dir, name)
	script := `#!/bin/sh
stty raw -echo
exec python3 -u -c '
import os, sys
sys.stdout.write("\033]0;` + title + `\007\033[?2004h` + readyMarker + `\r\n")
sys.stdout.flush()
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
	a.cfg.Shell = testShell()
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
	waitUpdates(t, a, func() bool {
		return strings.Contains(agentTab.session.VT.String(), "MOCK_AGENT_READY") &&
			agentTab.session.Title == "Claude Code" &&
			agentTab.session.BracketedPaste
	})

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
	waitUpdates(t, a, func() bool {
		return strings.Contains(customTab.session.VT.String(), "CUSTOM_BOT_READY") &&
			customTab.session.Title == "my-bot" &&
			customTab.session.BracketedPaste
	})
	inspDeadline := time.Now().Add(3 * time.Second)
	for {
		insp := customTab.session.Inspect(a.cfg.Shell)
		if insp.Title == "my-bot" && !strings.EqualFold(insp.Foreground, insp.Shell) {
			break
		}
		if time.Now().After(inspDeadline) {
			t.Fatalf("custom agent terminal did not settle before send-selection: %+v", insp)
		}
		time.Sleep(25 * time.Millisecond)
	}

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
	a.cfg.Shell = testShell()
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

func TestSendToTerminalToolbarButtonBesideFindAndSmartSend(t *testing.T) {
	a := examplePluginApp(t, "send-to-terminal")
	a.cfg.Shell = testShell()
	tty, ok := a.screen.Tty()
	if !ok {
		t.Fatal("expected mock tty")
	}
	mt := tty.(vt.MockTerm)
	mt.SetSize(vt.Coord{X: 120, Y: 34})
	a.screen.Sync()

	const sendCmdID = "plugin.send-to-terminal/send"
	topButton := func(cmd string) (button, bool) {
		a.draw()
		for _, b := range a.buttons {
			if b.Y == 0 && b.Command == cmd {
				return b, true
			}
		}
		return button{}, false
	}

	// Open a file while the plugin is still disabled: Find appears, Send must NOT appear yet.
	filePath := filepath.Join(a.root, "notes.go")
	writeOpenFixture(t, filePath, "package demo\nfunc hello() {}\n")
	if err := a.openFile(filePath, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := topButton("search.find"); !ok {
		t.Fatal("expected Find button when file is focused")
	}
	if _, ok := topButton(sendCmdID); ok {
		t.Fatal("Send toolbar button must not appear while plugin is disabled")
	}

	// Enable send-to-terminal plugin.
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	// With file focused in editor, Send appears directly beside Find on the top-right toolbar.
	a.focus = "editor"
	sendBtn, hasSend := topButton(sendCmdID)
	findBtn, hasFind := topButton("search.find")
	moreBtn, hasMore := topButton("app.commands")
	if !hasSend || !hasFind || !hasMore {
		t.Fatalf("expected Send, Find, and More buttons on row 0: send=%v find=%v more=%v buttons=%+v", hasSend, hasFind, hasMore, a.buttons)
	}
	if sendBtn.X+sendBtn.W >= findBtn.X || findBtn.X-(sendBtn.X+sendBtn.W) != 1 || findBtn.X+findBtn.W >= moreBtn.X {
		t.Fatalf("expected Send directly left of Find and Find left of More: send=%+v find=%+v more=%+v", sendBtn, findBtn, moreBtn)
	}
	if !strings.Contains(sendBtn.Hint, "Send to Terminal:") {
		t.Fatalf("unexpected Send toolbar hint: %q", sendBtn.Hint)
	}

	// Leaving editor focus hides Send alongside Find.
	for _, focus := range []string{"tree", "plugins", "terminal"} {
		a.focus = focus
		a.panelVisible = true
		if _, ok := topButton(sendCmdID); ok {
			t.Fatalf("Send button visible while focus=%q", focus)
		}
	}

	// Empty startup untitled buffer has neither Find nor Send.
	a.focus = "editor"
	a.closeDocument(a.view().Doc)
	if _, ok := topButton(sendCmdID); ok {
		t.Fatal("Send button visible in empty startup editor")
	}

	// Re-open the saved file (no text selected) and verify responsive layout across widths, icons, and themes.
	if err := a.openFile(filePath, false); err != nil {
		t.Fatal(err)
	}
	for _, iconMode := range []string{"auto", "nerd", "unicode", "ascii"} {
		a.cfg.ActivityIcons = iconMode
		for _, themeName := range []string{"sunbook", "github-light", "terminal-default"} {
			preset, ok := config.FindTheme(themeName)
			if !ok {
				t.Fatalf("missing theme %s", themeName)
			}
			a.applyTheme(preset.Theme)
			for _, width := range []int{120, 110, 80, 64, 60, 45, 24} {
				mt.SetSize(vt.Coord{X: vt.Col(width), Y: 32})
				a.screen.Sync()
				a.draw()
				assertButtonsValid(t, a, fmt.Sprintf("send-toolbar-%s-%s-%d", iconMode, themeName, width))
				if themeName == "terminal-default" {
					assertTerminalBackgrounds(t, a)
				}
				top := map[string]button{}
				for _, b := range a.buttons {
					if b.Y == 0 {
						top[b.Command] = b
					}
				}
				sb, fb := top[sendCmdID], top["search.find"]
				if fb.W == 0 {
					t.Fatalf("width %d (%s/%s): missing Find button: %+v", width, iconMode, themeName, top)
				}
				if width >= 45 {
					if sb.W == 0 || sb.X+sb.W+1 != fb.X {
						t.Fatalf("width %d (%s/%s): invalid Send/Find layout send=%+v find=%+v", width, iconMode, themeName, sb, fb)
					}
					for _, coreID := range []string{"file.open", "file.save"} {
						if top[coreID].W == 0 {
							t.Fatalf("width %d (%s/%s): plugin button starved core button %s: %+v", width, iconMode, themeName, coreID, top)
						}
					}
				} else {
					if sb.W != 0 {
						t.Fatalf("width %d (%s/%s): expected Send button to hide at ultra-narrow width so core controls fit, got %+v", width, iconMode, themeName, sb)
					}
					if top["file.open"].W == 0 {
						t.Fatalf("width %d (%s/%s): missing file.open button at ultra-narrow width: %+v", width, iconMode, themeName, top)
					}
				}
			}
		}
	}

	// Reset to wide layout and launch a mock Claude Code agent in Terminal 1.
	a.cfg.ActivityIcons = "nerd"
	mt.SetSize(vt.Coord{X: 120, Y: 34})
	a.screen.Sync()
	agentDir := t.TempDir()
	agentPath, err := mockAgentScript(agentDir, "claude", "Claude Code", "TOOLBAR_AGENT_READY")
	if err != nil {
		t.Fatal(err)
	}
	a.newTerminal()
	agentTab := a.terminalActive
	agentTab.session.Paste(agentPath + "\n")
	waitUpdates(t, a, func() bool { return strings.Contains(agentTab.session.VT.String(), "TOOLBAR_AGENT_READY") })

	// 1. Click Send with NO text selected -> delivers @file reference directly into agent input box.
	a.focus = "editor"
	a.view().Selections = []text.Selection{{Anchor: 0, Head: 0}}
	a.draw()
	clickCommand(t, a, sendCmdID)
	waitPluginUI(t, a, func() bool { return strings.Contains(agentTab.session.VT.String(), "AGENT_BOX_1:") })
	unwrapped := strings.ReplaceAll(strings.ReplaceAll(agentTab.session.VT.String(), "\r", ""), "\n", "")
	if !strings.Contains(unwrapped, "AGENT_BOX_1:@"+filePath+" |CR=False") {
		t.Fatalf("clicking Send without selection did not deliver @file reference:\n%s", agentTab.session.VT.String())
	}

	// 2. Click Send WITH text selected -> delivers formatted selection to agent input box.
	a.focus = "editor"
	src := a.view().Doc.Buffer.String()
	selStart := strings.Index(src, "func hello")
	a.view().Selections = []text.Selection{{Anchor: selStart, Head: len(src)}}
	a.draw()
	clickCommand(t, a, sendCmdID)
	waitPluginUI(t, a, func() bool { return strings.Contains(agentTab.session.VT.String(), "AGENT_BOX_2:") })
	unwrapped = strings.ReplaceAll(strings.ReplaceAll(agentTab.session.VT.String(), "\r", ""), "\n", "")
	_, box2, ok := strings.Cut(unwrapped, "AGENT_BOX_2:")
	if !ok || !strings.Contains(box2, "`"+filePath+":L2`") || !strings.Contains(box2, "func hello() {}") || !strings.Contains(box2, "|CR=False") {
		t.Fatalf("clicking Send with selection did not deliver formatted selection:\n%s", agentTab.session.VT.String())
	}

	// 3. Start plain shell in Terminal 2 and click Send without selection -> inserts shell file path without Enter.
	a.newTerminal()
	shellTab := a.terminalActive
	a.focus = "editor"
	a.view().Selections = []text.Selection{{Anchor: 0, Head: 0}}
	a.draw()
	clickCommand(t, a, sendCmdID)
	waitPluginUI(t, a, func() bool { return strings.Contains(a.message, "notes.go path") })
	if a.modal != nil {
		t.Fatalf("single-line shell path unexpectedly prompted confirmation: %+v", a.modal)
	}
	if a.terminalActive != shellTab || a.focus != "terminal" {
		t.Fatalf("expected active shell tab focused after clicking Send, active=%v focus=%q", a.terminalActive == shellTab, a.focus)
	}

	// Disabling the plugin removes the Send button from beside Find.
	a.focus = "editor"
	a.setPluginEnabled(a.pluginStatuses[0], false)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Disabled })
	if _, ok := topButton(sendCmdID); ok {
		t.Fatal("Send button remained visible after disabling plugin")
	}

	a.closeTerminals()
}

func TestEditorToolbarPluginButtonsCapPriorityAndNoLeftStarvation(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.CompactUI = false
	filePath := filepath.Join(a.root, "demo.go")
	writeOpenFixture(t, filePath, "package demo\n")
	if err := a.openFile(filePath, false); err != nil {
		t.Fatal(err)
	}
	a.focus = "editor"

	a.pluginStatuses = []plugin.Status{
		{
			State: plugin.Ready,
			Entry: plugin.Entry{Manifest: plugin.Manifest{
				ID:   "alpha",
				Name: "Alpha",
				Commands: []plugin.Command{
					{ID: "first", Title: "First Action", Toolbar: &plugin.ToolbarAction{Location: "editor", Label: "First Long Action", Icon: "send"}},
					{ID: "second", Title: "Second Action", Toolbar: &plugin.ToolbarAction{Location: "editor", Label: "Second Long Action", Icon: "play"}},
				},
			}},
		},
		{
			State: plugin.Ready,
			Entry: plugin.Entry{Manifest: plugin.Manifest{
				ID:   "beta",
				Name: "Beta",
				Commands: []plugin.Command{
					{ID: "third", Title: "Third Action", Toolbar: &plugin.ToolbarAction{Location: "editor", Label: "Third Long Action", Icon: "spark"}},
					{ID: "fourth", Title: "Fourth Action", Toolbar: &plugin.ToolbarAction{Location: "editor", Label: "Fourth Action", Icon: "code"}},
				},
			}},
		},
		{
			State: plugin.Ready,
			Entry: plugin.Entry{Manifest: plugin.Manifest{
				ID:   "gamma",
				Name: "Gamma",
				Commands: []plugin.Command{
					{ID: "zwsp", Title: "Invisible", Toolbar: &plugin.ToolbarAction{Location: "editor", Label: "\u200b", Icon: "file"}},
				},
			}},
		},
	}

	row0Buttons := func(width int) (map[string]button, []string) {
		t.Helper()
		mt.SetSize(vt.Coord{X: vt.Col(width), Y: 32})
		a.screen.Sync()
		a.draw()
		assertButtonsValid(t, a, fmt.Sprintf("multi-plugin-toolbar-%d", width))
		byID := map[string]button{}
		var pluginOrder []string
		for _, b := range a.buttons {
			if b.Y != 0 {
				continue
			}
			byID[b.Command] = b
			if strings.HasPrefix(b.Command, "plugin.") {
				pluginOrder = append(pluginOrder, b.Command)
			}
		}
		return byID, pluginOrder
	}

	// 1. Wide layout: host caps at 3 buttons in forward order, keeping all built-in left buttons intact.
	byID, order := row0Buttons(160)
	wantThree := []string{"plugin.alpha/first", "plugin.alpha/second", "plugin.beta/third"}
	if strings.Join(order, ",") != strings.Join(wantThree, ",") {
		t.Fatalf("width 160 plugin buttons = %v, want %v", order, wantThree)
	}
	if _, hasFourth := byID["plugin.beta/fourth"]; hasFourth {
		t.Fatal("host exceeded 3-button cap for editor toolbar plugin buttons")
	}
	for _, builtIn := range []string{"file.open", "file.save", "edit.undo", "edit.redo", "view.split", "view.showTerminal", "plugins.run", "search.find"} {
		if byID[builtIn].W == 0 {
			t.Fatalf("width 160 missing built-in toolbar button %s", builtIn)
		}
	}
	if byID["plugin.beta/third"].X+byID["plugin.beta/third"].W+1 != byID["search.find"].X {
		t.Fatalf("expected last plugin button directly left of Find: %+v vs %+v", byID["plugin.beta/third"], byID["search.find"])
	}

	// 2. Standard 80-col layout: long plugin labels must fold to compact icons rather than wiping out left actions.
	byID, order = row0Buttons(80)
	if strings.Join(order, ",") != strings.Join(wantThree, ",") {
		t.Fatalf("width 80 plugin buttons = %v, want %v", order, wantThree)
	}
	for _, builtIn := range []string{"file.open", "file.save", "edit.undo", "edit.redo", "view.split", "view.showTerminal"} {
		if byID[builtIn].W == 0 {
			t.Fatalf("width 80 built-in button %s starved by plugin toolbar buttons: %+v", builtIn, byID)
		}
	}

	// 3. Narrow 41-col layout: core buttons stay protected and higher-priority (earlier) plugin buttons survive truncation.
	byID, order = row0Buttons(41)
	for _, coreID := range []string{"file.open", "file.save"} {
		if byID[coreID].W == 0 {
			t.Fatalf("width 41 core button %s starved by plugin toolbar buttons: %+v", coreID, byID)
		}
	}
	wantTwo := []string{"plugin.alpha/first", "plugin.alpha/second"}
	if strings.Join(order, ",") != strings.Join(wantTwo, ",") {
		t.Fatalf("width 41 expected forward-priority truncation to %v, got %v", wantTwo, order)
	}

	// 4. Tight 31-col layout: only 1 plugin button fits -> must be the first (highest-priority) button.
	byID, order = row0Buttons(31)
	for _, coreID := range []string{"file.open", "file.save"} {
		if byID[coreID].W == 0 {
			t.Fatalf("width 31 core button %s starved by plugin toolbar buttons: %+v", coreID, byID)
		}
	}
	if strings.Join(order, ",") != "plugin.alpha/first" {
		t.Fatalf("width 31 expected highest-priority button [plugin.alpha/first], got %v", order)
	}

	// 5. Ultra-narrow 24-col layout: plugin buttons hide gracefully while core Open + Find/More/Help remain.
	byID, order = row0Buttons(24)
	if len(order) != 0 {
		t.Fatalf("width 24 expected plugin buttons hidden, got %v", order)
	}
	for _, keep := range []string{"file.open", "search.find", "app.commands", "app.help"} {
		if byID[keep].W == 0 {
			t.Fatalf("width 24 missing button %s", keep)
		}
	}

	// 6. Zero-width label alone must never render an invisible button.
	a.pluginStatuses = a.pluginStatuses[2:]
	_, order = row0Buttons(120)
	if len(order) != 0 {
		t.Fatalf("expected zero-width toolbar label skipped, got %v", order)
	}
}

func TestPayloadForTargetResolvesAgentShellTextsAndShellErrors(t *testing.T) {
	act := &plugin.TerminalAction{
		Text:      "default-payload ",
		AgentText: "@agent-ref ",
		ShellTexts: map[string]string{
			"powershell": `'C:\My Name\a.go' `,
			"posix":      `'/c/My Name/a.go' `,
		},
		ShellErrors: map[string]string{
			"cmd": "cannot quote % for cmd.exe",
		},
	}
	if got, errMsg := payloadForTarget("cmd.exe", true, act); got != "@agent-ref " || errMsg != "" {
		t.Fatalf("agent target = (%q, %q), want (@agent-ref, empty)", got, errMsg)
	}
	if got, errMsg := payloadForTarget(`C:\Program Files\PowerShell\7\pwsh.exe`, false, act); got != `'C:\My Name\a.go' ` || errMsg != "" {
		t.Fatalf("pwsh target = (%q, %q), want PowerShell quoted path", got, errMsg)
	}
	if got, errMsg := payloadForTarget("powershell.exe", false, act); got != `'C:\My Name\a.go' ` || errMsg != "" {
		t.Fatalf("powershell target = (%q, %q), want PowerShell quoted path", got, errMsg)
	}
	if got, errMsg := payloadForTarget("/bin/-zsh", false, act); got != `'/c/My Name/a.go' ` || errMsg != "" {
		t.Fatalf("posix target = (%q, %q), want POSIX quoted path", got, errMsg)
	}
	if got, errMsg := payloadForTarget(`C:\Windows\System32\cmd.exe`, false, act); got != "" || errMsg != "cannot quote % for cmd.exe" {
		t.Fatalf("cmd target = (%q, %q), want cmd refusal error", got, errMsg)
	}
	if got, errMsg := payloadForTarget("conhost.exe", false, act); got != "default-payload " || errMsg != "" {
		t.Fatalf("unknown shell target = (%q, %q), want default fallback", got, errMsg)
	}
	if got, errMsg := payloadForTarget("", false, nil); got != "" || errMsg != "" {
		t.Fatalf("nil action = (%q, %q), want empty", got, errMsg)
	}

	// confirmStartAndDeliver uses a.effectiveShell() for ShellTexts / ShellErrors.
	appCmd := newConfiguredTestApp(t, config.Default(), "")
	appCmd.cfg.Shell = `C:\Windows\System32\cmd.exe`
	out := &pluginOutcome{name: "Send to Terminal"}
	appCmd.confirmStartAndDeliver(act, out, false, "editor")
	if len(appCmd.terminals) != 0 || appCmd.modal != nil || !strings.Contains(appCmd.message, "cannot quote % for cmd.exe") {
		t.Fatalf("expected cmd.exe ShellErrors refusal without opening modal/terminal, got terminals=%d modal=%v message=%q", len(appCmd.terminals), appCmd.modal, appCmd.message)
	}

	appPwsh := newConfiguredTestApp(t, config.Default(), "")
	appPwsh.cfg.Shell = `C:\Program Files\PowerShell\7\pwsh.exe`
	appPwsh.confirmStartAndDeliver(act, out, false, "editor")
	if appPwsh.modal == nil {
		t.Fatal("expected confirmation modal for new pwsh terminal")
	}
	joinedBody := strings.Join(appPwsh.modal.Body, "\n")
	if !strings.Contains(joinedBody, `'C:\My Name\a.go'`) {
		t.Fatalf("expected new pwsh terminal preview to use PowerShell ShellTexts, got:\n%s", joinedBody)
	}

	// choosePluginTerminal previews the active/first compatible candidate's shell
	// payload with a per-target note and marks "+ Start New Terminal" when
	// a.effectiveShell() hits ShellErrors.
	actChooser := &plugin.TerminalAction{
		Text:          "generic-fallback ",
		AgentText:     "@agent-ref ",
		StartIfNeeded: true,
		ShellTexts: map[string]string{
			"posix":      `'/c/My Name/a.go' `,
			"powershell": `'C:\My Name\a.go' `,
		},
		ShellErrors: map[string]string{
			"cmd": "cannot quote % for cmd.exe",
		},
	}
	appChooser := newConfiguredTestApp(t, config.Default(), "")
	appChooser.cfg.Shell = `C:\Windows\System32\cmd.exe`
	bashTab := &terminalTab{id: 1}
	cmdTab := &terminalTab{id: 2}
	appChooser.terminalActive = bashTab
	appChooser.choosePluginTerminal([]runningTerminal{
		{tab: cmdTab, info: terminal.Inspection{Shell: "cmd.exe", Foreground: "cmd.exe"}},
		{tab: bashTab, info: terminal.Inspection{Shell: "bash.exe", Foreground: "bash.exe"}},
	}, actChooser, out, "", "editor")
	if appChooser.modal == nil {
		t.Fatal("expected chooser modal")
	}
	chooserBody := strings.Join(appChooser.modal.Body, "\n")
	if !strings.Contains(chooserBody, `'/c/My Name/a.go'`) || !strings.Contains(chooserBody, "quoted per target shell") {
		t.Fatalf("expected chooser preview to show active bash ShellTexts and per-shell note, got:\n%s", chooserBody)
	}
	foundNewUnsupported := false
	foundCmdUnsupported := false
	for _, it := range appChooser.modal.Items {
		if it.Label == "+ Start New Terminal" && strings.Contains(it.Detail, "unsupported path for shell") {
			foundNewUnsupported = true
		}
		if strings.HasPrefix(it.Label, "2 ·") && strings.Contains(it.Detail, "unsupported path for shell") {
			foundCmdUnsupported = true
		}
	}
	if !foundNewUnsupported || !foundCmdUnsupported {
		t.Fatalf("expected unsupported marker on cmd entry and + Start New Terminal, items=%+v", appChooser.modal.Items)
	}
}
