//go:build !(darwin || linux || freebsd || openbsd || netbsd || dragonfly || windows)

package updater

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

func withTargetLock(ctx context.Context, targetPath string, fn func() error) error {
	lockPath := filepath.Join(filepath.Dir(targetPath), ".sunbook-update-"+filepath.Base(targetPath)+".lock")
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			if os.IsExist(err) {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(20 * time.Millisecond):
					continue
				}
			}
			return err
		}
		_ = f.Close()
		defer os.Remove(lockPath)
		return fn()
	}
}
