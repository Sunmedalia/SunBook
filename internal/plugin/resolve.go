package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sunbook/internal/toolpath"
)

var windowsExecExts = []string{".exe", ".com", ".cmd", ".bat"}

func hasWindowsExecExt(path string) bool {
	lower := strings.ToLower(path)
	for _, ext := range windowsExecExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// resolveRelativeExecutableForOS resolves a relative or absolute plugin binary
// path. On Windows, when path lacks an explicit Windows executable extension,
// native Windows executables (.exe, .com, .cmd, .bat) are preferred ahead of
// an extensionless file so multi-platform directories containing both Unix and
// Windows binaries automatically pick the Windows binary.
func resolveRelativeExecutableForOS(goos, path string, statFn func(string) (os.FileInfo, error)) string {
	if goos != "windows" || hasWindowsExecExt(path) {
		return path
	}
	for _, ext := range windowsExecExts {
		cand := path + ext
		if info, err := statFn(cand); err == nil && info != nil && !info.IsDir() {
			return cand
		}
	}
	return path
}

func isWindowsAppsStubPath(p string) bool {
	norm := strings.ReplaceAll(strings.ToLower(p), "/", `\`)
	return strings.Contains(norm, `\microsoft\windowsapps\`)
}

// prioritizeNonWindowsApps deduplicates candidate paths (case-insensitively)
// and orders real installations before Microsoft\WindowsApps App Execution
// Aliases so genuine interpreters win ahead of Microsoft Store stubs while
// still permitting real Store-installed Python builds if they pass probing.
func prioritizeNonWindowsApps(paths []string) []string {
	var regular, storeApps []string
	seen := make(map[string]bool, len(paths))
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		key := strings.ToLower(filepath.Clean(p))
		if seen[key] {
			continue
		}
		seen[key] = true
		if isWindowsAppsStubPath(p) {
			storeApps = append(storeApps, p)
		} else {
			regular = append(regular, p)
		}
	}
	return append(regular, storeApps...)
}

type python3ProbeKey struct {
	path    string
	extra   string
	size    int64
	modNano int64
}

var (
	python3ProbeMu    sync.Mutex
	python3ProbeCache = map[python3ProbeKey]bool{}
)

func resolveWindowsPython3(ctx context.Context) (string, []string, bool) {
	return resolveWindowsPython3With(
		func(name string) []string {
			return lookupWindowsCommandCandidates(ctx, name)
		},
		func(path string, extraArgs ...string) bool {
			return probePython3Executable(ctx, path, extraArgs...)
		},
	)
}

// resolveWindowsPython3With resolves a working Python 3 command for manifests
// declaring "python3" on Windows: python3 -> python -> py -3, verifying each
// candidate actually runs Python 3 (skipping Store stubs and Python 2).
func resolveWindowsPython3With(lookup func(string) []string, probe func(string, ...string) bool) (string, []string, bool) {
	specs := []struct {
		name      string
		extraArgs []string
	}{
		{name: "python3"},
		{name: "python"},
		{name: "py", extraArgs: []string{"-3"}},
	}
	for _, spec := range specs {
		for _, cand := range prioritizeNonWindowsApps(lookup(spec.name)) {
			if probe(cand, spec.extraArgs...) {
				return cand, append([]string(nil), spec.extraArgs...), true
			}
		}
	}
	return "", nil, false
}

func lookupWindowsCommandCandidates(ctx context.Context, name string) []string {
	var out []string
	if res, err := toolpath.FromContext(ctx).Resolve(toolpath.ResolveRequest{
		ToolID:            name,
		Primary:           toolpath.Candidate{Command: name},
		AllowProjectLocal: false,
	}); err == nil && res.Path != "" {
		out = append(out, res.Path)
	}
	if p, err := exec.LookPath(name); err == nil && p != "" {
		out = append(out, p)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		dir = strings.TrimSpace(dir)
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		for _, ext := range windowsExecExts {
			cand := filepath.Join(dir, name+ext)
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				out = append(out, cand)
				break
			}
		}
	}
	return prioritizeNonWindowsApps(out)
}

func python3ProbeEnv() []string {
	var env []string
	for _, key := range []string{
		"SystemRoot", "WINDIR", "SystemDrive", "COMSPEC", "PATHEXT",
		"TEMP", "TMP", "LOCALAPPDATA", "APPDATA", "USERPROFILE",
		"PY_PYTHON", "PY_PYTHON3",
	} {
		if value, ok := os.LookupEnv(key); ok && !strings.ContainsRune(value, 0) {
			env = append(env, key+"="+value)
		}
	}
	return append(env, "PYTHONNOUSERSITE=1", "PYTHONDONTWRITEBYTECODE=1")
}

func probePython3Executable(ctx context.Context, path string, extraArgs ...string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	key := python3ProbeKey{
		path:    strings.ToLower(filepath.Clean(path)),
		extra:   strings.Join(extraArgs, "\x00"),
		size:    info.Size(),
		modNano: info.ModTime().UnixNano(),
	}
	python3ProbeMu.Lock()
	if cached, ok := python3ProbeCache[key]; ok {
		python3ProbeMu.Unlock()
		return cached
	}
	python3ProbeMu.Unlock()

	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmdArgs := append([]string(nil), extraArgs...)
	cmdArgs = append(cmdArgs, "-c", "import sys; raise SystemExit(0 if sys.version_info[0] >= 3 else 1)")
	cmd := exec.CommandContext(probeCtx, path, cmdArgs...)
	cmd.Env = python3ProbeEnv()
	configurePluginCmd(cmd)
	ok := cmd.Run() == nil

	python3ProbeMu.Lock()
	if len(python3ProbeCache) >= 64 {
		clear(python3ProbeCache)
	}
	python3ProbeCache[key] = ok
	python3ProbeMu.Unlock()
	return ok
}
