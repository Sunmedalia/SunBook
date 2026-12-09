package llm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"sunbook/internal/config"
)

const (
	maxSSELineBytes  = 4 * 1024 * 1024 // 4 MiB per SSE data line
	maxErrorBodySize = 64 * 1024
	maxHTTPRetries   = 3
)

// streamIdleTimeout aborts a response body that delivers no bytes for this
// long (stalled proxy / half-open TCP). Variable for tests.
var streamIdleTimeout = 90 * time.Second

type baseHTTPClient struct {
	id         string
	kind       string
	cfg        config.LLMProviderConfig
	apiKey     string
	baseURL    string
	httpClient *http.Client
}

func newBaseHTTPClient(id string, cfg config.LLMProviderConfig, apiKey, proxyURL string, defaultBaseURL string) (*baseHTTPClient, error) {
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = defaultBaseURL
	}
	base = strings.TrimRight(base, "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("provider %s: invalid baseURL %q", id, base)
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "http" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return nil, fmt.Errorf("provider %s: remote baseURL must use HTTPS", id)
	}
	tr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: time.Duration(cfg.EffectiveTimeoutSec()) * time.Second,
	}
	if cfg.UseSSHNetwork && strings.TrimSpace(proxyURL) != "" {
		// Fail closed: an explicitly requested SSH-network proxy must never
		// silently degrade to a direct connection from this machine.
		pu, perr := url.Parse(strings.TrimSpace(proxyURL))
		if perr != nil || pu.Host == "" {
			return nil, fmt.Errorf("provider %s: invalid SSH network proxy URL", id)
		}
		tr.Proxy = http.ProxyURL(pu)
	} else {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return &baseHTTPClient{
		id:      id,
		kind:    strings.ToLower(strings.TrimSpace(cfg.Kind)),
		cfg:     cfg,
		apiKey:  strings.TrimSpace(apiKey),
		baseURL: base,
		httpClient: &http.Client{
			Transport: tr,
		},
	}, nil
}

// secrets returns every credential that must be scrubbed from errors: the API
// key and the values of all configured custom headers (Authorization,
// x-api-key, ...).
func (b *baseHTTPClient) secrets() []string {
	out := make([]string, 0, 1+len(b.cfg.Headers))
	out = append(out, b.apiKey)
	for _, v := range b.cfg.Headers {
		out = append(out, v)
	}
	return out
}

// doWithRetry executes an HTTP request with bounded retry/backoff on transient
// 429/5xx failures BEFORE any response stream is consumed.
func (b *baseHTTPClient) doWithRetry(ctx context.Context, buildReq func() (*http.Request, error), parseErr func(status int, body []byte, hdr http.Header) *APIError) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt <= maxHTTPRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := buildReq()
		if err != nil {
			return nil, err
		}
		for hk, hv := range b.cfg.Headers {
			if strings.TrimSpace(hk) != "" {
				req.Header.Set(hk, hv)
			}
		}
		resp, err := b.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = fmt.Errorf("%s request failed: %s", b.id, redactSecrets(err.Error(), b.secrets()...))
			if attempt < maxHTTPRetries {
				if !sleepContext(ctx, retryDelay(attempt, 0)) {
					return nil, ctx.Err()
				}
				continue
			}
			return nil, lastErr
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			resp.Body = newIdleTimeoutBody(resp.Body, b.id, streamIdleTimeout)
			return resp, nil
		}
		rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
		_ = resp.Body.Close()
		apiErr := parseErr(resp.StatusCode, rawBody, resp.Header)
		if apiErr.Retryable() && attempt < maxHTTPRetries {
			if !sleepContext(ctx, retryDelay(attempt, apiErr.RetryAfter)) {
				return nil, ctx.Err()
			}
			lastErr = apiErr
			continue
		}
		return nil, apiErr
	}
	return nil, lastErr
}

// idleTimeoutBody closes the underlying body when no bytes arrive for idle,
// turning a silent stall into a clear, retryable ErrStreamTruncated error.
type idleTimeoutBody struct {
	rc       io.ReadCloser
	provider string
	idle     time.Duration
	timer    *time.Timer
	fired    atomic.Bool
}

