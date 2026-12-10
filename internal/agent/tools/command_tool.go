package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
)

// CommandRisk classifies shell command blast radius for deterministic approval policy.
// The classifier lives in internal/acp so approval memory can enforce the same rules.
type CommandRisk = acp.CommandRisk

const (
	RiskLow    = acp.RiskLow
	RiskMedium = acp.RiskMedium
	RiskHigh   = acp.RiskHigh
)

// ClassifyCommandRisk inspects a shell command string conservatively.
func ClassifyCommandRisk(command string) (CommandRisk, string) {
	return acp.ClassifyCommandRisk(command)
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
	if ec.Host.ReadOnly() {
		return ToolOutput{IsError: true, Title: "Run: " + in.Command, Text: "run_command is unavailable: the workspace is read-only (untrusted). Ask the user to trust the folder first."}
	}
	cwd, err := ec.Host.PathGuard().ResolveDir(ctx, in.CWD)
	if err != nil {
		return ToolOutput{IsError: true, Text: fmt.Sprintf("run_command cwd denied: %v", err)}
	}
	risk, reason := ClassifyCommandRisk(in.Command)
	// Read-only modes (ask, plan, review) strictly forbid shell execution so PathGuard
	// and SensitiveFilePolicy cannot be bypassed via shell arguments or side effects.
	if m := strings.ToLower(strings.TrimSpace(ec.Mode)); m == "ask" || m == "plan" || m == "review" {
		return ToolOutput{
			IsError: true,
			Title:   "Blocked in " + m + " mode: " + in.Command,
			Text:    fmt.Sprintf("run_command is disabled in %s mode (strictly read-only). Use path-guarded read-only tools (read_file, search_files, list_files, git_inspect, code_intel, spawn_subagent) or switch to Auto mode (/auto).", m),
		}
	}
	// Bypass mode skips interactive confirmation prompts (workspace read-only and
	// PathGuard boundaries above still apply). In auto mode, low-risk read-only
	// commands run directly without nagging prompts, while medium/high-risk commands
	// follow RequireCommandPermission (high-risk always prompts unless bypassed).
	needsPrompt := !ec.BypassPermissions && (risk == RiskHigh || (ec.RequireCommandPermission && risk != RiskLow))
	if needsPrompt {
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
				Name:     "Allow always (this exact command)",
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
		ec.OnStreamTail(lastNLines(ansi.Strip(s), 6))
	})
	if err != nil {
		return ToolOutput{
			IsError: true,
			Title:   "Run: " + in.Command,
			Text:    fmt.Sprintf("Command failed to start: %v", err),
		}
	}

	cleanOut := ansi.Strip(res.Output)
	shaped, spill := ShapeOutput(cleanOut, ec.ScratchDir, "cmd", 16*1024)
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
		TermTail:  lastNLines(cleanOut, 8),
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
