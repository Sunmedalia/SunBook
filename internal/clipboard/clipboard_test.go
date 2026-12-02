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
	var c Clipboard
	c.SetInternal("draft")
	if c.Text != "draft" {
		t.Fatalf("unexpected internal clipboard %q", c.Text)
	}
}
