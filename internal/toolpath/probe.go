package toolpath

import (
	"bytes"
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const shellProbeTimeout = 2 * time.Second

// ProbedDir describes one directory discovered by Tier 6 (login shell or
// well-known toolchain scan).
type ProbedDir struct {
	Dir   string `json:"dir"`
	Label string `json:"label"`
}

// StartBackgroundProbe starts a non-blocking Tier 6 probe so subsequent misses
// find results already warmed without slowing down editor startup.
func (r *Resolver) StartBackgroundProbe() {
	cfg, _ := r.snapshot()
	if cfg.DisableSystemProbe {
		return
	}
	go func() {
		_ = r.ProbedDirs()
	}()
}

func (r *Resolver) cachedProbedDirs() []ProbedDir {
	r.probeMu.Lock()
	defer r.probeMu.Unlock()
	if !r.probed || len(r.probedDirs) == 0 {
		return nil
	}
	return append([]ProbedDir(nil), r.probedDirs...)
}

// ProbedDirs returns cached Tier 6 directories, running the probe at most once
// (coalescing concurrent callers) until Refresh() is called. If Refresh() or
// Configure() invalidates the probe while it is in-flight, stale results are
// discarded and re-evaluated against the latest configuration.
func (r *Resolver) ProbedDirs() []ProbedDir {
	for {
		r.probeMu.Lock()
		cfg, clientEnv := r.snapshot()
		if cfg.DisableSystemProbe {
			r.probeMu.Unlock()
			return nil
		}
		if r.probed {
			out := append([]ProbedDir(nil), r.probedDirs...)
			r.probeMu.Unlock()
			return out
		}
		if r.probeRunning && r.probeDone != nil {
			done := r.probeDone
			r.probeMu.Unlock()
			<-done
			continue
		}
		gen := r.probeGen
		done := make(chan struct{})
		r.probeRunning = true
		r.probeDone = done
		r.probeMu.Unlock()

		dirs := r.runProbe(cfg, clientEnv)

		r.probeMu.Lock()
		if r.probeGen == gen {
			r.probedDirs = dirs
			r.probed = true
			r.probeRunning = false
			r.probeDone = nil
			close(done)
			out := append([]ProbedDir(nil), r.probedDirs...)
			r.probeMu.Unlock()
			return out
		}
		// Refresh/Configure bumped probeGen while this probe was running (and
		// already closed done); discard stale results and re-evaluate.
		r.probeMu.Unlock()
	}
}

func (r *Resolver) runProbe(cfg ResolverConfig, clientEnv map[string]string) []ProbedDir {
	home := r.resolveHome(cfg, clientEnv)
	seen := make(map[string]bool)
	var merged []ProbedDir
	add := func(pd ProbedDir) {
		d := ExpandHome(pd.Dir, home)
		if d == "" {
			return
		}
		d = filepath.Clean(d)
		if seen[d] {
			return
		}
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			return
		}
		seen[d] = true
		label := pd.Label
		if label == "" {
			label = "probed"
		}
		merged = append(merged, ProbedDir{Dir: d, Label: label})
	}

	// 1. Login (or opt-in interactive) shell PATH probe.
	mode := cfg.ShellProbeMode
	if mode == "" {
		mode = ShellProbeLogin
	}
	if mode != ShellProbeOff {
		ctx, cancel := context.WithTimeout(context.Background(), shellProbeTimeout)
		var shellDirs []ProbedDir
		if cfg.ShellProbeFunc != nil {
			shellDirs = cfg.ShellProbeFunc(ctx, mode)
		} else {
			shellDirs = probeShellPATH(ctx, mode)
		}
		cancel()
		for _, pd := range shellDirs {
			add(pd)
		}
	}

	// 2. Deterministic scan of well-known toolchain directories.
	var wellKnown []ProbedDir
	if cfg.WellKnownProbeFunc != nil {
		wellKnown = cfg.WellKnownProbeFunc(home, clientEnv, cfg.DetectMason)
	} else {
		wellKnown = scanWellKnownToolchains(home, clientEnv, cfg.DetectMason)
	}
	for _, pd := range wellKnown {
		add(pd)
	}
	return merged
}

