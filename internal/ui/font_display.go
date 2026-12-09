package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

const (
	fontPreviewMinWidth  = 84
	fontPreviewMinHeight = 12
)

const fontShowcaseCodePath = "typography_demo.go"

var fontShowcaseCodeLines = []string{
	"// Typography showcase — 终端字体与排版展示",
	"type FontStyle struct { Name string }",
	"func Render(s FontStyle) bool {",
	"    return s.Name != \"\" && len(\"=> -> === 0O1lI\") > 0",
	"}",
}

const fontShowcaseMarkdown = `# SunBook 字体展示 · Typography

Mix **Bold**, *Italic*, ` + "`code`" + `, ~~strike~~ & [docs link](https://sunbook.dev) · 中文混排 ✨

> 清晰的层级让代码与文档更易专注阅读`

type fontDisplayPreview struct {
	baseModalContent
	Rect         rect
	ScrollTop    int
	MaxScroll    int
	cacheKey     string
	codeSpans    []tokenSpan
	lineStarts   []int
	mdCache      map[int][]markdownLine
	mdParseCount int
}

func newFontDisplayPreview() *fontDisplayPreview {
	return &fontDisplayPreview{baseModalContent: baseModalContent{kind: modalKindFontPreview}}
}

func (p *fontDisplayPreview) ResetFrameGeometry() { p.Rect = rect{} }

func (p *fontDisplayPreview) Layout(_ *App, m *modal, w, h int) modalLayout {
	if m.Compact || w < fontPreviewMinWidth || h < fontPreviewMinHeight {
		return modalLayout{}
	}
	l := computeSplitModalLayout(w, h, 36, 38, 4)
	p.Rect = l.RightRect
	return l
}

func (p *fontDisplayPreview) RenderRightPane(a *App, m *modal, area rect) {
	a.drawFontDisplayPreview(m, area)
}

func (p *fontDisplayPreview) HandleMouse(a *App, m *modal, x, y int, _ bool, wheel int) bool {
	if wheel != 0 && p.Rect.contains(x, y) {
		a.scrollFontPreview(m, wheel)
		return true
	}
	return false
}

func (p *fontDisplayPreview) OnSelectionChanged(_ *App, _ *modal, changed bool) {
	if changed {
		p.ScrollTop = 0
	}
}

func (p *fontDisplayPreview) ScrollSecondary(a *App, m *modal, delta int) bool {
	if p.Rect.H > 0 {
		return a.scrollFontPreview(m, delta)
	}
	return false
}

func (a *App) fontDisplayPreset() config.FontDisplayPreset {
	return config.ResolveFontDisplay(a.cfg.FontDisplay)
}

func (a *App) fontDisplay() config.FontDisplayStyle {
	return a.fontDisplayPreset().Style
}

func (a *App) applyFontDisplay(name string) {
	preset := config.ResolveFontDisplay(name)
	a.cfg.FontDisplay = preset.Name
	a.themeSeq++
	a.invalidate()
	a.invalidatePickerPreview("")
	a.highlight = map[*editor.Document]highlights{}
	a.highlightPending = map[*editor.Document]int{}
	for _, d := range a.docs {
		a.scheduleHighlight(d)
	}
	if c := a.comparison; c != nil {
		c.Highlights = [2][]tokenSpan{}
		a.rehighlightComparison(c)
	}
	if a.settingsTabOpen() {
		a.refreshSettingsTab()
	}
}

func (a *App) chooseFontDisplay() {
	current := a.fontDisplayPreset().Name
	presets := config.FontDisplayPresets()
	choices := make([]item, 0, len(presets))
	selected := 0
	for _, preset := range presets {
		preset := preset
		label := preset.Label
		if current == preset.Name {
			label += " · current"
			selected = len(choices)
		}
		choices = append(choices, item{
			Label:      label,
			Detail:     preset.Badge,
			Search:     preset.Name + " " + preset.Badge + " " + preset.Tagline + " " + preset.Description + " " + preset.Summary,
			FontPreset: preset.Name,
			Action: func() {
				a.applyFontDisplay(preset.Name)
				if a.cfg.FilePath != "" {
					if err := config.SaveFontDisplay(a.cfg.FilePath, preset.Name); err != nil {
						a.notify("Font Display applied for this session; could not save: " + err.Error())
						return
					}
				}
				a.notify("Font Display: " + preset.Label)
			},
		})
	}
	a.setModal(&modal{
		Title:        "Font Display",
		Subtitle:     "6 typography presets · live preview",
		InputEnabled: true,
		Filter:       true,
		Items:        choices,
		Selected:     selected,
		Content:      newFontDisplayPreview(),
		Placeholder:  "Filter font styles…",
		Hint:         "↑/↓ preview · Ctrl+↑/↓ scroll · Enter applies & saves · Esc cancels",
	})
}

