# SunBook

[![CI](https://github.com/Sunmedalia/SunBook/actions/workflows/ci.yml/badge.svg)](https://github.com/Sunmedalia/SunBook/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Sunmedalia/SunBook)](https://github.com/Sunmedalia/SunBook/releases/latest)
![Go](https://img.shields.io/badge/Go-1.26.2%2B-00ADD8?logo=go&logoColor=white)
![Platforms](https://img.shields.io/badge/platforms-macOS%20%7C%20Linux-lightgrey)

用 Go 编写的终端文本编辑器。在终端里使用熟悉的活动栏、文件标签、分屏、Git 对比和内置终端，同时支持鼠标与键盘操作。

界面使用英文，支持中文、Emoji 和组合字符编辑。基础编辑无需安装语言服务器。

![SunBook 工作区：Explorer、文件标签和代码高亮](docs/images/workbench.png)

[下载安装](#安装) · [快速上手](#快速上手) · [快捷键](#常用快捷键) · [主题](#主题) · [详细操作手册（English）](docs/usage.md)

## 功能

| 功能 | 使用方式 |
| --- | --- |
| 文件浏览 | Explorer 支持目录展开、文件名/路径过滤、语言图标、Git 状态角标，以及文件/文件夹重命名（`F2`）、移动/复制和安全删除；单击预览，双击固定标签 |
| 编辑与分屏 | 多标签、标签拖动排序、拖到编辑区边缘分屏；支持缩进参考线、Tree-sitter 面包屑与语义扩选、多光标、括号/引号自动配对（可开关）、撤销/重做、Zen 模式和会话自动恢复；内容区提供可点击、拖动的窄滚动条 |
| 搜索与打开 | `Ctrl+P` 模糊查找文件，支持 `file:line:column`；宽屏下 Quick Open、符号跳转和查找引用提供右侧语法高亮实时预览；`Ctrl+O` 浏览目录并编辑路径 |
| 工作区搜索 | 优先使用 ripgrep，无需安装依赖的内置 Go 引擎自动兜底；支持匹配高亮、文件分组、大小写、整词、正则、路径过滤，以及带预览确认的工作区批量替换 |
| Git | 编辑器实时 Git 边栏变更标记（`▎`/`▁`）、变更块跳转、可选行尾 Inline Blame、Explorer 状态徽标；双栏对比支持词级行内差异高亮、Hunk 暂存/丢弃、分支与 Stash 管理，以及可展开目录树的 Git Log |
| 插件 | GitHub 插件商店、在线/本地安装、权限审核、命令扩展、修改预览；独立进程、健康检查、自动重启与熔断 |
| 远程开发（Remote-SSH） | 对标 VS Code Remote-SSH 的前后端分离架构：调用本机 OpenSSH（完整兼容 `~/.ssh/config`、`ProxyJump`、`ControlMaster` 与弹窗鉴权），自动部署 `~/.sunbook-server` 守护进程，本地零延迟渲染编辑、远端提供 FS/搜索/Git/LSP/PTY 终端，支持断线自动重连 |
| 内置终端 | 真实 PTY、Kitty/XTerm 修饰键协议、完整 SGR/光标/主题同步、原生鼠标选区复制、滚动条与历史查找、`file:line` 点击跳转、多会话管理与面板最大化 |
| 语言服务 | Go、Python、JS/TS 的补全、定义、引用、Markdown 悬浮卡片、参数签名提示、行内虚拟诊断、文件/工作区符号跳转、跳转历史、重命名与格式化 |
| 主题与字体展示 | 18 套深浅主题（12 深色 + 6 浅色，另含 Auto / Terminal Default）与 6 套终端字体排版展示风格，均支持宽屏实时预览并自动记住选择 |
| 文件保存 | 保留 UTF-8 BOM、LF/CRLF 和文件权限；原子保存、未保存提醒与磁盘冲突检测 |

v0.4.0 升级 AVL Piece Tree 与纯 Go 增量 Tree-sitter，新增软换行/代码折叠、TUI 视觉抛光（缩进参考线、AST 面包屑、Zen 模式）、Git 边栏/词级对比/Hunk 操作/Stash、LSP 行内诊断/悬浮卡片/工作区导航、Explorer 文件操作/宽屏实时预览/工作区替换/自动配对/会话恢复，以及 Linux Landlock 与 WebAssembly WASI 插件沙箱。完整变更见 [v0.4.0 发布说明](docs/releases/v0.4.0.md)。

## 安装

### 下载 Release

在 [Releases](https://github.com/Sunmedalia/SunBook/releases/latest) 下载对应平台的压缩包，**无需安装 Go**。每个压缩包内仅有根目录下的 `sunbook` 可执行文件；文档、配置示例与插件源码在本仓库中查阅。

| 平台 | v0.4.0 安装包 |
| --- | --- |
| macOS · Apple Silicon | `sunbook_0.4.0_darwin_arm64.tar.gz` |
| macOS · Intel | `sunbook_0.4.0_darwin_amd64.tar.gz` |
| Linux · x86-64 | `sunbook_0.4.0_linux_amd64.tar.gz` |
| Linux · ARM64 | `sunbook_0.4.0_linux_arm64.tar.gz` |

例如在 Apple Silicon Mac 上安装：

```sh
curl -fLO https://github.com/Sunmedalia/SunBook/releases/download/v0.4.0/sunbook_0.4.0_darwin_arm64.tar.gz
curl -fLO https://github.com/Sunmedalia/SunBook/releases/download/v0.4.0/SHA256SUMS
shasum -a 256 --check --ignore-missing SHA256SUMS

tar -xzf sunbook_0.4.0_darwin_arm64.tar.gz
mkdir -p "$HOME/.local/bin"
install -m 755 sunbook "$HOME/.local/bin/sunbook"
"$HOME/.local/bin/sunbook" --version
```

Markdown Tools 和 Text Tools 可通过 **F1 → Plugins: Browse Store…** 在线安装，审核权限后启用；这两个插件需要 Python 3.9+。离线安装可从本仓库取得 `examples/markdown-tools` 或 `examples/text-tools`，再使用 **Plugins: Install Local Plugin…**。

将 `~/.local/bin` 加入 `PATH` 后即可直接运行 `sunbook`。Linux 校验压缩包可使用 `sha256sum --check --ignore-missing SHA256SUMS`。

### 从源码构建

需要 **Go 1.26.2 或更新版本**：

```sh
git clone https://github.com/Sunmedalia/SunBook.git
cd SunBook
make build
./sunbook .
```

也可以在仓库中执行 `go install ./cmd/sunbook`，安装到 Go bin 目录。

## 快速上手

```sh
sunbook .                    # 打开当前工作区
sunbook path/to/main.go       # 打开文件，以其父目录作为工作区
sunbook --doctor             # 检查可选依赖和配置路径
sunbook --no-session .       # 启动时不恢复/覆盖上次工作区会话
sunbook --config config.json .
sunbook --remote ssh://user@host/path/to/repo  # 通过 SSH 连接远程主机（自动部署 server）
sunbook ssh://devbox/srv/app                   # 快捷 URI 形式（读取 ~/.ssh/config 别名）
```

使用支持 UTF-8、真彩色和鼠标事件的终端。图标默认采用 **`auto` 自适应模式**，按终端环境自动选择最合适的图标集（避免未安装 Nerd Font 时出现乱码方框）：内置 Nerd Font 符号的终端（Ghostty、WezTerm、Warp、Rio）自动启用 **Nerd Font**；macOS / Windows 普通终端自动回退为纯净 **Expressive** 文件图标 + 标准 **Unicode** 按键图标；SSH 或通用 Linux 终端自动回退为 **Classic** + **Unicode**；极简控制台/非 UTF-8 环境自动使用 **Classic** + **ASCII**。可通过 `SUNBOOK_ICONS=nerd|expressive|unicode|classic|ascii` 或 `sunbook --doctor` 检查与覆盖；若在 iTerm2 / VS Code 等终端配置了 **Maple Mono NF** 等补丁字体，可在 Settings 中一键切换为 **Nerd Font**。

左下角 **⚙ Settings** 可配置主题、文件图标、按钮/侧栏图标、自动换行与**字体展示（Font Display）**，选择后即时生效并保存。**File Icons…** 与 **Button & Sidebar Icons…** 均在宽终端提供**左右分栏实时预览**与**字形自检条**（高亮即预览、Esc 安全取消）。文件与文件夹图标在所有列表采用**固定等宽对齐列**，并区分 `.git`、`src`/`internal`、`docs`、`tests`、`.config`、`scripts`、`plugins`、`node_modules` 等常见语义目录的折叠/展开态与色彩；功能按键采用双色图标层次与 Nerd Font 防粘连间距保护。

- **打开文件与文件夹（信任与只读保护）**：点击顶部 **Open** 或按 `Ctrl+O` 打开 **Open File / Folder**，不仅可浏览并打开文件，还可点击导航栏 **Open Folder** 按钮、在选中文件夹上按 `Ctrl+Enter`、按 `Alt+Enter`（或在 `Ctrl+L` 路径栏按 `Ctrl+Enter`），以及通过 `F1 → File: Open Folder…` 打开新文件夹作为工作区。打开尚未信任的新文件夹（如新同级目录）时会弹出信任确认，可选择 **Trust & Edit**（信任并进入编辑模式）或 **Open Read-Only**（只读模式安全浏览：禁止编辑/保存/新建/删除/重命名/工作区替换、跳过自动执行 Git 与自动启动 LSP、禁止写回类插件修改；内置终端不会自动启动，手动打开时以当前用户 Shell 权限运行；状态栏始终优先显示可点击的 `READ-ONLY` 徽标以随时升级信任）。一旦信任某文件夹，该文件夹及其所有子文件夹都无需再次信任；打开其他未信任的新文件夹时会再次确认。可通过 `F1 → Workspace: Manage Trusted Folders…` 管理或撤销已信任目录。
- **找文件与实时预览**：点击 Explorer，或按 `Ctrl+P` 搜索路径。宽终端（宽度 ≥ 100）下 `Ctrl+P`、`Ctrl+Shift+O`（符号跳转）和 `Shift+F12`（查找引用）自动显示右侧语法高亮代码预览，窄终端自动回退单栏。单击文件使用斜体预览标签，双击文件或标签将其固定；编辑、保存、拖动时也会自动固定。
- **新建与保存**：点击 **New** 或按 `Ctrl+N`，直接显示一个紧凑输入框：留空按 Enter 创建未命名草稿，输入名称或路径后按 Enter 创建命名文件；在输入框内按 `Tab` 可切换为**新建文件夹**（或在路径末尾加 `/` 直接创建文件夹），也可点击 Explorer 顶部的新建文件夹按钮或按 `Ctrl+Shift+N` 直接打开 **New Folder**（支持创建多级目录，创建后自动展开并选中，便于继续在其中新建文件）。新文件/文件夹使用 Explorer 选中的文件夹，选中文件则使用它的父目录；点击工作区名称可回到根目录。未命名草稿会记住创建目录，保存时只显示一个紧凑的路径输入框，按 Esc 保留草稿；已有文件直接保存。
- **重命名、移动/复制与删除**：在 Explorer 选中文件或文件夹后，按 `F2`（或 `F1 → Explorer: Rename Selected…`）重命名并同步更新已打开标签路径；`F1 → Explorer: Move / Copy Selected…`（输入框内按 `Tab` 切换移动/复制）在工作区内安全移动或复制而不覆盖已有目标；点击垃圾桶或在 Explorer 按 `Delete` 删除选中文件或文件夹（非空文件夹需确认，干净标签自动关闭，未保存的修改保留）。`F1 → File: Delete Current File…` 可删除当前编辑文件。
- **工作区替换、自动配对与会话恢复**：`F1 → Search: Replace in Workspace…`（或 Search 侧边栏替换按钮）支持字面与正则替换，先展示涉及文件与匹配数量预览确认后再原子写入，同步更新干净缓冲区并保护未保存缓冲区。默认开启括号/引号自动配对（支持选区包裹、跳过闭合符与 Backspace 成对删除），可通过 `F1 → Edit: Toggle Auto-Pairs` 或配置 `"autoPairs": false` 切换。正常退出时会在配置目录下保存当前工作区标签、分屏与光标位置，下次无显式文件参数启动同一工作区时自动恢复，可用 `--no-session` 或 `"restoreSession": false` 禁用。
- **调整布局**：拖动侧边栏和面板边界调整尺寸；拖动标签排序，拖到编辑区左/右边缘分屏。
- **使用终端**：`F4` 打开或切换焦点，`Ctrl+J` 或 `×` 隐藏并保留全部会话；支持底部/右侧停靠与**面板最大化/还原**。支持 `Ctrl+←/→`、`Shift+Enter`（Kitty / `modifyOtherKeys`）等完整修饰键协议、Dim/删除线/波浪下划线/OSC 8 超链接与光标形状同步，并自动同步当前主题前/背景色（OSC 10/11）。支持终端内原生鼠标拖选/双击/三击、`Ctrl+Shift+C/V` 与右键复制粘贴、历史滚动条与 `Shift+PgUp/PgDn/Home/End` 翻页（阅读历史时自动锚定当前行）、右上角浮动 **Find** 输出搜索以及 `Alt+Click` 输出中的 `file:line:col` 直接跳转到编辑器。顶栏下拉列表展示动态标题、AI Agent、工作目录与后台响铃/未读提示，支持列表内 `d` 关闭、`F2` 重命名、`n` 新建；进程退出后保留输出并支持按 `Enter`/`r` 原地重启。可在 `config.json` 中可选配置 `terminalScrollback`（默认 `10000`）与 `shellArgs`。
- **查看帮助**：右上角 **Help** 展示当前快捷键；`F1` 打开包含全部操作的命令面板。

## 常用快捷键

| 快捷键 | 操作 |
| --- | --- |
| `F1` / `Ctrl+Shift+P` | 命令面板 |
| `Ctrl+P` / `Ctrl+O` | 快速打开 / 文件浏览器 |
| `Ctrl+N` / `Ctrl+Shift+N` / `Ctrl+W` | 新建文件（`Tab` 切文件夹） / 新建文件夹 / 关闭标签 |
| `Ctrl+S` / `Ctrl+Shift+S` | 保存 / 另存为 |
| `Ctrl+Z` / `Ctrl+Y` | 撤销 / 重做 |
| `Ctrl+F` / `Ctrl+H` | 文件内查找 / 替换 |
| `F3` / `Shift+F3` | 下一个 / 上一个匹配；Ctrl+F 实时查找框内用 Enter / Shift+Enter 跳转 |
| `Ctrl+Shift+E` / `Ctrl+Shift+F` / `Ctrl+Shift+G` | Explorer / Search / Git |
| `Ctrl+Shift+X` / `Ctrl+Shift+R` | Plugins / Remote-SSH Explorer |
| `Ctrl+B` / `Ctrl+J` | 显示或隐藏侧边栏 / 面板 |
| `Ctrl+\` | 切换编辑器分屏 |
| `Ctrl+K`，再 `Ctrl+O` | 聚焦另一编辑器 |
| `Ctrl+K`，再 `Ctrl+T` | 选择主题（编辑器内） |
| `Ctrl+K`，再 `Ctrl+F` | 选择字体展示风格（实时预览） |
| `Ctrl+K`，再 `Z` | 切换专注模式（Zen Mode） |
| `Ctrl+D` / `Alt+单击` | 选择下一个匹配 / 添加光标 |
| `F4` / `F6` | 终端焦点 / 循环切换区域焦点 |
| `Alt+]` / `Alt+[` | 编辑器跳转到下一个 / 上一个 Git 变更块（`Git: Next Change` / `Git: Previous Change`） |
| `Alt+Z` | 切换软换行（Word Wrap） |
| `Ctrl+Shift+[` / `Ctrl+Shift+]` | 折叠/展开当前代码块 / 全部展开 |
| `F12` / `Shift+F12` | 定义 / 引用 |
| `Alt+H` / `Alt+Shift+H` | Markdown 悬浮卡片 / 函数参数签名提示 |
| `Alt+.` / `Ctrl+Shift+O` / `Ctrl+T` | LSP 快速修复（Code Actions） / 文件符号跳转 / 工作区符号跳转 |
| `Alt+Left` / `Alt+Right` | 跳转历史后退 / 前进（Jump Back / Forward） |
| `Alt+Shift+Right` / `Alt+Shift+Left` | Tree-sitter 语义选区扩展 / 收缩（Expand / Shrink Selection） |
| `Alt+Shift+F` | 格式化文档 |
| `Ctrl+Q` | 退出，并检查未保存文件 |

终端可能截获部分组合键，可使用 `F1` 查找对应命令。Shell 聚焦时，`Ctrl+C` 等按键发送给子进程；`F1`、`F4`、`F6` 和侧边栏快捷键仍由编辑器处理。

## 主题

提供 **18 套深浅主题**（12 套深色 + 6 套浅色）：

- **深色主题**：SunBook、Tokyo Night、Dracula、Nord、Gruvbox Dark、Catppuccin Mocha、One Dark、Monokai、Rosé Pine、Solarized Dark、GitHub Dark、Evergarden
- **浅色主题**：GitHub Light、Catppuccin Latte、Tokyo Night Day、Gruvbox Light、Rosé Pine Dawn、Solarized Light

另外提供 **Auto** 和 **Terminal Default**：Auto 读取终端的默认前景、背景色，自动匹配深浅色高亮；终端不支持颜色查询时，优先读取 `COLORFGBG`，否则使用终端默认色。Terminal Default 不填充界面背景，保留宿主终端的背景色或透明效果，文字与高亮也使用终端默认色和 ANSI 调色板。选中行通过反色保持可见，子终端程序主动设置的颜色仍会保留。

通过左下角 **⚙ Settings → Theme…** 选择；Settings 第一项显示当前主题，支持按名称、深浅模式（`dark` / `light`）和配色关键词过滤；宽终端右侧实时预览当前高亮主题的调色板、标签/侧栏界面、代码语法高亮与 Git 差异样式（`Ctrl+↑/↓` 或鼠标滚轮可滚动预览）。界面、代码高亮和 Git 对比同步切换，选择保存到当前配置文件。也可通过 **F1 → Preferences: Color Theme…** 或 `Ctrl+K Ctrl+T` 快速打开。

![六套主题的界面预览](docs/images/themes.png)

### 字体展示（Font Display）

在左下角 **⚙ Settings → Font Display…**（或 `F1 → Preferences: Font Display…`、`Ctrl+K Ctrl+F`）可切换 6 套终端排版与字形展示预设，并在宽终端右侧实时展示标签/面包屑、终端字形属性、代码高亮（含连字与中文注释）、Markdown 阅读样式、图标与波浪下划线效果：

| 预设 | 配置值 | 视觉风格 |
| --- | --- | --- |
| **Standard** | `default` | 均衡默认，沿用主题高亮字重与斜体预览标签 |
| **Editorial Italic** | `editorial` | 文艺斜体：斜体暗色注释、斜体关键字、粗体函数与粗斜体类型 |
| **Crisp Upright** | `crisp` | 清爽直体：全局零斜体，粗体关键字/类型，点状下划线预览标签 |
| **Quiet Minimal** | `minimal` | 极简降噪：代码与界面均无粗斜体修饰，暗色注释与行号 |
| **High Contrast** | `contrast` | 高对比强调：粗体控制流与函数、点状下划线类型、双下划线 Markdown 标题与下划线活动标签 |
| **Soft Reading** | `reading` | 柔和阅读：淡化标点符号，突出清晰斜体注释、粗体定义与文档排版 |

## Git 对比

点击 Git 侧边栏中的文件，查看只读双栏对比：暂存修改比较 **HEAD → Index**，未暂存修改比较 **Index → Worktree**。两个版本分别进行语法高亮，保留红绿增删底色，并对配对修改行进行词级行内差异高亮。

编辑区行号旁实时显示当前缓冲区相对 HEAD/Index 的 Git 边栏标记（绿 `▎` 新增、蓝 `▎` 修改、红 `▁` 删除），可通过 `Alt+]` / `Alt+[` 或命令面板 **Git: Next Change** / **Git: Previous Change** 在变更块间跳转；**F1 → Git: Toggle Inline Blame** 可在光标行尾切换轻量 Inline Git Blame（作者、相对时间与提交摘要）。Explorer 文件树右侧直接复用现有 Git 状态展示彩色 `M`/`U`/`A`/`D`/`C` 徽标，并在折叠父目录上聚合变更指示点。

![浅色主题下的 Git 对比与代码高亮](docs/images/git-comparison.png)

在变更列表使用 `s` / `u` 暂存或取消暂存，`c` 输入提交信息。提交框支持自动换行和多行说明，`Ctrl+J` 换行、Enter 提交；主按钮显示暂存数量，失败后保留草稿。Changes、Untracked 等分组可点击标题收起/展开，键盘可用左右方向键或 Enter 操作，收起后仍显示数量和整组暂存按钮。

Git Log 每次提交下显示修改文件数；单击或 Enter 展开目录树，左右方向键折叠/展开，点击文件查看该提交与父提交的对比，`d` 查看完整提交补丁。合并提交与第一父提交比较，新增或删除文件也能查看。刷新保留展开状态、选中文件和滚动位置，日志边界可拖动调整高度。

在对比视图按 `o` 打开工作文件，`n` / `p` 跳转变更，`s` 暂存或取消暂存当前变更块（Hunk），`r` 确认丢弃工作区当前变更块，`Ctrl+W` 关闭对比。Source Control 菜单及 `F1 → Git: Manage Stashes…` 支持 Stash 暂存、弹出、应用与删除。编辑区、双栏对比和文本详情右侧都提供一列宽的滚动条；可点击轨道跳转或拖动滑块滚动。

Git 操作针对磁盘上已保存的文件；点击 Git 侧栏分支名称、状态栏分支，或使用 `F1 → Git: Manage Branches…` 管理本地与远程分支。支持创建并切换、重命名、安全删除已合并分支、合并及设置上游；切换和合并前可保存所有未保存缓冲区，Git 会保留并检查磁盘上的修改。合并冲突保留在工作区，可继续解决或从 Branches 中确认中止合并。应用内暂不提供网络 push/pull/fetch 或强制删除分支，可在内置终端执行。

## 插件

左侧拼图图标打开 **Plugins**，点击 **Store…** 浏览 GitHub 插件商店、搜索并在线安装；**Local…** 安装本地插件文件夹。也可使用 **F1 → Plugins: Browse Store…**。GitHub 访问受限时，可勾选 **Use gh-proxy for downloads** 加速目录和安装包下载，选择自动保存。插件默认禁用，审核权限后启用；可从插件详情或 F1 命令面板运行命令、禁用、重启和查看健康状态。Settings 中也提供插件入口。

仓库自带 `examples/text-tools`，支持统计字数和大写转换选区；文本修改经过预览确认（多块修改支持按 Hunk 逐块勾选采纳），保留为未保存修改，并可一次撤销。插件支持外部进程与纯 Go `wazero` WebAssembly WASI 运行时（清单 `"runtime": "wasm"`，默认 64 MiB 内存上限、无宿主文件/网络访问且零外部解释器依赖）；外部进程提供超时、30 秒健康检查、重启退避和故障熔断。macOS 要求 Seatbelt 系统沙箱，Linux 在支持 Landlock LSM（内核 ≥ 5.13 / ABI v4+ 含 TCP 限制）的系统上启用非特权内核沙箱，旧内核会明确标注实际保护范围。两端均过滤宿主环境变量并使用独立临时 HOME，插件代码或清单变更需要重新审核。请只启用可信插件。

插件存放在当前配置文件旁的 `plugins/<id>/`，包括自定义 `--config` 的情况。开发规范、API v1 协议、Python SDK、清单 Schema、资源限制和发布验证见 [插件开发规范](docs/plugins.md)。

新增 [Markdown Tools](examples/markdown-tools)：Markdown 格式化、左右分屏阅读/源码预览，以及目录更新、待办进度和任务状态切换。F1 搜索 **Markdown Tools: Format Markdown in Split Preview**，直接在原文件右侧打开实时预览，左侧继续编辑；点击右侧 **Format** 单独应用格式化，**Close** 关闭，不新增标签。支持中文和多选区，修改可一次撤销，无需联网。

新增 [AI Explain](examples/ai-explain)：整文件或选区 AI 解释，在源码右侧显示独立只读分屏，保留原代码内容。支持本机模型与云端聊天补全服务，后台生成、手动 Refresh 查看结果；本地安装后在插件详情 Configure… 中配置服务、模型与 API Key。

```sh
go run ./cmd/sunbook --check-plugin examples/text-tools
```

## 配置与可选依赖

运行 `sunbook --doctor` 查看配置路径：macOS 默认位于 `~/Library/Application Support/SunBook/config.json`；Linux 默认位于 `$XDG_CONFIG_HOME/SunBook/config.json`，未设置时使用 `~/.config/SunBook/config.json`。

配置按字段与默认值合并，可参考 [config.example.json](config.example.json)：

```json
{
  "theme": { "name": "nord" },
  "activityIcons": "auto",
  "fileIcons": "auto",
  "fontDisplay": "default",
  "tabSize": 4,
  "insertSpaces": true,
  "autoPairs": true,
  "restoreSession": true,
  "keybindings": { "f8": "language.format" }
}
```

主题名称支持深色：`sunbook`、`tokyo-night`、`dracula`、`nord`、`gruvbox-dark`、`catppuccin-mocha`、`one-dark`、`monokai`、`rose-pine`、`solarized-dark`、`github-dark`、`evergarden`；浅色：`github-light`、`catppuccin-latte`、`tokyo-night-day`、`gruvbox-light`、`rose-pine-dawn`、`solarized-light`；以及 `auto`、`terminal-default`。可覆盖 `background`、`foreground`、`accent`、`syntax`。在界面选择主题会替换主题覆盖项，保留其他配置。快捷键设为空字符串可禁用；组合顺序为 `ctrl+alt+shift+key`，多段快捷键用空格分隔。

`fileIcons` 支持 `auto`（默认，按终端自动适配）、`nerd`（Nerd Font Devicons/Seti BMP 核心与语义文件夹）、`expressive`（无变体选择符的纯宽 2 Emoji 与语义文件夹）和 `classic`（零依赖文字标识与几何文件夹）；`activityIcons` 支持 `auto`（默认，按终端自动适配）、`nerd`（Nerd Font BMP 核心）、`unicode`（标准 BMP 符号）和 `ascii`（纯 7-bit 安全符号），统一控制顶栏、侧栏活动条、面板与状态栏图标；`fontDisplay` 支持 `default`、`editorial`、`crisp`、`minimal`、`contrast`、`reading`，控制代码语法、界面标签/面包屑/行号与 Markdown 预览的字形展示风格。这几项均可在 Settings 单独切换并实时预览，保存到当前配置文件，包括自定义 `--config` 路径。窄窗口也可以通过 `F1 → Preferences: Settings…` 进入设置。

| 可选工具 | 用途 |
| --- | --- |
| `git` | Source Control、Git Log 和版本对比 |
| `rg`（ripgrep，可选） | 加速工作区全文搜索与文件索引；未安装时全文搜索自动使用内置 Go 引擎 |
| `gopls` | Go 语言服务 |
| `pyright-langserver` | Python 语言服务 |
| `typescript-language-server`、TypeScript | JS/TS 语言服务 |
| `ruff` | Python 格式化 |
| `pbcopy` / `pbpaste`、`wl-copy` / `wl-paste` 或 `xclip` | macOS / Wayland / X11 系统剪贴板 |

安装命令、LSP 设置、完整快捷键与各面板说明见 [详细操作手册](docs/usage.md)。工具缺失时基础编辑仍然可用，内置终端默认使用 `$SHELL` 或 `/bin/sh`。

## 开发、CI 与发布

```sh
make build                  # 构建本机程序
make check                  # 竞态测试和 go vet
make smoke                  # Python SDK 与真实 PTY 冒烟测试，需要 git、ripgrep 和 Python 3
python3 scripts/package_release.py --version 0.4.0 --os darwin --arch arm64
python3 scripts/verify_release.py dist/*.tar.gz
```

[CI](https://github.com/Sunmedalia/SunBook/actions/workflows/ci.yml) 在 macOS 和 Linux 上检查格式、依赖、竞态、vet、Python SDK 与真实终端交互，并构建本机安装包，在临时目录解压运行，检查版本与 `--doctor`。推送 `vX.Y.Z` 标签会运行同样的检查，再打包四个平台，校验每个压缩包只含可执行的 `sunbook`、生成 `SHA256SUMS` 并发布 [Release](https://github.com/Sunmedalia/SunBook/releases)。发布说明放在 `docs/releases/<tag>.md`；没有对应文件时自动生成。

发布记录见 [CHANGELOG.md](CHANGELOG.md)。项目结构与可选集成测试见 [详细操作手册](docs/usage.md#development-and-verification)。

基础编辑支持 macOS/Linux；暂不支持 Windows、DAP 调试和 Vim 模式。二进制及非 UTF-8 文件会拒绝打开，超过 2 MiB 的内容关闭语法高亮。

### Remote-SSH 远程开发

支持通过 CLI（`sunbook --remote ssh://[user@]host[:port][/path]` 或 `sunbook ssh://...`）、活动栏 **Remote** 侧栏（`Ctrl+Shift+R`）、状态栏左下角 `><` 远程徽标，或 `F1 → Remote-SSH: Connect to Host…` 连接任意 Linux/macOS 远程主机：

- **自动部署与版本隔离**：连接时自动检测远端 OS/架构（`linux`/`darwin` × `amd64`/`arm64`），并在远端 `~/.sunbook-server/bin/<build-id>/sunbook` 安装或复用对应版本守护进程；优先复用远端缓存，缺失时支持远端从 GitHub Releases 下载并校验 SHA-256（兼容 `gh-proxy`），无外网或开发版时自动回退到本地下载缓存上传、同平台直接上传本机二进制，或使用 `ssh.localServerBinary` 指定路径。
- **原生 OpenSSH 与 TUI 鉴权弹窗**：直接复用本机 `ssh` 与 `~/.ssh/config`（含 `Include`、`ProxyJump`、`IdentityFile`、`ControlMaster`），密码、私钥口令与首次连接主机指纹确认均通过 `SSH_ASKPASS` 在 SunBook 模态框内安全完成。
- **本地零延迟 + 远端全栈服务**：界面渲染、输入编辑、语法高亮、主题/字体排版、剪贴板与沙箱插件均在本地运行；文件系统、目录树、工作区搜索/替换、Git、LSP 与内置 PTY 终端通过多路复用 SSH 通道运行在远端守护进程中，支持心跳保活、断线自动重连以及按 `ssh://<host>/path` 隔离的会话恢复与工作区信任。

### 内置搜索

工作区搜索优先使用系统 `rg`，未安装时自动使用随 SunBook 编译的 Go 搜索引擎，无需单独下载。两种引擎都支持智能大小写、整词、正则、逗号分隔的包含 / 排除路径，以及最多 2000 条结果和取消搜索。内置引擎跳过隐藏文件、符号链接和二进制文件，读取工作区及子目录的 `.gitignore`、`.ignore`、`.rgignore`，支持常用通配符、目录规则和 `!` 反选；不读取工作区外的全局忽略配置。正则采用 Go RE2 语法。工作区搜索读取磁盘文件；Ctrl+F 查找当前编辑缓冲区，包含尚未保存的修改。
