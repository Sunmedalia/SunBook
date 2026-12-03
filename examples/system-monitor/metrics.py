"""Cross-platform, stdlib-only CPU, memory, and disk usage collector for SunBook.

Works inside SunBook's default macOS Seatbelt and Linux Landlock sandboxes
without requiring any plugin permissions or external Python packages.
"""

import ctypes
import os
import platform
import re
import shutil
import subprocess
import sys
import time

PROCESSOR_CPU_LOAD_INFO = 2
HOST_VM_INFO64 = 4
CPU_STATE_MAX = 4

LINUX_IGNORED_FS_TYPES = frozenset({
    "autofs", "binfmt_misc", "bpf", "cgroup", "cgroup2", "configfs",
    "debugfs", "devpts", "devtmpfs", "efivarfs", "fusectl", "hugetlbfs",
    "mqueue", "nsfs", "overlay", "proc", "pstore", "ramfs", "rpc_pipefs",
    "securityfs", "selinuxfs", "squashfs", "sysfs", "tmpfs", "tracefs",
})

DARWIN_IGNORED_PREFIXES = (
    "/dev",
    "/System/Volumes/",
    "/private/var/vm",
)


class _DarwinVMStatistics64(ctypes.Structure):
    _fields_ = [
        ("free_count", ctypes.c_uint32),
        ("active_count", ctypes.c_uint32),
        ("inactive_count", ctypes.c_uint32),
        ("wire_count", ctypes.c_uint32),
        ("zero_fill_count", ctypes.c_uint64),
        ("reactivations", ctypes.c_uint64),
        ("pageins", ctypes.c_uint64),
        ("pageouts", ctypes.c_uint64),
        ("faults", ctypes.c_uint64),
        ("cow_faults", ctypes.c_uint64),
        ("lookups", ctypes.c_uint64),
        ("hits", ctypes.c_uint64),
        ("purges", ctypes.c_uint64),
        ("purgeable_count", ctypes.c_uint32),
        ("speculative_count", ctypes.c_uint32),
        ("decompressions", ctypes.c_uint64),
        ("compressions", ctypes.c_uint64),
        ("swapins", ctypes.c_uint64),
        ("swapouts", ctypes.c_uint64),
        ("compressor_page_count", ctypes.c_uint32),
        ("throttled_count", ctypes.c_uint32),
        ("external_page_count", ctypes.c_uint32),
        ("internal_page_count", ctypes.c_uint32),
        ("total_uncompressed_pages_in_compressor", ctypes.c_uint64),
    ]


class _LinuxSysinfo(ctypes.Structure):
    _fields_ = [
        ("uptime", ctypes.c_long),
        ("loads", ctypes.c_ulong * 3),
        ("totalram", ctypes.c_ulong),
        ("freeram", ctypes.c_ulong),
        ("sharedram", ctypes.c_ulong),
        ("bufferram", ctypes.c_ulong),
        ("totalswap", ctypes.c_ulong),
        ("freeswap", ctypes.c_ulong),
        ("procs", ctypes.c_ushort),
        ("pad", ctypes.c_ushort),
        ("totalhigh", ctypes.c_ulong),
        ("freehigh", ctypes.c_ulong),
        ("mem_unit", ctypes.c_uint),
        ("_f", ctypes.c_char * 20),
    ]


_DARWIN_LIB = None


