package review

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestComputeDiffReversibleAcceptAndReject(t *testing.T) {
	cases := []struct {
		name string
		old  string
		new  string
	}{
		{"emptyToText", "", "alpha\nbeta\n"},
		{"textToEmpty", "alpha\nbeta\n", ""},
		{"noTrailingNewline", "a\nb\nc", "a\nB\nc\nd"},
		{"multipleSeparateHunks", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n", "1\nTWO\n3\n4\n5\n6\n7\n8\n9\n10\nELEVEN\n12\n"},
		{"insertAtTopAndBottom", "mid1\nmid2\nmid3\nmid4\nmid5\nmid6\nmid7\nmid8\n", "top\nmid1\nmid2\nmid3\nmid4\nmid5\nmid6\nmid7\nmid8\nbottom\n"},
		{"unicodeMultiByte", "函数一()\n正常行\n函数二()\n", "函数一(参数)\n正常行\n函数二()\n新增行🚀\n"},
		{"pureDeleteMiddle", "a\nb\nc\nd\ne\nf\ng\nh\ni\n", "a\nb\nc\ng\nh\ni\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := ComputeDiff(tc.old, tc.new, 2)
			if tc.old != tc.new && len(res.Hunks) == 0 {
				t.Fatalf("expected non-empty hunks")
			}

			// Applying ALL Reject edits in reverse order must reconstruct tc.old byte-for-byte.
			reverted := tc.new
			for i := len(res.Hunks) - 1; i >= 0; i-- {
				h := res.Hunks[i]
				reverted = reverted[:h.CurrByteStart] + tc.old[h.BaseByteStart:h.BaseByteEnd] + reverted[h.CurrByteEnd:]
			}
			if reverted != tc.old {
				t.Fatalf("reject-all mismatch:\ngot:  %q\nwant: %q", reverted, tc.old)
			}

			// Applying ALL Accept edits in reverse order must reconstruct tc.new byte-for-byte.
			accepted := tc.old
			for i := len(res.Hunks) - 1; i >= 0; i-- {
				h := res.Hunks[i]
				accepted = accepted[:h.BaseByteStart] + tc.new[h.CurrByteStart:h.CurrByteEnd] + accepted[h.BaseByteEnd:]
			}
			if accepted != tc.new {
				t.Fatalf("accept-all mismatch:\ngot:  %q\nwant: %q", accepted, tc.new)
			}
		})
	}
}

func TestReviewFileSequentialHunkAcceptRejectAndUndo(t *testing.T) {
	base := "L1\nfunc alpha() int { return 1 }\nL3\nL4\nL5\nL6\nL7\nL8\nL9\nL10\nfunc beta() int { return 10 }\nL12\n"
	curr := "L1\nfunc alpha() int { return 2 }\nL3\nL4\nL5\nL6\nL7\nL8\nL9\nL10\nfunc beta() int { return 20 }\nL12\n"

	f := NewFile("/ws/demo.go", "demo.go", base, true, curr, true, SourceACP, "Claude")
	if len(f.Hunks) != 2 {
		t.Fatalf("expected 2 separate hunks, got %d", len(f.Hunks))
	}
	// Verify word-level spans populated on modified lines.
	foundWordDiff := false
	for _, r := range f.Hunks[0].Rows {
		if r.Removed && r.Added && len(r.NewSpans) > 0 {
			foundWordDiff = true
		}
	}
	if !foundWordDiff {
		t.Fatalf("expected word-level diff spans on modified row")
	}

	// Accept hunk 0 -> only hunk 1 should remain.
	if !f.AcceptHunk(0) {
		t.Fatal("AcceptHunk(0) returned false")
	}
	if len(f.Hunks) != 1 {
		t.Fatalf("expected 1 hunk remaining after accepting first, got %d", len(f.Hunks))
	}

	// Undo accept -> both hunks restored.
	if !f.UndoAccept() || len(f.Hunks) != 2 {
		t.Fatalf("expected UndoAccept to restore 2 hunks, got %d", len(f.Hunks))
	}

	// Reject hunk 1 -> apply ByteEdit to curr and recompute.
	edit, ok := f.RejectHunkEdit(1)
	if !ok {
		t.Fatal("RejectHunkEdit(1) failed")
	}
	nextCurr := ApplyByteEdit(curr, edit)
	f.Recompute(nextCurr, true)
	if len(f.Hunks) != 1 {
		t.Fatalf("expected 1 hunk remaining after rejecting hunk 1, got %d", len(f.Hunks))
	}
	if !strings.Contains(nextCurr, "return 2") || !strings.Contains(nextCurr, "return 10") {
		t.Fatalf("unexpected text after partial reject: %q", nextCurr)
	}
}

func TestLargeFileLinearSpaceDiffPerformance(t *testing.T) {
	var b1, b2 strings.Builder
	for i := 0; i < 10_000; i++ {
		line := fmt.Sprintf("line %05d: payload content for benchmark\n", i)
		b1.WriteString(line)
		if i == 2500 {
			b2.WriteString("line 02500: MODIFIED payload content\n")
		} else if i == 7500 {
			b2.WriteString(line)
			b2.WriteString("inserted extra line\n")
		} else {
			b2.WriteString(line)
		}
	}
	start := time.Now()
	res := ComputeDiff(b1.String(), b2.String(), 3)
	elapsed := time.Since(start)
	if res.TooLarge || len(res.Hunks) != 2 {
		t.Fatalf("expected 2 hunks on 10k-line file, got tooLarge=%v hunks=%d", res.TooLarge, len(res.Hunks))
	}
	if elapsed > 2*time.Second {
		t.Fatalf("10k-line Myers diff too slow: %v", elapsed)
	}
}

func TestSelfWriteTrackerAndBaselineCache(t *testing.T) {
	tr := NewSelfWriteTracker(50 * time.Millisecond)
	data := []byte("hello world\n")
	tr.Record("/ws/a.go", data)
	if !tr.IsSelfWrite("/ws/a.go", sha256.Sum256(data)) {
		t.Fatal("expected matching self write")
	}
	if tr.IsSelfWrite("/ws/a.go", sha256.Sum256([]byte("other"))) {
		t.Fatal("unexpected match for different content")
	}
	time.Sleep(70 * time.Millisecond)
	if tr.IsSelfWrite("/ws/a.go", sha256.Sum256(data)) {
		t.Fatal("expected self write entry to expire")
	}

	cache := NewBaselineCache(1024)
	if !cache.Capture("/ws/a.go", "v1", true) {
		t.Fatal("expected capture v1")
	}
	// Second capture preserves earliest baseline.
	cache.Capture("/ws/a.go", "v2", true)
	got, exists, ok := cache.Get("/ws/a.go")
	if !ok || !exists || got != "v1" {
		t.Fatalf("expected earliest baseline v1, got (%q, %v, %v)", got, exists, ok)
	}
}
