package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/plugin"
	"sunbook/internal/sysmetrics"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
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
	if status.State != plugin.Disabled || !status.Entry.Manifest.Allows(plugin.SystemMetrics) {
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

	// Restore wide terminal, click the status bar item -> opens bottom-right floating popover (NOT a split tab).
	mt.SetSize(vt.Coord{X: 128, Y: 34})
	a.screen.Sync()
	a.draw()
	clickCommand(t, a, clickCmdID)
	waitPluginUI(t, a, func() bool { return a.pluginPopover != nil })
	if a.pluginPreview() != nil {
		t.Fatal("clicking status bar unexpectedly opened a split preview instead of a floating popover")
	}
	pop := a.pluginPopover
	if pop.Popover == nil || len(pop.Popover.Tabs) != 2 || pop.Popover.Tabs[0].ID != "overview" || pop.Popover.Tabs[1].ID != "top" {
		t.Fatalf("unexpected popover tabs: %+v", pop.Popover)
	}
	if !strings.Contains(pop.Popover.Tabs[0].Text, "**CPU**") || !strings.Contains(pop.Popover.Tabs[1].Text, "### Top 3 CPU") || !strings.Contains(pop.Popover.Tabs[1].Text, "### Top 3 Memory") {
		t.Fatalf("unexpected popover content:\noverview:\n%s\ntop:\n%s", pop.Popover.Tabs[0].Text, pop.Popover.Tabs[1].Text)
	}

	// Render popover across themes and verify bottom-right positioning above status bar.
	for _, themeName := range []string{"sunbook", "github-light", "terminal-default"} {
		preset, ok := config.FindTheme(themeName)
		if !ok {
			t.Fatalf("missing theme %s", themeName)
		}
		a.applyTheme(preset.Theme)
		a.draw()
		if themeName == "terminal-default" {
			assertTerminalBackgrounds(t, a)
		}
		if pop.Rect.Y+pop.Rect.H != 33 || pop.Rect.X+pop.Rect.W < 120 {
			t.Fatalf("popover (%s) not anchored above bottom-right status bar: %+v", themeName, pop.Rect)
		}
	}
	if preset, ok := config.FindTheme("sunbook"); ok {
		a.applyTheme(preset.Theme)
		a.draw()
	}

	// Click the "Top 3" tab pill inside the popover -> switches tab without closing popover.
	if len(pop.TabHits) < 2 {
		t.Fatalf("expected 2 clickable popover tabs, got %+v", pop.TabHits)
	}
	topTab := pop.TabHits[1].Rect
	click(a, topTab.X+topTab.W/2, topTab.Y)
	a.draw()
	if a.pluginPopover == nil || a.pluginPopover.ActiveTab != 1 || a.pluginPopover.ActiveTabID != "top" {
		t.Fatalf("clicking Top 3 tab failed: %+v", a.pluginPopover)
	}
	// Clicking inside the popover body must keep it open.
	click(a, pop.BodyRect.X+1, pop.BodyRect.Y+1)
	if a.pluginPopover == nil {
		t.Fatal("clicking inside popover unexpectedly dismissed it")
	}

	// Editing source does not break popover and Refresh updates it while preserving Top 3 tab.
	d := a.view().Doc
	d.Buffer = text.New("edited source line\n")
	a.changed(d)
	a.refreshPluginPopover(true)
	waitPluginUI(t, a, func() bool { return a.pluginPopover != nil && !a.pluginPopover.InFlight })
	if a.pluginPopover.ActiveTabID != "top" {
		t.Fatalf("refresh did not preserve active Top 3 tab: %q", a.pluginPopover.ActiveTabID)
	}

	// Clicking elsewhere outside the popover automatically dismisses it.
	click(a, 10, 5)
	if a.pluginPopover != nil {
		t.Fatal("clicking outside popover did not auto-dismiss it")
	}

	// Re-open via status bar click, then clicking status bar item again toggles it closed.
	clickCommand(t, a, clickCmdID)
	waitPluginUI(t, a, func() bool { return a.pluginPopover != nil })
	a.draw()
	clickCommand(t, a, clickCmdID)
	if a.pluginPopover != nil {
		t.Fatal("clicking status bar anchor while popover was open did not toggle it closed")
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
	a.applyPluginStatusBarResult("system-monitor", "status-bar", a.pluginSettingsGen("system-monitor"), &plugin.StatusBarResult{
		Text:      a.pluginStatusBars[key].Text,
		ShortText: a.pluginStatusBars[key].ShortText,
		Tooltip:   a.pluginStatusBars[key].Tooltip,
		Tone:      a.pluginStatusBars[key].Tone,
	})
	if a.repaint {
		t.Fatal("unchanged status bar update unnecessarily requested repaint")
	}

	// Disabling the plugin closes any open popover, removes status bar state, and clears the bottom bar.
	clickCommand(t, a, clickCmdID)
	waitPluginUI(t, a, func() bool { return a.pluginPopover != nil })
	a.setPluginEnabled(a.pluginStatuses[0], false)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Disabled
	})
	if a.pluginPopover != nil {
		t.Fatal("disabled plugin popover was not closed")
	}
	if _, exists := a.pluginStatusBars[key]; exists {
		t.Fatal("disabled plugin status bar state was not cleaned up")
	}
	a.draw()
	if strings.Contains(statusBarRowText(a), "C:") || strings.Contains(statusBarRowText(a), "CPU ") {
		t.Fatalf("disabled plugin status bar text remained visible: %q", statusBarRowText(a))
	}
}

func TestStatusBarWakeSkipsBusyPluginAndResumesWhenReady(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.plugins.Close()
	a.plugins = plugin.NewManager(a.ctx, a.pluginDirectory())

	srcDir := filepath.Join(t.TempDir(), "busy-sb")
	if err := os.Mkdir(srcDir, 0700); err != nil {
		t.Fatal(err)
	}
	sdkBytes, err := os.ReadFile("../../sdk/python/sunbook_plugin.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sunbook_plugin.py"), sdkBytes, 0600); err != nil {
		t.Fatal(err)
	}
	script := `import time
from sunbook_plugin import Plugin

count = 0

def poll(doc):
    global count
    count += 1
    return {"statusBar": {"text": f"POLL #{count}", "tone": "normal"}}

def slow(doc):
    time.sleep(0.45)
    return {"message": "slow finished"}

Plugin({"poll": poll, "slow": slow}).run()
`
	if err := os.WriteFile(filepath.Join(srcDir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := plugin.Manifest{
		ID:         "busy-sb",
		Name:       "Busy SB",
		Version:    "1.0.0",
		APIVersion: 1,
		Command:    []string{python, "-B", "main.py"},
		Commands: []plugin.Command{
			{ID: "poll", Title: "Poll"},
			{ID: "slow", Title: "Slow"},
		},
		StatusBar: []plugin.StatusBarItem{
			{ID: "usage", Command: "poll", IntervalSeconds: 2},
		},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.plugins.Install(srcDir); err != nil {
		t.Fatal(err)
	}
	a.refreshPlugins()
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && len(a.pluginStatuses) == 1 })
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	key := pluginStatusBarKey{PluginID: "busy-sb", ItemID: "usage"}
	a.runScheduled(time.Now().Add(time.Second))
	waitPluginUI(t, a, func() bool {
		st := a.pluginStatusBars[key]
		return st != nil && st.HasValue && st.Text == "POLL #1"
	})

	// Launch a slow foreground command so the plugin enters Busy while NextPoll expires.
	a.execute("plugin.busy-sb/slow")
	waitPluginUI(t, a, func() bool { return a.pluginStatuses[0].State == plugin.Busy })

	now := time.Now()
	a.nextDisk = now.Add(2 * time.Second)
	a.nextPluginScan = now.Add(30 * time.Second)
	a.message = ""
	a.repaint = false
	a.pluginStatusBars[key].NextPoll = now.Add(-time.Second)

	if wake := a.nextPluginStatusBarWake(now); !wake.IsZero() {
		t.Fatalf("expected zero status bar wake while plugin is Busy, got %v", wake)
	}
	if wake := a.nextWake(now); !wake.After(now) {
		t.Fatalf("busy status bar plugin caused expired UI timer wake: wake=%v now=%v", wake, now)
	}
	a.runScheduled(now)
	if a.pluginStatusBars[key].InFlight {
		t.Fatal("status bar poll should not start while plugin is Busy")
	}

	// Once the foreground command completes and the plugin returns to Ready, the
	// expired status bar poll must become schedulable and run immediately.
	waitPluginUI(t, a, func() bool {
		return a.pluginStatuses[0].State == plugin.Ready && strings.Contains(a.message, "slow finished")
	})
	afterReady := time.Now()
	if wake := a.nextPluginStatusBarWake(afterReady); wake.IsZero() || wake.After(afterReady) {
		t.Fatalf("expected expired status bar poll to become immediately due once Ready, got %v", wake)
	}
	a.runScheduled(afterReady)
	waitPluginUI(t, a, func() bool {
		st := a.pluginStatusBars[key]
		return st != nil && !st.InFlight && st.Text == "POLL #2"
	})
}

