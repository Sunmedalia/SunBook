package main

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

const (
	maxResponseBytes = 512 * 1024
	cacheLimit       = 32
	minMaxTokens     = 16
	maxMaxTokens     = 4096
	minTimeoutSec    = 2
	maxTimeoutSec    = 60
)

var errCancelled = errors.New("inline completion request cancelled")

var leakedFIMTokens = []string{
	"<|fim_prefix|>",
	"<|fim_middle|>",
	"<|fim_suffix|>",
	"<|endoftext|>",
	"<|eot_id|>",
	"<|file_sep|>",
	"<|EOT|>",
}

type completeConfig struct {
	Endpoint       string
	APIMode        string // configured: "auto", "fim", or "chat"
	ResolvedMode   string // effective: "fim" or "chat"
	Model          string
	APIKey         string
	MaxTokens      int
	TimeoutSeconds int
	UseSSHNetwork  bool
	NetworkProxy   string
}

func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 32 || s[i] > 126 {
			return false
		}
	}
	return true
}

func resolveAPIMode(mode, endpoint string) string {
	if mode == "fim" || mode == "chat" {
		return mode
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "fim"
	}
	p := strings.ToLower(strings.TrimRight(u.Path, "/"))
	if strings.HasSuffix(p, "/chat/completions") || strings.HasSuffix(p, "/api/chat") {
		return "chat"
	}
	return "fim"
}

func parseSettings(ctx *sunbookplugin.CallContext) (completeConfig, error) {
	endpoint, ok := ctx.StringSetting("endpoint", "http://127.0.0.1:11434/v1/completions")
	if !ok {
		return completeConfig{}, sunbookplugin.NewError("API Endpoint must be an HTTP(S) URL.")
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return completeConfig{}, sunbookplugin.NewError("API Endpoint must be an HTTP(S) URL without credentials, query or fragment.")
	}
	if port := u.Port(); port != "" {
		n, pErr := strconv.Atoi(port)
		if pErr != nil || n < 1 || n > 65535 {
			return completeConfig{}, sunbookplugin.NewError("API Endpoint must be an HTTP(S) URL without credentials, query or fragment.")
		}
	}
	host := u.Hostname()
	if u.Scheme == "http" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return completeConfig{}, sunbookplugin.NewError("API Endpoint: remote services must use HTTPS.")
	}

	mode, ok := ctx.StringSetting("api-mode", "auto")
	if !ok {
		return completeConfig{}, sunbookplugin.NewError("API Mode must be 'auto', 'fim', or 'chat'.")
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}
	if mode != "auto" && mode != "fim" && mode != "chat" {
		return completeConfig{}, sunbookplugin.NewError("API Mode must be 'auto', 'fim', or 'chat'.")
	}

	model, ok := ctx.StringSetting("model", "qwen2.5-coder:1.5b")
	if !ok || strings.TrimSpace(model) == "" || len(model) > 200 {
		return completeConfig{}, sunbookplugin.NewError("Model must be a non-empty string up to 200 characters.")
	}

	apiKey, ok := ctx.StringSetting("api-key", "")
	if !ok || len(apiKey) > 4096 || !isPrintableASCII(apiKey) {
		return completeConfig{}, sunbookplugin.NewError("API Key must contain printable ASCII characters without line breaks.")
	}

	maxTokens, ok := ctx.IntSetting("max-tokens", 128)
	if !ok || maxTokens < minMaxTokens || maxTokens > maxMaxTokens {
		return completeConfig{}, sunbookplugin.Errorf("maxTokens: expected integer between %d and %d.", minMaxTokens, maxMaxTokens)
	}
	timeoutSeconds, ok := ctx.IntSetting("timeout-seconds", 10)
	if !ok || timeoutSeconds < minTimeoutSec || timeoutSeconds > maxTimeoutSec {
		return completeConfig{}, sunbookplugin.Errorf("timeoutSeconds: expected integer between %d and %d.", minTimeoutSec, maxTimeoutSec)
	}
	useSSHRaw, ok := ctx.StringSetting("use-ssh-network", "no")
	if !ok {
		return completeConfig{}, sunbookplugin.NewError("use-ssh-network must be 'yes' or 'no'.")
	}
	useSSHRaw = strings.ToLower(strings.TrimSpace(useSSHRaw))
	if useSSHRaw == "" {
		useSSHRaw = "no"
	}
	if useSSHRaw != "yes" && useSSHRaw != "no" {
		return completeConfig{}, sunbookplugin.NewError("use-ssh-network must be 'yes' or 'no'.")
	}
	useSSH := useSSHRaw == "yes"
	networkProxy := ""
	if useSSH {
		if ctx.NetworkProxy != "" {
			networkProxy = ctx.NetworkProxy
		} else if ctx.Workspace != nil && ctx.Workspace.IsRemote {
			return completeConfig{}, sunbookplugin.NewError("Route via SSH Server Network is enabled, but this Remote-SSH session does not provide a network proxy. Reconnect or update the remote SunBook server, or set use-ssh-network to 'no'.")
		}
	}
	return completeConfig{
		Endpoint:       endpoint,
		APIMode:        mode,
		ResolvedMode:   resolveAPIMode(mode, endpoint),
		Model:          model,
		APIKey:         apiKey,
		MaxTokens:      maxTokens,
		TimeoutSeconds: timeoutSeconds,
		UseSSHNetwork:  useSSH,
		NetworkProxy:   networkProxy,
	}, nil
}

