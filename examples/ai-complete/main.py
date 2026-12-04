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
import posixpath
import re
import socket
import ssl
import threading
import time
import unicodedata
import urllib.parse

from sunbook_plugin import (
    MAX_INLINE_COMPLETION_ITEMS,
    MAX_INLINE_COMPLETION_LINES,
    MAX_INLINE_COMPLETION_TEXT,
    Plugin,
    PluginError,
)

MAX_RESPONSE = 512 * 1024
CACHE_LIMIT = 32
MIN_MAX_TOKENS = 16
MAX_MAX_TOKENS = 4096
MIN_TIMEOUT_SEC = 2
MAX_TIMEOUT_SEC = 60

LEAKED_FIM_TOKENS = (
    "<|fim_prefix|>",
    "<|fim_middle|>",
    "<|fim_suffix|>",
    "<|endoftext|>",
    "<|eot_id|>",
    "<|file_sep|>",
    "<|EOT|>",
)

MARKUP_LANGUAGES = frozenset({"html", "xml", "svg", "jsx", "tsx", "vue", "svelte"})

_THINK_CLOSE_RE = re.compile(r"</think>", re.IGNORECASE)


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


def resolve_api_mode(mode, endpoint):
    if mode in ("fim", "chat"):
        return mode
    path = urllib.parse.urlsplit(endpoint).path.rstrip("/").lower()
    if path.endswith("/chat/completions") or path.endswith("/api/chat"):
        return "chat"
    return "fim"


