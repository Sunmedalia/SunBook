package ui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/review"
	"sunbook/internal/text"
)

func reviewFileVisible(st *agentReviewState, rf *review.File) bool {
	if st == nil || rf == nil {
		return false
	}
	return st.LaneFilterID == 0 || rf.LaneID == st.LaneFilterID
}

func reviewVisibleFileIndices(st *agentReviewState) []int {
	if st == nil {
		return nil
	}
	if len(st.DisplayFiles) > 0 {
		out := make([]int, 0, len(st.DisplayFiles))
		for fi, ref := range st.DisplayFiles {
			if reviewFileVisible(st, ref.File) {
				out = append(out, fi)
			}
		}
		return out
	}
	if st.Session == nil {
		return nil
	}
	out := make([]int, 0, len(st.Session.Files))
	for fi, rf := range st.Session.Files {
		if reviewFileVisible(st, rf) {
			out = append(out, fi)
		}
	}
	return out
}

func (a *App) rebuildReviewRows() {
	st := a.agentReview
	if st == nil || st.Session == nil {
		return
	}
	files := a.syncReviewDisplayFiles()
	st.Rows = st.Rows[:0]
	st.HunkAnchors = st.HunkAnchors[:0]
	if st.Editing {
		if editIdx, _ := st.editFileTarget(); editIdx >= 0 {
			st.SelectedFile = editIdx
		}
	}

	for fi, ref := range files {
		rf := ref.File
		if !reviewFileVisible(st, rf) {
			continue
		}
		st.Rows = append(st.Rows, reviewDisplayRow{
			Kind:      reviewRowFileHeader,
			FileIdx:   fi,
			HunkIdx:   -1,
			Collapsed: rf.Collapsed,
		})
		if rf.ExternalConflict {
			st.Rows = append(st.Rows, reviewDisplayRow{
				Kind:    reviewRowConflictBanner,
				FileIdx: fi,
				HunkIdx: -1,
			})
		}
		if rf.Collapsed {
			continue
		}
		if rf.BaseUnavailable {
			msg := rf.BaseUnavailableMsg
			if msg == "" {
				msg = "Baseline unavailable (>1 MiB or unreadable) · Reject disabled (use Git to revert)"
			}
			st.Rows = append(st.Rows, reviewDisplayRow{
				Kind:    reviewRowContext,
				FileIdx: fi,
				HunkIdx: -1,
				NewText: "⚠ " + msg,
			})
			continue
		}
		if rf.Binary {
			st.Rows = append(st.Rows, reviewDisplayRow{
				Kind:    reviewRowContext,
				FileIdx: fi,
				HunkIdx: -1,
				NewText: fmt.Sprintf("Binary file (%d bytes -> %d bytes)", len(rf.BaseText), len(rf.CurrText)),
			})
			continue
		}
		prevEndNew := 0
		for hi, h := range rf.Hunks {
			if hi > 0 && h.DisplayNewLo > prevEndNew {
				st.Rows = append(st.Rows, reviewDisplayRow{
					Kind:      reviewRowExpandGap,
					FileIdx:   fi,
					HunkIdx:   hi,
					HiddenCnt: h.DisplayNewLo - prevEndNew,
				})
			}
			anchorRow := len(st.Rows)
			st.HunkAnchors = append(st.HunkAnchors, reviewHunkAnchor{
				FileIdx: fi,
				HunkIdx: hi,
				RowIdx:  anchorRow,
			})
			st.Rows = append(st.Rows, reviewDisplayRow{
				Kind:    reviewRowHunkHeader,
				FileIdx: fi,
				HunkIdx: hi,
				OldNum:  h.BaseStartLine + 1,
				NewNum:  h.CurrStartLine + 1,
			})
			if st.ViewMode == "split" {
				for _, dr := range h.Rows {
					st.Rows = append(st.Rows, reviewDisplayRow{
						Kind:     reviewRowSplit,
						FileIdx:  fi,
						HunkIdx:  hi,
						OldNum:   dr.OldNum,
						NewNum:   dr.NewNum,
						OldText:  dr.OldLine,
						NewText:  dr.NewLine,
						OldSpans: dr.OldSpans,
						NewSpans: dr.NewSpans,
					})
				}
			} else {
				// Unified inline multi-buffer excerpt: emit deleted ghost lines before added lines.
				for _, dr := range h.Rows {
					switch {
					case !dr.Removed && !dr.Added:
						st.Rows = append(st.Rows, reviewDisplayRow{
							Kind:    reviewRowContext,
							FileIdx: fi,
							HunkIdx: hi,
							OldNum:  dr.OldNum,
							NewNum:  dr.NewNum,
							OldText: dr.OldLine,
							NewText: dr.NewLine,
						})
					case dr.Removed && dr.Added:
						st.Rows = append(st.Rows, reviewDisplayRow{
							Kind:     reviewRowDeleted,
							FileIdx:  fi,
							HunkIdx:  hi,
							OldNum:   dr.OldNum,
							OldText:  dr.OldLine,
							OldSpans: dr.OldSpans,
						})
						st.Rows = append(st.Rows, reviewDisplayRow{
							Kind:     reviewRowAdded,
							FileIdx:  fi,
							HunkIdx:  hi,
							NewNum:   dr.NewNum,
							NewText:  dr.NewLine,
							NewSpans: dr.NewSpans,
						})
					case dr.Removed:
						st.Rows = append(st.Rows, reviewDisplayRow{
							Kind:    reviewRowDeleted,
							FileIdx: fi,
							HunkIdx: hi,
							OldNum:  dr.OldNum,
							OldText: dr.OldLine,
						})
					case dr.Added:
						st.Rows = append(st.Rows, reviewDisplayRow{
							Kind:    reviewRowAdded,
							FileIdx: fi,
							HunkIdx: hi,
							NewNum:  dr.NewNum,
							NewText: dr.NewLine,
						})
					}
				}
			}
			prevEndNew = h.DisplayNewHi
		}
	}
}

