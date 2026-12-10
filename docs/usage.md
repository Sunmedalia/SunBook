# SunBook — User Guide

[返回中文 README](../README.md)

A Go terminal editor with VS Code style interaction, mouse selection, split views,
multiple cursors, language servers, Git, and an integrated shell. English UI;
macOS, Linux, and Windows (x86-64). 中文、Emoji 与组合字符按字素编辑，支持鼠标和键盘操作。

```sh
go build -o sunbook ./cmd/sunbook
./sunbook .                              # workspace
./sunbook --ade .                        # launch in ADE (Agentic Development Environment) mode
./sunbook --ide .                        # force classic IDE mode (overrides workspaceMode config)
./sunbook path/to/file.go                # file, with its parent as the workspace
./sunbook --remote ssh://devbox/srv/app  # Remote-SSH workspace (auto-deploys server)
./sunbook --doctor                       # external dependency report; no TUI required
```

Requires Go 1.26.2 or newer to build. Optional: `go install ./cmd/sunbook` to put
the binary in your Go bin directory. No external tools are required for basic
editing. Use a UTF-8 terminal with mouse reporting and truecolor support.

## Editor

- VS Code style activity bar with compact Explorer, Search, Source Control, and
  Plugins icons. Icons highlight on hover and selection; hover shows the panel
  name and shortcut. Both `activityIcons` and `fileIcons` default to `"auto"` so
  SunBook adapts to your terminal without missing-glyph tofu boxes: terminals
  with built-in Nerd Font symbols (Ghostty, WezTerm, Warp, Rio) automatically use
  Nerd Font, standard macOS/Windows terminals fall back to BMP Unicode buttons
  and pure width-2 Expressive file icons, SSH/generic Linux falls back to Classic
  + Unicode, and minimal consoles (`TERM=linux`/`dumb`) use Classic + 7-bit ASCII.
  Override via `SUNBOOK_ICONS=nerd|expressive|unicode|classic|ascii`, inspect with
  `sunbook --doctor`, or switch interactively in **Settings** with a live
  side-by-side preview and terminal glyph check.
  The bottom-left **Settings** gear opens theme, file icons, button/sidebar icons,
  plugin settings, word wrap, and font display preferences. In narrow windows use **Preferences: Settings…** in F1.
  Each opens a persistent left sidebar; clicking the active activity hides it.
  Ctrl+B hides/restores the sidebar while the activity bar stays visible.
  Each editor pane has its own independent tab bar and breadcrumb header.
  Drag file tabs to reorder them, move them across panes, or drop onto any
  pane's left/right/top/bottom edge to create nested splits (up to 8 panes);
  drop onto the outer workspace edge for a full-span dock. Drag a pane's
  breadcrumb header, empty tab bar, or a terminal/panel header to swap, merge,
  or re-dock panes (including parallel split terminals without restarting shells),
  or drag files directly from Explorer into any pane or edge. Esc cancels any
  drag and restores the original pane view. Drag any horizontal or vertical
  divider to resize; double-click a divider to reset to 50/50. On narrow
  terminals, inactive branches collapse non-destructively and restore automatically
  when widened.
- Clickable top toolbar: Open, Save, Find, Undo/Redo, Split, Terminal,
  More (command palette), and **Help** at the top right. Help opens a scrollable
  shortcut reference showing current keybindings and controls for each panel;
  Esc closes it. Actions use the same icon family as the activity bar; wider
  windows also show names for Open, Save, Find, Terminal, and Help.
  The Split button includes its name. Undo, redo, refresh, and menu controls use compact icons. Hover shows
  the operation and shortcut. Narrow windows use icon buttons for more actions;
  all actions remain available under More/F1. Raised button faces show hover,
  press, active, and disabled states; hover shows an action hint.
