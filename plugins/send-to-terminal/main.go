package main

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

var extensionLanguages = map[string]string{
	".go": "go", ".py": "python", ".pyi": "python",
	".js": "javascript", ".mjs": "javascript", ".cjs": "javascript", ".jsx": "jsx",
	".ts": "typescript", ".mts": "typescript", ".cts": "typescript", ".tsx": "tsx",
	".rs": "rust", ".c": "c", ".h": "c", ".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp", ".hpp": "cpp", ".hh": "cpp",
	".java": "java", ".kt": "kotlin", ".kts": "kotlin", ".swift": "swift",
	".rb": "ruby", ".php": "php", ".sh": "sh", ".bash": "bash", ".zsh": "zsh", ".fish": "fish",
	".ps1": "powershell", ".psm1": "powershell", ".psd1": "powershell", ".bat": "bat", ".cmd": "bat", ".cs": "csharp",
	".json": "json", ".yaml": "yaml", ".yml": "yaml", ".toml": "toml", ".xml": "xml",
	".html": "html", ".htm": "html", ".css": "css", ".scss": "scss", ".less": "less",
	".sql": "sql", ".md": "markdown", ".markdown": "markdown", ".proto": "protobuf",
	".lua": "lua", ".zig": "zig", ".ex": "elixir", ".exs": "elixir", ".erl": "erlang",
	".hs": "haskell", ".ml": "ocaml", ".r": "r", ".tf": "hcl", ".hcl": "hcl",
	".dockerfile": "dockerfile",
}

var basenameLanguages = map[string]string{
	"dockerfile":     "dockerfile",
	"makefile":       "makefile",
	"gnumakefile":    "makefile",
	"cmakelists.txt": "cmake",
	"go.mod":         "gomod",
}

type sendConfig struct {
	agentFormat    string
	terminalFormat string
	strategy       string
	emptyMode      string
	focus          bool
	patterns       []string
	maxBytes       int
}

func parseConfig(ctx *sunbookplugin.CallContext) (sendConfig, error) {
	agentFmt, ok := ctx.StringSetting("agent-format", "code-block")
	if !ok {
		return sendConfig{}, sunbookplugin.NewError("Invalid agent-format setting; use code-block, reference, or raw.")
	}
	agentFmt = strings.ToLower(strings.TrimSpace(agentFmt))
	switch agentFmt {
	case "code-block", "reference", "raw":
	default:
		return sendConfig{}, sunbookplugin.NewError("Invalid agent-format setting; use code-block, reference, or raw.")
	}

	termFmt, ok := ctx.StringSetting("terminal-format", "raw")
	if !ok {
		return sendConfig{}, sunbookplugin.NewError("Invalid terminal-format setting; use raw, code-block, or reference.")
	}
	termFmt = strings.ToLower(strings.TrimSpace(termFmt))
	switch termFmt {
	case "raw", "code-block", "reference":
	default:
		return sendConfig{}, sunbookplugin.NewError("Invalid terminal-format setting; use raw, code-block, or reference.")
	}

	strategy, ok := ctx.StringSetting("target-strategy", "auto")
	if !ok {
		return sendConfig{}, sunbookplugin.NewError("Invalid target-strategy setting; use auto, prefer-agent, or ask.")
	}
	strategy = strings.ToLower(strings.TrimSpace(strategy))
	switch strategy {
	case "auto", "prefer-agent", "ask":
	default:
		return sendConfig{}, sunbookplugin.NewError("Invalid target-strategy setting; use auto, prefer-agent, or ask.")
	}

	emptyMode, ok := ctx.StringSetting("empty-selection", "require")
	if !ok {
		return sendConfig{}, sunbookplugin.NewError("Invalid empty-selection setting; use require, current-line, or whole-file.")
	}
	emptyMode = strings.ToLower(strings.TrimSpace(emptyMode))
	switch emptyMode {
	case "require", "current-line", "whole-file":
	default:
		return sendConfig{}, sunbookplugin.NewError("Invalid empty-selection setting; use require, current-line, or whole-file.")
	}

	focusRaw, ok := ctx.StringSetting("focus-terminal", "yes")
	if !ok {
		return sendConfig{}, sunbookplugin.NewError("Invalid focus-terminal setting; use yes or no.")
	}
	focusRaw = strings.ToLower(strings.TrimSpace(focusRaw))
	var focus bool
	switch focusRaw {
	case "yes", "true", "1":
		focus = true
	case "no", "false", "0":
		focus = false
	default:
		return sendConfig{}, sunbookplugin.NewError("Invalid focus-terminal setting; use yes or no.")
	}

	rawPatterns, ok := ctx.StringSetting("agent-patterns", "")
	if !ok {
		return sendConfig{}, sunbookplugin.NewError("Invalid agent-patterns setting.")
	}
	var patterns []string
	for _, part := range strings.Split(rawPatterns, ",") {
		if trimmed := strings.ToLower(strings.TrimSpace(part)); trimmed != "" {
			patterns = append(patterns, trimmed)
		}
	}

	maxBytes, ok := ctx.IntSetting("max-bytes", 65536)
	if !ok || maxBytes < 1 || maxBytes > sunbookplugin.MaxTerminalText {
		return sendConfig{}, sunbookplugin.Errorf("Invalid max-bytes setting; expected an integer between 1 and %d.", sunbookplugin.MaxTerminalText)
	}

	return sendConfig{
		agentFormat:    agentFmt,
		terminalFormat: termFmt,
		strategy:       strategy,
		emptyMode:      emptyMode,
		focus:          focus,
		patterns:       patterns,
		maxBytes:       maxBytes,
	}, nil
}

