package editor

import (
	"testing"

	"sunbook/internal/text"
)

func TestWrapLineHandlesASCIIWideCJKAndTabs(t *testing.T) {
	// Word-boundary wrap on ASCII.
	segs := WrapLine("hello world again", 12, 4)
	if len(segs) != 2 || "hello world again"[segs[0].StartByte:segs[0].EndByte] != "hello world " || "hello world again"[segs[1].StartByte:segs[1].EndByte] != "again" {
		t.Fatalf("unexpected ASCII wrap segments: %+v", segs)
	}

	// Wide CJK chars (width 2 each) must never split mid-rune or overflow width.
	line := "中文测试编辑"
	cjk := WrapLine(line, 5, 4)
	if len(cjk) != 3 {
		t.Fatalf("expected 3 segments for 6 CJK chars in width 5, got %d: %+v", len(cjk), cjk)
	}
	var rebuilt string
	for _, s := range cjk {
		if s.Width > 5 {
			t.Fatalf("segment width %d exceeded 5", s.Width)
		}
		rebuilt += line[s.StartByte:s.EndByte]
	}
	if rebuilt != line {
		t.Fatalf("rebuilt %q != %q", rebuilt, line)
	}
}

func TestFoldSetVisibilityAndBuildVisibleRows(t *testing.T) {
	b := text.New("func a() {\n\tx := 1\n\ty := 2\n}\nfunc b() {\n\tz := 3\n}\n")
	var fs FoldSet
	if !fs.Fold(0, 3) {
		t.Fatal("Fold(0, 3) failed")
	}
	if !fs.IsHidden(1) || !fs.IsHidden(3) || fs.IsHidden(0) || fs.IsHidden(4) {
		t.Fatal("unexpected hidden state")
	}
	if fs.FoldedCount(0) != 3 {
		t.Fatalf("FoldedCount(0) = %d, want 3", fs.FoldedCount(0))
	}
	rows := BuildVisibleRows(b, 0, 10, 80, 4, false, &fs)
	if len(rows) != 5 || rows[0].LogicalRow != 0 || rows[0].FoldedLines != 3 || rows[1].LogicalRow != 4 {
		t.Fatalf("unexpected visible rows with fold: %+v", rows)
	}

	// Unfold when cursor jumps inside hidden line 2.
	if !fs.UnfoldContaining(2) || fs.IsHidden(2) {
		t.Fatal("UnfoldContaining(2) did not unfold")
	}

	// IndentFoldRange fallback detects Go block including closing brace.
	fr, ok := IndentFoldRange(b, 0)
	if !ok || fr != (FoldRegion{StartLine: 0, EndLine: 3}) {
		t.Fatalf("IndentFoldRange(0) = %+v, ok=%v", fr, ok)
	}
}
