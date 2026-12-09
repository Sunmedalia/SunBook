# SunBook 插件开发规范（API v1）

SunBook 插件是通过标准输入、标准输出通信的独立进程，适合扩展编辑命令、文档分析和文本转换。宿主提供超时、重启退避、健康检查和熔断。macOS 默认要求操作系统沙箱，限制文件访问并默认禁网；Linux 当前提供进程故障隔离，文件和网络访问仍是当前用户权限。两端都会过滤宿主环境变量并提供独立临时 HOME。启用前请阅读界面显示的保护范围，只运行可信代码。

## 安装与使用

1. 在左侧 **Plugins**（拼图图标）选择 **Store…**（快捷键 `s`），或使用 `F1 → Plugins: Browse Store…`。输入名称搜索，Enter 查看版本、作者、运行时和来源，选择 **Install from GitHub** 在线安装。选择 **Local…**（`i`）或 `F1 → Plugins: Install Local Plugin…` 则安装本地文件夹。
2. 安装包复制到当前配置文件旁的 `plugins/<id>/`，安装后保持禁用。自定义 `--config` 会使用对应配置目录。
3. 选中插件按 Enter，选择 **Enable plugin…**，阅读文档访问权限并启用。
4. 在插件详情或 F1 命令面板运行命令。文本修改必须经过预览确认，保留为未保存修改，可一次撤销。
5. 在详情中禁用、重启、查看健康和最近 stderr，或先禁用再移除本地副本。

试用仓库自带的 [Text Tools](../examples/text-tools)：安装 `examples/text-tools` 文件夹，启用后可运行 **Text Tools: Count Words** 和 **Text Tools: Uppercase Selection**。后者支持多个选区、中文和 Emoji。

[Markdown Tools](../examples/markdown-tools) 提供 Markdown 格式化与左右分屏阅读/源码预览，以及标题目录、待办完成率和选中任务状态切换。安装 `examples/markdown-tools`，启用后在 F1 搜索 **Markdown Tools:**；仅需要文档读写权限，无需联网，修改继续使用宿主预览和一次撤销。

手动安装也可将完整插件目录复制到配置目录的 `plugins/`，然后执行 **Plugins: Refresh Installed Plugins**；运行中也每 30 秒检查一次插件目录。批准覆盖整个插件包的路径、文件内容和文件可执行位，清单或代码变更均停止旧进程并要求重新审核；每次启动前也会重新校验。安装过程中源内容发生变化会拒绝安装。旧版仅针对清单的批准记录升级后需要重新审核一次。在线商店仅在用户打开时获取目录，不自动在后台静默更新插件。当商店存在更高版本时，可在 Store 列表的 **Upd** 标签、预览区 **Update** 按钮（`Ctrl+D`）或插件详情页点击一键更新：宿主会先下载、校验 SHA-256 并检查新包清单与完整性（失败时保留原版本继续运行），验证通过后再停止旧进程并原子替换插件目录（替换失败自动回滚），同时保留用户的 `.plugin-settings.json` 配置；更新完成后新版本保持禁用并自动进入权限审核弹窗，确认后才会启用。

## GitHub 插件商店

商店和插件详情提供 **[ ] Use gh-proxy for downloads** 勾选项，默认关闭。启用后目录及安装包均通过 `https://gh-proxy.com/` 加速，重启后保留选择，也可配置 `"pluginUseGHProxy": true`。目录加载前即可勾选，切换时取消旧目录请求并按新方式重新加载；下载中的安装任务保持开始时的下载方式。代理失败会提示错误，可重试或取消勾选切回直连。代理下载继续执行 SHA-256 及安装包校验；该选项仅用于公开插件下载，不修改 Git 或系统代理设置。

