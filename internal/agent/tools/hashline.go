package tools

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
)

const maxHashlineDisplayBytes = 2000

const hexDigits = "0123456789abcdef"

// LineHash returns a compact 4-hex-character deterministic anchor hash for one
// normalized line of text (inspired by Pi's hashline editing paradigm).
func LineHash(line string) string {
	normalized := strings.TrimRight(line, "\r")
	h := fnv.New32a()
	_, _ = h.Write([]byte(normalized))
	v := h.Sum32() & 0xFFFF
	buf := [4]byte{
		hexDigits[(v>>12)&0xF],
		hexDigits[(v>>8)&0xF],
		hexDigits[(v>>4)&0xF],
		hexDigits[v&0xF],
	}
	return string(buf[:])
}

func appendHashline(sb *strings.Builder, ln int, line string, withHashes bool) {
	var numBuf [24]byte
	sb.Write(strconv.AppendInt(numBuf[:0], int64(ln), 10))
	if withHashes {
		sb.WriteByte(':')
		sb.WriteString(LineHash(line))
	}
	sb.WriteString("| ")
	if len(line) > maxHashlineDisplayBytes {
		cut := maxHashlineDisplayBytes
		for cut > 0 && (line[cut]&0xC0) == 0x80 {
			cut--
		}
		sb.WriteString(line[:cut])
		sb.WriteString("… [+")
		sb.Write(strconv.AppendInt(numBuf[:0], int64(len(line)-cut), 10))
		sb.WriteString(" bytes]")
	} else {
		sb.WriteString(line)
	}
	sb.WriteByte('\n')
}

// FormatHashlines renders lines [startLine .. startLine+limit-1] (1-based)
// with compact "LINE:HASH| content" anchors.
func FormatHashlines(content string, startLine, limit int, withHashes bool) (string, int, bool) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if normalized == "" {
		return "", 0, false
	}
	lines := strings.Split(normalized, "\n")
	total := len(lines)
	if startLine <= 0 {
		startLine = 1
	}
	if startLine > total {
		return fmt.Sprintf("(file has %d lines; start_line %d is past EOF)", total, startLine), total, false
	}
	if limit <= 0 {
		limit = 500
	}
	endLine := min(total, startLine+limit-1)
	truncated := endLine < total

	var sb strings.Builder
	estPerLine := 64
	if withHashes {
		estPerLine = 72
	}
	sb.Grow((endLine - startLine + 1) * estPerLine)
	for ln := startLine; ln <= endLine; ln++ {
		appendHashline(&sb, ln, lines[ln-1], withHashes)
	}
	return sb.String(), total, truncated
}

// LineRange represents a 1-based inclusive [Start, End] line span.
type LineRange struct {
	Start int `json:"start_line"`
	End   int `json:"end_line"`
}

// FormatHashlineRanges renders multiple 1-based inclusive ranges of content in
// ascending, merged order with compact gap markers between disjoint sections.
func FormatHashlineRanges(content string, ranges []LineRange, maxTotalLines int, withHashes bool) (string, int, bool) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if normalized == "" {
		return "", 0, false
	}
	lines := strings.Split(normalized, "\n")
	total := len(lines)
	if maxTotalLines <= 0 {
		maxTotalLines = 2000
	}

	cleaned := make([]LineRange, 0, len(ranges))
	for _, r := range ranges {
		s, e := r.Start, r.End
		if s <= 0 {
			s = 1
		}
		if e <= 0 || e < s {
			e = s + 199
		}
		if s > total {
			continue
		}
		if e > total {
			e = total
		}
		cleaned = append(cleaned, LineRange{Start: s, End: e})
	}
	if len(cleaned) == 0 {
		return fmt.Sprintf("(file has %d lines; requested ranges are past EOF)", total), total, false
	}
	sort.Slice(cleaned, func(i, j int) bool {
		if cleaned[i].Start != cleaned[j].Start {
			return cleaned[i].Start < cleaned[j].Start
		}
		return cleaned[i].End < cleaned[j].End
	})
	merged := cleaned[:0]
	for _, r := range cleaned {
		if len(merged) == 0 || r.Start > merged[len(merged)-1].End+1 {
			merged = append(merged, r)
		} else if r.End > merged[len(merged)-1].End {
			merged[len(merged)-1].End = r.End
		}
	}

	var sb strings.Builder
	emitted := 0
	truncated := false
	for idx, r := range merged {
		if idx > 0 {
			fmt.Fprintf(&sb, "... (lines %d-%d omitted) ...\n", merged[idx-1].End+1, r.Start-1)
		}
		for ln := r.Start; ln <= r.End; ln++ {
			if emitted >= maxTotalLines {
				truncated = true
				break
			}
			appendHashline(&sb, ln, lines[ln-1], withHashes)
			emitted++
		}
		if truncated {
			break
		}
	}
	return sb.String(), total, truncated
}