func (a *App) clampReviewSelection() {
	st := a.agentReview
	if st == nil || st.Session == nil {
		return
	}
	files := a.syncReviewDisplayFiles()
	if len(files) == 0 {
		st.SelectedFile = 0
		st.SelectedHunk = 0
		st.Top = 0
		return
	}
	st.SelectedFile = max(0, min(st.SelectedFile, len(files)-1))
	if len(st.HunkAnchors) == 0 {
		st.SelectedHunk = 0
		if vis := reviewVisibleFileIndices(st); len(vis) > 0 {
			found := false
			for _, fi := range vis {
				if fi == st.SelectedFile {
					found = true
					break
				}
			}
			if !found {
				st.SelectedFile = vis[0]
			}
		}
	} else {
		st.SelectedHunk = max(0, min(st.SelectedHunk, len(st.HunkAnchors)-1))
		st.SelectedFile = st.HunkAnchors[st.SelectedHunk].FileIdx
	}
}

func (a *App) scrollToSelectedReviewHunk() {
	st := a.agentReview
	if st == nil || len(st.HunkAnchors) == 0 {
		return
	}
	idx := max(0, min(st.SelectedHunk, len(st.HunkAnchors)-1))
	anc := st.HunkAnchors[idx]
	st.SelectedFile = anc.FileIdx
	st.Top = max(0, anc.RowIdx-1)
}

