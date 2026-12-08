package sysmetrics

import (
	"fmt"
	"math"
	"os"
	stdpath "path"
	"path/filepath"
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
	MaxTopProcesses = 3
)

type ProcessUsage struct {
	PID        int     `json:"pid"`
	Name       string  `json:"name"`
	CPUPercent float64 `json:"cpuPercent"`
	MemPercent float64 `json:"memPercent"`
	MemBytes   uint64  `json:"memBytes"`
}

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
	TopCPU    []ProcessUsage `json:"topCpu,omitempty"`
	TopMemory []ProcessUsage `json:"topMemory,omitempty"`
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
		if !isAbsoluteDiskPath(p) {
			return nil, fmt.Errorf("disk path must be absolute: %q", p)
		}
		p = cleanDiskPath(p)
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
}

// SanitizeDiskPathsPartial validates and deduplicates requested mount paths
// without rejecting the whole host snapshot. Valid absolute paths (up to
// MaxDiskPaths) are returned for stat collection, while invalid or excess
// paths are reported as per-disk error entries.
func SanitizeDiskPathsPartial(paths []string) (valid []string, diskErrors []DiskSnapshot) {
	if len(paths) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(paths))
	overflow := 0
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if len(p) > MaxDiskPathSize || !utf8.ValidString(p) || strings.IndexFunc(p, unicode.IsControl) >= 0 {
			diskErrors = append(diskErrors, DiskSnapshot{Path: sanitizeDiskErrorLabel(p), Error: "invalid disk path"})
			continue
		}
		if !isAbsoluteDiskPath(p) {
			diskErrors = append(diskErrors, DiskSnapshot{Path: p, Error: "disk path must be absolute"})
			continue
		}
		p = cleanDiskPath(p)
		if seen[p] {
			continue
		}
		seen[p] = true
		if len(valid) >= MaxDiskPaths {
			overflow++
			continue
		}
		valid = append(valid, p)
	}
	if overflow > 0 {
		diskErrors = append(diskErrors, DiskSnapshot{
			Path:  "disk-paths",
			Error: fmt.Sprintf("too many disk paths (max %d); %d extra path(s) ignored", MaxDiskPaths, overflow),
		})
	}
	return valid, diskErrors
}

func sanitizeDiskErrorLabel(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 64 {
			break
		}
	}
	s := strings.TrimSpace(b.String())
	if s == "" {
		return "disk-paths"
	}
	return s
}

type darwinCoreTicks struct {
	user, system, idle, nice uint32
}

type linuxCPUTicks [8]uint64

type linuxCoreSnap struct {
	id    int
	ticks linuxCPUTicks
}

type linuxStatSnap struct {
	hasAgg bool
	agg    linuxCPUTicks
	cores  []linuxCoreSnap
}

type linuxProcKey struct {
	pid       int
	startTime uint64
}

type linuxProcSample struct {
	pid       int
	name      string
	cpuTicks  uint64
	startTime uint64
	rssPages  int64
}

type darwinProcSample struct {
	name  string
	cpuNs uint64
	rss   uint64
}

type windowsProcKey struct {
	pid        uint32
	createTime uint64
}

type windowsProcSample struct {
	pid        int
	name       string
	cpu100ns   uint64
	createTime uint64
	rss        uint64
}

func sanitizeProcessName(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return ""
	}
	if strings.HasPrefix(name, "/") {
		trimmed := strings.TrimRight(name, "/")
		if trimmed != "" {
			if idx := strings.LastIndexByte(trimmed, '/'); idx >= 0 && idx+1 < len(trimmed) {
				name = trimmed[idx+1:]
			} else {
				name = trimmed
			}
		}
	}
	var b strings.Builder
	prevSpace := false
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if unicode.IsSpace(r) {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(b.String())
	if len(clean) <= 64 {
		return clean
	}
	cut := 64
	for cut > 0 && !utf8.RuneStart(clean[cut]) {
		cut--
	}
	return strings.TrimSpace(clean[:cut])
}

func round1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return math.Round(v*10) / 10
}

