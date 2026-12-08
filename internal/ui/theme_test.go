package ui

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/chroma/v2/styles"
	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/terminal"
)

func TestThemePickerFiltersAppliesAndPersists(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":2}`), 0600)
	a.typeInput("unsaved draft 👩‍💻")
	doc, head := a.view().Doc, a.view().Head()
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyCtrlT, "", 0))
	if a.modal == nil || a.modal.Title != "Color Theme" || len(a.modal.Visible) != len(config.ThemePresets()) {
		t.Fatal("theme shortcut did not open picker")
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.cfg.Theme != config.Default().Theme {
		t.Fatal("cancelling changed theme")
	}
	a.palette()
	a.paste("Color Theme")
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.modal == nil || a.modal.Title != "Color Theme" {
		t.Fatal("theme command missing from palette")
	}
	a.paste("GitHub Light")
	if len(a.modal.Visible) != 1 || a.modal.Visible[0].Swatch[0] != "#ffffff" {
		t.Fatal("theme filter or palette swatch is wrong")
	}
	a.draw()
	click(a, a.modalRect.X+20, a.modal.ListY)
	saved, err := config.Load(a.cfg.FilePath)
	if a.modal != nil || a.cfg.Theme.Name != "github-light" || err != nil || saved.Theme != a.cfg.Theme || saved.TabSize != 2 {
		t.Fatal("theme click did not apply and persist", err)
	}
	if a.view().Doc != doc || doc.Buffer.String() != "unsaved draft 👩‍💻" || a.view().Head() != head || !doc.Dirty() {
		t.Fatal("theme selection changed the editor")
	}
}

func TestAutoThemeFollowsTerminalLightAndDarkColors(t *testing.T) {
	t.Setenv("COLORFGBG", "0;15")
	a, _ := testApp(t)
	auto, _ := config.FindTheme("auto")
	a.applyTheme(auto.Theme)
	if a.base.GetBackground() != tcell.ColorWhite.TrueColor() || a.base.GetForeground() != tcell.ColorBlack.TrueColor() || a.themeSyntax != "github" {
		t.Fatal("Auto did not adopt light terminal colors")
	}
	doc := a.view().Doc
	doc.Path = filepath.Join(a.root, "auto.go")
	a.typeInput("package main\n")
	a.runHighlight(doc)
	oldHighlight := nextThemeUpdate(t, a)
	t.Setenv("COLORFGBG", "15;0")
	a.refreshTerminalTheme()
	oldHighlight()
	if a.base.GetBackground() != tcell.ColorBlack.TrueColor() || a.base.GetForeground() != tcell.ColorWhite.TrueColor() || a.themeSyntax != "github-dark" || len(a.highlight) != 0 {
		t.Fatal("Auto did not follow a changed terminal palette or kept stale highlights")
	}
	t.Setenv("COLORFGBG", "")
	a.refreshTerminalTheme()
	if a.base.GetBackground() != tcell.ColorDefault || a.base.GetForeground() != tcell.ColorDefault {
		t.Fatal("unsupported detection must fall back to terminal defaults")
	}
}

func TestTerminalDefaultUsesNoPaintedBackgroundsAndKeepsShellColors(t *testing.T) {
	a, _ := testApp(t)
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	insertSource(a, "package main\nvar name = \"hello\"\n")
	a.view().Doc.Path = filepath.Join(a.root, "main.go")
	a.highlight[a.view().Doc] = highlights{Version: a.view().Doc.Buffer.Version,
		Spans: syntaxSpans("main.go", a.view().Doc.Buffer.String(), a.base, a.themeSyntax)}
	for _, panel := range []string{"Explorer", "Search", "Git"} {
		a.sidebarView = panel
		a.draw()
		assertTerminalBackgrounds(t, a)
	}
	a.help()
	a.draw()
	assertTerminalBackgrounds(t, a)
	a.modal = nil
	selected := a.workbenchStyle(a.selected)
	if selected.GetAttributes()&tcell.AttrReverse == 0 {
		t.Fatal("terminal-default selection needs a visible terminal reverse-video marker")
	}
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw() // Resize before inserting a known test cell.
	a.term.Feed([]byte("\x1b[2J\x1b[H\x1b[31;44mX\x1b[0m"))
	a.draw()
	cell, style, _ := a.screen.Get(a.panelRect.X, a.panelRect.Y)
	if cell != "X" || style.GetBackground() == tcell.ColorDefault || style.GetForeground() == tcell.ColorDefault {
		t.Fatal("default theme discarded a child terminal's explicit ANSI colors")
	}
}

