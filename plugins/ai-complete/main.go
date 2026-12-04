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
)

var errCancelled = errors.New("inline completion request cancelled")

type completeConfig struct {
	Endpoint       string
	APIMode        string
	Model          string
	APIKey         string
	MaxTokens      int
	TimeoutSeconds int
}

func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 32 || s[i] > 126 {
			return false
		}
	}
	return true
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

	mode, ok := ctx.StringSetting("api-mode", "fim")
	if !ok {
		return completeConfig{}, sunbookplugin.NewError("API Mode must be 'fim' or 'chat'.")
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "fim"
	}
	if mode != "fim" && mode != "chat" {
		return completeConfig{}, sunbookplugin.NewError("API Mode must be 'fim' or 'chat'.")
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
	if !ok || maxTokens < 16 || maxTokens > 512 {
		return completeConfig{}, sunbookplugin.NewError("maxTokens: expected integer between 16 and 512.")
	}
	timeoutSeconds, ok := ctx.IntSetting("timeout-seconds", 10)
	if !ok || timeoutSeconds < 2 || timeoutSeconds > 30 {
		return completeConfig{}, sunbookplugin.NewError("timeoutSeconds: expected integer between 2 and 30.")
	}
	return completeConfig{
		Endpoint:       endpoint,
		APIMode:        mode,
		Model:          model,
		APIKey:         apiKey,
		MaxTokens:      maxTokens,
		TimeoutSeconds: timeoutSeconds,
	}, nil
}

func sanitizeCompletionText(text, suffix string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	stripped := strings.TrimSpace(text)
	if strings.HasPrefix(stripped, "```") && strings.HasSuffix(stripped, "```") {
		lines := strings.Split(stripped, "\n")
		if len(lines) >= 2 {
			text = strings.Join(lines[1:len(lines)-1], "\n")
		}
	}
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
	lines := strings.Split(text, "\n")
	if len(lines) > sunbookplugin.MaxInlineCompletionLines {
		lines = lines[:sunbookplugin.MaxInlineCompletionLines]
	}
	text = strings.Join(lines, "\n")
	if suffix != "" {
		firstSuffix, _, _ := strings.Cut(suffix, "\n")
		if firstSuffix != "" && strings.HasSuffix(text, firstSuffix) && len(text) > len(firstSuffix) {
			text = text[:len(text)-len(firstSuffix)]
		}
	}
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

var httpTransport http.RoundTripper = &http.Transport{
	Proxy: nil,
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

	client := &http.Client{
		Transport: httpTransport,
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

type requesterFunc func(ctx context.Context, cfg completeConfig, ic sunbookplugin.InlineCompletionContext) ([]sunbookplugin.InlineCompletionItem, error)

func defaultRequestCompletion(ctx context.Context, cfg completeConfig, ic sunbookplugin.InlineCompletionContext) ([]sunbookplugin.InlineCompletionItem, error) {
	lang := ic.Language
	if lang == "" {
		lang = "code"
	}
	var rawText string
	if cfg.APIMode == "fim" {
		u, _ := url.Parse(cfg.Endpoint)
		path := strings.TrimRight(u.Path, "/")
		if strings.HasSuffix(path, "/api/generate") {
			payload := map[string]any{
				"model":   cfg.Model,
				"prompt":  ic.Prefix,
				"suffix":  ic.Suffix,
				"stream":  false,
				"options": map[string]any{"num_predict": cfg.MaxTokens, "temperature": 0.1},
			}
			data, err := postJSON(ctx, cfg, payload)
			if err != nil {
				return nil, err
			}
			if s, ok := data["response"].(string); ok {
				rawText = s
			}
		} else {
			payload := map[string]any{
				"model":       cfg.Model,
				"prompt":      ic.Prefix,
				"suffix":      ic.Suffix,
				"max_tokens":  cfg.MaxTokens,
				"temperature": 0.1,
				"stream":      false,
			}
			data, err := postJSON(ctx, cfg, payload)
			if err != nil {
				return nil, err
			}
			if choices, ok := data["choices"].([]any); ok && len(choices) > 0 {
				if first, ok := choices[0].(map[string]any); ok {
					if s, ok := first["text"].(string); ok {
						rawText = s
					}
				}
			}
		}
	} else {
		system := fmt.Sprintf(
			"You are an inline code completion engine for %s. "+
				"Output ONLY the exact code to insert at <CURSOR>, with no markdown fences, "+
				"no explanations, and no repetition of text already before or after <CURSOR>.",
			lang,
		)
		payload := map[string]any{
			"model":       cfg.Model,
			"stream":      false,
			"temperature": 0.1,
			"max_tokens":  cfg.MaxTokens,
			"messages": []map[string]string{
				{"role": "system", "content": system},
				{"role": "user", "content": ic.Prefix + "<CURSOR>" + ic.Suffix},
			},
		}
		data, err := postJSON(ctx, cfg, payload)
		if err != nil {
			return nil, err
		}
		if choices, ok := data["choices"].([]any); ok && len(choices) > 0 {
			if first, ok := choices[0].(map[string]any); ok {
				if msg, ok := first["message"].(map[string]any); ok {
					if s, ok := msg["content"].(string); ok {
						rawText = s
					}
				}
			}
		}
	}
	cleaned := sanitizeCompletionText(rawText, ic.Suffix)
	if cleaned == "" {
		return []sunbookplugin.InlineCompletionItem{}, nil
	}
	return []sunbookplugin.InlineCompletionItem{{Text: cleaned}}, nil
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
	for _, part := range []string{cfg.Endpoint, cfg.APIMode, cfg.Model, ic.Language, prefixTail, suffixHead} {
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
		if !cancelled && !hasErr {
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

	var staleCancel context.CancelFunc
	startWorker := false
	var cachedItems []sunbookplugin.InlineCompletionItem
	hasCached := false

	s.mu.Lock()
	if cached, ok := s.cacheGetLocked(key); ok {
		hasCached = true
		cachedItems = cached
		if reqID != 0 && reqID != s.activeReqID {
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
	} else if reqID != 0 && reqID == s.activeReqID {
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
	} else {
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

func (s *completionService) handleTestConnection(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	cfg, err := parseSettings(ctx)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	s.mu.Lock()
	if s.testResult != nil {
		res := *s.testResult
		s.testResult = nil
		s.mu.Unlock()
		return res, nil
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

	go func(cfgCopy completeConfig) {
		started := time.Now()
		probe := sunbookplugin.InlineCompletionContext{
			Language: "go",
			Prefix:   "func add(a, b int) int {\n\treturn ",
			Suffix:   "\n}",
		}
		items, reqErr := s.requester(context.Background(), cfgCopy, probe)
		elapsedMs := int(time.Since(started).Milliseconds())
		var res sunbookplugin.Result
		if reqErr != nil {
			msg := reqErr.Error()
			if cfgCopy.APIKey != "" {
				msg = strings.ReplaceAll(msg, cfgCopy.APIKey, "[redacted]")
			}
			res = sunbookplugin.Result{
				Title: "Connection test failed",
				Body:  fmt.Sprintf("Connection test failed (%d ms)\n%s", elapsedMs, msg),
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
					"Connection test passed\nEndpoint: %s\nMode: %s\nModel: %s\nElapsed: %d ms\nSample: %s",
					cfgCopy.Endpoint, cfgCopy.APIMode, cfgCopy.Model, elapsedMs, preview,
				),
			}
		}
		s.mu.Lock()
		s.testRunning = false
		s.testResult = &res
		s.mu.Unlock()
	}(cfg)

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