def parse_settings(values=None):
    try:
        values = values or {}
        cfg = {
            "endpoint": values.get("endpoint", "http://127.0.0.1:11434/v1/completions"),
            "apiMode": str(values.get("api-mode", "auto")).strip().lower() or "auto",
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
        if cfg["apiMode"] not in ("auto", "fim", "chat"):
            raise PluginError("API Mode must be 'auto', 'fim', or 'chat'.")
        if not isinstance(cfg["model"], str) or not cfg["model"].strip() or len(cfg["model"]) > 200:
            raise PluginError("Model must be a non-empty string up to 200 characters.")
        key = cfg["apiKey"]
        if not isinstance(key, str) or len(key) > 4096 or any(ord(c) < 32 or ord(c) > 126 for c in key):
            raise PluginError("API Key must contain printable ASCII characters without line breaks.")
        for name, lo, hi in (
            ("maxTokens", MIN_MAX_TOKENS, MAX_MAX_TOKENS),
            ("timeoutSeconds", MIN_TIMEOUT_SEC, MAX_TIMEOUT_SEC),
        ):
            if type(cfg[name]) is not int or not lo <= cfg[name] <= hi:
                raise PluginError(f"{name}: expected integer between {lo} and {hi}.")
        cfg["resolvedMode"] = resolve_api_mode(cfg["apiMode"], cfg["endpoint"])
        return cfg
    except PluginError:
        raise
    except (OSError, ValueError, KeyError, TypeError):
        raise PluginError("Check Plugins -> AI Complete -> Configure.") from None


def _is_markup_language(language):
    return (language or "").strip().lower() in MARKUP_LANGUAGES


def _strip_think_blocks(text, language=""):
    # Only strip reasoning blocks at the start of the completion so legitimate
    # <think> / </think> tags inside HTML, XML, JSX, or code literals survive.
    while True:
        trimmed = text.lstrip(" \t\n")
        if not trimmed[:7].lower() == "<think>":
            break
        rest = trimmed[7:]
        m_close = _THINK_CLOSE_RE.search(rest)
        if not m_close:
            if not rest.strip():
                return text
            if _is_markup_language(language) and "<" in rest:
                return text
            return ""
        after = rest[m_close.end() :].lstrip("\n")
        if not after.strip():
            if _is_markup_language(language):
                return text
            return ""
        text = after
    trimmed = text.lstrip(" \t\n")
    if trimmed[:8].lower() == "</think>":
        after = trimmed[8:].lstrip("\n")
        if after.strip():
            return after
    return text


def _strip_markdown_fences(text):
    # Strip markdown code fences if a chat model wrapped the completion.
    stripped = text.strip()
    if not stripped.startswith("```"):
        return text
    lines = stripped.split("\n")
    if len(lines) == 1:
        if stripped.endswith("```") and len(stripped) >= 6:
            return stripped[3:-3].strip()
        return ""
    if lines[-1].strip() == "```":
        return "\n".join(lines[1:-1])
    # Handle truncated fences where max_tokens cut off the closing ```.
    return "\n".join(lines[1:])


def _trim_leading_prefix_overlap(text, prefix, allow_partial_ident=False):
    if not text or not prefix:
        return text
    cur_line = prefix.rsplit("\n", 1)[-1]
    trimmed_cur = cur_line.lstrip(" \t")
    if len(trimmed_cur) < 2:
        return text
    if text.startswith(cur_line):
        return text[len(cur_line) :]
    if text.startswith(trimmed_cur):
        return text[len(trimmed_cur) :]
    if not allow_partial_ident:
        return text
    i = len(cur_line)
    while i > 0 and (cur_line[i - 1].isascii() and (cur_line[i - 1].isalnum() or cur_line[i - 1] == "_")):
        i -= 1
    ident = cur_line[i:]
    if len(ident) >= 3 and text.startswith(ident) and len(text) > len(ident):
        return text[len(ident) :]
    return text


def _excess_closing(text, opener, closer):
    return text.count(closer) - text.count(opener)


def _is_balanced_closer(ch, text):
    if ch == ")":
        return _excess_closing(text, "(", ")") <= 0
    if ch == "]":
        return _excess_closing(text, "[", "]") <= 0
    if ch == "}":
        return _excess_closing(text, "{", "}") <= 0
    return False


def _trim_trailing_suffix_overlap(text, suffix):
    if not text or not suffix:
        return text
    if "\n" in suffix:
        first_suffix, rest_suffix = suffix.split("\n", 1)
        has_suffix_nl = True
    else:
        first_suffix, rest_suffix = suffix, ""
        has_suffix_nl = False

    if first_suffix:
        max_len = min(len(text), len(first_suffix))
        for k in range(max_len, 0, -1):
            ov = first_suffix[:k]
            if not text.endswith(ov):
                continue
            if k == 1 and ov != first_suffix and ov not in ")]};,\"'`":
                continue
            if _is_balanced_closer(ov[0], text):
                continue
            text = text[:-k]
            break

    if has_suffix_nl and "\n" in text:
        text_lines = text.split("\n")
        suffix_lines = rest_suffix.split("\n")
        max_overlap = min(len(text_lines) - 1, len(suffix_lines))
        for m in range(max_overlap, 0, -1):
            tail = text_lines[-m:]
            if tail != suffix_lines[:m] or not any(line.strip() for line in tail):
                continue
            tail_joined = "\n".join(tail)
            safe = True
            for opener, closer in (("(", ")"), ("[", "]"), ("{", "}")):
                tail_closers = tail_joined.count(closer)
                tail_openers = tail_joined.count(opener)
                if tail_closers > tail_openers and _excess_closing(text, opener, closer) < (tail_closers - tail_openers):
                    safe = False
                    break
            if not safe:
                continue
            text = "\n".join(text_lines[:-m])
            break
    return text


def sanitize_completion_text(text, prefix="", suffix="", mode="chat", language="", cursor_marker=""):
    if not isinstance(text, str):
        return ""
    text = text.replace("\r\n", "\n").replace("\r", "\n")
    text = _strip_think_blocks(text, language=language)
    for tok in LEAKED_FIM_TOKENS:
        text = text.replace(tok, "")
    if cursor_marker:
        text = text.replace(cursor_marker, "")
    text = _strip_markdown_fences(text)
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
    text = _trim_leading_prefix_overlap(text, prefix, allow_partial_ident=(mode == "chat"))
    # Trim trailing whitespace-only lines and cap line count.
    lines = text.split("\n")
    if len(lines) > MAX_INLINE_COMPLETION_LINES:
        lines = lines[:MAX_INLINE_COMPLETION_LINES]
    while lines and not lines[-1].strip():
        lines.pop()
    text = "\n".join(lines)
    # Avoid duplicating immediate suffix on the same line (e.g. closing ')' or ';')
    # or redundant closing lines that already follow the cursor.
    text = _trim_trailing_suffix_overlap(text, suffix)
    if not text.strip():
        return ""
    encoded = text.encode("utf-8")
    if len(encoded) > MAX_INLINE_COMPLETION_TEXT:
        text = encoded[:MAX_INLINE_COMPLETION_TEXT].decode("utf-8", "ignore")
    return text


def _extract_error_detail(raw, api_key=""):
    try:
        parsed = json.loads(raw)
    except (ValueError, TypeError):
        return ""
    if not isinstance(parsed, dict):
        return ""
    msg = ""
    err = parsed.get("error")
    if isinstance(err, str):
        msg = err
    elif isinstance(err, dict) and isinstance(err.get("message"), str):
        msg = err["message"]
    if not msg:
        for field in ("message", "detail"):
            val = parsed.get(field)
            if isinstance(val, str) and val:
                msg = val
                break
    if not msg:
        return ""
    if api_key:
        msg = msg.replace(api_key, "[redacted]")
    msg = " ".join(ch for ch in "".join(" " if unicodedata.category(c) == "Cc" else c for c in msg).split())
    if len(msg) > 160:
        msg = msg[:160] + "…"
    return msg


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
        hint = hints.get(status, "AI service error.")
        if status in (400, 404) and cfg.get("apiMode") == "fim":
            lower_path = path.rstrip("/").lower()
            if lower_path.endswith("/chat/completions") or lower_path.endswith("/api/chat"):
                hint += " Endpoint looks like a chat API; set api-mode to 'auto' or 'chat'."
        detail = _extract_error_detail(raw, cfg.get("apiKey", ""))
        if detail:
            raise PluginError(f"HTTP {status}: {hint} ({detail})")
        raise PluginError(f"HTTP {status}: {hint}")
    if len(raw) > MAX_RESPONSE:
        raise PluginError("AI response exceeds 512 KiB.")
    try:
        return json.loads(raw)
    except (ValueError, TypeError):
        raise PluginError("AI service returned an invalid JSON response.") from None


def _safe_base_name(path_value):
    if not isinstance(path_value, str) or not path_value:
        return ""
    base = posixpath.basename(path_value.replace("\\", "/"))
    if not base or base in (".", "/") or len(base) > 120:
        return ""
    if any(unicodedata.category(c) == "Cc" for c in base):
        return ""
    return base


def _has_non_empty(mapping, *keys):
    if not isinstance(mapping, dict):
        return False
    for key in keys:
        val = mapping.get(key)
        if isinstance(val, str) and val.strip():
            return True
    return False


def _extract_choices(data, mode, is_ollama_generate):
    raw_texts = []
    reasoning_exhausted = False
    if mode == "fim" and is_ollama_generate:
        resp = data.get("response", "")
        if isinstance(resp, str) and resp:
            raw_texts.append(resp)
        elif _has_non_empty(data, "thinking", "reasoning"):
            if data.get("done_reason") == "length":
                reasoning_exhausted = True
        return raw_texts, reasoning_exhausted

    if mode == "fim":
        for choice in data.get("choices") or []:
            if isinstance(choice, dict):
                txt = choice.get("text", "")
                if isinstance(txt, str) and txt:
                    raw_texts.append(txt)
        return raw_texts, False

    choices = data.get("choices") or []
    if choices:
        for choice in choices:
            if not isinstance(choice, dict):
                continue
            msg = choice.get("message")
            if not isinstance(msg, dict):
                continue
            content = msg.get("content", "")
            if isinstance(content, str) and content.strip():
                raw_texts.append(content)
            elif _has_non_empty(msg, "reasoning_content", "reasoning", "thinking"):
                if choice.get("finish_reason") == "length":
                    reasoning_exhausted = True
        return raw_texts, reasoning_exhausted

    msg = data.get("message")
    if isinstance(msg, dict):
        content = msg.get("content", "")
        if isinstance(content, str) and content.strip():
            raw_texts.append(content)
        elif _has_non_empty(msg, "thinking", "reasoning_content", "reasoning"):
            if data.get("done_reason") == "length":
                reasoning_exhausted = True
    return raw_texts, reasoning_exhausted


def request_inline_completion(cfg, ctx, cancel_token=None):
    prefix = ctx.get("prefix", "")
    suffix = ctx.get("suffix", "")
    language = ctx.get("language", "") or "code"
    resolved_mode = cfg.get("resolvedMode") or resolve_api_mode(cfg.get("apiMode", "auto"), cfg["endpoint"])
    url_path = urllib.parse.urlsplit(cfg["endpoint"]).path.rstrip("/").lower()
    is_ollama_generate = url_path.endswith("/api/generate")
    is_ollama_chat = url_path.endswith("/api/chat")

    cursor_marker = ""
    if resolved_mode == "fim":
        if is_ollama_generate:
            payload = {
                "model": cfg["model"],
                "prompt": prefix,
                "stream": False,
                "options": {"num_predict": cfg["maxTokens"], "temperature": 0.1},
            }
            if suffix:
                payload["suffix"] = suffix
            data = post_json(cfg, payload, cancel_token=cancel_token)
        else:
            payload = {
                "model": cfg["model"],
                "prompt": prefix,
                "max_tokens": cfg["maxTokens"],
                "temperature": 0.1,
                "stream": False,
            }
            if suffix:
                payload["suffix"] = suffix
            data = post_json(cfg, payload, cancel_token=cancel_token)
    else:
        cursor_marker = "<|CURSOR|>"
        if cursor_marker in prefix or cursor_marker in suffix:
            cursor_marker = "<|SUNBOOK_CURSOR|>"
        base_name = _safe_base_name(ctx.get("path", ""))
        file_hint = f" (file: {base_name})" if base_name else ""
        system = (
            f"You are an inline code completion engine for {language}{file_hint}. "
            f"Output ONLY the exact code to insert at {cursor_marker}. "
            f"Do not repeat code already before or after {cursor_marker}. "
            "Do not include markdown code fences, commentary, or explanations."
        )
        messages = [
            {"role": "system", "content": system},
            {"role": "user", "content": f"{prefix}{cursor_marker}{suffix}"},
        ]
        if is_ollama_chat:
            payload = {
                "model": cfg["model"],
                "stream": False,
                "messages": messages,
                "options": {"num_predict": cfg["maxTokens"], "temperature": 0.1},
            }
        else:
            payload = {
                "model": cfg["model"],
                "stream": False,
                "temperature": 0.1,
                "max_tokens": cfg["maxTokens"],
                "messages": messages,
            }
        data = post_json(cfg, payload, cancel_token=cancel_token)

    raw_texts, reasoning_exhausted = _extract_choices(data, resolved_mode, is_ollama_generate)
    items = []
    seen = set()
    for raw in raw_texts:
        cleaned = sanitize_completion_text(
            raw,
            prefix=prefix,
            suffix=suffix,
            mode=resolved_mode,
            language=ctx.get("language", ""),
            cursor_marker=cursor_marker,
        )
        if not cleaned or cleaned in seen:
            continue
        seen.add(cleaned)
        items.append({"text": cleaned})
        if len(items) >= MAX_INLINE_COMPLETION_ITEMS:
            break
    if not items and reasoning_exhausted:
        raise PluginError(
            "Model used all output tokens on reasoning before emitting code; "
            "increase Maximum Output Tokens or use a non-reasoning/FIM model."
        )
    return items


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


def _format_mode_display(cfg):
    if cfg["apiMode"] == "auto":
        return f"auto ({cfg['resolvedMode']})"
    return cfg["apiMode"]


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
        self.test_result_key = ""

    def _cache_key(self, cfg, ctx):
        h = hashlib.sha256()
        for part in (
            cfg["endpoint"],
            cfg["resolvedMode"],
            cfg["model"],
            str(cfg["maxTokens"]),
            ctx.get("language", ""),
            _safe_base_name(ctx.get("path", "")),
            ctx.get("prefix", "")[-1024:],
            ctx.get("suffix", "")[:256],
        ):
            h.update(part.encode("utf-8"))
            h.update(b"\0")
        return h.hexdigest()

    def _config_fingerprint(self, cfg):
        h = hashlib.sha256()
        for part in (
            cfg["endpoint"],
            cfg["apiMode"],
            cfg["resolvedMode"],
            cfg["model"],
            cfg["apiKey"],
            str(cfg["maxTokens"]),
            str(cfg["timeoutSeconds"]),
        ):
            h.update(part.encode("utf-8"))
            h.update(b"\0")
        return h.hexdigest()

    def _cache_get(self, key):
        if key in self.cache:
            self.cache.move_to_end(key)
            return list(self.cache[key])
        return None

    def _cache_put(self, key, items):
        if not items:
            return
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
                if not cancelled and err_msg is None and items:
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
        manual_trigger = str(ctx.get("triggerKind", "")).lower() == "manual"

        stale_cancel = None
        start_worker = False
        cached = None
        with self.lock:
            if req_id and req_id == self.active_req_id:
                if not self.active_done:
                    return {"pending": True}
                err = self.active_error
                items = list(self.active_items)
                if err is not None:
                    raise PluginError(err)
                return {"inlineCompletion": {"items": items}}
            if not manual_trigger:
                cached = self._cache_get(key)
            if cached is not None:
                if req_id:
                    self.active_req_id = req_id
                    self.active_done = True
                    self.active_items = list(cached)
                    self.active_error = None
                    self.pending_job = None
                    if self.in_flight_cancel is not None and self.in_flight_req_id != req_id:
                        stale_cancel = self.in_flight_cancel
            else:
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
        fp = self._config_fingerprint(cfg)
        with self.lock:
            if self.test_result is not None:
                if self.test_result_key == fp:
                    res = self.test_result
                    self.test_result = None
                    self.test_result_key = ""
                    return res
                self.test_result = None
                self.test_result_key = ""
            if self.test_running:
                return {"pending": True, "body": f"Testing {cfg['endpoint']} ({cfg['model']})..."}
            self.test_running = True

        cfg_copy = dict(cfg)

        def worker():
            started = time.monotonic()
            try:
                probe_ctx = {
                    "path": "probe.go",
                    "language": "go",
                    "prefix": "func add(a, b int) int {\n\treturn ",
                    "suffix": "\n}",
                }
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
                        f"Mode: {_format_mode_display(cfg_copy)}\n"
                        f"Model: {cfg_copy['model']}\n"
                        f"Max Tokens: {cfg_copy['maxTokens']}\n"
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
                    "body": (
                        f"Connection test failed ({elapsed_ms} ms)\n"
                        f"Endpoint: {cfg_copy['endpoint']}\n"
                        f"Mode: {_format_mode_display(cfg_copy)}\n"
                        f"Model: {cfg_copy['model']}\n"
                        f"{msg}"
                    ),
                }
            with self.lock:
                self.test_running = False
                self.test_result = res
                self.test_result_key = fp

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
