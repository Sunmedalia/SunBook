package sshclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/remote/askpass"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

// ConnectOptions configures establishing an SSH Remote-SSH session.
type ConnectOptions struct {
	Target         sshcfg.Target
	Config         config.Config
	ToolResolver   *toolpath.Resolver
	Version        string // e.g. "0.6.3"
	RawBuildID     string // e.g. "release" or "dev-a1b2c3d4"
	ServerBuildID  string // e.g. "0.6.3" or "0.6.3-dev-a1b2c3d4"
	ReleaseVersion string // non-empty only when ServerBuildID corresponds to a published release
	CacheDir       string
	SourceDir      string
	Executable     string
	HTTPClient     *http.Client
	AskpassHandler askpass.Handler
	OnProgress     func(stage string)
	OnState        func(state workspace.ConnState, detail string)
	OnLog          func(line string)
}

// LogBuffer stores a bounded ring buffer of SSH connection & bootstrap logs.
type LogBuffer struct {
	mu    sync.Mutex
	lines []string
	limit int
	onLog func(string)
}

func NewLogBuffer(limit int, onLog func(string)) *LogBuffer {
	if limit <= 0 {
		limit = 500
	}
	return &LogBuffer{limit: limit, onLog: onLog}
}

func (l *LogBuffer) Add(msg string) {
	if l == nil {
		return
	}
	ts := time.Now().Format("15:04:05")
	for _, raw := range strings.Split(strings.ReplaceAll(msg, "\r\n", "\n"), "\n") {
		line := strings.TrimRight(raw, "\r")
		if line == "" {
			continue
		}
		entry := fmt.Sprintf("[%s] %s", ts, line)
		l.mu.Lock()
		if len(l.lines) >= l.limit {
			l.lines = append(l.lines[1:], entry)
		} else {
			l.lines = append(l.lines, entry)
		}
		cb := l.onLog
		l.mu.Unlock()
		if cb != nil {
			cb(entry)
		}
	}
}

func (l *LogBuffer) String() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

type sshRunner struct {
	opts        ConnectOptions
	logs        *LogBuffer
	resolver    *toolpath.Resolver
	controlDir  string
	controlSock string

	mu              sync.RWMutex
	resolvedBin     string
	resolvedEnvPATH string
	clientEnv       map[string]string
	resolveErr      error
}

func newSSHRunner(opts ConnectOptions, logs *LogBuffer) *sshRunner {
	resolver := opts.ToolResolver
	if resolver == nil {
		resolver = toolpath.NewResolver(opts.Config.ToolResolverConfig("", false))
	}
	r := &sshRunner{
		opts:     opts,
		logs:     logs,
		resolver: resolver,
	}
	r.refreshBinary()
	if runtime.GOOS != "windows" && opts.Config.EffectiveSSHControlMaster() {
		dir := filepath.Join(os.TempDir(), fmt.Sprintf("sb-ctl-%d", os.Getuid()))
		if err := os.MkdirAll(dir, 0700); err == nil {
			_ = os.Chmod(dir, 0700)
			sock := filepath.Join(dir, shortHash(opts.Target.Display())+".sock")
			if len(sock) <= 95 {
				r.controlDir = dir
				r.controlSock = sock
			}
		}
	}
	return r
}

// refreshBinary resolves the local OpenSSH client binary and child PATH from
// the current local resolver so Connect, KillRemoteServer, and each Reconnect
// attempt pick up updated PATH, daemon ToolEnv, config reloads, or upgraded
// binaries while sharing that resolution across bootstrap and tunnel attach
// within the same attempt.
func (r *sshRunner) refreshBinary() {
	resolver := r.resolver
	if resolver == nil {
		resolver = toolpath.NewResolver(r.opts.Config.ToolResolverConfig("", false))
	}
	baseBin := strings.TrimSpace(r.opts.Config.SSH.Binary)
	if baseBin == "" {
		baseBin = "ssh"
	}
	req := toolpath.ResolveRequest{
		ToolID:            "ssh",
		Primary:           toolpath.Candidate{Command: baseBin},
		AllowProjectLocal: false,
	}
	res, err := resolver.Resolve(req)
	if err != nil && errors.Is(err, toolpath.ErrNotFound) && !resolver.Config().DisableSystemProbe {
		resolver.Refresh()
		res, err = resolver.Resolve(req)
	}
	r.mu.Lock()
	if err == nil {
		r.resolvedBin = res.Path
		r.resolvedEnvPATH = res.EnvPATH
		r.clientEnv = resolver.ClientEnv()
		r.resolveErr = nil
	} else {
		r.resolvedBin = ""
		r.resolvedEnvPATH = ""
		r.clientEnv = nil
		r.resolveErr = err
	}
	r.mu.Unlock()
	if err == nil && r.logs != nil {
		r.logs.Add(fmt.Sprintf("Using ssh binary: %s %s", res.Path, res.Tag()))
	}
}

