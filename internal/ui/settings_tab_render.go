package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

func (a *App) drawSettingsTab(p *pane) {
	st := a.settingsTab
	if st == nil || !st.Open {
		return
	}
	area := a.settingsTabRect(p)
	if area.W < 10 || area.H < 4 {
		st.ResetFrameGeometry()
		return
	}
	st.ResetFrameGeometry()
	st.AreaRect = area
	a.fill(area, a.base)

	ascii := a.effectiveActivityIcons() == "ascii"
	borderStyle := a.base.Foreground(a.colors.border)

	// Row 0: Header + Global Utility Bar.
	headerRect := rect{area.X, area.Y, area.W, 1}
	st.HeaderRect = headerRect
	a.fill(headerRect, a.chrome)
	a.drawSettingsHeaderRow(st, headerRect, ascii)

	// Row 1: Live Search Input + Match Counter + Modified Filter Toggle.
	curY := area.Y + 1
	if curY < area.Y+area.H {
		searchRow := rect{area.X, curY, area.W, 1}
		a.fill(searchRow, a.chrome)
		a.drawSettingsSearchRow(st, searchRow, ascii)
		curY++
	}

	// Rows 2-3: Spacious 2-Row Category Tab Strip.
	if curY+1 < area.Y+area.H {
		a.drawSettingsCategoryTabs(st, rect{area.X, curY, area.W, 2}, ascii)
		curY += 2
	} else if curY < area.Y+area.H {
		a.drawSettingsCategoryTabs(st, rect{area.X, curY, area.W, 1}, ascii)
		curY++
	}

	bodyH := area.Y + area.H - curY
	if bodyH <= 0 {
		return
	}

	if area.W >= settingsSplitMinWidth && bodyH >= 6 {
		leftW := max(38, (area.W*54)/100)
		if area.W-leftW-1 < 32 {
			leftW = max(32, area.W-33)
		}
		rightW := max(0, area.W-leftW-1)
		listArea := rect{area.X, curY, leftW, bodyH}
		detailArea := rect{area.X + leftW + 1, curY, rightW, bodyH}
		st.ListRect = listArea
		st.DetailRect = detailArea

		// Connect vertical splitter into category tab baseline.
		if curY > area.Y {
			a.put(area.X+leftW, curY-1, 1, "┬", borderStyle)
		}
		for y := curY; y < curY+bodyH; y++ {
			a.put(area.X+leftW, y, 1, "│", borderStyle)
		}
		a.drawSettingsList(p, st, listArea, ascii)
		a.drawSettingsInspector(p, st, detailArea, ascii)
	} else {
		// Narrow / side-by-side split responsive layout.
		footerH := 0
		if bodyH >= 7 {
			footerH = 3
		}
		listArea := rect{area.X, curY, area.W, max(1, bodyH-footerH)}
		st.ListRect = listArea
		a.drawSettingsList(p, st, listArea, ascii)
		if footerH > 0 {
			footerArea := rect{area.X, curY + listArea.H, area.W, footerH}
			st.DetailRect = footerArea
			a.drawSettingsCompactFooter(st, footerArea, ascii)
		}
	}
}

func (a *App) drawSettingsHeaderRow(st *settingsTabState, r rect, ascii bool) {
	gear := a.actionIcon("app.settings", "Settings")
	if gear == "" {
		gear = "⚙"
		if ascii {
			gear = "*"
		}
	}
	expandLabel := "⤢ Expand"
	if st.Expanded {
		expandLabel = "⤡ Restore"
	}
	if ascii {
		expandLabel = "Expand"
		if st.Expanded {
			expandLabel = "Restore"
		}
	}
	type utilSpec struct {
		id, full, short, hint string
		active                bool
		run                   func()
	}
	specs := []utilSpec{
		{"openJSON", "✎ config.json", "JSON", "Open config.json in editor (e)", false, func() { a.openConfigJSON(false) }},
		{"splitJSON", "◫ Split JSON", "Split", "Open config.json side-by-side with Settings (E)", false, func() { a.openConfigJSON(true) }},
		{"reload", "↻ Reload", "↻", "Reload config.json from disk (R)", false, a.reloadSettingsFromDisk},
		{"doctor", "🩺 Doctor", "Doc", "Run SunBook dependency check (D)", false, a.showDoctor},
		{"expand", expandLabel, "⤢", "Toggle full-workspace expanded Settings view (f)", st.Expanded, a.toggleSettingsExpand},
	}
	if ascii {
		specs[0].full = "config.json"
		specs[1].full = "Split JSON"
		specs[2].full, specs[2].short = "Reload", "Rel"
		specs[3].full = "Doctor"
		specs[4].short = "Exp"
	}

	// Place utility buttons right-to-left, degrading to short labels on tighter widths.
	useShort := r.W < 98
	rx := r.X + r.W - 1
	minLeft := r.X + 18
	placed := make([]settingsHitButton, 0, len(specs))
	for i := len(specs) - 1; i >= 0; i-- {
		sp := specs[i]
		lbl := sp.full
		if useShort {
			lbl = sp.short
		}
		bw := text.Width(lbl, 4) + 2
		if rx-bw < minLeft {
			continue
		}
		rx -= bw
		placed = append(placed, settingsHitButton{
			ID:     sp.id,
			Label:  lbl,
			Hint:   sp.hint,
			Active: sp.active,
			Rect:   rect{rx, r.Y, bw, 1},
			Run:    sp.run,
		})
		rx--
	}
	for i := len(placed) - 1; i >= 0; i-- {
		btn := placed[i]
		stStyle := a.chrome.Background(a.colors.raised).Foreground(a.base.GetForeground())
		if btn.Active {
			stStyle = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
			if a.usesTerminalPalette() {
				stStyle = a.accent.Reverse(true).Bold(true)
			}
		}
		a.fill(btn.Rect, stStyle)
		a.put(btn.Rect.X+1, btn.Rect.Y, btn.Rect.W-2, btn.Label, stStyle)
		st.UtilityButtons = append(st.UtilityButtons, btn)
	}

	leftMax := max(1, rx-r.X-1)
	title := fmt.Sprintf(" %s Settings", gear)
	titleStyle := styleChromeHeading(a.accent.Background(a.chrome.GetBackground()), a.fontDisplay())
	tw := min(leftMax, text.Width(title, 4))
	a.put(r.X, r.Y, tw, fitLabel(title, tw), titleStyle)

	cfgLabel := "session only"
	if a.cfg.FilePath != "" {
		cfgLabel = a.shortSettingsConfigPath(a.cfg.FilePath)
	}
	rem := leftMax - tw - 3
	if rem >= 8 {
		a.put(r.X+tw+1, r.Y, 1, "·", a.chrome.Foreground(a.colors.border))
		a.put(r.X+tw+3, r.Y, rem, tailLabel(cfgLabel, rem), a.chrome.Foreground(a.colors.muted))
	}
}

