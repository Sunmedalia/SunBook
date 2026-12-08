package ui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

const (
	iconPreviewMinWidth  = 84
	iconPreviewMinHeight = 12
)

type iconPreview struct {
	baseModalContent
	Mode      string // "file" or "action"
	Rect      rect
	ScrollTop int
	MaxScroll int
}

func newIconPreview(mode string) *iconPreview {
	return &iconPreview{
		baseModalContent: baseModalContent{kind: modalKindIconPreview},
		Mode:             mode,
	}
}

func (p *iconPreview) ResetFrameGeometry() { p.Rect = rect{} }

func (p *iconPreview) Layout(_ *App, m *modal, w, h int) modalLayout {
	if m.Compact {
		return modalLayout{}
	}
	if w >= iconPreviewMinWidth && h >= iconPreviewMinHeight {
		l := computeSplitModalLayout(w, h, 36, 38, 4)
		p.Rect = l.RightRect
		return l
	}
	width := max(1, min(64, w-4))
	height := min(h-2, max(7, 5+len(m.Visible)))
	if height < 3 {
		height = h
	}
	x := (w - width) / 2
	y := max(1, (h-height)/3)
	return modalLayout{Box: rect{X: x, Y: y, W: width, H: height}}
}

func (p *iconPreview) RenderRightPane(a *App, m *modal, area rect) {
	a.drawIconPreview(m, area)
}

func (p *iconPreview) HandleMouse(a *App, m *modal, x, y int, _ bool, wheel int) bool {
	if wheel != 0 && p.Rect.contains(x, y) {
		a.scrollIconPreview(m, wheel)
		return true
	}
	return false
}

func (p *iconPreview) OnSelectionChanged(_ *App, _ *modal, changed bool) {
	if changed {
		p.ScrollTop = 0
	}
}

func (p *iconPreview) ScrollSecondary(a *App, m *modal, delta int) bool {
	if p.Rect.H > 0 {
		return a.scrollIconPreview(m, delta)
	}
	return false
}

func (a *App) iconPreviewActive(m *modal, w, h int) bool {
	return m != nil && m.iconPreview() != nil && !m.Compact && w >= iconPreviewMinWidth && h >= iconPreviewMinHeight
}

func resetIconPreviewScroll(m *modal) {
	if p := m.iconPreview(); p != nil {
		p.ScrollTop = 0
	}
}

func (a *App) scrollIconPreview(m *modal, delta int) bool {
	p := m.iconPreview()
	if p == nil || p.Rect.H <= 1 {
		return false
	}
	p.ScrollTop = max(0, min(p.MaxScroll, p.ScrollTop+delta))
	return true
}

func (a *App) selectedIconTheme(m *modal) string {
	if m != nil && m.Selected >= 0 && m.Selected < len(m.Visible) {
		if theme := m.Visible[m.Selected].IconTheme; theme != "" {
			return theme
		}
	}
	if p := m.iconPreview(); p != nil && p.Mode == "action" {
		return a.cfg.ActivityIcons
	}
	return a.cfg.FileIcons
}

func fileIconModeLabel(mode string) string {
	switch mode {
	case "auto":
		return "Auto"
	case "nerd":
		return "Nerd Font"
	case "expressive":
		return "Expressive"
	case "classic":
		return "Classic"
	default:
		return mode
	}
}

func actionIconModeLabel(mode string) string {
	switch mode {
	case "auto":
		return "Auto"
	case "nerd":
		return "Nerd Font"
	case "unicode":
		return "Unicode"
	case "ascii":
		return "ASCII"
	default:
		return mode
	}
}

