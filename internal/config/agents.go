package config

import (
	"fmt"
	"sort"
	"strings"
)

// AgentConfig configures a single ACP (Agent Client Protocol) coding agent
// launched as a host-managed subprocess in trusted workspaces.
type AgentConfig struct {
	Name                      string            `json:"name,omitempty"`
	Command                   string            `json:"command"`
	Args                      []string          `json:"args,omitempty"`
	Env                       map[string]string `json:"env,omitempty"`
	InitTimeoutSec            int               `json:"initTimeoutSec,omitempty"`
	PermissionTimeoutSec      int               `json:"permissionTimeoutSec,omitempty"`
	SensitiveFilePolicy       string            `json:"sensitiveFilePolicy,omitempty"` // "confirm" (default) | "block" | "allow"
	EnableFS                  *bool             `json:"enableFS,omitempty"`
	EnableTerminal            *bool             `json:"enableTerminal,omitempty"`
	RequireTerminalPermission *bool             `json:"requireTerminalPermission,omitempty"`
	Disabled                  bool              `json:"disabled,omitempty"`
}

// EffectiveName returns the display name of the agent, falling back to id or command.
func (a AgentConfig) EffectiveName(id string) string {
	if strings.TrimSpace(a.Name) != "" {
		return strings.TrimSpace(a.Name)
	}
	if id != "" {
		return id
	}
	return a.Command
}

// EffectiveInitTimeoutSec returns the clamped ACP handshake timeout in seconds.
func (a AgentConfig) EffectiveInitTimeoutSec() int {
	sec := a.InitTimeoutSec
	if sec <= 0 {
		return 20
	}
	if sec < 5 {
		return 5
	}
	if sec > 120 {
		return 120
	}
	return sec
}

// FSEnabled reports whether the client advertises fs/read_text_file and fs/write_text_file.
func (a AgentConfig) FSEnabled() bool {
	return a.EnableFS == nil || *a.EnableFS
}

// TerminalEnabled reports whether the client advertises terminal/* capabilities.
func (a AgentConfig) TerminalEnabled() bool {
	return a.EnableTerminal == nil || *a.EnableTerminal
}

// RequiresTerminalPermission reports whether unprompted terminal/create requests
// require explicit user confirmation before executing a command.
func (a AgentConfig) RequiresTerminalPermission() bool {
	return a.RequireTerminalPermission == nil || *a.RequireTerminalPermission
}

// EffectivePermissionTimeoutSec returns the clamped permission approval wait timeout
// in seconds (default 600s = 10 minutes, range 30s..3600s).
func (a AgentConfig) EffectivePermissionTimeoutSec() int {
	sec := a.PermissionTimeoutSec
	if sec <= 0 {
		return 600
	}
	if sec < 30 {
		return 30
	}
	if sec > 3600 {
		return 3600
	}
	return sec
}

// EffectiveSensitiveFilePolicy returns "confirm", "block", or "allow".
func (a AgentConfig) EffectiveSensitiveFilePolicy() string {
	switch strings.ToLower(strings.TrimSpace(a.SensitiveFilePolicy)) {
	case "block":
		return "block"
	case "allow":
		return "allow"
	default:
		return "confirm"
	}
}

// AgentReviewConfig controls the aggregated multi-file diff review workflow
// and ACP editor context attachment defaults.
type AgentReviewConfig struct {
	AutoSaveOnReject  *bool  `json:"autoSaveOnReject,omitempty"`
	AutoAttachContext *bool  `json:"autoAttachContext,omitempty"`
	DefaultViewMode   string `json:"defaultViewMode,omitempty"` // "unified" (default) | "split"
}

// EffectiveAutoSaveOnReject reports whether rejecting a hunk on a clean open
// document immediately writes the reverted content back to disk while keeping
// the edit on the buffer undo stack.
func (r AgentReviewConfig) EffectiveAutoSaveOnReject() bool {
	return r.AutoSaveOnReject == nil || *r.AutoSaveOnReject
}

