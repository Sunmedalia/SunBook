"""AI inline ghost-text completion provider for SunBook (completion.inline.v1).

Python 3.9+ standard library only. Network calls run on a single bounded worker
thread with a latest-only pending slot and active socket cancellation so rapid
typing never accumulates concurrent HTTP requests or trips the 2s poll timeout.
"""
from collections import OrderedDict
import hashlib
import http.client
import inspect
import json
import socket
import ssl
import threading
import time
import unicodedata
import urllib.parse

from sunbook_plugin import (
    MAX_INLINE_COMPLETION_LINES,
    MAX_INLINE_COMPLETION_TEXT,
    Plugin,
    PluginError,
)

MAX_RESPONSE = 512 * 1024
CACHE_LIMIT = 32


class _RequestCancelled(Exception):
    pass


class CancelToken:
    """Thread-safe cooperative + callback cancellation handle for in-flight HTTP."""

    def __init__(self):
        self._lock = threading.Lock()
        self._cancelled = False
        self._callbacks = []

    def is_cancelled(self):
        with self._lock:
            return self._cancelled

    def on_cancel(self, fn):
        call_now = False
        with self._lock:
            if self._cancelled:
                call_now = True
            else:
                self._callbacks.append(fn)
        if call_now:
            try:
                fn()
            except Exception:
                pass

    def cancel(self):
        with self._lock:
            if self._cancelled:
                return
            self._cancelled = True
            callbacks = list(self._callbacks)
            self._callbacks.clear()
        for fn in callbacks:
            try:
                fn()
            except Exception:
                pass


def parse_settings(values=None):
    try:
        values = values or {}
        cfg = {
            "endpoint": values.get("endpoint", "http://127.0.0.1:11434/v1/completions"),
            "apiMode": str(values.get("api-mode", "fim")).strip().lower() or "fim",
            "model": values.get("model", "qwen2.5-coder:1.5b"),
            "apiKey": values.get("api-key", ""),
            "maxTokens": values.get("max-tokens", 128),
            "timeoutSeconds": values.get("timeout-seconds", 10),
        }
        if not isinstance(cfg["endpoint"], str):
            raise PluginError("API Endpoint must be an HTTP(S) URL.")
        url = urllib.parse.urlsplit(cfg["endpoint"])
        _ = url.port
        if (
            url.scheme not in ("http", "https")
            or not url.hostname
            or url.username
            or url.password
            or url.query
            or url.fragment
        ):
            raise PluginError("API Endpoint must be an HTTP(S) URL without credentials, query or fragment.")
        if url.scheme == "http" and url.hostname not in ("localhost", "127.0.0.1", "::1"):
            raise PluginError("API Endpoint: remote services must use HTTPS.")
        if cfg["apiMode"] not in ("fim", "chat"):
            raise PluginError("API Mode must be 'fim' or 'chat'.")
        if not isinstance(cfg["model"], str) or not cfg["model"].strip() or len(cfg["model"]) > 200:
            raise PluginError("Model must be a non-empty string up to 200 characters.")
        key = cfg["apiKey"]
        if not isinstance(key, str) or len(key) > 4096 or any(ord(c) < 32 or ord(c) > 126 for c in key):
            raise PluginError("API Key must contain printable ASCII characters without line breaks.")
        for name, lo, hi in (("maxTokens", 16, 512), ("timeoutSeconds", 2, 30)):
            if type(cfg[name]) is not int or not lo <= cfg[name] <= hi:
                raise PluginError(f"{name}: expected integer between {lo} and {hi}.")
        return cfg
    except PluginError:
        raise
    except (OSError, ValueError, KeyError, TypeError):
        raise PluginError("Check Plugins -> AI Complete -> Configure.") from None


