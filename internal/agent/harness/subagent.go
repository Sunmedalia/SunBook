package harness

import (
	"context"
	"fmt"
	"strings"

	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/tools"
)

// runSubagent executes a narrow, isolated child agent loop with a clean context
// window, restricted tool permissions, bounded step count, and optional fast
// provider/model routing. Nested subagents are strictly disallowed.
func (s *Session) runSubagent(ctx context.Context, req tools.SubagentRequest) (string, error) {
	role := strings.ToLower(strings.TrimSpace(req.Role))
	if role == "" {
		role = "explore"
	}
	maxSteps := req.MaxSteps
	if maxSteps <= 0 || maxSteps > 16 {
		maxSteps = 10
	}

	subProvider := s.subagentProvider
	subModel := s.subagentModel
	if subProvider == nil {
		subProvider = s.provider
	}
	if strings.TrimSpace(subModel) == "" {
		subModel = s.model
	}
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
		mode = "code"
		rolePrompt = "You are an isolated VERIFICATION subagent. Inspect diagnostics and run read-only/test verification commands (do NOT edit source files). Report pass/fail results and exact failure outputs."
	}

	// Build restricted tool registry for subagent (never allow edits or nested subagents).
	subReg := tools.NewRegistry()
	for _, spec := range s.registry.SpecsForMode(mode, false) {
		t, ok := s.registry.Get(spec.Name)
		if !ok {
			continue
		}
		if t.Name() == "edit_file" || t.Name() == "write_file" || t.Name() == "spawn_subagent" || t.Name() == "update_plan" {
			continue
		}
		if role != "verify" && t.Name() == "run_command" {
			continue
		}
		subReg.Register(t)
	}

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

	for step := 1; step <= maxSteps; step++ {
		if err := ctx.Err(); err != nil {
			s.emit(Event{Kind: EventSubagentDone, SubagentID: subID, SubagentRole: role, IsError: true, Text: "cancelled"})
			return "", err
		}
		var assistantText strings.Builder
		var pendingCalls []llm.ContentPart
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
			case llm.EventToolCallDone:
				pendingCalls = append(pendingCalls, llm.ContentPart{
					Type:       "tool_use",
					ToolCallID: ev.ToolCallID,
					ToolName:   ev.ToolName,
					Input:      ev.Args,
				})
			}
		})
		subUsage.Add(u)
		s.recordUsage(u, 0)
		if err != nil {
			s.emit(Event{Kind: EventSubagentDone, SubagentID: subID, SubagentRole: role, IsError: true, Text: err.Error()})
			return "", err
		}

		var aParts []llm.ContentPart
		if assistantText.Len() > 0 {
			aParts = append(aParts, llm.ContentPart{Type: "text", Text: assistantText.String()})
		}
		aParts = append(aParts, pendingCalls...)
		messages = append(messages, llm.Message{Role: llm.RoleAssistant, Parts: aParts})

		if len(pendingCalls) == 0 || stopReason != "tool_use" {
			finalText.WriteString(assistantText.String())
			break
		}

		ec := &tools.ExecContext{
			Host:                     s.host,
			Mode:                     mode,
			AgentName:                s.agentName + " (" + role + ")",
			ScratchDir:               s.scratchDir,
			SensitiveFilePolicy:      s.cfg.EffectiveSensitiveFilePolicy(),
			RequireCommandPermission: s.cfg.EffectiveRequireCommandPermission(),
			SandboxCommands:          s.cfg.SandboxCommands,
			AutoLSPVerify:            false,
			AllowSubagent:            false,
			BuildRepoMap: func(c context.Context, focus []string, maxTok int) (string, error) {
				return BuildRepoMap(c, s.host, focus, maxTok)
			},
		}
		var resultParts []llm.ContentPart
		for _, call := range pendingCalls {
			t, ok := subReg.Get(call.ToolName)
			var out tools.ToolOutput
			if !ok {
				out = tools.ToolOutput{IsError: true, Text: fmt.Sprintf("tool %q not allowed for subagent role %q", call.ToolName, role)}
			} else {
				out = t.Execute(ctx, ec, call.Input)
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
	}

	report := strings.TrimSpace(finalText.String())
	if report == "" {
		report = fmt.Sprintf("Subagent[%s] reached its step limit (%d) without a final summary.", role, maxSteps)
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
