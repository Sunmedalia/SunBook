package ui

import (
	"context"
	"fmt"
	"io"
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
	"sunbook/internal/terminal"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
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
	a.cfg.Shell = testShell()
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
	a.cfg.Shell = testShell()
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

func TestCopyModeSamePaneTabSwitchClearsPreviousDocAndTerminalSelection(t *testing.T) {
	t.Run("EditorTabsInSamePane", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		doc1Path := filepath.Join(a.root, "first.txt")
		doc2Path := filepath.Join(a.root, "second.txt")
		if err := os.WriteFile(doc1Path, []byte("KEEP_THIS\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(doc2Path, []byte("OTHER_TEXT\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := a.open(doc1Path); err != nil {
			t.Fatal(err)
		}
		doc1 := a.view().Doc
		if err := a.open(doc2Path); err != nil {
			t.Fatal(err)
		}
		doc2 := a.view().Doc
		p := a.activeEditorPane()
		a.activateDocInPane(p, doc1)
		a.draw()

		a.key(altM())
		cr := a.editorContentRect(p)

		// Select "KEEP" in first tab.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		dragMouse(a, cr.X, cr.Y, cr.X+4, cr.Y)
		waitClipboard(t, a, "KEEP")

		// Switch to second tab in the SAME pane and select there.
		a.activateDocInPane(p, doc2)
		a.draw()
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		dragMouse(a, cr.X, cr.Y, cr.X+5, cr.Y)
		waitClipboard(t, a, "OTHER")

		// First tab's copy selection must already have been cleared when ownership moved to doc2.
		if editorHasNonEmptySelection(p.ViewCache[doc1]) {
			t.Fatalf("first tab retained stale selection after copying in second tab: %q", p.ViewCache[doc1].SelectedText())
		}

		// Exit Copy Mode, return to first tab, and type "X": must insert without replacing "KEEP".
		a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
		if a.copyMode {
			t.Fatal("Esc did not exit Copy Mode")
		}
		a.activateDocInPane(p, doc1)
		a.key(tcell.NewEventKey(tcell.KeyRune, "X", tcell.ModNone))
		if got := doc1.Buffer.String(); got != "KEEPX_THIS\n" {
			t.Fatalf("typing X in first tab = %q, want %q", got, "KEEPX_THIS\n")
		}
	})

	t.Run("TerminalTabsInSamePane", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		a.cfg.Shell = testShell()
		a.showTerminal()
		tab1 := a.terminalActive
		_ = attachRecordingBackend(t, a, tab1)
		a.feedTerminalTab(tab1, []byte("first_tab_token\r\n"))
		a.newTerminal()
		tab2 := a.terminalActive
		_ = attachRecordingBackend(t, a, tab2)
		a.feedTerminalTab(tab2, []byte("second_tab_token\r\n"))

		termPane := a.paneForTerminalTab(tab1)
		a.selectTerminalInPane(termPane, tab1)
		a.draw()

		a.key(altM())
		r := termPane.BodyRect
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		click(a, r.X+2, r.Y)
		click(a, r.X+2, r.Y)
		waitClipboard(t, a, "first_tab_token")

		a.selectTerminalInPane(termPane, tab2)
		a.draw()
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		click(a, r.X+2, r.Y)
		click(a, r.X+2, r.Y)
		waitClipboard(t, a, "second_tab_token")

		if tab1.selection.Active {
			t.Fatal("first terminal tab retained stale Copy Mode selection after selecting in second tab")
		}
	})
}

func TestCopyModeReadingPreviewSelectionBoundToCommittedRender(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	doc := a.view().Doc
	openStatic := func(body string) {
		a.openPluginSplit(&pluginOutcome{
			doc:     doc,
			buffer:  doc.Buffer,
			version: doc.Buffer.Version,
			result: plugin.Result{
				Title:   "AsyncPreview",
				Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: body},
			},
		})
	}

	openStatic("old_token\n")
	a.draw()
	p := a.pluginPreview()
	waitUpdates(t, a, func() bool { return !p.Rendering && len(p.Rendered) > 0 })
	a.draw()

	a.key(altM())
	cr := a.previewContentRect(p)

	// Refresh to new_token and draw() to launch async layout (RenderBuffer already updated
	// while p.Rendered still displays old_token until the goroutine posts back).
	openStatic("new_token\n")
	a.draw()

	// Select while old_token is still displayed on screen before draining async render updates.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	click(a, cr.X+2, cr.Y)
	click(a, cr.X+2, cr.Y)
	// Initial selection captured old_token (either still on screen or invalidated once render commits).
	for len(a.updates) > 0 {
		fn := <-a.updates
		fn()
	}
	waitUpdates(t, a, func() bool { return !p.Rendering && len(a.clipboardJobs) == 0 })

	// Once the new_token render has committed, stale old_token selection must be invalidated
	// and right-clicking MUST NOT copy new_token.
	if a.copySel.Active {
		t.Fatal("stale Reading selection survived async render commit")
	}
	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, cr.X+2, cr.Y)
	if a.clipboard.Text != "" {
		t.Fatalf("right-click after async render commit copied new content %q", a.clipboard.Text)
	}
}

func TestCopyModeConsumesEnterWithoutSelectionInTerminalAndEditor(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	rec := attachRecordingBackend(t, a, a.terminalActive)
	a.focus = "terminal"
	a.key(altM())
	if !a.copyMode {
		t.Fatal("Alt+M did not enter Copy Mode")
	}

	// Pressing Enter in terminal with NO active selection must NOT send CR (\r) to child backend.
	before := rec.flushVT(t, a.terminalActive.session)
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	after := rec.flushVT(t, a.terminalActive.session)
	if after != before {
		t.Fatalf("Enter without selection in Copy Mode sent bytes to terminal: before=%q after=%q", before, after)
	}

	// Pressing Enter in editor with NO active selection must NOT insert a newline.
	a.focus = "editor"
	ed := a.activeEditorPane()
	doc := ed.activeView().Doc
	doc.Buffer.Apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: "unchanged line"}}, nil, nil)
	ed.activeView().Set(0, false)
	orig := doc.Buffer.String()
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if doc.Buffer.String() != orig {
		t.Fatalf("Enter without selection in Copy Mode mutated editor: got %q, want %q", doc.Buffer.String(), orig)
	}
}

func TestCopyModeDiffSkipsPlaceholderHighlightButKeepsRealBlankLineHighlight(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	pair := gitservice.Comparison{
		Path:     "blank.go",
		OldLabel: "HEAD",
		NewLabel: "Working",
		Old:      "first_line\n\nlast_line\n",
		New:      "first_line\n\nadded_one\nadded_two\nlast_line\n",
		Patch:    "@@ -1,3 +1,5 @@\n first_line\n \n+added_one\n+added_two\n last_line\n",
	}
	a.comparison = newGitComparison(pair)
	a.focus = "diff"
	a.draw()

	// Locate real blank row (OldNumber == 2) and synthetic placeholder row (OldNumber == 0).
	realBlankRow, placeholderRow := -1, -1
	for i, r := range a.comparison.Rows {
		if r.OldNumber == 2 && r.Old == "" {
			realBlankRow = i
		}
		if r.OldNumber == 0 && r.Added {
			placeholderRow = i
		}
	}
	if realBlankRow < 0 || placeholderRow < 0 {
		t.Fatalf("expected both real blank row and placeholder row, got rows=%+v", a.comparison.Rows)
	}

	a.key(altM())
	oldCR := a.diffContentRect(a.comparison, 0)
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	dragMouse(a, oldCR.X, oldCR.Y, oldCR.X+10, oldCR.Y+len(a.comparison.Rows)-1)
	waitClipboard(t, a, "first_line\n\nlast_line")

	a.draw()
	// Real blank line on Old side MUST be highlighted with selection background.
	_, realBlankSt, _ := a.screen.Get(oldCR.X, oldCR.Y+realBlankRow-a.comparison.Top)
	if realBlankSt.GetBackground() != a.colors.selection {
		t.Fatalf("real blank line row %d was not highlighted: bg=%v want=%v", realBlankRow, realBlankSt.GetBackground(), a.colors.selection)
	}
	// Synthetic alignment placeholder row on Old side MUST NOT be highlighted with selection background.
	_, placeholderSt, _ := a.screen.Get(oldCR.X, oldCR.Y+placeholderRow-a.comparison.Top)
	if placeholderSt.GetBackground() == a.colors.selection {
		t.Fatalf("synthetic placeholder row %d should not be highlighted with selection background", placeholderRow)
	}
}

func TestCopyModeTerminalAltScreenRedrawInvalidatesSelection(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	tab := a.terminalActive
	_ = attachRecordingBackend(t, a, tab)
	a.feedTerminalTab(tab, []byte("\x1b[?1049h\x1b[2J\x1b[Hold_token\r\nother_line\r\n"))
	a.draw()

	a.focus = "terminal"
	a.key(altM())
	r := a.panelRect

	// Select old_token on row 0.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	dragMouse(a, r.X, r.Y, r.X+8, r.Y)
	waitClipboard(t, a, "old_token")
	if !tab.selection.Active {
		t.Fatal("expected terminal selection to stay active")
	}

	// 1. Redrawing an unrelated line (row 2) must keep the selection on row 1 intact.
	a.feedTerminalTab(tab, []byte("\x1b[2;1Hupdated_other"))
	if !tab.selection.Active || extractTerminalSelection(tab) != "old_token" {
		t.Fatalf("unrelated line redraw cleared valid selection: active=%v text=%q", tab.selection.Active, extractTerminalSelection(tab))
	}

	// 2. Overwriting old_token in place via feedTerminalTab must invalidate the selection.
	a.feedTerminalTab(tab, []byte("\x1b[1;1Hnew_token"))
	if tab.selection.Active {
		t.Fatal("in-place AltScreen redraw did not invalidate overwritten selection")
	}
	a.draw()
	_, st, _ := a.screen.Get(r.X, r.Y)
	if st.GetBackground() == a.colors.selection {
		t.Fatal("stale highlight remained after AltScreen in-place redraw")
	}
	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, r.X+2, r.Y)
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	if a.clipboard.Text != "" {
		t.Fatalf("re-copy after AltScreen redraw copied new text %q", a.clipboard.Text)
	}

	// 3. Re-select new_token and overwrite directly via session.Feed (defense-in-depth snapshot check).
	a.clickTime = time.Time{}
	dragMouse(a, r.X, r.Y, r.X+8, r.Y)
	waitClipboard(t, a, "new_token")
	tab.session.Feed([]byte("\x1b[1;1Hfin_token"))
	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, r.X+2, r.Y)
	if tab.selection.Active || a.clipboard.Text != "" {
		t.Fatalf("direct session.Feed overwrite was not invalidated: active=%v clip=%q", tab.selection.Active, a.clipboard.Text)
	}
}

