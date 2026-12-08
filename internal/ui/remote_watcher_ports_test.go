package ui

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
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

	sockBase := ""
	if runtime.GOOS != "windows" {
		sockBase = "/tmp"
	}
	sockDir, err := os.MkdirTemp(sockBase, "sb-ui-wp-")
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
		PortProbeFunc: func(_ context.Context, _ bool) protocol.NetListPortsResult {
			return protocol.NetListPortsResult{Source: "test-probe"}
		},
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

func TestDetectedPortDialHostAndOwnershipAcrossAllEntryPoints(t *testing.T) {
	// 1. Unit-test shared remoteDialHostForListeningPort mapping.
	dialTests := []struct {
		port workspace.RemoteListeningPort
		want string
	}{
		{workspace.RemoteListeningPort{BindAddress: "0.0.0.0", Protocol: "tcp"}, "127.0.0.1"},
		{workspace.RemoteListeningPort{BindAddress: "*", Protocol: "tcp"}, "127.0.0.1"},
		{workspace.RemoteListeningPort{BindAddress: "::", Protocol: "tcp6"}, "::1"},
		{workspace.RemoteListeningPort{BindAddress: "*", Protocol: "tcp6"}, "::1"},
		{workspace.RemoteListeningPort{BindAddress: "127.0.0.1", Protocol: "tcp"}, "127.0.0.1"},
		{workspace.RemoteListeningPort{BindAddress: "::1", Protocol: "tcp6"}, "::1"},
		{workspace.RemoteListeningPort{BindAddress: "10.0.0.5", Protocol: "tcp"}, "10.0.0.5"},
		{workspace.RemoteListeningPort{BindAddress: "127.0.0.2", Protocol: "tcp"}, "127.0.0.2"},
		{workspace.RemoteListeningPort{BindAddress: "fd00::5", Protocol: "tcp6"}, "fd00::5"},
	}
	for _, tc := range dialTests {
		if got := remoteDialHostForListeningPort(tc.port); got != tc.want {
			t.Errorf("remoteDialHostForListeningPort(%+v) = %q, want %q", tc.port, got, tc.want)
		}
	}

	// 2. Verify all three UI entry points (Auto-Forward, Remote Sidebar, Ports Manager)
	//    preserve concrete bind addresses, respect wildcard family, and enforce
	//    per-endpoint ownership on auto-forward.
	_, dial := startUIRemoteServer(t)
	localDir := t.TempDir()
	remoteDir := t.TempDir()
	cfg := config.Default()
	cfg.RestoreSession = false
	cfg.SSH.AutoForwardPorts = "auto"

	a, err := New(newRemoteTestScreen(t, 120, 32), cfg, localDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	rb := dial()
	a.activateRemoteBackend(rb, sshcfg.Target{Host: "devbox", Path: remoteDir}, true)

	// Case A: Auto-forward with two endpoints on port 4100:
	//   - 127.0.0.1:4100 owned by another account (OwnedBySelf=false)
	//   - ::1:4100 owned by self (OwnedBySelf=true)
	// Plus an unknown-ownership port 4101 (OwnedBySelf=false, UID=nil),
	// plus a concrete NIC self-owned port 10.0.0.5:4102,
	// plus an IPv6 wildcard self-owned port :::4103.
	uidOther := 1001
	uidSelf := 1000
	a.ensureRemote().initialDetectSeeded = true
	a.handleNewlyDetectedPorts(rb, []workspace.RemoteListeningPort{
		{Port: 4100, BindAddress: "127.0.0.1", Protocol: "tcp", UID: &uidOther, OwnedBySelf: false},
		{Port: 4100, BindAddress: "::1", Protocol: "tcp6", PID: 42, UID: &uidSelf, Process: "my-v6", OwnedBySelf: true},
		{Port: 4101, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 99, UID: nil, Process: "unknown-owner", OwnedBySelf: false},
		{Port: 4102, BindAddress: "10.0.0.5", Protocol: "tcp", PID: 43, UID: &uidSelf, Process: "nic-svc", OwnedBySelf: true},
		{Port: 4103, BindAddress: "::", Protocol: "tcp6", PID: 44, UID: &uidSelf, Process: "v6-wild", OwnedBySelf: true},
	})

	fwds := a.forwardedPorts()
	gotTargets := map[string]bool{}
	for _, f := range fwds {
		gotTargets[remoteEndpointKey(f.Spec.RemoteHost, f.Spec.RemotePort)] = true
	}
	if gotTargets["127.0.0.1:4100"] {
		t.Fatalf("auto-forward must NOT select other user's 127.0.0.1:4100; got %+v", fwds)
	}
	if !gotTargets["::1:4100"] {
		t.Fatalf("auto-forward must forward self-owned ::1:4100; got %+v", fwds)
	}
	if gotTargets["127.0.0.1:4101"] {
		t.Fatalf("auto-forward must skip unknown-ownership port 4101; got %+v", fwds)
	}
	if !gotTargets["10.0.0.5:4102"] {
		t.Fatalf("auto-forward must preserve specific bind address 10.0.0.5:4102; got %+v", fwds)
	}
	if !gotTargets["::1:4103"] {
		t.Fatalf("auto-forward must map IPv6 wildcard :::4103 to ::1:4103; got %+v", fwds)
	}

	// Case B: Remote Sidebar detected port action uses actual bind address (10.0.0.9:4200).
	r := a.ensureRemote()
	r.detectedPorts = []workspace.RemoteListeningPort{
		{Port: 4200, BindAddress: "10.0.0.9", Protocol: "tcp", PID: 50, Process: "sidebar-nic", OwnedBySelf: true},
		{Port: 4201, BindAddress: "::", Protocol: "tcp6", PID: 51, Process: "modal-v6wild", OwnedBySelf: true},
	}
	a.execute("remote.sidebar")
	rows := a.remoteRows()
	triggeredSidebar := false
	for _, row := range rows {
		if row.Kind == "detectedPort" && strings.Contains(row.Label, "10.0.0.9:4200") && row.Action != nil {
			row.Action()
			triggeredSidebar = true
			break
		}
	}
	if !triggeredSidebar {
		t.Fatalf("expected detectedPort row for 10.0.0.9:4200 in sidebar, got %+v", rows)
	}

	// Case C: Ports Manager modal detected port action maps :::4201 -> ::1:4201.
	a.openPortsManagerModal()
	if a.modal == nil {
		t.Fatal("expected Ports Manager modal")
	}
	triggeredModal := false
	for _, it := range a.modal.Items {
		if strings.Contains(it.Label, "[::1]:4201") && it.Action != nil {
			it.Action()
			triggeredModal = true
			break
		}
	}
	if !triggeredModal {
		t.Fatalf("expected detected item for [::1]:4201 in Ports Manager modal, got %+v", a.modal.Items)
	}

	finalTargets := map[string]bool{}
	for _, f := range a.forwardedPorts() {
		finalTargets[remoteEndpointKey(f.Spec.RemoteHost, f.Spec.RemotePort)] = true
	}
	if !finalTargets["10.0.0.9:4200"] {
		t.Fatalf("sidebar action did not forward concrete bind address 10.0.0.9:4200; got %+v", a.forwardedPorts())
	}
	if !finalTargets["::1:4201"] {
		t.Fatalf("ports manager modal did not forward IPv6 wildcard :::4201 to ::1:4201; got %+v", a.forwardedPorts())
	}
}

type captureSpecWatcher struct {
	events chan workspace.WatchBatch
	specs  []workspace.WatchSyncSpec
}

func (w *captureSpecWatcher) SyncDirs(dirs []string) (int, bool) {
	w.specs = append(w.specs, workspace.WatchSyncSpec{Dirs: dirs})
	return len(dirs), false
}
func (w *captureSpecWatcher) SyncSpec(spec workspace.WatchSyncSpec) (int, bool) {
	w.specs = append(w.specs, spec)
	return len(spec.Dirs), false
}
func (w *captureSpecWatcher) SetStatusListener(func(workspace.WatcherStatus)) {}
func (w *captureSpecWatcher) Events() <-chan workspace.WatchBatch             { return w.events }
func (w *captureSpecWatcher) Close() error                                    { return nil }

func TestRemoteWatcherGitRootSkipsLocalSymlinkEval(t *testing.T) {
	_, dial := startUIRemoteServer(t)

	// Create a local symlink whose path matches the remote git.Root, pointing to
	// a completely different local target. Client must NOT evaluate this local
	// symlink when sending GitRoot to the remote server.
	tmp := t.TempDir()
	localTarget := filepath.Join(tmp, "local-different-target")
	localLink := filepath.Join(tmp, "shared-repo-path")
	if err := os.MkdirAll(localTarget, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(localTarget, localLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable on Windows: %v", err)
		}
		t.Fatal(err)
	}

	localDir := t.TempDir()
	remoteDir := t.TempDir()
	cfg := config.Default()
	cfg.RestoreSession = false

	a, err := New(newRemoteTestScreen(t, 120, 32), cfg, localDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	rb := dial()
	a.activateRemoteBackend(rb, sshcfg.Target{Host: "devbox", Path: remoteDir}, true)
	a.closeWorkspaceWatcher()

	capW := &captureSpecWatcher{events: make(chan workspace.WatchBatch, 1)}
	a.watcher = capW
	a.watcherBackend = rb
	a.git.Root = localLink

	a.syncWatchDirs()
	if len(capW.specs) == 0 {
		t.Fatal("expected syncWatchDirs to call SyncSpec")
	}
	gotGitRoot := capW.specs[len(capW.specs)-1].GitRoot
	wantRoot := a.pathClean(localLink)
	if gotGitRoot != wantRoot {
		t.Fatalf("remote syncWatchDirs resolved local symlink! got GitRoot=%q, want %q (local target was %q)",
			gotGitRoot, wantRoot, localTarget)
	}
	if gotResolved := a.resolvedGitRoot(); gotResolved != wantRoot {
		t.Fatalf("remote resolvedGitRoot() evaluated local symlink: got %q, want %q", gotResolved, wantRoot)
	}
	if rel, ok := a.repoRelPath(a.pathJoin(wantRoot, "pkg", "main.go")); !ok || rel != "pkg/main.go" {
		t.Fatalf("remote repoRelPath failed: rel=%q ok=%v", rel, ok)
	}

	// Verify literal backslashes in POSIX remote paths are preserved verbatim
	// (tested explicitly against a POSIX/Linux remote target on all host OSes).
	posixCtx, posixCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer posixCancel()
	cConn, sConn := net.Pipe()
	srvMux := mux.NewServer(sConn)
	defer srvMux.Close()
	h := jsonrpc2.HandlerWithError(func(_ context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case protocol.MethodAuthHello:
			return protocol.AuthHelloResult{
				ProtocolVersion: protocol.ProtocolVersion,
				ServerVersion:   "0.5.8-posix",
				OS:              "linux",
				Arch:            "amd64",
				Home:            "/home/u",
				PID:             12,
				Capabilities:    []string{protocol.CapWatchV1},
			}, nil
		default:
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unsupported: " + req.Method}
		}
	})
	_ = jsonrpc2.NewConn(posixCtx, jsonrpc2.NewBufferedStream(srvMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), h, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))
	rbPOSIX, err := sshclient.NewRemoteBackendFromConn(posixCtx, cConn, "tok", "0.5.8-posix", workspace.Target{Host: "linuxbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rbPOSIX.Close()
	a.ws = rbPOSIX
	defer func() { _ = rb.Close() }()
	a.root = `/srv/team\repo`
	a.watcher = capW
	a.watcherBackend = rbPOSIX
	a.git.Root = `/srv/team\repo`
	if got := a.resolvedGitRoot(); got != `/srv/team\repo` {
		t.Fatalf("remote resolvedGitRoot corrupted literal backslash: got %q", got)
	}
	if rel, ok := a.repoRelPath(`/srv/team\repo/pkg/file\name.go`); !ok || rel != `pkg/file\name.go` {
		t.Fatalf("remote repoRelPath corrupted literal backslash: rel=%q ok=%v", rel, ok)
	}
	a.syncWatchDirs()
	if got := capW.specs[len(capW.specs)-1].GitRoot; got != `/srv/team\repo` {
		t.Fatalf("remote syncWatchDirs corrupted literal backslash in GitRoot: got %q", got)
	}
}

func TestAutoForwardRevokedWhenEndpointOwnerChangesOnRefresh(t *testing.T) {
	_, dial := startUIRemoteServer(t)
	localDir := t.TempDir()
	remoteDir := t.TempDir()
	cfg := config.Default()
	cfg.RestoreSession = false
	cfg.SSH.AutoForwardPorts = "auto"

	a, err := New(newRemoteTestScreen(t, 120, 32), cfg, localDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	rb := dial()
	a.activateRemoteBackend(rb, sshcfg.Target{Host: "devbox", Path: remoteDir}, true)
	a.ensureRemote().initialDetectSeeded = true

	uidSelf := 1000
	uidOther := 1001

	// 1. Concrete foreign bind on 127.0.0.1:4500 must block auto-forwarding a
	//    self-owned wildcard 0.0.0.0:4500 (since dialing 127.0.0.1 hits foreign).
	a.handleNewlyDetectedPorts(rb, []workspace.RemoteListeningPort{
		{Port: 4500, BindAddress: "127.0.0.1", Protocol: "tcp", UID: &uidOther, OwnedBySelf: false},
		{Port: 4500, BindAddress: "0.0.0.0", Protocol: "tcp", PID: 10, UID: &uidSelf, Process: "wild-self", OwnedBySelf: true},
		{Port: 4501, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 11, UID: &uidSelf, Process: "my-app", OwnedBySelf: true},
	})
	fwds := a.forwardedPorts()
	if len(fwds) != 1 || fwds[0].Spec.RemotePort != 4501 || fwds[0].Spec.Source != workspace.PortSourceAuto {
		t.Fatalf("expected only self-owned 127.0.0.1:4501 to be auto-forwarded, got %+v", fwds)
	}

	// Also add an explicit manual forward on port 4502 that must NOT be revoked by owner changes.
	if _, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: 4502,
		Source:     workspace.PortSourceManual,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Next detection snapshot reports 127.0.0.1:4501 now owned by another UID.
	//    The auto-forward rule on 4501 must be immediately deactivated while the
	//    manual rule on 4502 stays active.
	a.handleNewlyDetectedPorts(rb, []workspace.RemoteListeningPort{
		{Port: 4501, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 99, UID: &uidOther, Process: "other-app", OwnedBySelf: false},
		{Port: 4502, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 99, UID: &uidOther, Process: "other-manual", OwnedBySelf: false},
	})
	fwdsAfter := a.forwardedPorts()
	if len(fwdsAfter) != 1 || fwdsAfter[0].Spec.RemotePort != 4502 || fwdsAfter[0].Spec.Source != workspace.PortSourceManual {
		t.Fatalf("expected auto-forward on 4501 to be revoked while manual 4502 stays active, got %+v", fwdsAfter)
	}
}

func TestAutoForwardFallsBackToNotifyWhenServerLacksOwnerCheckCap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cConn, sConn := net.Pipe()
	srvMux := mux.NewServer(sConn)
	defer srvMux.Close()
	h := jsonrpc2.HandlerWithError(func(_ context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case protocol.MethodAuthHello:
			return protocol.AuthHelloResult{
				ProtocolVersion: protocol.ProtocolVersion,
				ServerVersion:   "0.5.8-no-owner",
				OS:              "freebsd",
				Arch:            "amd64",
				Home:            "/home/u",
				PID:             11,
				// Advertises port detection & dial, but NOT CapNetDialOwnerV1.
				Capabilities: []string{protocol.CapNetDialV1, protocol.CapNetPortsV1},
			}, nil
		case protocol.MethodFSStat:
			return workspace.FileInfo{Name: "proj", IsDir: true}, nil
		}
		return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown: " + req.Method}
	})
	_ = jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(srvMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), h, jsonrpc2.SetLogger(log.New(io.Discard, "", 0)))

	rb, err := sshclient.NewRemoteBackendFromConn(ctx, cConn, "tok", "0.5.8", workspace.Target{Host: "bsdbox", DisplayHost: "bsdbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	localDir := t.TempDir()
	cfg := config.Default()
	cfg.RestoreSession = false
	cfg.SSH.AutoForwardPorts = "auto"

	a, err := New(newRemoteTestScreen(t, 120, 32), cfg, localDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	a.activateRemoteBackend(rb, sshcfg.Target{Host: "bsdbox", Path: "/home/u/proj"}, true)
	a.ensureRemote().initialDetectSeeded = true
	a.message = ""

	uidSelf := 1000
	a.handleNewlyDetectedPorts(rb, []workspace.RemoteListeningPort{
		{Port: 4600, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 20, UID: &uidSelf, Process: "vite", OwnedBySelf: true},
	})
	if len(a.forwardedPorts()) != 0 {
		t.Fatalf("expected auto-forwarding to be skipped without %s, got %+v", protocol.CapNetDialOwnerV1, a.forwardedPorts())
	}
	if !strings.Contains(a.message, "Detected remote port :4600") {
		t.Fatalf("expected notification fallback when owner verification unavailable, got message=%q", a.message)
	}
}
