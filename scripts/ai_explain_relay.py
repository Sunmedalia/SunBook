#!/usr/bin/env python3
"""Optional loopback relay: keep cloud API credentials outside the plugin sandbox."""
import argparse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import urllib.error
import urllib.parse
import urllib.request

MAX_BODY = 2 * 1024 * 1024


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def relay_handler(endpoint, api_key):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def reply(self, status, body):
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            try:
                self.wfile.write(body)
            except (BrokenPipeError, ConnectionResetError):
                pass

        def do_POST(self):
            if self.path != "/v1/chat/completions":
                self.reply(404, b'{"error":"Not found"}')
                return
            # Only native local clients; no browser-origin or form requests.
            if self.headers.get("Origin") or self.headers.get_content_type() != "application/json":
                self.reply(403, b'{"error":"Native JSON clients only"}')
                return
            try:
                size = int(self.headers.get("Content-Length", "0"))
                if not 0 < size <= MAX_BODY or self.headers.get("Transfer-Encoding"):
                    raise ValueError()
                self.connection.settimeout(10)
                raw = self.rfile.read(size)
                payload = json.loads(raw)
                if (not isinstance(payload, dict) or not isinstance(payload.get("messages"), list)
                        or payload.get("stream") is not False):
                    raise ValueError()
            except (ValueError, OSError):
                self.reply(400, b'{"error":"Invalid bounded non-streaming request"}')
                return
            request = urllib.request.Request(endpoint, data=raw, method="POST", headers={
                "Content-Type": "application/json", "Authorization": "Bearer " + api_key})
            try:
                opener = urllib.request.build_opener(NoRedirect())
                with opener.open(request, timeout=90) as response:
                    body = response.read(MAX_BODY + 1)
                if len(body) > MAX_BODY:
                    raise ValueError()
                self.reply(200, body)
            except urllib.error.HTTPError as exc:
                exc.close()
                self.reply(exc.code, b'{"error":"Upstream HTTP error"}')
            except (OSError, ValueError):
                self.reply(502, b'{"error":"Upstream unavailable or response too large"}')
    return Handler


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=11435)
    args = parser.parse_args()
    endpoint = os.environ.get("SUNBOOK_AI_ENDPOINT", "")
    api_key = os.environ.get("SUNBOOK_AI_API_KEY", "")
    try:
        url = urllib.parse.urlsplit(endpoint)
        valid = (url.scheme == "https" and url.hostname and not url.username and not url.password
                 and not url.query and not url.fragment)
    except ValueError:
        valid = False
    if not valid or not api_key or any(c in api_key for c in "\r\n"):
        parser.error("Set SUNBOOK_AI_ENDPOINT to an HTTPS chat/completions URL and SUNBOOK_AI_API_KEY to the key.")
    server = ThreadingHTTPServer(("127.0.0.1", args.port), relay_handler(endpoint, api_key))
    print(f"AI Explain relay: http://127.0.0.1:{args.port}/v1/chat/completions", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
