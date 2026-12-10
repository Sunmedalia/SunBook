package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// NativeAgentID is the reserved agent identifier for SunBook's built-in Go agent harness.
const NativeAgentID = "sunbook-native"

// ModelConfig optionally describes context limits and pricing overrides for a model.
type ModelConfig struct {
	ID                     string  `json:"id"`
	Name                   string  `json:"name,omitempty"`
	ContextWindow          int     `json:"contextWindow,omitempty"`
	MaxOutputTokens        int     `json:"maxOutputTokens,omitempty"`
	InputPricePerMTok      float64 `json:"inputPricePerMTok,omitempty"`
	OutputPricePerMTok     float64 `json:"outputPricePerMTok,omitempty"`
	CacheReadPricePerMTok  float64 `json:"cacheReadPricePerMTok,omitempty"`
	CacheWritePricePerMTok float64 `json:"cacheWritePricePerMTok,omitempty"`
	SupportsThinking       *bool   `json:"supportsThinking,omitempty"`
	SupportsTools          *bool   `json:"supportsTools,omitempty"`
}

// LLMProviderConfig configures one LLM API provider for SunBook's Native Agent.
// API keys are intentionally excluded from config.json; use APIKeyEnv or the
// owner-only .agent-secrets.json sidecar file.
type LLMProviderConfig struct {
	Kind            string            `json:"kind"` // "anthropic" | "openai-chat" | "openai-responses" | "gemini"
	Name            string            `json:"name,omitempty"`
	BaseURL         string            `json:"baseURL,omitempty"`
	APIKeyEnv       string            `json:"apiKeyEnv,omitempty"`
	DefaultModel    string            `json:"defaultModel,omitempty"`
	ContextWindow   int               `json:"contextWindow,omitempty"`
	MaxOutputTokens int               `json:"maxOutputTokens,omitempty"`
	Models          []ModelConfig     `json:"models,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	UseSSHNetwork   bool              `json:"useSSHNetwork,omitempty"`
	TimeoutSec      int               `json:"timeoutSec,omitempty"`
	Disabled        bool              `json:"disabled,omitempty"`
}

// EffectiveName returns the display label for provider id.
func (p LLMProviderConfig) EffectiveName(id string) string {
	if s := strings.TrimSpace(p.Name); s != "" {
		return s
	}
	return id
}

// EffectiveTimeoutSec returns the clamped per-request HTTP timeout in seconds.
func (p LLMProviderConfig) EffectiveTimeoutSec() int {
	if p.TimeoutSec <= 0 {
		return 180
	}
	if p.TimeoutSec < 10 {
		return 10
	}
	if p.TimeoutSec > 600 {
		return 600
	}
	return p.TimeoutSec
}

// AgentHookConfig declares one deterministic lifecycle hook executed in trusted workspaces.
type AgentHookConfig struct {
	Event      string   `json:"event"`               // "PreToolUse" | "PostToolUse" | "PostEdit" | "Stop"
	MatchTool  string   `json:"matchTool,omitempty"` // optional exact tool name or "*"
	Command    string   `json:"command"`
	Args       []string `json:"args,omitempty"`
	TimeoutSec int      `json:"timeoutSec,omitempty"`
	Disabled   bool     `json:"disabled,omitempty"`
}

// EffectiveTimeoutSec returns the clamped hook timeout in seconds.
func (h AgentHookConfig) EffectiveTimeoutSec() int {
	if h.TimeoutSec <= 0 {
		return 15
	}
	if h.TimeoutSec < 1 {
		return 1
	}
	if h.TimeoutSec > 120 {
		return 120
	}
	return h.TimeoutSec
}

// MCPServerConfig declares an optional Model Context Protocol server for Native Agent tools.
type MCPServerConfig struct {
	Transport  string            `json:"transport,omitempty"` // "stdio" (default) | "http"
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	URL        string            `json:"url,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	TimeoutSec int               `json:"timeoutSec,omitempty"`
	Disabled   bool              `json:"disabled,omitempty"`
}

// EffectiveTransport returns "stdio" or "http".
func (m MCPServerConfig) EffectiveTransport() string {
	switch strings.ToLower(strings.TrimSpace(m.Transport)) {
	case "http", "streamable-http":
		return "http"
	default:
		if strings.TrimSpace(m.Command) == "" && strings.TrimSpace(m.URL) != "" {
			return "http"
		}
		return "stdio"
	}
}

// EffectiveTimeoutSec returns the clamped MCP RPC timeout in seconds.
func (m MCPServerConfig) EffectiveTimeoutSec() int {
	if m.TimeoutSec <= 0 {
		return 30
	}
	if m.TimeoutSec < 2 {
		return 2
	}
	if m.TimeoutSec > 300 {
		return 300
	}
	return m.TimeoutSec
}

// NativeSkillsConfig controls workspace and user skill discovery.
type NativeSkillsConfig struct {
	Disabled          []string `json:"disabled,omitempty"`
	ExtraDirs         []string `json:"extraDirs,omitempty"`
	DisableCompatDirs bool     `json:"disableCompatDirs,omitempty"`
}

// IsDisabled reports whether skillID is explicitly disabled.
func (s NativeSkillsConfig) IsDisabled(skillID string) bool {
	target := strings.ToLower(strings.TrimSpace(skillID))
	if target == "" {
		return false
	}
	for _, d := range s.Disabled {
		if strings.ToLower(strings.TrimSpace(d)) == target {
			return true
		}
	}
	return false
}

const (
	ThinkingDisplayStreamCollapse = "stream_collapse"
	ThinkingDisplayCollapsed      = "collapsed"
	ThinkingDisplayExpanded       = "expanded"
)

