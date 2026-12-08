package server

import (
	"os"
	"path/filepath"
	"strings"

	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

// remoteToolsDir returns ~/.sunbook-server/tools so remote managed tools live
// alongside ~/.sunbook-server/bin and ~/.sunbook-server/run.
func remoteToolsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(os.TempDir(), "sunbook-server-tools")
	}
	return filepath.Join(home, ".sunbook-server", "tools")
}

// configureServerTools wires the headless remote server's LocalBackend with
// SunBook's unified 6-tier tool resolver and ~/.sunbook-server/tools managed
// tools root. Unless skipEnvProbe is set (in tests), it kicks off a non-blocking
// Tier 6 background probe so login shell and toolchain dirs are warmed quickly.
func configureServerTools(local *workspace.LocalBackend, skipEnvProbe bool) {
	if local == nil {
		return
	}
	toolsDir := remoteToolsDir()
	cfg := toolpath.ResolverConfig{
		ManagedBinDir:      filepath.Join(toolsDir, "bin"),
		ShellProbeMode:     toolpath.ShellProbeLogin,
		DetectMason:        true,
		DisableSystemProbe: skipEnvProbe,
	}
	local.ConfigureTools(cfg, toolsDir)
	if !skipEnvProbe {
		local.ToolResolver().StartBackgroundProbe()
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
