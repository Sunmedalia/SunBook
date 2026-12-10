# Changelog

## 0.6.8

- **ADE 模式（Agent Development Environment）与多泳道并行复用（`internal/ui` / `internal/git` / `internal/config` / `internal/daemon` / `internal/review` / `cmd/sunbook`）**：
  - **IDE / ADE 一键切换与 3 列 Agent 驾驶舱**：新增顶栏模式胶囊、命令面板（`view.mode.toggle`）、快捷键 `Ctrl+K A` 以及 CLI 启动参数 `--ade` / `--ide`，一键在经典 IDE 与 **ADE 三栏布局**（左侧可折叠 Sessions 树、中央多泳道并行 Agent 工作区、右侧 Overview / Agent Review / Diff / Terminal 检查器）间无损切换，自动保留并还原 IDE 窗格布局状态。
  - **多泳道（Multi-Lane）并行编排与动态布局**：支持最多 4 条并行 Agent 泳道（`Ctrl+K N` 新建、自动随终端宽度在 1 / 2 / 3 / 4 分栏间切换并窄屏优雅回退、`Alt+1..4` / `Ctrl+K [` / `]` 切换、`Ctrl+K Z` 或 `Ctrl+K M` 单泳道缩放、`Ctrl+K W` 关闭、`Ctrl+K S` / `Ctrl+K I` 切边栏与检查器、`Ctrl+Q` 在 Agent 焦点下直出），状态条实时汇总运行态、待审批徽标与每泳道改动统计；多泳道标签栏在窄屏/侧栏展开时按比例公平分配宽度。
  - **Git Worktree 隔离泳道与一键收口（`internal/git/worktree.go`）**：原生封装 `git worktree` 生命周期管理（创建隔离分支工作树、状态检查、Dirty 防护、`Merge back to main` 与清理），可直接在 ADE 中为泳道创建独立 worktree 并行开发，工作树根目录支持在 `ade.worktreeBaseDir`（Settings → Code & AI）就地配置校验；支持对 Agent Review 变更文件进行键盘导航（`↑`/`↓`/`j`/`k`/`Enter`）并点击直达对应文件的 Diff 审核视图。
  - **后台守护进程与配置持久化**：扩展 `config.ADEConfig`（`defaultMode` / `sidebarWidth` / `inspectorWidth` / `inspectorTab` / `worktreeBaseDir` / `lanes`）及 `daemon` 会话布局持久化，会话重连后完整恢复 ADE 模式与多泳道上下文。
- **Windows 原生 Agent Harness 全面性能优化与加固（`internal/agent` / `internal/search` / `internal/acp` / `internal/editor` / `internal/workspace` / `internal/ui`）**：
  - **直连 `CreateProcessW` + Windows Job Object + IOCP 进程树管控（`runner_windows.go` / `cmd_direct.go` / `win_pathcache.go`）**：本地 Agent 命令改走直接命名管道与进程树隔离，简单命令直接解析 `PATHEXT` / `PATH` 跳过 `cmd.exe` 启动开销；通过 Job Object + IOCP 精确追踪子孙进程，及时清理持管道孤儿孙进程并在超时/取消时整树终止；修复重叠 I/O 退出的 IOCP 安全排空，避免阻塞挂起；智能检测并转码 UTF-8 / UTF-16 / 系统代码页输出，注入 `PYTHONUTF8=1`。
  - **16 分片 CLOCK 工作区搜索缓存与递归 `ReadDirectoryChangesW`（IOCP）监听（`internal/search/cache.go` / `watch_windows.go`）**：新增有界内存文件树与文件内容缓存，Windows 下采用单句柄递归 `ReadDirectoryChangesW` + IOCP 实时失效并兼容 8.3 短路径/符号链接规范键，重复搜索与文件列表热命中免除重复 `rg.exe` 进程拉起与 NTFS 遍历；同步接入写入与文件监听直通失效。
  - **只读低风险命令并行批执行、无弹窗子进程与防杀软原子保存**：主循环与子代理均支持将相邻只读工具与低风险只读 `run_command` 合并为有界并行批次（最多 8 并发），同时保持写操作严格串行；扩展 Windows `cmd` / PowerShell 命令风险分类；外部 ACP 与后台工具进程自动附加 `CREATE_NO_WINDOW` 与 `KILL_ON_JOB_CLOSE` Job Object；Windows 原子重命名增加针对杀软/索引锁定的指数退避重试。

## 0.6.7

- **Pi 风格无界 Harness 主循环、实时运行中 Steering / Follow-Up 与多维语义护栏（`internal/agent/harness` / `internal/agent/tools` / `internal/config` / `internal/ui` / `cmd/sunbook`）**：
  - **默认不限步数与统一预算门禁**：`nativeAgent.maxStepsPerTurn` 默认改为 `0`（Unlimited），取消旧的 100 步硬封顶（支持 `0` 不限或 `1–10000` 可选上限），并在 TUI 修改 `Max Steps / Turn` 与 `Max Cost / Turn` 后立即热生效；所有模型调用（主循环、主动/应急 AutoCompact 与子代理普通步骤/重试/收尾总结）共享同一份原子费用计数，统一在每次发起模型请求前检查步数与 USD 预算。
  - **运行中实时 Steering（`Enter`）与 Follow-Up（`Alt+Enter`）双队列**：Native Agent 运行期间无需中断重启即可随时输入纠偏或排队后续任务——`Enter` 触发 Steer 跳过本批尚未开始的工具并补齐合法合成 `tool_result`，在下次模型请求前（包含 AutoCompact 结束后）即时注入转向；`Alt+Enter` 排队 Follow-Up 在当前任务自然收口后无缝续跑；队列关闭与投递原子化无丢消息竞态，写盘失败自动回插队首，`Esc` 取消或预算暂停时自动将未消费草稿连同固定附件（`pinnedChips`）一并还原到输入框，并在活动状态条实时展示 `steer` / `queued` 数量。
  - **低误报三轨语义循环护栏与单轮压缩防抖动**：升级 `DoomLoopDetector` 为三轨检测——(A) 跨无关成功调用的失败模式持久窗口（基于退出状态与归一化诊断正文哈希，规整易变耗时、时间戳、内存地址与随机临时目录后缀，不误伤推进中的测试修复）、(B) 同 `mutationEpoch` 只读空转检测（文件改动或上下文压缩后自动开启新 epoch）、(C) 短周期精确调用循环检测（周期 2–4）；同时新增单轮全量压缩防抖动护栏（第 3 次提示收敛、第 5 次安全暂停）。
  - **Subagent 软收尾总结与无头 CLI 熔断参数**：子代理步数默认提升至 `16`、上限 `32` 并接入语义循环护栏，步数耗尽或触发护栏时（预算允许范围内）自动追加一次无工具总结请求产出最终报告而非丢弃调研结果；无头 CLI（`--agent-run`）新增 `--agent-max-steps`、`--agent-max-cost` 与 `--agent-timeout` 参数（超时返回规范退出码 `2`）。

## 0.6.6

- **Native Agent Prompt Caching、大上下文与三阶段 AutoCompact 引擎（`internal/agent/harness` / `internal/agent/llm` / `internal/config`）**：
  - **高命中率 Prompt Caching 架构**：重构 System Prompt 为稳定可缓存前缀（角色说明、工具协议与固定环境元信息）与会话级静态 RepoMap 快照，动态工作区上下文统一改为每轮独立 User 消息注入；工具定义按名称确定性排序，自动为 Anthropic（双断点 + `5m`/`1h` TTL）、OpenAI（`prompt_cache_key`）与 DeepSeek 保持字节级稳定前缀；实时计算并在底部状态栏展示缓存命中率。
  - **大上下文窗口配置与三阶段 AutoCompact**：默认上下文窗口按主流模型升级（200k–1M，未知模型保守默认 128k），支持 Provider / Model 级自定义 `contextWindow`、`maxOutputTokens`、`compactionThreshold`、`autoCompactKeepRecent` 与 `promptCacheTTL`，以及统一的有效输入/输出预算核算（`effectiveBudgets`）；AutoCompact 升级为三阶段策略（Stage 1 零损耗旧工具结果微压缩、Stage 2 异步前置结构化摘要压缩并实时响应取消、Stage 3 上下文超限紧急重试压缩），并通过并发快照隔离彻底消除运行期热更新配置竞态。
  - **文件工具提效与安全加固（`internal/agent/tools` / `internal/agent` / `internal/ui`）**：`read_file` 新增 `ranges` 多段同调与大文件 `outline` 符号大纲模式；`write_file` 新增 `create_only` 与 `append` 模式及条件原子写入 CAS（`WriteWorkspaceTextChecked`），防止二进制/不可读文件被误覆写及并发写入丢失更新；`edit_file` 支持 `edits` 批量编辑并返回最新行哈希减少二次读取；严格锁定 `ask` 模式为纯只读工具边界（拒绝 `run_command`）。
