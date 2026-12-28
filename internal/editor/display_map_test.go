package editor

import (
	"strings"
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

func TestFoldRemapTracksEditsAndUndoViaMarkSet(t *testing.T) {
	d := New()
	d.Buffer = text.New("header\nfunc a() {\n\tx := 1\n\ty := 2\n}\nfunc b() {}\n")
	v := NewView(d)
	defer v.Close()

	if !v.Folds.Fold(1, 4) {
		t.Fatal("Fold(1, 4) failed")
	}

	// Insert 2 lines right before line 1 ("func a() {"): fold must shift to [3, 6].
	p := d.Buffer.LineStart(1)
	d.Buffer.Apply([]text.Edit{{Start: p, End: p, Text: "// c1\n// c2\n"}}, nil, nil)
	v.Clamp()
	if len(v.Folds.Folds) != 1 || v.Folds.Folds[0] != (FoldRegion{StartLine: 3, EndLine: 6}) {
		t.Fatalf("after insert before fold header: %+v", v.Folds.Folds)
	}

	// Append a line right after closing "}" (line 6): fold must NOT swallow line 7.
	end6 := d.Buffer.LineEnd(6)
	d.Buffer.Apply([]text.Edit{{Start: end6, End: end6, Text: "\n// after"}}, nil, nil)
	v.Clamp()
	if len(v.Folds.Folds) != 1 || v.Folds.Folds[0] != (FoldRegion{StartLine: 3, EndLine: 6}) {
		t.Fatalf("after insert after fold end: %+v", v.Folds.Folds)
	}

	// Undo both edits: fold must return cleanly to [1, 4].
	d.Buffer.Undo()
	d.Buffer.Undo()
	v.Clamp()
	if len(v.Folds.Folds) != 1 || v.Folds.Folds[0] != (FoldRegion{StartLine: 1, EndLine: 4}) {
		t.Fatalf("after undo: %+v", v.Folds.Folds)
	}

	// Delete the folded block completely: fold must be dropped.
	d.Buffer.Apply([]text.Edit{{Start: d.Buffer.LineStart(1), End: d.Buffer.LineEnd(4), Text: ""}}, nil, nil)
	v.Clamp()
	if len(v.Folds.Folds) != 0 {
		t.Fatalf("expected deleted fold to drop, got %+v", v.Folds.Folds)
	}
}

func TestSoftWrapSubRowScrollRevealAndMove(t *testing.T) {
	// Single line of 50 ASCII chars wrapped at width 10 -> 5 visual sub-rows (0..4)
	// in a viewport of height 3.
	b := text.New("0123456789abcdefghijABCDEFGHIJklmnopqrstKLMNOPQRST\nnext")
	cfg := DisplayConfig{WrapWidth: 10, TabSize: 4, Wrap: true}

	// Scroll down 3 display rows into the middle of line 0.
	top, sub := ScrollByDisplayRows(b, 0, 0, 3, cfg)
	if top != 0 || sub != 3 {
		t.Fatalf("ScrollByDisplayRows(+3) = (%d, %d), want (0, 3)", top, sub)
	}
	rows := BuildVisibleRowsInto(nil, ViewportRequest{
		Buffer:     b,
		TopLogical: top,
		TopSubRow:  sub,
		Height:     3,
		Config:     cfg,
	})
	if len(rows) != 3 || rows[0].LogicalRow != 0 || rows[0].SubRow != 3 || rows[1].SubRow != 4 || rows[2].LogicalRow != 1 {
		t.Fatalf("unexpected sub-row viewport: %+v", rows)
	}

	// Reveal cursor at byte 45 (sub-row 4) when viewport is at (0, 0) height 3 -> must advance to (0, 2).
	rt, rs := RevealDisplayCursor(b, 45, 0, 0, 3, cfg)
	if rt != 0 || rs != 2 {
		t.Fatalf("RevealDisplayCursor(45) = (%d, %d), want (0, 2)", rt, rs)
	}
	// Move visual down from byte 2 (sub-row 0, col 2) -> lands on sub-row 1, col 2 (byte 12).
	pos, goal := MoveDisplayVertical(b, 2, 1, -1, cfg)
	if pos != 12 || goal != 2 {
		t.Fatalf("MoveDisplayVertical(+1) = (%d, %d), want (12, 2)", pos, goal)
	}
	// Move visual up from (0, 1) -> back to byte 2.
	pos2, _ := MoveDisplayVertical(b, pos, -1, goal, cfg)
	if pos2 != 2 {
		t.Fatalf("MoveDisplayVertical(-1) = %d, want 2", pos2)
	}
}

func TestDisplayMapInlaysAndMultiLineGhostCoordinateMapping(t *testing.T) {
	b := text.New("foo(42)\nbar")
	inlays := []InlineVirtual{
		{ByteOffset: 4, Text: "x:", Kind: InlineVirtualInlayHint, HintKind: 2, PaddingRight: true},
	}
	cfg := DisplayConfig{
		WrapWidth: 80,
		TabSize:   4,
		Wrap:      false,
		Inlays: func(row int) []InlineVirtual {
			if row == 0 {
				return inlays
			}
			return nil
		},
	}
	rows := BuildVisibleRowsInto(nil, ViewportRequest{
		Buffer: b,
		Height: 5,
		Config: cfg,
	})
	if len(rows) != 2 || len(rows[0].Inlays) != 1 {
		t.Fatalf("unexpected rows with inlay: %+v", rows)
	}
	line := b.Line(0)
	// Byte 4 ('4') sits right after "foo(" (4 cols) + "x: " (3 cols) = col 7.
	if col := VisualColForOffset(line, rows[0], 4, 4); col != 7 {
		t.Fatalf("VisualColForOffset(4) = %d, want 7", col)
	}
	// Clicking inside the inlay (cols 4, 5, 6) snaps to byte 4; clicking col 7 ('4') -> byte 4; col 8 ('2') -> byte 5.
	if off := DisplayOffsetAtCol(line, rows[0], 5, 4); off != 4 {
		t.Fatalf("DisplayOffsetAtCol(inlay col 5) = %d, want 4", off)
	}
	if off := DisplayOffsetAtCol(line, rows[0], 8, 4); off != 5 {
		t.Fatalf("DisplayOffsetAtCol(col 8) = %d, want 5", off)
	}
}

func TestWrapLineWithInlaysLeadingAndBoundaryConsistency(t *testing.T) {
	cases := []struct {
		name       string
		line       string
		inlays     []InlineVirtual
		width      int
		wantSegs   []WrapSegment
		wantInlays int
	}{
		{
			name:       "leading inlay equals wrap width clamps to keep source visible",
			line:       "a",
			inlays:     []InlineVirtual{{ByteOffset: 0, Text: "XX", Kind: InlineVirtualInlayHint}},
			width:      2,
			wantSegs:   []WrapSegment{{StartByte: 0, EndByte: 1, Width: 2}},
			wantInlays: 1,
		},
		{
			name:   "leading inlay wider than wrap width clamps and wraps second char cleanly",
			line:   "ab",
			inlays: []InlineVirtual{{ByteOffset: 0, Text: "XXXX", Kind: InlineVirtualInlayHint}},
			width:  3,
			wantSegs: []WrapSegment{
				{StartByte: 0, EndByte: 1, Width: 3},
				{StartByte: 1, EndByte: 2, Width: 1},
			},
			wantInlays: 1,
		},
		{
			name:       "leading inlay omitted when viewport only fits source glyph",
			line:       "Q",
			inlays:     []InlineVirtual{{ByteOffset: 0, Text: "XXXX", Kind: InlineVirtualInlayHint}},
			width:      1,
			wantSegs:   []WrapSegment{{StartByte: 0, EndByte: 1, Width: 1}},
			wantInlays: 0,
		},
		{
			name:       "wide CJK glyph reserves 2 cells against leading inlay",
			line:       "中",
			inlays:     []InlineVirtual{{ByteOffset: 0, Text: "XXXX", Kind: InlineVirtualInlayHint}},
			width:      3,
			wantSegs:   []WrapSegment{{StartByte: 0, EndByte: len("中"), Width: 3}},
			wantInlays: 1,
		},
		{
			name:       "wide CJK glyph omits leading inlay when width equals 2",
			line:       "中",
			inlays:     []InlineVirtual{{ByteOffset: 0, Text: "XXXX", Kind: InlineVirtualInlayHint}},
			width:      2,
			wantSegs:   []WrapSegment{{StartByte: 0, EndByte: len("中"), Width: 2}},
			wantInlays: 0,
		},
		{
			name:       "three-cell U+2E3A glyph reserves 3 cells against leading inlay",
			line:       "\u2e3a",
			inlays:     []InlineVirtual{{ByteOffset: 0, Text: "XX", Kind: InlineVirtualInlayHint}},
			width:      4,
			wantSegs:   []WrapSegment{{StartByte: 0, EndByte: len("\u2e3a"), Width: 4}},
			wantInlays: 1,
		},
		{
			name:       "three-cell U+2E3A glyph omits leading inlay when width equals 3",
			line:       "\u2e3a",
			inlays:     []InlineVirtual{{ByteOffset: 0, Text: "XX", Kind: InlineVirtualInlayHint}},
			width:      3,
			wantSegs:   []WrapSegment{{StartByte: 0, EndByte: len("\u2e3a"), Width: 3}},
			wantInlays: 0,
		},
		{
			name:       "four-cell U+2E3B glyph reserves 4 cells against leading inlay",
			line:       "\u2e3b",
			inlays:     []InlineVirtual{{ByteOffset: 0, Text: "XX", Kind: InlineVirtualInlayHint}},
			width:      5,
			wantSegs:   []WrapSegment{{StartByte: 0, EndByte: len("\u2e3b"), Width: 5}},
			wantInlays: 1,
		},
		{
			name:       "four-cell U+2E3B glyph omits leading inlay when width equals 4",
			line:       "\u2e3b",
			inlays:     []InlineVirtual{{ByteOffset: 0, Text: "XX", Kind: InlineVirtualInlayHint}},
			width:      4,
			wantSegs:   []WrapSegment{{StartByte: 0, EndByte: len("\u2e3b"), Width: 4}},
			wantInlays: 0,
		},
		{
			name:   "boundary inlay moves to next segment with accurate widths",
			line:   "ab",
			inlays: []InlineVirtual{{ByteOffset: 1, Text: "XX", Kind: InlineVirtualInlayHint}},
			width:  3,
			wantSegs: []WrapSegment{
				{StartByte: 0, EndByte: 1, Width: 1},
				{StartByte: 1, EndByte: 2, Width: 3},
			},
			wantInlays: 1,
		},
		{
			name:   "word-boundary wrap preserves inlay width on carried word",
			line:   "hi abc",
			inlays: []InlineVirtual{{ByteOffset: 3, Text: "x:", Kind: InlineVirtualInlayHint}},
			width:  6,
			wantSegs: []WrapSegment{
				{StartByte: 0, EndByte: 3, Width: 3},
				{StartByte: 3, EndByte: 6, Width: 5},
			},
			wantInlays: 1,
		},
		{
			name:   "mid-word inlay avoids word break that would still overflow carried char",
			line:   "ab cd",
			inlays: []InlineVirtual{{ByteOffset: 4, Text: "XXXX", Kind: InlineVirtualInlayHint}},
			width:  5,
			wantSegs: []WrapSegment{
				{StartByte: 0, EndByte: 4, Width: 4},
				{StartByte: 4, EndByte: 5, Width: 5},
			},
			wantInlays: 1,
		},
		{
			name:   "tab inside direct InlineVirtual wraps consistently at non-zero column",
			line:   "aQ",
			inlays: []InlineVirtual{{ByteOffset: 1, Text: "abc\t", Kind: InlineVirtualInlayHint}},
			width:  6,
			wantSegs: []WrapSegment{
				{StartByte: 0, EndByte: 1, Width: 1},
				{StartByte: 1, EndByte: 2, Width: 5},
			},
			wantInlays: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := WrapLineWithInlays(tc.line, tc.inlays, tc.width, 4)
			if len(got) != len(tc.wantSegs) {
				t.Fatalf("WrapLineWithInlays(%q, width=%d) = %+v, want %+v", tc.line, tc.width, got, tc.wantSegs)
			}
			for i, seg := range got {
				if seg.StartByte == seg.EndByte {
					t.Fatalf("empty segment %d in %+v", i, got)
				}
				if seg != tc.wantSegs[i] {
					t.Fatalf("seg[%d] = %+v, want %+v", i, seg, tc.wantSegs[i])
				}
			}

			// Verify BuildVisibleRowsInto applies the exact same clamping rule and matches VisualColForOffset/DisplayOffsetAtCol.
			b := text.New(tc.line)
			rows := BuildVisibleRowsInto(nil, ViewportRequest{
				Buffer: b,
				Height: 10,
				Config: DisplayConfig{
					WrapWidth: tc.width,
					TabSize:   4,
					Wrap:      true,
					Inlays: func(row int) []InlineVirtual {
						if row == 0 {
							return tc.inlays
						}
						return nil
					},
				},
			})
			if len(rows) != len(tc.wantSegs) {
				t.Fatalf("BuildVisibleRowsInto produced %d rows, want %d: %+v", len(rows), len(tc.wantSegs), rows)
			}
			totalInlays := 0
			for i, dr := range rows {
				totalInlays += len(dr.Inlays)
				if dr.StartByte != got[i].StartByte || dr.EndByte != got[i].EndByte {
					t.Fatalf("row[%d] bytes [%d,%d) != seg [%d,%d)", i, dr.StartByte, dr.EndByte, got[i].StartByte, got[i].EndByte)
				}
				// Visual width at EndByte must equal segment Width (for non-EOL inlays).
				if endCol := VisualColForOffset(tc.line, dr, dr.EndByte, 4); endCol != got[i].Width {
					t.Fatalf("row[%d] VisualColForOffset(EndByte=%d) = %d, want seg.Width=%d (inlays=%+v)",
						i, dr.EndByte, endCol, got[i].Width, dr.Inlays)
				}
				if off := DisplayOffsetAtCol(tc.line, dr, 0, 4); off != dr.StartByte {
					t.Fatalf("row[%d] DisplayOffsetAtCol(0) = %d, want %d", i, off, dr.StartByte)
				}
			}
			if totalInlays != tc.wantInlays {
				t.Fatalf("rendered %d inlays across %d rows, want %d", totalInlays, len(rows), tc.wantInlays)
			}
		})
	}
}

