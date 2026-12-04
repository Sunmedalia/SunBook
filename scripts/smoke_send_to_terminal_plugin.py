#!/usr/bin/env python3
"""Exercise send-to-terminal plugin installation, shell send, and agent input delivery in a disposable PTY."""
import errno
import fcntl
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

from ansi_screen import Screen


def main():
    binary = str(Path(sys.argv[1] if len(sys.argv) > 1 else "./sunbook").resolve())
    source = Path(__file__).resolve().parents[1] / "examples/send-to-terminal"
    with tempfile.TemporaryDirectory(prefix="sunbook-send-term-") as workspace:
        ws = Path(workspace)
        config = ws / "config.json"
        code_file = ws / "demo.py"
        code_file.write_text('print("你好 👩‍💻")\n')

        agent_path = ws / "claude"
        agent_path.write_text(
            "#!/bin/sh\n"
            "printf '\\033]0;Claude Code\\007\\033[?2004h'\n"
            "stty raw -echo\n"
            "printf 'PTY_AGENT_UP\\r\\n'\n"
            "exec python3 -u -c '\n"
            "import os, sys\n"
            "buf = bytearray()\n"
            "count = 0\n"
            "while True:\n"
            "    chunk = os.read(0, 4096)\n"
            "    if not chunk:\n"
            "        break\n"
            "    buf.extend(chunk)\n"
            "    while b\"\\x1b[200~\" in buf and b\"\\x1b[201~\" in buf:\n"
            "        s = buf.index(b\"\\x1b[200~\") + 6\n"
            "        e = buf.index(b\"\\x1b[201~\", s)\n"
            "        text = buf[s:e].decode(\"utf-8\", \"replace\")\n"
            "        del buf[:e+6]\n"
            "        count += 1\n"
            "        has_cr = b\"\\r\" in buf\n"
            "        if has_cr:\n"
            "            buf.clear()\n"
            "        sys.stdout.write(f\"GOT_INPUT_{count}:\" + text.replace(\"\\n\", \"|\") + \"\\r\\n\")\n"
            "        sys.stdout.write(f\"GOT_CR_{count}={has_cr}\\r\\n\")\n"
            "'\n"
        )
        agent_path.chmod(0o700)

        master, slave = pty.openpty()
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 34, 120, 0, 0))
        env = dict(os.environ, SHELL="/bin/sh", TERM="xterm-256color", COLORTERM="truecolor", NO_COLOR="",
                   TCELL_TRUECOLOR="enable", TCELL_KEYBOARD_PROTOCOL="legacy", TCELL_NEGOTIATE="disable")
        proc = subprocess.Popen([binary, "--no-daemon", "--config", str(config), str(code_file)], stdin=slave,
                                stdout=slave, stderr=slave, cwd=workspace, env=env,
                                start_new_session=True,
                                preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0))
        os.close(slave)
        screen, tail = Screen(), b""

        def wait(predicate, description, timeout=10):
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

        def shown_unwrapped(text):
            parts = []
            for line in screen.text.splitlines():
                if "│" in line:
                    parts.append(line.split("│", 1)[1].rstrip())
                else:
                    parts.append(line.rstrip())
            return text in "".join(parts)

        def row0():
            return "".join(screen.cells.get((0, x), " ") for x in range(120))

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
            wait(lambda: shown("SUNBOOK") and shown("demo.py"), "startup")
            if "Send" in row0():
                raise AssertionError("Send toolbar button appeared before plugin installation: " + row0())

            # Install and enable send-to-terminal plugin.
            command("Plugins: Install Local Plugin")
            wait(lambda: shown("Install Plugin Folder"), "folder prompt")
            paste(str(source))
            os.write(master, b"\r")
            wait(lambda: shown("Send to Terminal") and shown("disabled"), "installed plugin")
            os.write(master, b"\r")
            wait(lambda: shown("Configure…") and shown("Enable plugin"), "plugin details")
            os.write(master, b"\x1b[B\r")  # Move past Configure… to Enable plugin…
            wait(lambda: shown("terminal.write"), "permission review")
            os.write(master, b"\r")
            wait(lambda: shown("ready"), "plugin ready")

            # Open SunBook terminal (F4) and start the mock Claude Code agent.
            os.write(master, b"\x1bOS")  # F4
            wait(lambda: shown("Terminal"), "terminal opened")
            paste(str(agent_path) + "\n")
            wait(lambda: shown("PTY_AGENT_UP"), "mock agent ready")

            # Return focus to editor (F4): Send toolbar button must appear directly beside Find.
            def find_pos():
                line = row0()
                for token in ("Find", "⌕", "\uf002"):
                    idx = line.find(token)
                    if idx >= 0:
                        return idx
                return -1

            os.write(master, b"\x1bOS")  # F4 back to editor
            wait(lambda: "Send" in row0() and find_pos() >= 0 and row0().index("Send") < find_pos(),
                 "Send toolbar button beside Find")

            # 1. Click Send toolbar button with NO text selected -> delivers @file reference to agent.
            send_col = row0().index("Send") + 1
            click(send_col, 1)
            wait(lambda: shown_unwrapped("GOT_INPUT_1:@" + str(code_file.resolve())) and shown("GOT_CR_1=False"),
                 "clicking Send toolbar button delivered @file reference into agent input box")

            # 2. Return to editor (F4), select all (Ctrl+A), and click Send -> delivers formatted selection.
            os.write(master, b"\x1bOS")  # F4 back to editor
            wait(lambda: "Send" in row0() and find_pos() >= 0, "Send button visible again")
            os.write(master, b"\x01")  # Ctrl+A select all
            time.sleep(0.05)
            send_col = row0().index("Send") + 1
            click(send_col, 1)
            wait(lambda: shown_unwrapped("GOT_INPUT_2:") and shown_unwrapped("demo.py:L1") and shown("GOT_CR_2=False"),
                 "clicking Send with selection delivered formatted code block into agent input box")

            # Quit cleanly (F4 back to editor, Ctrl+Q).
            os.write(master, b"\x1bOS")
            time.sleep(0.05)
            os.write(master, b"\x11")
            wait(lambda: proc.poll() == 0, "clean exit")
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    proc.kill()
            os.close(master)
    print("send-to-terminal PTY smoke passed")


if __name__ == "__main__":
    main()