func (a *App) reviewHighlights(rf *review.File) *reviewFileHighlight {
	st := a.agentReview
	owner := a.reviewOwnerForFile(rf)
	key := canonicalReviewKey(rf.AbsPath)
	var doc *editor.Document
	if owner != nil {
		doc = owner.Docs[key]
	}
	if doc == nil && st != nil {
		doc = st.Docs[key]
	}
	docVer := 0
	if doc != nil && doc.Buffer != nil {
		docVer = doc.Buffer.Version
	}
	if h := st.Highlights[key]; h != nil && h.themeSeq == a.themeSeq && h.currVersion == docVer && h.baseVersion == rf.BaseText {
		return h
	}
	font := a.fontDisplay()
	h := &reviewFileHighlight{
		baseVersion: rf.BaseText,
		currVersion: docVer,
		themeSeq:    a.themeSeq,
		baseSpans:   syntaxSpansWithFont(rf.RelPath, rf.BaseText, a.base, a.themeSyntax, font),
		currSpans:   syntaxSpansWithFont(rf.RelPath, rf.CurrText, a.base, a.themeSyntax, font),
		baseOffs:    computeLineByteOffsets(rf.BaseText),
		currOffs:    computeLineByteOffsets(rf.CurrText),
	}
	st.Highlights[key] = h
	return h
}

func computeLineByteOffsets(s string) []int {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	offs := make([]int, len(lines))
	pos := 0
	for i, l := range lines {
		offs[i] = pos
		pos += len(l) + 1
	}
	return offs
}

