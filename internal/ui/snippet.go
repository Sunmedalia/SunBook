package ui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

const snippetMaxDepth = 8

type snippetSpan struct {
	Start int
	End   int
}

type snippetMarkRef struct {
	MarkID    uint64
	Index     int
	Order     int
	Parent    int
	Choices   []string
	Dead      bool
	LastStart int
	LastEnd   int
}

type snippetSession struct {
	ID          uint64
	Namespace   string
	SpanMarkID  uint64
	Doc         *editor.Document
	Buffer      *text.Buffer
	View        *editor.View
	Marks       []snippetMarkRef
	StopOrder   []int
	ActivePos   int
	ChoiceIndex int
	ChoiceOpen  bool
	ChoiceTop   int
	ChoiceRect  rect
}

func (a *App) buildSnippetContext(d *editor.Document, offset int) editor.SnippetContext {
	if d == nil || d.Buffer == nil {
		return editor.SnippetContext{Now: time.Now()}
	}
	b := d.Buffer
	offset = max(0, min(offset, b.Len()))
	row, _ := b.Position(offset)
	line := b.Line(row)
	indent := leadingIndent(line)
	tabPad := ""
	if a.docInsertSpaces(d) {
		tabPad = strings.Repeat(" ", max(1, a.docIndentSize(d)))
	}
	filename := ""
	dir := ""
	if d.Path != "" {
		filename = filepath.Base(d.Path)
		dir = filepath.Dir(d.Path)
	}
	return editor.SnippetContext{
		Indent:        indent,
		TabPad:        tabPad,
		Filename:      filename,
		Filepath:      d.Path,
		Directory:     dir,
		CurrentLine:   line,
		LineNumber:    row + 1,
		ClipboardText: a.clipboard.Cached(),
		Now:           time.Now(),
	}
}

func leadingIndent(line string) string {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return line[:i]
}

func (a *App) snippetActive() bool {
	return a.activeSnippet() != nil
}

func (a *App) activeSnippet() *snippetSession {
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return nil
	}
	for len(a.snippetStack) > 0 {
		top := a.snippetStack[len(a.snippetStack)-1]
		if top == nil || top.Doc == nil || top.Buffer == nil || top.Doc.Buffer != top.Buffer {
			a.popSnippetSession(len(a.snippetStack) - 1)
			continue
		}
		if top.Doc != v.Doc || top.View != v {
			return nil
		}
		return top
	}
	return nil
}

func (a *App) popSnippetSession(idx int) {
	if idx < 0 || idx >= len(a.snippetStack) {
		return
	}
	sess := a.snippetStack[idx]
	if sess != nil && sess.Buffer != nil {
		sess.Buffer.Marks().ClearNamespace(sess.Namespace)
	}
	a.snippetStack[idx] = nil
	a.snippetStack = append(a.snippetStack[:idx], a.snippetStack[idx+1:]...)
}

func (a *App) clearSnippetSessionsForDoc(d *editor.Document) {
	if d == nil || len(a.snippetStack) == 0 {
		return
	}
	for i := len(a.snippetStack) - 1; i >= 0; i-- {
		if a.snippetStack[i] != nil && a.snippetStack[i].Doc == d {
			a.popSnippetSession(i)
		}
	}
}

func (a *App) clearAllSnippetSessions() {
	for len(a.snippetStack) > 0 {
		a.popSnippetSession(len(a.snippetStack) - 1)
	}
}

func (a *App) clearSnippetsNotForView(v *editor.View) {
	if len(a.snippetStack) == 0 {
		return
	}
	for i := len(a.snippetStack) - 1; i >= 0; i-- {
		s := a.snippetStack[i]
		if s == nil || v == nil || s.View != v || s.Doc != v.Doc {
			a.popSnippetSession(i)
		}
	}
}