// ValidThinkingDisplay reports whether mode is a supported thinking display policy.
func ValidThinkingDisplay(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", ThinkingDisplayStreamCollapse, ThinkingDisplayCollapsed, ThinkingDisplayExpanded:
		return true
	}
	return false
}

// AgentUIConfig stores presentation preferences for the unified Agent panel.
type AgentUIConfig struct {
	ThinkingDisplay string `json:"thinkingDisplay,omitempty"` // "stream_collapse" (default) | "collapsed" | "expanded"
	ShowToolArgs    *bool  `json:"showToolArgs,omitempty"`
	ShowTimestamps  *bool  `json:"showTimestamps,omitempty"`
}

func (u AgentUIConfig) EffectiveThinkingDisplay() string {
	switch strings.ToLower(strings.TrimSpace(u.ThinkingDisplay)) {
	case ThinkingDisplayCollapsed:
		return ThinkingDisplayCollapsed
	case ThinkingDisplayExpanded:
		return ThinkingDisplayExpanded
	default:
		return ThinkingDisplayStreamCollapse
	}
}

func (u AgentUIConfig) EffectiveShowToolArgs() bool {
	return u.ShowToolArgs == nil || *u.ShowToolArgs
}

func (u AgentUIConfig) EffectiveShowTimestamps() bool {
	return u.ShowTimestamps == nil || *u.ShowTimestamps
}

// NativeAgentConfig configures SunBook's built-in Go Agent Harness.
type NativeAgentConfig struct {
	Enabled                  *bool                        `json:"enabled,omitempty"`
	DefaultProvider          string                       `json:"defaultProvider,omitempty"`
	DefaultModel             string                       `json:"defaultModel,omitempty"`
	SubagentProvider         string                       `json:"subagentProvider,omitempty"`
	SubagentModel            string                       `json:"subagentModel,omitempty"`
	DefaultMode              string                       `json:"defaultMode,omitempty"` // "auto" | "plan" | "bypass" | "ask" | "review" (legacy "code" -> "auto")
	ReasoningEffort          string                       `json:"reasoningEffort,omitempty"`
	ContextWindow            int                          `json:"contextWindow,omitempty"`
	MaxOutputTokens          int                          `json:"maxOutputTokens,omitempty"`
	MaxStepsPerTurn          int                          `json:"maxStepsPerTurn,omitempty"`
	MaxCostUSDPerTurn        float64                      `json:"maxCostUSDPerTurn,omitempty"`
	AutoCompact              *bool                        `json:"autoCompact,omitempty"`
	CompactionThreshold      float64                      `json:"compactionThreshold,omitempty"`
	AutoLSPVerify            *bool                        `json:"autoLSPVerify,omitempty"`
	EnableRepoMap            *bool                        `json:"enableRepoMap,omitempty"`
	SandboxCommands          bool                         `json:"sandboxCommands,omitempty"`
	SensitiveFilePolicy      string                       `json:"sensitiveFilePolicy,omitempty"` // "confirm" | "block" | "allow"
	RequireCommandPermission *bool                        `json:"requireCommandPermission,omitempty"`
	PermissionTimeoutSec     int                          `json:"permissionTimeoutSec,omitempty"`
	Providers                map[string]LLMProviderConfig `json:"providers,omitempty"`
	Hooks                    []AgentHookConfig            `json:"hooks,omitempty"`
	MCPServers               map[string]MCPServerConfig   `json:"mcpServers,omitempty"`
	Skills                   NativeSkillsConfig           `json:"skills,omitempty"`
	UI                       AgentUIConfig                `json:"ui,omitempty"`
}

// NormalizeAgentMode canonicalizes Native Agent mode names, aliasing legacy
// "code" to "auto". Empty input returns ("", true).
func NormalizeAgentMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "":
		return "", true
	case "auto", "code":
		return "auto", true
	case "plan":
		return "plan", true
	case "bypass":
		return "bypass", true
	case "ask":
		return "ask", true
	case "review":
		return "review", true
	default:
		return "", false
	}
}

// IsWritableMode reports whether mode permits file mutations and shell execution.
func IsWritableMode(mode string) bool {
	m, ok := NormalizeAgentMode(mode)
	return ok && (m == "auto" || m == "bypass")
}

func (n NativeAgentConfig) IsEnabled() bool {
	return n.Enabled == nil || *n.Enabled
}

func (n NativeAgentConfig) EffectiveMode() string {
	if m, ok := NormalizeAgentMode(n.DefaultMode); ok && m != "" {
		return m
	}
	return "auto"
}

func (n NativeAgentConfig) EffectiveAutoCompact() bool {
	return n.AutoCompact == nil || *n.AutoCompact
}

// MaxStepsPerTurnLimit is the largest accepted explicit maxStepsPerTurn value.
const MaxStepsPerTurnLimit = 10000

// EffectiveMaxSteps returns the optional per-turn model/tool step cap, or 0
// when unlimited (the default). Like Pi's agent loop, the harness normally runs
// until the model stops calling tools; semantic loop guardrails, the optional
// cost budget, and context compaction bound runaway turns instead.
func (n NativeAgentConfig) EffectiveMaxSteps() int {
	if n.MaxStepsPerTurn <= 0 {
		return 0
	}
	if n.MaxStepsPerTurn > MaxStepsPerTurnLimit {
		return MaxStepsPerTurnLimit
	}
	return n.MaxStepsPerTurn
}

