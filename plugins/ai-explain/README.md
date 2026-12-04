# AI Explain (Native Go)

Explain files or selections with an AI chat completion service in a read-only split beside the source editor.

## Requirements

- Zero external runtime dependencies (standalone native Go binary).

## Permissions

- `document.read`: read the active file or selected code snapshot when explicitly invoked.
- `network`: send code snippets only to the configured HTTP(S) chat completions endpoint.
