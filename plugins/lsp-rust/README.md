# Rust (`rust-analyzer`) Language Server Plugin

Declarative LSP plugin that connects SunBook's built-in LSP client to `rust-analyzer` for `.rs` files in trusted workspaces (both local and Remote-SSH).

## Prerequisites

Install `rust-analyzer` on the machine where your workspace lives:

```sh
rustup component add rust-analyzer
```

## Install & Enable

1. Open **Plugins** sidebar (`Local…` / `i`) and select this folder, or install **Rust (rust-analyzer)** from the Plugin Store.
2. Select the plugin, review the `lsp.server` permission, and enable it.
3. Optional: open **Configure…** to customize the binary path, extra CLI arguments, or `Cargo Check on Save`.
