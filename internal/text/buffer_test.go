package text

import (
	"math/rand/v2"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rivo/uniseg"
)

func TestPieceTableTransactions(t *testing.T) {
	b := New("你好 world\n🙂 end")
	before := []Selection{{0, 0}, {len("你好 world\n"), len("你好 world\n")}}
	after := []Selection{{1, 1}, {13, 13}}
	if !b.Apply([]Edit{{0, len("你好"), "Hi"}, {len("你好 world\n"), len("你好 world\n🙂"), "😀!"}}, before, after) {
		t.Fatal("apply")
	}
	if got := b.String(); got != "Hi world\n😀! end" {
		t.Fatal(got)
	}
	if s, ok := b.Undo(); !ok || len(s) != 2 || b.String() != "你好 world\n🙂 end" {
		t.Fatal("undo", s, b.String())
	}
	if s, ok := b.Redo(); !ok || s[1].Head != 13 || b.String() != "Hi world\n😀! end" {
		t.Fatal("redo", s, b.String())
	}
	b.Undo()
	b.Apply([]Edit{{0, 0, "x"}}, before, before)
	if _, ok := b.Redo(); ok {
		t.Fatal("redo survived branching")
	}
}
func TestPieceTableAgainstString(t *testing.T) {
	rng := rand.New(rand.NewPCG(31, 47))
	b := New("start\n你好🙂")
	want := b.String()
	var history []string
	for range 800 {
		bounds := []int{0}
		g := uniseg.NewGraphemes(want)
		for g.Next() {
			_, z := g.Positions()
			bounds = append(bounds, z)
		}
		i, j := rng.IntN(len(bounds)), rng.IntN(len(bounds))
		if i > j {
			i, j = j, i
		}
		lo, hi := bounds[i], bounds[j]
		insert := []string{"x", "\n", "你好", "👩‍💻", "", "é"}[rng.IntN(6)]
		history = append(history, want)
		want = want[:lo] + insert + want[hi:]
		if !b.Apply([]Edit{{lo, hi, insert}}, nil, nil) {
			t.Fatal("rejected valid edit")
		}
		if b.String() != want {
			t.Fatalf("got %q want %q", b.String(), want)
		}
		lines := strings.Split(want, "\n")
		if b.LineCount() != len(lines) {
			t.Fatal("line count")
		}
		for r, line := range lines {
			if b.Line(r) != line {
				t.Fatal("line index")
			}
		}
	}
	for i := len(history) - 1; i >= 0; i-- {
		if _, ok := b.Undo(); !ok || b.String() != history[i] {
			t.Fatal("history mismatch", i)
		}
	}
}
func TestGraphemesAndLSP(t *testing.T) {
	s := "中👩‍💻é\tZ\n尾"
	b := New(s)
	p := 0
	want := []string{"中", "👩‍💻", "é", "\t", "Z", "\n", "尾"}
	for _, cluster := range want {
		q := Next(s, p)
		if s[p:q] != cluster || Prev(s, q) != p {
			t.Fatalf("cluster %q at %d:%d", cluster, p, q)
		}
		p = q
	}
	if Width("中\t👩‍💻é", 4) != 7 {
		t.Fatal("cell width")
	}
	p = len("中👩‍💻")
	row, col := b.LSPPosition(p)
	if row != 0 || col != 6 || b.LSPOffset(row, col) != p {
		t.Fatal(row, col, b.LSPOffset(row, col), p)
	}
	if b.LSPOffset(1, 0) != b.LineStart(1) {
		t.Fatal("zero column")
	}
	if Snap(s, len("中")+2) != len("中") {
		t.Fatal("snap inside emoji")
	}
}
func TestInvalidEditsAtomic(t *testing.T) {
	b := New("中abc")
	for _, edits := range [][]Edit{{{1, 2, "x"}}, {{0, 4, "x"}, {3, 5, "y"}}, {{0, 0, "x"}, {0, 0, "z"}}, {{-1, 0, "x"}}, {{0, 30, "x"}}, {{0, 0, string([]byte{0xff})}}} {
		if b.Apply(edits, nil, nil) {
			t.Fatal("accepted invalid edit")
		}
		if b.String() != "中abc" || b.Version != 1 {
			t.Fatal("partial mutation")
		}
	}
}
func BenchmarkEditLargeDocument(b *testing.B) {
	source := strings.Repeat("package demo // 中文👩‍💻\n", 100000)
	buf := New(source)
	p := len(source) / 2
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		buf.Apply([]Edit{{p, p, "x"}}, nil, nil)
		buf.Undo()
	}
}

