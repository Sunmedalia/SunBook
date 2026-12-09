package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"sunbook/internal/agent"
	"sunbook/internal/agent/acpserver"
	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

type agentCLIOptions struct {
	Prompt      string
	Mode        string
	ProviderID  string
	Model       string
	AutoApprove bool
	JSONOutput  bool
	Workspace   string
}

func runNativeAgentCLI(cfg config.Config, opts agentCLIOptions) (int, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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

	na := cfg.NativeAgent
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
	provider, err := llm.NewProvider(provID, provCfg, apiKey, "")
	if err != nil {
		return 1, err
	}

	host := agent.NewLocalHostEnv(ws, na.EffectiveMode() != "code", opts.AutoApprove)
	enc := json.NewEncoder(os.Stdout)

	sess, err := harness.NewSession(harness.Options{
		AgentName:    "SunBook Native",
		WorkspaceKey: ws,
		Config:       na,
		ProviderID:   provID,
		ProviderCfg:  provCfg,
		Provider:     provider,
		Model:        model,
		Host:         host,
		OnEvent: func(ev harness.Event) {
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

	stopReason, err := sess.Prompt(ctx, opts.Prompt, nil, nil)
	if !opts.JSONOutput {
		fmt.Println()
	}
	if err != nil {
		return 1, err
	}
	if stopReason == "error" {
		return 1, nil
	}
	return 0, nil
}

func runACPServerCLI(cfg config.Config, autoApprove bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return acpserver.ServeStdio(ctx, acpserver.Options{
		Version:     version,
		Config:      cfg.NativeAgent,
		Secrets:     cfg.AgentSecrets,
		AutoApprove: autoApprove,
	})
}