func (a *App) startSnippetSession(v *editor.View, parsed editor.ParsedSnippet, baseOffset int) {
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return
	}
	b := v.Doc.Buffer
	// Drop any sessions belonging to a different doc/view before pushing.
	for i := len(a.snippetStack) - 1; i >= 0; i-- {
		s := a.snippetStack[i]
		if s == nil || s.Doc != v.Doc || s.Buffer != b || s.View != v {
			a.popSnippetSession(i)
		}
	}
	for len(a.snippetStack) >= snippetMaxDepth {
		a.popSnippetSession(0)
	}

	a.nextSnippetID++
	ns := fmt.Sprintf("snippet:%d", a.nextSnippetID)
	marks := b.Marks()
	var spanID uint64
	if len(parsed.Text) > 0 {
		spanStart := b.Snap(max(0, min(baseOffset, b.Len())))
		spanEnd := b.Snap(max(spanStart, min(baseOffset+len(parsed.Text), b.Len())))
		if spanEnd > spanStart {
			spanID = marks.Add(text.Mark{
				Namespace:       ns,
				Start:           spanStart,
				End:             spanEnd,
				RightGravity:    false,
				EndRightGravity: true,
				DropCollapsed:   true,
			})
		}
	}

	refs := make([]snippetMarkRef, len(parsed.Stops))
	for i, st := range parsed.Stops {
		start := b.Snap(max(0, min(baseOffset+st.Start, b.Len())))
		end := b.Snap(max(start, min(baseOffset+st.End, b.Len())))
		id := marks.Add(text.Mark{
			Namespace:       ns,
			Start:           start,
			End:             end,
			RightGravity:    false,
			EndRightGravity: true,
			DropCollapsed:   false,
		})
		refs[i] = snippetMarkRef{
			MarkID:    id,
			Index:     st.Index,
			Order:     st.Order,
			Parent:    st.Parent,
			Choices:   append([]string(nil), st.Choices...),
			LastStart: start,
			LastEnd:   end,
		}
	}

	sess := &snippetSession{
		ID:         a.nextSnippetID,
		Namespace:  ns,
		SpanMarkID: spanID,
		Doc:        v.Doc,
		Buffer:     b,
		View:       v,
		Marks:      refs,
		StopOrder:  append([]int(nil), parsed.StopOrder...),
		ActivePos:  0,
	}
	a.snippetStack = append(a.snippetStack, sess)
	a.clearInlineCompletion()
	a.activateSnippetStop(sess, 0)
}

func (sess *snippetSession) liveMarksForIndex(stopIdx int) ([]text.Mark, []int) {
	if sess == nil || sess.Buffer == nil {
		return nil, nil
	}
	ms := sess.Buffer.Marks()
	var out []text.Mark
	var refIdxs []int
	for i := range sess.Marks {
		ref := &sess.Marks[i]
		if ref.Dead || ref.Index != stopIdx {
			continue
		}
		m, ok := ms.Get(ref.MarkID)
		if !ok {
			ref.Dead = true
			continue
		}
		out = append(out, m)
		refIdxs = append(refIdxs, i)
	}
	return out, refIdxs
}

func (sess *snippetSession) choicesForActiveStop() []string {
	if sess == nil || sess.ActivePos < 0 || sess.ActivePos >= len(sess.StopOrder) {
		return nil
	}
	activeIdx := sess.StopOrder[sess.ActivePos]
	for i := range sess.Marks {
		ref := &sess.Marks[i]
		if !ref.Dead && ref.Index == activeIdx && len(ref.Choices) > 0 {
			return ref.Choices
		}
	}
	return nil
}

func (sess *snippetSession) syncMarkCoords() {
	if sess == nil || sess.Buffer == nil {
		return
	}
	ms := sess.Buffer.Marks()
	for i := range sess.Marks {
		ref := &sess.Marks[i]
		if ref.Dead {
			continue
		}
		m, ok := ms.Get(ref.MarkID)
		if !ok {
			ref.Dead = true
			continue
		}
		ref.LastStart = m.Start
		ref.LastEnd = m.End
	}
}

