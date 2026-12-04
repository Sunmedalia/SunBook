package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func TestSanitizeCompletionTextEnhancements(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		prefix string
		suffix string
		want   string
	}{
		{
			name:   "fenced_and_suffix_dedup",
			raw:    "```go\na + b)\n```",
			prefix: "x := (",
			suffix: ")\n}",
			want:   "a + b",
		},
		{
			name:   "unclosed_fence_truncated_by_max_tokens",
			raw:    "```go\nreturn a + b",
			prefix: "func add(a, b int) int {\n\t",
			suffix: "\n}",
			want:   "return a + b",
		},
		{
			name:   "think_block_stripped_preserving_indent",
			raw:    "<think>\nLet me compute the sum.\n</think>\n\treturn a + b",
			prefix: "func add(a, b int) int {\n",
			suffix: "\n}",
			want:   "\treturn a + b",
		},
		{
			name:   "unclosed_think_block_dropped",
			raw:    "<think>still reasoning about this function...",
			prefix: "func add(a, b int) int {\n\treturn ",
			suffix: "\n}",
			want:   "",
		},
		{
			name:   "stray_closing_think_tag",
			raw:    "some thought\n</think>\na + b",
			prefix: "func add(a, b int) int {\n\treturn ",
			suffix: "\n}",
			want:   "a + b",
		},
		{
			name:   "leaked_fim_and_cursor_tokens",
			raw:    "<|fim_middle|>a + b<|endoftext|>",
			prefix: "\treturn ",
			suffix: "\n}",
			want:   "a + b",
		},
		{
			name:   "prefix_current_line_overlap_stripped",
			raw:    "return a + b",
			prefix: "func add(a, b int) int {\n\treturn ",
			suffix: "\n}",
			want:   "a + b",
		},
		{
			name:   "prefix_partial_identifier_overlap_stripped",
			raw:    "Println(msg)",
			prefix: "\tfmt.Pri",
			suffix: "\n}",
			want:   "ntln(msg)",
		},
		{
			name:   "balanced_call_parens_preserved_before_closing_paren",
			raw:    "getName()",
			prefix: "fmt.Sprintf(",
			suffix: ")\n",
			want:   "getName()",
		},
		{
			name:   "excess_closing_paren_stripped",
			raw:    "getName())",
			prefix: "fmt.Sprintf(",
			suffix: ")\n",
			want:   "getName()",
		},
		{
			name:   "partial_suffix_overlap_semicolon",
			raw:    "a + b);",
			prefix: "compute(",
			suffix: "); // done\n",
			want:   "a + b",
		},
		{
			name:   "multiline_excess_closing_brace_stripped",
			raw:    "return err\n\t}\n}",
			prefix: "func f() error {\n\tif err != nil {\n\t\t",
			suffix: "\n\t}\n}",
			want:   "return err",
		},
		{
			name:   "multiline_balanced_block_keeps_own_brace",
			raw:    "if ok {\n\t\treturn nil\n\t}",
			prefix: "func f() error {\n\t",
			suffix: "\n\t}",
			want:   "if ok {\n\t\treturn nil\n\t}",
		},
		{
			name:   "trailing_blank_lines_trimmed",
			raw:    "\n\treturn a + b\n   \n\n",
			prefix: "func add(a, b int) int {",
			suffix: "\n}",
			want:   "\n\treturn a + b",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeCompletionText(tc.raw, tc.prefix, tc.suffix)
			if got != tc.want {
				t.Fatalf("sanitizeCompletionText(%q) = %q, want %q", tc.raw, got, tc.want)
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
				"message": map[string]any{"content": "", "thinking": "deep reasoning..."},
				"done_reason": "length",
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

	// 2. Reasoning token exhaustion returns clear actionable error.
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
