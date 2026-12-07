//go:build windows

package sysmetrics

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
	th32csSnapProcess                = 0x00000002
	processQueryLimitedInfo          = 0x1000
)

var (
	modNtdllSys              = syscall.NewLazyDLL("ntdll.dll")
	modKernel32Sys           = syscall.NewLazyDLL("kernel32.dll")
	modPsapiSys              = syscall.NewLazyDLL("psapi.dll")
	procRtlGetVersion        = modNtdllSys.NewProc("RtlGetVersion")
	procNtQuerySystemInfo    = modNtdllSys.NewProc("NtQuerySystemInformation")
	procGetSystemTimes       = modKernel32Sys.NewProc("GetSystemTimes")
	procGlobalMemoryStatus   = modKernel32Sys.NewProc("GlobalMemoryStatusEx")
	procGetLogicalDrives     = modKernel32Sys.NewProc("GetLogicalDriveStringsW")
	procGetDriveTypeW        = modKernel32Sys.NewProc("GetDriveTypeW")
	procGetDiskFreeSpaceEx   = modKernel32Sys.NewProc("GetDiskFreeSpaceExW")
	procCreateToolhelp32Snap = modKernel32Sys.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW      = modKernel32Sys.NewProc("Process32FirstW")
	procProcess32NextW       = modKernel32Sys.NewProc("Process32NextW")
	procGetProcessMemoryInfo = modPsapiSys.NewProc("GetProcessMemoryInfo")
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

func (c *Collector) collectCPU() CPUSnapshot {
	logical := max(1, runtime.NumCPU())
	now := time.Now()
	okSample := false

	if c.prevWindows == nil {
		if first, ok := sampleWindowsCPU(); ok {
			if c.prevWindowsProcs == nil {
				c.prevWindowsProcs = readWindowsProcSamples()
				c.prevWindowsProcTime = time.Now()
			}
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

	var cpu CPUSnapshot
	if c.lastCPU != nil && okSample {
		cpu = *c.lastCPU
	} else {
		cpu.Estimated = true
		cpu.Note = "Waiting for Windows CPU sample delta"
	}
	cpu.LogicalCores = logical
	return cpu
}

func collectMemory() MemSnapshot {
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	r1, _, err := procGlobalMemoryStatus.Call(uintptr(unsafe.Pointer(&ms)))
	if r1 == 0 {
		return MemSnapshot{Error: fmt.Sprintf("GlobalMemoryStatusEx failed: %v", err)}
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
	return MemSnapshot{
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

func statWindowsDisk(path string) DiskSnapshot {
	displayPath := path
	if len(displayPath) == 2 && displayPath[1] == ':' {
		displayPath += `\`
	}
	winPath := filepath.Clean(path)
	if len(winPath) == 2 && winPath[1] == ':' {
		winPath += `\`
	}
	ptr, err := syscall.UTF16PtrFromString(winPath)
	if err != nil {
		return DiskSnapshot{Path: displayPath, Error: err.Error()}
	}
	var freeAvail, total, totalFree uint64
	r1, _, callErr := procGetDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r1 == 0 {
		return DiskSnapshot{Path: displayPath, Error: callErr.Error()}
	}
	var used uint64
	if total > totalFree {
		used = total - totalFree
	}
	var pct *float64
	if total > 0 {
		pct = floatPtr(float64(used) / float64(total) * 100.0)
	}
	return DiskSnapshot{
		Path:           displayPath,
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: freeAvail,
		FreeBytes:      totalFree,
		Percent:        pct,
	}
}

func collectDisks(explicitPaths []string) []DiskSnapshot {
	if len(explicitPaths) > 0 {
		out := make([]DiskSnapshot, 0, len(explicitPaths))
		for _, p := range explicitPaths {
			out = append(out, statWindowsDisk(p))
		}
		return out
	}
	seen := make(map[string]bool)
	var out []DiskSnapshot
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

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

func readWindowsProcSamples() map[windowsProcKey]windowsProcSample {
	snap, _, _ := procCreateToolhelp32Snap.Call(th32csSnapProcess, 0)
	if snap == 0 || syscall.Handle(snap) == syscall.InvalidHandle {
		return nil
	}
	defer syscall.CloseHandle(syscall.Handle(snap))

	var entry syscall.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	r1, _, _ := procProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&entry)))
	if r1 == 0 {
		return nil
	}

	out := make(map[windowsProcKey]windowsProcSample, 128)
	for {
		pid := entry.ProcessID
		if pid > 0 {
			name := syscall.UTF16ToString(entry.ExeFile[:])
			if h, err := syscall.OpenProcess(processQueryLimitedInfo, false, pid); err == nil {
				var createFT, exitFT, kernelFT, userFT syscall.Filetime
				var cpu100ns, createTime uint64
				if syscall.GetProcessTimes(h, &createFT, &exitFT, &kernelFT, &userFT) == nil {
					createTime = filetimeToUint64(createFT)
					cpu100ns = filetimeToUint64(kernelFT) + filetimeToUint64(userFT)
				}
				var pmc processMemoryCounters
				pmc.CB = uint32(unsafe.Sizeof(pmc))
				var rss uint64
				if r, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB)); r != 0 {
					rss = uint64(pmc.WorkingSetSize)
				}
				_ = syscall.CloseHandle(h)

				key := windowsProcKey{pid: pid, createTime: createTime}
				out[key] = windowsProcSample{
					pid:        int(pid),
					name:       name,
					cpu100ns:   cpu100ns,
					createTime: createTime,
					rss:        rss,
				}
			}
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		rNext, _, _ := procProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&entry)))
		if rNext == 0 {
			break
		}
	}
	return out
}

func (c *Collector) collectTopProcesses(totalMemBytes uint64, logicalCores int) ([]ProcessUsage, []ProcessUsage) {
	if logicalCores < 1 {
		logicalCores = 1
	}
	now := time.Now()
	cur := readWindowsProcSamples()
	if len(cur) == 0 {
		return c.lastTopCPU, c.lastTopMem
	}

	var elapsed time.Duration
	var elapsed100ns float64
	if !c.prevWindowsProcTime.IsZero() {
		elapsed = now.Sub(c.prevWindowsProcTime)
		if elapsed > 0 {
			elapsed100ns = float64(elapsed.Nanoseconds()) / 100.0
		}
	}

	if elapsed < 100*time.Millisecond && len(c.lastTopCPU) > 0 && c.prevWindowsProcs != nil {
		// Too soon since previous tick; refresh memory rankings while keeping last CPU%.
		memUsages := make([]ProcessUsage, 0, len(cur))
		for _, sample := range cur {
			var memPct float64
			if totalMemBytes > 0 {
				memPct = float64(sample.rss) / float64(totalMemBytes) * 100.0
			}
			memUsages = append(memUsages, ProcessUsage{
				PID:        sample.pid,
				Name:       sample.name,
				MemPercent: memPct,
				MemBytes:   sample.rss,
			})
		}
		_, topMem := topProcesses(memUsages, MaxTopProcesses)
		if len(topMem) > 0 {
			c.lastTopMem = topMem
		}
		return c.lastTopCPU, c.lastTopMem
	}

	maxCPUPct := float64(logicalCores) * 100.0
	usages := make([]ProcessUsage, 0, len(cur))
	for key, sample := range cur {
		var cpuPct float64
		if elapsed100ns > 0 && c.prevWindowsProcs != nil {
			if prev, ok := c.prevWindowsProcs[key]; ok && sample.cpu100ns >= prev.cpu100ns {
				cpuPct = float64(sample.cpu100ns-prev.cpu100ns) / elapsed100ns * 100.0
				if cpuPct > maxCPUPct {
					cpuPct = maxCPUPct
				}
			}
		}
		var memPct float64
		if totalMemBytes > 0 {
			memPct = float64(sample.rss) / float64(totalMemBytes) * 100.0
		}
		usages = append(usages, ProcessUsage{
			PID:        sample.pid,
			Name:       sample.name,
			CPUPercent: cpuPct,
			MemPercent: memPct,
			MemBytes:   sample.rss,
		})
	}
	if c.prevWindowsProcs == nil || elapsed >= 100*time.Millisecond {
		c.prevWindowsProcs = cur
		c.prevWindowsProcTime = now
	}

	topCPU, topMem := topProcesses(usages, MaxTopProcesses)
	c.lastTopCPU = topCPU
	c.lastTopMem = topMem
	return topCPU, topMem
}
