//go:build windows

package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

func targetLockPath(targetPath string) string {
	return filepath.Join(filepath.Dir(targetPath), ".sunbook-update-"+filepath.Base(targetPath)+".lock")
}

func swapLockPath(targetPath string) string {
	return filepath.Join(filepath.Dir(targetPath), ".sunbook-swap-"+filepath.Base(targetPath)+".lock")
}

// withTargetLock serializes binary replacements targeting targetPath using a
// Windows kernel byte-range lock (LockFileEx). Because the lock is tied to the
// OS file handle, the kernel automatically releases it immediately if the
// holding process crashes or is terminated.
func withTargetLock(ctx context.Context, targetPath string, fn func() error) error {
	return withLockFile(ctx, targetLockPath(targetPath), fn)
}

func withLockFile(ctx context.Context, lockPath string, fn func() error) error {
	lockPathUTF16, err := windows.UTF16PtrFromString(lockPath)
	if err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Omit FILE_SHARE_DELETE so os.Remove from a releasing peer never puts
		// an actively opened lock file into Windows delete-pending state while
		// another waiter holds a handle to it.
		h, openErr := windows.CreateFile(
			lockPathUTF16,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
			nil,
			windows.OPEN_ALWAYS,
			windows.FILE_ATTRIBUTE_NORMAL,
			0,
		)
		if openErr != nil {
			if errors.Is(openErr, windows.ERROR_SHARING_VIOLATION) || errors.Is(openErr, windows.ERROR_LOCK_VIOLATION) {
				if waitErr := sleepWithContext(ctx, 20*time.Millisecond); waitErr != nil {
					return waitErr
				}
				continue
			}
			return openErr
		}

		var ol windows.Overlapped
		lockErr := windows.LockFileEx(
			h,
			windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
			0,
			1,
			0,
			&ol,
		)
		if lockErr != nil {
			_ = windows.CloseHandle(h)
			if errors.Is(lockErr, windows.ERROR_LOCK_VIOLATION) || errors.Is(lockErr, windows.ERROR_SHARING_VIOLATION) || errors.Is(lockErr, windows.ERROR_IO_PENDING) {
				if waitErr := sleepWithContext(ctx, 20*time.Millisecond); waitErr != nil {
					return waitErr
				}
				continue
			}
			return lockErr
		}

		defer func() {
			var uol windows.Overlapped
			_ = windows.UnlockFileEx(h, 0, 1, 0, &uol)
			_ = windows.CloseHandle(h)
			// Best-effort cleanup after releasing handle; fails harmlessly if
			// another waiter already has the file open (which will clean it up
			// when it releases).
			_ = os.Remove(lockPath)
		}()
		return fn()
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
