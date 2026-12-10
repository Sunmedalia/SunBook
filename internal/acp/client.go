package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sourcegraph/jsonrpc2"
)

// TailBuffer retains up to max bytes of the most recent stderr output from an ACP process.
type TailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func NewTailBuffer(maxBytes int) *TailBuffer {
	if maxBytes <= 0 {
		maxBytes = 16 * 1024
	}
	return &TailBuffer{max: maxBytes}
}

func (b *TailBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	if excess := len(b.buf) + len(p) - b.max; excess > 0 {
		copy(b.buf, b.buf[excess:])
		b.buf = b.buf[:len(b.buf)-excess]
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *TailBuffer) String() string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// HostHandler implements client-side callbacks invoked by an ACP Agent.
// OnSessionUpdate is invoked strictly in wire order; all other methods run concurrently.
type HostHandler interface {
	OnSessionUpdate(sessionID string, update ParsedUpdate)
	RequestPermission(ctx context.Context, req RequestPermissionParams) (RequestPermissionResult, error)
	ReadTextFile(ctx context.Context, req ReadTextFileParams) (string, error)
	WriteTextFile(ctx context.Context, req WriteTextFileParams) error
	CreateTerminal(ctx context.Context, req TerminalCreateParams) (string, error)
	TerminalOutput(ctx context.Context, sessionID, terminalID string) (TerminalOutputResult, error)
	TerminalWaitForExit(ctx context.Context, sessionID, terminalID string) (TerminalWaitForExitResult, error)
	TerminalKill(ctx context.Context, sessionID, terminalID string) error
	TerminalRelease(ctx context.Context, sessionID, terminalID string) error
	OnProcessExit(err error, stderrTail string)
}

// StartOptions configures launching or attaching an ACP client connection.
type StartOptions struct {
	AgentID         string
	Name            string
	Command         string
	Args            []string
	Env             map[string]string
	Root            string
	ClientVersion   string
	InitTimeout     time.Duration
	WriteTimeout    time.Duration
	MaxMessageBytes int
	Capabilities    ClientCapabilities
}

type stdioTransport struct {
	io.ReadCloser
	writer io.WriteCloser
	inOnce sync.Once
	once   sync.Once
}

func (t *stdioTransport) Write(p []byte) (int, error) { return t.writer.Write(p) }

func (t *stdioTransport) CloseInput() error {
	var err error
	t.inOnce.Do(func() {
		err = t.writer.Close()
	})
	return err
}

func (t *stdioTransport) Close() error {
	t.once.Do(func() {
		_ = t.CloseInput()
		_ = t.ReadCloser.Close()
	})
	return nil
}

// Client manages a single bidirectional JSON-RPC 2.0 ACP connection.
type Client struct {
	opts         StartOptions
	handler      HostHandler
	conn         *jsonrpc2.Conn
	rw           io.ReadWriteCloser
	cmd          *exec.Cmd
	pid          int
	stderr       *TailBuffer
	closeExtra   func()
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
	writeTimeout time.Duration

	mu              sync.RWMutex
	initResult      InitializeResult
	activeSessionID string
	turnActive      bool

	closing   atomic.Bool
	closeOnce sync.Once
	failOnce  sync.Once
}

// Start spawns a local ACP agent subprocess in its own process group and completes
// the ACP initialize handshake.
func Start(parent context.Context, opts StartOptions, handler HostHandler) (*Client, error) {
	if strings.TrimSpace(opts.Command) == "" {
		return nil, errors.New("acp agent command is required")
	}
	ctx, cancel := context.WithCancel(parent)
	// Do NOT use exec.CommandContext so Close() can perform graceful EOF ->
	// SIGTERM(-pgid) -> SIGKILL(-pgid) teardown instead of an immediate leader-only SIGKILL.
	cmd := exec.Command(opts.Command, opts.Args...)
	if opts.Root != "" {
		cmd.Dir = opts.Root
	}
	configureProcGroup(cmd)
	if len(opts.Env) > 0 {
		cmd.Env = mergeProcessEnv(os.Environ(), opts.Env)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		cancel()
		return nil, err
	}
	stderr := NewTailBuffer(16 * 1024)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		cancel()
		return nil, fmt.Errorf("start acp agent %s: %w", opts.Command, err)
	}
	closeJob := attachProcGroupJob(cmd)
	tr := &stdioTransport{ReadCloser: out, writer: in}
	return startClient(parent, ctx, cancel, opts, cmd, stderr, tr, cmd.Wait, closeJob, handler)
}

