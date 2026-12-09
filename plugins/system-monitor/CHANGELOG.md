# Changelog

## 2.2.1

- Added native Windows (`windows/amd64`, `windows/arm64`) release packaging using pure-Go Win32/NT per-core CPU, memory/pagefile, and fixed-drive collectors.
- Documented Windows drive-letter examples (`C:\,D:\`) in the `disk-paths` setting description.

## 2.2.0

- Display System Monitor details in a compact bottom-right floating popover anchored directly above the status bar (`popover.v1`), auto-dismissing when clicking outside, with automatic fallback to split preview on older hosts.
- Added switchable `Overview` and `Top 3` tabs inside the floating popover, displaying Top 3 CPU and Top 3 Memory processes collected securely by the host (`topCpu` / `topMemory`) for both local and Remote-SSH workspaces.

## 2.1.0

- Added `system.metrics` permission and `systemMetrics.diskPathsSetting` to display live CPU, memory, and disk usage from connected Remote-SSH hosts (`host.metrics.v1` / `workspace.context.v1`).

## 2.0.0

- Rewritten as a zero-dependency native Go binary using `sdk/go/sunbookplugin`.
- Native Mach / `/proc` collectors eliminate Python interpreter overhead on every status bar refresh.
