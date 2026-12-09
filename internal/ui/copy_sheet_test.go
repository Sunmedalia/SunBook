package ui

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"github.com/rivo/uniseg"
	"sunbook/internal/config"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/plugin"
	"sunbook/internal/terminal"
)

func altC() *tcell.EventKey { return tcell.NewEventKey(tcell.KeyRune, "c", tcell.ModAlt) }

func copySheetRowText(a *App, y int) string {
	w, _ := a.screen.Size()
	var b strings.Builder
	for x := 0; x < w; {
		ch, _, cw := a.screen.Get(x, y)
		if ch == "" {
			ch = " "
		}
		if cw < 1 {
			cw = 1
		}
		b.WriteString(ch)
		x += cw
	}
	return b.String()
}

func TestCopySheetMouseLifecycleAndReloadDoesNotReenable(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture":true,"tabSize":4}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg.FilePath = cfgPath
	rec := &mouseRecordingScreen{Screen: a.screen}
	a.screen = rec
	a.draw()

	// Enter Copy Mode and open Native Copy Sheet with sample content.
	a.key(altM())
	if !a.copyMode {
		t.Fatal("Alt+M did not enter Copy Mode")
	}
	a.clipboard.SetInternal("line one\nline two")
	a.key(tcell.NewEventKey(tcell.KeyRune, "n", tcell.ModNone))
	if a.copySheet == nil {
		t.Fatal("pressing n in Copy Mode did not open Native Copy Sheet")
	}
	if !a.cfg.MouseCapture {
		t.Fatal("opening Native Copy Sheet mutated a.cfg.MouseCapture")
	}
	if rec.disabled != 1 || rec.enabled != 0 {
		t.Fatalf("expected DisableMouse once without EnableMouse: enabled=%d disabled=%d", rec.enabled, rec.disabled)
	}
	cfgDisk, err := config.Load(cfgPath)
	if err != nil || !cfgDisk.MouseCapture {
		t.Fatalf("opening Native Copy Sheet altered persisted mouseCapture: capture=%v err=%v", cfgDisk.MouseCapture, err)
	}

	// Background config reload (including mouseCapture changes) must NOT re-enable mouse while sheet is open.
	a.applyReloadedConfig(config.Config{
		FilePath:            cfgPath,
		MouseCapture:        true,
		TabSize:             2,
		CopyModeNativeSheet: config.CopyModeNativeSheetUnconfirmed,
	}, false, true)
	if rec.enabled != 0 {
		t.Fatalf("config reload unexpectedly called EnableMouse while Copy Sheet was open (enabled=%d)", rec.enabled)
	}
	a.applyMouseCapture()
	if rec.enabled != 0 {
		t.Fatalf("applyMouseCapture unexpectedly enabled mouse while Copy Sheet was open (enabled=%d)", rec.enabled)
	}

	// Stale mouse events arriving while sheet is open must be ignored cleanly.
	prevClicks := a.mouseClicks
	a.mouse(tcell.NewEventMouse(5, 5, tcell.Button1, tcell.ModNone))
	if a.mouseClicks != prevClicks || a.lastButtons != 0 || a.drag != "" {
		t.Fatalf("mouse event was not ignored while Copy Sheet was open: clicks=%d buttons=%v drag=%q", a.mouseClicks, a.lastButtons, a.drag)
	}

	// Pressing 'b' closes the sheet, restores mouse reporting, and STAYS in Copy Mode.
	a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone))
	if a.copySheet != nil {
		t.Fatal("pressing b did not close Native Copy Sheet")
	}
	if !a.copyMode {
		t.Fatal("pressing b exited Copy Mode instead of returning to Copy Mode")
	}
	if rec.enabled != 1 {
		t.Fatalf("closing Native Copy Sheet did not restore EnableMouse: enabled=%d", rec.enabled)
	}

	// Pressing Backspace and Backspace2 (0x7f in xterm.js) also return to Copy Mode.
	for i, bsKey := range []tcell.Key{tcell.KeyBackspace, tcell.KeyBackspace2} {
		a.key(tcell.NewEventKey(tcell.KeyRune, "n", tcell.ModNone))
		if a.copySheet == nil {
			t.Fatalf("case %d: re-opening Native Copy Sheet via n failed", i)
		}
		before := rec.enabled
		a.key(tcell.NewEventKey(bsKey, "", tcell.ModNone))
		if a.copySheet != nil || !a.copyMode || rec.enabled != before+1 {
			t.Fatalf("case %d: Backspace did not return to Copy Mode cleanly: sheet=%v copyMode=%v enabled=%d", i, a.copySheet != nil, a.copyMode, rec.enabled)
		}
	}

	// Esc, Enter, q, Alt+C, and Alt+M all close the sheet AND exit Copy Mode when opened from Copy Mode.
	closeKeys := []*tcell.EventKey{
		tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone),
		tcell.NewEventKey(tcell.KeyRune, "q", tcell.ModNone),
		altC(),
		altM(),
	}
	for i, k := range closeKeys {
		if !a.copyMode {
			a.key(altM())
		}
		a.key(tcell.NewEventKey(tcell.KeyRune, "n", tcell.ModNone))
		if a.copySheet == nil {
			t.Fatalf("case %d: Copy Sheet did not open", i)
		}
		beforeEnabled := rec.enabled
		a.key(k)
		if a.copySheet != nil || a.copyMode {
			t.Fatalf("case %d: close key did not close sheet and exit Copy Mode: sheet=%v copyMode=%v", i, a.copySheet != nil, a.copyMode)
		}
		if rec.enabled != beforeEnabled+1 {
			t.Fatalf("case %d: close key did not re-enable mouse: %d -> %d", i, beforeEnabled, rec.enabled)
		}
	}

	// Alt+C outside Copy Mode opens Native Copy Sheet with ExitCopyOnClose=false and closes without entering Copy Mode.
	a.key(altC())
	if a.copySheet == nil || a.copySheet.ExitCopyOnClose {
		t.Fatalf("Alt+C outside Copy Mode: sheet=%v exitCopy=%v", a.copySheet != nil, a.copySheet != nil && a.copySheet.ExitCopyOnClose)
	}
	// Alt+Shift+M closes Native Copy Sheet and toggles global MouseCapture off.
	a.key(altShiftM())
	if a.copySheet != nil || a.cfg.MouseCapture {
		t.Fatalf("Alt+Shift+M did not dismiss Copy Sheet and turn MouseCapture off: sheet=%v capture=%v", a.copySheet != nil, a.cfg.MouseCapture)
	}
}

