package terminal

import (
	"bytes"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ProcessInfo describes a single OS process running in a terminal's foreground
// process group.
type ProcessInfo struct {
	PID      int
	PPID     int
	PGID     int
	ExecPath string
	Args     []string
}

// MetadataSnapshot captures lightweight, thread-safe terminal state on the UI
// event loop so process inspection can run without touching the Session later.
type MetadataSnapshot struct {
	ShellPID       int
	ForegroundPGID int
	Shell          string
	Title          string
	BracketedPaste bool
	AltScreen      bool
	RemoteInspect  func(shell, title string) (Inspection, bool)
}

// Inspection holds the resolved foreground process and AI agent detection
// metadata for a running terminal session.
type Inspection struct {
	ShellPID       int
	ForegroundPGID int
	Shell          string
	Title          string
	Foreground     string
	Agent          string
	AgentName      string
	BracketedPaste bool
	AltScreen      bool
}

type agentSpec struct {
	id       string
	name     string
	tokens   []string // exact command/binary/script/package names
	packages []string // scoped npm/package path fragments
	titles   []string // lowercased OSC title phrases
}

var knownAgents = []agentSpec{
	{
		id:       "claude",
		name:     "Claude Code",
		tokens:   []string{"claude", "claude-code"},
		packages: []string{"@anthropic-ai/claude-code", "claude-code"},
		titles:   []string{"claude code", "claude"},
	},
	{
		id:       "codex",
		name:     "Codex",
		tokens:   []string{"codex", "openai-codex"},
		packages: []string{"@openai/codex", "openai-codex"},
		titles:   []string{"codex"},
	},
	{
		id:       "gemini",
		name:     "Gemini CLI",
		tokens:   []string{"gemini", "gemini-cli"},
		packages: []string{"@google/gemini-cli", "gemini-cli"},
		titles:   []string{"gemini cli", "gemini"},
	},
	{
		id:       "opencode",
		name:     "OpenCode",
		tokens:   []string{"opencode"},
		packages: []string{"opencode-ai", "opencode"},
		titles:   []string{"opencode"},
	},
	{
		id:       "aider",
		name:     "Aider",
		tokens:   []string{"aider", "aider-chat"},
		packages: []string{"aider-chat", "aider"},
		titles:   []string{"aider"},
	},
	{
		id:       "goose",
		name:     "Goose",
		tokens:   []string{"goose"},
		packages: []string{"goose"},
		titles:   []string{"goose"},
	},
	{
		id:       "agy",
		name:     "Antigravity",
		tokens:   []string{"agy", "antigravity"},
		packages: []string{"antigravity"},
		titles:   []string{"antigravity"},
	},
	{
		id:       "amp",
		name:     "Amp",
		tokens:   []string{"amp"},
		packages: []string{"@sourcegraph/amp"},
		titles:   []string{"amp"},
	},
	{
		id:       "cline",
		name:     "Cline",
		tokens:   []string{"cline"},
		packages: []string{"cline"},
		titles:   []string{"cline"},
	},
	{
		id:       "kiro",
		name:     "Kiro",
		tokens:   []string{"kiro", "kiro-cli"},
		packages: []string{"kiro-cli"},
		titles:   []string{"kiro"},
	},
	{
		id:       "cursor",
		name:     "Cursor Agent",
		tokens:   []string{"cursor-agent"},
		packages: []string{"cursor-agent"},
		titles:   []string{"cursor agent", "cursor-agent"},
	},
	{
		id:       "qwen",
		name:     "Qwen Code",
		tokens:   []string{"qwen", "qwen-code"},
		packages: []string{"@qwen-code/qwen-code", "qwen-code"},
		titles:   []string{"qwen code", "qwen-code"},
	},
	{
		id:       "kimi",
		name:     "Kimi CLI",
		tokens:   []string{"kimi", "kimi-cli"},
		packages: []string{"kimi-cli"},
		titles:   []string{"kimi"},
	},
	{
		id:       "pi",
		name:     "Pi Agent",
		tokens:   []string{"pi", "pi-coding-agent"},
		packages: []string{"@mariozechner/pi-coding-agent", "pi-coding-agent"},
		titles:   []string{"pi agent"},
	},
	{
		id:       "copilot",
		name:     "GitHub Copilot CLI",
		tokens:   []string{"copilot"},
		packages: []string{"@github/copilot"},
		titles:   []string{"github copilot"},
	},
	{
		id:       "kilo",
		name:     "Kilo Code",
		tokens:   []string{"kilo", "kilocode"},
		packages: []string{"kilocode"},
		titles:   []string{"kilo code"},
	},
	{
		id:       "droid",
		name:     "Factory Droid",
		tokens:   []string{"droid"},
		packages: []string{"factory-droid"},
		titles:   []string{"factory droid"},
	},
}

// SnapshotMetadata captures lightweight session state without blocking on OS
// process table queries. Must be called from the UI event loop.
func (s *Session) SnapshotMetadata(shell string) MetadataSnapshot {
	if s == nil {
		return MetadataSnapshot{Shell: filepath.Base(shell)}
	}
	snap := MetadataSnapshot{
		Shell:          filepath.Base(shell),
		Title:          s.Title,
		BracketedPaste: s.BracketedPaste,
		AltScreen:      s.AltScreen,
	}
	if s.backend != nil {
		b := s.backend
		snap.RemoteInspect = func(sh, title string) (Inspection, bool) { return b.Inspect(sh, title) }
		return snap
	}
	if s.cmd != nil && s.cmd.Process != nil {
		snap.ShellPID = s.cmd.Process.Pid
	}
	s.fdMu.RLock()
	if !s.fdClosed && s.file != nil {
		snap.ForegroundPGID = foregroundPGID(s.file.Fd())
	}
	s.fdMu.RUnlock()
	return snap
}

// InspectSnapshot resolves the foreground process group and agent identity for
// a previously captured MetadataSnapshot. Safe to invoke on a background goroutine.
func InspectSnapshot(snap MetadataSnapshot) Inspection {
	if snap.RemoteInspect != nil {
		if insp, ok := snap.RemoteInspect(snap.Shell, snap.Title); ok {
			insp.Title = snap.Title
			insp.BracketedPaste = snap.BracketedPaste
			insp.AltScreen = snap.AltScreen
			if insp.Shell == "" {
				insp.Shell = snap.Shell
			}
			// Safe client-side OSC title fallback when connected to an older remote
			// server that ignored Title in pty.inspect. Require non-idle shell PGID
			// evidence to avoid false positives from stale titles on idle shells.
			if insp.Agent == "" && snap.Title != "" && insp.ShellPID > 0 && insp.ForegroundPGID > 0 && insp.ForegroundPGID != insp.ShellPID {
				fgNorm := normalizeCommandBase(insp.Foreground)
				if fgNorm == "" || isRuntimeWrapper(fgNorm) {
					if spec, matched := matchAgentTitle(snap.Title); matched {
						if insp.Foreground == "" {
							insp.Foreground = spec.id
						}
						insp.Agent = spec.id
						insp.AgentName = spec.name
					}
				}
			}
			return insp
		}
	}
	var procs []ProcessInfo
	if snap.ForegroundPGID > 0 {
		procs = processGroupMembers(snap.ForegroundPGID)
	} else if snap.ShellPID > 0 {
		procs = processGroupMembers(snap.ShellPID)
	}
	fg, agentID, agentName := DetectAgent(snap.ShellPID, snap.ForegroundPGID, procs, snap.Title, snap.Shell)
	return Inspection{
		ShellPID:       snap.ShellPID,
		ForegroundPGID: snap.ForegroundPGID,
		Shell:          snap.Shell,
		Title:          snap.Title,
		Foreground:     fg,
		Agent:          agentID,
		AgentName:      agentName,
		BracketedPaste: snap.BracketedPaste,
		AltScreen:      snap.AltScreen,
	}
}

// Inspect captures and resolves the session's current foreground process and
// agent status.
func (s *Session) Inspect(shell string) Inspection {
	return InspectSnapshot(s.SnapshotMetadata(shell))
}

// InspectPTY resolves the foreground process group and AI agent identity for a
// raw PTY master file descriptor and shell PID (used by the remote server).
func InspectPTY(ptyFd uintptr, shellPID int, shell, title string) Inspection {
	snap := MetadataSnapshot{
		ShellPID:       shellPID,
		ForegroundPGID: foregroundPGID(ptyFd),
		Shell:          filepath.Base(shell),
		Title:          title,
	}
	return InspectSnapshot(snap)
}

// DetectAgent classifies the foreground process group and optional OSC title
// into a displayable foreground command and an optional known AI agent.
func DetectAgent(shellPID, fgPGID int, procs []ProcessInfo, title, shell string) (foreground, agentID, agentName string) {
	shellIdle := shellPID > 0 && fgPGID > 0 && fgPGID == shellPID

	if !shellIdle {
		for _, proc := range procs {
			if spec, ok := matchAgentProcess(proc); ok {
				return spec.id, spec.id, spec.name
			}
		}
	}

	foreground = pickForegroundName(procs, shellPID, shell)

	// Only consult the OSC terminal title when a child process is active and is
	// either uninspected (empty procs) or a generic runtime wrapper (e.g. node,
	// bun, python). This prevents stale titles on idle shells AND prevents tools
	// like `vim claude.md` (title: "claude.md - VIM") from matching an agent.
	if !shellIdle && title != "" && allowsOSCTitleFallback(procs, shellPID) {
		if spec, ok := matchAgentTitle(title); ok {
			if foreground == "" {
				foreground = spec.id
			}
			return foreground, spec.id, spec.name
		}
	}

	return foreground, "", ""
}

func allowsOSCTitleFallback(procs []ProcessInfo, shellPID int) bool {
	if len(procs) == 0 {
		return true
	}
	sawNonShell := false
	for _, p := range procs {
		if p.PID == shellPID && shellPID > 0 {
			continue
		}
		name := commandDisplayName(p)
		if name == "" || isShellName(name) {
			continue
		}
		sawNonShell = true
		if !isRuntimeWrapper(name) {
			return false
		}
	}
	return sawNonShell || len(procs) > 0
}

func pickForegroundName(procs []ProcessInfo, shellPID int, shell string) string {
	var fallback string
	for _, p := range procs {
		name := commandDisplayName(p)
		if name == "" {
			continue
		}
		if p.PID != shellPID && !isShellName(name) {
			return name
		}
		if fallback == "" {
			fallback = name
		}
	}
	if fallback != "" {
		return fallback
	}
	return normalizeCommandBase(shell)
}

func commandDisplayName(p ProcessInfo) string {
	args := unwrapEnv(p.Args)
	if len(args) > 0 {
		if base := normalizeCommandBase(args[0]); base != "" {
			return base
		}
	}
	return normalizeCommandBase(p.ExecPath)
}

func matchAgentProcess(p ProcessInfo) (agentSpec, bool) {
	args := unwrapEnv(p.Args)
	execBase := normalizeCommandBase(p.ExecPath)
	if len(args) == 0 {
		return matchAgentToken(execBase)
	}

	cmd0 := normalizeCommandBase(args[0])
	if spec, ok := matchAgentToken(cmd0); ok {
		return spec, true
	}
	if spec, ok := matchAgentToken(execBase); ok {
		return spec, true
	}
	// Check full argv[0] path (e.g. /opt/homebrew/lib/node_modules/@anthropic-ai/claude-code/cli.js).
	if spec, ok := matchAgentPath(args[0]); ok {
		return spec, true
	}
	if spec, ok := matchAgentPath(p.ExecPath); ok {
		return spec, true
	}

	// Only inspect arguments when launched through a known runtime or package runner.
	return matchWrappedAgent(cmd0, execBase, args[1:])
}

func unwrapEnv(args []string) []string {
	for len(args) > 0 && normalizeCommandBase(args[0]) == "env" {
		i := 1
		for i < len(args) {
			arg := args[i]
			if arg == "--" {
				i++
				break
			}
			if strings.HasPrefix(arg, "-") {
				// Skip -u VAR / -C DIR style arguments that take a value.
				if arg == "-u" || arg == "-C" || arg == "-S" {
					i += 2
					continue
				}
				i++
				continue
			}
			if strings.Contains(arg, "=") {
				i++
				continue
			}
			break
		}
		if i >= len(args) {
			return nil
		}
		args = args[i:]
	}
	return args
}

func matchWrappedAgent(cmd0, execBase string, rest []string) (agentSpec, bool) {
	wrapper := cmd0
	if !isRuntimeWrapper(wrapper) {
		wrapper = execBase
	}
	if !isRuntimeWrapper(wrapper) {
		return agentSpec{}, false
	}

	switch {
	case isShellName(wrapper):
		// Only inspect `sh -c "<cmd> ..."` first command token or script path.
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			if arg == "-c" && i+1 < len(rest) {
				fields := strings.Fields(rest[i+1])
				if len(fields) > 0 {
					if spec, ok := matchAgentToken(normalizeCommandBase(fields[0])); ok {
						return spec, true
					}
					if spec, ok := matchAgentPath(fields[0]); ok {
						return spec, true
					}
				}
				return agentSpec{}, false
			}
			if strings.HasPrefix(arg, "-") {
				continue
			}
			if spec, ok := matchAgentPath(arg); ok {
				return spec, true
			}
			return agentSpec{}, false
		}
		return agentSpec{}, false

	case isPythonName(wrapper):
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			if arg == "-c" {
				return agentSpec{}, false
			}
			if arg == "-m" && i+1 < len(rest) {
				mod := strings.ToLower(strings.TrimSpace(rest[i+1]))
				mod = strings.Split(mod, ".")[0]
				return matchAgentToken(mod)
			}
			if strings.HasPrefix(arg, "-") {
				if arg == "-W" || arg == "-X" {
					i++
				}
				continue
			}
			return matchAgentPath(arg)
		}
		return agentSpec{}, false

	case wrapper == "node" || wrapper == "nodejs" || wrapper == "bun" || wrapper == "deno" || wrapper == "ruby" || wrapper == "perl":
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			if arg == "-e" || arg == "--eval" || arg == "-p" || arg == "--print" {
				return agentSpec{}, false
			}
			if arg == "run" && (wrapper == "bun" || wrapper == "deno") {
				continue
			}
			if strings.HasPrefix(arg, "-") {
				if arg == "-r" || arg == "--require" || arg == "--import" || arg == "--loader" {
					i++
				}
				continue
			}
			return matchAgentPath(arg)
		}
		return agentSpec{}, false

	case wrapper == "npx" || wrapper == "pnpx" || wrapper == "bunx" || wrapper == "uvx" || wrapper == "pipx":
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			if arg == "run" && wrapper == "pipx" {
				continue
			}
			if strings.HasPrefix(arg, "-") {
				if arg == "-p" || arg == "--package" || arg == "--from" {
					i++
				}
				continue
			}
			return matchAgentPackageOrToken(arg)
		}
		return agentSpec{}, false

	case wrapper == "uv":
		// Handle `uv run <agent>` or `uv tool run <agent>`.
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			if arg == "run" || arg == "tool" {
				continue
			}
			if strings.HasPrefix(arg, "-") {
				if arg == "--from" || arg == "--with" || arg == "-p" || arg == "--python" {
					i++
				}
				continue
			}
			return matchAgentPackageOrToken(arg)
		}
		return agentSpec{}, false

	case wrapper == "npm" || wrapper == "pnpm" || wrapper == "yarn":
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			if arg == "exec" || arg == "dlx" || arg == "run" || arg == "--" {
				continue
			}
			if strings.HasPrefix(arg, "-") {
				continue
			}
			return matchAgentPackageOrToken(arg)
		}
		return agentSpec{}, false
	}
	return agentSpec{}, false
}