func (a *App) shortSettingsConfigPath(p string) string {
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		rel := strings.TrimPrefix(p, home)
		if rel == "" || strings.HasPrefix(rel, string(filepath.Separator)) {
			return "~" + rel
		}
	}
	return p
}

func (a *App) drawSettingsSearchRow(st *settingsTabState, r rect, ascii bool) {
	_, _, totalModified := a.settingsCategoryCounts()
	modLabel := fmt.Sprintf("• Modified %d", totalModified)
	if ascii {
		modLabel = fmt.Sprintf("* Mod %d", totalModified)
	}
	modW := text.Width(modLabel, 4) + 2

	countText := fmt.Sprintf("%d/%d", len(st.Visible), len(st.AllEntries))
	countW := text.Width(countText, 4) + 2

	rx := r.X + r.W - 1
	// Right-aligned Modified filter toggle pill.
	if rx-modW > r.X+20 {
		rx -= modW
		modRect := rect{rx, r.Y, modW, 1}
		modStyle := a.chrome.Background(a.colors.raised).Foreground(a.colors.muted)
		if totalModified > 0 {
			modStyle = modStyle.Foreground(a.colors.warning)
		}
		if st.OnlyModified {
			modStyle = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
			if a.usesTerminalPalette() {
				modStyle = a.accent.Reverse(true).Bold(true)
			}
		}
		a.fill(modRect, modStyle)
		a.put(modRect.X+1, modRect.Y, modRect.W-2, modLabel, modStyle)
		st.ModifiedBtnRect = modRect
		rx--
	}

	// Match count pill.
	if rx-countW > r.X+16 {
		rx -= countW
		a.put(rx, r.Y, countW, " "+countText+" ", a.chrome.Foreground(a.colors.muted))
		rx--
	}

	// Search input box.
	searchX := r.X + 1
	searchW := max(8, rx-searchX)
	searchRect := rect{searchX, r.Y, searchW, 1}
	st.SearchRect = searchRect

	focused := a.focus == "settingsSearch" && a.modal == nil
	fieldStyle := a.inputStyle(focused)
	a.fill(searchRect, fieldStyle)

	prefix := "⌕ "
	if ascii {
		prefix = "/ "
	}
	pw := text.Width(prefix, 4)
	a.put(searchRect.X, searchRect.Y, pw, prefix, fieldStyle.Foreground(a.accent.GetForeground()))

	clearW := 0
	if st.Query != "" && searchW >= 12 {
		clearLbl := " × "
		if ascii {
			clearLbl = " x "
		}
		clearW = text.Width(clearLbl, 4)
		clearRect := rect{searchRect.X + searchRect.W - clearW, searchRect.Y, clearW, 1}
		a.put(clearRect.X, clearRect.Y, clearRect.W, clearLbl, fieldStyle.Foreground(a.colors.muted).Bold(true))
		st.SearchClearRect = clearRect
	}

	inputX := searchRect.X + pw
	inputW := max(1, searchRect.W-pw-clearW)
	cursor := max(0, min(st.Cursor, len(st.Query)))
	st.Cursor = cursor
	offset := 0
	if text.Width(st.Query[:cursor], a.cfg.TabSize) >= inputW {
		offset = text.Offset(st.Query, text.Width(st.Query[:cursor], a.cfg.TabSize)-inputW+1, a.cfg.TabSize)
	}
	st.InputOffset = offset
	if st.Query == "" {
		placeholder := "Filter settings, config keys, values… (/ or Ctrl+F)"
		a.put(inputX, searchRect.Y, inputW, fitLabel(placeholder, inputW), fieldStyle.Foreground(a.colors.muted))
	} else {
		a.put(inputX, searchRect.Y, inputW, st.Query[offset:], fieldStyle)
	}
	if focused {
		cx := inputX + text.Width(st.Query[offset:cursor], a.cfg.TabSize)
		if cx < searchRect.X+searchRect.W-clearW {
			a.screen.ShowCursor(cx, searchRect.Y)
		}
	}
}