- **Agent 对话面板、交互控制与配置中心体验升级（`internal/ui` / `internal/agent/llm`）**：
  - **极简输入区、同行遥测条状图与模式升级**：将 `code` 模式重命名为 `auto`（并保持旧配置向后兼容），新增 `bypass` 自动放行模式并将 `ask` 纳入底部模式选择器；输入框升级为默认 2 行极简无干扰设计，将 `Mode`、`Model`、`Effort` 下拉选择器与左对齐 `CTX` / `Cache` 彩色条状图统一排布在输入框下方同一行（`CTX` 与 `Cache` 位于 `Effort` 右侧，极窄面板自动折行保底）；`Hist` 顶栏按钮更名为 `History`。
  - **可点击在线模型拉取与优化的配置中心**：新增各 Provider 在线模型列表拉取（`/v1/models`、Gemini `/v1beta/models`、Ollama `/api/tags`，带缓存与过滤），点击底部 `Model` 药丸直接弹出可点选的模型选择弹窗；重构 **Agent Control Center** 配置流，将 **Providers** 精简为按当前选中 Provider 呈现的直观表单（状态徽章、一键配置 API Key、拉取/点选模型、测试连接）并在 **Harness** 标签内支持直接调节上下文窗口与自动压缩参数。
  - **思考链与最终结果清晰视觉区分、权限弹窗可重开与全区复制**：思考链卡片改用柔和斜体缩进样式，最终回答采用高对比度左边框与清晰分段样式并彻底消除重复 Result 展示；支持鼠标拖拽选中复制 Agent/Harness 面板内任意文件路径、代码片段与日志；权限审批弹窗失焦或被外部点击收起后，可通过状态栏徽标、面板顶栏 `Approve` 按钮、输入区上方提示条或 `Ctrl+K P` 一键重新打开。
- **外部 ACP Agent 智能启动、会话历史与动态配置选项（`internal/acp` / `internal/ui`）**：
  - **外部 ACP 自动解析与回退启动**：启动 Claude Code / Codex / Gemini 等外部 ACP 适配器时自动识别新版命令别名（如 `claude-agent-acp` / `codex-acp`）并在未全局安装时透明回退 `npx -y` 自动拉起，显著减少 `executable file not found in $PATH` 启动失败。
  - **外部 ACP 会话历史与动态 `configOptions` 药丸**：同时接入 ACP 协议 `session/list` / `session/load` 与带哈希防碰撞校验的本地工作区快照存储，支持打开 `History` 浏览、恢复与删除外部 ACP 历史会话；加载失败时自动隔离为只读 `SNAPSHOT` 视图且在加载期间阻止误发送，删除当前活跃会话快照后不会在退出或更新时重新复活；在外部 ACP 底部状态栏动态渲染 Agent 上报的 `configOptions`（如 Codex 的 `reasoning_effort` / `model` 等）可直接点击切换。

## 0.6.5

- **Agent UI 全面重构：对话体验、消息分层、思考链与工具调用卡片（`internal/ui` / `internal/agent/harness`）**：
  - **面板顶栏、实时活动栏与多行软换行输入区**：顶栏集成可点击 Mode 药丸、连接状态徽章与 `Agent` / `Hist` / `New` / `Skills(N)` / `MCP c/t` / `Cfg` / `Review(N)` / `Stop` / `⤢` 最大化按钮；活动回合显示 1 行 **Live Activity Bar**（当前步骤、工具数与耗时）；输入区支持 CJK 宽字符安全软换行、`↑`/`↓` 视觉行与输入历史回溯、上下文占用率进度条、可点击 `Effort` 药丸及带分类徽章的 `@`/`/` 补全弹层；Transcript 新增 `Tab`/`Shift+Tab`、`n`/`p`、`o`（完整/溢盘输出检查器）、`c`/`y` 复制、`t` 全局思考链开关、`h` 历史会话、`d` Review 与 `i` 返回输入快捷键。
  - **消息卡片分层与流式思考链**：User 浅底色气泡 + 上下文 Chip + 时间戳、Assistant 流式光标 `▍` 与单回合 Token/Cost 脚注、Plan 可视化进度条卡片、语义分级 System 块与空会话 Welcome 卡片；思考链支持推理阶段实时滚动展开与计时，并在正文或工具调用开始时按策略（`stream_collapse` / `collapsed` / `expanded`）自动折叠为耗时与行数摘要（尊重用户手动展开/折叠状态，兼容 `redacted_thinking`）；工具调用卡片按 Read / Search / Edit / Execute / MCP / Subagent 分类着色、自动脱敏敏感参数、支持位置跳转与 `SpillPath` 完整输出查看。
  - **左右分栏历史会话浏览器与无损回放（`internal/ui/agent_history_ui.go`）**：新增分栏式 **Session History** 弹窗（左侧实时检索，右侧带缓存完整对话预览），支持 **Resume / Fork / Rename / Delete / New**，基于 JSONL `ActiveLineageNodes()` 无损恢复历史 User、Thinking、ToolCall+Result、Assistant、Compaction、Checkpoint 与累计 Token/Cost，并在删除会话时同步清理检查点索引。
  - **5 标签分栏 Agent Control Center（`internal/ui/agent_config_ui.go`）**：将 Native Agent 配置升级为 `Providers` / `Harness` / `Skills` / `MCP` / `ACP & Hooks` 五标签分栏控制中心，支持自定义 OpenAI-Compatible Provider 向导、模型预设、测试连接、Skill 启停/新建/重载、MCP 增删改/密钥绑定/测试/重连/日志查看与配置热重载，并与 Settings 标签页及命令面板打通。
- **多作用域 Skills 引擎与完整 MCP（Tools + Resources + Prompts）支持（`internal/agent/skills` / `internal/agent/tools` / `internal/config` / `cmd/sunbook`）**：
  - **多目录 Skills 自动发现与 `load_skill` 工具**：按确定性优先级扫描 `.sunbook/skills` > `.agents/skills` > `.claude/skills` > `<configDir>/skills` > `~/.agents/skills` > `~/.claude/skills` > `extraDirs`（支持 Remote-SSH 工作区），零依赖 YAML Frontmatter 解析、64 KiB 正文保护与附属资源索引；内置只读 `load_skill` 工具并在模型调用入口严格执行 `disable-model-invocation`，同时保留用户显式 `/skill`、`/<skill-id>` 与 `@skill:` 路径。
  - **完整 MCP 协议、热重载与纵深安全**：完整支持 **Tools（含 `ReadOnlyHint` 注解）+ Resources（`mcp_read_resource` 与 `@mcp:<server>/<uri>`）+ Prompts（保留大小写的 `/mcp:<server>:<prompt>`）**；支持全局 `config.json` 与受信任工作区 `.sunbook/mcp.json` / `.mcp.json`（只读工作区及未受信任的默认 `--agent-run` CLI 自动阻断，CLI 新增 `--agent-trust-workspace-mcp` 显式 opt-in）；`MCPManager` 支持单调修订号有序热重载、断开取消在途握手、会话关闭生命周期拦截、Stdio API Key 环境变量剥离、32 KiB Stderr 环形日志、`0600` `.agent-secrets.json` 按来源/工作区/连接目标绑定的 MCP 凭据隔离，以及工作区 MCP 配置文件 Watcher 自动缓存刷新。

## 0.6.4

- **内置原生 AI 编程 Agent 与 Harness 运行时（`internal/agent` / `internal/acp` / `internal/ui` / `internal/config` / `cmd/sunbook`）**：
  - **纯 Go 原生多 Provider LLM 客户端与流式引擎（`internal/agent/llm`）**：内置 Anthropic Messages、OpenAI Responses API、OpenAI Chat Completions 与 Google Gemini 流式客户端，预置 `anthropic`、`openai`、`gemini`、`deepseek`、`ollama` 五大 Provider 及最长前缀模型计费；支持扩展思考块往返（Anthropic 逐块 thinking signature / `redacted_thinking` 与 Gemini `thoughtSignature`）、Prompt Caching、请求体空闲超时、断流检测与自动重试、工具参数 JSON 校验、敏感 Header 脱敏以及按需 SSH 远端网络代理（不静默回退直连）。
  - **Agent Harness 引擎、工具链、会话/检查点与安全加固（`internal/agent/harness` / `internal/agent/tools` / `internal/acp`）**：支持 `code` / `plan` / `ask` / `review` 四种模式、基于 Tree-sitter 的仓库地图（RepoMap）、自动/手动上下文压缩（`compactionThreshold`）、可恢复的工作区 JSONL 会话、按会话隔离的文件与分支检查点回滚、受只读白名单约束的子代理（`spawn_subagent`）、生命周期钩子（`PreToolUse` / `PostToolUse` / `PostEdit` / `Stop`，非零退出 fail-closed，`"ask"` 触发真实权限审批）及 MCP Server 客户端（Stdio 单读协程与 Streamable HTTP SSE + `Mcp-Session-Id`）；内置文件系统（保留 CRLF/UTF-8 BOM、Hashline 精准定位编辑）、搜索、Git、LSP 自动校验与命令执行工具，严格实施 `PathGuard`、敏感文件策略、精细化命令风险分类（高风险命令永不自动放行）、只读工作区拒写、进程组超时清理、API Key 环境变量剥离与可选 macOS Seatbelt 沙箱。
  - **TUI 配置向导、无头 CLI 与标准 ACP v1 服务端（`internal/ui` / `internal/agent/acpserver` / `cmd/sunbook`）**：在 Agent 面板与 Settings 中新增 **Configure SunBook Native Agent…** 向导（API Key 独立写入 `0600` 权限的 `.agent-secrets.json` 而不污染 `config.json`，支持连接测试、会话恢复与检查点回滚）；新增无头单轮执行 CLI（`--agent-run` / `--agent-mode` / `--agent-provider` / `--agent-model` / `--agent-auto-approve` / `--agent-json`，规范区分 `0` 完成 / `1` 错误 / `2` 取消或超限退出码）与标准 ACP v1 stdio 服务端（`sunbook --acp-serve`）。
