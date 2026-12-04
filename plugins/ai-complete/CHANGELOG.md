# Changelog

## 2.1.0

- Raised `max-tokens` limit to `16`–`4096` (default `128`) and `timeout-seconds` to `2`–`60` (default `10`), with clear setting descriptions.
- Added `api-mode: auto` (new default) to auto-detect FIM vs Chat endpoints (`/v1/completions`, `/api/generate`, `/api/chat`, `/v1/chat/completions`).
- Added reasoning/thinking model support: strips `<think>...</think>` blocks and reports a clear error when reasoning consumes all output tokens.
- Improved completion quality: strips leaked FIM/cursor tokens and truncated code fences, deduplicates current-line prefix repeats and multi-line/balanced suffix overlaps, trims trailing blank lines, supports multiple choices, and passes safe filename hints in Chat mode.
- Improved performance and reliability: HTTP/2 keep-alive connection pooling, cache invalidation on `max-tokens`/filename changes, skip caching empty results, manual `Alt+\` cache bypass, upstream JSON error detail extraction, and config-fingerprinted `test-connection` results.

## 2.0.0

- Rewritten as a zero-dependency native Go binary using `sdk/go/sunbookplugin`.
- Uses Go `context.WithCancel` + `net/http` for race-free immediate cancellation of superseded requests.