func (sess *snippetSession) isAncestor(candidate, node int) bool {
	cur := node
	for steps := 0; cur >= 0 && cur < len(sess.Marks) && steps <= len(sess.Marks); steps++ {
		p := sess.Marks[cur].Parent
		if p == candidate {
			return true
		}
		cur = p
	}
	return false
}

func (sess *snippetSession) applyGravities() {
	if sess == nil || sess.Buffer == nil || sess.ActivePos < 0 || sess.ActivePos >= len(sess.StopOrder) {
		return
	}
	ms := sess.Buffer.Marks()
	activeIdx := sess.StopOrder[sess.ActivePos]

	isActiveOrAncestor := make([]bool, len(sess.Marks))
	isDescendantOfActive := make([]bool, len(sess.Marks))
	type activeInfo struct {
		refIdx int
		order  int
		start  int
		end    int
	}
	var actives []activeInfo
	for i := range sess.Marks {
		ref := &sess.Marks[i]
		if ref.Dead || ref.Index != activeIdx {
			continue
		}
		m, ok := ms.Get(ref.MarkID)
		if !ok {
			ref.Dead = true
			continue
		}
		actives = append(actives, activeInfo{refIdx: i, order: ref.Order, start: m.Start, end: m.End})
		cur := i
		for steps := 0; cur >= 0 && cur < len(sess.Marks) && steps <= len(sess.Marks); steps++ {
			isActiveOrAncestor[cur] = true
			cur = sess.Marks[cur].Parent
		}
	}
	for i := range sess.Marks {
		if isActiveOrAncestor[i] {
			continue
		}
		for _, act := range actives {
			if sess.isAncestor(act.refIdx, i) {
				isDescendantOfActive[i] = true
				break
			}
		}
	}

	for i := range sess.Marks {
		ref := &sess.Marks[i]
		if ref.Dead {
			continue
		}
		m, ok := ms.Get(ref.MarkID)
		if !ok {
			ref.Dead = true
			continue
		}
		if isActiveOrAncestor[i] {
			ms.SetGravity(ref.MarkID, false, true)
			continue
		}
		if isDescendantOfActive[i] {
			ms.SetGravity(ref.MarkID, false, true)
			continue
		}
		rg, erg := false, true
		for _, act := range actives {
			if m.Start == act.end && ref.Order > act.order {
				rg = true
				if m.Start == m.End {
					erg = true
				}
			} else if m.End == act.start && ref.Order < act.order {
				erg = false
				if m.Start == m.End {
					rg = false
				}
			}
		}
		ms.SetGravity(ref.MarkID, rg, erg)
	}
}

func (a *App) activateSnippetStop(sess *snippetSession, pos int) {
	if sess == nil || sess.Buffer == nil || sess.View == nil {
		return
	}
	if pos < 0 || pos >= len(sess.StopOrder) {
		a.exitTopSnippet(false)
		return
	}
	sess.ActivePos = pos
	stopIdx := sess.StopOrder[pos]
	marks, _ := sess.liveMarksForIndex(stopIdx)
	if len(marks) == 0 {
		a.exitTopSnippet(false)
		return
	}
	sort.SliceStable(marks, func(i, j int) bool {
		if marks[i].Start != marks[j].Start {
			return marks[i].Start < marks[j].Start
		}
		return marks[i].End < marks[j].End
	})

	b := sess.Buffer
	sels := make([]text.Selection, 0, len(marks))
	for _, m := range marks {
		lo := b.Snap(max(0, min(m.Start, b.Len())))
		hi := b.Snap(max(lo, min(m.End, b.Len())))
		sels = append(sels, text.Selection{Anchor: lo, Head: hi})
		// Ensure folded lines containing this tabstop are unfolded.
		row, _ := b.Position(lo)
		sess.View.Folds.UnfoldContaining(row)
	}
	sess.View.Selections = text.NormalizeSelections(sels)
	sess.View.Clamp()

	sess.applyGravities()
	sess.syncMarkCoords()

	choices := sess.choicesForActiveStop()
	if len(choices) > 0 {
		sess.ChoiceOpen = true
		sess.ChoiceTop = 0
		sess.ChoiceIndex = 0
		curText := b.Slice(marks[0].Start, marks[0].End)
		for i, ch := range choices {
			if ch == curText {
				sess.ChoiceIndex = i
				break
			}
		}
	} else {
		sess.ChoiceOpen = false
		sess.ChoiceIndex = 0
		sess.ChoiceTop = 0
		sess.ChoiceRect = rect{}
	}
	a.invalidate()
}