func topProcesses(procs []ProcessUsage, limit int) (topCPU, topMem []ProcessUsage) {
	if limit <= 0 || len(procs) == 0 {
		return nil, nil
	}
	valid := make([]ProcessUsage, 0, len(procs))
	for _, p := range procs {
		name := sanitizeProcessName(p.Name)
		if p.PID <= 0 || name == "" {
			continue
		}
		valid = append(valid, ProcessUsage{
			PID:        p.PID,
			Name:       name,
			CPUPercent: round1(p.CPUPercent),
			MemPercent: round1(p.MemPercent),
			MemBytes:   p.MemBytes,
		})
	}
	if len(valid) == 0 {
		return nil, nil
	}
	byCPU := append([]ProcessUsage(nil), valid...)
	sort.Slice(byCPU, func(i, j int) bool {
		if byCPU[i].CPUPercent != byCPU[j].CPUPercent {
			return byCPU[i].CPUPercent > byCPU[j].CPUPercent
		}
		if byCPU[i].MemBytes != byCPU[j].MemBytes {
			return byCPU[i].MemBytes > byCPU[j].MemBytes
		}
		return byCPU[i].PID < byCPU[j].PID
	})
	if len(byCPU) > limit {
		byCPU = byCPU[:limit]
	}

	byMem := append([]ProcessUsage(nil), valid...)
	sort.Slice(byMem, func(i, j int) bool {
		if byMem[i].MemBytes != byMem[j].MemBytes {
			return byMem[i].MemBytes > byMem[j].MemBytes
		}
		if byMem[i].MemPercent != byMem[j].MemPercent {
			return byMem[i].MemPercent > byMem[j].MemPercent
		}
		if byMem[i].CPUPercent != byMem[j].CPUPercent {
			return byMem[i].CPUPercent > byMem[j].CPUPercent
		}
		return byMem[i].PID < byMem[j].PID
	})
	if len(byMem) > limit {
		byMem = byMem[:limit]
	}
	return byCPU, byMem
}

func parsePSProcesses(text string, totalMemBytes uint64) []ProcessUsage {
	var out []ProcessUsage
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		var cols [4]string
		rest := line
		ok := true
		for i := 0; i < 4; i++ {
			rest = strings.TrimLeft(rest, " \t")
			if rest == "" {
				ok = false
				break
			}
			sep := strings.IndexAny(rest, " \t")
			if sep < 0 {
				ok = false
				break
			}
			cols[i] = rest[:sep]
			rest = rest[sep:]
		}
		if !ok {
			continue
		}
		comm := strings.TrimSpace(rest)
		if comm == "" {
			continue
		}
		pid, err := strconv.Atoi(cols[0])
		if err != nil || pid <= 0 {
			continue
		}
		cpuPct, err := strconv.ParseFloat(cols[1], 64)
		if err != nil {
			continue
		}
		memPct, err := strconv.ParseFloat(cols[2], 64)
		if err != nil {
			continue
		}
		rssKiB, err := strconv.ParseUint(cols[3], 10, 64)
		if err != nil {
			continue
		}
		memBytes := rssKiB * 1024
		if memPct <= 0 && totalMemBytes > 0 && memBytes > 0 {
			memPct = float64(memBytes) / float64(totalMemBytes) * 100.0
		}
		name := sanitizeProcessName(comm)
		if name == "" {
			continue
		}
		out = append(out, ProcessUsage{
			PID:        pid,
			Name:       name,
			CPUPercent: round1(cpuPct),
			MemPercent: round1(memPct),
			MemBytes:   memBytes,
		})
	}
	return out
}

func parseLinuxProcStat(raw string) (linuxProcSample, bool) {
	openIdx := strings.IndexByte(raw, '(')
	closeIdx := strings.LastIndexByte(raw, ')')
	if openIdx <= 0 || closeIdx <= openIdx+1 || closeIdx+2 >= len(raw) {
		return linuxProcSample{}, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(raw[:openIdx]))
	if err != nil || pid <= 0 {
		return linuxProcSample{}, false
	}
	comm := sanitizeProcessName(raw[openIdx+1 : closeIdx])
	if comm == "" {
		return linuxProcSample{}, false
	}
	fields := strings.Fields(raw[closeIdx+1:])
	if len(fields) < 22 {
		return linuxProcSample{}, false
	}
	state := fields[0]
	if state == "Z" || state == "X" || state == "x" {
		return linuxProcSample{}, false
	}
	utime, err1 := strconv.ParseUint(fields[11], 10, 64)
	stime, err2 := strconv.ParseUint(fields[12], 10, 64)
	startTime, err3 := strconv.ParseUint(fields[19], 10, 64)
	rssPages, err4 := strconv.ParseInt(fields[21], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return linuxProcSample{}, false
	}
	if rssPages < 0 {
		rssPages = 0
	}
	return linuxProcSample{
		pid:       pid,
		name:      comm,
		cpuTicks:  utime + stime,
		startTime: startTime,
		rssPages:  rssPages,
	}, true
}

