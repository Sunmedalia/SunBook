package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"sunbook/internal/acp"
	"sunbook/internal/editor"
	"sunbook/internal/review"
	"sunbook/internal/workspace"
)

// LocalHostEnv is a standalone HostEnv backed directly by workspace.LocalBackend,
// used by headless CLI runs, ACP server mode, and automated eval harnesses.
type LocalHostEnv struct {
	Root         string
	ReadOnlyMode bool
	AutoApprove  bool
	backend      workspace.Backend
	PermissionFn func(ctx context.Context, req acp.RequestPermissionParams) (acp.RequestPermissionResult, error)
}

func NewLocalHostEnv(root string, readOnly, autoApprove bool) *LocalHostEnv {
	abs, err := filepath.Abs(root)
	if err == nil {
		root = abs
	}
	return &LocalHostEnv{
		Root:         filepath.Clean(root),
		ReadOnlyMode: readOnly,
		AutoApprove:  autoApprove,
		backend:      workspace.NewLocalBackend(),
	}
}

func (h *LocalHostEnv) WorkspaceRoot() string      { return h.Root }
func (h *LocalHostEnv) IsRemote() bool             { return false }
func (h *LocalHostEnv) TargetOS() string           { return runtime.GOOS }
func (h *LocalHostEnv) ReadOnly() bool             { return h.ReadOnlyMode }
func (h *LocalHostEnv) Backend() workspace.Backend { return h.backend }

func (h *LocalHostEnv) PathGuard() acp.PathGuard {
	return acp.PathGuard{
		Root:     h.Root,
		IsRemote: false,
		EvalSymlinks: func(_ context.Context, p string) (string, error) {
			return filepath.EvalSymlinks(p)
		},
	}
}

func (h *LocalHostEnv) ReadWorkspaceText(ctx context.Context, absPath string) (string, bool, error) {
	resolved, err := h.PathGuard().ResolveRead(ctx, h.Root, absPath)
	if err != nil {
		return "", false, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", false, err
	}
	if info.Size() > acp.MaxReadFileBytes {
		return "", false, acp.ErrFileTooLarge
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", false, err
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", false, acp.ErrInvalidTextContent
	}
	textStr, _, _ := editor.DecodeText(data)
	return textStr, false, nil
}

func (h *LocalHostEnv) WriteWorkspaceText(ctx context.Context, absPath, content, _ string) (WriteOutcome, error) {
	if h.ReadOnlyMode {
		return WriteOutcome{}, errors.New("workspace is read-only")
	}
	if err := acp.ValidateTextPayload(content, acp.MaxWriteFileBytes); err != nil {
		return WriteOutcome{}, err
	}
	resolved, err := h.PathGuard().ResolveWrite(ctx, h.Root, absPath)
	if err != nil {
		return WriteOutcome{}, err
	}
	if parent := filepath.Dir(resolved); parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0755); err != nil {
			return WriteOutcome{}, err
		}
	}
	var oldText string
	var oldExists bool
	var diskState editor.DiskState
	_, data, exists, st, err := h.backend.FileStore().OpenData(resolved)
	if err != nil {
		return WriteOutcome{}, err
	}
	if exists {
		oldExists = true
		diskState = st
		if bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
			oldText, _, _ = editor.DecodeText(data)
		}
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if _, err := h.backend.FileStore().SaveData(resolved, []byte(normalized), diskState.Hash, oldExists, false); err != nil {
		return WriteOutcome{}, err
	}
	diffRes := review.ComputeDiff(oldText, normalized, 1)
	return WriteOutcome{
		AbsPath:   resolved,
		OldText:   oldText,
		OldExists: oldExists,
		NewText:   normalized,
		Added:     diffRes.Added,
		Removed:   diffRes.Removed,
	}, nil
}

func (h *LocalHostEnv) ActiveDiagnostics(_ context.Context, _ string) ([]DiagnosticItem, error) {
	return nil, nil
}

func (h *LocalHostEnv) WaitDiagnosticsAfterEdit(_ context.Context, _ string, _ time.Duration) ([]DiagnosticItem, error) {
	return nil, nil
}

func (h *LocalHostEnv) QueryLSP(_ context.Context, _ LSPQuery) (LSPQueryResult, error) {
	return LSPQueryResult{}, errors.New("LSP is unavailable in headless mode")
}

func (h *LocalHostEnv) RequestPermission(ctx context.Context, req acp.RequestPermissionParams) (acp.RequestPermissionResult, error) {
	if h.PermissionFn != nil {
		return h.PermissionFn(ctx, req)
	}
	if h.AutoApprove {
		for _, opt := range req.Options {
			if opt.Kind == acp.PermissionAllowOnce || opt.Kind == acp.PermissionAllowAlways {
				return acp.SelectedPermissionResult(opt.OptionID), nil
			}
		}
	}
	for _, opt := range req.Options {
		if opt.Kind == acp.PermissionRejectOnce || opt.Kind == acp.PermissionRejectAlways {
			return acp.SelectedPermissionResult(opt.OptionID), nil
		}
	}
	return acp.CancelledPermissionResult(), nil
}

func (h *LocalHostEnv) RunHostCommand(ctx context.Context, req CommandRequest, onOutput func([]byte)) (CommandResult, error) {
	if strings.TrimSpace(req.Command) == "" {
		return CommandResult{}, errors.New("command is required")
	}
	cwd, err := h.PathGuard().ResolveDir(ctx, req.CWD)
	if err != nil {
		return CommandResult{}, err
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := buildSandboxedShellCommand(runCtx, h.Root, cwd, req.Command, req.Sandbox)
	cmd.Env = sanitizedCommandEnv()

	capBytes := req.OutputCap
	if capBytes <= 0 {
		capBytes = 256 * 1024
	}
	var (
		mu        sync.Mutex
		buf       bytes.Buffer
		truncated bool
	)
	pw := &callbackWriter{
		write: func(p []byte) {
			if len(p) == 0 {
				return
			}
			mu.Lock()
			if buf.Len()+len(p) <= capBytes {
				buf.Write(p)
			} else {
				truncated = true
				rem := capBytes - buf.Len()
				if rem > 0 {
					buf.Write(p[:rem])
				}
			}
			mu.Unlock()
			if onOutput != nil {
				onOutput(append([]byte(nil), p...))
			}
		},
	}
	cmd.Stdout = pw
	cmd.Stderr = pw

	start := time.Now()
	runErr := cmd.Run()
	elapsed := time.Since(start)

	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	if timedOut {
		exitCode = -1
	}
	mu.Lock()
	out := buf.String()
	trunc := truncated
	mu.Unlock()
	if runErr != nil && !timedOut && exitCode == -1 {
		return CommandResult{Output: out, ExitCode: exitCode, Truncated: trunc, Duration: elapsed}, fmt.Errorf("run command: %w", runErr)
	}
	return CommandResult{
		Output:    out,
		ExitCode:  exitCode,
		TimedOut:  timedOut,
		Truncated: trunc,
		Duration:  elapsed,
	}, nil
}

func (h *LocalHostEnv) RemoteProxyURL(_ context.Context) (string, error) {
	return "", nil
}

type callbackWriter struct {
	write func([]byte)
}

func (w *callbackWriter) Write(p []byte) (int, error) {
	w.write(p)
	return len(p), nil
}

var _ io.Writer = (*callbackWriter)(nil)

// sanitizedCommandEnv filters obvious SunBook-internal secret env vars while
// preserving developer toolchains (PATH, GOPATH, HOME, etc.).
func sanitizedCommandEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(k)
		if strings.HasPrefix(upper, "SUNBOOK_AGENT_SECRET") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
