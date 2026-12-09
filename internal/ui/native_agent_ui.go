package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

// configureNativeAgent opens SunBook's 5-tab split-pane Native Agent Control Center
// (Providers, Harness, Skills, MCP, ACP & Hooks).
func (a *App) configureNativeAgent() {
	a.openAgentConfigModal(agentTabProviders, "")
}

func (a *App) chooseNativeAgentProvider() {
	na := a.cfg.NativeAgent
	if len(na.Providers) == 0 {
		na.Providers = config.DefaultNativeAgentProviders()
	}
	order := config.SortedProviderIDs(na.Providers)
	items := make([]item, 0, len(order))
	for _, id := range order {
		id := id
		p := na.Providers[id]
		_, src := config.ResolveProviderAPIKey(id, p, a.cfg.AgentSecrets)
		status := "no key"
		if src != "" {
			status = "key: " + src
		} else if id == "ollama" {
			status = "local"
		}
		lbl := p.EffectiveName(id)
		if id == na.DefaultProvider {
			lbl += " (active)"
		}
		items = append(items, item{
			Label:  lbl,
			Detail: fmt.Sprintf("%s · %s · %s", p.Kind, p.DefaultModel, status),
			Action: func() {
				a.cfg.NativeAgent.DefaultProvider = id
				a.cfg.NativeAgent.DefaultModel = p.DefaultModel
				a.persistNativeAgentConfig()
				a.configureNativeAgent()
			},
		})
	}
	a.setModal(&modal{
		Title:      "Select Native Agent Provider",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter selects provider · Esc back",
	})
}

func (a *App) editNativeAgentModel(provID string) {
	cur := a.cfg.NativeAgent.DefaultModel
	if cur == "" {
		cur = a.cfg.NativeAgent.Providers[provID].DefaultModel
	}
	a.prompt("Model ID for "+provID, cur, func(val string) {
		val = strings.TrimSpace(val)
		if val == "" {
			return
		}
		a.cfg.NativeAgent.DefaultProvider = provID
		a.cfg.NativeAgent.DefaultModel = val
		p := a.cfg.NativeAgent.Providers[provID]
		p.DefaultModel = val
		a.cfg.NativeAgent.Providers[provID] = p
		a.persistNativeAgentConfig()
		a.openAgentConfigModal(agentTabProviders, provID)
	})
}

func (a *App) editNativeAgentBaseURL(provID string) {
	p := a.cfg.NativeAgent.Providers[provID]
	a.prompt("Base URL for "+provID, p.BaseURL, func(val string) {
		val = strings.TrimSpace(val)
		if err := config.ValidateEndpointURL(val, "baseURL"); err != nil {
			a.notify(err.Error())
			a.openAgentConfigModal(agentTabProviders, provID)
			return
		}
		p.BaseURL = val
		a.cfg.NativeAgent.Providers[provID] = p
		a.persistNativeAgentConfig()
		a.openAgentConfigModal(agentTabProviders, provID)
	})
}

func (a *App) editNativeAgentAPIKey(provID string) {
	m := &modal{
		Title:        "API Key for " + provID,
		Subtitle:     "Stored in 0600 .agent-secrets.json · leave blank to keep current · Ctrl+D clears",
		InputEnabled: true,
		Secret:       true,
		Compact:      true,
		Placeholder:  "Enter API key…",
		ClearSecret: func() {
			if a.cfg.AgentSecrets != nil {
				delete(a.cfg.AgentSecrets, provID)
				if a.cfg.FilePath != "" {
					_ = config.SaveAgentSecrets(a.cfg.FilePath, a.cfg.AgentSecrets)
				}
			}
			a.notify("Cleared saved API key for " + provID)
			a.openAgentConfigModal(agentTabProviders, provID)
		},
		Submit: func(val string, _ int) {
			val = strings.TrimSpace(val)
			if val != "" {
				if a.cfg.AgentSecrets == nil {
					a.cfg.AgentSecrets = make(map[string]string)
				}
				a.cfg.AgentSecrets[provID] = val
				if a.cfg.FilePath != "" {
					if err := config.SaveAgentSecrets(a.cfg.FilePath, a.cfg.AgentSecrets); err != nil {
						a.notify("Failed saving API key: " + err.Error())
						return
					}
				}
				a.notify("Saved API key for " + provID + " (0600)")
			}
			a.openAgentConfigModal(agentTabProviders, provID)
		},
	}
	a.setModal(m)
}

func (a *App) cycleNativeAgentReasoningEffort() {
	order := []string{"", "low", "medium", "high", "max"}
	cur := strings.ToLower(strings.TrimSpace(a.cfg.NativeAgent.ReasoningEffort))
	next := order[0]
	for i, v := range order {
		if v == cur {
			next = order[(i+1)%len(order)]
			break
		}
	}
	a.cfg.NativeAgent.ReasoningEffort = next
	a.persistNativeAgentConfig()
	if a.acp != nil && a.acp.nativeSession != nil {
		a.acp.nativeSession.SetReasoningEffort(next)
	}
	a.configureNativeAgent()
}

