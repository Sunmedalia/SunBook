package text

import "sort"

// ptPiece references a contiguous byte slice in either Buffer.original (added == false)
// or Buffer.added (added == true), along with the index range [lfStart, lfEnd) of its
// newline offsets inside origLines / addedLines.
type ptPiece struct {
	added   bool
	start   int
	len     int
	lfStart int
	lfEnd   int
}

func (p ptPiece) lfs() int { return p.lfEnd - p.lfStart }

func (p ptPiece) canMerge(next ptPiece) bool {
	return p.added == next.added && p.start+p.len == next.start && p.lfEnd == next.lfStart
}

// ptNode is an AVL tree node storing subtree byte length and newline count
// so LineStart, Position, Slice, ByteAt and edits all run in O(log P).
type ptNode struct {
	piece   ptPiece
	left    *ptNode
	right   *ptNode
	height  int8
	sizeSub int
	lfSub   int
}

func newPTNode(p ptPiece) *ptNode {
	return &ptNode{
		piece:   p,
		height:  1,
		sizeSub: p.len,
		lfSub:   p.lfs(),
	}
}

func nodeHeight(n *ptNode) int8 {
	if n == nil {
		return 0
	}
	return n.height
}

func nodeSize(n *ptNode) int {
	if n == nil {
		return 0
	}
	return n.sizeSub
}

func nodeLFs(n *ptNode) int {
	if n == nil {
		return 0
	}
	return n.lfSub
}

func (n *ptNode) pull() {
	lh, rh := nodeHeight(n.left), nodeHeight(n.right)
	if lh > rh {
		n.height = lh + 1
	} else {
		n.height = rh + 1
	}
	n.sizeSub = n.piece.len + nodeSize(n.left) + nodeSize(n.right)
	n.lfSub = n.piece.lfs() + nodeLFs(n.left) + nodeLFs(n.right)
}

func rotateRight(y *ptNode) *ptNode {
	x := y.left
	y.left = x.right
	x.right = y
	y.pull()
	x.pull()
	return x
}

func rotateLeft(x *ptNode) *ptNode {
	y := x.right
	x.right = y.left
	y.left = x
	x.pull()
	y.pull()
	return y
}

func balance(n *ptNode) *ptNode {
	n.pull()
	bf := int(nodeHeight(n.left)) - int(nodeHeight(n.right))
	if bf > 1 {
		if nodeHeight(n.left.left) < nodeHeight(n.left.right) {
			n.left = rotateLeft(n.left)
		}
		return rotateRight(n)
	}
	if bf < -1 {
		if nodeHeight(n.right.right) < nodeHeight(n.right.left) {
			n.right = rotateRight(n.right)
		}
		return rotateLeft(n)
	}
	return n
}

// joinWithNode joins balanced trees l and r around a single detached node k.
func joinWithNode(l, k, r *ptNode) *ptNode {
	lh, rh := nodeHeight(l), nodeHeight(r)
	if lh > rh+1 {
		l.right = joinWithNode(l.right, k, r)
		return balance(l)
	}
	if rh > lh+1 {
		r.left = joinWithNode(l, k, r.left)
		return balance(r)
	}
	k.left = l
	k.right = r
	k.pull()
	return k
}

func popRightmost(n *ptNode) (*ptNode, *ptNode) {
	if n.right == nil {
		left := n.left
		n.left = nil
		n.pull()
		return left, n
	}
	var maxNode *ptNode
	n.right, maxNode = popRightmost(n.right)
	return balance(n), maxNode
}

func popLeftmost(n *ptNode) (*ptNode, *ptNode) {
	if n.left == nil {
		right := n.right
		n.right = nil
		n.pull()
		return right, n
	}
	var minNode *ptNode
	n.left, minNode = popLeftmost(n.left)
	return balance(n), minNode
}

// joinTrees concatenates two balanced piece trees, coalescing adjacent pieces
// at the seam when they are contiguous in the same backing store.
func joinTrees(l, r *ptNode) *ptNode {
	if l == nil {
		return r
	}
	if r == nil {
		return l
	}
	l2, last := popRightmost(l)
	r2, first := popLeftmost(r)
	if last.piece.canMerge(first.piece) {
		last.piece.len += first.piece.len
		last.piece.lfEnd = first.piece.lfEnd
		last.pull()
		return joinWithNode(l2, last, r2)
	}
	// Restore first onto r2 (or attach cleanly without losing balance).
	r = joinWithNode(nil, first, r2)
	return joinWithNode(l2, last, r)
}

