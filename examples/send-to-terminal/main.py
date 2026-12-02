"""Send to Terminal plugin for SunBook.

Sends selected file contents, line references, or full files to SunBook's
built-in terminals. When the target terminal is running a CLI coding agent
(such as Claude Code, Codex, Gemini CLI, OpenCode, Aider, or Goose), formats
and inserts the content directly into the agent's input box without prematurely
submitting it.
"""
import os
import re
import shlex

from sunbook_plugin import MAX_TERMINAL_TEXT, Plugin, PluginError, selected_text

VALID_FORMATS = ("code-block", "reference", "raw")
VALID_STRATEGIES = ("auto", "prefer-agent", "ask")
VALID_EMPTY_MODES = ("require", "current-line", "whole-file")
VALID_BOOL_STRINGS = ("yes", "no", "true", "false", "1", "0")

EXTENSION_LANGUAGES = {
    ".go": "go",
    ".py": "python",
    ".pyi": "python",
    ".js": "javascript",
    ".mjs": "javascript",
    ".cjs": "javascript",
    ".jsx": "jsx",
    ".ts": "typescript",
    ".mts": "typescript",
    ".cts": "typescript",
    ".tsx": "tsx",
    ".rs": "rust",
    ".c": "c",
    ".h": "c",
    ".cc": "cpp",
    ".cpp": "cpp",
    ".cxx": "cpp",
    ".hpp": "cpp",
    ".hh": "cpp",
    ".java": "java",
    ".kt": "kotlin",
    ".kts": "kotlin",
    ".swift": "swift",
    ".rb": "ruby",
    ".php": "php",
    ".sh": "sh",
    ".bash": "bash",
    ".zsh": "zsh",
    ".fish": "fish",
    ".json": "json",
    ".yaml": "yaml",
    ".yml": "yaml",
    ".toml": "toml",
    ".xml": "xml",
    ".html": "html",
    ".htm": "html",
    ".css": "css",
    ".scss": "scss",
    ".less": "less",
    ".sql": "sql",
    ".md": "markdown",
    ".markdown": "markdown",
    ".proto": "protobuf",
    ".lua": "lua",
    ".zig": "zig",
    ".ex": "elixir",
    ".exs": "elixir",
    ".erl": "erlang",
    ".hs": "haskell",
    ".ml": "ocaml",
    ".r": "r",
    ".tf": "hcl",
    ".hcl": "hcl",
    ".dockerfile": "dockerfile",
}

BASENAME_LANGUAGES = {
    "dockerfile": "dockerfile",
    "makefile": "makefile",
    "gnumakefile": "makefile",
    "cmakelists.txt": "cmake",
    "go.mod": "gomod",
}


def parse_config(settings):
    agent_format = str(settings.get("agent-format", "code-block")).strip().lower()
    if agent_format not in VALID_FORMATS:
        raise PluginError("Invalid agent-format setting; use code-block, reference, or raw.")

    terminal_format = str(settings.get("terminal-format", "raw")).strip().lower()
    if terminal_format not in VALID_FORMATS:
        raise PluginError("Invalid terminal-format setting; use raw, code-block, or reference.")

    strategy = str(settings.get("target-strategy", "auto")).strip().lower()
    if strategy not in VALID_STRATEGIES:
        raise PluginError("Invalid target-strategy setting; use auto, prefer-agent, or ask.")

    empty_mode = str(settings.get("empty-selection", "require")).strip().lower()
    if empty_mode not in VALID_EMPTY_MODES:
        raise PluginError("Invalid empty-selection setting; use require, current-line, or whole-file.")

    focus_raw = str(settings.get("focus-terminal", "yes")).strip().lower()
    if focus_raw not in VALID_BOOL_STRINGS:
        raise PluginError("Invalid focus-terminal setting; use yes or no.")
    focus = focus_raw in ("yes", "true", "1")

    raw_patterns = str(settings.get("agent-patterns", ""))
    patterns = [p.strip().lower() for p in raw_patterns.split(",") if p.strip()]

    max_bytes = settings.get("max-bytes", 65536)
    if type(max_bytes) is not int or max_bytes < 1 or max_bytes > MAX_TERMINAL_TEXT:
        raise PluginError(f"Invalid max-bytes setting; expected an integer between 1 and {MAX_TERMINAL_TEXT}.")

    return {
        "agent_format": agent_format,
        "terminal_format": terminal_format,
        "strategy": strategy,
        "empty_mode": empty_mode,
        "focus": focus,
        "patterns": patterns,
        "max_bytes": max_bytes,
    }


