package clipboard

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestOSC52HelpersAndInternalStorage(t *testing.T) {
	if CanOSC52("") {
		t.Fatal("empty string should not emit OSC 52")
	}
	if !CanOSC52("hello") {
		t.Fatal("short text should be eligible for OSC 52")
	}
	if !CanOSC52(strings.Repeat("a", MaxOSC52Bytes)) {
		t.Fatal("exact limit should be eligible for OSC 52")
	}
	if CanOSC52(strings.Repeat("a", MaxOSC52Bytes+1)) {
		t.Fatal("oversized payload must not emit OSC 52")
	}
	t.Setenv("SSH_CONNECTION", "10.0.0.1 54321 10.0.0.2 22")
	if !IsSSHSession() || !PreferOSC52() {
		t.Fatal("SSH_CONNECTION sessions should report IsSSHSession and prefer OSC 52")
	}
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CLIENT", "10.0.0.1 54321 22")
	if !IsSSHSession() || !PreferOSC52() {
		t.Fatal("SSH_CLIENT sessions should report IsSSHSession and prefer OSC 52")
	}
	t.Setenv("SSH_CLIENT", "")
	if IsSSHSession() {
		t.Fatal("non-SSH environment unexpectedly reported IsSSHSession")
	}
	var c Clipboard
	c.SetInternal("draft")
	if c.Internal() != "draft" || c.Text != "draft" {
		t.Fatalf("unexpected internal clipboard %q / %q", c.Internal(), c.Text)
	}
}

func TestSupportsOSC52(t *testing.T) {
	supported := []string{
		"xterm",
		"xterm-256color",
		"xterm-color",
		"tmux",
		"tmux-256color",
		"screen",
		"screen-256color",
		"screen.xterm-256color",
		"vte",
		"vte-256color",
		"alacritty",
		"xterm-kitty",
		"xterm-ghostty",
		"wezterm",
		"foot",
		"st-256color",
		"rxvt-unicode-256color",
	}
	for _, term := range supported {
		if !SupportsOSC52(term) {
			t.Fatalf("SupportsOSC52(%q) = false, want true", term)
		}
	}

	unsupported := []string{
		"",
		"   ",
		"dumb",
		"DUMB",
		"unknown",
		"network",
		"dialup",
		"linux",
		"linux-16color",
		"screen.linux",
		"tmux.linux",
		"screen.dumb",
		"vt",
		"vt52",
		"vt100",
		"vt220",
		"ansi",
		"ansi-color",
		"pcansi",
		"pcansi-m",
		"pcansi-25",
		"sun",
		"sun-color",
		"cons25",
		"cons25r",
		"wsvt25",
		"wsvt25m",
		"eterm",
		"eterm-color",
	}
	for _, term := range unsupported {
		if SupportsOSC52(term) {
			t.Fatalf("SupportsOSC52(%q) = true, want false", term)
		}
	}
}

func TestDetectMultiplexerAndEncodeOSC52Passthrough(t *testing.T) {
	mapEnv := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}
	if got := DetectMultiplexer(mapEnv(map[string]string{"TMUX": "/tmp/tmux-1000/default,1,0", "STY": "123.pts"})); got != MultiplexerTmux {
		t.Fatalf("DetectMultiplexer(TMUX+STY) = %q, want %q", got, MultiplexerTmux)
	}
	if got := DetectMultiplexer(mapEnv(map[string]string{"TMUX": "/tmp/tmux-1000/default,1,0", "STY": "123.pts", "TERM": "tmux-256color"})); got != MultiplexerTmux {
		t.Fatalf("DetectMultiplexer(nested, TERM=tmux-256color) = %q, want %q", got, MultiplexerTmux)
	}
	if got := DetectMultiplexer(mapEnv(map[string]string{"STY": "123.pts-0.host"})); got != MultiplexerScreen {
		t.Fatalf("DetectMultiplexer(STY) = %q, want %q", got, MultiplexerScreen)
	}
	if got := DetectMultiplexer(mapEnv(map[string]string{"TERM": "tmux-256color"})); got != MultiplexerTmux {
		t.Fatalf("DetectMultiplexer(TERM=tmux-256color) = %q, want %q", got, MultiplexerTmux)
	}
	if got := DetectMultiplexer(mapEnv(map[string]string{"TERM": "screen-256color"})); got != MultiplexerNone {
		t.Fatalf("DetectMultiplexer(TERM=screen-256color without STY) = %q, want none", got)
	}
	if ParseMultiplexer(" TMUX ") != MultiplexerTmux || ParseMultiplexer("screen") != MultiplexerScreen || ParseMultiplexer("other") != MultiplexerNone {
		t.Fatal("unexpected ParseMultiplexer result")
	}

	const sample = "hello mux"
	wantTmux := "\x1bPtmux;\x1b\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(sample)) + "\x07\x1b\\"
	if got := EncodeOSC52Passthrough(sample, MultiplexerTmux); got != wantTmux {
		t.Fatalf("tmux passthrough = %q, want %q", got, wantTmux)
	}
	wantScreen := "\x1bP\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(sample)) + "\x07\x1b\\"
	if got := EncodeOSC52Passthrough(sample, MultiplexerScreen); got != wantScreen {
		t.Fatalf("screen passthrough = %q, want %q", got, wantScreen)
	}

	// Verify GNU screen chunks payloads under the legacy 256-byte MAXSTR limit
	// (macOS /usr/bin/screen 4.0.3) and preserves the inner OSC 52 sequence.
	longText := strings.Repeat("abcdef0123456789", 80) // 1280 raw bytes -> 1708 base64 bytes
	gotLong := EncodeOSC52Passthrough(longText, MultiplexerScreen)
	chunks := strings.Split(strings.TrimSuffix(gotLong, "\x1b\\"), "\x1b\\")
	if len(chunks) < 7 {
		t.Fatalf("expected >= 7 GNU screen DCS chunks for long payload under 252-byte chunking, got %d", len(chunks))
	}
	var rebuilt strings.Builder
	for i, c := range chunks {
		body, ok := strings.CutPrefix(c, "\x1bP")
		if !ok {
			t.Fatalf("chunk %d missing DCS prefix: %q", i, c)
		}
		if len(body) > screenDCSChunkSize {
			t.Fatalf("chunk %d length %d exceeds %d", i, len(body), screenDCSChunkSize)
		}
		// Legacy GNU screen 4.0.3 uses a 256-byte MAXSTR buffer (255 body bytes max;
		// reserving 4 bytes for the ESC P ... ESC \ wrapper keeps the whole chunk <= 256).
		if len(body) > screenMaxString-1 || len(body)+4 > screenMaxString {
			t.Fatalf("chunk %d length %d overflows legacy GNU screen MAXSTR (%d)", i, len(body), screenMaxString)
		}
		rebuilt.WriteString(body)
	}
	wantInner := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(longText)) + "\x07"
	if rebuilt.String() != wantInner {
		t.Fatalf("reconstructed screen payload mismatch (got len %d, want len %d)", rebuilt.Len(), len(wantInner))
	}
	if EncodeOSC52Passthrough("", MultiplexerTmux) != "" || EncodeOSC52Passthrough(sample, MultiplexerNone) != "" {
		t.Fatal("expected empty passthrough for empty text or MultiplexerNone")
	}
}
