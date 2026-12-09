package sshclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/acp"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/remote/askpass"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/search"
	"sunbook/internal/sysmetrics"
	"sunbook/internal/terminal"
	"sunbook/internal/toolmgr"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

var ErrRemoteDisconnected = errors.New("remote SSH connection lost")

type searchWaiter struct {
	onBatch func([]search.Hit)
	done    chan protocol.SearchDoneNotification
}

type lspStderrKey struct {
	conn     *jsonrpc2.Conn
	streamID uint32
}

type clientRPCHandler struct {
	rb *RemoteBackend
}

func (h clientRPCHandler) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	// Deliver LSP stderr chunks and remote watch notifications strictly in-order
	// on the connection reader goroutine; both handlers are bounded and never block.
	switch req.Method {
	case protocol.NotifyLSPStderr:
		h.rb.handleLSPStderr(conn, req)
		return
	case protocol.NotifyWatchEvents:
		h.rb.handleWatchEvents(conn, req)
		return
	}
	if req.Method == protocol.NotifyACPStderr {
		h.rb.handleACPStderr(conn, req)
		return
	}
	go h.rb.Handle(ctx, conn, req)
}

// RemoteBackend implements workspace.Backend over a multiplexed JSON-RPC 2.0
// session connected to a remote SunBook Server daemon.
type RemoteBackend struct {
	runner *sshRunner
	logs   *LogBuffer

	reconnectSem    chan struct{} // cap 1; serializes manual & automatic reconnects
	reconnectDelays []time.Duration
	closeCh         chan struct{}

	mu            sync.RWMutex
	target        workspace.Target
	caps          map[string]bool
	boot          bootstrapResult
	state         workspace.ConnState
	stateListener func(workspace.ConnState, string)
	muxSess       *mux.Session
	rpcConn       *jsonrpc2.Conn
	tunnelCancel  context.CancelFunc
	connGen       uint64
	closed        bool
	reconnecting  bool
	autoReconn    bool

	searchSeq atomic.Uint64
	searchMu  sync.Mutex
	searches  map[uint64]*searchWaiter

	formatSeq atomic.Uint64

	lspStderrMu sync.Mutex
	lspStderr   map[lspStderrKey]*lsp.TailBuffer

	acpStderrMu sync.Mutex
	acpStderr   map[lspStderrKey]*acp.TailBuffer

	toolInstallSeq atomic.Uint64
	toolProgressMu sync.Mutex
	toolProgress   map[uint64]func(toolmgr.ProgressEvent)
	toolCfg        *protocol.HostConfigureToolsParams

	watchGenSeq atomic.Uint64
	watcherMu   sync.Mutex
	watcher     *RemoteWatcher

	ports *portManager

	proxyMu sync.Mutex
	proxy   *remoteProxy
}

var defaultReconnectDelays = []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}

// NewRemoteBackendFromConn connects a RemoteBackend directly over an existing
// io.ReadWriteCloser (such as a Unix socket to a local server.Start instance).
// Useful for end-to-end integration tests without spawning OpenSSH.
func NewRemoteBackendFromConn(ctx context.Context, rw io.ReadWriteCloser, token, buildID string, target workspace.Target) (*RemoteBackend, error) {
	logs := NewLogBuffer(200, nil)
	boot := bootstrapResult{Token: token}
	rb := &RemoteBackend{
		logs:            logs,
		reconnectSem:    make(chan struct{}, 1),
		reconnectDelays: defaultReconnectDelays,
		closeCh:         make(chan struct{}),
		target:          target,
		boot:            boot,
		state:           workspace.StateConnecting,
		searches:        make(map[uint64]*searchWaiter),
		lspStderr:       make(map[lspStderrKey]*lsp.TailBuffer),
		acpStderr:       make(map[lspStderrKey]*acp.TailBuffer),
		toolProgress:    make(map[uint64]func(toolmgr.ProgressEvent)),
	}
	rb.target.IsRemote = true
	rb.ports = newPortManager(rb)
	if err := rb.attachTransport(ctx, rw, nil, token, buildID, nil); err != nil {
		rb.ports.close()
		return nil, err
	}
	return rb, nil
}

func newRemoteBackend(ctx context.Context, rw io.ReadWriteCloser, tunnelCancel context.CancelFunc, boot bootstrapResult, runner *sshRunner, logs *LogBuffer) (*RemoteBackend, error) {
	rb := &RemoteBackend{
		runner:          runner,
		logs:            logs,
		reconnectSem:    make(chan struct{}, 1),
		reconnectDelays: defaultReconnectDelays,
		closeCh:         make(chan struct{}),
		target: workspace.Target{
			IsRemote:    true,
			Host:        runner.opts.Target.Host,
			DisplayHost: runner.opts.Target.Display(),
			User:        runner.opts.Target.User,
			Port:        runner.opts.Target.Port,
			OS:          boot.OS,
			Arch:        boot.Arch,
			Home:        boot.Home,
			Shell:       boot.Shell,
			ServerPID:   boot.PID,
		},
		boot:          boot,
		state:         workspace.StateConnecting,
		stateListener: runner.opts.OnState,
		searches:      make(map[uint64]*searchWaiter),
		lspStderr:     make(map[lspStderrKey]*lsp.TailBuffer),
		acpStderr:     make(map[lspStderrKey]*acp.TailBuffer),
		toolProgress:  make(map[uint64]func(toolmgr.ProgressEvent)),
	}
	rb.ports = newPortManager(rb)
	if err := rb.attachTransport(ctx, rw, tunnelCancel, boot.Token, runner.opts.ServerBuildID, nil); err != nil {
		rb.ports.close()
		return nil, err
	}
	return rb, nil
}

// retireTransport closes the mux session and cancels the tunnel context.
// It intentionally closes m instead of calling jsonrpc2.Conn.Close concurrently
// with jsonrpc2's readMessages loop (working around a send-on-closed-channel
// race in sourcegraph/jsonrpc2@v0.2.1 when Close races with an incoming reply):
// closing m tears down ControlStream so readMessages observes EOF/close and
// closes the jsonrpc2.Conn safely on its own goroutine.
func retireTransport(m *mux.Session, cancel context.CancelFunc) {
	if m != nil {
		_ = m.Close()
	}
	if cancel != nil {
		cancel()
	}
}

func (r *RemoteBackend) attachTransport(ctx context.Context, rw io.ReadWriteCloser, tunnelCancel context.CancelFunc, token, buildID string, newBoot *bootstrapResult) error {
	m := mux.NewClient(rw)
	rpcStream := jsonrpc2.NewBufferedStream(m.ControlStream(), jsonrpc2.VSCodeObjectCodec{})
	rpcConn := jsonrpc2.NewConn(context.Background(), rpcStream, clientRPCHandler{rb: r}, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))

	helloCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var hello protocol.AuthHelloResult
	err := rpcConn.Call(helloCtx, protocol.MethodAuthHello, protocol.AuthHelloParams{
		ProtocolVersion: protocol.ProtocolVersion,
		ClientBuildID:   buildID,
		Token:           token,
		Capabilities: []string{
			protocol.CapWatchV1,
			protocol.CapNetDialV1,
			protocol.CapNetDialOwnerV1,
			protocol.CapNetPortsV1,
		},
	}, &hello)
	if err != nil {
		_ = m.Close()
		return protocol.DecodeError(err)
	}

	caps := make(map[string]bool, len(hello.Capabilities))
	for _, capName := range hello.Capabilities {
		if capName != "" {
			caps[capName] = true
		}
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		retireTransport(m, tunnelCancel)
		return ErrRemoteDisconnected
	}
	oldMux := r.muxSess
	oldCancel := r.tunnelCancel

	r.muxSess = m
	r.rpcConn = rpcConn
	r.tunnelCancel = tunnelCancel
	r.connGen++
	curGen := r.connGen
	r.caps = caps
	if newBoot != nil {
		r.boot = *newBoot
	}
	r.target.OS = hello.OS
	r.target.Arch = hello.Arch
	if hello.Home != "" {
		r.target.Home = hello.Home
	}
	if hello.Shell != "" {
		r.target.Shell = hello.Shell
	}
	r.target.ServerVersion = hello.ServerVersion
	r.target.ServerPID = hello.PID
	r.target.Capabilities = append([]string(nil), hello.Capabilities...)
	r.state = workspace.StateConnected
	listener := r.stateListener
	var pendingToolCfg *protocol.HostConfigureToolsParams
	if r.toolCfg != nil {
		cp := cloneHostConfigureToolsParams(*r.toolCfg)
		pendingToolCfg = &cp
	}
	r.mu.Unlock()

	// Retire the replaced transport AFTER installing the authenticated replacement.
	// Because r.muxSess already points to m, oldMux's OnClose callback ignores this
	// intentional retirement.
	retireTransport(oldMux, oldCancel)

	if pendingToolCfg != nil {
		r.syncRemoteToolConfig(ctx, rpcConn, *pendingToolCfg)
	}
	r.watcherMu.Lock()
	activeWatcher := r.watcher
	r.watcherMu.Unlock()
	if activeWatcher != nil {
		activeWatcher.onTransportConnected(curGen, rpcConn, caps)
	}
	if r.ports != nil {
		r.ports.onTransportConnected(caps)
	}

	if listener != nil {
		listener(workspace.StateConnected, "")
	}

	m.StartHeartbeat(15*time.Second, 10*time.Second)
	m.SetOnClose(func(closeErr error) {
		r.onTransportLost(m, closeErr)
	})
	return nil
}

