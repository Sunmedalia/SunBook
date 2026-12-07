package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

type stubCollector struct {
	snap systemSnapshot
}

func (s stubCollector) Collect(_ []string) systemSnapshot { return s.snap }

func TestMetricParsersAndDeltas(t *testing.T) {
	// Linux /proc/stat delta
	p1 := parseProcStat("cpu  100 0 50 850 0 0 0 0\ncpu0 50 0 25 425 0 0 0 0\n")
	p2 := parseProcStat("cpu  150 0 75 975 0 0 0 0\ncpu0 75 0 50 475 0 0 0 0\n")
	cpu, ok := computeLinuxCPUDelta(p1, p2)
	if !ok || cpu.Percent == nil || *cpu.Percent != 37.5 || len(cpu.PerCore) != 1 || cpu.PerCore[0].Percent != 50.0 {
		t.Fatalf("unexpected linux cpu delta: %+v ok=%v", cpu, ok)
	}

	// Darwin Mach tick delta
	d1 := []darwinCoreTicks{{user: 100, system: 50, idle: 850, nice: 0}}
	d2 := []darwinCoreTicks{{user: 150, system: 100, idle: 950, nice: 0}}
	dcpu, ok := computeDarwinCPUDelta(d1, d2)
	if !ok || dcpu.Percent == nil || *dcpu.Percent != 50.0 || len(dcpu.PerCore) != 1 {
		t.Fatalf("unexpected darwin cpu delta: %+v ok=%v", dcpu, ok)
	}

	// Linux /proc/meminfo
	mem, err := parseProcMeminfo("MemTotal:       16384000 kB\nMemAvailable:    8192000 kB\nCached:          1024000 kB\nSwapTotal:       2048000 kB\nSwapFree:        1024000 kB\n")
	if err != nil || mem.Percent == nil || *mem.Percent != 50.0 || mem.SwapUsedBytes != 1024000*1024 {
		t.Fatalf("unexpected proc meminfo: %+v err=%v", mem, err)
	}

	// Darwin vm_stat
	vmText := "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nAnonymous pages: 200000.\nPages purgeable: 10000.\nPages wired down: 50000.\nPages occupied by compressor: 10000.\nFile-backed pages: 40000.\n"
	dmem := parseVMStat(vmText, 16*1024*1024*1024)
	if dmem.UsedBytes == 0 || dmem.Percent == nil || dmem.Source != "vm_stat" {
		t.Fatalf("unexpected vm_stat parse: %+v", dmem)
	}

	// Mount parsers
	dMounts := parseDFMountsDarwin("Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/disk3s1 100 50 50 50% /\ndevfs 1 1 0 100% /dev\n/dev/disk4s1 100 20 80 20% /Volumes/Data\n")
	if len(dMounts) != 2 || dMounts[0] != "/" || dMounts[1] != "/Volumes/Data" {
		t.Fatalf("unexpected darwin df mounts: %v", dMounts)
	}
	lMounts := parseLinuxMounts("/dev/nvme0n1p2 / ext4 rw 0 0\ntmpfs /run tmpfs rw 0 0\n/dev/sdb1 /mnt/My\\040Disk ext4 rw 0 0\n")
	if len(lMounts) != 2 || lMounts[1] != "/mnt/My Disk" {
		t.Fatalf("unexpected linux mounts: %v", lMounts)
	}
}

