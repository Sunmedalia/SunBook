# System Monitor (Native Go)

Live CPU, memory, and disk usage in the SunBook status bar with an interactive read-only Markdown dashboard.

## Requirements

- Zero external runtime dependencies (standalone native Go binary).
- Zero plugin permissions (`permissions: []`).

## Implementation Notes

- **Linux**: Pure Go (`CGO_ENABLED=0`) reading `/proc/stat`, `/proc/meminfo`, `/proc/loadavg`, `/proc/self/mounts`, and `syscall.Statfs`/`syscall.Sysinfo` inside Landlock.
- **macOS**: Direct Mach `host_processor_info` and `host_statistics64` via Apple system SDK (`darwin && cgo`), with a pure-Go `/usr/sbin/sysctl` + `/usr/bin/vm_stat` + `/bin/df` fallback (`darwin && !cgo`) for cross-compilation.
