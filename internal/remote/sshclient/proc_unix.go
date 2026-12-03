//go:build unix

package sshclient

import (
	"os/exec"
	"syscall"
)

// detachControllingTTY puts the ssh child process in a new session so OpenSSH
// cannot hijack the editor's controlling terminal and instead routes prompts
// through SSH_ASKPASS.
func detachControllingTTY(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