func TestLiveDashboardStaleSettingsDoNotOverwriteStatusBar(t *testing.T) {
	a := examplePluginApp(t, "system-monitor")
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Ready
	})

	key := pluginStatusBarKey{PluginID: "system-monitor", ItemID: "usage"}

	// Open Live Dashboard popover with default status-format="full".
	a.execute("plugin.system-monitor/live-dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		return p != nil && p.Pending && p.Invocation != nil
	})
	p := a.pluginPopover
	if p.Invocation.Settings["status-format"] != "full" {
		t.Fatalf("expected live dashboard snapshot settings to capture full format, got %v", p.Invocation.Settings)
	}
	if st := a.pluginStatusBars[key]; st == nil || !strings.HasPrefix(st.Text, "CPU ") {
		t.Fatalf("expected initial full status bar text, got %+v", st)
	}

	// Change status-format to compact while Live Dashboard stays open and keeps polling.
	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "status-format", "compact"); err != nil {
		t.Fatal(err)
	}
	a.runScheduled(time.Now().Add(time.Second))
	waitPluginUI(t, a, func() bool {
		st := a.pluginStatusBars[key]
		return st != nil && !st.InFlight && st.HasValue && strings.HasPrefix(st.Text, "C:")
	})
	savedNextPoll := a.pluginStatusBars[key].NextPoll

	// Trigger multiple live-dashboard popover polls using its original "full" snapshot.
	for i := 0; i < 3; i++ {
		a.runScheduledPluginPopover(time.Now().Add(time.Second))
		waitPluginUI(t, a, func() bool { return a.pluginPopover != nil && !a.pluginPopover.InFlight })
	}

	// Live Dashboard still retains its original captured invocation settings snapshot.
	if p.Invocation == nil || p.Invocation.Settings["status-format"] != "full" {
		t.Fatalf("expected live dashboard to retain its original settings snapshot, got %+v", p.Invocation)
	}
	// Stale Live Dashboard polls must NOT overwrite compact status bar text or push NextPoll forward.
	st := a.pluginStatusBars[key]
	if !strings.HasPrefix(st.Text, "C:") {
		t.Fatalf("stale live dashboard poll overwrote newly saved compact status bar text: %q", st.Text)
	}
	if !st.NextPoll.Equal(savedNextPoll) {
		t.Fatalf("stale live dashboard poll pushed status bar NextPoll from %v to %v", savedNextPoll, st.NextPoll)
	}
	// Direct stale apply must also be ignored, while current settingsGen applies normally.
	a.applyPluginStatusBarResult("system-monitor", "live-dashboard", p.SettingsGen, &plugin.StatusBarResult{
		Text: "CPU 99% · MEM 99% · DISK 99%",
	})
	if !strings.HasPrefix(a.pluginStatusBars[key].Text, "C:") {
		t.Fatalf("stale settingsGen unexpectedly updated status bar: %q", a.pluginStatusBars[key].Text)
	}
	a.closePluginPopover()
}

type mockRemoteMetricsBackend struct {
	*workspace.LocalBackend
	target workspace.Target

	mu              sync.Mutex
	snap            sysmetrics.Snapshot
	err             error
	calls           int
	lastPaths       []string
	onSystemMetrics func(ctx context.Context, diskPaths []string) (sysmetrics.Snapshot, error)
}

func (m *mockRemoteMetricsBackend) Target() workspace.Target { return m.target }

func (m *mockRemoteMetricsBackend) SystemMetrics(ctx context.Context, diskPaths []string) (sysmetrics.Snapshot, error) {
	m.mu.Lock()
	m.calls++
	m.lastPaths = append([]string(nil), diskPaths...)
	hook := m.onSystemMetrics
	snap := m.snap
	err := m.err
	m.mu.Unlock()
	if hook != nil {
		return hook(ctx, diskPaths)
	}
	if err != nil {
		return sysmetrics.Snapshot{}, err
	}
	return snap, nil
}

func TestSystemMonitorRemoteSSHMetricsLiveDashboardAndNoFallback(t *testing.T) {
	a := examplePluginApp(t, "system-monitor")
	status := a.pluginStatuses[0]
	a.setPluginEnabled(status, true)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Ready
	})

	cpu77 := 77.0
	mem81 := 81.0
	disk64 := 64.0
	remoteWS := &mockRemoteMetricsBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target: workspace.Target{
			IsRemote:    true,
			User:        "dev",
			Host:        "prod-gpu",
			DisplayHost: "dev@prod-gpu",
			OS:          "linux",
			Arch:        "amd64",
		},
		snap: sysmetrics.Snapshot{
			Timestamp: "2026-12-06 18:30:00",
			Platform:  "linux/amd64",
			Hostname:  "prod-gpu",
			Target:    "dev@prod-gpu",
			Remote:    true,
			CPU:       sysmetrics.CPUSnapshot{Percent: &cpu77, LogicalCores: 32},
			Memory:    sysmetrics.MemSnapshot{TotalBytes: 64 << 30, UsedBytes: 52 << 30, AvailableBytes: 12 << 30, Percent: &mem81},
			Disks:     []sysmetrics.DiskSnapshot{{Path: "/data", TotalBytes: 1000 << 30, UsedBytes: 640 << 30, AvailableBytes: 360 << 30, Percent: &disk64}},
			TopCPU:    []sysmetrics.ProcessUsage{{PID: 7001, Name: "vllm", CPUPercent: 185.0, MemPercent: 30.0, MemBytes: 19 << 30}},
			TopMemory: []sysmetrics.ProcessUsage{{PID: 7001, Name: "vllm", CPUPercent: 185.0, MemPercent: 30.0, MemBytes: 19 << 30}},
		},
	}
	a.ws = remoteWS
	a.bumpWorkspaceGeneration()

	// Configure a per-SSH-host disk-paths setting and verify host receives it.
	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "disk-paths", "/data"); err != nil {
		t.Fatal(err)
	}
	key := pluginStatusBarKey{PluginID: "system-monitor", ItemID: "usage"}
	a.runScheduled(time.Now().Add(time.Second))
	waitPluginUI(t, a, func() bool {
		st := a.pluginStatusBars[key]
		return st != nil && st.HasValue && st.Text == "CPU 77% · MEM 81% · DISK 64%"
	})
	if st := a.pluginStatusBars[key]; !strings.Contains(st.Tooltip, "[SSH: dev@prod-gpu]") {
		t.Fatalf("expected SSH target in status bar tooltip, got %q", st.Tooltip)
	}
	remoteWS.mu.Lock()
	gotPaths := append([]string(nil), remoteWS.lastPaths...)
	remoteWS.mu.Unlock()
	if len(gotPaths) != 1 || gotPaths[0] != "/data" {
		t.Fatalf("expected disk-paths [/data] forwarded to SystemMetrics, got %v", gotPaths)
	}

	// Open Dashboard popover -> displays remote SSH host, /data mount, and remote Top 3 processes.
	a.runPluginCommand("system-monitor", "dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		return p != nil && p.Popover != nil && strings.Contains(p.Popover.Subtitle, "SSH dev@prod-gpu")
	})
	if !strings.Contains(a.pluginPopover.Popover.Tabs[0].Text, "`/data`") {
		t.Fatalf("remote dashboard popover missing /data mount:\n%s", a.pluginPopover.Popover.Tabs[0].Text)
	}
	if !strings.Contains(a.pluginPopover.Popover.Tabs[1].Text, "vllm") || !strings.Contains(a.pluginPopover.Popover.Tabs[1].Text, "185.0%") {
		t.Fatalf("remote dashboard popover Top 3 tab missing remote process:\n%s", a.pluginPopover.Popover.Tabs[1].Text)
	}
	a.closePluginPopover()

	// Live Dashboard polls refresh remote metrics in-place when server value changes.
	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "refresh-interval", 1); err != nil {
		t.Fatal(err)
	}
	a.runPluginCommand("system-monitor", "live-dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		return p != nil && p.Pending && p.Popover != nil && strings.Contains(p.Popover.Tabs[0].Text, "77.0%")
	})
	cpu88 := 88.0
	remoteWS.mu.Lock()
	remoteWS.snap.CPU.Percent = &cpu88
	remoteWS.mu.Unlock()
	a.clearHostMetricsCache()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.runScheduledPluginPopover(time.Now().Add(time.Second))
		waitPluginUI(t, a, func() bool { return a.pluginPopover != nil && !a.pluginPopover.InFlight })
		if strings.Contains(a.pluginPopover.Popover.Tabs[0].Text, "88.0%") {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !strings.Contains(a.pluginPopover.Popover.Tabs[0].Text, "88.0%") {
		t.Fatalf("remote live dashboard popover did not refresh to 88.0%%:\n%s", a.pluginPopover.Popover.Tabs[0].Text)
	}
	a.closePluginPopover()

	// Remote ErrUnsupported must render N/A (never fall back to local metrics).
	remoteWS.mu.Lock()
	remoteWS.err = workspace.ErrUnsupported
	remoteWS.mu.Unlock()
	a.clearHostMetricsCache()
	a.resetPluginStatusBars()
	a.runScheduled(time.Now().Add(time.Second))
	waitPluginUI(t, a, func() bool {
		st := a.pluginStatusBars[key]
		return st != nil && st.HasValue && st.Text == "CPU N/A · MEM N/A · DISK N/A" && st.Tone == "muted"
	})

	// Switching workspace resets status bar immediately so old SSH metrics never linger.
	a.ws = workspace.NewLocalBackend()
	a.bumpWorkspaceGeneration()
	if st := a.pluginStatusBars[key]; st.HasValue || st.Text != "" {
		t.Fatalf("expected status bar cleared on workspace switch, got %+v", st)
	}
}

