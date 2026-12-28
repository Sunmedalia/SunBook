package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
)

// overviewKind orders scrollbar overview annotations by ascending visual priority.
type overviewKind uint8

const (
	overviewNone overviewKind = iota
	overviewDiagInfo
	overviewGitAdded
	overviewGitModified
	overviewGitDeleted
	overviewDocHighlight
	overviewCursor
	overviewFindMatch
	overviewFindActive
	overviewDiagWarning
	overviewDiagError
	overviewKindCount
)

type overviewSlot struct {
	TopKind overviewKind
	Counts  [overviewKindCount]int
}

func (s *overviewSlot) record(k overviewKind, n int) {
	if k == overviewNone || k >= overviewKindCount || n <= 0 {
		return
	}
	s.Counts[k] += n
	if k > s.TopKind {
		s.TopKind = k
	}
}

func overviewBucket(line, lineCount, barH int) int {
	if barH <= 1 || lineCount <= 1 {
		return 0
	}
	b := line * barH / lineCount
	if b < 0 {
		return 0
	}
	if b >= barH {
		return barH - 1
	}
	return b
}

func computeOverviewRuler(
	v *editor.View,
	barH int,
	diags *diagnosticCache,
	gutterDiff gitservice.GutterDiff,
	edFind *editorFindState,
	docHighlights []docHighlightSpan,
) []overviewSlot {
	return computeOverviewRulerInto(nil, v, barH, diags, gutterDiff, edFind, docHighlights)
}

func computeOverviewRulerInto(
	dst []overviewSlot,
	v *editor.View,
	barH int,
	diags *diagnosticCache,
	gutterDiff gitservice.GutterDiff,
	edFind *editorFindState,
	docHighlights []docHighlightSpan,
) []overviewSlot {
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil || barH <= 0 {
		return nil
	}
	b := v.Doc.Buffer
	lineCount := b.LineCount()
	if lineCount <= 0 {
		return nil
	}
	var slots []overviewSlot
	if cap(dst) >= barH {
		slots = dst[:barH]
		clear(slots)
	} else {
		slots = make([]overviewSlot, barH)
	}

	// 1. Git diff hunks (O(Hunks)).
	for _, h := range gutterDiff.Hunks {
		var kind overviewKind
		switch h.Kind {
		case gitservice.GutterAdded:
			kind = overviewGitAdded
		case gitservice.GutterModified:
			kind = overviewGitModified
		case gitservice.GutterDeleted:
			kind = overviewGitDeleted
		default:
			continue
		}
		b0 := overviewBucket(h.StartLine, lineCount, barH)
		b1 := overviewBucket(max(h.StartLine, h.EndLine), lineCount, barH)
		for row := b0; row <= b1; row++ {
			slots[row].record(kind, 1)
		}
	}

	// 2. Document highlights (LSP symbol occurrences).
	for _, sp := range docHighlights {
		line, _ := b.Position(max(0, min(sp.Start, b.Len())))
		slots[overviewBucket(line, lineCount, barH)].record(overviewDocHighlight, 1)
	}

	// 3. Cursors (primary + multi-cursors; sampled when > 256 for bounded frame cost).
	const maxOverviewCursorSamples = 256
	nSels := len(v.Selections)
	if nSels <= maxOverviewCursorSamples {
		for _, sel := range v.Selections {
			line, _ := b.Position(max(0, min(sel.Head, b.Len())))
			slots[overviewBucket(line, lineCount, barH)].record(overviewCursor, 1)
		}
	} else {
		// Evenly sample exactly maxOverviewCursorSamples distinct indices spanning [0, nSels-1].
		for k := 0; k < maxOverviewCursorSamples; k++ {
			idx := (k * (nSels - 1)) / (maxOverviewCursorSamples - 1)
			sel := v.Selections[idx]
			line, _ := b.Position(max(0, min(sel.Head, b.Len())))
			slots[overviewBucket(line, lineCount, barH)].record(overviewCursor, 1)
		}
	}

	// 4. In-file Find matches in O(barH * log M) via bucket binary search.
	if edFind != nil && len(edFind.Matches) > 0 {
		matches := edFind.Matches
		for row := 0; row < barH; row++ {
			// Exact inverse of overviewBucket(line, lineCount, barH) == row:
			// row*lineCount <= line*barH < (row+1)*lineCount.
			lineStart := (row*lineCount + barH - 1) / barH
			lineEnd := ((row+1)*lineCount - 1) / barH
			if lineEnd < lineStart || lineStart >= lineCount {
				continue
			}
			if lineEnd >= lineCount {
				lineEnd = lineCount - 1
			}
			offStart := b.LineStart(lineStart)
			offEnd := b.LineEnd(lineEnd)
			lo := sort.Search(len(matches), func(i int) bool {
				m := matches[i]
				return m.End > offStart || (m.Start == m.End && m.Start >= offStart)
			})
			if lo < len(matches) && matches[lo].Start <= offEnd {
				hi := sort.Search(len(matches), func(i int) bool {
					return matches[i].Start > offEnd
				})
				if hi > lo {
					slots[row].record(overviewFindMatch, hi-lo)
				}
			}
		}
		if cur, ok := edFind.activeMatch(); ok {
			line, _ := b.Position(max(0, min(cur.Start, b.Len())))
			slots[overviewBucket(line, lineCount, barH)].record(overviewFindActive, 1)
		}
	}

	// 5. Diagnostics (highest priority; project full multi-line span [first, last]).
	if diags != nil {
		for _, sp := range diags.spans {
			var kind overviewKind
			switch sp.severity {
			case 1:
				kind = overviewDiagError
			case 2:
				kind = overviewDiagWarning
			default:
				kind = overviewDiagInfo
			}
			b0 := overviewBucket(sp.first, lineCount, barH)
			b1 := overviewBucket(max(sp.first, sp.last), lineCount, barH)
			for row := b0; row <= b1; row++ {
				slots[row].record(kind, 1)
			}
		}
	}

	return slots
}

