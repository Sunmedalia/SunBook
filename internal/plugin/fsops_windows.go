//go:build windows

package plugin

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

const (
	winPluginFSRetryMaxAttempts = 15
	winPluginFSRetryBaseDelay   = 20 * time.Millisecond
)

func isTransientWinPluginFSErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_DIR_NOT_EMPTY)
}

func retryWinPluginFS(op func() error) error {
	var err error
	delay := winPluginFSRetryBaseDelay
	for attempt := 0; attempt < winPluginFSRetryMaxAttempts; attempt++ {
		err = op()
		if err == nil || !isTransientWinPluginFSErr(err) {
			return err
		}
		time.Sleep(delay)
		if delay < 50*time.Millisecond {
			delay += 10 * time.Millisecond
		}
	}
	return err
}

func renamePluginDir(src, dst string) error {
	return retryWinPluginFS(func() error {
		return os.Rename(src, dst)
	})
}

func removeAllPluginDir(path string) error {
	return retryWinPluginFS(func() error {
		return os.RemoveAll(path)
	})
}
