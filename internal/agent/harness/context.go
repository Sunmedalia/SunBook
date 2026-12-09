package harness

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/agent/skills"
	"sunbook/internal/config"
)

const (
	maxProjectMemoryBytes = 24 * 1024
	microCompactKeepTail  = 6
	microCompactMinBytes  = 2048
)

// ProjectMemory holds progressively discovered project instructions & skill stubs.
type ProjectMemory struct {
	Instructions string
	SkillStubs   string
	Sources      []string
}

// LoadProjectMemory discovers repository instructions (SUNBOOK.md, AGENTS.md,
// CLAUDE.md, .sunbook/rules/*.md) and skill metadata stubs using bounded reads.
func LoadProjectMemory(ctx context.Context, host agent.HostEnv) ProjectMemory {
	return LoadProjectMemoryWithSkills(ctx, host, nil)
}

// LoadProjectMemoryWithSkills discovers repository instructions and formats
// progressive-disclosure skill stubs from catalog (falling back to workspace scan when nil).
func LoadProjectMemoryWithSkills(ctx context.Context, host agent.HostEnv, catalog *skills.Catalog) ProjectMemory {
	root := host.WorkspaceRoot()
	ws := host.Backend()
	var pm ProjectMemory
	var instBuf strings.Builder
	remaining := maxProjectMemoryBytes

	tryFile := func(rel string) {
		if remaining <= 256 {
			return
		}
		abs := joinHostPath(root, rel, host.IsRemote())
		prev, err := ws.ReadPreview(ctx, abs, int64(min(remaining, 12*1024)))
		if err != nil || len(prev.Data) == 0 {
			return
		}
		text := strings.TrimSpace(string(prev.Data))
		if text == "" {
			return
		}
		fmt.Fprintf(&instBuf, "### Project Instructions (%s)\n%s\n\n", rel, text)
		pm.Sources = append(pm.Sources, rel)
		remaining -= len(text)
	}

	for _, name := range []string{"SUNBOOK.md", "AGENTS.md", "CLAUDE.md"} {
		tryFile(name)
	}

	// Load .sunbook/rules/*.md in deterministic order.
	rulesDir := joinHostPath(root, ".sunbook/rules", host.IsRemote())
	if entries, err := ws.ReadDir(ctx, rulesDir); err == nil {
		var names []string
		for _, e := range entries {
			if !e.IsDir && strings.HasSuffix(strings.ToLower(e.Name), ".md") {
				names = append(names, e.Name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			tryFile(".sunbook/rules/" + name)
		}
	}

	if catalog != nil {
		pm.SkillStubs = catalog.FormatPromptCatalog()
	} else {
		// Fallback progressive skill disclosure when called standalone without a Catalog.
		skillsDir := joinHostPath(root, ".sunbook/skills", host.IsRemote())
		if entries, err := ws.ReadDir(ctx, skillsDir); err == nil {
			var skillLines []string
			for _, e := range entries {
				if !e.IsDir {
					continue
				}
				rel := ".sunbook/skills/" + e.Name + "/SKILL.md"
				abs := joinHostPath(root, rel, host.IsRemote())
				prev, perr := ws.ReadPreview(ctx, abs, 2048)
				if perr != nil || len(prev.Data) == 0 {
					continue
				}
				desc := extractSkillSummary(string(prev.Data))
				skillLines = append(skillLines, fmt.Sprintf("- **%s** (`%s`): %s", e.Name, rel, desc))
			}
			sort.Strings(skillLines)
			if len(skillLines) > 0 {
				pm.SkillStubs = "### Available Workspace Skills (call load_skill or read SKILL.md when relevant)\n" + strings.Join(skillLines, "\n")
			}
		}
	}

	pm.Instructions = strings.TrimSpace(instBuf.String())
	return pm
}

func extractSkillSummary(md string) string {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(strings.ToLower(t), "description:") {
			return strings.TrimSpace(t[len("description:"):])
		}
	}
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || t == "---" || strings.HasPrefix(t, "#") {
			continue
		}
		if len(t) > 140 {
			return t[:140] + "…"
		}
		return t
	}
	return "Workspace skill instructions"
}

