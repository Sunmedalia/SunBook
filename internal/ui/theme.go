package ui

import (
	"fmt"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/terminal"

	"github.com/gdamore/tcell/v3"
)

// Surfaces follow the configured background/foreground so custom themes retain
// the same hierarchy as the default SunBook night workbench.
type palette struct {
	border, raised, hover, inset, line, selection   tcell.Color
	muted, disabled, folder, success, warning, info tcell.Color
	danger, shadow, onAccent                        tcell.Color
}

type resolvedTheme struct {
	base, chrome, muted, accent, selected tcell.Style
	colors                                palette
	syntax                                string
	terminalPalette                       bool
}

func mix(a, b tcell.Color, percent int32) tcell.Color {
	if !a.Valid() || !b.Valid() {
		return tcell.ColorDefault
	}
	ar, ag, ab := a.RGB()
	br, bg, bb := b.RGB()
	return tcell.NewRGBColor(ar+(br-ar)*percent/100, ag+(bg-ag)*percent/100, ab+(bb-ab)*percent/100)
}

func resolveThemeStyle(theme config.Theme, termColors terminal.DefaultColors) resolvedTheme {
	syntax := theme.Syntax
	bg := tcell.GetColor(theme.Background)
	fg := tcell.GetColor(theme.Foreground)
	accent := tcell.GetColor(theme.Accent)
	if theme.Name == "auto" || theme.Name == "terminal-default" {
		if termColors.Background.Valid() {
			bg = termColors.Background
		}
		if lightBackground(bg) {
			fg, accent, syntax = tcell.GetColor("#24292e"), tcell.GetColor("#0969da"), "github"
		}
		if termColors.Foreground.Valid() {
			fg = termColors.Foreground
		}
	}
	base := tcell.StyleDefault.Background(bg).Foreground(fg)
	colors := palette{
		border: mix(bg, fg, 18), raised: mix(bg, fg, 13), hover: mix(bg, fg, 23),
		inset: mix(bg, tcell.ColorBlack, 18), line: mix(bg, fg, 4),
		selection: mix(bg, accent, 24), muted: mix(bg, fg, 64), disabled: mix(bg, fg, 36),
		folder: tcell.GetColor("#8ABEB7"), success: tcell.GetColor("#9BC99A"), warning: tcell.GetColor("#E5C07B"), info: tcell.GetColor("#7AA2F7"), danger: tcell.GetColor("#E79A95"),
		shadow: mix(bg, tcell.ColorBlack, 40), onAccent: tcell.GetColor("#161E2B"),
	}
	if lightBackground(bg) {
		colors.inset = mix(bg, fg, 4)
		colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#0969da"), tcell.GetColor("#1a7f37"), tcell.GetColor("#9a6700"), tcell.GetColor("#0969da"), tcell.GetColor("#cf222e")
		switch theme.Name {
		case "catppuccin-latte":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#0d5f64"), tcell.GetColor("#226217"), tcell.GetColor("#7c4a00"), tcell.GetColor("#174ebc"), tcell.GetColor("#ac0c2e")
		case "tokyo-night-day":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#005572"), tcell.GetColor("#3a5624"), tcell.GetColor("#644a25"), tcell.GetColor("#184b9c"), tcell.GetColor("#912727")
		case "gruvbox-light":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#065d6e"), tcell.GetColor("#595808"), tcell.GetColor("#784b06"), tcell.GetColor("#065d6e"), tcell.GetColor("#9d0006")
		case "rose-pine-dawn":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#245f77"), tcell.GetColor("#245f77"), tcell.GetColor("#7c4e07"), tcell.GetColor("#644f80"), tcell.GetColor("#894257")
		case "solarized-light":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#15655e"), tcell.GetColor("#506100"), tcell.GetColor("#775500"), tcell.GetColor("#175d96"), tcell.GetColor("#ac2522")
		}
	} else {
		switch theme.Name {
		case "tokyo-night":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#7dcfff"), tcell.GetColor("#9ece6a"), tcell.GetColor("#e0af68"), tcell.GetColor("#7aa2f7"), tcell.GetColor("#f7768e")
		case "dracula":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#8be9fd"), tcell.GetColor("#50fa7b"), tcell.GetColor("#f1fa8c"), tcell.GetColor("#8be9fd"), tcell.GetColor("#ff5555")
		case "nord":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#81a1c1"), tcell.GetColor("#a3be8c"), tcell.GetColor("#ebcb8b"), tcell.GetColor("#88c0d0"), tcell.GetColor("#bf616a")
		case "gruvbox-dark":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#83a598"), tcell.GetColor("#b8bb26"), tcell.GetColor("#fabd2f"), tcell.GetColor("#83a598"), tcell.GetColor("#fb4934")
		case "catppuccin-mocha":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#89dceb"), tcell.GetColor("#a6e3a1"), tcell.GetColor("#f9e2af"), tcell.GetColor("#89b4fa"), tcell.GetColor("#f598b2")
		case "one-dark":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#68c7d4"), tcell.GetColor("#9cc57e"), tcell.GetColor("#e5c07b"), tcell.GetColor("#7ec0f7"), tcell.GetColor("#f4a1a8")
		case "monokai":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#66d9ef"), tcell.GetColor("#a6e22e"), tcell.GetColor("#e6db74"), tcell.GetColor("#66d9ef"), tcell.GetColor("#ffa6c4")
		case "rose-pine":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#9ccfd8"), tcell.GetColor("#9ccfd8"), tcell.GetColor("#f6c177"), tcell.GetColor("#c4a7e7"), tcell.GetColor("#f497b2")
		case "solarized-dark":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#5cd1c7"), tcell.GetColor("#b5cc2e"), tcell.GetColor("#e0b83e"), tcell.GetColor("#7ec4f7"), tcell.GetColor("#f79f9c")
		case "github-dark":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#79c0ff"), tcell.GetColor("#3fb950"), tcell.GetColor("#d29922"), tcell.GetColor("#58a6ff"), tcell.GetColor("#ff7b72")
		case "evergarden":
			colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.GetColor("#97cca3"), tcell.GetColor("#b2c98f"), tcell.GetColor("#dbbc7f"), tcell.GetColor("#94cbc3"), tcell.GetColor("#f5adae")
		}
	}
	r, g, b := accent.RGB()
	if r*299+g*587+b*114 < 145000 {
		colors.onAccent = tcell.GetColor("#F5F7FA")
	}
	muted := base.Foreground(colors.muted)
	accentStyle := base.Foreground(accent)
	chrome := base.Background(mix(bg, fg, 5))
	selected := base.Background(colors.selection)
	termPalette := theme.Name == "terminal-default" || (theme.Name == "auto" && !termColors.Background.Valid())
	if termPalette {
		base = base.Foreground(tcell.ColorDefault).Background(tcell.ColorDefault)
		colors.muted, colors.disabled, colors.border = tcell.ColorGray, tcell.ColorGray, tcell.ColorGray
		colors.folder, colors.success, colors.warning, colors.info, colors.danger = tcell.ColorBlue, tcell.ColorGreen, tcell.ColorYellow, tcell.ColorBlue, tcell.ColorRed
		colors.onAccent = tcell.ColorDefault
		muted = base.Foreground(colors.muted)
		accentStyle = base.Foreground(tcell.ColorBlue)
		chrome = chrome.Foreground(tcell.ColorDefault)
		selected = selected.Foreground(tcell.ColorDefault)
		syntax = "terminal-dark"
		if lightBackground(bg) {
			syntax = "terminal-light"
		}
	}
	return resolvedTheme{
		base:            base,
		chrome:          chrome,
		muted:           muted,
		accent:          accentStyle,
		selected:        selected,
		colors:          colors,
		syntax:          syntax,
		terminalPalette: termPalette,
	}
}

