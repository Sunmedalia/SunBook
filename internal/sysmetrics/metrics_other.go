//go:build !linux && !darwin

package sysmetrics

import (
	"fmt"
	"runtime"
)

func platformDescription() string {
	return defaultPlatformDescription()
}

func (c *Collector) collectCPU() CPUSnapshot {
	logical := runtime.NumCPU()
	if logical < 1 {
		logical = 1
	}
	return CPUSnapshot{
		LogicalCores: logical,
		Estimated:    true,
		Note:         fmt.Sprintf("CPU sampling unsupported on %s", runtime.GOOS),
	}
}

func collectMemory() MemSnapshot {
	return MemSnapshot{Error: fmt.Sprintf("Unsupported OS: %s", runtime.GOOS)}
}

func collectDisks(_ []string) []DiskSnapshot {
	return nil
}
