//go:build windows

package updater

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func defaultRenameBinary(stagedPath, targetPath string) error {
	dir := filepath.Dir(targetPath)
	base := filepath.Base(targetPath)
	oldPrefix := "." + base + ".old."

	// Best-effort cleanup of stale backup binaries left by previous in-use
	// updates once the older process has exited.
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), oldPrefix) {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
	}

	// Fast path: when targetPath is not currently mapped by a running process,
	// os.Rename replaces it directly without leaving any sibling backup.
	if err := os.Rename(stagedPath, targetPath); err == nil {
		return nil
	}

	// Running Windows executables cannot be overwritten in place, but they can
	// be renamed aside while mapped so the new binary can take targetPath.
	backupPath := filepath.Join(dir, fmt.Sprintf("%s%d.%d", oldPrefix, os.Getpid(), time.Now().UnixNano()))
	if err := os.Rename(targetPath, backupPath); err != nil {
		return err
	}
	if err := os.Rename(stagedPath, targetPath); err != nil {
		// Roll back so targetPath is never left missing.
		_ = os.Rename(backupPath, targetPath)
		return err
	}
	// Best-effort removal (will fail with sharing violation if still executing,
	// and be cleaned up on the next update).
	_ = os.Remove(backupPath)
	return nil
}
