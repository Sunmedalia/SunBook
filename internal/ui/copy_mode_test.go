package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

func dragMouse(a *App, x1, y1, x2, y2 int) {
	a.mouse(tcell.NewEventMouse(x1, y1, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(x2, y2, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(x2, y2, tcell.ButtonNone, tcell.ModNone))
}

func rightClickMouse(a *App, x, y int) {
	a.mouse(tcell.NewEventMouse(x, y, tcell.ButtonSecondary, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
}

func waitClipboard(t *testing.T, a *App, want string) {
	t.Helper()
	waitUpdates(t, a, func() bool {
		return len(a.clipboardJobs) == 0 && strings.Contains(a.message, "Copied")
	})
	if a.clipboard.Text != want {
		t.Fatalf("clipboard = %q, want %q", a.clipboard.Text, want)
	}
}

func TestCopyModeToggleKeepsMouseEnabledPerWindowAndTUIClickable(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture": true}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg.FilePath = cfgPath
	rec := &mouseRecordingScreen{Screen: a.screen}
	a.screen = rec

	// Create a file in Explorer so we can click TUI elements while Copy Mode is active.
	otherPath := filepath.Join(a.root, "second.txt")
	if err := os.WriteFile(otherPath, []byte("second file content\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.scanTree()
	if !a.sidebar {
		a.toggleSidebar()
	}
	a.draw()

	// Alt+M enters per-window Copy Mode without disabling terminal mouse capture or writing config.json.
	a.key(altM())
	if !a.copyMode {
		t.Fatal("Alt+M did not enable Content Copy Mode")
	}
	if !a.cfg.MouseCapture || rec.disabled != 0 {
		t.Fatalf("Alt+M unexpectedly disabled terminal mouse capture: capture=%v disabled=%d", a.cfg.MouseCapture, rec.disabled)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil || !cfg.MouseCapture {
		t.Fatalf("Alt+M altered persisted mouseCapture: capture=%v err=%v", cfg.MouseCapture, err)
	}
	a.draw()
	if !strings.Contains(statusBarRowText(a), "COPY MODE") {
		t.Fatalf("status bar missing COPY MODE badge: %q", statusBarRowText(a))
	}

	// Other TUI elements remain clickable: activity bar Explorer toggle, divider drag, and status bar COPY MODE badge.
	prevSidebar := a.sidebar
	clickCommand(t, a, "activity.explorer")
	if a.sidebar == prevSidebar {
		t.Fatal("activity bar Explorer button was not clickable in Copy Mode")
	}
	clickCommand(t, a, "activity.explorer")
	a.draw()

	// Drag sidebar divider to verify split/layout dividers remain interactive.
	dividerX := a.sideRect.X + a.sideRect.W
	origSideW := a.sidebarWidth
	dragMouse(a, dividerX, a.sideRect.Y+2, dividerX+4, a.sideRect.Y+2)
	if a.sidebarWidth == origSideW {
		t.Fatalf("sidebar divider was not draggable in Copy Mode (width stayed %d)", origSideW)
	}
	a.draw()

	// Clicking the COPY MODE badge on the status bar exits Copy Mode.
	clickCommand(t, a, "view.copyMode")
	if a.copyMode {
		t.Fatal("clicking COPY MODE status bar badge did not exit Copy Mode")
	}

	// When global Mouse Capture is off, Alt+M does not enable Copy Mode or overwrite config.json.
	a.toggleMouseCapture()
	if a.cfg.MouseCapture {
		t.Fatal("expected MouseCapture to be off")
	}
	a.key(altM())
	if a.copyMode || a.cfg.MouseCapture {
		t.Fatalf("Alt+M with MouseCapture off changed state unexpectedly: copyMode=%v capture=%v", a.copyMode, a.cfg.MouseCapture)
	}
	if !strings.Contains(a.message, "alt+shift+m") {
		t.Fatalf("expected hint for re-enabling mouse capture, got %q", a.message)
	}
}

func TestCopyModeEditorSelectionClampsToContentBoxAndExcludesGutter(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	leftPath := filepath.Join(a.root, "left.go")
	rightPath := filepath.Join(a.root, "right.go")
	if err := os.WriteFile(leftPath, []byte("alpha beta gamma\nsecond line here\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rightPath, []byte("RIGHT_PANE_SHOULD_NOT_BE_COPIED\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.open(leftPath); err != nil {
		t.Fatal(err)
	}
	a.splitEditorAxis(splitHorizontal)
	if err := a.open(rightPath); err != nil {
		t.Fatal(err)
	}
	a.draw()

	eds := a.editorPanes()
	if len(eds) != 2 {
		t.Fatalf("expected 2 editor panes, got %d", len(eds))
	}
	leftPane, rightPane := eds[0], eds[1]
	a.setActivePane(leftPane)
	a.draw()

	a.key(altM())
	if !a.copyMode {
		t.Fatal("Copy Mode did not activate")
	}

	// 1. Clicking inside the line-number gutter must NOT start selection or copy.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	gutterX := leftPane.BodyRect.X
	dragMouse(a, gutterX, leftPane.BodyRect.Y, gutterX+2, leftPane.BodyRect.Y)
	if a.clipboard.Text != "" || editorHasNonEmptySelection(leftPane.activeView()) {
		t.Fatalf("gutter drag created selection or copied: clip=%q hasSel=%v", a.clipboard.Text, editorHasNonEmptySelection(leftPane.activeView()))
	}

	// 1b. A plain single-click without dragging inside the code box must NOT auto-copy the whole line.
	cr := a.editorContentRect(leftPane)
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	click(a, cr.X+2, cr.Y)
	if a.clipboard.Text != "" || editorHasNonEmptySelection(leftPane.activeView()) {
		t.Fatalf("plain single-click auto-copied or created non-empty selection: clip=%q", a.clipboard.Text)
	}

	// 2. Dragging from inside left content box all the way across the split divider into the right pane
	//    strictly clamps to left pane's content box and auto-copies on release while preserving highlight.
	a.clickTime = time.Time{}
	dragMouse(a, cr.X, cr.Y, rightPane.BodyRect.X+15, cr.Y)
	waitClipboard(t, a, "alpha beta gamma")
	if leftPane.activeView().SelectedText() != "alpha beta gamma" {
		t.Fatalf("selection highlight was not preserved after release: got %q", leftPane.activeView().SelectedText())
	}
	if strings.Contains(a.clipboard.Text, "RIGHT_PANE") {
		t.Fatalf("selection spilled into right pane: %q", a.clipboard.Text)
	}

	// Verify gutter and right pane cells do NOT receive selection background.
	a.draw()
	_, gutterSt, _ := a.screen.Get(leftPane.BodyRect.X, cr.Y)
	if gutterSt.GetBackground() == a.colors.selection {
		t.Fatal("editor gutter cell was highlighted as selected")
	}
	_, rightSt, _ := a.screen.Get(rightPane.BodyRect.X+a.gutter(rightPane.activeView()), rightPane.BodyRect.Y)
	if rightSt.GetBackground() == a.colors.selection {
		t.Fatal("right split pane was highlighted as selected")
	}

	// 3. Pressing Enter and Right-click re-copies without mutating the editor buffer.
	origContent := leftPane.activeView().Doc.Buffer.String()
	a.clipboard.SetInternal("")
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	waitClipboard(t, a, "alpha beta gamma")
	if leftPane.activeView().Doc.Buffer.String() != origContent {
		t.Fatal("Enter in Copy Mode mutated the editor buffer")
	}

	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, cr.X+2, cr.Y)
	waitClipboard(t, a, "alpha beta gamma")

	// 4. Double-click word auto-copies on release and keeps highlight.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	click(a, cr.X+7, cr.Y) // "beta"
	click(a, cr.X+7, cr.Y)
	waitClipboard(t, a, "beta")
	if leftPane.activeView().SelectedText() != "beta" {
		t.Fatalf("double-click highlight = %q, want %q", leftPane.activeView().SelectedText(), "beta")
	}

	// 5. Esc exits Copy Mode cleanly.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
	if a.copyMode {
		t.Fatal("Esc did not exit Copy Mode")
	}
}

func TestCopyModeTerminalOverridesAppMouseClampsAndKeepsHighlight(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	rec := attachRecordingBackend(t, a, a.terminalActive)
	a.feedTerminalTab(a.terminalActive, []byte(
		"\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h\x1b[2J\x1b[H"+
			"agent_token_123 中文测试\r\n"+
			"second_term_line\r\n",
	))
	a.draw()

	// Alt+M from terminal focus enters Copy Mode even while child reports mouse.
	a.focus = "terminal"
	a.key(altM())
	if !a.copyMode {
		t.Fatal("Alt+M from terminal focus did not enter Copy Mode")
	}

	// Drag inside terminal and pull mouse far outside into editor area above:
	// must clamp to terminal BodyRect, NOT forward mouse to child app, auto-copy on release, and keep highlight.
	r := a.panelRect
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	dragMouse(a, r.X, r.Y, r.X+14, max(0, r.Y-4))
	waitClipboard(t, a, "agent_token_123")
	if !a.terminalActive.selection.Active {
		t.Fatal("terminal selection highlight was cleared on release in Copy Mode")
	}
	if strings.Contains(rec.flushVT(t, a.terminalActive.session), "\x1b[<") {
		t.Fatalf("Copy Mode leaked mouse reports to child app: %q", rec.String())
	}

	// Right-click re-copies while keeping highlight; Ctrl+C & Enter re-copy without sending ^C / CR to shell.
	beforeWrite := rec.String()
	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, r.X+2, r.Y)
	waitClipboard(t, a, "agent_token_123")
	if !a.terminalActive.selection.Active {
		t.Fatal("right-click in Copy Mode cleared terminal selection highlight")
	}

	a.clipboard.SetInternal("")
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	waitClipboard(t, a, "agent_token_123")
	a.clipboard.SetInternal("")
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	waitClipboard(t, a, "agent_token_123")
	if rec.String() != beforeWrite {
		t.Fatalf("Ctrl+C or Enter in Copy Mode leaked bytes to child app: %q -> %q", beforeWrite, rec.String())
	}

	// Right-click with no selection must NOT paste into shell during Copy Mode.
	a.clearTerminalSelection(a.terminalActive)
	rightClickMouse(a, r.X+2, r.Y)
	if rec.String() != beforeWrite {
		t.Fatalf("right-click without selection pasted into terminal in Copy Mode: %q", rec.String())
	}

	// Terminal header buttons remain clickable (e.g. Find button).
	clickCommand(t, a, "terminal.find")
	if a.termFind == nil {
		t.Fatal("terminal header Find button was not clickable in Copy Mode")
	}
	// Esc closes Terminal Find first, keeping Copy Mode active; second Esc exits Copy Mode.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
	if a.termFind != nil || !a.copyMode {
		t.Fatalf("first Esc should close Find and keep Copy Mode: find=%v copyMode=%v", a.termFind != nil, a.copyMode)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
	if a.copyMode {
		t.Fatal("second Esc did not exit Copy Mode")
	}
}

func TestCopyModePreviewDiffAndProblemsBoundedSelection(t *testing.T) {
	t.Run("MarkdownPreviewReadingAndSource", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		doc := a.view().Doc
		doc.Buffer.Apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: "# Title\n\npreview_token 中文示例\n"}}, nil, nil)
		a.openPluginSplit(&pluginOutcome{
			doc:     doc,
			buffer:  doc.Buffer,
			version: doc.Buffer.Version,
			result: plugin.Result{
				Title:   "Preview",
				Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: "preview_token 中文示例\nsecond_md_line\n"},
			},
		})
		a.draw()
		waitUpdates(t, a, func() bool { return a.pluginPreview() != nil && len(a.pluginPreview().Rendered) > 0 })
		a.draw()

		p := a.pluginPreview()
		a.key(altM())
		cr := a.previewContentRect(p)

		// Drag past left divider into editor pane: must stay strictly clamped inside previewContentRect.
		// "preview_token " = cols 0..13, '中' = cols 14..15, '文' = cols 16..17.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		dragMouse(a, cr.X+17, cr.Y, cr.X-10, cr.Y)
		waitClipboard(t, a, "preview_token 中文")

		a.draw()
		// Divider cell at p.Rect.X-1 must NOT have selection background.
		_, divSt, _ := a.screen.Get(p.Rect.X-1, cr.Y)
		if divSt.GetBackground() == a.colors.selection {
			t.Fatal("preview divider was highlighted as selected")
		}

		// Toggling to Source mode invalidates old selection cleanly and supports bounded Source selection (excluding gutter).
		a.togglePluginSplitMode()
		if a.copySel.Active {
			t.Fatal("toggling preview Read/Source did not invalidate stale selection")
		}
		a.draw()
		srcCR := a.previewContentRect(p)
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		// Click in source gutter must not select.
		dragMouse(a, p.Rect.X, srcCR.Y, p.Rect.X+1, srcCR.Y)
		if a.clipboard.Text != "" {
			t.Fatalf("preview source gutter drag copied %q", a.clipboard.Text)
		}
		// Double-click word inside source content rect.
		a.clickTime = time.Time{}
		click(a, srcCR.X+2, srcCR.Y)
		click(a, srcCR.X+2, srcCR.Y)
		waitClipboard(t, a, "preview_token")

		// Esc exits Copy Mode without closing Markdown preview.
		a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
		if a.copyMode || a.pluginPreview() == nil {
			t.Fatalf("Esc should exit Copy Mode without closing preview: copyMode=%v preview=%v", a.copyMode, a.pluginPreview() != nil)
		}
	})

	t.Run("GitDiffLeftRightIsolation", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		pair := gitservice.Comparison{
			Path:     "sample.go",
			OldLabel: "HEAD",
			NewLabel: "Working",
			Old:      "old_alpha_line\nold_beta_line\n",
			New:      "new_gamma_line\nnew_delta_line\n",
			Patch:    "@@ -1,2 +1,2 @@\n-old_alpha_line\n-old_beta_line\n+new_gamma_line\n+new_delta_line\n",
		}
		a.comparison = newGitComparison(pair)
		a.focus = "diff"
		a.draw()

		a.key(altM())
		oldCR := a.diffContentRect(a.comparison, 0)
		newCR := a.diffContentRect(a.comparison, 1)

		// Dragging from Old pane across center divider into New pane clamps strictly to Old pane.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		dragMouse(a, oldCR.X, oldCR.Y, newCR.X+10, oldCR.Y+1)
		waitClipboard(t, a, "old_alpha_line\nold_beta_line")
		if strings.Contains(a.clipboard.Text, "new_gamma") || strings.Contains(a.clipboard.Text, "−") {
			t.Fatalf("diff selection leaked across divider or included gutter marker: %q", a.clipboard.Text)
		}

		a.draw()
		// Neither Old gutter nor New content should be highlighted.
		_, oldGutterSt, _ := a.screen.Get(a.comparison.Rects[0].X, oldCR.Y)
		if oldGutterSt.GetBackground() == a.colors.selection {
			t.Fatal("diff gutter was highlighted as selected")
		}
		_, newCellSt, _ := a.screen.Get(newCR.X, newCR.Y)
		if newCellSt.GetBackground() == a.colors.selection {
			t.Fatal("opposite diff pane was highlighted as selected")
		}

		// Center divider remains draggable in Copy Mode.
		origRatio := a.comparison.Ratio
		divX := a.comparison.Rects[1].X - 1
		dragMouse(a, divX, oldCR.Y, divX+5, oldCR.Y)
		if a.comparison.Ratio == origRatio {
			t.Fatalf("diff split divider was not draggable in Copy Mode (ratio stayed %v)", origRatio)
		}

		// Esc exits Copy Mode without closing Git comparison.
		a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
		if a.copyMode || !a.comparing() {
			t.Fatalf("Esc should exit Copy Mode without closing comparison: copyMode=%v comparing=%v", a.copyMode, a.comparing())
		}
	})

	t.Run("ProblemsPanelSelectWithoutJumping", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		targetPath := filepath.Join(a.root, "diag.go")
		if err := os.WriteFile(targetPath, []byte("package main\nfunc broken() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		a.diagnostics[lsp.URI(targetPath)] = lsp.Diagnostics{
			URI: lsp.URI(targetPath),
			Diagnostics: []lsp.Diagnostic{{
				Severity: 1,
				Message:  "undefined_symbol_xyz",
				Range:    lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 11}},
			}},
		}
		a.execute("view.problems")
		a.draw()

		probPane := a.activePanelPane()
		if probPane == nil || probPane.Kind != paneProblems {
			t.Fatal("Problems pane did not open")
		}
		origDoc := a.view().Doc
		a.key(altM())
		cr := a.problemsContentRect(probPane)

		// Triple-click diagnostic row selects and auto-copies without opening/jumping to diag.go.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		click(a, cr.X+2, cr.Y)
		click(a, cr.X+2, cr.Y)
		click(a, cr.X+2, cr.Y)
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && strings.Contains(a.message, "Copied")
		})
		if !strings.Contains(a.clipboard.Text, "undefined_symbol_xyz") {
			t.Fatalf("clipboard = %q, want to contain %q", a.clipboard.Text, "undefined_symbol_xyz")
		}
		if a.view().Doc != origDoc {
			t.Fatal("selecting diagnostic text in Copy Mode unexpectedly jumped to target file")
		}

		// Starting a selection in Editor clears the previous Problems Copy Mode selection.
		edPane := a.activeEditorPane()
		edCR := a.editorContentRect(edPane)
		a.clickTime = time.Time{}
		click(a, edCR.X, edCR.Y)
		if a.copySel.Active {
			t.Fatal("starting Copy Mode click in Editor did not clear previous Problems copy selection")
		}
	})
}

