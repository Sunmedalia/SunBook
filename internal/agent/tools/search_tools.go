package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"sunbook/internal/acp"
	"sunbook/internal/search"
)

// --- list_files ---

type ListFilesTool struct{}

func (ListFilesTool) Name() string   { return "list_files" }
func (ListFilesTool) Kind() string   { return "search" }
func (ListFilesTool) ReadOnly() bool { return true }
func (ListFilesTool) Description() string {
	return "List workspace files (respects ignore rules) with optional subdirectory or glob pattern filter."
}
func (ListFilesTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "dir": {"type": "string", "description": "Optional subdirectory relative to workspace root"},
    "glob": {"type": "string", "description": "Optional filename/path glob pattern (e.g. *.go, internal/*)"},
    "limit": {"type": "integer", "description": "Max entries to return (default 200, max 500)"}
  }
}`)
}

func (ListFilesTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Dir   string `json:"dir"`
		Glob  string `json:"glob"`
		Limit int    `json:"limit"`
	}
	_ = json.Unmarshal(raw, &in)
	limit := in.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	targetRoot := ec.Host.WorkspaceRoot()
	if strings.TrimSpace(in.Dir) != "" {
		resolved, err := ec.Host.PathGuard().ResolveDir(ctx, in.Dir)
		if err != nil {
			return ToolOutput{IsError: true, Text: fmt.Sprintf("list_files denied: %v", err)}
		}
		targetRoot = resolved
	}
	files, err := ec.Host.Backend().ListFiles(ctx, targetRoot)
	if err != nil {
		return ToolOutput{IsError: true, Text: fmt.Sprintf("list_files failed: %v", err)}
	}
	pattern := strings.TrimSpace(in.Glob)
	var matched []string
	for _, f := range files {
		rel := relDisplay(ec.Host.WorkspaceRoot(), f, ec.Host.IsRemote())
		if pattern != "" {
			ok1, _ := filepath.Match(pattern, filepath.Base(rel))
			ok2, _ := filepath.Match(pattern, rel)
			if !ok1 && !ok2 && !strings.Contains(strings.ToLower(rel), strings.ToLower(strings.Trim(pattern, "*"))) {
				continue
			}
		}
		matched = append(matched, rel)
	}
	sort.Strings(matched)
	total := len(matched)
	if len(matched) > limit {
		matched = matched[:limit]
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Files (%d shown / %d total):\n", len(matched), total)
	for _, m := range matched {
		sb.WriteString(m)
		sb.WriteByte('\n')
	}
	if total > limit {
		fmt.Fprintf(&sb, "... (%d more; narrow with \"dir\" or \"glob\")\n", total-limit)
	}
	title := "List files"
	if in.Dir != "" {
		title += ": " + in.Dir
	}
	return ToolOutput{Title: title, Text: sb.String()}
}

// --- search_files ---

type SearchFilesTool struct{}

func (SearchFilesTool) Name() string   { return "search_files" }
func (SearchFilesTool) Kind() string   { return "search" }
func (SearchFilesTool) ReadOnly() bool { return true }
func (SearchFilesTool) Description() string {
	return "Search text or regex across the workspace using SunBook's ripgrep/RE2 engine. Returns file:LINE:HASH| matches ready for direct edit_file."
}
func (SearchFilesTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "Search query (literal by default, or regex when regex=true)"},
    "regex": {"type": "boolean", "description": "Interpret query as RE2 regular expression"},
    "case_sensitive": {"type": "boolean", "description": "Match case strictly"},
    "whole_word": {"type": "boolean", "description": "Match whole words only"},
    "include": {"type": "string", "description": "Optional comma-separated include path globs (e.g. *.go,internal/*)"},
    "exclude": {"type": "string", "description": "Optional comma-separated exclude path globs"},
    "limit": {"type": "integer", "description": "Max hits to return (default 80, max 200)"}
  },
  "required": ["query"]
}`)
}

func (SearchFilesTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Query         string `json:"query"`
		Regex         bool   `json:"regex"`
		CaseSensitive bool   `json:"case_sensitive"`
		WholeWord     bool   `json:"whole_word"`
		Include       string `json:"include"`
		Exclude       string `json:"exclude"`
		Limit         int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Query) == "" {
		return ToolOutput{IsError: true, Text: "search_files requires non-empty \"query\"."}
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 80
	}
	if limit > 200 {
		limit = 200
	}
	opts := search.Options{
		Case:    in.CaseSensitive,
		Word:    in.WholeWord,
		Regex:   in.Regex,
		Include: in.Include,
		Exclude: in.Exclude,
	}
	hits, truncated, err := ec.Host.Backend().Search(ctx, ec.Host.WorkspaceRoot(), in.Query, opts, nil)
	if len(hits) > limit {
		hits = hits[:limit]
		truncated = true
	}
	if err != nil {
		return ToolOutput{IsError: true, Title: "Search: " + in.Query, Text: fmt.Sprintf("search_files failed: %v", err)}
	}
	// Never let search leak contents of files read_file would block or gate.
	hiddenSensitive := map[string]bool{}
	if ec.SensitiveFilePolicy != "allow" {
		kept := hits[:0]
		for _, h := range hits {
			rel := relDisplay(ec.Host.WorkspaceRoot(), h.Path, ec.Host.IsRemote())
			if acp.IsSensitiveReadPath(rel) {
				hiddenSensitive[rel] = true
				continue
			}
			kept = append(kept, h)
		}
		hits = kept
	}
	sensitiveNote := ""
	if len(hiddenSensitive) > 0 {
		names := make([]string, 0, len(hiddenSensitive))
		for n := range hiddenSensitive {
			names = append(names, n)
		}
		sort.Strings(names)
		sensitiveNote = fmt.Sprintf("\n(Matches in %d sensitive file(s) were withheld by policy: %s. Use read_file to request access if truly required.)\n", len(names), strings.Join(names, ", "))
	}
	if len(hits) == 0 {
		return ToolOutput{Title: "Search: " + in.Query, Text: fmt.Sprintf("No matches for %q.%s", in.Query, sensitiveNote)}
	}

	var sb strings.Builder
	var locs []acp.ToolCallLocation
	seenFile := map[string]bool{}
	fmt.Fprintf(&sb, "Matches for %q (%d hit(s)", in.Query, len(hits))
	if truncated {
		sb.WriteString(", truncated")
	}
	sb.WriteString("):\n")

	lastPath := ""
	for _, h := range hits {
		rel := relDisplay(ec.Host.WorkspaceRoot(), h.Path, ec.Host.IsRemote())
		if rel != lastPath {
			fmt.Fprintf(&sb, "\n%s:\n", rel)
			lastPath = rel
		}
		lineNo := h.Line + 1 // search.Hit.Line is 0-based
		lineText := strings.TrimRight(h.Text, "\r\n")
		fmt.Fprintf(&sb, "  %d:%s| %s\n", lineNo, LineHash(lineText), lineText)
		if !seenFile[h.Path] && len(locs) < 12 {
			seenFile[h.Path] = true
			ln := lineNo
			locs = append(locs, acp.ToolCallLocation{Path: h.Path, Line: &ln})
		}
	}
	sb.WriteString(sensitiveNote)
	body, spill := ShapeOutput(sb.String(), ec.ScratchDir, "search", 24*1024)
	return ToolOutput{
		Title:     fmt.Sprintf("Search %q (%d hits)", in.Query, len(hits)),
		Text:      body,
		SpillPath: spill,
		Locations: locs,
	}
}
