package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"sunbook/internal/config"
)

// Sentinel error categories used by the Harness to decide recovery strategies
// (such as automatic compaction on ErrContextOverflow or backoff on ErrRateLimit).
var (
	ErrContextOverflow = errors.New("llm: context window exceeded")
	ErrRateLimit       = errors.New("llm: rate limit exceeded")
	ErrAuth            = errors.New("llm: authentication failed")
	ErrEmptyResponse   = errors.New("llm: empty response stream")
)

// APIError captures structured HTTP/provider failure details with secrets redacted.
type APIError struct {
	Provider   string
	StatusCode int
	Code       string
	Message    string
	RetryAfter time.Duration
	Kind       error // optional sentinel: ErrContextOverflow, ErrRateLimit, ErrAuth
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("%s API error (HTTP %d): %s", e.Provider, e.StatusCode, e.Message)
	}
	return fmt.Sprintf("%s API error: %s", e.Provider, e.Message)
}

func (e *APIError) Unwrap() error { return e.Kind }

func (e *APIError) Retryable() bool {
	if e == nil {
		return false
	}
	if errors.Is(e.Kind, ErrRateLimit) {
		return true
	}
	switch e.StatusCode {
	case 408, 429, 500, 502, 503, 504, 529:
		return true
	}
	return false
}

// Role identifies a normalized conversation turn participant.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// ContentPart is a provider-agnostic message block.
type ContentPart struct {
	Type       string          `json:"type"` // "text" | "thinking" | "tool_use" | "tool_result"
	Text       string          `json:"text,omitempty"`
	Signature  string          `json:"signature,omitempty"` // Anthropic thinking signature / Gemini thoughtSignature
	ToolCallID string          `json:"toolCallId,omitempty"`
	ToolName   string          `json:"toolName,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	IsError    bool            `json:"isError,omitempty"`
	CachePoint bool            `json:"cachePoint,omitempty"`
}

// Message is one normalized turn message in the conversation history.
type Message struct {
	Role  Role          `json:"role"`
	Parts []ContentPart `json:"parts"`
}

// SystemSection represents a discrete segment of the system prompt so providers
// supporting block-level prompt caching can pin stable prefixes independently.
type SystemSection struct {
	Text       string `json:"text"`
	CachePoint bool   `json:"cachePoint,omitempty"`
}

// ToolSpec describes one callable tool in JSON Schema format.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// Usage tracks token consumption and estimated cost (in nano-USD = 1e-9 USD).
type Usage struct {
	InputTokens       int   `json:"inputTokens,omitempty"`
	OutputTokens      int   `json:"outputTokens,omitempty"`
	CacheReadTokens   int   `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens  int   `json:"cacheWriteTokens,omitempty"`
	ReasoningTokens   int   `json:"reasoningTokens,omitempty"`
	EstimatedCostNano int64 `json:"estimatedCostNano,omitempty"`
}

// Add accumulates another Usage sample into u.
func (u *Usage) Add(other Usage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.CacheWriteTokens += other.CacheWriteTokens
	u.ReasoningTokens += other.ReasoningTokens
	u.EstimatedCostNano += other.EstimatedCostNano
}