// ParseAnchor parses a "LINE:HASH" anchor such as "42:a3f1".
func ParseAnchor(anchor string) (int, string, error) {
	anchor = strings.TrimSpace(anchor)
	lineStr, hash, ok := strings.Cut(anchor, ":")
	if !ok {
		return 0, "", fmt.Errorf("invalid anchor %q (expected format LINE:HASH, e.g. 42:a3f1)", anchor)
	}
	ln, err := strconv.Atoi(strings.TrimSpace(lineStr))
	if err != nil || ln <= 0 {
		return 0, "", fmt.Errorf("invalid line number in anchor %q", anchor)
	}
	hash = strings.ToLower(strings.TrimSpace(hash))
	if len(hash) != 4 {
		return 0, "", fmt.Errorf("invalid hash length in anchor %q (expected 4 hex chars)", anchor)
	}
	return ln, hash, nil
}

// HashlineOp describes one atomic line-range edit anchored by content hashes.
type HashlineOp struct {
	Op          string `json:"op,omitempty"`           // "replace" (default) | "insert_after" | "insert_before" | "delete"
	StartAnchor string `json:"start_anchor,omitempty"` // "LINE:HASH"
	EndAnchor   string `json:"end_anchor,omitempty"`   // optional for single-line replace/delete; defaults to StartAnchor
	Anchor      string `json:"anchor,omitempty"`       // convenience alias for single-line op / insert_after / insert_before
	NewText     string `json:"new_text,omitempty"`
}

// ApplyHashlineEdits validates EVERY anchor hash against content before mutating
// anything, rejects overlapping or stale edits with fresh surrounding hashline
// context, and applies all edits atomically in reverse order.
func ApplyHashlineEdits(content string, ops []HashlineOp) (string, int, error) {
	res, count, _, err := applyHashlineEditsDetailed(content, ops)
	return res, count, err
}