func TestCopyModeCtrlCDoesNotCopyFromHiddenTerminalTab(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = testShell()
	a.showTerminal()
	tabA := a.terminalActive
	_ = attachRecordingBackend(t, a, tabA)
	a.feedTerminalTab(tabA, []byte("hidden_tab_a_token\r\n"))
	a.draw()

	a.focus = "terminal"
	a.key(altM())
	r := a.panelRect

	// Select text in Terminal A.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	click(a, r.X+2, r.Y)
	click(a, r.X+2, r.Y)
	waitClipboard(t, a, "hidden_tab_a_token")

	// Open a new Terminal B in the same pane (hiding Terminal A) without selecting anything in B.
	a.newTerminal()
	a.draw()
	if a.terminalActive == tabA {
		t.Fatal("newTerminal did not switch active tab to Terminal B")
	}

	// Pressing Ctrl+C or Enter in Terminal B must NOT fall back to copying hidden Terminal A.
	a.clipboard.SetInternal("")
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	if a.clipboard.Text != "" {
		t.Fatalf("Ctrl+C/Enter in Terminal B copied from hidden Terminal A: %q", a.clipboard.Text)
	}
}

func TestCopyModeProblemsDragPastBottomScrollsAndExtendsSelection(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	diagPath := filepath.Join(a.root, "many.go")
	if err := os.WriteFile(diagPath, []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	diags := make([]lsp.Diagnostic, 30)
	for i := range diags {
		diags[i] = lsp.Diagnostic{
			Severity: 1,
			Message:  fmt.Sprintf("diag_item_%02d", i),
			Range:    lsp.Range{Start: lsp.Position{Line: i, Character: 0}, End: lsp.Position{Line: i, Character: 4}},
		}
	}
	a.diagnostics[lsp.URI(diagPath)] = lsp.Diagnostics{URI: lsp.URI(diagPath), Diagnostics: diags}
	a.execute("view.problems")
	a.draw()

	probPane := a.activePanelPane()
	if probPane == nil || probPane.Kind != paneProblems {
		t.Fatal("Problems pane did not open")
	}
	a.key(altM())
	cr := a.problemsContentRect(probPane)
	if len(diags) <= cr.H {
		t.Fatalf("expected more diagnostics than pane height: diags=%d H=%d", len(diags), cr.H)
	}

	// Press at row 0, then drag past the bottom edge across 3 consecutive motion+draw frames.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(cr.X, cr.Y, tcell.Button1, tcell.ModNone))
	endX := cr.X + cr.W - 1
	for step := 1; step <= 3; step++ {
		a.mouse(tcell.NewEventMouse(endX, cr.Y+cr.H+2, tcell.Button1, tcell.ModNone))
		a.draw()
		if a.problemTop != step {
			t.Fatalf("after drag step %d and draw(), problemTop = %d, want %d", step, a.problemTop, step)
		}
	}
	a.mouse(tcell.NewEventMouse(endX, cr.Y+cr.H+2, tcell.ButtonNone, tcell.ModNone))
	waitUpdates(t, a, func() bool {
		return len(a.clipboardJobs) == 0 && strings.Contains(a.message, "Copied")
	})
	wantLast := fmt.Sprintf("diag_item_%02d", cr.H+2)
	if !strings.Contains(a.clipboard.Text, "diag_item_00") || !strings.Contains(a.clipboard.Text, wantLast) {
		t.Fatalf("scrolled Problems selection missing expected bounds (00..%s):\n%s", wantLast, a.clipboard.Text)
	}
}

func TestCopyModeHorizontalScrollWideCharAlignment(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
	}{
		{"CJK", "1234567中ab"},
		{"Emoji", "1234567😀ab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := testApp(t)
			a.cfg.FilePath = ""
			doc := a.view().Doc
			a.openPluginSplit(&pluginOutcome{
				doc:     doc,
				buffer:  doc.Buffer,
				version: doc.Buffer.Version,
				result: plugin.Result{
					Title:   "WideSource",
					Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: tc.line + "\n"},
				},
			})
			a.togglePluginSplitMode() // Source view
			a.focus = "markdown"
			a.draw()

			// Pan right by 8 columns, splitting right through the width-2 char at cols 7..8.
			a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModNone))
			p := a.pluginPreview()
			if p.Left != 8 {
				t.Fatalf("expected p.Left=8 after Right arrow, got %d", p.Left)
			}
			a.draw()

			cr := a.previewContentRect(p)
			// Screen cells must match visual columns: dx=0 is blank (clipped wide char), dx=1='a', dx=2='b'.
			c0, _, _ := a.screen.Get(cr.X, cr.Y)
			c1, _, _ := a.screen.Get(cr.X+1, cr.Y)
			c2, _, _ := a.screen.Get(cr.X+2, cr.Y)
			if c0 != " " || c1 != "a" || c2 != "b" {
				t.Fatalf("rendered cells at left=8 = [%q, %q, %q], want [\" \", \"a\", \"b\"]", c0, c1, c2)
			}

			a.key(altM())

			// 1. Dragging across the rendered "ab" cells (dx=1..2) must copy exact "ab" and highlight only dx=1..2.
			a.clipboard.SetInternal("")
			a.message = ""
			a.clickTime = time.Time{}
			dragMouse(a, cr.X+1, cr.Y, cr.X+2, cr.Y)
			waitClipboard(t, a, "ab")
			a.draw()
			_, st0, _ := a.screen.Get(cr.X, cr.Y)
			_, st1, _ := a.screen.Get(cr.X+1, cr.Y)
			_, st2, _ := a.screen.Get(cr.X+2, cr.Y)
			if st0.GetBackground() == a.colors.selection || st1.GetBackground() != a.colors.selection || st2.GetBackground() != a.colors.selection {
				t.Fatalf("selection highlight misaligned at left=8: bg=[%v, %v, %v] want [!=sel, sel, sel]", st0.GetBackground(), st1.GetBackground(), st2.GetBackground())
			}

			// 2. Starting drag on the clipped blank slot dx=0 through dx=2 must still copy "ab" (never hidden wide char).
			a.clipboard.SetInternal("")
			a.message = ""
			a.clickTime = time.Time{}
			dragMouse(a, cr.X, cr.Y, cr.X+2, cr.Y)
			waitClipboard(t, a, "ab")
		})
	}
}

func TestCopyModeEditorMultiCursorIgnoresEmptyCursors(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	doc := a.view().Doc
	doc.Buffer.Apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: "KEEP_THIS\nunselected_line\n"}}, nil, nil)
	a.draw()

	p := a.activeEditorPane()
	cr := a.editorContentRect(p)
	a.key(altM())

	// Select "KEEP" on line 1.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	dragMouse(a, cr.X, cr.Y, cr.X+4, cr.Y)
	waitClipboard(t, a, "KEEP")

	// Add an empty cursor on line 2 via Ctrl+Alt+Down (edit.addCursorBelow).
	a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModCtrl|tcell.ModAlt))
	v := p.activeView()
	if len(v.Selections) != 2 || !v.Selections[1].Empty() {
		t.Fatalf("expected second empty cursor on line 2, got selections=%+v", v.Selections)
	}

	// Ctrl+C, Enter, and right-click in Copy Mode must copy ONLY "KEEP", never expanding the empty cursor to unselected_line.
	a.clipboard.SetInternal("")
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	waitClipboard(t, a, "KEEP")

	a.clipboard.SetInternal("")
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	waitClipboard(t, a, "KEEP")

	a.clipboard.SetInternal("")
	a.message = ""
	rightClickMouse(a, cr.X+1, cr.Y)
	waitClipboard(t, a, "KEEP")

	// Outside Copy Mode, normal Ctrl+C on a single empty cursor still copies the full line.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
	v.Set(doc.Buffer.LineStart(1), false)
	a.clipboard.SetInternal("")
	a.message = ""
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	waitClipboard(t, a, "unselected_line\n")
}

