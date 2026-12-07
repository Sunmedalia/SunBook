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


_EXTENDED_PICTOGRAPHIC_RANGES = (
    (0x00A9, 0x00A9), (0x00AE, 0x00AE), (0x203C, 0x203C), (0x2049, 0x2049),
    (0x2122, 0x2122), (0x2139, 0x2139), (0x2194, 0x2199), (0x21A9, 0x21AA),
    (0x231A, 0x231B), (0x2328, 0x2328), (0x2388, 0x2388), (0x23CF, 0x23CF),
    (0x23E9, 0x23F3), (0x23F8, 0x23FA), (0x24C2, 0x24C2), (0x25AA, 0x25AB),
    (0x25B6, 0x25B6), (0x25C0, 0x25C0), (0x25FB, 0x25FE), (0x2600, 0x2605),
    (0x2607, 0x2612), (0x2614, 0x2685), (0x2690, 0x2705), (0x2708, 0x2712),
    (0x2714, 0x2714), (0x2716, 0x2716), (0x271D, 0x271D), (0x2721, 0x2721),
    (0x2728, 0x2728), (0x2733, 0x2734), (0x2744, 0x2744), (0x2747, 0x2747),
    (0x274C, 0x274C), (0x274E, 0x274E), (0x2753, 0x2755), (0x2757, 0x2757),
    (0x2763, 0x2767), (0x2795, 0x2797), (0x27A1, 0x27A1), (0x27B0, 0x27B0),
    (0x27BF, 0x27BF), (0x2934, 0x2935), (0x2B05, 0x2B07), (0x2B1B, 0x2B1C),
    (0x2B50, 0x2B50), (0x2B55, 0x2B55), (0x3030, 0x3030), (0x303D, 0x303D),
    (0x3297, 0x3297), (0x3299, 0x3299), (0x1F000, 0x1F0FF), (0x1F10D, 0x1F10F),
    (0x1F12F, 0x1F12F), (0x1F16C, 0x1F171), (0x1F17E, 0x1F17F), (0x1F18E, 0x1F18E),
    (0x1F191, 0x1F19A), (0x1F1AD, 0x1F1E5), (0x1F201, 0x1F20F), (0x1F21A, 0x1F21A),
    (0x1F22F, 0x1F22F), (0x1F232, 0x1F23A), (0x1F23C, 0x1F23F), (0x1F249, 0x1F3FA),
    (0x1F400, 0x1F53D), (0x1F546, 0x1F64F), (0x1F680, 0x1F6FF), (0x1F774, 0x1F77F),
    (0x1F7D5, 0x1F7FF), (0x1F80C, 0x1F80F), (0x1F848, 0x1F84F), (0x1F85A, 0x1F85F),
    (0x1F888, 0x1F88F), (0x1F8AE, 0x1F8FF), (0x1F90C, 0x1F93A), (0x1F93C, 0x1F945),
    (0x1F947, 0x1FAFF), (0x1FC00, 0x1FFFD),
)

_EMOJI_PRESENTATION_RANGES = (
    (0x231A, 0x231B), (0x23E9, 0x23EC), (0x23F0, 0x23F0), (0x23F3, 0x23F3),
    (0x25FD, 0x25FE), (0x2614, 0x2615), (0x2648, 0x2653), (0x267F, 0x267F),
    (0x2693, 0x2693), (0x26A1, 0x26A1), (0x26AA, 0x26AB), (0x26BD, 0x26BE),
    (0x26C4, 0x26C5), (0x26CE, 0x26CE), (0x26D4, 0x26D4), (0x26EA, 0x26EA),
    (0x26F2, 0x26F3), (0x26F5, 0x26F5), (0x26FA, 0x26FA), (0x26FD, 0x26FD),
    (0x2705, 0x2705), (0x270A, 0x270B), (0x2728, 0x2728), (0x274C, 0x274C),
    (0x274E, 0x274E), (0x2753, 0x2755), (0x2757, 0x2757), (0x2795, 0x2797),
    (0x27B0, 0x27B0), (0x27BF, 0x27BF), (0x2B1B, 0x2B1C), (0x2B50, 0x2B50),
    (0x2B55, 0x2B55), (0x1F004, 0x1F004), (0x1F0CF, 0x1F0CF), (0x1F18E, 0x1F18E),
    (0x1F191, 0x1F19A), (0x1F1E6, 0x1F1FF), (0x1F201, 0x1F201), (0x1F21A, 0x1F21A),
    (0x1F22F, 0x1F22F), (0x1F232, 0x1F236), (0x1F238, 0x1F23A), (0x1F250, 0x1F251),
    (0x1F300, 0x1F320), (0x1F32D, 0x1F335), (0x1F337, 0x1F37C), (0x1F37E, 0x1F393),
    (0x1F3A0, 0x1F3CA), (0x1F3CF, 0x1F3D3), (0x1F3E0, 0x1F3F0), (0x1F3F4, 0x1F3F4),
    (0x1F3F8, 0x1F43E), (0x1F440, 0x1F440), (0x1F442, 0x1F4FC), (0x1F4FF, 0x1F53D),
    (0x1F54B, 0x1F54E), (0x1F550, 0x1F567), (0x1F57A, 0x1F57A), (0x1F595, 0x1F596),
    (0x1F5A4, 0x1F5A4), (0x1F5FB, 0x1F64F), (0x1F680, 0x1F6C5), (0x1F6CC, 0x1F6CC),
    (0x1F6D0, 0x1F6D2), (0x1F6D5, 0x1F6D7), (0x1F6DC, 0x1F6DF), (0x1F6EB, 0x1F6EC),
    (0x1F6F4, 0x1F6FC), (0x1F7E0, 0x1F7EB), (0x1F7F0, 0x1F7F0), (0x1F90C, 0x1F93A),
    (0x1F93C, 0x1F945), (0x1F947, 0x1F9FF), (0x1FA70, 0x1FA7C), (0x1FA80, 0x1FA88),
    (0x1FA90, 0x1FABD), (0x1FABF, 0x1FAC5), (0x1FACE, 0x1FADB), (0x1FAE0, 0x1FAE8),
    (0x1FAF0, 0x1FAF8),
)

