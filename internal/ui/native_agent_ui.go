package ui

import (
	"context"
	"fmt"
	"strconv"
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
	a.editNativeAgentModelWithReturn(provID, true)
}

func (a *App) editNativeAgentModelWithReturn(provID string, returnToConfig bool) {
	cur := a.cfg.NativeAgent.DefaultModel
	if cur == "" {
		cur = a.cfg.NativeAgent.Providers[provID].DefaultModel
	}
	a.prompt("Model ID for "+provID, cur, func(val string) {
		val = strings.TrimSpace(val)
		if val == "" {
			if returnToConfig {
				a.openAgentConfigModal(agentTabProviders, provID)
			}
			return
		}
		a.selectNativeAgentModel(provID, val, 0, 0, returnToConfig)
	})
}

func (a *App) selectNativeAgentModel(provID, modelID string, remoteCtx, remoteMaxOut int, returnToConfig bool) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return
	}
	if len(a.cfg.NativeAgent.Providers) == 0 {
		a.cfg.NativeAgent.Providers = config.DefaultNativeAgentProviders()
	}
	a.cfg.NativeAgent.DefaultProvider = provID
	a.cfg.NativeAgent.DefaultModel = modelID
	p := a.cfg.NativeAgent.Providers[provID]
	p.DefaultModel = modelID
	if remoteCtx > 0 || remoteMaxOut > 0 {
		found := false
		for i := range p.Models {
			if strings.EqualFold(strings.TrimSpace(p.Models[i].ID), modelID) {
				found = true
				if p.Models[i].ContextWindow <= 0 && remoteCtx > 0 {
					p.Models[i].ContextWindow = remoteCtx
				}
				if p.Models[i].MaxOutputTokens <= 0 && remoteMaxOut > 0 {
					p.Models[i].MaxOutputTokens = remoteMaxOut
				}
				break
			}
		}
		if !found {
			p.Models = append(p.Models, config.ModelConfig{
				ID:              modelID,
				ContextWindow:   remoteCtx,
				MaxOutputTokens: remoteMaxOut,
			})
		}
	}
	a.cfg.NativeAgent.Providers[provID] = p
	a.persistNativeAgentConfig()
	a.applyNativeRuntimeConfigNow()
	if returnToConfig {
		a.openAgentConfigModal(agentTabProviders, provID)
	} else {
		a.closeModal(true)
		a.notify("Model: " + modelID)
		if a.acp != nil && a.acp.open {
			a.focus = "acpInput"
		}
		a.invalidate()
	}
}

// applyNativeRuntimeConfigNow updates live session metadata and hot-applies
// context window / AutoCompact settings immediately (even when config FilePath is unset).
func (a *App) applyNativeRuntimeConfigNow() {
	if a.acp == nil {
		return
	}
	a.syncNativeAgentIdleMetadata()
	if a.acp.nativeSession != nil {
		naCfg := config.CloneNativeAgentConfig(a.cfg.NativeAgent)
		if a.acp.nativeFingerprint == nativeProviderFingerprint(naCfg, a.cfg.AgentSecrets) {
			provCfg := naCfg.Providers[a.acp.nativeProviderID]
			a.acp.nativeSession.UpdateRuntimeConfig(naCfg, provCfg)
			a.acp.nativeCtxWindow = llm.ResolveModelInfoWithOverrides(a.acp.nativeModel, provCfg, naCfg.ContextWindow, naCfg.MaxOutputTokens).ContextWindow
		} else {
			a.onNativeAgentConfigReloaded()
		}
	}
	a.invalidate()
}

func (a *App) fetchNativeModels(ctx context.Context, provID string, pCfg config.LLMProviderConfig, apiKey, proxyURL string) ([]llm.RemoteModel, error) {
	if a.nativeModelsFetcher != nil {
		return a.nativeModelsFetcher(ctx, provID, pCfg, apiKey, proxyURL)
	}
	return llm.FetchModels(ctx, provID, pCfg, apiKey, proxyURL)
}

