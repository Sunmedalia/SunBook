package terminal

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestDetectAgentProcessesAndFalsePositives(t *testing.T) {
	cases := []struct {
		name      string
		shellPID  int
		fgPGID    int
		procs     []ProcessInfo
		title     string
		wantAgent string
		wantName  string
		wantFG    string
	}{
		{
			name:     "idle shell ignores stale agent OSC title",
			shellPID: 100,
			fgPGID:   100,
			procs:    []ProcessInfo{{PID: 100, PGID: 100, Args: []string{"-zsh"}}},
			title:    "✳ Claude Code",
			wantFG:   "zsh",
		},
		{
			name:      "direct claude binary",
			shellPID:  100,
			fgPGID:    200,
			procs:     []ProcessInfo{{PID: 200, PGID: 200, ExecPath: "/opt/homebrew/bin/claude", Args: []string{"claude"}}},
			wantAgent: "claude",
			wantName:  "Claude Code",
			wantFG:    "claude",
		},
		{
			name:     "node wrapped claude-code package",
			shellPID: 100,
			fgPGID:   201,
			procs: []ProcessInfo{{
				PID:      201,
				PGID:     201,
				ExecPath: "/opt/homebrew/bin/node",
				Args:     []string{"node", "/opt/homebrew/lib/node_modules/@anthropic-ai/claude-code/cli.js"},
			}},
			wantAgent: "claude",
			wantName:  "Claude Code",
			wantFG:    "claude",
		},
		{
			name:     "npx wrapped openai codex with version",
			shellPID: 100,
			fgPGID:   202,
			procs: []ProcessInfo{{
				PID:  202,
				PGID: 202,
				Args: []string{"npx", "-y", "@openai/codex@latest"},
			}},
			wantAgent: "codex",
			wantName:  "Codex",
			wantFG:    "codex",
		},
		{
			name:     "python module aider via env",
			shellPID: 100,
			fgPGID:   203,
			procs: []ProcessInfo{{
				PID:  203,
				PGID: 203,
				Args: []string{"env", "OPENAI_API_KEY=x", "python3", "-m", "aider"},
			}},
			wantAgent: "aider",
			wantName:  "Aider",
			wantFG:    "aider",
		},
		{
			name:     "gemini cli via bun",
			shellPID: 100,
			fgPGID:   204,
			procs: []ProcessInfo{{
				PID:  204,
				PGID: 204,
				Args: []string{"bun", "/Users/dev/.bun/install/global/node_modules/@google/gemini-cli/dist/index.js"},
			}},
			wantAgent: "gemini",
			wantName:  "Gemini CLI",
			wantFG:    "gemini",
		},
		{
			name:     "opencode direct",
			shellPID: 100,
			fgPGID:   205,
			procs: []ProcessInfo{{
				PID:  205,
				PGID: 205,
				Args: []string{"opencode", "."},
			}},
			wantAgent: "opencode",
			wantName:  "OpenCode",
			wantFG:    "opencode",
		},
		{
			name:     "child process detected via OSC title",
			shellPID: 100,
			fgPGID:   206,
			procs: []ProcessInfo{{
				PID:  206,
				PGID: 206,
				Args: []string{"node", "/tmp/custom-launcher.js"},
			}},
			title:     "✳ Claude Code · SunBook",
			wantAgent: "claude",
			wantName:  "Claude Code",
			wantFG:    "node",
		},
		{
			name:     "vim editing claude.md is NOT an agent even with matching OSC title",
			shellPID: 100,
			fgPGID:   207,
			procs: []ProcessInfo{{
				PID:  207,
				PGID: 207,
				Args: []string{"vim", "claude.md"},
			}},
			title:     "claude.md - VIM",
			wantAgent: "",
			wantFG:    "vim",
		},
		{
			name:     "python script taking codex as user arg is NOT an agent",
			shellPID: 100,
			fgPGID:   208,
			procs: []ProcessInfo{{
				PID:  208,
				PGID: 208,
				Args: []string{"python3", "/tmp/analyze.py", "--model", "codex"},
			}},
			wantAgent: "",
			wantFG:    "python3",
		},
		{
			name:     "python -c snippet mentioning claude is NOT an agent",
			shellPID: 100,
			fgPGID:   209,
			procs: []ProcessInfo{{
				PID:  209,
				PGID: 209,
				Args: []string{"python3", "-c", "print('claude')"},
			}},
			wantAgent: "",
			wantFG:    "python3",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fg, agentID, agentName := DetectAgent(tc.shellPID, tc.fgPGID, tc.procs, tc.title, "/bin/zsh")
			if agentID != tc.wantAgent {
				t.Fatalf("agent = %q, want %q", agentID, tc.wantAgent)
			}
			if agentName != tc.wantName {
				t.Fatalf("agentName = %q, want %q", agentName, tc.wantName)
			}
			if fg != tc.wantFG {
				t.Fatalf("foreground = %q, want %q", fg, tc.wantFG)
			}
		})
	}
}

