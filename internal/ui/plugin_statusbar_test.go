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

	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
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
	a.applyPluginStatusBarResult("system-monitor", "status-bar", a.pluginSettingsGen("system-monitor"), &plugin.StatusBarResult{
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

	// Open Live Dashboard with default status-format="full".
	a.execute("plugin.system-monitor/live-dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPreview()
		return p != nil && p.Outcome != nil && p.Outcome.result.Pending && p.Outcome.invocation != nil
	})
	p := a.pluginPreview()
	if p.Outcome.invocation.Settings["status-format"] != "full" {
		t.Fatalf("expected live dashboard snapshot settings to capture full format, got %v", p.Outcome.invocation.Settings)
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

	// Let multiple 250ms Live Dashboard poll ticks complete using its original "full" snapshot.
	deadline := time.Now().Add(700 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case f := <-a.updates:
			f()
		case <-a.plugins.Changes:
			a.updatePluginCommands()
		case <-time.After(20 * time.Millisecond):
		}
	}

	// Live Dashboard still retains its original captured invocation settings snapshot.
	if p.Outcome.invocation == nil || p.Outcome.invocation.Settings["status-format"] != "full" {
		t.Fatalf("expected live dashboard to retain its original settings snapshot, got %+v", p.Outcome.invocation)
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
	a.applyPluginStatusBarResult("system-monitor", "live-dashboard", p.Outcome.settingsGen, &plugin.StatusBarResult{
		Text: "CPU 99% · MEM 99% · DISK 99%",
	})
	if !strings.HasPrefix(a.pluginStatusBars[key].Text, "C:") {
		t.Fatalf("stale settingsGen unexpectedly updated status bar: %q", a.pluginStatusBars[key].Text)
	}
	a.closePluginSplit()
}

type mockRemoteMetricsBackend struct {
	*workspace.LocalBackend
	target workspace.Target

	mu        sync.Mutex
	snap      sysmetrics.Snapshot
	err       error
	calls     int
	lastPaths []string
}

func (m *mockRemoteMetricsBackend) Target() workspace.Target { return m.target }

func (m *mockRemoteMetricsBackend) SystemMetrics(_ context.Context, diskPaths []string) (sysmetrics.Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.lastPaths = append([]string(nil), diskPaths...)
	if m.err != nil {
		return sysmetrics.Snapshot{}, m.err
	}
	return m.snap, nil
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

	// Open Dashboard -> displays remote SSH host & /data mount.
	a.runPluginCommand("system-monitor", "dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPreview()
		return p != nil && p.StaticBuffer != nil && strings.Contains(p.StaticBuffer.String(), "SSH dev@prod-gpu")
	})
	if !strings.Contains(a.pluginPreview().StaticBuffer.String(), "`/data`") {
		t.Fatalf("remote dashboard missing /data mount:\n%s", a.pluginPreview().StaticBuffer.String())
	}
	a.closePluginSplit()

	// Live Dashboard polls refresh remote metrics when server value changes.
	if err := a.savePluginSetting(a.pluginStatuses[0].Entry.Manifest, "refresh-interval", 1); err != nil {
		t.Fatal(err)
	}
	a.runPluginCommand("system-monitor", "live-dashboard")
	waitPluginUI(t, a, func() bool {
		p := a.pluginPreview()
		return p != nil && p.Outcome != nil && p.Outcome.result.Pending && strings.Contains(p.StaticBuffer.String(), "77.0%")
	})
	cpu88 := 88.0
	remoteWS.mu.Lock()
	remoteWS.snap.CPU.Percent = &cpu88
	remoteWS.mu.Unlock()
	a.clearHostMetricsCache()
	waitPluginUI(t, a, func() bool {
		p := a.pluginPreview()
		return p != nil && p.StaticBuffer != nil && strings.Contains(p.StaticBuffer.String(), "88.0%")
	})
	a.closePluginSplit()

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
		p := a.pluginPreview()
		st := a.pluginStatusBars[sbKey]
		return p != nil && p.Outcome != nil && p.Outcome.result.Pending &&
			strings.Contains(p.StaticBuffer.String(), "77.0%") &&
			st != nil && st.HasValue && strings.Contains(st.Text, "CPU 77%")
	})

	// Reconnect bumps workspaceGen while live-dashboard is open with a 60s
	// refresh-interval; the very first post-reconnect poll writeback must
	// invalidate the plugin cache and refresh both preview and status bar with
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

	waitPluginUI(t, a, func() bool {
		st := a.pluginStatusBars[sbKey]
		return st != nil && st.HasValue
	})
	st := a.pluginStatusBars[sbKey]
	p := a.pluginPreview()
	if p == nil || p.Outcome == nil || p.Outcome.workspaceGen != newGen {
		t.Fatalf("expected live preview on workspaceGen %d, got %+v", newGen, p)
	}
	if !strings.Contains(st.Text, "CPU 91%") || strings.Contains(st.Text, "CPU 77%") {
		t.Fatalf("first post-reconnect status bar writeback published stale sample: %q", st.Text)
	}
	if p.StaticBuffer == nil || !strings.Contains(p.StaticBuffer.String(), "91.0%") || strings.Contains(p.StaticBuffer.String(), "77.0%") {
		t.Fatalf("first post-reconnect preview published stale sample:\n%s", p.StaticBuffer.String())
	}
	a.closePluginSplit()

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
