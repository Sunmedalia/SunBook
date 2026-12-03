import http.server
import json
import threading
import time
import unittest

import main as ai_complete
from sunbook_plugin import PluginError


class FakeAIHandler(http.server.BaseHTTPRequestHandler):
    mode = "fim"
    last_payload = None
    delay = 0.0

    def log_message(self, format, *args):
        return

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length).decode("utf-8"))
        type(self).last_payload = body
        if type(self).delay:
            time.sleep(type(self).delay)
        if self.path.endswith("/v1/completions"):
            resp = {"choices": [{"text": "a + b"}]}
        elif self.path.endswith("/api/generate"):
            resp = {"response": "return err\n}"}
        elif self.path.endswith("/v1/chat/completions"):
            resp = {"choices": [{"message": {"content": "```go\nreturn a + b\n```"}}]}
        else:
            self.send_response(404)
            self.end_headers()
            return
        raw = json.dumps(resp).encode("utf-8")
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


class AICompleteTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), FakeAIHandler)
        cls.port = cls.server.server_address[1]
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def test_settings_validation(self):
        cfg = ai_complete.parse_settings({
            "endpoint": "https://api.example.com/v1/completions",
            "api-mode": "fim",
            "model": "deepseek-coder",
            "api-key": "sk-test",
            "max-tokens": 128,
            "timeout-seconds": 10,
        })
        self.assertEqual(cfg["apiMode"], "fim")
        # Remote HTTP must be rejected.
        with self.assertRaises(PluginError):
            ai_complete.parse_settings({"endpoint": "http://api.example.com/v1/completions"})
        # Invalid mode rejected.
        with self.assertRaises(PluginError):
            ai_complete.parse_settings({"api-mode": "bogus"})

    def test_sanitize_fences_controls_and_suffix_dedup(self):
        self.assertEqual(ai_complete.sanitize_completion_text("```python\nx + 1\n```"), "x + 1")
        self.assertEqual(ai_complete.sanitize_completion_text("ok\x1b[31m\x00\u200b"), "ok[31m")
        self.assertEqual(ai_complete.sanitize_completion_text('"%s", name)', suffix=")\n"), '"%s", name')

    def test_fim_ollama_and_chat_modes(self):
        ctx = {"language": "go", "prefix": "func add(a, b int) int {\n\treturn ", "suffix": "\n}"}
        cfg_fim = ai_complete.parse_settings({"endpoint": f"http://127.0.0.1:{self.port}/v1/completions", "api-mode": "fim"})
        self.assertEqual(ai_complete.request_inline_completion(cfg_fim, ctx), [{"text": "a + b"}])
        self.assertEqual(FakeAIHandler.last_payload["suffix"], "\n}")

        cfg_ollama = ai_complete.parse_settings({"endpoint": f"http://127.0.0.1:{self.port}/api/generate", "api-mode": "fim"})
        self.assertEqual(ai_complete.request_inline_completion(cfg_ollama, ctx), [{"text": "return err\n}"}])

        cfg_chat = ai_complete.parse_settings({"endpoint": f"http://127.0.0.1:{self.port}/v1/chat/completions", "api-mode": "chat"})
        self.assertEqual(ai_complete.request_inline_completion(cfg_chat, ctx), [{"text": "return a + b"}])

    def test_pending_poll_cache_and_supersede(self):
        calls = []
        gate = threading.Event()

        def slow_requester(cfg, ctx):
            calls.append(ctx["requestId"])
            gate.wait(timeout=2)
            return [{"text": f"reply-{ctx['requestId']}"}]

        plugin, _ = ai_complete.create_plugin(requester=slow_requester)
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["completion.inline.v1"]})

        base_params = {
            "command": "inline-complete",
            "settings": {"endpoint": f"http://127.0.0.1:{self.port}/v1/completions", "api-mode": "fim"},
            "inlineCompletion": {"language": "go", "prefix": "x := ", "suffix": "", "requestId": 1},
        }
        first = plugin.dispatch("execute", base_params)
        self.assertTrue(first.get("pending"))

        # Poll while still in flight -> still pending.
        still = plugin.dispatch("execute", base_params)
        self.assertTrue(still.get("pending"))

        # Release worker and poll until complete.
        gate.set()
        res = None
        for _ in range(40):
            res = plugin.dispatch("execute", base_params)
            if not res.get("pending"):
                break
            time.sleep(0.01)
        self.assertFalse(res.get("pending"))
        self.assertEqual(res["inlineCompletion"]["items"], [{"text": "reply-1"}])

        # Second request with identical prefix/suffix hits LRU cache synchronously (no pending, no new call).
        base_params["inlineCompletion"] = {"language": "go", "prefix": "x := ", "suffix": "", "requestId": 2}
        cached = plugin.dispatch("execute", base_params)
        self.assertFalse(cached.get("pending"))
        self.assertEqual(cached["inlineCompletion"]["items"], [{"text": "reply-1"}])
        self.assertEqual(len(calls), 1)

    def test_connection_diagnostic_polling(self):
        plugin, _ = ai_complete.create_plugin()
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["completion.inline.v1", "settings.test.v1"]})
        params = {
            "command": "test-connection",
            "settings": {"endpoint": f"http://127.0.0.1:{self.port}/v1/completions", "api-mode": "fim", "api-key": "sk-secret"},
        }
        res = plugin.dispatch("execute", params)
        self.assertTrue(res.get("pending"))
        for _ in range(40):
            res = plugin.dispatch("execute", params)
            if not res.get("pending"):
                break
            time.sleep(0.02)
        self.assertIn("Connection test passed", res["body"])
        self.assertNotIn("sk-secret", res["body"])


if __name__ == "__main__":
    unittest.main()