func matchAgentPackageOrToken(raw string) (agentSpec, bool) {
	cleaned := stripVersionSuffix(strings.ToLower(strings.TrimSpace(raw)))
	if spec, ok := matchAgentToken(cleaned); ok {
		return spec, true
	}
	for _, spec := range knownAgents {
		for _, pkg := range spec.packages {
			if cleaned == pkg || strings.HasSuffix(cleaned, "/"+pkg) {
				return spec, true
			}
		}
	}
	return matchAgentPath(raw)
}

func stripVersionSuffix(pkg string) string {
	// Strip npm version specifiers like `@anthropic-ai/claude-code@latest` or `codex@0.1.0`.
	if strings.HasPrefix(pkg, "@") {
		if slash := strings.IndexByte(pkg, '/'); slash >= 0 {
			if at := strings.IndexByte(pkg[slash+1:], '@'); at >= 0 {
				return pkg[:slash+1+at]
			}
		}
		return pkg
	}
	if at := strings.IndexByte(pkg, '@'); at >= 0 {
		return pkg[:at]
	}
	return pkg
}

func matchAgentPath(raw string) (agentSpec, bool) {
	if raw == "" {
		return agentSpec{}, false
	}
	slashed := strings.ToLower(filepath.ToSlash(raw))
	for _, spec := range knownAgents {
		for _, pkg := range spec.packages {
			if slashed == pkg || strings.Contains(slashed, "/"+pkg+"/") || strings.HasSuffix(slashed, "/"+pkg) {
				return spec, true
			}
		}
	}
	base := strings.ToLower(filepath.Base(raw))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	return matchAgentToken(base)
}