func (n NativeAgentConfig) EffectiveCompactionThreshold() float64 {
	if n.CompactionThreshold <= 0 {
		return 0.80
	}
	if n.CompactionThreshold < 0.40 {
		return 0.40
	}
	if n.CompactionThreshold > 0.95 {
		return 0.95
	}
	return n.CompactionThreshold
}

func (n NativeAgentConfig) EffectiveAutoLSPVerify() bool {
	return n.AutoLSPVerify == nil || *n.AutoLSPVerify
}

func (n NativeAgentConfig) EffectiveEnableRepoMap() bool {
	return n.EnableRepoMap == nil || *n.EnableRepoMap
}

func (n NativeAgentConfig) EffectiveRequireCommandPermission() bool {
	return n.RequireCommandPermission == nil || *n.RequireCommandPermission
}

func (n NativeAgentConfig) EffectiveSensitiveFilePolicy() string {
	switch strings.ToLower(strings.TrimSpace(n.SensitiveFilePolicy)) {
	case "block":
		return "block"
	case "allow":
		return "allow"
	default:
		return "confirm"
	}
}

func (n NativeAgentConfig) EffectivePermissionTimeoutSec() int {
	if n.PermissionTimeoutSec <= 0 {
		return 600
	}
	if n.PermissionTimeoutSec < 30 {
		return 30
	}
	if n.PermissionTimeoutSec > 3600 {
		return 3600
	}
	return n.PermissionTimeoutSec
}

// DefaultNativeAgentProviders returns built-in presets for major LLM providers.
func DefaultNativeAgentProviders() map[string]LLMProviderConfig {
	return map[string]LLMProviderConfig{
		"anthropic": {
			Kind:         "anthropic",
			Name:         "Anthropic Claude",
			BaseURL:      "https://api.anthropic.com",
			APIKeyEnv:    "ANTHROPIC_API_KEY",
			DefaultModel: "claude-sonnet-4-5",
		},
		"openai": {
			Kind:         "openai-responses",
			Name:         "OpenAI",
			BaseURL:      "https://api.openai.com/v1",
			APIKeyEnv:    "OPENAI_API_KEY",
			DefaultModel: "gpt-4.1",
		},
		"gemini": {
			Kind:         "gemini",
			Name:         "Google Gemini",
			BaseURL:      "https://generativelanguage.googleapis.com/v1beta",
			APIKeyEnv:    "GEMINI_API_KEY",
			DefaultModel: "gemini-2.5-pro",
		},
		"deepseek": {
			Kind:         "openai-chat",
			Name:         "DeepSeek",
			BaseURL:      "https://api.deepseek.com/v1",
			APIKeyEnv:    "DEEPSEEK_API_KEY",
			DefaultModel: "deepseek-chat",
		},
		"ollama": {
			Kind:         "openai-chat",
			Name:         "Ollama (Local)",
			BaseURL:      "http://127.0.0.1:11434/v1",
			DefaultModel: "qwen2.5-coder:14b",
		},
	}
}

// DefaultNativeAgentConfig returns default settings for SunBook's built-in Native Agent.
func DefaultNativeAgentConfig() NativeAgentConfig {
	return NativeAgentConfig{
		DefaultMode:         "auto",
		CompactionThreshold: 0.80,
		SensitiveFilePolicy: "confirm",
		Providers:           DefaultNativeAgentProviders(),
	}
}

// SortedProviderIDs returns provider keys in stable UI order.
func SortedProviderIDs(providers map[string]LLMProviderConfig) []string {
	presetOrder := []string{"anthropic", "openai", "gemini", "deepseek", "ollama"}
	seen := make(map[string]bool, len(providers))
	out := make([]string, 0, len(providers))
	for _, id := range presetOrder {
		if _, ok := providers[id]; ok {
			out = append(out, id)
			seen[id] = true
		}
	}
	var custom []string
	for id := range providers {
		if !seen[id] {
			custom = append(custom, id)
		}
	}
	sort.Strings(custom)
	return append(out, custom...)
}

// ResolveProviderAPIKey returns the API key for provider id from the owner-only
// secrets file first, falling back to the configured environment variable.
func ResolveProviderAPIKey(providerID string, p LLMProviderConfig, secrets map[string]string) (key string, source string) {
	if v := strings.TrimSpace(secrets[providerID]); v != "" {
		return v, "secrets"
	}
	if envName := strings.TrimSpace(p.APIKeyEnv); envName != "" {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v, "env:" + envName
		}
	}
	return "", ""
}

// ResolveActiveNativeProvider picks the best configured provider ID and model.
// Preference: explicit DefaultProvider -> first provider with a resolved API key ->
// local ollama -> first enabled provider.
func ResolveActiveNativeProvider(na NativeAgentConfig, secrets map[string]string) (providerID string, p LLMProviderConfig, model string) {
	providers := na.Providers
	if len(providers) == 0 {
		providers = DefaultNativeAgentProviders()
	}
	pickModel := func(id string, cfg LLMProviderConfig) string {
		if id == na.DefaultProvider && strings.TrimSpace(na.DefaultModel) != "" {
			return strings.TrimSpace(na.DefaultModel)
		}
		if strings.TrimSpace(cfg.DefaultModel) != "" {
			return strings.TrimSpace(cfg.DefaultModel)
		}
		if len(cfg.Models) > 0 && strings.TrimSpace(cfg.Models[0].ID) != "" {
			return strings.TrimSpace(cfg.Models[0].ID)
		}
		return ""
	}
	if id := strings.TrimSpace(na.DefaultProvider); id != "" {
		if cfg, ok := providers[id]; ok && !cfg.Disabled {
			return id, cfg, pickModel(id, cfg)
		}
	}
	order := SortedProviderIDs(providers)
	for _, id := range order {
		cfg := providers[id]
		if cfg.Disabled {
			continue
		}
		if key, _ := ResolveProviderAPIKey(id, cfg, secrets); key != "" {
			return id, cfg, pickModel(id, cfg)
		}
	}
	if cfg, ok := providers["ollama"]; ok && !cfg.Disabled {
		return "ollama", cfg, pickModel("ollama", cfg)
	}
	for _, id := range order {
		cfg := providers[id]
		if !cfg.Disabled {
			return id, cfg, pickModel(id, cfg)
		}
	}
	return "", LLMProviderConfig{}, ""
}