func TestCopyModeTerminalRedrawDuringDragCancelsDrag(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	tab := a.terminalActive
	_ = attachRecordingBackend(t, a, tab)
	a.feedTerminalTab(tab, []byte("\x1b[?1049h\x1b[2J\x1b[HFIRST_ROW_NEVER_COPY\r\nsecond_row_abcdef\r\n"))
	a.draw()

	a.focus = "terminal"
	a.key(altM())
	r := a.panelRect

	// Start dragging on row 2 (r.Y+1).
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(r.X+2, r.Y+1, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(r.X+6, r.Y+1, tcell.Button1, tcell.ModNone))
	if a.drag != "termSelect" || !tab.selection.Active {
		t.Fatalf("expected active termSelect drag before overwrite: drag=%q active=%v", a.drag, tab.selection.Active)
	}

	// Child overwrites one character inside the active drag on row 2.
	a.feedTerminalTab(tab, []byte("\x1b[2;4HX"))
	if tab.selection.Active || a.drag == "termSelect" {
		t.Fatalf("in-place overwrite during drag did not clear selection and cancel drag: active=%v drag=%q", tab.selection.Active, a.drag)
	}

	// Continuing to move the mouse while still held and releasing must NOT re-anchor at (0,0) or copy row 1.
	a.mouse(tcell.NewEventMouse(r.X+9, r.Y+1, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(r.X+9, r.Y+1, tcell.ButtonNone, tcell.ModNone))
	if tab.selection.Active || a.clipboard.Text != "" {
		t.Fatalf("continued drag after cancel recreated selection or copied: active=%v clip=%q", tab.selection.Active, a.clipboard.Text)
	}

	// A fresh next drag works normally again.
	a.clickTime = time.Time{}
	dragMouse(a, r.X, r.Y+1, r.X+5, r.Y+1)
	waitClipboard(t, a, "secXnd")
}

func TestCopyModeProblemsArrowKeysScrollAfterDragRelease(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	diagPath := filepath.Join(a.root, "sixty.go")
	if err := os.WriteFile(diagPath, []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	diags := make([]lsp.Diagnostic, 60)
	for i := range diags {
		diags[i] = lsp.Diagnostic{
			Severity: 1,
			Message:  fmt.Sprintf("item_%02d", i),
			Range:    lsp.Range{Start: lsp.Position{Line: i, Character: 0}, End: lsp.Position{Line: i, Character: 4}},
		}
	}
	a.diagnostics[lsp.URI(diagPath)] = lsp.Diagnostics{URI: lsp.URI(diagPath), Diagnostics: diags}
	a.execute("view.problems")
	a.draw()

	probPane := a.activePanelPane()
	if probPane == nil || probPane.Kind != paneProblems {
		t.Fatal("Problems pane did not open")
	}
	a.key(altM())
	cr := a.problemsContentRect(probPane)

	// Drag-select row 0 and release (leaving Copy Mode highlight active on row 0).
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	dragMouse(a, cr.X, cr.Y, cr.X+8, cr.Y)
	waitUpdates(t, a, func() bool {
		return len(a.clipboardJobs) == 0 && strings.Contains(a.message, "Copied")
	})
	if !a.copySel.Active {
		t.Fatal("expected Problems Copy Mode highlight to stay active after release")
	}

	// Press Down arrow enough times to move past the initial viewport height.
	steps := cr.H + 3
	for range steps {
		a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone))
		a.draw()
	}
	if a.problemSelected != steps {
		t.Fatalf("problemSelected = %d, want %d", a.problemSelected, steps)
	}
	if a.problemTop <= 0 || a.problemSelected < a.problemTop || a.problemSelected >= a.problemTop+cr.H {
		t.Fatalf("viewport did not follow Down arrows after drag release: selected=%d top=%d H=%d", a.problemSelected, a.problemTop, cr.H)
	}
}

func setup10kScrollbackSelectedTab(tb testing.TB) (*App, *terminalTab) {
	tb.Helper()
	a, _ := testApp(tb)
	a.cfg.FilePath = ""
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	tab := a.terminalActive
	_ = attachRecordingBackend(tb, a, tab)
	var sb strings.Builder
	sb.Grow(10050 * 48)
	for i := 0; i < 10050; i++ {
		fmt.Fprintf(&sb, "scrollback_line_%05d_payload_content_value\r\n", i)
	}
	a.feedTerminalTab(tab, []byte(sb.String()))
	sbLen := terminalScrollbackLen(tab.session)
	if sbLen < 9000 {
		tb.Fatalf("expected large scrollback, got %d", sbLen)
	}
	// Select the entire scrollback history (strictly above live screen).
	tab.selection = termSelection{
		Active: true,
		Anchor: termPos{Row: 0, Col: 0},
		Head:   termPos{Row: sbLen - 1, Col: max(0, tab.session.Width-1)},
		Mode:   2,
	}
	a.copyMode = true
	a.copyOwner = copyOwner{Kind: copyBoxTerminal, PaneID: a.activePanelPane().ID, TermTab: tab}
	a.recordTerminalSelectionValidation(tab)
	return a, tab
}

func TestFeedTerminalTab10kScrollbackSelectionZeroAllocAndFastValidate(t *testing.T) {
	a, tab := setup10kScrollbackSelectedTab(t)
	// Rewrite a single cell on the unselected live screen without wrapping into scrollback.
	payload := []byte("\x1b[1;1Hx")
	a.feedTerminalTab(tab, payload)

	allocs := testing.AllocsPerRun(200, func() {
		a.feedTerminalTab(tab, payload)
		if !a.validateCopyTerminalSelection(tab) {
			t.Fatal("valid 10k scrollback selection was invalidated by unselected live output")
		}
	})
	if !tab.selection.Active {
		t.Fatal("10k scrollback selection cleared unexpectedly during live screen updates")
	}
	if allocs > 0 {
		t.Fatalf("feedTerminalTab + validateCopyTerminalSelection with 10k scrollback selection allocated %.1f allocs/op, want 0", allocs)
	}

	// Direct s.Feed() bypassing feedTerminalTab that evicts scrollback at full capacity
	// must still invalidate the selection in O(1) without scanning scrollback.
	tab.session.Feed([]byte("\x1b[999;1H\r\n\r\n"))
	if a.validateCopyTerminalSelection(tab) || tab.selection.Active {
		t.Fatal("direct s.Feed() scrollback eviction at capacity was not invalidated")
	}
}

func BenchmarkFeedTerminalTab10kScrollbackSelection(b *testing.B) {
	a, tab := setup10kScrollbackSelectedTab(b)
	// Keep cursor anchored on the unselected live screen so all b.N iterations run
	// with the full 10k-line scrollback selection actively retained.
	payload := []byte("\x1b[1;1Hx")
	a.feedTerminalTab(tab, payload)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		a.feedTerminalTab(tab, payload)
		_ = a.validateCopyTerminalSelection(tab)
	}
	b.StopTimer()
	if !tab.selection.Active {
		b.Fatal("10k scrollback selection was unexpectedly cleared during benchmark")
	}
}

func TestCopyModeScrollbackCapacityReloadInvalidatesOrShiftsSelection(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"terminalScrollback":1000}`), 0o600); err != nil {
		t.Fatalf("write initial config: %v", err)
	}
	a.cfg.FilePath = cfgPath
	a.cfg.Shell = testShell()
	a.reloadConfigFromDisk(true, false)
	a.showTerminal()
	a.draw()

	tab := a.terminalActive
	_ = attachRecordingBackend(t, a, tab)
	var sb strings.Builder
	for i := 0; i < 700; i++ {
		fmt.Fprintf(&sb, "record_%03d\r\n", i)
	}
	a.feedTerminalTab(tab, []byte(sb.String()))
	sbBefore := terminalScrollbackLen(tab.session)
	if sbBefore <= 500 {
		t.Fatalf("expected scrollback > 500 before reload, got %d", sbBefore)
	}

	// 1. Select the oldest row (record_000) in Copy Mode, then shrink terminalScrollback to 500.
	a.scrollTerminalToTop()
	a.draw()
	a.key(altM())
	cr := a.terminalContentRect(a.activePanelPane())

	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	// Triple-click oldest line record_000 and release.
	for range 3 {
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.ButtonNone, tcell.ModNone))
	}
	waitClipboard(t, a, "record_000")

	// Hot-reload scrollback capacity down to 500 (evicting record_000..).
	a.clipboard.SetInternal("")
	a.message = ""
	if err := os.WriteFile(cfgPath, []byte(`{"terminalScrollback":500}`), 0o600); err != nil {
		t.Fatalf("write shrunk config: %v", err)
	}
	if !a.reloadConfigFromDisk(true, false) {
		t.Fatal("expected reloadConfigFromDisk to apply terminalScrollback=500")
	}
	if got := terminalScrollbackLen(tab.session); got != 500 {
		t.Fatalf("scrollback len after reload = %d, want 500", got)
	}
	if tab.selection.Active || a.copyOwner.Kind != copyBoxNone {
		t.Fatalf("evicted selection was not cleared on scrollback shrink: active=%v owner=%+v", tab.selection.Active, a.copyOwner)
	}
	// Ctrl+C must not copy the shifted replacement line (e.g. record_139).
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	a.draw()
	waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
	if a.clipboard.Text != "" {
		t.Fatalf("Ctrl+C after scrollback eviction copied %q, want empty", a.clipboard.Text)
	}

	// 2. Surviving selection shifts cleanly and still copies the exact original line.
	if err := os.WriteFile(cfgPath, []byte(`{"terminalScrollback":1000}`), 0o600); err != nil {
		t.Fatalf("write expanded config: %v", err)
	}
	a.reloadConfigFromDisk(true, false)
	sb.Reset()
	for i := 700; i < 900; i++ {
		fmt.Fprintf(&sb, "record_%03d\r\n", i)
	}
	a.feedTerminalTab(tab, []byte(sb.String()))
	sbLen := terminalScrollbackLen(tab.session)
	if sbLen <= 600 {
		t.Fatalf("expected scrollback > 600, got %d", sbLen)
	}
	survivingRow := sbLen - 200
	wantLine := string(extractTerminalLineText(tab.session, survivingRow, nil))
	a.termOffset = sbLen - survivingRow
	tab.offset = a.termOffset
	a.draw()

	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	for range 3 {
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.ButtonNone, tcell.ModNone))
	}
	waitClipboard(t, a, wantLine)

	a.clipboard.SetInternal("")
	a.message = ""
	if err := os.WriteFile(cfgPath, []byte(`{"terminalScrollback":500}`), 0o600); err != nil {
		t.Fatalf("write shrunk config 2: %v", err)
	}
	a.reloadConfigFromDisk(true, false)
	if !tab.selection.Active {
		t.Fatal("surviving selection was unexpectedly cleared on scrollback shrink")
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	waitClipboard(t, a, wantLine)

	// 3. Active drag on an evicted row is cancelled when scrollback shrinks.
	if err := os.WriteFile(cfgPath, []byte(`{"terminalScrollback":1000}`), 0o600); err != nil {
		t.Fatalf("write expanded config 2: %v", err)
	}
	a.reloadConfigFromDisk(true, false)
	sb.Reset()
	for i := 900; i < 1100; i++ {
		fmt.Fprintf(&sb, "record_%03d\r\n", i)
	}
	a.feedTerminalTab(tab, []byte(sb.String()))
	a.scrollTerminalToTop()
	a.draw()
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(cr.X, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+5, cr.Y, tcell.Button1, tcell.ModNone))
	if a.drag != "termSelect" || !tab.selection.Active {
		t.Fatalf("expected active termSelect drag before shrink: drag=%q active=%v", a.drag, tab.selection.Active)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"terminalScrollback":500}`), 0o600); err != nil {
		t.Fatalf("write shrunk config 3: %v", err)
	}
	a.reloadConfigFromDisk(true, false)
	if tab.selection.Active || a.drag == "termSelect" {
		t.Fatalf("scrollback shrink did not cancel drag on evicted row: active=%v drag=%q", tab.selection.Active, a.drag)
	}

	// 4. Direct VT.SetScrollbackSize bypassing config reload still invalidates via validateCopyTerminalSelection.
	a.scrollTerminalToTop()
	a.draw()
	a.clickTime = time.Time{}
	for range 3 {
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.ButtonNone, tcell.ModNone))
	}
	if !tab.selection.Active {
		t.Fatal("expected active selection before direct VT.SetScrollbackSize")
	}
	tab.session.VT.SetScrollbackSize(100)
	if a.validateCopyTerminalSelection(tab) || tab.selection.Active {
		t.Fatal("direct VT.SetScrollbackSize shrink was not detected by validateCopyTerminalSelection")
	}
}

