package review

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	DefaultContextLines = 3
	MaxDiffLines        = 50_000
	MaxDiffBytes        = 4 << 20 // 4 MiB
)

// DiffRow represents one aligned display line inside a hunk (either unchanged context,
// pure removal, pure addition, or a paired old/new modification with word-level spans).
type DiffRow struct {
	OldLine, NewLine   string // without trailing '\n'
	OldNum, NewNum     int    // 1-based line number; 0 means absent
	Removed, Added     bool
	OldSpans, NewSpans []ByteSpan
}

// Hunk describes one contiguous reviewable change block between BaseText and CurrText.
// BaseByteStart..BaseByteEnd and CurrByteStart..CurrByteEnd span ONLY the changed lines
// (never leading/trailing context lines), so Accept/Reject operate cleanly and reversibly.
type Hunk struct {
	ID            string
	BaseStartLine int // 0-based start line of the changed core in BaseText
	BaseLineCount int
	BaseByteStart int
	BaseByteEnd   int
	CurrStartLine int // 0-based start line of the changed core in CurrText
	CurrLineCount int
	CurrByteStart int
	CurrByteEnd   int
	DisplayOldLo  int // 0-based inclusive start including context
	DisplayOldHi  int // 0-based exclusive end including context
	DisplayNewLo  int // 0-based inclusive start including context
	DisplayNewHi  int // 0-based exclusive end including context
	Added         int
	Removed       int
	Rows          []DiffRow
}

// DiffResult holds all hunks computed between oldText and newText.
type DiffResult struct {
	Hunks    []Hunk
	Added    int
	Removed  int
	TooLarge bool
}

type lineOpKind uint8

const (
	opEqual lineOpKind = iota
	opDelete
	opInsert
)

type lineOp struct {
	kind   lineOpKind
	oldIdx int // valid when opEqual or opDelete
	newIdx int // valid when opEqual or opInsert
}

type rawSpan struct {
	oldLo, oldHi int
	newLo, newHi int
	ops          []lineOp
}

