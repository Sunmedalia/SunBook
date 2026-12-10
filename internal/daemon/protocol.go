package daemon

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const (
	ProtocolVersion = 1

	FrameHello     byte = 1
	FrameWelcome   byte = 2
	FrameStdin     byte = 3
	FrameStdout    byte = 4
	FrameResize    byte = 5
	FrameDetach    byte = 6
	FrameClientBye byte = 7

	maxFramePayload = 4 << 20 // 4 MiB
)

var (
	// ErrUnsupported is returned on platforms where background daemons are not supported.
	ErrUnsupported = errors.New("background daemon mode is not supported on this platform")
	// ErrProtocolMismatch indicates client and daemon speak incompatible protocol versions.
	ErrProtocolMismatch = errors.New("sunbook daemon protocol version mismatch")
	// ErrUnsavedChanges indicates the daemon refused a shutdown request because
	// one or more open buffers have unsaved modifications.
	ErrUnsavedChanges = errors.New("background daemon has unsaved changes")
	// ErrShutdownRefused indicates the daemon explicitly refused a shutdown request.
	ErrShutdownRefused = errors.New("background daemon refused shutdown")
	// ErrShutdownTimeout indicates the shutdown check expired before shutdown started.
	ErrShutdownTimeout = errors.New("timed out waiting for background daemon shutdown check")
	// ErrShutdownInProgress indicates the daemon already committed to shutting down
	// and is finishing teardown.
	ErrShutdownInProgress = errors.New("background daemon shutdown already in progress")
)

const (
	CodeUnsavedChanges     = "unsaved_changes"
	CodeShutdownRefused    = "shutdown_refused"
	CodeShutdownTimeout    = "shutdown_timeout"
	CodeShutdownInProgress = "shutdown_in_progress"
)

// UnsavedChangesError describes a daemon shutdown refusal caused by dirty buffers.
type UnsavedChangesError struct {
	Root      string
	DirtyDocs int
	Message   string
}

func (e *UnsavedChangesError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Root != "" {
		return fmt.Sprintf("cannot stop daemon for %s: %d unsaved file(s); reattach to save or retry with --force", e.Root, e.DirtyDocs)
	}
	return fmt.Sprintf("cannot stop daemon: %d unsaved file(s); reattach to save or retry with --force", e.DirtyDocs)
}

func (e *UnsavedChangesError) Unwrap() error { return ErrUnsavedChanges }

// ShutdownRefusedError describes any non-unsaved explicit daemon shutdown refusal.
type ShutdownRefusedError struct {
	Message string
}

func (e *ShutdownRefusedError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return ErrShutdownRefused.Error()
}

func (e *ShutdownRefusedError) Unwrap() error { return ErrShutdownRefused }

// ShutdownTimeoutError indicates a shutdown request expired before the daemon
// began shutting down; the daemon remains running.
type ShutdownTimeoutError struct {
	Message string
}

func (e *ShutdownTimeoutError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return ErrShutdownTimeout.Error()
}

func (e *ShutdownTimeoutError) Unwrap() error { return ErrShutdownTimeout }

// ShutdownInProgressError indicates the daemon already started shutting down
// before the caller's RPC wait deadline elapsed.
type ShutdownInProgressError struct {
	Message string
}

func (e *ShutdownInProgressError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return ErrShutdownInProgress.Error()
}

func (e *ShutdownInProgressError) Unwrap() error { return ErrShutdownInProgress }

const (
	ModeAttach       = "attach"
	ModePing         = "ping"
	ModeShutdown     = "shutdown"
	ModeReloadConfig = "reload_config"

	DetachBackground = "background"
	DetachTakeover   = "takeover"
	DetachShutdown   = "shutdown"
	DetachDisconnect = "disconnect"
	DetachError      = "error"
)

