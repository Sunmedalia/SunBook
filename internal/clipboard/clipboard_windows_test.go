//go:build windows

package clipboard

import "testing"

func TestWindowsClipboardRoundTripUnicode(t *testing.T) {
	var c Clipboard
	want := "SunBook Windows 剪贴板 🚀\nLine 2"
	if !c.Write(want) {
		t.Skip("Windows clipboard unavailable in current session")
	}
	got, ok := c.Read()
	if !ok {
		t.Fatal("Read returned ok=false after Write succeeded")
	}
	if got != want {
		t.Fatalf("clipboard round-trip mismatch: got %q, want %q", got, want)
	}
}