type blockingMetricsBackend struct {
	*workspace.LocalBackend
	target workspace.Target

	mu       sync.Mutex
	snap     sysmetrics.Snapshot
	err      error
	gate     chan struct{}
	entered  chan struct{}
	calls    int
	useGate1 bool
}

func (b *blockingMetricsBackend) Target() workspace.Target { return b.target }

func (b *blockingMetricsBackend) SystemMetrics(_ context.Context, _ []string) (sysmetrics.Snapshot, error) {
	b.mu.Lock()
	b.calls++
	callNum := b.calls
	gate := b.gate
	entered := b.entered
	useGate := b.useGate1 && callNum == 1
	b.mu.Unlock()

	if useGate {
		close(entered)
		<-gate
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if callNum == 1 && useGate {
		// Return stale pre-reconnect disconnect error / snapshot from call #1.
		return b.snap, errors.New("stale pre-reconnect disconnect")
	}
	return b.snap, b.err
}

func TestHostMetricsCacheIgnoresStalePreReconnectWriteback(t *testing.T) {
	a, _ := testApp(t)
	cpu11 := 11.0
	cpu92 := 92.0
	gate := make(chan struct{})
	entered := make(chan struct{})
	ws := &blockingMetricsBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target:       workspace.Target{IsRemote: true, Host: "prod-box", DisplayHost: "dev@prod-box", OS: "linux", Arch: "amd64"},
		snap:         sysmetrics.Snapshot{Remote: true, Target: "dev@prod-box", CPU: sysmetrics.CPUSnapshot{Percent: &cpu11, LogicalCores: 8}},
		gate:         gate,
		entered:      entered,
		useGate1:     true,
	}
	a.ws = ws
	manifest := plugin.Manifest{
		ID:          "system-monitor",
		Permissions: []string{plugin.SystemMetrics},
	}

	gen1 := a.workspaceGen
	staleDone := make(chan struct{})
	go func() {
		defer close(staleDone)
		_, _ = a.fetchHostMetricsForPlugin(a.ctx, ws, gen1, manifest, nil, false)
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for gen1 SystemMetrics call")
	}

	// Simulate SSH reconnect on the same RemoteBackend pointer while gen1 fetch is in flight.
	a.bumpWorkspaceGeneration()
	ws.mu.Lock()
	ws.snap = sysmetrics.Snapshot{Remote: true, Target: "dev@prod-box", CPU: sysmetrics.CPUSnapshot{Percent: &cpu92, LogicalCores: 8}}
	ws.err = nil
	ws.mu.Unlock()

	// Release delayed gen1 call AFTER reconnect; it must NOT repopulate cache for gen2.
	close(gate)
	<-staleDone

	got, gotErr := a.fetchHostMetricsForPlugin(a.ctx, ws, a.workspaceGen, manifest, nil, false)
	if gotErr != "" || got == nil || got.CPU.Percent == nil || *got.CPU.Percent != 92.0 {
		t.Fatalf("post-reconnect fetch read stale cached result: snap=%+v err=%q", got, gotErr)
	}
}

func TestReconnectResumesLiveMetricsAndCancelsNonMetricsPendingSplit(t *testing.T) {
	a := examplePluginApp(t, "system-monitor")
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Ready
	})

	cpu77 := 77.0
	mem50 := 50.0
	disk40 := 40.0
	remoteWS := &mockRemoteMetricsBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target:       workspace.Target{IsRemote: true, Host: "prod-gpu", DisplayHost: "dev@prod-gpu", OS: "linux", Arch: "amd64"},
		snap: sysmetrics.Snapshot{
			Timestamp: "2026-12-06 18:30:00",
			Platform:  "linux/amd64",
			Hostname:  "prod-gpu",
			Target:    "dev@prod-gpu",
			Remote:    true,
			CPU:       sysmetrics.CPUSnapshot{Percent: &cpu77, LogicalCores: 16},
			Memory:    sysmetrics.MemSnapshot{TotalBytes: 32 << 30, UsedBytes: 16 << 30, AvailableBytes: 16 << 30, Percent: &mem50},
			Disks:     []sysmetrics.DiskSnapshot{{Path: "/", TotalBytes: 100 << 30, UsedBytes: 40 << 30, AvailableBytes: 60 << 30, Percent: &disk40}},
		},
	}
	a.ws = remoteWS
	a.bumpWorkspaceGeneration()

	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "refresh-interval", 60); err != nil {
		t.Fatal(err)
	}
	a.runPluginCommand("system-monitor", "live-dashboard")
	sbKey := pluginStatusBarKey{PluginID: "system-monitor", ItemID: "usage"}
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		st := a.pluginStatusBars[sbKey]
		return p != nil && p.Pending && p.Popover != nil &&
			strings.Contains(p.Popover.Tabs[0].Text, "77.0%") &&
			st != nil && st.HasValue && strings.Contains(st.Text, "CPU 77%")
	})

	// Reconnect bumps workspaceGen while live-dashboard popover is open with a 60s
	// refresh-interval; the very first post-reconnect poll writeback must
	// invalidate the plugin cache and refresh both popover and status bar with
	// the new remote value (91%) instead of republishing 77%.
	cpu91 := 91.0
	remoteWS.mu.Lock()
	remoteWS.snap.CPU.Percent = &cpu91
	remoteWS.mu.Unlock()
	a.bumpWorkspaceGeneration()
	newGen := a.workspaceGen
	if st := a.pluginStatusBars[sbKey]; st == nil || st.HasValue || st.Text != "" {
		t.Fatalf("expected status bar cleared on reconnect, got %+v", st)
	}

	a.runScheduledPluginPopover(time.Now().Add(time.Second))
	waitPluginUI(t, a, func() bool {
		st := a.pluginStatusBars[sbKey]
		return st != nil && st.HasValue && a.pluginPopover != nil && !a.pluginPopover.InFlight
	})
	st := a.pluginStatusBars[sbKey]
	p := a.pluginPopover
	if p == nil || p.WorkspaceGen != newGen {
		t.Fatalf("expected live popover on workspaceGen %d, got %+v", newGen, p)
	}
	if !strings.Contains(st.Text, "CPU 91%") || strings.Contains(st.Text, "CPU 77%") {
		t.Fatalf("first post-reconnect status bar writeback published stale sample: %q", st.Text)
	}
	if p.Popover == nil || !strings.Contains(p.Popover.Tabs[0].Text, "91.0%") || strings.Contains(p.Popover.Tabs[0].Text, "77.0%") {
		t.Fatalf("first post-reconnect popover published stale sample:\n%s", p.Popover.Tabs[0].Text)
	}
	a.closePluginPopover()

	// Non-metrics pending split (e.g. AI Explain) must cleanly exit Pending with a retryable message on reconnect.
	d := a.view().Doc
	out := &pluginOutcome{
		id:             "ai-explain",
		command:        "explain-file",
		name:           "AI Explain",
		doc:            d,
		buffer:         d.Buffer,
		version:        d.Buffer.Version,
		docIndependent: false,
		workspaceGen:   a.workspaceGen,
		invocation:     &plugin.Invocation{Command: "explain-file"},
		pollDeadline:   time.Now().Add(30 * time.Second),
		result: plugin.Result{
			Pending: true,
			Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: "正在生成 AI 解释…"},
		},
	}
	a.openPluginSplit(out)
	a.bumpWorkspaceGeneration()
	waitPluginUI(t, a, func() bool {
		p := a.pluginPreview()
		return p != nil && !p.Outcome.result.Pending && strings.Contains(p.StaticBuffer.String(), "Workspace connection changed")
	})
	a.closePluginSplit()
}

