package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"github.com/rivo/uniseg"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

func TestSegmentLineGraphemesMatchesUniseg(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{"empty", ""},
		{"ascii", "func main() { return 42 }"},
		{"tabs", "\t\tfoo\tbar\t"},
		{"control_chars", "a\x00b\x01c\x07d\x1be\rf\x7fg"},
		{"cjk", "中文日本語한글 mixed 123"},
		{"combining", "e\u0301 a\u0300\u0323 cafe\u0301 நி"},
		{"emoji_zwj", "👩‍💻👨‍👩‍👧‍👦🏳️‍🌈👍🏽🇺🇸🇯🇵⚠️✨"},
		{"zero_width", "\u200bhello\u200dworld\u0301"},
		{"invalid_utf8", "ok\xff\x80\xfeend"},
		{"hangul_wide_cluster", strings.Repeat("\u1161", 300) + "X"},
		{"mixed_all", "\t  var 中文 = \"e\u0301 👩‍💻\x01\r\x7f\" // 👨‍👩‍👧‍👦\t"},
	}

	assertMatchesUniseg := func(t *testing.T, name, line string) {
		t.Helper()
		got := segmentLineGraphemes(line)
		var want []cachedGrapheme
		g := uniseg.NewGraphemes(line)
		for g.Next() {
			lo, hi := g.Positions()
			str := g.Str()
			isTab := str == "\t"
			hasCtrl := false
			if !isTab {
				for _, r := range str {
					if r < 32 || r == 127 {
						hasCtrl = true
						break
					}
				}
			}
			want = append(want, cachedGrapheme{
				start:   lo,
				end:     hi,
				width:   max(1, g.Width()),
				isTab:   isTab,
				hasCtrl: hasCtrl,
			})
		}
		if len(got) != len(want) {
			t.Fatalf("%s: len(got)=%d, want %d\ngot=%+v\nwant=%+v", name, len(got), len(want), got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s[%d]: got %+v, want %+v (str=%q)", name, i, got[i], want[i], line[want[i].start:want[i].end])
			}
		}
	}

	for _, tc := range cases {
		assertMatchesUniseg(t, tc.name, tc.line)
	}

	// Explicitly verify lossless int width > 255 for the 300-jungseong Hangul cluster.
	hangulLine := strings.Repeat("\u1161", 300) + "X"
	hangulGot := segmentLineGraphemes(hangulLine)
	if len(hangulGot) != 2 || hangulGot[0].width != 300 || hangulGot[1].width != 1 || hangulLine[hangulGot[1].start:hangulGot[1].end] != "X" {
		t.Fatalf("unexpected hangul wide cluster segmentation: %+v", hangulGot)
	}

	// Verify every single ASCII byte 0x00..0x7F matches uniseg identically.
	for b := 0; b < 128; b++ {
		s := string([]byte{byte(b)})
		assertMatchesUniseg(t, fmt.Sprintf("ascii_0x%02x", b), s)
	}

	// Verify fast-path printable ASCII + tab pairs match uniseg identically.
	var fastAlphabet []byte
	fastAlphabet = append(fastAlphabet, '\t')
	for b := byte(0x20); b < 0x7f; b++ {
		fastAlphabet = append(fastAlphabet, b)
	}
	assertMatchesUniseg(t, "ascii_fast_alphabet", string(fastAlphabet))
}

