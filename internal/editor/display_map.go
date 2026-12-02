package editor

import (
	"sort"
	"strings"

	"github.com/rivo/uniseg"
	"sunbook/internal/text"
)

// FoldRegion hides logical lines [StartLine+1 .. EndLine] behind StartLine.
type FoldRegion struct {
	StartLine int
	EndLine   int
}

// FoldSet stores sorted, non-overlapping collapsed fold regions for a View.
type FoldSet struct {
	Folds []FoldRegion
}

// Fold collapses [startLine+1 .. endLine], merging or replacing overlapping folds.
func (fs *FoldSet) Fold(startLine, endLine int) bool {
	if endLine <= startLine || startLine < 0 {
		return false
	}
	// Replace any existing fold contained inside [startLine, endLine].
	out := fs.Folds[:0]
	for _, f := range fs.Folds {
		if f.StartLine == startLine && f.EndLine == endLine {
			return false
		}
		if f.StartLine >= startLine && f.EndLine <= endLine {
			continue
		}
		if startLine > f.StartLine && startLine <= f.EndLine {
			// Already inside an outer collapsed fold.
			return false
		}
		out = append(out, f)
	}
	out = append(out, FoldRegion{StartLine: startLine, EndLine: endLine})
	sort.Slice(out, func(i, j int) bool { return out[i].StartLine < out[j].StartLine })
	fs.Folds = out
	return true
}

// UnfoldAt removes a collapsed fold starting at or containing line.
func (fs *FoldSet) UnfoldAt(line int) bool {
	for i, f := range fs.Folds {
		if line >= f.StartLine && line <= f.EndLine {
			fs.Folds = append(fs.Folds[:i], fs.Folds[i+1:]...)
			return true
		}
	}
	return false
}

// UnfoldContaining unfolds any region strictly hiding line (StartLine < line <= EndLine).
func (fs *FoldSet) UnfoldContaining(line int) bool {
	for i, f := range fs.Folds {
		if line > f.StartLine && line <= f.EndLine {
			fs.Folds = append(fs.Folds[:i], fs.Folds[i+1:]...)
			return true
		}
	}
	return false
}

// UnfoldAll clears every active fold.
func (fs *FoldSet) UnfoldAll() bool {
	if len(fs.Folds) == 0 {
		return false
	}
	fs.Folds = nil
	return true
}

// Clamp removes or trims folds that are no longer valid for lineCount.
func (fs *FoldSet) Clamp(lineCount int) {
	if len(fs.Folds) == 0 {
		return
	}
	out := fs.Folds[:0]
	for _, f := range fs.Folds {
		if f.StartLine >= lineCount-1 {
			continue
		}
		if f.EndLine >= lineCount {
			f.EndLine = lineCount - 1
		}
		if f.EndLine > f.StartLine {
			out = append(out, f)
		}
	}
	fs.Folds = out
}

// IsHidden reports whether logical line is hidden inside a collapsed fold.
func (fs *FoldSet) IsHidden(line int) bool {
	if fs == nil || len(fs.Folds) == 0 {
		return false
	}
	i := sort.Search(len(fs.Folds), func(i int) bool { return fs.Folds[i].EndLine >= line })
	return i < len(fs.Folds) && line > fs.Folds[i].StartLine && line <= fs.Folds[i].EndLine
}

// FoldedCount returns the number of hidden lines collapsed under line, or 0.
func (fs *FoldSet) FoldedCount(line int) int {
	if fs == nil || len(fs.Folds) == 0 {
		return 0
	}
	i := sort.Search(len(fs.Folds), func(i int) bool { return fs.Folds[i].StartLine >= line })
	if i < len(fs.Folds) && fs.Folds[i].StartLine == line {
		return fs.Folds[i].EndLine - fs.Folds[i].StartLine
	}
	return 0
}

// NextVisibleLine returns the first non-hidden line >= line, clamped to lineCount-1.
func (fs *FoldSet) NextVisibleLine(line, lineCount int) int {
	if line < 0 {
		line = 0
	}
	if line >= lineCount {
		return max(0, lineCount-1)
	}
	if fs == nil || len(fs.Folds) == 0 {
		return line
	}
	for {
		i := sort.Search(len(fs.Folds), func(i int) bool { return fs.Folds[i].EndLine >= line })
		if i < len(fs.Folds) && line > fs.Folds[i].StartLine && line <= fs.Folds[i].EndLine {
			line = fs.Folds[i].EndLine + 1
			if line >= lineCount {
				return max(0, lineCount-1)
			}
			continue
		}
		return line
	}
}

// PrevVisibleLine returns the last non-hidden line <= line.
func (fs *FoldSet) PrevVisibleLine(line int) int {
	if line <= 0 || fs == nil || len(fs.Folds) == 0 {
		return max(0, line)
	}
	i := sort.Search(len(fs.Folds), func(i int) bool { return fs.Folds[i].EndLine >= line })
	if i < len(fs.Folds) && line > fs.Folds[i].StartLine && line <= fs.Folds[i].EndLine {
		return fs.Folds[i].StartLine
	}
	return line
}

// WrapSegment is one visual slice of a logical line in byte offsets relative to
// the start of that logical line.
type WrapSegment struct {
	StartByte int
	EndByte   int
	Width     int
}

