//go:build !unix && !windows

package agent

import (
	"io"
	"os/exec"
)

func configureCommandProcGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
}

func killCommandProcGroup(_ *exec.Cmd) {}

// ConfigureBackgroundCmd is a no-op on platforms without console window flags.
func ConfigureBackgroundCmd(_ *exec.Cmd) {}

type noopCloser struct{}

func (noopCloser) Close() error { return nil }

// AttachProcessJob returns a no-op closer on platforms without OS job objects.
func AttachProcessJob(_ *exec.Cmd) io.Closer {
	return noopCloser{}
}