func TestGraphemeCacheInvalidatesOnVersionEdit(t *testing.T) {
	rc := newRenderCache()
	b := text.New("hello 中文\nsecond 👩‍💻\n")

	gs1, ok := rc.lineGraphemes(b, 0, b.Line(0))
	if !ok || len(gs1) == 0 {
		t.Fatalf("expected cached graphemes, ok=%v len=%d", ok, len(gs1))
	}
	if rc.stats.graphemeMisses != 1 || rc.stats.graphemeHits != 0 {
		t.Fatalf("unexpected stats after first lookup: %+v", rc.stats)
	}

	gs2, ok := rc.lineGraphemes(b, 0, b.Line(0))
	if !ok || len(gs2) != len(gs1) {
		t.Fatalf("expected cache hit, ok=%v len=%d", ok, len(gs2))
	}
	if rc.stats.graphemeMisses != 1 || rc.stats.graphemeHits != 1 {
		t.Fatalf("unexpected stats after second lookup: %+v", rc.stats)
	}

	// Edit buffer -> version changes -> cache must invalidate and return new graphemes.
	b.Apply([]text.Edit{{Start: 0, End: 0, Text: "🎉"}}, nil, nil)
	gs3, ok := rc.lineGraphemes(b, 0, b.Line(0))
	if !ok {
		t.Fatal("expected cached graphemes after edit")
	}
	if rc.stats.graphemeMisses != 2 || rc.stats.graphemeHits != 1 {
		t.Fatalf("expected cache miss after version bump, stats=%+v", rc.stats)
	}
	if len(gs3) != len(gs1)+1 || gs3[0].width != 2 || b.Line(0)[gs3[0].start:gs3[0].end] != "🎉" {
		t.Fatalf("unexpected graphemes after edit: %+v", gs3)
	}

	// Undo -> version increments again -> cache must invalidate back to original line.
	b.Undo()
	gs4, ok := rc.lineGraphemes(b, 0, b.Line(0))
	if !ok || len(gs4) != len(gs1) {
		t.Fatalf("unexpected graphemes after undo: ok=%v len=%d want %d", ok, len(gs4), len(gs1))
	}
	if rc.stats.graphemeMisses != 3 {
		t.Fatalf("expected cache miss after undo, stats=%+v", rc.stats)
	}
}

func TestIndentCacheInvalidatesOnVersionAndTabSize(t *testing.T) {
	src := strings.Join([]string{
		"func demo() {",
		"\tif ok {",
		"\t\ta := 1",
		"",
		"\t\tb := 2",
		"\t}",
		"}",
		"",
		"func tail() {}",
	}, "\n") + "\n"
	b := text.New(src)
	rc := newRenderCache()

	// Compare cached vs uncached across all rows for tabSize=4.
	for row := 0; row < b.LineCount(); row++ {
		gotEff := rc.effectiveLineIndent(b, row, 4)
		wantEff := effectiveLineIndent(b, row, 4)
		if gotEff != wantEff {
			t.Fatalf("row %d tabSize=4 effectiveLineIndent = %d, want %d", row, gotEff, wantEff)
		}
		gotScope := rc.activeIndentScope(b, row, 4)
		wantScope := computeActiveIndentScope(b, row, 4)
		if gotScope != wantScope {
			t.Fatalf("row %d tabSize=4 activeIndentScope = %+v, want %+v", row, gotScope, wantScope)
		}
	}

	// Second pass with same version and tabSize (and tabSize=0 normalized to 4) must hit cache.
	rc.resetStats()
	for row := 0; row < b.LineCount(); row++ {
		if got, want := rc.effectiveLineIndent(b, row, 0), effectiveLineIndent(b, row, 4); got != want {
			t.Fatalf("row %d normalized tabSize=0 effectiveLineIndent = %d, want %d", row, got, want)
		}
		if got, want := rc.activeIndentScope(b, row, 4), computeActiveIndentScope(b, row, 4); got != want {
			t.Fatalf("row %d cached activeIndentScope = %+v, want %+v", row, got, want)
		}
	}
	if rc.stats.indentMisses != 0 || rc.stats.scopeMisses != 0 {
		t.Fatalf("expected 0 misses on second pass, got %+v", rc.stats)
	}
	if rc.stats.indentHits == 0 || rc.stats.scopeHits == 0 {
		t.Fatalf("expected cache hits on second pass, got %+v", rc.stats)
	}

	// Changing tabSize from 4 to 2 must invalidate indent caches and recompute.
	rc.resetStats()
	gotEff2 := rc.effectiveLineIndent(b, 3, 2)
	wantEff2 := effectiveLineIndent(b, 3, 2)
	if gotEff2 != wantEff2 || gotEff2 != 4 {
		t.Fatalf("row 3 tabSize=2 effectiveLineIndent = %d, want %d (4)", gotEff2, wantEff2)
	}
	gotScope2 := rc.activeIndentScope(b, 2, 2)
	wantScope2 := computeActiveIndentScope(b, 2, 2)
	if gotScope2 != wantScope2 || gotScope2.col != 2 {
		t.Fatalf("row 2 tabSize=2 activeIndentScope = %+v, want %+v", gotScope2, wantScope2)
	}
	if rc.stats.indentMisses == 0 || rc.stats.scopeMisses == 0 {
		t.Fatalf("expected misses after tabSize change, got %+v", rc.stats)
	}

	// Editing buffer must invalidate indent caches.
	rc.resetStats()
	line2Start := b.LineStart(2)
	b.Apply([]text.Edit{{Start: line2Start, End: line2Start, Text: "\t"}}, nil, nil)
	gotEffEdited := rc.effectiveLineIndent(b, 2, 2)
	wantEffEdited := effectiveLineIndent(b, 2, 2)
	if gotEffEdited != wantEffEdited || gotEffEdited != 6 {
		t.Fatalf("edited row 2 effectiveLineIndent = %d, want %d", gotEffEdited, wantEffEdited)
	}
	gotScopeEdited := rc.activeIndentScope(b, 2, 2)
	wantScopeEdited := computeActiveIndentScope(b, 2, 2)
	if gotScopeEdited != wantScopeEdited {
		t.Fatalf("edited row 2 activeIndentScope = %+v, want %+v", gotScopeEdited, wantScopeEdited)
	}
	if rc.stats.indentMisses == 0 || rc.stats.scopeMisses == 0 {
		t.Fatalf("expected misses after buffer edit, got %+v", rc.stats)
	}
}