func probeShellPATH(ctx context.Context, mode string) []ProbedDir {
	if runtime.GOOS == "windows" {
		return nil
	}
	shell := detectDefaultShell()
	if shell == "" || !filepath.IsAbs(shell) {
		return nil
	}
	flag := "-lc"
	label := "login-shell"
	if mode == ShellProbeInteractive {
		flag = "-lic"
		label = "interactive-shell"
	}
	cmd := exec.CommandContext(ctx, shell, flag, `printf '\0%s\0' "$PATH"`)
	cmd.Stdin = nil
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		return nil
	}
	raw := out.String()
	// Extract the NUL-delimited PATH payload so noisy shell rc banners never corrupt PATH.
	if start := strings.IndexByte(raw, 0); start >= 0 {
		rest := raw[start+1:]
		if end := strings.IndexByte(rest, 0); end >= 0 {
			raw = rest[:end]
		}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var dirs []ProbedDir
	for _, d := range filepath.SplitList(raw) {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		dirs = append(dirs, ProbedDir{Dir: d, Label: label})
	}
	return dirs
}

func detectDefaultShell() string {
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

func scanWellKnownToolchains(home string, clientEnv map[string]string, detectMason bool) []ProbedDir {
	envOr := func(key string) string {
		if v := strings.TrimSpace(clientEnv[key]); v != "" {
			return v
		}
		return strings.TrimSpace(os.Getenv(key))
	}

	var dirs []ProbedDir
	add := func(dir, label string) {
		if strings.TrimSpace(dir) != "" {
			dirs = append(dirs, ProbedDir{Dir: dir, Label: label})
		}
	}

	if home != "" {
		// Python & user-local tools (uv, pipx, poetry)
		if uvBin := envOr("UV_TOOL_BIN_DIR"); uvBin != "" {
			add(uvBin, "uv")
		}
		add(filepath.Join(home, ".local", "bin"), "local-bin")
		add(filepath.Join(home, ".pyenv", "shims"), "pyenv")
		add(filepath.Join(home, "miniforge3", "bin"), "conda")
		add(filepath.Join(home, "miniconda3", "bin"), "conda")
		add(filepath.Join(home, "anaconda3", "bin"), "conda")
		add(filepath.Join(home, "opt", "miniconda3", "bin"), "conda")
		add(filepath.Join(home, "opt", "anaconda3", "bin"), "conda")

		// Multi-runtime shims (mise, asdf)
		if miseData := envOr("MISE_DATA_DIR"); miseData != "" {
			add(filepath.Join(miseData, "shims"), "mise")
		}
		add(filepath.Join(home, ".local", "share", "mise", "shims"), "mise")
		if asdfData := envOr("ASDF_DATA_DIR"); asdfData != "" {
			add(filepath.Join(asdfData, "shims"), "asdf")
		}
		add(filepath.Join(home, ".asdf", "shims"), "asdf")

		// JS / TS runtimes & global bins (pnpm, bun, volta, fnm, nvm, npm-global)
		if pnpmHome := envOr("PNPM_HOME"); pnpmHome != "" {
			add(pnpmHome, "pnpm")
			add(filepath.Join(pnpmHome, "bin"), "pnpm")
		}
		if runtime.GOOS == "darwin" {
			add(filepath.Join(home, "Library", "pnpm"), "pnpm")
			add(filepath.Join(home, "Library", "pnpm", "bin"), "pnpm")
			add(filepath.Join(home, "Library", "Application Support", "fnm", "aliases", "default", "bin"), "fnm")
		}
		add(filepath.Join(home, ".local", "share", "pnpm"), "pnpm")
		add(filepath.Join(home, ".local", "share", "pnpm", "bin"), "pnpm")
		add(filepath.Join(home, ".bun", "bin"), "bun")
		add(filepath.Join(home, ".volta", "bin"), "volta")
		add(filepath.Join(home, ".fnm", "aliases", "default", "bin"), "fnm")
		add(filepath.Join(home, ".local", "share", "fnm", "aliases", "default", "bin"), "fnm")
		add(filepath.Join(home, ".npm-global", "bin"), "npm")

		nvmDir := envOr("NVM_DIR")
		if nvmDir == "" {
			nvmDir = filepath.Join(home, ".nvm")
		}
		for _, binDir := range discoverNVMNodeBins(nvmDir) {
			add(binDir, "nvm")
		}

		// Go & Rust
		if gopath := envOr("GOPATH"); gopath != "" {
			for _, gp := range filepath.SplitList(gopath) {
				if gp != "" {
					add(filepath.Join(gp, "bin"), "go")
				}
			}
		}
		add(filepath.Join(home, "go", "bin"), "go")
		if cargoHome := envOr("CARGO_HOME"); cargoHome != "" {
			add(filepath.Join(cargoHome, "bin"), "cargo")
		}
		add(filepath.Join(home, ".cargo", "bin"), "cargo")
		add(filepath.Join(home, "bin"), "home-bin")

		// Optional Neovim Mason bin reuse
		if detectMason {
			if xdgData := envOr("XDG_DATA_HOME"); xdgData != "" {
				add(filepath.Join(xdgData, "nvim", "mason", "bin"), "mason")
			}
			add(filepath.Join(home, ".local", "share", "nvim", "mason", "bin"), "mason")
		}
	}

	// System / package-manager locations
	if runtime.GOOS != "windows" {
		if goroot := envOr("GOROOT"); goroot != "" {
			add(filepath.Join(goroot, "bin"), "go")
		}
		add("/opt/homebrew/bin", "homebrew")
		add("/opt/homebrew/sbin", "homebrew")
		add("/usr/local/go/bin", "go")
		add("/usr/local/bin", "usr-local")
		add("/usr/local/sbin", "usr-local")
		add("/home/linuxbrew/.linuxbrew/bin", "homebrew")
	}
	return dirs
}

// discoverNVMNodeBins returns up to two Node bin directories under nvmDir:
// the resolved default alias (if any) followed by the highest installed semver.
func discoverNVMNodeBins(nvmDir string) []string {
	versionsDir := filepath.Join(nvmDir, "versions", "node")
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		return nil
	}
	type nodeVer struct {
		name  string
		major int
		minor int
		patch int
		bin   string
	}
	var vers []nodeVer
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		bin := filepath.Join(versionsDir, ent.Name(), "bin")
		if st, err := os.Stat(bin); err != nil || !st.IsDir() {
			continue
		}
		maj, min, pat, ok := parseSimpleSemver(ent.Name())
		if !ok {
			continue
		}
		vers = append(vers, nodeVer{name: ent.Name(), major: maj, minor: min, patch: pat, bin: bin})
	}
	if len(vers) == 0 {
		return nil
	}
	slices.SortFunc(vers, func(a, b nodeVer) int {
		if c := cmp.Compare(b.major, a.major); c != 0 {
			return c
		}
		if c := cmp.Compare(b.minor, a.minor); c != 0 {
			return c
		}
		return cmp.Compare(b.patch, a.patch)
	})

	var result []string
	if alias := resolveNVMAlias(nvmDir, "default", 4); alias != "" {
		prefix := alias
		if !strings.HasPrefix(prefix, "v") {
			prefix = "v" + prefix
		}
		for _, v := range vers {
			if v.name == prefix || strings.HasPrefix(v.name, prefix+".") {
				result = append(result, v.bin)
				break
			}
		}
	}
	if len(result) == 0 || result[0] != vers[0].bin {
		result = append(result, vers[0].bin)
	}
	return result
}

