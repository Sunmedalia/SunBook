package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
)

const (
	defaultOutputMaxBytes = 16 * 1024
	headKeepBytes         = 4 * 1024
	tailKeepBytes         = 11 * 1024
)

// FileDiff records a single file change produced by a tool call for UI & Review.
type FileDiff struct {
	Path      string
	OldText   string
	OldExists bool
	NewText   string
	Added     int
	Removed   int
}

// ToolOutput is the structured result returned by Tool.Execute.
type ToolOutput struct {
	Text      string
	IsError   bool
	Title     string
	Locations []acp.ToolCallLocation
	Diffs     []FileDiff
	TermTail  string
	SpillPath string
	Metadata  map[string]any
}

// SubagentRequest is passed by spawn_subagent to the harness orchestrator.
type SubagentRequest struct {
	Role     string
	Prompt   string
	MaxSteps int
}

// ExecContext provides host services and harness callbacks to a tool execution.
type ExecContext struct {
	Host                     agent.HostEnv
	Mode                     string // "auto" | "plan" | "bypass" | "ask" | "review" (legacy "code" -> "auto")
	AgentName                string
	ScratchDir               string
	SensitiveFilePolicy      string
	RequireCommandPermission bool
	BypassPermissions        bool
	SandboxCommands          bool
	AutoLSPVerify            bool
	AllowSubagent            bool

	OnStreamTail      func(tail string)
	OnPlanUpdate      func(entries []acp.PlanEntry)
	RecordBeforeWrite func(ctx context.Context, absPath string) error
	BuildRepoMap      func(ctx context.Context, focusPaths []string, maxTokens int) (string, error)
	SpawnSubagent     func(ctx context.Context, req SubagentRequest) (string, error)
	LoadSkill         func(ctx context.Context, name string) (string, error)
	ReadMCPResource   func(ctx context.Context, serverID, uri string) (string, string, error)
}

// Tool defines one callable ACI primitive in the Native Agent harness.
type Tool interface {
	Name() string
	Description() string
	Kind() string // "read" | "edit" | "execute" | "search" | "think" | "other"
	ReadOnly() bool
	Schema() json.RawMessage
	Execute(ctx context.Context, ec *ExecContext, rawInput json.RawMessage) ToolOutput
}

// Registry holds built-in and dynamically attached (e.g. MCP) tools.
// All operations are safe for concurrent use while MCP servers attach/detach.
type Registry struct {
	mu    sync.RWMutex
	order []string
	byID  map[string]Tool
}

func NewRegistry(tools ...Tool) *Registry {
	r := &Registry{byID: make(map[string]Tool, len(tools))}
	for _, t := range tools {
		r.Register(t)
	}
	return r
}

func (r *Registry) Register(t Tool) {
	if t == nil || t.Name() == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byID == nil {
		r.byID = make(map[string]Tool)
	}
	if _, exists := r.byID[t.Name()]; !exists {
		r.order = append(r.order, t.Name())
	}
	r.byID[t.Name()] = t
}

func (r *Registry) Unregister(name string) {
	if name == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byID[name]; !exists {
		return
	}
	delete(r.byID, name)
	for i, n := range r.order {
		if n == name {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
}

// UnregisterWhere removes every tool matching pred.
func (r *Registry) UnregisterWhere(pred func(Tool) bool) int {
	if pred == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := 0
	kept := r.order[:0]
	for _, name := range r.order {
		t := r.byID[name]
		if t != nil && pred(t) {
			delete(r.byID, name)
			removed++
			continue
		}
		kept = append(kept, name)
	}
	r.order = kept
	return removed
}

func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.byID[name]
	return t, ok
}

// Names returns registered tool names in registration order.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.order...)
}

// SpecsForMode returns tool schemas allowed in mode ("auto", "plan", "bypass",
// "ask", "review"; legacy "code" maps to "auto"). Built-in tools retain their
// canonical order while dynamically registered MCP tools are sorted alphabetically
// so concurrent MCP connects/reconnects never churn the prompt cache prefix.
func (r *Registry) SpecsForMode(mode string, allowSubagent bool) []llm.ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	builtins := make([]llm.ToolSpec, 0, len(r.order))
	var mcpSpecs []llm.ToolSpec
	for _, name := range r.order {
		t := r.byID[name]
		if !AllowedInMode(t, mode, allowSubagent) {
			continue
		}
		spec := llm.ToolSpec{
			Name:        t.Name(),
			Description: t.Description(),
			InputSchema: t.Schema(),
		}
		if strings.HasPrefix(name, "mcp__") {
			mcpSpecs = append(mcpSpecs, spec)
		} else {
			builtins = append(builtins, spec)
		}
	}
	if len(mcpSpecs) > 1 {
		sort.Slice(mcpSpecs, func(i, j int) bool { return mcpSpecs[i].Name < mcpSpecs[j].Name })
	}
	return append(builtins, mcpSpecs...)
}