// Unlike the edit/undo benchmark, this materializes the edited snapshot on every
// iteration, as rendering and full-document language synchronization would.
func BenchmarkEditMaterializedSnapshot(b *testing.B) {
	source := strings.Repeat("package demo // 中文👩‍💻\n", 100000)
	buf := New(source)
	p := len(source) / 2
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		buf.Apply([]Edit{{Start: p, End: p, Text: "x"}}, nil, nil)
		if len(buf.String()) != len(source)+1 {
			b.Fatal("snapshot")
		}
		buf.Undo()
	}
}

func FuzzBufferHistory(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add([]byte{2, 2, 2, 1, 0, 1, 4, 7, 8, 9, 255, 254})
	f.Fuzz(func(t *testing.T, actions []byte) {
		b := New("中👩‍💻\né tail\n")
		states := []string{b.String()}
		at := 0
		for i, action := range actions {
			if i >= 256 {
				break
			}
			switch action % 6 {
			case 0:
				_, ok := b.Undo()
				if ok != (at > 0) {
					t.Fatal("undo availability")
				}
				if ok {
					at--
				}
			case 1:
				_, ok := b.Redo()
				if ok != (at+1 < len(states)) {
					t.Fatal("redo availability")
				}
				if ok {
					at++
				}
			default:
				s := states[at]
				bounds := []int{0}
				g := uniseg.NewGraphemes(s)
				for g.Next() {
					_, end := g.Positions()
					bounds = append(bounds, end)
				}
				// One to four non-overlapping edits form a single transaction,
				// as multiple carets produce.
				count := 1 + int(action/6)%4
				var cuts []int
				for k := range 2 * count {
					cuts = append(cuts, bounds[(int(action)*(k+1)+i*7+k)%len(bounds)])
				}
				sort.Ints(cuts)
				var edits []Edit
				next, prev := "", 0
				for k := 0; k < len(cuts); k += 2 {
					lo, hi := cuts[k], cuts[k+1]
					if len(edits) > 0 && edits[len(edits)-1].Start == lo {
						continue
					}
					insert := []string{"x", "\n", "中", "👩‍💻", "é", ""}[(int(action)+k)%6]
					edits = append(edits, Edit{Start: lo, End: hi, Text: insert})
					next += s[prev:lo] + insert
					prev = hi
				}
				next += s[prev:]
				if !b.Apply(edits, nil, nil) {
					t.Fatal("valid edit rejected")
				}
				states = append(states[:at+1], next)
				at++
			}
			want := states[at]
			if b.String() != want || b.Len() != len(want) {
				t.Fatal("content mismatch")
			}
			lines := strings.Split(want, "\n")
			if b.LineCount() != len(lines) {
				t.Fatal("line count")
			}
			for row, line := range lines {
				if b.Line(row) != line {
					t.Fatal("line content")
				}
			}
			// Read through the pieces, as if the cache had not been rebuilt.
			b.valid = false
			for p := range len(want) {
				if b.ByteAt(p) != want[p] {
					t.Fatal("byte", p)
				}
				q := min(len(want), p+1+int(action)%9)
				if b.Slice(p, q) != want[p:q] {
					t.Fatal("slice", p, q)
				}
			}
			if !b.Equal(want) || b.Equal(want+"x") {
				t.Fatal("equal")
			}
		}
	})
}