type docHighlightSpan struct {
	Start int
	End   int
	Kind  int // 1=Text, 2=Read, 3=Write
}

func (a *App) docHighlightsForDoc(d *editor.Document) []docHighlightSpan {
	return a.activeDocHighlightSpans(d)
}

func (a *App) overviewMarkerGlyphAndColor(kind overviewKind) (string, tcell.Color, bool) {
	ascii := a.effectiveActivityIcons() == "ascii"
	switch kind {
	case overviewDiagError:
		g := "▪"
		if ascii {
			g = "!"
		}
		return g, a.colors.danger, true
	case overviewDiagWarning:
		g := "▪"
		if ascii {
			g = "?"
		}
		return g, a.colors.warning, true
	case overviewDiagInfo:
		g := "▪"
		if ascii {
			g = "i"
		}
		return g, a.colors.info, false
	case overviewFindActive:
		g := "◆"
		if ascii {
			g = "*"
		}
		return g, a.colors.warning, true
	case overviewFindMatch:
		g := "▪"
		if ascii {
			g = "="
		}
		return g, a.colors.warning, false
	case overviewCursor:
		g := "─"
		if ascii {
			g = "-"
		}
		return g, a.accent.GetForeground(), true
	case overviewDocHighlight:
		g := "▫"
		if ascii {
			g = ":"
		}
		return g, a.colors.info, false
	case overviewGitAdded:
		g := "▎"
		if ascii {
			g = "+"
		}
		return g, a.colors.success, false
	case overviewGitModified:
		g := "▎"
		if ascii {
			g = "~"
		}
		return g, a.colors.info, false
	case overviewGitDeleted:
		g := "▁"
		if ascii {
			g = "_"
		}
		return g, a.colors.danger, false
	default:
		return "", tcell.ColorDefault, false
	}
}

