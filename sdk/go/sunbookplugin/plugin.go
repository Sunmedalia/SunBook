package sunbookplugin

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Handler executes a single plugin command and returns a validated API v1 Result.
type Handler func(ctx *CallContext) (Result, error)

// Plugin serves SunBook JSON-RPC 2.0 requests over newline-delimited stdio.
type Plugin struct {
	mu           sync.RWMutex
	commands     map[string]Handler
	initialized  bool
	capabilities map[string]bool
}

// New creates a Plugin serving the given command map.
func New(commands map[string]Handler) *Plugin {
	copied := make(map[string]Handler, len(commands))
	for k, v := range commands {
		copied[k] = v
	}
	return &Plugin{
		commands:     copied,
		capabilities: make(map[string]bool),
	}
}

// SelectedText returns the selected substring and normalized UTF-8 byte offsets
// [start, end) from doc. Reversed selections (anchor > head) are normalized.
// Offsets outside the document or splitting a multi-byte UTF-8 sequence fail.
func SelectedText(doc *Document, sel Position) (string, int, int, error) {
	if doc == nil {
		return "", 0, 0, NewError("Open a document first")
	}
	start, end := sel.Anchor, sel.Head
	if start > end {
		start, end = end, start
	}
	if start < 0 || end > len(doc.Text) {
		return "", 0, 0, NewError("Selection outside document")
	}
	if start < len(doc.Text) && !utf8.RuneStart(doc.Text[start]) {
		return "", 0, 0, NewError("Selection start is not on a UTF-8 character boundary")
	}
	if end < len(doc.Text) && !utf8.RuneStart(doc.Text[end]) {
		return "", 0, 0, NewError("Selection end is not on a UTF-8 character boundary")
	}
	part := doc.Text[start:end]
	if !utf8.ValidString(part) {
		return "", 0, 0, NewError("Selection is not valid UTF-8")
	}
	return part, start, end, nil
}

// Dispatch processes a single JSON-RPC method and raw JSON object params.
// This is exported so plugin unit tests can invoke commands directly without pipes.
func (p *Plugin) Dispatch(method string, rawParams json.RawMessage) (any, *Error) {
	paramsObj, rpcErr := decodeObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}

	switch method {
	case "initialize":
		return p.handleInitialize(paramsObj)
	case "ping":
		p.mu.RLock()
		init := p.initialized
		p.mu.RUnlock()
		if !init {
			return nil, NewErrorWithCode(-32002, "Initialize first")
		}
		return map[string]any{}, nil
	case "execute":
		return p.handleExecute(paramsObj)
	default:
		p.mu.RLock()
		init := p.initialized
		p.mu.RUnlock()
		if !init {
			return nil, NewErrorWithCode(-32002, "Initialize first")
		}
		return nil, NewErrorWithCode(-32601, "Unknown method")
	}
}

func (p *Plugin) handleInitialize(params map[string]json.RawMessage) (any, *Error) {
	rawVer, ok := params["protocolVersion"]
	if !ok {
		return nil, NewErrorWithCode(-32602, "Unsupported protocol")
	}
	ver, ok := decodeExactInt(rawVer)
	if !ok || ver != APIVersion {
		return nil, NewErrorWithCode(-32602, "Unsupported protocol")
	}
	caps := make(map[string]bool)
	if rawCaps, exists := params["capabilities"]; exists && !isJSONNull(rawCaps) {
		var list []string
		if err := json.Unmarshal(rawCaps, &list); err != nil {
			return nil, NewErrorWithCode(-32602, "capabilities must be an array of strings")
		}
		for _, c := range list {
			caps[c] = true
		}
	}
	p.mu.Lock()
	p.initialized = true
	p.capabilities = caps
	p.mu.Unlock()
	return map[string]any{"protocolVersion": APIVersion}, nil
}

