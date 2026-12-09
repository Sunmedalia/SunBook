//go:build unix

package agent

import (
	"os/exec"
	"syscall"
)

// configureCommandProcGroup runs cmd in its own process group and makes context
// cancellation (timeout / user cancel) kill the whole group, so background
// children ("npm run dev &") cannot outlive the command or hold its pipes open.
func configureCommandProcGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return cmd.Process.Kill()
	}
}

// killCommandProcGroup reaps any processes left in cmd's group after it exits.
func killCommandProcGroup(cmd *exec.Cmd) {
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