// StartStreamWithStderr attaches an ACP client over an already-connected bidirectional
// stream (such as a Remote-SSH mux stream or in-memory test pipe) and runs initialize.
func StartStreamWithStderr(parent context.Context, opts StartOptions, rw io.ReadWriteCloser, stderr *TailBuffer, wait func() error, closeExtra func(), handler HostHandler) (*Client, error) {
	ctx, cancel := context.WithCancel(parent)
	return startClient(parent, ctx, cancel, opts, nil, stderr, rw, wait, closeExtra, handler)
}

func startClient(
	parent context.Context,
	ctx context.Context,
	cancel context.CancelFunc,
	opts StartOptions,
	cmd *exec.Cmd,
	stderr *TailBuffer,
	rw io.ReadWriteCloser,
	wait func() error,
	closeExtra func(),
	handler HostHandler,
) (*Client, error) {
	if opts.ClientVersion == "" {
		opts.ClientVersion = "0.1.0"
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = 10 * time.Second
	}
	if opts.InitTimeout <= 0 {
		opts.InitTimeout = 20 * time.Second
	}
	var pid int
	if cmd != nil && cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	c := &Client{
		opts:         opts,
		handler:      handler,
		rw:           rw,
		cmd:          cmd,
		pid:          pid,
		stderr:       stderr,
		closeExtra:   closeExtra,
		ctx:          ctx,
		cancel:       cancel,
		done:         make(chan struct{}),
		writeTimeout: opts.WriteTimeout,
	}
	codec := NDJSONObjectCodec{MaxBytes: opts.MaxMessageBytes}
	stream := jsonrpc2.NewBufferedStream(rw, codec)
	// Use selective sync/async handler so session/update notifications preserve
	// strict wire ordering while inbound requests run concurrently without blocking.
	c.conn = jsonrpc2.NewConn(ctx, stream, clientRPCHandler{c: c}, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))

	stopParentWatch := context.AfterFunc(parent, func() {
		go c.Close()
	})

	var waitCh chan error
	if wait != nil {
		waitCh = make(chan error, 1)
		go func() {
			waitCh <- wait()
		}()
	}

	go func() {
		var err error
		if waitCh != nil {
			select {
			case err = <-waitCh:
			case <-c.conn.DisconnectNotify():
				if c.closing.Load() {
					// Close() owns the graceful EOF -> SIGTERM -> SIGKILL sequence.
					err = <-waitCh
				} else {
					// Protocol/codec disconnect (e.g. oversized frame or write watchdog)
					// while subprocess is still running: tear down the process group.
					c.closeTransport()
					if pid > 0 {
						signalProcGroupTerm(pid)
						select {
						case err = <-waitCh:
						case <-time.After(300 * time.Millisecond):
							signalProcGroupKill(pid)
							select {
							case err = <-waitCh:
							case <-time.After(200 * time.Millisecond):
								err = errors.New("acp connection closed")
							}
						}
					} else {
						select {
						case err = <-waitCh:
						case <-time.After(200 * time.Millisecond):
							err = errors.New("acp connection closed")
						}
					}
					if err == nil {
						err = errors.New("acp connection closed")
					}
				}
			}
		} else {
			<-c.conn.DisconnectNotify()
		}
		stopParentWatch()
		unexpected := !c.closing.Load() && parent.Err() == nil
		cancel()
		c.closeTransport()
		close(c.done)
		if unexpected && handler != nil {
			handler.OnProcessExit(err, c.RecentStderr())
		}
	}()

	initCtx, initCancel := context.WithTimeout(ctx, opts.InitTimeout)
	defer initCancel()
	var res InitializeResult
	params := InitializeParams{
		ProtocolVersion:    ProtocolVersion,
		ClientCapabilities: opts.Capabilities,
		ClientInfo: &ClientInfo{
			Name:    "sunbook",
			Title:   "SunBook",
			Version: opts.ClientVersion,
		},
	}
	if err := c.call(initCtx, MethodInitialize, params, &res); err != nil {
		c.Close()
		if hint := lastNonEmptyLine(c.RecentStderr(), 200); hint != "" {
			return nil, fmt.Errorf("acp initialize %s: %w (%s)", opts.Command, err, hint)
		}
		return nil, fmt.Errorf("acp initialize %s: %w", opts.Command, err)
	}
	if res.ProtocolVersion != 0 && res.ProtocolVersion != ProtocolVersion {
		c.Close()
		return nil, fmt.Errorf("acp agent selected unsupported protocolVersion %d (expected %d)", res.ProtocolVersion, ProtocolVersion)
	}
	c.mu.Lock()
	c.initResult = res
	c.mu.Unlock()
	return c, nil
}