func baseNameAnySep(path string) string {
	trimmed := strings.TrimRight(path, `/\`)
	if trimmed == "" {
		return ""
	}
	if idx := strings.LastIndexAny(trimmed, `/\`); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
}

func inferLanguage(path string) string {
	if path == "" {
		return ""
	}
	base := strings.ToLower(baseNameAnySep(path))
	if lang, ok := basenameLanguages[base]; ok {
		return lang
	}
	return extensionLanguages[filepath.Ext(base)]
}

func lineRange(text string, start, end int) (int, int) {
	startLine := strings.Count(text[:start], "\n") + 1
	var endLine int
	if end > start && text[end-1] == '\n' {
		endLine = strings.Count(text[:end-1], "\n") + 1
	} else {
		endLine = strings.Count(text[:end], "\n") + 1
	}
	if endLine < startLine {
		endLine = startLine
	}
	return startLine, endLine
}

type selectionChunk struct {
	start     int
	end       int
	startLine int
	endLine   int
	text      string
}

func extractSelections(doc *sunbookplugin.Document, emptyMode string) ([]selectionChunk, error) {
	if doc == nil {
		return nil, sunbookplugin.NewError("Open a document first.")
	}
	text := doc.Text
	type span struct{ a, b int }
	seen := make(map[span]bool)
	var chunks []selectionChunk
	for _, sel := range doc.Selections {
		snippet, start, end, err := sunbookplugin.SelectedText(doc, sel)
		if err != nil {
			return nil, err
		}
		if start == end || snippet == "" {
			continue
		}
		key := span{start, end}
		if seen[key] {
			continue
		}
		seen[key] = true
		sl, el := lineRange(text, start, end)
		chunks = append(chunks, selectionChunk{
			start: start, end: end, startLine: sl, endLine: el, text: snippet,
		})
	}
	if len(chunks) > 0 {
		sort.Slice(chunks, func(i, j int) bool {
			if chunks[i].start != chunks[j].start {
				return chunks[i].start < chunks[j].start
			}
			return chunks[i].end < chunks[j].end
		})
		return chunks, nil
	}
	if emptyMode == "require" {
		return nil, nil
	}
	if emptyMode == "whole-file" {
		if text == "" {
			return nil, nil
		}
		sl, el := lineRange(text, 0, len(text))
		return []selectionChunk{{start: 0, end: len(text), startLine: sl, endLine: el, text: text}}, nil
	}
	// current-line
	if text == "" {
		return nil, nil
	}
	head := 0
	if len(doc.Selections) > 0 {
		head = doc.Selections[0].Head
	}
	if head < 0 {
		head = 0
	}
	if head > len(text) {
		head = len(text)
	}
	lineStart := strings.LastIndexByte(text[:head], '\n')
	if lineStart < 0 {
		lineStart = 0
	} else {
		lineStart++
	}
	lineEnd := len(text)
	if idx := strings.IndexByte(text[head:], '\n'); idx >= 0 {
		lineEnd = head + idx
	}
	lineText := text[lineStart:lineEnd]
	if lineText == "" {
		return nil, nil
	}
	lineNo := strings.Count(text[:lineStart], "\n") + 1
	return []selectionChunk{{start: lineStart, end: lineEnd, startLine: lineNo, endLine: lineNo, text: lineText}}, nil
}

func extractWholeFile(doc *sunbookplugin.Document) ([]selectionChunk, error) {
	if doc == nil {
		return nil, sunbookplugin.NewError("Open a document first.")
	}
	if doc.Text == "" {
		return nil, nil
	}
	sl, el := lineRange(doc.Text, 0, len(doc.Text))
	return []selectionChunk{{start: 0, end: len(doc.Text), startLine: sl, endLine: el, text: doc.Text}}, nil
}

func safeBacktickFence(code string) string {
	maxRun, cur := 0, 0
	for i := 0; i < len(code); i++ {
		if code[i] == '`' {
			cur++
			if cur > maxRun {
				maxRun = cur
			}
		} else {
			cur = 0
		}
	}
	width := maxRun + 1
	if width < 3 {
		width = 3
	}
	return strings.Repeat("`", width)
}

