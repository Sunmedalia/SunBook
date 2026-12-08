//go:build windows

package sysmetrics

import (
	"strings"
	"testing"
	"time"
)

func TestWindowsCollectorCollectsRealMetrics(t *testing.T) {
	c := NewCollector(50 * time.Millisecond)
	snap := c.Collect(nil)
	if !strings.HasPrefix(snap.Platform, "Windows") {
		t.Fatalf("unexpected platform %q", snap.Platform)
	}
	if snap.CPU.LogicalCores < 1 {
		t.Fatalf("expected >=1 logical core, got %+v", snap.CPU)
	}
	if snap.Memory.Error != "" || snap.Memory.TotalBytes == 0 || snap.Memory.Percent == nil {
		t.Fatalf("unexpected Windows memory snapshot: %+v", snap.Memory)
	}
	if len(snap.Disks) == 0 || snap.Disks[0].TotalBytes == 0 {
		t.Fatalf("expected at least one Windows fixed drive, got %+v", snap.Disks)
	}
	if len(snap.TopCPU) == 0 || len(snap.TopMemory) == 0 {
		t.Fatalf("expected Windows top processes, got topCPU=%+v topMem=%+v", snap.TopCPU, snap.TopMemory)
	}
}