func (a *App) drawAgentReview() {
	st := a.agentReview
	if st == nil || !st.Active {
		return
	}
	area := a.editorArea
	if area.W < 12 || area.H < 4 {
		return
	}
	files := a.syncReviewDisplayFiles()
	sum := a.reviewSummaryForUI(st)

	// Row 0: Review Summary Header Bar.
	st.HeaderRect = rect{area.X, area.Y, area.W, 2}
	a.fill(st.HeaderRect, a.chrome)
	modeLabel := "Unified"
	if st.ViewMode == "split" {
		modeLabel = "Split"
	}
	agentLabel := st.Session.AgentName
	if agentLabel == "" {
		agentLabel = "Agent"
	}
	title := fmt.Sprintf(" ✦ Agent Review · %s · Base: %s · %d file(s) · %d hunk(s) (+%d -%d)",
		agentLabel, reviewBaselineLabel(st.BaselineMode), sum.PendingFiles, sum.PendingHunks, sum.Added, sum.Removed)
	if area.W < 96 && len(files) > 0 {
		title += fmt.Sprintf("  [[/] File %d/%d]", st.SelectedFile+1, len(files))
	}
	if st.Editing {
		title += " · EDITING (Esc done)"
	}
	a.put(area.X, area.Y, area.W, fitLabel(title, area.W), styleChromeHeading(a.accent.Background(a.chrome.GetBackground()), a.fontDisplay()))

	// Row 1: Action buttons bar.
	bx := area.X + 1
	addBtn := func(lbl, cmd, hint string, active bool) {
		bw := text.Width(lbl, 4) + 2
		if bx+bw > area.X+area.W-1 {
			return
		}
		a.drawButton(bx, area.Y+1, lbl, cmd, hint, active)
		bx += bw + 1
	}
	addBtn("Accept Hunk (y)", "review.acceptHunk", "Accept focused hunk", false)
	addBtn("Reject Hunk (r)", "review.rejectHunk", "Revert focused hunk in buffer", false)
	addBtn("Edit (i)", "review.editHunk", "Edit hunk in-place inside review", st.Editing)
	addBtn("Accept File (a)", "review.acceptFile", "Accept all hunks in current file", false)
	addBtn("Reject File (x)", "review.rejectFile", "Revert all hunks in current file", false)
	addBtn("Accept All (A)", "review.acceptAll", "Accept all agent changes", false)
	addBtn("Reject All (X)", "review.rejectAll", "Revert all agent changes", false)
	addBtn("Base (b)", "review.baseline", "Switch diff baseline (Turn / HEAD / INDEX)", false)
	addBtn(modeLabel+" (v)", "review.toggleMode", "Toggle Unified / Side-by-Side view", false)
	if a.acpLaneCount() > 1 {
		laneLbl := "Lane: All"
		if st.LaneFilterID > 0 {
			laneLbl = fmt.Sprintf("Lane: #%d", st.LaneFilterID)
		}
		addBtn(laneLbl, "ade.reviewFilterLane", "Toggle Agent Review filter: All Lanes / Current Lane", st.LaneFilterID > 0)
	}
	addBtn("Close (Esc)", "review.close", "Close Agent Review", false)

	bodyY := area.Y + 2
	bodyH := max(1, area.H-2)

	// Optional left Changed Files mini-list on wide terminals (>= 96 cols).
	contentX := area.X
	contentW := area.W
	if area.W >= 96 {
		listW := min(26, area.W/4)
		st.FileListRect = rect{area.X, bodyY, listW, bodyH}
		contentX = area.X + listW + 1
		contentW = max(1, area.W-listW-1)
		a.drawReviewFileList(st)
		for y := bodyY; y < bodyY+bodyH; y++ {
			a.put(area.X+listW, y, 1, "│", a.base.Foreground(a.colors.border))
		}
	} else {
		st.FileListRect = rect{}
	}
	st.ContentRect = rect{contentX, bodyY, contentW, bodyH}

	maxTop := max(0, len(st.Rows)-bodyH)
	st.Top = max(0, min(st.Top, maxTop))

	drawW := contentW
	if len(st.Rows) > bodyH && contentW > 2 {
		drawW--
	}

	editIdx, _ := st.editFileTarget()
	editLine, editCol := -1, 0
	if st.Editing && st.EditDoc != nil && st.EditView != nil && editIdx >= 0 {
		editLine, editCol = st.EditDoc.Buffer.Position(st.EditView.Head())
	}

	for yOff := 0; yOff < bodyH && st.Top+yOff < len(st.Rows); yOff++ {
		rowIdx := st.Top + yOff
		row := st.Rows[rowIdx]
		y := bodyY + yOff
		rf, owner := a.reviewFileAt(row.FileIdx)
		if rf == nil {
			continue
		}
		hl := a.reviewHighlights(rf)

		switch row.Kind {
		case reviewRowFileHeader:
			hdrBg := a.chrome
			if row.FileIdx == st.SelectedFile {
				hdrBg = a.chrome.Background(a.colors.raised)
			}
			a.fill(rect{contentX, y, drawW, 1}, hdrBg)
			arrow := "▾"
			if rf.Collapsed {
				arrow = "▸"
			}
			tag := ""
			if rf.BaseUnavailable {
				tag = " [BASE UNAVAILABLE]"
			} else if !rf.BaseExists {
				tag = " [NEW]"
			} else if !rf.CurrExists {
				tag = " [DEL]"
			}
			var doc *editor.Document
			if owner != nil {
				doc = owner.Docs[canonicalReviewKey(rf.AbsPath)]
			}
			if doc == nil {
				doc = st.Docs[canonicalReviewKey(rf.AbsPath)]
			}
			if doc != nil && doc.Dirty() {
				tag += " *"
			}
			if rf.TooLarge {
				tag += " [LARGE]"
			}
			if rf.LaneID > 0 {
				if rf.LaneTitle != "" {
					tag += " [" + rf.LaneTitle + "]"
				} else {
					tag += fmt.Sprintf(" [Lane #%d]", rf.LaneID)
				}
			}
			lbl := fmt.Sprintf(" %s %s%s   +%d -%d · %d hunk(s)   [a] Accept File  [x] Reject File  [o] Open", arrow, rf.RelPath, tag, rf.Added, rf.Removed, len(rf.Hunks))
			a.put(contentX, y, drawW, fitLabel(lbl, drawW), hdrBg.Foreground(a.accent.GetForeground()).Bold(true))

		case reviewRowConflictBanner:
			warnBg := a.base.Background(mix(a.base.GetBackground(), a.colors.warning, 20)).Foreground(a.colors.warning).Bold(true)
			a.fill(rect{contentX, y, drawW, 1}, warnBg)
			msg := " ⚠ Unsaved edits conflict with external Agent change · [l] Load Disk · [m] Keep Mine · [c] Compare"
			a.put(contentX, y, drawW, fitLabel(msg, drawW), warnBg)

		case reviewRowHunkHeader:
			isSel := st.SelectedHunk >= 0 && st.SelectedHunk < len(st.HunkAnchors) &&
				st.HunkAnchors[st.SelectedHunk].FileIdx == row.FileIdx &&
				st.HunkAnchors[st.SelectedHunk].HunkIdx == row.HunkIdx
			hStyle := a.base.Background(a.colors.inset).Foreground(a.colors.muted)
			prefix := "  "
			if isSel {
				hStyle = a.base.Background(a.colors.selection).Foreground(a.accent.GetForeground()).Bold(true)
				prefix = "▎ "
			}
			a.fill(rect{contentX, y, drawW, 1}, hStyle)
			h := rf.Hunks[row.HunkIdx]
			lbl := fmt.Sprintf("%sHunk %d/%d · L%d (+%d -%d)   [y] Accept  [r] Reject  [i] Edit",
				prefix, row.HunkIdx+1, len(rf.Hunks), h.CurrStartLine+1, h.Added, h.Removed)
			a.put(contentX, y, drawW, fitLabel(lbl, drawW), hStyle)

		case reviewRowExpandGap:
			gapStyle := a.base.Background(a.colors.inset).Foreground(a.colors.muted)
			a.fill(rect{contentX, y, drawW, 1}, gapStyle)
			a.put(contentX, y, drawW, fitLabel(fmt.Sprintf("   ··· %d unchanged lines (click or e to expand) ···", row.HiddenCnt), drawW), gapStyle)

		case reviewRowContext, reviewRowDeleted, reviewRowAdded:
			gutterW := 10
			gutterW = min(gutterW, max(4, drawW/4))
			rowStyle := a.base
			changeColor := tcell.ColorDefault
			marker := " "
			lineText := row.NewText
			spans := hl.currSpans
			wordDiff := row.NewSpans
			offset := 0
			if row.NewNum > 0 && row.NewNum-1 < len(hl.currOffs) {
				offset = hl.currOffs[row.NewNum-1]
			}

			switch row.Kind {
			case reviewRowDeleted:
				rowStyle = a.base.Background(mix(a.base.GetBackground(), a.colors.danger, 14))
				changeColor = a.colors.danger
				marker = "−"
				lineText = row.OldText
				spans = hl.baseSpans
				wordDiff = row.OldSpans
				offset = 0
				if row.OldNum > 0 && row.OldNum-1 < len(hl.baseOffs) {
					offset = hl.baseOffs[row.OldNum-1]
				}
			case reviewRowAdded:
				rowStyle = a.base.Background(mix(a.base.GetBackground(), a.colors.success, 14))
				changeColor = a.colors.success
				marker = "+"
			}

			isEditCursorRow := st.Editing && editIdx >= 0 && row.FileIdx == editIdx && row.NewNum > 0 && row.NewNum-1 == editLine &&
				(row.Kind == reviewRowAdded || row.Kind == reviewRowContext)
			if isEditCursorRow {
				rowStyle = rowStyle.Background(a.colors.line)
			}

			a.fill(rect{contentX, y, drawW, 1}, rowStyle)
			oldLbl := "    "
			if row.OldNum > 0 {
				oldLbl = fmt.Sprintf("%4d", row.OldNum)
			}
			newLbl := "    "
			if row.NewNum > 0 {
				newLbl = fmt.Sprintf("%4d", row.NewNum)
			}
			gutterText := oldLbl + " " + newLbl
			a.put(contentX, y, min(gutterW-1, len(gutterText)), gutterText, rowStyle.Foreground(a.colors.muted))
			mStyle := rowStyle
			if changeColor != tcell.ColorDefault {
				mStyle = rowStyle.Foreground(changeColor).Bold(true)
			}
			a.put(contentX+gutterW-1, y, 1, marker, mStyle)

			codeX := contentX + gutterW
			codeW := max(0, drawW-gutterW)
			a.drawComparisonLineWithDiffs(codeX, y, codeW, lineText, offset, st.Left, spans, wordDiff, changeColor, rowStyle)
			if isEditCursorRow && a.focus == "agentReviewEdit" && a.modal == nil && !(acpPermissionOverlay{}).Active(a) {
				visCol := reviewCursorVisualCol(lineText, editCol, a.docTabSize(st.EditDoc)) - st.Left
				if visCol >= 0 && visCol < codeW {
					a.screen.ShowCursor(codeX+visCol, y)
				}
			}

		case reviewRowSplit:
			half := max(1, (drawW-1)/2)
			rightX := contentX + half + 1
			rightW := max(1, drawW-half-1)
			numW := 5
			// Left (Old / Base)
			lStyle := a.base
			if row.OldNum == 0 {
				lStyle = a.base.Background(a.colors.inset)
			} else if row.OldText != row.NewText || row.NewNum == 0 {
				lStyle = a.base.Background(mix(a.base.GetBackground(), a.colors.danger, 12))
			}
			a.fill(rect{contentX, y, half, 1}, lStyle)
			if row.OldNum > 0 {
				a.put(contentX, y, numW, fmt.Sprintf("%4d ", row.OldNum), lStyle.Foreground(a.colors.muted))
				off := 0
				if row.OldNum-1 < len(hl.baseOffs) {
					off = hl.baseOffs[row.OldNum-1]
				}
				a.drawComparisonLineWithDiffs(contentX+numW, y, half-numW, row.OldText, off, st.Left, hl.baseSpans, row.OldSpans, a.colors.danger, lStyle)
			}
			a.put(contentX+half, y, 1, "│", a.base.Foreground(a.colors.border))
			// Right (New / Current)
			rStyle := a.base
			if row.NewNum == 0 {
				rStyle = a.base.Background(a.colors.inset)
			} else if row.OldText != row.NewText || row.OldNum == 0 {
				rStyle = a.base.Background(mix(a.base.GetBackground(), a.colors.success, 12))
			}
			a.fill(rect{rightX, y, rightW, 1}, rStyle)
			if row.NewNum > 0 {
				a.put(rightX, y, numW, fmt.Sprintf("%4d ", row.NewNum), rStyle.Foreground(a.colors.muted))
				off := 0
				if row.NewNum-1 < len(hl.currOffs) {
					off = hl.currOffs[row.NewNum-1]
				}
				a.drawComparisonLineWithDiffs(rightX+numW, y, rightW-numW, row.NewText, off, st.Left, hl.currSpans, row.NewSpans, a.colors.success, rStyle)
			}
		}
	}

	a.drawContentScrollbar(st.ContentRect, &st.Top, len(st.Rows), "agentReview", 0)
}