func TestCopySheetBorderlessRenderZeroWireRedrawScrollWrapAndResize(t *testing.T) {
	a, raw := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
	w, h := a.screen.Size()
	bodyH := a.copySheetBodyHeight(h)

	var lines []string
	lines = append(lines, "\tindented_token 中文测试 🚀")
	lines = append(lines, strings.Repeat("A", w+20)+"TAIL_MARKER")
	for i := 2; i < bodyH+10; i++ {
		lines = append(lines, "row_"+strings.Repeat("x", 4)+string(rune('A'+(i%26))))
	}
	content := strings.Join(lines, "\n") + "\n"

	if !a.openCopySheet(content, "Editor", true) {
		t.Fatal("openCopySheet returned false")
	}
	a.draw()

	// Row 0 starts strictly at X=0 with expanded 4-space tab and zero gutter/border/chrome.
	row0 := strings.TrimRight(copySheetRowText(a, 0), " ")
	if row0 != "    indented_token 中文测试 🚀" {
		t.Fatalf("row 0 = %q, want %q", row0, "    indented_token 中文测试 🚀")
	}
	// Row 1 wraps cleanly across row 1 and row 2 at X=0.
	row1 := strings.TrimRight(copySheetRowText(a, 1), " ")
	if len(row1) != w || strings.Trim(row1, "A") != "" {
		t.Fatalf("wrapped row 1 unexpected: len=%d text=%q", len(row1), row1)
	}
	row2 := strings.TrimRight(copySheetRowText(a, 2), " ")
	if row2 != strings.Repeat("A", 20)+"TAIL_MARKER" {
		t.Fatalf("wrapped continuation row 2 = %q, want %q", row2, strings.Repeat("A", 20)+"TAIL_MARKER")
	}
	// Footer row (h-1) shows static NATIVE COPY badge and metadata.
	footer := copySheetRowText(a, h-1)
	if !strings.Contains(footer, "NATIVE COPY") || !strings.Contains(footer, "Editor") || !strings.Contains(footer, "Wrap:On") {
		t.Fatalf("unexpected footer row: %q", footer)
	}

	// CRITICAL FOR WORKBENCH STABILITY: background redraws / notifications emit ZERO bytes on wire.
	raw.resetOutput()
	for range 5 {
		a.notify("background tick")
		a.draw()
	}
	if got := raw.output(); got != "" {
		t.Fatalf("background draw() while Native Copy Sheet was idle emitted %d wire bytes: %q", len(got), got)
	}

	// Vertical scroll keys advance Top and redraw cleanly.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone))
	a.draw()
	if a.copySheet.Top != 1 {
		t.Fatalf("Down did not scroll Top to 1, got %d", a.copySheet.Top)
	}
	a.key(tcell.NewEventKey(tcell.KeyPgDn, "", tcell.ModNone))
	a.draw()
	if a.copySheet.Top <= 1 {
		t.Fatalf("PgDn did not advance Top, got %d", a.copySheet.Top)
	}
	a.key(tcell.NewEventKey(tcell.KeyPgUp, "", tcell.ModNone))
	a.draw()
	if a.copySheet.Top != 0 {
		t.Fatalf("PgUp did not page back to 0, got %d", a.copySheet.Top)
	}
	// Legacy terminal uppercase 'G' (ModNone) jumps to bottom; lowercase 'g' returns to top.
	a.key(tcell.NewEventKey(tcell.KeyRune, "G", tcell.ModNone))
	a.draw()
	wantMaxTop := max(0, len(a.copySheet.VisualLines)-bodyH)
	if a.copySheet.Top != wantMaxTop {
		t.Fatalf("G Top = %d, want %d", a.copySheet.Top, wantMaxTop)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", tcell.ModNone))
	a.draw()
	if a.copySheet.Top != 0 {
		t.Fatalf("g did not return Top to 0, got %d", a.copySheet.Top)
	}

	// Toggle wrap off ('w') and pan horizontally with Right/Left.
	a.key(tcell.NewEventKey(tcell.KeyRune, "w", tcell.ModNone))
	a.draw()
	if a.copySheet.Wrap {
		t.Fatal("w did not toggle Wrap off")
	}
	a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModNone))
	a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModNone))
	a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModNone))
	a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModNone))
	a.draw()
	if a.copySheet.Left == 0 {
		t.Fatal("Right did not pan horizontally when Wrap is off")
	}
	pannedRow1 := strings.TrimRight(copySheetRowText(a, 1), " ")
	if !strings.Contains(pannedRow1, "TAIL_MARKER") {
		t.Fatalf("horizontal pan did not reveal TAIL_MARKER on row 1: %q", pannedRow1)
	}
	a.key(tcell.NewEventKey(tcell.KeyLeft, "", tcell.ModNone))
	a.draw()
	if a.copySheet.Left >= 32 {
		t.Fatalf("Left did not pan back, Left=%d", a.copySheet.Left)
	}

	// Resize re-clamps Top/Left on a mock terminal screen.
	simApp, sim := testApp(t)
	sim.SetSize(vt.Coord{X: 40, Y: 12})
	simApp.screen.Sync()
	simApp.openCopySheet(strings.Repeat("0123456789", 8)+"\nsecond\n", "Editor", false)
	simApp.draw()
	simApp.key(tcell.NewEventKey(tcell.KeyRune, "w", tcell.ModNone))
	simApp.draw()
	simApp.copySheet.Left = 35
	simApp.copySheet.Dirty = true
	simApp.draw()
	sim.SetSize(vt.Coord{X: 90, Y: 12})
	simApp.screen.Sync()
	simApp.draw()
	if simApp.copySheet.Left != 0 {
		t.Fatalf("resize to wider terminal did not clamp Left to 0, got %d", simApp.copySheet.Left)
	}
}

func TestCopySheetKeyAndPasteIsolation(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = terminal.DefaultShell()
	insertSource(a, "immutable editor text\n")
	a.showTerminal()
	a.draw()
	rec := attachRecordingBackend(t, a, a.terminalActive)
	a.focus = "terminal"

	if !a.openCopySheet("sheet content", "Terminal", false) {
		t.Fatal("openCopySheet failed")
	}
	beforeTerm := rec.String()
	beforeDoc := a.view().Doc.Buffer.String()

	// Ctrl+C, Ctrl+Shift+C, arbitrary typing, and bracketed paste must be safely swallowed.
	a.key(tcell.NewEventKey(tcell.KeyCtrlC, "", tcell.ModCtrl))
	a.key(tcell.NewEventKey(tcell.KeyRune, "C", tcell.ModCtrl|tcell.ModShift))
	a.key(tcell.NewEventKey(tcell.KeyRune, "x", tcell.ModNone))
	a.key(tcell.NewEventKey(tcell.KeyRune, "a", tcell.ModNone))
	a.key(tcell.NewEventKey(tcell.KeyDelete, "", tcell.ModNone))
	a.paste("pasted payload")

	if a.copySheet == nil {
		t.Fatal("Ctrl+C or arbitrary keys unexpectedly closed Native Copy Sheet")
	}
	if got := a.view().Doc.Buffer.String(); got != beforeDoc {
		t.Fatalf("editor buffer mutated while Native Copy Sheet was open: %q -> %q", beforeDoc, got)
	}
	if got := rec.String(); got != beforeTerm {
		t.Fatalf("terminal PTY received bytes while Native Copy Sheet was open: %q -> %q", beforeTerm, got)
	}
}