func TestInlineCompletionStaleCallbackRespectsRequestOwnership(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.plugins.Close()
	a.plugins = plugin.NewManager(a.ctx, a.pluginDirectory())

	srcDir := filepath.Join(t.TempDir(), "slow-ic")
	if err := os.Mkdir(srcDir, 0700); err != nil {
		t.Fatal(err)
	}
	sdkBytes, err := os.ReadFile("../../sdk/python/sunbook_plugin.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sunbook_plugin.py"), sdkBytes, 0600); err != nil {
		t.Fatal(err)
	}
	script := `import time
from sunbook_plugin import Plugin

def complete(doc):
    ic = p.inline_completion or {}
    if ic.get("requestId") == 1:
        time.sleep(0.25)
        return {"inlineCompletion": {"items": [{"text": "stale"}]}}
    return {"pending": True}

p = Plugin({"complete": complete})
p.run()
`
	if err := os.WriteFile(filepath.Join(srcDir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := plugin.Manifest{
		ID:          "slow-ic",
		Name:        "Slow IC",
		Version:     "1.0.0",
		APIVersion:  1,
		Command:     []string{python, "-B", "main.py"},
		Permissions: []string{plugin.InlineCompletion},
		Commands:    []plugin.Command{{ID: "complete", Title: "Complete"}},
		InlineCompletion: &plugin.InlineCompletionConfig{
			Command: "complete",
		},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.plugins.Install(srcDir); err != nil {
		t.Fatal(err)
	}
	a.refreshPlugins()
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && len(a.pluginStatuses) == 1 })
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	d := a.view().Doc
	d.Buffer = text.New("func main() {}")
	req1 := &inlineCompletionPending{
		PluginID:  "slow-ic",
		Command:   "complete",
		Doc:       d,
		Version:   d.Buffer.Version,
		Head:      0,
		RequestID: 1,
		Context:   plugin.InlineCompletionContext{RequestID: 1, Language: "go", Prefix: "func "},
		StartedAt: time.Now(),
	}
	a.inlineCompletionPending = req1
	a.dispatchInlineCompletionPoll(req1)

	// Reconnect bumps workspaceGen and clears req1; a new req2 starts while req1's RPC is still running.
	a.bumpWorkspaceGeneration()
	req2 := &inlineCompletionPending{
		PluginID:  "slow-ic",
		Command:   "complete",
		Doc:       d,
		Version:   d.Buffer.Version,
		Head:      0,
		RequestID: 2,
		Context:   plugin.InlineCompletionContext{RequestID: 2, Language: "go", Prefix: "func "},
		StartedAt: time.Now(),
	}
	a.inlineCompletionPending = req2
	a.inlineCompletionInFlight = true
	a.inlineCompletionInFlightReqID = 2

	// Drain req1's delayed callback (takes ~250ms).
	deadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case fn := <-a.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}

	if a.inlineCompletionPending != req2 || !a.inlineCompletionInFlight || a.inlineCompletionInFlightReqID != 2 {
		t.Fatalf("stale req1 callback clobbered req2 state: pending=%+v inFlight=%v inFlightReqID=%d",
			a.inlineCompletionPending, a.inlineCompletionInFlight, a.inlineCompletionInFlightReqID)
	}
}

func TestPluginPopoverBottomRightLayoutTabsAndOutsideClickDismiss(t *testing.T) {
	a, _ := testApp(t)
	tty, ok := a.screen.Tty()
	if !ok {
		t.Fatal("expected mock tty")
	}
	mt := tty.(vt.MockTerm)
	mt.SetSize(vt.Coord{X: 120, Y: 30})
	a.screen.Sync()

	out := &pluginOutcome{
		id:             "system-monitor",
		command:        "dashboard",
		name:           "System Monitor",
		docIndependent: true,
		result: plugin.Result{
			Title: "System Monitor",
			Popover: &plugin.Popover{
				Anchor:         "statusBar",
				Title:          "System Monitor",
				Subtitle:       "Darwin (arm64) · 09:45:12",
				Width:          62,
				MaxHeight:      21,
				RefreshSeconds: 2,
				ActiveTab:      "overview",
				Tabs: []plugin.PopoverTab{
					{
						ID:    "overview",
						Title: "Overview",
						Kind:  "markdown",
						Text:  "| Metric | Usage | Detail |\n| --- | ---: | --- |\n| **CPU** | 24.5% | `██░░░░░░` OK |\n| **Memory** | 65.0% | `█████░░░` OK |\n| **Disk** | 48.0% | `████░░░░` OK |",
					},
					{
						ID:    "top",
						Title: "Top 3",
						Kind:  "markdown",
						Text:  "### Top 3 CPU\n\n| # | Process | PID | CPU | MEM |\n| ---: | --- | ---: | ---: | ---: |\n| 1 | `sunbook` | 101 | **42.3%** | 128.0 MiB |\n| 2 | `gopls` | 102 | **18.7%** | 612.0 MiB |\n| 3 | `node` | 103 | **9.4%** | 256.0 MiB |\n\n### Top 3 Memory\n\n| # | Process | PID | MEM | Share |\n| ---: | --- | ---: | ---: | ---: |\n| 1 | `chrome` | 201 | **1.8 GiB** | 11.2% |\n| 2 | `gopls` | 102 | **612.0 MiB** | 3.8% |\n| 3 | `node` | 103 | **256.0 MiB** | 1.6% |",
					},
				},
			},
		},
	}

	a.openPluginPopover(out)
	if a.pluginPreview() != nil {
		t.Fatal("popover should not open split preview")
	}

	// Verify rendering across dark, light, and terminal-default themes.
	for _, themeName := range []string{"sunbook", "github-light", "terminal-default"} {
		preset, ok := config.FindTheme(themeName)
		if !ok {
			t.Fatalf("missing theme %s", themeName)
		}
		a.applyTheme(preset.Theme)
		a.draw()
		if themeName == "terminal-default" {
			assertTerminalBackgrounds(t, a)
		}
	}
	if preset, ok := config.FindTheme("sunbook"); ok {
		a.applyTheme(preset.Theme)
		a.draw()
	}

	p := a.pluginPopover
	if p == nil {
		t.Fatal("expected popover open")
	}
	// Bottom border sits directly above status bar row (y=29), right-aligned.
	if p.Rect.Y+p.Rect.H != 29 || p.Rect.X+p.Rect.W != 119 {
		t.Fatalf("expected bottom-right popover rect ending at (119, 29), got %+v", p.Rect)
	}
	screenText := func() string {
		w, h := a.screen.Size()
		var b strings.Builder
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				s, _, _ := a.screen.Get(x, y)
				if s == "" {
					b.WriteByte(' ')
				} else {
					b.WriteString(s)
				}
			}
			b.WriteByte('\n')
		}
		return b.String()
	}
	txt1 := screenText()
	if !strings.Contains(txt1, "Overview") || !strings.Contains(txt1, "Top 3") || !strings.Contains(txt1, "24.5%") {
		t.Fatalf("expected Overview tab content rendered:\n%s", txt1)
	}

	// Click Top 3 tab pill -> switches to Top 3 showing CPU and Memory top 3 processes.
	if len(p.TabHits) != 2 {
		t.Fatalf("expected 2 tab hits, got %+v", p.TabHits)
	}
	topHit := p.TabHits[1].Rect
	click(a, topHit.X+topHit.W/2, topHit.Y)
	a.draw()
	if p.ActiveTab != 1 || p.ActiveTabID != "top" {
		t.Fatalf("expected ActiveTab=1 (top), got %d (%q)", p.ActiveTab, p.ActiveTabID)
	}
	txt2 := screenText()
	for _, want := range []string{"Top 3 CPU", "sunbook", "42.3%", "gopls", "Top 3 Memory", "chrome", "1.8 GiB"} {
		if !strings.Contains(txt2, want) {
			t.Fatalf("Top 3 tab missing %q:\n%s", want, txt2)
		}
	}

	// Keyboard Tab switches back to Overview, and '2' switches back to Top 3.
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if p.ActiveTab != 0 || p.ActiveTabID != "overview" {
		t.Fatalf("Tab did not cycle back to Overview: %d (%q)", p.ActiveTab, p.ActiveTabID)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "2", tcell.ModNone))
	if p.ActiveTab != 1 || p.ActiveTabID != "top" {
		t.Fatalf("'2' did not jump to Top 3 tab: %d (%q)", p.ActiveTab, p.ActiveTabID)
	}

	// Clicking inside popover body keeps it open; clicking outside automatically dismisses it.
	click(a, p.BodyRect.X+2, p.BodyRect.Y+2)
	if a.pluginPopover == nil {
		t.Fatal("click inside popover unexpectedly closed it")
	}
	click(a, 5, 5)
	if a.pluginPopover != nil {
		t.Fatal("click outside popover did not auto-dismiss it")
	}

	// Esc dismisses popover cleanly without leaking to editor.
	a.openPluginPopover(out)
	a.draw()
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
	if a.pluginPopover != nil {
		t.Fatal("Esc did not dismiss popover")
	}

	// Clicking close '×' button dismisses popover cleanly.
	a.openPluginPopover(out)
	a.draw()
	click(a, a.pluginPopover.CloseRect.X+1, a.pluginPopover.CloseRect.Y)
	if a.pluginPopover != nil {
		t.Fatal("clicking close button did not dismiss popover")
	}

	// Opening a modal dismisses popover cleanly.
	a.openPluginPopover(out)
	a.draw()
	a.showText("Modal", "hello")
	if a.pluginPopover != nil {
		t.Fatal("opening modal did not dismiss popover")
	}
}

