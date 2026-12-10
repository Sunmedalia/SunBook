package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/tty"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, FrameStdin, []byte("hello world")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(&buf, FrameClientBye, nil); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSONFrame(&buf, FrameResize, ResizePayload{Width: 120, Height: 40}); err != nil {
		t.Fatal(err)
	}

	typ, data, err := ReadFrame(&buf)
	if err != nil || typ != FrameStdin || string(data) != "hello world" {
		t.Fatalf("got (%d, %q, %v)", typ, data, err)
	}
	typ, data, err = ReadFrame(&buf)
	if err != nil || typ != FrameClientBye || len(data) != 0 {
		t.Fatalf("got (%d, %v, %v)", typ, data, err)
	}
	typ, data, err = ReadFrame(&buf)
	if err != nil || typ != FrameResize {
		t.Fatalf("got (%d, %v)", typ, err)
	}
	var rp ResizePayload
	if err := DecodeJSONFrame(data, &rp); err != nil || rp.Width != 120 || rp.Height != 40 {
		t.Fatalf("unexpected resize payload: %+v err=%v", rp, err)
	}
}

func TestFindBestMatchAndPrefixSafety(t *testing.T) {
	base := CanonicalPath(t.TempDir())
	repo := filepath.Join(base, "repo")
	repo2 := filepath.Join(base, "repo2")
	sub := filepath.Join(repo, "services", "api")
	deep := filepath.Join(sub, "cmd")
	for _, d := range []string{repo, repo2, deep} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	if IsPathWithin(repo, repo2) {
		t.Fatalf("sibling prefix %s must not match %s", repo2, repo)
	}
	if !IsPathWithin(repo, deep) {
		t.Fatalf("expected %s within %s", deep, repo)
	}

	t1 := time.Now().Add(-2 * time.Minute)
	t2 := time.Now().Add(-1 * time.Minute)
	entries := []Info{
		{ID: "parent", Root: base, StartedAt: t1, ProtocolVersion: ProtocolVersion},
		{ID: "repo", Root: repo, StartedAt: t1, ProtocolVersion: ProtocolVersion},
		{ID: "sub-old", Root: sub, StartedAt: t1, LastAttachedAt: t1, ProtocolVersion: ProtocolVersion},
		{ID: "sub-new", Root: sub, StartedAt: t1, LastAttachedAt: t2, ProtocolVersion: ProtocolVersion},
	}

	// Nearest ancestor wins, and among equal roots the most recently attached wins.
	best, ok := FindBestMatch(entries, deep)
	if !ok || best.ID != "sub-new" {
		t.Fatalf("expected sub-new for %s, got %+v ok=%v", deep, best, ok)
	}

	// Inside repo2 should fall back to base, not repo.
	best, ok = FindBestMatch(entries, repo2)
	if !ok || best.ID != "parent" {
		t.Fatalf("expected parent for %s, got %+v ok=%v", repo2, best, ok)
	}

	// Unrelated directory matches nothing.
	other := CanonicalPath(t.TempDir())
	if _, ok := FindBestMatch(entries, other); ok {
		t.Fatalf("expected no match for unrelated dir %s", other)
	}
}

func TestRuntimeDirLengthAndIsolation(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	t.Setenv("SUNBOOK_DAEMON_DIR", "")
	dirA, err := RuntimeDir("/some/very/long/path/to/configA/sunbook/config.json")
	if err != nil {
		t.Fatal(err)
	}
	dirB, err := RuntimeDir("/some/very/long/path/to/configB/sunbook/config.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(dirA)
		_ = os.RemoveAll(dirB)
	})
	if dirA == dirB {
		t.Fatalf("expected distinct runtime dirs for distinct configs, both %s", dirA)
	}
	sampleSock := filepath.Join(dirA, "12345678.sock")
	if len(sampleSock) >= 100 {
		t.Fatalf("socket path too long for unix sun_path: %d (%s)", len(sampleSock), sampleSock)
	}
}

func TestWithRegistryLockSerializesCallers(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	dir := t.TempDir()
	var active atomic.Int32
	var overlap atomic.Bool
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := WithRegistryLock(dir, func() error {
				if active.Add(1) > 1 {
					overlap.Store(true)
				}
				time.Sleep(15 * time.Millisecond)
				active.Add(-1)
				return nil
			})
			if err != nil {
				t.Errorf("lock error: %v", err)
			}
		}()
	}
	wg.Wait()
	if overlap.Load() {
		t.Fatal("expected WithRegistryLock to serialize callers")
	}
}

