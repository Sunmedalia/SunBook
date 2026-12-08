package sshclient

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/remote/server"
	"sunbook/internal/workspace"
)

func TestRemoteWatcherEndToEndReconnectAndConnIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	sockDir, err := os.MkdirTemp("/tmp", "sb-rwatch-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.8",
		BuildID:      "0.5.8-rwatch-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	dial := func() net.Conn {
		t.Helper()
		c, err := net.Dial("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	rb, err := NewRemoteBackendFromConn(ctx, dial(), srv.Token(), "0.5.8-rwatch-test", workspace.Target{Host: "devbox", DisplayHost: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	if !rb.SupportsCapability(protocol.CapWatchV1) {
		t.Fatalf("expected CapWatchV1 capability, got %+v", rb.Target().Capabilities)
	}

	wRaw, err := rb.NewWatcher()
	if err != nil || wRaw == nil {
		t.Fatalf("NewWatcher() = (%v, %v)", wRaw, err)
	}
	defer wRaw.Close()
	sw, ok := wRaw.(workspace.SpecWatcher)
	if !ok {
		t.Fatalf("expected RemoteWatcher to implement SpecWatcher")
	}

	var statusMu sync.Mutex
	var lastStatus workspace.WatcherStatus
	healthyCh := make(chan struct{}, 4)
	sw.SetStatusListener(func(st workspace.WatcherStatus) {
		statusMu.Lock()
		lastStatus = st
		statusMu.Unlock()
		if !st.Degraded && st.Watched > 0 {
			select {
			case healthyCh <- struct{}{}:
			default:
			}
		}
	})

	dir := t.TempDir()
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	sw.SyncSpec(workspace.WatchSyncSpec{
		PriorityDirs: []string{dir},
		Dirs:         []string{dir},
	})

	select {
	case <-healthyCh:
	case <-time.After(4 * time.Second):
		statusMu.Lock()
		st := lastStatus
		statusMu.Unlock()
		t.Fatalf("timed out waiting for RemoteWatcher healthy status; last=%+v", st)
	}

	// 1. Live file creation arrives with WatchEntryRegular metadata.
	f1 := filepath.Join(dir, "one.txt")
	if err := os.WriteFile(f1, []byte("v1"), 0644); err != nil {
		t.Fatal(err)
	}
	gotF1 := false
	deadline := time.Now().Add(4 * time.Second)
	for !gotF1 && time.Now().Before(deadline) {
		select {
		case b := <-wRaw.Events():
			for _, ev := range b.Events {
				if ev.Path == f1 && ev.Kind == workspace.WatchEntryRegular {
					gotF1 = true
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !gotF1 {
		t.Fatalf("did not receive WatchEntryRegular event for %s", f1)
	}

	// 2. Replace transport (simulating reconnect): RemoteWatcher must re-sync cached
	// WatchSyncSpec immediately AND emit a synthetic Overflow reconciliation batch.
	if err := rb.attachTransport(ctx, dial(), nil, srv.Token(), "0.5.8-rwatch-test", nil); err != nil {
		t.Fatalf("attachTransport replacement failed: %v", err)
	}

	gotReconnectOverflow := false
	deadline = time.Now().Add(4 * time.Second)
	for !gotReconnectOverflow && time.Now().Before(deadline) {
		select {
		case b := <-wRaw.Events():
			if b.Overflow {
				gotReconnectOverflow = true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !gotReconnectOverflow {
		t.Fatal("expected synthetic Overflow reconciliation batch after transport reconnect")
	}

	// 3. Stale notification from an unrelated/retired *jsonrpc2.Conn must be ignored.
	staleRaw, _ := json.Marshal(protocol.WatchEventsNotification{
		Seq: 999,
		Events: []protocol.WatchWireEvent{
			{Path: filepath.Join(dir, "stale-conn.txt"), Op: workspace.WatchCreate},
		},
	})
	staleParams := json.RawMessage(staleRaw)
	rb.handleWatchEvents(&jsonrpc2.Conn{}, &jsonrpc2.Request{
		Method: protocol.NotifyWatchEvents,
		Params: &staleParams,
	})

	// 4. Subsequent remote file write on replacement transport must still arrive.
	f2 := filepath.Join(dir, "after-reconnect.txt")
	if err := os.WriteFile(f2, []byte("v2"), 0644); err != nil {
		t.Fatal(err)
	}
	gotF2 := false
	deadline = time.Now().Add(4 * time.Second)
	for !gotF2 && time.Now().Before(deadline) {
		select {
		case b := <-wRaw.Events():
			for _, ev := range b.Events {
				if ev.Path == filepath.Join(dir, "stale-conn.txt") {
					t.Fatal("stale notification from retired connection leaked into active watcher")
				}
				if ev.Path == f2 {
					gotF2 = true
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !gotF2 {
		t.Fatalf("did not receive watch event for %s after reconnect", f2)
	}
}

func TestRemoteWatcherLegacyServerCompatibility(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Case A: Legacy v1 server omitting Capabilities in auth.hello -> NewWatcher returns (nil, nil).
	c1, s1 := net.Pipe()
	srvMux1 := mux.NewServer(s1)
	defer srvMux1.Close()
	h1 := jsonrpc2.HandlerWithError(func(_ context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		if req.Method == protocol.MethodAuthHello {
			return protocol.AuthHelloResult{
				ProtocolVersion: protocol.ProtocolVersion,
				ServerVersion:   "0.5.7",
				ServerBuildID:   "0.5.7",
				OS:              "linux",
				Arch:            "amd64",
				Home:            "/home/legacy",
				PID:             100,
			}, nil
		}
		return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown method: " + req.Method}
	})
	_ = jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(srvMux1.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), h1, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))

	rbLegacy, err := NewRemoteBackendFromConn(ctx, c1, "tok", "0.5.8", workspace.Target{Host: "legacy"})
	if err != nil {
		t.Fatalf("legacy auth.hello failed: %v", err)
	}
	defer rbLegacy.Close()

	if w, err := rbLegacy.NewWatcher(); err != nil || w != nil {
		t.Fatalf("expected (nil, nil) watcher on legacy server, got (%v, %v)", w, err)
	}

	// Case B: Defense-in-depth: server advertises CapWatchV1 but returns MethodNotFound on watch.sync.
	c2, s2 := net.Pipe()
	srvMux2 := mux.NewServer(s2)
	defer srvMux2.Close()
	h2 := jsonrpc2.HandlerWithError(func(_ context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		if req.Method == protocol.MethodAuthHello {
			return protocol.AuthHelloResult{
				ProtocolVersion: protocol.ProtocolVersion,
				ServerVersion:   "0.5.8-custom",
				OS:              "linux",
				Arch:            "amd64",
				Home:            "/home/custom",
				PID:             101,
				Capabilities:    []string{protocol.CapWatchV1},
			}, nil
		}
		return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown method: " + req.Method}
	})
	_ = jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(srvMux2.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), h2, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))

	rbBroken, err := NewRemoteBackendFromConn(ctx, c2, "tok", "0.5.8", workspace.Target{Host: "custom"})
	if err != nil {
		t.Fatal(err)
	}
	defer rbBroken.Close()

	w2, err := rbBroken.NewWatcher()
	if err != nil || w2 == nil {
		t.Fatalf("expected watcher instance, got (%v, %v)", w2, err)
	}
	unsupportedCh := make(chan struct{}, 1)
	w2.(workspace.SpecWatcher).SetStatusListener(func(st workspace.WatcherStatus) {
		if st.Unsupported {
			select {
			case unsupportedCh <- struct{}{}:
			default:
			}
		}
	})
	w2.SyncDirs([]string{"/home/custom"})

	select {
	case <-unsupportedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected unsupported status callback on MethodNotFound")
	}
	select {
	case _, ok := <-w2.Events():
		if ok {
			t.Fatal("expected Events channel to close after watch.sync MethodNotFound")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Events channel to close on unsupported fallback")
	}
}

func TestRemoteWatcherCloseDuringDelayedInitialSyncSendsWatchClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	c1, s1 := net.Pipe()
	srvMux := mux.NewServer(s1)
	defer srvMux.Close()

	syncEntered := make(chan protocol.WatchSyncParams, 1)
	releaseSync := make(chan struct{})
	closeReceived := make(chan protocol.WatchCloseParams, 1)

	h := jsonrpc2.AsyncHandler(jsonrpc2.HandlerWithError(func(_ context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case protocol.MethodAuthHello:
			return protocol.AuthHelloResult{
				ProtocolVersion: protocol.ProtocolVersion,
				ServerVersion:   "0.5.8",
				OS:              "linux",
				Arch:            "amd64",
				Home:            "/home/u",
				PID:             102,
				Capabilities:    []string{protocol.CapWatchV1},
			}, nil
		case protocol.MethodWatchSync:
			var p protocol.WatchSyncParams
			if req.Params != nil {
				_ = json.Unmarshal(*req.Params, &p)
			}
			syncEntered <- p
			<-releaseSync
			return protocol.WatchSyncResult{SyncID: p.SyncID, Watched: 1}, nil
		case protocol.MethodWatchClose:
			var p protocol.WatchCloseParams
			if req.Params != nil {
				_ = json.Unmarshal(*req.Params, &p)
			}
			closeReceived <- p
			return protocol.BoolResult{Value: true}, nil
		}
		return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown method: " + req.Method}
	}))
	_ = jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(srvMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), h, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))

	rb, err := NewRemoteBackendFromConn(ctx, c1, "tok", "0.5.8", workspace.Target{Host: "delayed"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	w, err := rb.NewWatcher()
	if err != nil || w == nil {
		t.Fatalf("NewWatcher failed: (%v, %v)", w, err)
	}
	w.SyncDirs([]string{"/home/u/proj"})

	// Wait until the first watch.sync has reached the server, while its response
	// is still intentionally blocked (so client hasSynced is still false).
	var syncParams protocol.WatchSyncParams
	select {
	case syncParams = <-syncEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial watch.sync to reach server")
	}
	if syncParams.WatcherID == 0 || syncParams.SyncID == 0 {
		t.Fatalf("expected non-zero WatcherID and SyncID on watch.sync, got %+v", syncParams)
	}

	// Close the watcher BEFORE the initial watch.sync response returns.
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- w.Close()
	}()

	var closeParams protocol.WatchCloseParams
	select {
	case closeParams = <-closeReceived:
	case <-time.After(3 * time.Second):
		close(releaseSync)
		t.Fatal("expected Close() to send watch.close even when initial watch.sync response had not arrived")
	}
	if closeParams.WatcherID != syncParams.WatcherID || closeParams.SyncID != syncParams.SyncID {
		t.Fatalf("watch.close mismatch: got %+v, want WatcherID=%d SyncID=%d", closeParams, syncParams.WatcherID, syncParams.SyncID)
	}
	close(releaseSync)

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close() failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close() did not return")
	}
}
