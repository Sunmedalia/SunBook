#!/usr/bin/env python3
"""End-to-end smoke test through a real Unix PTY (no desktop or dependencies)."""
from ansi_screen import Screen

import errno
import fcntl
import json
import os
from pathlib import Path
import pty
import select
import struct
import subprocess
import sys
import tempfile
import termios
import time


def main():
    binary = str(Path(sys.argv[1] if len(sys.argv) > 1 else "./sunbook").resolve())
    with tempfile.TemporaryDirectory(prefix="sunbook-smoke-") as workspace:
        path = Path(workspace) / "notes.txt"
        path.write_text("original\n", encoding="utf-8")
        nested = Path(workspace) / "nested" / "needle.txt"
        nested.parent.mkdir()
        nested.write_text("nested sample", encoding="utf-8")
        (Path(workspace) / "language.py").write_text("pass\n", encoding="utf-8")
        (Path(workspace) / "library.rs").write_text("fn main() {}\n", encoding="utf-8")
        config = Path(workspace) / "smoke-config.json"
        config.write_text(json.dumps({"shell": "/bin/sh"}), encoding="utf-8")
        history = Path(workspace) / "history.go"
        history.write_text('package history\nvar value = "committed"\n', encoding="utf-8")
        subprocess.run(["git", "init", "-q", workspace], check=True, capture_output=True)
        for key, value in [("user.name", "SunBook Test"), ("user.email", "test@example.invalid"),
                           ("commit.gpgsign", "false"), ("core.hooksPath", "/dev/null")]:
            subprocess.run(["git", "-C", workspace, "config", key, value], check=True, capture_output=True)
        subprocess.run(["git", "-C", workspace, "add", "--", "history.go"], check=True, capture_output=True)
        subprocess.run(["git", "-C", workspace, "-c", "user.name=SunBook Test",
                        "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false",
                        "-c", "core.hooksPath=/dev/null", "commit", "--allow-empty", "-m", "SMOKE LOG"],
                       check=True, capture_output=True)
        master, slave = pty.openpty()
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 110, 0, 0))
        env = dict(os.environ, TERM="xterm-256color", TERM_PROGRAM="ghostty",
                   LANG="en_US.UTF-8", LC_ALL="en_US.UTF-8", COLORTERM="truecolor",
                   NO_COLOR="", TCELL_TRUECOLOR="enable",
                   TCELL_KEYBOARD_PROTOCOL="legacy", TCELL_NEGOTIATE="disable")
        env.pop("LC_CTYPE", None)
        env.pop("SUNBOOK_ICONS", None)
        env.pop("NERD_FONT", None)
        proc = subprocess.Popen([binary, "--config", str(config), str(path)], stdin=slave, stdout=slave,
                                stderr=slave, cwd=workspace, env=env, start_new_session=True,
                                preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0))
        os.close(slave)
        received = bytearray()
        screen = Screen()
        screen_generation_at_clear = 0
        probe_tail = b""
        host_colors = {b"10": b"rgb:2020/2020/2020", b"11": b"rgb:f8f8/f8f8/f8f8"}

        def read_output():
            nonlocal probe_tail
            chunk = os.read(master, 65536)
            received.extend(chunk)
            screen.feed(chunk)
            probes = probe_tail + chunk
            for code, color in host_colors.items():
                query = b"\x1b]" + code + b";?\a"
                for _ in range(probes.count(query)):
                    os.write(master, b"\x1b]" + code + b";" + color + b"\x1b\\")
            probe_tail = probes[-6:]

        def clear_output():
            nonlocal screen_generation_at_clear
            received.clear()
            screen_generation_at_clear = screen.generation

        def has_text(token):
            return token in received or (screen.generation > screen_generation_at_clear
                                         and token.decode("utf-8") in screen.text)

        def wait_for(predicate, description, timeout=8):
            deadline = time.monotonic() + timeout
            while time.monotonic() < deadline:
                if predicate():
                    return
                readable, _, _ = select.select([master], [], [], .05)
                if readable:
                    try:
                        read_output()
                    except OSError as exc:
                        if exc.errno != errno.EIO:
                            raise
                if proc.poll() is not None:
                    raise AssertionError(f"editor exited {proc.returncode} while waiting for {description}: {received[-3000:]!r}")
            status = subprocess.run(["git", "-C", workspace, "status", "--porcelain=v1"],
                                    capture_output=True, text=True)
            raise AssertionError(f"timed out: {description}\ngit status: {status.stdout!r}\n"
                                 f"screen: {screen.text!r}\nlast output: {received[-2000:]!r}")

        def paste(text):
            os.write(master, b"\x1b[200~" + text.encode() + b"\x1b[201~")

        def click(x, y):
            os.write(master, f"\x1b[<0;{x};{y}M\x1b[<0;{x};{y}m".encode())

        def find_cell(glyph, row=None, min_x=0):
            matches = [
                (x, y)
                for (y, x), value in screen.cells.items()
                if value == glyph and (row is None or y == row) and x >= min_x
            ]
            if not matches:
                return None
            x, y = min(matches, key=lambda pos: (pos[1], pos[0]))
            return x + 1, y + 1  # 1-based SGR mouse coordinates

        def click_cell(glyph, description, row=None, min_x=0):
            wait_for(lambda: find_cell(glyph, row=row, min_x=min_x) is not None, description)
            x, y = find_cell(glyph, row=row, min_x=min_x)
            click(x, y)
            return x, y

        try:
            wait_for(lambda: has_text(b"SUNBOOK"), "first screen")
            wait_for(lambda: has_text("\ue73c".encode()) and has_text("\ue7a8".encode()),
                     "Python and Rust use Nerd Font auto icons in Explorer")
            # Bracketed paste is one edit and must preserve all UTF-8 graphemes.
            prefix = "你好 👩‍💻\n"
            os.write(master, b"\x1b[200~" + prefix.encode() + b"\x1b[201~\x13")
            expected = prefix + "original\n"
            wait_for(lambda: path.read_text(encoding="utf-8") == expected, "saved Unicode paste")

            # Find is live, stays open for next/previous, and searches the buffer.
            clear_output()
            os.write(master, b"\x06\x15")  # Ctrl+F, Ctrl+U
            paste("original")
            wait_for(lambda: "Find · 1/1" in screen.text and "Ctrl+H replace" in screen.text, "live file find")
            os.write(master, b"\r")
            wait_for(lambda: "Find · 1/1" in screen.text and "Ctrl+H replace" in screen.text, "find wraps without closing")
            os.write(master, b"\x1b")
            wait_for(lambda: "Find · 1/1" not in screen.text and "Ctrl+H replace" not in screen.text, "close find")

            # F4 focuses the shell. Ctrl+J and Hide must preserve its session.
            clear_output()
            os.write(master, b"\x1bOS")
            wait_for(lambda: find_cell("\uf1f8", min_x=32) is not None, "terminal controls")
            panel_row = find_cell("\uf1f8", min_x=32)[1] - 1
            paste("SUNBOOK_KEEP=retained; printf 'SHELL_%s\\n' READY\n")
            wait_for(lambda: has_text(b"SHELL_READY"), "shell command")
            clear_output()
            click_cell("\uf067", "terminal + button", row=panel_row, min_x=32)  # Terminal + creates a separate shell.
            wait_for(lambda: has_text("2 ·".encode()), "second terminal session active")
            paste("SUNBOOK_SECOND=second; printf 'SECOND_%s\\n' \"${SUNBOOK_KEEP-unset}\"\n")
            wait_for(lambda: has_text(b"SECOND_unset"), "new terminal has independent environment")
            clear_output()
            sel_x, sel_y = click_cell("▾", "terminal session selector", row=panel_row, min_x=32)
            wait_for(lambda: has_text("✓".encode()), "terminal dropdown beneath its button")
            click(sel_x, sel_y + 2)  # First session, directly below the selector.
            paste("printf 'FIRST_%s\\n' \"$SUNBOOK_KEEP\"\n")
            wait_for(lambda: has_text(b"FIRST_retained"), "switching restores original shell")
            clear_output()
            sel_x, sel_y = click_cell("▾", "terminal session selector", row=panel_row, min_x=32)
            wait_for(lambda: has_text("✓".encode()), "terminal dropdown reopens")
            click(sel_x, sel_y + 3)  # Second session.
            click_cell("\uf1f8", "terminal kill button", row=panel_row, min_x=32)  # Kill only the second shell, automatically restoring the first.
            paste("printf 'SURVIVING_%s\\n' \"$SUNBOOK_KEEP\"\n")
            wait_for(lambda: has_text(b"SURVIVING_retained"), "Kill preserves other terminal sessions")
            clear_output()
            click_cell("\uf061", "right dock button", row=panel_row, min_x=32)  # Right docking control in the bottom panel header
            wait_for(lambda: find_cell("\uf063", row=1, min_x=32) is not None, "right dock control")
            paste('printf \'DOCK_%s\\n\' "$SUNBOOK_KEEP"\n')
            wait_for(lambda: has_text(b"DOCK_retained"), "right dock preserves shell session")
            clear_output()
            click_cell("\uf063", "bottom dock button", row=1, min_x=32)  # Bottom docking control in the right panel header
            wait_for(lambda: find_cell("\uf061", row=panel_row, min_x=32) is not None, "bottom dock restored")
            paste('printf \'BOTTOM_%s\\n\' "$SUNBOOK_KEEP"\n')
            wait_for(lambda: has_text(b"BOTTOM_retained"), "bottom dock preserves shell session")
            clear_output()
            os.write(master, b"\x0a\x1bOS")  # Ctrl+J hides, F4 opens same session
            paste('printf \'SESSION_%s\\n\' "$SUNBOOK_KEEP"\n')
            wait_for(lambda: has_text(b"SESSION_retained"), "Ctrl+J preserves shell")
            clear_output()
            click_cell("\uf00d", "hide panel button", row=panel_row, min_x=32)  # Hide in a 110x32 terminal, default 12-row panel
            os.write(master, b"\x1bOS")
            paste('printf \'HIDDEN_%s\\n\' "$SUNBOOK_KEEP"\n')
            wait_for(lambda: has_text(b"HIDDEN_retained"), "Hide button preserves shell")
            clear_output()
            click_cell("\uf1f8", "terminal kill button", row=panel_row, min_x=32)  # Kill, then F4 must create a new session
            os.write(master, b"\x1bOS")
            paste('printf \'KILL_%s\\n\' "${SUNBOOK_KEEP-unset}"\n')
            wait_for(lambda: has_text(b"KILL_unset"), "Kill ends shell session")
            os.write(master, b"\x0a")  # hide panel from shell focus

            # Filter files in an unopened directory, preview read-only, then re-click to edit.
            clear_output()
            click(8, 4)
            paste("needle")
            wait_for(lambda: has_text(b"nested/needle.txt"), "Explorer filter")
            clear_output()
            click(12, 5)
            wait_for(lambda: has_text(b"nested sample") and has_text(b"PREVIEW") and has_text(b"READ-ONLY"),
                     "single click opens the filtered file as a read-only preview")
            clear_output()
            os.write(master, b"Z")
            wait_for(lambda: has_text(b"click the file or tab again to edit"),
                     "typing in read-only preview is blocked")
            if nested.read_text(encoding="utf-8") != "nested sample":
                raise AssertionError("read-only preview modified file on disk")
            clear_output()
            click(12, 5)
            wait_for(lambda: has_text(b"EDITOR"), "clicking the preview file again unlocks editing")

            # Workspace Search and Git now live in persistent left sidebars.
            clear_output()
            click(3, 6)  # activity S
            paste("nested sample")
            wait_for(lambda: has_text(b"1 results"), "Search sidebar results")
            clear_output()
            click(3, 9)  # activity G
            wait_for(lambda: has_text(b"CONTROL") and (has_text(b"CHANGES") or has_text(b"UNTRACKED")), "Git sidebar")
            # Terminal diff rendering may skip unchanged spaces between words.
            wait_for(lambda: has_text(b"GIT LOG") and has_text(b"SMOKE"), "inline Git log")
            # Group headings fold with the mouse and expand with the keyboard.
            def sidebar_has(text):
                return any(text in line[5:31] for line in screen.text.splitlines()[2:30])

            wait_for(lambda: sidebar_has("UNTRACKED") and sidebar_has("library.rs"),
                     "untracked group and file rows")
            untracked_row = next(i for i, line in enumerate(screen.text.splitlines()) if "UNTRACKED" in line[5:31])
            click(12, untracked_row + 1)
            wait_for(lambda: sidebar_has("UNTRACKED") and not sidebar_has("library.rs"),
                     "mouse collapses untracked files but keeps the heading")
            os.write(master, b"\x1b[C")
            wait_for(lambda: sidebar_has("library.rs"), "Right expands the selected group")
            os.write(master, b"c")
            paste("draft subject")
            os.write(master, b"\x0a")  # Ctrl+J is scoped to message newlines.
            paste("body line")
            wait_for(lambda: sidebar_has("draft subject") and sidebar_has("body line"),
                     "multiline commit composer in the real terminal")
            os.write(master, b"\x15\x1b")  # Clear test draft and return to file list.
            wait_for(lambda: " GIT " in screen.text.splitlines()[-1], "leave commit composer")
            # Select by path instead of relying on row order or a selection
            # preserved by an asynchronous Git refresh.
            clear_output()
            os.write(master, b"\x06")  # Ctrl+F: Git path filter
            paste("nested/needle.txt")
            wait_for(lambda: has_text(b"nested/needle.txt"), "Git filter selects one fixture")
            os.write(master, b"\rs")  # focus the filtered list and stage its only file
            wait_for(lambda: subprocess.run(["git", "-C", workspace, "ls-files", "--error-unmatch", "--", "nested/needle.txt"],
                                            capture_output=True).returncode == 0, "Git sidebar stages file")
            staged = subprocess.check_output(["git", "-C", workspace, "show", ":nested/needle.txt"])
            if staged != b"nested sample":
                raise AssertionError("Git sidebar staged an unexpected file")
            clear_output()
            os.write(master, b"d")
            wait_for(lambda: has_text(b"Read-only") and has_text(b"INDEX"),
                     "split comparison in editor")
            click(90, 4)  # right comparison pane
            os.write(master, b"x\x13\x17")  # read-only typing/save, then Ctrl+W closes diff
            if nested.read_text() != "nested sample":
                raise AssertionError("comparison changed the working file")
            # The expanded commit lists its files directly below its metadata.
            clear_output()
            wait_for(lambda: any("history.go" in line[:31] for line in screen.text.splitlines()),
                     "expanded commit file row")
            history_row = next(i for i, line in enumerate(screen.text.splitlines()) if "history.go" in line[:31])
            click(15, history_row + 1)
            wait_for(lambda: has_text(b"EMPTY") and has_text(b"committed"),
                     "Git log file opens committed snapshots")
            os.write(master, b"\x17")  # Ctrl+W closes the historic comparison
            # Commit through the real composer. Its new hash must be the first
            # visible log row, even though an older commit/file was selected.
            click(12, 4)
            paste("SMOKE NEW HEAD")
            os.write(master, b"\r")
            wait_for(lambda: subprocess.run(["git", "-C", workspace, "log", "-1", "--format=%s"],
                                            capture_output=True, text=True).stdout.strip() == "SMOKE NEW HEAD",
                     "commit from the message composer")
            new_head = subprocess.check_output(["git", "-C", workspace, "rev-parse", "--short=7", "HEAD"], text=True).strip()

            def newest_commit_visible():
                lines = screen.text.splitlines()
                for i, line in enumerate(lines[:-1]):
                    if "GIT LOG" in line[5:31]:
                        return new_head in lines[i + 1][5:31]
                return False

            wait_for(newest_commit_visible, "successful commit appears at the top of the log")
            click(3, 3)  # activity E restores Explorer
            clear_output()
            click(3, 6)  # activity S restores query and results
            wait_for(lambda: has_text(b"1 results"), "Search state survives activity switches")

            # Open browses folders; Quick Open reuses the workspace index and jumps.
            clear_output()
            click_cell("\uf07c", "top Open button", row=0)  # top Open works regardless of sidebar focus
            wait_for(lambda: has_text(b"Open File"), "Open browser")
            os.write(master, b"\x0c")  # Ctrl+L: edit the directory path
            paste(str(nested.parent))
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"needle.txt"), "editable Open directory path")
            clear_output()
            click(12, 6)  # ↑ Up in the Open dialog header (110x32)
            wait_for(lambda: has_text(b"notes.txt") and has_text(b"nested"),
                     "Open parent button")
            os.write(master, b"\x0c")
            paste(str(nested.parent))
            os.write(master, b"\r")
            clear_output()
            wait_for(lambda: has_text(b"needle.txt"), "return to nested directory")
            clear_output()
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"nested sample"), "Open browser opens selected file")
            clear_output()
            os.write(master, b"\x10")  # Ctrl+P
            wait_for(lambda: has_text(b"Quick Open"), "Quick Open picker")
            paste("notes.txt:3:1")
            clear_output()
            os.write(master, b"\r")
            wait_for(lambda: has_text("你好".encode()) or has_text(b"original"),
                     "Quick Open line jump")

            # Help stays at the top right and closes without editing the file.
            clear_output()
            click_cell("\uf059", "top Help button", row=0)
            wait_for(lambda: has_text(b"Keyboard Shortcuts") and has_text(b"ctrl+s"),
                     "Help button shows shortcuts")
            clear_output()
            os.write(master, b"\x1b[6~\x1b")  # PageDown, then Escape
            # Let the legacy terminal parser finish Escape before sending a mouse sequence.
            wait_for(lambda: has_text(b"\x1b[?25h"), "Help closes and restores editor cursor")

            # Theme selection applies live and preserves the active config.
            for theme, label in [("catppuccin-mocha", "Catppuccin Mocha"),
                                 ("gruvbox-light", "Gruvbox Light"),
                                 ("github-light", "GitHub Light"), ("auto", "Auto"),
                                 ("terminal-default", "Terminal Default"), ("sunbook", "SunBook")]:
                clear_output()
                click(3, 29)  # Settings gear: opens/focuses Settings tab with Theme as the first entry.
                wait_for(lambda: "Settings" in screen.text and "Theme…" in screen.text, "theme Settings entry")
                clear_output()
                os.write(master, b"\r")
                wait_for(lambda: has_text(b"Gruvbox"), "theme picker lists presets")
                paste(label)
                os.write(master, b"\r")
                wait_for(lambda: json.loads(config.read_text()).get("theme", {}).get("name") == theme,
                         f"persist {theme} theme")
                if theme == "auto":
                    wait_for(lambda: has_text(b"48;2;248;248;248"), "Auto uses queried light terminal background")
                    host_colors[b"10"], host_colors[b"11"] = b"rgb:eeee/eeee/eeee", b"rgb:1212/1212/1212"
                    clear_output()
                    os.write(master, b"\x1b[I")  # Host focus requests an updated palette.
                    wait_for(lambda: has_text(b"48;2;18;18;18"), "Auto follows terminal palette changes")
            if json.loads(config.read_text())["shell"] != "/bin/sh":
                raise AssertionError("theme selection overwrote shell configuration")

            # Live preview from fixed SunBook theme: Terminal Default must use host
            # terminal background for whitespace & plain text, and Auto must track host
            # color changes without mutating active SunBook theme or config on Esc.
            def find_row(needle):
                for y, line in enumerate(screen.text.splitlines()):
                    x = line.find(needle)
                    if x >= 0:
                        return y, x, line
                return None

            clear_output()
            click(3, 29)  # Settings gear -> Theme…
            wait_for(lambda: "Settings" in screen.text and "Theme…" in screen.text, "theme preview Settings entry")
            clear_output()
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"Gruvbox"), "theme preview picker opens")
            paste("Terminal Default")
            wait_for(lambda: find_row("ANSI terminal palette") is not None
                     and find_row("DIFF & STATUS") is not None
                     and find_row("theme := Apply") is not None,
                     "Terminal Default live preview renders")
            y_pal, x_pal, line_pal = find_row("ANSI terminal palette")
            right_border = line_pal.rfind("│")
            if right_border <= x_pal:
                raise AssertionError(f"could not locate preview right border in {line_pal!r}")
            for x in range(x_pal + len("ANSI terminal palette"), right_border):
                if screen.bgs.get((y_pal, x)) is not None:
                    raise AssertionError(
                        f"Terminal Default preview whitespace at ({y_pal},{x}) inherited bg {screen.bgs.get((y_pal, x))}")
            y_diff, _, _ = find_row("DIFF & STATUS")
            y_blank = y_diff - 1
            for x in range(x_pal, right_border):
                if screen.bgs.get((y_blank, x)) is not None:
                    raise AssertionError(
                        f"Terminal Default preview blank row at ({y_blank},{x}) inherited bg {screen.bgs.get((y_blank, x))}")
            y_code, x_code, line_code = find_row("theme := Apply")
            code_border = line_code.rfind("│")
            for x in range(x_code, code_border):
                if screen.bgs.get((y_code, x)) is not None:
                    raise AssertionError(
                        f"Terminal Default preview text/whitespace at ({y_code},{x}) inherited bg {screen.bgs.get((y_code, x))}")

            # At 100x16 height the preview renders a scrollbar; its track & thumb must
            # also use the host terminal background instead of SunBook's #161e2b.
            clear_output()
            fcntl.ioctl(master, termios.TIOCSWINSZ, struct.pack("HHHH", 16, 100, 0, 0))
            wait_for(lambda: (row := find_row("ANSI terminal palette")) is not None
                     and row[2].rfind("│") > row[1]
                     and row[2][row[2].rfind("│") - 1] in ("▐", "│"),
                     "Terminal Default preview shows scrollbar at 100x16")
            y_short_pal, x_short_pal, line_short_pal = find_row("ANSI terminal palette")
            short_border = line_short_pal.rfind("│")
            bar_x = short_border - 1
            saw_thumb = False
            saw_track = False
            for y, line in enumerate(screen.text.splitlines()):
                if y < y_short_pal - 1 or bar_x >= len(line):
                    continue
                ch = line[bar_x]
                if ch == "▐":
                    saw_thumb = True
                elif ch == "│" and short_border < len(line) and line[short_border] == "│":
                    saw_track = True
                else:
                    continue
                if screen.bgs.get((y, bar_x)) is not None:
                    raise AssertionError(
                        f"Terminal Default preview scrollbar cell ({y},{bar_x}) {ch!r} inherited bg {screen.bgs.get((y, bar_x))}")
            if not saw_thumb or not saw_track:
                raise AssertionError(f"expected scrollbar thumb ({saw_thumb}) and track ({saw_track}) at 100x16")
            clear_output()
            fcntl.ioctl(master, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 110, 0, 0))
            wait_for(lambda: find_row("DIFF & STATUS") is not None, "restore 110x32 after scrollable preview check")

            # Change host palette from dark -> light while SunBook is active, then highlight Auto.
            host_colors[b"10"], host_colors[b"11"] = b"rgb:2020/2020/2020", b"rgb:f8f8/f8f8/f8f8"
            clear_output()
            os.write(master, b"\x15")  # Ctrl+U clears filter
            paste("Auto")
            wait_for(lambda: (row := find_row("SYNTAX · GITHUB")) is not None
                     and "SYNTAX · GITHUB-DARK" not in screen.text
                     and screen.bgs.get((row[0], row[1])) == ("rgb", 248, 248, 248),
                     "Auto preview queries and syncs to updated light host palette")

            # Change host palette from light -> dark while Auto preview stays open.
            host_colors[b"10"], host_colors[b"11"] = b"rgb:eeee/eeee/eeee", b"rgb:1212/1212/1212"
            clear_output()
            os.write(master, b"\x1b[I")  # Focus triggers terminal color query/refresh.
            wait_for(lambda: (row := find_row("SYNTAX · GITHUB-DARK")) is not None
                     and screen.bgs.get((row[0], row[1])) == ("rgb", 18, 18, 18),
                     "Auto preview refreshes live when host terminal switches light to dark")

            # Esc closes preview without changing active SunBook theme or saved config,
            # returning directly to the open Settings workspace tab.
            clear_output()
            os.write(master, b"\x1b")
            wait_for(lambda: "Color Theme" not in screen.text and "Filter settings" in screen.text,
                     "Esc cancels Auto preview cleanly and returns to Settings tab")
            after_esc = json.loads(config.read_text())
            if after_esc.get("theme", {}).get("name") != "sunbook" or after_esc.get("shell") != "/bin/sh":
                raise AssertionError(f"Auto preview cancel altered saved config: {after_esc!r}")
            if ("rgb", 22, 30, 43) not in screen.bgs.values() or ("rgb", 18, 18, 18) in screen.bgs.values():
                raise AssertionError("Auto preview cancel did not keep active SunBook theme background")

            # Settings live icon preview supports Auto, Nerd Font, Expressive, and Classic and persists each selection.
            # Settings tab stays open at Theme (index 0); move down once to File Icons (index 1).
            clear_output()
            os.write(master, b"\x1b[B")
            for icon_theme, arrows in [("classic", b"\x1b[B\x1b[B\x1b[B"), ("expressive", b"\x1b[A"), ("nerd", b"\x1b[A"), ("auto", b"\x1b[A")]:
                clear_output()
                os.write(master, b"\r")
                wait_for(lambda: has_text(b"File Icon Theme") and has_text(b"FILES & SEMANTIC FOLDERS"),
                         "file icon picker opens with live split preview")
                os.write(master, arrows + b"\r")
                wait_for(lambda: json.loads(config.read_text()).get("fileIcons") == icon_theme
                         and "File Icon Theme" not in screen.text,
                         f"Settings persists {icon_theme} icons")
                if icon_theme == "expressive":
                    wait_for(lambda: has_text("📄".encode()),
                             "Expressive file icons render pure width-2 file pictograms")
            saved_icons = json.loads(config.read_text())
            if saved_icons.get("activityIcons") != "auto" or saved_icons.get("theme", {}).get("name") != "sunbook":
                raise AssertionError("file icons overwrote theme or button icons")

            # Settings workspace tab: category switching, search, in-place stepper + reset, and Esc close back to editor.
            clear_output()
            os.write(master, b"3")  # Switch to Editor category tab.
            wait_for(lambda: "Tab Size" in screen.text and "Auto-Pairs" in screen.text,
                     "Editor category tab renders core editor settings")
            os.write(master, b"/")
            paste("tabSize")
            os.write(master, b"\r\x1b[D")  # Enter list, step Tab Size down from 4 -> 3 in place.
            wait_for(lambda: json.loads(config.read_text()).get("tabSize") == 3
                     and "tabSize" in screen.text and "Filter settings" not in screen.text,
                     "Settings tab steps tabSize in-place and renders active search query")
            os.write(master, b"r")  # Reset Tab Size back to default 4.
            wait_for(lambda: json.loads(config.read_text()).get("tabSize") == 4
                     and "Modified 0" in screen.text and "Filter settings" not in screen.text,
                     "Settings tab resets tabSize back to default")
            clear_output()
            os.write(master, b"\x1b")  # First Esc clears search query while staying in Settings tab.
            wait_for(lambda: "Filter settings" in screen.text and "tabSize" not in screen.text,
                     "First Esc clears Settings search query")
            clear_output()
            os.write(master, b"\x1b")  # Second Esc closes Settings tab cleanly back to editor.
            wait_for(lambda: "Filter settings" not in screen.text and has_text(b"\x1b[?25h"),
                     "Esc closes Settings tab cleanly and restores editor cursor")

            # New lives in Explorer (and Ctrl+N globally), not duplicated on the top toolbar.
            if find_cell("\uea7f", row=0) is not None:
                raise AssertionError("duplicate New button appeared on top toolbar")
            clear_output()
            os.write(master, b"\x0e")  # Ctrl+N works even while Search is active.
            wait_for(lambda: has_text(b"New File"), "Ctrl+N opens New File modal")
            paste("created-from-new.txt")
            os.write(master, b"\r")
            named_path = nested.parent / "created-from-new.txt"
            wait_for(lambda: named_path.exists() and named_path.read_text() == "",
                     "New creates a file in the previously selected Explorer directory")
            os.write(master, b"\x1bOP")
            os.write(master, b"File: Delete Current File\r\r")
            wait_for(lambda: not named_path.exists(), "Delete confirms and removes the current file")
            if nested.read_text() != "nested sample":
                raise AssertionError("Delete affected a neighboring file")
            click(3, 3)  # Search was active; switch to Explorer.
            wait_for(lambda: find_cell("\uea7f", row=1) is not None, "Explorer New button")
            click(9, 3)  # Workspace heading resets the creation directory.
            clear_output()
            click_cell("\uea7f", "Explorer New button", row=1)
            wait_for(lambda: has_text(b"New File"), "Explorer New button opens New File modal")
            os.write(master, b"\r")  # Empty filename creates an untitled file.
            draft = "toolbar draft\n" + "".join(f"scroll {i}\n" for i in range(80))
            paste(draft)
            clear_output()
            os.write(master, b"\x13")
            wait_for(lambda: has_text(b"Save As"), "toolbar New and Save As")
            toolbar_path = Path(workspace) / "toolbar.txt"
            paste("toolbar.txt")
            os.write(master, b"\r")
            wait_for(lambda: toolbar_path.exists() and toolbar_path.read_text() == draft,
                     "toolbar-created file saves")
            clear_output()
            click(110, 4)  # one-column scrollbar: jump to the start without editing
            wait_for(lambda: has_text(b"toolbar draft"), "content scrollbar scrolls to the start")
            if toolbar_path.read_text() != draft:
                raise AssertionError("scrollbar changed saved content")
            # Reorder a tab with a real SGR mouse drag; a caret previews insertion.
            clear_output()
            os.write(master, b"\x1b[<0;36;2M\x1b[<32;107;2M")
            wait_for(lambda: has_text("┃".encode()), "tab drag insertion marker")
            os.write(master, b"\x1b[<0;107;2m")
            clear_output()
            os.write(master, b"\x1bOP")  # F1: palette
            wait_for(lambda: has_text(b"Command Palette"), "command palette")
            os.write(master, b"View: Toggle Split Editor\r")
            time.sleep(.1)
            # SGR mouse: click and drag in the first editor, exercising input parsing.
            os.write(master, b"\x1b[<0;37;4M\x1b[<32;41;4M\x1b[<0;41;4m")
            # Branch management uses the same modal/keyboard path as real users.
            def run_command(label):
                clear_output()
                os.write(master, b"\x1bOP")
                wait_for(lambda: has_text(b"Command Palette"), "command palette for " + label)
                paste(label)
                os.write(master, b"\r")

            original_branch = subprocess.run(["git", "-C", workspace, "symbolic-ref", "--short", "HEAD"],
                                             capture_output=True, text=True, check=True).stdout.strip()
            run_command("Git: Manage Branches")
            wait_for(lambda: has_text(b"Create and switch"), "branch manager")
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"New branch name"), "new branch input")
            paste("smoke/branches")
            os.write(master, b"\r")
            wait_for(lambda: subprocess.run(["git", "-C", workspace, "symbolic-ref", "--short", "HEAD"],
                                            capture_output=True, text=True).stdout.strip() == "smoke/branches"
                     and has_text(b"smoke/branches"), "create and switch branch")
            run_command("Git: Manage Branches")
            wait_for(lambda: has_text(b"Create and switch"), "reopen branch manager")
            paste(original_branch)
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"Switch to branch"), "branch actions")
            os.write(master, b"\r")
            wait_for(lambda: subprocess.run(["git", "-C", workspace, "symbolic-ref", "--short", "HEAD"],
                                            capture_output=True, text=True).stdout.strip() == original_branch,
                     "switch back to original branch")

            example = Path(__file__).resolve().parent.parent / "examples" / "text-tools"
            example_version = json.loads((example / "plugin.json").read_text())["version"]
            run_command("Plugins: Install Local Plugin")
            wait_for(lambda: has_text(b"Install Plugin Folder"), "plugin folder prompt")
            paste(str(example))
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"Text Tools") and has_text(b"disabled"), "installed plugin is disabled")
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"Enable plugin"), "plugin actions")
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"document.edit"), "plugin permission review")
            os.write(master, b"\r")
            wait_for(lambda: has_text(("ready · " + example_version).encode()), "plugin starts after review")
            run_command("Text Tools: Count Words")
            wait_for(lambda: has_text(b"Document summary") and has_text(b"Words:"), "plugin command output")
            clear_output()
            os.write(master, b"\x1b")
            wait_for(lambda: screen.generation > screen_generation_at_clear and "Document summary" not in screen.text,
                     "plugin output closes before reopening commands")
            run_command("Plugins: Manage Installed Plugins")
            wait_for(lambda: has_text(b"PLUGINS"), "plugin health sidebar")
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"Disable plugin"), "enabled plugin actions")
            os.write(master, b"\r")
            wait_for(lambda: has_text(("disabled · " + example_version).encode()), "disable plugin stops its process")

            os.write(master, b"\r")
            wait_for(lambda: has_text(b"Remove plugin"), "disabled plugin removal action")
            os.write(master, b"\x1b[B\x1b[B\r")
            wait_for(lambda: has_text(b"Remove local plugin files"), "plugin removal confirmation")
            os.write(master, b"\r")
            wait_for(lambda: not (Path(workspace) / "plugins" / "text-tools").exists(),
                     "plugin removal deletes only installed copy")

            # A consistently failing plugin is quarantined while editing remains usable.
            broken = Path(workspace) / "broken-demo"
            broken.mkdir()
            (broken / "plugin.json").write_text(json.dumps({
                "id": "broken-demo", "name": "Broken Demo", "version": "1.0.0", "apiVersion": 1,
                "command": ["python3", "-c", "raise SystemExit(7)"], "permissions": [],
                "commands": [{"id": "run", "title": "Broken Command"}]}))
            run_command("Plugins: Install Local Plugin")
            wait_for(lambda: has_text(b"Install Plugin Folder"), "broken plugin install input")
            paste(str(broken))
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"Broken Demo") and has_text(b"disabled"), "broken plugin installed safely")
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"Enable plugin"), "broken plugin actions")
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"Enable trusted local plugin"), "broken plugin permission review")
            os.write(master, b"\r")
            wait_for(lambda: has_text(b"quarantined"), "crash loop is quarantined", timeout=15)
            run_command("File: New Untitled File")
            paste("editor survives plugin failure")
            os.write(master, b"\x13")
            wait_for(lambda: has_text(b"Save As"), "saving works after plugin quarantine")
            recovery = Path(workspace) / "after-plugin-failure.txt"
            paste(str(recovery))
            os.write(master, b"\r")
            wait_for(lambda: recovery.exists() and recovery.read_text() == "editor survives plugin failure",
                     "core editing is available after plugin failure")

            # Resize the host terminal while the split editor is active.
            fcntl.ioctl(master, termios.TIOCSWINSZ, struct.pack("HHHH", 28, 100, 0, 0))
            clear_output()
            os.write(master, b"\x11")  # Ctrl+Q: opens daemon exit choice modal
            wait_for(lambda: has_text(b"Exit SunBook") and has_text(b"Keep in background") and has_text(b"Quit completely"),
                     "Ctrl+Q exit confirmation modal")
            os.write(master, b"\x1b[B\r")  # Choose Quit completely
            deadline = time.monotonic() + 5
            while proc.poll() is None and time.monotonic() < deadline:
                readable, _, _ = select.select([master], [], [], .05)
                if readable:
                    try:
                        os.read(master, 65536)
                    except OSError as exc:
                        if exc.errno != errno.EIO:
                            raise
            if proc.poll() is None:
                raise AssertionError("editor did not restore the terminal and exit")
            if proc.returncode != 0:
                raise AssertionError(f"editor exited {proc.returncode}")
            if path.read_text(encoding="utf-8") != expected:
                raise AssertionError("mouse or resize changed the document")
            print("PTY smoke passed: Unicode save, terminal +/session switching/Hide/Kill, persistent Explorer/Search/Git sidebars, single-click read-only preview, re-click to edit, collapsible Git groups, multiline commit composer, commit/log auto-reveal, staging, Git log file tree and historic comparison, Open browser, Quick Open, Help, themes/Auto color detection/terminal defaults, Settings/Classic/Expressive icon persistence, branch creation/switching, plugin install/permission review/commands/disable/remove/quarantine recovery, content scrollbar, toolbar, dock switching, tab drag, Split, mouse, resize, exit")
        finally:
            # Closing the PTY master first also releases a macOS child that is
            # exiting while its tty output is blocked after a failed assertion.
            os.close(master)
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=5)
            subprocess.run([binary, "--config", str(config), "--kill-all-daemons", "--force"],
                           capture_output=True, check=False)

        # Verify --ade startup, ADE multi-lane layout & IDE <-> ADE round-trip switching.
        ade_smoke(binary, workspace, config, path)


