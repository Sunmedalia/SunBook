//go:build darwin || linux || freebsd || openbsd || netbsd || dragonfly

package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// withTargetLock serializes binary replacements targeting targetPath across
// concurrent processes. It verifies inode identity after acquiring LOCK_EX so
// unlinking the lock file before unlock stays race-free and leaves no stale
// lock files in bin directories.
func withTargetLock(ctx context.Context, targetPath string, fn func() error) error {
	lockPath := filepath.Join(filepath.Dir(targetPath), ".sunbook-update-"+filepath.Base(targetPath)+".lock")
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		lockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if lockErr != nil {
			_ = f.Close()
			if errors.Is(lockErr, syscall.EWOULDBLOCK) || errors.Is(lockErr, syscall.EAGAIN) {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(20 * time.Millisecond):
					continue
				}
			}
			return lockErr
		}
		stPath, errPath := os.Stat(lockPath)
		stFD, errFD := f.Stat()
		if errPath == nil && errFD == nil && os.SameFile(stPath, stFD) {
			defer func() {
				_ = os.Remove(lockPath)
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}()
			return fn()
		}
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}
