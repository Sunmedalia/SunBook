package config

import (
	"fmt"
	"strings"
)

// SSHRecentTarget remembers a recently opened remote host and folder.
type SSHRecentTarget struct {
	Host     string `json:"host"`
	User     string `json:"user,omitempty"`
	Port     int    `json:"port,omitempty"`
	Path     string `json:"path,omitempty"`
	LastUsed string `json:"lastUsed,omitempty"`
}

// ServerOverride configures per-SSH-host overrides for a built-in LSP server.
// Args, Fallbacks, and Disabled are pointer-typed so an SSH host can
// distinguish omitted (nil, inherit global value) from explicit empty slices
// ([]), or explicit re-enable (false), across JSON serialization round-trips.
type ServerOverride struct {
	Command               string            `json:"command,omitempty"`
	Args                  *[]string         `json:"args,omitempty"`
	Fallbacks             *[]ServerCommand  `json:"fallbacks,omitempty"`
	Env                   map[string]string `json:"env,omitempty"`
	Disabled              *bool             `json:"disabled,omitempty"`
	Settings              map[string]any    `json:"settings,omitempty"`
	InitializationOptions map[string]any    `json:"initializationOptions,omitempty"`
	InitTimeoutSec        int               `json:"initTimeoutSec,omitempty"`
	CacheKey              string            `json:"cacheKey,omitempty"`
}

// StringSlicePtr returns a pointer to a non-nil copy of s so JSON marshaling
// preserves explicit empty slices ("args": []) instead of omitting them.
func StringSlicePtr(s []string) *[]string {
	cp := make([]string, len(s))
	copy(cp, s)
	return &cp
}

// ServerCommandSlicePtr returns a pointer to a non-nil copy of s so JSON
// marshaling preserves explicit empty slices ("fallbacks": []) instead of
// omitting them.
func ServerCommandSlicePtr(s []ServerCommand) *[]ServerCommand {
	cp := make([]ServerCommand, len(s))
	copy(cp, s)
	return &cp
}

