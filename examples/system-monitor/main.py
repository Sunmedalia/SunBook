"""System Monitor plugin for SunBook API v1 (statusbar.v1 + preview.markdown.static)."""

import time

from metrics import MetricsCollector, format_bytes, render_bar
from sunbook_plugin import Plugin, PluginError


def parse_settings(values=None):
    values = values or {}
    refresh = values.get("refresh-interval", 2)
    if type(refresh) is not int or not 1 <= refresh <= 60:
        raise PluginError("refresh-interval must be an integer between 1 and 60")

    warn = values.get("warn-threshold", 75)
    if type(warn) is not int or not 10 <= warn <= 99:
        raise PluginError("warn-threshold must be an integer between 10 and 99")

    crit = values.get("crit-threshold", 90)
    if type(crit) is not int or not 15 <= crit <= 100:
        raise PluginError("crit-threshold must be an integer between 15 and 100")
    if crit < warn:
        crit = warn

    live_duration = values.get("live-duration", 60)
    if type(live_duration) is not int or not 10 <= live_duration <= 110:
        raise PluginError("live-duration must be an integer between 10 and 110")

    raw_paths = values.get("disk-paths", "")
    if not isinstance(raw_paths, str):
        raise PluginError("disk-paths must be a comma-separated string")
    disk_paths = [p.strip() for p in raw_paths.split(",") if p.strip()]

    show_per_core = str(values.get("show-per-core", "yes")).strip().lower()
    if show_per_core not in ("yes", "no"):
        raise PluginError("show-per-core must be 'yes' or 'no'")

    status_format = str(values.get("status-format", "full")).strip().lower()
    if status_format not in ("full", "compact", "cpu-mem"):
        raise PluginError("status-format must be 'full', 'compact', or 'cpu-mem'")

    return {
        "refreshInterval": refresh,
        "diskPaths": disk_paths,
        "showPerCore": show_per_core == "yes",
        "warnThreshold": warn,
        "critThreshold": crit,
        "statusFormat": status_format,
        "liveDuration": live_duration,
    }


def _primary_disk(snapshot):
    for disk in snapshot.get("disks", []):
        if disk.get("percent") is not None:
            return disk
    return None


def _fmt_pct(value, decimals=0):
    if value is None:
        return "N/A"
    return f"{value:.{decimals}f}%"


def _status_level(percent, cfg):
    if percent is None:
        return "N/A"
    if percent >= cfg["critThreshold"]:
        return "HIGH"
    if percent >= cfg["warnThreshold"]:
        return "WARN"
    return "OK"


def _compute_tone(percentages, cfg):
    valid = [p for p in percentages if p is not None]
    if not valid:
        return "muted"
    peak = max(valid)
    if peak >= cfg["critThreshold"]:
        return "danger"
    if peak >= cfg["warnThreshold"]:
        return "warning"
    return "normal"


def _truncate_utf8(text, max_bytes):
    raw = text.encode("utf-8")
    if len(raw) <= max_bytes:
        return text
    suffix = "…"
    limit = max_bytes - len(suffix.encode("utf-8"))
    out = raw[:limit].decode("utf-8", "ignore").rstrip()
    return out + suffix


