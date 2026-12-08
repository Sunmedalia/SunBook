//go:build !windows

package terminal

import "os"

// DefaultShell returns the preferred interactive shell on Unix systems.
func DefaultShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return "/bin/sh"
}
