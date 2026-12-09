package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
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
	// ErrStreamTruncated marks a response stream that ended (EOF or idle
	// timeout) before the provider's terminal event. It is retryable: the
	// partial assistant output must be discarded and the request re-sent.
	ErrStreamTruncated = errors.New("llm: response stream truncated before completion")
)

// newTruncatedError builds a retryable APIError wrapping ErrStreamTruncated.
func newTruncatedError(provider, detail string) *APIError {
	return &APIError{Provider: provider, Message: "response stream truncated: " + detail, Kind: ErrStreamTruncated}
}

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
	if errors.Is(e.Kind, ErrRateLimit) || errors.Is(e.Kind, ErrStreamTruncated) {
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
	Type string `json:"type"` // "text" | "thinking" | "redacted_thinking" | "tool_use" | "tool_result"
	Text string `json:"text,omitempty"`
	// Signature is the Anthropic per-block thinking signature, or, on a
	// "tool_use" part, the Gemini thoughtSignature of that functionCall part.
	Signature string `json:"signature,omitempty"`
	// Data holds the opaque payload of an Anthropic "redacted_thinking" block.
	Data       string          `json:"data,omitempty"`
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
	// EventThinkingBlockDone carries one complete reasoning block (Block) that
	// must be persisted verbatim, in order, into the assistant message:
	// Anthropic "thinking" (with its own Signature) or "redacted_thinking"
	// (with Data). Thinking deltas are still emitted for live display.
	EventThinkingBlockDone
)

// StreamEvent carries one streaming update emitted by a Provider.
type StreamEvent struct {
	Kind       StreamEventKind
	Text       string
	Signature  string
	ToolCallID string
	ToolName   string
	ArgsDelta  string
	// Args is always a valid JSON object on EventToolCallDone. When the model
	// produced empty args it is {}; when it produced malformed/non-object JSON,
	// ArgsInvalid is set, ArgsError describes why, and Args is
	// {"_invalid_json":"<raw>"} so history stays serializable. The harness
	// should not execute such a call but return a tool error to the model.
	Args        json.RawMessage
	ArgsInvalid bool
	ArgsError   string
	StopReason  string // "end_turn" | "tool_use" | "max_tokens" | "cancelled"
	Usage       *Usage
	// Block is set on EventThinkingBlockDone.
	Block *ContentPart
}

const maxInvalidArgsEcho = 16 * 1024

// finalizeToolArgs validates streamed tool-call arguments. Empty input becomes
// {}; anything that is not a JSON object is wrapped as {"_invalid_json": raw}.
func finalizeToolArgs(raw string) (args json.RawMessage, invalid bool, reason string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return json.RawMessage(`{}`), false, ""
	}
	if !json.Valid([]byte(trimmed)) {
		reason = "tool call arguments are not valid JSON"
	} else if trimmed[0] != '{' {
		reason = "tool call arguments must be a JSON object"
	} else {
		return json.RawMessage(trimmed), false, ""
	}
	echo := trimmed
	if len(echo) > maxInvalidArgsEcho {
		echo = echo[:maxInvalidArgsEcho]
	}
	b, _ := json.Marshal(map[string]string{"_invalid_json": echo})
	return json.RawMessage(b), true, reason
}

