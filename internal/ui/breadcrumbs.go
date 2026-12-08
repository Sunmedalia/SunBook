package ui

import (
	"path/filepath"
	"strings"

	"sunbook/internal/editor"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

const breadcrumbSeparator = " › "

type breadcrumbSegment struct {
	text string
	kind string // "dir", "file", "symbol", "untitled", "ellipsis"
}

func (a *App) enclosingSymbols(d *editor.Document, offset int) []syntax.SymbolCrumb {
	if d == nil {
		return nil
	}
	st := a.syntaxDocs[d]
	if st == nil {
		return nil
	}
	if st.doc != nil {
		syms := st.doc.EnclosingSymbols(offset)
		st.lastSymbols = syms
		return syms
	}
	if a.highlightRunning[d] {
		return st.lastSymbols
	}
	return nil
}

func (a *App) breadcrumbSegments(v *editor.View) []breadcrumbSegment {
	if v == nil || v.Doc == nil {
		return nil
	}
	d := v.Doc
	syms := a.enclosingSymbols(d, v.Head())
	var segs []breadcrumbSegment
	if d.Path == "" {
		if len(syms) == 0 {
			return []breadcrumbSegment{{text: "Untitled — Ctrl+S to save", kind: "untitled"}}
		}
		segs = append(segs, breadcrumbSegment{text: "Untitled", kind: "file"})
	} else {
		displayPath := d.Path
		if rel, err := filepath.Rel(a.root, d.Path); err == nil && rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			displayPath = rel
		}
		rawParts := strings.Split(filepath.ToSlash(displayPath), "/")
		var parts []string
		for _, p := range rawParts {
			if p != "" && p != "." {
				parts = append(parts, p)
			}
		}
		if len(parts) == 0 {
			parts = []string{d.Name()}
		}
		for i, p := range parts {
			kind := "dir"
			if i == len(parts)-1 {
				kind = "file"
			}
			segs = append(segs, breadcrumbSegment{text: p, kind: kind})
		}
	}
	for _, s := range syms {
		if s.Name != "" {
			segs = append(segs, breadcrumbSegment{text: s.Name, kind: "symbol"})
		}
	}
	return segs
}

func breadcrumbWidth(segs []breadcrumbSegment) int {
	if len(segs) == 0 {
		return 0
	}
	sepW := text.Width(breadcrumbSeparator, 4)
	total := 0
	for i, seg := range segs {
		if i > 0 {
			total += sepW
		}
		total += text.Width(seg.text, 4)
	}
	return total
}

func fitBreadcrumbSegments(segs []breadcrumbSegment, maxWidth int) []breadcrumbSegment {
	if maxWidth <= 0 || len(segs) == 0 {
		return nil
	}
	if breadcrumbWidth(segs) <= maxWidth {
		return segs
	}
	// First collapse leading directory segments into a single "…" crumb.
	fileIdx := -1
	for i, seg := range segs {
		if seg.kind == "file" {
			fileIdx = i
			break
		}
	}
	work := append([]breadcrumbSegment(nil), segs...)
	if fileIdx > 0 {
		for drop := 1; drop <= fileIdx; drop++ {
			candidate := make([]breadcrumbSegment, 0, 1+len(segs)-drop)
			candidate = append(candidate, breadcrumbSegment{text: "…", kind: "ellipsis"})
			candidate = append(candidate, segs[drop:]...)
			work = candidate
			if breadcrumbWidth(work) <= maxWidth {
				return work
			}
		}
		// Drop the ellipsis too if keeping just file + symbols fits better.
		work = append([]breadcrumbSegment(nil), segs[fileIdx:]...)
		if breadcrumbWidth(work) <= maxWidth {
			return work
		}
	}
	// If multiple symbols still overflow, drop outer symbols first to preserve
	// the file name and innermost enclosing symbol.
	for len(work) > 2 && work[1].kind == "symbol" && breadcrumbWidth(work) > maxWidth {
		work = append(work[:1], work[2:]...)
	}
	return work
}

func (a *App) editorHeaderRow() int {
	if !a.zen {
		return 2
	}
	if a.comparing() || a.pluginPreview() != nil {
		return 2
	}
	if a.split && a.rects[1].W > 0 {
		return 0
	}
	return -1
}

func (a *App) drawBreadcrumbs() {
	headerY := a.editorHeaderRow()
	if headerY < 0 {
		return
	}
	if a.split && a.rects[1].W > 0 {
		a.drawPaneBreadcrumbs(rect{a.rects[0].X, headerY, a.rects[0].W, 1}, 0, a.active == 0, true)
		a.put(a.rects[1].X-1, headerY, 1, "│", a.base.Foreground(a.colors.border))
		a.drawPaneBreadcrumbs(rect{a.rects[1].X, headerY, a.rects[1].W, 1}, 1, a.active == 1, true)
		return
	}
	a.drawPaneBreadcrumbs(rect{a.editorArea.X, headerY, a.editorArea.W, 1}, a.active, true, false)
}