def infer_language(path):
    if not path:
        return ""
    base = os.path.basename(path).lower()
    if base in BASENAME_LANGUAGES:
        return BASENAME_LANGUAGES[base]
    _, ext = os.path.splitext(base)
    return EXTENSION_LANGUAGES.get(ext, "")


def line_range(raw, start, end):
    start_line = raw[:start].count(b"\n") + 1
    if end > start and raw[end - 1:end] == b"\n":
        end_line = raw[:end - 1].count(b"\n") + 1
    else:
        end_line = raw[:end].count(b"\n") + 1
    return start_line, max(start_line, end_line)


def extract_selections(document, empty_mode):
    if document is None:
        raise PluginError("Open a document first.")
    text = document.get("text", "")
    raw = text.encode("utf-8")
    selections = document.get("selections") or []

    chunks = []
    seen = set()
    for sel in selections:
        snippet, start, end = selected_text(document, sel)
        if start == end or not snippet:
            continue
        if (start, end) in seen:
            continue
        seen.add((start, end))
        start_line, end_line = line_range(raw, start, end)
        chunks.append({
            "start": start,
            "end": end,
            "start_line": start_line,
            "end_line": end_line,
            "text": snippet,
        })

    if chunks:
        chunks.sort(key=lambda c: (c["start"], c["end"]))
        return chunks

    if empty_mode == "require":
        return []

    if empty_mode == "whole-file":
        if not text:
            return []
        start_line, end_line = line_range(raw, 0, len(raw))
        return [{
            "start": 0,
            "end": len(raw),
            "start_line": start_line,
            "end_line": end_line,
            "text": text,
        }]

    # empty_mode == "current-line"
    if not raw:
        return []
    head = selections[0]["head"] if selections else 0
    head = max(0, min(head, len(raw)))
    line_start = raw.rfind(b"\n", 0, head)
    line_start = 0 if line_start < 0 else line_start + 1
    line_end = raw.find(b"\n", head)
    if line_end < 0:
        line_end = len(raw)
    line_text = raw[line_start:line_end].decode("utf-8")
    if not line_text:
        return []
    line_no = raw[:line_start].count(b"\n") + 1
    return [{
        "start": line_start,
        "end": line_end,
        "start_line": line_no,
        "end_line": line_no,
        "text": line_text,
    }]


def extract_whole_file(document):
    if document is None:
        raise PluginError("Open a document first.")
    text = document.get("text", "")
    if not text:
        return []
    raw = text.encode("utf-8")
    start_line, end_line = line_range(raw, 0, len(raw))
    return [{
        "start": 0,
        "end": len(raw),
        "start_line": start_line,
        "end_line": end_line,
        "text": text,
    }]


def safe_backtick_fence(code):
    runs = re.findall(r"`+", code)
    width = max((len(r) for r in runs), default=0)
    return "`" * max(3, width + 1)


def format_line_spec(start_line, end_line):
    if start_line == end_line:
        return f"L{start_line}"
    return f"L{start_line}-L{end_line}"


def format_chunks(document, chunks, mode, require_path_for_reference=False):
    path = (document.get("path") or "").strip()
    display_path = path if path else "Untitled"

    if mode == "raw":
        if len(chunks) == 1:
            return chunks[0]["text"]
        return "\n".join(c["text"].rstrip("\n") for c in chunks)

    if mode == "reference":
        if not path:
            if require_path_for_reference:
                raise PluginError("Save the file first to send a @file reference, or use Send Selection to Agent Input.")
            mode = "code-block"
        else:
            refs = [f"@{path}:{format_line_spec(c['start_line'], c['end_line'])}" for c in chunks]
            return " ".join(refs) + " "

    # code-block format
    lang = infer_language(path)
    blocks = []
    for chunk in chunks:
        loc = f"{display_path}:{format_line_spec(chunk['start_line'], chunk['end_line'])}"
        body = chunk["text"].rstrip("\n")
        fence = safe_backtick_fence(body)
        blocks.append(f"`{loc}`\n{fence}{lang}\n{body}\n{fence}")
    return "\n\n".join(blocks) + "\n"


