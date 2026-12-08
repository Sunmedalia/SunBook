//go:build unix

package workspace

import (
	"os/exec"
	"syscall"
)

type formatProcHandle struct{}

func newFormatProcHandle() *formatProcHandle { return nil }

func configureFormatCmd(cmd *exec.Cmd, _ *formatProcHandle) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
}

func (h *formatProcHandle) attach(_ *exec.Cmd) {}

func (h *formatProcHandle) close() {}
