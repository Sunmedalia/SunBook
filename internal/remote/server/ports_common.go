package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"sunbook/internal/remote/protocol"
	"sunbook/internal/workspace"
)

const portProbeCacheTTL = 2 * time.Second

type portProbeCache struct {
	mu           sync.Mutex
	probeFn      func(ctx context.Context, includeSystem bool) protocol.NetListPortsResult
	customProbe  bool
	peerVerifyFn func(ctx context.Context, localAddr, remoteAddr *net.TCPAddr) error
	entries      map[bool]cachedPortProbe
}

type cachedPortProbe struct {
	at  time.Time
	res protocol.NetListPortsResult
}

func newPortProbeCache() *portProbeCache {
	return newPortProbeCacheWith(nil, nil)
}

func newPortProbeCacheWith(
	probeFn func(ctx context.Context, includeSystem bool) protocol.NetListPortsResult,
	peerVerifyFn func(ctx context.Context, localAddr, remoteAddr *net.TCPAddr) error,
) *portProbeCache {
	custom := probeFn != nil
	if probeFn == nil {
		probeFn = detectListeningPorts
	}
	return &portProbeCache{
		probeFn:      probeFn,
		customProbe:  custom,
		peerVerifyFn: peerVerifyFn,
		entries:      make(map[bool]cachedPortProbe),
	}
}

func (c *portProbeCache) supportsOwnerVerification() bool {
	if c != nil && (c.customProbe || c.peerVerifyFn != nil) {
		return true
	}
	return supportsOSPortOwnerVerification()
}

func (c *portProbeCache) probeUncached(ctx context.Context, includeSystem bool) protocol.NetListPortsResult {
	fn := detectListeningPorts
	if c != nil && c.probeFn != nil {
		fn = c.probeFn
	}
	res := fn(ctx, includeSystem)
	res.Ports = normalizeListeningPorts(res.Ports, includeSystem)
	return res
}

func verifyPortsOwnedBySelfForHost(ports []workspace.RemoteListeningPort, host string, port int) (matched bool, ownedBySelf bool) {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	if strings.EqualFold(h, "localhost") {
		m4, o4 := workspace.EndpointOwnershipStatus(ports, "127.0.0.1", port)
		m6, o6 := workspace.EndpointOwnershipStatus(ports, "::1", port)
		if !m4 && !m6 {
			return false, false
		}
		if (m4 && !o4) || (m6 && !o6) {
			return true, false
		}
		return true, true
	}
	return workspace.EndpointOwnershipStatus(ports, h, port)
}

// verifyEndpointOwnedBySelf performs a fresh (uncached) listening-port probe
// and verifies that dialing (host, port) will only reach a socket owned by the
// current remote user. Used for auto-forwarded rules on net.dial so an endpoint
// reassigned to another OS account between UI poll intervals is rejected before
// bridging traffic.
func (c *portProbeCache) verifyEndpointOwnedBySelf(ctx context.Context, host string, port int) error {
	res := c.probeUncached(ctx, true)
	if res.Source == "unsupported" {
		return fmt.Errorf("cannot verify owner of remote endpoint %s: %w", net.JoinHostPort(host, strconv.Itoa(port)), os.ErrPermission)
	}
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")

	var candidates []string
	if strings.EqualFold(h, "localhost") || net.ParseIP(h) != nil || strings.Contains(h, "%") {
		candidates = []string{h}
	} else {
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", h)
		if err != nil || len(ips) == 0 {
			return fmt.Errorf("cannot verify owner of remote host %q: %w", h, os.ErrPermission)
		}
		for _, ip := range ips {
			candidates = append(candidates, ip.String())
		}
	}

	anyMatched := false
	for _, cand := range candidates {
		matched, owned := verifyPortsOwnedBySelfForHost(res.Ports, cand, port)
		if matched {
			anyMatched = true
			if !owned {
				return fmt.Errorf("remote endpoint %s is owned by another user or unknown owner: %w", net.JoinHostPort(host, strconv.Itoa(port)), os.ErrPermission)
			}
		}
	}
	if !anyMatched {
		return fmt.Errorf("remote endpoint %s is not listening for current user: %w", net.JoinHostPort(host, strconv.Itoa(port)), syscall.ECONNREFUSED)
	}
	return nil
}

// verifyEstablishedConnOwnedBySelf verifies the connected peer socket's
// 4-tuple and UID AFTER TCP connect completes (before bridging any traffic).
// Pre-dial listener ownership is verified separately by verifyEndpointOwnedBySelf;
// post-dial verification relies on the established peer socket itself so a
// same-user service that closes its listening socket after accepting continues
// to work while foreign or unknown-UID peers are still rejected.
func (c *portProbeCache) verifyEstablishedConnOwnedBySelf(ctx context.Context, conn net.Conn, fallbackHost string, fallbackPort int) error {
	if conn == nil {
		return fmt.Errorf("missing connection for owner verification: %w", os.ErrPermission)
	}
	localTCP, _ := conn.LocalAddr().(*net.TCPAddr)
	remoteTCP, _ := conn.RemoteAddr().(*net.TCPAddr)
	if localTCP == nil || remoteTCP == nil {
		return fmt.Errorf("missing TCP endpoint addresses for peer ownership check: %w", os.ErrPermission)
	}
	if c != nil && c.peerVerifyFn != nil {
		return c.peerVerifyFn(ctx, localTCP, remoteTCP)
	}
	if c == nil || !c.customProbe {
		return verifyOSEstablishedPeerOwnedBySelf(ctx, localTCP, remoteTCP)
	}
	// Synthetic test fallback when PortProbeFunc is injected without
	// PeerOwnerVerifyFunc: re-check the dialed endpoint via the mock probe,
	// allowing ECONNREFUSED if the service closed its listener after accepting.
	actualHost := fallbackHost
	actualPort := fallbackPort
	if remoteTCP.IP != nil {
		actualHost = remoteTCP.IP.String()
		actualPort = remoteTCP.Port
	}
	if err := c.verifyEndpointOwnedBySelf(ctx, actualHost, actualPort); err != nil && !errors.Is(err, syscall.ECONNREFUSED) {
		return err
	}
	return nil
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

	res := c.probeUncached(ctx, includeSystem)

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