func TestRemoteTtyDrainPreservesTeardownOutputOrder(t *testing.T) {
	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()

	rt := NewRemoteTty(serverConn, tty.WindowSize{Width: 100, Height: 30})
	if err := rt.Start(); err != nil {
		t.Fatal(err)
	}

	// Collect all frames received on client side in exact wire order.
	type frame struct {
		typ     byte
		payload []byte
	}
	var got []frame
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			typ, payload, err := ReadFrame(clientConn)
			if err != nil {
				return
			}
			got = append(got, frame{typ: typ, payload: payload})
		}
	}()

	// Send input + resize from client.
	if err := WriteFrame(clientConn, FrameStdin, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	resizeCh := make(chan bool, 1)
	rt.NotifyResize(resizeCh)
	if err := WriteJSONFrame(clientConn, FrameResize, ResizePayload{Width: 120, Height: 40}); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, 8)
	n, err := rt.Read(buf)
	if err != nil || string(buf[:n]) != "abc" {
		t.Fatalf("expected abc, got %q err=%v", buf[:n], err)
	}
	select {
	case <-resizeCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for resize notification")
	}
	if ws, _ := rt.WindowSize(); ws.Width != 120 || ws.Height != 40 {
		t.Fatalf("unexpected window size: %+v", ws)
	}

	// Simulate tcell disengage order: Drain -> Read unblocks -> Write exitCA -> Stop -> Close.
	readUnblocked := make(chan error, 1)
	go func() {
		_, rerr := rt.Read(buf)
		readUnblocked <- rerr
	}()
	time.Sleep(15 * time.Millisecond)
	if err := rt.Drain(); err != nil {
		t.Fatal(err)
	}
	select {
	case rerr := <-readUnblocked:
		if rerr != io.EOF {
			t.Fatalf("expected EOF after Drain, got %v", rerr)
		}
	case <-time.After(time.Second):
		t.Fatal("Read did not unblock on Drain")
	}

	// Teardown escapes written AFTER Drain must still reach the client before FrameDetach.
	rt.SetDetachNotice(DetachBackground, "kept running", 0)
	if _, err := rt.Write([]byte("\x1b[?1049l")); err != nil {
		t.Fatalf("Write after Drain failed: %v", err)
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	<-done

	if len(got) != 2 {
		t.Fatalf("expected 2 frames (stdout then detach), got %d: %+v", len(got), got)
	}
	if got[0].typ != FrameStdout || string(got[0].payload) != "\x1b[?1049l" {
		t.Fatalf("unexpected first frame: %+v", got[0])
	}
	if got[1].typ != FrameDetach {
		t.Fatalf("expected FrameDetach second, got type %d", got[1].typ)
	}
	var notice DetachPayload
	if err := DecodeJSONFrame(got[1].payload, &notice); err != nil {
		t.Fatal(err)
	}
	if notice.Reason != DetachBackground || notice.Message != "kept running" {
		t.Fatalf("unexpected detach notice: %+v", notice)
	}
}

