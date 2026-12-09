// Package toolpath provides unified, security-aware, multi-tier executable
// resolution and child PATH synthesis shared across local workspaces,
// background daemons, and Remote-SSH servers.
//
// Resolution tiers (strict precedence):
//  1. Explicit configuration override (absolute/tilde path or tools.<id>)
//  2. Project-local environment (.venv/bin, venv/bin, node_modules/.bin,
//     pythonPath dir, VIRTUAL_ENV, CONDA_PREFIX) — gated on Trusted && AllowProjectLocal
//  3. User extraPaths (per-request/host, then global)
//  4. Active process / attached client $PATH
//  5. SunBook managed tools bin directory (<toolsRoot>/bin)
//  6. Lazy login-shell & well-known toolchain probe (nvm, pnpm, pyenv, mise,
//     asdf, conda, uv, cargo, go, homebrew, optional mason)
package toolpath

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// ErrNotFound is the sentinel error matched by NotFoundError.
var ErrNotFound = errors.New("executable not found")

// Source identifies which resolution tier supplied an executable.
type Source string

const (
	SourceExplicit     Source = "explicit"
	SourceProjectLocal Source = "project"
	SourceExtraPath    Source = "extra-path"
	SourceEnvPATH      Source = "env-path"
	SourceManaged      Source = "managed"
	SourceProbed       Source = "probed"
)

const (
	ShellProbeLogin       = "login"
	ShellProbeInteractive = "interactive"
	ShellProbeOff         = "off"
)

// Candidate represents one executable command and its default arguments.
type Candidate struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