func matchAgentToken(token string) (agentSpec, bool) {
	if token == "" {
		return agentSpec{}, false
	}
	for _, spec := range knownAgents {
		for _, t := range spec.tokens {
			if token == t {
				return spec, true
			}
		}
	}
	return agentSpec{}, false
}

func matchAgentTitle(title string) (agentSpec, bool) {
	lower := strings.ToLower(title)
	for _, spec := range knownAgents {
		for _, phrase := range spec.titles {
			if containsWordPhrase(lower, phrase) {
				return spec, true
			}
		}
	}
	return agentSpec{}, false
}

func containsWordPhrase(haystack, phrase string) bool {
	if phrase == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(haystack[start:], phrase)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(phrase)
		leftOK := pos == 0 || !isWordRune(lastRune(haystack[:pos]))
		rightOK := end == len(haystack) || !isWordRune(firstRune(haystack[end:]))
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}

func lastRune(s string) rune {
	r, _ := utf8.DecodeLastRuneInString(s)
	return r
}

func normalizeCommandBase(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	base := filepath.Base(raw)
	base = strings.TrimLeft(base, "-")
	return strings.ToLower(base)
}

func isShellName(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "fish", "dash", "ksh", "tcsh", "csh", "ash", "nu", "elvish":
		return true
	}
	return false
}

