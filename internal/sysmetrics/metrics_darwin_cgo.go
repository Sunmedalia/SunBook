//go:build darwin && cgo

package sysmetrics

/*
#include <libproc.h>
#include <mach/mach_host.h>
#include <mach/mach_init.h>
#include <mach/mach_time.h>
#include <mach/vm_map.h>
#include <stdlib.h>
#include <string.h>
#include <sys/sysctl.h>

static int sb_darwin_cpu_ticks(uint32_t **out_buf, uint32_t *out_cores) {
    natural_t num_cpu = 0;
    processor_info_array_t cpu_info = NULL;
    mach_msg_type_number_t info_cnt = 0;
    kern_return_t kr = host_processor_info(
        mach_host_self(),
        PROCESSOR_CPU_LOAD_INFO,
        &num_cpu,
        &cpu_info,
        &info_cnt
    );
    if (kr != KERN_SUCCESS || num_cpu == 0) {
        return -1;
    }
    size_t count = (size_t)num_cpu * CPU_STATE_MAX;
    uint32_t *copy = (uint32_t *)malloc(count * sizeof(uint32_t));
    if (copy == NULL) {
        vm_deallocate(mach_task_self(), (vm_address_t)cpu_info, (vm_size_t)info_cnt * sizeof(integer_t));
        return -1;
    }
    for (size_t i = 0; i < count; i++) {
        copy[i] = (uint32_t)cpu_info[i];
    }
    vm_deallocate(mach_task_self(), (vm_address_t)cpu_info, (vm_size_t)info_cnt * sizeof(integer_t));
    *out_buf = copy;
    *out_cores = (uint32_t)num_cpu;
    return 0;
}

static int sb_darwin_vm_stats(uint64_t *internal, uint64_t *purgeable, uint64_t *wired, uint64_t *compressed, uint64_t *external) {
    vm_statistics64_data_t st;
    mach_msg_type_number_t count = HOST_VM_INFO64_COUNT;
    kern_return_t kr = host_statistics64(mach_host_self(), HOST_VM_INFO64, (host_info64_t)&st, &count);
    if (kr != KERN_SUCCESS) {
        return -1;
    }
    *internal = (uint64_t)st.internal_page_count;
    *purgeable = (uint64_t)st.purgeable_count;
    *wired = (uint64_t)st.wire_count;
    *compressed = (uint64_t)st.compressor_page_count;
    *external = (uint64_t)st.external_page_count;
    return 0;
}

static int sb_darwin_sysctl_u64(const char *name, uint64_t *val) {
    size_t sz = sizeof(*val);
    return sysctlbyname(name, val, &sz, NULL, 0);
}

static int sb_darwin_sysctl_u32(const char *name, uint32_t *val) {
    size_t sz = sizeof(*val);
    return sysctlbyname(name, val, &sz, NULL, 0);
}

static int sb_darwin_sysctl_str(const char *name, char *buf, size_t len) {
    size_t sz = len;
    return sysctlbyname(name, buf, &sz, NULL, 0);
}

static int sb_darwin_loadavg(double out[3]) {
    return getloadavg(out, 3);
}

static int sb_darwin_list_pids(int **out_pids, int *out_count) {
    int bytes = proc_listpids(PROC_ALL_PIDS, 0, NULL, 0);
    if (bytes <= 0) {
        return -1;
    }
    int cap = (bytes / (int)sizeof(pid_t)) + 64;
    if (cap <= 0 || cap > 65536) {
        cap = 65536;
    }
    pid_t *buf = (pid_t *)malloc((size_t)cap * sizeof(pid_t));
    if (buf == NULL) {
        return -1;
    }
    int got = proc_listpids(PROC_ALL_PIDS, 0, buf, cap * (int)sizeof(pid_t));
    if (got <= 0) {
        free(buf);
        return -1;
    }
    int n = got / (int)sizeof(pid_t);
    if (n > cap) {
        n = cap;
    }
    *out_pids = (int *)buf;
    *out_count = n;
    return 0;
}

static int sb_darwin_proc_info(int pid, char *name_buf, size_t name_len, uint64_t *rss_bytes, uint64_t *cpu_raw) {
    struct proc_taskallinfo info;
    int ret = proc_pidinfo(pid, PROC_PIDTASKALLINFO, 0, &info, (int)sizeof(info));
    if (ret != (int)sizeof(info)) {
        return -1;
    }
    if (info.pbsd.pbi_status == 5) { // SZOMB
        return -1;
    }
    const char *src = info.pbsd.pbi_name[0] != '\0' ? info.pbsd.pbi_name : info.pbsd.pbi_comm;
    size_t max_copy = info.pbsd.pbi_name[0] != '\0' ? sizeof(info.pbsd.pbi_name) : sizeof(info.pbsd.pbi_comm);
    size_t len = strnlen(src, max_copy);
    if (len >= name_len) {
        len = name_len - 1;
    }
    memcpy(name_buf, src, len);
    name_buf[len] = '\0';
    *rss_bytes = info.ptinfo.pti_resident_size;
    *cpu_raw = info.ptinfo.pti_total_user + info.ptinfo.pti_total_system;
    return 0;
}

static void sb_darwin_timebase(uint32_t *numer, uint32_t *denom) {
    mach_timebase_info_data_t tb;
    if (mach_timebase_info(&tb) == KERN_SUCCESS && tb.denom > 0) {
        *numer = tb.numer;
        *denom = tb.denom;
    } else {
        *numer = 1;
        *denom = 1;
    }
}
*/
import "C"

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unsafe"
)