func assertTerminalBackgrounds(t *testing.T, a *App) {
	t.Helper()
	w, h := a.screen.Size()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			_, style, _ := a.screen.Get(x, y)
			if style.GetBackground() != tcell.ColorDefault || style.GetForeground().IsRGB() {
				t.Fatalf("terminal palette was replaced at %d,%d: %+v", x, y, style)
			}
		}
	}
}

func TestAllThemesRenderWithMatchingSyntaxAndReadableSurfaces(t *testing.T) {
	a, _ := testApp(t)
	doc := a.view().Doc
	doc.Path = filepath.Join(a.root, "main.go")
	a.typeInput("package main\nvar message = \"hello\"\n// comment\n")
	for _, preset := range config.ThemePresets() {
		t.Run(preset.Theme.Name, func(t *testing.T) {
			if _, ok := styles.Registry[preset.Theme.Syntax]; !ok {
				t.Fatal("preset has no syntax theme", preset.Theme.Syntax)
			}
			a.applyTheme(preset.Theme)
			a.highlightDue[doc] = time.Time{}
			a.flushHighlights()
			waitUpdates(t, a, func() bool { return a.highlight[doc].Version == doc.Buffer.Version })
			for _, span := range a.highlight[doc].Spans {
				if span.Style.GetBackground() != a.base.GetBackground() {
					t.Fatal("highlight retained the previous background")
				}
			}
			for _, panel := range []string{"Explorer", "Search", "Git"} {
				a.sidebarView = panel
				a.draw()
				_, style, _ := a.screen.Get(0, 2)
				if (style.GetBackground() == tcell.ColorDefault) != a.usesTerminalPalette() {
					t.Fatal("surface lost configured theme", panel)
				}
			}
			if preset.Tone() == "light" {
				if !lightBackground(a.base.GetBackground()) || a.colors.success == tcell.GetColor("#9BC99A") || a.colors.inset == mix(a.base.GetBackground(), tcell.ColorBlack, 18) {
					t.Fatal("light theme reused low-contrast dark surfaces")
				}
			}
			if preset.Tone() == "dark" {
				if lightBackground(a.base.GetBackground()) {
					t.Fatal("dark theme resolved as light background")
				}
			}
			if preset.Tone() == "dark" || preset.Tone() == "light" {
				bg := a.base.GetBackground()
				fg := a.base.GetForeground()
				acc := a.accent.GetForeground()
				if cr := contrastRatio(fg, bg); cr < 4.5 {
					t.Fatalf("%s fg/bg contrast too low: %.2f", preset.Theme.Name, cr)
				}
				if cr := contrastRatio(acc, bg); cr < 4.5 {
					t.Fatalf("%s accent/bg contrast too low: %.2f", preset.Theme.Name, cr)
				}
				if cr := contrastRatio(a.colors.onAccent, acc); cr < 4.5 {
					t.Fatalf("%s onAccent/accent contrast too low: %.2f", preset.Theme.Name, cr)
				}
			}
		})
	}
}