func TestCopySheetAutoOpenModesAndAllCopyModeSurfaces(t *testing.T) {
	setHeadlessWebSSHEnv := func(t *testing.T) {
		t.Helper()
		t.Setenv("PATH", t.TempDir())
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("SSH_CONNECTION", "10.0.0.1 54321 10.0.0.2 22")
		t.Setenv("SSH_TTY", "/dev/pts/0")
		t.Setenv("TMUX", "")
		t.Setenv("STY", "")
	}
	disableSystemClipboardOnWindows := func(a *App) {
		if runtime.GOOS == "windows" {
			// Native Win32 clipboard does not depend on PATH/DISPLAY; stub failure
			// so Windows CI exercises the same headless-SSH code path.
			a.clipboardWriteFn = func(string) bool { return false }
		}
	}

	t.Run("off mode stays closed and manual triggers open sheet", func(t *testing.T) {
		setHeadlessWebSSHEnv(t)
		a, _ := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
		disableSystemClipboardOnWindows(a)
		a.cfg.CopyModeNativeSheet = config.CopyModeNativeSheetOff
		insertSource(a, "manual_sheet_text\n")
		a.draw()

		a.key(altM())
		a.draw()
		if !strings.Contains(statusBarRowText(a), "SHEET") {
			t.Fatalf("status bar missing clickable SHEET badge in Copy Mode: %q", statusBarRowText(a))
		}
		p := a.activeEditorPane()
		r := a.editorContentRect(p)
		dragMouse(a, r.X, r.Y, r.X+len("manual_sheet_text"), r.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.message != "" })
		if a.copySheet != nil {
			t.Fatal("copyModeNativeSheet=off unexpectedly auto-opened Native Copy Sheet")
		}

		// Clicking status bar SHEET badge opens Native Copy Sheet with active selection.
		clickCommand(t, a, "view.copySheet")
		if a.copySheet == nil || a.copySheet.Raw != "manual_sheet_text" || a.copySheet.Source != "Editor" {
			t.Fatalf("SHEET badge did not open expected Copy Sheet: %+v", a.copySheet)
		}
		a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
		if a.copySheet != nil || a.copyMode {
			t.Fatalf("Esc did not close sheet and exit Copy Mode: sheet=%v copyMode=%v", a.copySheet != nil, a.copyMode)
		}
	})

	t.Run("unconfirmed mode auto-opens on unconfirmed web SSH across all 5 surfaces", func(t *testing.T) {
		setHeadlessWebSSHEnv(t)
		a, _ := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
		disableSystemClipboardOnWindows(a)
		a.cfg.CopyModeNativeSheet = config.CopyModeNativeSheetUnconfirmed

		// 1. Editor
		insertSource(a, "editor_surface_copy\n")
		a.draw()
		a.key(altM())
		edCR := a.editorContentRect(a.activeEditorPane())
		dragMouse(a, edCR.X, edCR.Y, edCR.X+len("editor_surface_copy"), edCR.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.copySheet != nil })
		if a.copySheet.Raw != "editor_surface_copy" || a.copySheet.Source != "Editor" || !a.copySheet.ExitCopyOnClose {
			t.Fatalf("Editor Copy Sheet = %+v", a.copySheet)
		}
		a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone)) // stay in Copy Mode

		// 2. Terminal
		a.cfg.Shell = terminal.DefaultShell()
		a.showTerminal()
		a.draw()
		attachRecordingBackend(t, a, a.terminalActive)
		a.feedTerminalTab(a.terminalActive, []byte("\x1b[2J\x1b[Hterm_surface_copy\r\n"))
		a.draw()
		termCR := a.panelRect
		a.clickTime = time.Time{}
		dragMouse(a, termCR.X, termCR.Y, termCR.X+len("term_surface_copy")-1, termCR.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.copySheet != nil })
		if a.copySheet.Raw != "term_surface_copy" || a.copySheet.Source != "Terminal" {
			t.Fatalf("Terminal Copy Sheet = %+v", a.copySheet)
		}
		a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone))

		// 3. Preview
		doc := a.view().Doc
		a.openPluginSplit(&pluginOutcome{
			doc:     doc,
			buffer:  doc.Buffer,
			version: doc.Buffer.Version,
			result: plugin.Result{
				Title:   "Preview",
				Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: "preview_surface_copy\n"},
			},
		})
		a.draw()
		waitUpdates(t, a, func() bool { return a.pluginPreview() != nil && len(a.pluginPreview().Rendered) > 0 })
		a.draw()
		prevCR := a.previewContentRect(a.pluginPreview())
		a.clickTime = time.Time{}
		dragMouse(a, prevCR.X, prevCR.Y, prevCR.X+len("preview_surface_copy")-1, prevCR.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.copySheet != nil })
		if a.copySheet.Raw != "preview_surface_copy" || a.copySheet.Source != "Preview" {
			t.Fatalf("Preview Copy Sheet = %+v", a.copySheet)
		}
		a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone))
		a.closePluginSplit()

		// 4. Git Diff (Old & New)
		pair := gitservice.Comparison{
			Path:     "diff.go",
			OldLabel: "HEAD",
			NewLabel: "Working",
			Old:      "diff_old_copy\n",
			New:      "diff_new_copy\n",
			Patch:    "@@ -1 +1 @@\n-diff_old_copy\n+diff_new_copy\n",
		}
		a.comparison = newGitComparison(pair)
		a.focus = "diff"
		a.draw()
		oldCR := a.diffContentRect(a.comparison, 0)
		a.clickTime = time.Time{}
		dragMouse(a, oldCR.X, oldCR.Y, oldCR.X+len("diff_old_copy")-1, oldCR.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.copySheet != nil })
		if a.copySheet.Raw != "diff_old_copy" || a.copySheet.Source != "Diff (Old)" {
			t.Fatalf("Diff Old Copy Sheet = %+v", a.copySheet)
		}
		a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone))

		newCR := a.diffContentRect(a.comparison, 1)
		a.clickTime = time.Time{}
		dragMouse(a, newCR.X, newCR.Y, newCR.X+len("diff_new_copy")-1, newCR.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.copySheet != nil })
		if a.copySheet.Raw != "diff_new_copy" || a.copySheet.Source != "Diff (New)" {
			t.Fatalf("Diff New Copy Sheet = %+v", a.copySheet)
		}
		a.key(tcell.NewEventKey(tcell.KeyRune, "b", tcell.ModNone))
		a.comparison = nil

		// 5. Problems
		targetPath := filepath.Join(a.root, "diag.go")
		_ = os.WriteFile(targetPath, []byte("package main\n"), 0600)
		a.diagnostics[lsp.URI(targetPath)] = lsp.Diagnostics{
			URI: lsp.URI(targetPath),
			Diagnostics: []lsp.Diagnostic{{
				Severity: 1,
				Message:  "problems_surface_copy",
				Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 5}},
			}},
		}
		a.execute("view.problems")
		a.draw()
		probPane := a.activePanelPane()
		probCR := a.problemsContentRect(probPane)
		a.clickTime = time.Time{}
		click(a, probCR.X+2, probCR.Y)
		click(a, probCR.X+2, probCR.Y)
		click(a, probCR.X+2, probCR.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.copySheet != nil })
		if !strings.Contains(a.copySheet.Raw, "problems_surface_copy") || a.copySheet.Source != "Problems" {
			t.Fatalf("Problems Copy Sheet = %+v", a.copySheet)
		}
	})

	t.Run("unconfirmed mode does NOT auto-open when DA1 confirms OSC 52", func(t *testing.T) {
		setHeadlessWebSSHEnv(t)
		a, _ := newWebSSHTestApp(t, "xterm-256color", "\x1b[?62;52c")
		disableSystemClipboardOnWindows(a)
		if !a.screen.HasClipboard() {
			t.Fatal("expected DA1 capability 52 to report HasClipboard() == true")
		}
		a.cfg.CopyModeNativeSheet = config.CopyModeNativeSheetUnconfirmed
		insertSource(a, "confirmed_osc52\n")
		a.draw()
		a.key(altM())
		r := a.editorContentRect(a.activeEditorPane())
		dragMouse(a, r.X, r.Y, r.X+len("confirmed_osc52"), r.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.message != "" })
		if a.copySheet != nil {
			t.Fatalf("unconfirmed mode unexpectedly auto-opened sheet on DA1-confirmed terminal (msg=%q)", a.message)
		}
	})

	t.Run("unconfirmed mode does NOT auto-open when local system clipboard succeeds", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			binDir := t.TempDir()
			for _, tool := range []string{"pbcopy", "wl-copy", "xclip", "xsel"} {
				p := filepath.Join(binDir, tool)
				if err := os.WriteFile(p, []byte("#!/bin/sh\ncat >/dev/null\nexit 0\n"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", binDir+":/bin:/usr/bin")
			t.Setenv("DISPLAY", ":0")
		}
		t.Setenv("SSH_CONNECTION", "")
		t.Setenv("SSH_TTY", "")
		t.Setenv("SSH_CLIENT", "")

		a, _ := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
		if runtime.GOOS == "windows" {
			a.clipboardWriteFn = func(string) bool { return true }
		}
		a.cfg.CopyModeNativeSheet = config.CopyModeNativeSheetUnconfirmed
		insertSource(a, "local_clipboard_ok\n")
		a.draw()
		a.key(altM())
		r := a.editorContentRect(a.activeEditorPane())
		dragMouse(a, r.X, r.Y, r.X+len("local_clipboard_ok"), r.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.message != "" })
		if a.copySheet != nil {
			t.Fatalf("unconfirmed mode unexpectedly auto-opened sheet when local clipboard succeeded (msg=%q)", a.message)
		}
	})

	t.Run("unconfirmed mode STILL auto-opens in SSH when remote host clipboard helper succeeds but OSC 52 is unconfirmed", func(t *testing.T) {
		capturedPath := filepath.Join(t.TempDir(), "remote_clip.txt")
		if runtime.GOOS != "windows" {
			binDir := t.TempDir()
			script := "#!/bin/sh\ncat > " + capturedPath + "\nexit 0\n"
			for _, tool := range []string{"pbcopy", "wl-copy", "xclip", "xsel"} {
				p := filepath.Join(binDir, tool)
				if err := os.WriteFile(p, []byte(script), 0755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", binDir+":/bin:/usr/bin")
			t.Setenv("DISPLAY", ":0")
		}
		t.Setenv("SSH_CONNECTION", "10.0.0.1 54321 10.0.0.2 22")
		t.Setenv("SSH_TTY", "/dev/pts/0")
		t.Setenv("TMUX", "")
		t.Setenv("STY", "")

		a, _ := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
		if runtime.GOOS == "windows" {
			a.clipboardWriteFn = func(s string) bool { return os.WriteFile(capturedPath, []byte(s), 0600) == nil }
		}
		a.cfg.CopyModeNativeSheet = config.CopyModeNativeSheetUnconfirmed
		insertSource(a, "ssh_remote_helper_ok\n")
		a.draw()
		a.key(altM())
		r := a.editorContentRect(a.activeEditorPane())
		dragMouse(a, r.X, r.Y, r.X+len("ssh_remote_helper_ok"), r.Y)
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 && a.copySheet != nil })

		// Confirm the remote host helper actually ran and succeeded.
		gotRemote, err := os.ReadFile(capturedPath)
		if err != nil || string(gotRemote) != "ssh_remote_helper_ok" {
			t.Fatalf("expected remote clipboard helper to capture copy, got %q err=%v", string(gotRemote), err)
		}
		// Even though remote helper returned 0, client OSC 52 was unconfirmed,
		// so status must not claim confirmed "Copied" and Copy Sheet must auto-open.
		if wantMsg := "Sent to terminal clipboard (unconfirmed) · alt+shift+m for native copy"; a.message != wantMsg {
			t.Fatalf("message = %q, want %q", a.message, wantMsg)
		}
		if a.copySheet == nil || a.copySheet.Raw != "ssh_remote_helper_ok" || a.copySheet.Source != "Editor" {
			t.Fatalf("expected Native Copy Sheet to auto-open on SSH with unconfirmed OSC 52: %+v", a.copySheet)
		}

		// Contrast: in SSH with DA1-confirmed OSC 52 + succeeding remote helper,
		// client clipboard IS confirmed so Copy Sheet stays closed.
		a2, _ := newWebSSHTestApp(t, "xterm-256color", "\x1b[?62;52c")
		if runtime.GOOS == "windows" {
			a2.clipboardWriteFn = func(s string) bool { return os.WriteFile(capturedPath, []byte(s), 0600) == nil }
		}
		a2.cfg.CopyModeNativeSheet = config.CopyModeNativeSheetUnconfirmed
		insertSource(a2, "ssh_confirmed_osc52\n")
		a2.draw()
		a2.key(altM())
		r2 := a2.editorContentRect(a2.activeEditorPane())
		dragMouse(a2, r2.X, r2.Y, r2.X+len("ssh_confirmed_osc52"), r2.Y)
		waitUpdates(t, a2, func() bool { return len(a2.clipboardJobs) == 0 && a2.message != "" })
		if a2.copySheet != nil {
			t.Fatalf("unexpected Copy Sheet auto-open when DA1 confirmed OSC 52 (msg=%q)", a2.message)
		}
		if a2.message != "Copied (terminal clipboard)" {
			t.Fatalf("confirmed SSH OSC 52 message = %q, want %q", a2.message, "Copied (terminal clipboard)")
		}
	})

	t.Run("unconfirmed mode cancels auto-open if Copy Mode exited before write finishes", func(t *testing.T) {
		setHeadlessWebSSHEnv(t)
		a, _ := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
		disableSystemClipboardOnWindows(a)
		a.cfg.CopyModeNativeSheet = config.CopyModeNativeSheetUnconfirmed
		insertSource(a, "stale_async_copy\n")
		a.draw()
		a.key(altM())
		r := a.editorContentRect(a.activeEditorPane())
		dragMouse(a, r.X, r.Y, r.X+len("stale_async_copy"), r.Y)
		// Immediately exit Copy Mode before async clipboard job posts back.
		a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
		if a.copySheet != nil {
			t.Fatal("stale async clipboard write unexpectedly opened Copy Sheet after exiting Copy Mode")
		}
	})

	t.Run("always mode opens immediately on drag release even with confirmed OSC 52", func(t *testing.T) {
		setHeadlessWebSSHEnv(t)
		a, _ := newWebSSHTestApp(t, "xterm-256color", "\x1b[?62;52c")
		disableSystemClipboardOnWindows(a)
		a.cfg.CopyModeNativeSheet = config.CopyModeNativeSheetAlways
		insertSource(a, "always_immediate\n")
		a.draw()
		a.key(altM())
		r := a.editorContentRect(a.activeEditorPane())
		dragMouse(a, r.X, r.Y, r.X+len("always_immediate"), r.Y)
		if a.copySheet == nil || a.copySheet.Raw != "always_immediate" {
			t.Fatalf("always mode did not immediately open Copy Sheet synchronously: %+v", a.copySheet)
		}
		waitUpdates(t, a, func() bool { return len(a.clipboardJobs) == 0 })
	})
}

