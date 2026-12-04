# Java (`jdtls`) Language Server Plugin

Declarative LSP plugin that connects SunBook's built-in LSP client to Eclipse JDT Language Server (`jdtls`) for `.java` files in trusted workspaces (both local and Remote-SSH).

Each workspace automatically receives an isolated `-data ${cacheDir}` index directory managed by SunBook on the execution host, with a 60-second initialization timeout for cold Maven/Gradle imports.

## Prerequisites

Install JDK 17+ and `jdtls` on the machine where your workspace lives:

```sh
# macOS
brew install jdtls
```

## Install & Enable

1. Open **Plugins** sidebar (`Local…` / `i`) and select this folder, or install **Java (jdtls)** from the Plugin Store.
2. Select the plugin, review the `lsp.server` permission, and enable it.
3. Optional: open **Configure…** to customize the `jdtls` binary path or pass JVM flags via **Extra Arguments** (for example `--jvm-arg=-Xmx2G`).
