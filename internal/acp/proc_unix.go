//go:build unix

package acp

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

func configureProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func attachProcGroupJob(_ *exec.Cmd) func() { return nil }

func signalProcGroupTerm(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
}

func signalProcGroupKill(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

func procGroupAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(-pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func reapLingeringProcGroup(pid int) {
	if !procGroupAlive(pid) {
		return
	}
	signalProcGroupTerm(pid)
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !procGroupAlive(pid) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	if procGroupAlive(pid) {
		signalProcGroupKill(pid)
		killDeadline := time.Now().Add(150 * time.Millisecond)
		for time.Now().Before(killDeadline) {
			if !procGroupAlive(pid) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}
