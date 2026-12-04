# AI Complete Plugin (`ai-complete`)

AI 行内幽灵文本代码补全插件（`completion.inline.v1`），仅依赖 Python 3.9+ 标准库（也提供零依赖原生 Go 版本 `plugins/ai-complete`），支持：

- **自动识别模式（`api-mode: auto`，默认）**：按 Endpoint 路径自动选择 FIM 或 Chat；也支持手动指定 `fim` 或 `chat`。
- **FIM 模式**（推荐，低延迟）：OpenAI 兼容 `/v1/completions`、`/beta/completions`、`/fim/completions` 或 Ollama `/api/generate`（携带 `suffix`）。
- **Chat 模式**：兼容任何 OpenAI `/v1/chat/completions` 或 Ollama `/api/chat` 接口。
- **推理模型兼容**：自动剥离 `<think>...</think>` 思考块；若输出 token 全被思考过程耗尽会给出明确诊断提示。
- **智能清洗与去重**：剥离 Markdown 代码围栏与泄漏 FIM 标记，自动去除当前行前缀重复与括号平衡的后缀重叠。
- **安全与隐私**：仅在打字停顿（默认 400ms）或 `Alt+\` 时发送光标附近受限上下文窗口；远程接口强制 HTTPS；默认排除 `.env` / `*.key` / `*.pem` 等敏感文件。

## 快速开始（本地 Ollama）

1. 启动本地模型：
   ```bash
   ollama pull qwen2.5-coder:1.5b
   ollama serve
   ```
2. 在 SunBook 中执行 `F1 → Plugins: Install Local Plugin…`，选择 `dist/plugins/ai-complete`（Go 原生版）或 `examples/ai-complete`（Python 版），在 Plugins 面板审核权限（`completion.inline`、`network`）并启用。
3. 打开 **Plugins → AI Complete → Configure…**，填写 Endpoint / Model / API Key（可选），`max-tokens` 支持 `16`–`4096`（FIM 推荐 `128`–`256`，推理模型建议 `1024+`），`timeout-seconds` 支持 `2`–`60`，点击 **Test Connection…** 验证连通性。
4. 在编辑器中输入并停顿即可看到灰色幽灵文本（状态栏会显示 `AI completing…`）：
   - `Tab`：接受整段补全
   - `Ctrl+→` / `Alt+→`：逐词接受
   - `Alt+N` / `Alt+P`：切换多条候选
   - `Alt+\`：手动触发补全（跳过缓存重新请求）
   - `Esc`：取消补全

## 验证

```bash
python3 -m unittest discover -s examples/ai-complete -p 'test_*.py' -v
go run ./cmd/sunbook --check-plugin "$PWD/examples/ai-complete"
```