func isPythonName(name string) bool {
	if name == "python" || name == "python3" || name == "pypy3" {
		return true
	}
	return strings.HasPrefix(name, "python3.") || strings.HasPrefix(name, "python2.")
}

func isRuntimeWrapper(name string) bool {
	if isShellName(name) || isPythonName(name) {
		return true
	}
	switch name {
	case "node", "nodejs", "bun", "deno", "npx", "pnpx", "bunx", "npm", "pnpm", "yarn", "uv", "uvx", "pipx", "ruby", "perl":
		return true
	}
	return false
}

// SanitizeInput normalizes line endings to LF and strips raw ESC sequences,
// bracketed-paste markers, and unsafe C0/C1 control characters while preserving
// tabs, newlines, and valid Unicode text.
func SanitizeInput(text string) string {
	text = stripBracketedPasteMarkers(text)
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\t' || r == '\n' {
			b.WriteRune(r)
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func stripBracketedPasteMarkers(text string) string {
	for {
		next := strings.ReplaceAll(text, "\x1b[200~", "")
		next = strings.ReplaceAll(next, "\x1b[201~", "")
		if next == text {
			return text
		}
		text = next
	}
}

// parseLinuxStatPGRP extracts (ppid, pgrp) from Linux /proc/<pid>/stat bytes.
// The process comm field is enclosed in parentheses and may contain spaces or
// literal ')' characters, so fields are parsed after the final ')'.
func parseLinuxStatPGRP(stat []byte) (ppid, pgrp int, ok bool) {
	pp, pg, _, ok := parseLinuxStatIDs(stat)
	return pp, pg, ok
}

// parseLinuxStatIDs extracts (ppid, pgrp, session) from Linux /proc/<pid>/stat bytes.
func parseLinuxStatIDs(stat []byte) (ppid, pgrp, session int, ok bool) {
	_, pp, pg, sid, _, _, ok := parseLinuxStatSession(stat)
	return pp, pg, sid, ok
}

// parseLinuxStatSession extracts (state, ppid, pgrp, session, ttyNr, startTime)
// from Linux /proc/<pid>/stat bytes. ttyNr (field 7) and startTime (field 22)
// default to 0 if absent in truncated inputs.
func parseLinuxStatSession(stat []byte) (state byte, ppid, pgrp, session int, ttyNr, startTime int64, ok bool) {
	rparen := bytes.LastIndexByte(stat, ')')
	if rparen < 0 || rparen+1 >= len(stat) {
		return 0, 0, 0, 0, 0, 0, false
	}
	fields := strings.Fields(string(stat[rparen+1:]))
	// fields[0]=state (field 3), fields[1]=ppid (field 4), fields[2]=pgrp (field 5),
	// fields[3]=session (field 6), fields[4]=tty_nr (field 7), fields[19]=starttime (field 22).
	if len(fields) < 4 || len(fields[0]) == 0 {
		return 0, 0, 0, 0, 0, 0, false
	}
	pp, err1 := strconv.Atoi(fields[1])
	pg, err2 := strconv.Atoi(fields[2])
	sid, err3 := strconv.Atoi(fields[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, 0, 0, 0, false
	}
	if len(fields) > 4 {
		ttyNr, _ = strconv.ParseInt(fields[4], 10, 64)
	}
	if len(fields) > 19 {
		startTime, _ = strconv.ParseInt(fields[19], 10, 64)
	}
	return fields[0][0], pp, pg, sid, ttyNr, startTime, true
}

func sanitizeTitle(title string) string {
	var b strings.Builder
	count := 0
	for _, r := range title {
		if unicode.IsControl(r) {
			continue
		}
		if count >= 120 {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}