func contrastRatio(a, b tcell.Color) float64 {
	lum := func(c tcell.Color) float64 {
		r, g, bl := c.RGB()
		lin := func(v int32) float64 {
			f := float64(v) / 255.0
			if f <= 0.03928 {
				return f / 12.92
			}
			return math.Pow((f+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(bl)
	}
	l1, l2 := lum(a), lum(b)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func TestLightThemesKeepDistinctSemanticPalettesAndRespectCustomBackgroundPolarity(t *testing.T) {
	a, _ := testApp(t)
	ghLight, _ := config.FindTheme("github-light")
	a.applyTheme(ghLight.Theme)
	ghSuccess := a.colors.success

	for _, name := range []string{"catppuccin-latte", "tokyo-night-day", "gruvbox-light", "rose-pine-dawn", "solarized-light"} {
		preset, ok := config.FindTheme(name)
		if !ok {
			t.Fatalf("missing preset %q", name)
		}
		a.applyTheme(preset.Theme)
		if !lightBackground(a.base.GetBackground()) {
			t.Fatalf("%s did not register as light background", name)
		}
		if a.colors.success == ghSuccess {
			t.Fatalf("%s semantic palette was overwritten by generic light defaults", name)
		}
		if a.colors.inset != mix(a.base.GetBackground(), a.base.GetForeground(), 4) {
			t.Fatalf("%s did not use light inset surface", name)
		}
	}

	// Overriding a dark theme with a light background must switch to high-contrast light semantics.
	dracula, _ := config.FindTheme("dracula")
	overriddenLight := dracula.Theme
	overriddenLight.Background = "#ffffff"
	a.applyTheme(overriddenLight)
	if a.colors.warning == tcell.GetColor("#f1fa8c") || a.colors.inset == mix(a.base.GetBackground(), tcell.ColorBlack, 18) {
		t.Fatal("dark theme with light custom background kept dark low-contrast surfaces")
	}

	// Overriding a light theme with a dark background must switch to dark semantics.
	latte, _ := config.FindTheme("catppuccin-latte")
	overriddenDark := latte.Theme
	overriddenDark.Background = "#11111b"
	a.applyTheme(overriddenDark)
	if a.colors.danger == tcell.GetColor("#d20f39") || a.colors.inset != mix(a.base.GetBackground(), tcell.ColorBlack, 18) {
		t.Fatal("light theme with dark custom background kept light surfaces")
	}
}

func TestThemePickerLivePreviewFilterScrollCancelAndTerminalDefault(t *testing.T) {
	a, screen := testApp(t)
	screen.SetSize(vt.Coord{X: 110, Y: 32})
	a.screen.Sync()
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	originalTheme := a.cfg.Theme

	a.chooseTheme()
	a.draw()
	if a.modal == nil || a.modal.themePreview() == nil || a.modal.themePreview().Rect.W <= 0 || a.modal.themePreview().Rect.H <= 0 {
		t.Fatal("wide terminal did not activate split theme preview")
	}
	if !strings.Contains(a.modal.Subtitle, "themes") {
		t.Fatalf("expected theme count subtitle, got %q", a.modal.Subtitle)
	}

	// ASCII filter "rose" must match accented Rosé Pine themes via Search metadata.
	a.paste("rose")
	if len(a.modal.Visible) != 2 {
		t.Fatalf("expected 2 Rosé Pine matches for 'rose', got %d: %+v", len(a.modal.Visible), a.modal.Visible)
	}
	a.draw()
	pr := a.modal.themePreview().Rect
	_, cellStyle, _ := a.screen.Get(pr.X+1, pr.Y+2)
	if cellStyle.GetBackground() != tcell.GetColor("#191724") {
		t.Fatalf("preview did not render Rosé Pine background, got %v", cellStyle.GetBackground())
	}

	// Moving down previews Rosé Pine Dawn live without mutating active theme.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.draw()
	_, dawnStyle, _ := a.screen.Get(pr.X+1, pr.Y+2)
	if dawnStyle.GetBackground() != tcell.GetColor("#faf4ed") {
		t.Fatalf("preview did not update to Rosé Pine Dawn background, got %v", dawnStyle.GetBackground())
	}
	if a.cfg.Theme != originalTheme {
		t.Fatal("browsing themes mutated the active theme before confirmation")
	}

	// Clicking inside the preview pane must not accept or close the modal.
	click(a, pr.X+2, pr.Y+2)
	if a.modal == nil || a.cfg.Theme != originalTheme {
		t.Fatal("clicking theme preview pane unexpectedly accepted selection")
	}

	// Filter by tone ("light") and verify all light themes appear.
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("light")
	if len(a.modal.Visible) < 6 {
		t.Fatalf("expected at least 6 matches for 'light', got %d", len(a.modal.Visible))
	}

	// Empty filter state renders cleanly without panic.
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("no-such-theme-xyz")
	a.draw()
	if len(a.modal.Visible) != 0 || a.modal.themePreview().MaxScroll != 0 {
		t.Fatal("empty theme filter state not handled cleanly")
	}

	// Clear filter and verify scrolling on a shorter screen resets on theme switch.
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	screen.SetSize(vt.Coord{X: 100, Y: 16})
	a.screen.Sync()
	a.draw()
	if a.modal.themePreview().MaxScroll <= 0 {
		t.Fatalf("expected scrollable theme preview on 100x16 screen, MaxScroll=%d", a.modal.themePreview().MaxScroll)
	}
	a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModCtrl))
	if a.modal.themePreview().ScrollTop != 1 {
		t.Fatalf("Ctrl+Down did not scroll theme preview, ScrollTop=%d", a.modal.themePreview().ScrollTop)
	}
	a.key(tcell.NewEventKey(tcell.KeyUp, "", tcell.ModCtrl))
	if a.modal.themePreview().ScrollTop != 0 {
		t.Fatalf("Ctrl+Up did not scroll theme preview back, ScrollTop=%d", a.modal.themePreview().ScrollTop)
	}
	a.draw()
	pr = a.modal.themePreview().Rect
	a.mouse(tcell.NewEventMouse(pr.X+2, pr.Y+2, tcell.WheelDown, 0))
	if a.modal.themePreview().ScrollTop == 0 {
		t.Fatal("mouse wheel over preview pane did not scroll theme preview")
	}
	a.draw()
	barX := pr.X + pr.W - 1
	barBottomY := pr.Y + pr.H - 1
	a.mouse(tcell.NewEventMouse(barX, barBottomY, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(barX, barBottomY, 0, 0))
	if a.modal.themePreview().ScrollTop != a.modal.themePreview().MaxScroll {
		t.Fatalf("clicking bottom of theme preview scrollbar did not jump to bottom: ScrollTop=%d MaxScroll=%d", a.modal.themePreview().ScrollTop, a.modal.themePreview().MaxScroll)
	}
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	if a.modal.themePreview().ScrollTop != 0 {
		t.Fatal("switching selected theme did not reset preview scroll")
	}

	// Narrow screen disables split preview gracefully.
	screen.SetSize(vt.Coord{X: 72, Y: 22})
	a.screen.Sync()
	a.draw()
	if a.modal.themePreview().Rect.W != 0 {
		t.Fatal("narrow terminal should disable split theme preview")
	}

	// Esc cancels without mutating theme.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.modal != nil || a.cfg.Theme != originalTheme {
		t.Fatal("cancelling theme picker did not preserve original theme")
	}

	// In terminal-default mode, opening the theme preview must never paint RGB backgrounds.
	screen.SetSize(vt.Coord{X: 110, Y: 32})
	a.screen.Sync()
	termPreset, _ := config.FindTheme("terminal-default")
	a.applyTheme(termPreset.Theme)
	a.chooseTheme()
	a.paste("Catppuccin Mocha")
	a.draw()
	assertTerminalBackgrounds(t, a)
}

func TestNewThemesSemanticContrastAcrossActualSurfaces(t *testing.T) {
	a, _ := testApp(t)
	newThemes := []string{
		"catppuccin-mocha", "one-dark", "monokai", "rose-pine", "solarized-dark", "github-dark", "evergarden",
		"catppuccin-latte", "tokyo-night-day", "gruvbox-light", "rose-pine-dawn", "solarized-light",
	}
	for _, name := range newThemes {
		t.Run(name, func(t *testing.T) {
			preset, ok := config.FindTheme(name)
			if !ok {
				t.Fatalf("missing preset %q", name)
			}
			a.applyTheme(preset.Theme)
			surfaces := []struct {
				name  string
				color tcell.Color
			}{
				{"base", a.base.GetBackground()},
				{"chrome", a.chrome.GetBackground()},
				{"line", a.colors.line},
				{"selection", a.selected.GetBackground()},
				{"unfocusedSelection", mix(a.chrome.GetBackground(), a.accent.GetForeground(), 16)},
			}
			semantics := []struct {
				name  string
				color tcell.Color
			}{
				{"folder", a.colors.folder},
				{"success", a.colors.success},
				{"warning", a.colors.warning},
				{"info", a.colors.info},
				{"danger", a.colors.danger},
			}
			for _, sem := range semantics {
				for _, surf := range surfaces {
					if cr := contrastRatio(sem.color, surf.color); cr < 4.5 {
						t.Fatalf("%s semantic %s on %s contrast too low: %.2f", name, sem.name, surf.name, cr)
					}
				}
			}

			// Verify actual Problems panel error/warning/info labels on selected & unselected rows.
			docPath := filepath.Join(a.root, "main.go")
			a.diagnostics[docPath] = lsp.Diagnostics{Diagnostics: []lsp.Diagnostic{
				{Severity: 1, Message: "broken", Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 0}}},
				{Severity: 2, Message: "careful", Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 0}}},
				{Severity: 3, Message: "note", Range: lsp.Range{Start: lsp.Position{Line: 2, Character: 0}}},
			}}
			a.panel = "Problems"
			a.panelVisible = true
			for sel := 0; sel < 3; sel++ {
				a.problemSelected = sel
				a.draw()
				for row := 0; row < 3; row++ {
					_, st, _ := a.screen.Get(a.panelRect.X+1, a.panelRect.Y+row)
					if cr := contrastRatio(st.GetForeground(), st.GetBackground()); cr < 4.5 {
						t.Fatalf("%s Problems row %d (selected=%d) contrast too low: %.2f", name, row, sel, cr)
					}
				}
			}
		})
	}
}