func (a *App) drawReviewFileList(st *agentReviewState) {
	r := st.FileListRect
	a.fill(r, a.chrome)
	visIdx := reviewVisibleFileIndices(st)
	a.put(r.X+1, r.Y, r.W-2, fitLabel(fmt.Sprintf("Changed Files (%d)", len(visIdx)), r.W-2), a.chrome.Foreground(a.colors.muted).Bold(true))
	bodyH := max(1, r.H-1)
	maxTop := max(0, len(visIdx)-bodyH)
	st.SidebarTop = max(0, min(st.SidebarTop, maxTop))
	for i := 0; i < bodyH && st.SidebarTop+i < len(visIdx); i++ {
		fi := visIdx[st.SidebarTop+i]
		rf, _ := a.reviewFileAt(fi)
		if rf == nil {
			continue
		}
		y := r.Y + 1 + i
		rowStyle := a.chrome
		prefix := "  "
		if fi == st.SelectedFile {
			rowStyle = a.chrome.Background(a.colors.selection).Foreground(a.accent.GetForeground()).Bold(true)
			prefix = "▸ "
		}
		a.fill(rect{r.X, y, r.W, 1}, rowStyle)
		count := strconv.Itoa(len(rf.Hunks))
		if rf.ExternalConflict {
			count = "!"
		}
		lbl := prefix + rf.RelPath
		if rf.LaneID > 0 {
			lbl += fmt.Sprintf(" #%d", rf.LaneID)
		}
		countStr := " (" + count + ")"
		cw := text.Width(countStr, 4)
		a.put(r.X, y, max(0, r.W-cw-1), fitLabel(lbl, max(0, r.W-cw-1)), rowStyle)
		a.put(r.X+r.W-cw-1, y, cw, countStr, rowStyle.Foreground(a.colors.muted))
	}
}