func TestCopyModeTerminalAltScreenBlocksWheelForwardingAndPreservesSelection(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = "/bin/sh"
	a.showTerminal()
	a.draw()

	rec := attachRecordingBackend(t, a, a.terminalActive)
	a.feedTerminalTab(a.terminalActive, []byte(
		"\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1003h\x1b[?1006h\x1b[?1007h\x1b[2J\x1b[H"+
			"agent_token_123\r\n"+
			"second_term_line\r\n",
	))
	a.draw()

	a.focus = "terminal"
	a.key(altM())
	if !a.copyMode {
		t.Fatal("Alt+M did not enter Copy Mode")
	}

	// Create a selection in AltScreen Copy Mode.
	r := a.panelRect
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	dragMouse(a, r.X, r.Y, r.X+14, r.Y)
	waitClipboard(t, a, "agent_token_123")

	// 1. Wheel with SGR mouse reporting active must NOT forward wheel reports or clear selection.
	beforeWheel := rec.flushVT(t, a.terminalActive.session)
	a.mouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.WheelUp, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.WheelDown, tcell.ModNone))
	afterWheel := rec.flushVT(t, a.terminalActive.session)
	if afterWheel != beforeWheel {
		t.Fatalf("AltScreen wheel in Copy Mode forwarded mouse bytes to child: before=%q after=%q", beforeWheel, afterWheel)
	}
	if !a.terminalActive.selection.Active || extractTerminalSelection(a.terminalActive) != "agent_token_123" {
		t.Fatalf("AltScreen wheel in Copy Mode cleared or altered selection: active=%v text=%q", a.terminalActive.selection.Active, extractTerminalSelection(a.terminalActive))
	}

	// 2. Wheel with only AltScroll (?1007h) active must NOT synthesize Up/Down arrow keys or clear selection.
	a.feedTerminalTab(a.terminalActive, []byte("\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l"))
	beforeAltScroll := rec.flushVT(t, a.terminalActive.session)
	a.mouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.WheelUp, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(r.X+1, r.Y, tcell.WheelDown, tcell.ModNone))
	afterAltScroll := rec.flushVT(t, a.terminalActive.session)
	if afterAltScroll != beforeAltScroll {
		t.Fatalf("AltScreen AltScroll in Copy Mode leaked arrow keys to child: before=%q after=%q", beforeAltScroll, afterAltScroll)
	}
	if !a.terminalActive.selection.Active || extractTerminalSelection(a.terminalActive) != "agent_token_123" {
		t.Fatalf("AltScreen AltScroll in Copy Mode cleared selection: active=%v text=%q", a.terminalActive.selection.Active, extractTerminalSelection(a.terminalActive))
	}
}