func formatLineSpec(startLine, endLine int) string {
	if startLine == endLine {
		return fmt.Sprintf("L%d", startLine)
	}
	return fmt.Sprintf("L%d-L%d", startLine, endLine)
}

func formatChunks(doc *sunbookplugin.Document, chunks []selectionChunk, mode string, requirePathForRef bool) (string, error) {
	path := strings.TrimSpace(doc.Path)
	displayPath := path
	if displayPath == "" {
		displayPath = "Untitled"
	}
	if mode == "raw" {
		if len(chunks) == 1 {
			return chunks[0].text, nil
		}
		parts := make([]string, len(chunks))
		for i, c := range chunks {
			parts[i] = strings.TrimRight(c.text, "\n")
		}
		return strings.Join(parts, "\n"), nil
	}
	if mode == "reference" {
		if path == "" {
			if requirePathForRef {
				return "", sunbookplugin.NewError("Save the file first to send a @file reference, or use Send Selection to Agent Input.")
			}
			mode = "code-block"
		} else {
			refs := make([]string, len(chunks))
			for i, c := range chunks {
				refs[i] = fmt.Sprintf("@%s:%s", path, formatLineSpec(c.startLine, c.endLine))
			}
			return strings.Join(refs, " ") + " ", nil
		}
	}
	lang := inferLanguage(path)
	blocks := make([]string, len(chunks))
	for i, c := range chunks {
		loc := fmt.Sprintf("%s:%s", displayPath, formatLineSpec(c.startLine, c.endLine))
		body := strings.TrimRight(c.text, "\n")
		fence := safeBacktickFence(body)
		blocks[i] = fmt.Sprintf("`%s`\n%s%s\n%s\n%s", loc, fence, lang, body, fence)
	}
	return strings.Join(blocks, "\n\n") + "\n", nil
}

func checkPayloadSize(payload string, maxBytes int) error {
	size := len(payload)
	if size > maxBytes {
		return sunbookplugin.Errorf("Payload is %d UTF-8 bytes, exceeding the configured limit of %d bytes. Shrink the content or raise max-bytes in Configure.", size, maxBytes)
	}
	if size > sunbookplugin.MaxTerminalText {
		return sunbookplugin.Errorf("Payload exceeds the host limit of %d UTF-8 bytes.", sunbookplugin.MaxTerminalText)
	}
	return nil
}

func shlexQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		isSafe := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '@' || c == '%' || c == '+' || c == '=' || c == ':' || c == ',' || c == '.' || c == '/' || c == '-'
		if !isSafe {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func cmdQuote(s string) (string, error) {
	if s == "" {
		return `""`, nil
	}
	if strings.ContainsAny(s, "%!") {
		return "", sunbookplugin.NewError("Cannot safely quote a path containing '%' or '!' for cmd.exe without variable expansion; use PowerShell or send as an agent @reference instead.")
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		isSafe := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '@' || c == '+' || c == '=' || c == ':' || c == ',' || c == '.' || c == '/' || c == '\\' || c == '-'
		if !isSafe {
			safe = false
			break
		}
	}
	if safe {
		return s, nil
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`, nil
}

// isPowerShellSingleQuote reports whether r is treated by PowerShell's parser as
// a single-quote string delimiter (ASCII apostrophe plus Unicode typographic
// single quotes U+2018..U+201B).
func isPowerShellSingleQuote(r rune) bool {
	switch r {
	case '\'', '\u2018', '\u2019', '\u201a', '\u201b':
		return true
	}
	return false
}

// hasPowerShellSmartDoubleQuote reports whether s contains a Unicode
// typographic double quote (U+201C..U+201F) that PowerShell's parser treats as
// a double-quote string delimiter.
func hasPowerShellSmartDoubleQuote(s string) bool {
	for _, r := range s {
		if r >= '\u201c' && r <= '\u201f' {
			return true
		}
	}
	return false
}

func powershellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		isSafe := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '+' || c == '=' || c == ':' || c == '.' || c == '/' || c == '\\' || c == '-'
		if !isSafe {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	b.WriteByte('\'')
	for _, r := range s {
		b.WriteRune(r)
		if isPowerShellSingleQuote(r) {
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func quotePathForShell(path, shell, targetOS string) (string, error) {
	shellName := strings.TrimPrefix(baseNameAnySep(strings.TrimSpace(shell)), "-")
	shellName = strings.TrimSuffix(strings.ToLower(shellName), ".exe")
	switch shellName {
	case "bash", "zsh", "sh", "fish", "ash", "dash", "ksh", "csh", "tcsh":
		return shlexQuote(path), nil
	case "cmd":
		return cmdQuote(path)
	case "pwsh", "powershell":
		return powershellQuote(path), nil
	}
	osName := strings.ToLower(strings.TrimSpace(targetOS))
	if osName == "" {
		osName = runtime.GOOS
	}
	if osName == "windows" {
		// For unknown Windows shells, double quotes ("...") work across both
		// cmd and PowerShell (including non-ASCII paths like C:\用户\文档\a b.txt),
		// except when PowerShell smart double-quote delimiters or shell variable
		// expansion characters are present.
		if hasPowerShellSmartDoubleQuote(path) || strings.ContainsAny(path, "$`%!") {
			return powershellQuote(path), nil
		}
		return cmdQuote(path)
	}
	return shlexQuote(path), nil
}

func isAgentTerminal(term sunbookplugin.TerminalInfo, customPatterns []string) bool {
	if term.Exited {
		return false
	}
	if term.Agent != "" {
		return true
	}
	if len(customPatterns) == 0 {
		return false
	}
	fgRaw := strings.ToLower(term.Foreground)
	fgNorm := strings.TrimSuffix(fgRaw, ".exe")
	shellNorm := strings.TrimSuffix(strings.ToLower(term.Shell), ".exe")
	title := strings.ToLower(term.Title)
	for _, pat := range customPatterns {
		patNorm := strings.TrimSuffix(pat, ".exe")
		if fgRaw != "" && (strings.Contains(fgRaw, pat) || (patNorm != "" && strings.Contains(fgNorm, patNorm))) {
			return true
		}
		if title != "" && (fgNorm == "" || fgNorm != shellNorm) && (strings.Contains(title, pat) || (patNorm != "" && strings.Contains(title, patNorm))) {
			return true
		}
	}
	return false
}

func agentDisplayName(term sunbookplugin.TerminalInfo, customPatterns []string) string {
	if term.AgentName != "" {
		return term.AgentName
	}
	if isAgentTerminal(term, customPatterns) {
		if term.Foreground != "" {
			return term.Foreground
		}
		if term.Title != "" {
			return term.Title
		}
		return "Agent"
	}
	return ""
}

func selectionSummary(chunks []selectionChunk) string {
	totalLines := 0
	for _, c := range chunks {
		lines := c.endLine - c.startLine + 1
		if lines < 1 {
			lines = 1
		}
		totalLines += lines
	}
	if len(chunks) == 1 {
		return fmt.Sprintf("%d line(s)", totalLines)
	}
	return fmt.Sprintf("%d selections (%d lines)", len(chunks), totalLines)
}