func indexFoldASCII(s, needle string) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	if n > len(s) {
		return -1
	}
	for i := 0; i <= len(s)-n; i++ {
		match := true
		for j := 0; j < n; j++ {
			a := s[i+j]
			b := needle[j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func isMarkupLanguage(lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "html", "xml", "svg", "jsx", "tsx", "vue", "svelte":
		return true
	default:
		return false
	}
}

func hasPrefixFoldASCII(s, prefix string) bool {
	return len(s) >= len(prefix) && indexFoldASCII(s[:len(prefix)], prefix) == 0
}

func stripThinkBlocks(text, language string) string {
	// Only strip reasoning blocks at the start of the completion so legitimate
	// <think> / </think> tags inside HTML, XML, JSX, or code literals survive.
	for {
		trimmed := strings.TrimLeft(text, " \t\n")
		if !hasPrefixFoldASCII(trimmed, "<think>") {
			break
		}
		rest := trimmed[len("<think>"):]
		end := indexFoldASCII(rest, "</think>")
		if end < 0 {
			if strings.TrimSpace(rest) == "" {
				return text
			}
			if isMarkupLanguage(language) && strings.Contains(rest, "<") {
				return text
			}
			return ""
		}
		after := strings.TrimLeft(rest[end+len("</think>"):], "\n")
		if strings.TrimSpace(after) == "" {
			if isMarkupLanguage(language) {
				return text
			}
			return ""
		}
		text = after
	}
	trimmed := strings.TrimLeft(text, " \t\n")
	if hasPrefixFoldASCII(trimmed, "</think>") {
		after := strings.TrimLeft(trimmed[len("</think>"):], "\n")
		if strings.TrimSpace(after) != "" {
			return after
		}
	}
	return text
}

func stripMarkdownFences(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "```") {
		return text
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) == 1 {
		if strings.HasSuffix(trimmed, "```") && len(trimmed) >= 6 {
			return strings.TrimSpace(trimmed[3 : len(trimmed)-3])
		}
		return ""
	}
	if strings.TrimSpace(lines[len(lines)-1]) == "```" {
		return strings.Join(lines[1:len(lines)-1], "\n")
	}
	// Handle truncated fences where max_tokens cut off the closing ```.
	return strings.Join(lines[1:], "\n")
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func trimLeadingPrefixOverlap(text, prefix string, allowPartialIdent bool) string {
	if text == "" || prefix == "" {
		return text
	}
	curLine := prefix
	if nl := strings.LastIndexByte(prefix, '\n'); nl >= 0 {
		curLine = prefix[nl+1:]
	}
	trimmedCur := strings.TrimLeft(curLine, " \t")
	if len(trimmedCur) < 2 {
		return text
	}
	if strings.HasPrefix(text, curLine) {
		return text[len(curLine):]
	}
	if strings.HasPrefix(text, trimmedCur) {
		return text[len(trimmedCur):]
	}
	if !allowPartialIdent {
		return text
	}
	// Partial trailing identifier overlap in chat mode, e.g. "fmt.Pri" + "Println()".
	end := len(curLine)
	start := end
	for start > 0 && isIdentByte(curLine[start-1]) {
		start--
	}
	ident := curLine[start:end]
	if len(ident) >= 3 && strings.HasPrefix(text, ident) && len(text) > len(ident) {
		return text[len(ident):]
	}
	return text
}

func excessClosing(text string, open, close byte) int {
	opens := strings.Count(text, string(open))
	closes := strings.Count(text, string(close))
	return closes - opens
}

func isBalancedCloser(ch byte, text string) bool {
	switch ch {
	case ')':
		return excessClosing(text, '(', ')') <= 0
	case ']':
		return excessClosing(text, '[', ']') <= 0
	case '}':
		return excessClosing(text, '{', '}') <= 0
	default:
		return false
	}
}

func isClosingDelimiter(ch byte) bool {
	switch ch {
	case ')', ']', '}', ';', ',', '"', '\'', '`':
		return true
	default:
		return false
	}
}

func trimTrailingSuffixOverlap(text, suffix string) string {
	if text == "" || suffix == "" {
		return text
	}
	firstSuffix, restSuffix, hasSuffixNL := strings.Cut(suffix, "\n")

	// Same-line suffix-prefix overlap (e.g. closing ')', ');', quotes).
	if firstSuffix != "" {
		maxLen := len(text)
		if len(firstSuffix) < maxLen {
			maxLen = len(firstSuffix)
		}
		for k := maxLen; k >= 1; k-- {
			if k < len(firstSuffix) && !utf8.RuneStart(firstSuffix[k]) {
				continue
			}
			ov := firstSuffix[:k]
			if !strings.HasSuffix(text, ov) {
				continue
			}
			if k == 1 && ov != firstSuffix && !isClosingDelimiter(ov[0]) {
				continue
			}
			if isBalancedCloser(ov[0], text) {
				continue
			}
			text = text[:len(text)-k]
			break
		}
	}

	// Multi-line tail overlap with immediate following lines (e.g. duplicate closing '}').
	if hasSuffixNL && strings.Contains(text, "\n") {
		textLines := strings.Split(text, "\n")
		suffixLines := strings.Split(restSuffix, "\n")
		maxOverlap := len(textLines) - 1
		if len(suffixLines) < maxOverlap {
			maxOverlap = len(suffixLines)
		}
		for m := maxOverlap; m >= 1; m-- {
			tail := textLines[len(textLines)-m:]
			match := true
			allEmpty := true
			for i := 0; i < m; i++ {
				if tail[i] != suffixLines[i] {
					match = false
					break
				}
				if strings.TrimSpace(tail[i]) != "" {
					allEmpty = false
				}
			}
			if !match || allEmpty {
				continue
			}
			// Never strip closing braces/brackets if they balance openers inside the completion.
			tailJoined := strings.Join(tail, "\n")
			safe := true
			for _, pair := range [][2]byte{{'(', ')'}, {'[', ']'}, {'{', '}'}} {
				tailClosers := strings.Count(tailJoined, string(pair[1]))
				tailOpeners := strings.Count(tailJoined, string(pair[0]))
				if tailClosers > tailOpeners && excessClosing(text, pair[0], pair[1]) < (tailClosers-tailOpeners) {
					safe = false
					break
				}
			}
			if !safe {
				continue
			}
			textLines = textLines[:len(textLines)-m]
			text = strings.Join(textLines, "\n")
			break
		}
	}
	return text
}

func sanitizeCompletionText(text, prefix, suffix, mode, language, cursorMarker string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = stripThinkBlocks(text, language)
	for _, tok := range leakedFIMTokens {
		text = strings.ReplaceAll(text, tok, "")
	}
	if cursorMarker != "" {
		text = strings.ReplaceAll(text, cursorMarker, "")
	}
	text = stripMarkdownFences(text)

	var cleaned strings.Builder
	cleaned.Grow(len(text))
	for _, r := range text {
		if r == 0 || unicode.Is(unicode.Cf, r) {
			continue
		}
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			continue
		}
		cleaned.WriteRune(r)
	}
	text = cleaned.String()
	text = trimLeadingPrefixOverlap(text, prefix, mode == "chat")

	lines := strings.Split(text, "\n")
	if len(lines) > sunbookplugin.MaxInlineCompletionLines {
		lines = lines[:sunbookplugin.MaxInlineCompletionLines]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	text = strings.Join(lines, "\n")
	text = trimTrailingSuffixOverlap(text, suffix)

	if strings.TrimSpace(text) == "" {
		return ""
	}
	if len(text) > sunbookplugin.MaxInlineCompletionText {
		cut := sunbookplugin.MaxInlineCompletionText
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
	}
	return text
}

func newDefaultTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		tr := dt.Clone()
		tr.Proxy = nil
		tr.ForceAttemptHTTP2 = true
		tr.MaxIdleConns = 16
		tr.MaxIdleConnsPerHost = 4
		tr.IdleConnTimeout = 90 * time.Second
		tr.TLSHandshakeTimeout = 5 * time.Second
		return tr
	}
	return &http.Transport{
		Proxy:               nil,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	}
}

