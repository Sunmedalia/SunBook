package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"sunbook/internal/config"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func installMockHandler(base *baseHTTPClient, h http.HandlerFunc) {
	base.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			h(rec, req)
			res := rec.Result()
			if res.Body == nil {
				res.Body = io.NopCloser(strings.NewReader(""))
			}
			return res, nil
		}),
	}
}

func TestAnthropicStreamThinkingToolsAndCachePolicy(t *testing.T) {
	var gotBody map[string]any
	var gotKey string
	p, err := NewAnthropicProvider("anthropic", config.LLMProviderConfig{Kind: "anthropic", BaseURL: "https://api.anthropic.com"}, "sk-ant-secret", "")
	if err != nil {
		t.Fatal(err)
	}
	installMockHandler(p.baseHTTPClient, func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-api-key")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ""+
			"event: message_start\n"+
			"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":800,\"cache_creation_input_tokens\":50}}}\n\n"+
			"event: content_block_start\n"+
			"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\"}}\n\n"+
			"event: content_block_delta\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"plan step\"}}\n\n"+
			"event: content_block_delta\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig_123\"}}\n\n"+
			"event: content_block_stop\n"+
			"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
			"event: content_block_start\n"+
			"data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\"}}\n\n"+
			"event: content_block_delta\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"Checking file.\"}}\n\n"+
			"event: content_block_stop\n"+
			"data: {\"type\":\"content_block_stop\",\"index\":1}\n\n"+
			"event: content_block_start\n"+
			"data: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_1\",\"name\":\"read_file\"}}\n\n"+
			"event: content_block_delta\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\"}}\n\n"+
			"event: content_block_delta\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"main.go\\\"}\"}}\n\n"+
			"event: content_block_stop\n"+
			"data: {\"type\":\"content_block_stop\",\"index\":2}\n\n"+
			"event: message_delta\n"+
			"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":42}}\n\n"+
			"event: message_stop\n"+
			"data: {\"type\":\"message_stop\"}\n\n")
	})
	var textBuf, thinkBuf, sigBuf strings.Builder
	var toolArgs string
	usage, stopReason, err := p.Stream(context.Background(), StreamRequest{
		Model:           "claude-sonnet-4-5",
		ReasoningEffort: "medium",
		SystemSections:  []SystemSection{{Text: "Core system"}, {Text: "Repo map"}},
		Messages:        []Message{{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "Inspect main.go"}}}},
		Tools:           []ToolSpec{{Name: "read_file", Description: "Read file", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	}, func(ev StreamEvent) {
		switch ev.Kind {
		case EventTextDelta:
			textBuf.WriteString(ev.Text)
		case EventThinkingDelta:
			thinkBuf.WriteString(ev.Text)
			sigBuf.WriteString(ev.Signature)
		case EventToolCallDone:
			toolArgs = string(ev.Args)
		}
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if gotKey != "sk-ant-secret" {
		t.Fatalf("api key header = %q", gotKey)
	}
	if stopReason != "tool_use" || textBuf.String() != "Checking file." || thinkBuf.String() != "plan step" || sigBuf.String() != "sig_123" {
		t.Fatalf("unexpected stream output: stop=%q text=%q think=%q sig=%q", stopReason, textBuf.String(), thinkBuf.String(), sigBuf.String())
	}
	if toolArgs != `{"path":"main.go"}` {
		t.Fatalf("toolArgs = %q", toolArgs)
	}
	if usage.CacheReadTokens != 800 || usage.InputTokens != 100 || usage.OutputTokens != 42 || usage.EstimatedCostNano <= 0 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
	if usage.CacheHitRatio() < 0.8 {
		t.Fatalf("expected high cache hit ratio, got %.2f", usage.CacheHitRatio())
	}
	// Verify single optimal system cache_control breakpoint was placed at end of static system prefix.
	sysList, ok := gotBody["system"].([]any)
	if !ok || len(sysList) != 2 {
		t.Fatalf("expected 2 system sections, got %#v", gotBody["system"])
	}
	firstSys := sysList[0].(map[string]any)
	lastSys := sysList[1].(map[string]any)
	if firstSys["cache_control"] != nil {
		t.Fatalf("did not expect wasted cache_control on system[0]: %#v", firstSys)
	}
	if lastSys["cache_control"] == nil {
		t.Fatalf("expected cache_control on last static system section[1]: %#v", lastSys)
	}
}

func TestOpenAIChatStreamThinkTagsAndToolCalls(t *testing.T) {
	p, err := NewOpenAIChatProvider("deepseek", config.LLMProviderConfig{Kind: "openai-chat", BaseURL: "https://api.deepseek.com/v1"}, "sk-test-key", "")
	if err != nil {
		t.Fatal(err)
	}
	installMockHandler(p.baseHTTPClient, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ""+
			"data: {\"choices\":[{\"delta\":{\"content\":\"<thi\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"content\":\"nk>deep thought</think>Hello \"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"content\":\"world\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"search_files\",\"arguments\":\"{\\\"query\\\":\\\"foo\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n"+
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":500,\"completion_tokens\":60,\"prompt_tokens_details\":{\"cached_tokens\":300}}}\n\n"+
			"data: [DONE]\n\n")
	})
	var think, text, toolName, toolArgs string
	usage, stop, err := p.Stream(context.Background(), StreamRequest{
		Model:    "deepseek-chat",
		Messages: []Message{{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "hi"}}}},
	}, func(ev StreamEvent) {
		switch ev.Kind {
		case EventThinkingDelta:
			think += ev.Text
		case EventTextDelta:
			text += ev.Text
		case EventToolCallDone:
			toolName = ev.ToolName
			toolArgs = string(ev.Args)
		}
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if think != "deep thought" || text != "Hello world" || toolName != "search_files" || toolArgs != `{"query":"foo"}` || stop != "tool_use" {
		t.Fatalf("unexpected: think=%q text=%q tool=%q args=%q stop=%q", think, text, toolName, toolArgs, stop)
	}
	if usage.CacheReadTokens != 300 || usage.InputTokens != 200 || usage.OutputTokens != 60 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
}