func (a *App) drawSettingsCategoryTabs(st *settingsTabState, r rect, ascii bool) {
	if r.W <= 4 || r.H <= 0 {
		return
	}
	counts, modCounts, _ := a.settingsCategoryCounts()
	a.fill(rect{r.X, r.Y, r.W, 1}, a.chrome)
	if r.H >= 2 {
		a.fill(rect{r.X, r.Y + 1, r.W, 1}, a.base)
		a.put(r.X, r.Y+1, r.W, strings.Repeat("─", r.W), a.base.Foreground(a.colors.border))
	}

	// Build tab labels; choose generous padding when space permits so tabs look prominent and spacious.
	type renderedTab struct {
		cat   settingsCategoryDef
		text  string
		width int
		mod   bool
	}
	buildTabs := func(pad string, tier int) ([]renderedTab, int) {
		tabs := make([]renderedTab, 0, len(settingsCategories))
		total := 0
		for i, cat := range settingsCategories {
			icon := cat.Icon
			if ascii {
				icon = cat.ASCII
			}
			lbl := cat.Label
			switch tier {
			case 1:
				lbl = cat.MedLabel
			case 2:
				lbl = cat.ShortLabel
			}
			cnt := counts[cat.ID]
			modDot := ""
			if modCounts[cat.ID] > 0 && cat.ID != settingsCatAll {
				modDot = "•"
				if ascii {
					modDot = "*"
				}
			}
			labelText := fmt.Sprintf("%s%s %s %d%s%s", pad, icon, lbl, cnt, modDot, pad)
			w := text.Width(labelText, 4)
			tabs = append(tabs, renderedTab{cat: cat, text: labelText, width: w, mod: modCounts[cat.ID] > 0})
			total += w
			if i > 0 {
				total++
			}
		}
		return tabs, total
	}

	avail := r.W - 2
	tabs, total := buildTabs("  ", 0)
	if total > avail {
		tabs, total = buildTabs(" ", 0)
	}
	if total > avail {
		tabs, total = buildTabs(" ", 1)
	}
	if total > avail {
		tabs, total = buildTabs(" ", 2)
	}

	activeIdx := 0
	for i, t := range tabs {
		if t.cat.ID == st.Category {
			activeIdx = i
			break
		}
	}
	first := max(0, min(st.TabScroll, len(tabs)-1))
	if total <= avail {
		first = 0
		st.ensureActiveTabVisible = false
	} else {
		// Compute the rightmost start index that keeps the trailing tabs fitting
		// with room for the left scroll arrow, so manual arrow clicks never scroll
		// past the end into blank space.
		maxFirst := len(tabs) - 1
		tailAvail := max(6, avail-2)
		tailUsed := tabs[len(tabs)-1].width
		for i := len(tabs) - 2; i >= 0; i-- {
			if tailUsed+1+tabs[i].width <= tailAvail {
				tailUsed += 1 + tabs[i].width
				maxFirst = i
			} else {
				break
			}
		}
		if st.ensureActiveTabVisible {
			if activeIdx < first {
				first = activeIdx
			}
			for first < activeIdx {
				used := 0
				for i := first; i <= activeIdx; i++ {
					used += tabs[i].width
					if i > first {
						used++
					}
				}
				allowed := avail
				if first > 0 {
					allowed -= 2
				}
				if activeIdx < len(tabs)-1 {
					allowed -= 2
				}
				if used <= max(6, allowed) {
					break
				}
				first++
			}
			st.ensureActiveTabVisible = false
		}
		first = max(0, min(first, maxFirst))
	}
	st.TabScroll = first

	x := r.X + 1
	endX := r.X + r.W - 1
	if first > 0 {
		prevRect := rect{x, r.Y, 2, 1}
		a.put(prevRect.X, prevRect.Y, 2, "‹ ", a.chrome.Foreground(a.accent.GetForeground()).Bold(true))
		st.TabPrevRect = prevRect
		x += 2
	}

	searching := strings.TrimSpace(st.Query) != ""
	overflowRight := false
	for i := first; i < len(tabs); i++ {
		t := tabs[i]
		reserveRight := 0
		if i < len(tabs)-1 {
			reserveRight = 2
		}
		if x+t.width > endX-reserveRight {
			if i == first && endX-x >= 6 {
				t.width = endX - x
			} else {
				overflowRight = true
				break
			}
		}
		isActive := !searching && t.cat.ID == st.Category
		tabStyle := a.chrome.Background(a.colors.raised).Foreground(a.colors.muted)
		if t.mod && !isActive {
			tabStyle = tabStyle.Foreground(a.base.GetForeground())
		}
		if isActive {
			tabStyle = a.base.Foreground(a.accent.GetForeground()).Bold(true)
			if a.usesTerminalPalette() {
				tabStyle = a.accent.Reverse(true).Bold(true)
			}
		}
		tabRect := rect{x, r.Y, t.width, 1}
		if r.H >= 2 {
			tabRect.H = 2
		}
		a.fill(rect{x, r.Y, t.width, 1}, tabStyle)
		a.put(x, r.Y, t.width, fitLabel(t.text, t.width), tabStyle)
		if r.H >= 2 && isActive {
			ul := "━"
			if ascii {
				ul = "="
			}
			a.put(x, r.Y+1, t.width, strings.Repeat(ul, t.width), a.accent.Bold(true))
		}
		st.CategoryTabs = append(st.CategoryTabs, settingsTabHit{
			ID:   t.cat.ID,
			Rect: tabRect,
			Hint: fmt.Sprintf("Category: %s (%s) — %d setting(s)", t.cat.Label, t.cat.Key, counts[t.cat.ID]),
		})
		x += t.width + 1
	}
	if overflowRight && endX-2 >= r.X {
		nextRect := rect{endX - 2, r.Y, 2, 1}
		a.put(nextRect.X, nextRect.Y, 2, " ›", a.chrome.Foreground(a.accent.GetForeground()).Bold(true))
		st.TabNextRect = nextRect
	} else if searching && endX-x >= 18 {
		badge := " Searching all tabs "
		bw := min(endX-x, text.Width(badge, 4))
		a.put(endX-bw, r.Y, bw, fitLabel(badge, bw), a.chrome.Foreground(a.accent.GetForeground()).Italic(true))
	}
}

