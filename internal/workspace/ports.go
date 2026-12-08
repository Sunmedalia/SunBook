package workspace

import (
	"context"
	"errors"
	"strings"
	"time"
)

var (
	// ErrLocalPortInUse indicates the requested local loopback port is already bound.
	ErrLocalPortInUse = errors.New("local port is already in use")
	// ErrLocalPortPermission indicates binding the requested local port requires elevated privileges.
	ErrLocalPortPermission = errors.New("permission denied binding local port")
	// ErrPortForwardLimit indicates the per-session forwarded port rule limit was reached.
	ErrPortForwardLimit = errors.New("maximum number of forwarded ports reached")
	// ErrInvalidPortSpec indicates an invalid port forwarding target specification.
	ErrInvalidPortSpec = errors.New("invalid port forward specification")
	// ErrDuplicatePortForward indicates the same remote host:port is already forwarded.
	ErrDuplicatePortForward = errors.New("remote port is already forwarded")
	// ErrPortOwnerCheckUnsupported indicates the active remote server does not
	// advertise dial-time port owner verification (net.dial.owner.v1).
	ErrPortOwnerCheckUnsupported = errors.New("remote server does not support dial-time port owner verification")
)

// PortForwardState describes the lifecycle state of a local-to-remote TCP port forward.
type PortForwardState string

const (
	PortStateActive  PortForwardState = "active"
	PortStatePaused  PortForwardState = "paused"
	PortStateError   PortForwardState = "error"
	PortStateStopped PortForwardState = "stopped"
)

// PortForwardSource identifies how a forwarded port rule was created.
type PortForwardSource string

const (
	PortSourceManual PortForwardSource = "manual"
	PortSourceConfig PortForwardSource = "config"
	PortSourceAuto   PortForwardSource = "auto"
)

// PortForwardSpec defines a local loopback listener forwarding to a remote TCP endpoint.
type PortForwardSpec struct {
	ID            string            `json:"id,omitempty"`
	Label         string            `json:"label,omitempty"`
	RemoteHost    string            `json:"remoteHost,omitempty"` // default "127.0.0.1"
	RemotePort    int               `json:"remotePort"`
	LocalPort     int               `json:"localPort,omitempty"` // 0 = auto (prefer RemotePort, fallback ephemeral)
	ExplicitLocal bool              `json:"explicitLocal,omitempty"`
	Protocol      string            `json:"protocol,omitempty"` // "http" | "https" | "tcp"
	Source        PortForwardSource `json:"source,omitempty"`
}

// PortForwardStatus snapshots the live runtime state and traffic stats of one forward rule.
type PortForwardStatus struct {
	Spec            PortForwardSpec  `json:"spec"`
	LocalAddr       string           `json:"localAddr"`
	ActualLocalPort int              `json:"actualLocalPort"`
	FallbackPort    bool             `json:"fallbackPort,omitempty"`
	State           PortForwardState `json:"state"`
	ActiveConns     int              `json:"activeConns"`
	TotalConns      uint64           `json:"totalConns"`
	BytesIn         uint64           `json:"bytesIn"`
	BytesOut        uint64           `json:"bytesOut"`
	LastError       string           `json:"lastError,omitempty"`
	LastErrorAt     time.Time        `json:"lastErrorAt,omitempty"`
	CreatedAt       time.Time        `json:"createdAt"`
}

// RemoteListeningPort describes one TCP listening socket probed on the remote host.
type RemoteListeningPort struct {
	Port        int    `json:"port"`
	BindAddress string `json:"bindAddress"`
	Protocol    string `json:"protocol"`
	PID         int    `json:"pid,omitempty"`
	UID         *int   `json:"uid,omitempty"`
	Process     string `json:"process,omitempty"`
	OwnedBySelf bool   `json:"ownedBySelf,omitempty"`
}

// RemotePortsSnapshot holds the result of probing remote listening TCP ports.
type RemotePortsSnapshot struct {
	Ports   []RemoteListeningPort `json:"ports"`
	Source  string                `json:"source,omitempty"`
	Limited bool                  `json:"limited,omitempty"`
}

// EndpointOwnershipStatus evaluates whether a remote TCP dial target
// (dialHost, port) matches a listener in ports and whether all winning
// listeners for that target are owned by the current remote user.
//
// Concrete bind matches take precedence over wildcard listeners of the same
// address family (mirroring OS TCP routing), so a foreign concrete listener on
// 127.0.0.1:P overrides a self-owned wildcard listener on 0.0.0.0:P.
func EndpointOwnershipStatus(ports []RemoteListeningPort, dialHost string, port int) (matched bool, ownedBySelf bool) {
	if port < 1 || port > 65535 {
		return false, false
	}
	host := strings.TrimSpace(dialHost)
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	if host == "" {
		host = "127.0.0.1"
	}

	allOwned := func(list []RemoteListeningPort) bool {
		if len(list) == 0 {
			return false
		}
		for _, p := range list {
			if !p.OwnedBySelf {
				return false
			}
		}
		return true
	}

	var exact, wildV4, wildV6 []RemoteListeningPort
	for _, p := range ports {
		if p.Port != port {
			continue
		}
		bind := strings.TrimSpace(p.BindAddress)
		bind = strings.TrimPrefix(bind, "[")
		bind = strings.TrimSuffix(bind, "]")
		switch {
		case strings.EqualFold(bind, host):
			exact = append(exact, p)
		case bind == "0.0.0.0" || (bind == "*" && !strings.EqualFold(p.Protocol, "tcp6")):
			wildV4 = append(wildV4, p)
		case bind == "::" || (bind == "*" && strings.EqualFold(p.Protocol, "tcp6")):
			wildV6 = append(wildV6, p)
		}
	}

	if len(exact) > 0 {
		return true, allOwned(exact)
	}
	isIPv6 := strings.Contains(host, ":")
	if isIPv6 {
		if len(wildV6) > 0 {
			return true, allOwned(wildV6)
		}
		return false, false
	}
	if len(wildV4) > 0 {
		return true, allOwned(wildV4)
	}
	// Dual-stack IPv6 wildcard sockets (IPV6_V6ONLY=0) can accept IPv4 loopback
	// and interface traffic when no IPv4 listener exists on the same port.
	if len(wildV6) > 0 {
		return true, allOwned(wildV6)
	}
	return false, false
}

// PortForwardManager is an optional interface implemented by remote workspace backends
// (such as sshclient.RemoteBackend) to manage local-to-remote TCP port forwards.
type PortForwardManager interface {
	ForwardPort(spec PortForwardSpec) (PortForwardStatus, error)
	StopForward(id string) error
	StopAllForwards()
	UpdateForwardLabel(id, label string) error
	RelocateForwardLocalPort(id string, localPort int, explicit bool) (PortForwardStatus, error)
	RetryForward(id string) (PortForwardStatus, error)
	ListForwards() []PortForwardStatus
	ActiveForwardCount() int
	ListRemoteListeningPorts(ctx context.Context, includeSystem bool) (RemotePortsSnapshot, error)
	SupportsPortDetection() bool
	SupportsAutoForwardOwnerVerification() bool
	SetPortsChangeListener(fn func())
}