func TestCopyModeDoubleClickBlankOrClippedCellCopiesNothing(t *testing.T) {
	t.Run("LeftClippedWideCharAndPastLineEndInPreviewSource", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		doc := a.view().Doc
		a.openPluginSplit(&pluginOutcome{
			doc:     doc,
			buffer:  doc.Buffer,
			version: doc.Buffer.Version,
			result: plugin.Result{
				Title:   "ClippedWide",
				Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: "1234567中\n"},
			},
		})
		a.togglePluginSplitMode() // Source view
		a.focus = "markdown"
		a.draw()

		// Pan right once (left=8): cols 0..6 are off-screen, '中' (cols 7..8) is clipped,
		// leaving the entire visible row blank.
		a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModNone))
		p := a.pluginPreview()
		if p.Left != 8 {
			t.Fatalf("expected p.Left=8 after Right arrow, got %d", p.Left)
		}
		a.draw()
		cr := a.previewContentRect(p)
		if c0, _, _ := a.screen.Get(cr.X, cr.Y); c0 != " " {
			t.Fatalf("expected blank cell at dx=0 when wide char is clipped, got %q", c0)
		}

		a.key(altM())
		doubleClick := func(x, y int) {
			a.clipboard.SetInternal("")
			a.message = ""
			a.clickTime = time.Time{}
			for range 2 {
				a.mouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
				a.mouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
			}
			waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
		}

		// Double-click the clipped wide-char blank cell at dx=0: must NOT copy off-screen "1234567中".
		doubleClick(cr.X, cr.Y)
		if a.copySel.Active || a.clipboard.Text != "" {
			t.Fatalf("double-click on left-clipped blank cell selected/copied: active=%v clip=%q", a.copySel.Active, a.clipboard.Text)
		}

		// Double-click past end of line (dx=3): must NOT select or copy anything.
		doubleClick(cr.X+3, cr.Y)
		if a.copySel.Active || a.clipboard.Text != "" {
			t.Fatalf("double-click past line end selected/copied: active=%v clip=%q", a.copySel.Active, a.clipboard.Text)
		}
	})

	t.Run("RightClippedWideCharBlankCellInPreviewSource", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		doc := a.view().Doc
		a.openPluginSplit(&pluginOutcome{
			doc:     doc,
			buffer:  doc.Buffer,
			version: doc.Buffer.Version,
			result: plugin.Result{
				Title:   "RightClippedWide",
				Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: "placeholder\n"},
			},
		})
		a.togglePluginSplitMode()
		a.focus = "markdown"
		a.draw()

		p := a.pluginPreview()
		cr := a.previewContentRect(p)
		// Place a width-2 CJK char starting at the rightmost visible column (cr.W-1),
		// so it does not fit and renders as a blank cell at dx=cr.W-1.
		line := strings.Repeat("a", cr.W-1) + "中"
		p.StaticBuffer = text.New(line + "\n")
		p.Left = 0
		a.draw()
		if lastCell, _, _ := a.screen.Get(cr.X+cr.W-1, cr.Y); lastCell != " " {
			t.Fatalf("expected blank cell at right-clipped slot, got %q", lastCell)
		}

		a.key(altM())
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		for range 2 {
			a.mouse(tcell.NewEventMouse(cr.X+cr.W-1, cr.Y, tcell.Button1, tcell.ModNone))
			a.mouse(tcell.NewEventMouse(cr.X+cr.W-1, cr.Y, tcell.ButtonNone, tcell.ModNone))
		}
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
		if a.copySel.Active || a.clipboard.Text != "" {
			t.Fatalf("double-click on right-clipped blank cell selected/copied: active=%v clip=%q", a.copySel.Active, a.clipboard.Text)
		}

		// Double-click an actually rendered character (dx=1): must select only the visible
		// portion (excluding the unrendered right-clipped '中') so highlight and copy match.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		for range 2 {
			a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.Button1, tcell.ModNone))
			a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.ButtonNone, tcell.ModNone))
		}
		waitClipboard(t, a, strings.Repeat("a", cr.W-1))
	})
}

func TestCopyModeAndTerminalSelectModeMutualExclusionAndAltScreenWheel(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	tab := a.terminalActive
	rec := attachRecordingBackend(t, a, tab)
	a.feedTerminalTab(tab, []byte("\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[2J\x1b[Hselect_and_copy\r\n"))
	a.draw()
	cr := a.terminalContentRect(a.activePanelPane())

	// Order 1: Enable terminal Select Mode first, then press Alt+M to enter Copy Mode.
	clickCommand(t, a, "terminal.selectMode")
	if !tab.selectMode || a.copyMode {
		t.Fatalf("expected only Select Mode active: selectMode=%v copyMode=%v", tab.selectMode, a.copyMode)
	}
	a.key(altM())
	if !a.copyMode || tab.selectMode {
		t.Fatalf("Alt+M must disable terminal Select Mode and enable Copy Mode: copyMode=%v selectMode=%v", a.copyMode, tab.selectMode)
	}

	// Double-click word in Copy Mode and scroll wheel in AltScreen: must preserve selection
	// and never leak wheel reports to child.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	for range 2 {
		a.mouse(tcell.NewEventMouse(cr.X+2, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+2, cr.Y, tcell.ButtonNone, tcell.ModNone))
	}
	waitClipboard(t, a, "select_and_copy")
	a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.WheelUp, tcell.ModNone))
	if !tab.selection.Active {
		t.Fatal("AltScreen wheel in Copy Mode cleared selection after Select->Copy switch")
	}
	if got := rec.flushVT(t, a.term); got != "" {
		t.Fatalf("AltScreen wheel leaked to child after Select->Copy switch: %q", got)
	}

	// Order 2: While in Copy Mode, click terminal Select button: must exit Copy Mode
	// cleanly and enable Select Mode only.
	a.draw()
	clickCommand(t, a, "terminal.selectMode")
	if a.copyMode || !tab.selectMode {
		t.Fatalf("clicking Select in Copy Mode must exit Copy Mode and enable Select Mode: copyMode=%v selectMode=%v", a.copyMode, tab.selectMode)
	}
	// In pure Select Mode (Copy Mode off), AltScreen wheel continues forwarding to child.
	a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.WheelUp, tcell.ModNone))
	if got := rec.flushVT(t, a.term); got != "\x1b[<64;2;1M" {
		t.Fatalf("AltScreen wheel in pure Select Mode = %q, want %q", got, "\x1b[<64;2;1M")
	}

	// Order 3 (defense in depth): even if both flags were somehow active, Copy Mode
	// still blocks AltScreen wheel forwarding to the child (no additional bytes beyond Order 2).
	a.key(altM())
	if !a.copyMode {
		t.Fatal("expected Copy Mode active before Order 3 check")
	}
	tab.selectMode = true
	a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.WheelUp, tcell.ModNone))
	if got := rec.flushVT(t, a.term); got != "\x1b[<64;2;1M" {
		t.Fatalf("Copy Mode failed to block AltScreen wheel when selectMode flag also set: got %q, want unchanged %q", got, "\x1b[<64;2;1M")
	}
}