// ComputeDiff computes exact byte-anchored review hunks transforming oldText into newText
// using linear-space Myers (divide-and-conquer middle-snake) diffing over lines.
func ComputeDiff(oldText, newText string, contextLines int) DiffResult {
	if oldText == newText {
		return DiffResult{}
	}
	if contextLines < 0 {
		contextLines = DefaultContextLines
	}
	if len(oldText) > MaxDiffBytes || len(newText) > MaxDiffBytes {
		return tooLargeFallback(oldText, newText)
	}
	oldLines := splitLinesKeepLF(oldText)
	newLines := splitLinesKeepLF(newText)
	if len(oldLines) > MaxDiffLines || len(newLines) > MaxDiffLines {
		return tooLargeFallback(oldText, newText)
	}

	oldOffs := lineOffsets(oldLines)
	newOffs := lineOffsets(newLines)

	// Trim common prefix and suffix before running Myers.
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd, newEnd := len(oldLines), len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}

	ops := make([]lineOp, 0, len(oldLines)+len(newLines))
	for i := 0; i < prefix; i++ {
		ops = append(ops, lineOp{kind: opEqual, oldIdx: i, newIdx: i})
	}
	midOps := myersDiff(oldLines[prefix:oldEnd], newLines[prefix:newEnd], prefix, prefix)
	ops = append(ops, midOps...)
	for i := 0; i < len(oldLines)-oldEnd; i++ {
		ops = append(ops, lineOp{kind: opEqual, oldIdx: oldEnd + i, newIdx: newEnd + i})
	}

	// Group changed runs that are within 2*contextLines of each other into hunks.
	type changeRange struct {
		opStart, opEnd int // indices into ops spanning first change to last change (exclusive)
	}
	var ranges []changeRange
	i := 0
	for i < len(ops) {
		if ops[i].kind == opEqual {
			i++
			continue
		}
		start := i
		for i < len(ops) && ops[i].kind != opEqual {
			i++
		}
		end := i
		if len(ranges) > 0 {
			prev := &ranges[len(ranges)-1]
			gap := start - prev.opEnd
			if gap <= contextLines*2 {
				prev.opEnd = end
				continue
			}
		}
		ranges = append(ranges, changeRange{opStart: start, opEnd: end})
	}

	res := DiffResult{Hunks: make([]Hunk, 0, len(ranges))}
	for _, rg := range ranges {
		coreOps := ops[rg.opStart:rg.opEnd]
		baseStart, baseEnd := -1, -1
		currStart, currEnd := -1, -1
		for _, op := range coreOps {
			switch op.kind {
			case opEqual:
				if baseStart < 0 {
					baseStart = op.oldIdx
				}
				baseEnd = op.oldIdx + 1
				if currStart < 0 {
					currStart = op.newIdx
				}
				currEnd = op.newIdx + 1
			case opDelete:
				if baseStart < 0 {
					baseStart = op.oldIdx
				}
				baseEnd = op.oldIdx + 1
			case opInsert:
				if currStart < 0 {
					currStart = op.newIdx
				}
				currEnd = op.newIdx + 1
			}
		}
		// Anchor pure insertion / pure deletion to the exact preceding line index.
		if baseStart < 0 {
			baseStart = anchorOldIndex(ops, rg.opStart, len(oldLines))
			baseEnd = baseStart
		}
		if currStart < 0 {
			currStart = anchorNewIndex(ops, rg.opStart, len(newLines))
			currEnd = currStart
		}

		ctxBeforeStart := max(0, rg.opStart-contextLines)
		// Do not include non-equal ops from an earlier range (impossible due to merge rule,
		// but clamp defensively).
		for ctxBeforeStart < rg.opStart && ops[ctxBeforeStart].kind != opEqual {
			ctxBeforeStart++
		}
		ctxAfterEnd := min(len(ops), rg.opEnd+contextLines)
		for k := rg.opEnd; k < ctxAfterEnd; k++ {
			if ops[k].kind != opEqual {
				ctxAfterEnd = k
				break
			}
		}

		displayOps := ops[ctxBeforeStart:ctxAfterEnd]
		rows, added, removed := buildDiffRows(displayOps, oldLines, newLines)

		dispOldLo := baseStart
		dispOldHi := baseEnd
		dispNewLo := currStart
		dispNewHi := currEnd
		for _, op := range displayOps {
			if op.kind == opEqual || op.kind == opDelete {
				if op.oldIdx < dispOldLo {
					dispOldLo = op.oldIdx
				}
				if op.oldIdx+1 > dispOldHi {
					dispOldHi = op.oldIdx + 1
				}
			}
			if op.kind == opEqual || op.kind == opInsert {
				if op.newIdx < dispNewLo {
					dispNewLo = op.newIdx
				}
				if op.newIdx+1 > dispNewHi {
					dispNewHi = op.newIdx + 1
				}
			}
		}

		bStart, bEnd := oldOffs[baseStart], oldOffs[baseEnd]
		cStart, cEnd := newOffs[currStart], newOffs[currEnd]
		h := Hunk{
			ID:            hunkFingerprint(oldText[bStart:bEnd], newText[cStart:cEnd], baseStart, currStart),
			BaseStartLine: baseStart,
			BaseLineCount: baseEnd - baseStart,
			BaseByteStart: bStart,
			BaseByteEnd:   bEnd,
			CurrStartLine: currStart,
			CurrLineCount: currEnd - currStart,
			CurrByteStart: cStart,
			CurrByteEnd:   cEnd,
			DisplayOldLo:  dispOldLo,
			DisplayOldHi:  dispOldHi,
			DisplayNewLo:  dispNewLo,
			DisplayNewHi:  dispNewHi,
			Added:         added,
			Removed:       removed,
			Rows:          rows,
		}
		res.Hunks = append(res.Hunks, h)
		res.Added += added
		res.Removed += removed
	}
	return res
}

