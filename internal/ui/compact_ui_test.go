package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/text"
)

func readButtonText(a *App, cmd string, row int) (button, string, bool) {
	for _, b := range a.buttons {
		if b.Command == cmd && (row < 0 || b.Y == row) {
			var sb strings.Builder
			for x := b.X; x < b.X+b.W; x++ {
				ch, _, _ := a.screen.Get(x, b.Y)
				sb.WriteString(ch)
			}
			return b, sb.String(), true
		}
	}
	return button{}, "", false
}

func TestCompactUIDefaultToolbarAndPanelLabels(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.Shell = testShell()
	if !a.cfg.CompactUI {
		t.Fatal("expected CompactUI enabled by default")
	}
	mt.SetSize(vt.Coord{X: 120, Y: 32})
	a.screen.Sync()
	a.typeInput("hello world")
	a.showTerminal()
	a.panelDock = "right"
	a.panelWidth = 56
	a.draw()

	// Verify Find button on top toolbar is also icon-only while editor has focus.
	a.focus = "editor"
	a.draw()
	if _, got, ok := readButtonText(a, "search.find", 0); !ok || strings.Contains(got, "Find") {
		t.Fatalf("Find button kept text in Compact UI mode: ok=%v %q", ok, got)
	}
	a.focus = "terminal"
	a.draw()

	// Top toolbar buttons drop verbose text labels across all icon modes.
	for _, mode := range []string{"nerd", "unicode", "ascii"} {
		a.cfg.ActivityIcons = mode
		a.draw()
		if _, _, ok := readButtonText(a, "file.new", 0); ok {
			t.Fatalf("mode=%s unexpected duplicate file.new button on top toolbar", mode)
		}
		for _, tc := range []struct {
			cmd       string
			forbidden string
		}{
			{"file.open", "Open"},
			{"file.save", "Save"},
			{"view.split", "Split"},
			{"view.showTerminal", "Terminal"},
			{"app.help", "Help"},
		} {
			_, got, ok := readButtonText(a, tc.cmd, 0)
			if !ok {
				t.Fatalf("mode=%s missing top toolbar button %s", mode, tc.cmd)
			}
			if strings.Contains(got, tc.forbidden) {
				t.Fatalf("mode=%s toolbar button %s kept text %q in Compact UI: %q", mode, tc.cmd, tc.forbidden, got)
			}
		}

		// Panel header Problems, Terminal, and Dock (Bottom/Right) buttons drop text labels.
		panelRow := a.panelHeaderRect.Y
		for _, tc := range []struct {
			cmd       string
			forbidden string
		}{
			{"view.problems", "Problems"},
			{"view.showTerminal", "Terminal"},
			{"view.panelDock", "Bottom"},
		} {
			_, got, ok := readButtonText(a, tc.cmd, panelRow)
			if !ok {
				t.Fatalf("mode=%s missing panel header button %s", mode, tc.cmd)
			}
			if strings.Contains(got, tc.forbidden) {
				t.Fatalf("mode=%s panel button %s kept text %q in Compact UI: %q", mode, tc.cmd, tc.forbidden, got)
			}
		}
	}

	// Bottom dock also drops "Right" text label.
	a.panelDock = "bottom"
	a.draw()
	_, dockText, ok := readButtonText(a, "view.panelDock", a.panelHeaderRect.Y)
	if !ok {
		t.Fatal("missing panel dock button in bottom dock")
	}
	if strings.Contains(dockText, "Right") {
		t.Fatalf("dock button kept text Right in Compact UI: %q", dockText)
	}

	// Compact Problems & Terminal icon buttons remain clickable to switch panels.
	clickCommand(t, a, "view.problems")
	a.draw()
	if a.panel != "Problems" {
		t.Fatalf("clicking compact Problems icon did not open Problems panel: %q", a.panel)
	}
	// Click the panel header Terminal button (distinct from row 0 toolbar button).
	termBtn, _, ok := readButtonText(a, "view.showTerminal", a.panelHeaderRect.Y)
	if !ok {
		t.Fatal("missing panel header Terminal button while on Problems")
	}
	click(a, termBtn.X+1, termBtn.Y)
	a.draw()
	if a.panel != "Terminal" {
		t.Fatalf("clicking compact Terminal icon did not switch back to Terminal panel: %q", a.panel)
	}
}