def build_status_bar(snapshot, cfg):
    cpu = snapshot["cpu"]
    mem = snapshot["memory"]
    disk = _primary_disk(snapshot)

    cpu_pct = cpu.get("percent")
    mem_pct = mem.get("percent")
    disk_pct = disk.get("percent") if disk else None

    c_str = _fmt_pct(cpu_pct, 0)
    m_str = _fmt_pct(mem_pct, 0)
    d_str = _fmt_pct(disk_pct, 0)

    fmt = cfg["statusFormat"]
    if fmt == "compact":
        text = f"C:{c_str} M:{m_str} D:{d_str}"
        short_text = f"C:{c_str} M:{m_str}"
    elif fmt == "cpu-mem":
        text = f"CPU {c_str} · MEM {m_str}"
        short_text = f"C:{c_str} M:{m_str}"
    else:
        text = f"CPU {c_str} · MEM {m_str} · DISK {d_str}"
        short_text = f"C:{c_str} M:{m_str} D:{d_str}"

    relevant = [cpu_pct, mem_pct]
    if fmt != "cpu-mem":
        relevant.append(disk_pct)
    tone = _compute_tone(relevant, cfg)

    tip_parts = []
    if snapshot.get("remote"):
        target = snapshot.get("target") or ""
        tip_parts.append(f"[SSH: {target}]" if target else "[SSH]")
    if snapshot.get("remote") and cpu_pct is None and mem_pct is None and disk_pct is None and cpu.get("note"):
        tip_parts.append(cpu["note"])
    else:
        cpu_tip = f"CPU {_fmt_pct(cpu_pct, 1)}"
        if cpu.get("loadAvg"):
            cpu_tip += f" (load {cpu['loadAvg'][0]:.2f})"
        tip_parts.append(cpu_tip)
        if mem.get("totalBytes"):
            tip_parts.append(f"Mem {format_bytes(mem.get('usedBytes', 0))}/{format_bytes(mem['totalBytes'])} ({_fmt_pct(mem_pct, 1)})")
        else:
            tip_parts.append(f"Mem {_fmt_pct(mem_pct, 1)}")
        if disk:
            tip_parts.append(f"Disk {disk['path']} {format_bytes(disk.get('usedBytes', 0))}/{format_bytes(disk.get('totalBytes', 0))} ({_fmt_pct(disk_pct, 1)})")
    tip_parts.append("Click for dashboard")
    tooltip = _truncate_utf8(" · ".join(tip_parts), 196)

    return {
        "text": text,
        "shortText": short_text,
        "tooltip": tooltip,
        "tone": tone,
        "intervalSeconds": cfg["refreshInterval"],
    }


def _format_host_label(snapshot):
    if not snapshot.get("remote"):
        return snapshot.get("platform", "")
    target = snapshot.get("target") or ""
    label = f"SSH {target}" if target else "SSH"
    hostname = snapshot.get("hostname") or ""
    if hostname and hostname != target:
        label += f" ({hostname})"
    platform = snapshot.get("platform") or ""
    if platform:
        label += f" · {platform}"
    return label


def _format_popover_subtitle(snapshot):
    ts = snapshot.get("timestamp") or ""
    if " " in ts:
        ts = ts.split(" ", 1)[1]
    if snapshot.get("remote"):
        target = snapshot.get("target") or ""
        host = f"SSH {target}" if target else "SSH"
    else:
        host = _format_host_label(snapshot)
    if not host:
        return ts
    if not ts:
        return host
    return _truncate_utf8(f"{host} · {ts}", 120)


def _truncate_process_label(name, max_chars):
    clean = str(name).replace("|", "/").replace("`", "'")
    if len(clean) <= max_chars:
        return clean
    if max_chars <= 1:
        return "…"
    return clean[: max_chars - 1].rstrip() + "…"