var httpTransport http.RoundTripper = newDefaultTransport()

var (
	proxyTransportsMu sync.Mutex
	proxyTransports   = map[string]*http.Transport{}
)

func transportForConfig(cfg completeConfig) (http.RoundTripper, error) {
	if cfg.NetworkProxy == "" {
		return httpTransport, nil
	}
	u, err := url.Parse(cfg.NetworkProxy)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" {
		return nil, sunbookplugin.NewError("Invalid SSH network proxy URL from host.")
	}
	h := u.Hostname()
	if h != "127.0.0.1" && h != "localhost" && h != "::1" {
		return nil, sunbookplugin.NewError("SSH network proxy must bind to loopback.")
	}
	proxyTransportsMu.Lock()
	defer proxyTransportsMu.Unlock()
	if tr, ok := proxyTransports[cfg.NetworkProxy]; ok {
		return tr, nil
	}
	if len(proxyTransports) >= 8 {
		for k, tr := range proxyTransports {
			tr.CloseIdleConnections()
			delete(proxyTransports, k)
		}
	}
	tr := newDefaultTransport()
	tr.Proxy = http.ProxyURL(u)
	proxyTransports[cfg.NetworkProxy] = tr
	return tr, nil
}

func extractErrorDetail(raw []byte, apiKey string) string {
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		return ""
	}
	var msg string
	switch v := parsed["error"].(type) {
	case string:
		msg = v
	case map[string]any:
		if s, ok := v["message"].(string); ok {
			msg = s
		}
	}
	if msg == "" {
		if s, ok := parsed["message"].(string); ok {
			msg = s
		} else if s, ok := parsed["detail"].(string); ok {
			msg = s
		}
	}
	if msg == "" {
		return ""
	}
	if apiKey != "" {
		msg = strings.ReplaceAll(msg, apiKey, "[redacted]")
	}
	var b strings.Builder
	prevSpace := false
	for _, r := range strings.TrimSpace(msg) {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	runes := []rune(strings.TrimSpace(b.String()))
	if len(runes) > 160 {
		runes = append(runes[:160], '…')
	}
	return string(runes)
}

