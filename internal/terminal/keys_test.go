package terminal

import (
	"encoding/base64"
	"image/color"
	"os"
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
		{"alt+enter legacy", uv.Key{Code: uv.KeyEnter, Mod: uv.ModAlt}, KeyEncodingState{}, "\x1b\r"},
		{"shift+tab legacy", uv.Key{Code: uv.KeyTab, Mod: uv.ModShift}, KeyEncodingState{}, "\x1b[Z"},
		{"alt+backspace legacy", uv.Key{Code: uv.KeyBackspace, Mod: uv.ModAlt}, KeyEncodingState{}, "\x1b\x7f"},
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