func TestCopyModePendingTerminalDragAnchorTrackedOnOutputEviction(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	tab := a.terminalActive
	_ = attachRecordingBackend(t, a, tab)
	a.setTerminalTabScrollbackSize(tab, 20)

	var sb strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&sb, "line_%03d\r\n", i)
	}
	a.feedTerminalTab(tab, []byte(sb.String()))
	sbLen := terminalScrollbackLen(tab.session)
	if sbLen != 20 {
		t.Fatalf("expected full scrollback of 20 lines, got %d", sbLen)
	}

	a.key(altM())
	a.draw()
	cr := a.terminalContentRect(a.activePanelPane())

	// 1. Press on top live-screen row without moving yet, then let output scroll it into
	// full scrollback (evicting oldest row). Anchor must migrate with the original row.
	wantTop := string(extractTerminalLineText(tab.session, sbLen, nil))
	wantNext := string(extractTerminalLineText(tab.session, sbLen+1, nil))
	if wantTop == "" || wantNext == "" || wantTop == wantNext {
		t.Fatalf("unexpected live top rows: top=%q next=%q", wantTop, wantNext)
	}

	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(cr.X, cr.Y, tcell.Button1, tcell.ModNone))
	if a.drag != "termSelect" || tab.selection.Active || tab.selection.Anchor.Row != sbLen {
		t.Fatalf("expected pending drag anchor at row %d: drag=%q active=%v anchor=%+v", sbLen, a.drag, tab.selection.Active, tab.selection.Anchor)
	}

	a.feedTerminalTab(tab, []byte("line_999\r\n"))
	if a.drag != "termSelect" || tab.selection.Anchor.Row != sbLen-1 {
		t.Fatalf("pending drag anchor did not migrate on eviction: drag=%q anchor=%+v wantRow=%d", a.drag, tab.selection.Anchor, sbLen-1)
	}

	// Drag horizontally from the original screen row and release: selection must start
	// from the migrated original line (wantTop), not silently become only wantNext.
	a.mouse(tcell.NewEventMouse(cr.X+len(wantNext)-1, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+len(wantNext)-1, cr.Y, tcell.ButtonNone, tcell.ModNone))
	waitClipboard(t, a, wantTop+"\n"+wantNext)

	// 2. Press on oldest scrollback row (row 0) without moving yet; output eviction drops
	// row 0 and must cancel the pending drag so subsequent drag/release copies nothing.
	a.scrollTerminalToTop()
	a.draw()
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(cr.X, cr.Y, tcell.Button1, tcell.ModNone))
	if a.drag != "termSelect" || tab.selection.Active || tab.selection.Anchor.Row != 0 {
		t.Fatalf("expected pending drag anchor at row 0: drag=%q active=%v anchor=%+v", a.drag, tab.selection.Active, tab.selection.Anchor)
	}
	a.feedTerminalTab(tab, []byte("evict_oldest\r\n"))
	if a.drag == "termSelect" || tab.selection.Active {
		t.Fatalf("evicting pending drag anchor row did not cancel drag: drag=%q active=%v", a.drag, tab.selection.Active)
	}
	a.mouse(tcell.NewEventMouse(cr.X+6, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+6, cr.Y, tcell.ButtonNone, tcell.ModNone))
	waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
	if tab.selection.Active || a.clipboard.Text != "" {
		t.Fatalf("continued drag after evicted pending anchor selected/copied: active=%v clip=%q", tab.selection.Active, a.clipboard.Text)
	}

	// 3. Pending drag anchor overwritten in place in AltScreen must also cancel drag.
	a.feedTerminalTab(tab, []byte("\x1b[?1049h\x1b[2J\x1b[Hold_token\r\n"))
	a.draw()
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(cr.X, cr.Y, tcell.Button1, tcell.ModNone))
	if a.drag != "termSelect" || tab.selection.Active {
		t.Fatalf("expected pending AltScreen drag: drag=%q active=%v", a.drag, tab.selection.Active)
	}
	a.feedTerminalTab(tab, []byte("\x1b[1;1Hnew_value"))
	if a.drag == "termSelect" || tab.selection.Active {
		t.Fatalf("in-place overwrite of pending drag anchor did not cancel drag: drag=%q active=%v", a.drag, tab.selection.Active)
	}
	a.mouse(tcell.NewEventMouse(cr.X+8, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+8, cr.Y, tcell.ButtonNone, tcell.ModNone))
	waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
	if tab.selection.Active || a.clipboard.Text != "" {
		t.Fatalf("continued drag after AltScreen pending anchor overwrite selected/copied: active=%v clip=%q", tab.selection.Active, a.clipboard.Text)
	}
}

func TestCopyModeTripleClickOffscreenRowCopiesNothingButVisibleRowCopiesFullLine(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	doc := a.view().Doc
	a.openPluginSplit(&pluginOutcome{
		doc:     doc,
		buffer:  doc.Buffer,
		version: doc.Buffer.Version,
		result: plugin.Result{
			Title: "OffscreenTripleClick",
			Preview: &plugin.Preview{
				Kind: "markdown",
				Mode: "static",
				Text: "1234567中\nshort\n1234567中ab\n",
			},
		},
	})
	a.togglePluginSplitMode() // Source view
	a.focus = "markdown"
	a.draw()

	// Pan right once (left=8):
	// - row 0 ("1234567中"): cols 0..6 off-screen, '中' clipped -> completely blank
	// - row 1 ("short"): cols 0..4 off-screen -> completely blank
	// - row 2 ("1234567中ab"): "ab" visible at dx=1..2 -> visible row
	a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModNone))
	p := a.pluginPreview()
	if p.Left != 8 {
		t.Fatalf("expected p.Left=8 after Right arrow, got %d", p.Left)
	}
	a.draw()
	cr := a.previewContentRect(p)

	a.key(altM())
	tripleClick := func(x, y int) {
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		for range 3 {
			a.mouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
			a.mouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
		}
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
	}

	// Row 0 (clipped wide char, nothing visible): triple-click must NOT copy "1234567中".
	tripleClick(cr.X, cr.Y)
	if a.copySel.Active || a.clipboard.Text != "" {
		t.Fatalf("triple-click on fully clipped wide-char row selected/copied: active=%v clip=%q", a.copySel.Active, a.clipboard.Text)
	}

	// Row 1 (short ASCII scrolled off-screen, nothing visible): triple-click must NOT copy "short".
	tripleClick(cr.X, cr.Y+1)
	if a.copySel.Active || a.clipboard.Text != "" {
		t.Fatalf("triple-click on fully off-screen ASCII row selected/copied: active=%v clip=%q", a.copySel.Active, a.clipboard.Text)
	}

	// Row 2 ("ab" is visible): triple-click must preserve full-line copy ("1234567中ab").
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	for range 3 {
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y+2, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y+2, tcell.ButtonNone, tcell.ModNone))
	}
	waitClipboard(t, a, "1234567中ab")
}

func TestCopyModeReleaseCoordinatesIncludedInAutoCopy(t *testing.T) {
	t.Run("EditorRawSGRMouseReleaseExtendsSelection", func(t *testing.T) {
		pr, pw := io.Pipe()
		raw := &legacyAltPipeTTY{r: pr, w: pw}
		inputTTY := terminal.NewInputTty(raw, "xterm-256color")
		colorTTY := terminal.NewColorTty(inputTTY)
		scr, err := tcell.NewTerminfoScreenFromTty(colorTTY, tcell.OptNegotiation(false))
		if err != nil {
			t.Fatal(err)
		}
		if err := scr.Init(); err != nil {
			t.Fatal(err)
		}
		scr.EnableMouse(tcell.MouseButtonEvents, tcell.MouseDragEvents)
		defer scr.Fini()

		readMouse := func(seq string) *tcell.EventMouse {
			t.Helper()
			go func() { _, _ = pw.Write([]byte(seq)) }()
			deadline := time.After(time.Second)
			for {
				select {
				case ev := <-scr.EventQ():
					if me, ok := ev.(*tcell.EventMouse); ok {
						return me
					}
				case <-deadline:
					t.Fatalf("timed out reading SGR mouse event for %q", seq)
				}
			}
		}

		a, _ := testApp(t)
		a.cfg.FilePath = ""
		a.view().Doc.Buffer = text.New("abcdef\n")
		a.view().Set(0, false)
		a.draw()
		a.key(altM())
		cr := a.editorContentRect(a.activeEditorPane())

		// Press at col 0, move to col 2, release at col 5 (1-based SGR coordinates).
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		row1 := cr.Y + 1
		a.mouse(readMouse(fmt.Sprintf("\x1b[<0;%d;%dM", cr.X+1, row1)))
		a.mouse(readMouse(fmt.Sprintf("\x1b[<32;%d;%dM", cr.X+3, row1)))
		a.mouse(readMouse(fmt.Sprintf("\x1b[<0;%d;%dm", cr.X+6, row1)))
		waitClipboard(t, a, "abcde")

		// Ordinary single click (press and release at the same col 2) must not select or copy.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		a.mouse(readMouse(fmt.Sprintf("\x1b[<0;%d;%dM", cr.X+3, row1)))
		a.mouse(readMouse(fmt.Sprintf("\x1b[<0;%d;%dm", cr.X+3, row1)))
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
		if editorHasNonEmptySelection(a.view()) || a.clipboard.Text != "" {
			t.Fatalf("single click created selection or copied: hasSel=%v clip=%q", editorHasNonEmptySelection(a.view()), a.clipboard.Text)
		}
	})

	t.Run("TerminalAndSurfaceReleaseExtendsSelection", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		a.cfg.Shell = testShell()
		a.showTerminal()
		a.draw()
		tab := a.terminalActive
		_ = attachRecordingBackend(t, a, tab)
		a.feedTerminalTab(tab, []byte("\x1b[2J\x1b[Habcdef\r\n"))
		a.draw()
		a.key(altM())
		tcr := a.terminalContentRect(a.activePanelPane())

		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		a.mouse(tcell.NewEventMouse(tcr.X, tcr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(tcr.X+2, tcr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(tcr.X+5, tcr.Y, tcell.ButtonNone, tcell.ModNone))
		waitClipboard(t, a, "abcdef")

		doc := a.view().Doc
		a.openPluginSplit(&pluginOutcome{
			doc:     doc,
			buffer:  doc.Buffer,
			version: doc.Buffer.Version,
			result: plugin.Result{
				Title:   "ReleaseSurface",
				Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: "abcdef\n"},
			},
		})
		a.togglePluginSplitMode()
		a.draw()
		scr := a.previewContentRect(a.pluginPreview())

		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		a.mouse(tcell.NewEventMouse(scr.X, scr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(scr.X+2, scr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(scr.X+5, scr.Y, tcell.ButtonNone, tcell.ModNone))
		waitClipboard(t, a, "abcdef")
	})
}

func TestCopyModeHorizontalClippedWordSelectionMatchesHighlight(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
	}{
		{"CJK", "1234567中ab"},
		{"Emoji", "1234567😀ab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := testApp(t)
			a.cfg.FilePath = ""
			doc := a.view().Doc
			a.openPluginSplit(&pluginOutcome{
				doc:     doc,
				buffer:  doc.Buffer,
				version: doc.Buffer.Version,
				result: plugin.Result{
					Title:   "ClippedWord",
					Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: tc.line + "\n"},
				},
			})
			a.togglePluginSplitMode() // Source view
			a.focus = "markdown"
			a.draw()

			a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModNone))
			p := a.pluginPreview()
			if p.Left != 8 {
				t.Fatalf("expected p.Left=8 after Right arrow, got %d", p.Left)
			}
			a.draw()
			cr := a.previewContentRect(p)

			a.key(altM())
			a.clipboard.SetInternal("")
			a.message = ""
			a.clickTime = time.Time{}
			// Double-click visible 'a' at dx=1: both highlight and copied text must be "ab",
			// excluding the clipped unrendered wide char and off-screen prefix.
			for range 2 {
				a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.Button1, tcell.ModNone))
				a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.ButtonNone, tcell.ModNone))
			}
			waitClipboard(t, a, "ab")
			if a.copySel.Anchor.Col != 9 || a.copySel.Head.Col != 10 {
				t.Fatalf("word selection bounds = [%d..%d], want [9..10]", a.copySel.Anchor.Col, a.copySel.Head.Col)
			}
			a.draw()
			_, st0, _ := a.screen.Get(cr.X, cr.Y)
			_, st1, _ := a.screen.Get(cr.X+1, cr.Y)
			_, st2, _ := a.screen.Get(cr.X+2, cr.Y)
			if st0.GetBackground() == a.colors.selection || st1.GetBackground() != a.colors.selection || st2.GetBackground() != a.colors.selection {
				t.Fatalf("clipped word highlight mismatch: bg=[%v, %v, %v] want [!=sel, sel, sel]", st0.GetBackground(), st1.GetBackground(), st2.GetBackground())
			}
		})
	}
}

