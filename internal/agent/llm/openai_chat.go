package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"sunbook/internal/config"
)

const defaultOpenAIBaseURL = "https://api.openai.com/v1"

type OpenAIChatProvider struct {
	*baseHTTPClient
}

func NewOpenAIChatProvider(id string, cfg config.LLMProviderConfig, apiKey, proxyURL string) (*OpenAIChatProvider, error) {
	base, err := newBaseHTTPClient(id, cfg, apiKey, proxyURL, defaultOpenAIBaseURL)
	if err != nil {
		return nil, err
	}
	return &OpenAIChatProvider{baseHTTPClient: base}, nil
}

func (p *OpenAIChatProvider) ID() string   { return p.id }
func (p *OpenAIChatProvider) Kind() string { return "openai-chat" }

func (p *OpenAIChatProvider) Capabilities() ProviderCapabilities {
	return ProviderCapabilities{
		SupportsPromptCache: true,
		SupportsThinking:    true,
		SupportsTools:       true,
		SupportsAffinity:    isOfficialOpenAIEndpoint(p.baseURL),
	}
}

func isOfficialOpenAIEndpoint(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.openai.com" || strings.HasSuffix(host, ".openai.com")
}

func (p *OpenAIChatProvider) Stream(ctx context.Context, req StreamRequest, onEvent func(StreamEvent)) (Usage, string, error) {
	req = ApplyCachePolicy("openai-chat", req)
	modelInfo := ResolveModelInfo(req.Model, p.cfg)

	maxOut := req.MaxOutputTokens
	if maxOut <= 0 {
		maxOut = modelInfo.MaxOutputTokens
	}
	if maxOut <= 0 {
		maxOut = 8192
	}

	payload := map[string]any{
		"model":          req.Model,
		"messages":       encodeOpenAIChatMessages(req.SystemSections, req.Messages),
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	reasoningModel := isOpenAIReasoningModel(req.Model)
	if reasoningModel {
		// o-series / gpt-5 reject max_tokens and non-default temperature.
		payload["max_completion_tokens"] = maxOut
	} else {
		payload["max_tokens"] = maxOut
		if req.Temperature != nil {
			payload["temperature"] = *req.Temperature
		}
	}
	if len(req.Tools) > 0 {
		payload["tools"] = encodeOpenAIChatTools(req.Tools)
	}
	if req.SessionAffinity != "" && isOfficialOpenAIEndpoint(p.baseURL) {
		payload["prompt_cache_key"] = req.SessionAffinity
	}
	if req.ReasoningEffort != "" && modelInfo.SupportsThinking {
		effort := strings.ToLower(req.ReasoningEffort)
		if effort == "max" {
			effort = "high"
		}
		payload["reasoning_effort"] = effort
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Usage{}, "", err
	}

	endpoint := p.baseURL + "/chat/completions"
	if strings.HasSuffix(p.baseURL, "/chat/completions") {
		endpoint = p.baseURL
	}

	resp, err := p.doWithRetry(ctx, func() (*http.Request, error) {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		if p.apiKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
		}
		return httpReq, nil
	}, func(status int, raw []byte, hdr http.Header) *APIError {
		return parseOpenAIError(p.id, status, raw, hdr, p.secrets()...)
	})
	if err != nil {
		return Usage{}, "", err
	}
	defer resp.Body.Close()

	type pendingTool struct {
		index   int
		id      string
		name    string
		started bool
		args    strings.Builder
	}
	toolMap := map[int]*pendingTool{}
	var usage Usage
	stopReason := "end_turn"
	sawTerminal := false // [DONE] or a finish_reason
	var thinkSplit thinkTagSplitter

	emitText := func(delta string) {
		if onEvent == nil || delta == "" {
			return
		}
		think, text := thinkSplit.Push(delta)
		if think != "" {
			onEvent(StreamEvent{Kind: EventThinkingDelta, Text: think})
		}
		if text != "" {
			onEvent(StreamEvent{Kind: EventTextDelta, Text: text})
		}
	}

	err = scanSSE(ctx, resp.Body, func(ev sseEvent) error {
		data := strings.TrimSpace(ev.Data)
		if data == "[DONE]" {
			sawTerminal = true
			return nil
		}
		if data == "" {
			return nil
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens        int `json:"prompt_tokens"`
				CompletionTokens    int `json:"completion_tokens"`
				PromptTokensDetails *struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
				CompletionTokensDetails *struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"completion_tokens_details"`
			} `json:"usage"`
			Error *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return nil
		}
		if chunk.Error != nil && chunk.Error.Message != "" {
			return classifyProviderError(p.id, 0, chunk.Error.Code, chunk.Error.Message, 0, p.secrets()...)
		}
		if chunk.Usage != nil {
			cached := 0
			if chunk.Usage.PromptTokensDetails != nil {
				cached = chunk.Usage.PromptTokensDetails.CachedTokens
			}
			usage.CacheReadTokens = cached
			usage.InputTokens = max(0, chunk.Usage.PromptTokens-cached)
			usage.OutputTokens = chunk.Usage.CompletionTokens
			if chunk.Usage.CompletionTokensDetails != nil {
				usage.ReasoningTokens = chunk.Usage.CompletionTokensDetails.ReasoningTokens
			}
		}
		for _, ch := range chunk.Choices {
			if rc := ch.Delta.ReasoningContent; rc != "" && onEvent != nil {
				onEvent(StreamEvent{Kind: EventThinkingDelta, Text: rc})
			} else if r := ch.Delta.Reasoning; r != "" && onEvent != nil {
				onEvent(StreamEvent{Kind: EventThinkingDelta, Text: r})
			}
			if ch.Delta.Content != "" {
				emitText(ch.Delta.Content)
			}
			for _, tc := range ch.Delta.ToolCalls {
				pt := toolMap[tc.Index]
				if pt == nil {
					pt = &pendingTool{index: tc.Index}
					toolMap[tc.Index] = pt
				}
				if tc.ID != "" {
					pt.id = tc.ID
				}
				if tc.Function.Name != "" {
					pt.name = tc.Function.Name
				}
				if !pt.started && pt.name != "" {
					if pt.id == "" {
						pt.id = "call_" + pt.name
					}
					pt.started = true
					if onEvent != nil {
						onEvent(StreamEvent{
							Kind:       EventToolCallStart,
							ToolCallID: pt.id,
							ToolName:   pt.name,
						})
					}
				}
				if tc.Function.Arguments != "" {
					pt.args.WriteString(tc.Function.Arguments)
					if pt.started && onEvent != nil {
						onEvent(StreamEvent{
							Kind:       EventToolCallDelta,
							ToolCallID: pt.id,
							ToolName:   pt.name,
							ArgsDelta:  tc.Function.Arguments,
						})
					}
				}
			}
			if ch.FinishReason != "" {
				sawTerminal = true
				stopReason = normalizeOpenAIStopReason(ch.FinishReason)
			}
		}
		return nil
	})
	if err != nil {
		return usage, stopReason, err
	}
	if !sawTerminal {
		return usage, stopReason, newTruncatedError(p.id, "missing finish_reason / [DONE]")
	}

	if think, text := thinkSplit.Flush(); onEvent != nil {
		if think != "" {
			onEvent(StreamEvent{Kind: EventThinkingDelta, Text: think})
		}
		if text != "" {
			onEvent(StreamEvent{Kind: EventTextDelta, Text: text})
		}
	}

	if len(toolMap) > 0 && onEvent != nil {
		indices := make([]int, 0, len(toolMap))
		for idx := range toolMap {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			pt := toolMap[idx]
			if pt.name == "" {
				continue
			}
			if !pt.started {
				if pt.id == "" {
					pt.id = "call_" + pt.name
				}
				onEvent(StreamEvent{Kind: EventToolCallStart, ToolCallID: pt.id, ToolName: pt.name})
			}
			onEvent(toolCallDoneEvent(pt.id, pt.name, pt.args.String(), ""))
		}
		if stopReason == "end_turn" {
			stopReason = "tool_use"
		}
	}

	usage.EstimatedCostNano = EstimateCostNano(usage, modelInfo)
	if onEvent != nil {
		uCopy := usage
		onEvent(StreamEvent{Kind: EventUsage, Usage: &uCopy})
		onEvent(StreamEvent{Kind: EventDone, StopReason: stopReason, Usage: &uCopy})
	}
	return usage, stopReason, nil
}

func encodeOpenAIChatMessages(sections []SystemSection, msgs []Message) []map[string]any {
	var out []map[string]any
	var sysParts []string
	for _, s := range sections {
		if strings.TrimSpace(s.Text) != "" {
			sysParts = append(sysParts, s.Text)
		}
	}
	if len(sysParts) > 0 {
		out = append(out, map[string]any{
			"role":    "system",
			"content": strings.Join(sysParts, "\n\n"),
		})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleUser:
			var sb strings.Builder
			for _, p := range m.Parts {
				if p.Type == "text" && p.Text != "" {
					if sb.Len() > 0 {
						sb.WriteString("\n")
					}
					sb.WriteString(p.Text)
				}
			}
			if sb.Len() > 0 {
				out = append(out, map[string]any{"role": "user", "content": sb.String()})
			}
		case RoleAssistant:
			var textBuf strings.Builder
			var toolCalls []map[string]any
			for _, p := range m.Parts {
				switch p.Type {
				case "text":
					textBuf.WriteString(p.Text)
				case "tool_use":
					args := strings.TrimSpace(string(p.Input))
					if args == "" {
						args = "{}"
					}
					toolCalls = append(toolCalls, map[string]any{
						"id":   p.ToolCallID,
						"type": "function",
						"function": map[string]any{
							"name":      p.ToolName,
							"arguments": args,
						},
					})
				}
			}
			if textBuf.Len() == 0 && len(toolCalls) == 0 {
				continue
			}
			entry := map[string]any{"role": "assistant"}
			if textBuf.Len() > 0 {
				entry["content"] = textBuf.String()
			} else {
				entry["content"] = nil
			}
			if len(toolCalls) > 0 {
				entry["tool_calls"] = toolCalls
			}
			out = append(out, entry)
		case RoleTool:
			for _, p := range m.Parts {
				if p.Type != "tool_result" {
					continue
				}
				out = append(out, map[string]any{
					"role":         "tool",
					"tool_call_id": p.ToolCallID,
					"content":      p.Text,
				})
			}
		}
	}
	return out
}

func encodeOpenAIChatTools(tools []ToolSpec) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		schema := t.InputSchema
		if len(bytes.TrimSpace(schema)) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"parameters":  json.RawMessage(schema),
			},
		})
	}
	return out
}

func parseOpenAIError(provider string, status int, raw []byte, hdr http.Header, secrets ...string) *APIError {
	var env struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	msg := string(raw)
	code := ""
	if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
		msg = env.Error.Message
		if s, ok := env.Error.Code.(string); ok && s != "" {
			code = s
		} else {
			code = env.Error.Type
		}
	}
	return classifyProviderError(provider, status, code, msg, parseRetryAfter(hdr), secrets...)
}

// isOpenAIReasoningModel reports o-series and gpt-5 family models, which take
// max_completion_tokens instead of max_tokens.
func isOpenAIReasoningModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	if strings.HasPrefix(m, "gpt-5") {
		return true
	}
	if len(m) >= 2 && m[0] == 'o' && m[1] >= '1' && m[1] <= '9' {
		return true
	}
	return false
}

func normalizeOpenAIStopReason(r string) string {
	switch r {
	case "tool_calls", "function_call":
		return "tool_use"
	case "length":
		return "max_tokens"
	default:
		return "end_turn"
	}
}

// thinkTagSplitter separates inline <think>...</think> reasoning emitted by
// open-weight reasoning models (e.g. DeepSeek-R1, Qwen3) across streaming chunks.
type thinkTagSplitter struct {
	inThink bool
	pending string
}

func (s *thinkTagSplitter) Push(chunk string) (think, text string) {
	buf := s.pending + chunk
	s.pending = ""
	var tBuf, oBuf strings.Builder
	for len(buf) > 0 {
		if !s.inThink {
			idx := strings.Index(buf, "<think>")
			if idx >= 0 {
				oBuf.WriteString(buf[:idx])
				buf = buf[idx+len("<think>"):]
				s.inThink = true
				continue
			}
			if cut := partialSuffixPrefix(buf, "<think>"); cut > 0 {
				oBuf.WriteString(buf[:len(buf)-cut])
				s.pending = buf[len(buf)-cut:]
				break
			}
			oBuf.WriteString(buf)
			break
		}
		idx := strings.Index(buf, "</think>")
		if idx >= 0 {
			tBuf.WriteString(buf[:idx])
			buf = buf[idx+len("</think>"):]
			s.inThink = false
			continue
		}
		if cut := partialSuffixPrefix(buf, "</think>"); cut > 0 {
			tBuf.WriteString(buf[:len(buf)-cut])
			s.pending = buf[len(buf)-cut:]
			break
		}
		tBuf.WriteString(buf)
		break
	}
	return tBuf.String(), oBuf.String()
}

func (s *thinkTagSplitter) Flush() (think, text string) {
	if s.pending == "" {
		return "", ""
	}
	p := s.pending
	s.pending = ""
	if s.inThink {
		return p, ""
	}
	return "", p
}

func partialSuffixPrefix(s, tag string) int {
	maxN := min(len(s), len(tag)-1)
	for n := maxN; n >= 1; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}
