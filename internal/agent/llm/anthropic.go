package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"sunbook/internal/config"
)

const (
	defaultAnthropicBaseURL = "https://api.anthropic.com"
	anthropicAPIVersion     = "2023-06-01"
)

type AnthropicProvider struct {
	*baseHTTPClient
}

func NewAnthropicProvider(id string, cfg config.LLMProviderConfig, apiKey, proxyURL string) (*AnthropicProvider, error) {
	base, err := newBaseHTTPClient(id, cfg, apiKey, proxyURL, defaultAnthropicBaseURL)
	if err != nil {
		return nil, err
	}
	return &AnthropicProvider{baseHTTPClient: base}, nil
}

func (p *AnthropicProvider) ID() string   { return p.id }
func (p *AnthropicProvider) Kind() string { return "anthropic" }

func (p *AnthropicProvider) Capabilities() ProviderCapabilities {
	return ProviderCapabilities{
		SupportsPromptCache: true,
		SupportsThinking:    true,
		SupportsTools:       true,
		SupportsAffinity:    false,
	}
}

func (p *AnthropicProvider) Stream(ctx context.Context, req StreamRequest, onEvent func(StreamEvent)) (Usage, string, error) {
	if p.apiKey == "" {
		return Usage{}, "", &APIError{Provider: p.id, StatusCode: 401, Message: "missing Anthropic API key", Kind: ErrAuth}
	}
	req = ApplyCachePolicy("anthropic", req)
	modelInfo := ResolveModelInfo(req.Model, p.cfg)

	maxOut := req.MaxOutputTokens
	if maxOut <= 0 {
		maxOut = modelInfo.MaxOutputTokens
	}
	if maxOut <= 0 {
		maxOut = 8192
	}

	payload := map[string]any{
		"model":      req.Model,
		"max_tokens": maxOut,
		"stream":     true,
	}

	if sys := encodeAnthropicSystem(req.SystemSections); len(sys) > 0 {
		payload["system"] = sys
	}
	payload["messages"] = encodeAnthropicMessages(req.Messages)
	if len(req.Tools) > 0 {
		payload["tools"] = encodeAnthropicTools(req.Tools)
	}
	if budget := anthropicThinkingBudget(req.ReasoningEffort, maxOut, modelInfo.SupportsThinking); budget > 0 {
		payload["thinking"] = map[string]any{
			"type":          "enabled",
			"budget_tokens": budget,
		}
	} else if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Usage{}, "", err
	}

	endpoint := p.baseURL + "/v1/messages"
	if strings.HasSuffix(p.baseURL, "/v1") {
		endpoint = p.baseURL + "/messages"
	}

	resp, err := p.doWithRetry(ctx, func() (*http.Request, error) {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		httpReq.Header.Set("x-api-key", p.apiKey)
		httpReq.Header.Set("anthropic-version", anthropicAPIVersion)
		return httpReq, nil
	}, func(status int, raw []byte, hdr http.Header) *APIError {
		var env struct {
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		msg := string(raw)
		code := ""
		if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
			code = env.Error.Type
			msg = env.Error.Message
		}
		return classifyProviderError(p.id, status, code, msg, parseRetryAfter(hdr), p.secrets()...)
	})
	if err != nil {
		return Usage{}, "", err
	}
	defer resp.Body.Close()

	type activeBlock struct {
		kind      string
		id        string
		name      string
		args      strings.Builder
		thinking  strings.Builder
		signature string
		data      string
	}
	blocks := map[int]*activeBlock{}
	var usage Usage
	stopReason := "end_turn"
	sawMessageStop := false

	// finishBlock emits the terminal event for a completed content block.
	finishBlock := func(ab *activeBlock) {
		if onEvent == nil {
			return
		}
		switch ab.kind {
		case "tool_use":
			onEvent(toolCallDoneEvent(ab.id, ab.name, ab.args.String(), ""))
		case "thinking":
			if ab.thinking.Len() > 0 || ab.signature != "" {
				onEvent(StreamEvent{Kind: EventThinkingBlockDone, Block: &ContentPart{Type: "thinking", Text: ab.thinking.String(), Signature: ab.signature}})
			}
		case "redacted_thinking":
			if ab.data != "" {
				onEvent(StreamEvent{Kind: EventThinkingBlockDone, Block: &ContentPart{Type: "redacted_thinking", Data: ab.data}})
			}
		}
	}

	err = scanSSE(ctx, resp.Body, func(ev sseEvent) error {
		if ev.Data == "" || ev.Data == "[DONE]" {
			return nil
		}
		var base struct {
			Type  string `json:"type"`
			Index int    `json:"index"`
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error,omitempty"`
		}
		if err := json.Unmarshal([]byte(ev.Data), &base); err != nil {
			return nil
		}
		switch base.Type {
		case "error":
			if base.Error != nil {
				return classifyProviderError(p.id, 0, base.Error.Type, base.Error.Message, 0, p.secrets()...)
			}
		case "message_start":
			var ms struct {
				Message struct {
					Usage struct {
						InputTokens              int `json:"input_tokens"`
						OutputTokens             int `json:"output_tokens"`
						CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
						CacheReadInputTokens     int `json:"cache_read_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal([]byte(ev.Data), &ms) == nil {
				usage.InputTokens += ms.Message.Usage.InputTokens
				usage.OutputTokens += ms.Message.Usage.OutputTokens
				usage.CacheWriteTokens += ms.Message.Usage.CacheCreationInputTokens
				usage.CacheReadTokens += ms.Message.Usage.CacheReadInputTokens
			}
		case "content_block_start":
			var cbs struct {
				Index        int `json:"index"`
				ContentBlock struct {
					Type      string          `json:"type"`
					ID        string          `json:"id"`
					Name      string          `json:"name"`
					Input     json.RawMessage `json:"input"`
					Data      string          `json:"data"`
					Thinking  string          `json:"thinking"`
					Signature string          `json:"signature"`
				} `json:"content_block"`
			}
			if json.Unmarshal([]byte(ev.Data), &cbs) == nil {
				ab := &activeBlock{
					kind:      cbs.ContentBlock.Type,
					id:        cbs.ContentBlock.ID,
					name:      cbs.ContentBlock.Name,
					data:      cbs.ContentBlock.Data,
					signature: cbs.ContentBlock.Signature,
				}
				ab.thinking.WriteString(cbs.ContentBlock.Thinking)
				blocks[cbs.Index] = ab
				if ab.kind == "tool_use" && onEvent != nil {
					onEvent(StreamEvent{
						Kind:       EventToolCallStart,
						ToolCallID: ab.id,
						ToolName:   ab.name,
					})
				}
			}
		case "content_block_delta":
			var cbd struct {
				Index int `json:"index"`
				Delta struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					Signature   string `json:"signature"`
					PartialJSON string `json:"partial_json"`
				} `json:"delta"`
			}
			if json.Unmarshal([]byte(ev.Data), &cbd) == nil {
				ab := blocks[cbd.Index]
				switch cbd.Delta.Type {
				case "text_delta":
					if onEvent != nil && cbd.Delta.Text != "" {
						onEvent(StreamEvent{Kind: EventTextDelta, Text: cbd.Delta.Text})
					}
				case "thinking_delta":
					if ab != nil {
						ab.thinking.WriteString(cbd.Delta.Thinking)
					}
					if onEvent != nil && cbd.Delta.Thinking != "" {
						onEvent(StreamEvent{Kind: EventThinkingDelta, Text: cbd.Delta.Thinking})
					}
				case "signature_delta":
					if ab != nil {
						ab.signature += cbd.Delta.Signature
					}
					// Legacy: harness versions that predate EventThinkingBlockDone
					// accumulate this. Prefer the per-block event.
					if onEvent != nil && cbd.Delta.Signature != "" {
						onEvent(StreamEvent{Kind: EventThinkingDelta, Signature: cbd.Delta.Signature})
					}
				case "input_json_delta":
					if ab != nil {
						ab.args.WriteString(cbd.Delta.PartialJSON)
						if onEvent != nil && cbd.Delta.PartialJSON != "" {
							onEvent(StreamEvent{
								Kind:       EventToolCallDelta,
								ToolCallID: ab.id,
								ToolName:   ab.name,
								ArgsDelta:  cbd.Delta.PartialJSON,
							})
						}
					}
				}
			}
		case "content_block_stop":
			if ab := blocks[base.Index]; ab != nil {
				finishBlock(ab)
				delete(blocks, base.Index)
			}
		case "message_stop":
			sawMessageStop = true
			// Flush blocks the server never closed (in index order) rather
			// than silently dropping a tool_use.
			idxs := make([]int, 0, len(blocks))
			for i := range blocks {
				idxs = append(idxs, i)
			}
			sort.Ints(idxs)
			for _, i := range idxs {
				finishBlock(blocks[i])
				delete(blocks, i)
			}
		case "message_delta":
			var md struct {
				Delta struct {
					StopReason string `json:"stop_reason"`
				} `json:"delta"`
				Usage struct {
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal([]byte(ev.Data), &md) == nil {
				if md.Delta.StopReason != "" {
					stopReason = normalizeAnthropicStopReason(md.Delta.StopReason)
				}
				if md.Usage.OutputTokens > usage.OutputTokens {
					usage.OutputTokens = md.Usage.OutputTokens
				}
			}
		}
		return nil
	})
	if err != nil {
		return usage, stopReason, err
	}
	if !sawMessageStop {
		detail := "missing message_stop"
		if len(blocks) > 0 {
			detail += fmt.Sprintf(" (%d content block(s) left open)", len(blocks))
		}
		return usage, stopReason, newTruncatedError(p.id, detail)
	}
	usage.EstimatedCostNano = EstimateCostNano(usage, modelInfo)
	if onEvent != nil {
		uCopy := usage
		onEvent(StreamEvent{Kind: EventUsage, Usage: &uCopy})
		onEvent(StreamEvent{Kind: EventDone, StopReason: stopReason, Usage: &uCopy})
	}
	return usage, stopReason, nil
}

func encodeAnthropicSystem(sections []SystemSection) []map[string]any {
	var out []map[string]any
	for _, s := range sections {
		if strings.TrimSpace(s.Text) == "" {
			continue
		}
		blk := map[string]any{
			"type": "text",
			"text": s.Text,
		}
		if s.CachePoint {
			blk["cache_control"] = map[string]string{"type": "ephemeral"}
		}
		out = append(out, blk)
	}
	return out
}

func encodeAnthropicTools(tools []ToolSpec) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for i, t := range tools {
		schema := t.InputSchema
		if len(bytes.TrimSpace(schema)) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		entry := map[string]any{
			"name":         t.Name,
			"description":  t.Description,
			"input_schema": json.RawMessage(schema),
		}
		if i == len(tools)-1 {
			entry["cache_control"] = map[string]string{"type": "ephemeral"}
		}
		out = append(out, entry)
	}
	return out
}

func encodeAnthropicMessages(msgs []Message) []map[string]any {
	var out []map[string]any
	appendRole := func(role string, blocks []map[string]any) {
		if len(blocks) == 0 {
			return
		}
		// Anthropic requires strictly alternating user/assistant turns; merge adjacent same-role blocks.
		if n := len(out); n > 0 && out[n-1]["role"] == role {
			prev := out[n-1]["content"].([]map[string]any)
			out[n-1]["content"] = append(prev, blocks...)
			return
		}
		out = append(out, map[string]any{
			"role":    role,
			"content": blocks,
		})
	}
	for _, m := range msgs {
		var role string
		switch m.Role {
		case RoleAssistant:
			role = "assistant"
		case RoleUser, RoleTool:
			role = "user"
		default:
			continue
		}
		var blocks []map[string]any
		for _, p := range m.Parts {
			var blk map[string]any
			switch p.Type {
			case "text":
				if p.Text == "" {
					continue
				}
				blk = map[string]any{"type": "text", "text": p.Text}
			case "thinking":
				if p.Text == "" || p.Signature == "" {
					continue
				}
				blk = map[string]any{
					"type":      "thinking",
					"thinking":  p.Text,
					"signature": p.Signature,
				}
			case "redacted_thinking":
				if p.Data == "" {
					continue
				}
				blk = map[string]any{"type": "redacted_thinking", "data": p.Data}
			case "tool_use":
				in := p.Input
				if len(bytes.TrimSpace(in)) == 0 {
					in = json.RawMessage(`{}`)
				}
				blk = map[string]any{
					"type":  "tool_use",
					"id":    p.ToolCallID,
					"name":  p.ToolName,
					"input": json.RawMessage(in),
				}
			case "tool_result":
				blk = map[string]any{
					"type":        "tool_result",
					"tool_use_id": p.ToolCallID,
					"content":     p.Text,
				}
				if p.IsError {
					blk["is_error"] = true
				}
			}
			if blk != nil {
				if p.CachePoint && p.Type != "thinking" && p.Type != "redacted_thinking" {
					blk["cache_control"] = map[string]string{"type": "ephemeral"}
				}
				blocks = append(blocks, blk)
			}
		}
		appendRole(role, blocks)
	}
	return out
}

func anthropicThinkingBudget(effort string, maxOut int, supported bool) int {
	if !supported || effort == "" {
		return 0
	}
	var want int
	switch strings.ToLower(effort) {
	case "low":
		want = 2048
	case "medium":
		want = 4096
	case "high":
		want = 8192
	case "max":
		want = 16384
	default:
		return 0
	}
	if maxOut <= 1024 {
		return 0
	}
	if want >= maxOut {
		want = maxOut - 1024
	}
	if want < 1024 {
		return 0
	}
	return want
}

func normalizeAnthropicStopReason(r string) string {
	switch r {
	case "tool_use":
		return "tool_use"
	case "max_tokens":
		return "max_tokens"
	case "end_turn", "stop_sequence":
		return "end_turn"
	default:
		return fmt.Sprintf("%s", r)
	}
}