func TestTerminalDefaultPreviewFromFixedThemeUsesColorReset(t *testing.T) {
	assertPreviewUsesColorReset := func(t *testing.T, a *App, expectScrollbar bool) {
		t.Helper()
		pr := a.modal.themePreview().Rect
		if pr.W <= 0 || pr.H <= 0 {
			t.Fatal("expected active split theme preview")
		}
		if expectScrollbar && a.modal.themePreview().MaxScroll <= 0 {
			t.Fatalf("expected scrollable theme preview, MaxScroll=%d", a.modal.themePreview().MaxScroll)
		}
		sawPlainText := false
		sawWhitespace := false
		sawThumb := false
		sawTrack := false
		barX := pr.X + pr.W - 1
		for y := pr.Y; y < pr.Y+pr.H; y++ {
			for x := pr.X; x < pr.X+pr.W; x++ {
				ch, st, _ := a.screen.Get(x, y)
				if st == tcell.StyleDefault {
					t.Fatalf("preview cell (%d,%d) %q used bare StyleDefault which inherits active SetStyle background", x, y, ch)
				}
				if st.GetBackground() != tcell.ColorReset {
					t.Fatalf("preview cell (%d,%d) %q background = %v, want ColorReset", x, y, ch, st.GetBackground())
				}
				if st.GetForeground().IsRGB() {
					t.Fatalf("preview cell (%d,%d) %q leaked RGB foreground %v", x, y, ch, st.GetForeground())
				}
				if ch == " " && st.GetForeground() == tcell.ColorReset {
					sawWhitespace = true
				}
				if ch != " " && st.GetForeground() == tcell.ColorReset {
					sawPlainText = true
				}
				if x == barX && y > pr.Y {
					if ch == "▐" {
						sawThumb = true
					} else if ch == "│" {
						sawTrack = true
					}
				}
			}
		}
		if !sawWhitespace || !sawPlainText {
			t.Fatalf("expected both whitespace (%v) and plain text (%v) cells with ColorReset", sawWhitespace, sawPlainText)
		}
		if expectScrollbar && (!sawThumb || !sawTrack) {
			t.Fatalf("expected scrollbar thumb (%v) and track (%v) on column %d", sawThumb, sawTrack, barX)
		}
	}

	t.Run("wide-no-scrollbar", func(t *testing.T) {
		a, screen := testApp(t)
		screen.SetSize(vt.Coord{X: 110, Y: 32})
		a.screen.Sync()
		if a.cfg.Theme.Name != "sunbook" {
			t.Fatalf("expected sunbook default theme, got %q", a.cfg.Theme.Name)
		}
		a.chooseTheme()
		a.paste("Terminal Default")
		a.draw()
		assertPreviewUsesColorReset(t, a, false)
	})

	t.Run("short-with-scrollbar-and-drag", func(t *testing.T) {
		a, screen := testApp(t)
		screen.SetSize(vt.Coord{X: 100, Y: 16})
		a.screen.Sync()
		a.chooseTheme()
		a.paste("Terminal Default")
		a.draw()
		assertPreviewUsesColorReset(t, a, true)

		// Also verify scrollbar active drag style preserves ColorReset background and non-RGB foreground.
		pr := a.modal.themePreview().Rect
		barX := pr.X + pr.W - 1
		a.mouse(tcell.NewEventMouse(barX, pr.Y+1, tcell.Button1, 0))
		a.draw()
		assertPreviewUsesColorReset(t, a, true)
		a.mouse(tcell.NewEventMouse(barX, pr.Y+1, 0, 0))

		// Verify RGB theme preview scrollbar uses the previewed theme's background, not active SunBook.
		a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
		a.paste("Catppuccin Latte")
		a.draw()
		pr = a.modal.themePreview().Rect
		_, barStyle, _ := a.screen.Get(pr.X+pr.W-1, pr.Y+1)
		if barStyle.GetBackground() != tcell.GetColor("#eff1f5") {
			t.Fatalf("RGB theme preview scrollbar bg = %v, want Catppuccin Latte #eff1f5", barStyle.GetBackground())
		}
	})
}

