# AI Complete (Native Go)

AI inline ghost-text code completion with automatic endpoint mode detection supporting OpenAI-compatible FIM (`/v1/completions`), Ollama (`/api/generate` and `/api/chat`), and Chat Completions (`/v1/chat/completions`), with reasoning-model `<think>` cleanup, prefix/suffix overlap deduplication, HTTP/2 connection reuse, a 32-entry LRU cache, and instant context cancellation.

## Requirements

- Zero external runtime dependencies (standalone native Go binary).

## Permissions

- `completion.inline`: receive bounded cursor context windows after typing pauses or `Alt+\`.
- `network`: call the configured HTTP(S) completion service.