func linuxTotalTickDelta(prev, cur linuxCPUTicks) uint64 {
	var total uint64
	for i := 0; i < 8; i++ {
		if cur[i] > prev[i] {
			total += cur[i] - prev[i]
		}
	}
	return total
}

func linuxLogicalCores(stat *linuxStatSnap, fallback int) int {
	if stat != nil && len(stat.cores) > 0 {
		return len(stat.cores)
	}
	if fallback < 1 {
		return 1
	}
	return fallback
}

func linuxPerCoreTickDelta(prev, cur linuxStatSnap, fallbackCores int) float64 {
	// Derive single-core tick denominator from the same /proc/stat snapshots so
	// process CPU% stays accurate when the collector runs under a restricted
	// CPU affinity mask (runtime.NumCPU() < host online CPUs) or across CPU
	// hotplug transitions.
	var matchedDelta uint64
	var matchedCores int
	i, j := 0, 0
	for i < len(prev.cores) && j < len(cur.cores) {
		switch {
		case prev.cores[i].id == cur.cores[j].id:
			matchedDelta += linuxTotalTickDelta(prev.cores[i].ticks, cur.cores[j].ticks)
			matchedCores++
			i++
			j++
		case prev.cores[i].id < cur.cores[j].id:
			i++
		default:
			j++
		}
	}
	if matchedCores > 0 && matchedDelta > 0 {
		return float64(matchedDelta) / float64(matchedCores)
	}
	if !prev.hasAgg || !cur.hasAgg {
		return 0
	}
	deltaAgg := linuxTotalTickDelta(prev.agg, cur.agg)
	if deltaAgg == 0 {
		return 0
	}
	cores := len(cur.cores)
	if cores < 1 {
		cores = len(prev.cores)
	}
	if cores < 1 {
		cores = fallbackCores
	}
	if cores < 1 {
		cores = 1
	}
	return float64(deltaAgg) / float64(cores)
}

func computeLinuxProcessUsage(prev, cur map[linuxProcKey]linuxProcSample, prevSys, curSys linuxStatSnap, fallbackCores int, pageSize, totalMemBytes uint64) []ProcessUsage {
	if len(cur) == 0 {
		return nil
	}
	perCoreTicks := linuxPerCoreTickDelta(prevSys, curSys, fallbackCores)
	out := make([]ProcessUsage, 0, len(cur))
	for key, s := range cur {
		var cpuPct float64
		if perCoreTicks > 0 && prev != nil {
			if p, ok := prev[key]; ok && s.cpuTicks >= p.cpuTicks {
				cpuPct = float64(s.cpuTicks-p.cpuTicks) / perCoreTicks * 100.0
			}
		}
		memBytes := uint64(s.rssPages) * pageSize
		var memPct float64
		if totalMemBytes > 0 && memBytes > 0 {
			memPct = float64(memBytes) / float64(totalMemBytes) * 100.0
		}
		out = append(out, ProcessUsage{
			PID:        s.pid,
			Name:       s.name,
			CPUPercent: round1(cpuPct),
			MemPercent: round1(memPct),
			MemBytes:   memBytes,
		})
	}
	return out
}

type windowsCoreTicks struct {
	idle   uint64
	kernel uint64 // includes idle on Windows
	user   uint64
}

type windowsStatSnap struct {
	hasAgg bool
	agg    windowsCoreTicks
	cores  []windowsCoreTicks
}

func isAbsoluteDiskPath(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	if runtime.GOOS == "windows" {
		if len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' {
			return len(p) == 2 || p[2] == '\\' || p[2] == '/'
		}
		if strings.HasPrefix(p, `\\`) {
			return true
		}
	}
	return false
}