def _darwin_lib():
    global _DARWIN_LIB
    if _DARWIN_LIB is not None:
        return _DARWIN_LIB
    lib = ctypes.CDLL("/usr/lib/libSystem.B.dylib")
    lib.mach_host_self.restype = ctypes.c_uint32
    lib.host_processor_info.argtypes = [
        ctypes.c_uint32,
        ctypes.c_int,
        ctypes.POINTER(ctypes.c_uint32),
        ctypes.POINTER(ctypes.POINTER(ctypes.c_int32)),
        ctypes.POINTER(ctypes.c_uint32),
    ]
    lib.host_processor_info.restype = ctypes.c_int
    lib.vm_deallocate.argtypes = [ctypes.c_uint32, ctypes.c_void_p, ctypes.c_size_t]
    lib.vm_deallocate.restype = ctypes.c_int
    lib.host_statistics64.argtypes = [
        ctypes.c_uint32,
        ctypes.c_int,
        ctypes.c_void_p,
        ctypes.POINTER(ctypes.c_uint32),
    ]
    lib.host_statistics64.restype = ctypes.c_int
    lib.sysctlbyname.argtypes = [
        ctypes.c_char_p,
        ctypes.c_void_p,
        ctypes.POINTER(ctypes.c_size_t),
        ctypes.c_void_p,
        ctypes.c_size_t,
    ]
    lib.sysctlbyname.restype = ctypes.c_int
    _DARWIN_LIB = lib
    return lib


def _darwin_sysctl_u64(name):
    lib = _darwin_lib()
    val = ctypes.c_uint64(0)
    size = ctypes.c_size_t(ctypes.sizeof(val))
    if lib.sysctlbyname(name.encode("ascii"), ctypes.byref(val), ctypes.byref(size), None, 0) == 0:
        return int(val.value)
    return None


def _darwin_sysctl_u32(name):
    lib = _darwin_lib()
    val = ctypes.c_uint32(0)
    size = ctypes.c_size_t(ctypes.sizeof(val))
    if lib.sysctlbyname(name.encode("ascii"), ctypes.byref(val), ctypes.byref(size), None, 0) == 0:
        return int(val.value)
    return None


def _darwin_sysctl_str(name):
    lib = _darwin_lib()
    buf = ctypes.create_string_buffer(256)
    size = ctypes.c_size_t(len(buf))
    if lib.sysctlbyname(name.encode("ascii"), buf, ctypes.byref(size), None, 0) == 0:
        return buf.value.decode("utf-8", "replace").strip()
    return ""


def _read_darwin_cpu_ticks():
    lib = _darwin_lib()
    host = lib.mach_host_self()
    num_cpu = ctypes.c_uint32(0)
    cpu_info = ctypes.POINTER(ctypes.c_int32)()
    info_cnt = ctypes.c_uint32(0)
    kr = lib.host_processor_info(
        host,
        PROCESSOR_CPU_LOAD_INFO,
        ctypes.byref(num_cpu),
        ctypes.byref(cpu_info),
        ctypes.byref(info_cnt),
    )
    if kr != 0 or num_cpu.value == 0:
        raise OSError(f"host_processor_info failed (kr={kr})")
    try:
        cores = []
        for idx in range(num_cpu.value):
            base = idx * CPU_STATE_MAX
            user = int(cpu_info[base]) & 0xFFFFFFFF
            system = int(cpu_info[base + 1]) & 0xFFFFFFFF
            idle = int(cpu_info[base + 2]) & 0xFFFFFFFF
            nice = int(cpu_info[base + 3]) & 0xFFFFFFFF
            cores.append((user, system, idle, nice))
        return cores
    finally:
        task_self = ctypes.c_uint32.in_dll(lib, "mach_task_self_").value
        lib.vm_deallocate(
            task_self,
            ctypes.cast(cpu_info, ctypes.c_void_p),
            info_cnt.value * ctypes.sizeof(ctypes.c_int32),
        )


