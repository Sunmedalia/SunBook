package harness

import (
	"context"
	"fmt"
	"strings"
	"time"

	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/tools"
	"sunbook/internal/config"
)

// runSubagent executes a narrow, isolated child agent loop with a clean context
// window, restricted tool permissions, bounded step count, and optional fast
// provider/model routing. Nested subagents are strictly disallowed.
//
// parentMode is the mode of the turn that spawned the subagent; a subagent can
// never gain capabilities its parent does not have (verify, which may run
// commands, requires a writable workspace and a parent in code mode).
func (s *Session) runSubagent(ctx context.Context, parentMode string, req tools.SubagentRequest) (string, error) {
	return s.runSubagentWithConfig(ctx, parentMode, s.runtimeConfigSnapshot(), req)
}

func (s *Session) runSubagentWithConfig(ctx context.Context, parentMode string, cfgSnap config.NativeAgentConfig, req tools.SubagentRequest) (string, error) {
	role := strings.ToLower(strings.TrimSpace(req.Role))
	if role == "" {
		role = "explore"
	}
	switch role {
	case "explore", "review", "verify":
	default:
		return "", fmt.Errorf("unsupported subagent role %q", req.Role)
	}
	if role == "verify" && (!config.IsWritableMode(parentMode) || s.host.ReadOnly()) {
		return "", fmt.Errorf("subagent role \"verify\" may run commands and is only available when the parent session is in auto or bypass mode on a writable workspace (current mode: %s); use role \"explore\" or \"review\" instead", parentMode)
	}
	maxSteps := req.MaxSteps
	if maxSteps <= 0 {
		maxSteps = tools.DefaultSubagentMaxSteps
	}
	if maxSteps > tools.MaxSubagentMaxSteps {
		maxSteps = tools.MaxSubagentMaxSteps
	}

	s.mu.Lock()
	subProvider := s.subagentProvider
	subModel := s.subagentModel
	if subProvider == nil {
		subProvider = s.provider
	}
	if strings.TrimSpace(subModel) == "" {
		subModel = s.model
	}
	s.mu.Unlock()
	if subProvider == nil || subModel == "" {
		return "", fmt.Errorf("no LLM provider/model configured for subagent")
	}

	subID := fmt.Sprintf("sub-%s-%s", role, randomHex(3))
	s.emit(Event{
		Kind:         EventSubagentStart,
		SubagentID:   subID,
		SubagentRole: role,
		Title:        fmt.Sprintf("Subagent[%s] (%s)", role, subModel),
		Text:         req.Prompt,
	})

	mode := "ask"
	rolePrompt := ""
	switch role {
	case "explore":
		mode = "ask"
		rolePrompt = "You are an isolated EXPLORE subagent. Inspect the codebase thoroughly using read-only tools and return a concise, factual report citing exact file paths, line numbers, and symbol names."
	case "review":
		mode = "review"
		rolePrompt = "You are an isolated CODE REVIEW subagent. Audit recent changes and relevant files critically for bugs, race conditions, edge cases, and missing tests. Report concrete actionable findings with file:line citations."
	case "verify":
		mode = "auto"
		if strings.EqualFold(strings.TrimSpace(parentMode), "bypass") {
			mode = "bypass"
		}
		rolePrompt = "You are an isolated VERIFICATION subagent. Inspect diagnostics and run read-only/test verification commands (do NOT edit source files). Report pass/fail results and exact failure outputs."
	}

	subReg := buildSubagentRegistry(s.registry, role)

	sysSections := []llm.SystemSection{
		{Text: rolePrompt, CachePoint: true},
		{Text: fmt.Sprintf("Workspace root: %s (OS: %s)", s.host.WorkspaceRoot(), s.host.TargetOS()), CachePoint: true},
	}
	messages := []llm.Message{
		{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: "text", Text: req.Prompt}}},
	}

	var finalText strings.Builder
	var subUsage llm.Usage
	toolSpecs := subReg.SpecsForMode(mode, false)

	streamRetries := 0
	doom := &DoomLoopDetector{}
	finished := false
	budgetPaused := false
	maxCostUSD := func() float64 {
		return s.effectiveMaxCostUSD()
	}
	for step := 1; step <= maxSteps; step++ {
		if err := ctx.Err(); err != nil {
			s.emit(Event{Kind: EventSubagentDone, SubagentID: subID, SubagentRole: role, IsError: true, Text: "cancelled"})
			return "", err
		}
		if s.costBudgetExceeded(maxCostUSD()) {
			budgetPaused = true
			break
		}
		var assistantText strings.Builder
		var thinkingParts, pendingCalls []llm.ContentPart
		var argErrs []string
		u, stopReason, err := subProvider.Stream(ctx, llm.StreamRequest{
			Model:           subModel,
			SystemSections:  sysSections,
			Messages:        messages,
			Tools:           toolSpecs,
			ReasoningEffort: "low",
		}, func(ev llm.StreamEvent) {
			switch ev.Kind {
			case llm.EventTextDelta:
				assistantText.WriteString(ev.Text)
			case llm.EventThinkingBlockDone:
				if b := thinkingBlockPart(ev); b != nil {
					thinkingParts = append(thinkingParts, *b)
				}
			case llm.EventToolCallDone:
				pendingCalls = append(pendingCalls, toolUsePart(ev))
				argErrs = append(argErrs, invalidArgsReason(ev))
			}
		})
		subUsage.Add(u)
		s.recordSubagentUsage(u)
		if err != nil && ctx.Err() == nil && isRetryableStreamError(err) && streamRetries < maxStreamRetries {
			streamRetries++
			if sleepCtx(ctx, time.Duration(streamRetries)*streamRetryBackoff) {
				step--
				continue
			}
		}
		if err != nil {
			s.emit(Event{Kind: EventSubagentDone, SubagentID: subID, SubagentRole: role, IsError: true, Text: err.Error()})
			return "", err
		}

		aParts := append([]llm.ContentPart(nil), thinkingParts...)
		if assistantText.Len() > 0 {
			aParts = append(aParts, llm.ContentPart{Type: "text", Text: assistantText.String()})
		}
		aParts = append(aParts, pendingCalls...)
		messages = append(messages, llm.Message{Role: llm.RoleAssistant, Parts: aParts})

		if len(pendingCalls) == 0 || stopReason != "tool_use" {
			finalText.WriteString(assistantText.String())
			finished = true
			break
		}

		bypass := strings.EqualFold(strings.TrimSpace(parentMode), "bypass")
		sensPolicy := cfgSnap.EffectiveSensitiveFilePolicy()
		reqPerm := cfgSnap.EffectiveRequireCommandPermission()
		if bypass {
			sensPolicy = "allow"
			reqPerm = false
		}
		ec := &tools.ExecContext{
			Host:                     s.host,
			Mode:                     mode,
			AgentName:                s.agentName + " (" + role + ")",
			ScratchDir:               s.scratchDir,
			SensitiveFilePolicy:      sensPolicy,
			RequireCommandPermission: reqPerm,
			BypassPermissions:        bypass,
			SandboxCommands:          cfgSnap.SandboxCommands,
			AutoLSPVerify:            false,
			AllowSubagent:            false,
			RecordBeforeWrite:        s.recordBeforeWrite,
			BuildRepoMap: func(c context.Context, focus []string, maxTok int) (string, error) {
				return BuildRepoMap(c, s.host, focus, maxTok)
			},
		}
		outputs := make([]tools.ToolOutput, len(pendingCalls))
		runParallelSafeBatches(ctx, len(pendingCalls), func(ci int) bool {
			return isParallelSafeToolCall(subReg, pendingCalls[ci], argErrs[ci])
		}, func(ci int) {
			call := pendingCalls[ci]
			t, ok := subReg.Get(call.ToolName)
			var out tools.ToolOutput
			if ctx.Err() != nil {
				out = tools.ToolOutput{IsError: true, Text: "cancelled"}
			} else if argErrs[ci] != "" {
				out = invalidArgsOutput(call.ToolName, argErrs[ci])
			} else if !ok {
				out = tools.ToolOutput{IsError: true, Text: fmt.Sprintf("tool %q not allowed for subagent role %q", call.ToolName, role)}
			} else {
				// Same deterministic PreToolUse/PostToolUse hook gate as the main loop.
				out = s.runToolGated(ctx, t, call, ec, nil)
			}
			outputs[ci] = out
		})
		resultParts := make([]llm.ContentPart, 0, len(pendingCalls))
		doomHalt := false
		for ci, call := range pendingCalls {
			out := outputs[ci]
			t, ok := subReg.Get(call.ToolName)
			nudge, halt := doom.ObserveCall(call.ToolName, call.Input, ok && t.ReadOnly(), len(out.Diffs) > 0, out.IsError, out.Text)
			if nudge != "" {
				out.Text += "\n\n" + nudge
			}
			if halt {
				doomHalt = true
			}
			resultParts = append(resultParts, llm.ContentPart{
				Type:       "tool_result",
				ToolCallID: call.ToolCallID,
				ToolName:   call.ToolName,
				Text:       out.Text,
				IsError:    out.IsError,
			})
		}
		messages = append(messages, llm.Message{Role: llm.RoleTool, Parts: resultParts})
		if doomHalt {
			break
		}
	}

	// Graceful wrap-up (as in pi-subagents): when the step budget or a loop
	// guardrail ends the loop mid-investigation, ask once more without tools so
	// the evidence gathered so far is summarized instead of being discarded.
	// Skip the wrap-up call if the shared per-turn cost budget is already spent.
	if !finished && !budgetPaused && strings.TrimSpace(finalText.String()) == "" && ctx.Err() == nil && !s.costBudgetExceeded(maxCostUSD()) {
		messages = append(messages, llm.Message{Role: llm.RoleUser, Parts: []llm.ContentPart{{Type: "text", Text: subagentWrapUpPrompt}}})
		var wrapText strings.Builder
		u, _, err := subProvider.Stream(ctx, llm.StreamRequest{
			Model:           subModel,
			SystemSections:  sysSections,
			Messages:        messages,
			ReasoningEffort: "low",
		}, func(ev llm.StreamEvent) {
			if ev.Kind == llm.EventTextDelta {
				wrapText.WriteString(ev.Text)
			}
		})
		subUsage.Add(u)
		s.recordSubagentUsage(u)
		if err == nil {
			finalText.WriteString(wrapText.String())
		}
	}

	report := strings.TrimSpace(finalText.String())
	if report == "" {
		if budgetPaused || s.costBudgetExceeded(maxCostUSD()) {
			report = fmt.Sprintf("Subagent[%s] paused: reached maxCostUSDPerTurn budget ($%.2f).", role, maxCostUSD())
		} else {
			report = fmt.Sprintf("Subagent[%s] reached its step limit (%d) without a final summary.", role, maxSteps)
		}
	}
	s.emit(Event{
		Kind:         EventSubagentDone,
		SubagentID:   subID,
		SubagentRole: role,
		Title:        fmt.Sprintf("Subagent[%s] finished (%d in / %d out)", role, subUsage.TotalPromptTokens(), subUsage.OutputTokens),
		Text:         report,
		Usage:        &subUsage,
	})
	return report, nil
}

