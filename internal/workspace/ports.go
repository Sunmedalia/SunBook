package workspace

import (
	"context"
	"errors"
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
	SetPortsChangeListener(fn func())
}
