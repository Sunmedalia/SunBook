#!/usr/bin/env python3
"""Exercise system-monitor plugin installation, persistent status bar widget, and dashboard split in a disposable PTY."""
import errno
import fcntl
import os
from pathlib import Path
import pty
import re
import select
import struct
import subprocess
import sys
import tempfile
import termios
import time

from ansi_screen import Screen


def main():
    binary = str(Path(sys.argv[1] if len(sys.argv) > 1 else "./sunbook").resolve())
    source = Path(__file__).resolve().parents[1] / "examples/system-monitor"
    with tempfile.TemporaryDirectory(prefix="sunbook-sysmon-") as workspace:
        ws = Path(workspace)
        config = ws / "config.json"
        code_file = ws / "notes.txt"
        code_file.write_text("hello sunbook\n")

        rows, cols = 34, 128
        master, slave = pty.openpty()
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))
        env = dict(os.environ, SHELL="/bin/sh", TERM="xterm-256color", COLORTERM="truecolor", NO_COLOR="",
                   TCELL_TRUECOLOR="enable", TCELL_KEYBOARD_PROTOCOL="legacy", TCELL_NEGOTIATE="disable")
        proc = subprocess.Popen([binary, "--no-daemon", "--config", str(config), str(code_file)], stdin=slave,
                                stdout=slave, stderr=slave, cwd=workspace, env=env,
                                start_new_session=True,
                                preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0))
        os.close(slave)
        screen, tail = Screen(), b""

        def wait(predicate, description, timeout=12):
            nonlocal tail
            deadline = time.monotonic() + timeout
            while time.monotonic() < deadline:
                if predicate():
                    return
                ready, _, _ = select.select([master], [], [], 0.05)
                if ready:
                    try:
                        chunk = os.read(master, 65536)
                    except OSError as exc:
                        if exc.errno == errno.EIO:
                            chunk = b""
                        else:
                            raise
                    screen.feed(chunk)
                    queries = tail + chunk
                    for code, color in ((b"10", b"rgb:2020/2020/2020"), (b"11", b"rgb:f8f8/f8f8/f8f8")):
                        for _ in range(queries.count(b"\x1b]" + code + b";?\a")):
                            os.write(master, b"\x1b]" + code + b";" + color + b"\x1b\\")
                    tail = queries[-6:]
                if proc.poll() is not None:
                    if predicate():
                        return
                    raise AssertionError("Editor exited during " + description)
            raise AssertionError("Timed out: " + description + "\n" + screen.text)

        def shown(text):
            return text in screen.text

        def status_row():
            return "".join(screen.cells.get((rows - 1, x), " ") for x in range(cols))

        def click(x, y):
            os.write(master, f"\x1b[<0;{x};{y}M\x1b[<0;{x};{y}m".encode())

        def paste(text):
            os.write(master, b"\x1b[200~" + text.encode() + b"\x1b[201~")

        def command(text):
            os.write(master, b"\x1bOP")  # F1
            wait(lambda: shown("Command Palette"), "command palette")
            paste(text)
            os.write(master, b"\r")
            wait(lambda: not shown("Command Palette"), text)

        try:
            wait(lambda: shown("SUNBOOK") and shown("notes.txt"), "startup")
            if "CPU " in status_row():
                raise AssertionError("CPU status appeared before plugin installation: " + status_row())

            # Install and enable system-monitor plugin.
            command("Plugins: Install Local Plugin")
            wait(lambda: shown("Install Plugin Folder"), "folder prompt")
            paste(str(source))
            os.write(master, b"\r")
            wait(lambda: shown("System Monitor") and shown("disabled"), "installed plugin")
            os.write(master, b"\r")
            wait(lambda: shown("Configure…") and shown("Enable plugin"), "plugin details")
            os.write(master, b"\x1b[B\r")  # Move past Configure… to Enable plugin…
            wait(lambda: shown("system.metrics"), "system.metrics permission review")
            os.write(master, b"\r")
            wait(lambda: shown("ready"), "plugin ready")

            # Live CPU/MEM/DISK status bar item must appear automatically in the bottom status row.
            pattern = re.compile(r"CPU \d+% · MEM \d+% · DISK \d+%")
            wait(lambda: bool(pattern.search(status_row())), "persistent status bar metrics")

            # Click the status bar item -> opens read-only System Monitor Markdown dashboard.
            match = pattern.search(status_row())
            click(match.start() + 2, rows)
            wait(lambda: shown("System Monitor") and shown("Overview") and shown("Memory") and shown("Disk") and shown("READY"),
                 "clicking status bar opened System Monitor dashboard")

            # Editing on the left must NOT mark this document-independent dashboard OUTDATED.
            os.write(master, b"!")
            time.sleep(0.2)
            if shown("OUTDATED"):
                raise AssertionError("Non-document dashboard unexpectedly marked OUTDATED:\n" + screen.text)

            # Focus the right split pane by clicking inside it and scroll to verify Disks table & footer render.
            click(cols - 10, 10)
            time.sleep(0.1)
            os.write(master, b"\x1b[F")  # End key
            wait(lambda: (shown("Mount") or shown("(free ")) and shown("Thresholds:"), "scrolled dashboard to Disks table")

            # Press 'a' to refresh dashboard, then refocus the split and press 'Esc' to close cleanly.
            os.write(master, b"a")
            wait(lambda: shown("Overview") and shown("READY"), "refreshed dashboard")
            click(cols - 10, 10)
            time.sleep(0.1)
            os.write(master, b"\x1b")
            wait(lambda: not shown("Overview") and bool(pattern.search(status_row())),
                 "closed dashboard with status bar still visible")

            # Undo the test edit and quit cleanly.
            os.write(master, b"\x1a")  # Ctrl+Z undo '!'
            time.sleep(0.1)
            os.write(master, b"\x11")  # Ctrl+Q
            wait(lambda: proc.poll() == 0, "clean exit")
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    proc.kill()
            os.close(master)
    print("system-monitor PTY smoke passed")


if __name__ == "__main__":
    main()
