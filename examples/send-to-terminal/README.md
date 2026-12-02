# Send to Terminal

将 SunBook 中选中的文件内容、代码上下文、行号引用（`@file:L1-L2`）或整文件直接发送到 SunBook 启动的内置终端；当目标终端内正在运行 AI Agent（如 Claude Code、Codex、Gemini CLI、OpenCode、Aider、Goose、Antigravity 等）时，自动采用 Bracketed Paste 包装并将内容安全写入 Agent 的输入框而不提前提交。

需要 Python 3.9+（仅标准库）以及支持 `terminal.write.v1` 和 `toolbar.editor.v1` 的 SunBook，无需联网，无需额外依赖。

## 安装与使用

1. 在 SunBook 中执行 `F1` → **Plugins: Install Local Plugin…**，选择 `examples/send-to-terminal` 目录（或从 Plugin Store 安装）。
2. 在左侧 **Plugins** 栏打开 **Send to Terminal**，审核 `document.read` 与 `terminal.write` 权限后启用。
3. 可按需在插件详情点击 **Configure…**（或 `F1` → **Plugins: Configure Plugin…**）调整格式、目标选择策略与自定义 Agent 关键字。
4. 在编辑器中打开或选择任意文件后，顶部右上角 **Find** 按钮旁会自动出现 **Send** 快捷按钮：
   - **已选中文本**：一键将选区发送到终端或 Agent 输入框（按终端/Agent 自动匹配格式）。
   - **未选中文本**：一键将当前文件的 `@文件路径` 引用写入 Agent 输入框，或将 shell 安全转义后的文件路径写入普通终端（未保存的临时文档则回退发送当前内容）。
5. 也可按 `F1` 运行其余细粒度命令，或在 `config.json` 中绑定自定义快捷键。

## 命令列表

| 命令 | 说明 |
| --- | --- |
| **Send to Terminal: Send Selection or File to Terminal / Agent** | 顶部工具栏 **Find** 旁 **Send** 按钮默认命令：有选区时智能发送选区；未选中文本时向 Agent 输入框发送 `@文件路径 ` 引用，向普通终端发送安全转义后的文件路径（无终端时提示新建） |
| **Send to Terminal: Send Selection to Terminal / Agent** | 智能发送选区：若目标为 Agent，按 Agent 格式直接写入输入框（不自动回车）；若为普通终端，默认原样写入命令行（无终端时提示新建） |
| **Send to Terminal: Send Selection to Agent Input** | 专门定位正在运行的 AI Agent 终端（即使当前聚焦在普通 Shell 标签页，也会自动切到唯一运行中的 Agent 并直接写入输入框；多个 Agent 时弹出选择列表） |
| **Send to Terminal: Send Selection Reference (@file:L1-L2) to Agent** | 将选中区域格式化为紧凑的文件与行号引用（如 `@/path/main.go:L10-L24 `）并直接写入 Agent 输入框，支持多选区 |
| **Send to Terminal: Choose Terminal & Send Selection…** | 弹出 SunBook 运行中终端列表（标明终端编号、Agent 名称或前台进程、活动状态），按所选终端自动切换 Shell/Agent 格式发送 |
| **Send to Terminal: Send Selection & Submit (Enter)** | 发送选中内容并自动回车提交（在支持 Bracketed Paste 的 Agent/Shell 中自动插入短暂停顿再发送回车，避免粘贴与提交粘连） |
| **Send to Terminal: Send File to Terminal / Agent** | 将当前完整文件发送到内置终端或 Agent 输入框 |

可在 `config.json` 中绑定快捷键，例如：

```json
{
  "keybindings": {
    "ctrl+alt+s": "plugin.send-to-terminal/send",
    "ctrl+alt+a": "plugin.send-to-terminal/send-to-agent",
    "ctrl+alt+r": "plugin.send-to-terminal/send-reference-to-agent"
  }
}
```

## 配置项

| 配置 ID | 默认值 | 说明 |
| --- | --- | --- |
| `agent-format` | `code-block` | 发送到 Agent 输入框的格式：`code-block`（带路径/行号与代码围栏）、`reference`（`@path:L1-L2`）或 `raw` |
| `terminal-format` | `raw` | 发送到普通终端的格式：`raw`、`code-block` 或 `reference` |
| `target-strategy` | `auto` | `auto`（发往当前活动终端并按是否为 Agent 自动选格式）、`prefer-agent`（优先发往运行中的 Agent）、`ask`（多终端时总是弹窗选择） |
| `empty-selection` | `require` | 选区类命令在未选中文本时的行为：`require`（提示先选中）、`current-line`（发送光标所在行）、`whole-file`（发送整文件）；顶部工具栏 **Send** 按钮（`send`）在未选中文本时固定发送当前文件路径/`@path` 引用，未保存文档则回退发送当前内容 |
| `focus-terminal` | `yes` | 发送后是否将焦点切换至目标终端/Agent 输入框（`yes` / `no`） |
| `agent-patterns` | `""` | 逗号分隔的额外自定义 Agent 进程名或终端标题关键字（如 `my-agent,internal-bot`） |
| `max-bytes` | `65536` | 单次发送的 UTF-8 字节上限（`1`–`262144`） |

## 权限与安全说明

- `document.read`：读取当前文档快照与选区（支持多选区、反向选区、中文、Emoji 与组合字符的 UTF-8 字节偏移）。
- `terminal.write`：仅接收 SunBook 内置终端的会话元信息（编号、前台进程、Agent 识别结果、标题与 Bracketed Paste 状态），**不读取终端输出或历史记录**；发送前宿主会剥离原始 ESC 序列、`\x1b[200~`/`\x1b[201~` 逃逸标记与不安全控制字符；对回车提交（`submit`）、自动新建非沙箱 Shell 以及未开启 Bracketed Paste 终端的多行输入，宿主会先弹出带载荷预览的确认窗。
- 无 `document.edit` 与 `network` 权限，在 macOS Seatbelt / Linux Landlock 沙箱下离线运行。

## 开发验证

```sh
./sunbook --check-plugin "$PWD/examples/send-to-terminal"
python3 -B -m unittest discover -s examples/send-to-terminal -p 'test_*.py' -v
go test -race ./internal/terminal ./internal/plugin ./internal/ui -run 'Test.*Terminal|TestDetectAgent|TestSanitizeInput|TestPTY' -v
python3 scripts/smoke_send_to_terminal_plugin.py ./sunbook
make check
make smoke
```
