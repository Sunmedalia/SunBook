//go:build unix

package terminal

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSessionCoalescedOutputBackpressureAndAsyncClose(t *testing.T) {
	ready := make(chan struct{}, 16)
	exited := make(chan ExitInfo, 1)
	s, err := StartWithOptions(StartOptions{
		Shell:  "/bin/sh",
		Dir:    t.TempDir(),
		Width:  80,
		Height: 12,
		OnDataReady: func() {
			select {
			case ready <- struct{}{}:
			default:
			}
		},
		OnExited: func(info ExitInfo) { exited <- info },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Generate a burst of output and confirm coalescing drains cleanly.
	s.Paste("i=0; while [ $i -lt 400 ]; do printf 'LINE_%04d_abcdefghijklmnopqrstuvwxyz\\n' $i; i=$((i+1)); done; printf 'BURST_%s\\n' DONE\n")
	deadline := time.After(5 * time.Second)
	var all strings.Builder
	for !strings.Contains(all.String(), "BURST_DONE") {
		select {
		case <-ready:
			for {
				chunk, more := s.DrainOutput(4096)
				if len(chunk) > 0 {
					s.Feed(chunk)
					all.Write(chunk)
				}
				if !more {
					break
				}
			}
		case <-deadline:
			t.Fatalf("timed out draining burst output; got %d bytes", all.Len())
		}
	}

	// Ignore SIGHUP and confirm CloseAsync returns immediately without blocking on 500ms SIGKILL escalation.
	s.Paste("trap '' HUP; printf 'TRAP_%s\\n' READY; sleep 30\n")
	deadline = time.After(4 * time.Second)
	for !strings.Contains(all.String(), "TRAP_READY") {
		select {
		case <-ready:
			for {
				chunk, more := s.DrainOutput(8192)
				if len(chunk) > 0 {
					s.Feed(chunk)
					all.Write(chunk)
				}
				if !more {
					break
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for SIGHUP trap")
		}
	}

	start := time.Now()
	reaped := s.CloseAsync()
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("CloseAsync blocked for %v", elapsed)
	}
	select {
	case <-reaped:
	case <-time.After(3 * time.Second):
		t.Fatal("background reaper did not finish")
	}
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("exited callback did not fire after SIGKILL")
	}
}

func TestSessionCloseKillsSIGHUPIgnoringBackgroundChildAfterShellExits(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "bg.pid")
	markerFile := filepath.Join(dir, "marker.txt")

	ready := make(chan struct{}, 16)
	exited := make(chan ExitInfo, 1)
	s, err := StartWithOptions(StartOptions{
		Shell:  "/bin/sh",
		Dir:    dir,
		Width:  80,
		Height: 12,
		OnDataReady: func() {
			select {
			case ready <- struct{}{}:
			default:
			}
		},
		OnExited: func(info ExitInfo) { exited <- info },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Launch a SIGHUP-ignoring background child with stdio detached while leaving
	// the interactive shell itself sensitive to SIGHUP so cmd.Wait() returns first.
	cmd := "sh -c 'trap \"\" HUP; echo $$ > \"$1\"; sleep 1; echo LEAKED > \"$2\"' _ bg.pid marker.txt </dev/null >/dev/null 2>&1 &\n" +
		"while [ ! -s bg.pid ]; do sleep 0.02; done; printf 'BG_%s\\n' READY\n"
	s.Paste(cmd)

	var all strings.Builder
	deadline := time.After(4 * time.Second)
	for !strings.Contains(all.String(), "BG_READY") {
		select {
		case <-ready:
			for {
				chunk, more := s.DrainOutput(8192)
				if len(chunk) > 0 {
					s.Feed(chunk)
					all.Write(chunk)
				}
				if !more {
					break
				}
			}
		case <-deadline:
			s.Close()
			t.Fatalf("timed out waiting for background child startup; output=%q", all.String())
		}
	}

	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		s.Close()
		t.Fatalf("failed reading bg.pid: %v", err)
	}
	bgPID, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || bgPID <= 0 {
		s.Close()
		t.Fatalf("invalid bg.pid %q: %v", string(pidBytes), err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(bgPID, syscall.SIGKILL)
	})
	if s.cmd != nil && s.cmd.Process != nil && bgPID == s.cmd.Process.Pid {
		s.Close()
		t.Fatalf("background child PID %d unexpectedly matches shell PID", bgPID)
	}
	if err := syscall.Kill(bgPID, 0); err != nil {
		s.Close()
		t.Fatalf("background child %d is not running before CloseAsync: %v", bgPID, err)
	}

	start := time.Now()
	reaped := s.CloseAsync()
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("CloseAsync blocked for %v", elapsed)
	}

	// Shell exit notification must still fire promptly when the shell honors SIGHUP.
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("shell exit callback did not fire")
	}

	// Reap completion must wait until lingering session descendants are terminated too.
	select {
	case <-reaped:
	case <-time.After(3 * time.Second):
		t.Fatal("background reaper did not finish")
	}
	if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
		t.Fatalf("reaped finished too early (%v); SIGHUP-ignoring background child should require SIGKILL escalation", elapsed)
	}

	if err := syscall.Kill(bgPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("background child %d still alive after CloseAsync reaped (kill(0)=%v)", bgPID, err)
	}

	// Wait past the child's original 1s sleep window to prove it did not survive and write the marker.
	if rem := time.Until(start.Add(1300 * time.Millisecond)); rem > 0 {
		time.Sleep(rem)
	}
	if data, err := os.ReadFile(markerFile); err == nil {
		t.Fatalf("background child survived CloseAsync and wrote marker: %q", string(data))
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected error checking marker file: %v", err)
	}
}

