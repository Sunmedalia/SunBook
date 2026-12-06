package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

func execComplete(t *testing.T, p *sunbookplugin.Plugin, payload map[string]any) (sunbookplugin.Result, *sunbookplugin.Error) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	res, err := p.Dispatch("execute", raw)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	return res.(sunbookplugin.Result), nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func withMockTransport(t *testing.T, handler http.Handler) {
	t.Helper()
	origTransport := httpTransport
	httpTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec.Result(), nil
	})
	t.Cleanup(func() { httpTransport = origTransport })
}

func pollUntilDone(t *testing.T, p *sunbookplugin.Plugin, payload map[string]any) (sunbookplugin.Result, *sunbookplugin.Error) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		res, err := execComplete(t, p, payload)
		if err != nil || !res.Pending {
			return res, err
		}
		if time.Now().After(deadline) {
			t.Fatal("polling timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSanitizeCompletionTextSharedFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "ai_complete_sanitize_cases.json"))
	if err != nil {
		t.Fatalf("read shared sanitize fixture: %v", err)
	}
	var cases []struct {
		Name         string `json:"name"`
		Raw          string `json:"raw"`
		Prefix       string `json:"prefix"`
		Suffix       string `json:"suffix"`
		Mode         string `json:"mode"`
		Language     string `json:"language"`
		CursorMarker string `json:"cursorMarker"`
		Want         string `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse shared sanitize fixture: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("shared sanitize fixture is empty")
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := sanitizeCompletionText(tc.Raw, tc.Prefix, tc.Suffix, tc.Mode, tc.Language, tc.CursorMarker)
			if got != tc.Want {
				t.Fatalf("sanitizeCompletionText(%q) = %q, want %q", tc.Raw, got, tc.Want)
			}
		})
	}
}

func TestAutoModeDetectionMaxTokensAndErrors(t *testing.T) {
	if got := resolveAPIMode("auto", "https://api.openai.com/v1/chat/completions"); got != "chat" {
		t.Fatalf("expected chat for /v1/chat/completions, got %q", got)
	}
	if got := resolveAPIMode("auto", "http://127.0.0.1:11434/api/chat"); got != "chat" {
		t.Fatalf("expected chat for /api/chat, got %q", got)
	}
	if got := resolveAPIMode("auto", "http://127.0.0.1:11434/api/generate"); got != "fim" {
		t.Fatalf("expected fim for /api/generate, got %q", got)
	}
	if got := resolveAPIMode("auto", "https://api.deepseek.com/beta/completions"); got != "fim" {
		t.Fatalf("expected fim for /beta/completions, got %q", got)
	}

	var lastPath string
	var lastPayload map[string]any
	withMockTransport(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastPayload = nil
		_ = json.NewDecoder(r.Body).Decode(&lastPayload)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/v1/chat/completions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": "<think>check</think>\nreturn a + b"}},
					{"message": map[string]any{"content": "return a + b + 0"}},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/api/chat"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message":     map[string]any{"content": "", "thinking": "deep reasoning..."},
				"done_reason": "length",
			})
		case strings.HasSuffix(r.URL.Path, "/api/chat-no-reason"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": map[string]any{"content": "", "thinking": "some thinking"},
			})
		case strings.HasSuffix(r.URL.Path, "/v1/err"):
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"message": "model 'bad-model' not found for key sk-secret"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	p, _ := createPlugin(nil)
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"completion.inline.v1", "settings.v1", "settings.test.v1"},
	})
	_, _ = p.Dispatch("initialize", initRaw)

	// 1. Auto mode routes /v1/chat/completions to Chat, accepts 2048 max-tokens, returns multiple choices.
	chatSettings := map[string]any{
		"endpoint":        "http://127.0.0.1:11434/v1/chat/completions",
		"api-mode":        "auto",
		"model":           "qwen3-coder",
		"max-tokens":      2048,
		"timeout-seconds": 45,
	}
	res, err := pollUntilDone(t, p, map[string]any{
		"command":  "inline-complete",
		"settings": chatSettings,
		"inlineCompletion": map[string]any{
			"path":      "/workspace/math.go",
			"language":  "go",
			"prefix":    "func add(a, b int) int {\n\treturn ",
			"suffix":    "\n}",
			"requestId": 1,
		},
	})
	if err != nil {
		t.Fatalf("chat auto-mode failed: %v", err)
	}
	if lastPath != "/v1/chat/completions" || lastPayload["messages"] == nil {
		t.Fatalf("expected chat payload on /v1/chat/completions, got path=%q payload=%+v", lastPath, lastPayload)
	}
	if got := int(lastPayload["max_tokens"].(float64)); got != 2048 {
		t.Fatalf("expected max_tokens=2048, got %d", got)
	}
	if res.InlineCompletion == nil || len(res.InlineCompletion.Items) != 2 || res.InlineCompletion.Items[0].Text != "a + b" || res.InlineCompletion.Items[1].Text != "a + b + 0" {
		t.Fatalf("unexpected multi-choice chat items: %+v", res.InlineCompletion)
	}

	// 2. Reasoning token exhaustion returns clear actionable error only on explicit length limit.
	_, err = pollUntilDone(t, p, map[string]any{
		"command": "inline-complete",
		"settings": map[string]any{
			"endpoint":   "http://127.0.0.1:11434/api/chat",
			"api-mode":   "auto",
			"model":      "deepseek-r1",
			"max-tokens": 128,
		},
		"inlineCompletion": map[string]any{
			"language":  "go",
			"prefix":    "func f() {\n\t",
			"suffix":    "\n}",
			"requestId": 2,
		},
	})
	if err == nil || !strings.Contains(err.Message, "Maximum Output Tokens") {
		t.Fatalf("expected reasoning exhaustion error, got %v", err)
	}

	// Missing finish_reason/done_reason must return empty instead of false length error.
	emptyRes, err := pollUntilDone(t, p, map[string]any{
		"command": "inline-complete",
		"settings": map[string]any{
			"endpoint":   "http://127.0.0.1:11434/api/chat-no-reason",
			"api-mode":   "chat",
			"model":      "deepseek-r1",
			"max-tokens": 128,
		},
		"inlineCompletion": map[string]any{
			"language":  "go",
			"prefix":    "func f() {\n\t",
			"suffix":    "\n}",
			"requestId": 20,
		},
	})
	if err != nil || emptyRes.InlineCompletion == nil || len(emptyRes.InlineCompletion.Items) != 0 {
		t.Fatalf("expected empty result when done_reason is omitted, got res=%+v err=%v", emptyRes, err)
	}

	// 3. Upstream HTTP error extracts sanitized detail and redacts API key.
	_, err = pollUntilDone(t, p, map[string]any{
		"command": "inline-complete",
		"settings": map[string]any{
			"endpoint": "http://127.0.0.1:11434/v1/err",
			"api-mode": "fim",
			"model":    "bad-model",
			"api-key":  "sk-secret",
		},
		"inlineCompletion": map[string]any{
			"language":  "go",
			"prefix":    "x := ",
			"requestId": 3,
		},
	})
	if err == nil || !strings.Contains(err.Message, "bad-model") || strings.Contains(err.Message, "sk-secret") {
		t.Fatalf("expected sanitized upstream error without api key, got %v", err)
	}
}

func TestAICompleteFIMCacheManualBypassAndCancellation(t *testing.T) {
	var calls atomic.Int32
	withMockTransport(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"text": "a + b"}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"text": "a + b + c"}}})
	}))

	p, _ := createPlugin(nil)
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"completion.inline.v1", "settings.v1", "settings.test.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	settings := map[string]any{
		"endpoint":   "http://127.0.0.1:11434/v1/completions",
		"api-mode":   "fim",
		"model":      "qwen2.5-coder:1.5b",
		"max-tokens": 128,
	}
	reqCtx := map[string]any{
		"path":      "/a.go",
		"language":  "go",
		"prefix":    "func add(a, b int) int {\n\treturn ",
		"suffix":    "\n}",
		"requestId": 1,
	}

	got, err := pollUntilDone(t, p, map[string]any{
		"command":          "inline-complete",
		"settings":         settings,
		"inlineCompletion": reqCtx,
	})
	if err != nil {
		t.Fatalf("inline-complete failed: %v", err)
	}
	if got.InlineCompletion == nil || len(got.InlineCompletion.Items) != 1 || got.InlineCompletion.Items[0].Text != "a + b" {
		t.Fatalf("unexpected inline completion: %+v", got)
	}

	// Second auto call with identical context hits LRU cache synchronously.
	reqCtx["requestId"] = 2
	cached, err := execComplete(t, p, map[string]any{
		"command":          "inline-complete",
		"settings":         settings,
		"inlineCompletion": reqCtx,
	})
	if err != nil || cached.Pending || calls.Load() != 1 {
		t.Fatalf("expected immediate cache hit, got cached=%+v err=%v calls=%d", cached, err, calls.Load())
	}

	// Changing max-tokens invalidates cache key.
	settingsHigher := map[string]any{
		"endpoint":   "http://127.0.0.1:11434/v1/completions",
		"api-mode":   "fim",
		"model":      "qwen2.5-coder:1.5b",
		"max-tokens": 512,
	}
	reqCtx["requestId"] = 3
	refreshed, err := pollUntilDone(t, p, map[string]any{
		"command":          "inline-complete",
		"settings":         settingsHigher,
		"inlineCompletion": reqCtx,
	})
	if err != nil || calls.Load() != 2 || refreshed.InlineCompletion.Items[0].Text != "a + b + c" {
		t.Fatalf("expected max-tokens change to bypass old cache, got %+v err=%v calls=%d", refreshed, err, calls.Load())
	}

	// Manual trigger bypasses cache to force a fresh completion.
	reqCtx["requestId"] = 4
	reqCtx["triggerKind"] = "manual"
	_, err = pollUntilDone(t, p, map[string]any{
		"command":          "inline-complete",
		"settings":         settingsHigher,
		"inlineCompletion": reqCtx,
	})
	if err != nil || calls.Load() != 3 {
		t.Fatalf("expected manual trigger to bypass cache, got err=%v calls=%d", err, calls.Load())
	}

	// Verify context cancellation when a newer requestId supersedes an in-flight request.
	cancelledCh := make(chan struct{}, 1)
	slowPlugin, _ := createPlugin(func(ctx context.Context, _ completeConfig, ic sunbookplugin.InlineCompletionContext) ([]sunbookplugin.InlineCompletionItem, error) {
		if ic.RequestID == 10 {
			<-ctx.Done()
			cancelledCh <- struct{}{}
			return nil, errCancelled
		}
		return []sunbookplugin.InlineCompletionItem{{Text: "fast"}}, nil
	})
	_, _ = slowPlugin.Dispatch("initialize", initRaw)
	_, _ = execComplete(t, slowPlugin, map[string]any{
		"command":          "inline-complete",
		"settings":         settings,
		"inlineCompletion": map[string]any{"language": "go", "prefix": "slow", "requestId": 10},
	})
	time.Sleep(20 * time.Millisecond)
	_, _ = execComplete(t, slowPlugin, map[string]any{
		"command":          "inline-complete",
		"settings":         settings,
		"inlineCompletion": map[string]any{"language": "go", "prefix": "fast", "requestId": 11},
	})
	select {
	case <-cancelledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("stale in-flight request was not cancelled by newer requestId")
	}

	// Connection test succeeds and reports resolved mode and max tokens.
	res, err := pollUntilDone(t, p, map[string]any{
		"command": "test-connection",
		"settings": map[string]any{
			"endpoint":   "http://127.0.0.1:11434/v1/completions",
			"api-mode":   "auto",
			"model":      "qwen2.5-coder:1.5b",
			"max-tokens": 1024,
		},
	})
	if err != nil {
		t.Fatalf("test-connection failed: %v", err)
	}
	if !strings.Contains(res.Body, "Connection test passed") || !strings.Contains(res.Body, "Mode: auto (fim)") || !strings.Contains(res.Body, "Max Tokens: 1024") {
		t.Fatalf("unexpected test-connection result: %+v", res)
	}
}

func TestUseSSHNetworkSettingAndProxyTransport(t *testing.T) {
	// Invalid use-ssh-network value rejected.
	if _, err := parseSettings(&sunbookplugin.CallContext{
		Settings: map[string]any{"use-ssh-network": "maybe"},
	}); err == nil {
		t.Fatal("expected invalid use-ssh-network value to fail")
	}

	// Enabled on Remote-SSH without proxy must return clear error instead of dialing local loopback.
	if _, err := parseSettings(&sunbookplugin.CallContext{
		Settings:  map[string]any{"use-ssh-network": "yes"},
		Workspace: &sunbookplugin.WorkspaceContext{IsRemote: true, Host: "dev@box"},
	}); err == nil || !strings.Contains(err.Error(), "network proxy") {
		t.Fatalf("expected missing proxy error on Remote-SSH, got %v", err)
	}

	// Enabled on local workspace stays direct (NetworkProxy empty).
	cfgLocal, err := parseSettings(&sunbookplugin.CallContext{
		Settings:  map[string]any{"use-ssh-network": "yes"},
		Workspace: &sunbookplugin.WorkspaceContext{IsRemote: false},
	})
	if err != nil || cfgLocal.NetworkProxy != "" {
		t.Fatalf("unexpected local config: %+v err=%v", cfgLocal, err)
	}

	// Enabled with loopback proxy URL configures transport Proxy cleanly.
	proxyRaw := "http://sunbook:secret-tok@127.0.0.1:45678"
	cfgRemote, err := parseSettings(&sunbookplugin.CallContext{
		Settings:     map[string]any{"use-ssh-network": "yes"},
		Workspace:    &sunbookplugin.WorkspaceContext{IsRemote: true, Host: "dev@box"},
		NetworkProxy: proxyRaw,
	})
	if err != nil || cfgRemote.NetworkProxy != proxyRaw {
		t.Fatalf("unexpected remote proxy config: %+v err=%v", cfgRemote, err)
	}
	tr, err := transportForConfig(cfgRemote)
	if err != nil {
		t.Fatalf("transportForConfig failed: %v", err)
	}
	httpTr, ok := tr.(*http.Transport)
	if !ok || httpTr.Proxy == nil {
		t.Fatalf("expected *http.Transport with Proxy configured, got %T", tr)
	}
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:11434/v1/completions", nil)
	gotProxy, err := httpTr.Proxy(req)
	if err != nil || gotProxy == nil || gotProxy.String() != proxyRaw {
		t.Fatalf("transport proxy = (%v, %v), want %q", gotProxy, err, proxyRaw)
	}

	// Non-loopback proxy URL must be rejected.
	if _, err := transportForConfig(completeConfig{NetworkProxy: "http://evil.example.com:8080"}); err == nil {
		t.Fatal("expected non-loopback proxy URL to be rejected")
	}
}