func TestWrapLineFromGraphemesMatchesEditorWrapLine(t *testing.T) {
	lines := []string{
		"",
		"short",
		strings.Repeat("word ", 20) + "tail",
		"\t\tindented\twith\ttabs and中文👩‍💻 e\u0301 clusters",
		strings.Repeat("中文日本語", 10),
		strings.Repeat("\u1161", 300) + " X tail",
	}
	for _, line := range lines {
		gs := segmentLineGraphemes(line)
		for _, width := range []int{0, 5, 12, 24, 60} {
			for _, tabSize := range []int{0, 2, 4, 8} {
				got := wrapLineFromGraphemes(line, gs, width, tabSize)
				want := editor.WrapLine(line, width, tabSize)
				if len(got) != len(want) {
					t.Fatalf("line=%q width=%d tabSize=%d: len(got)=%d want=%d\ngot=%+v\nwant=%+v", line, width, tabSize, len(got), len(want), got, want)
				}
				for i := range want {
					if got[i] != want[i] {
						t.Fatalf("line=%q width=%d tabSize=%d seg[%d]: got=%+v want=%+v", line, width, tabSize, i, got[i], want[i])
					}
				}
			}
		}
	}
}

func TestConsecutiveFramesReuseCachedGraphemesAndIndent(t *testing.T) {
	a, mt := testApp(t)
	src := strings.Join([]string{
		"package main",
		"",
		"func demo() {",
		"\tif ok {",
		"\t\tmsg := \"中文 👩‍💻 e\u0301\"",
		"",
		"\t\tprintln(msg)",
		"\t}",
		"}",
	}, "\n") + "\n"
	insertSource(a, src)
	a.view().Set(a.view().Doc.Buffer.LineStart(4)+4, false)

	rc := a.renderCache()
	rc.reset()

	// Frame 1: cold cache populates graphemes, blank effective indent, and active scope.
	a.draw()
	if rc.stats.totalLineSegmentations() == 0 || rc.stats.indentMisses == 0 || rc.stats.scopeMisses == 0 {
		t.Fatalf("frame 1 expected cold misses, got %+v", rc.stats)
	}

	// Frame 2: unchanged state must perform zero new grapheme segmentations or indent scans.
	rc.resetStats()
	a.draw()
	if rc.stats.totalLineSegmentations() != 0 {
		t.Fatalf("frame 2 performed %d line segmentations, want 0 (stats=%+v)", rc.stats.totalLineSegmentations(), rc.stats)
	}
	if rc.stats.indentMisses != 0 {
		t.Fatalf("frame 2 recomputed %d effective indents, want 0 (stats=%+v)", rc.stats.indentMisses, rc.stats)
	}
	if rc.stats.scopeMisses != 0 {
		t.Fatalf("frame 2 recomputed %d active scopes, want 0 (stats=%+v)", rc.stats.scopeMisses, rc.stats)
	}
	if rc.stats.graphemeHits == 0 || rc.stats.indentHits == 0 || rc.stats.scopeHits == 0 {
		t.Fatalf("frame 2 expected cache hits, got %+v", rc.stats)
	}

	// Display-map mode (word wrap on with long line): frame 2 must reuse both
	// the display layout and cached graphemes with zero actual line segmentations.
	a.cfg.WordWrap = "on"
	longSrc := src + "\t\t" + strings.Repeat("word中文👩‍💻 ", 25) + "\n\n\t\tend := true\n"
	insertSource(a, longSrc)
	a.view().Set(a.view().Doc.Buffer.LineStart(4)+4, false)
	rc.reset()
	a.draw()
	if rc.stats.totalLineSegmentations() == 0 || rc.stats.layoutMisses == 0 || rc.stats.scopeMisses == 0 {
		t.Fatalf("wrap frame 1 expected cold misses, got %+v", rc.stats)
	}
	rc.resetStats()
	a.draw()
	if rc.stats.totalLineSegmentations() != 0 || rc.stats.layoutMisses != 0 || rc.stats.indentMisses != 0 || rc.stats.scopeMisses != 0 {
		t.Fatalf("wrap frame 2 unexpectedly recomputed: %+v", rc.stats)
	}
	if rc.stats.graphemeHits == 0 || rc.stats.layoutHits == 0 || rc.stats.scopeHits == 0 {
		t.Fatalf("wrap frame 2 expected cache hits: %+v", rc.stats)
	}

	assertDisplayRowsMatchBuild := func(label string) {
		t.Helper()
		p := a.activeEditorPane()
		v := p.activeView()
		r := p.BodyRect
		sbW := a.editorScrollbarWidthForPane(p)
		wrapWidth := max(1, r.X+r.W-sbW-r.X-a.gutter(v))
		want := editor.BuildVisibleRows(v.Doc.Buffer, v.Top, r.H, wrapWidth, a.cfg.TabSize, a.cfg.WordWrap == "on", &v.Folds)
		if len(p.EditorRows) != len(want) {
			t.Fatalf("%s: len(EditorRows)=%d, want %d", label, len(p.EditorRows), len(want))
		}
		for i := range want {
			if p.EditorRows[i] != want[i] {
				t.Fatalf("%s: EditorRows[%d]=%+v, want %+v", label, i, p.EditorRows[i], want[i])
			}
		}
	}

	// Changing wrapWidth (terminal resize) updates layout while reusing cached line graphemes.
	rc.resetStats()
	mt.SetSize(vt.Coord{X: 72, Y: 32})
	a.screen.Sync()
	a.draw()
	if rc.stats.layoutMisses == 0 {
		t.Fatalf("expected layout miss after wrap width resize, stats=%+v", rc.stats)
	}
	if rc.stats.totalLineSegmentations() != 0 {
		t.Fatalf("resize unexpectedly re-segmented cached lines: %+v", rc.stats)
	}
	assertDisplayRowsMatchBuild("after_resize")

	// Changing tabSize updates wrap layout and indent caches without re-segmenting cached lines.
	rc.resetStats()
	a.cfg.TabSize = 2
	a.draw()
	if rc.stats.layoutMisses == 0 || rc.stats.scopeMisses == 0 {
		t.Fatalf("expected layout/scope miss after tabSize change, stats=%+v", rc.stats)
	}
	if rc.stats.totalLineSegmentations() != 0 {
		t.Fatalf("tabSize change unexpectedly re-segmented cached lines: %+v", rc.stats)
	}
	assertDisplayRowsMatchBuild("after_tabsize_change")

	// Changing folds updates display layout cleanly.
	unfoldedCount := len(a.activeEditorPane().EditorRows)
	rc.resetStats()
	if !a.view().Folds.Fold(3, 7) {
		t.Fatal("Fold(3, 7) failed")
	}
	a.draw()
	if rc.stats.layoutMisses == 0 {
		t.Fatalf("expected layout miss after folding, stats=%+v", rc.stats)
	}
	if len(a.activeEditorPane().EditorRows) >= unfoldedCount {
		t.Fatalf("expected fewer display rows after folding: got %d, unfolded %d", len(a.activeEditorPane().EditorRows), unfoldedCount)
	}
	assertDisplayRowsMatchBuild("after_fold")

	rc.resetStats()
	a.view().Folds.UnfoldAll()
	a.draw()
	if len(a.activeEditorPane().EditorRows) != unfoldedCount {
		t.Fatalf("expected unfolded display row count %d, got %d", unfoldedCount, len(a.activeEditorPane().EditorRows))
	}
	assertDisplayRowsMatchBuild("after_unfold")

	// Editing buffer text invalidates both layout and grapheme caches.
	rc.resetStats()
	b := a.view().Doc.Buffer
	line9Start := b.LineStart(9)
	b.Apply([]text.Edit{{Start: line9Start, End: line9Start, Text: "EXTRA "}}, nil, nil)
	a.draw()
	if rc.stats.layoutMisses == 0 || rc.stats.totalLineSegmentations() == 0 {
		t.Fatalf("expected layout and grapheme misses after edit, stats=%+v", rc.stats)
	}
	assertDisplayRowsMatchBuild("after_edit")
}

