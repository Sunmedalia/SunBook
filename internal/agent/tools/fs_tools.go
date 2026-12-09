package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/editor"
)

const (
	defaultReadLimit      = 500
	maxReadLimit          = 2000
	readFileMaxOutputCap  = 64 * 1024
	maxBatchReadFiles     = 10
	postEditSnippetMaxLin = 40
)

// --- read_file ---

type ReadFileTool struct{}

func (ReadFileTool) Name() string   { return "read_file" }
func (ReadFileTool) Kind() string   { return "read" }
func (ReadFileTool) ReadOnly() bool { return true }
func (ReadFileTool) Description() string {
	return "Read one or more UTF-8 text files in the workspace (prefers live unsaved editor buffers). Supports start_line/end_line/limit, disjoint multi-range reads (ranges), and multi-file batch reads (files). Returns lines annotated with LINE:HASH| anchors for direct edit_file calls."
}
func (ReadFileTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Workspace-relative or absolute path inside the workspace"},
    "start_line": {"type": "integer", "description": "1-based start line (default 1)"},
    "end_line": {"type": "integer", "description": "Optional 1-based inclusive end line (overrides limit when set)"},
    "limit": {"type": "integer", "description": "Maximum number of lines to return (default 500, max 2000)"},
    "with_hashes": {"type": "boolean", "description": "Include LINE:HASH| anchors (default true)"},
    "ranges": {
      "type": "array",
      "description": "Optional multiple disjoint 1-based inclusive line ranges within path",
      "items": {
        "type": "object",
        "properties": {
          "start_line": {"type": "integer"},
          "end_line": {"type": "integer"}
        },
        "required": ["start_line", "end_line"]
      }
    },
    "files": {
      "type": "array",
      "description": "Optional batch read of up to 10 workspace files in a single call",
      "items": {
        "type": "object",
        "properties": {
          "path": {"type": "string"},
          "start_line": {"type": "integer"},
          "end_line": {"type": "integer"},
          "limit": {"type": "integer"}
        },
        "required": ["path"]
      }
    }
  }
}`)
}

type readFileSpec struct {
	Path      string      `json:"path"`
	StartLine int         `json:"start_line"`
	EndLine   int         `json:"end_line"`
	Limit     int         `json:"limit"`
	Ranges    []LineRange `json:"ranges"`
}

func (ReadFileTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Path       string         `json:"path"`
		StartLine  int            `json:"start_line"`
		EndLine    int            `json:"end_line"`
		Limit      int            `json:"limit"`
		WithHashes *bool          `json:"with_hashes"`
		Ranges     []LineRange    `json:"ranges"`
		Files      []readFileSpec `json:"files"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolOutput{IsError: true, Text: "read_file requires a valid JSON object with \"path\" or \"files\"."}
	}
	withHashes := in.WithHashes == nil || *in.WithHashes

	if len(in.Files) > 0 {
		return executeBatchRead(ctx, ec, in.Files, withHashes)
	}
	if strings.TrimSpace(in.Path) == "" {
		return ToolOutput{IsError: true, Text: "read_file requires non-empty \"path\" or \"files\"."}
	}
	return executeSingleRead(ctx, ec, readFileSpec{
		Path:      in.Path,
		StartLine: in.StartLine,
		EndLine:   in.EndLine,
		Limit:     in.Limit,
		Ranges:    in.Ranges,
	}, withHashes)
}

func resolveReadWindow(startLine, endLine, limit int) (int, int) {
	if startLine <= 0 {
		startLine = 1
	}
	if endLine > 0 && endLine >= startLine {
		limit = endLine - startLine + 1
	}
	if limit <= 0 {
		limit = defaultReadLimit
	}
	if limit > maxReadLimit {
		limit = maxReadLimit
	}
	return startLine, limit
}

func executeSingleRead(ctx context.Context, ec *ExecContext, spec readFileSpec, withHashes bool) ToolOutput {
	startLine, limit := resolveReadWindow(spec.StartLine, spec.EndLine, spec.Limit)
	if spill, ok := scratchSpillPath(ec.ScratchDir, spec.Path); ok {
		return readScratchSpill(ec, spill, startLine, limit)
	}
	textOut, title, loc, errOut := readOneWorkspaceFile(ctx, ec, spec, withHashes)
	if errOut != nil {
		return *errOut
	}
	body, spill := ShapeOutput(textOut, ec.ScratchDir, "read-"+filepath.Base(spec.Path), readFileMaxOutputCap)
	var locs []acp.ToolCallLocation
	if loc != nil {
		locs = []acp.ToolCallLocation{*loc}
	}
	return ToolOutput{
		Title:     title,
		Text:      body,
		SpillPath: spill,
		Locations: locs,
	}
}