// fetchNativeAgentModelsAndPick queries the provider's /models endpoint in the
// background and opens a searchable picker with the discovered models.
func (a *App) fetchNativeAgentModelsAndPick(provID string, returnToConfig bool) {
	if len(a.cfg.NativeAgent.Providers) == 0 {
		a.cfg.NativeAgent.Providers = config.DefaultNativeAgentProviders()
	}
	pCfg, ok := a.cfg.NativeAgent.Providers[provID]
	if !ok {
		return
	}
	apiKey, _ := config.ResolveProviderAPIKey(provID, pCfg, a.cfg.AgentSecrets)
	a.fetchModelsSeq++
	seq := a.fetchModelsSeq
	ws := a.workspace()
	fetcher := a.nativeModelsFetcher
	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	a.notify(fmt.Sprintf("Fetching models from %s…", pCfg.EffectiveName(provID)))
	go func() {
		ctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
		defer cancel()
		proxyURL, err := resolveNativeProxyURL(ctx, ws, pCfg)
		var models []llm.RemoteModel
		if err == nil {
			if fetcher != nil {
				models, err = fetcher(ctx, provID, pCfg, apiKey, proxyURL)
			} else {
				models, err = llm.FetchModels(ctx, provID, pCfg, apiKey, proxyURL)
			}
		}
		a.post(func() {
			if a.fetchModelsSeq != seq {
				return
			}
			a.message = ""
			if err != nil {
				a.notify(fmt.Sprintf("Fetch models failed (%s): %v · showing presets", provID, err))
				a.openNativeModelPicker(provID, returnToConfig, false)
				return
			}
			if a.fetchedNativeModels == nil {
				a.fetchedNativeModels = make(map[string][]llm.RemoteModel)
			}
			a.fetchedNativeModels[provID] = models
			a.notify(fmt.Sprintf("Fetched %d model(s) from %s", len(models), pCfg.EffectiveName(provID)))
			a.openNativeModelPicker(provID, returnToConfig, false)
		})
	}()
}

// refreshNativeModelsIntoOpenModal silently populates live API models into an
// already-open model picker modal without disrupting user typing or focus.
func (a *App) refreshNativeModelsIntoOpenModal(provID string, returnToConfig bool) {
	pCfg, ok := a.cfg.NativeAgent.Providers[provID]
	if !ok {
		return
	}
	apiKey, _ := config.ResolveProviderAPIKey(provID, pCfg, a.cfg.AgentSecrets)
	if apiKey == "" && provID != "ollama" {
		return
	}
	a.fetchModelsSeq++
	seq := a.fetchModelsSeq
	ws := a.workspace()
	fetcher := a.nativeModelsFetcher
	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	wantTitle := "Select Model · " + pCfg.EffectiveName(provID)
	go func() {
		ctx, cancel := context.WithTimeout(baseCtx, 12*time.Second)
		defer cancel()
		proxyURL, err := resolveNativeProxyURL(ctx, ws, pCfg)
		var models []llm.RemoteModel
		if err == nil {
			if fetcher != nil {
				models, err = fetcher(ctx, provID, pCfg, apiKey, proxyURL)
			} else {
				models, err = llm.FetchModels(ctx, provID, pCfg, apiKey, proxyURL)
			}
		}
		if err != nil || len(models) == 0 {
			return
		}
		a.post(func() {
			if a.fetchModelsSeq != seq {
				return
			}
			if a.fetchedNativeModels == nil {
				a.fetchedNativeModels = make(map[string][]llm.RemoteModel)
			}
			a.fetchedNativeModels[provID] = models
			if a.modal != nil && a.modal.Title == wantTitle {
				curQuery := a.modal.Input
				a.openNativeModelPicker(provID, returnToConfig, false)
				if curQuery != "" && a.modal != nil {
					a.modal.Input = curQuery
					a.modal.Cursor = len(curQuery)
					a.filterModal()
				}
			}
		})
	}()
}

func (a *App) chooseActiveNativeAgentModel() {
	na := a.cfg.NativeAgent
	if len(na.Providers) == 0 {
		na.Providers = config.DefaultNativeAgentProviders()
		a.cfg.NativeAgent = na
	}
	pid, _, _ := config.ResolveActiveNativeProvider(na, a.cfg.AgentSecrets)
	if pid == "" {
		a.configureNativeAgent()
		return
	}
	a.openNativeModelPicker(pid, false, true)
}

