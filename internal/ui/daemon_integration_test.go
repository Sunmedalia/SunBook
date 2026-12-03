package ui_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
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