func newIdleTimeoutBody(rc io.ReadCloser, provider string, idle time.Duration) io.ReadCloser {
	if idle <= 0 {
		return rc
	}
	b := &idleTimeoutBody{rc: rc, provider: provider, idle: idle}
	b.timer = time.AfterFunc(idle, func() {
		b.fired.Store(true)
		_ = rc.Close()
	})
	return b
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if b.fired.Load() {
		return n, newTruncatedError(b.provider, fmt.Sprintf("no data received for %s; stream aborted", b.idle))
	}
	if n > 0 {
		b.timer.Reset(b.idle)
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	b.timer.Stop()
	return b.rc.Close()
}

func retryDelay(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 && retryAfter <= 30*time.Second {
		return retryAfter
	}
	d := time.Duration(1<<uint(attempt)) * 500 * time.Millisecond
	if d > 8*time.Second {
		d = 8 * time.Second
	}
	return d
}

func parseRetryAfter(hdr http.Header) time.Duration {
	v := strings.TrimSpace(hdr.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

type sseEvent struct {
	Event string
	Data  string
}

// scanSSE parses a Server-Sent Events stream with an explicit line-size limit
// (up to maxSSELineBytes) and delivers each complete event to handle.
func scanSSE(ctx context.Context, r io.Reader, handle func(sseEvent) error) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var (
		eventName string
		dataLines []string
	)
	flush := func() error {
		if len(dataLines) == 0 && eventName == "" {
			return nil
		}
		ev := sseEvent{
			Event: eventName,
			Data:  strings.Join(dataLines, "\n"),
		}
		eventName = ""
		dataLines = dataLines[:0]
		if ev.Data == "" && ev.Event == "" {
			return nil
		}
		return handle(ev)
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := readBoundedLine(br, maxSSELineBytes)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if ferr := flush(); ferr != nil {
				return ferr
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			continue
		}
		if strings.HasPrefix(trimmed, ":") {
			// SSE comment / keepalive
		} else if strings.HasPrefix(trimmed, "event:") {
			eventName = strings.TrimSpace(trimmed[len("event:"):])
		} else if strings.HasPrefix(trimmed, "data:") {
			payload := trimmed[len("data:"):]
			if strings.HasPrefix(payload, " ") {
				payload = payload[1:]
			}
			dataLines = append(dataLines, payload)
		}
		if errors.Is(err, io.EOF) {
			return flush()
		}
	}
}

func readBoundedLine(br *bufio.Reader, limit int) (string, error) {
	var buf bytes.Buffer
	for {
		frag, isPrefix, err := br.ReadLine()
		if len(frag) > 0 {
			if buf.Len()+len(frag) > limit {
				return "", fmt.Errorf("sse line exceeds %d byte limit", limit)
			}
			buf.Write(frag)
		}
		if err != nil {
			return buf.String(), err
		}
		if !isPrefix {
			return buf.String(), nil
		}
	}
}

// NewProvider instantiates a concrete streaming Provider for providerID.
func NewProvider(providerID string, cfg config.LLMProviderConfig, apiKey, proxyURL string) (Provider, error) {
	kind := strings.ToLower(strings.TrimSpace(cfg.Kind))
	switch kind {
	case "anthropic":
		return NewAnthropicProvider(providerID, cfg, apiKey, proxyURL)
	case "openai-chat":
		return NewOpenAIChatProvider(providerID, cfg, apiKey, proxyURL)
	case "openai-responses":
		return NewOpenAIResponsesProvider(providerID, cfg, apiKey, proxyURL)
	case "gemini":
		return NewGeminiProvider(providerID, cfg, apiKey, proxyURL)
	default:
		return nil, fmt.Errorf("unsupported provider kind %q", cfg.Kind)
	}
}

// TestConnection runs a minimal 1-turn smoke completion against p to verify
// endpoint reachability, TLS, authentication, and model availability.
func TestConnection(ctx context.Context, p Provider, model string) (reply string, elapsed time.Duration, usage Usage, err error) {
	start := time.Now()
	var sb strings.Builder
	req := StreamRequest{
		Model: model,
		SystemSections: []SystemSection{
			{Text: "Reply with OK only."},
		},
		Messages: []Message{
			{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "Reply with OK."}}},
		},
		MaxOutputTokens: 32,
	}
	u, _, err := p.Stream(ctx, req, func(ev StreamEvent) {
		if ev.Kind == EventTextDelta && sb.Len() < 256 {
			sb.WriteString(ev.Text)
		}
	})
	return strings.TrimSpace(sb.String()), time.Since(start), u, err
}