def compute_darwin_cpu_delta(prev_cores, cur_cores):
    """Compute aggregate and per-core CPU percentages from Mach tick tuples."""
    count = min(len(prev_cores), len(cur_cores))
    if count == 0:
        return None
    total_user = total_sys = total_idle = total_nice = 0
    per_core = []
    for idx in range(count):
        pu, ps, pi, pn = prev_cores[idx]
        cu, cs, ci, cn = cur_cores[idx]
        du = (cu - pu) & 0xFFFFFFFF
        ds = (cs - ps) & 0xFFFFFFFF
        di = (ci - pi) & 0xFFFFFFFF
        dn = (cn - pn) & 0xFFFFFFFF
        total = du + ds + di + dn
        if total > 0:
            busy = ((du + ds + dn) / total) * 100.0
            user_pct = ((du + dn) / total) * 100.0
            sys_pct = (ds / total) * 100.0
            idle_pct = (di / total) * 100.0
        else:
            busy = user_pct = sys_pct = 0.0
            idle_pct = 100.0
        per_core.append({
            "core": idx,
            "percent": round(busy, 1),
            "userPercent": round(user_pct, 1),
            "systemPercent": round(sys_pct, 1),
            "idlePercent": round(idle_pct, 1),
        })
        total_user += du
        total_sys += ds
        total_idle += di
        total_nice += dn
    grand = total_user + total_sys + total_idle + total_nice
    if grand <= 0:
        return None
    return {
        "percent": round(((total_user + total_sys + total_nice) / grand) * 100.0, 1),
        "userPercent": round(((total_user + total_nice) / grand) * 100.0, 1),
        "systemPercent": round((total_sys / grand) * 100.0, 1),
        "idlePercent": round((total_idle / grand) * 100.0, 1),
        "perCore": per_core,
        "estimated": False,
    }


def parse_proc_stat(text):
    """Parse Linux /proc/stat aggregate and per-core CPU counters."""
    aggregate = None
    cores = []
    for line in text.splitlines():
        if not line.startswith("cpu"):
            continue
        parts = line.split()
        if len(parts) < 5:
            continue
        name = parts[0]
        try:
            vals = [int(x) for x in parts[1:9]]
        except ValueError:
            continue
        while len(vals) < 8:
            vals.append(0)
        # user, nice, system, idle, iowait, irq, softirq, steal
        entry = tuple(vals[:8])
        if name == "cpu":
            aggregate = entry
        elif name[3:].isdigit():
            cores.append((int(name[3:]), entry))
    cores.sort(key=lambda item: item[0])
    return aggregate, [entry for _, entry in cores]


def _linux_tick_pct(prev, cur):
    deltas = [max(0, c - p) for p, c in zip(prev, cur)]
    total = sum(deltas)
    if total <= 0:
        return None
    user = deltas[0] + deltas[1]
    system = deltas[2] + deltas[5] + deltas[6] + deltas[7]
    idle = deltas[3] + deltas[4]
    busy = user + system
    return {
        "percent": round((busy / total) * 100.0, 1),
        "userPercent": round((user / total) * 100.0, 1),
        "systemPercent": round((system / total) * 100.0, 1),
        "idlePercent": round((idle / total) * 100.0, 1),
    }


def compute_linux_cpu_delta(prev_snap, cur_snap):
    prev_agg, prev_cores = prev_snap
    cur_agg, cur_cores = cur_snap
    if prev_agg is None or cur_agg is None:
        return None
    agg = _linux_tick_pct(prev_agg, cur_agg)
    if agg is None:
        return None
    per_core = []
    for idx in range(min(len(prev_cores), len(cur_cores))):
        stats = _linux_tick_pct(prev_cores[idx], cur_cores[idx])
        if stats is None:
            stats = {"percent": 0.0, "userPercent": 0.0, "systemPercent": 0.0, "idlePercent": 100.0}
        per_core.append({"core": idx, **stats})
    agg["perCore"] = per_core
    agg["estimated"] = False
    return agg


