//go:build windows

package agent

import "golang.org/x/sys/windows"

var (
	modKernel32CP = windows.NewLazySystemDLL("kernel32.dll")
	procGetOEMCP  = modKernel32CP.NewProc("GetOEMCP")
)

func systemCodePages() (consoleCP, oemCP, acp uint32) {
	if cp, err := windows.GetConsoleOutputCP(); err == nil {
		consoleCP = cp
	}
	if procGetOEMCP.Find() == nil {
		r1, _, _ := procGetOEMCP.Call()
		oemCP = uint32(r1)
	}
	acp = windows.GetACP()
	return consoleCP, oemCP, acp
}
