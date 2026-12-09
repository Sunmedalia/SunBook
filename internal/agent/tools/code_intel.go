package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/syntax"
)

// CodeIntelTool exposes SunBook's IDE-native Tree-sitter AST and Multi-LSP
// intelligence through one orthogonal, low-schema-overhead tool.
type CodeIntelTool struct{}

func (CodeIntelTool) Name() string   { return "code_intel" }
func (CodeIntelTool) Kind() string   { return "read" }
func (CodeIntelTool) ReadOnly() bool { return true }
func (CodeIntelTool) Description() string {
	return "Query SunBook IDE language intelligence: Tree-sitter file outline, repository symbol map, active Multi-LSP diagnostics, go-to-definition, find-references, hover docs, and workspace symbol search."
}
func (CodeIntelTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["outline", "repo_map", "diagnostics", "definition", "references", "hover", "workspace_symbols"],
      "description": "Intelligence query kind"
    },
    "path": {"type": "string", "description": "File path (required for outline, definition, references, hover; optional for diagnostics)"},
    "line": {"type": "integer", "description": "1-based line number (for definition, references, hover)"},
    "col": {"type": "integer", "description": "1-based column number (for definition, references, hover)"},
    "query": {"type": "string", "description": "Symbol query string (for workspace_symbols)"},
    "focus_paths": {"type": "array", "items": {"type": "string"}, "description": "Optional focus file paths for repo_map"}
  },
  "required": ["action"]
}`)
}

func (CodeIntelTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Action     string   `json:"action"`
		Path       string   `json:"path"`
		Line       int      `json:"line"`
		Col        int      `json:"col"`
		Query      string   `json:"query"`
		FocusPaths []string `json:"focus_paths"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Action) == "" {
		return ToolOutput{IsError: true, Text: "code_intel requires \"action\"."}
	}

	switch in.Action {
	case "outline":
		if strings.TrimSpace(in.Path) == "" {
			return ToolOutput{IsError: true, Text: "code_intel action=outline requires \"path\"."}
		}
		resolved, err := ec.Host.PathGuard().ResolveRead(ctx, ec.Host.WorkspaceRoot(), in.Path)
		if err != nil {
			return ToolOutput{IsError: true, Text: fmt.Sprintf("outline denied: %v", err)}
		}
		rel := relDisplay(ec.Host.WorkspaceRoot(), resolved, ec.Host.IsRemote())
		content, _, err := ec.Host.ReadWorkspaceText(ctx, resolved)
		if err != nil {
			return ToolOutput{IsError: true, Text: fmt.Sprintf("outline read %s failed: %v", rel, err)}
		}
		syms := syntax.ScanCodeDeclarations(resolved, []byte(content))
		if len(syms) == 0 {
			return ToolOutput{Title: "Outline " + rel, Text: fmt.Sprintf("No top-level symbols detected in %s.", rel)}
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Outline of %s (%d symbols):\n", rel, len(syms))
		limit := min(len(syms), 150)
		for i := 0; i < limit; i++ {
			s := syms[i]
			owner := ""
			if s.Owner != "" {
				owner = s.Owner + "."
			}
			detail := ""
			if s.Detail != "" {
				detail = " — " + s.Detail
			}
			lineNo := 1
			if s.Offset > 0 && s.Offset <= len(content) {
				lineNo = strings.Count(content[:s.Offset], "\n") + 1
			}
			fmt.Fprintf(&sb, "  - L%d [%s] %s%s%s\n", lineNo, symbolKindLabel(s.Kind), owner, s.Name, detail)
		}
		if len(syms) > limit {
			fmt.Fprintf(&sb, "... (%d more symbols omitted)\n", len(syms)-limit)
		}
		return ToolOutput{
			Title:     "Outline " + rel,
			Text:      sb.String(),
			Locations: []acp.ToolCallLocation{{Path: resolved}},
		}

	case "repo_map":
		if ec.BuildRepoMap == nil {
			return ToolOutput{IsError: true, Text: "repo_map builder is not configured."}
		}
		text, err := ec.BuildRepoMap(ctx, in.FocusPaths, 3000)
		if err != nil {
			return ToolOutput{IsError: true, Text: fmt.Sprintf("repo_map failed: %v", err)}
		}
		return ToolOutput{Title: "Repository Symbol Map", Text: text}

	case "diagnostics":
		target := ""
		if strings.TrimSpace(in.Path) != "" {
			resolved, err := ec.Host.PathGuard().ResolveRead(ctx, ec.Host.WorkspaceRoot(), in.Path)
			if err != nil {
				return ToolOutput{IsError: true, Text: fmt.Sprintf("diagnostics denied: %v", err)}
			}
			target = resolved
		}
		diags, err := ec.Host.ActiveDiagnostics(ctx, target)
		if err != nil {
			return ToolOutput{IsError: true, Text: fmt.Sprintf("diagnostics failed: %v", err)}
		}
		if len(diags) == 0 {
			return ToolOutput{Title: "Diagnostics (clean)", Text: "No active diagnostics."}
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Active diagnostics (%d):\n", len(diags))
		limit := min(len(diags), 80)
		for i := 0; i < limit; i++ {
			d := diags[i]
			rel := relDisplay(ec.Host.WorkspaceRoot(), d.Path, ec.Host.IsRemote())
			src := ""
			if d.Source != "" {
				src = "(" + d.Source + ") "
			}
			fmt.Fprintf(&sb, "  - [%s] %s:%d:%d %s%s\n", strings.ToUpper(d.Severity), rel, d.Line, d.Col, src, d.Message)
		}
		if len(diags) > limit {
			fmt.Fprintf(&sb, "... (%d more diagnostics omitted)\n", len(diags)-limit)
		}
		return ToolOutput{Title: fmt.Sprintf("Diagnostics (%d)", len(diags)), Text: sb.String()}

	case "definition", "references", "hover", "workspace_symbols":
		var resolved string
		if in.Action != "workspace_symbols" {
			if strings.TrimSpace(in.Path) == "" || in.Line <= 0 {
				return ToolOutput{IsError: true, Text: fmt.Sprintf("code_intel action=%s requires \"path\" and 1-based \"line\".", in.Action)}
			}
			var err error
			resolved, err = ec.Host.PathGuard().ResolveRead(ctx, ec.Host.WorkspaceRoot(), in.Path)
			if err != nil {
				return ToolOutput{IsError: true, Text: fmt.Sprintf("%s denied: %v", in.Action, err)}
			}
		}
		col := in.Col
		if col <= 0 {
			col = 1
		}
		res, err := ec.Host.QueryLSP(ctx, agent.LSPQuery{
			Action: in.Action,
			Path:   resolved,
			Line:   in.Line,
			Col:    col,
			Query:  in.Query,
		})
		if err != nil {
			return ToolOutput{IsError: true, Title: "LSP " + in.Action, Text: fmt.Sprintf("LSP %s failed: %v", in.Action, err)}
		}
		return ToolOutput{
			Title:     "LSP " + in.Action,
			Text:      res.Summary,
			Locations: res.Locations,
		}

	default:
		return ToolOutput{IsError: true, Text: fmt.Sprintf("unsupported code_intel action %q", in.Action)}
	}
}

func symbolKindLabel(kind int) string {
	switch kind {
	case 2:
		return "method"
	case 3:
		return "func"
	case 5:
		return "field"
	case 6:
		return "var"
	case 7:
		return "class"
	case 8:
		return "interface"
	case 9:
		return "module"
	case 21:
		return "const"
	case 22:
		return "struct"
	default:
		return "sym"
	}
}
