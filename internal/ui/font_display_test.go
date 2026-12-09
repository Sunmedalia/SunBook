package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	gitservice "sunbook/internal/git"
)

func screenContains(a *App, needle string) bool {
	_, h := a.screen.Size()
	for y := 0; y < h; y++ {
		if strings.Contains(screenRowText(a, y), needle) {
			return true
		}
	}
	return false
}

func spanStyleForToken(t *testing.T, source string, spans []tokenSpan, needle string) tcell.Style {
	t.Helper()
	idx := strings.Index(source, needle)
	if idx < 0 {
		t.Fatalf("needle %q not found in source", needle)
	}
	for _, sp := range spans {
		if sp.Start <= idx && idx < sp.End {
			return sp.Style
		}
	}
	t.Fatalf("no highlight span covers %q (offset %d)", needle, idx)
	return tcell.StyleDefault
}

func TestFontDisplayPickerShortcutSettingsFilterApplyPersistAndCancel(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":2,"theme":{"name":"nord"},"fileIcons":"classic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.typeInput("unsaved 排版 draft ✨")
	doc, head := a.view().Doc, a.view().Head()

	// Verify Settings preserves 0..5 and exposes Font Display at index 6.
	clickCommand(t, a, "app.settings")
	if !a.settingsTabActive() || len(a.settingsTab.AllEntries) < 7 {
		t.Fatalf("unexpected Settings tab: %+v", a.settingsTab)
	}
	if a.settingsTab.AllEntries[6].Label != "Font Display…" || a.settingsTab.AllEntries[6].Detail != "Standard" {
		t.Fatalf("Settings[6] = %+v, want Font Display… / Standard", a.settingsTab.AllEntries[6])
	}
	a.settingsTab.Selected = 6
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.modal == nil || a.modal.Title != "Font Display" || len(a.modal.Visible) != len(config.FontDisplayPresets()) {
		t.Fatalf("Settings did not open Font Display picker: %+v", a.modal)
	}

	// Navigating and cancelling with Esc must not apply changes.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.modal != nil || a.cfg.FontDisplay != "default" {
		t.Fatalf("Esc did not cancel cleanly: modal=%v fontDisplay=%q", a.modal, a.cfg.FontDisplay)
	}
	// Close Settings tab before testing editor Ctrl+K Ctrl+F chord.
	a.closeSettingsTab()

	// Open via Ctrl+K Ctrl+F chord shortcut.
	a.key(tcell.NewEventKey(tcell.KeyCtrlK, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyCtrlF, "", 0))
	if a.modal == nil || a.modal.Title != "Font Display" {
		t.Fatalf("Ctrl+K Ctrl+F did not open Font Display picker: %+v", a.modal)
	}

	// Filter by multi-word description keywords via item.Search without spurious label match highlights.
	a.paste("zero italics")
	if len(a.modal.Visible) != 1 || a.modal.Visible[0].FontPreset != "crisp" || len(a.modal.Visible[0].Matches) != 0 {
		t.Fatalf("filter by description failed: %+v", a.modal.Visible)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("dotted underlined")
	if len(a.modal.Visible) != 1 || a.modal.Visible[0].FontPreset != "contrast" || len(a.modal.Visible[0].Matches) != 0 {
		t.Fatalf("multi-word item.Search filter failed: %+v", a.modal.Visible)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("no-such-preset-xyz")
	a.draw()
	if len(a.modal.Visible) != 0 || !screenContains(a, "No matching font display style") {
		t.Fatal("empty filter state did not render gracefully")
	}

	// Filter and apply Editorial Italic via click.
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	a.paste("Editorial")
	if len(a.modal.Visible) != 1 || a.modal.Visible[0].FontPreset != "editorial" {
		t.Fatalf("filter for Editorial failed: %+v", a.modal.Visible)
	}
	a.draw()
	click(a, a.modalRect.X+10, a.modal.ListY)
	if a.modal != nil || a.cfg.FontDisplay != "editorial" {
		t.Fatalf("click did not apply editorial font display: modal=%v got=%q", a.modal, a.cfg.FontDisplay)
	}
	saved, err := config.Load(a.cfg.FilePath)
	if err != nil || saved.FontDisplay != "editorial" || saved.TabSize != 2 || saved.Theme.Name != "nord" || saved.FileIcons != "classic" {
		t.Fatalf("fontDisplay did not persist cleanly: %+v err=%v", saved, err)
	}
	if a.view().Doc != doc || a.view().Head() != head || doc.Buffer.String() != "unsaved 排版 draft ✨" || !doc.Dirty() {
		t.Fatal("applying Font Display altered editor document or cursor")
	}

	// Reopening Settings reflects the new current label.
	clickCommand(t, a, "app.settings")
	if a.settingsTab.AllEntries[6].Detail != "Editorial Italic" {
		t.Fatalf("Settings detail = %q, want Editorial Italic", a.settingsTab.AllEntries[6].Detail)
	}
	a.closeSettingsTab()

	// Save failure still applies for session and preserves malformed config file.
	badPath := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(badPath, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg.FilePath = badPath
	a.chooseFontDisplay()
	a.paste("Quiet Minimal")
	a.modalAccept()
	if a.cfg.FontDisplay != "minimal" || !strings.Contains(a.message, "could not save") {
		t.Fatalf("save failure did not keep session value or notify: font=%q msg=%q", a.cfg.FontDisplay, a.message)
	}
	raw, _ := os.ReadFile(badPath)
	if string(raw) != "invalid" {
		t.Fatal("save failure overwrote malformed config")
	}
}

func TestFontDisplaySyntaxAttributesPerPreset(t *testing.T) {
	source := "// comment line\ntype FontStyle struct { Name string }\nfunc Render(s FontStyle) bool {\n\treturn len(s.Name) > 0\n}\n"
	base := tcell.StyleDefault

	// Editorial Italic: italic+dim comments, italic keywords, bold funcs, bold+italic types.
	editorial := syntaxSpansWithFont("demo.go", source, base, "github-dark", config.ResolveFontDisplay("editorial").Style)
	if st := spanStyleForToken(t, source, editorial, "// comment"); !st.HasItalic() || !st.HasDim() {
		t.Fatalf("editorial comment should be italic+dim, got %+v", st)
	}
	if st := spanStyleForToken(t, source, editorial, "func"); !st.HasItalic() || st.HasBold() {
		t.Fatalf("editorial keyword should be italic & non-bold, got %+v", st)
	}
	if st := spanStyleForToken(t, source, editorial, "Render"); !st.HasBold() {
		t.Fatalf("editorial function should be bold, got %+v", st)
	}
	if st := spanStyleForToken(t, source, editorial, "string"); !st.HasBold() || !st.HasItalic() {
		t.Fatalf("editorial type should be bold+italic, got %+v", st)
	}

	// Crisp Upright: zero italic spans anywhere; bold keywords & types; dim comments.
	crisp := syntaxSpansWithFont("demo.go", source, base, "github-dark", config.ResolveFontDisplay("crisp").Style)
	for _, sp := range crisp {
		if sp.Style.HasItalic() {
			t.Fatalf("crisp preset must not emit italic spans: %q -> %+v", source[sp.Start:sp.End], sp.Style)
		}
	}
	if st := spanStyleForToken(t, source, crisp, "func"); !st.HasBold() {
		t.Fatalf("crisp keyword should be bold, got %+v", st)
	}
	if st := spanStyleForToken(t, source, crisp, "// comment"); !st.HasDim() {
		t.Fatalf("crisp comment should be dim, got %+v", st)
	}

	// Quiet Minimal: zero bold AND zero italic spans anywhere; dim comments.
	minimal := syntaxSpansWithFont("demo.go", source, base, "github-dark", config.ResolveFontDisplay("minimal").Style)
	for _, sp := range minimal {
		if sp.Style.HasBold() || sp.Style.HasItalic() {
			t.Fatalf("minimal preset must not emit bold/italic spans: %q -> %+v", source[sp.Start:sp.End], sp.Style)
		}
	}
	if st := spanStyleForToken(t, source, minimal, "// comment"); !st.HasDim() {
		t.Fatalf("minimal comment should be dim, got %+v", st)
	}

	// High Contrast: bold keywords/funcs, bold+dotted-underline types, italic non-dim comments.
	contrast := syntaxSpansWithFont("demo.go", source, base, "github-dark", config.ResolveFontDisplay("contrast").Style)
	if st := spanStyleForToken(t, source, contrast, "return"); !st.HasBold() {
		t.Fatalf("contrast keyword should be bold, got %+v", st)
	}
	if st := spanStyleForToken(t, source, contrast, "string"); !st.HasBold() || st.GetUnderlineStyle() != tcell.UnderlineStyleDotted {
		t.Fatalf("contrast type should be bold + dotted underline, got %+v", st)
	}
	if st := spanStyleForToken(t, source, contrast, "// comment"); !st.HasItalic() || st.HasDim() {
		t.Fatalf("contrast comment should be clear italic (non-dim), got %+v", st)
	}

	// Soft Reading: clear italic comments, dimmed punctuation/operators, bold functions/types.
	reading := syntaxSpansWithFont("demo.go", source, base, "github-dark", config.ResolveFontDisplay("reading").Style)
	if st := spanStyleForToken(t, source, reading, "// comment"); !st.HasItalic() || st.HasDim() {
		t.Fatalf("reading comment should be non-dim italic, got %+v", st)
	}
	if st := spanStyleForToken(t, source, reading, "Render"); !st.HasBold() {
		t.Fatalf("reading function should be bold, got %+v", st)
	}
	if st := spanStyleForToken(t, source, reading, "{"); !st.HasDim() {
		t.Fatalf("reading punctuation should be dim, got %+v", st)
	}

	// Python Tree-sitter: Editorial Italic bolds method calls and italicizes word operators.
	pySource := "def check(obj, xs):\n    return obj.foo() and x in xs\n"
	pyEditorial := syntaxSpansWithFont("demo.py", pySource, base, "github-dark", config.ResolveFontDisplay("editorial").Style)
	if st := spanStyleForToken(t, pySource, pyEditorial, "foo"); !st.HasBold() {
		t.Fatalf("editorial Python method call should be bold, got %+v", st)
	}
	if st := spanStyleForToken(t, pySource, pyEditorial, "and"); !st.HasItalic() {
		t.Fatalf("editorial Python word operator 'and' should be italic, got %+v", st)
	}
	if st := spanStyleForToken(t, pySource, pyEditorial, "in xs"); !st.HasItalic() {
		t.Fatalf("editorial Python word operator 'in' should be italic, got %+v", st)
	}
}

func TestFontDisplayChromeTabsBreadcrumbsMarkdownAndInlineStyles(t *testing.T) {
	base := tcell.StyleDefault
	accent := tcell.GetColor("#e2b66f")
	muted := tcell.GetColor("#7f8c9a")
	inset := tcell.GetColor("#101520")

	// Tabs & preview tabs
	if st := styleActiveTab(base, accent, config.ResolveFontDisplay("contrast").Style); !st.HasBold() || st.GetUnderlineStyle() != tcell.UnderlineStyleSolid {
		t.Fatalf("contrast active tab should be bold + solid underline: %+v", st)
	}
	if st := styleActiveTab(base, accent, config.ResolveFontDisplay("minimal").Style); st.HasBold() {
		t.Fatalf("minimal active tab should not be bold: %+v", st)
	}
	if st := stylePreviewTab(base, muted, config.ResolveFontDisplay("crisp").Style); st.HasItalic() || st.GetUnderlineStyle() != tcell.UnderlineStyleDotted {
		t.Fatalf("crisp preview tab should use dotted underline without italic: %+v", st)
	}
	if st := stylePreviewTab(base, muted, config.ResolveFontDisplay("minimal").Style); st.HasItalic() || !st.HasDim() {
		t.Fatalf("minimal preview tab should be dim without italic: %+v", st)
	}

	// Line numbers & breadcrumbs
	if st := styleLineNumber(base, false, config.ResolveFontDisplay("reading").Style); !st.HasDim() {
		t.Fatalf("reading line numbers should be dim: %+v", st)
	}
	if st := styleLineNumber(base, true, config.ResolveFontDisplay("editorial").Style); !st.HasBold() {
		t.Fatalf("editorial current line number should be bold: %+v", st)
	}
	if st := styleBreadcrumbSegment(base, "symbol", true, false, accent, config.ResolveFontDisplay("contrast").Style); !st.HasBold() || st.GetUnderlineStyle() != tcell.UnderlineStyleSolid {
		t.Fatalf("contrast breadcrumb symbol should be bold + solid underline: %+v", st)
	}
	if st := styleBreadcrumbSegment(base, "symbol", true, false, accent, config.ResolveFontDisplay("editorial").Style); !st.HasBold() || !st.HasItalic() {
		t.Fatalf("editorial breadcrumb symbol should be bold + italic: %+v", st)
	}

	// Inline diagnostic & blame
	if st := styleInlineDiagnostic(base, config.ResolveFontDisplay("crisp").Style); st.HasItalic() {
		t.Fatalf("crisp inline diagnostic must not be italic: %+v", st)
	}
	if st := styleInlineDiagnostic(base, config.ResolveFontDisplay("contrast").Style); !st.HasBold() || !st.HasItalic() {
		t.Fatalf("contrast inline diagnostic should be bold + italic: %+v", st)
	}
	if st := styleInlineBlame(base, config.ResolveFontDisplay("minimal").Style); st.HasItalic() || !st.HasDim() {
		t.Fatalf("minimal inline blame should be upright dim: %+v", st)
	}

	// Markdown runs
	if st := styleMarkdownRun(base, mdHeading|mdBold, muted, accent, inset, config.ResolveFontDisplay("contrast").Style); !st.HasBold() || st.GetUnderlineStyle() != tcell.UnderlineStyleDouble {
		t.Fatalf("contrast Markdown heading should be bold + double underline: %+v", st)
	}
	if st := styleMarkdownRun(base, mdHeading|mdBold, muted, accent, inset, config.ResolveFontDisplay("minimal").Style); st.HasBold() {
		t.Fatalf("minimal Markdown heading should not be bold: %+v", st)
	}
	if st := styleMarkdownRun(base, mdItalic, muted, accent, inset, config.ResolveFontDisplay("crisp").Style); st.HasItalic() || st.GetUnderlineStyle() != tcell.UnderlineStyleDotted {
		t.Fatalf("crisp Markdown emphasis should use dotted underline without italic: %+v", st)
	}
	if st := styleMarkdownRun(base, mdMuted, muted, accent, inset, config.ResolveFontDisplay("reading").Style); !st.HasItalic() || !st.HasDim() {
		t.Fatalf("reading Markdown muted/quote should be italic + dim: %+v", st)
	}
}

func TestFontDisplayLivePreviewWideNarrowScrollAndTerminalDefault(t *testing.T) {
	a, s := testApp(t)
	s.SetSize(vt.Coord{X: 120, Y: 32})
	a.screen.Sync()
	a.chooseFontDisplay()
	a.draw()

	if a.modal == nil || a.modal.fontPreview() == nil || a.modal.fontPreview().Rect.W <= 0 {
		t.Fatal("wide screen did not activate Font Display split preview")
	}
	for _, want := range []string{"UI CHROME & ATTRIBUTES", "CODE SYNTAX", "MARKDOWN & CJK PROSE", "ICONS", "Standard"} {
		if !screenContains(a, want) {
			t.Fatalf("live preview missing section/text %q", want)
		}
	}

	// Moving selection updates the live preview pane to the highlighted preset.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.draw()
	if !screenContains(a, "Editorial Italic · Cursive prose") {
		t.Fatal("moving selection did not update live showcase header to Editorial Italic")
	}

	// Short wide screen overflows and supports Ctrl+Down / Ctrl+Up, wheel, and scrollbar drag without cache thrash.
	s.SetSize(vt.Coord{X: 100, Y: 16})
	a.screen.Sync()
	a.draw()
	if a.modal.fontPreview().MaxScroll <= 0 {
		t.Fatalf("expected scrollable showcase on 100x16 screen, MaxScroll=%d", a.modal.fontPreview().MaxScroll)
	}
	parsesAfterFirstDraw := a.modal.fontPreview().mdParseCount
	// Verify scrollbar track uses a.base background (matching right pane), not a.chrome.
	barX := a.modal.fontPreview().Rect.X + a.modal.fontPreview().Rect.W - 1
	barY := a.modal.fontPreview().Rect.Y + 1
	_, barStyle, _ := a.screen.Get(barX, barY)
	if barStyle.GetBackground() != a.base.GetBackground() {
		t.Fatalf("preview scrollbar bg = %v, want a.base bg %v", barStyle.GetBackground(), a.base.GetBackground())
	}

	a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModCtrl))
	if a.modal.fontPreview().ScrollTop != 1 {
		t.Fatalf("Ctrl+Down did not scroll preview: ScrollTop=%d", a.modal.fontPreview().ScrollTop)
	}
	a.draw()
	px := a.modal.fontPreview().Rect.X + 2
	py := a.modal.fontPreview().Rect.Y + 2
	a.mouse(tcell.NewEventMouse(px, py, tcell.WheelDown, 0))
	if a.modal.fontPreview().ScrollTop <= 1 {
		t.Fatalf("wheel down did not scroll preview: ScrollTop=%d", a.modal.fontPreview().ScrollTop)
	}
	a.draw()
	// Verify scrollbar click/drag works for modalBase scrollbar kind.
	barBottomY := a.modal.fontPreview().Rect.Y + a.modal.fontPreview().Rect.H - 1
	a.mouse(tcell.NewEventMouse(barX, barBottomY, tcell.Button1, 0))
	a.mouse(tcell.NewEventMouse(barX, barBottomY, 0, 0))
	if a.modal.fontPreview().ScrollTop != a.modal.fontPreview().MaxScroll {
		t.Fatalf("clicking bottom of preview scrollbar did not jump to bottom: ScrollTop=%d MaxScroll=%d", a.modal.fontPreview().ScrollTop, a.modal.fontPreview().MaxScroll)
	}
	a.draw()

	// Redraws, scrolling, and preset switching at the same width must never re-parse Markdown.
	if a.modal.fontPreview().mdParseCount != parsesAfterFirstDraw {
		t.Fatalf("Markdown cache thrashed on redraw/scroll: got %d parses, want %d", a.modal.fontPreview().mdParseCount, parsesAfterFirstDraw)
	}

	// Boundary navigation (Up at first item, Down at last item) must NOT reset ScrollTop.
	a.modal.Selected = 0
	a.modal.fontPreview().ScrollTop = 2
	a.key(tcell.NewEventKey(tcell.KeyUp, "", 0))
	a.mouse(tcell.NewEventMouse(a.modalRect.X+4, a.modal.ListY, tcell.WheelUp, 0))
	if a.modal.fontPreview().ScrollTop != 2 {
		t.Fatalf("Up/wheel at first item reset ScrollTop: got %d, want 2", a.modal.fontPreview().ScrollTop)
	}
	lastIdx := len(a.modal.Visible) - 1
	a.modal.Selected = lastIdx
	a.modal.fontPreview().ScrollTop = 3
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.mouse(tcell.NewEventMouse(a.modalRect.X+4, a.modal.ListY, tcell.WheelDown, 0))
	if a.modal.fontPreview().ScrollTop != 3 {
		t.Fatalf("Down/wheel at last item reset ScrollTop: got %d, want 3", a.modal.fontPreview().ScrollTop)
	}

	// Changing selection resets showcase scroll to top and still reuses Markdown cache.
	a.key(tcell.NewEventKey(tcell.KeyUp, "", 0))
	if a.modal.fontPreview().ScrollTop != 0 {
		t.Fatalf("changing selection did not reset ScrollTop: %d", a.modal.fontPreview().ScrollTop)
	}
	a.draw()
	if a.modal.fontPreview().mdParseCount != parsesAfterFirstDraw {
		t.Fatalf("Markdown cache thrashed on preset switch: got %d parses, want %d", a.modal.fontPreview().mdParseCount, parsesAfterFirstDraw)
	}

	// Narrow and tiny terminals fall back cleanly without panic.
	for _, dims := range []vt.Coord{{X: 60, Y: 20}, {X: 24, Y: 7}} {
		s.SetSize(dims)
		a.screen.Sync()
		a.draw()
		if a.modal.fontPreview().Rect.W != 0 {
			t.Fatalf("narrow screen %dx%d should disable split preview", dims.X, dims.Y)
		}
	}

	// Terminal Default theme must never leak painted backgrounds or RGB foregrounds across all presets.
	s.SetSize(vt.Coord{X: 120, Y: 30})
	a.screen.Sync()
	termPreset, _ := config.FindTheme("terminal-default")
	a.applyTheme(termPreset.Theme)
	for i, preset := range config.FontDisplayPresets() {
		a.applyFontDisplay(preset.Name)
		a.chooseFontDisplay()
		a.modal.Selected = i
		a.draw()
		assertTerminalBackgrounds(t, a)
		a.modal = nil
		a.draw()
		assertTerminalBackgrounds(t, a)
	}
}

