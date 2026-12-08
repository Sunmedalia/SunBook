package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"
	"sunbook/internal/config"
	"sunbook/internal/text"
)

const (
	themePreviewMinWidth  = 84
	themePreviewMinHeight = 12
)

const themeShowcaseCodePath = "theme_demo.go"

var themeShowcaseCodeLines = []string{
	"// Color theme preview — 主题配色与语法高亮",
	"type Palette struct { Name string }",
	"func Apply(p Palette, n int) string {",
	"    if n > 0 && p.Name != \"\" {",
	"        return p.Name // active",
	"    }",
	"    return \"default\"",
	"}",
}

type themePreview struct {
	baseModalContent
	Rect         rect
	ScrollTop    int
	MaxScroll    int
	lastSelected string
	cacheKey     string
	codeSpans    []tokenSpan
	lineStarts   []int
}

func newThemePreview() *themePreview {
	return &themePreview{baseModalContent: baseModalContent{kind: modalKindThemePreview}}
}

func (p *themePreview) ResetFrameGeometry() { p.Rect = rect{} }

func (p *themePreview) Layout(_ *App, m *modal, w, h int) modalLayout {
	if m.Compact || w < themePreviewMinWidth || h < themePreviewMinHeight {
		return modalLayout{}
	}
	l := computeSplitModalLayout(w, h, 38, 44, 4)
	p.Rect = l.RightRect
	return l
}

func (p *themePreview) FormatRowDetail(a *App, _ *modal, it item, split bool, rowStyle tcell.Style) (string, tcell.Style, bool) {
	if split && it.ThemePreset != "" {
		return themeToneBadge(it.ThemePreset), rowStyle.Foreground(a.colors.muted), true
	}
	return "", tcell.StyleDefault, false
}

func (p *themePreview) RenderRightPane(a *App, m *modal, area rect) {
	a.drawThemePreview(m, area)
}

func (p *themePreview) HandleMouse(a *App, m *modal, x, y int, _ bool, wheel int) bool {
	if wheel != 0 && p.Rect.contains(x, y) {
		a.scrollThemePreview(m, wheel)
		return true
	}
	return false
}

func (p *themePreview) OnSelectionChanged(a *App, m *modal, changed bool) {
	if changed {
		a.syncThemePreview(m)
	}
}

func (p *themePreview) ScrollSecondary(a *App, m *modal, delta int) bool {
	if p.Rect.H > 0 {
		return a.scrollThemePreview(m, delta)
	}
	return false
}

func (a *App) themePreviewActive(m *modal, w, h int) bool {
	return m != nil && m.themePreview() != nil && !m.Compact && w >= themePreviewMinWidth && h >= themePreviewMinHeight
}

func themeToneBadge(name string) string {
	switch name {
	case "auto":
		return "Auto"
	case "terminal-default":
		return "ANSI"
	}
	if preset, ok := config.FindTheme(name); ok {
		if preset.Tone() == "light" {
			return "Light"
		}
	}
	return "Dark"
}

func (a *App) selectedThemePreset(m *modal) (config.ThemePreset, bool) {
	if m != nil && m.Selected >= 0 && m.Selected < len(m.Visible) {
		if name := m.Visible[m.Selected].ThemePreset; name != "" {
			if preset, ok := config.FindTheme(name); ok {
				return preset, true
			}
		}
	}
	if preset, ok := config.FindTheme(a.cfg.Theme.Name); ok {
		return preset, true
	}
	return config.ThemePresets()[0], false
}

func (a *App) syncThemePreview(m *modal) {
	p := m.themePreview()
	if p == nil {
		return
	}
	p.ScrollTop = 0
	selected := ""
	if m.Selected >= 0 && m.Selected < len(m.Visible) {
		selected = m.Visible[m.Selected].ThemePreset
	}
	prev := p.lastSelected
	p.lastSelected = selected
	if a.previewingTerminalTheme() {
		if selected != prev {
			a.requestTerminalColors()
		}
		a.refreshTerminalTheme()
	}
}

