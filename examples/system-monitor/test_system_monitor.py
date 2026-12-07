"""Unit tests for System Monitor metrics collection, formatting, and plugin RPC."""

from pathlib import Path
import sys
import unittest
from unittest.mock import patch

PLUGIN_DIR = Path(__file__).resolve().parent
if str(PLUGIN_DIR) not in sys.path:
    sys.path.insert(0, str(PLUGIN_DIR))

import main
import metrics
from sunbook_plugin import PluginError


SAMPLE_SNAPSHOT = {
    "timestamp": "2026-12-03 10:30:00",
    "platform": "Darwin 25.0.0 (arm64)",
    "cpu": {
        "percent": 24.6,
        "userPercent": 17.2,
        "systemPercent": 7.4,
        "idlePercent": 75.4,
        "logicalCores": 10,
        "physicalCores": 10,
        "model": "Mac16,10",
        "loadAvg": (2.15, 1.98, 1.75),
        "estimated": False,
        "perCore": [
            {"core": 0, "percent": 35.0, "userPercent": 25.0, "systemPercent": 10.0, "idlePercent": 65.0},
            {"core": 1, "percent": 14.2, "userPercent": 9.4, "systemPercent": 4.8, "idlePercent": 85.8},
        ],
    },
    "memory": {
        "totalBytes": 16 * 1024**3,
        "usedBytes": int(10.4 * 1024**3),
        "availableBytes": int(5.6 * 1024**3),
        "percent": 65.0,
        "appBytes": int(5.2 * 1024**3),
        "wiredBytes": int(2.4 * 1024**3),
        "compressedBytes": int(2.8 * 1024**3),
        "cachedBytes": int(3.1 * 1024**3),
        "swapTotalBytes": 0,
        "swapUsedBytes": 0,
        "source": "mach",
    },
    "disks": [
        {
            "path": "/",
            "totalBytes": 250 * 1024**3,
            "usedBytes": 180 * 1024**3,
            "availableBytes": 70 * 1024**3,
            "percent": 72.0,
        },
        {
            "path": "/Volumes/Data",
            "totalBytes": 500 * 1024**3,
            "usedBytes": 100 * 1024**3,
            "availableBytes": 400 * 1024**3,
            "percent": 20.0,
        },
    ],
}


class FakeCollector:
    def __init__(self, snapshots):
        self.snapshots = list(snapshots)
        self.calls = []

    def collect(self, disk_paths=None):
        self.calls.append(disk_paths)
        idx = min(len(self.calls) - 1, len(self.snapshots) - 1)
        return self.snapshots[idx]


