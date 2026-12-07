//go:build linux

package sysmetrics

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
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

func (c *Collector) collectCPU() CPUSnapshot {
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
			if c.prevLinuxProcs == nil {
				c.prevLinuxProcs = readLinuxProcSamples()
				c.prevLinuxProcSys = first
				c.hasPrevLinuxProcSys = first.hasAgg || len(first.cores) > 0
			}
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
			} else {
				c.prevLinux = &first
				c.prevTime = time.Now()
			}
		} else if now.Sub(c.prevTime) >= 100*time.Millisecond || c.lastCPU == nil {
			cur := parseProcStat(string(raw))
			if delta, ok := computeLinuxCPUDelta(*c.prevLinux, cur); ok {
				c.lastCPU = &delta
			}
			c.prevLinux = &cur
			c.prevTime = now
		}
		logical = linuxLogicalCores(c.prevLinux, logical)
	} else {
		note = "Estimated from 1m load average (/proc/stat unavailable)"
	}

	var cpu CPUSnapshot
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

func collectMemory() MemSnapshot {
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		if snap, pErr := parseProcMeminfo(string(raw)); pErr == nil {
			return snap
		}
	}
	var si syscall.Sysinfo_t
	if err := syscall.Sysinfo(&si); err != nil {
		return MemSnapshot{Error: err.Error()}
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
	return MemSnapshot{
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

func statDiskPathLinux(path string) (DiskSnapshot, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskSnapshot{}, err
	}
	frsize := uint64(st.Frsize)
	if frsize == 0 {
		frsize = uint64(st.Bsize)
	}
	total := st.Blocks * frsize
	if total == 0 {
		return DiskSnapshot{}, fmt.Errorf("empty filesystem")
	}
	avail := st.Bavail * frsize
	free := st.Bfree * frsize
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
			info, err := statDiskPathLinux(p)
			if err != nil {
				disks = append(disks, DiskSnapshot{Path: p, Error: err.Error()})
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
	var disks []DiskSnapshot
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

func readLinuxProcSamples() map[linuxProcKey]linuxProcSample {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := make(map[linuxProcKey]linuxProcSample, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if len(name) == 0 || name[0] < '0' || name[0] > '9' {
			continue
		}
		if _, err := strconv.Atoi(name); err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", name, "stat"))
		if err != nil {
			continue
		}
		if sample, ok := parseLinuxProcStat(string(raw)); ok {
			out[linuxProcKey{pid: sample.pid, startTime: sample.startTime}] = sample
		}
	}
	return out
}

func (c *Collector) collectTopProcesses(totalMemBytes uint64, fallbackCores int) ([]ProcessUsage, []ProcessUsage) {
	cur := readLinuxProcSamples()
	if len(cur) == 0 {
		return c.lastTopCPU, c.lastTopMem
	}
	var curSys linuxStatSnap
	if raw, err := os.ReadFile("/proc/stat"); err == nil {
		curSys = parseProcStat(string(raw))
	}
	var perCoreTicks float64
	if c.hasPrevLinuxProcSys {
		perCoreTicks = linuxPerCoreTickDelta(c.prevLinuxProcSys, curSys, fallbackCores)
	}
	pageSize := uint64(os.Getpagesize())
	if pageSize == 0 {
		pageSize = 4096
	}
	if perCoreTicks <= 0 && len(c.lastTopCPU) > 0 && c.prevLinuxProcs != nil {
		// Too soon since previous tick; refresh memory rankings while keeping last CPU%.
		procs := computeLinuxProcessUsage(nil, cur, linuxStatSnap{}, linuxStatSnap{}, fallbackCores, pageSize, totalMemBytes)
		_, topMem := topProcesses(procs, MaxTopProcesses)
		if len(topMem) > 0 {
			c.lastTopMem = topMem
		}
		return c.lastTopCPU, c.lastTopMem
	}
	procs := computeLinuxProcessUsage(c.prevLinuxProcs, cur, c.prevLinuxProcSys, curSys, fallbackCores, pageSize, totalMemBytes)
	topCPU, topMem := topProcesses(procs, MaxTopProcesses)
	if c.prevLinuxProcs == nil || !c.hasPrevLinuxProcSys || perCoreTicks > 0 {
		c.prevLinuxProcs = cur
		if curSys.hasAgg || len(curSys.cores) > 0 {
			c.prevLinuxProcSys = curSys
			c.hasPrevLinuxProcSys = true
		}
	}
	c.lastTopCPU = topCPU
	c.lastTopMem = topMem
	return topCPU, topMem
}
