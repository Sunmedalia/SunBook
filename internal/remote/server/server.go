// Package server implements the headless remote SunBook server daemon launched
// on remote SSH hosts (under ~/.sunbook-server/bin/<id>/sunbook --server).
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/sysmetrics"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

// Options configures a headless remote server instance.
type Options struct {
	SocketPath          string
	TokenFile           string
	Token               string // optional pre-set token (mainly for tests)
	PIDFile             string
	Version             string
	BuildID             string
	IdleTimeout         time.Duration
	SkipEnvProbe        bool
	PortProbeFunc       func(ctx context.Context, includeSystem bool) protocol.NetListPortsResult
	PeerOwnerVerifyFunc func(ctx context.Context, localAddr, remoteAddr *net.TCPAddr) error
}

// Server owns the Unix socket listener and active remote client sessions.
type Server struct {
	opts      Options
	watchOpts watchOptions
	token     string
	local     *workspace.LocalBackend
	metrics   *sysmetrics.Collector
	portProbe *portProbeCache
	ln        net.Listener
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}

	mu          sync.Mutex
	activeConns int
	idleTimer   *time.Timer
	sessions    map[*clientSession]struct{}
}

// Start launches the server listening on opts.SocketPath in the background.
// Call Wait() to block until shutdown or Close() to stop immediately.
func Start(parent context.Context, opts Options) (*Server, error) {
	if opts.SocketPath == "" {
		return nil, errors.New("server socket path is required")
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.BuildID == "" {
		opts.BuildID = opts.Version
	}

	sockDir := filepath.Dir(opts.SocketPath)
	if err := os.MkdirAll(sockDir, 0700); err != nil {
		return nil, fmt.Errorf("create socket dir: %w", err)
	}
	_ = os.Chmod(sockDir, 0700)

	// Remove stale socket if no live server answers on it.
	if _, err := os.Lstat(opts.SocketPath); err == nil {
		if Ping(opts.SocketPath) == nil {
			return nil, fmt.Errorf("another sunbook server is already running on %s", opts.SocketPath)
		}
		_ = os.Remove(opts.SocketPath)
	}

	token, err := prepareToken(opts.Token, opts.TokenFile)
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("unix", opts.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", opts.SocketPath, err)
	}
	_ = os.Chmod(opts.SocketPath, 0600)

	if opts.PIDFile != "" {
		_ = os.MkdirAll(filepath.Dir(opts.PIDFile), 0700)
		_ = os.WriteFile(opts.PIDFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0600)
	}
	return startWithListener(parent, opts, token, ln), nil
}

// StartWithListener launches a headless remote server accepting connections from ln
// (useful for testing without binding filesystem Unix sockets).
func StartWithListener(parent context.Context, opts Options, ln net.Listener) (*Server, error) {
	if ln == nil {
		return nil, errors.New("listener is required")
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.BuildID == "" {
		opts.BuildID = opts.Version
	}
	token, err := prepareToken(opts.Token, opts.TokenFile)
	if err != nil {
		return nil, err
	}
	return startWithListener(parent, opts, token, ln), nil
}

func startWithListener(parent context.Context, opts Options, token string, ln net.Listener) *Server {
	localBackend := workspace.NewLocalBackend()
	configureServerTools(localBackend, opts.SkipEnvProbe)
	ctx, cancel := context.WithCancel(parent)
	s := &Server{
		opts:      opts,
		watchOpts: defaultWatchOptions(),
		token:     token,
		local:     localBackend,
		metrics:   sysmetrics.NewCollector(150 * time.Millisecond),
		portProbe: newPortProbeCacheWith(opts.PortProbeFunc, opts.PeerOwnerVerifyFunc),
		ln:        ln,
		ctx:       ctx,
		cancel:    cancel,
		done:      make(chan struct{}),
		sessions:  make(map[*clientSession]struct{}),
	}

	if opts.IdleTimeout > 0 {
		s.mu.Lock()
		s.idleTimer = time.AfterFunc(opts.IdleTimeout, func() {
			s.mu.Lock()
			idle := s.activeConns == 0
			s.mu.Unlock()
			if idle {
				s.Close()
			}
		})
		s.mu.Unlock()
	}

	go s.acceptLoop()
	return s
}

// Run starts the server and blocks until SIGINT/SIGTERM, idle timeout, or RPC shutdown.
func Run(opts Options) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv, err := Start(ctx, opts)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		srv.Close()
	case <-srv.Done():
	}
	return nil
}