func TestRemoteTtyWriteTimeoutAndLockFreeSetWriteDeadline(t *testing.T) {
	// 1. Bounded per-write timeout automatically disconnects a peer that never reads.
	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()
	rt := NewRemoteTty(serverConn, tty.WindowSize{Width: 80, Height: 24})
	rt.SetWriteTimeout(80 * time.Millisecond)

	start := time.Now()
	if _, err := rt.Write([]byte("blocked output")); err == nil {
		t.Fatal("expected write timeout when peer never reads")
	}
	if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
		t.Fatalf("write timeout took too long: %v", elapsed)
	}
	select {
	case <-rt.Disconnected():
	default:
		t.Fatal("expected Disconnected() closed immediately after write timeout")
	}
	// Subsequent writes in the same frame must fail immediately without waiting again.
	start = time.Now()
	if _, err := rt.Write([]byte("second write")); err != io.ErrClosedPipe {
		t.Fatalf("expected io.ErrClosedPipe on subsequent write, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("subsequent write after failure should return immediately, took %v", elapsed)
	}
	_ = rt.Close()

	// 2. SetWriteDeadline from another goroutine interrupts a blocked Write without
	// deadlocking on writeMu.
	serverConn2, clientConn2 := net.Pipe()
	defer clientConn2.Close()
	rt2 := NewRemoteTty(serverConn2, tty.WindowSize{Width: 80, Height: 24})
	rt2.SetWriteTimeout(5 * time.Second)

	writeDone := make(chan error, 1)
	go func() {
		_, err := rt2.Write([]byte("stuck in write"))
		writeDone <- err
	}()
	time.Sleep(30 * time.Millisecond)

	deadlineDone := make(chan error, 1)
	go func() {
		deadlineDone <- rt2.SetWriteDeadline(time.Now())
	}()
	select {
	case err := <-deadlineDone:
		if err != nil {
			t.Fatalf("SetWriteDeadline failed: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("SetWriteDeadline deadlocked waiting on writeMu")
	}
	select {
	case err := <-writeDone:
		if err == nil {
			t.Fatal("expected blocked Write to fail after SetWriteDeadline(now)")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("blocked Write did not unblock after SetWriteDeadline(now)")
	}
	_ = rt2.Close()
}

type fakeLocalTty struct {
	mu       sync.Mutex
	ws       tty.WindowSize
	resizeCh chan<- bool
	inCh     chan []byte
	drainCh  chan struct{}
	drainOne sync.Once
	outBuf   bytes.Buffer
	started  bool
	stopped  bool
	closed   bool
}

func newFakeLocalTty(w, h int) *fakeLocalTty {
	return &fakeLocalTty{
		ws:      tty.WindowSize{Width: w, Height: h},
		inCh:    make(chan []byte, 16),
		drainCh: make(chan struct{}),
	}
}

func (f *fakeLocalTty) Start() error {
	f.mu.Lock()
	f.started = true
	f.mu.Unlock()
	return nil
}

func (f *fakeLocalTty) Drain() error {
	f.drainOne.Do(func() { close(f.drainCh) })
	return nil
}

func (f *fakeLocalTty) Stop() error {
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
	return nil
}

func (f *fakeLocalTty) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func (f *fakeLocalTty) Read(p []byte) (int, error) {
	select {
	case <-f.drainCh:
		return 0, io.EOF
	case chunk := <-f.inCh:
		return copy(p, chunk), nil
	}
}

func (f *fakeLocalTty) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.outBuf.Write(p)
}

func (f *fakeLocalTty) NotifyResize(ch chan<- bool) {
	f.mu.Lock()
	f.resizeCh = ch
	f.mu.Unlock()
}

func (f *fakeLocalTty) WindowSize() (tty.WindowSize, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ws, nil
}

func (f *fakeLocalTty) Output() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.outBuf.String()
}

func shortTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sb-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestServerAttachDetachPingAndCleanup(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TCELL_NEGOTIATE", "disable")
	t.Setenv("TCELL_KEYBOARD_PROTOCOL", "legacy")

	dir := shortTestDir(t)
	root := CanonicalPath(t.TempDir())
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}

	// Drop a stale dead-PID entry to verify ListInDir cleans it up.
	staleSock := filepath.Join(dir, "dead0001.sock")
	staleMeta := filepath.Join(dir, "dead0001.json")
	_ = os.WriteFile(staleSock, nil, 0600)
	_ = WriteMetadata(staleMeta, Metadata{
		ProtocolVersion: ProtocolVersion,
		ID:              "dead0001",
		PID:             99999999,
		Root:            root,
		SocketPath:      staleSock,
	})

	sockPath := filepath.Join(dir, "live0001.sock")
	metaPath := filepath.Join(dir, "live0001.json")
	srv, err := NewServer("live0001", sockPath, metaPath, filepath.Join(root, "config.json"), "test", root)
	if err != nil {
		t.Fatal(err)
	}
	srv.Start(5 * time.Second)
	defer srv.Close()

	srv.UpdateState(StateSnapshot{Root: root, OpenDocs: 2, DirtyDocs: 1, Terminals: 1})

	list, err := ListInDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != "live0001" || list[0].OpenDocs != 2 || list[0].Terminals != 1 {
		t.Fatalf("unexpected daemon list: %+v", list)
	}
	if _, err := os.Stat(staleMeta); !os.IsNotExist(err) {
		t.Fatalf("expected stale metadata to be cleaned up, err=%v", err)
	}

	// Attach a fake client targeting subdirectory `sub`.
	localTty := newFakeLocalTty(90, 28)
	type attachRes struct {
		notice DetachPayload
		err    error
	}
	done := make(chan attachRes, 1)
	go func() {
		notice, err := Attach(sockPath, sub, "", localTty)
		done <- attachRes{notice: notice, err: err}
	}()

	var ac AttachConnection
	select {
	case ac = <-srv.AttachCh():
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server attach")
	}
	if ac.TargetDir != sub {
		t.Fatalf("expected TargetDir %s, got %s", sub, ac.TargetDir)
	}
	w, h := ac.Screen.Size()
	if w != 90 || h != 28 {
		t.Fatalf("expected screen 90x28, got %dx%d", w, h)
	}

	// Deliver a keystroke from client to daemon's tcell.Screen.
	localTty.inCh <- []byte("x")
	gotKey := false
	deadline := time.After(2 * time.Second)
	for !gotKey {
		select {
		case ev := <-ac.Screen.EventQ():
			if ke, ok := ev.(*tcell.EventKey); ok && ke.Str() == "x" {
				gotKey = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for keystroke 'x' on remote screen")
		}
	}

	// Detach cleanly to background.
	ac.RemoteTTY.SetDetachNotice(DetachBackground, "kept in background", 0)
	ac.Screen.Fini()

	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("client Attach error: %v", res.err)
		}
		if res.notice.Reason != DetachBackground || !strings.Contains(res.notice.Message, "kept in background") {
			t.Fatalf("unexpected detach notice: %+v", res.notice)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("client did not exit after detach")
	}
	if !localTty.stopped || !localTty.closed {
		t.Fatalf("expected local tty stopped & closed, got stopped=%v closed=%v", localTty.stopped, localTty.closed)
	}
	if !strings.Contains(localTty.Output(), "\x1b[?1049l") {
		t.Fatalf("expected client output to include alt-screen exit escape sequence")
	}

	// Shutdown RPC should refuse when dirty without force, then succeed with force.
	if err := RequestShutdown(sockPath, false, time.Second); !errors.Is(err, ErrUnsavedChanges) {
		t.Fatalf("expected ErrUnsavedChanges when DirtyDocs=1 and force=false, got %v", err)
	}
	select {
	case <-srv.ShutdownCh():
		t.Fatal("daemon must not shut down when RequestShutdown refused unsaved changes")
	default:
	}
	// StopDaemon without force must also refuse and NOT fall back to SIGTERM.
	info := list[0]
	if err := StopDaemon(info, false, time.Second); !errors.Is(err, ErrUnsavedChanges) {
		t.Fatalf("expected StopDaemon(force=false) to return ErrUnsavedChanges, got %v", err)
	}
	if _, err := Ping(sockPath, time.Second); err != nil {
		t.Fatalf("daemon must stay reachable after refused StopDaemon: %v", err)
	}

	// Explicit force shutdown succeeds.
	if err := RequestShutdown(sockPath, true, time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-srv.ShutdownCh():
	case <-time.After(time.Second):
		t.Fatal("expected ShutdownCh to close after forced RequestShutdown")
	}
}

