//go:build unix

package sshclient

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"sunbook/internal/remote/server"
	"sunbook/internal/workspace"
)

func TestRemoteFormatHelperProcess(t *testing.T) {
	if os.Getenv("SUNBOOK_REMOTE_FMT_HELPER") != "sleep_mark" {
		return
	}
	if started := os.Getenv("SUNBOOK_REMOTE_FMT_STARTED"); started != "" {
		_ = os.WriteFile(started, []byte(strconv.Itoa(os.Getpid())), 0o644)
	}
	time.Sleep(10 * time.Second)
	if finished := os.Getenv("SUNBOOK_REMOTE_FMT_FINISHED"); finished != "" {
		_ = os.WriteFile(finished, []byte("finished"), 0o644)
	}
	os.Exit(0)
}

func TestRemoteFormatExternalEndToEndCancelKillsServerSubprocess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Keep socket path short for macOS/Linux sun_path limits.
	sockDir, err := os.MkdirTemp("/tmp", "sb-fmt-cancel-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Token:        "fmt-cancel-test-token",
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatalf("server.Start failed: %v", err)
	}
	defer srv.Close()

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial server failed: %v", err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, conn, "fmt-cancel-test-token", "", workspace.Target{
		IsRemote:    true,
		Host:        "test-remote",
		DisplayHost: "test-remote",
	})
	if err != nil {
		_ = conn.Close()
		t.Fatalf("NewRemoteBackendFromConn failed: %v", err)
	}
	defer rb.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	workDir := t.TempDir()
	startedFile := filepath.Join(workDir, "started.flag")
	finishedFile := filepath.Join(workDir, "finished.flag")

	fmtCtx, fmtCancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, runErr := rb.FormatExternal(fmtCtx, workspace.FormatRequest{
			Root:       workDir,
			Filename:   filepath.Join(workDir, "a.py"),
			Content:    "x = 1\n",
			Command:    exe,
			Args:       []string{"-test.run=^TestRemoteFormatHelperProcess$"},
			Env:        map[string]string{"SUNBOOK_REMOTE_FMT_HELPER": "sleep_mark", "SUNBOOK_REMOTE_FMT_STARTED": startedFile, "SUNBOOK_REMOTE_FMT_FINISHED": finishedFile},
			TimeoutSec: 10,
		})
		done <- runErr
	}()

	// Wait until the remote server actually spawns the formatter subprocess and records its PID.
	var childPID int
	deadline := time.Now().Add(3 * time.Second)
	for {
		if raw, readErr := os.ReadFile(startedFile); readErr == nil {
			if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw))); parseErr == nil && pid > 0 {
				childPID = pid
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("remote server never spawned formatter subprocess")
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Cancel client context -> must send format.cancel and terminate the server subprocess promptly.
	fmtCancel()
	select {
	case runErr := <-done:
		if !errors.Is(runErr, context.Canceled) {
			t.Fatalf("expected context.Canceled from FormatExternal, got %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("FormatExternal did not return promptly after cancel")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("remote cancel took too long: %v", elapsed)
	}

	// Confirm the remote subprocess actually exited promptly (not still running until 10s timeout).
	killDeadline := time.Now().Add(2 * time.Second)
	for {
		if err := syscall.Kill(childPID, 0); errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(killDeadline) {
			t.Fatalf("remote formatter subprocess pid=%d still alive after format.cancel", childPID)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Follow-up fast FormatExternal on the same session must succeed immediately, confirming
	// the session stays healthy and the server is not wedged.
	res, err := rb.FormatExternal(ctx, workspace.FormatRequest{
		Root:     workDir,
		Filename: filepath.Join(workDir, "a.py"),
		Content:  "x = 1\n",
		Command:  "definitely-missing-sunbook-fmt-xyz",
	})
	if err != nil || !res.NotFound {
		t.Fatalf("follow-up FormatExternal after cancel failed: (%+v, %v)", res, err)
	}
	if _, err := os.Stat(finishedFile); err == nil {
		t.Fatal("remote formatter subprocess ran to completion despite format.cancel")
	}
}