// AllowedInMode enforces mode-level capability boundaries deterministically.
func AllowedInMode(t Tool, mode string, allowSubagent bool) bool {
	if t == nil {
		return false
	}
	if t.Name() == "spawn_subagent" && !allowSubagent {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "plan":
		return t.ReadOnly() || t.Name() == "update_plan"
	case "ask", "review":
		return t.ReadOnly()
	default: // "auto", "bypass", legacy "code"
		return true
	}
}

// DefaultRegistry builds the standard SunBook IDE-native ACI toolset.
func DefaultRegistry() *Registry {
	return NewRegistry(
		ReadFileTool{},
		EditFileTool{},
		WriteFileTool{},
		ListFilesTool{},
		SearchFilesTool{},
		CodeIntelTool{},
		GitInspectTool{},
		RunCommandTool{},
		UpdatePlanTool{},
		SpawnSubagentTool{},
		LoadSkillTool{},
	)
}

var spillSeq atomic.Uint64

// ShapeOutput enforces SWE-agent ACI bounded-output discipline: if text exceeds
// maxBytes, it keeps head + tail, surfaces high-signal error/failure lines from
// the omitted middle, and spills the complete output into scratchDir with an
// actionable file pointer so the model never suffers context blow-up.
func ShapeOutput(text, scratchDir, tag string, maxBytes int) (shaped string, spillPath string) {
	if maxBytes <= 0 {
		maxBytes = defaultOutputMaxBytes
	}
	if len(text) <= maxBytes {
		return text, ""
	}
	head := headKeepBytes
	tail := tailKeepBytes
	if head+tail >= maxBytes {
		head = maxBytes / 3
		tail = maxBytes - head - 256
		if tail < 256 {
			tail = maxBytes / 2
			head = maxBytes - tail
		}
	}
	headStr := validUTF8Prefix(text, head)
	tailStr := validUTF8Suffix(text, tail)

	// Extract high-signal error/failure lines from the omitted middle so the
	// first compiler error or failing assertion isn't hidden in a spill file.
	midStart := len(headStr)
	midEnd := len(text) - len(tailStr)
	var signalBlock string
	if midEnd > midStart {
		signalBudget := min(maxBytes/5, 3072)
		if signalBudget >= 256 {
			startLine := strings.Count(text[:midStart], "\n") + 1
			signalBlock = extractOmittedSignalLines(text[midStart:midEnd], startLine, 18, signalBudget)
			if signalBlock != "" {
				// Carve signal block space out of head/tail to stay within budget.
				trim := len(signalBlock)
				tailTrim := min(trim*2/3, max(0, tail-1024))
				headTrim := min(trim-tailTrim, max(0, head-512))
				if tailTrim > 0 || headTrim > 0 {
					head -= headTrim
					tail -= tailTrim
					headStr = validUTF8Prefix(text, head)
					tailStr = validUTF8Suffix(text, tail)
				}
			}
		}
	}

	omitted := len(text) - len(headStr) - len(tailStr)
	totalLines := strings.Count(text, "\n") + 1

	note := fmt.Sprintf("\n\n... [output truncated: %d bytes omitted across %d total lines", omitted, totalLines)
	if scratchDir != "" {
		if err := os.MkdirAll(scratchDir, 0700); err == nil {
			safeTag := sanitizeTag(tag)
			fname := fmt.Sprintf("%s-%d.txt", safeTag, spillSeq.Add(1))
			full := filepath.Join(scratchDir, fname)
			if err := os.WriteFile(full, []byte(text), 0600); err == nil {
				spillPath = full
				note += fmt.Sprintf("; full output saved to %s (page through it with read_file path=<that path> start_line=N)", full)
			}
		}
	}
	note += "] ..."
	if signalBlock != "" {
		note += "\n" + signalBlock
	}
	note += "\n\n"
	return headStr + note + tailStr, spillPath
}