func TestTrailingSpacePathsPreserved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows Win32 paths strip trailing spaces from filenames")
	}
	base := CanonicalPath(t.TempDir())
	plain := filepath.Join(base, "trailing.txt")
	spaced := filepath.Join(base, "trailing.txt ")
	spacedDir := filepath.Join(base, "folder ")
	if err := os.WriteFile(plain, []byte("plain\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spaced, []byte("spaced\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(spacedDir, 0755); err != nil {
		t.Fatal(err)
	}

	if got := CanonicalPath(spaced); got != spaced {
		t.Fatalf("CanonicalPath stripped trailing space: got %q want %q", got, spaced)
	}
	dir, file, err := ResolveTarget(spaced)
	if err != nil {
		t.Fatal(err)
	}
	if dir != base || file != spaced {
		t.Fatalf("ResolveTarget(%q) = (%q, %q), want (%q, %q)", spaced, dir, file, base, spaced)
	}
	dir2, file2, err := ResolveTarget(plain)
	if err != nil {
		t.Fatal(err)
	}
	if dir2 != base || file2 != plain {
		t.Fatalf("ResolveTarget(%q) = (%q, %q), want (%q, %q)", plain, dir2, file2, base, plain)
	}
	sDir, sFile, err := ResolveTarget(spacedDir)
	if err != nil {
		t.Fatal(err)
	}
	if sDir != spacedDir || sFile != "" {
		t.Fatalf("ResolveTarget(%q) = (%q, %q), want (%q, \"\")", spacedDir, sDir, sFile, spacedDir)
	}
	if !IsPathWithin(base, spacedDir) {
		t.Fatalf("expected %q within %q", spacedDir, base)
	}
}

func TestServerInitialAttachWatchdog(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	dir := shortTestDir(t)
	srv, err := NewServer("wd000001", filepath.Join(dir, "wd000001.sock"), filepath.Join(dir, "wd000001.json"), filepath.Join(dir, "cfg.json"), "test", dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.Start(80 * time.Millisecond)
	defer srv.Close()

	select {
	case <-srv.ShutdownCh():
	case <-time.After(time.Second):
		t.Fatal("expected watchdog to trigger shutdown when no client ever attaches")
	}
}

func TestLegacyDaemonWithoutSafeShutdownRefusedUnlessForced(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	dir := shortTestDir(t)
	root := CanonicalPath(t.TempDir())
	sockPath := filepath.Join(dir, "old00001.sock")
	metaPath := filepath.Join(dir, "old00001.json")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := WriteMetadata(metaPath, Metadata{
		ProtocolVersion: ProtocolVersion,
		ID:              "old00001",
		PID:             os.Getpid(),
		Root:            root,
		SocketPath:      sockPath,
		StartedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	var dirtyDocs atomic.Int32
	dirtyDocs.Store(1)
	var shutdownCalls atomic.Int32
	var forcedShutdowns atomic.Int32

	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				typ, payload, rerr := ReadFrame(c)
				if rerr != nil || typ != FrameHello {
					return
				}
				var req HelloRequest
				if err := DecodeJSONFrame(payload, &req); err != nil {
					return
				}
				// Legacy f64c829 server: ProtocolVersion=1, omits SafeShutdown (false).
				resp := WelcomeResponse{
					OK:              true,
					ProtocolVersion: ProtocolVersion,
					ID:              "old00001",
					PID:             os.Getpid(),
					Root:            root,
					DirtyDocs:       int(dirtyDocs.Load()),
					OpenDocs:        1,
					StartedAt:       time.Now().UTC(),
				}
				if req.Mode == ModeShutdown {
					shutdownCalls.Add(1)
					if req.Force {
						forcedShutdowns.Add(1)
					}
				}
				_ = WriteJSONFrame(c, FrameWelcome, resp)
			}(conn)
		}
	}()

	list, err := ListInDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].SafeShutdown || list[0].DirtyDocs != 1 {
		t.Fatalf("unexpected legacy daemon info: %+v", list)
	}
	// Normal attach lookup must still match legacy ProtocolVersion=1 daemon so users can reattach and save drafts.
	if match, ok := FindBestMatch(list, root); !ok || match.ID != "old00001" {
		t.Fatalf("expected FindBestMatch to preserve reattach path for legacy daemon, got %+v ok=%v", match, ok)
	}

	// Non-force shutdown MUST refuse via Ping capability check without sending ModeShutdown or SIGTERM.
	if err := RequestShutdown(sockPath, false, time.Second); !errors.Is(err, ErrUnsavedChanges) {
		t.Fatalf("expected ErrUnsavedChanges for dirty legacy daemon, got %v", err)
	}
	if err := StopDaemon(list[0], false, time.Second); !errors.Is(err, ErrUnsavedChanges) {
		t.Fatalf("expected StopDaemon(force=false) to refuse dirty legacy daemon, got %v", err)
	}
	if shutdownCalls.Load() != 0 {
		t.Fatalf("must not send ModeShutdown to legacy daemon without force, got %d calls", shutdownCalls.Load())
	}

	// Even when Ping reports 0 dirty docs, legacy daemon lacks atomic unsaved check -> refuse non-force stop.
	dirtyDocs.Store(0)
	if err := RequestShutdown(sockPath, false, time.Second); !errors.Is(err, ErrShutdownRefused) {
		t.Fatalf("expected ErrShutdownRefused for clean legacy daemon lacking safeShutdown, got %v", err)
	}
	if shutdownCalls.Load() != 0 {
		t.Fatalf("must not send ModeShutdown to legacy daemon without force, got %d calls", shutdownCalls.Load())
	}

	// Explicit --force sends ModeShutdown{Force: true} and succeeds.
	if err := RequestShutdown(sockPath, true, time.Second); err != nil {
		t.Fatalf("expected forced shutdown of legacy daemon to succeed, got %v", err)
	}
	if forcedShutdowns.Load() != 1 {
		t.Fatalf("expected 1 forced shutdown call, got %d", forcedShutdowns.Load())
	}
}