func (a *App) openNativeModelPicker(provID string, returnToConfig bool, autoFetchIfEmpty bool) {
	if len(a.cfg.NativeAgent.Providers) == 0 {
		a.cfg.NativeAgent.Providers = config.DefaultNativeAgentProviders()
	}
	p := a.cfg.NativeAgent.Providers[provID]
	cur := p.DefaultModel
	if provID == a.cfg.NativeAgent.DefaultProvider && a.cfg.NativeAgent.DefaultModel != "" {
		cur = a.cfg.NativeAgent.DefaultModel
	}
	na := a.cfg.NativeAgent
	var items []item

	seen := map[string]bool{}
	selected := 0

	// 1. Live models fetched from provider API (placed first so users can click directly).
	live := a.fetchedNativeModels[provID]
	for _, rm := range live {
		id := strings.TrimSpace(rm.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		rm := rm
		mi := llm.ResolveModelInfoWithOverrides(id, p, na.ContextWindow, na.MaxOutputTokens)
		ctxWin := rm.ContextWindow
		if ctxWin <= 0 {
			ctxWin = mi.ContextWindow
		}
		maxOut := rm.MaxOutputTokens
		if maxOut <= 0 {
			maxOut = mi.MaxOutputTokens
		}
		lbl := id
		if id == cur {
			lbl += " (active)"
			selected = len(items)
		}
		detail := fmt.Sprintf("live · ctx %s · out %s", formatCompactTokens(ctxWin), formatCompactTokens(maxOut))
		items = append(items, item{
			Label:  lbl,
			Detail: detail,
			Action: func() {
				a.selectNativeAgentModel(provID, id, rm.ContextWindow, rm.MaxOutputTokens, returnToConfig)
			},
		})
	}

	// 2. Configured provider models + presets (deduped against live list).
	var fallback []string
	if cur != "" {
		fallback = append(fallback, cur)
	}
	for _, mc := range p.Models {
		if mc.ID != "" {
			fallback = append(fallback, mc.ID)
		}
	}
	fallback = append(fallback, presetModelsForProvider(provID, p.Kind)...)
	for _, mod := range fallback {
		mod = strings.TrimSpace(mod)
		if mod == "" || seen[mod] {
			continue
		}
		seen[mod] = true
		mod := mod
		mi := llm.ResolveModelInfoWithOverrides(mod, p, na.ContextWindow, na.MaxOutputTokens)
		lbl := mod
		if mod == cur {
			lbl += " (active)"
			selected = len(items)
		}
		items = append(items, item{
			Label:  lbl,
			Detail: fmt.Sprintf("ctx %s · out %s", formatCompactTokens(mi.ContextWindow), formatCompactTokens(mi.MaxOutputTokens)),
			Action: func() {
				a.selectNativeAgentModel(provID, mod, 0, 0, returnToConfig)
			},
		})
	}

	items = append(items,
		item{
			Label:  "↻ Fetch / Refresh Models from API",
			Detail: "Query live /models endpoint for " + p.EffectiveName(provID),
			Action: func() {
				a.fetchNativeAgentModelsAndPick(provID, returnToConfig)
			},
		},
		item{
			Label:  "Enter Custom Model ID…",
			Detail: "Type any model identifier supported by " + provID,
			Action: func() { a.editNativeAgentModelWithReturn(provID, returnToConfig) },
		},
	)

	sub := fmt.Sprintf("Active: %s · click any model or type to filter", nonEmpty(cur, "none"))
	if len(live) > 0 {
		sub = fmt.Sprintf("%d live model(s) from API · click any model or type to filter", len(live))
	}
	a.setModal(&modal{
		Title:        "Select Model · " + p.EffectiveName(provID),
		Subtitle:     sub,
		InputEnabled: true,
		Filter:       true,
		AutoHeight:   true,
		Placeholder:  "Type to filter models (optional)…",
		Items:        items,
		Selected:     selected,
		Hint:         "Click or Enter selects model · Type to filter · Esc closes",
	})
	if autoFetchIfEmpty && len(live) == 0 {
		a.refreshNativeModelsIntoOpenModal(provID, returnToConfig)
	}
}

func parseTokenSizeInput(raw string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, ",", "")
	s = strings.ReplaceAll(s, "_", "")
	if s == "" || s == "auto" || s == "default" || s == "0" {
		return 0, nil
	}
	mult := 1.0
	switch {
	case strings.HasSuffix(s, "m"):
		mult = 1_000_000
		s = strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "k"):
		mult = 1_000
		s = strings.TrimSuffix(s, "k")
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || f <= 0 {
		return 0, fmt.Errorf("invalid token count %q (examples: 128k, 200k, 400k, 1m)", raw)
	}
	return int(f * mult), nil
}

