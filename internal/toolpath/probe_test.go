package toolpath

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscoverNVMNodeBinsRespectsDefaultAliasAndSemver(t *testing.T) {
	nvmDir := t.TempDir()
	for _, v := range []string{"v18.20.4", "v20.18.0", "v22.9.0", "v22.11.2"} {
		if err := os.MkdirAll(filepath.Join(nvmDir, "versions", "node", v, "bin"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(nvmDir, "alias", "lts"), 0755); err != nil {
		t.Fatal(err)
	}
	// default -> lts/iron -> v20
	if err := os.WriteFile(filepath.Join(nvmDir, "alias", "default"), []byte("lts/iron\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nvmDir, "alias", "lts", "iron"), []byte("v20\n"), 0644); err != nil {
		t.Fatal(err)
	}

	bins := discoverNVMNodeBins(nvmDir)
	if len(bins) != 2 {
		t.Fatalf("expected 2 nvm bin dirs (default + newest), got %v", bins)
	}
	wantFirst := filepath.Join(nvmDir, "versions", "node", "v20.18.0", "bin")
	wantSecond := filepath.Join(nvmDir, "versions", "node", "v22.11.2", "bin")
	if bins[0] != wantFirst || bins[1] != wantSecond {
		t.Fatalf("unexpected nvm order: got %v want [%s %s]", bins, wantFirst, wantSecond)
	}
}

func TestScanWellKnownToolchainsMasonToggle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix paths test")
	}
	home := t.TempDir()
	masonBin := filepath.Join(home, ".local", "share", "nvim", "mason", "bin")
	if err := os.MkdirAll(masonBin, 0755); err != nil {
		t.Fatal(err)
	}
	makeExec(t, masonBin, "pyright-langserver")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")

	// With DetectMason=false, mason bin is ignored.
	rNoMason := NewResolver(ResolverConfig{
		HomeDir:        home,
		ShellProbeMode: ShellProbeOff,
		DetectMason:    false,
	})
	if _, err := rNoMason.Resolve(ResolveRequest{Primary: Candidate{Command: "pyright-langserver"}}); err == nil {
		t.Fatal("expected mason binary to be ignored when DetectMason=false")
	}

	// With DetectMason=true, mason bin is discovered and tagged "mason".
	rMason := NewResolver(ResolverConfig{
		HomeDir:        home,
		ShellProbeMode: ShellProbeOff,
		DetectMason:    true,
	})
	res, err := rMason.Resolve(ResolveRequest{Primary: Candidate{Command: "pyright-langserver"}})
	if err != nil {
		t.Fatalf("expected mason binary to be discovered: %v", err)
	}
	if res.Source != SourceProbed || res.SourceDetail != "mason" {
		t.Fatalf("expected probed:mason, got %+v", res)
	}
}

func TestLazyProbeCachesAndRefreshes(t *testing.T) {
	var calls atomic.Int32
	dir := t.TempDir()
	r := NewResolver(ResolverConfig{
		ShellProbeMode: ShellProbeLogin,
		ShellProbeFunc: func(_ context.Context, _ string) []ProbedDir {
			calls.Add(1)
			return []ProbedDir{{Dir: dir, Label: "login-shell"}}
		},
		WellKnownProbeFunc: func(string, map[string]string, bool) []ProbedDir { return nil },
	})

	if got := r.ProbedDirs(); len(got) != 1 || got[0].Dir != dir {
		t.Fatalf("unexpected probed dirs: %+v", got)
	}
	_ = r.ProbedDirs()
	if calls.Load() != 1 {
		t.Fatalf("expected cached probe (1 call), got %d", calls.Load())
	}
	r.Refresh()
	_ = r.ProbedDirs()
	if calls.Load() != 2 {
		t.Fatalf("expected probe to re-run after Refresh (2 calls), got %d", calls.Load())
	}
}

func TestStaleInFlightProbeDiscardedAfterConfigure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable test")
	}
	staleDir := t.TempDir()
	makeExec(t, staleDir, "stale-login-tool")
	t.Setenv("PATH", t.TempDir())

	started := make(chan struct{})
	release := make(chan struct{})
	r := NewResolver(ResolverConfig{
		ShellProbeMode: ShellProbeLogin,
		ShellProbeFunc: func(_ context.Context, _ string) []ProbedDir {
			close(started)
			<-release
			return []ProbedDir{{Dir: staleDir, Label: "login-shell"}}
		},
		WellKnownProbeFunc: func(string, map[string]string, bool) []ProbedDir { return nil },
	})

	// Launch an in-flight Tier 6 probe under ShellProbeLogin.
	probeDone := make(chan []ProbedDir, 1)
	go func() {
		probeDone <- r.ProbedDirs()
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight probe to start")
	}

	// Reconfigure to ShellProbeOff while the old login-shell probe is still running.
	r.Configure(ResolverConfig{
		ShellProbeMode:     ShellProbeOff,
		WellKnownProbeFunc: func(string, map[string]string, bool) []ProbedDir { return nil },
	})

	// Immediately calling ProbedDirs() should NOT block on the stale probe or return staleDir.
	freshDirs := r.ProbedDirs()
	if len(freshDirs) != 0 {
		t.Fatalf("expected empty probed dirs under ShellProbeOff, got %+v", freshDirs)
	}

	// Unblock the old in-flight probe; its stale result must be discarded.
	close(release)
	select {
	case got := <-probeDone:
		if len(got) != 0 {
			t.Fatalf("expected discarded stale probe result, got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for old probe goroutine to finish")
	}

	// Subsequent ProbedDirs() and Resolve() must never see staleDir.
	if after := r.ProbedDirs(); len(after) != 0 {
		t.Fatalf("stale probe overwrote cache after Configure(ShellProbeOff): %+v", after)
	}
	if _, err := r.Resolve(ResolveRequest{Primary: Candidate{Command: "stale-login-tool"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for stale-login-tool after ShellProbeOff, got %v", err)
	}
}

func TestSetClientEnvRefreshesProbeForAllToolchainVars(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("UV_TOOL_BIN_DIR", "")
	t.Setenv("MISE_DATA_DIR", "")
	t.Setenv("ASDF_DATA_DIR", "")
	t.Setenv("XDG_DATA_HOME", "")

	uvDir := filepath.Join(tmp, "uv-bin")
	uvTool := makeExec(t, uvDir, "uv-only-tool")
	miseData := filepath.Join(tmp, "mise-data")
	miseTool := makeExec(t, filepath.Join(miseData, "shims"), "mise-only-tool")
	asdfData := filepath.Join(tmp, "asdf-data")
	asdfTool := makeExec(t, filepath.Join(asdfData, "shims"), "asdf-only-tool")
	xdgData := filepath.Join(tmp, "xdg-data")
	masonTool := makeExec(t, filepath.Join(xdgData, "nvim", "mason", "bin"), "mason-only-tool")

	r := NewResolver(ResolverConfig{
		HomeDir:        home,
		ShellProbeMode: ShellProbeOff,
		DetectMason:    true,
	})

	// Prime and cache initial Tier 6 probe before any client env is set.
	if _, err := r.Resolve(ResolveRequest{Primary: Candidate{Command: "uv-only-tool"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected initial miss before UV_TOOL_BIN_DIR, got %v", err)
	}

	cases := []struct {
		name       string
		env        map[string]string
		cmd        string
		wantPath   string
		wantDetail string
	}{
		{"UV_TOOL_BIN_DIR", map[string]string{"UV_TOOL_BIN_DIR": uvDir}, "uv-only-tool", uvTool, "uv"},
		{"MISE_DATA_DIR", map[string]string{"MISE_DATA_DIR": miseData}, "mise-only-tool", miseTool, "mise"},
		{"ASDF_DATA_DIR", map[string]string{"ASDF_DATA_DIR": asdfData}, "asdf-only-tool", asdfTool, "asdf"},
		{"XDG_DATA_HOME", map[string]string{"XDG_DATA_HOME": xdgData}, "mason-only-tool", masonTool, "mason"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !r.SetClientEnv(tc.env) {
				t.Fatalf("expected SetClientEnv(%v) to return true", tc.env)
			}
			if r.SetClientEnv(tc.env) {
				t.Fatalf("expected repeated SetClientEnv(%v) to return false", tc.env)
			}
			res, err := r.Resolve(ResolveRequest{Primary: Candidate{Command: tc.cmd}})
			if err != nil {
				t.Fatalf("expected %s to resolve after updating %s, got %v", tc.cmd, tc.name, err)
			}
			if res.Path != tc.wantPath || res.Source != SourceProbed || res.SourceDetail != tc.wantDetail {
				t.Fatalf("unexpected resolution for %s: got %+v want path=%s detail=%s", tc.name, res, tc.wantPath, tc.wantDetail)
			}
		})
	}
}

func TestProbeShellPATHDoesNotHangOnBackgroundChildHoldingStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell probe test")
	}
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep binary not available")
	}

	// 1. Shell spawns a 3s background child inheriting stdout, prints complete NUL-delimited PATH, and exits.
	// Probe must return promptly with the complete PATH (and ignore relative entries).
	t.Run("preserves complete PATH with lingering stdout writer", func(t *testing.T) {
		fakeShell := filepath.Join(t.TempDir(), "fake-shell-ok.sh")
		script := "#!/bin/sh\n" +
			sleepBin + " 3 &\n" +
			"printf 'noisy banner\\n\\0/opt/probed-bg-bin:relative-ignored-dir:/usr/local/probed\\0'\n" +
			"exit 0\n"
		if err := os.WriteFile(fakeShell, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SHELL", fakeShell)

		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		start := time.Now()
		dirs := probeShellPATH(ctx, ShellProbeLogin)
		elapsed := time.Since(start)
		if elapsed > 800*time.Millisecond {
			t.Fatalf("probeShellPATH blocked on background stdout writer for %v", elapsed)
		}
		if len(dirs) != 2 || dirs[0].Dir != "/opt/probed-bg-bin" || dirs[1].Dir != "/usr/local/probed" {
			t.Fatalf("expected [/opt/probed-bg-bin /usr/local/probed], got %+v", dirs)
		}
	})

	// 2. Shell spawns a 3s background child inheriting stdout and exits without printing a complete NUL payload.
	t.Run("bounded return when shell exits without PATH payload", func(t *testing.T) {
		fakeShell := filepath.Join(t.TempDir(), "fake-shell-empty.sh")
		script := "#!/bin/sh\n" +
			sleepBin + " 3 &\n" +
			"printf 'partial banner without delimiters'\n" +
			"exit 0\n"
		if err := os.WriteFile(fakeShell, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SHELL", fakeShell)

		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		start := time.Now()
		dirs := probeShellPATH(ctx, ShellProbeLogin)
		elapsed := time.Since(start)
		if elapsed > 800*time.Millisecond {
			t.Fatalf("probeShellPATH blocked on background stdout writer for %v", elapsed)
		}
		if len(dirs) != 0 {
			t.Fatalf("expected nil/empty dirs when NUL-delimited PATH absent, got %+v", dirs)
		}
	})

	// 3. Foreground shell hangs for 3s; probe must abort at context deadline.
	t.Run("aborts hanging shell at context deadline", func(t *testing.T) {
		fakeShell := filepath.Join(t.TempDir(), "fake-shell-hang.sh")
		script := "#!/bin/sh\nexec " + sleepBin + " 3\n"
		if err := os.WriteFile(fakeShell, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SHELL", fakeShell)

		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer cancel()
		start := time.Now()
		dirs := probeShellPATH(ctx, ShellProbeLogin)
		elapsed := time.Since(start)
		if elapsed > 800*time.Millisecond {
			t.Fatalf("probeShellPATH exceeded deadline: elapsed=%v", elapsed)
		}
		if len(dirs) != 0 {
			t.Fatalf("expected no dirs from timed-out shell, got %+v", dirs)
		}
	})
}

func TestScanWellKnownToolchainsForWindows(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	appData := filepath.Join(root, "AppData", "Roaming")
	localAppData := filepath.Join(root, "AppData", "Local")
	progData := filepath.Join(root, "ProgramData")
	progFiles := filepath.Join(root, "ProgramFiles")

	pyRoot := filepath.Join(localAppData, "Programs", "Python")
	for _, v := range []string{"Python39", "Python312", "Python313"} {
		if err := os.MkdirAll(filepath.Join(pyRoot, v, "Scripts"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	env := map[string]string{
		"APPDATA":      appData,
		"LOCALAPPDATA": localAppData,
		"ProgramData":  progData,
		"ProgramFiles": progFiles,
	}
	dirs := scanWellKnownToolchainsForOS("windows", home, env, true)

	has := func(dir, label string) bool {
		for _, d := range dirs {
			if d.Dir == dir && d.Label == label {
				return true
			}
		}
		return false
	}

	wantEntries := []struct{ dir, label string }{
		{filepath.Join(home, "scoop", "shims"), "scoop"},
		{filepath.Join(appData, "npm"), "npm"},
		{filepath.Join(localAppData, "nvim-data", "mason", "bin"), "mason"},
		{filepath.Join(progData, "chocolatey", "bin"), "chocolatey"},
		{filepath.Join(progFiles, "LLVM", "bin"), "llvm"},
		{filepath.Join(progFiles, "Go", "bin"), "go"},
		{filepath.Join(progFiles, "nodejs"), "node"},
		{filepath.Join(pyRoot, "Python313"), "python"},
		{filepath.Join(pyRoot, "Python313", "Scripts"), "python"},
	}
	for _, want := range wantEntries {
		if !has(want.dir, want.label) {
			t.Fatalf("missing Windows probed dir %q (%s) in %+v", want.dir, want.label, dirs)
		}
	}

	// Verify Python313 precedes Python312 precedes Python39.
	pyDirs := discoverWindowsPythonDirs(pyRoot)
	wantPyOrder := []string{
		filepath.Join(pyRoot, "Python313"),
		filepath.Join(pyRoot, "Python313", "Scripts"),
		filepath.Join(pyRoot, "Python312"),
		filepath.Join(pyRoot, "Python312", "Scripts"),
		filepath.Join(pyRoot, "Python39"),
		filepath.Join(pyRoot, "Python39", "Scripts"),
	}
	if len(pyDirs) != len(wantPyOrder) {
		t.Fatalf("discoverWindowsPythonDirs = %v, want %v", pyDirs, wantPyOrder)
	}
	for i := range wantPyOrder {
		if pyDirs[i] != wantPyOrder[i] {
			t.Fatalf("discoverWindowsPythonDirs[%d] = %q, want %q", i, pyDirs[i], wantPyOrder[i])
		}
	}

	// With detectMason=false, nvim-data\mason\bin is excluded.
	dirsNoMason := scanWellKnownToolchainsForOS("windows", home, env, false)
	for _, d := range dirsNoMason {
		if d.Label == "mason" {
			t.Fatalf("unexpected mason dir when detectMason=false: %+v", d)
		}
	}
}
