package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
)

// --- read_file ---

type ReadFileTool struct{}

func (ReadFileTool) Name() string   { return "read_file" }
func (ReadFileTool) Kind() string   { return "read" }
func (ReadFileTool) ReadOnly() bool { return true }
func (ReadFileTool) Description() string {
	return "Read a UTF-8 text file in the workspace (prefers live unsaved editor buffer). Returns lines annotated with LINE:HASH| anchors for reliable edit_file calls."
}
func (ReadFileTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Workspace-relative or absolute path inside the workspace"},
    "start_line": {"type": "integer", "description": "1-based start line (default 1)"},
    "limit": {"type": "integer", "description": "Maximum number of lines to return (default 300, max 1000)"},
    "with_hashes": {"type": "boolean", "description": "Include LINE:HASH| anchors (default true)"}
  },
  "required": ["path"]
}`)
}

func (ReadFileTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Path       string `json:"path"`
		StartLine  int    `json:"start_line"`
		Limit      int    `json:"limit"`
		WithHashes *bool  `json:"with_hashes"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Path) == "" {
		return ToolOutput{IsError: true, Text: "read_file requires a valid JSON object with non-empty \"path\"."}
	}
	resolved, err := ec.Host.PathGuard().ResolveRead(ctx, ec.Host.WorkspaceRoot(), in.Path)
	if err != nil {
		return ToolOutput{IsError: true, Text: fmt.Sprintf("read_file denied: %v", err)}
	}
	rel := relDisplay(ec.Host.WorkspaceRoot(), resolved, ec.Host.IsRemote())
	if acp.IsSensitiveReadPath(rel) {
		switch ec.SensitiveFilePolicy {
		case "block":
			return ToolOutput{IsError: true, Title: "Read blocked: " + rel, Text: fmt.Sprintf("reading sensitive file %s is blocked by policy", rel)}
		case "allow":
		default: // "confirm"
			rawIn, _ := json.Marshal(map[string]any{"path": rel})
			perm, perr := ec.Host.RequestPermission(ctx, acp.RequestPermissionParams{
				ToolCall: acp.ToolCallSummary{
					ToolCallID: "native-read-" + sanitizeTag(rel),
					Title:      "Read sensitive file: " + rel,
					Kind:       "read",
					Locations:  []acp.ToolCallLocation{{Path: resolved}},
					RawInput:   rawIn,
				},
				Options: []acp.PermissionOption{
					{OptionID: "allow_once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
					{OptionID: "allow_always", Name: "Allow always (this file)", Kind: acp.PermissionAllowAlways},
					{OptionID: "reject_once", Name: "Reject", Kind: acp.PermissionRejectOnce},
				},
			})
			if perr != nil || perm.Outcome.Outcome != acp.OutcomeSelected || strings.HasPrefix(perm.Outcome.OptionID, "reject") {
				return ToolOutput{IsError: true, Title: "Read rejected: " + rel, Text: fmt.Sprintf("user rejected reading sensitive file %s", rel)}
			}
		}
	}

	content, dirty, err := ec.Host.ReadWorkspaceText(ctx, resolved)
	if err != nil {
		return ToolOutput{IsError: true, Title: "Read " + rel, Text: fmt.Sprintf("read_file %s failed: %v", rel, err)}
	}
	startLine := in.StartLine
	if startLine <= 0 {
		startLine = 1
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 300
	}
	if limit > 1000 {
		limit = 1000
	}
	withHashes := in.WithHashes == nil || *in.WithHashes
	formatted, total, truncated := FormatHashlines(content, startLine, limit, withHashes)

	var header strings.Builder
	fmt.Fprintf(&header, "File: %s (%d lines", rel, total)
	if dirty {
		header.WriteString(", unsaved buffer")
	}
	if truncated {
		fmt.Fprintf(&header, ", showing L%d-%d; call read_file with start_line=%d for more", startLine, startLine+limit-1, startLine+limit)
	}
	header.WriteString(")\n")

	body, spill := ShapeOutput(header.String()+formatted, ec.ScratchDir, "read-"+rel, 48*1024)
	lnCopy := startLine
	return ToolOutput{
		Title:     fmt.Sprintf("Read %s (L%d)", rel, startLine),
		Text:      body,
		SpillPath: spill,
		Locations: []acp.ToolCallLocation{{Path: resolved, Line: &lnCopy}},
	}
}

// --- edit_file ---

type EditFileTool struct{}