// toolCallDoneEvent builds a validated EventToolCallDone.
func toolCallDoneEvent(id, name, rawArgs, signature string) StreamEvent {
	args, invalid, reason := finalizeToolArgs(rawArgs)
	return StreamEvent{
		Kind:        EventToolCallDone,
		ToolCallID:  id,
		ToolName:    name,
		Args:        args,
		ArgsInvalid: invalid,
		ArgsError:   reason,
		Signature:   signature,
	}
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

// builtinModelCatalog is matched by longest ID prefix. Prices are USD per
// million tokens and only filled in where they are known; entries with zero
// prices (family fallbacks such as "claude-opus-4") deliberately report unknown
// cost rather than a guess for newer, unlisted versions.
var builtinModelCatalog = []ModelInfo{
	// Anthropic
	{ID: "claude-opus-4-6", ContextWindow: 200000, MaxOutputTokens: 32000, InputPricePerMTok: 5.0, OutputPricePerMTok: 25.0, CacheReadPricePerMTok: 0.50, CacheWritePricePerMTok: 6.25, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-opus-4-5", ContextWindow: 200000, MaxOutputTokens: 32000, InputPricePerMTok: 5.0, OutputPricePerMTok: 25.0, CacheReadPricePerMTok: 0.50, CacheWritePricePerMTok: 6.25, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-opus-4-1", ContextWindow: 200000, MaxOutputTokens: 32000, InputPricePerMTok: 15.0, OutputPricePerMTok: 75.0, CacheReadPricePerMTok: 1.5, CacheWritePricePerMTok: 18.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-opus-4-0", ContextWindow: 200000, MaxOutputTokens: 32000, InputPricePerMTok: 15.0, OutputPricePerMTok: 75.0, CacheReadPricePerMTok: 1.5, CacheWritePricePerMTok: 18.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-opus-4-2025", ContextWindow: 200000, MaxOutputTokens: 32000, InputPricePerMTok: 15.0, OutputPricePerMTok: 75.0, CacheReadPricePerMTok: 1.5, CacheWritePricePerMTok: 18.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-opus-4", ContextWindow: 200000, MaxOutputTokens: 32000, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-sonnet-4-6", ContextWindow: 200000, MaxOutputTokens: 16384, InputPricePerMTok: 3.0, OutputPricePerMTok: 15.0, CacheReadPricePerMTok: 0.30, CacheWritePricePerMTok: 3.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-sonnet-4-5", ContextWindow: 200000, MaxOutputTokens: 16384, InputPricePerMTok: 3.0, OutputPricePerMTok: 15.0, CacheReadPricePerMTok: 0.30, CacheWritePricePerMTok: 3.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-sonnet-4", ContextWindow: 200000, MaxOutputTokens: 16384, InputPricePerMTok: 3.0, OutputPricePerMTok: 15.0, CacheReadPricePerMTok: 0.30, CacheWritePricePerMTok: 3.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-haiku-4-5", ContextWindow: 200000, MaxOutputTokens: 16384, InputPricePerMTok: 1.0, OutputPricePerMTok: 5.0, CacheReadPricePerMTok: 0.10, CacheWritePricePerMTok: 1.25, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-haiku-4", ContextWindow: 200000, MaxOutputTokens: 8192, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-3-7-sonnet", ContextWindow: 200000, MaxOutputTokens: 16384, InputPricePerMTok: 3.0, OutputPricePerMTok: 15.0, CacheReadPricePerMTok: 0.30, CacheWritePricePerMTok: 3.75, SupportsThinking: true, SupportsTools: true},
	{ID: "claude-3-5-sonnet", ContextWindow: 200000, MaxOutputTokens: 8192, InputPricePerMTok: 3.0, OutputPricePerMTok: 15.0, CacheReadPricePerMTok: 0.30, CacheWritePricePerMTok: 3.75, SupportsThinking: false, SupportsTools: true},
	{ID: "claude-3-5-haiku", ContextWindow: 200000, MaxOutputTokens: 8192, InputPricePerMTok: 0.80, OutputPricePerMTok: 4.0, CacheReadPricePerMTok: 0.08, CacheWritePricePerMTok: 1.0, SupportsThinking: false, SupportsTools: true},
	// OpenAI
	{ID: "gpt-5.4", ContextWindow: 400000, MaxOutputTokens: 32768, SupportsThinking: true, SupportsTools: true},
	{ID: "gpt-5.3", ContextWindow: 400000, MaxOutputTokens: 32768, SupportsThinking: true, SupportsTools: true},
	{ID: "gpt-5.2", ContextWindow: 400000, MaxOutputTokens: 32768, SupportsThinking: true, SupportsTools: true},
	{ID: "gpt-5.1", ContextWindow: 400000, MaxOutputTokens: 32768, SupportsThinking: true, SupportsTools: true},
	{ID: "gpt-5-mini", ContextWindow: 400000, MaxOutputTokens: 32768, InputPricePerMTok: 0.25, OutputPricePerMTok: 2.0, CacheReadPricePerMTok: 0.025, SupportsThinking: true, SupportsTools: true},
	{ID: "gpt-5-nano", ContextWindow: 400000, MaxOutputTokens: 32768, InputPricePerMTok: 0.05, OutputPricePerMTok: 0.40, CacheReadPricePerMTok: 0.005, SupportsThinking: true, SupportsTools: true},
	{ID: "gpt-5", ContextWindow: 400000, MaxOutputTokens: 32768, InputPricePerMTok: 1.25, OutputPricePerMTok: 10.0, CacheReadPricePerMTok: 0.125, SupportsThinking: true, SupportsTools: true},
	{ID: "gpt-4.1-nano", ContextWindow: 1000000, MaxOutputTokens: 16384, InputPricePerMTok: 0.10, OutputPricePerMTok: 0.40, CacheReadPricePerMTok: 0.025, SupportsThinking: false, SupportsTools: true},
	{ID: "gpt-4.1-mini", ContextWindow: 1000000, MaxOutputTokens: 16384, InputPricePerMTok: 0.40, OutputPricePerMTok: 1.60, CacheReadPricePerMTok: 0.10, SupportsThinking: false, SupportsTools: true},
	{ID: "gpt-4.1", ContextWindow: 1000000, MaxOutputTokens: 32768, InputPricePerMTok: 2.0, OutputPricePerMTok: 8.0, CacheReadPricePerMTok: 0.50, SupportsThinking: false, SupportsTools: true},
	{ID: "gpt-4o-mini", ContextWindow: 128000, MaxOutputTokens: 16384, InputPricePerMTok: 0.15, OutputPricePerMTok: 0.60, CacheReadPricePerMTok: 0.075, SupportsThinking: false, SupportsTools: true},
	{ID: "gpt-4o", ContextWindow: 128000, MaxOutputTokens: 16384, InputPricePerMTok: 2.5, OutputPricePerMTok: 10.0, CacheReadPricePerMTok: 1.25, SupportsThinking: false, SupportsTools: true},
	{ID: "o3-mini", ContextWindow: 200000, MaxOutputTokens: 32768, InputPricePerMTok: 1.10, OutputPricePerMTok: 4.40, CacheReadPricePerMTok: 0.55, SupportsThinking: true, SupportsTools: true},
	{ID: "o3", ContextWindow: 200000, MaxOutputTokens: 32768, InputPricePerMTok: 2.0, OutputPricePerMTok: 8.0, CacheReadPricePerMTok: 0.50, SupportsThinking: true, SupportsTools: true},
	{ID: "o4-mini", ContextWindow: 200000, MaxOutputTokens: 32768, InputPricePerMTok: 1.10, OutputPricePerMTok: 4.40, CacheReadPricePerMTok: 0.275, SupportsThinking: true, SupportsTools: true},
	// Google
	{ID: "gemini-3", ContextWindow: 1000000, MaxOutputTokens: 65536, SupportsThinking: true, SupportsTools: true},
	{ID: "gemini-2.5-pro", ContextWindow: 1000000, MaxOutputTokens: 65536, InputPricePerMTok: 1.25, OutputPricePerMTok: 10.0, CacheReadPricePerMTok: 0.31, SupportsThinking: true, SupportsTools: true},
	{ID: "gemini-2.5-flash", ContextWindow: 1000000, MaxOutputTokens: 65536, InputPricePerMTok: 0.30, OutputPricePerMTok: 2.50, CacheReadPricePerMTok: 0.075, SupportsThinking: true, SupportsTools: true},
	// DeepSeek, Qwen, GLM, Kimi, MiniMax, Llama (leave volatile pricing unknown)
	{ID: "deepseek-reasoner", ContextWindow: 128000, MaxOutputTokens: 16384, SupportsThinking: true, SupportsTools: true},
	{ID: "deepseek-chat", ContextWindow: 128000, MaxOutputTokens: 8192, SupportsThinking: false, SupportsTools: true},
	{ID: "deepseek-r1", ContextWindow: 128000, MaxOutputTokens: 16384, SupportsThinking: true, SupportsTools: true},
	{ID: "deepseek-v3", ContextWindow: 128000, MaxOutputTokens: 8192, SupportsThinking: false, SupportsTools: true},
	{ID: "qwen3", ContextWindow: 262144, MaxOutputTokens: 16384, SupportsThinking: true, SupportsTools: true},
	{ID: "qwen", ContextWindow: 128000, MaxOutputTokens: 16384, SupportsThinking: true, SupportsTools: true},
	{ID: "glm-5", ContextWindow: 200000, MaxOutputTokens: 16384, SupportsThinking: true, SupportsTools: true},
	{ID: "glm-4", ContextWindow: 128000, MaxOutputTokens: 16384, SupportsThinking: true, SupportsTools: true},
	{ID: "kimi", ContextWindow: 256000, MaxOutputTokens: 16384, SupportsThinking: true, SupportsTools: true},
	{ID: "minimax", ContextWindow: 200000, MaxOutputTokens: 16384, SupportsThinking: true, SupportsTools: true},
	{ID: "llama-4", ContextWindow: 256000, MaxOutputTokens: 16384, SupportsThinking: false, SupportsTools: true},
}

// catalogByPrefixLen is builtinModelCatalog ordered by descending ID length so
// the first HasPrefix hit is the longest (most specific) match.
var catalogByPrefixLen = func() []ModelInfo {
	out := slices.Clone(builtinModelCatalog)
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].ID) > len(out[j].ID) })
	return out
}()