type fakeColorTty struct {
	tcell.Tty
	colors   terminal.DefaultColors
	requests int
}

func (f *fakeColorTty) DefaultColors() terminal.DefaultColors { return f.colors }
func (f *fakeColorTty) RequestColors()                        { f.requests++ }

func TestAutoThemePreviewQueriesAndRefreshesHostColorsWithoutMutatingActiveTheme(t *testing.T) {
	t.Setenv("COLORFGBG", "")
	mt := vt.NewMockTerm(vt.MockOptSize{X: 110, Y: 32})
	tty := &fakeColorTty{
		Tty: mt,
		colors: terminal.DefaultColors{
			Foreground: tcell.NewRGBColor(0x20, 0x20, 0x20),
			Background: tcell.NewRGBColor(0xf8, 0xf8, 0xf8),
		},
	}
	screen, err := tcell.NewTerminfoScreenFromTty(tty)
	if err != nil {
		t.Fatal(err)
	}
	if err = screen.Init(); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	initialConfig := `{"tabSize":2,"theme":{"name":"sunbook"}}`
	if err := os.WriteFile(cfgPath, []byte(initialConfig), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(screen, cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(); screen.Fini() })
	a.draw()

	// Host switches from light to dark while SunBook remains active.
	tty.colors = terminal.DefaultColors{
		Foreground: tcell.NewRGBColor(0xee, 0xee, 0xee),
		Background: tcell.NewRGBColor(0x12, 0x12, 0x12),
	}
	requestsBefore := tty.requests

	a.chooseTheme()
	if tty.requests != requestsBefore {
		t.Fatal("opening picker on SunBook should not query terminal colors before highlighting Auto/Terminal Default")
	}
	a.paste("Auto")
	if tty.requests <= requestsBefore {
		t.Fatal("highlighting Auto in theme picker did not request fresh terminal colors")
	}
	a.draw()
	pr := a.modal.themePreview().Rect
	_, darkPreview, _ := a.screen.Get(pr.X+1, pr.Y+2)
	if darkPreview.GetBackground() != tcell.NewRGBColor(0x12, 0x12, 0x12) {
		t.Fatalf("Auto preview used stale light terminal color, got bg %v", darkPreview.GetBackground())
	}

	// While Auto preview stays open, host switches back to light and focus/poll refreshes preview only.
	tty.colors = terminal.DefaultColors{
		Foreground: tcell.NewRGBColor(0x20, 0x20, 0x20),
		Background: tcell.NewRGBColor(0xf8, 0xf8, 0xf8),
	}
	reqBeforeFocus := tty.requests
	a.requestTerminalColors()
	a.refreshTerminalTheme()
	if tty.requests <= reqBeforeFocus {
		t.Fatal("requestTerminalColors did not query while Auto preview is open")
	}
	a.draw()
	_, lightPreview, _ := a.screen.Get(pr.X+1, pr.Y+2)
	if lightPreview.GetBackground() != tcell.NewRGBColor(0xf8, 0xf8, 0xf8) {
		t.Fatalf("Auto preview did not refresh to updated light host color, got bg %v", lightPreview.GetBackground())
	}
	if a.cfg.Theme.Name != "sunbook" || a.base.GetBackground() != tcell.GetColor("#161e2b") {
		t.Fatal("Auto preview refresh mutated active SunBook theme")
	}

	// Esc cancels without mutating active theme or persisted config.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.modal != nil || a.cfg.Theme.Name != "sunbook" || a.base.GetBackground() != tcell.GetColor("#161e2b") {
		t.Fatal("Esc after Auto preview altered active theme")
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil || string(raw) != initialConfig {
		t.Fatalf("Auto preview modified config file on disk: %q err=%v", string(raw), err)
	}
}

