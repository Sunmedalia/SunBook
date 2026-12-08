//go:build !windows

package updater

import (
	"context"
	"errors"
	"os"
)

func defaultRenameBinary(stagedPath, targetPath string) error {
	return os.Rename(stagedPath, targetPath)
}

func recoverPendingSwap(context.Context, string) error {
	return nil
}

func runSwapHelperPlatform([]string) error {
	return errors.New("swap helper is only supported on Windows")
}

func stagedReferencedByJournal(string, string) bool {
	return false
}