func TestCopyModeLongLineSurfaceWordBoundsZeroAlloc(t *testing.T) {
	bigLine := "abcd efgh " + strings.Repeat("z", 512*1024)
	allocs := testing.AllocsPerRun(200, func() {
		lo, hi, ok := surfaceWordBounds(bigLine, 4, 0, 80, 1)
		if !ok || lo != 0 || hi != 3 {
			t.Fatalf("surfaceWordBounds = (%d, %d, %v), want (0, 3, true)", lo, hi, ok)
		}
	})
	if allocs > 0 {
		t.Fatalf("surfaceWordBounds on 512 KiB line allocated %.1f allocs/op, want 0", allocs)
	}
}

func BenchmarkSurfaceWordBounds512KiBLine(b *testing.B) {
	bigLine := "abcd efgh " + strings.Repeat("z", 512*1024)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		lo, hi, ok := surfaceWordBounds(bigLine, 4, 0, 80, 1)
		if !ok || lo != 0 || hi != 3 {
			b.Fatalf("unexpected word bounds: (%d, %d, %v)", lo, hi, ok)
		}
	}
}

func BenchmarkSurfaceWordDrag512KiBLine(b *testing.B) {
	bigLine := "abcd efgh " + strings.Repeat("z", 512*1024)
	a, _ := testApp(b)
	a.cfg.FilePath = ""
	doc := a.view().Doc
	a.openPluginSplit(&pluginOutcome{
		doc:     doc,
		buffer:  doc.Buffer,
		version: doc.Buffer.Version,
		result: plugin.Result{
			Title:   "LongLineBench",
			Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: bigLine + "\n"},
		},
	})
	a.togglePluginSplitMode()
	a.draw()
	a.key(altM())
	cr := a.previewContentRect(a.pluginPreview())

	// Double-click "abcd" and keep button held so dragSurfaceSelection runs in Mode 1 (word drag).
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.ButtonNone, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.Button1, tcell.ModNone))
	if a.drag != "surfaceSelect" || a.copySel.Mode != 1 {
		b.Fatalf("expected active word drag: drag=%q mode=%d", a.drag, a.copySel.Mode)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		a.dragSurfaceSelection(cr.X+6, cr.Y)
		a.dragSurfaceSelection(cr.X+1, cr.Y)
	}
	b.StopTimer()
	if !a.copySel.Active || a.copySel.Anchor.Col != 0 || a.copySel.Head.Col != 3 {
		b.Fatalf("unexpected final word drag selection: %+v", a.copySel)
	}
}

func TestCopyModeEditorEdgeScrollUsesNewViewportRows(t *testing.T) {
	t.Run("PlainText", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		a.cfg.WordWrap = "off"
		var sb strings.Builder
		for i := 0; i < 60; i++ {
			fmt.Fprintf(&sb, "row_%02d\n", i)
		}
		a.view().Doc.Buffer = text.New(sb.String())
		a.view().Set(0, false)
		a.draw()
		a.key(altM())

		p := a.activeEditorPane()
		cr := a.editorContentRect(p)
		if len(p.EditorRows) < 3 {
			t.Fatalf("expected at least 3 visible editor rows, got %d", len(p.EditorRows))
		}
		lastVisible := p.EditorRows[len(p.EditorRows)-1].LogicalRow
		startRow := lastVisible - 1

		// Start drag near bottom, move past bottom edge to scroll by 1 row, and release in place.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		a.mouse(tcell.NewEventMouse(cr.X, cr.Y+cr.H-2, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+10, cr.Y+cr.H, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+10, cr.Y+cr.H, tcell.ButtonNone, tcell.ModNone))

		want := fmt.Sprintf("row_%02d\nrow_%02d\nrow_%02d", startRow, lastVisible, lastVisible+1)
		waitClipboard(t, a, want)

		// Also verify upward edge-scroll past top border uses newly revealed top row.
		v := p.activeView()
		v.Top, v.TopSubRow = 5, 0
		a.draw()
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		a.mouse(tcell.NewEventMouse(cr.X+6, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X, cr.Y-1, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X, cr.Y-1, tcell.ButtonNone, tcell.ModNone))
		waitClipboard(t, a, "row_04\nrow_05")
	})

	t.Run("SoftWordWrap", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		a.cfg.WordWrap = "on"
		a.draw()
		p := a.activeEditorPane()
		cr := a.editorContentRect(p)
		if cr.W < 12 || cr.H < 4 {
			t.Fatalf("editor content rect too small for wrap test: %+v", cr)
		}

		// Build lines that each wrap across exactly 2 display sub-rows with distinct tail markers.
		pad := strings.Repeat("x", cr.W-6)
		var sb strings.Builder
		for i := 0; i < 40; i++ {
			fmt.Fprintf(&sb, "L%02d_%s_TAIL%02d\n", i, pad, i)
		}
		a.view().Doc.Buffer = text.New(sb.String())
		a.view().Set(0, false)
		a.view().Top, a.view().TopSubRow = 0, 0
		a.draw()
		a.key(altM())
		cr = a.editorContentRect(p)

		if len(p.EditorRows) < 3 {
			t.Fatalf("expected >= 3 wrapped display rows, got %d", len(p.EditorRows))
		}
		beforeBottom := p.EditorRows[len(p.EditorRows)-1]

		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		a.mouse(tcell.NewEventMouse(cr.X, cr.Y+cr.H-2, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+cr.W, cr.Y+cr.H, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+cr.W, cr.Y+cr.H, tcell.ButtonNone, tcell.ModNone))

		afterBottom := p.EditorRows[len(p.EditorRows)-1]
		if afterBottom.LogicalRow == beforeBottom.LogicalRow && afterBottom.SubRow == beforeBottom.SubRow {
			t.Fatalf("expected wrapped viewport bottom row to advance after edge scroll: before=%+v after=%+v", beforeBottom, afterBottom)
		}
		// The clipboard must contain text from the newly revealed bottom display row.
		b := a.view().Doc.Buffer
		revealedText := b.Line(afterBottom.LogicalRow)[afterBottom.StartByte:afterBottom.EndByte]
		if revealedText == "" {
			t.Fatalf("unexpected empty revealed wrapped segment: %+v", afterBottom)
		}
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && strings.Contains(a.message, "Copied") })
		if !strings.HasSuffix(a.clipboard.Text, revealedText) {
			t.Fatalf("wrapped edge-scroll copy = %q, want suffix %q (newly revealed row %+v)", a.clipboard.Text, revealedText, afterBottom)
		}
	})
}