def render_popover_overview_markdown(snapshot, cfg, live_note=""):
    cpu = snapshot["cpu"]
    mem = snapshot["memory"]
    disks = snapshot.get("disks", [])
    primary = _primary_disk(snapshot)

    lines = []
    if snapshot.get("remote") and cpu.get("percent") is None and mem.get("percent") is None and cpu.get("note"):
        lines.extend([f"> Remote metrics unavailable: {cpu['note']}", ""])
    if live_note:
        lines.extend([f"> {live_note}", ""])

    lines.extend([
        "| Metric | Usage | Detail |",
        "| --- | ---: | --- |",
    ])
    cpu_detail = f"{cpu.get('logicalCores', '?')}L"
    if cpu.get("physicalCores"):
        cpu_detail = f"{cpu['physicalCores']}P/{cpu['logicalCores']}L"
    if cpu.get("loadAvg"):
        cpu_detail += f" · {cpu['loadAvg'][0]:.2f}"
    lines.append(
        f"| **CPU** | {_fmt_pct(cpu.get('percent'), 1)} | `{render_bar(cpu.get('percent'), 8)}` {_status_level(cpu.get('percent'), cfg)} · {cpu_detail} |"
    )

    if mem.get("totalBytes"):
        mem_detail = f"{format_bytes(mem.get('usedBytes', 0))} / {format_bytes(mem['totalBytes'])}"
    else:
        mem_detail = mem.get("error", "Unavailable")
    lines.append(
        f"| **Memory** | {_fmt_pct(mem.get('percent'), 1)} | `{render_bar(mem.get('percent'), 8)}` {_status_level(mem.get('percent'), cfg)} · {mem_detail} |"
    )

    if primary:
        disk_detail = f"`{primary['path']}` {format_bytes(primary.get('usedBytes', 0))} / {format_bytes(primary.get('totalBytes', 0))}"
        lines.append(
            f"| **Disk** | {_fmt_pct(primary.get('percent'), 1)} | `{render_bar(primary.get('percent'), 8)}` {_status_level(primary.get('percent'), cfg)} · {disk_detail} |"
        )
    else:
        lines.append("| **Disk** | N/A | `░░░░░░░░` N/A · No mount |")

    details = []
    if cpu.get("userPercent") is not None:
        details.append(
            f"- **CPU**: User `{_fmt_pct(cpu.get('userPercent'), 1)}` · Sys `{_fmt_pct(cpu.get('systemPercent'), 1)}` · Idle `{_fmt_pct(cpu.get('idlePercent'), 1)}`"
        )
    if cpu.get("loadAvg"):
        l1, l5, l15 = cpu["loadAvg"]
        details.append(f"- **Load**: `{l1:.2f}` (1m) · `{l5:.2f}` (5m) · `{l15:.2f}` (15m)")
    if cpu.get("note") and not (snapshot.get("remote") and cpu.get("percent") is None and mem.get("percent") is None):
        details.append(f"- **Note**: {cpu['note']}")
    if mem.get("totalBytes"):
        mem_parts = []
        if mem.get("appBytes") and (mem.get("wiredBytes") or mem.get("compressedBytes")):
            mem_parts.extend([
                f"App `{format_bytes(mem.get('appBytes', 0))}`",
                f"Wired `{format_bytes(mem.get('wiredBytes', 0))}`",
                f"Comp `{format_bytes(mem.get('compressedBytes', 0))}`",
            ])
        else:
            mem_parts.append(f"Avail `{format_bytes(mem.get('availableBytes', 0))}`")
        if mem.get("cachedBytes"):
            mem_parts.append(f"Cache `{format_bytes(mem.get('cachedBytes', 0))}`")
        if mem.get("swapTotalBytes"):
            mem_parts.append(f"Swap `{format_bytes(mem.get('swapUsedBytes', 0))}/{format_bytes(mem['swapTotalBytes'])}`")
        if mem_parts:
            details.append("- **Memory**: " + " · ".join(mem_parts))
    for disk in disks:
        if disk.get("error"):
            details.append(f"- **Disk** `{disk['path']}`: {disk['error']}")
        else:
            details.append(
                f"- **Disk** `{disk['path']}`: {_fmt_pct(disk.get('percent'), 1)} "
                f"({format_bytes(disk.get('usedBytes', 0))} / {format_bytes(disk.get('totalBytes', 0))} · free {format_bytes(disk.get('availableBytes', 0))})"
            )
    if details:
        lines.append("")
        lines.extend(details)

    per_core = cpu.get("perCore") or []
    if cfg["showPerCore"] and per_core:
        lines.extend(["", "### Per-Core CPU", "", "| Core | Usage | Breakdown |", "| --- | ---: | --- |"])
        for entry in per_core:
            lines.append(
                f"| CPU {entry['core']} | {entry['percent']:.1f}% | `{render_bar(entry['percent'], 8)}` U {entry['userPercent']:.1f}% · S {entry['systemPercent']:.1f}% |"
            )
    return "\n".join(lines)