func (r *RemoteBackend) onTransportLost(lost *mux.Session, err error) {
	r.mu.Lock()
	if r.closed || r.muxSess != lost {
		r.mu.Unlock()
		return
	}
	oldCancel := r.tunnelCancel
	r.rpcConn = nil
	r.muxSess = nil
	r.tunnelCancel = nil
	lostGen := r.connGen
	startAuto := r.runner != nil && !r.autoReconn
	if startAuto {
		r.autoReconn = true
		r.state = workspace.StateReconnecting
	} else if r.reconnecting || r.autoReconn {
		r.state = workspace.StateReconnecting
	} else {
		r.state = workspace.StateDisconnected
	}
	stateAfter := r.state
	listener := r.stateListener
	r.mu.Unlock()

	retireTransport(nil, oldCancel)
	r.watcherMu.Lock()
	activeWatcher := r.watcher
	r.watcherMu.Unlock()
	if activeWatcher != nil {
		activeWatcher.onTransportLost(lostGen)
	}
	if r.ports != nil {
		r.ports.onTransportLost()
	}
	if r.logs != nil && err != nil {
		r.logs.Add("Remote transport closed: " + err.Error())
	}
	if listener != nil {
		if stateAfter == workspace.StateReconnecting {
			listener(workspace.StateReconnecting, "Connection lost; reconnecting…")
		} else {
			listener(workspace.StateDisconnected, "Disconnected from remote host")
		}
	}
	if startAuto {
		go r.reconnectLoop(lostGen)
	}
}

func (r *RemoteBackend) reconnectLoop(lostGen uint64) {
	for {
		delays := r.reconnectDelays
		if len(delays) == 0 {
			delays = defaultReconnectDelays
		}
		for i, delay := range delays {
			timer := time.NewTimer(delay)
			select {
			case <-r.closeCh:
				timer.Stop()
				r.mu.Lock()
				r.autoReconn = false
				r.mu.Unlock()
				return
			case <-timer.C:
			}

			r.mu.RLock()
			closed := r.closed
			restored := r.state == workspace.StateConnected && r.muxSess != nil && r.connGen > lostGen
			r.mu.RUnlock()
			if closed || restored {
				break
			}
			if r.logs != nil {
				r.logs.Add(fmt.Sprintf("Reconnect attempt %d/%d…", i+1, len(delays)))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := r.reconnect(ctx, lostGen, true)
			cancel()
			if err == nil {
				break
			}
			if r.logs != nil {
				r.logs.Add("Reconnect attempt failed: " + err.Error())
			}
		}

		r.mu.Lock()
		if !r.closed && r.muxSess == nil && r.connGen > lostGen {
			// A newer transport installed after lostGen also dropped before we exited;
			// continue auto-reconnecting without losing the disconnect event.
			lostGen = r.connGen
			r.mu.Unlock()
			continue
		}
		r.autoReconn = false
		stillDisconnected := !r.closed && (r.state != workspace.StateConnected || r.muxSess == nil) && !r.reconnecting
		if stillDisconnected {
			r.state = workspace.StateDisconnected
		}
		listener := r.stateListener
		r.mu.Unlock()
		if stillDisconnected && listener != nil {
			listener(workspace.StateDisconnected, "Reconnect failed; click SSH badge to retry")
		}
		return
	}
}

// Reconnect re-attaches to the running remote server daemon (restarting it via
// bootstrap if the daemon exited). Manual and automatic reconnect attempts are
// serialized, and the previous transport is retired once the replacement is
// authenticated and installed.
func (r *RemoteBackend) Reconnect(ctx context.Context) error {
	return r.reconnect(ctx, 0, false)
}

func (r *RemoteBackend) reconnect(ctx context.Context, lostGen uint64, skipIfRestored bool) error {
	if r.runner == nil {
		return errors.New("reconnect unsupported on direct connection")
	}

	select {
	case r.reconnectSem <- struct{}{}:
		defer func() { <-r.reconnectSem }()
	case <-ctx.Done():
		return ctx.Err()
	case <-r.closeCh:
		return ErrRemoteDisconnected
	}

	opCtx, opCancel := context.WithCancel(ctx)
	defer opCancel()
	go func() {
		select {
		case <-r.closeCh:
			opCancel()
		case <-opCtx.Done():
		}
	}()

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrRemoteDisconnected
	}
	if skipIfRestored && r.state == workspace.StateConnected && r.muxSess != nil && r.connGen > lostGen {
		r.mu.Unlock()
		return nil
	}
	r.reconnecting = true
	hadHealthy := r.muxSess != nil && r.state == workspace.StateConnected
	r.state = workspace.StateReconnecting
	boot := r.boot
	listener := r.stateListener
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		r.reconnecting = false
		var notifyState workspace.ConnState
		var notifyDetail string
		if !r.closed && r.state == workspace.StateReconnecting {
			if r.muxSess != nil && hadHealthy {
				r.state = workspace.StateConnected
				notifyState = workspace.StateConnected
				notifyDetail = "Reconnect failed; kept existing connection"
			} else if !r.autoReconn {
				r.state = workspace.StateDisconnected
				notifyState = workspace.StateDisconnected
				notifyDetail = "Reconnect failed; click SSH badge to retry"
			}
		}
		cb := r.stateListener
		r.mu.Unlock()
		if cb != nil && notifyState != "" {
			cb(notifyState, notifyDetail)
		}
	}()

	if listener != nil {
		listener(workspace.StateReconnecting, "Reconnecting…")
	}

	// Re-resolve the local OpenSSH client binary and child PATH once for this
	// reconnect attempt (reused across fast-path attach, bootstrap, and slow-path
	// attach) so updated PATH, tool upgrades, or daemon ToolEnv take effect.
	r.runner.refreshBinary()

	var broker *askpass.Broker
	if r.runner.opts.AskpassHandler != nil {
		var err error
		broker, err = askpass.StartBroker(opCtx, r.runner.opts.Executable, r.runner.opts.AskpassHandler)
		if err != nil {
			return err
		}
		defer broker.Close()
	}

	// Fast path: re-attach directly to the still-running daemon socket.
	if boot.Bin != "" && boot.Socket != "" && boot.Token != "" {
		tunnelCtx, tunnelCancel := context.WithCancel(context.Background())
		tunnel, err := r.runner.openAttachTunnel(tunnelCtx, boot.Bin, boot.Socket, broker)
		if err != nil {
			tunnelCancel()
		} else {
			if err2 := r.attachTransport(opCtx, tunnel, tunnelCancel, boot.Token, r.runner.opts.ServerBuildID, nil); err2 == nil {
				if r.logs != nil {
					r.logs.Add("Reconnected to existing remote server daemon")
				}
				return nil
			}
			_ = tunnel.Close()
			tunnelCancel()
		}
	}

	r.mu.RLock()
	closed := r.closed
	r.mu.RUnlock()
	if closed {
		return ErrRemoteDisconnected
	}

	// Slow path: re-run bootstrap to restart the remote daemon.
	newBoot, err := r.runner.bootstrapAndStart(opCtx, broker)
	if err != nil {
		return err
	}
	tunnelCtx2, tunnelCancel2 := context.WithCancel(context.Background())
	tunnel2, err := r.runner.openAttachTunnel(tunnelCtx2, newBoot.Bin, newBoot.Socket, broker)
	if err != nil {
		tunnelCancel2()
		return err
	}
	if err := r.attachTransport(opCtx, tunnel2, tunnelCancel2, newBoot.Token, r.runner.opts.ServerBuildID, &newBoot); err != nil {
		_ = tunnel2.Close()
		tunnelCancel2()
		return err
	}
	if r.logs != nil {
		r.logs.Add("Reconnected via fresh remote server daemon")
	}
	return nil
}

