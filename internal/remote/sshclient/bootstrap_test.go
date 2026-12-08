package sshclient

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/workspace"
)

func TestParseBootstrapOutputIgnoresNoisyMOTD(t *testing.T) {
	nonce := "abc12345"
	raw := `
Welcome to Ubuntu 24.04 LTS!
*** System restart required ***
STATUS=GARBAGE_FROM_BASHRC
SUNBOOK_BOOTSTRAP_BEGIN_abc12345
STATUS=READY
OS=linux
ARCH=amd64
HOME=/home/alice
SHELL=/bin/bash
BIN=/home/alice/.sunbook-server/bin/0.4.0/sunbook
SOCKET=/home/alice/.sunbook-server/run/s-deadbeef.sock
TOKEN=0123456789abcdef
PID=4242
SUNBOOK_BOOTSTRAP_END_abc12345
Logout banner
`
	res, err := parseBootstrapOutput(raw, nonce)
	if err != nil {
		t.Fatalf("parseBootstrapOutput failed: %v", err)
	}
	if res.Status != "READY" || res.OS != "linux" || res.Arch != "amd64" || res.Home != "/home/alice" || res.PID != 4242 || res.Token != "0123456789abcdef" {
		t.Fatalf("unexpected bootstrap result: %+v", res)
	}
}

func TestParseSHA256Sums(t *testing.T) {
	sums := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  sunbook_0.4.0_linux_amd64.tar.gz\n" +
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa *sunbook_0.4.0_darwin_arm64.tar.gz\n"
	if got := parseSHA256Sums(sums, "sunbook_0.4.0_linux_amd64.tar.gz"); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("unexpected linux hash: %q", got)
	}
	if got := parseSHA256Sums(sums, "sunbook_0.4.0_darwin_arm64.tar.gz"); got != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("unexpected darwin hash: %q", got)
	}
	if got := parseSHA256Sums(sums, "missing.tar.gz"); got != "" {
		t.Fatalf("expected empty hash for missing file, got %q", got)
	}
}