func (a *App) drawIconPreview(m *modal, r rect) {
	p := m.iconPreview()
	if p == nil || r.W <= 4 || r.H <= 2 {
		return
	}
	a.fill(r, a.base)

	selectedMode := a.selectedIconTheme(m)
	headerStyle := a.chrome.Background(a.colors.inset)
	a.fill(rect{r.X, r.Y, r.W, 1}, headerStyle)

	isAction := p.Mode == "action"
	saved := selectedMode == a.cfg.FileIcons
	title := fileIconModeLabel(selectedMode)
	resolved := a.resolveFileIconMode(selectedMode)
	if isAction {
		saved = selectedMode == a.cfg.ActivityIcons
		title = actionIconModeLabel(selectedMode)
		resolved = a.resolveActivityIconMode(selectedMode)
	}
	if selectedMode == "auto" {
		if isAction {
			title = fmt.Sprintf("Auto → %s", actionIconModeLabel(resolved))
		} else {
			title = fmt.Sprintf("Auto → %s", fileIconModeLabel(resolved))
		}
	}

	badge := " PREVIEW "
	badgeStyle := headerStyle.Background(a.colors.raised).Foreground(a.base.GetForeground()).Bold(true)
	if saved && a.iconCaps.ExplicitOverride {
		badge = " SAVED "
	} else if saved {
		badge = " ACTIVE "
		badgeStyle = headerStyle.Background(a.accent.GetForeground()).Foreground(a.colors.onAccent).Bold(true)
		if a.usesTerminalPalette() {
			badgeStyle = a.accent.Reverse(true).Bold(true)
		}
	}
	badgeW := text.Width(badge, 4)
	titleMax := max(0, r.W-3-badgeW)
	a.put(r.X+1, r.Y, titleMax, fitLabel(title, titleMax), headerStyle.Foreground(a.accent.GetForeground()).Bold(true))
	if badgeW < r.W-3 {
		a.put(r.X+r.W-1-badgeW, r.Y, badgeW, badge, badgeStyle)
	}

	contentRect := rect{X: r.X, Y: r.Y + 1, W: r.W, H: max(0, r.H-1)}
	if contentRect.H <= 0 {
		p.MaxScroll = 0
		p.ScrollTop = 0
		return
	}

	innerX := contentRect.X + 1
	innerW := max(1, contentRect.W-3) // Reserve 1 left margin + 1 gap + 1 scrollbar column.
	var rows []func(y int)
	addBlank := func() {
		rows = append(rows, func(int) {})
	}
	addSection := func(heading string) {
		rows = append(rows, func(y int) {
			a.put(innerX, y, innerW, fitLabel(heading, innerW), a.base.Foreground(a.colors.muted).Bold(true))
			hw := text.Width(heading, 4)
			if hw+2 < innerW {
				a.put(innerX+hw+1, y, innerW-hw-1, strings.Repeat("─", innerW-hw-1), a.base.Foreground(a.colors.border))
			}
		})
	}
	addLine := func(textStr string, st tcell.Style) {
		rows = append(rows, func(y int) {
			a.put(innerX, y, innerW, fitLabel(textStr, innerW), st)
		})
	}

	// Summary, terminal auto-detection banner, and immediate glyph check at top.
	if selectedMode == "auto" {
		detail := a.iconCaps.Reason
		if !strings.HasPrefix(strings.ToLower(detail), strings.ToLower(a.iconCaps.Terminal)) {
			detail = fmt.Sprintf("%s (%s)", a.iconCaps.Terminal, detail)
		}
		addLine("Detected: "+detail, a.base.Foreground(a.colors.info))
	} else if isAction {
		switch resolved {
		case "nerd":
			addLine("Patched Nerd Font BMP glyphs · 2-space gap · two-tone tint", a.muted)
		case "unicode":
			addLine("Standard BMP Unicode symbols · works without Nerd Font", a.muted)
		default:
			addLine("Pure 7-bit ASCII symbols · safe for SSH, dumb & minimal TTYs", a.muted)
		}
	} else {
		switch resolved {
		case "nerd":
			addLine("Devicons & Seti BMP glyphs · semantic folders · 3-col align", a.muted)
		case "expressive":
			addLine("Pure width-2 native Emoji · zero U+FE0F · 3-col align", a.muted)
		default:
			addLine("Universal text & geometric marks · zero NF/Emoji · 4-col align", a.muted)
		}
	}

	if !isAction {
		addSection("TERMINAL COMPATIBILITY")
		rows = append(rows, func(y int) {
			x := innerX
			label := "Check: "
			a.put(x, y, innerW, label, a.muted)
			x += text.Width(label, 4)
			for _, g := range []struct {
				path string
				dir  bool
				open bool
			}{
				{"src", true, false},
				{"src", true, true},
				{"main.go", false, false},
				{"app.py", false, false},
				{"lib.rs", false, false},
				{"Dockerfile", false, false},
			} {
				if x >= innerX+innerW-2 {
					break
				}
				x += a.drawFileIconForMode(selectedMode, x, y, innerX+innerW-x, g.path, g.dir, g.open, a.base)
			}
		})
		if resolved == "nerd" {
			addLine("If boxes (□/?) appear above, pick Expressive or Classic.", a.base.Foreground(a.colors.warning))
		} else {
			addLine("Env override: SUNBOOK_ICONS=nerd|expressive|classic", a.muted)
		}
		addBlank()

		// Section 1: Files & Semantic Folders
		addSection("FILES & SEMANTIC FOLDERS")
		type treeSample struct {
			path, name       string
			depth            int
			dir, open, quiet bool
		}
		treeSamples := []treeSample{
			{"SunBook", "SunBook", -1, true, true, false},
			{".git", ".git", 0, true, false, true},
			{"internal", "internal", 0, true, true, false},
			{"internal/app.go", "app.go", 1, false, false, false},
			{"internal/editor.tsx", "editor.tsx", 1, false, false, false},
			{"docs", "docs", 0, true, false, false},
			{"tests", "tests", 0, true, false, false},
			{".config", ".config", 0, true, false, true},
			{"plugins", "plugins", 0, true, false, false},
			{"node_modules", "node_modules", 0, true, false, true},
		}
		for _, sample := range treeSamples {
			sample := sample
			rows = append(rows, func(y int) {
				if sample.depth < 0 {
					band := a.chrome.Background(a.colors.line)
					a.fill(rect{innerX, y, innerW, 1}, band)
					x := innerX + 1
					x += a.drawFileIconForMode(selectedMode, x, y, max(0, innerX+innerW-x), sample.path, true, true, band)
					a.put(x, y, max(0, innerX+innerW-x), fitLabel(sample.name, max(0, innerX+innerW-x)), band.Bold(true))
					return
				}
				x := innerX + sample.depth*2
				if sample.depth > 0 {
					a.put(innerX, y, 1, indentGuideGlyph, a.base.Foreground(a.colors.border))
				}
				prefix := "  "
				if sample.dir {
					prefix = "▸ "
					if sample.open {
						prefix = "▾ "
					}
				}
				a.put(x, y, 2, prefix, a.muted)
				x += 2
				st := a.base
				if sample.dir {
					if sample.quiet {
						st = st.Foreground(a.colors.muted)
					} else {
						st = st.Foreground(a.colors.folder).Bold(true)
					}
				} else if sample.quiet {
					st = st.Foreground(a.colors.muted)
				}
				x += a.drawFileIconForMode(selectedMode, x, y, max(0, innerX+innerW-x), sample.path, sample.dir, sample.open, st)
				a.put(x, y, max(0, innerX+innerW-x), fitLabel(sample.name, max(0, innerX+innerW-x)), st)
			})
		}
		addBlank()

		// Section 2: Languages & Special Files (2-column aligned grid)
		addSection("LANGUAGES & SPECIAL FILES")
		pairs := [][2]string{
			{"main.go", "app.py"},
			{"lib.rs", "index.ts"},
			{"App.tsx", "style.css"},
			{"Dockerfile", "Makefile"},
			{"package.json", "Cargo.lock"},
			{"README.md", ".env"},
		}
		colW := max(12, innerW/2)
		for _, pair := range pairs {
			pair := pair
			rows = append(rows, func(y int) {
				drawCell := func(cx, cw int, file string) {
					if cw <= 2 {
						return
					}
					n := a.drawFileIconForMode(selectedMode, cx, y, cw, file, false, false, a.base)
					a.put(cx+n, y, max(0, cw-n-1), fitLabel(file, max(0, cw-n-1)), a.base)
				}
				drawCell(innerX, colW, pair[0])
				if innerW-colW >= 10 {
					drawCell(innerX+colW, innerW-colW, pair[1])
				}
			})
		}
		addBlank()

		// Section 3: Editor Tabs
		addSection("EDITOR TABS")
		rows = append(rows, func(y int) {
			a.fill(rect{innerX, y, innerW, 1}, a.chrome)
			x := innerX
			drawSampleTab := func(file string, isActive bool) {
				st := a.chrome.Foreground(a.colors.muted)
				if isActive {
					st = styleActiveTab(a.base, a.accent.GetForeground(), a.fontDisplay())
				}
				span := a.fileIconSpanForMode(selectedMode, file, false, false)
				tw := min(innerX+innerW-x, text.Width(file, 4)+span+6)
				if tw < 8 {
					return
				}
				a.fill(rect{x, y, tw, 1}, st)
				if isActive {
					a.put(x, y, 1, "▎", a.accent)
				}
				n := a.drawTabFileIconForMode(selectedMode, x+2, y, max(0, tw-6), file, false, false, st)
				a.put(x+2+n, y, max(0, tw-6-n), fitLabel(file, max(0, tw-6-n)), st)
				a.put(x+tw-2, y, 1, "×", st.Foreground(a.colors.muted))
				x += tw + 1
			}
			drawSampleTab("main.go", true)
			drawSampleTab("README.md", false)
		})
	} else {
		addSection("TERMINAL COMPATIBILITY")
		rows = append(rows, func(y int) {
			parts := []string{
				a.actionIconForMode(selectedMode, "file.new", "New"),
				a.actionIconForMode(selectedMode, "file.newFolder", "New Folder"),
				a.actionIconForMode(selectedMode, "file.open", "Open"),
				a.actionIconForMode(selectedMode, "file.save", "Save"),
				a.actionIconForMode(selectedMode, "search.find", "Find"),
				a.actionIconForMode(selectedMode, "git.branches", "Branches"),
				a.actionIconForMode(selectedMode, "git.selectedDiff", "Diff"),
				a.actionIconForMode(selectedMode, "app.settings", "Settings"),
			}
			gap := "  "
			if resolved == "nerd" {
				gap = "   "
			}
			line := "Check: " + strings.Join(parts, gap)
			a.put(innerX, y, innerW, fitLabel(line, innerW), a.base.Foreground(a.colors.info))
		})
		if resolved == "nerd" {
			addLine("If boxes (□/?) appear above, pick Unicode or ASCII.", a.base.Foreground(a.colors.warning))
		} else {
			addLine("Env override: SUNBOOK_ICONS=nerd|unicode|ascii", a.muted)
		}
		addBlank()

		// Action & Sidebar Button Preview
		addSection("TOP TOOLBAR")
		type sampleBtn struct {
			id, label string
			compact   bool
			active    bool
		}
		drawBtnRow := func(btns []sampleBtn) {
			rows = append(rows, func(y int) {
				x := innerX
				for _, b := range btns {
					lbl := a.actionLabelForMode(selectedMode, b.id, b.label, b.compact)
					w := text.Width(lbl, 4) + 2
					if x+w > innerX+innerW {
						break
					}
					x += a.drawButtonForMode(selectedMode, x, y, lbl, b.id, "", b.active, false) + 1
				}
			})
		}
		drawBtnRow([]sampleBtn{
			{"file.open", "Open", false, false},
			{"file.save", "Save", false, false},
			{"edit.undo", "Undo", true, false},
			{"edit.redo", "Redo", true, false},
		})
		drawBtnRow([]sampleBtn{
			{"view.split", "Split", false, false},
			{"view.showTerminal", "Terminal", false, true},
			{"search.find", "Find", false, false},
			{"app.help", "Help", false, false},
		})
		addBlank()

		addSection("ACTIVITY BAR & FILE ACTIONS")
		rows = append(rows, func(y int) {
			x := innerX
			for i, act := range []struct{ id, label string }{
				{"activity.explorer", "Explorer"},
				{"activity.search", "Search"},
				{"activity.git", "Git"},
				{"activity.plugins", "Plugins"},
				{"app.settings", "Settings"},
			} {
				st := a.base.Background(a.colors.inset).Foreground(a.colors.muted)
				if i == 0 {
					st = st.Background(mix(a.colors.inset, a.accent.GetForeground(), 14)).Foreground(a.accent.GetForeground())
				}
				icon := a.actionIconForMode(selectedMode, act.id, act.label)
				tileW := max(3, text.Width(icon, 4)+2)
				if x+tileW > innerX+innerW {
					break
				}
				a.fill(rect{x, y, tileW, 1}, st)
				a.put(x+1, y, tileW-1, icon, st)
				x += tileW + 1
			}
			if x+2 < innerX+innerW {
				a.put(x, y, 1, "│", a.base.Foreground(a.colors.border))
				x += 2
			}
			for _, hdr := range []struct{ id, label string }{
				{"file.new", "New"},
				{"file.newFolder", "New Folder"},
				{"explorer.delete", "Delete"},
				{"explorer.refresh", "Refresh"},
			} {
				lbl := a.actionLabelForMode(selectedMode, hdr.id, hdr.label, true)
				w := text.Width(lbl, 4) + 2
				if x+w > innerX+innerW {
					break
				}
				x += a.drawButtonForMode(selectedMode, x, y, lbl, hdr.id, "", false, false) + 1
			}
		})
		addBlank()

		addSection("SOURCE CONTROL & PANEL")
		rows = append(rows, func(y int) {
			x := innerX
			branchIcon := a.actionIconForMode(selectedMode, "git.branches", "Branches")
			branchText := iconWithLabel(branchIcon, "main")
			if resolved == "ascii" {
				branchText = "git: main"
			}
			a.put(x, y, min(innerW, text.Width(branchText, 4)), branchText, a.base.Foreground(a.colors.folder).Bold(true))
			x += text.Width(branchText, 4) + 2
			for _, b := range []sampleBtn{
				{"git.commit", "Commit", false, false},
				{"git.stage", "Stage", false, false},
				{"git.selectedDiff", "Diff", true, false},
				{"git.history", "Log", true, false},
			} {
				lbl := a.actionLabelForMode(selectedMode, b.id, b.label, b.compact)
				w := text.Width(lbl, 4) + 2
				if x+w > innerX+innerW {
					break
				}
				x += a.drawButtonForMode(selectedMode, x, y, lbl, b.id, "", false, false) + 1
			}
		})
		drawBtnRow([]sampleBtn{
			{"view.problems", "Problems", false, false},
			{"terminal.new", "New", true, false},
			{"terminal.kill", "Kill", true, false},
			{"terminal.copy", "Copy", true, false},
			{"terminal.paste", "Paste", true, false},
			{"view.panelDock", "Right", false, false},
			{"view.hidePanel", "Hide", true, false},
		})
	}

	p.MaxScroll = max(0, len(rows)-contentRect.H)
	p.ScrollTop = max(0, min(p.ScrollTop, p.MaxScroll))
	for i := 0; i < contentRect.H && p.ScrollTop+i < len(rows); i++ {
		rows[p.ScrollTop+i](contentRect.Y + i)
	}
	a.drawContentScrollbar(contentRect, &p.ScrollTop, len(rows), "modalBase", 0)
}
