//go:build unix

package plugin

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestManifestSpecialFilesAreRejectedWithoutBlocking(t *testing.T) {
	for _, kind := range []string{"symlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "demo")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			manifest := filepath.Join(dir, "plugin.json")
			var err error
			if kind == "symlink" {
				err = os.Symlink("/etc/passwd", manifest)
			} else {
				err = syscall.Mkfifo(manifest, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := ReadManifest(dir); done <- err }()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("special manifest was accepted")
				}
			case <-time.After(time.Second):
				t.Fatal("plugin discovery blocked on a special file")
			}
		})
	}
}

func TestInstallPreservesExecutableApprovalWithPrivateUmask(t *testing.T) {
	_, entry := fixture(t, "ok", nil)
	executable := filepath.Join(entry.Directory, "local-tool")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(executable, 0755); err != nil {
		t.Fatal(err)
	}
	// Umask is process-wide; this package deliberately has no parallel tests.
	previous := syscall.Umask(0077)
	defer syscall.Umask(previous)
	m := NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
	defer m.Close()
	if _, err := m.Install(entry.Directory); err != nil {
		t.Fatal("private umask broke plugin installation", err)
	}
	info, err := os.Stat(filepath.Join(m.Directory, "demo", "local-tool"))
	if err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("executable mode changed during installation", info, err)
	}
}
