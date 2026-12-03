# System Monitor

在 SunBook 底部状态栏常驻显示本机 **CPU、内存、磁盘占用率**，并支持一键打开右侧只读 Markdown 监控仪表盘（总览进度条、每核 CPU、内存细分、挂载磁盘卷与可配置告警阈值）。

需要 Python 3.9+（仅标准库，零第三方依赖）以及支持 `statusbar.v1` 的 SunBook 宿主。无需联网，无需任何敏感权限（`permissions: []`）。

## 安装与使用

1. 在 SunBook 左侧 **Plugins** 栏点击 **Store…**（`s`）安装 **System Monitor**，或运行 `F1` → **Plugins: Install Local Plugin…** 选择 `examples/system-monitor` 目录。
2. 审核权限（`No document access`，离线沙箱运行）并启用插件。
3. 启用后底部状态栏会自动常驻显示实时指标（如 `CPU 18% · MEM 62% · DISK 86%`），窄窗口下自动折叠为紧凑格式（`C:18% M:62% D:86%`）。
4. 鼠标点击底部状态栏上的指标项，或运行 `F1` → **System Monitor: Open System Monitor Dashboard**，即可在编辑器右侧打开只读监控仪表盘；按 `a` 手动刷新，按 `g` 调整配置，按 `Esc` 关闭。

## 命令列表

| 命令 | 说明 |
| --- | --- |
| **System Monitor: Open System Monitor Dashboard** | 在右侧打开只读 Markdown 监控仪表盘（展示总览进度条、每核 CPU、内存细分、各磁盘挂载卷），支持按 `a` 手动刷新 |
| **System Monitor: Live System Monitor Dashboard (Auto-Refresh)** | 打开自动刷新的只读监控仪表盘（借助 `preview.markdown.poll` 定时更新，到达 `live-duration` 后优雅暂停，按 `a` 可继续） |
| **System Monitor: Show Quick System Usage Snapshot** | 在滚动文本弹窗中展示精简的系统资源快照，不占用分屏 |
| **System Monitor: Refresh Status Bar Metrics** | 立即刷新底部状态栏指标并在提示条输出单行摘要（同时也是状态栏后台静默轮询命令） |

## 配置项

可在插件详情 **Configure…**、仪表盘 **Config**（`g`）或 `F1` → **Plugins: Configure Plugin…** 中实时修改，保存后状态栏会立即重采生效：

| 配置 ID | 默认值 | 说明 |
| --- | --- | --- |
| `refresh-interval` | `2` | 状态栏与 Live 仪表盘的采样刷新间隔（`1`–`60` 秒） |
| `disk-paths` | `""` | 可选逗号分隔的磁盘挂载路径（如 `/,/Volumes/Data`）；留空则自动探测根卷与已挂载用户卷 |
| `show-per-core` | `"yes"` | 是否在 Markdown 仪表盘展示每核 CPU 占用率（`yes` / `no`） |
| `warn-threshold` | `75` | 告警高亮阈值百分比（`10`–`99`），任一监控指标达到后状态栏切换为警告色 |
| `crit-threshold` | `90` | 严重高亮阈值百分比（`15`–`100`），任一监控指标达到后状态栏切换为危险色 |
| `status-format` | `"full"` | 底部状态栏显示风格：`full`（`CPU 18% · MEM 62% · DISK 86%`）、`compact`（`C:18% M:62% D:86%`）或 `cpu-mem`（`CPU 18% · MEM 62%`） |
| `live-duration` | `60` | Live 仪表盘单次自动刷新持续时长（`10`–`110` 秒，安全低于宿主 130 秒轮询上限） |

## 权限、采集原理与沙箱安全

- **零权限**：不声明 `document.read`、`document.edit`、`network` 或 `terminal.write`，宿主绝不向插件传输任何文档或终端数据。
- **macOS**：在 SunBook 现有未修改 Seatbelt 沙箱内，通过 `ctypes` 调用 `/usr/lib/libSystem.B.dylib` 的 Mach 接口（`host_processor_info` 采集精确 CPU tick 并调用 `vm_deallocate` 释放内存、`host_statistics64` 与 `sysctlbyname("hw.memsize")` 按活动监视器口径计算 App + Wired + Compressed 内存占用），通过 `os.statvfs` 与 `/bin/df -kP` 采集 APFS 根容器与外挂卷磁盘占用。
- **Linux**：读取 Landlock 只读白名单允许的全局聚合计数器 `/proc/stat`、`/proc/meminfo`、`/proc/self/mounts` + `os.statvfs`（仍严格隔离 `/proc/<pid>` 与用户目录）；若运行在未放开 `/proc/stat` 或 `/proc/meminfo` 的旧版受限环境，自动降级至 `libc.sysinfo(2)` 与 `os.getloadavg()`。
- **兼容性**：本插件清单使用了 `statusbar.v1` 协议扩展的 `statusBar` 字段，旧版不支持 `statusbar.v1` 的 SunBook 宿主会拒绝清单，请升级至支持 `statusbar.v1` 的版本。

## 开发验证

```sh
./sunbook --check-plugin "$PWD/examples/system-monitor"
python3 -B -m unittest discover -s examples/system-monitor -p 'test_*.py' -v
go test -race ./internal/plugin ./internal/ui -run 'Test.*StatusBar|TestSystemMonitor' -v
python3 scripts/smoke_system_monitor_plugin.py ./sunbook
make check
make smoke
```