func TestCopyModeTerminalBidirectionalWordDragPreservesAnchorWord(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.draw()

	tab := a.terminalActive
	_ = attachRecordingBackend(t, a, tab)
	a.feedTerminalTab(tab, []byte("\x1b[2J\x1b[Halpha beta gamma delta\r\nsecond_line_word\r\n"))
	a.draw()
	a.key(altM())
	cr := a.terminalContentRect(a.activePanelPane())

	startWordDrag := func(x, y int) {
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		a.mouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
	}

	// 1. Double-click "gamma" (cols 11..15) and drag LEFT onto "beta" (cols 6..9):
	// must keep all of "gamma" and copy "beta gamma" (not "beta g").
	startWordDrag(cr.X+12, cr.Y)
	if got := extractTerminalSelection(tab); got != "gamma" {
		t.Fatalf("double-click selection = %q, want %q", got, "gamma")
	}
	a.mouse(tcell.NewEventMouse(cr.X+7, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+7, cr.Y, tcell.ButtonNone, tcell.ModNone))
	waitClipboard(t, a, "beta gamma")

	// 2. Direction reversals during a single word drag:
	// gamma -> left to alpha -> right back to gamma -> right to delta -> left back to beta.
	startWordDrag(cr.X+12, cr.Y)
	a.mouse(tcell.NewEventMouse(cr.X+2, cr.Y, tcell.Button1, tcell.ModNone))
	if got := extractTerminalSelection(tab); got != "alpha beta gamma" {
		t.Fatalf("drag left to alpha = %q, want %q", got, "alpha beta gamma")
	}
	a.mouse(tcell.NewEventMouse(cr.X+12, cr.Y, tcell.Button1, tcell.ModNone))
	if got := extractTerminalSelection(tab); got != "gamma" {
		t.Fatalf("reverse back to gamma = %q, want %q", got, "gamma")
	}
	a.mouse(tcell.NewEventMouse(cr.X+18, cr.Y, tcell.Button1, tcell.ModNone))
	if got := extractTerminalSelection(tab); got != "gamma delta" {
		t.Fatalf("reverse right to delta = %q, want %q", got, "gamma delta")
	}
	a.mouse(tcell.NewEventMouse(cr.X+7, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+7, cr.Y, tcell.ButtonNone, tcell.ModNone))
	waitClipboard(t, a, "beta gamma")

	// 3. Cross-line upward word drag preserves the entire anchor word on the lower row.
	startWordDrag(cr.X+3, cr.Y+1)
	if got := extractTerminalSelection(tab); got != "second_line_word" {
		t.Fatalf("row 1 double-click = %q, want %q", got, "second_line_word")
	}
	a.mouse(tcell.NewEventMouse(cr.X+12, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+12, cr.Y, tcell.ButtonNone, tcell.ModNone))
	waitClipboard(t, a, "gamma delta\nsecond_line_word")
}

func TestCopyModeEditorDoubleClickClippedOrOffscreenSkipsHiddenText(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.WordWrap = "off"
	a.draw()

	p := a.activeEditorPane()
	cr := a.editorContentRect(p)
	// Make line 0 length cr.W+7 so pressing End scrolls horizontally by exactly 8 columns.
	longLine := strings.Repeat("a", cr.W+7)
	a.view().Doc.Buffer = text.New(longLine + "\n1234567中\n1234567中ab\n")
	a.view().Set(0, false)
	a.draw()

	a.key(tcell.NewEventKey(tcell.KeyEnd, "", tcell.ModNone))
	a.draw()
	v := a.view()
	if v.Left != 8 {
		t.Fatalf("expected horizontal scroll v.Left == 8 after End on long line, got %d", v.Left)
	}
	cr = a.editorContentRect(p)
	if c0, _, _ := a.screen.Get(cr.X, cr.Y+1); c0 != " " {
		t.Fatalf("expected blank cell at row 1 dx=0 when wide char is clipped, got %q", c0)
	}
	r2c0, _, _ := a.screen.Get(cr.X, cr.Y+2)
	r2c1, _, _ := a.screen.Get(cr.X+1, cr.Y+2)
	r2c2, _, _ := a.screen.Get(cr.X+2, cr.Y+2)
	if r2c0 != " " || r2c1 != "a" || r2c2 != "b" {
		t.Fatalf("expected row 2 visible cells [\" \", \"a\", \"b\"], got [%q, %q, %q]", r2c0, r2c1, r2c2)
	}

	a.key(altM())
	clickN := func(n, x, y int) {
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		for range n {
			a.mouse(tcell.NewEventMouse(x, y, tcell.Button1, tcell.ModNone))
			a.mouse(tcell.NewEventMouse(x, y, tcell.ButtonNone, tcell.ModNone))
		}
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
	}

	// 1. Double-click clipped wide-char blank cell on row 1: must NOT copy "1234567中".
	clickN(2, cr.X, cr.Y+1)
	if editorHasNonEmptySelection(v) || a.clipboard.Text != "" {
		t.Fatalf("editor double-click on clipped blank cell selected/copied: hasSel=%v clip=%q", editorHasNonEmptySelection(v), a.clipboard.Text)
	}

	// 2. Double-click past end of row 1: must NOT select or copy.
	clickN(2, cr.X+3, cr.Y+1)
	if editorHasNonEmptySelection(v) || a.clipboard.Text != "" {
		t.Fatalf("editor double-click past line end selected/copied: hasSel=%v clip=%q", editorHasNonEmptySelection(v), a.clipboard.Text)
	}

	// 3. Triple-click completely clipped/offscreen row 1: must NOT copy off-screen text.
	clickN(3, cr.X, cr.Y+1)
	if editorHasNonEmptySelection(v) || a.clipboard.Text != "" {
		t.Fatalf("editor triple-click on fully offscreen row selected/copied: hasSel=%v clip=%q", editorHasNonEmptySelection(v), a.clipboard.Text)
	}

	// 4. Double-click clipped blank slot on row 2 (dx=0 before "ab"): must NOT copy.
	clickN(2, cr.X, cr.Y+2)
	if editorHasNonEmptySelection(v) || a.clipboard.Text != "" {
		t.Fatalf("editor double-click on row 2 clipped slot selected/copied: hasSel=%v clip=%q", editorHasNonEmptySelection(v), a.clipboard.Text)
	}

	// 5. Double-click visible 'a' on row 2 (dx=1): copies visible "ab" matching highlight.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	for range 2 {
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y+2, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y+2, tcell.ButtonNone, tcell.ModNone))
	}
	waitClipboard(t, a, "ab")

	// 6. Double-click blank area below EOF: must NOT select or copy last word.
	clickN(2, cr.X, cr.Y+5)
	if editorHasNonEmptySelection(v) || a.clipboard.Text != "" {
		t.Fatalf("editor double-click below EOF selected/copied: hasSel=%v clip=%q", editorHasNonEmptySelection(v), a.clipboard.Text)
	}
}

func TestCopyModeProblemsDragPreservedOnUnrelatedLSPDiagnosticsAndCancelledOnShift(t *testing.T) {
	a, _ := testApp(t)
	dir := a.root
	a.cfg.FilePath = ""
	mock := &mockLSPBackend{LocalBackend: workspace.NewLocalBackend()}
	a.ws = mock
	a.cfg.Servers["go"] = config.Server{Command: "mock-gopls"}

	beforePath := filepath.Join(dir, "00_before.go")
	aPath := filepath.Join(dir, "a.go")
	zPath := filepath.Join(dir, "z.go")
	for _, p := range []string{beforePath, aPath, zPath} {
		if err := os.WriteFile(p, []byte("package main\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	if err := a.open(aPath); err != nil {
		t.Fatalf("open %s: %v", aPath, err)
	}
	if err := a.open(zPath); err != nil {
		t.Fatalf("open %s: %v", zPath, err)
	}
	if err := a.open(beforePath); err != nil {
		t.Fatalf("open %s: %v", beforePath, err)
	}

	waitUpdates(t, a, func() bool {
		mock.mu.Lock()
		defer mock.mu.Unlock()
		return len(mock.conns) > 0 && a.clients["go"] != nil
	})
	mock.mu.Lock()
	srvConn := mock.conns[0]
	mock.mu.Unlock()

	publishDiag := func(path, msg string) {
		t.Helper()
		if err := srvConn.Notify(context.Background(), "textDocument/publishDiagnostics", lsp.Diagnostics{
			URI: lsp.URI(path),
			Diagnostics: []lsp.Diagnostic{{
				Severity: 1,
				Message:  msg,
				Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 4}},
			}},
		}); err != nil {
			t.Fatalf("notify publishDiagnostics(%s): %v", path, err)
		}
	}

	// Publish initial diagnostic on a.go (row 0).
	publishDiag(aPath, "first_a_problem")
	waitUpdates(t, a, func() bool { return len(a.problems()) == 1 })

	a.execute("view.problems")
	a.draw()
	a.key(altM())
	cr := a.problemsContentRect(a.activePanelPane())

	// 1. Start dragging row 0 (a.go) and keep mouse button held while LSP publishes
	// an unrelated diagnostic on z.go (sorts after a.go at row 1).
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(cr.X, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+14, cr.Y, tcell.Button1, tcell.ModNone))
	if a.drag != "surfaceSelect" || !a.copySel.Active || a.copySel.Kind != copyBoxProblems {
		t.Fatalf("expected active Problems drag before LSP update: drag=%q sel=%+v", a.drag, a.copySel)
	}
	wantCopied := a.extractSurfaceSelection(a.copySel)
	if wantCopied == "" {
		t.Fatal("expected non-empty dragged slice on a.go")
	}

	publishDiag(zPath, "later_z_problem")
	waitUpdates(t, a, func() bool { return len(a.problems()) == 2 })
	if a.drag != "surfaceSelect" || !a.copySel.Active {
		t.Fatalf("unrelated trailing LSP diagnostic cancelled Problems drag: drag=%q active=%v", a.drag, a.copySel.Active)
	}

	// Releasing mouse button must still auto-copy the dragged a.go selection.
	a.mouse(tcell.NewEventMouse(cr.X+14, cr.Y, tcell.ButtonNone, tcell.ModNone))
	waitClipboard(t, a, wantCopied)

	// 2. Start dragging row 0 (a.go) again, then publish a diagnostic on 00_before.go
	// that prepends before a.go (shifting row 0). This MUST cancel the drag.
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	a.mouse(tcell.NewEventMouse(cr.X, cr.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(cr.X+14, cr.Y, tcell.Button1, tcell.ModNone))
	if a.drag != "surfaceSelect" || !a.copySel.Active {
		t.Fatalf("expected active Problems drag before prepended LSP update: drag=%q active=%v", a.drag, a.copySel.Active)
	}

	publishDiag(beforePath, "prepended_problem")
	waitUpdates(t, a, func() bool {
		probs := a.problems()
		return len(probs) == 3 && strings.Contains(probs[0].Label, "00_before.go")
	})
	if a.drag == "surfaceSelect" || a.copySel.Active {
		t.Fatalf("prepended LSP diagnostic shifting row 0 did not cancel Problems drag: drag=%q active=%v", a.drag, a.copySel.Active)
	}
	a.mouse(tcell.NewEventMouse(cr.X+14, cr.Y, tcell.ButtonNone, tcell.ModNone))
	waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
	if a.clipboard.Text != "" {
		t.Fatalf("release after cancelled shifted Problems drag copied %q, want empty", a.clipboard.Text)
	}
}

