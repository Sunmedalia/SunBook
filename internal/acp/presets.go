package acp

import (
	"context"
	"sort"
	"strings"
	"time"

	"sunbook/internal/config"
)

// AgentLaunch describes the resolved executable, arguments, and environment for
// launching an ACP agent (either directly from PATH or via an automatic fallback
// such as a renamed official binary or npx package).
type AgentLaunch struct {
	Command        string
	Args           []string
	Env            map[string]string
	ResolvedPath   string
	Available      bool
	ViaFallback    bool
	FallbackNote   string
	InstallHint    string
	MinInitTimeout time.Duration
}

// AgentDescriptor pairs an agent config ID with its normalized configuration
// and optional host binary availability probe result.
type AgentDescriptor struct {
	ID           string
	Name         string
	Config       config.AgentConfig
	ResolvedPath string
	Available    bool
	Launch       AgentLaunch
}

// ResolveAgents returns all enabled configured agents in deterministic preset-first order.
func ResolveAgents(agents map[string]config.AgentConfig) []AgentDescriptor {
	ids := config.SortedAgentIDs(agents)
	out := make([]AgentDescriptor, 0, len(ids))
	for _, id := range ids {
		ag := agents[id]
		if ag.Disabled || ag.Command == "" {
			continue
		}
		out = append(out, AgentDescriptor{
			ID:     id,
			Name:   ag.EffectiveName(id),
			Config: ag,
		})
	}
	return out
}

func presetLaunchSpec(id, command string) (altBins []string, npxPkg string, defaultArgs []string, installHint string) {
	lowID := strings.ToLower(strings.TrimSpace(id))
	cmd := strings.TrimSpace(command)
	switch {
	case (lowID == "claude" && (cmd == "" || cmd == "claude-agent-acp" || cmd == "claude-code-acp")) ||
		cmd == "claude-agent-acp" || cmd == "claude-code-acp":
		return []string{"claude-agent-acp", "claude-code-acp"},
			"@agentclientprotocol/claude-agent-acp",
			nil,
			"npm install -g @agentclientprotocol/claude-agent-acp"
	case (lowID == "codex" && (cmd == "" || cmd == "codex-acp")) || cmd == "codex-acp":
		return []string{"codex-acp"},
			"@agentclientprotocol/codex-acp",
			nil,
			"npm install -g @agentclientprotocol/codex-acp"
	case (lowID == "gemini" && (cmd == "" || cmd == "gemini")) || cmd == "gemini":
		return []string{"gemini"},
			"@google/gemini-cli",
			[]string{"--experimental-acp"},
			"npm install -g @google/gemini-cli"
	case lowID == "opencode" || cmd == "opencode":
		return nil, "", nil, "brew install opencode (or npm install -g opencode-ai)"
	case lowID == "goose" || cmd == "goose":
		return nil, "", nil, "brew install block-goose-cli"
	default:
		return nil, "", nil, ""
	}
}

func cloneEnvMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// ResolveAgentLaunch resolves the executable and args for an ACP agent on the
// target host using lookPath. For built-in presets whose standalone adapter
// binary is not installed globally (e.g., claude-agent-acp / legacy claude-code-acp
// or codex-acp), it checks official renamed binary aliases and falls back to
// npx --yes -- <package> when npx is available.
func ResolveAgentLaunch(ctx context.Context, id string, cfg config.AgentConfig, lookPath func(context.Context, string) (string, error)) AgentLaunch {
	cmd := strings.TrimSpace(cfg.Command)
	altBins, npxPkg, defaultArgs, installHint := presetLaunchSpec(id, cmd)

	base := AgentLaunch{
		Command:     cmd,
		Args:        append([]string(nil), cfg.Args...),
		Env:         cloneEnvMap(cfg.Env),
		InstallHint: installHint,
	}
	if lookPath == nil || cmd == "" {
		return base
	}

	// 1. Try the configured command first, then any official renamed alias binaries.
	candidates := make([]string, 0, 1+len(altBins))
	candidates = append(candidates, cmd)
	for _, alt := range altBins {
		if alt != "" && alt != cmd {
			candidates = append(candidates, alt)
		}
	}
	for i, bin := range candidates {
		if ctx != nil && ctx.Err() != nil {
			return base
		}
		if p, err := lookPath(ctx, bin); err == nil && p != "" {
			res := base
			res.Command = p
			res.ResolvedPath = p
			res.Available = true
			if i > 0 {
				res.ViaFallback = true
				res.FallbackNote = "via " + bin
			}
			return res
		}
	}

	// 2. Fall back to npx for official npm-published ACP adapters when available.
	if npxPkg != "" {
		if ctx != nil && ctx.Err() != nil {
			return base
		}
		if npxPath, err := lookPath(ctx, "npx"); err == nil && npxPath != "" {
			args := make([]string, 0, 3+len(cfg.Args)+len(defaultArgs))
			args = append(args, "--yes", "--", npxPkg)
			if len(cfg.Args) > 0 {
				args = append(args, cfg.Args...)
			} else if len(defaultArgs) > 0 {
				args = append(args, defaultArgs...)
			}
			env := cloneEnvMap(cfg.Env)
			if env == nil {
				env = make(map[string]string, 4)
			}
			for k, v := range map[string]string{
				"NPM_CONFIG_LOGLEVEL":        "error",
				"NPM_CONFIG_UPDATE_NOTIFIER": "false",
				"NPM_CONFIG_FUND":            "false",
				"NPM_CONFIG_AUDIT":           "false",
			} {
				if _, exists := env[k]; !exists {
					env[k] = v
				}
			}
			return AgentLaunch{
				Command:        npxPath,
				Args:           args,
				Env:            env,
				ResolvedPath:   npxPath,
				Available:      true,
				ViaFallback:    true,
				FallbackNote:   "via npx " + npxPkg,
				InstallHint:    installHint,
				MinInitTimeout: 90 * time.Second,
			}
		}
	}

	return base
}

// ProbeAgents checks command availability (including official aliases & npx fallbacks)
// on the target host using lookPath.
func ProbeAgents(ctx context.Context, agents map[string]config.AgentConfig, lookPath func(context.Context, string) (string, error)) []AgentDescriptor {
	list := ResolveAgents(agents)
	for i := range list {
		if ctx.Err() != nil {
			break
		}
		launch := ResolveAgentLaunch(ctx, list[i].ID, list[i].Config, lookPath)
		list[i].Launch = launch
		list[i].ResolvedPath = launch.ResolvedPath
		list[i].Available = launch.Available
	}
	rank := func(d AgentDescriptor) int {
		if !d.Available {
			return 2
		}
		if d.Launch.ViaFallback {
			return 1
		}
		return 0
	}
	sort.SliceStable(list, func(i, j int) bool {
		return rank(list[i]) < rank(list[j])
	})
	return list
}

// CapabilitiesFromConfig builds ACP ClientCapabilities from an AgentConfig.
func CapabilitiesFromConfig(ag config.AgentConfig) ClientCapabilities {
	caps := ClientCapabilities{
		Terminal: ag.TerminalEnabled(),
	}
	if ag.FSEnabled() {
		caps.FS = &FileSystemCapabilities{
			ReadTextFile:  true,
			WriteTextFile: true,
		}
	}
	return caps
}
