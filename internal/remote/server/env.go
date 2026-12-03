package server

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// enrichLoginPATH resolves the user's login shell PATH once (with a short
// timeout) and appends common developer tool locations so tools installed via
// Homebrew, Go, Cargo, pipx, or nvm are discoverable when sunbook --server is
// launched over a non-interactive SSH exec session.
func enrichLoginPATH() {
	shell := defaultShell()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var loginPATH string
	if shell != "" && filepath.IsAbs(shell) {
		// Use -lc (non-interactive login shell) to avoid hangs on interactive prompts.
		cmd := exec.CommandContext(ctx, shell, "-lc", `printf '%s' "$PATH"`)
		cmd.Stdin = nil
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = nil
		if err := cmd.Run(); err == nil {
			loginPATH = strings.TrimSpace(out.String())
		}
	}

	home, _ := os.UserHomeDir()
	var candidates []string
	if loginPATH != "" {
		candidates = append(candidates, strings.Split(loginPATH, string(os.PathListSeparator))...)
	}
	if cur := os.Getenv("PATH"); cur != "" {
		candidates = append(candidates, strings.Split(cur, string(os.PathListSeparator))...)
	}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, "go", "bin"),
			filepath.Join(home, ".cargo", "bin"),
		)
	}
	candidates = append(candidates, "/opt/homebrew/bin", "/usr/local/go/bin", "/usr/local/bin")

	seen := make(map[string]bool, len(candidates))
	merged := make([]string, 0, len(candidates))
	for _, dir := range candidates {
		dir = strings.TrimSpace(dir)
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		merged = append(merged, dir)
	}
	if len(merged) > 0 {
		_ = os.Setenv("PATH", strings.Join(merged, string(os.PathListSeparator)))
	}
}

func defaultShell() string {
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
		if _, err := os.Stat(sh); err == nil {
			return sh
		}
	}
	for _, candidate := range []string{"/bin/zsh", "/bin/bash", "/bin/sh"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "/bin/sh"
}