def render_popover_top_processes_markdown(snapshot):
    cpu = snapshot["cpu"]
    mem = snapshot["memory"]
    if snapshot.get("remote") and cpu.get("percent") is None and mem.get("percent") is None and cpu.get("note"):
        return f"> Remote metrics unavailable: {cpu['note']}"

    top_cpu = list(snapshot.get("topCpu") or [])[:3]
    top_mem = list(snapshot.get("topMemory") or [])[:3]
    lines = ["### Top 3 CPU", ""]
    if top_cpu:
        lines.extend([
            "| # | Process | PID | CPU | MEM |",
            "| ---: | --- | ---: | ---: | ---: |",
        ])
        for idx, proc in enumerate(top_cpu, start=1):
            lines.append(
                f"| {idx} | `{_truncate_process_label(proc.get('name', ''), 18)}` | {int(proc.get('pid', 0))} | "
                f"**{float(proc.get('cpuPercent', 0.0)):.1f}%** | {format_bytes(int(proc.get('memBytes', 0)))} |"
            )
    else:
        lines.append("_No CPU process data available._")

    lines.extend(["", "### Top 3 Memory", ""])
    if top_mem:
        lines.extend([
            "| # | Process | PID | MEM | Share |",
            "| ---: | --- | ---: | ---: | ---: |",
        ])
        for idx, proc in enumerate(top_mem, start=1):
            lines.append(
                f"| {idx} | `{_truncate_process_label(proc.get('name', ''), 18)}` | {int(proc.get('pid', 0))} | "
                f"**{format_bytes(int(proc.get('memBytes', 0)))}** | {float(proc.get('memPercent', 0.0)):.1f}% |"
            )
    else:
        lines.append("_No memory process data available._")
    return "\n".join(lines)


def build_monitor_popover(snapshot, cfg, title, live_note="", refresh_seconds=0):
    return {
        "anchor": "statusBar",
        "title": title,
        "subtitle": _format_popover_subtitle(snapshot),
        "width": 62,
        "maxHeight": 21,
        "refreshSeconds": refresh_seconds,
        "activeTab": "overview",
        "tabs": [
            {
                "id": "overview",
                "title": "Overview",
                "kind": "markdown",
                "text": render_popover_overview_markdown(snapshot, cfg, live_note=live_note),
            },
            {
                "id": "top",
                "title": "Top 3",
                "kind": "markdown",
                "text": render_popover_top_processes_markdown(snapshot),
            },
        ],
    }


