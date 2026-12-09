//go:build !windows

package plugin

import "os"

func renamePluginDir(src, dst string) error {
	return os.Rename(src, dst)
}

func removeAllPluginDir(path string) error {
	return os.RemoveAll(path)
}