class MetricsParsingTests(unittest.TestCase):
    def test_darwin_cpu_delta_and_uint32_wrap(self):
        prev = [(0xFFFFFFF0, 100, 1000, 0), (500, 200, 1000, 0)]
        cur = [(0x00000010, 110, 1058, 0), (540, 210, 1050, 0)]
        # Core 0: du=32, ds=10, di=58 -> total=100, busy=42%
        # Core 1: du=40, ds=10, di=50 -> total=100, busy=50%
        got = metrics.compute_darwin_cpu_delta(prev, cur)
        self.assertEqual(got["percent"], 46.0)
        self.assertEqual(got["userPercent"], 36.0)
        self.assertEqual(got["systemPercent"], 10.0)
        self.assertEqual(got["idlePercent"], 54.0)
        self.assertEqual(got["perCore"][0]["percent"], 42.0)
        self.assertEqual(got["perCore"][1]["percent"], 50.0)

    def test_linux_proc_stat_parsing_and_delta(self):
        t1 = (
            "cpu  1000 100 300 4000 200 10 20 0\n"
            "cpu0 500 50 150 2000 100 5 10 0\n"
            "cpu1 500 50 150 2000 100 5 10 0\n"
        )
        t2 = (
            "cpu  1060 100 320 4120 200 10 20 0\n"
            "cpu0 540 50 160 2050 100 5 10 0\n"
            "cpu1 520 50 160 2070 100 5 10 0\n"
        )
        got = metrics.compute_linux_cpu_delta(metrics.parse_proc_stat(t1), metrics.parse_proc_stat(t2))
        self.assertEqual(got["percent"], 40.0)
        self.assertEqual(got["perCore"][0]["percent"], 50.0)
        self.assertEqual(got["perCore"][1]["percent"], 30.0)

    def test_vm_stat_and_proc_meminfo_parsers(self):
        vm_out = (
            "Mach Virtual Memory Statistics: (page size of 16384 bytes)\n"
            "Pages free: 1000.\n"
            "Pages wired down: 2000.\n"
            "Pages purgeable: 500.\n"
            "File-backed pages: 1500.\n"
            "Anonymous pages: 5500.\n"
            "Pages occupied by compressor: 1000.\n"
        )
        # Used = ((5500-500) + 2000 + 1000) * 16384 = 8000 * 16384
        total = 16000 * 16384
        mem = metrics.parse_vm_stat(vm_out, total)
        self.assertEqual(mem["percent"], 50.0)
        self.assertEqual(mem["appBytes"], 5000 * 16384)
        self.assertEqual(mem["wiredBytes"], 2000 * 16384)
        self.assertEqual(mem["compressedBytes"], 1000 * 16384)
        self.assertEqual(mem["cachedBytes"], 2000 * 16384)

        proc_mem = (
            "MemTotal:       16000000 kB\n"
            "MemFree:         2000000 kB\n"
            "MemAvailable:    6000000 kB\n"
            "Buffers:          500000 kB\n"
            "Cached:          3500000 kB\n"
            "SwapTotal:       2000000 kB\n"
            "SwapFree:        1500000 kB\n"
        )
        lmem = metrics.parse_proc_meminfo(proc_mem)
        self.assertEqual(lmem["percent"], 62.5)
        self.assertEqual(lmem["swapTotalBytes"], 2000000 * 1024)
        self.assertEqual(lmem["swapUsedBytes"], 500000 * 1024)

    def test_mount_parsers_filter_virtual_and_system_mounts(self):
        df_out = (
            "Filesystem 1024-blocks Used Available Capacity Mounted on\n"
            "/dev/disk3s1s1 239362496 13320000 33120000 29% /\n"
            "devfs 230 230 0 100% /dev\n"
            "/dev/disk3s5 239362496 175600000 33120000 85% /System/Volumes/Data\n"
            "map auto_home 0 0 0 100% /System/Volumes/Data/home\n"
            "/dev/disk7s1 488278872 100800000 386800000 21% /Volumes/l\n"
            "/dev/disk9s1 632072 624000 4400 99% /Volumes/My Disk\n"
        )
        self.assertEqual(metrics.parse_df_mounts_darwin(df_out), ["/", "/Volumes/l", "/Volumes/My Disk"])

        mounts_out = (
            "proc /proc proc rw 0 0\n"
            "tmpfs /run tmpfs rw 0 0\n"
            "/dev/nvme0n1p2 / ext4 rw 0 0\n"
            "/dev/sda1 /mnt/my\\040drive ext4 rw 0 0\n"
            "overlay /var/lib/docker/overlay2 overlay rw 0 0\n"
        )
        self.assertEqual(metrics.parse_linux_mounts(mounts_out), ["/", "/mnt/my drive"])

    def test_real_host_collection_returns_valid_metrics(self):
        collector = metrics.MetricsCollector(initial_sample_delay=0.05)
        snap = collector.collect()
        self.assertIsNotNone(snap["cpu"]["percent"])
        self.assertGreaterEqual(snap["cpu"]["percent"], 0.0)
        self.assertLessEqual(snap["cpu"]["percent"], 100.0)
        self.assertIsNotNone(snap["memory"]["percent"])
        self.assertGreater(snap["memory"]["totalBytes"], 0)
        self.assertTrue(len(snap["disks"]) >= 1)
        self.assertIsNotNone(snap["disks"][0]["percent"])


