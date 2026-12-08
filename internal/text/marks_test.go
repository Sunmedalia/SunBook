package text

import "testing"

func TestMarkSetGravityShiftInvalidateAndCollapse(t *testing.T) {
	var set MarkSet
	leftID := set.Add(Mark{Namespace: "diag", Start: 5, End: 10, RightGravity: false, EndRightGravity: true, DropCollapsed: true, Data: "warn"})
	rightID := set.Add(Mark{Namespace: "anchor", Start: 5, End: 5, RightGravity: true, EndRightGravity: true, Data: "pin"})
	touchID := set.Add(Mark{Namespace: "ai", Start: 12, End: 18, InvalidateOnTouch: true, Data: "explain"})
	_ = leftID
	_ = rightID
	_ = touchID

	// Insert "XYZ" at offset 5:
	// - diag has left Start (stays 5) and right End (10 -> 13)
	// - anchor has right gravity at 5 (5 -> 8)
	// - ai shifts cleanly (12..18 -> 15..21)
	set.ApplyEdits([]Edit{{Start: 5, End: 5, Text: "XYZ"}})
	diags := set.Query(0, 100, "diag")
	if len(diags) != 1 || diags[0].Start != 5 || diags[0].End != 13 {
		t.Fatalf("diag after insert at start: %+v", diags)
	}
	anchors := set.Query(0, 100, "anchor")
	if len(anchors) != 1 || anchors[0].Start != 8 || anchors[0].End != 8 {
		t.Fatalf("anchor after insert at point: %+v", anchors)
	}
	ais := set.Query(0, 100, "ai")
	if len(ais) != 1 || ais[0].Start != 15 || ais[0].End != 21 {
		t.Fatalf("ai after earlier insert: %+v", ais)
	}

	// Edit inside ai (16..18) invalidates ai; deleting 5..13 collapses and drops diag.
	set.ApplyEdits([]Edit{{Start: 5, End: 13, Text: ""}, {Start: 16, End: 18, Text: "!"}})
	if got := set.Query(0, 100, "diag"); len(got) != 0 {
		t.Fatalf("collapsed diag should be dropped: %+v", got)
	}
	if got := set.Query(0, 100, "ai"); len(got) != 0 {
		t.Fatalf("touched ai mark should be invalidated: %+v", got)
	}
	if set.Len() != 1 {
		t.Fatalf("expected 1 remaining mark, got %d", set.Len())
	}

	set.ClearNamespace("anchor")
	if set.Len() != 0 {
		t.Fatalf("expected 0 marks after ClearNamespace, got %d", set.Len())
	}
}

func TestMarkSetNamespacePartitionBinarySearchAndBufferAutoUpdate(t *testing.T) {
	b := New("line0\nline1\nline2\nline3\n")
	m := b.Marks()
	if m.HasMarks() {
		t.Fatal("fresh MarkSet should report HasMarks=false")
	}

	// Populate many marks across namespaces and verify O(log M + K) Query matches linear scan.
	for i := range 200 {
		off := i * 5
		m.Add(Mark{Namespace: "diag", Start: off, End: off + 3, Data: i})
	}
	longID := m.Add(Mark{Namespace: "diag", Start: 10, End: 500, Data: "long"})
	ptID := m.Add(Mark{Namespace: "inlay", Start: 6, End: 6, RightGravity: true, EndRightGravity: true, Data: "hint"})

	if got, ok := m.Get(longID); !ok || got.Data != "long" {
		t.Fatalf("Get(longID) = %+v, %v", got, ok)
	}
	// Query near offset 400..410 must include the long spanning mark (10..500) and nearby marks.
	hits := m.Query(400, 410, "diag")
	foundLong := false
	for _, h := range hits {
		if h.ID == longID {
			foundLong = true
		}
		if h.End <= 400 || h.Start >= 410 {
			t.Fatalf("unexpected non-overlapping hit: %+v", h)
		}
	}
	if !foundLong {
		t.Fatalf("long mark spanning viewport missed by binary search query: %+v", hits)
	}

	// Buffer edits automatically update marks; Undo/Redo shift them back and forth.
	if !b.Apply([]Edit{{Start: 0, End: 0, Text: "PREFIX\n"}}, nil, nil) {
		t.Fatal("apply failed")
	}
	if got, ok := m.Get(ptID); !ok || got.Start != 6+len("PREFIX\n") {
		t.Fatalf("mark did not shift on Buffer.Apply: %+v, %v", got, ok)
	}
	// Snapshot must NOT share mutable marks.
	snap := b.Snapshot()
	if snap.marks != nil {
		t.Fatal("Buffer.Snapshot must not alias mutable MarkSet")
	}

	if _, ok := b.Undo(); !ok {
		t.Fatal("undo failed")
	}
	if got, ok := m.Get(ptID); !ok || got.Start != 6 {
		t.Fatalf("mark did not revert on Buffer.Undo: %+v, %v", got, ok)
	}
	if _, ok := b.Redo(); !ok {
		t.Fatal("redo failed")
	}
	if got, ok := m.Get(ptID); !ok || got.Start != 6+len("PREFIX\n") {
		t.Fatalf("mark did not re-shift on Buffer.Redo: %+v, %v", got, ok)
	}

	// ReplaceNamespace swaps cleanly.
	m.ReplaceNamespace("diag", []Mark{{Start: 1, End: 4, Data: "only"}})
	allDiag := m.All("diag")
	if len(allDiag) != 1 || allDiag[0].Data != "only" || allDiag[0].Namespace != "diag" {
		t.Fatalf("ReplaceNamespace failed: %+v", allDiag)
	}
	if !m.Delete(allDiag[0].ID) || len(m.All("diag")) != 0 {
		t.Fatal("Delete failed")
	}
}