// ValidateEndpointURL validates an HTTP(S) provider or MCP endpoint URL.
func ValidateEndpointURL(raw string, field string) error {
	return validateEndpointURL(raw, field)
}

func validateEndpointURL(raw string, field string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%s: must be a valid HTTP(S) URL without credentials or fragments", field)
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%s: invalid port %q", field, port)
		}
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "http" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return fmt.Errorf("%s: remote endpoints must use HTTPS (plain HTTP is allowed only for localhost/loopback)", field)
	}
	return nil
}

// ValidProviderKind reports whether kind is a supported LLM API adapter.
func ValidProviderKind(kind string) bool {
	return isValidProviderKind(kind)
}

func isValidProviderKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "anthropic", "openai-chat", "openai-responses", "gemini":
		return true
	}
	return false
}

func (c *Config) normalizeNativeAgent() error {
	na := &c.NativeAgent
	if na.Providers == nil {
		na.Providers = DefaultNativeAgentProviders()
	}
	for id, p := range na.Providers {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("nativeAgent.providers: empty provider key")
		}
		p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
		if !p.Disabled && !isValidProviderKind(p.Kind) {
			return fmt.Errorf("nativeAgent.providers.%s: kind must be anthropic, openai-chat, openai-responses, or gemini", id)
		}
		if err := validateEndpointURL(p.BaseURL, fmt.Sprintf("nativeAgent.providers.%s.baseURL", id)); err != nil {
			return err
		}
		if p.TimeoutSec < 0 || p.TimeoutSec > 600 {
			return fmt.Errorf("nativeAgent.providers.%s: timeoutSec must be between 0 and 600", id)
		}
		if p.ContextWindow != 0 && (p.ContextWindow < 8192 || p.ContextWindow > 2000000) {
			return fmt.Errorf("nativeAgent.providers.%s: contextWindow must be between 8192 and 2000000", id)
		}
		if p.MaxOutputTokens != 0 && (p.MaxOutputTokens < 256 || p.MaxOutputTokens > 200000) {
			return fmt.Errorf("nativeAgent.providers.%s: maxOutputTokens must be between 256 and 200000", id)
		}
		for _, mc := range p.Models {
			if mc.ContextWindow != 0 && (mc.ContextWindow < 8192 || mc.ContextWindow > 2000000) {
				return fmt.Errorf("nativeAgent.providers.%s.models.%s: contextWindow must be between 8192 and 2000000", id, mc.ID)
			}
			if mc.MaxOutputTokens != 0 && (mc.MaxOutputTokens < 256 || mc.MaxOutputTokens > 200000) {
				return fmt.Errorf("nativeAgent.providers.%s.models.%s: maxOutputTokens must be between 256 and 200000", id, mc.ID)
			}
		}
		if p.APIKeyEnv != "" && strings.ContainsAny(p.APIKeyEnv, "=\x00 \t\r\n") {
			return fmt.Errorf("nativeAgent.providers.%s: invalid apiKeyEnv %q", id, p.APIKeyEnv)
		}
		for hk, hv := range p.Headers {
			if strings.TrimSpace(hk) == "" || strings.ContainsAny(hk, "\r\n\x00:") || strings.ContainsAny(hv, "\r\n\x00") {
				return fmt.Errorf("nativeAgent.providers.%s: invalid header %q", id, hk)
			}
		}
		na.Providers[id] = p
	}
	if normMode, ok := NormalizeAgentMode(na.DefaultMode); ok {
		na.DefaultMode = normMode
	} else {
		return fmt.Errorf("nativeAgent.defaultMode must be auto, plan, bypass, ask, or review")
	}
	if na.ContextWindow != 0 && (na.ContextWindow < 8192 || na.ContextWindow > 2000000) {
		return fmt.Errorf("nativeAgent.contextWindow must be between 8192 and 2000000")
	}
	if na.MaxOutputTokens != 0 && (na.MaxOutputTokens < 256 || na.MaxOutputTokens > 200000) {
		return fmt.Errorf("nativeAgent.maxOutputTokens must be between 256 and 200000")
	}
	switch strings.ToLower(strings.TrimSpace(na.ReasoningEffort)) {
	case "", "low", "medium", "high", "max":
		na.ReasoningEffort = strings.ToLower(strings.TrimSpace(na.ReasoningEffort))
	default:
		return fmt.Errorf("nativeAgent.reasoningEffort must be low, medium, high, or max")
	}
	if na.MaxStepsPerTurn < 0 || na.MaxStepsPerTurn > MaxStepsPerTurnLimit {
		return fmt.Errorf("nativeAgent.maxStepsPerTurn must be between 0 (unlimited) and %d", MaxStepsPerTurnLimit)
	}
	if na.MaxCostUSDPerTurn < 0 || na.MaxCostUSDPerTurn > 1000 {
		return fmt.Errorf("nativeAgent.maxCostUSDPerTurn must be between 0 and 1000")
	}
	if na.CompactionThreshold != 0 && (na.CompactionThreshold < 0.40 || na.CompactionThreshold > 0.95) {
		return fmt.Errorf("nativeAgent.compactionThreshold must be between 0.40 and 0.95")
	}
	switch strings.ToLower(strings.TrimSpace(na.SensitiveFilePolicy)) {
	case "", "confirm", "block", "allow":
	default:
		return fmt.Errorf("nativeAgent.sensitiveFilePolicy must be confirm, block, or allow")
	}
	if na.PermissionTimeoutSec < 0 || na.PermissionTimeoutSec > 3600 {
		return fmt.Errorf("nativeAgent.permissionTimeoutSec must be between 0 and 3600")
	}
	for i, h := range na.Hooks {
		switch h.Event {
		case "PreToolUse", "PostToolUse", "PostEdit", "Stop":
		default:
			return fmt.Errorf("nativeAgent.hooks[%d]: event must be PreToolUse, PostToolUse, PostEdit, or Stop", i)
		}
		if !h.Disabled && strings.TrimSpace(h.Command) == "" {
			return fmt.Errorf("nativeAgent.hooks[%d]: command is required", i)
		}
		if h.TimeoutSec < 0 || h.TimeoutSec > 120 {
			return fmt.Errorf("nativeAgent.hooks[%d]: timeoutSec must be between 0 and 120", i)
		}
	}
	if !ValidThinkingDisplay(na.UI.ThinkingDisplay) {
		return fmt.Errorf("nativeAgent.ui.thinkingDisplay must be stream_collapse, collapsed, or expanded")
	}
	na.UI.ThinkingDisplay = strings.ToLower(strings.TrimSpace(na.UI.ThinkingDisplay))
	for id, m := range na.MCPServers {
		if err := ValidateMCPServerConfig(id, m); err != nil {
			return err
		}
	}
	return nil
}