def render_dashboard_markdown(snapshot, cfg, live_note=""):
    cpu = snapshot["cpu"]
    mem = snapshot["memory"]
    disks = snapshot.get("disks", [])
    primary = _primary_disk(snapshot)

    lines = [
        "# System Monitor",
        "",
        f"Updated: `{snapshot['timestamp']}` · Host: `{_format_host_label(snapshot)}`",
    ]
    if snapshot.get("remote") and cpu.get("percent") is None and mem.get("percent") is None and cpu.get("note"):
        lines.extend(["", f"> Remote metrics unavailable: {cpu['note']}"])
    if live_note:
        lines.extend(["", f"> {live_note}"])

    lines.extend([
        "",
        "## Overview",
        "",
        "| Metric | Usage | Detail |",
        "| --- | ---: | --- |",
    ])

    cpu_detail = f"{cpu.get('logicalCores', '?')}L"
    if cpu.get("physicalCores"):
        cpu_detail = f"{cpu['physicalCores']}P/{cpu['logicalCores']}L"
    if cpu.get("loadAvg"):
        cpu_detail += f" · load {cpu['loadAvg'][0]:.2f}"
    lines.append(
        f"| **CPU** | {_fmt_pct(cpu.get('percent'), 1)} | `{render_bar(cpu.get('percent'), 10)}` {_status_level(cpu.get('percent'), cfg)} · {cpu_detail} |"
    )

    if mem.get("totalBytes"):
        mem_detail = f"{format_bytes(mem.get('usedBytes', 0))} / {format_bytes(mem['totalBytes'])}"
    else:
        mem_detail = mem.get("error", "Unavailable")
    lines.append(
        f"| **Memory** | {_fmt_pct(mem.get('percent'), 1)} | `{render_bar(mem.get('percent'), 10)}` {_status_level(mem.get('percent'), cfg)} · {mem_detail} |"
    )

    if primary:
        disk_detail = f"`{primary['path']}` {format_bytes(primary.get('usedBytes', 0))} / {format_bytes(primary.get('totalBytes', 0))}"
        lines.append(
            f"| **Disk** | {_fmt_pct(primary.get('percent'), 1)} | `{render_bar(primary.get('percent'), 10)}` {_status_level(primary.get('percent'), cfg)} · {disk_detail} |"
        )
    else:
        lines.append("| **Disk** | N/A | `░░░░░░░░░░` N/A · No readable mount |")

    # CPU section
    lines.extend(["", "## CPU", ""])
    if cpu.get("note"):
        lines.extend([f"- Note: {cpu['note']}"])
    if cpu.get("model"):
        lines.append(f"- Hardware: `{cpu['model']}`")
    if cpu.get("userPercent") is not None:
        lines.append(
            f"- Breakdown: User **{_fmt_pct(cpu.get('userPercent'), 1)}** · System **{_fmt_pct(cpu.get('systemPercent'), 1)}** · Idle **{_fmt_pct(cpu.get('idlePercent'), 1)}**"
        )
    if cpu.get("loadAvg"):
        l1, l5, l15 = cpu["loadAvg"]
        lines.append(f"- Load Average: `1m {l1:.2f}` · `5m {l5:.2f}` · `15m {l15:.2f}`")

    per_core = cpu.get("perCore") or []
    if cfg["showPerCore"] and per_core:
        lines.extend([
            "",
            "| Core | Usage | Breakdown |",
            "| --- | ---: | --- |",
        ])
        for entry in per_core:
            lines.append(
                f"| CPU {entry['core']} | {entry['percent']:.1f}% | `{render_bar(entry['percent'], 10)}` U {entry['userPercent']:.1f}% · S {entry['systemPercent']:.1f}% |"
            )

    # Memory section
    lines.extend(["", "## Memory", ""])
    if mem.get("totalBytes"):
        tot = mem["totalBytes"]
        used_bytes = mem.get("usedBytes", 0)
        avail_bytes = mem.get("availableBytes", 0)
        lines.extend([
            "| Metric | Size | Share |",
            "| --- | ---: | ---: |",
            f"| Total | {format_bytes(tot)} | 100.0% |",
            f"| Used | {format_bytes(used_bytes)} | {_fmt_pct(mem.get('percent'), 1)} |",
            f"| Available | {format_bytes(avail_bytes)} | {_fmt_pct((avail_bytes / tot) * 100.0, 1)} |",
        ])
        if mem.get("appBytes") and (mem.get("wiredBytes") or mem.get("compressedBytes")):
            app_b = mem.get("appBytes", 0)
            wired_b = mem.get("wiredBytes", 0)
            comp_b = mem.get("compressedBytes", 0)
            lines.append(f"| App Memory | {format_bytes(app_b)} | {_fmt_pct((app_b / tot) * 100.0, 1)} |")
            lines.append(f"| Wired Memory | {format_bytes(wired_b)} | {_fmt_pct((wired_b / tot) * 100.0, 1)} |")
            lines.append(f"| Compressed | {format_bytes(comp_b)} | {_fmt_pct((comp_b / tot) * 100.0, 1)} |")
        if mem.get("cachedBytes"):
            cached_b = mem.get("cachedBytes", 0)
            lines.append(f"| Cached Files | {format_bytes(cached_b)} | {_fmt_pct((cached_b / tot) * 100.0, 1)} |")
        if mem.get("swapTotalBytes"):
            swap_used = mem.get("swapUsedBytes", 0)
            swap_total = mem["swapTotalBytes"]
            swap_pct = (swap_used / swap_total) * 100.0
            lines.append(f"| Swap Used | {format_bytes(swap_used)} / {format_bytes(swap_total)} | {_fmt_pct(swap_pct, 1)} |")
    else:
        lines.append(f"Memory details unavailable: {mem.get('error', 'unknown error')}")

    # Disk section
    lines.extend(["", "## Disks", ""])
    if disks:
        lines.extend([
            "| Mount | Usage | Space |",
            "| --- | ---: | --- |",
        ])
        for disk in disks:
            if disk.get("error"):
                lines.append(f"| `{disk['path']}` | Error | {disk['error']} |")
            else:
                lines.append(
                    f"| `{disk['path']}` | {_fmt_pct(disk.get('percent'), 1)} | `{render_bar(disk.get('percent'), 10)}` {format_bytes(disk.get('usedBytes', 0))} / {format_bytes(disk.get('totalBytes', 0))} (free {format_bytes(disk.get('availableBytes', 0))}) |"
                )
    else:
        lines.append("No readable disk mounts found.")

    if snapshot.get("topCpu") or snapshot.get("topMemory"):
        lines.extend(["", "## Top Processes", "", render_popover_top_processes_markdown(snapshot)])

    lines.extend([
        "",
        "---",
        f"Thresholds: Warning ≥ `{cfg['warnThreshold']}%` · Critical ≥ `{cfg['critThreshold']}%` · Interval `{cfg['refreshInterval']}s` · Press `a` to Refresh, `g` to Configure, `Esc` to Close.",
        "",
    ])
    return "\n".join(lines)