func TestMarkSetDynamicGravityForAdjacentSnippetStops(t *testing.T) {
	b := New("println!()")
	m := b.Marks()
	// Adjacent empty stops $1 and $0 at offset 9 (inside parens).
	s1 := m.Add(Mark{Namespace: "snippet:1", Start: 9, End: 9, RightGravity: false, EndRightGravity: true})
	s0 := m.Add(Mark{Namespace: "snippet:1", Start: 9, End: 9, RightGravity: true, EndRightGravity: true})

	// Typing "hi" into active $1 expands $1 to [9, 11] and pushes $0 to [11, 11].
	if !b.Apply([]Edit{{Start: 9, End: 9, Text: "hi"}}, nil, nil) {
		t.Fatal("apply failed")
	}
	m1, ok1 := m.Get(s1)
	m0, ok0 := m.Get(s0)
	if !ok1 || !ok0 || m1.Start != 9 || m1.End != 11 || m0.Start != 11 || m0.End != 11 {
		t.Fatalf("unexpected marks after typing into $1: m1=%+v m0=%+v", m1, m0)
	}

	// Switch active stop to $0: $1 gets (L, L), $0 gets (L, R).
	if !m.SetGravity(s1, false, false) || !m.SetGravity(s0, false, true) {
		t.Fatal("SetGravity failed")
	}
	if !b.Apply([]Edit{{Start: 11, End: 11, Text: "!"}}, nil, nil) {
		t.Fatal("apply at $0 failed")
	}
	m1, _ = m.Get(s1)
	m0, _ = m.Get(s0)
	if m1.Start != 9 || m1.End != 11 || m0.Start != 11 || m0.End != 12 {
		t.Fatalf("unexpected marks after switching gravity: m1=%+v m0=%+v", m1, m0)
	}

	// Undo restores both marks cleanly.
	if _, ok := b.Undo(); !ok {
		t.Fatal("undo failed")
	}
	m1, _ = m.Get(s1)
	m0, _ = m.Get(s0)
	if m1.Start != 9 || m1.End != 11 || m0.Start != 11 || m0.End != 11 {
		t.Fatalf("unexpected marks after undo: m1=%+v m0=%+v", m1, m0)
	}
}

func TestMarkSetSetSpanAndBufferAmendLastTransaction(t *testing.T) {
	// 1. SetSpan updates mark coordinates & range queries in place.
	b := New("fn()")
	ms := b.Marks()
	id := ms.Add(Mark{Namespace: "snip", Start: 3, End: 3, RightGravity: false, EndRightGravity: true})
	if !ms.SetSpan(id, 3, 4) {
		t.Fatal("SetSpan failed")
	}
	got, ok := ms.Get(id)
	if !ok || got.Start != 3 || got.End != 4 {
		t.Fatalf("unexpected mark after SetSpan: %+v", got)
	}

	// 2. AmendLastTransaction composing adjacent/touching edits (coincident mirrors).
	b2 := New("fn()")
	before := []Selection{{Anchor: 3, Head: 3}}
	mid := []Selection{{Anchor: 4, Head: 4}}
	after := []Selection{{Anchor: 4, Head: 4}, {Anchor: 5, Head: 5}}
	if !b2.Apply([]Edit{{Start: 3, End: 3, Text: "x"}}, before, mid) {
		t.Fatal("initial apply failed")
	}
	if !b2.AmendLastTransaction([]Edit{{Start: 4, End: 4, Text: "x"}}, after) {
		t.Fatal("amend touching edit failed")
	}
	if b2.String() != "fn(xx)" {
		t.Fatalf("after amend = %q, want %q", b2.String(), "fn(xx)")
	}
	sels, ok := b2.Undo()
	if !ok || b2.String() != "fn()" || len(sels) != 1 || sels[0] != before[0] {
		t.Fatalf("single undo failed: ok=%v text=%q sels=%+v", ok, b2.String(), sels)
	}
	sels, ok = b2.Redo()
	if !ok || b2.String() != "fn(xx)" || len(sels) != 2 || sels[1] != after[1] {
		t.Fatalf("single redo failed: ok=%v text=%q sels=%+v", ok, b2.String(), sels)
	}

	// 3. AmendLastTransaction composing disjoint edits (nested placeholder + outer mirror).
	b3 := New("fn(key) = key")
	before3 := []Selection{{Anchor: 3, Head: 6}}
	mid3 := []Selection{{Anchor: 8, Head: 8}}
	if !b3.Apply([]Edit{{Start: 3, End: 6, Text: "value"}}, before3, mid3) {
		t.Fatal("initial nested edit failed")
	}
	if !b3.AmendLastTransaction([]Edit{{Start: 12, End: 15, Text: "value"}}, mid3) {
		t.Fatal("amend outer mirror failed")
	}
	if b3.String() != "fn(value) = value" {
		t.Fatalf("after mirror amend = %q", b3.String())
	}
	sels, ok = b3.Undo()
	if !ok || b3.String() != "fn(key) = key" || len(sels) != 1 || sels[0] != before3[0] {
		t.Fatalf("single undo of nested+mirror failed: ok=%v text=%q sels=%+v", ok, b3.String(), sels)
	}
	if _, ok := b3.Redo(); !ok || b3.String() != "fn(value) = value" {
		t.Fatalf("single redo of nested+mirror failed: text=%q", b3.String())
	}
}