- **Settings TUI 升级为全窗格工作区标签页（`internal/ui` / `internal/config`）**：
  - **工作区标签页（`⚙ Settings ×`）与双栏可操作界面**：取代原 `64×11` 紧凑弹窗，升级为与代码文件并列的全窗格工作区标签页（复用面包屑高度，支持 `Ctrl+Tab` 切换、`Ctrl+W`/`Esc` 关闭与标签栏点击，不注入伪文档）；新增 **2 行分类标签栏**（`All`、`Appearance`、`Editor`、`Code & AI`、`Tools & Remote`、`Plugins & System` 6 大分类，带实时计数、`• Modified N` 徽标与三档自适应宽度标签）、顶部快捷工具栏（`config.json`、`Split JSON`、`Reload`、`Doctor`、`Expand`）与宽屏双栏列表 + Inspector 控制面板（窄屏自动回退单栏）。
  - **42 项配置就地编辑、跨分类实时搜索与隐藏文件安全保护**：支持键盘（`Space`/`Enter`/`←`/`→`/`-`/`+`/`r`）与鼠标单击就地切换开关、单选枚举卡片与数值步进/预设芯片而不关闭面板；新增 `tabSize`（1–16）、`insertSpaces`、`autoPairs`、`restoreSession`、`terminalScrollback`（500–100000）直接配置与原子持久化，并扁平化常用子菜单选项；支持 `/` / `Ctrl+F` 跨分类相关性排序搜索、`m` 筛选已修改项、外部 `config.json` 热重载实时刷新（含无效 JSON 错误反馈）、与实时预览选择器无缝往返，以及在侧栏/面板聚焦、命令面板与窄短窗格下的隐藏文档防误写护栏。

## 0.6.3

- **原生 ACP（Agent Client Protocol）AI Agent 集成与多文件 Diff 审阅流（`internal/acp` / `internal/review` / `internal/ui` / `internal/remote` / `internal/daemon` / `internal/config`）**：
  - **零新增依赖的原生 ACP v1 客户端**：新增 `internal/acp` 16 MiB 有界 NDJSON JSON-RPC 2.0 协议层、选择性顺序/并发分发（`session/update` 严保序，`request_permission`/`fs/*`/`terminal/*` 并发且写盘指纹登记与 UI 状态严格线程隔离）、跨平台进程组优雅退出与孤儿子进程清理；新增严格规范化符号链接路径牢笼（`PathGuard`，禁止越界与写 `.git/` 元数据）及 `sensitiveFilePolicy`（`"confirm"` / `"block"` / `"allow"`，覆盖 `.env*`/`*.pem`/`*.key`/`id_rsa*` 等）。内置 `claude`、`gemini`、`codex`、`opencode`、`goose` 预设，`sunbook --doctor` 支持本地与远端探测。
  - **ACP Agent 面板、上下文注入与独立权限审批浮层**：新增右侧可拖宽 ACP 面板（`Ctrl+Shift+A`）、可点击 Context Chips（文件/多光标选区/诊断）、`@` 附加文件与 `/` Slash Commands、流式 Markdown / 思考块 / 可折叠工具卡片（`Tab`/`Shift+Tab` 导航），以及独立高优先级 FIFO 权限审批浮层（含词级 diff 预览、`y`/`a`/`n` 快捷审批、`Esc` 最小化与 `Ctrl+K P` 重开）。Remote-SSH 通过 `acp.open`/`acp.close`/`acp.stderr` 复用通道在远端托管 Agent 并支持断线 `session/load` 恢复；后台守护进程分离后持续运行活跃轮次并在空闲停止/自更新时保护。
  - **纯 Go Myers Diff 引擎与多文件 Agent Diff 审阅视图（`Ctrl+K R`）**：新增 `internal/review` 线性空间 Myers Diff（50k 行 / 4 MiB 安全回退、共享词级行内差异）与多源聚合审阅视图，统一承接 ACP `fs/write_text_file`、结构化 `tool_call` diff、本地/Remote-SSH 文件监听与 Git 工作区变更；支持 Unified/Side-by-Side 视图切换（`v`）、基线切换（`b`：**Agent Turn** ↔ **Git HEAD** ↔ **Git INDEX**）、逐块/逐文件 Accept/Reject/Undo（`y`/`r`/`a`/`x`/`u`）、就地编辑（`i`）、脏缓冲区冲突解决（`[l]` Load Disk / `[m]` Keep Mine / `[c]` Compare）；全链路实施原始磁盘字节哈希与存在状态并发校验、非 Git 与未跟踪（`??`）未知基线 fail-closed 保护、结构化 `tool_call` diff 基线恢复以及按文件单调序列号丢弃过期异步监听回调。
- **非阻塞浮动查找替换、LSP Snippets、Overview Ruler、Tree-sitter Sticky Scroll 与高感知 LSP 升级（`internal/editor` / `internal/lsp` / `internal/syntax` / `internal/text` / `internal/ui` / `internal/config`）**：
  - **浮动文件内查找与替换（`Ctrl+F` / `Ctrl+H`）**：编辑区右上角智能避让浮层，支持大小写（`Alt+C`）、整词（`Alt+W`）、正则（`Alt+R` 含实时校验与零宽推进）、选区内查找（`Alt+L`，由 `MarkSet` 锚定）、`Alt+Enter` 多光标全选（自动展开折叠，上限 2,000）、>256 KiB 异步快照搜索、行内虚拟替换预览（支持 `$0`/`$1`/`\n`/`\t`）及原子 Replace All（`Alt+A` / `Ctrl+Alt+Enter`）。
  - **LSP 3.17 Snippet Tabstops 会话**：声明 `snippetSupport` 与 `insertReplaceSupport`，新增两阶段 TextMate/LSP Snippet 解析器与 `MarkSet` 动态重力会话，支持默认占位符、多光标实时镜像编辑、嵌套占位符裁剪、`${1|a,b,c|}` 交互式选项浮层、标准变量（`TM_*`/`CLIPBOARD`/`CURRENT_*`）与嵌套会话栈。
  - **Scrollbar Overview Ruler 与 Tree-sitter Sticky Scroll**：在现有 1 列滚动条上合成渲染诊断、查找匹配、光标、LSP 符号高亮与 Git 变更块（`overviewRuler` 默认开启）；基于 11 种内置 Tree-sitter 语言提取语义容器作用域在顶部固定展示（单调不动点防抖、跨视口高亮缓存、点击跳转记录 `jumpList` 与 `reveal()` 顶部补偿，支持 `stickyScroll` 与 `stickyScrollMaxLines` 1–8 配置）。
  - **高感知 LSP 体验**：新增 `$/progress` 状态栏进度指示、`textDocument/documentHighlight`（150ms 空闲防抖、Read/Write 区分与 Overview Ruler 投射），以及 `textDocument/implementation`（`Ctrl+K I`）与 `textDocument/typeDefinition`（`Ctrl+K T`，含 `LocationLink.targetRange` 回退）。
- **文档全面升级**：全面重构 `README.md`，补齐原生 ACP Agent、多文件审阅、现代编辑与 Multi-LSP、Remote-SSH 文件监听与端口转发及全部官方插件文档。

## 0.6.2

- **Windows 原生插件完整支持与自动平台识别（`internal/plugin` / `internal/toolpath` / `internal/ui` / `plugins` / `sdk/go` / `cmd/pluginpack`）**：
  - **插件商店与运行环境自动识别**：`StorePlugin.ResolveArtifact` 优先精确匹配 `GOOS/GOARCH`，并在 `windows/arm64` 缺少原生条目时自动回退匹配 `windows/amd64`；Windows 相对插件/LSP 入口优先自动解析为同目录原生 PE `.exe`（拒绝自动解析 `.cmd`/`.bat` 防范 BatBadBut）；兼容旧版 `"command": ["python3", ...]` 清单，自动跳过 `WindowsApps` 占位别名并按 `python3` → `python` → `py -3` 探测真实 Python 3，解包 `pyenv-win`/Scoop/`py -3` shim 为具体 `python.exe` 直接启动（补充 Conda `Library\bin`/`DLLs` 路径，直连解释器常驻缓存、动态 shim 仅对确定性非零失败做 45s 短时缓存并随版本环境变量失效）；更新与卸载在 Windows 上增加短暂退避重试规避瞬时文件锁，侧边栏详情准确展示 `process` 隔离边界。
  - **Windows 工具链探测与 BatBadBut 安全加固**：`internal/toolpath` 补充扫描 Windows 常见工具链目录（`npm`、`pnpm`、`Python3*`、`mason\bin`、`scoop\shims`、`pyenv-win`、Conda、`Chocolatey`、`LLVM`、`nodejs` 等）并优先识别 `.exe`/`.cmd`/`.bat`/`.com`；新增 `ResolveRequest.DisallowBatch`（插件 worker、`git`、`rg` 跳过批处理与无扩展名 POSIX sh shim）以及 `toolpath.ValidateBatchExec`（本地 LSP、Remote-SSH LSP、外部 formatter 与 `toolmgr` 在调用 Windows `.cmd`/`.bat` 前拦截命令路径与参数中的 `&|<>^%"` 及控制字符，同时放行 `Program Files (x86)` 与含空格/括号路径）。
  - **官方插件 Windows 适配与按 Shell 族投递协议（`shellTexts` / `shellErrors`）**：`TerminalAction` 向后兼容新增可选 `shellTexts` 与 `shellErrors`（支持 `posix` / `powershell` / `cmd` 三族，含宿主与 Go SDK 校验、终端选择器按目标 Shell 预览与不兼容标注、以及 `startIfNeeded` 按 `effectiveShell()` 自动匹配）；`send-to-terminal`（`2.0.1`）适配 PowerShell 单引号与智能引号（`U+2018..U+201B`、`U+201C..U+201F`）、`cmd.exe` `%`/`!` 防展开拒绝、未知 Windows Shell 中文/非 ASCII 双引号兼容、自定义 `agent-patterns` `.exe` 归一化及 `.ps1`/`.bat`/`.cmd`/`.cs` 语法标识；`system-monitor`（`2.2.1`）补充 Windows 盘符配置示例。
  - **6 平台发布流水线与目录门禁**：`cmd/pluginpack` 新增 `verify-catalog` 子命令（校验 6 平台覆盖、Windows `.exe` PE `MZ` 魔数头、Unix 可执行位、ZIP SHA-256 与去重 `SHA256SUMS`）；`plugins-release.yml` 增加 Windows `sunbook.exe --check-plugin` 全量插件验证与 `verify-catalog` 门禁，`Makefile` 新增 `build-plugins-windows`。