func executeBatchRead(ctx context.Context, ec *ExecContext, specs []readFileSpec, withHashes bool) ToolOutput {
	if len(specs) > maxBatchReadFiles {
		specs = specs[:maxBatchReadFiles]
	}
	var sb strings.Builder
	var locs []acp.ToolCallLocation
	okCount := 0
	for i, spec := range specs {
		if strings.TrimSpace(spec.Path) == "" {
			continue
		}
		if i > 0 {
			sb.WriteString("\n")
		}
		if spill, ok := scratchSpillPath(ec.ScratchDir, spec.Path); ok {
			startLine, limit := resolveReadWindow(spec.StartLine, spec.EndLine, spec.Limit)
			out := readScratchSpill(ec, spill, startLine, limit)
			sb.WriteString(out.Text)
			if !out.IsError {
				okCount++
			}
			continue
		}
		textOut, _, loc, errOut := readOneWorkspaceFile(ctx, ec, spec, withHashes)
		if errOut != nil {
			fmt.Fprintf(&sb, "File: %s (ERROR: %s)\n", spec.Path, errOut.Text)
			continue
		}
		okCount++
		sb.WriteString(textOut)
		if loc != nil && len(locs) < 12 {
			locs = append(locs, *loc)
		}
	}
	if okCount == 0 {
		return ToolOutput{IsError: true, Title: fmt.Sprintf("Read %d files (failed)", len(specs)), Text: sb.String()}
	}
	body, spill := ShapeOutput(sb.String(), ec.ScratchDir, "read-batch", readFileMaxOutputCap)
	return ToolOutput{
		Title:     fmt.Sprintf("Read %d file(s)", okCount),
		Text:      body,
		SpillPath: spill,
		Locations: locs,
	}
}

func readOneWorkspaceFile(ctx context.Context, ec *ExecContext, spec readFileSpec, withHashes bool) (string, string, *acp.ToolCallLocation, *ToolOutput) {
	resolved, err := ec.Host.PathGuard().ResolveRead(ctx, ec.Host.WorkspaceRoot(), spec.Path)
	if err != nil {
		e := ToolOutput{IsError: true, Text: fmt.Sprintf("read_file denied: %v", err)}
		return "", "", nil, &e
	}
	rel := relDisplay(ec.Host.WorkspaceRoot(), resolved, ec.Host.IsRemote())
	if acp.IsSensitiveReadPath(rel) && !ec.BypassPermissions {
		switch ec.SensitiveFilePolicy {
		case "block":
			e := ToolOutput{IsError: true, Title: "Read blocked: " + rel, Text: fmt.Sprintf("reading sensitive file %s is blocked by policy", rel)}
			return "", "", nil, &e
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
				e := ToolOutput{IsError: true, Title: "Read rejected: " + rel, Text: fmt.Sprintf("user rejected reading sensitive file %s", rel)}
				return "", "", nil, &e
			}
		}
	}

	content, dirty, err := ec.Host.ReadWorkspaceText(ctx, resolved)
	if err != nil {
		e := ToolOutput{IsError: true, Title: "Read " + rel, Text: fmt.Sprintf("read_file %s failed: %v", rel, err)}
		return "", "", nil, &e
	}

	var formatted string
	var total int
	var truncated bool
	startLine, limit := resolveReadWindow(spec.StartLine, spec.EndLine, spec.Limit)
	var header strings.Builder
	if len(spec.Ranges) > 0 {
		formatted, total, truncated = FormatHashlineRanges(content, spec.Ranges, maxReadLimit, withHashes)
		startLine = max(1, spec.Ranges[0].Start)
		fmt.Fprintf(&header, "File: %s (%d lines, %d range(s)", rel, total, len(spec.Ranges))
		if dirty {
			header.WriteString(", unsaved buffer")
		}
		if truncated {
			header.WriteString(", range output capped")
		}
		header.WriteString(")\n")
	} else {
		formatted, total, truncated = FormatHashlines(content, startLine, limit, withHashes)
		fmt.Fprintf(&header, "File: %s (%d lines", rel, total)
		if dirty {
			header.WriteString(", unsaved buffer")
		}
		if truncated {
			shownEnd := min(total, startLine+limit-1)
			fmt.Fprintf(&header, ", showing L%d-%d; call read_file with start_line=%d for more", startLine, shownEnd, shownEnd+1)
		}
		header.WriteString(")\n")
	}

	lnCopy := startLine
	title := fmt.Sprintf("Read %s (L%d)", rel, startLine)
	if len(spec.Ranges) > 0 {
		title = fmt.Sprintf("Read %s (%d ranges)", rel, len(spec.Ranges))
	}
	return header.String() + formatted, title, &acp.ToolCallLocation{Path: resolved, Line: &lnCopy}, nil
}