func splitPiece(p ptPiece, mid int, origLines, addedLines []int) (ptPiece, ptPiece) {
	if p.lfStart == p.lfEnd {
		left := ptPiece{added: p.added, start: p.start, len: mid, lfStart: p.lfStart, lfEnd: p.lfStart}
		right := ptPiece{added: p.added, start: p.start + mid, len: p.len - mid, lfStart: p.lfStart, lfEnd: p.lfEnd}
		return left, right
	}
	lines := origLines
	if p.added {
		lines = addedLines
	}
	count := p.lfEnd - p.lfStart
	splitByte := p.start + mid
	k := sort.Search(count, func(i int) bool { return lines[p.lfStart+i] >= splitByte })
	left := ptPiece{added: p.added, start: p.start, len: mid, lfStart: p.lfStart, lfEnd: p.lfStart + k}
	right := ptPiece{added: p.added, start: splitByte, len: p.len - mid, lfStart: p.lfStart + k, lfEnd: p.lfEnd}
	return left, right
}

// splitTree splits root at byte offset into [0, offset) and [offset, size).
func splitTree(root *ptNode, offset int, origLines, addedLines []int) (*ptNode, *ptNode) {
	if root == nil || offset <= 0 {
		return nil, root
	}
	if offset >= root.sizeSub {
		return root, nil
	}
	ls := nodeSize(root.left)
	if offset < ls {
		ll, lr := splitTree(root.left, offset, origLines, addedLines)
		right := root.right
		root.left, root.right = nil, nil
		return ll, joinWithNode(lr, root, right)
	}
	if offset == ls {
		left, right := root.left, root.right
		root.left, root.right = nil, nil
		return left, joinWithNode(nil, root, right)
	}
	end := ls + root.piece.len
	if offset == end {
		left, right := root.left, root.right
		root.left, root.right = nil, nil
		return joinWithNode(left, root, nil), right
	}
	if offset > end {
		rl, rr := splitTree(root.right, offset-end, origLines, addedLines)
		left := root.left
		root.left, root.right = nil, nil
		return joinWithNode(left, root, rl), rr
	}
	// Split strictly inside root.piece.
	left, right := root.left, root.right
	lp, rp := splitPiece(root.piece, offset-ls, origLines, addedLines)
	root.piece = lp
	root.left, root.right = nil, nil
	root.pull()
	rightNode := newPTNode(rp)
	return joinWithNode(left, root, nil), joinWithNode(nil, rightNode, right)
}

// tryAppendAt attempts to coalesce a zero-length insertion at offset directly
// into an existing added piece ending at offset, avoiding any allocations or rotations.
func tryAppendAt(n *ptNode, offset int, addStart, addLen, lfStart, lfEnd int) bool {
	if n == nil {
		return false
	}
	ls := nodeSize(n.left)
	end := ls + n.piece.len
	var ok bool
	switch {
	case offset < ls:
		ok = tryAppendAt(n.left, offset, addStart, addLen, lfStart, lfEnd)
	case offset == end && n.piece.added && n.piece.start+n.piece.len == addStart && n.piece.lfEnd == lfStart:
		n.piece.len += addLen
		n.piece.lfEnd = lfEnd
		ok = true
	case offset > end:
		ok = tryAppendAt(n.right, offset-end, addStart, addLen, lfStart, lfEnd)
	default:
		return false
	}
	if ok {
		n.sizeSub += addLen
		n.lfSub += lfEnd - lfStart
	}
	return ok
}

// buildBalancedTree constructs an optimally balanced AVL tree from pieces in O(len(pieces))
// using a single contiguous node slab to avoid per-node heap allocations.
func buildBalancedTree(pieces []ptPiece) *ptNode {
	if len(pieces) == 0 {
		return nil
	}
	slab := make([]ptNode, len(pieces))
	var build func(lo, hi int) *ptNode
	build = func(lo, hi int) *ptNode {
		if lo >= hi {
			return nil
		}
		mid := lo + (hi-lo)/2
		n := &slab[mid]
		n.piece = pieces[mid]
		n.left = build(lo, mid)
		n.right = build(mid+1, hi)
		n.pull()
		return n
	}
	return build(0, len(pieces))
}

func collectPieces(n *ptNode, out []ptPiece) []ptPiece {
	if n == nil {
		return out
	}
	out = collectPieces(n.left, out)
	out = append(out, n.piece)
	return collectPieces(n.right, out)
}

func scanNewlines(s string, base int, dst []int) []int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			dst = append(dst, base+i)
		}
	}
	return dst
}

func scanNewlinesBytes(b []byte, base int, dst []int) []int {
	for i := 0; i < len(b); i++ {
		if b[i] == '\n' {
			dst = append(dst, base+i)
		}
	}
	return dst
}