## 0.6.1

- **Remote-SSH 远端文件监听与通用端口转发（`internal/remote` / `internal/ui` / `internal/daemon` / `internal/config`）**：
  - **事件驱动的远端文件监听（Remote Watcher）**：在 `ProtocolVersion = 1` 下通过增量能力协商（`watch.v1`）兼容旧版 `sunbook-server`；远端复用 `LocalWatcher` 实现三层优先级目录监听、服务端 Git/Worktree 符号链接解析、主机侧 `WatchEntryKind` 文件类型标注以及 200ms / 256 事件 / 128 KiB/s 突发限流（溢出折叠为 `overflow: true`）。客户端 `RemoteWatcher` 支持 50ms 合并幂等 `watch.sync`、代次隔离（`WatcherID`）、断线重连后自动恢复订阅与合成溢出对账，并将健康状态下的远端轮询放宽至 30s（后台 60s）、降级或断开时立即收紧。
  - **基于多路复用通道的通用 TCP 端口转发与自动探测**：为 `mux.Stream` 新增兼容旧线的 TCP 半关闭（`CloseWrite()`）与即时中断（`FrameReset` + 有界墓碑防重建），在 `AllowTcpForwarding no` 的 SSH 服务器下亦可经 `net.dial` 稳定转发远端环回或内网端口；本地严格仅监听 `127.0.0.1`（`tcp4`），支持自动/指定本地端口、Windows Winsock 与 Unix 端口冲突自动回退、热更换本地端口、重连保留原本地端口（`Active → Paused → Active`）与流量/连接数统计。内置零外部依赖 Linux `/proc/net/tcp{,6}` 与 macOS `lsof` 远端监听端口探测（`net.listPorts`），自动转发严格遵循工作区信任边界并在拨号前/拨号后执行实时对端四元组与 UID 归属校验（支持可传输半关闭状态及服务 `Accept()` 后关闭监听器的场景）。
  - **Remote 侧栏、Ports 管理面板与后台守护进程保护**：新增 Remote 侧栏 `FORWARDED PORTS` / `DETECTED PORTS` 区块、状态栏可点击 `Ports` 徽标、命令面板端口操作、每主机 `ssh.hosts.<host>.forwardedPorts` 持久化与 `ssh.remoteWatcher` / `ssh.autoForwardPorts`（`"off" | "notify" | "auto"`）热重载；后台守护进程分离后保持活动端口转发存活，并在 `--list-daemons`、空闲关闭与在线自更新重启守护进程前拒绝中断存在活动转发端口的会话。
- **通用声明式外部格式化管线、Multi-LSP 路由与 UI 架构模块化（`internal/config` / `internal/workspace` / `internal/lsp` / `internal/remote` / `internal/ui`）**：
  - **声明式外部格式化工具（`formatters` / `formatByLanguage`）**：支持按语言配置多个外部格式化器（`mode`、`lspFallback`、工作区根边界检查、Unix/Windows 进程管理与 `${file}` POSIX 路径语义展开），严格受工作区信任门控；新增 Remote-SSH `format.external` 与请求级 `format.cancel` RPC，在编辑切换或取消时立即终止远端格式化子进程。
  - **Multi-LSP 文档绑定与扇出聚合路由**：语言服务器配置新增 `extensions`、`fileNames`、`languageIds`、`priority`、`exclusive` 与 `disabledCapabilities`；支持单文件绑定多个语言服务器、按客户端分区的诊断汇总、带宽限超时与请求取消的多服务器请求扇出聚合（补全/定义/引用/悬浮/符号等），以及配置热重载时自动协调已打开文档的 LSP 绑定。
  - **UI 架构模块化重构**：从 `App` 拆分 `updaterState`、`searchState`、`explorerState`、`gitState`、`lspState`、`pluginState`、`terminalState` 领域状态；引入 `ModalContent` 接口、`modalKind` 与统一 `closeModal` 生命周期移除全部特化弹窗指针；以 `HitboxRegistry` 统一整帧命中测试与鼠标派发，并新增 `architecture_guard_test.go` 架构守卫测试。

## 0.6.0

- **原生 Windows x86-64（`sunbook.exe`）正式支持**：
  - **内置终端纯 Go ConPTY 引擎与异步无阻塞关闭（`internal/terminal`）**：基于 `golang.org/x/sys/windows` 实现零 CGO 的 `CreatePseudoConsole`、`UpdateProcThreadAttribute`、`CreateJobObject`（`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`）与可取消的 `FILE_FLAG_OVERLAPPED` 命名管道输入端（`CancelIoEx`），确保 `CloseAsync()` 在存在挂起输入写入或活跃子进程时立即返回并在后台干净回收；支持按 `pwsh.exe` → `powershell.exe` → `%COMSPEC%` → `cmd.exe` 自动探测默认 Shell，并支持按远端 PTY 目标 OS 解析 OSC 7 工作目录与 OSC 8 `file:` 超链接。
  - **原生 Win32 剪贴板与系统监控（`internal/clipboard` / `internal/sysmetrics` / `plugins/system-monitor`）**：通过 `user32.dll`/`kernel32.dll`（隐藏 `HWND_MESSAGE` 属主窗口、`CF_UNICODETEXT` 与先分配后清空事务）提供零外部命令依赖的 Unicode 剪贴板读写；使用原生 Win32 API（`RtlGetVersion`、`NtQuerySystemInformation`、`GlobalMemoryStatusEx`、`GetLogicalDriveStringsW`/`GetDiskFreeSpaceExW`、`CreateToolhelp32Snapshot`/`GetProcessTimes`/`GetProcessMemoryInfo`）提供 CPU（含每核）、内存/分页文件、磁盘卷与 Top 3 进程监控。
  - **崩溃可恢复的 Windows 自更新与 `LockFileEx` 文件锁（`internal/updater` / `cmd/sunbook`）**：支持 `sunbook_<ver>_windows_amd64.zip`（单文件 `sunbook.exe` + PE `MZ` 校验）在线自更新；以内核 `LockFileEx` 替代易残留的 `O_EXCL` 锁文件（进程崩溃/强杀后由内核自动释放），并引入持久化原子 JSON 替换日志（`.<exe>.swap.json`）与脱离进程 helper（`--internal-updater-swap`）在两次改名间中断或回滚失败时保持可恢复性与错误透传。
  - **跨 OS Remote-SSH、LSP URI 与工作区路径规范化（`internal/lsp` / `internal/ui` / `internal/remote` / `internal/config` / `internal/workspace`）**：`URIForOS`/`PathForOS` 完整支持 RFC 8089 Windows 盘符与 UNC `file://` URI 并保留远端 POSIX 字面反斜杠文件名；Remote-SSH `SSH_ASKPASS` 在 Windows 上使用 `127.0.0.1:0` 回环 TCP + 256-bit 常量时间鉴权令牌并禁用不兼容的 `ControlMaster`；Explorer（打开/重命名/移动/复制/删除）、Save As、补全目录索引与 `ssh.hosts.<host>.tools` 统一遵循目标工作区 OS 路径规则；缓存 `LocalBackend.Target()` 消除 Windows 高频路径辅助函数重复触发 `exec.LookPath` 的性能开销。
  - **原生插件与 PE 发行打包、三平台 CI/Release（`cmd/winres` / `cmd/pluginpack` / `scripts/` / `.github/workflows/`）**：新增零依赖 PE `VS_VERSIONINFO` 生成器（`cmd/winres`）与 `make build-windows`；插件宿主支持 Windows 重解析点校验、Job Object 隔离与 `.exe` 回退，原生插件打包扩展至 `windows/amd64` 与 `windows/arm64`；发布流水线新增 `sunbook_0.6.0_windows_amd64.zip` 与 PE 头/资源校验，CI 扩展为 Linux / macOS / Windows 三平台完整测试与单文件归档验证。

## 0.5.9

- **LSP 与代码补全精准度、符号覆盖率全面优化（`internal/lsp` / `internal/syntax` / `internal/ui`）**：
  - **完整 LSP 3.17 补全管线与异步延迟导入**：补全 `initialize` 能力声明（`dynamicRegistration`、`contextSupport`、`itemDefaults`、`labelDetailsSupport`、`deprecatedSupport`、`resolveSupport`、`workDoneProgress` 等），支持 `itemDefaults.editRange`/`data` 继承、动态注册/注销（含 `documentSelector` 与否定字符类 `[!...]`）、`$/progress` 索引状态显示以及遵循 LSP 3.17 Position 规范的 `lsp.Edits()`；接受补全时同步提交主编辑并异步执行 `completionItem/resolve` 补写 `additionalTextEdits`，按已同步 `didChange` 的服务端文档版本解析并仅重放快照之后的新增编辑，支持无后续按键时的单步 Undo/Redo 合并、非活动分屏光标单次映射以及导入抵达后自动重发受影响的成员补全请求。
  - **高覆盖 AST 符号提取与纯净本地补全**：Tree-sitter 符号提取升级为声明优先的两阶段遍历（上限提升至 60,000 节点 / 2,500 符号），补齐 Go/Python/JS/TS/TSX/Rust/C 结构体字段、方法、嵌入成员与接收者 `Owner` 元数据，保留完整 Unicode 标识符并区分包级变量与函数局部变量；新增跨语言家族隔离、携带跨窗口词法状态的去注释/去字符串代码扫描器及有界异步同目录 AST 缓存（兼容本地与 Remote-SSH），LSP 活跃时严格隔离本地扫描结果，匹配排序采用分层比较器完整保留 LSP `SortText` 与 `Preselect` 并用删除线标识废弃项。