func TestCopySheetDaemonDetachAndTakeoverClearsSheet(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.attached = true
	a.detachedScreen = newDetachedScreen(80, 24)
	a.openCopySheet("secret snippet", "Editor", true)
	if a.copySheet == nil {
		t.Fatal("expected Copy Sheet to be open")
	}
	prevSeq := a.copySheetAutoSeq

	a.releaseAttachedScreen("detach", "", 0, false)
	if a.copySheet != nil {
		t.Fatal("releaseAttachedScreen did not clear a.copySheet")
	}
	if a.copySheetAutoSeq == prevSeq {
		t.Fatal("releaseAttachedScreen did not bump copySheetAutoSeq")
	}

	// Attaching a new client enables mouse cleanly and has no stale sheet.
	nextTerm := vt.NewMockTerm(vt.MockOptSize{X: 100, Y: 30})
	nextScr, err := tcell.NewTerminfoScreenFromTty(nextTerm)
	if err != nil {
		t.Fatal(err)
	}
	if err := nextScr.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nextScr.Fini)
	rec := &mouseRecordingScreen{Screen: nextScr}
	a.attachClient(AttachEvent{Screen: rec})
	if a.copySheet != nil {
		t.Fatal("attachClient retained stale Copy Sheet")
	}
	if rec.enabled == 0 {
		t.Fatal("attachClient did not enable mouse on newly attached client")
	}
}