func (a *App) exitTopSnippet(collapseSelection bool) {
	if len(a.snippetStack) == 0 {
		return
	}
	top := a.snippetStack[len(a.snippetStack)-1]
	a.popSnippetSession(len(a.snippetStack) - 1)
	if collapseSelection && top != nil && top.View != nil && a.view() == top.View {
		top.View.Set(top.View.Head(), false)
	}
	// Restore gravities for any parent session that resumes underneath.
	if parent := a.activeSnippet(); parent != nil {
		parent.applyGravities()
		parent.syncMarkCoords()
	}
	a.invalidate()
}

func (a *App) advanceSnippet(delta int) {
	sess := a.activeSnippet()
	if sess == nil {
		return
	}
	b := sess.Buffer
	if delta > 0 {
		for pos := sess.ActivePos + 1; pos < len(sess.StopOrder); pos++ {
			stopIdx := sess.StopOrder[pos]
			marks, _ := sess.liveMarksForIndex(stopIdx)
			if len(marks) == 0 {
				continue
			}
			if stopIdx == 0 {
				m := marks[0]
				lo := b.Snap(max(0, min(m.Start, b.Len())))
				hi := b.Snap(max(lo, min(m.End, b.Len())))
				row, _ := b.Position(lo)
				sess.View.Folds.UnfoldContaining(row)
				sess.View.Selections = []text.Selection{{Anchor: lo, Head: hi}}
				sess.View.Clamp()
				a.popSnippetSession(len(a.snippetStack) - 1)
				if parent := a.activeSnippet(); parent != nil {
					if !parent.selectionsWithinActiveMarks() {
						a.pruneInvalidSnippets()
					} else {
						parent.applyGravities()
						parent.syncMarkCoords()
					}
				}
				a.reveal()
				a.invalidate()
				return
			}
			a.activateSnippetStop(sess, pos)
			a.reveal()
			return
		}
		// No remaining stops: finish session cleanly at current head.
		a.exitTopSnippet(true)
		a.reveal()
		return
	}
	if delta < 0 {
		for pos := sess.ActivePos - 1; pos >= 0; pos-- {
			stopIdx := sess.StopOrder[pos]
			marks, _ := sess.liveMarksForIndex(stopIdx)
			if len(marks) == 0 {
				continue
			}
			a.activateSnippetStop(sess, pos)
			a.reveal()
			return
		}
		// Already at first stop: re-select active stop and stay inside session.
		a.activateSnippetStop(sess, sess.ActivePos)
		a.reveal()
	}
}

