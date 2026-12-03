# Changelog

## 1.0.0

- Initial release of System Monitor for SunBook API v1 (`statusbar.v1`, `preview.markdown.static`, `preview.markdown.poll`, `settings.v1`).
- Displays real-time CPU, memory, and disk usage persistently in the SunBook bottom status bar with narrow-screen compact fallback and threshold-based warning/danger tones.
- Clicking the status bar widget opens a read-only Markdown System Monitor dashboard featuring overview progress bars, per-core CPU breakdown, Activity-Monitor-aligned macOS memory stats / Linux `/proc/meminfo` stats, and multi-volume disk utilization.
- Includes Live Auto-Refresh Dashboard mode, quick text snapshot modal, zero required permissions, and cross-platform sandbox compatibility (macOS Seatbelt + Linux Landlock with `sysinfo(2)` fallback).