- **6 层分层工具与语言服务器解析及隔离式托管安装器（`internal/toolpath` / `internal/toolmgr` / `internal/ui` / Remote-SSH）**：
  - **统一 6 层可执行文件解析**：按显式覆盖（`servers.<lang>.command` / `tools.<name>` / 每 SSH 主机覆盖）→ 受信任项目本地环境（`.venv`/`venv`/`node_modules/.bin`）→ `extraPaths` → 进程/守护进程附着客户端 `$PATH` → SunBook 托管目录 → 懒加载登录 Shell 与常见工具链探测（`uv`/`pyenv`/`conda`/`mise`/`asdf`/`nvm`/`fnm`/`pnpm`/`bun`/`go`/`cargo`/Homebrew/可选 Mason）解析全部工具与 LSP，并合成子进程 `PATH`；新增内置服务器回退链（如 Python 默认 `pyright-langserver` → `basedpyright-langserver` → `pylsp`）、`disabled` 开关与每 SSH 主机独立配置。
  - **可配置隔离式托管安装器与 TUI 管理面板**：支持无 Shell 策略（`uv-venv`、`python-venv`、`npm-prefix`、`go-install`、`github-release` 含 `gh-proxy`/SHA-256 校验与事务化符号链接回滚），可通过 `toolRecipes` / `toolCatalogDisableBuiltin` 自定义安装目录；新增 `F1 → Tools: Manage Language Servers & Tools…`、Extra PATH 编辑器、安装目录与探测选项、缺失 LSP 可操作提示、热重载自动重试、升级版 `sunbook --doctor` 报告及完整的 Remote-SSH 工具解析/安装/取消 RPC。

## 0.5.8

- **无边框原生复制画布（Native Copy Sheet，`Alt+C` / `n` / 状态栏 `SHEET`）**：为禁用或屏蔽 OSC 52 的浏览器 SSH 终端（如阿里云 Workbench `xterm.js`）提供与有界内容复制模式（`Alt+M`）无缝衔接的原生复制通道。打开后自动隐藏边栏、行号、分屏线与滚动条并临时关闭鼠标上报（不改写用户保存的 `mouseCapture` 配置），以 `DECSTBM` + `DECAWM` 宿主终端原生软换行与相对 `\r\n` 输出纯净内容，保证浏览器原生拖选跨行长命令、URL、中文及多码点 Emoji 时不插多余换行、不产生空行或覆盖续行，且后台终端刷新与定时器零字节输出不打断浏览器选区；支持 `↑/↓/PgUp/PgDn/Home/End` 统一边界分页、`w` 折行切换与水平平移、`Esc/Enter/q/Alt+C/Alt+M` 关闭并退出 Copy Mode、`Backspace/b` 返回 Copy Mode 继续选区，并在打开期间隔离 `Ctrl+C`、按键与粘贴输入，同时保留 Terminal Find 浮层的 `Alt+C` 大小写切换优先级。
- **可持久化的自动弹出模式（`copyModeNativeSheet`）与 SSH 剪贴板判定优化**：在 **Settings → Copy Mode Native Sheet…** 与 `config.json`（及 `sunbook --doctor`）新增 `"copyModeNativeSheet": "off" | "unconfirmed" | "always"` 配置（默认 `"off"`，支持热重载）。设为 `"unconfirmed"` 后，在编辑器、内置终端、Preview、Git Diff 与 Problems 五类内容框执行 `Alt+M` 拖选复制时，只要客户端剪贴板未获确认（包含 SSH 场景下远端主机 `pbcopy`/`xclip` 返回成功但浏览器 OSC 52 未经 DA1 能力码 `52` 确认的情况）即自动弹出原生复制画布；设为 `"always"` 则每次 `Alt+M` 复制立即弹出；守护进程断开与新客户端接管时自动清理画布并恢复鼠标上报。

## 0.5.7

- **Web SSH 终端与复用器 OSC 52 剪贴板修复**：修复 `Alt+M` 内容复制模式及常规复制在 Web 浏览器 SSH 终端（如 `xterm.js` / `hterm`）及其他未在 Primary DA 中上报能力码 `52` 的现代终端下始终提示 `Copied to internal clipboard (system clipboard unavailable)`、无法直接写入系统剪贴板的问题。对非遗留终端（保守排除空 `TERM`、`dumb`、`linux*`、`*.linux`、`vt52`/`vt100`/`vt220`、`ansi*`/`pcansi*`、`sun*`、`cons25*`、`wsvt*`、`eterm*`）启用 best-effort OSC 52 发送，并明确提示未确认状态与 `Alt+Shift+M` 原生选区回退快捷键；同步补充 `SSH_CLIENT` 判定与按 `MaxOSC52Bytes` 计算的体积上限提示。
- **`tmux` / GNU `screen` DCS 透传与后台守护进程隔离**：在 `tmux` 下同时发送标准 OSC 52 与 DCS 透传（兼容 `set-clipboard on` 与 `allow-passthrough on`），在 GNU `screen` 下按兼容 macOS `/usr/bin/screen`（4.0.3）256 字节缓冲区的 252 字节分片发送 DCS 透传，写失败时直接回退且不重复重试；daemon 模式下通过握手元数据 `Hello.Multiplexer` 传递复用器类型而不污染进程环境变量，并通过 `clientGen` 代次校验确保接管期间进行中或排队中的复制不会把 OSC 52 泄露到新连接的终端。

## 0.5.6

- **内置在线自更新（GitHub Releases + `gh-proxy` 兜底）**：新增 TUI 两栏更新面板（**⚙ Settings → Check for Updates…** / `F1 → SunBook: Check for Updates…`）与 CLI 参数（`--check-update`、`--update`、`--gh-proxy`、`--stop-daemons`、`--force`），默认直连 GitHub Releases 并自动以 `gh-proxy.com` 兜底（代理开关持久化为 `updateUseGHProxy`，未配置时继承 `pluginUseGHProxy`）。下载前强制要求可信 `SHA256SUMS` 清单（直连 GitHub HTTPS 或多签名 Ed25519 `SHA256SUMS.sig` 验签，支持 `scripts/release_signing.json` 公钥固定与双签轮换窗口），经 SHA-256、单二进制归档魔数、`--version` 自检与静态版本元数据复核后在跨进程文件锁内原子替换可执行文件，更新后仅安全停止无附着、无运行终端、无脏缓冲且支持 `IdleShutdown` 协议的旧版后台守护进程。
- **有界内容复制模式（`Alt+M`）**：将 `Alt+M` 升级为单窗口、严格限定在来源内容框内的 **Content Copy Mode**，保持整个 TUI 按钮、标签页、分屏与滚动条可正常点击拖动；支持编辑区代码区、内置终端输出区（绕过子 TUI 鼠标上报）、Markdown/插件分屏预览、Git Diff 双栏（跳过边栏与占位行）与 Problems 面板的精准拖选/双击/三击自动复制，并保留 `Alt+Shift+M` 与 Settings 全局关闭鼠标捕获以兼容不支持 OSC 52 的网页终端。
- **Markdown 预览双向同步滚动与排版优化**：新增可配置的双向同步滚动（`markdownPreviewSyncScroll`，可在 **Settings → Markdown Preview Sync Scroll** 或 `F1` 切换），支持软换行子行同步、反向同步跳过隐藏的 Front Matter、缩放重排期间保留用户滚动位置，并优化分屏阅读展示效果。
- **右下角浮动 Popover 与 System Monitor Top 3 进程页签**：新增 `popover.v1` 插件能力与右下角浮动卡片渲染，点击状态栏 System Monitor 直接展开带可滚动多标签页（Overview / Top 3 CPU & Memory 进程）的紧凑浮层，支持本地与 Remote-SSH 主机进程采集、手动刷新绕过缓存、点击外部自动收起以及文档绑定 Popover 的安全定时刷新。
- **移除 WebAssembly WASI 插件运行时与 `wazero` 依赖**：插件执行模型统一收口为受沙箱隔离的外部进程（`process`）与宿主托管声明式 LSP（`declarative`），不再支持 `"runtime": "wasm"` 及 `"module"` 字段，并减小主程序二进制体积。
  - **升级与迁移指引**：已安装的旧版 WASI 插件在升级后会标记为 `invalid` 并显示明确的运行时移除提示，不会被启动。
    - **自定义商店已有更高版本进程包**：打开 **Plugins → Store…**（`Upd` 标签或预览区 **Update**）或在插件详情页点击 **Update to X.Y.Z…** 直接升级，宿主会校验 SHA-256、原子替换插件目录并自动保留 `.plugin-settings.json`，完成后重新审核权限即可启用。
    - **本地安装的第三方 WASI 包**：先备份配置文件旁的 `<config>.plugin-settings.json`（例如 `config.json.plugin-settings.json`），在插件详情页执行 **Disable configured plugin**（若先前已启用）与 **Remove plugin…** 移除旧包，再通过 **Plugins → Local…** 安装同 ID 的进程版插件，确认配置完好后重新审核权限启用。

## 0.5.5