def render_snapshot_body(snapshot, cfg):
    cpu = snapshot["cpu"]
    mem = snapshot["memory"]
    disks = snapshot.get("disks", [])
    lines = [
        f"Updated:  {snapshot['timestamp']}",
        f"Target:   {_format_host_label(snapshot)}" if snapshot.get("remote") else f"Platform: {snapshot['platform']}",
        "",
        f"CPU:      {_fmt_pct(cpu.get('percent'), 1):>6}  [{render_bar(cpu.get('percent'), 20)}]  ({_status_level(cpu.get('percent'), cfg)})",
    ]
    if cpu.get("userPercent") is not None:
        lines.append(
            f"          User {_fmt_pct(cpu.get('userPercent'), 1)} · System {_fmt_pct(cpu.get('systemPercent'), 1)} · Idle {_fmt_pct(cpu.get('idlePercent'), 1)}"
        )
    if cpu.get("loadAvg"):
        l1, l5, l15 = cpu["loadAvg"]
        lines.append(f"          Load average: {l1:.2f}, {l5:.2f}, {l15:.2f} ({cpu.get('logicalCores', '?')} cores)")
    if cpu.get("note"):
        lines.append(f"          Note: {cpu['note']}")

    lines.append("")
    if mem.get("totalBytes"):
        lines.append(
            f"Memory:   {_fmt_pct(mem.get('percent'), 1):>6}  [{render_bar(mem.get('percent'), 20)}]  ({_status_level(mem.get('percent'), cfg)})"
        )
        lines.append(
            f"          Used {format_bytes(mem.get('usedBytes', 0))} / {format_bytes(mem['totalBytes'])} · Available {format_bytes(mem.get('availableBytes', 0))}"
        )
        if mem.get("cachedBytes"):
            lines.append(f"          Cached {format_bytes(mem['cachedBytes'])}")
    else:
        lines.append(f"Memory:   Unavailable ({mem.get('error', 'unknown')})")

    lines.append("")
    lines.append("Disks:")
    for disk in disks:
        if disk.get("error"):
            lines.append(f"  {disk['path']}: error ({disk['error']})")
        else:
            lines.append(
                f"  {disk['path']:<18} {_fmt_pct(disk.get('percent'), 1):>6}  [{render_bar(disk.get('percent'), 16)}]  "
                f"{format_bytes(disk.get('usedBytes', 0))} / {format_bytes(disk.get('totalBytes', 0))} (free {format_bytes(disk.get('availableBytes', 0))})"
            )
    return "\n".join(lines)


