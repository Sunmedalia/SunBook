# Changelog

## 1.1.3

- Updated vendored Python SDK to support host `popover.v1` protocol capability; existing Send to Terminal commands are unchanged.

## 1.1.2

- Updated vendored Python SDK to parse optional `workspace`, `hostMetrics`, `hostMetricsError`, and `networkProxy` fields; existing Send to Terminal commands are unchanged.

## 1.1.1

- Updated vendored Python SDK to support host `statusbar.v1` protocol capability; existing Send to Terminal commands are unchanged.

## 1.1.0

- Added smart one-click `send` command (**Send Selection or File to Terminal / Agent**) with an editor toolbar **Send** button displayed beside **Find** once the plugin is enabled and a file is active (`toolbar.editor.v1`).
- When text is selected, clicking **Send** sends the selection using the configured Agent/Terminal format; when no text is selected, it sends an `@path ` reference to AI agent input boxes or a shell-quoted file path to regular terminals (falling back to buffer content for unsaved untitled buffers).

## 1.0.0

- Initial release of Send to Terminal for SunBook API v1 (`terminal.write.v1`).
- Added smart selection sending (`send-selection`), dedicated AI agent input targeting (`send-to-agent`), compact file/line references (`send-reference-to-agent`), interactive terminal picker (`choose-terminal`), submit mode (`send-and-run`), and whole-file sending (`send-file`).
- Supports UTF-8 byte-offset selections (Chinese, Emoji, combining characters, reverse and multiple selections), backtick-safe Markdown code fences, custom agent patterns, and configurable formats via `settings.v1`.