func TestSystemMonitorCommandsAndLiveWindow(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	load := [3]float64{1.25, 1.10, 0.95}
	snap := systemSnapshot{
		Timestamp: "2026-12-04 10:00:00",
		Platform:  "TestOS (arm64)",
		CPU: cpuSnapshot{
			Percent:       floatPtr(82.0),
			UserPercent:   floatPtr(62.0),
			SystemPercent: floatPtr(20.0),
			IdlePercent:   floatPtr(18.0),
			LogicalCores:  8,
			PhysicalCores: 4,
			LoadAvg:       &load,
			PerCore:       []coreUsage{{Core: 0, Percent: 82.0, UserPercent: 62.0, SystemPercent: 20.0, IdlePercent: 18.0}},
		},
		Memory: memSnapshot{
			TotalBytes:     16 << 30,
			UsedBytes:      8 << 30,
			AvailableBytes: 8 << 30,
			Percent:        floatPtr(50.0),
		},
		Disks: []diskSnapshot{{
			Path:           "/",
			TotalBytes:     500 << 30,
			UsedBytes:      250 << 30,
			AvailableBytes: 250 << 30,
			Percent:        floatPtr(50.0),
		}},
	}

	p, _ := createPlugin(stubCollector{snap: snap}, func() time.Time { return now })
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"statusbar.v1", "preview.markdown", "preview.markdown.static", "preview.markdown.poll"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	// Status bar should trigger warning tone at 82% (>= 75%).
	rawSB, _ := json.Marshal(map[string]any{"command": "status-bar"})
	gotSB, err := p.Dispatch("execute", rawSB)
	if err != nil {
		t.Fatalf("status-bar failed: %v", err)
	}
	resSB := gotSB.(sunbookplugin.Result)
	if resSB.StatusBar == nil || resSB.StatusBar.Tone != "warning" || !strings.Contains(resSB.StatusBar.Text, "CPU 82%") {
		t.Fatalf("unexpected status bar: %+v", resSB.StatusBar)
	}

	// Dashboard renders static Markdown split.
	rawDash, _ := json.Marshal(map[string]any{"command": "dashboard"})
	gotDash, err := p.Dispatch("execute", rawDash)
	if err != nil {
		t.Fatalf("dashboard failed: %v", err)
	}
	resDash := gotDash.(sunbookplugin.Result)
	if resDash.Preview == nil || resDash.Preview.Mode != "static" || !strings.Contains(resDash.Preview.Text, "# System Monitor") {
		t.Fatalf("unexpected dashboard: %+v", resDash)
	}

	// Live dashboard returns pending=true until live-duration elapses.
	rawLive, _ := json.Marshal(map[string]any{"command": "live-dashboard", "settings": map[string]any{"live-duration": 10}})
	gotLive1, err := p.Dispatch("execute", rawLive)
	if err != nil || !gotLive1.(sunbookplugin.Result).Pending {
		t.Fatalf("expected live pending=true: %+v err=%v", gotLive1, err)
	}
	now = now.Add(11 * time.Second)
	gotLive2, err := p.Dispatch("execute", rawLive)
	if err != nil || gotLive2.(sunbookplugin.Result).Pending {
		t.Fatalf("expected live watch to pause after 10s: %+v err=%v", gotLive2, err)
	}
}

func TestRealCollectorProducesMetrics(t *testing.T) {
	col := newMetricsCollector(20 * time.Millisecond)
	snap := col.Collect(nil)
	if snap.CPU.LogicalCores < 1 || snap.Memory.TotalBytes == 0 || len(snap.Disks) == 0 {
		t.Fatalf("real collector returned incomplete metrics: %+v", snap)
	}
}

type panickingCollector struct{}

func (panickingCollector) Collect(_ []string) systemSnapshot {
	panic("local collector must not be called when Remote-SSH metrics are supplied or errored")
}