func TestSanitizeInputStripsEscapeAndControlsPreservesUnicode(t *testing.T) {
	in := "hello\r\n\x1b[201~evil\x1b[31m\x00\x03中文👩‍💻\tline2\r"
	got := SanitizeInput(in)
	want := "hello\nevil[31m中文👩‍💻\tline2\n"
	if got != want {
		t.Fatalf("SanitizeInput = %q, want %q", got, want)
	}
	if nested := stripBracketedPasteMarkers("\x1b\x1b[201~[201~safe\x1b\x1b[200~[200~"); nested != "safe" {
		t.Fatalf("stripBracketedPasteMarkers did not strip nested markers: %q", nested)
	}
}

func TestParseLinuxStatPGRP(t *testing.T) {
	ppid, pgrp, ok := parseLinuxStatPGRP([]byte("4321 (my (weird) proc) S 1000 4300 1000 34816 4300"))
	if !ok || ppid != 1000 || pgrp != 4300 {
		t.Fatalf("parseLinuxStatPGRP = (%d, %d, %v), want (1000, 4300, true)", ppid, pgrp, ok)
	}
	ppid, pgrp, sid, ok := parseLinuxStatIDs([]byte("4321 (my (weird) proc) S 1000 4300 1000 34816 4300"))
	if !ok || ppid != 1000 || pgrp != 4300 || sid != 1000 {
		t.Fatalf("parseLinuxStatIDs = (%d, %d, %d, %v), want (1000, 4300, 1000, true)", ppid, pgrp, sid, ok)
	}
	if _, _, ok := parseLinuxStatPGRP([]byte("malformed")); ok {
		t.Fatal("expected malformed stat to fail")
	}
}

func TestSendInputRejectsUnbracketedMultilineAndExitsLoopOnShellExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh PTY test")
	}
	exited := make(chan error, 1)
	s, err := Start("/bin/sh", t.TempDir(), 80, 12, func([]byte) {}, func(e error) { exited <- e })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Without bracketed paste (?2004), multi-line input with Submit=false must fail closed.
	err = s.SendInput("echo line1\necho line2", InputOptions{Sanitize: true, Submit: false})
	if !errors.Is(err, ErrUnbracketedMultiline) {
		t.Fatalf("expected ErrUnbracketedMultiline, got %v", err)
	}
	// Single-line (even with trailing newline) is trimmed and allowed.
	if err := s.SendInput("echo safe\n", InputOptions{Sanitize: true, Submit: false}); err != nil {
		t.Fatalf("expected single-line input to succeed, got %v", err)
	}

	// Exiting the shell must cause runSendLoop to exit promptly even before Close().
	if err := s.SendInput("; exit", InputOptions{Sanitize: true, Submit: true}); err != nil {
		t.Fatalf("submit exit failed: %v", err)
	}
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("shell did not exit")
	}
	select {
	case <-s.sendDone:
	case <-time.After(2 * time.Second):
		t.Fatal("runSendLoop did not exit after shell exited")
	}
	if err := s.SendInput("echo after", InputOptions{Sanitize: true, Submit: false}); err == nil {
		t.Fatal("expected SendInput to fail after session exited")
	}
}