type deliverOpts struct {
	buildTerminalPayload func(target *sunbookplugin.TerminalInfo) (string, error)
	buildAgentPayload    func() (string, error)
	summary              string
	cfg                  sendConfig
	forceAgent           bool
	forceChoose          bool
	submit               bool
	chooseTitle          string
	agentTitle           string
	agentSummary         string
	terminalSummary      string
}

func buildShellTerminalPayloads(
	build func(*sunbookplugin.TerminalInfo) (string, error),
) (string, map[string]string, map[string]string, error) {
	text, defaultErr := build(nil)
	families := []struct {
		key   string
		shell string
	}{
		{key: "posix", shell: "sh"},
		{key: "powershell", shell: "pwsh"},
		{key: "cmd", shell: "cmd"},
	}
	shellTexts := make(map[string]string, len(families))
	var shellErrors map[string]string
	for _, fam := range families {
		probe := sunbookplugin.TerminalInfo{Shell: fam.shell}
		txt, err := build(&probe)
		if err != nil {
			if shellErrors == nil {
				shellErrors = make(map[string]string)
			}
			shellErrors[fam.key] = err.Error()
			continue
		}
		shellTexts[fam.key] = txt
	}
	if defaultErr != nil {
		for _, fam := range families {
			if txt, ok := shellTexts[fam.key]; ok {
				text = txt
				defaultErr = nil
				break
			}
		}
	}
	if defaultErr != nil {
		return "", nil, nil, defaultErr
	}
	if len(shellErrors) == 0 && len(shellTexts) == len(families) {
		allSame := true
		for _, txt := range shellTexts {
			if txt != text {
				allSame = false
				break
			}
		}
		if allSame {
			return text, nil, nil, nil
		}
	}
	if len(shellTexts) == 0 {
		shellTexts = nil
	}
	return text, shellTexts, shellErrors, nil
}

