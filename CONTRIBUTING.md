# Contributing to SunBook

Keep editor mutations on the UI event loop. File IO, Git operations, and
language servers must deliver bounded background results and reject stale
results before modifying editor state. Preserve uncommitted working-tree changes,
unsaved buffers, Unicode grapheme boundaries and existing undo semantics.

## Local checks

```sh
make check
make smoke
go mod verify
```

Use focused tests during development, then run these gates before submitting.
The existing CI runs them on macOS, Linux, and Windows. Changes to rendering
should be checked in both a dark and a light theme, with keyboard and mouse
input and a narrow terminal.

## Review notes

Explain the final behavior, why it is needed, and the checks actually run.
Describe remaining platform or dependency gaps.
Keep unrelated local changes intact; do not include generated binaries, caches or
personal configuration in the change.
