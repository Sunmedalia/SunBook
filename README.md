# SunBook

[![CI](https://github.com/Sunmedalia/SunBook/actions/workflows/ci.yml/badge.svg)](https://github.com/Sunmedalia/SunBook/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Sunmedalia/SunBook)](https://github.com/Sunmedalia/SunBook/releases/latest)
![Go](https://img.shields.io/badge/Go-1.26.2%2B-00ADD8?logo=go&logoColor=white)
![Platforms](https://img.shields.io/badge/platforms-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey)

SunBook 是用纯 Go（零 CGO）编写的现代终端代码编辑器与 AI Agent 工作台，单二进制开箱即用，覆盖 **macOS / Linux / Windows**。它将高性能编辑引擎、**原生 ACP AI Agent 集成与多文件 Diff 审阅流**、**Multi-LSP 与 IDE 级辅助体验**、**Remote-SSH 远程开发与端口转发**、**项目后台守护进程**、**真实 PTY/ConPTY 多会话终端** 以及 **安全沙箱插件生态** 融为一体。

界面使用英文，原生支持鼠标与键盘操作，以及中文、Emoji 和组合字符的字素级编辑。

![SunBook 工作区：Explorer、文件标签和代码高亮](docs/images/workbench.png)

[核心能力](#核心能力) · [安装与更新](#安装) · [快速上手](#快速上手) · [ACP Agent 与多文件审阅](#acp-agent-与多文件-diff-审阅) · [现代编辑与 Multi-LSP](#现代编辑与-multi-lsp) · [后台守护进程](#后台守护进程) · [Remote-SSH 与端口转发](#remote-ssh-远程开发) · [Git 工作流](#git-对比与工作流) · [内置终端](#内置终端) · [插件与商店](#插件与商店) · [主题与排版](#主题排版与图标) · [快捷键](#常用快捷键) · [配置](#配置与可选依赖) · [User Guide (EN)](docs/usage.md)

---

## 核心能力

| 领域 | 亮点能力 |
| --- | --- |
| **ADE 模式与多路复用** | 一键在经典 **IDE** 与 **ADE（Agentic Development Environment）** 工作台间无损切换（`Alt+Shift+A` / `Ctrl+K A` / 顶栏 `[ IDE \| ✦ ADE ]` / `--ade` 启动参数）；支持 **多路异构 Agent 并发执行（Execution Mux）**、**Focused / Split / 2×2 Grid 多路分屏视口（`Alt+1..6`、`Alt+Shift+S`、`Ctrl+K M`）**、跨路统一权限审批中心（`Ctrl+K P`）、**Git Worktree 强隔离并行 Lane**、多路 **Broadcast** 对比、`Sessions & Lanes` 侧栏以及零状态重复的右侧 **Context Stage（Review / Code / Terminal / Overview）** |
| **原生 AI Agent 与审阅** | 内置纯 Go **Native Coding Agent & Harness**（支持 Anthropic / OpenAI / Gemini / DeepSeek / Ollama、多模式、流式思考链、分类工具卡片、分栏历史会话、5 标签配置中心、多作用域 **Skills**、完整 **MCP Tools/Resources/Prompts**、检查点回滚、Hooks 与 `--agent-run`/`--acp-serve`）以及 **ACP v1** 客户端（`Ctrl+Shift+A`，支持 Claude Code / Gemini CLI / Codex / OpenCode / Goose 预设、上下文芯片、`@`/`/` 注入与独立 FIFO 权限审批浮层 `Ctrl+K P`）；**多文件 Diff 审阅流**（`Ctrl+K R`）集中审阅 Agent 与 Git 改动，支持逐块/逐文件 Accept/Reject/Undo、就地编辑（`i`）与冲突解决 |
| **现代编辑与视口增强** | AVL Piece Tree + 纯 Go 增量 Tree-sitter（11 种语言，最大 16 MiB）+ `.editorconfig`；非阻塞右上角浮动查找/替换（`Ctrl+F`/`Ctrl+H`、正则实时预览、多光标全选 `Alt+Enter`）、**Tree-sitter Sticky Scroll**、**滚动条 Overview Ruler**、软换行（`Alt+Z`）、代码折叠、多光标、嵌套分屏、自动配对与会话恢复 |
| **Multi-LSP 与工具链** | 支持 **LSP 3.17 Snippets Tabstop**（占位符、镜像多光标、`${1|a,b|}` 选择器）、**Multi-LSP** 单文件多服务聚合、**6 层分层工具解析**与隔离式托管安装器、声明式外部格式化（`formatters`）、视口 Inlay Hints、`$/progress` 状态栏进度、符号高亮（`documentHighlight`）、实现/类型定义跳转（`Ctrl+K I`/`Ctrl+K T`） |
| **Remote-SSH 远程开发** | 复用本机 OpenSSH 与 `~/.ssh/config` 自动部署同版本服务端；本地流畅渲染、远端执行文件/搜索/Git/LSP/ACP/PTY；支持事件驱动 **Remote File Watcher**（`watch.v1`）与 **通用 TCP 端口转发 / 远端端口自动探测**（`FORWARDED PORTS` / `DETECTED PORTS`） |
| **后台守护进程** | macOS/Linux 默认按项目目录后台驻留：`Ctrl+Q` 可选 **Keep in background** 保留标签、未保存草稿、运行中终端、活跃 ACP 会话、端口转发、LSP 与插件；再次运行 `sunbook` 自动重连或跨终端无缝接管，子目录启动自动展开高亮定位 |
| **Git 对比与工作流** | 实时边栏变更标记（`▎`/`▁`）、变更块跳转（`Alt+]`/`Alt+[`）、Inline Blame；双栏语法高亮对比 + 词级行内差异 + Hunk 级暂存/丢弃（`s`/`r`）；内置分支、Stash 与可展开目录树的 Git Log |
| **内置终端与网页复制** | 真实 PTY（Unix PTY / Windows ConPTY）、Kitty/`modifyOtherKeys`、主题色同步、多会话与 AI Agent 识别、浮动输出搜索、`file:line` 点击跳转；提供 **Select Mode**、有界 **Content Copy Mode**（`Alt+M`）与面向无 OSC 52 网页终端的无边框 **Native Copy Sheet**（`Alt+C`） |
| **安全沙箱插件与商店** | 两栏式 GitHub 插件商店（按 OS/架构自动识别零依赖原生 Go 二进制，覆盖 macOS / Linux / Windows，支持 `gh-proxy` 与 SemVer 一键安全更新）；支持 macOS Seatbelt / Linux Landlock / Windows Job Object 隔离，内置 6 款官方插件与 3 款声明式 LSP 插件 |
| **文件浏览与搜索** | Explorer 支持路径过滤、语义目录与自适应图标、Git 状态徽标、重命名（`F2`）/移动/复制/安全删除与 **Trust & Edit / Read-Only** 工作区信任；`Ctrl+P` 宽屏实时预览；工作区搜索优先 `rg`、内置零依赖 Go RE2 自动兜底，支持带预览确认的批量替换 |
| **设置、主题、排版与保存** | 全窗格 **Settings 工作区标签页**（`⚙ Settings ×`，6 大分类、42 项配置就地编辑、跨分类实时搜索、`• Modified` 过滤与 `Split JSON`/`Reload`/`Doctor` 快捷操作）；18 套深浅主题（含 Auto / Terminal Default）、6 套 Font Display 排版预设与 `auto` 自适应图标，均支持宽屏分栏实时预览；保留 UTF-8 BOM、LF/CRLF 与原始权限，原子保存并检测磁盘冲突 |

本版新增功能和升级说明见 [v0.6.7 发布说明](docs/releases/v0.6.7.md) 与 [CHANGELOG.md](CHANGELOG.md)。

---

## 安装

### 下载 Release

在 [Releases](https://github.com/Sunmedalia/SunBook/releases/latest) 下载对应平台的压缩包，**无需安装 Go**。每个压缩包内仅有根目录下的 `sunbook`（Windows 为 `sunbook.exe`）单个可执行文件。

| 平台 | v0.6.7 安装包 |
| --- | --- |
| macOS · Apple Silicon | `sunbook_0.6.7_darwin_arm64.tar.gz` |
| macOS · Intel | `sunbook_0.6.7_darwin_amd64.tar.gz` |
| Linux · x86-64 | `sunbook_0.6.7_linux_amd64.tar.gz` |
| Linux · ARM64 | `sunbook_0.6.7_linux_arm64.tar.gz` |
| Windows · x86-64 | `sunbook_0.6.7_windows_amd64.zip` |

**macOS / Linux**（以 Apple Silicon 为例；Linux 用 `sha256sum` 校验）：

```sh
curl -fLO https://github.com/Sunmedalia/SunBook/releases/download/v0.6.7/sunbook_0.6.7_darwin_arm64.tar.gz
curl -fLO https://github.com/Sunmedalia/SunBook/releases/download/v0.6.7/SHA256SUMS
shasum -a 256 --check --ignore-missing SHA256SUMS

tar -xzf sunbook_0.6.7_darwin_arm64.tar.gz
mkdir -p "$HOME/.local/bin"
install -m 755 sunbook "$HOME/.local/bin/sunbook"
"$HOME/.local/bin/sunbook" --version
```

**Windows**（推荐 Windows 10 1809+ / Windows 11 搭配 **Windows Terminal**）：

```powershell
Invoke-WebRequest -Uri https://github.com/Sunmedalia/SunBook/releases/download/v0.6.7/sunbook_0.6.7_windows_amd64.zip -OutFile sunbook_0.6.7_windows_amd64.zip
Invoke-WebRequest -Uri https://github.com/Sunmedalia/SunBook/releases/download/v0.6.7/SHA256SUMS -OutFile SHA256SUMS
(Get-FileHash sunbook_0.6.7_windows_amd64.zip -Algorithm SHA256).Hash.ToLower()
Select-String "sunbook_0.6.7_windows_amd64.zip" SHA256SUMS

Expand-Archive -Path sunbook_0.6.7_windows_amd64.zip -DestinationPath "$HOME\bin" -Force
& "$HOME\bin\sunbook.exe" --version
& "$HOME\bin\sunbook.exe" .
```

### 在线更新（GitHub Releases）

安装后可在 TUI 内（**⚙ Settings → Check for Updates…** / `F1 → SunBook: Check for Updates…`）或命令行一键安全升级（校验可信 `SHA256SUMS`/Ed25519 签名、单二进制与 `--version` 自检，并在文件锁内原子替换；支持 `gh-proxy.com` 兜底，更新后仅停止空闲旧版守护进程）：

```sh
sunbook --check-update                    # 检查最新 GitHub Release
sunbook --check-update --gh-proxy         # 经 gh-proxy.com 辅助检查
sunbook --update                          # 校验并原子更新当前二进制（Windows 崩溃可恢复替换）
sunbook --update --stop-daemons           # 更新后安全停止空闲的旧版后台守护进程
```

### 从源码构建

需要 **Go 1.26.2 或更新版本**：

```sh
git clone https://github.com/Sunmedalia/SunBook.git
cd SunBook
make build
./sunbook .
```

也可以在仓库根目录执行 `go install ./cmd/sunbook`。

---

## 快速上手

```sh
sunbook .                                       # 打开当前工作区（macOS/Linux 默认启用项目守护进程）
sunbook --ade .                                 # 以 ADE（Agentic Development Environment）多路工作台模式启动
sunbook --ide .                                 # 强制以经典 IDE 模式启动（覆盖 workspaceMode 配置）
sunbook path/to/main.go                         # 打开文件，以其父目录作为工作区
sunbook --remote ssh://user@host/path/to/repo    # 通过 SSH 连接远程主机（自动部署 server）
sunbook ssh://devbox/srv/app                    # 快捷 URI 形式（读取 ~/.ssh/config 别名）
sunbook --list-daemons                          # 查看运行中的后台守护进程（含终端/端口/ACP/审阅状态）
sunbook --kill-daemon .                         # 停止当前项目守护进程（有未保存修改时拒绝）
sunbook --no-daemon .                           # 直接在前台运行，不启用后台守护进程
sunbook --no-session .                          # 独立前台会话，不恢复/覆盖工作区会话或复用守护进程
sunbook --config config.json .                  # 使用指定配置文件启动
sunbook --doctor                                # 检查工具链、LSP、ACP Agent、插件沙箱与终端图标能力
sunbook --agent-run "explain main.go"           # 使用内置 Native Agent 无头执行单轮任务
sunbook --acp-serve                             # 将内置 Native Agent 作为标准 ACP v1 stdio 服务端运行
```

建议使用支持 UTF-8、真彩色和鼠标事件的终端。左下角 **⚙ Settings** 以全窗格标签页打开 42 项配置管理面板（支持 6 大分类、`/` 搜索与就地修改），右上角 **Help** 随时查看快捷键，`F1` 打开包含所有操作的命令面板。

- **工作区信任与只读保护**：点击顶部 **Open** 或按 `Ctrl+O` 打开文件/文件夹（`Ctrl+Enter` / `Alt+Enter` 切换目录）。打开未信任目录时弹出 **Trust & Edit** / **Open Read-Only** 确认：只读模式禁止写盘、自动启动 Git/LSP/ACP/格式化与写回插件，状态栏优先显示可点击 `READ-ONLY` 徽标随时升级信任。可通过 `F1 → Workspace: Manage Trusted Folders…` 管理。
- **快速打开与只读预览标签**：`Ctrl+P` 模糊查找文件（支持 `file:line:column`），宽终端（≥ 100 列）下 `Ctrl+P`、`Ctrl+Shift+O` 和 `Shift+F12` 自动在右侧展示语法高亮实时预览。Explorer 单击以斜体**只读预览**标签打开，再次点击或按回车转为可编辑常驻标签。
- **文件管理与工作区替换**：`Ctrl+N` 创建文件（`Tab` 或末尾 `/` 切文件夹）、`Ctrl+Shift+N` 新建多级目录、`F2` 重命名（同步更新已打开标签）、`F1 → Explorer: Move / Copy Selected…` 安全移动/复制、`Delete` 安全删除；`F1 → Search: Replace in Workspace…` 支持字面/正则批量替换并先预览确认。
- **自由布局与会话恢复**：拖动侧边栏/面板/对比分割线调整尺寸，拖动标签排序或拖至编辑区边缘分屏；`Ctrl+K \` / `Ctrl+K -` 支持任意嵌套分屏；正常退出自动保存并恢复标签、分屏与光标位置。

---

## ACP Agent 与多文件 Diff 审阅

SunBook 原生实现 **ACP（Agent Client Protocol）v1** 客户端与聚合式 **多文件 Agent Diff 审阅流**，统一承接原生 ACP Agent、内置终端内运行的外部 CLI Agent（Claude Code、Codex、Gemini CLI、OpenCode、Goose 等）以及工作区 Git 改动。

### ADE 模式与多路复用（`Alt+Shift+A` / `Ctrl+K A`）

SunBook 提供 **ADE（Agentic Development Environment）** Agent 优先工作台模式，并与经典 IDE 模式共享同一套运行时状态——一键切换时运行中的 Agent 轮次、未保存编辑缓冲、终端 PTY、MCP 连接与权限审批队列全部无损保留：

- **一键切换与启动参数**：点击顶栏 `[ IDE | ✦ ADE ]`、状态栏模式徽标，或按 `Alt+Shift+A` / `Ctrl+K A` 无损往返；命令行支持 `sunbook --ade` / `sunbook --ide`（并在附着后台守护进程时透传模式），配置文件支持 `"workspaceMode": "ide" | "ade" | "last"`。
- **多路并发执行与多视口分屏（`adeMux`）**：
  - 同时运行多路同构或异构 Agent Lane（Native + Claude Code / Codex / Gemini 等外部 ACP），后台静默续跑并在后台守护进程中受保护（`sunbook --list-daemons` 展示 `[ADE]` 与活跃/运行中 Lane 数）；
  - 支持 **Focused（单路聚焦）** ↔ **Split（左右/上下 2 路）** ↔ **Grid（最多 4 路 2×2）** 布局切换（`Alt+Shift+S`），`Alt+1`–`Alt+6` 秒切 Lane、`Ctrl+K M` 单路临时最大化、拖拽分割线调比与多路独立 Content Copy Mode；
  - 跨路统一权限审批浮层（`Ctrl+K P`）醒目标注来源 Lane / Worktree，审批后精准回投目标会话。
- **Git Worktree 强隔离与多路广播**：
  - **Shared Lane**（`+ New`）秒开共享工作区并内置跨路同文件写冲突护栏；
  - **Worktree Lane**（`F1 → ADE: New Worktree Agent Lane…` / `+Wt`）自动在 `.worktrees/ade-<slug>` 创建独立分支、独立 Review 基线与绑定目录的终端，配套 `F1 → ADE: Manage Worktree Lanes…` 支持合并（Merge / Squash）、在 IDE 打开与脏工作树 fail-closed 安全清理；
  - **Broadcast**（`F1 → ADE: Broadcast Prompt to Multiple Lanes…` / `Cast`）可将同一 Prompt 并发下发至勾选的多路 Lane 并自动展开分屏对照。
- **`Sessions & Lanes` 侧栏与右侧 Context Stage 复用**：
  - ADE 活动栏置顶 `Sessions` 侧栏，上半区实时管理所有 **ACTIVE LANES**（切路、`s` 加入分屏、`x` 关闭），下半区检索并 Resume / Fork / Rename / Delete 历史会话（`o` 在新 Lane 打开）；
  - 右侧 **Context Stage** 原生复用 **Review**（支持 `Current Lane` / `All Lanes` 过滤）、**Code**（完整多窗格编辑器/LSP）、**Terminal**（PTY 终端）与 **Overview**（多路总览与 Plan/Checkpoints/MCP 面板），支持 Follow / `📌 Pin` 锁定。

### 内置 Native Coding Agent 与原生 ACP 客户端（`Ctrl+Shift+A`）

- **内置纯 Go Native Agent 与 Harness（`sunbook-native`）**：零外部 Agent CLI 依赖即可开箱即用，内置 Anthropic / OpenAI / Gemini / DeepSeek / Ollama 多 Provider 流式客户端，支持 `code` / `plan` / `ask` / `review` 模式、流式自动折叠思考链、分类工具卡片与完整输出检查器、Tree-sitter RepoMap、上下文自动/手动压缩、分栏 **Session History**（检索、预览、Resume / Fork / Rename / Delete 与 JSONL 无损回放）、文件/分支检查点回滚（`F1 → Agent: Rewind to Checkpoint…`）、多作用域 **Skills**（`.sunbook/skills` / `.agents/skills` / `.claude/skills` / 用户目录、`load_skill`、`/skill`、`@skill:`）、完整 **MCP**（Tools + Resources + Prompts、工作区 `.sunbook/mcp.json` / `.mcp.json` 热重载与按来源/目标绑定的 `0600` 凭据隔离）及生命周期 Hooks；通过 5 标签 **Agent Control Center**（`F1 → Agent: Configure Native Agent…`）集中配置并将密钥独立保存在 `0600` 权限的 `.agent-secrets.json` 中，同时提供无头 CLI（`--agent-run`、`--agent-trust-workspace-mcp`）与标准 ACP v1 服务端（`--acp-serve`）。
- **内置外部 ACP 预设与自动探测**：按 `Ctrl+Shift+A`、点击左侧活动栏 **Agent** 图标或运行 `F1 → ACP: Toggle Agent Panel` 打开右侧可拖宽 Agent 面板；内置 `claude`、`gemini`、`codex`、`opencode`、`goose` 预设，支持在 `config.json` 的 `"agents"` 段自定义命令、参数与环境变量，运行 `sunbook --doctor` 可检测本地与远端可用 Agent。
- **透明上下文注入**：输入框上方实时显示可点击 **Context Chips**（当前文件、多光标选区、当前文件诊断），输入 `@` 补全附加工作区文件 / `@selection` / `@diagnostics`，行首输入 `/` 调用 Agent 声明的 Slash Commands，支持 `Ctrl+J` 多行输入、流式 Markdown / 思考块 / 可折叠工具卡片（`Tab`/`Shift+Tab` 切换）与 `Esc` 取消当前轮次。
- **严格工作区信任与路径安全**：ACP 仅允许在受信任工作区启动，撤销信任或切换工作区时立即终止进程组并清理待审批队列；客户端托管的 `fs/read_text_file` 与 `fs/write_text_file` 经规范化符号链接路径牢笼严格限制在工作区根内，禁止写 `.git/` 元数据并按 `sensitiveFilePolicy`（`"confirm"` / `"block"` / `"allow"`）拦截 `.env*`、`*.pem`、`*.key`、`id_rsa*` 等敏感文件，写入使用条件并发校验避免覆盖并发磁盘修改。
- **独立权限审批浮层（`Ctrl+K P`）**：入站 `session/request_permission` 请求以 FIFO 队列展示在独立高优先级浮层中（含词级 diff 预览，不覆盖当前打开的模态框）；支持 `y` 单次允许、`a` 会话/工作区始终允许、`n` 拒绝、`Esc` 最小化至状态栏并用 `Ctrl+K P` 重开（超时可配置 `permissionTimeoutSec`，默认 600 秒）。
- **Remote-SSH 与后台守护进程支持**：Remote-SSH 下通过复用通道 `acp.open` / `acp.stderr` 在远端直接运行 Agent 进程，界面渲染、缓冲读取与权限弹窗保持在本地，断线重连后支持 `session/load` 恢复会话；后台守护进程分离后持续运行活跃 ACP 轮次并在空闲关闭与在线更新时自动保护。

### 多文件 Agent Diff 审阅流（`Ctrl+K R`）

- **多源聚合视图**：自动汇聚 ACP 写入（`fs/write_text_file` 与结构化 `tool_call` diff）、终端外部 Agent 的 `fsnotify` / 远端文件监听改动与 Git 工作区变更；状态栏实时显示待审阅文件与行数徽标，点击或按 `Ctrl+K R`（`F1 → Agent Review: Open Multi-File Diff Review`）集中审阅。
- **逐块 / 逐文件审阅与安全回退**：
  - `n` / `p`（`Alt+↓` / `Alt+↑`）跨文件跳转 Hunk，`]` / `[` 切换文件，`v` 切换 **Unified 内联** 与 **Side-by-Side 并排** 视图，`e`（或点击折叠间隔）展开隐藏上下文。
  - `y` / `Enter` 接受当前 Hunk、`a` 接受当前文件、`A` 全部接受，`u` 撤销接受（包含已自动折叠的最后一个 Hunk）；`r` 拒绝当前 Hunk、`x` 拒绝当前文件、`X` 全部拒绝（回退直接作用于真实文档缓冲，保留 `Ctrl+Z` 撤销栈，并核对磁盘原始字节哈希与存在状态，缺少可靠基线的非 Git 或未跟踪文件自动 fail-closed 禁止误删）。
  - `b` 循环切换审阅基线（**Agent Turn** ↔ **Git HEAD** ↔ **Git INDEX**），支持 `F1 → Agent Review: Snapshot Pre-Edit Baseline` 手动锁定编辑前基线。
- **就地编辑与冲突解决**：在审阅视图中按 `i`（或点击代码行）即可直接就地编辑真实缓冲区（防抖重算 Hunk、支持自动配对、`Ctrl+Z`/`Ctrl+Y`、`Ctrl+C`/`X`/`V` 与 `Ctrl+S`，`Esc` 退出编辑），按 `o` 原样晋升为编辑器标签不丢未保存编辑与撤销栈；当打开的脏缓冲区与外部 Agent 磁盘写入冲突时绝不静默覆盖，显示冲突横幅供选择 `[l]` Load Disk、`[m]` Keep Mine 或 `[c]` 并排对比。

---

## 现代编辑与 Multi-LSP

- **核心编辑引擎**：AVL Piece Tree + `MarkSet` 区间锚点 + 纯 Go 增量 Tree-sitter（覆盖 Go、Python、JS/TS/TSX、Rust、C/C++、JSON、YAML、TOML 等 11 种语言，最大 16 MiB），内置纯 Go `.editorconfig` 解析与保存前空白/换行规范化。
- **非阻塞浮动查找与替换（`Ctrl+F` / `Ctrl+H`）**：编辑区右上角智能避让浮层，支持大小写（`Alt+C`）、整词（`Alt+W`）、正则（`Alt+R` 含实时校验）、选区内查找（`Alt+L`）、`Alt+Enter` 一键全选所有匹配为多光标（自动展开折叠）、大文件（> 256 KiB）异步快照搜索、行内虚拟替换预览（支持 `$0`/`$1`/`\n`/`\t`）以及原子 Replace All（`Alt+A` / `Ctrl+Alt+Enter`）。
- **Tree-sitter Sticky Scroll 与 Overview Ruler**：
  - **Sticky Scroll**：在编辑区顶部固定展示当前光标所在函数/类/方法等外层语义作用域（支持 11 种 Tree-sitter 语言、点击跳回定义、`reveal()` 顶部余量补偿，可在 **Settings → Sticky Scroll…** 开关及设置 1–8 最大行数）。
  - **Scrollbar Overview Ruler**：直接合成渲染在现有 1 列滚动条上，直观呈现错误/警告诊断、查找匹配、多光标、LSP 符号高亮与 Git 变更块位置，支持悬停提示（可在 **Settings → Scrollbar Overview Ruler** 开关）。
- **LSP 3.17 Snippets 与高感知 LSP 体验**：
  - 完整支持 LSP 3.17 Snippet Tabstops（`$1`、`${1:default}`、多光标镜像同步、嵌套占位符、`${1|a,b,c|}` 交互式选项弹窗与标准变量），`Tab` / `Shift+Tab` 跳转、`Esc` 退出。
  - 支持延迟 `completionItem/resolve` 自动补全导入（单步 Undo 合并）、视口防抖 **Inlay Hints**、状态栏 `$/progress` 索引进度动画、光标停留 150ms 自动 **Document Highlight**、转到实现（`Ctrl+K I`）与类型定义（`Ctrl+K T`）、Markdown 悬浮卡片（`Alt+H`）、参数签名（`Alt+Shift+H`）、快速修复（`Alt+.`）与行内虚拟诊断。
- **Multi-LSP、6 层工具链解析与外部格式化**：
  - 支持同一文件绑定多个语言服务器（如 Python 同时运行 `pyright` + `ruff`），支持按 `extensions`/`fileNames`/`priority`/`disabledCapabilities` 路由、分区诊断与多服务扇出聚合。
  - 统一 **6 层工具解析**（显式配置 → 项目 `.venv`/`node_modules/.bin` → `extraPaths` → 进程/附着客户端 `$PATH` → SunBook 托管目录 → 登录 Shell 与 `uv`/`pyenv`/`conda`/`mise`/`nvm`/`pnpm`/`go`/`cargo`/Homebrew/Scoop/Mason 常见目录），并在 **F1 → Tools: Manage Language Servers & Tools…** 提供隔离式一键安装器（支持本地与 Remote-SSH）。
  - 支持声明式外部格式化管线（`formatters` / `formatByLanguage`），兼容本地与 Remote-SSH 可取消格式化（`format.external` / `format.cancel`）。

---

## 后台守护进程

在 macOS 和 Linux 上，打开本地项目时默认启动或附着到按项目目录隔离的后台守护进程，离开终端后持续保留全部编辑现场：

- **优雅驻留与完整退出**：按 `Ctrl+Q` 打开 **Exit SunBook**，可选 **Keep in background**（默认，断开终端但后台保留标签、未保存草稿、终端、ACP 轮次、端口转发、LSP 与插件）、**Quit completely**（未保存检查后彻底停止）或 **Cancel**；意外关闭终端或 SSH 断线时自动转入后台。
- **智能重连、接管与子目录定位**：同目录再次运行 `sunbook` 自动重连或跨终端无缝接管；从子目录启动自动附着到最近父项目守护进程并在 Explorer 中展开高亮定位该子目录。
- **CLI 与面板管理**：支持 `sunbook --list-daemons`、`sunbook --kill-daemon [dir]`、`sunbook --kill-all-daemons`（有未保存修改时拒绝，`--force` 强制），以及 `F1 → Session: Manage Background Daemons…`。空闲关闭与自更新重启会自动保护活跃终端、未保存草稿、运行中 ACP 会话与转发端口。

---

## Remote-SSH 远程开发

本机装有 OpenSSH 时，可通过活动栏 **Remote**（`Ctrl+Shift+R`）、状态栏 `><` 徽标、`F1 → Remote-SSH: Connect to Host…` 或命令行连接远程 Linux / macOS 主机：

```sh
sunbook ssh://devbox/srv/app
sunbook --remote ssh://alice@example.org:2222/home/alice/app
```

- **自动部署与原生 OpenSSH 鉴权**：自动探测远端 OS/架构（`linux`/`darwin` × `amd64`/`arm64`），在远端 `~/.sunbook-server/bin/<build-id>/sunbook` 安装或复用同版本无头服务端（默认 `auto` 策略支持远端下载 + SHA-256 校验与本机上传兜底）；原生复用 `~/.ssh/config`（`Include`、`ProxyJump`、`IdentityFile`、`ControlMaster`），密码、私钥口令与主机指纹均通过 `SSH_ASKPASS` 在 TUI 弹窗内安全完成（Windows 客户端亦完整支持远端 POSIX 路径语义）。
- **事件驱动远端文件监听（Remote Watcher）**：经 `watch.v1` 能力协商在远端运行事件驱动文件监听与限流折叠，断线重连后自动恢复订阅并将健康态轮询降频至 30s（后台 60s），驱动编辑器重载、Git/文件树刷新、LSP 与 Agent 审阅。
- **通用 TCP 端口转发与自动探测**：基于复用通道 `net.dial`（支持半关闭与即时释放，即使 SSH 禁用 `AllowTcpForwarding` 亦可工作），本地严格绑定 `127.0.0.1`、冲突自动回退、重连保持端口并按主机持久化（`ssh.hosts.<host>.forwardedPorts`）；内置 Linux `/proc/net/tcp{,6}` 与 macOS `lsof` 远端监听端口探测（`ssh.autoForwardPorts`: `"off" | "notify" | "auto"`），在 Remote 侧栏（`FORWARDED PORTS` / `DETECTED PORTS`）与状态栏 `Ports` 徽标集中管理。
- **本地编辑 + 远端全套开发工具**：界面渲染、语法高亮、主题排版、剪贴板与沙箱插件运行在本地；文件系统、搜索/替换、Git、Multi-LSP、外部格式化、托管工具安装、ACP Agent 与 PTY 终端全部运行在远端，支持按主机隔离插件配置与远端系统监控。

---

## Git 对比与工作流

点击 Git 侧边栏（`Ctrl+Shift+G`）中的文件即可查看只读双栏对比（暂存比较 **HEAD → Index**，未暂存比较 **Index → Worktree**），双侧语法高亮并带词级行内差异高亮。

编辑区行号旁实时显示 Git 边栏标记（绿 `▎` 新增、蓝 `▎` 修改、红 `▁` 删除），`Alt+]` / `Alt+[` 跳转变更块，`F1 → Git: Toggle Inline Blame` 切换行尾 Blame；Explorer 文件树显示彩色 `M`/`U`/`A`/`D`/`C` 徽标与折叠父目录汇总点。

![浅色主题下的 Git 对比与代码高亮](docs/images/git-comparison.png)

- **暂存与提交**：变更列表 `s` / `u` 暂存或取消暂存，`c` 编写多行提交信息（`Ctrl+J` 换行、`Enter` 提交，失败保留草稿）；支持分组折叠。
- **对比与 Hunk 操作**：`o` 打开工作文件，`n` / `p` 跳转变更，`s` 暂存/取消暂存当前 Hunk，`r` 确认丢弃工作区当前 Hunk，`Ctrl+W` 关闭对比。
- **Git Log、Stash 与分支**：Git Log 显示修改文件数并可展开为目录树点击对比父提交，`d` 查看完整补丁；通过 `F1 → Git: Manage Stashes…` 与 `F1 → Git: Manage Branches…` 管理 Stash 与分支。

---

## 内置终端

按 `F4` 打开或切换终端焦点，`Ctrl+J` 隐藏面板并保持所有会话后台运行，支持底部/右侧停靠与面板最大化：

- **跨平台真实 PTY 与现代协议**：支持 Unix PTY 与纯 Go **Windows ConPTY**（异步无阻塞关闭与进程树清理），支持 Kitty / `modifyOtherKeys` 修饰键、Dim/删除线/波浪下划线、OSC 8 超链接、光标形状与 OSC 10/11 主题色同步。
- **多会话、查找与代码跳转**：顶栏下拉列表展示实时标题、识别出的 AI Agent 徽标、工作目录及后台响铃提醒（支持 `d` 关闭、`F2` 重命名、`n` 新建、退出后 `Enter`/`r` 原地重启）；支持滚动条历史锚定、右上角浮动 **Find** 历史搜索以及 `Alt+Click` / `Ctrl+Click` 跳转 `file:line:col`。
- **原生选区与子 TUI Select Mode**：常规终端输出支持原生鼠标拖选/双击/三击、`Ctrl+Shift+C/V`、右键复制粘贴与 OSC 52（含 `tmux`/`screen` DCS 透传与守护进程隔离）。当 `vim`/`tmux`/AI Agent 等全屏子 TUI 开启鼠标上报时，顶栏自动显示 **Select**（或按 `Ctrl+Shift+C`）进入面板内 **Select Mode** 支持鼠标与键盘选区复制。
- **网页终端复制增强（`Alt+M` / `Alt+C` / `Alt+Shift+M`）**：
  - **有界内容复制模式（`Alt+M`）**：严格限定在编辑器、终端、预览、Git Diff 或 Problems 内容框内拖选/双击/三击自动复制，同时保留侧边栏/标签/按钮正常可点击。
  - **无边框原生复制画布（Native Copy Sheet，`Alt+C` 或 Copy Mode 下按 `n`）**：针对屏蔽 OSC 52 的网页 SSH 终端（如阿里云 Workbench），临时隐藏边栏行号并关闭鼠标上报，从第 0 列纯净渲染选区或最近复制内容供浏览器原生拖选复制（支持 **Settings → Copy Mode Native Sheet…** 设为 `unconfirmed` 自动弹出）。
  - **全局鼠标开关（`Alt+Shift+M`）**：临时关闭/恢复整程序鼠标捕获（跨运行中实例与守护进程实时同步）。

---

## 插件与商店

按 `Ctrl+Shift+X` 打开 **Plugins** 侧边栏（支持健康摘要、`/` 实时过滤与单键快捷操作）：

- **两栏式 Plugin Store 与一键安全更新**：点击 **Store…** 或 `F1 → Plugins: Browse Store…` 浏览官方插件商店（`All` / `Avail` / `Inst` / `Upd`，支持 `gh-proxy` 加速）。商店按当前 `GOOS/GOARCH` 自动匹配零依赖原生 Go 二进制（覆盖 macOS / Linux / Windows，Windows ARM64 自动回退 AMD64，无需 Python），支持 SemVer 一键安全更新（SHA-256 校验、原子替换、失败回滚、保留 `.plugin-settings.json` 并重新审核权限）。
- **多层安全沙箱**：插件默认禁用，经权限审核后启用；文本修改经 Hunk 预览确认并可一次撤销；macOS 强制 Seatbelt、Linux（≥ 5.13）启用 Landlock LSM、Windows 采用 Job Object 进程树与环境隔离（界面明确标注 `process` 边界）；代码或清单变动自动要求重新审核。

### 官方插件

官方原生 Go 插件源码位于 `plugins/`（基于零第三方库 [sdk/go](sdk/go)），同时在 `examples/` 保留 Python 3.9+ 参考实现；商店另提供 3 款声明式 LSP 插件（[Rust](plugins/lsp-rust) / [C/C++](plugins/lsp-clangd) / [Java](plugins/lsp-java)）：

| 插件 | 核心能力 | 所需权限 |
| --- | --- | --- |
| [AI Complete](plugins/ai-complete) | 行内幽灵文本代码补全（自动识别 FIM / Chat，支持本地 Ollama 与云端 OpenAI 兼容接口及可选 SSH 内网代理） | `completion.inline`、`network` |
| [AI Explain](plugins/ai-explain) | 整文件或选区 AI 解释，在源码右侧显示独立只读分屏并自动后台轮询，支持连接与 Prompt 测试 | `document.read`、`network` |
| [Send to Terminal](plugins/send-to-terminal) | 将选区、`@file:L1-L2` 引用或整文件一键发送到内置终端或运行中 AI Agent（按 `posix`/`powershell`/`cmd` 自动转义，右上角提供 **Send** 快捷按钮） | `document.read`、`terminal.write` |
| [System Monitor](plugins/system-monitor) | 状态栏常驻 CPU/内存/磁盘监控（兼容本地与 Remote-SSH），点击弹出右下角 Popover 仪表盘（含每核 CPU 与 Top 3 进程） | 零权限（远程监控需 `system.metrics`） |
| [Markdown Tools](plugins/markdown-tools) | Markdown 格式化、右侧实时阅读/源码分屏预览（支持双向同步滚动）、目录更新与待办切换 | `document.read`、`document.edit` |
| [Text Tools](plugins/text-tools) | 统计字数与选区大写转换（支持多选区、中文与 Emoji），修改经预览确认并可一次撤销 | `document.read`、`document.edit` |

插件开发规范（API v1、`terminal.write.v1`、`popover.v1`、`statusbar.v1`、`settings.v1` 等）见 [插件开发文档](docs/plugins.md)。本地自检：

```sh
go run ./cmd/sunbook --check-plugin examples/text-tools
```

---

## 内置搜索

工作区搜索（`Ctrl+Shift+F`）优先使用系统 `rg`（ripgrep），未安装时自动回退至随 SunBook 编译的零依赖 Go RE2 引擎。两种引擎均支持智能大小写、整词、正则、包含/排除路径过滤、`.gitignore`/`.ignore`/`.rgignore` 规则、最多 2,000 条流式结果与即时取消，并配合带预览确认的 **Replace in Workspace** 原子批量替换。

---

## 主题、排版与图标

内置 **18 套深浅主题**（12 深色 + 6 浅色）以及 **Auto**（经 OSC 10/11 自动匹配终端明暗）与 **Terminal Default**（保留终端背景或透明效果）：

- **深色**：SunBook、Tokyo Night、Dracula、Nord、Gruvbox Dark、Catppuccin Mocha、One Dark、Monokai、Rosé Pine、Solarized Dark、GitHub Dark、Evergarden
- **浅色**：GitHub Light、Catppuccin Latte、Tokyo Night Day、Gruvbox Light、Rosé Pine Dawn、Solarized Light

通过 `Ctrl+K Ctrl+T` 打开主题选择器、`Ctrl+K Ctrl+F` 切换 **6 套 Font Display 排版预设**（`default` / `editorial` / `crisp` / `minimal` / `contrast` / `reading`），或在 Settings 中选择 **File Icons / Button & Sidebar Icons**（默认 `auto` 按 Ghostty/WezTerm/Warp/Rio、macOS/Windows 终端、SSH/Linux 与 ASCII 控制台自动适配，支持 `SUNBOOK_ICONS` 环境变量覆盖），全部支持宽终端右侧实时预览。

![六套代表主题的界面预览（内置共 18 套深浅主题）](docs/images/themes.png)

---

## 常用快捷键

### 文件、视图与面板

| 快捷键 | 操作 |
| --- | --- |
| `F1` / `Ctrl+Shift+P` | 命令面板（全部命令） |
| `Ctrl+P` / `Ctrl+O` | 快速打开（宽屏实时预览） / 打开文件或文件夹 |
| `Ctrl+N` / `Ctrl+Shift+N` / `Ctrl+W` | 新建文件（`Tab` 切文件夹） / 新建文件夹 / 关闭标签 |
| `Ctrl+S` / `Ctrl+Shift+S` | 保存 / 另存为 |
| `Ctrl+Shift+E` / `F` / `G` / `X` / `R` | Explorer / Search / Source Control / Plugins / Remote-SSH |
| `Ctrl+B` / `Ctrl+J` / `F4` / `F6` | 侧边栏 / 底部面板 / 终端焦点 / 循环切换焦点 |
| `Ctrl+\` / `Ctrl+K \` / `Ctrl+K -` | 切换分屏 / 向右拆分 / 向下拆分（`Ctrl+K` + 方向键/M/W 管理分屏） |
| `Ctrl+K Ctrl+T` / `Ctrl+K Ctrl+F` / `Ctrl+K Z` | 选择主题 / 选择字体展示 / Zen 专注模式 |
| `Ctrl+Q` | 退出弹窗：后台驻留 / 完整退出 / 取消 |

### 编辑、查找与 Snippets

| 快捷键 | 操作 |
| --- | --- |
| `Ctrl+Z` / `Ctrl+Y` | 撤销 / 重做 |
| `Ctrl+F` / `Ctrl+H` | 浮动文件内查找 / 查找与替换（`Enter`/`Shift+Enter` 跳转，`Esc` 关闭） |
| `Alt+C` / `W` / `R` / `L`（查找框内） | 切换区分大小写 / 整词 / 正则 / 选区内查找 |
| `Alt+Enter` / `Alt+A`（查找框内） | 全选所有匹配为多光标 / 原子替换全部（支持 `$1`/`$0`/`\n`） |
| `Ctrl+D` / `Alt+单击` | 选择下一个匹配 / 添加光标 |
| `Tab` / `Shift+Tab`（Snippet 内） | 跳转下一个 / 上一个 LSP Snippet Tabstop（`Esc` 退出） |
| `Alt+Z` / `Ctrl+Shift+[` / `Ctrl+Shift+]` | 软换行 / 折叠当前块 / 全部展开 |
| `Alt+Shift+Right` / `Alt+Shift+Left` | Tree-sitter 语义选区扩展 / 收缩 |

### ACP AI Agent、多文件审阅、LSP 与 Git

| 快捷键 | 操作 |
| --- | --- |
| `Alt+Shift+A` / `Ctrl+K A` | 一键无损切换 IDE ↔ ADE（Agentic Development Environment）模式 |
| `Alt+1`–`Alt+6` / `Alt+Shift+S` / `Ctrl+K M` | ADE 切换第 1–6 路 Lane / 切换 Focused·Split·Grid 分屏 / 单路 Zoom |
| `Ctrl+K 1`–`4` | ADE 右侧 Stage 切换 Review / Code / Terminal / Overview |
| `Ctrl+Shift+A` / `Ctrl+K P` | 打开或切换 ACP Agent 面板 / 展开待处理的权限审批浮层 |
| `Ctrl+K R` | 打开多文件 Agent Diff 审阅视图（`n`/`p` 跳块，`y`/`r` 接受/拒绝，`u` 撤销，`i` 就地编辑，`b` 切基线，`v` 切分栏） |
| `F12` / `Shift+F12` | 转到定义 / 查找引用 |
| `Ctrl+K I` / `Ctrl+K T` | 转到实现 / 转到类型定义 |
| `Alt+H` / `Alt+Shift+H` / `Alt+.` | Markdown 悬浮卡片 / 函数参数签名 / Code Actions 快速修复 |
| `Ctrl+Shift+O` / `Ctrl+T` / `Alt+Shift+F` | 文件符号跳转 / 工作区符号跳转 / 格式化文档 |
| `Alt+Left` / `Alt+Right` | 跳转历史后退 / 前进 |
| `Alt+]` / `Alt+[` | 编辑器跳转到下一个 / 上一个 Git 变更块 |
| `Alt+M` / `Alt+C` / `Alt+Shift+M` | 有界内容复制模式 / 无边框 Native Copy Sheet / 全局鼠标捕获开关 |

> 终端可能截获部分组合键，随时可用 `F1` 搜索命令或在 `config.json` 中自定义快捷键。内置终端聚焦时，`Ctrl+C` 等按键直接发送给子进程。

---

## 配置与可选依赖

运行 `sunbook --doctor` 查看配置路径（macOS：`~/Library/Application Support/SunBook/config.json`；Linux：`$XDG_CONFIG_HOME/SunBook/config.json`；Windows：`%AppData%\SunBook\config.json`）。配置按字段与默认值合并并支持**全量热重载**，完整模板见 [config.example.json](config.example.json)：

```json
{
  "theme": { "name": "nord" },
  "activityIcons": "auto",
  "fileIcons": "auto",
  "fontDisplay": "default",
  "compactUI": true,
  "autoPairs": true,
  "overviewRuler": true,
  "stickyScroll": true,
  "stickyScrollMaxLines": 4,
  "restoreSession": true,
  "mouseCapture": true,
  "terminalScrollback": 10000,
  "defaultAgent": "claude",
  "agents": {
    "claude": { "command": "claude-code-acp", "sensitiveFilePolicy": "confirm", "permissionTimeoutSec": 600 }
  },
  "agentReview": { "autoSaveOnReject": true, "autoAttachContext": true, "defaultViewMode": "unified" },
  "ssh": { "serverDownload": "auto", "remoteWatcher": true, "autoForwardPorts": "notify" },
  "keybindings": { "f8": "language.format" }
}
```

| 可选工具 | 用途 |
| --- | --- |
| `git` | Source Control、Git Log、边栏变更标记、双栏对比与审阅基线 |
| `ssh` | Remote-SSH 远程开发连接、自动部署与端口转发 |
| `rg`（ripgrep，可选） | 加速工作区搜索与文件索引；未安装时自动回退内置 Go 引擎 |
| `gopls` / `pyright-langserver` / `typescript-language-server` 等 | 语言服务（可在 `F1 → Tools: Manage Language Servers & Tools…` 一键托管安装） |
| `ruff` / `prettier` / `gofmt` 等 | 外部格式化工具（通过 `formatters` / `formatByLanguage` 声明配置） |
| `claude-code-acp` / `gemini` / `codex-acp` 等 | 原生 ACP AI 编程 Agent（可在 `"agents"` 中配置并由 `sunbook --doctor` 探测） |
| `pbcopy` / `wl-copy` / `xclip` | macOS / Wayland / X11 系统剪贴板（Windows 使用原生 Win32 API；远端自动 OSC 52 回退） |

详细配置项、Multi-LSP 与各面板完整说明见 [User Guide (English)](docs/usage.md)。

---

## 开发、CI 与发布

```sh
make build                  # 构建本机程序
make build-windows          # 交叉构建 Windows x86-64 (sunbook.exe，含 PE VersionInfo)
make build-plugins          # 构建当前平台原生 Go 官方插件
make check                  # 竞态测试（go test -race ./...）与 go vet
make smoke                  # Python SDK、后台守护进程、官方插件与真实 PTY 冒烟测试
python3 scripts/package_release.py --version 0.6.7 --os darwin --arch arm64
python3 scripts/package_release.py --version 0.6.7 --os windows --arch amd64
python3 scripts/verify_release.py dist/*.tar.gz dist/*.zip
```

[CI](https://github.com/Sunmedalia/SunBook/actions/workflows/ci.yml) 在 Linux、macOS 和 Windows 上运行格式、依赖、测试、vet、原生插件握手与单文件包校验。推送 `vX.Y.Z` 标签将自动执行完整 CI、打包 5 平台压缩包、生成 `SHA256SUMS` 并读取 `docs/releases/<tag>.md` 发布 [GitHub Release](https://github.com/Sunmedalia/SunBook/releases)。

版本历史见 [CHANGELOG.md](CHANGELOG.md)，性能基准见 [docs/performance.md](docs/performance.md)。

**支持范围与边界**：支持 macOS、Linux 与 Windows（x86-64，推荐 Windows 10 1809+ / Windows 11 搭配 Windows Terminal；Windows 默认前台独立模式，暂不支持项目后台守护进程与 OS 级文件系统沙箱）；暂不支持 DAP 调试与 Vim 模式。二进制及非 UTF-8 文件会拒绝打开；纯 Go Tree-sitter 增量语法高亮覆盖 11 种语言（最大 16 MiB），其余语言回退 Chroma（超过 2 MiB 关闭语法高亮，基础编辑仍可用）。