// One caret per line, each typing the same character: one transaction with
// `carets` edits per keystroke, as after "select all occurrences".
func benchmarkMultiCursorTyping(b *testing.B, carets, keys int) {
	source := strings.Repeat("hello world line\n", carets)
	b.ReportAllocs()
	for range b.N {
		buf := New(source)
		sels := make([]Selection, carets)
		for i := range sels {
			sels[i] = Selection{i * 17, i * 17}
		}
		for range keys {
			edits := make([]Edit, carets)
			after := make([]Selection, carets)
			for i, s := range sels {
				edits[i] = Edit{s.Head, s.Head, "x"}
				after[i] = Selection{s.Head + i + 1, s.Head + i + 1}
			}
			if !buf.Apply(edits, sels, after) {
				b.Fatal("apply")
			}
			sels = after
		}
		if buf.Len() != len(source)+carets*keys {
			b.Fatal("length")
		}
	}
	b.ReportMetric(float64(b.Elapsed().Microseconds())/1000/float64(b.N*keys), "ms/key")
}
func BenchmarkMultiCursorTyping(b *testing.B) {
	b.Run("carets=1000", func(b *testing.B) { benchmarkMultiCursorTyping(b, 1000, 20) })
	b.Run("carets=5000", func(b *testing.B) { benchmarkMultiCursorTyping(b, 5000, 20) })
}

