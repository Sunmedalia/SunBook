package toolpath

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func makeExec(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSixTierPrecedence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission bits test")
	}
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "ws")
	explicitDir := filepath.Join(tmp, "explicit")
	projVenv := filepath.Join(ws, ".venv", "bin")
	extraDir := filepath.Join(tmp, "extra")
	envDir := filepath.Join(tmp, "env")
	managedDir := filepath.Join(tmp, "managed")
	probedDir := filepath.Join(tmp, "probed")

	explicitBin := makeExec(t, explicitDir, "mytool")
	projBin := makeExec(t, projVenv, "mytool")
	extraBin := makeExec(t, extraDir, "mytool")
	envBin := makeExec(t, envDir, "mytool")
	managedBin := makeExec(t, managedDir, "mytool")
	probedBin := makeExec(t, probedDir, "mytool")

	t.Setenv("PATH", envDir)
	t.Setenv("VIRTUAL_ENV", "")
	t.Setenv("CONDA_PREFIX", "")

	newR := func() *Resolver {
		return NewResolver(ResolverConfig{
			ManagedBinDir:  managedDir,
			ExtraPaths:     []string{extraDir},
			ShellProbeMode: ShellProbeOff,
			WellKnownProbeFunc: func(string, map[string]string, bool) []ProbedDir {
				return []ProbedDir{{Dir: probedDir, Label: "nvm"}}
			},
		})
	}

	// Tier 1: Explicit path beats everything.
	res, err := newR().Resolve(ResolveRequest{
		Primary:           Candidate{Command: explicitBin},
		WorkspaceRoot:     ws,
		Trusted:           true,
		AllowProjectLocal: true,
	})
	if err != nil || res.Path != explicitBin || res.Source != SourceExplicit {
		t.Fatalf("Tier 1 failed: res=%+v err=%v", res, err)
	}

	// Tier 2: Project-local .venv/bin beats extraPaths/PATH/managed/probed when trusted.
	res, err = newR().Resolve(ResolveRequest{
		Primary:           Candidate{Command: "mytool"},
		WorkspaceRoot:     ws,
		Trusted:           true,
		AllowProjectLocal: true,
	})
	if err != nil || res.Path != projBin || res.Source != SourceProjectLocal {
		t.Fatalf("Tier 2 failed: res=%+v err=%v", res, err)
	}

	// Security boundary: untrusted workspace must skip Tier 2 and fall through to Tier 3.
	res, err = newR().Resolve(ResolveRequest{
		Primary:           Candidate{Command: "mytool"},
		WorkspaceRoot:     ws,
		Trusted:           false,
		AllowProjectLocal: true,
	})
	if err != nil || res.Path != extraBin || res.Source != SourceExtraPath {
		t.Fatalf("Untrusted workspace should skip Tier 2 to Tier 3: res=%+v err=%v", res, err)
	}

	// Security boundary: AllowProjectLocal=false skips Tier 2 even when trusted (e.g. git/rg).
	res, err = newR().Resolve(ResolveRequest{
		Primary:           Candidate{Command: "mytool"},
		WorkspaceRoot:     ws,
		Trusted:           true,
		AllowProjectLocal: false,
	})
	if err != nil || res.Path != extraBin || res.Source != SourceExtraPath {
		t.Fatalf("AllowProjectLocal=false should skip Tier 2: res=%+v err=%v", res, err)
	}

	// Tier 4: Without extraPaths hit, active $PATH beats managed & probed.
	os.Remove(extraBin)
	res, err = newR().Resolve(ResolveRequest{
		Primary:           Candidate{Command: "mytool"},
		WorkspaceRoot:     ws,
		Trusted:           false,
		AllowProjectLocal: true,
	})
	if err != nil || res.Path != envBin || res.Source != SourceEnvPATH {
		t.Fatalf("Tier 4 failed: res=%+v err=%v", res, err)
	}

	// Tier 5: Without $PATH hit, managed dir beats probed.
	os.Remove(envBin)
	res, err = newR().Resolve(ResolveRequest{
		Primary:           Candidate{Command: "mytool"},
		WorkspaceRoot:     ws,
		Trusted:           false,
		AllowProjectLocal: true,
	})
	if err != nil || res.Path != managedBin || res.Source != SourceManaged {
		t.Fatalf("Tier 5 failed: res=%+v err=%v", res, err)
	}

	// Tier 6: Without managed hit, probed dir rescues it and preserves label.
	os.Remove(managedBin)
	res, err = newR().Resolve(ResolveRequest{
		Primary:           Candidate{Command: "mytool"},
		WorkspaceRoot:     ws,
		Trusted:           false,
		AllowProjectLocal: true,
	})
	if err != nil || res.Path != probedBin || res.Source != SourceProbed || res.SourceDetail != "nvm" {
		t.Fatalf("Tier 6 failed: res=%+v err=%v", res, err)
	}

	// Child EnvPATH must include the resolved directory first so #!/usr/bin/env siblings resolve.
	parts := filepath.SplitList(res.EnvPATH)
	if len(parts) == 0 || parts[0] != probedDir {
		t.Fatalf("expected EnvPATH to start with %s, got %q", probedDir, res.EnvPATH)
	}

	// Missing across all tiers returns NotFoundError matching ErrNotFound & exec.ErrNotFound.
	os.Remove(probedBin)
	_, err = newR().Resolve(ResolveRequest{
		Primary: Candidate{Command: "mytool"},
	})
	var nf *NotFoundError
	if !errors.As(err, &nf) || !errors.Is(err, ErrNotFound) || !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("expected NotFoundError, got %v", err)
	}
}