func joinHostPath(root, rel string, isRemote bool) string {
	if isRemote {
		return strings.TrimRight(root, "/") + "/" + strings.TrimLeft(rel, "/")
	}
	return filepath.Join(root, filepath.FromSlash(rel))
}

// BuildSystemSections assembles cache-friendly, layered system prompt sections:
//   - Section 0 (static, CachePoint=false): core SunBook Native Agent harness prompt + ACI rules
//   - Section 1 (session-static, CachePoint=true): workspace env + AGENTS.md/rules/skills + session-pinned RepoMap
//     (single cache breakpoint at the end of the static prefix covers Tools + Section 0 + Section 1)
//   - Section 2 (dynamic, CachePoint=false): active mode directive so switching between Plan/Auto/Bypass
//     never invalidates the static prefix above it.
func BuildSystemSections(mode string, host agent.HostEnv, pm ProjectMemory, repoMap string) []llm.SystemSection {
	core := strings.TrimSpace(`You are SunBook Native Agent, an IDE-native autonomous software engineering agent running inside SunBook.

Core Operating Rules:
1. Verify before claiming: inspect real code with tools before proposing changes, and run tests/build checks after edits whenever possible.
2. Fast reading & Hashline editing discipline:
   - read_file supports start_line/end_line, multiple disjoint ranges in one call, and batch multi-file reads (files=[...]). Batch independent read-only calls together.
   - read_file and search_files annotate every line as LINE:HASH| content (e.g. 42:a3f1| func foo()).
   - Prefer edit_file with hashline anchors (start_anchor / end_anchor) for surgical, drift-free edits; exact old_string/new_string is also supported.
   - edit_file returns fresh LINE:HASH| anchors around modified lines — reuse them directly instead of re-reading unchanged regions.
   - Use write_file with mode="create_only" for new files, mode="append" to append without rewriting, or mode="overwrite" for full replacement.
   - Inspect any LSP diagnostics automatically returned by edit_file/write_file and fix newly introduced errors immediately.
3. Leverage IDE-native tools: use code_intel (outline, repo_map, diagnostics, definition, references, hover) and search_files before resorting to shell grep.
4. Use update_plan for multi-step work, keeping one step in_progress at a time.
5. When a listed Skill applies to the task, call load_skill(name=...) first and follow its instructions; when MCP resources are relevant, use mcp_read_resource.
6. Delegate broad read-only codebase exploration or review to spawn_subagent when helpful so your main context stays focused.
7. Respect security boundaries: never attempt to escape the workspace root or modify .git internals.`)

	var proj strings.Builder
	fmt.Fprintf(&proj, "Workspace root: %s\nTarget OS: %s", host.WorkspaceRoot(), host.TargetOS())
	if host.IsRemote() {
		proj.WriteString(" (Remote-SSH)")
	}
	if pm.Instructions != "" {
		proj.WriteString("\n\n")
		proj.WriteString(pm.Instructions)
	}
	if pm.SkillStubs != "" {
		proj.WriteString("\n\n")
		proj.WriteString(pm.SkillStubs)
	}
	if strings.TrimSpace(repoMap) != "" {
		proj.WriteString("\n\n")
		proj.WriteString(strings.TrimSpace(repoMap))
	}

	normMode, ok := config.NormalizeAgentMode(mode)
	if !ok || normMode == "" {
		normMode = "auto"
	}
	var modeDirective string
	switch normMode {
	case "plan":
		modeDirective = "CURRENT MODE: PLAN (READ-ONLY). Research the codebase thoroughly using parallel read-only tools and update_plan, then produce a concrete, actionable implementation plan (Goal, Files to Change, Step-by-Step Design, Risks, and Verification). Do NOT attempt to edit files or run mutating commands."
	case "bypass":
		modeDirective = "CURRENT MODE: BYPASS (AUTONOMOUS — PERMISSION PROMPTS BYPASSED). You have direct authorization to read, edit files, and run workspace commands without interactive confirmation prompts. Work methodically, verify edits with diagnostics/tests, stay strictly inside the workspace boundary, and conclude with a concise summary of changes and verification results."
	case "ask":
		modeDirective = "CURRENT MODE: ASK (STRICTLY READ-ONLY). Answer questions accurately grounded in workspace code without modifying files or running shell commands. Batch parallel read-only tool calls (read_file with files/ranges, search_files, list_files, git_inspect, code_intel, and explore subagents) to inspect code quickly in minimal turns."
	case "review":
		modeDirective = "CURRENT MODE: REVIEW (READ-ONLY). Inspect diffs and code critically for bugs, regressions, security issues, and missing tests without modifying files."
	default: // "auto"
		modeDirective = "CURRENT MODE: AUTO. You may read, plan, edit files, and run verification commands (read-only commands run automatically; mutating commands follow approval policy). Batch independent reads, use edit_file's returned anchors for follow-up edits, verify with LSP diagnostics/tests, and finish with a clear summary of changes."
	}

	return []llm.SystemSection{
		{Text: core, CachePoint: false},
		{Text: proj.String(), CachePoint: true},
		{Text: modeDirective, CachePoint: false},
	}
}