func (r *sshRunner) snapshotResolved() (bin, envPATH string, clientEnv map[string]string, err error) {
	r.mu.RLock()
	bin = r.resolvedBin
	envPATH = r.resolvedEnvPATH
	clientEnv = r.clientEnv
	err = r.resolveErr
	r.mu.RUnlock()
	if bin == "" {
		if b := strings.TrimSpace(r.opts.Config.Tools["ssh"]); b != "" {
			bin = b
		} else if b := strings.TrimSpace(r.opts.Config.SSH.Binary); b != "" {
			bin = b
		} else {
			bin = "ssh"
		}
	}
	return bin, envPATH, clientEnv, err
}

func (r *sshRunner) binary() string {
	bin, _, _, _ := r.snapshotResolved()
	return bin
}

func buildSSHEnv(envPATH string, clientEnv map[string]string, broker *askpass.Broker) []string {
	var overrides map[string]string
	if broker != nil {
		envList := broker.Env()
		overrides = make(map[string]string, len(envList))
		for _, item := range envList {
			if k, v, ok := strings.Cut(item, "="); ok && k != "" {
				overrides[k] = v
			}
		}
	}
	if envPATH == "" && len(clientEnv) == 0 && len(overrides) == 0 {
		return nil
	}
	return toolpath.ApplyEnv(os.Environ(), envPATH, clientEnv, overrides)
}

func (r *sshRunner) baseArgs(useControl bool) []string {
	args := []string{
		"-T",
		"-o", fmt.Sprintf("ConnectTimeout=%d", max(5, r.opts.Config.SSH.ConnectTimeoutSec)),
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
	}
	if r.opts.AskpassHandler == nil {
		args = append(args, "-o", "BatchMode=yes")
	}
	if cfgFile := strings.TrimSpace(r.opts.Config.SSH.ConfigFile); cfgFile != "" {
		args = append(args, "-F", expandUserHome(cfgFile))
	}
	if r.opts.Target.Port > 0 {
		args = append(args, "-p", strconv.Itoa(r.opts.Target.Port))
	}
	if hc, ok := r.opts.Config.SSH.Hosts[r.opts.Target.Host]; ok && hc.ForwardAgent {
		args = append(args, "-A")
	}
	if useControl && r.controlSock != "" {
		args = append(args,
			"-o", "ControlMaster=auto",
			"-o", "ControlPersist=60",
			"-o", "ControlPath="+r.controlSock,
		)
	}
	// Terminate SSH option parsing before destination to prevent flag injection.
	args = append(args, "--", r.opts.Target.Destination())
	return args
}

func (r *sshRunner) runRemoteShell(ctx context.Context, script string, stdin io.Reader, broker *askpass.Broker) (stdout, stderr string, err error) {
	args := append(r.baseArgs(true), "/bin/sh -s")
	out, errOut, err := r.execSSH(ctx, args, script, stdin, broker)
	if err != nil && r.controlSock != "" && strings.Contains(strings.ToLower(errOut), "control") {
		r.logs.Add("ControlMaster unavailable; retrying without ControlMaster")
		r.controlSock = ""
		args = append(r.baseArgs(false), "/bin/sh -s")
		return r.execSSH(ctx, args, script, stdin, broker)
	}
	return out, errOut, err
}

