// Package text implements the UTF-8 piece table and transactional edit history.
// All positions are byte offsets at grapheme boundaries, except LSP positions.
package text

import (
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// DefaultUndoMergeWindow bounds how far apart two contiguous typing or deletion
// edits may be and still coalesce into a single undo step.
const DefaultUndoMergeWindow = 500 * time.Millisecond

// EditCoalesce classifies an edit for undo-transaction coalescing.
type EditCoalesce uint8

const (
	CoalesceNone EditCoalesce = iota
	CoalesceInsert
	CoalesceBackspace
	CoalesceDelete
)

// ApplyOptions configures transaction coalescing for Buffer.ApplyWith.
type ApplyOptions struct {
	Coalesce    EditCoalesce
	Now         time.Time
	MergeWindow time.Duration
}

type Selection struct{ Anchor, Head int }

func (s Selection) Range() (int, int) { return min(s.Anchor, s.Head), max(s.Anchor, s.Head) }
func (s Selection) Empty() bool       { return s.Anchor == s.Head }

type Edit struct {
	Start, End int
	Text       string
}

// A transaction stores its edits in both directions with the text each one
// removed, so undo and redo replay edits instead of keeping piece snapshots.
// Forward uses the coordinates before the transaction, Backward those after.
type transaction struct {
	id                uint64
	Before, After     []Selection
	Forward, Backward []Edit
	coalesce          EditCoalesce
	at                time.Time
}

type Buffer struct {
	length            int
	historyGeneration uint64
	nextTxID          uint64
	lastOpUndoRedo    bool
	maintenanceBytes  int
	original          string
	origLines         []int
	added             []byte
	addedLines        []int
	root              *ptNode
	cache             string
	valid             bool
	history           []transaction
	index             int
	undoGroupBroken   bool
	marks             *MarkSet
	Version           int
	LastEdits         []Edit
	// LastRemoved[i] is the text LastEdits[i] replaced, so listeners such as
	// incremental LSP sync can describe a change without the previous snapshot.
	LastRemoved []string
}

// Marks returns b's buffer-anchored mark set, allocating it lazily on first use.
// Marks are updated automatically on every Apply, ApplyWith, Undo, and Redo.
func (b *Buffer) Marks() *MarkSet {
	if b.marks == nil {
		b.marks = &MarkSet{}
	}
	return b.marks
}

// BreakUndoGroup prevents the next edit from coalescing into the previous undo
// transaction (for example after cursor movement, save, or focus change).
func (b *Buffer) BreakUndoGroup() {
	b.undoGroupBroken = true
}

// HistoryCursorID returns the unique monotonic ID of the transaction currently
// at the top of the undo stack, or 0 when at the initial buffer state.
func (b *Buffer) HistoryCursorID() uint64 {
	if b == nil || b.index <= 0 || b.index > len(b.history) {
		return 0
	}
	return b.history[b.index-1].id
}

// LastOpWasUndoRedo reports whether the most recent buffer mutation was an
// Undo or Redo replay rather than a forward Apply/Amend edit.
func (b *Buffer) LastOpWasUndoRedo() bool {
	return b != nil && b.lastOpUndoRedo
}

func New(s string) *Buffer {
	origLines := scanNewlines(s, 0, nil)
	var root *ptNode
	if len(s) > 0 {
		root = newPTNode(ptPiece{added: false, start: 0, len: len(s), lfStart: 0, lfEnd: len(origLines)})
	}
	return &Buffer{
		original:  s,
		origLines: origLines,
		root:      root,
		cache:     s,
		valid:     true,
		length:    len(s),
		Version:   1,
	}
}

// Snapshot returns a lightweight read-only view of b's current text state.
// It clones the piece tree topology (O(pieces), zero text byte copying) so
// subsequent in-place tree edits on b cannot mutate the snapshot.
func (b *Buffer) Snapshot() *Buffer {
	if b == nil {
		return nil
	}
	var root *ptNode
	if b.root != nil {
		root = buildBalancedTree(collectPieces(b.root, nil))
	}
	return &Buffer{
		length:     b.length,
		original:   b.original,
		origLines:  b.origLines,
		added:      b.added[:len(b.added):len(b.added)],
		addedLines: b.addedLines[:len(b.addedLines):len(b.addedLines)],
		root:       root,
		Version:    b.Version,
	}
}

func (b *Buffer) writeNode(n *ptNode, out *strings.Builder) {
	if n == nil {
		return
	}
	b.writeNode(n.left, out)
	p := n.piece
	if p.added {
		out.Write(b.added[p.start : p.start+p.len])
	} else {
		out.WriteString(b.original[p.start : p.start+p.len])
	}
	b.writeNode(n.right, out)
}

func (b *Buffer) writeNodeBytes(n *ptNode, out []byte) []byte {
	if n == nil {
		return out
	}
	out = b.writeNodeBytes(n.left, out)
	p := n.piece
	if p.added {
		out = append(out, b.added[p.start:p.start+p.len]...)
	} else {
		out = append(out, b.original[p.start:p.start+p.len]...)
	}
	return b.writeNodeBytes(n.right, out)
}

// Bytes returns a freshly allocated byte slice containing the full buffer text
// in a single pass without creating an intermediate string.
func (b *Buffer) Bytes() []byte {
	if b == nil || b.length == 0 {
		return nil
	}
	if b.valid {
		return []byte(b.cache)
	}
	out := make([]byte, 0, b.length)
	return b.writeNodeBytes(b.root, out)
}

func (b *Buffer) String() string {
	if !b.valid {
		if b.root == nil {
			b.cache = ""
		} else if b.root.left == nil && b.root.right == nil && !b.root.piece.added {
			p := b.root.piece
			b.cache = b.original[p.start : p.start+p.len]
		} else {
			var out strings.Builder
			out.Grow(b.length)
			b.writeNode(b.root, &out)
			b.cache = out.String()
		}
		b.valid = true
	}
	return b.cache
}
func (b *Buffer) Len() int       { return b.length }
func (b *Buffer) LineCount() int { return nodeLFs(b.root) + 1 }
func (b *Buffer) LineStart(row int) int {
	if row <= 0 || b.root == nil {
		return 0
	}
	total := b.root.lfSub
	if row > total {
		row = total
	}
	if row == 0 {
		return 0
	}
	target := row - 1
	n := b.root
	docOff := 0
	for n != nil {
		llf := nodeLFs(n.left)
		if target < llf {
			n = n.left
			continue
		}
		target -= llf
		docOff += nodeSize(n.left)
		p := n.piece
		if target < p.lfs() {
			lines := b.origLines
			if p.added {
				lines = b.addedLines
			}
			return docOff + (lines[p.lfStart+target] - p.start) + 1
		}
		target -= p.lfs()
		docOff += p.len
		n = n.right
	}
	return b.length
}
func (b *Buffer) LineEnd(row int) int {
	if row+1 < b.LineCount() {
		return b.LineStart(row+1) - 1
	}
	return b.length
}
func (b *Buffer) Line(row int) string { return b.Slice(b.LineStart(row), b.LineEnd(row)) }

func (b *Buffer) sliceNode(n *ptNode, docOff, lo, hi int, out *[]byte) {
	if n == nil || hi <= docOff || lo >= docOff+n.sizeSub {
		return
	}
	ls := nodeSize(n.left)
	if lo < docOff+ls {
		b.sliceNode(n.left, docOff, lo, hi, out)
	}
	pStart := docOff + ls
	pEnd := pStart + n.piece.len
	if lo < pEnd && hi > pStart {
		from := max(lo, pStart) - pStart
		to := min(hi, pEnd) - pStart
		p := n.piece
		if p.added {
			*out = append(*out, b.added[p.start+from:p.start+to]...)
		} else {
			*out = append(*out, b.original[p.start+from:p.start+to]...)
		}
	}
	if hi > pEnd {
		b.sliceNode(n.right, pEnd, lo, hi, out)
	}
}

// Slice returns the text in [lo, hi) without materializing the whole document.
func (b *Buffer) Slice(lo, hi int) string {
	lo, hi = max(0, min(lo, b.length)), max(0, min(hi, b.length))
	if lo >= hi {
		return ""
	}
	if b.valid {
		return b.cache[lo:hi]
	}
	// Fast zero-copy path when [lo, hi) falls within a single original piece.
	n := b.root
	docOff := 0
	for n != nil {
		ls := nodeSize(n.left)
		if lo < docOff+ls {
			n = n.left
			continue
		}
		docOff += ls
		p := n.piece
		if lo < docOff+p.len {
			if hi <= docOff+p.len && !p.added {
				return b.original[p.start+lo-docOff : p.start+hi-docOff]
			}
			break
		}
		docOff += p.len
		n = n.right
	}
	out := make([]byte, 0, hi-lo)
	b.sliceNode(b.root, 0, lo, hi, &out)
	return string(out)
}

// ByteAt returns the byte at offset p, which must be in [0, Len).
func (b *Buffer) ByteAt(p int) byte {
	if b.valid {
		return b.cache[p]
	}
	n := b.root
	docOff := 0
	for n != nil {
		ls := nodeSize(n.left)
		if p < docOff+ls {
			n = n.left
			continue
		}
		docOff += ls
		pc := n.piece
		if p < docOff+pc.len {
			if pc.added {
				return b.added[pc.start+p-docOff]
			}
			return b.original[pc.start+p-docOff]
		}
		docOff += pc.len
		n = n.right
	}
	return 0
}
func (b *Buffer) boundary(p int) bool { return p == b.length || utf8.RuneStart(b.ByteAt(p)) }

func (b *Buffer) equalNode(n *ptNode, s string, at int) (int, bool) {
	if n == nil {
		return at, true
	}
	var ok bool
	if at, ok = b.equalNode(n.left, s, at); !ok {
		return at, false
	}
	p := n.piece
	want := s[at : at+p.len]
	if p.added && string(b.added[p.start:p.start+p.len]) != want || !p.added && b.original[p.start:p.start+p.len] != want {
		return at, false
	}
	return b.equalNode(n.right, s, at+p.len)
}

// Equal reports whether the document is s, comparing piece by piece.
func (b *Buffer) Equal(s string) bool {
	if len(s) != b.length {
		return false
	}
	if b.valid {
		return b.cache == s
	}
	_, ok := b.equalNode(b.root, s, 0)
	return ok
}

func (b *Buffer) Position(offset int) (row, col int) {
	offset = max(0, min(offset, b.length))
	if b.root == nil {
		return 0, 0
	}
	if offset == b.length {
		row = b.root.lfSub
		return row, offset - b.LineStart(row)
	}
	n := b.root
	docOff, docLFs := 0, 0
	for n != nil {
		ls := nodeSize(n.left)
		if offset < docOff+ls {
			n = n.left
			continue
		}
		docOff += ls
		docLFs += nodeLFs(n.left)
		p := n.piece
		if offset < docOff+p.len {
			lines := b.origLines
			if p.added {
				lines = b.addedLines
			}
			storeOff := p.start + (offset - docOff)
			k := sort.Search(p.lfs(), func(i int) bool { return lines[p.lfStart+i] >= storeOff })
			row = docLFs + k
			if k > 0 {
				lineStart := docOff + (lines[p.lfStart+k-1] - p.start) + 1
				return row, offset - lineStart
			}
			if row == 0 {
				return 0, offset
			}
			return row, offset - b.LineStart(row)
		}
		docOff += p.len
		docLFs += p.lfs()
		n = n.right
	}
	row = b.root.lfSub
	return row, offset - b.LineStart(row)
}

func (b *Buffer) appendAdded(s string) ptPiece {
	start := len(b.added)
	lfStart := len(b.addedLines)
	b.added = append(b.added, s...)
	b.addedLines = scanNewlines(s, start, b.addedLines)
	return ptPiece{added: true, start: start, len: len(s), lfStart: lfStart, lfEnd: len(b.addedLines)}
}

// applyBatch replaces sorted, non-overlapping edits, all given in the current
// document's coordinates. Single/small edits update the AVL piece tree in O(log P)
// with zero-allocation sequential typing coalescing; large multi-cursor batches
// merge in one linear pass and rebuild an optimally balanced tree.
func (b *Buffer) applyBatch(edits []Edit) {
	if len(edits) == 1 {
		e := edits[0]
		b.maintenanceBytes += len(e.Text) + (e.End - e.Start)
		b.length += len(e.Text) - (e.End - e.Start)
		b.valid = false
		if e.Start == e.End && len(e.Text) > 0 {
			p := b.appendAdded(e.Text)
			if tryAppendAt(b.root, e.Start, p.start, p.len, p.lfStart, p.lfEnd) {
				return
			}
			left, right := splitTree(b.root, e.Start, b.origLines, b.addedLines)
			b.root = joinTrees(joinTrees(left, newPTNode(p)), right)
			return
		}
		left, rest := splitTree(b.root, e.Start, b.origLines, b.addedLines)
		_, right := splitTree(rest, e.End-e.Start, b.origLines, b.addedLines)
		if len(e.Text) > 0 {
			left = joinTrees(left, newPTNode(b.appendAdded(e.Text)))
		}
		b.root = joinTrees(left, right)
		return
	}
	if len(edits) <= 16 {
		// Apply from right to left so earlier edit offsets remain valid.
		for i := len(edits) - 1; i >= 0; i-- {
			e := edits[i]
			b.maintenanceBytes += len(e.Text) + (e.End - e.Start)
			b.length += len(e.Text) - (e.End - e.Start)
			left, rest := splitTree(b.root, e.Start, b.origLines, b.addedLines)
			_, right := splitTree(rest, e.End-e.Start, b.origLines, b.addedLines)
			if len(e.Text) > 0 {
				left = joinTrees(left, newPTNode(b.appendAdded(e.Text)))
			}
			b.root = joinTrees(left, right)
		}
		b.valid = false
		return
	}
	// Large multi-cursor batch: merge in one pass and build an optimally balanced tree.
	old := collectPieces(b.root, nil)
	out := make([]ptPiece, 0, len(old)+len(edits))
	push := func(p ptPiece) {
		if p.len == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].canMerge(p) {
			out[n-1].len += p.len
			out[n-1].lfEnd = p.lfEnd
			return
		}
		out = append(out, p)
	}
	pi, pos := 0, 0
	keep := func(from, to int) {
		for from < to {
			for pos+old[pi].len <= from {
				pos += old[pi].len
				pi++
			}
			p := old[pi]
			lo, hi := from-pos, min(to, pos+p.len)-pos
			if lo == 0 && hi == p.len {
				push(p)
			} else {
				sub := p
				if lo > 0 {
					_, sub = splitPiece(sub, lo, b.origLines, b.addedLines)
				}
				if hi-lo < sub.len {
					sub, _ = splitPiece(sub, hi-lo, b.origLines, b.addedLines)
				}
				push(sub)
			}
			from = pos + hi
		}
	}
	at, delta := 0, 0
	for _, e := range edits {
		keep(at, e.Start)
		if e.Text != "" {
			if n := len(out); n > 0 && out[n-1].added && out[n-1].len+len(e.Text) <= 256 {
				prev := out[n-1]
				if prev.start+prev.len == len(b.added) {
					lfEndBefore := len(b.addedLines)
					if prev.lfEnd == lfEndBefore {
						startNew := len(b.added)
						b.added = append(b.added, e.Text...)
						b.addedLines = scanNewlines(e.Text, startNew, b.addedLines)
						out[n-1].len += len(e.Text)
						out[n-1].lfEnd = len(b.addedLines)
					} else {
						push(b.appendAdded(e.Text))
					}
				} else {
					// Coalesce adjacent fragmented small added pieces (e.g. multi-cursor typing)
					// so piece count stays bounded by caret count instead of carets * keystrokes.
					mergedStart := len(b.added)
					lfStart := len(b.addedLines)
					b.added = append(b.added, b.added[prev.start:prev.start+prev.len]...)
					b.added = append(b.added, e.Text...)
					b.addedLines = scanNewlinesBytes(b.added[mergedStart:], mergedStart, b.addedLines)
					out[n-1] = ptPiece{
						added:   true,
						start:   mergedStart,
						len:     prev.len + len(e.Text),
						lfStart: lfStart,
						lfEnd:   len(b.addedLines),
					}
				}
			} else {
				push(b.appendAdded(e.Text))
			}
		}
		at = e.End
		delta += len(e.Text) - (e.End - e.Start)
		b.maintenanceBytes += len(e.Text) + (e.End - e.Start)
	}
	keep(at, b.length)
	b.length += delta
	b.root = buildBalancedTree(out)
	b.valid = false
}