func TestCopyModeStaticPreviewRefreshInvalidatesSourceAndReadingSelection(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	doc := a.view().Doc
	openStatic := func(body string) {
		a.openPluginSplit(&pluginOutcome{
			doc:     doc,
			buffer:  doc.Buffer,
			version: doc.Buffer.Version,
			result: plugin.Result{
				Title:   "Static",
				Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: body},
			},
		})
	}

	openStatic("old_token\nsecond_line\n")
	a.draw()
	// Switch to Source view so we test Source buffer replacement with identical Version == 0.
	a.togglePluginSplitMode()
	a.draw()

	p := a.pluginPreview()
	a.key(altM())
	cr := a.previewContentRect(p)

	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	click(a, cr.X+2, cr.Y)
	click(a, cr.X+2, cr.Y)
	waitClipboard(t, a, "old_token")
	if !a.copySel.Active {
		t.Fatal("expected Source preview selection to stay active")
	}

	// 1. Refresh via openPluginSplit (replaces StaticBuffer with a new Version 0 buffer).
	openStatic("new_token\nsecond_line\n")
	if a.copySel.Active {
		t.Fatal("openPluginSplit refresh did not clear stale Source preview selection")
	}
	a.draw()
	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, cr.X+2, cr.Y)
	if a.clipboard.Text != "" {
		t.Fatalf("right-click after refresh copied stale selection: %q", a.clipboard.Text)
	}

	// 2. Select again, then replace p.StaticBuffer directly (same Version 0) to verify DocBuffer pointer validation.
	a.clickTime = time.Time{}
	click(a, cr.X+2, cr.Y)
	click(a, cr.X+2, cr.Y)
	waitClipboard(t, a, "new_token")

	p.StaticBuffer = text.New("replaced_token\nsecond_line\n")
	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, cr.X+2, cr.Y)
	if a.copySel.Active || a.clipboard.Text != "" {
		t.Fatalf("direct StaticBuffer replacement failed to invalidate selection: active=%v clip=%q", a.copySel.Active, a.clipboard.Text)
	}

	// 3. Also verify Reading mode invalidates when StaticBuffer refreshes at identical width & Version 0.
	a.togglePluginSplitMode()
	a.draw()
	waitUpdates(t, a, func() bool { return !p.Rendering && p.RenderBuffer == p.StaticBuffer && len(p.Rendered) > 0 })
	a.draw()
	readCR := a.previewContentRect(p)
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	click(a, readCR.X+2, readCR.Y)
	click(a, readCR.X+2, readCR.Y)
	waitClipboard(t, a, "replaced_token")

	p.StaticBuffer = text.New("fresh_reading_token\nsecond_line\n")
	p.RenderWidth = -1
	a.draw()
	waitUpdates(t, a, func() bool { return !p.Rendering && p.RenderBuffer == p.StaticBuffer && len(p.Rendered) > 0 })
	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, readCR.X+2, readCR.Y)
	if a.copySel.Active || a.clipboard.Text != "" {
		t.Fatalf("Reading mode refresh failed to invalidate selection: active=%v clip=%q", a.copySel.Active, a.clipboard.Text)
	}
}