- **Remote-SSH 插件生态与远端系统监控**：新增 `sys.metrics` RPC、`system.metrics` 插件权限与 `host.metrics.v1` / `workspace.context.v1` 能力，在 Remote-SSH 下 `System Monitor`（Go v2.1.0 / Python v1.1.0）实时采集并展示远端服务器的 CPU（含每核）、内存与磁盘指标并标注 `[SSH: <host>]`，远端不可用时显式呈现 `N/A` 而不误报本机指标；支持断线重连后自动恢复并刷新首轮样本，同时保留原有 `live-duration` 窗口倒计时。
- **按 SSH 主机隔离插件配置、远端 LSP 诊断与网络代理**：插件设置新增 `hostOverrides`（`0600` 权限持久化、支持热加载），Remote-SSH 下可在 `Configure…` 切换 `SSH <host>` / `Global` 作用域并正确透传至 **Check Language Server…** 与 **Test Connection**；新增 `lsp.stderr` 顺序回传与 `host.lookPath` 异步远端二进制探测（探测期间配置热加载自动标记 `OUTDATED` 并提供重试）；远端 PTY `pty.inspect` 支持 OSC 标题回退识别 AI Agent；修正 SSH 下本地插件安装相对路径基准；为 `AI Complete`（v2.2.0）与 `AI Explain`（v2.1.0）新增默认关闭的 `use-ssh-network` 可选 SSH 远端网络代理（经 `net.dial` 仅访问远端内网或远端 Ollama）。
- **核心编辑引擎与渲染架构升级（DisplayMap / MarkSet / 撤销合并）**：编辑渲染统一由 `DisplayMap` 驱动，支持软换行子行滚动、光标居中与上下移动对齐；`MarkSet` 按命名空间分区并在编辑/撤销/重做时自动锚定代码折叠、LSP 诊断、跳转历史与 Inlay Hints；新增多光标安全的输入/删除撤销合并（500ms 窗口与词边界拆分）及脏缓冲区 Inline Git Blame 行追踪。
- **视口级 LSP Inlay Hints**：支持 `textDocument/inlayHint` 与 `workspace/inlayHint/refresh`，按视口防抖拉取、锚定行内渲染、对齐光标/鼠标点击并处理宽字符与制表符宽度；支持在 Settings 持久化开关及 **LSP: Toggle Inlay Hints** 命令。
- **有界 `fsnotify` 文件监听与完整配置热重载**：本地工作区新增分层限额 `LocalWatcher`（事件合并与溢出回退、兼容 Git worktree），驱动目标文档重载、Quick Open 增量更新、防抖 Git/文件树刷新与 LSP `workspace/didChangeWatchedFiles`；`config.json` 与插件设置支持全量热重载，修复后台守护进程重连时的图标能力与主题色缓存刷新。
- **纯 Go `.editorconfig` 支持**：在本地与 Remote-SSH 工作区自动解析 `.editorconfig`，按文件应用 `tab_width`/`indent_size`/`indent_style`/`end_of_line`/`charset` 以及保存前的 `trim_trailing_whitespace` 与 `insert_final_newline` 规范化。

## 0.5.4

- **任意分屏与窗口拖放**：分屏改为二叉分屏树，支持任意横竖嵌套（最多 8 个窗格）、每个窗格独立标签栏、多个终端同时分屏；编辑器标签、整个窗格、终端会话与 Explorer 文件均可拖到任意窗格或边缘停靠。新增 `Ctrl+K` 窗格快捷键（`\` 右分屏、`-` 下分屏、方向键切换焦点、`F` 翻转、`S` 交换、`=` 均分、`M` 最大化、`W` 关闭等）；工作区会话升级为 v2 并兼容读取 v1。
- **声明式 LSP 插件**：插件新增 `runtime: "declarative"` 与 `lsp.server` 权限，可按需安装外部语言服务器；新增官方插件 `lsp-rust`（rust-analyzer）、`lsp-clangd`（clangd）、`lsp-java`（jdtls）。支持热启用/重配置、Remote-SSH、`completionItem/resolve`（自动导入）与 snippet 补全，插件侧栏新增 LSP 状态与 **Check Language Server…** 诊断。外部语言服务器仅在受信任工作区运行。
- **终端 Select / Copy 模式**：全屏、开启鼠标上报的 TUI 程序（如 AI 编码代理、vim、tmux）运行时，终端标题栏显示 **Select** 开关，可在窗格内用鼠标或键盘选择并复制，不会越过窗格边框；新增 **Terminal: Copy Visible Output**。OSC 52 剪贴板兼容换行与无填充的 base64，修复跨面板拖动丢失松开事件等鼠标转发问题。
- **AI Complete 行内补全优化**：新增默认的 `api-mode: auto` 自动识别 Chat / FIM 接口；`max-tokens` 上限提高到 4096、超时上限提高到 60 秒；过滤推理模型的 `<think>` 内容与泄漏的特殊标记，去除与当前行重复的前后缀；补全进行中状态栏显示 `AI completing…`。
- **工具栏**：移除顶部工具栏重复的 **New** 按钮（Explorer 标题栏的 **New**、`Ctrl+N` 与命令面板保持不变）。
- **语法高亮按可见区域查询**：Tree-sitter 高亮改用 `HighlightRange`，只查询各分屏实际绘制的可见行（含折叠、自动换行与上下余量），后台标签页与被遮挡的窗格只解析不查询；大文件每次按键不再对全文做高亮查询与样式化。Quick Open 预览仅在编辑器高亮覆盖整份文档时复用，否则独立高亮。
- **渲染缓存**：编辑器每行的字素切分、光标列号与缩进参考线信息按缓冲区版本和 Tab 宽度缓存，连续重绘不再重复切分；缓存有容量上限，关闭文档后释放，超长行仍按视口流式绘制。
- **Git Gutter 全异步**：基线读取与差异计算全部移到后台，每个文档最多一个在途计算并丢弃过期结果（含重命名），读取失败按退避重试；跳转到上/下一处修改在差异尚未就绪时给出提示而不阻塞界面。
- **文件树刷新保留 Quick Open 索引**：刷新文件树时不再清空文件索引，后台重建期间保留旧索引与当前选中项，新的刷新会取消在途请求。
- **搜索**：工作区搜索默认改为普通文本匹配（不再默认开启正则）；正则搜索先提取必需字面量做预筛，跳过不可能匹配的文件。
- **Rust 语法高亮**：修正 `@constant` 查询中多余的引号，常量与构造器的捕获顺序恢复正确。
- **构建**：`make build` 默认使用 `-trimpath -ldflags "-s -w"` 生成更小的二进制（可通过 `LDFLAGS` 覆盖）；`.gitignore` 增加 `/.worktrees/`、`/.team/`、`.DS_Store`、`/sunbook.exe`。

## 0.5.3

- **内置终端 `Alt` 组合键与 `Alt+Enter` 换行修复**：新增输入流规范化包装器 `InputTty` 并接入独立模式与后台守护进程模式，正确保留传统 `ESC` 前缀发送的 `Alt+Enter`、`Alt+Tab`（保留 `TERM=linux` 兼容）与 `Alt+\`（含跨 TTY `Read` 拆分场景），无论终端快捷键处于 `Keys` 还是 `Keys Off` 状态均可稳定送达 Shell 与启用 Kitty 键盘协议的子应用（如 Claude Code、Codex），且不增加单独按 `Esc` 的延迟。
- **终端输入状态机与按键协议边界修复**：同步 `tcell/v3` 的 1 秒不完整控制序列超时、跨 `Read` UTF-8 解码与 ISO 2022 C1 控制字符（含 C1 括号粘贴起止标记 `\xC2\x9B200~` / `\xC2\x9B201~`）处理；修复 `Enter`/`Tab`/`Backspace` 的 `Alt` 组合回退编码与 `Alt+Shift+<letter>` 大小写一致性；支持响应 XTerm `CSI ? 4 m`（`modifyOtherKeys`）查询；修正 Win32 输入模式下 `Alt+<letter>` 解析并忽略单独修饰键。

## 0.5.2

- **Mouse Capture 全程序实时同步**：切换 **Settings → Mouse Capture** / `Alt+M` 或直接编辑 `config.json` 后，立即同步至所有运行中的 SunBook 窗口与同配置后台守护进程（含后台定时轮询与重连加载），`sunbook --doctor` 新增鼠标捕获状态输出，并自动清理配置中的大小写别名。
- **原生 Go 插件与 Schema v2 多平台插件商店**：新增纯 Go 插件 SDK（`sdk/go/sunbookplugin`）与 6 款官方原生 Go 插件（`ai-complete`、`ai-explain`、`markdown-tools`、`send-to-terminal`、`system-monitor`、`text-tools`），无需 Python 运行时；插件商店升级至 Schema v2，支持多平台二进制包打包、平台感知更新检测与 SHA-256 校验。
- **紧凑界面模式（Compact UI）**：新增 **Settings → Compact UI**（`"compactUI"`，默认开启），精简顶栏按钮、面板标签与长终端会话名称，在窄终端下保留更多工作空间。
- **单击只读预览与 Explorer 顶栏优化**：在 Explorer 或搜索结果中单击文件默认以只读预览标签打开，再次单击文件、预览标签或 `READ-ONLY` 徽标即可切换为可编辑（定义/引用/问题列表/终端路径跳转不误解锁，支持只读预览下另存为）；Explorer 顶栏按钮重新按左右分组，窄栏下保持完整可见。

## 0.5.1

- 新增智能代码补全弹窗。支持 LSP 触发字符、实时模糊筛选、键盘和鼠标选取，以及基于语法树、打开文件和语言关键字的本地补全。
- 新增原生行内补全和 `completion.inline.v1` 插件协议。支持整段或逐词采纳、多条建议切换，以及只读工作区和敏感文件排除。官方 **AI Complete** 插件对接 Ollama 和 OpenAI 兼容服务。
- 内置终端复制后显示 **Paste** 按钮。新增按终端会话控制的 **Keys / Keys Off**，可将按键直接交给终端程序。文件侧边栏移除 Explorer 标题。
- 新增 **Settings → Mouse Capture** 和 `Alt+M` 切换键。关闭鼠标捕获后，可在浏览器终端使用宿主的拖选和复制。

## 0.5.0

### 后台守护进程模式（Background Daemon）
- 新增按项目目录隔离的后台守护进程模式（macOS/Linux 默认启用）：按 `Ctrl+Q` 弹出 **Exit SunBook**，支持 **Keep in background**（后台驻留并保留所有标签、未保存草稿、内置终端、LSP 与插件）、**Quit completely**（完整保存会话并退出）和 **Cancel**；关闭终端窗口或 SSH 断线时自动转入后台。
- 再次在同目录运行 `sunbook` 自动重连既有守护进程；从子目录启动时自动附着到最近的父级项目守护进程并在 Explorer 中展开、高亮并滚动定位该子目录；另一终端连接同一项目时无缝接管并干净断开旧客户端。
- 新增守护进程管理 CLI 与命令面板操作：`--list-daemons`、`--kill-daemon [dir]`、`--kill-all-daemons`、`--force`、`--no-daemon`、`--no-session`（隔离前台运行），以及 `F1` 中的 **Session: Detach to Background**、**Session: Quit Completely (Stop Daemon)**、**Session: Manage Background Daemons…**；存在未保存修改时拒绝无 `--force` 停止，并对卡死客户端设置写入超时与孤儿进程防僵尸保护。

### Remote-SSH 远程开发
- 新增对标 VS Code Remote-SSH 的前后端分离远程开发架构，支持 CLI（`sunbook --remote ssh://[user@]host[:port][/path]` / `sunbook ssh://...`）、活动栏 **Remote** 侧边栏（`Ctrl+Shift+R`）、状态栏 `><` 远程徽标与 `F1 → Remote-SSH: Connect to Host…`。
- 自动检测远端 OS/架构（`linux`/`darwin` × `amd64`/`arm64`），在远端 `~/.sunbook-server/bin/<build-id>/sunbook` 按版本隔离部署并复用无头守护进程；支持远端从 GitHub Releases 下载并校验 SHA-256（兼容 `gh-proxy`），缺失或离线/开发版时自动回退到本地缓存上传、同平台二进制上传或本地交叉编译。
- 原生调用本机 OpenSSH（兼容 `~/.ssh/config`、`Include`、`ProxyJump`、`IdentityFile`、`ControlMaster`），通过 `SSH_ASKPASS` 在 TUI 模态框安全处理密码、私钥口令与首次连接主机指纹确认；本地渲染和编辑，远端提供 FS、工作区搜索/替换、Git、LSP 与 PTY 终端，支持心跳保活、断线自动重连及按远程路径隔离的会话恢复与工作区信任。