func postJSON(ctx context.Context, cfg completeConfig, payload any) (map[string]any, error) {
	if ctx.Err() != nil {
		return nil, errCancelled
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, sunbookplugin.NewError("Failed to encode completion request.")
	}
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, sunbookplugin.NewError("Cannot build completion request; check endpoint.")
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	tr, trErr := transportForConfig(cfg)
	if trErr != nil {
		return nil, trErr
	}
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errCancelled
		}
		return nil, classifyHTTPFailure(err)
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if readErr != nil {
		if ctx.Err() != nil {
			return nil, errCancelled
		}
		return nil, classifyHTTPFailure(readErr)
	}
	if ctx.Err() != nil {
		return nil, errCancelled
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		hints := map[int]string{
			400: "Request rejected; check model, api-mode, and max-tokens.",
			401: "Authentication failed; check API Key.",
			403: "Access denied; check API Key and permissions.",
			404: "Endpoint or model not found; check API Endpoint and Model.",
			429: "Rate limit or quota exceeded; retry later.",
		}
		hint, ok := hints[resp.StatusCode]
		if !ok {
			hint = "AI service error."
		}
		if (resp.StatusCode == 400 || resp.StatusCode == 404) && cfg.APIMode == "fim" {
			u, _ := url.Parse(cfg.Endpoint)
			p := strings.ToLower(strings.TrimRight(u.Path, "/"))
			if strings.HasSuffix(p, "/chat/completions") || strings.HasSuffix(p, "/api/chat") {
				hint += " Endpoint looks like a chat API; set api-mode to 'auto' or 'chat'."
			}
		}
		if detail := extractErrorDetail(raw, cfg.APIKey); detail != "" {
			return nil, sunbookplugin.Errorf("HTTP %d: %s (%s)", resp.StatusCode, hint, detail)
		}
		return nil, sunbookplugin.Errorf("HTTP %d: %s", resp.StatusCode, hint)
	}
	if len(raw) > maxResponseBytes {
		return nil, sunbookplugin.NewError("AI response exceeds 512 KiB.")
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		return nil, sunbookplugin.NewError("AI service returned an invalid JSON response.")
	}
	return parsed, nil
}