// A thousand single-caret edits scattered over a 3.4 MB document; the metric is
// the heap retained by the buffer and its undo history afterwards.
func BenchmarkScatteredEditHistory(b *testing.B) {
	source := strings.Repeat("hello world line\n", 200000)
	var retained float64
	for range b.N {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		buf := New(source)
		for k := range 1000 {
			p := (k * 104729) % buf.Len()
			if !buf.Apply([]Edit{{p, p, "y"}}, nil, nil) {
				b.Fatal("apply")
			}
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		retained = (float64(after.HeapAlloc) - float64(before.HeapAlloc)) / (1 << 20)
		runtime.KeepAlive(buf)
	}
	b.ReportMetric(retained, "retained-MB")
}

// The windowed Buffer methods must agree with the whole-string functions at
// every offset, including across blank lines, graphemes and document edges.
func TestWindowedCursorMethodsMatchStringFunctions(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	parts := []string{"a", "_", " ", "\t", "\n", "\n\n\n", "中", "👩‍💻", "é", "é", "(", ".", "word", "   "}
	for range 200 {
		var sb strings.Builder
		for range rng.IntN(40) {
			sb.WriteString(parts[rng.IntN(len(parts))])
		}
		s := sb.String()
		b := New("")
		if s != "" {
			b.Apply([]Edit{{0, 0, s}}, nil, nil) // force piece reads
		}
		for p := 0; p <= len(s); p++ {
			b.valid = false
			if got, want := b.Snap(p), Snap(s, p); got != want {
				t.Fatalf("Snap(%q, %d) = %d, want %d", s, p, got, want)
			}
			if !boundaryOf(s, p) {
				continue
			}
			if got, want := b.Prev(p), Prev(s, p); got != want {
				t.Fatalf("Prev(%q, %d) = %d, want %d", s, p, got, want)
			}
			if got, want := b.Next(p), Next(s, p); got != want {
				t.Fatalf("Next(%q, %d) = %d, want %d", s, p, got, want)
			}
			for _, dir := range []int{-1, 1} {
				if got, want := b.WordMove(p, dir), WordMove(s, p, dir); got != want {
					t.Fatalf("WordMove(%q, %d, %d) = %d, want %d", s, p, dir, got, want)
				}
			}
			gx, gy := b.WordRange(p)
			wx, wy := WordRange(s, p)
			if gx != wx || gy != wy {
				t.Fatalf("WordRange(%q, %d) = %d,%d want %d,%d", s, p, gx, gy, wx, wy)
			}
		}
	}
}
func boundaryOf(s string, p int) bool { return Snap(s, p) == p }

func TestUndoCoalescingInsertBackspaceDeleteAndMultiCursor(t *testing.T) {
	b := New("")
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	// Type "hello world" character by character within merge window.
	// Expect 2 undo steps: "hello " and "world".
	sels := []Selection{{0, 0}}
	for i, ch := range []string{"h", "e", "l", "l", "o", " ", "w", "o", "r", "l", "d"} {
		pos := sels[0].Head
		after := []Selection{{pos + len(ch), pos + len(ch)}}
		opts := ApplyOptions{Coalesce: CoalesceInsert, Now: t0.Add(time.Duration(i) * 50 * time.Millisecond)}
		if !b.ApplyWith([]Edit{{Start: pos, End: pos, Text: ch}}, sels, after, opts) {
			t.Fatalf("insert %q failed", ch)
		}
		// LastEdits must describe only this single edit (for incremental LSP/Tree-sitter).
		if len(b.LastEdits) != 1 || b.LastEdits[0].Text != ch || b.LastEdits[0].Start != pos {
			t.Fatalf("LastEdits corrupted on coalesced insert %q: %+v", ch, b.LastEdits)
		}
		sels = after
	}
	if got := b.String(); got != "hello world" {
		t.Fatalf("got %q, want %q", got, "hello world")
	}
	if b.Version != 12 {
		t.Fatalf("Version = %d, want 12 (incremented every keystroke)", b.Version)
	}
	// First undo removes "world".
	if gotSels, ok := b.Undo(); !ok || b.String() != "hello " || len(gotSels) != 1 || gotSels[0].Head != 6 {
		t.Fatalf("after 1st undo: ok=%v text=%q sels=%+v", ok, b.String(), gotSels)
	}
	// Second undo removes "hello ".
	if gotSels, ok := b.Undo(); !ok || b.String() != "" || len(gotSels) != 1 || gotSels[0].Head != 0 {
		t.Fatalf("after 2nd undo: ok=%v text=%q sels=%+v", ok, b.String(), gotSels)
	}
	if _, ok := b.Undo(); ok {
		t.Fatal("expected no more undo steps")
	}
	// Redo restores both groups cleanly.
	if _, ok := b.Redo(); !ok || b.String() != "hello " {
		t.Fatalf("1st redo: %q", b.String())
	}
	if _, ok := b.Redo(); !ok || b.String() != "hello world" {
		t.Fatalf("2nd redo: %q", b.String())
	}

	// Timeout > 500ms breaks group.
	t1 := t0.Add(2 * time.Second)
	b.ApplyWith([]Edit{{Start: 11, End: 11, Text: "!"}}, []Selection{{11, 11}}, []Selection{{12, 12}}, ApplyOptions{Coalesce: CoalesceInsert, Now: t1})
	b.ApplyWith([]Edit{{Start: 12, End: 12, Text: "?"}}, []Selection{{12, 12}}, []Selection{{13, 13}}, ApplyOptions{Coalesce: CoalesceInsert, Now: t1.Add(600 * time.Millisecond)})
	if _, ok := b.Undo(); !ok || b.String() != "hello world!" {
		t.Fatalf("timeout split failed: %q", b.String())
	}
	if _, ok := b.Undo(); !ok || b.String() != "hello world" {
		t.Fatalf("second timeout undo failed: %q", b.String())
	}

	// Contiguous Backspace coalescing ("world" -> 1 undo step).
	pos := 11
	for i := range 5 {
		before := []Selection{{pos, pos}}
		after := []Selection{{pos - 1, pos - 1}}
		opts := ApplyOptions{Coalesce: CoalesceBackspace, Now: t1.Add(time.Duration(i) * 50 * time.Millisecond)}
		if !b.ApplyWith([]Edit{{Start: pos - 1, End: pos, Text: ""}}, before, after, opts) {
			t.Fatal("backspace failed")
		}
		pos--
	}
	if b.String() != "hello " {
		t.Fatalf("after backspaces: %q", b.String())
	}
	if _, ok := b.Undo(); !ok || b.String() != "hello world" {
		t.Fatalf("undo coalesced backspace: %q", b.String())
	}

	// Contiguous forward Delete coalescing ("hello" -> 1 undo step).
	b.BreakUndoGroup()
	for i := range 5 {
		s := []Selection{{0, 0}}
		opts := ApplyOptions{Coalesce: CoalesceDelete, Now: t1.Add(time.Duration(i) * 50 * time.Millisecond)}
		if !b.ApplyWith([]Edit{{Start: 0, End: 1, Text: ""}}, s, s, opts) {
			t.Fatal("delete failed")
		}
	}
	if b.String() != " world" {
		t.Fatalf("after deletes: %q", b.String())
	}
	if _, ok := b.Undo(); !ok || b.String() != "hello world" {
		t.Fatalf("undo coalesced delete: %q", b.String())
	}

	// Multi-cursor insert + backspace coalescing.
	mb := New("a\nb")
	msels := []Selection{{1, 1}, {3, 3}}
	for i, ch := range []string{"x", "y", "z"} {
		e0 := Edit{Start: msels[0].Head, End: msels[0].Head, Text: ch}
		e1 := Edit{Start: msels[1].Head, End: msels[1].Head, Text: ch}
		after := []Selection{{msels[0].Head + 1, msels[0].Head + 1}, {msels[1].Head + 2, msels[1].Head + 2}}
		if !mb.ApplyWith([]Edit{e0, e1}, msels, after, ApplyOptions{Coalesce: CoalesceInsert, Now: t0.Add(time.Duration(i) * 30 * time.Millisecond)}) {
			t.Fatal("multi-cursor insert failed")
		}
		msels = after
	}
	if mb.String() != "axyz\nbxyz" {
		t.Fatalf("multi-cursor got %q", mb.String())
	}
	if got, ok := mb.Undo(); !ok || mb.String() != "a\nb" || len(got) != 2 || got[0].Head != 1 || got[1].Head != 3 {
		t.Fatalf("multi-cursor undo: ok=%v s=%q sels=%+v", ok, mb.String(), got)
	}
	if got, ok := mb.Redo(); !ok || mb.String() != "axyz\nbxyz" || len(got) != 2 {
		t.Fatalf("multi-cursor redo: ok=%v s=%q sels=%+v", ok, mb.String(), got)
	}
	// Multi-cursor backspace across both lines.
	for i := range 3 {
		e0 := Edit{Start: msels[0].Head - 1, End: msels[0].Head, Text: ""}
		e1 := Edit{Start: msels[1].Head - 1, End: msels[1].Head, Text: ""}
		after := []Selection{{msels[0].Head - 1, msels[0].Head - 1}, {msels[1].Head - 2, msels[1].Head - 2}}
		if !mb.ApplyWith([]Edit{e0, e1}, msels, after, ApplyOptions{Coalesce: CoalesceBackspace, Now: t1.Add(time.Duration(i) * 30 * time.Millisecond)}) {
			t.Fatal("multi-cursor backspace failed")
		}
		msels = after
	}
	if mb.String() != "a\nb" {
		t.Fatalf("after multi-cursor backspace: %q", mb.String())
	}
	if _, ok := mb.Undo(); !ok || mb.String() != "axyz\nbxyz" {
		t.Fatalf("undo multi-cursor backspace: %q", mb.String())
	}
}

func FuzzCoalescedUndoHistory(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 0, 1, 6, 7, 8, 9, 10})
	f.Add([]byte{3, 3, 3, 4, 4, 0, 1, 5, 2, 2, 0, 0})
	f.Fuzz(func(t *testing.T, actions []byte) {
		b := New("ab\ncd\n中👩‍💻")
		sels := []Selection{{0, 0}}
		now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
		// Replay ground truth directly on a plain string using b.LastEdits.
		cur := b.String()
		// Keep a mark anchored in b.Marks() to verify it never panics or goes out of bounds.
		markID := b.Marks().Add(Mark{Namespace: "fuzz", Start: 0, End: b.Len(), EndRightGravity: true})

		for i, act := range actions {
			if i >= 200 {
				break
			}
			now = now.Add(time.Duration(int(act%7)*100) * time.Millisecond)
			switch act % 8 {
			case 0:
				if restored, ok := b.Undo(); ok {
					cur = applyEditsToString(cur, b.LastEdits)
					sels = restored
				}
			case 1:
				if restored, ok := b.Redo(); ok {
					cur = applyEditsToString(cur, b.LastEdits)
					sels = restored
				}
			case 2:
				b.BreakUndoGroup()
			case 3, 4: // Coalesced insert at current caret
				ch := []string{"a", "b", " ", "中", "👩‍💻", "\n", "."}[int(act/8)%7]
				p := b.Snap(min(sels[0].Head, b.Len()))
				before := []Selection{{p, p}}
				after := []Selection{{p + len(ch), p + len(ch)}}
				if b.ApplyWith([]Edit{{Start: p, End: p, Text: ch}}, before, after, ApplyOptions{Coalesce: CoalesceInsert, Now: now}) {
					cur = applyEditsToString(cur, b.LastEdits)
					sels = after
				}
			case 5: // Coalesced backspace at current caret
				p := b.Snap(min(sels[0].Head, b.Len()))
				q := b.Prev(p)
				if q < p {
					before := []Selection{{p, p}}
					after := []Selection{{q, q}}
					if b.ApplyWith([]Edit{{Start: q, End: p, Text: ""}}, before, after, ApplyOptions{Coalesce: CoalesceBackspace, Now: now}) {
						cur = applyEditsToString(cur, b.LastEdits)
						sels = after
					}
				}
			case 6: // Coalesced forward delete at current caret
				p := b.Snap(min(sels[0].Head, b.Len()))
				q := b.Next(p)
				if q > p {
					before := []Selection{{p, p}}
					after := []Selection{{p, p}}
					if b.ApplyWith([]Edit{{Start: p, End: q, Text: ""}}, before, after, ApplyOptions{Coalesce: CoalesceDelete, Now: now}) {
						cur = applyEditsToString(cur, b.LastEdits)
						sels = after
					}
				}
			case 7: // Move caret somewhere valid & break group
				p := b.Snap(int(act) * 3 % (b.Len() + 1))
				sels = []Selection{{p, p}}
				b.BreakUndoGroup()
			}
			if b.String() != cur {
				t.Fatalf("step %d: buffer=%q != groundTruth=%q", i, b.String(), cur)
			}
			if m, ok := b.Marks().Get(markID); ok {
				if m.Start < 0 || m.End < m.Start || m.End > b.Len() {
					t.Fatalf("step %d: mark out of bounds %+v len=%d", i, m, b.Len())
				}
			}
		}
		// Unwind all undo steps and verify every single step agrees with LastEdits replay.
		for {
			if _, ok := b.Undo(); !ok {
				break
			}
			cur = applyEditsToString(cur, b.LastEdits)
			if b.String() != cur {
				t.Fatalf("unwind undo mismatch: buffer=%q != groundTruth=%q", b.String(), cur)
			}
		}
		if cur != "ab\ncd\n中👩‍💻" {
			t.Fatalf("full undo did not restore original: got %q", cur)
		}
	})
}

