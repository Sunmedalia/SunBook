package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
)

// CommandRisk classifies shell command blast radius for deterministic approval policy.
type CommandRisk uint8

const (
	RiskLow    CommandRisk = iota // clearly read-only inspection commands
	RiskMedium                    // workspace builds, tests, formatters, normal dev commands
	RiskHigh                      // destructive, privilege-escalating, piped network exec, or git history rewrite
)

func (r CommandRisk) String() string {
	switch r {
	case RiskLow:
		return "low"
	case RiskHigh:
		return "high"
	default:
		return "medium"
	}
}

// ClassifyCommandRisk inspects a shell command string conservatively.
// Any shell chaining, redirection, or subshell defaults to at least Medium;
// destructive/network-pipe/privilege patterns always escalate to High.
func ClassifyCommandRisk(command string) (CommandRisk, string) {
	trimmed := strings.TrimSpace(command)
	lower := strings.ToLower(trimmed)
	if trimmed == "" {
		return RiskHigh, "empty command"
	}

	highPatterns := []struct {
		needle string
		reason string
	}{
		{"rm -rf", "recursive force delete"},
		{"rm -fr", "recursive force delete"},
		{"sudo ", "privilege escalation"},
		{"su ", "privilege escalation"},
		{"mkfs", "filesystem format"},
		{"dd if=", "raw disk write"},
		{"git push --force", "force push"},
		{"git push -f", "force push"},
		{"git reset --hard", "hard git reset"},
		{"git clean -f", "force clean untracked files"},
		{"chmod -r 777", "broad permission change"},
		{":(){ :|:& };:", "fork bomb"},
	}
	for _, hp := range highPatterns {
		if strings.Contains(lower, hp.needle) {
			return RiskHigh, hp.reason
		}
	}
	if (strings.Contains(lower, "curl ") || strings.Contains(lower, "wget ")) &&
		(strings.Contains(lower, "| sh") || strings.Contains(lower, "| bash") || strings.Contains(lower, "| zsh") || strings.Contains(lower, "|sh") || strings.Contains(lower, "|bash")) {
		return RiskHigh, "piped remote script execution"
	}
	if strings.Contains(lower, " > /") || strings.Contains(lower, " >> /") {
		return RiskHigh, "absolute path redirection"
	}

	// Shell metacharacters prevent guaranteeing pure read-only execution.
	if strings.ContainsAny(trimmed, ";|&><`$") || strings.Contains(trimmed, "\n") {
		return RiskMedium, "compound shell expression"
	}

	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return RiskMedium, ""
	}
	bin := strings.ToLower(fields[0])
	switch bin {
	case "ls", "pwd", "cat", "head", "tail", "wc", "stat", "which", "where", "file", "echo", "printf", "uname", "env":
		return RiskLow, "read-only command"
	case "rg", "grep", "find", "tree":
		if bin == "find" && (strings.Contains(lower, "-exec") || strings.Contains(lower, "-delete")) {
			return RiskHigh, "find with exec/delete"
		}
		return RiskLow, "read-only search"
	case "git":
		if len(fields) >= 2 {
			switch strings.ToLower(fields[1]) {
			case "status", "diff", "log", "show", "branch", "rev-parse", "blame", "ls-files":
				if strings.Contains(lower, " -d ") || strings.Contains(lower, " -D ") {
					return RiskHigh, "branch deletion"
				}
				return RiskLow, "read-only git query"
			}
		}
		return RiskMedium, "git mutation"
	case "go":
		if len(fields) >= 2 && (fields[1] == "version" || fields[1] == "env" || fields[1] == "list") {
			return RiskLow, "read-only go inspection"
		}
		return RiskMedium, "go toolchain command"
	}
	return RiskMedium, "workspace command"
}

// RunCommandTool executes workspace commands via HostEnv (works on local & Remote-SSH).
type RunCommandTool struct{}

