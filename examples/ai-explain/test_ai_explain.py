import copy
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import json
import socket
import ssl
import urllib.error
from pathlib import Path
import subprocess
import sys
import threading
import time
import unittest
from unittest.mock import patch

import main
from sunbook_plugin import PluginError

ROOT = Path(__file__).resolve().parent


class AIExplainTests(unittest.TestCase):
    def setUp(self):
        self.explainer = main.Explainer()
        self.plugin = self.explainer.plugin
        self.plugin.dispatch("initialize", {"protocolVersion": 1,
                             "capabilities": ["preview.markdown", "preview.markdown.static", "preview.markdown.poll", "settings.v1", "settings.test.v1"]})
        self.document = {"path": "/not/sent.py", "version": 7, "text": "中文 e\u0301 👩‍💻\nprint('hello')", "selections": []}

    def command(self, name="explain-file", document=None):
        return self.plugin.dispatch("execute", {"command": name,
                                   "document": self.document if document is None else document})

    def wait_done(self):
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            with self.explainer.lock:
                if not self.explainer.job["pending"]:
                    return
            time.sleep(.005)
        self.fail("worker did not finish")

    def test_empty_selection_limits_and_unicode_ranges(self):
        for source in ("", " \n"):
            with self.assertRaises(PluginError):
                main.code_snapshot({"text": source}, False, 100)
        with self.assertRaises(PluginError):
            main.code_snapshot(None, False, 100)
        with self.assertRaises(PluginError):
            main.code_snapshot(self.document, True, 100)
        with self.assertRaises(PluginError):
            main.code_snapshot(self.document, False, 1)
        source = self.document["text"]
        first = len("中文 e\u0301 ".encode())
        end = len("中文 e\u0301 👩‍💻".encode())
        self.document["selections"] = [{"anchor": end, "head": first}, {"anchor": 0, "head": 6}]
        result = main.code_snapshot(self.document, True, 1000)
        self.assertIn("中文", result)
        self.assertIn("👩‍💻", result)
        self.assertNotIn("print", result)
        self.assertLess(result.index("中文"), result.index("👩‍💻"))
        # Combining character is selected intact as UTF-8 bytes.
        self.document["selections"] = [{"anchor": len("中文 ".encode()), "head": first - 1}]
        self.assertIn("e\u0301", main.code_snapshot(self.document, True, 1000))

    def test_background_ping_cache_refresh_and_unchanged_document(self):
        started, finish = threading.Event(), threading.Event()
        def slow(config, code):
            started.set()
            finish.wait(2)
            return "# 中文解释\n这个函数输出 hello 👩‍💻。"
        original = copy.deepcopy(self.document)
        with patch.object(main, "complete", side_effect=slow) as complete:
            try:
                pending = self.command()
                self.assertTrue(started.wait(1))
                self.assertIn("正在生成", pending["preview"]["text"])
                self.assertTrue(pending["pending"])
                self.assertEqual(self.plugin.dispatch("ping", {}), {})
                self.assertIn("正在生成", self.command()["preview"]["text"])
                changed = {**self.document, "version": 8}
                with self.assertRaises(PluginError):
                    self.command(document=changed)
            finally:
                finish.set()
            self.wait_done()
            result = self.command()
            self.assertIn("中文解释", result["preview"]["text"])
            self.assertFalse(result["pending"])
            self.assertEqual(result["preview"]["mode"], "static")
            self.assertNotIn("edits", result)
            self.assertEqual(complete.call_count, 1)
            self.command("clear-cache")
            self.command()
            self.wait_done()
            self.assertEqual(complete.call_count, 2)
        self.assertEqual(original, self.document)

    def test_worker_errors_are_readable_and_refresh_retries(self):
        with patch.object(main, "complete", side_effect=PluginError("Service unavailable")):
            self.command()
            self.wait_done()
            with self.explainer.lock:
                self.assertIn("Service unavailable", self.explainer.result(self.explainer.job)["preview"]["text"])
        self.assertEqual(self.plugin.dispatch("ping", {}), {})
        with patch.object(main, "complete", return_value="Recovered"):
            self.command()
            self.wait_done()
            self.assertIn("Recovered", self.command()["preview"]["text"])

    def test_capability_checked_before_network(self):
        self.plugin.capabilities.clear()
        with patch.object(main, "complete") as complete:
            with self.assertRaises(PluginError):
                self.command()
            complete.assert_not_called()

    def test_http_payload_errors_limits_and_redirects(self):
        received = []
        response = {"status": 200, "raw": json.dumps({"choices": [{"message": {"content": "# 解释"}}]}).encode()}
        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass
            def do_POST(self):
                received.append(json.loads(self.rfile.read(int(self.headers["Content-Length"]))))
                self.send_response(response["status"])
                if response["status"] == 302:
                    self.send_header("Location", "/should-not-follow")
                self.end_headers()
                self.wfile.write(response["raw"])
        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        config = main.settings()
        config["endpoint"] = f"http://127.0.0.1:{server.server_port}/v1/chat/completions"
        try:
            self.assertEqual(main.complete(config, "选中代码"), "# 解释")
            self.assertEqual(received[-1]["messages"][1]["content"], "选中代码")
            self.assertNotIn(self.document["path"], json.dumps(received[-1]))
            self.assertFalse(received[-1]["stream"])
            for status, raw in ((401, b"secret"), (302, b""), (200, b"broken"),
                                (200, b'{"choices":[]}'), (200, b'{"choices":[{"message":{"content":""}}]}')):
                response.update(status=status, raw=raw)
                with self.assertRaises(PluginError) as error:
                    main.complete(config, "code")
                self.assertNotIn("secret", str(error.exception))
            response.update(status=200, raw=b"x" * (main.MAX_RESPONSE + 1))
            with self.assertRaises(PluginError):
                main.complete(config, "code")
        finally:
            server.shutdown()
            server.server_close()
            thread.join()

    def test_settings_validation(self):
        for key, value in (("endpoint", "http://remote.example/v1/chat/completions"),
                           ("endpoint", "https://user:secret@example.com/v1"),
                           ("endpoint", "https://example.com:invalid/v1"),
                           ("timeout-seconds", 121), ("max-tokens", True), ("model", ""),
                           ("api-key", "invalid\r\nheader")):
            with self.assertRaises(PluginError):
                main.settings({key: value})
        config = main.settings({"model": "custom-model", "api-key": "test-key", "max-tokens": 100})
        self.assertEqual(config["model"], "custom-model")
        self.assertEqual(config["apiKey"], "test-key")
        self.assertEqual(config["maxTokens"], 100)

    def test_host_settings_are_used_on_next_request(self):
        with patch.object(main, "complete", return_value="Configured") as complete:
            self.plugin.dispatch("execute", {"command": "explain-file", "document": self.document,
                                 "settings": {"model": "new-model", "api-key": "private-key"}})
            self.wait_done()
            config = complete.call_args.args[0]
            self.assertEqual(config["model"], "new-model")
            self.assertEqual(config["apiKey"], "private-key")

    def wait_test(self, attribute="test_job"):
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            with self.explainer.lock:
                if not getattr(self.explainer, attribute)["pending"]:
                    return
            time.sleep(.005)
        self.fail("connection test did not finish")

    def test_connection_is_background_and_does_not_touch_explanation_or_document(self):
        started, finish = threading.Event(), threading.Event()
        def slow(config):
            started.set()
            finish.wait(2)
        original = copy.deepcopy(self.document)
        sentinel = {"text": "existing explanation"}
        self.explainer.job = sentinel
        with patch.object(main, "test_completion", side_effect=slow) as request:
            try:
                result = self.command("test-connection")
                self.assertTrue(result["pending"])
                self.assertTrue(started.wait(1))
                self.assertEqual(self.plugin.dispatch("ping", {}), {})
                self.assertTrue(self.command("test-connection")["pending"])
            finally:
                finish.set()
            self.wait_test()
            result = self.command("test-connection")
            self.assertIn("Connection test passed", result["body"])
            self.assertIn("Elapsed:", result["body"])
            self.assertIn("No API Key was sent", result["body"])
            self.assertNotIn("edits", result)
            self.assertNotIn("preview", result)
            self.assertNotIn("pending", result)
            self.assertEqual(request.call_count, 1)
        self.assertIs(self.explainer.job, sentinel)
        self.assertEqual(original, self.document)
        # After consuming a completed result the next click starts a new test.
        with patch.object(main, "test_completion", side_effect=PluginError("HTTP 401: Authentication failed")):
            self.command("test-connection")
            self.wait_test()
            self.assertIn("HTTP 401", self.command("test-connection")["body"])
        with patch.object(main, "test_completion", return_value=None):
            self.command("test-connection")
            self.wait_test()
            self.assertIn("Connection test passed", self.command("test-connection")["body"])

    def test_connection_payload_never_sends_document_or_echoes_service_text(self):
        requests = []
        class Opener:
            def open(self, request, timeout):
                requests.append(request)
                return io.BytesIO(json.dumps({"choices": [{"message": {"content": "private-key-reflected"}}]}).encode())
        with patch.object(main.urllib.request, "build_opener", return_value=Opener()):
            self.plugin.dispatch("execute", {"command": "test-connection", "document": self.document,
                                 "settings": {"model": "test-model", "api-key": "private-key-reflected"}})
            self.wait_test()
            result = self.plugin.dispatch("execute", {"command": "test-connection", "settings": {
                                          "model": "test-model", "api-key": "private-key-reflected"}})
        request = requests[0]
        payload = json.loads(request.data)
        self.assertEqual(payload["model"], "test-model")
        self.assertEqual(request.get_header("Authorization"), "Bearer private-key-reflected")
        self.assertEqual(payload["messages"], [{"role": "user", "content": "Connection test. Reply with OK only."}])
        self.assertNotIn(self.document["text"], request.data.decode())
        self.assertNotIn(self.document["path"], request.data.decode())
        self.assertNotIn("private-key-reflected", json.dumps(result))
        self.assertIn("service accepted", result["body"])

    def test_connection_validation_and_capability_errors_do_not_send_requests(self):
        with patch.object(main, "test_completion") as request:
            with self.assertRaises(PluginError):
                self.plugin.dispatch("execute", {"command": "test-connection", "settings": {"model": ""}})
            self.plugin.capabilities.discard("settings.test.v1")
            with self.assertRaises(PluginError):
                self.command("test-connection")
            request.assert_not_called()

    def test_transport_errors_are_actionable_and_do_not_echo_credentials(self):
        config = main.settings({"api-key": "private-key"})
        cases = [(urllib.error.HTTPError("unused", status, "private-key", {}, io.BytesIO(b"private-key")), expected)
                 for status, expected in ((401, "Authentication"), (403, "Access denied"), (404, "not found"), (429, "quota"), (500, "service failed"))]
        cases += [(urllib.error.URLError(socket.gaierror("private-key")), "DNS"),
                  (urllib.error.URLError(ssl.SSLCertVerificationError("private-key")), "TLS"),
                  (urllib.error.URLError(TimeoutError("private-key")), "timed out"),
                  (TimeoutError("private-key"), "timed out"),
                  (urllib.error.URLError(ConnectionRefusedError("private-key")), "Cannot connect")]
        for error, expected in cases:
            with self.subTest(expected=expected):
                with patch.object(main.urllib.request.OpenerDirector, "open", side_effect=error):
                    with self.assertRaises(PluginError) as raised:
                        main.test_completion(config)
                self.assertIn(expected, str(raised.exception))
                self.assertNotIn("private-key", str(raised.exception))

    def test_minimal_prompt_shows_response_and_checks_expected_answer(self):
        original = copy.deepcopy(self.document)
        with patch.object(main, "prompt_completion", return_value="2") as request:
            self.command("test-prompt")
            self.wait_test("prompt_job")
            result = self.command("test-prompt")
            self.assertIn("Prompt test passed", result["body"])
            self.assertIn("Prompt: " + main.MINIMAL_PROMPT, result["body"])
            self.assertIn("Expected: 2", result["body"])
            self.assertIn("Reply: 2", result["body"])
            self.assertIn("Elapsed:", result["body"])
            self.assertEqual(request.call_count, 1)
        self.assertEqual(original, self.document)
        # A non-empty unrelated response must not be described as a passing prompt test.
        with patch.object(main, "prompt_completion", return_value="unexpected response"):
            self.command("test-prompt")
            self.wait_test("prompt_job")
            body = self.command("test-prompt")["body"]
            self.assertNotIn("Prompt test passed", body)
            self.assertIn("Reply: unexpected response", body)
            self.assertIn("did not match", body)

    def test_prompt_payload_is_fixed_and_reply_redacts_key(self):
        requests = []
        class Opener:
            def open(self, request, timeout):
                requests.append(request)
                return io.BytesIO(json.dumps({"choices": [{"message": {"content": "private-test-key"}}]}).encode())
        values = {"model": "custom", "api-key": "private-test-key"}
        with patch.object(main.urllib.request, "build_opener", return_value=Opener()):
            self.plugin.dispatch("execute", {"command": "test-prompt", "document": self.document, "settings": values})
            self.wait_test("prompt_job")
            result = self.plugin.dispatch("execute", {"command": "test-prompt", "settings": values})
        self.assertEqual(json.loads(requests[0].data)["messages"], [{"role": "user", "content": main.MINIMAL_PROMPT}])
        self.assertNotIn(self.document["text"], requests[0].data.decode())
        self.assertNotIn("private-test-key", json.dumps(result))
        self.assertIn("[redacted]", result["body"])
        self.assertLessEqual(len(main.safe_test_reply("x" * 1000, "")), 180)
        self.assertNotIn("\x1b", main.safe_test_reply("\x1b[31m2\x00", ""))

    def test_prompt_failures_and_connection_test_are_independent(self):
        with patch.object(main, "prompt_completion", side_effect=PluginError("HTTP 404: model not found")):
            self.command("test-prompt")
            self.wait_test("prompt_job")
            result = self.command("test-prompt")
            self.assertIn("Prompt test failed", result["body"])
            self.assertIn("HTTP 404", result["body"])
        self.assertIsNone(self.explainer.test_job)
        self.assertEqual(self.plugin.dispatch("ping", {}), {})

    def test_real_protocol_process_survives_command_error(self):
        requests = [{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": 1}},
                    {"jsonrpc": "2.0", "id": 2, "method": "execute", "params": {"command": "explain-file", "document": self.document}},
                    {"jsonrpc": "2.0", "id": 3, "method": "ping", "params": {}}]
        result = subprocess.run([sys.executable, "-B", str(ROOT / "main.py")],
                                input="".join(json.dumps(r) + "\n" for r in requests),
                                text=True, capture_output=True, timeout=3, check=True)
        messages = [json.loads(line) for line in result.stdout.splitlines()]
        self.assertEqual(messages[0]["result"], {"protocolVersion": 1})
        self.assertIn("error", messages[1])
        self.assertEqual(messages[2]["result"], {})


if __name__ == "__main__":
    unittest.main()
