package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"sunbook/internal/config"
)

func sseHandler(body string, capture *map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if capture != nil {
			_ = json.NewDecoder(r.Body).Decode(capture)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, body)
	}
}

func userMsg(text string) []Message {
	return []Message{{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: text}}}}
}

func TestStreamTruncationIsRetryableErrorForAllProviders(t *testing.T) {
	cfg := func(kind, base string) config.LLMProviderConfig {
		return config.LLMProviderConfig{Kind: kind, BaseURL: base}
	}
	cases := []struct {
		name  string
		build func() (Provider, *baseHTTPClient)
		body  string
		model string
	}{
		{"anthropic", func() (Provider, *baseHTTPClient) {
			p, _ := NewAnthropicProvider("a", cfg("anthropic", "https://api.anthropic.com"), "sk-ant-xxxxxx", "")
			return p, p.baseHTTPClient
		}, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu\",\"name\":\"write_file\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\"}}\n\n", "claude-sonnet-4-5"},
		{"openai-chat", func() (Provider, *baseHTTPClient) {
			p, _ := NewOpenAIChatProvider("o", cfg("openai-chat", "https://api.openai.com/v1"), "sk-xxxxxx", "")
			return p, p.baseHTTPClient
		}, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n", "gpt-4o"},
		{"openai-responses", func() (Provider, *baseHTTPClient) {
			p, _ := NewOpenAIResponsesProvider("r", cfg("openai-responses", "https://api.openai.com/v1"), "sk-xxxxxx", "")
			return p, p.baseHTTPClient
		}, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n", "gpt-5"},
		{"gemini", func() (Provider, *baseHTTPClient) {
			p, _ := NewGeminiProvider("g", cfg("gemini", "https://generativelanguage.googleapis.com/v1beta"), "AIza-xxxxxx", "")
			return p, p.baseHTTPClient
		}, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"partial\"}]}}]}\n\n", "gemini-2.5-pro"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, base := tc.build()
			installMockHandler(base, sseHandler(tc.body, nil))
			var gotDone, gotToolDone bool
			_, _, err := p.Stream(context.Background(), StreamRequest{Model: tc.model, Messages: userMsg("hi")}, func(ev StreamEvent) {
				switch ev.Kind {
				case EventDone:
					gotDone = true
				case EventToolCallDone:
					gotToolDone = true
				}
			})
			if !errors.Is(err, ErrStreamTruncated) {
				t.Fatalf("expected ErrStreamTruncated, got %v", err)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || !apiErr.Retryable() {
				t.Fatalf("truncation must be a retryable APIError: %#v", err)
			}
			if gotDone || gotToolDone {
				t.Fatalf("truncated stream must not emit Done/ToolCallDone (done=%v tool=%v)", gotDone, gotToolDone)
			}
		})
	}
}

func TestAnthropicFlushesOpenToolUseOnMessageStop(t *testing.T) {
	p, _ := NewAnthropicProvider("a", config.LLMProviderConfig{Kind: "anthropic", BaseURL: "https://api.anthropic.com"}, "sk-ant-xxxxxx", "")
	installMockHandler(p.baseHTTPClient, sseHandler(
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu\",\"name\":\"read_file\"}}\n\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"a\\\"}\"}}\n\n"+
			"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"}}\n\n"+
			"data: {\"type\":\"message_stop\"}\n\n", nil))
	var args string
	_, stop, err := p.Stream(context.Background(), StreamRequest{Model: "claude-sonnet-4-5", Messages: userMsg("x")}, func(ev StreamEvent) {
		if ev.Kind == EventToolCallDone {
			args = string(ev.Args)
		}
	})
	if err != nil || stop != "tool_use" || args != `{"path":"a"}` {
		t.Fatalf("err=%v stop=%q args=%q", err, stop, args)
	}
}

