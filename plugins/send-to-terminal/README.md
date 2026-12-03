# Send to Terminal (Native Go)

Send selected code, file paths, `@file:L1-L2` references, or entire files to SunBook's built-in terminals or running CLI coding agents.

## Requirements

- Zero external runtime dependencies (standalone native Go binary).

## Permissions

- `document.read`: read current document path, content, and selections.
- `terminal.write`: inspect built-in terminal metadata and propose sanitized terminal writes.