func (a *App) drawSettingsList(p *pane, st *settingsTabState, area rect, ascii bool) {
	if area.W <= 2 || area.H <= 0 {
		return
	}
	a.fill(area, a.base)
	if len(st.Visible) == 0 {
		msg := "No settings match the current filter"
		if st.OnlyModified && strings.TrimSpace(st.Query) == "" {
			msg = "No modified settings (all settings are at defaults)"
		}
		a.put(area.X+2, area.Y+1, max(1, area.W-4), fitLabel(msg, max(1, area.W-4)), a.muted)
		return
	}

	if st.Selected < 0 {
		st.Selected = 0
	}
	if st.Selected >= len(st.Visible) {
		st.Selected = len(st.Visible) - 1
	}
	if st.ensureSelectedVisible {
		if st.Selected < st.Top {
			st.Top = st.Selected
		}
		if st.Selected >= st.Top+area.H {
			st.Top = st.Selected - area.H + 1
		}
		st.ensureSelectedVisible = false
	}
	st.Top = max(0, min(st.Top, max(0, len(st.Visible)-area.H)))
	a.syncSettingsSelectionForNoDetailPane(st)

	needScroll := len(st.Visible) > area.H
	contentW := area.W
	if needScroll {
		contentW = max(1, area.W-1)
	}
	focused := a.focus == "settings" || a.focus == "settingsSearch"

	for i := 0; i < area.H && st.Top+i < len(st.Visible); i++ {
		idx := st.Top + i
		entry := st.Visible[idx]
		y := area.Y + i
		rowRect := rect{area.X, y, contentW, 1}
		rowStyle := a.base
		if idx == st.Selected {
			rowStyle = a.drawFileSelection(rowRect, focused)
		}

		// Right-aligned inline interactive control widget.
		rightEdge := area.X + contentW - 1
		var ctrlRect, decRect, incRect rect
		widgetW := 0

		switch entry.Kind {
		case settingToggle:
			tLabel := entry.TrueLabel
			fLabel := entry.FalseLabel
			if tLabel == "" {
				tLabel = "ON"
			}
			if fLabel == "" {
				fLabel = "OFF"
			}
			pillText := ""
			pillStyle := rowStyle.Background(a.colors.raised).Foreground(a.colors.muted)
			if entry.BoolValue {
				dot := "● "
				if ascii {
					dot = "* "
				}
				pillText = " " + dot + tLabel + " "
				pillStyle = rowStyle.Background(a.colors.raised).Foreground(a.colors.success).Bold(true)
			} else {
				dot := "○ "
				if ascii {
					dot = "o "
				}
				// Preserve descriptive Mouse Capture off state visibly on the row.
				if entry.ID == "mouseCapture" && strings.Contains(entry.Detail, "Off · native") {
					pillText = " " + dot + "Off · native "
					pillStyle = rowStyle.Background(a.colors.raised).Foreground(a.colors.warning).Bold(true)
				} else {
					pillText = " " + dot + fLabel + " "
				}
			}
			pw := min(max(6, contentW/2), text.Width(pillText, 4))
			ctrlRect = rect{rightEdge - pw, y, pw, 1}
			if ctrlRect.X > area.X+10 {
				a.fill(ctrlRect, pillStyle)
				a.put(ctrlRect.X, ctrlRect.Y, ctrlRect.W, fitLabel(pillText, ctrlRect.W), pillStyle)
				widgetW = pw + 2
			} else {
				ctrlRect = rect{}
			}

		case settingStepper:
			decStr := " - "
			incStr := " + "
			if !ascii {
				decStr = " − "
			}
			valStr := fmt.Sprintf(" %d ", entry.IntValue)
			decW := text.Width(decStr, 4)
			valW := text.Width(valStr, 4)
			incW := text.Width(incStr, 4)
			totalW := decW + valW + incW
			if totalW+12 < contentW {
				incRect = rect{rightEdge - incW, y, incW, 1}
				valRect := rect{incRect.X - valW, y, valW, 1}
				decRect = rect{valRect.X - decW, y, decW, 1}
				ctrlRect = rect{decRect.X, y, totalW, 1}

				btnStyle := rowStyle.Background(a.colors.raised).Foreground(a.accent.GetForeground()).Bold(true)
				if entry.IntValue <= entry.IntMin {
					a.put(decRect.X, decRect.Y, decRect.W, decStr, rowStyle.Background(a.colors.raised).Foreground(a.colors.disabled))
				} else {
					a.put(decRect.X, decRect.Y, decRect.W, decStr, btnStyle)
				}
				a.put(valRect.X, valRect.Y, valRect.W, valStr, rowStyle.Bold(true))
				if entry.IntValue >= entry.IntMax {
					a.put(incRect.X, incRect.Y, incRect.W, incStr, rowStyle.Background(a.colors.raised).Foreground(a.colors.disabled))
				} else {
					a.put(incRect.X, incRect.Y, incRect.W, incStr, btnStyle)
				}
				widgetW = totalW + 2
			}

		case settingEnum:
			valText := fmt.Sprintf(" ‹ %s › ", entry.Detail)
			if ascii {
				valText = fmt.Sprintf(" < %s > ", entry.Detail)
			}
			pw := min(max(8, contentW/2), text.Width(valText, 4))
			ctrlRect = rect{rightEdge - pw, y, pw, 1}
			if ctrlRect.X > area.X+10 {
				stPill := rowStyle.Background(a.colors.raised).Foreground(a.accent.GetForeground())
				a.fill(ctrlRect, stPill)
				a.put(ctrlRect.X, ctrlRect.Y, ctrlRect.W, fitLabel(valText, ctrlRect.W), stPill)
				widgetW = pw + 2
			} else {
				ctrlRect = rect{}
			}

		default: // settingPicker, settingAction
			arrow := " ▸"
			if ascii {
				arrow = " >"
			}
			detailText := entry.Detail + arrow
			maxDW := max(8, (contentW*44)/100)
			dw := min(maxDW, text.Width(detailText, 4))
			if area.X+contentW-1-dw > area.X+10 {
				dx := rightEdge - dw
				a.put(dx, y, dw, fitLabel(detailText, dw), rowStyle.Foreground(a.colors.muted))
				ctrlRect = rect{dx, y, dw, 1}
				widgetW = dw + 2
			}
		}

		// Left prefix: pointer + status glyph + label + modified dot.
		x := area.X + 1
		labelW := max(1, contentW-2-widgetW)
		ptr := "  "
		if idx == st.Selected {
			ptr = "▸ "
			if ascii {
				ptr = "> "
			}
		}
		a.put(x, y, 2, ptr, rowStyle.Foreground(a.accent.GetForeground()).Bold(idx == st.Selected))
		x += 2
		labelW = max(0, labelW-2)

		if labelW >= 3 {
			glyph, glyphColor := settingsEntryGlyph(a, entry, ascii)
			a.put(x, y, 2, glyph+" ", rowStyle.Foreground(glyphColor).Bold(idx == st.Selected))
			x += 2
			labelW = max(0, labelW-2)
		}

		if entry.Swatch[0] != "" && labelW >= 18 {
			for _, hex := range entry.Swatch {
				a.put(x, y, 2, "██", rowStyle.Foreground(tcell.GetColor(hex)))
				x += 2
				labelW -= 2
			}
			x++
			labelW--
		}

		modSuffixW := 0
		if entry.Modified && labelW >= 6 {
			modSuffixW = 2
		}
		textW := max(0, labelW-modSuffixW)
		if textW > 0 {
			lblStyle := rowStyle
			if idx == st.Selected {
				lblStyle = lblStyle.Bold(true)
			}
			if len(entry.Matches) > 0 {
				hiStyle := lblStyle.Foreground(a.accent.GetForeground()).Bold(true)
				a.putMatchedLabel(x, y, textW, entry.Label, entry.Matches, lblStyle, hiStyle)
			} else {
				a.put(x, y, textW, fitLabel(entry.Label, textW), lblStyle)
			}
			if modSuffixW > 0 {
				drawnW := min(textW, text.Width(entry.Label, 4))
				dot := "•"
				if ascii {
					dot = "*"
				}
				a.put(x+drawnW+1, y, 1, dot, rowStyle.Foreground(a.colors.warning).Bold(true))
			}
		}

		st.ListRows = append(st.ListRows, settingsRowHit{
			Index:       idx,
			RowRect:     rowRect,
			ControlRect: ctrlRect,
			DecRect:     decRect,
			IncRect:     incRect,
		})
	}

	if needScroll {
		a.drawContentScrollbarForPane(area, &st.Top, len(st.Visible), "settingsList", 0, p.ID)
	}
}

