//go:build darwin

package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// buildCommand constructs either a regular shell command or, when sandbox is
// requested and macOS Seatbelt (/usr/bin/sandbox-exec) is available, a
// workspace-scoped sandboxed command restricting writes to root and scratch.
func buildSandboxedShellCommand(ctx context.Context, root, cwd, command string, sandbox bool) *exec.Cmd {
	if !sandbox {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
		cmd.Dir = cwd
		return cmd
	}
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err != nil {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
		cmd.Dir = cwd
		return cmd
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		absRoot = root
	}
	if real, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = real
	}
	tmpDir := os.TempDir()
	if real, err := filepath.EvalSymlinks(tmpDir); err == nil {
		tmpDir = real
	}
	esc := func(p string) string {
		p = strings.ReplaceAll(p, `\`, `\\`)
		return strings.ReplaceAll(p, `"`, `\"`)
	}
	profile := fmt.Sprintf(`(version 1)
(allow default)
(deny file-write*)
(allow file-write*
  (subpath "%s")
  (subpath "%s")
  (literal "/dev/null")
  (literal "/dev/tty"))
(deny file-write* (subpath "%s/.git"))
`, esc(absRoot), esc(tmpDir), esc(absRoot))
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", "-p", profile, "/bin/sh", "-c", command)
	cmd.Dir = cwd
	return cmd
}