func TestServerShutdownTimeoutAndInProgressCodes(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	dir := shortTestDir(t)
	sockPath := filepath.Join(dir, "code0001.sock")
	metaPath := filepath.Join(dir, "code0001.json")
	srv, err := NewServer("code0001", sockPath, metaPath, filepath.Join(dir, "cfg.json"), "test", dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.Start(5 * time.Second)
	defer srv.Close()

	// 1. Pre-commit timeout maps to ErrShutdownTimeout and leaves daemon running (no SIGTERM fallback).
	srv.SetShutdownHandler(func(bool, time.Duration) error {
		return &ShutdownTimeoutError{}
	})
	if err := RequestShutdown(sockPath, false, time.Second); !errors.Is(err, ErrShutdownTimeout) {
		t.Fatalf("expected ErrShutdownTimeout, got %v", err)
	}
	if errors.Is(err, ErrShutdownInProgress) || errors.Is(err, ErrUnsavedChanges) {
		t.Fatalf("timeout error must stay distinct from in-progress and unsaved errors")
	}
	list, err := ListInDir(dir)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected daemon still listed after timeout, list=%+v err=%v", list, err)
	}
	if err := StopDaemon(list[0], false, time.Second); !errors.Is(err, ErrShutdownTimeout) {
		t.Fatalf("expected StopDaemon(force=false) to return ErrShutdownTimeout without SIGTERM, got %v", err)
	}
	select {
	case <-srv.ShutdownCh():
		t.Fatal("daemon must remain alive after pre-commit timeout")
	default:
	}

	// 2. In-progress shutdown maps to ErrShutdownInProgress, distinct from refusal and timeout.
	srv.SetShutdownHandler(func(bool, time.Duration) error {
		return &ShutdownInProgressError{}
	})
	err = RequestShutdown(sockPath, false, time.Second)
	if !errors.Is(err, ErrShutdownInProgress) {
		t.Fatalf("expected ErrShutdownInProgress, got %v", err)
	}
	if errors.Is(err, ErrShutdownRefused) || errors.Is(err, ErrUnsavedChanges) || errors.Is(err, ErrShutdownTimeout) {
		t.Fatalf("in-progress error must stay distinct from refusal and timeout: %v", err)
	}
}

func TestInitRemoteScreenInputFloodDoesNotDeadlock(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TCELL_NEGOTIATE", "disable")
	t.Setenv("TCELL_KEYBOARD_PROTOCOL", "legacy")

	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()
	defer clientConn.Close()

	// Drain client side output so Init/EnableMouse/Fini writes succeed while we
	// blast a large stdin burst (>256 events) before anyone reads EventQ().
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		for {
			if _, _, err := ReadFrame(clientConn); err != nil {
				return
			}
		}
	}()

	rt := NewRemoteTty(serverConn, tty.WindowSize{Width: 80, Height: 24})
	floodStop := make(chan struct{})
	floodDone := make(chan struct{})
	go func() {
		defer close(floodDone)
		chunk := bytes.Repeat([]byte("a"), 512)
		for range 16 {
			select {
			case <-floodStop:
				return
			default:
			}
			if err := WriteFrame(clientConn, FrameStdin, chunk); err != nil {
				return
			}
		}
	}()

	done := make(chan error, 1)
	go func() {
		screen, _, err := InitRemoteScreen(rt, map[string]string{
			"TERM":                    "xterm-256color",
			"TCELL_NEGOTIATE":         "disable",
			"TCELL_KEYBOARD_PROTOCOL": "legacy",
		})
		if err != nil {
			done <- err
			return
		}
		// Give the stdin burst time to arrive before EnableMouse/Fini without reading EventQ.
		time.Sleep(50 * time.Millisecond)
		screen.EnableMouse(tcell.MouseMotionEvents, tcell.MouseButtonEvents, tcell.MouseDragEvents)
		screen.EnablePaste()
		screen.Fini()
		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("InitRemoteScreen failed under input flood: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("InitRemoteScreen/EnableMouse/Fini deadlocked under stdin flood")
	}
	close(floodStop)
	_ = clientConn.Close()
	<-floodDone
	<-drainDone
}