func TestCopyModeProblemsListUpdateInvalidatesShiftedSelection(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	zPath := filepath.Join(a.root, "z.go")
	aPath := filepath.Join(a.root, "a.go")
	for _, p := range []string{zPath, aPath} {
		if err := os.WriteFile(p, []byte("package main\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a.diagnostics[lsp.URI(zPath)] = lsp.Diagnostics{
		URI: lsp.URI(zPath),
		Diagnostics: []lsp.Diagnostic{{
			Severity: 1,
			Message:  "z_diag_message",
			Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 7}},
		}},
	}
	a.execute("view.problems")
	a.draw()

	probPane := a.activePanelPane()
	if probPane == nil || probPane.Kind != paneProblems {
		t.Fatal("Problems pane did not open")
	}
	a.key(altM())
	cr := a.problemsContentRect(probPane)

	// Select z.go diagnostic at row 0.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	click(a, cr.X+2, cr.Y)
	click(a, cr.X+2, cr.Y)
	click(a, cr.X+2, cr.Y)
	waitUpdates(t, a, func() bool {
		return len(a.clipboardJobs) == 0 && strings.Contains(a.message, "Copied")
	})
	if !strings.Contains(a.clipboard.Text, "z_diag_message") {
		t.Fatalf("initial copy = %q, want z_diag_message", a.clipboard.Text)
	}

	// LSP adds a.go diagnostic sorting ahead of z.go (shifting z.go from row 0 to row 1).
	a.diagnostics[lsp.URI(aPath)] = lsp.Diagnostics{
		URI: lsp.URI(aPath),
		Diagnostics: []lsp.Diagnostic{{
			Severity: 1,
			Message:  "a_diag_message",
			Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 7}},
		}},
	}

	// Right-click and Ctrl+C must invalidate the shifted selection and MUST NOT copy a.go's diagnostic.
	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, cr.X+2, cr.Y)
	if a.copySel.Active || a.clipboard.Text != "" {
		t.Fatalf("right-click after Problems shift copied wrong diagnostic: active=%v clip=%q", a.copySel.Active, a.clipboard.Text)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	if a.clipboard.Text != "" {
		t.Fatalf("Ctrl+C after Problems shift copied wrong diagnostic: %q", a.clipboard.Text)
	}
	a.draw()
	_, row0St, _ := a.screen.Get(cr.X+2, cr.Y)
	if a.copySel.Active || (a.problemSelected != 0 && row0St.GetBackground() == a.colors.selection) {
		t.Fatalf("stale Problems selection remained highlighted after list update")
	}
}