// ValidateMCPServerConfig checks one MCP server entry for structural and URL safety.
func ValidateMCPServerConfig(id string, m MCPServerConfig) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("nativeAgent.mcpServers: empty server key")
	}
	tr := m.EffectiveTransport()
	if !m.Disabled {
		if tr == "http" {
			if strings.TrimSpace(m.URL) == "" {
				return fmt.Errorf("nativeAgent.mcpServers.%s: url is required for http transport", id)
			}
			if err := validateEndpointURL(m.URL, fmt.Sprintf("nativeAgent.mcpServers.%s.url", id)); err != nil {
				return err
			}
		} else if strings.TrimSpace(m.Command) == "" {
			return fmt.Errorf("nativeAgent.mcpServers.%s: command is required for stdio transport", id)
		}
	}
	if m.TimeoutSec < 0 || m.TimeoutSec > 300 {
		return fmt.Errorf("nativeAgent.mcpServers.%s: timeoutSec must be between 0 and 300", id)
	}
	for k, v := range m.Env {
		if strings.TrimSpace(k) == "" || strings.ContainsAny(k, "=\x00\r\n") || strings.ContainsRune(v, 0) {
			return fmt.Errorf("nativeAgent.mcpServers.%s: invalid env key %q", id, k)
		}
	}
	for hk, hv := range m.Headers {
		if strings.TrimSpace(hk) == "" || strings.ContainsAny(hk, "\r\n\x00:") || strings.ContainsAny(hv, "\r\n\x00") {
			return fmt.Errorf("nativeAgent.mcpServers.%s: invalid header %q", id, hk)
		}
	}
	return nil
}

// DiscoveredMCPServer represents an MCP server declaration together with its config source.
type DiscoveredMCPServer struct {
	ID           string
	Source       string // "global" | "workspace:.sunbook/mcp.json" | "workspace:.mcp.json"
	BindingScope string // canonical workspace identity for non-global entries (empty for global)
	Config       MCPServerConfig
	Error        string
}

// EffectiveSource returns the normalized config source ("global" when empty).
func (d DiscoveredMCPServer) EffectiveSource() string {
	s := strings.TrimSpace(d.Source)
	if s == "" {
		return "global"
	}
	return s
}

// EffectiveBindingScope returns the scope binding key (always empty for global entries).
func (d DiscoveredMCPServer) EffectiveBindingScope() string {
	if d.EffectiveSource() == "global" {
		return ""
	}
	return strings.TrimSpace(d.BindingScope)
}

// MCPTargetIdentity returns a deterministic canonical description of an MCP server's
// connection target: normalized HTTP(S) URL for http transport, or command + args + workDir
// for stdio transport.
func MCPTargetIdentity(cfg MCPServerConfig) string {
	if cfg.EffectiveTransport() == "http" {
		raw := strings.TrimSpace(cfg.URL)
		if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
			scheme := strings.ToLower(u.Scheme)
			host := strings.ToLower(u.Hostname())
			port := u.Port()
			if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
				port = ""
			}
			hostPort := host
			if strings.Contains(host, ":") {
				hostPort = "[" + host + "]"
			}
			if port != "" {
				hostPort += ":" + port
			}
			out := "http:" + scheme + "://" + hostPort + u.EscapedPath()
			if u.RawQuery != "" {
				out += "?" + u.RawQuery
			}
			return out
		}
		return "http:" + raw
	}
	args := cfg.Args
	if args == nil {
		args = []string{}
	}
	b, _ := json.Marshal(struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}{
		Command: strings.TrimSpace(cfg.Command),
		Args:    args,
	})
	return "stdio:" + string(b)
}

