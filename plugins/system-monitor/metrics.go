package main

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type coreUsage struct {
	Core          int
	Percent       float64
	UserPercent   float64
	SystemPercent float64
	IdlePercent   float64
}

type cpuSnapshot struct {
	Percent       *float64
	UserPercent   *float64
	SystemPercent *float64
	IdlePercent   *float64
	PerCore       []coreUsage
	Estimated     bool
	LogicalCores  int
	PhysicalCores int
	Model         string
	LoadAvg       *[3]float64
	Note          string
}

type memSnapshot struct {
	TotalBytes      uint64
	UsedBytes       uint64
	AvailableBytes  uint64
	Percent         *float64
	AppBytes        uint64
	WiredBytes      uint64
	CompressedBytes uint64
	CachedBytes     uint64
	SwapTotalBytes  uint64
	SwapUsedBytes   uint64
	Source          string
	Error           string
}

type diskSnapshot struct {
	Path           string
	TotalBytes     uint64
	UsedBytes      uint64
	AvailableBytes uint64
	FreeBytes      uint64
	Percent        *float64
	DeviceID       uint64
	HasDeviceID    bool
	Error          string
}

type processUsage struct {
	PID        int
	Name       string
	CPUPercent float64
	MemPercent float64
	MemBytes   uint64
}

type systemSnapshot struct {
	Timestamp string
	Platform  string
	Hostname  string
	Target    string
	Remote    bool
	CPU       cpuSnapshot
	Memory    memSnapshot
	Disks     []diskSnapshot
	TopCPU    []processUsage
	TopMemory []processUsage
}

type collector interface {
	Collect(diskPaths []string) systemSnapshot
}

type darwinCoreTicks struct {
	user, system, idle, nice uint32
}

type linuxCPUTicks [8]uint64

type linuxStatSnap struct {
	hasAgg bool
	agg    linuxCPUTicks
	cores  []linuxCPUTicks
}

type windowsCoreTicks struct {
	idle   uint64
	kernel uint64
	user   uint64
}

type windowsStatSnap struct {
	hasAgg bool
	agg    windowsCoreTicks
	cores  []windowsCoreTicks
}

func windowsTickPct(prev, cur windowsCoreTicks) (busy, user, sys, idle float64, ok bool) {
	var dIdle, dKernel, dUser uint64
	if cur.idle > prev.idle {
		dIdle = cur.idle - prev.idle
	}
	if cur.kernel > prev.kernel {
		dKernel = cur.kernel - prev.kernel
	}
	if cur.user > prev.user {
		dUser = cur.user - prev.user
	}
	var dSys uint64
	if dKernel > dIdle {
		dSys = dKernel - dIdle
	}
	total := dIdle + dSys + dUser
	if total == 0 {
		return 0, 0, 0, 100, false
	}
	b := dSys + dUser
	return math.Round(float64(b)/float64(total)*1000) / 10,
		math.Round(float64(dUser)/float64(total)*1000) / 10,
		math.Round(float64(dSys)/float64(total)*1000) / 10,
		math.Round(float64(dIdle)/float64(total)*1000) / 10,
		true
}

func computeWindowsCPUDelta(prev, cur windowsStatSnap) (cpuSnapshot, bool) {
	if len(prev.cores) > 0 && len(cur.cores) > 0 {
		n := min(len(prev.cores), len(cur.cores))
		perCore := make([]coreUsage, 0, n)
		var aggPrev, aggCur windowsCoreTicks
		for i := 0; i < n; i++ {
			cb, cu, cs, cid, cok := windowsTickPct(prev.cores[i], cur.cores[i])
			if !cok {
				cb, cu, cs, cid = 0, 0, 0, 100
			}
			perCore = append(perCore, coreUsage{
				Core: i, Percent: cb, UserPercent: cu, SystemPercent: cs, IdlePercent: cid,
			})
			aggPrev.idle += prev.cores[i].idle
			aggPrev.kernel += prev.cores[i].kernel
			aggPrev.user += prev.cores[i].user
			aggCur.idle += cur.cores[i].idle
			aggCur.kernel += cur.cores[i].kernel
			aggCur.user += cur.cores[i].user
		}
		if b, u, s, id, ok := windowsTickPct(aggPrev, aggCur); ok {
			return cpuSnapshot{
				Percent:       floatPtr(b),
				UserPercent:   floatPtr(u),
				SystemPercent: floatPtr(s),
				IdlePercent:   floatPtr(id),
				PerCore:       perCore,
			}, true
		}
	}
	if prev.hasAgg && cur.hasAgg {
		if b, u, s, id, ok := windowsTickPct(prev.agg, cur.agg); ok {
			return cpuSnapshot{
				Percent:       floatPtr(b),
				UserPercent:   floatPtr(u),
				SystemPercent: floatPtr(s),
				IdlePercent:   floatPtr(id),
			}, true
		}
	}
	return cpuSnapshot{}, false
}

