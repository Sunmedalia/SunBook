//go:build !linux && !darwin && !windows

package main

import (
	"fmt"
	"runtime"
)

func platformDescription() string {
	return defaultPlatformDescription()
}

func (c *metricsCollector) collectCPU() cpuSnapshot {
	logical := runtime.NumCPU()
	if logical < 1 {
		logical = 1
	}
	return cpuSnapshot{
		LogicalCores: logical,
		Estimated:    true,
		Note:         fmt.Sprintf("CPU sampling unsupported on %s", runtime.GOOS),
	}
}

func collectMemory() memSnapshot {
	return memSnapshot{Error: fmt.Sprintf("Unsupported OS: %s", runtime.GOOS)}
}

func collectDisks(_ []string) []diskSnapshot {
	return nil
}
