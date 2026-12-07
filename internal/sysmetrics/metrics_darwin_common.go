//go:build darwin

package sysmetrics

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func platformDescription() string {
	rel := darwinSysctlString("kern.osrelease")
	if rel != "" {
		return fmt.Sprintf("Darwin %s (%s)", rel, runtime.GOARCH)
	}
	return defaultPlatformDescription()
}

func statDiskPathDarwin(path string) (DiskSnapshot, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskSnapshot{}, err
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	if total == 0 {
		return DiskSnapshot{}, fmt.Errorf("empty filesystem")
	}
	avail := st.Bavail * bsize
	free := st.Bfree * bsize
	var used uint64
	if total > avail {
		used = total - avail
	}
	snap := DiskSnapshot{
		Path:           path,
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: avail,
		FreeBytes:      free,
		Percent:        floatPtr(float64(used) / float64(total) * 100.0),
	}
	if fi, err := os.Stat(path); err == nil {
		if raw, ok := fi.Sys().(*syscall.Stat_t); ok {
			snap.DeviceID = uint64(raw.Dev)
			snap.HasDeviceID = true
		}
	}
	return snap, nil
}

func collectDisks(customPaths []string) []DiskSnapshot {
	var explicit []string
	for _, p := range customPaths {
		if t := strings.TrimSpace(p); t != "" {
			explicit = append(explicit, t)
		}
	}
	if len(explicit) > 0 {
		var disks []DiskSnapshot
		seen := make(map[string]bool)
		for _, p := range explicit {
			if seen[p] {
				continue
			}
			seen[p] = true
			info, err := statDiskPathDarwin(p)
			if err != nil {
				disks = append(disks, DiskSnapshot{Path: p, Error: err.Error()})
				continue
			}
			disks = append(disks, info)
		}
		return disks
	}

	candidates := []string{"/"}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	out, err := exec.CommandContext(ctx, "/bin/df", "-kP").Output()
	cancel()
	if err == nil {
		candidates = append(candidates, parseDFMountsDarwin(string(out))...)
	}

	var disks []DiskSnapshot
	seenPaths := make(map[string]bool)
	seenDevs := make(map[uint64]bool)
	for _, p := range candidates {
		if seenPaths[p] {
			continue
		}
		seenPaths[p] = true
		info, err := statDiskPathDarwin(p)
		if err != nil {
			continue
		}
		if info.HasDeviceID && seenDevs[info.DeviceID] {
			continue
		}
		if info.HasDeviceID {
			seenDevs[info.DeviceID] = true
		}
		disks = append(disks, info)
	}
	return disks
}

func (c *Collector) collectTopProcesses(totalMemBytes uint64, _ int) ([]ProcessUsage, []ProcessUsage) {
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	out, err := exec.CommandContext(ctx, "/bin/ps", "-Ax", "-o", "pid=,pcpu=,pmem=,rss=,comm=").Output()
	cancel()
	if err == nil {
		if procs := parsePSProcesses(string(out), totalMemBytes); len(procs) > 0 {
			topCPU, topMem := topProcesses(procs, MaxTopProcesses)
			c.lastTopCPU = topCPU
			c.lastTopMem = topMem
			return topCPU, topMem
		}
	}
	return c.collectDarwinTopProcessesFallback(totalMemBytes)
}
