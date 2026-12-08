package terminal

import (
	"encoding/base64"
	"image/color"
	"os"
	"runtime"
	"strings"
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
	if runtime.GOOS != "windows" {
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
	}
	if got := ParseOSC7PathForOS("file:///srv/app/sub/", "linux"); got != "/srv/app/sub" {
		t.Fatalf("posix URI for linux failed: %q", got)
	}
	if got := ParseOSC7PathForOS("file:///srv/app/docs%5Csub/", "linux"); got != `/srv/app/docs\sub` {
		t.Fatalf("posix URI literal backslash failed: %q", got)
	}
	if got := ParseOSC7PathForOS("/srv/app/sub/", "linux"); got != "/srv/app/sub" {
		t.Fatalf("posix raw path for linux failed: %q", got)
	}
	if got := ParseOSC7PathForOS("file:///C:/Users/alice/my%20repo/", "windows"); got != `C:\Users\alice\my repo` {
		t.Fatalf("windows drive URI failed: %q", got)
	}
	if got := ParseOSC7PathForOS("file://localhost/D:/work", "windows"); got != `D:\work` {
		t.Fatalf("windows localhost URI failed: %q", got)
	}
	if got := ParseOSC7PathForOS(`C:\Users\alice\repo`, "windows"); got != `C:\Users\alice\repo` {
		t.Fatalf("windows raw path failed: %q", got)
	}
	if got := ParseOSC7Path("file://remote-server.example.invalid/etc/passwd"); got != "" {
		t.Fatalf("remote host should be rejected, got %q", got)
	}
	if got := ParseOSC7Path("relative/path"); got != "" {
		t.Fatalf("relative path should be rejected, got %q", got)
	}

	// Remote session configured with TargetOS="linux" must parse POSIX OSC 7
	// and OSC 8 file: URIs regardless of the client's runtime.GOOS.
	b := newStubPTYBackend()
	s, err := StartBackendWithOptions(b, StartOptions{
		Dir:        "/srv/app",
		Width:      80,
		Height:     12,
		TargetOS:   "linux",
		TargetHost: "devbox",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Feed([]byte("\x1b]7;file:///srv/app/sub\x07"))
	if s.CWD != "/srv/app/sub" {
		t.Fatalf("remote POSIX OSC 7 CWD = %q, want %q", s.CWD, "/srv/app/sub")
	}
	s.Feed([]byte("\x1b]7;file://devbox/srv/app/nested\x07"))
	if s.CWD != "/srv/app/nested" {
		t.Fatalf("remote hostname OSC 7 CWD = %q, want %q", s.CWD, "/srv/app/nested")
	}
	if got := s.ParseFileURI("file:///srv/app/sub/main.go"); got != "/srv/app/sub/main.go" {
		t.Fatalf("Session.ParseFileURI = %q, want %q", got, "/srv/app/sub/main.go")
	}
	if got := s.ParseFileURI("file://untrusted.example/etc/passwd"); got != "" {
		t.Fatalf("Session.ParseFileURI accepted untrusted host: %q", got)
	}
}

func TestSessionKittyStacksOSC7OSC52AndBell(t *testing.T) {
	var bells int
	var copied []string
	s, err := StartWithOptions(StartOptions{
		Shell:       DefaultShell(),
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
	if runtime.GOOS == "windows" {
		s.Feed([]byte("\x1b]7;file:///C:/sunbook%20cwd\x07"))
		if s.CWD != `C:\sunbook cwd` {
			t.Fatalf("CWD = %q", s.CWD)
		}
	} else {
		s.Feed([]byte("\x1b]7;file:///tmp/sunbook%20cwd\x07"))
		if s.CWD != "/tmp/sunbook cwd" {
			t.Fatalf("CWD = %q", s.CWD)
		}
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
