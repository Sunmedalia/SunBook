package sysmetrics

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCollectorCollectReturnsValidSnapshot(t *testing.T) {
	col := NewCollector(10 * time.Millisecond)
	snap1 := col.Collect(nil)
	if snap1.Timestamp == "" || snap1.Platform == "" {
		t.Fatalf("missing timestamp/platform: %+v", snap1)
	}
	if snap1.CPU.LogicalCores <= 0 {
		t.Fatalf("expected positive LogicalCores, got %+v", snap1.CPU)
	}
	if snap1.Memory.TotalBytes == 0 {
		t.Fatalf("expected positive Memory.TotalBytes, got %+v", snap1.Memory)
	}
	if len(snap1.Disks) == 0 {
		t.Fatalf("expected at least one disk entry")
	}

	snap2 := col.Collect([]string{"/"})
	if len(snap2.Disks) != 1 || snap2.Disks[0].Path != "/" {
		t.Fatalf("expected single '/' disk, got %+v", snap2.Disks)
	}
	if snap2.Disks[0].TotalBytes == 0 || snap2.Disks[0].Percent == nil {
		t.Fatalf("expected populated '/' disk metrics, got %+v", snap2.Disks[0])
	}
}

func TestParseAndSanitizeDiskPaths(t *testing.T) {
	got := ParseDiskPathsCSV(" / , /data , , / , /var/log ")
	if len(got) != 3 || got[0] != "/" || got[1] != "/data" || got[2] != "/var/log" {
		t.Fatalf("unexpected ParseDiskPathsCSV: %#v", got)
	}
	clean, err := SanitizeDiskPaths([]string{"/", "/data/../data", "/"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(clean) != 2 || clean[0] != "/" || clean[1] != "/data" {
		t.Fatalf("unexpected SanitizeDiskPaths: %#v", clean)
	}

	cases := []struct {
		name  string
		paths []string
	}{
		{"relative", []string{"relative/path"}},
		{"nul", []string{"/tmp/\x00bad"}},
		{"control", []string{"/tmp/bad\npath"}},
		{"too-long", []string{"/" + strings.Repeat("a", MaxDiskPathSize)}},
		{"too-many", func() []string {
			out := make([]string, MaxDiskPaths+1)
			for i := range out {
				out[i] = "/mnt/" + string(rune('a'+i))
			}
			return out
		}()},
	}
	for _, tc := range cases {
		if _, err := SanitizeDiskPaths(tc.paths); err == nil {
			t.Fatalf("expected SanitizeDiskPaths error for %s", tc.name)
		}
	}
}

func TestLinuxProcParsers(t *testing.T) {
	statA := `cpu  100 0 50 850 0 0 0 0 0 0
cpu0 50 0 25 425 0 0 0 0 0 0
cpu1 50 0 25 425 0 0 0 0 0 0
`
	statB := `cpu  160 0 70 970 0 0 0 0 0 0
cpu0 90 0 35 475 0 0 0 0 0 0
cpu1 70 0 35 495 0 0 0 0 0 0
`
	a := parseProcStat(statA)
	b := parseProcStat(statB)
	cpu, ok := computeLinuxCPUDelta(a, b)
	if !ok || cpu.Percent == nil {
		t.Fatalf("expected valid Linux CPU delta, got %+v ok=%v", cpu, ok)
	}
	if *cpu.Percent < 39.9 || *cpu.Percent > 40.1 {
		t.Fatalf("expected ~40%% aggregate CPU, got %.2f%%", *cpu.Percent)
	}
	if len(cpu.PerCore) != 2 {
		t.Fatalf("expected 2 per-core entries, got %+v", cpu.PerCore)
	}

	mem, err := parseProcMeminfo(`MemTotal:       16384000 kB
MemFree:         2048000 kB
MemAvailable:    8192000 kB
Buffers:          512000 kB
Cached:          4096000 kB
SwapTotal:       2097152 kB
SwapFree:        1048576 kB
`)
	if err != nil {
		t.Fatalf("parseProcMeminfo error: %v", err)
	}
	if mem.TotalBytes != 16384000*1024 || mem.AvailableBytes != 8192000*1024 || mem.Percent == nil || *mem.Percent != 50.0 {
		t.Fatalf("unexpected parseProcMeminfo: %+v", mem)
	}
	if mem.SwapTotalBytes != 2097152*1024 || mem.SwapUsedBytes != 1048576*1024 {
		t.Fatalf("unexpected swap metrics: %+v", mem)
	}

	mounts := parseLinuxMounts(`/dev/sda1 / ext4 rw 0 0
proc /proc proc rw 0 0
/dev/nvme0n1 /mnt/data\040vol ext4 rw 0 0
overlay /var/lib/docker/overlay2/abc overlay rw 0 0
`)
	if len(mounts) != 2 || mounts[0] != "/" || mounts[1] != "/mnt/data vol" {
		t.Fatalf("unexpected parseLinuxMounts: %#v", mounts)
	}
}

func TestTopProcessesParsingAndRanking(t *testing.T) {
	psOut := `
  101  45.2   3.1  524288 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome Helper (Renderer)
  202  12.8   8.5 1572864 /usr/local/bin/gopls
  303  88.4   1.2  131072 /opt/homebrew/bin/node
  404   2.1  14.0 2621440 /System/Library/CoreServices/WindowServer
  505   0.0   0.1    4096 /usr/sbin/cfprefsd
  bad line
`
	procs := parsePSProcesses(psOut, 16<<30)
	if len(procs) != 5 {
		t.Fatalf("expected 5 parsed processes, got %d: %+v", len(procs), procs)
	}
	if procs[0].Name != "Google Chrome Helper (Renderer)" {
		t.Fatalf("expected basename with spaces preserved, got %q", procs[0].Name)
	}
	topCPU, topMem := topProcesses(procs, MaxTopProcesses)
	if len(topCPU) != 3 || topCPU[0].PID != 303 || topCPU[1].PID != 101 || topCPU[2].PID != 202 {
		t.Fatalf("unexpected topCPU ordering: %+v", topCPU)
	}
	if len(topMem) != 3 || topMem[0].PID != 404 || topMem[1].PID != 202 || topMem[2].PID != 101 {
		t.Fatalf("unexpected topMem ordering: %+v", topMem)
	}

	// Linux /proc/<pid>/stat parsing with parentheses and spaces in comm, plus zombie skip.
	stat1 := "42 (Web Content (1)) R 1 42 42 0 -1 4194304 100 0 0 0 120 30 0 0 20 0 4 0 1000 1048576 25600 18446744073709551615"
	s1, ok := parseLinuxProcStat(stat1)
	if !ok || s1.pid != 42 || s1.name != "Web Content (1)" || s1.cpuTicks != 150 || s1.startTime != 1000 || s1.rssPages != 25600 {
		t.Fatalf("unexpected parseLinuxProcStat: %+v ok=%v", s1, ok)
	}
	zombie := "99 (defunct) Z 1 99 99 0 -1 0 0 0 0 0 10 0 0 0 20 0 1 0 500 0 0 0"
	if _, ok := parseLinuxProcStat(zombie); ok {
		t.Fatal("expected zombie process to be ignored")
	}

	prev := map[linuxProcKey]linuxProcSample{
		{pid: 42, startTime: 1000}: {pid: 42, name: "Web Content (1)", cpuTicks: 100, startTime: 1000, rssPages: 25600},
		{pid: 77, startTime: 2000}: {pid: 77, name: "kworker/0:1", cpuTicks: 50, startTime: 2000, rssPages: 1024},
	}
	cur := map[linuxProcKey]linuxProcSample{
		{pid: 42, startTime: 1000}: {pid: 42, name: "Web Content (1)", cpuTicks: 150, startTime: 1000, rssPages: 25600},
		{pid: 77, startTime: 2000}: {pid: 77, name: "kworker/0:1", cpuTicks: 150, startTime: 2000, rssPages: 1024},
	}
	// 4 cores * 100 ticks = 400 system delta ticks -> per-core denominator = 100 ticks.
	// pid 42: +50 ticks => 50.0%; pid 77: +100 ticks => 100.0%.
	prevStat := parseProcStat(`cpu  400 0 0 1600 0 0 0 0 0 0
cpu0 100 0 0 400 0 0 0 0 0 0
cpu1 100 0 0 400 0 0 0 0 0 0
cpu2 100 0 0 400 0 0 0 0 0 0
cpu3 100 0 0 400 0 0 0 0 0 0
`)
	curStat := parseProcStat(`cpu  500 0 0 1900 0 0 0 0 0 0
cpu0 125 0 0 475 0 0 0 0 0 0
cpu1 125 0 0 475 0 0 0 0 0 0
cpu2 125 0 0 475 0 0 0 0 0 0
cpu3 125 0 0 475 0 0 0 0 0 0
`)
	usage := computeLinuxProcessUsage(prev, cur, prevStat, curStat, 4, 4096, 1<<30)
	lTopCPU, lTopMem := topProcesses(usage, MaxTopProcesses)
	if len(lTopCPU) != 2 || lTopCPU[0].PID != 77 || lTopCPU[0].CPUPercent != 100.0 || lTopCPU[1].PID != 42 || lTopCPU[1].CPUPercent != 50.0 {
		t.Fatalf("unexpected linux topCPU: %+v", lTopCPU)
	}
	if len(lTopMem) != 2 || lTopMem[0].PID != 42 || lTopMem[0].MemBytes != 25600*4096 {
		t.Fatalf("unexpected linux topMem: %+v", lTopMem)
	}
}

func TestLinuxProcessCPUWithRestrictedAffinityAndHotplug(t *testing.T) {
	// Case A: 8-core host /proc/stat while collector process is restricted by
	// CPU affinity to 2 cores (fallbackCores = 2, mimicking runtime.NumCPU()).
	// Host advances 800 total ticks (100 ticks/core); target process advances 100
	// ticks (one full core) and must report 100.0%, not 25.0%.
	var prevBuf, curBuf strings.Builder
	prevBuf.WriteString("cpu  800 0 0 7200 0 0 0 0 0 0\n")
	curBuf.WriteString("cpu  900 0 0 7900 0 0 0 0 0 0\n")
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&prevBuf, "cpu%d 100 0 0 900 0 0 0 0 0 0\n", i)
		fmt.Fprintf(&curBuf, "cpu%d 112 0 0 988 0 0 0 0 0 0\n", i)
	}
	prevSys := parseProcStat(prevBuf.String())
	curSys := parseProcStat(curBuf.String())

	if got := linuxLogicalCores(&curSys, 2); got != 8 {
		t.Fatalf("linuxLogicalCores with affinity fallback 2 = %d, want 8", got)
	}
	if got := linuxPerCoreTickDelta(prevSys, curSys, 2); got != 100.0 {
		t.Fatalf("linuxPerCoreTickDelta = %.2f, want 100.0", got)
	}

	prevProcs := map[linuxProcKey]linuxProcSample{
		{pid: 1001, startTime: 10}: {pid: 1001, name: "worker-1core", cpuTicks: 500, startTime: 10, rssPages: 1024},
		{pid: 1002, startTime: 20}: {pid: 1002, name: "worker-2core", cpuTicks: 500, startTime: 20, rssPages: 1024},
	}
	curProcs := map[linuxProcKey]linuxProcSample{
		{pid: 1001, startTime: 10}: {pid: 1001, name: "worker-1core", cpuTicks: 600, startTime: 10, rssPages: 1024},
		{pid: 1002, startTime: 20}: {pid: 1002, name: "worker-2core", cpuTicks: 700, startTime: 20, rssPages: 1024},
	}
	usage := computeLinuxProcessUsage(prevProcs, curProcs, prevSys, curSys, 2, 4096, 1<<30)
	topCPU, _ := topProcesses(usage, MaxTopProcesses)
	if len(topCPU) != 2 || topCPU[0].PID != 1002 || topCPU[0].CPUPercent != 200.0 || topCPU[1].PID != 1001 || topCPU[1].CPUPercent != 100.0 {
		t.Fatalf("affinity mismatch miscalculated process CPU%%: %+v", topCPU)
	}

	// Case B: Aggregate ticks advance 800 while per-core lines are present with
	// zero per-core deltas; still normalizes by the 8 sampled host CPUs, not 2.
	curAggOnlyDelta := parseProcStat(strings.Replace(prevBuf.String(), "cpu  800 0 0 7200", "cpu  900 0 0 7900", 1))
	if got := linuxPerCoreTickDelta(prevSys, curAggOnlyDelta, 2); got != 100.0 {
		t.Fatalf("aggregate fallback with 8 core lines = %.2f, want 100.0", got)
	}

	// Case C: Sparse online CPU IDs with CPU 3 hot-unplugged mid-interval.
	// Matched online cores (cpu0, cpu2) each advance 100 ticks -> per-core = 100.
	hotPrev := parseProcStat(`cpu  300 0 0 2700 0 0 0 0 0 0
cpu0 100 0 0 900 0 0 0 0 0 0
cpu2 100 0 0 900 0 0 0 0 0 0
cpu3 100 0 0 900 0 0 0 0 0 0
`)
	hotCur := parseProcStat(`cpu  350 0 0 2900 0 0 0 0 0 0
cpu0 150 0 0 950 0 0 0 0 0 0
cpu2 100 0 0 1000 0 0 0 0 0 0
`)
	if got := linuxPerCoreTickDelta(hotPrev, hotCur, 1); got != 100.0 {
		t.Fatalf("hotplug per-core tick delta = %.2f, want 100.0", got)
	}
	cpuDelta, ok := computeLinuxCPUDelta(hotPrev, hotCur)
	if !ok || len(cpuDelta.PerCore) != 2 || cpuDelta.PerCore[0].Core != 0 || cpuDelta.PerCore[1].Core != 2 {
		t.Fatalf("unexpected sparse/hotplug PerCore delta: ok=%v perCore=%+v", ok, cpuDelta.PerCore)
	}

	// Case D: Minimal /proc/stat without per-core cpuN lines falls back to fallbackCores.
	minPrev := parseProcStat("cpu  100 0 0 900 0 0 0 0 0 0\n")
	minCur := parseProcStat("cpu  200 0 0 1200 0 0 0 0 0 0\n")
	if got := linuxPerCoreTickDelta(minPrev, minCur, 4); got != 100.0 {
		t.Fatalf("aggregate-only fallback = %.2f, want 100.0", got)
	}
}

