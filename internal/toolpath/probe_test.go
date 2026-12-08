package toolpath

import (
	"context"
	"errors"
	"os"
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