func TestMockSSHFullBootstrapDeployAttachReuseAndKill(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mock ssh script test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Build the real sunbook binary into a temp directory.
	binDir := t.TempDir()
	builtBin := filepath.Join(binDir, "sunbook")
	repoRoot := findSunBookSourceRoot("")
	if repoRoot == "" {
		t.Skip("sunbook source root not found")
	}
	buildTag := "testmock-" + randomNonce()[:8]
	expectedServerID := "0.4.0-" + buildTag
	buildCmd := exec.CommandContext(ctx, "go", "build", "-ldflags", "-X main.version=0.4.0 -X main.buildID="+buildTag, "-o", builtBin, "./cmd/sunbook")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build sunbook failed: %s (%v)", string(out), err)
	}
	idOut, err := exec.CommandContext(ctx, builtBin, "--server-id").Output()
	if err != nil {
		t.Fatalf("sunbook --server-id failed: %v", err)
	}
	serverID := strings.TrimSpace(string(idOut))
	if serverID != expectedServerID {
		t.Fatalf("unexpected server-id: %q (want %q)", serverID, expectedServerID)
	}

	// Create an isolated fake remote HOME (with a space to exercise shell quoting)
	// & TMPDIR so ~/.sunbook-server stays inside temp dir.
	remoteHomeBase, err := os.MkdirTemp("", "sb-rhome-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(remoteHomeBase)
	remoteHome := filepath.Join(remoteHomeBase, "remote home")
	if err := os.MkdirAll(remoteHome, 0755); err != nil {
		t.Fatal(err)
	}
	remoteTmp, err := os.MkdirTemp("", "sb-rtmp-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(remoteTmp)

	invocationsLog := filepath.Join(binDir, "ssh_calls.log")
	mockSSH := filepath.Join(binDir, "mock-ssh")
	mockScript := `#!/bin/sh
# Parse OpenSSH flags up to "--", skip destination host, then join remaining
# arguments with spaces and invoke /bin/sh -c just like real OpenSSH/sshd.
while [ "$#" -gt 0 ]; do
  case "$1" in
    --) shift; break ;;
    -o|-p|-F) shift 2 ;;
    -T|-A|-q|-v) shift ;;
    -*) shift ;;
    *) break ;;
  esac
done
# Skip destination user@host
if [ "$#" -gt 0 ]; then
  shift
fi
IFS=' '
cmd="$*"
printf '%s\n' "$cmd" >> ` + shellQuote(invocationsLog) + `
export HOME=` + shellQuote(remoteHome) + `
export TMPDIR=` + shellQuote(remoteTmp) + `
exec /bin/sh -c "$cmd"
`
	if err := os.WriteFile(mockSSH, []byte(mockScript), 0755); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.SSH.Binary = mockSSH
	cfg.SSH.ServerDownload = "local"
	f := false
	cfg.SSH.UseControlMaster = &f

	opts := ConnectOptions{
		Target:        sshcfg.Target{Host: "mockbox"},
		Config:        cfg,
		Version:       "0.4.0",
		RawBuildID:    buildTag,
		ServerBuildID: serverID,
		Executable:    builtBin,
		CacheDir:      filepath.Join(binDir, "cache"),
	}

	// 1. First connection: deploys binary via self-upload, starts remote daemon, connects!
	rb1, err := Connect(ctx, opts)
	if err != nil {
		t.Fatalf("first Connect failed: %v", err)
	}
	pid1 := rb1.Target().ServerPID
	if pid1 <= 0 {
		t.Fatalf("expected valid remote server PID, got %d", pid1)
	}

	deployedBin := filepath.Join(remoteHome, ".sunbook-server", "bin", serverID, "sunbook")
	if _, err := os.Stat(deployedBin); err != nil {
		t.Fatalf("expected deployed server binary at %s: %v", deployedBin, err)
	}

	// Exercise RPC over the real mock-ssh --server-attach tunnel.
	remoteFile := filepath.Join(remoteHome, "hello.txt")
	if err := rb1.CreateFile(ctx, remoteFile); err != nil {
		t.Fatalf("remote CreateFile over tunnel failed: %v", err)
	}
	if _, err := rb1.Stat(ctx, remoteFile); err != nil {
		t.Fatalf("remote Stat over tunnel failed: %v", err)
	}

	// Verify reconnect re-attaches to the SAME running server daemon AND retires the old transport.
	rb1.mu.RLock()
	oldMux := rb1.muxSess
	oldRPC := rb1.rpcConn
	rb1.mu.RUnlock()
	if err := rb1.Reconnect(ctx); err != nil {
		t.Fatalf("Reconnect failed: %v", err)
	}
	if rb1.Target().ServerPID != pid1 {
		t.Fatalf("expected Reconnect to reuse PID %d, got %d", pid1, rb1.Target().ServerPID)
	}
	select {
	case <-oldMux.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("previous mux session remained alive after manual Reconnect")
	}
	select {
	case <-oldRPC.DisconnectNotify():
	case <-time.After(3 * time.Second):
		t.Fatal("previous RPC connection remained alive after manual Reconnect")
	}
	_ = rb1.Close()

	// 2. Second connection: reuses both cached binary AND running daemon with zero re-upload.
	callsBefore, _ := os.ReadFile(invocationsLog)
	rb2, err := Connect(ctx, opts)
	if err != nil {
		t.Fatalf("second Connect failed: %v", err)
	}
	defer rb2.Close()
	if rb2.Target().ServerPID != pid1 {
		t.Fatalf("expected second Connect to reuse daemon PID %d, got %d", pid1, rb2.Target().ServerPID)
	}
	callsAfter, _ := os.ReadFile(invocationsLog)
	newCalls := strings.TrimPrefix(string(callsAfter), string(callsBefore))
	if strings.Contains(newCalls, ".sunbook.upload") {
		t.Fatalf("second Connect unexpectedly re-uploaded binary: %s", newCalls)
	}
	_ = rb2.Close()

	// 3. KillRemoteServer stops the remote daemon cleanly.
	if err := KillRemoteServer(ctx, opts); err != nil {
		t.Fatalf("KillRemoteServer failed: %v", err)
	}
}

func TestReconnectRetiresOldTransportAndSerializesConcurrentDisconnect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mock ssh script test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	binDir := t.TempDir()
	builtBin := filepath.Join(binDir, "sunbook")
	repoRoot := findSunBookSourceRoot("")
	if repoRoot == "" {
		t.Skip("sunbook source root not found")
	}
	buildTag := "testreconn-" + randomNonce()[:8]
	serverID := "0.4.0-" + buildTag
	buildCmd := exec.CommandContext(ctx, "go", "build", "-ldflags", "-X main.version=0.4.0 -X main.buildID="+buildTag, "-o", builtBin, "./cmd/sunbook")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build sunbook failed: %s (%v)", string(out), err)
	}

	remoteHome, err := os.MkdirTemp("", "sb-reconn-home-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(remoteHome)
	remoteTmp, err := os.MkdirTemp("/tmp", "sb-rc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(remoteTmp)

	gateFile := filepath.Join(binDir, "attach.gate")
	enteredFile := filepath.Join(binDir, "attach.entered")
	attachLog := filepath.Join(binDir, "attach.log")
	mockSSH := filepath.Join(binDir, "mock-ssh")
	mockScript := `#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    --) shift; break ;;
    -o|-p|-F) shift 2 ;;
    -T|-A|-q|-v) shift ;;
    -*) shift ;;
    *) break ;;
  esac
done
if [ "$#" -gt 0 ]; then
  shift
fi
IFS=' '
cmd="$*"
case "$cmd" in
  *--server-attach*)
    printf '%s\n' "$$" >> ` + shellQuote(attachLog) + `
    if [ -f ` + shellQuote(gateFile) + ` ]; then
      printf '%s\n' "$$" > ` + shellQuote(enteredFile) + `
      while [ -f ` + shellQuote(gateFile) + ` ]; do
        sleep 0.02
      done
    fi
    ;;
esac
export HOME=` + shellQuote(remoteHome) + `
export TMPDIR=` + shellQuote(remoteTmp) + `
exec /bin/sh -c "$cmd"
`
	if err := os.WriteFile(mockSSH, []byte(mockScript), 0755); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.SSH.Binary = mockSSH
	cfg.SSH.ServerDownload = "local"
	f := false
	cfg.SSH.UseControlMaster = &f

	opts := ConnectOptions{
		Target:        sshcfg.Target{Host: "mockbox"},
		Config:        cfg,
		Version:       "0.4.0",
		RawBuildID:    buildTag,
		ServerBuildID: serverID,
		Executable:    builtBin,
		CacheDir:      filepath.Join(binDir, "cache"),
	}
	defer func() {
		kctx, kcancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer kcancel()
		_ = KillRemoteServer(kctx, opts)
	}()

	rb, err := Connect(ctx, opts)
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	defer rb.Close()
	rb.reconnectDelays = []time.Duration{20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond}

	// 1. Manual reconnect while healthy retires the old transport cleanly.
	rb.mu.RLock()
	mux1 := rb.muxSess
	rb.mu.RUnlock()
	if err := rb.Reconnect(ctx); err != nil {
		t.Fatalf("first manual Reconnect failed: %v", err)
	}
	select {
	case <-mux1.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("mux1 was not retired after healthy manual Reconnect")
	}

	// 2. Concurrent disconnect while a manual reconnect is in flight:
	// Pause the replacement attach tunnel at gateFile, close the active mux2
	// so onTransportLost triggers auto reconnectLoop, let auto-reconnect contend
	// on reconnectSem, then release gateFile.
	rb.mu.RLock()
	mux2 := rb.muxSess
	rb.mu.RUnlock()
	if err := os.WriteFile(gateFile, []byte("hold"), 0600); err != nil {
		t.Fatal(err)
	}

	manualErr := make(chan error, 1)
	go func() {
		manualErr <- rb.Reconnect(ctx)
	}()

	// Wait until manual Reconnect has spawned its attach tunnel and hit the gate.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(enteredFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = os.Remove(gateFile)
			t.Fatal("timed out waiting for manual Reconnect to reach attach gate")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Forcefully drop the active transport concurrently and give auto-reconnect
	// time to wake up and block on the serialized reconnect semaphore.
	_ = mux2.Close()
	time.Sleep(80 * time.Millisecond)

	// Release the gate so manual Reconnect completes.
	_ = os.Remove(gateFile)
	if err := <-manualErr; err != nil {
		t.Fatalf("manual Reconnect during concurrent disconnect failed: %v", err)
	}

	// Allow any queued auto-reconnect waiter to observe the restored generation and exit.
	time.Sleep(150 * time.Millisecond)

	rb.mu.RLock()
	mux3 := rb.muxSess
	state := rb.state
	autoActive := rb.autoReconn
	rb.mu.RUnlock()
	if state != workspace.StateConnected || mux3 == nil || mux3 == mux2 {
		t.Fatalf("expected connected replacement transport after concurrent disconnect, state=%v mux3==mux2:%v", state, mux3 == mux2)
	}
	if autoActive {
		t.Fatal("expected auto-reconnect loop to exit after manual reconnect restored transport")
	}

	// Ensure no redundant attach was spawned by auto-reconnect:
	// 1 (initial Connect) + 1 (manual Reconnect #1) + 1 (manual Reconnect #2) = 3.
	rawAttach, _ := os.ReadFile(attachLog)
	lines := strings.Split(strings.TrimSpace(string(rawAttach)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected exactly 3 serialized attach tunnels (no duplicate auto-reconnect), got %d: %v", len(lines), lines)
	}

	// Verify RPC works on the restored transport.
	if _, err := rb.Stat(ctx, remoteHome); err != nil {
		t.Fatalf("Stat failed after concurrent reconnect: %v", err)
	}

	// 3. Concurrent manual Reconnect calls serialize and retire every superseded mux.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = rb.Reconnect(ctx)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent manual Reconnect %d failed: %v", i, err)
		}
	}
	select {
	case <-mux3.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("mux3 was not retired after concurrent manual reconnects")
	}
	var finalMux *mux.Session
	rb.mu.RLock()
	finalMux = rb.muxSess
	rb.mu.RUnlock()
	if finalMux == nil || finalMux == mux3 {
		t.Fatal("expected fresh final mux after concurrent manual reconnects")
	}
	if _, err := rb.Stat(ctx, remoteHome); err != nil {
		t.Fatalf("Stat failed after concurrent manual reconnects: %v", err)
	}
}

