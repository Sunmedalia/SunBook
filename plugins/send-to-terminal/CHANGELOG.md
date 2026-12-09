# Changelog

## 2.0.1

- Auto-detect target shell (`pwsh.exe`, `powershell.exe`, `cmd.exe`, Git Bash / POSIX shells, and Remote-SSH target OS) when quoting file paths sent to terminals.
- Added Windows script language mappings (`.ps1`, `.psm1`, `.psd1`, `.bat`, `.cmd`, `.cs`), cross-platform path basename handling, and `.exe`-normalized foreground process checks.

## 2.0.0

- Rewritten as a zero-dependency native Go binary using `sdk/go/sunbookplugin`.
- Preserves all 7 commands, editor toolbar button, settings, and agent formatting behavior.