func (a *App) chooseNativeAgentContextWindow(provID, modelID string, returnToConfig bool) {
	presets := []struct {
		val   int
		label string
		desc  string
	}{
		{0, "Auto (model / default)", "Use catalog or 200K fallback"},
		{65536, "64K (65,536)", "Compact context window"},
		{131072, "128K (131,072)", "Standard 128K context window"},
		{200000, "200K (200,000)", "Default large context window"},
		{262144, "256K (262,144)", "Qwen / Kimi / long-context"},
		{400000, "400K (400,000)", "GPT-5 / extended context"},
		{1000000, "1M (1,000,000)", "Ultra-long context (Claude/Gemini/GPT-4.1)"},
	}
	cur := a.cfg.NativeAgent.ContextWindow
	if provID != "" {
		if p, ok := a.cfg.NativeAgent.Providers[provID]; ok {
			cur = p.ContextWindow
		}
	}
	applyVal := func(val int) {
		if val != 0 && (val < 8192 || val > 2000000) {
			a.notify("Context window must be 0 (auto) or between 8K and 2M tokens")
			return
		}
		if provID != "" {
			if len(a.cfg.NativeAgent.Providers) == 0 {
				a.cfg.NativeAgent.Providers = config.DefaultNativeAgentProviders()
			}
			p := a.cfg.NativeAgent.Providers[provID]
			p.ContextWindow = val
			if modelID != "" {
				for i := range p.Models {
					if strings.EqualFold(strings.TrimSpace(p.Models[i].ID), modelID) {
						p.Models[i].ContextWindow = val
					}
				}
			}
			a.cfg.NativeAgent.Providers[provID] = p
		} else {
			a.cfg.NativeAgent.ContextWindow = val
		}
		a.persistNativeAgentConfig()
		a.applyNativeRuntimeConfigNow()
		if val == 0 {
			a.notify("Context window: Auto (model default)")
		} else {
			a.notify("Context window set to " + formatCompactTokens(val) + " tokens")
		}
		if returnToConfig {
			if provID != "" {
				a.openAgentConfigModal(agentTabProviders, provID)
			} else {
				a.openAgentConfigModal(agentTabHarness, "h:ctxWin")
			}
		}
	}
	items := make([]item, 0, len(presets)+1)
	selected := 0
	for i, pr := range presets {
		pr := pr
		lbl := pr.label
		if pr.val == cur {
			lbl += " (active)"
			selected = i
		}
		items = append(items, item{
			Label:  lbl,
			Detail: pr.desc,
			Action: func() { applyVal(pr.val) },
		})
	}
	items = append(items, item{
		Label:  "Custom…",
		Detail: "Enter custom size (e.g. 256k, 500000, 1m, or auto)",
		Action: func() {
			def := ""
			if cur > 0 {
				def = strconv.Itoa(cur)
			}
			a.prompt("Context Window Tokens (8K–2M, or auto)", def, func(val string) {
				n, err := parseTokenSizeInput(val)
				if err != nil {
					a.notify(err.Error())
					return
				}
				applyVal(n)
			})
		},
	})
	title := "Context Window Size"
	if provID != "" {
		title = "Context Window · " + provID
	}
	a.setModal(&modal{
		Title:      title,
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Selected:   selected,
		Hint:       "Enter applies immediately · Esc closes",
	})
}

