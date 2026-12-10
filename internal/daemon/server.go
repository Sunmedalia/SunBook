package daemon

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/tty"
	"sunbook/internal/clipboard"
	"sunbook/internal/terminal"
)

// AttachConnection carries an initialized remote screen ready to be installed
// into the UI event loop.
type AttachConnection struct {
	Screen        tcell.Screen
	ColorTTY      *terminal.ColorTty
	RemoteTTY     *RemoteTty
	TargetDir     string
	TargetFile    string
	WorkspaceMode string
	ToolEnv       map[string]string
	Multiplexer   string
}

// StateSnapshot holds live workspace metadata reported by App to the daemon server.
type StateSnapshot struct {
	Root               string
	Attached           bool
	OpenDocs           int
	DirtyDocs          int
	Terminals          int
	ForwardedPorts     int
	ActiveAgents       int
	PendingPermissions int
	PendingReviews     int
	WorkspaceMode      string
	ActiveLanes        int
	RunningLanes       int
}

// Server listens on a Unix domain socket and brokers client attach, ping, and
// shutdown requests for a single SunBook workspace daemon.
type Server struct {
	id         string
	sockPath   string
	metaPath   string
	configPath string
	version    string
	startedAt  time.Time

	listener net.Listener

	attachCh          chan AttachConnection
	reloadCh          chan struct{}
	shutdownCh        chan struct{}
	shutOnce          sync.Once
	beginShutdownOnce sync.Once
	closeOnce         sync.Once

	firstAttachCh   chan struct{}
	firstAttachOnce sync.Once

	stateMu             sync.RWMutex
	state               StateSnapshot
	lastAttachedAt      time.Time
	shutdownHandler     func(force bool, timeout time.Duration) error
	idleShutdownHandler func(force, idleOnly bool, timeout time.Duration) error

	wg sync.WaitGroup
}

func NewServer(id, sockPath, metaPath, configPath, version, initialRoot string) (*Server, error) {
	if !Supported() {
		return nil, ErrUnsupported
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, err
	}
	now := time.Now().UTC()
	s := &Server{
		id:            id,
		sockPath:      sockPath,
		metaPath:      metaPath,
		configPath:    CanonicalPath(configPath),
		version:       version,
		startedAt:     now,
		listener:      ln,
		attachCh:      make(chan AttachConnection, 4),
		reloadCh:      make(chan struct{}, 1),
		shutdownCh:    make(chan struct{}),
		firstAttachCh: make(chan struct{}),
		state: StateSnapshot{
			Root: CanonicalPath(initialRoot),
		},
	}
	if err := s.writeMetadataLocked(); err != nil {
		_ = ln.Close()
		RemoveFiles(sockPath, metaPath)
		return nil, err
	}
	return s, nil
}

func (s *Server) ID() string                        { return s.id }
func (s *Server) SocketPath() string                { return s.sockPath }
func (s *Server) MetaPath() string                  { return s.metaPath }
func (s *Server) AttachCh() <-chan AttachConnection { return s.attachCh }
func (s *Server) ReloadCh() <-chan struct{}         { return s.reloadCh }
func (s *Server) ShutdownCh() <-chan struct{}       { return s.shutdownCh }

func (s *Server) RequestShutdown() {
	s.shutOnce.Do(func() { close(s.shutdownCh) })
}

// BeginShutdown stops accepting new connections and removes socket/metadata
// files immediately (without waiting for in-flight RPC handlers) so new
// clients never discover or attach to a daemon that is already shutting down.
func (s *Server) BeginShutdown() {
	s.beginShutdownOnce.Do(func() {
		s.RequestShutdown()
		_ = s.listener.Close()
		s.stateMu.Lock()
		RemoveFiles(s.sockPath, s.metaPath)
		s.stateMu.Unlock()
	})
}