func resolveNVMAlias(nvmDir, name string, depth int) string {
	if depth <= 0 || name == "" {
		return ""
	}
	clean := strings.TrimSpace(name)
	if clean == "" || strings.Contains(clean, "..") {
		return ""
	}
	p := filepath.Join(nvmDir, "alias", filepath.FromSlash(clean))
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	val := strings.TrimSpace(string(data))
	if val == "" {
		return ""
	}
	// If val looks like a version (starts with digit or v+digit), return it.
	trimmed := strings.TrimPrefix(val, "v")
	if len(trimmed) > 0 && trimmed[0] >= '0' && trimmed[0] <= '9' {
		return val
	}
	if next := resolveNVMAlias(nvmDir, val, depth-1); next != "" {
		return next
	}
	return val
}

func parseSimpleSemver(s string) (major, minor, patch int, ok bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	core, _, _ := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) < 1 || len(parts) > 3 {
		return 0, 0, 0, false
	}
	var err error
	if major, err = strconv.Atoi(parts[0]); err != nil || major < 0 {
		return 0, 0, 0, false
	}
	if len(parts) >= 2 {
		if minor, err = strconv.Atoi(parts[1]); err != nil || minor < 0 {
			return 0, 0, 0, false
		}
	}
	if len(parts) == 3 {
		if patch, err = strconv.Atoi(parts[2]); err != nil || patch < 0 {
			return 0, 0, 0, false
		}
	}
	return major, minor, patch, true
}
