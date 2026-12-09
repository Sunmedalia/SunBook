package agent

import (
	"context"
	"errors"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/workspace"
)

var (
	// ErrFileExists is returned by conditional create_only writes when the target already exists.
	ErrFileExists = errors.New("file already exists")
	// ErrWriteConflict is returned when a target file changed on disk between read and conditional write.
	ErrWriteConflict = errors.New("file changed on disk since read")
)

// WriteCondition enforces pre-write disk invariants during conditional file writes.
type WriteCondition struct {
	MustNotExist     bool     // fail with ErrFileExists if the target already exists
	RequireOldState  bool     // fail with ErrWriteConflict if disk existence or bytes changed since read
	ExpectedOldExist bool     // whether target existed on disk at read time
	ExpectedOldHash  [32]byte // expected SHA-256 of existing disk bytes when HasExpectedHash is true
	HasExpectedHash  bool
}

// ConditionalWriteHost is an optional HostEnv extension supporting atomic
// pre-write checks (create_only / append CAS verification).
type ConditionalWriteHost interface {
	WriteWorkspaceTextChecked(ctx context.Context, absPath, content, agentName string, cond WriteCondition) (WriteOutcome, error)
}

// DiagnosticItem represents one normalized IDE/LSP diagnostic reported to the agent.
type DiagnosticItem struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`     // 1-based
	Col      int    `json:"col"`      // 1-based
	Severity string `json:"severity"` // "error" | "warning" | "info" | "hint"
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}

// LSPQuery requests an IDE-native language intelligence lookup from the host.
type LSPQuery struct {
	Action string // "definition" | "references" | "hover" | "workspace_symbols"
	Path   string // absolute path (for file-scoped queries)
	Line   int    // 1-based line
	Col    int    // 1-based column
	Query  string // symbol query for workspace_symbols
}

// LSPQueryResult holds formatted locations or hover markdown returned by HostEnv.
type LSPQueryResult struct {
	Summary   string
	Locations []acp.ToolCallLocation
}

// WriteOutcome reports the before/after state of an agent-initiated file write.
type WriteOutcome struct {
	AbsPath   string
	OldText   string
	OldExists bool
	NewText   string
	Added     int
	Removed   int
}

// CommandRequest describes a workspace-scoped shell/command execution.
type CommandRequest struct {
	Command   string
	CWD       string
	Timeout   time.Duration
	Sandbox   bool
	OutputCap int
}

// CommandResult captures bounded execution results from RunHostCommand.
type CommandResult struct {
	Output    string
	ExitCode  int
	TimedOut  bool
	Truncated bool
	Duration  time.Duration
}

// HostEnv decouples internal/agent from internal/ui so the exact same harness
// runs inside SunBook TUI, over Remote-SSH, in headless CLI, ACP server mode,
// and deterministic eval tests.
type HostEnv interface {
	WorkspaceRoot() string
	IsRemote() bool
	TargetOS() string
	ReadOnly() bool
	Backend() workspace.Backend
	PathGuard() acp.PathGuard

	ReadWorkspaceText(ctx context.Context, absPath string) (content string, dirty bool, err error)
	WriteWorkspaceText(ctx context.Context, absPath string, content string, agentName string) (WriteOutcome, error)

	ActiveDiagnostics(ctx context.Context, absPath string) ([]DiagnosticItem, error)
	WaitDiagnosticsAfterEdit(ctx context.Context, absPath string, wait time.Duration) ([]DiagnosticItem, error)
	QueryLSP(ctx context.Context, req LSPQuery) (LSPQueryResult, error)

	RequestPermission(ctx context.Context, req acp.RequestPermissionParams) (acp.RequestPermissionResult, error)
	RunHostCommand(ctx context.Context, req CommandRequest, onOutput func(chunk []byte)) (CommandResult, error)
	RemoteProxyURL(ctx context.Context) (string, error)
}
