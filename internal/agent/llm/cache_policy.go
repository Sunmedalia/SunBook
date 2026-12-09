package llm

import "strings"

// ApplyCachePolicy decorates req with provider-aware KV prompt cache breakpoints
// without mutating the caller's slices in place.
//
// Strategy (inspired by Anthropic Prompt Caching & OpenCode cache-policy):
//   - Anthropic: place up to 4 ephemeral cache breakpoints:
//     1) Static system prefix (SystemSections[0])
//     2) Project context section (SystemSections[1], if present)
//     3) Last tool schema (handled by Anthropic serializer)
//     4) Stable conversation history tail (2nd-to-last & last non-system turns)
//   - OpenAI (Chat / Responses): prefix stability is automatic; preserve SessionAffinity
//     as prompt_cache_key without injecting Anthropic-specific markers.
//   - Gemini: avoid moving-tail cache breakpoints that cause cache churn.
func ApplyCachePolicy(kind string, req StreamRequest) StreamRequest {
	out := req
	out.SystemSections = append([]SystemSection(nil), req.SystemSections...)
	out.Messages = make([]Message, len(req.Messages))
	for i, m := range req.Messages {
		parts := append([]ContentPart(nil), m.Parts...)
		for j := range parts {
			parts[j].CachePoint = false
		}
		out.Messages[i] = Message{Role: m.Role, Parts: parts}
	}

	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "anthropic":
		// Mark up to 2 system sections (static core + repo/project memory).
		sysMarked := 0
		for i := range out.SystemSections {
			if strings.TrimSpace(out.SystemSections[i].Text) == "" {
				continue
			}
			if sysMarked < 2 {
				out.SystemSections[i].CachePoint = true
				sysMarked++
			}
		}
		// Remaining breakpoints (max 4 total; 1 reserved for last tool when tools exist).
		msgBudget := 4 - sysMarked
		if len(out.Tools) > 0 && msgBudget > 1 {
			msgBudget--
		}
		if msgBudget > 2 {
			msgBudget = 2
		}
		// Mark the last msgBudget user/tool messages (whose final content part carries cache_control).
		marked := 0
		for i := len(out.Messages) - 1; i >= 0 && marked < msgBudget; i-- {
			m := &out.Messages[i]
			if len(m.Parts) == 0 {
				continue
			}
			if m.Role == RoleUser || m.Role == RoleTool {
				m.Parts[len(m.Parts)-1].CachePoint = true
				marked++
			}
		}
	}
	return out
}