func TestFallbackSocketsIsolatedAcrossLongRemoteHomes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mock ssh script test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	binDir := t.TempDir()
	builtBin := filepath.Join(binDir, "sunbook")
	repoRoot := findSunBookSourceRoot("")
	if repoRoot == "" {
		t.Skip("sunbook source root not found")
	}
	buildTag := "testfb-" + randomNonce()[:8]
	serverID := "0.4.0-" + buildTag
	buildCmd := exec.CommandContext(ctx, "go", "build", "-ldflags", "-X main.version=0.4.0 -X main.buildID="+buildTag, "-o", builtBin, "./cmd/sunbook")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build sunbook failed: %s (%v)", string(out), err)
	}

	makeMockHost := func(name string) (string, ConnectOptions) {
		t.Helper()
		// Create deliberately long HOME and TMPDIR (> 70 chars each) so both hosts
		// are forced onto the /tmp/sb-srv-<uid>/ fallback socket path.
		base := t.TempDir()
		longHome := filepath.Join(base, strings.Repeat(name+"_home_segment_", 4), "home")
		longTmp := filepath.Join(base, strings.Repeat(name+"_tmp_segment_", 4), "tmp")
		if err := os.MkdirAll(longHome, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(longTmp, 0755); err != nil {
			t.Fatal(err)
		}
		mockSSH := filepath.Join(binDir, "mock-ssh-"+name)
		mockScript := `#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    --) shift; break ;;
    -o|-p|-F) shift 2 ;;
    -T|-A|-q|-v) shift ;;
    -*) shift ;;
    *) break ;;
  esac
done
if [ "$#" -gt 0 ]; then
  shift
fi
IFS=' '
cmd="$*"
export HOME=` + shellQuote(longHome) + `
export TMPDIR=` + shellQuote(longTmp) + `
exec /bin/sh -c "$cmd"
`
		if err := os.WriteFile(mockSSH, []byte(mockScript), 0755); err != nil {
			t.Fatal(err)
		}
		cfg := config.Default()
		cfg.SSH.Binary = mockSSH
		cfg.SSH.ServerDownload = "local"
		f := false
		cfg.SSH.UseControlMaster = &f
		opts := ConnectOptions{
			Target:        sshcfg.Target{Host: "mock-" + name},
			Config:        cfg,
			Version:       "0.4.0",
			RawBuildID:    buildTag,
			ServerBuildID: serverID,
			Executable:    builtBin,
			CacheDir:      filepath.Join(binDir, "cache-"+name),
		}
		t.Cleanup(func() {
			kctx, kcancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer kcancel()
			_ = KillRemoteServer(kctx, opts)
		})
		return longHome, opts
	}

	homeA, optsA := makeMockHost("alpha")
	homeB, optsB := makeMockHost("beta")

	// Connect both long-HOME hosts concurrently using the exact same ServerBuildID.
	type connRes struct {
		rb  *RemoteBackend
		err error
	}
	chA := make(chan connRes, 1)
	chB := make(chan connRes, 1)
	go func() {
		rb, err := Connect(ctx, optsA)
		chA <- connRes{rb, err}
	}()
	go func() {
		rb, err := Connect(ctx, optsB)
		chB <- connRes{rb, err}
	}()

	resA, resB := <-chA, <-chB
	if resA.err != nil {
		t.Fatalf("Connect alpha failed: %v", resA.err)
	}
	defer resA.rb.Close()
	if resB.err != nil {
		t.Fatalf("Connect beta failed: %v", resB.err)
	}
	defer resB.rb.Close()

	resA.rb.mu.RLock()
	sockA := resA.rb.boot.Socket
	resA.rb.mu.RUnlock()
	resB.rb.mu.RLock()
	sockB := resB.rb.boot.Socket
	resB.rb.mu.RUnlock()

	if !strings.HasPrefix(sockA, "/tmp/sb-srv-") || !strings.HasPrefix(sockB, "/tmp/sb-srv-") {
		t.Fatalf("expected both hosts to use /tmp fallback socket, got sockA=%q sockB=%q", sockA, sockB)
	}
	if sockA == sockB {
		t.Fatalf("distinct remote homes collided on fallback socket %q", sockA)
	}
	if resA.rb.Target().ServerPID == resB.rb.Target().ServerPID {
		t.Fatalf("distinct remote homes shared server PID %d", resA.rb.Target().ServerPID)
	}

	// Both daemons work independently.
	fileA := filepath.Join(homeA, "a.txt")
	fileB := filepath.Join(homeB, "b.txt")
	if err := resA.rb.CreateFile(ctx, fileA); err != nil {
		t.Fatalf("alpha CreateFile failed: %v", err)
	}
	if err := resB.rb.CreateFile(ctx, fileB); err != nil {
		t.Fatalf("beta CreateFile failed: %v", err)
	}

	// Killing alpha removes alpha's fallback socket while leaving beta's daemon and socket intact.
	_ = resA.rb.Close()
	if err := KillRemoteServer(ctx, optsA); err != nil {
		t.Fatalf("KillRemoteServer alpha failed: %v", err)
	}
	if _, err := os.Stat(sockA); !os.IsNotExist(err) {
		t.Fatalf("expected alpha fallback socket %q to be removed, stat err=%v", sockA, err)
	}
	if _, err := os.Stat(sockB); err != nil {
		t.Fatalf("expected beta fallback socket %q to remain after killing alpha: %v", sockB, err)
	}
	if _, err := resB.rb.Stat(ctx, fileB); err != nil {
		t.Fatalf("beta Stat failed after killing alpha: %v", err)
	}

	// Killing beta removes beta's fallback socket cleanly.
	_ = resB.rb.Close()
	if err := KillRemoteServer(ctx, optsB); err != nil {
		t.Fatalf("KillRemoteServer beta failed: %v", err)
	}
	if _, err := os.Stat(sockB); !os.IsNotExist(err) {
		t.Fatalf("expected beta fallback socket %q to be removed, stat err=%v", sockB, err)
	}
}