func TestInvalidToolArgsAreWrappedAndFlagged(t *testing.T) {
	p, _ := NewOpenAIChatProvider("o", config.LLMProviderConfig{Kind: "openai-chat", BaseURL: "https://api.openai.com/v1"}, "sk-xxxxxx", "")
	installMockHandler(p.baseHTTPClient, sseHandler(
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"edit\",\"arguments\":\"{\\\"path\\\": \\\"a\"}}]}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"c2\",\"function\":{\"name\":\"list\",\"arguments\":\"\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n"+
			"data: [DONE]\n\n", nil))
	var evs []StreamEvent
	_, _, err := p.Stream(context.Background(), StreamRequest{Model: "gpt-4o", Messages: userMsg("x")}, func(ev StreamEvent) {
		if ev.Kind == EventToolCallDone {
			evs = append(evs, ev)
		}
	})
	if err != nil || len(evs) != 2 {
		t.Fatalf("err=%v events=%d", err, len(evs))
	}
	bad, empty := evs[0], evs[1]
	if !bad.ArgsInvalid || bad.ArgsError == "" || !json.Valid(bad.Args) {
		t.Fatalf("invalid args not flagged/wrapped: %+v", bad)
	}
	var wrapped map[string]string
	if err := json.Unmarshal(bad.Args, &wrapped); err != nil || wrapped["_invalid_json"] != `{"path": "a` {
		t.Fatalf("wrapped args = %s (%v)", bad.Args, err)
	}
	if empty.ArgsInvalid || string(empty.Args) != `{}` {
		t.Fatalf("empty args should become {}: %+v", empty)
	}
	// Non-object JSON is also rejected so Anthropic history (input must be an object) stays valid.
	if _, invalid, _ := finalizeToolArgs(`["x"]`); !invalid {
		t.Fatal("array args should be flagged invalid")
	}
}

