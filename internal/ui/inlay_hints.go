package ui

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

const (
	inlayHintDebounce       = 250 * time.Millisecond
	inlayHintRetryBaseDelay = 500 * time.Millisecond
	inlayHintRetryMaxCount  = 3
	inlayHintViewportMargin = 50
	maxInlayHintLabelWidth  = 32
	inlayHintNamespace      = "lsp.inlay"
)

type inlayHintDocState struct {
	client          *lsp.Client
	buffer          *text.Buffer
	version         int
	startLine       int
	endLine         int
	coveredRanges   []lineRange
	pendingRanges   []lineRange
	failedRanges    []lineRange
	exhaustedRanges []lineRange
	desiredRanges   []lineRange
	reqStart        int
	reqEnd          int
	reqRanges       []lineRange
	frameRanges     []lineRange
	lastDrawFrame   uint64
	covered         bool
	due             time.Time
	seq             uint64
	inFlight        int
	retryCount      int
	cancel          context.CancelFunc
	forceFetch      bool
}

func mergeLineRanges(ranges []lineRange) []lineRange {
	if len(ranges) == 0 {
		return nil
	}
	out := make([]lineRange, 0, len(ranges))
	for _, r := range ranges {
		if r.end < r.start {
			continue
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].start != out[j].start {
			return out[i].start < out[j].start
		}
		return out[i].end < out[j].end
	})
	merged := out[:1]
	for _, r := range out[1:] {
		last := &merged[len(merged)-1]
		if r.start <= last.end+1 {
			if r.end > last.end {
				last.end = r.end
			}
		} else {
			merged = append(merged, r)
		}
	}
	return merged
}

func padAndMergeLineRanges(ranges []lineRange, lineCount, margin int) []lineRange {
	if len(ranges) == 0 {
		return nil
	}
	if lineCount <= 0 {
		lineCount = 1
	}
	padded := make([]lineRange, 0, len(ranges))
	for _, r := range ranges {
		if r.end < r.start {
			continue
		}
		s := max(0, r.start-margin)
		e := min(lineCount-1, r.end+margin)
		if s > e {
			s = e
		}
		padded = append(padded, lineRange{start: s, end: e})
	}
	return mergeLineRanges(padded)
}

func lineRangesContain(covered []lineRange, r lineRange) bool {
	if r.end < r.start {
		return true
	}
	i := sort.Search(len(covered), func(i int) bool { return covered[i].end >= r.start })
	return i < len(covered) && covered[i].start <= r.start && r.end <= covered[i].end
}

func lineRangesContainAll(covered, needed []lineRange) bool {
	for _, r := range needed {
		if !lineRangesContain(covered, r) {
			return false
		}
	}
	return true
}

func lineRangesBounds(ranges []lineRange) (int, int) {
	if len(ranges) == 0 {
		return 0, 0
	}
	return ranges[0].start, ranges[len(ranges)-1].end
}

func intersectLineRanges(a, b []lineRange) []lineRange {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	var out []lineRange
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		s := max(a[i].start, b[j].start)
		e := min(a[i].end, b[j].end)
		if s <= e {
			out = append(out, lineRange{start: s, end: e})
		}
		if a[i].end < b[j].end {
			i++
		} else {
			j++
		}
	}
	return out
}

func subtractLineRanges(desired, covered []lineRange) []lineRange {
	if len(desired) == 0 {
		return nil
	}
	if len(covered) == 0 {
		return append([]lineRange(nil), desired...)
	}
	var out []lineRange
	j := 0
	for _, d := range desired {
		cur := d.start
		for j < len(covered) && covered[j].end < cur {
			j++
		}
		k := j
		for k < len(covered) && covered[k].start <= d.end {
			if covered[k].start > cur {
				out = append(out, lineRange{start: cur, end: covered[k].start - 1})
			}
			if covered[k].end+1 > cur {
				cur = covered[k].end + 1
			}
			if cur > d.end {
				break
			}
			k++
		}
		if cur <= d.end {
			out = append(out, lineRange{start: cur, end: d.end})
		}
	}
	return out
}

type byteInclusiveRange struct {
	start, end int
}

