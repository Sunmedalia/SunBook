package main

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

type monitorConfig struct {
	refreshInterval int
	diskPaths       []string
	showPerCore     bool
	warnThreshold   int
	critThreshold   int
	statusFormat    string
	liveDuration    int
}

func parseSettings(ctx *sunbookplugin.CallContext) (monitorConfig, error) {
	refresh, ok := ctx.IntSetting("refresh-interval", 2)
	if !ok || refresh < 1 || refresh > 60 {
		return monitorConfig{}, sunbookplugin.NewError("refresh-interval must be an integer between 1 and 60")
	}
	warn, ok := ctx.IntSetting("warn-threshold", 75)
	if !ok || warn < 10 || warn > 99 {
		return monitorConfig{}, sunbookplugin.NewError("warn-threshold must be an integer between 10 and 99")
	}
	crit, ok := ctx.IntSetting("crit-threshold", 90)
	if !ok || crit < 15 || crit > 100 {
		return monitorConfig{}, sunbookplugin.NewError("crit-threshold must be an integer between 15 and 100")
	}
	if crit < warn {
		crit = warn
	}
	liveDuration, ok := ctx.IntSetting("live-duration", 60)
	if !ok || liveDuration < 10 || liveDuration > 110 {
		return monitorConfig{}, sunbookplugin.NewError("live-duration must be an integer between 10 and 110")
	}
	rawPaths, ok := ctx.StringSetting("disk-paths", "")
	if !ok {
		return monitorConfig{}, sunbookplugin.NewError("disk-paths must be a comma-separated string")
	}
	var diskPaths []string
	for _, p := range strings.Split(rawPaths, ",") {
		if t := strings.TrimSpace(p); t != "" {
			diskPaths = append(diskPaths, t)
		}
	}
	showPerCoreRaw, ok := ctx.StringSetting("show-per-core", "yes")
	if !ok {
		return monitorConfig{}, sunbookplugin.NewError("show-per-core must be 'yes' or 'no'")
	}
	showPerCoreRaw = strings.ToLower(strings.TrimSpace(showPerCoreRaw))
	if showPerCoreRaw != "yes" && showPerCoreRaw != "no" {
		return monitorConfig{}, sunbookplugin.NewError("show-per-core must be 'yes' or 'no'")
	}
	statusFmt, ok := ctx.StringSetting("status-format", "full")
	if !ok {
		return monitorConfig{}, sunbookplugin.NewError("status-format must be 'full', 'compact', or 'cpu-mem'")
	}
	statusFmt = strings.ToLower(strings.TrimSpace(statusFmt))
	if statusFmt != "full" && statusFmt != "compact" && statusFmt != "cpu-mem" {
		return monitorConfig{}, sunbookplugin.NewError("status-format must be 'full', 'compact', or 'cpu-mem'")
	}
	return monitorConfig{
		refreshInterval: refresh,
		diskPaths:       diskPaths,
		showPerCore:     showPerCoreRaw == "yes",
		warnThreshold:   warn,
		critThreshold:   crit,
		statusFormat:    statusFmt,
		liveDuration:    liveDuration,
	}, nil
}

func primaryDisk(snap systemSnapshot) *diskSnapshot {
	for i := range snap.Disks {
		if snap.Disks[i].Percent != nil {
			return &snap.Disks[i]
		}
	}
	return nil
}

func fmtPct(val *float64, decimals int) string {
	if val == nil {
		return "N/A"
	}
	if decimals == 0 {
		return fmt.Sprintf("%.0f%%", *val)
	}
	return fmt.Sprintf("%.*f%%", decimals, *val)
}

func statusLevel(val *float64, cfg monitorConfig) string {
	if val == nil {
		return "N/A"
	}
	if *val >= float64(cfg.critThreshold) {
		return "HIGH"
	}
	if *val >= float64(cfg.warnThreshold) {
		return "WARN"
	}
	return "OK"
}

func computeTone(values []*float64, cfg monitorConfig) string {
	hasValid := false
	peak := 0.0
	for _, v := range values {
		if v == nil {
			continue
		}
		if !hasValid || *v > peak {
			peak = *v
			hasValid = true
		}
	}
	if !hasValid {
		return "muted"
	}
	if peak >= float64(cfg.critThreshold) {
		return "danger"
	}
	if peak >= float64(cfg.warnThreshold) {
		return "warning"
	}
	return "normal"
}