func TestRemoteHostMetricsAndNoLocalFallback(t *testing.T) {
	now := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	p, _ := createPlugin(panickingCollector{}, func() time.Time { return now })
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"statusbar.v1", "preview.markdown", "preview.markdown.static", "preview.markdown.poll", "host.metrics.v1", "workspace.context.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	// 1. Remote hostMetrics renders SSH host data and labels without touching local collector.
	remotePayload := map[string]any{
		"command": "status-bar",
		"workspace": map[string]any{
			"isRemote": true,
			"host":     "dev@gpu-node",
			"os":       "linux",
			"arch":     "amd64",
		},
		"hostMetrics": map[string]any{
			"timestamp": "2026-12-06 18:00:00",
			"platform":  "linux/amd64",
			"hostname":  "gpu-node",
			"target":    "dev@gpu-node",
			"remote":    true,
			"cpu":       map[string]any{"percent": 77.0, "logicalCores": 32},
			"memory":    map[string]any{"totalBytes": 64 << 30, "usedBytes": 32 << 30, "availableBytes": 32 << 30, "percent": 50.0},
			"disks":     []map[string]any{{"path": "/data", "totalBytes": 1000 << 30, "usedBytes": 640 << 30, "availableBytes": 360 << 30, "percent": 64.0}},
		},
	}
	raw, _ := json.Marshal(remotePayload)
	gotSB, rpcErr := p.Dispatch("execute", raw)
	if rpcErr != nil {
		t.Fatalf("remote status-bar failed: %v", rpcErr)
	}
	sb := gotSB.(sunbookplugin.Result).StatusBar
	if sb == nil || sb.Text != "CPU 77% · MEM 50% · DISK 64%" || sb.Tone != "warning" || !strings.Contains(sb.Tooltip, "[SSH: dev@gpu-node]") {
		t.Fatalf("unexpected remote status bar: %+v", sb)
	}

	remotePayload["command"] = "dashboard"
	rawDash, _ := json.Marshal(remotePayload)
	gotDash, rpcErr := p.Dispatch("execute", rawDash)
	if rpcErr != nil {
		t.Fatalf("remote dashboard failed: %v", rpcErr)
	}
	dashText := gotDash.(sunbookplugin.Result).Preview.Text
	if !strings.Contains(dashText, "SSH dev@gpu-node") || !strings.Contains(dashText, "`/data`") {
		t.Fatalf("remote dashboard missing SSH target or disk:\n%s", dashText)
	}

	// 2. Remote error or missing metrics on remote workspace must show N/A, never local metrics.
	errPayload := map[string]any{
		"command": "status-bar",
		"workspace": map[string]any{
			"isRemote": true,
			"host":     "dev@old-box",
			"os":       "linux",
			"arch":     "amd64",
		},
		"hostMetricsError": "Remote SunBook server does not support system metrics",
	}
	rawErrSB, _ := json.Marshal(errPayload)
	gotErrSB, rpcErr := p.Dispatch("execute", rawErrSB)
	if rpcErr != nil {
		t.Fatalf("remote error status-bar failed: %v", rpcErr)
	}
	errSB := gotErrSB.(sunbookplugin.Result).StatusBar
	if errSB == nil || errSB.Text != "CPU N/A · MEM N/A · DISK N/A" || errSB.Tone != "muted" || !strings.Contains(errSB.Tooltip, "[SSH: dev@old-box]") {
		t.Fatalf("unexpected remote error status bar: %+v", errSB)
	}

	errPayload["command"] = "dashboard"
	rawErrDash, _ := json.Marshal(errPayload)
	gotErrDash, rpcErr := p.Dispatch("execute", rawErrDash)
	if rpcErr != nil {
		t.Fatalf("remote error dashboard failed: %v", rpcErr)
	}
	if !strings.Contains(gotErrDash.(sunbookplugin.Result).Preview.Text, "Remote metrics unavailable") {
		t.Fatalf("remote error dashboard missing explanation:\n%s", gotErrDash.(sunbookplugin.Result).Preview.Text)
	}
}