// previewStyle prevents real tcell screens from substituting the active theme's
// SetStyle default when previewing Terminal Default (or ANSI fallback Auto)
// inside a fixed RGB theme. When the active theme already uses the terminal
// palette, ColorDefault stays intact for workbenchStyle invariants.
func (a *App) previewStyle(style tcell.Style) tcell.Style {
	if a.usesTerminalPalette() {
		return style
	}
	if style.GetForeground() == tcell.ColorDefault {
		style = style.Foreground(tcell.ColorReset)
	}
	if style.GetBackground() == tcell.ColorDefault {
		style = style.Background(tcell.ColorReset)
	}
	return style
}

func (a *App) putPreview(x, y, width int, s string, style tcell.Style) {
	a.put(x, y, width, s, a.previewStyle(style))
}

func (a *App) fillPreview(r rect, style tcell.Style) {
	a.fill(r, a.previewStyle(style))
}

func (a *App) scrollThemePreview(m *modal, delta int) bool {
	p := m.themePreview()
	if p == nil || p.Rect.H <= 1 {
		return false
	}
	p.ScrollTop = max(0, min(p.MaxScroll, p.ScrollTop+delta))
	return true
}

func (a *App) ensureThemeCodeCache(p *themePreview, preset config.ThemePreset, rt resolvedTheme) {
	key := fmt.Sprintf("%s|%s|%v|%v|%s", preset.Theme.Name, rt.syntax, rt.base.GetBackground(), rt.base.GetForeground(), a.fontDisplayPreset().Name)
	if p.cacheKey == key {
		return
	}
	source := strings.Join(themeShowcaseCodeLines, "\n")
	_, starts := splitPreviewLines(source)
	p.lineStarts = starts
	p.codeSpans = syntaxSpansWithFont(themeShowcaseCodePath, source, rt.base, rt.syntax, a.fontDisplay())
	p.cacheKey = key
}

