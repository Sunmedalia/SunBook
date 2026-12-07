//go:build windows

package clipboard

import (
	"runtime"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cfUnicodeText     = 13
	gmemMoveable      = 0x0002
	maxClipboardUTF16 = 8 * 1024 * 1024 // 16 MiB cap
)

var (
	modUser32Clip      = windows.NewLazySystemDLL("user32.dll")
	modKernel32Clip    = windows.NewLazySystemDLL("kernel32.dll")
	procOpenClipboard  = modUser32Clip.NewProc("OpenClipboard")
	procCloseClipboard = modUser32Clip.NewProc("CloseClipboard")
	procEmptyClipboard = modUser32Clip.NewProc("EmptyClipboard")
	procGetClipboard   = modUser32Clip.NewProc("GetClipboardData")
	procSetClipboard   = modUser32Clip.NewProc("SetClipboardData")
	procGlobalAlloc    = modKernel32Clip.NewProc("GlobalAlloc")
	procGlobalFree     = modKernel32Clip.NewProc("GlobalFree")
	procGlobalLock     = modKernel32Clip.NewProc("GlobalLock")
	procGlobalUnlock   = modKernel32Clip.NewProc("GlobalUnlock")
	procGlobalSize     = modKernel32Clip.NewProc("GlobalSize")
	procRtlMoveMemory  = modKernel32Clip.NewProc("RtlMoveMemory")
)

func platformClipboardAvailable() bool { return true }

func openWinClipboard() bool {
	for i := 0; i < 5; i++ {
		r1, _, _ := procOpenClipboard.Call(0)
		if r1 != 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func platformClipboardWrite(s string) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openWinClipboard() {
		return false
	}
	defer procCloseClipboard.Call()

	if r1, _, _ := procEmptyClipboard.Call(); r1 == 0 {
		return false
	}

	u16 := utf16.Encode([]rune(s))
	u16 = append(u16, 0)
	byteLen := uintptr(len(u16) * 2)

	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return false
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return false
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), byteLen)
	runtime.KeepAlive(u16)
	_, _, _ = procGlobalUnlock.Call(hMem)

	if r1, _, _ := procSetClipboard.Call(cfUnicodeText, hMem); r1 == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return false
	}
	// Ownership of hMem transfers to the OS once SetClipboardData succeeds.
	return true
}

func platformClipboardRead() (string, bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if !openWinClipboard() {
		return "", false
	}
	defer procCloseClipboard.Call()

	hMem, _, _ := procGetClipboard.Call(cfUnicodeText)
	if hMem == 0 {
		return "", false
	}
	size, _, _ := procGlobalSize.Call(hMem)
	if size == 0 {
		return "", true
	}
	units := int(size / 2)
	if units > maxClipboardUTF16 {
		units = maxClipboardUTF16
	}
	if units <= 0 {
		return "", true
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return "", false
	}
	buf := make([]uint16, units)
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, uintptr(units*2))
	_, _, _ = procGlobalUnlock.Call(hMem)

	n := len(buf)
	for i, ch := range buf {
		if ch == 0 {
			n = i
			break
		}
	}
	return string(utf16.Decode(buf[:n])), true
}
