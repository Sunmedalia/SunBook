#!/usr/bin/env python3
"""End-to-end PTY smoke test for SunBook background daemon lifecycle."""
from ansi_screen import Screen

import errno
import fcntl
import json
import os
from pathlib import Path
import pty
import select
import shutil
import struct
import subprocess
import sys
import tempfile
import termios
import time


class PtySession:
    def __init__(self, binary, config, cwd, env, args=(), rows=30, cols=110):
        self.master, slave = pty.openpty()
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))
        self.proc = subprocess.Popen(
            [binary, "--config", str(config), *args],
            stdin=slave,
            stdout=slave,
            stderr=slave,
            cwd=str(cwd),
            env=env,
            start_new_session=True,
            preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0),
        )
        os.close(slave)
        self.received = bytearray()
        self.screen = Screen()
        self.closed = False

    def read_available(self):
        if self.closed:
            return
        while True:
            readable, _, _ = select.select([self.master], [], [], 0)
            if not readable:
                break
            try:
                chunk = os.read(self.master, 65536)
            except OSError as exc:
                if exc.errno == errno.EIO:
                    break
                raise
            if not chunk:
                break
            self.received.extend(chunk)
            self.screen.feed(chunk)

    def wait_for(self, predicate, description, timeout=8):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            self.read_available()
            if predicate():
                return
            if self.proc.poll() is not None:
                self.read_available()
                raise AssertionError(
                    f"client exited {self.proc.returncode} while waiting for {description}\n"
                    f"screen: {self.screen.text!r}\noutput: {self.received[-2000:]!r}"
                )
            readable, _, _ = select.select([self.master], [], [], 0.05)
            if readable:
                self.read_available()
        raise AssertionError(
            f"timed out waiting for {description}\n"
            f"screen: {self.screen.text!r}\noutput: {self.received[-2000:]!r}"
        )

    def wait_exit(self, timeout=6):
        deadline = time.monotonic() + timeout
        while self.proc.poll() is None and time.monotonic() < deadline:
            readable, _, _ = select.select([self.master], [], [], 0.05)
            if readable:
                self.read_available()
        self.read_available()
        if self.proc.poll() is None:
            raise AssertionError(f"client did not exit within {timeout}s")
        return self.proc.returncode

    def write(self, data: bytes):
        os.write(self.master, data)

    def paste(self, text: str):
        self.write(b"\x1b[200~" + text.encode("utf-8") + b"\x1b[201~")

    def close_master(self):
        if not self.closed:
            self.closed = True
            os.close(self.master)

    def cleanup(self):
        self.close_master()
        if self.proc.poll() is None:
            self.proc.kill()
            self.proc.wait(timeout=5)


def run_cli(binary, config, env, *args, cwd=None):
    return subprocess.run(
        [binary, "--config", str(config), *args],
        cwd=str(cwd) if cwd else None,
        env=env,
        capture_output=True,
        text=True,
        timeout=8,
    )