func styleActiveTab(base tcell.Style, accent tcell.Color, font config.FontDisplayStyle) tcell.Style {
	if font.ActiveTabBold && font.AllowBold {
		base = base.Bold(true)
	}
	if font.ActiveTabUnderline {
		base = base.Underline(tcell.UnderlineStyleSolid, accent)
	}
	return base
}

func stylePreviewTab(tabStyle tcell.Style, muted tcell.Color, font config.FontDisplayStyle) tcell.Style {
	if font.PreviewTabItalic && font.AllowItalic {
		tabStyle = tabStyle.Italic(true)
	}
	if font.PreviewTabDim {
		tabStyle = tabStyle.Dim(true)
	}
	if font.PreviewTabDotted {
		tabStyle = tabStyle.Underline(tcell.UnderlineStyleDotted, muted)
	}
	return tabStyle
}

func styleLineNumber(base tcell.Style, isCurrent bool, font config.FontDisplayStyle) tcell.Style {
	if isCurrent {
		if font.CurrentLineNumBold && font.AllowBold {
			return base.Bold(true)
		}
		return base
	}
	if font.LineNumberDim {
		return base.Dim(true)
	}
	return base
}

func styleBreadcrumbSegment(base tcell.Style, kind string, isLast, split bool, accent tcell.Color, font config.FontDisplayStyle) tcell.Style {
	switch kind {
	case "dir", "ellipsis":
		if font.LineNumberDim {
			base = base.Dim(true)
		}
	case "file":
		if split && font.BreadcrumbBold && font.AllowBold {
			base = base.Bold(true)
		}
	case "symbol":
		if isLast && font.BreadcrumbBold && font.AllowBold {
			base = base.Bold(true)
		}
		if font.BreadcrumbItalic && font.AllowItalic {
			base = base.Italic(true)
		}
		if isLast && font.BreadcrumbUnderl {
			base = base.Underline(tcell.UnderlineStyleSolid, accent)
		}
	}
	return base
}

func styleInlineDiagnostic(base tcell.Style, font config.FontDisplayStyle) tcell.Style {
	if font.InlineDiagBold && font.AllowBold {
		base = base.Bold(true)
	}
	if font.InlineMetaItalic && font.AllowItalic {
		base = base.Italic(true)
	}
	if font.InlineMetaDim {
		base = base.Dim(true)
	}
	return base
}

func styleInlineBlame(base tcell.Style, font config.FontDisplayStyle) tcell.Style {
	if font.InlineMetaItalic && font.AllowItalic {
		base = base.Italic(true)
	}
	if font.InlineMetaDim {
		base = base.Dim(true)
	}
	return base
}

func styleInlineGhostText(base tcell.Style, font config.FontDisplayStyle) tcell.Style {
	if font.AllowItalic {
		base = base.Italic(true)
	}
	return base.Dim(true)
}

func styleChromeHeading(base tcell.Style, font config.FontDisplayStyle) tcell.Style {
	if font.ChromeHeadingBold && font.AllowBold {
		return base.Bold(true)
	}
	return base
}

func styleMarkdownRun(base tcell.Style, role markdownRole, muted, accent, inset tcell.Color, font config.FontDisplayStyle) tcell.Style {
	colors := palette{
		muted:   muted,
		border:  muted,
		inset:   inset,
		info:    accent,
		folder:  accent,
		success: accent,
		warning: accent,
		danger:  accent,
	}
	return styleMarkdownRunWithPalette(base, role, colors, accent, font, false)
}

