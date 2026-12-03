"""AI inline ghost-text completion provider for SunBook (completion.inline.v1).

Python 3.9+ standard library only. Network calls run in a background worker thread
so the JSON-RPC loop stays responsive and never trips the host 2s poll timeout.
"""
from collections import OrderedDict
import hashlib
import json
import socket
import ssl
import threading
import time
import unicodedata
import urllib.error
import urllib.parse
import urllib.request

from sunbook_plugin import (
    MAX_INLINE_COMPLETION_LINES,
    MAX_INLINE_COMPLETION_TEXT,
    Plugin,
    PluginError,
)

MAX_RESPONSE = 512 * 1024
CACHE_LIMIT = 32


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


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


def post_json(cfg, payload):
    headers = {"Content-Type": "application/json"}
    if cfg.get("apiKey"):
        headers["Authorization"] = "Bearer " + cfg["apiKey"]
    req = urllib.request.Request(
        cfg["endpoint"],
        data=json.dumps(payload, ensure_ascii=False).encode("utf-8"),
        headers=headers,
        method="POST",
    )
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    try:
        with opener.open(req, timeout=cfg["timeoutSeconds"]) as resp:
            raw = resp.read(MAX_RESPONSE + 1)
        if len(raw) > MAX_RESPONSE:
            raise PluginError("AI response exceeds 512 KiB.")
        return json.loads(raw)
    except urllib.error.HTTPError as exc:
        exc.close()
        hints = {
            400: "Request rejected; check model, api-mode, and max-tokens.",
            401: "Authentication failed; check API Key.",
            403: "Access denied; check API Key and permissions.",
            404: "Endpoint or model not found; check API Endpoint and Model.",
            429: "Rate limit or quota exceeded; retry later.",
        }
        raise PluginError(f"HTTP {exc.code}: {hints.get(exc.code, 'AI service error.')}") from None
    except urllib.error.URLError as exc:
        reason = exc.reason
        if isinstance(reason, ssl.SSLError):
            msg = "TLS certificate validation failed; check endpoint certificates."
        elif isinstance(reason, (TimeoutError, socket.timeout)):
            msg = "Request timed out; check service availability or timeout-seconds."
        elif isinstance(reason, socket.gaierror):
            msg = "DNS lookup failed; check endpoint hostname."
        else:
            msg = "Cannot connect to AI service; check endpoint and whether it is running."
        raise PluginError(msg) from None
    except (TimeoutError, socket.timeout):
        raise PluginError("Request timed out; check service availability or timeout-seconds.") from None
    except ssl.SSLError:
        raise PluginError("TLS connection failed; check endpoint certificates.") from None
    except (OSError, ValueError, TypeError):
        raise PluginError("AI service returned an invalid JSON response.") from None


def request_inline_completion(cfg, ctx):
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
            data = post_json(cfg, payload)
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
            data = post_json(cfg, payload)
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
        data = post_json(cfg, payload)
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


class CompletionService:
    def __init__(self, requester=request_inline_completion):
        self.requester = requester
        self.lock = threading.Lock()
        self.cache = OrderedDict()
        self.active_req_id = 0
        self.active_done = False
        self.active_items = []
        self.active_error = None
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

    def handle_inline_complete(self, plugin):
        if "completion.inline.v1" not in plugin.capabilities:
            raise PluginError("Update SunBook to a version supporting completion.inline.v1.")
        ctx = plugin.inline_completion
        if not isinstance(ctx, dict):
            raise PluginError("Missing inlineCompletion context.")
        cfg = parse_settings(plugin.settings)
        req_id = ctx.get("requestId", 0)
        key = self._cache_key(cfg, ctx)

        with self.lock:
            cached = self._cache_get(key)
            if cached is not None:
                return {"inlineCompletion": {"items": cached}}
            if req_id and req_id == self.active_req_id:
                if not self.active_done:
                    return {"pending": True}
                err = self.active_error
                items = list(self.active_items)
                if err is not None:
                    raise PluginError(err)
                return {"inlineCompletion": {"items": items}}
            # Supersede any older in-flight request.
            self.active_req_id = req_id
            self.active_done = False
            self.active_items = []
            self.active_error = None

        ctx_copy = dict(ctx)
        cfg_copy = dict(cfg)

        def worker():
            items = []
            err_msg = None
            try:
                items = self.requester(cfg_copy, ctx_copy)
            except PluginError as exc:
                err_msg = str(exc)
            except Exception:
                err_msg = "Unexpected inline completion failure."
            with self.lock:
                if err_msg is None:
                    self._cache_put(key, items)
                if self.active_req_id == req_id:
                    self.active_items = items
                    self.active_error = err_msg
                    self.active_done = True

        threading.Thread(target=worker, daemon=True).start()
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
                items = self.requester(cfg_copy, probe_ctx)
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