// Apply validates non-overlapping edits against the original document and commits
// all of them as a single standalone undo transaction. Callers pass the resulting selections.
func (b *Buffer) Apply(edits []Edit, before, after []Selection) bool {
	return b.ApplyWith(edits, before, after, ApplyOptions{})
}

// ApplyMergeIntoPrevious validates and applies non-overlapping edits, merging
// them into the immediately preceding undo transaction when the edits are
// disjoint from that transaction (so a single Undo/Redo reverts/reapplies both
// batches atomically). If merging is not possible, it falls back to recording a
// standalone undo transaction. Version always increments and LastEdits/LastRemoved
// describe only this edit batch.
func (b *Buffer) ApplyMergeIntoPrevious(edits []Edit, before, after []Selection) bool {
	return b.applyInternal(edits, before, after, ApplyOptions{}, true)
}

// ApplyWith validates non-overlapping edits against the original document and
// commits them, optionally coalescing contiguous typing or deletion edits into
// the active undo transaction according to opts. Regardless of coalescing,
// Version always increments and LastEdits/LastRemoved describe only this edit.
func (b *Buffer) ApplyWith(edits []Edit, before, after []Selection, opts ApplyOptions) bool {
	return b.applyInternal(edits, before, after, opts, false)
}

func (b *Buffer) applyInternal(edits []Edit, before, after []Selection, opts ApplyOptions, mergeDisjoint bool) bool {
	if len(edits) == 0 {
		return false
	}
	edits = append([]Edit(nil), edits...)
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	for i, e := range edits {
		if e.Start < 0 || e.End < e.Start || e.End > b.length || !utf8.ValidString(e.Text) || !b.boundary(e.Start) || !b.boundary(e.End) {
			return false
		}
		if i > 0 && (edits[i-1].End > e.Start || edits[i-1].Start == e.Start) {
			return false
		}
	}
	curBackward := make([]Edit, len(edits))
	delta := 0
	var lastCloned string
	hasLastCloned := false
	for i, e := range edits {
		if e.Text == "" {
			edits[i].Text = ""
		} else if hasLastCloned && e.Text == lastCloned {
			edits[i].Text = lastCloned
		} else {
			lastCloned = strings.Clone(e.Text)
			hasLastCloned = true
			edits[i].Text = lastCloned
		}
		var removed string
		if e.Start < e.End {
			removed = b.Slice(e.Start, e.End)
		}
		curBackward[i] = Edit{Start: e.Start + delta, End: e.Start + delta + len(e.Text), Text: removed}
		delta += len(e.Text) - (e.End - e.Start)
	}
	b.applyBatch(edits)
	b.Version++
	b.LastEdits = edits
	b.LastRemoved = removedTexts(curBackward)
	b.lastOpUndoRedo = false
	if b.marks != nil && b.marks.HasMarks() {
		b.marks.ApplyEdits(edits)
	}

	if mergeDisjoint && b.index > 0 && b.index == len(b.history) {
		if merged, ok := tryMergeDisjointTransaction(b.history[b.index-1], edits, curBackward, after); ok {
			merged.id = b.history[b.index-1].id
			b.history[b.index-1] = merged
			b.historyGeneration++
			b.undoGroupBroken = true
			return true
		}
	}

	coalesce := opts.Coalesce
	if coalesce != CoalesceNone && !isCoalesceableTransaction(coalesce, edits, curBackward) {
		coalesce = CoalesceNone
	}
	if coalesce != CoalesceNone && !b.undoGroupBroken && b.index > 0 && b.index == len(b.history) {
		if merged, ok := tryCoalesceTransaction(b.history[b.index-1], coalesce, edits, curBackward, before, after, opts); ok {
			merged.id = b.history[b.index-1].id
			b.history[b.index-1] = merged
			b.historyGeneration++
			b.undoGroupBroken = false
			return true
		}
	}

	b.nextTxID++
	t := transaction{
		id:       b.nextTxID,
		Before:   append([]Selection(nil), before...),
		After:    append([]Selection(nil), after...),
		Forward:  edits,
		Backward: curBackward,
		coalesce: coalesce,
		at:       opts.Now,
	}
	clear(b.history[b.index:])
	b.history = append(b.history[:b.index], t)
	b.historyGeneration++
	if len(b.history) > 1000 {
		b.history[0] = transaction{}
		b.history = b.history[1:]
	}
	b.index = len(b.history)
	b.undoGroupBroken = coalesce == CoalesceNone
	return true
}