def check_payload_size(payload, max_bytes):
    size = len(payload.encode("utf-8"))
    if size > max_bytes:
        raise PluginError(
            f"Selection payload is {size} UTF-8 bytes, exceeding the configured limit of {max_bytes} bytes. "
            "Shrink your selection or raise max-bytes in Configure."
        )
    if size > MAX_TERMINAL_TEXT:
        raise PluginError(f"Payload exceeds the host limit of {MAX_TERMINAL_TEXT} UTF-8 bytes.")


def is_agent_terminal(term, custom_patterns):
    if term.get("exited"):
        return False
    if term.get("agent"):
        return True
    if not custom_patterns:
        return False
    fg = (term.get("foreground") or "").lower()
    shell = (term.get("shell") or "").lower()
    title = (term.get("title") or "").lower()
    for pat in custom_patterns:
        if fg and pat in fg:
            return True
        # Only match title when a child process is running (or foreground is unknown).
        if title and (not fg or fg != shell) and pat in title:
            return True
    return False


def agent_display_name(term, custom_patterns):
    if term.get("agentName"):
        return term["agentName"]
    if is_agent_terminal(term, custom_patterns):
        return term.get("foreground") or term.get("title") or "Agent"
    return ""


def selection_summary(chunks):
    total_lines = sum(max(1, c["end_line"] - c["start_line"] + 1) for c in chunks)
    if len(chunks) == 1:
        return f"{total_lines} line(s)"
    return f"{len(chunks)} selections ({total_lines} lines)"


