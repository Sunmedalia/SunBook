//go:build unix

package plugin

import (
	"os/exec"
	"syscall"
)

type pluginProcHandle struct{}

func configurePluginCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func attachPluginProcess(_ *exec.Cmd) *pluginProcHandle {
	return nil
}

func killPluginProcess(cmd *exec.Cmd, _ *pluginProcHandle) {
	if cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

func closePluginProcHandle(_ *pluginProcHandle) {}