默认目录（`schemaVersion: 2`，`index-v2.json`）与多平台 ZIP 安装包托管于 [SunBook-plugins](https://github.com/Sunmedalia/SunBook-plugins)，官方 6 款插件（AI Complete、AI Explain、Markdown Tools、Send to Terminal、System Monitor、Text Tools）均提供**零外部运行时依赖的原生 Go 可执行文件**（按宿主 `GOOS/GOARCH` 自动匹配 `darwin/arm64`、`darwin/amd64`、`linux/arm64`、`linux/amd64`、`windows/amd64`、`windows/arm64`，并在 `windows/arm64` 缺少原生条目时自动回退至 `windows/amd64`），3 款声明式 LSP 插件（`lsp-rust`、`lsp-clangd`、`lsp-java`）提供全平台通用 ZIP。若默认 `index-v2.json` 尚未发布（HTTP 404），宿主会自动回退至旧版 `index.json`（`schemaVersion: 1`），旧版客户端与自定义 v1 目录保持完全兼容。`F1 → Plugins: Show Store` 可重新打开已加载目录。安装在后台执行，编辑器可继续使用；HTTP 错误、超时、包校验失败会显示错误，可重新打开商店重试。

下载只接受 HTTPS GitHub 地址及受限重定向，目录上限 1MiB，ZIP 下载及解压总量分别最多 64MiB；校验 SHA-256 后拒绝路径穿越、符号链接、特殊文件、重复路径和超量条目，再校验插件 ID、名称、版本与 API。临时目录自动清理，最终安装复用本地安装的原子目录切换和完整包审核。下载安装不会执行插件、安装 Python 依赖或自动启用。

SHA-256 保证包与所读取的目录一致，并非发行方签名；目录维护者可以更换包及校验值。只从可信目录安装，并在启用前审核源代码和权限。配置可设置 `"pluginCatalogURL": "https://raw.githubusercontent.com/<owner>/<repo>/main/index.json"` 指向自维护的 GitHub 目录。目录格式、打包与发布说明见 [marketplace/README.md](../marketplace/README.md)。开发验证可运行 `python3 scripts/smoke_plugin_store.py ./sunbook`，通过真实 PTY 和 GitHub 下载测试商店流程；追加 `--gh-proxy` 可验证真实代理勾选和下载。该测试使用一次性配置，不修改用户插件，不纳入离线 CI。

## 插件目录与清单

目录必须与 `id` 同名。安装及手动放入的插件包只允许普通文件和目录，不接受符号链接或特殊文件；上限为 1000 个文件、64MiB、2000 个文件和目录条目（含根目录）。清单上限为 64KiB。运行时生成的缓存或状态请写入宿主提供的临时 HOME/TMPDIR，不要修改安装目录。

```text
text-tools/
  plugin.json
  main.py
  sunbook_plugin.py
```

```json
{
  "id": "text-tools",
  "name": "Text Tools",
  "version": "1.0.0",
  "apiVersion": 1,
  "description": "Count words and transform selected text.",
  "command": ["python3", "main.py"],
  "permissions": ["document.read", "document.edit"],
  "commands": [
    {"id": "word-count", "title": "Count Words"},
    {"id": "uppercase-selection", "title": "Uppercase Selection"}
  ]
}
```

清单约束以 [manifest-v1.schema.json](plugins/manifest-v1.schema.json) 和宿主 `ReadManifest` 校验为准。ID 使用小写字母、数字、点和连字符，长度不超过 64；命令 ID 在插件内唯一。宿主快捷键 ID 为 `plugin.<插件ID>/<命令ID>`，分隔符 `/` 不允许出现在插件或命令 ID 中，因此命名空间不会冲突。可在配置中使用 `"keybindings": {"ctrl+alt+w": "plugin.text-tools/word-count"}` 为插件命令绑定快捷键。版本使用 `X.Y.Z`，可附加 `-suffix`。目前只接受 `apiVersion: 1`，未知字段、未知权限和不兼容 API 会标记为 Invalid。

`command` 是直接执行的 argv 数组，不经过 Shell。程序从 PATH 查找，或使用相对插件目录的 `./program`、绝对路径；工作目录始终是插件目录。不要依赖编辑器启动目录。Python、Node 等运行时由用户安装。插件包批准不包含外部运行时或启动程序的发行方校验；请自行维护其可信来源。macOS 支持系统/Homebrew Python 和直接指定解释器路径的 pyenv/uv/virtualenv，不继承 Shell 初始化设置或自动执行版本管理器 shim；依赖这些设置的命令请改为实际解释器路径。

文档权限约束宿主提供的数据和操作；`network` 在 macOS 上控制网络访问：

| 权限 | 宿主行为 |
| --- | --- |
| 未声明权限 | 不向插件提供文档，包括文件路径和内容 |
| `document.read` | 提供当前文档的不可变快照、版本及选区 |
| `document.edit` | 允许返回当前快照的文本修改；必须同时声明 `document.read` |
| `network` | 允许网络连接（包括本机服务）；必须在清单中声明并重新审核。macOS 通过 Seatbelt 强制执行；Linux 在 Landlock ABI v4+（内核 ≥ 6.7）上拦截未授权 TCP，旧内核上界面会显式标注网络未受限 |
| `terminal.write` | 向插件提供 SunBook 内置终端的会话元信息（不含终端输出正文），并允许返回 `terminal` 动作向内置终端或其中运行的 Agent 输入框发送文本 |
| `completion.inline` | 允许声明 `inlineCompletion` 提供方；在用户输入停顿或手动触发（`Alt+\`）时仅提供光标前后有界窗口上下文（`prefix`/`suffix`），不向普通命令暴露完整文档，也不绕过采纳交互自动修改文件 |
| `lsp.server` | 允许声明 `languageServers`，由宿主在**受信任工作区**以当前用户权限拉起外部 stdio 语言服务器（不经过插件沙箱，只读模式不启动） |
| `system.metrics` | 允许接收当前活动工作区宿主采集的 CPU、内存与磁盘使用率快照（`hostMetrics`，用于 Remote-SSH 远端服务器）；可配合清单顶层 `systemMetrics.diskPathsSetting` 指定挂载路径配置项 |

### macOS 文件与网络沙箱

宿主通过 `/usr/bin/sandbox-exec` 启动插件，默认拒绝未列入规则的操作。允许读取自身插件包、系统与运行时文件，允许在独立临时目录写入文件；不能读取普通工作区/用户文档、修改安装目录或其他用户文件。编辑中的文档只能按 `document.read` 通过协议快照提供。插件及其正常子进程继承同一套限制，默认禁止 TCP、UDP 和 Unix socket 访问；需要网络的插件显式声明 `network`。这项权限也允许访问本机网络服务，仍需审核插件用途。

只读运行时范围包括 `/usr`（含 `/usr/local`）、`/bin`、`/sbin`、`/opt/homebrew`、系统库和 Cryptex OS 镜像、`/Library/Apple`、`/Library/Frameworks`、`/Library/Developer`、Xcode 开发工具、系统 SSL 证书与时区数据，以及插件的启动可执行文件。不会放开整个 `/System` 或 `/Library`，尤其不会通过 `/System/Volumes/Data` 别名开放用户数据。自定义 CPython/pyenv/uv 解释器额外只读其对应的 `lib/pythonX.Y`、`libpythonX.Y*.dylib`；不开放其整个父目录或用户主目录。放在上述运行时目录里的文件也会处于可读范围，勿将私人文档或凭据放在这些目录中。路径元信息可读取，以便运行时解析父目录；不等于可以读取文件内容。

Python 示例默认不生成 `__pycache__`，HOME、TMPDIR、TEMP/TMP 和 XDG 缓存/配置/数据目录均指向每次启动独立的临时目录；退出、禁用或重启后清理，不提供持久化存储。宿主仅传入必要的 PATH、语言、时区和协议环境变量，不继承 API 密钥、SSH agent、代理凭据、PYTHONPATH、NODE_OPTIONS、DYLD 等变量。插件可通过下述 `settings.v1` 接收用户在 TUI 配置的参数与凭据；不要通过清单参数写入密钥。

沙箱工具缺失、策略不兼容或受限启动失败时，插件启动失败并显示健康错误，**不会自动降级为无沙箱运行**。Apple 已在本机 `man sandbox-exec` 中将该工具标记为 deprecated；这是当前源码使用的 Seatbelt 后端，不是签名应用的 App Sandbox 发布方案。Apple 的正式应用沙箱与 helper 分发方式见 [App Sandbox](https://developer.apple.com/documentation/security/app-sandbox) 和 [嵌入命令行 helper](https://developer.apple.com/documentation/xcode/embedding-a-helper-tool-in-a-sandboxed-app)。更换 macOS 版本后应重新运行本文的边界测试。当前不承诺硬性内存、CPU、磁盘空间或进程数量配额，也不将本地包指纹当作发行方签名。

### Linux Landlock 沙箱

在支持 Landlock LSM（Linux ≥ 5.13，ABI v1+）的系统上，宿主通过自身二进制非特权自引导（`syscall.Exec` 前施加不可逆的 Landlock 规则）启动插件：

- **文件系统隔离（ABI v1+）**：仅允许只读访问自身插件包与系统运行时目录（`/usr`、`/bin`、`/sbin`、`/lib*`、`/etc/ssl`、自定义 Python 运行时库等），仅允许读写独立临时 `scratch` 目录与 `/dev/null`；插件及其子进程均继承规则，不能读取用户文档或篡改已安装包。
- **网络与 IPC 隔离（ABI v4+ / v6+）**：未声明 `network` 权限时，ABI v4+（内核 ≥ 6.7）阻止未授权 TCP 连接/绑定，ABI v6+ 同时隔离跨沙箱抽象 Unix socket 与信号；ABI v1–v3 仅限制文件访问。
- **旧内核降级与透明标注**：若内核未启用 Landlock，宿主保持进程隔离运行，并在审核弹窗与健康面板明确标示实际保护级别（`Landlock ABI vN` 或 `Process only (Landlock unavailable)`），不会隐瞒隔离范围。

### Windows 自动识别与进程隔离

在 Windows 上，SunBook 对商店插件、本地目录与外部 LSP 提供自动识别能力，并透明标示隔离边界：

- **商店平台自动识别**：Plugin Store 按运行中的 `GOOS/GOARCH` 自动选择 `windows/amd64` 或 `windows/arm64` 原生 `.exe` 安装包；在 Windows ARM64 上若遇到仅发布 `windows/amd64` 的第三方插件，自动回退使用 `windows/amd64`（通过 Windows x64 模拟运行）。
- **本地与跨平台包入口自动识别**：当 `plugin.json` 的 `command` 或声明式 LSP 相对路径写成 `"./my-plugin"` 时，Windows 优先匹配同目录下的原生 PE `.exe`（不会自动解析为 `.cmd`/`.bat` 批处理，避免 `cmd.exe` 参数注入风险），再回退无后缀文件；即使同一插件目录同时包含 Unix 二进制与 Windows `.exe`，也不会误执行 Unix 二进制。
- **旧版 Python 插件自动回退**：清单声明 `"command": ["python3", ...]` 时，Windows 宿主自动跳过 Microsoft Store 假占位别名（`WindowsApps` stub），依次探测并校验真实 `python3` → `python` → `py -3`（强制确认 Python 3），便于兼容 `examples/` 与 v1 目录插件。
- **进程隔离边界**：插件子进程使用 `CREATE_NO_WINDOW` 启动并绑定至 Windows Job Object（`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`），宿主过滤环境变量、隔离临时 `HOME`/`USERPROFILE`/`APPDATA`/`TEMP`，且校验文件时通过 `FILE_FLAG_OPEN_REPARSE_POINT` 拒绝符号链接与 Junction。Windows 当前不提供 OS 级文件系统或网络沙箱，侧边栏详情与权限审核弹窗均明确标注 `process` / `Process only; network unrestricted`，启用前请仅信任已审核的插件包。

### 从旧版 WASI（`"runtime": "wasm"`）插件迁移

WebAssembly WASI 插件运行时（`"runtime": "wasm"` / `"module"`）已移除，插件统一使用受沙箱隔离的外部进程（`process`）或声明式 LSP（`declarative`）。若此前安装过第三方 WASI 插件，升级后该插件会显示为 `invalid` 并给出明确的“WebAssembly WASI 运行时已移除”提示（`--check-plugin` 同样返回此提示）：

- **自定义商店已有更高版本进程包**：直接打开 **Plugins → Store…**（`Upd` 标签 / 预览区 **Update**）或在插件详情页点击 **Update to X.Y.Z…**。宿主会校验 SHA-256、原子替换目录并保留原有 `.plugin-settings.json` 配置；替换完成后重新审核权限即可启用。
- **本地安装的第三方 WASI 包**：先备份当前配置路径对应的 `<config>.plugin-settings.json` 文件（与 `config.json` 同目录），在插件详情页先停用（若此前为启用状态）并执行 **Remove plugin…** 移除旧包，再通过 **Plugins → Local…** 安装同 ID 的进程版插件，随后重新审核权限并启用。

## 传输与协议

- stdin/stdout 使用 UTF-8 的逐行 JSON-RPC 2.0，每条消息占一行，末尾 LF；不得混入日志、调试输出或启动横幅。
- 单条编码后消息最多 4MiB；ID 为宿主生成的正整数，响应必须原样返回。一个进程内请求串行执行。
- 宿主只发出 `initialize`、`ping` 和 `execute`；本版不支持插件主动请求宿主、动态注册命令或任意磁盘编辑。
- 日志写 stderr，宿主仅保留最近 16KiB，并在 stderr 超过每秒 1MiB 时终止并重启插件。错误使用 JSON-RPC `error`，不要为普通命令错误退出进程。

初始化请求：

```json
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"host":"SunBook","capabilities":["commands","document.read","document.edit"]}}
{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}
```

开发检查命令的初始化请求可能不带可选 `capabilities`。插件必须验证协议版本；不支持的版本返回错误。宿主每 30 秒发送 `ping`，插件应快速响应空对象：

```json
{"jsonrpc":"2.0","id":2,"method":"ping","params":{}}
{"jsonrpc":"2.0","id":2,"result":{}}
```

执行命令（无读取权限时省略 `document`）：

```json
{"jsonrpc":"2.0","id":3,"method":"execute","params":{"command":"uppercase-selection","document":{"path":"/project/main.txt","version":4,"text":"中 hello","selections":[{"anchor":4,"head":9}]}}}
{"jsonrpc":"2.0","id":3,"result":{"title":"Uppercase selection","edits":[{"start":4,"end":9,"text":"HELLO"}]}}
```

所有选区和编辑位置都是 **原始快照中的 UTF-8 字节偏移**，区间为 `[start,end)`，不是 Python 字符下标或 JavaScript UTF-16 下标。允许反向选区；修改必须非重叠、处于完整 Unicode 字素边界，并且不能包含 NUL。快照使用 LF，宿主将返回文本中的 CRLF/CR 统一为 LF；保存时继续保留原文件的换行格式。宿主在后台校验全部修改，确认时再次核对活动文档、缓冲区身份和版本；过期结果整体拒绝，不部分应用。

结果对象可包含 `title`、`message`、`body`、`edits`。无修改时 `body` 在可滚动结果窗口显示，否则显示 `message`；存在修改时进入确认预览。结果不会打断已打开的对话框，可关闭对话框后使用 **Plugins: Show Last Result** 查看最近一次结果。只保留最近一份结果；当前为只读 Git 对比时请先打开工作文件再运行插件。最多 10000 个修改、256KiB body、4096 字节 message、200 字节 title；修改后的文档最多 4MiB。大小以 UTF-8 编码后的字节数计。JSON 转义可能使消息超过传输限制，因此不要假设 4MiB 原始文本一定可以传输。

### 分屏 Markdown 预览（可选能力）

当前宿主初始化时额外声明 `preview.markdown`。这是 API v1 的可选扩展，旧插件仍兼容；插件或 SDK 必须先检测该能力，旧宿主缺少能力时返回升级说明，不应静默套用格式化修改。响应可包含 `preview: {"kind":"markdown","text":"# Formatted Markdown\n"}`，格式定义见 [result-v1.schema.json](plugins/result-v1.schema.json)。`preview.text` 为最多 1MiB 的 UTF-8 Markdown，无 NUL；仍受单条消息 4MiB 限制。

```json
{"jsonrpc":"2.0","id":3,"result":{"title":"Markdown formatting","preview":{"kind":"markdown","text":"# Notes\n\nText\n"},"edits":[{"start":0,"end":14,"text":"# Notes\n\nText\n"}]}}
```

宿主在原文件右侧打开预览，不创建新标签。左侧保留真实编辑器，可输入、粘贴、保存和撤销；右侧默认按标题、强调、代码、引用、列表、任务和表格排版，读取当前缓冲区（包括未保存的输入），约 100ms 输入停顿后后台更新。后台同时最多一个渲染任务，过期结果丢弃；最多渲染 1MiB。**Source/Read** 切换当前 Markdown 源码/阅读预览，鼠标分别滚动两侧，中线可拖动。切换文件时隐藏预览，回到原文件恢复，不改变已有编辑器组。

**Format** 或 F1 → **Plugins: Format / Refresh Preview** 单独应用格式化。存在 `edits` 时宿主在后台校验其最终文本必须与 `preview.text` 完全一致；应用时核对文档、缓冲区和版本。源文档改变后，点击 Format 重新运行原插件命令获取当前修改建议；请求期间继续输入、切换文件或关闭预览时，旧结果不会覆盖输入或重新打开预览。修改保持未保存并可一次撤销。没有修改时仍可查看实时预览。渲染本身不在每次输入时运行插件进程。

右侧获得焦点后，`a` / Ctrl+Enter 格式化，`v` 切换模式，Tab 回编辑器，Esc 关闭。左侧字母键继续正常输入。**Close** 或 F1 → **Plugins: Close Preview** 关闭右侧；**Plugins: Toggle Preview Source / Reading** 切换模式。

阅读渲染使用 [Goldmark](https://github.com/yuin/goldmark/tree/v1.8.6) 的 CommonMark/GFM 解析树，在后台完成解析与换行，按当前主题着色。表格按列宽自动换行，短列保留自然宽度、长说明使用剩余空间，不通过省略号截断内容；极窄窗口或列数过多时按整行换行展示。HTML 块与注释不执行并从阅读侧省略；图片只显示替代文字，不读取本地文件、不请求远程地址。链接只作为文本展示，终端控制字符不作为指令执行。源码侧保留这些原始内容。终端预览不支持浏览器 CSS、脚本、图片和数学公式渲染。

普通业务错误示例：

```json
{"jsonrpc":"2.0","id":3,"error":{"code":-32000,"message":"Select text before running this command"}}
```

## Go SDK（推荐，零外部依赖）

[sdk/go](../sdk/go) 是独立 Go 模块（`github.com/Sunmedalia/SunBook/sdk/go`），仅依赖 Go 标准库、零第三方依赖，不传递引入任何编辑器本体包。官方 6 款原生 Go 插件源码位于 [plugins/](../plugins/)，使用纯 Go 构建工具一键编译后即可开箱运行，无需用户安装 Python 或 Node：

```go
package main