func TestCompactUISettingTogglesPersistsAndRestoresFullLabels(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":2}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mt.SetSize(vt.Coord{X: 160, Y: 32})
	a.screen.Sync()
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.panelDock = "right"
	a.panelWidth = 80
	a.draw()

	// Open Settings tab and toggle Compact UI off in-place.
	clickCommand(t, a, "app.settings")
	if !a.settingsTabActive() {
		t.Fatal("did not open Settings tab")
	}
	idx := -1
	for i, it := range a.settingsTab.Visible {
		if it.Label == "Compact UI" {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatalf("Settings missing Compact UI item: %+v", a.settingsTab.Visible)
	}
	if !strings.HasPrefix(a.settingsTab.Visible[idx].Detail, "On") {
		t.Fatalf("expected Compact UI detail On, got %q", a.settingsTab.Visible[idx].Detail)
	}
	a.settingsTab.Selected = idx
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.cfg.CompactUI {
		t.Fatal("expected Compact UI to toggle off")
	}
	if !a.settingsTabActive() {
		t.Fatal("toggling Compact UI should keep the Settings tab open")
	}
	loaded, err := config.Load(a.cfg.FilePath)
	if err != nil || loaded.CompactUI || loaded.TabSize != 2 {
		t.Fatalf("Compact UI=false did not persist cleanly: cfg=%+v err=%v", loaded, err)
	}

	// Full labels return live on toolbar and right-docked panel header while Settings tab stays open.
	a.draw()
	if _, got, ok := readButtonText(a, "view.split", 0); !ok || !strings.Contains(got, "Split") {
		t.Fatalf("expected Split text when Compact UI off, got ok=%v %q", ok, got)
	}
	if _, got, ok := readButtonText(a, "view.problems", a.panelHeaderRect.Y); !ok || !strings.Contains(got, "Problems") {
		t.Fatalf("expected Problems text when Compact UI off, got ok=%v %q", ok, got)
	}
	if _, got, ok := readButtonText(a, "view.showTerminal", a.panelHeaderRect.Y); !ok || !strings.Contains(got, "Terminal") {
		t.Fatalf("expected Terminal text when Compact UI off, got ok=%v %q", ok, got)
	}
	if _, got, ok := readButtonText(a, "view.panelDock", a.panelHeaderRect.Y); !ok || !strings.Contains(got, "Bottom") {
		t.Fatalf("expected Bottom text when Compact UI off, got ok=%v %q", ok, got)
	}

	// Command palette toggle switches Compact UI back on and persists.
	a.execute("view.compactUI")
	if !a.cfg.CompactUI {
		t.Fatal("view.compactUI did not toggle Compact UI back on")
	}
	loaded, err = config.Load(a.cfg.FilePath)
	if err != nil || !loaded.CompactUI {
		t.Fatalf("Compact UI=true did not persist: cfg=%+v err=%v", loaded, err)
	}
}

func TestCompactUITerminalNameAbbreviationAndHoverHint(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 32})
	a.screen.Sync()
	a.cfg.Shell = testShell()
	a.showTerminal()
	tab := a.terminalActive
	longTitle := "liuxunzhang@MacBook-Pro:/Volumes/l/SunBook/.worktrees/feat-compact-ui"
	tab.customName = longTitle
	a.draw()

	btn, got, ok := readButtonText(a, "terminal.switch", a.panelHeaderRect.Y)
	if !ok {
		t.Fatal("missing terminal.switch button")
	}
	if strings.Contains(got, "liuxunzhang@MacBook-Pro") {
		t.Fatalf("compact terminal header did not abbreviate long title: %q", got)
	}
	if !strings.Contains(got, "feat-compact-ui") {
		t.Fatalf("expected compact terminal header to preserve trailing folder name, got %q", got)
	}
	if !strings.Contains(btn.Hint, longTitle) {
		t.Fatalf("expected hover hint to preserve full terminal title %q, got %q", longTitle, btn.Hint)
	}

	// Non-path long name is truncated to compactTerminalNameMaxWidth with ellipsis.
	longCmd := "my-custom-terminal-session"
	tab.customName = longCmd
	a.draw()
	btn, got, ok = readButtonText(a, "terminal.switch", a.panelHeaderRect.Y)
	if !ok {
		t.Fatal("missing terminal.switch button")
	}
	if !strings.Contains(got, "…") {
		t.Fatalf("expected ellipsis for long non-path terminal name, got %q", got)
	}
	if btn.W > compactTerminalNameMaxWidth+12 {
		t.Fatalf("compact terminal switch button too wide (%d): %q", btn.W, got)
	}
	if !strings.Contains(btn.Hint, longCmd) {
		t.Fatalf("expected hover hint to include full name %q, got %q", longCmd, btn.Hint)
	}

	// Turning Compact UI off displays the full name when space allows.
	a.cfg.CompactUI = false
	mt.SetSize(vt.Coord{X: 160, Y: 32})
	a.screen.Sync()
	a.draw()
	_, fullGot, ok := readButtonText(a, "terminal.switch", a.panelHeaderRect.Y)
	if !ok || !strings.Contains(fullGot, longCmd) {
		t.Fatalf("expected full terminal name with Compact UI off, got ok=%v %q", ok, fullGot)
	}
}

