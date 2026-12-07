"""SunBook plugin API v1. Python 3.9+, standard library only.

stdout is reserved for JSON-RPC. Use stderr for diagnostic logging.
Document edit offsets are UTF-8 bytes in the supplied immutable snapshot.
The host filters inherited environment variables and supplies disposable HOME
and TMPDIR directories. macOS denies networking unless declared in plugin.json.
"""
import json
import sys
import unicodedata

API_VERSION = 1
MAX_MESSAGE = 4 * 1024 * 1024
MAX_TERMINAL_TEXT = 256 * 1024
MAX_INLINE_COMPLETION_TEXT = 8 * 1024
MAX_INLINE_COMPLETION_LINES = 32
MAX_INLINE_COMPLETION_ITEMS = 3
MAX_POPOVER_TABS = 8
MAX_POPOVER_TITLE_BYTES = 120
MAX_POPOVER_TITLE_COLS = 80
MAX_POPOVER_SUBTITLE_BYTES = 160
MAX_POPOVER_SUBTITLE_COLS = 120
MAX_POPOVER_FOOTER_BYTES = 160
MAX_POPOVER_FOOTER_COLS = 120
MAX_POPOVER_TAB_ID_BYTES = 64
MAX_POPOVER_TAB_ID_COLS = 64
MAX_POPOVER_TAB_TITLE_BYTES = 96
MAX_POPOVER_TAB_TITLE_COLS = 24
MAX_POPOVER_TEXT = 256 * 1024
MAX_POPOVER_TOTAL_TEXT = 512 * 1024
STATUS_BAR_TONES = ("", "normal", "muted", "accent", "success", "warning", "danger")


def _display_width(value):
    width = 0
    for ch in value:
        cat = unicodedata.category(ch)
        if cat in ("Mn", "Me", "Cc", "Cf"):
            continue
        if unicodedata.east_asian_width(ch) in ("W", "F"):
            width += 2
        else:
            width += 1
    return width


def _valid_status_bar_text(value, max_bytes, max_cols=None):
    if not isinstance(value, str) or len(value.encode("utf-8")) > max_bytes:
        return False
    for ch in value:
        cat = unicodedata.category(ch)
        if cat in ("Cc", "Cf"):
            return False
    if max_cols is not None and _display_width(value) > max_cols:
        return False
    return True


def _valid_inline_completion_text(value):
    if not isinstance(value, str) or "\0" in value:
        return False
    normalized = value.replace("\r\n", "\n").replace("\r", "\n")
    if len(normalized.encode("utf-8")) > MAX_INLINE_COMPLETION_TEXT:
        return False
    if normalized.count("\n") + 1 > MAX_INLINE_COMPLETION_LINES:
        return False
    for ch in normalized:
        cat = unicodedata.category(ch)
        if cat == "Cf":
            return False
        if cat == "Cc" and ch not in ("\n", "\t"):
            return False
    return True


class PluginError(Exception):
    def __init__(self, message, code=-32000):
        super().__init__(message)
        self.code = code


def selected_text(document, selection):
    raw = document["text"].encode("utf-8")
    start, end = sorted((selection["anchor"], selection["head"]))
    if start < 0 or end > len(raw):
        raise PluginError("Selection outside document")
    return raw[start:end].decode("utf-8"), start, end


