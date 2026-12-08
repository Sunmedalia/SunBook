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

func cloneListeningPorts(in []workspace.RemoteListeningPort) []workspace.RemoteListeningPort {
	if len(in) == 0 {
		return nil
	}
	out := make([]workspace.RemoteListeningPort, len(in))
	for i, p := range in {
		p.UID = cloneUIDPtr(p.UID)
		out[i] = p
	}
	return out
}

func (c *portProbeCache) list(ctx context.Context, includeSystem bool) protocol.NetListPortsResult {
	now := time.Now()
	c.mu.Lock()
	if ent, ok := c.entries[includeSystem]; ok && now.Sub(ent.at) < portProbeCacheTTL {
		res := ent.res
		res.Ports = cloneListeningPorts(ent.res.Ports)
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
			Ports:   cloneListeningPorts(res.Ports),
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

func normalizeBindAddress(addr, proto string) (string, string) {
	a := strings.TrimSpace(addr)
	a = strings.TrimPrefix(a, "[")
	a = strings.TrimSuffix(a, "]")
	p := strings.ToLower(strings.TrimSpace(proto))
	if a == "" || a == "*" {
		if p == "tcp6" {
			return "::", "tcp6"
		}
		return "0.0.0.0", "tcp"
	}
	if p == "" {
		if strings.Contains(a, ":") {
			p = "tcp6"
		} else {
			p = "tcp"
		}
	}
	return a, p
}

func cloneUIDPtr(uid *int) *int {
	if uid == nil {
		return nil
	}
	v := *uid
	return &v
}

func sameOptionalUID(a, b *int) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func samePortOwnership(a, b workspace.RemoteListeningPort) bool {
	return a.OwnedBySelf == b.OwnedBySelf && sameOptionalUID(a.UID, b.UID)
}

func dualStackScope(addr string) string {
	switch addr {
	case "127.0.0.1", "::1":
		return "loopback"
	case "0.0.0.0", "::":
		return "wildcard"
	default:
		return ""
	}
}

func canMergeListeningPorts(a, b workspace.RemoteListeningPort) bool {
	if a.Port != b.Port || !samePortOwnership(a, b) {
		return false
	}
	// Exact same endpoint (e.g. SO_REUSEPORT workers or duplicate lsof FDs of
	// the same owner/address).
	if strings.EqualFold(a.BindAddress, b.BindAddress) {
		return true
	}
	// Dual-stack pair (0.0.0.0 + :: or 127.0.0.1 + ::1) may ONLY be collapsed
	// when both sockets are confirmed to belong to the exact same PID and owner.
	if a.PID <= 0 || a.PID != b.PID {
		return false
	}
	sa := dualStackScope(a.BindAddress)
	return sa != "" && sa == dualStackScope(b.BindAddress)
}

func normalizeListeningPorts(raw []workspace.RemoteListeningPort, includeSystem bool) []workspace.RemoteListeningPort {
	if len(raw) == 0 {
		return nil
	}
	out := make([]workspace.RemoteListeningPort, 0, len(raw))
	for _, p := range raw {
		if p.Port < 1 || p.Port > 65535 {
			continue
		}
		if !includeSystem && isSystemInfraPort(p.Port, p.Process) {
			continue
		}
		p.BindAddress, p.Protocol = normalizeBindAddress(p.BindAddress, p.Protocol)
		p.UID = cloneUIDPtr(p.UID)

		mergedIdx := -1
		for i := range out {
			if canMergeListeningPorts(out[i], p) {
				mergedIdx = i
				break
			}
		}
		if mergedIdx < 0 {
			out = append(out, p)
			continue
		}

		// Merge only already-verified equivalent endpoints (never OR OwnedBySelf
		// or carry PID/Process across different owners or endpoints).
		merged := out[mergedIdx]
		if bindAddrPreference(p.BindAddress) > bindAddrPreference(merged.BindAddress) {
			merged.BindAddress = p.BindAddress
			merged.Protocol = p.Protocol
		}
		if merged.PID == 0 && p.PID > 0 {
			merged.PID = p.PID
		}
		if merged.Process == "" && p.Process != "" {
			merged.Process = p.Process
		}
		out[mergedIdx] = merged
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OwnedBySelf != out[j].OwnedBySelf {
			return out[i].OwnedBySelf
		}
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		if pi, pj := bindAddrPreference(out[i].BindAddress), bindAddrPreference(out[j].BindAddress); pi != pj {
			return pi > pj
		}
		if out[i].BindAddress != out[j].BindAddress {
			return out[i].BindAddress < out[j].BindAddress
		}
		return out[i].PID < out[j].PID
	})
	return out
}