func lineRangesToInclusiveBytes(b *text.Buffer, ranges []lineRange) []byteInclusiveRange {
	if b == nil || len(ranges) == 0 {
		return nil
	}
	lineCount := max(1, b.LineCount())
	out := make([]byteInclusiveRange, 0, len(ranges))
	for _, r := range ranges {
		if r.end < r.start {
			continue
		}
		s := max(0, min(r.start, lineCount-1))
		e := max(s, min(r.end, lineCount-1))
		out = append(out, byteInclusiveRange{
			start: b.LineStart(s),
			end:   b.LineEnd(e),
		})
	}
	return out
}

func offsetInInclusiveRanges(off int, ranges []byteInclusiveRange) bool {
	i := sort.Search(len(ranges), func(i int) bool { return ranges[i].end >= off })
	return i < len(ranges) && ranges[i].start <= off && off <= ranges[i].end
}

func pruneInlayHintMarksOutside(b *text.Buffer, desired []lineRange) {
	if b == nil || !b.Marks().HasMarks() {
		return
	}
	existing := b.Marks().All(inlayHintNamespace)
	if len(existing) == 0 {
		return
	}
	keepBytes := lineRangesToInclusiveBytes(b, desired)
	kept := make([]text.Mark, 0, len(existing))
	for _, m := range existing {
		if offsetInInclusiveRanges(m.Start, keepBytes) {
			kept = append(kept, m)
		}
	}
	if len(kept) != len(existing) {
		b.Marks().ReplaceNamespace(inlayHintNamespace, kept)
	}
}

func replaceInlayHintMarksForRange(b *text.Buffer, desired []lineRange, seg lineRange, incoming []text.Mark) {
	if b == nil {
		return
	}
	lineCount := max(1, b.LineCount())
	s := max(0, min(seg.start, lineCount-1))
	e := max(s, min(seg.end, lineCount-1))
	segStart := b.LineStart(s)
	segEnd := b.LineEnd(e)
	keepBytes := lineRangesToInclusiveBytes(b, desired)

	existing := b.Marks().All(inlayHintNamespace)
	merged := make([]text.Mark, 0, len(existing)+len(incoming))
	for _, m := range existing {
		if m.Start >= segStart && m.Start <= segEnd {
			continue
		}
		if offsetInInclusiveRanges(m.Start, keepBytes) {
			merged = append(merged, m)
		}
	}
	for _, m := range incoming {
		if m.Start >= segStart && m.Start <= segEnd {
			merged = append(merged, m)
		}
	}
	b.Marks().ReplaceNamespace(inlayHintNamespace, merged)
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
		if a.primaryLSPBinding(d, "inlayHintProvider") != nil {
			a.scheduleInlayHints(d, -1, -1, true, true)
		}
	}
}

func (a *App) onInlayHintsViewport(d *editor.Document, segs []lineRange) {
	if d == nil || d.Buffer == nil || len(segs) == 0 || !a.inlayHintsEnabled() {
		return
	}
	b := a.primaryLSPBinding(d, "inlayHintProvider")
	if b == nil {
		return
	}
	c := b.Client
	m := a.ensureInlayHintMap()
	st := m[d]
	if st == nil {
		st = &inlayHintDocState{}
		m[d] = st
	}
	if st.lastDrawFrame != a.highlightDrawFrame {
		st.lastDrawFrame = a.highlightDrawFrame
		st.frameRanges = nil
	}
	st.frameRanges = mergeLineRanges(append(st.frameRanges, segs...))

	sameTarget := st.client == c && st.buffer == d.Buffer && st.version == d.Buffer.Version && !st.forceFetch
	if sameTarget {
		satisfied := make([]lineRange, 0, len(st.coveredRanges)+len(st.pendingRanges)+len(st.exhaustedRanges)+len(st.failedRanges))
		satisfied = append(satisfied, st.coveredRanges...)
		satisfied = append(satisfied, st.pendingRanges...)
		satisfied = append(satisfied, st.exhaustedRanges...)
		if !st.due.IsZero() && len(st.failedRanges) > 0 {
			satisfied = append(satisfied, st.failedRanges...)
		}
		if lineRangesContainAll(mergeLineRanges(satisfied), segs) {
			if !st.due.IsZero() {
				lineCount := max(1, d.Buffer.LineCount())
				st.reqRanges = padAndMergeLineRanges(st.frameRanges, lineCount, inlayHintViewportMargin)
				st.reqStart, st.reqEnd = lineRangesBounds(st.reqRanges)
			}
			return
		}
	}
	immediate := !st.covered || st.client != c
	a.scheduleInlayHintsRanges(d, st.frameRanges, immediate, false)
}