// WrapLine splits a single logical line into visual segments of at most width
// terminal cells without splitting grapheme clusters. Prefers whitespace breaks
// in the trailing half of a row when available.
func WrapLine(line string, width, tabSize int) []WrapSegment {
	if width <= 0 || line == "" {
		return []WrapSegment{{StartByte: 0, EndByte: len(line)}}
	}
	if tabSize <= 0 {
		tabSize = 4
	}
	var segs []WrapSegment
	segStart := 0
	col := 0
	lastSpaceByte := -1
	lastSpaceWidth := 0

	g := uniseg.NewGraphemes(line)
	for g.Next() {
		lo, hi := g.Positions()
		str := g.Str()
		gw := max(1, g.Width())
		if str == "\t" {
			gw = tabSize - col%tabSize
		}
		if col > 0 && col+gw > width {
			breakAt := lo
			breakW := col
			// Prefer wrapping after whitespace in the second half of the row.
			if lastSpaceByte > segStart && lastSpaceWidth*2 >= width {
				breakAt = lastSpaceByte
				breakW = lastSpaceWidth
			}
			segs = append(segs, WrapSegment{StartByte: segStart, EndByte: breakAt, Width: breakW})
			segStart = breakAt
			lastSpaceByte = -1
			lastSpaceWidth = 0
			// Recompute column for bytes already consumed in [segStart, lo).
			col = 0
			if segStart < lo {
				col = segmentWidth(line[segStart:lo], tabSize)
			}
			if str == "\t" {
				gw = tabSize - col%tabSize
			}
		}
		col += gw
		if str == " " || str == "\t" {
			lastSpaceByte = hi
			lastSpaceWidth = col
		}
	}
	segs = append(segs, WrapSegment{StartByte: segStart, EndByte: len(line), Width: col})
	return segs
}

func segmentWidth(s string, tabSize int) int {
	col := 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		if g.Str() == "\t" {
			col += tabSize - col%tabSize
		} else {
			col += max(1, g.Width())
		}
	}
	return col
}

// DisplayRow maps one screen row in the editor viewport back to its logical
// buffer line and byte sub-slice.
type DisplayRow struct {
	LogicalRow   int
	StartByte    int
	EndByte      int
	Continuation bool
	FoldedLines  int
}

// BuildVisibleRows constructs up to height visible DisplayRows starting at
// logical line topLogical. Only visible lines are wrapped, keeping cost O(height).
func BuildVisibleRows(b *text.Buffer, topLogical, height, wrapWidth, tabSize int, wrap bool, folds *FoldSet) []DisplayRow {
	if b == nil || height <= 0 {
		return nil
	}
	lineCount := b.LineCount()
	row := folds.NextVisibleLine(topLogical, lineCount)
	out := make([]DisplayRow, 0, height)
	for len(out) < height && row < lineCount {
		line := b.Line(row)
		folded := folds.FoldedCount(row)
		if !wrap || wrapWidth <= 0 {
			out = append(out, DisplayRow{
				LogicalRow:  row,
				StartByte:   0,
				EndByte:     len(line),
				FoldedLines: folded,
			})
		} else {
			segs := WrapLine(line, wrapWidth, tabSize)
			for i, seg := range segs {
				if len(out) >= height {
					break
				}
				dr := DisplayRow{
					LogicalRow:   row,
					StartByte:    seg.StartByte,
					EndByte:      seg.EndByte,
					Continuation: i > 0,
				}
				if i == len(segs)-1 {
					dr.FoldedLines = folded
				}
				out = append(out, dr)
			}
		}
		if folded > 0 {
			row += folded + 1
		} else {
			row++
		}
		if row < lineCount {
			row = folds.NextVisibleLine(row, lineCount)
		}
	}
	return out
}

// DisplayOffsetAtCol maps a visual column inside DisplayRow dr to a byte offset
// relative to the start of dr.LogicalRow.
func DisplayOffsetAtCol(line string, dr DisplayRow, targetCol, tabSize int) int {
	if targetCol <= 0 {
		return dr.StartByte
	}
	sub := line[dr.StartByte:dr.EndByte]
	rel := text.Offset(sub, targetCol, tabSize)
	return dr.StartByte + rel
}

// IndentFoldRange computes a fallback indentation-based fold starting at or
// enclosing row when AST folds are unavailable.
func IndentFoldRange(b *text.Buffer, row int) (FoldRegion, bool) {
	n := b.LineCount()
	if row < 0 || row >= n {
		return FoldRegion{}, false
	}
	indentOf := func(r int) (int, bool) {
		line := b.Line(r)
		if strings.TrimSpace(line) == "" {
			return 0, true
		}
		ind := 0
		for _, ch := range line {
			if ch == ' ' {
				ind++
			} else if ch == '\t' {
				ind += 4
			} else {
				break
			}
		}
		return ind, false
	}
	baseInd, blank := indentOf(row)
	if blank {
		return FoldRegion{}, false
	}
	end := row
	for r := row + 1; r < n; r++ {
		ind, isBlank := indentOf(r)
		if isBlank {
			continue
		}
		if ind > baseInd {
			end = r
			continue
		}
		// Include closing brace/bracket line at the same indentation (e.g. `}` in Go/JS/C).
		trimmed := strings.TrimSpace(b.Line(r))
		if ind == baseInd && end > row && (trimmed == "}" || trimmed == "]" || trimmed == ")" || strings.HasPrefix(trimmed, "},") || strings.HasPrefix(trimmed, "};")) {
			end = r
		}
		break
	}
	if end > row {
		return FoldRegion{StartLine: row, EndLine: end}, true
	}
	return FoldRegion{}, false
}