class Plugin:
    def __init__(self, commands):
        self.commands = commands
        self.initialized = False
        self.capabilities = set()
        self.settings = {}
        self.terminals = []
        self.inline_completion = None
        self.workspace = None
        self.host_metrics = None
        self.host_metrics_error = ""
        self.network_proxy = ""

    def dispatch(self, method, params):
        if method == "initialize":
            if params.get("protocolVersion") != API_VERSION:
                raise PluginError("Unsupported protocol", -32602)
            self.initialized = True
            self.capabilities = set(params.get("capabilities", []))
            return {"protocolVersion": API_VERSION}
        if not self.initialized:
            raise PluginError("Initialize first", -32002)
        if method == "ping":
            return {}
        if method == "execute":
            command = params.get("command")
            if command not in self.commands:
                raise PluginError("Unknown command", -32601)
            settings = params.get("settings", {})
            if not isinstance(settings, dict):
                raise PluginError("settings must be an object", -32602)
            terminals = params.get("terminals", [])
            if not isinstance(terminals, list) or any(not isinstance(item, dict) for item in terminals):
                raise PluginError("terminals must be an array of objects", -32602)
            inline_ctx = params.get("inlineCompletion")
            if inline_ctx is not None and not isinstance(inline_ctx, dict):
                raise PluginError("inlineCompletion must be an object", -32602)
            workspace_ctx = params.get("workspace")
            if workspace_ctx is not None and not isinstance(workspace_ctx, dict):
                raise PluginError("workspace must be an object", -32602)
            host_metrics = params.get("hostMetrics")
            if host_metrics is not None and not isinstance(host_metrics, dict):
                raise PluginError("hostMetrics must be an object", -32602)
            host_metrics_error = params.get("hostMetricsError", "")
            if host_metrics_error is not None and not isinstance(host_metrics_error, str):
                raise PluginError("hostMetricsError must be a string", -32602)
            network_proxy = params.get("networkProxy", "")
            if network_proxy is not None and not isinstance(network_proxy, str):
                raise PluginError("networkProxy must be a string", -32602)
            self.settings = dict(settings)
            self.terminals = [dict(item) for item in terminals]
            self.inline_completion = dict(inline_ctx) if inline_ctx is not None else None
            self.workspace = dict(workspace_ctx) if workspace_ctx is not None else None
            self.host_metrics = dict(host_metrics) if host_metrics is not None else None
            self.host_metrics_error = host_metrics_error or ""
            self.network_proxy = network_proxy or ""
            result = self.commands[command](params.get("document"))
            if not isinstance(result, dict):
                raise PluginError("Command must return a result object")
            if "pending" in result and type(result["pending"]) is not bool:
                raise PluginError("pending must be a boolean")
            for key, limit in (("title", 200), ("message", 4096), ("body", 256 * 1024)):
                if key in result and (not isinstance(result[key], str)
                                      or len(result[key].encode("utf-8")) > limit):
                    raise PluginError(f"{key} exceeds the host's text limit")
            if "edits" in result and (not isinstance(result["edits"], list)
                                      or len(result["edits"]) > 10000):
                raise PluginError("edits must be an array of at most 10000 changes")
            if "preview" in result:
                preview = result["preview"]
                if "preview.markdown" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports split Markdown previews.")
                if isinstance(preview, dict) and preview.get("mode") == "static":
                    if "preview.markdown.static" not in self.capabilities:
                        raise PluginError("Update SunBook to support read-only explanation splits.")
                    if result.get("edits"):
                        raise PluginError("Static previews cannot propose document edits")
                if (not isinstance(preview, dict) or preview.get("mode", "") not in ("", "static") or preview.get("kind") != "markdown"
                        or not isinstance(preview.get("text"), str)
                        or len(preview["text"].encode("utf-8")) > 1024 * 1024
                        or "\0" in preview["text"]):
                    raise PluginError("preview must contain Markdown text up to 1 MiB without NUL")
            if "popover" in result:
                pop = result["popover"]
                if "popover.v1" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports floating plugin popovers.")
                if (result.get("edits") or result.get("preview") is not None
                        or result.get("terminal") is not None or result.get("inlineCompletion") is not None):
                    raise PluginError("Popover cannot be combined with edits, preview, terminal or inlineCompletion")
                if not isinstance(pop, dict):
                    raise PluginError("popover must be an object")
                if pop.get("anchor", "") not in ("", "statusBar"):
                    raise PluginError("popover.anchor must be statusBar")
                for field, limit, max_cols in (
                    ("title", MAX_POPOVER_TITLE_BYTES, MAX_POPOVER_TITLE_COLS),
                    ("subtitle", MAX_POPOVER_SUBTITLE_BYTES, MAX_POPOVER_SUBTITLE_COLS),
                    ("footer", MAX_POPOVER_FOOTER_BYTES, MAX_POPOVER_FOOTER_COLS),
                ):
                    val = pop.get(field)
                    if val is not None and not _valid_status_bar_text(val, limit, max_cols):
                        raise PluginError(
                            f"popover.{field} must be single-line UTF-8 up to {limit} bytes and {max_cols} columns without control characters"
                        )
                for field, upper in (("width", 120), ("maxHeight", 60), ("refreshSeconds", 300)):
                    val = pop.get(field)
                    if val is not None and (type(val) is not int or not 0 <= val <= upper):
                        raise PluginError(f"popover.{field} must be an integer between 0 and {upper}")
                tabs = pop.get("tabs")
                if tabs is not None:
                    if not isinstance(tabs, list) or len(tabs) > MAX_POPOVER_TABS:
                        raise PluginError(f"popover.tabs must be an array of at most {MAX_POPOVER_TABS} entries")
                    seen_ids = set()
                    total_bytes = 0
                    for tab in tabs:
                        if not isinstance(tab, dict):
                            raise PluginError("popover.tabs entries must be objects")
                        tid = tab.get("id")
                        ttitle = tab.get("title")
                        ttext = tab.get("text")
                        if not isinstance(tid, str) or not tid.strip() or not _valid_status_bar_text(tid, MAX_POPOVER_TAB_ID_BYTES, MAX_POPOVER_TAB_ID_COLS) or tid in seen_ids:
                            raise PluginError("popover.tabs contains an invalid or duplicate tab id")
                        seen_ids.add(tid)
                        if not isinstance(ttitle, str) or not ttitle.strip() or not _valid_status_bar_text(ttitle, MAX_POPOVER_TAB_TITLE_BYTES, MAX_POPOVER_TAB_TITLE_COLS):
                            raise PluginError(
                                f"popover.tabs title must be non-empty single-line UTF-8 up to {MAX_POPOVER_TAB_TITLE_BYTES} bytes and {MAX_POPOVER_TAB_TITLE_COLS} columns"
                            )
                        if tab.get("kind", "") not in ("", "markdown"):
                            raise PluginError("popover.tabs kind must be markdown")
                        if (not isinstance(ttext, str)
                                or len(ttext.encode("utf-8")) > MAX_POPOVER_TEXT
                                or "\0" in ttext):
                            raise PluginError("popover.tabs text must be UTF-8 up to 256 KiB without NUL")
                        total_bytes += len(ttext.encode("utf-8"))
                        if total_bytes > MAX_POPOVER_TOTAL_TEXT:
                            raise PluginError("popover.tabs total text exceeds 512 KiB")
                    active_tab = pop.get("activeTab")
                    if active_tab is not None and active_tab != "" and active_tab not in seen_ids:
                        raise PluginError("popover.activeTab does not match any tab id")
                if not tabs:
                    if pop.get("kind", "") not in ("", "markdown"):
                        raise PluginError("popover.kind must be markdown")
                    ptext = pop.get("text", "")
                    if (not isinstance(ptext, str)
                            or len(ptext.encode("utf-8")) > MAX_POPOVER_TEXT
                            or "\0" in ptext):
                        raise PluginError("popover.text must be UTF-8 up to 256 KiB without NUL")
                    if pop.get("activeTab"):
                        raise PluginError("popover.activeTab requires tabs")
            if "terminal" in result:
                terminal = result["terminal"]
                if "terminal.write.v1" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports sending text to terminals.")
                if result.get("edits") or result.get("preview") is not None:
                    raise PluginError("Terminal actions cannot be combined with document edits or previews")
                if not isinstance(terminal, dict):
                    raise PluginError("terminal must be an object")
                text = terminal.get("text")
                if (not isinstance(text, str) or not text
                        or len(text.encode("utf-8")) > MAX_TERMINAL_TEXT
                        or "\0" in text):
                    raise PluginError("terminal.text must be non-empty UTF-8 text up to 256 KiB without NUL")
                agent_text = terminal.get("agentText")
                if agent_text is not None and (not isinstance(agent_text, str)
                                               or len(agent_text.encode("utf-8")) > MAX_TERMINAL_TEXT
                                               or "\0" in agent_text):
                    raise PluginError("terminal.agentText must be UTF-8 text up to 256 KiB without NUL")
                terminal_id = terminal.get("terminalId", 0)
                if type(terminal_id) is not int or terminal_id < 0:
                    raise PluginError("terminal.terminalId must be a non-negative integer")
                agent_ids = terminal.get("agentTerminalIds")
                if agent_ids is not None and (not isinstance(agent_ids, list) or len(agent_ids) > 64
                                              or any(type(item) is not int or item <= 0 for item in agent_ids)):
                    raise PluginError("terminal.agentTerminalIds must be an array of at most 64 positive integers")
                for flag in ("submit", "focus", "chooseTarget", "startIfNeeded"):
                    if flag in terminal and type(terminal[flag]) is not bool:
                        raise PluginError(f"terminal.{flag} must be a boolean")
                if "bracketedPaste" in terminal and terminal["bracketedPaste"] is not None and type(terminal["bracketedPaste"]) is not bool:
                    raise PluginError("terminal.bracketedPaste must be a boolean")
                if terminal.get("targetMode", "") not in ("", "auto", "agent", "shell"):
                    raise PluginError("terminal.targetMode must be auto, agent or shell")
            if "statusBar" in result:
                sb = result["statusBar"]
                if "statusbar.v1" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports plugin status bar items.")
                if not isinstance(sb, dict):
                    raise PluginError("statusBar must be an object")
                if "text" not in sb or not _valid_status_bar_text(sb["text"], 160):
                    raise PluginError("statusBar.text must be single-line UTF-8 up to 160 bytes without control characters")
                short_text = sb.get("shortText")
                if short_text is not None and not _valid_status_bar_text(short_text, 80):
                    raise PluginError("statusBar.shortText must be single-line UTF-8 up to 80 bytes without control characters")
                tooltip = sb.get("tooltip")
                if tooltip is not None and not _valid_status_bar_text(tooltip, 200):
                    raise PluginError("statusBar.tooltip must be single-line UTF-8 up to 200 bytes without control characters")
                tone = sb.get("tone", "")
                if not isinstance(tone, str) or tone not in STATUS_BAR_TONES:
                    raise PluginError("statusBar.tone must be normal, muted, accent, success, warning or danger")
                interval = sb.get("intervalSeconds")
                if interval is not None and (type(interval) is not int or not 1 <= interval <= 300):
                    raise PluginError("statusBar.intervalSeconds must be an integer between 1 and 300")
            if "inlineCompletion" in result:
                ic = result["inlineCompletion"]
                if "completion.inline.v1" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports inline completion plugins.")
                if (result.get("edits") or result.get("preview") is not None or result.get("popover") is not None
                        or result.get("terminal") is not None or result.get("statusBar") is not None):
                    raise PluginError("inlineCompletion cannot be combined with edits, preview, popover, terminal or statusBar")
                if not isinstance(ic, dict) or not isinstance(ic.get("items"), list):
                    raise PluginError("inlineCompletion.items must be an array")
                if len(ic["items"]) > MAX_INLINE_COMPLETION_ITEMS:
                    raise PluginError(f"inlineCompletion.items allows at most {MAX_INLINE_COMPLETION_ITEMS} entries")
                for item in ic["items"]:
                    if not isinstance(item, dict) or "text" not in item or not _valid_inline_completion_text(item["text"]):
                        raise PluginError("inlineCompletion item text must be UTF-8 up to 8 KiB and 32 lines without control characters")
            return result
        raise PluginError("Unknown method", -32601)

    def run(self):
        while True:
            line = sys.stdin.buffer.readline(MAX_MESSAGE + 1)
            if not line:
                return
            if len(line) > MAX_MESSAGE:
                print("SunBook request exceeds 4 MiB", file=sys.stderr)
                return
            request = None
            try:
                request = json.loads(line)
                if (not isinstance(request, dict) or request.get("jsonrpc") != "2.0"
                        or type(request.get("id")) is not int
                        or not isinstance(request.get("params"), dict)):
                    raise PluginError("Invalid request", -32600)
                result = self.dispatch(request.get("method"), request["params"])
                response = {"jsonrpc": "2.0", "id": request["id"], "result": result}
            except Exception as exc:
                request_id = request.get("id") if isinstance(request, dict) else None
                response = {"jsonrpc": "2.0", "id": request_id,
                            "error": {"code": getattr(exc, "code", -32000),
                                      "message": str(exc).encode("utf-8", "replace")[:2000].decode("utf-8", "ignore")}}
            try:
                data = json.dumps(response, ensure_ascii=False, allow_nan=False).encode("utf-8") + b"\n"
            except (TypeError, ValueError, UnicodeError):
                data = (json.dumps({"jsonrpc": "2.0", "id": response["id"],
                                    "error": {"code": -32603, "message": "Command result is not valid JSON/UTF-8"}}) + "\n").encode()
            if len(data) > MAX_MESSAGE:
                data = (json.dumps({"jsonrpc": "2.0", "id": response["id"],
                                    "error": {"code": -32000, "message": "Result exceeds 4 MiB"}}) + "\n").encode()
            sys.stdout.buffer.write(data)
            sys.stdout.buffer.flush()
