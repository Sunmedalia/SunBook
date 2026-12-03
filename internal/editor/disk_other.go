//go:build !unix

package editor

import "os"

func fileIdentity(info os.FileInfo) (dev, ino uint64, ok bool) {
	return 0, 0, false
}
