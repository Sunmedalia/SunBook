package plugin

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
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

	// .cmd fallback works when .exe is absent, even if an extensionless file exists.
	cmdBase := filepath.Join(dir, "helper")
	if err := os.WriteFile(cmdBase, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cmdBase+".cmd", []byte("@echo off\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := resolveRelativeExecutableForOS("windows", cmdBase, os.Stat); got != cmdBase+".cmd" {
		t.Fatalf("windows .cmd coexistence resolved to %q, want %q", got, cmdBase+".cmd")
	}

	// Directory named tool.exe must be ignored.
	dirClash := filepath.Join(dir, "mytool")
	if err := os.Mkdir(dirClash+".exe", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dirClash+".bat", []byte("@echo off\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := resolveRelativeExecutableForOS("windows", dirClash, os.Stat); got != dirClash+".bat" {
		t.Fatalf("expected directory .exe to be skipped in favor of .bat, got %q", got)
	}
}

func TestResolveWindowsPython3WithFallbackAndStubSkipping(t *testing.T) {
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
			func(path string, extra ...string) bool {
				probed = append(probed, path)
				return path == realPy
			},
		)
		if !ok || exe != realPy || len(args) != 0 {
			t.Fatalf("got (%q, %v, %v), want (%q, nil, true)", exe, args, ok, realPy)
		}
		// realPy must be probed before the WindowsApps python.exe stub.
		if len(probed) != 2 || probed[0] != stub || probed[1] != realPy {
			t.Fatalf("unexpected probe order: %v", probed)
		}
	})

	t.Run("falls_back_to_py_launcher_with_dash3", func(t *testing.T) {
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
			func(path string, extra ...string) bool {
				return path == pyLauncher && reflect.DeepEqual(extra, []string{"-3"})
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
			func(path string, _ ...string) bool {
				return path == storePy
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
			func(string, ...string) bool { return false },
		)
		if ok || exe != "" || len(args) != 0 {
			t.Fatalf("expected failure, got (%q, %v, %v)", exe, args, ok)
		}
	})
}
