package ui

import (
	"time"

	"sunbook/internal/editor"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

const (
	highlightViewportMarginLines  = 200
	highlightDefaultViewportLines = 40
)

// lineByteEnd returns the exclusive UTF-8 byte offset immediately after row's
// content (including its trailing newline when row is not the last line).
func lineByteEnd(b *text.Buffer, row int) int {
	if b == nil || b.Len() == 0 {
		return 0
	}
	lineCount := b.LineCount()
	if row < 0 {
		row = 0
	}
	if row+1 < lineCount {
		return b.LineStart(row + 1)
	}
	return b.Len()
}

// visibleLogicalLineRange returns the first and last logical line indices that
// can appear in a viewport of height rows starting at v.Top, accounting for
// collapsed folds. When word wrap is enabled this is a tight superset of the
// displayed logical lines because each logical line occupies at least one row.
func visibleLogicalLineRange(b *text.Buffer, v *editor.View, height int) (int, int) {
	lineCount := b.LineCount()
	if lineCount <= 0 {
		return 0, 0
	}
	if height <= 0 {
		height = highlightDefaultViewportLines
	}
	top := 0
	if v != nil {
		top = v.Top
	}
	if top < 0 {
		top = 0
	}
	if top >= lineCount {
		top = lineCount - 1
	}
	if v == nil || len(v.Folds.Folds) == 0 {
		return top, min(lineCount-1, top+height-1)
	}
	first := v.Folds.NextVisibleLine(top, lineCount)
	last := first
	for shown := 1; shown < height && last+1 < lineCount; shown++ {
		next := v.Folds.NextVisibleLine(last+1, lineCount)
		if next <= last {
			break
		}
		last = next
	}
	return first, last
}

func (a *App) defaultHighlightViewportHeight() int {
	if a.screen != nil {
		_, sh := a.screen.Size()
		if sh > 0 {
			return max(24, sh)
		}
	}
	return highlightDefaultViewportLines
}

// highlightVisibleRange returns the unpadded byte union [start, end) across all
// currently visible editor panes displaying d. Must run on the UI thread.
func (a *App) highlightVisibleRange(d *editor.Document) (int, int, bool) {
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 {
		return 0, 0, false
	}
	b := d.Buffer
	found := false
	minLine, maxLine := 0, 0
	for _, p := range a.visiblePanes() {
		if p.Kind != paneEditor || p.ActiveDoc != d || p.BodyRect.H <= 0 {
			continue
		}
		v := p.activeView()
		first, last := visibleLogicalLineRange(b, v, p.BodyRect.H)
		if !found {
			minLine, maxLine = first, last
			found = true
		} else {
			minLine = min(minLine, first)
			maxLine = max(maxLine, last)
		}
	}
	if !found {
		return 0, 0, false
	}
	return b.LineStart(minLine), lineByteEnd(b, maxLine), true
}

// highlightViewportRange computes the padded UTF-8 byte range [start, end) to
// query for Tree-sitter syntax highlighting across all views displaying d.
// Must run on the UI thread before launching a background highlight worker.
func (a *App) highlightViewportRange(d *editor.Document) (int, int) {
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 {
		return 0, 0
	}
	b := d.Buffer
	lineCount := b.LineCount()
	fallbackH := a.defaultHighlightViewportHeight()

	found := false
	minLine, maxLine := 0, 0
	includeView := func(v *editor.View, height int) {
		if height <= 0 {
			height = fallbackH
		}
		first, last := visibleLogicalLineRange(b, v, height)
		margin := max(highlightViewportMarginLines, height)
		lo := max(0, first-margin)
		hi := min(lineCount-1, last+margin)
		if !found {
			minLine, maxLine = lo, hi
			found = true
		} else {
			minLine = min(minLine, lo)
			maxLine = max(maxLine, hi)
		}
	}

	// Prefer all currently visible editor panes showing d.
	for _, p := range a.visiblePanes() {
		if p.Kind != paneEditor || p.ActiveDoc != d {
			continue
		}
		includeView(p.activeView(), p.BodyRect.H)
	}
	// Fall back to any non-hidden editor pane with d active (e.g. before first layout).
	if !found {
		for _, p := range a.editorPanes() {
			if p.ActiveDoc == d {
				includeView(p.activeView(), p.BodyRect.H)
			}
		}
	}
	// Fall back to cached views of d (e.g. background tab).
	if !found {
		for _, p := range a.editorPanes() {
			if v := p.ViewCache[d]; v != nil {
				includeView(v, p.BodyRect.H)
			}
		}
	}
	// Last resort: top of buffer plus margin.
	if !found {
		includeView(nil, fallbackH)
	}
	return b.LineStart(minLine), lineByteEnd(b, maxLine)
}

func (a *App) isDocumentOpen(d *editor.Document) bool {
	if d == nil {
		return false
	}
	for _, open := range a.docs {
		if open == d {
			return true
		}
	}
	return false
}

// highlightViewportNeedsRequery reports whether any visible viewport of d
// extends outside the cached highlight coverage for d's current buffer.
func (a *App) highlightViewportNeedsRequery(d *editor.Document) bool {
	visStart, visEnd, ok := a.highlightVisibleRange(d)
	if !ok || visEnd <= visStart {
		return false
	}
	hl, exists := a.highlight[d]
	if !exists || hl.Version != d.Buffer.Version {
		return false
	}
	return visStart < hl.Start || visEnd > hl.End
}

// ensureHighlightViewport schedules a query-only background highlight refresh
// when scrolling, jumping, folding, or resizing moves a visible range outside
// the cached Tree-sitter highlight coverage while the document version is unchanged.
func (a *App) ensureHighlightViewport(d *editor.Document, visStart, visEnd int) {
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 || visEnd <= visStart {
		return
	}
	if !syntax.Supported(d.Path) || d.Buffer.Len() > syntax.MaxFileBytes {
		return
	}
	st := a.syntaxDocs[d]
	if st == nil || st.closed {
		return
	}
	hl, ok := a.highlight[d]
	if !ok || hl.Version != d.Buffer.Version {
		return
	}
	if visStart >= hl.Start && visEnd <= hl.End {
		return
	}
	// Do not bypass pending document edits/reloads or path changes; those run
	// through the regular parse/incremental highlight path.
	if d.Buffer != st.buffer || d.Path != st.path || st.needsFull || len(st.pendingEdits) > 0 {
		return
	}
	if a.highlightRunning[d] {
		// Worker currently owns st.doc; follow up once it finishes.
		st.rangePending = true
		return
	}
	if st.doc == nil || st.docBuffer != d.Buffer || st.docVersion != d.Buffer.Version {
		return
	}
	if a.highlightDue[d].IsZero() {
		a.highlightDue[d] = time.Now()
	}
}