type clientRPCHandler struct {
	c *Client
}

func (h clientRPCHandler) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Method == MethodSessionUpdate && req.Notif {
		h.c.handleSessionUpdate(req)
		return
	}
	go h.c.handleInbound(ctx, conn, req)
}

func (c *Client) handleSessionUpdate(req *jsonrpc2.Request) {
	if c.handler == nil || req.Params == nil {
		return
	}
	var notif SessionUpdateNotification
	if err := json.Unmarshal(*req.Params, &notif); err != nil {
		return
	}
	parsed, err := ParseSessionUpdate(notif.Update)
	if err != nil {
		return
	}
	c.handler.OnSessionUpdate(notif.SessionID, parsed)
}

func (c *Client) handleInbound(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Notif {
		if req.Method == MethodSessionUpdate {
			c.handleSessionUpdate(req)
		}
		return
	}
	var (
		result any
		rpcErr *jsonrpc2.Error
	)
	if c.handler == nil {
		rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "client handler unavailable"}
	} else {
		switch req.Method {
		case MethodSessionRequestPermission:
			var p RequestPermissionParams
			if err := unmarshalReqParams(req, &p); err != nil {
				rpcErr = invalidParamsErr(err)
			} else {
				res, err := c.handler.RequestPermission(ctx, p)
				if err != nil {
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
						result = CancelledPermissionResult()
					} else {
						rpcErr = internalErr(err)
					}
				} else {
					result = res
				}
			}

		case MethodFSReadTextFile:
			if c.opts.Capabilities.FS == nil || !c.opts.Capabilities.FS.ReadTextFile {
				rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "fs/read_text_file not enabled"}
			} else {
				var p ReadTextFileParams
				if err := unmarshalReqParams(req, &p); err != nil {
					rpcErr = invalidParamsErr(err)
				} else {
					content, err := c.handler.ReadTextFile(ctx, p)
					if err != nil {
						rpcErr = mapHostError(err)
					} else {
						result = ReadTextFileResult{Content: content}
					}
				}
			}

		case MethodFSWriteTextFile:
			if c.opts.Capabilities.FS == nil || !c.opts.Capabilities.FS.WriteTextFile {
				rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "fs/write_text_file not enabled"}
			} else {
				var p WriteTextFileParams
				if err := unmarshalReqParams(req, &p); err != nil {
					rpcErr = invalidParamsErr(err)
				} else if err := c.handler.WriteTextFile(ctx, p); err != nil {
					rpcErr = mapHostError(err)
				} else {
					result = map[string]any{}
				}
			}

		case MethodTerminalCreate:
			if !c.opts.Capabilities.Terminal {
				rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "terminal capability not enabled"}
			} else {
				var p TerminalCreateParams
				if err := unmarshalReqParams(req, &p); err != nil {
					rpcErr = invalidParamsErr(err)
				} else {
					id, err := c.handler.CreateTerminal(ctx, p)
					if err != nil {
						rpcErr = mapHostError(err)
					} else {
						result = TerminalCreateResult{TerminalID: id}
					}
				}
			}

		case MethodTerminalOutput:
			if !c.opts.Capabilities.Terminal {
				rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "terminal capability not enabled"}
			} else {
				var p TerminalIDParams
				if err := unmarshalReqParams(req, &p); err != nil {
					rpcErr = invalidParamsErr(err)
				} else {
					out, err := c.handler.TerminalOutput(ctx, p.SessionID, p.TerminalID)
					if err != nil {
						rpcErr = mapHostError(err)
					} else {
						result = out
					}
				}
			}

		case MethodTerminalWaitForExit:
			if !c.opts.Capabilities.Terminal {
				rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "terminal capability not enabled"}
			} else {
				var p TerminalIDParams
				if err := unmarshalReqParams(req, &p); err != nil {
					rpcErr = invalidParamsErr(err)
				} else {
					res, err := c.handler.TerminalWaitForExit(ctx, p.SessionID, p.TerminalID)
					if err != nil {
						rpcErr = mapHostError(err)
					} else {
						result = res
					}
				}
			}

		case MethodTerminalKill:
			if !c.opts.Capabilities.Terminal {
				rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "terminal capability not enabled"}
			} else {
				var p TerminalIDParams
				if err := unmarshalReqParams(req, &p); err != nil {
					rpcErr = invalidParamsErr(err)
				} else if err := c.handler.TerminalKill(ctx, p.SessionID, p.TerminalID); err != nil {
					rpcErr = mapHostError(err)
				} else {
					result = map[string]any{}
				}
			}

		case MethodTerminalRelease:
			if !c.opts.Capabilities.Terminal {
				rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "terminal capability not enabled"}
			} else {
				var p TerminalIDParams
				if err := unmarshalReqParams(req, &p); err != nil {
					rpcErr = invalidParamsErr(err)
				} else if err := c.handler.TerminalRelease(ctx, p.SessionID, p.TerminalID); err != nil {
					rpcErr = mapHostError(err)
				} else {
					result = map[string]any{}
				}
			}

		default:
			rpcErr = &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unsupported method: " + req.Method}
		}
	}

	wctx, wcancel := context.WithTimeout(c.ctx, c.writeTimeout)
	defer wcancel()
	stop := c.guardWrite(wctx)
	defer stop()
	if rpcErr != nil {
		_ = conn.ReplyWithError(wctx, req.ID, rpcErr)
		return
	}
	_ = conn.Reply(wctx, req.ID, result)
}