// Default context window fallbacks for models absent from builtinModelCatalog.
// Users can override these at the global, provider, or per-model level.
const (
	defaultUnknownModelContextWindow = 200000
	defaultUnknownModelMaxOutput     = 16384
	localUnknownModelContextWindow   = 128000
)

func lookupBuiltinModel(modelID string) (ModelInfo, bool) {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	// Strip routing prefixes such as "models/" or "openrouter-vendor/".
	if i := strings.LastIndex(lower, "/"); i >= 0 {
		lower = lower[i+1:]
	}
	for _, m := range catalogByPrefixLen {
		if strings.HasPrefix(lower, m.ID) {
			return m, true
		}
	}
	return ModelInfo{}, false
}

func isLocalEndpoint(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// ResolveModelInfo resolves context window and pricing metadata for modelID,
// giving precedence to explicit overrides in providerCfg.Models and providerCfg.
func ResolveModelInfo(modelID string, providerCfg config.LLMProviderConfig) ModelInfo {
	return ResolveModelInfoWithOverrides(modelID, providerCfg, 0, 0)
}

// ResolveModelInfoWithOverrides resolves model metadata using precedence:
// per-model config > provider default override > global override > builtin catalog > defaults.
func ResolveModelInfoWithOverrides(modelID string, providerCfg config.LLMProviderConfig, globalContextWindow, globalMaxOutput int) ModelInfo {
	info := ModelInfo{
		ID:              modelID,
		ContextWindow:   defaultUnknownModelContextWindow,
		MaxOutputTokens: defaultUnknownModelMaxOutput,
		SupportsTools:   true,
	}
	if m, ok := lookupBuiltinModel(modelID); ok {
		info = m
		info.ID = modelID
	} else if isLocalEndpoint(providerCfg.BaseURL) {
		info.ContextWindow = localUnknownModelContextWindow
	}
	if globalContextWindow > 0 {
		info.ContextWindow = globalContextWindow
	}
	if globalMaxOutput > 0 {
		info.MaxOutputTokens = globalMaxOutput
	}
	if providerCfg.ContextWindow > 0 {
		info.ContextWindow = providerCfg.ContextWindow
	}
	if providerCfg.MaxOutputTokens > 0 {
		info.MaxOutputTokens = providerCfg.MaxOutputTokens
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

// EstimateTokens provides a fast UTF-8 / CJK aware heuristic token estimate for
// client-side budgeting and compaction triggers: ~3.6 bytes/token for ASCII code
// and ~2.0 bytes/token for multi-byte UTF-8 (e.g., CJK 3-byte chars ≈ 1.5 tokens).
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	asciiBytes := 0
	nonASCIIBytes := 0
	for i := 0; i < len(text); i++ {
		if text[i] < 0x80 {
			asciiBytes++
		} else {
			nonASCIIBytes++
		}
	}
	// asciiBytes/3.6 ≈ asciiBytes*10/36, nonASCIIBytes/2.0 = nonASCIIBytes/2
	n := (asciiBytes*10+35)/36 + (nonASCIIBytes+1)/2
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
		// "Bearer <token>" / "Basic <cred>" style header values: also redact the
		// credential on its own, since providers often echo just the token.
		if _, tok, ok := strings.Cut(sec, " "); ok {
			if tok = strings.TrimSpace(tok); len(tok) >= 6 {
				out = strings.ReplaceAll(out, tok, "[REDACTED]")
			}
		}
	}
	return out
}
