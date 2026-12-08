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

type snippetMarkSnapshot struct {
	MarkID uint64
	Start  int
	End    int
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
	MarkHistory map[uint64][]snippetMarkSnapshot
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
	sess.saveMarkSnapshot()
}

func (sess *snippetSession) saveMarkSnapshot() {
	if sess == nil || sess.Buffer == nil {
		return
	}
	ms := sess.Buffer.Marks()
	snap := make([]snippetMarkSnapshot, 0, len(sess.Marks))
	for i := range sess.Marks {
		ref := &sess.Marks[i]
		if ref.Dead {
			continue
		}
		if m, ok := ms.Get(ref.MarkID); ok {
			snap = append(snap, snippetMarkSnapshot{
				MarkID: ref.MarkID,
				Start:  m.Start,
				End:    m.End,
			})
		}
	}
	if sess.MarkHistory == nil {
		sess.MarkHistory = make(map[uint64][]snippetMarkSnapshot)
	}
	sess.MarkHistory[sess.Buffer.HistoryCursorID()] = snap
}

func (sess *snippetSession) restoreMarkSnapshot() bool {
	if sess == nil || sess.Buffer == nil || len(sess.MarkHistory) == 0 {
		return false
	}
	snap, ok := sess.MarkHistory[sess.Buffer.HistoryCursorID()]
	if !ok {
		return false
	}
	ms := sess.Buffer.Marks()
	bLen := sess.Buffer.Len()
	for _, item := range snap {
		s := max(0, min(item.Start, bLen))
		e := max(s, min(item.End, bLen))
		ms.SetSpan(item.MarkID, s, e)
	}
	return true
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
	sort.SliceStable(actives, func(i, j int) bool {
		if actives[i].start != actives[j].start {
			return actives[i].start < actives[j].start
		}
		if actives[i].end != actives[j].end {
			return actives[i].end < actives[j].end
		}
		return actives[i].order < actives[j].order
	})

	// Determine per-active-mark gravities, handling adjacent touching mirrors
	// (e.g. fn($1$1)$0 after typing 'x' -> [3,4] and [4,5]) so insertions at the
	// shared boundary expand only the mirror that owns the cursor at that boundary.
	activeRG := make(map[int]bool, len(actives))
	activeERG := make(map[int]bool, len(actives))
	for _, act := range actives {
		activeRG[act.refIdx] = false
		activeERG[act.refIdx] = true
	}
	var sels []text.Selection
	if sess.View != nil {
		sels = sess.View.Selections
	}
	for k := 1; k < len(actives); k++ {
		prev := actives[k-1]
		cur := actives[k]
		if prev.end != cur.start {
			continue
		}
		// Leave coincident empty mirrors both (false, true) so they expand together
		// on the first edit and syncCoincidentActiveMirrors splits them cleanly.
		if prev.start == prev.end && cur.start == cur.end {
			continue
		}
		boundary := prev.end
		if len(sels) == len(actives) {
			_, prevHi := sels[k-1].Range()
			nextLo, _ := sels[k].Range()
			if prevHi < boundary && nextLo == boundary {
				activeERG[prev.refIdx] = false
				activeRG[cur.refIdx] = false
				continue
			}
		}
		activeERG[prev.refIdx] = true
		activeRG[cur.refIdx] = true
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
		if rg, isAct := activeRG[i]; isAct {
			ms.SetGravity(ref.MarkID, rg, activeERG[i])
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
	marks, refIdxs := sess.liveMarksForIndex(activeIdx)
	if len(marks) == 0 {
		return
	}
	type choiceTarget struct {
		mark   text.Mark
		refIdx int
		order  int
	}
	targets := make([]choiceTarget, len(marks))
	for i := range marks {
		targets[i] = choiceTarget{mark: marks[i], refIdx: refIdxs[i], order: sess.Marks[refIdxs[i]].Order}
	}
	sort.SliceStable(targets, func(i, j int) bool {
		if targets[i].mark.Start != targets[j].mark.Start {
			return targets[i].mark.Start < targets[j].mark.Start
		}
		if targets[i].mark.End != targets[j].mark.End {
			return targets[i].mark.End < targets[j].mark.End
		}
		return targets[i].order < targets[j].order
	})
	type choiceGroup struct {
		start   int
		end     int
		targets []choiceTarget
	}
	var groups []choiceGroup
	for _, tg := range targets {
		if n := len(groups); n > 0 && groups[n-1].start == tg.mark.Start && groups[n-1].end == tg.mark.End {
			groups[n-1].targets = append(groups[n-1].targets, tg)
			continue
		}
		groups = append(groups, choiceGroup{start: tg.mark.Start, end: tg.mark.End, targets: []choiceTarget{tg}})
	}
	edits := make([]text.Edit, 0, len(groups))
	for _, g := range groups {
		edits = append(edits, text.Edit{Start: g.start, End: g.end, Text: strings.Repeat(choice, len(g.targets))})
	}
	a.snippetApplyingChoice = true
	ok := a.apply(edits)
	a.snippetApplyingChoice = false
	if !ok {
		return
	}
	b := sess.Buffer
	ms := b.Marks()
	for _, g := range groups {
		if len(g.targets) <= 1 {
			continue
		}
		cur, ok := ms.Get(g.targets[0].mark.ID)
		if !ok {
			continue
		}
		for j, tg := range g.targets {
			ms.SetSpan(tg.mark.ID, cur.Start+j*len(choice), cur.Start+(j+1)*len(choice))
		}
	}
	// Re-select all live marks of the active stop while keeping ChoiceOpen.
	marks, _ = sess.liveMarksForIndex(activeIdx)
	sort.SliceStable(marks, func(i, j int) bool {
		if marks[i].Start != marks[j].Start {
			return marks[i].Start < marks[j].Start
		}
		return marks[i].End < marks[j].End
	})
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
	sess.saveMarkSnapshot()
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
	if d == nil || len(a.snippetStack) == 0 || a.snippetSyncing {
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
		inUndoRedo := a.snippetInUndoRedo || b.LastOpWasUndoRedo()
		if inUndoRedo {
			sess.restoreMarkSnapshot()
		} else {
			if isTop && !a.snippetApplyingChoice && a.view() == sess.View {
				a.syncCoincidentActiveMirrors(sess)
			}
			if a.view() == sess.View {
				a.syncAncestorSnippetMirrors(sess)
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
		if !inUndoRedo {
			sess.saveMarkSnapshot()
		}
	}
}

// syncCoincidentActiveMirrors expands coincident empty mirrors of the active
// tabstop (such as fn($1$1)$0) whose selections were collapsed into one cursor
// by NormalizeSelections, duplicating the inserted text in order and folding
// the extra copies into the active undo transaction.
func (a *App) syncCoincidentActiveMirrors(sess *snippetSession) bool {
	if sess == nil || sess.Buffer == nil || sess.View == nil || sess.ActivePos < 0 || sess.ActivePos >= len(sess.StopOrder) {
		return false
	}
	b := sess.Buffer
	ms := b.Marks()
	activeIdx := sess.StopOrder[sess.ActivePos]
	if activeIdx <= 0 {
		return false
	}

	type activeRef struct {
		refIdx int
		mark   text.Mark
		ref    *snippetMarkRef
	}
	var refs []activeRef
	for ri := range sess.Marks {
		ref := &sess.Marks[ri]
		if ref.Dead || ref.Index != activeIdx {
			continue
		}
		m, ok := ms.Get(ref.MarkID)
		if !ok {
			ref.Dead = true
			continue
		}
		refs = append(refs, activeRef{refIdx: ri, mark: m, ref: ref})
	}
	if len(refs) < 2 {
		return false
	}
	sort.SliceStable(refs, func(i, j int) bool {
		if refs[i].ref.LastStart != refs[j].ref.LastStart {
			return refs[i].ref.LastStart < refs[j].ref.LastStart
		}
		if refs[i].ref.LastEnd != refs[j].ref.LastEnd {
			return refs[i].ref.LastEnd < refs[j].ref.LastEnd
		}
		return refs[i].ref.Order < refs[j].ref.Order
	})

	type coincidentGroup struct {
		start int
		end   int
		piece string
		refs  []activeRef
	}
	var groups []coincidentGroup
	for i := 0; i < len(refs); {
		j := i + 1
		for j < len(refs) &&
			refs[j].ref.LastStart == refs[i].ref.LastStart &&
			refs[j].ref.LastEnd == refs[i].ref.LastEnd &&
			refs[j].mark.Start == refs[i].mark.Start &&
			refs[j].mark.End == refs[i].mark.End {
			j++
		}
		if j-i >= 2 && refs[i].ref.LastStart == refs[i].ref.LastEnd && refs[i].mark.End > refs[i].mark.Start {
			s, e := refs[i].mark.Start, refs[i].mark.End
			groups = append(groups, coincidentGroup{
				start: s,
				end:   e,
				piece: b.Slice(s, e),
				refs:  refs[i:j],
			})
		}
		i = j
	}
	if len(groups) == 0 {
		return false
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return groups[i].start < groups[j].start
	})

	edits := make([]text.Edit, 0, len(groups))
	for _, g := range groups {
		edits = append(edits, text.Edit{
			Start: g.end,
			End:   g.end,
			Text:  strings.Repeat(g.piece, len(g.refs)-1),
		})
	}

	// Build expanded selections: each collapsed cursor inside a coincident group
	// expands into one cursor per mirror occurrence at the same relative offset.
	newSels := make([]text.Selection, 0, len(sess.View.Selections)+len(refs))
	groupBase := make([]int, len(groups))
	delta := 0
	for gi, g := range groups {
		groupBase[gi] = g.start + delta
		delta += len(g.piece) * (len(g.refs) - 1)
	}
	for _, sel := range sess.View.Selections {
		lo, hi := sel.Range()
		expanded := false
		for gi, g := range groups {
			if lo >= g.start && hi <= g.end {
				relA := sel.Anchor - g.start
				relH := sel.Head - g.start
				step := len(g.piece)
				base := groupBase[gi]
				for k := range g.refs {
					newSels = append(newSels, text.Selection{
						Anchor: base + k*step + relA,
						Head:   base + k*step + relH,
					})
				}
				expanded = true
				break
			}
		}
		if !expanded {
			newSels = append(newSels, text.Selection{
				Anchor: text.MapOffsetGravity(sel.Anchor, edits, false),
				Head:   text.MapOffsetGravity(sel.Head, edits, false),
			})
		}
	}
	newSels = text.NormalizeSelections(newSels)

	// Protect non-ancestor sibling marks that start at g.end so they shift right
	// cleanly after the inserted copies, while ancestors expand to include them.
	ancestorOrGroup := make(map[int]bool, len(refs))
	for _, g := range groups {
		for _, ar := range g.refs {
			cur := ar.refIdx
			for steps := 0; cur >= 0 && cur < len(sess.Marks) && steps <= len(sess.Marks); steps++ {
				ancestorOrGroup[cur] = true
				cur = sess.Marks[cur].Parent
			}
		}
	}
	for ri := range sess.Marks {
		ref := &sess.Marks[ri]
		if ref.Dead || ancestorOrGroup[ri] {
			continue
		}
		m, ok := ms.Get(ref.MarkID)
		if !ok {
			ref.Dead = true
			continue
		}
		for _, g := range groups {
			if m.Start == g.end {
				ms.SetGravity(ref.MarkID, true, true)
				break
			}
		}
	}

	if !b.AmendLastTransaction(edits, newSels) {
		return false
	}
	// Assign exact non-overlapping spans to each expanded coincident mirror mark.
	for gi, g := range groups {
		base := groupBase[gi]
		step := len(g.piece)
		for k, ar := range g.refs {
			ms.SetSpan(ar.mark.ID, base+k*step, base+(k+1)*step)
		}
	}
	sess.View.Selections = newSels
	sess.View.Clamp()

	a.snippetSyncing = true
	a.syncDocumentChange(sess.Doc, true)
	a.snippetSyncing = false
	return true
}

// syncAncestorSnippetMirrors propagates edits made inside a nested tabstop
// (e.g. $2 inside ${1:${2:key}}) to all outer mirrors of its ancestor
// tabstops ($1) and folds them into the same undo transaction.
func (a *App) syncAncestorSnippetMirrors(sess *snippetSession) bool {
	if sess == nil || sess.Buffer == nil || sess.View == nil || sess.ActivePos < 0 || sess.ActivePos >= len(sess.StopOrder) {
		return false
	}
	b := sess.Buffer
	ms := b.Marks()
	activeIdx := sess.StopOrder[sess.ActivePos]
	if activeIdx <= 0 {
		return false
	}

	activeRefSet := make(map[int]bool)
	ancestorRefSet := make(map[int]bool)
	ancestorByIndex := make(map[int]int)
	var ancestorIndexOrder []int
	for ri := range sess.Marks {
		ref := &sess.Marks[ri]
		if ref.Dead || ref.Index != activeIdx {
			continue
		}
		activeRefSet[ri] = true
		cur := ref.Parent
		for steps := 0; cur >= 0 && cur < len(sess.Marks) && steps <= len(sess.Marks); steps++ {
			if !sess.Marks[cur].Dead {
				ancestorRefSet[cur] = true
				ancStop := sess.Marks[cur].Index
				if ancStop > 0 {
					if _, exists := ancestorByIndex[ancStop]; !exists {
						ancestorByIndex[ancStop] = cur
						ancestorIndexOrder = append(ancestorIndexOrder, ancStop)
					}
				}
			}
			cur = sess.Marks[cur].Parent
		}
	}
	if len(ancestorByIndex) == 0 {
		return false
	}

	// Collect protected spans (active marks and ancestor placeholders) so mirrors
	// never overlap them.
	type spanRange struct{ start, end int }
	var protected []spanRange
	for ri := range activeRefSet {
		if m, ok := ms.Get(sess.Marks[ri].MarkID); ok {
			protected = append(protected, spanRange{m.Start, m.End})
		}
	}
	for ri := range ancestorRefSet {
		if m, ok := ms.Get(sess.Marks[ri].MarkID); ok {
			protected = append(protected, spanRange{m.Start, m.End})
		}
	}
	overlapsProtected := func(s, e int) bool {
		for _, pr := range protected {
			if s == e && pr.start == pr.end {
				if s == pr.start {
					return true
				}
			} else if s < pr.end && e > pr.start {
				return true
			}
		}
		return false
	}

	type mirrorUpdate struct {
		refIdx int
		markID uint64
		order  int
		start  int
		end    int
		text   string
	}
	var updates []mirrorUpdate
	for _, ancStop := range ancestorIndexOrder {
		ancRefIdx := ancestorByIndex[ancStop]
		ancMark, ok := ms.Get(sess.Marks[ancRefIdx].MarkID)
		if !ok {
			continue
		}
		wantText := b.Slice(ancMark.Start, ancMark.End)
		for ri := range sess.Marks {
			ref := &sess.Marks[ri]
			if ref.Dead || ref.Index != ancStop || ancestorRefSet[ri] || activeRefSet[ri] {
				continue
			}
			// Skip any mark nested inside an active or ancestor placeholder.
			nestedInProtected := false
			for ari := range ancestorRefSet {
				if sess.isAncestor(ari, ri) {
					nestedInProtected = true
					break
				}
			}
			if nestedInProtected {
				continue
			}
			m, ok := ms.Get(ref.MarkID)
			if !ok {
				ref.Dead = true
				continue
			}
			if overlapsProtected(m.Start, m.End) {
				continue
			}
			if b.Slice(m.Start, m.End) == wantText {
				continue
			}
			updates = append(updates, mirrorUpdate{
				refIdx: ri,
				markID: ref.MarkID,
				order:  ref.Order,
				start:  m.Start,
				end:    m.End,
				text:   wantText,
			})
		}
	}
	if len(updates) == 0 {
		return false
	}

	// Sort wider outer mirrors before any nested mirror, and preserve snippet order
	// for coincident mirrors at the same span.
	sort.SliceStable(updates, func(i, j int) bool {
		if updates[i].start != updates[j].start {
			return updates[i].start < updates[j].start
		}
		if updates[i].end != updates[j].end {
			return updates[i].end > updates[j].end
		}
		return updates[i].order < updates[j].order
	})

	type mirrorGroup struct {
		start    int
		end      int
		combined string
		items    []mirrorUpdate
	}
	var groups []mirrorGroup
	for _, u := range updates {
		if n := len(groups); n > 0 {
			prev := &groups[n-1]
			if u.start == prev.start && u.end == prev.end && u.start == u.end {
				prev.items = append(prev.items, u)
				prev.combined += u.text
				continue
			}
			if u.start < prev.end || (u.start == prev.start && u.end <= prev.end) {
				// Contained within or overlapping a wider outer mirror update.
				continue
			}
		}
		groups = append(groups, mirrorGroup{
			start:    u.start,
			end:      u.end,
			combined: u.text,
			items:    []mirrorUpdate{u},
		})
	}
	if len(groups) == 0 {
		return false
	}

	edits := make([]text.Edit, len(groups))
	targetMarks := make(map[uint64]bool, len(updates))
	for gi, g := range groups {
		edits[gi] = text.Edit{Start: g.start, End: g.end, Text: g.combined}
		for _, it := range g.items {
			targetMarks[it.markID] = true
		}
	}

	// Set safe gravities around mirror edits so adjacent marks (including the
	// active placeholder if it touches a mirror) never absorb the mirror text.
	for ri := range sess.Marks {
		ref := &sess.Marks[ri]
		if ref.Dead {
			continue
		}
		if targetMarks[ref.MarkID] {
			ms.SetGravity(ref.MarkID, false, true)
			continue
		}
		m, ok := ms.Get(ref.MarkID)
		if !ok {
			ref.Dead = true
			continue
		}
		rg, erg := false, true
		for _, g := range groups {
			minOrder := g.items[0].order
			maxOrder := g.items[len(g.items)-1].order
			if m.Start == m.End {
				if m.Start == g.start && g.start == g.end {
					if ref.Order > maxOrder {
						rg, erg = true, true
					} else if ref.Order < minOrder {
						rg, erg = false, false
					}
				} else if m.Start == g.start {
					rg, erg = false, false
				} else if m.Start == g.end {
					rg, erg = true, true
				}
			} else {
				if m.End == g.start {
					erg = false
				}
				if m.Start == g.end {
					rg = true
				}
			}
		}
		ms.SetGravity(ref.MarkID, rg, erg)
	}
	if sess.SpanMarkID != 0 {
		ms.SetGravity(sess.SpanMarkID, false, true)
	}

	newAfter := make([]text.Selection, len(sess.View.Selections))
	for i, sel := range sess.View.Selections {
		newAfter[i] = text.Selection{
			Anchor: text.MapOffsetGravity(sel.Anchor, edits, false),
			Head:   text.MapOffsetGravity(sel.Head, edits, false),
		}
	}

	if !b.AmendLastTransaction(edits, newAfter) {
		return false
	}

	// Assign exact spans for any coalesced coincident mirror group.
	delta := 0
	for _, g := range groups {
		if len(g.items) > 1 {
			pos := g.start + delta
			for _, it := range g.items {
				ms.SetSpan(it.markID, pos, pos+len(it.text))
				pos += len(it.text)
			}
		}
		delta += len(g.combined) - (g.end - g.start)
	}

	sess.View.Selections = newAfter
	sess.View.Clamp()

	a.snippetSyncing = true
	a.syncDocumentChange(sess.Doc, true)
	a.snippetSyncing = false
	return true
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
	if top := a.activeSnippet(); top != nil {
		top.applyGravities()
	}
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
