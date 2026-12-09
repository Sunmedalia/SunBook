package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"sunbook/internal/acp"
	gitservice "sunbook/internal/git"
)

// GitInspectTool provides safe, shell-free, read-only Git inspection over workspace.Backend.
type GitInspectTool struct{}

func (GitInspectTool) Name() string   { return "git_inspect" }
func (GitInspectTool) Kind() string   { return "read" }
func (GitInspectTool) ReadOnly() bool { return true }
func (GitInspectTool) Description() string {
	return "Inspect repository Git state safely without invoking a shell: status, diff, log, or blame."
}
func (GitInspectTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {"type": "string", "enum": ["status", "diff", "log", "blame"]},
    "path": {"type": "string", "description": "Optional workspace-relative path (required for blame; optional filter for diff/log)"},
    "staged": {"type": "boolean", "description": "For action=diff: inspect staged index diff instead of worktree diff"},
    "limit": {"type": "integer", "description": "Max entries for log/blame (default 20)"}
  },
  "required": ["action"]
}`)
}

func (GitInspectTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Action string `json:"action"`
		Path   string `json:"path"`
		Staged bool   `json:"staged"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Action) == "" {
		return ToolOutput{IsError: true, Text: "git_inspect requires \"action\" (status, diff, log, or blame)."}
	}
	ws := ec.Host.Backend()
	root := ec.Host.WorkspaceRoot()

	switch in.Action {
	case "status":
		st, err := ws.GitReadStatus(ctx, root)
		if err != nil {
			return ToolOutput{IsError: true, Title: "Git status", Text: fmt.Sprintf("git status failed: %v", err)}
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Branch: %s", st.Branch)
		if st.Upstream != "" {
			fmt.Fprintf(&sb, " (upstream %s, +%d/-%d)", st.Upstream, st.Ahead, st.Behind)
		}
		sb.WriteString("\n")
		if len(st.Files) == 0 {
			sb.WriteString("Working tree clean.\n")
		} else {
			fmt.Fprintf(&sb, "Changed files (%d):\n", len(st.Files))
			limit := min(len(st.Files), 150)
			for i := 0; i < limit; i++ {
				f := st.Files[i]
				fmt.Fprintf(&sb, "  %s%s %s\n", f.Index, f.Worktree, f.Path)
			}
			if len(st.Files) > limit {
				fmt.Fprintf(&sb, "  ... (%d more)\n", len(st.Files)-limit)
			}
		}
		return ToolOutput{Title: "Git status (" + st.Branch + ")", Text: sb.String()}

	case "diff":
		st, err := ws.GitReadStatus(ctx, root)
		if err != nil {
			return ToolOutput{IsError: true, Title: "Git diff", Text: fmt.Sprintf("git status failed: %v", err)}
		}
		gitRoot := st.Root
		if gitRoot == "" {
			gitRoot = root
		}
		var targets []gitservice.File
		if p := strings.TrimSpace(in.Path); p != "" {
			clean := strings.TrimPrefix(strings.ReplaceAll(p, "\\", "/"), "./")
			for _, f := range st.Files {
				if f.Path == clean || strings.HasSuffix(f.Path, "/"+clean) {
					targets = append(targets, f)
				}
			}
			if len(targets) == 0 {
				targets = append(targets, gitservice.File{Path: clean})
			}
		} else {
			for _, f := range st.Files {
				if in.Staged && f.Staged() {
					targets = append(targets, f)
				} else if !in.Staged && f.Changed() {
					targets = append(targets, f)
				}
			}
		}
		if len(targets) == 0 {
			return ToolOutput{Title: "Git diff (empty)", Text: "No matching diffs."}
		}
		var withheld []string
		if ec.SensitiveFilePolicy != "allow" {
			kept := targets[:0]
			for _, f := range targets {
				if acp.IsSensitiveReadPath(f.Path) || (f.OldPath != "" && acp.IsSensitiveReadPath(f.OldPath)) {
					withheld = append(withheld, f.Path)
					continue
				}
				kept = append(kept, f)
			}
			targets = kept
		}
		var sb strings.Builder
		if len(withheld) > 0 {
			fmt.Fprintf(&sb, "(Diff of %d sensitive file(s) withheld by policy: %s)\n", len(withheld), strings.Join(withheld, ", "))
		}
		for i, f := range targets {
			if i >= 12 {
				fmt.Fprintf(&sb, "\n... (%d more files omitted; pass \"path\" to inspect individually)\n", len(targets)-i)
				break
			}
			d, derr := ws.GitDiff(ctx, gitRoot, f, in.Staged)
			if derr != nil {
				continue
			}
			if strings.TrimSpace(d) != "" {
				sb.WriteString(d)
				if !strings.HasSuffix(d, "\n") {
					sb.WriteByte('\n')
				}
			}
		}
		if sb.Len() == 0 {
			return ToolOutput{Title: "Git diff (empty)", Text: "No diff output."}
		}
		shaped, spill := ShapeOutput(sb.String(), ec.ScratchDir, "git-diff", 24*1024)
		return ToolOutput{Title: "Git diff", Text: shaped, SpillPath: spill}

	case "log":
		limit := in.Limit
		if limit <= 0 {
			limit = 20
		}
		if limit > 60 {
			limit = 60
		}
		revs, err := ws.GitLog(ctx, root, strings.TrimSpace(in.Path))
		if err != nil {
			return ToolOutput{IsError: true, Title: "Git log", Text: fmt.Sprintf("git log failed: %v", err)}
		}
		if len(revs) == 0 {
			return ToolOutput{Title: "Git log", Text: "No commits found."}
		}
		if len(revs) > limit {
			revs = revs[:limit]
		}
		var sb strings.Builder
		for _, r := range revs {
			short := r.Hash
			if len(short) > 8 {
				short = short[:8]
			}
			fmt.Fprintf(&sb, "%s %s (%s, %s)\n", short, r.Subject, r.Author, r.Age)
		}
		return ToolOutput{Title: fmt.Sprintf("Git log (%d commits)", len(revs)), Text: sb.String()}

	case "blame":
		if strings.TrimSpace(in.Path) == "" {
			return ToolOutput{IsError: true, Text: "git_inspect action=blame requires \"path\"."}
		}
		resolved, err := ec.Host.PathGuard().ResolveRead(ctx, root, in.Path)
		if err != nil {
			return ToolOutput{IsError: true, Text: fmt.Sprintf("git blame denied: %v", err)}
		}
		rel := relDisplay(root, resolved, ec.Host.IsRemote())
		lines, err := ws.GitBlameFile(ctx, root, rel)
		if err != nil {
			return ToolOutput{IsError: true, Title: "Git blame " + rel, Text: fmt.Sprintf("git blame failed: %v", err)}
		}
		limit := in.Limit
		if limit <= 0 {
			limit = 80
		}
		if limit > 200 {
			limit = 200
		}
		var sb strings.Builder
		for i, bl := range lines {
			if i >= limit {
				fmt.Fprintf(&sb, "... (%d more lines)\n", len(lines)-i)
				break
			}
			short := bl.Hash
			if len(short) > 8 {
				short = short[:8]
			}
			when := "uncommitted"
			if !bl.Uncommitted && !bl.AuthorTime.IsZero() {
				when = bl.AuthorTime.Format("2006-01-02")
			}
			fmt.Fprintf(&sb, "L%d %s %s (%s): %s\n", i+1, short, bl.Author, when, bl.Summary)
		}
		return ToolOutput{Title: "Git blame " + rel, Text: sb.String()}

	default:
		return ToolOutput{IsError: true, Text: fmt.Sprintf("unsupported git_inspect action %q", in.Action)}
	}
}