func nextThemeUpdate(t *testing.T, a *App) func() {
	t.Helper()
	select {
	case update := <-a.updates:
		return update
	case <-time.After(4 * time.Second):
		t.Fatal("highlight did not finish")
		return nil
	}
}

func TestThemeSwitchRejectsOldEditorAndComparisonHighlights(t *testing.T) {
	a, _ := testApp(t)
	doc := a.view().Doc
	doc.Path = filepath.Join(a.root, "main.go")
	a.typeInput("package main\n")
	a.runHighlight(doc)
	oldEditor := nextThemeUpdate(t, a)
	light, _ := config.FindTheme("github-light")
	a.applyTheme(light.Theme)
	oldEditor()
	if len(a.highlight) != 0 {
		t.Fatal("old editor worker overwrote the new theme")
	}
	a.runHighlight(doc)
	nextThemeUpdate(t, a)()
	if a.highlight[doc].Spans[0].Style.GetBackground() != a.base.GetBackground() {
		t.Fatal("new editor highlight has old theme")
	}
	c := newGitComparison(gitservice.Comparison{Path: "main.go", Old: "package old\n", New: "package new\n"})
	a.comparison = c
	a.rehighlightComparison(c)
	oldComparison := nextThemeUpdate(t, a)
	dark, _ := config.FindTheme("dracula")
	a.applyTheme(dark.Theme)
	oldComparison()
	if len(c.Highlights[0]) != 0 {
		t.Fatal("old comparison worker overwrote new theme")
	}
	waitUpdates(t, a, func() bool { return len(c.Highlights[0]) > 0 && len(c.Highlights[1]) > 0 })
	for _, spans := range c.Highlights {
		if spans[0].Style.GetBackground() != a.base.GetBackground() {
			t.Fatal("comparison kept old syntax colors")
		}
	}
}

func TestThemeSaveFailureKeepsSessionTheme(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(a.cfg.FilePath, []byte("invalid"), 0600)
	a.chooseTheme()
	a.paste("Nord")
	a.modalAccept()
	if a.cfg.Theme.Name != "nord" || !strings.Contains(a.message, "could not save") {
		t.Fatal("failed persistence lost applied theme or did not explain failure")
	}
}