func TestCopySheetSettingsPickerPersistenceAndHotReload(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"tabSize":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg.FilePath = cfgPath

	a.settings()
	if !a.settingsTabActive() {
		t.Fatal("expected Settings tab to be active")
	}
	mouseIdx, sheetIdx := -1, -1
	for i, it := range a.settingsTab.AllEntries {
		if it.Label == "Mouse Capture" {
			mouseIdx = i
		}
		if it.Label == "Copy Mode Native Sheet…" {
			sheetIdx = i
		}
	}
	if mouseIdx < 0 || sheetIdx != mouseIdx+1 {
		t.Fatalf("Copy Mode Native Sheet… should appear directly below Mouse Capture: mouseIdx=%d sheetIdx=%d", mouseIdx, sheetIdx)
	}

	// Open picker via Enter and choose "Unconfirmed (Recommended for Web SSH)".
	a.settingsTab.Selected = sheetIdx
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.modal == nil || a.modal.Title != "Copy Mode Native Sheet" {
		t.Fatalf("expected Copy Mode Native Sheet modal, got %+v", a.modal)
	}
	a.modal.Selected = 1
	a.modalAccept()
	if a.cfg.CopyModeNativeSheet != config.CopyModeNativeSheetUnconfirmed {
		t.Fatalf("CopyModeNativeSheet = %q, want %q", a.cfg.CopyModeNativeSheet, config.CopyModeNativeSheetUnconfirmed)
	}
	diskCfg, err := config.Load(cfgPath)
	if err != nil || diskCfg.CopyModeNativeSheet != config.CopyModeNativeSheetUnconfirmed || diskCfg.TabSize != 2 {
		t.Fatalf("persisted config = %+v, err=%v", diskCfg, err)
	}

	// External edit to config.json hot-reloads and updates open Settings tab in place.
	a.settings()
	if err := os.WriteFile(cfgPath, []byte(`{"tabSize":2,"copyModeNativeSheet":"always"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if !a.reloadConfigFromDisk(true, false) {
		t.Fatal("reloadConfigFromDisk did not detect copyModeNativeSheet change")
	}
	if a.cfg.CopyModeNativeSheet != config.CopyModeNativeSheetAlways {
		t.Fatalf("hot-reloaded CopyModeNativeSheet = %q, want always", a.cfg.CopyModeNativeSheet)
	}
	foundUpdated := false
	for _, it := range a.settingsTab.AllEntries {
		if it.Label == "Copy Mode Native Sheet…" && strings.HasPrefix(it.Detail, "Always") {
			foundUpdated = true
		}
	}
	if !foundUpdated {
		t.Fatalf("open Settings tab detail did not hot-refresh: %+v", a.settingsTab.AllEntries)
	}
}

func TestCopySheetAltCDoesNotStealTerminalFindCaseToggle(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = ""
	a.cfg.Shell = terminal.DefaultShell()
	a.showTerminal()
	a.draw()
	attachRecordingBackend(t, a, a.terminalActive)
	a.feedTerminalTab(a.terminalActive, []byte("\x1b[2J\x1b[HAlpha token\r\nalpha token\r\n"))
	a.draw()

	// Seed internal clipboard so Alt+C would open Native Copy Sheet if stolen.
	a.clipboard.SetInternal("copied snippet")
	a.execute("terminal.find")
	if a.termFind == nil {
		t.Fatal("Terminal Find overlay did not open")
	}
	for _, r := range "alpha" {
		a.key(tcell.NewEventKey(tcell.KeyRune, string(r), tcell.ModNone))
	}
	if a.termFind.CaseSensitive || len(a.termFind.Matches) != 2 {
		t.Fatalf("initial Terminal Find state: case=%v matches=%d, want false/2", a.termFind.CaseSensitive, len(a.termFind.Matches))
	}

	// Alt+C while Terminal Find is active must toggle case sensitivity, not open Copy Sheet.
	a.key(altC())
	if a.copySheet != nil {
		t.Fatal("Alt+C opened Native Copy Sheet while Terminal Find overlay was active")
	}
	if !a.termFind.CaseSensitive || len(a.termFind.Matches) != 1 {
		t.Fatalf("Alt+C did not toggle Terminal Find case sensitivity: case=%v matches=%d", a.termFind.CaseSensitive, len(a.termFind.Matches))
	}

	// Closing Terminal Find restores Alt+C for opening Native Copy Sheet.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
	if a.termFind != nil {
		t.Fatal("Esc did not close Terminal Find")
	}
	a.key(altC())
	if a.copySheet == nil || a.copySheet.Raw != "copied snippet" {
		t.Fatalf("Alt+C after closing Terminal Find did not open Copy Sheet: %+v", a.copySheet)
	}

	// While Copy Sheet is open, Alt+C still closes it cleanly.
	a.key(altC())
	if a.copySheet != nil {
		t.Fatal("Alt+C did not close open Native Copy Sheet")
	}
}

type xtermWidthMode uint8

const (
	xtermWidthUnicode15 xtermWidthMode = iota
	// xtermWidthUnicode6 models xterm.js 5.5.0's default UnicodeV6 table
	// (no addon-unicode11): codepoint-by-codepoint, SMP emoji width 1, ZWJ
	// and combining marks width 0 (attaching to previous cell without joining).
	xtermWidthUnicode6
	// xtermWidthUnicode11Unjoined models terminals that assign width 2 to SMP
	// emoji codepoints without joining multi-codepoint ZWJ clusters.
	xtermWidthUnicode11Unjoined
)

type xtermRow struct {
	cells     []string
	widths    []int
	isWrapped bool
}

// xtermSelectionEmulator models xterm.js InputHandler.print + DECAWM (?7h/?7l)
// + DECSTBM (top;bottom r) + SelectionService line joining across Unicode 6,
// unjoined Unicode 11, and Unicode 15 width tables.
type xtermSelectionEmulator struct {
	w, h         int
	rows         []xtermRow
	cx, cy       int
	scrollTop    int
	scrollBottom int
	lastX, lastY int
	hasLast      bool
	autoWrap     bool
	wrapNext     bool
	widthMode    xtermWidthMode
}

func newXtermSelectionEmulator(w, h int) *xtermSelectionEmulator {
	return newXtermSelectionEmulatorWithMode(w, h, xtermWidthUnicode15)
}

func newXtermSelectionEmulatorWithMode(w, h int, mode xtermWidthMode) *xtermSelectionEmulator {
	em := &xtermSelectionEmulator{
		w:            w,
		h:            h,
		scrollTop:    0,
		scrollBottom: max(0, h-1),
		widthMode:    mode,
	}
	em.clearAll()
	return em
}

func (em *xtermSelectionEmulator) clearRow(y int) {
	em.rows[y] = xtermRow{
		cells:  make([]string, em.w),
		widths: make([]int, em.w),
	}
}

func (em *xtermSelectionEmulator) clearAll() {
	em.rows = make([]xtermRow, em.h)
	for y := range em.h {
		em.clearRow(y)
	}
	em.wrapNext = false
	em.hasLast = false
}

func (em *xtermSelectionEmulator) lineFeed() {
	if em.cy == em.scrollBottom {
		for y := em.scrollTop; y < em.scrollBottom; y++ {
			em.rows[y] = em.rows[y+1]
		}
		em.clearRow(em.scrollBottom)
	} else if em.cy+1 < em.h {
		em.cy++
	}
	em.wrapNext = false
	em.hasLast = false
}

func (em *xtermSelectionEmulator) feed(s string) {
	i := 0
	for i < len(s) {
		if s[i] == 0x1b && i+1 < len(s) {
			switch s[i+1] {
			case '[': // CSI
				j := i + 2
				for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
					j++
				}
				if j < len(s) {
					em.handleCSI(s[i+2:j], s[j])
					i = j + 1
					continue
				}
			case ']', 'P': // OSC / DCS
				j := i + 2
				for j < len(s) {
					if s[j] == 0x07 {
						j++
						break
					}
					if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
						j += 2
						break
					}
					j++
				}
				i = j
				continue
			}
			i += 2
			continue
		}
		if s[i] == '\r' {
			em.cx = 0
			em.wrapNext = false
			em.hasLast = false
			i++
			continue
		}
		if s[i] == '\n' {
			em.lineFeed()
			i++
			continue
		}
		if em.widthMode == xtermWidthUnicode15 {
			cluster, rest, boundaries, _ := uniseg.StepString(s[i:], -1)
			i = len(s) - len(rest)
			gw := max(1, boundaries>>uniseg.ShiftWidth)
			em.printCell(cluster, gw)
			continue
		}
		// Codepoint-by-codepoint printing matching xterm.js UnicodeV6 / unjoined Unicode11.
		// Consume until the next control/escape byte so runes decode cleanly.
		j := i
		for j < len(s) && s[j] != 0x1b && s[j] != '\r' && s[j] != '\n' {
			j++
		}
		for _, r := range s[i:j] {
			em.printRuneUnjoined(r)
		}
		i = j
	}
}

func (em *xtermSelectionEmulator) printRuneUnjoined(r rune) {
	if r == '\u200d' || r == '\ufe0e' || r == '\ufe0f' || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
		if em.hasLast {
			em.rows[em.lastY].cells[em.lastX] += string(r)
		}
		return
	}
	gw := 1
	switch em.widthMode {
	case xtermWidthUnicode6:
		// In xterm.js 5.5.0 UnicodeV6, SMP emoji (U+1F000..U+1FFFF) have width 1,
		// while East Asian Wide / Fullwidth CJK characters have width 2.
		if r >= 0x1f000 && r <= 0x1ffff {
			gw = 1
		} else if w := uniseg.StringWidth(string(r)); w > 1 {
			gw = w
		}
	case xtermWidthUnicode11Unjoined:
		if w := uniseg.StringWidth(string(r)); w > 1 {
			gw = w
		}
	}
	em.printCell(string(r), gw)
}

func (em *xtermSelectionEmulator) handleCSI(params string, final byte) {
	switch final {
	case 'h', 'l':
		if params == "?7" {
			em.autoWrap = final == 'h'
			em.wrapNext = false
		}
	case 'J':
		if params == "" || params == "2" {
			em.clearAll()
		}
	case 'K':
		if params == "2" {
			em.clearRow(em.cy)
			em.wrapNext = false
			em.hasLast = false
		}
	case 'r': // DECSTBM
		top, bottom := 1, em.h
		if params != "" {
			parts := strings.Split(params, ";")
			if len(parts) >= 1 && parts[0] != "" {
				if v, err := strconv.Atoi(parts[0]); err == nil && v > 0 {
					top = v
				}
			}
			if len(parts) >= 2 && parts[1] != "" {
				if v, err := strconv.Atoi(parts[1]); err == nil && v > 0 {
					bottom = v
				}
			}
		}
		top = max(1, min(em.h, top))
		bottom = max(1, min(em.h, bottom))
		if top < bottom {
			em.scrollTop = top - 1
			em.scrollBottom = bottom - 1
			em.cx = 0
			em.cy = 0
			em.wrapNext = false
			em.hasLast = false
		}
	case 'H', 'f':
		row, col := 1, 1
		if params != "" {
			parts := strings.Split(params, ";")
			if len(parts) >= 1 && parts[0] != "" {
				if v, err := strconv.Atoi(parts[0]); err == nil && v > 0 {
					row = v
				}
			}
			if len(parts) >= 2 && parts[1] != "" {
				if v, err := strconv.Atoi(parts[1]); err == nil && v > 0 {
					col = v
				}
			}
		}
		em.cy = max(0, min(em.h-1, row-1))
		em.cx = max(0, min(em.w-1, col-1))
		em.wrapNext = false
		em.hasLast = false
	}
}

func (em *xtermSelectionEmulator) printCell(cluster string, gw int) {
	if em.autoWrap {
		if em.wrapNext || em.cx+gw > em.w {
			em.lineFeed()
			em.cx = 0
			em.rows[em.cy].isWrapped = true
		}
	} else if em.cx+gw > em.w {
		em.cx = max(0, em.w-gw)
	}
	if em.cx < em.w {
		em.rows[em.cy].cells[em.cx] = cluster
		em.rows[em.cy].widths[em.cx] = gw
		em.lastX, em.lastY, em.hasLast = em.cx, em.cy, true
		if gw == 2 && em.cx+1 < em.w {
			em.rows[em.cy].cells[em.cx+1] = ""
			em.rows[em.cy].widths[em.cx+1] = 0
		}
	}
	if em.cx+gw >= em.w {
		em.cx = em.w - 1
		if em.autoWrap {
			em.wrapNext = true
		}
	} else {
		em.cx += gw
	}
}

func (em *xtermSelectionEmulator) selectRows(startRow, endRow int) string {
	var out strings.Builder
	for r := startRow; r <= endRow && r < em.h; r++ {
		if r > startRow && !em.rows[r].isWrapped {
			out.WriteByte('\n')
		}
		trimRight := r == endRow || (r+1 < em.h && !em.rows[r+1].isWrapped)
		last := em.w - 1
		for last >= 0 {
			if em.rows[r].widths[last] == 0 {
				last--
				continue
			}
			if trimRight && em.rows[r].cells[last] == " " {
				last--
				continue
			}
			break
		}
		for c := 0; c <= last; c++ {
			if em.rows[r].widths[c] > 0 {
				out.WriteString(em.rows[r].cells[c])
			}
		}
	}
	return out.String()
}

func (em *xtermSelectionEmulator) lastNonEmptyBodyRow() int {
	for r := em.h - 2; r >= 0; r-- {
		for c := 0; c < em.w; c++ {
			if em.rows[r].widths[c] > 0 {
				return r
			}
		}
	}
	return -1
}

func TestCopySheetSoftWrapPreservesLongLinesInXtermSelection(t *testing.T) {
	a, raw := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
	w, h := a.screen.Size() // 110x32

	longCmd := "curl -sSL https://example.com/api/v2/deployments/" + strings.Repeat("segment-", 22) + "final?token=abc123 | jq '.items[]'"
	spaceWrap := strings.Repeat("x", w-3) + "     after_spaces_across_margin"
	wideMargin := strings.Repeat("z", w-1) + "中文跨边界测试"
	headLines := []string{
		longCmd,
		spaceWrap,
		wideMargin,
		"",
		"short_final_line",
	}
	originalHead := strings.Join(headLines, "\n")
	allLines := append([]string(nil), headLines...)
	for i := range h {
		allLines = append(allLines, "pad_line_"+strconv.Itoa(i))
	}
	original := strings.Join(allLines, "\n")

	raw.resetOutput()
	if !a.openCopySheet(original+"\n", "Terminal", true) {
		t.Fatal("openCopySheet failed")
	}
	a.draw()

	wire := raw.output()
	em := newXtermSelectionEmulator(w, h)
	em.feed(wire)

	// DECAWM must be restored to disabled at frame end so tcell's assumptions stay intact.
	if em.autoWrap {
		t.Fatal("Native Copy Sheet frame left DECAWM (?7h) enabled")
	}
	// Continuation rows for longCmd (row 1, row 2), spaceWrap, and wideMargin must be isWrapped=true.
	if em.rows[0].isWrapped || !em.rows[1].isWrapped || !em.rows[2].isWrapped {
		t.Fatalf("expected longCmd rows 0/1/2 isWrapped=false/true/true, got %v/%v/%v", em.rows[0].isWrapped, em.rows[1].isWrapped, em.rows[2].isWrapped)
	}
	// Reconstructing browser selection across the head block (rows 0..8) must match originalHead bit-for-bit.
	// Row layout: longCmd (3 rows: 0,1,2), spaceWrap (2 rows: 3,4), wideMargin (2 rows: 5,6), "" (row 7), short_final_line (row 8).
	headEndRow := 8
	gotSelected := em.selectRows(0, headEndRow)
	if gotSelected != originalHead {
		t.Fatalf("xterm.js selection mismatch:\ngot:  %q\nwant: %q", gotSelected, originalHead)
	}

	// Scrolling down into the middle of longCmd (Top=1) must still soft-wrap row 0 -> row 1.
	raw.resetOutput()
	a.key(tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone))
	a.draw()
	if a.copySheet.Top != 1 {
		t.Fatalf("Down did not scroll Copy Sheet to Top=1, got %d", a.copySheet.Top)
	}
	emScrolled := newXtermSelectionEmulator(w, h)
	emScrolled.feed(raw.output())
	if emScrolled.rows[0].isWrapped || !emScrolled.rows[1].isWrapped {
		t.Fatalf("scrolled mid-line continuation expected row 0/1 isWrapped=false/true, got %v/%v", emScrolled.rows[0].isWrapped, emScrolled.rows[1].isWrapped)
	}
	wantScrolled := strings.Join([]string{
		a.copySheet.VisualLines[1].Text + a.copySheet.VisualLines[2].Text,
		spaceWrap,
		wideMargin,
		"",
		"short_final_line",
	}, "\n")
	gotScrolled := emScrolled.selectRows(0, headEndRow-1)
	if gotScrolled != wantScrolled {
		t.Fatalf("scrolled xterm.js selection mismatch:\ngot:  %q\nwant: %q", gotScrolled, wantScrolled)
	}

	// C1 escape sequences (e.g. 8-bit CSI 0x9b) must be sanitized and never emitted raw to TTY.
	raw.resetOutput()
	a.openCopySheet("safe\u009b2Jtext", "Editor", false)
	a.draw()
	if strings.Contains(raw.output(), "\u009b") {
		t.Fatal("C1 control character leaked unescaped into Native Copy Sheet TTY output")
	}

	// Closing Copy Sheet schedules Sync() on the next workbench draw() so tcell repaints cleanly.
	a.closeCopySheet(true)
	if !a.copySheetNeedSync {
		t.Fatal("closeCopySheet did not set copySheetNeedSync")
	}
	a.draw()
	if a.copySheetNeedSync {
		t.Fatal("workbench draw() did not flush copySheetNeedSync")
	}
}

func TestCopySheetRelativeFlowHandlesXtermUnicodeWidthMismatch(t *testing.T) {
	a, raw := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
	w, h := a.screen.Size() // 110x32

	modes := []struct {
		name string
		mode xtermWidthMode
	}{
		{"xterm.js-Unicode6", xtermWidthUnicode6},
		{"Unicode11-Unjoined", xtermWidthUnicode11Unjoined},
		{"Unicode15-Joined", xtermWidthUnicode15},
	}

	// Case 1: 58 rockets + short text + "\nSECOND".
	// In xterm.js 5.5.0 Unicode 6, 58 rockets + short text fit on 1 row (width 1 each),
	// whereas uniseg predicts 2 rows. Relative CR+LF must place SECOND immediately on row 1
	// with zero blank gap between lines.
	rocketsOriginal := strings.Repeat("🚀", 58) + " tail\nSECOND"
	raw.resetOutput()
	if !a.openCopySheet(rocketsOriginal+"\n", "Editor", true) {
		t.Fatal("openCopySheet(rockets) failed")
	}
	a.draw()
	rocketsWire := raw.output()
	for _, tc := range modes {
		em := newXtermSelectionEmulatorWithMode(w, h, tc.mode)
		em.feed(rocketsWire)
		if em.autoWrap || em.scrollTop != 0 || em.scrollBottom != h-1 {
			t.Fatalf("%s rockets: terminal state not restored: autoWrap=%v margins=%d..%d", tc.name, em.autoWrap, em.scrollTop, em.scrollBottom)
		}
		lastRow := em.lastNonEmptyBodyRow()
		if tc.mode == xtermWidthUnicode6 && lastRow != 1 {
			t.Fatalf("%s rockets: expected SECOND on row 1 with no blank row, got lastRow=%d", tc.name, lastRow)
		}
		if got := em.selectRows(0, lastRow); got != rocketsOriginal {
			t.Fatalf("%s rockets selection mismatch:\ngot:  %q\nwant: %q", tc.name, got, rocketsOriginal)
		}
		if footer := em.selectRows(h-1, h-1); !strings.Contains(footer, "NATIVE COPY") {
			t.Fatalf("%s rockets footer corrupted: %q", tc.name, footer)
		}
	}

	// Case 2: 58 family ZWJ emojis + short text + "\nSECOND".
	// In xterm.js 5.5.0 Unicode 6, each family emoji renders as 4 width-1 cells (232+5 cols -> 3 rows),
	// whereas uniseg predicts 2 rows. Relative CR+LF must place SECOND on row 3 without overwriting row 2.
	zwjOriginal := strings.Repeat("👨‍👩‍👧‍👦", 58) + " tail\nSECOND"
	raw.resetOutput()
	if !a.openCopySheet(zwjOriginal+"\n", "Editor", true) {
		t.Fatal("openCopySheet(zwj) failed")
	}
	a.draw()
	zwjWire := raw.output()
	for _, tc := range modes {
		em := newXtermSelectionEmulatorWithMode(w, h, tc.mode)
		em.feed(zwjWire)
		if em.autoWrap || em.scrollTop != 0 || em.scrollBottom != h-1 {
			t.Fatalf("%s zwj: terminal state not restored: autoWrap=%v margins=%d..%d", tc.name, em.autoWrap, em.scrollTop, em.scrollBottom)
		}
		lastRow := em.lastNonEmptyBodyRow()
		if tc.mode == xtermWidthUnicode6 {
			if lastRow != 3 || !em.rows[1].isWrapped || !em.rows[2].isWrapped || em.rows[3].isWrapped {
				t.Fatalf("%s zwj: expected rows 0..2 wrapped and SECOND on row 3, got lastRow=%d wrapped=[%v,%v,%v,%v]",
					tc.name, lastRow, em.rows[0].isWrapped, em.rows[1].isWrapped, em.rows[2].isWrapped, em.rows[3].isWrapped)
			}
		}
		if got := em.selectRows(0, lastRow); got != zwjOriginal {
			t.Fatalf("%s zwj selection mismatch:\ngot:  %q\nwant: %q", tc.name, got, zwjOriginal)
		}
		if footer := em.selectRows(h-1, h-1); !strings.Contains(footer, "NATIVE COPY") {
			t.Fatalf("%s zwj footer corrupted: %q", tc.name, footer)
		}
	}

	// Case 3: Exact-width line (len == w) followed by "\nSECOND" must not insert a blank row.
	exactOriginal := strings.Repeat("A", w) + "\nSECOND"
	raw.resetOutput()
	a.openCopySheet(exactOriginal+"\n", "Editor", true)
	a.draw()
	emExact := newXtermSelectionEmulatorWithMode(w, h, xtermWidthUnicode6)
	emExact.feed(raw.output())
	if emExact.lastNonEmptyBodyRow() != 1 || emExact.rows[1].isWrapped {
		t.Fatalf("exact-width line: expected SECOND on row 1 with isWrapped=false, got lastRow=%d isWrapped=%v", emExact.lastNonEmptyBodyRow(), emExact.rows[1].isWrapped)
	}
	if got := emExact.selectRows(0, 1); got != exactOriginal {
		t.Fatalf("exact-width selection mismatch:\ngot:  %q\nwant: %q", got, exactOriginal)
	}

	// Case 4: Many ZWJ lines exceeding viewport height must keep line 0 on row 0
	// (no scroll-off-top) and keep the footer intact on row h-1 under all width modes.
	var many []string
	for i := range 20 {
		many = append(many, "LINE"+strconv.Itoa(i)+"_"+strings.Repeat("👨‍👩‍👧‍👦", 58))
	}
	raw.resetOutput()
	a.openCopySheet(strings.Join(many, "\n")+"\n", "Terminal", true)
	a.draw()
	manyWire := raw.output()
	for _, tc := range modes {
		em := newXtermSelectionEmulatorWithMode(w, h, tc.mode)
		em.feed(manyWire)
		if !strings.HasPrefix(em.selectRows(0, 0), "LINE0_") {
			t.Fatalf("%s many-ZWJ: row 0 scrolled off top, got %q", tc.name, em.selectRows(0, 0))
		}
		if footer := em.selectRows(h-1, h-1); !strings.Contains(footer, "NATIVE COPY") {
			t.Fatalf("%s many-ZWJ: footer corrupted: %q", tc.name, footer)
		}
		if em.autoWrap || em.scrollTop != 0 || em.scrollBottom != h-1 {
			t.Fatalf("%s many-ZWJ: terminal state not restored: autoWrap=%v margins=%d..%d", tc.name, em.autoWrap, em.scrollTop, em.scrollBottom)
		}
	}
}

func TestCopySheetPaginationAndEndReachTailUnderHostRowBudget(t *testing.T) {
	a, raw := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
	w, h := a.screen.Size() // 110x32
	bodyH := a.copySheetBodyHeight(h)

	// Exact reproduction: 20 lines of 58 family ZWJ emojis + FINAL_MARKER.
	lines := make([]string, 0, 21)
	for i := range 20 {
		lines = append(lines, "LINE"+strconv.Itoa(i)+"_"+strings.Repeat("👨‍👩‍👧‍👦", 58))
	}
	lines = append(lines, "FINAL_MARKER")
	content := strings.Join(lines, "\n") + "\n"

	raw.resetOutput()
	if !a.openCopySheet(content, "Terminal", true) {
		t.Fatal("openCopySheet failed")
	}
	a.draw()

	// 1. Pressing End must jump to a page whose rendered output actually contains FINAL_MARKER
	// under every Unicode width mode, and whose footer matches the exact sent range.
	raw.resetOutput()
	a.key(tcell.NewEventKey(tcell.KeyEnd, "", tcell.ModNone))
	a.draw()
	endWire := raw.output()
	total := len(a.copySheet.VisualLines)
	wantEndRange := "(" + strconv.Itoa(a.copySheet.Top+1) + "-" + strconv.Itoa(total) + "/" + strconv.Itoa(total) + ")"
	for _, mode := range []xtermWidthMode{xtermWidthUnicode6, xtermWidthUnicode11Unjoined, xtermWidthUnicode15} {
		em := newXtermSelectionEmulatorWithMode(w, h, mode)
		em.feed(endWire)
		lastRow := em.lastNonEmptyBodyRow()
		body := em.selectRows(0, lastRow)
		if !strings.Contains(body, "FINAL_MARKER") {
			t.Fatalf("mode %d End page missing FINAL_MARKER; Top=%d total=%d body=%q", mode, a.copySheet.Top, total, body)
		}
		footer := em.selectRows(h-1, h-1)
		if !strings.Contains(footer, "NATIVE COPY") || !strings.Contains(footer, wantEndRange) {
			t.Fatalf("mode %d End footer = %q, want NATIVE COPY and %q", mode, footer, wantEndRange)
		}
	}

	// 2. Starting from Home, repeated PgDn must visit every line LINE0_..LINE19_ and FINAL_MARKER,
	// with footer range matching the exact sent page on every step; repeated PgUp returns to Top=0.
	a.key(tcell.NewEventKey(tcell.KeyHome, "", tcell.ModNone))
	raw.resetOutput()
	a.draw()
	if a.copySheet.Top != 0 {
		t.Fatalf("Home did not return to Top=0, got %d", a.copySheet.Top)
	}

	seen := make(map[string]bool, len(lines))
	recordPage := func(wire string) {
		em := newXtermSelectionEmulatorWithMode(w, h, xtermWidthUnicode6)
		em.feed(wire)
		pageEnd := a.copySheet.visiblePageEnd(a.copySheet.Top, w, bodyH)
		wantRange := "(" + strconv.Itoa(a.copySheet.Top+1) + "-" + strconv.Itoa(pageEnd) + "/" + strconv.Itoa(total) + ")"
		footer := em.selectRows(h-1, h-1)
		if !strings.Contains(footer, wantRange) {
			t.Fatalf("page Top=%d footer %q missing exact range %q", a.copySheet.Top, footer, wantRange)
		}
		body := em.selectRows(0, em.lastNonEmptyBodyRow())
		for _, wantLine := range lines {
			if strings.Contains(body, wantLine) {
				seen[wantLine] = true
			}
		}
	}
	recordPage(raw.output())

	pages := 1
	for {
		prevTop := a.copySheet.Top
		raw.resetOutput()
		a.key(tcell.NewEventKey(tcell.KeyPgDn, "", tcell.ModNone))
		a.draw()
		if a.copySheet.Top == prevTop {
			break
		}
		if a.copySheet.Top < prevTop {
			t.Fatalf("PgDn moved backwards: %d -> %d", prevTop, a.copySheet.Top)
		}
		recordPage(raw.output())
		pages++
		if pages > total {
			t.Fatalf("PgDn did not converge after %d pages", pages)
		}
	}
	for _, wantLine := range lines {
		if !seen[wantLine] {
			t.Fatalf("PgDn traversal never rendered %q (visited %d pages, final Top=%d)", wantLine, pages, a.copySheet.Top)
		}
	}

	// PgUp must walk cleanly back to Top=0.
	upSteps := 0
	for a.copySheet.Top > 0 {
		prevTop := a.copySheet.Top
		a.key(tcell.NewEventKey(tcell.KeyPgUp, "", tcell.ModNone))
		a.draw()
		if a.copySheet.Top >= prevTop {
			t.Fatalf("PgUp stalled at Top=%d", a.copySheet.Top)
		}
		upSteps++
		if upSteps > total {
			t.Fatalf("PgUp did not reach Top=0 after %d steps", upSteps)
		}
	}

	// 3. Even when len(VisualLines) <= bodyH (e.g. 10 ZWJ lines + TAIL_10 = 21 <= 31),
	// host-row-budget pagination must still display range in footer and let End/PgDn reach TAIL_10.
	shortLines := make([]string, 0, 11)
	for i := range 10 {
		shortLines = append(shortLines, "SHORT"+strconv.Itoa(i)+"_"+strings.Repeat("👨‍👩‍👧‍👦", 58))
	}
	shortLines = append(shortLines, "TAIL_10")
	raw.resetOutput()
	a.openCopySheet(strings.Join(shortLines, "\n")+"\n", "Terminal", true)
	a.draw()
	if len(a.copySheet.VisualLines) > bodyH {
		t.Fatalf("expected len(VisualLines)=%d <= bodyH=%d for short-list pagination test", len(a.copySheet.VisualLines), bodyH)
	}
	emShort := newXtermSelectionEmulatorWithMode(w, h, xtermWidthUnicode6)
	emShort.feed(raw.output())
	shortPageEnd := a.copySheet.visiblePageEnd(0, w, bodyH)
	if shortPageEnd >= len(a.copySheet.VisualLines) {
		t.Fatalf("expected host row budget to paginate short ZWJ list: pageEnd=%d total=%d", shortPageEnd, len(a.copySheet.VisualLines))
	}
	wantShortRange := "(1-" + strconv.Itoa(shortPageEnd) + "/" + strconv.Itoa(len(a.copySheet.VisualLines)) + ")"
	if footer := emShort.selectRows(h-1, h-1); !strings.Contains(footer, wantShortRange) {
		t.Fatalf("short paginated list footer %q missing %q", footer, wantShortRange)
	}
	raw.resetOutput()
	a.key(tcell.NewEventKey(tcell.KeyEnd, "", tcell.ModNone))
	a.draw()
	emShortEnd := newXtermSelectionEmulatorWithMode(w, h, xtermWidthUnicode6)
	emShortEnd.feed(raw.output())
	if body := emShortEnd.selectRows(0, emShortEnd.lastNonEmptyBodyRow()); !strings.Contains(body, "TAIL_10") {
		t.Fatalf("End on short paginated ZWJ list did not render TAIL_10: %q", body)
	}
}