// MicroCompactUpTo applies pressure-gated non-destructive pruning on a copy of
// messages, compacting oversized tool_result payloads ONLY for indices < cutoff.
// Keeping cutoff fixed (0 during normal operation) keeps the prompt prefix
// byte-identical across turns and preserves provider KV cache hit rates.
func MicroCompactUpTo(messages []llm.Message, cutoff int) ([]llm.Message, int) {
	if cutoff <= 0 || len(messages) == 0 {
		return messages, 0
	}
	if cutoff > len(messages) {
		cutoff = len(messages)
	}
	var out []llm.Message
	compactedCount := 0
	for i := 0; i < cutoff; i++ {
		m := messages[i]
		if m.Role != llm.RoleTool {
			continue
		}
		var newParts []llm.ContentPart
		for j, p := range m.Parts {
			if p.Type == "tool_result" && len(p.Text) > microCompactMinBytes {
				if newParts == nil {
					newParts = append([]llm.ContentPart(nil), m.Parts...)
				}
				preview := safeUTF8Prefix(p.Text, 240)
				if nl := strings.LastIndexByte(preview, '\n'); nl > 80 {
					preview = preview[:nl]
				}
				newParts[j].Text = fmt.Sprintf("%s\n... [pruned %s output: %d bytes omitted; re-run tool if full text is needed]",
					preview, p.ToolName, len(p.Text)-len(preview))
				compactedCount++
			}
		}
		if newParts != nil {
			if out == nil {
				out = append([]llm.Message(nil), messages...)
			}
			out[i] = llm.Message{Role: m.Role, Parts: newParts}
		}
	}
	if out == nil {
		return messages, 0
	}
	return out, compactedCount
}

// MicroCompact applies MicroCompactUpTo keeping the recent tail untouched.
func MicroCompact(messages []llm.Message) ([]llm.Message, int) {
	if len(messages) <= microCompactKeepTail {
		return messages, 0
	}
	return MicroCompactUpTo(messages, len(messages)-microCompactKeepTail)
}

func estimateSingleMessageTokens(m llm.Message) int {
	total := 6
	for _, p := range m.Parts {
		total += llm.EstimateTokens(p.Text) + llm.EstimateTokens(string(p.Input)) + llm.EstimateTokens(p.ToolName) + 6
	}
	return total
}