func TestGeminiSignatureOnFunctionCallPartAndSchemaAndIDs(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "go"}}},
		{Role: RoleAssistant, Parts: []ContentPart{
			{Type: "thinking", Text: "plan", Signature: "concat-sig-should-not-be-sent"},
			{Type: "tool_use", ToolCallID: "c1", ToolName: "read", Input: json.RawMessage(`{"p":1}`), Signature: "sigA"},
			{Type: "tool_use", ToolCallID: "c2", ToolName: "read", Input: json.RawMessage(`{"p":2}`)},
		}},
	}
	contents := encodeGeminiContents(msgs)
	raw, _ := json.Marshal(contents)
	if strings.Contains(string(raw), "concat-sig") || strings.Contains(string(raw), `"thought":true`) {
		t.Fatalf("thought part/signature must not be replayed: %s", raw)
	}
	modelParts := contents[1]["parts"].([]map[string]any)
	if len(modelParts) != 2 || modelParts[0]["thoughtSignature"] != "sigA" || modelParts[0]["functionCall"] == nil {
		t.Fatalf("signature must sit on its functionCall part: %s", raw)
	}
	if _, ok := modelParts[1]["thoughtSignature"]; ok {
		t.Fatalf("unsigned call must not get a signature: %s", raw)
	}

	tools := encodeGeminiTools([]ToolSpec{{Name: "t", InputSchema: json.RawMessage(`{"$schema":"x","type":"object","additionalProperties":false}`)}})
	if _, ok := tools[0]["parameters"]; ok {
		t.Fatal("expected parametersJsonSchema, not parameters")
	}
	sch := tools[0]["parametersJsonSchema"].(map[string]any)
	if _, ok := sch["$schema"]; ok {
		t.Fatal("$schema should be stripped")
	}

	p, _ := NewGeminiProvider("g", config.LLMProviderConfig{Kind: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta"}, "AIza-xxxxxx", "")
	installMockHandler(p.baseHTTPClient, sseHandler("data: {\"candidates\":[{\"finishReason\":\"STOP\",\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"ls\",\"args\":{}}}]}}]}\n\n", nil))
	ids := map[string]bool{}
	for i := 0; i < 2; i++ {
		_, _, err := p.Stream(context.Background(), StreamRequest{Model: "gemini-2.5-flash", Messages: userMsg("x")}, func(ev StreamEvent) {
			if ev.Kind == EventToolCallDone {
				ids[ev.ToolCallID] = true
			}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(ids) != 2 {
		t.Fatalf("synthesized gemini call IDs must be unique across streams: %v", ids)
	}
}

func TestAnthropicThinkingBlocksKeepOwnSignaturesAndRedacted(t *testing.T) {
	p, _ := NewAnthropicProvider("a", config.LLMProviderConfig{Kind: "anthropic", BaseURL: "https://api.anthropic.com"}, "sk-ant-xxxxxx", "")
	installMockHandler(p.baseHTTPClient, sseHandler(
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"one\"}}\n\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"s1\"}}\n\n"+
			"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
			"data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"redacted_thinking\",\"data\":\"opaque\"}}\n\n"+
			"data: {\"type\":\"content_block_stop\",\"index\":1}\n\n"+
			"data: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"two\"}}\n\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"s2\"}}\n\n"+
			"data: {\"type\":\"content_block_stop\",\"index\":2}\n\n"+
			"data: {\"type\":\"message_stop\"}\n\n", nil))
	var blocks []ContentPart
	_, _, err := p.Stream(context.Background(), StreamRequest{Model: "claude-sonnet-4-5", Messages: userMsg("x")}, func(ev StreamEvent) {
		if ev.Kind == EventThinkingBlockDone && ev.Block != nil {
			blocks = append(blocks, *ev.Block)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 3 || blocks[0].Signature != "s1" || blocks[0].Text != "one" ||
		blocks[1].Type != "redacted_thinking" || blocks[1].Data != "opaque" ||
		blocks[2].Signature != "s2" || blocks[2].Text != "two" {
		t.Fatalf("unexpected blocks: %+v", blocks)
	}
	enc := encodeAnthropicMessages([]Message{{Role: RoleAssistant, Parts: blocks}})
	raw, _ := json.Marshal(enc)
	if !strings.Contains(string(raw), `{"data":"opaque","type":"redacted_thinking"}`) || !strings.Contains(string(raw), `"signature":"s2"`) {
		t.Fatalf("redacted/thinking blocks not round-tripped: %s", raw)
	}
}

func TestOpenAIChatReasoningModelParams(t *testing.T) {
	var body map[string]any
	p, _ := NewOpenAIChatProvider("o", config.LLMProviderConfig{Kind: "openai-chat", BaseURL: "https://api.openai.com/v1"}, "sk-xxxxxx", "")
	installMockHandler(p.baseHTTPClient, sseHandler("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", &body))
	temp := 0.2
	if _, _, err := p.Stream(context.Background(), StreamRequest{Model: "o4-mini", ReasoningEffort: "max", Temperature: &temp, Messages: userMsg("x")}, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["max_tokens"]; ok || body["max_completion_tokens"] == nil || body["reasoning_effort"] != "high" || body["temperature"] != nil {
		t.Fatalf("reasoning payload wrong: %v", body)
	}
	body = nil
	if _, _, err := p.Stream(context.Background(), StreamRequest{Model: "gpt-4o", Messages: userMsg("x")}, nil); err != nil {
		t.Fatal(err)
	}
	if body["max_tokens"] == nil || body["max_completion_tokens"] != nil {
		t.Fatalf("non-reasoning payload wrong: %v", body)
	}
}

func TestModelCatalogLongestPrefixPricing(t *testing.T) {
	cases := []struct {
		id        string
		in, out   float64
		ctxWindow int
	}{
		{"gpt-4o-mini-2024-07-18", 0.15, 0.60, 128000},
		{"gpt-4o", 2.5, 10, 128000},
		{"gpt-5-mini", 0.25, 2.0, 400000},
		{"gpt-5-nano", 0.05, 0.40, 400000},
		{"gpt-5", 1.25, 10, 400000},
		{"o3-mini", 1.10, 4.40, 200000},
		{"o4-mini", 1.10, 4.40, 200000},
		{"claude-opus-4-5-20251101", 5, 25, 200000},
		{"claude-opus-4-1-20250805", 15, 75, 200000},
		{"claude-opus-4-20250514", 15, 75, 200000},
		{"claude-sonnet-4-5", 3, 15, 200000},
		{"claude-haiku-4-5", 1, 5, 200000},
		{"claude-3-5-haiku-latest", 0.8, 4, 200000},
		{"anthropic/claude-sonnet-4", 3, 15, 200000},
		// Unknown newer family member: context known, price left unknown.
		{"claude-opus-4-9", 0, 0, 200000},
		// No substring matching: "my-gpt-4o-proxy" must not resolve to gpt-4o.
		{"my-gpt-4o-proxy", 0, 0, defaultUnknownModelContextWindow},
	}
	for _, c := range cases {
		info := ResolveModelInfo(c.id, config.LLMProviderConfig{})
		if info.InputPricePerMTok != c.in || info.OutputPricePerMTok != c.out || info.ContextWindow != c.ctxWindow {
			t.Errorf("%s: got in=%v out=%v ctx=%d", c.id, info.InputPricePerMTok, info.OutputPricePerMTok, info.ContextWindow)
		}
	}
	local := ResolveModelInfo("llama3.1:8b", config.LLMProviderConfig{BaseURL: "http://127.0.0.1:11434/v1"})
	if local.ContextWindow != localUnknownModelContextWindow {
		t.Errorf("unknown local model ctx = %d", local.ContextWindow)
	}
}

func TestRedactSecretsCoversCustomHeaders(t *testing.T) {
	p, _ := NewOpenAIChatProvider("o", config.LLMProviderConfig{
		Kind: "openai-chat", BaseURL: "https://gw.example.com/v1",
		Headers: map[string]string{"Authorization": "Bearer gw-token-123456", "x-api-key": "hdr-key-abcdef"},
	}, "sk-main-xxxxxx", "")
	installMockHandler(p.baseHTTPClient, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"bad token gw-token-123456 and hdr-key-abcdef and sk-main-xxxxxx"}}`)
	})
	_, _, err := p.Stream(context.Background(), StreamRequest{Model: "gpt-4o", Messages: userMsg("x")}, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	for _, sec := range []string{"gw-token-123456", "hdr-key-abcdef", "sk-main-xxxxxx"} {
		if strings.Contains(err.Error(), sec) {
			t.Fatalf("secret %q leaked: %v", sec, err)
		}
	}
}

type blockingBody struct{ closed chan struct{} }

func (b *blockingBody) Read(p []byte) (int, error) { <-b.closed; return 0, io.ErrClosedPipe }
func (b *blockingBody) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

func TestIdleTimeoutBodyAbortsStalledStream(t *testing.T) {
	body := newIdleTimeoutBody(&blockingBody{closed: make(chan struct{})}, "x", 30*time.Millisecond)
	defer body.Close()
	start := time.Now()
	_, err := body.Read(make([]byte, 8))
	if !errors.Is(err, ErrStreamTruncated) || !strings.Contains(err.Error(), "no data received") {
		t.Fatalf("expected idle truncation error, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("idle timeout did not fire promptly")
	}
}

func TestSSHProxyURLFailsClosed(t *testing.T) {
	_, err := NewOpenAIChatProvider("o", config.LLMProviderConfig{Kind: "openai-chat", BaseURL: "https://api.openai.com/v1", UseSSHNetwork: true}, "k", "::not a url")
	if err == nil {
		t.Fatal("expected invalid SSH proxy URL to fail instead of falling back to direct")
	}
}
