package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sunbook/internal/toolpath"
)

var windowsLookupExts = []string{".exe", ".com", ".cmd", ".bat"}

func hasWindowsExecExt(path string) bool {
	lower := strings.ToLower(path)
	for _, ext := range windowsLookupExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func isWindowsBatchExt(path string) bool {
	return toolpath.IsWindowsBatch(path)
}

func validatePluginExecutableForOS(goos, executable string) error {
	if goos == "windows" && isWindowsBatchExt(executable) {
		return fmt.Errorf("refusing to launch Windows batch script %q as plugin command", filepath.Base(executable))
	}
	return nil
}

func sameNormalizedPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	na := strings.ReplaceAll(strings.ToLower(filepath.Clean(a)), "/", `\`)
	nb := strings.ReplaceAll(strings.ToLower(filepath.Clean(b)), "/", `\`)
	return na == nb
}

// isDynamicPythonShim reports whether path/extraArgs/resolvedExe represents a
// dynamic shim or launcher (such as pyenv-win\shims\python.bat, scoop\shims,
// py.exe -3, or any wrapper redirecting to a separate python.exe) whose target
// interpreter can change via global version configs or env vars without the
// shim file itself changing.
func isDynamicPythonShim(path string, extraArgs []string, resolvedExe string) bool {
	if len(extraArgs) > 0 || isWindowsBatchExt(path) {
		return true
	}
	norm := strings.ReplaceAll(strings.ToLower(filepath.Clean(path)), "/", `\`)
	if strings.Contains(norm, `\shims\`) || strings.HasSuffix(norm, `\py.exe`) {
		return true
	}
	if resolvedExe != "" && !sameNormalizedPath(path, resolvedExe) {
		return true
	}
	return false
}

// resolveRelativeExecutableForOS resolves a relative or absolute plugin binary
// path. On Windows, when path lacks an explicit Windows executable extension,
// only a native PE .exe is auto-resolved ahead of an extensionless file so
// multi-platform directories containing both Unix and Windows binaries pick the
// Windows binary without ever routing plugin arguments through cmd.exe (.bat/.cmd).
func resolveRelativeExecutableForOS(goos, path string, statFn func(string) (os.FileInfo, error)) string {
	if goos != "windows" || hasWindowsExecExt(path) {
		return path
	}
	cand := path + ".exe"
	if info, err := statFn(cand); err == nil && info != nil && !info.IsDir() {
		return cand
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

const dynamicShimFailCacheTTL = 45 * time.Second

type python3ProbeKey struct {
	path    string
	extra   string
	size    int64
	modNano int64
	envSig  string
}

type python3ProbeEntry struct {
	ok          bool
	resolvedExe string
	expiresAt   time.Time
}

type python3ProbeOutcome struct {
	ok          bool
	resolvedExe string
	cacheable   bool
}

var (
	python3ProbeMu    sync.Mutex
	python3ProbeCache = map[python3ProbeKey]python3ProbeEntry{}
	python3ProbeNow   = time.Now
)

func python3DynamicShimEnvSignature() string {
	return strings.Join([]string{
		os.Getenv("PYENV_VERSION"),
		os.Getenv("PYENV_ROOT"),
		os.Getenv("PYENV_HOME"),
		os.Getenv("PY_PYTHON"),
		os.Getenv("PY_PYTHON3"),
		os.Getenv("CONDA_PREFIX"),
	}, "\x00")
}

func resolveWindowsPython3(ctx context.Context) (string, []string, bool) {
	return resolveWindowsPython3With(
		func(name string) []string {
			return lookupWindowsCommandCandidates(ctx, name)
		},
		func(path string, extraArgs ...string) (string, bool) {
			return probePython3Executable(ctx, path, extraArgs...)
		},
	)
}

// resolveWindowsPython3With resolves a working Python 3 command for manifests
// declaring "python3" on Windows: python3 -> python -> py -3, verifying each
// candidate actually runs Python 3 (skipping Store stubs and Python 2). When
// probing unwraps a shim or launcher (e.g. pyenv-win .bat, scoop shim, or py -3)
// to a concrete python.exe path, that executable is launched directly with no
// wrapper arguments.
func resolveWindowsPython3With(lookup func(string) []string, probe func(string, ...string) (string, bool)) (string, []string, bool) {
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
			resolvedExe, ok := probe(cand, spec.extraArgs...)
			if !ok {
				continue
			}
			if resolvedExe != "" {
				return resolvedExe, nil, true
			}
			if isWindowsBatchExt(cand) {
				// Never launch a .bat/.cmd shim directly inside the minimal plugin
				// environment if it could not be unwrapped to a concrete python.exe.
				continue
			}
			return cand, append([]string(nil), spec.extraArgs...), true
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
		for _, ext := range windowsLookupExts {
			cand := filepath.Join(dir, name+ext)
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				out = append(out, cand)
				break
			}
		}
	}
	return prioritizeNonWindowsApps(out)
}

func python3ProbeEnv(candidatePath string) []string {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = os.Getenv("WINDIR")
	}
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	var pathDirs []string
	seen := make(map[string]bool)
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" || strings.ContainsRune(d, 0) {
			return
		}
		key := strings.ToLower(filepath.Clean(d))
		if seen[key] {
			return
		}
		seen[key] = true
		pathDirs = append(pathDirs, d)
	}
	if candidatePath != "" {
		candDir := filepath.Dir(candidatePath)
		addDir(candDir)
		// Allow toolchain shims (such as pyenv-win\shims\python.bat calling
		// pyenv-win\bin\pyenv.bat) to resolve their sibling bin directory.
		parentDir := filepath.Dir(candDir)
		if parentDir != "" && parentDir != candDir {
			addDir(filepath.Join(parentDir, "bin"))
		}
	}
	addDir(filepath.Join(sysRoot, "System32"))
	addDir(sysRoot)
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		d = strings.TrimSpace(d)
		if d == "" || !filepath.IsAbs(d) {
			continue
		}
		addDir(d)
	}

	env := []string{
		"PATH=" + strings.Join(pathDirs, string(os.PathListSeparator)),
		"PYTHONNOUSERSITE=1",
		"PYTHONDONTWRITEBYTECODE=1",
		"PYTHONSAFEPATH=1",
		"PYTHONUTF8=1",
		"PYTHONIOENCODING=utf-8",
	}
	for _, key := range []string{
		"SystemRoot", "WINDIR", "SystemDrive", "COMSPEC", "PATHEXT",
		"TEMP", "TMP", "LOCALAPPDATA", "APPDATA", "USERPROFILE",
		"PY_PYTHON", "PY_PYTHON3",
		"PYENV", "PYENV_ROOT", "PYENV_HOME", "PYENV_VERSION",
		"CONDA_PREFIX",
	} {
		if value, ok := os.LookupEnv(key); ok && !strings.ContainsRune(value, 0) {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func parseUnwrappedPythonExecutable(stdout string, originalPath string, statFn func(string) (os.FileInfo, error)) string {
	lines := strings.Split(strings.ReplaceAll(stdout, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		cand := strings.TrimSpace(lines[i])
		if cand == "" {
			continue
		}
		if !filepath.IsAbs(cand) || isWindowsBatchExt(cand) {
			return ""
		}
		if isWindowsAppsStubPath(cand) && !isWindowsAppsStubPath(originalPath) {
			return ""
		}
		if info, err := statFn(cand); err == nil && info != nil && !info.IsDir() {
			return cand
		}
		return ""
	}
	return ""
}

func runPython3ProbeCmd(ctx context.Context, path string, extraArgs []string) python3ProbeOutcome {
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmdArgs := append([]string(nil), extraArgs...)
	// Avoid cmd.exe redirection/metacharacters (such as '>'/'<') so .bat shims
	// like pyenv-win\shims\python.bat forward the snippet safely.
	cmdArgs = append(cmdArgs, "-c", "import sys; print(sys.executable); raise SystemExit(0 if sys.version_info[0] not in (0, 1, 2) else 1)")
	cmd := exec.CommandContext(probeCtx, path, cmdArgs...)
	// Plugin workers are global extensions (matching AllowProjectLocal: false),
	// so probe from a neutral directory rather than a workspace root; global
	// pyenv/PYENV_VERSION/Scoop/py -3 settings apply without letting untrusted
	// repositories hijack the interpreter via a project-local .python-version.
	cmd.Dir = os.TempDir()
	cmd.Env = python3ProbeEnv(path)
	configurePluginCmd(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if probeCtx.Err() != nil || ctx.Err() != nil {
		// Never cache timeouts or caller cancellations as permanent failures.
		return python3ProbeOutcome{ok: false, cacheable: false}
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// Process actually ran and returned non-zero (e.g. Store stub or Python 2).
			return python3ProbeOutcome{ok: false, cacheable: true}
		}
		return python3ProbeOutcome{ok: false, cacheable: false}
	}
	resolved := parseUnwrappedPythonExecutable(out.String(), path, os.Stat)
	return python3ProbeOutcome{ok: true, resolvedExe: resolved, cacheable: true}
}

func probePython3Executable(ctx context.Context, path string, extraArgs ...string) (string, bool) {
	return probePython3ExecutableWith(ctx, path, extraArgs, os.Stat, runPython3ProbeCmd)
}

func probePython3ExecutableWith(
	ctx context.Context,
	path string,
	extraArgs []string,
	statFn func(string) (os.FileInfo, error),
	runner func(context.Context, string, []string) python3ProbeOutcome,
) (string, bool) {
	info, err := statFn(path)
	if err != nil || info == nil || info.IsDir() {
		return "", false
	}
	// Never cache successful unwraps of dynamic shims/launchers (pyenv-win,
	// scoop shims, py -3) so switching versions or uninstalling an old
	// interpreter takes effect immediately. Definitive shim failures (non-zero
	// exit) are cached briefly (45s, keyed by version env vars) so crash-restarts
	// do not repeatedly re-spawn broken shims.
	dynamicShim := isDynamicPythonShim(path, extraArgs, "")
	key := python3ProbeKey{
		path:    strings.ToLower(filepath.Clean(path)),
		extra:   strings.Join(extraArgs, "\x00"),
		size:    info.Size(),
		modNano: info.ModTime().UnixNano(),
	}
	if dynamicShim {
		key.envSig = python3DynamicShimEnvSignature()
	}

	python3ProbeMu.Lock()
	now := python3ProbeNow()
	if cached, ok := python3ProbeCache[key]; ok {
		if !cached.expiresAt.IsZero() && !now.Before(cached.expiresAt) {
			delete(python3ProbeCache, key)
		} else if !dynamicShim || !cached.ok {
			python3ProbeMu.Unlock()
			return cached.resolvedExe, cached.ok
		}
	}
	python3ProbeMu.Unlock()

	outcome := runner(ctx, path, extraArgs)
	if outcome.cacheable {
		isShim := dynamicShim || isDynamicPythonShim(path, extraArgs, outcome.resolvedExe)
		if !isShim || !outcome.ok {
			python3ProbeMu.Lock()
			now = python3ProbeNow()
			if len(python3ProbeCache) >= 64 {
				clear(python3ProbeCache)
			}
			entry := python3ProbeEntry{
				ok:          outcome.ok,
				resolvedExe: outcome.resolvedExe,
			}
			if isShim {
				entry.expiresAt = now.Add(dynamicShimFailCacheTTL)
			}
			python3ProbeCache[key] = entry
			python3ProbeMu.Unlock()
		}
	}
	return outcome.resolvedExe, outcome.ok
}