func (a *App) agentReviewKey(e *tcell.EventKey, name string) {
	st := a.agentReview
	if st == nil || !st.Active {
		return
	}
	if st.Editing {
		a.agentReviewEditKey(e, name)
		return
	}
	h := max(1, st.ContentRect.H)
	maxTop := max(0, len(st.Rows)-h)
	switch name {
	case "escape":
		a.closeAgentReview()
	case "up", "k":
		st.Top = max(0, st.Top-1)
	case "down", "j":
		st.Top = min(maxTop, st.Top+1)
	case "pageup":
		st.Top = max(0, st.Top-h+2)
	case "pagedown":
		st.Top = min(maxTop, st.Top+h-2)
	case "home":
		st.Top = 0
		st.Left = 0
	case "end":
		st.Top = maxTop
	case "left":
		st.Left = max(0, st.Left-8)
	case "right":
		st.Left += 8
	case "n", "alt+down":
		if len(st.HunkAnchors) > 0 {
			st.SelectedHunk = (st.SelectedHunk + 1) % len(st.HunkAnchors)
			a.scrollToSelectedReviewHunk()
		}
	case "p", "alt+up":
		if len(st.HunkAnchors) > 0 {
			st.SelectedHunk = (st.SelectedHunk - 1 + len(st.HunkAnchors)) % len(st.HunkAnchors)
			a.scrollToSelectedReviewHunk()
		}
	case "]":
		if n := len(a.reviewDisplayFiles()); n > 0 {
			a.jumpReviewToFile((st.SelectedFile + 1) % n)
		}
	case "[":
		if n := len(a.reviewDisplayFiles()); n > 0 {
			a.jumpReviewToFile((st.SelectedFile - 1 + n) % n)
		}
	case "y", "enter":
		a.reviewAcceptCurrentHunk()
	case "r", "backspace":
		a.reviewRejectCurrentHunk()
	case "a":
		a.reviewAcceptCurrentFile()
	case "x":
		a.reviewRejectCurrentFile()
	case "u":
		a.reviewUndoAccept()
	case "i":
		a.enterReviewInlineEdit(-1)
	case "v":
		a.reviewToggleViewMode()
	case "b":
		a.reviewCycleBaseline()
	case "o":
		a.reviewOpenCurrentFile()
	case "e":
		if rf, _ := a.reviewFileAt(st.SelectedFile); rf != nil {
			totalLines := max(strings.Count(rf.CurrText, "\n")+1, strings.Count(rf.BaseText, "\n")+1)
			switch {
			case rf.ContextLines < 12:
				rf.ContextLines = 12
			case rf.ContextLines < totalLines:
				rf.ContextLines = totalLines
			default:
				rf.ContextLines = review.DefaultContextLines
			}
			rf.Recompute(rf.CurrText, rf.CurrExists)
			a.rebuildReviewRows()
		}
	case "space":
		if rf, _ := a.reviewFileAt(st.SelectedFile); rf != nil {
			rf.Collapsed = !rf.Collapsed
			a.rebuildReviewRows()
		}
	case "l":
		a.reviewResolveConflict(true)
	case "m":
		a.reviewResolveConflict(false)
	case "c":
		a.reviewCompareConflict()
	case "shift+a":
		a.reviewAcceptAll()
	case "shift+x":
		a.reviewRejectAll()
	default:
		if e.Str() == "A" {
			a.reviewAcceptAll()
			return
		}
		if e.Str() == "X" {
			a.reviewRejectAll()
			return
		}
		if id := a.bindings[name]; id != "" {
			a.execute(id)
		}
	}
}