// SSHForwardedPortConfig remembers a saved per-host port forward rule.
type SSHForwardedPortConfig struct {
	LocalPort  int    `json:"localPort,omitempty"`
	RemoteHost string `json:"remoteHost,omitempty"`
	RemotePort int    `json:"remotePort"`
	Label      string `json:"label,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
}

// SSHHostConfig holds per-host overrides keyed by SSH config alias or hostname.
type SSHHostConfig struct {
	Shell          string                    `json:"shell,omitempty"`
	ServerBinary   string                    `json:"serverBinary,omitempty"`
	ForwardAgent   bool                      `json:"forwardAgent,omitempty"`
	ExtraPaths     []string                  `json:"extraPaths,omitempty"`
	Tools          map[string]string         `json:"tools,omitempty"`
	Servers        map[string]ServerOverride `json:"servers,omitempty"`
	ForwardedPorts []SSHForwardedPortConfig  `json:"forwardedPorts,omitempty"`
}

// SSHConfig configures Remote-SSH transport and remote SunBook server deployment.
type SSHConfig struct {
	ConfigFile           string                   `json:"configFile,omitempty"`
	Binary               string                   `json:"binary,omitempty"`
	ServerDownload       string                   `json:"serverDownload,omitempty"` // auto | local | remote | off
	UseGHProxy           *bool                    `json:"useGHProxy,omitempty"`
	LocalServerBinary    string                   `json:"localServerBinary,omitempty"`
	AllowDevCrossBuild   *bool                    `json:"allowDevCrossBuild,omitempty"`
	ConnectTimeoutSec    int                      `json:"connectTimeoutSec,omitempty"`
	ServerIdleTimeoutSec int                      `json:"serverIdleTimeoutSec,omitempty"`
	UseControlMaster     *bool                    `json:"useControlMaster,omitempty"`
	ExtraPaths           []string                 `json:"extraPaths,omitempty"`
	RemoteWatcher        *bool                    `json:"remoteWatcher,omitempty"`
	AutoForwardPorts     string                   `json:"autoForwardPorts,omitempty"` // off | notify | auto
	RecentTargets        []SSHRecentTarget        `json:"recentTargets,omitempty"`
	Hosts                map[string]SSHHostConfig `json:"hosts,omitempty"`
}

func defaultSSHConfig() SSHConfig {
	t := true
	rw := true
	return SSHConfig{
		Binary:               "ssh",
		ServerDownload:       "auto",
		AllowDevCrossBuild:   &t,
		ConnectTimeoutSec:    20,
		ServerIdleTimeoutSec: 1800,
		UseControlMaster:     &t,
		RemoteWatcher:        &rw,
		AutoForwardPorts:     "notify",
		Hosts:                map[string]SSHHostConfig{},
	}
}

func (c *Config) normalizeSSH() error {
	if strings.TrimSpace(c.SSH.Binary) == "" {
		c.SSH.Binary = "ssh"
	}
	if strings.TrimSpace(c.SSH.ServerDownload) == "" {
		c.SSH.ServerDownload = "auto"
	}
	switch c.SSH.ServerDownload {
	case "auto", "local", "remote", "off":
	default:
		return fmt.Errorf("ssh.serverDownload must be auto, local, remote, or off")
	}
	if c.SSH.ConnectTimeoutSec <= 0 {
		c.SSH.ConnectTimeoutSec = 20
	}
	if c.SSH.ConnectTimeoutSec > 300 {
		return fmt.Errorf("ssh.connectTimeoutSec must be between 1 and 300")
	}
	if c.SSH.ServerIdleTimeoutSec < 0 {
		return fmt.Errorf("ssh.serverIdleTimeoutSec must be >= 0")
	}
	if c.SSH.ServerIdleTimeoutSec == 0 {
		c.SSH.ServerIdleTimeoutSec = 1800
	}
	if c.SSH.UseControlMaster == nil {
		t := true
		c.SSH.UseControlMaster = &t
	}
	if c.SSH.AllowDevCrossBuild == nil {
		t := true
		c.SSH.AllowDevCrossBuild = &t
	}
	if c.SSH.RemoteWatcher == nil {
		t := true
		c.SSH.RemoteWatcher = &t
	}
	if strings.TrimSpace(c.SSH.AutoForwardPorts) == "" {
		c.SSH.AutoForwardPorts = "notify"
	}
	switch c.SSH.AutoForwardPorts {
	case "off", "notify", "auto":
	default:
		return fmt.Errorf("ssh.autoForwardPorts must be off, notify, or auto")
	}
	if c.SSH.Hosts == nil {
		c.SSH.Hosts = map[string]SSHHostConfig{}
	}
	for host, hc := range c.SSH.Hosts {
		for _, fp := range hc.ForwardedPorts {
			if fp.RemotePort < 1 || fp.RemotePort > 65535 {
				return fmt.Errorf("ssh.hosts.%s.forwardedPorts remotePort must be between 1 and 65535", host)
			}
			if fp.LocalPort < 0 || fp.LocalPort > 65535 {
				return fmt.Errorf("ssh.hosts.%s.forwardedPorts localPort must be between 0 and 65535", host)
			}
		}
	}
	return nil
}

// EffectiveSSHRemoteWatcher reports whether event-driven remote file watching is enabled.
func (c Config) EffectiveSSHRemoteWatcher() bool {
	if c.SSH.RemoteWatcher == nil {
		return true
	}
	return *c.SSH.RemoteWatcher
}

// EffectiveSSHAutoForwardPorts returns normalized ssh.autoForwardPorts ("off"|"notify"|"auto").
func (c Config) EffectiveSSHAutoForwardPorts() string {
	switch c.SSH.AutoForwardPorts {
	case "off", "notify", "auto":
		return c.SSH.AutoForwardPorts
	default:
		return "notify"
	}
}

// EffectiveSSHUseGHProxy returns ssh.useGHProxy if set, else pluginUseGHProxy.
func (c Config) EffectiveSSHUseGHProxy() bool {
	if c.SSH.UseGHProxy != nil {
		return *c.SSH.UseGHProxy
	}
	return c.PluginUseGHProxy
}

// EffectiveSSHControlMaster reports whether OpenSSH ControlMaster reuse is enabled.
func (c Config) EffectiveSSHControlMaster() bool {
	if c.SSH.UseControlMaster == nil {
		return true
	}
	return *c.SSH.UseControlMaster
}

// EffectiveSSHAllowDevCrossBuild reports whether dev builds may cross-compile locally.
func (c Config) EffectiveSSHAllowDevCrossBuild() bool {
	if c.SSH.AllowDevCrossBuild == nil {
		return true
	}
	return *c.SSH.AllowDevCrossBuild
}

// SaveSSHConfig persists the SSH configuration section atomically.
func SaveSSHConfig(path string, sshCfg SSHConfig) error {
	return saveSettings(path, map[string]any{"ssh": sshCfg})
}