### 内置终端全面优化
- 升级终端按键与渲染协议：支持 Kitty / `modifyOtherKeys` 修饰键（如 `Ctrl+←/→`、`Shift+Enter`、`Ctrl+Delete`）、Dim/删除线/波浪下划线、OSC 8 超链接、光标形状同步，以及跟随当前主题自动同步 OSC 10/11 前/背景色。
- 增强交互与输出检索：支持终端内原生鼠标拖选/双击选词/三击选行（按住 Shift 绕过子程序鼠标捕获）、`Ctrl+Shift+C/V` 与右键复制粘贴、可拖动滚动条与 `Shift+PgUp/PgDn/Home/End` 翻页（浏览历史时自动锚定当前行）、右上角浮动 **Find** 输出搜索（含宽字符高亮与快速 ASCII 匹配），以及 `Alt+Click` / `Ctrl+Click` 跳转输出中的 `file:line:col`。
- 升级多会话体验与稳定性：支持终端面板最大化/还原、顶栏会话下拉菜单（实时标题、AI Agent 标识、工作目录、后台响铃/活动提示、`d` 关闭、`F2` 重命名、`n` 新建）、退出后保留输出并支持 `Enter`/`r` 原地重启、`terminalScrollback`（默认 `10000`）与 `shellArgs` 配置，以及 Linux/macOS PTY 会话残留进程可靠回收与高吞吐输出合并。

### 主题、字体展示与自适应图标
- 内置配色主题扩展至 **18 套深浅主题**（新增 12 套，含 12 深色 + 6 浅色，另保留 **Auto** 与 **Terminal Default**），主题选择器支持按名称/深浅模式（`dark`/`light`）过滤与宽屏左右分栏实时预览（调色板、标签/侧栏、语法高亮与 Git 差异）。
- 新增 **6 套字体排版展示预设（Font Display）**：Standard、Editorial Italic、Crisp Upright、Quiet Minimal、High Contrast、Soft Reading，可通过 `Settings → Font Display…` 或 `Ctrl+K Ctrl+F` 在宽屏实时对比预览并即时生效。
- 文件与界面图标默认升级为 **`auto` 终端自适应模式**，按终端能力自动在 Nerd Font（Ghostty/WezTerm/Warp/Rio）、Expressive + Unicode（macOS/Windows 常见终端）、Classic + Unicode（SSH/通用 Linux）与 Classic + ASCII（极简控制台）间切换；支持 `SUNBOOK_ICONS` 环境变量覆盖、`--doctor` 能力诊断、语义目录折叠/展开图标、等宽对齐列，以及 Settings 左右分栏实时预览与字形自检条。

### 工作区信任与打开文件夹
- `Ctrl+O`（Open File / Folder）支持直接打开目录作为工作区（支持导航栏 **Open Folder** 按钮、文件夹上 `Ctrl+Enter`、`Alt+Enter` 及 `F1 → File: Open Folder…`）。
- 打开未信任的新目录时弹出工作区信任确认，可选 **Trust & Edit** 或 **Open Read-Only**（只读模式禁止编辑/保存/文件增删改/工作区替换、跳过自动 Git/LSP 与写回插件，状态栏优先显示可点击的 `READ-ONLY` 徽标随时升级信任）；信任自动覆盖子目录，支持 `F1 → Workspace: Manage Trusted Folders…` 管理。

### 插件生态、商店安全更新与新能力
- 重设计 **Plugins** 侧边栏（语义健康摘要、`/` 实时过滤、上下文操作栏、单键快捷操作 `x`/`1-9`/`e`/`c`/`R`/`l`/`d`、快捷键 `Ctrl+Shift+X`）、顶栏 `Plugins (N)` 快捷运行入口与**两栏式 Plugin Store 展示弹窗**（`All`/`Avail`/`Inst`/`Upd` 分类过滤与详情预览）。
- Plugin Store 新增**安全一键在线更新**：基于 SemVer 识别新版本，在 `Upd` 分类、预览区 **Update**（`Ctrl+D`）或插件详情触发；先下载并校验 SHA-256 与清单完整性，再停用旧进程并原子替换目录（失败自动回滚、保留 `.plugin-settings.json`），新版本保持禁用直至完成权限重新审核。
- 新增 `terminal.write.v1` 与 `toolbar.editor.v1` 插件能力及 **Send to Terminal** 插件（v1.1.1）：自动识别内置终端内运行的 AI Agent（Claude Code、Codex、Gemini CLI、OpenCode、Aider、Goose 等），通过 Bracketed Paste 安全将选中代码、`@file:L1-L2` 引用或整文件写入终端/Agent 输入框（回车提交、新建 Shell 与非 Bracketed 多行输入均需预览确认），并在编辑器右上角 **Find** 旁提供一键 **Send** 快捷按钮。
- 新增 `statusbar.v1` 插件能力及零权限 **System Monitor** 插件（v1.0.0）：在底部状态栏常驻展示实时 CPU、内存与磁盘占用率（含窄屏自适应与告警色调），点击即可在右侧打开只读 Markdown 系统监控仪表盘（支持总览进度条、每核 CPU、内存细分、磁盘卷与自动刷新）。

## 0.4.0

### 核心引擎与性能
- 文本缓冲升级为 Join-Based AVL Piece Tree 并支持 Extmarks；纯 Go 增量 Tree-sitter 语法高亮覆盖 11 种语言（Go、Python、JS/TS/TSX、JSON、Rust、Bash、YAML、C、TOML，支持最大 16 MiB 文件增量解析），其余语言自动回退 Chroma。
- 引入视口 `DisplayMap`，支持软换行（Word Wrap，`Alt+Z`）与基于 AST/缩进的代码折叠（`Ctrl+Shift+[` / `Ctrl+Shift+]`），并引入 Helix 风格的浮层合成器（Overlay Compositor）。
- 多光标输入不再随光标数平方变慢：一次事务的所有编辑在一次遍历中合并进片段表与行索引，1000 个光标时每次按键由约 494 ms 降至 0.44 ms。
- 撤销历史改为重放事务自身保存的编辑，不再为每条事务保存两份完整片段表；3.4 MB 文件分散编辑 1000 次后占用由约 55 MB 降至 3.6 MB，撤销粒度与 1000 条上限不变。
- 大文件输入不再每键拼接整篇文档：光标移动、选区校正、括号匹配、自动配对、补全触发与未保存标记只读取附近的行；20 MB 文件每次按键由约 13 ms 降至 1.1 ms，与文件大小基本无关。
- 未安装 ripgrep 时的内置工作区搜索：字面量查询先整文件预筛，忽略规则预编译，多线程扫描并按遍历顺序提交结果；不区分大小写搜索约由 44 MB/s 提升至 1.2 GB/s，结果、截断位置与错误与之前一致。不含匹配的文件中出现超过 4 MiB 的行时不再中止搜索。
- Git 状态刷新缓存仓库根目录，每轮由 2 个 git 进程减至 1 个；新建或删除嵌套仓库会在下一轮刷新时生效。

