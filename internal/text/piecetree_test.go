package text

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func verifyAVL(t *testing.T, n *ptNode, origLines, addedLines []int) (height int8, size, lfs int) {
	t.Helper()
	if n == nil {
		return 0, 0, 0
	}
	lh, ls, llf := verifyAVL(t, n.left, origLines, addedLines)
	rh, rs, rlf := verifyAVL(t, n.right, origLines, addedLines)
	bf := int(lh) - int(rh)
	if bf < -1 || bf > 1 {
		t.Fatalf("AVL imbalance: lh=%d rh=%d", lh, rh)
	}
	wantH := lh + 1
	if rh > lh {
		wantH = rh + 1
	}
	if n.height != wantH {
		t.Fatalf("height=%d want=%d", n.height, wantH)
	}
	if n.piece.len <= 0 {
		t.Fatalf("non-positive piece length: %+v", n.piece)
	}
	wantSize := ls + n.piece.len + rs
	wantLF := llf + n.piece.lfs() + rlf
	if n.sizeSub != wantSize || n.lfSub != wantLF {
		t.Fatalf("metadata mismatch: got (%d,%d) want (%d,%d)", n.sizeSub, n.lfSub, wantSize, wantLF)
	}
	return wantH, wantSize, wantLF
}

func TestPieceTreeSequentialTypingCoalescesAndBalances(t *testing.T) {
	b := New("hello\nworld\n")
	// Type 500 chars sequentially at offset 5 (end of "hello"): should coalesce into a single added piece!
	for i := range 500 {
		ch := "a"
		if i%25 == 0 {
			ch = "\n"
		}
		if !b.Apply([]Edit{{Start: 5 + i, End: 5 + i, Text: ch}}, nil, nil) {
			t.Fatalf("edit %d failed", i)
		}
	}
	pieces := collectPieces(b.root, nil)
	if len(pieces) > 3 {
		t.Fatalf("sequential typing fragmented into %d pieces (expected <= 3)", len(pieces))
	}
	_, sz, _ := verifyAVL(t, b.root, b.origLines, b.addedLines)
	if sz != b.Len() {
		t.Fatalf("tree size %d != Len %d", sz, b.Len())
	}
}

func TestPieceTreeMatchesReferenceAcrossRandomEdits(t *testing.T) {
	rng := rand.New(rand.NewPCG(2026, 42))
	snippets := []string{"", "x", "\n", "ab\ncd", "中文\n😀", "\n\n\n", "hello world"}
	ref := "initial\nsecond line\nthird\n"
	b := New(ref)
	var history []string
	history = append(history, ref)
	idx := 0

	for step := range 400 {
		op := rng.IntN(10)
		switch {
		case op == 0 && b.CanUndo():
			if _, ok := b.Undo(); !ok {
				t.Fatalf("step %d: undo failed", step)
			}
			idx--
			ref = history[idx]
		case op == 1 && b.CanRedo():
			if _, ok := b.Redo(); !ok {
				t.Fatalf("step %d: redo failed", step)
			}
			idx++
			ref = history[idx]
		default:
			count := 1
			if op >= 7 {
				count = 2 + rng.IntN(20) // exercises both <=16 tree path and >16 batch rebuild path
			}
			var edits []Edit
			at := 0
			for len(edits) < count && at <= len(ref) {
				lo := at + rng.IntN(max(1, (len(ref)-at)/max(1, count-len(edits))+1))
				if lo > len(ref) {
					break
				}
				lo = Snap(ref, lo)
				hi := lo
				if lo < len(ref) {
					hi = Snap(ref, min(len(ref), lo+rng.IntN(min(8, len(ref)-lo)+1)))
				}
				if hi < lo {
					hi = lo
				}
				if len(edits) > 0 && lo <= edits[len(edits)-1].End {
					break
				}
				edits = append(edits, Edit{Start: lo, End: hi, Text: snippets[rng.IntN(len(snippets))]})
				at = hi + 1
			}
			if len(edits) == 0 {
				continue
			}
			if !b.Apply(edits, nil, nil) {
				t.Fatalf("step %d: apply failed for %+v", step, edits)
			}
			// Apply same edits to plain string reference.
			var sb strings.Builder
			pos := 0
			for _, e := range edits {
				sb.WriteString(ref[pos:e.Start])
				sb.WriteString(e.Text)
				pos = e.End
			}
			sb.WriteString(ref[pos:])
			ref = sb.String()
			history = append(history[:idx+1], ref)
			idx++
		}

		// Verify AVL invariants & every coordinate API against reference!
		_, sz, lfs := verifyAVL(t, b.root, b.origLines, b.addedLines)
		if sz != len(ref) || b.Len() != len(ref) {
			t.Fatalf("step %d: len=%d tree=%d ref=%d", step, b.Len(), sz, len(ref))
		}
		if !b.Equal(ref) {
			t.Fatalf("step %d: Equal returned false", step)
		}
		lines := strings.Split(ref, "\n")
		if b.LineCount() != len(lines) || lfs+1 != len(lines) {
			t.Fatalf("step %d: LineCount=%d want=%d", step, b.LineCount(), len(lines))
		}
		lineOff := 0
		for r, line := range lines {
			if b.LineStart(r) != lineOff || b.LineEnd(r) != lineOff+len(line) || b.Line(r) != line {
				t.Fatalf("step %d row %d: got (%d,%d,%q) want (%d,%d,%q)",
					step, r, b.LineStart(r), b.LineEnd(r), b.Line(r), lineOff, lineOff+len(line), line)
			}
			gr, gc := b.Position(lineOff)
			if gr != r || gc != 0 {
				t.Fatalf("step %d Position(%d)=(%d,%d) want (%d,0)", step, lineOff, gr, gc, r)
			}
			gr2, gc2 := b.Position(lineOff + len(line))
			if gr2 != r || gc2 != len(line) {
				t.Fatalf("step %d Position(%d)=(%d,%d) want (%d,%d)", step, lineOff+len(line), gr2, gc2, r, len(line))
			}
			lineOff += len(line) + 1
		}
		// Verify unmaterialized Slice & ByteAt before String() caches.
		if len(ref) > 0 {
			p := rng.IntN(len(ref))
			if b.ByteAt(p) != ref[p] {
				t.Fatalf("step %d ByteAt(%d)=%d want %d", step, p, b.ByteAt(p), ref[p])
			}
			q := p + rng.IntN(len(ref)-p+1)
			if b.Slice(p, q) != ref[p:q] {
				t.Fatalf("step %d Slice(%d,%d) mismatch", step, p, q)
			}
		}
		if b.String() != ref {
			t.Fatalf("step %d String mismatch", step)
		}
	}
}