func (p *Plugin) handleExecute(params map[string]json.RawMessage) (any, *Error) {
	p.mu.RLock()
	init := p.initialized
	capsCopy := make(map[string]bool, len(p.capabilities))
	for k, v := range p.capabilities {
		capsCopy[k] = v
	}
	p.mu.RUnlock()

	if !init {
		return nil, NewErrorWithCode(-32002, "Initialize first")
	}

	rawCmd, ok := params["command"]
	if !ok {
		return nil, NewErrorWithCode(-32601, "Unknown command")
	}
	var command string
	if err := json.Unmarshal(rawCmd, &command); err != nil {
		return nil, NewErrorWithCode(-32601, "Unknown command")
	}
	p.mu.RLock()
	handler, exists := p.commands[command]
	p.mu.RUnlock()
	if !exists || handler == nil {
		return nil, NewErrorWithCode(-32601, "Unknown command")
	}

	settings := make(map[string]any)
	if rawSettings, has := params["settings"]; has && !isJSONNull(rawSettings) {
		dec := json.NewDecoder(bytes.NewReader(rawSettings))
		dec.UseNumber()
		var parsed map[string]any
		if err := dec.Decode(&parsed); err != nil || parsed == nil {
			return nil, NewErrorWithCode(-32602, "settings must be an object")
		}
		settings = parsed
	}

	var doc *Document
	if rawDoc, has := params["document"]; has && !isJSONNull(rawDoc) {
		var d Document
		if err := json.Unmarshal(rawDoc, &d); err != nil {
			return nil, NewErrorWithCode(-32602, "document must be an object")
		}
		doc = &d
	}

	var terminals []TerminalInfo
	if rawTerms, has := params["terminals"]; has && !isJSONNull(rawTerms) {
		var rawList []json.RawMessage
		if err := json.Unmarshal(rawTerms, &rawList); err != nil {
			return nil, NewErrorWithCode(-32602, "terminals must be an array of objects")
		}
		terminals = make([]TerminalInfo, 0, len(rawList))
		for _, item := range rawList {
			if _, objErr := decodeObject(item); objErr != nil {
				return nil, NewErrorWithCode(-32602, "terminals must be an array of objects")
			}
			var ti TerminalInfo
			if err := json.Unmarshal(item, &ti); err != nil {
				return nil, NewErrorWithCode(-32602, "terminals must be an array of objects")
			}
			terminals = append(terminals, ti)
		}
	}

	var inlineCtx *InlineCompletionContext
	if rawIC, has := params["inlineCompletion"]; has && !isJSONNull(rawIC) {
		if _, objErr := decodeObject(rawIC); objErr != nil {
			return nil, NewErrorWithCode(-32602, "inlineCompletion must be an object")
		}
		var ic InlineCompletionContext
		if err := json.Unmarshal(rawIC, &ic); err != nil {
			return nil, NewErrorWithCode(-32602, "inlineCompletion must be an object")
		}
		inlineCtx = &ic
	}

	var workspaceCtx *WorkspaceContext
	if rawWS, has := params["workspace"]; has && !isJSONNull(rawWS) {
		if _, objErr := decodeObject(rawWS); objErr != nil {
			return nil, NewErrorWithCode(-32602, "workspace must be an object")
		}
		var ws WorkspaceContext
		if err := json.Unmarshal(rawWS, &ws); err != nil {
			return nil, NewErrorWithCode(-32602, "workspace must be an object")
		}
		workspaceCtx = &ws
	}

	var hostMetrics *HostMetrics
	if rawHM, has := params["hostMetrics"]; has && !isJSONNull(rawHM) {
		if _, objErr := decodeObject(rawHM); objErr != nil {
			return nil, NewErrorWithCode(-32602, "hostMetrics must be an object")
		}
		var hm HostMetrics
		if err := json.Unmarshal(rawHM, &hm); err != nil {
			return nil, NewErrorWithCode(-32602, "hostMetrics must be an object")
		}
		hostMetrics = &hm
	}

	var hostMetricsErr string
	if rawHME, has := params["hostMetricsError"]; has && !isJSONNull(rawHME) {
		if err := json.Unmarshal(rawHME, &hostMetricsErr); err != nil {
			return nil, NewErrorWithCode(-32602, "hostMetricsError must be a string")
		}
	}

	var networkProxy string
	if rawNP, has := params["networkProxy"]; has && !isJSONNull(rawNP) {
		if err := json.Unmarshal(rawNP, &networkProxy); err != nil {
			return nil, NewErrorWithCode(-32602, "networkProxy must be a string")
		}
	}

	ctx := &CallContext{
		Command:          command,
		Capabilities:     capsCopy,
		Workspace:        workspaceCtx,
		Document:         doc,
		Settings:         settings,
		Terminals:        terminals,
		InlineCompletion: inlineCtx,
		HostMetrics:      hostMetrics,
		HostMetricsError: hostMetricsErr,
		NetworkProxy:     networkProxy,
	}

	res, err := handler(ctx)
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			return nil, pe
		}
		return nil, NewError(err.Error())
	}
	if valErr := validateResult(&res, capsCopy); valErr != nil {
		return nil, valErr
	}
	return res, nil
}

