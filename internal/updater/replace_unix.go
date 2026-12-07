//go:build !windows

package updater

import "os"

func defaultRenameBinary(stagedPath, targetPath string) error {
	return os.Rename(stagedPath, targetPath)
}
