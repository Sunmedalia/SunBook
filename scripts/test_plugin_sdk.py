import importlib.util
import io
import json
import re
from types import SimpleNamespace
from unittest.mock import patch
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("sunbook_plugin", ROOT / "sdk/python/sunbook_plugin.py")
sdk = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sdk)


class PluginSDKTests(unittest.TestCase):
    def test_markdown_preview_requires_capability_and_valid_payload(self):
        plugin = sdk.Plugin({"preview": lambda doc: {"preview": {"kind": "markdown", "text": "# 中文"}}})
        plugin.dispatch("initialize", {"protocolVersion": 1})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "preview"})
        self.assertEqual(plugin.dispatch("ping", {}), {})
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["preview.markdown"]})
        self.assertEqual(plugin.dispatch("execute", {"command": "preview"})["preview"]["text"], "# 中文")
        for bad in ({"kind": "html", "text": "<script>"}, {"kind": "markdown", "text": "bad\0text"}, {"kind": "markdown", "text": "x" * (1024 * 1024 + 1)}):
            plugin.commands["preview"] = lambda doc: {"preview": bad}
            with self.assertRaises(sdk.PluginError):
                plugin.dispatch("execute", {"command": "preview"})
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_static_previews_require_capability_and_reject_edits(self):
        result = {"preview": {"kind": "markdown", "mode": "static", "text": "AI 解释"}}
        plugin = sdk.Plugin({"explain": lambda doc: result})
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["preview.markdown"]})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "explain"})
        plugin.capabilities.add("preview.markdown.static")
        self.assertEqual(plugin.dispatch("execute", {"command": "explain"}), result)
        result["edits"] = [{"start": 0, "end": 0, "text": "patch"}]
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "explain"})
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_schema_version_pattern_accepts_checked_in_example(self):
        schema = json.loads((ROOT / "docs/plugins/manifest-v1.schema.json").read_text())
        pattern = schema["properties"]["version"]["pattern"]
        for manifest_path in (ROOT / "examples").glob("*/plugin.json"):
            manifest = json.loads(manifest_path.read_text())
            self.assertIsNotNone(re.fullmatch(pattern, manifest["version"]))
        self.assertIsNone(re.fullmatch(pattern, "1x0x0"))

    def test_handshake_health_and_command_errors(self):
        plugin = sdk.Plugin({"count": lambda doc: {"message": str(len(doc["text"]))}})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "count"})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("initialize", {"protocolVersion": 2})
        self.assertEqual(plugin.dispatch("initialize", {"protocolVersion": 1}), {"protocolVersion": 1})
        self.assertEqual(plugin.dispatch("ping", {}), {})
        self.assertEqual(plugin.dispatch("execute", {"command": "count", "document": {"text": "中hello"}}), {"message": "6"})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "unknown"})

    def test_utf8_byte_offsets(self):
        selected, start, end = sdk.selected_text({"text": "中hello👩‍💻"}, {"anchor": 8, "head": 3})
        self.assertEqual((selected, start, end), ("hello", 3, 8))
        with self.assertRaises(UnicodeDecodeError):
            sdk.selected_text({"text": "中hello"}, {"anchor": 1, "head": 4})

    def test_command_errors_and_bad_results_keep_the_protocol_alive(self):
        for handler in (lambda doc: {"body": "中" * 300000},
                        lambda doc: {"custom": {1, 2}},
                        lambda doc: {"custom": float("nan")}):
            plugin = sdk.Plugin({"bad": handler})
            requests = [{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": 1}},
                        {"jsonrpc": "2.0", "id": 2, "method": "execute", "params": {"command": "bad"}},
                        {"jsonrpc": "2.0", "id": 3, "method": "ping", "params": {}}]
            incoming = io.BytesIO(b"".join((json.dumps(r) + "\n").encode() for r in requests))
            outgoing = io.BytesIO()
            with patch.object(sdk.sys, "stdin", SimpleNamespace(buffer=incoming)), patch.object(sdk.sys, "stdout", SimpleNamespace(buffer=outgoing)):
                plugin.run()
            responses = [json.loads(line) for line in outgoing.getvalue().splitlines()]
            self.assertIn("error", responses[1])
            self.assertEqual(responses[1]["id"], 2)
            self.assertEqual(responses[2]["result"], {})

    def test_settings_are_per_invocation_and_do_not_change_document(self):
        plugin = sdk.Plugin({"settings": lambda doc: {"message": plugin.settings.get("model", "default")}})
        plugin.dispatch("initialize", {"protocolVersion": 1})
        self.assertEqual(plugin.dispatch("execute", {"command": "settings", "settings": {"model": "custom"}}), {"message": "custom"})
        self.assertEqual(plugin.dispatch("execute", {"command": "settings"}), {"message": "default"})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "settings", "settings": []})
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_pending_configuration_test_result_requires_boolean(self):
        plugin = sdk.Plugin({"test": lambda doc: {"pending": True, "body": "Testing"}})
        plugin.dispatch("initialize", {"protocolVersion": 1})
        self.assertTrue(plugin.dispatch("execute", {"command": "test"})["pending"])
        plugin.commands["test"] = lambda doc: {"pending": "yes"}
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "test"})
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_terminal_action_requires_capability_and_valid_payload(self):
        plugin = sdk.Plugin({"send": lambda doc: {"terminal": {"text": "echo hi", "focus": True}}})
        plugin.dispatch("initialize", {"protocolVersion": 1})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "send"})
        self.assertEqual(plugin.dispatch("ping", {}), {})
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["terminal.write.v1"]})
        got = plugin.dispatch("execute", {
            "command": "send",
            "terminals": [{"id": 2, "active": True, "agent": "claude", "agentName": "Claude Code"}],
        })
        self.assertEqual(got["terminal"]["text"], "echo hi")
        self.assertEqual(plugin.terminals[0]["agent"], "claude")
        # Terminals list resets per invocation.
        plugin.dispatch("execute", {"command": "send"})
        self.assertEqual(plugin.terminals, [])
        for bad in (
            {"text": ""},
            {"text": "bad\0text"},
            {"text": "x" * (256 * 1024 + 1)},
            {"text": "ok", "terminalId": -1},
            {"text": "ok", "agentTerminalIds": [0]},
            {"text": "ok", "agentTerminalIds": [True]},
            {"text": "ok", "agentTerminalIds": list(range(1, 66))},
            {"text": "ok", "targetMode": "bogus"},
            {"text": "ok", "submit": "yes"},
            "not-an-object",
        ):
            plugin.commands["send"] = lambda doc, b=bad: {"terminal": b}
            with self.assertRaises(sdk.PluginError):
                plugin.dispatch("execute", {"command": "send"})
        plugin.commands["send"] = lambda doc: {"terminal": {"text": "ok"}, "edits": [{"start": 0, "end": 0, "text": "x"}]}
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "send"})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "send", "terminals": "bad"})
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_status_bar_result_requires_capability_and_valid_payload(self):
        plugin = sdk.Plugin({"status": lambda doc: {"statusBar": {"text": "CPU 12% · MEM 48%", "shortText": "C:12% M:48%", "tone": "normal", "intervalSeconds": 2}}})
        plugin.dispatch("initialize", {"protocolVersion": 1})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "status"})
        self.assertEqual(plugin.dispatch("ping", {}), {})
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["statusbar.v1"]})
        got = plugin.dispatch("execute", {"command": "status"})
        self.assertEqual(got["statusBar"]["text"], "CPU 12% · MEM 48%")
        for bad in (
            "not-an-object",
            {},
            {"text": "line1\nline2"},
            {"text": "bad\u200bzwsp"},
            {"text": "x" * 161},
            {"text": "ok", "shortText": "x" * 81},
            {"text": "ok", "shortText": "a\tb"},
            {"text": "ok", "tooltip": "x" * 201},
            {"text": "ok", "tone": "neon"},
            {"text": "ok", "intervalSeconds": 0},
            {"text": "ok", "intervalSeconds": 301},
            {"text": "ok", "intervalSeconds": True},
        ):
            plugin.commands["status"] = lambda doc, b=bad: {"statusBar": b}
            with self.assertRaises(sdk.PluginError):
                plugin.dispatch("execute", {"command": "status"})
        # Empty text is allowed to temporarily hide the status bar item.
        plugin.commands["status"] = lambda doc: {"statusBar": {"text": ""}}
        self.assertEqual(plugin.dispatch("execute", {"command": "status"})["statusBar"]["text"], "")
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_inline_completion_requires_capability_and_valid_payload(self):
        plugin = sdk.Plugin({"complete": lambda doc: {"inlineCompletion": {"items": [{"text": "return err\n}"}]}}})
        plugin.dispatch("initialize", {"protocolVersion": 1})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "complete"})
        self.assertEqual(plugin.dispatch("ping", {}), {})
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["completion.inline.v1"]})
        got = plugin.dispatch("execute", {
            "command": "complete",
            "inlineCompletion": {"path": "/app/main.go", "language": "go", "prefix": "if err != nil {\n\t", "suffix": "", "requestId": 7},
        })
        self.assertEqual(got["inlineCompletion"]["items"][0]["text"], "return err\n}")
        self.assertEqual(plugin.inline_completion["requestId"], 7)
        # Context resets per invocation.
        plugin.dispatch("execute", {"command": "complete"})
        self.assertIsNone(plugin.inline_completion)
        for bad in (
            "not-an-object",
            {},
            {"items": "bad"},
            {"items": [{"text": "a"}, {"text": "b"}, {"text": "c"}, {"text": "d"}]},
            {"items": [{}]},
            {"items": [{"text": "bad\x1b[31m"}]},
            {"items": [{"text": "bad\0nul"}]},
            {"items": [{"text": "x" * (8 * 1024 + 1)}]},
            {"items": [{"text": "\n".join(["x"] * 33)}]},
        ):
            plugin.commands["complete"] = lambda doc, b=bad: {"inlineCompletion": b}
            with self.assertRaises(sdk.PluginError):
                plugin.dispatch("execute", {"command": "complete"})
        plugin.commands["complete"] = lambda doc: {"inlineCompletion": {"items": [{"text": "ok"}]}, "edits": [{"start": 0, "end": 0, "text": "x"}]}
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "complete"})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "complete", "inlineCompletion": []})
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_popover_requires_capability_and_valid_payload(self):
        valid_pop = {
            "anchor": "statusBar",
            "title": "System Monitor",
            "subtitle": "local · 10:00:00",
            "width": 62,
            "maxHeight": 20,
            "refreshSeconds": 2,
            "activeTab": "overview",
            "tabs": [
                {"id": "overview", "title": "Overview", "kind": "markdown", "text": "CPU 10%"},
                {"id": "top", "title": "Top 3", "kind": "markdown", "text": "Top 3 CPU"},
            ],
        }
        plugin = sdk.Plugin({"pop": lambda doc: {"popover": valid_pop}})
        plugin.dispatch("initialize", {"protocolVersion": 1})
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "pop"})
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": ["popover.v1"]})
        got = plugin.dispatch("execute", {"command": "pop"})
        self.assertEqual(len(got["popover"]["tabs"]), 2)

        # 24-column boundaries (ASCII, CJK wide, fullwidth, emoji, VS16/VS15, flags, skin tones, combining marks) must succeed.
        for title in (
            "a" * 24,
            "系统监控概览详情指标面板",
            "ＡＢＣＤＥＦＧＨＩＪＫＬ",
            "🔥" * 12,
            "❤️" * 12,
            "❤\ufe0e" * 13,
            "☀️" * 12,
            "🔥\ufe0e" * 12,
            "🇺🇸" * 12,
            "👍🏽" * 12,
            "e\u0301" * 24,
        ):
            plugin.commands["pop"] = lambda doc, t=title: {
                "popover": {"tabs": [{"id": "t", "title": t, "kind": "markdown", "text": "ok"}]}
            }
            res = plugin.dispatch("execute", {"command": "pop"})
            self.assertEqual(res["popover"]["tabs"][0]["title"], title)

        self.assertEqual(sdk._display_width("❤️" * 12), 24)
        self.assertEqual(sdk._display_width("❤️" * 13), 26)
        self.assertEqual(sdk._display_width("🇺🇸"), 2)
        self.assertEqual(sdk._display_width("👍🏽"), 2)
        self.assertEqual(sdk._display_width("a" * 24 + "\u0897"), 25)

        for bad in (
            "not-an-object",
            {"anchor": "topLeft", "text": "x"},
            {"title": "line1\nline2", "text": "x"},
            {"title": "x" * 81, "text": "x"},
            {"subtitle": "x" * 121, "text": "x"},
            {"footer": "x" * 121, "text": "x"},
            {"width": 121, "text": "x"},
            {"maxHeight": 61, "text": "x"},
            {"refreshSeconds": 301, "text": "x"},
            {"refreshSeconds": True, "text": "x"},
            {"activeTab": "missing", "text": "x"},
            {"tabs": [{"id": "a", "title": "A", "text": "1"}, {"id": "a", "title": "B", "text": "2"}]},
            {"tabs": [{"id": "a", "title": "a" * 25, "text": "1"}]},
            {"tabs": [{"id": "a", "title": "系统监控概览详情指标面板!", "text": "1"}]},
            {"tabs": [{"id": "a", "title": "系统监控概览详情指标面板项", "text": "1"}]},
            {"tabs": [{"id": "a", "title": "ＡＢＣＤＥＦＧＨＩＪＫＬa", "text": "1"}]},
            {"tabs": [{"id": "a", "title": "🔥" * 13, "text": "1"}]},
            {"tabs": [{"id": "a", "title": "❤️" * 13, "text": "1"}]},
            {"tabs": [{"id": "a", "title": "☀️" * 13, "text": "1"}]},
            {"tabs": [{"id": "a", "title": "🇺🇸" * 12 + "a", "text": "1"}]},
            {"tabs": [{"id": "a", "title": "👍🏽" * 13, "text": "1"}]},
            {"tabs": [{"id": "a", "title": "a" * 24 + "\u0897", "text": "1"}]},
            {"tabs": [{"id": "a", "title": "e\u0301" * 25, "text": "1"}]},
            {"tabs": [{"id": "a", "title": "A", "kind": "html", "text": "1"}]},
            {"tabs": [{"id": "a", "title": "A", "text": "bad\0nul"}]},
            {"tabs": [{"id": "a", "title": "A", "text": "1"}], "activeTab": "missing"},
        ):
            plugin.commands["pop"] = lambda doc, b=bad: {"popover": b}
            with self.assertRaises(sdk.PluginError):
                plugin.dispatch("execute", {"command": "pop"})
        plugin.commands["pop"] = lambda doc: {"popover": valid_pop, "edits": [{"start": 0, "end": 0, "text": "x"}]}
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "pop"})

        seen_manual = []
        plugin.commands["check"] = lambda doc: (seen_manual.append(plugin.manual_refresh) or {"message": "ok"})
        plugin.dispatch("execute", {"command": "check", "manualRefresh": True})
        plugin.dispatch("execute", {"command": "check"})
        self.assertEqual(seen_manual, [True, False])
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "check", "manualRefresh": "yes"})
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_vendored_example_sdk_matches(self):
        canonical = (ROOT / "sdk/python/sunbook_plugin.py").read_bytes()
        for vendored in (ROOT / "examples").glob("*/sunbook_plugin.py"):
            with self.subTest(plugin=vendored.parent.name):
                self.assertEqual(canonical, vendored.read_bytes())


if __name__ == "__main__":
    unittest.main()
