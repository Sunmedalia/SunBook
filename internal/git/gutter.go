package git

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxGutterBytes limits base/buffer size eligible for live gutter diffing so
	// multi-megabyte files never stall editing.
	MaxGutterBytes = 1024 * 1024
	// MaxGutterLines bounds line-diff work on very large files.
	MaxGutterLines = 25000
	maxMyersD      = 1024
)

// GutterKind classifies a single 0-based buffer line against the Git base.
type GutterKind uint8

const (
	GutterNone GutterKind = iota
	GutterAdded
	GutterModified
	GutterDeleted
)

// GutterHunk describes one contiguous changed block in the current buffer.
type GutterHunk struct {
	StartLine int        // 0-based first line in current buffer
	EndLine   int        // 0-based inclusive last line in current buffer
	Kind      GutterKind // primary kind for display/summary
	Added     int
	Removed   int
}

// GutterDiff holds per-line markers and sorted hunks for an editor document.
type GutterDiff struct {
	Lines []GutterKind
	Hunks []GutterHunk
}

// LineKind returns the gutter marker for 0-based line row.
func (d GutterDiff) LineKind(row int) GutterKind {
	if row < 0 || row >= len(d.Lines) {
		return GutterNone
	}
	return d.Lines[row]
}

// BlameLine stores commit attribution metadata for one line of a file.
type BlameLine struct {
	Hash        string
	Author      string
	AuthorTime  time.Time
	Summary     string
	Uncommitted bool
}

// ReadBaseContent reads the Git comparison base for a repository-relative
// slash-separated path: HEAD:<path> when available, falling back to the staged
// index snapshot (:0:<path>). Returns ("", false, nil) when the path is
// untracked, ignored, binary, or exceeds MaxGutterBytes.
func ReadBaseContent(ctx context.Context, root, relPath string) (string, bool, error) {
	if root == "" || relPath == "" {
		return "", false, nil
	}
	raw, err := Run(ctx, root, "show", "HEAD:"+relPath)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		raw, err = Run(ctx, root, "show", ":0:"+relPath)
		if err != nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			return "", false, nil
		}
	}
	if len(raw) > MaxGutterBytes || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return "", false, nil
	}
	return normalizeText(raw), true, nil
}

// ComputeGutterDiff computes per-line added/modified/deleted gutter markers and
// contiguous hunks between baseText and currentText without invoking git.
func ComputeGutterDiff(baseText, currentText string) GutterDiff {
	if len(baseText) > MaxGutterBytes || len(currentText) > MaxGutterBytes {
		return GutterDiff{}
	}
	baseLines := splitGutterLines(normalizeText(baseText))
	currLines := splitGutterLines(normalizeText(currentText))
	return ComputeGutterDiffLines(baseLines, currLines)
}

// SplitGutterLines normalizes line endings and splits text into logical lines
// suitable for caching base snapshots across buffer edits.
func SplitGutterLines(text string) []string {
	return splitGutterLines(normalizeText(text))
}

func splitGutterLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return []string{""}
	}
	return strings.Split(s, "\n")
}

