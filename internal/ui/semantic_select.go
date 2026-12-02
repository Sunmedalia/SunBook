package ui

import (
	"sunbook/internal/editor"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

const maxFallbackBracketScanWindow = 32 * 1024

type semanticSelectionState struct {
	Doc     *editor.Document
	Version int
	Stack   [][]text.Selection
	Last    []text.Selection
}

func cloneSelections(sels []text.Selection) []text.Selection {
	if len(sels) == 0 {
		return nil
	}
	out := make([]text.Selection, len(sels))
	copy(out, sels)
	return out
}

func sameSelections(a, b []text.Selection) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (a *App) syntaxDocForSelection(d *editor.Document) (*syntax.Document, func()) {
	noop := func() {}
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 || !syntax.Supported(d.Path) || d.Buffer.Len() > syntax.MaxFileBytes {
		return nil, noop
	}
	if st := a.syntaxDocs[d]; st != nil && st.doc != nil && !st.needsFull && len(st.pendingEdits) == 0 && st.buffer == d.Buffer && st.path == d.Path {
		return st.doc, noop
	}
	if d.Buffer.Len() <= 1024*1024 {
		doc := syntax.Open(d.Path, []byte(d.Buffer.String()))
		if doc != nil {
			return doc, doc.Close
		}
	}
	return nil, noop
}

func (a *App) expandSelection() {
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return
	}
	d := v.Doc
	b := d.Buffer
	if b.Len() == 0 {
		return
	}
	if a.semanticSel.Doc != d || a.semanticSel.Version != b.Version || !sameSelections(a.semanticSel.Last, v.Selections) {
		a.semanticSel = semanticSelectionState{Doc: d, Version: b.Version}
	}
	sdoc, release := a.syntaxDocForSelection(d)
	defer release()

	prev := cloneSelections(v.Selections)
	next := make([]text.Selection, len(v.Selections))
	changed := false
	for i, sel := range v.Selections {
		lo, hi := sel.Range()
		var nLo, nHi int
		var ok bool
		if sdoc != nil {
			if ranges := sdoc.EnclosingRanges(lo, hi); len(ranges) > 0 {
				nLo = b.Snap(ranges[0].Start)
				nHi = b.Snap(ranges[0].End)
				ok = nLo < lo || nHi > hi
			} else if lo > 0 || hi < b.Len() {
				nLo, nHi, ok = 0, b.Len(), true
			}
		} else {
			nLo, nHi, ok = fallbackExpandRange(b, lo, hi)
		}
		if ok && (nLo < lo || nHi > hi) {
			next[i] = text.Selection{Anchor: nLo, Head: nHi}
			changed = true
		} else {
			next[i] = sel
		}
	}
	if !changed {
		return
	}
	a.semanticSel.Stack = append(a.semanticSel.Stack, prev)
	v.Selections = text.NormalizeSelections(next)
	a.semanticSel.Last = cloneSelections(v.Selections)
	a.invalidate()
}

func (a *App) shrinkSelection() {
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return
	}
	d := v.Doc
	b := d.Buffer
	if a.semanticSel.Doc == d && a.semanticSel.Version == b.Version && sameSelections(a.semanticSel.Last, v.Selections) && len(a.semanticSel.Stack) > 0 {
		top := a.semanticSel.Stack[len(a.semanticSel.Stack)-1]
		a.semanticSel.Stack = a.semanticSel.Stack[:len(a.semanticSel.Stack)-1]
		v.Selections = cloneSelections(top)
		a.semanticSel.Last = cloneSelections(v.Selections)
		a.invalidate()
		return
	}
	// No expand history: shrink a manually created selection via AST child or delimiter/collapse.
	sdoc, release := a.syntaxDocForSelection(d)
	defer release()
	changed := false
	next := cloneSelections(v.Selections)
	for i, sel := range next {
		lo, hi := sel.Range()
		if lo == hi {
			continue
		}
		if sdoc != nil {
			if inner, ok := sdoc.InnerRange(lo, hi); ok {
				s, e := b.Snap(inner.Start), b.Snap(inner.End)
				if s >= lo && e <= hi && (s > lo || e < hi) && e > s {
					next[i] = text.Selection{Anchor: s, Head: e}
					changed = true
					continue
				}
			}
		}
		if hi-lo >= 2 && isMatchingDelimiter(b.ByteAt(lo), b.ByteAt(hi-1)) {
			next[i] = text.Selection{Anchor: b.Snap(lo + 1), Head: b.Snap(hi - 1)}
			changed = true
			continue
		}
		next[i] = text.Selection{Anchor: lo, Head: lo}
		changed = true
	}
	if changed {
		v.Selections = next
		a.semanticSel = semanticSelectionState{Doc: d, Version: b.Version, Last: cloneSelections(v.Selections)}
		a.invalidate()
	}
}

func isMatchingDelimiter(open, close byte) bool {
	return (open == '(' && close == ')') ||
		(open == '[' && close == ']') ||
		(open == '{' && close == '}') ||
		(open == '"' && close == '"') ||
		(open == '\'' && close == '\'') ||
		(open == '`' && close == '`')
}