// SelectCompactionSplit chooses splitIdx in [1..len(msgs)] such that msgs[:splitIdx]
// is summarized into the compaction handoff and msgs[splitIdx:] is preserved verbatim.
// It always respects tool_use/tool_result pairing (never starting the preserved tail
// on an orphaned RoleTool message) and guarantees forward progress.
func SelectCompactionSplit(msgs []llm.Message, tailTokenBudget int) int {
	n := len(msgs)
	if n <= 1 {
		return n
	}
	if tailTokenBudget <= 0 {
		return n
	}
	// Walk backward keeping recent messages within tailTokenBudget, but always
	// compact at least half the history (or at least 1 message for short histories).
	minCompact := 1
	if n >= 6 {
		minCompact = max(2, n/2)
	}
	splitIdx := n
	used := 0
	for i := n - 1; i >= minCompact; i-- {
		tok := estimateSingleMessageTokens(msgs[i])
		if splitIdx < n && used+tok > tailTokenBudget {
			break
		}
		used += tok
		splitIdx = i
	}
	// Never leave an orphaned RoleTool at the start of the preserved tail.
	for splitIdx < n && msgs[splitIdx].Role == llm.RoleTool {
		if splitIdx-1 >= minCompact && msgs[splitIdx-1].Role == llm.RoleAssistant {
			splitIdx--
			break
		}
		splitIdx++
	}
	// Avoid starting the preserved tail with a lone RoleAssistant containing only
	// tool_use without a matching user turn if we can cleanly step past or before it;
	// RoleAssistant following NodeCompaction (RoleUser) is valid as long as its
	// paired RoleTool is kept in the tail (which the loop above already ensures).
	if splitIdx < 1 {
		splitIdx = 1
	}
	if splitIdx > n {
		splitIdx = n
	}
	return splitIdx
}

// BuildCompactionTranscript formats messages into a bounded UTF-8-safe transcript
// that retains both the opening goal/handoff prefix and the most recent activity.
func BuildCompactionTranscript(msgs []llm.Message, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = 64 * 1024
	}
	var transcript strings.Builder
	for _, m := range msgs {
		fmt.Fprintf(&transcript, "[%s]\n", strings.ToUpper(string(m.Role)))
		for _, p := range m.Parts {
			switch p.Type {
			case "text":
				txt := p.Text
				if len(txt) > 4000 {
					txt = safeUTF8Prefix(txt, 2500) + "\n… [truncated] …\n" + safeUTF8Suffix(txt, 1200)
				}
				transcript.WriteString(txt)
				transcript.WriteByte('\n')
			case "tool_use":
				args := string(p.Input)
				if len(args) > 400 {
					args = safeUTF8Prefix(args, 400) + "…"
				}
				fmt.Fprintf(&transcript, "-> call %s(%s)\n", p.ToolName, args)
			case "tool_result":
				txt := p.Text
				if len(txt) > 900 {
					txt = safeUTF8Prefix(txt, 500) + "\n…\n" + safeUTF8Suffix(txt, 300)
				}
				fmt.Fprintf(&transcript, "<- result %s (err=%v): %s\n", p.ToolName, p.IsError, txt)
			}
		}
		transcript.WriteByte('\n')
	}
	raw := transcript.String()
	if len(raw) <= maxBytes {
		return raw
	}
	// Preserve opening 20% (initial User Goal / prior handoff) + latest 78% (recent work).
	headCap := maxBytes / 5
	tailCap := maxBytes - headCap - 96
	if tailCap < 1024 {
		return safeUTF8Suffix(raw, maxBytes)
	}
	return safeUTF8Prefix(raw, headCap) +
		"\n\n... [middle transcript omitted for compaction budget] ...\n\n" +
		safeUTF8Suffix(raw, tailCap)
}

