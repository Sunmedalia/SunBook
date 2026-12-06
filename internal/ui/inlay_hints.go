package ui

import (
	"context"
	"strings"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

const (
	inlayHintDebounce       = 250 * time.Millisecond
	inlayHintViewportMargin = 50
	maxInlayHintLabelWidth  = 32
	inlayHintNamespace      = "lsp.inlay"
)

type inlayHintDocState struct {
	client     *lsp.Client
	buffer     *text.Buffer
	version    int
	startLine  int
	endLine    int
	reqStart   int
	reqEnd     int
	covered    bool
	due        time.Time
	seq        uint64
	cancel     context.CancelFunc
	forceFetch bool
}

func (a *App) ensureInlayHintMap() map[*editor.Document]*inlayHintDocState {
	if a.inlayHints == nil {
		a.inlayHints = make(map[*editor.Document]*inlayHintDocState)
	}
	return a.inlayHints
}

func (a *App) toggleInlayHints() {
	next := !a.inlayHintsEnabled()
	a.inlayHintsDisabled = !next
	a.cfg.InlayHints = config.BoolPtr(next)
	if !next {
		for _, d := range a.docs {
			a.clearInlayHints(d)
		}
	} else {
		a.refreshAllInlayHints()
	}
	a.invalidate()
	state := "off"
	if next {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveInlayHints(a.cfg.FilePath, next); err != nil {
			a.notify("Inlay Hints " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Inlay Hints: " + state)
}

func (a *App) clearInlayHints(d *editor.Document) {
	if d == nil {
		return
	}
	if d.Buffer != nil && d.Buffer.Marks().HasMarks() {
		d.Buffer.Marks().ClearNamespace(inlayHintNamespace)
	}
	if a.inlayHints != nil {
		if st := a.inlayHints[d]; st != nil {
			if st.cancel != nil {
				st.cancel()
			}
			delete(a.inlayHints, d)
		}
	}
}

func (a *App) refreshAllInlayHints() {
	if !a.inlayHintsEnabled() {
		return
	}
	for _, d := range a.docs {
		if c := a.opened[d]; c != nil && c.Supports("inlayHintProvider") {
			a.scheduleInlayHints(d, -1, -1, true, true)
		}
	}
}

func (a *App) onInlayHintsViewport(d *editor.Document, segs []lineRange) {
	if d == nil || d.Buffer == nil || len(segs) == 0 || !a.inlayHintsEnabled() {
		return
	}
	c := a.opened[d]
	if c == nil || !c.Supports("inlayHintProvider") {
		return
	}
	minLine := segs[0].start
	maxLine := segs[len(segs)-1].end
	st := a.inlayHints[d]
	if st != nil && st.covered && st.client == c && st.buffer == d.Buffer && st.version == d.Buffer.Version &&
		!st.forceFetch && minLine >= st.startLine && maxLine <= st.endLine {
		return
	}
	immediate := st == nil || !st.covered || st.client != c
	a.scheduleInlayHints(d, minLine, maxLine, immediate, false)
}

func (a *App) scheduleInlayHints(d *editor.Document, minLine, maxLine int, immediate, force bool) {
	if d == nil || d.Buffer == nil || d.Path == "" || !a.inlayHintsEnabled() {
		return
	}
	c := a.opened[d]
	if c == nil || !c.Supports("inlayHintProvider") {
		return
	}
	m := a.ensureInlayHintMap()
	st := m[d]
	if st == nil {
		st = &inlayHintDocState{}
		m[d] = st
	}
	if minLine < 0 || maxLine < minLine {
		minLine, maxLine = a.visibleLineBoundsForDoc(d)
	}
	lineCount := max(1, d.Buffer.LineCount())
	reqStart := max(0, minLine-inlayHintViewportMargin)
	reqEnd := min(lineCount-1, maxLine+inlayHintViewportMargin)
	st.reqStart = reqStart
	st.reqEnd = reqEnd
	if force {
		st.forceFetch = true
	}
	if immediate {
		st.due = time.Now()
	} else {
		st.due = time.Now().Add(inlayHintDebounce)
	}
}

func (a *App) visibleLineBoundsForDoc(d *editor.Document) (int, int) {
	if d == nil || d.Buffer == nil {
		return 0, 0
	}
	lineCount := max(1, d.Buffer.LineCount())
	minLine, maxLine := -1, -1
	for _, p := range a.visiblePanes() {
		if p.Kind != paneEditor || p.ActiveDoc != d {
			continue
		}
		v := p.activeView()
		if v == nil {
			continue
		}
		h := max(1, p.BodyRect.H)
		if h <= 1 {
			h = 40
		}
		lo := max(0, min(v.Top, lineCount-1))
		hi := min(lineCount-1, lo+h)
		if len(p.EditorRows) > 0 {
			lo = p.EditorRows[0].LogicalRow
			hi = p.EditorRows[len(p.EditorRows)-1].LogicalRow
		}
		if minLine < 0 || lo < minLine {
			minLine = lo
		}
		if hi > maxLine {
			maxLine = hi
		}
	}
	if minLine < 0 {
		return 0, min(lineCount-1, 60)
	}
	return minLine, maxLine
}

func (a *App) nextInlayHintsWake(now time.Time) time.Time {
	var due time.Time
	for _, st := range a.inlayHints {
		if st == nil || st.due.IsZero() {
			continue
		}
		if due.IsZero() || st.due.Before(due) {
			due = st.due
		}
	}
	return due
}

func (a *App) runScheduledInlayHints(now time.Time) {
	if len(a.inlayHints) == 0 || !a.inlayHintsEnabled() {
		return
	}
	for d, st := range a.inlayHints {
		if st == nil || st.due.IsZero() || now.Before(st.due) {
			continue
		}
		st.due = zeroTime
		if !a.hasOpenDoc(d) {
			a.clearInlayHints(d)
			continue
		}
		a.fetchInlayHints(d, st)
	}
}

func (a *App) fetchInlayHints(d *editor.Document, st *inlayHintDocState) {
	if d == nil || d.Buffer == nil || d.Path == "" || !a.inlayHintsEnabled() {
		return
	}
	c := a.opened[d]
	if c == nil || !c.Supports("inlayHintProvider") {
		return
	}
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
	reqCtx, cancel := context.WithTimeout(a.ctx, 4*time.Second)
	st.cancel = cancel
	st.seq++
	seq := st.seq
	st.forceFetch = false

	buf := d.Buffer
	version := buf.Version
	startLine := st.reqStart
	endLine := st.reqEnd
	path := d.Path

	c.InlayHints(reqCtx, path, startLine, endLine, func(hints []lsp.InlayHint, err error) {
		cancel()
		a.postQuiet(func() {
			cur := a.inlayHints[d]
			if cur != st || cur.seq != seq {
				return
			}
			cur.cancel = nil
			if err != nil || !a.hasOpenDoc(d) || !a.inlayHintsEnabled() {
				return
			}
			if a.opened[d] != c || d.Buffer != buf || d.Buffer.Version != version {
				// Document moved on while request was in flight; re-schedule gently.
				a.scheduleInlayHints(d, -1, -1, false, true)
				return
			}
			marks := buildInlayHintMarks(buf, hints)
			buf.Marks().ReplaceNamespace(inlayHintNamespace, marks)
			cur.client = c
			cur.buffer = buf
			cur.version = version
			cur.startLine = startLine
			cur.endLine = endLine
			cur.covered = true
			a.invalidate()
		})
	})
}

func buildInlayHintMarks(b *text.Buffer, hints []lsp.InlayHint) []text.Mark {
	if b == nil || len(hints) == 0 {
		return nil
	}
	marks := make([]text.Mark, 0, len(hints))
	for _, h := range hints {
		label := strings.ReplaceAll(strings.ReplaceAll(h.Label, "\r", ""), "\n", " ")
		if strings.TrimSpace(label) == "" {
			continue
		}
		label = fitLabel(label, maxInlayHintLabelWidth)
		off := lsp.Offset(b, h.Position)
		if off < 0 {
			off = 0
		}
		if off > b.Len() {
			off = b.Len()
		}
		marks = append(marks, text.Mark{
			Namespace:       inlayHintNamespace,
			Start:           off,
			End:             off,
			RightGravity:    true,
			EndRightGravity: true,
			Data: editor.InlineVirtual{
				Text:         label,
				Kind:         editor.InlineVirtualInlayHint,
				HintKind:     h.Kind,
				PaddingLeft:  h.PaddingLeft,
				PaddingRight: h.PaddingRight,
			},
		})
	}
	return marks
}
