//go:build unix

package agent

import (
	"io"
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

// ConfigureBackgroundCmd places background helper processes (MCP servers,
// lifecycle hooks) in their own process group for clean tree termination.
// Unlike configureCommandProcGroup, it only wraps cmd.Cancel when cmd was
// created with exec.CommandContext (cmd.Cancel != nil), so long-lived
// exec.Command children (such as stdio MCP servers) start cleanly.
func ConfigureBackgroundCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if cmd.Cancel != nil {
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			return cmd.Process.Kill()
		}
	}
}

type unixProcGroupCloser struct {
	cmd *exec.Cmd
}

func (c unixProcGroupCloser) Close() error {
	killCommandProcGroup(c.cmd)
	return nil
}

// AttachProcessJob returns a closer that kills the subprocess's process group.
func AttachProcessJob(cmd *exec.Cmd) io.Closer {
	return unixProcGroupCloser{cmd: cmd}
}