type HelloRequest struct {
	ProtocolVersion int               `json:"protocolVersion"`
	Mode            string            `json:"mode"`
	Force           bool              `json:"force,omitempty"`
	IdleOnly        bool              `json:"idleOnly,omitempty"`
	TimeoutMs       int               `json:"timeoutMs,omitempty"`
	TargetDir       string            `json:"targetDir,omitempty"`
	TargetFile      string            `json:"targetFile,omitempty"`
	WorkspaceMode   string            `json:"workspaceMode,omitempty"` // optional: "ide" or "ade"
	Width           int               `json:"width,omitempty"`
	Height          int               `json:"height,omitempty"`
	PixelWidth      int               `json:"pixelWidth,omitempty"`
	PixelHeight     int               `json:"pixelHeight,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	ToolEnv         map[string]string `json:"toolEnv,omitempty"`
	Multiplexer     string            `json:"multiplexer,omitempty"`
}

type WelcomeResponse struct {
	OK                 bool      `json:"ok"`
	Code               string    `json:"code,omitempty"`
	Error              string    `json:"error,omitempty"`
	ProtocolVersion    int       `json:"protocolVersion"`
	ID                 string    `json:"id,omitempty"`
	PID                int       `json:"pid,omitempty"`
	Root               string    `json:"root,omitempty"`
	Attached           bool      `json:"attached,omitempty"`
	OpenDocs           int       `json:"openDocs,omitempty"`
	DirtyDocs          int       `json:"dirtyDocs,omitempty"`
	Terminals          int       `json:"terminals,omitempty"`
	ForwardedPorts     int       `json:"forwardedPorts,omitempty"`
	ActiveAgents       int       `json:"activeAgents,omitempty"`
	PendingPermissions int       `json:"pendingPermissions,omitempty"`
	PendingReviews     int       `json:"pendingReviews,omitempty"`
	WorkspaceMode      string    `json:"workspaceMode,omitempty"` // "ide" or "ade"
	ActiveLanes        int       `json:"activeLanes,omitempty"`
	RunningLanes       int       `json:"runningLanes,omitempty"`
	StartedAt          time.Time `json:"startedAt,omitempty"`
	SafeShutdown       bool      `json:"safeShutdown,omitempty"`
	IdleShutdown       bool      `json:"idleShutdown,omitempty"`
}

// NormalizeWorkspaceMode canonicalizes a daemon workspace mode ("ide" or "ade").
// Empty or unknown values return "".
func NormalizeWorkspaceMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "ide":
		return "ide"
	case "ade":
		return "ade"
	default:
		return ""
	}
}

type ResizePayload struct {
	Width       int `json:"width"`
	Height      int `json:"height"`
	PixelWidth  int `json:"pixelWidth,omitempty"`
	PixelHeight int `json:"pixelHeight,omitempty"`
}

type DetachPayload struct {
	Reason   string `json:"reason"`
	Message  string `json:"message,omitempty"`
	ExitCode int    `json:"exitCode,omitempty"`
}

// clientEnvAllowlist lists terminal, color, clipboard and locale variables that
// are forwarded from the attaching terminal to the daemon when creating a Screen.
var clientEnvAllowlist = []string{
	"TERM",
	"COLORTERM",
	"NO_COLOR",
	"COLORFGBG",
	"TERM_PROGRAM",
	"TERM_PROGRAM_VERSION",
	"TCELL_TRUECOLOR",
	"TCELL_KEYBOARD_PROTOCOL",
	"TCELL_NEGOTIATE",
	"TCELL_ALTSCREEN",
	"TCELL_ESCDELAY",
	"TCELL_MOUSE",
	"SSH_CONNECTION",
	"SSH_TTY",
	"SSH_CLIENT",
	"DISPLAY",
	"WAYLAND_DISPLAY",
	"LANG",
	"LC_CTYPE",
	"LC_ALL",
}

// CollectClientEnv captures terminal capability environment variables from the
// current client process.
func CollectClientEnv() map[string]string {
	env := make(map[string]string, len(clientEnvAllowlist))
	for _, key := range clientEnvAllowlist {
		if val, ok := os.LookupEnv(key); ok {
			env[key] = val
		}
	}
	return env
}

// clientToolEnvAllowlist lists toolchain & runtime environment variables
// forwarded on daemon attach to update SunBook's layered tool resolver without
// mutating global terminal state.
var clientToolEnvAllowlist = []string{
	"HOME",
	"PATH",
	"VIRTUAL_ENV",
	"CONDA_PREFIX",
	"PYENV_VERSION",
	"GOPATH",
	"GOROOT",
	"CARGO_HOME",
	"RUSTUP_HOME",
	"NVM_DIR",
	"PNPM_HOME",
	"MISE_DATA_DIR",
	"ASDF_DATA_DIR",
	"UV_TOOL_BIN_DIR",
	"XDG_DATA_HOME",
}

// CollectClientToolEnv captures the attaching client's live toolchain
// environment variables.
func CollectClientToolEnv() map[string]string {
	env := make(map[string]string, len(clientToolEnvAllowlist))
	for _, key := range clientToolEnvAllowlist {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			env[key] = val
		}
	}
	return env
}

// FilterToolEnv returns a sanitized copy of env containing only allowed
// toolchain variables.
func FilterToolEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(clientToolEnvAllowlist))
	for _, key := range clientToolEnvAllowlist {
		if val, ok := env[key]; ok && val != "" {
			out[key] = val
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// WriteFrame writes a single framed message (1-byte type + 4-byte length + payload).
// Callers sharing a writer across goroutines must synchronize writes.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > maxFramePayload {
		return fmt.Errorf("daemon frame too large: %d bytes", len(payload))
	}
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if err := writeAll(w, hdr[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	return writeAll(w, payload)
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

// ReadFrame reads a single framed message.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	size := binary.BigEndian.Uint32(hdr[1:])
	if size > maxFramePayload {
		return 0, nil, fmt.Errorf("daemon frame exceeds maximum size (%d bytes)", size)
	}
	var payload []byte
	if size > 0 {
		payload = make([]byte, size)
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return hdr[0], payload, nil
}

func WriteJSONFrame(w io.Writer, typ byte, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFrame(w, typ, data)
}

func DecodeJSONFrame(payload []byte, v any) error {
	if len(payload) == 0 {
		return io.ErrUnexpectedEOF
	}
	return json.Unmarshal(payload, v)
}
