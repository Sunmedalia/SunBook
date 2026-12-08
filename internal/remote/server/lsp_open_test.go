//go:build unix

package server

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
)

type pipeRWC struct {
	io.ReadCloser
	io.WriteCloser
}

func (p pipeRWC) Close() error {
	_ = p.WriteCloser.Close()
	return p.ReadCloser.Close()
}

func readPIDFile(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			s := strings.TrimSpace(string(raw))
			if pid, err := strconv.Atoi(s); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pid file %s", path)
	return 0
}

func waitProcessDead(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("remote LSP process pid=%d remained alive after %v", pid, timeout)
}

func TestOpenLSPRejectsPluginRelativeCommand(t *testing.T) {
	sess := &clientSession{}
	_, err := sess.openLSP(protocol.LSPOpenParams{
		StreamID: 1,
		Root:     t.TempDir(),
		Server: config.Server{
			Command: "./bundled-lsp",
		},
	})
	if err == nil {
		t.Fatal("expected openLSP to reject relative ./ command")
	}
	if !strings.Contains(err.Error(), "Remote-SSH") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRemoteLSPProcessBoundToStreamCloseBeforeOpenReply(t *testing.T) {
	root := t.TempDir()
	pidFile := filepath.Join(root, "child.pid")

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	clientMux := mux.NewClient(pipeRWC{s2cR, c2sW})
	serverMux := mux.NewServer(pipeRWC{c2sR, s2cW})
	defer clientMux.Close()
	defer serverMux.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srv := &Server{ctx: ctx, cancel: cancel}
	sess := newClientSession(srv, serverMux)
	sess.authed.Store(true)
	defer sess.close()

	holdReply := make(chan struct{})
	defer close(holdReply)

	serverConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.AsyncHandler(jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		res, err := sess.dispatch(ctx, req)
		if req.Method == protocol.MethodLSPOpen && err == nil {
			// Hold the lsp.open reply after cmd.Start() has already launched the process.
			select {
			case <-holdReply:
			case <-ctx.Done():
			}
		}
		return res, err
	})))
	defer serverConn.Close()

	clientConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(clientMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(context.Context, *jsonrpc2.Conn, *jsonrpc2.Request) (any, error) {
		return nil, nil
	}))
	defer clientConn.Close()

	st, err := clientMux.OpenStream()
	if err != nil {
		t.Fatal(err)
	}

	openCtx, openCancel := context.WithCancel(ctx)
	openErrCh := make(chan error, 1)
	go func() {
		var res protocol.LSPOpenResult
		openErrCh <- clientConn.Call(openCtx, protocol.MethodLSPOpen, protocol.LSPOpenParams{
			StreamID: st.ID(),
			Root:     root,
			Server: config.Server{
				Command: "/bin/sh",
				Args:    []string{"-c", `echo $$ > "$1"; exec sleep 30`, "_", pidFile},
			},
		}, &res)
	}()

	pid := readPIDFile(t, pidFile, 3*time.Second)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("expected child pid=%d alive before cancel: %v", pid, err)
	}

	// Cancel RPC wait and close ONLY the client stream (no lsp.close RPC) while
	// lsp.open reply is still held. The remote process ignores stdin EOF, yet must
	// still be terminated promptly because its lifecycle is bound to the stream.
	openCancel()
	if err := <-openErrCh; err == nil {
		t.Fatal("expected canceled lsp.open call to return error")
	}
	_ = st.Close()

	waitProcessDead(t, pid, time.Second)
}