func (a *App) scheduleInlayHints(d *editor.Document, minLine, maxLine int, immediate, force bool) {
	if d == nil || d.Buffer == nil || d.Path == "" || !a.inlayHintsEnabled() {
		return
	}
	var ranges []lineRange
	if minLine < 0 || maxLine < minLine {
		ranges = a.visibleLineRangesForDoc(d)
	} else {
		ranges = []lineRange{{start: minLine, end: maxLine}}
	}
	a.scheduleInlayHintsRanges(d, ranges, immediate, force)
}

func (a *App) scheduleInlayHintsRanges(d *editor.Document, ranges []lineRange, immediate, force bool) {
	if d == nil || d.Buffer == nil || d.Path == "" || !a.inlayHintsEnabled() {
		return
	}
	if a.primaryLSPBinding(d, "inlayHintProvider") == nil {
		return
	}
	m := a.ensureInlayHintMap()
	st := m[d]
	if st == nil {
		st = &inlayHintDocState{}
		m[d] = st
	}
	if len(ranges) == 0 {
		ranges = a.visibleLineRangesForDoc(d)
	}
	lineCount := max(1, d.Buffer.LineCount())
	st.reqRanges = padAndMergeLineRanges(ranges, lineCount, inlayHintViewportMargin)
	st.reqStart, st.reqEnd = lineRangesBounds(st.reqRanges)
	if force {
		st.forceFetch = true
	}
	now := time.Now()
	if immediate {
		st.due = now
	} else if st.due.IsZero() || st.due.After(now) {
		st.due = now.Add(inlayHintDebounce)
	}
}

func (a *App) visibleLineRangesForDoc(d *editor.Document) []lineRange {
	if d == nil || d.Buffer == nil {
		return []lineRange{{start: 0, end: 0}}
	}
	lineCount := max(1, d.Buffer.LineCount())
	var out []lineRange
	for _, p := range a.visiblePanes() {
		if p.Kind != paneEditor || p.ActiveDoc != d {
			continue
		}
		v := p.activeView()
		if v == nil {
			continue
		}
		if len(p.EditorRows) > 0 {
			out = append(out, displayRowsLineSegments(p.EditorRows)...)
			continue
		}
		h := max(1, p.BodyRect.H)
		if h <= 1 {
			h = 40
		}
		lo := max(0, min(v.Top, lineCount-1))
		hi := min(lineCount-1, lo+h)
		out = append(out, lineRange{start: lo, end: hi})
	}
	if len(out) == 0 {
		return []lineRange{{start: 0, end: min(lineCount-1, 60)}}
	}
	return mergeLineRanges(out)
}

