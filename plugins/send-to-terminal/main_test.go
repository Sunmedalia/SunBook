package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

func execSend(t *testing.T, p *sunbookplugin.Plugin, payload map[string]any) (sunbookplugin.Result, *sunbookplugin.Error) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	res, rpcErr := p.Dispatch("execute", raw)
	if rpcErr != nil {
		return sunbookplugin.Result{}, rpcErr
	}
	return res.(sunbookplugin.Result), nil
}

func TestSendToAgentAndShellFormatting(t *testing.T) {
	p := newPlugin()
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"terminal.write.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	doc := sunbookplugin.Document{
		Path:       "/repo/main.go",
		Version:    3,
		Text:       "package main\nfunc hi() {\n\t// ```tick```\n}\n",
		Selections: []sunbookplugin.Position{{Anchor: 13, Head: 39}},
	}
	agentTerm := sunbookplugin.TerminalInfo{ID: 2, Active: true, Agent: "claude", AgentName: "Claude Code"}
	shellTerm := sunbookplugin.TerminalInfo{ID: 1, Active: true, Shell: "zsh", Foreground: "zsh"}

	res, err := execSend(t, p, map[string]any{
		"command":   "send",
		"document":  doc,
		"terminals": []sunbookplugin.TerminalInfo{agentTerm},
	})
	if err != nil || res.Terminal == nil || res.Terminal.TerminalID != 2 || res.Terminal.TargetMode != "agent" {
		t.Fatalf("unexpected agent send result: %+v err=%v", res, err)
	}
	// Backtick fence should auto-expand to 4 backticks because content contains ```.
	if !strings.Contains(res.Terminal.Text, "````go") || !strings.Contains(res.Terminal.Text, "`/repo/main.go:L2-L3`") {
		t.Fatalf("unexpected agent code-block payload:\n%s", res.Terminal.Text)
	}

	// Reference command formats @file:L2-L3.
	refRes, err := execSend(t, p, map[string]any{
		"command":   "send-reference-to-agent",
		"document":  doc,
		"terminals": []sunbookplugin.TerminalInfo{agentTerm},
	})
	if err != nil || refRes.Terminal == nil || refRes.Terminal.Text != "@/repo/main.go:L2-L3 " {
		t.Fatalf("unexpected reference result: %+v err=%v", refRes, err)
	}

	// Empty selection on `send` falls back to sending file path (shlex quoted for shell).
	noSelDoc := sunbookplugin.Document{Path: "/repo/my file.go", Text: "package main\n"}
	pathRes, err := execSend(t, p, map[string]any{
		"command":   "send",
		"document":  noSelDoc,
		"terminals": []sunbookplugin.TerminalInfo{shellTerm},
	})
	if err != nil || pathRes.Terminal == nil || pathRes.Terminal.Text != "'/repo/my file.go' " {
		t.Fatalf("unexpected shell path quote result: %+v err=%v", pathRes, err)
	}

	// Custom agent pattern detects non-builtin agent process.
	customTerm := sunbookplugin.TerminalInfo{ID: 5, Active: false, Shell: "zsh", Foreground: "my-bot"}
	customRes, err := execSend(t, p, map[string]any{
		"command":   "send-to-agent",
		"document":  doc,
		"terminals": []sunbookplugin.TerminalInfo{shellTerm, customTerm},
		"settings":  map[string]any{"agent-patterns": "my-bot"},
	})
	if err != nil || customRes.Terminal == nil || customRes.Terminal.TerminalID != 5 {
		t.Fatalf("custom agent pattern failed: %+v err=%v", customRes, err)
	}
}
