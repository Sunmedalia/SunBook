# Changelog

## 1.0.0

- Initial release of Send to Terminal for SunBook API v1 (`terminal.write.v1`).
- Added smart selection sending (`send-selection`), dedicated AI agent input targeting (`send-to-agent`), compact file/line references (`send-reference-to-agent`), interactive terminal picker (`choose-terminal`), submit mode (`send-and-run`), and whole-file sending (`send-file`).
- Supports UTF-8 byte-offset selections (Chinese, Emoji, combining characters, reverse and multiple selections), backtick-safe Markdown code fences, custom agent patterns, and configurable formats via `settings.v1`.
