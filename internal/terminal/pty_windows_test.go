//go:build windows

package terminal

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWindowsConPTYStartOutputResizeAndClose(t *testing.T) {
	out := make(chan string, 64)
	exited := make(chan ExitInfo, 1)
	s, err := StartWithOptions(StartOptions{
		Shell:  "cmd.exe",
		Args:   []string{"/C", "echo SUNBOOK_CONPTY_OK"},
		Dir:    t.TempDir(),
		Width:  80,
		Height: 24,
		OnOutput: func(p []byte) {
			select {
			case out <- string(p):
			default:
			}
		},
		OnExited: func(info ExitInfo) {
			exited <- info
		},
	})
	if err != nil {
		t.Fatalf("StartWithOptions ConPTY failed: %v", err)
	}
	defer s.Close()

	if err := s.Resize(100, 30); err != nil {
		t.Fatalf("Resize failed: %v", err)
	}

	var buf strings.Builder
	deadline := time.After(10 * time.Second)
	seen := false
	for !seen {
		select {
		case chunk := <-out:
			buf.WriteString(chunk)
			if strings.Contains(buf.String(), "SUNBOOK_CONPTY_OK") {
				seen = true
			}
		case info := <-exited:
			for len(out) > 0 {
				buf.WriteString(<-out)
			}
			if !strings.Contains(buf.String(), "SUNBOOK_CONPTY_OK") {
				t.Fatalf("ConPTY exited (code=%d err=%v) before output marker; got %q", info.Code, info.Err, buf.String())
			}
			seen = true
		case <-deadline:
			t.Fatalf("timed out waiting for ConPTY output; got %q", buf.String())
		}
	}
}

func TestWindowsConPTYCloseAsyncWithActiveChildDoesNotBlock(t *testing.T) {
	started := make(chan struct{}, 1)
	var outMu sync.Mutex
	var outBuf strings.Builder
	s, err := StartWithOptions(StartOptions{
		Shell:  "cmd.exe",
		Args:   []string{"/C", "echo CHILD_ACTIVE && ping -n 30 127.0.0.1 >nul"},
		Dir:    t.TempDir(),
		Width:  80,
		Height: 24,
		OnOutput: func(p []byte) {
			outMu.Lock()
			outBuf.Write(p)
			seen := strings.Contains(outBuf.String(), "CHILD_ACTIVE")
			outMu.Unlock()
			if seen {
				select {
				case started <- struct{}{}:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("StartWithOptions ConPTY failed: %v", err)
	}

	// Wait until cmd.exe has printed the marker and spawned the long-running child.
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		s.Close()
		t.Fatal("timed out waiting for active child marker")
	}
	time.Sleep(100 * time.Millisecond)

	closeStart := time.Now()
	reapDone := s.CloseAsync()
	detachElapsed := time.Since(closeStart)
	if detachElapsed > 250*time.Millisecond {
		t.Fatalf("CloseAsync blocked caller for %v while child process was active", detachElapsed)
	}

	select {
	case <-reapDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for background ConPTY reap of active child process")
	}
}