func TestPluginPopoverLiveRefreshRestartsAfterPause(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	a, _ := testApp(t)
	srcDir := filepath.Join(t.TempDir(), "popover-live-restart")
	if err := os.MkdirAll(srcDir, 0700); err != nil {
		t.Fatal(err)
	}
	sdkBytes, err := os.ReadFile("../../sdk/python/sunbook_plugin.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sunbook_plugin.py"), sdkBytes, 0600); err != nil {
		t.Fatal(err)
	}
	script := `from sunbook_plugin import Plugin

calls = 0
def handle_live(_doc):
    global calls
    calls += 1
    if calls == 1:
        return {"pending": True, "popover": {"anchor": "statusBar", "title": "Live", "kind": "markdown", "text": "sample 1"}}
    if calls == 2:
        return {"pending": False, "popover": {"anchor": "statusBar", "title": "Live", "kind": "markdown", "text": "paused"}}
    return {"pending": True, "popover": {"anchor": "statusBar", "title": "Live", "kind": "markdown", "text": f"restarted {calls - 2}"}}

Plugin({"live": handle_live}).run()
`
	if err := os.WriteFile(filepath.Join(srcDir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := plugin.Manifest{
		ID:         "popover-live-restart",
		Name:       "Popover Live Restart",
		Version:    "1.0.0",
		APIVersion: 1,
		Command:    []string{python, "-B", "main.py"},
		Commands:   []plugin.Command{{ID: "live", Title: "Live"}},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.plugins.Install(srcDir); err != nil {
		t.Fatal(err)
	}
	a.refreshPlugins()
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && len(a.pluginStatuses) == 1 })
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	// 1. Start live session -> pending=true with active invocation & deadline.
	a.runPluginCommand("popover-live-restart", "live")
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && a.pluginPopover.Pending && a.pluginPopover.Popover != nil && a.pluginPopover.Popover.Text == "sample 1"
	})
	if a.pluginPopover.Invocation == nil || a.pluginPopover.PollDeadline.IsZero() || a.pluginPopover.NextRefresh.IsZero() {
		t.Fatalf("expected active pending session state, got %+v", a.pluginPopover)
	}

	// 2. Scheduled poll completes the first live window -> paused (pending=false).
	a.runScheduledPluginPopover(a.pluginPopover.NextRefresh)
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && !a.pluginPopover.InFlight && a.pluginPopover.Popover.Text == "paused"
	})
	if a.pluginPopover.Pending || a.pluginPopover.Invocation != nil || !a.pluginPopover.PollDeadline.IsZero() || !a.pluginPopover.NextRefresh.IsZero() {
		t.Fatalf("expected paused state cleared, got pending=%v inv=%v deadline=%v next=%v",
			a.pluginPopover.Pending, a.pluginPopover.Invocation, a.pluginPopover.PollDeadline, a.pluginPopover.NextRefresh)
	}

	// 3. Clicking Refresh after pause restarts pending live polling with fresh invocation & future deadline.
	a.refreshPluginPopover(true)
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && !a.pluginPopover.InFlight && a.pluginPopover.Popover.Text == "restarted 1"
	})
	p := a.pluginPopover
	if !p.Pending || p.Invocation == nil {
		t.Fatalf("expected Refresh to re-establish pending invocation, got pending=%v inv=%v", p.Pending, p.Invocation)
	}
	if p.PollDeadline.IsZero() || !p.PollDeadline.After(time.Now()) {
		t.Fatalf("expected fresh future PollDeadline after Refresh, got %v", p.PollDeadline)
	}
	if p.NextRefresh.IsZero() || a.nextPluginPopoverWake(time.Now()).IsZero() {
		t.Fatalf("expected NextRefresh scheduled after Refresh, got %v", p.NextRefresh)
	}

	// 4. Subsequent scheduled poll advances automatically to restarted 2.
	a.runScheduledPluginPopover(p.NextRefresh)
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && !a.pluginPopover.InFlight && a.pluginPopover.Popover.Text == "restarted 2"
	})

	// 5. Even if the host poll deadline already elapsed before the user clicks Refresh,
	// manual Refresh starts a fresh pending session rather than returning early.
	p.PollDeadline = time.Now().Add(-time.Second)
	a.refreshPluginPopover(true)
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && !a.pluginPopover.InFlight && a.pluginPopover.Popover.Text == "restarted 3"
	})
	if !p.Pending || p.Invocation == nil || !p.PollDeadline.After(time.Now()) || p.NextRefresh.IsZero() {
		t.Fatalf("expected Refresh after expired PollDeadline to restart polling, got pending=%v inv=%v deadline=%v next=%v",
			p.Pending, p.Invocation, p.PollDeadline, p.NextRefresh)
	}
}

func TestPluginPopoverRefreshStopsWhenResultOmitsPopover(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	a, _ := testApp(t)
	srcDir := filepath.Join(t.TempDir(), "popover-nonpopover-refresh")
	if err := os.MkdirAll(srcDir, 0700); err != nil {
		t.Fatal(err)
	}
	sdkBytes, err := os.ReadFile("../../sdk/python/sunbook_plugin.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sunbook_plugin.py"), sdkBytes, 0600); err != nil {
		t.Fatal(err)
	}
	script := `from sunbook_plugin import Plugin

calls = 0
def handle_dash(_doc):
    global calls
    calls += 1
    if calls == 1:
        return {"popover": {"anchor": "statusBar", "title": "Watch", "kind": "markdown", "text": "initial", "refreshSeconds": 2}}
    return {"message": f"plain {calls}"}

Plugin({"dash": handle_dash}).run()
`
	if err := os.WriteFile(filepath.Join(srcDir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := plugin.Manifest{
		ID:         "popover-nonpopover-refresh",
		Name:       "Popover Non-Popover Refresh",
		Version:    "1.0.0",
		APIVersion: 1,
		Command:    []string{python, "-B", "main.py"},
		Commands:   []plugin.Command{{ID: "dash", Title: "Dash"}},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.plugins.Install(srcDir); err != nil {
		t.Fatal(err)
	}
	a.refreshPlugins()
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && len(a.pluginStatuses) == 1 })
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	// 1. First call opens a periodic-refresh popover (refreshSeconds=2).
	a.runPluginCommand("popover-nonpopover-refresh", "dash")
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && a.pluginPopover.Popover != nil && a.pluginPopover.Popover.Text == "initial"
	})
	p := a.pluginPopover
	if p.RefreshInterval != 2*time.Second || p.NextRefresh.IsZero() {
		t.Fatalf("expected 2s periodic refresh scheduled, got interval=%v next=%v", p.RefreshInterval, p.NextRefresh)
	}

	// 2. Scheduled refresh receives a plain non-popover result -> polling stops cleanly with zero NextRefresh.
	a.runScheduledPluginPopover(p.NextRefresh)
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && !a.pluginPopover.InFlight && a.pluginPopover.RefreshInterval == 0
	})
	if !p.NextRefresh.IsZero() {
		t.Fatalf("expected NextRefresh cleared after non-popover result, got %v", p.NextRefresh)
	}
	if wake := a.nextPluginPopoverWake(time.Now()); !wake.IsZero() {
		t.Fatalf("expected scheduler wake cleared after non-popover result, got %v", wake)
	}
	// Running scheduler later must not re-dispatch immediately in a tight loop.
	a.runScheduledPluginPopover(time.Now().Add(10 * time.Second))
	if p.InFlight {
		t.Fatal("scheduler re-dispatched after polling was stopped")
	}
}