func TestFontDisplaySwitchInvalidatesStaleHighlightsAndComparisons(t *testing.T) {
	a, _ := testApp(t)
	doc := a.view().Doc
	doc.Path = filepath.Join(a.root, "main.go")
	a.typeInput("// comment\nfunc main() {}\n")
	a.runHighlight(doc)
	staleWorker := nextThemeUpdate(t, a)

	a.applyFontDisplay("editorial")
	staleWorker()
	if len(a.highlight) != 0 {
		t.Fatal("stale highlight worker from previous font display overwrote new state")
	}

	a.highlightDue[doc] = time.Time{}
	a.flushHighlights()
	waitUpdates(t, a, func() bool { return a.highlight[doc].Version == doc.Buffer.Version })
	if st := spanStyleForToken(t, doc.Buffer.String(), a.highlight[doc].Spans, "// comment"); !st.HasItalic() || !st.HasDim() {
		t.Fatalf("re-highlighted document did not adopt editorial font display: %+v", st)
	}

	c := newGitComparison(gitservice.Comparison{Path: "main.go", Old: "// old\nfunc a() {}\n", New: "// new\nfunc b() {}\n"})
	a.comparison = c
	a.applyFontDisplay("minimal")
	waitUpdates(t, a, func() bool { return len(c.Highlights[0]) > 0 && len(c.Highlights[1]) > 0 })
	for pane, spans := range c.Highlights {
		for _, sp := range spans {
			if sp.Style.HasBold() || sp.Style.HasItalic() {
				t.Fatalf("comparison pane %d did not adopt minimal font display: %+v", pane, sp.Style)
			}
		}
	}
}