func (a *App) applySnippetChoice(sess *snippetSession) {
	if sess == nil || sess.Buffer == nil || sess.View == nil {
		return
	}
	choices := sess.choicesForActiveStop()
	if len(choices) == 0 {
		sess.ChoiceOpen = false
		return
	}
	if sess.ChoiceIndex < 0 {
		sess.ChoiceIndex = 0
	}
	if sess.ChoiceIndex >= len(choices) {
		sess.ChoiceIndex = len(choices) - 1
	}
	choice := choices[sess.ChoiceIndex]
	activeIdx := sess.StopOrder[sess.ActivePos]
	marks, _ := sess.liveMarksForIndex(activeIdx)
	if len(marks) == 0 {
		return
	}
	sort.SliceStable(marks, func(i, j int) bool {
		if marks[i].Start != marks[j].Start {
			return marks[i].Start < marks[j].Start
		}
		return marks[i].End < marks[j].End
	})
	edits := make([]text.Edit, 0, len(marks))
	for _, m := range marks {
		edits = append(edits, text.Edit{Start: m.Start, End: m.End, Text: choice})
	}
	a.snippetApplyingChoice = true
	ok := a.apply(edits)
	a.snippetApplyingChoice = false
	if !ok {
		return
	}
	// Re-select all live marks of the active stop while keeping ChoiceOpen.
	marks, _ = sess.liveMarksForIndex(activeIdx)
	sort.SliceStable(marks, func(i, j int) bool {
		if marks[i].Start != marks[j].Start {
			return marks[i].Start < marks[j].Start
		}
		return marks[i].End < marks[j].End
	})
	b := sess.Buffer
	sels := make([]text.Selection, 0, len(marks))
	for _, m := range marks {
		lo := b.Snap(max(0, min(m.Start, b.Len())))
		hi := b.Snap(max(lo, min(m.End, b.Len())))
		sels = append(sels, text.Selection{Anchor: lo, Head: hi})
	}
	if len(sels) > 0 {
		sess.View.Selections = text.NormalizeSelections(sels)
		sess.View.Clamp()
	}
	sess.applyGravities()
	sess.syncMarkCoords()
	a.reveal()
	a.invalidate()
}

func (a *App) handleSnippetKey(e *tcell.EventKey, name string) bool {
	if a.focus != "editor" || a.modal != nil || a.comparing() {
		return false
	}
	sess := a.activeSnippet()
	if sess == nil {
		return false
	}
	choices := sess.choicesForActiveStop()
	if sess.ChoiceOpen && len(choices) > 0 {
		switch name {
		case "up", "ctrl+p":
			sess.ChoiceIndex = (sess.ChoiceIndex - 1 + len(choices)) % len(choices)
			a.applySnippetChoice(sess)
			return true
		case "down", "ctrl+n":
			sess.ChoiceIndex = (sess.ChoiceIndex + 1) % len(choices)
			a.applySnippetChoice(sess)
			return true
		case "enter":
			sess.ChoiceOpen = false
			a.advanceSnippet(1)
			return true
		case "escape":
			sess.ChoiceOpen = false
			a.invalidate()
			return true
		}
	}
	switch {
	case name == "tab":
		sess.ChoiceOpen = false
		a.advanceSnippet(1)
		return true
	case name == "shift+tab" || (e != nil && e.Key() == tcell.KeyBacktab):
		sess.ChoiceOpen = false
		a.advanceSnippet(-1)
		return true
	case name == "escape":
		a.exitTopSnippet(true)
		return true
	}
	return false
}

func (sess *snippetSession) selectionsWithinActiveMarks() bool {
	if sess == nil || sess.View == nil || sess.Buffer == nil {
		return false
	}
	if sess.ActivePos < 0 || sess.ActivePos >= len(sess.StopOrder) {
		return false
	}
	marks, _ := sess.liveMarksForIndex(sess.StopOrder[sess.ActivePos])
	if len(marks) == 0 {
		return false
	}
	if len(sess.View.Selections) == 0 {
		return false
	}
	for _, sel := range sess.View.Selections {
		lo, hi := sel.Range()
		inside := false
		for _, m := range marks {
			if lo >= m.Start && hi <= m.End {
				inside = true
				break
			}
		}
		if !inside {
			return false
		}
	}
	return true
}