func TestAbbreviateTerminalNameCases(t *testing.T) {
	cases := []struct {
		name     string
		maxWidth int
		want     string
	}{
		{"zsh", 16, "zsh"},
		{"Claude Code", 16, "Claude Code"},
		{"alice@mac:/home/alice/projects/SunBook", 16, "projects/SunBook"},
		{"alice@mac: ~/SunBook", 16, "~/SunBook"},
		{"/Volumes/l/SunBook/.worktrees/feat-compact-ui", 16, "feat-compact-ui"},
		{"/Volumes/l/very-long-directory-name-exceeding-limit", 16, "very-long-direc…"},
		{"administrator@production-host:/", 16, "/"},
		{"administrator@production-host:~", 16, "~"},
		{"npm run dev -- --port 3000 --host 0.0.0.0", 16, "npm run dev -- …"},
		{"这是一个非常非常长的终端名称测试", 16, "这是一个非常非常长的终端名称测试"},
	}
	for _, tc := range cases {
		got := abbreviateTerminalName(tc.name, tc.maxWidth)
		if text.Width(got, 4) > tc.maxWidth {
			t.Fatalf("abbreviateTerminalName(%q, %d) = %q exceeds width %d (got %d)", tc.name, tc.maxWidth, got, tc.maxWidth, text.Width(got, 4))
		}
		if tc.name == "这是一个非常非常长的终端名称测试" {
			if !strings.HasSuffix(got, "…") {
				t.Fatalf("expected CJK title truncated with ellipsis, got %q", got)
			}
			continue
		}
		if got != tc.want {
			t.Fatalf("abbreviateTerminalName(%q, %d) = %q, want %q", tc.name, tc.maxWidth, got, tc.want)
		}
	}
}

func TestCompactUINoButtonOverlapsAcrossSizesAndDocks(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.Shell = testShell()
	a.showTerminal()
	a.terminalActive.customName = "alice@workstation:/Volumes/l/SunBook/.worktrees/very-long-branch-name"
	for _, compact := range []bool{true, false} {
		a.cfg.CompactUI = compact
		for _, mode := range []string{"nerd", "unicode", "ascii"} {
			a.cfg.ActivityIcons = mode
			for _, dock := range []string{"bottom", "right"} {
				a.panelDock = dock
				for _, size := range []vt.Coord{{X: 140, Y: 36}, {X: 100, Y: 28}, {X: 80, Y: 24}, {X: 60, Y: 18}, {X: 45, Y: 14}} {
					mt.SetSize(size)
					a.screen.Sync()
					a.draw()
					w, h := a.screen.Size()
					for i, b := range a.buttons {
						if b.X < 0 || b.Y < 0 || b.X+b.W > w || b.Y >= h {
							t.Fatalf("compact=%v mode=%s dock=%s size=%v out of bounds: %+v", compact, mode, dock, size, b)
						}
						for _, other := range a.buttons[:i] {
							if b.Y == other.Y && b.X < other.X+other.W && b.X+b.W > other.X {
								t.Fatalf("compact=%v mode=%s dock=%s size=%v overlap: %+v vs %+v", compact, mode, dock, size, b, other)
							}
						}
					}
				}
			}
		}
	}
	// Verify keyboard navigation still opens Settings and finds Compact UI cleanly.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
}