- Explorer's **New** button / Ctrl+N opens a single compact input. Leave it empty and
  press Enter to create an untitled draft, enter a workspace-relative or
  absolute filename to create an empty named file, or press **Tab** (or end the
  path with `/`) to create a folder. **File: New Folder…** (Ctrl+Shift+N or the
  Explorer header's New Folder icon) opens the input directly in folder mode and
  supports nested paths (such as `src/utils`); newly created folders are expanded
  and selected in Explorer so a follow-up New creates files inside them. Relative
  names use the selected Explorer folder, or the parent of the selected file.
  Click the workspace heading to select the root. The input shows the destination,
  and untitled drafts remember this directory for their first Save even if the
  Explorer selection later changes. Existing files and folders are never
  overwritten by New. For file creation, the parent directory must already exist.
  **Save** on an untitled draft opens a single-line
  filename prompt; Esc keeps its text and tab intact. Named files save directly.
- Explorer's trash button or **Delete** while its file list has focus opens a compact
  confirmation for the selected file. Confirming removes it from disk and refreshes
  Explorer, Search, and Git. Clean tabs close across both editor groups; dirty tabs
  keep their edits, and Save can recreate the deleted file. The command palette
  also provides **Explorer: Delete Selected File…** and **File: Delete Current File…**.
  Deleting a symlink removes the link itself. Folders are excluded from file deletion.
- Explorer, Search, and Source Control share inset headers, count badges,
  section bands, and clear selections. Explorer adds tree guides; long lists
  have scroll indicators. Git status and log refresh silently.
- A slate blue workbench with warm gold accents, inset input fields, framed
  dialogs, and a compact status bar. Long file tabs keep their close button
  visible. The configured background, foreground, and accent also shape the
  surrounding surfaces and selection colors.
- Eighteen built-in color themes (12 dark: SunBook, Tokyo Night, Dracula, Nord,
  Gruvbox Dark, Catppuccin Mocha, One Dark, Monokai, Rosé Pine, Solarized Dark,
  GitHub Dark, Evergarden; 6 light: GitHub Light, Catppuccin Latte, Tokyo Night
  Day, Gruvbox Light, Rosé Pine Dawn, Solarized Light), plus **Auto** and
  **Terminal Default** modes.
  Open the bottom-left **Settings → Theme…**; the first Settings row shows
  the current theme. **Preferences: Color Theme…** in F1 or Ctrl+K then Ctrl+T
  in the editor also opens the picker. It shows palette swatches, supports
  filtering by name or tone (`dark` / `light`), and on wide terminals renders a
  live side-by-side preview of the highlighted theme's palette, workbench tabs,
  syntax highlighting, and Git diff styles (`Ctrl+↑/↓` or wheel scrolls the
  preview pane).
  Selecting a theme updates the workbench and syntax colors immediately and
  remembers it in your active config file, including a custom `--config` path.
- Six font display presets (**Standard**, **Editorial Italic**, **Crisp Upright**,
  **Quiet Minimal**, **High Contrast**, and **Soft Reading**). Open **Settings →
  Font Display…**, **Preferences: Font Display…** in F1, or `Ctrl+K Ctrl+F`. On wide
  terminals the picker renders a live side-by-side typography showcase (tabs,
  breadcrumbs, terminal SGR attributes, syntax-highlighted Go code with ligatures
  and CJK text, inline diagnostics/blame, Markdown reading prose, icons, and curly
  underlines) that updates as you move through presets; `Ctrl+↑/↓` or the mouse
  wheel scrolls the preview pane. Selecting a preset applies across editor syntax,
  diffs, tabs, gutters, breadcrumbs, and Markdown previews and persists to the
  active config file.
- Explorer has an inline filename/path filter, including files in collapsed
  directories. Click the field, or press `/` / Ctrl+F
  while the Explorer is focused. Matching is case-insensitive and fuzzy.
  Down selects results, Enter opens a file, and Esc or `x` clears the filter.
  The selected file keeps its highlight and left marker after focus moves to
  the editor. Open / Quick Open also keep a distinct marker beside their icons.
  Normal expanded folders are restored when the filter is cleared. With
  ripgrep installed, filtering respects ignore rules; the fallback skips
  `.git`, `node_modules`, and `vendor` and lists up to 20,000 files.
- File and semantic folder icons appear in Explorer, Open / Quick Open, editor
  tabs, Search, and Git file lists with fixed-width icon columns so filenames
  align vertically. Common semantic directories (`.git`, `src`/`internal`/`pkg`,
  `docs`, `tests`, `.config`, `scripts`, `assets`, `plugins`, `node_modules`,
  `dist`/`build`, hidden folders) show distinct open/closed marks and colors, and
  quiet entries (dotfiles, dependencies, build output) subtly recede.
  **Auto** selects the safest theme for your terminal; **Nerd Font** uses
  high-compatibility BMP Devicons/Seti/FontAwesome glyphs; **Expressive** uses
  pure width-2 native Emoji with no `U+FE0F` width ambiguity; **Classic** uses
  universal text marks (`Go`, `Py`, `Rs`, `JS`, `C++`, etc.) and crisp geometric
  folders (`■`/`□`) with zero Nerd Font or Emoji requirements. Choose any mode
  under **Settings → File Icons…** with a live split-pane preview; switching
  applies immediately and persists to the active configuration.
- Single-click a file in Explorer or a Search result to open it in an italic
  **read-only preview** tab (preventing accidental edits while browsing; the
  status bar and breadcrumb bar show a clickable `READ-ONLY` indicator).
  Selecting another file reuses that preview tab. Click the active preview file,
  the same Search match, the focused preview tab, or the `READ-ONLY` badge again
  to unlock it for editing (dragging the tab also unlocks it). Enter,
  Open / Quick Open, and opening in a split open files directly for editing.
  Existing open files and unsaved changes are preserved when browsing previews.
- Click, drag, double-click a word, triple-click a line, scroll with the wheel.
- Editor groups, comparison panes, and text dialogs have a one-column scrollbar
  when content overflows. Click the track or drag the thumb to scroll without
  changing the cursor or editing content. Comparison panes scroll together.
- Alt+click adds a cursor. Ctrl+D selects a word and then its next occurrence.
- Shared documents in splits; independent selections and scroll positions.
- Unicode grapheme movement/deletion, automatic indentation and bracket pairing,
  line comments, line movement, multi-cursor edits, and transactional undo/redo.
- Syntax highlighting, file search/replace, quick open, and workspace search.
- Ctrl+P ranks workspace files by filename and fuzzy path matching, with recent
  files first when the query is empty. The file index is shared with Explorer.
  Add `:line[:column]` to jump (for example `main.go:20:5`); columns follow the
  displayed text, including tabs and wide characters. Recent files last for
  the current session.
- Ctrl+O opens a file browser with folders first, path completion with Tab,
  and an **↑ Up** button (or Alt+Up) to go to the parent directory. Click the
  directory path or press Ctrl+L to edit it, then Enter / **Go** to navigate.
  Tab returns from the path bar to the filename field; Esc cancels path edits
  before closing the dialog. Invalid paths keep the current folder visible.
  Enter or click on a list row opens a file or browses a folder. Relative, absolute, and `~/` paths are supported. A new
  filename opens an empty buffer that is written only when saved. Ctrl+Enter
  in either picker opens the file in the other editor group (when the terminal
  can report that key combination). Errors keep the picker open.
- UTF-8/BOM and LF/CRLF preservation, atomic saves with original permissions,
  dirty-file prompts, disk change detection, and reload/overwrite choices.
- Binary and non-UTF-8 files are rejected with a message. Existing symlinks are
  resolved when opened so saving does not replace the symlink.

## Keys

| Key | Action |
| --- | --- |
| F1 / Ctrl+Shift+P | Command palette (all actions) |
| Ctrl+P / Ctrl+O | Quick open / browse and open files |
| Ctrl+N / Ctrl+Shift+N / Ctrl+W | New file (`Tab` toggles folder) / new folder / close tab |
| Ctrl+S / Ctrl+Shift+S | Save / Save As |
| Ctrl+Z / Ctrl+Y | Undo / redo |
| Ctrl+C / Ctrl+X / Ctrl+V | Copy / cut / paste |
| Ctrl+A / Ctrl+D | Select all / add next matching selection |
| Ctrl+Alt+Up/Down | Add cursor above/below |
| Shift+arrows | Extend selection |
| Ctrl+Left/Right | Move by word |
| Alt+Up/Down | Move selected lines |
| Tab / Shift+Tab | Indent / outdent |
| Ctrl+/ | Toggle line comments |
| Ctrl+F / Ctrl+H | Find / replace in file |
| Ctrl+Shift+F | Search workspace (ripgrep) |
| Ctrl+G | Go to line[:column] |
| Ctrl+B / Ctrl+J | Toggle sidebar / panel |
| Ctrl+Shift+E | Show Explorer sidebar |
| Ctrl+Shift+G | Show Source Control sidebar |
| Ctrl+\ | Toggle split editor (merges tabs cleanly when collapsing) |
| Ctrl+K, \ / Ctrl+K, - | Split active editor Right / Down (nested splits) |
| Ctrl+K, Arrows / Ctrl+K, Ctrl+O | Focus pane Left/Right/Up/Down or cycle panes |
| Ctrl+K, F / S / = / M | Flip split axis / swap pane / equalize sizes / maximize pane |
| Ctrl+K, W / O / [ / ] | Close active pane / close other panes / resize narrower or wider |
| Ctrl+K, Ctrl+M | Move active tab to next editor pane |
| Ctrl+K, Ctrl+T | Choose color theme (editor) |
| Ctrl+Tab / Ctrl+Shift+Tab | Next / previous file tab |
| F4 | Open shell / switch focus between shell and editor |
| F6 | Cycle editor, active sidebar, and bottom panel focus |
| Ctrl+Space | Completion |
| F12 / Shift+F12 | Definition / references |
| F2 / Alt+H / Alt+Shift+F | Rename symbol / hover / format |
| Esc | Dismiss popup or reduce to one cursor |
| Ctrl+Q | Exit dialog: Keep in background, Quit completely, or Cancel |

In the shell, ordinary keys including Ctrl+C and modified keys (such as
Ctrl+Left/Right, Shift+Enter under Kitty/modifyOtherKeys TUIs, and Ctrl+Delete)
go to the child process. F1, F4, and F6 remain editor focus controls; sidebar
shortcuts and Ctrl+J also work with shell focus.
Click **Hide** in the panel header to hide it and keep all shells running.
Click **Right** / **Bottom** to switch dock position, or **Maximize** to expand
the panel over the editor area and restore it again. Drag the divider to resize
its width or height.
By default **Settings → Compact UI** (`"compactUI": true` in `config.json`, or
**Preferences: Toggle Compact UI** from F1) keeps the top toolbar (Open,
Save, Split, Terminal, Find, Help) and panel header controls (Problems, Terminal,
Right/Bottom dock) icon-only and abbreviates long terminal session titles (hover
to see the full title). Turn **Compact UI** off to display full text labels.
Click **Terminal +** to create an independent shell (or use **Terminal: New
Terminal in Current File Folder** from F1). Click the session switcher to open
a dropdown displaying live titles, detected AI agents, working folders, and
background bell/activity markers; use arrows + Enter to switch, `d`/`Delete` or
`×` to kill a session, `F2`/`r` to rename, and `n` to open a new one.
Scrollback supports a draggable one-column scrollbar, mouse wheel, and
Shift+PgUp/PgDn/Home/End; while reading history, incoming output keeps the
current lines pinned and a top-right badge jumps back to the bottom. In
alternate-screen apps (such as `less` or `man`), the mouse wheel translates to
Up/Down scrolling without leaking main scrollback.
Drag, double-click (word), or triple-click (line) to select terminal text (hold
Shift or use **Select Mode** to bypass child mouse reporting), then copy with
Ctrl+Shift+C or right-click; paste with Ctrl+Shift+V or right-click. When a TUI
app or AI agent (such as `pi`, `opencode`, `vim`, or `tmux`) enables terminal
mouse reporting, click **Select** in the terminal header (or press Ctrl+Shift+C
with no selection, or run **Terminal: Toggle Select / Copy Mode** from F1) to
enter pane-bounded Select Mode: drag/double-click/triple-click with the mouse
(wheel still scrolls alternate-screen transcripts) or navigate with arrows /
`hjkl` / `Space` / `v` / `V` / `Ctrl+A`, then press Enter / `y` / right-click /
**Copy** to copy and exit (Esc or `q` cancels). You can also run **Terminal:
Copy Visible Output** to copy the current terminal viewport in one step, and
child OSC 52 clipboard writes are forwarded automatically (including over
Remote-SSH and daemon sessions). Use the header **Find**
button (**Terminal: Find in Output…**) to search screen and scrollback output,
and Alt+Click / Ctrl+Click a `file:line:col` path in terminal output to open it
directly in the editor.
Press Alt+M (**View: Toggle Content Copy Mode**) to enter per-window Content Copy Mode:
SunBook keeps mouse reporting enabled so every other TUI element (toolbar, activity bar,
sidebar, tabs, pane buttons, split dividers, scrollbars, and dialogs) remains clickable,
while dragging, double-clicking, or triple-clicking inside any content box (editor code
area excluding gutter/scrollbar, terminal output bypassing child mouse reporting,
Markdown/plugin preview, Git Diff old/new panes, or Problems) strictly clamps selection
inside that box and automatically copies to the clipboard on mouse release while keeping
the highlight visible (Ctrl+C, right-click, or Enter re-copy; Alt+M, Esc, or clicking
the status bar `COPY MODE` badge exits).

Copying reaches your desktop clipboard through a local helper (`pbcopy`,
`wl-copy`, `xclip`, `xsel`) or the OSC 52 escape (including best-effort OSC 52
for SSH and web terminals that omit capability `52` from Primary DA, plus DCS
passthrough inside `tmux` and GNU `screen`). When running inside `tmux` (which
defaults to `set-clipboard external` and `allow-passthrough off`), add
`set -g allow-passthrough on` (or `set -g set-clipboard on`) to `~/.tmux.conf`
so OSC 52 reaches the outer terminal. When connecting over SSH from a local
`tmux` session (where `TMUX` is not forwarded to the remote host), set
`set -g default-terminal "tmux-256color"` and ensure `tmux-256color` terminfo is
installed on the remote host; with `TERM=screen-256color` and no `TMUX`/`STY`
environment variables, SunBook only emits raw OSC 52 rather than `tmux` DCS
passthrough. Some browser/web terminals (such as Alibaba Cloud Workbench) ignore OSC 52 (or
block clipboard writes over plain HTTP), so text copied inside SunBook cannot
directly reach the browser clipboard. SunBook provides **Native Copy Sheet** to
bridge this without picking up sidebars, line numbers, or split dividers:
press **Alt+C** anywhere (**View: Open Native Copy Sheet**), or press **`n`**
(or click the status bar `SHEET` badge) while in Content Copy Mode (`Alt+M`).
SunBook temporarily hides all workbench chrome, disables mouse reporting without
changing your saved `"mouseCapture"` setting, and renders only the selected (or
most recently copied) text cleanly from column 0 so you can drag-select and copy
natively in the browser (`Ctrl+C` / `Cmd+C` / right-click Copy). Use ↑/↓/PgUp/PgDn
to scroll, `w` to toggle line wrapping (←/→ to pan when wrap is off), `Esc` /
`Enter` / `q` / `Alt+C` / `Alt+M` to close (and exit Copy Mode when opened from
Copy Mode), or `Backspace` / `b` to return to Copy Mode to pick another snippet.
If you regularly use a web SSH console without OSC 52, open **Settings → Copy
Mode Native Sheet…** (persisted as `"copyModeNativeSheet"` in `config.json`) and
choose **`unconfirmed`** (recommended: automatically opens the Native Copy Sheet
after an `Alt+M` copy whenever neither a local system clipboard nor DA1-confirmed
OSC 52 is available) or **`always`** (always opens immediately on `Alt+M` copy;
default is **`off`**).

If you still prefer handing full-window selection directly to the host terminal,
turn off **Settings → Mouse Capture** (or press Alt+Shift+M, or run **Preferences: Toggle
Mouse Capture**): SunBook stops reading the mouse across the entire UI, the
status bar shows `MOUSE OFF`, and the host terminal's own drag-select and copy
work again. Press Alt+Shift+M (from any panel, including the terminal) to turn
capture back on. While capture is on, a terminal with **Keys Off** sends Alt+Shift+M
to the shell like any other key. The choice is saved as `"mouseCapture"` in
`config.json` and automatically synced across all running SunBook windows and
background daemons (including on daemon reattach and when editing `config.json`
directly).
Exited sessions retain their output and exit status for inspection and copying;
press Enter or `r` (or click **Restart**) to restart in-place keeping the same
tab slot, name, and working directory, or click **Kill** to close.
Optional `config.json` keys: `"terminalScrollback"` (`500`–`100000`, default
`10000`) and `"shellArgs"` (for example `["-l"]`). Quitting completely or
switching workspaces closes the integrated terminals. Detaching from a local
background daemon keeps its terminals running.

Traditional terminals cannot distinguish some combinations (for example,
Ctrl+H and Backspace, or Ctrl+Space and NUL), and may reserve Cmd/Alt shortcuts.
Modern keyboard protocols improve this; F1 and configurable bindings provide
alternatives. If Alt+click is intercepted by the terminal, use Ctrl+Alt+Down or
the command palette to add cursors. Use the terminal's selection modifier
(often Shift) to select terminal text instead of editor text. The input method
and candidate window belong to the host terminal.

Clipboard uses `pbcopy`/`pbpaste` on macOS, `wl-copy`/`wl-paste` on Wayland, or
`xclip` under X11. An internal clipboard remains available when these fail.
Modal text fields support Ctrl+V and Ctrl+U to clear the field.

## Language services

Install the tools you want; SunBook never downloads or installs them.

```sh
go install golang.org/x/tools/gopls@latest
npm install -g pyright typescript-language-server typescript@6
# Python formatting; use your preferred Python package manager:
pipx install ruff
# Workspace text search:
brew install ripgrep         # macOS
# sudo apt install ripgrep   # Debian/Ubuntu
```

The current gopls release may require a newer Go toolchain than SunBook itself;
Go's toolchain selection handles that, or install a gopls version compatible
with your toolchain. TypeScript 6 supplies `tsserver.js`; TypeScript 7 packages
without that file are not compatible with this TypeScript server setup.

Go uses gopls. Python uses Pyright for intelligence and declarative Ruff
formatting by default (falling back to LSP formatting when `ruff` is not
installed). JS/JSX and TS/TSX use typescript-language-server with TypeScript.
Multiple language servers can collaborate on the same file (configured via
`servers` or declarative LSP plugins with optional `extensions`, `fileNames`,
`priority`, `exclusive`, and `disabledCapabilities`): diagnostics are tracked
per server without overwriting each other, hover/completion/definition/references/code
actions aggregate across capable servers, and single-owner actions (formatting,
rename, document symbols, inlay hints) route to the highest-priority capable
server. Available features: completion (including import edits), hover,
diagnostics, definition, references, rename preview, and formatting. A rename
updates editor buffers; use **File: Save All** to write them. Each modified
document has its own undo history. Resource operations and server-initiated
edits are not supported.

Servers start when a matching file is opened. Missing or failed servers leave
editing available. Run `sunbook --doctor`, then **Language: Restart Language
Servers** after fixing the installation. A project with a proper `go.mod`,
Python environment, or `tsconfig.json` gives better results than loose files.

## Git and terminal

Click the branch icon, use Ctrl+Shift+G, or **View: Source Control** from F1 to open the Git
sidebar. Staged files, tracked changes, untracked files, and conflicts have
separate counted groups and colored status badges. Click a group heading to collapse or expand its files. Up/Down navigates headings and files, Enter/Space toggles a heading, and Left/Right folds or expands it. Counts and group stage/unstage buttons remain available when collapsed; refreshing status and switching sidebars preserve fold state. A file with both staged and
unstaged edits appears in each group. Filenames stay readable in narrow sidebars;
hover shows the full path. Branch arrows show ahead/behind counts from local refs.


Click a row or press `d`/Enter to open an editor comparison tab. Staged changes
compare HEAD with Index; unstaged changes compare Index with the saved worktree.
Added and removed rows are aligned and colored, with line numbers and synchronized
vertical scrolling. Both snapshots use the editor's language syntax highlighting
while keeping red/green change backgrounds, including multiline comments and
strings. Click either pane to focus it; Tab switches sides, Left/Right
pan, `n`/`p` jump between changes, and the divider can be dragged. The comparison
is read-only: `o` opens the working file for editing; Ctrl+W / the tab's close
button restores the original editor. Open buffers and unsaved edits are preserved.
`D` shows the selected file's staged comparison. Binary files show byte counts.

Git log is shown at the bottom of the sidebar with commit hashes, subjects,
authors, relative times, and changed-file counts. Click a commit or press Enter
to expand its changed files as a directory tree; folders can also collapse.
Left/Right navigates and collapses/expands nodes; Up/Down moves through commits,
folders, and files. Click a file or press Enter to compare that commit's snapshot
with its first parent, including renamed/deleted files; the working tree is not
used. Press `d` to view the selected commit's full patch. The newest commit is
expanded initially. Refresh keeps expansion, selected files, and visible rows.
Its wheel scroll is independent of the change list.
`h`, **Log**, or Tab from the change list focuses it. Drag the log header divider up/down to resize the
log and change list; the size is remembered while switching sidebars. The header
arrow expands the log and restores the chosen size. **More →
Selected file history** restricts the log to that file (following renames);
**Log** returns to repository history. Background refresh keeps the selected
commit and scroll position without progress messages or flickering buttons. When already at the top, the log follows new commits; scrolling into older history keeps that view anchored.

`s` stages a file; `u` unstages it; `o` opens it. Group-header `+` stages the
entire group; `−` unstages all staged files. **More** also provides repository-wide
stage/unstage and repository details. `S` / `U` stage / unstage all changes.

Press `c` or click the message field to write a commit message. The composer wraps long lines and shows three lines when space permits. Paste a subject and description, or use Ctrl+J (Shift+Enter on supported terminals) to insert a newline. Enter or **Commit · N** commits the staged files; `N` is the staged file count. The button is disabled while Git is busy, when nothing is staged, or when conflicts remain. Drafts survive sidebar switches and failed commits; successful commits clear the submitted draft unless you have started editing another message. After a successful commit, the log returns to repository history and reveals the new commit at the top. Small terminals show one line while retaining the complete draft. Conflicts block commits
until resolved and staged. Git operates on saved files on disk. `/` or Ctrl+F
filters changed paths; Esc in the filter clears it. Small terminals provide the
filter in a prompt. Filtering does not change the scope of commits or group/batch
actions. F5 refreshes status. Errors and hook failures appear in the status
message, with a persistent error summary in the sidebar. Commit messages and
paths are passed directly to Git, never interpolated into shell commands.
Configure Git name/email and signing separately as usual. Use the clickable branch name or **Git: Manage Branches…** for local and remote-tracking branch operations. Network push/pull/fetch and discard-changes commands remain available through the terminal.

Click the magnifier or use Ctrl+Shift+F for the Search sidebar. It searches after a short
typing pause, or immediately with Enter / Go, using ripgrep regexes and smart
case. **Aa** forces case-sensitive matching, **W** matches whole words, and
`.*` switches between regular expressions and literal text. **...** reveals
include/exclude file globs, separated by commas (for example `src/**, *.go` and
`vendor/**`). Small windows use prompts for these fields. Results arrive as
search progresses, grouped into collapsible file sections with counts. Matching
text is highlighted even far into a long line; hover shows the full path. Click
a match or select it with arrows and Enter to jump and select its text. Tab
returns to the search input. At 2,000 matches the list reports its limit; narrow
the query or paths for more targeted results. Clear resets results; Stop cancels work.
The query, results, and scroll position remain when switching sidebars.
Explorer's filter and Git selection also keep their state. Terminal and
Problems stay in the independent bottom panel.

The terminal panel runs real Unix PTY sessions (multiple independent tabs per
workspace, defaulting to `$SHELL` or `/bin/sh` in the workspace directory) with
the full VT emulator, keyboard protocols, mouse selection/copy, scrollback
search, clickable `file:line:col` links, and session controls described in the
Keys section above.

## Background daemon sessions

By default on macOS and Linux, SunBook runs each project workspace in a per-directory background daemon so open tabs, unsaved drafts, embedded terminal shells, language servers, and plugins can survive closing the terminal:

- Press **Ctrl+Q** to open **Exit SunBook** with three options:
  1. **Keep in background** (default): detaches the current terminal and returns you to your shell while keeping all open buffers, running terminals, and LSP servers alive.
  2. **Quit completely**: runs the normal unsaved-file confirmation, saves the workspace session, and stops the daemon.
  3. **Cancel**: stays in SunBook.
- Closing a terminal window or losing an SSH connection automatically detaches the session into the background instead of killing it.
- Running `sunbook` again in the same project directory reconnects directly to its background daemon. If a parent directory already has a running daemon and you launch `sunbook` from a subdirectory, SunBook attaches to the nearest parent daemon and automatically opens, expands, highlights, and scrolls Explorer to that subdirectory.
- If another terminal is currently attached to the same project daemon, launching `sunbook` in a new terminal seamlessly takes over the session and cleanly detaches the previous terminal.
- CLI flags and Command Palette helpers:

```sh
sunbook --list-daemons                  # list running background project daemons
sunbook --kill-daemon [dir]             # stop daemon (refuses if buffers have unsaved edits)
sunbook --kill-daemon --force [dir]     # force stop daemon and discard unsaved edits
sunbook --kill-all-daemons [--force]    # stop all running background daemons
sunbook --no-daemon [path]              # run directly in the foreground without daemon mode
sunbook --no-session [path]             # foreground without restoring or saving the workspace session
```

Command Palette (`F1`) also provides **Session: Detach to Background**, **Session: Quit Completely (Stop Daemon)**, and **Session: Manage Background Daemons…**.

Use the same `--config` path to manage daemons started with a custom config.
`--no-daemon` runs in the foreground with normal session persistence.
`--no-session` also runs in the foreground and skips session restore and save.

## Online updates (GitHub Releases)

SunBook can check and apply updates directly from GitHub Releases (`Sunmedalia/SunBook`) using the same security model as the Plugin Store:

- **TUI**: open **⚙ Settings → Check for Updates…** or `F1 → SunBook: Check for Updates…`. The two-pane dialog shows your current version, latest release, platform asset, active network route, SHA-256 digest, and release notes. Press `Ctrl+D` to update, `Ctrl+G` to toggle `gh-proxy.com` (persisted as `updateUseGHProxy`, which inherits `pluginUseGHProxy` when unset), and `Ctrl+R` to refresh.
- **CLI**:

```sh
sunbook --check-update                  # check latest GitHub Release (auto gh-proxy fallback)
sunbook --check-update --gh-proxy       # check via gh-proxy.com directly
sunbook --update                        # download, verify SHA-256 + --version, atomically replace binary
sunbook --update --stop-daemons         # safely stop clean background daemons after updating
sunbook --update --force                # reinstall matching release (e.g. switch a dev build to official release)
```

- **Trusted manifest & `gh-proxy` fallback**: SunBook requires a trusted `SHA256SUMS` manifest (either authenticated directly via GitHub HTTPS or verified with a pinned SunBook Ed25519 release signature `SHA256SUMS.sig`) before downloading, validating the staged binary, or swapping executables. Large release archive downloads can route through `https://gh-proxy.com/` explicitly or as an automatic fallback when direct download fails, always verified against the trusted SHA-256 digest and swapped inside a cross-process lock that inspects static release metadata (without executing existing on-disk binaries) and rejects concurrent replacements or unintended downgrades. Release signing public keys are pinned in `scripts/release_signing.json`, isolating private signing secrets strictly to the `publish` workflow job and aborting publication if any configured signing or co-signing key is missing or mismatched. If neither direct GitHub `SHA256SUMS` nor a verified release signature is available, checks still display the detected version while installation is blocked.
- **Release key rotation & manual recovery**: Rotating from key `K1` to `K2` preserves automatic single-hop upgrades even for offline clients that skip a transition release:
  1. *Transition release*: add `K2` to `additionalPublicKeysHex` in `scripts/release_signing.json` while keeping `publicKeyHex` and `SUNBOOK_RELEASE_SIGNING_KEY` on `K1`.
  2. *Dual-signed rotation window*: switch `publicKeyHex` and `SUNBOOK_RELEASE_SIGNING_KEY` to `K2`, keep `K1` in `coSignPublicKeyHex`, and store `K1` in `SUNBOOK_RELEASE_COSIGN_KEY`. The `publish` job writes both signatures into `SHA256SUMS.sig` and verifies both independently, so clients still pinning only `K1` (having skipped the transition release) can verify and upgrade directly to `latest`.
  3. *Key retirement or emergency revocation*: once `K1` is retired (or immediately upon compromise), clear `coSignPublicKeyHex` and remove `SUNBOOK_RELEASE_COSIGN_KEY`. Any older client that remained offline past `K1`'s retirement—or across an emergency revocation—will refuse the `K2`-only signature; upgrade it manually by downloading the matching `sunbook_<ver>_<os>_<arch>.tar.gz` and `SHA256SUMS` directly from `https://github.com/Sunmedalia/SunBook/releases/latest`, verifying `sha256sum --check SHA256SUMS` (or `shasum -a 256 -c SHA256SUMS`), and replacing the installed `sunbook` binary.
- **Daemon restart guidance**: replacing the binary on disk is atomic and safe while daemons are running. After updating, TUI and CLI (`--stop-daemons`) filter candidates to older versions only and refuse to stop any daemon with an attached client, running terminal(s), or unsaved edits (verified atomically on the daemon event loop before committing shutdown).

## Remote-SSH workspaces

Open **Remote** (Ctrl+Shift+R), choose **Remote-SSH: Connect to Host…** from F1,
or use an SSH URL:

```sh
sunbook ssh://devbox/srv/app
sunbook --remote ssh://alice@example.org:2222/home/alice/app
```

SunBook uses the local OpenSSH client and your `~/.ssh/config`, including host
aliases, identity files, and jump hosts. The app can prompt for credentials and
host-key confirmation. Editing and rendering run locally. File operations,
workspace search, Git, language servers, and integrated shells run on the remote
host, using the tools installed there.

SunBook installs or reuses a compatible server under
`~/.sunbook-server/bin/<build-id>/sunbook` on macOS or Linux (AMD64 or ARM64).
Use **Remote-SSH: Server Download Strategy…** to configure deployment:

| Strategy | Deployment when the remote server binary is missing |
| --- | --- |
| `auto` (default) | Try a verified release download on the remote host, then prepare and upload a binary from the client if needed. |
| `local` | Prepare and upload the binary from the client. |
| `remote` | Require the remote host to download and verify the release. |
| `off` | Require a compatible binary to be present on the remote host. |

For offline deployment, set `ssh.localServerBinary` to a compatible local
binary. A development checkout can also cross-build with Go when
`ssh.allowDevCrossBuild` is enabled. For connection issues use
**Remote-SSH: Show Connection Log** or **Remote-SSH: Reconnect**.

Plugins continue to run inside the client's local sandbox while integrating
seamlessly with the connected SSH host: **System Monitor** (`system.metrics`)
displays live CPU, memory, and disk usage from the remote SSH server;
**Configure…** supports per-SSH-host settings overrides (`Scope: SSH <host>`)
for remote LSP binary paths, mount paths, and AI endpoints; **Check Language
Server…** probes binaries on the remote host's `PATH` and surfaces remote LSP
stderr; **Send to Terminal** detects remote AI agents using process inspection
plus OSC title fallback; and **AI Complete** / **AI Explain** provide an opt-in
`use-ssh-network` setting (`yes` / `no`, default `no`) to route requests through
the SSH server's network (such as Ollama running on the remote host).

## Configuration

Defaults work without a config file. `--doctor` prints the default path:

- macOS: `~/Library/Application Support/SunBook/config.json`
- Linux: `$XDG_CONFIG_HOME/SunBook/config.json` or `~/.config/SunBook/config.json`

See [config.example.json](../config.example.json), or pass `--config path.json`
before the positional path. Configuration merges with defaults. The `servers`
keys are `go`, `python`, and `typescript`. Keybindings map lowercase key names
to command IDs; set an ID to `""` to disable a binding. The modifier order is
`ctrl+alt+shift+key`; chords use a space, such as `ctrl+k ctrl+o`.

Set a theme with `"theme": {"name": "nord"}`. Available dark names are `sunbook`,
`tokyo-night`, `dracula`, `nord`, `gruvbox-dark`, `catppuccin-mocha`, `one-dark`,
`monokai`, `rose-pine`, `solarized-dark`, `github-dark`, and `evergarden`;
available light names are `github-light`, `catppuccin-latte`, `tokyo-night-day`,
`gruvbox-light`, `rose-pine-dawn`, and `solarized-light`; adaptive terminal modes
are `auto` and `terminal-default`. Auto queries the host terminal's default foreground/background
with OSC 10/11 and selects matching light/dark syntax colors. It rechecks on focus
and every two seconds. Unsupported terminals fall back to `COLORFGBG`, then
terminal defaults. Terminal Default leaves every workbench background unset,
preserving terminal transparency, and uses default/ANSI text and syntax colors.
Selections use terminal reverse video. Explicit colors emitted by child terminal
applications remain intact. You can
override a preset's `background`, `foreground`, `accent`, or `syntax` fields;
existing configs with just custom colors continue to work. Picking a theme in
the UI replaces those theme overrides and preserves other config settings.

`fileIcons` accepts `auto` (default terminal-aware selection), `nerd` (BMP Nerd
Font Devicons/Seti + semantic folders), `expressive` (pure width-2 native Emoji),
or `classic` (universal text + geometric folders). `activityIcons` accepts
`auto` (default), `nerd`, `unicode` (standard BMP symbols), or `ascii` (7-bit
safe) for toolbar, activity bar, panel, and status bar controls. `fontDisplay`
accepts `default` (Standard),
`editorial` (Editorial Italic), `crisp` (Crisp Upright), `minimal` (Quiet Minimal),
`contrast` (High Contrast), or `reading` (Soft Reading) to configure terminal
typographic presentation across syntax highlighting, workbench chrome, gutters,
and Markdown previews. The Settings gear configures them separately;
selection applies immediately and is saved without changing other configuration
fields. **Preferences: File Icon Theme…**, **Preferences: Button & Sidebar Icons…**,
and **Preferences: Font Display…** (`Ctrl+K Ctrl+F`) also open the corresponding
choices directly from F1.

Optional fields (including Multi-LSP server options and declarative external
formatters — formatters run without a shell over stdin/stdout only in trusted,
writable workspaces, locally or over Remote-SSH):

```json
{
  "shell": "/bin/zsh",
  "pythonPath": "/path/to/project/.venv/bin/python",
  "extraPaths": ["~/custom-tools/bin"],
  "tools": {
    "ruff": "~/tools/bin/ruff"
  },
  "toolProbeShell": "login",
  "toolDetectMason": true,
  "toolCatalogDisableBuiltin": false,
  "toolRecipes": {
    "clangd": { "disabled": true },
    "yaml-ls": {
      "name": "YAML Language Server",
      "category": "lsp",
      "binaries": ["yaml-language-server"],
      "strategies": [
        { "kind": "npm-prefix", "packages": ["yaml-language-server"] }
      ]
    }
  },
  "servers": {
    "typescript": {
      "initializationOptions": {
        "tsserver": { "path": "/path/to/typescript/lib/tsserver.js" }
      }
    },
    "python": {
      "priority": 20,
      "disabledCapabilities": ["documentFormattingProvider"],
      "settings": { "python": { "analysis": { "typeCheckingMode": "basic" } } }
    },
    "ruff": {
      "command": "ruff",
      "args": ["server"],
      "extensions": [".py", ".pyi"],
      "languageId": "python",
      "priority": 10
    }
  },
  "formatters": {
    "ruff": {
      "command": "ruff",
      "args": ["format", "--stdin-filename", "${file}", "-"],
      "timeoutSec": 10
    }
  },
  "formatByLanguage": {
    "python": {
      "formatters": ["ruff"],
      "mode": "first_available",
      "lspFallback": "fallback"
    }
  }
}
```

### Layered Tool & Language Server Resolution

SunBook resolves language servers, formatters (`ruff`), and CLI tools (`rg`, `git`, `ssh`) through a unified 6-tier pipeline on both local and Remote-SSH hosts:

1. **Explicit overrides**: `servers.<lang>.command`, `tools.<name>`, plugin `command` settings, or per-host `ssh.hosts.<alias>.{servers,tools}`.
2. **Trusted project environments** (dev tools/LSPs only, never in Read-Only/untrusted folders): `pythonPath` sibling directory, `$VIRTUAL_ENV/bin`, `$CONDA_PREFIX/bin`, `.venv/bin`, `venv/bin`, and `node_modules/.bin`.
3. **Extra search directories**: `ssh.hosts.<alias>.extraPaths`, `ssh.extraPaths`, and global `extraPaths` (with `~` expansion).
4. **Active `$PATH`** (including live `PATH` / `VIRTUAL_ENV` / `CONDA_PREFIX` forwarded when attaching to a local background daemon).
5. **SunBook Managed Tools**: isolated directory next to `config.json` (`<configDir>/tools/bin` locally, `~/.sunbook-server/tools/bin` on Remote-SSH).
6. **Lazy toolchain probe**: login shell (`toolProbeShell`: `"login"`, `"interactive"`, or `"off"`) plus well-known toolchain directories (`uv`/`pipx`, `pyenv`, `conda`, `mise`, `asdf`, `nvm`, `fnm`, `pnpm`, `bun`, `volta`, `go`, `cargo`, `homebrew`, and optional Neovim Mason when `toolDetectMason` is enabled).

Open **F1 → Tools: Manage Language Servers & Tools…** (or **Settings → Tools & Language Servers…**) to inspect which tier resolved each tool, configure `extraPaths`, toggle/customize install catalog recipes, or install missing tools into SunBook's isolated managed directory without modifying your system `$PATH`. Run `sunbook --doctor` for a full layered report from the command line.

File search uses fuzzy filename matching. File find/replace uses literal,
case-sensitive text; workspace search uses ripgrep regular expressions and
smart case, respects ignore rules, and displays up to 2,000 results. Syntax
highlighting is disabled above 2 MiB; basic editing remains available. The
editor is intended for ordinary source files; it is not a large-file viewer.

## Development and verification

```sh
make check                  # tests with race detection, then vet
make smoke                  # real PTY UI test; requires git and ripgrep
SUNBOOK_LSP_INTEGRATION=1 go test ./internal/lsp -run TestRealServers -v
go test ./internal/text -run '^$' -bench . -benchmem
```

The optional LSP suite requires all three servers in PATH; normal tests use
a local protocol fixture. Core tests cover randomized piece-table operations,
Unicode and UTF-16 positions, undo/redo, disk conflicts, encoding/permission
preservation, mouse hit testing, split synchronization, modal save decisions,
Git operations in temporary repositories, and shell ANSI/resize/interrupt.
CI runs tests, vet, plugin handshake checks, and release archive verification across
Linux, macOS, and Windows (including race detection and PTY smoke tests on Unix).

Code is divided into `text` (AVL piece tree/extmarks/history), `editor`
(documents/views/display map), `syntax` (incremental Tree-sitter/Chroma),
`ui` (event loop/rendering/commands), `daemon` (per-project background sessions on Unix),
`remote` (Remote-SSH client/server/mux/askpass), `plugin` (API v1/Landlock/Seatbelt/Win32 Job Objects),
`search`, `lsp`, `git`, `terminal` (Unix PTY & Windows ConPTY), `clipboard` (macOS/Wayland/X11/Win32), and `config`.
The UI event loop owns mutable editor state. Workers post immutable, version-checked results.
On Windows (Windows 10 1809+ / Windows 11, Windows Terminal recommended), SunBook runs in
standalone foreground mode (background daemon mode is macOS/Linux only) and uses `%AppData%\SunBook\config.json`.
SunBook does not provide DAP debugging, Vim modes, or VS Code configuration imports.


## Branch management

Click the branch name in Source Control or the status bar, or run **Git: Manage Branches…** from F1. Filter local and locally known remote branches, then open a branch's actions. Create and switch from HEAD, create a remote tracking branch, switch local branches, rename, safely delete merged branches, merge into the current branch, and set an upstream. Branches checked out in another worktree are marked and cannot be switched to here.

Switching and merging offer **Save all and continue** when editor buffers are modified. Cancelling keeps the branch and all unsaved buffers. Git decides whether saved working-tree changes can be carried across; SunBook never automatically stashes or discards them. Operations check that HEAD has not changed since the branch picker was loaded. Merge conflicts remain in the working tree and Source Control. Reopen Branches to **Abort current merge…**, which explicitly confirms discarding the merge resolution. Use the terminal for fetch/pull/push or other network operations.

## Local process plugins

Open the puzzle activity or **Plugins: Manage Installed Plugins**. **Install…** copies a local folder into `plugins/<id>/` alongside the active configuration file; the new plugin remains disabled until its manifest and editor permissions are reviewed. Use Enter for actions, `i` to install, `r` to refresh, and Esc to return to the editor. Settings also includes Plugins.

Enable a trusted plugin to contribute F1 commands; disable it to stop its process and remove those commands. Text edits are previewed, version-checked, applied atomically to the active buffer, and undone in one step. Plugin output is shown in a scrollable result view. The status bar and sidebar show readiness, restart attempts and quarantine states. Ordinary command errors do not crash an extension; crashes, timeouts and protocol errors trigger bounded automatic restarts. **Restart plugin** clears a quarantine circuit. The host monitors health and installed package contents every 30 seconds; changing code or the manifest requires reapproval. The approval dialog shows platform protection; Ctrl+↑/↓ scrolls its details and ←/→ pans long permission lines on narrow screens.

API v1 uses JSON-RPC over newline-delimited stdio and keeps plugins out of the editor process. On macOS, a required OS sandbox limits filesystem access and denies networking by default; declaring `network` explicitly allows it after review. A sandbox failure never falls back to unrestricted execution. On Linux, kernels with Landlock LSM (≥ 5.13; ABI v4+ adds TCP restriction and ABI v6+ adds IPC scoping) enforce unprivileged kernel sandboxing, while older kernels report process-only isolation explicitly in the review modal. Both platforms filter inherited environment variables and use a disposable private HOME/TMPDIR, removed on shutdown/restart. See [Plugin development and release rules](plugins.md), the [manifest schema](plugins/manifest-v1.schema.json), the zero-dependency [Go SDK](../sdk/go) and native Go plugins under `plugins/`, or the [Python SDK](../sdk/python/sunbook_plugin.py) and reference examples under `examples/`.

```sh
make build-plugins
sunbook --check-plugin /absolute/path/to/dist/plugins/text-tools
```

This check starts local plugin code and verifies initialization and ping without running contributed commands. Official native Go plugins require no external Python/Node runtime; third-party script plugins continue to work when their interpreter is installed. **Plugins → Store…** (`F1 → Plugins: Browse Store…`) supports both Catalog Schema v2 (per-platform native binaries via `platforms`) and legacy Schema v1 catalogs, with SHA-256 verified installation, optional `gh-proxy` acceleration, and SemVer-checked safe one-click updates (with atomic swap, rollback on failure, preserved `.plugin-settings.json`, and mandatory re-approval before enabling) for the official plugins (`ai-complete`, `ai-explain`, `markdown-tools`, `send-to-terminal`, `system-monitor`, and `text-tools`). Release archives contain only the standalone `sunbook` binary; official native Go plugin sources live under `plugins/` with the Go SDK under `sdk/go`.

The installable **Markdown Tools** example adds **Format Markdown in Split Preview**. Run it from F1 to open a live reading pane immediately to the right of the original file, without adding a tab. Keep editing, pasting, saving and undoing in the left editor; unsaved Markdown renders in the background after a roughly 100 ms pause. Click **Format** (or F1 → **Plugins: Format / Refresh Preview**) to explicitly format the current source with one-step undo, then Ctrl+S to save. Formatting never replaces edits made while the plugin is running. **Source/Read** switches the right pane to the current Markdown source; **Close** removes it. With focus in the right pane, `a` / Ctrl+Enter formats, `v` toggles, Tab returns to editing, and Esc closes. Drag the divider to resize; panes scroll independently. Switching files hides the preview until you return to its source. Existing editor groups are preserved. Code, HTML blocks and front matter are preserved by the formatter; the terminal reading view does not execute HTML or load images. See the [plugin README](../examples/markdown-tools) for formatting rules and limitations.

## ACP Coding Agents & Multi-File Diff Review

SunBook includes native **ACP (Agent Client Protocol)** support and an aggregated **Multi-File Diff Review** workflow designed for both ACP agents and external CLI agents running inside SunBook's integrated terminal.

### ADE Mode & Multi-Lane Multiplexing

SunBook includes a first-class **ADE (Agentic Development Environment)** workbench mode built directly on top of the same live runtime state as IDE mode—switching between IDE and ADE never restarts running agent turns, loses unsaved editor buffers, restarts PTY terminals, or drops queued permission requests:

- **One-Click Switch & CLI Flags**: Toggle live between IDE and ADE with **Alt+Shift+A**, **Ctrl+K A**, or the top toolbar `[ IDE | ✦ ADE ]` segmented switch (and status bar badge). Launch directly with `sunbook --ade` or `sunbook --ide` (forwarded on daemon attach), or set `"workspaceMode": "ide" | "ade" | "last"` in `config.json` / **Settings → Code & AI**. Read-Only workspaces remain in IDE mode until trusted.
- **Multi-Lane Execution & Viewport Multiplexer**:
  - Run multiple concurrent heterogeneous or homogeneous agent lanes (SunBook Native + external ACP agents such as Claude Code, Codex, Gemini CLI) in parallel; inactive lanes continue streaming in the background and are protected by the background daemon (`sunbook --list-daemons` shows `[ADE]` and active/running lane counts).
  - Switch viewport layouts between **Focused**, **Split H/V**, and **2×2 Grid** (up to 4 visible lanes) with **Alt+Shift+S**, jump directly to lanes 1–6 with **Alt+1..6**, temporarily maximize the focused lane with **Ctrl+K M**, drag lane dividers to resize, and copy independently per lane in Content Copy Mode (`Alt+M`).
  - Incoming `session/request_permission` requests from any background lane converge into the unified FIFO overlay (**Ctrl+K P**) tagged with the originating lane and worktree.
- **Shared Guardrails, Git Worktree Isolation & Broadcast**:
  - **Shared Lanes** (`+ New` / `ADE: New Agent Lane`) share the workspace root with cross-lane write-conflict protection so concurrent lanes never silently overwrite each other's unaccepted edits.
  - **Git Worktree Lanes** (`+Wt` / `ADE: New Worktree Agent Lane…`) create isolated `.worktrees/ade-<slug>` worktrees and `ade/<slug>` branches with dedicated review baselines and worktree-bound terminals. Use **ADE: Manage Worktree Lanes…** to inspect ahead/behind/conflict status, merge or squash-merge back into the main repo, open in IDE, or remove with fail-closed dirty checks.
  - **Multi-Lane Broadcast** (`Cast` / `ADE: Broadcast Prompt to Multiple Lanes…`) sends one prompt concurrently to selected lanes and automatically opens Split/Grid layout to compare results side by side.
- **`Sessions & Lanes` Sidebar & Right Context Stage**:
  - In ADE mode, the Activity Bar puts **Sessions** at the top, showing **ACTIVE LANES** (switch, `s` to toggle Split/Grid, `x` to close) and **SAVED HISTORY** (filter with `/`, resume in current lane or `o` in a new lane, `f` fork, `F2`/`r` rename, `d` delete).
  - The right **Context Stage** (`Ctrl+K 1..4`) directly reuses **Review** (with `Current Lane` / `All Lanes` filter), **Code** (full multi-pane editor/LSP), **Terminal** (PTY), and **Overview** (mission control), with Follow vs **Pin** locking. Configure defaults under `"ade"` in `config.json` (`defaultStage`, `autoSwitchReview`, `agentRatio`, `defaultMuxLayout`, `maxActiveLanes`, `worktreeBaseDir`, `showSessionsSidebar`).

### Native ACP Client

- Press **Ctrl+Shift+A** (or click the **Agent** icon on the Activity Bar, or run **ACP: Toggle Agent Panel** from F1) to open the right-docked ACP Agent panel.
- Configure custom or built-in ACP presets (`claude`, `gemini`, `codex`, `opencode`, `goose`) under `"agents"` in `config.json`. Run `sunbook --doctor` (or **Help: Dependency Check**) to probe available agent binaries locally or on a connected Remote-SSH host.
- **Workspace Trust & Path Jail**: ACP agents only run in trusted workspaces (never in Read-Only mode). Revoking trust or switching workspaces immediately terminates active agent process groups and clears queued permission requests. Client-hosted `fs/read_text_file` and `fs/write_text_file` requests are confined strictly inside the canonical workspace root (blocking `../` traversal, symlink escapes, and writes to `.git/` internal metadata), while sensitive files (`.env*`, `*.pem`, `*.key`, `id_rsa*`) obey `sensitiveFilePolicy` (`"confirm"` by default, or `"block"` / `"allow"`).
- **Editor Context Injection**: The composer transparently displays clickable Context Chips (`file`, `selection`, `diagnostics`). Type `@` in the prompt box to attach additional workspace files, `@selection`, or `@diagnostics`, or type `/` at the start of a prompt to invoke agent-advertised slash commands.
- **Permission Approvals**: Incoming `session/request_permission` requests appear in an independent FIFO overlay that preserves any open editor modal. Use `y` (Allow once), `a` (Allow always for this session/workspace), `n` (Reject), `1`–`9`, or `Esc` to minimize to the status bar (`Ctrl+K P` reopens; configurable timeout via `permissionTimeoutSec`, default `600`).
- **Remote-SSH & Daemon Support**: Over Remote-SSH, ACP agent processes run on the remote host over a multiplexed `acp.open` / `acp.stderr` stream while UI rendering, permission prompts, and editor buffer reads stay local (use **ACP: Restart / Reconnect Agent** or `r` in the Agent transcript to resume via `session/load` after a network drop). In background daemon mode, active ACP turns keep running when detached and prevent idle-only shutdown until finished.

### Multi-File Agent Diff Review

- Edits produced via ACP (`fs/write_text_file` and `tool_call` diffs), external terminal agents detected via `fsnotify` + process inspection, or workspace Git changes are aggregated in one continuous multi-file review surface.
- Click the status bar **Review** pill or press **Ctrl+K R** (**Agent Review: Open Multi-File Diff Review**) to open the review view.
- Navigation & hunk controls: `n` / `p` (`Alt+Down` / `Alt+Up`) jump across hunks across files, `]` / `[` jump across files, `y` / `Enter` accepts the focused hunk (`u` undoes an accept, even after accepting a file's last hunk), `r` rejects the focused hunk onto the real backing editor buffer (preserving `Ctrl+Z` undo and optionally auto-saving clean files), `a` / `x` accept or reject the current file, `A` / `X` accept or reject all files, `b` switches diff baseline (**Agent Turn** ↔ **Git HEAD** ↔ **Git INDEX**), `v` toggles **Unified Inline** vs **Side-by-Side** view, `e` (or clicking a hidden-lines gap) expands unchanged context, and `o` opens the full file in an editor tab preserving any in-place edits and Undo history.
- **In-Place Editing**: Press `i` (or click an added/context code line) to edit the live document buffer directly inside the review view with debounced hunk recomputation, auto-pairs, `Ctrl+Z` / `Ctrl+Y` undo/redo, `Ctrl+C` / `Ctrl+X` / `Ctrl+V` clipboard support, and `Ctrl+S` save (`Esc` returns to hunk navigation). Unsaved editor buffers modified externally on disk are never silently overwritten; a conflict banner lets you explicitly choose `[l]` Load Disk, `[m]` Keep Mine, or `[c]` Compare side-by-side.