// Logs returns the SSH & server connection log transcript.
func (r *RemoteBackend) Logs() string { return r.logs.String() }

// Handle processes server-to-client notifications (streaming search results and LSP stderr).
func (r *RemoteBackend) Handle(_ context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Params == nil {
		return
	}
	switch req.Method {
	case protocol.NotifySearchBatch:
		var n protocol.SearchBatchNotification
		if json.Unmarshal(*req.Params, &n) == nil {
			r.searchMu.Lock()
			w := r.searches[n.SearchID]
			r.searchMu.Unlock()
			if w != nil && w.onBatch != nil {
				w.onBatch(n.Hits)
			}
		}
	case protocol.NotifySearchDone:
		var n protocol.SearchDoneNotification
		if json.Unmarshal(*req.Params, &n) == nil {
			r.searchMu.Lock()
			w := r.searches[n.SearchID]
			delete(r.searches, n.SearchID)
			r.searchMu.Unlock()
			if w != nil {
				select {
				case w.done <- n:
				default:
				}
			}
		}
	case protocol.NotifyLSPStderr:
		r.handleLSPStderr(conn, req)
	case protocol.NotifyACPStderr:
		r.handleACPStderr(conn, req)
	case protocol.NotifyToolsProgress:
		if req.Params == nil {
			return
		}
		var n protocol.ToolsProgressNotification
		if json.Unmarshal(*req.Params, &n) == nil {
			r.toolProgressMu.Lock()
			cb := r.toolProgress[n.InstallID]
			r.toolProgressMu.Unlock()
			if cb != nil {
				cb(n.Event)
			}
		}
	case protocol.NotifyWatchEvents:
		r.handleWatchEvents(conn, req)
	}
}

func (r *RemoteBackend) handleACPStderr(conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Params == nil {
		return
	}
	var n protocol.ACPStderrNotification
	if json.Unmarshal(*req.Params, &n) == nil && n.Data != "" {
		key := lspStderrKey{conn: conn, streamID: n.StreamID}
		r.acpStderrMu.Lock()
		buf := r.acpStderr[key]
		r.acpStderrMu.Unlock()
		if buf != nil {
			_, _ = buf.Write([]byte(n.Data))
		}
	}
}

func (r *RemoteBackend) handleWatchEvents(conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	r.watcherMu.Lock()
	w := r.watcher
	r.watcherMu.Unlock()
	if w != nil {
		w.handleNotification(conn, req)
	}
}

func (r *RemoteBackend) detachWatcher(w *RemoteWatcher) {
	r.watcherMu.Lock()
	if r.watcher == w {
		r.watcher = nil
	}
	r.watcherMu.Unlock()
}

// SupportsCapability reports whether the connected remote server advertised cap
// during auth.hello capability negotiation.
func (r *RemoteBackend) SupportsCapability(capName string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.caps[capName]
}

func (r *RemoteBackend) handleLSPStderr(conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Params == nil {
		return
	}
	var n protocol.LSPStderrNotification
	if json.Unmarshal(*req.Params, &n) == nil && n.Data != "" {
		key := lspStderrKey{conn: conn, streamID: n.StreamID}
		r.lspStderrMu.Lock()
		buf := r.lspStderr[key]
		r.lspStderrMu.Unlock()
		if buf != nil {
			_, _ = buf.Write([]byte(n.Data))
		}
	}
}

func rpcOnConn(ctx context.Context, conn *jsonrpc2.Conn, method string, params, result any) error {
	if conn == nil {
		return ErrRemoteDisconnected
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	if err := conn.Call(ctx, method, params, result); err != nil {
		return protocol.DecodeError(err)
	}
	return nil
}

func (r *RemoteBackend) rpc(ctx context.Context, method string, params, result any) error {
	r.mu.RLock()
	conn := r.rpcConn
	st := r.state
	r.mu.RUnlock()
	if conn == nil || st != workspace.StateConnected {
		return ErrRemoteDisconnected
	}
	return rpcOnConn(ctx, conn, method, params, result)
}

func (r *RemoteBackend) openStreamWithConn() (*mux.Stream, *jsonrpc2.Conn, error) {
	return r.openStreamWithConnForDial(false)
}

func (r *RemoteBackend) openStreamWithConnForDial(requireOwnerCap bool) (*mux.Stream, *jsonrpc2.Conn, error) {
	r.mu.RLock()
	m := r.muxSess
	conn := r.rpcConn
	st := r.state
	hasOwnerCap := r.caps[protocol.CapNetDialOwnerV1]
	r.mu.RUnlock()
	if m == nil || conn == nil || st != workspace.StateConnected {
		return nil, nil, ErrRemoteDisconnected
	}
	if requireOwnerCap && !hasOwnerCap {
		return nil, nil, workspace.ErrPortOwnerCheckUnsupported
	}
	stStream, err := m.OpenStream()
	if err != nil {
		return nil, nil, err
	}
	return stStream, conn, nil
}

// Target / Lifecycle
func (r *RemoteBackend) Target() workspace.Target {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.target
}

func (r *RemoteBackend) ConnState() workspace.ConnState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.state
}

func (r *RemoteBackend) SetStateListener(fn func(workspace.ConnState, string)) {
	r.mu.Lock()
	r.stateListener = fn
	r.mu.Unlock()
}

func (r *RemoteBackend) SessionKey(root string) string {
	return "ssh://" + r.Target().Authority() + ":" + path.Clean(root)
}

func (r *RemoteBackend) TrustKey(dir string) string {
	return "ssh://" + r.Target().Authority() + path.Clean(dir)
}

func (r *RemoteBackend) HomeDir(context.Context) (string, error) {
	home := r.Target().Home
	if home == "" {
		return "/", nil
	}
	return home, nil
}

func (r *RemoteBackend) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	close(r.closeCh)
	r.state = workspace.StateDisconnected
	m := r.muxSess
	cancel := r.tunnelCancel
	r.rpcConn = nil
	r.muxSess = nil
	r.tunnelCancel = nil
	r.mu.Unlock()

	r.watcherMu.Lock()
	w := r.watcher
	r.watcher = nil
	r.watcherMu.Unlock()
	if w != nil {
		_ = w.Close()
	}
	if r.ports != nil {
		r.ports.close()
	}

	r.proxyMu.Lock()
	prx := r.proxy
	r.proxy = nil
	r.proxyMu.Unlock()
	if prx != nil {
		prx.close()
	}

	retireTransport(m, cancel)
	return nil
}

// FileStore implementation for editor.Document
func (r *RemoteBackend) FileStore() editor.FileStore { return remoteFileStore{r: r} }