_EAST_ASIAN_WIDE_RANGES = (
    (0x1100, 0x115F), (0x231A, 0x231B), (0x2329, 0x232A), (0x23E9, 0x23EC),
    (0x23F0, 0x23F0), (0x23F3, 0x23F3), (0x25FD, 0x25FE), (0x2614, 0x2615),
    (0x2648, 0x2653), (0x267F, 0x267F), (0x2693, 0x2693), (0x26A1, 0x26A1),
    (0x26AA, 0x26AB), (0x26BD, 0x26BE), (0x26C4, 0x26C5), (0x26CE, 0x26CE),
    (0x26D4, 0x26D4), (0x26EA, 0x26EA), (0x26F2, 0x26F3), (0x26F5, 0x26F5),
    (0x26FA, 0x26FA), (0x26FD, 0x26FD), (0x2705, 0x2705), (0x270A, 0x270B),
    (0x2728, 0x2728), (0x274C, 0x274C), (0x274E, 0x274E), (0x2753, 0x2755),
    (0x2757, 0x2757), (0x2795, 0x2797), (0x27B0, 0x27B0), (0x27BF, 0x27BF),
    (0x2B1B, 0x2B1C), (0x2B50, 0x2B50), (0x2B55, 0x2B55), (0x2E80, 0x2E99),
    (0x2E9B, 0x2EF3), (0x2F00, 0x2FD5), (0x2FF0, 0x2FFB), (0x3000, 0x303E),
    (0x3041, 0x3096), (0x3099, 0x30FF), (0x3105, 0x312F), (0x3131, 0x318E),
    (0x3190, 0x31E3), (0x31F0, 0x321E), (0x3220, 0x3247), (0x3250, 0x4DBF),
    (0x4E00, 0xA48C), (0xA490, 0xA4C6), (0xA960, 0xA97C), (0xAC00, 0xD7A3),
    (0xF900, 0xFAFF), (0xFE10, 0xFE19), (0xFE30, 0xFE52), (0xFE54, 0xFE66),
    (0xFE68, 0xFE6B), (0xFF01, 0xFF60), (0xFFE0, 0xFFE6), (0x16FE0, 0x16FE4),
    (0x16FF0, 0x16FF1), (0x17000, 0x187F7), (0x18800, 0x18CD5), (0x18D00, 0x18D08),
    (0x1AFF0, 0x1AFF3), (0x1AFF5, 0x1AFFB), (0x1AFFD, 0x1AFFE), (0x1B000, 0x1B122),
    (0x1B132, 0x1B132), (0x1B150, 0x1B152), (0x1B155, 0x1B155), (0x1B164, 0x1B167),
    (0x1B170, 0x1B2FB), (0x1F004, 0x1F004), (0x1F0CF, 0x1F0CF), (0x1F18E, 0x1F18E),
    (0x1F191, 0x1F19A), (0x1F200, 0x1F202), (0x1F210, 0x1F23B), (0x1F240, 0x1F248),
    (0x1F250, 0x1F251), (0x1F260, 0x1F265), (0x1F300, 0x1F320), (0x1F32D, 0x1F335),
    (0x1F337, 0x1F37C), (0x1F37E, 0x1F393), (0x1F3A0, 0x1F3CA), (0x1F3CF, 0x1F3D3),
    (0x1F3E0, 0x1F3F0), (0x1F3F4, 0x1F3F4), (0x1F3F8, 0x1F43E), (0x1F440, 0x1F440),
    (0x1F442, 0x1F4FC), (0x1F4FF, 0x1F53D), (0x1F54B, 0x1F54E), (0x1F550, 0x1F567),
    (0x1F57A, 0x1F57A), (0x1F595, 0x1F596), (0x1F5A4, 0x1F5A4), (0x1F5FB, 0x1F64F),
    (0x1F680, 0x1F6C5), (0x1F6CC, 0x1F6CC), (0x1F6D0, 0x1F6D2), (0x1F6D5, 0x1F6D7),
    (0x1F6DC, 0x1F6DF), (0x1F6EB, 0x1F6EC), (0x1F6F4, 0x1F6FC), (0x1F7E0, 0x1F7EB),
    (0x1F7F0, 0x1F7F0), (0x1F90C, 0x1F93A), (0x1F93C, 0x1F945), (0x1F947, 0x1F9FF),
    (0x1FA70, 0x1FA7C), (0x1FA80, 0x1FA88), (0x1FA90, 0x1FABD), (0x1FABF, 0x1FAC5),
    (0x1FACE, 0x1FADB), (0x1FAE0, 0x1FAE8), (0x1FAF0, 0x1FAF8), (0x20000, 0x2FFFD),
    (0x30000, 0x3FFFD),
)

