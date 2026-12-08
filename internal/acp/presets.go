package acp

import (
	"context"
	"sort"

	"sunbook/internal/config"
)

// AgentDescriptor pairs an agent config ID with its normalized configuration
// and optional host binary availability probe result.
type AgentDescriptor struct {
	ID           string
	Name         string
	Config       config.AgentConfig
	ResolvedPath string
	Available    bool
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

// ProbeAgents checks command availability on the target host using lookPath.
func ProbeAgents(ctx context.Context, agents map[string]config.AgentConfig, lookPath func(context.Context, string) (string, error)) []AgentDescriptor {
	list := ResolveAgents(agents)
	for i := range list {
		if ctx.Err() != nil {
			break
		}
		if lookPath != nil {
			if p, err := lookPath(ctx, list[i].Config.Command); err == nil && p != "" {
				list[i].ResolvedPath = p
				list[i].Available = true
			}
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Available != list[j].Available {
			return list[i].Available
		}
		return false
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