import (
	"fmt"
	"strings"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

func main() {
	sunbookplugin.New(map[string]sunbookplugin.Handler{
		"word-count": func(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
			if ctx.Document == nil {
				return sunbookplugin.Result{}, sunbookplugin.NewError("Open a document first")
			}
			return sunbookplugin.Result{
				Body: fmt.Sprintf("Words: %d", len(strings.Fields(ctx.Document.Text))),
			}, nil
		},
	}).Run()
}
```

本地构建与握手检查：

```sh
make build-plugins
./sunbook --check-plugin dist/plugins/text-tools
```

生成多平台 ZIP 与 `schemaVersion: 2` 商店目录（正式发布优先使用 `.github/workflows/plugins-release.yml`；本地手动打包全部 6 平台请在 macOS 上执行并传入 `--darwin-cgo` 以保证 `system-monitor` 包含原生 Mach 每核指标）：

```sh
go run ./cmd/pluginpack package --targets darwin/arm64,darwin/amd64,linux/arm64,linux/amd64,windows/amd64,windows/arm64 --darwin-cgo --output dist/marketplace
```

也可在任意平台单独交叉编译 Windows 本地插件目录（产出含 `<id>.exe` 的可执行插件包）：

```sh
make build-plugins-windows
```

`sunbookplugin.SelectedText(doc, sel)` 自动规范化反向选区并校验 UTF-8 字节边界；SDK 内置 4 MiB 帧校验、能力/结果校验与 handler `panic` 恢复（写入 `stderr` 而不污染 `stdout` 协议流）。

## Python SDK（第三方多语言参考）

[sdk/python/sunbook_plugin.py](../sdk/python/sunbook_plugin.py) 只依赖 Python 3.9+ 标准库，继续保留用于第三方 Python 进程插件兼容与多语言参考实现（`examples/`）。将该文件放入插件目录，与插件代码一同发布；示例插件包含同版本副本，CI 校验两者一致。

```python
from sunbook_plugin import Plugin, PluginError, selected_text


def count(document):
    if document is None:
        raise PluginError("Open a document first")
    return {"body": f"Words: {len(document['text'].split())}"}


Plugin({"word-count": count}).run()
```

`selected_text(document, selection)` 返回选中文本及起止字节偏移，可正确处理 Python 字符下标与 UTF-8 的差异。SDK 处理初始化、健康检查、请求解析、业务异常和标准输出刷新。不要在处理器中调用 `print()` 输出日志；使用 `print(..., file=sys.stderr)`。

## 可用性与故障策略

| 情况 | 宿主处理 |
| --- | --- |
| 初始化超过 3 秒、健康检查超过 2 秒 | 终止插件进程组并进入重启退避 |
| 命令等待/执行超过 5 秒、进程退出、协议损坏或输出超限 | 返回命令失败，终止插件进程组；失败命令不自动重放 |
| 一分钟内前三次运行故障 | 分别等待 0.5 秒、2 秒、5 秒后重启 |
| 一分钟内第四次运行故障 | Quarantined，停止自动重试；用户显式重启清空熔断计数 |
| 插件返回普通业务错误或缺少编辑权限 | 命令失败，插件保持可用 |
| 待执行队列达到 16 条 | 立即拒绝额外命令，不阻塞编辑器 |
| 单个插件异常 | 其他插件和基础编辑继续工作 |
| 插件包变更、禁用、移除或编辑器退出 | 停止旧进程，插件包变更需重新审核；清理临时 HOME |

处理器应是有限时、可取消的操作；不得创建依赖宿主自动重放的副作用。需要更长运行时间的工作应由插件提交到外部任务系统并快速返回任务信息，后续通过独立命令查询。为依赖缺失、空选区、非法输入等可恢复情况返回业务错误。

## 后续开发与发布门槛

每个新增插件必须提供清单、用途及依赖说明、权限理由、命令及输入输出说明、错误行为、测试和变更记录。宿主功能应通过版本化协议扩展，不得直接引用 `internal/ui`、绕过编辑预览或修改 SunBook 的配置和内部状态。

发布前要求：

1. 用 JSON Schema 或宿主验证清单；运行 `sunbook --check-plugin /absolute/path/to/<id>`，通过初始化和健康检查。此命令会执行插件本地代码，但不执行贡献的业务命令。
2. 编写命令单元测试，覆盖空输入、中文、组合字符、Emoji、反向/多个选区；保证 UTF-8 字节位置和完整字素边界。
3. 覆盖运行时依赖缺失、错误返回、异常退出、超时和错误 stdout；验证正常命令错误后仍能响应 ping。macOS 还需执行真实文件读写、默认禁网/显式联网、本机 socket 和子进程继承限制验证，不能仅检查策略字符串。
4. 在 SunBook 内验证安装、权限审核、命令面板、修改预览、一次撤销、文档变更后的过期拒绝、禁用及重启。
5. 运行宿主 `make check`、`make smoke`。CI 在 macOS/Linux 执行竞态、vet、SDK 测试、真实 PTY 分支/插件操作及失败插件隔离验证。
6. 兼容的实现修正递增补丁版本，新增命令递增次版本；不兼容协议需新增宿主 API 版本并保留旧版本支持或提供迁移说明。不得悄悄改变已发布命令的字节位置或响应含义。

宿主核心改动应补充 `internal/plugin` 的故障测试；`go test -race ./internal/plugin -run 'TestMacSandbox|TestPluginEnvironment|TestCodeChanges' -v` 在 macOS 执行沙箱、环境变量、临时目录清理与代码变更重新审核回归。新增语言 SDK 应通过相同握手、健康和编辑用例，并提供可独立安装的示例。当前流程不宣称第三方生态兼容，也不自动执行项目目录里的插件。

### 只读解释分屏（可选能力）

宿主额外声明 `preview.markdown.static`。插件检测此能力后可返回
`{"preview":{"kind":"markdown","mode":"static","text":"# AI 解释\n…"}}`。
省略 `mode` 的既有预览继续实时渲染文档；`static` 始终渲染返回的独立文本，Source/Read 也切换这份文本，不读取源码作为解释。静态预览不得包含 `edits`，即使插件有编辑权限，宿主也会拒绝该组合。右侧 **Refresh**（`a` / Ctrl+Enter）重新运行原命令，不应用修改。源码改变后显示 `source changed`；解释保留快照，切换文件隐藏，关闭或切换文件后不会被迟到的刷新重新打开。

[AI Explain](../examples/ai-explain) 是可安装示例，提供整文件、多选区解释和清理缓存。权限仅为 `document.read`、`network`；支持本机聊天补全服务，安装后通过插件详情的 Configure… 或 F1 → Plugins: Configure Plugin… 配置服务、模型、API Key；也可使用独立的 [本机转发脚本](../scripts/ai_explain_relay.py)。后台线程执行 AI 请求，命令快速返回生成状态，分屏自动查询结果，宿主原有 5 秒命令与健康检查限制保持有效。配置、输入输出、错误与验证步骤见插件 README。源码仅在用户运行命令时发送，不会因编辑或绘制自动请求 AI。

### TUI 插件配置（可选能力 settings.v1）

插件清单可声明 `settings` 字段列表，最多 32 项。每项含 `id`（规则同命令 ID）、`title`、`type`（`string` / `integer` / `boolean`）、`default`，可附 `description`、`secret` 和整数 `minimum` / `maximum`。字符串最多 4096 UTF-8 字节，无控制字符；整数需在声明范围内，边界限于 ±10亿；布尔值在设置列表中回车直接切换 `On` / `Off`。秘密字段仅允许字符串，默认必须为空。

```json
"settings": [
  {"id":"model","title":"Model","type":"string","default":"local-model"},
  {"id":"api-key","title":"API Key","type":"string","default":"","secret":true},
  {"id":"max-tokens","title":"Maximum Output Tokens","type":"integer","default":4096,"minimum":1,"maximum":16384}
]
```

插件详情 Configure…、Settings → Plugin Settings… 和 F1 → Plugins: Configure Plugin… 显示宿主生成的配置表单；禁用状态也可配置。每项 Enter 校验并保存，Esc 取消。秘密输入隐藏，列表仅显示已设置状态，空输入保留，Ctrl+D 清除。配置与 API Key 保存在当前配置路径追加 `.plugin-settings.json` 的独立文件中，原子写入并强制权限 `0600`；内容为明文，不是系统钥匙串。不会改插件包或审核指纹。普通配置序列化与诊断不含这些值。

初始化声明 `settings.v1`。执行参数额外含 `settings` 对象，仅包含当前插件清单声明的字段，省略值采用默认；未知字段不转发，非法值在宿主拒绝。配置不进入初始化或 ping，修改后下次命令生效。Python SDK 可通过 `plugin.settings` 读取当前调用的副本；后台线程需捕获自己的配置快照。旧插件没有声明配置则不收到此字段；旧宿主会拒绝含未知清单字段的插件，需要升级宿主。


### 配置连接测试（可选能力 settings.test.v1）

清单可声明 `"settingsTestCommand":"test-connection"`，必须指向一个已声明命令且存在 `settings`。宿主在 Configure 表单追加 Test Connection…；F1 执行该命令也进入同一诊断窗口。必须先审核启用插件；测试使用保存的配置快照，宿主不会发送 `document`，即使插件声明 `document.read`。诊断禁止返回 `edits` 或 `preview`。

耗时操作应在插件后台执行，立即返回 `{"pending":true,"body":"Testing…"}`，宿主约每 250ms 调用同一命令查询状态；每个请求仍有原来的 5 秒限制。完成后返回 `{"body":"Connection test passed\nElapsed: 123 ms"}`（省略 pending 或设为 false）。结果页提供 Test Again 和 Back to Configure。关闭或替换窗口停止后续轮询，不自动终止插件后台请求；迟到结果不会重新打开窗口。诊断窗口最多等待约 130 秒，用户也可关闭。插件需维护独立测试任务，已完成结果被读取后才清理，确保轮询不会重复发起网络请求。禁止把凭据或未经处理的服务响应放入 body/message/日志。需要显示测试回复时，应限长、去除控制字符并隐藏配置凭据。

AI Explain 以一条固定消息执行真实聊天补全，检查配置、连接和响应，显示耗时及 HTTP/DNS/TLS/超时提示，不发送代码、不改变现有解释。真实调用可能产生服务费用。


多个配置诊断可在命令条目声明 `"settingsTest":true`（仍需声明 settings）。宿主为这些命令添加对应配置页入口，并沿用不传文档、禁止编辑/预览、pending 轮询和 Test Again 的规则；`settingsTestCommand` 保留兼容单一连接测试。AI Explain 的 **Test Prompt** 使用此机制，发送固定 `1 + 1` 问题，显示受限回复和预期答案匹配情况，不修改源码。


### 异步只读分屏（preview.markdown.poll）

宿主声明 `preview.markdown.poll`。返回静态 Markdown 预览并附 `"pending":true` 时，分屏约每 250ms 使用原始 `execute` 快照（包含代码、选区和配置）查询同一任务，完成后自动替换右侧文本。插件完成时必须返回 `pending:false` 或省略 pending。轮询不会调用修改当前源码的操作，且只接受静态预览、不接受 edits；每次调用仍受 5 秒限制，等待总时长约 130 秒，错误直接显示在分屏中。

左侧编辑或切换文件不会提交新的 AI 任务，不抢焦点；分屏隐藏时结果仍归属原文件。关闭或替换分屏结果后停止后续轮询，迟到结果不重新打开窗口。完成后 Refresh 才针对当前快照执行新请求。AI Explain 1.3.1 需要此能力，旧版宿主应升级；旧插件不返回 pending 时保持原行为。

### 发送内容到内置终端与 Agent 输入框（可选能力 terminal.write.v1）

宿主初始化时声明 `terminal.write.v1`。声明 `"terminal.write"` 权限并审核启用后：

- 宿主在 `execute` 参数中额外传入 `terminals` 数组，列出当前 SunBook 启动的终端会话元信息：`id`、`active`、`exited`、`shell`、`title`、`foreground`、`agent`、`agentName`、`bracketedPaste`、`altScreen`。宿主不向插件暴露终端屏幕输出或历史记录。配置测试命令（`settingsTest`）不会收到 `terminals`，也不得返回 `terminal`。
- 命令响应可返回 `terminal` 对象（不能与 `edits` 或 `preview` 同时使用），字段见 [result-v1.schema.json](plugins/result-v1.schema.json)：
  - `text`（必填）：待发送的 UTF-8 文本，最多 256 KiB，不含 NUL。宿主在写入 PTY 前自动移除原始 ESC、Bracketed Paste 结束标记（`\x1b[200~`/`\x1b[201~`）及不安全控制字符，保留 Tab、换行和 Unicode。
  - `agentText`（可选）：当目标终端被识别为 AI Agent（如 Claude Code、Codex、Gemini CLI、OpenCode、Aider、Goose 等，或列入 `agentTerminalIds`）时优先使用的替代文本，适用于多终端选择弹窗按目标自动切换格式。
  - `shellTexts`（可选）：按 Shell 族提供差异化投递文本的对象，仅允许键 `"posix"`、`"powershell"`、`"cmd"`，每个值均为非空 UTF-8 文本（最多 256 KiB，不含 NUL）。宿主对非 Agent 目标终端的 `shell` 名称取基名、去掉前导 `-` 及 `.exe` 后缀并转小写后映射：`bash`/`zsh`/`sh`/`fish`/`ash`/`dash`/`ksh`/`csh`/`tcsh` → `posix`，`pwsh`/`powershell` → `powershell`，`cmd` → `cmd`；无法识别的 Shell 回退使用 `text`。同样适用于 `startIfNeeded` 新建终端（按宿主 `effectiveShell()` 映射）。
  - `shellErrors`（可选）：按同一套 Shell 族键（`"posix"`、`"powershell"`、`"cmd"`）声明拒绝向某类 Shell 投递的原因，每个值均为单行非空 UTF-8 文本（最多 1024 字节，不含控制字符）。对于非 Agent 目标，`shellErrors[family]` 优先于 `shellTexts[family]`，命中时宿主在选择器中标注不兼容并在选中或新建该类 Shell 时拒绝发送并提示原因（不影响其他兼容终端或 Agent 正常投递）。
  - `terminalId`（可选）：指定目标终端会话编号；省略或为 `0` 时按 `targetMode` / 当前活动终端解析。
  - `agentTerminalIds`（可选）：最多 64 个正整数终端编号，用于插件补充标记自定义 Agent 终端，使其在多终端选择弹窗中按 Agent 筛选、标注并使用 `agentText`。
  - `targetMode`（可选）：`auto`、`agent` 或 `shell`。设为 `agent` 时优先定位当前正在运行的 Agent 终端；多个 Agent 同时运行时仅列出 Agent 供选择。
  - `chooseTarget`（可选）：为 `true` 时始终弹出 SunBook 终端选择列表（与 `targetMode: "agent"` 组合时优先仅列出 Agent 终端）。
  - `startIfNeeded`（可选）：无运行中终端时请求自动新建内置终端；宿主会先弹出带内容预览的确认窗再启动非沙箱 Shell。
  - `submit`（可选）：为 `false`（默认）时仅写入输入框/命令行，不按回车；为 `true` 时宿主先弹出带内容预览的确认窗，确认后再粘贴并发送回车（开启 Bracketed Paste 的 TUI 会等待短暂间隔再发送回车，避免粘贴事件与回车粘连）。当 `submit` 为 `false` 但目标终端未开启 Bracketed Paste（DEC `?2004`）且内容含多行时，宿主同样弹出确认窗，可选择单行化插入或确认多行执行，避免静默执行命令。
  - `focus`（可选）：发送后是否将焦点切换至目标终端。
  - `bracketedPaste`（可选）：省略时按终端当前 DEC `?2004` 模式自动包裹 `\x1b[200~...\x1b[201~]`，保证多行内容完整落入 Agent 输入框而不被逐行提交。

[Send to Terminal](../examples/send-to-terminal) 是可安装示例，仅声明 `document.read` 与 `terminal.write`，支持将选中代码、文件路径、文件引用（`@path` / `@path:L1-L2`）或整个文件发送到 SunBook 内置终端或直接写入正在运行的 Agent 输入框，并在启用且打开文件时于右上角 **Find** 旁提供一键 **Send** 快捷按钮。

### 编辑器工具栏快捷按钮（可选能力 toolbar.editor.v1）

宿主初始化时声明 `toolbar.editor.v1`。插件可在非诊断命令上声明 `toolbar` 对象，将其作为快捷按钮显示在右上角 **Find** 按钮左侧（仅在插件审核启用并处于 `ready`/`running` 且编辑器已打开/聚焦文件时显示）：

```json
{
  "id": "send",
  "title": "Send Selection or File to Terminal / Agent",
  "toolbar": {
    "location": "editor",
    "label": "Send",
    "icon": "send"
  }
}
```

- `location`（必填）：目前仅支持 `"editor"`。
- `label`（必填）：1–20 字符（终端显示宽度不超过 20 列）的简短按钮文案，不含控制字符或零宽格式字符；窄屏下优先保留左侧核心按钮，插件按钮按声明顺序自动折叠为纯图标或在空间不足时隐藏，避免与左侧工具栏重叠。
- `icon`（可选）：宿主内置安全图标标识之一：`terminal`、`send`、`play`、`spark`、`code`、`file`、`search`（自动适配 Nerd Font 与 Unicode 图标模式）。
- 单个插件最多声明 2 个编辑器工具栏按钮，且 `settingsTest` / `settingsTestCommand` 诊断命令不得声明工具栏按钮；宿主最多同时展示 3 个插件工具栏按钮。旧宿主未支持 `toolbar.editor.v1` 时会拒绝含 `toolbar` 字段的清单，需要升级宿主。

### 底部状态栏常驻项（可选能力 statusbar.v1）

宿主初始化时声明 `statusbar.v1`。插件可在清单顶层声明 `statusBar` 数组（每个插件最多 2 项；宿主同时最多渲染 4 个已启用插件的状态栏项），用于在底部状态栏紧邻行列信息左侧常驻展示实时指标或状态，并支持点击触发交互命令：

```json
"statusBar": [
  {
    "id": "usage",
    "command": "status-bar",
    "onClick": "dashboard",
    "intervalSeconds": 2,
    "placeholder": "CPU … · MEM … · DISK …",
    "priority": 10
  }
]
```

- `id`（必填）：插件内唯一标识（同命令 ID 规则）。
- `command`（必填）：必须指向已声明的非 `settingsTest` 命令。宿主按间隔静默轮询该命令，**不传递 `document` 或 `terminals`**，超时为 2 秒，若插件当前正忙于执行用户命令则自动跳过本轮而不堆积队列，且轮询期间不闪烁侧边栏运行状态。轮询响应不得包含 `edits`、`preview` 或 `terminal`。
- `onClick`（可选）：必须指向已声明的非 `settingsTest` 命令；设置后状态栏项支持鼠标悬停高亮提示与左键点击直接触发该命令。
- `intervalSeconds`（可选）：默认 `2`，合法范围 `1`–`300` 秒；插件也可在响应中返回 `intervalSeconds` 按用户配置动态调整下次轮询间隔。
- `placeholder`（可选）：首次采样完成前的占位文本（无控制/零宽格式字符，显示宽度不超过 40 列）。
- `priority`（可选）：`-100` 到 `100`，数值越大在窄终端下越优先保留。
- 响应对象可含 `statusBar`：`text`（必填，单行 UTF-8，无控制/零宽字符，≤160 字节且显示宽度 ≤64 列；为空字符串时隐藏）、`shortText`（可选，窄屏紧凑替代文本，≤80 字节且 ≤32 列）、`tooltip`（可选，悬停说明，≤200 字节）、`tone`（可选语义色：`normal` / `muted` / `accent` / `success` / `warning` / `danger`）与 `intervalSeconds`（可选 `1`–`300`）。仅当可见文本或色调变化时宿主才重绘界面；用户保存插件配置后会立即触发一次刷新。极窄窗口下状态栏项自动降级为 `shortText` 或省略，绝不遮挡左侧 Git/插件状态与右侧行列号。旧宿主未支持 `statusbar.v1` 时会拒绝含 `statusBar` 字段的清单，需要升级宿主。

[System Monitor](../plugins/system-monitor)（以及 Python 参考示例 [examples/system-monitor](../examples/system-monitor)）声明 `permissions: ["system.metrics"]` 与 `systemMetrics.diskPathsSetting: "disk-paths"`，在底部状态栏常驻显示 CPU、内存和磁盘占用率，点击即可在右侧打开只读 Markdown 系统监控仪表盘（支持总览进度条、每核 CPU、内存细分、挂载磁盘卷与可配置刷新/告警阈值）。在本地工作区保留原生采集（macOS 下直接在现有 Seatbelt 沙箱内通过 Mach 接口与 `statvfs`/`df` 采集，Linux 下在 Landlock 只读策略中开放全局 `/proc/stat`、`/proc/meminfo`、`/proc/loadavg`）；连接到 Remote-SSH 时，宿主自动通过远端 `sunbook --server` 的 `sys.metrics` RPC 采集目标服务器指标并通过 `hostMetrics` 注入，面板与 tooltip 自动标注 `[SSH: <host>]`，且远端指标不可用时显式展示 `N/A` 与原因而不静默回退到本地机器指标。

### 行内幽灵文本代码补全（可选能力 completion.inline.v1）

宿主初始化时声明 `completion.inline.v1`。需要提供 AI 或本地行内补全（Ghost Text）的插件须在清单中同时声明 `"completion.inline"` 权限与顶层 `inlineCompletion` 配置对象：

```json
"permissions": ["completion.inline", "network"],
"inlineCompletion": {
  "command": "inline-complete",
  "debounceMs": 400,
  "maxPrefixBytes": 12288,
  "maxSuffixBytes": 4096,
  "languages": ["go", "python", "typescript"]
}
```

- `command`（必填）：必须指向已声明的普通命令（不得为 `settingsTest`、`statusBar` 或带 `toolbar` 按钮的命令）；宿主不将其暴露在 F1 插件命令列表中，而是由编辑器防抖或 `Alt+\`（`Inline Completion: Trigger`）静默调度。
- `debounceMs`（可选）：默认 `400`，合法范围 `150`–`3000` 毫秒。
- `maxPrefixBytes`（可选）：光标前窗口字节上限，默认 `12288`（`256`–`65536`）；`maxSuffixBytes`（可选）：光标后窗口字节上限，默认 `4096`（`0`–`32768`）。宿主按 UTF-8 字素边界裁剪，不会发送整篇大文件。
- `languages`（可选）：留空表示所有语言，否则最多 64 个小写语言标识。
- 隐私与安全边界：未信任/只读工作区默认禁用；默认排除 `.env`、`.env.*`、`*.pem`、`*.key`、`id_rsa*`、`id_ed25519*`、`*secret*`、`*credentials*` 与 `*.plugin-settings.json`（可通过 `inlineCompletionExclude` 配置追加）。用户可在 Settings → Code Completion… 一键开关。
- 调用与异步轮询：宿主通过 `execute` 传入 `inlineCompletion` 上下文（`path`、`language`、`version`、`line`、`column`、`prefix`、`suffix`、`triggerKind`、`requestId`），不传 `document` 与 `terminals`，单次超时 2 秒；若插件正在执行用户命令则返回忙并静默跳过。耗时 HTTP 模型调用应在插件后台线程执行，新 `requestId` 自动取代旧任务并立即返回 `{"pending":true}`，宿主约每 150ms 静默轮询（默认总等待上限 12 秒，期间状态栏显示 `Completing…`，用户按键立即取消；若插件在清单 `settings` 中显式声明了整数类型的 `timeout-seconds` 设置，宿主会将总等待上限对齐为 `timeout-seconds + 2` 秒，并限制在 `12`–`62` 秒之间）。
- 响应对象：`{"inlineCompletion":{"items":[{"text":"return err\n}"}]}}`，最多 3 条候选；每条 `text` 须为合法 UTF-8，无 NUL 与不安全控制/零宽格式字符（仅允许 `\n` 与 `\t`），上限 8 KiB、32 行，不得与 `edits`、`preview`、`terminal` 或 `statusBar` 同时返回。

[AI Complete](../examples/ai-complete)（以及零依赖原生 Go 版本 [plugins/ai-complete](../plugins/ai-complete)）是官方行内补全插件，支持 `auto` / `fim` / `chat` 模式（OpenAI-compatible `/v1/completions`、Ollama `/api/generate` 与 `/api/chat`、Chat Completions `/v1/chat/completions`）、推理模型 `<think>` 清洗、本地 32 条 LRU 缓存、后台线程非阻塞轮询与连接测试。

### 声明式外部语言服务器插件（`runtime: "declarative"` + `lsp.server`）

为支持按需导入 `rust-analyzer`、`clangd`、`jdtls` 等标准 stdio 语言服务器，插件清单支持 `"runtime": "declarative"` 与 `"lsp.server"` 权限，通过顶层 `languageServers` 数组声明外部语言服务，无需运行常驻插件子进程：

```json
{
  "id": "lsp-rust",
  "name": "Rust (rust-analyzer)",
  "version": "1.0.0",
  "apiVersion": 1,
  "runtime": "declarative",
  "permissions": ["lsp.server"],
  "languageServers": [
    {
      "id": "rust",
      "command": "rust-analyzer",
      "commandSetting": "command",
      "argsSetting": "extra-args",
      "extensions": [".rs"],
      "languageId": "rust",
      "commentPrefix": "//",
      "initTimeoutSeconds": 30,
      "settingBindings": {
        "rust-analyzer.checkOnSave": "check-on-save"
      }
    }
  ],
  "settings": [
    {"id": "command", "title": "rust-analyzer Command", "type": "string", "default": "rust-analyzer"},
    {"id": "extra-args", "title": "Extra Arguments", "type": "string", "default": ""},
    {"id": "check-on-save", "title": "Cargo Check on Save", "type": "boolean", "default": true}
  ]
}
```

- **安全与信任边界**：与内置 `gopls` / `pyright` / `typescript-language-server` 一致，外部 LSP 需要读取工作区与系统工具链，不运行在插件沙箱内，且**绝不在未信任/只读工作区启动**。审核弹窗会列出每条语言服务器的完整命令、参数和扩展名。
- **模板变量与 Remote-SSH**：`args` 中仅支持 `${workspaceRoot}` 与 `${cacheDir}` 两个安全模板变量（不经 Shell 展开），由实际执行主机（本地或 Remote-SSH 远端）自动展开并创建独立缓存目录（例如 `jdtls` 的 `-data ${cacheDir}`）。本地插件允许 `./binary` 相对路径（校验不逃逸插件目录且无符号链接）；Remote-SSH 模式下要求使用远端 `PATH` 或绝对路径。
- **动态热启停、多 LSP 并行协作与设置联动**：启用、禁用、重启或修改 `Plugins → Configure…` 中的配置项后，宿主会自动启动或重启受影响的 LSP 客户端，并实时作用于已打开的匹配标签页。同一文件支持多个声明式插件或 `servers` 并行绑定（单插件内多个 `languageServers` 也可共享扩展名）：宿主按 `priority`（降序）> 插件优先于内置 > 插件 ID 字典序排序，诊断按 server 独立分桶与 MarkSet 命名空间隔离，`hover` / `completion` / `definition` / `references` / `codeAction` 并行聚合，`formatting` / `rename` / `documentSymbol` / `inlayHint` 路由至首个支持该能力的最高优先级服务器；可通过可选字段 `"priority"`、`"exclusive": true`（截断后续低优先级服务器）和 `"disabledCapabilities": ["documentFormattingProvider"]` 精确控制协作边界。
- **官方语言插件**：仓库 [plugins/lsp-rust](../plugins/lsp-rust)、[plugins/lsp-clangd](../plugins/lsp-clangd) 与 [plugins/lsp-java](../plugins/lsp-java) 提供开箱即用的 Rust、C/C++ 与 Java 声明式插件，可直接通过 `Plugins → Local…` 导入，也可由 `pluginpack` 打包为单一全平台通用 ZIP。

### Remote-SSH 插件协同能力（`workspace.context.v1` / `host.metrics.v1` / `network.proxy.v1`）

插件始终在客户端本机受沙箱隔离运行（无需在远端服务器部署插件），同时宿主通过以下版本化可选能力与 Remote-SSH 远端协同：

- **工作区上下文（`workspace.context.v1`）**：宿主在 `execute` 参数中附带 `workspace: {isRemote, host, os, arch, root, generation}`，插件可据此区分本地与 Remote-SSH 目标并在同一 SSH 主机重连导致 `generation` 递增时失效自身采样缓存（Go SDK：`ctx.Workspace`，Python SDK：`plugin.workspace`）。
- **宿主指标注入（`host.metrics.v1` + `system.metrics` 权限）**：声明 `"system.metrics"` 权限的进程插件在连接 Remote-SSH 时，由宿主经远端 `sys.metrics` RPC 采集并注入 `hostMetrics` / `hostMetricsError`；本地原生进程插件仍保持直接 OS 采集（保留 macOS CGo Mach 每核采样）。清单可选配置 `"systemMetrics": {"diskPathsSetting": "<stringSettingId>"}` 将用户配置的挂载点传递给宿主。
- **可选 SSH 远端网络路由（`network.proxy.v1`）**：声明 `"network"` 权限且用户显式配置 `use-ssh-network: "yes"`（默认 `"no"`）时，宿主在客户端本机启动仅监听 `127.0.0.1:0` 且带随机认证令牌的临时 HTTP/CONNECT 代理，并通过 `execute` 的 `networkProxy` 传入（底层的 TCP 连接通过远端 `sunbook --server` 的 `net.dial` 发起），从而在保持插件本机沙箱不变的前提下访问仅在远端内网或远端 `127.0.0.1`（如远端 Ollama）可达的 AI 服务。代理令牌绝不写入日志或错误提示。
- **按 SSH 主机隔离插件配置**：在 Remote-SSH 下打开 `Configure…` 默认编辑当前主机的覆盖项（可在顶部 `Scope` 项切换到 Global 或一键 `Reset SSH Host Overrides`），以 `hostOverrides` 结构保存于 `0600` 权限的 `.plugin-settings.json` 中，适合为不同服务器分别指定 LSP 二进制路径、监控磁盘挂载点或 AI 端点。
- **远端 LSP 与终端增强**：远端 LSP 的 stderr 经限速环形缓冲实时回传至 `Check Language Server…` 与健康日志；`Check Language Server…` 在 Remote-SSH 下异步调用 `host.lookPath` 探测远端二进制是否存在；远端终端 `pty.inspect` 同步支持 OSC 标题回退识别运行在远端的 AI Agent；`Install Plugin Folder` 在 Remote-SSH 下始终以本地目录为基准解析相对路径。
