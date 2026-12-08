//go:build !darwin && !linux

package plugin

import "os/exec"

func platformIsolationDescription(m Manifest) string {
	return "Process only; network unrestricted"
}

func FileAccessDescription() string {
	return "Files: current user access; no OS filesystem sandbox"
}

// HasOSSandbox reports whether the host enforces an OS-level filesystem sandbox.
func HasOSSandbox() bool {
	return false
}

func isolatedCommand(_ Entry, executable string, args []string, _ string) (*exec.Cmd, error) {
	return exec.Command(executable, args...), nil
}