def make_plugin():
    plugin = None

    def ensure_capability():
        if "terminal.write.v1" not in plugin.capabilities:
            raise PluginError("Update SunBook to a version that supports sending text to terminals.")

    def running_terminals():
        return [t for t in plugin.terminals if not t.get("exited")]

    def deliver_payloads(
        build_terminal_payload,
        build_agent_payload,
        summary,
        cfg,
        force_agent=False,
        force_choose=False,
        submit=False,
        choose_title="Send Selection to Terminal / Agent",
        agent_title="Send Selection to Agent Input",
        agent_summary=None,
        terminal_summary=None,
    ):
        ensure_capability()
        running = running_terminals()
        active = next((t for t in running if t.get("active")), None)
        agents = [t for t in running if is_agent_terminal(t, cfg["patterns"])]
        agent_ids = [t["id"] for t in agents]
        agent_desc = agent_summary or summary
        term_desc = terminal_summary or summary

        def with_agent_ids(action):
            if agent_ids:
                action["agentTerminalIds"] = agent_ids
            return action

        if force_choose:
            terminal_payload = build_terminal_payload()
            agent_payload = build_agent_payload()
            return {
                "title": choose_title,
                "terminal": with_agent_ids({
                    "text": terminal_payload,
                    "agentText": agent_payload,
                    "submit": submit,
                    "focus": cfg["focus"],
                    "chooseTarget": True,
                    "startIfNeeded": True,
                    "targetMode": "auto",
                }),
            }

        if force_agent:
            agent_payload = build_agent_payload()
            active_agent = next((t for t in agents if t.get("active")), None)
            if active_agent is not None:
                label = agent_display_name(active_agent, cfg["patterns"])
                return {
                    "message": f"Sent {agent_desc} to {label} input box (Terminal {active_agent['id']})",
                    "terminal": {
                        "terminalId": active_agent["id"],
                        "text": agent_payload,
                        "submit": submit,
                        "focus": cfg["focus"],
                        "targetMode": "agent",
                    },
                }
            if len(agents) == 1:
                target = agents[0]
                label = agent_display_name(target, cfg["patterns"])
                return {
                    "message": f"Sent {agent_desc} to {label} input box (Terminal {target['id']})",
                    "terminal": {
                        "terminalId": target["id"],
                        "text": agent_payload,
                        "submit": submit,
                        "focus": cfg["focus"],
                        "targetMode": "agent",
                    },
                }
            if len(agents) > 1 or len(running) > 0:
                return {
                    "title": agent_title,
                    "terminal": with_agent_ids({
                        "text": agent_payload,
                        "agentText": agent_payload,
                        "submit": submit,
                        "focus": cfg["focus"],
                        "chooseTarget": True,
                        "startIfNeeded": False,
                        "targetMode": "agent",
                    }),
                }
            return {
                "message": "No running SunBook terminal with an agent. Press F4 to open a terminal and start your agent.",
            }

        # General send (send / send-selection / send-and-run / send-file).
        strategy = cfg["strategy"]
        if strategy == "ask" and len(running) > 1:
            terminal_payload = build_terminal_payload()
            agent_payload = build_agent_payload()
            return {
                "title": choose_title,
                "terminal": with_agent_ids({
                    "text": terminal_payload,
                    "agentText": agent_payload,
                    "submit": submit,
                    "focus": cfg["focus"],
                    "chooseTarget": True,
                    "startIfNeeded": True,
                    "targetMode": "auto",
                }),
            }

        if strategy == "prefer-agent" and agents:
            agent_payload = build_agent_payload()
            active_agent = next((t for t in agents if t.get("active")), None)
            if active_agent is not None:
                target = active_agent
            elif len(agents) == 1:
                target = agents[0]
            else:
                return {
                    "title": agent_title,
                    "terminal": with_agent_ids({
                        "text": agent_payload,
                        "agentText": agent_payload,
                        "submit": submit,
                        "focus": cfg["focus"],
                        "chooseTarget": True,
                        "startIfNeeded": False,
                        "targetMode": "agent",
                    }),
                }
            label = agent_display_name(target, cfg["patterns"])
            verb = "Sent & submitted" if submit else "Sent"
            return {
                "message": f"{verb} {agent_desc} to {label} input box (Terminal {target['id']})",
                "terminal": {
                    "terminalId": target["id"],
                    "text": agent_payload,
                    "submit": submit,
                    "focus": cfg["focus"],
                    "targetMode": "agent",
                },
            }

        target = active
        if target is None:
            if len(agents) == 1:
                target = agents[0]
            elif running:
                target = running[0]

        if target is not None:
            if is_agent_terminal(target, cfg["patterns"]):
                agent_payload = build_agent_payload()
                label = agent_display_name(target, cfg["patterns"])
                verb = "Sent & submitted" if submit else "Sent"
                return {
                    "message": f"{verb} {agent_desc} to {label} input box (Terminal {target['id']})",
                    "terminal": {
                        "terminalId": target["id"],
                        "text": agent_payload,
                        "submit": submit,
                        "focus": cfg["focus"],
                        "targetMode": "agent",
                    },
                }
            terminal_payload = build_terminal_payload()
            verb = "Sent & ran" if submit else "Sent"
            fg = target.get("foreground") or target.get("shell") or "terminal"
            return {
                "message": f"{verb} {term_desc} to Terminal {target['id']} ({fg})",
                "terminal": {
                    "terminalId": target["id"],
                    "text": terminal_payload,
                    "submit": submit,
                    "focus": cfg["focus"],
                    "targetMode": "shell",
                },
            }

        # No running terminal yet: ask SunBook to confirm starting a new shell.
        terminal_payload = build_terminal_payload()
        return {
            "terminal": {
                "text": terminal_payload,
                "submit": submit,
                "focus": cfg["focus"],
                "startIfNeeded": True,
                "targetMode": "auto",
            },
        }

    def send_chunks(document, chunks, cfg, force_agent=False, force_choose=False, submit=False, reference_only=False):
        def build_agent_payload():
            if reference_only:
                payload = format_chunks(document, chunks, "reference", require_path_for_reference=True)
            elif submit:
                payload = format_chunks(document, chunks, "raw")
            else:
                payload = format_chunks(document, chunks, cfg["agent_format"])
            check_payload_size(payload, cfg["max_bytes"])
            return payload

        def build_terminal_payload():
            if reference_only:
                payload = format_chunks(document, chunks, "reference", require_path_for_reference=True)
            elif submit:
                payload = format_chunks(document, chunks, "raw")
            else:
                payload = format_chunks(document, chunks, cfg["terminal_format"])
            check_payload_size(payload, cfg["max_bytes"])
            return payload

        choose_title = "Choose Terminal & Send Selection" if force_choose else "Send Selection to Terminal / Agent"
        return deliver_payloads(
            build_terminal_payload,
            build_agent_payload,
            selection_summary(chunks),
            cfg,
            force_agent=force_agent,
            force_choose=force_choose,
            submit=submit,
            choose_title=choose_title,
        )

    def send_file_path(document, cfg):
        path = (document.get("path") or "").strip()
        basename = os.path.basename(path) or path

        def build_agent_payload():
            payload = f"@{path} "
            check_payload_size(payload, cfg["max_bytes"])
            return payload

        def build_terminal_payload():
            payload = f"{shlex.quote(path)} "
            check_payload_size(payload, cfg["max_bytes"])
            return payload

        return deliver_payloads(
            build_terminal_payload,
            build_agent_payload,
            basename,
            cfg,
            choose_title="Send File to Terminal / Agent",
            agent_title="Send File Reference to Agent Input",
            agent_summary=f"@{basename} reference",
            terminal_summary=f"{basename} path",
        )

    def cmd_send(document):
        if document is None:
            raise PluginError("Open a document first.")
        cfg = parse_config(plugin.settings)
        chunks = extract_selections(document, "require")
        if chunks:
            return send_chunks(document, chunks, cfg)
        path = (document.get("path") or "").strip()
        if path:
            return send_file_path(document, cfg)
        chunks = extract_whole_file(document)
        if chunks:
            return send_chunks(document, chunks, cfg)
        return {"message": "Open a file or select text first."}

    def cmd_send_selection(document):
        cfg = parse_config(plugin.settings)
        chunks = extract_selections(document, cfg["empty_mode"])
        if not chunks:
            return {"message": "Select text first, or run Send File to Terminal / Agent."}
        return send_chunks(document, chunks, cfg)

    def cmd_send_to_agent(document):
        cfg = parse_config(plugin.settings)
        chunks = extract_selections(document, cfg["empty_mode"])
        if not chunks:
            return {"message": "Select text first, then run Send Selection to Agent Input."}
        return send_chunks(document, chunks, cfg, force_agent=True)

    def cmd_send_reference_to_agent(document):
        cfg = parse_config(plugin.settings)
        chunks = extract_selections(document, cfg["empty_mode"])
        if not chunks:
            return {"message": "Select text first, then run Send Selection Reference to Agent."}
        return send_chunks(document, chunks, cfg, force_agent=True, reference_only=True)

    def cmd_choose_terminal(document):
        cfg = parse_config(plugin.settings)
        chunks = extract_selections(document, cfg["empty_mode"])
        if not chunks:
            return {"message": "Select text first, then choose a terminal."}
        return send_chunks(document, chunks, cfg, force_choose=True)

    def cmd_send_and_run(document):
        cfg = parse_config(plugin.settings)
        chunks = extract_selections(document, cfg["empty_mode"])
        if not chunks:
            return {"message": "Select text first, then run Send Selection & Submit."}
        return send_chunks(document, chunks, cfg, submit=True)

    def cmd_send_file(document):
        cfg = parse_config(plugin.settings)
        chunks = extract_whole_file(document)
        if not chunks:
            return {"message": "Document is empty."}
        return send_chunks(document, chunks, cfg)

    plugin = Plugin({
        "send": cmd_send,
        "send-selection": cmd_send_selection,
        "send-to-agent": cmd_send_to_agent,
        "send-reference-to-agent": cmd_send_reference_to_agent,
        "choose-terminal": cmd_choose_terminal,
        "send-and-run": cmd_send_and_run,
        "send-file": cmd_send_file,
    })
    return plugin


if __name__ == "__main__":
    make_plugin().run()
