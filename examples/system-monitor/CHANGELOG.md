# Changelog

## 1.2.0

- Display System Monitor details in a compact bottom-right floating popover anchored directly above the status bar (`popover.v1`), auto-dismissing when clicking outside, with automatic fallback to split preview on older hosts.
- Added switchable `Overview` and `Top 3` tabs inside the floating popover, displaying Top 3 CPU and Top 3 Memory processes collected securely by the host (`topCpu` / `topMemory`) for both local and Remote-SSH workspaces.
- Updated vendored Python SDK (`sunbook_plugin.py`) to validate `popover.v1` responses.

## 1.1.0

- Added `system.metrics` permission and `systemMetrics.diskPathsSetting` to display live CPU, memory, and disk usage from connected Remote-SSH hosts (`host.metrics.v1` / `workspace.context.v1`) without falling back to local metrics on remote errors.
- Updated vendored Python SDK (`sunbook_plugin.py`) to expose `workspace`, `host_metrics`, `host_metrics_error`, and `network_proxy`.

## 1.0.0

- Initial release of System Monitor for SunBook API v1 (`statusbar.v1`, `preview.markdown.static`, `preview.markdown.poll`, `settings.v1`).
- Displays real-time CPU, memory, and disk usage persistently in the SunBook bottom status bar with narrow-screen compact fallback and threshold-based warning/danger tones.
- Clicking the status bar widget opens a read-only Markdown System Monitor dashboard featuring overview progress bars, per-core CPU breakdown, Activity-Monitor-aligned macOS memory stats / Linux `/proc/meminfo` stats, and multi-volume disk utilization.
- Includes Live Auto-Refresh Dashboard mode, quick text snapshot modal, zero required permissions, and cross-platform sandbox compatibility (macOS Seatbelt + Linux Landlock with `sysinfo(2)` fallback).