class SystemMonitorApp:
    def __init__(self, collector=None, clock=None):
        self.collector = collector or MetricsCollector()
        self.clock = clock or time.monotonic
        self.plugin = None
        self._live_started = None
        self._live_last_sample = 0.0
        self._live_cached = None
        self._live_host_key = ""
        self._live_workspace_gen = 0
        self._live_cached_rpc_unavailable = False

    def _host_key(self):
        if self.plugin is None:
            return "local"
        if self.plugin.host_metrics and self.plugin.host_metrics.get("remote"):
            return "ssh:" + str(self.plugin.host_metrics.get("target") or "")
        if self.plugin.workspace and self.plugin.workspace.get("isRemote"):
            return "ssh:" + str(self.plugin.workspace.get("host") or "")
        return "local"

    def _workspace_generation(self):
        if self.plugin is None or not self.plugin.workspace:
            return 0
        try:
            return int(self.plugin.workspace.get("generation") or 0)
        except (TypeError, ValueError):
            return 0

    def _remote_rpc_unavailable(self):
        if self.plugin is None or self.plugin.host_metrics is not None:
            return False
        ws = self.plugin.workspace
        return bool(ws and ws.get("isRemote")) or (ws is None and bool(self.plugin.host_metrics_error))

    def _collect_snapshot(self, cfg):
        if self.plugin is not None:
            hm = self.plugin.host_metrics
            ws = self.plugin.workspace
            if hm is not None:
                remote = bool(hm.get("remote")) or bool(ws and ws.get("isRemote"))
                target = hm.get("target") or (ws.get("host") if ws else "") or hm.get("hostname") or ""
                snap = {
                    "timestamp": hm.get("timestamp") or time.strftime("%Y-%m-%d %H:%M:%S"),
                    "platform": hm.get("platform") or "remote",
                    "hostname": hm.get("hostname") or "",
                    "target": target,
                    "remote": remote,
                    "cpu": dict(hm.get("cpu") or {}),
                    "memory": dict(hm.get("memory") or {}),
                    "disks": list(hm.get("disks") or []),
                    "topCpu": list(hm.get("topCpu") or []),
                    "topMemory": list(hm.get("topMemory") or []),
                }
                if not remote and snap["cpu"].get("estimated"):
                    local = self.collector.collect(cfg["diskPaths"])
                    if not local["cpu"].get("estimated") and local["cpu"].get("percent") is not None:
                        local["topCpu"] = snap["topCpu"]
                        local["topMemory"] = snap["topMemory"]
                        return local
                return snap
            if (ws and ws.get("isRemote")) or (ws is None and self.plugin.host_metrics_error):
                err_msg = (self.plugin.host_metrics_error or "").strip()
                if not err_msg:
                    err_msg = "Remote host metrics unavailable; update or reconnect the Remote-SSH server."
                platform = "remote"
                target = ""
                if ws:
                    target = ws.get("host") or ""
                    os_name = ws.get("os") or ""
                    arch = ws.get("arch") or ""
                    if os_name or arch:
                        platform = f"{os_name}/{arch}".strip("/")
                return {
                    "timestamp": time.strftime("%Y-%m-%d %H:%M:%S"),
                    "platform": platform,
                    "hostname": "",
                    "target": target,
                    "remote": True,
                    "cpu": {"note": err_msg},
                    "memory": {"error": err_msg},
                    "disks": [],
                }
        return self.collector.collect(cfg["diskPaths"])

    def _with_status_bar(self, result, snapshot, cfg):
        if self.plugin is not None and "statusbar.v1" in self.plugin.capabilities:
            result["statusBar"] = build_status_bar(snapshot, cfg)
        return result

    def status_bar(self, _document):
        cfg = parse_settings(self.plugin.settings if self.plugin else {})
        snapshot = self._collect_snapshot(cfg)
        sb = build_status_bar(snapshot, cfg)
        result = {"message": sb["text"]}
        if self.plugin is None or "statusbar.v1" in self.plugin.capabilities:
            result["statusBar"] = sb
        return result

    def snapshot(self, _document):
        cfg = parse_settings(self.plugin.settings if self.plugin else {})
        snapshot = self._collect_snapshot(cfg)
        result = {
            "title": "System Usage Snapshot",
            "body": render_snapshot_body(snapshot, cfg),
        }
        return self._with_status_bar(result, snapshot, cfg)

    def dashboard(self, _document):
        cfg = parse_settings(self.plugin.settings if self.plugin else {})
        self._live_started = None
        self._live_last_sample = 0.0
        self._live_cached = None
        self._live_host_key = ""
        self._live_workspace_gen = 0
        self._live_cached_rpc_unavailable = False
        snapshot = self._collect_snapshot(cfg)
        sb = build_status_bar(snapshot, cfg)
        if self.plugin is not None and "popover.v1" in self.plugin.capabilities:
            result = {
                "title": "System Monitor",
                "message": sb["text"],
                "popover": build_monitor_popover(snapshot, cfg, "System Monitor", refresh_seconds=cfg["refreshInterval"]),
            }
            return self._with_status_bar(result, snapshot, cfg)
        if self.plugin is not None and "preview.markdown.static" not in self.plugin.capabilities:
            result = {
                "title": "System Monitor",
                "body": render_snapshot_body(snapshot, cfg),
            }
            return self._with_status_bar(result, snapshot, cfg)
        result = {
            "title": "System Monitor",
            "message": sb["text"],
            "preview": {
                "kind": "markdown",
                "mode": "static",
                "text": render_dashboard_markdown(snapshot, cfg),
            },
        }
        return self._with_status_bar(result, snapshot, cfg)

    def live_dashboard(self, _document):
        cfg = parse_settings(self.plugin.settings if self.plugin else {})
        use_popover = self.plugin is not None and "popover.v1" in self.plugin.capabilities
        if not use_popover and self.plugin is not None and "preview.markdown.static" not in self.plugin.capabilities:
            return self.snapshot(_document)

        now = self.clock()
        host_key = self._host_key()
        ws_gen = self._workspace_generation()
        if self._live_started is None or self._live_host_key != host_key:
            self._live_started = now
            self._live_last_sample = 0.0
            self._live_cached = None
            self._live_host_key = host_key
            self._live_workspace_gen = ws_gen
            self._live_cached_rpc_unavailable = False
        elif self._live_workspace_gen != ws_gen:
            self._live_last_sample = 0.0
            self._live_cached = None
            self._live_workspace_gen = ws_gen
            self._live_cached_rpc_unavailable = False

        elapsed = now - self._live_started
        duration = cfg["liveDuration"]
        should_stop = elapsed >= duration
        can_poll = use_popover or self.plugin is None or "preview.markdown.poll" in self.plugin.capabilities

        rpc_unavailable = self._remote_rpc_unavailable()
        rpc_state_changed = self._live_cached is not None and self._live_cached_rpc_unavailable != rpc_unavailable
        force_sample = bool(self.plugin and self.plugin.manual_refresh)
        if (
            self._live_cached is None
            or force_sample
            or rpc_state_changed
            or (now - self._live_last_sample) >= cfg["refreshInterval"]
            or should_stop
        ):
            self._live_cached = self._collect_snapshot(cfg)
            self._live_last_sample = now
            self._live_cached_rpc_unavailable = rpc_unavailable

        snapshot = self._live_cached
        if not can_poll:
            note = "Live polling requires a newer SunBook host · press `a` to Refresh manually."
            pending = False
            self._live_started = None
            self._live_cached = None
            self._live_last_sample = 0.0
            self._live_cached_rpc_unavailable = False
        elif should_stop:
            note = f"Live watch paused after {duration}s · click **Refresh** (`a`) to start another live window."
            pending = False
            self._live_started = None
            self._live_cached = None
            self._live_last_sample = 0.0
            self._live_cached_rpc_unavailable = False
        else:
            remaining = max(1, int(round(duration - elapsed)))
            note = f"Live watch active (every `{cfg['refreshInterval']}s`, `{remaining}s` remaining) · press `Esc` to close."
            pending = True

        if use_popover:
            result = {
                "title": "System Monitor (Live)",
                "pending": pending,
                "popover": build_monitor_popover(snapshot, cfg, "System Monitor (Live)", live_note=note, refresh_seconds=0),
            }
            return self._with_status_bar(result, snapshot, cfg)

        result = {
            "title": "System Monitor (Live)",
            "pending": pending,
            "preview": {
                "kind": "markdown",
                "mode": "static",
                "text": render_dashboard_markdown(snapshot, cfg, live_note=note),
            },
        }
        return self._with_status_bar(result, snapshot, cfg)


def create_plugin(collector=None, clock=None):
    app = SystemMonitorApp(collector=collector, clock=clock)
    plugin = Plugin({
        "dashboard": app.dashboard,
        "live-dashboard": app.live_dashboard,
        "snapshot": app.snapshot,
        "status-bar": app.status_bar,
    })
    app.plugin = plugin
    return plugin, app


if __name__ == "__main__":
    plugin, _ = create_plugin()
    plugin.run()