func deliverPayloads(ctx *sunbookplugin.CallContext, opts deliverOpts) (sunbookplugin.Result, error) {
	if !ctx.HasCapability("terminal.write.v1") {
		return sunbookplugin.Result{}, sunbookplugin.NewError("Update SunBook to a version that supports sending text to terminals.")
	}
	var running []sunbookplugin.TerminalInfo
	var active *sunbookplugin.TerminalInfo
	var agents []sunbookplugin.TerminalInfo
	var agentIDs []int
	for _, t := range ctx.Terminals {
		if t.Exited {
			continue
		}
		running = append(running, t)
		if t.Active && active == nil {
			tc := t
			active = &tc
		}
		if isAgentTerminal(t, opts.cfg.patterns) {
			agents = append(agents, t)
			agentIDs = append(agentIDs, t.ID)
		}
	}
	agentDesc := opts.agentSummary
	if agentDesc == "" {
		agentDesc = opts.summary
	}
	termDesc := opts.terminalSummary
	if termDesc == "" {
		termDesc = opts.summary
	}
	chooseTitle := opts.chooseTitle
	if chooseTitle == "" {
		chooseTitle = "Send Selection to Terminal / Agent"
	}
	agentTitle := opts.agentTitle
	if agentTitle == "" {
		agentTitle = "Send Selection to Agent Input"
	}

	if opts.forceChoose {
		tp, shellTexts, shellErrors, err := buildShellTerminalPayloads(opts.buildTerminalPayload)
		if err != nil {
			return sunbookplugin.Result{}, err
		}
		ap, err := opts.buildAgentPayload()
		if err != nil {
			return sunbookplugin.Result{}, err
		}
		return sunbookplugin.Result{
			Title: chooseTitle,
			Terminal: &sunbookplugin.TerminalAction{
				Text:             tp,
				AgentText:        ap,
				ShellTexts:       shellTexts,
				ShellErrors:      shellErrors,
				AgentTerminalIDs: agentIDs,
				Submit:           opts.submit,
				Focus:            opts.cfg.focus,
				ChooseTarget:     true,
				StartIfNeeded:    true,
				TargetMode:       "auto",
			},
		}, nil
	}

	if opts.forceAgent {
		ap, err := opts.buildAgentPayload()
		if err != nil {
			return sunbookplugin.Result{}, err
		}
		var activeAgent *sunbookplugin.TerminalInfo
		for i := range agents {
			if agents[i].Active {
				activeAgent = &agents[i]
				break
			}
		}
		if activeAgent != nil {
			label := agentDisplayName(*activeAgent, opts.cfg.patterns)
			return sunbookplugin.Result{
				Message: fmt.Sprintf("Sent %s to %s input box (Terminal %d)", agentDesc, label, activeAgent.ID),
				Terminal: &sunbookplugin.TerminalAction{
					TerminalID: activeAgent.ID,
					Text:       ap,
					Submit:     opts.submit,
					Focus:      opts.cfg.focus,
					TargetMode: "agent",
				},
			}, nil
		}
		if len(agents) == 1 {
			target := agents[0]
			label := agentDisplayName(target, opts.cfg.patterns)
			return sunbookplugin.Result{
				Message: fmt.Sprintf("Sent %s to %s input box (Terminal %d)", agentDesc, label, target.ID),
				Terminal: &sunbookplugin.TerminalAction{
					TerminalID: target.ID,
					Text:       ap,
					Submit:     opts.submit,
					Focus:      opts.cfg.focus,
					TargetMode: "agent",
				},
			}, nil
		}
		if len(agents) > 1 || len(running) > 0 {
			return sunbookplugin.Result{
				Title: agentTitle,
				Terminal: &sunbookplugin.TerminalAction{
					Text:             ap,
					AgentText:        ap,
					AgentTerminalIDs: agentIDs,
					Submit:           opts.submit,
					Focus:            opts.cfg.focus,
					ChooseTarget:     true,
					StartIfNeeded:    false,
					TargetMode:       "agent",
				},
			}, nil
		}
		return sunbookplugin.Result{
			Message: "No running SunBook terminal with an agent. Press F4 to open a terminal and start your agent.",
		}, nil
	}

	if opts.cfg.strategy == "ask" && len(running) > 1 {
		tp, shellTexts, shellErrors, err := buildShellTerminalPayloads(opts.buildTerminalPayload)
		if err != nil {
			return sunbookplugin.Result{}, err
		}
		ap, err := opts.buildAgentPayload()
		if err != nil {
			return sunbookplugin.Result{}, err
		}
		return sunbookplugin.Result{
			Title: chooseTitle,
			Terminal: &sunbookplugin.TerminalAction{
				Text:             tp,
				AgentText:        ap,
				ShellTexts:       shellTexts,
				ShellErrors:      shellErrors,
				AgentTerminalIDs: agentIDs,
				Submit:           opts.submit,
				Focus:            opts.cfg.focus,
				ChooseTarget:     true,
				StartIfNeeded:    true,
				TargetMode:       "auto",
			},
		}, nil
	}

	if opts.cfg.strategy == "prefer-agent" && len(agents) > 0 {
		ap, err := opts.buildAgentPayload()
		if err != nil {
			return sunbookplugin.Result{}, err
		}
		var target *sunbookplugin.TerminalInfo
		for i := range agents {
			if agents[i].Active {
				target = &agents[i]
				break
			}
		}
		if target == nil && len(agents) == 1 {
			target = &agents[0]
		}
		if target == nil {
			return sunbookplugin.Result{
				Title: agentTitle,
				Terminal: &sunbookplugin.TerminalAction{
					Text:             ap,
					AgentText:        ap,
					AgentTerminalIDs: agentIDs,
					Submit:           opts.submit,
					Focus:            opts.cfg.focus,
					ChooseTarget:     true,
					StartIfNeeded:    false,
					TargetMode:       "agent",
				},
			}, nil
		}
		label := agentDisplayName(*target, opts.cfg.patterns)
		verb := "Sent"
		if opts.submit {
			verb = "Sent & submitted"
		}
		return sunbookplugin.Result{
			Message: fmt.Sprintf("%s %s to %s input box (Terminal %d)", verb, agentDesc, label, target.ID),
			Terminal: &sunbookplugin.TerminalAction{
				TerminalID: target.ID,
				Text:       ap,
				Submit:     opts.submit,
				Focus:      opts.cfg.focus,
				TargetMode: "agent",
			},
		}, nil
	}

	target := active
	if target == nil {
		if len(agents) == 1 {
			target = &agents[0]
		} else if len(running) > 0 {
			target = &running[0]
		}
	}
	if target != nil {
		if isAgentTerminal(*target, opts.cfg.patterns) {
			ap, err := opts.buildAgentPayload()
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			label := agentDisplayName(*target, opts.cfg.patterns)
			verb := "Sent"
			if opts.submit {
				verb = "Sent & submitted"
			}
			return sunbookplugin.Result{
				Message: fmt.Sprintf("%s %s to %s input box (Terminal %d)", verb, agentDesc, label, target.ID),
				Terminal: &sunbookplugin.TerminalAction{
					TerminalID: target.ID,
					Text:       ap,
					Submit:     opts.submit,
					Focus:      opts.cfg.focus,
					TargetMode: "agent",
				},
			}, nil
		}
		tp, err := opts.buildTerminalPayload(target)
		if err != nil {
			return sunbookplugin.Result{}, err
		}
		verb := "Sent"
		if opts.submit {
			verb = "Sent & ran"
		}
		fg := target.Foreground
		if fg == "" {
			fg = target.Shell
		}
		if fg == "" {
			fg = "terminal"
		}
		return sunbookplugin.Result{
			Message: fmt.Sprintf("%s %s to Terminal %d (%s)", verb, termDesc, target.ID, fg),
			Terminal: &sunbookplugin.TerminalAction{
				TerminalID: target.ID,
				Text:       tp,
				Submit:     opts.submit,
				Focus:      opts.cfg.focus,
				TargetMode: "shell",
			},
		}, nil
	}

	tp, shellTexts, shellErrors, err := buildShellTerminalPayloads(opts.buildTerminalPayload)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	return sunbookplugin.Result{
		Terminal: &sunbookplugin.TerminalAction{
			Text:          tp,
			ShellTexts:    shellTexts,
			ShellErrors:   shellErrors,
			Submit:        opts.submit,
			Focus:         opts.cfg.focus,
			StartIfNeeded: true,
			TargetMode:    "auto",
		},
	}, nil
}