func TestPickerPreviewHeaderAndLineNumbersRespectFontDisplay(t *testing.T) {
	a, s := testApp(t)
	s.SetSize(vt.Coord{X: 120, Y: 28})
	a.screen.Sync()
	a.applyFontDisplay("minimal")

	path := filepath.Join(a.root, "sample.go")
	src := "package main\nfunc main() {}\n"
	if err := os.WriteFile(path, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	lines, starts := splitPreviewLines(src)
	p := newPickerPreview()
	p.TargetPath = path
	p.TargetLine = 2
	p.Data = &pickerPreviewData{
		Path:        path,
		ThemeSeq:    a.themeSeq,
		ThemeSyntax: a.themeSyntax,
		Lines:       lines,
		LineStarts:  starts,
		Spans:       syntaxSpansWithFont(path, src, a.base, a.themeSyntax, a.fontDisplay()),
	}
	m := &modal{Title: "Quick Open", Content: p}
	r := rect{X: 40, Y: 3, W: 70, H: 12}
	a.drawPickerPreview(m, r)

	// Header must not be bold in Quiet Minimal.
	_, hdrStyle, _ := a.screen.Get(r.X+1, r.Y)
	if hdrStyle.HasBold() {
		t.Fatalf("picker preview header should not be bold in Quiet Minimal: %+v", hdrStyle)
	}
	// Line 1 (non-target) number must be dim.
	_, num1Style, _ := a.screen.Get(r.X+1, r.Y+1)
	if !num1Style.HasDim() || num1Style.HasBold() {
		t.Fatalf("picker preview non-target line number should be dim non-bold in Quiet Minimal: %+v", num1Style)
	}
	// Line 2 (target) number must not be bold in Quiet Minimal.
	_, num2Style, _ := a.screen.Get(r.X+1, r.Y+2)
	if num2Style.HasBold() {
		t.Fatalf("picker preview target line number should not be bold in Quiet Minimal: %+v", num2Style)
	}
}