func TestOpenAIResponsesStreamAndAffinity(t *testing.T) {
	var gotBody map[string]any
	p, err := NewOpenAIResponsesProvider("openai", config.LLMProviderConfig{Kind: "openai-responses", BaseURL: "https://api.openai.com/v1"}, "sk-openai", "")
	if err != nil {
		t.Fatal(err)
	}
	installMockHandler(p.baseHTTPClient, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ""+
			"data: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"checking\"}\n\n"+
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"Done.\"}\n\n"+
			"data: {\"type\":\"response.output_item.added\",\"item\":{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_abc\",\"name\":\"git_inspect\"}}\n\n"+
			"data: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"fc_1\",\"delta\":\"{\\\"action\\\":\\\"status\\\"}\"}\n\n"+
			"data: {\"type\":\"response.function_call_arguments.done\",\"item_id\":\"fc_1\",\"arguments\":\"{\\\"action\\\":\\\"status\\\"}\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":400,\"output_tokens\":25,\"input_tokens_details\":{\"cached_tokens\":250}}}}\n\n")
	})
	var text, think, toolID string
	usage, stop, err := p.Stream(context.Background(), StreamRequest{
		Model:           "gpt-5",
		SessionAffinity: "sess-42",
		ReasoningEffort: "high",
		Messages:        []Message{{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "status?"}}}},
	}, func(ev StreamEvent) {
		switch ev.Kind {
		case EventTextDelta:
			text += ev.Text
		case EventThinkingDelta:
			think += ev.Text
		case EventToolCallDone:
			toolID = ev.ToolCallID
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotBody["prompt_cache_key"] != "sess-42" {
		t.Fatalf("prompt_cache_key = %v", gotBody["prompt_cache_key"])
	}
	if text != "Done." || think != "checking" || toolID != "call_abc" || stop != "tool_use" || usage.CacheReadTokens != 250 {
		t.Fatalf("unexpected: text=%q think=%q toolID=%q stop=%q usage=%+v", text, think, toolID, stop, usage)
	}
}

func TestGeminiStreamAndHeaderAuth(t *testing.T) {
	var gotKey, gotQuery string
	p, err := NewGeminiProvider("gemini", config.LLMProviderConfig{Kind: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta"}, "AIza-secret-key", "")
	if err != nil {
		t.Fatal(err)
	}
	installMockHandler(p.baseHTTPClient, func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-goog-api-key")
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ""+
			"data: {\"candidates\":[{\"finishReason\":\"STOP\",\"content\":{\"parts\":[{\"thought\":true,\"text\":\"hmm\"},{\"text\":\"Hi!\"},{\"functionCall\":{\"id\":\"gc1\",\"name\":\"list_files\",\"args\":{\"path\":\".\"}},\"thoughtSignature\":\"gsig\"}]}}],\"usageMetadata\":{\"promptTokenCount\":300,\"candidatesTokenCount\":20,\"cachedContentTokenCount\":100,\"thoughtsTokenCount\":5}}\n\n")
	})
	var text, think, sig, fnName string
	usage, stop, err := p.Stream(context.Background(), StreamRequest{
		Model:           "gemini-2.5-pro",
		ReasoningEffort: "low",
		Messages:        []Message{{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "list"}}}},
	}, func(ev StreamEvent) {
		switch ev.Kind {
		case EventTextDelta:
			text += ev.Text
		case EventThinkingDelta:
			think += ev.Text
			if ev.Signature != "" {
				t.Errorf("gemini signature must not be emitted as a thinking signature")
			}
		case EventToolCallDone:
			fnName = ev.ToolName
			sig = ev.Signature
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotKey != "AIza-secret-key" || strings.Contains(gotQuery, "AIza") {
		t.Fatalf("expected key in header only, got key=%q query=%q", gotKey, gotQuery)
	}
	if text != "Hi!" || think != "hmm" || sig != "gsig" || fnName != "list_files" || stop != "tool_use" || usage.ReasoningTokens != 5 || usage.OutputTokens != 25 {
		t.Fatalf("unexpected: text=%q think=%q sig=%q fn=%q stop=%q usage=%+v", text, think, sig, fnName, stop, usage)
	}
}

func TestRetryOn429AndClassifyContextOverflowWithRedaction(t *testing.T) {
	var attempts atomic.Int32
	p, err := NewAnthropicProvider("anthropic", config.LLMProviderConfig{Kind: "anthropic", BaseURL: "https://api.anthropic.com"}, "sk-super-secret-xyz", "")
	if err != nil {
		t.Fatal(err)
	}
	installMockHandler(p.baseHTTPClient, func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"rate limit hit"}}`)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"prompt is too long for key sk-super-secret-xyz"}}`)
	})
	_, _, err = p.Stream(context.Background(), StreamRequest{
		Model:    "claude-sonnet-4-5",
		Messages: []Message{{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "hi"}}}},
	}, nil)
	if !errors.Is(err, ErrContextOverflow) {
		t.Fatalf("expected ErrContextOverflow, got %v", err)
	}
	if strings.Contains(err.Error(), "sk-super-secret-xyz") {
		t.Fatalf("API key leaked into error: %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts (1 retry), got %d", attempts.Load())
	}
}

