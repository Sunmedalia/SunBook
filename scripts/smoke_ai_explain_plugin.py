#!/usr/bin/env python3
"""Exercise installation and post-install AI configuration in a disposable PTY."""
import errno
import fcntl
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import threading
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
    source = Path(__file__).resolve().parents[1] / "examples/ai-explain"
    version = json.loads((source / "plugin.json").read_text())["version"]
    with tempfile.TemporaryDirectory(prefix="sunbook-ai-config-") as workspace:
        config = Path(workspace) / "config.json"
        settings = Path(str(config) + ".plugin-settings.json")
        notes = Path(workspace) / "main.py"
        original = "print('中文 👩‍💻')\n"
        notes.write_text(original)
        master, slave = pty.openpty()
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 120, 0, 0))
        env = dict(os.environ, TERM="xterm-256color", COLORTERM="truecolor", NO_COLOR="",
                   TCELL_TRUECOLOR="enable", TCELL_KEYBOARD_PROTOCOL="legacy", TCELL_NEGOTIATE="disable")
        proc = subprocess.Popen([binary, "--no-daemon", "--config", str(config), str(notes)], stdin=slave,
                                stdout=slave, stderr=slave, cwd=workspace, env=env,
                                start_new_session=True,
                                preexec_fn=lambda: fcntl.ioctl(0, termios.TIOCSCTTY, 0))
        os.close(slave)
        screen, tail, received = Screen(), b"", bytearray()
        requests = []
        response_status = {"code": 200}
        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass
            def do_POST(self):
                requests.append((json.loads(self.rfile.read(int(self.headers["Content-Length"]))), self.headers.get("Authorization")))
                self.send_response(response_status["code"])
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                prompt = requests[-1][0]["messages"][0]["content"]
                answer = ("Automatic explanation ready" if len(requests[-1][0]["messages"]) == 2
                          else "2" if prompt == "What is 1 + 1? Reply with the digit only." else "private-pty-test-key")
                self.wfile.write(json.dumps({"choices": [{"message": {"content": answer}}]}).encode())
        # Start threads only after the editor's preexec_fn has completed.
        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()


        def wait(predicate, description, timeout=8):
            nonlocal tail
            deadline = time.monotonic() + timeout
            while time.monotonic() < deadline:
                if predicate():
                    return
                ready, _, _ = select.select([master], [], [], .05)
                if ready:
                    try:
                        chunk = os.read(master, 65536)
                    except OSError as exc:
                        if exc.errno == errno.EIO:
                            chunk = b""
                        else:
                            raise
                    screen.feed(chunk)
                    received.extend(chunk)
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

        def paste(text):
            os.write(master, b"\x1b[200~" + text.encode() + b"\x1b[201~")

        def command(text):
            os.write(master, b"\x1bOP")
            wait(lambda: shown("Command Palette"), "command palette")
            paste(text)
            os.write(master, b"\r")
            wait(lambda: not shown("Command Palette"), text)

        def stored():
            return json.loads(settings.read_text())["plugins"]["ai-explain"]

        try:
            wait(lambda: shown("SUNBOOK"), "startup")
            command("Plugins: Install Local Plugin")
            wait(lambda: shown("Install Plugin Folder"), "folder prompt")
            paste(str(source)); os.write(master, b"\r")
            wait(lambda: shown("AI Explain") and shown("disabled"), "installed plugin")
            os.write(master, b"\r")
            wait(lambda: shown("Configure…"), "plugin details configuration entry")
            os.write(master, b"\r")
            wait(lambda: shown("AI Explain · Configure"), "post-install configuration")
            # Model is the second field. Save without touching package files.
            os.write(master, b"\x1b[B\r")
            wait(lambda: shown("AI Explain · Model"), "model editor")
            os.write(master, b"\x15"); paste("configured-test-model"); os.write(master, b"\r")
            wait(lambda: settings.exists() and stored().get("model") == "configured-test-model", "model persistence")
            wait(lambda: shown("AI Explain · Configure"), "settings list")
            os.write(master, b"\x1b[B\x1b[B\r")
            wait(lambda: shown("AI Explain · API Key"), "key editor")
            key = "private-pty-test-key"
            paste(key)
            wait(lambda: shown("*****"), "masked key input")
            if key in screen.text or key.encode() in received:
                raise AssertionError("API key appeared in terminal output")
            os.write(master, b"\r")
            wait(lambda: stored().get("api-key") == key, "key persistence")
            wait(lambda: shown("AI Explain · Configure") and shown("••••••"), "masked key status")
            if settings.stat().st_mode & 0o777 != 0o600:
                raise AssertionError("Settings file is not owner-only")
            os.write(master, b"\x1b")
            wait(lambda: not shown("AI Explain · Configure"), "close settings")
            command("Plugins: Configure Plugin")
            wait(lambda: shown("Configure Plugin"), "F1 configuration picker")
            os.write(master, b"\r")
            wait(lambda: shown("configured-test-model") and shown("AI Explain · Configure"), "reload configured values")
            os.write(master, b"\x1b[B\x1b[B\r")
            wait(lambda: shown("AI Explain · API Key"), "clear key editor")
            os.write(master, b"\x04")
            wait(lambda: stored().get("api-key") == "", "explicit key clear")
            wait(lambda: shown("AI Explain · Configure") and shown("Not set"), "cleared settings list")
            # Configuration must preserve package integrity and original document.
            target = config.parent / "plugins/ai-explain"
            for file in source.rglob("*"):
                if file.is_file() and "__pycache__" not in file.parts and file.suffix != ".pyc":
                    if file.read_bytes() != (target / file.relative_to(source)).read_bytes():
                        raise AssertionError("Configuration changed plugin package")
            if notes.read_text() != original:
                raise AssertionError("Configuration changed source document")
            os.write(master, b"\x1b")
            wait(lambda: not shown("AI Explain · Configure"), "close settings")
            command("Plugins: Manage Installed Plugins")
            wait(lambda: shown("disabled · " + version), "still disabled, no review change")
            os.write(master, b"\r")
            wait(lambda: shown("Enable plugin"), "enable configured plugin")
            os.write(master, b"\x1b[B\r")  # Configure is first, Enable is second.
            wait(lambda: shown("document.read") and shown("network"), "permissions")
            os.write(master, b"\r")
            wait(lambda: shown("ready · " + version), "sandboxed startup with saved settings")
            command("Plugins: Configure Plugin")
            wait(lambda: shown("Configure Plugin"), "test configuration picker")
            os.write(master, b"\r")
            wait(lambda: shown("AI Explain · Configure"), "configure enabled plugin")
            os.write(master, b"\r")
            wait(lambda: shown("AI Explain · API Endpoint"), "test endpoint editor")
            os.write(master, b"\x15")
            paste(f"http://127.0.0.1:{server.server_port}/v1/chat/completions")
            os.write(master, b"\r")
            wait(lambda: shown("AI Explain · Configure"), "saved local test endpoint")
            os.write(master, b"\x1b[B\x1b[B\r")
            wait(lambda: shown("AI Explain · API Key"), "test API key editor")
            paste(key); os.write(master,b"\r")
            wait(lambda: shown("AI Explain · Configure") and shown("••••••"), "saved test key")
            os.write(master,b"\x1b[B" * 7 + b"\r")
            wait(lambda: shown("Connection test passed"), "configuration page connection test")
            wait(lambda: shown("Elapsed:"), "test latency")
            if len(requests) != 1:
                raise AssertionError("Test polling sent more than one AI request")
            payload, auth = requests[0]
            if auth != "Bearer " + key or payload["model"] != "configured-test-model":
                raise AssertionError("Test did not use saved model and API Key")
            if payload["messages"] != [{"role":"user", "content":"Connection test. Reply with OK only."}]:
                raise AssertionError("Test payload included unexpected document data")
            if key.encode() in received:
                raise AssertionError("Test output exposed reflected API key")
            response_status["code"] = 401
            os.write(master,b"\r")  # Test Again
            wait(lambda: shown("HTTP 401") and shown("Authentication failed"), "authentication diagnostic")
            if len(requests) != 2:
                raise AssertionError("Test Again did not make a fresh request")
            os.write(master,b"\x1b")
            wait(lambda: not shown("Connection Test"), "close connection test")
            response_status["code"] = 200
            command("AI Explain: Test Connection")
            wait(lambda: shown("Connection test passed"), "F1 connection test")
            os.write(master,b"\x1b")
            wait(lambda: not shown("Connection Test"), "close F1 test result")
            command("AI Explain: Test Prompt")
            wait(lambda: shown("Prompt test passed") and shown("Reply: 2"), "minimal prompt generation")
            if requests[-1][0]["messages"] != [{"role":"user", "content":"What is 1 + 1? Reply with the digit only."}]:
                raise AssertionError("Prompt test sent unexpected data")
            os.write(master,b"\r")
            wait(lambda: shown("Prompt test passed") and len(requests) >= 5, "prompt test retry")
            os.write(master,b"\x1b")
            wait(lambda: not shown("AI Explain · Test Prompt"), "close prompt result")
            command("AI Explain: Explain File / Refresh")
            wait(lambda: shown("Automatic explanation ready"), "automatic explanation without Refresh")
            if len(requests) != 6 or requests[-1][0]["messages"][1]["content"] != original:
                raise AssertionError("Explanation polling sent a new snapshot or repeated the AI request")
            if notes.read_text() != original:
                raise AssertionError("Connection test modified source document")
            os.write(master, b"\x11")
            wait(lambda: proc.poll() is not None, "clean editor shutdown")
            if proc.returncode != 0:
                raise AssertionError("Editor exited with nonzero status")
            print("AI Explain PTY passed: install, Configure, F1, save/reload, key masking/clear, private persistence, package/source preservation, sandboxed enable, connection test/no code, auth errors, retry, F1, latency, automatic explanation")
        finally:
            server.shutdown()
            server.server_close()
            worker.join(timeout=2)
            os.close(master)
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=2)
                except subprocess.TimeoutExpired:
                    proc.kill(); proc.wait(timeout=2)


if __name__ == "__main__":
    main()