func (a *App) onSnippetBufferChanged(d *editor.Document) {
	if d == nil || len(a.snippetStack) == 0 {
		return
	}
	b := d.Buffer
	edits := b.LastEdits
	for i := len(a.snippetStack) - 1; i >= 0; i-- {
		sess := a.snippetStack[i]
		if sess == nil || sess.Doc != d {
			continue
		}
		if sess.Buffer != b {
			a.popSnippetSession(i)
			continue
		}
		// If the enclosing snippet span was completely deleted/undone, exit session.
		if sess.SpanMarkID != 0 {
			if _, ok := b.Marks().Get(sess.SpanMarkID); !ok {
				a.popSnippetSession(i)
				continue
			}
		}
		isTop := i == len(a.snippetStack)-1
		if isTop && !a.snippetApplyingChoice {
			// User typed custom text into a choice stop: close choice popup.
			if sess.ChoiceOpen {
				sess.ChoiceOpen = false
			}
			// Prune any nested child tabstops that were overwritten or collapsed by this edit.
			activeIdx := -1
			if sess.ActivePos >= 0 && sess.ActivePos < len(sess.StopOrder) {
				activeIdx = sess.StopOrder[sess.ActivePos]
			}
			var activeRefIdxs []int
			for ri := range sess.Marks {
				if !sess.Marks[ri].Dead && sess.Marks[ri].Index == activeIdx {
					activeRefIdxs = append(activeRefIdxs, ri)
				}
			}
			ms := b.Marks()
			for ri := range sess.Marks {
				ref := &sess.Marks[ri]
				if ref.Dead || ref.Index == activeIdx {
					continue
				}
				isChild := false
				for _, ari := range activeRefIdxs {
					if sess.isAncestor(ari, ri) {
						isChild = true
						break
					}
				}
				if !isChild {
					continue
				}
				cur, ok := ms.Get(ref.MarkID)
				if !ok {
					ref.Dead = true
					continue
				}
				overwritten := false
				for _, ed := range edits {
					if ed.End > ed.Start && ed.Start <= ref.LastStart && ed.End >= ref.LastEnd {
						overwritten = true
						break
					}
				}
				if overwritten || (ref.LastEnd > ref.LastStart && cur.Start == cur.End) {
					ref.Dead = true
					ms.Delete(ref.MarkID)
				}
			}
		}
		sess.syncMarkCoords()
		if sess.ActivePos < 0 || sess.ActivePos >= len(sess.StopOrder) {
			a.popSnippetSession(i)
			continue
		}
		marks, _ := sess.liveMarksForIndex(sess.StopOrder[sess.ActivePos])
		if len(marks) == 0 {
			a.popSnippetSession(i)
			continue
		}
		if isTop && !a.snippetApplyingChoice && a.view() == sess.View && !sess.selectionsWithinActiveMarks() {
			a.popSnippetSession(i)
			continue
		}
		sess.applyGravities()
	}
}

func (a *App) pruneInvalidSnippets() {
	for len(a.snippetStack) > 0 {
		top := a.snippetStack[len(a.snippetStack)-1]
		if top == nil || top.Doc == nil || top.Buffer == nil || top.Doc.Buffer != top.Buffer {
			a.popSnippetSession(len(a.snippetStack) - 1)
			continue
		}
		if a.view() != top.View {
			return
		}
		if !top.selectionsWithinActiveMarks() {
			a.popSnippetSession(len(a.snippetStack) - 1)
			continue
		}
		break
	}
}

func (a *App) onSnippetCursorMoved() {
	if len(a.snippetStack) == 0 {
		return
	}
	before := len(a.snippetStack)
	a.pruneInvalidSnippets()
	if len(a.snippetStack) != before {
		a.invalidate()
	}
}

func (a *App) snippetStatusHint() string {
	sess := a.activeSnippet()
	if sess == nil {
		return ""
	}
	// Count live positive stops and find 1-based ordinal of current stop.
	total := 0
	current := 0
	for pos, stopIdx := range sess.StopOrder {
		if stopIdx <= 0 {
			continue
		}
		marks, _ := sess.liveMarksForIndex(stopIdx)
		if len(marks) == 0 {
			continue
		}
		total++
		if pos == sess.ActivePos {
			current = total
		}
	}
	if total == 0 {
		return ""
	}
	if current == 0 {
		current = 1
	}
	return fmt.Sprintf("Snippet %d/%d · Tab next · ⇧Tab prev · Esc", current, total)
}