type remoteFileStore struct{ r *RemoteBackend }

func (s remoteFileStore) OpenData(p string) (string, []byte, bool, editor.DiskState, error) {
	var res protocol.OpenFileResult
	if err := s.r.rpc(context.Background(), protocol.MethodFSOpenFile, protocol.PathParams{Path: p}, &res); err != nil {
		return "", nil, false, editor.DiskState{}, err
	}
	return res.ResolvedPath, res.Data, res.Exists, res.State, nil
}

func (s remoteFileStore) InspectDisk(p string, previous editor.DiskState, full bool) (editor.DiskState, error) {
	results, err := s.r.BatchInspectDisk(context.Background(), []workspace.DiskInspectRequest{{Path: p, Previous: previous, Full: full}})
	if err != nil {
		return editor.DiskState{}, err
	}
	if len(results) == 0 {
		return editor.DiskState{}, errors.New("empty inspect response")
	}
	res := results[0]
	if res.NotExist {
		return editor.DiskState{}, os.ErrNotExist
	}
	if res.Conflict {
		return editor.DiskState{}, editor.ErrConflict
	}
	if res.Error != "" {
		return editor.DiskState{}, errors.New(res.Error)
	}
	return res.State, nil
}

func (s remoteFileStore) SaveData(p string, content []byte, expectedHash [32]byte, existed bool, force bool) (editor.DiskState, error) {
	var res protocol.SaveFileResult
	err := s.r.rpc(context.Background(), protocol.MethodFSSaveFile, protocol.SaveFileParams{
		Path:         p,
		Content:      content,
		ExpectedHash: expectedHash,
		Existed:      existed,
		Force:        force,
	}, &res)
	return res.State, err
}

// Filesystem RPCs
func (r *RemoteBackend) Stat(ctx context.Context, p string) (workspace.FileInfo, error) {
	var res workspace.FileInfo
	err := r.rpc(ctx, protocol.MethodFSStat, protocol.PathParams{Path: p}, &res)
	return res, err
}

func (r *RemoteBackend) Lstat(ctx context.Context, p string) (workspace.FileInfo, error) {
	var res workspace.FileInfo
	err := r.rpc(ctx, protocol.MethodFSLstat, protocol.PathParams{Path: p}, &res)
	return res, err
}

func (r *RemoteBackend) EvalSymlinks(ctx context.Context, p string) (string, error) {
	var res protocol.StringResult
	err := r.rpc(ctx, protocol.MethodFSEvalSymlinks, protocol.PathParams{Path: p}, &res)
	return res.Value, err
}

func (r *RemoteBackend) ReadDir(ctx context.Context, dir string) ([]workspace.DirEntry, error) {
	var res []workspace.DirEntry
	err := r.rpc(ctx, protocol.MethodFSReadDir, protocol.PathParams{Path: dir}, &res)
	return res, err
}

func (r *RemoteBackend) ReadTree(ctx context.Context, root string, expanded map[string]bool, limit int) ([]workspace.TreeEntry, bool, error) {
	var res protocol.ReadTreeResult
	err := r.rpc(ctx, protocol.MethodFSReadTree, protocol.ReadTreeParams{Root: root, Expanded: expanded, Limit: limit}, &res)
	return res.Entries, res.Truncated, err
}

func (r *RemoteBackend) ListFiles(ctx context.Context, root string) ([]string, error) {
	var res protocol.ListFilesResult
	err := r.rpc(ctx, protocol.MethodFSListFiles, protocol.PathParams{Path: root}, &res)
	return res.Files, err
}

func (r *RemoteBackend) ReadPreview(ctx context.Context, p string, maxBytes int64) (workspace.PreviewData, error) {
	var res workspace.PreviewData
	err := r.rpc(ctx, protocol.MethodFSReadPreview, protocol.ReadPreviewParams{Path: p, MaxBytes: maxBytes}, &res)
	return res, err
}

func (r *RemoteBackend) BatchInspectDisk(ctx context.Context, reqs []workspace.DiskInspectRequest) ([]workspace.DiskInspectResult, error) {
	var res protocol.BatchInspectDiskResult
	err := r.rpc(ctx, protocol.MethodFSBatchInspectDisk, protocol.BatchInspectDiskParams{Requests: reqs}, &res)
	return res.Results, err
}

func (r *RemoteBackend) CreateFile(ctx context.Context, p string) error {
	return r.rpc(ctx, protocol.MethodFSCreateFile, protocol.PathParams{Path: p}, nil)
}

func (r *RemoteBackend) MkdirAll(ctx context.Context, p string, perm os.FileMode) error {
	return r.rpc(ctx, protocol.MethodFSMkdirAll, protocol.MkdirAllParams{Path: p, Perm: perm}, nil)
}

func (r *RemoteBackend) Rename(ctx context.Context, src, dst string, expected *workspace.FileInfo) error {
	return r.rpc(ctx, protocol.MethodFSRename, protocol.SrcDstExpectedParams{Src: src, Dst: dst, Expected: expected}, nil)
}

func (r *RemoteBackend) Copy(ctx context.Context, src, dst string, expected *workspace.FileInfo) error {
	return r.rpc(ctx, protocol.MethodFSCopy, protocol.SrcDstExpectedParams{Src: src, Dst: dst, Expected: expected}, nil)
}

func (r *RemoteBackend) Remove(ctx context.Context, p string, expected *workspace.FileInfo) error {
	return r.rpc(ctx, protocol.MethodFSRemove, protocol.PathExpectedParams{Path: p, Expected: expected}, nil)
}

func (r *RemoteBackend) RemoveAll(ctx context.Context, p string, expected *workspace.FileInfo) error {
	return r.rpc(ctx, protocol.MethodFSRemoveAll, protocol.PathExpectedParams{Path: p, Expected: expected}, nil)
}

func (r *RemoteBackend) CountEntries(ctx context.Context, root string, limit int) (int, bool, error) {
	var res protocol.CountEntriesResult
	err := r.rpc(ctx, protocol.MethodFSCountEntries, protocol.CountEntriesParams{Root: root, Limit: limit}, &res)
	return res.Count, res.Capped, err
}

// Search & Replace RPCs
func (r *RemoteBackend) Search(ctx context.Context, root, query string, opts search.Options, onBatch func([]search.Hit)) ([]search.Hit, bool, error) {
	id := r.searchSeq.Add(1)
	w := &searchWaiter{onBatch: onBatch, done: make(chan protocol.SearchDoneNotification, 1)}
	r.searchMu.Lock()
	r.searches[id] = w
	r.searchMu.Unlock()

	defer func() {
		r.searchMu.Lock()
		delete(r.searches, id)
		r.searchMu.Unlock()
	}()

	r.mu.RLock()
	conn := r.rpcConn
	st := r.state
	r.mu.RUnlock()
	if conn == nil || st != workspace.StateConnected {
		return nil, false, ErrRemoteDisconnected
	}

	if err := rpcOnConn(ctx, conn, protocol.MethodSearchStart, protocol.SearchStartParams{
		SearchID: id,
		Root:     root,
		Query:    query,
		Options:  opts,
	}, nil); err != nil {
		return nil, false, err
	}

	select {
	case <-ctx.Done():
		cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = rpcOnConn(cancelCtx, conn, protocol.MethodSearchCancel, protocol.SearchCancelParams{SearchID: id}, nil)
		cancel()
		return nil, false, ctx.Err()
	case <-conn.DisconnectNotify():
		// Prefer delivering a final search.done that arrived just before
		// disconnect; otherwise unblock the caller immediately.
		select {
		case done := <-w.done:
			var err error
			if done.Error != "" {
				err = errors.New(done.Error)
			}
			return done.Hits, done.Truncated, err
		default:
			return nil, false, ErrRemoteDisconnected
		}
	case done := <-w.done:
		var err error
		if done.Error != "" {
			err = errors.New(done.Error)
		}
		return done.Hits, done.Truncated, err
	}
}