func floatPtr(v float64) *float64 {
	r := math.Round(v*10) / 10
	return &r
}

func computeDarwinCPUDelta(prev, cur []darwinCoreTicks) (cpuSnapshot, bool) {
	n := len(prev)
	if len(cur) < n {
		n = len(cur)
	}
	if n == 0 {
		return cpuSnapshot{}, false
	}
	var totU, totS, totI, totN uint64
	perCore := make([]coreUsage, 0, n)
	for i := 0; i < n; i++ {
		du := uint64(uint32(cur[i].user - prev[i].user))
		ds := uint64(uint32(cur[i].system - prev[i].system))
		di := uint64(uint32(cur[i].idle - prev[i].idle))
		dn := uint64(uint32(cur[i].nice - prev[i].nice))
		total := du + ds + di + dn
		var busy, uPct, sPct, iPct float64
		if total > 0 {
			busy = float64(du+ds+dn) / float64(total) * 100.0
			uPct = float64(du+dn) / float64(total) * 100.0
			sPct = float64(ds) / float64(total) * 100.0
			iPct = float64(di) / float64(total) * 100.0
		} else {
			iPct = 100.0
		}
		perCore = append(perCore, coreUsage{
			Core:          i,
			Percent:       math.Round(busy*10) / 10,
			UserPercent:   math.Round(uPct*10) / 10,
			SystemPercent: math.Round(sPct*10) / 10,
			IdlePercent:   math.Round(iPct*10) / 10,
		})
		totU += du
		totS += ds
		totI += di
		totN += dn
	}
	grand := totU + totS + totI + totN
	if grand == 0 {
		return cpuSnapshot{}, false
	}
	return cpuSnapshot{
		Percent:       floatPtr(float64(totU+totS+totN) / float64(grand) * 100.0),
		UserPercent:   floatPtr(float64(totU+totN) / float64(grand) * 100.0),
		SystemPercent: floatPtr(float64(totS) / float64(grand) * 100.0),
		IdlePercent:   floatPtr(float64(totI) / float64(grand) * 100.0),
		PerCore:       perCore,
	}, true
}

func parseProcStat(text string) linuxStatSnap {
	type indexedCore struct {
		idx   int
		ticks linuxCPUTicks
	}
	var out linuxStatSnap
	var cores []indexedCore
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "cpu") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		var ticks linuxCPUTicks
		ok := true
		for i := 1; i < len(fields) && i <= 8; i++ {
			v, err := strconv.ParseUint(fields[i], 10, 64)
			if err != nil {
				ok = false
				break
			}
			ticks[i-1] = v
		}
		if !ok {
			continue
		}
		if fields[0] == "cpu" {
			out.hasAgg = true
			out.agg = ticks
		} else if n, err := strconv.Atoi(fields[0][3:]); err == nil && n >= 0 {
			cores = append(cores, indexedCore{idx: n, ticks: ticks})
		}
	}
	sort.Slice(cores, func(i, j int) bool { return cores[i].idx < cores[j].idx })
	out.cores = make([]linuxCPUTicks, len(cores))
	for i, c := range cores {
		out.cores[i] = c.ticks
	}
	return out
}

func linuxTickPct(prev, cur linuxCPUTicks) (busy, user, sys, idle float64, ok bool) {
	var d [8]uint64
	var total uint64
	for i := 0; i < 8; i++ {
		if cur[i] > prev[i] {
			d[i] = cur[i] - prev[i]
		}
		total += d[i]
	}
	if total == 0 {
		return 0, 0, 0, 100, false
	}
	u := d[0] + d[1]
	s := d[2] + d[5] + d[6] + d[7]
	id := d[3] + d[4]
	b := u + s
	return math.Round(float64(b)/float64(total)*1000) / 10,
		math.Round(float64(u)/float64(total)*1000) / 10,
		math.Round(float64(s)/float64(total)*1000) / 10,
		math.Round(float64(id)/float64(total)*1000) / 10,
		true
}