// Token returns the active authentication token for this server.
func (s *Server) Token() string { return s.token }

// SocketPath returns the listening Unix socket path.
func (s *Server) SocketPath() string { return s.opts.SocketPath }

// Done is closed once the server has stopped and cleaned up its socket.
func (s *Server) Done() <-chan struct{} { return s.done }

// Close gracefully stops the listener, all client sessions, and cleans up files.
func (s *Server) Close() {
	s.cancel()
	_ = s.ln.Close()
	s.mu.Lock()
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	sessions := make([]*clientSession, 0, len(s.sessions))
	for cs := range s.sessions {
		sessions = append(sessions, cs)
	}
	s.mu.Unlock()
	for _, cs := range sessions {
		cs.close()
	}
	<-s.done
}

func (s *Server) acceptLoop() {
	defer func() {
		_ = s.ln.Close()
		_ = os.Remove(s.opts.SocketPath)
		if s.opts.PIDFile != "" {
			_ = os.Remove(s.opts.PIDFile)
		}
		if s.opts.TokenFile != "" {
			_ = os.Remove(s.opts.TokenFile)
		}
		close(s.done)
	}()

	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if s.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go s.serveConn(conn)
	}
}

func (s *Server) serveConn(conn net.Conn) {
	muxSess := mux.NewServer(conn)
	cs := newClientSession(s, muxSess)

	s.mu.Lock()
	s.sessions[cs] = struct{}{}
	s.activeConns++
	if s.idleTimer != nil {
		s.idleTimer.Stop()
	}
	s.mu.Unlock()

	defer func() {
		cs.close()
		s.mu.Lock()
		delete(s.sessions, cs)
		s.activeConns--
		if s.activeConns == 0 && s.opts.IdleTimeout > 0 && s.ctx.Err() == nil {
			if s.idleTimer != nil {
				s.idleTimer.Reset(s.opts.IdleTimeout)
			}
		}
		s.mu.Unlock()
	}()

	rpcStream := jsonrpc2.NewBufferedStream(muxSess.ControlStream(), jsonrpc2.VSCodeObjectCodec{})
	rpcConn := jsonrpc2.NewConn(cs.ctx, rpcStream, jsonrpc2.AsyncHandler(cs), jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))
	cs.setRPCConn(rpcConn)

	select {
	case <-rpcConn.DisconnectNotify():
	case <-muxSess.Done():
	case <-s.ctx.Done():
	}
}

