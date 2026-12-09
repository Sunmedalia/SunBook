package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"sunbook/internal/config"
)

type OpenAIResponsesProvider struct {
	*baseHTTPClient
}

func NewOpenAIResponsesProvider(id string, cfg config.LLMProviderConfig, apiKey, proxyURL string) (*OpenAIResponsesProvider, error) {
	base, err := newBaseHTTPClient(id, cfg, apiKey, proxyURL, defaultOpenAIBaseURL)
	if err != nil {
		return nil, err
	}
	return &OpenAIResponsesProvider{baseHTTPClient: base}, nil
}

func (p *OpenAIResponsesProvider) ID() string   { return p.id }
func (p *OpenAIResponsesProvider) Kind() string { return "openai-responses" }

func (p *OpenAIResponsesProvider) Capabilities() ProviderCapabilities {
	return ProviderCapabilities{
		SupportsPromptCache: true,
		SupportsThinking:    true,
		SupportsTools:       true,
		SupportsAffinity:    true,
	}
}

func (p *OpenAIResponsesProvider) Stream(ctx context.Context, req StreamRequest, onEvent func(StreamEvent)) (Usage, string, error) {
	req = ApplyCachePolicy("openai-responses", req)
	modelInfo := ResolveModelInfo(req.Model, p.cfg)

	maxOut := req.MaxOutputTokens
	if maxOut <= 0 {
		maxOut = modelInfo.MaxOutputTokens
	}
	if maxOut <= 0 {
		maxOut = 8192
	}

	var sysParts []string
	for _, s := range req.SystemSections {
		if strings.TrimSpace(s.Text) != "" {
			sysParts = append(sysParts, s.Text)
		}
	}

	payload := map[string]any{
		"model":             req.Model,
		"input":             encodeOpenAIResponsesInput(req.Messages),
		"stream":            true,
		"max_output_tokens": maxOut,
		"store":             false,
	}
	if len(sysParts) > 0 {
		payload["instructions"] = strings.Join(sysParts, "\n\n")
	}
	if len(req.Tools) > 0 {
		payload["tools"] = encodeOpenAIResponsesTools(req.Tools)
	}
	if req.SessionAffinity != "" {
		payload["prompt_cache_key"] = req.SessionAffinity
	}
	if req.ReasoningEffort != "" && modelInfo.SupportsThinking {
		effort := req.ReasoningEffort
		if effort == "max" {
			effort = "high"
		}
		payload["reasoning"] = map[string]any{
			"effort":  effort,
			"summary": "auto",
		}
	} else if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Usage{}, "", err
	}

	endpoint := p.baseURL + "/responses"
	if strings.HasSuffix(p.baseURL, "/responses") {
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

	type fnItem struct {
		callID  string
		name    string
		args    strings.Builder
		emitted bool
	}
	byItemID := map[string]*fnItem{}
	var itemOrder []*fnItem
	var usage Usage
	stopReason := "end_turn"
	hasToolCalls := false
	sawTerminal := false

	err = scanSSE(ctx, resp.Body, func(ev sseEvent) error {
		data := strings.TrimSpace(ev.Data)
		if data == "" || data == "[DONE]" {
			return nil
		}
		var header struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(data), &header) != nil {
			return nil
		}
		switch header.Type {
		case "response.output_text.delta":
			var d struct {
				Delta string `json:"delta"`
			}
			if json.Unmarshal([]byte(data), &d) == nil && d.Delta != "" && onEvent != nil {
				onEvent(StreamEvent{Kind: EventTextDelta, Text: d.Delta})
			}
		case "response.reasoning_summary_text.delta", "response.reasoning.delta":
			var d struct {
				Delta string `json:"delta"`
			}
			if json.Unmarshal([]byte(data), &d) == nil && d.Delta != "" && onEvent != nil {
				onEvent(StreamEvent{Kind: EventThinkingDelta, Text: d.Delta})
			}
		case "response.output_item.added":
			var added struct {
				Item struct {
					ID     string `json:"id"`
					Type   string `json:"type"`
					CallID string `json:"call_id"`
					Name   string `json:"name"`
				} `json:"item"`
			}
			if json.Unmarshal([]byte(data), &added) == nil && added.Item.Type == "function_call" {
				hasToolCalls = true
				callID := added.Item.CallID
				if callID == "" {
					callID = added.Item.ID
				}
				it := &fnItem{callID: callID, name: added.Item.Name}
				byItemID[added.Item.ID] = it
				itemOrder = append(itemOrder, it)
				if onEvent != nil {
					onEvent(StreamEvent{
						Kind:       EventToolCallStart,
						ToolCallID: it.callID,
						ToolName:   it.name,
					})
				}
			}
		case "response.function_call_arguments.delta":
			var d struct {
				ItemID string `json:"item_id"`
				Delta  string `json:"delta"`
			}
			if json.Unmarshal([]byte(data), &d) == nil {
				if it := byItemID[d.ItemID]; it != nil {
					it.args.WriteString(d.Delta)
					if onEvent != nil && d.Delta != "" {
						onEvent(StreamEvent{
							Kind:       EventToolCallDelta,
							ToolCallID: it.callID,
							ToolName:   it.name,
							ArgsDelta:  d.Delta,
						})
					}
				}
			}
		case "response.function_call_arguments.done":
			var d struct {
				ItemID    string `json:"item_id"`
				Arguments string `json:"arguments"`
			}
			if json.Unmarshal([]byte(data), &d) == nil {
				if it := byItemID[d.ItemID]; it != nil && !it.emitted {
					it.emitted = true
					rawArgs := strings.TrimSpace(d.Arguments)
					if rawArgs == "" {
						rawArgs = it.args.String()
					}
					if onEvent != nil {
						onEvent(toolCallDoneEvent(it.callID, it.name, rawArgs, ""))
					}
				}
			}
		case "response.output_item.done":
			var d struct {
				Item struct {
					ID        string `json:"id"`
					Type      string `json:"type"`
					CallID    string `json:"call_id"`
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"item"`
			}
			if json.Unmarshal([]byte(data), &d) == nil && d.Item.Type == "function_call" {
				it := byItemID[d.Item.ID]
				if it == nil {
					callID := d.Item.CallID
					if callID == "" {
						callID = d.Item.ID
					}
					it = &fnItem{callID: callID, name: d.Item.Name}
					byItemID[d.Item.ID] = it
					itemOrder = append(itemOrder, it)
					hasToolCalls = true
					if onEvent != nil {
						onEvent(StreamEvent{Kind: EventToolCallStart, ToolCallID: it.callID, ToolName: it.name})
					}
				}
				if !it.emitted {
					it.emitted = true
					rawArgs := strings.TrimSpace(d.Item.Arguments)
					if rawArgs == "" {
						rawArgs = it.args.String()
					}
					if onEvent != nil {
						onEvent(toolCallDoneEvent(it.callID, it.name, rawArgs, ""))
					}
				}
			}
		case "response.completed", "response.incomplete":
			sawTerminal = true
			var comp struct {
				Response struct {
					Status            string `json:"status"`
					IncompleteDetails *struct {
						Reason string `json:"reason"`
					} `json:"incomplete_details"`
					Usage *struct {
						InputTokens        int `json:"input_tokens"`
						OutputTokens       int `json:"output_tokens"`
						InputTokensDetails *struct {
							CachedTokens int `json:"cached_tokens"`
						} `json:"input_tokens_details"`
						OutputTokensDetails *struct {
							ReasoningTokens int `json:"reasoning_tokens"`
						} `json:"output_tokens_details"`
					} `json:"usage"`
				} `json:"response"`
			}
			if json.Unmarshal([]byte(data), &comp) == nil {
				if comp.Response.Usage != nil {
					cached := 0
					if comp.Response.Usage.InputTokensDetails != nil {
						cached = comp.Response.Usage.InputTokensDetails.CachedTokens
					}
					usage.CacheReadTokens = cached
					usage.InputTokens = max(0, comp.Response.Usage.InputTokens-cached)
					usage.OutputTokens = comp.Response.Usage.OutputTokens
					if comp.Response.Usage.OutputTokensDetails != nil {
						usage.ReasoningTokens = comp.Response.Usage.OutputTokensDetails.ReasoningTokens
					}
				}
				if comp.Response.IncompleteDetails != nil && comp.Response.IncompleteDetails.Reason == "max_output_tokens" {
					stopReason = "max_tokens"
				}
			}
		case "response.failed", "error":
			var fe struct {
				Response *struct {
					Error *struct {
						Code    string `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				} `json:"response"`
				Error *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal([]byte(data), &fe) == nil {
				if fe.Response != nil && fe.Response.Error != nil {
					return classifyProviderError(p.id, 0, fe.Response.Error.Code, fe.Response.Error.Message, 0, p.secrets()...)
				}
				if fe.Error != nil {
					return classifyProviderError(p.id, 0, fe.Error.Code, fe.Error.Message, 0, p.secrets()...)
				}
			}
		}
		return nil
	})
	if err != nil {
		return usage, stopReason, err
	}
	if !sawTerminal {
		return usage, stopReason, newTruncatedError(p.id, "missing response.completed / response.incomplete")
	}
	// Flush function calls whose arguments never got a done event.
	for _, it := range itemOrder {
		if !it.emitted && onEvent != nil {
			it.emitted = true
			onEvent(toolCallDoneEvent(it.callID, it.name, it.args.String(), ""))
		}
	}
	if hasToolCalls && stopReason == "end_turn" {
		stopReason = "tool_use"
	}
	usage.EstimatedCostNano = EstimateCostNano(usage, modelInfo)
	if onEvent != nil {
		uCopy := usage
		onEvent(StreamEvent{Kind: EventUsage, Usage: &uCopy})
		onEvent(StreamEvent{Kind: EventDone, StopReason: stopReason, Usage: &uCopy})
	}
	return usage, stopReason, nil
}