func TestCopyModeEditorDragUsesVisibleGraphemeBounds(t *testing.T) {
	t.Run("WordDragLeftOntoWideCharTrailingCell", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		a.cfg.WordWrap = "off"
		a.view().Doc.Buffer = text.New("中+alpha\n")
		a.view().Set(0, false)
		a.draw()
		a.key(altM())

		p := a.activeEditorPane()
		cr := a.editorContentRect(p)
		v := a.view()

		// Double-click and hold "alpha" (cols 3..7), then drag LEFT onto the 2nd screen
		// cell of '中' (col 1): must copy "中+alpha" (not "+alpha").
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		a.mouse(tcell.NewEventMouse(cr.X+4, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+4, cr.Y, tcell.ButtonNone, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+4, cr.Y, tcell.Button1, tcell.ModNone))
		if got := editorNonEmptySelectedText(v); got != "alpha" {
			t.Fatalf("double-click selection = %q, want %q", got, "alpha")
		}
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.Button1, tcell.ModNone))
		if got := editorNonEmptySelectedText(v); got != "中+alpha" {
			t.Fatalf("word drag to 2nd cell of '中' = %q, want %q", got, "中+alpha")
		}
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.ButtonNone, tcell.ModNone))
		waitClipboard(t, a, "中+alpha")

		// Also verify reversing right from '中' back to '+' and "alpha".
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		a.mouse(tcell.NewEventMouse(cr.X+4, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+4, cr.Y, tcell.ButtonNone, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+4, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+1, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+2, cr.Y, tcell.Button1, tcell.ModNone))
		if got := editorNonEmptySelectedText(v); got != "+alpha" {
			t.Fatalf("word drag reversed to '+' = %q, want %q", got, "+alpha")
		}
		a.mouse(tcell.NewEventMouse(cr.X+4, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+4, cr.Y, tcell.ButtonNone, tcell.ModNone))
		waitClipboard(t, a, "alpha")
	})

	t.Run("CharDragClampsBeforeRightClippedWideCharButKeepsLastVisibleChar", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		a.cfg.WordWrap = "off"
		a.draw()

		p := a.activeEditorPane()
		cr := a.editorContentRect(p)
		row0Visible := strings.Repeat("a", cr.W-1)
		row0 := row0Visible + "中" // '中' starts at col cr.W-1 -> clipped, not rendered
		row1 := strings.Repeat("b", cr.W)
		row2 := strings.Repeat("c", cr.W-2) + "中" // '中' occupies cols cr.W-2..cr.W-1 -> rendered
		a.view().Doc.Buffer = text.New(row0 + "\n" + row1 + "\n" + row2 + "\n")
		a.view().Set(0, false)
		a.draw()
		cr = a.editorContentRect(p)

		if cell, _, _ := a.screen.Get(cr.X+cr.W-1, cr.Y); cell != " " {
			t.Fatalf("expected row 0 right-clipped slot to be blank, got %q", cell)
		}
		if cell, _, _ := a.screen.Get(cr.X+cr.W-1, cr.Y+1); cell != "b" {
			t.Fatalf("expected row 1 last visible cell to be %q, got %q", "b", cell)
		}
		if cell, _, _ := a.screen.Get(cr.X+cr.W-2, cr.Y+2); cell != "中" {
			t.Fatalf("expected row 2 last visible wide char to be %q, got %q", "中", cell)
		}

		a.key(altM())

		// Row 0: dragging past the right border must NOT copy the unrendered right-clipped '中'.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		dragMouse(a, cr.X, cr.Y, cr.X+cr.W+5, cr.Y)
		waitClipboard(t, a, row0Visible)

		// Row 1: dragging past the right border must still copy the last visible ASCII char 'b'.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		dragMouse(a, cr.X, cr.Y+1, cr.X+cr.W+5, cr.Y+1)
		waitClipboard(t, a, row1)

		// Row 2: dragging past the right border must still copy the last visible wide char '中'.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		dragMouse(a, cr.X, cr.Y+2, cr.X+cr.W+5, cr.Y+2)
		waitClipboard(t, a, row2)
	})

	t.Run("CharDragSkipsLeftClippedWideCharAndOffscreenRow", func(t *testing.T) {
		a, _ := testApp(t)
		a.cfg.FilePath = ""
		a.cfg.WordWrap = "off"
		a.draw()
		p := a.activeEditorPane()
		cr := a.editorContentRect(p)
		a.view().Doc.Buffer = text.New(strings.Repeat("x", cr.W+7) + "\n1234567中ab\n1234567中\n")
		a.view().Set(0, false)
		a.draw()
		a.key(tcell.NewEventKey(tcell.KeyEnd, "", tcell.ModNone))
		a.draw()
		if a.view().Left != 8 {
			t.Fatalf("expected v.Left == 8, got %d", a.view().Left)
		}
		cr = a.editorContentRect(p)
		a.key(altM())

		// Dragging from left-clipped blank slot dx=0 across "ab" must copy only "ab".
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		dragMouse(a, cr.X, cr.Y+1, cr.X+4, cr.Y+1)
		waitClipboard(t, a, "ab")

		// Dragging across completely offscreen/clipped row 2 must copy nothing.
		a.clipboard.SetInternal("")
		a.message = ""
		a.clickTime = time.Time{}
		dragMouse(a, cr.X, cr.Y+2, cr.X+4, cr.Y+2)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
		if editorHasNonEmptySelection(a.view()) || a.clipboard.Text != "" {
			t.Fatalf("drag on completely offscreen row selected/copied: hasSel=%v clip=%q", editorHasNonEmptySelection(a.view()), a.clipboard.Text)
		}
	})
}

func TestCopyModeProblemsTabAlignment(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	diagPath := filepath.Join(a.root, "a.go")
	if err := os.WriteFile(diagPath, []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", diagPath, err)
	}
	a.diagnostics[lsp.URI(diagPath)] = lsp.Diagnostics{
		URI: lsp.URI(diagPath),
		Diagnostics: []lsp.Diagnostic{
			{
				Severity: 1,
				Message:  "A\tBC",
				Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 1}},
			},
			{
				Severity: 2,
				Message:  "A\t中B",
				Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 1}},
			},
		},
	}

	a.execute("view.problems")
	a.draw()
	a.key(altM())
	cr := a.problemsContentRect(a.activePanelPane())

	// Locate "A BC" on row 0 as actually rendered on screen.
	findOnRow := func(y int, seq ...string) int {
		t.Helper()
		for dx := 0; dx+len(seq) <= cr.W; dx++ {
			ok := true
			for i, want := range seq {
				got, _, _ := a.screen.Get(cr.X+dx+i, y)
				if got != want {
					ok = false
					break
				}
			}
			if ok {
				return dx
			}
		}
		t.Fatalf("did not find rendered cells %v on row y=%d", seq, y)
		return -1
	}

	// 1. Row 0 renders "A\tBC" as "A BC" (single-cell tab). Dragging over "BC" must copy "BC".
	dxA := findOnRow(cr.Y, "A", " ", "B", "C")
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	dragMouse(a, cr.X+dxA+2, cr.Y, cr.X+dxA+3, cr.Y)
	waitClipboard(t, a, "BC")
	a.draw()
	_, stTab, _ := a.screen.Get(cr.X+dxA+1, cr.Y)
	_, stB, _ := a.screen.Get(cr.X+dxA+2, cr.Y)
	_, stC, _ := a.screen.Get(cr.X+dxA+3, cr.Y)
	if stTab.GetBackground() == a.colors.selection || stB.GetBackground() != a.colors.selection || stC.GetBackground() != a.colors.selection {
		t.Fatalf("Problems tab selection highlight misaligned: tab=%v B=%v C=%v", stTab.GetBackground(), stB.GetBackground(), stC.GetBackground())
	}

	// 2. Double-clicking 'B' after the tab must also copy "BC".
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	for range 2 {
		a.mouse(tcell.NewEventMouse(cr.X+dxA+2, cr.Y, tcell.Button1, tcell.ModNone))
		a.mouse(tcell.NewEventMouse(cr.X+dxA+2, cr.Y, tcell.ButtonNone, tcell.ModNone))
	}
	waitClipboard(t, a, "BC")

	// 3. Dragging across "A BC" preserves the original tab character ("A\tBC").
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	dragMouse(a, cr.X+dxA, cr.Y, cr.X+dxA+3, cr.Y)
	waitClipboard(t, a, "A\tBC")

	// 4. Row 1 ("A\t中B"): dragging over rendered "中B" copies "中B".
	dxW := findOnRow(cr.Y+1, "A", " ", "中")
	a.clipboard.SetInternal("")
	a.message = ""
	a.clickTime = time.Time{}
	dragMouse(a, cr.X+dxW+2, cr.Y+1, cr.X+dxW+4, cr.Y+1)
	waitClipboard(t, a, "中B")
}