func sendChunks(ctx *sunbookplugin.CallContext, chunks []selectionChunk, cfg sendConfig, forceAgent, forceChoose, submit, refOnly bool) (sunbookplugin.Result, error) {
	buildAgent := func() (string, error) {
		var payload string
		var err error
		if refOnly {
			payload, err = formatChunks(ctx.Document, chunks, "reference", true)
		} else if submit {
			payload, err = formatChunks(ctx.Document, chunks, "raw", false)
		} else {
			payload, err = formatChunks(ctx.Document, chunks, cfg.agentFormat, false)
		}
		if err != nil {
			return "", err
		}
		if err = checkPayloadSize(payload, cfg.maxBytes); err != nil {
			return "", err
		}
		return payload, nil
	}
	buildTerm := func(_ *sunbookplugin.TerminalInfo) (string, error) {
		var payload string
		var err error
		if refOnly {
			payload, err = formatChunks(ctx.Document, chunks, "reference", true)
		} else if submit {
			payload, err = formatChunks(ctx.Document, chunks, "raw", false)
		} else {
			payload, err = formatChunks(ctx.Document, chunks, cfg.terminalFormat, false)
		}
		if err != nil {
			return "", err
		}
		if err = checkPayloadSize(payload, cfg.maxBytes); err != nil {
			return "", err
		}
		return payload, nil
	}
	chooseTitle := "Send Selection to Terminal / Agent"
	if forceChoose {
		chooseTitle = "Choose Terminal & Send Selection"
	}
	return deliverPayloads(ctx, deliverOpts{
		buildTerminalPayload: buildTerm,
		buildAgentPayload:    buildAgent,
		summary:              selectionSummary(chunks),
		cfg:                  cfg,
		forceAgent:           forceAgent,
		forceChoose:          forceChoose,
		submit:               submit,
		chooseTitle:          chooseTitle,
	})
}

