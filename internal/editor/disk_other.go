//go:build !unix && !windows

package editor

import "os"

func fileIdentity(_ os.FileInfo) (dev, ino uint64, ok bool) {
	return 0, 0, false
}

func renameAtomic(src, dst string) error {
	return os.Rename(src, dst)
}
