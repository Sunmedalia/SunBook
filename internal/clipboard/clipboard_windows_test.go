//go:build windows

package clipboard

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

func isNoDesktopClipboardErr(err error) bool {
	if errors.Is(err, errClipboardNoWindow) {
		return true
	}
	if errors.Is(err, errClipboardOpen) && errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return true
	}
	return false
}

func TestWindowsClipboardRoundTripUnicode(t *testing.T) {
	want := "SunBook Windows 剪贴板 🚀\nLine 2"
	if err := writeWinClipboard(want); err != nil {
		if isNoDesktopClipboardErr(err) {
			t.Skipf("Windows desktop session unavailable: %v", err)
		}
		t.Fatalf("writeWinClipboard failed: %v", err)
	}

	got, ok := platformClipboardRead()
	if !ok {
		t.Fatal("platformClipboardRead returned ok=false after writeWinClipboard succeeded")
	}
	if got != want {
		t.Fatalf("clipboard round-trip mismatch after owner HWND destroyed: got %q, want %q", got, want)
	}

	// Verify Clipboard.Write overwrites previous contents cleanly and persists.
	var c Clipboard
	want2 := "Updated clipboard value 中文 ✅"
	if !c.Write(want2) {
		t.Fatal("Clipboard.Write returned false in active desktop session")
	}
	got2, ok := c.Read()
	if !ok || got2 != want2 {
		t.Fatalf("Clipboard.Read = (%q, %v), want (%q, true)", got2, ok, want2)
	}
}