func (a *App) toggleNativeAgentAutoLSP() {
	next := !a.cfg.NativeAgent.EffectiveAutoLSPVerify()
	a.cfg.NativeAgent.AutoLSPVerify = &next
	a.persistNativeAgentConfig()
	a.configureNativeAgent()
}

func (a *App) toggleNativeAgentRepoMap() {
	next := !a.cfg.NativeAgent.EffectiveEnableRepoMap()
	a.cfg.NativeAgent.EnableRepoMap = &next
	a.persistNativeAgentConfig()
	a.configureNativeAgent()
}

func (a *App) toggleNativeAgentSandbox() {
	a.cfg.NativeAgent.SandboxCommands = !a.cfg.NativeAgent.SandboxCommands
	a.persistNativeAgentConfig()
	a.configureNativeAgent()
}

func (a *App) toggleNativeAgentSSHNetwork(provID string) {
	p := a.cfg.NativeAgent.Providers[provID]
	p.UseSSHNetwork = !p.UseSSHNetwork
	a.cfg.NativeAgent.Providers[provID] = p
	a.persistNativeAgentConfig()
	a.openAgentConfigModal(agentTabProviders, provID)
}

func (a *App) persistNativeAgentConfig() {
	if a.cfg.FilePath == "" {
		return
	}
	if err := config.SaveNativeAgent(a.cfg.FilePath, a.cfg.NativeAgent); err != nil {
		a.notify("Save nativeAgent failed: " + err.Error())
	} else {
		a.notifyConfigChanged()
	}
}

func (a *App) testNativeAgentConnection(provID, model string) {
	pCfg := a.cfg.NativeAgent.Providers[provID]
	apiKey, _ := config.ResolveProviderAPIKey(provID, pCfg, a.cfg.AgentSecrets)
	a.notify(fmt.Sprintf("Testing %s (%s)…", provID, model))
	// Snapshot UI-goroutine state before handing off to the worker goroutine.
	ws := a.workspace()
	factory := a.nativeProviderFactory
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 25*time.Second)
		defer cancel()
		var (
			prov llm.Provider
			err  error
		)
		proxyURL, err := resolveNativeProxyURL(ctx, ws, pCfg)
		if err == nil {
			if factory != nil {
				prov, err = factory(provID, pCfg, apiKey, proxyURL)
			} else {
				prov, err = llm.NewProvider(provID, pCfg, apiKey, proxyURL)
			}
		}
		if err != nil {
			a.post(func() {
				a.showText("Native Agent Connection Test", "Configuration error:\n"+err.Error())
			})
			return
		}
		reply, elapsed, usage, err := llm.TestConnection(ctx, prov, model)
		a.post(func() {
			a.message = ""
			if err != nil {
				a.showText("Native Agent Connection Test Failed", fmt.Sprintf("Provider: %s (%s)\nModel: %s\nElapsed: %s\n\nError:\n%s",
					provID, pCfg.Kind, model, elapsed.Round(time.Millisecond), err.Error()))
				return
			}
			a.showText("Native Agent Connection Test Passed", fmt.Sprintf("Provider: %s (%s)\nModel: %s\nElapsed: %s\nTokens: %d in / %d out\nReply: %s",
				provID, pCfg.Kind, model, elapsed.Round(time.Millisecond), usage.TotalPromptTokens(), usage.OutputTokens, reply))
		})
	}()
}

// chooseNativeAgentSessions opens the split-pane Session History browser for the current workspace.
func (a *App) chooseNativeAgentSessions() {
	a.openAgentHistoryModal("")
}

// chooseNativeAgentCheckpoints lists captured turn checkpoints and lets the user rewind.
func (a *App) chooseNativeAgentCheckpoints() {
	if a.acp == nil || a.acp.nativeSession == nil {
		a.notify("Start a SunBook Native Agent session first")
		return
	}
	cps := a.acp.nativeSession.Checkpoints()
	if len(cps) == 0 {
		a.notify("No checkpoints captured yet in this workspace")
		return
	}
	items := make([]item, 0, len(cps))
	for _, cp := range cps {
		cp := cp
		items = append(items, item{
			Label:  fmt.Sprintf("%s · %s", cp.ID, cp.Label),
			Detail: fmt.Sprintf("%d file(s) · %s", len(cp.Files), cp.CreatedAt.Local().Format("15:04:05")),
			Action: func() {
				a.sendNativeAgentPrompt("/rewind " + cp.ID)
			},
		})
	}
	a.setModal(&modal{
		Title:      "Rewind Workspace to Checkpoint",
		Subtitle:   "Restores modified/created files and conversation state without touching Git",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter rewinds to selected checkpoint · Esc cancels",
	})
}

func (a *App) compactNativeAgentContext() {
	if a.acp == nil || a.acp.nativeSession == nil {
		a.notify("Start a SunBook Native Agent session first")
		return
	}
	a.sendNativeAgentPrompt("/compact")
}