_EXTRA_EXTEND_RANGES = (
    (0x09BE, 0x09BE), (0x09D7, 0x09D7), (0x0B3E, 0x0B3E), (0x0B57, 0x0B57),
    (0x0BBE, 0x0BBE), (0x0BD7, 0x0BD7), (0x0CC2, 0x0CC2), (0x0CD5, 0x0CD6),
    (0x0D3E, 0x0D3E), (0x0D57, 0x0D57), (0x0DCF, 0x0DCF), (0x0DDF, 0x0DDF),
    (0x1B35, 0x1B35), (0x302E, 0x302F), (0xFF9E, 0xFF9F), (0x1133E, 0x1133E),
    (0x11357, 0x11357), (0x114B0, 0x114B0), (0x114BD, 0x114BD), (0x115AF, 0x115AF),
    (0x1171E, 0x1171E), (0x11930, 0x11930), (0x1D165, 0x1D165), (0x1D16E, 0x1D172),
    (0x1F3FB, 0x1F3FF),
)


def _in_ranges(cp, ranges):
    lo, hi = 0, len(ranges) - 1
    while lo <= hi:
        mid = (lo + hi) >> 1
        start, end = ranges[mid]
        if cp < start:
            hi = mid - 1
        elif cp > end:
            lo = mid + 1
        else:
            return True
    return False


def _is_extend_cp(ch, cp):
    return unicodedata.category(ch) in ("Mn", "Me") or _in_ranges(cp, _EXTRA_EXTEND_RANGES)


def _is_regional_indicator(cp):
    return 0x1F1E6 <= cp <= 0x1F1FF


def _is_hangul_l(cp):
    return (0x1100 <= cp <= 0x115F) or (0xA960 <= cp <= 0xA97C)


def _is_hangul_v(cp):
    return (0x1160 <= cp <= 0x11A7) or (0xD7B0 <= cp <= 0xD7C6)


def _is_hangul_t(cp):
    return (0x11A8 <= cp <= 0x11FF) or (0xD7CB <= cp <= 0xD7FB)


def _is_hangul_lv(cp):
    return 0xAC00 <= cp <= 0xD7A3 and (cp - 0xAC00) % 28 == 0


def _is_hangul_lvt(cp):
    return 0xAC00 <= cp <= 0xD7A3 and (cp - 0xAC00) % 28 != 0


def _display_width(value):
    width = 0
    n = len(value)
    i = 0
    while i < n:
        ch0 = value[i]
        cp0 = ord(ch0)
        i += 1
        if _is_extend_cp(ch0, cp0) or unicodedata.category(ch0) in ("Cc", "Cf"):
            continue
        if _is_regional_indicator(cp0):
            if i < n and _is_regional_indicator(ord(value[i])):
                i += 1
            while i < n and _is_extend_cp(value[i], ord(value[i])):
                i += 1
            width += 2
            continue
        if _in_ranges(cp0, _EXTENDED_PICTOGRAPHIC_RANGES):
            w = 2 if _in_ranges(cp0, _EMOJI_PRESENTATION_RANGES) else 1
            while i < n and _is_extend_cp(value[i], ord(value[i])):
                cp = ord(value[i])
                if cp == 0xFE0E:
                    w = 1
                elif cp == 0xFE0F:
                    w = 2
                i += 1
            width += w
            continue
        if _is_hangul_l(cp0):
            while i < n and _is_hangul_l(ord(value[i])):
                i += 1
            if i < n:
                cp = ord(value[i])
                if _is_hangul_lv(cp):
                    i += 1
                    while i < n and _is_hangul_v(ord(value[i])):
                        i += 1
                    while i < n and _is_hangul_t(ord(value[i])):
                        i += 1
                elif _is_hangul_lvt(cp):
                    i += 1
                    while i < n and _is_hangul_t(ord(value[i])):
                        i += 1
                elif _is_hangul_v(cp):
                    while i < n and _is_hangul_v(ord(value[i])):
                        i += 1
                    while i < n and _is_hangul_t(ord(value[i])):
                        i += 1
            while i < n and _is_extend_cp(value[i], ord(value[i])):
                i += 1
            width += 2
            continue
        if cp0 == 0x2E3A:
            w = 3
        elif cp0 == 0x2E3B:
            w = 4
        elif _in_ranges(cp0, _EAST_ASIAN_WIDE_RANGES):
            w = 2
        else:
            w = 1
        while i < n and _is_extend_cp(value[i], ord(value[i])):
            i += 1
        width += w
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