func (a *App) jumpReviewToFile(fi int) {
	st := a.agentReview
	if st == nil || fi < 0 || fi >= len(a.reviewDisplayFiles()) {
		return
	}
	st.SelectedFile = fi
	for i, anc := range st.HunkAnchors {
		if anc.FileIdx == fi {
			st.SelectedHunk = i
			break
		}
	}
	for i, r := range st.Rows {
		if r.Kind == reviewRowFileHeader && r.FileIdx == fi {
			st.Top = i
			break
		}
	}
}

func (a *App) jumpReviewToPath(absPath string) bool {
	if a.agentReview == nil || strings.TrimSpace(absPath) == "" {
		return false
	}
	targetKey := canonicalReviewKey(a.canonicalReviewPath(absPath))
	files := a.reviewDisplayFiles()
	for i, ref := range files {
		if ref.File != nil && canonicalReviewKey(ref.File.AbsPath) == targetKey {
			if a.agentReview.LaneFilterID > 0 && ref.File.LaneID != a.agentReview.LaneFilterID {
				a.agentReview.LaneFilterID = 0
				a.rebuildReviewRows()
			}
			a.jumpReviewToFile(i)
			a.invalidate()
			return true
		}
	}
	return false
}

func (a *App) agentReviewMouse(x, y, wheel int, fresh bool) bool {
	if !a.reviewingAgent() {
		return false
	}
	st := a.agentReview
	if st.FileListRect.W > 0 && st.FileListRect.contains(x, y) {
		if wheel != 0 {
			st.SidebarTop = max(0, st.SidebarTop+wheel)
		}
		if fresh {
			visIdx := reviewVisibleFileIndices(st)
			idx := st.SidebarTop + (y - st.FileListRect.Y - 1)
			if idx >= 0 && idx < len(visIdx) {
				a.exitReviewInlineEdit()
				a.focus = "agentReview"
				a.jumpReviewToFile(visIdx[idx])
			}
		}
		return true
	}
	if st.ContentRect.contains(x, y) {
		if wheel != 0 {
			maxTop := max(0, len(st.Rows)-max(1, st.ContentRect.H))
			st.Top = max(0, min(maxTop, st.Top+wheel))
		}
		if fresh {
			rowIdx := st.Top + (y - st.ContentRect.Y)
			if rowIdx >= 0 && rowIdx < len(st.Rows) {
				row := st.Rows[rowIdx]
				st.SelectedFile = row.FileIdx
				for i, anc := range st.HunkAnchors {
					if anc.FileIdx == row.FileIdx && anc.HunkIdx == row.HunkIdx {
						st.SelectedHunk = i
						break
					}
				}
				switch row.Kind {
				case reviewRowFileHeader:
					a.exitReviewInlineEdit()
					a.focus = "agentReview"
					if rf, _ := a.reviewFileAt(row.FileIdx); rf != nil {
						rf.Collapsed = !rf.Collapsed
						a.rebuildReviewRows()
					}
				case reviewRowExpandGap:
					a.exitReviewInlineEdit()
					a.focus = "agentReview"
					if rf, _ := a.reviewFileAt(row.FileIdx); rf != nil {
						totalLines := max(strings.Count(rf.CurrText, "\n")+1, strings.Count(rf.BaseText, "\n")+1)
						rf.ContextLines = min(totalLines, max(rf.ContextLines+20, row.HiddenCnt+rf.ContextLines))
						rf.Recompute(rf.CurrText, rf.CurrExists)
						a.rebuildReviewRows()
					}
				case reviewRowAdded, reviewRowContext:
					a.enterReviewInlineEdit(rowIdx)
				default:
					a.exitReviewInlineEdit()
					a.focus = "agentReview"
				}
			} else {
				a.focus = "agentReview"
			}
		}
		return true
	}
	return false
}