def sanitize_completion_text(text, suffix=""):
    if not isinstance(text, str):
        return ""
    text = text.replace("\r\n", "\n").replace("\r", "\n")
    # Strip markdown code fences if a chat model wrapped the completion.
    stripped = text.strip()
    if stripped.startswith("```") and stripped.endswith("```"):
        lines = stripped.split("\n")
        if len(lines) >= 2:
            text = "\n".join(lines[1:-1])
    # Remove disallowed control/format characters (keep \n and \t).
    cleaned = []
    for ch in text:
        if ch == "\0":
            continue
        cat = unicodedata.category(ch)
        if cat == "Cf":
            continue
        if cat == "Cc" and ch not in ("\n", "\t"):
            continue
        cleaned.append(ch)
    text = "".join(cleaned)
    # Trim trailing whitespace-only lines and cap line count.
    lines = text.split("\n")
    if len(lines) > MAX_INLINE_COMPLETION_LINES:
        lines = lines[:MAX_INLINE_COMPLETION_LINES]
    text = "\n".join(lines)
    # Avoid duplicating immediate suffix on the same line (e.g. closing ')' or ';').
    if suffix:
        first_suffix = suffix.split("\n", 1)[0]
        if first_suffix and text.endswith(first_suffix) and len(text) > len(first_suffix):
            text = text[: -len(first_suffix)]
    if not text.strip():
        return ""
    encoded = text.encode("utf-8")
    if len(encoded) > MAX_INLINE_COMPLETION_TEXT:
        text = encoded[:MAX_INLINE_COMPLETION_TEXT].decode("utf-8", "ignore")
    return text


def _shutdown_socket(sock):
    if sock is None:
        return
    try:
        sock.shutdown(socket.SHUT_RDWR)
    except OSError:
        pass
    try:
        sock.close()
    except OSError:
        pass


def _abort_connection(conn):
    _shutdown_socket(getattr(conn, "sock", None))
    try:
        conn.close()
    except OSError:
        pass


def _close_response(resp):
    if resp is None:
        return
    fp = getattr(resp, "fp", None)
    if fp is not None:
        raw = getattr(fp, "raw", None)
        _shutdown_socket(getattr(raw, "_sock", None))
    try:
        resp.close()
    except OSError:
        pass