def main():
    binary = str(Path(sys.argv[1] if len(sys.argv) > 1 else "./sunbook").resolve())
    daemon_dir = tempfile.mkdtemp(prefix="sb-smoke-", dir="/tmp")
    workspace = tempfile.mkdtemp(prefix="sunbook-daemon-ws-")
    other_ws = tempfile.mkdtemp(prefix="sunbook-daemon-other-")
    sessions = []
    config = Path(workspace) / "daemon-config.json"
    env = dict(
        os.environ,
        SUNBOOK_DAEMON_DIR=daemon_dir,
        TERM="xterm-256color",
        COLORTERM="truecolor",
        NO_COLOR="",
        TCELL_TRUECOLOR="enable",
        TCELL_KEYBOARD_PROTOCOL="legacy",
        TCELL_NEGOTIATE="disable",
    )

    try:
        config.write_text(json.dumps({"shell": "/bin/sh"}), encoding="utf-8")
        root_file = Path(workspace) / "root.txt"
        root_file.write_text("root content\n", encoding="utf-8")
        for i in range(12):
            (Path(workspace) / f"aa-{i:02d}").mkdir()
        deep = Path(workspace) / "sub" / "deep"
        deep.mkdir(parents=True)
        (deep / "leaf.txt").write_text("deep leaf\n", encoding="utf-8")
        (Path(other_ws) / "other.txt").write_text("other project\n", encoding="utf-8")

        # 1. Launch SunBook in parent directory, make unsaved edit & start terminal shell.
        s1 = PtySession(binary, config, workspace, env, args=(str(root_file),))
        sessions.append(s1)
        s1.wait_for(lambda: "SUNBOOK" in s1.screen.text and "root content" in s1.screen.text, "initial editor")
        s1.paste("DAEMON_DRAFT_LINE\n")
        s1.wait_for(lambda: "DAEMON_DRAFT_LINE" in s1.screen.text, "unsaved edit visible")

        # Start embedded terminal (F4) and set shell state.
        s1.write(b"\x1bOS")
        s1.wait_for(lambda: "TERMINAL" in s1.screen.text and "1 · " in s1.screen.text, "terminal opened")
        s1.paste("export DAEMON_KEEP=ALIVE_42; printf 'TERM_%s\\n' \"$DAEMON_KEEP\"\n")
        s1.wait_for(lambda: "TERM_ALIVE_42" in s1.screen.text, "terminal command output")

        # Return focus to editor (F4), press Ctrl+Q, verify modal defaults to Keep in background.
        s1.write(b"\x1bOS")
        time.sleep(0.1)
        s1.write(b"\x11")
        s1.wait_for(
            lambda: "Exit SunBook" in s1.screen.text
            and "Keep in background" in s1.screen.text
            and "Quit completely" in s1.screen.text
            and "1 unsaved" in s1.screen.text,
            "Ctrl+Q keep-in-background modal",
        )
        # Default selection (index 0) is Keep in background -> press Enter.
        s1.write(b"\r")
        rc = s1.wait_exit()
        if rc != 0:
            raise AssertionError(f"expected exit code 0 on detach, got {rc}")
        if b"kept running in background" not in s1.received:
            raise AssertionError(f"expected background detach notice, got: {s1.received[-500:]!r}")
        s1.close_master()

        listed = run_cli(binary, config, env, "--list-daemons")
        if listed.returncode != 0 or "background" not in listed.stdout or "1 unsaved" not in listed.stdout:
            raise AssertionError(f"expected background daemon in --list-daemons, got rc={listed.returncode} out={listed.stdout!r} err={listed.stderr!r}")

        # 1b. P1 regression: --kill-daemon and --kill-all-daemons refuse when unsaved drafts exist (no SIGTERM kill).
        refused_one = run_cli(binary, config, env, "--kill-daemon", workspace)
        if refused_one.returncode == 0 or "unsaved" not in (refused_one.stderr + refused_one.stdout).lower():
            raise AssertionError(f"expected --kill-daemon to refuse unsaved draft, got rc={refused_one.returncode} out={refused_one.stdout!r} err={refused_one.stderr!r}")
        refused_all = run_cli(binary, config, env, "--kill-all-daemons")
        if refused_all.returncode == 0 or "unsaved" not in (refused_all.stderr + refused_all.stdout).lower():
            raise AssertionError(f"expected --kill-all-daemons to refuse unsaved draft, got rc={refused_all.returncode} out={refused_all.stdout!r} err={refused_all.stderr!r}")
        listed_after_refusal = run_cli(binary, config, env, "--list-daemons")
        if "background" not in listed_after_refusal.stdout or "1 unsaved" not in listed_after_refusal.stdout:
            raise AssertionError(f"daemon with unsaved draft should survive refused kill, got: {listed_after_refusal.stdout!r}")

        # 1c. P2 regression: --no-session must NOT reuse/take over an existing daemon or show its drafts.
        s_nosess = PtySession(binary, config, workspace, env, args=("--no-session", str(root_file)))
        sessions.append(s_nosess)
        s_nosess.wait_for(lambda: "SUNBOOK" in s_nosess.screen.text and "root content" in s_nosess.screen.text, "--no-session standalone launch")
        if "DAEMON_DRAFT_LINE" in s_nosess.screen.text:
            raise AssertionError("--no-session reused background daemon draft instead of starting isolated session")
        s_nosess.write(b"\x11")  # Standalone Ctrl+Q exits directly without daemon prompt
        if s_nosess.wait_exit() != 0:
            raise AssertionError("--no-session standalone exit failed")
        s_nosess.close_master()
        listed_after_nosess = run_cli(binary, config, env, "--list-daemons")
        if "background" not in listed_after_nosess.stdout or "1 unsaved" not in listed_after_nosess.stdout:
            raise AssertionError(f"--no-session disturbed existing background daemon: {listed_after_nosess.stdout!r}")

        # 2. Launch from a subdirectory without args -> attaches to parent daemon & reveals subdir in Explorer.
        s2 = PtySession(binary, config, deep, env)
        sessions.append(s2)
        s2.wait_for(
            lambda: "DAEMON_DRAFT_LINE" in s2.screen.text
            and "deep" in s2.screen.text
            and "leaf.txt" in s2.screen.text,
            "subdirectory attach restores draft and expands/shows subdir in Explorer",
        )
        # Focus embedded terminal (F4) and verify shell state survived background detach!
        s2.write(b"\x1bOS")
        s2.paste("printf 'REATTACH_%s\\n' \"$DAEMON_KEEP\"\n")
        s2.wait_for(lambda: "REATTACH_ALIVE_42" in s2.screen.text, "terminal state survived detach and subdir attach")

        # 3. Concurrent attach from another terminal takes over cleanly (tmux attach -d style).
        s3 = PtySession(binary, config, workspace, env)
        sessions.append(s3)
        s3.wait_for(lambda: "DAEMON_DRAFT_LINE" in s3.screen.text, "second client takeover renders live session")
        rc2 = s2.wait_exit()
        if rc2 != 0:
            raise AssertionError(f"expected takeover-detached client exit 0, got {rc2}")
        if b"another terminal" not in s2.received:
            raise AssertionError(f"expected takeover message on previous client, got: {s2.received[-500:]!r}")
        s2.close_master()

        # 4. Unexpected disconnect (close PTY master) keeps daemon alive in background.
        s3.close_master()
        deadline = time.monotonic() + 5
        while s3.proc.poll() is None and time.monotonic() < deadline:
            time.sleep(0.05)
        if s3.proc.poll() is None:
            raise AssertionError("client did not exit after PTY master closed")

        # Wait briefly for daemon to observe EOF and mark state background.
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            listed = run_cli(binary, config, env, "--list-daemons")
            if "background" in listed.stdout:
                break
            time.sleep(0.05)
        if "background" not in listed.stdout:
            raise AssertionError(f"daemon did not stay alive in background after disconnect: {listed.stdout!r}")

        # 5. Re-attach and choose Quit completely -> chains dirty-file confirmation -> Discard -> stops daemon.
        s4 = PtySession(binary, config, workspace, env)
        sessions.append(s4)
        s4.wait_for(lambda: "DAEMON_DRAFT_LINE" in s4.screen.text, "reattach after unexpected disconnect")
        # Focus back to editor if terminal was focused.
        s4.write(b"\x1bOS")
        time.sleep(0.1)
        s4.write(b"\x11")
        s4.wait_for(lambda: "Exit SunBook" in s4.screen.text and "Quit completely" in s4.screen.text, "exit modal")
        s4.write(b"\x1b[B\r")  # Select Quit completely
        s4.wait_for(lambda: "Save changes" in s4.screen.text and "Discard" in s4.screen.text, "unsaved confirmation")
        s4.write(b"\x1b[B\r")  # Select Discard
        rc4 = s4.wait_exit()
        if rc4 != 0:
            raise AssertionError(f"expected clean quit exit 0, got {rc4}")
        s4.close_master()

        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            listed = run_cli(binary, config, env, "--list-daemons")
            if "No background SunBook daemons running" in listed.stdout:
                break
            time.sleep(0.05)
        if "No background SunBook daemons running" not in listed.stdout:
            raise AssertionError(f"expected no daemons after Quit completely, got: {listed.stdout!r}")

        # 6. Separate project directories run independent daemons; test --kill-daemon & --kill-all-daemons.
        p1 = PtySession(binary, config, workspace, env)
        sessions.append(p1)
        p1.wait_for(lambda: "SUNBOOK" in p1.screen.text, "proj1 start")
        p1.write(b"\x11")
        p1.wait_for(lambda: "Exit SunBook" in p1.screen.text, "proj1 exit modal")
        p1.write(b"\r")
        if p1.wait_exit() != 0:
            raise AssertionError("proj1 detach failed")
        p1.close_master()

        p2 = PtySession(binary, config, other_ws, env)
        sessions.append(p2)
        p2.wait_for(lambda: "SUNBOOK" in p2.screen.text, "proj2 start")
        p2.paste("UNSAVED_IN_PROJ2")
        p2.wait_for(lambda: "UNSAVED_IN_PROJ2" in p2.screen.text, "proj2 dirty buffer")
        p2.write(b"\x11")
        p2.wait_for(lambda: "Exit SunBook" in p2.screen.text, "proj2 exit modal")
        p2.write(b"\r")
        if p2.wait_exit() != 0:
            raise AssertionError("proj2 detach failed")
        p2.close_master()

        listed = run_cli(binary, config, env, "--list-daemons")
        if Path(workspace).name not in listed.stdout or Path(other_ws).name not in listed.stdout:
            raise AssertionError(f"expected both independent project daemons, got:\n{listed.stdout}")

        # Kill clean proj1 using its subdirectory path to verify parent matching on --kill-daemon.
        killed = run_cli(binary, config, env, "--kill-daemon", str(deep))
        if killed.returncode != 0 or "Stopped SunBook daemon" not in killed.stdout:
            raise AssertionError(f"--kill-daemon failed: rc={killed.returncode} out={killed.stdout!r} err={killed.stderr!r}")

        listed = run_cli(binary, config, env, "--list-daemons")
        if Path(workspace).name in listed.stdout or Path(other_ws).name not in listed.stdout:
            raise AssertionError(f"expected only other_ws remaining after --kill-daemon, got:\n{listed.stdout}")

        # Non-force --kill-all-daemons refuses dirty proj2, then --force stops it.
        refused_p2 = run_cli(binary, config, env, "--kill-all-daemons")
        if refused_p2.returncode == 0:
            raise AssertionError(f"expected --kill-all-daemons without --force to refuse dirty proj2: {refused_p2.stdout!r}")
        killed_all = run_cli(binary, config, env, "--kill-all-daemons", "--force")
        if killed_all.returncode != 0 or "Stopped SunBook daemon" not in killed_all.stdout:
            raise AssertionError(f"--kill-all-daemons --force failed: rc={killed_all.returncode} out={killed_all.stdout!r} err={killed_all.stderr!r}")

        listed = run_cli(binary, config, env, "--list-daemons")
        if "No background SunBook daemons running" not in listed.stdout:
            raise AssertionError(f"expected zero daemons after --kill-all-daemons --force, got:\n{listed.stdout}")

        # 7. P2 regression: trailing-space filenames must not collapse onto sibling without trailing space.
        plain_file = Path(other_ws) / "trailing.txt"
        spaced_file = Path(other_ws) / "trailing.txt "
        plain_file.write_text("PLAIN_TARGET\n", encoding="utf-8")
        spaced_file.write_text("SPACED_TARGET\n", encoding="utf-8")
        s_space = PtySession(binary, config, other_ws, env, args=("trailing.txt ",))
        sessions.append(s_space)
        s_space.wait_for(lambda: "SPACED_TARGET" in s_space.screen.text, "trailing-space file opened in daemon mode")
        if "PLAIN_TARGET" in s_space.screen.text:
            raise AssertionError("opened trailing.txt instead of 'trailing.txt '")
        s_space.paste("SAVED_SPACE ")
        s_space.write(b"\x13")  # Ctrl+S
        s_space.wait_for(lambda: spaced_file.read_text(encoding="utf-8") == "SAVED_SPACE SPACED_TARGET\n", "trailing-space file saved")
        if plain_file.read_text(encoding="utf-8") != "PLAIN_TARGET\n":
            raise AssertionError(f"trailing.txt was overwritten: {plain_file.read_text(encoding='utf-8')!r}")
        s_space.write(b"\x11")
        s_space.wait_for(lambda: "Exit SunBook" in s_space.screen.text, "trailing-space exit modal")
        s_space.write(b"\x1b[B\r")  # Quit completely
        if s_space.wait_exit() != 0:
            raise AssertionError("trailing-space clean quit failed")
        s_space.close_master()

        # 8. P2 regression: stalled client 1 (stops reading PTY while embedded shell floods output)
        # must NOT block client 2 takeover or normal --kill-daemon.
        s_stall = PtySession(binary, config, other_ws, env, args=(str(plain_file),))
        sessions.append(s_stall)
        s_stall.wait_for(lambda: "PLAIN_TARGET" in s_stall.screen.text, "stalled-client initial screen")
        s_stall.write(b"\x1bOS")  # F4: open embedded shell
        s_stall.wait_for(lambda: "TERMINAL" in s_stall.screen.text and "1 · " in s_stall.screen.text, "stalled-client terminal")
        s_stall.paste("i=0; while [ $i -lt 4000 ]; do printf 'FLOOD_%04d 0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ\\n' \"$i\"; i=$((i+1)); done\n")
        # Intentionally STOP reading s_stall.master while keeping s_stall.proc alive so
        # its PTY and Unix socket output buffers saturate.
        time.sleep(0.6)

        s_takeover = PtySession(binary, config, other_ws, env)
        sessions.append(s_takeover)
        s_takeover.wait_for(
            lambda: "PLAIN_TARGET" in s_takeover.screen.text and "FLOOD_" in s_takeover.screen.text,
            "client 2 takes over while client 1 stops reading output",
            timeout=8,
        )
        # Normal --kill-daemon must succeed promptly even while client 1 never resumed reading.
        killed_stalled = run_cli(binary, config, env, "--kill-daemon", other_ws)
        if killed_stalled.returncode != 0 or "Stopped SunBook daemon" not in killed_stalled.stdout:
            raise AssertionError(f"--kill-daemon failed after stalled client takeover: rc={killed_stalled.returncode} out={killed_stalled.stdout!r} err={killed_stalled.stderr!r}")
        if s_takeover.wait_exit() != 0:
            raise AssertionError("client 2 did not exit cleanly after --kill-daemon")
        s_takeover.close_master()
        s_stall.cleanup()

        print("Daemon PTY smoke passed: Ctrl+Q keep-in-background modal, unsaved draft protection on --kill-daemon/--kill-all-daemons (+ --force), --no-session isolation, trailing-space filename preservation, stalled-client takeover & shutdown, unsaved buffer & PTY shell persistence, parent daemon reuse from subdirectory with Explorer reveal, multi-terminal takeover, unexpected disconnect protection, Quit completely dirty-doc chain, --list-daemons")
    finally:
        for s in sessions:
            try:
                s.cleanup()
            except Exception:
                pass
        try:
            run_cli(binary, config, env, "--kill-all-daemons", "--force")
        except Exception:
            pass
        shutil.rmtree(daemon_dir, ignore_errors=True)
        shutil.rmtree(workspace, ignore_errors=True)
        shutil.rmtree(other_ws, ignore_errors=True)


if __name__ == "__main__":
    main()