func TestLiveDashboardInvalidatesCacheOnWorkspaceGenerationChange(t *testing.T) {
	now := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	p, _ := createPlugin(panickingCollector{}, func() time.Time { return now })
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"statusbar.v1", "preview.markdown", "preview.markdown.static", "preview.markdown.poll", "host.metrics.v1", "workspace.context.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	makePayload := func(gen uint64, cpu *float64, errMsg string) []byte {
		payload := map[string]any{
			"command":  "live-dashboard",
			"settings": map[string]any{"refresh-interval": 60, "live-duration": 60},
			"workspace": map[string]any{
				"isRemote":   true,
				"host":       "dev@gpu-node",
				"os":         "linux",
				"arch":       "amd64",
				"generation": gen,
			},
		}
		if cpu != nil {
			payload["hostMetrics"] = map[string]any{
				"timestamp": "2026-12-06 18:00:00",
				"platform":  "linux/amd64",
				"hostname":  "gpu-node",
				"target":    "dev@gpu-node",
				"remote":    true,
				"cpu":       map[string]any{"percent": *cpu, "logicalCores": 16},
				"memory":    map[string]any{"totalBytes": 32 << 30, "usedBytes": 16 << 30, "availableBytes": 16 << 30, "percent": 50.0},
				"disks":     []map[string]any{{"path": "/", "totalBytes": 100 << 30, "usedBytes": 40 << 30, "availableBytes": 60 << 30, "percent": 40.0}},
			}
		}
		if errMsg != "" {
			payload["hostMetricsError"] = errMsg
		}
		raw, _ := json.Marshal(payload)
		return raw
	}

	cpu77, cpu85, cpu91, cpu42 := 77.0, 85.0, 91.0, 42.0
	r1, rpcErr := p.Dispatch("execute", makePayload(1, &cpu77, ""))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	res1 := r1.(sunbookplugin.Result)
	if !strings.Contains(res1.Preview.Text, "77.0%") || res1.StatusBar == nil || !strings.Contains(res1.StatusBar.Text, "CPU 77%") {
		t.Fatalf("unexpected initial live-dashboard result: sb=%+v\n%s", res1.StatusBar, res1.Preview.Text)
	}

	// Same generation within 60s refresh-interval keeps cached 77%.
	now = now.Add(2 * time.Second)
	r2, rpcErr := p.Dispatch("execute", makePayload(1, &cpu85, ""))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	res2 := r2.(sunbookplugin.Result)
	if !strings.Contains(res2.Preview.Text, "77.0%") || res2.StatusBar == nil || !strings.Contains(res2.StatusBar.Text, "CPU 77%") {
		t.Fatalf("expected steady-state refresh-interval cache within same generation, got sb=%+v", res2.StatusBar)
	}

	// Reconnect bumps workspace generation on the same SSH host -> immediate cache invalidation!
	now = now.Add(250 * time.Millisecond)
	r3, rpcErr := p.Dispatch("execute", makePayload(2, &cpu91, ""))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	res3 := r3.(sunbookplugin.Result)
	if !strings.Contains(res3.Preview.Text, "91.0%") || strings.Contains(res3.Preview.Text, "77.0%") || res3.StatusBar == nil || !strings.Contains(res3.StatusBar.Text, "CPU 91%") {
		t.Fatalf("reconnect generation bump failed to invalidate live cache: sb=%+v\n%s", res3.StatusBar, res3.Preview.Text)
	}

	// Remote metrics failure & subsequent recovery within refresh-interval update immediately.
	r4, rpcErr := p.Dispatch("execute", makePayload(2, nil, "RPC timeout"))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	res4 := r4.(sunbookplugin.Result)
	if !strings.Contains(res4.Preview.Text, "Remote metrics unavailable") || res4.StatusBar == nil || !strings.Contains(res4.StatusBar.Text, "CPU N/A") {
		t.Fatalf("remote metrics error was masked by live cache: sb=%+v\n%s", res4.StatusBar, res4.Preview.Text)
	}

	r5, rpcErr := p.Dispatch("execute", makePayload(2, &cpu42, ""))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	res5 := r5.(sunbookplugin.Result)
	if !strings.Contains(res5.Preview.Text, "42.0%") || res5.StatusBar == nil || !strings.Contains(res5.StatusBar.Text, "CPU 42%") {
		t.Fatalf("remote metrics recovery was masked by cached error: sb=%+v\n%s", res5.StatusBar, res5.Preview.Text)
	}
}