def post_json(cfg, payload, cancel_token=None):
    if cancel_token is not None and cancel_token.is_cancelled():
        raise _RequestCancelled()
    url = urllib.parse.urlsplit(cfg["endpoint"])
    path = url.path or "/"
    body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
    headers = {
        "Content-Type": "application/json",
        "Content-Length": str(len(body)),
        "Connection": "close",
    }
    if cfg.get("apiKey"):
        headers["Authorization"] = "Bearer " + cfg["apiKey"]

    if url.scheme == "https":
        conn = http.client.HTTPSConnection(
            url.hostname,
            url.port,
            timeout=cfg["timeoutSeconds"],
            context=ssl.create_default_context(),
        )
    else:
        conn = http.client.HTTPConnection(
            url.hostname,
            url.port,
            timeout=cfg["timeoutSeconds"],
        )

    raw_sock = None
    resp = None
    if cancel_token is not None:
        cancel_token.on_cancel(lambda: _abort_connection(conn))
        if cancel_token.is_cancelled():
            _abort_connection(conn)
            raise _RequestCancelled()

    try:
        conn.connect()
        # Capture the live socket before getresponse(): when the server sends
        # "Connection: close", http.client moves socket ownership to HTTPResponse
        # and clears conn.sock, so keeping raw_sock lets cancellation interrupt
        # a blocked resp.read() immediately.
        raw_sock = conn.sock
        if cancel_token is not None:
            cancel_token.on_cancel(lambda s=raw_sock: _shutdown_socket(s))
            if cancel_token.is_cancelled():
                _shutdown_socket(raw_sock)
                raise _RequestCancelled()
        conn.request("POST", path, body=body, headers=headers)
        resp = conn.getresponse()
        if cancel_token is not None:
            cancel_token.on_cancel(lambda r=resp: _close_response(r))
            if cancel_token.is_cancelled():
                _close_response(resp)
                _shutdown_socket(raw_sock)
                raise _RequestCancelled()
        status = resp.status
        raw = resp.read(MAX_RESPONSE + 1)
    except (TimeoutError, socket.timeout):
        if cancel_token is not None and cancel_token.is_cancelled():
            raise _RequestCancelled() from None
        raise PluginError("Request timed out; check service availability or timeout-seconds.") from None
    except ssl.SSLError:
        if cancel_token is not None and cancel_token.is_cancelled():
            raise _RequestCancelled() from None
        raise PluginError("TLS certificate validation failed; check endpoint certificates.") from None
    except socket.gaierror:
        if cancel_token is not None and cancel_token.is_cancelled():
            raise _RequestCancelled() from None
        raise PluginError("DNS lookup failed; check endpoint hostname.") from None
    except (http.client.HTTPException, OSError):
        if cancel_token is not None and cancel_token.is_cancelled():
            raise _RequestCancelled() from None
        raise PluginError("Cannot connect to AI service; check endpoint and whether it is running.") from None
    finally:
        _close_response(resp)
        _shutdown_socket(raw_sock)
        try:
            conn.close()
        except OSError:
            pass

    if cancel_token is not None and cancel_token.is_cancelled():
        raise _RequestCancelled()
    if status < 200 or status >= 300:
        hints = {
            400: "Request rejected; check model, api-mode, and max-tokens.",
            401: "Authentication failed; check API Key.",
            403: "Access denied; check API Key and permissions.",
            404: "Endpoint or model not found; check API Endpoint and Model.",
            429: "Rate limit or quota exceeded; retry later.",
        }
        raise PluginError(f"HTTP {status}: {hints.get(status, 'AI service error.')}")
    if len(raw) > MAX_RESPONSE:
        raise PluginError("AI response exceeds 512 KiB.")
    try:
        return json.loads(raw)
    except (ValueError, TypeError):
        raise PluginError("AI service returned an invalid JSON response.") from None


def request_inline_completion(cfg, ctx, cancel_token=None):
    prefix = ctx.get("prefix", "")
    suffix = ctx.get("suffix", "")
    language = ctx.get("language", "") or "code"
    if cfg["apiMode"] == "fim":
        path = urllib.parse.urlsplit(cfg["endpoint"]).path.rstrip("/")
        if path.endswith("/api/generate"):
            payload = {
                "model": cfg["model"],
                "prompt": prefix,
                "suffix": suffix,
                "stream": False,
                "options": {"num_predict": cfg["maxTokens"], "temperature": 0.1},
            }
            data = post_json(cfg, payload, cancel_token=cancel_token)
            raw_text = data.get("response", "")
        else:
            payload = {
                "model": cfg["model"],
                "prompt": prefix,
                "suffix": suffix,
                "max_tokens": cfg["maxTokens"],
                "temperature": 0.1,
                "stream": False,
            }
            data = post_json(cfg, payload, cancel_token=cancel_token)
            choices = data.get("choices") or []
            raw_text = choices[0].get("text", "") if choices and isinstance(choices[0], dict) else ""
    else:
        system = (
            f"You are an inline code completion engine for {language}. "
            "Output ONLY the exact code to insert at <CURSOR>, with no markdown fences, "
            "no explanations, and no repetition of text already before or after <CURSOR>."
        )
        user_msg = f"{prefix}<CURSOR>{suffix}"
        payload = {
            "model": cfg["model"],
            "stream": False,
            "temperature": 0.1,
            "max_tokens": cfg["maxTokens"],
            "messages": [
                {"role": "system", "content": system},
                {"role": "user", "content": user_msg},
            ],
        }
        data = post_json(cfg, payload, cancel_token=cancel_token)
        choices = data.get("choices") or []
        raw_text = ""
        if choices and isinstance(choices[0], dict):
            msg = choices[0].get("message")
            if isinstance(msg, dict):
                raw_text = msg.get("content", "")
    cleaned = sanitize_completion_text(raw_text, suffix=suffix)
    if not cleaned:
        return []
    return [{"text": cleaned}]


