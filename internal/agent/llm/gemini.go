package llm

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"sunbook/internal/config"
)

const defaultGeminiBaseURL = "https://generativelanguage.googleapis.com/v1beta"

type GeminiProvider struct {
	*baseHTTPClient
}

func NewGeminiProvider(id string, cfg config.LLMProviderConfig, apiKey, proxyURL string) (*GeminiProvider, error) {
	base, err := newBaseHTTPClient(id, cfg, apiKey, proxyURL, defaultGeminiBaseURL)
	if err != nil {
		return nil, err
	}
	return &GeminiProvider{baseHTTPClient: base}, nil
}

func (p *GeminiProvider) ID() string   { return p.id }
func (p *GeminiProvider) Kind() string { return "gemini" }

func (p *GeminiProvider) Capabilities() ProviderCapabilities {
	return ProviderCapabilities{
		SupportsPromptCache: false,
		SupportsThinking:    true,
		SupportsTools:       true,
		SupportsAffinity:    false,
	}
}

func (p *GeminiProvider) Stream(ctx context.Context, req StreamRequest, onEvent func(StreamEvent)) (Usage, string, error) {
	if p.apiKey == "" {
		return Usage{}, "", &APIError{Provider: p.id, StatusCode: 401, Message: "missing Gemini API key", Kind: ErrAuth}
	}
	req = ApplyCachePolicy("gemini", req)
	modelInfo := ResolveModelInfo(req.Model, p.cfg)

	maxOut := req.MaxOutputTokens
	if maxOut <= 0 {
		maxOut = modelInfo.MaxOutputTokens
	}
	if maxOut <= 0 {
		maxOut = 8192
	}

	genCfg := map[string]any{
		"maxOutputTokens": maxOut,
	}
	if req.Temperature != nil {
		genCfg["temperature"] = *req.Temperature
	}
	if budget := geminiThinkingBudget(req.ReasoningEffort, modelInfo.SupportsThinking); budget > 0 {
		genCfg["thinkingConfig"] = map[string]any{
			"thinkingBudget":  budget,
			"includeThoughts": true,
		}
	}

	payload := map[string]any{
		"contents":         encodeGeminiContents(req.Messages),
		"generationConfig": genCfg,
	}
	var sysParts []map[string]any
	for _, s := range req.SystemSections {
		if strings.TrimSpace(s.Text) != "" {
			sysParts = append(sysParts, map[string]any{"text": s.Text})
		}
	}
	if len(sysParts) > 0 {
		payload["systemInstruction"] = map[string]any{"parts": sysParts}
	}
	if len(req.Tools) > 0 {
		payload["tools"] = []map[string]any{
			{"functionDeclarations": encodeGeminiTools(req.Tools)},
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Usage{}, "", err
	}

	modelPath := strings.TrimPrefix(strings.TrimSpace(req.Model), "models/")
	endpoint := fmt.Sprintf("%s/models/%s:streamGenerateContent?alt=sse", p.baseURL, url.PathEscape(modelPath))

	resp, err := p.doWithRetry(ctx, func() (*http.Request, error) {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		// Pass API key via header rather than URL query so it never appears in logs/proxies.
		httpReq.Header.Set("x-goog-api-key", p.apiKey)
		return httpReq, nil
	}, func(status int, raw []byte, hdr http.Header) *APIError {
		var env struct {
			Error struct {
				Code    int    `json:"code"`
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"error"`
		}
		msg := string(raw)
		code := ""
		if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
			msg = env.Error.Message
			code = env.Error.Status
		}
		return classifyProviderError(p.id, status, code, msg, parseRetryAfter(hdr), p.secrets()...)
	})
	if err != nil {
		return Usage{}, "", err
	}
	defer resp.Body.Close()

	var usage Usage
	stopReason := "end_turn"
	callSeq := 0
	callPrefix := newGeminiCallPrefix()
	hasToolCalls := false
	sawFinish := false

	err = scanSSE(ctx, resp.Body, func(ev sseEvent) error {
		data := strings.TrimSpace(ev.Data)
		if data == "" || data == "[DONE]" {
			return nil
		}
		var chunk struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text             string `json:"text"`
						Thought          bool   `json:"thought"`
						ThoughtSignature string `json:"thoughtSignature"`
						FunctionCall     *struct {
							ID   string          `json:"id"`
							Name string          `json:"name"`
							Args json.RawMessage `json:"args"`
						} `json:"functionCall"`
					} `json:"parts"`
				} `json:"content"`
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
			UsageMetadata *struct {
				PromptTokenCount        int `json:"promptTokenCount"`
				CandidatesTokenCount    int `json:"candidatesTokenCount"`
				CachedContentTokenCount int `json:"cachedContentTokenCount"`
				ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
			} `json:"usageMetadata"`
			Error *struct {
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			return nil
		}
		if chunk.Error != nil && chunk.Error.Message != "" {
			return classifyProviderError(p.id, 0, chunk.Error.Status, chunk.Error.Message, 0, p.secrets()...)
		}
		if chunk.UsageMetadata != nil {
			cached := chunk.UsageMetadata.CachedContentTokenCount
			usage.CacheReadTokens = cached
			usage.InputTokens = max(0, chunk.UsageMetadata.PromptTokenCount-cached)
			// Thinking tokens are billed as output but reported separately.
			usage.OutputTokens = chunk.UsageMetadata.CandidatesTokenCount + chunk.UsageMetadata.ThoughtsTokenCount
			usage.ReasoningTokens = chunk.UsageMetadata.ThoughtsTokenCount
		}
		for _, cand := range chunk.Candidates {
			for _, part := range cand.Content.Parts {
				if part.FunctionCall != nil {
					hasToolCalls = true
					callSeq++
					callID := part.FunctionCall.ID
					if callID == "" {
						// Unique across Stream calls so history never holds duplicate IDs.
						callID = fmt.Sprintf("%s_%d", callPrefix, callSeq)
					}
					if onEvent != nil {
						// The thoughtSignature belongs to this functionCall part and
						// must be replayed on it (see encodeGeminiContents).
						onEvent(StreamEvent{Kind: EventToolCallStart, ToolCallID: callID, ToolName: part.FunctionCall.Name, Signature: part.ThoughtSignature})
						onEvent(toolCallDoneEvent(callID, part.FunctionCall.Name, string(part.FunctionCall.Args), part.ThoughtSignature))
					}
					continue
				}
				if part.Thought {
					// Thought summaries are display-only; their signatures are not
					// replayed (never merged into a combined thinking signature).
					if onEvent != nil && part.Text != "" {
						onEvent(StreamEvent{Kind: EventThinkingDelta, Text: part.Text})
					}
					continue
				}
				if part.Text != "" && onEvent != nil {
					onEvent(StreamEvent{Kind: EventTextDelta, Text: part.Text})
				}
			}
			if cand.FinishReason != "" {
				sawFinish = true
			}
			switch cand.FinishReason {
			case "MAX_TOKENS":
				stopReason = "max_tokens"
			case "SAFETY", "RECITATION":
				stopReason = "refusal"
			}
		}
		return nil
	})
	if err != nil {
		return usage, stopReason, err
	}
	if !sawFinish {
		return usage, stopReason, newTruncatedError(p.id, "missing finishReason")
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

func encodeGeminiContents(msgs []Message) []map[string]any {
	var out []map[string]any
	appendTurn := func(role string, parts []map[string]any) {
		if len(parts) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1]["role"] == role {
			prev := out[n-1]["parts"].([]map[string]any)
			out[n-1]["parts"] = append(prev, parts...)
			return
		}
		out = append(out, map[string]any{
			"role":  role,
			"parts": parts,
		})
	}
	for _, m := range msgs {
		var role string
		switch m.Role {
		case RoleAssistant:
			role = "model"
		case RoleUser, RoleTool:
			role = "user"
		default:
			continue
		}
		var parts []map[string]any
		for _, p := range m.Parts {
			switch p.Type {
			case "text":
				if p.Text != "" {
					parts = append(parts, map[string]any{"text": p.Text})
				}
			case "thinking", "redacted_thinking":
				// Thought summaries are not replayed: Gemini validates only the
				// thoughtSignature attached to the original functionCall part.
				continue
			case "tool_use":
				var args any
				if len(bytes.TrimSpace(p.Input)) > 0 {
					_ = json.Unmarshal(p.Input, &args)
				}
				if args == nil {
					args = map[string]any{}
				}
				fc := map[string]any{
					"name": p.ToolName,
					"args": args,
				}
				if p.ToolCallID != "" {
					fc["id"] = p.ToolCallID
				}
				part := map[string]any{"functionCall": fc}
				if p.Signature != "" {
					part["thoughtSignature"] = p.Signature
				}
				parts = append(parts, part)
			case "tool_result":
				respObj := map[string]any{"result": p.Text}
				if p.IsError {
					respObj = map[string]any{"error": p.Text}
				}
				fr := map[string]any{
					"name":     p.ToolName,
					"response": respObj,
				}
				if p.ToolCallID != "" {
					fr["id"] = p.ToolCallID
				}
				parts = append(parts, map[string]any{"functionResponse": fr})
			}
		}
		appendTurn(role, parts)
	}
	return out
}

func encodeGeminiTools(tools []ToolSpec) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		var schema map[string]any
		if len(bytes.TrimSpace(t.InputSchema)) > 0 {
			_ = json.Unmarshal(t.InputSchema, &schema)
		}
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		// parametersJsonSchema accepts standard JSON Schema (additionalProperties,
		// $ref/$defs, anyOf, ...) unlike the OpenAPI-subset "parameters" field,
		// which rejects such keys. Only the meta-schema marker is dropped.
		delete(schema, "$schema")
		out = append(out, map[string]any{
			"name":                 t.Name,
			"description":          t.Description,
			"parametersJsonSchema": schema,
		})
	}
	return out
}

// newGeminiCallPrefix returns a random per-response prefix for synthesized
// function call IDs.
func newGeminiCallPrefix() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("gemini_call_%x", time.Now().UnixNano())
	}
	return "gemini_call_" + hex.EncodeToString(b[:])
}

func geminiThinkingBudget(effort string, supported bool) int {
	if !supported || effort == "" {
		return 0
	}
	switch strings.ToLower(effort) {
	case "low":
		return 2048
	case "medium":
		return 4096
	case "high":
		return 8192
	case "max":
		return 16384
	default:
		return 0
	}
}
