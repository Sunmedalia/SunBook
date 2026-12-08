package server

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"sunbook/internal/remote/protocol"
	"sunbook/internal/workspace"
)

const portProbeCacheTTL = 2 * time.Second

type portProbeCache struct {
	mu      sync.Mutex
	entries map[bool]cachedPortProbe
}

type cachedPortProbe struct {
	at  time.Time
	res protocol.NetListPortsResult
}

func newPortProbeCache() *portProbeCache {
	return &portProbeCache{entries: make(map[bool]cachedPortProbe)}
}

func (c *portProbeCache) list(ctx context.Context, includeSystem bool) protocol.NetListPortsResult {
	now := time.Now()
	c.mu.Lock()
	if ent, ok := c.entries[includeSystem]; ok && now.Sub(ent.at) < portProbeCacheTTL {
		res := ent.res
		res.Ports = append([]workspace.RemoteListeningPort(nil), ent.res.Ports...)
		c.mu.Unlock()
		return res
	}
	c.mu.Unlock()

	res := detectListeningPorts(ctx, includeSystem)
	res.Ports = normalizeListeningPorts(res.Ports, includeSystem)

	c.mu.Lock()
	c.entries[includeSystem] = cachedPortProbe{
		at: time.Now(),
		res: protocol.NetListPortsResult{
			Ports:   append([]workspace.RemoteListeningPort(nil), res.Ports...),
			Source:  res.Source,
			Limited: res.Limited,
		},
	}
	c.mu.Unlock()
	return res
}

func isSystemInfraPort(port int, proc string) bool {
	switch port {
	case 22, 53, 68, 111, 546, 547, 631, 5353:
		return true
	}
	switch strings.ToLower(strings.TrimSpace(proc)) {
	case "sshd", "systemd-resolved", "dnsmasq", "rpcbind", "cupsd", "avahi-daemon",
		"mdnsresponder", "rapportd", "controlcenter", "airplayxpchelper", "sharingd":
		return true
	}
	return false
}

func bindAddrPreference(addr string) int {
	switch addr {
	case "127.0.0.1":
		return 4
	case "0.0.0.0":
		return 3
	case "::1":
		return 2
	case "::":
		return 1
	default:
		if strings.Contains(addr, ".") {
			return 3
		}
		return 1
	}
}

func normalizeListeningPorts(raw []workspace.RemoteListeningPort, includeSystem bool) []workspace.RemoteListeningPort {
	if len(raw) == 0 {
		return nil
	}
	byPort := make(map[int]workspace.RemoteListeningPort, len(raw))
	for _, p := range raw {
		if p.Port < 1 || p.Port > 65535 {
			continue
		}
		if !includeSystem && isSystemInfraPort(p.Port, p.Process) {
			continue
		}
		existing, ok := byPort[p.Port]
		if !ok {
			byPort[p.Port] = p
			continue
		}
		// Deduplicate dual-stack sockets (e.g. 0.0.0.0:3000 + [::]:3000), preferring
		// IPv4 / loopback addresses while retaining ownership and process identity.
		merged := existing
		if bindAddrPreference(p.BindAddress) > bindAddrPreference(existing.BindAddress) {
			merged.BindAddress = p.BindAddress
			merged.Protocol = p.Protocol
		}
		merged.OwnedBySelf = existing.OwnedBySelf || p.OwnedBySelf
		if merged.PID == 0 && p.PID > 0 {
			merged.PID = p.PID
		}
		if merged.Process == "" && p.Process != "" {
			merged.Process = p.Process
		}
		byPort[p.Port] = merged
	}
	out := make([]workspace.RemoteListeningPort, 0, len(byPort))
	for _, p := range byPort {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OwnedBySelf != out[j].OwnedBySelf {
			return out[i].OwnedBySelf
		}
		return out[i].Port < out[j].Port
	})
	return out
}