func (RunCommandTool) Name() string   { return "run_command" }
func (RunCommandTool) Kind() string   { return "execute" }
func (RunCommandTool) ReadOnly() bool { return false }
func (RunCommandTool) Description() string {
	return "Run a shell command inside the workspace (e.g. go test, cargo check, pytest, npm test). Subject to user approval policy; long outputs are head/tail truncated with full output saved to a scratch file."
}
func (RunCommandTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "Shell command to execute"},
    "cwd": {"type": "string", "description": "Optional working directory inside the workspace"},
    "timeout_sec": {"type": "integer", "description": "Timeout in seconds (default 60, max 300)"}
  },
  "required": ["command"]
}`)
}

func (RunCommandTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Command    string `json:"command"`
		CWD        string `json:"cwd"`
		TimeoutSec int    `json:"timeout_sec"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Command) == "" {
		return ToolOutput{IsError: true, Text: "run_command requires non-empty \"command\"."}
	}
	cwd, err := ec.Host.PathGuard().ResolveDir(ctx, in.CWD)
	if err != nil {
		return ToolOutput{IsError: true, Text: fmt.Sprintf("run_command cwd denied: %v", err)}
	}
	risk, reason := ClassifyCommandRisk(in.Command)
	needApproval := ec.RequireCommandPermission || risk == RiskHigh
	if needApproval && !(risk == RiskLow && !ec.RequireCommandPermission) {
		rawIn, _ := json.Marshal(map[string]any{
			"command": in.Command,
			"cwd":     cwd,
			"risk":    risk.String(),
			"reason":  reason,
		})
		opts := []acp.PermissionOption{
			{OptionID: "allow_once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
		}
		// High-risk commands never allow persistent allow_always to avoid blind destructive execution.
		if risk != RiskHigh {
			opts = append(opts, acp.PermissionOption{
				OptionID: "allow_always",
				Name:     "Allow always (this command prefix)",
				Kind:     acp.PermissionAllowAlways,
			})
		}
		opts = append(opts, acp.PermissionOption{
			OptionID: "reject_once",
			Name:     "Reject",
			Kind:     acp.PermissionRejectOnce,
		})
		title := fmt.Sprintf("Run [%s]: %s", strings.ToUpper(risk.String()), in.Command)
		perm, perr := ec.Host.RequestPermission(ctx, acp.RequestPermissionParams{
			ToolCall: acp.ToolCallSummary{
				ToolCallID: "native-cmd-" + sanitizeTag(in.Command),
				Title:      title,
				Kind:       "execute",
				RawInput:   rawIn,
			},
			Options: opts,
		})
		if perr != nil || perm.Outcome.Outcome != acp.OutcomeSelected || strings.HasPrefix(perm.Outcome.OptionID, "reject") {
			return ToolOutput{
				IsError: true,
				Title:   "Command rejected: " + in.Command,
				Text:    "Command execution was rejected by the user. Do not retry the same command without modifying your approach or asking the user.",
			}
		}
	}

	timeoutSec := in.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	if timeoutSec > 300 {
		timeoutSec = 300
	}

	var tailBuf strings.Builder
	res, err := ec.Host.RunHostCommand(ctx, agent.CommandRequest{
		Command:   in.Command,
		CWD:       cwd,
		Timeout:   time.Duration(timeoutSec) * time.Second,
		Sandbox:   ec.SandboxCommands,
		OutputCap: 512 * 1024,
	}, func(chunk []byte) {
		if ec.OnStreamTail == nil || len(chunk) == 0 {
			return
		}
		tailBuf.Write(chunk)
		s := tailBuf.String()
		if len(s) > 2048 {
			s = s[len(s)-2048:]
			tailBuf.Reset()
			tailBuf.WriteString(s)
		}
		ec.OnStreamTail(lastNLines(s, 6))
	})
	if err != nil {
		return ToolOutput{
			IsError: true,
			Title:   "Run: " + in.Command,
			Text:    fmt.Sprintf("Command failed to start: %v", err),
		}
	}

	shaped, spill := ShapeOutput(res.Output, ec.ScratchDir, "cmd", 16*1024)
	var sb strings.Builder
	fmt.Fprintf(&sb, "Command: %s\nExit code: %d (elapsed: %s", in.Command, res.ExitCode, res.Duration.Round(time.Millisecond))
	if res.TimedOut {
		sb.WriteString(", TIMED OUT")
	}
	sb.WriteString(")\n")
	if strings.TrimSpace(shaped) != "" {
		sb.WriteString("\nOutput:\n")
		sb.WriteString(shaped)
	} else {
		sb.WriteString("\n(no output)")
	}
	return ToolOutput{
		IsError:   res.ExitCode != 0 || res.TimedOut,
		Title:     fmt.Sprintf("Run: %s (exit %d)", in.Command, res.ExitCode),
		Text:      sb.String(),
		TermTail:  lastNLines(res.Output, 8),
		SpillPath: spill,
	}
}

func lastNLines(s string, n int) string {
	if s == "" || n <= 0 {
		return ""
	}
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
