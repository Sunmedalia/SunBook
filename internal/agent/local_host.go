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
	"sunbook/internal/config"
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
	// SecretEnv names extra environment variables (e.g. configured provider
	// apiKeyEnv values) stripped from agent-run commands.
	SecretEnv    []string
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

func (h *LocalHostEnv) WriteWorkspaceText(ctx context.Context, absPath, content, agentName string) (WriteOutcome, error) {
	return h.WriteWorkspaceTextChecked(ctx, absPath, content, agentName, WriteCondition{})
}

func (h *LocalHostEnv) WriteWorkspaceTextChecked(ctx context.Context, absPath, content, _ string, cond WriteCondition) (WriteOutcome, error) {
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
	var oldExists, oldBOM, oldCRLF bool
	var diskState editor.DiskState
	_, data, exists, st, err := h.backend.FileStore().OpenData(resolved)
	if err != nil {
		return WriteOutcome{}, err
	}
	if cond.MustNotExist && exists {
		return WriteOutcome{}, fmt.Errorf("%w: %s", ErrFileExists, absPath)
	}
	if cond.RequireOldState {
		if exists != cond.ExpectedOldExist {
			return WriteOutcome{}, fmt.Errorf("%w: %s", ErrWriteConflict, absPath)
		}
		if exists {
			if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
				return WriteOutcome{}, fmt.Errorf("%w: %s", acp.ErrInvalidTextContent, absPath)
			}
			if cond.HasExpectedHash && st.Hash != cond.ExpectedOldHash {
				return WriteOutcome{}, fmt.Errorf("%w: %s", ErrWriteConflict, absPath)
			}
		}
	}
	if exists {
		oldExists = true
		diskState = st
		if bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
			oldText, oldBOM, oldCRLF = editor.DecodeText(data)
		}
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if _, err := h.backend.FileStore().SaveData(resolved, EncodeTextLike(normalized, oldBOM, oldCRLF), diskState.Hash, oldExists, false); err != nil {
		if errors.Is(err, editor.ErrConflict) {
			if cond.MustNotExist {
				return WriteOutcome{}, fmt.Errorf("%w: %s", ErrFileExists, absPath)
			}
			return WriteOutcome{}, fmt.Errorf("%w: %s", ErrWriteConflict, absPath)
		}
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
	if h.ReadOnlyMode {
		return CommandResult{}, errors.New("workspace is read-only")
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
	cmd.Env = SanitizedCommandEnv(h.SecretEnv...)
	configureCommandProcGroup(cmd)
	// Don't let lingering grandchildren holding stdout/stderr block Wait forever.
	cmd.WaitDelay = time.Second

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
	killCommandProcGroup(cmd)
	shellExited := errors.Is(runErr, exec.ErrWaitDelay)
	if shellExited {
		// The shell exited but background children kept the output pipes open;
		// they were killed above. Report the shell's own exit status.
		runErr = nil
		if cmd.ProcessState != nil {
			if code := cmd.ProcessState.ExitCode(); code > 0 {
				runErr = &exec.ExitError{ProcessState: cmd.ProcessState}
			}
		}
	}

	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	// When the shell itself exited and only lingering children were reaped,
	// that's a normal completion even if the deadline passed meanwhile.
	timedOut := !shellExited && errors.Is(runCtx.Err(), context.DeadlineExceeded)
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

// providerSecretEnv lists LLM provider credential variables that agent-run
// commands never need; stripping them keeps a prompt-injected `env` or curl
// from exfiltrating the keys the native agent itself authenticates with.
var providerSecretEnv = map[string]bool{
	"ANTHROPIC_API_KEY":    true,
	"ANTHROPIC_AUTH_TOKEN": true,
	"OPENAI_API_KEY":       true,
	"GEMINI_API_KEY":       true,
	"GOOGLE_API_KEY":       true,
	"DEEPSEEK_API_KEY":     true,
	"OPENROUTER_API_KEY":   true,
	"DASHSCOPE_API_KEY":    true,
	"MOONSHOT_API_KEY":     true,
	"XAI_API_KEY":          true,
	"GROQ_API_KEY":         true,
	"MISTRAL_API_KEY":      true,
	"AZURE_OPENAI_API_KEY": true,
}

// SanitizedCommandEnv filters SunBook-internal secrets and LLM provider API keys
// (plus any names passed in extra, e.g. configured apiKeyEnv values) while
// preserving developer toolchains (PATH, GOPATH, HOME, etc.).
func SanitizedCommandEnv(extra ...string) []string {
	drop := make(map[string]bool, len(extra))
	for _, e := range extra {
		if e = strings.TrimSpace(e); e != "" {
			drop[strings.ToUpper(e)] = true
		}
	}
	var out []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(k)
		if strings.HasPrefix(upper, "SUNBOOK_AGENT_SECRET") || providerSecretEnv[upper] || drop[upper] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// EncodeTextLike re-applies the original file's BOM and CRLF line endings to
// LF-normalized agent output so edits don't rewrite every line of a Windows file.
func EncodeTextLike(normalized string, bom, crlf bool) []byte {
	text := normalized
	if crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if bom {
		return append([]byte{0xef, 0xbb, 0xbf}, text...)
	}
	return []byte(text)
}

// ProviderSecretEnvNames returns the apiKeyEnv variable names of all configured
// providers, for LocalHostEnv.SecretEnv.
func ProviderSecretEnvNames(na config.NativeAgentConfig) []string {
	var out []string
	for _, p := range na.Providers {
		if n := strings.TrimSpace(p.APIKeyEnv); n != "" {
			out = append(out, n)
		}
	}
	return out
}