// AmendLastTransaction applies non-overlapping edits on top of the current
// buffer state and composes them into the active top undo transaction so a
// single Undo/Redo reverses/replays both edits atomically. Version still
// increments by 1 and LastEdits/LastRemoved describe only the appended edits
// so incremental listeners (LSP, Tree-sitter, MarkSet) remain strictly in step.
func (b *Buffer) AmendLastTransaction(edits []Edit, after []Selection) bool {
	if len(edits) == 0 {
		return false
	}
	if b.index == 0 || b.index != len(b.history) {
		return b.Apply(edits, after, after)
	}
	edits = append([]Edit(nil), edits...)
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	for i, e := range edits {
		if e.Start < 0 || e.End < e.Start || e.End > b.length || !utf8.ValidString(e.Text) || !b.boundary(e.Start) || !b.boundary(e.End) {
			return false
		}
		if i > 0 && (edits[i-1].End > e.Start || edits[i-1].Start == e.Start) {
			return false
		}
	}
	curBackward := make([]Edit, len(edits))
	delta := 0
	var lastCloned string
	hasLastCloned := false
	for i, e := range edits {
		if e.Text == "" {
			edits[i].Text = ""
		} else if hasLastCloned && e.Text == lastCloned {
			edits[i].Text = lastCloned
		} else {
			lastCloned = strings.Clone(e.Text)
			hasLastCloned = true
			edits[i].Text = lastCloned
		}
		var removed string
		if e.Start < e.End {
			removed = b.Slice(e.Start, e.End)
		}
		curBackward[i] = Edit{Start: e.Start + delta, End: e.Start + delta + len(e.Text), Text: removed}
		delta += len(e.Text) - (e.End - e.Start)
	}
	prev := b.history[b.index-1]
	mergedForward, mergedBackward := composeTransactionEdits(b, prev.Forward, prev.Backward, edits)

	b.applyBatch(edits)
	b.Version++
	b.LastEdits = edits
	b.LastRemoved = removedTexts(curBackward)
	b.lastOpUndoRedo = false
	if b.marks != nil && b.marks.HasMarks() {
		b.marks.ApplyEdits(edits)
	}

	b.history[b.index-1] = transaction{
		id:       prev.id,
		Before:   prev.Before,
		After:    append([]Selection(nil), after...),
		Forward:  mergedForward,
		Backward: mergedBackward,
		coalesce: CoalesceNone,
	}
	b.historyGeneration++
	b.undoGroupBroken = true
	return true
}