func classifyHTTPFailure(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return sunbookplugin.NewError("Request timed out; check service availability or timeout-seconds.")
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return sunbookplugin.NewError("Request timed out; check service availability or timeout-seconds.")
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return sunbookplugin.NewError("DNS lookup failed; check endpoint hostname.")
	}
	var certErr x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invCert x509.CertificateInvalidError
	var tlsErr tls.RecordHeaderError
	if errors.As(err, &certErr) || errors.As(err, &hostErr) || errors.As(err, &invCert) || errors.As(err, &tlsErr) || strings.Contains(strings.ToLower(err.Error()), "tls") || strings.Contains(strings.ToLower(err.Error()), "x509") {
		return sunbookplugin.NewError("TLS certificate validation failed; check endpoint certificates.")
	}
	return sunbookplugin.NewError("Cannot connect to AI service; check endpoint and whether it is running.")
}

func safeBaseName(p string) string {
	if p == "" {
		return ""
	}
	normalized := strings.ReplaceAll(p, "\\", "/")
	base := path.Base(normalized)
	if base == "" || base == "." || base == "/" || len(base) > 120 {
		return ""
	}
	for _, r := range base {
		if unicode.IsControl(r) {
			return ""
		}
	}
	return base
}

func hasNonEmptyString(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func extractChoices(data map[string]any, mode string, isOllamaGenerate bool) ([]string, bool) {
	var rawTexts []string
	reasoningExhausted := false

	if mode == "fim" && isOllamaGenerate {
		if s, ok := data["response"].(string); ok && s != "" {
			rawTexts = append(rawTexts, s)
		} else if hasNonEmptyString(data, "thinking", "reasoning") {
			if reason, _ := data["done_reason"].(string); reason == "length" {
				reasoningExhausted = true
			}
		}
		return rawTexts, reasoningExhausted
	}

	if mode == "fim" {
		if choices, ok := data["choices"].([]any); ok {
			for _, item := range choices {
				if first, ok := item.(map[string]any); ok {
					if s, ok := first["text"].(string); ok && s != "" {
						rawTexts = append(rawTexts, s)
					}
				}
			}
		}
		return rawTexts, false
	}

	// Chat mode: OpenAI-compatible choices[].message.content, or Ollama /api/chat message.content.
	if choices, ok := data["choices"].([]any); ok && len(choices) > 0 {
		for _, item := range choices {
			choice, ok := item.(map[string]any)
			if !ok {
				continue
			}
			msg, ok := choice["message"].(map[string]any)
			if !ok {
				continue
			}
			content, _ := msg["content"].(string)
			if strings.TrimSpace(content) != "" {
				rawTexts = append(rawTexts, content)
				continue
			}
			if hasNonEmptyString(msg, "reasoning_content", "reasoning", "thinking") {
				if reason, _ := choice["finish_reason"].(string); reason == "length" {
					reasoningExhausted = true
				}
			}
		}
		return rawTexts, reasoningExhausted
	}
	if msg, ok := data["message"].(map[string]any); ok {
		content, _ := msg["content"].(string)
		if strings.TrimSpace(content) != "" {
			rawTexts = append(rawTexts, content)
		} else if hasNonEmptyString(msg, "thinking", "reasoning_content", "reasoning") {
			if reason, _ := data["done_reason"].(string); reason == "length" {
				reasoningExhausted = true
			}
		}
	}
	return rawTexts, reasoningExhausted
}

type requesterFunc func(ctx context.Context, cfg completeConfig, ic sunbookplugin.InlineCompletionContext) ([]sunbookplugin.InlineCompletionItem, error)

func defaultRequestCompletion(ctx context.Context, cfg completeConfig, ic sunbookplugin.InlineCompletionContext) ([]sunbookplugin.InlineCompletionItem, error) {
	lang := ic.Language
	if lang == "" {
		lang = "code"
	}
	u, _ := url.Parse(cfg.Endpoint)
	urlPath := strings.ToLower(strings.TrimRight(u.Path, "/"))
	isOllamaGenerate := strings.HasSuffix(urlPath, "/api/generate")
	isOllamaChat := strings.HasSuffix(urlPath, "/api/chat")

	var data map[string]any
	var err error
	cursorMarker := ""
	if cfg.ResolvedMode == "fim" {
		if isOllamaGenerate {
			payload := map[string]any{
				"model":   cfg.Model,
				"prompt":  ic.Prefix,
				"stream":  false,
				"options": map[string]any{"num_predict": cfg.MaxTokens, "temperature": 0.1},
			}
			if ic.Suffix != "" {
				payload["suffix"] = ic.Suffix
			}
			data, err = postJSON(ctx, cfg, payload)
		} else {
			payload := map[string]any{
				"model":       cfg.Model,
				"prompt":      ic.Prefix,
				"max_tokens":  cfg.MaxTokens,
				"temperature": 0.1,
				"stream":      false,
			}
			if ic.Suffix != "" {
				payload["suffix"] = ic.Suffix
			}
			data, err = postJSON(ctx, cfg, payload)
		}
	} else {
		cursorMarker = "<|CURSOR|>"
		if strings.Contains(ic.Prefix, cursorMarker) || strings.Contains(ic.Suffix, cursorMarker) {
			cursorMarker = "<|SUNBOOK_CURSOR|>"
		}
		fileHint := ""
		if base := safeBaseName(ic.Path); base != "" {
			fileHint = fmt.Sprintf(" (file: %s)", base)
		}
		system := fmt.Sprintf(
			"You are an inline code completion engine for %s%s. "+
				"Output ONLY the exact code to insert at %s. "+
				"Do not repeat code already before or after %s. "+
				"Do not include markdown code fences, commentary, or explanations.",
			lang, fileHint, cursorMarker, cursorMarker,
		)
		messages := []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": ic.Prefix + cursorMarker + ic.Suffix},
		}
		var payload map[string]any
		if isOllamaChat {
			payload = map[string]any{
				"model":    cfg.Model,
				"stream":   false,
				"messages": messages,
				"options":  map[string]any{"num_predict": cfg.MaxTokens, "temperature": 0.1},
			}
		} else {
			payload = map[string]any{
				"model":       cfg.Model,
				"stream":      false,
				"temperature": 0.1,
				"max_tokens":  cfg.MaxTokens,
				"messages":    messages,
			}
		}
		data, err = postJSON(ctx, cfg, payload)
	}
	if err != nil {
		return nil, err
	}

	rawTexts, reasoningExhausted := extractChoices(data, cfg.ResolvedMode, isOllamaGenerate)
	items := make([]sunbookplugin.InlineCompletionItem, 0, len(rawTexts))
	seen := make(map[string]bool, len(rawTexts))
	for _, raw := range rawTexts {
		cleaned := sanitizeCompletionText(raw, ic.Prefix, ic.Suffix, cfg.ResolvedMode, ic.Language, cursorMarker)
		if cleaned == "" || seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		items = append(items, sunbookplugin.InlineCompletionItem{Text: cleaned})
		if len(items) >= sunbookplugin.MaxInlineCompletionItems {
			break
		}
	}
	if len(items) == 0 && reasoningExhausted {
		return nil, sunbookplugin.NewError("Model used all output tokens on reasoning before emitting code; increase Maximum Output Tokens or use a non-reasoning/FIM model.")
	}
	return items, nil
}

