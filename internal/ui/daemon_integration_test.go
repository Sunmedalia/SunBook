package ui_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/tty"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/daemon"
	"sunbook/internal/ui"
)

type slowTeardownScreen struct {
	tcell.Screen
	entered chan struct{}
	release chan struct{}
}

func (s *slowTeardownScreen) Fini() {
	close(s.entered)
	<-s.release
	s.Screen.Fini()
}

type noopClientHandle struct{}

func (noopClientHandle) SetDetachNotice(string, string, int) {}
func (noopClientHandle) SetWriteDeadline(time.Time) error    { return nil }
func (noopClientHandle) Disconnected() <-chan struct{}       { return nil }

func newRealSocketEnv(t *testing.T) (sockDir, sockPath, metaPath, root string) {
	t.Helper()
	var err error
	sockDir, err = os.MkdirTemp("/tmp", "sb-int-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath = filepath.Join(sockDir, "int00001.sock")
	metaPath = filepath.Join(sockDir, "int00001.json")
	root = daemon.CanonicalPath(t.TempDir())
	return sockDir, sockPath, metaPath, root
}

func wireShutdownHandler(srv *daemon.Server, app *ui.App) {
	srv.SetShutdownHandler(func(force bool, timeout time.Duration) error {
		err := app.RequestDaemonShutdown(force, timeout)
		if err == nil {
			return nil
		}
		var ue *ui.DaemonUnsavedError
		if errors.As(err, &ue) {
			return &daemon.UnsavedChangesError{
				Root:      ue.Root,
				DirtyDocs: ue.DirtyDocs,
				Message:   ue.Error(),
			}
		}
		var inProg *ui.DaemonShutdownInProgressError
		if errors.As(err, &inProg) {
			return &daemon.ShutdownInProgressError{Message: err.Error()}
		}
		var timedOut *ui.DaemonShutdownTimeoutError
		if errors.As(err, &timedOut) {
			return &daemon.ShutdownTimeoutError{Message: err.Error()}
		}
		return err
	})
}

func TestRealSocketSlowScreenTeardownDoesNotTimeoutClient(t *testing.T) {
	if !daemon.Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	_, sockPath, metaPath, root := newRealSocketEnv(t)

	attachCh := make(chan ui.AttachEvent, 2)
	shutdownCh := make(chan struct{})
	attachedCh := make(chan struct{})
	attachedOnce := false
	host := &ui.DaemonHost{
		SelfID:     "int00001",
		AttachCh:   attachCh,
		ShutdownCh: shutdownCh,
		OnStateChange: func(snap ui.DaemonSnapshot) {
			if snap.Attached && !attachedOnce {
				attachedOnce = true
				close(attachedCh)
			}
		},
	}
	app, err := ui.NewDaemon(config.Default(), root, host)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := daemon.NewServer("int00001", sockPath, metaPath, filepath.Join(root, "cfg.json"), "test", app.Root())
	if err != nil {
		app.Close()
		t.Fatal(err)
	}
	wireShutdownHandler(srv, app)
	srv.Start(10 * time.Second)

	runDone := make(chan struct{})
	var runErr error
	go func() {
		defer close(runDone)
		runErr = app.Run()
	}()
	t.Cleanup(func() {
		srv.Close()
		select {
		case <-runDone:
		case <-time.After(2 * time.Second):
		}
	})

	// Attach a real screen whose Fini() blocks well past the client's RPC timeout.
	mt := vt.NewMockTerm(vt.MockOptSize{X: 100, Y: 30})
	baseScreen, err := tcell.NewTerminfoScreenFromTty(mt)
	if err != nil {
		t.Fatal(err)
	}
	if err := baseScreen.Init(); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	slow := &slowTeardownScreen{Screen: baseScreen, entered: entered, release: release}
	attachCh <- ui.AttachEvent{Screen: slow, Handle: noopClientHandle{}, TargetDir: root}

	select {
	case <-attachedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow screen attach")
	}

	// Send shutdown over the real Unix socket with a short 300ms client budget while
	// screen Fini() stays blocked until we explicitly release it.
	start := time.Now()
	if err := daemon.RequestShutdown(sockPath, false, 300*time.Millisecond); err != nil {
		close(release)
		t.Fatalf("expected immediate OK from real socket during slow screen teardown, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		close(release)
		t.Fatalf("shutdown RPC waited on slow teardown: %v", elapsed)
	}

	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("expected slow screen Fini() to be entered")
	}

	// While teardown is STILL blocked inside Fini(), a second real-socket shutdown
	// request must immediately report ErrShutdownInProgress (never i/o timeout).
	err2 := daemon.RequestShutdown(sockPath, false, 300*time.Millisecond)
	if !errors.Is(err2, daemon.ErrShutdownInProgress) {
		close(release)
		t.Fatalf("expected ErrShutdownInProgress while Fini is blocked, got %v", err2)
	}

	close(release)
	select {
	case <-runDone:
		if runErr != nil {
			t.Fatalf("app.Run returned error: %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("app.Run did not exit after releasing slow teardown")
	}
}

func TestRealSocketStalledUIReturnsStructuredTimeoutBeforeClientDeadline(t *testing.T) {
	if !daemon.Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	_, sockPath, metaPath, root := newRealSocketEnv(t)

	host := &ui.DaemonHost{
		SelfID:     "int00002",
		AttachCh:   make(chan ui.AttachEvent, 2),
		ShutdownCh: make(chan struct{}),
	}
	// Do NOT start app.Run() so the UI loop does not drain a.updates (stalled UI).
	app, err := ui.NewDaemon(config.Default(), root, host)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	srv, err := daemon.NewServer("int00002", sockPath, metaPath, filepath.Join(root, "cfg.json"), "test", app.Root())
	if err != nil {
		t.Fatal(err)
	}
	wireShutdownHandler(srv, app)
	srv.Start(10 * time.Second)
	defer srv.Close()

	// Client budget 500ms; server budget receives headroom (<500ms) and must send
	// structured ErrShutdownTimeout BEFORE the client socket hits raw i/o timeout.
	err = daemon.RequestShutdown(sockPath, false, 500*time.Millisecond)
	if !errors.Is(err, daemon.ErrShutdownTimeout) {
		t.Fatalf("expected structured daemon.ErrShutdownTimeout over real socket, got %T: %v", err, err)
	}
	if _, pingErr := daemon.Ping(sockPath, time.Second); pingErr != nil {
		t.Fatalf("daemon must stay alive after pre-commit timeout: %v", pingErr)
	}
}

type captureLocalTty struct {
	mu       sync.Mutex
	ws       tty.WindowSize
	inCh     chan []byte
	drainCh  chan struct{}
	drainOne sync.Once
	outBuf   bytes.Buffer
}

func newCaptureLocalTty(w, h int) *captureLocalTty {
	return &captureLocalTty{
		ws:      tty.WindowSize{Width: w, Height: h},
		inCh:    make(chan []byte, 16),
		drainCh: make(chan struct{}),
	}
}

func (f *captureLocalTty) Start() error                        { return nil }
func (f *captureLocalTty) Drain() error                        { f.drainOne.Do(func() { close(f.drainCh) }); return nil }
func (f *captureLocalTty) Stop() error                         { return nil }
func (f *captureLocalTty) Close() error                        { return nil }
func (f *captureLocalTty) NotifyResize(chan<- bool)            {}
func (f *captureLocalTty) WindowSize() (tty.WindowSize, error) { return f.ws, nil }
func (f *captureLocalTty) Read(p []byte) (int, error) {
	select {
	case <-f.drainCh:
		return 0, io.EOF
	case b := <-f.inCh:
		return copy(p, b), nil
	}
}
func (f *captureLocalTty) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.outBuf.Write(p)
}
func (f *captureLocalTty) Output() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.outBuf.String()
}

func TestRealSocketStalledClientDoesNotBlockTakeoverOrShutdown(t *testing.T) {
	if !daemon.Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TCELL_NEGOTIATE", "disable")
	t.Setenv("TCELL_KEYBOARD_PROTOCOL", "legacy")

	_, sockPath, metaPath, root := newRealSocketEnv(t)
	sample := filepath.Join(root, "sample.txt")
	if err := os.WriteFile(sample, []byte("STALLED_TAKEOVER_OK\n"), 0644); err != nil {
		t.Fatal(err)
	}

	uiAttachCh := make(chan ui.AttachEvent, 4)
	uiShutdownCh := make(chan struct{})
	host := &ui.DaemonHost{
		SelfID:     "int00003",
		AttachCh:   uiAttachCh,
		ShutdownCh: uiShutdownCh,
	}
	app, err := ui.NewDaemon(config.Default(), sample, host)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := daemon.NewServer("int00003", sockPath, metaPath, filepath.Join(root, "cfg.json"), "test", app.Root())
	if err != nil {
		app.Close()
		t.Fatal(err)
	}
	wireShutdownHandler(srv, app)
	srv.Start(10 * time.Second)

	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		defer close(uiShutdownCh)
		for {
			select {
			case <-srv.ShutdownCh():
				return
			case ac := <-srv.AttachCh():
				ev := ui.AttachEvent{
					Screen:        ac.Screen,
					RequestColors: ac.ColorTTY.RequestColors,
					Handle:        ac.RemoteTTY,
					TargetDir:     ac.TargetDir,
					TargetFile:    ac.TargetFile,
				}
				select {
				case uiAttachCh <- ev:
				case <-srv.ShutdownCh():
					ac.Screen.Fini()
					return
				}
			}
		}
	}()

	runDone := make(chan struct{})
	var runErr error
	go func() {
		defer close(runDone)
		runErr = app.Run()
	}()
	t.Cleanup(func() {
		srv.Close()
		<-bridgeDone
		select {
		case <-runDone:
		case <-time.After(2 * time.Second):
		}
	})

	// Client 1 attaches over a real Unix socket, completes Welcome handshake, then
	// intentionally NEVER reads any FrameStdout bytes while triggering full-screen
	// redraws so the Unix socket send buffer saturates.
	stalledConn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer stalledConn.Close()
	if uc, ok := stalledConn.(*net.UnixConn); ok {
		_ = uc.SetReadBuffer(4096)
	}
	if err := daemon.WriteJSONFrame(stalledConn, daemon.FrameHello, daemon.HelloRequest{
		ProtocolVersion: daemon.ProtocolVersion,
		Mode:            daemon.ModeAttach,
		TargetDir:       root,
		Width:           110,
		Height:          32,
		Env:             daemon.CollectClientEnv(),
	}); err != nil {
		t.Fatal(err)
	}
	typ, payload, err := daemon.ReadFrame(stalledConn)
	if err != nil || typ != daemon.FrameWelcome {
		t.Fatalf("client 1 handshake failed: typ=%d err=%v", typ, err)
	}
	var w daemon.WelcomeResponse
	if err := daemon.DecodeJSONFrame(payload, &w); err != nil || !w.OK {
		t.Fatalf("client 1 welcome rejected: %+v err=%v", w, err)
	}

	// Trigger repeated full-screen redraws (Ctrl+B toggles Explorer without dirtying
	// sample.txt) while NEVER reading from stalledConn so its send buffer fills up.
	stopFlood := make(chan struct{})
	floodDone := make(chan struct{})
	go func() {
		defer close(floodDone)
		for range 80 {
			select {
			case <-stopFlood:
				return
			default:
			}
			if err := daemon.WriteFrame(stalledConn, daemon.FrameStdin, []byte{0x02}); err != nil {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()

	// Give Client 1's unread socket buffer time to saturate and trigger write stalls.
	time.Sleep(200 * time.Millisecond)

	// Client 2 attaches over a real Unix socket while Client 1 STILL stays open and unread.
	client2Tty := newCaptureLocalTty(110, 32)
	client2Done := make(chan error, 1)
	go func() {
		_, aerr := daemon.Attach(sockPath, root, "", client2Tty)
		client2Done <- aerr
	}()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(client2Tty.Output(), "STALLED_TAKEOVER_OK") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(client2Tty.Output(), "STALLED_TAKEOVER_OK") {
		close(stopFlood)
		<-floodDone
		t.Fatalf("client 2 failed to take over while client 1 was stalled (got %d bytes)", len(client2Tty.Output()))
	}

	close(stopFlood)
	<-floodDone

	// Normal (non-force) shutdown RPC must also succeed promptly without timing out.
	if err := daemon.RequestShutdown(sockPath, false, 2*time.Second); err != nil {
		t.Fatalf("non-force RequestShutdown failed after stalled client 1: %v", err)
	}
	select {
	case aerr := <-client2Done:
		if aerr != nil {
			t.Fatalf("client 2 returned error on shutdown: %v", aerr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("client 2 did not exit after shutdown")
	}
	select {
	case <-runDone:
		if runErr != nil {
			t.Fatalf("app.Run returned error: %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon app.Run did not exit cleanly")
	}
}

type mouseStateScreen struct {
	tcell.Screen
	mu       sync.Mutex
	snapshot string
	enabled  atomic.Int32
	disabled atomic.Int32
	lastOn   atomic.Bool
}

func (s *mouseStateScreen) EnableMouse(flags ...tcell.MouseFlags) {
	s.enabled.Add(1)
	s.lastOn.Store(true)
	s.Screen.EnableMouse(flags...)
}

func (s *mouseStateScreen) DisableMouse() {
	s.disabled.Add(1)
	s.lastOn.Store(false)
	s.Screen.DisableMouse()
}

func (s *mouseStateScreen) captureSnapshotLocked() {
	w, h := s.Screen.Size()
	var b strings.Builder
	for y := range h {
		for x := range w {
			str, _, _ := s.Screen.Get(x, y)
			if str == "" {
				b.WriteByte(' ')
			} else {
				b.WriteString(str)
			}
		}
		b.WriteByte('\n')
	}
	s.snapshot = b.String()
}

func (s *mouseStateScreen) textSnapshot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot
}

func (s *mouseStateScreen) Show() {
	s.Screen.Show()
	s.mu.Lock()
	s.captureSnapshotLocked()
	s.mu.Unlock()
}

func (s *mouseStateScreen) Sync() {
	s.Screen.Sync()
	s.mu.Lock()
	s.captureSnapshotLocked()
	s.mu.Unlock()
}

func TestRealSocketMouseCaptureSyncAcrossSiblingDaemons(t *testing.T) {
	if !daemon.Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	sockDir, err := os.MkdirTemp("/tmp", "sb-mcsync-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mouseCapture": true}`), 0600); err != nil {
		t.Fatal(err)
	}

	type daemonInstance struct {
		app      *ui.App
		srv      *daemon.Server
		attachCh chan ui.AttachEvent
		attached *atomic.Bool
		runDone  chan struct{}
	}
	startDaemon := func(id string) *daemonInstance {
		t.Helper()
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		root := daemon.CanonicalPath(t.TempDir())
		attachCh := make(chan ui.AttachEvent, 4)
		reloadCh := make(chan struct{}, 1)
		shutdownCh := make(chan struct{})
		attached := &atomic.Bool{}
		host := &ui.DaemonHost{
			SelfID:         id,
			AttachCh:       attachCh,
			ReloadConfigCh: reloadCh,
			ShutdownCh:     shutdownCh,
			OnStateChange: func(snap ui.DaemonSnapshot) {
				attached.Store(snap.Attached)
			},
			NotifyConfigChanged: func(ctx context.Context) {
				daemon.NotifyConfigChangedInDir(ctx, sockDir, cfgPath, id)
			},
		}
		app, err := ui.NewDaemon(cfg, root, host)
		if err != nil {
			t.Fatal(err)
		}
		sockPath := filepath.Join(sockDir, id+".sock")
		metaPath := filepath.Join(sockDir, id+".json")
		srv, err := daemon.NewServer(id, sockPath, metaPath, cfgPath, "test", app.Root())
		if err != nil {
			app.Close()
			t.Fatal(err)
		}
		wireShutdownHandler(srv, app)
		srv.Start(10 * time.Second)

		bridgeDone := make(chan struct{})
		go func() {
			defer close(bridgeDone)
			defer close(shutdownCh)
			for {
				select {
				case <-srv.ShutdownCh():
					return
				case <-srv.ReloadCh():
					select {
					case reloadCh <- struct{}{}:
					default:
					}
				}
			}
		}()

		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			_ = app.Run()
		}()
		t.Cleanup(func() {
			srv.Close()
			<-bridgeDone
			select {
			case <-runDone:
			case <-time.After(3 * time.Second):
				t.Errorf("daemon %s did not exit cleanly", id)
			}
		})
		return &daemonInstance{app: app, srv: srv, attachCh: attachCh, attached: attached, runDone: runDone}
	}

	newScreen := func() *mouseStateScreen {
		t.Helper()
		mt := vt.NewMockTerm(vt.MockOptSize{X: 110, Y: 32})
		sc, err := tcell.NewTerminfoScreenFromTty(mt)
		if err != nil {
			t.Fatal(err)
		}
		if err := sc.Init(); err != nil {
			t.Fatal(err)
		}
		return &mouseStateScreen{Screen: sc}
	}

	waitCond := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}

	dA := startDaemon("daemonA1")
	dB := startDaemon("daemonB1")

	screenA := newScreen()
	screenB := newScreen()
	discB := make(chan struct{})
	dA.attachCh <- ui.AttachEvent{Screen: screenA, Handle: noopClientHandle{}}
	dB.attachCh <- ui.AttachEvent{Screen: screenB, Handle: disconnectableClientHandle{disc: discB}}

	waitCond("initial mouse enable on daemon A and B", func() bool {
		return screenA.enabled.Load() >= 1 && screenB.enabled.Load() >= 1
	})

	// 1. Toggle Mouse Capture OFF in daemon A via Alt+Shift+M; sibling daemon B must
	// immediately disable mouse capture and show MOUSE OFF in its status bar.
	screenA.EventQ() <- tcell.NewEventKey(tcell.KeyRune, "M", tcell.ModAlt|tcell.ModShift)
	waitCond("daemon B disables mouse capture after daemon A Alt+Shift+M", func() bool {
		return screenA.disabled.Load() >= 1 && screenB.disabled.Load() >= 1 && !screenB.lastOn.Load()
	})
	waitCond("daemon B status bar shows MOUSE OFF", func() bool {
		return strings.Contains(screenB.textSnapshot(), "MOUSE OFF")
	})

	// 2. Toggle Mouse Capture back ON in daemon B via Alt+Shift+M; daemon A must
	// immediately re-enable mouse capture and clear MOUSE OFF.
	enABefore := screenA.enabled.Load()
	screenB.EventQ() <- tcell.NewEventKey(tcell.KeyRune, "M", tcell.ModAlt|tcell.ModShift)
	waitCond("daemon A re-enables mouse capture after daemon B Alt+Shift+M", func() bool {
		return screenA.enabled.Load() > enABefore && screenA.lastOn.Load()
	})
	waitCond("daemon A status bar clears MOUSE OFF", func() bool {
		return !strings.Contains(screenA.textSnapshot(), "MOUSE OFF")
	})

	// 3. Detach daemon B into the background, toggle Mouse Capture OFF on
	// daemon A, then reattach a fresh screen to daemon B and verify it starts
	// directly with mouse capture disabled (no stale EnableMouse call).
	close(discB)
	waitCond("daemon B detaches into background", func() bool {
		return !dB.attached.Load()
	})
	screenA.EventQ() <- tcell.NewEventKey(tcell.KeyRune, "M", tcell.ModAlt|tcell.ModShift)
	waitCond("daemon A persists mouseCapture=false to config.json", func() bool {
		if screenA.lastOn.Load() {
			return false
		}
		mc, err := config.LoadMouseCapture(cfgPath)
		return err == nil && !mc
	})
	screenB2 := newScreen()
	dB.attachCh <- ui.AttachEvent{Screen: screenB2, Handle: noopClientHandle{}}
	waitCond("reattached daemon B starts with mouse capture disabled", func() bool {
		return dB.attached.Load() && screenB2.disabled.Load() >= 1
	})
	if screenB2.enabled.Load() != 0 {
		t.Fatalf("reattached daemon B enabled mouse capture before disabling it: enabled=%d disabled=%d", screenB2.enabled.Load(), screenB2.disabled.Load())
	}
}

type disconnectableClientHandle struct {
	disc <-chan struct{}
}

func (disconnectableClientHandle) SetDetachNotice(string, string, int) {}
func (disconnectableClientHandle) SetWriteDeadline(time.Time) error    { return nil }
func (h disconnectableClientHandle) Disconnected() <-chan struct{}     { return h.disc }
