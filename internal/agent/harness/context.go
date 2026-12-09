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
)

const (
	maxProjectMemoryBytes = 24 * 1024
	microCompactKeepTail  = 6
	microCompactMinBytes  = 1400
	// microCompactChunk quantizes the compaction cutoff so it only advances in
	// fixed steps; the compacted prefix stays byte-identical across steps and
	// keeps the provider prompt cache warm.
	microCompactChunk = 8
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
//   - Section 0 (static, CachePoint=true): core SunBook Native Agent harness prompt + ACI rules + mode rules
//   - Section 1 (project-static, CachePoint=true): workspace env + AGENTS.md/rules/skills + Tree-sitter RepoMap
func BuildSystemSections(mode string, host agent.HostEnv, pm ProjectMemory, repoMap string) []llm.SystemSection {
	core := strings.TrimSpace(`You are SunBook Native Agent, an IDE-native autonomous software engineering agent running inside SunBook.

Core Operating Rules:
1. Verify before claiming: inspect real code with tools before proposing changes, and run tests/build checks after edits whenever possible.
2. Editing discipline (Hashline ACI):
   - read_file and search_files annotate every line as LINE:HASH| content (e.g. 42:a3f1| func foo()).
   - Prefer edit_file with hashline anchors (start_anchor / end_anchor) for surgical, drift-free edits; exact old_string/new_string is also supported.
   - Never guess hashes or line numbers; if an anchor is stale, re-read the updated snippet.
   - Check any LSP diagnostics automatically returned by edit_file and fix newly introduced errors immediately.
3. Leverage IDE-native tools: use code_intel (outline, repo_map, diagnostics, definition, references, hover) and search_files before resorting to shell grep.
4. Use update_plan for multi-step work, keeping one step in_progress at a time.
5. When a listed Skill applies to the task, call load_skill(name=...) first and follow its instructions; when MCP resources are relevant, use mcp_read_resource.
6. Delegate broad read-only codebase exploration or review to spawn_subagent when helpful so your main context stays focused.
7. Respect security boundaries: never attempt to escape the workspace root or modify .git internals.`)

	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "plan":
		core += "\n\nCURRENT MODE: PLAN (READ-ONLY). Research the codebase thoroughly and produce a clear, concrete implementation plan. Do NOT attempt to modify files or execute mutating commands."
	case "ask":
		core += "\n\nCURRENT MODE: ASK (READ-ONLY). Answer questions accurately based on the codebase without modifying files."
	case "review":
		core += "\n\nCURRENT MODE: REVIEW (READ-ONLY). Inspect diffs and code critically for bugs, regressions, security issues, and missing tests without modifying files."
	default:
		core += "\n\nCURRENT MODE: CODE. You may read, plan, edit files, and run approved verification commands."
	}

	sections := []llm.SystemSection{
		{Text: core, CachePoint: true},
	}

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
	sections = append(sections, llm.SystemSection{
		Text:       proj.String(),
		CachePoint: true,
	})
	return sections
}

// MicroCompact applies Tier-1 non-destructive context compaction on a copy of
// messages: older large tool outputs beyond the recent tail are replaced with
// compact previews so long multi-step turns stay sharp without losing history.
func MicroCompact(messages []llm.Message) ([]llm.Message, int) {
	if len(messages) <= microCompactKeepTail {
		return messages, 0
	}
	cutoff := ((len(messages) - microCompactKeepTail) / microCompactChunk) * microCompactChunk
	if cutoff <= 0 {
		return messages, 0
	}
	out := make([]llm.Message, len(messages))
	compactedCount := 0
	for i, m := range messages {
		if i >= cutoff || m.Role != llm.RoleTool {
			out[i] = m
			continue
		}
		parts := make([]llm.ContentPart, len(m.Parts))
		for j, p := range m.Parts {
			if p.Type == "tool_result" && len(p.Text) > microCompactMinBytes {
				preview := p.Text[:240]
				if nl := strings.LastIndexByte(preview, '\n'); nl > 80 {
					preview = preview[:nl]
				}
				p.Text = fmt.Sprintf("%s\n... [micro-compacted %s output: %d bytes omitted; re-run tool if full text is needed]",
					preview, p.ToolName, len(p.Text)-len(preview))
				compactedCount++
			}
			parts[j] = p
		}
		out[i] = llm.Message{Role: m.Role, Parts: parts}
	}
	return out, compactedCount
}

const compactionSystemPrompt = `You are a Context Compaction Specialist for a coding agent harness.
Summarize the conversation history so the agent can seamlessly continue without losing critical engineering state.
Output strictly in this structured 6-section Markdown format (be concise, exact, and preserve exact file paths, line numbers, symbol names, and error messages):

## 1. User Goal
## 2. Key Files & Symbols Discovered
## 3. Completed Changes
## 4. Verification & Diagnostics Status
## 5. Active Constraints & Decisions
## 6. Immediate Next Steps`
