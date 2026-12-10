package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/acpserver"
	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

// Exit codes for --agent-run (keep in sync with the flag help text).
const (
	agentExitOK         = 0 // turn ended normally (end_turn)
	agentExitError      = 1 // configuration, provider, or harness error
	agentExitIncomplete = 2 // cancelled, step/cost limit reached (max_turn_requests), max_tokens, or refusal
)

// agentRunExitCodeHelp documents --agent-run exit codes for flag help.
const agentRunExitCodeHelp = "exit codes: 0 = completed, 1 = error, 2 = cancelled / turn limit reached / max_tokens / refusal"

type agentCLIOptions struct {
	Prompt            string
	Mode              string
	ProviderID        string
	Model             string
	AutoApprove       bool
	TrustWorkspaceMCP bool
	JSONOutput        bool
	Workspace         string
	// MaxSteps overrides nativeAgent.maxStepsPerTurn when >= 0 (0 = unlimited).
	MaxSteps int
	// MaxCostUSD overrides nativeAgent.maxCostUSDPerTurn when >= 0 (0 = unlimited).
	MaxCostUSD float64
	// Timeout bounds the whole headless run when > 0.
	Timeout time.Duration
}

// applyAgentCLILimits validates and applies optional --agent-max-steps /
// --agent-max-cost / --agent-timeout overrides. Negative MaxSteps/MaxCostUSD
// mean "inherit from config".
func applyAgentCLILimits(na *config.NativeAgentConfig, opts agentCLIOptions) error {
	if opts.MaxSteps > config.MaxStepsPerTurnLimit {
		return fmt.Errorf("--agent-max-steps must be between 0 (unlimited) and %d", config.MaxStepsPerTurnLimit)
	}
	if opts.MaxCostUSD > 1000 {
		return errors.New("--agent-max-cost must be between 0 (unlimited) and 1000")
	}
	if opts.Timeout < 0 {
		return errors.New("--agent-timeout must not be negative")
	}
	if opts.MaxSteps >= 0 {
		na.MaxStepsPerTurn = opts.MaxSteps
	}
	if opts.MaxCostUSD >= 0 {
		na.MaxCostUSDPerTurn = opts.MaxCostUSD
	}
	return nil
}

var newAgentCLIProvider = llm.NewProvider

func resolveCLIWorkspaceMCPTrust(cfg config.Config, ws string, explicitOptIn bool) bool {
	return explicitOptIn || config.IsLocalFolderTrusted(cfg.TrustedFolders, ws)
}