func unmarshalReqParams(req *jsonrpc2.Request, dst any) error {
	if req.Params == nil {
		return errors.New("missing params")
	}
	return json.Unmarshal(*req.Params, dst)
}

func invalidParamsErr(err error) *jsonrpc2.Error {
	return &jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: err.Error()}
}

func internalErr(err error) *jsonrpc2.Error {
	return &jsonrpc2.Error{Code: jsonrpc2.CodeInternalError, Message: err.Error()}
}

func mapHostError(err error) *jsonrpc2.Error {
	var rpcErr *jsonrpc2.Error
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	switch {
	case errors.Is(err, ErrPathOutsideWorkspace), errors.Is(err, ErrProtectedPath), errors.Is(err, ErrInvalidTextContent), errors.Is(err, ErrFileTooLarge):
		return &jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: err.Error()}
	default:
		return &jsonrpc2.Error{Code: jsonrpc2.CodeInternalError, Message: err.Error()}
	}
}

// InitResult returns the negotiated capabilities and agent metadata from initialize.
func (c *Client) InitResult() InitializeResult {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.initResult
}

// RecentStderr returns up to the last 16 KiB of stderr written by the agent process.
func (c *Client) RecentStderr() string {
	if c == nil || c.stderr == nil {
		return ""
	}
	return c.stderr.String()
}

// Done is closed when the underlying process or transport has exited.
func (c *Client) Done() <-chan struct{} { return c.done }

// Authenticate invokes the ACP authenticate method with methodID.
func (c *Client) Authenticate(ctx context.Context, methodID string) error {
	return c.call(ctx, MethodAuthenticate, AuthenticateParams{MethodID: methodID}, nil)
}

