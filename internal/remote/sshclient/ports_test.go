package sshclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/remote/server"
	"sunbook/internal/workspace"
)

func shortSockTempDir(t *testing.T, prefix string) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestPortForwardLifecycleHalfCloseConflictAndReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	sockDir := shortSockTempDir(t, "sb-ports-")
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.8",
		BuildID:      "0.5.8-ports-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	dialUnix := func() net.Conn {
		t.Helper()
		c, err := net.Dial("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	rb, err := NewRemoteBackendFromConn(ctx, dialUnix(), srv.Token(), "0.5.8-ports-test", workspace.Target{Host: "devbox", DisplayHost: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	if !rb.SupportsCapability(protocol.CapNetDialV1) || !rb.SupportsCapability(protocol.CapNetPortsV1) {
		t.Fatalf("expected net.dial.v1 and net.ports.v1 capabilities, got %+v", rb.Target().Capabilities)
	}

	// 1. Start a remote HTTP service and verify ListRemoteListeningPorts detects it.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("HELLO_PORT_FORWARD_" + r.URL.Path))
	}))
	defer httpSrv.Close()
	remoteHTTPPort := httpSrv.Listener.Addr().(*net.TCPAddr).Port

	snap, err := rb.ListRemoteListeningPorts(ctx, true)
	if err != nil {
		t.Fatalf("ListRemoteListeningPorts failed: %v", err)
	}
	if snap.Source != "unsupported" {
		found := false
		for _, p := range snap.Ports {
			if p.Port == remoteHTTPPort {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected remote HTTP port %d in ListRemoteListeningPorts: %+v", remoteHTTPPort, snap.Ports)
		}
	}

	// 2. Auto-port conflict: remoteHTTPPort is already bound locally by httpSrv itself,
	// so ForwardPort with LocalPort:0 must automatically fall back to an ephemeral 127.0.0.1 port.
	stHTTP, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: remoteHTTPPort,
		Label:      "Dev HTTP",
	})
	if err != nil {
		t.Fatalf("ForwardPort auto-fallback failed: %v", err)
	}
	if !stHTTP.FallbackPort || stHTTP.ActualLocalPort == remoteHTTPPort || stHTTP.State != workspace.PortStateActive {
		t.Fatalf("expected FallbackPort=true and active state, got %+v", stHTTP)
	}
	if stHTTP.LocalAddr != fmt.Sprintf("127.0.0.1:%d", stHTTP.ActualLocalPort) {
		t.Fatalf("expected loopback-only LocalAddr, got %q", stHTTP.LocalAddr)
	}

	// Duplicate forward to the same remote host:port must be rejected cleanly.
	if _, err := rb.ForwardPort(workspace.PortForwardSpec{RemoteHost: "127.0.0.1", RemotePort: remoteHTTPPort}); !errors.Is(err, workspace.ErrDuplicatePortForward) {
		t.Fatalf("expected ErrDuplicatePortForward, got %v", err)
	}

	// Explicit local port conflict must return ErrLocalPortInUse without silently substituting.
	if _, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost:    "127.0.0.1",
		RemotePort:    remoteHTTPPort + 1,
		LocalPort:     stHTTP.ActualLocalPort,
		ExplicitLocal: true,
	}); !errors.Is(err, workspace.ErrLocalPortInUse) {
		t.Fatalf("expected ErrLocalPortInUse, got %v", err)
	}

	// 3. Concurrent HTTP traffic (20 parallel clients) through the forwarded port.
	httpClient := &http.Client{Timeout: 5 * time.Second}
	var wg sync.WaitGroup
	errCh := make(chan error, 20)
	for i := range 20 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, err := httpClient.Get(fmt.Sprintf("http://%s/req-%d", stHTTP.LocalAddr, idx))
			if err != nil {
				errCh <- err
				return
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				errCh <- err
				return
			}
			want := fmt.Sprintf("HELLO_PORT_FORWARD_/req-%d", idx)
			if string(body) != want {
				errCh <- fmt.Errorf("got %q, want %q", string(body), want)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent forwarded HTTP request failed: %v", err)
	}

	// 4. Raw TCP half-close (CloseWrite) end-to-end test: remote server only replies
	// AFTER observing EOF on the client's write side.
	hcLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hcLn.Close()
	go func() {
		for {
			c, err := hcLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				req, err := io.ReadAll(conn)
				if err != nil {
					return
				}
				_, _ = conn.Write(append([]byte("ECHO:"), req...))
				if tc, ok := conn.(*net.TCPConn); ok {
					_ = tc.CloseWrite()
				}
			}(c)
		}
	}()
	hcRemotePort := hcLn.Addr().(*net.TCPAddr).Port
	stHC, err := rb.ForwardPort(workspace.PortForwardSpec{RemoteHost: "127.0.0.1", RemotePort: hcRemotePort})
	if err != nil {
		t.Fatalf("ForwardPort half-close failed: %v", err)
	}
	tcpConn, err := net.DialTimeout("tcp4", stHC.LocalAddr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial half-close forward failed: %v", err)
	}
	payload := bytes.Repeat([]byte("HALF_CLOSE_PAYLOAD_"), 512)
	if _, err := tcpConn.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tcpConn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	respBytes, err := io.ReadAll(tcpConn)
	_ = tcpConn.Close()
	if err != nil {
		t.Fatalf("read half-close response failed: %v", err)
	}
	if !bytes.Equal(respBytes, append([]byte("ECHO:"), payload...)) {
		t.Fatalf("half-close echo mismatch: got %d bytes, want %d bytes", len(respBytes), len(payload)+5)
	}

	// 5. Simulate transport drop & reconnect: forward transitions Active -> Paused -> Active
	// while keeping the EXACT same local loopback port.
	savedLocalPort := stHTTP.ActualLocalPort
	rb.mu.RLock()
	oldMux := rb.muxSess
	rb.mu.RUnlock()
	_ = oldMux.Close()

	// Wait briefly for onTransportLost callback to transition rule to Paused.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list := rb.ListForwards()
		paused := false
		for _, f := range list {
			if f.Spec.ID == stHTTP.Spec.ID && f.State == workspace.PortStatePaused {
				paused = true
			}
		}
		if paused {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	var pausedSnap workspace.PortForwardStatus
	for _, f := range rb.ListForwards() {
		if f.Spec.ID == stHTTP.Spec.ID {
			pausedSnap = f
		}
	}
	if pausedSnap.State != workspace.PortStatePaused || pausedSnap.ActualLocalPort != savedLocalPort {
		t.Fatalf("expected Paused on same port %d, got %+v", savedLocalPort, pausedSnap)
	}

	// Reconnect transport via attachTransport.
	if err := rb.attachTransport(ctx, dialUnix(), nil, srv.Token(), "0.5.8-ports-test", nil); err != nil {
		t.Fatalf("attachTransport reconnect failed: %v", err)
	}
	var resumedSnap workspace.PortForwardStatus
	for _, f := range rb.ListForwards() {
		if f.Spec.ID == stHTTP.Spec.ID {
			resumedSnap = f
		}
	}
	if resumedSnap.State != workspace.PortStateActive || resumedSnap.ActualLocalPort != savedLocalPort {
		t.Fatalf("expected Active on preserved port %d after reconnect, got %+v", savedLocalPort, resumedSnap)
	}
	respAfter, err := httpClient.Get(fmt.Sprintf("http://127.0.0.1:%d/after-reconnect", savedLocalPort))
	if err != nil {
		t.Fatalf("HTTP GET after reconnect failed: %v", err)
	}
	bodyAfter, _ := io.ReadAll(respAfter.Body)
	respAfter.Body.Close()
	if string(bodyAfter) != "HELLO_PORT_FORWARD_/after-reconnect" {
		t.Fatalf("unexpected post-reconnect response: %q", string(bodyAfter))
	}

	// 6. Forward before remote service starts: ECONNREFUSED records LastError, then
	// starting the remote service makes subsequent requests succeed cleanly.
	// Use distinct local and remote ports because both run on 127.0.0.1 in this unit test.
	tmpLn1, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	lateRemotePort := tmpLn1.Addr().(*net.TCPAddr).Port
	tmpLn2, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		_ = tmpLn1.Close()
		t.Fatal(err)
	}
	lateLocalPort := tmpLn2.Addr().(*net.TCPAddr).Port
	_ = tmpLn1.Close()
	_ = tmpLn2.Close()

	stLate, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost:    "127.0.0.1",
		RemotePort:    lateRemotePort,
		LocalPort:     lateLocalPort,
		ExplicitLocal: true,
	})
	if err != nil {
		t.Fatalf("ForwardPort before upstream start failed: %v", err)
	}
	if _, err := httpClient.Get("http://" + stLate.LocalAddr); err == nil {
		t.Fatal("expected error before remote service started")
	}
	// Verify LastError was recorded while rule remains Active.
	var lateErrSnap workspace.PortForwardStatus
	for _, f := range rb.ListForwards() {
		if f.Spec.ID == stLate.Spec.ID {
			lateErrSnap = f
		}
	}
	if lateErrSnap.State != workspace.PortStateActive || lateErrSnap.LastError == "" {
		t.Fatalf("expected Active rule with recorded LastError, got %+v", lateErrSnap)
	}

	// Start the remote HTTP service on lateRemotePort now.
	lateLn, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", lateRemotePort))
	if err != nil {
		t.Fatalf("could not bind mock remote port %d: %v", lateRemotePort, err)
	}
	lateSrv := &httptest.Server{
		Listener: lateLn,
		Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("LATE_SERVICE_READY"))
		})},
	}
	lateSrv.Start()
	defer lateSrv.Close()

	respLate, err := httpClient.Get("http://" + stLate.LocalAddr)
	if err != nil {
		t.Fatalf("expected forwarded port to work once remote service started: %v", err)
	}
	bodyLate, _ := io.ReadAll(respLate.Body)
	respLate.Body.Close()
	if string(bodyLate) != "LATE_SERVICE_READY" {
		t.Fatalf("unexpected late service body: %q", string(bodyLate))
	}

	// Relocate local port of stLate to a fresh ephemeral port and verify traffic works.
	relocSnap, err := rb.RelocateForwardLocalPort(stLate.Spec.ID, 0, false)
	if err != nil {
		t.Fatalf("RelocateForwardLocalPort failed: %v", err)
	}
	if relocSnap.ActualLocalPort == 0 || relocSnap.ActualLocalPort == lateLocalPort {
		t.Fatalf("expected relocated port to change from %d, got %+v", lateLocalPort, relocSnap)
	}
	respReloc, err := httpClient.Get("http://" + relocSnap.LocalAddr)
	if err != nil {
		t.Fatalf("HTTP GET on relocated port failed: %v", err)
	}
	bodyReloc, _ := io.ReadAll(respReloc.Body)
	respReloc.Body.Close()
	if string(bodyReloc) != "LATE_SERVICE_READY" {
		t.Fatalf("unexpected relocated port body: %q", string(bodyReloc))
	}

	// 7. StopForward and rb.Close() must immediately release bound local ports.
	if err := rb.StopForward(stHTTP.Spec.ID); err != nil {
		t.Fatal(err)
	}
	rebindLn, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", savedLocalPort))
	if err != nil {
		t.Fatalf("stopped local port %d was not released: %v", savedLocalPort, err)
	}
	_ = rebindLn.Close()

	hcLocalPort := stHC.ActualLocalPort
	_ = rb.Close()
	rebindHC, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", hcLocalPort))
	if err != nil {
		t.Fatalf("rb.Close() did not release forwarded local port %d: %v", hcLocalPort, err)
	}
	_ = rebindHC.Close()
}

func TestPortDetectionLegacyServerFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	c1, s1 := net.Pipe()
	srvMux := mux.NewServer(s1)
	defer srvMux.Close()
	h := jsonrpc2.HandlerWithError(func(_ context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		if req.Method == protocol.MethodAuthHello {
			return protocol.AuthHelloResult{
				ProtocolVersion: protocol.ProtocolVersion,
				ServerVersion:   "0.5.7",
				OS:              "linux",
				Arch:            "amd64",
				Home:            "/home/u",
				PID:             9,
			}, nil
		}
		return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown method: " + req.Method}
	})
	_ = jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(srvMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), h, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))

	rb, err := NewRemoteBackendFromConn(ctx, c1, "tok", "0.5.8", workspace.Target{Host: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	if rb.SupportsPortDetection() {
		t.Fatal("expected SupportsPortDetection() == false on legacy server without capabilities")
	}
	if _, err := rb.ListRemoteListeningPorts(ctx, false); !errors.Is(err, workspace.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported from ListRemoteListeningPorts on legacy server, got %v", err)
	}
}

func TestStopForwardTerminatesLongLivedRemoteTunnelAndFreesQuota(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	sockDir := shortSockTempDir(t, "sb-ports-abort-")
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.8",
		BuildID:      "0.5.8-ports-abort-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	c, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, c, srv.Token(), "0.5.8-ports-abort-test", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	// Remote long-lived TCP server: sends "READY", reads until client EOF, and
	// intentionally keeps its own write side open until the remote tunnel itself
	// closes the socket (detected via peer write error or closed channel).
	remoteLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer remoteLn.Close()
	remotePort := remoteLn.Addr().(*net.TCPAddr).Port

	srvGotClientEOF := make(chan struct{}, 2)
	srvConnClosed := make(chan struct{}, 2)
	go func() {
		for {
			conn, err := remoteLn.Accept()
			if err != nil {
				return
			}
			go func(rc net.Conn) {
				defer func() {
					_ = rc.Close()
					srvConnClosed <- struct{}{}
				}()
				_, _ = rc.Write([]byte("READY"))
				// Read until EOF (half-close or full close).
				_, _ = io.Copy(io.Discard, rc)
				srvGotClientEOF <- struct{}{}
				// Simulate a server that stays open after client half-close until the
				// peer actually resets/closes the socket (detect by probing write).
				for i := 0; i < 100; i++ {
					time.Sleep(25 * time.Millisecond)
					if _, werr := rc.Write([]byte("ping")); werr != nil {
						return
					}
				}
			}(conn)
		}
	}()

	waitTunnelsZero := func(label string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if srv.ActiveTunnels() == 0 {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("%s: remote server still holds %d active tunnel(s) after StopForward", label, srv.ActiveTunnels())
	}

	// Case A: Full-duplex idle long-lived connection -> StopForward must immediately
	// terminate the remote TCP socket via FrameReset and free the tunnel slot.
	stA, err := rb.ForwardPort(workspace.PortForwardSpec{RemoteHost: "127.0.0.1", RemotePort: remotePort})
	if err != nil {
		t.Fatal(err)
	}
	localA, err := net.DialTimeout("tcp4", stA.LocalAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer localA.Close()
	buf := make([]byte, 5)
	if _, err := io.ReadFull(localA, buf); err != nil || string(buf) != "READY" {
		t.Fatalf("Case A handshake failed: %q err=%v", string(buf), err)
	}
	if srv.ActiveTunnels() != 1 {
		t.Fatalf("Case A expected 1 active tunnel on server, got %d", srv.ActiveTunnels())
	}
	if err := rb.StopForward(stA.Spec.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-srvConnClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("Case A: remote TCP connection stayed open after StopForward")
	}
	waitTunnelsZero("Case A")

	// Drain Case A's EOF signal before Case B.
	select {
	case <-srvGotClientEOF:
	default:
	}

	// Case B: Client sends graceful CloseWrite() (FrameClose half-close), remote
	// keeps connection open, then StopForward must STILL send FrameReset and tear
	// down the remote tunnel + release quota without blocking.
	stB, err := rb.ForwardPort(workspace.PortForwardSpec{RemoteHost: "127.0.0.1", RemotePort: remotePort})
	if err != nil {
		t.Fatal(err)
	}
	localB, err := net.DialTimeout("tcp4", stB.LocalAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer localB.Close()
	if _, err := io.ReadFull(localB, buf); err != nil || string(buf) != "READY" {
		t.Fatalf("Case B handshake failed: %q err=%v", string(buf), err)
	}
	if err := localB.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatalf("Case B CloseWrite failed: %v", err)
	}
	select {
	case <-srvGotClientEOF:
	case <-time.After(2 * time.Second):
		t.Fatal("Case B: half-close FrameClose did not deliver EOF to remote TCP peer")
	}
	// Remote tunnel must STILL be alive after client-only half-close.
	if srv.ActiveTunnels() != 1 {
		t.Fatalf("Case B: expected tunnel to remain active during half-close, got %d", srv.ActiveTunnels())
	}
	stopDone := make(chan error, 1)
	go func() {
		stopDone <- rb.StopForward(stB.Spec.ID)
	}()
	select {
	case err := <-stopDone:
		if err != nil {
			t.Fatalf("Case B StopForward failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Case B: StopForward deadlocked on half-closed streaming connection")
	}
	select {
	case <-srvConnClosed:
	case <-time.After(3 * time.Second):
		t.Fatal("Case B: remote TCP connection stayed open after StopForward on half-closed stream")
	}
	waitTunnelsZero("Case B")
}

func TestAutoForwardVerifiesEndpointOwnerAtDialTimeBetweenProbes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var hits atomic.Int32
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("OWNER_CHECK_OK"))
	}))
	defer httpSrv.Close()
	remotePort := httpSrv.Listener.Addr().(*net.TCPAddr).Port

	var probeMu sync.Mutex
	curUID := 1000
	curOwned := true
	probeFn := func(_ context.Context, _ bool) protocol.NetListPortsResult {
		probeMu.Lock()
		uid := curUID
		owned := curOwned
		probeMu.Unlock()
		return protocol.NetListPortsResult{
			Source: "test-probe",
			Ports: []workspace.RemoteListeningPort{
				{
					Port:        remotePort,
					BindAddress: "127.0.0.1",
					Protocol:    "tcp",
					PID:         42,
					UID:         &uid,
					Process:     "devsrv",
					OwnedBySelf: owned,
				},
			},
		}
	}

	sockDir := shortSockTempDir(t, "sb-ports-owner-")
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:    sockPath,
		Version:       "0.5.8",
		BuildID:       "0.5.8-owner-test",
		IdleTimeout:   30 * time.Second,
		SkipEnvProbe:  true,
		PortProbeFunc: probeFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	c, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, c, srv.Token(), "0.5.8-owner-test", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	if !rb.SupportsCapability(protocol.CapNetDialOwnerV1) {
		t.Fatalf("expected %q capability, got %+v", protocol.CapNetDialOwnerV1, rb.Target().Capabilities)
	}

	autoSt, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: remotePort,
		Source:     workspace.PortSourceAuto,
	})
	if err != nil {
		t.Fatalf("auto ForwardPort failed: %v", err)
	}

	tr := &http.Transport{DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	httpClient := &http.Client{Transport: tr, Timeout: 3 * time.Second}

	// 1. Owned by self -> request succeeds.
	resp1, err := httpClient.Get("http://" + autoSt.LocalAddr)
	if err != nil {
		t.Fatalf("initial auto-forward HTTP GET failed: %v", err)
	}
	body1, _ := io.ReadAll(resp1.Body)
	resp1.Body.Close()
	if string(body1) != "OWNER_CHECK_OK" || hits.Load() != 1 {
		t.Fatalf("unexpected initial response=%q hits=%d", string(body1), hits.Load())
	}

	// 2. Endpoint changes owner between probes (different UID, OwnedBySelf=false).
	//    Even before UI polling refreshes, dialing the auto-forward rule must be
	//    rejected on the remote server without reaching the remote HTTP server,
	//    and the client must stop the stale auto-forward rule.
	probeMu.Lock()
	curUID = 1001
	curOwned = false
	probeMu.Unlock()

	if resp2, err := httpClient.Get("http://" + autoSt.LocalAddr); err == nil {
		resp2.Body.Close()
		t.Fatal("expected auto-forward request to fail after remote endpoint changed owner")
	}
	if hits.Load() != 1 {
		t.Fatalf("foreign-owned remote server received %d extra hit(s) despite dial-time ownership check", hits.Load()-1)
	}
	deadline := time.Now().Add(3 * time.Second)
	for rb.ActiveForwardCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if rb.ActiveForwardCount() != 0 {
		t.Fatalf("expected auto-forward rule to stop after permission rejection, still active=%d", rb.ActiveForwardCount())
	}

	// 3. Explicit manual forward to the same endpoint still works (user-approved).
	manualSt, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: remotePort,
		Source:     workspace.PortSourceManual,
	})
	if err != nil {
		t.Fatalf("manual ForwardPort failed: %v", err)
	}
	resp3, err := httpClient.Get("http://" + manualSt.LocalAddr)
	if err != nil {
		t.Fatalf("manual ForwardPort HTTP GET failed: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	if string(body3) != "OWNER_CHECK_OK" || hits.Load() != 2 {
		t.Fatalf("unexpected manual response=%q hits=%d", string(body3), hits.Load())
	}
}

