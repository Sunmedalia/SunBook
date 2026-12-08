//go:build windows

package main

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	sysProcessorPerformanceInfoClass = 8
	driveFixed                       = 3
)

var (
	modNtdllSys            = syscall.NewLazyDLL("ntdll.dll")
	modKernel32Sys         = syscall.NewLazyDLL("kernel32.dll")
	procRtlGetVersion      = modNtdllSys.NewProc("RtlGetVersion")
	procNtQuerySystemInfo  = modNtdllSys.NewProc("NtQuerySystemInformation")
	procGetSystemTimes     = modKernel32Sys.NewProc("GetSystemTimes")
	procGlobalMemoryStatus = modKernel32Sys.NewProc("GlobalMemoryStatusEx")
	procGetLogicalDrives   = modKernel32Sys.NewProc("GetLogicalDriveStringsW")
	procGetDriveTypeW      = modKernel32Sys.NewProc("GetDriveTypeW")
	procGetDiskFreeSpaceEx = modKernel32Sys.NewProc("GetDiskFreeSpaceExW")
)

type rtlOSVersionInfoExW struct {
	OSVersionInfoSize uint32
	MajorVersion      uint32
	MinorVersion      uint32
	BuildNumber       uint32
	PlatformId        uint32
	CSDVersion        [128]uint16
	ServicePackMajor  uint16
	ServicePackMinor  uint16
	SuiteMask         uint16
	ProductType       byte
	Reserved          byte
}

type systemProcessorPerformanceInfo struct {
	IdleTime       int64
	KernelTime     int64
	UserTime       int64
	DpcTime        int64
	InterruptTime  int64
	InterruptCount uint32
	_              uint32
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func platformDescription() string {
	var ver rtlOSVersionInfoExW
	ver.OSVersionInfoSize = uint32(unsafe.Sizeof(ver))
	if r0, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&ver))); r0 == 0 && ver.MajorVersion > 0 {
		return fmt.Sprintf("Windows %d.%d.%d (%s)", ver.MajorVersion, ver.MinorVersion, ver.BuildNumber, runtime.GOARCH)
	}
	return defaultPlatformDescription()
}

func filetimeToUint64(ft syscall.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

func sampleWindowsCPU() (windowsStatSnap, bool) {
	var snap windowsStatSnap
	logical := max(1, runtime.NumCPU())

	if procNtQuerySystemInfo.Find() == nil {
		buf := make([]systemProcessorPerformanceInfo, logical)
		var retLen uint32
		r0, _, _ := procNtQuerySystemInfo.Call(
			sysProcessorPerformanceInfoClass,
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf))*unsafe.Sizeof(buf[0]),
			uintptr(unsafe.Pointer(&retLen)),
		)
		if r0 == 0 && retLen >= uint32(unsafe.Sizeof(buf[0])) {
			n := int(retLen / uint32(unsafe.Sizeof(buf[0])))
			if n > len(buf) {
				n = len(buf)
			}
			snap.cores = make([]windowsCoreTicks, n)
			for i := 0; i < n; i++ {
				snap.cores[i] = windowsCoreTicks{
					idle:   uint64(max(int64(0), buf[i].IdleTime)),
					kernel: uint64(max(int64(0), buf[i].KernelTime)),
					user:   uint64(max(int64(0), buf[i].UserTime)),
				}
			}
			return snap, true
		}
	}

	var idleFT, kernelFT, userFT syscall.Filetime
	r1, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idleFT)),
		uintptr(unsafe.Pointer(&kernelFT)),
		uintptr(unsafe.Pointer(&userFT)),
	)
	if r1 != 0 {
		snap.hasAgg = true
		snap.agg = windowsCoreTicks{
			idle:   filetimeToUint64(idleFT),
			kernel: filetimeToUint64(kernelFT),
			user:   filetimeToUint64(userFT),
		}
		return snap, true
	}
	return snap, false
}