func TestPTYBracketedPasteSanitizedSendInputAndAgentInspection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh PTY test")
	}
	dir := t.TempDir()
	// Create an executable mock agent named "claude" that enables bracketed paste
	// (?2004h), sets an OSC title, reads bracketed paste payloads, and echoes them
	// back as visible markers without executing them as shell commands.
	agentPath := filepath.Join(dir, "claude")
	script := `#!/bin/sh
printf '\033]0;Claude Code\007\033[?2004h'
stty raw -echo
printf 'AGENT_READY\r\n'
exec python3 -u -c '
import sys, os
buf = bytearray()
while True:
    chunk = os.read(0, 4096)
    if not chunk:
        break
    buf.extend(chunk)
    if b"\x1b[200~" in buf and b"\x1b[201~" in buf:
        start = buf.index(b"\x1b[200~") + 6
        end = buf.index(b"\x1b[201~", start)
        pasted = buf[start:end].decode("utf-8", "replace")
        rest = buf[end+6:]
        sys.stdout.write("PASTED:" + pasted.replace("\n", "|") + "\r\n")
        if b"\r" in rest:
            sys.stdout.write("SUBMITTED:YES\r\n")
            break
        else:
            sys.stdout.write("SUBMITTED:NO\r\n")
            buf = bytearray(rest)
    elif b"\r" in buf:
        sys.stdout.write("SUBMITTED:LATE\r\n")
        break
'
`
	if err := os.WriteFile(agentPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	output := make(chan []byte, 256)
	exited := make(chan error, 1)
	s, err := Start("/bin/sh", dir, 80, 16, func(p []byte) { output <- p }, func(e error) { exited <- e })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var raw strings.Builder
	wait := func(needle string) {
		t.Helper()
		if strings.Contains(raw.String(), needle) {
			return
		}
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case p := <-output:
				s.Feed(p)
				raw.Write(p)
				if strings.Contains(raw.String(), needle) {
					return
				}
			case e := <-exited:
				t.Fatalf("unexpected early exit: %v", e)
			case <-deadline.C:
				t.Fatalf("timed out waiting for %q; got %q", needle, raw.String())
			}
		}
	}

	s.Paste(agentPath + "\n")
	wait("AGENT_READY")

	if !s.BracketedPaste {
		t.Fatal("expected VT to track DEC mode ?2004 bracketed paste")
	}
	if s.Title != "Claude Code" {
		t.Fatalf("expected OSC title 'Claude Code', got %q", s.Title)
	}

	insp := s.Inspect("/bin/sh")
	if insp.Agent != "claude" || insp.AgentName != "Claude Code" {
		t.Fatalf("expected live PTY agent detection for claude, got %+v", insp)
	}
	if !insp.BracketedPaste {
		t.Fatalf("expected inspection to report BracketedPaste=true, got %+v", insp)
	}

	// Send multi-line Unicode content WITH an embedded \x1b[201~ breakout attempt,
	// without submitting.
	if err := s.SendInput("line1 \x1b[201~中文\nline2 👩‍💻", InputOptions{Sanitize: true, Submit: false}); err != nil {
		t.Fatal(err)
	}
	wait("PASTED:line1 中文|line2 👩‍💻")
	wait("SUBMITTED:NO")

	// Now send with Submit=true and verify both bracketed payload and delayed CR arrive.
	if err := s.SendInput("prompt line", InputOptions{Sanitize: true, Submit: true, SubmitDelay: 25 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	wait("PASTED:prompt line")
	wait("SUBMITTED:LATE")

	// After the agent exits back to /bin/sh, stale OSC title "Claude Code" must
	// not misclassify the idle shell as an agent.
	s.Paste("stty sane; printf 'BACK_AT_SHELL\\n'\n")
	wait("BACK_AT_SHELL")
	afterExit := s.Inspect("/bin/sh")
	if afterExit.Agent != "" {
		t.Fatalf("expected no agent after exiting back to shell, got %+v", afterExit)
	}
}

func TestPTYProcessDetectionWithoutOSCTitle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh PTY test")
	}
	dir := t.TempDir()
	// Executable named "codex" that sets NO OSC title — verifies pure syscall
	// process-table detection on macOS/Linux.
	codexPath := filepath.Join(dir, "codex")
	script := "#!/bin/sh\nprintf 'CODEX_NO_TITLE_READY\\n'\nread _line\n"
	if err := os.WriteFile(codexPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	output := make(chan []byte, 64)
	s, err := Start("/bin/sh", dir, 80, 12, func(p []byte) { output <- p }, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var raw strings.Builder
	s.Paste(codexPath + "\n")
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	for !strings.Contains(raw.String(), "CODEX_NO_TITLE_READY") {
		select {
		case p := <-output:
			s.Feed(p)
			raw.Write(p)
		case <-deadline.C:
			t.Fatalf("codex did not start: %q", raw.String())
		}
	}
	insp := s.Inspect("/bin/sh")
	if insp.Agent != "codex" || insp.AgentName != "Codex" {
		t.Fatalf("expected pure process detection for codex without OSC title, got %+v", insp)
	}
}