func (a *App) initTheme() {
	a.themeColorCache = nil
	a.terminalColors = a.readTerminalColors()
	resolved := resolveThemeStyle(a.cfg.Theme, a.terminalColors)
	a.themeSyntax = resolved.syntax
	a.base = resolved.base
	a.colors = resolved.colors
	a.muted = resolved.muted
	a.accent = resolved.accent
	a.chrome = resolved.chrome
	a.selected = resolved.selected
}

type terminalColorSource interface {
	DefaultColors() terminal.DefaultColors
	RequestColors()
}

func (a *App) readTerminalColors() terminal.DefaultColors {
	colors := terminal.ColorsFromEnv()
	if tty, ok := a.screen.Tty(); ok {
		if source, ok := tty.(terminalColorSource); ok {
			actual := source.DefaultColors()
			if actual.Foreground.Valid() {
				colors.Foreground = actual.Foreground
			}
			if actual.Background.Valid() {
				colors.Background = actual.Background
			}
		}
	}
	return colors
}

func isTerminalAdaptiveTheme(name string) bool {
	return name == "auto" || name == "terminal-default"
}

func (a *App) previewingTerminalTheme() bool {
	m := a.modal
	if m == nil || m.themePreview() == nil || len(m.Visible) == 0 {
		return false
	}
	w, h := a.screen.Size()
	if !a.themePreviewActive(m, w, h) {
		return false
	}
	if m.Selected < 0 || m.Selected >= len(m.Visible) {
		return false
	}
	return isTerminalAdaptiveTheme(m.Visible[m.Selected].ThemePreset)
}