func truncateUTF8(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	const suffix = "…"
	limit := maxBytes - len(suffix)
	if limit <= 0 {
		return suffix
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return strings.TrimRight(text[:cut], " \t") + suffix
}

func buildStatusBar(snap systemSnapshot, cfg monitorConfig) *sunbookplugin.StatusBarResult {
	disk := primaryDisk(snap)
	cpuPct := snap.CPU.Percent
	memPct := snap.Memory.Percent
	var diskPct *float64
	if disk != nil {
		diskPct = disk.Percent
	}
	cStr := fmtPct(cpuPct, 0)
	mStr := fmtPct(memPct, 0)
	dStr := fmtPct(diskPct, 0)

	var text, shortText string
	switch cfg.statusFormat {
	case "compact":
		text = fmt.Sprintf("C:%s M:%s D:%s", cStr, mStr, dStr)
		shortText = fmt.Sprintf("C:%s M:%s", cStr, mStr)
	case "cpu-mem":
		text = fmt.Sprintf("CPU %s · MEM %s", cStr, mStr)
		shortText = fmt.Sprintf("C:%s M:%s", cStr, mStr)
	default:
		text = fmt.Sprintf("CPU %s · MEM %s · DISK %s", cStr, mStr, dStr)
		shortText = fmt.Sprintf("C:%s M:%s D:%s", cStr, mStr, dStr)
	}

	relevant := []*float64{cpuPct, memPct}
	if cfg.statusFormat != "cpu-mem" {
		relevant = append(relevant, diskPct)
	}
	tone := computeTone(relevant, cfg)

	var tipParts []string
	if snap.Remote {
		if snap.Target != "" {
			tipParts = append(tipParts, "[SSH: "+snap.Target+"]")
		} else {
			tipParts = append(tipParts, "[SSH]")
		}
	}
	if snap.Remote && cpuPct == nil && memPct == nil && diskPct == nil && snap.CPU.Note != "" {
		tipParts = append(tipParts, snap.CPU.Note)
	} else {
		cpuTip := "CPU " + fmtPct(cpuPct, 1)
		if snap.CPU.LoadAvg != nil {
			cpuTip += fmt.Sprintf(" (load %.2f)", snap.CPU.LoadAvg[0])
		}
		tipParts = append(tipParts, cpuTip)
		if snap.Memory.TotalBytes > 0 {
			tipParts = append(tipParts, fmt.Sprintf("Mem %s/%s (%s)", formatBytes(snap.Memory.UsedBytes), formatBytes(snap.Memory.TotalBytes), fmtPct(memPct, 1)))
		} else {
			tipParts = append(tipParts, "Mem "+fmtPct(memPct, 1))
		}
		if disk != nil {
			tipParts = append(tipParts, fmt.Sprintf("Disk %s %s/%s (%s)", disk.Path, formatBytes(disk.UsedBytes), formatBytes(disk.TotalBytes), fmtPct(diskPct, 1)))
		}
	}
	tipParts = append(tipParts, "Click for dashboard")

	return &sunbookplugin.StatusBarResult{
		Text:            text,
		ShortText:       shortText,
		Tooltip:         truncateUTF8(strings.Join(tipParts, " · "), 196),
		Tone:            tone,
		IntervalSeconds: cfg.refreshInterval,
	}
}

func formatHostLabel(snap systemSnapshot) string {
	if !snap.Remote {
		return snap.Platform
	}
	label := "SSH"
	if snap.Target != "" {
		label = "SSH " + snap.Target
	}
	if snap.Hostname != "" && snap.Hostname != snap.Target {
		label += " (" + snap.Hostname + ")"
	}
	if snap.Platform != "" {
		label += " · " + snap.Platform
	}
	return label
}

func formatPopoverSubtitle(snap systemSnapshot) string {
	ts := snap.Timestamp
	if _, clock, ok := strings.Cut(ts, " "); ok && clock != "" {
		ts = clock
	}
	host := formatHostLabel(snap)
	if snap.Remote {
		if snap.Target != "" {
			host = "SSH " + snap.Target
		} else {
			host = "SSH"
		}
	}
	if host == "" {
		return ts
	}
	if ts == "" {
		return host
	}
	return truncateUTF8(host+" · "+ts, 120)
}

func truncateProcessLabel(name string, maxRunes int) string {
	clean := strings.ReplaceAll(name, "|", "/")
	clean = strings.ReplaceAll(clean, "`", "'")
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	if maxRunes <= 1 {
		return "…"
	}
	return strings.TrimRight(string(runes[:maxRunes-1]), " ") + "…"
}

func renderPopoverOverviewMarkdown(snap systemSnapshot, cfg monitorConfig, liveNote string) string {
	cpu := snap.CPU
	mem := snap.Memory
	primary := primaryDisk(snap)

	var lines []string
	if snap.Remote && cpu.Percent == nil && mem.Percent == nil && cpu.Note != "" {
		lines = append(lines, "> Remote metrics unavailable: "+cpu.Note, "")
	}
	if liveNote != "" {
		lines = append(lines, "> "+liveNote, "")
	}

	lines = append(lines,
		"| Metric | Usage | Detail |",
		"| --- | ---: | --- |",
	)
	cpuDetail := fmt.Sprintf("%dL", cpu.LogicalCores)
	if cpu.PhysicalCores > 0 {
		cpuDetail = fmt.Sprintf("%dP/%dL", cpu.PhysicalCores, cpu.LogicalCores)
	}
	if cpu.LoadAvg != nil {
		cpuDetail += fmt.Sprintf(" · %.2f", cpu.LoadAvg[0])
	}
	lines = append(lines, fmt.Sprintf("| **CPU** | %s | `%s` %s · %s |", fmtPct(cpu.Percent, 1), renderBar(cpu.Percent, 8), statusLevel(cpu.Percent, cfg), cpuDetail))

	memDetail := mem.Error
	if mem.TotalBytes > 0 {
		memDetail = fmt.Sprintf("%s / %s", formatBytes(mem.UsedBytes), formatBytes(mem.TotalBytes))
	} else if memDetail == "" {
		memDetail = "Unavailable"
	}
	lines = append(lines, fmt.Sprintf("| **Memory** | %s | `%s` %s · %s |", fmtPct(mem.Percent, 1), renderBar(mem.Percent, 8), statusLevel(mem.Percent, cfg), memDetail))

	if primary != nil {
		diskDetail := fmt.Sprintf("`%s` %s / %s", primary.Path, formatBytes(primary.UsedBytes), formatBytes(primary.TotalBytes))
		lines = append(lines, fmt.Sprintf("| **Disk** | %s | `%s` %s · %s |", fmtPct(primary.Percent, 1), renderBar(primary.Percent, 8), statusLevel(primary.Percent, cfg), diskDetail))
	} else {
		lines = append(lines, "| **Disk** | N/A | `░░░░░░░░` N/A · No mount |")
	}

	var details []string
	if cpu.UserPercent != nil {
		details = append(details, fmt.Sprintf("- **CPU**: User `%s` · Sys `%s` · Idle `%s`", fmtPct(cpu.UserPercent, 1), fmtPct(cpu.SystemPercent, 1), fmtPct(cpu.IdlePercent, 1)))
	}
	if cpu.LoadAvg != nil {
		details = append(details, fmt.Sprintf("- **Load**: `%.2f` (1m) · `%.2f` (5m) · `%.2f` (15m)", cpu.LoadAvg[0], cpu.LoadAvg[1], cpu.LoadAvg[2]))
	}
	if cpu.Note != "" && !(snap.Remote && cpu.Percent == nil && mem.Percent == nil) {
		details = append(details, "- **Note**: "+cpu.Note)
	}
	if mem.TotalBytes > 0 {
		var memParts []string
		if mem.AppBytes > 0 && (mem.WiredBytes > 0 || mem.CompressedBytes > 0) {
			memParts = append(memParts,
				"App `"+formatBytes(mem.AppBytes)+"`",
				"Wired `"+formatBytes(mem.WiredBytes)+"`",
				"Comp `"+formatBytes(mem.CompressedBytes)+"`",
			)
		} else {
			memParts = append(memParts, "Avail `"+formatBytes(mem.AvailableBytes)+"`")
		}
		if mem.CachedBytes > 0 {
			memParts = append(memParts, "Cache `"+formatBytes(mem.CachedBytes)+"`")
		}
		if mem.SwapTotalBytes > 0 {
			memParts = append(memParts, fmt.Sprintf("Swap `%s/%s`", formatBytes(mem.SwapUsedBytes), formatBytes(mem.SwapTotalBytes)))
		}
		if len(memParts) > 0 {
			details = append(details, "- **Memory**: "+strings.Join(memParts, " · "))
		}
	}
	if len(snap.Disks) > 0 {
		for _, disk := range snap.Disks {
			if disk.Error != "" {
				details = append(details, fmt.Sprintf("- **Disk** `%s`: %s", disk.Path, disk.Error))
			} else {
				details = append(details, fmt.Sprintf("- **Disk** `%s`: %s (%s / %s · free %s)", disk.Path, fmtPct(disk.Percent, 1), formatBytes(disk.UsedBytes), formatBytes(disk.TotalBytes), formatBytes(disk.AvailableBytes)))
			}
		}
	}
	if len(details) > 0 {
		lines = append(lines, "")
		lines = append(lines, details...)
	}

	if cfg.showPerCore && len(cpu.PerCore) > 0 {
		lines = append(lines, "", "### Per-Core CPU", "", "| Core | Usage | Breakdown |", "| --- | ---: | --- |")
		for _, entry := range cpu.PerCore {
			p := entry.Percent
			lines = append(lines, fmt.Sprintf("| CPU %d | %.1f%% | `%s` U %.1f%% · S %.1f%% |", entry.Core, entry.Percent, renderBar(&p, 8), entry.UserPercent, entry.SystemPercent))
		}
	}
	return strings.Join(lines, "\n")
}

func renderPopoverTopProcessesMarkdown(snap systemSnapshot) string {
	var lines []string
	if snap.Remote && snap.CPU.Percent == nil && snap.Memory.Percent == nil && snap.CPU.Note != "" {
		return "> Remote metrics unavailable: " + snap.CPU.Note
	}

	lines = append(lines, "### Top 3 CPU", "")
	if len(snap.TopCPU) > 0 {
		lines = append(lines,
			"| # | Process | PID | CPU | MEM |",
			"| ---: | --- | ---: | ---: | ---: |",
		)
		limit := len(snap.TopCPU)
		if limit > 3 {
			limit = 3
		}
		for i := 0; i < limit; i++ {
			p := snap.TopCPU[i]
			lines = append(lines, fmt.Sprintf("| %d | `%s` | %d | **%.1f%%** | %s |",
				i+1, truncateProcessLabel(p.Name, 18), p.PID, p.CPUPercent, formatBytes(p.MemBytes)))
		}
	} else {
		lines = append(lines, "_No CPU process data available._")
	}

	lines = append(lines, "", "### Top 3 Memory", "")
	if len(snap.TopMemory) > 0 {
		lines = append(lines,
			"| # | Process | PID | MEM | Share |",
			"| ---: | --- | ---: | ---: | ---: |",
		)
		limit := len(snap.TopMemory)
		if limit > 3 {
			limit = 3
		}
		for i := 0; i < limit; i++ {
			p := snap.TopMemory[i]
			lines = append(lines, fmt.Sprintf("| %d | `%s` | %d | **%s** | %.1f%% |",
				i+1, truncateProcessLabel(p.Name, 18), p.PID, formatBytes(p.MemBytes), p.MemPercent))
		}
	} else {
		lines = append(lines, "_No memory process data available._")
	}
	return strings.Join(lines, "\n")
}

func buildMonitorPopover(snap systemSnapshot, cfg monitorConfig, title, liveNote string, refreshSeconds int) *sunbookplugin.Popover {
	return &sunbookplugin.Popover{
		Anchor:         "statusBar",
		Title:          title,
		Subtitle:       formatPopoverSubtitle(snap),
		Width:          62,
		MaxHeight:      21,
		RefreshSeconds: refreshSeconds,
		ActiveTab:      "overview",
		Tabs: []sunbookplugin.PopoverTab{
			{
				ID:    "overview",
				Title: "Overview",
				Kind:  "markdown",
				Text:  renderPopoverOverviewMarkdown(snap, cfg, liveNote),
			},
			{
				ID:    "top",
				Title: "Top 3",
				Kind:  "markdown",
				Text:  renderPopoverTopProcessesMarkdown(snap),
			},
		},
	}
}

func renderDashboardMarkdown(snap systemSnapshot, cfg monitorConfig, liveNote string) string {
	cpu := snap.CPU
	mem := snap.Memory
	primary := primaryDisk(snap)

	lines := []string{
		"# System Monitor",
		"",
		fmt.Sprintf("Updated: `%s` · Host: `%s`", snap.Timestamp, formatHostLabel(snap)),
	}
	if snap.Remote && cpu.Percent == nil && mem.Percent == nil && cpu.Note != "" {
		lines = append(lines, "", "> Remote metrics unavailable: "+cpu.Note)
	}
	if liveNote != "" {
		lines = append(lines, "", "> "+liveNote)
	}
	lines = append(lines,
		"",
		"## Overview",
		"",
		"| Metric | Usage | Detail |",
		"| --- | ---: | --- |",
	)

	cpuDetail := fmt.Sprintf("%dL", cpu.LogicalCores)
	if cpu.PhysicalCores > 0 {
		cpuDetail = fmt.Sprintf("%dP/%dL", cpu.PhysicalCores, cpu.LogicalCores)
	}
	if cpu.LoadAvg != nil {
		cpuDetail += fmt.Sprintf(" · load %.2f", cpu.LoadAvg[0])
	}
	lines = append(lines, fmt.Sprintf("| **CPU** | %s | `%s` %s · %s |", fmtPct(cpu.Percent, 1), renderBar(cpu.Percent, 10), statusLevel(cpu.Percent, cfg), cpuDetail))

	memDetail := mem.Error
	if mem.TotalBytes > 0 {
		memDetail = fmt.Sprintf("%s / %s", formatBytes(mem.UsedBytes), formatBytes(mem.TotalBytes))
	} else if memDetail == "" {
		memDetail = "Unavailable"
	}
	lines = append(lines, fmt.Sprintf("| **Memory** | %s | `%s` %s · %s |", fmtPct(mem.Percent, 1), renderBar(mem.Percent, 10), statusLevel(mem.Percent, cfg), memDetail))

	if primary != nil {
		diskDetail := fmt.Sprintf("`%s` %s / %s", primary.Path, formatBytes(primary.UsedBytes), formatBytes(primary.TotalBytes))
		lines = append(lines, fmt.Sprintf("| **Disk** | %s | `%s` %s · %s |", fmtPct(primary.Percent, 1), renderBar(primary.Percent, 10), statusLevel(primary.Percent, cfg), diskDetail))
	} else {
		lines = append(lines, "| **Disk** | N/A | `░░░░░░░░░░` N/A · No readable mount |")
	}

	lines = append(lines, "", "## CPU", "")
	if cpu.Note != "" {
		lines = append(lines, "- Note: "+cpu.Note)
	}
	if cpu.Model != "" {
		lines = append(lines, fmt.Sprintf("- Hardware: `%s`", cpu.Model))
	}
	if cpu.UserPercent != nil {
		lines = append(lines, fmt.Sprintf("- Breakdown: User **%s** · System **%s** · Idle **%s**", fmtPct(cpu.UserPercent, 1), fmtPct(cpu.SystemPercent, 1), fmtPct(cpu.IdlePercent, 1)))
	}
	if cpu.LoadAvg != nil {
		lines = append(lines, fmt.Sprintf("- Load Average: `1m %.2f` · `5m %.2f` · `15m %.2f`", cpu.LoadAvg[0], cpu.LoadAvg[1], cpu.LoadAvg[2]))
	}
	if cfg.showPerCore && len(cpu.PerCore) > 0 {
		lines = append(lines, "", "| Core | Usage | Breakdown |", "| --- | ---: | --- |")
		for _, entry := range cpu.PerCore {
			p := entry.Percent
			lines = append(lines, fmt.Sprintf("| CPU %d | %.1f%% | `%s` U %.1f%% · S %.1f%% |", entry.Core, entry.Percent, renderBar(&p, 10), entry.UserPercent, entry.SystemPercent))
		}
	}

	lines = append(lines, "", "## Memory", "")
	if mem.TotalBytes > 0 {
		tot := float64(mem.TotalBytes)
		availPct := floatPtr(float64(mem.AvailableBytes) / tot * 100.0)
		lines = append(lines,
			"| Metric | Size | Share |",
			"| --- | ---: | ---: |",
			fmt.Sprintf("| Total | %s | 100.0%% |", formatBytes(mem.TotalBytes)),
			fmt.Sprintf("| Used | %s | %s |", formatBytes(mem.UsedBytes), fmtPct(mem.Percent, 1)),
			fmt.Sprintf("| Available | %s | %s |", formatBytes(mem.AvailableBytes), fmtPct(availPct, 1)),
		)
		if mem.AppBytes > 0 && (mem.WiredBytes > 0 || mem.CompressedBytes > 0) {
			lines = append(lines,
				fmt.Sprintf("| App Memory | %s | %s |", formatBytes(mem.AppBytes), fmtPct(floatPtr(float64(mem.AppBytes)/tot*100.0), 1)),
				fmt.Sprintf("| Wired Memory | %s | %s |", formatBytes(mem.WiredBytes), fmtPct(floatPtr(float64(mem.WiredBytes)/tot*100.0), 1)),
				fmt.Sprintf("| Compressed | %s | %s |", formatBytes(mem.CompressedBytes), fmtPct(floatPtr(float64(mem.CompressedBytes)/tot*100.0), 1)),
			)
		}
		if mem.CachedBytes > 0 {
			lines = append(lines, fmt.Sprintf("| Cached Files | %s | %s |", formatBytes(mem.CachedBytes), fmtPct(floatPtr(float64(mem.CachedBytes)/tot*100.0), 1)))
		}
		if mem.SwapTotalBytes > 0 {
			swapPct := floatPtr(float64(mem.SwapUsedBytes) / float64(mem.SwapTotalBytes) * 100.0)
			lines = append(lines, fmt.Sprintf("| Swap Used | %s / %s | %s |", formatBytes(mem.SwapUsedBytes), formatBytes(mem.SwapTotalBytes), fmtPct(swapPct, 1)))
		}
	} else {
		errText := mem.Error
		if errText == "" {
			errText = "unknown error"
		}
		lines = append(lines, "Memory details unavailable: "+errText)
	}

	lines = append(lines, "", "## Disks", "")
	if len(snap.Disks) > 0 {
		lines = append(lines, "| Mount | Usage | Space |", "| --- | ---: | --- |")
		for _, disk := range snap.Disks {
			if disk.Error != "" {
				lines = append(lines, fmt.Sprintf("| `%s` | Error | %s |", disk.Path, disk.Error))
			} else {
				lines = append(lines, fmt.Sprintf("| `%s` | %s | `%s` %s / %s (free %s) |", disk.Path, fmtPct(disk.Percent, 1), renderBar(disk.Percent, 10), formatBytes(disk.UsedBytes), formatBytes(disk.TotalBytes), formatBytes(disk.AvailableBytes)))
			}
		}
	} else {
		lines = append(lines, "No readable disk mounts found.")
	}

	if len(snap.TopCPU) > 0 || len(snap.TopMemory) > 0 {
		lines = append(lines, "", "## Top Processes", "", renderPopoverTopProcessesMarkdown(snap))
	}

	lines = append(lines,
		"",
		"---",
		fmt.Sprintf("Thresholds: Warning ≥ `%d%%` · Critical ≥ `%d%%` · Interval `%ds` · Press `a` to Refresh, `g` to Configure, `Esc` to Close.", cfg.warnThreshold, cfg.critThreshold, cfg.refreshInterval),
		"",
	)
	return strings.Join(lines, "\n")
}

func renderSnapshotBody(snap systemSnapshot, cfg monitorConfig) string {
	cpu := snap.CPU
	mem := snap.Memory
	lines := []string{
		"Updated:  " + snap.Timestamp,
	}
	if snap.Remote {
		lines = append(lines, "Target:   "+formatHostLabel(snap))
	} else {
		lines = append(lines, "Platform: "+snap.Platform)
	}
	lines = append(lines,
		"",
		fmt.Sprintf("CPU:      %6s  [%s]  (%s)", fmtPct(cpu.Percent, 1), renderBar(cpu.Percent, 20), statusLevel(cpu.Percent, cfg)),
	)
	if cpu.UserPercent != nil {
		lines = append(lines, fmt.Sprintf("          User %.1f%% · System %.1f%% · Idle %.1f%%", *cpu.UserPercent, *cpu.SystemPercent, *cpu.IdlePercent))
	}
	if cpu.LoadAvg != nil {
		lines = append(lines, fmt.Sprintf("          Load average: %.2f, %.2f, %.2f (%d cores)", cpu.LoadAvg[0], cpu.LoadAvg[1], cpu.LoadAvg[2], cpu.LogicalCores))
	}
	if cpu.Note != "" {
		lines = append(lines, "          Note: "+cpu.Note)
	}
	lines = append(lines, "")
	if mem.TotalBytes > 0 {
		lines = append(lines,
			fmt.Sprintf("Memory:   %6s  [%s]  (%s)", fmtPct(mem.Percent, 1), renderBar(mem.Percent, 20), statusLevel(mem.Percent, cfg)),
			fmt.Sprintf("          Used %s / %s · Available %s", formatBytes(mem.UsedBytes), formatBytes(mem.TotalBytes), formatBytes(mem.AvailableBytes)),
		)
		if mem.CachedBytes > 0 {
			lines = append(lines, "          Cached "+formatBytes(mem.CachedBytes))
		}
	} else {
		errText := mem.Error
		if errText == "" {
			errText = "unknown"
		}
		lines = append(lines, fmt.Sprintf("Memory:   Unavailable (%s)", errText))
	}
	lines = append(lines, "", "Disks:")
	for _, disk := range snap.Disks {
		if disk.Error != "" {
			lines = append(lines, fmt.Sprintf("  %s: error (%s)", disk.Path, disk.Error))
		} else {
			lines = append(lines, fmt.Sprintf("  %-18s %6s  [%s]  %s / %s (free %s)",
				disk.Path, fmtPct(disk.Percent, 1), renderBar(disk.Percent, 16),
				formatBytes(disk.UsedBytes), formatBytes(disk.TotalBytes), formatBytes(disk.AvailableBytes)))
		}
	}
	return strings.Join(lines, "\n")
}

type systemMonitorApp struct {
	mu                       sync.Mutex
	collector                collector
	now                      func() time.Time
	liveStarted              *time.Time
	liveLastSample           time.Time
	liveCached               *systemSnapshot
	liveHostKey              string
	liveWorkspaceGen         uint64
	liveCachedRPCUnavailable bool
}

func snapshotFromHostMetrics(hm *sunbookplugin.HostMetrics, ws *sunbookplugin.WorkspaceContext) systemSnapshot {
	cores := make([]coreUsage, len(hm.CPU.PerCore))
	for i, c := range hm.CPU.PerCore {
		cores[i] = coreUsage{
			Core:          c.Core,
			Percent:       c.Percent,
			UserPercent:   c.UserPercent,
			SystemPercent: c.SystemPercent,
			IdlePercent:   c.IdlePercent,
		}
	}
	disks := make([]diskSnapshot, len(hm.Disks))
	for i, d := range hm.Disks {
		disks[i] = diskSnapshot{
			Path:           d.Path,
			TotalBytes:     d.TotalBytes,
			UsedBytes:      d.UsedBytes,
			AvailableBytes: d.AvailableBytes,
			FreeBytes:      d.FreeBytes,
			Percent:        d.Percent,
			Error:          d.Error,
		}
	}
	topCPU := make([]processUsage, len(hm.TopCPU))
	for i, p := range hm.TopCPU {
		topCPU[i] = processUsage{
			PID:        p.PID,
			Name:       p.Name,
			CPUPercent: p.CPUPercent,
			MemPercent: p.MemPercent,
			MemBytes:   p.MemBytes,
		}
	}
	topMem := make([]processUsage, len(hm.TopMemory))
	for i, p := range hm.TopMemory {
		topMem[i] = processUsage{
			PID:        p.PID,
			Name:       p.Name,
			CPUPercent: p.CPUPercent,
			MemPercent: p.MemPercent,
			MemBytes:   p.MemBytes,
		}
	}
	remote := hm.Remote || (ws != nil && ws.IsRemote)
	target := hm.Target
	if target == "" && ws != nil && ws.Host != "" {
		target = ws.Host
	}
	if target == "" {
		target = hm.Hostname
	}
	return systemSnapshot{
		Timestamp: hm.Timestamp,
		Platform:  hm.Platform,
		Hostname:  hm.Hostname,
		Target:    target,
		Remote:    remote,
		CPU: cpuSnapshot{
			Percent:       hm.CPU.Percent,
			UserPercent:   hm.CPU.UserPercent,
			SystemPercent: hm.CPU.SystemPercent,
			IdlePercent:   hm.CPU.IdlePercent,
			PerCore:       cores,
			Estimated:     hm.CPU.Estimated,
			LogicalCores:  hm.CPU.LogicalCores,
			PhysicalCores: hm.CPU.PhysicalCores,
			Model:         hm.CPU.Model,
			LoadAvg:       hm.CPU.LoadAvg,
			Note:          hm.CPU.Note,
		},
		Memory: memSnapshot{
			TotalBytes:      hm.Memory.TotalBytes,
			UsedBytes:       hm.Memory.UsedBytes,
			AvailableBytes:  hm.Memory.AvailableBytes,
			Percent:         hm.Memory.Percent,
			AppBytes:        hm.Memory.AppBytes,
			WiredBytes:      hm.Memory.WiredBytes,
			CompressedBytes: hm.Memory.CompressedBytes,
			CachedBytes:     hm.Memory.CachedBytes,
			SwapTotalBytes:  hm.Memory.SwapTotalBytes,
			SwapUsedBytes:   hm.Memory.SwapUsedBytes,
			Source:          hm.Memory.Source,
			Error:           hm.Memory.Error,
		},
		Disks:     disks,
		TopCPU:    topCPU,
		TopMemory: topMem,
	}
}

func (a *systemMonitorApp) unavailableRemoteSnapshot(ctx *sunbookplugin.CallContext) systemSnapshot {
	target := ""
	platform := "remote"
	if ctx != nil && ctx.Workspace != nil {
		target = ctx.Workspace.Host
		if ctx.Workspace.OS != "" || ctx.Workspace.Arch != "" {
			platform = strings.Trim(ctx.Workspace.OS+"/"+ctx.Workspace.Arch, "/")
		}
	}
	errMsg := ""
	if ctx != nil {
		errMsg = strings.TrimSpace(ctx.HostMetricsError)
	}
	if errMsg == "" {
		errMsg = "Remote host metrics unavailable; update or reconnect the Remote-SSH server."
	}
	return systemSnapshot{
		Timestamp: a.now().Format("2006-01-02 15:04:05"),
		Platform:  platform,
		Target:    target,
		Remote:    true,
		CPU: cpuSnapshot{
			Note: errMsg,
		},
		Memory: memSnapshot{
			Error: errMsg,
		},
	}
}

func (a *systemMonitorApp) collectSnapshot(ctx *sunbookplugin.CallContext, cfg monitorConfig) systemSnapshot {
	if ctx != nil {
		if ctx.HostMetrics != nil {
			snap := snapshotFromHostMetrics(ctx.HostMetrics, ctx.Workspace)
			if !snap.Remote && snap.CPU.Estimated {
				local := a.collector.Collect(cfg.diskPaths)
				if !local.CPU.Estimated && local.CPU.Percent != nil {
					local.TopCPU = snap.TopCPU
					local.TopMemory = snap.TopMemory
					return local
				}
			}
			return snap
		}
		if (ctx.Workspace != nil && ctx.Workspace.IsRemote) || (ctx.Workspace == nil && ctx.HostMetricsError != "") {
			return a.unavailableRemoteSnapshot(ctx)
		}
	}
	return a.collector.Collect(cfg.diskPaths)
}

func workspaceHostKey(ctx *sunbookplugin.CallContext) string {
	if ctx == nil {
		return "local"
	}
	if ctx.HostMetrics != nil && ctx.HostMetrics.Remote {
		return "ssh:" + ctx.HostMetrics.Target
	}
	if ctx.Workspace != nil && ctx.Workspace.IsRemote {
		return "ssh:" + ctx.Workspace.Host
	}
	return "local"
}

func workspaceGeneration(ctx *sunbookplugin.CallContext) uint64 {
	if ctx == nil || ctx.Workspace == nil {
		return 0
	}
	return ctx.Workspace.Generation
}

func isRemoteMetricsRPCUnavailable(ctx *sunbookplugin.CallContext) bool {
	if ctx == nil || ctx.HostMetrics != nil {
		return false
	}
	return (ctx.Workspace != nil && ctx.Workspace.IsRemote) || (ctx.Workspace == nil && ctx.HostMetricsError != "")
}

func newSystemMonitorApp(col collector, clock func() time.Time) *systemMonitorApp {
	if col == nil {
		col = newMetricsCollector(150 * time.Millisecond)
	}
	if clock == nil {
		clock = time.Now
	}
	return &systemMonitorApp{collector: col, now: clock}
}

func (a *systemMonitorApp) withStatusBar(ctx *sunbookplugin.CallContext, res sunbookplugin.Result, snap systemSnapshot, cfg monitorConfig) sunbookplugin.Result {
	if ctx.HasCapability("statusbar.v1") {
		res.StatusBar = buildStatusBar(snap, cfg)
	}
	return res
}

func (a *systemMonitorApp) statusBar(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	cfg, err := parseSettings(ctx)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	snap := a.collectSnapshot(ctx, cfg)
	sb := buildStatusBar(snap, cfg)
	res := sunbookplugin.Result{Message: sb.Text}
	if ctx.HasCapability("statusbar.v1") {
		res.StatusBar = sb
	}
	return res, nil
}

func (a *systemMonitorApp) snapshot(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	cfg, err := parseSettings(ctx)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	snap := a.collectSnapshot(ctx, cfg)
	res := sunbookplugin.Result{
		Title: "System Usage Snapshot",
		Body:  renderSnapshotBody(snap, cfg),
	}
	return a.withStatusBar(ctx, res, snap, cfg), nil
}

func (a *systemMonitorApp) dashboard(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	cfg, err := parseSettings(ctx)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	a.mu.Lock()
	a.liveStarted = nil
	a.liveLastSample = time.Time{}
	a.liveCached = nil
	a.liveHostKey = ""
	a.liveWorkspaceGen = 0
	a.liveCachedRPCUnavailable = false
	a.mu.Unlock()

	snap := a.collectSnapshot(ctx, cfg)
	sb := buildStatusBar(snap, cfg)
	if ctx.HasCapability("popover.v1") {
		res := sunbookplugin.Result{
			Title:   "System Monitor",
			Message: sb.Text,
			Popover: buildMonitorPopover(snap, cfg, "System Monitor", "", cfg.refreshInterval),
		}
		return a.withStatusBar(ctx, res, snap, cfg), nil
	}
	if !ctx.HasCapability("preview.markdown.static") {
		res := sunbookplugin.Result{
			Title: "System Monitor",
			Body:  renderSnapshotBody(snap, cfg),
		}
		return a.withStatusBar(ctx, res, snap, cfg), nil
	}
	res := sunbookplugin.Result{
		Title:   "System Monitor",
		Message: sb.Text,
		Preview: &sunbookplugin.Preview{
			Kind: "markdown",
			Mode: "static",
			Text: renderDashboardMarkdown(snap, cfg, ""),
		},
	}
	return a.withStatusBar(ctx, res, snap, cfg), nil
}

func (a *systemMonitorApp) liveDashboard(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	cfg, err := parseSettings(ctx)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	usePopover := ctx.HasCapability("popover.v1")
	if !usePopover && !ctx.HasCapability("preview.markdown.static") {
		return a.snapshot(ctx)
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	now := a.now()
	hostKey := workspaceHostKey(ctx)
	wsGen := workspaceGeneration(ctx)
	if a.liveStarted == nil || a.liveHostKey != hostKey {
		t := now
		a.liveStarted = &t
		a.liveLastSample = time.Time{}
		a.liveCached = nil
		a.liveHostKey = hostKey
		a.liveWorkspaceGen = wsGen
		a.liveCachedRPCUnavailable = false
	} else if a.liveWorkspaceGen != wsGen {
		a.liveLastSample = time.Time{}
		a.liveCached = nil
		a.liveWorkspaceGen = wsGen
		a.liveCachedRPCUnavailable = false
	}
	elapsed := now.Sub(*a.liveStarted).Seconds()
	duration := float64(cfg.liveDuration)
	shouldStop := elapsed >= duration
	canPoll := usePopover || ctx.HasCapability("preview.markdown.poll")

	rpcUnavailable := isRemoteMetricsRPCUnavailable(ctx)
	rpcStateChanged := a.liveCached != nil && a.liveCachedRPCUnavailable != rpcUnavailable
	forceSample := ctx != nil && ctx.ManualRefresh
	if a.liveCached == nil || forceSample || rpcStateChanged || now.Sub(a.liveLastSample).Seconds() >= float64(cfg.refreshInterval) || shouldStop {
		s := a.collectSnapshot(ctx, cfg)
		a.liveCached = &s
		a.liveLastSample = now
		a.liveCachedRPCUnavailable = rpcUnavailable
	}
	snap := *a.liveCached

	var note string
	var pending bool
	if !canPoll {
		note = "Live polling requires a newer SunBook host · press `a` to Refresh manually."
		pending = false
		a.liveStarted = nil
		a.liveCached = nil
		a.liveLastSample = time.Time{}
		a.liveCachedRPCUnavailable = false
	} else if shouldStop {
		note = fmt.Sprintf("Live watch paused after %ds · click **Refresh** (`a`) to start another live window.", cfg.liveDuration)
		pending = false
		a.liveStarted = nil
		a.liveCached = nil
		a.liveLastSample = time.Time{}
		a.liveCachedRPCUnavailable = false
	} else {
		remaining := int(math.Round(duration - elapsed))
		if remaining < 1 {
			remaining = 1
		}
		note = fmt.Sprintf("Live watch active (every `%ds`, `%ds` remaining) · press `Esc` to close.", cfg.refreshInterval, remaining)
		pending = true
	}

	if usePopover {
		res := sunbookplugin.Result{
			Title:   "System Monitor (Live)",
			Pending: pending,
			Popover: buildMonitorPopover(snap, cfg, "System Monitor (Live)", note, 0),
		}
		return a.withStatusBar(ctx, res, snap, cfg), nil
	}
	res := sunbookplugin.Result{
		Title:   "System Monitor (Live)",
		Pending: pending,
		Preview: &sunbookplugin.Preview{
			Kind: "markdown",
			Mode: "static",
			Text: renderDashboardMarkdown(snap, cfg, note),
		},
	}
	return a.withStatusBar(ctx, res, snap, cfg), nil
}

func createPlugin(col collector, clock func() time.Time) (*sunbookplugin.Plugin, *systemMonitorApp) {
	app := newSystemMonitorApp(col, clock)
	p := sunbookplugin.New(map[string]sunbookplugin.Handler{
		"dashboard":      app.dashboard,
		"live-dashboard": app.liveDashboard,
		"snapshot":       app.snapshot,
		"status-bar":     app.statusBar,
	})
	return p, app
}

func main() {
	p, _ := createPlugin(nil, nil)
	p.Run()
}