type screenCell struct {
	str   string
	style tcell.Style
	width int
}

func captureScreenSnapshot(s tcell.Screen) (w, h int, cells []screenCell) {
	w, h = s.Size()
	cells = make([]screenCell, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			str, st, cw := s.Get(x, y)
			cells[y*w+x] = screenCell{str: str, style: st, width: cw}
		}
	}
	return w, h, cells
}

func assertScreenSnapshotsEqual(t *testing.T, label string, w, h int, got, want []screenCell) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: snapshot size %d != %d", label, len(got), len(want))
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			idx := y*w + x
			if got[idx] != want[idx] {
				t.Fatalf("%s: cell (%d,%d) mismatch:\n  got:  %+v\n  want: %+v", label, x, y, got[idx], want[idx])
			}
		}
	}
}

func TestRenderSnapshotIdenticalWithAndWithoutCache(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "snapshot.go")
	src := strings.Join([]string{
		"package main",
		"",
		"func demo(arg string) {",
		"    if len(arg) > 0 {",
		"\t\t// 中文 e\u0301 👩‍💻 👨‍👩‍👧‍👦 control:\x01\x1b\x7f\r",
		"",
		"\t\tmsg := format(arg, \"日本語\")",
		"        println(msg)",
		"    }",
		"    if other {",
		"        x := 1",
		"    }",
		"}",
		"",
		"func longLine() {",
		"\t" + strings.Repeat("alpha中文👩‍💻 ", 20) + "TAIL",
		"}",
	}, "\n") + "\n"
	insertSource(a, src)
	b := d.Buffer

	// Populate syntax highlights, diagnostics, selections, bracket match, and ghost text.
	a.highlight[d] = highlights{
		Version: b.Version,
		Spans:   syntaxSpans(d.Path, src, a.base, a.themeSyntax),
	}
	a.diagnostics[lsp.URI(d.Path)] = lsp.Diagnostics{
		Diagnostics: []lsp.Diagnostic{
			{
				Range: lsp.Range{
					Start: lsp.Position{Line: 6, Character: 2},
					End:   lsp.Position{Line: 6, Character: 12},
				},
				Severity: 1,
				Message:  "sample error",
			},
			{
				Range: lsp.Range{
					Start: lsp.Position{Line: 7, Character: 8},
					End:   lsp.Position{Line: 7, Character: 15},
				},
				Severity: 2,
				Message:  "sample warning",
			},
		},
	}

	// Put primary cursor on '(' on row 6 (for bracket matching) and add a secondary selection on row 4.
	parenOff := b.LineStart(6) + strings.Index(b.Line(6), "(")
	row4Start := b.LineStart(4)
	a.view().Selections = []text.Selection{
		{Anchor: parenOff, Head: parenOff},
		{Anchor: row4Start + 2, Head: row4Start + 14},
	}

	compareModes := func(label string) {
		t.Helper()
		a.setRenderCacheDisabled(true)
		a.screen.Clear()
		a.draw()
		w, h, want := captureScreenSnapshot(a.screen)

		a.setRenderCacheDisabled(false)
		a.renderCache().reset()
		a.screen.Clear()
		a.draw()
		_, _, cold := captureScreenSnapshot(a.screen)
		assertScreenSnapshotsEqual(t, label+" (cold)", w, h, cold, want)

		a.screen.Clear()
		a.draw()
		_, _, warm := captureScreenSnapshot(a.screen)
		assertScreenSnapshotsEqual(t, label+" (warm)", w, h, warm, want)
	}

	// 1. Standard editor pane (no wrap, Left=0).
	a.cfg.WordWrap = "off"
	a.view().Left = 0
	compareModes("standard_left0")

	// 2. Standard editor pane with horizontal scroll.
	a.view().Left = 5
	compareModes("standard_left5")
	a.view().Left = 0

	// 3. Standard editor pane with multi-line ghost text.
	a.inlineCompletion = &inlineCompletionState{
		Doc:     d,
		Version: b.Version,
		Head:    a.view().Head(),
		Items:   []string{"ghostFirst()\n\tghostSecond()"},
		Index:   0,
	}
	compareModes("standard_ghost")
	a.inlineCompletion = nil

	// 4. Display-map pane (word wrap on + folded block).
	a.cfg.WordWrap = "on"
	a.view().Folds.Fold(9, 11)
	compareModes("displaymap_wrap_fold")

	// 5. Display-map pane with multi-line ghost text.
	a.inlineCompletion = &inlineCompletionState{
		Doc:     d,
		Version: b.Version,
		Head:    a.view().Head(),
		Items:   []string{"wrapGhost1\n\twrapGhost2"},
		Index:   0,
	}
	compareModes("displaymap_ghost")
	a.inlineCompletion = nil

	// 6. Grapheme cluster wider than 255 cells (300 Hangul U+1161) followed by 'X'
	// with horizontal scroll Left=250 must render 'X' at relative column 50 identically.
	a.cfg.WordWrap = "off"
	a.view().Folds.UnfoldAll()
	insertSource(a, strings.Repeat("\u1161", 300)+"X\n")
	a.view().Left = 250
	compareModes("hangul_wide_cluster_hscroll")
	r := a.rects[0]
	xPos := r.X + a.gutter(a.view()) + 50
	if ch, _, _ := a.screen.Get(xPos, r.Y); ch != "X" {
		t.Fatalf("expected 'X' at relative col 50 (screen x=%d), got %q", xPos, ch)
	}
}