func styleMarkdownRunWithPalette(base tcell.Style, role markdownRole, colors palette, accent tcell.Color, font config.FontDisplayStyle, termPalette bool) tcell.Style {
	style := base
	baseFg := base.GetForeground()
	baseBg := base.GetBackground()

	if role&mdTableAltRow != 0 && !termPalette && baseBg.Valid() {
		style = style.Background(colors.line)
	}
	if role&mdTableHeader != 0 {
		if !termPalette && baseBg.Valid() {
			style = style.Background(mix(baseBg, accent, 10))
		}
		style = style.Foreground(accent)
		if font.MarkdownHeadingBold && font.AllowBold {
			style = style.Bold(true)
		}
	}
	if role&mdMuted != 0 {
		style = style.Foreground(colors.muted)
		if font.MarkdownMutedItalic && font.AllowItalic && role&(mdRule|mdTableBorder|mdCodeBorder) == 0 {
			style = style.Italic(true)
		}
		if font.MarkdownMutedDim {
			style = style.Dim(true)
		}
	}
	if role&mdRule != 0 {
		c := colors.border
		if role&mdH1 != 0 {
			if termPalette {
				c = accent
			} else if baseBg.Valid() {
				c = mix(baseBg, accent, 52)
			} else {
				c = accent
			}
		} else if termPalette {
			c = colors.muted
		}
		style = base.Foreground(c)
		if role&mdH1 == 0 && font.MarkdownMutedDim {
			style = style.Dim(true)
		}
		return style
	}
	if role&mdTableBorder != 0 {
		c := colors.border
		if termPalette {
			c = colors.muted
		}
		style = base.Foreground(c)
		if role&mdTableAltRow != 0 && !termPalette && baseBg.Valid() {
			style = style.Background(colors.line)
		}
		return style
	}
	if role&mdCodeBorder != 0 {
		c := colors.border
		if termPalette {
			c = colors.muted
		}
		style = base.Foreground(c)
		if !termPalette {
			style = style.Background(colors.inset)
		}
		return style
	}
	if role&mdCodeLang != 0 {
		style = base.Foreground(colors.info)
		if !termPalette {
			style = style.Background(colors.inset)
		}
		if font.AllowBold {
			style = style.Bold(true)
		}
		return style
	}
	if role&mdQuoteBar != 0 {
		c := colors.muted
		if !termPalette && baseFg.Valid() && accent.Valid() {
			c = mix(colors.muted, accent, 45)
		}
		return base.Foreground(c)
	}
	if role&mdQuoteText != 0 {
		if !termPalette && baseFg.Valid() && colors.muted.Valid() {
			style = style.Foreground(mix(baseFg, colors.muted, 35))
		} else {
			style = style.Foreground(colors.muted)
		}
		if font.MarkdownMutedItalic && font.AllowItalic {
			style = style.Italic(true)
		}
	}
	switch {
	case role&mdCalloutNote != 0:
		style = style.Foreground(colors.info)
	case role&mdCalloutTip != 0:
		style = style.Foreground(colors.success)
	case role&mdCalloutImportant != 0:
		style = style.Foreground(accent)
	case role&mdCalloutWarning != 0:
		style = style.Foreground(colors.warning)
	case role&mdCalloutCaution != 0:
		style = style.Foreground(colors.danger)
	}
	if role&mdListMarker != 0 {
		style = base.Foreground(colors.info)
		if font.AllowBold {
			style = style.Bold(true)
		}
		return style
	}
	if role&mdTaskChecked != 0 {
		style = base.Foreground(colors.success)
		if font.AllowBold {
			style = style.Bold(true)
		}
		return style
	}
	if role&mdTaskUnchecked != 0 {
		return base.Foreground(colors.muted)
	}
	if role&mdTaskDoneText != 0 {
		style = style.Foreground(colors.muted)
	}
	if role&mdImage != 0 {
		style = style.Foreground(colors.muted)
		if !termPalette {
			style = style.Background(colors.inset)
		}
	}
	if role&mdHeading != 0 {
		fg := accent
		switch {
		case role&mdH2 != 0:
			fg = colors.info
		case role&mdH3 != 0:
			fg = colors.folder
		case role&mdH4 != 0:
			if !termPalette && baseFg.Valid() && accent.Valid() {
				fg = mix(baseFg, accent, 55)
			} else {
				fg = colors.info
			}
		}
		style = style.Foreground(fg)
		if font.MarkdownHeadingBold && font.AllowBold {
			style = style.Bold(true)
		}
		if font.MarkdownHeadingDoubleUnder {
			style = style.Underline(tcell.UnderlineStyleDouble, fg)
		} else if font.MarkdownHeadingUnderline {
			style = style.Underline(tcell.UnderlineStyleSolid, fg)
		}
	}
	if role&mdLink != 0 {
		style = style.Foreground(accent).Underline(tcell.UnderlineStyleSolid, accent)
		if font.MarkdownLinkBold && font.AllowBold {
			style = style.Bold(true)
		}
		if font.MarkdownLinkItalic && font.AllowItalic {
			style = style.Italic(true)
		}
	}
	if role&mdCode != 0 {
		if !termPalette {
			style = style.Background(colors.inset)
		}
		if role&mdCodeBlock == 0 && role&(mdHeading|mdLink) == 0 {
			if colors.folder.Valid() && colors.folder != tcell.ColorDefault {
				style = style.Foreground(colors.folder)
			}
		}
	}
	if role&mdBold != 0 && role&mdHeading == 0 {
		if font.MarkdownStrongBold && font.AllowBold {
			style = style.Bold(true)
		}
	}
	if role&mdItalic != 0 {
		if font.MarkdownEmphasisItalic && font.AllowItalic {
			style = style.Italic(true)
		}
		if font.MarkdownEmphasisBold && font.AllowBold {
			style = style.Bold(true)
		}
		if font.MarkdownEmphasisDotted {
			style = style.Underline(tcell.UnderlineStyleDotted)
		}
	}
	if role&mdStrike != 0 {
		style = style.StrikeThrough(true)
	}
	return style
}

