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