func (c *metricsCollector) collectCPU() cpuSnapshot {
	logical := max(1, runtime.NumCPU())
	now := time.Now()
	okSample := false

	if c.prevWindows == nil {
		if first, ok := sampleWindowsCPU(); ok {
			if c.initialSampleDelay > 0 {
				time.Sleep(c.initialSampleDelay)
			}
			if second, ok2 := sampleWindowsCPU(); ok2 {
				c.prevWindows = &second
				c.prevTime = time.Now()
				if delta, dok := computeWindowsCPUDelta(first, second); dok {
					c.lastCPU = &delta
					okSample = true
				}
			}
		}
	} else if now.Sub(c.prevTime) >= 100*time.Millisecond || c.lastCPU == nil {
		if cur, ok := sampleWindowsCPU(); ok {
			if delta, dok := computeWindowsCPUDelta(*c.prevWindows, cur); dok {
				c.lastCPU = &delta
				okSample = true
			}
			c.prevWindows = &cur
			c.prevTime = now
		}
	} else if c.lastCPU != nil {
		okSample = true
	}

	var cpu cpuSnapshot
	if c.lastCPU != nil && okSample {
		cpu = *c.lastCPU
	} else {
		cpu.Estimated = true
		cpu.Note = "Waiting for Windows CPU sample delta"
	}
	cpu.LogicalCores = logical
	return cpu
}

func collectMemory() memSnapshot {
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	r1, _, err := procGlobalMemoryStatus.Call(uintptr(unsafe.Pointer(&ms)))
	if r1 == 0 {
		return memSnapshot{Error: fmt.Sprintf("GlobalMemoryStatusEx failed: %v", err)}
	}
	var used uint64
	if ms.TotalPhys > ms.AvailPhys {
		used = ms.TotalPhys - ms.AvailPhys
	}
	var pct *float64
	if ms.TotalPhys > 0 {
		pct = floatPtr(float64(used) / float64(ms.TotalPhys) * 100.0)
	}
	var swapTotal, swapUsed uint64
	if ms.TotalPageFile > ms.TotalPhys {
		swapTotal = ms.TotalPageFile - ms.TotalPhys
		if ms.TotalPageFile > ms.AvailPageFile {
			commitUsed := ms.TotalPageFile - ms.AvailPageFile
			if commitUsed > used {
				swapUsed = min(swapTotal, commitUsed-used)
			}
		}
	}
	return memSnapshot{
		TotalBytes:     ms.TotalPhys,
		UsedBytes:      used,
		AvailableBytes: ms.AvailPhys,
		Percent:        pct,
		SwapTotalBytes: swapTotal,
		SwapUsedBytes:  swapUsed,
		Source:         "GlobalMemoryStatusEx",
	}
}

func listWindowsFixedDrives() []string {
	buf := make([]uint16, 256)
	n, _, _ := procGetLogicalDrives.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	if n == 0 {
		return []string{`C:\`}
	}
	if int(n) >= len(buf) {
		buf = make([]uint16, n+2)
		n, _, _ = procGetLogicalDrives.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
		if n == 0 {
			return []string{`C:\`}
		}
	}
	var drives []string
	start := 0
	for i := 0; i < int(n); i++ {
		if buf[i] == 0 {
			if i > start {
				root := string(utf16.Decode(buf[start:i]))
				ptr, err := syscall.UTF16PtrFromString(root)
				if err == nil {
					dt, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(ptr)))
					if dt == driveFixed {
						drives = append(drives, root)
					}
				}
			}
			start = i + 1
		}
	}
	if len(drives) == 0 {
		return []string{`C:\`}
	}
	return drives
}

func statWindowsDisk(path string) diskSnapshot {
	clean := filepath.Clean(path)
	if len(clean) == 2 && clean[1] == ':' {
		clean += `\`
	}
	ptr, err := syscall.UTF16PtrFromString(clean)
	if err != nil {
		return diskSnapshot{Path: path, Error: err.Error()}
	}
	var freeAvail, total, totalFree uint64
	r1, _, callErr := procGetDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r1 == 0 {
		return diskSnapshot{Path: clean, Error: callErr.Error()}
	}
	var used uint64
	if total > totalFree {
		used = total - totalFree
	}
	var pct *float64
	if total > 0 {
		pct = floatPtr(float64(used) / float64(total) * 100.0)
	}
	return diskSnapshot{
		Path:           clean,
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: freeAvail,
		FreeBytes:      totalFree,
		Percent:        pct,
	}
}

func collectDisks(explicitPaths []string) []diskSnapshot {
	if len(explicitPaths) > 0 {
		out := make([]diskSnapshot, 0, len(explicitPaths))
		for _, p := range explicitPaths {
			out = append(out, statWindowsDisk(p))
		}
		return out
	}
	seen := make(map[string]bool)
	var out []diskSnapshot
	for _, drive := range listWindowsFixedDrives() {
		key := strings.ToUpper(drive)
		if seen[key] {
			continue
		}
		seen[key] = true
		ds := statWindowsDisk(drive)
		if ds.Error == "" && ds.TotalBytes > 0 {
			out = append(out, ds)
		}
	}
	return out
}