// --- edit_file ---

type EditFileTool struct{}

func (EditFileTool) Name() string   { return "edit_file" }
func (EditFileTool) Kind() string   { return "edit" }
func (EditFileTool) ReadOnly() bool { return false }
func (EditFileTool) Description() string {
	return "Edit an existing file atomically using EITHER (1) hashline edits [{op, start_anchor, end_anchor, new_text}] anchored by LINE:HASH from read_file/search_files, OR (2) exact old_string/new_string search-and-replace. Automatically returns fresh LINE:HASH anchors around edited lines and any newly introduced LSP diagnostics."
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
	var changedRanges []LineRange
	if len(in.Edits) > 0 {
		updated, applied, changedRanges, err = applyHashlineEditsDetailed(current, in.Edits)
		if err != nil {
			return ToolOutput{IsError: true, Title: "Edit " + rel, Text: fmt.Sprintf("hashline edit failed on %s: %v", rel, err)}
		}
	} else if in.OldString != "" {
		updated, applied, changedRanges, err = applyExactSearchReplaceDetailed(current, in.OldString, in.NewString, in.ReplaceAll)
		if err != nil {
			return ToolOutput{IsError: true, Title: "Edit " + rel, Text: fmt.Sprintf("edit_file %s failed: %v", rel, err)}
		}
	} else {
		return ToolOutput{IsError: true, Title: "Edit " + rel, Text: "edit_file requires either non-empty \"edits\" or non-empty \"old_string\"."}
	}

	if updated == current {
		return ToolOutput{Title: "Edit " + rel + " (no change)", Text: fmt.Sprintf("No changes made to %s (content unchanged).", rel)}
	}

	checkpointWarn := recordCheckpoint(ctx, ec, resolved, rel)
	outcome, err := ec.Host.WriteWorkspaceText(ctx, resolved, updated, ec.AgentName)
	if err != nil {
		return ToolOutput{IsError: true, Title: "Edit " + rel, Text: fmt.Sprintf("failed writing %s: %v", rel, err)}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Applied %d edit(s) to %s (+%d -%d lines).", applied, rel, outcome.Added, outcome.Removed)
	sb.WriteString(checkpointWarn)

	var diagNote string
	var diagLines []int
	if ec.AutoLSPVerify {
		diagNote, diagLines = collectNewDiagnosticsNote(ctx, ec.Host, resolved, rel, preDiags)
	}
	for _, dl := range diagLines {
		changedRanges = append(changedRanges, LineRange{Start: max(1, dl-2), End: dl + 2})
	}
	if len(changedRanges) > 0 && updated != "" {
		snippet, _, _ := FormatHashlineRanges(updated, changedRanges, postEditSnippetMaxLin, true)
		if strings.TrimSpace(snippet) != "" {
			sb.WriteString("\n\nUpdated anchors:\n")
			sb.WriteString(strings.TrimRight(snippet, "\n"))
		}
	}
	if diagNote != "" {
		sb.WriteString("\n\n")
		sb.WriteString(diagNote)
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
	updated, count, _, err := applyExactSearchReplaceDetailed(content, oldStr, newStr, replaceAll)
	return updated, count, err
}

func applyExactSearchReplaceDetailed(content, oldStr, newStr string, replaceAll bool) (string, int, []LineRange, error) {
	normContent := strings.ReplaceAll(content, "\r\n", "\n")
	normOld := strings.ReplaceAll(oldStr, "\r\n", "\n")
	normNew := strings.ReplaceAll(newStr, "\r\n", "\n")
	count := strings.Count(normContent, normOld)
	if count == 0 {
		// Safe fallback: try trailing-whitespace-insensitive unique line-block match.
		if updated, rng, ok := tryTrailingWhitespaceLineReplace(normContent, normOld, normNew); ok {
			return updated, 1, []LineRange{rng}, nil
		}
		hint := closestMatchHint(normContent, normOld)
		if hint != "" {
			return "", 0, nil, fmt.Errorf("old_string not found. Closest matching lines (use these LINE:HASH anchors with edits):\n%s", hint)
		}
		return "", 0, nil, errors.New("old_string not found; call read_file to inspect current content and LINE:HASH anchors")
	}
	if count > 1 && !replaceAll {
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
		return "", 0, nil, fmt.Errorf("old_string matched %d times (at %s); provide more context, set replace_all=true, or use hashline edits", count, strings.Join(locs, ", "))
	}
	if replaceAll {
		var ranges []LineRange
		offset := 0
		deltaLines := strings.Count(normNew, "\n") - strings.Count(normOld, "\n")
		accDelta := 0
		newLineSpan := strings.Count(normNew, "\n") + 1
		for len(ranges) < 6 {
			idx := strings.Index(normContent[offset:], normOld)
			if idx < 0 {
				break
			}
			pos := offset + idx
			ln := strings.Count(normContent[:pos], "\n") + 1 + accDelta
			ranges = append(ranges, LineRange{Start: max(1, ln-2), End: ln + newLineSpan + 1})
			accDelta += deltaLines
			offset = pos + len(normOld)
		}
		return strings.ReplaceAll(normContent, normOld, normNew), count, ranges, nil
	}
	idx := strings.Index(normContent, normOld)
	startLn := strings.Count(normContent[:idx], "\n") + 1
	endLn := startLn + strings.Count(normNew, "\n")
	rng := LineRange{Start: max(1, startLn-2), End: endLn + 2}
	return strings.Replace(normContent, normOld, normNew, 1), 1, []LineRange{rng}, nil
}

// tryTrailingWhitespaceLineReplace matches a multi-line (or whole-line) old_string
// ignoring trailing spaces/tabs on each line, ONLY when there is a single unique match.
func tryTrailingWhitespaceLineReplace(content, oldStr, newStr string) (string, LineRange, bool) {
	trimmedOld := strings.TrimSuffix(oldStr, "\n")
	if strings.TrimSpace(trimmedOld) == "" {
		return "", LineRange{}, false
	}
	oldLines := strings.Split(trimmedOld, "\n")
	hadTrailingLF := strings.HasSuffix(content, "\n")
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if len(oldLines) > len(lines) {
		return "", LineRange{}, false
	}
	matchIdx := -1
	for i := 0; i <= len(lines)-len(oldLines); i++ {
		ok := true
		for j := range oldLines {
			if strings.TrimRight(lines[i+j], " \t") != strings.TrimRight(oldLines[j], " \t") {
				ok = false
				break
			}
		}
		if ok {
			if matchIdx >= 0 {
				return "", LineRange{}, false // ambiguous
			}
			matchIdx = i
		}
	}
	if matchIdx < 0 {
		return "", LineRange{}, false
	}
	trimmedNew := strings.TrimSuffix(newStr, "\n")
	var newLines []string
	if newStr != "" {
		newLines = strings.Split(trimmedNew, "\n")
	}
	out := make([]string, 0, len(lines)-len(oldLines)+len(newLines))
	out = append(out, lines[:matchIdx]...)
	out = append(out, newLines...)
	out = append(out, lines[matchIdx+len(oldLines):]...)
	res := strings.Join(out, "\n")
	if hadTrailingLF {
		res += "\n"
	}
	postStart := matchIdx + 1
	postEnd := postStart + max(1, len(newLines)) - 1
	return res, LineRange{Start: max(1, postStart-2), End: postEnd + 2}, true
}

func closestMatchHint(content, oldStr string) string {
	var anchorLine string
	for _, l := range strings.Split(oldStr, "\n") {
		if t := strings.TrimSpace(l); len(t) >= 6 {
			anchorLine = t
			break
		}
	}
	if anchorLine == "" {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	bestIdx := -1
	bestScore := 0
	lowNeedle := strings.ToLower(anchorLine)
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		lowLine := strings.ToLower(t)
		score := 0
		if lowLine == lowNeedle {
			score = 100
		} else if strings.Contains(lowLine, lowNeedle) || strings.Contains(lowNeedle, lowLine) {
			score = 70
		} else {
			// Token overlap score.
			words := strings.Fields(lowNeedle)
			hits := 0
			for _, w := range words {
				if len(w) >= 3 && strings.Contains(lowLine, w) {
					hits++
				}
			}
			if len(words) > 0 && hits*2 >= len(words) {
				score = 30 + hits*10
			}
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx < 0 || bestScore < 40 {
		return ""
	}
	return strings.TrimRight(snippetWithHashes(lines, bestIdx-1, bestIdx+4), "\n")
}

// --- write_file ---

type WriteFileTool struct{}

func (WriteFileTool) Name() string   { return "write_file" }
func (WriteFileTool) Kind() string   { return "edit" }
func (WriteFileTool) ReadOnly() bool { return false }
func (WriteFileTool) Description() string {
	return "Create a new UTF-8 file, append to an existing file (mode=\"append\"), safely create without overwriting (mode=\"create_only\"), or replace an existing file (mode=\"overwrite\", default). Prefer edit_file for surgical edits to existing files."
}
func (WriteFileTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "Workspace-relative or absolute path inside the workspace"},
    "content": {"type": "string", "description": "UTF-8 file content to write or append"},
    "mode": {"type": "string", "enum": ["overwrite", "create_only", "append"], "description": "Write mode: overwrite (default), create_only (fail if file exists), or append (append content to end of file)"}
  },
  "required": ["path", "content"]
}`)
}

func (WriteFileTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Mode    string `json:"mode"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Path) == "" {
		return ToolOutput{IsError: true, Text: "write_file requires non-empty \"path\" and \"content\"."}
	}
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode == "" {
		mode = "overwrite"
	}
	switch mode {
	case "overwrite", "create_only", "append":
	default:
		return ToolOutput{IsError: true, Text: fmt.Sprintf("write_file: invalid mode %q (expected overwrite, create_only, or append)", in.Mode)}
	}
	resolved, err := ec.Host.PathGuard().ResolveWrite(ctx, ec.Host.WorkspaceRoot(), in.Path)
	if err != nil {
		return ToolOutput{IsError: true, Text: fmt.Sprintf("write_file denied: %v", err)}
	}
	rel := relDisplay(ec.Host.WorkspaceRoot(), resolved, ec.Host.IsRemote())

	existing, dirty, readErr := ec.Host.ReadWorkspaceText(ctx, resolved)
	notExist := errors.Is(readErr, os.ErrNotExist) || errors.Is(readErr, fs.ErrNotExist)
	exists := readErr == nil

	if readErr != nil && !notExist {
		switch mode {
		case "create_only":
			if errors.Is(readErr, acp.ErrInvalidTextContent) || errors.Is(readErr, acp.ErrFileTooLarge) {
				return ToolOutput{
					IsError: true,
					Title:   "Write " + rel + " (exists)",
					Text:    fmt.Sprintf("write_file refused: %s already exists (mode=\"create_only\"). Use edit_file or mode=\"overwrite\".", rel),
				}
			}
			return ToolOutput{
				IsError: true,
				Title:   "Write " + rel,
				Text:    fmt.Sprintf("write_file refused: cannot verify target %s (%v).", rel, readErr),
			}
		case "append":
			return ToolOutput{
				IsError: true,
				Title:   "Append " + rel,
				Text:    fmt.Sprintf("write_file append refused on %s: %v", rel, readErr),
			}
		}
	}

	if mode == "create_only" && exists {
		return ToolOutput{
			IsError: true,
			Title:   "Write " + rel + " (exists)",
			Text:    fmt.Sprintf("write_file refused: %s already exists (mode=\"create_only\"). Use edit_file or mode=\"overwrite\".", rel),
		}
	}

	var (
		diskExists  bool
		diskHash    [32]byte
		hasDiskSnap bool
	)
	if mode == "append" && ec.Host.Backend() != nil && ec.Host.Backend().FileStore() != nil {
		_, rawData, dExists, dState, openErr := ec.Host.Backend().FileStore().OpenData(resolved)
		if openErr != nil {
			return ToolOutput{
				IsError: true,
				Title:   "Append " + rel,
				Text:    fmt.Sprintf("write_file append refused on %s: %v", rel, openErr),
			}
		}
		if dExists {
			if bytes.IndexByte(rawData, 0) >= 0 || !utf8.Valid(rawData) {
				return ToolOutput{
					IsError: true,
					Title:   "Append " + rel,
					Text:    fmt.Sprintf("write_file append refused on %s: %v", rel, acp.ErrInvalidTextContent),
				}
			}
			if !dirty {
				decoded, _, _ := editor.DecodeText(rawData)
				if !exists || strings.ReplaceAll(decoded, "\r\n", "\n") != strings.ReplaceAll(existing, "\r\n", "\n") {
					return ToolOutput{
						IsError: true,
						Title:   "Append " + rel + " (conflict)",
						Text:    fmt.Sprintf("write_file conflict: %s changed on disk since read; re-read and retry.", rel),
					}
				}
			}
			diskExists = true
			diskHash = dState.Hash
			hasDiskSnap = true
		} else {
			if exists && !dirty {
				return ToolOutput{
					IsError: true,
					Title:   "Append " + rel + " (conflict)",
					Text:    fmt.Sprintf("write_file conflict: %s changed on disk since read; re-read and retry.", rel),
				}
			}
			diskExists = false
			hasDiskSnap = true
		}
	}

	targetContent := strings.ReplaceAll(in.Content, "\r\n", "\n")
	if mode == "append" {
		if targetContent == "" {
			return ToolOutput{Title: "Append " + rel + " (no change)", Text: fmt.Sprintf("No content appended to %s.", rel)}
		}
		if exists {
			normExisting := strings.ReplaceAll(existing, "\r\n", "\n")
			if normExisting != "" && !strings.HasSuffix(normExisting, "\n") && !strings.HasPrefix(targetContent, "\n") {
				targetContent = normExisting + "\n" + targetContent
			} else {
				targetContent = normExisting + targetContent
			}
		}
	} else if exists {
		if strings.ReplaceAll(existing, "\r\n", "\n") == targetContent {
			return ToolOutput{
				Title: "Write " + rel + " (no change)",
				Text:  fmt.Sprintf("No changes made to %s (content unchanged).", rel),
			}
		}
	}

	var preDiags []agent.DiagnosticItem
	if ec.AutoLSPVerify {
		preDiags, _ = ec.Host.ActiveDiagnostics(ctx, resolved)
	}
	checkpointWarn := recordCheckpoint(ctx, ec, resolved, rel)

	var (
		outcome agent.WriteOutcome
		werr    error
	)
	cond := agent.WriteCondition{}
	switch mode {
	case "create_only":
		cond.MustNotExist = true
	case "append":
		cond.RequireOldState = true
		cond.ExpectedOldExist = diskExists
		cond.ExpectedOldHash = diskHash
		cond.HasExpectedHash = hasDiskSnap
	}
	if (cond.MustNotExist || cond.RequireOldState) && ec.Host != nil {
		if cw, ok := ec.Host.(agent.ConditionalWriteHost); ok {
			outcome, werr = cw.WriteWorkspaceTextChecked(ctx, resolved, targetContent, ec.AgentName, cond)
		} else {
			outcome, werr = ec.Host.WriteWorkspaceText(ctx, resolved, targetContent, ec.AgentName)
		}
	} else {
		outcome, werr = ec.Host.WriteWorkspaceText(ctx, resolved, targetContent, ec.AgentName)
	}
	if werr != nil {
		switch {
		case errors.Is(werr, agent.ErrFileExists):
			return ToolOutput{
				IsError: true,
				Title:   "Write " + rel + " (exists)",
				Text:    fmt.Sprintf("write_file refused: %s already exists (mode=\"create_only\"). Use edit_file or mode=\"overwrite\".", rel),
			}
		case errors.Is(werr, agent.ErrWriteConflict):
			return ToolOutput{
				IsError: true,
				Title:   "Write " + rel + " (conflict)",
				Text:    fmt.Sprintf("write_file conflict: %s changed on disk since read; re-read and retry.", rel),
			}
		default:
			return ToolOutput{IsError: true, Title: "Write " + rel, Text: fmt.Sprintf("write_file %s failed: %v", rel, werr)}
		}
	}
	action := "Updated"
	if !outcome.OldExists {
		action = "Created"
	} else if mode == "append" {
		action = "Appended"
	}
	totalLines := 0
	if targetContent != "" {
		totalLines = strings.Count(strings.TrimSuffix(targetContent, "\n"), "\n") + 1
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s %s (%d lines, +%d -%d).", action, rel, totalLines, outcome.Added, outcome.Removed)
	sb.WriteString(checkpointWarn)
	if ec.AutoLSPVerify {
		if diagNote, diagLines := collectNewDiagnosticsNote(ctx, ec.Host, resolved, rel, preDiags); diagNote != "" {
			if len(diagLines) > 0 && targetContent != "" {
				var rngs []LineRange
				for _, dl := range diagLines {
					rngs = append(rngs, LineRange{Start: max(1, dl-2), End: dl + 2})
				}
				if snip, _, _ := FormatHashlineRanges(targetContent, rngs, 24, true); strings.TrimSpace(snip) != "" {
					sb.WriteString("\n\nAnchors around diagnostics:\n")
					sb.WriteString(strings.TrimRight(snip, "\n"))
				}
			}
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

func collectNewDiagnosticsNote(ctx context.Context, host agent.HostEnv, absPath, rel string, pre []agent.DiagnosticItem) (string, []int) {
	post, err := host.WaitDiagnosticsAfterEdit(ctx, absPath, 450*time.Millisecond)
	if err != nil || len(post) == 0 {
		return "", nil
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
		return "", nil
	}
	var sb strings.Builder
	var diagLines []int
	fmt.Fprintf(&sb, "LSP verification (%s): %d new diagnostic(s) (%d total error(s) in file):", rel, len(added), allErrors)
	limit := min(len(added), 15)
	for i := 0; i < limit; i++ {
		d := added[i]
		fmt.Fprintf(&sb, "\n  - [%s] %s:%d:%d: %s", strings.ToUpper(d.Severity), rel, d.Line, d.Col, d.Message)
		if d.Line > 0 && len(diagLines) < 4 {
			diagLines = append(diagLines, d.Line)
		}
	}
	if len(added) > limit {
		fmt.Fprintf(&sb, "\n  ... and %d more", len(added)-limit)
	}
	return sb.String(), diagLines
}

// recordCheckpoint snapshots a file before an agent write. A failure does not
// block the edit, but the model (and user transcript) are told rewind can't
// restore this file instead of the error being silently dropped.
func recordCheckpoint(ctx context.Context, ec *ExecContext, resolved, rel string) string {
	if ec.RecordBeforeWrite == nil {
		return ""
	}
	if err := ec.RecordBeforeWrite(ctx, resolved); err != nil {
		return fmt.Sprintf("\nWarning: checkpoint for %s failed (%v); /rewind will not be able to restore this file.", rel, err)
	}
	return ""
}

// scratchSpillPath reports whether requested names a file inside the local
// scratch directory where truncated tool output is spilled, so the model can
// page through "full output saved to ..." files that live outside the workspace.
func scratchSpillPath(scratchDir, requested string) (string, bool) {
	if strings.TrimSpace(scratchDir) == "" || !filepath.IsAbs(requested) {
		return "", false
	}
	base, err := filepath.EvalSymlinks(scratchDir)
	if err != nil {
		return "", false
	}
	target, err := filepath.EvalSymlinks(filepath.Clean(requested))
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	if info, err := os.Lstat(target); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return target, true
}

func readScratchSpill(ec *ExecContext, path string, startLine, limit int) ToolOutput {
	data, err := os.ReadFile(path)
	if err != nil {
		return ToolOutput{IsError: true, Text: fmt.Sprintf("read_file %s failed: %v", path, err)}
	}
	startLine, limit = resolveReadWindow(startLine, 0, limit)
	formatted, total, truncated := FormatHashlines(strings.ToValidUTF8(string(data), "\uFFFD"), startLine, limit, false)
	var header strings.Builder
	fmt.Fprintf(&header, "Spilled output: %s (%d lines", filepath.Base(path), total)
	if truncated {
		shownEnd := min(total, startLine+limit-1)
		fmt.Fprintf(&header, ", showing L%d-%d; call read_file with start_line=%d for more", startLine, shownEnd, shownEnd+1)
	}
	header.WriteString(")\n")
	body, _ := ShapeOutput(header.String()+formatted, "", "", readFileMaxOutputCap)
	return ToolOutput{Title: fmt.Sprintf("Read spilled output (L%d)", startLine), Text: body}
}
