//go:build !unix && !windows

package acp

import (
	"os"
	"os/exec"
)

func configureProcGroup(_ *exec.Cmd) {}

func attachProcGroupJob(_ *exec.Cmd) func() { return nil }

func signalProcGroupTerm(pid int) {
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

func signalProcGroupKill(pid int) {
	signalProcGroupTerm(pid)
}

func procGroupAlive(_ int) bool { return false }

func reapLingeringProcGroup(_ int) {}
