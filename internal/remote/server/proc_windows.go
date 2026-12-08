//go:build windows

package server

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
}

func signalProcessGroupHUP(int)  {}
func signalProcessGroupTERM(int) {}
func signalProcessGroupKILL(int) {}

func processGroupAlive(int) bool { return false }