func fontSpecimenBadge(presetName string) string {
	return " " + config.ResolveFontDisplay(presetName).Specimen + " "
}

func (a *App) stylePresetSpecimen(rowStyle tcell.Style, presetName string) tcell.Style {
	preset := config.ResolveFontDisplay(presetName)
	st := rowStyle.Foreground(a.accent.GetForeground())
	if preset.Name == "default" {
		st = rowStyle.Foreground(a.base.GetForeground())
	}
	if rowStyle == a.chrome && !a.usesTerminalPalette() {
		st = st.Background(a.colors.raised)
	}
	switch preset.Name {
	case "editorial":
		st = st.Bold(true).Italic(true)
	case "crisp":
		st = st.Bold(true)
	case "minimal":
		st = rowStyle.Foreground(a.colors.muted).Dim(true)
		if rowStyle == a.chrome && !a.usesTerminalPalette() {
			st = st.Background(a.colors.raised)
		}
	case "contrast":
		st = st.Bold(true).Underline(tcell.UnderlineStyleSolid, a.accent.GetForeground())
	case "reading":
		st = st.Italic(true)
	default:
		st = st.Bold(true)
	}
	return st
}

func (a *App) fontPreviewActive(m *modal, w, h int) bool {
	return m != nil && m.fontPreview() != nil && !m.Compact && w >= fontPreviewMinWidth && h >= fontPreviewMinHeight
}

func (a *App) selectedFontDisplayPreset(m *modal) config.FontDisplayPreset {
	if m != nil && m.Selected >= 0 && m.Selected < len(m.Visible) {
		if name := m.Visible[m.Selected].FontPreset; name != "" {
			return config.ResolveFontDisplay(name)
		}
	}
	return a.fontDisplayPreset()
}

func resetFontPreviewScroll(m *modal) {
	if p := m.fontPreview(); p != nil {
		p.ScrollTop = 0
	}
}

func (a *App) scrollFontPreview(m *modal, delta int) bool {
	p := m.fontPreview()
	if p == nil || p.Rect.H <= 1 {
		return false
	}
	p.ScrollTop = max(0, min(p.MaxScroll, p.ScrollTop+delta))
	return true
}

func (a *App) ensureFontCodeCache(p *fontDisplayPreview, preset config.FontDisplayPreset) {
	key := fmt.Sprintf("%s|%d|%s", preset.Name, a.themeSeq, a.themeSyntax)
	if p.cacheKey == key {
		return
	}
	source := strings.Join(fontShowcaseCodeLines, "\n")
	_, starts := splitPreviewLines(source)
	p.lineStarts = starts
	p.codeSpans = syntaxSpansWithFont(fontShowcaseCodePath, source, a.base, a.themeSyntax, preset.Style)
	p.cacheKey = key
}