// MCPSecretBindingKey returns the deterministic binding key tying saved MCP credentials
// to a specific server ID, config source, workspace scope (for non-global entries), and
// connection target (URL or stdio command/args/workDir).
func MCPSecretBindingKey(entry DiscoveredMCPServer) string {
	b, _ := json.Marshal(struct {
		ID     string `json:"id"`
		Source string `json:"source"`
		Scope  string `json:"scope,omitempty"`
		Target string `json:"target"`
	}{
		ID:     strings.TrimSpace(entry.ID),
		Source: entry.EffectiveSource(),
		Scope:  entry.EffectiveBindingScope(),
		Target: MCPTargetIdentity(entry.Config),
	})
	sum := sha256.Sum256(b)
	return "v1:" + hex.EncodeToString(sum[:16])
}

// BoundMCPSecret stores owner-only MCP credentials bound to a specific server ID,
// config source, workspace scope, and connection target. If the server is overridden
// by another config source or its connection target changes, the binding no longer
// matches and saved credentials are withheld until re-bound.
type BoundMCPSecret struct {
	ServerID string            `json:"serverId"`
	Source   string            `json:"source"`
	Scope    string            `json:"scope,omitempty"`
	Target   string            `json:"target"`
	Secrets  map[string]string `json:"secrets,omitempty"`
}

// ResolveBoundMCPSecrets returns a cloned copy of credentials bound to entry's exact
// (ID, source, workspace scope, connection target). When no exact match exists but
// another bound credential record exists for the same ServerID, rebindRequired is true.
func ResolveBoundMCPSecrets(entry DiscoveredMCPServer, store map[string]BoundMCPSecret) (secrets map[string]string, rebindRequired bool) {
	if len(store) == 0 || strings.TrimSpace(entry.ID) == "" {
		return nil, false
	}
	key := MCPSecretBindingKey(entry)
	wantSource := entry.EffectiveSource()
	wantScope := entry.EffectiveBindingScope()
	wantTarget := MCPTargetIdentity(entry.Config)
	if rec, ok := store[key]; ok {
		if rec.ServerID == entry.ID &&
			rec.Source == wantSource &&
			rec.Scope == wantScope &&
			rec.Target == wantTarget &&
			len(rec.Secrets) > 0 {
			out := make(map[string]string, len(rec.Secrets))
			for k, v := range rec.Secrets {
				out[k] = v
			}
			return out, false
		}
	}
	for _, rec := range store {
		if rec.ServerID == entry.ID && len(rec.Secrets) > 0 {
			return nil, true
		}
	}
	return nil, false
}

// SetBoundMCPSecret stores secretKey=secretVal bound to entry's current source and target.
func SetBoundMCPSecret(store map[string]BoundMCPSecret, entry DiscoveredMCPServer, secretKey, secretVal string) map[string]BoundMCPSecret {
	if store == nil {
		store = make(map[string]BoundMCPSecret)
	}
	key := MCPSecretBindingKey(entry)
	rec := store[key]
	rec.ServerID = strings.TrimSpace(entry.ID)
	rec.Source = entry.EffectiveSource()
	rec.Scope = entry.EffectiveBindingScope()
	rec.Target = MCPTargetIdentity(entry.Config)
	nextSecrets := make(map[string]string, len(rec.Secrets)+1)
	for k, v := range rec.Secrets {
		nextSecrets[k] = v
	}
	nextSecrets[strings.TrimSpace(secretKey)] = strings.TrimSpace(secretVal)
	rec.Secrets = nextSecrets
	store[key] = rec
	return store
}

// DeleteBoundMCPSecret removes credentials bound specifically to entry's source and target.
func DeleteBoundMCPSecret(store map[string]BoundMCPSecret, entry DiscoveredMCPServer) {
	if store == nil {
		return
	}
	delete(store, MCPSecretBindingKey(entry))
}

// CloneMCPServerConfig returns a deep copy of m with independent slices and maps.
func CloneMCPServerConfig(m MCPServerConfig) MCPServerConfig {
	out := m
	if len(m.Args) > 0 {
		out.Args = append([]string(nil), m.Args...)
	} else {
		out.Args = nil
	}
	if len(m.Env) > 0 {
		out.Env = make(map[string]string, len(m.Env))
		for k, v := range m.Env {
			out.Env[k] = v
		}
	} else {
		out.Env = nil
	}
	if len(m.Headers) > 0 {
		out.Headers = make(map[string]string, len(m.Headers))
		for k, v := range m.Headers {
			out.Headers[k] = v
		}
	} else {
		out.Headers = nil
	}
	return out
}

// CloneMCPServersMap returns a deep copy of an MCP server configuration map.
func CloneMCPServersMap(m map[string]MCPServerConfig) map[string]MCPServerConfig {
	if m == nil {
		return nil
	}
	out := make(map[string]MCPServerConfig, len(m))
	for id, cfg := range m {
		out[id] = CloneMCPServerConfig(cfg)
	}
	return out
}