// composeTransactionEdits composes S0 --(f1,b1)--> S1 --(f2)--> S2 into a
// single non-overlapping (Forward, Backward) edit pair while b holds state S1.
func composeTransactionEdits(b *Buffer, f1, b1, f2 []Edit) ([]Edit, []Edit) {
	n1, n2 := len(b1), len(f2)
	var forward, backward []Edit
	i, j := 0, 0
	d0, d2 := 0, 0
	for i < n1 || j < n2 {
		i0, j0 := i, j
		d0Start, d2Start := d0, d2
		var cStart1, cEnd1 int
		if j >= n2 || (i < n1 && b1[i].Start <= f2[j].Start) {
			cStart1, cEnd1 = b1[i].Start, b1[i].End
			d0 += (f1[i].End - f1[i].Start) - (b1[i].End - b1[i].Start)
			i++
		} else {
			cStart1, cEnd1 = f2[j].Start, f2[j].End
			d2 += len(f2[j].Text) - (f2[j].End - f2[j].Start)
			j++
		}
		for {
			expanded := false
			for i < n1 && b1[i].Start <= cEnd1 {
				if b1[i].End > cEnd1 {
					cEnd1 = b1[i].End
				}
				d0 += (f1[i].End - f1[i].Start) - (b1[i].End - b1[i].Start)
				i++
				expanded = true
			}
			for j < n2 && f2[j].Start <= cEnd1 {
				if f2[j].End > cEnd1 {
					cEnd1 = f2[j].End
				}
				d2 += len(f2[j].Text) - (f2[j].End - f2[j].Start)
				j++
				expanded = true
			}
			if !expanded {
				break
			}
		}

		var origBuf strings.Builder
		cur := cStart1
		for k := i0; k < i; k++ {
			if b1[k].Start > cur {
				origBuf.WriteString(b.Slice(cur, b1[k].Start))
			}
			origBuf.WriteString(b1[k].Text)
			cur = b1[k].End
		}
		if cEnd1 > cur {
			origBuf.WriteString(b.Slice(cur, cEnd1))
		}

		var finalBuf strings.Builder
		cur = cStart1
		for k := j0; k < j; k++ {
			if f2[k].Start > cur {
				finalBuf.WriteString(b.Slice(cur, f2[k].Start))
			}
			finalBuf.WriteString(f2[k].Text)
			cur = f2[k].End
		}
		if cEnd1 > cur {
			finalBuf.WriteString(b.Slice(cur, cEnd1))
		}

		origText := origBuf.String()
		finalText := finalBuf.String()
		cStart0, cEnd0 := cStart1+d0Start, cEnd1+d0
		cStart2, cEnd2 := cStart1+d2Start, cEnd1+d2
		if origText == finalText {
			continue
		}
		forward = append(forward, Edit{Start: cStart0, End: cEnd0, Text: finalText})
		backward = append(backward, Edit{Start: cStart2, End: cEnd2, Text: origText})
	}
	return forward, backward
}

