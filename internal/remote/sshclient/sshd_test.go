//go:build unix

package sshclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/terminal"
	"sunbook/internal/workspace"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func findSSHDBinary() string {
	if p, err := exec.LookPath("sshd"); err == nil {
		return p
	}
	for _, cand := range []string{
		"/usr/sbin/sshd",
		"/sbin/sshd",
		"/usr/local/sbin/sshd",
		"/opt/homebrew/sbin/sshd",
	} {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Mode()&0111 != 0 {
			return cand
		}
	}
	return ""
}

func reserveLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot bind loopback TCP port for real sshd smoke test: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestRealSSHDBootstrapAttachAndReconnect(t *testing.T) {
	sshdBin := findSSHDBinary()
	if sshdBin == "" {
		t.Skip("sshd binary not found")
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client binary not found")
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen binary not found")
	}
	curUser, err := user.Current()
	if err != nil || strings.TrimSpace(curUser.Username) == "" {
		t.Skipf("cannot determine current user: %v", err)
	}
	repoRoot := findSunBookSourceRoot("")
	if repoRoot == "" {
		t.Skip("sunbook source root not found")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// Use /tmp so Unix sockets stay well below macOS's 104-byte sun_path limit.
	workDir, err := os.MkdirTemp("/tmp", "sb-sshd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })

	remoteHome := filepath.Join(workDir, "remote home")
	remoteTmp := filepath.Join(workDir, "rtmp")
	if err := os.MkdirAll(remoteHome, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(remoteTmp, 0755); err != nil {
		t.Fatal(err)
	}

	// Build a real sunbook binary with a unique test build ID.
	buildTag := "realsshd-" + randomNonce()[:8]
	serverID := "0.4.0-" + buildTag
	builtBin := filepath.Join(workDir, "sunbook")
	buildCmd := exec.CommandContext(ctx, "go", "build", "-ldflags", "-X main.version=0.4.0 -X main.buildID="+buildTag, "-o", builtBin, "./cmd/sunbook")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build sunbook failed: %s (%v)", string(out), err)
	}

	// Generate ephemeral ED25519 host and client keys.
	hostKey := filepath.Join(workDir, "host_ed25519_key")
	clientKey := filepath.Join(workDir, "client_ed25519_key")
	for _, keyPath := range []string{hostKey, clientKey} {
		cmd := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", keyPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen %s failed: %s (%v)", keyPath, string(out), err)
		}
	}

	clientPub, err := os.ReadFile(clientKey + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	authKeys := filepath.Join(workDir, "authorized_keys")
	if err := os.WriteFile(authKeys, clientPub, 0600); err != nil {
		t.Fatal(err)
	}

	hostPub, err := os.ReadFile(hostKey + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	port := reserveLoopbackPort(t)
	knownHosts := filepath.Join(workDir, "known_hosts")
	knownEntry := fmt.Sprintf("[127.0.0.1]:%d %s\n", port, strings.TrimSpace(string(hostPub)))
	if err := os.WriteFile(knownHosts, []byte(knownEntry), 0600); err != nil {
		t.Fatal(err)
	}

	sshdConfigPath := filepath.Join(workDir, "sshd_config")
	sshdConfig := fmt.Sprintf(`Port %d
ListenAddress 127.0.0.1
HostKey %s
PidFile %s
AuthorizedKeysFile %s
StrictModes no
UsePAM no
UseDNS no
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
PermitRootLogin no
AllowUsers %s
SetEnv "HOME=%s" "TMPDIR=%s"
`, port, hostKey, filepath.Join(workDir, "sshd.pid"), authKeys, curUser.Username, remoteHome, remoteTmp)
	if err := os.WriteFile(sshdConfigPath, []byte(sshdConfig), 0600); err != nil {
		t.Fatal(err)
	}

	var sshdErr syncBuffer
	sshdCmd := exec.Command(sshdBin, "-D", "-e", "-f", sshdConfigPath)
	sshdCmd.Stderr = &sshdErr
	if err := sshdCmd.Start(); err != nil {
		t.Fatalf("failed to start real sshd: %v", err)
	}
	sshdDone := make(chan error, 1)
	go func() { sshdDone <- sshdCmd.Wait() }()
	t.Cleanup(func() {
		if sshdCmd.Process != nil {
			_ = sshdCmd.Process.Kill()
		}
		select {
		case <-sshdDone:
		case <-time.After(3 * time.Second):
		}
	})

	// Wait for real sshd to accept TCP connections on loopback.
	readyDeadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-sshdDone:
			t.Fatalf("real sshd exited prematurely (%v):\n%s", err, sshdErr.String())
		default:
		}
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 150*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			break
		}
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skipf("loopback TCP connect blocked by environment: %v", err)
		}
		if time.Now().After(readyDeadline) {
			t.Fatalf("timed out waiting for real sshd on 127.0.0.1:%d; stderr:\n%s", port, sshdErr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Client ssh_config pointing to our real local sshd with strict host-key verification.
	hostAlias := "realsshd-" + buildTag
	sshClientConfigPath := filepath.Join(workDir, "ssh_config")
	sshClientConfig := fmt.Sprintf(`Host %s
  HostName 127.0.0.1
  Port %d
  User %s
  IdentityFile %s
  IdentitiesOnly yes
  StrictHostKeyChecking yes
  UserKnownHostsFile %s
  GlobalKnownHostsFile /dev/null
  LogLevel ERROR
`, hostAlias, port, curUser.Username, clientKey, knownHosts)
	if err := os.WriteFile(sshClientConfigPath, []byte(sshClientConfig), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.SSH.ConfigFile = sshClientConfigPath
	cfg.SSH.ServerDownload = "local"
	useCtrl := true
	cfg.SSH.UseControlMaster = &useCtrl

	opts := ConnectOptions{
		Target:        sshcfg.Target{Host: hostAlias},
		Config:        cfg,
		Version:       "0.4.0",
		RawBuildID:    buildTag,
		ServerBuildID: serverID,
		Executable:    builtBin,
		CacheDir:      filepath.Join(workDir, "cache"),
	}

	// Belt-and-suspenders cleanup (LIFO: runs BEFORE sshd is killed and workDir is removed):
	// stop the test daemon, shut down any ControlMaster socket, and clean up build dir.
	t.Cleanup(func() {
		kctx, kcancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer kcancel()
		_ = KillRemoteServer(kctx, opts)
		if ctlSock := newSSHRunner(opts, nil).controlSock; ctlSock != "" {
			_ = exec.CommandContext(kctx, "ssh", "-F", sshClientConfigPath, "-O", "exit", "-o", "ControlPath="+ctlSock, hostAlias).Run()
			_ = os.Remove(ctlSock)
		}
		if curUser.HomeDir != "" {
			_ = os.RemoveAll(filepath.Join(curUser.HomeDir, ".sunbook-server", "bin", serverID))
		}
	})

	// 1. Bootstrap, deploy binary over real sshd, start remote server, and attach.
	rb, err := Connect(ctx, opts)
	if err != nil {
		t.Fatalf("Connect over real sshd failed: %v\nsshd stderr:\n%s", err, sshdErr.String())
	}
	defer rb.Close()

	pid1 := rb.Target().ServerPID
	if pid1 <= 0 {
		t.Fatalf("expected valid remote server PID, got %d", pid1)
	}
	if rb.ConnState() != workspace.StateConnected {
		t.Fatalf("expected StateConnected, got %v", rb.ConnState())
	}

	// Verify deployed binary exists under the remote home reported by bootstrap.
	effectiveHome := rb.Target().Home
	if effectiveHome == "" {
		t.Fatal("expected non-empty remote home from real sshd bootstrap")
	}
	t.Logf("real sshd bootstrap effectiveHome=%q (requested SetEnv HOME=%q)", effectiveHome, remoteHome)
	deployedBin := filepath.Join(effectiveHome, ".sunbook-server", "bin", serverID, "sunbook")
	if _, err := os.Stat(deployedBin); err != nil {
		t.Fatalf("expected deployed server binary at %s: %v", deployedBin, err)
	}

	// 2. Exercise filesystem RPCs over the real OpenSSH --server-attach tunnel.
	remoteFile := filepath.Join(remoteHome, "real-sshd-check.txt")
	if err := rb.CreateFile(ctx, remoteFile); err != nil {
		t.Fatalf("remote CreateFile over real sshd failed: %v", err)
	}
	if st, err := rb.Stat(ctx, remoteFile); err != nil || !st.IsRegular {
		t.Fatalf("remote Stat over real sshd failed: st=%+v err=%v", st, err)
	}

	// 3. Exercise a short-lived remote PTY command over real sshd and ensure output
	// arrives before exit EOF (end-to-end check for mux data-before-close).
	var ptyMu = make(chan struct{}, 1)
	var ptyBuf bytes.Buffer
	ptyDone := make(chan struct{})
	sess, err := rb.StartTerminal(ctx, "/bin/sh", remoteHome, 80, 24, func(data []byte) {
		ptyMu <- struct{}{}
		ptyBuf.Write(data)
		<-ptyMu
	}, func(error) {
		close(ptyDone)
	})
	if err != nil {
		t.Fatalf("StartTerminal over real sshd failed: %v", err)
	}
	if err := sess.SendInput("echo REAL_SSHD_PTY_OK; exit", terminal.InputOptions{Submit: true}); err != nil {
		t.Fatalf("PTY SendInput failed: %v", err)
	}
	select {
	case <-ptyDone:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for remote PTY exit; output so far: %q", ptyBuf.String())
	}
	ptyMu <- struct{}{}
	ptyOutput := ptyBuf.String()
	<-ptyMu
	if !strings.Contains(ptyOutput, "REAL_SSHD_PTY_OK") {
		t.Fatalf("remote PTY dropped output on exit: got %q", ptyOutput)
	}
	sess.Close()

	// 4. Manual reconnect while healthy: must reuse the SAME daemon PID and retire the old mux.
	rb.mu.RLock()
	muxBefore := rb.muxSess
	rb.mu.RUnlock()
	if err := rb.Reconnect(ctx); err != nil {
		t.Fatalf("manual Reconnect over real sshd failed: %v\nlogs:\n%s", err, rb.Logs())
	}
	if rb.Target().ServerPID != pid1 {
		t.Fatalf("expected Reconnect to reuse daemon PID %d, got %d", pid1, rb.Target().ServerPID)
	}
	select {
	case <-muxBefore.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("previous mux session did not terminate after Reconnect over real sshd")
	}

	// 5. Forced transport drop: close the active mux and verify automatic reconnect recovers.
	rb.reconnectDelays = []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond}
	rb.mu.RLock()
	muxToDrop := rb.muxSess
	rb.mu.RUnlock()
	_ = muxToDrop.Close()

	reconnDeadline := time.Now().Add(15 * time.Second)
	for {
		rb.mu.RLock()
		curMux := rb.muxSess
		curState := rb.state
		rb.mu.RUnlock()
		if curState == workspace.StateConnected && curMux != nil && curMux != muxToDrop {
			break
		}
		if time.Now().After(reconnDeadline) {
			t.Fatalf("auto-reconnect over real sshd did not recover; state=%v logs:\n%s\nsshd stderr:\n%s", curState, rb.Logs(), sshdErr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if rb.Target().ServerPID != pid1 {
		t.Fatalf("expected auto-reconnect to reuse daemon PID %d, got %d", pid1, rb.Target().ServerPID)
	}
	if _, err := rb.Stat(ctx, remoteFile); err != nil {
		t.Fatalf("remote Stat failed after auto-reconnect over real sshd: %v", err)
	}
	_ = rb.Close()

	// 6. Second fresh Connect over real sshd reuses cached binary and running daemon PID.
	rb2, err := Connect(ctx, opts)
	if err != nil {
		t.Fatalf("second Connect over real sshd failed: %v", err)
	}
	if rb2.Target().ServerPID != pid1 {
		t.Fatalf("expected second Connect to reuse daemon PID %d, got %d", pid1, rb2.Target().ServerPID)
	}
	_ = rb2.Close()

	// 7. KillRemoteServer terminates the remote daemon cleanly over real sshd.
	if err := KillRemoteServer(ctx, opts); err != nil {
		t.Fatalf("KillRemoteServer over real sshd failed: %v", err)
	}
}

func TestRealSSHDRemoteWatcherAndPortForwardingReconnect(t *testing.T) {
	sshdBin := findSSHDBinary()
	if sshdBin == "" {
		t.Skip("sshd binary not found")
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh client binary not found")
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen binary not found")
	}
	curUser, err := user.Current()
	if err != nil || strings.TrimSpace(curUser.Username) == "" {
		t.Skipf("cannot determine current user: %v", err)
	}
	repoRoot := findSunBookSourceRoot("")
	if repoRoot == "" {
		t.Skip("sunbook source root not found")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	workDir, err := os.MkdirTemp("/tmp", "sb-sshd-wp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })

	remoteHome := filepath.Join(workDir, "remote-home")
	remoteTmp := filepath.Join(workDir, "rtmp")
	if err := os.MkdirAll(remoteHome, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(remoteTmp, 0755); err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(remoteHome); err == nil {
		remoteHome = real
	}

	buildTag := "realsshdwp-" + randomNonce()[:8]
	serverID := "0.5.8-" + buildTag
	builtBin := filepath.Join(workDir, "sunbook")
	buildCmd := exec.CommandContext(ctx, "go", "build", "-ldflags", "-X main.version=0.5.8 -X main.buildID="+buildTag, "-o", builtBin, "./cmd/sunbook")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build sunbook failed: %s (%v)", string(out), err)
	}

	hostKey := filepath.Join(workDir, "host_ed25519_key")
	clientKey := filepath.Join(workDir, "client_ed25519_key")
	for _, keyPath := range []string{hostKey, clientKey} {
		cmd := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", keyPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen %s failed: %s (%v)", keyPath, string(out), err)
		}
	}
	clientPub, err := os.ReadFile(clientKey + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	authKeys := filepath.Join(workDir, "authorized_keys")
	if err := os.WriteFile(authKeys, clientPub, 0600); err != nil {
		t.Fatal(err)
	}
	hostPub, err := os.ReadFile(hostKey + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	port := reserveLoopbackPort(t)
	knownHosts := filepath.Join(workDir, "known_hosts")
	knownEntry := fmt.Sprintf("[127.0.0.1]:%d %s\n", port, strings.TrimSpace(string(hostPub)))
	if err := os.WriteFile(knownHosts, []byte(knownEntry), 0600); err != nil {
		t.Fatal(err)
	}

	sshdConfigPath := filepath.Join(workDir, "sshd_config")
	sshdConfig := fmt.Sprintf(`Port %d
ListenAddress 127.0.0.1
HostKey %s
PidFile %s
AuthorizedKeysFile %s
StrictModes no
UsePAM no
UseDNS no
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
PermitRootLogin no
AllowUsers %s
AllowTcpForwarding no
SetEnv "HOME=%s" "TMPDIR=%s"
`, port, hostKey, filepath.Join(workDir, "sshd.pid"), authKeys, curUser.Username, remoteHome, remoteTmp)
	if err := os.WriteFile(sshdConfigPath, []byte(sshdConfig), 0600); err != nil {
		t.Fatal(err)
	}

	var sshdErr syncBuffer
	sshdCmd := exec.Command(sshdBin, "-D", "-e", "-f", sshdConfigPath)
	sshdCmd.Stderr = &sshdErr
	if err := sshdCmd.Start(); err != nil {
		t.Fatalf("failed to start real sshd: %v", err)
	}
	sshdDone := make(chan error, 1)
	go func() { sshdDone <- sshdCmd.Wait() }()
	t.Cleanup(func() {
		if sshdCmd.Process != nil {
			_ = sshdCmd.Process.Kill()
		}
		select {
		case <-sshdDone:
		case <-time.After(3 * time.Second):
		}
	})

	readyDeadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-sshdDone:
			t.Fatalf("real sshd exited prematurely (%v):\n%s", err, sshdErr.String())
		default:
		}
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 150*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			break
		}
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skipf("loopback TCP connect blocked by environment: %v", err)
		}
		if time.Now().After(readyDeadline) {
			t.Fatalf("timed out waiting for real sshd; stderr:\n%s", sshdErr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	hostAlias := "realsshdwp-" + buildTag
	sshClientConfigPath := filepath.Join(workDir, "ssh_config")
	sshClientConfig := fmt.Sprintf(`Host %s
  HostName 127.0.0.1
  Port %d
  User %s
  IdentityFile %s
  IdentitiesOnly yes
  StrictHostKeyChecking yes
  UserKnownHostsFile %s
  GlobalKnownHostsFile /dev/null
  LogLevel ERROR
`, hostAlias, port, curUser.Username, clientKey, knownHosts)
	if err := os.WriteFile(sshClientConfigPath, []byte(sshClientConfig), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.SSH.ConfigFile = sshClientConfigPath
	cfg.SSH.ServerDownload = "local"
	useCtrl := true
	cfg.SSH.UseControlMaster = &useCtrl

	opts := ConnectOptions{
		Target:        sshcfg.Target{Host: hostAlias},
		Config:        cfg,
		Version:       "0.5.8",
		RawBuildID:    buildTag,
		ServerBuildID: serverID,
		Executable:    builtBin,
		CacheDir:      filepath.Join(workDir, "cache"),
	}
	t.Cleanup(func() {
		kctx, kcancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer kcancel()
		_ = KillRemoteServer(kctx, opts)
		if ctlSock := newSSHRunner(opts, nil).controlSock; ctlSock != "" {
			_ = exec.CommandContext(kctx, "ssh", "-F", sshClientConfigPath, "-O", "exit", "-o", "ControlPath="+ctlSock, hostAlias).Run()
			_ = os.Remove(ctlSock)
		}
		if curUser.HomeDir != "" {
			_ = os.RemoveAll(filepath.Join(curUser.HomeDir, ".sunbook-server", "bin", serverID))
		}
	})

	// 1. Connect over real sshd (note AllowTcpForwarding no in sshd_config!).
	rb, err := Connect(ctx, opts)
	if err != nil {
		t.Fatalf("Connect over real sshd failed: %v\nsshd stderr:\n%s", err, sshdErr.String())
	}
	defer rb.Close()

	pid1 := rb.Target().ServerPID
	if !rb.SupportsCapability(protocol.CapWatchV1) || !rb.SupportsCapability(protocol.CapNetDialV1) || !rb.SupportsCapability(protocol.CapNetPortsV1) {
		t.Fatalf("expected watch/net.dial/net.ports capabilities over real sshd, got %+v", rb.Target().Capabilities)
	}

	// 2. Remote Watcher over real sshd: live file create arrives with Kind annotation.
	wRaw, err := rb.NewWatcher()
	if err != nil || wRaw == nil {
		t.Fatalf("NewWatcher over real sshd failed: (%v, %v)", wRaw, err)
	}
	defer wRaw.Close()
	sw := wRaw.(workspace.SpecWatcher)
	healthyCh := make(chan struct{}, 2)
	sw.SetStatusListener(func(st workspace.WatcherStatus) {
		if !st.Degraded && st.Watched > 0 {
			select {
			case healthyCh <- struct{}{}:
			default:
			}
		}
	})
	sw.SyncSpec(workspace.WatchSyncSpec{PriorityDirs: []string{remoteHome}, Dirs: []string{remoteHome}})
	select {
	case <-healthyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for RemoteWatcher healthy sync over real sshd")
	}

	watchedFile := filepath.Join(remoteHome, "watched-sshd.txt")
	if err := os.WriteFile(watchedFile, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	gotWatched := false
	deadline := time.Now().Add(5 * time.Second)
	for !gotWatched && time.Now().Before(deadline) {
		select {
		case batch := <-wRaw.Events():
			for _, ev := range batch.Events {
				if ev.Path == watchedFile && ev.Kind == workspace.WatchEntryRegular {
					gotWatched = true
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !gotWatched {
		t.Fatalf("expected WatchEntryRegular event for %s over real sshd", watchedFile)
	}

	// 3. Port Forwarding + Remote Port Probing over real sshd (works despite AllowTcpForwarding no).
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("REAL_SSHD_PORT_OK:" + r.URL.Path))
	}))
	defer httpSrv.Close()
	remoteHTTPPort := httpSrv.Listener.Addr().(*net.TCPAddr).Port

	snap, err := rb.ListRemoteListeningPorts(ctx, true)
	if err != nil {
		t.Fatalf("ListRemoteListeningPorts over real sshd failed: %v", err)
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
			t.Fatalf("expected remote HTTP port %d in real sshd probe: %+v", remoteHTTPPort, snap.Ports)
		}
	}

	fwd, err := rb.ForwardPort(workspace.PortForwardSpec{
		RemoteHost: "127.0.0.1",
		RemotePort: remoteHTTPPort,
		Label:      "SSHD HTTP",
	})
	if err != nil {
		t.Fatalf("ForwardPort over real sshd failed: %v", err)
	}
	savedLocalPort := fwd.ActualLocalPort
	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Get(fmt.Sprintf("http://127.0.0.1:%d/before", savedLocalPort))
	if err != nil {
		t.Fatalf("forwarded HTTP GET before reconnect failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "REAL_SSHD_PORT_OK:/before" {
		t.Fatalf("unexpected pre-reconnect body: %q", string(body))
	}

	// 4. Forced transport drop: auto-reconnect must recover BOTH RemoteWatcher and the exact same local port.
	rb.reconnectDelays = []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond}
	rb.mu.RLock()
	muxToDrop := rb.muxSess
	rb.mu.RUnlock()
	_ = muxToDrop.Close()

	reconnDeadline := time.Now().Add(15 * time.Second)
	for {
		rb.mu.RLock()
		curMux := rb.muxSess
		curState := rb.state
		rb.mu.RUnlock()
		if curState == workspace.StateConnected && curMux != nil && curMux != muxToDrop {
			break
		}
		if time.Now().After(reconnDeadline) {
			t.Fatalf("auto-reconnect over real sshd did not recover; state=%v logs:\n%s", curState, rb.Logs())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if rb.Target().ServerPID != pid1 {
		t.Fatalf("expected auto-reconnect to reuse daemon PID %d, got %d", pid1, rb.Target().ServerPID)
	}

	// 4a. RemoteWatcher must emit synthetic Overflow and resume delivering live events.
	gotOverflow := false
	deadline = time.Now().Add(5 * time.Second)
	for !gotOverflow && time.Now().Before(deadline) {
		select {
		case batch := <-wRaw.Events():
			if batch.Overflow {
				gotOverflow = true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !gotOverflow {
		t.Fatal("expected RemoteWatcher synthetic Overflow after real sshd auto-reconnect")
	}

	afterFile := filepath.Join(remoteHome, "after-reconnect-sshd.txt")
	if err := os.WriteFile(afterFile, []byte("recovered"), 0644); err != nil {
		t.Fatal(err)
	}
	gotAfter := false
	deadline = time.Now().Add(5 * time.Second)
	for !gotAfter && time.Now().Before(deadline) {
		select {
		case batch := <-wRaw.Events():
			for _, ev := range batch.Events {
				if ev.Path == afterFile {
					gotAfter = true
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !gotAfter {
		t.Fatalf("expected RemoteWatcher event for %s after real sshd auto-reconnect", afterFile)
	}

	// 4b. Forwarded port must still be bound on savedLocalPort and serve HTTP traffic cleanly.
	resp2, err := httpClient.Get(fmt.Sprintf("http://127.0.0.1:%d/after", savedLocalPort))
	if err != nil {
		t.Fatalf("forwarded HTTP GET after real sshd auto-reconnect failed: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if string(body2) != "REAL_SSHD_PORT_OK:/after" {
		t.Fatalf("unexpected post-reconnect body: %q", string(body2))
	}

	// 5. Close releases local port immediately and KillRemoteServer cleans up daemon.
	_ = rb.Close()
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", savedLocalPort))
	if err != nil {
		t.Fatalf("local forwarded port %d was not released on Close: %v", savedLocalPort, err)
	}
	_ = ln.Close()

	if err := KillRemoteServer(ctx, opts); err != nil {
		t.Fatalf("KillRemoteServer over real sshd failed: %v", err)
	}
}
