package plugin

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResolveRelativeExecutableForOS(t *testing.T) {
	dir := t.TempDir()
	// Create both an extensionless Unix binary and a Windows .exe side-by-side.
	unixBin := filepath.Join(dir, "text-tools")
	winBin := filepath.Join(dir, "text-tools.exe")
	if err := os.WriteFile(unixBin, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(winBin, []byte("MZ"), 0755); err != nil {
		t.Fatal(err)
	}

	// On Windows, .exe must take precedence over the extensionless Unix binary.
	if got := resolveRelativeExecutableForOS("windows", unixBin, os.Stat); got != winBin {
		t.Fatalf("windows coexistence resolved to %q, want %q", got, winBin)
	}
	// On Linux/macOS, the extensionless binary stays selected.
	if got := resolveRelativeExecutableForOS("linux", unixBin, os.Stat); got != unixBin {
		t.Fatalf("linux resolved to %q, want %q", got, unixBin)
	}
	if got := resolveRelativeExecutableForOS("darwin", unixBin, os.Stat); got != unixBin {
		t.Fatalf("darwin resolved to %q, want %q", got, unixBin)
	}

	// Explicit .exe is preserved verbatim.
	if got := resolveRelativeExecutableForOS("windows", winBin, os.Stat); got != winBin {
		t.Fatalf("explicit .exe resolved to %q, want %q", got, winBin)
	}

	// Security (BatBadBut): extensionless relative commands must NEVER auto-resolve
	// to .cmd/.bat batch files on Windows.
	cmdBase := filepath.Join(dir, "helper")
	if err := os.WriteFile(cmdBase+".cmd", []byte("@echo off\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cmdBase+".bat", []byte("@echo off\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := resolveRelativeExecutableForOS("windows", cmdBase, os.Stat); got != cmdBase {
		t.Fatalf("windows must not auto-resolve relative command to .cmd/.bat, got %q", got)
	}

	// Directory named tool.exe must be ignored.
	dirClash := filepath.Join(dir, "mytool")
	if err := os.Mkdir(dirClash+".exe", 0755); err != nil {
		t.Fatal(err)
	}
	if got := resolveRelativeExecutableForOS("windows", dirClash, os.Stat); got != dirClash {
		t.Fatalf("expected directory .exe to be ignored, got %q", got)
	}
}

func TestResolveWindowsPython3WithFallbackStubSkippingAndShimUnwrapping(t *testing.T) {
	t.Run("skips_windowsapps_stub_and_uses_real_python_exe", func(t *testing.T) {
		stub := `C:\Users\dev\AppData\Local\Microsoft\WindowsApps\python3.exe`
		realPy := `C:\Python312\python.exe`
		var probed []string
		exe, args, ok := resolveWindowsPython3With(
			func(name string) []string {
				switch name {
				case "python3":
					return []string{stub}
				case "python":
					return []string{`C:\Users\dev\AppData\Local\Microsoft\WindowsApps\python.exe`, realPy}
				default:
					return nil
				}
			},
			func(path string, extra ...string) (string, bool) {
				probed = append(probed, path)
				if path == realPy {
					return realPy, true
				}
				return "", false
			},
		)
		if !ok || exe != realPy || len(args) != 0 {
			t.Fatalf("got (%q, %v, %v), want (%q, nil, true)", exe, args, ok, realPy)
		}
		if len(probed) != 2 || probed[0] != stub || probed[1] != realPy {
			t.Fatalf("unexpected probe order: %v", probed)
		}
	})

	t.Run("unwraps_pyenv_win_bat_shim_to_concrete_python_exe", func(t *testing.T) {
		shim := `C:\Users\dev\.pyenv\pyenv-win\shims\python.bat`
		realPy := `C:\Users\dev\.pyenv\pyenv-win\versions\3.12.4\python.exe`
		exe, args, ok := resolveWindowsPython3With(
			func(name string) []string {
				if name == "python" {
					return []string{shim}
				}
				return nil
			},
			func(path string, _ ...string) (string, bool) {
				if path == shim {
					return realPy, true
				}
				return "", false
			},
		)
		if !ok || exe != realPy || len(args) != 0 {
			t.Fatalf("pyenv-win shim unwrap = (%q, %v, %v), want (%q, nil, true)", exe, args, ok, realPy)
		}
	})

	t.Run("rejects_bat_shim_that_cannot_be_unwrapped", func(t *testing.T) {
		shim := `C:\Users\dev\.pyenv\pyenv-win\shims\python.bat`
		exe, args, ok := resolveWindowsPython3With(
			func(name string) []string {
				if name == "python" {
					return []string{shim}
				}
				return nil
			},
			func(path string, _ ...string) (string, bool) {
				return "", path == shim
			},
		)
		if ok || exe != "" || len(args) != 0 {
			t.Fatalf("expected non-unwrapped .bat shim to be rejected, got (%q, %v, %v)", exe, args, ok)
		}
	})

	t.Run("falls_back_to_py_launcher_with_dash3_when_unwrapped_empty", func(t *testing.T) {
		py2 := `C:\Python27\python.exe`
		pyLauncher := `C:\Windows\py.exe`
		exe, args, ok := resolveWindowsPython3With(
			func(name string) []string {
				switch name {
				case "python":
					return []string{py2}
				case "py":
					return []string{pyLauncher}
				default:
					return nil
				}
			},
			func(path string, extra ...string) (string, bool) {
				return "", path == pyLauncher && reflect.DeepEqual(extra, []string{"-3"})
			},
		)
		if !ok || exe != pyLauncher || !reflect.DeepEqual(args, []string{"-3"}) {
			t.Fatalf("got (%q, %v, %v), want (%q, [-3], true)", exe, args, ok, pyLauncher)
		}
	})

	t.Run("allows_working_store_installed_python3", func(t *testing.T) {
		storePy := `C:\Users\dev\AppData\Local\Microsoft\WindowsApps\python3.exe`
		exe, args, ok := resolveWindowsPython3With(
			func(name string) []string {
				if name == "python3" {
					return []string{storePy}
				}
				return nil
			},
			func(path string, _ ...string) (string, bool) {
				return "", path == storePy
			},
		)
		if !ok || exe != storePy || len(args) != 0 {
			t.Fatalf("got (%q, %v, %v), want (%q, nil, true)", exe, args, ok, storePy)
		}
	})

	t.Run("returns_false_when_only_python2_or_stubs_exist", func(t *testing.T) {
		exe, args, ok := resolveWindowsPython3With(
			func(name string) []string {
				return []string{`C:\Users\dev\AppData\Local\Microsoft\WindowsApps\` + name + `.exe`}
			},
			func(string, ...string) (string, bool) { return "", false },
		)
		if ok || exe != "" || len(args) != 0 {
			t.Fatalf("expected failure, got (%q, %v, %v)", exe, args, ok)
		}
	})
}

func TestProbePython3CacheSkipsTransientFailuresAndCachesDefinitiveResults(t *testing.T) {
	dir := t.TempDir()
	transientBin := filepath.Join(dir, "python-slow.exe")
	definitiveFailBin := filepath.Join(dir, "python2.exe")
	if err := os.WriteFile(transientBin, []byte("slow"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(definitiveFailBin, []byte("py2"), 0755); err != nil {
		t.Fatal(err)
	}

	// 1. Transient failure (e.g. cold-start timeout / cancelled ctx) must NOT be cached.
	transientCalls := 0
	runner := func(_ context.Context, _ string, _ []string) python3ProbeOutcome {
		transientCalls++
		if transientCalls == 1 {
			return python3ProbeOutcome{ok: false, cacheable: false}
		}
		return python3ProbeOutcome{ok: true, resolvedExe: transientBin, cacheable: true}
	}
	if _, ok := probePython3ExecutableWith(context.Background(), transientBin, nil, os.Stat, runner); ok {
		t.Fatal("first transient call should return false")
	}
	gotExe, ok := probePython3ExecutableWith(context.Background(), transientBin, nil, os.Stat, runner)
	if !ok || gotExe != transientBin || transientCalls != 2 {
		t.Fatalf("expected retry after transient failure to succeed and cache, got exe=%q ok=%v calls=%d", gotExe, ok, transientCalls)
	}
	// Third call hits cache.
	gotExe, ok = probePython3ExecutableWith(context.Background(), transientBin, nil, os.Stat, runner)
	if !ok || gotExe != transientBin || transientCalls != 2 {
		t.Fatalf("expected cached success on third call, got exe=%q ok=%v calls=%d", gotExe, ok, transientCalls)
	}

	// 2. Definitive failure (non-zero process exit) IS cached.
	definitiveCalls := 0
	failRunner := func(_ context.Context, _ string, _ []string) python3ProbeOutcome {
		definitiveCalls++
		return python3ProbeOutcome{ok: false, cacheable: true}
	}
	if _, ok := probePython3ExecutableWith(context.Background(), definitiveFailBin, nil, os.Stat, failRunner); ok {
		t.Fatal("expected definitive failure to return false")
	}
	if _, ok := probePython3ExecutableWith(context.Background(), definitiveFailBin, nil, os.Stat, failRunner); ok || definitiveCalls != 1 {
		t.Fatalf("expected definitive failure to be cached (1 call), got ok=%v calls=%d", ok, definitiveCalls)
	}

	// 3. Probe env includes PATH with candidate dir and sibling bin dir (for pyenv-win shims).
	shimPath := filepath.Join(dir, "pyenv-win", "shims", "python.bat")
	env := python3ProbeEnv(shimPath)
	pathVal := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			pathVal = strings.TrimPrefix(kv, "PATH=")
			break
		}
	}
	if !strings.Contains(pathVal, filepath.Join(dir, "pyenv-win", "shims")) || !strings.Contains(pathVal, filepath.Join(dir, "pyenv-win", "bin")) {
		t.Fatalf("python3ProbeEnv missing shim/bin PATH entries: %q", pathVal)
	}

	// 4. Dynamic shims/launchers (pyenv-win .bat, scoop shims, py -3, and any
	// wrapper redirecting to a different python.exe) must NOT be cached so
	// version switches or uninstalled interpreters never go stale.
	if err := os.MkdirAll(filepath.Dir(shimPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shimPath, []byte("@echo off\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	scoopShim := filepath.Join(dir, "scoop", "shims", "python.exe")
	if err := os.MkdirAll(filepath.Dir(scoopShim), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scoopShim, []byte("MZ"), 0755); err != nil {
		t.Fatal(err)
	}
	pyLauncher := filepath.Join(dir, "py.exe")
	if err := os.WriteFile(pyLauncher, []byte("MZ"), 0755); err != nil {
		t.Fatal(err)
	}
	customWrapper := filepath.Join(dir, "wrapper-python.exe")
	if err := os.WriteFile(customWrapper, []byte("MZ"), 0755); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name      string
		path      string
		extraArgs []string
	}{
		{name: "pyenv_bat_shim", path: shimPath},
		{name: "scoop_exe_shim", path: scoopShim},
		{name: "py_launcher", path: pyLauncher, extraArgs: []string{"-3"}},
		{name: "redirecting_wrapper", path: customWrapper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			verRunner := func(_ context.Context, _ string, _ []string) python3ProbeOutcome {
				calls++
				if calls == 1 {
					return python3ProbeOutcome{ok: true, resolvedExe: filepath.Join(dir, "v312", "python.exe"), cacheable: true}
				}
				return python3ProbeOutcome{ok: true, resolvedExe: filepath.Join(dir, "v313", "python.exe"), cacheable: true}
			}
			got1, ok1 := probePython3ExecutableWith(context.Background(), tc.path, tc.extraArgs, os.Stat, verRunner)
			got2, ok2 := probePython3ExecutableWith(context.Background(), tc.path, tc.extraArgs, os.Stat, verRunner)
			if !ok1 || !ok2 || got1 == got2 || !strings.HasSuffix(got2, filepath.Join("v313", "python.exe")) || calls != 2 {
				t.Fatalf("%s went stale: got1=%q(%v) got2=%q(%v) calls=%d", tc.name, got1, ok1, got2, ok2, calls)
			}
		})
	}

	// 5. Dynamic shim definitive failures ARE cached briefly (TTL) and invalidated
	// immediately when version env vars (e.g. PYENV_VERSION) change or TTL expires.
	t.Run("dynamic_shim_definitive_failure_short_ttl_and_env_invalidation", func(t *testing.T) {
		failShim := filepath.Join(dir, "pyenv-win", "shims", "python-missing.bat")
		if err := os.WriteFile(failShim, []byte("@echo off\r\n"), 0755); err != nil {
			t.Fatal(err)
		}
		baseTime := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
		curTime := baseTime
		python3ProbeMu.Lock()
		prevNow := python3ProbeNow
		python3ProbeNow = func() time.Time { return curTime }
		python3ProbeMu.Unlock()
		defer func() {
			python3ProbeMu.Lock()
			python3ProbeNow = prevNow
			python3ProbeMu.Unlock()
		}()

		t.Setenv("PYENV_VERSION", "")
		calls := 0
		shimRunner := func(_ context.Context, _ string, _ []string) python3ProbeOutcome {
			calls++
			if os.Getenv("PYENV_VERSION") == "3.13.0" {
				return python3ProbeOutcome{ok: true, resolvedExe: filepath.Join(dir, "v313", "python.exe"), cacheable: true}
			}
			return python3ProbeOutcome{ok: false, cacheable: true}
		}
		// First definitive failure is cached for 45s.
		if _, ok := probePython3ExecutableWith(context.Background(), failShim, nil, os.Stat, shimRunner); ok || calls != 1 {
			t.Fatalf("first probe expected failure (calls=1), got ok=%v calls=%d", ok, calls)
		}
		// Within TTL, cached failure avoids re-spawning the shim.
		curTime = baseTime.Add(20 * time.Second)
		if _, ok := probePython3ExecutableWith(context.Background(), failShim, nil, os.Stat, shimRunner); ok || calls != 1 {
			t.Fatalf("expected cached shim failure within TTL (calls=1), got ok=%v calls=%d", ok, calls)
		}
		// After TTL expires, shim is probed again.
		curTime = baseTime.Add(dynamicShimFailCacheTTL + time.Second)
		if _, ok := probePython3ExecutableWith(context.Background(), failShim, nil, os.Stat, shimRunner); ok || calls != 2 {
			t.Fatalf("expected re-probe after TTL expiry (calls=2), got ok=%v calls=%d", ok, calls)
		}
		// Changing PYENV_VERSION immediately bypasses the cached failure and succeeds.
		t.Setenv("PYENV_VERSION", "3.13.0")
		gotExe, ok := probePython3ExecutableWith(context.Background(), failShim, nil, os.Stat, shimRunner)
		if !ok || !strings.HasSuffix(gotExe, filepath.Join("v313", "python.exe")) || calls != 3 {
			t.Fatalf("expected immediate re-probe on PYENV_VERSION change (calls=3), got exe=%q ok=%v calls=%d", gotExe, ok, calls)
		}
	})

	// 6. Plugin executable guard rejects Windows .cmd/.bat binaries.
	if err := validatePluginExecutableForOS("windows", `C:\tools\plugin.cmd`); err == nil {
		t.Fatal("expected Windows .cmd plugin executable to be rejected")
	}
	if err := validatePluginExecutableForOS("windows", `C:\tools\plugin.bat`); err == nil {
		t.Fatal("expected Windows .bat plugin executable to be rejected")
	}
	if err := validatePluginExecutableForOS("windows", `C:\tools\plugin.exe`); err != nil {
		t.Fatalf("expected Windows .exe plugin executable to pass, got %v", err)
	}
	if err := validatePluginExecutableForOS("linux", `/tmp/plugin.cmd`); err != nil {
		t.Fatalf("expected non-Windows executable to pass, got %v", err)
	}
}