// TotalPromptTokens returns the effective prompt size including cached prefix tokens.
func (u Usage) TotalPromptTokens() int {
	return u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// CacheHitRatio returns the cache-read share of total prompt tokens in [0, 1].
func (u Usage) CacheHitRatio() float64 {
	total := u.TotalPromptTokens()
	if total <= 0 || u.CacheReadTokens <= 0 {
		return 0
	}
	return float64(u.CacheReadTokens) / float64(total)
}

// EstimatedCostUSD returns the estimated cost in US dollars.
func (u Usage) EstimatedCostUSD() float64 {
	return float64(u.EstimatedCostNano) / 1e9
}

// StreamEventKind identifies incremental model stream updates.
type StreamEventKind uint8

const (
	EventTextDelta StreamEventKind = iota
	EventThinkingDelta
	EventToolCallStart
	EventToolCallDelta
	EventToolCallDone
	EventUsage
	EventDone
)

// StreamEvent carries one streaming update emitted by a Provider.
type StreamEvent struct {
	Kind       StreamEventKind
	Text       string
	Signature  string
	ToolCallID string
	ToolName   string
	ArgsDelta  string
	Args       json.RawMessage
	StopReason string // "end_turn" | "tool_use" | "max_tokens" | "cancelled"
	Usage      *Usage
}

// StreamRequest is the normalized input to Provider.Stream.
type StreamRequest struct {
	Model           string
	SystemSections  []SystemSection
	Messages        []Message
	Tools           []ToolSpec
	MaxOutputTokens int
	Temperature     *float64
	ReasoningEffort string // "" | "low" | "medium" | "high" | "max"
	SessionAffinity string
}

// ProviderCapabilities advertises model/protocol features for harness planning.
type ProviderCapabilities struct {
	SupportsPromptCache bool
	SupportsThinking    bool
	SupportsTools       bool
	SupportsAffinity    bool
}

// Provider streams completions from a single configured LLM backend.
type Provider interface {
	ID() string
	Kind() string
	Capabilities() ProviderCapabilities
	Stream(ctx context.Context, req StreamRequest, onEvent func(StreamEvent)) (Usage, string, error)
}

// ModelInfo describes context limits and pricing for token budgeting & cost display.
type ModelInfo struct {
	ID                     string
	ContextWindow          int
	MaxOutputTokens        int
	InputPricePerMTok      float64
	OutputPricePerMTok     float64
	CacheReadPricePerMTok  float64
	CacheWritePricePerMTok float64
	SupportsThinking       bool
	SupportsTools          bool
}

var builtinModelCatalog = []ModelInfo{
	{ID: "claude-opus-4", ContextWindow: 200000, MaxOutputTokens: 32000, InputPricePerMTok: 15.0, OutputPricePerMTok: 75.0, CacheReadPricePerMTok: 1.5, CacheWritePricePerMTok: 18.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-sonnet-4", ContextWindow: 200000, MaxOutputTokens: 16384, InputPricePerMTok: 3.0, OutputPricePerMTok: 15.0, CacheReadPricePerMTok: 0.30, CacheWritePricePerMTok: 3.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-haiku-4", ContextWindow: 200000, MaxOutputTokens: 8192, InputPricePerMTok: 0.80, OutputPricePerMTok: 4.0, CacheReadPricePerMTok: 0.08, CacheWritePricePerMTok: 1.0, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-3-7-sonnet", ContextWindow: 200000, MaxOutputTokens: 16384, InputPricePerMTok: 3.0, OutputPricePerMTok: 15.0, CacheReadPricePerMTok: 0.30, CacheWritePricePerMTok: 3.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-3-5-sonnet", ContextWindow: 200000, MaxOutputTokens: 8192, InputPricePerMTok: 3.0, OutputPricePerMTok: 15.0, CacheReadPricePerMTok: 0.30, CacheWritePricePerMTok: 3.75, SupportsThinking: false, SupportsTools: true},
	{ID: "gpt-5", ContextWindow: 400000, MaxOutputTokens: 32768, InputPricePerMTok: 1.25, OutputPricePerMTok: 10.0, CacheReadPricePerMTok: 0.125, SupportsThinking: true, SupportsTools: true},
	{ID: "gpt-4.1-mini", ContextWindow: 1000000, MaxOutputTokens: 16384, InputPricePerMTok: 0.40, OutputPricePerMTok: 1.60, CacheReadPricePerMTok: 0.10, SupportsThinking: false, SupportsTools: true},
	{ID: "gpt-4.1", ContextWindow: 1000000, MaxOutputTokens: 32768, InputPricePerMTok: 2.0, OutputPricePerMTok: 8.0, CacheReadPricePerMTok: 0.50, SupportsThinking: false, SupportsTools: true},
	{ID: "gpt-4o", ContextWindow: 128000, MaxOutputTokens: 16384, InputPricePerMTok: 2.5, OutputPricePerMTok: 10.0, CacheReadPricePerMTok: 1.25, SupportsThinking: false, SupportsTools: true},
	{ID: "o3", ContextWindow: 200000, MaxOutputTokens: 32768, InputPricePerMTok: 2.0, OutputPricePerMTok: 8.0, CacheReadPricePerMTok: 0.50, SupportsThinking: true, SupportsTools: true},
	{ID: "o4-mini", ContextWindow: 200000, MaxOutputTokens: 32768, InputPricePerMTok: 1.10, OutputPricePerMTok: 4.40, CacheReadPricePerMTok: 0.275, SupportsThinking: true, SupportsTools: true},
	{ID: "gemini-2.5-pro", ContextWindow: 1000000, MaxOutputTokens: 65536, InputPricePerMTok: 1.25, OutputPricePerMTok: 10.0, CacheReadPricePerMTok: 0.31, SupportsThinking: true, SupportsTools: true},
	{ID: "gemini-2.5-flash", ContextWindow: 1000000, MaxOutputTokens: 65536, InputPricePerMTok: 0.30, OutputPricePerMTok: 2.50, CacheReadPricePerMTok: 0.075, SupportsThinking: true, SupportsTools: true},
	{ID: "deepseek-reasoner", ContextWindow: 128000, MaxOutputTokens: 8192, InputPricePerMTok: 0.55, OutputPricePerMTok: 2.19, CacheReadPricePerMTok: 0.14, SupportsThinking: true, SupportsTools: true},
	{ID: "deepseek-chat", ContextWindow: 128000, MaxOutputTokens: 8192, InputPricePerMTok: 0.27, OutputPricePerMTok: 1.10, CacheReadPricePerMTok: 0.07, SupportsThinking: false, SupportsTools: true},
	{ID: "qwen", ContextWindow: 128000, MaxOutputTokens: 8192, SupportsThinking: true, SupportsTools: true},
}

// ResolveModelInfo resolves context window and pricing metadata for modelID,
// giving precedence to explicit overrides in providerCfg.Models.
func ResolveModelInfo(modelID string, providerCfg config.LLMProviderConfig) ModelInfo {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	info := ModelInfo{
		ID:              modelID,
		ContextWindow:   128000,
		MaxOutputTokens: 8192,
		SupportsTools:   true,
	}
	for _, m := range builtinModelCatalog {
		if strings.HasPrefix(lower, m.ID) || strings.Contains(lower, m.ID) {
			info = m
			info.ID = modelID
			break
		}
	}
	for _, custom := range providerCfg.Models {
		if strings.EqualFold(strings.TrimSpace(custom.ID), strings.TrimSpace(modelID)) {
			if custom.ContextWindow > 0 {
				info.ContextWindow = custom.ContextWindow
			}
			if custom.MaxOutputTokens > 0 {
				info.MaxOutputTokens = custom.MaxOutputTokens
			}
			if custom.InputPricePerMTok > 0 {
				info.InputPricePerMTok = custom.InputPricePerMTok
			}
			if custom.OutputPricePerMTok > 0 {
				info.OutputPricePerMTok = custom.OutputPricePerMTok
			}
			if custom.CacheReadPricePerMTok > 0 {
				info.CacheReadPricePerMTok = custom.CacheReadPricePerMTok
			}
			if custom.CacheWritePricePerMTok > 0 {
				info.CacheWritePricePerMTok = custom.CacheWritePricePerMTok
			}
			if custom.SupportsThinking != nil {
				info.SupportsThinking = *custom.SupportsThinking
			}
			if custom.SupportsTools != nil {
				info.SupportsTools = *custom.SupportsTools
			}
			break
		}
	}
	return info
}

// EstimateCostNano computes an estimated cost in nano-USD (1e-9 USD).
func EstimateCostNano(u Usage, info ModelInfo) int64 {
	// Price is USD per 1,000,000 tokens -> USD * 1000 nano-USD per token.
	cost := float64(u.InputTokens)*info.InputPricePerMTok*1000.0 +
		float64(u.OutputTokens)*info.OutputPricePerMTok*1000.0 +
		float64(u.CacheReadTokens)*info.CacheReadPricePerMTok*1000.0 +
		float64(u.CacheWriteTokens)*info.CacheWritePricePerMTok*1000.0
	if cost <= 0 {
		return 0
	}
	return int64(cost + 0.5)
}

// EstimateTokens provides a fast UTF-8 aware heuristic token estimate for
// client-side budgeting and compaction triggers (~3.6 bytes/token for mixed code/CJK).
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	n := (len(text) + 3) / 4
	if n < 1 {
		return 1
	}
	return n
}

