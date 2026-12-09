//go:build !darwin

package agent

import (
	"context"
	"os/exec"
	"runtime"
)

func buildSandboxedShellCommand(ctx context.Context, _, cwd, command string, _ bool) *exec.Cmd {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd.exe", "/C", command)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", command)
	}
	cmd.Dir = cwd
	return cmd
}