// fallbackExpandRange computes the tightest enclosing word, bracket/quote pair,
// line, or document span when no Tree-sitter AST is available.
func fallbackExpandRange(b *text.Buffer, lo, hi int) (int, int, bool) {
	n := b.Len()
	if n == 0 {
		return lo, hi, false
	}
	bestLo, bestHi := -1, -1
	offer := func(cLo, cHi int) {
		cLo = b.Snap(max(0, min(cLo, n)))
		cHi = b.Snap(max(0, min(cHi, n)))
		if cHi <= cLo || cLo > lo || cHi < hi {
			return
		}
		if cLo == lo && cHi == hi {
			return
		}
		if bestLo < 0 || (cHi-cLo) < (bestHi-bestLo) || ((cHi-cLo) == (bestHi-bestLo) && cLo > bestLo) {
			bestLo, bestHi = cLo, cHi
		}
	}

	// 1. Word at cursor / enclosing partial word.
	if lo == hi {
		wLo, wHi := b.WordRange(lo)
		if wHi > wLo {
			offer(wLo, wHi)
		} else if lo > 0 {
			wLo, wHi = b.WordRange(b.Prev(lo))
			if wHi > wLo && wHi >= lo {
				offer(wLo, wHi)
			}
		}
	} else {
		wLo, wHi := b.WordRange(lo)
		if wLo <= lo && wHi >= hi {
			offer(wLo, wHi)
		}
	}

	// 2. Enclosing bracket pairs within a bounded window around [lo, hi).
	winStart := max(0, lo-maxFallbackBracketScanWindow)
	winEnd := min(n, hi+maxFallbackBracketScanWindow)
	slice := b.Slice(winStart, winEnd)
	relLo, relHi := lo-winStart, hi-winStart
	for _, rng := range enclosingBracketRanges(slice, relLo, relHi) {
		offer(winStart+rng.Start, winStart+rng.End)
	}

	// 3. Single-line quotes enclosing [lo, hi).
	startRow, _ := b.Position(lo)
	endRow, _ := b.Position(hi)
	if hi > lo && hi == b.LineStart(endRow) && endRow > startRow {
		endRow--
	}
	if startRow == endRow {
		lineStart := b.LineStart(startRow)
		line := b.Line(startRow)
		for _, rng := range enclosingQuoteRanges(line, lo-lineStart, hi-lineStart) {
			offer(lineStart+rng.Start, lineStart+rng.End)
		}
		// Trimmed line (excluding leading/trailing spaces and tabs).
		trimStart, trimEnd := 0, len(line)
		for trimStart < trimEnd && (line[trimStart] == ' ' || line[trimStart] == '\t') {
			trimStart++
		}
		for trimEnd > trimStart && (line[trimEnd-1] == ' ' || line[trimEnd-1] == '\t') {
			trimEnd--
		}
		if trimEnd > trimStart {
			offer(lineStart+trimStart, lineStart+trimEnd)
		}
	}

	// 4. Full line(s), then with trailing newline, then full document.
	lStart := b.LineStart(startRow)
	lEnd := b.LineEnd(endRow)
	offer(lStart, lEnd)
	if lEnd < n {
		offer(lStart, lEnd+1)
	}
	offer(0, n)

	if bestLo < 0 {
		return lo, hi, false
	}
	return bestLo, bestHi, true
}

func enclosingBracketRanges(s string, lo, hi int) []syntax.ByteRange {
	type openEntry struct {
		ch  byte
		pos int
	}
	var stack []openEntry
	var out []syntax.ByteRange
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '(', '[', '{':
			stack = append(stack, openEntry{ch: c, pos: i})
		case ')', ']', '}':
			want := byte('(')
			if c == ']' {
				want = '['
			} else if c == '}' {
				want = '{'
			}
			for k := len(stack) - 1; k >= 0; k-- {
				if stack[k].ch == want {
					openPos := stack[k].pos
					stack = stack[:k]
					if openPos <= lo && hi <= i+1 {
						if openPos+1 <= lo && hi <= i && openPos+1 < i {
							out = append(out, syntax.ByteRange{Start: openPos + 1, End: i})
						}
						out = append(out, syntax.ByteRange{Start: openPos, End: i + 1})
					}
					break
				}
			}
		}
	}
	return out
}

func enclosingQuoteRanges(line string, lo, hi int) []syntax.ByteRange {
	var out []syntax.ByteRange
	for _, quote := range []byte{'"', '\'', '`'} {
		open := -1
		for i := 0; i < len(line); i++ {
			if line[i] == '\\' && quote != '`' {
				i++
				continue
			}
			if line[i] != quote {
				continue
			}
			if open < 0 {
				open = i
			} else {
				if open <= lo && hi <= i+1 {
					if open+1 <= lo && hi <= i && open+1 < i {
						out = append(out, syntax.ByteRange{Start: open + 1, End: i})
					}
					out = append(out, syntax.ByteRange{Start: open, End: i + 1})
				}
				open = -1
			}
		}
	}
	return out
}