func tooLargeFallback(oldText, newText string) DiffResult {
	oldLines := strings.Count(oldText, "\n")
	if oldText != "" && !strings.HasSuffix(oldText, "\n") {
		oldLines++
	}
	newLines := strings.Count(newText, "\n")
	if newText != "" && !strings.HasSuffix(newText, "\n") {
		newLines++
	}
	h := Hunk{
		ID:            hunkFingerprint(fmt.Sprintf("%d", len(oldText)), fmt.Sprintf("%d", len(newText)), 0, 0),
		BaseStartLine: 0,
		BaseLineCount: oldLines,
		BaseByteStart: 0,
		BaseByteEnd:   len(oldText),
		CurrStartLine: 0,
		CurrLineCount: newLines,
		CurrByteStart: 0,
		CurrByteEnd:   len(newText),
		Added:         newLines,
		Removed:       oldLines,
		Rows: []DiffRow{{
			OldLine: fmt.Sprintf("Large file diff truncated (%d lines / %d bytes)", oldLines, len(oldText)),
			NewLine: fmt.Sprintf("Large file diff truncated (%d lines / %d bytes)", newLines, len(newText)),
			Removed: true,
			Added:   true,
		}},
	}
	return DiffResult{
		Hunks:    []Hunk{h},
		Added:    newLines,
		Removed:  oldLines,
		TooLarge: true,
	}
}

func buildDiffRows(ops []lineOp, oldLines, newLines []string) ([]DiffRow, int, int) {
	var rows []DiffRow
	var delBuf []int
	var insBuf []int
	added, removed := 0, 0

	flush := func() {
		if len(delBuf) == 0 && len(insBuf) == 0 {
			return
		}
		n := max(len(delBuf), len(insBuf))
		for i := 0; i < n; i++ {
			var r DiffRow
			if i < len(delBuf) {
				idx := delBuf[i]
				r.OldLine = trimLineLF(oldLines[idx])
				r.OldNum = idx + 1
				r.Removed = true
				removed++
			}
			if i < len(insBuf) {
				idx := insBuf[i]
				r.NewLine = trimLineLF(newLines[idx])
				r.NewNum = idx + 1
				r.Added = true
				added++
			}
			if r.Removed && r.Added {
				r.OldSpans, r.NewSpans = ComputeWordDiffSpans(r.OldLine, r.NewLine)
			}
			rows = append(rows, r)
		}
		delBuf = delBuf[:0]
		insBuf = insBuf[:0]
	}

	for _, op := range ops {
		switch op.kind {
		case opEqual:
			flush()
			line := trimLineLF(newLines[op.newIdx])
			rows = append(rows, DiffRow{
				OldLine: line,
				NewLine: line,
				OldNum:  op.oldIdx + 1,
				NewNum:  op.newIdx + 1,
			})
		case opDelete:
			delBuf = append(delBuf, op.oldIdx)
		case opInsert:
			insBuf = append(insBuf, op.newIdx)
		}
	}
	flush()
	return rows, added, removed
}

func anchorOldIndex(ops []lineOp, pos int, oldLen int) int {
	for i := pos - 1; i >= 0; i-- {
		if ops[i].kind == opEqual || ops[i].kind == opDelete {
			return ops[i].oldIdx + 1
		}
	}
	for i := pos; i < len(ops); i++ {
		if ops[i].kind == opEqual || ops[i].kind == opDelete {
			return ops[i].oldIdx
		}
	}
	return oldLen
}

func anchorNewIndex(ops []lineOp, pos int, newLen int) int {
	for i := pos - 1; i >= 0; i-- {
		if ops[i].kind == opEqual || ops[i].kind == opInsert {
			return ops[i].newIdx + 1
		}
	}
	for i := pos; i < len(ops); i++ {
		if ops[i].kind == opEqual || ops[i].kind == opInsert {
			return ops[i].newIdx
		}
	}
	return newLen
}