func (a *App) chooseNativeAgentMaxOutput(provID string, returnToConfig bool) {
	presets := []struct {
		val   int
		label string
		desc  string
	}{
		{0, "Auto (model / default)", "Use catalog or 16K fallback"},
		{4096, "4K (4,096)", "Short responses"},
		{8192, "8K (8,192)", "Standard output"},
		{16384, "16K (16,384)", "Default large output"},
		{32768, "32K (32,768)", "Long code generation"},
		{65536, "64K (65,536)", "Maximum extended output"},
	}
	cur := a.cfg.NativeAgent.MaxOutputTokens
	if provID != "" {
		if p, ok := a.cfg.NativeAgent.Providers[provID]; ok {
			cur = p.MaxOutputTokens
		}
	}
	applyVal := func(val int) {
		if val != 0 && (val < 256 || val > 200000) {
			a.notify("Max output tokens must be 0 (auto) or between 256 and 200K")
			return
		}
		if provID != "" {
			if len(a.cfg.NativeAgent.Providers) == 0 {
				a.cfg.NativeAgent.Providers = config.DefaultNativeAgentProviders()
			}
			p := a.cfg.NativeAgent.Providers[provID]
			p.MaxOutputTokens = val
			a.cfg.NativeAgent.Providers[provID] = p
		} else {
			a.cfg.NativeAgent.MaxOutputTokens = val
		}
		a.persistNativeAgentConfig()
		a.applyNativeRuntimeConfigNow()
		if val == 0 {
			a.notify("Max output tokens: Auto (default)")
		} else {
			a.notify("Max output tokens set to " + formatCompactTokens(val))
		}
		if returnToConfig {
			if provID != "" {
				a.openAgentConfigModal(agentTabProviders, provID)
			} else {
				a.openAgentConfigModal(agentTabHarness, "h:maxOut")
			}
		}
	}
	items := make([]item, 0, len(presets)+1)
	selected := 0
	for i, pr := range presets {
		pr := pr
		lbl := pr.label
		if pr.val == cur {
			lbl += " (active)"
			selected = i
		}
		items = append(items, item{
			Label:  lbl,
			Detail: pr.desc,
			Action: func() { applyVal(pr.val) },
		})
	}
	items = append(items, item{
		Label:  "Custom…",
		Detail: "Enter custom max output tokens (256–200K, or auto)",
		Action: func() {
			def := ""
			if cur > 0 {
				def = strconv.Itoa(cur)
			}
			a.prompt("Max Output Tokens (256–200K, or auto)", def, func(val string) {
				n, err := parseTokenSizeInput(val)
				if err != nil {
					a.notify(err.Error())
					return
				}
				applyVal(n)
			})
		},
	})
	a.setModal(&modal{
		Title:      "Max Output Tokens",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Selected:   selected,
		Hint:       "Enter applies immediately · Esc closes",
	})
}

func (a *App) chooseNativeAgentEffortModal(returnToConfig bool) {
	cur := strings.ToLower(strings.TrimSpace(a.cfg.NativeAgent.ReasoningEffort))
	opts := []struct{ id, label, desc string }{
		{"", "off", "Disabled (fastest, lowest token cost)"},
		{"low", "low", "Light reasoning (~2k tokens)"},
		{"medium", "medium", "Balanced reasoning (~4k tokens)"},
		{"high", "high", "Deep reasoning (~8k tokens)"},
		{"max", "max", "Maximum reasoning (~16k tokens)"},
	}
	items := make([]item, 0, len(opts))
	selected := 0
	for i, o := range opts {
		o := o
		lbl := o.label
		if cur == o.id {
			lbl += " (active)"
			selected = i
		}
		items = append(items, item{
			Label:  lbl,
			Detail: o.desc,
			Action: func() {
				a.setNativeAgentEffort(o.id)
				if returnToConfig {
					a.openAgentConfigModal(agentTabHarness, "h:effort")
				}
			},
		})
	}
	a.setModal(&modal{
		Title:      "Select Reasoning Effort",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Selected:   selected,
		Hint:       "Enter selects effort · Esc closes",
	})
}

