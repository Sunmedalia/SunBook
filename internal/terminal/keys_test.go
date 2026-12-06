package terminal

import (
	"encoding/base64"
	"errors"
	"image/color"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
)

func TestEncodeKeyModifiedNavigationAndFunctionKeys(t *testing.T) {
	cases := []struct {
		name string
		key  uv.Key
		st   KeyEncodingState
		want string
	}{
		{"up normal", uv.Key{Code: uv.KeyUp}, KeyEncodingState{}, "\x1b[A"},
		{"up app cursor", uv.Key{Code: uv.KeyUp}, KeyEncodingState{AppCursorKeys: true}, "\x1bOA"},
		{"ctrl+left", uv.Key{Code: uv.KeyLeft, Mod: uv.ModCtrl}, KeyEncodingState{}, "\x1b[1;5D"},
		{"ctrl+right", uv.Key{Code: uv.KeyRight, Mod: uv.ModCtrl}, KeyEncodingState{}, "\x1b[1;5C"},
		{"shift+up", uv.Key{Code: uv.KeyUp, Mod: uv.ModShift}, KeyEncodingState{}, "\x1b[1;2A"},
		{"alt+left", uv.Key{Code: uv.KeyLeft, Mod: uv.ModAlt}, KeyEncodingState{}, "\x1b[1;3D"},
		{"ctrl+shift+right", uv.Key{Code: uv.KeyRight, Mod: uv.ModCtrl | uv.ModShift}, KeyEncodingState{}, "\x1b[1;6C"},
		{"ctrl+home", uv.Key{Code: uv.KeyHome, Mod: uv.ModCtrl}, KeyEncodingState{}, "\x1b[1;5H"},
		{"shift+end", uv.Key{Code: uv.KeyEnd, Mod: uv.ModShift}, KeyEncodingState{}, "\x1b[1;2F"},
		{"ctrl+delete", uv.Key{Code: uv.KeyDelete, Mod: uv.ModCtrl}, KeyEncodingState{}, "\x1b[3;5~"},
		{"shift+pgup", uv.Key{Code: uv.KeyPgUp, Mod: uv.ModShift}, KeyEncodingState{}, "\x1b[5;2~"},
		{"f1 plain", uv.Key{Code: uv.KeyF1}, KeyEncodingState{}, "\x1bOP"},
		{"shift+f3", uv.Key{Code: uv.KeyF3, Mod: uv.ModShift}, KeyEncodingState{}, "\x1b[1;2R"},
		{"ctrl+f5", uv.Key{Code: uv.KeyF5, Mod: uv.ModCtrl}, KeyEncodingState{}, "\x1b[15;5~"},
		{"ctrl+upper C normalized", uv.Key{Code: 'C', Mod: uv.ModCtrl}, KeyEncodingState{}, "\x03"},
		{"ctrl+backslash", uv.Key{Code: '\\', Mod: uv.ModCtrl}, KeyEncodingState{}, "\x1c"},
		{"ctrl+space", uv.Key{Code: ' ', Mod: uv.ModCtrl}, KeyEncodingState{}, "\x00"},
		{"alt+b legacy", uv.Key{Code: 'b', Text: "b", Mod: uv.ModAlt}, KeyEncodingState{}, "\x1bb"},
		{"alt+shift+b legacy", uv.Key{Code: 'b', Text: "b", Mod: uv.ModAlt | uv.ModShift}, KeyEncodingState{}, "\x1bB"},
		{"alt+upper B kitty", uv.Key{Code: 'B', Text: "B", Mod: uv.ModAlt}, KeyEncodingState{KittyFlags: 1}, "\x1b[98;4u"},
		{"alt+enter legacy", uv.Key{Code: uv.KeyEnter, Mod: uv.ModAlt}, KeyEncodingState{}, "\x1b\r"},
		{"alt+shift+enter legacy", uv.Key{Code: uv.KeyEnter, Mod: uv.ModAlt | uv.ModShift}, KeyEncodingState{}, "\x1b\r"},
		{"ctrl+alt+enter legacy", uv.Key{Code: uv.KeyEnter, Mod: uv.ModCtrl | uv.ModAlt}, KeyEncodingState{}, "\x1b\n"},
		{"alt+enter kitty", uv.Key{Code: uv.KeyEnter, Mod: uv.ModAlt}, KeyEncodingState{KittyFlags: 5}, "\x1b[13;3u"},
		{"alt+enter modifyOtherKeys", uv.Key{Code: uv.KeyEnter, Mod: uv.ModAlt}, KeyEncodingState{ModifyOtherKeys: 2}, "\x1b[27;3;13~"},
		{"shift+tab legacy", uv.Key{Code: uv.KeyTab, Mod: uv.ModShift}, KeyEncodingState{}, "\x1b[Z"},
		{"alt+tab legacy", uv.Key{Code: uv.KeyTab, Mod: uv.ModAlt}, KeyEncodingState{}, "\x1b\t"},
		{"alt+shift+tab legacy", uv.Key{Code: uv.KeyTab, Mod: uv.ModAlt | uv.ModShift}, KeyEncodingState{}, "\x1b\x1b[Z"},
		{"alt+backspace legacy", uv.Key{Code: uv.KeyBackspace, Mod: uv.ModAlt}, KeyEncodingState{}, "\x1b\x7f"},
		{"alt+shift+backspace legacy", uv.Key{Code: uv.KeyBackspace, Mod: uv.ModAlt | uv.ModShift}, KeyEncodingState{}, "\x1b\x7f"},
		{"ctrl+backspace legacy", uv.Key{Code: uv.KeyBackspace, Mod: uv.ModCtrl}, KeyEncodingState{}, "\x08"},
		{"shift+enter kitty", uv.Key{Code: uv.KeyEnter, Mod: uv.ModShift}, KeyEncodingState{KittyFlags: 1}, "\x1b[13;2u"},
		{"ctrl+enter kitty", uv.Key{Code: uv.KeyEnter, Mod: uv.ModCtrl}, KeyEncodingState{KittyFlags: 1}, "\x1b[13;5u"},
		{"esc kitty", uv.Key{Code: uv.KeyEscape}, KeyEncodingState{KittyFlags: 1}, "\x1b[27u"},
		{"ctrl+c kitty", uv.Key{Code: 'c', Mod: uv.ModCtrl}, KeyEncodingState{KittyFlags: 1}, "\x1b[99;5u"},
		{"shift+enter modifyOtherKeys", uv.Key{Code: uv.KeyEnter, Mod: uv.ModShift}, KeyEncodingState{ModifyOtherKeys: 2}, "\x1b[27;2;13~"},
		{"utf8 text", uv.Key{Code: '中', Text: "中"}, KeyEncodingState{}, "中"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EncodeKey(tc.key, tc.st); got != tc.want {
				t.Fatalf("EncodeKey(%+v, %+v) = %q, want %q", tc.key, tc.st, got, tc.want)
			}
		})
	}
}

