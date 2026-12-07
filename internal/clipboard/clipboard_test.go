package clipboard

import (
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
	if !PreferOSC52() {
		t.Fatal("SSH sessions should prefer OSC 52")
	}
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CLIENT", "10.0.0.1 54321 22")
	if !PreferOSC52() {
		t.Fatal("SSH_CLIENT sessions should prefer OSC 52")
	}
	var c Clipboard
	c.SetInternal("draft")
	if c.Text != "draft" {
		t.Fatalf("unexpected internal clipboard %q", c.Text)
	}
}

func TestSupportsOSC52(t *testing.T) {
	supported := []string{
		"",
		"xterm",
		"xterm-256color",
		"xterm-color",
		"tmux-256color",
		"screen-256color",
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
		"dumb",
		"DUMB",
		"unknown",
		"network",
		"dialup",
		"linux",
		"linux-16color",
		"vt",
		"vt52",
		"vt100",
		"vt220",
		"ansi",
		"ansi-color",
		"pcansi",
		"sun",
		"sun-color",
		"cons25",
		"cons25r",
	}
	for _, term := range unsupported {
		if SupportsOSC52(term) {
			t.Fatalf("SupportsOSC52(%q) = true, want false", term)
		}
	}
}
