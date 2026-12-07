//go:build darwin && !cgo

package sysmetrics

import (
	"context"
	"math"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func darwinSysctlString(name string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 1000*time.Millisecond)
	out, err := exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", name).Output()
	cancel()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func darwinLoadAvg() *[3]float64 {
	raw := strings.Trim(darwinSysctlString("vm.loadavg"), "{ }")
	fields := strings.Fields(raw)
	if len(fields) < 3 {
		return nil
	}
	var res [3]float64
	for i := 0; i < 3; i++ {
		v, err := strconv.ParseFloat(fields[i], 64)
		if err != nil {
			return nil
		}
		res[i] = math.Round(v*100) / 100
	}
	return &res
}

func (c *Collector) collectCPU() CPUSnapshot {
	logical := runtime.NumCPU()
	if logical < 1 {
		logical = 1
	}
	physical, _ := strconv.Atoi(darwinSysctlString("hw.physicalcpu"))
	model := darwinSysctlString("hw.model")
	loadavg := darwinLoadAvg()

	cpu := CPUSnapshot{
		LogicalCores:  logical,
		PhysicalCores: physical,
		Model:         model,
		LoadAvg:       loadavg,
		Estimated:     true,
		Note:          "Estimated from 1m load average (pure-Go cross-compiled build without Mach CGo)",
	}
	if loadavg != nil {
		est := math.Min(100.0, (loadavg[0]/float64(logical))*100.0)
		cpu.Percent = floatPtr(est)
	}
	return cpu
}

func collectMemory() MemSnapshot {
	totalBytes, err := strconv.ParseUint(darwinSysctlString("hw.memsize"), 10, 64)
	if err != nil || totalBytes == 0 {
		return MemSnapshot{Error: "unable to read hw.memsize"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	out, err := exec.CommandContext(ctx, "/usr/bin/vm_stat").Output()
	cancel()
	if err != nil {
		return MemSnapshot{Error: err.Error()}
	}
	return parseVMStat(string(out), totalBytes)
}

func (c *Collector) collectDarwinTopProcessesFallback(_ uint64) ([]ProcessUsage, []ProcessUsage) {
	return nil, nil
}
