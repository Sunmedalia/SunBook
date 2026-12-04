# C / C++ (`clangd`) Language Server Plugin

Declarative LSP plugin that connects SunBook's built-in LSP client to `clangd` for C and C++ files (`.c`, `.h`, `.cpp`, `.cc`, `.cxx`, `.hpp`, `.hh`, `.hxx`) in trusted workspaces (both local and Remote-SSH).

## Prerequisites

Install `clangd` on the machine where your workspace lives:

```sh
# macOS (Xcode CLT or Homebrew)
brew install llvm

# Debian / Ubuntu
sudo apt install clangd
```

For CMake projects, generate `compile_commands.json` (`cmake -DCMAKE_EXPORT_COMPILE_COMMANDS=ON -B build`) and optionally set **Extra Arguments** to `--compile-commands-dir=build`.

## Install & Enable

1. Open **Plugins** sidebar (`Local…` / `i`) and select this folder, or install **C / C++ (clangd)** from the Plugin Store.
2. Select the plugin, review the `lsp.server` permission, and enable it.
3. Optional: open **Configure…** to customize the binary path or extra `clangd` arguments.
