//go:build windows

package terminal

import (
	"os"
	"os/exec"
	"strings"
)

// DefaultShell returns the preferred interactive shell on Windows:
// $SHELL (when set and resolvable), PowerShell 7 (pwsh.exe),
// Windows PowerShell (powershell.exe), %COMSPEC%, or cmd.exe.
func DefaultShell() string {
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
		if resolved, err := exec.LookPath(sh); err == nil {
			return resolved
		}
	}
	for _, candidate := range []string{"pwsh.exe", "powershell.exe"} {
		if resolved, err := exec.LookPath(candidate); err == nil {
			return resolved
		}
	}
	if comspec := strings.TrimSpace(os.Getenv("COMSPEC")); comspec != "" {
		if resolved, err := exec.LookPath(comspec); err == nil {
			return resolved
		}
		return comspec
	}
	if resolved, err := exec.LookPath("cmd.exe"); err == nil {
		return resolved
	}
	return "cmd.exe"
}