### 界面展示与编辑体验
- 缩进参考线与当前作用域高亮、Tree-sitter 结构化面包屑导航、圆角带 LSP 图标与详情的补全弹窗、软换行续行标记（`↪`）、折叠胶囊徽章、分屏焦点视觉区分、状态栏可点击诊断计数与选区统计，以及 Zen 专注模式（`Ctrl+K Z`）。
- 支持括号/引号智能自动配对（选区包裹、跳过闭合符、成对删除，`autoPairs` 可开关），以及正常退出后自动保存/恢复工作区标签、分屏与光标会话（支持 `--no-session` 与 `restoreSession`）。
- 支持 OSC 52 终端剪贴板回退（适配 SSH/tmux 等远程环境），以及按诊断级别着色的波浪下划线。

### 文件管理、搜索与导航
- 新建功能支持创建文件夹：New 弹窗内按 `Tab` 切换文件/文件夹或以 `/` 结尾直建，支持 `Ctrl+Shift+N` 与 Explorer 顶部新建文件夹按钮，创建多级目录后自动展开选中。
- Explorer 支持重命名（`F2`）、移动/复制（`Tab` 切换）与非空文件夹确认删除，并同步更新已打开标签与 Git 缓存。
- Quick Open 采用类 fzf 紧密窗口模糊排序与命中字符高亮；宽屏（宽度 ≥ 100）下 Quick Open、文件/工作区符号和查找引用自动提供右侧语法高亮实时预览。
- 新增带预览确认的工作区批量搜索替换（字面量与正则，原子写入并保护未保存缓冲区）。

### Git 工作流
- 编辑区行号旁实时显示 Git 变更标记（`▎`/`▁`）并支持 `Alt+]` / `Alt+[` 变更块跳转；支持可选光标行尾 Inline Git Blame（`Git: Toggle Inline Blame`）。
- 双栏对比新增配对修改行的词级行内差异高亮，并支持变更块级（Hunk）暂存/取消暂存（`s`）与确认丢弃（`r`）。
- 新增 Stash 管理（保存、弹出、应用、删除），Explorer 文件树展示 Git 状态徽标并在折叠目录聚合变更指示点。

### LSP 与语言智能
- 新增行内虚拟诊断文本、光标锚定 Markdown 悬浮文档卡片（`Alt+H`）与函数参数签名提示（`Alt+Shift+H`）。
- 新增 LSP Code Actions 快速修复（`Alt+.`，支持 resolve）、文件符号跳转（`Ctrl+Shift+O`）、工作区符号跳转（`Ctrl+T`）、跳转历史堆栈（`Alt+Left` / `Alt+Right`）与 Tree-sitter 语义选区扩缩（`Alt+Shift+Right` / `Alt+Shift+Left`）。

### 插件安全与生态
- 新增纯 Go `wazero` WebAssembly WASI 插件运行时（`"runtime": "wasm"`，默认 64 MiB 内存限制、零外部解释器与宿主文件/网络访问）。
- Linux 支持非特权 Landlock LSM 内核沙箱（文件系统隔离、ABI v4+ TCP 网络限制、ABI v6+ IPC 作用域隔离），安全审核界面按内核 ABI 如实展示实际隔离范围。
- 插件多块文本修改支持按 Hunk 逐块勾选采纳或拒绝；新增插件配置管理界面（密钥脱敏与 0600 私有存储）、异步分屏预览轮询与 **AI Explain** 示例插件。

## 0.3.0

- Release 压缩包仅包含根目录下的 `sunbook` 可执行文件，插件从商店或本地独立安装；CI 校验包内容，并在 macOS/Linux 解压验证版本及依赖诊断。

- 插件商店增加 gh-proxy 下载勾选项，保存代理选择，并应用于目录和安装包下载。
- 增加 GitHub 插件商店、搜索、详情和后台在线安装，首批提供 Text Tools 与 Markdown Tools。
- 安装包校验 SHA-256、压缩包路径及资源限制，安装后保持禁用并要求权限审核；保留本地安装。

- Search 结果滚动条支持点击轨道和拖动，滚轮、折叠分组和窗口变化后按可见高度限制滚动范围；工具栏右上角按 Find / … / Help 排列，Find 仅查找当前文件内容，且只在文件内容区获得焦点时显示，启动空白页和侧边栏、终端中隐藏。

- 文件查找改为编辑区右上方的紧凑实时查找框，显示匹配位置和总数；Enter / Shift+Enter 与 F3 / Shift+F3 循环跳转，记住查询内容；修复光标位于匹配词内部时回绕漏查，保护组合字符选区。普通文本输入弹窗同步缩小。
- 工作区搜索在未安装 ripgrep 时自动使用内置 Go 引擎，支持智能大小写、正则、Unicode 整词、路径过滤、项目忽略规则、流式结果、取消与 2000 条结果限制。

- 大型工作区中 Explorer 过滤与 Quick Open 输入更流畅：预先计算相对路径，追加输入时在上次结果中继续过滤，Quick Open 只保留前 200 名；5 万个文件时单次按键分别由约 25 ms、80 ms 降至 0.4 ms、5 ms，结果不变。
- 编辑时保留并平移已有语法高亮，直到后台重新着色完成，输入时不再整篇闪成无色；缓存词法分析器匹配与 token 样式，小文件着色耗时约降低 42%。
- 大量光标时只处理可见行内的选区，5000 个光标的绘制由约 10 ms 降至 0.7 ms。
- LSP 支持增量文档同步：服务器声明增量模式时，每次编辑、撤销和重做只发送改动范围，大文件输入不再每键传输整篇文档；无法确认服务器状态时自动回退全文，版本未变时不再重复发送。
- Git 状态刷新改用一次 porcelain v2 读取分支、上游与文件，每轮由 6 个 git 进程减至 2 个；Git Log 用一次 `git log --name-status` 读取 40 条提交及其文件列表，不再逐条调用 `git show`（文件历史为 2 个进程），显示结果不变。

## 0.2.0

- 修复提交成功后新记录被旧日志滚动位置隐藏：自动回到仓库最新提交，退出单文件历史过滤；后台刷新在列表顶部跟随新提交，浏览旧历史时保留位置。

- 优化 Git 提交区：多行消息、自动换行及带暂存数量的主按钮；Changes、Untracked 等分组支持鼠标和键盘收起/展开，刷新保留折叠状态。
- 新增可安装的 Markdown Tools 插件：Markdown 格式化及原文件右侧实时阅读/源码预览（左侧可编辑，不新建标签）、目录更新、任务进度和选区任务切换，提供命令、宿主集成与真实 PTY 安装测试。
- 修复 Markdown 阅读预览中表格长内容被省略号截断：单元格自动换行，短列为长说明让出空间，保留全部列和行内样式。
- macOS 插件默认使用文件访问受限、禁网的系统沙箱，增加显式 `network` 权限，受限启动失败不降级；界面显示平台保护范围。
- 插件环境变量过滤、独立临时 HOME 及退出清理；批准覆盖整个插件包，代码变更需重新审核，安装及启动前校验内容。
- 本地与远程分支管理：创建/切换、重命名、安全删除、合并/中止和设置上游，保护未保存缓冲区与并发 HEAD 变化。
- API v1 本地插件系统：安装、权限审核、命令面板扩展、文档快照和可撤销的文本修改预览。
- 插件独立进程、限时通信、健康检查、退避重启、熔断和状态/日志管理；新增 Python SDK、示例插件、清单 Schema 与开发发布规范。
- 插件活动栏、健康侧栏和状态栏入口；分支名称可点击，扩展操作弹窗按内容调整高度。

- LSP 请求异步等待、补全取消与队列拥塞保护。
- 按变化刷新界面，合并终端输出重绘，并保持输入前的 PTY 尺寸同步。
- 缓存诊断显示范围，增量维护行索引，减少大文件编辑与磁盘检查的内存分配。
- 每 2 秒检查磁盘元信息，每 30 秒及窗口聚焦时完整校验；保存保留完整冲突检查。
- 后台回收未被当前内容或撤销历史引用的文本存储，保留原有撤销粒度。
- 命令面板显示配置后的快捷键，目录扫描严格限制显示数量并取消旧扫描。
- 增加性能基准、竞态与回归测试，以及识别终端差分输出的 PTY 冒烟断言。实测数据见 [性能验证](docs/performance.md)。

## 0.1.0

SunBook 首个公开 Release，支持 macOS 和 Linux。

- Explorer、Search、Git 活动栏与可调整大小的侧边栏。
- 单击文件预览、双击固定标签；拖动标签排序与分屏。
- Unicode 字素编辑、多光标、撤销/重做、原子保存及磁盘冲突提醒。
- 文件与工作区搜索、目录浏览、路径编辑及语言图标。
- Git 暂存、提交、Log 和带语法高亮的左右版本对比。
- 内置 PTY 终端，可在底部和右侧切换并保留会话。
- Go、Python、JS/TS 的可选 LSP 集成。
- SunBook、Tokyo Night、Dracula、Nord、Gruvbox Dark、GitHub Light 六套主题。
- macOS/Linux CI、四个平台安装包及 SHA-256 校验文件。
