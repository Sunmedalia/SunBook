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

func TestAICompleteFIMCacheCancellationAndSanitize(t *testing.T) {
	if got := sanitizeCompletionText("```go\na + b)\n```", ")\n}"); got != "a + b" {
		t.Fatalf("sanitizeCompletionText failed: got %q", got)
	}

	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"text": "a + b"}},
		})
	})
	origTransport := httpTransport
	httpTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec.Result(), nil
	})
	defer func() { httpTransport = origTransport }()

	p, _ := createPlugin(nil)
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"completion.inline.v1", "settings.v1", "settings.test.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	settings := map[string]any{
		"endpoint": "http://127.0.0.1:11434/v1/completions",
		"api-mode": "fim",
		"model":    "qwen2.5-coder:1.5b",
	}
	reqCtx := map[string]any{
		"path":      "/a.go",
		"language":  "go",
		"prefix":    "func add(a, b int) int {\n\treturn ",
		"suffix":    "\n}",
		"requestId": 1,
	}

	var got sunbookplugin.Result
	deadline := time.Now().Add(3 * time.Second)
	for {
		res, err := execComplete(t, p, map[string]any{
			"command":          "inline-complete",
			"settings":         settings,
			"inlineCompletion": reqCtx,
		})
		if err != nil {
			t.Fatalf("inline-complete failed: %v", err)
		}
		if !res.Pending {
			got = res
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("inline-complete timed out")
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got.InlineCompletion == nil || len(got.InlineCompletion.Items) != 1 || got.InlineCompletion.Items[0].Text != "a + b" {
		t.Fatalf("unexpected inline completion: %+v", got)
	}

	// Second call with identical cursor context must hit LRU cache immediately without another HTTP call.
	reqCtx["requestId"] = 2
	cached, err := execComplete(t, p, map[string]any{
		"command":          "inline-complete",
		"settings":         settings,
		"inlineCompletion": reqCtx,
	})
	if err != nil || cached.Pending || calls.Load() != 1 {
		t.Fatalf("expected immediate cache hit, got cached=%+v err=%v calls=%d", cached, err, calls.Load())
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

	// Connection test succeeds against local server.
	deadline = time.Now().Add(3 * time.Second)
	for {
		res, err := execComplete(t, p, map[string]any{"command": "test-connection", "settings": settings})
		if err != nil {
			t.Fatalf("test-connection failed: %v", err)
		}
		if !res.Pending {
			if !strings.Contains(res.Body, "Connection test passed") {
				t.Fatalf("unexpected test-connection result: %+v", res)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("test-connection timed out")
		}
		time.Sleep(15 * time.Millisecond)
	}
}
