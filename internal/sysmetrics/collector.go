package sysmetrics

import (
	"fmt"
	"math"
	"os"
	stdpath "path"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxDiskPaths    = 16
	MaxDiskPathSize = 4096
)

type CoreUsage struct {
	Core          int     `json:"core"`
	Percent       float64 `json:"percent"`
	UserPercent   float64 `json:"userPercent"`
	SystemPercent float64 `json:"systemPercent"`
	IdlePercent   float64 `json:"idlePercent"`
}

type CPUSnapshot struct {
	Percent       *float64    `json:"percent,omitempty"`
	UserPercent   *float64    `json:"userPercent,omitempty"`
	SystemPercent *float64    `json:"systemPercent,omitempty"`
	IdlePercent   *float64    `json:"idlePercent,omitempty"`
	PerCore       []CoreUsage `json:"perCore,omitempty"`
	Estimated     bool        `json:"estimated,omitempty"`
	LogicalCores  int         `json:"logicalCores"`
	PhysicalCores int         `json:"physicalCores,omitempty"`
	Model         string      `json:"model,omitempty"`
	LoadAvg       *[3]float64 `json:"loadAvg,omitempty"`
	Note          string      `json:"note,omitempty"`
}

type MemSnapshot struct {
	TotalBytes      uint64   `json:"totalBytes"`
	UsedBytes       uint64   `json:"usedBytes"`
	AvailableBytes  uint64   `json:"availableBytes"`
	Percent         *float64 `json:"percent,omitempty"`
	AppBytes        uint64   `json:"appBytes,omitempty"`
	WiredBytes      uint64   `json:"wiredBytes,omitempty"`
	CompressedBytes uint64   `json:"compressedBytes,omitempty"`
	CachedBytes     uint64   `json:"cachedBytes,omitempty"`
	SwapTotalBytes  uint64   `json:"swapTotalBytes,omitempty"`
	SwapUsedBytes   uint64   `json:"swapUsedBytes,omitempty"`
	Source          string   `json:"source,omitempty"`
	Error           string   `json:"error,omitempty"`
}

type DiskSnapshot struct {
	Path           string   `json:"path"`
	TotalBytes     uint64   `json:"totalBytes,omitempty"`
	UsedBytes      uint64   `json:"usedBytes,omitempty"`
	AvailableBytes uint64   `json:"availableBytes,omitempty"`
	FreeBytes      uint64   `json:"freeBytes,omitempty"`
	Percent        *float64 `json:"percent,omitempty"`
	DeviceID       uint64   `json:"-"`
	HasDeviceID    bool     `json:"-"`
	Error          string   `json:"error,omitempty"`
}

type Snapshot struct {
	Timestamp string         `json:"timestamp"`
	Platform  string         `json:"platform"`
	Hostname  string         `json:"hostname,omitempty"`
	Target    string         `json:"target,omitempty"`
	Remote    bool           `json:"remote,omitempty"`
	CPU       CPUSnapshot    `json:"cpu"`
	Memory    MemSnapshot    `json:"memory"`
	Disks     []DiskSnapshot `json:"disks,omitempty"`
}

// ParseDiskPathsCSV parses a comma-separated list of mount paths.
func ParseDiskPathsCSV(raw string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// SanitizeDiskPaths validates and deduplicates requested mount paths.
func SanitizeDiskPaths(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if len(out) >= MaxDiskPaths {
			return nil, fmt.Errorf("too many disk paths (max %d)", MaxDiskPaths)
		}
		if len(p) > MaxDiskPathSize || !utf8.ValidString(p) || strings.IndexFunc(p, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("invalid disk path %q", p)
		}
		if !strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("disk path must be absolute: %q", p)
		}
		p = stdpath.Clean(p)
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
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

func floatPtr(v float64) *float64 {
	r := math.Round(v*10) / 10
	return &r
}

func computeDarwinCPUDelta(prev, cur []darwinCoreTicks) (CPUSnapshot, bool) {
	n := len(prev)
	if len(cur) < n {
		n = len(cur)
	}
	if n == 0 {
		return CPUSnapshot{}, false
	}
	var totU, totS, totI, totN uint64
	perCore := make([]CoreUsage, 0, n)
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
		perCore = append(perCore, CoreUsage{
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
		return CPUSnapshot{}, false
	}
	return CPUSnapshot{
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

func computeLinuxCPUDelta(prev, cur linuxStatSnap) (CPUSnapshot, bool) {
	if !prev.hasAgg || !cur.hasAgg {
		return CPUSnapshot{}, false
	}
	b, u, s, id, ok := linuxTickPct(prev.agg, cur.agg)
	if !ok {
		return CPUSnapshot{}, false
	}
	n := len(prev.cores)
	if len(cur.cores) < n {
		n = len(cur.cores)
	}
	perCore := make([]CoreUsage, 0, n)
	for i := 0; i < n; i++ {
		cb, cu, cs, cid, cok := linuxTickPct(prev.cores[i], cur.cores[i])
		if !cok {
			cb, cu, cs, cid = 0, 0, 0, 100
		}
		perCore = append(perCore, CoreUsage{
			Core: i, Percent: cb, UserPercent: cu, SystemPercent: cs, IdlePercent: cid,
		})
	}
	return CPUSnapshot{
		Percent:       floatPtr(b),
		UserPercent:   floatPtr(u),
		SystemPercent: floatPtr(s),
		IdlePercent:   floatPtr(id),
		PerCore:       perCore,
	}, true
}

var reVMStatPageSize = regexp.MustCompile(`page size of (\d+) bytes`)

func parseVMStat(text string, totalBytes uint64) MemSnapshot {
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

func computeDarwinMemory(totalBytes, pageSize, internal, purgeable, wired, compressed, external uint64, source string) MemSnapshot {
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
	return MemSnapshot{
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

func parseProcMeminfo(text string) (MemSnapshot, error) {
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
		return MemSnapshot{}, fmt.Errorf("MemTotal missing from /proc/meminfo")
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
	return MemSnapshot{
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

// Collector samples host CPU, memory, and disk usage while maintaining prior
// tick state for fast, accurate CPU delta computation.
type Collector struct {
	mu                 sync.Mutex
	initialSampleDelay time.Duration
	prevDarwin         []darwinCoreTicks
	prevLinux          *linuxStatSnap
	prevTime           time.Time
	lastCPU            *CPUSnapshot
}

func NewCollector(delay time.Duration) *Collector {
	return &Collector{initialSampleDelay: delay}
}

func (c *Collector) Collect(diskPaths []string) Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	hostname, _ := os.Hostname()
	return Snapshot{
		Timestamp: time.Now().Format("2006-01-02 15:04:05"),
		Platform:  platformDescription(),
		Hostname:  hostname,
		CPU:       c.collectCPU(),
		Memory:    collectMemory(),
		Disks:     collectDisks(diskPaths),
	}
}

func defaultPlatformDescription() string {
	return fmt.Sprintf("%s (%s)", runtime.GOOS, runtime.GOARCH)
}
