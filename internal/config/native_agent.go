package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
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
	Kind          string            `json:"kind"` // "anthropic" | "openai-chat" | "openai-responses" | "gemini"
	Name          string            `json:"name,omitempty"`
	BaseURL       string            `json:"baseURL,omitempty"`
	APIKeyEnv     string            `json:"apiKeyEnv,omitempty"`
	DefaultModel  string            `json:"defaultModel,omitempty"`
	Models        []ModelConfig     `json:"models,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
	UseSSHNetwork bool              `json:"useSSHNetwork,omitempty"`
	TimeoutSec    int               `json:"timeoutSec,omitempty"`
	Disabled      bool              `json:"disabled,omitempty"`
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
	DefaultMode              string                       `json:"defaultMode,omitempty"` // "code" | "plan" | "ask" | "review"
	ReasoningEffort          string                       `json:"reasoningEffort,omitempty"`
	MaxStepsPerTurn          int                          `json:"maxStepsPerTurn,omitempty"`
	MaxCostUSDPerTurn        float64                      `json:"maxCostUSDPerTurn,omitempty"`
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

func (n NativeAgentConfig) IsEnabled() bool {
	return n.Enabled == nil || *n.Enabled
}

func (n NativeAgentConfig) EffectiveMode() string {
	switch strings.ToLower(strings.TrimSpace(n.DefaultMode)) {
	case "plan", "ask", "review":
		return strings.ToLower(strings.TrimSpace(n.DefaultMode))
	default:
		return "code"
	}
}

func (n NativeAgentConfig) EffectiveMaxSteps() int {
	if n.MaxStepsPerTurn <= 0 {
		return 30
	}
	if n.MaxStepsPerTurn > 100 {
		return 100
	}
	return n.MaxStepsPerTurn
}

func (n NativeAgentConfig) EffectiveCompactionThreshold() float64 {
	if n.CompactionThreshold <= 0 {
		return 0.78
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
		DefaultMode:         "code",
		MaxStepsPerTurn:     30,
		CompactionThreshold: 0.78,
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
	switch strings.ToLower(strings.TrimSpace(na.DefaultMode)) {
	case "", "code", "plan", "ask", "review":
		na.DefaultMode = strings.ToLower(strings.TrimSpace(na.DefaultMode))
	default:
		return fmt.Errorf("nativeAgent.defaultMode must be code, plan, ask, or review")
	}
	switch strings.ToLower(strings.TrimSpace(na.ReasoningEffort)) {
	case "", "low", "medium", "high", "max":
		na.ReasoningEffort = strings.ToLower(strings.TrimSpace(na.ReasoningEffort))
	default:
		return fmt.Errorf("nativeAgent.reasoningEffort must be low, medium, high, or max")
	}
	if na.MaxStepsPerTurn < 0 || na.MaxStepsPerTurn > 100 {
		return fmt.Errorf("nativeAgent.maxStepsPerTurn must be between 0 and 100")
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
	ID     string
	Source string // "global" | "workspace:.sunbook/mcp.json" | "workspace:.mcp.json"
	Config MCPServerConfig
	Error  string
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
	Providers  map[string]string            `json:"providers,omitempty"`
	MCPSecrets map[string]map[string]string `json:"mcpSecrets,omitempty"`
}

// AgentSecretsPath returns the owner-only sidecar file storing Native Agent API keys.
func AgentSecretsPath(configPath string) string {
	return configPath + ".agent-secrets.json"
}

// LoadAllAgentSecrets reads provider API keys and MCP server secrets from the owner-only sidecar file.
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
	var payload AgentSecretsBundle
	if err := json.Unmarshal(data, &payload); err != nil {
		return AgentSecretsBundle{}, fmt.Errorf("invalid agent secrets file")
	}
	return payload, nil
}

// SaveAllAgentSecrets atomically writes provider API keys and MCP server secrets with 0600 permissions.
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
	cleanedMCP := make(map[string]map[string]string, len(bundle.MCPSecrets))
	for srvID, kv := range bundle.MCPSecrets {
		srvID = strings.TrimSpace(srvID)
		if srvID == "" || len(kv) == 0 {
			continue
		}
		sub := make(map[string]string, len(kv))
		for hk, hv := range kv {
			hk = strings.TrimSpace(hk)
			hv = strings.TrimSpace(hv)
			if hk == "" || hv == "" {
				continue
			}
			if strings.ContainsAny(hk, "\r\n\x00") || strings.ContainsAny(hv, "\r\n\x00") || len(hv) > 4096 {
				return fmt.Errorf("invalid secret %q for MCP server %q", hk, srvID)
			}
			sub[hk] = hv
		}
		if len(sub) > 0 {
			cleanedMCP[srvID] = sub
		}
	}
	changes := map[string]any{
		"providers": cleanedProviders,
	}
	if len(cleanedMCP) > 0 {
		changes["mcpSecrets"] = cleanedMCP
	} else {
		changes["mcpSecrets"] = map[string]map[string]string{}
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

// SaveAgentMCPSecrets atomically writes MCP secrets with 0600 permissions while preserving provider API keys.
func SaveAgentMCPSecrets(configPath string, mcpSecrets map[string]map[string]string) error {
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
