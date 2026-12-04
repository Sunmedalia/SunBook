//go:build linux

package main

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func platformDescription() string {
	var uts syscall.Utsname
	if err := syscall.Uname(&uts); err == nil {
		rel := utsChars(uts.Release[:])
		if rel != "" {
			return fmt.Sprintf("Linux %s (%s)", rel, runtime.GOARCH)
		}
	}
	return defaultPlatformDescription()
}

func utsChars[T int8 | uint8](raw []T) string {
	buf := make([]byte, 0, len(raw))
	for _, b := range raw {
		if b == 0 {
			break
		}
		buf = append(buf, byte(b))
	}
	return strings.TrimSpace(string(buf))
}

func readLinuxLoadAvg() *[3]float64 {
	raw, err := os.ReadFile("/proc/loadavg")
	if err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) >= 3 {
			var res [3]float64
			ok := true
			for i := 0; i < 3; i++ {
				v, pErr := strconv.ParseFloat(fields[i], 64)
				if pErr != nil {
					ok = false
					break
				}
				res[i] = math.Round(v*100) / 100
			}
			if ok {
				return &res
			}
		}
	}
	var si syscall.Sysinfo_t
	if err := syscall.Sysinfo(&si); err == nil {
		const scale = 65536.0
		res := [3]float64{
			math.Round(float64(si.Loads[0])/scale*100) / 100,
			math.Round(float64(si.Loads[1])/scale*100) / 100,
			math.Round(float64(si.Loads[2])/scale*100) / 100,
		}
		return &res
	}
	return nil
}

func (c *metricsCollector) collectCPU() cpuSnapshot {
	logical := runtime.NumCPU()
	if logical < 1 {
		logical = 1
	}
	loadavg := readLinuxLoadAvg()
	now := time.Now()
	note := ""

	raw, err := os.ReadFile("/proc/stat")
	if err == nil {
		if c.prevLinux == nil {
			first := parseProcStat(string(raw))
			if c.initialSampleDelay > 0 {
				time.Sleep(c.initialSampleDelay)
			}
			if raw2, err2 := os.ReadFile("/proc/stat"); err2 == nil {
				second := parseProcStat(string(raw2))
				c.prevLinux = &second
				c.prevTime = time.Now()
				if delta, ok := computeLinuxCPUDelta(first, second); ok {
					c.lastCPU = &delta
				}
			}
		} else if now.Sub(c.prevTime) >= 100*time.Millisecond || c.lastCPU == nil {
			cur := parseProcStat(string(raw))
			if delta, ok := computeLinuxCPUDelta(*c.prevLinux, cur); ok {
				c.lastCPU = &delta
			}
			c.prevLinux = &cur
			c.prevTime = now
		}
	} else {
		note = "Estimated from 1m load average (/proc/stat restricted by sandbox)"
	}

	var cpu cpuSnapshot
	if c.lastCPU != nil && err == nil {
		cpu = *c.lastCPU
	} else {
		cpu.Estimated = true
		cpu.Note = note
		if loadavg != nil {
			est := math.Min(100.0, (loadavg[0]/float64(logical))*100.0)
			cpu.Percent = floatPtr(est)
		}
	}
	cpu.LogicalCores = logical
	cpu.LoadAvg = loadavg
	return cpu
}

func collectMemory() memSnapshot {
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		if snap, pErr := parseProcMeminfo(string(raw)); pErr == nil {
			return snap
		}
	}
	var si syscall.Sysinfo_t
	if err := syscall.Sysinfo(&si); err != nil {
		return memSnapshot{Error: err.Error()}
	}
	unit := uint64(si.Unit)
	if unit == 0 {
		unit = 1
	}
	total := uint64(si.Totalram) * unit
	free := uint64(si.Freeram) * unit
	buffers := uint64(si.Bufferram) * unit
	avail := free + buffers
	if avail > total {
		avail = total
	}
	var used uint64
	if total > avail {
		used = total - avail
	}
	swapTotal := uint64(si.Totalswap) * unit
	swapFree := uint64(si.Freeswap) * unit
	var swapUsed uint64
	if swapTotal > swapFree {
		swapUsed = swapTotal - swapFree
	}
	var pct *float64
	if total > 0 {
		pct = floatPtr(float64(used) / float64(total) * 100.0)
	}
	return memSnapshot{
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: avail,
		Percent:        pct,
		AppBytes:       used,
		CachedBytes:    buffers,
		SwapTotalBytes: swapTotal,
		SwapUsedBytes:  swapUsed,
		Source:         "sysinfo(2)",
	}
}

func statDiskPathLinux(path string) (diskSnapshot, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return diskSnapshot{}, err
	}
	frsize := uint64(st.Frsize)
	if frsize == 0 {
		frsize = uint64(st.Bsize)
	}
	total := st.Blocks * frsize
	if total == 0 {
		return diskSnapshot{}, fmt.Errorf("empty filesystem")
	}
	avail := st.Bavail * frsize
	free := st.Bfree * frsize
	var used uint64
	if total > avail {
		used = total - avail
	}
	snap := diskSnapshot{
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

func collectDisks(customPaths []string) []diskSnapshot {
	var explicit []string
	for _, p := range customPaths {
		if t := strings.TrimSpace(p); t != "" {
			explicit = append(explicit, t)
		}
	}
	if len(explicit) > 0 {
		var disks []diskSnapshot
		seen := make(map[string]bool)
		for _, p := range explicit {
			if seen[p] {
				continue
			}
			seen[p] = true
			info, err := statDiskPathLinux(p)
			if err != nil {
				disks = append(disks, diskSnapshot{Path: p, Error: err.Error()})
				continue
			}
			disks = append(disks, info)
		}
		return disks
	}

	candidates := []string{"/"}
	if raw, err := os.ReadFile("/proc/self/mounts"); err == nil {
		candidates = append(candidates, parseLinuxMounts(string(raw))...)
	}
	var disks []diskSnapshot
	seenPaths := make(map[string]bool)
	seenDevs := make(map[uint64]bool)
	for _, p := range candidates {
		if seenPaths[p] {
			continue
		}
		seenPaths[p] = true
		info, err := statDiskPathLinux(p)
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
