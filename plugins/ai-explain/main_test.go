package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func execExplain(t *testing.T, p *sunbookplugin.Plugin, payload map[string]any) (sunbookplugin.Result, *sunbookplugin.Error) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	res, err := p.Dispatch("execute", raw)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	return res.(sunbookplugin.Result), nil
}

func TestAIExplainLiveHTTPPollingAndRedaction(t *testing.T) {
	const secret = "sk-test-secret-12345"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req chatPayload
		_ = json.NewDecoder(r.Body).Decode(&req)
		content := "## 代码解释\n这是一个测试函数。"
		if len(req.Messages) > 0 && req.Messages[0].Content == minimalPrompt {
			content = "2 " + secret
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": content}},
			},
		})
	})

	origTransport := httpTransport
	httpTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		return rec.Result(), nil
	})
	defer func() { httpTransport = origTransport }()

	p := createPlugin(nil)
	initRaw, _ := json.Marshal(map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"preview.markdown", "preview.markdown.static", "preview.markdown.poll", "settings.v1", "settings.test.v1"},
	})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	settings := map[string]any{
		"endpoint":        "http://127.0.0.1:11434/v1/chat/completions",
		"model":           "local-test",
		"api-key":         secret,
		"timeout-seconds": 10,
	}
	doc := sunbookplugin.Document{Path: "/app/main.go", Version: 2, Text: "package main\nfunc main() {}\n"}

	// Remote HTTP without HTTPS must be rejected.
	if _, err := execExplain(t, p, map[string]any{
		"command":  "explain-file",
		"document": doc,
		"settings": map[string]any{"endpoint": "http://api.example.com/v1/chat/completions"},
	}); err == nil || !strings.Contains(err.Message, "HTTPS") {
		t.Fatalf("expected HTTPS rejection, got %v", err)
	}

	// Poll explain-file until pending becomes false.
	var finalRes sunbookplugin.Result
	deadline := time.Now().Add(3 * time.Second)
	for {
		res, err := execExplain(t, p, map[string]any{"command": "explain-file", "document": doc, "settings": settings})
		if err != nil {
			t.Fatalf("explain-file failed: %v", err)
		}
		if !res.Pending {
			finalRes = res
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("explain-file timed out")
		}
		time.Sleep(15 * time.Millisecond)
	}
	if finalRes.Preview == nil || !strings.Contains(finalRes.Preview.Text, "## 代码解释") {
		t.Fatalf("unexpected explain result: %+v", finalRes)
	}

	// Test prompt must redact secret from model reply.
	var promptRes sunbookplugin.Result
	deadline = time.Now().Add(3 * time.Second)
	for {
		res, err := execExplain(t, p, map[string]any{"command": "test-prompt", "settings": settings})
		if err != nil {
			t.Fatalf("test-prompt failed: %v", err)
		}
		if !res.Pending {
			promptRes = res
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("test-prompt timed out")
		}
		time.Sleep(15 * time.Millisecond)
	}
	if strings.Contains(promptRes.Body, secret) || !strings.Contains(promptRes.Body, "[redacted]") {
		t.Fatalf("secret was not redacted in test-prompt output:\n%s", promptRes.Body)
	}
}

func TestAIExplainUseSSHNetworkSettingAndProxyTransport(t *testing.T) {
	if _, err := parseSettings(&sunbookplugin.CallContext{
		Settings: map[string]any{"use-ssh-network": "invalid"},
	}); err == nil {
		t.Fatal("expected invalid use-ssh-network to fail")
	}
	if _, err := parseSettings(&sunbookplugin.CallContext{
		Settings:  map[string]any{"use-ssh-network": "yes"},
		Workspace: &sunbookplugin.WorkspaceContext{IsRemote: true, Host: "dev@box"},
	}); err == nil || !strings.Contains(err.Error(), "network proxy") {
		t.Fatalf("expected missing proxy error on Remote-SSH, got %v", err)
	}
	proxyRaw := "http://sunbook:tok-explain@127.0.0.1:45679"
	cfg, err := parseSettings(&sunbookplugin.CallContext{
		Settings:     map[string]any{"use-ssh-network": "yes"},
		Workspace:    &sunbookplugin.WorkspaceContext{IsRemote: true, Host: "dev@box"},
		NetworkProxy: proxyRaw,
	})
	if err != nil || cfg.NetworkProxy != proxyRaw {
		t.Fatalf("unexpected explain proxy config: %+v err=%v", cfg, err)
	}
	tr, err := transportForConfig(cfg)
	if err != nil {
		t.Fatalf("transportForConfig failed: %v", err)
	}
	httpTr, ok := tr.(*http.Transport)
	if !ok || httpTr.Proxy == nil {
		t.Fatalf("expected *http.Transport with Proxy configured, got %T", tr)
	}
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:11434/v1/chat/completions", nil)
	gotProxy, err := httpTr.Proxy(req)
	if err != nil || gotProxy == nil || gotProxy.String() != proxyRaw {
		t.Fatalf("transport proxy = (%v, %v), want %q", gotProxy, err, proxyRaw)
	}
	if _, err := transportForConfig(explainConfig{NetworkProxy: "http://10.0.0.1:8080"}); err == nil {
		t.Fatal("expected non-loopback proxy URL to be rejected")
	}
}
