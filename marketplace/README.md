# SunBook Plugin Store

GitHub 托管仓库：https://github.com/Sunmedalia/SunBook-plugins

- Schema v2 目录（推荐，多平台原生 Go 二进制）：`https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/index-v2.json`
- Schema v1 目录（兼容旧版 SunBook `<= v0.5.1`）：`https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/index.json`

## 原生 Go 插件打包与发布（Schema v2）

官方原生 Go 插件源代码位于主仓库 `plugins/`，依赖零外部依赖的 `sdk/go`。

### 推荐官方发布路径（CI 工作流）

官方正式发布统一通过 [.github/workflows/plugins-release.yml](../.github/workflows/plugins-release.yml) 产出（`plugins-v*` tag 或手动 `workflow_dispatch`）：
- `ubuntu-latest` 构建 `linux/amd64`、`linux/arm64`（含 3 个通用声明式 LSP 插件）；
- `macos-latest` 启用 `--darwin-cgo` 构建 `darwin/arm64`、`darwin/amd64`（确保 macOS 版 `system-monitor` 内含原生 Mach 每核 CPU 与内存指标），并自动解压校验 `dashboard` 输出包含每核指标行 `| CPU 0 |`；
- `windows-latest` 构建 `windows/amd64`、`windows/arm64`（纯 Go 零 CGO，内含 Win32/NT 系统指标与 `.exe` 可执行文件），并用编译出的 `sunbook.exe --check-plugin` 逐一验证全部 6 款 Windows 原生插件及 3 款声明式 LSP 插件的自动识别与握手；
- `assemble` 任务合并并去重生成全部 **39 个 ZIP**（6 款原生插件 × 6 平台 + 3 款全平台声明式 LSP 插件）、`index-v2.json` 与 `SHA256SUMS`，并执行 `pluginpack verify-catalog` 校验所有 ZIP 哈希、必填 6 平台与 Windows PE `MZ` 文件头（产物不提交到主仓库 Git 历史）。

### 手动打包（必须在 macOS 上执行以包含 Mach 指标）

如需本地手动生成全部 6 平台发布包，请**在 macOS 主机**运行并显式传入 `--darwin-cgo`（在 macOS 上默认开启；在非 macOS 主机上打包 `darwin` 目标的 `system-monitor` 会直接拒绝，避免误发缺少每核指标的降级包）：

```sh
TAG=plugins-v2.1.0
go run ./cmd/pluginpack package \
  --targets darwin/arm64,darwin/amd64,linux/arm64,linux/amd64,windows/amd64,windows/arm64 \
  --darwin-cgo \
  --base-url "https://github.com/Sunmedalia/SunBook-plugins/releases/download/${TAG}" \
  --output dist/marketplace

go run ./cmd/pluginpack verify-catalog \
  --catalog dist/marketplace/index-v2.json \
  --packages-dir dist/marketplace/packages \
  --checksums dist/marketplace/SHA256SUMS \
  --require-platforms darwin/arm64,darwin/amd64,linux/arm64,linux/amd64,windows/amd64,windows/arm64
```

手动发布前请校验打包出的 macOS `system-monitor` ZIP 确实报告原生 Mach 每核指标而非负载均值估算：

```sh
tmp=$(mktemp -d)
unzip -q dist/marketplace/packages/system-monitor-*-darwin-$(go env GOARCH).zip -d "$tmp"
printf '%s\n%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"capabilities":["statusbar.v1","preview.markdown","preview.markdown.static"]}}' \
  '{"jsonrpc":"2.0","id":2,"method":"execute","params":{"command":"dashboard"}}' \
  | "$tmp/system-monitor/system-monitor" | grep -q '| CPU 0 |' && echo "Mach per-core metrics OK"
rm -rf "$tmp"
```

### 同步到 `SunBook-plugins` 商店仓库

发布时必须**先上传 ZIP 与 `SHA256SUMS` 到 GitHub Release，再更新 `index-v2.json`**（避免线上客户端拉取到新索引后下载 404）：

```sh
# 1. 创建 Release 并上传全部 39 个 ZIP 与 SHA256SUMS
gh release create "$TAG" \
  --repo Sunmedalia/SunBook-plugins \
  --title "SunBook Plugins $TAG" \
  dist/marketplace/packages/*.zip dist/marketplace/SHA256SUMS

# 2. 在 SunBook-plugins 本地克隆目录提交并推送 index-v2.json
cp dist/marketplace/index-v2.json /path/to/SunBook-plugins/index-v2.json
git -C /path/to/SunBook-plugins add index-v2.json
git -C /path/to/SunBook-plugins commit -m "chore(catalog): publish $TAG with Windows amd64/arm64 plugins"
git -C /path/to/SunBook-plugins push origin main
```

`schemaVersion: 2` 条目新增可选 `platforms` 映射（如 `"darwin/arm64"`、`"windows/amd64"`、`"windows/arm64"` → `{ "url", "sha256", "runtime" }`），也允许继续提供顶层通用 `url` / `sha256`（用于跨平台脚本或声明式 LSP 插件）。客户端会按当前 `GOOS/GOARCH` 自动匹配产物（在 `windows/arm64` 上若缺少原生条目会自动回退 `windows/amd64`）；若默认 `index-v2.json` 返回 404，则自动回退读取 `index.json`。

## 旧版 Python 示例包（Schema v1）

此目录保留旧版 `schemaVersion: 1` 发布目录与 Python 安装包的可审核副本。对应源代码位于主仓库 `examples/`，运行 `python3 scripts/package_plugins.py` 可复现生成固定时间戳的 ZIP 和 SHA-256 目录。发布新版本示例包时必须递增版本号并保持历史已发布 ZIP 字节不变；同步到 `SunBook-plugins` 时应先上传新版本 ZIP 到 `packages/`，再更新 `index.json`（Schema v2 同理：先运行 `plugins-release.yml` 并发布新版原生 ZIP 到对应 Release tag，再更新 `index-v2.json`），避免线上哈希漂移或外部下载 404。

## 安全与更新机制

目录和包下载仅接受 HTTPS GitHub 地址（含 GitHub Releases 资产重定向）；不提供签名发行方验证，目录维护者是信任来源。下载不会执行代码，安装后用户需另行审核权限并启用。

商店不会在后台静默自动更新插件。检测到更高版本时，可在 Plugin Store 点击 **Update** 安全更新：先下载并校验 SHA-256 与清单，再停用旧进程并原子替换目录（失败回滚、保留插件配置），新版本保持禁用直到用户完成权限审核后启用。网络不可用时可继续使用本地插件或从本地目录安装。