func (a *App) drawPaneBreadcrumbsFor(p *pane) {
	if p == nil || p.Kind != paneEditor || p.HeaderRect.W <= 0 || p.HeaderRect.H <= 0 {
		return
	}
	multiEditor := len(a.editorPanes()) > 1
	isActive := p.ID == a.activeEditorID
	a.drawPaneBreadcrumbsView(p.HeaderRect, p.activeView(), isActive, multiEditor)
}

func (a *App) drawPaneBreadcrumbs(r rect, group int, active, split bool) {
	a.drawPaneBreadcrumbsView(r, a.views[group], active, split)
}

func (a *App) drawPaneBreadcrumbsView(r rect, v *editor.View, active, split bool) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	headerBase := a.base
	x := r.X + 1
	if split && active {
		if !a.usesTerminalPalette() {
			headerBase = a.base.Background(mix(a.base.GetBackground(), a.accent.GetForeground(), 10))
		}
		a.fill(r, headerBase)
		a.put(r.X, r.Y, 1, "▎", headerBase.Foreground(a.accent.GetForeground()).Bold(true))
		x = r.X + 2
	} else {
		a.fill(r, headerBase)
	}
	limit := r.X + r.W - 1
	avail := limit - x
	if avail <= 0 {
		return
	}
	if v != nil && a.isPreviewDoc(v.Doc) && !a.readOnly {
		const badge = "Read-Only"
		badgeW := text.Width(badge, 4)
		if avail-badgeW-2 >= 12 {
			bx := limit - badgeW
			badgeStyle := headerBase.Foreground(a.colors.warning)
			if split && !active {
				badgeStyle = headerBase.Foreground(a.colors.muted)
				if a.usesTerminalPalette() {
					badgeStyle = badgeStyle.Dim(true)
				}
			}
			a.put(bx, r.Y, badgeW, badge, badgeStyle)
			if !split || active {
				a.buttons = append(a.buttons, button{rect: rect{bx, r.Y, badgeW, 1}, Command: "file.editPreview", Hint: "Read-only preview · click here, the file, or the tab again to edit"})
			}
			limit = bx - 2
			avail = limit - x
		}
	}
	segs := fitBreadcrumbSegments(a.breadcrumbSegments(v), avail)
	if len(segs) == 0 {
		return
	}
	font := a.fontDisplay()
	sepW := text.Width(breadcrumbSeparator, 4)
	sepStyle := headerBase.Foreground(a.colors.disabled)
	if a.usesTerminalPalette() {
		sepStyle = headerBase.Foreground(a.colors.border).Dim(true)
	}
	for i, seg := range segs {
		if x >= limit {
			break
		}
		if i > 0 {
			if limit-x <= sepW {
				break
			}
			a.put(x, r.Y, sepW, breadcrumbSeparator, sepStyle)
			x += sepW
		}
		st := headerBase.Foreground(a.colors.muted)
		if split && !active {
			if seg.kind == "dir" || seg.kind == "ellipsis" {
				st = headerBase.Foreground(a.colors.disabled)
			}
			if a.usesTerminalPalette() {
				st = st.Dim(true)
			}
		} else {
			switch seg.kind {
			case "file":
				st = headerBase.Foreground(a.base.GetForeground())
			case "symbol":
				st = headerBase.Foreground(a.accent.GetForeground())
			}
			st = styleBreadcrumbSegment(st, seg.kind, i == len(segs)-1, split, a.accent.GetForeground(), font)
		}
		rem := limit - x
		label := fitLabel(seg.text, rem)
		w := text.Width(label, 4)
		a.put(x, r.Y, rem, label, st)
		x += w
	}
}

func (a *App) breadcrumbMouse(x, y int, fresh bool) bool {
	if a.comparing() || a.pluginPreview() != nil {
		return false
	}
	for _, p := range a.visiblePanes() {
		if p.Kind != paneEditor || p.HeaderRect.H == 0 || !p.HeaderRect.contains(x, y) {
			continue
		}
		if !fresh {
			if len(a.visiblePanes()) > 1 {
				a.hoverHint = "Click to focus pane · Drag header to move, swap, or split pane"
			}
			return true
		}
		a.setActivePane(p)
		a.dismissCompletion()
		if len(a.visiblePanes()) > 1 {
			a.tabDrag = &tabDragState{
				Kind:         dragPane,
				Label:        paneDisplayLabel(p, a.effectiveShell()),
				SourcePaneID: p.ID,
				SourceGroup:  a.legacyGroupIndex(p),
				StartX:       x,
				StartY:       y,
				CursorX:      x,
				CursorY:      y,
				Slot:         -1,
				Group:        -1,
			}
		}
		return true
	}
	return false
}