// Attempt records one candidate/tier probe made during Resolve for diagnostics.
type Attempt struct {
	Command string `json:"command"`
	Tier    Source `json:"tier"`
	Dir     string `json:"dir,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Found   bool   `json:"found,omitempty"`
}

// Resolution describes a successfully resolved executable and the enriched
// PATH to pass to child processes.
type Resolution struct {
	Command      string    `json:"command"`
	Args         []string  `json:"args,omitempty"`
	Path         string    `json:"path"`
	Source       Source    `json:"source"`
	SourceDetail string    `json:"sourceDetail,omitempty"`
	EnvPATH      string    `json:"envPATH,omitempty"`
	UsedFallback bool      `json:"usedFallback,omitempty"`
	Attempts     []Attempt `json:"attempts,omitempty"`
}

// Tag returns a concise human-readable tier label such as "[project: .venv/bin]"
// or "[managed]".
func (r Resolution) Tag() string {
	if r.SourceDetail != "" && r.SourceDetail != string(r.Source) {
		return fmt.Sprintf("[%s: %s]", r.Source, r.SourceDetail)
	}
	return fmt.Sprintf("[%s]", r.Source)
}

// NotFoundError is returned when no candidate binary can be found across any
// eligible tier.
type NotFoundError struct {
	Primary    string    `json:"primary"`
	Candidates []string  `json:"candidates,omitempty"`
	Attempts   []Attempt `json:"attempts,omitempty"`
}

func (e *NotFoundError) Error() string {
	if e == nil {
		return ErrNotFound.Error()
	}
	if len(e.Candidates) > 1 {
		return fmt.Sprintf("executable %q not found (also tried %s)", e.Primary, strings.Join(e.Candidates[1:], ", "))
	}
	return fmt.Sprintf("executable %q not found in configured paths or $PATH", e.Primary)
}

func (e *NotFoundError) Unwrap() error { return ErrNotFound }

func (e *NotFoundError) Is(target error) bool {
	return target == ErrNotFound || target == exec.ErrNotFound
}

// ResolveRequest describes a binary lookup and its security/workspace context.
type ResolveRequest struct {
	ToolID            string            `json:"toolID,omitempty"`
	Primary           Candidate         `json:"primary"`
	Fallbacks         []Candidate       `json:"fallbacks,omitempty"`
	WorkspaceRoot     string            `json:"workspaceRoot,omitempty"`
	Trusted           bool              `json:"trusted,omitempty"`
	AllowProjectLocal bool              `json:"allowProjectLocal,omitempty"`
	DisallowBatch     bool              `json:"disallowBatch,omitempty"`
	PythonPath        string            `json:"pythonPath,omitempty"`
	ExtraPaths        []string          `json:"extraPaths,omitempty"`
	ToolOverrides     map[string]string `json:"toolOverrides,omitempty"`
}

// ResolverConfig configures a Resolver instance.
type ResolverConfig struct {
	ManagedBinDir      string
	ExtraPaths         []string
	ToolOverrides      map[string]string
	ShellProbeMode     string // "" (defaults to login), "login", "interactive", "off"
	DetectMason        bool
	DisableSystemProbe bool
	HomeDir            string // optional override for tests

	// Optional test hooks overriding Tier 6 discovery.
	ShellProbeFunc     func(ctx context.Context, mode string) []ProbedDir
	WellKnownProbeFunc func(home string, env map[string]string, detectMason bool) []ProbedDir
}

// SearchDir describes a single directory inspected during tool resolution.
type SearchDir struct {
	Dir    string `json:"dir"`
	Tier   Source `json:"tier"`
	Detail string `json:"detail,omitempty"`
}

// SearchSummary reports active search layers for --doctor and UI inspection.
type SearchSummary struct {
	ManagedBinDir string      `json:"managedBinDir,omitempty"`
	ExtraPaths    []string    `json:"extraPaths,omitempty"`
	ProjectDirs   []SearchDir `json:"projectDirs,omitempty"`
	ProbedDirs    []ProbedDir `json:"probedDirs,omitempty"`
	ShellMode     string      `json:"shellMode"`
	ProbeDisabled bool        `json:"probeDisabled,omitempty"`
}

// Resolver performs thread-safe layered binary resolution.
type Resolver struct {
	mu        sync.RWMutex
	cfg       ResolverConfig
	clientEnv map[string]string

	probeMu      sync.Mutex
	probeGen     uint64
	probed       bool
	probedDirs   []ProbedDir
	probeRunning bool
	probeDone    chan struct{}

	// goos optionally overrides runtime.GOOS for cross-OS unit tests.
	goos string
}

// NewResolver constructs a Resolver with cfg.
func NewResolver(cfg ResolverConfig) *Resolver {
	r := &Resolver{}
	r.Configure(cfg)
	return r
}

// Configure updates resolver configuration atomically, invalidating cached
// probes if probe settings changed.
func (r *Resolver) Configure(cfg ResolverConfig) {
	if cfg.ShellProbeMode == "" {
		cfg.ShellProbeMode = ShellProbeLogin
	}
	if cfg.ExtraPaths != nil {
		cfg.ExtraPaths = append([]string(nil), cfg.ExtraPaths...)
	}
	if cfg.ToolOverrides != nil {
		copied := make(map[string]string, len(cfg.ToolOverrides))
		for k, v := range cfg.ToolOverrides {
			copied[k] = v
		}
		cfg.ToolOverrides = copied
	}

	r.mu.Lock()
	invalidateProbe := r.cfg.ShellProbeMode != cfg.ShellProbeMode ||
		r.cfg.DetectMason != cfg.DetectMason ||
		r.cfg.DisableSystemProbe != cfg.DisableSystemProbe ||
		r.cfg.HomeDir != cfg.HomeDir
	r.cfg = cfg
	r.mu.Unlock()

	if invalidateProbe {
		r.Refresh()
	}
}

// Config returns a defensive copy of the current ResolverConfig.
func (r *Resolver) Config() ResolverConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cfg := r.cfg
	if cfg.ExtraPaths != nil {
		cfg.ExtraPaths = append([]string(nil), cfg.ExtraPaths...)
	}
	if cfg.ToolOverrides != nil {
		copied := make(map[string]string, len(cfg.ToolOverrides))
		for k, v := range cfg.ToolOverrides {
			copied[k] = v
		}
		cfg.ToolOverrides = copied
	}
	return cfg
}

// SetClientEnv updates the live client environment snapshot forwarded on
// daemon attach. It compares the full snapshot and refreshes cached Tier 6
// probes whenever any forwarded environment variable changes (including PATH,
// VIRTUAL_ENV, CONDA_PREFIX, UV_TOOL_BIN_DIR, MISE_DATA_DIR, ASDF_DATA_DIR,
// XDG_DATA_HOME, GOPATH, CARGO_HOME, NVM_DIR, PNPM_HOME, HOME, etc.).
func (r *Resolver) SetClientEnv(env map[string]string) bool {
	copied := make(map[string]string, len(env))
	for k, v := range env {
		k = strings.TrimSpace(k)
		if k != "" && v != "" {
			copied[k] = v
		}
	}
	r.mu.Lock()
	changed := !maps.Equal(r.clientEnv, copied)
	r.clientEnv = copied
	r.mu.Unlock()
	if changed {
		r.Refresh()
	}
	return changed
}

// ClientEnv returns a copy of the attached client environment snapshot.
func (r *Resolver) ClientEnv() map[string]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.clientEnv) == 0 {
		return nil
	}
	out := make(map[string]string, len(r.clientEnv))
	for k, v := range r.clientEnv {
		out[k] = v
	}
	return out
}

// Refresh clears the cached Tier 6 probe so the next miss re-scans shell and
// well-known toolchain locations. Any in-flight probe from an earlier
// generation is invalidated and its result will be discarded on completion.
func (r *Resolver) Refresh() {
	r.probeMu.Lock()
	r.probeGen++
	r.probed = false
	r.probedDirs = nil
	r.probeRunning = false
	if r.probeDone != nil {
		close(r.probeDone)
		r.probeDone = nil
	}
	r.probeMu.Unlock()
}

// SearchSummary returns the directories searched for a given workspace context.
func (r *Resolver) SearchSummary(workspaceRoot string, trusted bool, reqExtraPaths []string) SearchSummary {
	cfg, clientEnv := r.snapshot()
	home := r.resolveHome(cfg, clientEnv)
	managedDir := ExpandHome(cfg.ManagedBinDir, home)
	if managedDir != "" && !filepath.IsAbs(managedDir) {
		if abs, err := filepath.Abs(managedDir); err == nil {
			managedDir = filepath.Clean(abs)
		} else {
			managedDir = ""
		}
	}
	sum := SearchSummary{
		ManagedBinDir: managedDir,
		ShellMode:     cfg.ShellProbeMode,
		ProbeDisabled: cfg.DisableSystemProbe,
	}
	for _, d := range mergeUniqueDirs(home, reqExtraPaths, cfg.ExtraPaths) {
		sum.ExtraPaths = append(sum.ExtraPaths, d)
	}
	if trusted {
		sum.ProjectDirs = projectLocalDirs(workspaceRoot, "", home, clientEnv)
	}
	if !cfg.DisableSystemProbe {
		sum.ProbedDirs = r.ProbedDirs()
	}
	return sum
}

func (r *Resolver) snapshot() (ResolverConfig, map[string]string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cfg, r.clientEnv
}

func (r *Resolver) resolveHome(cfg ResolverConfig, clientEnv map[string]string) string {
	if cfg.HomeDir != "" {
		return cfg.HomeDir
	}
	if h := clientEnv["HOME"]; h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

// Resolve locates the first matching candidate binary across Tiers 1..6.
func (r *Resolver) Resolve(req ResolveRequest) (Resolution, error) {
	cfg, clientEnv := r.snapshot()
	home := r.resolveHome(cfg, clientEnv)

	primary := req.Primary
	primary.Command = strings.TrimSpace(primary.Command)

	overrideOrigin := ""
	if req.ToolID != "" {
		if ov := strings.TrimSpace(req.ToolOverrides[req.ToolID]); ov != "" {
			primary.Command = ov
			overrideOrigin = "host tools." + req.ToolID
		} else if ov := strings.TrimSpace(cfg.ToolOverrides[req.ToolID]); ov != "" {
			primary.Command = ov
			overrideOrigin = "tools." + req.ToolID
		}
	}

	candidates := make([]Candidate, 0, 1+len(req.Fallbacks))
	if primary.Command != "" {
		candidates = append(candidates, primary)
	}
	for _, fb := range req.Fallbacks {
		fb.Command = strings.TrimSpace(fb.Command)
		if fb.Command != "" {
			candidates = append(candidates, fb)
		}
	}
	if len(candidates) == 0 {
		return Resolution{}, &NotFoundError{Primary: req.Primary.Command}
	}

	candidateNames := make([]string, 0, len(candidates))
	for _, c := range candidates {
		candidateNames = append(candidateNames, c.Command)
	}

	var attempts []Attempt

	var absWorkspaceRoot string
	if strings.TrimSpace(req.WorkspaceRoot) != "" {
		if absRoot, err := filepath.Abs(req.WorkspaceRoot); err == nil {
			absWorkspaceRoot = filepath.Clean(absRoot)
		}
	}

	// Precompute common directory sets for child PATH construction.
	var projDirs []SearchDir
	if req.Trusted && req.AllowProjectLocal {
		projDirs = projectLocalDirs(absWorkspaceRoot, req.PythonPath, home, clientEnv)
	}
	extraDirs := mergeUniqueDirs(home, req.ExtraPaths, cfg.ExtraPaths)
	envDirs := activeEnvPATHDirs(clientEnv)
	managedDir := ExpandHome(cfg.ManagedBinDir, home)
	if managedDir != "" && !filepath.IsAbs(managedDir) {
		if abs, err := filepath.Abs(managedDir); err == nil {
			managedDir = filepath.Clean(abs)
		} else {
			managedDir = ""
		}
	}

	finish := func(idx int, c Candidate, path string, src Source, detail string, probed []ProbedDir) Resolution {
		attempts = append(attempts, Attempt{
			Command: c.Command,
			Tier:    src,
			Dir:     filepath.Dir(path),
			Detail:  detail,
			Found:   true,
		})
		if probed == nil && !cfg.DisableSystemProbe {
			// Ensure Tier 6 probed directories (nvm, pyenv, cargo, homebrew, etc.)
			// are populated in child EnvPATH even on a cold probe cache so
			// #!/usr/bin/env wrappers and sibling runtimes succeed on first launch.
			probed = r.ProbedDirs()
		}
		return Resolution{
			Command:      c.Command,
			Args:         append([]string(nil), c.Args...),
			Path:         path,
			Source:       src,
			SourceDetail: detail,
			EnvPATH:      buildChildPATH(path, projDirs, extraDirs, envDirs, managedDir, probed),
			UsedFallback: idx > 0,
			Attempts:     attempts,
		}
	}

	allowBatch := !req.DisallowBatch
	targetOS := r.goos
	if targetOS == "" {
		targetOS = runtime.GOOS
	}

	// Tier 1: Explicit path candidates (absolute, ~/, or containing path separator).
	type indexedCandidate struct {
		index int
		cand  Candidate
	}
	var bare []indexedCandidate
	for idx, c := range candidates {
		if hasPathPrefixOrSep(c.Command) {
			expanded := ExpandHome(c.Command, home)
			detail := "explicit path"
			if idx == 0 && overrideOrigin != "" {
				detail = overrideOrigin
			}
			if !filepath.IsAbs(expanded) {
				if !req.AllowProjectLocal {
					attempts = append(attempts, Attempt{
						Command: c.Command,
						Tier:    SourceExplicit,
						Dir:     filepath.Dir(expanded),
						Detail:  detail + " (relative path not allowed for this tool; use absolute or ~/path)",
					})
					continue
				}
				if !req.Trusted {
					attempts = append(attempts, Attempt{
						Command: c.Command,
						Tier:    SourceExplicit,
						Dir:     filepath.Dir(expanded),
						Detail:  detail + " (relative path skipped in untrusted workspace)",
					})
					continue
				}
				if absWorkspaceRoot == "" {
					attempts = append(attempts, Attempt{
						Command: c.Command,
						Tier:    SourceExplicit,
						Dir:     filepath.Dir(expanded),
						Detail:  detail + " (relative path requires workspace root)",
					})
					continue
				}
				expanded = filepath.Join(absWorkspaceRoot, expanded)
			}
			if found, ok := checkExecutablePathForOS(targetOS, expanded, allowBatch, os.Stat); ok {
				return finish(idx, c, found, SourceExplicit, detail, nil), nil
			}
			attempts = append(attempts, Attempt{
				Command: c.Command,
				Tier:    SourceExplicit,
				Dir:     filepath.Dir(expanded),
				Detail:  detail + " (missing)",
			})
			continue
		}
		bare = append(bare, indexedCandidate{index: idx, cand: c})
	}

	if len(bare) == 0 {
		return Resolution{}, &NotFoundError{
			Primary:    primary.Command,
			Candidates: candidateNames,
			Attempts:   attempts,
		}
	}

	// Helper to probe bare candidates in order across a tier's directory list.
	searchDirs := func(tier Source, dirs []SearchDir, probed []ProbedDir) (Resolution, bool) {
		if len(dirs) == 0 {
			return Resolution{}, false
		}
		for _, ic := range bare {
			for _, sd := range dirs {
				if found, ok := findInDirForOS(targetOS, sd.Dir, ic.cand.Command, allowBatch); ok {
					detail := sd.Detail
					if ic.index == 0 && overrideOrigin != "" {
						if detail != "" {
							detail = overrideOrigin + " via " + detail
						} else {
							detail = overrideOrigin
						}
					}
					return finish(ic.index, ic.cand, found, tier, detail, probed), true
				}
			}
			attempts = append(attempts, Attempt{
				Command: ic.cand.Command,
				Tier:    tier,
				Detail:  fmt.Sprintf("checked %d dir(s)", len(dirs)),
			})
		}
		return Resolution{}, false
	}

	// Tier 2: Project-local environment (trusted workspaces + dev tools only).
	if len(projDirs) > 0 {
		if res, ok := searchDirs(SourceProjectLocal, projDirs, nil); ok {
			return res, nil
		}
	}

	// Tier 3: User extraPaths (per-request/host then global).
	if len(extraDirs) > 0 {
		tier3 := make([]SearchDir, 0, len(extraDirs))
		for _, d := range extraDirs {
			tier3 = append(tier3, SearchDir{Dir: d, Tier: SourceExtraPath, Detail: "extraPaths"})
		}
		if res, ok := searchDirs(SourceExtraPath, tier3, nil); ok {
			return res, nil
		}
	}

	// Tier 4: Active process / attached client $PATH.
	if len(envDirs) > 0 {
		tier4 := make([]SearchDir, 0, len(envDirs))
		for _, d := range envDirs {
			tier4 = append(tier4, SearchDir{Dir: d, Tier: SourceEnvPATH, Detail: "PATH"})
		}
		if res, ok := searchDirs(SourceEnvPATH, tier4, nil); ok {
			return res, nil
		}
	}

	// Tier 5: SunBook managed tools bin directory.
	if managedDir != "" {
		tier5 := []SearchDir{{Dir: managedDir, Tier: SourceManaged, Detail: "managed"}}
		if res, ok := searchDirs(SourceManaged, tier5, nil); ok {
			return res, nil
		}
	}

	// Tier 6: Lazy login-shell & well-known toolchain probe.
	if !cfg.DisableSystemProbe {
		probed := r.ProbedDirs()
		if len(probed) > 0 {
			tier6 := make([]SearchDir, 0, len(probed))
			for _, pd := range probed {
				tier6 = append(tier6, SearchDir{Dir: pd.Dir, Tier: SourceProbed, Detail: pd.Label})
			}
			if res, ok := searchDirs(SourceProbed, tier6, probed); ok {
				return res, nil
			}
		}
	}

	return Resolution{}, &NotFoundError{
		Primary:    primary.Command,
		Candidates: candidateNames,
		Attempts:   attempts,
	}
}

// LookPath is a convenience wrapper resolving a single infrastructure/CLI
// binary without project-local probing.
func (r *Resolver) LookPath(command string) (string, error) {
	res, err := r.Resolve(ResolveRequest{
		Primary:           Candidate{Command: command},
		AllowProjectLocal: false,
	})
	if err != nil {
		return "", err
	}
	return res.Path, nil
}

// ExpandHome expands leading "~" or "~/" against home.
func ExpandHome(p, home string) string {
	p = strings.TrimSpace(p)
	if p == "" || home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || (runtime.GOOS == "windows" && strings.HasPrefix(p, `~\`)) {
		return filepath.Join(home, p[2:])
	}
	return p
}

// ApplyEnv returns a copy of base environment variables with PATH updated to
// envPATH (when non-empty), clientEnv variables merged, and explicit overrides
// applied last.
func ApplyEnv(base []string, envPATH string, clientEnv map[string]string, overrides map[string]string) []string {
	type kv struct {
		key string
		val string
	}
	entries := make([]kv, 0, len(base)+len(clientEnv)+len(overrides)+1)
	index := make(map[string]int, len(base)+len(clientEnv)+len(overrides)+1)

	normKey := func(k string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(k)
		}
		return k
	}
	set := func(k, v string) {
		nk := normKey(k)
		if i, ok := index[nk]; ok {
			entries[i].val = v
			return
		}
		index[nk] = len(entries)
		entries = append(entries, kv{key: k, val: v})
	}

	for _, item := range base {
		k, v, ok := strings.Cut(item, "=")
		if !ok || k == "" {
			continue
		}
		set(k, v)
	}
	for k, v := range clientEnv {
		if k == "" || normKey(k) == "PATH" {
			continue
		}
		set(k, v)
	}
	if envPATH != "" {
		set("PATH", envPATH)
	}
	for k, v := range overrides {
		if k == "" {
			continue
		}
		set(k, v)
	}

	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.key+"="+e.val)
	}
	return out
}

func hasPathPrefixOrSep(cmd string) bool {
	if cmd == "~" || strings.HasPrefix(cmd, "~/") {
		return true
	}
	if strings.ContainsRune(cmd, '/') {
		return true
	}
	if filepath.Separator != '/' && strings.ContainsRune(cmd, filepath.Separator) {
		return true
	}
	return false
}

func projectLocalDirs(workspaceRoot, pythonPath, home string, clientEnv map[string]string) []SearchDir {
	var out []SearchDir
	seen := make(map[string]bool)
	if strings.TrimSpace(workspaceRoot) != "" {
		if absRoot, err := filepath.Abs(workspaceRoot); err == nil {
			workspaceRoot = filepath.Clean(absRoot)
		} else {
			workspaceRoot = ""
		}
	}
	add := func(dir, label string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || !filepath.IsAbs(dir) {
			return
		}
		dir = filepath.Clean(dir)
		if seen[dir] {
			return
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return
		}
		seen[dir] = true
		out = append(out, SearchDir{Dir: dir, Tier: SourceProjectLocal, Detail: label})
	}

	if py := strings.TrimSpace(pythonPath); py != "" && hasPathPrefixOrSep(py) {
		expanded := ExpandHome(py, home)
		if !filepath.IsAbs(expanded) && workspaceRoot != "" {
			expanded = filepath.Join(workspaceRoot, expanded)
		}
		if filepath.IsAbs(expanded) {
			add(filepath.Dir(expanded), "pythonPath")
		}
	}

	binSubdir := "bin"
	if runtime.GOOS == "windows" {
		binSubdir = "Scripts"
	}

	lookupEnv := func(k string) string {
		if v := strings.TrimSpace(clientEnv[k]); v != "" {
			return v
		}
		return strings.TrimSpace(os.Getenv(k))
	}

	if venv := lookupEnv("VIRTUAL_ENV"); venv != "" && filepath.IsAbs(venv) {
		add(filepath.Join(venv, binSubdir), "VIRTUAL_ENV")
	}
	if conda := lookupEnv("CONDA_PREFIX"); conda != "" && filepath.IsAbs(conda) {
		add(filepath.Join(conda, binSubdir), "CONDA_PREFIX")
		if runtime.GOOS == "windows" {
			add(conda, "CONDA_PREFIX")
		}
	}

	if workspaceRoot != "" {
		for _, rel := range []struct {
			parts []string
			label string
		}{
			{[]string{".venv", binSubdir}, ".venv/" + binSubdir},
			{[]string{"venv", binSubdir}, "venv/" + binSubdir},
			{[]string{".virtualenv", binSubdir}, ".virtualenv/" + binSubdir},
			{[]string{"node_modules", ".bin"}, "node_modules/.bin"},
		} {
			add(filepath.Join(append([]string{workspaceRoot}, rel.parts...)...), rel.label)
		}
	}
	return out
}

func mergeUniqueDirs(home string, lists ...[]string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, list := range lists {
		for _, raw := range list {
			d := ExpandHome(raw, home)
			if d == "" || !filepath.IsAbs(d) {
				continue
			}
			d = filepath.Clean(d)
			if seen[d] {
				continue
			}
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

func activeEnvPATHDirs(clientEnv map[string]string) []string {
	var out []string
	seen := make(map[string]bool)
	addList := func(raw string) {
		for _, d := range filepath.SplitList(raw) {
			d = strings.TrimSpace(d)
			// Match Go exec.LookPath semantics: reject relative PATH entries so
			// lookup and child execution with a different Cmd.Dir never diverge.
			if d == "" || !filepath.IsAbs(d) {
				continue
			}
			d = filepath.Clean(d)
			if seen[d] {
				continue
			}
			seen[d] = true
			out = append(out, d)
		}
	}
	if p := clientEnv["PATH"]; p != "" {
		addList(p)
	}
	if p := os.Getenv("PATH"); p != "" {
		addList(p)
	}
	return out
}

func buildChildPATH(resolvedPath string, projDirs []SearchDir, extraDirs, envDirs []string, managedDir string, probed []ProbedDir) string {
	var parts []string
	seen := make(map[string]bool)
	add := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" || !filepath.IsAbs(d) {
			return
		}
		d = filepath.Clean(d)
		if seen[d] {
			return
		}
		seen[d] = true
		parts = append(parts, d)
	}

	if resolvedPath != "" {
		add(filepath.Dir(resolvedPath))
	}
	for _, sd := range projDirs {
		add(sd.Dir)
	}
	for _, d := range extraDirs {
		add(d)
	}
	for _, d := range envDirs {
		add(d)
	}
	if managedDir != "" {
		add(managedDir)
	}
	for _, pd := range probed {
		add(pd.Dir)
	}
	return strings.Join(parts, string(os.PathListSeparator))
}

// IsWindowsBatch reports whether path has a Windows batch script extension
// (.cmd or .bat), which Windows CreateProcess executes indirectly via cmd.exe.
func IsWindowsBatch(path string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	return ext == ".cmd" || ext == ".bat"
}

func hasCmdMetachar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
		switch r {
		case '&', '|', '<', '>', '^', '%', '"':
			return true
		}
	}
	return false
}

// ValidateBatchExec rejects Windows .cmd/.bat invocations whose command path or
// arguments contain cmd.exe metacharacters (&|<>^%" or control characters),
// mitigating BatBadBut argument splitting and command injection when invoking
// npm/Mason/Scoop batch shims. Go only quotes argv[0] when it contains a space,
// tab, or quote, and cmd.exe expands %VAR% even inside quotes, so both command
// and args are checked while still allowing spaces and parentheses such as
// "C:\Program Files (x86)\..." and "proj (1)".
func ValidateBatchExec(command string, args []string) error {
	return ValidateBatchExecForOS(runtime.GOOS, command, args)
}

// ValidateBatchExecForOS is the OS-parameterized implementation of ValidateBatchExec.
func ValidateBatchExecForOS(goos, command string, args []string) error {
	if goos != "windows" || !IsWindowsBatch(command) {
		return nil
	}
	if hasCmdMetachar(command) {
		return fmt.Errorf("refusing to invoke Windows batch script %q: path contains cmd.exe metacharacters", filepath.Base(command))
	}
	for _, arg := range args {
		if hasCmdMetachar(arg) {
			return fmt.Errorf("refusing to invoke Windows batch script %q with cmd.exe metacharacters in arguments", filepath.Base(command))
		}
	}
	return nil
}

func findInDir(dir, name string) (string, bool) {
	return findInDirForOS(runtime.GOOS, dir, name, true)
}

func findInDirForOS(goos, dir, name string, allowBatch bool) (string, bool) {
	if dir == "" || name == "" || !filepath.IsAbs(dir) {
		return "", false
	}
	return checkExecutablePathForOS(goos, filepath.Join(dir, name), allowBatch, os.Stat)
}

func checkExecutablePath(path string) (string, bool) {
	return checkExecutablePathForOS(runtime.GOOS, path, true, os.Stat)
}

func checkExecutablePathForOS(goos, path string, allowBatch bool, statFn func(string) (os.FileInfo, error)) (string, bool) {
	if path == "" || !filepath.IsAbs(path) {
		return "", false
	}
	path = filepath.Clean(path)
	isExec := func(p string) bool {
		st, err := statFn(p)
		if err != nil || st == nil || st.IsDir() {
			return false
		}
		if goos == "windows" {
			return true
		}
		return st.Mode().Perm()&0111 != 0
	}
	if goos == "windows" {
		if !allowBatch && IsWindowsBatch(path) {
			return "", false
		}
		if filepath.Ext(path) == "" {
			// On Windows, prefer executable extensions ahead of an extensionless
			// file so npm/Mason/Scoop directories containing both a POSIX sh shim
			// and a Windows entry select the Windows entry. Callers that never
			// execute batch wrappers pass DisallowBatch to skip .cmd/.bat and
			// extensionless POSIX shims so later PATH directories can supply .exe.
			exts := []string{".exe", ".cmd", ".bat", ".com"}
			if !allowBatch {
				exts = []string{".exe", ".com"}
			}
			for _, ext := range exts {
				cand := path + ext
				if isExec(cand) {
					return cand, true
				}
			}
			if !allowBatch {
				return "", false
			}
		}
	}
	if isExec(path) {
		return path, true
	}
	return "", false
}

type ctxKey struct{}

// WithResolver attaches r to ctx so low-level packages (search, git, etc.)
// automatically inherit layered tool resolution.
func WithResolver(ctx context.Context, r *Resolver) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, r)
}

var fallbackPATHResolver = NewResolver(ResolverConfig{
	ShellProbeMode:     ShellProbeOff,
	DisableSystemProbe: true,
})

// HasResolver reports whether ctx already carries a configured *Resolver.
func HasResolver(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	r, ok := ctx.Value(ctxKey{}).(*Resolver)
	return ok && r != nil
}

// FromContext returns the Resolver attached to ctx, or a lightweight PATH-only
// resolver when none is attached.
func FromContext(ctx context.Context) *Resolver {
	if ctx != nil {
		if r, ok := ctx.Value(ctxKey{}).(*Resolver); ok && r != nil {
			return r
		}
	}
	return fallbackPATHResolver
}
