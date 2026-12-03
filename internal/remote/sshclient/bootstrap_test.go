package sshclient

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/remote/sshcfg"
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
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Build the real sunbook binary into a temp directory.
	binDir := t.TempDir()
	builtBin := filepath.Join(binDir, "sunbook")
	repoRoot := findSunBookSourceRoot("")
	if repoRoot == "" {
		t.Skip("sunbook source root not found")
	}
	buildCmd := exec.CommandContext(ctx, "go", "build", "-ldflags", "-X main.version=0.4.0 -X main.buildID=testmock", "-o", builtBin, "./cmd/sunbook")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build sunbook failed: %s (%v)", string(out), err)
	}
	idOut, err := exec.CommandContext(ctx, builtBin, "--server-id").Output()
	if err != nil {
		t.Fatalf("sunbook --server-id failed: %v", err)
	}
	serverID := strings.TrimSpace(string(idOut))
	if serverID != "0.4.0-testmock" {
		t.Fatalf("unexpected server-id: %q", serverID)
	}

	// Create an isolated fake remote HOME & TMPDIR so ~/.sunbook-server stays inside temp dir.
	remoteHome, err := os.MkdirTemp("", "sb-rhome-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(remoteHome)
	remoteTmp, err := os.MkdirTemp("", "sb-rtmp-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(remoteTmp)

	invocationsLog := filepath.Join(binDir, "ssh_calls.log")
	mockSSH := filepath.Join(binDir, "mock-ssh")
	mockScript := `#!/bin/sh
# Parse OpenSSH flags up to "--", skip destination host, then execute remote command under isolated HOME.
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
printf '%s\n' "$*" >> ` + shellQuote(invocationsLog) + `
export HOME=` + shellQuote(remoteHome) + `
export TMPDIR=` + shellQuote(remoteTmp) + `
exec "$@"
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
		RawBuildID:    "testmock",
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

	// Verify reconnect re-attaches to the SAME running server daemon.
	if err := rb1.Reconnect(ctx); err != nil {
		t.Fatalf("Reconnect failed: %v", err)
	}
	if rb1.Target().ServerPID != pid1 {
		t.Fatalf("expected Reconnect to reuse PID %d, got %d", pid1, rb1.Target().ServerPID)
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