func computeLinuxCPUDelta(prev, cur linuxStatSnap) (cpuSnapshot, bool) {
	if !prev.hasAgg || !cur.hasAgg {
		return cpuSnapshot{}, false
	}
	b, u, s, id, ok := linuxTickPct(prev.agg, cur.agg)
	if !ok {
		return cpuSnapshot{}, false
	}
	n := len(prev.cores)
	if len(cur.cores) < n {
		n = len(cur.cores)
	}
	perCore := make([]coreUsage, 0, n)
	for i := 0; i < n; i++ {
		cb, cu, cs, cid, cok := linuxTickPct(prev.cores[i], cur.cores[i])
		if !cok {
			cb, cu, cs, cid = 0, 0, 0, 100
		}
		perCore = append(perCore, coreUsage{
			Core: i, Percent: cb, UserPercent: cu, SystemPercent: cs, IdlePercent: cid,
		})
	}
	return cpuSnapshot{
		Percent:       floatPtr(b),
		UserPercent:   floatPtr(u),
		SystemPercent: floatPtr(s),
		IdlePercent:   floatPtr(id),
		PerCore:       perCore,
	}, true
}

var reVMStatPageSize = regexp.MustCompile(`page size of (\d+) bytes`)

func parseVMStat(text string, totalBytes uint64) memSnapshot {
	pageSize := uint64(os.Getpagesize())
	if m := reVMStatPageSize.FindStringSubmatch(text); m != nil {
		if ps, err := strconv.ParseUint(m[1], 10, 64); err == nil && ps > 0 {
			pageSize = ps
		}
	}
	pages := make(map[string]uint64)
	for _, line := range strings.Split(text, "\n") {
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		digits := strings.TrimRight(strings.TrimSpace(rest), ".")
		if v, err := strconv.ParseUint(digits, 10, 64); err == nil {
			pages[strings.ToLower(strings.TrimSpace(k))] = v
		}
	}
	return computeDarwinMemory(totalBytes, pageSize,
		pages["anonymous pages"],
		pages["pages purgeable"],
		pages["pages wired down"],
		pages["pages occupied by compressor"],
		pages["file-backed pages"],
		"vm_stat",
	)
}

func computeDarwinMemory(totalBytes, pageSize, internal, purgeable, wired, compressed, external uint64, source string) memSnapshot {
	var appPages uint64
	if internal > purgeable {
		appPages = internal - purgeable
	}
	appBytes := appPages * pageSize
	wiredBytes := wired * pageSize
	compressedBytes := compressed * pageSize
	cachedBytes := (external + purgeable) * pageSize
	usedBytes := appBytes + wiredBytes + compressedBytes
	if totalBytes > 0 && usedBytes > totalBytes {
		usedBytes = totalBytes
	}
	var availBytes uint64
	if totalBytes > usedBytes {
		availBytes = totalBytes - usedBytes
	}
	var pct *float64
	if totalBytes > 0 {
		pct = floatPtr(float64(usedBytes) / float64(totalBytes) * 100.0)
	}
	return memSnapshot{
		TotalBytes:      totalBytes,
		UsedBytes:       usedBytes,
		AvailableBytes:  availBytes,
		Percent:         pct,
		AppBytes:        appBytes,
		WiredBytes:      wiredBytes,
		CompressedBytes: compressedBytes,
		CachedBytes:     cachedBytes,
		Source:          source,
	}
}

func parseProcMeminfo(text string) (memSnapshot, error) {
	info := make(map[string]uint64)
	for _, line := range strings.Split(text, "\n") {
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		if len(fields) >= 2 && strings.EqualFold(fields[1], "kb") {
			v *= 1024
		}
		info[strings.TrimSpace(k)] = v
	}
	total := info["MemTotal"]
	if total == 0 {
		return memSnapshot{}, fmt.Errorf("MemTotal missing from /proc/meminfo")
	}
	avail, hasAvail := info["MemAvailable"]
	if !hasAvail {
		avail = info["MemFree"] + info["Buffers"] + info["Cached"] + info["SReclaimable"]
	}
	if avail > total {
		avail = total
	}
	used := total - avail
	cached := info["Buffers"] + info["Cached"] + info["SReclaimable"]
	swapTotal := info["SwapTotal"]
	swapFree := info["SwapFree"]
	var swapUsed uint64
	if swapTotal > swapFree {
		swapUsed = swapTotal - swapFree
	}
	return memSnapshot{
		TotalBytes:     total,
		UsedBytes:      used,
		AvailableBytes: avail,
		Percent:        floatPtr(float64(used) / float64(total) * 100.0),
		AppBytes:       used,
		CachedBytes:    cached,
		SwapTotalBytes: swapTotal,
		SwapUsedBytes:  swapUsed,
		Source:         "/proc/meminfo",
	}, nil
}