func (a *App) visibleLineBoundsForDoc(d *editor.Document) (int, int) {
	return lineRangesBounds(a.visibleLineRangesForDoc(d))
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
	b := a.primaryLSPBinding(d, "inlayHintProvider")
	if b == nil {
		return
	}
	c := b.Client
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
	buf := d.Buffer
	version := buf.Version
	path := d.Path
	lineCount := max(1, buf.LineCount())

	desired := st.reqRanges
	if len(desired) == 0 {
		desired = padAndMergeLineRanges(a.visibleLineRangesForDoc(d), lineCount, inlayHintViewportMargin)
	} else {
		desired = padAndMergeLineRanges(desired, lineCount, 0)
	}
	if len(desired) == 0 {
		return
	}

	sameState := st.client == c && st.buffer == buf && st.version == version && !st.forceFetch
	var needed []lineRange
	if sameState {
		st.coveredRanges = intersectLineRanges(st.coveredRanges, desired)
		st.exhaustedRanges = intersectLineRanges(st.exhaustedRanges, desired)
		st.failedRanges = nil
		pruneInlayHintMarksOutside(buf, desired)
		skip := mergeLineRanges(append(append([]lineRange(nil), st.coveredRanges...), st.exhaustedRanges...))
		needed = subtractLineRanges(desired, skip)
	} else {
		st.coveredRanges = nil
		st.exhaustedRanges = nil
		st.failedRanges = nil
		st.retryCount = 0
		st.covered = false
		needed = append([]lineRange(nil), desired...)
	}

	st.forceFetch = false
	st.client = c
	st.buffer = buf
	st.version = version
	st.desiredRanges = desired
	st.reqRanges = desired
	st.reqStart, st.reqEnd = lineRangesBounds(desired)
	st.seq++
	seq := st.seq

	if len(needed) == 0 {
		st.inFlight = 0
		st.pendingRanges = nil
		st.covered = len(st.coveredRanges) > 0
		st.startLine, st.endLine = lineRangesBounds(st.coveredRanges)
		return
	}

	reqCtx, cancel := context.WithTimeout(a.ctx, 4*time.Second)
	st.cancel = cancel
	st.inFlight = len(needed)
	st.pendingRanges = append([]lineRange(nil), needed...)
	var remaining atomic.Int32
	remaining.Store(int32(len(needed)))

	for _, seg := range needed {
		seg := seg
		c.InlayHints(reqCtx, path, seg.start, seg.end, func(hints []lsp.InlayHint, err error) {
			if remaining.Add(-1) == 0 {
				cancel()
			}
			a.postQuiet(func() {
				cur := a.inlayHints[d]
				if cur != st || cur.seq != seq {
					return
				}
				if cur.inFlight > 0 {
					cur.inFlight--
				}
				cur.pendingRanges = subtractLineRanges(cur.pendingRanges, []lineRange{seg})
				if !a.hasOpenDoc(d) || !a.inlayHintsEnabled() {
					if cur.inFlight == 0 {
						cur.cancel = nil
					}
					return
				}
				primary := a.primaryLSPBinding(d, "inlayHintProvider")
				if primary == nil || primary.Client != c || d.Buffer != buf || d.Buffer.Version != version {
					// Document moved on while request was in flight; cancel remaining
					// requests in this stale batch and re-schedule gently.
					if cur.cancel != nil {
						cur.cancel()
						cur.cancel = nil
					}
					cur.inFlight = 0
					cur.pendingRanges = nil
					cur.failedRanges = nil
					a.scheduleInlayHints(d, -1, -1, false, true)
					return
				}
				if err != nil {
					if !errors.Is(err, context.Canceled) {
						if lsp.IsPermanentError(err) {
							cur.exhaustedRanges = mergeLineRanges(append(cur.exhaustedRanges, seg))
						} else {
							cur.failedRanges = mergeLineRanges(append(cur.failedRanges, seg))
						}
					}
				} else {
					marks := buildInlayHintMarks(buf, hints)
					replaceInlayHintMarksForRange(buf, cur.desiredRanges, seg, marks)
					cur.coveredRanges = mergeLineRanges(append(cur.coveredRanges, seg))
					cur.startLine, cur.endLine = lineRangesBounds(cur.coveredRanges)
					cur.covered = len(cur.coveredRanges) > 0
					a.invalidate()
				}
				if cur.inFlight == 0 {
					cur.cancel = nil
					if len(cur.failedRanges) > 0 {
						if cur.retryCount < inlayHintRetryMaxCount {
							delay := inlayHintRetryBaseDelay << cur.retryCount
							cur.retryCount++
							if cur.due.IsZero() {
								cur.reqRanges = append([]lineRange(nil), cur.desiredRanges...)
								cur.reqStart, cur.reqEnd = lineRangesBounds(cur.reqRanges)
								cur.due = time.Now().Add(delay)
							}
						} else {
							cur.exhaustedRanges = mergeLineRanges(append(cur.exhaustedRanges, cur.failedRanges...))
							cur.failedRanges = nil
						}
					} else {
						cur.retryCount = 0
					}
				}
			})
		})
	}
}

var inlayHintLabelReplacer = strings.NewReplacer("\r", "", "\n", " ", "\t", " ")

func buildInlayHintMarks(b *text.Buffer, hints []lsp.InlayHint) []text.Mark {
	if b == nil || len(hints) == 0 {
		return nil
	}
	marks := make([]text.Mark, 0, len(hints))
	for _, h := range hints {
		label := inlayHintLabelReplacer.Replace(h.Label)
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
