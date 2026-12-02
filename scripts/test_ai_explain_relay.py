import io
import json
from http.server import ThreadingHTTPServer
import threading
import urllib.error
import urllib.request
from unittest.mock import patch
import unittest

from ai_explain_relay import relay_handler


class RelayTests(unittest.TestCase):
    def test_auth_forwarding_bounded_responses_and_browser_rejection(self):
        observed = []
        raw = b'{"choices":[{"message":{"content":"Explanation"}}]}'
        class Opener:
            def open(self, request, timeout):
                observed.append(request)
                return io.BytesIO(raw)
        server = ThreadingHTTPServer(("127.0.0.1", 0), relay_handler("https://provider.example/v1/chat/completions", "test-secret"))
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        endpoint = f"http://127.0.0.1:{server.server_port}/v1/chat/completions"
        payload = json.dumps({"model": "test", "messages": [], "stream": False}).encode()
        # Patch the relay's opener factory only; the client uses a prebuilt opener.
        client = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        try:
            with patch("ai_explain_relay.urllib.request.build_opener", return_value=Opener()):
                request = urllib.request.Request(endpoint, data=payload, headers={"Content-Type": "application/json"})
                with client.open(request, timeout=2) as response:
                    self.assertEqual(response.read(), raw)
                self.assertEqual(observed[0].get_header("Authorization"), "Bearer test-secret")
                self.assertEqual(observed[0].full_url, "https://provider.example/v1/chat/completions")
                self.assertEqual(observed[0].data, payload)
                for headers in ({"Content-Type": "text/plain"},
                                {"Content-Type": "application/json", "Origin": "https://example.com"}):
                    with self.assertRaises(urllib.error.HTTPError) as error:
                        client.open(urllib.request.Request(endpoint, data=payload, headers=headers), timeout=2)
                    self.assertEqual(error.exception.code, 403)
                    error.exception.close()
                self.assertEqual(len(observed), 1)
        finally:
            server.shutdown()
            server.server_close()
            thread.join()
