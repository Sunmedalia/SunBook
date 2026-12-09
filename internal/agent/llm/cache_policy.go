package llm

import "strings"

// ApplyCachePolicy decorates req with provider-aware KV prompt cache breakpoints
// without mutating the caller's slices in place.
//
// Strategy (aligned with Anthropic Prompt Caching hierarchy: tools -> system -> messages):
//   - Anthropic (max 4 ephemeral breakpoints total):
//     1) Last tool schema (1 breakpoint, applied by encodeAnthropicTools when tools exist)
//     2) End of the static system prefix (1 breakpoint): placed on the last non-empty
//        SystemSection that opts in via CachePoint=true (or the last non-empty section
//        when none explicitly opt in), avoiding wasting a breakpoint on a tiny section 0
//        below Anthropic's 1024/2048-token cache minimum and leaving dynamic mode sections
//        uncached after the static prefix.
//     3-4) Trailing conversation history (up to 2 breakpoints): placed on the penultimate
//        and final non-empty user/tool messages so every step hits the prior breakpoint
//        while writing the new incremental turn delta into cache.
//   - OpenAI (Chat / Responses): prefix stability is automatic; preserve SessionAffinity
//     as prompt_cache_key on OpenAI endpoints without injecting Anthropic-specific markers.
//   - Gemini: implicit prefix caching benefits from byte-identical prefixes; avoid churn.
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
		// Pick a single optimal system breakpoint: the last non-empty section
		// explicitly flagged CachePoint=true, falling back to the last non-empty
		// section when callers did not pre-tag static vs dynamic sections.
		lastTagged := -1
		lastNonEmpty := -1
		for i := range out.SystemSections {
			if strings.TrimSpace(out.SystemSections[i].Text) == "" {
				out.SystemSections[i].CachePoint = false
				continue
			}
			lastNonEmpty = i
			if out.SystemSections[i].CachePoint {
				lastTagged = i
			}
			out.SystemSections[i].CachePoint = false
		}
		sysIdx := lastTagged
		if sysIdx < 0 {
			sysIdx = lastNonEmpty
		}
		sysMarked := 0
		if sysIdx >= 0 {
			out.SystemSections[sysIdx].CachePoint = true
			sysMarked = 1
		}

		// Remaining breakpoints (max 4 total; 1 reserved for last tool when tools exist).
		msgBudget := 4 - sysMarked
		if len(out.Tools) > 0 && msgBudget > 1 {
			msgBudget--
		}
		if msgBudget > 2 {
			msgBudget = 2
		}

		// Mark the last msgBudget user/tool messages on their final cacheable content part.
		marked := 0
		for i := len(out.Messages) - 1; i >= 0 && marked < msgBudget; i-- {
			m := &out.Messages[i]
			if m.Role != RoleUser && m.Role != RoleTool {
				continue
			}
			for j := len(m.Parts) - 1; j >= 0; j-- {
				p := &m.Parts[j]
				if p.Type == "thinking" || p.Type == "redacted_thinking" {
					continue
				}
				if p.Type == "text" && p.Text == "" {
					continue
				}
				p.CachePoint = true
				marked++
				break
			}
		}
	}
	return out
}