func validateResult(res *Result, caps map[string]bool) *Error {
	if len(res.Title) > MaxTitleBytes || !utf8.ValidString(res.Title) {
		return NewError("title exceeds the host's text limit")
	}
	if len(res.Message) > MaxMessageBytes || !utf8.ValidString(res.Message) {
		return NewError("message exceeds the host's text limit")
	}
	if len(res.Body) > MaxBodyBytes || !utf8.ValidString(res.Body) {
		return NewError("body exceeds the host's text limit")
	}
	if len(res.Edits) > MaxEdits {
		return NewError("edits must be an array of at most 10000 changes")
	}
	for _, ed := range res.Edits {
		if ed.Start < 0 || ed.End < ed.Start || !utf8.ValidString(ed.Text) || strings.ContainsRune(ed.Text, 0) {
			return NewError("edits contain invalid byte range or non-UTF-8/NUL text")
		}
	}
	if res.Preview != nil {
		pv := res.Preview
		if !caps["preview.markdown"] {
			return NewError("Update SunBook to a version that supports split Markdown previews.")
		}
		if pv.Mode == "static" {
			if !caps["preview.markdown.static"] {
				return NewError("Update SunBook to support read-only explanation splits.")
			}
			if len(res.Edits) > 0 {
				return NewError("Static previews cannot propose document edits")
			}
		}
		if (pv.Mode != "" && pv.Mode != "static") || pv.Kind != "markdown" ||
			len(pv.Text) > MaxPreviewBytes || !utf8.ValidString(pv.Text) || strings.ContainsRune(pv.Text, 0) {
			return NewError("preview must contain Markdown text up to 1 MiB without NUL")
		}
	}
	if res.Popover != nil {
		pop := res.Popover
		if !caps["popover.v1"] {
			return NewError("Update SunBook to a version that supports floating plugin popovers.")
		}
		if len(res.Edits) > 0 || res.Preview != nil || res.Terminal != nil || res.InlineCompletion != nil {
			return NewError("Popover cannot be combined with edits, preview, terminal or inlineCompletion")
		}
		if pop.Anchor != "" && pop.Anchor != "statusBar" {
			return NewError("popover.anchor must be statusBar")
		}
		if pop.Title != "" && !validSingleLineText(pop.Title, MaxPopoverTitleBytes, MaxPopoverTitleCols) {
			return NewError("popover.title must be single-line UTF-8 up to 120 bytes and 80 columns without control characters")
		}
		if pop.Subtitle != "" && !validSingleLineText(pop.Subtitle, MaxPopoverSubtitleBytes, MaxPopoverSubtitleCols) {
			return NewError("popover.subtitle must be single-line UTF-8 up to 160 bytes and 120 columns without control characters")
		}
		if pop.Footer != "" && !validSingleLineText(pop.Footer, MaxPopoverFooterBytes, MaxPopoverFooterCols) {
			return NewError("popover.footer must be single-line UTF-8 up to 160 bytes and 120 columns without control characters")
		}
		if pop.Width < 0 || pop.Width > 120 {
			return NewError("popover.width must be between 0 and 120")
		}
		if pop.MaxHeight < 0 || pop.MaxHeight > 60 {
			return NewError("popover.maxHeight must be between 0 and 60")
		}
		if pop.RefreshSeconds < 0 || pop.RefreshSeconds > 300 {
			return NewError("popover.refreshSeconds must be between 0 and 300")
		}
		if len(pop.Tabs) > 0 {
			if len(pop.Tabs) > MaxPopoverTabs {
				return Errorf("popover.tabs allows at most %d entries", MaxPopoverTabs)
			}
			seen := make(map[string]bool, len(pop.Tabs))
			totalBytes := 0
			for _, tab := range pop.Tabs {
				if strings.TrimSpace(tab.ID) == "" || !validSingleLineText(tab.ID, MaxPopoverTabIDBytes, MaxPopoverTabIDCols) || seen[tab.ID] {
					return NewError("popover.tabs contains an invalid or duplicate tab id")
				}
				seen[tab.ID] = true
				if strings.TrimSpace(tab.Title) == "" || !validSingleLineText(tab.Title, MaxPopoverTabTitleBytes, MaxPopoverTabTitleCols) {
					return NewError("popover.tabs title must be non-empty single-line UTF-8 up to 96 bytes and 24 columns")
				}
				if tab.Kind != "" && tab.Kind != "markdown" {
					return NewError("popover.tabs kind must be markdown")
				}
				if len(tab.Text) > MaxPopoverTextBytes || !utf8.ValidString(tab.Text) || strings.ContainsRune(tab.Text, 0) {
					return NewError("popover.tabs text must be UTF-8 up to 256 KiB without NUL")
				}
				totalBytes += len(tab.Text)
				if totalBytes > MaxPopoverTotalTextBytes {
					return NewError("popover.tabs total text exceeds 512 KiB")
				}
			}
			if pop.ActiveTab != "" && !seen[pop.ActiveTab] {
				return NewError("popover.activeTab does not match any tab id")
			}
		} else {
			if pop.Kind != "" && pop.Kind != "markdown" {
				return NewError("popover.kind must be markdown")
			}
			if len(pop.Text) > MaxPopoverTextBytes || !utf8.ValidString(pop.Text) || strings.ContainsRune(pop.Text, 0) {
				return NewError("popover.text must be UTF-8 up to 256 KiB without NUL")
			}
			if pop.ActiveTab != "" {
				return NewError("popover.activeTab requires tabs")
			}
		}
	}
	if res.Terminal != nil {
		t := res.Terminal
		if !caps["terminal.write.v1"] {
			return NewError("Update SunBook to a version that supports sending text to terminals.")
		}
		if len(res.Edits) > 0 || res.Preview != nil {
			return NewError("Terminal actions cannot be combined with document edits or previews")
		}
		if t.Text == "" || len(t.Text) > MaxTerminalText || !utf8.ValidString(t.Text) || strings.ContainsRune(t.Text, 0) {
			return NewError("terminal.text must be non-empty UTF-8 text up to 256 KiB without NUL")
		}
		if t.AgentText != "" && (len(t.AgentText) > MaxTerminalText || !utf8.ValidString(t.AgentText) || strings.ContainsRune(t.AgentText, 0)) {
			return NewError("terminal.agentText must be UTF-8 text up to 256 KiB without NUL")
		}
		if t.TerminalID < 0 {
			return NewError("terminal.terminalId must be a non-negative integer")
		}
		if len(t.AgentTerminalIDs) > MaxAgentTerminalIDs {
			return NewError("terminal.agentTerminalIds must be an array of at most 64 positive integers")
		}
		for _, id := range t.AgentTerminalIDs {
			if id <= 0 {
				return NewError("terminal.agentTerminalIds must be an array of at most 64 positive integers")
			}
		}
		switch t.TargetMode {
		case "", "auto", "agent", "shell":
		default:
			return NewError("terminal.targetMode must be auto, agent or shell")
		}
	}
	if res.StatusBar != nil {
		sb := res.StatusBar
		if !caps["statusbar.v1"] {
			return NewError("Update SunBook to a version that supports plugin status bar items.")
		}
		if !validStatusBarText(sb.Text, MaxStatusBarTextBytes) {
			return NewError("statusBar.text must be single-line UTF-8 up to 160 bytes without control characters")
		}
		if sb.ShortText != "" && !validStatusBarText(sb.ShortText, MaxStatusBarShortBytes) {
			return NewError("statusBar.shortText must be single-line UTF-8 up to 80 bytes without control characters")
		}
		if sb.Tooltip != "" && !validStatusBarText(sb.Tooltip, MaxStatusBarTooltipBytes) {
			return NewError("statusBar.tooltip must be single-line UTF-8 up to 200 bytes without control characters")
		}
		switch sb.Tone {
		case "", "normal", "muted", "accent", "success", "warning", "danger":
		default:
			return NewError("statusBar.tone must be normal, muted, accent, success, warning or danger")
		}
		if sb.IntervalSeconds < 0 || sb.IntervalSeconds > 300 {
			return NewError("statusBar.intervalSeconds must be an integer between 1 and 300")
		}
	}
	if res.InlineCompletion != nil {
		ic := res.InlineCompletion
		if !caps["completion.inline.v1"] {
			return NewError("Update SunBook to a version that supports inline completion plugins.")
		}
		if len(res.Edits) > 0 || res.Preview != nil || res.Popover != nil || res.Terminal != nil || res.StatusBar != nil {
			return NewError("inlineCompletion cannot be combined with edits, preview, popover, terminal or statusBar")
		}
		if ic.Items == nil {
			ic.Items = []InlineCompletionItem{}
		}
		if len(ic.Items) > MaxInlineCompletionItems {
			return Errorf("inlineCompletion.items allows at most %d entries", MaxInlineCompletionItems)
		}
		for i := range ic.Items {
			norm, ok := normalizeInlineCompletionText(ic.Items[i].Text)
			if !ok {
				return NewError("inlineCompletion item text must be UTF-8 up to 8 KiB and 32 lines without control characters")
			}
			ic.Items[i].Text = norm
		}
	}
	return nil
}

