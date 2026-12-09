package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

// configureNativeAgent opens an interactive TUI modal to configure SunBook's
// built-in Native Agent provider, model, base URL, API key (saved to 0600
// .agent-secrets.json), reasoning effort, harness toggles, and connection test.
func (a *App) configureNativeAgent() {
	na := a.cfg.NativeAgent
	if len(na.Providers) == 0 {
		na.Providers = config.DefaultNativeAgentProviders()
		a.cfg.NativeAgent = na
	}
	provID, provCfg, activeModel := config.ResolveActiveNativeProvider(na, a.cfg.AgentSecrets)
	if provID == "" {
		provID = "anthropic"
		provCfg = na.Providers[provID]
	}

	_, keySrc := config.ResolveProviderAPIKey(provID, provCfg, a.cfg.AgentSecrets)
	keyStatus := "not set"
	if keySrc != "" {
		keyStatus = "configured (" + keySrc + ")"
	}
	effort := na.ReasoningEffort
	if effort == "" {
		effort = "off"
	}
	autoLSP := "On"
	if !na.EffectiveAutoLSPVerify() {
		autoLSP = "Off"
	}
	repoMap := "On"
	if !na.EffectiveEnableRepoMap() {
		repoMap = "Off"
	}
	sandbox := "Off"
	if na.SandboxCommands {
		sandbox = "On"
	}
	sshNet := "Off"
	if provCfg.UseSSHNetwork {
		sshNet = "On"
	}

	items := []item{
		{
			Label:  "Provider: " + provCfg.EffectiveName(provID) + " (" + provID + ")",
			Detail: "Kind: " + provCfg.Kind + " · switch active LLM provider",
			Action: a.chooseNativeAgentProvider,
		},
		{
			Label:  "Model: " + activeModel,
			Detail: "Edit default model ID for " + provID,
			Action: func() { a.editNativeAgentModel(provID) },
		},
		{
			Label:  "API Key: " + keyStatus,
			Detail: "Saved atomically to 0600 .agent-secrets.json (never config.json)",
			Action: func() { a.editNativeAgentAPIKey(provID) },
		},
		{
			Label:  "Base URL: " + provCfg.BaseURL,
			Detail: "Custom OpenAI/Anthropic/Gemini/Ollama endpoint URL",
			Action: func() { a.editNativeAgentBaseURL(provID) },
		},
		{
			Label:  "Reasoning Effort: " + effort,
			Detail: "Cycle off / low / medium / high / max",
			Action: a.cycleNativeAgentReasoningEffort,
		},
		{
			Label:  "Auto LSP Verification after Edits: " + autoLSP,
			Detail: "Inject newly introduced LSP errors straight back to agent after edit_file",
			Action: a.toggleNativeAgentAutoLSP,
		},
		{
			Label:  "Tree-sitter Repo Map: " + repoMap,
			Detail: "Include token-budgeted symbol skeleton in cached project context",
			Action: a.toggleNativeAgentRepoMap,
		},
		{
			Label:  "OS Command Sandbox (Seatbelt): " + sandbox,
			Detail: "Restrict local run_command writes to workspace & temp directories",
			Action: a.toggleNativeAgentSandbox,
		},
		{
			Label:  "Route Provider via Remote-SSH Proxy: " + sshNet,
			Detail: "Use net.dial tunnel to reach remote Ollama/vLLM over SSH",
			Action: func() { a.toggleNativeAgentSSHNetwork(provID) },
		},
		{
			Label:  "Test Connection…",
			Detail: fmt.Sprintf("Run live smoke check against %s (%s)", provID, activeModel),
			Action: func() { a.testNativeAgentConnection(provID, activeModel) },
		},
		{
			Label:  "Connect & Open SunBook Native Agent",
			Detail: "Apply settings and open the Agent panel",
			Action: func() {
				a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})
			},
		},
	}

	a.setModal(&modal{
		Title:      "Configure SunBook Native Agent",
		Subtitle:   fmt.Sprintf("Active: %s / %s", provID, activeModel),
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter edits/toggles · Esc closes",
	})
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
		a.configureNativeAgent()
	})
}

func (a *App) editNativeAgentBaseURL(provID string) {
	p := a.cfg.NativeAgent.Providers[provID]
	a.prompt("Base URL for "+provID, p.BaseURL, func(val string) {
		val = strings.TrimSpace(val)
		p.BaseURL = val
		a.cfg.NativeAgent.Providers[provID] = p
		a.persistNativeAgentConfig()
		a.configureNativeAgent()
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
			a.configureNativeAgent()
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
			a.configureNativeAgent()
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
	a.configureNativeAgent()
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

// chooseNativeAgentSessions opens a modal listing saved JSONL sessions for the current workspace.
func (a *App) chooseNativeAgentSessions() {
	wsKey := a.workspace().SessionKey(a.root)
	if wsKey == "" {
		wsKey = a.root
	}
	sessDir := ""
	if a.cfg.FilePath != "" {
		sessDir = filepath.Join(filepath.Dir(a.cfg.FilePath), "agent-sessions")
	}
	list, err := harness.ListWorkspaceSessions(sessDir, wsKey, 30)
	if err != nil {
		a.notify("Could not read saved sessions: " + err.Error())
		return
	}
	if len(list) == 0 {
		a.notify("No saved SunBook Native Agent sessions for this workspace")
		return
	}
	items := make([]item, 0, len(list))
	for _, s := range list {
		s := s
		items = append(items, item{
			Label:  s.Title,
			Detail: fmt.Sprintf("%s · %d nodes · %s · %s", shortID(s.SessionID), s.NodeCount, s.Model, s.UpdatedAt.Local().Format("01-02 15:04")),
			Action: func() {
				st := a.ensureACP()
				st.open = true
				st.blocks = nil
				st.transcriptSize = 0
				a.focus = "acpInput"
				a.startNativeAgentSession(s.SessionID)
			},
		})
	}
	a.setModal(&modal{
		Title:      "Resume Native Agent Session",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter resumes session · Esc closes",
	})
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