func prepareToken(explicit, tokenFile string) (string, error) {
	if explicit != "" {
		if tokenFile != "" {
			_ = os.MkdirAll(filepath.Dir(tokenFile), 0700)
			if err := os.WriteFile(tokenFile, []byte(explicit+"\n"), 0600); err != nil {
				return "", err
			}
		}
		return explicit, nil
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	tok := hex.EncodeToString(raw[:])
	if tokenFile != "" {
		if err := os.MkdirAll(filepath.Dir(tokenFile), 0700); err != nil {
			return "", err
		}
		if err := os.WriteFile(tokenFile, []byte(tok+"\n"), 0600); err != nil {
			return "", fmt.Errorf("write token file: %w", err)
		}
		_ = os.Chmod(tokenFile, 0600)
	}
	return tok, nil
}

type managedPTY struct {
	id     uint64
	shell  string
	cmd    *exec.Cmd
	ptmx   *os.File
	stream *mux.Stream
	mu     sync.Mutex
	closed bool
	done   chan struct{}
}

type managedLSP struct {
	id       uint64
	streamID uint32
	cmd      *exec.Cmd
	stdin    *os.File
	stream   *mux.Stream
	cancel   context.CancelFunc
	done     chan struct{}
	stopOnce sync.Once
	stopped  chan struct{}
}

type openingLSPState struct {
	cancel   context.CancelFunc
	done     chan struct{}
	canceled bool
}

type managedTunnel struct {
	streamID uint32
	conn     net.Conn
	stream   *mux.Stream
	once     sync.Once
}

func (t *managedTunnel) stop() {
	t.once.Do(func() {
		if t.conn != nil {
			_ = t.conn.Close()
		}
		if t.stream != nil {
			if t.stream.IsBothClosed() {
				_ = t.stream.Close()
			} else {
				_ = t.stream.Reset()
			}
		}
	})
}

type clientSession struct {
	srv     *Server
	mux     *mux.Session
	ctx     context.Context
	cancel  context.CancelFunc
	rpcMu   sync.RWMutex
	rpcConn *jsonrpc2.Conn

	authed atomic.Bool

	mu                   sync.Mutex
	closed               bool
	searches             map[uint64]context.CancelFunc
	formats              map[uint64]context.CancelFunc
	canceledFormats      map[uint64]struct{}
	toolInstalls         map[uint64]context.CancelFunc
	canceledToolInstalls map[uint64]struct{}
	sessionResolver      *toolpath.Resolver
	nextID               uint64
	ptys                 map[uint64]*managedPTY
	lsps                 map[uint64]*managedLSP
	lspsByStream         map[uint32]*managedLSP
	openingLSP           map[uint32]*openingLSPState
	canceledLSPStreams   map[uint32]struct{}
	acps                 map[uint64]*managedLSP
	acpsByStream         map[uint32]*managedLSP
	openingACP           map[uint32]*openingLSPState
	canceledACPStreams   map[uint32]struct{}
	tunnels              map[uint32]*managedTunnel
	watchOpMu            sync.Mutex
	watcher              *managedWatcher
	watcherID            uint64
	watcherLastSync      uint64
	closedWatchID        uint64
	closedLegacySync     uint64
}

func newClientSession(srv *Server, m *mux.Session) *clientSession {
	ctx, cancel := context.WithCancel(srv.ctx)
	return &clientSession{
		srv:                  srv,
		mux:                  m,
		ctx:                  ctx,
		cancel:               cancel,
		searches:             make(map[uint64]context.CancelFunc),
		formats:              make(map[uint64]context.CancelFunc),
		canceledFormats:      make(map[uint64]struct{}),
		toolInstalls:         make(map[uint64]context.CancelFunc),
		canceledToolInstalls: make(map[uint64]struct{}),
		ptys:                 make(map[uint64]*managedPTY),
		lsps:                 make(map[uint64]*managedLSP),
		lspsByStream:         make(map[uint32]*managedLSP),
		openingLSP:           make(map[uint32]*openingLSPState),
		canceledLSPStreams:   make(map[uint32]struct{}),
		acps:                 make(map[uint64]*managedLSP),
		acpsByStream:         make(map[uint32]*managedLSP),
		openingACP:           make(map[uint32]*openingLSPState),
		canceledACPStreams:   make(map[uint32]struct{}),
		tunnels:              make(map[uint32]*managedTunnel),
	}
}

// ActiveTunnels returns the number of currently active net.dial tunnels across
// all connected client sessions.
func (s *Server) ActiveTunnels() int {
	s.mu.Lock()
	sessions := make([]*clientSession, 0, len(s.sessions))
	for cs := range s.sessions {
		sessions = append(sessions, cs)
	}
	s.mu.Unlock()
	total := 0
	for _, cs := range sessions {
		cs.mu.Lock()
		total += len(cs.tunnels)
		cs.mu.Unlock()
	}
	return total
}

// ActiveWatchers returns the number of currently active OS file watchers across
// all connected client sessions.
func (s *Server) ActiveWatchers() int {
	s.mu.Lock()
	sessions := make([]*clientSession, 0, len(s.sessions))
	for cs := range s.sessions {
		sessions = append(sessions, cs)
	}
	s.mu.Unlock()
	total := 0
	for _, cs := range sessions {
		cs.mu.Lock()
		if cs.watcher != nil {
			total++
		}
		cs.mu.Unlock()
	}
	return total
}

func (c *clientSession) setRPCConn(conn *jsonrpc2.Conn) {
	c.rpcMu.Lock()
	c.rpcConn = conn
	c.rpcMu.Unlock()
}

func (c *clientSession) notify(method string, params any) {
	c.rpcMu.RLock()
	conn := c.rpcConn
	c.rpcMu.RUnlock()
	if conn != nil {
		_ = conn.Notify(c.ctx, method, params)
	}
}

func (c *clientSession) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	for _, cancel := range c.searches {
		cancel()
	}
	clear(c.searches)
	for _, cancel := range c.formats {
		cancel()
	}
	clear(c.formats)
	clear(c.canceledFormats)
	for _, cancel := range c.toolInstalls {
		cancel()
	}
	clear(c.toolInstalls)
	clear(c.canceledToolInstalls)
	ptys := make([]*managedPTY, 0, len(c.ptys))
	for _, p := range c.ptys {
		ptys = append(ptys, p)
	}
	clear(c.ptys)
	lsps := make([]*managedLSP, 0, len(c.lsps))
	for _, l := range c.lsps {
		lsps = append(lsps, l)
	}
	clear(c.lsps)
	clear(c.lspsByStream)
	opening := make([]*openingLSPState, 0, len(c.openingLSP))
	for _, op := range c.openingLSP {
		op.canceled = true
		opening = append(opening, op)
	}
	clear(c.canceledLSPStreams)
	acps := make([]*managedLSP, 0, len(c.acps))
	for _, a := range c.acps {
		acps = append(acps, a)
	}
	clear(c.acps)
	clear(c.acpsByStream)
	for _, op := range c.openingACP {
		op.canceled = true
		opening = append(opening, op)
	}
	clear(c.canceledACPStreams)
	tunnels := make([]*managedTunnel, 0, len(c.tunnels))
	for _, tun := range c.tunnels {
		tunnels = append(tunnels, tun)
	}
	clear(c.tunnels)
	watcher := c.watcher
	c.watcher = nil
	c.mu.Unlock()

	c.cancel()
	if watcher != nil {
		watcher.stop()
	}
	for _, op := range opening {
		if op.cancel != nil {
			op.cancel()
		}
	}
	for _, p := range ptys {
		p.stop()
	}
	for _, l := range lsps {
		l.stop()
	}
	for _, a := range acps {
		a.stop()
	}
	for _, tun := range tunnels {
		tun.stop()
	}
	for _, op := range opening {
		<-op.done
	}
	// Closing c.mux tears down ControlStream so jsonrpc2's readMessages loop
	// closes c.rpcConn on its own goroutine without racing with incoming replies.
	_ = c.mux.Close()
}