func TestPluginPopoverDocumentReadRefreshManualScheduledAndUnavailable(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	a, _ := testApp(t)
	srcDir := filepath.Join(t.TempDir(), "popover-doc-read")
	if err := os.MkdirAll(srcDir, 0700); err != nil {
		t.Fatal(err)
	}
	sdkBytes, err := os.ReadFile("../../sdk/python/sunbook_plugin.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sunbook_plugin.py"), sdkBytes, 0600); err != nil {
		t.Fatal(err)
	}
	script := `from sunbook_plugin import Plugin, PluginError

calls = 0
def handle_watch(doc):
    global calls
    calls += 1
    if not doc or "text" not in doc:
        raise PluginError("missing document payload")
    return {
        "popover": {
            "anchor": "statusBar",
            "title": "Doc Watch",
            "refreshSeconds": 2,
            "kind": "markdown",
            "text": f"call={calls} ver={doc.get('version')} text={doc.get('text')}",
        }
    }

Plugin({"watch": handle_watch}).run()
`
	if err := os.WriteFile(filepath.Join(srcDir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := plugin.Manifest{
		ID:          "popover-doc-read",
		Name:        "Popover Doc Read",
		Version:     "1.0.0",
		APIVersion:  1,
		Command:     []string{python, "-B", "main.py"},
		Permissions: []string{plugin.ReadDocument},
		Commands:    []plugin.Command{{ID: "watch", Title: "Watch Document"}},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(srcDir, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.plugins.Install(srcDir); err != nil {
		t.Fatal(err)
	}
	a.refreshPlugins()
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && len(a.pluginStatuses) == 1 })
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	// 1. Open popover bound to original document d1.
	d1 := a.view().Doc
	d1.Path = filepath.Join(a.root, "doc1.txt")
	d1.Buffer = text.New("initial content")
	a.runPluginCommand("popover-doc-read", "watch")
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && a.pluginPopover.Popover != nil && strings.Contains(a.pluginPopover.Popover.Text, "text=initial content")
	})
	p := a.pluginPopover
	if p.Doc != d1 || p.DocIndependent {
		t.Fatalf("expected popover bound to d1, got doc=%v independent=%v", p.Doc, p.DocIndependent)
	}

	// 2. Edit d1 and switch active tab to d2 -> scheduled refresh still snapshots bound d1 with updated content.
	d1.Buffer.Apply([]text.Edit{{Start: 0, End: d1.Buffer.Len(), Text: "scheduled update"}}, nil, nil)
	d2 := &editor.Document{Path: filepath.Join(a.root, "doc2.txt"), Buffer: text.New("other file")}
	a.docs = append(a.docs, d2)
	a.view().Doc = d2
	a.runScheduledPluginPopover(p.NextRefresh)
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && !a.pluginPopover.InFlight && strings.Contains(a.pluginPopover.Popover.Text, "text=scheduled update")
	})
	if strings.Contains(p.Popover.Text, "other file") {
		t.Fatalf("popover leaked unrelated document text: %q", p.Popover.Text)
	}

	// 3. Edit d1 again and trigger manual Refresh -> receives fresh bound d1 snapshot.
	d1.Buffer.Apply([]text.Edit{{Start: 0, End: d1.Buffer.Len(), Text: "manual update"}}, nil, nil)
	a.refreshPluginPopover(true)
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && !a.pluginPopover.InFlight && strings.Contains(a.pluginPopover.Popover.Text, "text=manual update")
	})

	// 4. Entering git comparison makes editable document unavailable -> scheduled refresh stops cleanly.
	a.comparison = &gitComparison{Active: true}
	a.runScheduledPluginPopover(p.NextRefresh)
	if p.InFlight || p.RefreshInterval != 0 || !p.NextRefresh.IsZero() || !a.nextPluginPopoverWake(time.Now()).IsZero() {
		t.Fatalf("expected comparison mode to stop doc popover refresh, got inFlight=%v interval=%v next=%v",
			p.InFlight, p.RefreshInterval, p.NextRefresh)
	}
	a.comparison = nil

	// 5. Re-open on d1, save & close d1 -> stops scheduled refresh AND manual Refresh refuses cleanly without sending empty doc.
	a.view().Doc = d1
	if err := d1.Save(true); err != nil {
		t.Fatal(err)
	}
	a.runPluginCommand("popover-doc-read", "watch")
	waitPluginUI(t, a, func() bool {
		return a.pluginPopover != nil && a.pluginPopover.RefreshInterval == 2*time.Second
	})
	p = a.pluginPopover
	a.closeDocument(d1)
	if p.Doc != nil || p.RefreshInterval != 0 || !p.NextRefresh.IsZero() {
		t.Fatalf("closing bound document should stop refresh, got doc=%v interval=%v next=%v",
			p.Doc, p.RefreshInterval, p.NextRefresh)
	}
	a.refreshPluginPopover(true)
	if p.InFlight || !strings.Contains(a.message, "no longer available") {
		t.Fatalf("manual Refresh after closing bound doc should stop cleanly with notice, got inFlight=%v msg=%q",
			p.InFlight, a.message)
	}
}

func TestPluginPopoverOverflowTabStripMouseAndKeyboardVisibility(t *testing.T) {
	a, _ := testApp(t)
	tty, ok := a.screen.Tty()
	if !ok {
		t.Fatal("expected mock tty")
	}
	mt := tty.(vt.MockTerm)
	mt.SetSize(vt.Coord{X: 120, Y: 30})
	a.screen.Sync()

	t1 := strings.Repeat("a", 24)
	t2 := strings.Repeat("b", 24)
	t3 := strings.Repeat("c", 24)
	out := &pluginOutcome{
		id:             "overflow-tabs",
		command:        "show",
		name:           "Overflow Tabs",
		docIndependent: true,
		result: plugin.Result{
			Popover: &plugin.Popover{
				Anchor:    "statusBar",
				Title:     "Overflow Tabs",
				ActiveTab: "t1",
				Tabs: []plugin.PopoverTab{
					{ID: "t1", Title: t1, Kind: "markdown", Text: "Body One"},
					{ID: "t2", Title: t2, Kind: "markdown", Text: "Body Two"},
					{ID: "t3", Title: t3, Kind: "markdown", Text: "Body Three"},
				},
			},
		},
	}

	screenText := func() string {
		w, h := a.screen.Size()
		var b strings.Builder
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				s, _, _ := a.screen.Get(x, y)
				if s == "" {
					b.WriteByte(' ')
				} else {
					b.WriteString(s)
				}
			}
			b.WriteByte('\n')
		}
		return b.String()
	}
	findAction := func(id string) (pluginPopoverActionHit, bool) {
		for _, act := range a.pluginPopover.ActionHits {
			if act.ID == id {
				return act, true
			}
		}
		return pluginPopoverActionHit{}, false
	}
	hasTabHit := func(idx int) bool {
		for _, th := range a.pluginPopover.TabHits {
			if th.Index == idx {
				return true
			}
		}
		return false
	}

	a.openPluginPopover(out)
	a.draw()
	p := a.pluginPopover
	if p == nil {
		t.Fatal("expected popover open")
	}

	// Default width (60) with 3x24-col tabs overflows: clickable ‹ and › controls must exist and active tab 0 is visible.
	prevAct, okPrev := findAction("tab-prev")
	nextAct, okNext := findAction("tab-next")
	if !okPrev || !okNext {
		t.Fatalf("expected overflow tab navigation controls, got actions=%+v", p.ActionHits)
	}
	if !hasTabHit(0) {
		t.Fatalf("expected active tab 0 in TabHits, got %+v", p.TabHits)
	}
	txt := screenText()
	if !strings.Contains(txt, t1) || !strings.Contains(txt, "1/3") || !strings.Contains(txt, "Body One") {
		t.Fatalf("expected tab 1 visible with counter 1/3:\n%s", txt)
	}

	// Clicking › with the mouse navigates to tab 2, then tab 3, making each visible & clickable.
	click(a, nextAct.Rect.X+nextAct.Rect.W/2, nextAct.Rect.Y)
	a.draw()
	if p.ActiveTab != 1 || !hasTabHit(1) {
		t.Fatalf("first › click did not activate/show tab 1: active=%d hits=%+v", p.ActiveTab, p.TabHits)
	}
	txt = screenText()
	if !strings.Contains(txt, t2) || !strings.Contains(txt, "2/3") || !strings.Contains(txt, "Body Two") {
		t.Fatalf("expected tab 2 visible with counter 2/3:\n%s", txt)
	}

	nextAct, _ = findAction("tab-next")
	click(a, nextAct.Rect.X+nextAct.Rect.W/2, nextAct.Rect.Y)
	a.draw()
	if p.ActiveTab != 2 || !hasTabHit(2) {
		t.Fatalf("second › click did not activate/show tab 2: active=%d hits=%+v", p.ActiveTab, p.TabHits)
	}
	txt = screenText()
	if !strings.Contains(txt, t3) || !strings.Contains(txt, "3/3") || !strings.Contains(txt, "Body Three") {
		t.Fatalf("expected tab 3 visible with counter 3/3:\n%s", txt)
	}

	// Clicking ‹ returns to tab 2.
	prevAct, _ = findAction("tab-prev")
	click(a, prevAct.Rect.X+prevAct.Rect.W/2, prevAct.Rect.Y)
	a.draw()
	if p.ActiveTab != 1 || !hasTabHit(1) {
		t.Fatalf("‹ click did not return to tab 1: active=%d hits=%+v", p.ActiveTab, p.TabHits)
	}

	// Keyboard '3' selects tab 3 and keeps its title visible on screen.
	a.key(tcell.NewEventKey(tcell.KeyRune, "3", tcell.ModNone))
	a.draw()
	if p.ActiveTab != 2 || !hasTabHit(2) || !strings.Contains(screenText(), t3) {
		t.Fatalf("keyboard '3' did not keep tab 3 visible: active=%d hits=%+v", p.ActiveTab, p.TabHits)
	}

	// Verify terminal-default palette and ultra-narrow viewport keep active tab visible cleanly.
	if preset, ok := config.FindTheme("terminal-default"); ok {
		a.applyTheme(preset.Theme)
		a.draw()
		assertTerminalBackgrounds(t, a)
	}
	mt.SetSize(vt.Coord{X: 30, Y: 14})
	a.screen.Sync()
	a.draw()
	if a.pluginPopover == nil || !hasTabHit(2) {
		t.Fatalf("narrow viewport lost active tab hit: popover=%v hits=%+v", a.pluginPopover != nil, p.TabHits)
	}
}