// subagentWrapUpPrompt forces a final tool-free report when a subagent runs out
// of steps or trips a loop guardrail.
const subagentWrapUpPrompt = "Your step budget for this delegated task is exhausted (or you were repeating yourself). Do NOT call any more tools. Write your final report now based only on the evidence you already gathered: concrete findings with file:line citations, what you verified, and any open gaps or uncertainties the parent agent should follow up on."

// subagentDeniedTools are never exposed to subagents even if they report ReadOnly.
var subagentDeniedTools = map[string]bool{
	"edit_file":      true,
	"write_file":     true,
	"spawn_subagent": true,
	"update_plan":    true,
}

// buildSubagentRegistry builds a strict WHITELIST registry for a subagent role:
// only built-in tools reporting ReadOnly()==true, plus run_command for the
// verify role (callers must have already authorized verify). MCP tools, edits,
// plan updates, and nested subagents are never included.
func buildSubagentRegistry(parent *tools.Registry, role string) *tools.Registry {
	subReg := tools.NewRegistry()
	for _, spec := range parent.SpecsForMode("auto", true) {
		t, ok := parent.Get(spec.Name)
		if !ok {
			continue
		}
		name := t.Name()
		if strings.HasPrefix(name, "mcp__") || subagentDeniedTools[name] {
			continue
		}
		if name == "run_command" {
			if role == "verify" {
				subReg.Register(t)
			}
			continue
		}
		if t.ReadOnly() {
			subReg.Register(t)
		}
	}
	return subReg
}

// recordSubagentUsage records subagent token usage in session telemetry and
// charges its estimated cost to the shared parent turn budget.
func (s *Session) recordSubagentUsage(u llm.Usage) {
	s.recordUsage(u, 0)
	s.turnCostNano.Add(u.EstimatedCostNano)
}
