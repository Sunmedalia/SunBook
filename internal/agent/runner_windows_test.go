//go:build windows

package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestWindowsRunnerDirectAndShellExecution(t *testing.T) {
	h := NewLocalHostEnv(t.TempDir(), false, true)

	// Shell built-in fallback (`cmd.exe /d /s /c`).
	res, err := h.RunHostCommand(context.Background(), CommandRequest{
		Command: "echo hello-win",
		Timeout: 10 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("echo failed: %v", err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Output, "hello-win") {
		t.Fatalf("unexpected echo result: %+v", res)
	}

	// Direct executable launch (`where.exe` skips cmd.exe).
	resDirect, err := h.RunHostCommand(context.Background(), CommandRequest{
		Command: "where cmd.exe",
		Timeout: 10 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("where cmd.exe failed: %v", err)
	}
	if resDirect.ExitCode != 0 || !strings.Contains(strings.ToLower(resDirect.Output), "cmd.exe") {
		t.Fatalf("unexpected direct launch result: %+v", resDirect)
	}
}

func TestWindowsRunnerReapsOrphanPipeGrandchildPromptly(t *testing.T) {
	h := NewLocalHostEnv(t.TempDir(), false, true)

	// Start a background child (`ping -n 20 127.0.0.1`) that inherits stdout,
	// while the primary cmd.exe exits immediately after printing "ready".
	start := time.Now()
	res, err := h.RunHostCommand(context.Background(), CommandRequest{
		Command: `start /b ping -n 20 127.0.0.1 && echo ready`,
		Timeout: 10 * time.Second,
	}, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("orphan pipe test failed: %v", err)
	}
	if res.TimedOut || res.ExitCode != 0 || !strings.Contains(res.Output, "ready") {
		t.Fatalf("unexpected orphan pipe result: %+v", res)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("orphan background grandchild stalled command for %v (want < 3s)", elapsed)
	}
}

func TestWindowsRunnerTimeoutKillsProcessTree(t *testing.T) {
	h := NewLocalHostEnv(t.TempDir(), false, true)
	start := time.Now()
	res, err := h.RunHostCommand(context.Background(), CommandRequest{
		Command: `ping -n 30 127.0.0.1`,
		Timeout: 400 * time.Millisecond,
	}, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("timeout run returned error: %v", err)
	}
	if !res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("expected timeout result, got %+v", res)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took too long (%v)", elapsed)
	}
}