func TestSystemMonitorLiveDashboardManualRefreshBypassesPluginCache(t *testing.T) {
	a := examplePluginApp(t, "system-monitor")
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Ready
	})

	cpu23 := 23.0
	mem50 := 50.0
	disk40 := 40.0
	remoteWS := &mockRemoteMetricsBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target: workspace.Target{
			IsRemote:    true,
			User:        "dev",
			Host:        "prod-gpu",
			DisplayHost: "dev@prod-gpu",
			OS:          "linux",
			Arch:        "amd64",
		},
		snap: sysmetrics.Snapshot{
			Timestamp: "2026-12-07 10:00:00",
			Platform:  "linux/amd64",
			Hostname:  "prod-gpu",
			Target:    "dev@prod-gpu",
			Remote:    true,
			CPU:       sysmetrics.CPUSnapshot{Percent: &cpu23, LogicalCores: 8},
			Memory:    sysmetrics.MemSnapshot{TotalBytes: 16 << 30, UsedBytes: 8 << 30, AvailableBytes: 8 << 30, Percent: &mem50},
			Disks:     []sysmetrics.DiskSnapshot{{Path: "/", TotalBytes: 100 << 30, UsedBytes: 40 << 30, AvailableBytes: 60 << 30, Percent: &disk40}},
		},
	}
	a.ws = remoteWS
	a.bumpWorkspaceGeneration()

	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "refresh-interval", 60); err != nil {
		t.Fatal(err)
	}
	a.runPluginCommand("system-monitor", "live-dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		return p != nil && p.Pending && p.Popover != nil && strings.Contains(p.Popover.Tabs[0].Text, "23.0%")
	})

	// Update remote CPU to 87%. Scheduled poll within the 60s interval keeps cached 23.0%.
	cpu87 := 87.0
	remoteWS.mu.Lock()
	remoteWS.snap.CPU.Percent = &cpu87
	remoteWS.mu.Unlock()
	a.clearHostMetricsCache()

	a.runScheduledPluginPopover(a.pluginPopover.NextRefresh)
	waitPluginUI(t, a, func() bool { return a.pluginPopover != nil && !a.pluginPopover.InFlight })
	if !strings.Contains(a.pluginPopover.Popover.Tabs[0].Text, "23.0%") {
		t.Fatalf("background poll ignored 60s refresh-interval:\n%s", a.pluginPopover.Popover.Tabs[0].Text)
	}

	// Clicking Refresh manually bypasses both host and plugin caches -> immediately shows 87.0%.
	a.refreshPluginPopover(true)
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		return p != nil && !p.InFlight && p.Popover != nil && strings.Contains(p.Popover.Tabs[0].Text, "87.0%")
	})

	// Next background poll still respects 60s interval after manual refresh reset last_sample.
	cpu94 := 94.0
	remoteWS.mu.Lock()
	remoteWS.snap.CPU.Percent = &cpu94
	remoteWS.mu.Unlock()
	a.clearHostMetricsCache()
	a.runScheduledPluginPopover(a.pluginPopover.NextRefresh)
	waitPluginUI(t, a, func() bool { return a.pluginPopover != nil && !a.pluginPopover.InFlight })
	if !strings.Contains(a.pluginPopover.Popover.Tabs[0].Text, "87.0%") {
		t.Fatalf("post-manual background poll ignored 60s refresh-interval:\n%s", a.pluginPopover.Popover.Tabs[0].Text)
	}
}

func TestSystemMonitorLocal17DiskPathsPreservesCPUMemoryAndLocalHost(t *testing.T) {
	a := examplePluginApp(t, "system-monitor")
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Ready
	})

	paths := []string{"/"}
	for i := 1; i <= 16; i++ {
		paths = append(paths, fmt.Sprintf("/nonexistent-sunbook-vol-%02d", i))
	}
	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "disk-paths", strings.Join(paths, ",")); err != nil {
		t.Fatal(err)
	}

	a.runPluginCommand("system-monitor", "dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		return p != nil && p.Popover != nil && len(p.Popover.Tabs) == 2
	})
	p := a.pluginPopover
	overview := p.Popover.Tabs[0].Text
	if strings.Contains(p.Popover.Subtitle, "SSH") || strings.Contains(overview, "Remote metrics unavailable") {
		t.Fatalf("local 17-path dashboard falsely showed SSH unavailable: subtitle=%q\n%s", p.Popover.Subtitle, overview)
	}
	if strings.Contains(overview, "| **CPU** | N/A |") || strings.Contains(overview, "| **Memory** | N/A |") {
		t.Fatalf("local 17-path dashboard wiped CPU or Memory:\n%s", overview)
	}
	if !strings.Contains(overview, "`/`") || !strings.Contains(overview, "too many disk paths") {
		t.Fatalf("expected '/' disk stats and disk-scoped overflow error:\n%s", overview)
	}
}

func TestSystemMonitorConsecutiveManualRefreshesCoalesceAndNeverRegress(t *testing.T) {
	a := examplePluginApp(t, "system-monitor")
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Ready
	})

	makeSnap := func(cpu float64) sysmetrics.Snapshot {
		c := cpu
		mem := 50.0
		disk := 40.0
		return sysmetrics.Snapshot{
			Timestamp: "2026-12-07 10:00:00",
			Platform:  "linux/amd64",
			Hostname:  "prod-gpu",
			Target:    "dev@prod-gpu",
			Remote:    true,
			CPU:       sysmetrics.CPUSnapshot{Percent: &c, LogicalCores: 8},
			Memory:    sysmetrics.MemSnapshot{TotalBytes: 16 << 30, UsedBytes: 8 << 30, AvailableBytes: 8 << 30, Percent: &mem},
			Disks:     []sysmetrics.DiskSnapshot{{Path: "/", TotalBytes: 100 << 30, UsedBytes: 40 << 30, AvailableBytes: 60 << 30, Percent: &disk}},
		}
	}

	remoteWS := &mockRemoteMetricsBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target: workspace.Target{
			IsRemote:    true,
			User:        "dev",
			Host:        "prod-gpu",
			DisplayHost: "dev@prod-gpu",
			OS:          "linux",
			Arch:        "amd64",
		},
		snap: makeSnap(20.0),
	}
	a.ws = remoteWS
	a.bumpWorkspaceGeneration()

	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "refresh-interval", 60); err != nil {
		t.Fatal(err)
	}
	a.runPluginCommand("system-monitor", "live-dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		return p != nil && p.Pending && p.Popover != nil && strings.Contains(p.Popover.Tabs[0].Text, "20.0%")
	})

	call1Entered := make(chan struct{})
	call1Release := make(chan struct{})
	var (
		hookMu        sync.Mutex
		refreshCalls  int
		call1Canceled bool
	)
	remoteWS.mu.Lock()
	remoteWS.onSystemMetrics = func(ctx context.Context, _ []string) (sysmetrics.Snapshot, error) {
		hookMu.Lock()
		refreshCalls++
		n := refreshCalls
		hookMu.Unlock()
		if n == 1 {
			close(call1Entered)
			// Simulate a slow backend that ignores ctx cancellation and returns stale 41%.
			<-call1Release
			hookMu.Lock()
			call1Canceled = ctx.Err() != nil
			hookMu.Unlock()
			return makeSnap(41.0), nil
		}
		return makeSnap(91.0), nil
	}
	remoteWS.mu.Unlock()

	// Click #1 starts in-flight fetch (blocked on call1Release).
	a.refreshPluginPopover(true)
	select {
	case <-call1Entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first manual refresh to enter SystemMetrics")
	}

	// Click #2 and Click #3 arrive while Click #1 is still in flight; they must
	// cancel #1 and coalesce into a single queued follow-up refresh.
	a.refreshPluginPopover(true)
	a.refreshPluginPopover(true)
	if !a.pluginPopover.InFlight || !a.pluginPopover.PendingManualRefresh {
		t.Fatalf("expected single in-flight request with coalesced pending manual refresh, got inFlight=%v pending=%v",
			a.pluginPopover.InFlight, a.pluginPopover.PendingManualRefresh)
	}
	hookMu.Lock()
	callsBeforeRelease := refreshCalls
	hookMu.Unlock()
	if callsBeforeRelease != 1 {
		t.Fatalf("expected no concurrent second SystemMetrics call while first is in flight, got %d", callsBeforeRelease)
	}

	// Release slow superseded Call #1 (returns stale 41%); coalesced Call #2 runs next (returns 91%).
	close(call1Release)
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		return p != nil && !p.InFlight && !p.PendingManualRefresh && p.Popover != nil && strings.Contains(p.Popover.Tabs[0].Text, "91.0%")
	})

	hookMu.Lock()
	totalRefreshCalls := refreshCalls
	canceled := call1Canceled
	hookMu.Unlock()
	if !canceled {
		t.Fatal("expected superseded in-flight SystemMetrics context to be canceled")
	}
	if totalRefreshCalls != 2 {
		t.Fatalf("expected 3 rapid clicks to coalesce into 2 backend fetches (initial + 1 queued), got %d", totalRefreshCalls)
	}

	// Subsequent scheduled poll must stay at 91.0% and never regress to stale 41.0%.
	a.runScheduledPluginPopover(a.pluginPopover.NextRefresh)
	waitPluginUI(t, a, func() bool { return a.pluginPopover != nil && !a.pluginPopover.InFlight })
	if !strings.Contains(a.pluginPopover.Popover.Tabs[0].Text, "91.0%") {
		t.Fatalf("auto-poll regressed after consecutive manual refreshes:\n%s", a.pluginPopover.Popover.Tabs[0].Text)
	}
}