func (r *sshRunner) execSSH(ctx context.Context, args []string, script string, stdin io.Reader, broker *askpass.Broker) (string, string, error) {
	bin, envPATH, clientEnv, resolveErr := r.snapshotResolved()
	if resolveErr != nil {
		return "", "", resolveErr
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if stdin != nil {
		cmd.Stdin = stdin
	} else {
		cmd.Stdin = strings.NewReader(script)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if env := buildSSHEnv(envPATH, clientEnv, broker); env != nil {
		cmd.Env = env
	}
	if broker != nil {
		detachControllingTTY(cmd)
	}
	err := cmd.Run()
	if errBuf.Len() > 0 {
		r.logs.Add("ssh stderr: " + strings.TrimSpace(errBuf.String()))
	}
	return outBuf.String(), errBuf.String(), err
}

type sshTunnel struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	done   chan struct{}
	errMu  sync.Mutex
	err    error
	once   sync.Once
}

func (t *sshTunnel) Read(p []byte) (int, error)  { return t.stdout.Read(p) }
func (t *sshTunnel) Write(p []byte) (int, error) { return t.stdin.Write(p) }
func (t *sshTunnel) Close() error {
	t.once.Do(func() {
		_ = t.stdin.Close()
		_ = t.stdout.Close()
		if t.cmd != nil && t.cmd.Process != nil {
			_ = t.cmd.Process.Kill()
		}
	})
	return nil
}

func (r *sshRunner) openAttachTunnel(ctx context.Context, remoteBin, remoteSock string, broker *askpass.Broker) (*sshTunnel, error) {
	bin, envPATH, clientEnv, resolveErr := r.snapshotResolved()
	if resolveErr != nil {
		return nil, resolveErr
	}
	remoteCmd := buildAttachCommand(remoteBin, remoteSock)
	args := append(r.baseArgs(true), remoteCmd)
	cmd := exec.CommandContext(ctx, bin, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if env := buildSSHEnv(envPATH, clientEnv, broker); env != nil {
		cmd.Env = env
	}
	if broker != nil {
		detachControllingTTY(cmd)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	t := &sshTunnel{cmd: cmd, stdin: stdin, stdout: stdout, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		if errBuf.Len() > 0 {
			r.logs.Add("tunnel stderr: " + strings.TrimSpace(errBuf.String()))
		}
		t.errMu.Lock()
		t.err = err
		t.errMu.Unlock()
		close(t.done)
	}()
	return t, nil
}

// bootstrapAndStart ensures the remote SunBook server binary is installed and
// running, performing multi-strategy fallback upload if needed.
func (r *sshRunner) bootstrapAndStart(ctx context.Context, broker *askpass.Broker) (bootstrapResult, error) {
	progress := func(stage string) {
		r.logs.Add(stage)
		if r.opts.OnProgress != nil {
			r.opts.OnProgress(stage)
		}
	}

	progress("Connecting to " + r.opts.Target.Display() + " via OpenSSH…")
	nonce := randomNonce()
	script, err := buildBootstrapScript(bootstrapParams{
		Nonce:          nonce,
		BuildID:        r.opts.ServerBuildID,
		ReleaseVersion: r.opts.ReleaseVersion,
		DownloadMode:   r.opts.Config.SSH.ServerDownload,
		UseGHProxy:     r.opts.Config.EffectiveSSHUseGHProxy(),
		IdleTimeoutSec: r.opts.Config.SSH.ServerIdleTimeoutSec,
		StartServer:    true,
	})
	if err != nil {
		return bootstrapResult{}, err
	}

	stdout, stderr, err := r.runRemoteShell(ctx, script, nil, broker)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return bootstrapResult{}, fmt.Errorf("SSH connection failed: %s", msg)
	}
	res, err := parseBootstrapOutput(stdout, nonce)
	if err != nil {
		return res, err
	}

	if res.Status == "NEED_UPLOAD" {
		progress(fmt.Sprintf("Remote %s/%s needs server binary; preparing local upload…", res.OS, res.Arch))
		localBin, err := resolveLocalServerBinary(ctx, r.opts, res.OS, res.Arch, r.logs.Add)
		if err != nil {
			return res, err
		}
		digest, err := sha256FileHex(localBin)
		if err != nil {
			return res, fmt.Errorf("hash local server binary: %w", err)
		}
		progress(fmt.Sprintf("Uploading SunBook server (%s/%s) to %s…", res.OS, res.Arch, r.opts.Target.Display()))
		if err := r.uploadBinary(ctx, localBin, res.BinDir, digest, broker); err != nil {
			return res, fmt.Errorf("upload server binary: %w", err)
		}

		progress("Starting remote SunBook server daemon…")
		nonce2 := randomNonce()
		script2, err := buildBootstrapScript(bootstrapParams{
			Nonce:          nonce2,
			BuildID:        r.opts.ServerBuildID,
			ReleaseVersion: r.opts.ReleaseVersion,
			DownloadMode:   "off", // binary was just uploaded and verified
			IdleTimeoutSec: r.opts.Config.SSH.ServerIdleTimeoutSec,
			StartServer:    true,
		})
		if err != nil {
			return res, err
		}
		stdout2, stderr2, err := r.runRemoteShell(ctx, script2, nil, broker)
		if err != nil {
			msg := strings.TrimSpace(stderr2)
			if msg == "" {
				msg = err.Error()
			}
			return res, fmt.Errorf("start remote server failed: %s", msg)
		}
		res, err = parseBootstrapOutput(stdout2, nonce2)
		if err != nil {
			return res, err
		}
	}

	if res.Status != "READY" || res.Socket == "" || res.Token == "" || res.Bin == "" {
		return res, errors.New("remote server bootstrap did not reach READY state")
	}
	progress(fmt.Sprintf("Remote server ready (PID %d · %s/%s)", res.PID, res.OS, res.Arch))
	return res, nil
}

func (r *sshRunner) uploadBinary(ctx context.Context, localBin, remoteBinDir, digest string, broker *askpass.Broker) error {
	f, err := os.Open(localBin)
	if err != nil {
		return err
	}
	defer f.Close()

	uploadCmd := buildUploadCommand(remoteBinDir, digest, r.opts.ServerBuildID)
	args := append(r.baseArgs(true), uploadCmd)
	_, stderr, err := r.execSSH(ctx, args, "", f, broker)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}

// Connect bootstraps/deploys the remote SunBook server, opens the multiplexed
// tunnel, authenticates, and returns an active *RemoteBackend.
func Connect(ctx context.Context, opts ConnectOptions) (*RemoteBackend, error) {
	if err := opts.Target.Validate(); err != nil {
		return nil, err
	}
	if opts.Version == "" {
		opts.Version = "0.6.3"
	}
	if opts.ServerBuildID == "" {
		opts.ServerBuildID = opts.Version
	}

	logs := NewLogBuffer(500, opts.OnLog)
	runner := newSSHRunner(opts, logs)

	var broker *askpass.Broker
	if opts.AskpassHandler != nil {
		var err error
		broker, err = askpass.StartBroker(ctx, opts.Executable, opts.AskpassHandler)
		if err != nil {
			return nil, fmt.Errorf("start SSH askpass broker: %w", err)
		}
		defer broker.Close()
	}

	boot, err := runner.bootstrapAndStart(ctx, broker)
	if err != nil {
		return nil, err
	}

	if opts.OnProgress != nil {
		opts.OnProgress("Establishing multiplexed RPC channel…")
	}
	tunnelCtx, tunnelCancel := context.WithCancel(context.Background())
	tunnel, err := runner.openAttachTunnel(tunnelCtx, boot.Bin, boot.Socket, broker)
	if err != nil {
		tunnelCancel()
		return nil, fmt.Errorf("attach to remote server: %w", err)
	}

	rb, err := newRemoteBackend(ctx, tunnel, tunnelCancel, boot, runner, logs)
	if err != nil {
		_ = tunnel.Close()
		tunnelCancel()
		return nil, err
	}
	logs.Add(fmt.Sprintf("Connected to %s (%s/%s, server %s, PID %d)", opts.Target.Display(), boot.OS, boot.Arch, rb.target.ServerVersion, rb.target.ServerPID))
	return rb, nil
}

// KillRemoteServer terminates the remote sunbook --server daemon for opts.Target.
func KillRemoteServer(ctx context.Context, opts ConnectOptions) error {
	if err := opts.Target.Validate(); err != nil {
		return err
	}
	logs := NewLogBuffer(100, opts.OnLog)
	runner := newSSHRunner(opts, logs)
	var broker *askpass.Broker
	if opts.AskpassHandler != nil {
		var err error
		broker, err = askpass.StartBroker(ctx, opts.Executable, opts.AskpassHandler)
		if err != nil {
			return err
		}
		defer broker.Close()
	}
	script := buildKillServerScript(opts.ServerBuildID)
	_, stderr, err := runner.runRemoteShell(ctx, script, nil, broker)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("kill remote server: %s", msg)
	}
	return nil
}
