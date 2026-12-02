# AI Explain

在 SunBook 中左侧保留真实代码编辑器，右侧显示 AI 生成的 Markdown 解释。不会插入注释、修改文件或产生编辑操作；插件只声明 `document.read` 与 `network`，没有 `document.edit` 权限。

依赖 Python 3.9+ 标准库、支持 `preview.markdown.static`、`preview.markdown.poll`、`settings.v1` 和 `settings.test.v1` 的 SunBook，以及一个提供 `/v1/chat/completions` 的 AI 服务。无需 pip 安装。

## 接入本机 AI

1. 启动本机 AI 服务，并准备模型。例如 Ollama：
   ```sh
   ollama pull qwen2.5-coder:7b
   ollama serve
   ```
   已运行 Ollama 时无需再次启动。接口依据 [Ollama 官方兼容文档](https://github.com/ollama/ollama/blob/main/docs/api/openai-compatibility.mdx)。
2. SunBook 中执行 F1 → **Plugins: Install Local Plugin…**，选择本目录 `examples/ai-explain`，在 Plugins 中审核并启用 **AI Explain**。
3. 插件详情选择 **Configure…**，或 F1 → **Plugins: Configure Plugin…** → **AI Explain**。设置 **API Endpoint**、**Model**；本机无需鉴权时 **API Key** 留空。默认地址为 `http://127.0.0.1:11434/v1/chat/completions`。每项 Enter 保存，Esc 取消；Settings → Plugin Settings… 也可进入。
4. 打开代码，F1 → **AI Explain: Explain File / Refresh**；或选中代码，执行 **Explain Selection / Refresh**。支持反向、多选区及中文、组合字符、Emoji。
5. 右侧先显示生成状态，完成后自动显示解释或具体错误，无需点击 **Refresh**。AI 请求在后台线程运行，初始化、命令和 ping 均不等待 AI，不受宿主单次命令 5 秒限制。

右侧 Source/Read 切换解释的 Markdown 源码/排版，鼠标独立滚动，中线可拖动，Esc 或 Close 关闭。右侧 `a` / Ctrl+Enter 等价于 Refresh，不应用任何内容。Tab 回左侧继续编辑。

解释基于执行命令时的快照，左侧修改不会覆盖解释，标题会显示 `source changed`。生成期间自动查询运行时的原始快照，修改代码或配置不会重复启动请求。完成后，Refresh 使用当前文件/选区重新运行相同命令；源码、选区、版本与配置均相同时复用当前任务/结果，不重复请求。错误后点击 Refresh 重试；要对相同源码重新生成，先执行 **Clear Cache (Then Refresh)**，再点击 Refresh 或运行 Explain。每次最多一个解释请求；处理旧快照时请等待完成，或重启插件取消。切换文件不会将旧文件解释显示在新文件旁。

## 接入云端 API

在 TUI 的 **Configure…** 中设置服务商提供的完整 HTTPS 聊天补全 URL、模型 ID 和 **API Key**，即可直连云端。输入密钥时显示 `*`，列表只显示已配置状态；空输入 Enter 保留原密钥，Ctrl+D 明确清除。仅支持非流式聊天补全协议，不直接支持 Anthropic/Gemini 原生接口。

配置保存到当前 SunBook 配置文件旁的 `<配置文件名>.plugin-settings.json`，例如 `config.json.plugin-settings.json`。保存采用原子替换，文件权限为 `0600`，API Key 为本机明文存储；不要分享该文件。配置通过协议只交给对应插件，插件无需读取用户文件或继承环境变量。使用不同 `--config` 时配置分别保存。

修改配置后下次命令或 Refresh 生效，不修改安装包、不需要重启或重新审核。正在执行的 AI 请求仍使用启动时的配置。旧开发版本的 `settings.json` 不再读取；请将原值填入 Configure。若希望密钥只保留在独立终端进程中，也可使用 [可选本机转发脚本](../../scripts/ai_explain_relay.py)：设置 `SUNBOOK_AI_ENDPOINT`、`SUNBOOK_AI_API_KEY` 后运行脚本，在 TUI 中把 Endpoint 设置为 `http://127.0.0.1:11435/v1/chat/completions`，API Key 留空。

## 测试配置与连接

安装并审核启用后，进入 **Configure…**，向下选择 **Test Connection…**；也可从 F1 执行 **AI Explain: Test Connection**。测试使用当前保存的配置：

- 检查 API 地址、模型、密钥格式与数值范围。
- 向配置的聊天补全接口发送固定消息 `Connection test. Reply with OK only.`，验证请求与非空响应。
- 自动等待后台结果，显示成功/失败与毫秒耗时，不需要手动 Refresh。
- 对鉴权失败（401/403）、接口或模型不存在（404）、限流或额度不足（429）、DNS、TLS、超时及无效响应提供修正提示。

测试会产生一次真实模型调用，使用已配置的输出 token 上限，可能消耗服务额度。HTTP 成功表示服务接受了当前请求；某些本机服务会忽略 API Key，不等于服务校验了密钥。测试不传当前文档、选区或路径，不显示服务返回的原始文本，不改变已有解释或配置。

结果窗口中 **Test Again** 重新发起测试，**Back to Configure** 返回配置；Esc 关闭后结果不会重新打开窗口，已经发出的请求可能继续在后台完成。请求期间仍可编辑文档并响应健康检查；正在用旧配置测试时如需切换配置，请等待该请求完成或重启插件。禁用状态只提示先启用，不执行插件代码。修改配置后重新测试使用新值。

## 最小 Prompt 测试

在配置页选择 **Test Prompt…**，或 F1 → **AI Explain: Test Prompt**，发送固定消息：

```text
What is 1 + 1? Reply with the digit only.
```

结果显示 prompt、期望值 `2`、模型实际回复和耗时。只有去除首尾空白后回复恰好为 `2` 才显示 **Prompt test passed**；其他非空回复会显示 **reply received** 和不匹配提示，空/无效响应及请求错误则显示失败。**Test Again** 重新执行同一 prompt 测试。

测试使用当前保存的服务、模型、API Key 和输出 token 限制，进行真实调用，可能消耗额度。不发送当前代码或路径，不修改现有解释。模型回复只展示最多 160 个字符，控制字符会移除，配置密钥的精确匹配会替换为 `[redacted]`；测试仅验证一个最小请求，不代表所有代码解释任务都可靠。

## 配置与权限

- **API Endpoint**（`endpoint`）：完整聊天补全 URL；远程必须 HTTPS，本机可 HTTP。不接受 URL 中的账号、查询参数或 fragment。插件不继承 HTTP 代理，不跟随重定向。
- **Model**（`model`）：服务端模型 ID。
- **API Key**（`api-key`）：可选，使用 `Authorization: Bearer …` 传递。
- **Explanation Language**（`language`）：解释语言，默认简体中文。
- **Request Timeout**（`timeout-seconds`）：网络超时，1–120 秒，默认 90（底层 socket 超时，非任务总耗时硬限制）。
- **Maximum Code**（`max-code-bytes`）：最多发送的 UTF-8 字节数，1–262144，默认 65536；超限请缩小选区。
- **Maximum Output Tokens**（`max-tokens`）：输出 token 限制，1–16384，默认 4096。服务端需支持该字段。
- `document.read`：读取当前未保存的代码与选区。整文件命令发送全文；选区命令仅发送选中片段、行号和字节范围，不发送路径或未选正文。
- `network`：连接配置的 AI 服务；云服务会收到所选代码，请选择适合代码保密要求的服务。

配置错误、空文件/选区、超大代码会立即返回可恢复错误。连接失败、超时、HTTP 错误、无效或超大响应在右侧显示错误，可重试；不会关闭协议进程或修改代码。最多读取 2 MiB 响应，最多显示 900 KiB AI 文本。任务和解释仅保留在插件内存，重启清空。AI 解释可能不准确，缺少上下文时请结合源码判断。

## 开发验证

```sh
python3 -m unittest discover -s examples/ai-explain -p 'test_*.py'
python3 -m unittest discover -s scripts -p 'test_*.py'
go run ./cmd/sunbook --check-plugin "$PWD/examples/ai-explain"
make check
make smoke
python3 scripts/smoke_ai_explain_plugin.py ./sunbook
```

测试用本地假服务和协议进程覆盖请求内容、后台等待、失败恢复与原文保留，不需要真实模型或云端密钥。