func TestTierMajorFallbackOrdering(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission bits test")
	}
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "ws")
	projBin := filepath.Join(ws, ".venv", "bin")
	envBin := filepath.Join(tmp, "env")

	fbInProj := makeExec(t, projBin, "basedpyright-langserver")
	makeExec(t, envBin, "pyright-langserver")

	t.Setenv("PATH", envBin)
	t.Setenv("VIRTUAL_ENV", "")
	t.Setenv("CONDA_PREFIX", "")

	r := NewResolver(ResolverConfig{DisableSystemProbe: true})
	res, err := r.Resolve(ResolveRequest{
		Primary:           Candidate{Command: "pyright-langserver", Args: []string{"--stdio"}},
		Fallbacks:         []Candidate{{Command: "basedpyright-langserver", Args: []string{"--stdio"}}},
		WorkspaceRoot:     ws,
		Trusted:           true,
		AllowProjectLocal: true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Path != fbInProj || !res.UsedFallback || res.Source != SourceProjectLocal {
		t.Fatalf("expected project-local fallback to win over global primary, got %+v", res)
	}

	// When both primary and fallback exist in the same tier, primary wins.
	primaryInProj := makeExec(t, projBin, "pyright-langserver")
	res, err = r.Resolve(ResolveRequest{
		Primary:           Candidate{Command: "pyright-langserver", Args: []string{"--stdio"}},
		Fallbacks:         []Candidate{{Command: "basedpyright-langserver", Args: []string{"--stdio"}}},
		WorkspaceRoot:     ws,
		Trusted:           true,
		AllowProjectLocal: true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Path != primaryInProj || res.UsedFallback {
		t.Fatalf("expected primary in same tier to win, got %+v", res)
	}
}

func TestToolOverrideAndHomeExpansion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission bits test")
	}
	home := t.TempDir()
	custom := makeExec(t, filepath.Join(home, "mybins"), "custom-ruff")
	t.Setenv("PATH", t.TempDir())

	r := NewResolver(ResolverConfig{
		HomeDir:            home,
		DisableSystemProbe: true,
		ToolOverrides:      map[string]string{"ruff": "~/mybins/custom-ruff"},
	})
	res, err := r.Resolve(ResolveRequest{
		ToolID:  "ruff",
		Primary: Candidate{Command: "ruff"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Path != custom || res.Source != SourceExplicit {
		t.Fatalf("expected custom ruff %s, got %+v", custom, res)
	}
}

func TestClientEnvSnapshotUpdate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission bits test")
	}
	tmp := t.TempDir()
	clientDir := filepath.Join(tmp, "client-bin")
	clientTool := makeExec(t, clientDir, "pyright-langserver")
	t.Setenv("PATH", t.TempDir())

	r := NewResolver(ResolverConfig{DisableSystemProbe: true})
	if _, err := r.Resolve(ResolveRequest{Primary: Candidate{Command: "pyright-langserver"}}); err == nil {
		t.Fatal("expected not found before SetClientEnv")
	}
	if !r.SetClientEnv(map[string]string{"PATH": clientDir}) {
		t.Fatal("expected SetClientEnv to report change")
	}
	if r.SetClientEnv(map[string]string{"PATH": clientDir}) {
		t.Fatal("expected identical SetClientEnv to report no change")
	}
	res, err := r.Resolve(ResolveRequest{Primary: Candidate{Command: "pyright-langserver"}})
	if err != nil || res.Path != clientTool || res.Source != SourceEnvPATH {
		t.Fatalf("expected resolution from client env PATH, got res=%+v err=%v", res, err)
	}
}

func TestContextFallbackIsPATHOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable permission bits test")
	}
	t.Setenv("PATH", t.TempDir())
	r := FromContext(context.Background())
	if _, err := r.LookPath("definitely-not-a-real-binary-xyz"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestApplyEnvMergesPathAndOverrides(t *testing.T) {
	base := []string{"HOME=/tmp/u", "PATH=/usr/bin", "KEEP=1"}
	got := ApplyEnv(base, "/custom/bin:/usr/bin", map[string]string{"VIRTUAL_ENV": "/proj/.venv", "PATH": "/ignored"}, map[string]string{"FOO": "bar"})
	m := map[string]string{}
	for _, entry := range got {
		k, v, _ := strings.Cut(entry, "=")
		m[k] = v
	}
	if m["PATH"] != "/custom/bin:/usr/bin" || m["VIRTUAL_ENV"] != "/proj/.venv" || m["FOO"] != "bar" || m["KEEP"] != "1" {
		t.Fatalf("unexpected merged env: %#v", m)
	}
}

func TestFirstLaunchEnvPATHIncludesProbedRuntimeOnColdCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shebang test")
	}
	tmp := t.TempDir()
	extraDir := filepath.Join(tmp, "extra")
	envDir := filepath.Join(tmp, "env")
	managedDir := filepath.Join(tmp, "managed")
	probedDir := filepath.Join(tmp, "probed-runtime")
	for _, d := range []string{extraDir, envDir, managedDir, probedDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	// Symlink a real binary (/bin/sh) as the probed runtime so #!/usr/bin/env works
	// on both macOS and Linux (macOS disallows nested script shebangs).
	runtimeName := "sunbook-test-probed-rt"
	if err := os.Symlink("/bin/sh", filepath.Join(probedDir, runtimeName)); err != nil {
		t.Fatal(err)
	}
	writeWrapper := func(dir, name string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		body := "#!/usr/bin/env " + runtimeName + "\necho runtime-ok-" + name + "\n"
		if err := os.WriteFile(p, []byte(body), 0755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	extraWrapper := writeWrapper(extraDir, "extra-lsp")
	envWrapper := writeWrapper(envDir, "env-lsp")
	managedWrapper := writeWrapper(managedDir, "managed-lsp")
	// Also put a lower-priority extra-lsp in probedDir to verify primary tier precedence is preserved.
	makeExec(t, probedDir, "extra-lsp")

	// Minimal PATH without probedDir so /usr/bin/env ONLY succeeds if EnvPATH includes probedDir.
	t.Setenv("PATH", envDir+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")

	cases := []struct {
		name       string
		cmd        string
		wantPath   string
		wantSource Source
	}{
		{"extraPaths", "extra-lsp", extraWrapper, SourceExtraPath},
		{"envPATH", "env-lsp", envWrapper, SourceEnvPATH},
		{"managed", "managed-lsp", managedWrapper, SourceManaged},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Fresh resolver with a completely COLD Tier 6 probe cache on every subtest.
			r := NewResolver(ResolverConfig{
				ManagedBinDir:  managedDir,
				ExtraPaths:     []string{extraDir},
				ShellProbeMode: ShellProbeOff,
				WellKnownProbeFunc: func(string, map[string]string, bool) []ProbedDir {
					return []ProbedDir{{Dir: probedDir, Label: "nvm"}}
				},
			})
			res, err := r.Resolve(ResolveRequest{Primary: Candidate{Command: tc.cmd}})
			if err != nil {
				t.Fatalf("Resolve(%s) failed: %v", tc.cmd, err)
			}
			if res.Path != tc.wantPath || res.Source != tc.wantSource {
				t.Fatalf("tier precedence broken: got path=%s source=%s, want path=%s source=%s", res.Path, res.Source, tc.wantPath, tc.wantSource)
			}
			cmd := exec.Command(res.Path)
			cmd.Env = ApplyEnv(os.Environ(), res.EnvPATH, nil, nil)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("first launch of %s failed (EnvPATH=%q): %v\noutput: %s", tc.cmd, res.EnvPATH, err, string(out))
			}
			if strings.TrimSpace(string(out)) != "runtime-ok-"+tc.cmd {
				t.Fatalf("unexpected output from %s: %q", tc.cmd, string(out))
			}
		})
	}
}

func TestRelativePATHRejectedAndExplicitRelativeResolvedToAbs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable test")
	}
	tmp := t.TempDir()
	cwdDir := filepath.Join(tmp, "cwd")
	otherWS := filepath.Join(tmp, "workspace")
	absDir := filepath.Join(tmp, "abs-bin")
	for _, d := range []string{filepath.Join(cwdDir, "local-bin"), filepath.Join(otherWS, ".venv", "bin"), absDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	makeExec(t, filepath.Join(cwdDir, "local-bin"), "rel-tool")
	makeExec(t, absDir, "abs-tool")
	wsTool := filepath.Join(otherWS, ".venv", "bin", "ws-tool")
	if err := os.WriteFile(wsTool, []byte("#!/bin/sh\necho from-workspace\n"), 0755); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(cwdDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	// 1. Implicit relative PATH entry ("local-bin") must be rejected like exec.LookPath.
	t.Setenv("PATH", "local-bin")
	r := NewResolver(ResolverConfig{DisableSystemProbe: true})
	if _, err := r.Resolve(ResolveRequest{
		Primary:       Candidate{Command: "rel-tool"},
		WorkspaceRoot: otherWS,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected implicit relative PATH entry to be rejected, got %v", err)
	}

	// 2. Mixed relative + absolute PATH must resolve absolute binary and omit relative entries from EnvPATH.
	t.Setenv("PATH", "local-bin"+string(os.PathListSeparator)+absDir)
	res, err := r.Resolve(ResolveRequest{
		Primary:       Candidate{Command: "abs-tool"},
		WorkspaceRoot: otherWS,
	})
	if err != nil {
		t.Fatalf("expected abs-tool to resolve: %v", err)
	}
	if !filepath.IsAbs(res.Path) {
		t.Fatalf("expected absolute Path, got %q", res.Path)
	}
	for _, d := range filepath.SplitList(res.EnvPATH) {
		if !filepath.IsAbs(d) {
			t.Fatalf("expected EnvPATH to contain only absolute directories, found %q in %q", d, res.EnvPATH)
		}
	}

	// 3. Explicit relative command with Trusted + AllowProjectLocal + WorkspaceRoot anchors to
	// WorkspaceRoot and returns an absolute path executable from any Cmd.Dir.
	res, err = r.Resolve(ResolveRequest{
		Primary:           Candidate{Command: "./.venv/bin/ws-tool"},
		WorkspaceRoot:     otherWS,
		Trusted:           true,
		AllowProjectLocal: true,
	})
	if err != nil {
		t.Fatalf("expected explicit workspace-relative command to resolve: %v", err)
	}
	if !filepath.IsAbs(res.Path) || res.Path != wsTool {
		t.Fatalf("expected absolute path %q, got %q", wsTool, res.Path)
	}
	cmd := exec.Command(res.Path)
	cmd.Dir = cwdDir
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "from-workspace" {
		t.Fatalf("executing resolved path from different Cmd.Dir failed: out=%q err=%v", string(out), err)
	}
	for _, d := range filepath.SplitList(res.EnvPATH) {
		if !filepath.IsAbs(d) {
			t.Fatalf("expected EnvPATH to contain only absolute directories, found %q in %q", d, res.EnvPATH)
		}
	}

	// 3b. Infrastructure tools (AllowProjectLocal=false) and untrusted workspaces (Trusted=false)
	// must reject relative explicit commands even when WorkspaceRoot is provided.
	if _, err := r.Resolve(ResolveRequest{
		ToolID:            "rg",
		Primary:           Candidate{Command: "rg"},
		ToolOverrides:     map[string]string{"rg": "./.venv/bin/ws-tool"},
		WorkspaceRoot:     otherWS,
		Trusted:           true,
		AllowProjectLocal: false,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected relative tool override to be rejected when AllowProjectLocal=false, got %v", err)
	}
	if _, err := r.Resolve(ResolveRequest{
		Primary:           Candidate{Command: "./.venv/bin/ws-tool"},
		WorkspaceRoot:     otherWS,
		Trusted:           false,
		AllowProjectLocal: true,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected relative explicit command to be rejected in untrusted workspace, got %v", err)
	}

	// 4. Relative explicit command without WorkspaceRoot must be rejected instead of using arbitrary process cwd.
	if _, err := r.Resolve(ResolveRequest{
		Primary:           Candidate{Command: "./local-bin/rel-tool"},
		Trusted:           true,
		AllowProjectLocal: true,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected relative command without WorkspaceRoot to be rejected, got %v", err)
	}

	// 5. Relative extraPaths and relative probed dirs must also be rejected.
	rRel := NewResolver(ResolverConfig{
		ExtraPaths:     []string{"local-bin"},
		ShellProbeMode: ShellProbeOff,
		WellKnownProbeFunc: func(string, map[string]string, bool) []ProbedDir {
			return []ProbedDir{{Dir: "local-bin", Label: "bad-relative"}}
		},
	})
	if _, err := rRel.Resolve(ResolveRequest{Primary: Candidate{Command: "rel-tool"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected relative extraPaths/probed dir to be rejected, got %v", err)
	}
}

type fakeExecFileInfo struct {
	name string
	mode os.FileMode
}

func (f fakeExecFileInfo) Name() string       { return f.name }
func (f fakeExecFileInfo) Size() int64        { return 1 }
func (f fakeExecFileInfo) Mode() os.FileMode  { return f.mode }
func (f fakeExecFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeExecFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeExecFileInfo) Sys() any           { return nil }

func TestCheckExecutablePathForOSWindowsPrefersExecExtensions(t *testing.T) {
	dir := t.TempDir()
	// Simulate an npm/mason/scoop bin directory containing both an extensionless
	// POSIX shell shim and Windows .cmd / .exe wrappers.
	shShim := filepath.Join(dir, "pyright-langserver")
	cmdShim := filepath.Join(dir, "pyright-langserver.cmd")
	if err := os.WriteFile(shShim, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cmdShim, []byte("@echo off\r\n"), 0644); err != nil {
		t.Fatal(err)
	}

	gotWin, ok := checkExecutablePathForOS("windows", shShim, true, os.Stat)
	if !ok || gotWin != cmdShim {
		t.Fatalf("windows checkExecutablePath = (%q, %v), want (%q, true)", gotWin, ok, cmdShim)
	}
	// When allowBatch is false, .cmd/.bat and extensionless POSIX sh shims are both skipped.
	if gotNoBatch, ok := checkExecutablePathForOS("windows", shShim, false, os.Stat); ok || gotNoBatch != "" {
		t.Fatalf("windows DisallowBatch extensionless sh shim + .cmd = (%q, %v), want empty/false", gotNoBatch, ok)
	}
	if gotNoBatch, ok := checkExecutablePathForOS("windows", cmdShim, false, os.Stat); ok || gotNoBatch != "" {
		t.Fatalf("windows DisallowBatch explicit .cmd = (%q, %v), want empty/false", gotNoBatch, ok)
	}
	batOnlyBase := filepath.Join(dir, "only-batch")
	if err := os.WriteFile(batOnlyBase+".bat", []byte("@echo off\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if gotNoBatch, ok := checkExecutablePathForOS("windows", batOnlyBase, false, os.Stat); ok || gotNoBatch != "" {
		t.Fatalf("windows DisallowBatch bare .bat = (%q, %v), want empty/false", gotNoBatch, ok)
	}
	// Use a synthetic stat function for the linux check so POSIX 0755 execute
	// bits are tested deterministically even when tests run on Windows.
	linuxStat := func(p string) (os.FileInfo, error) {
		if p == shShim {
			return fakeExecFileInfo{name: filepath.Base(p), mode: 0755}, nil
		}
		if p == cmdShim {
			return fakeExecFileInfo{name: filepath.Base(p), mode: 0644}, nil
		}
		return nil, os.ErrNotExist
	}
	gotUnix, ok := checkExecutablePathForOS("linux", shShim, true, linuxStat)
	if !ok || gotUnix != shShim {
		t.Fatalf("linux checkExecutablePath = (%q, %v), want (%q, true)", gotUnix, ok, shShim)
	}

	// .exe takes priority over .cmd and extensionless sh shim.
	exeBin := filepath.Join(dir, "clangd.exe")
	cmdBin := filepath.Join(dir, "clangd.cmd")
	plainBin := filepath.Join(dir, "clangd")
	for _, f := range []string{plainBin, cmdBin, exeBin} {
		if err := os.WriteFile(f, []byte("x"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	gotExe, ok := checkExecutablePathForOS("windows", plainBin, true, os.Stat)
	if !ok || gotExe != exeBin {
		t.Fatalf("windows .exe precedence = (%q, %v), want (%q, true)", gotExe, ok, exeBin)
	}
	gotExeNoBatch, ok := checkExecutablePathForOS("windows", plainBin, false, os.Stat)
	if !ok || gotExeNoBatch != exeBin {
		t.Fatalf("windows DisallowBatch .exe = (%q, %v), want (%q, true)", gotExeNoBatch, ok, exeBin)
	}
}

func TestResolverWindowsDisallowBatchSkipsPOSIXShimAndFindsLaterExe(t *testing.T) {
	npmDir := t.TempDir()
	nativeDir := t.TempDir()
	// Earlier directory mimics %APPDATA%\npm containing POSIX sh shim + .cmd + .ps1 (no .exe).
	for _, name := range []string{"foo", "foo.cmd", "foo.ps1"} {
		if err := os.WriteFile(filepath.Join(npmDir, name), []byte("shim"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	nativeExe := filepath.Join(nativeDir, "foo.exe")
	if err := os.WriteFile(nativeExe, []byte("MZ"), 0755); err != nil {
		t.Fatal(err)
	}

	r := NewResolver(ResolverConfig{
		ExtraPaths:         []string{npmDir, nativeDir},
		ShellProbeMode:     ShellProbeOff,
		DisableSystemProbe: true,
	})
	r.goos = "windows"

	// With DisallowBatch, Resolve skips both foo (POSIX shim) and foo.cmd in npmDir
	// and finds nativeDir/foo.exe instead.
	res, err := r.Resolve(ResolveRequest{
		Primary:       Candidate{Command: "foo"},
		DisallowBatch: true,
	})
	if err != nil {
		t.Fatalf("expected later foo.exe to be found, got err=%v", err)
	}
	if res.Path != nativeExe {
		t.Fatalf("Resolve(DisallowBatch=true) = %q, want %q", res.Path, nativeExe)
	}

	// If no .exe exists anywhere, DisallowBatch returns ErrNotFound instead of the POSIX sh shim.
	rOnlyShim := NewResolver(ResolverConfig{
		ExtraPaths:         []string{npmDir},
		ShellProbeMode:     ShellProbeOff,
		DisableSystemProbe: true,
	})
	rOnlyShim.goos = "windows"
	if res, err := rOnlyShim.Resolve(ResolveRequest{
		Primary:       Candidate{Command: "foo"},
		DisallowBatch: true,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when only POSIX sh shim + .cmd exist, got res=%+v err=%v", res, err)
	}
}

func TestValidateBatchExecForOS(t *testing.T) {
	// Safe arguments to npm/Mason .cmd/.bat shims pass, including ordinary Windows
	// paths with spaces, parentheses, and exclamation marks, plus batch shims under
	// C:\Program Files (x86)\...
	if err := ValidateBatchExecForOS("windows", `C:\Users\alice\AppData\Roaming\npm\pyright-langserver.cmd`, []string{"--stdio"}); err != nil {
		t.Fatalf("expected safe .cmd args to pass, got %v", err)
	}
	if err := ValidateBatchExecForOS("windows", `C:\Program Files (x86)\nodejs\npm.cmd`, []string{"install", "--prefix", `C:\Users\me\proj (1)`}); err != nil {
		t.Fatalf("expected Program Files (x86) batch path and proj (1) arg to pass, got %v", err)
	}
	if err := ValidateBatchExecForOS("windows", `C:\Users\alice\AppData\Roaming\npm\prettier.cmd`, []string{"--stdin-filepath", `C:\Users\me\proj (1)\Foo (copy).ts`}); err != nil {
		t.Fatalf("expected parenthesized formatter filepath to pass, got %v", err)
	}
	if err := ValidateBatchExecForOS("windows", `C:\tools\jdtls\bin\jdtls.bat`, []string{"-data", `C:\Users\My Name\AppData\Local\SunBook\lsp\jdtls\abc123`, "--jvm-arg=-Xmx2G"}); err != nil {
		t.Fatalf("expected safe jdtls .bat args to pass, got %v", err)
	}
	// Native .exe is unaffected even when args contain cmd metacharacters.
	if err := ValidateBatchExecForOS("windows", `C:\tools\gopls.exe`, []string{"--root", `C:\proj\a&calc|b%PATH%^c`}); err != nil {
		t.Fatalf("native .exe should not be blocked by batch guard, got %v", err)
	}
	// Unix OS is unaffected.
	if err := ValidateBatchExecForOS("linux", `/tmp/tool.cmd`, []string{"a&b"}); err != nil {
		t.Fatalf("linux should not be blocked by windows batch guard, got %v", err)
	}
	// Unsafe cmd.exe metacharacters in args must be rejected on Windows.
	unsafeArgs := []string{
		`C:\proj\a&calc\f`,
		`C:\proj\a|whoami`,
		`C:\proj\a^b`,
		`C:\proj\%COMSPEC%\f`,
		`C:\proj\a>out`,
		`C:\proj\a<in`,
		`C:\proj\a"b`,
		"C:\\proj\\a\nb",
		"C:\\proj\\a\rb",
		"C:\\proj\\a\x00b",
	}
	for _, arg := range unsafeArgs {
		if err := ValidateBatchExecForOS("windows", `C:\npm\pyright-langserver.cmd`, []string{"--root", arg}); err == nil {
			t.Fatalf("expected unsafe batch arg %q to be rejected", arg)
		}
	}
	// Unsafe cmd.exe metacharacters in the batch command path itself must also be rejected
	// (Go leaves argv[0] unquoted when it has no spaces, and %VAR% expands even inside quotes).
	unsafeCmds := []string{
		`C:\work\R&D\app\node_modules\.bin\typescript-language-server.cmd`,
		`C:\Users\My Name\%COMSPEC%\npm\pyright-langserver.cmd`,
		`C:\work\a|calc\tool.bat`,
		`C:\work\a^b\tool.cmd`,
		"C:\\work\\a\nb\\tool.cmd",
	}
	for _, cmdPath := range unsafeCmds {
		if err := ValidateBatchExecForOS("windows", cmdPath, []string{"--stdio"}); err == nil {
			t.Fatalf("expected unsafe batch command path %q to be rejected", cmdPath)
		}
	}
}