func (p *managedPTY) stop() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()

	if p.cmd != nil && p.cmd.Process != nil {
		signalProcessGroupHUP(p.cmd.Process.Pid)
	}
	if p.ptmx != nil {
		_ = p.ptmx.Close()
	}
	if p.stream != nil {
		_ = p.stream.Close()
	}
	select {
	case <-p.done:
	case <-time.After(300 * time.Millisecond):
		if p.cmd != nil && p.cmd.Process != nil {
			signalProcessGroupKILL(p.cmd.Process.Pid)
			_ = p.cmd.Process.Kill()
		}
	}
}

func waitProcessGroupGone(pgid int, leaderDone <-chan struct{}, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		leaderExited := leaderDone == nil
		if !leaderExited {
			select {
			case <-leaderDone:
				leaderExited = true
			default:
			}
		}
		if leaderExited && !processGroupAlive(pgid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (l *managedLSP) stop() {
	l.stopOnce.Do(func() {
		defer close(l.stopped)
		if l.cancel != nil {
			defer l.cancel()
		}
		if l.stream != nil {
			_ = l.stream.Close()
		}
		if l.cmd != nil && l.cmd.Process != nil {
			pid := l.cmd.Process.Pid
			signalProcessGroupTERM(pid)
			if !waitProcessGroupGone(pid, l.done, 300*time.Millisecond) {
				if l.cancel != nil {
					l.cancel()
				}
				signalProcessGroupKILL(pid)
				_ = l.cmd.Process.Kill()
				waitProcessGroupGone(pid, l.done, 500*time.Millisecond)
			}
		}
	})
	<-l.stopped
}

func formatServerDoctor(cfgDoctor string, opts Options) string {
	host, _ := os.Hostname()
	var b strings.Builder
	fmt.Fprintf(&b, "Remote SunBook Server (%s · PID %d · %s)\n\n", opts.BuildID, os.Getpid(), host)
	b.WriteString(cfgDoctor)
	return b.String()
}