func TestLiveDashboardPartialMemoryErrorAndSameHostReconnectDeadline(t *testing.T) {
	start := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	now := start
	p, _ := createPlugin(panickingCollector{}, func() time.Time { return now })
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"statusbar.v1", "preview.markdown", "preview.markdown.static", "preview.markdown.poll", "host.metrics.v1", "workspace.context.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	makePayload := func(gen uint64, cpu *float64, memErr, rpcErrMsg string) []byte {
		payload := map[string]any{
			"command":  "live-dashboard",
			"settings": map[string]any{"refresh-interval": 60, "live-duration": 60},
			"workspace": map[string]any{
				"isRemote":   true,
				"host":       "dev@gpu-node",
				"os":         "linux",
				"arch":       "amd64",
				"generation": gen,
			},
		}
		if cpu != nil {
			mem := map[string]any{"totalBytes": 32 << 30, "usedBytes": 16 << 30, "availableBytes": 16 << 30, "percent": 50.0}
			if memErr != "" {
				mem = map[string]any{"error": memErr}
			}
			payload["hostMetrics"] = map[string]any{
				"timestamp": "2026-12-06 18:00:00",
				"platform":  "linux/amd64",
				"hostname":  "gpu-node",
				"target":    "dev@gpu-node",
				"remote":    true,
				"cpu":       map[string]any{"percent": *cpu, "logicalCores": 16},
				"memory":    mem,
				"disks":     []map[string]any{{"path": "/", "totalBytes": 100 << 30, "usedBytes": 40 << 30, "availableBytes": 60 << 30, "percent": 40.0}},
			}
		}
		if rpcErrMsg != "" {
			payload["hostMetricsError"] = rpcErrMsg
		}
		raw, _ := json.Marshal(payload)
		return raw
	}

	// 1. Successful RPC with partial memory collector error -> retains refresh-interval caching,
	//    then immediately surfaces a real RPC timeout, then immediately recovers.
	cpu77, cpu85, cpu42, cpu91, cpu95 := 77.0, 85.0, 42.0, 91.0, 95.0
	r1, err := p.Dispatch("execute", makePayload(1, &cpu77, "read /proc/meminfo: permission denied", ""))
	if err != nil {
		t.Fatal(err)
	}
	res1 := r1.(sunbookplugin.Result)
	if res1.StatusBar == nil || res1.StatusBar.Text != "CPU 77% · MEM N/A · DISK 40%" {
		t.Fatalf("unexpected partial-error status bar: %+v", res1.StatusBar)
	}

	now = start.Add(2 * time.Second)
	r2, err := p.Dispatch("execute", makePayload(1, &cpu85, "read /proc/meminfo: permission denied", ""))
	if err != nil {
		t.Fatal(err)
	}
	res2 := r2.(sunbookplugin.Result)
	if res2.StatusBar == nil || res2.StatusBar.Text != "CPU 77% · MEM N/A · DISK 40%" {
		t.Fatalf("partial memory error broke refresh-interval caching: %+v", res2.StatusBar)
	}

	now = start.Add(4 * time.Second)
	r3, err := p.Dispatch("execute", makePayload(1, nil, "", "RPC timeout"))
	if err != nil {
		t.Fatal(err)
	}
	res3 := r3.(sunbookplugin.Result)
	if res3.StatusBar == nil || res3.StatusBar.Text != "CPU N/A · MEM N/A · DISK N/A" || !strings.Contains(res3.Preview.Text, "Remote metrics unavailable: RPC timeout") {
		t.Fatalf("real RPC timeout was masked by cached partial memory error: sb=%+v\n%s", res3.StatusBar, res3.Preview.Text)
	}

	now = start.Add(6 * time.Second)
	r4, err := p.Dispatch("execute", makePayload(1, &cpu42, "read /proc/meminfo: permission denied", ""))
	if err != nil {
		t.Fatal(err)
	}
	res4 := r4.(sunbookplugin.Result)
	if res4.StatusBar == nil || res4.StatusBar.Text != "CPU 42% · MEM N/A · DISK 40%" {
		t.Fatalf("recovery after RPC timeout did not refresh immediately: %+v", res4.StatusBar)
	}

	// 2. Reconnect on the same SSH host at t=59s invalidates the cached sample
	//    without extending live-duration (60s), so t=61s pauses cleanly.
	now = start.Add(59 * time.Second)
	r5, err := p.Dispatch("execute", makePayload(2, &cpu91, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	res5 := r5.(sunbookplugin.Result)
	if !res5.Pending || res5.StatusBar == nil || !strings.Contains(res5.StatusBar.Text, "CPU 91%") || !strings.Contains(res5.Preview.Text, "`1s` remaining") {
		t.Fatalf("reconnect at 59s should refresh sample and keep 1s remaining: pending=%v sb=%+v\n%s", res5.Pending, res5.StatusBar, res5.Preview.Text)
	}

	now = start.Add(61 * time.Second)
	r6, err := p.Dispatch("execute", makePayload(2, &cpu95, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	res6 := r6.(sunbookplugin.Result)
	if res6.Pending || !strings.Contains(res6.Preview.Text, "Live watch paused after 60s") {
		t.Fatalf("expected live watch to pause at 61s after same-host reconnect at 59s: pending=%v\n%s", res6.Pending, res6.Preview.Text)
	}
}

func TestPopoverModeWithTop3TabAndRemoteProcesses(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 45, 12, 0, time.UTC)
	p, _ := createPlugin(panickingCollector{}, func() time.Time { return now })
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"statusbar.v1", "popover.v1", "preview.markdown", "preview.markdown.static", "preview.markdown.poll", "host.metrics.v1", "workspace.context.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	payload := map[string]any{
		"command": "dashboard",
		"workspace": map[string]any{
			"isRemote": true,
			"host":     "dev@gpu-node",
			"os":       "linux",
			"arch":     "amd64",
		},
		"hostMetrics": map[string]any{
			"timestamp": "2026-12-07 09:45:12",
			"platform":  "linux/amd64",
			"hostname":  "gpu-node",
			"target":    "dev@gpu-node",
			"remote":    true,
			"cpu":       map[string]any{"percent": 62.5, "logicalCores": 16},
			"memory":    map[string]any{"totalBytes": 32 << 30, "usedBytes": 16 << 30, "availableBytes": 16 << 30, "percent": 50.0},
			"disks":     []map[string]any{{"path": "/data", "totalBytes": 500 << 30, "usedBytes": 200 << 30, "availableBytes": 300 << 30, "percent": 40.0}},
			"topCpu": []map[string]any{
				{"pid": 1001, "name": "python3", "cpuPercent": 98.4, "memPercent": 12.1, "memBytes": 4 << 30},
				{"pid": 1002, "name": "gopls", "cpuPercent": 24.5, "memPercent": 3.2, "memBytes": 1 << 30},
				{"pid": 1003, "name": "node", "cpuPercent": 11.0, "memPercent": 2.0, "memBytes": 512 << 20},
				{"pid": 1004, "name": "ignored-4th", "cpuPercent": 1.0, "memPercent": 0.1, "memBytes": 10 << 20},
			},
			"topMemory": []map[string]any{
				{"pid": 2001, "name": "postgres", "cpuPercent": 4.2, "memPercent": 25.0, "memBytes": 8 << 30},
				{"pid": 1001, "name": "python3", "cpuPercent": 98.4, "memPercent": 12.5, "memBytes": 4 << 30},
				{"pid": 2003, "name": "redis-server", "cpuPercent": 1.5, "memPercent": 6.2, "memBytes": 2 << 30},
			},
		},
	}
	raw, _ := json.Marshal(payload)
	got, rpcErr := p.Dispatch("execute", raw)
	if rpcErr != nil {
		t.Fatalf("popover dashboard failed: %v", rpcErr)
	}
	res := got.(sunbookplugin.Result)
	if res.Preview != nil {
		t.Fatalf("expected nil Preview when popover.v1 is advertised, got %+v", res.Preview)
	}
	if res.Popover == nil || res.Popover.Anchor != "statusBar" || res.Popover.RefreshSeconds != 2 {
		t.Fatalf("unexpected popover envelope: %+v", res.Popover)
	}
	if !strings.Contains(res.Popover.Subtitle, "SSH dev@gpu-node") {
		t.Fatalf("expected SSH target in popover subtitle, got %q", res.Popover.Subtitle)
	}
	if len(res.Popover.Tabs) != 2 || res.Popover.Tabs[0].ID != "overview" || res.Popover.Tabs[1].ID != "top" || res.Popover.Tabs[1].Title != "Top 3" {
		t.Fatalf("unexpected popover tabs: %+v", res.Popover.Tabs)
	}
	overview := res.Popover.Tabs[0].Text
	if !strings.Contains(overview, "62.5%") || !strings.Contains(overview, "`/data`") {
		t.Fatalf("unexpected overview tab:\n%s", overview)
	}
	topText := res.Popover.Tabs[1].Text
	for _, want := range []string{"### Top 3 CPU", "python3", "98.4%", "gopls", "node", "### Top 3 Memory", "postgres", "8.0 GiB", "redis-server"} {
		if !strings.Contains(topText, want) {
			t.Fatalf("Top 3 tab missing %q:\n%s", want, topText)
		}
	}
	if strings.Contains(topText, "ignored-4th") {
		t.Fatalf("Top 3 tab must cap at 3 entries:\n%s", topText)
	}

	// live-dashboard also renders Popover with Pending=true.
	payload["command"] = "live-dashboard"
	rawLive, _ := json.Marshal(payload)
	gotLive, rpcErr := p.Dispatch("execute", rawLive)
	if rpcErr != nil {
		t.Fatalf("popover live-dashboard failed: %v", rpcErr)
	}
	resLive := gotLive.(sunbookplugin.Result)
	if !resLive.Pending || resLive.Preview != nil || resLive.Popover == nil || len(resLive.Popover.Tabs) != 2 {
		t.Fatalf("unexpected live-dashboard popover result: %+v", resLive)
	}
}

func TestLiveDashboardManualRefreshBypassesCacheAndLocalHostErrorDoesNotFakeSSH(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	localCPU := 24.8
	localMem := 65.0
	col := stubCollector{snap: systemSnapshot{
		Timestamp: "2026-12-07 10:00:00",
		Platform:  "Darwin (arm64)",
		CPU:       cpuSnapshot{Percent: &localCPU, LogicalCores: 8},
		Memory:    memSnapshot{TotalBytes: 16 << 30, UsedBytes: 10 << 30, AvailableBytes: 6 << 30, Percent: &localMem},
	}}
	p, _ := createPlugin(col, func() time.Time { return now })
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"statusbar.v1", "popover.v1", "host.metrics.v1", "workspace.context.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	makeLive := func(cpuPct float64, manual bool) sunbookplugin.Result {
		payload := map[string]any{
			"command":       "live-dashboard",
			"manualRefresh": manual,
			"settings":      map[string]any{"refresh-interval": 60, "live-duration": 110},
			"workspace":     map[string]any{"isRemote": true, "host": "dev@gpu-node", "os": "linux", "arch": "amd64", "generation": 1},
			"hostMetrics": map[string]any{
				"timestamp": "2026-12-07 10:00:00",
				"platform":  "linux/amd64",
				"target":    "dev@gpu-node",
				"remote":    true,
				"cpu":       map[string]any{"percent": cpuPct, "logicalCores": 8},
				"memory":    map[string]any{"totalBytes": 16 << 30, "usedBytes": 8 << 30, "availableBytes": 8 << 30, "percent": 50.0},
			},
		}
		raw, _ := json.Marshal(payload)
		got, err := p.Dispatch("execute", raw)
		if err != nil {
			t.Fatalf("live-dashboard failed: %v", err)
		}
		return got.(sunbookplugin.Result)
	}

	r1 := makeLive(23.0, true)
	if !strings.Contains(r1.Popover.Tabs[0].Text, "23.0%") {
		t.Fatalf("expected 23.0%% initial sample:\n%s", r1.Popover.Tabs[0].Text)
	}
	// Background poll within 60s keeps cached 23.0%.
	now = now.Add(1 * time.Second)
	r2 := makeLive(87.0, false)
	if !strings.Contains(r2.Popover.Tabs[0].Text, "23.0%") {
		t.Fatalf("expected background poll to honor 60s interval:\n%s", r2.Popover.Tabs[0].Text)
	}
	// Manual refresh bypasses cache immediately -> 87.0%.
	r3 := makeLive(87.0, true)
	if !strings.Contains(r3.Popover.Tabs[0].Text, "87.0%") {
		t.Fatalf("expected manualRefresh to bypass cache and show 87.0%%:\n%s", r3.Popover.Tabs[0].Text)
	}
	// Subsequent background poll within 60s keeps 87.0%.
	now = now.Add(1 * time.Second)
	r4 := makeLive(95.0, false)
	if !strings.Contains(r4.Popover.Tabs[0].Text, "87.0%") {
		t.Fatalf("expected next background poll to honor 60s interval:\n%s", r4.Popover.Tabs[0].Text)
	}

	// Local workspace with hostMetricsError must fall back to local metrics rather than faking SSH unavailable.
	localRaw, _ := json.Marshal(map[string]any{
		"command":          "dashboard",
		"workspace":        map[string]any{"isRemote": false, "os": "darwin", "arch": "arm64"},
		"hostMetricsError": "too many disk paths (max 16)",
	})
	gotLocal, err := p.Dispatch("execute", localRaw)
	if err != nil {
		t.Fatalf("local dashboard with hostMetricsError failed: %v", err)
	}
	localRes := gotLocal.(sunbookplugin.Result)
	if strings.Contains(localRes.Popover.Subtitle, "SSH") || strings.Contains(localRes.Popover.Tabs[0].Text, "Remote metrics unavailable") {
		t.Fatalf("local workspace falsely reported SSH unavailable: sub=%q\n%s", localRes.Popover.Subtitle, localRes.Popover.Tabs[0].Text)
	}
	if !strings.Contains(localRes.Popover.Tabs[0].Text, "24.8%") {
		t.Fatalf("local fallback did not preserve local CPU/Memory:\n%s", localRes.Popover.Tabs[0].Text)
	}
}