func (r *RemoteBackend) BuildReplacePlan(ctx context.Context, root, query, replacement string, opts search.Options, dirtyOpen map[string]string) ([]search.ReplaceFile, error) {
	var res protocol.ReplaceBuildPlanResult
	err := r.rpc(ctx, protocol.MethodReplaceBuildPlan, protocol.ReplaceBuildPlanParams{
		Root:        root,
		Query:       query,
		Replacement: replacement,
		Options:     opts,
		DirtyOpen:   dirtyOpen,
	}, &res)
	return res.Files, err
}

func (r *RemoteBackend) BatchReplaceWrite(ctx context.Context, files []workspace.ReplaceWriteFile) ([]workspace.ReplaceWriteOutcome, error) {
	var res protocol.ReplaceBatchWriteResult
	err := r.rpc(ctx, protocol.MethodReplaceBatchWrite, protocol.ReplaceBatchWriteParams{Files: files}, &res)
	return res.Outcomes, err
}

// Git RPCs
func (r *RemoteBackend) GitReadStatus(ctx context.Context, dir string) (gitservice.Status, error) {
	var res gitservice.Status
	err := r.rpc(ctx, protocol.MethodGitReadStatus, protocol.GitRootParams{Root: dir}, &res)
	return res, err
}
func (r *RemoteBackend) GitBranches(ctx context.Context, root string) ([]gitservice.Branch, error) {
	var res []gitservice.Branch
	err := r.rpc(ctx, protocol.MethodGitBranches, protocol.GitRootParams{Root: root}, &res)
	return res, err
}
func (r *RemoteBackend) GitValidateBranch(ctx context.Context, root, name string) error {
	return r.rpc(ctx, protocol.MethodGitValidateBranch, protocol.GitNameParams{Root: root, Name: name}, nil)
}
func (r *RemoteBackend) GitCreateBranch(ctx context.Context, root, name, from string, switchTo, track bool) error {
	return r.rpc(ctx, protocol.MethodGitCreateBranch, protocol.GitCreateBranchParams{Root: root, Name: name, From: from, SwitchTo: switchTo, Track: track}, nil)
}
func (r *RemoteBackend) GitSwitchBranch(ctx context.Context, root, name string) error {
	return r.rpc(ctx, protocol.MethodGitSwitchBranch, protocol.GitNameParams{Root: root, Name: name}, nil)
}
func (r *RemoteBackend) GitRenameBranch(ctx context.Context, root, oldName, newName string) error {
	return r.rpc(ctx, protocol.MethodGitRenameBranch, protocol.GitRenameBranchParams{Root: root, OldName: oldName, NewName: newName}, nil)
}
func (r *RemoteBackend) GitDeleteBranch(ctx context.Context, root, name string) error {
	return r.rpc(ctx, protocol.MethodGitDeleteBranch, protocol.GitNameParams{Root: root, Name: name}, nil)
}
func (r *RemoteBackend) GitMergeBranch(ctx context.Context, root, ref string) error {
	return r.rpc(ctx, protocol.MethodGitMergeBranch, protocol.GitNameParams{Root: root, Name: ref}, nil)
}
func (r *RemoteBackend) GitAbortMerge(ctx context.Context, root string) error {
	return r.rpc(ctx, protocol.MethodGitAbortMerge, protocol.GitRootParams{Root: root}, nil)
}
func (r *RemoteBackend) GitMergeInProgress(ctx context.Context, root string) bool {
	var res protocol.BoolResult
	if err := r.rpc(ctx, protocol.MethodGitMergeInProgress, protocol.GitRootParams{Root: root}, &res); err != nil {
		return false
	}
	return res.Value
}
func (r *RemoteBackend) GitSetUpstream(ctx context.Context, root, name, upstream string) error {
	return r.rpc(ctx, protocol.MethodGitSetUpstream, protocol.GitSetUpstreamParams{Root: root, Name: name, Upstream: upstream}, nil)
}
func (r *RemoteBackend) GitStageFile(ctx context.Context, root string, f gitservice.File) error {
	return r.rpc(ctx, protocol.MethodGitStageFile, protocol.GitFileParams{Root: root, File: f}, nil)
}
func (r *RemoteBackend) GitStageFiles(ctx context.Context, root string, files []gitservice.File) error {
	return r.rpc(ctx, protocol.MethodGitStageFiles, protocol.GitFilesParams{Root: root, Files: files}, nil)
}
func (r *RemoteBackend) GitStageAll(ctx context.Context, root string) error {
	return r.rpc(ctx, protocol.MethodGitStageAll, protocol.GitRootParams{Root: root}, nil)
}
func (r *RemoteBackend) GitUnstageFile(ctx context.Context, root string, f gitservice.File) error {
	return r.rpc(ctx, protocol.MethodGitUnstageFile, protocol.GitFileParams{Root: root, File: f}, nil)
}
func (r *RemoteBackend) GitUnstageAll(ctx context.Context, root string) error {
	return r.rpc(ctx, protocol.MethodGitUnstageAll, protocol.GitRootParams{Root: root}, nil)
}
func (r *RemoteBackend) GitCommit(ctx context.Context, root, message string) error {
	return r.rpc(ctx, protocol.MethodGitCommit, protocol.GitCommitParams{Root: root, Message: message}, nil)
}
func (r *RemoteBackend) GitDiff(ctx context.Context, root string, f gitservice.File, staged bool) (string, error) {
	var res protocol.StringResult
	err := r.rpc(ctx, protocol.MethodGitDiff, protocol.GitFileParams{Root: root, File: f, Staged: staged}, &res)
	return res.Value, err
}
func (r *RemoteBackend) GitCompare(ctx context.Context, root string, f gitservice.File, staged bool) (gitservice.Comparison, error) {
	var res gitservice.Comparison
	err := r.rpc(ctx, protocol.MethodGitCompare, protocol.GitFileParams{Root: root, File: f, Staged: staged}, &res)
	return res, err
}
func (r *RemoteBackend) GitCompareRevision(ctx context.Context, root, hash string, f gitservice.CommitFile) (gitservice.Comparison, error) {
	var res gitservice.Comparison
	err := r.rpc(ctx, protocol.MethodGitCompareRevision, protocol.GitCompareRevisionParams{Root: root, Hash: hash, File: f}, &res)
	return res, err
}
func (r *RemoteBackend) GitLog(ctx context.Context, root, p string) ([]gitservice.Revision, error) {
	var res []gitservice.Revision
	err := r.rpc(ctx, protocol.MethodGitLog, protocol.GitLogParams{Root: root, Path: p}, &res)
	return res, err
}
func (r *RemoteBackend) GitCommitFiles(ctx context.Context, root, hash string) ([]gitservice.CommitFile, error) {
	var res []gitservice.CommitFile
	err := r.rpc(ctx, protocol.MethodGitCommitFiles, protocol.GitNameParams{Root: root, Name: hash}, &res)
	return res, err
}
func (r *RemoteBackend) GitShow(ctx context.Context, root, hash, p string) (string, error) {
	var res protocol.StringResult
	err := r.rpc(ctx, protocol.MethodGitShow, protocol.GitShowParams{Root: root, Hash: hash, Path: p}, &res)
	return res.Value, err
}
func (r *RemoteBackend) GitReadBaseContent(ctx context.Context, root, relPath string) (string, bool, error) {
	var res protocol.GitReadBaseResult
	err := r.rpc(ctx, protocol.MethodGitReadBaseContent, protocol.GitRelPathParams{Root: root, RelPath: relPath}, &res)
	return res.Content, res.Tracked, err
}
func (r *RemoteBackend) GitBlameFile(ctx context.Context, root, relPath string) ([]gitservice.BlameLine, error) {
	var res []gitservice.BlameLine
	err := r.rpc(ctx, protocol.MethodGitBlameFile, protocol.GitRelPathParams{Root: root, RelPath: relPath}, &res)
	return res, err
}
func (r *RemoteBackend) GitStageHunk(ctx context.Context, root string, h gitservice.Hunk) error {
	return r.rpc(ctx, protocol.MethodGitStageHunk, protocol.GitHunkParams{Root: root, Hunk: h}, nil)
}
func (r *RemoteBackend) GitUnstageHunk(ctx context.Context, root string, h gitservice.Hunk) error {
	return r.rpc(ctx, protocol.MethodGitUnstageHunk, protocol.GitHunkParams{Root: root, Hunk: h}, nil)
}
func (r *RemoteBackend) GitDiscardHunk(ctx context.Context, root string, h gitservice.Hunk) error {
	return r.rpc(ctx, protocol.MethodGitDiscardHunk, protocol.GitHunkParams{Root: root, Hunk: h}, nil)
}
func (r *RemoteBackend) GitListStashes(ctx context.Context, root string) ([]gitservice.StashEntry, error) {
	var res []gitservice.StashEntry
	err := r.rpc(ctx, protocol.MethodGitListStashes, protocol.GitRootParams{Root: root}, &res)
	return res, err
}
func (r *RemoteBackend) GitStashPush(ctx context.Context, root, message string) error {
	return r.rpc(ctx, protocol.MethodGitStashPush, protocol.GitCommitParams{Root: root, Message: message}, nil)
}
func (r *RemoteBackend) GitStashPop(ctx context.Context, root, ref string) error {
	return r.rpc(ctx, protocol.MethodGitStashPop, protocol.GitStashRefParams{Root: root, Ref: ref}, nil)
}
func (r *RemoteBackend) GitStashApply(ctx context.Context, root, ref string) error {
	return r.rpc(ctx, protocol.MethodGitStashApply, protocol.GitStashRefParams{Root: root, Ref: ref}, nil)
}
func (r *RemoteBackend) GitStashDrop(ctx context.Context, root, ref string) error {
	return r.rpc(ctx, protocol.MethodGitStashDrop, protocol.GitStashRefParams{Root: root, Ref: ref}, nil)
}