func TestRemoteLSPCloseByStreamIDBeforeOpenReplyAndTombstone(t *testing.T) {
	root := t.TempDir()
	pidFile := filepath.Join(root, "child.pid")
	markerFile := filepath.Join(root, "should-not-run")

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	clientMux := mux.NewClient(pipeRWC{s2cR, c2sW})
	serverMux := mux.NewServer(pipeRWC{c2sR, s2cW})
	defer clientMux.Close()
	defer serverMux.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srv := &Server{ctx: ctx, cancel: cancel}
	sess := newClientSession(srv, serverMux)
	sess.authed.Store(true)
	defer sess.close()

	holdReply := make(chan struct{})
	defer close(holdReply)

	serverConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.AsyncHandler(jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		res, err := sess.dispatch(ctx, req)
		if req.Method == protocol.MethodLSPOpen && err == nil {
			var p protocol.LSPOpenParams
			if req.Params != nil {
				_ = json.Unmarshal(*req.Params, &p)
			}
			if p.StreamID == 1 {
				select {
				case <-holdReply:
				case <-ctx.Done():
				}
			}
		}
		return res, err
	})))
	defer serverConn.Close()

	clientConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(clientMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(context.Context, *jsonrpc2.Conn, *jsonrpc2.Request) (any, error) {
		return nil, nil
	}))
	defer clientConn.Close()

	// Part 1: lsp.close{StreamID} while lsp.open reply is held must synchronously
	// terminate and reap the child before lsp.close returns.
	st, err := clientMux.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	openCtx, openCancel := context.WithCancel(ctx)
	openErrCh := make(chan error, 1)
	go func() {
		var res protocol.LSPOpenResult
		openErrCh <- clientConn.Call(openCtx, protocol.MethodLSPOpen, protocol.LSPOpenParams{
			StreamID: st.ID(),
			Root:     root,
			Server: config.Server{
				Command: "/bin/sh",
				Args:    []string{"-c", `echo $$ > "$1"; exec sleep 30`, "_", pidFile},
			},
		}, &res)
	}()

	pid := readPIDFile(t, pidFile, 3*time.Second)
	openCancel()
	<-openErrCh
	_ = st.Close()

	var closed protocol.BoolResult
	if err := clientConn.Call(ctx, protocol.MethodLSPClose, protocol.LSPCloseParams{StreamID: st.ID()}, &closed); err != nil {
		t.Fatalf("lsp.close by StreamID failed: %v", err)
	}
	// Process must ALREADY be gone by the time lsp.close returns.
	if err := syscall.Kill(pid, 0); err == nil {
		waitProcessDead(t, pid, time.Second)
		t.Fatalf("expected pid=%d to already be dead before lsp.close returned", pid)
	}

	// Part 2: Tombstone when lsp.close{StreamID} arrives before lsp.open{StreamID}.
	const earlyStreamID uint32 = 99
	if err := clientConn.Call(ctx, protocol.MethodLSPClose, protocol.LSPCloseParams{StreamID: earlyStreamID}, &closed); err != nil {
		t.Fatalf("early lsp.close failed: %v", err)
	}
	var openRes protocol.LSPOpenResult
	err = clientConn.Call(ctx, protocol.MethodLSPOpen, protocol.LSPOpenParams{
		StreamID: earlyStreamID,
		Root:     root,
		Server: config.Server{
			Command: "/bin/sh",
			Args:    []string{"-c", `touch "$1"`, "_", markerFile},
		},
	}, &openRes)
	if err == nil {
		t.Fatal("expected tombstoned lsp.open to fail with cancellation")
	}
	if _, statErr := os.Stat(markerFile); !os.IsNotExist(statErr) {
		t.Fatalf("tombstoned lsp.open should never have executed command; marker stat=%v", statErr)
	}
}

func TestRemoteLSPWorkerHelper(t *testing.T) {
	if os.Getenv("SUNBOOK_TEST_IGNORE_SIGTERM_WORKER") != "1" {
		return
	}
	signal.Ignore(syscall.SIGTERM)
	pidFile := os.Getenv("SUNBOOK_WORKER_PID_FILE")
	armFile := os.Getenv("SUNBOOK_WORKER_ARM_FILE")
	outFile := os.Getenv("SUNBOOK_WORKER_OUT_FILE")
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0644)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(armFile); err == nil {
			_ = os.WriteFile(outFile, []byte("worker-still-alive"), 0644)
		}
		time.Sleep(20 * time.Millisecond)
	}
	os.Exit(0)
}