// NewSession creates a fresh ACP conversation session rooted at cwd.
func (c *Client) NewSession(ctx context.Context, cwd string, mcpServers []map[string]any) (SessionNewResult, error) {
	if mcpServers == nil {
		mcpServers = []map[string]any{}
	}
	var res SessionNewResult
	if err := c.call(ctx, MethodSessionNew, SessionNewParams{CWD: cwd, MCPServers: mcpServers}, &res); err != nil {
		return SessionNewResult{}, err
	}
	c.mu.Lock()
	c.activeSessionID = res.SessionID
	c.mu.Unlock()
	return res, nil
}

// LoadSession resumes a previously created ACP session when supported by the agent.
func (c *Client) LoadSession(ctx context.Context, sessionID, cwd string, mcpServers []map[string]any) (SessionLoadResult, error) {
	if mcpServers == nil {
		mcpServers = []map[string]any{}
	}
	var res SessionLoadResult
	if err := c.call(ctx, MethodSessionLoad, SessionLoadParams{
		SessionID:  sessionID,
		CWD:        cwd,
		MCPServers: mcpServers,
	}, &res); err != nil {
		return SessionLoadResult{}, err
	}
	c.mu.Lock()
	c.activeSessionID = sessionID
	c.mu.Unlock()
	return res, nil
}

// ListSessions queries an ACP agent's session/list endpoint for resumable sessions.
func (c *Client) ListSessions(ctx context.Context, cwd, cursor string) (SessionListResult, error) {
	var res SessionListResult
	if err := c.call(ctx, MethodSessionList, SessionListParams{
		CWD:    cwd,
		Cursor: cursor,
	}, &res); err != nil {
		return SessionListResult{}, err
	}
	return res, nil
}

// Prompt sends a user turn and blocks until the agent finishes and returns StopReason.
// While waiting, session/update notifications and agent requests flow asynchronously.
func (c *Client) Prompt(ctx context.Context, sessionID string, blocks []ContentBlock) (SessionPromptResult, error) {
	if blocks == nil {
		blocks = []ContentBlock{}
	}
	c.mu.Lock()
	c.activeSessionID = sessionID
	c.turnActive = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.turnActive = false
		c.mu.Unlock()
	}()
	var res SessionPromptResult
	if err := c.callLong(ctx, MethodSessionPrompt, SessionPromptParams{
		SessionID: sessionID,
		Prompt:    blocks,
	}, &res); err != nil {
		return SessionPromptResult{}, err
	}
	return res, nil
}

// Cancel sends a session/cancel notification to interrupt an in-flight prompt turn.
func (c *Client) Cancel(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	wctx, cancel := context.WithTimeout(ctx, c.writeTimeout)
	defer cancel()
	stop := c.guardWrite(wctx)
	defer stop()
	return c.conn.Notify(wctx, MethodSessionCancel, SessionCancelParams{SessionID: sessionID})
}

// SetMode switches the active session operating mode (e.g. code/plan/ask).
func (c *Client) SetMode(ctx context.Context, sessionID, modeID string) error {
	return c.call(ctx, MethodSessionSetMode, SessionSetModeParams{
		SessionID: sessionID,
		ModeID:    modeID,
	}, nil)
}

// SetConfigOption updates a session-scoped config option (such as model or reasoning_effort).
func (c *Client) SetConfigOption(ctx context.Context, sessionID, configID, value string) (SessionSetConfigOptionResult, error) {
	var res SessionSetConfigOptionResult
	err := c.call(ctx, MethodSessionSetConfigOption, SessionSetConfigOptionParams{
		SessionID: sessionID,
		ConfigID:  configID,
		Value:     value,
	}, &res)
	return res, err
}

// SetModel switches the active model for ACP agents advertising legacy session models state.
func (c *Client) SetModel(ctx context.Context, sessionID, modelID string) error {
	return c.call(ctx, MethodSessionSetModel, SessionSetModelParams{
		SessionID: sessionID,
		ModelID:   modelID,
	}, nil)
}