// EffectiveAutoAttachContext reports whether the ACP composer automatically
// attaches active file and selection context chips before sending a prompt.
func (r AgentReviewConfig) EffectiveAutoAttachContext() bool {
	return r.AutoAttachContext == nil || *r.AutoAttachContext
}

// EffectiveViewMode returns "unified" or "split".
func (r AgentReviewConfig) EffectiveViewMode() string {
	if r.DefaultViewMode == "split" {
		return "split"
	}
	return "unified"
}

// DefaultAgents returns built-in presets for well-known ACP-compatible CLI agents.
// None are spawned automatically; SunBook only probes availability and launches
// an agent when explicitly initiated by the user inside a trusted workspace.
func DefaultAgents() map[string]AgentConfig {
	return map[string]AgentConfig{
		"claude": {
			Name:    "Claude Code (ACP)",
			Command: "claude-agent-acp",
		},
		"gemini": {
			Name:    "Gemini CLI (ACP)",
			Command: "gemini",
			Args:    []string{"--experimental-acp"},
		},
		"codex": {
			Name:    "Codex (ACP)",
			Command: "codex-acp",
		},
		"opencode": {
			Name:    "OpenCode (ACP)",
			Command: "opencode",
			Args:    []string{"acp"},
		},
		"goose": {
			Name:    "Goose (ACP)",
			Command: "goose",
			Args:    []string{"acp"},
		},
	}
}

// SortedAgentIDs returns agent keys in a stable, user-friendly order:
// known presets first, followed by custom keys alphabetically.
func SortedAgentIDs(agents map[string]AgentConfig) []string {
	presetOrder := []string{"claude", "gemini", "codex", "opencode", "goose"}
	seen := make(map[string]bool, len(agents))
	out := make([]string, 0, len(agents))
	for _, id := range presetOrder {
		if _, ok := agents[id]; ok {
			out = append(out, id)
			seen[id] = true
		}
	}
	var custom []string
	for id := range agents {
		if !seen[id] {
			custom = append(custom, id)
		}
	}
	sort.Strings(custom)
	return append(out, custom...)
}

func (c *Config) normalizeAgents() error {
	if c.Agents == nil {
		c.Agents = DefaultAgents()
	}
	for id, ag := range c.Agents {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("agents: empty agent key")
		}
		if !ag.Disabled && strings.TrimSpace(ag.Command) == "" {
			return fmt.Errorf("agents.%s: command is required", id)
		}
		if ag.InitTimeoutSec < 0 || ag.InitTimeoutSec > 120 {
			return fmt.Errorf("agents.%s: initTimeoutSec must be between 0 and 120", id)
		}
		if ag.PermissionTimeoutSec < 0 || ag.PermissionTimeoutSec > 3600 {
			return fmt.Errorf("agents.%s: permissionTimeoutSec must be between 0 and 3600", id)
		}
		switch strings.ToLower(strings.TrimSpace(ag.SensitiveFilePolicy)) {
		case "", "confirm", "block", "allow":
		default:
			return fmt.Errorf("agents.%s: sensitiveFilePolicy must be confirm, block, or allow", id)
		}
		for k, v := range ag.Env {
			if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
				return fmt.Errorf("agents.%s: invalid env variable %q", id, k)
			}
		}
		c.Agents[id] = ag
	}
	if mode := c.AgentReview.DefaultViewMode; mode != "" && mode != "unified" && mode != "split" {
		return fmt.Errorf("agentReview.defaultViewMode must be unified or split")
	}
	if c.DefaultAgent != "" && c.DefaultAgent != NativeAgentID {
		if _, ok := c.Agents[c.DefaultAgent]; !ok {
			// Keep config load resilient if a user removed a previously saved default agent.
			c.DefaultAgent = ""
		}
	}
	return nil
}