def parse_vm_stat(text, total_bytes):
    """Fallback parser for macOS /usr/bin/vm_stat output."""
    page_match = re.search(r"page size of (\d+) bytes", text)
    page_size = int(page_match.group(1)) if page_match else os.sysconf("SC_PAGE_SIZE")
    pages = {}
    for line in text.splitlines():
        if ":" not in line:
            continue
        key, raw_val = line.split(":", 1)
        digits = raw_val.strip().rstrip(".")
        if digits.isdigit():
            pages[key.strip().lower()] = int(digits)
    internal = pages.get("anonymous pages", 0)
    purgeable = pages.get("pages purgeable", 0)
    wired = pages.get("pages wired down", 0)
    compressed = pages.get("pages occupied by compressor", 0)
    external = pages.get("file-backed pages", 0)
    app_bytes = max(0, internal - purgeable) * page_size
    wired_bytes = wired * page_size
    compressed_bytes = compressed * page_size
    cached_bytes = (external + purgeable) * page_size
    used_bytes = min(total_bytes, app_bytes + wired_bytes + compressed_bytes) if total_bytes > 0 else (app_bytes + wired_bytes + compressed_bytes)
    available_bytes = max(0, total_bytes - used_bytes) if total_bytes > 0 else 0
    percent = round((used_bytes / total_bytes) * 100.0, 1) if total_bytes > 0 else None
    return {
        "totalBytes": total_bytes,
        "usedBytes": used_bytes,
        "availableBytes": available_bytes,
        "percent": percent,
        "appBytes": app_bytes,
        "wiredBytes": wired_bytes,
        "compressedBytes": compressed_bytes,
        "cachedBytes": cached_bytes,
        "swapTotalBytes": 0,
        "swapUsedBytes": 0,
        "source": "vm_stat",
    }


def compute_darwin_memory(total_bytes, page_size, vmstat):
    """Compute Activity-Monitor-aligned memory usage from vm_statistics64."""
    app_bytes = max(0, int(vmstat.internal_page_count) - int(vmstat.purgeable_count)) * page_size
    wired_bytes = int(vmstat.wire_count) * page_size
    compressed_bytes = int(vmstat.compressor_page_count) * page_size
    cached_bytes = (int(vmstat.external_page_count) + int(vmstat.purgeable_count)) * page_size
    used_bytes = min(total_bytes, app_bytes + wired_bytes + compressed_bytes)
    available_bytes = max(0, total_bytes - used_bytes)
    percent = round((used_bytes / total_bytes) * 100.0, 1) if total_bytes > 0 else None
    return {
        "totalBytes": total_bytes,
        "usedBytes": used_bytes,
        "availableBytes": available_bytes,
        "percent": percent,
        "appBytes": app_bytes,
        "wiredBytes": wired_bytes,
        "compressedBytes": compressed_bytes,
        "cachedBytes": cached_bytes,
        "swapTotalBytes": 0,
        "swapUsedBytes": 0,
        "source": "mach",
    }