func (p *fontDisplayPreview) markdownLinesForWidth(mdWidth int) []markdownLine {
	w := max(12, mdWidth)
	if lines, ok := p.mdCache[w]; ok {
		return lines
	}
	if p.mdCache == nil || len(p.mdCache) >= 8 {
		p.mdCache = map[int][]markdownLine{}
	}
	lines := trimEmptyMarkdownLines(markdownLines(fontShowcaseMarkdown, w))
	p.mdCache[w] = lines
	p.mdParseCount++
	return lines
}

func (a *App) drawFontDisplayPreview(m *modal, r rect) {
	p := m.fontPreview()
	if p == nil || r.W <= 0 || r.H <= 0 {
		return
	}
	a.fill(r, a.base)
	if len(m.Visible) == 0 {
		a.fill(rect{r.X, r.Y, r.W, 1}, a.chrome)
		a.put(r.X+1, r.Y, max(0, r.W-2), fitLabel("Font Display Preview", max(0, r.W-2)), styleChromeHeading(a.chrome.Foreground(a.colors.muted), a.fontDisplay()))
		if r.H > 1 {
			a.put(r.X+1, r.Y+1, max(0, r.W-2), fitLabel("No matching font display style", max(0, r.W-2)), a.muted)
		}
		p.MaxScroll = 0
		p.ScrollTop = 0
		return
	}
	preset := a.selectedFontDisplayPreset(m)
	font := preset.Style

	// Header bar with preset name, tagline, and active badge.
	a.fill(rect{r.X, r.Y, r.W, 1}, a.chrome)
	headerTitle := preset.Label + " · " + preset.Tagline
	headerAvail := max(0, r.W-2)
	if preset.Name == a.fontDisplayPreset().Name && r.W >= 24 {
		badge := " Active "
		bw := text.Width(badge, 4)
		badgeStyle := a.chrome.Background(a.colors.raised).Foreground(a.accent.GetForeground())
		if a.usesTerminalPalette() {
			badgeStyle = a.accent.Reverse(true)
		}
		a.put(r.X+r.W-1-bw, r.Y, bw, badge, styleChromeHeading(badgeStyle, font))
		headerAvail = max(0, r.W-bw-3)
	}
	a.put(r.X+1, r.Y, headerAvail, fitLabel(headerTitle, headerAvail), styleChromeHeading(a.chrome.Foreground(a.accent.GetForeground()), font))

	bodyY := r.Y + 1
	bodyH := r.H - 1
	if bodyH <= 0 {
		return
	}

	innerX := r.X + 1
	a.ensureFontCodeCache(p, preset)
	buildRows := func(innerW int) []func(y int) {
		mdLines := p.markdownLinesForWidth(innerW)
		accentFg := a.accent.GetForeground()
		sectionStyle := a.base.Foreground(a.colors.muted)
		if font.ChromeHeadingBold && font.AllowBold {
			sectionStyle = sectionStyle.Bold(true)
		} else if font.LineNumberDim {
			sectionStyle = sectionStyle.Dim(true)
		}

		var rows []func(y int)
		addSection := func(title string) {
			rows = append(rows, func(y int) {
				a.put(innerX, y, innerW, fitLabel(title, innerW), sectionStyle)
			})
		}
		addBlank := func() {
			rows = append(rows, func(int) {})
		}

		// Preset description
		rows = append(rows, func(y int) {
			a.put(innerX, y, innerW, fitLabel(preset.Description, innerW), a.muted)
		})
		addBlank()

		// 1. UI Chrome & Terminal Attribute Specimen
		addSection("UI CHROME & ATTRIBUTES")
		rows = append(rows, func(y int) {
			col := 0
			putSeg := func(s string, st tcell.Style) {
				if col >= innerW {
					return
				}
				rem := innerW - col
				lbl := fitLabel(s, rem)
				a.put(innerX+col, y, rem, lbl, st)
				col += text.Width(lbl, 4)
			}
			// Active tab sample
			putSeg("▎", a.accent)
			putSeg(" ", a.base)
			goMark, goColor := a.fileIcon("render.go", false, false)
			if goMark != "" {
				putSeg(goMark+iconGap(goMark), a.base.Foreground(a.tintFileIconColor(goColor)))
			}
			putSeg("render.go", styleActiveTab(a.base, accentFg, font))
			putSeg("  ·  ", a.muted)
			// Preview tab sample
			mdMark, mdColor := a.fileIcon("preview.md", false, false)
			if mdMark != "" {
				putSeg(mdMark+iconGap(mdMark), a.base.Foreground(a.tintFileIconColor(mdColor)))
			}
			putSeg("preview.md", stylePreviewTab(a.base.Foreground(a.colors.muted), a.colors.muted, font))
			// Breadcrumb sample if room allows
			if innerW-col >= 18 {
				putSeg("   ", a.base)
				putSeg("src", styleBreadcrumbSegment(a.base.Foreground(a.colors.muted), "dir", false, false, accentFg, font))
				putSeg(" › ", a.base.Foreground(a.colors.disabled))
				putSeg("ui", styleBreadcrumbSegment(a.base.Foreground(a.colors.muted), "dir", false, false, accentFg, font))
				putSeg(" › ", a.base.Foreground(a.colors.disabled))
				putSeg("Render", styleBreadcrumbSegment(a.base.Foreground(accentFg), "symbol", true, false, accentFg, font))
			}
		})
		rows = append(rows, func(y int) {
			type attrChip struct {
				text  string
				style tcell.Style
			}
			boldStyle := a.base
			if font.AllowBold {
				boldStyle = boldStyle.Bold(true)
			} else {
				boldStyle = boldStyle.Foreground(a.colors.muted)
			}
			italicStyle := a.base
			if font.AllowItalic {
				italicStyle = italicStyle.Italic(true)
			} else {
				italicStyle = italicStyle.Foreground(a.colors.muted)
			}
			chips := []attrChip{
				{"Regular", a.base},
				{"Bold", boldStyle},
				{"Italic", italicStyle},
				{"Dim", a.base.Dim(true)},
				{"Underline", a.base.Underline(tcell.UnderlineStyleSolid, accentFg)},
				{"Dotted", a.base.Underline(tcell.UnderlineStyleDotted)},
				{"Strike", a.base.StrikeThrough(true)},
			}
			col := 0
			for i, chip := range chips {
				if i > 0 {
					if col+2 >= innerW {
						break
					}
					a.put(innerX+col, y, 2, "  ", a.base)
					col += 2
				}
				w := text.Width(chip.text, 4)
				if col+w > innerW {
					break
				}
				a.put(innerX+col, y, w, chip.text, chip.style)
				col += w
			}
		})
		addBlank()

		// 2. Code Syntax, Ligatures & CJK Showcase
		addSection("CODE SYNTAX · LIGATURES · CJK")
		const activeCodeRow = 3
		const codeGutter = 4
		for i, line := range fontShowcaseCodeLines {
			rowIdx := i
			codeLine := line
			rows = append(rows, func(y int) {
				isCur := rowIdx == activeCodeRow
				lineStyle := a.base
				numStyle := styleLineNumber(a.muted, false, font)
				if isCur {
					if a.usesTerminalPalette() {
						numStyle = styleLineNumber(a.accent, true, font)
					} else {
						lineStyle = a.base.Background(a.colors.line)
						a.fill(rect{innerX, y, innerW, 1}, lineStyle)
						numStyle = styleLineNumber(lineStyle.Foreground(accentFg), true, font)
					}
				}
				a.put(innerX, y, codeGutter-1, lineNumber(rowIdx+1, codeGutter-2), numStyle)
				if rowIdx == 1 {
					a.put(innerX+codeGutter-1, y, 1, "▎", lineStyle.Foreground(a.colors.info))
				} else if isCur {
					a.put(innerX+codeGutter-1, y, 1, "▎", lineStyle.Foreground(a.colors.success))
				}
				codeX := innerX + codeGutter + 1
				codeW := max(0, innerW-codeGutter-1)
				if codeW <= 0 {
					return
				}
				lineStart := p.lineStarts[rowIdx]
				spans := p.codeSpans
				spanIdx := sort.Search(len(spans), func(k int) bool { return spans[k].End > lineStart })
				col := 0
				g := uniseg.NewGraphemes(codeLine)
				for g.Next() {
					lo, _ := g.Positions()
					off := lineStart + lo
					str := g.Str()
					gw := max(1, g.Width())
					if col+gw > codeW {
						break
					}
					st := lineStyle
					for spanIdx < len(spans) && spans[spanIdx].End <= off {
						spanIdx++
					}
					if spanIdx < len(spans) && spans[spanIdx].Start <= off {
						st = spans[spanIdx].Style
						if isCur && !a.usesTerminalPalette() {
							st = st.Background(a.colors.line)
						}
					}
					a.put(codeX+col, y, gw, str, st)
					col += gw
				}
				// Inline diagnostic & blame sample on the closing brace line.
				if rowIdx == len(fontShowcaseCodeLines)-1 && codeW-col >= 12 {
					diagX := codeX + col + 2
					diagW := codeW - col - 2
					diagColor := a.colors.warning
					if !a.usesTerminalPalette() {
						diagColor = mix(a.colors.muted, diagColor, 65)
					}
					diagText := "▲ unused var"
					diagFit := fitLabel(diagText, diagW)
					a.put(diagX, y, diagW, diagFit, styleInlineDiagnostic(lineStyle.Foreground(diagColor), font))
					used := text.Width(diagFit, 4)
					if diagW-used >= 12 {
						blameX := diagX + used + 2
						blameW := diagW - used - 2
						a.put(blameX, y, blameW, fitLabel("· Alice, 2m ago", blameW), styleInlineBlame(lineStyle.Foreground(a.colors.muted), font))
					}
				}
			})
		}
		addBlank()

		// 3. Markdown & Reading Showcase
		addSection("MARKDOWN & CJK PROSE")
		for _, mdLine := range mdLines {
			if len(mdLine) == 0 {
				continue
			}
			ml := mdLine
			rows = append(rows, func(y int) {
				col := 0
				for _, run := range ml {
					if col >= innerW {
						break
					}
					st := styleMarkdownRunWithPalette(a.base, run.Role, a.colors, accentFg, font, a.usesTerminalPalette())
					a.put(innerX+col, y, innerW-col, run.Text, st)
					col += text.Width(run.Text, 4)
				}
			})
		}
		addBlank()

		// 4. Icons, Symbols & Active Rules
		addSection("ICONS · GLYPHS · RULES")
		rows = append(rows, func(y int) {
			col := 0
			putSeg := func(s string, st tcell.Style) {
				if col >= innerW {
					return
				}
				rem := innerW - col
				lbl := fitLabel(s, rem)
				a.put(innerX+col, y, rem, lbl, st)
				col += text.Width(lbl, 4)
			}
			for _, sample := range []struct{ file, label string }{
				{"main.go", "Go"},
				{"app.py", "Py"},
				{"lib.rs", "Rs"},
				{"README.md", "Md"},
			} {
				mark, color := a.fileIcon(sample.file, false, false)
				if mark != "" {
					putSeg(mark+iconGap(mark), a.base.Foreground(a.tintFileIconColor(color)))
				}
				putSeg(sample.label+"  ", a.base)
			}
			putSeg("│ ", a.base.Foreground(a.colors.border))
			putSeg("▎ ▁ ↪ › ╭─╮", a.base.Foreground(a.colors.muted))
		})
		rows = append(rows, func(y int) {
			col := 0
			putSeg := func(s string, st tcell.Style) {
				if col >= innerW {
					return
				}
				rem := innerW - col
				lbl := fitLabel(s, rem)
				a.put(innerX+col, y, rem, lbl, st)
				col += text.Width(lbl, 4)
			}
			putSeg("Waves: ", a.muted)
			putSeg("error", a.base.Underline(tcell.UnderlineStyleCurly, a.colors.danger))
			putSeg("  ", a.base)
			putSeg("warn", a.base.Underline(tcell.UnderlineStyleCurly, a.colors.warning))
			putSeg("  ", a.base)
			putSeg("info", a.base.Underline(tcell.UnderlineStyleCurly, a.colors.info))
		})
		rows = append(rows, func(y int) {
			a.put(innerX, y, innerW, fitLabel("Rules: "+preset.Summary, innerW), a.muted)
		})
		return rows
	}

	innerW := max(1, r.W-2)
	rows := buildRows(innerW)
	needsScrollbar := len(rows) > bodyH && r.W > 3
	if needsScrollbar {
		innerW = max(1, r.W-3)
		rows = buildRows(innerW)
	}
	p.MaxScroll = max(0, len(rows)-bodyH)
	p.ScrollTop = max(0, min(p.ScrollTop, p.MaxScroll))

	for i := 0; i < bodyH && p.ScrollTop+i < len(rows); i++ {
		rows[p.ScrollTop+i](bodyY + i)
	}
	if needsScrollbar {
		a.drawContentScrollbar(rect{r.X, bodyY, r.W, bodyH}, &p.ScrollTop, len(rows), "modalBase", 0)
	}
}