type lruEntry struct {
	key   string
	items []sunbookplugin.InlineCompletionItem
}

type pendingJob struct {
	reqID uint64
	cfg   completeConfig
	ic    sunbookplugin.InlineCompletionContext
	key   string
}

type completionService struct {
	requester requesterFunc

	mu             sync.Mutex
	lruList        *list.List
	lruMap         map[string]*list.Element
	activeReqID    uint64
	activeDone     bool
	activeItems    []sunbookplugin.InlineCompletionItem
	activeErr      string
	hasActiveErr   bool
	workerRunning  bool
	pending        *pendingJob
	inFlightReqID  uint64
	inFlightCancel context.CancelFunc
	testRunning    bool
	testResult     *sunbookplugin.Result
	testResultKey  string
}

func newCompletionService(req requesterFunc) *completionService {
	if req == nil {
		req = defaultRequestCompletion
	}
	return &completionService{
		requester: req,
		lruList:   list.New(),
		lruMap:    make(map[string]*list.Element),
	}
}

func cacheKey(cfg completeConfig, ic sunbookplugin.InlineCompletionContext) string {
	h := sha256.New()
	prefixTail := ic.Prefix
	if len(prefixTail) > 1024 {
		prefixTail = prefixTail[len(prefixTail)-1024:]
	}
	suffixHead := ic.Suffix
	if len(suffixHead) > 256 {
		suffixHead = suffixHead[:256]
	}
	for _, part := range []string{
		cfg.Endpoint,
		cfg.ResolvedMode,
		cfg.Model,
		strconv.Itoa(cfg.MaxTokens),
		cfg.NetworkProxy,
		ic.Language,
		safeBaseName(ic.Path),
		prefixTail,
		suffixHead,
	} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func configFingerprint(cfg completeConfig) string {
	h := sha256.New()
	for _, part := range []string{
		cfg.Endpoint,
		cfg.APIMode,
		cfg.ResolvedMode,
		cfg.Model,
		cfg.APIKey,
		strconv.Itoa(cfg.MaxTokens),
		strconv.Itoa(cfg.TimeoutSeconds),
		cfg.NetworkProxy,
	} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *completionService) cacheGetLocked(key string) ([]sunbookplugin.InlineCompletionItem, bool) {
	el, ok := s.lruMap[key]
	if !ok {
		return nil, false
	}
	s.lruList.MoveToBack(el)
	entry := el.Value.(*lruEntry)
	copied := append([]sunbookplugin.InlineCompletionItem(nil), entry.items...)
	return copied, true
}

func (s *completionService) cachePutLocked(key string, items []sunbookplugin.InlineCompletionItem) {
	if len(items) == 0 {
		return
	}
	copied := append([]sunbookplugin.InlineCompletionItem(nil), items...)
	if el, ok := s.lruMap[key]; ok {
		el.Value.(*lruEntry).items = copied
		s.lruList.MoveToBack(el)
		return
	}
	el := s.lruList.PushBack(&lruEntry{key: key, items: copied})
	s.lruMap[key] = el
	for s.lruList.Len() > cacheLimit {
		front := s.lruList.Front()
		s.lruList.Remove(front)
		delete(s.lruMap, front.Value.(*lruEntry).key)
	}
}

func (s *completionService) workerLoop() {
	for {
		s.mu.Lock()
		if s.pending == nil {
			s.workerRunning = false
			s.inFlightReqID = 0
			s.inFlightCancel = nil
			s.mu.Unlock()
			return
		}
		job := *s.pending
		s.pending = nil
		reqCtx, cancel := context.WithCancel(context.Background())
		s.inFlightReqID = job.reqID
		s.inFlightCancel = cancel
		s.mu.Unlock()

		items, err := s.requester(reqCtx, job.cfg, job.ic)
		cancelled := errors.Is(err, errCancelled) || reqCtx.Err() != nil
		cancel()

		errMsg := ""
		hasErr := false
		if err != nil && !cancelled {
			hasErr = true
			var pe *sunbookplugin.Error
			if errors.As(err, &pe) {
				errMsg = pe.Message
			} else {
				errMsg = "Unexpected inline completion failure."
			}
		}

		s.mu.Lock()
		s.inFlightReqID = 0
		s.inFlightCancel = nil
		if !cancelled && !hasErr && len(items) > 0 {
			s.cachePutLocked(job.key, items)
		}
		if !cancelled && s.activeReqID == job.reqID {
			s.activeItems = items
			s.activeErr = errMsg
			s.hasActiveErr = hasErr
			s.activeDone = true
		}
		s.mu.Unlock()
	}
}

func (s *completionService) handleInlineComplete(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	if !ctx.HasCapability("completion.inline.v1") {
		return sunbookplugin.Result{}, sunbookplugin.NewError("Update SunBook to a version supporting completion.inline.v1.")
	}
	if ctx.InlineCompletion == nil {
		return sunbookplugin.Result{}, sunbookplugin.NewError("Missing inlineCompletion context.")
	}
	cfg, err := parseSettings(ctx)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	ic := *ctx.InlineCompletion
	reqID := ic.RequestID
	key := cacheKey(cfg, ic)
	manualTrigger := strings.EqualFold(ic.TriggerKind, "manual")

	var staleCancel context.CancelFunc
	startWorker := false
	var cachedItems []sunbookplugin.InlineCompletionItem
	hasCached := false

	s.mu.Lock()
	if reqID != 0 && reqID == s.activeReqID {
		if !s.activeDone {
			s.mu.Unlock()
			return sunbookplugin.Result{Pending: true}, nil
		}
		hasErr := s.hasActiveErr
		errMsg := s.activeErr
		items := append([]sunbookplugin.InlineCompletionItem(nil), s.activeItems...)
		s.mu.Unlock()
		if hasErr {
			return sunbookplugin.Result{}, sunbookplugin.NewError(errMsg)
		}
		return sunbookplugin.Result{
			InlineCompletion: &sunbookplugin.InlineCompletionResult{Items: items},
		}, nil
	}
	if !manualTrigger {
		if cached, ok := s.cacheGetLocked(key); ok {
			hasCached = true
			cachedItems = cached
			if reqID != 0 {
				s.activeReqID = reqID
				s.activeDone = true
				s.activeItems = append([]sunbookplugin.InlineCompletionItem(nil), cached...)
				s.activeErr = ""
				s.hasActiveErr = false
				s.pending = nil
				if s.inFlightCancel != nil && s.inFlightReqID != reqID {
					staleCancel = s.inFlightCancel
				}
			}
		}
	}
	if !hasCached {
		s.activeReqID = reqID
		s.activeDone = false
		s.activeItems = nil
		s.activeErr = ""
		s.hasActiveErr = false
		s.pending = &pendingJob{reqID: reqID, cfg: cfg, ic: ic, key: key}
		if s.inFlightCancel != nil && s.inFlightReqID != reqID {
			staleCancel = s.inFlightCancel
		}
		if !s.workerRunning {
			s.workerRunning = true
			startWorker = true
		}
	}
	s.mu.Unlock()

	if staleCancel != nil {
		staleCancel()
	}
	if hasCached {
		return sunbookplugin.Result{
			InlineCompletion: &sunbookplugin.InlineCompletionResult{Items: cachedItems},
		}, nil
	}
	if startWorker {
		go s.workerLoop()
	}
	return sunbookplugin.Result{Pending: true}, nil
}

func formatModeDisplay(cfg completeConfig) string {
	if cfg.APIMode == "auto" {
		return fmt.Sprintf("auto (%s)", cfg.ResolvedMode)
	}
	return cfg.APIMode
}

func (s *completionService) handleTestConnection(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	cfg, err := parseSettings(ctx)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	fp := configFingerprint(cfg)

	s.mu.Lock()
	if s.testResult != nil {
		if s.testResultKey == fp {
			res := *s.testResult
			s.testResult = nil
			s.testResultKey = ""
			s.mu.Unlock()
			return res, nil
		}
		// Discard stale result from previous settings.
		s.testResult = nil
		s.testResultKey = ""
	}
	if s.testRunning {
		s.mu.Unlock()
		return sunbookplugin.Result{
			Pending: true,
			Body:    fmt.Sprintf("Testing %s (%s)...", cfg.Endpoint, cfg.Model),
		}, nil
	}
	s.testRunning = true
	s.mu.Unlock()

	go func(cfgCopy completeConfig, keyCopy string) {
		started := time.Now()
		probe := sunbookplugin.InlineCompletionContext{
			Path:     "probe.go",
			Language: "go",
			Prefix:   "func add(a, b int) int {\n\treturn ",
			Suffix:   "\n}",
		}
		items, reqErr := s.requester(context.Background(), cfgCopy, probe)
		elapsedMs := int(time.Since(started).Milliseconds())
		var res sunbookplugin.Result
		netLine := ""
		if cfgCopy.NetworkProxy != "" {
			netLine = "\nNetwork: routed via Remote-SSH server proxy"
		}
		if reqErr != nil {
			msg := reqErr.Error()
			if cfgCopy.APIKey != "" {
				msg = strings.ReplaceAll(msg, cfgCopy.APIKey, "[redacted]")
			}
			res = sunbookplugin.Result{
				Title: "Connection test failed",
				Body: fmt.Sprintf(
					"Connection test failed (%d ms)\nEndpoint: %s\nMode: %s\nModel: %s%s\n%s",
					elapsedMs, cfgCopy.Endpoint, formatModeDisplay(cfgCopy), cfgCopy.Model, netLine, msg,
				),
			}
		} else {
			preview := "(empty suggestion)"
			if len(items) > 0 && items[0].Text != "" {
				firstLine, _, _ := strings.Cut(items[0].Text, "\n")
				runes := []rune(firstLine)
				if len(runes) > 60 {
					runes = runes[:60]
				}
				preview = string(runes)
			}
			if cfgCopy.APIKey != "" {
				preview = strings.ReplaceAll(preview, cfgCopy.APIKey, "[redacted]")
			}
			res = sunbookplugin.Result{
				Title: "Connection test passed",
				Body: fmt.Sprintf(
					"Connection test passed\nEndpoint: %s\nMode: %s\nModel: %s\nMax Tokens: %d%s\nElapsed: %d ms\nSample: %s",
					cfgCopy.Endpoint, formatModeDisplay(cfgCopy), cfgCopy.Model, cfgCopy.MaxTokens, netLine, elapsedMs, preview,
				),
			}
		}
		s.mu.Lock()
		s.testRunning = false
		s.testResult = &res
		s.testResultKey = keyCopy
		s.mu.Unlock()
	}(cfg, fp)

	return sunbookplugin.Result{
		Pending: true,
		Body:    fmt.Sprintf("Testing %s (%s)...", cfg.Endpoint, cfg.Model),
	}, nil
}

func createPlugin(req requesterFunc) (*sunbookplugin.Plugin, *completionService) {
	svc := newCompletionService(req)
	p := sunbookplugin.New(map[string]sunbookplugin.Handler{
		"inline-complete": svc.handleInlineComplete,
		"test-connection": svc.handleTestConnection,
	})
	return p, svc
}

func main() {
	p, _ := createPlugin(nil)
	p.Run()
}
