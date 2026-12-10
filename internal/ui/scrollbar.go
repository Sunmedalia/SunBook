package ui

import "github.com/gdamore/tcell/v3"

type contentScrollbar struct {
	rect
	Top      *int
	Total    int
	Kind     string
	Group    int
	PaneID   int
	Overview []overviewSlot
}

type scrollbarDrag struct {
	Top  *int
	Grab int
}

type scrollbarStyle struct {
	track tcell.Style
	thumb tcell.Style
	drag  tcell.Style
}

func scrollbarThumb(height, total, top int) (int, int) {
	size := min(height, max(1, height*height/max(1, total)))
	limit := max(0, total-height)
	start := (height - size) * max(0, min(top, limit)) / max(1, limit)
	return start, size
}

func (a *App) editorScrollbarWidth(group int) int {
	v, r := a.views[group], a.rects[group]
	if v != nil && r.W > a.gutter(v)+2 && r.H > 0 && v.Doc.Buffer.LineCount() > r.H {
		return 1
	}
	return 0
}

func (a *App) editorScrollbarWidthForPane(p *pane) int {
	if p == nil || p.Kind != paneEditor {
		return 0
	}
	v, r := p.activeView(), p.BodyRect
	if v != nil && r.W > a.gutter(v)+2 && r.H > 0 && v.Doc.Buffer.LineCount() > r.H {
		return 1
	}
	return 0
}

func (a *App) drawContentScrollbarForPane(area rect, top *int, total int, kind string, group, paneID int) {
	n := len(a.scrollbars)
	sbBefore := len(a.hitboxes.Scrollbars())
	a.drawContentScrollbar(area, top, total, kind, group)
	if len(a.scrollbars) > n {
		a.scrollbars[len(a.scrollbars)-1].PaneID = paneID
	}
	if len(a.hitboxes.Scrollbars()) > sbBefore {
		a.hitboxes.SetScrollbarPaneID(len(a.hitboxes.Scrollbars())-1, paneID)
	}
}

func (a *App) drawContentScrollbar(area rect, top *int, total int, kind string, group int) {
	base := a.base
	if kind == "modal" || kind == "search" {
		base = a.chrome
	}
	a.drawContentScrollbarStyled(area, top, total, kind, group, scrollbarStyle{
		track: base.Foreground(a.colors.border),
		thumb: base.Foreground(a.colors.muted),
		drag:  base.Foreground(a.accent.GetForeground()),
	}, a.put)
}

func (a *App) drawContentScrollbarStyled(area rect, top *int, total int, kind string, group int, styles scrollbarStyle, put func(x, y, width int, s string, style tcell.Style)) {
	if area.W <= 1 || area.H <= 0 || total <= area.H {
		return
	}
	bar := contentScrollbar{rect: rect{area.X + area.W - 1, area.Y, 1, area.H}, Top: top, Total: total, Kind: kind, Group: group}
	a.registerScrollbar(bar)
	start, size := scrollbarThumb(bar.H, total, *top)
	for row := 0; row < bar.H; row++ {
		glyph, style := "│", styles.track
		if row >= start && row < start+size {
			glyph, style = "▐", styles.thumb
			if a.scrollDrag != nil && a.scrollDrag.Top == top {
				style = styles.drag
			}
		}
		put(bar.X, bar.Y+row, 1, glyph, style)
	}
}

func isModalScrollbarKind(kind string) bool {
	return kind == "modal" || kind == "modalBase"
}