func cleanDiskPath(p string) string {
	if runtime.GOOS == "windows" && !strings.HasPrefix(p, "/") {
		if len(p) == 2 && p[1] == ':' {
			p += `\`
		}
		return filepath.Clean(p)
	}
	return stdpath.Clean(p)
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
	// On Windows, KernelTime includes IdleTime.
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

func computeWindowsCPUDelta(prev, cur windowsStatSnap) (CPUSnapshot, bool) {
	if len(prev.cores) > 0 && len(cur.cores) > 0 {
		n := min(len(prev.cores), len(cur.cores))
		perCore := make([]CoreUsage, 0, n)
		var aggPrev, aggCur windowsCoreTicks
		for i := 0; i < n; i++ {
			cb, cu, cs, cid, cok := windowsTickPct(prev.cores[i], cur.cores[i])
			if !cok {
				cb, cu, cs, cid = 0, 0, 0, 100
			}
			perCore = append(perCore, CoreUsage{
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
			return CPUSnapshot{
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
			return CPUSnapshot{
				Percent:       floatPtr(b),
				UserPercent:   floatPtr(u),
				SystemPercent: floatPtr(s),
				IdlePercent:   floatPtr(id),
			}, true
		}
	}
	return CPUSnapshot{}, false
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
	var out linuxStatSnap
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
			out.cores = append(out.cores, linuxCoreSnap{id: n, ticks: ticks})
		}
	}
	sort.Slice(out.cores, func(i, j int) bool { return out.cores[i].id < out.cores[j].id })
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
	perCore := make([]CoreUsage, 0, len(cur.cores))
	i, j := 0, 0
	for i < len(prev.cores) && j < len(cur.cores) {
		switch {
		case prev.cores[i].id == cur.cores[j].id:
			cb, cu, cs, cid, cok := linuxTickPct(prev.cores[i].ticks, cur.cores[j].ticks)
			if !cok {
				cb, cu, cs, cid = 0, 0, 0, 100
			}
			perCore = append(perCore, CoreUsage{
				Core: cur.cores[j].id, Percent: cb, UserPercent: cu, SystemPercent: cs, IdlePercent: cid,
			})
			i++
			j++
		case prev.cores[i].id < cur.cores[j].id:
			i++
		default:
			j++
		}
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

// Collector samples host CPU, memory, disk, and top-process usage while
// maintaining prior tick state for fast, accurate CPU delta computation.
type Collector struct {
	mu                  sync.Mutex
	initialSampleDelay  time.Duration
	prevDarwin          []darwinCoreTicks
	prevLinux           *linuxStatSnap
	prevWindows         *windowsStatSnap
	prevTime            time.Time
	lastCPU             *CPUSnapshot
	prevLinuxProcs      map[linuxProcKey]linuxProcSample
	prevLinuxProcSys    linuxStatSnap
	hasPrevLinuxProcSys bool
	prevDarwinProcs     map[int]darwinProcSample
	prevDarwinProcTime  time.Time
	prevWindowsProcs    map[windowsProcKey]windowsProcSample
	prevWindowsProcTime time.Time
	lastTopCPU          []ProcessUsage
	lastTopMem          []ProcessUsage
}

func NewCollector(delay time.Duration) *Collector {
	return &Collector{initialSampleDelay: delay}
}

func (c *Collector) Collect(diskPaths []string) Snapshot {
	return c.CollectWithDiskErrors(diskPaths, nil)
}

func (c *Collector) CollectWithDiskErrors(diskPaths []string, diskErrors []DiskSnapshot) Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	hostname, _ := os.Hostname()
	cpu := c.collectCPU()
	mem := collectMemory()
	topCPU, topMem := c.collectTopProcesses(mem.TotalBytes, cpu.LogicalCores)
	var disks []DiskSnapshot
	if len(diskPaths) > 0 || len(diskErrors) == 0 {
		disks = collectDisks(diskPaths)
	}
	if len(diskErrors) > 0 {
		disks = append(disks, diskErrors...)
	}
	return Snapshot{
		Timestamp: time.Now().Format("2006-01-02 15:04:05"),
		Platform:  platformDescription(),
		Hostname:  hostname,
		CPU:       cpu,
		Memory:    mem,
		Disks:     disks,
		TopCPU:    topCPU,
		TopMemory: topMem,
	}
}

func defaultPlatformDescription() string {
	return fmt.Sprintf("%s (%s)", runtime.GOOS, runtime.GOARCH)
}