func applyHashlineEditsDetailed(content string, ops []HashlineOp) (string, int, []LineRange, error) {
	if len(ops) == 0 {
		return content, 0, nil, fmt.Errorf("at least one hashline edit operation is required")
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	hadTrailingLF := strings.HasSuffix(normalized, "\n")
	lines := strings.Split(normalized, "\n")
	if hadTrailingLF && len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	type resolvedOp struct {
		kind     string
		startIdx int // 0-based inclusive
		endIdx   int // 0-based inclusive (for replace/delete)
		newLines []string
	}
	resolved := make([]resolvedOp, 0, len(ops))

	verify := func(anchor string) (int, error) {
		ln, wantHash, err := ParseAnchor(anchor)
		if err != nil {
			return 0, err
		}
		if ln < 1 || ln > len(lines) {
			return 0, fmt.Errorf("anchor %q out of range (file has %d lines)", anchor, len(lines))
		}
		gotHash := LineHash(lines[ln-1])
		if gotHash != wantHash {
			return 0, fmt.Errorf("stale anchor %q: line %d currently hashes to %s.\nFresh lines around line %d:\n%s",
				anchor, ln, gotHash, ln, snippetWithHashes(lines, ln-2, ln+2))
		}
		return ln - 1, nil
	}

	for i, raw := range ops {
		kind := strings.ToLower(strings.TrimSpace(raw.Op))
		if kind == "" {
			kind = "replace"
		}
		startAnc := strings.TrimSpace(raw.StartAnchor)
		if startAnc == "" {
			startAnc = strings.TrimSpace(raw.Anchor)
		}
		if startAnc == "" {
			return "", 0, nil, fmt.Errorf("edit[%d]: start_anchor or anchor is required", i)
		}
		sIdx, err := verify(startAnc)
		if err != nil {
			return "", 0, nil, fmt.Errorf("edit[%d]: %w", i, err)
		}
		eIdx := sIdx
		if kind == "replace" || kind == "delete" {
			if endAnc := strings.TrimSpace(raw.EndAnchor); endAnc != "" {
				eIdx, err = verify(endAnc)
				if err != nil {
					return "", 0, nil, fmt.Errorf("edit[%d]: %w", i, err)
				}
				if eIdx < sIdx {
					return "", 0, nil, fmt.Errorf("edit[%d]: end_anchor line %d is before start_anchor line %d", i, eIdx+1, sIdx+1)
				}
			}
		} else if kind != "insert_after" && kind != "insert_before" {
			return "", 0, nil, fmt.Errorf("edit[%d]: unsupported op %q (use replace, insert_after, insert_before, or delete)", i, kind)
		}

		var newLines []string
		if kind != "delete" {
			nt := strings.ReplaceAll(raw.NewText, "\r\n", "\n")
			nt = strings.TrimSuffix(nt, "\n")
			if nt != "" || kind == "replace" {
				if nt == "" && raw.NewText == "" {
					newLines = nil
				} else {
					newLines = strings.Split(nt, "\n")
				}
			}
		}
		resolved = append(resolved, resolvedOp{
			kind:     kind,
			startIdx: sIdx,
			endIdx:   eIdx,
			newLines: newLines,
		})
	}

	// Sort ascending to check overlaps, then apply in reverse order so earlier indices stay stable.
	sort.Slice(resolved, func(i, j int) bool {
		if resolved[i].startIdx != resolved[j].startIdx {
			return resolved[i].startIdx < resolved[j].startIdx
		}
		return resolved[i].endIdx < resolved[j].endIdx
	})
	for i := 1; i < len(resolved); i++ {
		prev, cur := resolved[i-1], resolved[i]
		if cur.startIdx <= prev.endIdx && (prev.kind != "insert_before" || cur.kind != "insert_after") {
			return "", 0, nil, fmt.Errorf("overlapping hashline edits near lines %d..%d", prev.startIdx+1, cur.endIdx+1)
		}
	}

	// Track post-edit 1-based line ranges in ascending order by accumulating line delta.
	changedRanges := make([]LineRange, 0, len(resolved))
	lineDelta := 0
	for _, op := range resolved {
		var postStart, postEnd int
		switch op.kind {
		case "replace", "delete":
			oldSpan := op.endIdx - op.startIdx + 1
			newSpan := len(op.newLines)
			postStart = op.startIdx + lineDelta + 1
			postEnd = postStart + max(1, newSpan) - 1
			lineDelta += newSpan - oldSpan
		case "insert_after":
			postStart = op.startIdx + lineDelta + 2
			postEnd = postStart + max(1, len(op.newLines)) - 1
			lineDelta += len(op.newLines)
		case "insert_before":
			postStart = op.startIdx + lineDelta + 1
			postEnd = postStart + max(1, len(op.newLines)) - 1
			lineDelta += len(op.newLines)
		}
		changedRanges = append(changedRanges, LineRange{Start: max(1, postStart-2), End: postEnd + 2})
	}

	outLines := append([]string(nil), lines...)
	for i := len(resolved) - 1; i >= 0; i-- {
		op := resolved[i]
		switch op.kind {
		case "replace", "delete":
			tail := append([]string(nil), outLines[op.endIdx+1:]...)
			outLines = append(outLines[:op.startIdx], op.newLines...)
			outLines = append(outLines, tail...)
		case "insert_after":
			pos := op.startIdx + 1
			tail := append([]string(nil), outLines[pos:]...)
			outLines = append(outLines[:pos], op.newLines...)
			outLines = append(outLines, tail...)
		case "insert_before":
			pos := op.startIdx
			tail := append([]string(nil), outLines[pos:]...)
			outLines = append(outLines[:pos], op.newLines...)
			outLines = append(outLines, tail...)
		}
	}

	res := strings.Join(outLines, "\n")
	if hadTrailingLF || (res != "" && len(lines) == 0) {
		res += "\n"
	}
	return res, len(resolved), changedRanges, nil
}

func snippetWithHashes(lines []string, fromLine, toLine int) string {
	if len(lines) == 0 {
		return ""
	}
	if fromLine < 1 {
		fromLine = 1
	}
	if toLine > len(lines) {
		toLine = len(lines)
	}
	if fromLine > toLine {
		return ""
	}
	var sb strings.Builder
	for ln := fromLine; ln <= toLine; ln++ {
		appendHashline(&sb, ln, lines[ln-1], true)
	}
	return sb.String()
}