func darwinSysctlU64(name string) (uint64, bool) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var val C.uint64_t
	if C.sb_darwin_sysctl_u64(cname, &val) != 0 {
		return 0, false
	}
	return uint64(val), true
}

func darwinSysctlU32(name string) (uint32, bool) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var val C.uint32_t
	if C.sb_darwin_sysctl_u32(cname, &val) != 0 {
		return 0, false
	}
	return uint32(val), true
}

func darwinSysctlString(name string) string {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var buf [256]C.char
	if C.sb_darwin_sysctl_str(cname, &buf[0], C.size_t(len(buf))) != 0 {
		return ""
	}
	return strings.TrimSpace(C.GoString(&buf[0]))
}

func darwinLoadAvg() *[3]float64 {
	var avg [3]C.double
	if C.sb_darwin_loadavg(&avg[0]) != 3 {
		return nil
	}
	res := [3]float64{
		math.Round(float64(avg[0])*100) / 100,
		math.Round(float64(avg[1])*100) / 100,
		math.Round(float64(avg[2])*100) / 100,
	}
	return &res
}

func readDarwinCPUTicks() ([]darwinCoreTicks, error) {
	var raw *C.uint32_t
	var ncores C.uint32_t
	if C.sb_darwin_cpu_ticks(&raw, &ncores) != 0 || raw == nil || ncores == 0 {
		return nil, fmt.Errorf("host_processor_info failed")
	}
	defer C.free(unsafe.Pointer(raw))
	n := int(ncores)
	flat := unsafe.Slice(raw, n*4)
	cores := make([]darwinCoreTicks, n)
	for i := 0; i < n; i++ {
		base := i * 4
		cores[i] = darwinCoreTicks{
			user:   uint32(flat[base]),
			system: uint32(flat[base+1]),
			idle:   uint32(flat[base+2]),
			nice:   uint32(flat[base+3]),
		}
	}
	return cores, nil
}

func (c *Collector) collectCPU() CPUSnapshot {
	logical := runtime.NumCPU()
	if logical < 1 {
		logical = 1
	}
	physical := 0
	if p, ok := darwinSysctlU32("hw.physicalcpu"); ok {
		physical = int(p)
	}
	model := darwinSysctlString("hw.model")
	loadavg := darwinLoadAvg()
	now := time.Now()

	if len(c.prevDarwin) == 0 {
		if first, err := readDarwinCPUTicks(); err == nil {
			if c.initialSampleDelay > 0 {
				time.Sleep(c.initialSampleDelay)
			}
			if second, err := readDarwinCPUTicks(); err == nil {
				c.prevDarwin = second
				c.prevTime = time.Now()
				if delta, ok := computeDarwinCPUDelta(first, second); ok {
					c.lastCPU = &delta
				}
			}
		}
	} else if now.Sub(c.prevTime) >= 100*time.Millisecond || c.lastCPU == nil {
		if cur, err := readDarwinCPUTicks(); err == nil {
			if delta, ok := computeDarwinCPUDelta(c.prevDarwin, cur); ok {
				c.lastCPU = &delta
			}
			c.prevDarwin = cur
			c.prevTime = now
		}
	}

	var cpu CPUSnapshot
	if c.lastCPU != nil {
		cpu = *c.lastCPU
	} else if loadavg != nil {
		est := math.Min(100.0, (loadavg[0]/float64(logical))*100.0)
		cpu.Percent = floatPtr(est)
		cpu.Estimated = true
		cpu.Note = "Estimated from 1m load average"
	}
	cpu.LogicalCores = logical
	cpu.PhysicalCores = physical
	cpu.Model = model
	cpu.LoadAvg = loadavg
	return cpu
}