func splitLinesKeepLF(s string) []string {
	if s == "" {
		return nil
	}
	out := make([]string, 0, strings.Count(s, "\n")+1)
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func lineOffsets(lines []string) []int {
	offs := make([]int, len(lines)+1)
	for i, l := range lines {
		offs[i+1] = offs[i] + len(l)
	}
	return offs
}

func trimLineLF(s string) string {
	s = strings.TrimSuffix(s, "\n")
	return strings.TrimSuffix(s, "\r")
}

func hunkFingerprint(oldSlice, newSlice string, oldLine, newLine int) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d:%d\x00%s\x00%s", oldLine, newLine, oldSlice, newSlice)
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// myersDiff computes an exact shortest edit script between a and b in O((N+M)D) time
// and O(N+M) memory via Eugene Myers's linear-space divide-and-conquer algorithm.
func myersDiff(a, b []string, aOff, bOff int) []lineOp {
	n, m := len(a), len(b)
	if n == 0 && m == 0 {
		return nil
	}
	if n == 0 {
		ops := make([]lineOp, m)
		for j := 0; j < m; j++ {
			ops[j] = lineOp{kind: opInsert, newIdx: bOff + j}
		}
		return ops
	}
	if m == 0 {
		ops := make([]lineOp, n)
		for i := 0; i < n; i++ {
			ops[i] = lineOp{kind: opDelete, oldIdx: aOff + i}
		}
		return ops
	}

	// Trim matching edges on each recursive slice.
	pre := 0
	for pre < n && pre < m && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < n-pre && suf < m-pre && a[n-1-suf] == b[m-1-suf] {
		suf++
	}
	var out []lineOp
	for i := 0; i < pre; i++ {
		out = append(out, lineOp{kind: opEqual, oldIdx: aOff + i, newIdx: bOff + i})
	}
	na, nb := a[pre:n-suf], b[pre:m-suf]
	if len(na) == 0 {
		for j := 0; j < len(nb); j++ {
			out = append(out, lineOp{kind: opInsert, newIdx: bOff + pre + j})
		}
	} else if len(nb) == 0 {
		for i := 0; i < len(na); i++ {
			out = append(out, lineOp{kind: opDelete, oldIdx: aOff + pre + i})
		}
	} else {
		x, y, u, v := findMiddleSnake(na, nb)
		if x > 0 || y > 0 {
			out = append(out, myersDiff(na[:x], nb[:y], aOff+pre, bOff+pre)...)
		}
		for i := 0; i < u-x; i++ {
			out = append(out, lineOp{kind: opEqual, oldIdx: aOff + pre + x + i, newIdx: bOff + pre + y + i})
		}
		if u < len(na) || v < len(nb) {
			out = append(out, myersDiff(na[u:], nb[v:], aOff+pre+u, bOff+pre+v)...)
		}
	}
	for i := 0; i < suf; i++ {
		out = append(out, lineOp{kind: opEqual, oldIdx: aOff + n - suf + i, newIdx: bOff + m - suf + i})
	}
	return out
}

// findMiddleSnake locates a middle snake (x,y)->(u,v) along an optimal edit path.
func findMiddleSnake(a, b []string) (x, y, u, v int) {
	n, m := len(a), len(b)
	delta := n - m
	odd := (delta & 1) != 0
	maxD := (n + m + 1) / 2
	offset := maxD + 1
	size := 2*offset + 1
	vf := make([]int, size)
	vb := make([]int, size)

	for d := 0; d <= maxD; d++ {
		// Forward search.
		for k := -d; k <= d; k += 2 {
			var cx int
			if k == -d || (k != d && vf[offset+k-1] < vf[offset+k+1]) {
				cx = vf[offset+k+1]
			} else {
				cx = vf[offset+k-1] + 1
			}
			cy := cx - k
			sx, sy := cx, cy
			for cx < n && cy < m && a[cx] == b[cy] {
				cx++
				cy++
			}
			vf[offset+k] = cx
			if odd && k >= delta-(d-1) && k <= delta+(d-1) {
				bk := delta - k
				if vf[offset+k]+vb[offset+bk] >= n {
					return sx, sy, cx, cy
				}
			}
		}
		// Backward search.
		for k := -d; k <= d; k += 2 {
			var bx int
			if k == -d || (k != d && vb[offset+k-1] < vb[offset+k+1]) {
				bx = vb[offset+k+1]
			} else {
				bx = vb[offset+k-1] + 1
			}
			by := bx - k
			sbx, sby := bx, by
			for bx < n && by < m && a[n-1-bx] == b[m-1-by] {
				bx++
				by++
			}
			vb[offset+k] = bx
			if !odd && k >= delta-d && k <= delta+d {
				fk := delta - k
				if vf[offset+fk]+vb[offset+k] >= n {
					return n - bx, m - by, n - sbx, m - sby
				}
			}
		}
	}
	return 0, 0, 0, 0
}