func sendFilePath(ctx *sunbookplugin.CallContext, cfg sendConfig) (sunbookplugin.Result, error) {
	path := strings.TrimSpace(ctx.Document.Path)
	base := baseNameAnySep(path)
	if base == "" || base == "." {
		base = path
	}
	targetOS := ""
	if ctx.Workspace != nil {
		targetOS = ctx.Workspace.OS
	}
	buildAgent := func() (string, error) {
		payload := "@" + path + " "
		if err := checkPayloadSize(payload, cfg.maxBytes); err != nil {
			return "", err
		}
		return payload, nil
	}
	buildTerm := func(target *sunbookplugin.TerminalInfo) (string, error) {
		shell := ""
		if target != nil {
			shell = target.Shell
		}
		quoted, err := quotePathForShell(path, shell, targetOS)
		if err != nil {
			return "", err
		}
		payload := quoted + " "
		if err := checkPayloadSize(payload, cfg.maxBytes); err != nil {
			return "", err
		}
		return payload, nil
	}
	return deliverPayloads(ctx, deliverOpts{
		buildTerminalPayload: buildTerm,
		buildAgentPayload:    buildAgent,
		summary:              base,
		cfg:                  cfg,
		chooseTitle:          "Send File to Terminal / Agent",
		agentTitle:           "Send File Reference to Agent Input",
		agentSummary:         "@" + base + " reference",
		terminalSummary:      base + " path",
	})
}

func newPlugin() *sunbookplugin.Plugin {
	return sunbookplugin.New(map[string]sunbookplugin.Handler{
		"send": func(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
			if ctx.Document == nil {
				return sunbookplugin.Result{}, sunbookplugin.NewError("Open a document first.")
			}
			cfg, err := parseConfig(ctx)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			chunks, err := extractSelections(ctx.Document, "require")
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			if len(chunks) > 0 {
				return sendChunks(ctx, chunks, cfg, false, false, false, false)
			}
			if strings.TrimSpace(ctx.Document.Path) != "" {
				return sendFilePath(ctx, cfg)
			}
			chunks, err = extractWholeFile(ctx.Document)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			if len(chunks) > 0 {
				return sendChunks(ctx, chunks, cfg, false, false, false, false)
			}
			return sunbookplugin.Result{Message: "Open a file or select text first."}, nil
		},
		"send-selection": func(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
			cfg, err := parseConfig(ctx)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			chunks, err := extractSelections(ctx.Document, cfg.emptyMode)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			if len(chunks) == 0 {
				return sunbookplugin.Result{Message: "Select text first, or run Send File to Terminal / Agent."}, nil
			}
			return sendChunks(ctx, chunks, cfg, false, false, false, false)
		},
		"send-to-agent": func(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
			cfg, err := parseConfig(ctx)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			chunks, err := extractSelections(ctx.Document, cfg.emptyMode)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			if len(chunks) == 0 {
				return sunbookplugin.Result{Message: "Select text first, then run Send Selection to Agent Input."}, nil
			}
			return sendChunks(ctx, chunks, cfg, true, false, false, false)
		},
		"send-reference-to-agent": func(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
			cfg, err := parseConfig(ctx)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			chunks, err := extractSelections(ctx.Document, cfg.emptyMode)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			if len(chunks) == 0 {
				return sunbookplugin.Result{Message: "Select text first, then run Send Selection Reference to Agent."}, nil
			}
			return sendChunks(ctx, chunks, cfg, true, false, false, true)
		},
		"choose-terminal": func(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
			cfg, err := parseConfig(ctx)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			chunks, err := extractSelections(ctx.Document, cfg.emptyMode)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			if len(chunks) == 0 {
				return sunbookplugin.Result{Message: "Select text first, then choose a terminal."}, nil
			}
			return sendChunks(ctx, chunks, cfg, false, true, false, false)
		},
		"send-and-run": func(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
			cfg, err := parseConfig(ctx)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			chunks, err := extractSelections(ctx.Document, cfg.emptyMode)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			if len(chunks) == 0 {
				return sunbookplugin.Result{Message: "Select text first, then run Send Selection & Submit."}, nil
			}
			return sendChunks(ctx, chunks, cfg, false, false, true, false)
		},
		"send-file": func(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
			cfg, err := parseConfig(ctx)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			chunks, err := extractWholeFile(ctx.Document)
			if err != nil {
				return sunbookplugin.Result{}, err
			}
			if len(chunks) == 0 {
				return sunbookplugin.Result{Message: "Document is empty."}, nil
			}
			return sendChunks(ctx, chunks, cfg, false, false, false, false)
		},
	})
}

func main() {
	newPlugin().Run()
}