def ade_smoke(binary, workspace, config, path):
    master, slave = pty.openpty()
    fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 34, 130, 0, 0))
    env = dict(os.environ, TERM="xterm-256color", TERM_PROGRAM="ghostty",
               LANG="en_US.UTF-8", LC_ALL="en_US.UTF-8", COLORTERM="truecolor",
               NO_COLOR="", TCELL_TRUECOLOR="enable",
               TCELL_KEYBOARD_PROTOCOL="legacy", TCELL_NEGOTIATE="disable")
    env.pop("LC_CTYPE", None)
    env.pop("SUNBOOK_ICONS", None)
    env.pop("NERD_FONT", None)
    proc = subprocess.Popen(
        [binary, "--ade", "--no-daemon", "--no-session", "--config", str(config), str(path)],
        stdin=slave, stdout=slave, stderr=slave, cwd=workspace, env=env,
        start_new_session=True,
        preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0),
    )
    os.close(slave)
    received = bytearray()
    screen = Screen()
    screen_generation_at_clear = 0
    probe_tail = b""
    host_colors = {b"10": b"rgb:2020/2020/2020", b"11": b"rgb:f8f8/f8f8/f8f8"}

    def read_output():
        nonlocal probe_tail
        chunk = os.read(master, 65536)
        received.extend(chunk)
        screen.feed(chunk)
        probes = probe_tail + chunk
        for code, color in host_colors.items():
            query = b"\x1b]" + code + b";?\a"
            for _ in range(probes.count(query)):
                os.write(master, b"\x1b]" + code + b";" + color + b"\x1b\\")
        probe_tail = probes[-6:]

    def clear_output():
        nonlocal screen_generation_at_clear
        received.clear()
        screen_generation_at_clear = screen.generation

    def has_text(token):
        return token in received or (screen.generation > screen_generation_at_clear
                                     and token.decode("utf-8") in screen.text)

    def wait_for(predicate, description, timeout=8):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return
            readable, _, _ = select.select([master], [], [], .05)
            if readable:
                try:
                    read_output()
                except OSError as exc:
                    if exc.errno != errno.EIO:
                        raise
            if proc.poll() is not None:
                raise AssertionError(f"ADE smoke exited {proc.returncode} while waiting for {description}: {received[-2000:]!r}")
        raise AssertionError(f"ADE smoke timed out: {description}\nscreen: {screen.text!r}")

    def paste(text):
        os.write(master, b"\x1b[200~" + text.encode() + b"\x1b[201~")

    try:
        # Handle first-time folder trust dialog if shown.
        wait_for(lambda: has_text(b"Trust Workspace") or has_text(b"ADE"), "ADE initial screen")
        if "Trust Workspace" in screen.text:
            clear_output()
            os.write(master, b"\r")  # Trust & Edit
            wait_for(lambda: has_text(b"ADE") and has_text(b"Overview"), "ADE mode after trusting folder")
        else:
            wait_for(lambda: has_text(b"ADE") and (has_text(b"Overview") or has_text(b"Review")), "ADE workbench chrome")

        # Create a 2nd lane via command palette and verify multi-lane chrome.
        clear_output()
        os.write(master, b"\x1bOP")  # F1 command palette
        wait_for(lambda: has_text(b"Command Palette"), "command palette in ADE mode")
        paste("ADE: New Agent Lane")
        os.write(master, b"\r")
        wait_for(lambda: has_text(b"#2") or has_text(b"2 lanes"), "second ADE agent lane created")

        # Toggle ADE -> IDE cleanly via Ctrl+K A chord.
        clear_output()
        os.write(master, b"\x0ba")  # Ctrl+K, a
        wait_for(lambda: has_text(b"notes.txt"), "Ctrl+K A switches back to IDE mode preserving open file")

        # Exit cleanly with Ctrl+Q (no-daemon mode quits directly).
        os.write(master, b"\x11")
        deadline = time.monotonic() + 5
        while proc.poll() is None and time.monotonic() < deadline:
            readable, _, _ = select.select([master], [], [], .05)
            if readable:
                try:
                    os.read(master, 65536)
                except OSError as exc:
                    if exc.errno != errno.EIO:
                        raise
        if proc.poll() is None or proc.returncode != 0:
            raise AssertionError(f"ADE smoke did not exit cleanly: rc={proc.returncode}")
        print("ADE PTY smoke passed: --ade startup, multi-lane creation, Ctrl+K A IDE round-trip, clean exit")
    finally:
        os.close(master)
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=5)


if __name__ == "__main__":
    main()
