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
    body_headers_sent = None
    body_release = None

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
        elif self.path.endswith("/v1/slow"):
            if "slow-1" in body.get("prompt", ""):
                time.sleep(3.0)
            resp = {"choices": [{"text": "fast-ok"}]}
        elif self.path.endswith("/v1/slow-body"):
            if "slow-body-1" in body.get("prompt", ""):
                raw = json.dumps({"choices": [{"text": "stale-body"}]}).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Connection", "close")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.flush()
                if type(self).body_headers_sent is not None:
                    type(self).body_headers_sent.set()
                if type(self).body_release is not None:
                    type(self).body_release.wait(timeout=4.0)
                try:
                    self.wfile.write(raw)
                    self.wfile.flush()
                except OSError:
                    pass
                return
            resp = {"choices": [{"text": "after-body-abort"}]}
        elif self.path.endswith("/api/generate"):
            resp = {"response": "a + b\n}"}
        elif self.path.endswith("/v1/chat/completions"):
            resp = {"choices": [{"message": {"content": "<think>sum</think>\n```go\nreturn a + b\n```"}}]}
        elif self.path.endswith("/api/chat"):
            resp = {"message": {"content": "", "thinking": "long reasoning"}, "done_reason": "length"}
        elif self.path.endswith("/v1/err"):
            raw = json.dumps({"error": {"message": "model 'bad' not found for sk-secret"}}).encode("utf-8")
            self.send_response(400)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)
            return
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
            "max-tokens": 2048,
            "timeout-seconds": 45,
        })
        self.assertEqual(cfg["apiMode"], "fim")
        self.assertEqual(cfg["resolvedMode"], "fim")
        self.assertEqual(cfg["maxTokens"], 2048)
        self.assertEqual(cfg["timeoutSeconds"], 45)
        cfg_auto = ai_complete.parse_settings({
            "endpoint": "https://api.example.com/v1/chat/completions",
        })
        self.assertEqual(cfg_auto["apiMode"], "auto")
        self.assertEqual(cfg_auto["resolvedMode"], "chat")
        # Remote HTTP must be rejected.
        with self.assertRaises(PluginError):
            ai_complete.parse_settings({"endpoint": "http://api.example.com/v1/completions"})
        # Invalid mode rejected.
        with self.assertRaises(PluginError):
            ai_complete.parse_settings({"api-mode": "bogus"})
        # Out-of-range max-tokens rejected.
        with self.assertRaises(PluginError):
            ai_complete.parse_settings({"max-tokens": 8192})

    def test_sanitize_fences_controls_and_suffix_dedup(self):
        self.assertEqual(ai_complete.sanitize_completion_text("```python\nx + 1\n```"), "x + 1")
        self.assertEqual(ai_complete.sanitize_completion_text("```go\nreturn x"), "return x")
        self.assertEqual(ai_complete.sanitize_completion_text("<think>abc</think>\n\treturn x"), "\treturn x")
        self.assertEqual(ai_complete.sanitize_completion_text("<think>unclosed"), "")
        self.assertEqual(ai_complete.sanitize_completion_text("<|fim_middle|>a + b<|endoftext|>"), "a + b")
        self.assertEqual(ai_complete.sanitize_completion_text("ok\x1b[31m\x00\u200b"), "ok[31m")
        self.assertEqual(ai_complete.sanitize_completion_text('"%s", name)', suffix=")\n"), '"%s", name')
        self.assertEqual(ai_complete.sanitize_completion_text("getName()", suffix=")\n"), "getName()")
        self.assertEqual(ai_complete.sanitize_completion_text("return a + b", prefix="\treturn ", suffix="\n}"), "a + b")
        self.assertEqual(ai_complete.sanitize_completion_text("Println(x)", prefix="\tfmt.Pri"), "ntln(x)")
        self.assertEqual(ai_complete.sanitize_completion_text("return err\n}", suffix="\n}"), "return err")
        self.assertEqual(ai_complete.sanitize_completion_text("if ok {\n\treturn\n}", suffix="\n}"), "if ok {\n\treturn\n}")

    def test_fim_ollama_and_chat_modes(self):
        ctx = {"path": "/proj/math.go", "language": "go", "prefix": "func add(a, b int) int {\n\treturn ", "suffix": "\n}"}
        cfg_fim = ai_complete.parse_settings({"endpoint": f"http://127.0.0.1:{self.port}/v1/completions", "api-mode": "auto"})
        self.assertEqual(ai_complete.request_inline_completion(cfg_fim, ctx), [{"text": "a + b"}])
        self.assertEqual(FakeAIHandler.last_payload["suffix"], "\n}")

        cfg_ollama = ai_complete.parse_settings({"endpoint": f"http://127.0.0.1:{self.port}/api/generate", "api-mode": "auto"})
        self.assertEqual(ai_complete.request_inline_completion(cfg_ollama, ctx), [{"text": "a + b"}])

        cfg_chat = ai_complete.parse_settings({"endpoint": f"http://127.0.0.1:{self.port}/v1/chat/completions", "api-mode": "auto"})
        self.assertEqual(ai_complete.request_inline_completion(cfg_chat, ctx), [{"text": "a + b"}])

        cfg_reason = ai_complete.parse_settings({"endpoint": f"http://127.0.0.1:{self.port}/api/chat", "api-mode": "auto"})
        with self.assertRaises(PluginError) as cm:
            ai_complete.request_inline_completion(cfg_reason, ctx)
        self.assertIn("Maximum Output Tokens", str(cm.exception))

        cfg_err = ai_complete.parse_settings({"endpoint": f"http://127.0.0.1:{self.port}/v1/err", "api-mode": "fim", "api-key": "sk-secret"})
        with self.assertRaises(PluginError) as cm_err:
            ai_complete.request_inline_completion(cfg_err, ctx)
        self.assertIn("model 'bad' not found", str(cm_err.exception))
        self.assertNotIn("sk-secret", str(cm_err.exception))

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

        # Manual trigger bypasses cache and runs a fresh completion.
        base_params["inlineCompletion"] = {
            "language": "go",
            "prefix": "x := ",
            "suffix": "",
            "requestId": 3,
            "triggerKind": "manual",
        }
        manual = plugin.dispatch("execute", base_params)
        self.assertTrue(manual.get("pending"))
        for _ in range(40):
            manual = plugin.dispatch("execute", base_params)
            if not manual.get("pending"):
                break
            time.sleep(0.01)
        self.assertFalse(manual.get("pending"))
        self.assertEqual(manual["inlineCompletion"]["items"], [{"text": "reply-3"}])
        self.assertEqual(len(calls), 2)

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

    def test_bounded_concurrency_coalesces_burst_and_cancels_stale(self):
        lock = threading.Lock()
        active = 0
        max_active = 0
        started_ids = []
        first_entered = threading.Event()
        first_cancelled = threading.Event()
        release_first = threading.Event()

        def blocking_requester(cfg, ctx, cancel_token):
            nonlocal active, max_active
            req_id = ctx["requestId"]
            with lock:
                active += 1
                max_active = max(max_active, active)
                started_ids.append(req_id)
            try:
                if req_id == 1:
                    cancel_token.on_cancel(first_cancelled.set)
                    first_entered.set()
                    release_first.wait(timeout=2)
                return [{"text": f"reply-{req_id}"}]
            finally:
                with lock:
                    active -= 1

        plugin, _ = ai_complete.create_plugin(requester=blocking_requester)
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["completion.inline.v1"]})

        settings = {"endpoint": f"http://127.0.0.1:{self.port}/v1/completions", "api-mode": "fim"}
        res = plugin.dispatch("execute", {
            "command": "inline-complete",
            "settings": settings,
            "inlineCompletion": {"language": "go", "prefix": "p1", "suffix": "", "requestId": 1},
        })
        self.assertTrue(res.get("pending"))
        self.assertTrue(first_entered.wait(timeout=2))

        # Burst 11 more distinct requests (requestId 2..12) while request 1 is blocked.
        for req_id in range(2, 13):
            r = plugin.dispatch("execute", {
                "command": "inline-complete",
                "settings": settings,
                "inlineCompletion": {"language": "go", "prefix": f"p{req_id}", "suffix": "", "requestId": req_id},
            })
            self.assertTrue(r.get("pending"))

        # Stale in-flight request 1 must have its cancel token triggered and concurrency stays 1.
        self.assertTrue(first_cancelled.wait(timeout=1))
        with lock:
            self.assertEqual(max_active, 1)
            self.assertEqual(started_ids, [1])

        release_first.set()
        final = None
        for _ in range(100):
            final = plugin.dispatch("execute", {
                "command": "inline-complete",
                "settings": settings,
                "inlineCompletion": {"language": "go", "prefix": "p12", "suffix": "", "requestId": 12},
            })
            if not final.get("pending"):
                break
            time.sleep(0.01)
        self.assertFalse(final.get("pending"))
        self.assertEqual(final["inlineCompletion"]["items"], [{"text": "reply-12"}])
        # Intermediate requests 2..11 were coalesced and never executed.
        with lock:
            self.assertEqual(max_active, 1)
            self.assertEqual(started_ids, [1, 12])

    def test_real_http_cancellation_aborts_stale_socket(self):
        plugin, _ = ai_complete.create_plugin()
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["completion.inline.v1"]})
        settings = {"endpoint": f"http://127.0.0.1:{self.port}/v1/slow", "api-mode": "fim", "timeout-seconds": 10}

        # Start slow request 1 (would block 3s if not aborted).
        r1 = plugin.dispatch("execute", {
            "command": "inline-complete",
            "settings": settings,
            "inlineCompletion": {"language": "go", "prefix": "slow-1", "suffix": "", "requestId": 101},
        })
        self.assertTrue(r1.get("pending"))
        time.sleep(0.05)

        # Immediately supersede with fast request 2; stale socket abort lets req 2 finish well under 3s.
        t0 = time.monotonic()
        r2 = plugin.dispatch("execute", {
            "command": "inline-complete",
            "settings": settings,
            "inlineCompletion": {"language": "go", "prefix": "fast-2", "suffix": "", "requestId": 102},
        })
        self.assertTrue(r2.get("pending"))
        for _ in range(150):
            r2 = plugin.dispatch("execute", {
                "command": "inline-complete",
                "settings": settings,
                "inlineCompletion": {"language": "go", "prefix": "fast-2", "suffix": "", "requestId": 102},
            })
            if not r2.get("pending"):
                break
            time.sleep(0.01)
        elapsed = time.monotonic() - t0
        self.assertFalse(r2.get("pending"))
        self.assertEqual(r2["inlineCompletion"]["items"], [{"text": "fast-ok"}])
        self.assertLess(elapsed, 1.5, f"expected stale HTTP socket abort, took {elapsed:.2f}s")

    def test_real_http_cancellation_aborts_blocked_body_with_connection_close(self):
        headers_sent = threading.Event()
        body_release = threading.Event()
        FakeAIHandler.body_headers_sent = headers_sent
        FakeAIHandler.body_release = body_release
        try:
            plugin, _ = ai_complete.create_plugin()
            plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["completion.inline.v1"]})
            settings = {"endpoint": f"http://127.0.0.1:{self.port}/v1/slow-body", "api-mode": "fim", "timeout-seconds": 10}

            # Request 1 receives "200 OK" + "Connection: close" headers, then blocks in resp.read().
            r1 = plugin.dispatch("execute", {
                "command": "inline-complete",
                "settings": settings,
                "inlineCompletion": {"language": "go", "prefix": "slow-body-1", "suffix": "", "requestId": 201},
            })
            self.assertTrue(r1.get("pending"))
            self.assertTrue(headers_sent.wait(timeout=2.0), "server did not send headers")
            # Give client a brief moment to complete getresponse() and enter resp.read().
            time.sleep(0.05)

            # Submit request 2 BEFORE releasing request 1's response body.
            t0 = time.monotonic()
            r2 = plugin.dispatch("execute", {
                "command": "inline-complete",
                "settings": settings,
                "inlineCompletion": {"language": "go", "prefix": "fast-body-2", "suffix": "", "requestId": 202},
            })
            self.assertTrue(r2.get("pending"))
            for _ in range(150):
                r2 = plugin.dispatch("execute", {
                    "command": "inline-complete",
                    "settings": settings,
                    "inlineCompletion": {"language": "go", "prefix": "fast-body-2", "suffix": "", "requestId": 202},
                })
                if not r2.get("pending"):
                    break
                time.sleep(0.01)
            elapsed = time.monotonic() - t0
            self.assertFalse(r2.get("pending"))
            self.assertEqual(r2["inlineCompletion"]["items"], [{"text": "after-body-abort"}])
            self.assertLess(elapsed, 1.5, f"expected blocked Connection: close body read to abort, took {elapsed:.2f}s")
        finally:
            body_release.set()
            FakeAIHandler.body_headers_sent = None
            FakeAIHandler.body_release = None


if __name__ == "__main__":
    unittest.main()