func applyEditsToString(s string, edits []Edit) string {
	var sb strings.Builder
	at := 0
	for _, e := range edits {
		sb.WriteString(s[at:e.Start])
		sb.WriteString(e.Text)
		at = e.End
	}
	sb.WriteString(s[at:])
	return sb.String()
}

func TestApplyMergeIntoPreviousUndoRedo(t *testing.T) {
	t.Run("preceding_insert_merges_atomically", func(t *testing.T) {
		orig := "package main\n\nBuf"
		b := New(orig)
		if !b.Apply([]Edit{{Start: 14, End: 17, Text: "Buffer"}}, []Selection{{17, 17}}, []Selection{{20, 20}}) {
			t.Fatal("primary apply failed")
		}
		imp := "import \"bytes\"\n"
		if !b.ApplyMergeIntoPrevious([]Edit{{Start: 13, End: 13, Text: imp}}, []Selection{{20, 20}}, []Selection{{20 + len(imp), 20 + len(imp)}}) {
			t.Fatal("merged apply failed")
		}
		wantMerged := "package main\nimport \"bytes\"\n\nBuffer"
		if b.String() != wantMerged {
			t.Fatalf("after merged apply = %q, want %q", b.String(), wantMerged)
		}
		if len(b.LastEdits) != 1 || b.LastEdits[0].Text != imp {
			t.Fatalf("LastEdits must describe only incremental batch, got %+v", b.LastEdits)
		}

		// Single Undo must revert BOTH import and Buffer back to orig.
		sel, ok := b.Undo()
		if !ok || b.String() != orig || len(sel) != 1 || sel[0].Head != 17 {
			t.Fatalf("single Undo got ok=%v text=%q sel=%+v, want text=%q head=17", ok, b.String(), sel, orig)
		}
		if b.CanUndo() {
			t.Fatal("expected single merged undo step, but more undo history remains")
		}

		// Single Redo must restore BOTH Buffer and import.
		sel, ok = b.Redo()
		if !ok || b.String() != wantMerged || len(sel) != 1 || sel[0].Head != 20+len(imp) {
			t.Fatalf("single Redo got ok=%v text=%q sel=%+v, want text=%q head=%d", ok, b.String(), sel, wantMerged, 20+len(imp))
		}
	})

	t.Run("trailing_edit_and_before_edit_merge_atomically", func(t *testing.T) {
		orig := "package main\n\nobj.a // tail"
		b := New(orig)
		if !b.Apply([]Edit{{Start: 18, End: 19, Text: "alpha"}}, []Selection{{19, 19}}, []Selection{{23, 23}}) {
			t.Fatal("primary apply failed")
		}
		if !b.ApplyMergeIntoPrevious([]Edit{
			{Start: 13, End: 13, Text: "import \"a\"\n"},
			{Start: 24, End: 31, Text: "// ok"},
		}, []Selection{{23, 23}}, []Selection{{34, 34}}) {
			t.Fatal("merged apply failed")
		}
		want := "package main\nimport \"a\"\n\nobj.alpha // ok"
		if b.String() != want {
			t.Fatalf("merged text = %q, want %q", b.String(), want)
		}
		if _, ok := b.Undo(); !ok || b.String() != orig {
			t.Fatalf("Undo = %q, want %q", b.String(), orig)
		}
		if _, ok := b.Redo(); !ok || b.String() != want {
			t.Fatalf("Redo = %q, want %q", b.String(), want)
		}
	})

	t.Run("overlapping_edit_falls_back_to_separate_transaction", func(t *testing.T) {
		b := New("hello")
		if !b.Apply([]Edit{{Start: 0, End: 5, Text: "world"}}, []Selection{{5, 5}}, []Selection{{5, 5}}) {
			t.Fatal("primary apply failed")
		}
		if !b.ApplyMergeIntoPrevious([]Edit{{Start: 2, End: 4, Text: "XX"}}, []Selection{{5, 5}}, []Selection{{5, 5}}) {
			t.Fatal("overlapping fallback apply failed")
		}
		if b.String() != "woXXd" {
			t.Fatalf("got %q, want woXXd", b.String())
		}
		if _, ok := b.Undo(); !ok || b.String() != "world" {
			t.Fatalf("first Undo should revert only overlapping edit, got %q", b.String())
		}
		if _, ok := b.Undo(); !ok || b.String() != "hello" {
			t.Fatalf("second Undo should revert primary edit, got %q", b.String())
		}
	})
}

func BenchmarkLongLinePrevAndWordRange(b *testing.B) {
	ascii := strings.Repeat("identifier_name ", 6400) + "targetWord"
	uni := strings.Repeat("中文标识符😀 ", 6400) + "目标词"
	for _, tc := range []struct {
		name string
		src  string
	}{
		{"ASCII_100KB", ascii},
		{"Unicode_100KB", uni},
	} {
		b.Run(tc.name, func(b *testing.B) {
			buf := New(tc.src)
			pos := buf.Len() - 2
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				p := buf.Prev(pos)
				_, _ = buf.WordRange(p)
			}
		})
	}
}