// EstimateMessagesTokens estimates total prompt tokens for system + messages + tools.
func EstimateMessagesTokens(req StreamRequest) int {
	total := 0
	for _, s := range req.SystemSections {
		total += EstimateTokens(s.Text) + 8
	}
	for _, t := range req.Tools {
		total += EstimateTokens(t.Name) + EstimateTokens(t.Description) + EstimateTokens(string(t.InputSchema)) + 16
	}
	for _, m := range req.Messages {
		total += 6
		for _, p := range m.Parts {
			total += EstimateTokens(p.Text) + EstimateTokens(string(p.Input)) + EstimateTokens(p.ToolName) + 6
		}
	}
	return total
}

func classifyProviderError(provider string, status int, code, msg string, retryAfter time.Duration, secrets ...string) *APIError {
	cleaned := redactSecrets(strings.TrimSpace(msg), secrets...)
	if len(cleaned) > 600 {
		cleaned = cleaned[:600] + "…"
	}
	lower := strings.ToLower(cleaned + " " + code)
	var kind error
	switch {
	case status == 401 || status == 403 || strings.Contains(lower, "invalid_api_key") || strings.Contains(lower, "authentication_error"):
		kind = ErrAuth
	case status == 429 || status == 529 || strings.Contains(lower, "rate_limit") || strings.Contains(lower, "overloaded"):
		kind = ErrRateLimit
	case strings.Contains(lower, "context_length_exceeded") ||
		strings.Contains(lower, "maximum context length") ||
		strings.Contains(lower, "prompt is too long") ||
		strings.Contains(lower, "too many tokens") ||
		strings.Contains(lower, "exceeds the maximum number of tokens") ||
		strings.Contains(lower, "input token count") && strings.Contains(lower, "exceed"):
		kind = ErrContextOverflow
	}
	return &APIError{
		Provider:   provider,
		StatusCode: status,
		Code:       code,
		Message:    cleaned,
		RetryAfter: retryAfter,
		Kind:       kind,
	}
}

func redactSecrets(s string, secrets ...string) string {
	out := s
	for _, sec := range secrets {
		sec = strings.TrimSpace(sec)
		if len(sec) >= 6 {
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	return out
}