// CloneNativeAgentConfig returns a deep copy of na safe to pass across goroutines.
func CloneNativeAgentConfig(na NativeAgentConfig) NativeAgentConfig {
	out := na
	cloneBool := func(p *bool) *bool {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	out.Enabled = cloneBool(na.Enabled)
	out.AutoCompact = cloneBool(na.AutoCompact)
	out.AutoLSPVerify = cloneBool(na.AutoLSPVerify)
	out.EnableRepoMap = cloneBool(na.EnableRepoMap)
	out.RequireCommandPermission = cloneBool(na.RequireCommandPermission)
	out.UI.ShowToolArgs = cloneBool(na.UI.ShowToolArgs)
	out.UI.ShowTimestamps = cloneBool(na.UI.ShowTimestamps)
	if na.Providers != nil {
		out.Providers = make(map[string]LLMProviderConfig, len(na.Providers))
		for id, p := range na.Providers {
			cp := p
			if len(p.Models) > 0 {
				cp.Models = append([]ModelConfig(nil), p.Models...)
				for i := range cp.Models {
					if cp.Models[i].SupportsThinking != nil {
						v := *cp.Models[i].SupportsThinking
						cp.Models[i].SupportsThinking = &v
					}
					if cp.Models[i].SupportsTools != nil {
						v := *cp.Models[i].SupportsTools
						cp.Models[i].SupportsTools = &v
					}
				}
			} else {
				cp.Models = nil
			}
			if len(p.Headers) > 0 {
				cp.Headers = make(map[string]string, len(p.Headers))
				for hk, hv := range p.Headers {
					cp.Headers[hk] = hv
				}
			} else {
				cp.Headers = nil
			}
			out.Providers[id] = cp
		}
	}
	if len(na.Hooks) > 0 {
		out.Hooks = make([]AgentHookConfig, len(na.Hooks))
		for i, h := range na.Hooks {
			cp := h
			if len(h.Args) > 0 {
				cp.Args = append([]string(nil), h.Args...)
			} else {
				cp.Args = nil
			}
			out.Hooks[i] = cp
		}
	} else {
		out.Hooks = nil
	}
	out.MCPServers = CloneMCPServersMap(na.MCPServers)
	if len(na.Skills.ExtraDirs) > 0 {
		out.Skills.ExtraDirs = append([]string(nil), na.Skills.ExtraDirs...)
	} else {
		out.Skills.ExtraDirs = nil
	}
	if len(na.Skills.Disabled) > 0 {
		out.Skills.Disabled = append([]string(nil), na.Skills.Disabled...)
	} else {
		out.Skills.Disabled = nil
	}
	return out
}

// CloneAgentMCPSecrets returns a deep copy of bound MCP secrets safe to pass across goroutines.
func CloneAgentMCPSecrets(m map[string]BoundMCPSecret) map[string]BoundMCPSecret {
	if m == nil {
		return nil
	}
	out := make(map[string]BoundMCPSecret, len(m))
	for k, rec := range m {
		cp := rec
		if len(rec.Secrets) > 0 {
			cp.Secrets = make(map[string]string, len(rec.Secrets))
			for sk, sv := range rec.Secrets {
				cp.Secrets[sk] = sv
			}
		} else {
			cp.Secrets = nil
		}
		out[k] = cp
	}
	return out
}

// IsLocalFolderTrusted reports whether local directory dir matches or lies inside
// any local folder recorded in trustedFolders (matching TUI workspace trust semantics).
func IsLocalFolderTrusted(trustedFolders []string, dir string) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" || strings.HasPrefix(dir, "ssh://") || len(trustedFolders) == 0 {
		return false
	}
	canon := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		p = filepath.Clean(p)
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = filepath.Clean(real)
		}
		return p
	}
	target := canon(dir)
	for _, tf := range trustedFolders {
		tf = strings.TrimSpace(tf)
		if tf == "" || strings.HasPrefix(tf, "ssh://") {
			continue
		}
		base := canon(tf)
		rel, err := filepath.Rel(base, target)
		if err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
			return true
		}
	}
	return false
}

// ParseMCPConfigFile parses a project-level .mcp.json or .sunbook/mcp.json file.
// It accepts standard {"mcpServers": {...}} (and falls back to {"servers": {...}}).
func ParseMCPConfigFile(data []byte, source string) ([]DiscoveredMCPServer, error) {
	var raw struct {
		MCPServers map[string]MCPServerConfig `json:"mcpServers"`
		Servers    map[string]MCPServerConfig `json:"servers"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", source, err)
	}
	entries := raw.MCPServers
	if len(entries) == 0 && len(raw.Servers) > 0 {
		entries = raw.Servers
	}
	if len(entries) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]DiscoveredMCPServer, 0, len(ids))
	for _, id := range ids {
		cfg := entries[id]
		item := DiscoveredMCPServer{
			ID:     id,
			Source: source,
			Config: cfg,
		}
		if err := ValidateMCPServerConfig(id, cfg); err != nil {
			item.Error = err.Error()
		}
		out = append(out, item)
	}
	return out, nil
}

// MergeMCPServers merges global config.json MCP servers with workspace-discovered
// entries in deterministic order. Later entries override earlier ones by server ID.
func MergeMCPServers(global map[string]MCPServerConfig, workspace ...[]DiscoveredMCPServer) []DiscoveredMCPServer {
	byID := make(map[string]DiscoveredMCPServer, len(global))
	for id, cfg := range global {
		entry := DiscoveredMCPServer{
			ID:     id,
			Source: "global",
			Config: cfg,
		}
		if err := ValidateMCPServerConfig(id, cfg); err != nil {
			entry.Error = err.Error()
		}
		byID[id] = entry
	}
	for _, list := range workspace {
		for _, item := range list {
			if strings.TrimSpace(item.ID) == "" {
				continue
			}
			byID[item.ID] = item
		}
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]DiscoveredMCPServer, 0, len(ids))
	for _, id := range ids {
		out = append(out, byID[id])
	}
	return out
}

// AgentSecretsBundle holds owner-only credentials stored in .agent-secrets.json (0600).
type AgentSecretsBundle struct {
	Providers  map[string]string         `json:"providers,omitempty"`
	MCPSecrets map[string]BoundMCPSecret `json:"mcpSecrets,omitempty"`
}

// AgentSecretsPath returns the owner-only sidecar file storing Native Agent API keys.
func AgentSecretsPath(configPath string) string {
	return configPath + ".agent-secrets.json"
}

// LoadAllAgentSecrets reads provider API keys and bound MCP server secrets from the owner-only sidecar file.
func LoadAllAgentSecrets(configPath string) (AgentSecretsBundle, error) {
	if strings.TrimSpace(configPath) == "" {
		return AgentSecretsBundle{}, nil
	}
	data, err := os.ReadFile(AgentSecretsPath(configPath))
	if os.IsNotExist(err) {
		return AgentSecretsBundle{}, nil
	}
	if err != nil {
		return AgentSecretsBundle{}, fmt.Errorf("read agent secrets: %w", err)
	}
	var raw struct {
		Providers  map[string]string          `json:"providers,omitempty"`
		MCPSecrets map[string]json.RawMessage `json:"mcpSecrets,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return AgentSecretsBundle{}, fmt.Errorf("invalid agent secrets file")
	}
	bundle := AgentSecretsBundle{
		Providers: raw.Providers,
	}
	if len(raw.MCPSecrets) > 0 {
		bundle.MCPSecrets = make(map[string]BoundMCPSecret, len(raw.MCPSecrets))
		for k, item := range raw.MCPSecrets {
			var rec BoundMCPSecret
			if err := json.Unmarshal(item, &rec); err != nil {
				// Ignore legacy/unbound records rather than leaking credentials across sources/targets.
				continue
			}
			rec.ServerID = strings.TrimSpace(rec.ServerID)
			rec.Source = strings.TrimSpace(rec.Source)
			rec.Scope = strings.TrimSpace(rec.Scope)
			rec.Target = strings.TrimSpace(rec.Target)
			if rec.ServerID == "" || rec.Source == "" || rec.Target == "" || len(rec.Secrets) == 0 {
				continue
			}
			bundle.MCPSecrets[k] = rec
		}
		if len(bundle.MCPSecrets) == 0 {
			bundle.MCPSecrets = nil
		}
	}
	return bundle, nil
}