// SetShutdownHandler installs a synchronous callback invoked when a client
// sends ModeShutdown. Returning ErrUnsavedChanges (or any error) rejects the
// shutdown request and keeps the daemon running.
func (s *Server) SetShutdownHandler(fn func(force bool, timeout time.Duration) error) {
	s.stateMu.Lock()
	s.shutdownHandler = fn
	s.stateMu.Unlock()
}

// SetShutdownHandlerWithOptions installs a shutdown callback that receives
// both force and idleOnly flags so idle-only batch shutdowns can atomically
// refuse attached sessions or running terminals before committing exit.
func (s *Server) SetShutdownHandlerWithOptions(fn func(force, idleOnly bool, timeout time.Duration) error) {
	s.stateMu.Lock()
	s.idleShutdownHandler = fn
	s.stateMu.Unlock()
}

func (s *Server) UpdateState(st StateSnapshot) {
	s.stateMu.Lock()
	wasAttached := s.state.Attached
	if st.Root != "" {
		st.Root = CanonicalPath(st.Root)
	} else {
		st.Root = s.state.Root
	}
	st.WorkspaceMode = NormalizeWorkspaceMode(st.WorkspaceMode)
	if st.ActiveLanes < 0 {
		st.ActiveLanes = 0
	}
	if st.RunningLanes < 0 {
		st.RunningLanes = 0
	}
	s.state = st
	if st.Attached && !wasAttached {
		s.lastAttachedAt = time.Now().UTC()
	}
	select {
	case <-s.shutdownCh:
	default:
		_ = s.writeMetadataLocked()
	}
	s.stateMu.Unlock()
}

func (s *Server) writeMetadataLocked() error {
	meta := Metadata{
		ProtocolVersion:    ProtocolVersion,
		ID:                 s.id,
		PID:                os.Getpid(),
		Root:               s.state.Root,
		ConfigPath:         s.configPath,
		SocketPath:         s.sockPath,
		Version:            s.version,
		StartedAt:          s.startedAt,
		Attached:           s.state.Attached,
		LastAttachedAt:     s.lastAttachedAt,
		OpenDocs:           s.state.OpenDocs,
		DirtyDocs:          s.state.DirtyDocs,
		Terminals:          s.state.Terminals,
		ForwardedPorts:     s.state.ForwardedPorts,
		ActiveAgents:       s.state.ActiveAgents,
		PendingPermissions: s.state.PendingPermissions,
		PendingReviews:     s.state.PendingReviews,
		WorkspaceMode:      s.state.WorkspaceMode,
		ActiveLanes:        s.state.ActiveLanes,
		RunningLanes:       s.state.RunningLanes,
	}
	return WriteMetadata(s.metaPath, meta)
}

func (s *Server) currentWelcome(ok bool, errMsg string) WelcomeResponse {
	s.stateMu.RLock()
	st := s.state
	s.stateMu.RUnlock()
	return WelcomeResponse{
		OK:                 ok,
		Error:              errMsg,
		ProtocolVersion:    ProtocolVersion,
		ID:                 s.id,
		PID:                os.Getpid(),
		Root:               st.Root,
		Attached:           st.Attached,
		OpenDocs:           st.OpenDocs,
		DirtyDocs:          st.DirtyDocs,
		Terminals:          st.Terminals,
		ForwardedPorts:     st.ForwardedPorts,
		ActiveAgents:       st.ActiveAgents,
		PendingPermissions: st.PendingPermissions,
		PendingReviews:     st.PendingReviews,
		WorkspaceMode:      st.WorkspaceMode,
		ActiveLanes:        st.ActiveLanes,
		RunningLanes:       st.RunningLanes,
		StartedAt:          s.startedAt,
		SafeShutdown:       true,
		IdleShutdown:       true,
	}
}

// Start begins accepting client connections. If initialAttachTimeout > 0, the
// daemon shuts down automatically if no client attaches within that window.
func (s *Server) Start(initialAttachTimeout time.Duration) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.acceptLoop()
	}()
	if initialAttachTimeout > 0 {
		go func() {
			timer := time.NewTimer(initialAttachTimeout)
			defer timer.Stop()
			select {
			case <-s.firstAttachCh:
			case <-s.shutdownCh:
			case <-timer.C:
				s.RequestShutdown()
			}
		}()
	}
}