func (a *App) requestTerminalColors() {
	if !isTerminalAdaptiveTheme(a.cfg.Theme.Name) && !a.previewingTerminalTheme() {
		return
	}
	if tty, ok := a.screen.Tty(); ok {
		if source, ok := tty.(terminalColorSource); ok {
			source.RequestColors()
		}
	}
}

func (a *App) refreshTerminalTheme() {
	activeAdaptive := isTerminalAdaptiveTheme(a.cfg.Theme.Name)
	previewAdaptive := a.previewingTerminalTheme()
	if !activeAdaptive && !previewAdaptive {
		return
	}
	actual := a.readTerminalColors()
	if actual == a.terminalColors {
		return
	}
	if activeAdaptive {
		a.applyTheme(a.cfg.Theme)
		return
	}
	a.terminalColors = actual
	a.invalidate()
}

func (a *App) usesTerminalPalette() bool {
	return a.cfg.Theme.Name == "terminal-default" || (a.cfg.Theme.Name == "auto" && !a.terminalColors.Background.Valid())
}

var ansiPalette = []tcell.Color{
	tcell.ColorBlack, tcell.ColorMaroon, tcell.ColorGreen, tcell.ColorOlive,
	tcell.ColorNavy, tcell.ColorPurple, tcell.ColorTeal, tcell.ColorSilver,
	tcell.ColorGray, tcell.ColorRed, tcell.ColorLime, tcell.ColorYellow,
	tcell.ColorBlue, tcell.ColorFuchsia, tcell.ColorAqua, tcell.ColorWhite,
}

// Route all workbench surfaces through this function so dialogs, selections,
// diff rows and gutters cannot accidentally paint a background in default mode.
// Child terminal cells bypass it: explicit shell/application colors stay intact.
func (a *App) workbenchStyle(style tcell.Style) tcell.Style {
	if !a.usesTerminalPalette() {
		return style
	}
	bg := style.GetBackground()
	if bg == a.colors.selection || bg == a.colors.hover {
		style = style.Reverse(true)
	}
	fg := style.GetForeground()
	if fg.IsRGB() {
		if a.themeColorCache == nil {
			a.themeColorCache = map[tcell.Color]tcell.Color{}
		}
		if cached, ok := a.themeColorCache[fg]; ok {
			fg = cached
		} else {
			converted := tcell.FindColor(fg, ansiPalette)
			a.themeColorCache[fg] = converted
			fg = converted
		}
	}
	return style.Background(tcell.ColorDefault).Foreground(fg)
}

