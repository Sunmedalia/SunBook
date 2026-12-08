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
		{"crlfLines", "line1\r\nline2\r\nline3\r\n", "line1\r\nline2-edited\r\nline3\r\nline4\r\n"},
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

	// Verify RecordPathWindow suppresses any hash within window.
	tr.RecordPathWindow("/ws/discard.go", 200*time.Millisecond)
	if !tr.IsSelfWrite("/ws/discard.go", sha256.Sum256([]byte("anything"))) {
		t.Fatal("expected RecordPathWindow to match any content hash within window")
	}

	// Verify BaselineCache LRU eviction keeps recently-read entry.
	lru := NewBaselineCache(40) // max per entry = 10 bytes
	lru.Capture("/ws/1", "1234567890", true)
	lru.Capture("/ws/2", "1234567890", true)
	lru.Capture("/ws/3", "1234567890", true)
	lru.Capture("/ws/4", "1234567890", true)
	// Touch /ws/1 so /ws/2 becomes least-recently-used.
	if _, _, ok := lru.Get("/ws/1"); !ok {
		t.Fatal("expected /ws/1 cached")
	}
	lru.Capture("/ws/5", "1234567890", true)
	if _, _, ok := lru.Get("/ws/1"); !ok {
		t.Fatal("expected recently accessed /ws/1 preserved by LRU")
	}
	if _, _, ok := lru.Get("/ws/2"); ok {
		t.Fatal("expected least-recently-used /ws/2 evicted")
	}
}

func TestTooLargeFallbackWordDiffAndSession(t *testing.T) {
	// Exceed MaxDiffLines (50,000) to exercise whole-file fallback.
	bigOld := strings.Repeat("x\n", MaxDiffLines+5)
	bigNew := strings.Repeat("x\n", MaxDiffLines+5) + "tail\n"
	res := ComputeDiff(bigOld, bigNew, 3)
	if !res.TooLarge || len(res.Hunks) != 1 {
		t.Fatalf("expected TooLarge single fallback hunk, got tooLarge=%v hunks=%d", res.TooLarge, len(res.Hunks))
	}
	h := res.Hunks[0]
	if h.BaseByteStart != 0 || h.BaseByteEnd != len(bigOld) || h.CurrByteStart != 0 || h.CurrByteEnd != len(bigNew) {
		t.Fatalf("unexpected fallback byte range: %+v", h)
	}

	// Direct ComputeWordDiffSpans check.
	oldSpans, newSpans := ComputeWordDiffSpans("func hello(name string) error", "func hello(user string) error")
	if len(oldSpans) == 0 || len(newSpans) == 0 {
		t.Fatalf("expected word diff spans for single token change")
	}

	// Session UpsertFile / Summary / PruneClean including empty newly created file.
	s := NewSession("t1", SourceACP, "Claude")
	fEmpty := s.UpsertFile("/ws/empty.txt", "empty.txt", "", false, "", true, SourceACP, "Claude")
	if !fEmpty.Pending() {
		t.Fatal("expected empty newly-created file to be pending")
	}
	s.UpsertFile("/ws/same.txt", "same.txt", "same\n", true, "same\n", true, SourceACP, "Claude")
	s.PruneClean()
	if sum := s.Summary(); sum.TotalFiles != 1 || sum.PendingFiles != 1 {
		t.Fatalf("expected 1 pending file after PruneClean, got %+v", sum)
	}
}

func BenchmarkComputeDiffLargeFile10k(b *testing.B) {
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
	s1, s2 := b1.String(), b2.String()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := ComputeDiff(s1, s2, 3)
		if len(res.Hunks) != 2 {
			b.Fatalf("expected 2 hunks, got %d", len(res.Hunks))
		}
	}
}