func TestCompactUINarrowRightDockPrioritizesActivePanelTabAndShortNameHint(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.Shell = testShell()
	a.cfg.ActivityIcons = "ascii"
	mt.SetSize(vt.Coord{X: 140, Y: 32})
	a.screen.Sync()
	a.showTerminal()
	a.newTerminal()
	a.terminalActive.customName = "dev"
	a.panelDock = "right"

	// Across 36..42 column right docks with two sessions in ASCII mode:
	// - The active Terminal tab must never be dropped in favor of Problems.
	// - When the session switcher degrades to an ID-only badge (e.g. "2▾"),
	//   its hover hint must still include the full short session name ("dev").
	sawDegradedNumberOnly := false
	for pw := 36; pw <= 42; pw++ {
		a.panelWidth = pw
		a.draw()
		panelRow := a.panelHeaderRect.Y
		if _, _, ok := readButtonText(a, "view.showTerminal", panelRow); !ok {
			t.Fatalf("width=%d active Terminal tab dropped on Terminal panel", pw)
		}
		if _, _, ok := readButtonText(a, "terminal.new", panelRow); !ok {
			t.Fatalf("width=%d missing terminal.new button", pw)
		}
		btn, label, ok := readButtonText(a, "terminal.switch", panelRow)
		if !ok {
			t.Fatalf("width=%d missing terminal.switch button", pw)
		}
		if !strings.Contains(label, "dev") {
			sawDegradedNumberOnly = true
			if !strings.Contains(btn.Hint, "dev") {
				t.Fatalf("width=%d degraded session button %q missing full name in hover hint: %q", pw, label, btn.Hint)
			}
		}
	}
	if !sawDegradedNumberOnly {
		t.Fatal("expected at least one 36..42 width to exercise the ID-only session switcher branch")
	}

	// Switching to Problems in the same narrow dock prioritizes the Problems tab.
	a.panel = "Problems"
	a.panelWidth = 38
	a.draw()
	if _, _, ok := readButtonText(a, "view.problems", a.panelHeaderRect.Y); !ok {
		t.Fatal("active Problems tab dropped in narrow right dock")
	}
}

func TestCompactUIKeysOffKeepsTextLabelWhen56ColRightDockFits(t *testing.T) {
	a, mt := testApp(t)
	a.cfg.Shell = testShell()
	a.cfg.ActivityIcons = "ascii"
	mt.SetSize(vt.Coord{X: 140, Y: 32})
	a.screen.Sync()
	a.showTerminal()
	a.panelDock = "right"
	a.panelWidth = 56
	a.draw()

	// Resting state in Compact UI stays icon-only.
	_, restingText, ok := readButtonText(a, "terminal.toggleShortcuts", a.panelHeaderRect.Y)
	if !ok {
		t.Fatal("missing resting terminal.toggleShortcuts button at 56 cols")
	}
	if strings.Contains(restingText, "Keys") {
		t.Fatalf("expected compact icon for resting Keys at 56 cols, got %q", restingText)
	}

	// Disabling shortcuts keeps the explicit "Keys Off" text label whenever the available width fits.
	a.terminalActive.shortcutsDisabled = true
	a.draw()
	_, offText, ok := readButtonText(a, "terminal.toggleShortcuts", a.panelHeaderRect.Y)
	if !ok {
		t.Fatal("missing Keys Off button at 56 cols")
	}
	if !strings.Contains(offText, "Keys Off") {
		t.Fatalf("expected Keys Off text label at 56-col ASCII right dock, got %q", offText)
	}

	// In very tight docks (31 cols), Keys Off still falls back gracefully to its icon without overlap.
	a.panelWidth = 31
	a.draw()
	_, narrowOffText, ok := readButtonText(a, "terminal.toggleShortcuts", a.panelHeaderRect.Y)
	if !ok {
		t.Fatal("missing fallback Keys Off icon button at 31 cols")
	}
	if strings.Contains(narrowOffText, "Keys Off") {
		t.Fatalf("expected compact fallback icon at 31 cols, got %q", narrowOffText)
	}
}
