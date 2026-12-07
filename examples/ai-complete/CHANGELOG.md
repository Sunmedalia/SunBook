# Changelog

## 1.1.2

- Updated vendored Python SDK to support host `popover.v1` protocol capability; existing inline completion commands are unchanged.

## 1.1.1

- Updated vendored Python SDK to parse optional `workspace`, `hostMetrics`, `hostMetricsError`, and `networkProxy` fields; existing inline completion commands are unchanged.

## 1.1.0

- Raised `max-tokens` limit to `16`–`4096` (default `128`) and `timeout-seconds` to `2`–`60` (default `10`), with clear setting descriptions.
- Added `api-mode: auto` (new default) to auto-detect FIM vs Chat endpoints (`/v1/completions`, `/api/generate`, `/api/chat`, `/v1/chat/completions`).
- Added reasoning/thinking model support: strips `<think>...</think>` blocks and reports a clear error when reasoning consumes all output tokens.
- Improved completion quality: strips leaked FIM/cursor tokens and truncated code fences, deduplicates current-line prefix repeats and multi-line/balanced suffix overlaps, trims trailing blank lines, supports multiple choices, and passes safe filename hints in Chat mode.
- Improved caching and diagnostics: invalidates cache on `max-tokens`/filename changes, skips caching empty results, bypasses cache on manual `Alt+\` triggers, extracts sanitized upstream HTTP error details, and fingerprints `test-connection` results by config.

## 1.0.0

- Initial release of AI Complete inline ghost-text plugin (`completion.inline.v1`).
- Supports OpenAI-compatible FIM (`/v1/completions`), Ollama native FIM (`/api/generate`), and Chat Completions (`/v1/chat/completions`).
- Background worker thread with `requestId` superseding, non-blocking `pending` polling, 32-entry LRU cache, and `test-connection` diagnostics.