func (a *App) snippetSpansForDoc(d *editor.Document) (active []snippetSpan, inactive []snippetSpan) {
	sess := a.activeSnippet()
	if sess == nil || sess.Doc != d || sess.Buffer != d.Buffer {
		return nil, nil
	}
	activeIdx := -1
	if sess.ActivePos >= 0 && sess.ActivePos < len(sess.StopOrder) {
		activeIdx = sess.StopOrder[sess.ActivePos]
	}
	ms := sess.Buffer.Marks()
	for i := range sess.Marks {
		ref := &sess.Marks[i]
		if ref.Dead {
			continue
		}
		m, ok := ms.Get(ref.MarkID)
		if !ok || m.End <= m.Start {
			continue
		}
		if ref.Index == activeIdx {
			active = append(active, snippetSpan{Start: m.Start, End: m.End})
		} else if ref.Index > 0 {
			inactive = append(inactive, snippetSpan{Start: m.Start, End: m.End})
		}
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Start < active[j].Start })
	sort.Slice(inactive, func(i, j int) bool { return inactive[i].Start < inactive[j].Start })
	return active, inactive
}

func snippetSpanAt(spans []snippetSpan, pos, end int, idx *int) bool {
	for *idx < len(spans) && spans[*idx].End <= pos {
		*idx++
	}
	return *idx < len(spans) && spans[*idx].Start < end && spans[*idx].End > pos
}

func (a *App) applySnippetStopStyle(style tcell.Style, active bool) tcell.Style {
	if a.usesTerminalPalette() {
		if active {
			return style.Underline(tcell.UnderlineStyleSolid, a.colors.info)
		}
		return style.Underline(tcell.UnderlineStyleDotted, a.colors.muted)
	}
	if active {
		return style.Background(mix(style.GetBackground(), a.accent.GetForeground(), 22))
	}
	return style.Background(mix(style.GetBackground(), a.colors.muted, 14))
}

// snippetChoiceOverlay renders the interactive choice menu for ${1|a,b,c|}.
type snippetChoiceOverlay struct{}

func (snippetChoiceOverlay) Active(a *App) bool {
	if a.modal != nil || a.focus != "editor" || a.completion != nil {
		return false
	}
	sess := a.activeSnippet()
	return sess != nil && sess.ChoiceOpen && len(sess.choicesForActiveStop()) > 0
}

func (snippetChoiceOverlay) Render(a *App) {
	a.drawSnippetChoicePopup()
}

func (snippetChoiceOverlay) HandleKey(_ *App, _ *tcell.EventKey, _ string) bool {
	// Choice keys are handled inside handleSnippetKey so regular typing passes
	// through to the editor and overrides the choice placeholder.
	return false
}

func (snippetChoiceOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	return a.handleSnippetChoiceMouse(x, y, fresh, wheel)
}

