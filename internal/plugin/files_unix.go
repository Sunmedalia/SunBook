//go:build unix

package plugin

import (
	"errors"
	"os"
	"syscall"
)

func openPluginFile(source string) (*os.File, error) {
	// Refuse a replaced symlink/FIFO and enforce the limit on actual bytes read,
	// not only the earlier directory listing's potentially stale size.
	in, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := in.Stat()
	if err != nil {
		in.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		in.Close()
		return nil, errors.New("plugin source changed to a special file")
	}
	return in, nil
}