func (EditFileTool) Name() string   { return "edit_file" }
func (EditFileTool) Kind() string   { return "edit" }
func (EditFileTool) ReadOnly() bool { return false }
func (EditFileTool) Description() string {
	return "Edit an existing file atomically using EITHER (1) hashline edits [{op, start_anchor, end_anchor, new_text}] anchored by LINE:HASH from read_file/search_files, OR (2) exact old_string/new_string search-and-replace. Automatically returns any newly introduced LSP diagnostics."
}
func (EditFileTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Path of the file to edit"},
    "edits": {
      "type": "array",
      "description": "Preferred: list of atomic hashline edits (replace, insert_after, insert_before, delete)",
      "items": {
        "type": "object",
        "properties": {
          "op": {"type": "string", "enum": ["replace", "insert_after", "insert_before", "delete"]},
          "start_anchor": {"type": "string", "description": "LINE:HASH anchor from read_file (e.g. 42:a3f1)"},
          "end_anchor": {"type": "string", "description": "Optional inclusive end LINE:HASH anchor for multi-line replace/delete"},
          "anchor": {"type": "string", "description": "Single-line alias for start_anchor"},
          "new_text": {"type": "string", "description": "Replacement or inserted text"}
        }
      }
    },
    "old_string": {"type": "string", "description": "Alternative mode: exact substring to replace"},
    "new_string": {"type": "string", "description": "Replacement text for old_string"},
    "replace_all": {"type": "boolean", "description": "When using old_string, replace all exact occurrences"}
  },
  "required": ["path"]
}`)
}

func (EditFileTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Path       string       `json:"path"`
		Edits      []HashlineOp `json:"edits"`
		OldString  string       `json:"old_string"`
		NewString  string       `json:"new_string"`
		ReplaceAll bool         `json:"replace_all"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Path) == "" {
		return ToolOutput{IsError: true, Text: "edit_file requires \"path\" and either \"edits\" (hashline) or \"old_string\"/\"new_string\"."}
	}
	resolved, err := ec.Host.PathGuard().ResolveWrite(ctx, ec.Host.WorkspaceRoot(), in.Path)
	if err != nil {
		return ToolOutput{IsError: true, Text: fmt.Sprintf("edit_file denied: %v", err)}
	}
	rel := relDisplay(ec.Host.WorkspaceRoot(), resolved, ec.Host.IsRemote())

	current, _, err := ec.Host.ReadWorkspaceText(ctx, resolved)
	if err != nil {
		return ToolOutput{IsError: true, Title: "Edit " + rel, Text: fmt.Sprintf("cannot read %s before editing: %v (use write_file to create new files)", rel, err)}
	}

	var preDiags []agent.DiagnosticItem
	if ec.AutoLSPVerify {
		preDiags, _ = ec.Host.ActiveDiagnostics(ctx, resolved)
	}

	var updated string
	var applied int
	if len(in.Edits) > 0 {
		updated, applied, err = ApplyHashlineEdits(current, in.Edits)
		if err != nil {
			return ToolOutput{IsError: true, Title: "Edit " + rel, Text: fmt.Sprintf("hashline edit failed on %s: %v", rel, err)}
		}
	} else if in.OldString != "" {
		updated, applied, err = applyExactSearchReplace(current, in.OldString, in.NewString, in.ReplaceAll)
		if err != nil {
			return ToolOutput{IsError: true, Title: "Edit " + rel, Text: fmt.Sprintf("edit_file %s failed: %v", rel, err)}
		}
	} else {
		return ToolOutput{IsError: true, Title: "Edit " + rel, Text: "edit_file requires either non-empty \"edits\" or non-empty \"old_string\"."}
	}

	if updated == current {
		return ToolOutput{Title: "Edit " + rel + " (no change)", Text: fmt.Sprintf("No changes made to %s (content unchanged).", rel)}
	}

	if ec.RecordBeforeWrite != nil {
		_ = ec.RecordBeforeWrite(ctx, resolved)
	}
	outcome, err := ec.Host.WriteWorkspaceText(ctx, resolved, updated, ec.AgentName)
	if err != nil {
		return ToolOutput{IsError: true, Title: "Edit " + rel, Text: fmt.Sprintf("failed writing %s: %v", rel, err)}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Applied %d edit(s) to %s (+%d -%d lines).", applied, rel, outcome.Added, outcome.Removed)
	if ec.AutoLSPVerify {
		if diagNote := collectNewDiagnosticsNote(ctx, ec.Host, resolved, rel, preDiags); diagNote != "" {
			sb.WriteString("\n\n")
			sb.WriteString(diagNote)
		}
	}
	return ToolOutput{
		Title:     fmt.Sprintf("Edit %s (+%d -%d)", rel, outcome.Added, outcome.Removed),
		Text:      sb.String(),
		Locations: []acp.ToolCallLocation{{Path: resolved}},
		Diffs: []FileDiff{{
			Path:      resolved,
			OldText:   outcome.OldText,
			OldExists: outcome.OldExists,
			NewText:   outcome.NewText,
			Added:     outcome.Added,
			Removed:   outcome.Removed,
		}},
	}
}