func TestClampInlaysForWidthLongLineAndUnicode(t *testing.T) {
	// 1 MiB unwrapped line with normal width must skip clamping without scanning or allocating.
	longLine := strings.Repeat("x", 1<<20)
	hints := []InlineVirtual{
		{ByteOffset: 0, Text: "first:", Kind: InlineVirtualInlayHint},
		{ByteOffset: len(longLine), Text: "last:", Kind: InlineVirtualInlayHint},
	}
	gotNormal := clampInlaysForWidth(longLine, hints, 80, 4)
	if len(gotNormal) != 2 || &gotNormal[0] != &hints[0] {
		t.Fatalf("expected normal-width long line to reuse original slice without reallocating: %+v", gotNormal)
	}

	// Narrow width clamps only the leading hint and preserves the EOL hint.
	gotNarrow := clampInlaysForWidth(longLine, []InlineVirtual{
		{ByteOffset: 0, Text: "XXXX", Kind: InlineVirtualInlayHint},
		{ByteOffset: len(longLine), Text: "last:", Kind: InlineVirtualInlayHint},
	}, 3, 4)
	if len(gotNarrow) != 2 || gotNarrow[0].Text != "X…" || gotNarrow[1].Text != "last:" {
		t.Fatalf("narrow long line clamp = %+v, want X… + last:", gotNarrow)
	}

	// Combining mark grapheme ("e\u0301", width 1) reserves 1 cell -> budget 2 -> "X…".
	gotComb := clampInlaysForWidth("e\u0301z", []InlineVirtual{
		{ByteOffset: 0, Text: "XXXX", Kind: InlineVirtualInlayHint},
	}, 3, 4)
	if len(gotComb) != 1 || gotComb[0].Text != "X…" {
		t.Fatalf("combining grapheme clamp = %+v, want X…", gotComb)
	}

	// Tab at byte 0 reserves 1 cell -> budget 2 -> "X…".
	gotTab := clampInlaysForWidth("\tx", []InlineVirtual{
		{ByteOffset: 0, Text: "XXXX", Kind: InlineVirtualInlayHint},
	}, 3, 4)
	if len(gotTab) != 1 || gotTab[0].Text != "X…" {
		t.Fatalf("tab grapheme clamp = %+v, want X…", gotTab)
	}

	// 3-cell U+2E3A and 4-cell U+2E3B graphemes reserve their exact widths.
	got3 := clampInlaysForWidth("\u2e3a", []InlineVirtual{
		{ByteOffset: 0, Text: "XX", Kind: InlineVirtualInlayHint},
	}, 4, 4)
	if len(got3) != 1 || got3[0].Text != "…" {
		t.Fatalf("U+2E3A width-4 clamp = %+v, want …", got3)
	}
	got4 := clampInlaysForWidth("\u2e3b", []InlineVirtual{
		{ByteOffset: 0, Text: "XX", Kind: InlineVirtualInlayHint},
	}, 5, 4)
	if len(got4) != 1 || got4[0].Text != "…" {
		t.Fatalf("U+2E3B width-5 clamp = %+v, want …", got4)
	}
	if got4Omit := clampInlaysForWidth("\u2e3b", []InlineVirtual{
		{ByteOffset: 0, Text: "XX", Kind: InlineVirtualInlayHint},
	}, 4, 4); len(got4Omit) != 0 {
		t.Fatalf("U+2E3B width-4 clamp = %+v, want omitted", got4Omit)
	}
}