func TestCollectorCollectIncludesTopProcesses(t *testing.T) {
	col := NewCollector(15 * time.Millisecond)
	snap := col.Collect([]string{"/"})
	if len(snap.TopCPU) == 0 || len(snap.TopCPU) > MaxTopProcesses {
		t.Fatalf("expected 1..%d topCPU processes, got %+v", MaxTopProcesses, snap.TopCPU)
	}
	if len(snap.TopMemory) == 0 || len(snap.TopMemory) > MaxTopProcesses {
		t.Fatalf("expected 1..%d topMemory processes, got %+v", MaxTopProcesses, snap.TopMemory)
	}
	for _, p := range append(append([]ProcessUsage(nil), snap.TopCPU...), snap.TopMemory...) {
		if p.PID <= 0 || p.Name == "" || p.CPUPercent < 0 || p.MemPercent < 0 {
			t.Fatalf("invalid process entry: %+v", p)
		}
	}
}

func TestSanitizeDiskPathsPartialAndCollectWithDiskErrors(t *testing.T) {
	paths := make([]string, 0, MaxDiskPaths+2)
	paths = append(paths, "/")
	for i := 1; i <= MaxDiskPaths; i++ {
		paths = append(paths, fmt.Sprintf("/vol-%02d", i))
	}
	valid, diskErrs := SanitizeDiskPathsPartial(paths)
	if len(valid) != MaxDiskPaths || valid[0] != "/" {
		t.Fatalf("expected first %d valid paths starting with '/', got %d: %v", MaxDiskPaths, len(valid), valid)
	}
	if len(diskErrs) != 1 || diskErrs[0].Path != "disk-paths" || !strings.Contains(diskErrs[0].Error, "too many disk paths") {
		t.Fatalf("expected single disk-scoped overflow error, got %+v", diskErrs)
	}

	valid2, diskErrs2 := SanitizeDiskPathsPartial([]string{"/", "relative/path"})
	if len(valid2) != 1 || valid2[0] != "/" || len(diskErrs2) != 1 || diskErrs2[0].Path != "relative/path" {
		t.Fatalf("unexpected mixed partial sanitize: valid=%v errs=%+v", valid2, diskErrs2)
	}

	dup17 := make([]string, 0, MaxDiskPaths+1)
	for i := 1; i <= MaxDiskPaths; i++ {
		dup17 = append(dup17, fmt.Sprintf("/mount-%d", i))
	}
	dup17 = append(dup17, "/mount-1/.")
	valid3, diskErrs3 := SanitizeDiskPathsPartial(dup17)
	if len(valid3) != MaxDiskPaths || len(diskErrs3) != 0 {
		t.Fatalf("expected 16 unique paths + duplicate to produce 16 cleaned paths and 0 errors, got valid=%d errs=%+v", len(valid3), diskErrs3)
	}
	if _, err := SanitizeDiskPaths(valid3); err != nil {
		t.Fatalf("cleaned partial output failed strict SanitizeDiskPaths: %v", err)
	}

	col := NewCollector(15 * time.Millisecond)
	snap := col.CollectWithDiskErrors(valid, diskErrs)
	if snap.Remote || snap.CPU.Percent == nil || snap.Memory.TotalBytes == 0 || snap.Memory.Percent == nil {
		t.Fatalf("CollectWithDiskErrors dropped local CPU/Memory: %+v", snap)
	}
	if len(snap.Disks) != MaxDiskPaths+1 || snap.Disks[0].Path != "/" || snap.Disks[0].Percent == nil {
		t.Fatalf("expected '/' stat plus overflow entry, got %+v", snap.Disks)
	}
	if snap.Disks[len(snap.Disks)-1].Error == "" {
		t.Fatalf("expected overflow disk error appended at tail, got %+v", snap.Disks[len(snap.Disks)-1])
	}
}
