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

func TestWindowsShellPathQuotingAndLanguageDetection(t *testing.T) {
	p := newPlugin()
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"terminal.write.v1", "workspace.context.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name      string
		path      string
		shell     string
		workspace *sunbookplugin.WorkspaceContext
		wantText  string
	}{
		{
			name:     "cmd_clean_windows_path",
			path:     `C:\Users\alice\main.go`,
			shell:    "cmd.exe",
			wantText: `C:\Users\alice\main.go `,
		},
		{
			name:     "cmd_spaced_windows_path",
			path:     `C:\Users\My Name\main.go`,
			shell:    "cmd.exe",
			wantText: `"C:\Users\My Name\main.go" `,
		},
		{
			name:     "pwsh_clean_windows_path",
			path:     `C:\Users\alice\script.ps1`,
			shell:    "pwsh.exe",
			wantText: `C:\Users\alice\script.ps1 `,
		},
		{
			name:     "pwsh_spaced_and_single_quote_path",
			path:     `C:\Users\O'Brien\my script.ps1`,
			shell:    "powershell.exe",
			wantText: `'C:\Users\O''Brien\my script.ps1' `,
		},
		{
			name:     "pwsh_typographic_single_quotes_escaped",
			path:     "C:\\Users\\a\u2019; calc; \u2018\u201a\u201bb.ps1",
			shell:    "pwsh.exe",
			wantText: "'C:\\Users\\a\u2019\u2019; calc; \u2018\u2018\u201a\u201a\u201b\u201bb.ps1' ",
		},
		{
			name:     "git_bash_on_windows_uses_posix_quoting",
			path:     `/c/Users/My Name/main.go`,
			shell:    "bash.exe",
			wantText: `'/c/Users/My Name/main.go' `,
		},
		{
			name:      "no_terminal_uses_windows_workspace_os",
			path:      `C:\Users\My Name\app.cs`,
			workspace: &sunbookplugin.WorkspaceContext{OS: "windows", Arch: "amd64"},
			wantText:  `"C:\Users\My Name\app.cs" `,
		},
		{
			name:      "unknown_windows_shell_non_ascii_chinese_path_uses_double_quotes",
			path:      `C:\用户\文档\a b.txt`,
			shell:     "conhost.exe",
			workspace: &sunbookplugin.WorkspaceContext{OS: "windows", Arch: "amd64"},
			wantText:  `"C:\用户\文档\a b.txt" `,
		},
		{
			name:      "unknown_windows_shell_smart_double_quotes_uses_powershell_quote",
			path:      "C:\\Users\\a\u201c; calc; \u201db.ps1",
			workspace: &sunbookplugin.WorkspaceContext{OS: "windows", Arch: "amd64"},
			wantText:  "'C:\\Users\\a\u201c; calc; \u201db.ps1' ",
		},
		{
			name:      "unknown_windows_shell_low_double_quote_uses_powershell_quote",
			path:      "C:\\Users\\a\u201eb.ps1",
			workspace: &sunbookplugin.WorkspaceContext{OS: "windows", Arch: "amd64"},
			wantText:  "'C:\\Users\\a\u201eb.ps1' ",
		},
		{
			name:      "unknown_windows_shell_dollar_and_percent_uses_powershell_quote",
			path:      `C:\Users\$env\100%dev\app.ps1`,
			workspace: &sunbookplugin.WorkspaceContext{OS: "windows", Arch: "amd64"},
			wantText:  `'C:\Users\$env\100%dev\app.ps1' `,
		},
		{
			name:      "remote_linux_workspace_uses_posix_quoting",
			path:      `/srv/my app/main.go`,
			workspace: &sunbookplugin.WorkspaceContext{IsRemote: true, OS: "linux", Arch: "amd64"},
			wantText:  `'/srv/my app/main.go' `,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]any{
				"command":  "send",
				"document": sunbookplugin.Document{Path: tc.path, Text: "x\n"},
			}
			if tc.shell != "" {
				payload["terminals"] = []sunbookplugin.TerminalInfo{{ID: 1, Active: true, Shell: tc.shell, Foreground: tc.shell}}
			}
			if tc.workspace != nil {
				payload["workspace"] = tc.workspace
			}
			res, err := execSend(t, p, payload)
			if err != nil || res.Terminal == nil || res.Terminal.Text != tc.wantText {
				t.Fatalf("got (%+v, %v), want Terminal.Text=%q", res, err, tc.wantText)
			}
		})
	}

	// cmd.exe must refuse paths with % or ! so variable expansion cannot occur.
	for _, badPath := range []string{`C:\Users\%COMSPEC%\run.txt`, `C:\Users\wow!\run.txt`} {
		_, err := execSend(t, p, map[string]any{
			"command":   "send",
			"document":  sunbookplugin.Document{Path: badPath, Text: "x\n"},
			"terminals": []sunbookplugin.TerminalInfo{{ID: 1, Active: true, Shell: "cmd.exe", Foreground: "cmd.exe"}},
		})
		if err == nil || !strings.Contains(err.Message, "cmd.exe") {
			t.Fatalf("cmd.exe path %q: expected cmd.exe refusal error, got %v", badPath, err)
		}
	}

	if got := inferLanguage(`C:\scripts\deploy.ps1`); got != "powershell" {
		t.Fatalf("inferLanguage(.ps1) = %q, want powershell", got)
	}
	if got := inferLanguage(`C:\scripts\build.cmd`); got != "bat" {
		t.Fatalf("inferLanguage(.cmd) = %q, want bat", got)
	}
	if got := inferLanguage(`C:\src\Program.cs`); got != "csharp" {
		t.Fatalf("inferLanguage(.cs) = %q, want csharp", got)
	}
	if got := baseNameAnySep(`C:\Users\dev\Makefile`); got != "Makefile" {
		t.Fatalf("baseNameAnySep = %q, want Makefile", got)
	}
}