func settingsEntryGlyph(a *App, e settingsEntry, ascii bool) (string, tcell.Color) {
	switch e.Kind {
	case settingToggle:
		if e.BoolValue {
			if ascii {
				return "+", a.colors.success
			}
			return "●", a.colors.success
		}
		if ascii {
			return "-", a.colors.muted
		}
		return "○", a.colors.muted
	case settingStepper:
		c := a.colors.info
		if e.Modified {
			c = a.accent.GetForeground()
		}
		if ascii {
			return "#", c
		}
		return "◆", c
	case settingEnum:
		c := a.colors.info
		if e.Modified {
			c = a.accent.GetForeground()
		}
		if ascii {
			return "=", c
		}
		return "◈", c
	case settingPicker:
		if ascii {
			return "@", a.accent.GetForeground()
		}
		return "◐", a.accent.GetForeground()
	default:
		if ascii {
			return "*", a.accent.GetForeground()
		}
		return "⚙", a.accent.GetForeground()
	}
}

type settingsInspectorLine struct {
	kind       string // "text" | "heading" | "meta" | "note" | "swatch" | "toggleBar" | "stepperBar" | "presetsBar" | "option"
	key        string
	value      string
	style      tcell.Style
	option     settingsEnumOption
	optionAct  bool
	swatch     [3]string
	presets    []int
	presetUnit string
}