func TestSessionCloseAfterShellAlreadyExitedKillsLingeringBackgroundChild(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "bg.pid")
	markerFile := filepath.Join(dir, "marker.txt")

	ready := make(chan struct{}, 16)
	exited := make(chan ExitInfo, 1)
	s, err := StartWithOptions(StartOptions{
		Shell:  "/bin/sh",
		Dir:    dir,
		Width:  80,
		Height: 12,
		OnDataReady: func() {
			select {
			case ready <- struct{}{}:
			default:
			}
		},
		OnExited: func(info ExitInfo) { exited <- info },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start a SIGHUP-ignoring background child, wait until it records its PID,
	// then exit the shell cleanly BEFORE CloseAsync() is ever called (matching
	// Kill or Restart on an already-exited terminal tab).
	cmd := "sh -c 'trap \"\" HUP; echo $$ > \"$1\"; sleep 1.2; echo LEAKED > \"$2\"' _ bg.pid marker.txt </dev/null >/dev/null 2>&1 &\n" +
		"while [ ! -s bg.pid ]; do sleep 0.02; done; exit 0\n"
	s.Paste(cmd)

	select {
	case <-exited:
	case <-time.After(4 * time.Second):
		s.Close()
		t.Fatal("shell did not exit before CloseAsync")
	}

	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		s.Close()
		t.Fatalf("failed reading bg.pid: %v", err)
	}
	bgPID, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || bgPID <= 0 {
		s.Close()
		t.Fatalf("invalid bg.pid %q: %v", string(pidBytes), err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(bgPID, syscall.SIGKILL)
	})
	if err := syscall.Kill(bgPID, 0); err != nil {
		s.Close()
		t.Fatalf("background child %d is not running after shell exit: %v", bgPID, err)
	}
	if s.cmd == nil || s.cmd.Process == nil {
		s.Close()
		t.Fatal("missing shell process")
	}
	if members := activeSessionMembers(s.cmd.Process.Pid, true); len(members) == 0 {
		s.Close()
		t.Fatalf("expected background child %d to remain in old POSIX session %d", bgPID, s.cmd.Process.Pid)
	}

	start := time.Now()
	reaped := s.CloseAsync()
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("CloseAsync blocked for %v", elapsed)
	}
	select {
	case <-reaped:
	case <-time.After(3 * time.Second):
		t.Fatal("background reaper did not finish for already-exited session")
	}
	if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
		t.Fatalf("reaped finished too early (%v); post-exit SIGHUP-ignoring background child should require SIGKILL escalation", elapsed)
	}
	if err := syscall.Kill(bgPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("background child %d still alive after post-exit CloseAsync (kill(0)=%v)", bgPID, err)
	}

	// Wait past the child's 1.2s sleep window to confirm it never wrote the marker.
	if rem := time.Until(start.Add(1500 * time.Millisecond)); rem > 0 {
		time.Sleep(rem)
	}
	if data, err := os.ReadFile(markerFile); err == nil {
		t.Fatalf("background child survived post-exit CloseAsync and wrote marker: %q", string(data))
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected error checking marker file: %v", err)
	}
}

func TestSessionSetsDefaultOSC52EnvAndRespectsOverride(t *testing.T) {
	runEnvCheck := func(t *testing.T, preset string, hasPreset bool) string {
		t.Helper()
		if hasPreset {
			t.Setenv("PI_CLIPBOARD_OSC52", preset)
		} else {
			// Clear if present in parent environment.
			if orig, existed := os.LookupEnv("PI_CLIPBOARD_OSC52"); existed {
				_ = os.Unsetenv("PI_CLIPBOARD_OSC52")
				t.Cleanup(func() { _ = os.Setenv("PI_CLIPBOARD_OSC52", orig) })
			}
		}
		outCh := make(chan string, 16)
		s, err := StartWithOptions(StartOptions{
			Shell:    "/bin/sh",
			Args:     []string{"-c", `printf 'ENV:%s:%s\n' "$TERM_PROGRAM" "$PI_CLIPBOARD_OSC52"`},
			Dir:      t.TempDir(),
			Width:    80,
			Height:   8,
			OnOutput: func(b []byte) { outCh <- string(b) },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var buf strings.Builder
		deadline := time.After(3 * time.Second)
		for !strings.Contains(buf.String(), "ENV:") || !strings.Contains(buf.String(), "\n") {
			select {
			case chunk := <-outCh:
				buf.WriteString(chunk)
			case <-deadline:
				t.Fatalf("timed out reading env output: %q", buf.String())
			}
		}
		return buf.String()
	}

	if got := runEnvCheck(t, "", false); !strings.Contains(got, "ENV:SunBook:1") {
		t.Fatalf("default PTY env = %q, want ENV:SunBook:1", got)
	}
	if got := runEnvCheck(t, "0", true); !strings.Contains(got, "ENV:SunBook:0") {
		t.Fatalf("overridden PTY env = %q, want ENV:SunBook:0", got)
	}
}
