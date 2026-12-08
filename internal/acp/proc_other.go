//go:build !unix

package acp

import "os/exec"

func configureProcGroup(_ *exec.Cmd) {}

func signalProcGroupTerm(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}

func signalProcGroupKill(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
