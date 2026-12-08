//go:build windows

package clipboard

import (
	"errors"
	"fmt"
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
	hwndMessage       = ^uintptr(2)     // (HWND)-3, message-only window parent
)

var (
	modUser32Clip       = windows.NewLazySystemDLL("user32.dll")
	modKernel32Clip     = windows.NewLazySystemDLL("kernel32.dll")
	procCreateWindowExW = modUser32Clip.NewProc("CreateWindowExW")
	procDestroyWindow   = modUser32Clip.NewProc("DestroyWindow")
	procOpenClipboard   = modUser32Clip.NewProc("OpenClipboard")
	procCloseClipboard  = modUser32Clip.NewProc("CloseClipboard")
	procEmptyClipboard  = modUser32Clip.NewProc("EmptyClipboard")
	procGetClipboard    = modUser32Clip.NewProc("GetClipboardData")
	procSetClipboard    = modUser32Clip.NewProc("SetClipboardData")
	procGlobalAlloc     = modKernel32Clip.NewProc("GlobalAlloc")
	procGlobalFree      = modKernel32Clip.NewProc("GlobalFree")
	procGlobalLock      = modKernel32Clip.NewProc("GlobalLock")
	procGlobalUnlock    = modKernel32Clip.NewProc("GlobalUnlock")
	procGlobalSize      = modKernel32Clip.NewProc("GlobalSize")
	procRtlMoveMemory   = modKernel32Clip.NewProc("RtlMoveMemory")

	staticClassName = windows.StringToUTF16Ptr("STATIC")
	emptyWindowName = windows.StringToUTF16Ptr("")

	errClipboardNoWindow = errors.New("create clipboard owner window")
	errClipboardOpen     = errors.New("open Windows clipboard")
	errClipboardAlloc    = errors.New("allocate Windows clipboard memory")
	errClipboardEmpty    = errors.New("empty Windows clipboard")
	errClipboardSet      = errors.New("set Windows clipboard data")
)

func platformClipboardAvailable() bool { return true }

func createClipboardOwnerWindow() (uintptr, error) {
	hwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(staticClassName)),
		uintptr(unsafe.Pointer(emptyWindowName)),
		0,
		0, 0, 0, 0,
		hwndMessage,
		0,
		0,
		0,
	)
	if hwnd == 0 {
		return 0, fmt.Errorf("%w: %w", errClipboardNoWindow, err)
	}
	return hwnd, nil
}

func openWinClipboard(hwnd uintptr) error {
	var lastErr error
	for i := 0; i < 5; i++ {
		r1, _, err := procOpenClipboard.Call(hwnd)
		if r1 != 0 {
			return nil
		}
		lastErr = err
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("%w: %w", errClipboardOpen, lastErr)
}

func allocClipboardUTF16(s string) (uintptr, error) {
	u16 := utf16.Encode([]rune(s))
	u16 = append(u16, 0)
	byteLen := uintptr(len(u16) * 2)

	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return 0, fmt.Errorf("%w: %w", errClipboardAlloc, err)
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return 0, fmt.Errorf("%w: %w", errClipboardAlloc, err)
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), byteLen)
	runtime.KeepAlive(u16)
	_, _, _ = procGlobalUnlock.Call(hMem)
	return hMem, nil
}

func writeWinClipboard(s string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Prepare clipboard payload before opening or emptying the clipboard so a
	// failed allocation never clears existing user clipboard contents.
	hMem, err := allocClipboardUTF16(s)
	if err != nil {
		return err
	}
	freeMem := true
	defer func() {
		if freeMem {
			_, _, _ = procGlobalFree.Call(hMem)
		}
	}()

	// Per Win32 OpenClipboard documentation, passing NULL to OpenClipboard and
	// then calling EmptyClipboard sets the clipboard owner to NULL and causes
	// SetClipboardData to fail. Use a dedicated message-only HWND on this locked
	// OS thread; once SetClipboardData succeeds with non-NULL hMem, the OS owns
	// the data and retains it after DestroyWindow.
	hwnd, err := createClipboardOwnerWindow()
	if err != nil {
		return err
	}
	defer procDestroyWindow.Call(hwnd)

	if err := openWinClipboard(hwnd); err != nil {
		return err
	}
	defer procCloseClipboard.Call()

	if r1, _, err := procEmptyClipboard.Call(); r1 == 0 {
		return fmt.Errorf("%w: %w", errClipboardEmpty, err)
	}
	if r1, _, err := procSetClipboard.Call(cfUnicodeText, hMem); r1 == 0 {
		return fmt.Errorf("%w: %w", errClipboardSet, err)
	}
	// Ownership of hMem transfers to the OS once SetClipboardData succeeds.
	freeMem = false
	return nil
}

func platformClipboardWrite(s string) bool {
	return writeWinClipboard(s) == nil
}

func platformClipboardRead() (string, bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := openWinClipboard(0); err != nil {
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