// LSP & Formatting RPCs
func (r *RemoteBackend) StartLSP(ctx context.Context, root string, server config.Server, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	return r.StartLSPWithOptions(ctx, root, server, workspace.ToolExecOptions{}, onDiagnostics, onMessage)
}

func (r *RemoteBackend) StartLSPWithOptions(ctx context.Context, root string, server config.Server, opts workspace.ToolExecOptions, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st, conn, err := r.openStreamWithConn()
	if err != nil {
		return nil, err
	}
	stderrBuf := lsp.NewTailBuffer(16 * 1024)
	stderrKey := lspStderrKey{conn: conn, streamID: st.ID()}
	r.lspStderrMu.Lock()
	if r.lspStderr == nil {
		r.lspStderr = make(map[lspStderrKey]*lsp.TailBuffer)
	}
	r.lspStderr[stderrKey] = stderrBuf
	r.lspStderrMu.Unlock()

	clearStderr := func() {
		r.lspStderrMu.Lock()
		if r.lspStderr[stderrKey] == stderrBuf {
			delete(r.lspStderr, stderrKey)
		}
		r.lspStderrMu.Unlock()
	}

	var res protocol.LSPOpenResult
	if err := rpcOnConn(ctx, conn, protocol.MethodLSPOpen, protocol.LSPOpenParams{
		StreamID: st.ID(),
		Root:     root,
		Server:   server,
		Options:  opts,
	}, &res); err != nil {
		clearStderr()
		_ = st.Close()
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = rpcOnConn(cctx, conn, protocol.MethodLSPClose, protocol.LSPCloseParams{StreamID: st.ID()}, nil)
		cancel()
		return nil, err
	}
	var closeOnce sync.Once
	closeExtra := func() {
		closeOnce.Do(func() {
			defer clearStderr()
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = rpcOnConn(cctx, conn, protocol.MethodLSPClose, protocol.LSPCloseParams{ID: res.ID, StreamID: st.ID()}, nil)
			cancel()
			_ = st.Close()
		})
	}
	targetOS := r.Target().OS
	if targetOS == "" {
		targetOS = "linux"
	}
	client, err := lsp.StartStreamWithOS(ctx, root, targetOS, server, st, stderrBuf, nil, closeExtra, onDiagnostics, onMessage)
	if err != nil {
		closeExtra()
		return nil, err
	}
	if res.ResolvedPath != "" {
		client.SetResolvedInfo(res.ResolvedPath, res.ResolvedSource, res.ResolvedDetail, res.ResolvedCommand, res.UsedFallback)
	}
	return client, nil
}

func isLegacyRuffFormatRequest(req workspace.FormatRequest) bool {
	return req.Command == "ruff" &&
		len(req.Env) == 0 &&
		len(req.Args) == 4 &&
		req.Args[0] == "format" &&
		req.Args[1] == "--stdin-filename" &&
		req.Args[3] == "-"
}

func (r *RemoteBackend) FormatExternal(ctx context.Context, req workspace.FormatRequest) (workspace.FormatResult, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		rpcTimeout := 30 * time.Second
		if req.TimeoutSec > 0 {
			if want := time.Duration(req.TimeoutSec)*time.Second + 10*time.Second; want > rpcTimeout {
				rpcTimeout = want
			}
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, rpcTimeout)
		defer cancel()
	}
	r.mu.RLock()
	conn := r.rpcConn
	st := r.state
	r.mu.RUnlock()
	if conn == nil || st != workspace.StateConnected {
		return workspace.FormatResult{}, ErrRemoteDisconnected
	}
	if err := ctx.Err(); err != nil {
		return workspace.FormatResult{}, err
	}

	formatID := r.formatSeq.Add(1)
	var cancelOnce sync.Once
	sendCancel := func() {
		cancelOnce.Do(func() {
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = rpcOnConn(cctx, conn, protocol.MethodFormatCancel, protocol.FormatCancelParams{FormatID: formatID}, nil)
		})
	}

	callDone := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			sendCancel()
		case <-callDone:
		}
	}()

	var res protocol.FormatExternalResult
	err := rpcOnConn(ctx, conn, protocol.MethodFormatExternal, protocol.FormatExternalParams{
		FormatID:      formatID,
		FormatRequest: req,
	}, &res)
	close(callDone)
	<-cancelDone
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		sendCancel()
	}
	if errors.Is(err, workspace.ErrUnsupported) {
		if isLegacyRuffFormatRequest(req) {
			filename := req.Filename
			if filename == "" && len(req.Args) > 2 {
				filename = req.Args[2]
			}
			out, rerr := r.FormatRuffWithOptions(ctx, req.Root, filename, req.Content, req.Options)
			if rerr != nil {
				if errors.Is(rerr, toolpath.ErrNotFound) || strings.Contains(rerr.Error(), exec.ErrNotFound.Error()) || strings.Contains(strings.ToLower(rerr.Error()), "executable file not found") || strings.Contains(strings.ToLower(rerr.Error()), "not found") {
					return workspace.FormatResult{NotFound: true, ExitCode: -1}, nil
				}
				return workspace.FormatResult{}, rerr
			}
			return workspace.FormatResult{Output: out, Changed: out != req.Content, ExitCode: 0}, nil
		}
		return workspace.FormatResult{}, fmt.Errorf("remote sunbook server does not support generic formatters; restart or upgrade remote server: %w", workspace.ErrUnsupported)
	}
	return res, err
}

func (r *RemoteBackend) FormatRuff(ctx context.Context, root, filename, content string) (string, error) {
	return r.FormatRuffWithOptions(ctx, root, filename, content, workspace.ToolExecOptions{})
}

func (r *RemoteBackend) FormatRuffWithOptions(ctx context.Context, root, filename, content string, opts workspace.ToolExecOptions) (string, error) {
	var res protocol.StringResult
	err := r.rpc(ctx, protocol.MethodFormatRuff, protocol.FormatRuffParams{
		Root:     root,
		Filename: filename,
		Content:  content,
		Options:  opts,
	}, &res)
	return res.Value, err
}