func TestRemoteLSPCloseKillsWorkerIgnoringSIGTERMInProcessGroup(t *testing.T) {
	root := t.TempDir()
	leaderPIDFile := filepath.Join(root, "leader.pid")
	workerPIDFile := filepath.Join(root, "worker.pid")
	armFile := filepath.Join(root, "after-close.arm")
	outFile := filepath.Join(root, "after-close.out")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	clientMux := mux.NewClient(pipeRWC{s2cR, c2sW})
	serverMux := mux.NewServer(pipeRWC{c2sR, s2cW})
	defer clientMux.Close()
	defer serverMux.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv := &Server{ctx: ctx, cancel: cancel}
	sess := newClientSession(srv, serverMux)
	sess.authed.Store(true)
	defer sess.close()

	serverConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.AsyncHandler(sess))
	defer serverConn.Close()

	clientConn := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(clientMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(context.Context, *jsonrpc2.Conn, *jsonrpc2.Request) (any, error) {
		return nil, nil
	}))
	defer clientConn.Close()

	st, err := clientMux.OpenStream()
	if err != nil {
		t.Fatal(err)
	}

	// Leader spawns a worker in the same process group that closes inherited stdio
	// and ignores SIGTERM, then leader sleeps so SIGTERM exits leader immediately.
	launcher := filepath.Join(root, "launch-with-worker.sh")
	script := `#!/bin/sh
SUNBOOK_TEST_IGNORE_SIGTERM_WORKER=1 \
SUNBOOK_WORKER_PID_FILE="$2" \
SUNBOOK_WORKER_ARM_FILE="$3" \
SUNBOOK_WORKER_OUT_FILE="$4" \
"$5" -test.run='^TestRemoteLSPWorkerHelper$' </dev/null >/dev/null 2>&1 &
echo $$ > "$1"
exec sleep 30
`
	if err := os.WriteFile(launcher, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	var openRes protocol.LSPOpenResult
	if err := clientConn.Call(ctx, protocol.MethodLSPOpen, protocol.LSPOpenParams{
		StreamID: st.ID(),
		Root:     root,
		Server: config.Server{
			Command: launcher,
			Args:    []string{leaderPIDFile, workerPIDFile, armFile, outFile, exe},
		},
	}, &openRes); err != nil {
		t.Fatalf("lsp.open failed: %v", err)
	}

	leaderPID := readPIDFile(t, leaderPIDFile, 3*time.Second)
	workerPID := readPIDFile(t, workerPIDFile, 3*time.Second)
	if pgid, err := syscall.Getpgid(workerPID); err != nil || pgid != leaderPID {
		t.Fatalf("expected worker pid=%d in leader pgid=%d, got pgid=%d err=%v", workerPID, leaderPID, pgid, err)
	}

	// Close client stream and call lsp.close by StreamID. Leader dies immediately on
	// SIGTERM and closes stdout, while worker ignores SIGTERM and closed stdio.
	// stop() must detect the process group is still alive, escalate to SIGKILL, and
	// finish reaping the worker before lsp.close returns.
	_ = st.Close()
	var closed protocol.BoolResult
	if err := clientConn.Call(ctx, protocol.MethodLSPClose, protocol.LSPCloseParams{StreamID: st.ID()}, &closed); err != nil {
		t.Fatalf("lsp.close by StreamID failed: %v", err)
	}

	// Arm post-close write check immediately after lsp.close returns.
	if err := os.WriteFile(armFile, []byte("armed"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(leaderPID, 0); err == nil {
		_ = syscall.Kill(-leaderPID, syscall.SIGKILL)
		t.Fatalf("leader pid=%d still alive after lsp.close returned", leaderPID)
	}
	if err := syscall.Kill(workerPID, 0); err == nil {
		_ = syscall.Kill(workerPID, syscall.SIGKILL)
		t.Fatalf("SIGTERM-ignoring worker pid=%d still alive after lsp.close returned", workerPID)
	}

	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(outFile); !os.IsNotExist(err) {
		t.Fatal("SIGTERM-ignoring worker wrote to workspace after lsp.close returned")
	}
}