func applyExactSearchReplace(content, oldStr, newStr string, replaceAll bool) (string, int, error) {
	normContent := strings.ReplaceAll(content, "\r\n", "\n")
	normOld := strings.ReplaceAll(oldStr, "\r\n", "\n")
	normNew := strings.ReplaceAll(newStr, "\r\n", "\n")
	count := strings.Count(normContent, normOld)
	if count == 0 {
		return "", 0, errors.New("old_string not found; call read_file to inspect current content and LINE:HASH anchors")
	}
	if count > 1 && !replaceAll {
		// Provide exact line numbers and hashline anchors for every match so the model can disambiguate in 1 step.
		lines := strings.Split(normContent, "\n")
		var locs []string
		offset := 0
		for len(locs) < 8 {
			idx := strings.Index(normContent[offset:], normOld)
			if idx < 0 {
				break
			}
			pos := offset + idx
			ln := strings.Count(normContent[:pos], "\n") + 1
			h := ""
			if ln-1 < len(lines) {
				h = LineHash(lines[ln-1])
			}
			locs = append(locs, fmt.Sprintf("%d:%s", ln, h))
			offset = pos + len(normOld)
		}
		return "", 0, fmt.Errorf("old_string matched %d times (at %s); provide more context, set replace_all=true, or use hashline edits", count, strings.Join(locs, ", "))
	}
	if replaceAll {
		return strings.ReplaceAll(normContent, normOld, normNew), count, nil
	}
	return strings.Replace(normContent, normOld, normNew, 1), 1, nil
}

// --- write_file ---

type WriteFileTool struct{}

func (WriteFileTool) Name() string   { return "write_file" }
func (WriteFileTool) Kind() string   { return "edit" }
func (WriteFileTool) ReadOnly() bool { return false }
func (WriteFileTool) Description() string {
	return "Create a new UTF-8 file or completely replace an existing file inside the workspace. Prefer edit_file for surgical edits to existing files."
}
func (WriteFileTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Workspace-relative or absolute path inside the workspace"},
    "content": {"type": "string", "description": "Complete UTF-8 file content"}
  },
  "required": ["path", "content"]
}`)
}

func (WriteFileTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Path) == "" {
		return ToolOutput{IsError: true, Text: "write_file requires non-empty \"path\" and \"content\"."}
	}
	resolved, err := ec.Host.PathGuard().ResolveWrite(ctx, ec.Host.WorkspaceRoot(), in.Path)
	if err != nil {
		return ToolOutput{IsError: true, Text: fmt.Sprintf("write_file denied: %v", err)}
	}
	rel := relDisplay(ec.Host.WorkspaceRoot(), resolved, ec.Host.IsRemote())

	var preDiags []agent.DiagnosticItem
	if ec.AutoLSPVerify {
		preDiags, _ = ec.Host.ActiveDiagnostics(ctx, resolved)
	}
	if ec.RecordBeforeWrite != nil {
		_ = ec.RecordBeforeWrite(ctx, resolved)
	}
	outcome, err := ec.Host.WriteWorkspaceText(ctx, resolved, in.Content, ec.AgentName)
	if err != nil {
		return ToolOutput{IsError: true, Title: "Write " + rel, Text: fmt.Sprintf("write_file %s failed: %v", rel, err)}
	}
	action := "Updated"
	if !outcome.OldExists {
		action = "Created"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s %s (+%d -%d lines).", action, rel, outcome.Added, outcome.Removed)
	if ec.AutoLSPVerify {
		if diagNote := collectNewDiagnosticsNote(ctx, ec.Host, resolved, rel, preDiags); diagNote != "" {
			sb.WriteString("\n\n")
			sb.WriteString(diagNote)
		}
	}
	return ToolOutput{
		Title:     fmt.Sprintf("%s %s (+%d -%d)", action, rel, outcome.Added, outcome.Removed),
		Text:      sb.String(),
		Locations: []acp.ToolCallLocation{{Path: resolved}},
		Diffs: []FileDiff{{
			Path:      resolved,
			OldText:   outcome.OldText,
			OldExists: outcome.OldExists,
			NewText:   outcome.NewText,
			Added:     outcome.Added,
			Removed:   outcome.Removed,
		}},
	}
}

func collectNewDiagnosticsNote(ctx context.Context, host agent.HostEnv, absPath, rel string, pre []agent.DiagnosticItem) string {
	post, err := host.WaitDiagnosticsAfterEdit(ctx, absPath, 450*time.Millisecond)
	if err != nil || len(post) == 0 {
		return ""
	}
	preSet := make(map[string]int, len(pre))
	for _, d := range pre {
		key := fmt.Sprintf("%s|%s|%d", d.Severity, d.Message, d.Line)
		preSet[key]++
	}
	var added []agent.DiagnosticItem
	var allErrors int
	for _, d := range post {
		if d.Severity == "error" {
			allErrors++
		}
		key := fmt.Sprintf("%s|%s|%d", d.Severity, d.Message, d.Line)
		if preSet[key] > 0 {
			preSet[key]--
			continue
		}
		if d.Severity == "error" || d.Severity == "warning" {
			added = append(added, d)
		}
	}
	if len(added) == 0 {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "LSP verification (%s): %d new diagnostic(s) (%d total error(s) in file):", rel, len(added), allErrors)
	limit := min(len(added), 15)
	for i := 0; i < limit; i++ {
		d := added[i]
		fmt.Fprintf(&sb, "\n  - [%s] %s:%d:%d: %s", strings.ToUpper(d.Severity), rel, d.Line, d.Col, d.Message)
	}
	if len(added) > limit {
		fmt.Fprintf(&sb, "\n  ... and %d more", len(added)-limit)
	}
	return sb.String()
}