func (r *RemoteBackend) StartACP(ctx context.Context, opts acp.StartOptions, handler acp.HostHandler) (*acp.Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st, conn, err := r.openStreamWithConn()
	if err != nil {
		return nil, err
	}
	stderrBuf := acp.NewTailBuffer(16 * 1024)
	stderrKey := lspStderrKey{conn: conn, streamID: st.ID()}
	r.acpStderrMu.Lock()
	if r.acpStderr == nil {
		r.acpStderr = make(map[lspStderrKey]*acp.TailBuffer)
	}
	r.acpStderr[stderrKey] = stderrBuf
	r.acpStderrMu.Unlock()

	clearStderr := func() {
		r.acpStderrMu.Lock()
		if r.acpStderr[stderrKey] == stderrBuf {
			delete(r.acpStderr, stderrKey)
		}
		r.acpStderrMu.Unlock()
	}

	var res protocol.ACPOpenResult
	if err := rpcOnConn(ctx, conn, protocol.MethodACPOpen, protocol.ACPOpenParams{
		StreamID: st.ID(),
		Root:     opts.Root,
		Command:  opts.Command,
		Args:     opts.Args,
		Env:      opts.Env,
	}, &res); err != nil {
		clearStderr()
		_ = st.Close()
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = rpcOnConn(cctx, conn, protocol.MethodACPClose, protocol.ACPCloseParams{StreamID: st.ID()}, nil)
		cancel()
		return nil, err
	}
	var closeOnce sync.Once
	closeExtra := func() {
		closeOnce.Do(func() {
			defer clearStderr()
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = rpcOnConn(cctx, conn, protocol.MethodACPClose, protocol.ACPCloseParams{ID: res.ID, StreamID: st.ID()}, nil)
			cancel()
			_ = st.Close()
		})
	}
	client, err := acp.StartStreamWithStderr(ctx, opts, st, stderrBuf, nil, closeExtra, handler)
	if err != nil {
		closeExtra()
		return nil, err
	}
	return client, nil
}

// Remote PTY Backend
type remotePTYBackend struct {
	conn   *jsonrpc2.Conn
	id     uint64
	stream *mux.Stream
	once   sync.Once
}

func (b *remotePTYBackend) Read(p []byte) (int, error)  { return b.stream.Read(p) }
func (b *remotePTYBackend) Write(p []byte) (int, error) { return b.stream.Write(p) }
func (b *remotePTYBackend) Wait() error                 { return nil }
func (b *remotePTYBackend) Resize(w, h int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return rpcOnConn(ctx, b.conn, protocol.MethodPTYResize, protocol.PTYResizeParams{ID: b.id, Width: w, Height: h}, nil)
}
func (b *remotePTYBackend) Inspect(shell, title string) (terminal.Inspection, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var res protocol.PTYInspectResult
	if err := rpcOnConn(ctx, b.conn, protocol.MethodPTYInspect, protocol.PTYInspectParams{ID: b.id, Shell: shell, Title: title}, &res); err != nil {
		return terminal.Inspection{}, false
	}
	return res.Inspection, true
}
func (b *remotePTYBackend) Close() error {
	b.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = rpcOnConn(ctx, b.conn, protocol.MethodPTYClose, protocol.PTYCloseParams{ID: b.id}, nil)
		cancel()
		_ = b.stream.Close()
	})
	return nil
}

func (r *RemoteBackend) StartTerminal(ctx context.Context, shell, dir string, w, h int, onOutput func([]byte), onExit func(error)) (*terminal.Session, error) {
	return r.StartTerminalWithOptions(ctx, terminal.StartOptions{
		Shell:    shell,
		Dir:      dir,
		Width:    w,
		Height:   h,
		OnOutput: onOutput,
		OnExited: func(info terminal.ExitInfo) {
			if onExit != nil {
				onExit(info.Err)
			}
		},
	})
}

func (r *RemoteBackend) StartTerminalWithOptions(ctx context.Context, opts terminal.StartOptions) (*terminal.Session, error) {
	w := max(1, opts.Width)
	h := max(1, opts.Height)
	st, conn, err := r.openStreamWithConn()
	if err != nil {
		return nil, err
	}
	var res protocol.PTYOpenResult
	if err := rpcOnConn(ctx, conn, protocol.MethodPTYOpen, protocol.PTYOpenParams{
		StreamID: st.ID(),
		Shell:    opts.Shell,
		Args:     opts.Args,
		Env:      opts.Env,
		Dir:      opts.Dir,
		Width:    w,
		Height:   h,
	}, &res); err != nil {
		_ = st.Close()
		return nil, err
	}
	be := &remotePTYBackend{conn: conn, id: res.ID, stream: st}
	opts.Width = w
	opts.Height = h
	if opts.TargetOS == "" {
		if targetOS := r.Target().OS; targetOS != "" {
			opts.TargetOS = targetOS
		} else {
			opts.TargetOS = "linux"
		}
	}
	if opts.TargetHost == "" {
		opts.TargetHost = r.Target().Host
	}
	return terminal.StartBackendWithOptions(be, opts)
}

func (r *RemoteBackend) Doctor(ctx context.Context, cfg config.Config) (string, error) {
	return r.DoctorWithOptions(ctx, cfg, config.DoctorOptions{HostAlias: r.Target().HostKey()})
}