func (a *App) drawSnippetChoicePopup() {
	sess := a.activeSnippet()
	if sess == nil || !sess.ChoiceOpen {
		return
	}
	choices := sess.choicesForActiveStop()
	if len(choices) == 0 {
		return
	}
	v := a.view()
	ed := a.activeEditorPane()
	r := a.rects[a.active]
	var rows []editor.DisplayRow
	if ed != nil && ed.BodyRect.W > 0 {
		r = ed.BodyRect
		rows = ed.EditorRows
	} else {
		rows = a.editorRows[a.active]
	}
	w, h := a.screen.Size()
	if w < 6 || h < 4 || r.W <= 0 || r.H <= 0 {
		return
	}
	row, col := v.Doc.Buffer.Position(v.Head())
	tabSize := a.docTabSize(v.Doc)
	cursorX := r.X + a.gutter(v) + text.Column(v.Doc.Buffer.Line(row), col, tabSize) - v.Left
	cursorY := r.Y + row - v.Top
	if len(rows) > 0 {
		left := v.Left
		if a.cfg.WordWrap == "on" {
			left = 0
		}
		line := v.Doc.Buffer.Line(row)
		for dy, dr := range rows {
			if dr.Kind != editor.DisplayRowBuffer || dr.LogicalRow != row {
				continue
			}
			hasNextCont := dy+1 < len(rows) && rows[dy+1].Kind == editor.DisplayRowBuffer && rows[dy+1].LogicalRow == row && rows[dy+1].Continuation
			if col >= dr.StartByte && (col < dr.EndByte || (!hasNextCont && col <= dr.EndByte)) {
				cursorX = r.X + a.gutter(v) + editor.VisualColForOffset(line, dr, col, tabSize) - left
				cursorY = r.Y + dy
				break
			}
		}
	}

	visibleRows := min(8, len(choices), max(1, h-4))
	boxH := visibleRows + 2
	sel := max(0, min(sess.ChoiceIndex, len(choices)-1))
	sess.ChoiceIndex = sel
	maxTop := max(0, len(choices)-visibleRows)
	top := max(0, min(sess.ChoiceTop, maxTop))
	if sel < top {
		top = sel
	} else if sel >= top+visibleRows {
		top = sel - visibleRows + 1
	}
	sess.ChoiceTop = top

	maxW := min(48, max(4, w-2))
	needW := min(18, maxW)
	for _, ch := range choices {
		cw := 4 + text.Width(ch, 4)
		if cw > needW {
			needW = cw
		}
	}
	width := max(4, min(needW, maxW))

	x := max(0, min(cursorX, w-width-1))
	if x+width > w {
		x = max(0, w-width)
	}
	y := cursorY + 1
	maxBottom := h - 1
	if !a.zen {
		maxBottom = h - 2
	}
	if y+boxH > maxBottom {
		above := cursorY - boxH
		if above >= 1 {
			y = above
		} else {
			y = max(0, maxBottom-boxH)
		}
	}

	if !a.usesTerminalPalette() {
		sw := min(width, max(0, w-(x+1)))
		sh := min(boxH, max(0, h-1-(y+1)))
		if sw > 0 && sh > 0 {
			a.fill(rect{x + 1, y + 1, sw, sh}, a.base.Background(a.colors.shadow))
		}
	}
	sess.ChoiceRect = rect{x, y, width, boxH}
	a.fill(sess.ChoiceRect, a.chrome)
	border := a.chrome.Foreground(a.colors.border)
	a.put(x, y, width, "╭"+strings.Repeat("─", max(0, width-2))+"╮", border)
	a.put(x, y+boxH-1, width, "╰"+strings.Repeat("─", max(0, width-2))+"╯", border)
	for rowY := y + 1; rowY < y+boxH-1; rowY++ {
		a.put(x, rowY, 1, "│", border)
		a.put(x+width-1, rowY, 1, "│", border)
	}
	innerW := max(0, width-4)
	for i := 0; i < visibleRows && top+i < len(choices); i++ {
		idx := top + i
		rowY := y + 1 + i
		st := a.chrome
		if idx == sel {
			st = a.selected
		}
		a.fill(rect{x + 1, rowY, max(0, width-2), 1}, st)
		a.put(x+2, rowY, innerW, fitLabel(choices[idx], innerW), st)
	}
}

func (a *App) handleSnippetChoiceMouse(x, y int, fresh bool, wheel int) bool {
	sess := a.activeSnippet()
	if sess == nil || !sess.ChoiceOpen {
		return false
	}
	if !sess.ChoiceRect.contains(x, y) {
		if fresh {
			sess.ChoiceOpen = false
			a.invalidate()
		}
		return false
	}
	choices := sess.choicesForActiveStop()
	if len(choices) == 0 {
		return false
	}
	visibleRows := max(1, sess.ChoiceRect.H-2)
	if wheel != 0 {
		maxTop := max(0, len(choices)-visibleRows)
		sess.ChoiceTop = max(0, min(maxTop, sess.ChoiceTop+wheel))
		a.invalidate()
		return true
	}
	if fresh {
		row := y - (sess.ChoiceRect.Y + 1)
		if row >= 0 && row < visibleRows {
			idx := sess.ChoiceTop + row
			if idx >= 0 && idx < len(choices) {
				sess.ChoiceIndex = idx
				a.applySnippetChoice(sess)
				sess.ChoiceOpen = false
				a.advanceSnippet(1)
			}
		}
		return true
	}
	return true
}