func (a *App) chooseNativeAgentModeModal(returnToConfig bool) {
	cur := a.cfg.NativeAgent.EffectiveMode()
	opts := []struct{ id, label, desc string }{
		{"auto", "Auto", "Read/edit workspace; safe read-only commands auto-run, risky commands prompt"},
		{"plan", "Plan", "Read-only exploration & structured planning (no file edits or shell commands)"},
		{"ask", "Ask", "Strictly read-only Q&A using path-guarded read, search, Git & LSP tools"},
		{"bypass", "Bypass", "Full auto inside workspace: skips tool & command confirmation prompts (keeps workspace trust & PathGuard)"},
	}
	items := make([]item, 0, len(opts))
	selected := 0
	for i, o := range opts {
		o := o
		lbl := o.label
		if cur == o.id {
			lbl += " (active)"
			selected = i
		}
		items = append(items, item{
			Label:  lbl,
			Detail: o.desc,
			Action: func() {
				a.cfg.NativeAgent.DefaultMode = o.id
				a.persistNativeAgentConfig()
				if a.acp != nil {
					a.applyACPModeChoice(o.id, o.label)
				}
				if returnToConfig {
					a.openAgentConfigModal(agentTabHarness, "h:mode")
				}
			},
		})
	}
	a.setModal(&modal{
		Title:      "Select Default Agent Mode",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Selected:   selected,
		Hint:       "Enter selects mode · Esc closes",
	})
}

func (a *App) openNativeAgentContextQuickMenu() {
	st := a.ensureACP()
	na := a.cfg.NativeAgent
	if len(na.Providers) == 0 {
		na.Providers = config.DefaultNativeAgentProviders()
		a.cfg.NativeAgent = na
	}
	pid, pcfg, model := config.ResolveActiveNativeProvider(na, a.cfg.AgentSecrets)
	mi := llm.ResolveModelInfoWithOverrides(model, pcfg, na.ContextWindow, na.MaxOutputTokens)
	win := st.nativeCtxWindow
	if win <= 0 {
		win = mi.ContextWindow
	}
	pct := 0
	if win > 0 {
		pct = min(100, st.nativeLastPrompt*100/win)
	}
	autoComp := na.EffectiveAutoCompact()
	items := []item{
		{
			Label:  fmt.Sprintf("Context Window: %s tokens", formatCompactTokens(win)),
			Detail: "Change active context window size (64K / 128K / 200K / 400K / 1M / custom)",
			Action: func() {
				a.chooseNativeAgentContextWindow(pid, model, false)
			},
		},
		{
			Label:  fmt.Sprintf("Max Output Tokens: %s", formatCompactTokens(mi.MaxOutputTokens)),
			Detail: "Configure reserved output token limit",
			Action: func() {
				a.chooseNativeAgentMaxOutput(pid, false)
			},
		},
		{
			Label:  fmt.Sprintf("Auto-Compact: %s (threshold %.0f%%)", onOff(autoComp), na.EffectiveCompactionThreshold()*100),
			Detail: "Toggle automatic 2-stage context compaction (micro-prune + tail-preserving summary)",
			Action: func() {
				next := !a.cfg.NativeAgent.EffectiveAutoCompact()
				a.cfg.NativeAgent.AutoCompact = config.BoolPtr(next)
				a.persistNativeAgentConfig()
				a.applyNativeRuntimeConfigNow()
				a.notify("Auto-Compact: " + onOff(next))
			},
		},
		{
			Label:  "Compact Context Now (/compact)",
			Detail: "Summarize older turns while keeping the latest work intact",
			Action: func() {
				a.compactNativeAgentContext()
			},
		},
	}
	a.setModal(&modal{
		Title:      "Context & Auto-Compact",
		Subtitle:   fmt.Sprintf("Usage: %s / %s (%d%%) · Model: %s", formatCompactTokens(st.nativeLastPrompt), formatCompactTokens(win), pct, nonEmpty(model, "none")),
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "Enter selects action · Esc closes",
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
				a.fetchNativeAgentModelsAndPick(provID, true)
				return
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

// chooseNativeAgentSessions opens the split-pane Session History browser for the
// active agent (SunBook Native Agent or External ACP Agent) in the current workspace.
func (a *App) chooseNativeAgentSessions() {
	if a.acp != nil && a.acp.agentID != "" && !isNativeAgentID(a.acp.agentID) {
		a.openACPHistoryModal("")
		return
	}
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
	st := a.acp
	a.withACPSession(st, func() {
		a.sendNativeAgentPrompt("/compact")
	})
}