// ComputeGutterDiffLines computes per-line gutter indicators and ordered hunks
// from pre-split base and current lines.
func ComputeGutterDiffLines(baseLines, currLines []string) GutterDiff {
	if len(baseLines) > MaxGutterLines || len(currLines) > MaxGutterLines {
		return GutterDiff{}
	}
	blocks := diffLineBlocks(baseLines, currLines)
	if len(blocks) == 0 {
		return GutterDiff{}
	}
	lineCount := max(1, len(currLines))
	diff := GutterDiff{
		Lines: make([]GutterKind, lineCount),
		Hunks: make([]GutterHunk, 0, len(blocks)),
	}
	for _, blk := range blocks {
		switch {
		case blk.oldCount == 0 && blk.newCount > 0:
			start := blk.newStart
			end := min(lineCount-1, blk.newStart+blk.newCount-1)
			for row := start; row <= end; row++ {
				diff.Lines[row] = GutterAdded
			}
			diff.Hunks = append(diff.Hunks, GutterHunk{
				StartLine: start,
				EndLine:   end,
				Kind:      GutterAdded,
				Added:     blk.newCount,
			})
		case blk.oldCount > 0 && blk.newCount == 0:
			anchor := blk.newStart - 1
			if anchor < 0 {
				anchor = 0
			}
			if anchor >= lineCount {
				anchor = lineCount - 1
			}
			if diff.Lines[anchor] == GutterNone {
				diff.Lines[anchor] = GutterDeleted
			}
			diff.Hunks = append(diff.Hunks, GutterHunk{
				StartLine: anchor,
				EndLine:   anchor,
				Kind:      GutterDeleted,
				Removed:   blk.oldCount,
			})
		case blk.oldCount > 0 && blk.newCount > 0:
			start := blk.newStart
			end := min(lineCount-1, blk.newStart+blk.newCount-1)
			modifiedCount := min(blk.oldCount, blk.newCount)
			for i := 0; i < blk.newCount && start+i < lineCount; i++ {
				if i < modifiedCount {
					diff.Lines[start+i] = GutterModified
				} else {
					diff.Lines[start+i] = GutterAdded
				}
			}
			diff.Hunks = append(diff.Hunks, GutterHunk{
				StartLine: start,
				EndLine:   end,
				Kind:      GutterModified,
				Added:     blk.newCount,
				Removed:   blk.oldCount,
			})
		}
	}
	return diff
}

type lineBlock struct {
	oldStart, oldCount int
	newStart, newCount int
}

type diffOp uint8

const (
	opEqual diffOp = iota
	opDelete
	opInsert
)

func diffLineBlocks(a, b []string) []lineBlock {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]
	if len(midA) == 0 && len(midB) == 0 {
		return nil
	}
	if len(midA) == 0 || len(midB) == 0 {
		return []lineBlock{{
			oldStart: prefix, oldCount: len(midA),
			newStart: prefix, newCount: len(midB),
		}}
	}
	ops, ok := myersLineOps(midA, midB)
	if !ok {
		return []lineBlock{{
			oldStart: prefix, oldCount: len(midA),
			newStart: prefix, newCount: len(midB),
		}}
	}
	var blocks []lineBlock
	oi, ni := prefix, prefix
	inBlock := false
	var cur lineBlock
	flush := func() {
		if inBlock {
			blocks = append(blocks, cur)
			inBlock = false
		}
	}
	for _, op := range ops {
		switch op {
		case opEqual:
			flush()
			oi++
			ni++
		case opDelete:
			if !inBlock {
				cur = lineBlock{oldStart: oi, newStart: ni}
				inBlock = true
			}
			cur.oldCount++
			oi++
		case opInsert:
			if !inBlock {
				cur = lineBlock{oldStart: oi, newStart: ni}
				inBlock = true
			}
			cur.newCount++
			ni++
		}
	}
	flush()
	return blocks
}

// myersLineOps computes a shortest edit script between a and b bounded by
// maxMyersD edits. Returns (nil, false) if the edit distance exceeds maxMyersD.
func myersLineOps(a, b []string) ([]diffOp, bool) {
	n, m := len(a), len(b)
	limit := min(n+m, maxMyersD)
	offset := limit
	v := make([]int32, 2*limit+1)
	trace := make([][]int32, 0, min(limit+1, 64))

	foundD := -1
	for d := 0; d <= limit; d++ {
		reached := false
		for k := -d; k <= d; k += 2 {
			var x int32
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - int32(k)
			for int(x) < n && int(y) < m && a[x] == b[y] {
				x++
				y++
			}
			v[offset+k] = x
			if int(x) == n && int(y) == m {
				reached = true
				break
			}
		}
		if reached {
			foundD = d
			break
		}
		snap := make([]int32, 2*d+1)
		copy(snap, v[offset-d:offset+d+1])
		trace = append(trace, snap)
	}
	if foundD < 0 {
		return nil, false
	}

	ops := make([]diffOp, 0, n+m)
	x, y := n, m
	for step := foundD; step > 0; step-- {
		prev := trace[step-1]
		k := x - y
		var prevK int
		if k == -step || (k != step && prev[k-1+(step-1)] < prev[k+1+(step-1)]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := int(prev[prevK+(step-1)])
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			ops = append(ops, opEqual)
			x--
			y--
		}
		if x == prevX {
			ops = append(ops, opInsert)
			y--
		} else {
			ops = append(ops, opDelete)
			x--
		}
	}
	for x > 0 && y > 0 {
		ops = append(ops, opEqual)
		x--
		y--
	}
	for i, j := 0, len(ops)-1; i < j; i, j = i+1, j-1 {
		ops[i], ops[j] = ops[j], ops[i]
	}
	return ops, true
}