func (a *App) drawSettingsInspector(p *pane, st *settingsTabState, area rect, ascii bool) {
	if area.W <= 6 || area.H <= 4 {
		return
	}
	a.fill(area, a.base)

	entry, ok := a.selectedSettingsEntry()
	if !ok {
		a.put(area.X+2, area.Y+1, area.W-4, fitLabel("Select a setting to inspect and configure.", area.W-4), a.muted)
		return
	}

	// Row 0: Inspector card header.
	headerStyle := a.chrome.Background(a.colors.inset)
	a.fill(rect{area.X, area.Y, area.W, 1}, headerStyle)
	statusPill := " Default "
	statusStyle := headerStyle.Background(a.colors.raised).Foreground(a.colors.muted)
	if entry.Modified {
		statusPill = " Modified "
		statusStyle = headerStyle.Background(a.colors.raised).Foreground(a.colors.warning).Bold(true)
	}
	catPill := " " + settingsCategoryLabel(entry.Category) + " "
	pillW := text.Width(statusPill, 4)
	catW := text.Width(catPill, 4)
	rightUsed := 1
	if area.W > pillW+14 {
		a.put(area.X+area.W-1-pillW, area.Y, pillW, statusPill, statusStyle)
		rightUsed += pillW + 1
	}
	if area.W > pillW+catW+22 {
		a.put(area.X+area.W-rightUsed-catW, area.Y, catW, catPill, headerStyle.Foreground(a.colors.muted))
		rightUsed += catW + 1
	}
	glyph, _ := settingsEntryGlyph(a, *entry, ascii)
	titleMax := max(1, area.W-2-rightUsed)
	a.put(area.X+1, area.Y, titleMax, fitLabel(glyph+" "+entry.Label, titleMax), headerStyle.Foreground(a.accent.GetForeground()).Bold(true))

	// Row 1: Subtitle divider.
	a.put(area.X+1, area.Y+1, max(0, area.W-2), strings.Repeat("─", max(0, area.W-2)), a.base.Foreground(a.colors.border))

	// Build inspector lines.
	textW := max(10, area.W-4)
	lines := make([]settingsInspectorLine, 0, 24)
	for _, dl := range wrapText(entry.Description, textW) {
		lines = append(lines, settingsInspectorLine{kind: "text", value: dl, style: a.base})
	}
	if entry.Note != "" {
		lines = append(lines, settingsInspectorLine{kind: "text"})
		for _, nl := range wrapText("Note: "+entry.Note, textW) {
			lines = append(lines, settingsInspectorLine{kind: "note", value: nl, style: a.base.Foreground(a.colors.info)})
		}
	}
	lines = append(lines, settingsInspectorLine{kind: "text"})

	if entry.Swatch[0] != "" {
		lines = append(lines, settingsInspectorLine{kind: "heading", value: "ACTIVE PALETTE"})
		lines = append(lines, settingsInspectorLine{kind: "swatch", swatch: entry.Swatch})
		lines = append(lines, settingsInspectorLine{kind: "text"})
	}

	switch entry.Kind {
	case settingToggle:
		lines = append(lines, settingsInspectorLine{kind: "heading", value: "DIRECT CONTROL (Click or Space)"})
		lines = append(lines, settingsInspectorLine{kind: "toggleBar"})
		lines = append(lines, settingsInspectorLine{kind: "text"})
	case settingStepper:
		lines = append(lines, settingsInspectorLine{kind: "heading", value: "ADJUST VALUE (Click or ← / →)"})
		lines = append(lines, settingsInspectorLine{kind: "stepperBar"})
		if len(entry.IntPresets) > 0 {
			lines = append(lines, settingsInspectorLine{kind: "presetsBar", presets: entry.IntPresets, presetUnit: entry.IntUnit})
		}
		lines = append(lines, settingsInspectorLine{kind: "text"})
	}

	if len(entry.Options) > 0 {
		heading := "OPTIONS (Click to Apply)"
		if entry.ID == "theme" {
			heading = "QUICK PRESETS (Click to Apply)"
		}
		lines = append(lines, settingsInspectorLine{kind: "heading", value: heading})
		for _, opt := range entry.Options {
			lines = append(lines, settingsInspectorLine{
				kind:      "option",
				option:    opt,
				optionAct: opt.Value == entry.StringValue,
			})
		}
		lines = append(lines, settingsInspectorLine{kind: "text"})
	}

	lines = append(lines, settingsInspectorLine{kind: "heading", value: "DETAILS"})
	metaW := max(8, textW-11)
	addMeta := func(k, v string, style tcell.Style) {
		if v == "" {
			return
		}
		wrapped := wrapText(v, metaW)
		for i, wl := range wrapped {
			lbl := ""
			if i == 0 {
				lbl = k
			}
			lines = append(lines, settingsInspectorLine{kind: "meta", key: lbl, value: wl, style: style})
		}
	}
	addMeta("Key", entry.ConfigKey, a.base.Foreground(a.accent.GetForeground()))
	addMeta("Current", entry.Detail, a.base.Bold(true))
	addMeta("Default", entry.DefaultLabel, a.muted)
	if entry.CommandID != "" {
		if keys := a.commandKeys(entry.CommandID); len(keys) > 0 {
			addMeta("Shortcut", strings.Join(keys, ", "), a.base.Foreground(a.colors.info))
		}
	}
	cfgScope := "Session only (no config.json)"
	if a.cfg.FilePath != "" {
		cfgScope = a.shortSettingsConfigPath(a.cfg.FilePath)
	}
	addMeta("Config", cfgScope, a.muted)

	// Scrollable body bounds above bottom action bar.
	bodyY := area.Y + 2
	actionRowY := area.Y + area.H - 1
	dividerY := actionRowY - 1
	bodyH := max(0, dividerY-bodyY)
	st.DetailBodyRect = rect{area.X, bodyY, area.W, bodyH}
	st.DetailLines = len(lines)

	if bodyH > 0 {
		st.DetailTop = max(0, min(st.DetailTop, max(0, len(lines)-bodyH)))
		needScroll := len(lines) > bodyH
		drawW := area.W - 2
		if needScroll {
			drawW = max(1, area.W-3)
		}
		for i := 0; i < bodyH && st.DetailTop+i < len(lines); i++ {
			line := lines[st.DetailTop+i]
			y := bodyY + i
			x := area.X + 1
			switch line.kind {
			case "heading":
				a.put(x, y, drawW, fitLabel(line.value, drawW), a.muted.Bold(true))
			case "text", "note":
				if line.value != "" {
					a.put(x, y, drawW, fitLabel(line.value, drawW), line.style)
				}
			case "meta":
				if line.key != "" {
					a.put(x, y, 10, fitLabel(line.key, 10), a.muted)
				}
				a.put(x+11, y, max(0, drawW-11), fitLabel(line.value, max(0, drawW-11)), line.style)
			case "swatch":
				labels := []string{"BG", "FG", "Accent"}
				cx := x
				for si, hex := range line.swatch {
					if hex == "" || cx+14 > x+drawW {
						continue
					}
					a.put(cx, y, 3, "███", a.base.Foreground(tcell.GetColor(hex)))
					tag := fmt.Sprintf(" %s %s ", labels[si], hex)
					tw := min(x+drawW-cx-3, text.Width(tag, 4))
					a.put(cx+3, y, tw, fitLabel(tag, tw), a.muted)
					cx += 3 + tw + 1
				}
			case "toggleBar":
				tLbl := entry.TrueLabel
				fLbl := entry.FalseLabel
				if tLbl == "" {
					tLbl = "On"
				}
				if fLbl == "" {
					fLbl = "Off"
				}
				onText := " ● " + tLbl + " "
				offText := " ○ " + fLbl + " "
				if ascii {
					onText = " * " + tLbl + " "
					offText = " o " + fLbl + " "
				}
				onW := text.Width(onText, 4)
				offW := text.Width(offText, 4)
				onRect := rect{x, y, onW, 1}
				offRect := rect{x + onW + 1, y, offW, 1}
				onSt := a.chrome.Background(a.colors.raised).Foreground(a.colors.muted)
				offSt := a.chrome.Background(a.colors.raised).Foreground(a.colors.muted)
				if entry.BoolValue {
					onSt = a.base.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
					if a.usesTerminalPalette() {
						onSt = a.accent.Reverse(true).Bold(true)
					}
				} else {
					offSt = a.base.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
					if a.usesTerminalPalette() {
						offSt = a.accent.Reverse(true).Bold(true)
					}
				}
				eCopy := *entry
				a.fill(onRect, onSt)
				a.put(onRect.X, onRect.Y, onRect.W, onText, onSt)
				st.OptionHits = append(st.OptionHits, settingsOptionHit{
					Value: "true",
					Rect:  onRect,
					Hint:  "Set " + eCopy.Label + " to " + tLbl,
					Run: func() {
						if !eCopy.BoolValue && eCopy.OnToggle != nil {
							eCopy.OnToggle()
						}
					},
				})
				if offRect.X+offRect.W <= x+drawW {
					a.fill(offRect, offSt)
					a.put(offRect.X, offRect.Y, offRect.W, offText, offSt)
					st.OptionHits = append(st.OptionHits, settingsOptionHit{
						Value: "false",
						Rect:  offRect,
						Hint:  "Set " + eCopy.Label + " to " + fLbl,
						Run: func() {
							if eCopy.BoolValue && eCopy.OnToggle != nil {
								eCopy.OnToggle()
							}
						},
					})
				}
			case "stepperBar":
				eCopy := *entry
				decLbl := " − "
				if ascii {
					decLbl = " - "
				}
				incLbl := " + "
				valLbl := fmt.Sprintf("  %d %s  ", eCopy.IntValue, eCopy.IntUnit)
				decW := text.Width(decLbl, 4)
				valW := text.Width(valLbl, 4)
				incW := text.Width(incLbl, 4)
				decR := rect{x, y, decW, 1}
				valR := rect{x + decW, y, valW, 1}
				incR := rect{x + decW + valW, y, incW, 1}
				btnSt := a.chrome.Background(a.colors.raised).Foreground(a.accent.GetForeground()).Bold(true)
				disSt := a.chrome.Background(a.colors.raised).Foreground(a.colors.disabled)
				if eCopy.IntValue <= eCopy.IntMin {
					a.fill(decR, disSt)
					a.put(decR.X, decR.Y, decR.W, decLbl, disSt)
				} else {
					a.fill(decR, btnSt)
					a.put(decR.X, decR.Y, decR.W, decLbl, btnSt)
					st.OptionHits = append(st.OptionHits, settingsOptionHit{
						Value: "dec",
						Rect:  decR,
						Hint:  "Decrease " + eCopy.Label,
						Run:   func() { a.stepSettingsEntry(eCopy, -1, false) },
					})
				}
				a.put(valR.X, valR.Y, valR.W, valLbl, a.base.Bold(true))
				if incR.X+incR.W <= x+drawW {
					if eCopy.IntValue >= eCopy.IntMax {
						a.fill(incR, disSt)
						a.put(incR.X, incR.Y, incR.W, incLbl, disSt)
					} else {
						a.fill(incR, btnSt)
						a.put(incR.X, incR.Y, incR.W, incLbl, btnSt)
						st.OptionHits = append(st.OptionHits, settingsOptionHit{
							Value: "inc",
							Rect:  incR,
							Hint:  "Increase " + eCopy.Label,
							Run:   func() { a.stepSettingsEntry(eCopy, 1, false) },
						})
					}
				}
			case "presetsBar":
				eCopy := *entry
				cx := x
				a.put(cx, y, 8, "Presets:", a.muted)
				cx += 9
				for _, pv := range line.presets {
					pv := pv
					lbl := fmt.Sprintf(" %d ", pv)
					if pv >= 1000 && pv%1000 == 0 {
						lbl = fmt.Sprintf(" %dk ", pv/1000)
					}
					pw := text.Width(lbl, 4)
					if cx+pw > x+drawW {
						break
					}
					pr := rect{cx, y, pw, 1}
					pst := a.chrome.Background(a.colors.raised).Foreground(a.base.GetForeground())
					if pv == eCopy.IntValue {
						pst = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
						if a.usesTerminalPalette() {
							pst = a.accent.Reverse(true).Bold(true)
						}
					}
					a.fill(pr, pst)
					a.put(pr.X, pr.Y, pr.W, lbl, pst)
					st.OptionHits = append(st.OptionHits, settingsOptionHit{
						Value: fmt.Sprintf("%d", pv),
						Rect:  pr,
						Hint:  fmt.Sprintf("Set %s to %d", eCopy.Label, pv),
						Run: func() {
							if eCopy.OnSetInt != nil {
								eCopy.OnSetInt(pv)
							}
						},
					})
					cx += pw + 1
				}
			case "option":
				eCopy := *entry
				opt := line.option
				optRect := rect{x, y, drawW, 1}
				optStyle := a.base
				radio := "○ "
				if ascii {
					radio = "( ) "
				}
				if line.optionAct {
					optStyle = a.selected.Foreground(a.accent.GetForeground()).Bold(true)
					radio = "● "
					if ascii {
						radio = "(*) "
					}
					a.fill(optRect, optStyle)
				}
				rw := text.Width(radio, 4)
				a.put(x, y, rw, radio, optStyle)
				lblText := opt.Label
				lw := min(max(1, drawW-rw), text.Width(lblText, 4))
				a.put(x+rw, y, lw, fitLabel(lblText, lw), optStyle)
				rem := drawW - rw - lw - 2
				if rem >= 6 && opt.Description != "" {
					descStyle := a.muted
					if line.optionAct {
						descStyle = optStyle.Bold(false)
					}
					a.put(x+rw+lw+2, y, rem, fitLabel("— "+opt.Description, rem), descStyle)
				}
				st.OptionHits = append(st.OptionHits, settingsOptionHit{
					Value: opt.Value,
					Rect:  optRect,
					Hint:  fmt.Sprintf("Apply %s = %s", eCopy.Label, opt.Label),
					Run: func() {
						if eCopy.OnSetString != nil {
							eCopy.OnSetString(opt.Value)
						}
					},
				})
			}
		}
		if needScroll {
			a.drawContentScrollbarForPane(st.DetailBodyRect, &st.DetailTop, len(lines), "settingsDetail", 0, p.ID)
		}
	}

	// Bottom divider + action button row.
	if dividerY >= bodyY {
		a.put(area.X+1, dividerY, max(0, area.W-2), strings.Repeat("─", max(0, area.W-2)), a.base.Foreground(a.colors.border))
	}
	if actionRowY >= bodyY {
		a.drawSettingsInspectorActions(st, *entry, rect{area.X + 1, actionRowY, max(0, area.W-2), 1}, ascii)
	}
}