def _requester_accepts_cancel(requester):
    try:
        sig = inspect.signature(requester)
    except (TypeError, ValueError):
        return False
    params = list(sig.parameters.values())
    if any(p.kind == inspect.Parameter.VAR_POSITIONAL for p in params):
        return True
    positional = [
        p for p in params
        if p.kind in (inspect.Parameter.POSITIONAL_ONLY, inspect.Parameter.POSITIONAL_OR_KEYWORD)
    ]
    return len(positional) >= 3 or "cancel_token" in sig.parameters


class CompletionService:
    def __init__(self, requester=request_inline_completion):
        self.requester = requester
        self._accepts_cancel = _requester_accepts_cancel(requester)
        self.lock = threading.Lock()
        self.cache = OrderedDict()
        self.active_req_id = 0
        self.active_done = False
        self.active_items = []
        self.active_error = None
        # Single-concurrency worker state: at most 1 in-flight request + 1 latest pending slot.
        self.worker_running = False
        self.pending_job = None
        self.in_flight_req_id = 0
        self.in_flight_cancel = None
        self.test_running = False
        self.test_result = None

    def _cache_key(self, cfg, ctx):
        h = hashlib.sha256()
        h.update(cfg["endpoint"].encode("utf-8"))
        h.update(b"\0")
        h.update(cfg["apiMode"].encode("utf-8"))
        h.update(b"\0")
        h.update(cfg["model"].encode("utf-8"))
        h.update(b"\0")
        h.update(ctx.get("language", "").encode("utf-8"))
        h.update(b"\0")
        h.update(ctx.get("prefix", "")[-1024:].encode("utf-8"))
        h.update(b"\0")
        h.update(ctx.get("suffix", "")[:256].encode("utf-8"))
        return h.hexdigest()

    def _cache_get(self, key):
        if key in self.cache:
            self.cache.move_to_end(key)
            return list(self.cache[key])
        return None

    def _cache_put(self, key, items):
        self.cache[key] = list(items)
        self.cache.move_to_end(key)
        while len(self.cache) > CACHE_LIMIT:
            self.cache.popitem(last=False)

    def _call_requester(self, cfg, ctx, cancel_token):
        if self._accepts_cancel:
            return self.requester(cfg, ctx, cancel_token)
        return self.requester(cfg, ctx)

    def _worker_loop(self):
        while True:
            with self.lock:
                if self.pending_job is None:
                    self.worker_running = False
                    self.in_flight_req_id = 0
                    self.in_flight_cancel = None
                    return
                req_id, cfg_copy, ctx_copy, key = self.pending_job
                self.pending_job = None
                token = CancelToken()
                self.in_flight_req_id = req_id
                self.in_flight_cancel = token

            items = []
            err_msg = None
            cancelled = False
            try:
                items = self._call_requester(cfg_copy, ctx_copy, token)
            except _RequestCancelled:
                cancelled = True
            except PluginError as exc:
                if token.is_cancelled():
                    cancelled = True
                else:
                    err_msg = str(exc)
            except Exception:
                if token.is_cancelled():
                    cancelled = True
                else:
                    err_msg = "Unexpected inline completion failure."

            with self.lock:
                self.in_flight_req_id = 0
                self.in_flight_cancel = None
                if not cancelled and err_msg is None:
                    self._cache_put(key, items)
                if not cancelled and self.active_req_id == req_id:
                    self.active_items = items
                    self.active_error = err_msg
                    self.active_done = True

    def handle_inline_complete(self, plugin):
        if "completion.inline.v1" not in plugin.capabilities:
            raise PluginError("Update SunBook to a version supporting completion.inline.v1.")
        ctx = plugin.inline_completion
        if not isinstance(ctx, dict):
            raise PluginError("Missing inlineCompletion context.")
        cfg = parse_settings(plugin.settings)
        req_id = ctx.get("requestId", 0)
        key = self._cache_key(cfg, ctx)

        stale_cancel = None
        start_worker = False
        with self.lock:
            cached = self._cache_get(key)
            if cached is not None:
                if req_id and req_id != self.active_req_id:
                    self.active_req_id = req_id
                    self.active_done = True
                    self.active_items = list(cached)
                    self.active_error = None
                    self.pending_job = None
                    if self.in_flight_cancel is not None and self.in_flight_req_id != req_id:
                        stale_cancel = self.in_flight_cancel
                else:
                    return {"inlineCompletion": {"items": cached}}
            elif req_id and req_id == self.active_req_id:
                if not self.active_done:
                    return {"pending": True}
                err = self.active_error
                items = list(self.active_items)
                if err is not None:
                    raise PluginError(err)
                return {"inlineCompletion": {"items": items}}
            else:
                # Replace any queued job with the latest request and cancel stale in-flight I/O.
                self.active_req_id = req_id
                self.active_done = False
                self.active_items = []
                self.active_error = None
                self.pending_job = (req_id, dict(cfg), dict(ctx), key)
                if self.in_flight_cancel is not None and self.in_flight_req_id != req_id:
                    stale_cancel = self.in_flight_cancel
                if not self.worker_running:
                    self.worker_running = True
                    start_worker = True

        if stale_cancel is not None:
            stale_cancel.cancel()
        if cached is not None:
            return {"inlineCompletion": {"items": cached}}
        if start_worker:
            threading.Thread(target=self._worker_loop, daemon=True).start()
        return {"pending": True}

    def handle_test_connection(self, plugin):
        cfg = parse_settings(plugin.settings)
        with self.lock:
            if self.test_result is not None:
                res = self.test_result
                self.test_result = None
                return res
            if self.test_running:
                return {"pending": True, "body": f"Testing {cfg['endpoint']} ({cfg['model']})..."}
            self.test_running = True

        cfg_copy = dict(cfg)

        def worker():
            started = time.monotonic()
            try:
                probe_ctx = {"language": "go", "prefix": "func add(a, b int) int {\n\treturn ", "suffix": "\n}"}
                items = self._call_requester(cfg_copy, probe_ctx, CancelToken())
                elapsed_ms = int((time.monotonic() - started) * 1000)
                preview = items[0]["text"].splitlines()[0][:60] if items else "(empty suggestion)"
                if cfg_copy["apiKey"]:
                    preview = preview.replace(cfg_copy["apiKey"], "[redacted]")
                res = {
                    "title": "Connection test passed",
                    "body": (
                        f"Connection test passed\n"
                        f"Endpoint: {cfg_copy['endpoint']}\n"
                        f"Mode: {cfg_copy['apiMode']}\n"
                        f"Model: {cfg_copy['model']}\n"
                        f"Elapsed: {elapsed_ms} ms\n"
                        f"Sample: {preview}"
                    ),
                }
            except PluginError as exc:
                elapsed_ms = int((time.monotonic() - started) * 1000)
                msg = str(exc)
                if cfg_copy["apiKey"]:
                    msg = msg.replace(cfg_copy["apiKey"], "[redacted]")
                res = {
                    "title": "Connection test failed",
                    "body": f"Connection test failed ({elapsed_ms} ms)\n{msg}",
                }
            with self.lock:
                self.test_running = False
                self.test_result = res

        threading.Thread(target=worker, daemon=True).start()
        return {"pending": True, "body": f"Testing {cfg['endpoint']} ({cfg['model']})..."}


def create_plugin(requester=request_inline_completion):
    service = CompletionService(requester=requester)
    plugin = Plugin({})
    plugin.commands = {
        "inline-complete": lambda doc: service.handle_inline_complete(plugin),
        "test-connection": lambda doc: service.handle_test_connection(plugin),
    }
    return plugin, service


if __name__ == "__main__":
    p, _ = create_plugin()
    p.run()