func TestLegacyServerWithoutOwnerCapRejectsAutoDialAndRevokesOnReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Start a mock legacy peer WITHOUT CapNetDialOwnerV1 that accepts net.dial
	// (ignoring RequireOwnedBySelf, just like an older sunbook-server).
	var legacyDialRPCs atomic.Int32
	startLegacyPeer := func() net.Conn {
		c, s := net.Pipe()
		srvMux := mux.NewServer(s)
		t.Cleanup(func() { _ = srvMux.Close() })
		h := jsonrpc2.HandlerWithError(func(_ context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
			switch req.Method {
			case protocol.MethodAuthHello:
				return protocol.AuthHelloResult{
					ProtocolVersion: protocol.ProtocolVersion,
					ServerVersion:   "0.5.8-legacy",
					OS:              "linux",
					Arch:            "amd64",
					Home:            "/home/u",
					PID:             10,
					Capabilities:    []string{protocol.CapNetDialV1, protocol.CapNetPortsV1},
				}, nil
			case protocol.MethodNetDial:
				legacyDialRPCs.Add(1)
				return protocol.BoolResult{Value: true}, nil
			}
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown: " + req.Method}
		})
		_ = jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(srvMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), h, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))
		return c
	}

	// Part A: Direct connection to legacy peer without CapNetDialOwnerV1.
	rbLegacy, err := NewRemoteBackendFromConn(ctx, startLegacyPeer(), "tok", "0.5.8", workspace.Target{Host: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	defer rbLegacy.Close()

	if rbLegacy.SupportsAutoForwardOwnerVerification() {
		t.Fatal("expected SupportsAutoForwardOwnerVerification() == false on legacy server")
	}
	// Auto-dial MUST be rejected locally without sending net.dial RPC.
	if _, err := rbLegacy.dialRemoteTCPWithOptions(ctx, "tcp", "127.0.0.1:8080", true); !errors.Is(err, workspace.ErrPortOwnerCheckUnsupported) {
		t.Fatalf("expected ErrPortOwnerCheckUnsupported for requireOwnedBySelf on legacy peer, got %v", err)
	}
	if legacyDialRPCs.Load() != 0 {
		t.Fatalf("legacy peer received %d net.dial RPC(s) for blocked auto-dial", legacyDialRPCs.Load())
	}
	if _, err := rbLegacy.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: 8080,
		Source:     workspace.PortSourceAuto,
	}); !errors.Is(err, workspace.ErrPortOwnerCheckUnsupported) {
		t.Fatalf("expected ForwardPort(PortSourceAuto) to fail with ErrPortOwnerCheckUnsupported on legacy peer, got %v", err)
	}
	// Manual dial (requireOwnedBySelf=false) MUST remain compatible with legacy servers.
	manualConn, err := rbLegacy.dialRemoteTCPWithOptions(ctx, "tcp", "127.0.0.1:8080", false)
	if err != nil {
		t.Fatalf("manual dial on legacy peer failed: %v", err)
	}
	_ = manualConn.Close()
	if legacyDialRPCs.Load() != 1 {
		t.Fatalf("expected 1 manual net.dial RPC on legacy peer, got %d", legacyDialRPCs.Load())
	}

	// Part B: Connected to a modern server WITH CapNetDialOwnerV1, create both an
	// auto rule and a manual rule, then reconnect to a legacy peer WITHOUT
	// CapNetDialOwnerV1. Auto rule must be revoked while manual rule resumes.
	sockDir := shortSockTempDir(t, "sb-ports-reconn-cap-")
	sockPath := filepath.Join(sockDir, "s.sock")
	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.8",
		BuildID:      "0.5.8-modern",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
		PortProbeFunc: func(_ context.Context, _ bool) protocol.NetListPortsResult {
			return protocol.NetListPortsResult{Source: "test-probe"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	uConn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, uConn, srv.Token(), "0.5.8-modern", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	autoSt, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: 4700,
		Source:     workspace.PortSourceAuto,
	})
	if err != nil {
		t.Fatalf("modern ForwardPort(auto) failed: %v", err)
	}
	manualSt, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: 4701,
		Source:     workspace.PortSourceManual,
	})
	if err != nil {
		t.Fatalf("modern ForwardPort(manual) failed: %v", err)
	}

	// Drop transport and re-attach to legacy peer lacking CapNetDialOwnerV1.
	rb.mu.RLock()
	curMux := rb.muxSess
	rb.mu.RUnlock()
	_ = curMux.Close()

	if err := rb.attachTransport(ctx, startLegacyPeer(), nil, "tok", "0.5.8", nil); err != nil {
		t.Fatalf("attachTransport to legacy peer failed: %v", err)
	}

	fwds := rb.ListForwards()
	if len(fwds) != 1 || fwds[0].Spec.ID != manualSt.Spec.ID || fwds[0].State != workspace.PortStateActive || fwds[0].ActualLocalPort != manualSt.ActualLocalPort {
		t.Fatalf("expected auto rule revoked and manual rule Active on port %d after legacy reconnect, got %+v", manualSt.ActualLocalPort, fwds)
	}
	// Auto rule's local port must have been released.
	ln, err := net.Listen("tcp4", autoSt.LocalAddr)
	if err != nil {
		t.Fatalf("revoked auto rule port %s still bound after legacy reconnect: %v", autoSt.LocalAddr, err)
	}
	_ = ln.Close()
}