func (a *App) drawThemePreview(m *modal, r rect) {
	p := m.themePreview()
	if p == nil || r.W <= 0 || r.H <= 0 {
		return
	}
	font := a.fontDisplay()
	if len(m.Visible) == 0 {
		a.fill(r, a.base)
		a.fill(rect{r.X, r.Y, r.W, 1}, a.chrome)
		a.put(r.X+1, r.Y, max(0, r.W-2), fitLabel("Color Theme Preview", max(0, r.W-2)), styleChromeHeading(a.chrome.Foreground(a.colors.muted), font))
		if r.H > 1 {
			a.put(r.X+1, r.Y+1, max(0, r.W-2), fitLabel("No matching color theme", max(0, r.W-2)), a.muted)
		}
		p.MaxScroll = 0
		p.ScrollTop = 0
		return
	}

	preset, _ := a.selectedThemePreset(m)
	rt := resolveThemeStyle(preset.Theme, a.terminalColors)
	a.fillPreview(r, rt.base)

	// Header bar in previewed theme's chrome.
	headerBg := rt.chrome
	if rt.terminalPalette {
		headerBg = rt.base
	}
	a.fillPreview(rect{r.X, r.Y, r.W, 1}, headerBg)
	headerTitle := preset.Label + " · " + preset.Description
	headerAvail := max(0, r.W-2)
	if a.cfg.Theme == preset.Theme && r.W >= 24 {
		badge := " Active "
		bw := text.Width(badge, 4)
		badgeStyle := headerBg.Background(rt.colors.raised).Foreground(rt.accent.GetForeground())
		if rt.terminalPalette || a.usesTerminalPalette() {
			badgeStyle = rt.accent.Reverse(true)
		}
		a.putPreview(r.X+r.W-1-bw, r.Y, bw, badge, styleChromeHeading(badgeStyle, font))
		headerAvail = max(0, r.W-bw-3)
	}
	a.putPreview(r.X+1, r.Y, headerAvail, fitLabel(headerTitle, headerAvail), styleChromeHeading(headerBg.Foreground(rt.accent.GetForeground()), font))

	bodyY := r.Y + 1
	bodyH := r.H - 1
	if bodyH <= 0 {
		return
	}

	innerX := r.X + 1
	a.ensureThemeCodeCache(p, preset, rt)
	accentFg := rt.accent.GetForeground()

	buildRows := func(innerW int) []func(y int) {
		sectionStyle := rt.base.Foreground(rt.colors.muted)
		if font.ChromeHeadingBold && font.AllowBold {
			sectionStyle = sectionStyle.Bold(true)
		}
		var rows []func(y int)
		addSection := func(title string) {
			rows = append(rows, func(y int) {
				a.putPreview(innerX, y, innerW, fitLabel(title, innerW), sectionStyle)
			})
		}
		addBlank := func() {
			rows = append(rows, func(int) {})
		}

		if a.usesTerminalPalette() && !rt.terminalPalette {
			rows = append(rows, func(y int) {
				a.putPreview(innerX, y, innerW, fitLabel("Active terminal-default hides RGB backgrounds · Enter applies", innerW), rt.muted)
			})
			addBlank()
		}

		// 1. Palette swatches & semantic accents
		addSection("PALETTE & SEMANTICS")
		rows = append(rows, func(y int) {
			col := 0
			putSeg := func(s string, st tcell.Style) {
				if col >= innerW {
					return
				}
				rem := innerW - col
				lbl := fitLabel(s, rem)
				a.putPreview(innerX+col, y, rem, lbl, st)
				col += text.Width(lbl, 4)
			}
			if preset.Theme.Name == "auto" || preset.Theme.Name == "terminal-default" {
				modeText := "ANSI terminal palette · preserves host background"
				if preset.Theme.Name == "auto" {
					if a.terminalColors.Background.Valid() {
						modeText = "Detected host terminal colors · auto light/dark syntax"
					} else {
						modeText = "Follows OSC 10/11 / COLORFGBG · fallback: terminal ANSI"
					}
				}
				putSeg(modeText, rt.muted)
				return
			}
			for i, chip := range []struct {
				label, hex string
			}{
				{"BG", preset.Theme.Background},
				{"FG", preset.Theme.Foreground},
				{"Acc", preset.Theme.Accent},
			} {
				if i > 0 {
					putSeg("  ", rt.base)
				}
				putSeg("██", rt.base.Foreground(tcell.GetColor(chip.hex)))
				putSeg(" "+chip.label+" ", rt.muted)
				putSeg(chip.hex, rt.base)
			}
		})
		rows = append(rows, func(y int) {
			col := 0
			putSeg := func(s string, st tcell.Style) {
				if col >= innerW {
					return
				}
				rem := innerW - col
				lbl := fitLabel(s, rem)
				a.putPreview(innerX+col, y, rem, lbl, st)
				col += text.Width(lbl, 4)
			}
			for _, sem := range []struct {
				name  string
				color tcell.Color
			}{
				{"Dir", rt.colors.folder},
				{"OK", rt.colors.success},
				{"Warn", rt.colors.warning},
				{"Info", rt.colors.info},
				{"Err", rt.colors.danger},
			} {
				putSeg("●", rt.base.Foreground(sem.color))
				putSeg(" "+sem.name+"  ", rt.base)
			}
			pillStyle := rt.base.Background(accentFg).Foreground(rt.colors.onAccent)
			if rt.terminalPalette || a.usesTerminalPalette() {
				pillStyle = rt.accent.Reverse(true)
			} else if font.AllowBold {
				pillStyle = pillStyle.Bold(true)
			}
			putSeg(" Apply ", pillStyle)
		})
		addBlank()

		// 2. Mini workbench chrome (tabs, explorer, selection)
		addSection("WORKBENCH SURFACES")
		rows = append(rows, func(y int) {
			barStyle := rt.chrome
			if rt.terminalPalette {
				barStyle = rt.base
			}
			a.fillPreview(rect{innerX, y, innerW, 1}, barStyle)
			col := 0
			putSeg := func(s string, st tcell.Style) {
				if col >= innerW {
					return
				}
				rem := innerW - col
				lbl := fitLabel(s, rem)
				a.putPreview(innerX+col, y, rem, lbl, st)
				col += text.Width(lbl, 4)
			}
			putSeg("▎", rt.base.Foreground(accentFg).Bold(font.AllowBold))
			putSeg(" main.go ", styleActiveTab(rt.base, accentFg, font))
			putSeg("● ", rt.base.Foreground(rt.colors.warning))
			putSeg(" theme.go ", barStyle.Foreground(rt.colors.muted))
			putSeg("│ ", barStyle.Foreground(rt.colors.border))
			putSeg("▾ src ", barStyle.Foreground(rt.colors.folder))
			selStyle := rt.selected
			if rt.terminalPalette {
				selStyle = rt.base.Reverse(true)
			}
			putSeg("▎theme.go ", selStyle)
		})
		addBlank()

		// 3. Syntax-highlighted code sample in previewed theme
		addSection("SYNTAX · " + strings.ToUpper(rt.syntax))
		const activeCodeRow = 3
		const codeGutter = 4
		for i, line := range themeShowcaseCodeLines {
			rowIdx := i
			codeLine := line
			rows = append(rows, func(y int) {
				isCur := rowIdx == activeCodeRow
				lineStyle := rt.base
				numStyle := styleLineNumber(rt.muted, false, font)
				if isCur {
					if rt.terminalPalette {
						numStyle = styleLineNumber(rt.accent, true, font)
					} else {
						lineStyle = rt.base.Background(rt.colors.line)
						a.fillPreview(rect{innerX, y, innerW, 1}, lineStyle)
						numStyle = styleLineNumber(lineStyle.Foreground(accentFg), true, font)
					}
				}
				a.putPreview(innerX, y, codeGutter-1, lineNumber(rowIdx+1, codeGutter-2), numStyle)
				if rowIdx == 2 {
					a.putPreview(innerX+codeGutter-1, y, 1, "▎", lineStyle.Foreground(rt.colors.info))
				} else if isCur {
					a.putPreview(innerX+codeGutter-1, y, 1, "▎", lineStyle.Foreground(rt.colors.success))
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
						if isCur && !rt.terminalPalette {
							st = st.Background(rt.colors.line)
						}
					}
					a.putPreview(codeX+col, y, gw, str, st)
					col += gw
				}
			})
		}
		addBlank()

		// 4. Git diff & status bar specimen
		addSection("DIFF & STATUS")
		rows = append(rows, func(y int) {
			addBg := rt.base
			if !rt.terminalPalette {
				addBg = rt.base.Background(mix(rt.base.GetBackground(), rt.colors.success, 14))
				a.fillPreview(rect{innerX, y, innerW, 1}, addBg)
			}
			a.putPreview(innerX, y, 2, "+ ", addBg.Foreground(rt.colors.success).Bold(font.AllowBold))
			a.putPreview(innerX+2, y, max(0, innerW-2), fitLabel(`theme := Apply(Palette{Name: "`+preset.Theme.Name+`"}, 1)`, max(0, innerW-2)), addBg)
		})
		rows = append(rows, func(y int) {
			delBg := rt.base
			if !rt.terminalPalette {
				delBg = rt.base.Background(mix(rt.base.GetBackground(), rt.colors.danger, 14))
				a.fillPreview(rect{innerX, y, innerW, 1}, delBg)
			}
			a.putPreview(innerX, y, 2, "- ", delBg.Foreground(rt.colors.danger).Bold(font.AllowBold))
			a.putPreview(innerX+2, y, max(0, innerW-2), fitLabel(`theme := oldTheme()`, max(0, innerW-2)), delBg.Foreground(rt.colors.muted))
		})
		rows = append(rows, func(y int) {
			barStyle := rt.chrome
			if rt.terminalPalette {
				barStyle = rt.base
			}
			a.fillPreview(rect{innerX, y, innerW, 1}, barStyle)
			col := 0
			putSeg := func(s string, st tcell.Style) {
				if col >= innerW {
					return
				}
				rem := innerW - col
				lbl := fitLabel(s, rem)
				a.putPreview(innerX+col, y, rem, lbl, st)
				col += text.Width(lbl, 4)
			}
			putSeg(" main ", barStyle.Foreground(accentFg).Bold(font.AllowBold))
			putSeg("  ✓ 0 ", barStyle.Foreground(rt.colors.success))
			putSeg(" ⚠ 1 ", barStyle.Foreground(rt.colors.warning))
			putSeg(" ✕ 0 ", barStyle.Foreground(rt.colors.danger))
			putSeg("  Go · UTF-8", barStyle.Foreground(rt.colors.muted))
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
		a.drawContentScrollbarStyled(rect{r.X, bodyY, r.W, bodyH}, &p.ScrollTop, len(rows), "modalBase", 0, scrollbarStyle{
			track: rt.base.Foreground(rt.colors.border),
			thumb: rt.base.Foreground(rt.colors.muted),
			drag:  rt.base.Foreground(accentFg),
		}, a.putPreview)
	}
}
