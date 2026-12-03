# SunBook Plugin Store

GitHub 托管仓库：https://github.com/Sunmedalia/SunBook-plugins

- Schema v2 目录（推荐，多平台原生 Go 二进制）：`https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/index-v2.json`
- Schema v1 目录（兼容旧版 SunBook `<= v0.5.1`）：`https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/index.json`

## 原生 Go 插件打包与发布（Schema v2）

官方原生 Go 插件源代码位于主仓库 `plugins/`，依赖零外部依赖的 `sdk/go`。使用纯 Go 打包工具生成确定性多平台 ZIP、`index-v2.json` 和 `SHA256SUMS`（产物输出到 `.gitignore` 忽略的 `dist/marketplace`，不提交二进制 ZIP 到主仓库 Git 历史）：

```sh
go run ./cmd/pluginpack package \
  --targets darwin/arm64,darwin/amd64,linux/arm64,linux/amd64 \
  --base-url https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.0.0 \
  --output dist/marketplace
```

发布时将 `dist/marketplace/packages/*.zip` 与 `SHA256SUMS` 上传至 `SunBook-plugins` 的 GitHub Release，仅提交 `index-v2.json` 到仓库主分支。CI 中的 `.github/workflows/plugins-release.yml` 会自动在 Linux 与 macOS（为 `system-monitor` 启用 Apple SDK Mach CGo）上分别构建并合并最终 `index-v2.json`。

`schemaVersion: 2` 条目新增可选 `platforms` 映射（如 `"darwin/arm64"` → `{ "url", "sha256", "runtime" }`），也允许继续提供顶层通用 `url` / `sha256`（用于脚本或 WASM 插件）。新客户端会按当前 `GOOS/GOARCH` 自动匹配产物；若默认 `index-v2.json` 返回 404，则自动回退读取 `index.json`。

## 旧版 Python 示例包（Schema v1）

此目录保留旧版 `schemaVersion: 1` 发布目录与 Python 安装包的可审核副本。对应源代码位于主仓库 `examples/`，运行 `python3 scripts/package_plugins.py` 可复现生成固定时间戳的 ZIP 和 SHA-256 目录。

## 安全与更新机制

目录和包下载仅接受 HTTPS GitHub 地址（含 GitHub Releases 资产重定向）；不提供签名发行方验证，目录维护者是信任来源。下载不会执行代码，安装后用户需另行审核权限并启用。

商店不会在后台静默自动更新插件。检测到更高版本时，可在 Plugin Store 点击 **Update** 安全更新：先下载并校验 SHA-256 与清单，再停用旧进程并原子替换目录（失败回滚、保留插件配置），新版本保持禁用直到用户完成权限审核后启用。网络不可用时可继续使用本地插件或从本地目录安装。