def _read_darwin_memory():
    total_bytes = _darwin_sysctl_u64("hw.memsize")
    page_size = os.sysconf("SC_PAGE_SIZE")
    if not total_bytes:
        raise OSError("unable to read hw.memsize")
    try:
        lib = _darwin_lib()
        st = _DarwinVMStatistics64()
        count = ctypes.c_uint32(ctypes.sizeof(st) // ctypes.sizeof(ctypes.c_uint32))
        kr = lib.host_statistics64(lib.mach_host_self(), HOST_VM_INFO64, ctypes.byref(st), ctypes.byref(count))
        if kr == 0:
            return compute_darwin_memory(total_bytes, page_size, st)
    except OSError:
        pass
    out = subprocess.check_output(["/usr/bin/vm_stat"], text=True, timeout=1.5)
    return parse_vm_stat(out, total_bytes)


def parse_proc_meminfo(text):
    """Parse Linux /proc/meminfo into normalized memory metrics."""
    info = {}
    for line in text.splitlines():
        if ":" not in line:
            continue
        key, rest = line.split(":", 1)
        fields = rest.strip().split()
        if not fields or not fields[0].isdigit():
            continue
        val = int(fields[0])
        if len(fields) >= 2 and fields[1].lower() == "kb":
            val *= 1024
        info[key.strip()] = val
    total = info.get("MemTotal", 0)
    if total <= 0:
        raise ValueError("MemTotal missing from /proc/meminfo")
    available = info.get("MemAvailable")
    if available is None:
        available = info.get("MemFree", 0) + info.get("Buffers", 0) + info.get("Cached", 0) + info.get("SReclaimable", 0)
    available = min(total, max(0, available))
    used = max(0, total - available)
    cached = info.get("Buffers", 0) + info.get("Cached", 0) + info.get("SReclaimable", 0)
    swap_total = info.get("SwapTotal", 0)
    swap_free = info.get("SwapFree", 0)
    swap_used = max(0, swap_total - swap_free)
    return {
        "totalBytes": total,
        "usedBytes": used,
        "availableBytes": available,
        "percent": round((used / total) * 100.0, 1),
        "appBytes": used,
        "wiredBytes": 0,
        "compressedBytes": 0,
        "cachedBytes": cached,
        "swapTotalBytes": swap_total,
        "swapUsedBytes": swap_used,
        "source": "/proc/meminfo",
    }


def _read_linux_memory_sysinfo():
    libc = ctypes.CDLL(None)
    info = _LinuxSysinfo()
    if libc.sysinfo(ctypes.byref(info)) != 0:
        raise OSError("sysinfo(2) failed")
    unit = info.mem_unit or 1
    total = int(info.totalram) * unit
    free = int(info.freeram) * unit
    buffers = int(info.bufferram) * unit
    available = min(total, free + buffers)
    used = max(0, total - available)
    swap_total = int(info.totalswap) * unit
    swap_used = max(0, swap_total - int(info.freeswap) * unit)
    return {
        "totalBytes": total,
        "usedBytes": used,
        "availableBytes": available,
        "percent": round((used / total) * 100.0, 1) if total > 0 else None,
        "appBytes": used,
        "wiredBytes": 0,
        "compressedBytes": 0,
        "cachedBytes": buffers,
        "swapTotalBytes": swap_total,
        "swapUsedBytes": swap_used,
        "source": "sysinfo(2)",
    }


def _read_linux_memory():
    try:
        with open("/proc/meminfo", "r", encoding="utf-8") as fh:
            return parse_proc_meminfo(fh.read())
    except OSError:
        return _read_linux_memory_sysinfo()


def parse_df_mounts_darwin(df_output):
    """Extract user-visible mount paths from macOS /bin/df -kP output."""
    mounts = []
    lines = df_output.splitlines()
    for line in lines[1:]:
        parts = line.split(None, 5)
        if len(parts) < 6:
            continue
        fs, mount = parts[0], parts[5].strip()
        if fs.startswith("map ") or fs == "devfs":
            continue
        if mount == "/":
            mounts.append(mount)
            continue
        if any(mount == p.rstrip("/") or mount.startswith(p) for p in DARWIN_IGNORED_PREFIXES):
            continue
        if mount.startswith("/Volumes/"):
            mounts.append(mount)
    return mounts


def parse_linux_mounts(text):
    """Extract real mounted filesystems from /proc/self/mounts."""
    mounts = []
    for line in text.splitlines():
        parts = line.split()
        if len(parts) < 3:
            continue
        device, raw_mount, fstype = parts[0], parts[1], parts[2]
        if fstype in LINUX_IGNORED_FS_TYPES:
            continue
        if not device.startswith("/") and fstype not in ("zfs", "btrfs", "nfs", "nfs4", "cifs", "smb3"):
            continue
        # Decode octal escapes like \040 for spaces.
        mount = re.sub(r"\\([0-7]{3})", lambda m: chr(int(m.group(1), 8)), raw_mount)
        if mount.startswith(("/proc", "/sys", "/dev", "/run/user/", "/snap/")):
            continue
        mounts.append(mount)
    return mounts


def stat_disk_path(path):
    """Collect capacity and user-visible occupancy for a single mount path."""
    st = os.statvfs(path)
    frsize = st.f_frsize or st.f_bsize
    total = int(st.f_blocks) * frsize
    avail = int(st.f_bavail) * frsize
    free = int(st.f_bfree) * frsize
    if total <= 0:
        return None
    used = max(0, total - avail)
    percent = round((used / total) * 100.0, 1)
    try:
        dev = os.stat(path).st_dev
    except OSError:
        dev = None
    return {
        "path": path,
        "totalBytes": total,
        "usedBytes": used,
        "availableBytes": avail,
        "freeBytes": free,
        "percent": percent,
        "deviceId": dev,
    }


def read_disks(custom_paths=None, plat=None):
    """Collect disk usage for configured paths or auto-detected real mounts."""
    plat = plat or sys.platform
    explicit = [p.strip() for p in (custom_paths or []) if p.strip()]
    if explicit:
        disks = []
        seen = set()
        for path in explicit:
            if path in seen:
                continue
            seen.add(path)
            try:
                info = stat_disk_path(path)
                if info is not None:
                    disks.append(info)
            except OSError as exc:
                disks.append({
                    "path": path,
                    "error": str(exc.strerror or exc),
                    "totalBytes": 0,
                    "usedBytes": 0,
                    "availableBytes": 0,
                    "percent": None,
                })
        return disks

    candidates = ["/"]
    if plat == "darwin":
        try:
            out = subprocess.check_output(["/bin/df", "-kP"], text=True, timeout=1.5)
            candidates.extend(parse_df_mounts_darwin(out))
        except (OSError, subprocess.SubprocessError):
            pass
    elif plat.startswith("linux"):
        try:
            with open("/proc/self/mounts", "r", encoding="utf-8") as fh:
                candidates.extend(parse_linux_mounts(fh.read()))
        except OSError:
            pass

    disks = []
    seen_paths = set()
    seen_devs = set()
    for path in candidates:
        if path in seen_paths:
            continue
        seen_paths.add(path)
        try:
            info = stat_disk_path(path)
        except OSError:
            continue
        if info is None:
            continue
        dev = info.get("deviceId")
        if dev is not None and dev in seen_devs:
            continue
        if dev is not None:
            seen_devs.add(dev)
        disks.append(info)
    if not disks:
        try:
            u = shutil.disk_usage("/")
            pct = round((u.used / u.total) * 100.0, 1) if u.total > 0 else None
            disks.append({
                "path": "/",
                "totalBytes": u.total,
                "usedBytes": u.used,
                "availableBytes": u.free,
                "percent": pct,
            })
        except OSError:
            pass
    return disks


def format_bytes(num_bytes):
    if num_bytes is None or num_bytes < 0:
        return "N/A"
    units = ("B", "KiB", "MiB", "GiB", "TiB", "PiB")
    value = float(num_bytes)
    for unit in units:
        if value < 1024.0 or unit == units[-1]:
            if unit in ("B", "KiB"):
                return f"{int(round(value))} {unit}"
            return f"{value:.1f} {unit}"
        value /= 1024.0
    return f"{value:.1f} PiB"


def render_bar(percent, width=16):
    if percent is None:
        return "░" * width
    clamped = max(0.0, min(100.0, float(percent)))
    filled = int(round((clamped / 100.0) * width))
    return "█" * filled + "░" * (width - filled)


class MetricsCollector:
    """Stateful collector that computes smooth CPU deltas across invocations."""

    def __init__(self, initial_sample_delay=0.15):
        self.initial_sample_delay = initial_sample_delay
        self._prev_ticks = None
        self._prev_time = 0.0
        self._last_cpu = None

    def _read_loadavg(self):
        try:
            return tuple(round(v, 2) for v in os.getloadavg())
        except (OSError, AttributeError):
            return None

    def _collect_cpu(self):
        logical = os.cpu_count() or 1
        physical = None
        model = ""
        loadavg = self._read_loadavg()
        note = ""

        if sys.platform == "darwin":
            physical = _darwin_sysctl_u32("hw.physicalcpu")
            model = _darwin_sysctl_str("hw.model")
            now = time.monotonic()
            if self._prev_ticks is None:
                first = _read_darwin_cpu_ticks()
                if self.initial_sample_delay > 0:
                    time.sleep(self.initial_sample_delay)
                second = _read_darwin_cpu_ticks()
                self._prev_ticks = second
                self._prev_time = time.monotonic()
                delta = compute_darwin_cpu_delta(first, second)
                if delta is not None:
                    self._last_cpu = delta
            elif now - self._prev_time >= 0.1 or self._last_cpu is None:
                cur = _read_darwin_cpu_ticks()
                delta = compute_darwin_cpu_delta(self._prev_ticks, cur)
                self._prev_ticks = cur
                self._prev_time = now
                if delta is not None:
                    self._last_cpu = delta
            cpu = dict(self._last_cpu) if self._last_cpu else {
                "percent": None, "userPercent": None, "systemPercent": None,
                "idlePercent": None, "perCore": [], "estimated": False,
            }
        elif sys.platform.startswith("linux"):
            try:
                now = time.monotonic()
                if self._prev_ticks is None:
                    with open("/proc/stat", "r", encoding="utf-8") as fh:
                        first = parse_proc_stat(fh.read())
                    if self.initial_sample_delay > 0:
                        time.sleep(self.initial_sample_delay)
                    with open("/proc/stat", "r", encoding="utf-8") as fh:
                        second = parse_proc_stat(fh.read())
                    self._prev_ticks = second
                    self._prev_time = time.monotonic()
                    delta = compute_linux_cpu_delta(first, second)
                    if delta is not None:
                        self._last_cpu = delta
                elif now - self._prev_time >= 0.1 or self._last_cpu is None:
                    with open("/proc/stat", "r", encoding="utf-8") as fh:
                        cur = parse_proc_stat(fh.read())
                    delta = compute_linux_cpu_delta(self._prev_ticks, cur)
                    self._prev_ticks = cur
                    self._prev_time = now
                    if delta is not None:
                        self._last_cpu = delta
                cpu = dict(self._last_cpu) if self._last_cpu else {
                    "percent": None, "userPercent": None, "systemPercent": None,
                    "idlePercent": None, "perCore": [], "estimated": False,
                }
            except OSError:
                est = None
                if loadavg is not None and logical > 0:
                    est = round(min(100.0, (loadavg[0] / logical) * 100.0), 1)
                note = "Estimated from 1m load average (/proc/stat restricted by sandbox)"
                cpu = {
                    "percent": est, "userPercent": None, "systemPercent": None,
                    "idlePercent": None, "perCore": [], "estimated": True,
                }
        else:
            est = None
            if loadavg is not None and logical > 0:
                est = round(min(100.0, (loadavg[0] / logical) * 100.0), 1)
            note = f"Estimated from load average on {sys.platform}"
            cpu = {
                "percent": est, "userPercent": None, "systemPercent": None,
                "idlePercent": None, "perCore": [], "estimated": True,
            }

        cpu["logicalCores"] = logical
        cpu["physicalCores"] = physical
        cpu["model"] = model
        cpu["loadAvg"] = loadavg
        if note:
            cpu["note"] = note
        return cpu

    def _collect_memory(self):
        try:
            if sys.platform == "darwin":
                return _read_darwin_memory()
            if sys.platform.startswith("linux"):
                return _read_linux_memory()
        except (OSError, ValueError, subprocess.SubprocessError) as exc:
            return {"percent": None, "totalBytes": 0, "usedBytes": 0, "availableBytes": 0, "error": str(exc)}
        return {"percent": None, "totalBytes": 0, "usedBytes": 0, "availableBytes": 0, "error": f"Unsupported OS: {sys.platform}"}

    def collect(self, disk_paths=None):
        return {
            "timestamp": time.strftime("%Y-%m-%d %H:%M:%S"),
            "platform": f"{platform.system()} {platform.release()} ({platform.machine()})",
            "cpu": self._collect_cpu(),
            "memory": self._collect_memory(),
            "disks": read_disks(disk_paths),
        }