class SystemMonitorPluginTests(unittest.TestCase):
    def _init_plugin(self, snapshots=None, clock=None, capabilities=None):
        collector = FakeCollector(snapshots or [SAMPLE_SNAPSHOT])
        plugin, app = main.create_plugin(collector=collector, clock=clock)
        caps = ["commands", "preview.markdown", "preview.markdown.static", "preview.markdown.poll", "settings.v1", "statusbar.v1"]
        if capabilities is not None:
            caps = capabilities
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": caps})
        return plugin, app, collector

    def test_status_bar_formats_and_threshold_tones(self):
        plugin, _, _ = self._init_plugin()
        res = plugin.dispatch("execute", {"command": "status-bar"})
        sb = res["statusBar"]
        self.assertEqual(sb["text"], "CPU 25% · MEM 65% · DISK 72%")
        self.assertEqual(sb["shortText"], "C:25% M:65% D:72%")
        self.assertEqual(sb["tone"], "normal")
        self.assertEqual(sb["intervalSeconds"], 2)
        self.assertIn("Click for dashboard", sb["tooltip"])

        # Warning threshold hit on disk (72% >= 70%)
        res_warn = plugin.dispatch("execute", {
            "command": "status-bar",
            "settings": {"warn-threshold": 70, "crit-threshold": 90, "status-format": "compact", "refresh-interval": 5},
        })
        self.assertEqual(res_warn["statusBar"]["text"], "C:25% M:65% D:72%")
        self.assertEqual(res_warn["statusBar"]["tone"], "warning")
        self.assertEqual(res_warn["statusBar"]["intervalSeconds"], 5)

        # cpu-mem format excludes disk from tone check
        res_cm = plugin.dispatch("execute", {
            "command": "status-bar",
            "settings": {"warn-threshold": 70, "crit-threshold": 90, "status-format": "cpu-mem"},
        })
        self.assertEqual(res_cm["statusBar"]["text"], "CPU 25% · MEM 65%")
        self.assertEqual(res_cm["statusBar"]["tone"], "normal")

        # Critical tone
        high = dict(SAMPLE_SNAPSHOT, cpu=dict(SAMPLE_SNAPSHOT["cpu"], percent=93.4))
        plugin2, _, _ = self._init_plugin(snapshots=[high])
        res_crit = plugin2.dispatch("execute", {"command": "status-bar"})
        self.assertEqual(res_crit["statusBar"]["tone"], "danger")

    def test_dashboard_and_snapshot_output(self):
        plugin, _, _ = self._init_plugin()
        dash = plugin.dispatch("execute", {"command": "dashboard"})
        self.assertEqual(dash["preview"]["mode"], "static")
        md = dash["preview"]["text"]
        self.assertIn("# System Monitor", md)
        self.assertIn("## Overview", md)
        self.assertIn("CPU 0", md)
        self.assertIn("App Memory", md)
        self.assertIn("/Volumes/Data", md)
        self.assertEqual(dash["statusBar"]["text"], "CPU 25% · MEM 65% · DISK 72%")

        # Per-core disabled
        dash_no_core = plugin.dispatch("execute", {"command": "dashboard", "settings": {"show-per-core": "no"}})
        self.assertNotIn("| CPU 0 |", dash_no_core["preview"]["text"])

        snap = plugin.dispatch("execute", {"command": "snapshot"})
        self.assertIn("CPU:", snap["body"])
        self.assertIn("Memory:", snap["body"])
        self.assertIn("/Volumes/Data", snap["body"])

    def test_live_dashboard_polls_and_pauses_before_host_deadline(self):
        now = [100.0]
        plugin, _, collector = self._init_plugin(clock=lambda: now[0])

        r1 = plugin.dispatch("execute", {"command": "live-dashboard", "settings": {"refresh-interval": 2, "live-duration": 10}})
        self.assertTrue(r1["pending"])
        self.assertEqual(len(collector.calls), 1)

        # Within refresh-interval (0.5s later): returns cached snapshot without re-sampling
        now[0] = 100.5
        r2 = plugin.dispatch("execute", {"command": "live-dashboard", "settings": {"refresh-interval": 2, "live-duration": 10}})
        self.assertTrue(r2["pending"])
        self.assertEqual(len(collector.calls), 1)

        # After refresh-interval (2.5s later): samples fresh snapshot
        now[0] = 102.5
        r3 = plugin.dispatch("execute", {"command": "live-dashboard", "settings": {"refresh-interval": 2, "live-duration": 10}})
        self.assertTrue(r3["pending"])
        self.assertEqual(len(collector.calls), 2)

        # Reached live-duration (10s): stops cleanly with pending=False
        now[0] = 110.1
        r4 = plugin.dispatch("execute", {"command": "live-dashboard", "settings": {"refresh-interval": 2, "live-duration": 10}})
        self.assertFalse(r4["pending"])
        self.assertIn("Live watch paused", r4["preview"]["text"])

    def test_invalid_settings_and_missing_capabilities_keep_ping_alive(self):
        plugin, _, _ = self._init_plugin(capabilities=["commands"])
        # Without preview.markdown.static / statusbar.v1, dashboard falls back to body modal cleanly.
        res = plugin.dispatch("execute", {"command": "dashboard"})
        self.assertIn("body", res)
        self.assertNotIn("preview", res)
        self.assertNotIn("statusBar", res)

        with self.assertRaises(PluginError):
            plugin.dispatch("execute", {"command": "status-bar", "settings": {"status-format": "bogus"}})
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_custom_disk_path_error_handling(self):
        disks = metrics.read_disks(["/nonexistent-sunbook-mount-path-xyz"])
        self.assertEqual(len(disks), 1)
        self.assertIn("error", disks[0])
        self.assertIsNone(disks[0]["percent"])

    def test_linux_sandbox_fallback_when_proc_stat_blocked(self):
        collector = metrics.MetricsCollector(initial_sample_delay=0.0)
        with patch.object(metrics.sys, "platform", "linux"), \
             patch("builtins.open", side_effect=PermissionError("Landlock denied")), \
             patch.object(metrics.os, "getloadavg", return_value=(2.0, 1.5, 1.0)), \
             patch.object(metrics.os, "cpu_count", return_value=4):
            cpu = collector._collect_cpu()
        self.assertTrue(cpu["estimated"])
        self.assertEqual(cpu["percent"], 50.0)
        self.assertIn("restricted", cpu["note"])

    def test_remote_host_metrics_and_no_local_fallback(self):
        class _FailCollector:
            def collect(self, _disk_paths):
                raise AssertionError("local collector must not run for Remote-SSH metrics")

        plugin, _ = main.create_plugin(collector=_FailCollector())
        plugin.dispatch("initialize", {
            "protocolVersion": 1,
            "capabilities": ["statusbar.v1", "preview.markdown", "preview.markdown.static", "preview.markdown.poll", "host.metrics.v1", "workspace.context.v1"],
        })
        res = plugin.dispatch("execute", {
            "command": "status-bar",
            "workspace": {"isRemote": True, "host": "dev@linux-box", "os": "linux", "arch": "amd64"},
            "hostMetrics": {
                "timestamp": "2026-12-06 18:00:00",
                "platform": "linux/amd64",
                "hostname": "linux-box",
                "target": "dev@linux-box",
                "remote": True,
                "cpu": {"percent": 65.0, "logicalCores": 8},
                "memory": {"totalBytes": 16 * 1024 ** 3, "usedBytes": 8 * 1024 ** 3, "availableBytes": 8 * 1024 ** 3, "percent": 50.0},
                "disks": [{"path": "/srv", "totalBytes": 100 * 1024 ** 3, "usedBytes": 40 * 1024 ** 3, "availableBytes": 60 * 1024 ** 3, "percent": 40.0}],
            },
        })
        self.assertEqual(res["statusBar"]["text"], "CPU 65% · MEM 50% · DISK 40%")
        self.assertIn("[SSH: dev@linux-box]", res["statusBar"]["tooltip"])

        err_res = plugin.dispatch("execute", {
            "command": "dashboard",
            "workspace": {"isRemote": True, "host": "dev@old-box", "os": "linux", "arch": "amd64"},
            "hostMetricsError": "Remote server too old",
        })
        self.assertEqual(err_res["statusBar"]["text"], "CPU N/A · MEM N/A · DISK N/A")
        self.assertEqual(err_res["statusBar"]["tone"], "muted")
        self.assertIn("Remote metrics unavailable: Remote server too old", err_res["preview"]["text"])

    def test_live_dashboard_invalidates_cache_on_workspace_generation_change(self):
        class _FailCollector:
            def collect(self, _disk_paths):
                raise AssertionError("local collector must not run for Remote-SSH metrics")

        now = [100.0]
        plugin, _ = main.create_plugin(collector=_FailCollector(), clock=lambda: now[0])
        plugin.dispatch("initialize", {
            "protocolVersion": 1,
            "capabilities": ["statusbar.v1", "preview.markdown", "preview.markdown.static", "preview.markdown.poll", "host.metrics.v1", "workspace.context.v1"],
        })

        def make_params(gen, cpu_pct=None, err_msg=""):
            params = {
                "command": "live-dashboard",
                "settings": {"refresh-interval": 60, "live-duration": 60},
                "workspace": {"isRemote": True, "host": "dev@linux-box", "os": "linux", "arch": "amd64", "generation": gen},
            }
            if cpu_pct is not None:
                params["hostMetrics"] = {
                    "timestamp": "2026-12-06 18:00:00",
                    "platform": "linux/amd64",
                    "hostname": "linux-box",
                    "target": "dev@linux-box",
                    "remote": True,
                    "cpu": {"percent": cpu_pct, "logicalCores": 8},
                    "memory": {"totalBytes": 16 * 1024 ** 3, "usedBytes": 8 * 1024 ** 3, "availableBytes": 8 * 1024 ** 3, "percent": 50.0},
                    "disks": [{"path": "/", "totalBytes": 100 * 1024 ** 3, "usedBytes": 40 * 1024 ** 3, "availableBytes": 60 * 1024 ** 3, "percent": 40.0}],
                }
            if err_msg:
                params["hostMetricsError"] = err_msg
            return params

        r1 = plugin.dispatch("execute", make_params(1, cpu_pct=77.0))
        self.assertIn("77.0%", r1["preview"]["text"])
        self.assertIn("CPU 77%", r1["statusBar"]["text"])

        # Same generation within 60s refresh-interval retains cached 77%.
        now[0] = 102.0
        r2 = plugin.dispatch("execute", make_params(1, cpu_pct=85.0))
        self.assertIn("77.0%", r2["preview"]["text"])
        self.assertIn("CPU 77%", r2["statusBar"]["text"])

        # Reconnect bumps workspace generation on same SSH host -> immediate refresh to 91%!
        now[0] = 102.25
        r3 = plugin.dispatch("execute", make_params(2, cpu_pct=91.0))
        self.assertIn("91.0%", r3["preview"]["text"])
        self.assertNotIn("77.0%", r3["preview"]["text"])
        self.assertIn("CPU 91%", r3["statusBar"]["text"])

        # Remote outage and recovery within refresh-interval update immediately.
        r4 = plugin.dispatch("execute", make_params(2, err_msg="RPC timeout"))
        self.assertIn("Remote metrics unavailable", r4["preview"]["text"])
        self.assertIn("CPU N/A", r4["statusBar"]["text"])

        r5 = plugin.dispatch("execute", make_params(2, cpu_pct=42.0))
        self.assertIn("42.0%", r5["preview"]["text"])
        self.assertIn("CPU 42%", r5["statusBar"]["text"])

    def test_live_dashboard_partial_memory_error_and_same_host_reconnect_deadline(self):
        class _FailCollector:
            def collect(self, _disk_paths):
                raise AssertionError("local collector must not run for Remote-SSH metrics")

        now = [100.0]
        plugin, _ = main.create_plugin(collector=_FailCollector(), clock=lambda: now[0])
        plugin.dispatch("initialize", {
            "protocolVersion": 1,
            "capabilities": ["statusbar.v1", "preview.markdown", "preview.markdown.static", "preview.markdown.poll", "host.metrics.v1", "workspace.context.v1"],
        })

        def make_params(gen, cpu_pct=None, mem_err="", rpc_err=""):
            params = {
                "command": "live-dashboard",
                "settings": {"refresh-interval": 60, "live-duration": 60},
                "workspace": {"isRemote": True, "host": "dev@linux-box", "os": "linux", "arch": "amd64", "generation": gen},
            }
            if cpu_pct is not None:
                mem = {"totalBytes": 16 * 1024 ** 3, "usedBytes": 8 * 1024 ** 3, "availableBytes": 8 * 1024 ** 3, "percent": 50.0}
                if mem_err:
                    mem = {"error": mem_err}
                params["hostMetrics"] = {
                    "timestamp": "2026-12-06 18:00:00",
                    "platform": "linux/amd64",
                    "hostname": "linux-box",
                    "target": "dev@linux-box",
                    "remote": True,
                    "cpu": {"percent": cpu_pct, "logicalCores": 8},
                    "memory": mem,
                    "disks": [{"path": "/", "totalBytes": 100 * 1024 ** 3, "usedBytes": 40 * 1024 ** 3, "availableBytes": 60 * 1024 ** 3, "percent": 40.0}],
                }
            if rpc_err:
                params["hostMetricsError"] = rpc_err
            return params

        # 1. Partial memory error on successful RPC preserves refresh-interval,
        #    then real RPC timeout surfaces immediately, then recovery refreshes immediately.
        r1 = plugin.dispatch("execute", make_params(1, cpu_pct=77.0, mem_err="read /proc/meminfo: permission denied"))
        self.assertEqual(r1["statusBar"]["text"], "CPU 77% · MEM N/A · DISK 40%")

        now[0] = 102.0
        r2 = plugin.dispatch("execute", make_params(1, cpu_pct=85.0, mem_err="read /proc/meminfo: permission denied"))
        self.assertEqual(r2["statusBar"]["text"], "CPU 77% · MEM N/A · DISK 40%")

        now[0] = 104.0
        r3 = plugin.dispatch("execute", make_params(1, rpc_err="RPC timeout"))
        self.assertEqual(r3["statusBar"]["text"], "CPU N/A · MEM N/A · DISK N/A")
        self.assertIn("Remote metrics unavailable: RPC timeout", r3["preview"]["text"])

        now[0] = 106.0
        r4 = plugin.dispatch("execute", make_params(1, cpu_pct=42.0, mem_err="read /proc/meminfo: permission denied"))
        self.assertEqual(r4["statusBar"]["text"], "CPU 42% · MEM N/A · DISK 40%")

        # 2. Same-host reconnect at t+59s invalidates sample cache without extending
        #    live-duration (60s), so t+61s pauses cleanly.
        now[0] = 159.0
        r5 = plugin.dispatch("execute", make_params(2, cpu_pct=91.0))
        self.assertTrue(r5["pending"])
        self.assertIn("CPU 91%", r5["statusBar"]["text"])
        self.assertIn("`1s` remaining", r5["preview"]["text"])

        now[0] = 161.0
        r6 = plugin.dispatch("execute", make_params(2, cpu_pct=95.0))
        self.assertFalse(r6["pending"])
        self.assertIn("Live watch paused after 60s", r6["preview"]["text"])

    def test_popover_mode_with_top3_tab_and_remote_processes(self):
        class _FailCollector:
            def collect(self, _disk_paths):
                raise AssertionError("local collector must not run for Remote-SSH metrics")

        plugin, _ = main.create_plugin(collector=_FailCollector())
        plugin.dispatch("initialize", {
            "protocolVersion": 1,
            "capabilities": [
                "statusbar.v1", "popover.v1", "preview.markdown",
                "preview.markdown.static", "preview.markdown.poll",
                "host.metrics.v1", "workspace.context.v1",
            ],
        })
        payload = {
            "command": "dashboard",
            "workspace": {"isRemote": True, "host": "dev@linux-box", "os": "linux", "arch": "amd64"},
            "hostMetrics": {
                "timestamp": "2026-12-07 09:45:12",
                "platform": "linux/amd64",
                "hostname": "linux-box",
                "target": "dev@linux-box",
                "remote": True,
                "cpu": {"percent": 65.0, "logicalCores": 8},
                "memory": {"totalBytes": 16 * 1024 ** 3, "usedBytes": 8 * 1024 ** 3, "availableBytes": 8 * 1024 ** 3, "percent": 50.0},
                "disks": [{"path": "/srv", "totalBytes": 100 * 1024 ** 3, "usedBytes": 40 * 1024 ** 3, "availableBytes": 60 * 1024 ** 3, "percent": 40.0}],
                "topCpu": [
                    {"pid": 101, "name": "python3", "cpuPercent": 92.5, "memPercent": 10.0, "memBytes": 2 * 1024 ** 3},
                    {"pid": 102, "name": "gopls", "cpuPercent": 30.0, "memPercent": 5.0, "memBytes": 1 * 1024 ** 3},
                    {"pid": 103, "name": "node", "cpuPercent": 12.0, "memPercent": 2.5, "memBytes": 512 * 1024 ** 2},
                    {"pid": 104, "name": "extra-4th", "cpuPercent": 1.0, "memPercent": 0.1, "memBytes": 10 * 1024 ** 2},
                ],
                "topMemory": [
                    {"pid": 201, "name": "postgres", "cpuPercent": 4.0, "memPercent": 25.0, "memBytes": 4 * 1024 ** 3},
                    {"pid": 101, "name": "python3", "cpuPercent": 92.5, "memPercent": 12.5, "memBytes": 2 * 1024 ** 3},
                    {"pid": 102, "name": "gopls", "cpuPercent": 30.0, "memPercent": 6.2, "memBytes": 1 * 1024 ** 3},
                ],
            },
        }
        res = plugin.dispatch("execute", payload)
        self.assertNotIn("preview", res)
        pop = res["popover"]
        self.assertEqual(pop["anchor"], "statusBar")
        self.assertEqual(pop["refreshSeconds"], 2)
        self.assertIn("SSH dev@linux-box", pop["subtitle"])
        self.assertEqual([t["id"] for t in pop["tabs"]], ["overview", "top"])
        self.assertEqual(pop["tabs"][1]["title"], "Top 3")
        self.assertIn("65.0%", pop["tabs"][0]["text"])
        self.assertIn("`/srv`", pop["tabs"][0]["text"])
        top_text = pop["tabs"][1]["text"]
        for needle in ("### Top 3 CPU", "python3", "92.5%", "gopls", "node", "### Top 3 Memory", "postgres", "4.0 GiB"):
            self.assertIn(needle, top_text)
        self.assertNotIn("extra-4th", top_text)

        live_res = plugin.dispatch("execute", dict(payload, command="live-dashboard"))
        self.assertTrue(live_res["pending"])
        self.assertNotIn("preview", live_res)
        self.assertEqual(len(live_res["popover"]["tabs"]), 2)

    def test_host_metrics_omitted_zero_fields_do_not_fail(self):
        plugin, _ = main.create_plugin()
        plugin.dispatch("initialize", {
            "protocolVersion": 1,
            "capabilities": [
                "statusbar.v1", "popover.v1", "preview.markdown",
                "preview.markdown.static", "host.metrics.v1",
            ],
        })
        # Mirrors Go sysmetrics JSON encoding with json:",omitempty" when swapUsedBytes / compressedBytes / usedBytes are 0.
        host_metrics = {
            "timestamp": "2026-12-07 10:00:00",
            "platform": "linux/amd64",
            "cpu": {"percent": 15.0, "userPercent": 10.0, "logicalCores": 4},
            "memory": {
                "totalBytes": 16 * 1024 ** 3,
                "usedBytes": 4 * 1024 ** 3,
                "availableBytes": 12 * 1024 ** 3,
                "percent": 25.0,
                "appBytes": 2 * 1024 ** 3,
                "wiredBytes": 1 * 1024 ** 3,
                "swapTotalBytes": 4 * 1024 ** 3,
            },
            "disks": [
                {"path": "/", "totalBytes": 100 * 1024 ** 3, "availableBytes": 100 * 1024 ** 3, "percent": 0.0},
            ],
        }
        res_pop = plugin.dispatch("execute", {"command": "dashboard", "hostMetrics": host_metrics})
        self.assertIn("Swap `0 B/4.0 GiB`", res_pop["popover"]["tabs"][0]["text"])
        self.assertIn("Comp `0 B`", res_pop["popover"]["tabs"][0]["text"])

        res_sb = plugin.dispatch("execute", {"command": "status-bar", "hostMetrics": host_metrics})
        self.assertEqual(res_sb["statusBar"]["text"], "CPU 15% · MEM 25% · DISK 0%")

        res_snap = plugin.dispatch("execute", {"command": "snapshot", "hostMetrics": host_metrics})
        self.assertIn("Memory:", res_snap["body"])

        # Fallback static preview mode must also handle omitted swapUsedBytes cleanly.
        plugin_old, _ = main.create_plugin()
        plugin_old.dispatch("initialize", {
            "protocolVersion": 1,
            "capabilities": ["statusbar.v1", "preview.markdown", "preview.markdown.static", "host.metrics.v1"],
        })
        res_prev = plugin_old.dispatch("execute", {"command": "dashboard", "hostMetrics": host_metrics})
        self.assertIn("| Swap Used | 0 B / 4.0 GiB | 0.0% |", res_prev["preview"]["text"])

    def test_live_dashboard_manual_refresh_bypasses_cache_and_local_error_does_not_fake_ssh(self):
        now = [100.0]
        plugin, _, _ = self._init_plugin(
            clock=lambda: now[0],
            capabilities=["statusbar.v1", "popover.v1", "host.metrics.v1", "workspace.context.v1"],
        )

        def call_live(cpu_pct, manual=False):
            return plugin.dispatch("execute", {
                "command": "live-dashboard",
                "manualRefresh": manual,
                "settings": {"refresh-interval": 60, "live-duration": 110},
                "workspace": {"isRemote": True, "host": "dev@linux-box", "os": "linux", "arch": "amd64", "generation": 1},
                "hostMetrics": {
                    "timestamp": "2026-12-07 10:00:00",
                    "platform": "linux/amd64",
                    "target": "dev@linux-box",
                    "remote": True,
                    "cpu": {"percent": cpu_pct, "logicalCores": 8},
                    "memory": {"totalBytes": 16 * 1024 ** 3, "usedBytes": 8 * 1024 ** 3, "availableBytes": 8 * 1024 ** 3, "percent": 50.0},
                },
            })

        r1 = call_live(23.0, manual=True)
        self.assertIn("23.0%", r1["popover"]["tabs"][0]["text"])
        now[0] = 101.0
        r2 = call_live(87.0, manual=False)
        self.assertIn("23.0%", r2["popover"]["tabs"][0]["text"])
        r3 = call_live(87.0, manual=True)
        self.assertIn("87.0%", r3["popover"]["tabs"][0]["text"])
        now[0] = 102.0
        r4 = call_live(94.0, manual=False)
        self.assertIn("87.0%", r4["popover"]["tabs"][0]["text"])

        # Local workspace with hostMetricsError falls back to local metrics rather than faking SSH unavailable.
        local_res = plugin.dispatch("execute", {
            "command": "dashboard",
            "workspace": {"isRemote": False, "os": "darwin", "arch": "arm64"},
            "hostMetricsError": "too many disk paths (max 16)",
        })
        self.assertNotIn("SSH", local_res["popover"]["subtitle"])
        self.assertNotIn("Remote metrics unavailable", local_res["popover"]["tabs"][0]["text"])
        self.assertIn("24.6%", local_res["popover"]["tabs"][0]["text"])


if __name__ == "__main__":
    unittest.main()