func BenchmarkUnwrappedLongLineWithInlays(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{{"4KiB", 4 << 10}, {"1MiB", 1 << 20}} {
		b.Run(size.name, func(b *testing.B) {
			line := strings.Repeat("x", size.bytes)
			buf := text.New(line)
			hints := []InlineVirtual{
				{ByteOffset: 0, Text: "first:", Kind: InlineVirtualInlayHint},
				{ByteOffset: len(line), Text: "last:", Kind: InlineVirtualInlayHint},
			}
			req := ViewportRequest{
				Buffer: buf,
				Height: 20,
				Config: DisplayConfig{
					WrapWidth: 80,
					TabSize:   4,
					Inlays:    func(int) []InlineVirtual { return hints },
				},
			}
			rows := make([]DisplayRow, 0, 20)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rows = BuildVisibleRowsInto(rows[:0], req)
			}
		})
	}
}

func BenchmarkWrapLongLine(b *testing.B) {
	asciiLine := strings.Repeat("alpha beta gamma delta epsilon zeta ", 120)
	cjkLine := strings.Repeat("中文性能测试代码编辑器长行自动换行 ", 120)
	b.Run("ASCII_cold", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			_ = WrapLine(asciiLine, 80, 4)
		}
	})
	b.Run("CJK_cold", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			_ = WrapLine(cjkLine, 80, 4)
		}
	})
	b.Run("ASCII_cached", func(b *testing.B) {
		buf := text.New(asciiLine + "\n")
		cache := NewWrapCache()
		req := ViewportRequest{
			Buffer: buf,
			Height: 40,
			Config: DisplayConfig{
				Wrap:      true,
				WrapWidth: 80,
				TabSize:   4,
				WrapCache: cache,
			},
		}
		rows := BuildVisibleRowsInto(nil, req)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			rows = BuildVisibleRowsInto(rows[:0], req)
		}
	})
}