func extractOmittedSignalLines(mid string, startLine, maxLines, maxBytes int) string {
	if mid == "" || maxLines <= 0 || maxBytes <= 0 {
		return ""
	}
	var sb strings.Builder
	const header = "Key error/failure lines from omitted middle:\n"
	sb.WriteString(header)
	seen := make(map[string]bool, maxLines)
	kept := 0
	lineNo := startLine
	rest := mid
	for len(rest) > 0 && kept < maxLines {
		var line string
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			line = rest[:nl]
			rest = rest[nl+1:]
		} else {
			line = rest
			rest = ""
		}
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if trimmed != "" && isHighSignalErrorLine(trimmed) && !seen[trimmed] {
			seen[trimmed] = true
			snippet := trimmed
			if len(snippet) > 220 {
				snippet = validUTF8Prefix(snippet, 220) + "…"
			}
			entry := fmt.Sprintf("  L%d: %s\n", lineNo, snippet)
			if sb.Len()+len(entry) > maxBytes {
				break
			}
			sb.WriteString(entry)
			kept++
		}
		lineNo++
	}
	if kept == 0 {
		return ""
	}
	return strings.TrimRight(sb.String(), "\n")
}

var errorSignalKeywords = []string{
	"error", "fail", "failed", "fatal", "panic", "exception", "traceback", "assertion",
}

func isHighSignalErrorLine(trimmed string) bool {
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "--- fail:") ||
		strings.HasPrefix(lower, "fail\t") ||
		strings.Contains(lower, "undefined:") ||
		strings.Contains(lower, "syntaxerror") ||
		strings.Contains(lower, "typeerror") ||
		strings.Contains(lower, "referenceerror") ||
		strings.Contains(lower, "segmentation fault") {
		return true
	}
	for _, kw := range errorSignalKeywords {
		if containsSignalOutsideZeroCount(trimmed, lower, kw) {
			return true
		}
	}
	return false
}

func isSignalWordBoundary(raw, lower string, pos, end int) bool {
	leftOK := pos == 0 ||
		(!isASCIIIdentByte(lower[pos-1])) ||
		(len(raw) == len(lower) && raw[pos] >= 'A' && raw[pos] <= 'Z' && raw[pos-1] >= 'a' && raw[pos-1] <= 'z')
	rightOK := end >= len(lower) || !isASCIIIdentByte(lower[end])
	return leftOK && rightOK
}

func isASCIIIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func containsSignalOutsideZeroCount(raw, lower, kw string) bool {
	sameLen := len(raw) == len(lower)
	for start := 0; start < len(lower); {
		rel := strings.Index(lower[start:], kw)
		if rel < 0 {
			return false
		}
		pos := start + rel
		after := pos + len(kw)
		if after < len(lower) && lower[after] == 's' {
			after++
		}
		if sameLen && !isSignalWordBoundary(raw, lower, pos, after) {
			start = pos + 1
			continue
		}
		// Skip benign zero counts like "0 errors", "0 failed", "errors: 0".
		if isZeroCountContext(lower, pos, pos+len(kw)) {
			start = pos + 1
			continue
		}
		return true
	}
	return false
}

func isZeroCountContext(lower string, pos, end int) bool {
	p := pos
	for p > 0 && (lower[p-1] == ' ' || lower[p-1] == '\t') {
		p--
	}
	if p > 0 && lower[p-1] == '0' && (p < 2 || !isASCIIIdentByte(lower[p-2])) {
		return true
	}
	q := end
	if q < len(lower) && lower[q] == 's' {
		q++
	}
	if q < len(lower) && (lower[q] == ':' || lower[q] == '=') {
		q++
		for q < len(lower) && (lower[q] == ' ' || lower[q] == '\t') {
			q++
		}
		if q < len(lower) && lower[q] == '0' && (q+1 >= len(lower) || !isASCIIIdentByte(lower[q+1])) {
			return true
		}
	}
	return false
}

func validUTF8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && (s[i]&0xC0) == 0x80 {
		i--
	}
	return s[:i]
}

func validUTF8Suffix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := len(s) - maxBytes
	for i < len(s) && (s[i]&0xC0) == 0x80 {
		i++
	}
	return s[i:]
}

func sanitizeTag(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 24 {
			break
		}
	}
	if b.Len() == 0 {
		return "tool"
	}
	return b.String()
}

func relDisplay(root, abs string, isRemote bool) string {
	if isRemote {
		trimmed := strings.TrimPrefix(abs, strings.TrimSuffix(root, "/")+"/")
		if trimmed != abs {
			return strings.TrimPrefix(trimmed, "/")
		}
		return abs
	}
	if rel, err := filepath.Rel(root, abs); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return abs
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