func TestAutoForwardReverifiesOwnerPostDialBeforeBridging(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Case A: Numeric IP 127.0.0.1 listener changes owner BETWEEN pre-dial probe #1
	// and post-dial probe #2 (same numeric IP). Server must re-probe post-dial and
	// close the socket before bridging any HTTP bytes.
	var hitsA atomic.Int32
	httpSrvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitsA.Add(1)
		_, _ = w.Write([]byte("SHOULD_NOT_REACH"))
	}))
	defer httpSrvA.Close()
	portA := httpSrvA.Listener.Addr().(*net.TCPAddr).Port

	var probeCalls atomic.Int32
	probeSwap := func(_ context.Context, _ bool) protocol.NetListPortsResult {
		n := probeCalls.Add(1)
		uid := 1000
		owned := true
		if n >= 2 {
			// Owner changed between pre-dial probe and post-dial check!
			uid = 1001
			owned = false
		}
		return protocol.NetListPortsResult{
			Source: "test-probe",
			Ports: []workspace.RemoteListeningPort{
				{Port: portA, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 42, UID: &uid, Process: "svc", OwnedBySelf: owned},
			},
		}
	}

	sockDirA := shortSockTempDir(t, "sb-ports-toctou-a-")
	srvA, err := server.Start(ctx, server.Options{
		SocketPath:    filepath.Join(sockDirA, "s.sock"),
		Version:       "0.5.8",
		BuildID:       "0.5.8-toctou-a",
		IdleTimeout:   30 * time.Second,
		SkipEnvProbe:  true,
		PortProbeFunc: probeSwap,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvA.Close()

	cA, err := net.Dial("unix", filepath.Join(sockDirA, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	rbA, err := NewRemoteBackendFromConn(ctx, cA, srvA.Token(), "0.5.8-toctou-a", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rbA.Close()

	stA, err := rbA.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: portA,
		Source:     workspace.PortSourceAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	trA := &http.Transport{DisableKeepAlives: true}
	defer trA.CloseIdleConnections()
	if resp, err := (&http.Client{Transport: trA, Timeout: 3 * time.Second}).Get("http://" + stA.LocalAddr); err == nil {
		resp.Body.Close()
		t.Fatal("Case A: expected post-dial owner swap on numeric IP to reject connection before bridging")
	}
	if probeCalls.Load() < 2 {
		t.Fatalf("Case A: expected >=2 uncached probes (pre-dial + post-dial) for numeric IP, got %d", probeCalls.Load())
	}
	if hitsA.Load() != 0 {
		t.Fatalf("Case A: HTTP handler received %d hit(s) despite post-dial rejection", hitsA.Load())
	}
	deadline := time.Now().Add(3 * time.Second)
	for rbA.ActiveForwardCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if rbA.ActiveForwardCount() != 0 {
		t.Fatalf("Case A: expected auto rule to stop after post-dial permission error, still active=%d", rbA.ActiveForwardCount())
	}

	// Case B: Listener probes report OwnedBySelf=true, but actual established peer
	// 4-tuple verification reports foreign owner -> reject before bridging any bytes.
	var hitsB atomic.Int32
	httpSrvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitsB.Add(1)
		_, _ = w.Write([]byte("SHOULD_NOT_REACH_B"))
	}))
	defer httpSrvB.Close()
	portB := httpSrvB.Listener.Addr().(*net.TCPAddr).Port

	var peerChecks atomic.Int32
	sockDirB := shortSockTempDir(t, "sb-ports-toctou-b-")
	srvB, err := server.Start(ctx, server.Options{
		SocketPath:   filepath.Join(sockDirB, "s.sock"),
		Version:      "0.5.8",
		BuildID:      "0.5.8-toctou-b",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
		PortProbeFunc: func(_ context.Context, _ bool) protocol.NetListPortsResult {
			uid := 1000
			return protocol.NetListPortsResult{
				Source: "test-probe",
				Ports: []workspace.RemoteListeningPort{
					{Port: portB, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 42, UID: &uid, Process: "svc", OwnedBySelf: true},
				},
			}
		},
		PeerOwnerVerifyFunc: func(_ context.Context, localAddr, remoteAddr *net.TCPAddr) error {
			peerChecks.Add(1)
			if localAddr == nil || remoteAddr == nil || remoteAddr.Port != portB {
				t.Errorf("unexpected TCP addresses in PeerOwnerVerifyFunc: local=%v remote=%v", localAddr, remoteAddr)
			}
			return fmt.Errorf("foreign peer socket: %w", os.ErrPermission)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvB.Close()

	cB, err := net.Dial("unix", filepath.Join(sockDirB, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	rbB, err := NewRemoteBackendFromConn(ctx, cB, srvB.Token(), "0.5.8-toctou-b", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rbB.Close()

	stB, err := rbB.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: portB,
		Source:     workspace.PortSourceAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	trB := &http.Transport{DisableKeepAlives: true}
	defer trB.CloseIdleConnections()
	if resp, err := (&http.Client{Transport: trB, Timeout: 3 * time.Second}).Get("http://" + stB.LocalAddr); err == nil {
		resp.Body.Close()
		t.Fatal("Case B: expected PeerOwnerVerifyFunc rejection to fail connection before bridging")
	}
	if peerChecks.Load() != 1 {
		t.Fatalf("Case B: expected 1 established peer check, got %d", peerChecks.Load())
	}
	if hitsB.Load() != 0 {
		t.Fatalf("Case B: HTTP handler received %d hit(s) despite peer owner rejection", hitsB.Load())
	}

	// Case C: Pre-dial listener check passes, listener then closes (subsequent
	// probes return no listeners), and established peer 4-tuple check confirms
	// self ownership -> connection MUST succeed without requiring an active listener.
	var hitsC atomic.Int32
	httpSrvC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitsC.Add(1)
		_, _ = w.Write([]byte("ALLOWED_AFTER_LISTEN_CLOSE"))
	}))
	defer httpSrvC.Close()
	portC := httpSrvC.Listener.Addr().(*net.TCPAddr).Port

	var probeCallsC atomic.Int32
	var peerChecksC atomic.Int32
	sockDirC := shortSockTempDir(t, "sb-ports-toctou-c-")
	srvC, err := server.Start(ctx, server.Options{
		SocketPath:   filepath.Join(sockDirC, "s.sock"),
		Version:      "0.5.8",
		BuildID:      "0.5.8-toctou-c",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
		PortProbeFunc: func(_ context.Context, _ bool) protocol.NetListPortsResult {
			if probeCallsC.Add(1) == 1 {
				uid := 1000
				return protocol.NetListPortsResult{
					Source: "test-probe",
					Ports: []workspace.RemoteListeningPort{
						{Port: portC, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 42, UID: &uid, Process: "svc", OwnedBySelf: true},
					},
				}
			}
			// Simulate listener already closed after Accept().
			return protocol.NetListPortsResult{Source: "test-probe"}
		},
		PeerOwnerVerifyFunc: func(_ context.Context, localAddr, remoteAddr *net.TCPAddr) error {
			peerChecksC.Add(1)
			if localAddr == nil || remoteAddr == nil || remoteAddr.Port != portC {
				t.Errorf("Case C: unexpected TCP addresses in PeerOwnerVerifyFunc: local=%v remote=%v", localAddr, remoteAddr)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvC.Close()

	cC, err := net.Dial("unix", filepath.Join(sockDirC, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	rbC, err := NewRemoteBackendFromConn(ctx, cC, srvC.Token(), "0.5.8-toctou-c", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rbC.Close()

	stC, err := rbC.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: portC,
		Source:     workspace.PortSourceAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	trC := &http.Transport{DisableKeepAlives: true}
	defer trC.CloseIdleConnections()
	respC, err := (&http.Client{Transport: trC, Timeout: 3 * time.Second}).Get("http://" + stC.LocalAddr)
	if err != nil {
		t.Fatalf("Case C: expected self-owned established peer to succeed after listener close, got err=%v", err)
	}
	bodyC, _ := io.ReadAll(respC.Body)
	respC.Body.Close()
	if string(bodyC) != "ALLOWED_AFTER_LISTEN_CLOSE" {
		t.Fatalf("Case C: unexpected body %q", string(bodyC))
	}
	if peerChecksC.Load() != 1 || hitsC.Load() != 1 {
		t.Fatalf("Case C: expected 1 peer check and 1 HTTP hit, got peerChecks=%d hits=%d", peerChecksC.Load(), hitsC.Load())
	}

	// Case D: Listener stops listening after pre-dial AND established peer
	// 4-tuple check rejects unknown/foreign UID -> MUST still refuse before bridging
	// and revoke the auto-forward rule.
	var hitsD atomic.Int32
	httpSrvD := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitsD.Add(1)
		_, _ = w.Write([]byte("SHOULD_NOT_REACH_D"))
	}))
	defer httpSrvD.Close()
	portD := httpSrvD.Listener.Addr().(*net.TCPAddr).Port

	var probeCallsD atomic.Int32
	var peerChecksD atomic.Int32
	sockDirD := shortSockTempDir(t, "sb-ports-toctou-d-")
	srvD, err := server.Start(ctx, server.Options{
		SocketPath:   filepath.Join(sockDirD, "s.sock"),
		Version:      "0.5.8",
		BuildID:      "0.5.8-toctou-d",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
		PortProbeFunc: func(_ context.Context, _ bool) protocol.NetListPortsResult {
			if probeCallsD.Add(1) == 1 {
				uid := 1000
				return protocol.NetListPortsResult{
					Source: "test-probe",
					Ports: []workspace.RemoteListeningPort{
						{Port: portD, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 42, UID: &uid, Process: "svc", OwnedBySelf: true},
					},
				}
			}
			return protocol.NetListPortsResult{Source: "test-probe"}
		},
		PeerOwnerVerifyFunc: func(_ context.Context, _ *net.TCPAddr, _ *net.TCPAddr) error {
			peerChecksD.Add(1)
			return fmt.Errorf("unknown peer UID: %w", os.ErrPermission)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srvD.Close()

	cD, err := net.Dial("unix", filepath.Join(sockDirD, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	rbD, err := NewRemoteBackendFromConn(ctx, cD, srvD.Token(), "0.5.8-toctou-d", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rbD.Close()

	stD, err := rbD.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: portD,
		Source:     workspace.PortSourceAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	trD := &http.Transport{DisableKeepAlives: true}
	defer trD.CloseIdleConnections()
	if resp, err := (&http.Client{Transport: trD, Timeout: 3 * time.Second}).Get("http://" + stD.LocalAddr); err == nil {
		resp.Body.Close()
		t.Fatal("Case D: expected unknown/foreign peer rejection even when listener closed")
	}
	if peerChecksD.Load() != 1 || hitsD.Load() != 0 {
		t.Fatalf("Case D: expected 1 peer check and 0 HTTP hits, got peerChecks=%d hits=%d", peerChecksD.Load(), hitsD.Load())
	}
	deadlineD := time.Now().Add(3 * time.Second)
	for rbD.ActiveForwardCount() != 0 && time.Now().Before(deadlineD) {
		time.Sleep(15 * time.Millisecond)
	}
	if rbD.ActiveForwardCount() != 0 {
		t.Fatalf("Case D: expected auto rule to stop after peer permission rejection, still active=%d", rbD.ActiveForwardCount())
	}
}

func TestAutoForwardAllowsHalfClosedWelcomeBannerService(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Real server using real OS port/peer owner verification (no mock probe).
	sockDir := shortSockTempDir(t, "sb-ports-halfclose-auto-")
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.8",
		BuildID:      "0.5.8-halfclose-auto",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	c, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, c, srv.Token(), "0.5.8-halfclose-auto", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	if !rb.SupportsAutoForwardOwnerVerification() {
		t.Skip("OS does not support live port owner verification")
	}

	// Same-user service that immediately sends a welcome banner, closes its write
	// half (entering FIN_WAIT_2 while client enters CLOSE_WAIT), and keeps its
	// read half open until the client finishes writing.
	bannerLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer bannerLn.Close()
	bannerPort := bannerLn.Addr().(*net.TCPAddr).Port

	receivedAck := make(chan string, 4)
	go func() {
		for {
			rc, err := bannerLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = conn.Write([]byte("WELCOME_HALF_CLOSE\n"))
				if tc, ok := conn.(*net.TCPConn); ok {
					_ = tc.CloseWrite()
				}
				data, _ := io.ReadAll(conn)
				receivedAck <- string(data)
			}(rc)
		}
	}()

	st, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: bannerPort,
		Source:     workspace.PortSourceAuto,
	})
	if err != nil {
		t.Fatalf("auto ForwardPort failed: %v", err)
	}

	// Verify 3 consecutive connections all pass real OS peer verification and
	// transfer both directions on the half-closed connection.
	for i := range 3 {
		localConn, err := net.DialTimeout("tcp4", st.LocalAddr, 3*time.Second)
		if err != nil {
			t.Fatalf("iter %d: dial local forwarded port failed: %v", i, err)
		}
		gotBanner, err := io.ReadAll(localConn)
		if err != nil {
			_ = localConn.Close()
			t.Fatalf("iter %d: ReadAll failed: %v", i, err)
		}
		if string(gotBanner) != "WELCOME_HALF_CLOSE\n" {
			_ = localConn.Close()
			t.Fatalf("iter %d: unexpected welcome banner %q (auto-forward rejected half-closed peer?)", i, string(gotBanner))
		}
		if _, err := localConn.Write([]byte("CLIENT_ACK")); err != nil {
			_ = localConn.Close()
			t.Fatalf("iter %d: write after peer CloseWrite failed: %v", i, err)
		}
		_ = localConn.(*net.TCPConn).CloseWrite()
		_ = localConn.Close()

		select {
		case ack := <-receivedAck:
			if ack != "CLIENT_ACK" {
				t.Fatalf("iter %d: server received %q, want CLIENT_ACK", i, ack)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("iter %d: timed out waiting for server to receive CLIENT_ACK", i)
		}
	}
}

func TestAutoForwardAllowsConnectionWhenListenerClosesAfterAccept(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Real server using real OS port/peer owner verification (no mock probe).
	sockDir := shortSockTempDir(t, "sb-ports-closeln-auto-")
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.8",
		BuildID:      "0.5.8-closeln-auto",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	c, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, c, srv.Token(), "0.5.8-closeln-auto", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	if !rb.SupportsAutoForwardOwnerVerification() {
		t.Skip("OS does not support live port owner verification")
	}

	// Verify 3 consecutive real-OS runs where a same-user service closes its
	// listening socket immediately upon Accept() while continuing to serve the
	// accepted connection (including a combined listener-close + write half-close
	// case on iter 2).
	for i := range 3 {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		halfCloseBanner := i == 2

		srvDone := make(chan string, 1)
		go func() {
			rc, err := ln.Accept()
			// Stop listening for new connections immediately while keeping rc alive.
			_ = ln.Close()
			if err != nil {
				srvDone <- fmt.Sprintf("accept err: %v", err)
				return
			}
			defer rc.Close()
			if halfCloseBanner {
				_, _ = rc.Write([]byte("BANNER_AFTER_LN_CLOSE\n"))
				if tc, ok := rc.(*net.TCPConn); ok {
					_ = tc.CloseWrite()
				}
				got, _ := io.ReadAll(rc)
				srvDone <- string(got)
				return
			}
			_, _ = rc.Write([]byte("HELLO_AFTER_LN_CLOSE\n"))
			req := make([]byte, len("CLIENT_PING"))
			if _, err := io.ReadFull(rc, req); err != nil {
				srvDone <- fmt.Sprintf("read err: %v", err)
				return
			}
			_, _ = rc.Write([]byte("SERVER_PONG\n"))
			srvDone <- string(req)
		}()

		st, err := rb.ForwardPort(workspace.PortForwardSpec{
			RemoteHost: "127.0.0.1",
			RemotePort: port,
			Source:     workspace.PortSourceAuto,
		})
		if err != nil {
			_ = ln.Close()
			t.Fatalf("iter %d: auto ForwardPort failed: %v", i, err)
		}

		localConn, err := net.DialTimeout("tcp4", st.LocalAddr, 3*time.Second)
		if err != nil {
			_ = rb.StopForward(st.Spec.ID)
			t.Fatalf("iter %d: dial local forwarded port failed: %v", i, err)
		}

		if halfCloseBanner {
			gotBanner, err := io.ReadAll(localConn)
			if err != nil {
				_ = localConn.Close()
				_ = rb.StopForward(st.Spec.ID)
				t.Fatalf("iter %d: ReadAll failed: %v", i, err)
			}
			if string(gotBanner) != "BANNER_AFTER_LN_CLOSE\n" {
				_ = localConn.Close()
				_ = rb.StopForward(st.Spec.ID)
				t.Fatalf("iter %d: got banner %q, want BANNER_AFTER_LN_CLOSE\\n", i, string(gotBanner))
			}
			if _, err := localConn.Write([]byte("CLIENT_ACK")); err != nil {
				_ = localConn.Close()
				_ = rb.StopForward(st.Spec.ID)
				t.Fatalf("iter %d: write CLIENT_ACK failed: %v", i, err)
			}
			_ = localConn.(*net.TCPConn).CloseWrite()
			_ = localConn.Close()
			select {
			case got := <-srvDone:
				if got != "CLIENT_ACK" {
					t.Fatalf("iter %d: server got %q, want CLIENT_ACK", i, got)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("iter %d: timed out waiting for server half-close ack", i)
			}
		} else {
			hello := make([]byte, len("HELLO_AFTER_LN_CLOSE\n"))
			if _, err := io.ReadFull(localConn, hello); err != nil {
				_ = localConn.Close()
				_ = rb.StopForward(st.Spec.ID)
				t.Fatalf("iter %d: failed reading greeting after listener close (got EOF?): %v", i, err)
			}
			if string(hello) != "HELLO_AFTER_LN_CLOSE\n" {
				_ = localConn.Close()
				_ = rb.StopForward(st.Spec.ID)
				t.Fatalf("iter %d: unexpected greeting %q", i, string(hello))
			}
			if _, err := localConn.Write([]byte("CLIENT_PING")); err != nil {
				_ = localConn.Close()
				_ = rb.StopForward(st.Spec.ID)
				t.Fatalf("iter %d: failed writing CLIENT_PING: %v", i, err)
			}
			pong := make([]byte, len("SERVER_PONG\n"))
			if _, err := io.ReadFull(localConn, pong); err != nil {
				_ = localConn.Close()
				_ = rb.StopForward(st.Spec.ID)
				t.Fatalf("iter %d: failed reading SERVER_PONG: %v", i, err)
			}
			if string(pong) != "SERVER_PONG\n" {
				_ = localConn.Close()
				_ = rb.StopForward(st.Spec.ID)
				t.Fatalf("iter %d: unexpected reply %q", i, string(pong))
			}
			_ = localConn.Close()
			select {
			case got := <-srvDone:
				if got != "CLIENT_PING" {
					t.Fatalf("iter %d: server got %q, want CLIENT_PING", i, got)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("iter %d: timed out waiting for server completion", i)
			}
		}

		// Subsequent dial after the listener closed must fail pre-dial because no
		// listener remains on that port.
		secondConn, err := net.DialTimeout("tcp4", st.LocalAddr, 2*time.Second)
		if err == nil {
			buf := make([]byte, 16)
			_ = secondConn.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, rerr := secondConn.Read(buf)
			_ = secondConn.Close()
			if rerr == nil && n > 0 {
				t.Fatalf("iter %d: expected subsequent connection to closed listener to fail, got %q", i, string(buf[:n]))
			}
		}

		if err := rb.StopForward(st.Spec.ID); err != nil {
			t.Fatalf("iter %d: StopForward failed: %v", i, err)
		}
	}
}

func TestClassifyLocalBindError(t *testing.T) {
	wrap := func(e error) error {
		return &net.OpError{Op: "listen", Net: "tcp4", Err: &os.SyscallError{Syscall: "bind", Err: e}}
	}
	if err := classifyLocalBindError(3000, wrap(syscall.EADDRINUSE)); !errors.Is(err, workspace.ErrLocalPortInUse) {
		t.Fatalf("EADDRINUSE -> %v, want ErrLocalPortInUse", err)
	}
	if err := classifyLocalBindError(80, wrap(syscall.EACCES)); !errors.Is(err, workspace.ErrLocalPortPermission) {
		t.Fatalf("EACCES -> %v, want ErrLocalPortPermission", err)
	}
	if err := classifyLocalBindError(80, wrap(syscall.EPERM)); !errors.Is(err, workspace.ErrLocalPortPermission) {
		t.Fatalf("EPERM -> %v, want ErrLocalPortPermission", err)
	}
	if runtime.GOOS == "windows" {
		if err := classifyLocalBindError(3000, wrap(winWSAEADDRINUSE)); !errors.Is(err, workspace.ErrLocalPortInUse) {
			t.Fatalf("WSAEADDRINUSE -> %v, want ErrLocalPortInUse", err)
		}
		if err := classifyLocalBindError(80, wrap(winWSAEACCES)); !errors.Is(err, workspace.ErrLocalPortPermission) {
			t.Fatalf("WSAEACCES -> %v, want ErrLocalPortPermission", err)
		}
	}
}