func isCoalesceableTransaction(kind EditCoalesce, edits, backward []Edit) bool {
	if len(edits) == 0 {
		return false
	}
	switch kind {
	case CoalesceInsert:
		for _, e := range edits {
			if len(e.Text) == 0 || strings.ContainsRune(e.Text, '\n') {
				return false
			}
		}
		return true
	case CoalesceBackspace, CoalesceDelete:
		for i, e := range edits {
			if e.Text != "" || e.Start >= e.End || strings.ContainsRune(backward[i].Text, '\n') {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func endsWithSpace(s string) bool {
	if s == "" {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s)
	return unicode.IsSpace(r)
}

func startsWithSpace(s string) bool {
	if s == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsSpace(r)
}

func tryCoalesceTransaction(prev transaction, kind EditCoalesce, edits, curBackward []Edit, before, after []Selection, opts ApplyOptions) (transaction, bool) {
	if prev.coalesce != kind || len(prev.Forward) != len(edits) || len(prev.Backward) != len(edits) {
		return transaction{}, false
	}
	if len(prev.After) != len(edits) || len(before) != len(edits) || len(after) != len(edits) {
		return transaction{}, false
	}
	window := opts.MergeWindow
	if window <= 0 {
		window = DefaultUndoMergeWindow
	}
	if !opts.Now.IsZero() && !prev.at.IsZero() {
		gap := opts.Now.Sub(prev.at)
		if gap < 0 || gap > window {
			return transaction{}, false
		}
	} else if opts.Now.IsZero() != prev.at.IsZero() {
		return transaction{}, false
	}

	k := len(edits)
	switch kind {
	case CoalesceInsert:
		// Split undo group when starting a new word after whitespace.
		if endsWithSpace(prev.Forward[0].Text) && !startsWithSpace(edits[0].Text) {
			return transaction{}, false
		}
		for i := range k {
			if edits[i].Start != edits[i].End || len(edits[i].Text) == 0 {
				return transaction{}, false
			}
			if !prev.After[i].Empty() || !before[i].Empty() || !after[i].Empty() {
				return transaction{}, false
			}
			if edits[i].Start != prev.Backward[i].End || before[i].Head != edits[i].Start {
				return transaction{}, false
			}
		}
		mergedForward := make([]Edit, k)
		mergedBackward := make([]Edit, k)
		delta := 0
		sharedPrev := prev.Forward[0].Text
		sharedAdd := edits[0].Text
		sharedMerged := sharedPrev + sharedAdd
		for i := range k {
			f := prev.Forward[i]
			if f.Text == sharedPrev && edits[i].Text == sharedAdd {
				f.Text = sharedMerged
			} else {
				f.Text = f.Text + edits[i].Text
			}
			mergedForward[i] = f
			mergedBackward[i] = Edit{
				Start: f.Start + delta,
				End:   f.Start + delta + len(f.Text),
				Text:  prev.Backward[i].Text,
			}
			delta += len(f.Text) - (f.End - f.Start)
		}
		return transaction{
			Before:   prev.Before,
			After:    append([]Selection(nil), after...),
			Forward:  mergedForward,
			Backward: mergedBackward,
			coalesce: kind,
			at:       opts.Now,
		}, true

	case CoalesceBackspace:
		if startsWithSpace(prev.Backward[0].Text) && !endsWithSpace(curBackward[0].Text) {
			return transaction{}, false
		}
		for i := range k {
			if prev.Forward[i].Text != "" || edits[i].Text != "" || edits[i].Start >= edits[i].End {
				return transaction{}, false
			}
			if !prev.After[i].Empty() || !before[i].Empty() || !after[i].Empty() {
				return transaction{}, false
			}
			if edits[i].End != prev.Backward[i].Start || before[i].Head != edits[i].End {
				return transaction{}, false
			}
		}
		mergedForward := make([]Edit, k)
		for i := range k {
			delLen := edits[i].End - edits[i].Start
			start := prev.Forward[i].Start - delLen
			if start < 0 || (i > 0 && mergedForward[i-1].End >= start) {
				return transaction{}, false
			}
			mergedForward[i] = Edit{Start: start, End: prev.Forward[i].End, Text: ""}
		}
		mergedBackward := make([]Edit, k)
		delta := 0
		for i := range k {
			f := mergedForward[i]
			mergedBackward[i] = Edit{
				Start: f.Start + delta,
				End:   f.Start + delta,
				Text:  curBackward[i].Text + prev.Backward[i].Text,
			}
			delta -= f.End - f.Start
		}
		return transaction{
			Before:   prev.Before,
			After:    append([]Selection(nil), after...),
			Forward:  mergedForward,
			Backward: mergedBackward,
			coalesce: kind,
			at:       opts.Now,
		}, true

	case CoalesceDelete:
		if endsWithSpace(prev.Backward[0].Text) && !startsWithSpace(curBackward[0].Text) {
			return transaction{}, false
		}
		for i := range k {
			if prev.Forward[i].Text != "" || edits[i].Text != "" || edits[i].Start >= edits[i].End {
				return transaction{}, false
			}
			if !prev.After[i].Empty() || !before[i].Empty() || !after[i].Empty() {
				return transaction{}, false
			}
			if edits[i].Start != prev.Backward[i].Start || before[i].Head != edits[i].Start {
				return transaction{}, false
			}
		}
		mergedForward := make([]Edit, k)
		for i := range k {
			delLen := edits[i].End - edits[i].Start
			end := prev.Forward[i].End + delLen
			if i+1 < k && end >= prev.Forward[i+1].Start {
				return transaction{}, false
			}
			mergedForward[i] = Edit{Start: prev.Forward[i].Start, End: end, Text: ""}
		}
		mergedBackward := make([]Edit, k)
		delta := 0
		for i := range k {
			f := mergedForward[i]
			mergedBackward[i] = Edit{
				Start: f.Start + delta,
				End:   f.Start + delta,
				Text:  prev.Backward[i].Text + curBackward[i].Text,
			}
			delta -= f.End - f.Start
		}
		return transaction{
			Before:   prev.Before,
			After:    append([]Selection(nil), after...),
			Forward:  mergedForward,
			Backward: mergedBackward,
			coalesce: kind,
			at:       opts.Now,
		}, true
	}
	return transaction{}, false
}

func tryMergeDisjointTransaction(prev transaction, edits, curBackward []Edit, after []Selection) (transaction, bool) {
	if len(prev.Forward) == 0 || len(prev.Backward) == 0 || len(edits) == 0 || len(edits) != len(curBackward) {
		return transaction{}, false
	}

	// Map new edits from post-prev (S1) coordinates back into pre-prev (S0) coordinates.
	mergedForward := make([]Edit, 0, len(prev.Forward)+len(edits))
	mergedForward = append(mergedForward, prev.Forward...)
	for _, e2 := range edits {
		shift := 0
		for _, b1 := range prev.Backward {
			invDelta := len(b1.Text) - (b1.End - b1.Start)
			switch {
			case e2.End < b1.Start:
			case e2.Start > b1.End:
				shift += invDelta
			case e2.End == b1.Start && !(e2.Start == e2.End && b1.Start == b1.End):
			case e2.Start == b1.End && !(e2.Start == e2.End && b1.Start == b1.End):
				shift += invDelta
			default:
				return transaction{}, false
			}
		}
		mapped := Edit{Start: e2.Start + shift, End: e2.End + shift, Text: e2.Text}
		if mapped.Start < 0 || mapped.End < mapped.Start {
			return transaction{}, false
		}
		mergedForward = append(mergedForward, mapped)
	}
	sort.SliceStable(mergedForward, func(i, j int) bool { return mergedForward[i].Start < mergedForward[j].Start })
	for i := 1; i < len(mergedForward); i++ {
		if mergedForward[i-1].End > mergedForward[i].Start || mergedForward[i-1].Start == mergedForward[i].Start {
			return transaction{}, false
		}
	}

	// Map prev's backward edits from S1 coordinates forward into post-edits (S2) coordinates.
	mergedBackward := make([]Edit, 0, len(prev.Backward)+len(curBackward))
	mergedBackward = append(mergedBackward, curBackward...)
	for _, b1 := range prev.Backward {
		shift := 0
		for _, e2 := range edits {
			fwdDelta := len(e2.Text) - (e2.End - e2.Start)
			switch {
			case b1.End < e2.Start:
			case b1.Start > e2.End:
				shift += fwdDelta
			case b1.End == e2.Start && !(b1.Start == b1.End && e2.Start == e2.End):
			case b1.Start == e2.End && !(b1.Start == b1.End && e2.Start == e2.End):
				shift += fwdDelta
			default:
				return transaction{}, false
			}
		}
		mapped := Edit{Start: b1.Start + shift, End: b1.End + shift, Text: b1.Text}
		if mapped.Start < 0 || mapped.End < mapped.Start {
			return transaction{}, false
		}
		mergedBackward = append(mergedBackward, mapped)
	}
	sort.SliceStable(mergedBackward, func(i, j int) bool { return mergedBackward[i].Start < mergedBackward[j].Start })
	for i := 1; i < len(mergedBackward); i++ {
		if mergedBackward[i-1].End > mergedBackward[i].Start || mergedBackward[i-1].Start == mergedBackward[i].Start {
			return transaction{}, false
		}
	}

	return transaction{
		Before:   append([]Selection(nil), prev.Before...),
		After:    append([]Selection(nil), after...),
		Forward:  mergedForward,
		Backward: mergedBackward,
		coalesce: CoalesceNone,
	}, true
}

// A transaction's inverse edits hold exactly the text its edits removed.
func removedTexts(inverse []Edit) []string {
	out := make([]string, len(inverse))
	for i, e := range inverse {
		out[i] = e.Text
	}
	return out
}
func (b *Buffer) CanUndo() bool { return b.index > 0 }
func (b *Buffer) CanRedo() bool { return b.index < len(b.history) }
func (b *Buffer) Undo() ([]Selection, bool) {
	if b.index == 0 {
		return nil, false
	}
	b.index--
	t := b.history[b.index]
	b.LastEdits = t.Backward
	b.LastRemoved = removedTexts(t.Forward)
	b.applyBatch(t.Backward)
	b.Version++
	b.lastOpUndoRedo = true
	b.undoGroupBroken = true
	if b.marks != nil && b.marks.HasMarks() {
		b.marks.ApplyEdits(t.Backward)
	}
	return append([]Selection(nil), t.Before...), true
}
func (b *Buffer) Redo() ([]Selection, bool) {
	if b.index >= len(b.history) {
		return nil, false
	}
	t := b.history[b.index]
	b.LastEdits = t.Forward
	b.LastRemoved = removedTexts(t.Backward)
	b.applyBatch(t.Forward)
	b.Version++
	b.index++
	b.lastOpUndoRedo = true
	b.undoGroupBroken = true
	if b.marks != nil && b.marks.HasMarks() {
		b.marks.ApplyEdits(t.Forward)
	}
	return append([]Selection(nil), t.After...), true
}

func isASCIIPrintableOrTab(b byte) bool {
	return b == '\t' || (b >= 0x20 && b < 0x7f)
}

// isGraphemePrepend reports whether r is a Unicode Grapheme_Cluster_Break=Prepend
// code point (UAX #29 GB9b) or an unrecognized format control that could join
// with a following character.
func isGraphemePrepend(r rune) bool {
	if r < 0x0600 {
		return false
	}
	if r >= 0x4e00 && r <= 0x9fff {
		return false
	}
	if r >= 0x1f000 {
		return false
	}
	return unicode.Is(unicode.Cf, r) || (r >= 0x11000 && r <= 0x11fff)
}

// graphemeWindowStart finds a guaranteed UAX #29 grapheme break boundary at or
// before p within the same line. Under UAX #29, printable ASCII/tab bytes and
// CJK Unified Ideographs (U+4E00..U+9FFF) can only join with a preceding
// Prepend character (GB9b), so walking back to the nearest non-Prepend boundary
// keeps Prev/Snap strictly O(1) even on megabyte Unicode single lines.
func graphemeWindowStart(s string, p int) int {
	for i := p - 1; i > 0; {
		b := s[i]
		if b == '\n' {
			return i + 1
		}
		if isASCIIPrintableOrTab(b) {
			prev, _ := utf8.DecodeLastRuneInString(s[:i])
			if !isGraphemePrepend(prev) {
				return i
			}
			i--
			continue
		}
		// UTF-8 continuation bytes are 0x80..0xBF; skip back to lead byte.
		if b&0xc0 == 0x80 {
			i--
			continue
		}
		r, _ := utf8.DecodeRuneInString(s[i:])
		if r >= 0x4e00 && r <= 0x9fff {
			prev, _ := utf8.DecodeLastRuneInString(s[:i])
			if !isGraphemePrepend(prev) {
				return i
			}
		}
		i--
	}
	if p > 0 && s[0] == '\n' {
		return 1
	}
	return 0
}

func Prev(s string, p int) int {
	p = max(0, min(p, len(s)))
	if p == 0 {
		return 0
	}
	b1 := s[p-1]
	if b1 == '\n' {
		if p >= 2 && s[p-2] == '\r' {
			return p - 2
		}
		return p - 1
	}
	if isASCIIPrintableOrTab(b1) && (p == 1 || s[p-2] < 0x80) {
		return p - 1
	}
	start := graphemeWindowStart(s, p-1)
	g := uniseg.NewGraphemes(s[start:p])
	at := 0
	for g.Next() {
		at, _ = g.Positions()
	}
	return start + at
}

// Snap returns the closest grapheme boundary at or before p.
func Snap(s string, p int) int {
	p = max(0, min(p, len(s)))
	if p == 0 || p == len(s) {
		return p
	}
	bPrev, bCur := s[p-1], s[p]
	if bPrev < 0x80 && bCur < 0x80 && !(bPrev == '\r' && bCur == '\n') {
		return p
	}
	start := graphemeWindowStart(s, p)
	g := uniseg.NewGraphemes(s[start:])
	for g.Next() {
		lo, hi := g.Positions()
		if start+hi > p {
			return start + lo
		}
		if start+hi == p {
			return p
		}
	}
	return p
}
func Next(s string, p int) int {
	p = max(0, min(p, len(s)))
	if p >= len(s) {
		return len(s)
	}
	b0 := s[p]
	if b0 == '\n' {
		return p + 1
	}
	if isASCIIPrintableOrTab(b0) && (p+1 == len(s) || s[p+1] < 0x80) {
		return p + 1
	}
	g := uniseg.NewGraphemes(s[p:])
	if g.Next() {
		_, end := g.Positions()
		return p + end
	}
	return len(s)
}
func word(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_' }
func WordRange(s string, p int) (int, int) {
	p = max(0, min(p, len(s)))
	if p == len(s) && p > 0 {
		p = Prev(s, p)
	}
	lo, hi := p, p
	r, _ := utf8.DecodeRuneInString(s[p:])
	w := word(r)
	for lo > 0 {
		q := Prev(s, lo)
		r, _ := utf8.DecodeRuneInString(s[q:])
		if word(r) != w || unicode.IsSpace(r) {
			break
		}
		lo = q
	}
	for hi < len(s) {
		r, _ := utf8.DecodeRuneInString(s[hi:])
		if word(r) != w || unicode.IsSpace(r) {
			break
		}
		hi = Next(s, hi)
	}
	if lo == hi {
		hi = Next(s, p)
	}
	return lo, hi
}
func WordMove(s string, p, dir int) int {
	if dir < 0 {
		for p > 0 {
			q := Prev(s, p)
			r, _ := utf8.DecodeRuneInString(s[q:])
			p = q
			if word(r) {
				break
			}
		}
		for p > 0 {
			q := Prev(s, p)
			r, _ := utf8.DecodeRuneInString(s[q:])
			if !word(r) {
				break
			}
			p = q
		}
	} else {
		for p < len(s) {
			r, _ := utf8.DecodeRuneInString(s[p:])
			if !word(r) {
				break
			}
			p = Next(s, p)
		}
		for p < len(s) {
			r, _ := utf8.DecodeRuneInString(s[p:])
			if word(r) {
				break
			}
			p = Next(s, p)
		}
	}
	return p
}
func Width(s string, tab int) int { return Column(s, len(s), tab) }
func Column(s string, offset, tab int) int {
	if offset <= 0 || len(s) == 0 {
		return 0
	}
	tab = max(1, tab)
	limit := min(offset, len(s))
	// Fast path for printable ASCII + tabs (checking the byte at limit too so
	// byte limit-1 cannot combine with a non-ASCII combining mark at limit).
	ascii := limit == len(s) || s[limit] < 0x80
	if ascii {
		col := 0
		for i := 0; i < limit; i++ {
			c := s[i]
			if c == '\t' {
				col += tab - col%tab
			} else if c >= 0x20 && c < 0x7f {
				col++
			} else {
				ascii = false
				break
			}
		}
		if ascii {
			return col
		}
	}
	col := 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		a, _ := g.Positions()
		if a >= offset {
			break
		}
		if g.Str() == "\t" {
			col += tab - col%tab
		} else {
			col += max(1, g.Width())
		}
	}
	return col
}
func Offset(s string, col, tab int) int {
	if col <= 0 || len(s) == 0 {
		return 0
	}
	tab = max(1, tab)
	// Fast path for pure printable ASCII + tab lines.
	ascii := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\t' && (c < 0x20 || c >= 0x7f) {
			ascii = false
			break
		}
	}
	if ascii {
		x := 0
		for i := 0; i < len(s); i++ {
			w := 1
			if s[i] == '\t' {
				w = tab - x%tab
			}
			if col < x+w {
				if col-x >= (w+1)/2 {
					return i + 1
				}
				return i
			}
			x += w
		}
		return len(s)
	}
	x := 0
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		a, z := g.Positions()
		w := max(1, g.Width())
		if g.Str() == "\t" {
			w = tab - x%tab
		}
		if col < x+w {
			if col-x >= (w+1)/2 {
				return z
			}
			return a
		}
		x += w
	}
	return len(s)
}

// LSPPosition/LSPOffset use UTF-16 code units, the LSP default encoding.
func (b *Buffer) LSPPosition(offset int) (int, int) {
	r, c := b.Position(offset)
	units := 0
	for _, r := range b.Line(r)[:c] {
		units++
		if r > 0xffff {
			units++
		}
	}
	return r, units
}
func (b *Buffer) LSPOffset(row, col int) int {
	row = max(0, min(row, b.LineCount()-1))
	units := 0
	for i, r := range b.Line(row) {
		n := 1
		if r > 0xffff {
			n = 2
		}
		if units+n > col {
			return b.LineStart(row) + i
		}
		units += n
		if units == col {
			return b.LineStart(row) + i + utf8.RuneLen(r)
		}
	}
	if col <= 0 {
		return b.LineStart(row)
	}
	return b.LineEnd(row)
}

// NormalizeSelections merges overlapping selections, including duplicate carets.
func NormalizeSelections(s []Selection) []Selection {
	s = append([]Selection(nil), s...)
	sort.SliceStable(s, func(i, j int) bool { a, _ := s[i].Range(); b, _ := s[j].Range(); return a < b })
	var out []Selection
	for _, v := range s {
		lo, hi := v.Range()
		if len(out) > 0 {
			a, z := out[len(out)-1].Range()
			if lo < z || lo == a {
				out[len(out)-1] = Selection{a, max(z, hi)}
				continue
			}
		}
		out = append(out, v)
	}
	return out
}

// window returns whole lines from extra rows before p's row through extra rows
// after it, including the newline that ends the last one, and the window's
// document offset. Grapheme clusters never span a newline, so the string
// functions below give the same answer inside a window that starts on a line.
func (b *Buffer) window(p, extra int) (string, int) {
	r, _ := b.Position(p)
	lo := b.LineStart(r - extra)
	hi := min(b.length, b.LineEnd(min(r+extra, b.LineCount()-1))+1)
	return b.Slice(lo, hi), lo
}

// complete reports whether a result computed in the window [lo, lo+n) can be
// trusted: it must not stop at a window edge that is not a document edge.
func (b *Buffer) complete(lo, n int, results ...int) bool {
	for _, q := range results {
		if q == lo && lo > 0 || q == lo+n && lo+n < b.length {
			return false
		}
	}
	return true
}

// Snap, Prev and Next are the Buffer forms of the package functions; they use
// an O(1) zero-allocation ASCII fast path and otherwise read only the local
// line window instead of the whole document.
func (b *Buffer) Snap(p int) int {
	p = max(0, min(p, b.length))
	if p == 0 || p == b.length {
		return p
	}
	bPrev, bCur := b.ByteAt(p-1), b.ByteAt(p)
	if bPrev < 0x80 && bCur < 0x80 && !(bPrev == '\r' && bCur == '\n') {
		return p
	}
	s, lo := b.window(p, 0)
	return lo + Snap(s, p-lo)
}
func (b *Buffer) Prev(p int) int {
	p = max(0, min(p, b.length))
	if p == 0 {
		return 0
	}
	b1 := b.ByteAt(p - 1)
	if b1 == '\n' {
		if p >= 2 && b.ByteAt(p-2) == '\r' {
			return p - 2
		}
		return p - 1
	}
	if isASCIIPrintableOrTab(b1) && (p == 1 || b.ByteAt(p-2) < 0x80) {
		return p - 1
	}
	s, lo := b.window(p-1, 0)
	return lo + Prev(s, p-lo)
}
func (b *Buffer) Next(p int) int {
	p = max(0, min(p, b.length))
	if p >= b.length {
		return b.length
	}
	b0 := b.ByteAt(p)
	if b0 == '\n' {
		return p + 1
	}
	if isASCIIPrintableOrTab(b0) && (p+1 == b.length || b.ByteAt(p+1) < 0x80) {
		return p + 1
	}
	s, lo := b.window(p, 0)
	return lo + Next(s, p-lo)
}

// WordMove and WordRange can cross any number of blank lines, so the window
// grows until the result no longer touches its edges.
func (b *Buffer) WordMove(p, dir int) int {
	p = max(0, min(p, b.length))
	for extra := 1; ; extra *= 4 {
		s, lo := b.window(p, extra)
		if q := lo + WordMove(s, p-lo, dir); b.complete(lo, len(s), q) {
			return q
		}
	}
}
func (b *Buffer) WordRange(p int) (int, int) {
	p = max(0, min(p, b.length))
	for extra := 1; ; extra *= 4 {
		s, lo := b.window(p, extra)
		x, y := WordRange(s, p-lo)
		if b.complete(lo, len(s), lo+x, lo+y) {
			return lo + x, lo + y
		}
	}
}