func (s *Server) acceptLoop() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-s.shutdownCh:
				return
			default:
				time.Sleep(10 * time.Millisecond)
				continue
			}
		}
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			s.handleConn(c)
		}(conn)
	}
}

func (s *Server) handleConn(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	typ, payload, err := ReadFrame(conn)
	if err != nil || typ != FrameHello {
		_ = conn.Close()
		return
	}
	var hello HelloRequest
	if err := DecodeJSONFrame(payload, &hello); err != nil {
		_ = WriteJSONFrame(conn, FrameWelcome, s.currentWelcome(false, "invalid handshake payload"))
		_ = conn.Close()
		return
	}
	if hello.ProtocolVersion != ProtocolVersion {
		_ = WriteJSONFrame(conn, FrameWelcome, s.currentWelcome(false, fmt.Sprintf("protocol version mismatch: client=%d daemon=%d", hello.ProtocolVersion, ProtocolVersion)))
		_ = conn.Close()
		return
	}

	switch hello.Mode {
	case ModePing:
		_ = WriteJSONFrame(conn, FrameWelcome, s.currentWelcome(true, ""))
		_ = conn.Close()
		return
	case ModeShutdown:
		s.handleShutdown(conn, hello)
		return
	case ModeReloadConfig:
		s.handleReloadConfig(conn)
		return
	case ModeAttach:
		s.handleAttach(conn, hello)
	default:
		_ = WriteJSONFrame(conn, FrameWelcome, s.currentWelcome(false, "unknown mode: "+hello.Mode))
		_ = conn.Close()
	}
}

func (s *Server) handleShutdown(conn net.Conn, hello HelloRequest) {
	defer conn.Close()
	s.stateMu.RLock()
	optHandler := s.idleShutdownHandler
	handler := s.shutdownHandler
	st := s.state
	s.stateMu.RUnlock()

	checkTimeout := 1500 * time.Millisecond
	if hello.TimeoutMs > 0 {
		checkTimeout = time.Duration(hello.TimeoutMs) * time.Millisecond
	}

	var err error
	if optHandler != nil {
		err = optHandler(hello.Force, hello.IdleOnly, checkTimeout)
	} else {
		if !hello.Force && hello.IdleOnly {
			if st.Attached {
				err = &ShutdownRefusedError{
					Message: fmt.Sprintf("cannot stop active daemon for %s: client terminal is currently attached", st.Root),
				}
			} else if st.Terminals > 0 {
				err = &ShutdownRefusedError{
					Message: fmt.Sprintf("cannot stop active daemon for %s: %d running terminal(s)", st.Root, st.Terminals),
				}
			} else if st.ForwardedPorts > 0 {
				err = &ShutdownRefusedError{
					Message: fmt.Sprintf("cannot stop active daemon for %s: %d forwarded port(s)", st.Root, st.ForwardedPorts),
				}
			} else if st.ActiveAgents > 0 || st.PendingPermissions > 0 || st.RunningLanes > 0 {
				err = &ShutdownRefusedError{
					Message: activeWorkRefusalMessage(st.Root, st.ActiveAgents, st.PendingPermissions, st.RunningLanes),
				}
			}
		}
		if err == nil {
			if handler != nil {
				err = handler(hello.Force, checkTimeout)
			} else if !hello.Force && st.DirtyDocs > 0 {
				err = &UnsavedChangesError{
					Root:      st.Root,
					DirtyDocs: st.DirtyDocs,
				}
			}
		}
	}
	if err != nil {
		resp := s.currentWelcome(false, err.Error())
		switch {
		case errors.Is(err, ErrUnsavedChanges):
			resp.Code = CodeUnsavedChanges
			var ue *UnsavedChangesError
			if errors.As(err, &ue) && ue.DirtyDocs > 0 {
				resp.DirtyDocs = ue.DirtyDocs
			}
		case errors.Is(err, ErrShutdownInProgress):
			resp.Code = CodeShutdownInProgress
		case errors.Is(err, ErrShutdownTimeout):
			resp.Code = CodeShutdownTimeout
		default:
			resp.Code = CodeShutdownRefused
		}
		_ = WriteJSONFrame(conn, FrameWelcome, resp)
		return
	}
	_ = WriteJSONFrame(conn, FrameWelcome, s.currentWelcome(true, ""))
	s.RequestShutdown()
}

