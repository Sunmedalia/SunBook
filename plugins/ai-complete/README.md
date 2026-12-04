# AI Complete (Native Go)

AI inline ghost-text code completion supporting OpenAI-compatible FIM (`/v1/completions`), Ollama (`/api/generate`), and Chat Completions (`/v1/chat/completions`), with a 32-entry LRU cache and instant context cancellation.

## Requirements

- Zero external runtime dependencies (standalone native Go binary).

## Permissions

- `completion.inline`: receive bounded cursor context windows after typing pauses or `Alt+\`.
- `network`: call the configured HTTP(S) completion service.