func (c *Client) call(ctx context.Context, method string, params, out any) error {
	wctx, cancel := context.WithTimeout(ctx, c.writeTimeout)
	defer cancel()
	stop := c.guardWrite(wctx)
	waiter, err := c.conn.DispatchCall(wctx, method, params)
	stop()
	if err != nil {
		return err
	}
	return waiter.Wait(ctx, out)
}

// callLong guards only the outbound write against pipe stalls while allowing
// long-running prompt turns to proceed indefinitely until ctx is canceled.
func (c *Client) callLong(ctx context.Context, method string, params, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, c.writeTimeout)
	defer cancel()
	stop := c.guardWrite(wctx)
	waiter, err := c.conn.DispatchCall(wctx, method, params)
	stop()
	if err != nil {
		return err
	}
	return waiter.Wait(ctx, out)
}

func (c *Client) guardWrite(ctx context.Context) func() bool {
	return context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && c.ctx.Err() == nil {
			c.failOnce.Do(func() {
				c.cancel()
				c.closeTransport()
			})
		}
	})
}

// closeTransport closes the underlying byte stream so jsonrpc2's readMessages loop
// sees EOF and performs safe teardown without concurrent Conn.Close panics.
func (c *Client) closeTransport() {
	if c.rw != nil {
		_ = c.rw.Close()
		return
	}
	if c.conn != nil {
		_ = c.conn.Close()
	}
}

// Close gracefully interrupts any active turn, closes stdin/transport, and terminates
// the subprocess group (SIGTERM -> SIGKILL) without leaving orphan child processes.
func (c *Client) Close() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		c.closing.Store(true)
		c.mu.RLock()
		sid := c.activeSessionID
		turnActive := c.turnActive
		c.mu.RUnlock()
		if turnActive && sid != "" && c.conn != nil && c.ctx.Err() == nil {
			cancelCtx, done := context.WithTimeout(context.Background(), 150*time.Millisecond)
			stop := context.AfterFunc(cancelCtx, func() { c.closeTransport() })
			_ = c.conn.Notify(cancelCtx, MethodSessionCancel, SessionCancelParams{SessionID: sid})
			stop()
			done()
		}
		c.cancel()
		if c.cmd != nil && c.pid > 0 {
			// Signal EOF on stdin first so well-behaved agents can exit gracefully.
			if st, ok := c.rw.(*stdioTransport); ok {
				_ = st.CloseInput()
			} else {
				c.closeTransport()
			}
			select {
			case <-c.done:
			case <-time.After(300 * time.Millisecond):
				signalProcGroupTerm(c.pid)
				select {
				case <-c.done:
				case <-time.After(300 * time.Millisecond):
					signalProcGroupKill(c.pid)
					select {
					case <-c.done:
					case <-time.After(200 * time.Millisecond):
					}
				}
			}
			// Ensure no background grandchildren remain alive in the process group
			// even if the leader exited promptly on EOF or SIGTERM.
			reapLingeringProcGroup(c.pid)
			c.closeTransport()
		} else {
			c.closeTransport()
		}
		if c.closeExtra != nil {
			c.closeExtra()
		}
	})
}

func lastNonEmptyLine(s string, maxChars int) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			if maxChars > 0 && len(line) > maxChars {
				return line[:maxChars] + "…"
			}
			return line
		}
	}
	return ""
}

func mergeProcessEnv(base []string, overrides map[string]string) []string {
	norm := func(k string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(k)
		}
		return k
	}
	out := make([]string, 0, len(base)+len(overrides))
	idx := make(map[string]int, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		nk := norm(k)
		if pos, exists := idx[nk]; exists {
			out[pos] = kv
		} else {
			idx[nk] = len(out)
			out = append(out, kv)
		}
	}
	for k, v := range overrides {
		if k == "" {
			continue
		}
		nk := norm(k)
		kv := k + "=" + v
		if pos, exists := idx[nk]; exists {
			out[pos] = kv
		} else {
			idx[nk] = len(out)
			out = append(out, kv)
		}
	}
	return out
}