func TestParseOSC7Path(t *testing.T) {
	host, _ := os.Hostname()
	if got := ParseOSC7Path("file:///tmp/my%20dir/"); got != "/tmp/my dir" {
		t.Fatalf("empty host failed: %q", got)
	}
	if got := ParseOSC7Path("file://localhost/var/log"); got != "/var/log" {
		t.Fatalf("localhost failed: %q", got)
	}
	if host != "" {
		if got := ParseOSC7Path("file://" + host + "/tmp"); got != "/tmp" {
			t.Fatalf("local hostname %q failed: %q", host, got)
		}
	}
	if got := ParseOSC7Path("file://remote-server.example.invalid/etc/passwd"); got != "" {
		t.Fatalf("remote host should be rejected, got %q", got)
	}
	if got := ParseOSC7Path("relative/path"); got != "" {
		t.Fatalf("relative path should be rejected, got %q", got)
	}
}

func TestSessionKittyStacksOSC7OSC52AndBell(t *testing.T) {
	var bells int
	var copied []string
	s, err := StartWithOptions(StartOptions{
		Shell:       "/bin/sh",
		Dir:         t.TempDir(),
		Width:       80,
		Height:      12,
		DefaultFG:   color.RGBA{R: 0x24, G: 0x29, B: 0x2e, A: 0xff},
		DefaultBG:   color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff},
		OnBell:      func() { bells++ },
		OnClipboard: func(text string) { copied = append(copied, text) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Kitty push on main screen, switch to alt screen, push different flags, pop, return.
	s.Feed([]byte("\x1b[>1u"))
	if st := s.KeyEncodingState(); st.KittyFlags != 1 {
		t.Fatalf("main kitty flags = %d, want 1", st.KittyFlags)
	}
	s.Feed([]byte("\x1b[?1049h"))
	if !s.AltScreen || s.KeyEncodingState().KittyFlags != 0 {
		t.Fatalf("alt screen should start with clean kitty stack: alt=%v flags=%d", s.AltScreen, s.KeyEncodingState().KittyFlags)
	}
	s.Feed([]byte("\x1b[>5u"))
	if s.KeyEncodingState().KittyFlags != 5 {
		t.Fatalf("alt kitty flags = %d, want 5", s.KeyEncodingState().KittyFlags)
	}
	s.Feed([]byte("\x1b[?1049l"))
	if s.AltScreen || s.KeyEncodingState().KittyFlags != 1 {
		t.Fatalf("returning to main should restore main kitty stack: alt=%v flags=%d", s.AltScreen, s.KeyEncodingState().KittyFlags)
	}
	s.Feed([]byte("\x1b[<1u"))
	if s.KeyEncodingState().KittyFlags != 0 {
		t.Fatalf("pop did not restore 0: %d", s.KeyEncodingState().KittyFlags)
	}

	// modifyOtherKeys
	s.Feed([]byte("\x1b[>4;2m"))
	if s.KeyEncodingState().ModifyOtherKeys != 2 {
		t.Fatalf("modifyOtherKeys = %d, want 2", s.KeyEncodingState().ModifyOtherKeys)
	}

	// OSC 7 CWD
	s.Feed([]byte("\x1b]7;file:///tmp/sunbook%20cwd\x07"))
	if s.CWD != "/tmp/sunbook cwd" {
		t.Fatalf("CWD = %q", s.CWD)
	}

	// Bell
	s.Feed([]byte("\a"))
	if bells != 1 {
		t.Fatalf("bells = %d, want 1", bells)
	}

	// OSC 52 write allowed; '?' query ignored.
	encoded := base64.StdEncoding.EncodeToString([]byte("hello osc52"))
	s.Feed([]byte("\x1b]52;c;?\x07"))
	s.Feed([]byte("\x1b]52;c;" + encoded + "\x07"))
	if len(copied) != 1 || copied[0] != "hello osc52" {
		t.Fatalf("unexpected OSC 52 clipboard callbacks: %#v", copied)
	}

	// RIS resets keyboard protocol state.
	s.Feed([]byte("\x1b[>1u\x1bc"))
	if st := s.KeyEncodingState(); st.KittyFlags != 0 || st.ModifyOtherKeys != 0 {
		t.Fatalf("RIS did not reset keyboard protocol state: %+v", st)
	}
}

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

func TestOrderSessionMembersParentsFirstAndLinuxStatSession(t *testing.T) {
	members := []sessionMember{
		{pid: 300, ppid: 200, pgrp: 300}, // grandchild
		{pid: 200, ppid: 100, pgrp: 200}, // child
		{pid: 100, ppid: 1, pgrp: 100},   // root in session
	}
	ordered := orderSessionMembersParentsFirst(members)
	if len(ordered) != 3 || ordered[0].pid != 100 || ordered[1].pid != 200 || ordered[2].pid != 300 {
		t.Fatalf("expected parent-before-child order [100 200 300], got %+v", ordered)
	}

	stat := []byte("4242 (my (weird) proc) Z 1 4240 4200 34819 -1 4194304 10 0 0 0 1 2 0 0 20 0 1 0 987654321 0")
	state, ppid, pgrp, sid, ttyNr, startTime, ok := parseLinuxStatSession(stat)
	if !ok || state != 'Z' || ppid != 1 || pgrp != 4240 || sid != 4200 || ttyNr != 34819 || startTime != 987654321 {
		t.Fatalf("parseLinuxStatSession unexpected result: state=%q ppid=%d pgrp=%d sid=%d tty=%d start=%d ok=%v", state, ppid, pgrp, sid, ttyNr, startTime, ok)
	}
}

func TestConfirmSessionMembersRejectsRecycledSession(t *testing.T) {
	known := map[int]int64{200: 11111}
	const ttyDev int64 = 34819

	// Exact (pid, startTime) match confirms the session including newly spawned grandchildren.
	got := filterConfirmedSessionMembers(100, []sessionMember{
		{pid: 200, ppid: 1, pgrp: 200, startTime: 11111, ttyDev: ttyDev},
		{pid: 201, ppid: 200, pgrp: 200, startTime: 22222, ttyDev: ttyDev},
	}, known, ttyDev)
	if len(got) != 2 {
		t.Fatalf("expected confirmed session with 2 members, got %+v", got)
	}

	// Grandchild still attached to our open PTY ttyDev confirms the session even if original survivor exited.
	got = filterConfirmedSessionMembers(100, []sessionMember{
		{pid: 201, ppid: 1, pgrp: 201, startTime: 22222, ttyDev: ttyDev},
	}, known, ttyDev)
	if len(got) != 1 {
		t.Fatalf("expected ttyDev-confirmed grandchild, got %+v", got)
	}

	// Recycled leader (pid == sid) must always be rejected.
	got = filterConfirmedSessionMembers(100, []sessionMember{
		{pid: 100, ppid: 1, pgrp: 100, startTime: 99999, ttyDev: 999},
		{pid: 200, ppid: 100, pgrp: 100, startTime: 11111, ttyDev: ttyDev},
	}, known, ttyDev)
	if len(got) != 0 {
		t.Fatalf("expected recycled session leader to be rejected, got %+v", got)
	}

	// Unrelated survivor with mismatched startTime and ttyDev must be rejected.
	got = filterConfirmedSessionMembers(100, []sessionMember{
		{pid: 200, ppid: 1, pgrp: 200, startTime: 55555, ttyDev: 999},
	}, known, ttyDev)
	if len(got) != 0 {
		t.Fatalf("expected mismatched recycled process to be rejected, got %+v", got)
	}
}

type queryReplyBackend struct {
	written chan string
	done    chan struct{}
}

func (b *queryReplyBackend) Read(p []byte) (int, error) {
	<-b.done
	return 0, os.ErrClosed
}
func (b *queryReplyBackend) Write(p []byte) (int, error) {
	select {
	case b.written <- string(p):
	default:
	}
	return len(p), nil
}
func (b *queryReplyBackend) Close() error {
	select {
	case <-b.done:
	default:
		close(b.done)
	}
	return nil
}
func (b *queryReplyBackend) Resize(w, h int) error                     { return nil }
func (b *queryReplyBackend) Wait() error                               { <-b.done; return nil }
func (b *queryReplyBackend) Inspect(string, string) (Inspection, bool) { return Inspection{}, false }

func TestSessionModifyOtherKeysQueryRepliesWithActiveLevel(t *testing.T) {
	b := &queryReplyBackend{
		written: make(chan string, 4),
		done:    make(chan struct{}),
	}
	s, err := StartBackendWithOptions(b, StartOptions{Width: 80, Height: 12})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	s.Feed([]byte("\x1b[>4;2m\x1b[?4m"))
	select {
	case got := <-b.written:
		if got != "\x1b[>4;2m" {
			t.Fatalf("CSI ?4m reply = %q, want %q", got, "\x1b[>4;2m")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for CSI ?4m reply")
	}
}

func TestSessionOSC52DecodingVariantsAndLimits(t *testing.T) {
	var copied []string
	b := &queryReplyBackend{
		written: make(chan string, 4),
		done:    make(chan struct{}),
	}
	s, err := StartBackendWithOptions(b, StartOptions{
		Width:       80,
		Height:      12,
		OnClipboard: func(text string) { copied = append(copied, text) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Wrapped base64 with CR/LF and spaces.
	want1 := "hello 中文输出"
	enc1 := base64.StdEncoding.EncodeToString([]byte(want1))
	withNewlines := enc1[:4] + "\r\n" + enc1[4:8] + " " + enc1[8:]
	s.Feed([]byte("\x1b]52;c;" + withNewlines + "\x07"))

	// Unpadded base64 (RawStdEncoding).
	want2 := "pi output copy"
	unpadded := base64.RawStdEncoding.EncodeToString([]byte(want2))
	s.Feed([]byte("\x1b]52;c;" + unpadded + "\x1b\\"))

	// Query '?' and empty payload must be ignored.
	s.Feed([]byte("\x1b]52;c;?\x07\x1b]52;c;\x07"))

	if len(copied) != 2 || copied[0] != want1 || copied[1] != want2 {
		t.Fatalf("OSC 52 copied = %#v, want [%q %q]", copied, want1, want2)
	}

	// Verify maxOSC52DecodedBytes limit rejects oversized payloads without crashing.
	oversized := strings.Repeat("A", base64.StdEncoding.EncodedLen(maxOSC52DecodedBytes)+4)
	if _, ok := decodeOSC52Payload([]byte(oversized)); ok {
		t.Fatal("expected oversized OSC 52 payload to be rejected")
	}
}

func TestSessionMouseModeGatingAndRISReset(t *testing.T) {
	b := &queryReplyBackend{
		written: make(chan string, 16),
		done:    make(chan struct{}),
	}
	s, err := StartBackendWithOptions(b, StartOptions{Width: 80, Height: 12})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	drainNext := func(timeout time.Duration) (string, bool) {
		select {
		case got := <-b.written:
			return got, true
		case <-time.After(timeout):
			return "", false
		}
	}

	// Mode 1000 + SGR 1006: click and release forwarded; drag & hover motion suppressed.
	s.Feed([]byte("\x1b[?1000h\x1b[?1006h"))
	s.Mouse(uv.MouseMotionEvent{X: 2, Y: 3, Button: uv.MouseNone})
	s.Mouse(uv.MouseMotionEvent{X: 2, Y: 3, Button: uv.MouseLeft})
	s.Mouse(uv.MouseClickEvent{X: 2, Y: 3, Button: uv.MouseLeft})
	s.Mouse(uv.MouseReleaseEvent{X: 2, Y: 3, Button: uv.MouseLeft})

	got, ok := drainNext(time.Second)
	if !ok || got != "\x1b[<0;3;4M" {
		t.Fatalf("mode 1000 first seq = %q (ok=%v), want click \\x1b[<0;3;4M", got, ok)
	}
	got, ok = drainNext(time.Second)
	if !ok || got != "\x1b[<0;3;4m" {
		t.Fatalf("mode 1000 second seq = %q (ok=%v), want release \\x1b[<0;3;4m", got, ok)
	}
	if extra, ok := drainNext(60 * time.Millisecond); ok {
		t.Fatalf("mode 1000 unexpectedly forwarded motion: %q", extra)
	}

	// Mode 1002 (button-motion): drag motion forwarded; hover motion still suppressed.
	s.Feed([]byte("\x1b[?1002h"))
	s.Mouse(uv.MouseMotionEvent{X: 4, Y: 5, Button: uv.MouseNone})
	s.Mouse(uv.MouseMotionEvent{X: 4, Y: 5, Button: uv.MouseLeft})
	got, ok = drainNext(time.Second)
	if !ok || got != "\x1b[<32;5;6M" {
		t.Fatalf("mode 1002 seq = %q (ok=%v), want drag \\x1b[<32;5;6M", got, ok)
	}

	// Mode 1003 (any-motion): hover motion forwarded too.
	s.Feed([]byte("\x1b[?1003h"))
	s.Mouse(uv.MouseMotionEvent{X: 6, Y: 7, Button: uv.MouseNone})
	got, ok = drainNext(time.Second)
	if !ok || got != "\x1b[<35;7;8M" {
		t.Fatalf("mode 1003 seq = %q (ok=%v), want hover \\x1b[<35;7;8M", got, ok)
	}

	// RIS (ESC c) must clear MouseReporting and suppress subsequent mouse reports.
	s.Feed([]byte("\x1bc"))
	if s.MouseReporting {
		t.Fatal("RIS did not reset MouseReporting")
	}
	s.Mouse(uv.MouseClickEvent{X: 1, Y: 1, Button: uv.MouseLeft})
	if extra, ok := drainNext(60 * time.Millisecond); ok {
		t.Fatalf("mouse event forwarded after RIS: %q", extra)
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