func (s *Server) handleReloadConfig(conn net.Conn) {
	defer conn.Close()
	select {
	case <-s.shutdownCh:
		_ = WriteJSONFrame(conn, FrameWelcome, s.currentWelcome(false, "SunBook daemon is shutting down"))
		return
	default:
	}
	select {
	case s.reloadCh <- struct{}{}:
	default:
	}
	_ = WriteJSONFrame(conn, FrameWelcome, s.currentWelcome(true, ""))
}

func (s *Server) handleAttach(conn net.Conn, hello HelloRequest) {
	select {
	case <-s.shutdownCh:
		_ = WriteJSONFrame(conn, FrameWelcome, s.currentWelcome(false, "SunBook daemon is shutting down"))
		_ = conn.Close()
		return
	default:
	}
	_ = conn.SetReadDeadline(time.Time{})
	// Send Welcome BEFORE Screen.Init so the client enters raw mode and starts
	// proxying terminal capability probe replies back to tcell.
	if err := WriteJSONFrame(conn, FrameWelcome, s.currentWelcome(true, "")); err != nil {
		_ = conn.Close()
		return
	}
	rt := NewRemoteTty(conn, tty.WindowSize{
		Width:       hello.Width,
		Height:      hello.Height,
		PixelWidth:  hello.PixelWidth,
		PixelHeight: hello.PixelHeight,
	})
	_ = rt.SetWriteDeadline(time.Now().Add(3 * time.Second))
	screen, colorTTY, err := InitRemoteScreen(rt, hello.Env)
	_ = rt.SetWriteDeadline(time.Time{})
	if err != nil {
		rt.SetDetachNotice(DetachError, "failed to initialize terminal screen: "+err.Error(), 1)
		_ = rt.SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
		_ = rt.Close()
		return
	}
	ac := AttachConnection{
		Screen:        screen,
		ColorTTY:      colorTTY,
		RemoteTTY:     rt,
		TargetDir:     CanonicalPath(hello.TargetDir),
		TargetFile:    CanonicalPath(hello.TargetFile),
		WorkspaceMode: NormalizeWorkspaceMode(hello.WorkspaceMode),
		ToolEnv:       FilterToolEnv(hello.ToolEnv),
		Multiplexer:   string(clipboard.ParseMultiplexer(hello.Multiplexer)),
	}
	select {
	case s.attachCh <- ac:
		s.firstAttachOnce.Do(func() { close(s.firstAttachCh) })
	case <-s.shutdownCh:
		rt.SetDetachNotice(DetachShutdown, "SunBook daemon is shutting down", 0)
		_ = rt.SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
		screen.Fini()
	case <-rt.Disconnected():
		_ = rt.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
		screen.Fini()
	}
}

// Close stops accepting new connections and removes socket and metadata files.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.BeginShutdown()
		s.wg.Wait()
		// Drain any unconsumed attach connections so no client hangs.
		for {
			select {
			case ac := <-s.attachCh:
				ac.RemoteTTY.SetDetachNotice(DetachShutdown, "SunBook daemon stopped", 0)
				_ = ac.RemoteTTY.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
				ac.Screen.Fini()
			default:
				RemoveFiles(s.sockPath, s.metaPath)
				return
			}
		}
	})
}
