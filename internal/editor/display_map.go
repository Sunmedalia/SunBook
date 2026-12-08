package editor

import (
	"fmt"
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
// When bound to a Buffer via Bind, fold boundaries are anchored in Buffer.Marks()
// so inserting, deleting, pasting, formatting, or undoing lines above a fold
// automatically remaps fold line numbers.
type FoldSet struct {
	Folds       []FoldRegion
	buf         *text.Buffer
	viewID      uint64
	syncVersion int
}

func (fs *FoldSet) ns() string {
	return fmt.Sprintf("fold:%d", fs.viewID)
}

// Bind associates fs with b and viewID so active folds track edits through b.Marks().
func (fs *FoldSet) Bind(b *text.Buffer, viewID uint64) {
	if fs == nil {
		return
	}
	if fs.buf != nil && fs.buf != b && fs.viewID != 0 {
		fs.buf.Marks().ClearNamespace(fs.ns())
	}
	fs.buf = b
	fs.viewID = viewID
	if b == nil || viewID == 0 {
		return
	}
	fs.Clamp(b.LineCount())
	fs.syncVersion = b.Version
	fs.syncMarks()
}

// Release removes fs's fold marks from its bound Buffer.
func (fs *FoldSet) Release() {
	if fs == nil {
		return
	}
	if fs.buf != nil && fs.viewID != 0 {
		fs.buf.Marks().ClearNamespace(fs.ns())
	}
	fs.buf = nil
	fs.syncVersion = 0
}

// Sync refreshes fs.Folds from Buffer.Marks() when b has changed since the last sync.
func (fs *FoldSet) Sync(b *text.Buffer) {
	if fs == nil || b == nil {
		return
	}
	if fs.viewID == 0 {
		fs.Clamp(b.LineCount())
		return
	}
	if fs.buf != b {
		fs.Bind(b, fs.viewID)
		return
	}
	if fs.syncVersion == b.Version {
		return
	}
	if len(fs.Folds) == 0 && !b.Marks().HasMarks() {
		fs.syncVersion = b.Version
		return
	}
	marks := b.Marks().All(fs.ns())
	if len(marks) == 0 {
		fs.Folds = nil
		fs.syncVersion = b.Version
		return
	}
	out := fs.Folds[:0]
	for _, m := range marks {
		sRow, _ := b.Position(m.Start)
		eRow, _ := b.Position(m.End)
		if eRow > sRow {
			out = append(out, FoldRegion{StartLine: sRow, EndLine: eRow})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartLine != out[j].StartLine {
			return out[i].StartLine < out[j].StartLine
		}
		return out[i].EndLine > out[j].EndLine
	})
	clean := out[:0]
	for _, f := range out {
		if len(clean) > 0 && f.StartLine <= clean[len(clean)-1].EndLine {
			continue
		}
		clean = append(clean, f)
	}
	fs.Folds = clean
	fs.syncVersion = b.Version
	fs.syncMarks()
}

func (fs *FoldSet) syncMarks() {
	if fs == nil || fs.buf == nil || fs.viewID == 0 {
		return
	}
	if len(fs.Folds) == 0 {
		if fs.buf.Marks().HasMarks() {
			fs.buf.Marks().ClearNamespace(fs.ns())
		}
		return
	}
	marks := make([]text.Mark, 0, len(fs.Folds))
	lineCount := fs.buf.LineCount()
	for _, f := range fs.Folds {
		if f.StartLine < 0 || f.EndLine >= lineCount || f.EndLine <= f.StartLine {
			continue
		}
		// RightGravity=true on Start pushes the fold header down when lines are
		// inserted immediately before it; EndRightGravity=false prevents lines
		// appended right after the closing line from being swallowed into the fold.
		marks = append(marks, text.Mark{
			Start:           fs.buf.LineStart(f.StartLine),
			End:             fs.buf.LineEnd(f.EndLine),
			RightGravity:    true,
			EndRightGravity: false,
			DropCollapsed:   true,
		})
	}
	fs.buf.Marks().ReplaceNamespace(fs.ns(), marks)
	fs.syncVersion = fs.buf.Version
}

// Fold collapses [startLine+1 .. endLine], merging or replacing overlapping folds.
func (fs *FoldSet) Fold(startLine, endLine int) bool {
	if fs.buf != nil {
		fs.Sync(fs.buf)
	}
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
	fs.syncMarks()
	return true
}

// UnfoldAt removes a collapsed fold starting at or containing line.
func (fs *FoldSet) UnfoldAt(line int) bool {
	if fs.buf != nil {
		fs.Sync(fs.buf)
	}
	for i, f := range fs.Folds {
		if line >= f.StartLine && line <= f.EndLine {
			fs.Folds = append(fs.Folds[:i], fs.Folds[i+1:]...)
			fs.syncMarks()
			return true
		}
	}
	return false
}

// UnfoldContaining unfolds any region strictly hiding line (StartLine < line <= EndLine).
func (fs *FoldSet) UnfoldContaining(line int) bool {
	if fs.buf != nil {
		fs.Sync(fs.buf)
	}
	for i, f := range fs.Folds {
		if line > f.StartLine && line <= f.EndLine {
			fs.Folds = append(fs.Folds[:i], fs.Folds[i+1:]...)
			fs.syncMarks()
			return true
		}
	}
	return false
}

// UnfoldAll clears every active fold.
func (fs *FoldSet) UnfoldAll() bool {
	if fs.buf != nil {
		fs.Sync(fs.buf)
	}
	if len(fs.Folds) == 0 {
		return false
	}
	fs.Folds = nil
	fs.syncMarks()
	return true
}

// Clamp removes or trims folds that are no longer valid for lineCount.
func (fs *FoldSet) Clamp(lineCount int) {
	if len(fs.Folds) == 0 {
		return
	}
	changed := false
	out := fs.Folds[:0]
	for _, f := range fs.Folds {
		if f.StartLine >= lineCount-1 {
			changed = true
			continue
		}
		if f.EndLine >= lineCount {
			f.EndLine = lineCount - 1
			changed = true
		}
		if f.EndLine > f.StartLine {
			out = append(out, f)
		} else {
			changed = true
		}
	}
	fs.Folds = out
	if changed {
		fs.syncMarks()
	}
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

// InlineVirtualKind distinguishes inline virtual text elements rendered inside a buffer line.
type InlineVirtualKind uint8

const (
	InlineVirtualInlayHint InlineVirtualKind = iota
	InlineVirtualGhost
	InlineVirtualReplacePreview
)

// InlineVirtual represents virtual text injected inline at ByteOffset (relative to
// the start of its logical line) without modifying the underlying Buffer.
type InlineVirtual struct {
	ByteOffset   int
	Text         string
	Kind         InlineVirtualKind
	HintKind     int // LSP InlayHintKind (1=Type, 2=Parameter) for InlineVirtualInlayHint
	PaddingLeft  bool
	PaddingRight bool
}

// DisplayWidth returns the visual terminal cell width of iv including optional padding.
func (iv InlineVirtual) DisplayWidth(tabSize int) int {
	if tabSize <= 0 {
		tabSize = 4
	}
	w := text.Width(iv.Text, tabSize)
	if iv.PaddingLeft {
		w++
	}
	if iv.PaddingRight {
		w++
	}
	return w
}

// DisplayWidthAt returns the visual terminal cell width of iv when rendered
// starting at visual column startCol, matching render.go's tab-stop expansion.
func (iv InlineVirtual) DisplayWidthAt(startCol, tabSize int) int {
	if tabSize <= 0 {
		tabSize = 4
	}
	if strings.IndexByte(iv.Text, '\t') < 0 {
		return iv.DisplayWidth(tabSize)
	}
	base := max(0, startCol)
	col := base
	if iv.PaddingLeft {
		col++
	}
	g := uniseg.NewGraphemes(iv.Text)
	for g.Next() {
		if g.Str() == "\t" {
			col += tabSize - col%tabSize
		} else {
			col += max(1, g.Width())
		}
	}
	if iv.PaddingRight {
		col++
	}
	return col - base
}

// DisplayRowKind distinguishes buffer-backed screen rows from virtual block rows.
type DisplayRowKind uint8

const (
	DisplayRowBuffer DisplayRowKind = iota
	DisplayRowVirtualBlock
)

// GhostBlockSpec describes active inline completion ghost text for a single pane.
type GhostBlockSpec struct {
	Row       int
	ByteInRow int
	Lines     []string
}

// InlayProvider returns inline virtual text items (sorted by ByteOffset) for logical row.
type InlayProvider func(row int) []InlineVirtual

// DisplayConfig bundles layout parameters shared across BuildVisibleRowsInto,
// scrolling, cursor reveal, and vertical navigation.
type DisplayConfig struct {
	WrapWidth int
	TabSize   int
	Wrap      bool
	Folds     *FoldSet
	Inlays    InlayProvider
}

// InlaysAt returns inline virtual text items for row (or nil if no provider is set).
func (c DisplayConfig) InlaysAt(row int) []InlineVirtual {
	if c.Inlays == nil {
		return nil
	}
	return c.Inlays(row)
}

// ClampedInlaysAt returns inline virtual text items for row with non-EOL inlay
// hints budgeted against c.WrapWidth so source characters remain visible.
func (c DisplayConfig) ClampedInlaysAt(line string, row int) []InlineVirtual {
	return clampInlaysForWidth(line, c.InlaysAt(row), c.WrapWidth, c.tabSize())
}

func (c DisplayConfig) inlaysAt(row int) []InlineVirtual { return c.InlaysAt(row) }

func (c DisplayConfig) tabSize() int {
	if c.TabSize <= 0 {
		return 4
	}
	return c.TabSize
}

// ViewportRequest describes one viewport projection into DisplayRows.
type ViewportRequest struct {
	Buffer     *text.Buffer
	TopLogical int
	TopSubRow  int
	Height     int
	Config     DisplayConfig
	Ghost      *GhostBlockSpec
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
	// Fast path for pure printable ASCII (no tabs, no multi-byte UTF-8, fits in one row).
	if len(line) <= width && isSimpleASCII(line) {
		return []WrapSegment{{StartByte: 0, EndByte: len(line), Width: len(line)}}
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

func isSimpleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

func graphemeWidthAt(line string, off int) int {
	if off < 0 || off >= len(line) {
		return 1
	}
	b := line[off]
	if b < 0x80 {
		if b == '\t' {
			return 1
		}
		// Printable/ASCII byte followed by another ASCII byte (or EOL) is a 1-cell grapheme.
		if off+1 >= len(line) || line[off+1] < 0x80 {
			return 1
		}
	}
	_, _, w, _ := uniseg.FirstGraphemeClusterInString(line[off:], -1)
	return max(1, w)
}

// clampInlaysForWidth ensures every non-EOL InlineVirtualInlayHint cluster
// anchored at a grapheme of line fits within max(0, width - graphemeWidth)
// cells so the source character following an inlay remains visible even in
// narrow viewports. Cost is O(len(inlays)) — never scanning line — and when
// nothing exceeds its budget, inlays is returned as-is with zero allocations.
func clampInlaysForWidth(line string, inlays []InlineVirtual, width, tabSize int) []InlineVirtual {
	if len(inlays) == 0 || width <= 0 || line == "" {
		return inlays
	}
	if tabSize <= 0 {
		tabSize = 4
	}

	var out []InlineVirtual
	copied := false

	for i := 0; i < len(inlays); {
		off := inlays[i].ByteOffset
		groupStart := i
		i++
		for i < len(inlays) && inlays[i].ByteOffset == off {
			i++
		}
		// Skip out-of-range and EOL inlays completely (they follow all source glyphs).
		if off < 0 || off >= len(line) {
			if copied {
				out = append(out, inlays[groupStart:i]...)
			}
			continue
		}

		hintTotal := 0
		for j := groupStart; j < i; j++ {
			if inlays[j].Kind == InlineVirtualInlayHint || inlays[j].Kind == InlineVirtualReplacePreview {
				hintTotal += inlays[j].DisplayWidth(tabSize)
			}
		}
		if hintTotal == 0 {
			if copied {
				out = append(out, inlays[groupStart:i]...)
			}
			continue
		}

		gw := graphemeWidthAt(line, off)
		budget := max(0, width-gw)
		if hintTotal <= budget {
			if copied {
				out = append(out, inlays[groupStart:i]...)
			}
			continue
		}

		if !copied {
			out = make([]InlineVirtual, 0, len(inlays))
			out = append(out, inlays[:groupStart]...)
			copied = true
		}
		rem := budget
		for j := groupStart; j < i; j++ {
			iv := inlays[j]
			if iv.Kind != InlineVirtualInlayHint && iv.Kind != InlineVirtualReplacePreview {
				out = append(out, iv)
				continue
			}
			if rem <= 0 {
				continue
			}
			fitted, ok := fitInlineVirtual(iv, rem, tabSize)
			if !ok {
				continue
			}
			out = append(out, fitted)
			rem -= fitted.DisplayWidth(tabSize)
		}
	}
	if !copied {
		return inlays
	}
	return out
}

func fitInlineVirtual(iv InlineVirtual, maxWidth, tabSize int) (InlineVirtual, bool) {
	if maxWidth <= 0 {
		return InlineVirtual{}, false
	}
	if iv.DisplayWidth(tabSize) <= maxWidth {
		return iv, true
	}
	out := iv
	if text.Width(out.Text, tabSize) <= maxWidth {
		if out.PaddingRight && out.DisplayWidth(tabSize) > maxWidth {
			out.PaddingRight = false
		}
		if out.PaddingLeft && out.DisplayWidth(tabSize) > maxWidth {
			out.PaddingLeft = false
		}
		return out, true
	}
	out.PaddingLeft = false
	out.PaddingRight = false
	out.Text = truncateInlayText(out.Text, maxWidth, tabSize)
	if out.Text == "" {
		return InlineVirtual{}, false
	}
	return out, true
}

func truncateInlayText(s string, maxWidth, tabSize int) string {
	if maxWidth <= 0 {
		return ""
	}
	if maxWidth == 1 {
		return "…"
	}
	var sb strings.Builder
	w := 0
	limit := maxWidth - 1
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		str := g.Str()
		gw := max(1, g.Width())
		if str == "\t" {
			gw = tabSize - w%tabSize
		}
		if w+gw > limit {
			break
		}
		sb.WriteString(str)
		w += gw
	}
	sb.WriteString("…")
	return sb.String()
}

// WrapLineWithInlays wraps line while accounting for the visual widths of inline
// virtual text elements (such as LSP inlay hints) anchored within line.
func WrapLineWithInlays(line string, inlays []InlineVirtual, width, tabSize int) []WrapSegment {
	if len(inlays) == 0 {
		return WrapLine(line, width, tabSize)
	}
	if width <= 0 {
		return []WrapSegment{{StartByte: 0, EndByte: len(line)}}
	}
	if tabSize <= 0 {
		tabSize = 4
	}
	if line == "" {
		w := 0
		for _, iv := range inlays {
			w += iv.DisplayWidthAt(w, tabSize)
		}
		return []WrapSegment{{StartByte: 0, EndByte: 0, Width: w}}
	}
	inlays = clampInlaysForWidth(line, inlays, width, tabSize)
	if len(inlays) == 0 {
		return WrapLine(line, width, tabSize)
	}

	var segs []WrapSegment
	segStart := 0
	col := 0
	lastSpaceByte := -1
	lastSpaceWidth := 0
	inlayIdx := 0

	g := uniseg.NewGraphemes(line)
	for g.Next() {
		lo, hi := g.Positions()
		// Any stray inlays strictly before lo belong to the preceding bytes of the current segment.
		for inlayIdx < len(inlays) && inlays[inlayIdx].ByteOffset < lo {
			col += inlays[inlayIdx].DisplayWidthAt(col, tabSize)
			inlayIdx++
		}
		// Inlays anchored at lo are owned by the segment containing lo (see sliceInlaysForSegment),
		// so measure them together with the grapheme at lo as one indivisible cluster.
		groupStart := inlayIdx
		for inlayIdx < len(inlays) && inlays[inlayIdx].ByteOffset == lo {
			inlayIdx++
		}
		groupEnd := inlayIdx
		inlaysWidthAt := func(startCol int) int {
			w := 0
			for j := groupStart; j < groupEnd; j++ {
				w += inlays[j].DisplayWidthAt(startCol+w, tabSize)
			}
			return w
		}
		inlaysW := inlaysWidthAt(col)
		str := g.Str()
		gw := max(1, g.Width())
		if str == "\t" {
			gw = tabSize - (col+inlaysW)%tabSize
		}
		if col > 0 && lo > segStart && col+inlaysW+gw > width {
			breakAt := lo
			breakW := col
			if lastSpaceByte > segStart && lastSpaceWidth*2 >= width {
				carriedCol := segmentWidthWithInlays(line, lastSpaceByte, lo, inlays, tabSize)
				carriedInlaysW := inlaysWidthAt(carriedCol)
				carriedGW := gw
				if str == "\t" {
					carriedGW = tabSize - (carriedCol+carriedInlaysW)%tabSize
				}
				if carriedCol+carriedInlaysW+carriedGW <= width {
					breakAt = lastSpaceByte
					breakW = lastSpaceWidth
				}
			}
			segs = append(segs, WrapSegment{StartByte: segStart, EndByte: breakAt, Width: breakW})
			segStart = breakAt
			lastSpaceByte = -1
			lastSpaceWidth = 0
			if segStart < lo {
				col = segmentWidthWithInlays(line, segStart, lo, inlays, tabSize)
			} else {
				col = 0
			}
			inlaysW = inlaysWidthAt(col)
			if str == "\t" {
				gw = tabSize - (col+inlaysW)%tabSize
			}
		}
		col += inlaysW + gw
		if str == " " || str == "\t" {
			lastSpaceByte = hi
			lastSpaceWidth = col
		}
	}
	for inlayIdx < len(inlays) {
		col += inlays[inlayIdx].DisplayWidthAt(col, tabSize)
		inlayIdx++
	}
	segs = append(segs, WrapSegment{StartByte: segStart, EndByte: len(line), Width: col})
	return segs
}

func segmentWidthWithInlays(line string, startByte, endByte int, inlays []InlineVirtual, tabSize int) int {
	col := 0
	idx := 0
	for idx < len(inlays) && inlays[idx].ByteOffset < startByte {
		idx++
	}
	g := uniseg.NewGraphemes(line[startByte:endByte])
	for g.Next() {
		lo, _ := g.Positions()
		abs := startByte + lo
		for idx < len(inlays) && inlays[idx].ByteOffset <= abs {
			col += inlays[idx].DisplayWidthAt(col, tabSize)
			idx++
		}
		if g.Str() == "\t" {
			col += tabSize - col%tabSize
		} else {
			col += max(1, g.Width())
		}
	}
	for idx < len(inlays) && inlays[idx].ByteOffset < endByte {
		col += inlays[idx].DisplayWidthAt(col, tabSize)
		idx++
	}
	return col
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
// buffer line, byte sub-slice, inline virtual items, or virtual block line.
type DisplayRow struct {
	Kind         DisplayRowKind
	LogicalRow   int
	SubRow       int
	StartByte    int
	EndByte      int
	Continuation bool
	FoldedLines  int
	Inlays       []InlineVirtual

	// GhostSplit marks that this buffer row ends early at EndByte because
	// multi-line ghost text splits the logical line into subsequent virtual rows.
	GhostSplit bool

	// Populated when Kind == DisplayRowVirtualBlock.
	BlockText       string
	BlockTail       string
	BlockAnchorOff  int
	BlockTailOffset int
	BlockTruncated  int
}

// HasInlineGhost reports whether dr contains an inline ghost virtual text run.
func (dr DisplayRow) HasInlineGhost() bool {
	for _, iv := range dr.Inlays {
		if iv.Kind == InlineVirtualGhost {
			return true
		}
	}
	return false
}

// BuildVisibleRows constructs up to height visible DisplayRows starting at
// logical line topLogical. Only visible lines are wrapped, keeping cost O(height).
func BuildVisibleRows(b *text.Buffer, topLogical, height, wrapWidth, tabSize int, wrap bool, folds *FoldSet) []DisplayRow {
	return BuildVisibleRowsInto(nil, ViewportRequest{
		Buffer:     b,
		TopLogical: topLogical,
		TopSubRow:  0,
		Height:     height,
		Config: DisplayConfig{
			WrapWidth: wrapWidth,
			TabSize:   tabSize,
			Wrap:      wrap,
			Folds:     folds,
		},
	})
}

// BuildVisibleRowsInto populates dst (reusing capacity) with up to req.Height
// visible DisplayRows starting from (req.TopLogical, req.TopSubRow).
func BuildVisibleRowsInto(dst []DisplayRow, req ViewportRequest) []DisplayRow {
	b := req.Buffer
	if b == nil || req.Height <= 0 {
		return dst[:0]
	}
	if req.Config.Folds != nil {
		req.Config.Folds.Sync(b)
	}
	lineCount := b.LineCount()
	if lineCount <= 0 {
		return dst[:0]
	}
	out := dst[:0]
	if cap(out) < req.Height {
		out = make([]DisplayRow, 0, req.Height)
	}
	tabSize := req.Config.tabSize()
	wrap := req.Config.Wrap && req.Config.WrapWidth > 0
	row := req.Config.Folds.NextVisibleLine(req.TopLogical, lineCount)
	skipSub := max(0, req.TopSubRow)
	if !wrap {
		skipSub = 0
	}

	for len(out) < req.Height && row < lineCount {
		line := b.Line(row)
		folded := req.Config.Folds.FoldedCount(row)
		inlays := req.Config.ClampedInlaysAt(line, row)

		ghostOnRow := req.Ghost != nil && req.Ghost.Row == row && len(req.Ghost.Lines) > 0 && folded == 0
		ghostByte := 0
		if ghostOnRow {
			ghostByte = max(0, min(req.Ghost.ByteInRow, len(line)))
		}

		if !wrap {
			dr := DisplayRow{
				Kind:        DisplayRowBuffer,
				LogicalRow:  row,
				SubRow:      0,
				StartByte:   0,
				EndByte:     len(line),
				FoldedLines: folded,
				Inlays:      inlays,
			}
			if ghostOnRow {
				out = appendGhostExpandedRow(out, req.Height, b, row, line, dr, req.Ghost, ghostByte)
			} else {
				out = append(out, dr)
			}
		} else {
			segs := WrapLineWithInlays(line, inlays, req.Config.WrapWidth, tabSize)
			startSeg := skipSub
			if startSeg >= len(segs) {
				startSeg = len(segs) - 1
			}
			skipSub = 0
			for i := startSeg; i < len(segs) && len(out) < req.Height; i++ {
				seg := segs[i]
				isLastSeg := i == len(segs)-1
				segInlays := sliceInlaysForSegment(inlays, seg.StartByte, seg.EndByte, isLastSeg)
				dr := DisplayRow{
					Kind:         DisplayRowBuffer,
					LogicalRow:   row,
					SubRow:       i,
					StartByte:    seg.StartByte,
					EndByte:      seg.EndByte,
					Continuation: i > 0,
					Inlays:       segInlays,
				}
				if isLastSeg {
					dr.FoldedLines = folded
				}
				inGhostSeg := ghostOnRow && ghostByte >= seg.StartByte && (ghostByte < seg.EndByte || (isLastSeg && ghostByte <= seg.EndByte))
				if inGhostSeg {
					out = appendGhostExpandedRow(out, req.Height, b, row, line, dr, req.Ghost, ghostByte)
					if len(req.Ghost.Lines) > 1 {
						// Remaining wrapped segments of this logical line were folded
						// into the ghost tail (or clipped), matching single-block preview.
						break
					}
				} else {
					out = append(out, dr)
				}
			}
		}

		if folded > 0 {
			row += folded + 1
		} else {
			row++
		}
		if row < lineCount {
			row = req.Config.Folds.NextVisibleLine(row, lineCount)
		}
	}
	return out
}

func sliceInlaysForSegment(inlays []InlineVirtual, startByte, endByte int, isLastSeg bool) []InlineVirtual {
	if len(inlays) == 0 {
		return nil
	}
	lo := sort.Search(len(inlays), func(i int) bool { return inlays[i].ByteOffset >= startByte })
	hi := lo
	for hi < len(inlays) {
		off := inlays[hi].ByteOffset
		if off < endByte || (isLastSeg && off == endByte) {
			hi++
		} else {
			break
		}
	}
	if lo >= hi {
		return nil
	}
	return inlays[lo:hi]
}

func mergeInlineGhost(inlays []InlineVirtual, byteOff int, ghostText string) []InlineVirtual {
	ghost := InlineVirtual{
		ByteOffset: byteOff,
		Text:       ghostText,
		Kind:       InlineVirtualGhost,
	}
	if len(inlays) == 0 {
		return []InlineVirtual{ghost}
	}
	out := make([]InlineVirtual, 0, len(inlays)+1)
	inserted := false
	for _, iv := range inlays {
		// Place ghost text after inlays strictly before byteOff, and before inlays at >= byteOff
		// (except parameter inlays before the cursor keep natural ordering).
		if !inserted && iv.ByteOffset > byteOff {
			out = append(out, ghost)
			inserted = true
		}
		out = append(out, iv)
	}
	if !inserted {
		out = append(out, ghost)
	}
	return out
}

func appendGhostExpandedRow(out []DisplayRow, limit int, b *text.Buffer, row int, line string, dr DisplayRow, ghost *GhostBlockSpec, ghostByte int) []DisplayRow {
	if len(ghost.Lines) == 1 {
		dr.Inlays = mergeInlineGhost(dr.Inlays, ghostByte, ghost.Lines[0])
		return append(out, dr)
	}
	// Multi-line ghost text splits the current segment at ghostByte and inserts
	// virtual block rows for ghost.Lines[1:], placing the remaining tail on the last virtual row.
	lineStart := b.LineStart(row)
	tail := ""
	if ghostByte < dr.EndByte {
		tail = line[ghostByte:dr.EndByte]
	}
	preInlays := sliceInlaysForSegment(dr.Inlays, dr.StartByte, ghostByte, true)
	dr.EndByte = ghostByte
	dr.GhostSplit = true
	dr.Inlays = mergeInlineGhost(preInlays, ghostByte, ghost.Lines[0])
	out = append(out, dr)

	anchorOff := lineStart + ghostByte
	for i := 1; i < len(ghost.Lines) && len(out) < limit; i++ {
		vr := DisplayRow{
			Kind:           DisplayRowVirtualBlock,
			LogicalRow:     row,
			SubRow:         dr.SubRow,
			StartByte:      ghostByte,
			EndByte:        ghostByte,
			Continuation:   true,
			BlockText:      ghost.Lines[i],
			BlockAnchorOff: anchorOff,
		}
		if i == len(ghost.Lines)-1 {
			vr.BlockTail = tail
			vr.BlockTailOffset = anchorOff
		} else if len(out) == limit-1 {
			vr.BlockTruncated = len(ghost.Lines) - 1 - i
		}
		out = append(out, vr)
	}
	return out
}

// VisualColForOffset returns the visual column (relative to the left of dr)
// for buffer byte byteInLine inside DisplayRow dr, accounting for tabs and
// inline virtual text widths.
func VisualColForOffset(line string, dr DisplayRow, byteInLine, tabSize int) int {
	if tabSize <= 0 {
		tabSize = 4
	}
	if dr.Kind == DisplayRowVirtualBlock {
		return 0
	}
	target := max(dr.StartByte, min(byteInLine, dr.EndByte))
	if len(dr.Inlays) == 0 {
		return text.Column(line[dr.StartByte:dr.EndByte], target-dr.StartByte, tabSize)
	}
	col := 0
	inlayIdx := 0
	g := uniseg.NewGraphemes(line[dr.StartByte:target])
	for g.Next() {
		lo, _ := g.Positions()
		abs := dr.StartByte + lo
		// All inlays strictly at or before this consumed character precede the cursor.
		for inlayIdx < len(dr.Inlays) && dr.Inlays[inlayIdx].ByteOffset <= abs {
			col += dr.Inlays[inlayIdx].DisplayWidthAt(col, tabSize)
			inlayIdx++
		}
		if g.Str() == "\t" {
			col += tabSize - col%tabSize
		} else {
			col += max(1, g.Width())
		}
	}
	// At the exact target byte: non-EOL inlay hints appear before the character at target
	// (e.g., parameter label before argument), while EOL hints and ghost text appear after the cursor.
	for inlayIdx < len(dr.Inlays) && dr.Inlays[inlayIdx].ByteOffset <= target {
		iv := dr.Inlays[inlayIdx]
		if iv.ByteOffset < target || (iv.Kind == InlineVirtualInlayHint && target < len(line)) {
			col += iv.DisplayWidthAt(col, tabSize)
			inlayIdx++
		} else {
			break
		}
	}
	return col
}

// DisplayOffsetAtCol maps a visual column inside DisplayRow dr to a byte offset
// relative to the start of dr.LogicalRow (or, for DisplayRowVirtualBlock, to an
// offset relative to the logical line start matching BlockAnchorOff/BlockTail).
func DisplayOffsetAtCol(line string, dr DisplayRow, targetCol, tabSize int) int {
	if tabSize <= 0 {
		tabSize = 4
	}
	if dr.Kind == DisplayRowVirtualBlock {
		if dr.BlockTail == "" || targetCol <= 0 {
			return dr.StartByte
		}
		col := text.Width(dr.BlockText, tabSize)
		if targetCol < col {
			return dr.StartByte
		}
		g := uniseg.NewGraphemes(dr.BlockTail)
		for g.Next() {
			lo, _ := g.Positions()
			gw := max(1, g.Width())
			if g.Str() == "\t" {
				gw = tabSize - col%tabSize
			}
			if targetCol < col+gw {
				return dr.StartByte + lo
			}
			col += gw
		}
		return dr.StartByte + len(dr.BlockTail)
	}
	if targetCol <= 0 {
		return dr.StartByte
	}
	if len(dr.Inlays) == 0 {
		sub := line[dr.StartByte:dr.EndByte]
		return dr.StartByte + text.Offset(sub, targetCol, tabSize)
	}
	col := 0
	inlayIdx := 0
	g := uniseg.NewGraphemes(line[dr.StartByte:dr.EndByte])
	for g.Next() {
		lo, hi := g.Positions()
		absLo := dr.StartByte + lo
		for inlayIdx < len(dr.Inlays) && dr.Inlays[inlayIdx].ByteOffset <= absLo {
			iw := dr.Inlays[inlayIdx].DisplayWidthAt(col, tabSize)
			if targetCol < col+iw {
				return absLo
			}
			col += iw
			inlayIdx++
		}
		gw := max(1, g.Width())
		if g.Str() == "\t" {
			gw = tabSize - col%tabSize
		}
		if targetCol < col+gw {
			return absLo
		}
		col += gw
		_ = hi
	}
	return dr.EndByte
}

func displayRowSegmentsForLine(b *text.Buffer, row int, cfg DisplayConfig) []WrapSegment {
	line := b.Line(row)
	if !cfg.Wrap || cfg.WrapWidth <= 0 {
		return []WrapSegment{{StartByte: 0, EndByte: len(line)}}
	}
	return WrapLineWithInlays(line, cfg.inlaysAt(row), cfg.WrapWidth, cfg.tabSize())
}

func displaySubRowForByte(segs []WrapSegment, byteInLine int) int {
	if len(segs) <= 1 {
		return 0
	}
	for i, seg := range segs {
		isLast := i == len(segs)-1
		if byteInLine >= seg.StartByte && (byteInLine < seg.EndByte || (isLast && byteInLine <= seg.EndByte)) {
			return i
		}
	}
	return len(segs) - 1
}

// ScrollByDisplayRows advances (top, topSub) by delta visible display rows,
// stepping through soft-wrapped sub-rows and skipping collapsed fold interiors.
func ScrollByDisplayRows(b *text.Buffer, top, topSub, delta int, cfg DisplayConfig) (int, int) {
	if b == nil || b.LineCount() == 0 {
		return 0, 0
	}
	if cfg.Folds != nil {
		cfg.Folds.Sync(b)
	}
	lineCount := b.LineCount()
	top = cfg.Folds.NextVisibleLine(max(0, min(top, lineCount-1)), lineCount)
	if !cfg.Wrap || cfg.WrapWidth <= 0 {
		topSub = 0
	} else {
		segs := displayRowSegmentsForLine(b, top, cfg)
		topSub = max(0, min(topSub, len(segs)-1))
	}
	if delta == 0 {
		return top, topSub
	}
	if delta > 0 {
		curSegs := 1
		if cfg.Wrap && cfg.WrapWidth > 0 {
			curSegs = len(displayRowSegmentsForLine(b, top, cfg))
		}
		for range delta {
			if topSub+1 < curSegs {
				topSub++
				continue
			}
			folded := cfg.Folds.FoldedCount(top)
			next := top + 1 + folded
			if next >= lineCount {
				break
			}
			next = cfg.Folds.NextVisibleLine(next, lineCount)
			if next <= top || next >= lineCount {
				break
			}
			top = next
			topSub = 0
			if cfg.Wrap && cfg.WrapWidth > 0 {
				curSegs = len(displayRowSegmentsForLine(b, top, cfg))
			} else {
				curSegs = 1
			}
		}
		return top, topSub
	}
	for range -delta {
		if topSub > 0 {
			topSub--
			continue
		}
		if top <= 0 {
			break
		}
		prev := cfg.Folds.PrevVisibleLine(top - 1)
		if prev == top {
			break
		}
		top = prev
		if cfg.Wrap && cfg.WrapWidth > 0 {
			topSub = max(0, len(displayRowSegmentsForLine(b, top, cfg))-1)
		} else {
			topSub = 0
		}
	}
	return top, topSub
}

// RevealDisplayCursor ensures head is visible within a viewport of height
// display rows, unfolding any fold containing head and adjusting (top, topSub)
// cleanly across wrapped lines and folded blocks.
func RevealDisplayCursor(b *text.Buffer, head, top, topSub, height int, cfg DisplayConfig) (int, int) {
	if b == nil || b.LineCount() == 0 {
		return 0, 0
	}
	if height <= 0 {
		height = 1
	}
	if cfg.Folds != nil {
		cfg.Folds.Sync(b)
	}
	r, colByte := b.Position(head)
	if cfg.Folds != nil {
		cfg.Folds.UnfoldContaining(r)
	}
	lineCount := b.LineCount()
	curSub := 0
	if cfg.Wrap && cfg.WrapWidth > 0 {
		curSub = displaySubRowForByte(displayRowSegmentsForLine(b, r, cfg), colByte)
	} else {
		topSub = 0
	}

	top = cfg.Folds.NextVisibleLine(max(0, min(top, lineCount-1)), lineCount)
	if cfg.Wrap && cfg.WrapWidth > 0 {
		segs := displayRowSegmentsForLine(b, top, cfg)
		topSub = max(0, min(topSub, len(segs)-1))
	}

	// Cursor is above the viewport top.
	if r < top || (r == top && curSub < topSub) {
		return r, curSub
	}

	// Count display rows from (top, topSub) to (r, curSub); stop once >= height.
	dist := 0
	row := top
	sub := topSub
	for dist < height && row < lineCount {
		if row == r {
			dist += curSub - sub
			if dist < height {
				return top, topSub
			}
			break
		}
		segs := 1
		if cfg.Wrap && cfg.WrapWidth > 0 {
			segs = len(displayRowSegmentsForLine(b, row, cfg))
		}
		dist += segs - sub
		sub = 0
		folded := cfg.Folds.FoldedCount(row)
		row = row + 1 + folded
		if row < lineCount {
			row = cfg.Folds.NextVisibleLine(row, lineCount)
		}
	}

	// Cursor is below the viewport: place (r, curSub) on the bottom display row.
	return ScrollByDisplayRows(b, r, curSub, -(height - 1), cfg)
}

// MoveDisplayVertical moves byte offset pos vertically by dy visual display rows
// (respecting soft-wrap segments, folds, and inline virtual text), preserving goalCol.
func MoveDisplayVertical(b *text.Buffer, pos, dy, goalCol int, cfg DisplayConfig) (int, int) {
	if b == nil || b.LineCount() == 0 || dy == 0 {
		return pos, goalCol
	}
	if cfg.Folds != nil {
		cfg.Folds.Sync(b)
	}
	r, colByte := b.Position(pos)
	segs := displayRowSegmentsForLine(b, r, cfg)
	sub := displaySubRowForByte(segs, colByte)
	line := b.Line(r)
	if goalCol < 0 {
		dr := DisplayRow{
			Kind:       DisplayRowBuffer,
			LogicalRow: r,
			SubRow:     sub,
			StartByte:  segs[sub].StartByte,
			EndByte:    segs[sub].EndByte,
			Inlays:     sliceInlaysForSegment(cfg.ClampedInlaysAt(line, r), segs[sub].StartByte, segs[sub].EndByte, sub == len(segs)-1),
		}
		goalCol = VisualColForOffset(line, dr, colByte, cfg.tabSize())
	}
	targetRow, targetSub := ScrollByDisplayRows(b, r, sub, dy, cfg)
	targetSegs := displayRowSegmentsForLine(b, targetRow, cfg)
	if targetSub >= len(targetSegs) {
		targetSub = len(targetSegs) - 1
	}
	targetLine := b.Line(targetRow)
	seg := targetSegs[targetSub]
	dr := DisplayRow{
		Kind:       DisplayRowBuffer,
		LogicalRow: targetRow,
		SubRow:     targetSub,
		StartByte:  seg.StartByte,
		EndByte:    seg.EndByte,
		Inlays:     sliceInlaysForSegment(cfg.ClampedInlaysAt(targetLine, targetRow), seg.StartByte, seg.EndByte, targetSub == len(targetSegs)-1),
	}
	relByte := DisplayOffsetAtCol(targetLine, dr, goalCol, cfg.tabSize())
	// If clicking/landing at the end of a non-final wrapped segment, keep the
	// caret inside this visual segment (avoid jumping onto the first char of the next sub-row).
	if targetSub < len(targetSegs)-1 && relByte >= seg.EndByte && seg.EndByte > seg.StartByte {
		relByte = text.Prev(targetLine, seg.EndByte)
		if relByte < seg.StartByte {
			relByte = seg.StartByte
		}
	}
	return b.LineStart(targetRow) + relByte, goalCol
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