var darwinIgnoredPrefixes = []string{"/dev", "/System/Volumes/", "/private/var/vm"}

func parseDFMountsDarwin(dfOutput string) []string {
	var mounts []string
	lines := strings.Split(dfOutput, "\n")
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		fs := fields[0]
		mount := strings.Join(fields[5:], " ")
		if strings.HasPrefix(fs, "map ") || fs == "devfs" {
			continue
		}
		if mount == "/" {
			mounts = append(mounts, mount)
			continue
		}
		ignored := false
		for _, p := range darwinIgnoredPrefixes {
			if mount == strings.TrimRight(p, "/") || strings.HasPrefix(mount, p) {
				ignored = true
				break
			}
		}
		if ignored {
			continue
		}
		if strings.HasPrefix(mount, "/Volumes/") {
			mounts = append(mounts, mount)
		}
	}
	return mounts
}

var linuxIgnoredFSTypes = map[string]bool{
	"autofs": true, "binfmt_misc": true, "bpf": true, "cgroup": true, "cgroup2": true,
	"configfs": true, "debugfs": true, "devpts": true, "devtmpfs": true, "efivarfs": true,
	"fusectl": true, "hugetlbfs": true, "mqueue": true, "nsfs": true, "overlay": true,
	"proc": true, "pstore": true, "ramfs": true, "rpc_pipefs": true, "securityfs": true,
	"selinuxfs": true, "squashfs": true, "sysfs": true, "tmpfs": true, "tracefs": true,
}

var reOctalEscape = regexp.MustCompile(`\\([0-7]{3})`)

func parseLinuxMounts(text string) []string {
	var mounts []string
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		device, rawMount, fstype := fields[0], fields[1], fields[2]
		if linuxIgnoredFSTypes[fstype] {
			continue
		}
		if !strings.HasPrefix(device, "/") && fstype != "zfs" && fstype != "btrfs" && fstype != "nfs" && fstype != "nfs4" && fstype != "cifs" && fstype != "smb3" {
			continue
		}
		mount := reOctalEscape.ReplaceAllStringFunc(rawMount, func(m string) string {
			v, err := strconv.ParseUint(m[1:], 8, 8)
			if err != nil {
				return m
			}
			return string(rune(v))
		})
		if strings.HasPrefix(mount, "/proc") || strings.HasPrefix(mount, "/sys") ||
			strings.HasPrefix(mount, "/dev") || strings.HasPrefix(mount, "/run/user/") || strings.HasPrefix(mount, "/snap/") {
			continue
		}
		mounts = append(mounts, mount)
	}
	return mounts
}

func formatBytes(numBytes uint64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	value := float64(numBytes)
	for _, unit := range units {
		if value < 1024.0 || unit == units[len(units)-1] {
			if unit == "B" || unit == "KiB" {
				return fmt.Sprintf("%d %s", int64(math.Round(value)), unit)
			}
			return fmt.Sprintf("%.1f %s", value, unit)
		}
		value /= 1024.0
	}
	return fmt.Sprintf("%.1f PiB", value)
}

func renderBar(percent *float64, width int) string {
	if percent == nil {
		return strings.Repeat("░", width)
	}
	clamped := *percent
	if clamped < 0 {
		clamped = 0
	}
	if clamped > 100 {
		clamped = 100
	}
	filled := int(math.Round((clamped / 100.0) * float64(width)))
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

type metricsCollector struct {
	mu                 sync.Mutex
	initialSampleDelay time.Duration
	prevDarwin         []darwinCoreTicks
	prevLinux          *linuxStatSnap
	prevWindows        *windowsStatSnap
	prevTime           time.Time
	lastCPU            *cpuSnapshot
}

func newMetricsCollector(delay time.Duration) *metricsCollector {
	return &metricsCollector{initialSampleDelay: delay}
}

func (c *metricsCollector) Collect(diskPaths []string) systemSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return systemSnapshot{
		Timestamp: time.Now().Format("2006-01-02 15:04:05"),
		Platform:  platformDescription(),
		CPU:       c.collectCPU(),
		Memory:    collectMemory(),
		Disks:     collectDisks(diskPaths),
	}
}

func defaultPlatformDescription() string {
	return fmt.Sprintf("%s (%s)", runtime.GOOS, runtime.GOARCH)
}
