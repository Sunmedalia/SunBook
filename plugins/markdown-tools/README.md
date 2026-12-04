# Markdown Tools (Native Go)

Live split Markdown preview beside editable source, conservative formatting, table of contents management, and task tracking.

## Requirements

- Zero external runtime dependencies (standalone native Go binary).

## Permissions

- `document.read`: scan Markdown structure, headings, tables, and task items.
- `document.edit`: propose previewed formatting, TOC, and task toggle edits.

## Commands

- `format-preview`: Format Markdown in Split Preview
- `update-toc`: Update Table of Contents
- `task-summary`: Show Task Progress
- `toggle-tasks`: Toggle Selected Tasks