func TestConnectionSmoke(t *testing.T) {
	raw, err := NewProvider("ollama", config.LLMProviderConfig{Kind: "openai-chat", BaseURL: "http://127.0.0.1:11434/v1"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	p := raw.(*OpenAIChatProvider)
	installMockHandler(p.baseHTTPClient, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	reply, _, _, err := TestConnection(context.Background(), p, "qwen2.5-coder")
	if err != nil || reply != "OK" {
		t.Fatalf("TestConnection = (%q, %v)", reply, err)
	}
}

func TestApplyCachePolicyPreservesDynamicSectionAndMarksTwoMessageTurns(t *testing.T) {
	req := StreamRequest{
		SystemSections: []SystemSection{
			{Text: "Static core rules"},
			{Text: "Project memory + pinned repo map", CachePoint: true},
			{Text: "CURRENT MODE: AUTO"},
		},
		Tools: []ToolSpec{{Name: "read_file", Description: "Read"}},
		Messages: []Message{
			{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "turn 1"}}},
			{Role: RoleAssistant, Parts: []ContentPart{{Type: "tool_use", ToolCallID: "t1", ToolName: "read_file"}}},
			{Role: RoleTool, Parts: []ContentPart{{Type: "tool_result", ToolCallID: "t1", Text: "content 1"}}},
			{Role: RoleAssistant, Parts: []ContentPart{{Type: "tool_use", ToolCallID: "t2", ToolName: "read_file"}}},
			{Role: RoleTool, Parts: []ContentPart{{Type: "tool_result", ToolCallID: "t2", Text: "content 2"}}},
		},
	}
	out := ApplyCachePolicy("anthropic", req)
	if out.SystemSections[0].CachePoint || !out.SystemSections[1].CachePoint || out.SystemSections[2].CachePoint {
		t.Fatalf("unexpected system breakpoints: %+v", out.SystemSections)
	}
	// Tool takes 1, system takes 1 => 2 remaining breakpoints placed on last two user/tool messages (indices 2 and 4).
	if out.Messages[0].Parts[0].CachePoint || !out.Messages[2].Parts[0].CachePoint || !out.Messages[4].Parts[0].CachePoint {
		t.Fatalf("unexpected message breakpoints: m0=%v m2=%v m4=%v",
			out.Messages[0].Parts[0].CachePoint, out.Messages[2].Parts[0].CachePoint, out.Messages[4].Parts[0].CachePoint)
	}
}

func TestOpenAIChatAffinityOnlyForOfficialEndpoint(t *testing.T) {
	var officialBody, thirdPartyBody map[string]any
	official, err := NewOpenAIChatProvider("openai", config.LLMProviderConfig{Kind: "openai-chat", BaseURL: "https://api.openai.com/v1"}, "sk-oa", "")
	if err != nil {
		t.Fatal(err)
	}
	installMockHandler(official.baseHTTPClient, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&officialBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	if _, _, err := official.Stream(context.Background(), StreamRequest{
		Model: "gpt-4.1", SessionAffinity: "sess-1", Messages: []Message{{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "hi"}}}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if officialBody["prompt_cache_key"] != "sess-1" {
		t.Fatalf("expected prompt_cache_key for api.openai.com, got %v", officialBody["prompt_cache_key"])
	}

	ds, err := NewOpenAIChatProvider("deepseek", config.LLMProviderConfig{Kind: "openai-chat", BaseURL: "https://api.deepseek.com/v1"}, "sk-ds", "")
	if err != nil {
		t.Fatal(err)
	}
	installMockHandler(ds.baseHTTPClient, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&thirdPartyBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	if _, _, err := ds.Stream(context.Background(), StreamRequest{
		Model: "deepseek-chat", SessionAffinity: "sess-1", Messages: []Message{{Role: RoleUser, Parts: []ContentPart{{Type: "text", Text: "hi"}}}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if thirdPartyBody["prompt_cache_key"] != nil {
		t.Fatalf("unexpected prompt_cache_key for third-party openai-chat endpoint: %v", thirdPartyBody["prompt_cache_key"])
	}
}

func TestFetchModelsAllProvidersAndOverrides(t *testing.T) {
	// 1. OpenAI-compatible with /chat/completions suffix + context_length metadata + utility filtering.
	oaBase, err := newBaseHTTPClient("openrouter", config.LLMProviderConfig{
		Kind:    "openai-chat",
		BaseURL: "https://openrouter.ai/api/v1/chat/completions",
	}, "sk-or-secret", "", defaultOpenAIBaseURL)
	if err != nil {
		t.Fatal(err)
	}
	var oaPath, oaAuth string
	installMockHandler(oaBase, func(w http.ResponseWriter, r *http.Request) {
		oaPath = r.URL.Path
		oaAuth = r.Header.Get("Authorization")
		fmt.Fprint(w, `{"data":[
			{"id":"text-embedding-3-small"},
			{"id":"anthropic/claude-sonnet-4-6","name":"Claude Sonnet 4.6","context_length":200000,"top_provider":{"max_completion_tokens":16384}},
			{"id":"openai/gpt-5.2","context_length":400000}
		]}`)
	})
	oaModels, err := oaBase.fetchModels(context.Background())
	if err != nil {
		t.Fatalf("openai fetchModels: %v", err)
	}
	if oaPath != "/api/v1/models" || oaAuth != "Bearer sk-or-secret" {
		t.Fatalf("unexpected openai models request: path=%q auth=%q", oaPath, oaAuth)
	}
	if len(oaModels) != 2 || oaModels[0].ID != "anthropic/claude-sonnet-4-6" || oaModels[0].ContextWindow != 200000 || oaModels[0].MaxOutputTokens != 16384 {
		t.Fatalf("unexpected openai models: %+v", oaModels)
	}

	// 2. Anthropic /v1/models.
	antBase, err := newBaseHTTPClient("anthropic", config.LLMProviderConfig{Kind: "anthropic", BaseURL: "https://api.anthropic.com"}, "sk-ant", "", defaultAnthropicBaseURL)
	if err != nil {
		t.Fatal(err)
	}
	installMockHandler(antBase, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "sk-ant" || !strings.HasPrefix(r.URL.Path, "/v1/models") {
			t.Errorf("bad anthropic models req: %s %v", r.URL.Path, r.Header)
		}
		fmt.Fprint(w, `{"data":[{"id":"claude-opus-4-6","display_name":"Claude Opus 4.6"},{"id":"claude-sonnet-4-6","display_name":"Claude Sonnet 4.6"}]}`)
	})
	antModels, err := antBase.fetchModels(context.Background())
	if err != nil || len(antModels) != 2 || antModels[0].ID != "claude-opus-4-6" {
		t.Fatalf("anthropic fetchModels = (%+v, %v)", antModels, err)
	}

	// 3. Gemini /models with generateContent filtering and token limits.
	gemBase, err := newBaseHTTPClient("gemini", config.LLMProviderConfig{Kind: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta"}, "AIza-test", "", defaultGeminiBaseURL)
	if err != nil {
		t.Fatal(err)
	}
	installMockHandler(gemBase, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "AIza-test" {
			t.Errorf("missing x-goog-api-key")
		}
		fmt.Fprint(w, `{"models":[
			{"name":"models/text-embedding-004","supportedGenerationMethods":["embedContent"]},
			{"name":"models/gemini-2.5-pro","displayName":"Gemini 2.5 Pro","inputTokenLimit":1048576,"outputTokenLimit":65536,"supportedGenerationMethods":["generateContent"]}
		]}`)
	})
	gemModels, err := gemBase.fetchModels(context.Background())
	if err != nil || len(gemModels) != 1 || gemModels[0].ID != "gemini-2.5-pro" || gemModels[0].ContextWindow != 1048576 || gemModels[0].MaxOutputTokens != 65536 {
		t.Fatalf("gemini fetchModels = (%+v, %v)", gemModels, err)
	}

	// 4. Context window override precedence & CJK-aware token estimation.
	provCfg := config.LLMProviderConfig{
		ContextWindow:   300000,
		MaxOutputTokens: 24000,
		Models:          []config.ModelConfig{{ID: "custom-a", ContextWindow: 500000}},
	}
	mA := ResolveModelInfoWithOverrides("custom-a", provCfg, 250000, 12000)
	if mA.ContextWindow != 500000 || mA.MaxOutputTokens != 24000 {
		t.Fatalf("expected per-model > provider override, got %+v", mA)
	}
	mB := ResolveModelInfoWithOverrides("custom-b", config.LLMProviderConfig{}, 400000, 32000)
	if mB.ContextWindow != 400000 || mB.MaxOutputTokens != 32000 {
		t.Fatalf("expected global override, got %+v", mB)
	}
	cjk := "优化缓存命中率与上下文窗口配置以及自动压缩模式"
	if got := EstimateTokens(cjk); got < len([]rune(cjk)) {
		t.Fatalf("expected CJK token estimate >= rune count (%d), got %d", len([]rune(cjk)), got)
	}
}
