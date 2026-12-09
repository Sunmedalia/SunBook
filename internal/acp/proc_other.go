//go:build !unix

package acp

import (
	"os"
	"os/exec"
)

func configureProcGroup(_ *exec.Cmd) {}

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