func validStatusBarText(value string, maxBytes int) bool {
	return validSingleLineText(value, maxBytes, 0)
}

func validSingleLineText(value string, maxBytes, maxCols int) bool {
	if len(value) > maxBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return maxCols <= 0 || displayWidth(value) <= maxCols
}

func displayWidth(value string) int {
	width := 0
	for _, r := range value {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if isWideRune(r) {
			width += 2
		} else {
			width++
		}
	}
	return width
}

func isWideRune(r rune) bool {
	switch {
	case r < 0x1100:
		return false
	case r <= 0x115f:
		return true
	case r == 0x2329 || r == 0x232a:
		return true
	case r >= 0x231a && r <= 0x231b,
		r >= 0x23e9 && r <= 0x23ec,
		r == 0x23f0 || r == 0x23f3,
		r >= 0x25fd && r <= 0x25fe,
		r >= 0x2614 && r <= 0x2615,
		r >= 0x2648 && r <= 0x2653,
		r == 0x267f || r == 0x2693 || r == 0x26a1,
		r >= 0x26aa && r <= 0x26ab,
		r >= 0x26bd && r <= 0x26be,
		r >= 0x26c4 && r <= 0x26c5,
		r == 0x26ce || r == 0x26d4 || r == 0x26ea,
		r >= 0x26f2 && r <= 0x26f3,
		r == 0x26f5 || r == 0x26fa || r == 0x26fd,
		r == 0x2705 || (r >= 0x270a && r <= 0x270b) || r == 0x2728,
		r == 0x274c || r == 0x274e || (r >= 0x2753 && r <= 0x2755) || r == 0x2757,
		r >= 0x2795 && r <= 0x2797,
		r == 0x27b0 || r == 0x27bf,
		r >= 0x2b1b && r <= 0x2b1c,
		r == 0x2b50 || r == 0x2b55:
		return true
	case r >= 0x2e80 && r <= 0x303e:
		return true
	case r >= 0x3040 && r <= 0xa4cf && r != 0x303f:
		return true
	case r >= 0xa960 && r <= 0xa97c:
		return true
	case r >= 0xac00 && r <= 0xd7a3:
		return true
	case r >= 0xf900 && r <= 0xfaff:
		return true
	case r >= 0xfe10 && r <= 0xfe19:
		return true
	case r >= 0xfe30 && r <= 0xfe6b:
		return true
	case r >= 0xff01 && r <= 0xff60:
		return true
	case r >= 0xffe0 && r <= 0xffe6:
		return true
	case r >= 0x16fe0 && r <= 0x16fe4:
		return true
	case r >= 0x17000 && r <= 0x187f7, r >= 0x18800 && r <= 0x18cd5, r >= 0x18d00 && r <= 0x18d08:
		return true
	case r >= 0x1aff0 && r <= 0x1b2fb:
		return true
	case r >= 0x1f004 && r <= 0x1f0cf:
		return true
	case r == 0x1f18e || (r >= 0x1f191 && r <= 0x1f19a):
		return true
	case r >= 0x1f200 && r <= 0x1f2ff:
		return true
	case r >= 0x1f300 && r <= 0x1f64f:
		return true
	case r >= 0x1f680 && r <= 0x1f6ff:
		return true
	case r >= 0x1f900 && r <= 0x1faff:
		return true
	case r >= 0x20000 && r <= 0x3fffd:
		return true
	}
	return false
}