func hasWorkspaceMCPConfig(ws string) bool {
	for _, rel := range []string{".mcp.json", filepath.Join(".sunbook", "mcp.json")} {
		if info, err := os.Stat(filepath.Join(ws, rel)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// printConfigLoadWarnings surfaces non-fatal config.Load problems on stderr
// (stdout is reserved for agent output / NDJSON / the ACP stream).
func printConfigLoadWarnings(w io.Writer, cfg config.Config) {
	for _, warn := range cfg.LoadWarnings {
		fmt.Fprintf(w, "sunbook: warning: %s\n", warn)
	}
}

func runNativeAgentCLI(cfg config.Config, opts agentCLIOptions) (int, error) {
	printConfigLoadWarnings(os.Stderr, cfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	na := cfg.NativeAgent
	if err := applyAgentCLILimits(&na, opts); err != nil {
		return agentExitError, err
	}
	if opts.Timeout > 0 {
		var cancelTimeout context.CancelFunc
		ctx, cancelTimeout = context.WithTimeout(ctx, opts.Timeout)
		defer cancelTimeout()
	}

	ws := opts.Workspace
	if strings.TrimSpace(ws) == "" {
		var err error
		ws, err = os.Getwd()
		if err != nil {
			return 1, err
		}
	}
	absWS, err := filepath.Abs(ws)
	if err == nil {
		ws = absWS
	}

	if len(na.Providers) == 0 {
		na.Providers = config.DefaultNativeAgentProviders()
	}
	if opts.Mode != "" {
		na.DefaultMode = opts.Mode
	}
	if opts.ProviderID != "" {
		na.DefaultProvider = opts.ProviderID
	}
	if opts.Model != "" {
		na.DefaultModel = opts.Model
	}
	provID, provCfg, model := config.ResolveActiveNativeProvider(na, cfg.AgentSecrets)
	if provID == "" || model == "" {
		return 1, errors.New("no LLM provider/model configured; configure nativeAgent in config.json or set ANTHROPIC_API_KEY / OPENAI_API_KEY / GEMINI_API_KEY")
	}
	apiKey, _ := config.ResolveProviderAPIKey(provID, provCfg, cfg.AgentSecrets)
	provider, err := newAgentCLIProvider(provID, provCfg, apiKey, "")
	if err != nil {
		return 1, err
	}

	host := agent.NewLocalHostEnv(ws, !config.IsWritableMode(na.EffectiveMode()), opts.AutoApprove || na.EffectiveMode() == "bypass")
	host.SecretEnv = agent.ProviderSecretEnvNames(na)
	enc := json.NewEncoder(os.Stdout)
	var outMu sync.Mutex // harness already serializes events; keep output writes atomic regardless

	cfgDir := ""
	if cfg.FilePath != "" {
		cfgDir = filepath.Dir(cfg.FilePath)
	}
	workspaceMCPTrusted := resolveCLIWorkspaceMCPTrust(cfg, ws, opts.TrustWorkspaceMCP)
	sess, err := harness.NewSession(harness.Options{
		AgentName:           "SunBook Native",
		WorkspaceKey:        ws,
		ConfigDir:           cfgDir,
		Config:              na,
		MCPSecrets:          cfg.AgentMCPSecrets,
		WorkspaceMCPTrusted: workspaceMCPTrusted,
		ProviderID:          provID,
		ProviderCfg:         provCfg,
		Provider:            provider,
		Model:               model,
		Host:                host,
		OnEvent: func(ev harness.Event) {
			outMu.Lock()
			defer outMu.Unlock()
			if opts.JSONOutput {
				_ = enc.Encode(ev)
				return
			}
			switch ev.Kind {
			case harness.EventTextDelta:
				fmt.Print(ev.Text)
			case harness.EventToolDone:
				status := "ok"
				if ev.IsError {
					status = "error"
				}
				fmt.Fprintf(os.Stderr, "\n[tool:%s %s] %s\n", ev.ToolName, status, ev.Title)
			case harness.EventSystemNotice:
				fmt.Fprintf(os.Stderr, "\n[harness] %s\n", ev.Text)
			}
		},
	})
	if err != nil {
		return 1, err
	}
	defer sess.Close()
	if !host.ReadOnly() {
		if !workspaceMCPTrusted && hasWorkspaceMCPConfig(ws) && !opts.JSONOutput {
			fmt.Fprintf(os.Stderr, "[mcp] skipped workspace MCP config in %s (directory not in trustedFolders; pass --agent-trust-workspace-mcp to opt in)\n", ws)
		}
		for _, note := range sess.ConnectMCPServers(ctx) {
			if !opts.JSONOutput {
				fmt.Fprintf(os.Stderr, "[mcp] %s\n", note)
			}
		}
	}

	stopReason, err := sess.Prompt(ctx, opts.Prompt, nil, nil)
	if !opts.JSONOutput {
		fmt.Println()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		fmt.Fprintf(os.Stderr, "[harness] --agent-timeout %s reached\n", opts.Timeout)
		return agentExitIncomplete, nil
	}
	code := agentExitCode(stopReason, err)
	if err == nil && code != agentExitOK {
		fmt.Fprintf(os.Stderr, "[harness] turn stopped: %s\n", stopReason)
	}
	return code, err
}

// agentExitCode maps a turn outcome to the documented --agent-run exit code.
func agentExitCode(stopReason string, err error) int {
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return agentExitIncomplete
		}
		return agentExitError
	}
	switch stopReason {
	case acp.StopReasonEndTurn:
		return agentExitOK
	case acp.StopReasonCancelled, acp.StopReasonMaxTurnRequests, acp.StopReasonMaxTokens, acp.StopReasonRefusal:
		return agentExitIncomplete
	default:
		return agentExitError
	}
}

func runACPServerCLI(cfg config.Config, autoApprove bool) error {
	printConfigLoadWarnings(os.Stderr, cfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return acpserver.ServeStdio(ctx, acpserver.Options{
		Version:     version,
		Config:      cfg.NativeAgent,
		Secrets:     cfg.AgentSecrets,
		AutoApprove: autoApprove,
	})
}