// BlameFile runs `git blame --porcelain` for a repository-relative path and
// returns a 0-indexed slice of BlameLine entries (one per line).
func BlameFile(ctx context.Context, root, relPath string) ([]BlameLine, error) {
	if root == "" || relPath == "" {
		return nil, nil
	}
	out, err := Run(ctx, root, "blame", "--porcelain", "--", relPath)
	if err != nil {
		return nil, err
	}
	return ParseBlamePorcelain(out), nil
}

// ParseBlamePorcelain parses `git blame --porcelain` output into a 0-based
// per-line slice, carrying cached commit metadata across repeated commit hashes.
func ParseBlamePorcelain(raw string) []BlameLine {
	if raw == "" {
		return nil
	}
	commits := map[string]BlameLine{}
	var result []BlameLine
	var currentHash string
	finalLine := 0
	inEntry := false

	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if !inEntry {
			if line == "" {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 3 || !isHexCommitHash(fields[0]) {
				continue
			}
			ln, err := strconv.Atoi(fields[2])
			if err != nil || ln <= 0 {
				continue
			}
			currentHash = fields[0]
			finalLine = ln
			inEntry = true
			if _, ok := commits[currentHash]; !ok {
				commits[currentHash] = BlameLine{
					Hash:        currentHash,
					Uncommitted: isZeroHash(currentHash),
				}
			}
			continue
		}
		if strings.HasPrefix(line, "\t") {
			if finalLine > len(result) {
				grown := make([]BlameLine, finalLine)
				copy(grown, result)
				result = grown
			}
			result[finalLine-1] = commits[currentHash]
			inEntry = false
			continue
		}
		info := commits[currentHash]
		switch {
		case strings.HasPrefix(line, "author "):
			info.Author = sanitizeBlameField(strings.TrimPrefix(line, "author "))
		case strings.HasPrefix(line, "author-time "):
			if sec, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "author-time ")), 10, 64); err == nil && sec > 0 {
				info.AuthorTime = time.Unix(sec, 0)
			}
		case strings.HasPrefix(line, "summary "):
			info.Summary = sanitizeBlameField(strings.TrimPrefix(line, "summary "))
		}
		commits[currentHash] = info
	}
	return result
}

func isHexCommitHash(s string) bool {
	if len(s) < 40 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func isZeroHash(s string) bool {
	return s != "" && strings.Trim(s, "0") == ""
}

func sanitizeBlameField(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s)
	return strings.TrimSpace(s)
}

// FormatRelativeTime formats t relative to now in compact form (e.g. "5m ago",
// "2d ago", "3mo ago").
func FormatRelativeTime(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := now.Sub(t)
	if d < time.Minute {
		return "just now"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	}
	days := int(d / (24 * time.Hour))
	if days < 30 {
		return fmt.Sprintf("%dd ago", days)
	}
	if days < 365 {
		return fmt.Sprintf("%dmo ago", max(1, days/30))
	}
	return fmt.Sprintf("%dy ago", max(1, days/365))
}

// FormatBlameVirtualText formats a BlameLine as concise inline virtual text.
func FormatBlameVirtualText(b BlameLine, now time.Time) string {
	if b.Uncommitted {
		return "Uncommitted changes"
	}
	if b.Hash == "" && b.Author == "" && b.Summary == "" {
		return ""
	}
	author := b.Author
	if author == "" {
		author = "Unknown"
	}
	rel := FormatRelativeTime(b.AuthorTime, now)
	meta := author
	if rel != "" {
		meta += ", " + rel
	}
	if b.Summary != "" {
		return meta + " · " + b.Summary
	}
	return meta
}
