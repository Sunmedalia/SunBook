import io
import json
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import main as mod
import sunbook_plugin as sdk


class SendToTerminalTests(unittest.TestCase):
    def make_ready_plugin(self, caps=None):
        plugin = mod.make_plugin()
        if caps is None:
            caps = ["commands", "document.read", "settings.v1", "terminal.write.v1"]
        plugin.dispatch("initialize", {"protocolVersion": 1, "capabilities": caps})
        return plugin

    def test_requires_terminal_write_capability(self):
        plugin = self.make_ready_plugin(caps=["commands", "document.read"])
        doc = {"path": "/ws/app.go", "version": 1, "text": "hello", "selections": [{"anchor": 0, "head": 5}]}
        with self.assertRaises(sdk.PluginError) as ctx:
            plugin.dispatch("execute", {"command": "send-selection", "document": doc})
        self.assertIn("Update SunBook", str(ctx.exception))
        self.assertEqual(plugin.dispatch("ping", {}), {})

    def test_send_selection_unicode_reverse_and_multi_to_agent_input(self):
        plugin = self.make_ready_plugin()
        text = "第一行\nfmt.Println(\"中 👩‍💻\")\n第三行\n第四行\n"
        raw = text.encode("utf-8")
        line2_start = raw.index(b"fmt.")
        line2_end = raw.index(b"\n", line2_start) + 1  # Trailing newline should not count line 3.
        line4_start = raw.index("第四行".encode("utf-8"))
        line4_end = line4_start + len("第四行".encode("utf-8"))

        doc = {
            "path": "/ws/main.go",
            "version": 3,
            "text": text,
            # Reverse selection + second selection in unsorted order.
            "selections": [
                {"anchor": line4_end, "head": line4_start},
                {"anchor": line2_end, "head": line2_start},
            ],
        }
        terminals = [
            {"id": 1, "active": True, "exited": False, "shell": "zsh", "foreground": "zsh"},
            {"id": 2, "active": False, "exited": False, "shell": "zsh", "foreground": "claude",
             "agent": "claude", "agentName": "Claude Code", "bracketedPaste": True},
        ]

        res = plugin.dispatch("execute", {"command": "send-to-agent", "document": doc, "terminals": terminals})
        term = res["terminal"]
        self.assertEqual(term["terminalId"], 2)
        self.assertEqual(term["targetMode"], "agent")
        self.assertFalse(term["submit"])
        self.assertTrue(term["focus"])
        self.assertIn("`/ws/main.go:L2`\n```go\nfmt.Println(\"中 👩‍💻\")\n```", term["text"])
        self.assertIn("`/ws/main.go:L4`\n```go\n第四行\n```", term["text"])
        # Selections must be sorted in document order (L2 before L4).
        self.assertLess(term["text"].index(":L2"), term["text"].index(":L4"))

    def test_send_selection_auto_detects_active_agent_vs_shell(self):
        plugin = self.make_ready_plugin()
        doc = {"path": "/ws/script.py", "version": 1, "text": "x = 1\ny = 2\n", "selections": [{"anchor": 0, "head": 5}]}

        # Active shell -> raw format by default.
        res_shell = plugin.dispatch("execute", {
            "command": "send-selection",
            "document": doc,
            "terminals": [{"id": 1, "active": True, "exited": False, "shell": "zsh", "foreground": "zsh"}],
        })
        self.assertEqual(res_shell["terminal"]["terminalId"], 1)
        self.assertEqual(res_shell["terminal"]["text"], "x = 1")
        self.assertEqual(res_shell["terminal"]["targetMode"], "shell")
        self.assertFalse(res_shell["terminal"]["submit"])

        # Active agent -> formatted code block directly into agent input box.
        res_agent = plugin.dispatch("execute", {
            "command": "send-selection",
            "document": doc,
            "terminals": [{"id": 3, "active": True, "exited": False, "shell": "zsh", "foreground": "codex", "agent": "codex", "agentName": "Codex"}],
        })
        self.assertEqual(res_agent["terminal"]["terminalId"], 3)
        self.assertEqual(res_agent["terminal"]["targetMode"], "agent")
        self.assertIn("`/ws/script.py:L1`\n```python\nx = 1\n```", res_agent["terminal"]["text"])
        self.assertFalse(res_agent["terminal"]["submit"])

    def test_custom_agent_patterns_and_idle_shell_title_guard(self):
        plugin = self.make_ready_plugin()
        doc = {"path": "/ws/a.ts", "version": 1, "text": "const n = 1;", "selections": [{"anchor": 0, "head": 12}]}

        # Running custom process matches agent-patterns.
        res = plugin.dispatch("execute", {
            "command": "send-to-agent",
            "document": doc,
            "settings": {"agent-patterns": "my-agent, internal-bot"},
            "terminals": [
                {"id": 1, "active": True, "exited": False, "shell": "zsh", "foreground": "zsh", "title": "my-agent"},
                {"id": 2, "active": False, "exited": False, "shell": "zsh", "foreground": "my-agent"},
            ],
        })
        # Terminal 1 is idle zsh with stale title, so terminal 2 is uniquely selected!
        self.assertEqual(res["terminal"]["terminalId"], 2)
        self.assertIn("my-agent", res["message"])

    def test_send_reference_to_agent(self):
        plugin = self.make_ready_plugin()
        doc = {"path": "/ws/app.go", "version": 1, "text": "a\nb\nc\n", "selections": [{"anchor": 2, "head": 6}]}
        terminals = [{"id": 4, "active": True, "exited": False, "agent": "gemini", "agentName": "Gemini CLI"}]
        res = plugin.dispatch("execute", {"command": "send-reference-to-agent", "document": doc, "terminals": terminals})
        self.assertEqual(res["terminal"]["text"], "@/ws/app.go:L2-L3 ")
        self.assertFalse(res["terminal"]["submit"])

        # Untitled buffer cannot produce a @file reference.
        untitled = {"path": "", "version": 1, "text": "a\nb\n", "selections": [{"anchor": 0, "head": 2}]}
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {"command": "send-reference-to-agent", "document": untitled, "terminals": terminals})

    def test_backtick_fence_escaping(self):
        plugin = self.make_ready_plugin()
        code = "```go\nfmt.Println()\n```"
        doc = {"path": "/ws/README.md", "version": 1, "text": code, "selections": [{"anchor": 0, "head": len(code)}]}
        res = plugin.dispatch("execute", {
            "command": "send-to-agent",
            "document": doc,
            "terminals": [{"id": 1, "active": True, "exited": False, "agent": "claude", "agentName": "Claude Code"}],
        })
        self.assertIn("````markdown\n", res["terminal"]["text"])
        self.assertIn("\n````\n", res["terminal"]["text"])

    def test_choose_terminal_provides_both_shell_and_agent_text(self):
        plugin = self.make_ready_plugin()
        doc = {"path": "/ws/a.rs", "version": 1, "text": "fn main() {}", "selections": [{"anchor": 0, "head": 12}]}
        res = plugin.dispatch("execute", {"command": "choose-terminal", "document": doc, "terminals": []})
        term = res["terminal"]
        self.assertTrue(term["chooseTarget"])
        self.assertTrue(term["startIfNeeded"])
        self.assertEqual(term["text"], "fn main() {}")
        self.assertIn("```rust\nfn main() {}\n```", term["agentText"])

    def test_empty_selection_modes_and_send_file(self):
        plugin = self.make_ready_plugin()
        doc = {"path": "/ws/a.sh", "version": 1, "text": "echo one\necho two\n", "selections": [{"anchor": 10, "head": 10}]}
        # Default require -> helpful message, no terminal action.
        res_req = plugin.dispatch("execute", {"command": "send-selection", "document": doc})
        self.assertNotIn("terminal", res_req)
        self.assertIn("Select text", res_req["message"])

        # current-line mode -> extracts line 2.
        res_line = plugin.dispatch("execute", {
            "command": "send-selection",
            "document": doc,
            "settings": {"empty-selection": "current-line"},
        })
        self.assertEqual(res_line["terminal"]["text"], "echo two")
        self.assertTrue(res_line["terminal"]["startIfNeeded"])

        # send-file sends entire file.
        res_file = plugin.dispatch("execute", {"command": "send-file", "document": doc})
        self.assertEqual(res_file["terminal"]["text"], "echo one\necho two\n")

    def test_send_and_run_submits_raw_selection(self):
        plugin = self.make_ready_plugin()
        doc = {"path": "/ws/run.sh", "version": 1, "text": "echo ok", "selections": [{"anchor": 0, "head": 7}]}
        res = plugin.dispatch("execute", {
            "command": "send-and-run",
            "document": doc,
            "terminals": [{"id": 1, "active": True, "exited": False, "shell": "sh", "foreground": "sh"}],
        })
        self.assertTrue(res["terminal"]["submit"])
        self.assertEqual(res["terminal"]["text"], "echo ok")

    def test_multiple_agents_triggers_chooser_and_no_terminals_message(self):
        plugin = self.make_ready_plugin()
        doc = {"path": "/ws/a.py", "version": 1, "text": "pass", "selections": [{"anchor": 0, "head": 4}]}
        two_agents = [
            {"id": 1, "active": False, "exited": False, "agent": "claude", "agentName": "Claude Code"},
            {"id": 2, "active": False, "exited": False, "agent": "codex", "agentName": "Codex"},
        ]
        res = plugin.dispatch("execute", {"command": "send-to-agent", "document": doc, "terminals": two_agents})
        self.assertTrue(res["terminal"]["chooseTarget"])
        self.assertEqual(res["terminal"]["targetMode"], "agent")

        res_none = plugin.dispatch("execute", {"command": "send-to-agent", "document": doc, "terminals": []})
        self.assertNotIn("terminal", res_none)
        self.assertIn("No running SunBook terminal", res_none["message"])

    def test_max_bytes_and_invalid_settings_keep_protocol_alive(self):
        plugin = mod.make_plugin()
        requests = [
            {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": 1, "capabilities": ["terminal.write.v1"]}},
            {"jsonrpc": "2.0", "id": 2, "method": "execute", "params": {
                "command": "send-selection",
                "settings": {"max-bytes": 4},
                "document": {"path": "/ws/a.txt", "version": 1, "text": "hello world", "selections": [{"anchor": 0, "head": 11}]},
            }},
            {"jsonrpc": "2.0", "id": 3, "method": "execute", "params": {
                "command": "send-selection",
                "settings": {"agent-format": "invalid"},
                "document": {"path": "/ws/a.txt", "version": 1, "text": "hi", "selections": [{"anchor": 0, "head": 2}]},
            }},
            {"jsonrpc": "2.0", "id": 4, "method": "ping", "params": {}},
        ]
        incoming = io.BytesIO(b"".join((json.dumps(r) + "\n").encode() for r in requests))
        outgoing = io.BytesIO()
        with patch.object(sdk.sys, "stdin", SimpleNamespace(buffer=incoming)), patch.object(sdk.sys, "stdout", SimpleNamespace(buffer=outgoing)):
            plugin.run()
        responses = [json.loads(line) for line in outgoing.getvalue().splitlines()]
        self.assertIn("error", responses[1])
        self.assertIn("exceeding", responses[1]["error"]["message"])
        self.assertIn("error", responses[2])
        self.assertEqual(responses[3]["result"], {})

    def test_unused_alternate_payload_does_not_fail_max_bytes(self):
        plugin = self.make_ready_plugin()
        big = ("line\n" * 20000)  # 100 KB > default 65536
        doc = {"path": "/ws/big.py", "version": 1, "text": big, "selections": [{"anchor": 0, "head": len(big)}]}
        # Sending a compact @reference to an agent must succeed even though raw selection > max-bytes.
        res_ref = plugin.dispatch("execute", {
            "command": "send-to-agent",
            "document": doc,
            "settings": {"agent-format": "reference", "max-bytes": 65536},
            "terminals": [{"id": 2, "active": True, "exited": False, "agent": "claude", "agentName": "Claude Code"}],
        })
        self.assertEqual(res_ref["terminal"]["text"], "@/ws/big.py:L1-L20000 ")

        # Sending an exact max-bytes raw selection to a plain shell must succeed
        # even though the unused code-block agent wrapper would exceed max-bytes.
        exact = "a" * 32
        doc_small = {"path": "/ws/exact.py", "version": 1, "text": exact, "selections": [{"anchor": 0, "head": 32}]}
        res_shell = plugin.dispatch("execute", {
            "command": "send-selection",
            "document": doc_small,
            "settings": {"terminal-format": "raw", "agent-format": "code-block", "max-bytes": 32},
            "terminals": [{"id": 1, "active": True, "exited": False, "shell": "zsh", "foreground": "zsh"}],
        })
        self.assertEqual(res_shell["terminal"]["text"], exact)

    def test_chooser_emits_agent_terminal_ids_including_custom_patterns(self):
        plugin = self.make_ready_plugin()
        doc = {"path": "/ws/a.go", "version": 1, "text": "x := 1", "selections": [{"anchor": 0, "head": 6}]}
        res = plugin.dispatch("execute", {
            "command": "choose-terminal",
            "document": doc,
            "settings": {"agent-patterns": "my-agent"},
            "terminals": [
                {"id": 1, "active": True, "exited": False, "shell": "zsh", "foreground": "zsh"},
                {"id": 2, "active": False, "exited": False, "shell": "zsh", "foreground": "my-agent"},
                {"id": 3, "active": False, "exited": False, "agent": "claude", "agentName": "Claude Code"},
            ],
        })
        self.assertEqual(res["terminal"]["agentTerminalIds"], [2, 3])

    def test_smart_send_selection_or_file_path_and_reference(self):
        plugin = self.make_ready_plugin()
        text = "package main\nfunc main() {}\n"
        sel_start = text.index("func")
        sel_end = len(text)

        # 1. With text selected -> sends formatted selection to active agent or raw to shell.
        doc_selected = {
            "path": "/ws/main.go",
            "version": 1,
            "text": text,
            "selections": [{"anchor": sel_start, "head": sel_end}],
        }
        agent_term = [{"id": 2, "active": True, "exited": False, "shell": "zsh",
                       "foreground": "claude", "agent": "claude", "agentName": "Claude Code"}]
        shell_term = [{"id": 1, "active": True, "exited": False, "shell": "zsh", "foreground": "zsh"}]

        res_sel_agent = plugin.dispatch("execute", {"command": "send", "document": doc_selected, "terminals": agent_term})
        self.assertEqual(res_sel_agent["terminal"]["terminalId"], 2)
        self.assertIn("`/ws/main.go:L2`\n```go\nfunc main() {}\n```", res_sel_agent["terminal"]["text"])

        res_sel_shell = plugin.dispatch("execute", {"command": "send", "document": doc_selected, "terminals": shell_term})
        self.assertEqual(res_sel_shell["terminal"]["terminalId"], 1)
        self.assertEqual(res_sel_shell["terminal"]["text"], "func main() {}\n")

        # 2. Without text selected on a saved file -> sends @file reference to agent, shell-quoted path to shell.
        doc_file = {
            "path": "/ws/my project/main.go",
            "version": 1,
            "text": text,
            "selections": [{"anchor": 0, "head": 0}],
        }
        res_file_agent = plugin.dispatch("execute", {"command": "send", "document": doc_file, "terminals": agent_term})
        self.assertEqual(res_file_agent["terminal"]["terminalId"], 2)
        self.assertEqual(res_file_agent["terminal"]["targetMode"], "agent")
        self.assertEqual(res_file_agent["terminal"]["text"], "@/ws/my project/main.go ")
        self.assertFalse(res_file_agent["terminal"]["submit"])
        self.assertIn("@main.go reference", res_file_agent["message"])

        res_file_shell = plugin.dispatch("execute", {"command": "send", "document": doc_file, "terminals": shell_term})
        self.assertEqual(res_file_shell["terminal"]["terminalId"], 1)
        self.assertEqual(res_file_shell["terminal"]["targetMode"], "shell")
        self.assertEqual(res_file_shell["terminal"]["text"], "'/ws/my project/main.go' ")
        self.assertFalse(res_file_shell["terminal"]["submit"])
        self.assertIn("main.go path", res_file_shell["message"])

        # Clean path without spaces stays unquoted for shell.
        doc_clean = {"path": "/ws/empty.md", "version": 1, "text": "", "selections": [{"anchor": 0, "head": 0}]}
        res_clean_shell = plugin.dispatch("execute", {"command": "send", "document": doc_clean, "terminals": shell_term})
        self.assertEqual(res_clean_shell["terminal"]["text"], "/ws/empty.md ")

        # 3. target-strategy: ask provides both shell path and agent @file reference; prefer-agent picks agent.
        both_terms = [
            {"id": 1, "active": True, "exited": False, "shell": "zsh", "foreground": "zsh"},
            {"id": 2, "active": False, "exited": False, "shell": "zsh", "foreground": "claude",
             "agent": "claude", "agentName": "Claude Code"},
        ]
        res_ask = plugin.dispatch("execute", {
            "command": "send",
            "document": doc_file,
            "settings": {"target-strategy": "ask"},
            "terminals": both_terms,
        })
        self.assertTrue(res_ask["terminal"]["chooseTarget"])
        self.assertEqual(res_ask["terminal"]["text"], "'/ws/my project/main.go' ")
        self.assertEqual(res_ask["terminal"]["agentText"], "@/ws/my project/main.go ")
        self.assertEqual(res_ask["terminal"]["agentTerminalIds"], [2])

        res_prefer = plugin.dispatch("execute", {
            "command": "send",
            "document": doc_file,
            "settings": {"target-strategy": "prefer-agent"},
            "terminals": both_terms,
        })
        self.assertEqual(res_prefer["terminal"]["terminalId"], 2)
        self.assertEqual(res_prefer["terminal"]["text"], "@/ws/my project/main.go ")

        # 4. Unsaved untitled buffer without selection falls back to buffer content; empty untitled prompts.
        doc_untitled = {"path": "", "version": 1, "text": "echo hi", "selections": [{"anchor": 0, "head": 0}]}
        res_untitled = plugin.dispatch("execute", {"command": "send", "document": doc_untitled, "terminals": shell_term})
        self.assertEqual(res_untitled["terminal"]["text"], "echo hi")

        doc_empty = {"path": "", "version": 1, "text": "", "selections": [{"anchor": 0, "head": 0}]}
        res_empty = plugin.dispatch("execute", {"command": "send", "document": doc_empty, "terminals": shell_term})
        self.assertNotIn("terminal", res_empty)
        self.assertIn("Open a file", res_empty["message"])

        # 5. Enforces max-bytes on file path / reference payload.
        with self.assertRaises(sdk.PluginError):
            plugin.dispatch("execute", {
                "command": "send",
                "document": doc_file,
                "settings": {"max-bytes": 4},
                "terminals": agent_term,
            })

    def test_manifest_matches_schema_basics(self):
        manifest = json.loads((Path(__file__).resolve().parent / "plugin.json").read_text())
        self.assertEqual(manifest["id"], "send-to-terminal")
        self.assertEqual(manifest["version"], "1.1.0")
        self.assertEqual(manifest["permissions"], ["document.read", "terminal.write"])
        send_cmd = next(c for c in manifest["commands"] if c["id"] == "send")
        self.assertEqual(send_cmd["toolbar"], {"location": "editor", "label": "Send", "icon": "send"})


if __name__ == "__main__":
    unittest.main()