func (r *RemoteBackend) DoctorWithOptions(ctx context.Context, cfg config.Config, opts config.DoctorOptions) (string, error) {
	var res protocol.StringResult
	remoteCfg := cfg
	remoteCfg.Shell = r.Target().Shell
	hostAlias := opts.HostAlias
	if hostAlias == "" {
		hostAlias = r.Target().HostKey()
	}
	if err := r.rpc(ctx, protocol.MethodDoctorCheck, protocol.DoctorParams{
		Config:    remoteCfg,
		Root:      opts.WorkspaceRoot,
		Trusted:   opts.Trusted,
		HostAlias: hostAlias,
	}, &res); err != nil {
		return "", err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Remote SSH Target: %s (%s/%s)\n\n", r.Target().Authority(), r.Target().OS, r.Target().Arch)
	out.WriteString(res.Value)
	return out.String(), nil
}

func cloneHostConfigureToolsParams(p protocol.HostConfigureToolsParams) protocol.HostConfigureToolsParams {
	out := protocol.HostConfigureToolsParams{
		ExtraPaths:     append([]string(nil), p.ExtraPaths...),
		ShellProbeMode: p.ShellProbeMode,
	}
	if len(p.ToolOverrides) > 0 {
		out.ToolOverrides = make(map[string]string, len(p.ToolOverrides))
		for k, v := range p.ToolOverrides {
			out.ToolOverrides[k] = v
		}
	}
	if p.DetectMason != nil {
		v := *p.DetectMason
		out.DetectMason = &v
	}
	return out
}

func (r *RemoteBackend) syncRemoteToolConfig(parent context.Context, conn *jsonrpc2.Conn, p protocol.HostConfigureToolsParams) {
	if conn == nil {
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	_ = rpcOnConn(ctx, conn, protocol.MethodHostConfigureTools, p, nil)
}

func (r *RemoteBackend) ConfigureTools(cfg toolpath.ResolverConfig, _ string) {
	detectMason := cfg.DetectMason
	p := cloneHostConfigureToolsParams(protocol.HostConfigureToolsParams{
		ExtraPaths:     cfg.ExtraPaths,
		ToolOverrides:  cfg.ToolOverrides,
		ShellProbeMode: cfg.ShellProbeMode,
		DetectMason:    &detectMason,
	})
	r.mu.Lock()
	r.toolCfg = &p
	var conn *jsonrpc2.Conn
	if r.state == workspace.StateConnected {
		conn = r.rpcConn
	}
	r.mu.Unlock()
	if conn != nil {
		r.syncRemoteToolConfig(context.Background(), conn, p)
	}
}
func (r *RemoteBackend) ToolResolver() *toolpath.Resolver { return nil }

func (r *RemoteBackend) ResolveTool(ctx context.Context, req toolpath.ResolveRequest) (toolpath.Resolution, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	var res protocol.ResolveToolResult
	if err := r.rpc(ctx, protocol.MethodHostResolveTool, protocol.ResolveToolParams{Request: req}, &res); err != nil {
		if errors.Is(err, workspace.ErrUnsupported) {
			// Graceful fallback for older remote sunbook --server versions.
			p, lookErr := r.LookPath(ctx, req.Primary.Command)
			if lookErr != nil {
				return toolpath.Resolution{}, &toolpath.NotFoundError{Primary: req.Primary.Command}
			}
			return toolpath.Resolution{
				Command:      req.Primary.Command,
				Args:         append([]string(nil), req.Primary.Args...),
				Path:         p,
				Source:       toolpath.SourceEnvPATH,
				SourceDetail: "remote PATH",
			}, nil
		}
		return toolpath.Resolution{}, err
	}
	if !res.Found {
		if res.NotFound {
			return toolpath.Resolution{}, &toolpath.NotFoundError{
				Primary:    req.Primary.Command,
				Candidates: res.Candidates,
				Attempts:   res.Attempts,
			}
		}
		if res.Error != "" {
			return toolpath.Resolution{}, errors.New(res.Error)
		}
		return toolpath.Resolution{}, &toolpath.NotFoundError{Primary: req.Primary.Command}
	}
	return res.Resolution, nil
}

func (r *RemoteBackend) RefreshToolEnv(ctx context.Context) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	return r.rpc(ctx, protocol.MethodHostRefreshToolEnv, struct{}{}, nil)
}

func (r *RemoteBackend) ListManagedTools(ctx context.Context, recipes []toolmgr.Recipe) ([]toolmgr.ToolInfo, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	var res protocol.ToolsListResult
	if err := r.rpc(ctx, protocol.MethodToolsList, protocol.ToolsListParams{
		Recipes:         recipes,
		RecipesProvided: true,
	}, &res); err != nil {
		return nil, err
	}
	return res.Tools, nil
}

func (r *RemoteBackend) InstallManagedTool(ctx context.Context, recipeID string, recipes []toolmgr.Recipe, useGHProxy bool, onProgress func(toolmgr.ProgressEvent)) (toolmgr.InstalledMeta, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
	}
	r.mu.RLock()
	conn := r.rpcConn
	st := r.state
	r.mu.RUnlock()
	if conn == nil || st != workspace.StateConnected {
		return toolmgr.InstalledMeta{}, ErrRemoteDisconnected
	}

	installID := r.toolInstallSeq.Add(1)
	if onProgress != nil {
		r.toolProgressMu.Lock()
		if r.toolProgress == nil {
			r.toolProgress = make(map[uint64]func(toolmgr.ProgressEvent))
		}
		r.toolProgress[installID] = onProgress
		r.toolProgressMu.Unlock()
		defer func() {
			r.toolProgressMu.Lock()
			delete(r.toolProgress, installID)
			r.toolProgressMu.Unlock()
		}()
	}

	if err := ctx.Err(); err != nil {
		return toolmgr.InstalledMeta{}, err
	}

	var cancelOnce sync.Once
	sendCancel := func() {
		cancelOnce.Do(func() {
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = rpcOnConn(cctx, conn, protocol.MethodToolsCancel, protocol.ToolsCancelParams{InstallID: installID}, nil)
		})
	}

	callDone := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			sendCancel()
		case <-callDone:
		}
	}()

	var res protocol.ToolsInstallResult
	err := rpcOnConn(ctx, conn, protocol.MethodToolsInstall, protocol.ToolsInstallParams{
		InstallID:       installID,
		RecipeID:        recipeID,
		Recipes:         recipes,
		RecipesProvided: true,
		UseGHProxy:      useGHProxy,
	}, &res)
	close(callDone)
	<-cancelDone
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		sendCancel()
	}
	if err != nil {
		return toolmgr.InstalledMeta{}, err
	}
	return res.Meta, nil
}

func (r *RemoteBackend) UninstallManagedTool(ctx context.Context, recipeID string) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	return r.rpc(ctx, protocol.MethodToolsUninstall, protocol.ToolsUninstallParams{RecipeID: recipeID}, nil)
}

func (r *RemoteBackend) SystemMetrics(ctx context.Context, diskPaths []string) (sysmetrics.Snapshot, error) {
	clean, err := sysmetrics.SanitizeDiskPaths(diskPaths)
	if err != nil {
		return sysmetrics.Snapshot{}, err
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
	}
	var snap sysmetrics.Snapshot
	if err := r.rpc(ctx, protocol.MethodSysMetrics, protocol.SysMetricsParams{DiskPaths: clean}, &snap); err != nil {
		return sysmetrics.Snapshot{}, err
	}
	snap.Remote = true
	snap.Target = r.Target().Authority()
	return snap, nil
}

func (r *RemoteBackend) LookPath(ctx context.Context, command string) (string, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	var res protocol.LookPathResult
	if err := r.rpc(ctx, protocol.MethodHostLookPath, protocol.PathParams{Path: command}, &res); err != nil {
		return "", err
	}
	if !res.Found {
		if res.Error != "" {
			return "", errors.New(res.Error)
		}
		return "", fmt.Errorf("executable %q not found on remote PATH", command)
	}
	return res.Path, nil
}

func (r *RemoteBackend) NewWatcher() (workspace.Watcher, error) {
	r.mu.RLock()
	closed := r.closed
	conn := r.rpcConn
	connGen := r.connGen
	supported := r.caps[protocol.CapWatchV1]
	r.mu.RUnlock()
	if closed || !supported {
		// Older remote servers without watch.v1 fall back seamlessly to adaptive remote polling.
		return nil, nil
	}
	watcherID := r.watchGenSeq.Add(1)
	w := newRemoteWatcher(r, watcherID, conn, connGen, defaultRemoteWatchSyncDebounce)
	r.watcherMu.Lock()
	prev := r.watcher
	r.watcher = w
	r.watcherMu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
	return w, nil
}

// Port Forwarding & Remote Listening Port Probing (implements workspace.PortForwardManager)
func (r *RemoteBackend) ForwardPort(spec workspace.PortForwardSpec) (workspace.PortForwardStatus, error) {
	return r.ports.ForwardPort(spec)
}

func (r *RemoteBackend) StopForward(id string) error {
	return r.ports.StopForward(id)
}

func (r *RemoteBackend) StopAllForwards() {
	r.ports.StopAllForwards()
}

func (r *RemoteBackend) UpdateForwardLabel(id, label string) error {
	return r.ports.UpdateForwardLabel(id, label)
}

func (r *RemoteBackend) RelocateForwardLocalPort(id string, localPort int, explicit bool) (workspace.PortForwardStatus, error) {
	return r.ports.RelocateForwardLocalPort(id, localPort, explicit)
}

func (r *RemoteBackend) RetryForward(id string) (workspace.PortForwardStatus, error) {
	return r.ports.RetryForward(id)
}

func (r *RemoteBackend) ListForwards() []workspace.PortForwardStatus {
	return r.ports.ListForwards()
}

func (r *RemoteBackend) ActiveForwardCount() int {
	return r.ports.ActiveForwardCount()
}

func (r *RemoteBackend) ListRemoteListeningPorts(ctx context.Context, includeSystem bool) (workspace.RemotePortsSnapshot, error) {
	return r.ports.ListRemoteListeningPorts(ctx, includeSystem)
}

func (r *RemoteBackend) SupportsPortDetection() bool {
	return r.ports.SupportsPortDetection()
}

func (r *RemoteBackend) SupportsAutoForwardOwnerVerification() bool {
	return r.ports.SupportsAutoForwardOwnerVerification()
}

func (r *RemoteBackend) SetPortsChangeListener(fn func()) {
	r.ports.SetChangeListener(fn)
}