func TestReloadConfigBroadcastScopesByConfigAndExcludesSender(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	dir, err := os.MkdirTemp("/tmp", "sb-reload-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	cfgA := filepath.Join(t.TempDir(), "config-a.json")
	cfgB := filepath.Join(t.TempDir(), "config-b.json")
	rootA1 := t.TempDir()
	rootA2 := t.TempDir()
	rootB := t.TempDir()

	srvA1, err := NewServer("sender01", filepath.Join(dir, "sender01.sock"), filepath.Join(dir, "sender01.json"), cfgA, "test", rootA1)
	if err != nil {
		t.Fatal(err)
	}
	srvA1.Start(5 * time.Second)
	defer srvA1.Close()

	srvA2, err := NewServer("siblin01", filepath.Join(dir, "siblin01.sock"), filepath.Join(dir, "siblin01.json"), cfgA, "test", rootA2)
	if err != nil {
		t.Fatal(err)
	}
	srvA2.Start(5 * time.Second)
	defer srvA2.Close()

	srvB, err := NewServer("otherc01", filepath.Join(dir, "otherc01.sock"), filepath.Join(dir, "otherc01.json"), cfgB, "test", rootB)
	if err != nil {
		t.Fatal(err)
	}
	srvB.Start(5 * time.Second)
	defer srvB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	NotifyConfigChangedInDir(ctx, dir, cfgA, "sender01")

	select {
	case <-srvA2.ReloadCh():
	case <-time.After(time.Second):
		t.Fatal("sibling daemon sharing config A did not receive reload signal")
	}
	select {
	case <-srvA1.ReloadCh():
		t.Fatal("sender daemon should have been excluded from reload broadcast")
	default:
	}
	select {
	case <-srvB.ReloadCh():
		t.Fatal("daemon using different config B should not receive config A reload")
	default:
	}

	// Reload requests are rejected once a daemon begins shutting down.
	srvA2.BeginShutdown()
	if err := RequestReloadConfig(ctx, srvA2.SocketPath(), 300*time.Millisecond); err == nil {
		t.Fatal("expected RequestReloadConfig to fail after BeginShutdown")
	}
}

func TestRequestIdleShutdownRefusesAttachedAndTerminals(t *testing.T) {
	if !Supported() {
		t.Skip("daemon mode unsupported")
	}
	dir, err := os.MkdirTemp("/tmp", "sb-idle-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	root := t.TempDir()
	srv, err := NewServer("idle0001", filepath.Join(dir, "idle0001.sock"), filepath.Join(dir, "idle0001.json"), cfgPath, "0.5.5", root)
	if err != nil {
		t.Fatal(err)
	}
	srv.Start(10 * time.Second)
	defer srv.Close()

	// 1. Refuse when attached (even with 0 dirty docs and 0 terminals).
	srv.UpdateState(StateSnapshot{Root: root, Attached: true, OpenDocs: 1, DirtyDocs: 0, Terminals: 0})
	if err := RequestIdleShutdown(srv.SocketPath(), time.Second); !errors.Is(err, ErrShutdownRefused) {
		t.Fatalf("expected ErrShutdownRefused while attached, got %v", err)
	}
	select {
	case <-srv.ShutdownCh():
		t.Fatal("daemon should remain alive while attached")
	default:
	}

	// 2. Refuse when detached but running a terminal.
	srv.UpdateState(StateSnapshot{Root: root, Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 1})
	if err := RequestIdleShutdown(srv.SocketPath(), time.Second); !errors.Is(err, ErrShutdownRefused) {
		t.Fatalf("expected ErrShutdownRefused with running terminal, got %v", err)
	}
	select {
	case <-srv.ShutdownCh():
		t.Fatal("daemon should remain alive while terminal is running")
	default:
	}

	// 2b. Refuse when detached but holding active forwarded ports.
	srv.UpdateState(StateSnapshot{Root: root, Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 0, ForwardedPorts: 2})
	if err := RequestIdleShutdown(srv.SocketPath(), time.Second); !errors.Is(err, ErrShutdownRefused) {
		t.Fatalf("expected ErrShutdownRefused with active forwarded ports, got %v", err)
	}
	select {
	case <-srv.ShutdownCh():
		t.Fatal("daemon should remain alive while forwarded ports are active")
	default:
	}

	// 3. Server-side handler atomically refuses idleOnly even if cached state looked idle.
	srv.UpdateState(StateSnapshot{Root: root, Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 0})
	srv.SetShutdownHandlerWithOptions(func(force, idleOnly bool, _ time.Duration) error {
		if !force && idleOnly {
			return &ShutdownRefusedError{Message: "client attached concurrently"}
		}
		return nil
	})
	if err := RequestIdleShutdown(srv.SocketPath(), time.Second); !errors.Is(err, ErrShutdownRefused) {
		t.Fatalf("expected atomic ErrShutdownRefused from handler, got %v", err)
	}

	// 4. Succeeds when truly idle.
	srv.SetShutdownHandlerWithOptions(func(force, idleOnly bool, _ time.Duration) error {
		return nil
	})
	if err := RequestIdleShutdown(srv.SocketPath(), time.Second); err != nil {
		t.Fatalf("expected RequestIdleShutdown to succeed when idle, got %v", err)
	}
	select {
	case <-srv.ShutdownCh():
	case <-time.After(time.Second):
		t.Fatal("daemon did not shut down after idle shutdown accepted")
	}
}

func TestLegacyDaemonWithoutIdleShutdownRefusedForIdleStop(t *testing.T) {
	if !Supported() {
		t.Skip("daemon mode unsupported")
	}
	dir, err := os.MkdirTemp("/tmp", "sb-legacy-idle-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	root := t.TempDir()
	sockPath := filepath.Join(dir, "oldidle1.sock")
	metaPath := filepath.Join(dir, "oldidle1.json")
	if err := WriteMetadata(metaPath, Metadata{
		ProtocolVersion: ProtocolVersion,
		ID:              "oldidle1",
		PID:             os.Getpid(),
		Root:            root,
		SocketPath:      sockPath,
		Version:         "0.5.5",
		StartedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var shutdownCalls atomic.Int32
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				typ, payload, rerr := ReadFrame(c)
				if rerr != nil || typ != FrameHello {
					return
				}
				var req HelloRequest
				if err := DecodeJSONFrame(payload, &req); err != nil {
					return
				}
				// Legacy v0.5.5 daemon: advertises SafeShutdown=true, omits IdleShutdown (false).
				resp := WelcomeResponse{
					OK:              true,
					ProtocolVersion: ProtocolVersion,
					ID:              "oldidle1",
					PID:             os.Getpid(),
					Root:            root,
					Attached:        false,
					OpenDocs:        1,
					DirtyDocs:       0,
					Terminals:       0,
					SafeShutdown:    true,
					IdleShutdown:    false,
					StartedAt:       time.Now().UTC(),
				}
				if req.Mode == ModeShutdown {
					shutdownCalls.Add(1)
				}
				_ = WriteJSONFrame(c, FrameWelcome, resp)
			}(conn)
		}
	}()

	list, err := ListInDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].SafeShutdown || list[0].IdleShutdown {
		t.Fatalf("unexpected legacy daemon capabilities: %+v", list)
	}

	// Idle-only shutdown MUST refuse without sending ModeShutdown RPC.
	if err := RequestIdleShutdown(sockPath, time.Second); !errors.Is(err, ErrShutdownRefused) {
		t.Fatalf("expected ErrShutdownRefused for legacy daemon lacking IdleShutdown, got %v", err)
	}
	if err := StopIdleDaemon(list[0], time.Second); !errors.Is(err, ErrShutdownRefused) {
		t.Fatalf("expected StopIdleDaemon to refuse legacy daemon lacking IdleShutdown, got %v", err)
	}
	if shutdownCalls.Load() != 0 {
		t.Fatalf("must not send ModeShutdown to legacy daemon lacking IdleShutdown, got %d calls", shutdownCalls.Load())
	}

	// Manual non-force shutdown path (e.g. --kill-daemon) remains available.
	if err := RequestShutdown(sockPath, false, time.Second); err != nil {
		t.Fatalf("expected manual RequestShutdown to still succeed on SafeShutdown daemon: %v", err)
	}
	if shutdownCalls.Load() != 1 {
		t.Fatalf("expected 1 manual ModeShutdown call, got %d", shutdownCalls.Load())
	}
}

func TestCollectClientEnvForwardsSSHClientAndExcludesMultiplexerVars(t *testing.T) {
	t.Setenv("SSH_CLIENT", "10.0.0.1 54321 22")
	t.Setenv("TMUX", "/tmp/tmux-1000/default,123,0")
	t.Setenv("STY", "12345.pts-0.host")

	env := CollectClientEnv()
	if env["SSH_CLIENT"] != "10.0.0.1 54321 22" {
		t.Fatalf("SSH_CLIENT = %q, want forwarded value", env["SSH_CLIENT"])
	}
	if _, ok := env["TMUX"]; ok {
		t.Fatalf("TMUX must not be forwarded into daemon process env, got %q", env["TMUX"])
	}
	if _, ok := env["STY"]; ok {
		t.Fatalf("STY must not be forwarded into daemon process env, got %q", env["STY"])
	}
}

func TestADEMetadataOmitEmptyAndStatePropagation(t *testing.T) {
	// Zero/empty ADE fields must be omitted on the wire for backward compatibility.
	helloBytes, err := json.Marshal(HelloRequest{ProtocolVersion: ProtocolVersion, Mode: ModeAttach})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(helloBytes), "workspaceMode") {
		t.Fatalf("HelloRequest should omit empty workspaceMode: %s", string(helloBytes))
	}
	welcomeBytes, err := json.Marshal(WelcomeResponse{OK: true, ProtocolVersion: ProtocolVersion})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"workspaceMode", "activeLanes", "runningLanes"} {
		if strings.Contains(string(welcomeBytes), field) {
			t.Fatalf("WelcomeResponse should omit empty/zero %s: %s", field, string(welcomeBytes))
		}
	}
	metaBytes, err := json.Marshal(Metadata{ProtocolVersion: ProtocolVersion, ID: "a1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"workspaceMode", "activeLanes", "runningLanes"} {
		if strings.Contains(string(metaBytes), field) {
			t.Fatalf("Metadata should omit empty/zero %s: %s", field, string(metaBytes))
		}
	}

	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	dir := shortTestDir(t)
	root := CanonicalPath(t.TempDir())
	sockPath := filepath.Join(dir, "ade00001.sock")
	metaPath := filepath.Join(dir, "ade00001.json")
	srv, err := NewServer("ade00001", sockPath, metaPath, filepath.Join(root, "config.json"), "test", root)
	if err != nil {
		t.Fatal(err)
	}
	srv.Start(5 * time.Second)
	defer srv.Close()

	srv.UpdateState(StateSnapshot{
		Root:          root,
		WorkspaceMode: " ADE ",
		ActiveLanes:   4,
		RunningLanes:  2,
	})

	resp, err := Ping(sockPath, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if resp.WorkspaceMode != "ade" || resp.ActiveLanes != 4 || resp.RunningLanes != 2 {
		t.Fatalf("unexpected Ping ADE state: %+v", resp)
	}

	meta, err := ReadMetadata(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if meta.WorkspaceMode != "ade" || meta.ActiveLanes != 4 || meta.RunningLanes != 2 {
		t.Fatalf("unexpected on-disk Metadata ADE state: %+v", meta)
	}

	list, err := ListInDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].WorkspaceMode != "ade" || list[0].ActiveLanes != 4 || list[0].RunningLanes != 2 {
		t.Fatalf("unexpected ListInDir ADE info: %+v", list)
	}

	// Negative lane counts must be clamped to 0 and omitted from serialized metadata.
	srv.UpdateState(StateSnapshot{
		Root:          root,
		WorkspaceMode: "ade",
		ActiveLanes:   -3,
		RunningLanes:  -1,
	})
	resp, err = Ping(sockPath, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ActiveLanes != 0 || resp.RunningLanes != 0 {
		t.Fatalf("expected negative lane counts clamped to 0 in Ping, got %+v", resp)
	}
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"activeLanes", "runningLanes"} {
		if strings.Contains(string(rawMeta), field) {
			t.Fatalf("clamped zero %s should be omitted from metadata JSON: %s", field, string(rawMeta))
		}
	}
}

func TestAttachWithOptionsForwardsWorkspaceMode(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TCELL_NEGOTIATE", "disable")
	t.Setenv("TCELL_KEYBOARD_PROTOCOL", "legacy")

	dir := shortTestDir(t)
	root := CanonicalPath(t.TempDir())
	sockPath := filepath.Join(dir, "att00001.sock")
	metaPath := filepath.Join(dir, "att00001.json")
	srv, err := NewServer("att00001", sockPath, metaPath, filepath.Join(root, "config.json"), "test", root)
	if err != nil {
		t.Fatal(err)
	}
	srv.Start(5 * time.Second)
	defer srv.Close()

	cases := []struct {
		name      string
		useLegacy bool
		sendMode  string
		wantMode  string
	}{
		{name: "ade", sendMode: "ade", wantMode: "ade"},
		{name: "ide_normalized", sendMode: " IDE ", wantMode: "ide"},
		{name: "invalid_ignored", sendMode: "bogus", wantMode: ""},
		{name: "legacy_attach", useLegacy: true, wantMode: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			localTty := newFakeLocalTty(80, 24)
			done := make(chan error, 1)
			go func() {
				var aerr error
				if tc.useLegacy {
					_, aerr = Attach(sockPath, root, "", localTty)
				} else {
					_, aerr = AttachWithOptions(sockPath, root, "", localTty, AttachOptions{WorkspaceMode: tc.sendMode})
				}
				done <- aerr
			}()

			var ac AttachConnection
			select {
			case ac = <-srv.AttachCh():
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for server attach")
			}
			if ac.WorkspaceMode != tc.wantMode {
				t.Fatalf("AttachConnection.WorkspaceMode = %q, want %q", ac.WorkspaceMode, tc.wantMode)
			}
			ac.RemoteTTY.SetDetachNotice(DetachBackground, "detached", 0)
			ac.Screen.Fini()

			select {
			case aerr := <-done:
				if aerr != nil {
					t.Fatalf("attach returned error: %v", aerr)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for client attach exit")
			}
		})
	}
}

func TestIdleShutdownProtectsRunningLanes(t *testing.T) {
	if !Supported() {
		t.Skip("daemon unsupported on this platform")
	}
	dir := shortTestDir(t)
	root := CanonicalPath(t.TempDir())
	sockPath := filepath.Join(dir, "lane0001.sock")
	metaPath := filepath.Join(dir, "lane0001.json")
	srv, err := NewServer("lane0001", sockPath, metaPath, filepath.Join(root, "config.json"), "test", root)
	if err != nil {
		t.Fatal(err)
	}
	srv.Start(10 * time.Second)
	defer srv.Close()

	// 1. Refuse idle shutdown when detached with running ADE lanes.
	srv.UpdateState(StateSnapshot{
		Root:          root,
		Attached:      false,
		WorkspaceMode: "ade",
		ActiveLanes:   3,
		RunningLanes:  2,
	})
	if err := RequestIdleShutdown(sockPath, time.Second); !errors.Is(err, ErrShutdownRefused) {
		t.Fatalf("expected ErrShutdownRefused with RunningLanes=2, got %v", err)
	} else if !strings.Contains(err.Error(), "2 running ADE lane(s)") {
		t.Fatalf("unexpected refusal message: %v", err)
	}

	list, err := ListInDir(dir)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected daemon still listed, list=%+v err=%v", list, err)
	}
	if err := StopIdleDaemon(list[0], time.Second); !errors.Is(err, ErrShutdownRefused) {
		t.Fatalf("expected StopIdleDaemon to refuse RunningLanes=2, got %v", err)
	}

	// 2. Direct server-side ModeShutdown{IdleOnly: true} (without client Ping precheck)
	// must also refuse when RunningLanes > 0.
	conn, err := net.DialTimeout("unix", sockPath, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if err := WriteJSONFrame(conn, FrameHello, HelloRequest{
		ProtocolVersion: ProtocolVersion,
		Mode:            ModeShutdown,
		IdleOnly:        true,
	}); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	typ, payload, err := ReadFrame(conn)
	_ = conn.Close()
	if err != nil || typ != FrameWelcome {
		t.Fatalf("unexpected direct shutdown reply: typ=%d err=%v", typ, err)
	}
	var resp WelcomeResponse
	if err := DecodeJSONFrame(payload, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.OK || resp.Code != CodeShutdownRefused || !strings.Contains(resp.Error, "2 running ADE lane(s)") {
		t.Fatalf("expected server-side CodeShutdownRefused for RunningLanes=2, got %+v", resp)
	}
	select {
	case <-srv.ShutdownCh():
		t.Fatal("daemon must remain alive while RunningLanes > 0")
	default:
	}

	// 3. Once RunningLanes drops to 0 (even if idle lanes remain open), idle shutdown succeeds.
	srv.UpdateState(StateSnapshot{
		Root:          root,
		Attached:      false,
		WorkspaceMode: "ade",
		ActiveLanes:   3,
		RunningLanes:  0,
	})
	if err := RequestIdleShutdown(sockPath, time.Second); err != nil {
		t.Fatalf("expected RequestIdleShutdown to succeed when RunningLanes=0, got %v", err)
	}
	select {
	case <-srv.ShutdownCh():
	case <-time.After(time.Second):
		t.Fatal("daemon did not shut down after RunningLanes dropped to 0")
	}
}