// SaveAllAgentSecrets atomically writes provider API keys and bound MCP server secrets with 0600 permissions.
func SaveAllAgentSecrets(configPath string, bundle AgentSecretsBundle) error {
	cleanedProviders := make(map[string]string, len(bundle.Providers))
	for k, v := range bundle.Providers {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" || v == "" {
			continue
		}
		if strings.ContainsAny(v, "\r\n\x00") || len(v) > 4096 {
			return fmt.Errorf("invalid API key for provider %q", k)
		}
		cleanedProviders[k] = v
	}
	cleanedMCP := make(map[string]BoundMCPSecret, len(bundle.MCPSecrets))
	for bindKey, rec := range bundle.MCPSecrets {
		bindKey = strings.TrimSpace(bindKey)
		rec.ServerID = strings.TrimSpace(rec.ServerID)
		rec.Source = strings.TrimSpace(rec.Source)
		rec.Scope = strings.TrimSpace(rec.Scope)
		rec.Target = strings.TrimSpace(rec.Target)
		if bindKey == "" || rec.ServerID == "" || rec.Source == "" || rec.Target == "" || len(rec.Secrets) == 0 {
			continue
		}
		sub := make(map[string]string, len(rec.Secrets))
		for hk, hv := range rec.Secrets {
			hk = strings.TrimSpace(hk)
			hv = strings.TrimSpace(hv)
			if hk == "" || hv == "" {
				continue
			}
			if strings.ContainsAny(hk, "\r\n\x00") || strings.ContainsAny(hv, "\r\n\x00") || len(hv) > 4096 {
				return fmt.Errorf("invalid secret %q for MCP server %q", hk, rec.ServerID)
			}
			sub[hk] = hv
		}
		if len(sub) > 0 {
			rec.Secrets = sub
			cleanedMCP[bindKey] = rec
		}
	}
	changes := map[string]any{
		"providers":  cleanedProviders,
		"mcpSecrets": cleanedMCP,
	}
	return saveSettingsMode(AgentSecretsPath(configPath), changes, true)
}

// LoadAgentSecrets reads provider API keys from the owner-only sidecar file.
func LoadAgentSecrets(configPath string) (map[string]string, error) {
	bundle, err := LoadAllAgentSecrets(configPath)
	if err != nil {
		return nil, err
	}
	return bundle.Providers, nil
}

// SaveAgentSecrets atomically writes provider API keys with 0600 permissions while preserving mcpSecrets.
func SaveAgentSecrets(configPath string, secrets map[string]string) error {
	existing, _ := LoadAllAgentSecrets(configPath)
	return SaveAllAgentSecrets(configPath, AgentSecretsBundle{
		Providers:  secrets,
		MCPSecrets: existing.MCPSecrets,
	})
}

// SaveAgentMCPSecrets atomically writes bound MCP secrets with 0600 permissions while preserving provider API keys.
func SaveAgentMCPSecrets(configPath string, mcpSecrets map[string]BoundMCPSecret) error {
	existing, _ := LoadAllAgentSecrets(configPath)
	return SaveAllAgentSecrets(configPath, AgentSecretsBundle{
		Providers:  existing.Providers,
		MCPSecrets: mcpSecrets,
	})
}

// SaveNativeAgent persists the non-secret nativeAgent configuration atomically.
func SaveNativeAgent(configPath string, na NativeAgentConfig) error {
	return saveSettings(configPath, map[string]any{"nativeAgent": na})
}
