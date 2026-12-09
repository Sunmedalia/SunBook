# SunBook

[![CI](https://github.com/Sunmedalia/SunBook/actions/workflows/ci.yml/badge.svg)](https://github.com/Sunmedalia/SunBook/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Sunmedalia/SunBook)](https://github.com/Sunmedalia/SunBook/releases/latest)
![Go](https://img.shields.io/badge/Go-1.26.2%2B-00ADD8?logo=go&logoColor=white)
![Platforms](https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey)

SunBook 是用 Go 编写的终端代码编辑器与工作台，支持多标签分屏、Git 对比、多会话内置终端和沙箱插件。后台守护进程可以保留本地项目的编辑现场，Remote-SSH 可以在本机终端打开远程工作区。

界面使用英文，支持鼠标和键盘操作，以及中文、Emoji 和组合字符的字素级编辑。解压后即可进行基础编辑。

![SunBook 工作区：Explorer、文件标签和代码高亮](docs/images/workbench.png)

[安装](#安装) · [快速上手](#快速上手) · [后台守护进程](#后台守护进程) · [Remote-SSH](#remote-ssh-远程开发) · [快捷键](#常用快捷键) · [主题与外观](#主题) · [Git 对比](#git-对比) · [内置终端](#内置终端) · [插件与商店](#插件) · [内置搜索](#内置搜索) · [配置](#配置与可选依赖) · [User Guide (EN)](docs/usage.md)

## 功能

| 功能 | 使用方式 |
| --- | --- |
| 后台守护进程 | macOS/Linux 默认按项目目录后台驻留：`Ctrl+Q` 可选 **Keep in background** 保留标签、未保存草稿、终端、LSP 与插件；再次运行 `sunbook` 自动重连或跨终端无缝接管，子目录启动自动展开高亮定位 |
| 远程开发（Remote-SSH） | 复用本机 OpenSSH 与 `~/.ssh/config`，自动部署版本匹配的服务端。本地渲染和编辑，远端执行文件操作、搜索、Git、LSP 与 PTY 终端，支持自动重连 |
| 文件浏览与信任 | Explorer 支持目录展开、路径过滤、语义目录与自适应文件图标、Git 状态徽标，以及重命名（`F2`）、移动/复制、新建文件夹（`Ctrl+Shift+N`）和安全删除；`Ctrl+O` 支持直接打开文件夹，新目录提供 **Trust & Edit** / **Open Read-Only** 信任保护 |
| 编辑与分屏 | AVL Piece Tree + 纯 Go 增量 Tree-sitter（11 种语言，最大 16 MiB），支持软换行（`Alt+Z`）、代码折叠、多标签拖动排序/边缘分屏、缩进参考线、AST 面包屑与语义扩选、多光标、括号/引号自动配对、Zen 模式、可拖动滚动条与会话自动恢复 |
| 搜索与预览 | `Ctrl+P` 模糊查找文件（支持 `file:line:column`）；宽屏下 Quick Open、符号跳转与查找引用提供右侧语法高亮实时预览；工作区搜索优先 ripgrep、内置 Go RE2 引擎自动兜底，支持路径过滤与带预览确认的批量替换 |
| Git 对比与工作流 | 编辑区实时 Git 边栏标记（`▎`/`▁`）、变更块跳转（`Alt+]`/`Alt+[`）、可选行尾 Inline Blame；双栏对比支持词级行内差异与 Hunk 暂存/丢弃（`s`/`r`）；内置分支、Stash 管理与可展开目录树的 Git Log |
| 内置终端 | 真实 PTY（Unix PTY / Windows ConPTY）、Kitty/`modifyOtherKeys` 修饰键、完整 SGR/OSC 8/主题色同步、原生鼠标拖选/双击/三击复制粘贴、滚动条与历史锚定、浮动 **Find** 输出搜索、`file:line` 点击跳转、多会话管理（含 AI Agent 识别与响铃提示）、面板最大化与退出后原地重启 |
| 插件与商店 | 两栏式 GitHub 插件商店（`All`/`Avail`/`Inst`/`Upd`、支持 `gh-proxy`）与 SemVer **一键安全在线更新**（SHA-256 校验、原子替换、失败回滚、重新审核）；商店提供 6 款官方插件，覆盖 Markdown 实时分屏、AI 解释和行内补全、AI Agent 终端发送与状态栏系统监控；支持 macOS Seatbelt 与 Linux Landlock 沙箱 |
| 语言服务（LSP） | 支持 LSP 和本地代码补全，可安装 AI Complete 提供行内补全；语言服务支持定义、引用、Markdown 悬浮卡片（`Alt+H`）、参数签名提示、行内虚拟诊断、Code Actions（`Alt+.`）、文件/工作区符号跳转、跳转历史、重命名与格式化 |
| 主题、排版与图标 | 18 套深浅主题（12 深色 + 6 浅色，另含 Auto / Terminal Default）、6 套字体展示风格（Font Display）与终端自适应图标系统（`auto`），全部支持宽屏左右分栏实时预览 |
| 文件保存 | 保留 UTF-8 BOM、LF/CRLF 与原始文件权限；原子保存、未保存提醒与磁盘冲突检测 |

本版新增功能和升级说明见 [v0.6.1 发布说明](docs/releases/v0.6.1.md) 与 [CHANGELOG.md](CHANGELOG.md)。

## 安装

### 下载 Release

在 [Releases](https://github.com/Sunmedalia/SunBook/releases/latest) 下载对应平台的压缩包，**无需安装 Go**。每个压缩包内仅有根目录下的 `sunbook`（Windows 为 `sunbook.exe`）单个可执行文件；文档、配置示例与插件源码在本仓库查阅。

| 平台 | v0.6.1 安装包 |
| --- | --- |
| macOS · Apple Silicon | `sunbook_0.6.1_darwin_arm64.tar.gz` |
| macOS · Intel | `sunbook_0.6.1_darwin_amd64.tar.gz` |
| Linux · x86-64 | `sunbook_0.6.1_linux_amd64.tar.gz` |
| Linux · ARM64 | `sunbook_0.6.1_linux_arm64.tar.gz` |
| Windows · x86-64 | `sunbook_0.6.1_windows_amd64.zip` |

例如在 Apple Silicon Mac 上下载、校验并安装：

```sh
curl -fLO https://github.com/Sunmedalia/SunBook/releases/download/v0.6.1/sunbook_0.6.1_darwin_arm64.tar.gz
curl -fLO https://github.com/Sunmedalia/SunBook/releases/download/v0.6.1/SHA256SUMS
shasum -a 256 --check --ignore-missing SHA256SUMS

tar -xzf sunbook_0.6.1_darwin_arm64.tar.gz
mkdir -p "$HOME/.local/bin"
install -m 755 sunbook "$HOME/.local/bin/sunbook"
"$HOME/.local/bin/sunbook" --version
```

在 Windows（推荐 Windows 10 1809+ / Windows 11 搭配 **Windows Terminal**）的 PowerShell 中下载、校验并运行：

```powershell
Invoke-WebRequest -Uri https://github.com/Sunmedalia/SunBook/releases/download/v0.6.1/sunbook_0.6.1_windows_amd64.zip -OutFile sunbook_0.6.1_windows_amd64.zip
Invoke-WebRequest -Uri https://github.com/Sunmedalia/SunBook/releases/download/v0.6.1/SHA256SUMS -OutFile SHA256SUMS
(Get-FileHash sunbook_0.6.1_windows_amd64.zip -Algorithm SHA256).Hash.ToLower()
Select-String "sunbook_0.6.1_windows_amd64.zip" SHA256SUMS

Expand-Archive -Path sunbook_0.6.1_windows_amd64.zip -DestinationPath "$HOME\bin" -Force
& "$HOME\bin\sunbook.exe" --version
& "$HOME\bin\sunbook.exe" .
```

将 `~/.local/bin` 加入 `PATH` 后即可直接运行 `sunbook`。Linux 可使用 `sha256sum --check --ignore-missing SHA256SUMS` 校验。官方插件（**AI Complete**、**AI Explain**、**Markdown Tools**、**Send to Terminal**、**System Monitor**、**Text Tools** 以及 **Rust / C++ / Java** 声明式 LSP 插件）通过 **F1 → Plugins: Browse Store…** 在线安装，支持按当前操作系统与架构自动识别下载对应的零依赖原生 Go 二进制（覆盖 macOS / Linux / Windows，无需预先安装 Python）；离线环境可通过 `make build-plugins` / `make build-plugins-windows` 本地构建或从仓库 `examples/` 目录本地安装。

### 在线更新（同步 GitHub Releases）

安装后可直接在 TUI 内或命令行一键检查并更新至最新 GitHub Release（支持可信摘要校验：优先直连 GitHub 获取 `SHA256SUMS` 或验证发布者 Ed25519 签名 `SHA256SUMS.sig`，配合 `gh-proxy.com` 加速/兜底归档下载、严格单二进制与 `--version` 自检，并在跨进程文件锁内校验目标身份后原子替换）：

- **TUI 更新面板**：左下角 **⚙ Settings → Check for Updates…** 或 `F1 → SunBook: Check for Updates…` 打开两栏式更新面板，支持查看当前版本/最新版本、可信状态、Release Notes 预览、`Ctrl+D` 一键更新、`Ctrl+G` 切换 `gh-proxy` 开关（配置项 `updateUseGHProxy` 默认继承 `pluginUseGHProxy`）以及 `Ctrl+R` 刷新；更新完成后自动筛选旧版后台守护进程并仅安全停止空闲（未附着、无运行中终端、无未保存编辑）的旧版进程。
- **CLI 命令**：

```sh
sunbook --check-update                    # 检查最新 GitHub Release（显示路由与摘要可信状态）
sunbook --check-update --gh-proxy         # 经 gh-proxy.com 辅助检查更新
sunbook --update                          # 校验可信摘要、SHA-256 与 --version 后原子更新当前二进制
sunbook --update --stop-daemons           # 更新后仅安全停止空闲的旧版后台守护进程
```

### 从源码构建

需要 **Go 1.26.2 或更新版本**：

```sh
git clone https://github.com/Sunmedalia/SunBook.git
cd SunBook
make build
./sunbook .
```

也可以在仓库根目录执行 `go install ./cmd/sunbook` 安装到 Go bin 目录。

## 快速上手

```sh
sunbook .                                       # 打开当前工作区（默认启用项目后台守护进程）
sunbook path/to/main.go                         # 打开文件，以其父目录作为工作区
sunbook --remote ssh://user@host/path/to/repo    # 通过 SSH 连接远程主机（自动部署 server）
sunbook ssh://devbox/srv/app                    # 快捷 URI 形式（读取 ~/.ssh/config 别名）
sunbook --list-daemons                          # 查看运行中的后台项目守护进程
sunbook --kill-daemon .                         # 停止当前项目的守护进程（有未保存修改时拒绝）
sunbook --no-daemon .                           # 直接在前台运行，不启用后台守护进程
sunbook --no-session .                          # 独立前台会话，不恢复/覆盖工作区会话或复用守护进程
sunbook --config config.json .                  # 使用指定配置文件启动
sunbook --doctor                               # 检查可选依赖、插件隔离状态与终端图标能力
sunbook --check-update                         # 检查 GitHub Releases 最新版本（失败自动 gh-proxy 兜底）
sunbook --update [--gh-proxy] [--stop-daemons] # 在线校验并原子更新 SunBook 二进制
```

建议使用支持 UTF-8、真彩色和鼠标事件的终端。左下角 **⚙ Settings** 可配置主题、字体展示、文件图标、按钮/侧栏图标、自动换行与插件设置（窄窗口可通过 `F1 → Preferences: Settings…` 打开），右上角 **Help** 随时查看当前快捷键，`F1` 打开包含全部操作的命令面板。

- **打开文件与文件夹（工作区信任与只读保护）**：点击顶部 **Open** 或按 `Ctrl+O` 打开 **Open File / Folder**，可直接浏览打开文件，或通过导航栏 **Open Folder** 按钮、在选中文件夹上按 `Ctrl+Enter` / `Alt+Enter`（或 `F1 → File: Open Folder…`）切换工作区。打开未信任的新目录时会弹出信任确认，可选 **Trust & Edit** 或 **Open Read-Only**（只读模式禁止编辑/保存/文件增删改/工作区替换、跳过自动 Git 与 LSP 启动、禁止写回插件；状态栏始终优先显示可点击的 `READ-ONLY` 徽标以随时升级信任）。信任会自动覆盖子目录，可通过 `F1 → Workspace: Manage Trusted Folders…` 管理或撤销。
- **查找文件与实时预览**：点击 Explorer 或按 `Ctrl+P` 模糊查找路径（支持 `file:line:column`）。宽终端（宽度 ≥ 100）下 `Ctrl+P`、`Ctrl+Shift+O`（符号跳转）和 `Shift+F12`（查找引用）自动在右侧展示语法高亮实时预览。单击文件以斜体**只读预览**标签打开（防止浏览时误改，状态栏与面包屑显示只读标识），再次单击该文件或点击其标签/只读徽标后转为可编辑的常驻标签；通过回车、`Ctrl+O` / `Ctrl+P` 打开或拖动标签也会直接进入可编辑状态。
- **新建、重命名、移动/复制与删除**：`Ctrl+N` 紧凑输入框留空回车创建未命名草稿、输入名称创建文件，按 `Tab`（或路径末尾加 `/`）切换创建文件夹；`Ctrl+Shift+N` 或 Explorer 顶部按钮直达 **New Folder**（支持多级目录并自动展开选中）。在 Explorer 选中条目后按 `F2` 重命名（同步更新已打开标签）、`F1 → Explorer: Move / Copy Selected…` 安全移动/复制（`Tab` 切换模式）、`Delete` 或垃圾桶删除（非空目录需确认，保留未保存标签）。
- **工作区替换、自动配对与会话恢复**：`F1 → Search: Replace in Workspace…` 支持字面与正则批量替换，先预览涉及文件与命中数再原子写入并保护未保存缓冲区。括号/引号自动配对（支持选区包裹、跳过闭合符与成对删除）默认开启，可通过 `F1 → Edit: Toggle Auto-Pairs` 或 `"autoPairs": false` 切换；正常退出保存标签、分屏与光标位置并在下次无显式文件参数启动时自动恢复（`--no-session` 或 `"restoreSession": false` 可关闭）。
- **自由调整布局**：拖动侧边栏、面板和对比分割线调整尺寸；拖动文件标签排序，拖到编辑区左/右边缘即刻分屏。

## 后台守护进程

在 macOS 和 Linux 上，从终端打开本地项目时，SunBook 默认启动或附着到后台守护进程。离开编辑器后，守护进程可以保留打开的标签、未保存草稿、终端进程、LSP 和插件。

- **优雅驻留与完整退出**：按 `Ctrl+Q` 打开 **Exit SunBook**，提供三项选择：
  1. **Keep in background**（默认）：断开当前终端并返回 Shell，后台持续保留全部工作区状态。
  2. **Quit completely**：执行未保存文件检查、保存会话并彻底停止该项目的守护进程。
  3. **Cancel**：留在编辑器中。
- **意外断线不丢现场**：直接关闭终端窗口或 SSH 会话中断时自动转入后台，不会终止正在编辑的草稿或终端任务。
- **智能重连、跨终端接管与子目录定位**：再次在同目录执行 `sunbook` 直接重连；若从父项目守护进程下的子目录启动 `sunbook`，自动附着到最近的父级守护进程并在 Explorer 中展开、高亮并滚动定位到该子目录；若另一终端已连接同一项目，新终端会无缝接管并干净断开旧客户端。
- **CLI 与命令面板管理**：支持 `sunbook --list-daemons`、`sunbook --kill-daemon [dir]`、`sunbook --kill-all-daemons`。有未保存修改时，停止命令默认拒绝操作。加上 `--force` 会丢弃这些修改。使用自定义配置启动的守护进程可通过相同的 `--config` 路径管理。编辑器内也可通过 `F1` 执行 **Session: Detach to Background**、**Session: Quit Completely (Stop Daemon)** 与 **Session: Manage Background Daemons…**。

## Remote-SSH 远程开发

本机装有 OpenSSH 时，可通过活动栏 **Remote**（`Ctrl+Shift+R`）、状态栏 `><` 徽标、`F1 → Remote-SSH: Connect to Host…` 或命令行连接 Linux 和 macOS 主机。

```sh
sunbook ssh://devbox/srv/app
sunbook --remote ssh://alice@example.org:2222/home/alice/app
```

第一条命令使用 `~/.ssh/config` 中的 `devbox` 别名。

- **自动部署与版本隔离**：连接时自动探测远端 OS/架构（`linux`/`darwin` × `amd64`/`arm64`），在远端 `~/.sunbook-server/bin/<build-id>/sunbook` 安装或复用同版本无头守护进程；默认策略 `auto` 优先复用远端二进制，缺失时尝试在远端下载并校验 SHA-256。下载失败时尝试从本机准备并上传匹配的二进制，例如使用 `ssh.localServerBinary`、已缓存的版本、同平台的当前程序或本地下载。开发构建也可在本机有源码和 Go 工具链时交叉编译。
- **原生 OpenSSH 与 TUI 鉴权弹窗**：直接调用本机 `ssh` 与 `~/.ssh/config`（兼容 `Include`、`ProxyJump`、`IdentityFile`、`ControlMaster`），密码、私钥口令与首次连接主机指纹确认均通过 `SSH_ASKPASS` 在 SunBook 模态框内安全完成。
- **本地编辑与远端工具**：界面渲染、键盘编辑、语法高亮、主题/字体排版、剪贴板与沙箱插件均在本地运行；文件系统、目录树、工作区搜索/替换、Git、LSP 与内置 PTY 终端通过多路复用 SSH 通道运行在远端守护进程中，支持心跳保活、断线自动重连以及按远程工作区隔离的会话恢复与工作区信任。连接失败时，可从 `F1 → Remote-SSH: Show Connection Log` 查看日志，或在 **Server Download Strategy…** 中更改部署方式。

## 常用快捷键

| 快捷键 | 操作 |
| --- | --- |
| `F1` / `Ctrl+Shift+P` | 命令面板（全部命令） |
| `Ctrl+P` / `Ctrl+O` | 快速打开 / 打开文件或文件夹 |
| `Ctrl+N` / `Ctrl+Shift+N` / `Ctrl+W` | 新建文件（`Tab` 切文件夹） / 新建文件夹 / 关闭标签 |
| `Ctrl+S` / `Ctrl+Shift+S` | 保存 / 另存为 |
| `Ctrl+Z` / `Ctrl+Y` | 撤销 / 重做 |
| `Ctrl+F` / `Ctrl+H` | 文件内查找 / 替换 |
| `F3` / `Shift+F3` | 下一个 / 上一个匹配（`Ctrl+F` 查找框内用 `Enter` / `Shift+Enter`） |
| `Ctrl+Shift+E` / `Ctrl+Shift+F` / `Ctrl+Shift+G` | Explorer / Search / Source Control (Git) |
| `Ctrl+Shift+X` / `Ctrl+Shift+R` | Plugins / Remote-SSH Explorer |
| `Ctrl+B` / `Ctrl+J` | 显示或隐藏侧边栏 / 底部（右侧）面板 |
| `Ctrl+\` | 切换编辑器分屏 |
| `Ctrl+K`，再 `Ctrl+O` | 聚焦另一编辑器 |
| `Ctrl+K`，再 `Ctrl+T` | 选择颜色主题（实时预览） |
| `Ctrl+K`，再 `Ctrl+F` | 选择字体展示风格（实时预览） |
| `Ctrl+K`，再 `Z` | 切换专注模式（Zen Mode） |
| `Ctrl+D` / `Alt+单击` | 选择下一个匹配 / 添加光标 |
| `F4` / `F6` | 终端焦点 / 循环切换区域焦点 |
| `Alt+]` / `Alt+[` | 编辑器跳转到下一个 / 上一个 Git 变更块 |
| `Alt+Z` | 切换软换行（Word Wrap） |
| `Ctrl+Shift+[` / `Ctrl+Shift+]` | 折叠/展开当前代码块 / 全部展开 |
| `F12` / `Shift+F12` | 转到定义 / 查找引用 |
| `Alt+H` / `Alt+Shift+H` | Markdown 悬浮卡片 / 函数参数签名提示 |
| `Alt+.` / `Ctrl+Shift+O` / `Ctrl+T` | LSP 快速修复（Code Actions） / 文件符号跳转 / 工作区符号跳转 |
| `Alt+Left` / `Alt+Right` | 跳转历史后退 / 前进（Jump Back / Forward） |
| `Alt+Shift+Right` / `Alt+Shift+Left` | Tree-sitter 语义选区扩展 / 收缩 |
| `Alt+Shift+F` | 格式化文档 |
| `Ctrl+Q` | 退出弹窗：后台驻留（Keep in background） / 完整退出 / 取消 |

终端可能截获部分组合键，可使用 `F1` 查找对应命令或在 `config.json` 中自定义快捷键。内置终端聚焦时，`Ctrl+C` 等按键直接发送给子进程；`F1`、`F4`、`F6`、`Ctrl+J` 和侧边栏快捷键仍由编辑器处理。

## 主题

提供 **18 套深浅主题**（12 套深色 + 6 套浅色）：

- **深色主题**：SunBook、Tokyo Night、Dracula、Nord、Gruvbox Dark、Catppuccin Mocha、One Dark、Monokai、Rosé Pine、Solarized Dark、GitHub Dark、Evergarden
- **浅色主题**：GitHub Light、Catppuccin Latte、Tokyo Night Day、Gruvbox Light、Rosé Pine Dawn、Solarized Light

另外提供 **Auto** 与 **Terminal Default**：Auto 通过 OSC 10/11 读取终端默认前/背景色并自动匹配深浅高亮（不支持查询时回退 `COLORFGBG`）；Terminal Default 不填充界面背景，保留宿主终端背景或透明效果，文字与高亮复用终端默认色与 ANSI 调色板（子终端程序主动设置的颜色仍保留）。

通过左下角 **⚙ Settings → Theme…**、`F1 → Preferences: Color Theme…` 或 `Ctrl+K Ctrl+T` 打开主题选择器，支持按名称、深浅模式（`dark` / `light`）和配色关键词过滤；宽终端右侧实时预览当前高亮主题的调色板、标签/侧栏、语法高亮与 Git 差异（`Ctrl+↑/↓` 或滚轮可滚动预览），选中即时生效并保存。

![六套代表主题的界面预览（内置共 18 套深浅主题）](docs/images/themes.png)

### 字体展示（Font Display）

通过 **⚙ Settings → Font Display…**、`F1 → Preferences: Font Display…` 或 `Ctrl+K Ctrl+F` 切换 6 套终端排版与字形展示预设，并在宽终端右侧实时对比标签/面包屑、SGR 字体属性、代码高亮（含连字与中文注释）、Markdown 阅读样式与波浪下划线：

| 预设 | 配置值 | 视觉风格 |
| --- | --- | --- |
| **Standard** | `default` | 均衡默认，沿用主题高亮字重与斜体预览标签 |
| **Editorial Italic** | `editorial` | 文艺斜体：斜体暗色注释、斜体关键字、粗体函数与粗斜体类型 |
| **Crisp Upright** | `crisp` | 清爽直体：全局零斜体，粗体关键字/类型，点状下划线预览标签 |
| **Quiet Minimal** | `minimal` | 极简降噪：代码与界面均无粗斜体修饰，暗色注释与行号 |
| **High Contrast** | `contrast` | 高对比强调：粗体控制流与函数、点状下划线类型、双下划线 Markdown 标题与下划线活动标签 |
| **Soft Reading** | `reading` | 柔和阅读：淡化标点符号，突出清晰斜体注释、粗体定义与文档排版 |

### 自适应图标

文件图标（`fileIcons`）与按钮/侧栏图标（`activityIcons`）默认采用 **`auto` 终端自适应模式**，避免未安装 Nerd Font 时出现乱码方框：

- 内置 Nerd Font 符号的终端（Ghostty、WezTerm、Warp、Rio）自动启用 **Nerd Font**；
- macOS / Windows 常规终端自动使用纯净宽 2 **Expressive** 文件图标 + 标准 **Unicode** 按钮图标；
- SSH 或通用 Linux 终端自动回退为 **Classic** + **Unicode**；极简控制台/非 UTF-8 环境自动使用 **Classic** + **ASCII**。

所有列表的文件与语义目录（`.git`、`src`/`internal`、`docs`、`tests`、`.config`、`scripts`、`plugins`、`node_modules` 等）均使用固定等宽对齐列并区分折叠/展开状态。可在 Settings 中打开 **File Icons…** / **Button & Sidebar Icons…** 进行**左右分栏实时预览与字形自检**，或通过环境变量 `SUNBOOK_ICONS=nerd|expressive|unicode|classic|ascii` 临时覆盖，用 `sunbook --doctor` 查看生效详情。

## Git 对比

点击 Git 侧边栏中的文件即可查看只读双栏对比：暂存修改比较 **HEAD → Index**，未暂存修改比较 **Index → Worktree**。两个版本分别进行语法高亮，保留红绿增删底色，并对配对修改行进行词级行内差异高亮。

编辑区行号旁实时显示当前缓冲区相对 HEAD/Index 的 Git 边栏标记（绿 `▎` 新增、蓝 `▎` 修改、红 `▁` 删除），可通过 `Alt+]` / `Alt+[` 在变更块间跳转；`F1 → Git: Toggle Inline Blame` 可在光标行尾切换轻量 Inline Git Blame（作者、相对时间与提交摘要）。Explorer 文件树右侧复用 Git 状态显示彩色 `M`/`U`/`A`/`D`/`C` 徽标，并在折叠父目录聚合变更指示点。

![浅色主题下的 Git 对比与代码高亮](docs/images/git-comparison.png)

- **暂存、提交与分组**：变更列表中 `s` / `u` 暂存或取消暂存，`c` 编写多行提交信息（支持自动换行、`Ctrl+J` 换行、`Enter` 提交，按钮显示暂存数量，失败保留草稿）；Changes、Untracked 等分组可鼠标或键盘折叠/展开。
- **对比视图与 Hunk 操作**：按 `o` 打开工作文件，`n` / `p` 跳转变更，`s` 暂存或取消暂存当前变更块（Hunk），`r` 确认丢弃工作区当前变更块，`Ctrl+W` 关闭对比。
- **Git Log、Stash 与分支**：Git Log 在每次提交下显示修改文件数并可展开为目录树，点击文件直接对比父提交，`d` 查看完整补丁，刷新保留展开与滚动位置。通过 `F1 → Git: Manage Stashes…` 管理 Stash；点击分支名称或 `F1 → Git: Manage Branches…` 创建、切换、重命名、安全删除已合并分支、合并或中止合并（网络 `push`/`pull`/`fetch` 可在内置终端执行）。

## 内置终端

按 `F4` 打开或切换终端焦点，`Ctrl+J` 或 `×` 隐藏面板并保持全部会话后台运行；支持底部/右侧停靠与**面板最大化/还原**：

- **完整现代终端协议**：真实 Unix PTY，支持 Kitty / `modifyOtherKeys` 修饰键（`Ctrl+←/→`、`Shift+Enter`、`Ctrl+Delete` 等）、Dim/删除线/波浪下划线、OSC 8 超链接、光标形状同步，以及自动同步当前主题前/背景色（OSC 10/11）。
- **原生选区、Select 复制模式、历史查找与代码跳转**：终端内原生支持鼠标拖选/双击选词/三击选行、`Ctrl+Shift+C/V` 与右键复制粘贴，并自动接收子程序 OSC 52 剪贴板写入（含后台守护进程与 Remote-SSH）。当 `pi`、`opencode`、`vim`、`tmux` 等全屏 TUI / AI Agent 开启鼠标报告时，除可靠转发跨边界拖拽与滚轮事件外，顶栏会自动显示 **Select** 按钮（或按 `Ctrl+Shift+C` / `F1 → Terminal: Toggle Select / Copy Mode`）进入面板内 **Select Mode**，支持直接鼠标拖选/双击/三击（滚轮仍可滚动全屏输出）以及键盘方向键/`hjkl`/`Space`/`v`/`V`/`Ctrl+A` 选区，`Enter`/`y`/右键/**Copy** 一键复制并退出，`Esc`/`q` 取消；也支持 `F1 → Terminal: Copy Visible Output` 一键复制当前可见输出。提供可拖动滚动条与 `Shift+PgUp/PgDn/Home/End` 历史翻页（阅读历史时自动锚定当前行并提示回到底部）；右上角浮动 **Find** 支持实时搜索屏幕与滚动历史；`Alt+Click` 或 `Ctrl+Click` 输出中的 `file:line:col` 直接跳转到编辑器对应位置。部分网页终端（如阿里云 Workbench）不支持 OSC 52，复制无法直接写入浏览器剪贴板：按 `Alt+M` 可在当前窗口进入**内容框选区复制模式**（状态栏显示可点击的 `COPY MODE` 与 `SHEET`，严格限定在编辑器代码区、终端内容区、Markdown/插件预览区、Git Diff 左右代码区与 Problems 内容框内拖选/双击/三击并松开自动复制，选区高亮绝不越出内容框边界，同时保留侧边栏、标签页、工具栏、滚动条、分隔线等所有其他 TUI 元素正常可点击，按 `Alt+M` 或 `Esc` 退出）；针对不支持 OSC 52 的网页终端，SunBook 内置**无边框原生复制画布（Native Copy Sheet）**：在任意界面按 `Alt+C`（或在 Copy Mode 下按 `n` / 点击状态栏 `SHEET`），SunBook 会临时隐藏所有边栏/行号/分屏线并暂时关闭鼠标上报（不改写已保存的 `mouseCapture` 配置），全屏从第 0 列纯净渲染选区或最近复制内容供浏览器原生拖选复制（`↑/↓/PgUp/PgDn` 滚动、`w` 切换折行、`Esc`/`Enter`/`q` 关闭并退出 Copy Mode、`Backspace`/`b` 返回 Copy Mode 继续选区）；高频使用网页终端可在 **Settings → Copy Mode Native Sheet…**（`config.json` 中 `"copyModeNativeSheet"`）设为 **`unconfirmed`**（推荐，无本地剪贴板且未获终端 DA1 确认 OSC 52 时在 `Alt+M` 拖选后自动弹出）或 **`always`**（每次 `Alt+M` 复制自动弹出，默认 **`off`**）。若仍需交由宿主终端原生拖选整个界面，可在 **Settings → Mouse Capture**（或按 `Alt+Shift+M`，配置项 `"mouseCapture": false`）关闭全局鼠标捕获，状态栏显示 `MOUSE OFF`，再按 `Alt+Shift+M` 恢复，该全局配置会在所有运行中的 SunBook 窗口、后台守护进程（含重连）以及直接编辑 `config.json` 后自动全程序同步生效。
- **多会话与 AI Agent 友好**：顶栏下拉列表展示实时标题、识别出的 AI Agent 徽标、工作目录及后台响铃/活动提醒，支持列表内 `d` 关闭、`F2` 重命名、`n` 新建；进程退出后保留输出并支持按 `Enter`/`r` 原地重启。可在 `config.json` 中配置 `terminalScrollback`（`500`–`100000`，默认 `10000`）与 `shellArgs`。

## 插件

点击左侧拼图图标或按 `Ctrl+Shift+X` 打开重设计后的 **Plugins** 侧边栏（支持语义健康摘要、`/` 实时过滤、单键操作 `x`/`1-9`/`e`/`c`/`R`/`l`/`d` 与顶栏 `Plugins (N)` 快捷运行入口）：

- **两栏式 Plugin Store 与一键安全更新**：点击 **Store…** 或 `F1 → Plugins: Browse Store…` 浏览托管于 GitHub 的插件商店，支持 `All` / `Avail` / `Inst` / `Upd` 分类标签与右侧详情预览；GitHub 访问受限时可勾选 **Use gh-proxy for downloads** 加速目录与安装包下载。当商店有更高 SemVer 版本时，可在 `Upd` 列表、预览区 **Update**（`Ctrl+D`）或插件详情一键更新——宿主会先下载并校验 SHA-256 与清单完整性，再停用旧进程并原子替换目录（失败自动回滚、保留 `.plugin-settings.json`），新版本保持禁用直至完成权限重新审核。本地插件可通过 **Local…** 安装。
- **多平台自动识别、沙箱与容错**：插件默认禁用，审核权限后启用；文本修改经过预览确认（多块修改支持按 Hunk 逐块勾选采纳）并可一次撤销。商店与本地运行时均按宿主平台自动识别匹配二进制（含 Windows `.exe` 自动解析、Windows ARM64 → AMD64 回退以及旧版 `python3` 插件自动探测）。外部进程运行时提供超时、30 秒健康检查、重启退避与熔断，macOS 强制启用 Seatbelt 沙箱，Linux 在内核 ≥ 5.13（Landlock LSM，ABI v4+ 含 TCP 限制、ABI v6+ 含 IPC 隔离）启用非特权内核沙箱，Windows 采用 Job Object 进程树隔离与环境/临时目录过滤（无 OS 文件系统沙箱，界面明确标注 `process`），代码或清单变更自动要求重新审核；声明式 LSP 插件（`"runtime": "declarative"`）直接由宿主在受信任工作区托管外部语言服务器。

### 官方插件

官方原生 Go 插件源码位于仓库 `plugins/`（依赖零第三方库的 `sdk/go`，编译为 macOS / Linux / Windows 独立二进制并通过 Plugin Store 按系统自动识别安装），同时保留 `examples/` Python 3.9+ 参考实现：

| 插件 | 核心能力 | 所需权限 |
| --- | --- | --- |
| [Send to Terminal](examples/send-to-terminal) | 将选中代码、`@file:L1-L2` 行号引用或整文件一键发送到内置终端，或通过 Bracketed Paste 安全写入正在运行的 AI Agent（Claude Code、Codex、Gemini CLI、OpenCode、Aider、Goose 等）输入框；启用后在编辑器右上角 **Find** 旁显示 **Send** 快捷按钮 | `document.read`、`terminal.write` |
| [System Monitor](examples/system-monitor) | 借助 `statusbar.v1` 在底部状态栏常驻显示实时 CPU、内存与磁盘占用率（含窄屏折叠与告警色），点击状态栏项即可在右侧打开只读 Markdown 监控仪表盘（总览进度条、每核 CPU、内存细分、挂载卷与自动刷新） | 零权限（`[]`） |
| [Markdown Tools](examples/markdown-tools) | Markdown 格式化与原文件右侧实时阅读/源码分屏预览（左侧继续编辑、不新增标签），以及目录更新、待办进度与多选区任务切换 | `document.read`、`document.edit` |
| [AI Explain](examples/ai-explain) | 整文件或选区 AI 解释，在源码右侧显示独立只读分屏并自动后台轮询结果；支持本机模型与云端 OpenAI 兼容接口，在插件详情 **Configure…** 中配置服务、模型、密钥与连接/Prompt 测试 | `document.read`、`network` |
| [Text Tools](examples/text-tools) | 统计字数与选区大写转换（支持多选区、中文与 Emoji），修改经过预览确认并可一次撤销 | `document.read`、`document.edit` |

插件存放在当前配置文件旁的 `plugins/<id>/`（含自定义 `--config`）。协议规范（API v1、`terminal.write.v1`、`toolbar.editor.v1`、`statusbar.v1`、`settings.v1`）、Python SDK、清单 Schema 与发布校验见 [插件开发规范](docs/plugins.md)。开发自检：

```sh
go run ./cmd/sunbook --check-plugin examples/text-tools
```

## 内置搜索

工作区搜索优先使用系统 `rg`（ripgrep），未安装时自动使用随 SunBook 编译的零依赖 Go 搜索引擎。两种引擎均支持智能大小写、整词、正则、逗号分隔的包含 / 排除路径过滤，以及最多 2,000 条流式结果和取消搜索。内置引擎跳过隐藏文件、符号链接和二进制文件，读取工作区及子目录的 `.gitignore`、`.ignore`、`.rgignore`（不读取工作区外的全局忽略配置），正则采用 Go RE2 语法。工作区搜索与替换针对磁盘文件，`Ctrl+F` 查找当前编辑缓冲区（含未保存修改）。

## 配置与可选依赖

运行 `sunbook --doctor` 查看配置路径：macOS 默认位于 `~/Library/Application Support/SunBook/config.json`；Linux 默认位于 `$XDG_CONFIG_HOME/SunBook/config.json`（未设置时为 `~/.config/SunBook/config.json`）；Windows 默认位于 `%AppData%\SunBook\config.json`。

配置按字段与默认值合并，完整模板见 [config.example.json](config.example.json)：

```json
{
  "theme": { "name": "nord" },
  "activityIcons": "auto",
  "fileIcons": "auto",
  "fontDisplay": "default",
  "wordWrap": "off",
  "tabSize": 4,
  "insertSpaces": true,
  "autoPairs": true,
  "restoreSession": true,
  "mouseCapture": true,
  "compactUI": true,
  "terminalScrollback": 10000,
  "keybindings": { "f8": "language.format" }
}
```

- **主题、外观与鼠标捕获**：`theme.name` 支持深色 `sunbook`、`tokyo-night`、`dracula`、`nord`、`gruvbox-dark`、`catppuccin-mocha`、`one-dark`、`monokai`、`rose-pine`、`solarized-dark`、`github-dark`、`evergarden`，浅色 `github-light`、`catppuccin-latte`、`tokyo-night-day`、`gruvbox-light`、`rose-pine-dawn`、`solarized-light`，以及 `auto`、`terminal-default`，也可覆盖 `background`、`foreground`、`accent`、`syntax`；`fileIcons` 支持 `auto`/`nerd`/`expressive`/`classic`；`activityIcons` 支持 `auto`/`nerd`/`unicode`/`ascii`；`fontDisplay` 支持 `default`/`editorial`/`crisp`/`minimal`/`contrast`/`reading`；`compactUI`（默认 `true`，可在 **Settings → Compact UI** 切换）控制顶栏按钮（如 Split/Find/Help）、面板标签（Problems/Terminal/Bottom）是否仅显示图标，以及自动简略展示过长的终端会话名称；`mouseCapture`（默认 `true`）控制整个 SunBook 程序的鼠标捕获，并通过 `config.json` 与守护进程通知实时同步到所有运行中的 SunBook 实例及重连会话。
- **快捷键、终端与 Remote-SSH**：快捷键设为空字符串可禁用，组合顺序为 `ctrl+alt+shift+key`，多段快捷键用空格分隔；终端支持 `shell`、`shellArgs`、`terminalScrollback`（`500`–`100000`）；`ssh` 段支持 `binary`、`serverDownload`（`auto`/`local`/`remote`/`off`）、`useControlMaster`、`useGHProxy`、`localServerBinary`、`connectTimeoutSec`、`serverIdleTimeoutSec` 及按主机覆盖配置。

| 可选工具 | 用途 |
| --- | --- |
| `git` | Source Control、Git Log、边栏变更标记与双栏对比 |
| `ssh` | Remote-SSH 远程开发连接与自动部署 |
| `rg`（ripgrep，可选） | 加速工作区全文搜索与文件索引；未安装时自动使用内置 Go 引擎 |
| `gopls` | Go 语言服务 |
| `pyright-langserver` | Python 语言服务 |
| `typescript-language-server`、TypeScript | JS/TS 语言服务 |
| `ruff` | Python 格式化 |
| `pbcopy` / `pbpaste`、`wl-copy` / `wl-paste` 或 `xclip` | macOS / Wayland / X11 系统剪贴板（Windows 使用原生 Win32 剪贴板 API；远程环境自动支持 OSC 52 回退） |

安装命令、LSP 配置与各面板详细操作见 [User Guide (English)](docs/usage.md)。可选工具缺失时基础编辑依然可用，内置终端在 Unix 默认使用 `$SHELL` 或 `/bin/sh`，在 Windows 默认依次检测 `pwsh.exe`、`powershell.exe`、`%COMSPEC%` 或 `cmd.exe`。

## 开发、CI 与发布

```sh
make build                  # 构建本机程序
make build-windows          # 交叉构建 Windows x86-64 (sunbook.exe，含 PE VersionInfo)
make check                  # 竞态测试（go test -race ./...）与 go vet
make smoke                  # Python SDK、后台守护进程、官方插件与真实 PTY 冒烟测试
python3 scripts/package_release.py --version 0.6.1 --os darwin --arch arm64
python3 scripts/package_release.py --version 0.6.1 --os windows --arch amd64
python3 scripts/verify_release.py dist/*.tar.gz dist/*.zip
```

[CI](https://github.com/Sunmedalia/SunBook/actions/workflows/ci.yml) 在 Linux、macOS 和 Windows 上检查格式、依赖、测试、vet、原生插件握手与单文件安装包解压验证（Linux/macOS 含 `-race` 竞态与真实 PTY 冒烟测试）。推送 `vX.Y.Z` 标签会自动执行完整检查、打包 macOS/Linux/Windows 五个平台产物、校验压缩包内容、生成 `SHA256SUMS` 并发布 [Release](https://github.com/Sunmedalia/SunBook/releases)（自动读取 `docs/releases/<tag>.md` 作为发布说明）。

版本历史见 [CHANGELOG.md](CHANGELOG.md)，项目结构与集成测试见 [User Guide](docs/usage.md#development-and-verification)。

**支持范围与边界**：支持 macOS、Linux 与 Windows（x86-64，推荐 Windows 10 1809+ / Windows 11 搭配 Windows Terminal；Windows 默认前台独立模式，暂不支持项目后台守护进程与 OS 级文件系统沙箱）；暂不支持 DAP 调试与 Vim 模式。二进制及非 UTF-8 文件会拒绝打开；纯 Go Tree-sitter 增量语法高亮覆盖 11 种语言（最大 16 MiB），其余语言回退 Chroma（超过 2 MiB 关闭语法高亮，基础编辑仍可用）。