func normalizeInlineCompletionText(value string) (string, bool) {
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return "", false
	}
	normalized := strings.ReplaceAll(value, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	if len(normalized) > MaxInlineCompletionText {
		return "", false
	}
	if strings.Count(normalized, "\n")+1 > MaxInlineCompletionLines {
		return "", false
	}
	for _, r := range normalized {
		if unicode.Is(unicode.Cf, r) {
			return "", false
		}
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return "", false
		}
	}
	return normalized, true
}

// Run serves JSON-RPC requests on os.Stdin and writes responses to os.Stdout,
// sending diagnostic logs to os.Stderr.
func (p *Plugin) Run() {
	_ = p.Serve(os.Stdin, os.Stdout, os.Stderr)
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Result  any    `json:"result,omitempty"`
	Error   *Error `json:"error,omitempty"`
}

// Serve runs the JSON-RPC loop over arbitrary streams (useful for testing).
func (p *Plugin) Serve(in io.Reader, out io.Writer, errOut io.Writer) error {
	reader := bufio.NewReaderSize(in, 8192)
	for {
		line, tooLong, err := readLineBounded(reader, MaxMessage)
		if tooLong {
			if errOut != nil {
				_, _ = fmt.Fprintln(errOut, "SunBook request exceeds 4 MiB")
			}
			return nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(line) == 0 {
				return nil
			}
			if !errors.Is(err, io.EOF) {
				return err
			}
		}
		if len(line) == 0 {
			if errors.Is(err, io.EOF) {
				return nil
			}
			continue
		}

		resp := p.processLine(line, errOut)
		encoded, encErr := encodeJSONLine(resp)
		if encErr != nil {
			encoded, _ = encodeJSONLine(rpcResponse{
				JSONRPC: "2.0",
				ID:      resp.ID,
				Error:   NewErrorWithCode(-32603, "Command result is not valid JSON/UTF-8"),
			})
		}
		if len(encoded) > MaxMessage {
			encoded, _ = encodeJSONLine(rpcResponse{
				JSONRPC: "2.0",
				ID:      resp.ID,
				Error:   NewError("Result exceeds 4 MiB"),
			})
		}
		if _, wErr := out.Write(encoded); wErr != nil {
			return wErr
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

func (p *Plugin) processLine(line []byte, errOut io.Writer) (resp rpcResponse) {
	resp = rpcResponse{JSONRPC: "2.0"}
	defer func() {
		if r := recover(); r != nil {
			if errOut != nil {
				_, _ = fmt.Fprintf(errOut, "sunbook plugin panic: %v\n%s\n", r, debug.Stack())
			}
			resp.Result = nil
			resp.Error = NewErrorWithCode(-32603, "Internal plugin error")
		}
	}()

	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		resp.Error = NewErrorWithCode(-32600, sanitizeErrMsg(err.Error()))
		return resp
	}
	id, idOK := decodeExactInt64(env.ID)
	if idOK {
		resp.ID = id
	}
	if env.JSONRPC != "2.0" || !idOK {
		resp.Error = NewErrorWithCode(-32600, "Invalid request")
		return resp
	}
	if _, objErr := decodeObject(env.Params); objErr != nil {
		resp.Error = NewErrorWithCode(-32600, "Invalid request")
		return resp
	}
	result, rpcErr := p.Dispatch(env.Method, env.Params)
	if rpcErr != nil {
		resp.Error = &Error{
			Code:    rpcErr.Code,
			Message: sanitizeErrMsg(rpcErr.Message),
		}
		return resp
	}
	resp.Result = result
	return resp
}

func encodeJSONLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func readLineBounded(r *bufio.Reader, limit int) ([]byte, bool, error) {
	var out []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if len(out)+len(chunk) > limit {
			return nil, true, nil
		}
		out = append(out, chunk...)
		if err != nil {
			return out, false, err
		}
		if !isPrefix {
			return out, false, nil
		}
	}
}

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, *Error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, NewErrorWithCode(-32600, "Invalid request")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, NewErrorWithCode(-32600, "Invalid request")
	}
	return obj, nil
}

func decodeExactInt(raw json.RawMessage) (int, bool) {
	v, ok := decodeExactInt64(raw)
	if !ok {
		return 0, false
	}
	return int(v), true
}

func decodeExactInt64(raw json.RawMessage) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	// Reject booleans, strings, floats, and exponents.
	s := string(trimmed)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if i == 0 && ch == '-' {
			continue
		}
		if ch < '0' || ch > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func sanitizeErrMsg(msg string) string {
	msg = strings.ToValidUTF8(msg, "\ufffd")
	if len(msg) <= 2000 {
		if msg == "" {
			return "Plugin error"
		}
		return msg
	}
	cut := 2000
	for cut > 0 && !utf8.RuneStart(msg[cut]) {
		cut--
	}
	return msg[:cut]
}
