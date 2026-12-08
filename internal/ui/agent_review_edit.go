package ui

import (
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

// enterReviewInlineEdit enters live in-place editing directly inside the aggregated
// multi-file review surface, delegating edits to the real backing *editor.Document.
func (a *App) enterReviewInlineEdit(targetRowIdx int) {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	if st.ViewMode == "split" {
		st.ViewMode = "unified"
		a.rebuildReviewRows()
	}
	if len(st.Rows) == 0 {
		return
	}
	rowIdx := targetRowIdx
	if rowIdx < 0 || rowIdx >= len(st.Rows) {
		rowIdx = a.findEditableRowForSelectedHunk()
	}
	if rowIdx < 0 || rowIdx >= len(st.Rows) {
		a.notify("No editable line in current hunk (file may be deleted or binary)")
		return
	}
	row := st.Rows[rowIdx]
	if row.Kind != reviewRowAdded && row.Kind != reviewRowContext {
		rowIdx = a.findEditableRowNear(rowIdx, row.FileIdx)
		if rowIdx < 0 {
			a.notify("No editable line in this hunk")
			return
		}
		row = st.Rows[rowIdx]
	}
	if row.FileIdx < 0 || row.FileIdx >= len(st.Session.Files) {
		return
	}
	rf := st.Session.Files[row.FileIdx]
	if rf.Binary {
		a.notify("Cannot edit binary file in-place")
		return
	}
	if rf.BaseUnavailable {
		a.notify("Baseline unavailable; press o to open in a normal editor tab")
		return
	}
	if rf.ExternalConflict {
		a.notify("Resolve external conflict ([l] Load Disk / [m] Keep Mine) before editing in-place")
		return
	}
	doc, err := a.reviewDocForFile(rf)
	if err != nil {
		a.showError(err)
		return
	}
	v := editor.NewView(doc)
	targetLine := max(0, min(row.NewNum-1, doc.Buffer.LineCount()-1))
	v.Set(doc.Buffer.LineStart(targetLine), false)

	st.Editing = true
	st.EditPath = rf.AbsPath
	st.EditDoc = doc
	st.EditView = v
	st.SelectedFile = row.FileIdx
	a.focus = "agentReviewEdit"
	a.ensureReviewEditCursorVisible()
	a.invalidate()
}

func (a *App) exitReviewInlineEdit() {
	if a.agentReview == nil || !a.agentReview.Editing {
		return
	}
	a.flushReviewEditRecompute(true)
	if a.agentReview.EditView != nil {
		a.agentReview.EditView.Close()
	}
	a.agentReview.Editing = false
	a.agentReview.EditPath = ""
	a.agentReview.EditDoc = nil
	a.agentReview.EditView = nil
	if a.focus == "agentReviewEdit" {
		if a.agentReview.Active {
			a.focus = "agentReview"
		} else {
			a.focus = "editor"
		}
	}
	a.invalidate()
}

func (a *App) findEditableRowForSelectedHunk() int {
	st := a.agentReview
	if len(st.HunkAnchors) > 0 && st.SelectedHunk >= 0 && st.SelectedHunk < len(st.HunkAnchors) {
		anc := st.HunkAnchors[st.SelectedHunk]
		return a.findEditableRowNear(anc.RowIdx+1, anc.FileIdx)
	}
	return a.findEditableRowNear(st.Top, st.SelectedFile)
}

func (a *App) findEditableRowNear(startIdx, fileIdx int) int {
	st := a.agentReview
	if startIdx < 0 {
		startIdx = 0
	}
	// Prefer an added line in the same file first, then any context line in the same file.
	for i := startIdx; i < len(st.Rows); i++ {
		r := st.Rows[i]
		if r.FileIdx != fileIdx {
			break
		}
		if r.Kind == reviewRowAdded && r.NewNum > 0 {
			return i
		}
	}
	for i := startIdx; i < len(st.Rows); i++ {
		r := st.Rows[i]
		if r.FileIdx != fileIdx {
			break
		}
		if r.Kind == reviewRowContext && r.NewNum > 0 {
			return i
		}
	}
	for i := min(startIdx, len(st.Rows)-1); i >= 0; i-- {
		r := st.Rows[i]
		if r.FileIdx == fileIdx && (r.Kind == reviewRowAdded || r.Kind == reviewRowContext) && r.NewNum > 0 {
			return i
		}
	}
	return -1
}

// agentReviewEditKey routes live keyboard editing directly onto st.EditDoc / st.EditView,
// preserving full undo/redo, clipboard, and debounced hunk recomputation.
func (a *App) agentReviewEditKey(e *tcell.EventKey, name string) {
	st := a.agentReview
	if st == nil || !st.Editing || st.EditDoc == nil || st.EditView == nil {
		a.exitReviewInlineEdit()
		return
	}
	doc := st.EditDoc
	v := st.EditView
	b := doc.Buffer

	switch name {
	case "escape":
		a.exitReviewInlineEdit()
		return
	case "ctrl+s":
		a.flushReviewEditRecompute(true)
		a.recordSelfWrite(doc.Path, []byte(b.String()))
		if err := doc.Save(false); err != nil {
			a.showError(err)
			return
		}
		a.recordSelfWriteDoc(doc)
		a.saved(doc)
		a.notify("Saved " + doc.Name())
		a.refreshGit()
		return
	case "ctrl+z":
		if v.Undo(false) {
			a.changed(doc)
			a.scheduleReviewEditRecompute()
		}
		return
	case "ctrl+y", "ctrl+shift+z":
		if v.Undo(true) {
			a.changed(doc)
			a.scheduleReviewEditRecompute()
		}
		return
	case "left":
		v.Move(-1, 0, false, false, a.docTabSize(doc))
	case "right":
		v.Move(1, 0, false, false, a.docTabSize(doc))
	case "ctrl+left":
		v.Move(-1, 0, false, true, a.docTabSize(doc))
	case "ctrl+right":
		v.Move(1, 0, false, true, a.docTabSize(doc))
	case "up":
		v.Move(0, -1, false, false, a.docTabSize(doc))
	case "down":
		v.Move(0, 1, false, false, a.docTabSize(doc))
	case "home":
		row, _ := b.Position(v.Head())
		v.Set(b.LineStart(row), false)
	case "end":
		row, _ := b.Position(v.Head())
		v.Set(b.LineStart(row)+len(b.Line(row)), false)
	case "backspace", "backspace2":
		if v.Delete(true, false) {
			a.changed(doc)
			a.scheduleReviewEditRecompute()
		}
	case "delete":
		if v.Delete(false, false) {
			a.changed(doc)
			a.scheduleReviewEditRecompute()
		}
	case "enter":
		if v.Insert("\n") {
			a.changed(doc)
			a.scheduleReviewEditRecompute()
		}
	case "tab":
		ins := "\t"
		if doc.Settings.InsertSpaces {
			ins = strings.Repeat(" ", max(1, a.docTabSize(doc)))
		}
		if v.Insert(ins) {
			a.changed(doc)
			a.scheduleReviewEditRecompute()
		}
	case "ctrl+c":
		row, _ := b.Position(v.Head())
		a.writeClipboard(b.Line(row), false)
	case "ctrl+x":
		row, _ := b.Position(v.Head())
		lineStart := b.LineStart(row)
		lineText := b.Line(row)
		end := lineStart + len(lineText)
		if end < b.Len() && b.ByteAt(end) == '\n' {
			end++
			lineText += "\n"
		}
		a.writeClipboard(lineText, true)
		if v.ReplaceRanges([]text.Selection{{Anchor: lineStart, Head: end}}, "") {
			a.changed(doc)
			a.scheduleReviewEditRecompute()
		}
	case "ctrl+v":
		a.readClipboard()
		return
	default:
		if e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 && e.Str() != "" {
			s := e.Str()
			if a.autoPairsEnabled() && len(s) == 1 {
				ch := s[0]
				head := v.Head()
				if shouldSkipClosingDelimiter(b, head, ch) {
					v.Set(head+1, false)
					a.ensureReviewEditCursorVisible()
					return
				}
				if closer, ok := autoPairClosing(ch); ok && shouldAutoPair(b, head, ch) {
					if v.Insert(string([]byte{ch, closer})) {
						v.Set(v.Head()-1, false)
						a.changed(doc)
						a.scheduleReviewEditRecompute()
						a.ensureReviewEditCursorVisible()
						return
					}
				}
			}
			if v.Insert(s) {
				a.changed(doc)
				a.scheduleReviewEditRecompute()
			}
		}
	}
	a.ensureReviewEditCursorVisible()
}

func (a *App) scheduleReviewEditRecompute() {
	if a.agentReview == nil {
		return
	}
	st := a.agentReview
	if st.EditDoc != nil && st.EditDoc.Dirty() {
		a.attachReviewDocToLifecycle(st.EditDoc)
	}
	// Resolve the edited file by stable path (not slice index) so concurrent ACP
	// writes that re-sort st.Session.Files never overwrite another file's snapshot.
	if editIdx, rf := st.editFileTarget(); st.EditDoc != nil && rf != nil {
		st.SelectedFile = editIdx
		rf.CurrText = st.EditDoc.Buffer.String()
		// Sync the live line text into matching reviewDisplayRow right away.
		rowIdx, _ := st.EditDoc.Buffer.Position(st.EditView.Head())
		lineText := st.EditDoc.Buffer.Line(rowIdx)
		for i := range st.Rows {
			if st.Rows[i].FileIdx == editIdx && st.Rows[i].NewNum == rowIdx+1 &&
				(st.Rows[i].Kind == reviewRowAdded || st.Rows[i].Kind == reviewRowContext) {
				st.Rows[i].NewText = lineText
				st.Rows[i].NewSpans = nil
				break
			}
		}
	}
	st.EditRecomputeDue = time.Now().Add(reviewEditRecomputeDelay)
	a.invalidate()
}

func (a *App) nextReviewWake() time.Time {
	if a.agentReview == nil {
		return zeroTime
	}
	return a.agentReview.EditRecomputeDue
}

func (a *App) flushReviewEditRecompute(force bool) {
	st := a.agentReview
	if st == nil || st.EditRecomputeDue.IsZero() {
		return
	}
	if !force && time.Now().Before(st.EditRecomputeDue) {
		return
	}
	st.EditRecomputeDue = zeroTime
	_, rf := st.editFileTarget()
	if st.EditDoc == nil || rf == nil {
		return
	}
	rf.Recompute(st.EditDoc.Buffer.String(), true)
	delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
	a.rebuildReviewRows()
	a.ensureReviewEditCursorVisible()
	a.invalidate()
}

func (a *App) ensureReviewEditCursorVisible() {
	st := a.agentReview
	if st == nil || !st.Editing || st.EditDoc == nil || st.EditView == nil {
		return
	}
	editIdx, rf := st.editFileTarget()
	if editIdx < 0 || rf == nil {
		return
	}
	st.SelectedFile = editIdx
	curRow, _ := st.EditDoc.Buffer.Position(st.EditView.Head())
	findRow := func() int {
		for i, r := range st.Rows {
			if r.FileIdx == editIdx && r.NewNum == curRow+1 && (r.Kind == reviewRowAdded || r.Kind == reviewRowContext) {
				return i
			}
		}
		return -1
	}
	target := findRow()
	// If the cursor stepped into hidden unchanged lines across a gap, expand
	// context for the edited file so the cursor never disappears invisibly.
	if target < 0 {
		if rf.ContextLines < st.EditDoc.Buffer.LineCount() {
			rf.ContextLines = max(rf.ContextLines+20, st.EditDoc.Buffer.LineCount())
			rf.Recompute(st.EditDoc.Buffer.String(), true)
			a.rebuildReviewRows()
			target = findRow()
		}
	}
	if target < 0 {
		return
	}
	h := max(1, st.ContentRect.H)
	if target < st.Top {
		st.Top = max(0, target-2)
	} else if target >= st.Top+h {
		st.Top = max(0, target-h+3)
	}
}

func (a *App) reviewPasteText(s string) bool {
	st := a.agentReview
	if st == nil || !st.Editing || st.EditDoc == nil || st.EditView == nil {
		return false
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	if st.EditView.Insert(s) {
		a.changed(st.EditDoc)
		a.attachReviewDocToLifecycle(st.EditDoc)
		a.scheduleReviewEditRecompute()
		a.flushReviewEditRecompute(true)
	}
	return true
}

func (a *App) docLineStartOffset(doc *editor.Document, line int) int {
	if doc == nil || doc.Buffer == nil || line < 0 || line >= doc.Buffer.LineCount() {
		return 0
	}
	return doc.Buffer.LineStart(line)
}

func reviewCursorVisualCol(line string, byteCol, tabSize int) int {
	if byteCol > len(line) {
		byteCol = len(line)
	}
	return text.Column(line, byteCol, max(1, tabSize))
}