func TestHostMetricsCacheIgnoresOutOfOrderStaleWrite(t *testing.T) {
	a := examplePluginApp(t, "system-monitor")
	manifest := a.pluginStatuses[0].Entry.Manifest

	makeSnap := func(cpu float64) sysmetrics.Snapshot {
		c := cpu
		mem := 50.0
		return sysmetrics.Snapshot{
			Timestamp: "2026-12-07 10:00:00",
			Platform:  "linux/amd64",
			Hostname:  "prod-gpu",
			Remote:    true,
			CPU:       sysmetrics.CPUSnapshot{Percent: &c, LogicalCores: 8},
			Memory:    sysmetrics.MemSnapshot{TotalBytes: 16 << 30, UsedBytes: 8 << 30, AvailableBytes: 8 << 30, Percent: &mem},
		}
	}

	slowEntered := make(chan struct{})
	slowRelease := make(chan struct{})
	var callNum int
	var mu sync.Mutex
	remoteWS := &mockRemoteMetricsBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target:       workspace.Target{IsRemote: true, Host: "prod-gpu", DisplayHost: "dev@prod-gpu"},
		onSystemMetrics: func(_ context.Context, _ []string) (sysmetrics.Snapshot, error) {
			mu.Lock()
			callNum++
			n := callNum
			mu.Unlock()
			if n == 1 {
				close(slowEntered)
				<-slowRelease
				return makeSnap(41.0), nil
			}
			return makeSnap(91.0), nil
		},
	}

	slowDone := make(chan struct{})
	go func() {
		defer close(slowDone)
		a.fetchHostMetricsForPluginWithOptions(context.Background(), remoteWS, 1, manifest, nil, true, true)
	}()
	<-slowEntered

	// Newer fetch starts and completes with 91% before older slow fetch finishes.
	fastSnap, fastErr := a.fetchHostMetricsForPluginWithOptions(context.Background(), remoteWS, 1, manifest, nil, true, true)
	if fastErr != "" || fastSnap == nil || fastSnap.CPU.Percent == nil || *fastSnap.CPU.Percent != 91.0 {
		t.Fatalf("unexpected fast fetch result: snap=%+v err=%q", fastSnap, fastErr)
	}

	close(slowRelease)
	<-slowDone

	// Cached read must still return 91.0%, never overwritten by delayed 41.0%.
	cached, cachedErr := a.fetchHostMetricsForPluginWithOptions(context.Background(), remoteWS, 1, manifest, nil, false, true)
	if cachedErr != "" || cached == nil || cached.CPU.Percent == nil || *cached.CPU.Percent != 91.0 {
		t.Fatalf("stale out-of-order fetch overwrote hostMetricsCache: snap=%+v err=%q", cached, cachedErr)
	}
}

func TestSystemMonitorRemote16UniquePlusDuplicateDiskPathUsesCleanedPaths(t *testing.T) {
	a := examplePluginApp(t, "system-monitor")
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool {
		return !a.pluginRefreshing && len(a.pluginStatuses) == 1 && a.pluginStatuses[0].State == plugin.Ready
	})

	cpu73 := 73.0
	mem55 := 55.0
	disk35 := 35.0
	remoteWS := &mockRemoteMetricsBackend{
		LocalBackend: workspace.NewLocalBackend(),
		target: workspace.Target{
			IsRemote:    true,
			User:        "dev",
			Host:        "prod-gpu",
			DisplayHost: "dev@prod-gpu",
			OS:          "linux",
			Arch:        "amd64",
		},
		onSystemMetrics: func(_ context.Context, diskPaths []string) (sysmetrics.Snapshot, error) {
			// Mirror RemoteBackend.SystemMetrics strict validation before deduplication.
			clean, err := sysmetrics.SanitizeDiskPaths(diskPaths)
			if err != nil {
				return sysmetrics.Snapshot{}, err
			}
			disks := make([]sysmetrics.DiskSnapshot, 0, len(clean))
			for _, p := range clean {
				d := disk35
				disks = append(disks, sysmetrics.DiskSnapshot{
					Path:           p,
					TotalBytes:     100 << 30,
					UsedBytes:      35 << 30,
					AvailableBytes: 65 << 30,
					Percent:        &d,
				})
			}
			return sysmetrics.Snapshot{
				Timestamp: "2026-12-07 10:00:00",
				Platform:  "linux/amd64",
				Hostname:  "prod-gpu",
				Target:    "dev@prod-gpu",
				Remote:    true,
				CPU:       sysmetrics.CPUSnapshot{Percent: &cpu73, LogicalCores: 8},
				Memory:    sysmetrics.MemSnapshot{TotalBytes: 16 << 30, UsedBytes: 9 << 30, AvailableBytes: 7 << 30, Percent: &mem55},
				Disks:     disks,
			}, nil
		},
	}
	a.ws = remoteWS
	a.bumpWorkspaceGeneration()

	var configured []string
	for i := 1; i <= sysmetrics.MaxDiskPaths; i++ {
		configured = append(configured, fmt.Sprintf("/mount-%d", i))
	}
	// 17th entry cleans to /mount-1 -> 16 unique valid paths, zero sanitization errors.
	configured = append(configured, "/mount-1/.")
	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "disk-paths", strings.Join(configured, ",")); err != nil {
		t.Fatal(err)
	}

	a.runPluginCommand("system-monitor", "dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPopover
		return p != nil && p.Popover != nil && len(p.Popover.Tabs) == 2
	})

	remoteWS.mu.Lock()
	sent := append([]string(nil), remoteWS.lastPaths...)
	remoteWS.mu.Unlock()
	if len(sent) != sysmetrics.MaxDiskPaths {
		t.Fatalf("expected %d cleaned disk paths sent to remote backend, got %d: %#v", sysmetrics.MaxDiskPaths, len(sent), sent)
	}
	for i, p := range sent {
		want := fmt.Sprintf("/mount-%d", i+1)
		if p != want {
			t.Fatalf("remote diskPaths[%d] = %q, want %q", i, p, want)
		}
	}

	overview := a.pluginPopover.Popover.Tabs[0].Text
	if strings.Contains(overview, "Remote metrics unavailable") || strings.Contains(overview, "too many disk paths") {
		t.Fatalf("unexpected remote metrics error for 16 unique + 1 duplicate path:\n%s", overview)
	}
	if !strings.Contains(overview, "73.0%") || !strings.Contains(overview, "55.0%") || !strings.Contains(overview, "`/mount-16`") {
		t.Fatalf("expected populated remote CPU/Memory/Disk metrics:\n%s", overview)
	}
}