func TestChooserPerTerminalQuotingAndExeAgentPatterns(t *testing.T) {
	p := newPlugin()
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"terminal.write.v1", "workspace.context.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	// Mixed shells (pwsh.exe, cmd.exe, bash.exe) + an agent terminal produce
	// per-terminal shell-quoted payloads for both strategy=ask and forceChoose.
	doc := sunbookplugin.Document{Path: `C:\Users\O'Brien\app.go`, Text: "package main\n"}
	mixedTerminals := []sunbookplugin.TerminalInfo{
		{ID: 1, Active: true, Shell: "pwsh.exe", Foreground: "pwsh.exe"},
		{ID: 2, Active: false, Shell: "cmd.exe", Foreground: "cmd.exe"},
		{ID: 3, Active: false, Shell: "bash.exe", Foreground: "bash.exe"},
		{ID: 4, Active: false, Agent: "claude", AgentName: "Claude Code"},
	}

	assertMixedChooser := func(t *testing.T, res sunbookplugin.Result) {
		t.Helper()
		if res.Terminal == nil || !res.Terminal.ChooseTarget {
			t.Fatalf("expected ChooseTarget=true, got %+v", res.Terminal)
		}
		if res.Terminal.Text != `"C:\Users\O'Brien\app.go" ` {
			t.Fatalf("default fallback Text = %q, want OS-default Windows double-quoted path", res.Terminal.Text)
		}
		if got := res.Terminal.ShellTexts["powershell"]; got != `'C:\Users\O''Brien\app.go' ` {
			t.Fatalf("pwsh shell text = %q", got)
		}
		if got := res.Terminal.ShellTexts["cmd"]; got != `"C:\Users\O'Brien\app.go" ` {
			t.Fatalf("cmd shell text = %q", got)
		}
		if got := res.Terminal.ShellTexts["posix"]; got != `'C:\Users\O'"'"'Brien\app.go' ` {
			t.Fatalf("posix shell text = %q", got)
		}
		if len(res.Terminal.ShellErrors) != 0 {
			t.Fatalf("unexpected ShellErrors: %+v", res.Terminal.ShellErrors)
		}
		if res.Terminal.AgentText != `@C:\Users\O'Brien\app.go ` {
			t.Fatalf("AgentText = %q", res.Terminal.AgentText)
		}
	}

	t.Run("strategy_ask", func(t *testing.T) {
		res, err := execSend(t, p, map[string]any{
			"command":   "send",
			"document":  doc,
			"terminals": mixedTerminals,
			"workspace": &sunbookplugin.WorkspaceContext{OS: "windows", Arch: "amd64"},
			"settings":  map[string]any{"target-strategy": "ask"},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertMixedChooser(t, res)
	})

	t.Run("force_choose", func(t *testing.T) {
		res, err := deliverPayloads(&sunbookplugin.CallContext{
			Capabilities: map[string]bool{"terminal.write.v1": true},
			Terminals:    mixedTerminals,
		}, deliverOpts{
			buildTerminalPayload: func(target *sunbookplugin.TerminalInfo) (string, error) {
				shell := ""
				if target != nil {
					shell = target.Shell
				}
				q, err := quotePathForShell(doc.Path, shell, "windows")
				if err != nil {
					return "", err
				}
				return q + " ", nil
			},
			buildAgentPayload: func() (string, error) {
				return "@" + doc.Path + " ", nil
			},
			cfg:         sendConfig{strategy: "auto", focus: true},
			forceChoose: true,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertMixedChooser(t, res)
	})

	// Path containing '%' or '!' with an open cmd.exe terminal must NOT fail the
	// chooser for pwsh/bash/agent targets; cmd refusal is deferred to ShellErrors["cmd"].
	t.Run("chooser_with_cmd_and_percent_path_succeeds_for_other_targets", func(t *testing.T) {
		pctDoc := sunbookplugin.Document{Path: `C:\Users\100%\%USERPROFILE%\app.go`, Text: "package main\n"}
		res, err := execSend(t, p, map[string]any{
			"command":   "send",
			"document":  pctDoc,
			"terminals": mixedTerminals,
			"workspace": &sunbookplugin.WorkspaceContext{OS: "windows", Arch: "amd64"},
			"settings":  map[string]any{"target-strategy": "ask"},
		})
		if err != nil {
			t.Fatalf("chooser should not fail upfront when cmd.exe is one of multiple terminals: %v", err)
		}
		if res.Terminal == nil || !res.Terminal.ChooseTarget {
			t.Fatalf("expected chooser terminal action, got %+v", res.Terminal)
		}
		if got := res.Terminal.ShellTexts["powershell"]; got != `'C:\Users\100%\%USERPROFILE%\app.go' ` {
			t.Fatalf("pwsh shell text = %q", got)
		}
		if got := res.Terminal.ShellTexts["posix"]; got != `'C:\Users\100%\%USERPROFILE%\app.go' ` {
			t.Fatalf("posix shell text = %q", got)
		}
		if _, hasCmdText := res.Terminal.ShellTexts["cmd"]; hasCmdText {
			t.Fatalf("cmd should not have a ShellTexts entry for %% path: %+v", res.Terminal.ShellTexts)
		}
		if !strings.Contains(res.Terminal.ShellErrors["cmd"], "cmd.exe") {
			t.Fatalf("expected cmd.exe refusal in ShellErrors[cmd], got %+v", res.Terminal.ShellErrors)
		}
		if res.Terminal.AgentText != `@C:\Users\100%\%USERPROFILE%\app.go ` {
			t.Fatalf("AgentText = %q", res.Terminal.AgentText)
		}
	})

	// Zero-running-terminal StartIfNeeded also populates ShellTexts so the newly
	// started terminal uses the configured effectiveShell quoting.
	t.Run("no_terminals_start_if_needed_populates_shell_texts", func(t *testing.T) {
		res, err := execSend(t, p, map[string]any{
			"command":   "send",
			"document":  doc,
			"workspace": &sunbookplugin.WorkspaceContext{OS: "windows", Arch: "amd64"},
		})
		if err != nil || res.Terminal == nil || !res.Terminal.StartIfNeeded {
			t.Fatalf("unexpected start-if-needed result: %+v err=%v", res, err)
		}
		if res.Terminal.ShellTexts["powershell"] != `'C:\Users\O''Brien\app.go' ` || res.Terminal.ShellTexts["cmd"] != `"C:\Users\O'Brien\app.go" ` || res.Terminal.ShellTexts["posix"] != `'C:\Users\O'"'"'Brien\app.go' ` {
			t.Fatalf("unexpected ShellTexts on StartIfNeeded: %+v", res.Terminal.ShellTexts)
		}
	})

	// Code selections (shell-independent payloads) omit ShellTexts/ShellErrors to stay compact.
	selDoc := sunbookplugin.Document{
		Path:       `C:\Users\O'Brien\app.go`,
		Text:       "package main\nfunc hi() {}\n",
		Selections: []sunbookplugin.Position{{Anchor: 0, Head: 12}},
	}
	sameRes, err := execSend(t, p, map[string]any{
		"command":  "send",
		"document": selDoc,
		"terminals": []sunbookplugin.TerminalInfo{
			{ID: 1, Active: true, Shell: "pwsh.exe", Foreground: "pwsh.exe"},
			{ID: 2, Active: false, Shell: "cmd.exe", Foreground: "cmd.exe"},
		},
		"settings": map[string]any{"target-strategy": "ask"},
	})
	if err != nil || sameRes.Terminal == nil || !sameRes.Terminal.ChooseTarget || len(sameRes.Terminal.ShellTexts) != 0 || len(sameRes.Terminal.ShellErrors) != 0 {
		t.Fatalf("expected empty ShellTexts/ShellErrors for shell-independent selection payload, got %+v err=%v", sameRes, err)
	}

	// Custom agent-patterns with .exe suffix match both suffixed and unsuffixed foreground names.
	for _, tc := range []struct {
		name    string
		pattern string
		fg      string
	}{
		{name: "exe_pattern_matches_exe_fg", pattern: "my-bot.exe", fg: "my-bot.exe"},
		{name: "exe_pattern_matches_plain_fg", pattern: "my-bot.exe", fg: "my-bot"},
		{name: "plain_pattern_matches_exe_fg", pattern: "my-bot", fg: "my-bot.exe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := execSend(t, p, map[string]any{
				"command":  "send-to-agent",
				"document": sunbookplugin.Document{Path: `C:\repo\main.go`, Text: "x\n", Selections: []sunbookplugin.Position{{Anchor: 0, Head: 1}}},
				"terminals": []sunbookplugin.TerminalInfo{
					{ID: 1, Active: true, Shell: "pwsh.exe", Foreground: "pwsh.exe"},
					{ID: 7, Active: false, Shell: "pwsh.exe", Foreground: tc.fg},
				},
				"settings": map[string]any{"agent-patterns": tc.pattern},
			})
			if err != nil || res.Terminal == nil || res.Terminal.TerminalID != 7 {
				t.Fatalf("pattern=%q fg=%q: got res=%+v err=%v, want TerminalID=7", tc.pattern, tc.fg, res, err)
			}
		})
	}
}