func lightBackground(color tcell.Color) bool {
	r, g, b := color.RGB()
	return r*299+g*587+b*114 >= 145000
}

func (a *App) chooseTheme() {
	presets := config.ThemePresets()
	choices := make([]item, 0, len(presets))
	selected := 0
	darkCount, lightCount, termCount := 0, 0, 0
	for _, preset := range presets {
		preset := preset
		switch preset.Tone() {
		case "light":
			lightCount++
		case "terminal":
			termCount++
		default:
			darkCount++
		}
		label := preset.Label
		if a.cfg.Theme == preset.Theme {
			label += " · current"
			selected = len(choices)
		}
		swatch := [3]string{preset.Theme.Background, preset.Theme.Foreground, preset.Theme.Accent}
		if preset.Theme.Name == "auto" || preset.Theme.Name == "terminal-default" {
			swatch = [3]string{}
		}
		choices = append(choices, item{
			Label:       label,
			Detail:      preset.Description,
			Search:      preset.Theme.Name + " " + preset.Description,
			Swatch:      swatch,
			ThemePreset: preset.Theme.Name,
			Action: func() {
				a.applyTheme(preset.Theme)
				if a.cfg.FilePath != "" {
					if err := config.SaveTheme(a.cfg.FilePath, preset.Theme.Name); err != nil {
						a.notify("Theme applied for this session; could not save: " + err.Error())
						return
					}
				}
				a.notify("Theme: " + preset.Label)
			},
		})
	}
	subtitle := fmt.Sprintf("%d themes · %d dark · %d light · %d terminal", len(presets), darkCount, lightCount, termCount)
	a.setModal(&modal{
		Title:        "Color Theme",
		Subtitle:     subtitle,
		InputEnabled: true,
		Filter:       true,
		Items:        choices,
		Selected:     selected,
		Content:      newThemePreview(),
		Placeholder:  "Filter themes (name, dark, light…)",
		Hint:         "↑/↓ preview · Ctrl+↑/↓ scroll · Enter applies & saves · Esc cancels",
	})
}

func (a *App) applyTheme(theme config.Theme) {
	a.invalidate()
	a.cfg.Theme = theme
	a.themeSeq++
	a.initTheme()
	a.requestTerminalColors()
	a.syncTerminalThemeColors()
	a.screen.SetStyle(a.base)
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

func (a *App) rehighlightComparison(c *gitComparison) {
	pair, base, syntax, seq, font := c.Pair, a.base, a.themeSyntax, a.themeSeq, a.fontDisplay()
	go func() {
		view := &gitComparison{Pair: pair}
		view.highlightWithFont(base, syntax, font)
		a.post(func() {
			if a.comparison == c && a.themeSeq == seq {
				c.Highlights = view.Highlights
			}
		})
	}()
}

func (a *App) inputStyle(focused bool) tcell.Style {
	style := a.base.Background(a.colors.inset).Underline(tcell.UnderlineStyleSolid, a.colors.border)
	if focused {
		style = style.Underline(tcell.UnderlineStyleSolid, a.accent.GetForeground())
	}
	return style
}

// A file stays visibly selected when opening it transfers focus to the editor.
// Keep the marker separate from the icon so both remain readable in narrow rows.
func (a *App) drawFileSelection(r rect, focused bool) tcell.Style {
	style := a.selected
	if focused {
		style = style.Bold(true)
	} else {
		style = a.chrome.Background(mix(a.chrome.GetBackground(), a.accent.GetForeground(), 16))
	}
	a.fill(r, style)
	a.put(r.X, r.Y, 1, "▎", style.Foreground(a.accent.GetForeground()).Bold(true))
	return style
}
