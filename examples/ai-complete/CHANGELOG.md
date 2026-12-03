# Changelog

## 1.0.0

- Initial release of AI Complete inline ghost-text plugin (`completion.inline.v1`).
- Supports OpenAI-compatible FIM (`/v1/completions`), Ollama native FIM (`/api/generate`), and Chat Completions (`/v1/chat/completions`).
- Background worker thread with `requestId` superseding, non-blocking `pending` polling, 32-entry LRU cache, and `test-connection` diagnostics.
