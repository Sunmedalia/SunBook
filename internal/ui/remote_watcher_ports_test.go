package ui

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/remote/server"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/remote/sshclient"
	"sunbook/internal/workspace"
)

func TestParsePortForwardInput(t *testing.T) {
	tests := []struct {
		raw       string
		wantHost  string
		wantRPort int
		wantLPort int
		wantExpl  bool
		wantProto string
		wantErr   bool
	}{
		{raw: "3000", wantHost: "127.0.0.1", wantRPort: 3000, wantLPort: 0, wantExpl: false, wantProto: "http"},
		{raw: "8080:3000", wantHost: "127.0.0.1", wantRPort: 3000, wantLPort: 8080, wantExpl: true, wantProto: "http"},
		{raw: "10.0.0.5:5432", wantHost: "10.0.0.5", wantRPort: 5432, wantLPort: 0, wantExpl: false, wantProto: "http"},
		{raw: "15432:10.0.0.5:5432", wantHost: "10.0.0.5", wantRPort: 5432, wantLPort: 15432, wantExpl: true, wantProto: "http"},
		{raw: "[::1]:8000", wantHost: "::1", wantRPort: 8000, wantLPort: 0, wantExpl: false, wantProto: "http"},
		{raw: "8001:[::1]:8000", wantHost: "::1", wantRPort: 8000, wantLPort: 8001, wantExpl: true, wantProto: "http"},
		{raw: "127.0.0.1:9090:127.0.0.1:9000", wantHost: "127.0.0.1", wantRPort: 9000, wantLPort: 9090, wantExpl: true, wantProto: "http"},
		{raw: "https://localhost:8443/app", wantHost: "localhost", wantRPort: 8443, wantLPort: 0, wantExpl: false, wantProto: "https"},
		{raw: "tcp://db.internal:5432", wantHost: "db.internal", wantRPort: 5432, wantLPort: 0, wantExpl: false, wantProto: "tcp"},
		// Security boundary: non-loopback local bind address must be rejected.
		{raw: "0.0.0.0:8080:3000", wantErr: true},
		{raw: "0.0.0.0:8080:127.0.0.1:3000", wantErr: true},
		{raw: "192.168.1.5:8080:3000", wantErr: true},
		{raw: "0", wantErr: true},
		{raw: "70000", wantErr: true},
		{raw: "", wantErr: true},
	}

	for _, tc := range tests {
		got, err := parsePortForwardInput(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("parsePortForwardInput(%q) succeeded (%+v), expected error", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parsePortForwardInput(%q) failed: %v", tc.raw, err)
			continue
		}
		if got.RemoteHost != tc.wantHost || got.RemotePort != tc.wantRPort || got.LocalPort != tc.wantLPort || got.ExplicitLocal != tc.wantExpl || got.Protocol != tc.wantProto {
			t.Errorf("parsePortForwardInput(%q) = %+v, want host=%q rport=%d lport=%d expl=%v proto=%q",
				tc.raw, got, tc.wantHost, tc.wantRPort, tc.wantLPort, tc.wantExpl, tc.wantProto)
		}
	}
}

func startUIRemoteServer(t *testing.T) (*server.Server, func() *sshclient.RemoteBackend) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)

	sockDir, err := os.MkdirTemp("/tmp", "sb-ui-wp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.8",
		BuildID:      "0.5.8-ui-wp-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)

	dial := func() *sshclient.RemoteBackend {
		t.Helper()
		conn, err := net.Dial("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		rb, err := sshclient.NewRemoteBackendFromConn(ctx, conn, srv.Token(), "0.5.8-ui-wp-test", workspace.Target{
			IsRemote:    true,
			Host:        "devbox",
			DisplayHost: "devbox",
		})
		if err != nil {
			t.Fatal(err)
		}
		return rb
	}
	return srv, dial
}

