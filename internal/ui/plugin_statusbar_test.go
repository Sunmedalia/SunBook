package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

func statusBarRowText(a *App) string {
	w, h := a.screen.Size()
	if h <= 0 || w <= 0 {
		return ""
	}
	var b strings.Builder
	for x := 0; x < w; x++ {
		str, _, _ := a.screen.Get(x, h-1)
		if str == "" {
			b.WriteByte(' ')
		} else {
			b.WriteString(str)
		}
	}
	return b.String()
}

func TestSystemMonitorPluginStatusBarLayoutClickRefreshAndDisable(t *testing.T) {
	a := examplePluginApp(t, "system-monitor")
	tty, ok := a.screen.Tty()
	if !ok {
		t.Fatal("expected mock tty")
	}
	mt := tty.(vt.MockTerm)
	mt.SetSize(vt.Coord{X: 128, Y: 34})
	a.screen.Sync()

	status := a.pluginStatuses[0]
	if status.State != plugin.Disabled || len(status.Entry.Manifest.Permissions) != 0 {
		t.Fatalf("unexpected initial system-monitor state/permissions: %+v", status)
	}

	// Before enabling, bottom status bar must not show CPU/MEM/DISK.
	a.draw()
	if strings.Contains(statusBarRowText(a), "CPU ") {
		t.Fatalf("status bar showed metrics before plugin was enabled: %q", statusBarRowText(a))
	}

	// Enable plugin and verify status bar widget is polled and rendered automatically.
	a.setPluginEnabled(status, true)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Ready
	})

	key := pluginStatusBarKey{PluginID: "system-monitor", ItemID: "usage"}
	a.runScheduled(time.Now().Add(time.Second))
	waitPluginUI(t, a, func() bool {
		st := a.pluginStatusBars[key]
		return st != nil && st.HasValue && strings.Contains(st.Text, "CPU ") && strings.Contains(st.Text, "MEM ") && strings.Contains(st.Text, "DISK ")
	})

	// Verify layout across wide, medium (compact fallback), and ultra-narrow widths & themes.
	clickCmdID := pluginCommandID("system-monitor", "dashboard")
	for _, themeName := range []string{"sunbook", "github-light", "terminal-default"} {
		preset, ok := config.FindTheme(themeName)
		if !ok {
			t.Fatalf("missing theme %s", themeName)
		}
		a.applyTheme(preset.Theme)
		for _, width := range []int{128, 86, 48} {
			mt.SetSize(vt.Coord{X: vt.Col(width), Y: 30})
			a.screen.Sync()
			a.draw()
			assertButtonsValid(t, a, fmt.Sprintf("sysmon-sb-%s-%d", themeName, width))
			if themeName == "terminal-default" {
				assertTerminalBackgrounds(t, a)
			}
			row := statusBarRowText(a)
			var btn button
			foundBtn := false
			for _, b := range a.buttons {
				if b.Command == clickCmdID && b.Y == 29 {
					btn = b
					foundBtn = true
					break
				}
			}
			switch width {
			case 128:
				if !foundBtn || !strings.Contains(row, "CPU ") || !strings.Contains(row, "DISK ") {
					t.Fatalf("width 128 (%s): expected full status bar metrics and click button, row=%q", themeName, row)
				}
				if !strings.Contains(btn.Hint, "Click for dashboard") {
					t.Fatalf("expected rich hover tooltip, got %q", btn.Hint)
				}
			case 48:
				// Ultra-narrow terminal must never clip core cursor status or overlap buttons.
				if !strings.Contains(row, "Ln 1, Col 1") {
					t.Fatalf("width 48 (%s): core position info missing: %q", themeName, row)
				}
			}
		}
	}

	// Test medium width fallback to ShortText when full text exceeds available gap,
	// and narrow width omission when neither fits without colliding with core items.
	a.pluginStatusBars[key].Text = "CPU 24% · MEM 65% · DISK 72% (extra long label)"
	a.pluginStatusBars[key].ShortText = "C:24% M:65% D:72%"
	mt.SetSize(vt.Coord{X: 104, Y: 30})
	a.screen.Sync()
	a.draw()
	row104 := statusBarRowText(a)
	if !strings.Contains(row104, "C:24% M:65% D:72%") {
		t.Fatalf("expected compact ShortText fallback at width 104, got %q", row104)
	}
	mt.SetSize(vt.Coord{X: 82, Y: 30})
	a.screen.Sync()
	a.draw()
	row82 := statusBarRowText(a)
	if strings.Contains(row82, "C:24%") || !strings.Contains(row82, "plugins 1/1") || !strings.Contains(row82, "Ln 1, Col 1") {
		t.Fatalf("expected status bar item to yield cleanly at tight width 82, got %q", row82)
	}

	// Restore wide terminal, click the status bar item -> opens static Markdown dashboard.
	mt.SetSize(vt.Coord{X: 128, Y: 34})
	a.screen.Sync()
	a.draw()
	clickCommand(t, a, clickCmdID)
	waitPluginUI(t, a, func() bool { return a.pluginPreview() != nil })
	p := a.pluginPreview()
	if p.StaticBuffer == nil || !strings.Contains(p.StaticBuffer.String(), "# System Monitor") {
		t.Fatalf("clicking status bar did not open System Monitor dashboard")
	}

	// Editing the left source buffer must NOT mark a document-independent dashboard OUTDATED
	// and clicking Refresh must succeed.
	d := a.view().Doc
	d.Buffer = text.New("edited source line\n")
	a.changed(d)
	a.draw()
	if !p.Outcome.docIndependent {
		t.Fatal("expected docIndependent=true for zero-permission dashboard")
	}
	a.applyPluginSplit()
	waitPluginUI(t, a, func() bool { return !p.ApplyWhenReady })
	if strings.Contains(a.message, "cancelled") {
		t.Fatalf("refresh was unexpectedly cancelled after source edit: %q", a.message)
	}

	// Changing plugin settings immediately schedules a fresh poll with the new format.
	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "status-format", "compact"); err != nil {
		t.Fatal(err)
	}
	a.runScheduled(time.Now().Add(time.Second))
	waitPluginUI(t, a, func() bool {
		st := a.pluginStatusBars[key]
		return st != nil && st.HasValue && strings.HasPrefix(st.Text, "C:") && strings.Contains(st.Text, "M:")
	})

	// Identical subsequent poll must NOT unnecessarily flip a.repaint.
	a.repaint = false
	a.applyPluginStatusBarResult("system-monitor", "status-bar", &plugin.StatusBarResult{
		Text:      a.pluginStatusBars[key].Text,
		ShortText: a.pluginStatusBars[key].ShortText,
		Tooltip:   a.pluginStatusBars[key].Tooltip,
		Tone:      a.pluginStatusBars[key].Tone,
	})
	if a.repaint {
		t.Fatal("unchanged status bar update unnecessarily requested repaint")
	}

	// Disabling the plugin removes status bar state and clears the bottom bar immediately.
	a.setPluginEnabled(a.pluginStatuses[0], false)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Disabled
	})
	if _, exists := a.pluginStatusBars[key]; exists {
		t.Fatal("disabled plugin status bar state was not cleaned up")
	}
	a.draw()
	if strings.Contains(statusBarRowText(a), "C:") || strings.Contains(statusBarRowText(a), "CPU ") {
		t.Fatalf("disabled plugin status bar text remained visible: %q", statusBarRowText(a))
	}
}
