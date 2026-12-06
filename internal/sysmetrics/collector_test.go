package sysmetrics

import (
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
