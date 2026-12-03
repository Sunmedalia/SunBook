# AI Complete

SunBook 官方行内幽灵文本代码补全（Ghost Text）示例插件，基于 `completion.inline.v1` 协议。在输入停顿或按 `Alt+\` 后，仅发送光标前后有界窗口上下文（默认前 12 KiB、后 4 KiB），以淡色幽灵文本展示单行/多行建议；按 `Tab` 整段采纳、`Ctrl+Right` 逐词采纳、`Esc` 取消。

仅依赖 Python 3.9+ 标准库，无需 pip 安装。

## 快速上手（本机 Ollama）

1. 启动 Ollama 并拉取轻量 FIM 代码补全模型：
   ```sh
   ollama pull qwen2.5-coder:1.5b
   ollama serve
   ```
2. 在 SunBook 中执行 `F1 → Plugins: Install Local Plugin…`，选择本目录 `examples/ai-complete`，在 Plugins 面板审核权限（`completion.inline`、`network`）并启用。
3. 打开 **Configure…**（默认地址 `http://127.0.0.1:11434/v1/completions`，模式 `fim`，模型 `qwen2.5-coder:1.5b`），运行 **Test Connection…** 验证连通性。
4. 打开任意代码文件编辑，停顿 400ms 或按 `Alt+\` 即可看到幽灵文本补全。

## 支持的服务模式

- **`fim`**（推荐，延迟最低）：兼容 OpenAI `/v1/completions`（带 `prompt` + `suffix`）以及 Ollama 原生 `/api/generate`（带 `prompt` + `suffix`）。
- **`chat`**：兼容任意 `/v1/chat/completions` 接口（自动清理模型可能输出的 Markdown 围栏）。

## 隐私与安全

- 只声明 `completion.inline` 与 `network`，无 `document.edit`、`terminal.write` 权限，且不能读取工作区磁盘文件。
- 宿主默认跳过 `.env`、`*.key`、`*.pem`、`id_rsa*`、`*secret*`、`*credentials*` 等敏感文件，并在未信任/只读工作区完全禁用。
- 远程地址强制 HTTPS，禁用重定向与代理继承，API Key 保存在权限 `0600` 的 `.plugin-settings.json` 中，绝不写入日志或错误输出。

## 开发验证

```sh
python3 -m unittest discover -s examples/ai-complete -p 'test_*.py' -v
go run ./cmd/sunbook --check-plugin "$PWD/examples/ai-complete"
```