func (a *App) drawEditorScrollbarWithOverview(
	area rect,
	v *editor.View,
	group, paneID int,
	diags *diagnosticCache,
	gutterDiff gitservice.GutterDiff,
	edFind *editorFindState,
) {
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return
	}
	total := v.Doc.Buffer.LineCount()
	if area.W <= 1 || area.H <= 0 || total <= area.H {
		return
	}
	var slots []overviewSlot
	if a.cfg.OverviewRulerEnabled() {
		var dst []overviewSlot
		if p := a.findPane(paneID); p != nil {
			dst = p.OverviewSlots
		}
		slots = computeOverviewRulerInto(dst, v, area.H, diags, gutterDiff, edFind, a.docHighlightsForDoc(v.Doc))
		if p := a.findPane(paneID); p != nil {
			p.OverviewSlots = slots
		}
	}
	bar := contentScrollbar{
		rect:     rect{area.X + area.W - 1, area.Y, 1, area.H},
		Top:      &v.Top,
		Total:    total,
		Kind:     "editor",
		Group:    group,
		PaneID:   paneID,
		Overview: slots,
	}
	a.registerScrollbar(bar)

	start, size := scrollbarThumb(bar.H, total, v.Top)
	dragging := a.scrollDrag != nil && a.scrollDrag.Top == &v.Top
	trackStyle := a.base.Foreground(a.colors.border)
	thumbStyle := a.base.Foreground(a.colors.muted)
	dragStyle := a.base.Foreground(a.accent.GetForeground())
	thumbBg := a.colors.raised
	if dragging {
		thumbBg = mix(a.base.GetBackground(), a.accent.GetForeground(), 28)
	}
	termPalette := a.usesTerminalPalette()

	for row := 0; row < bar.H; row++ {
		inThumb := row >= start && row < start+size
		var kind overviewKind
		if row < len(slots) {
			kind = slots[row].TopKind
		}
		if kind == overviewNone {
			glyph, style := "│", trackStyle
			if inThumb {
				glyph, style = "▐", thumbStyle
				if dragging {
					style = dragStyle
				}
			}
			a.put(bar.X, bar.Y+row, 1, glyph, style)
			continue
		}
		glyph, color, bold := a.overviewMarkerGlyphAndColor(kind)
		style := a.base.Foreground(color)
		if bold || dragging {
			style = style.Bold(true)
		}
		if inThumb {
			if termPalette {
				style = style.Reverse(true)
			} else {
				style = style.Background(thumbBg)
			}
		}
		a.put(bar.X, bar.Y+row, 1, glyph, style)
	}
}

func formatOverviewSlotSummary(slot overviewSlot) string {
	if slot.TopKind == overviewNone {
		return ""
	}
	var parts []string
	add := func(n int, singular, plural string) {
		if n == 1 {
			parts = append(parts, "1 "+singular)
		} else if n > 1 {
			parts = append(parts, fmt.Sprintf("%d %s", n, plural))
		}
	}
	add(slot.Counts[overviewDiagError], "error", "errors")
	add(slot.Counts[overviewDiagWarning], "warning", "warnings")
	add(slot.Counts[overviewDiagInfo], "info", "infos")
	matches := slot.Counts[overviewFindMatch]
	if matches == 0 && slot.Counts[overviewFindActive] > 0 {
		matches = 1
	}
	add(matches, "match", "matches")
	add(slot.Counts[overviewDocHighlight], "symbol", "symbols")
	gitCount := slot.Counts[overviewGitAdded] + slot.Counts[overviewGitModified] + slot.Counts[overviewGitDeleted]
	add(gitCount, "git change", "git changes")
	add(slot.Counts[overviewCursor], "cursor", "cursors")
	if len(parts) == 0 {
		return ""
	}
	return "Overview: " + strings.Join(parts, " · ")
}

func (a *App) updateScrollbarHoverHint(x, y int) {
	if a.modal != nil {
		return
	}
	for _, bar := range a.scrollbars {
		if bar.Kind != "editor" || len(bar.Overview) == 0 || !bar.contains(x, y) {
			continue
		}
		row := y - bar.Y
		if row >= 0 && row < len(bar.Overview) {
			if summary := formatOverviewSlotSummary(bar.Overview[row]); summary != "" {
				a.hoverHint = summary
			}
		}
		return
	}
}

func (a *App) toggleOverviewRuler() {
	enabled := !a.cfg.OverviewRulerEnabled()
	a.cfg.OverviewRuler = config.BoolPtr(enabled)
	a.invalidate()
	state := "on"
	if !enabled {
		state = "off"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveOverviewRuler(a.cfg.FilePath, enabled); err != nil {
			a.notify("Overview Ruler " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Overview Ruler: " + state)
}
