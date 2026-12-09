package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const sandboxExecArg = "--sunbook-plugin-sandbox-exec"

type linuxSandboxPolicy struct {
	RODirs       []string `json:"roDirs"`
	ROFiles      []string `json:"roFiles"`
	RWDirs       []string `json:"rwDirs"`
	RWFiles      []string `json:"rwFiles"`
	AllowNetwork bool     `json:"allowNetwork"`
	ExecPath     string   `json:"execPath"`
	Argv         []string `json:"argv"`
}

var linuxPythonLibrary = regexp.MustCompile(`^(python[0-9]+\.[0-9]+|libpython[0-9]+\.[0-9]+.*\.so.*)$`)

func buildLinuxSandboxPolicy(entry Entry, executable string, args []string, scratch string) linuxSandboxPolicy {
	roDirs := []string{
		"/usr",
		"/bin",
		"/sbin",
		"/lib",
		"/lib64",
		"/lib32",
		"/etc/ssl",
		"/etc/pki",
		"/etc/ca-certificates",
		"/etc/alternatives",
		"/etc/ld.so.conf.d",
		"/proc/self",
		entry.Directory,
	}
	roDirs = append(roDirs, linuxPythonRuntimePaths(executable)...)

	roFiles := []string{
		executable,
		"/etc/ld.so.cache",
		"/etc/ld.so.conf",
		"/etc/localtime",
		"/dev/random",
		"/dev/urandom",
		"/dev/zero",
		"/proc/stat",
		"/proc/meminfo",
		"/proc/loadavg",
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil && resolved != executable {
		roFiles = append(roFiles, resolved)
	}
	if entry.Manifest.Allows(Network) {
		roDirs = append(roDirs, "/run/systemd/resolve")
		roFiles = append(roFiles,
			"/etc/resolv.conf",
			"/etc/hosts",
			"/etc/nsswitch.conf",
			"/etc/gai.conf",
			"/etc/services",
			"/etc/protocols",
		)
	}

	argv := make([]string, 0, 1+len(args))
	argv = append(argv, executable)
	argv = append(argv, args...)

	return linuxSandboxPolicy{
		RODirs:       dedupeStrings(roDirs),
		ROFiles:      dedupeStrings(roFiles),
		RWDirs:       []string{scratch},
		RWFiles:      []string{"/dev/null"},
		AllowNetwork: entry.Manifest.Allows(Network),
		ExecPath:     executable,
		Argv:         argv,
	}
}

func (p linuxSandboxPolicy) encode() (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func decodeLinuxSandboxPolicy(raw string) (linuxSandboxPolicy, error) {
	var p linuxSandboxPolicy
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return linuxSandboxPolicy{}, err
	}
	if p.ExecPath == "" || len(p.Argv) == 0 {
		return linuxSandboxPolicy{}, fmt.Errorf("invalid sandbox policy: missing exec path")
	}
	return p, nil
}

func linuxPythonRuntimePaths(executable string) []string {
	executables := []string{executable}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil && resolved != executable {
		executables = append(executables, resolved)
	}
	var paths []string
	for _, exe := range executables {
		bin := filepath.Dir(exe)
		if filepath.Base(bin) != "bin" || !strings.HasPrefix(filepath.Base(exe), "python") {
			continue
		}
		root := filepath.Dir(bin)
		for _, libName := range []string{"lib", "lib64"} {
			lib := filepath.Join(root, libName)
			entries, _ := os.ReadDir(lib)
			for _, e := range entries {
				if linuxPythonLibrary.MatchString(e.Name()) {
					path := filepath.Join(lib, e.Name())
					if canonical, err := filepath.EvalSymlinks(path); err == nil {
						paths = append(paths, canonical)
					}
				}
			}
		}
	}
	return paths
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func linuxIsolationDescription(abi int, m Manifest) string {
	if abi < 1 {
		return "Landlock unavailable; unrestricted"
	}
	if m.Allows(Network) {
		return fmt.Sprintf("Landlock v%d; network allowed", abi)
	}
	if abi >= 4 {
		return fmt.Sprintf("Landlock v%d; network blocked", abi)
	}
	return fmt.Sprintf("Landlock v%d; network unrestricted", abi)
}

func linuxFileAccessDescription(abi int) string {
	if abi < 1 {
		return "Files: current user access; kernel Landlock unavailable"
	}
	return "Files: Landlock plugin/runtime reads; private temporary writes"
}