func collectMemory() MemSnapshot {
	totalBytes, ok := darwinSysctlU64("hw.memsize")
	if !ok || totalBytes == 0 {
		return MemSnapshot{Error: "unable to read hw.memsize"}
	}
	pageSize := uint64(os.Getpagesize())
	var internal, purgeable, wired, compressed, external C.uint64_t
	if C.sb_darwin_vm_stats(&internal, &purgeable, &wired, &compressed, &external) == 0 {
		return computeDarwinMemory(
			totalBytes, pageSize,
			uint64(internal), uint64(purgeable), uint64(wired), uint64(compressed), uint64(external),
			"mach",
		)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	out, err := exec.CommandContext(ctx, "/usr/bin/vm_stat").Output()
	cancel()
	if err != nil {
		return MemSnapshot{Error: err.Error()}
	}
	return parseVMStat(string(out), totalBytes)
}

func readDarwinLibprocSamples() map[int]darwinProcSample {
	var raw *C.int
	var count C.int
	if C.sb_darwin_list_pids(&raw, &count) != 0 || raw == nil || count <= 0 {
		return nil
	}
	defer C.free(unsafe.Pointer(raw))
	var numer, denom C.uint32_t
	C.sb_darwin_timebase(&numer, &denom)
	scale := float64(numer) / float64(denom)

	pids := unsafe.Slice(raw, int(count))
	samples := make(map[int]darwinProcSample, len(pids))
	var nameBuf [64]C.char
	for _, cpid := range pids {
		pid := int(cpid)
		if pid <= 0 {
			continue
		}
		var rss, cpuRaw C.uint64_t
		if C.sb_darwin_proc_info(cpid, &nameBuf[0], C.size_t(len(nameBuf)), &rss, &cpuRaw) != 0 {
			continue
		}
		name := sanitizeProcessName(C.GoString(&nameBuf[0]))
		if name == "" {
			continue
		}
		samples[pid] = darwinProcSample{
			name:  name,
			cpuNs: uint64(float64(cpuRaw) * scale),
			rss:   uint64(rss),
		}
	}
	return samples
}

func (c *Collector) collectDarwinTopProcessesFallback(totalMemBytes uint64) ([]ProcessUsage, []ProcessUsage) {
	now := time.Now()
	cur := readDarwinLibprocSamples()
	if len(cur) == 0 {
		return c.lastTopCPU, c.lastTopMem
	}
	if c.prevDarwinProcs == nil && c.initialSampleDelay > 0 {
		c.prevDarwinProcs = cur
		c.prevDarwinProcTime = now
		delay := c.initialSampleDelay
		if delay > 50*time.Millisecond {
			delay = 50 * time.Millisecond
		}
		time.Sleep(delay)
		now = time.Now()
		if second := readDarwinLibprocSamples(); len(second) > 0 {
			cur = second
		}
	}
	elapsedNs := float64(now.Sub(c.prevDarwinProcTime).Nanoseconds())
	procs := make([]ProcessUsage, 0, len(cur))
	for pid, s := range cur {
		var cpuPct float64
		if c.prevDarwinProcs != nil && elapsedNs > 0 {
			if prev, ok := c.prevDarwinProcs[pid]; ok && s.cpuNs >= prev.cpuNs {
				cpuPct = float64(s.cpuNs-prev.cpuNs) / elapsedNs * 100.0
			}
		}
		var memPct float64
		if totalMemBytes > 0 && s.rss > 0 {
			memPct = float64(s.rss) / float64(totalMemBytes) * 100.0
		}
		procs = append(procs, ProcessUsage{
			PID:        pid,
			Name:       s.name,
			CPUPercent: round1(cpuPct),
			MemPercent: round1(memPct),
			MemBytes:   s.rss,
		})
	}
	if elapsedNs >= float64(100*time.Millisecond) || c.prevDarwinProcs == nil {
		c.prevDarwinProcs = cur
		c.prevDarwinProcTime = now
	}
	topCPU, topMem := topProcesses(procs, MaxTopProcesses)
	c.lastTopCPU = topCPU
	c.lastTopMem = topMem
	return topCPU, topMem
}