func TestRenderCacheBoundedAndPrunesClosedDocs(t *testing.T) {
	t.Run("buffer_lru_bound", func(t *testing.T) {
		rc := newRenderCache()
		rc.maxBuffers = 3
		bufs := make([]*text.Buffer, 5)
		for i := range bufs {
			bufs[i] = text.New(fmt.Sprintf("line %d\n", i))
		}
		for i := 0; i < 3; i++ {
			rc.lineGraphemes(bufs[i], 0, bufs[i].Line(0))
		}
		// Touch bufs[0] so bufs[1] becomes the least recently used buffer.
		rc.lineGraphemes(bufs[0], 0, bufs[0].Line(0))
		rc.lineGraphemes(bufs[3], 0, bufs[3].Line(0))
		if len(rc.buffers) != 3 || rc.stats.evictedBuffers != 1 {
			t.Fatalf("len=%d evicted=%d, want len=3 evicted=1", len(rc.buffers), rc.stats.evictedBuffers)
		}
		if _, ok := rc.buffers[bufs[1]]; ok {
			t.Fatal("expected LRU bufs[1] to be evicted")
		}
		if _, ok := rc.buffers[bufs[0]]; !ok {
			t.Fatal("expected MRU bufs[0] to remain cached")
		}
		rc.lineGraphemes(bufs[4], 0, bufs[4].Line(0))
		if len(rc.buffers) != 3 || rc.stats.evictedBuffers != 2 {
			t.Fatalf("len=%d evicted=%d, want len=3 evicted=2", len(rc.buffers), rc.stats.evictedBuffers)
		}
	})

	t.Run("per_buffer_bounds", func(t *testing.T) {
		rc := newRenderCache()
		rc.maxGraphemeRows = 4
		rc.maxGraphemesPerBuf = 16
		rc.maxIndentRows = 4
		rc.maxIndentScopes = 2

		var lines []string
		for i := 0; i < 20; i++ {
			if i%2 == 0 {
				lines = append(lines, fmt.Sprintf("    line%02d", i))
			} else {
				lines = append(lines, "")
			}
		}
		b := text.New(strings.Join(lines, "\n"))
		for row := 0; row < b.LineCount(); row++ {
			rc.lineGraphemes(b, row, b.Line(row))
			rc.effectiveLineIndent(b, row, 4)
			rc.activeIndentScope(b, row, 4)
			e := rc.buffers[b]
			if len(e.graphemes) > rc.maxGraphemeRows {
				t.Fatalf("grapheme rows %d > max %d", len(e.graphemes), rc.maxGraphemeRows)
			}
			if e.totalGraphemes > rc.maxGraphemesPerBuf {
				t.Fatalf("total graphemes %d > max %d", e.totalGraphemes, rc.maxGraphemesPerBuf)
			}
			if len(e.effectiveIndent) > rc.maxIndentRows {
				t.Fatalf("indent rows %d > max %d", len(e.effectiveIndent), rc.maxIndentRows)
			}
			if len(e.activeScopes) > rc.maxIndentScopes {
				t.Fatalf("active scopes %d > max %d", len(e.activeScopes), rc.maxIndentScopes)
			}
		}
	})

	t.Run("six_12kb_lines_default_capacity_zero_resegmentation", func(t *testing.T) {
		a, _ := testApp(t)
		var lines []string
		for i := 0; i < 6; i++ {
			lines = append(lines, fmt.Sprintf("L%d:%s", i, strings.Repeat("x", 11997)))
		}
		insertSource(a, strings.Join(lines, "\n")+"\n")
		b := a.view().Doc.Buffer

		rc := a.renderCache()
		rc.reset()
		a.draw()
		e := rc.buffers[b]
		if e == nil || len(e.graphemes) != 6 || e.totalGraphemes != 72000 {
			t.Fatalf("frame 1 expected 6 cached 12KB rows (72000 graphemes), got entry=%v", e)
		}

		rc.resetStats()
		a.draw()
		if rc.stats.totalLineSegmentations() != 0 {
			t.Fatalf("frame 2 re-segmented %d lines for six 12KB lines, want 0 (stats=%+v)", rc.stats.totalLineSegmentations(), rc.stats)
		}
		if rc.stats.graphemeHits != 6 {
			t.Fatalf("frame 2 expected 6 grapheme hits, got %+v", rc.stats)
		}
	})

	t.Run("over_budget_viewport_reuses_in_budget_rows", func(t *testing.T) {
		a, _ := testApp(t)
		// 7 lines of 120 ASCII chars each; with a 650-grapheme budget only 5 rows
		// fit simultaneously (600 <= 650, 720 > 650), mirroring six 12KB lines
		// exceeding the 65536-grapheme default budget on one screen.
		var lines []string
		for i := 0; i < 7; i++ {
			lines = append(lines, fmt.Sprintf("L%d:%s", i, strings.Repeat("a", 117)))
		}
		insertSource(a, strings.Join(lines, "\n")+"\n")
		b := a.view().Doc.Buffer

		rc := a.renderCache()
		rc.reset()
		rc.maxGraphemesPerBuf = 650
		rc.maxGraphemeRows = 512

		// Shrink editor height indirectly via Top=0 drawing 7 visible lines (all 7 visible in 32-row terminal).
		a.draw()
		e := rc.buffers[b]
		if e == nil {
			t.Fatal("expected buffer cache entry after frame 1")
		}
		if e.totalGraphemes > rc.maxGraphemesPerBuf || len(e.graphemes) > rc.maxGraphemeRows {
			t.Fatalf("frame 1 exceeded bounds: rows=%d graphemes=%d (maxRows=%d maxGraphemes=%d)",
				len(e.graphemes), e.totalGraphemes, rc.maxGraphemeRows, rc.maxGraphemesPerBuf)
		}
		if len(e.graphemes) != 5 || e.totalGraphemes != 600 {
			t.Fatalf("frame 1 expected 5 cached rows (600 graphemes), got rows=%d graphemes=%d", len(e.graphemes), e.totalGraphemes)
		}

		// Frame 2 (unchanged viewport): the 5 in-budget rows must be reused instead
		// of thrashing the whole table.
		rc.resetStats()
		a.draw()
		if e.totalGraphemes > rc.maxGraphemesPerBuf || len(e.graphemes) > rc.maxGraphemeRows {
			t.Fatalf("frame 2 exceeded bounds: rows=%d graphemes=%d", len(e.graphemes), e.totalGraphemes)
		}
		if rc.stats.graphemeHits != 5 || rc.stats.totalLineSegmentations() != 2 {
			t.Fatalf("frame 2 expected 5 cache hits and 2 overflow misses, got %+v", rc.stats)
		}

		// Scroll down 1 row (rows 1..6 visible): stale row 0 is evicted and row 5 is admitted.
		rc.resetStats()
		a.view().Top = 1
		a.draw()
		if rc.stats.evictedRows != 1 {
			t.Fatalf("scrolled frame expected 1 stale row eviction, got %+v", rc.stats)
		}
		if e.totalGraphemes > rc.maxGraphemesPerBuf || len(e.graphemes) != 5 {
			t.Fatalf("scrolled frame bounds mismatch: rows=%d graphemes=%d", len(e.graphemes), e.totalGraphemes)
		}

		// Stationary frame at Top=1 reuses rows 1..5 (5 hits, 1 miss for row 6).
		rc.resetStats()
		a.draw()
		if rc.stats.graphemeHits != 5 || rc.stats.totalLineSegmentations() != 1 {
			t.Fatalf("stationary scrolled frame expected 5 hits and 1 miss, got %+v", rc.stats)
		}
	})

	t.Run("long_line_bypass", func(t *testing.T) {
		a, _ := testApp(t)
		rc := a.renderCache()
		rc.maxLineBytes = 32
		longLine := strings.Repeat("ab中文", 20)
		insertSource(a, longLine+"\nshort\n")
		b := a.view().Doc.Buffer

		if gs, ok := rc.lineGraphemes(b, 0, b.Line(0)); ok || gs != nil {
			t.Fatalf("expected long line to bypass cache, got ok=%v len=%d", ok, len(gs))
		}

		// Verify rendering still matches uncached output cell-for-cell.
		a.setRenderCacheDisabled(true)
		a.screen.Clear()
		a.draw()
		w, h, want := captureScreenSnapshot(a.screen)

		a.setRenderCacheDisabled(false)
		a.screen.Clear()
		a.draw()
		_, _, got := captureScreenSnapshot(a.screen)
		assertScreenSnapshotsEqual(t, "long_line_bypass", w, h, got, want)
	})

	t.Run("prune_closed_document", func(t *testing.T) {
		a, _ := testApp(t)
		p1 := filepath.Join(a.root, "one.go")
		p2 := filepath.Join(a.root, "two.go")
		if err := os.WriteFile(p1, []byte("package one\nfunc a() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p2, []byte("package two\nfunc b() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := a.open(p1); err != nil {
			t.Fatal(err)
		}
		doc1 := a.view().Doc
		a.draw()
		if err := a.open(p2); err != nil {
			t.Fatal(err)
		}
		doc2 := a.view().Doc
		a.draw()

		rc := a.renderCache()
		if _, ok := rc.buffers[doc1.Buffer]; !ok {
			t.Fatal("expected doc1 buffer in render cache before closing")
		}
		if _, ok := rc.buffers[doc2.Buffer]; !ok {
			t.Fatal("expected doc2 buffer in render cache before closing")
		}

		// Close doc2 and redraw; doc2's buffer must be pruned while doc1 stays cached.
		a.closeDocument(doc2)
		a.draw()
		if _, ok := rc.buffers[doc2.Buffer]; ok {
			t.Fatal("closed document buffer leaked in render cache")
		}
		if _, ok := rc.buffers[doc1.Buffer]; !ok {
			t.Fatal("still-open doc1 buffer was unexpectedly pruned")
		}
	})
}

func BenchmarkRenderCachedFrame(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("func compute(items []string) int {\n")
	sb.WriteString("\tif len(items) > 0 {\n")
	for i := 0; i < 150; i++ {
		if i%5 == 2 {
			sb.WriteString("\n")
			continue
		}
		fmt.Fprintf(&sb, "\t\tval%03d := process(items[%d], \"中文数据 👩‍💻 e\u0301\") // comment %d\n", i, i%10, i)
	}
	sb.WriteString("\t}\n")
	sb.WriteString("\treturn 0\n")
	sb.WriteString("}\n")
	src := sb.String()

	setup := func(b *testing.B) *App {
		a, _ := testApp(b)
		d := a.view().Doc
		d.Path = filepath.Join(a.root, "bench.go")
		d.Buffer = text.New(src)
		a.highlight[d] = highlights{
			Version: d.Buffer.Version,
			Spans:   syntaxSpans(d.Path, src, a.base, a.themeSyntax),
		}
		a.view().Set(d.Buffer.LineStart(10)+4, false)
		return a
	}

	b.Run("Cached", func(b *testing.B) {
		a := setup(b)
		a.setRenderCacheDisabled(false)
		a.draw() // warm cache
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			a.draw()
		}
	})

	b.Run("Uncached", func(b *testing.B) {
		a := setup(b)
		a.setRenderCacheDisabled(true)
		a.draw()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			a.draw()
		}
	})
}