// BuildExtractiveFallbackSummary builds a deterministic 6-section handoff summary
// without calling an LLM, used as a resilient safety net if LLM summarization fails
// during emergency overflow recovery.
func BuildExtractiveFallbackSummary(msgs []llm.Message, focus string) string {
	var userGoal string
	var latestUser string
	var filesMentioned []string
	seenFile := map[string]bool{}
	var recentTools []string
	var recentErrors []string

	for _, m := range msgs {
		switch m.Role {
		case llm.RoleUser:
			for i := len(m.Parts) - 1; i >= 0; i-- {
				if m.Parts[i].Type == "text" && strings.TrimSpace(m.Parts[i].Text) != "" {
					t := strings.TrimSpace(m.Parts[i].Text)
					if userGoal == "" {
						userGoal = safeUTF8Prefix(t, 400)
					}
					latestUser = safeUTF8Prefix(t, 400)
					break
				}
			}
		case llm.RoleAssistant:
			for _, p := range m.Parts {
				if p.Type == "tool_use" {
					entry := p.ToolName
					if len(p.Input) > 0 {
						arg := safeUTF8Prefix(string(p.Input), 140)
						entry += "(" + arg + ")"
						// Extract rough "path":"..." hits.
						if idx := strings.Index(arg, `"path":"`); idx >= 0 {
							rest := arg[idx+len(`"path":"`):]
							if end := strings.IndexByte(rest, '"'); end > 0 {
								fp := rest[:end]
								if !seenFile[fp] && len(filesMentioned) < 20 {
									seenFile[fp] = true
									filesMentioned = append(filesMentioned, fp)
								}
							}
						}
					}
					recentTools = append(recentTools, entry)
				}
			}
		case llm.RoleTool:
			for _, p := range m.Parts {
				if p.Type == "tool_result" && p.IsError && strings.TrimSpace(p.Text) != "" {
					line, _, _ := strings.Cut(strings.TrimSpace(p.Text), "\n")
					recentErrors = append(recentErrors, p.ToolName+": "+safeUTF8Prefix(line, 180))
				}
			}
		}
	}
	if len(recentTools) > 12 {
		recentTools = recentTools[len(recentTools)-12:]
	}
	if len(recentErrors) > 5 {
		recentErrors = recentErrors[len(recentErrors)-5:]
	}

	var sb strings.Builder
	sb.WriteString("## 1. User Goal\n")
	if userGoal != "" {
		sb.WriteString(userGoal + "\n")
	} else {
		sb.WriteString("(continued session)\n")
	}
	if focus != "" {
		fmt.Fprintf(&sb, "Compaction focus: %s\n", focus)
	}
	sb.WriteString("\n## 2. Key Files & Symbols Discovered\n")
	if len(filesMentioned) > 0 {
		for _, f := range filesMentioned {
			fmt.Fprintf(&sb, "- `%s`\n", f)
		}
	} else {
		sb.WriteString("- (re-inspect workspace files as needed)\n")
	}
	sb.WriteString("\n## 3. Completed Changes\n")
	if len(recentTools) > 0 {
		for _, t := range recentTools {
			fmt.Fprintf(&sb, "- %s\n", t)
		}
	} else {
		sb.WriteString("- (no tool actions recorded before compaction)\n")
	}
	sb.WriteString("\n## 4. Verification & Diagnostics Status\n")
	if len(recentErrors) > 0 {
		for _, e := range recentErrors {
			fmt.Fprintf(&sb, "- Error: %s\n", e)
		}
	} else {
		sb.WriteString("- No recent tool errors captured; re-run diagnostics/tests after edits.\n")
	}
	sb.WriteString("\n## 5. Active Constraints & Decisions\n- Generated via deterministic extractive fallback to recover context capacity.\n")
	sb.WriteString("\n## 6. Immediate Next Steps\n")
	if latestUser != "" && latestUser != userGoal {
		fmt.Fprintf(&sb, "- Address latest user instruction: %s\n", latestUser)
	} else {
		sb.WriteString("- Continue from preserved recent messages.\n")
	}
	return sb.String()
}

func safeUTF8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

func safeUTF8Suffix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := len(s) - maxBytes
	for cut < len(s) && (s[cut]&0xC0) == 0x80 {
		cut++
	}
	return s[cut:]
}

const compactionSystemPrompt = `You are a Context Compaction Specialist for a coding agent harness.
Summarize the earlier conversation history so the agent can seamlessly continue without losing critical engineering state.
Output strictly in this structured 6-section Markdown format (be concise, exact, and preserve exact file paths, line numbers, symbol names, user decisions, and unresolved errors):

## 1. User Goal
## 2. Key Files & Symbols Discovered
## 3. Completed Changes
## 4. Verification & Diagnostics Status
## 5. Active Constraints & Decisions
## 6. Immediate Next Steps`