func TestRemoteWatcherUILifecycleReloadAndIsolation(t *testing.T) {
	_, dial := startUIRemoteServer(t)

	localDir := t.TempDir()
	remoteDir := t.TempDir()
	if real, err := filepath.EvalSymlinks(remoteDir); err == nil {
		remoteDir = real
	}
	remoteFile := filepath.Join(remoteDir, "app.go")
	if err := os.WriteFile(remoteFile, []byte("package main\n// v1\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"tabSize": 4}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.FilePath = cfgPath
	cfg.RestoreSession = false

	s := newRemoteTestScreen(t, 120, 32)
	a, err := New(s, cfg, localDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.reloadConfigFromDisk(true, false)

	rb := dial()
	a.activateRemoteBackend(rb, sshcfg.Target{Host: "devbox", Path: remoteFile}, true)
	if a.watcher == nil {
		t.Fatal("expected RemoteWatcher to be initialized on activateRemoteBackend")
	}

	// Wait for async remote watch.sync to report healthy status on the UI loop.
	waitUpdates(t, a, func() bool { return a.watcherActiveHealthy() })

	// Seed Quick Open tree index and verify remote watch events update both open docs
	// and incremental file index without calling local os.Stat.
	a.setTreeIndex(newFileIndex(a.root, []string{remoteFile}))
	doc := a.view().Doc

	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(remoteFile, []byte("package main\n// v2-remote\n"), 0644); err != nil {
		t.Fatal(err)
	}
	newRemoteFile := filepath.Join(remoteDir, "added.go")
	if err := os.WriteFile(newRemoteFile, []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Drain batches from a.watcherEvents() into handleWatchBatch and process UI updates.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case batch := <-a.watcherEvents():
			a.handleWatchBatch(batch)
		case fn := <-a.updates:
			fn()
		case <-time.After(20 * time.Millisecond):
		}
		foundAdded := false
		for _, p := range a.treeFiles.Paths {
			if p == newRemoteFile {
				foundAdded = true
			}
		}
		if doc.Buffer.String() == "package main\n// v2-remote\n" && foundAdded {
			break
		}
	}
	if doc.Buffer.String() != "package main\n// v2-remote\n" {
		t.Fatalf("expected remote doc reload via RemoteWatcher, got %q", doc.Buffer.String())
	}
	foundAdded := false
	for _, p := range a.treeFiles.Paths {
		if p == newRemoteFile {
			foundAdded = true
		}
	}
	if !foundAdded {
		t.Fatalf("expected incremental tree index to include %s, got %+v", newRemoteFile, a.treeFiles.Paths)
	}

	// Remote overflow must NOT reload local config.json.
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(cfgPath, []byte(`{"tabSize": 8}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.handleWatchBatch(workspace.WatchBatch{Overflow: true})
	if a.cfg.TabSize != 4 {
		t.Fatalf("remote overflow unexpectedly reloaded local config: tabSize=%d", a.cfg.TabSize)
	}

	// Disconnect must tear down RemoteWatcher and re-initialize LocalWatcher cleanly.
	a.disconnectRemote()
	if a.isRemote() {
		t.Fatal("expected local mode after disconnect")
	}
	if _, ok := a.watcher.(*workspace.LocalWatcher); !ok {
		t.Fatalf("expected *workspace.LocalWatcher after returning to local workspace, got %T", a.watcher)
	}
}

func TestRemotePortsSidebarStatusBarCommandsAndTrustBoundary(t *testing.T) {
	_, dial := startUIRemoteServer(t)

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("UI_PORT_FORWARD_OK"))
	}))
	defer httpSrv.Close()
	remoteHTTPPort := httpSrv.Listener.Addr().(*net.TCPAddr).Port

	localDir := t.TempDir()
	remoteDir := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := config.Default()
	cfg.FilePath = cfgPath
	cfg.RestoreSession = false
	cfg.SSH.AutoForwardPorts = "auto"

	s := newRemoteTestScreen(t, 120, 32)
	a, err := New(s, cfg, localDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	// Connect into untrusted (Read-Only) workspace first.
	rb := dial()
	a.activateRemoteBackend(rb, sshcfg.Target{Host: "devbox", Path: remoteDir}, false)
	if !a.readOnly {
		t.Fatal("expected untrusted remote folder to start in Read-Only mode")
	}

	// 1. Auto-forward must be blocked in Read-Only workspace.
	a.ensureRemote().initialDetectSeeded = true
	a.handleNewlyDetectedPorts(rb, []workspace.RemoteListeningPort{
		{Port: remoteHTTPPort, BindAddress: "127.0.0.1", Protocol: "tcp", Process: "vite", OwnedBySelf: true},
	})
	if len(a.forwardedPorts()) != 0 {
		t.Fatalf("expected zero auto-forwarded ports in Read-Only mode, got %+v", a.forwardedPorts())
	}

	// 2. Manual forward in Read-Only mode must prompt explicit confirmation modal.
	a.forwardPortWithSecurityCheck(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: remoteHTTPPort,
		Source:     workspace.PortSourceManual,
	})
	if a.modal == nil || !strings.Contains(a.modal.Title, "Read-Only") {
		t.Fatalf("expected Read-Only confirmation modal for manual forward, got %+v", a.modal)
	}
	a.dismissModal()

	// 3. Trust workspace -> manual forward succeeds immediately and renders in sidebar + status bar.
	a.setReadOnly(false)
	a.forwardPortWithSecurityCheck(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: remoteHTTPPort,
		Label:      "Test Web",
		Protocol:   "http",
		Source:     workspace.PortSourceManual,
	})
	forwards := a.forwardedPorts()
	if len(forwards) != 1 || forwards[0].State != workspace.PortStateActive {
		t.Fatalf("expected 1 active forward, got %+v", forwards)
	}

	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + forwards[0].LocalAddr)
	if err != nil {
		t.Fatalf("HTTP GET via UI-forwarded port failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "UI_PORT_FORWARD_OK" {
		t.Fatalf("unexpected HTTP body: %q", string(body))
	}

	// Remote sidebar displays FORWARDED PORTS (1) and the port row.
	a.execute("remote.sidebar")
	a.draw()
	rows := a.remoteRows()
	foundPortRow := false
	for _, row := range rows {
		if row.Kind == "port" && row.Port != nil && row.Port.Spec.RemotePort == remoteHTTPPort {
			foundPortRow = true
		}
	}
	if !foundPortRow {
		t.Fatalf("expected forwarded port row in Remote sidebar: %+v", rows)
	}

	// Status bar registers clickable remote.ports button.
	foundPortsBtn := false
	for _, b := range a.buttons {
		if b.Command == "remote.ports" {
			foundPortsBtn = true
			break
		}
	}
	if !foundPortsBtn {
		t.Fatal("expected clickable remote.ports status bar badge when ports are forwarded")
	}

	// Command Palette remote.ports opens Ports Manager modal.
	a.execute("remote.ports")
	if a.modal == nil || a.modal.Title != "Remote-SSH: Forwarded Ports" {
		t.Fatalf("expected Ports Manager modal, got %+v", a.modal)
	}
	a.dismissModal()

	// Save rule to host config and verify persistence + auto-restore on next trusted connect.
	a.toggleSavePortForCurrentHost(forwards[0])
	if !a.isPortSavedForCurrentHost(forwards[0].Spec) {
		t.Fatal("expected port rule to be saved to host config")
	}
	savedLocalPort := forwards[0].ActualLocalPort
	a.disconnectRemote()
	if got := rb.ActiveForwardCount(); got != 0 {
		t.Fatalf("expected 0 active forwards immediately after disconnect, got %d", got)
	}
	// Port must be released on disconnect.
	assertLocalPortReleased(t, forwards[0].LocalAddr, savedLocalPort)

	rb2 := dial()
	a.activateRemoteBackend(rb2, sshcfg.Target{Host: "devbox", Path: remoteDir}, true)
	if len(a.forwardedPorts()) != 1 || a.forwardedPorts()[0].Spec.RemotePort != remoteHTTPPort {
		t.Fatalf("expected saved host port %d to auto-restore in trusted workspace, got %+v", remoteHTTPPort, a.forwardedPorts())
	}
}

func TestDaemonDetachedKeepsForwardedPortsAndRefusesIdleShutdown(t *testing.T) {
	_, dial := startUIRemoteServer(t)

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("BG_DAEMON_PORT_ALIVE"))
	}))
	defer httpSrv.Close()
	remoteHTTPPort := httpSrv.Listener.Addr().(*net.TCPAddr).Port

	localDir := t.TempDir()
	remoteDir := t.TempDir()
	cfg := config.Default()
	cfg.RestoreSession = false

	shutdownCh := make(chan struct{})
	host := &DaemonHost{
		SelfID:     "test-daemon-ports",
		AttachCh:   make(chan AttachEvent, 1),
		ShutdownCh: shutdownCh,
	}
	a, err := NewDaemon(cfg, localDir, host)
	if err != nil {
		t.Fatal(err)
	}
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = a.Run()
	}()
	t.Cleanup(func() {
		close(shutdownCh)
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
		}
	})

	// Activate remote backend & forward port on UI loop, then keep daemon detached.
	addrCh := make(chan string, 1)
	rb := dial()
	a.post(func() {
		a.activateRemoteBackend(rb, sshcfg.Target{Host: "devbox", Path: remoteDir}, true)
		st, err := rb.ForwardPort(workspace.PortForwardSpec{
			RemoteHost: "127.0.0.1",
			RemotePort: remoteHTTPPort,
			Label:      "BG Web",
		})
		if err != nil {
			addrCh <- "ERR:" + err.Error()
			return
		}
		a.syncDaemonState(true)
		addrCh <- st.LocalAddr
	})
	var localAddr string
	select {
	case localAddr = <-addrCh:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for daemon port forward setup")
	}
	if strings.HasPrefix(localAddr, "ERR:") {
		t.Fatalf("daemon ForwardPort failed: %s", localAddr)
	}

	// While detached, forwarded port must remain reachable.
	tr := &http.Transport{DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr, Timeout: 3 * time.Second}).Get("http://" + localAddr)
	if err != nil {
		t.Fatalf("HTTP GET to detached daemon forwarded port failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "BG_DAEMON_PORT_ALIVE" {
		t.Fatalf("unexpected detached daemon response: %q", string(body))
	}

	// Idle-only shutdown must refuse with DaemonBusyError reporting ForwardedPorts=1.
	err = a.RequestDaemonShutdownWithOptions(false, true, 2*time.Second)
	var busy *DaemonBusyError
	if !errors.As(err, &busy) || busy.ForwardedPorts != 1 {
		t.Fatalf("expected DaemonBusyError{ForwardedPorts:1}, got %T: %v", err, err)
	}

	// Force shutdown must stop cleanly and release the bound local port.
	if err := a.RequestDaemonShutdownWithOptions(true, false, 2*time.Second); err != nil {
		t.Fatalf("force daemon shutdown failed: %v", err)
	}
	select {
	case <-runDone:
	case <-time.After(4 * time.Second):
		t.Fatal("daemon App.Run did not exit after force shutdown")
	}
	if got := rb.ActiveForwardCount(); got != 0 {
		t.Fatalf("expected 0 active forwards immediately after daemon shutdown, got %d", got)
	}
	assertLocalPortReleased(t, localAddr, 0)
}

// assertLocalPortReleased verifies that localAddr can be rebound on 127.0.0.1.
// In tests where background git refreshes run exec.Command in the same process,
// a child forked before ln.Close() briefly retains inherited FDs until execve()
// applies FD_CLOEXEC (~1-15ms on macOS), so we poll with a tight bound.
func assertLocalPortReleased(t *testing.T, localAddr string, portHint int) {
	t.Helper()
	deadline := time.Now().Add(1 * time.Second)
	var lastErr error
	for {
		ln, err := net.Listen("tcp4", localAddr)
		if err == nil {
			_ = ln.Close()
			return
		}
		lastErr = err
		if time.Now().After(deadline) {
			if portHint > 0 {
				t.Fatalf("forwarded port %d (%s) not released: %v", portHint, localAddr, lastErr)
			}
			t.Fatalf("local port %s still bound after shutdown: %v", localAddr, lastErr)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