func encodeOpenAIResponsesInput(msgs []Message) []map[string]any {
	var items []map[string]any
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
				items = append(items, map[string]any{
					"type":    "message",
					"role":    "user",
					"content": sb.String(),
				})
			}
		case RoleAssistant:
			var sb strings.Builder
			for _, p := range m.Parts {
				switch p.Type {
				case "text":
					sb.WriteString(p.Text)
				case "tool_use":
					if sb.Len() > 0 {
						items = append(items, map[string]any{
							"type":    "message",
							"role":    "assistant",
							"content": sb.String(),
						})
						sb.Reset()
					}
					args := strings.TrimSpace(string(p.Input))
					if args == "" {
						args = "{}"
					}
					items = append(items, map[string]any{
						"type":      "function_call",
						"call_id":   p.ToolCallID,
						"name":      p.ToolName,
						"arguments": args,
					})
				}
			}
			if sb.Len() > 0 {
				items = append(items, map[string]any{
					"type":    "message",
					"role":    "assistant",
					"content": sb.String(),
				})
			}
		case RoleTool:
			for _, p := range m.Parts {
				if p.Type != "tool_result" {
					continue
				}
				items = append(items, map[string]any{
					"type":    "function_call_output",
					"call_id": p.ToolCallID,
					"output":  p.Text,
				})
			}
		}
	}
	return items
}

func encodeOpenAIResponsesTools(tools []ToolSpec) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		schema := t.InputSchema
		if len(bytes.TrimSpace(schema)) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, map[string]any{
			"type":        "function",
			"name":        t.Name,
			"description": t.Description,
			"parameters":  json.RawMessage(schema),
		})
	}
	return out
}