func (a *App) drawSettingsInspectorActions(st *settingsTabState, entry settingsEntry, r rect, ascii bool) {
	if r.W <= 4 || r.H <= 0 {
		return
	}
	var btns []settingsHitButton
	eCopy := entry

	// Primary action button.
	switch entry.Kind {
	case settingToggle:
		lbl := "⇄ Toggle"
		if ascii {
			lbl = "Toggle"
		}
		btns = append(btns, settingsHitButton{
			ID:      "primary",
			Label:   lbl,
			Hint:    "Toggle " + entry.Label + " (Space / Enter)",
			Primary: true,
			Run:     func() { a.activateSettingsEntry(eCopy) },
		})
	case settingStepper:
		lbl := "↻ Next Preset"
		if ascii {
			lbl = "Next Preset"
		}
		btns = append(btns, settingsHitButton{
			ID:      "primary",
			Label:   lbl,
			Hint:    "Cycle presets for " + entry.Label + " (Enter)",
			Primary: true,
			Run:     func() { a.activateSettingsEntry(eCopy) },
		})
	case settingEnum:
		lbl := "⇄ Cycle Option"
		if ascii {
			lbl = "Cycle"
		}
		btns = append(btns, settingsHitButton{
			ID:      "primary",
			Label:   lbl,
			Hint:    "Cycle " + entry.Label + " (Space / Enter)",
			Primary: true,
			Run:     func() { a.activateSettingsEntry(eCopy) },
		})
	default:
		lbl := entry.PrimaryLabel
		if lbl == "" {
			lbl = "Open…"
		}
		if !ascii {
			lbl = "◈ " + lbl
		}
		btns = append(btns, settingsHitButton{
			ID:      "primary",
			Label:   lbl,
			Hint:    entry.Label + " (Enter)",
			Primary: true,
			Run:     func() { a.activateSettingsEntry(eCopy) },
		})
	}

	// Reset button.
	if entry.OnReset != nil {
		lbl := "↺ Reset Default"
		if ascii {
			lbl = "Reset"
		}
		btns = append(btns, settingsHitButton{
			ID:       "reset",
			Label:    lbl,
			Hint:     "Restore " + entry.Label + " to default (" + entry.DefaultLabel + ") (r)",
			Disabled: !entry.Modified,
			Run:      func() { a.resetSelectedSetting() },
		})
	}

	// Secondary actions.
	for _, sec := range entry.SecondaryActions {
		sec := sec
		btns = append(btns, settingsHitButton{
			ID:    sec.ID,
			Label: sec.Label,
			Hint:  sec.Hint,
			Run:   sec.Run,
		})
	}

	x := r.X
	endX := r.X + r.W
	for _, btn := range btns {
		bw := text.Width(btn.Label, 4) + 2
		if x+bw > endX {
			break
		}
		btn.Rect = rect{x, r.Y, bw, 1}
		a.drawStoreActionButton(btn.Rect, btn.Label, btn.Primary, btn.Active, btn.Disabled)
		st.DetailButtons = append(st.DetailButtons, btn)
		x += bw + 1
	}
}

func (a *App) drawSettingsCompactFooter(st *settingsTabState, area rect, ascii bool) {
	if area.W <= 4 || area.H < 3 {
		return
	}
	a.fill(area, a.chrome)
	a.put(area.X, area.Y, area.W, strings.Repeat("─", area.W), a.chrome.Foreground(a.colors.border))
	entry, ok := a.selectedSettingsEntry()
	if !ok {
		return
	}
	summary := fmt.Sprintf(" %s · %s", entry.ConfigKey, entry.Description)
	a.put(area.X, area.Y+1, area.W, fitLabel(summary, area.W), a.chrome.Foreground(a.colors.muted))
	a.drawSettingsInspectorActions(st, *entry, rect{area.X + 1, area.Y + 2, max(0, area.W-2), 1}, ascii)
}