func (a *App) scrollbarMouse(x, y int, pressed, fresh bool) bool {
	wantLayer := hitLayerScrollbar
	if a.modal != nil {
		wantLayer = hitLayerModalScrollbar
	}
	scrollbars := a.hitboxes.Scrollbars()
	if a.scrollDrag != nil {
		drag := a.scrollDrag
		if !pressed {
			a.scrollDrag = nil
			return true
		}
		for _, bar := range scrollbars {
			if bar.Top == drag.Top && (a.modal != nil) == isModalScrollbarKind(bar.Kind) {
				a.moveScrollbar(bar, y, drag.Grab)
				return true
			}
		}
		a.scrollDrag = nil
		return true
	}
	if !fresh {
		return false
	}
	hb, ok := a.hitboxes.HitTop(x, y, func(h Hitbox) bool {
		return h.Kind == hitScrollbar && h.Layer == wantLayer && h.ScrollIdx >= 0 && h.ScrollIdx < len(scrollbars)
	})
	if !ok {
		return false
	}
	bar := scrollbars[hb.ScrollIdx]
	start, size := scrollbarThumb(bar.H, bar.Total, *bar.Top)
	grab := y - bar.Y - start
	if grab < 0 || grab >= size {
		grab = size / 2
		a.moveScrollbar(bar, y, grab)
	}
	a.scrollDrag = &scrollbarDrag{bar.Top, grab}
	a.drag = ""
	a.dismissCompletion()
	switch bar.Kind {
	case "search":
		a.focus = "search"
	case "editor":
		if bar.PaneID != 0 {
			if p := a.findPane(bar.PaneID); p != nil {
				a.setActivePane(p)
			}
		} else {
			a.active, a.focus = bar.Group, "editor"
		}
	case "diff":
		a.comparison.Pane, a.focus = bar.Group, "diff"
	case "pluginPreview":
		a.focus = "markdown"
	case "acp":
		if bar.PaneID > 0 && a.adeMux != nil && bar.PaneID != a.adeMux.activeLaneID {
			a.switchADELane(bar.PaneID)
		}
		a.focus = "acp"
		if st := a.acpStateForCopyPane(bar.PaneID); st != nil {
			maxTop := max(0, st.totalLines-max(1, st.bodyRect.H))
			st.autoFollow = *bar.Top >= maxTop
		}
	case "adeOverview":
		a.focus = "adeOverview"
	case "settingsList", "settingsDetail":
		if bar.PaneID != 0 {
			if p := a.findPane(bar.PaneID); p != nil {
				a.activeEditorID = p.ID
				a.activePaneID = p.ID
			}
		}
		a.focus = "settings"
	case "terminal":
		if bar.PaneID != 0 {
			if p := a.findPane(bar.PaneID); p != nil {
				a.setActivePane(p)
			}
		}
		a.focus = "terminal"
	}
	return true
}

func (a *App) moveScrollbar(bar contentScrollbar, y, grab int) {
	_, size := scrollbarThumb(bar.H, bar.Total, *bar.Top)
	travel := bar.H - size
	position := max(0, min(travel, y-bar.Y-grab))
	*bar.Top = position * max(0, bar.Total-bar.H) / max(1, travel)
	if bar.Kind == "editor" {
		var p *pane
		if bar.PaneID != 0 {
			p = a.findPane(bar.PaneID)
		} else if eds := a.editorPanes(); bar.Group >= 0 && bar.Group < len(eds) {
			p = eds[bar.Group]
		}
		if p != nil {
			if v := p.activeView(); v != nil && v.Doc != nil && v.Doc.Buffer != nil {
				v.Folds.Sync(v.Doc.Buffer)
				v.Top = v.Folds.NextVisibleLine(v.Top, v.Doc.Buffer.LineCount())
				v.TopSubRow = 0
				if preview := a.pluginPreview(); preview != nil && p.ID == a.activeEditorID && preview.Outcome.doc == v.Doc {
					a.syncMarkdownPreviewFromEditor(preview, false)
				}
			}
		}
		return
	}
	if bar.Kind == "pluginPreview" {
		if preview := a.pluginPreview(); preview != nil {
			a.onPluginPreviewScrolled(preview)
		}
		return
	}
	if bar.Kind == "settingsList" {
		if a.settingsTab != nil {
			a.settingsTab.ensureSelectedVisible = false
			a.syncSettingsSelectionForNoDetailPane(a.settingsTab)
		}
		return
	}
	if bar.Kind == "acp" {
		if st := a.acpStateForCopyPane(bar.PaneID); st != nil {
			maxTop := max(0, st.totalLines-max(1, st.bodyRect.H))
			st.autoFollow = *bar.Top >= maxTop
		}
		return
	}
	if bar.Kind == "terminal" {
		if bar.PaneID != 0 {
			if p := a.findPane(bar.PaneID); p != nil && p.Kind == paneTerminal && p.ActiveTerm != nil && p.ActiveTerm.session != nil {
				sbLen := terminalScrollbackLen(p.ActiveTerm.session)
				p.ActiveTerm.offset = max(0, min(sbLen, sbLen-*bar.Top))
				if p.ActiveTerm == a.terminalActive {
					a.termOffset = p.ActiveTerm.offset
					a.termScrollTop = *bar.Top
				}
				return
			}
		}
		if a.term != nil {
			sbLen := terminalScrollbackLen(a.term)
			a.termOffset = max(0, min(sbLen, sbLen-*bar.Top))
			if a.terminalActive != nil {
				a.terminalActive.offset = a.termOffset
			}
		}
	}
}
