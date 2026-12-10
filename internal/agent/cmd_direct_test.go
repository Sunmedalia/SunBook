package agent

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func TestParseDirectCommand(t *testing.T) {
	directCases := []struct {
		cmd  string
		prog string
		args []string
	}{
		{"go test ./...", "go", []string{"test", "./..."}},
		{`git log -n 10 --format="oneline"`, "git", []string{"log", "-n", "10", "--format=oneline"}},
		{`rg "hello world" src`, "rg", []string{"hello world", "src"}},
		{`python -m pytest -q tests/a.py`, "python", []string{"-m", "pytest", "-q", "tests/a.py"}},
		{`"C:\Program Files\Git\cmd\git.exe" status`, `C:\Program Files\Git\cmd\git.exe`, []string{"status"}},
		{`tool "" arg2`, "tool", []string{"", "arg2"}},
		{`tool "say \"hi\""`, "tool", []string{`say "hi"`}},
	}
	for _, tc := range directCases {
		prog, args, ok := ParseDirectCommand(tc.cmd)
		if !ok {
			t.Errorf("ParseDirectCommand(%q): expected direct ok=true", tc.cmd)
			continue
		}
		if prog != tc.prog || !reflect.DeepEqual(args, tc.args) {
			t.Errorf("ParseDirectCommand(%q) = (%q, %v), want (%q, %v)", tc.cmd, prog, args, tc.prog, tc.args)
		}
	}

	fallbackCases := []string{
		"",
		"   ",
		"echo hello",
		"DIR /b",
		"type main.go",
		"set FOO=1",
		"go test ./... && go vet ./...",
		"git status | findstr modified",
		"go test ./... > out.txt",
		"echo %PATH%",
		"git log --format='%h %s'",
		"FOO=bar go test ./...",
		"~/bin/tool",
		"go test ./...\ngo vet ./...",
		`rg "unclosed quote`,
		"go test ./... & echo done",
		"(go test ./...)",
		"tool arg^1",
	}
	for _, cmd := range fallbackCases {
		if prog, args, ok := ParseDirectCommand(cmd); ok {
			t.Errorf("ParseDirectCommand(%q): expected fallback ok=false, got (%q, %v)", cmd, prog, args)
		}
	}
}

func TestBuildWin32AndBatchCommandLines(t *testing.T) {
	line, err := BuildWin32CommandLine(`C:\Program Files\Go\bin\go.exe`, []string{"test", `a "b"`, `C:\dir\`, `C:\my dir\`})
	if err != nil {
		t.Fatalf("BuildWin32CommandLine failed: %v", err)
	}
	want := `"C:\Program Files\Go\bin\go.exe" test "a \"b\"" C:\dir\ "C:\my dir\\"`
	if line != want {
		t.Fatalf("BuildWin32CommandLine = %q, want %q", line, want)
	}

	batch, err := BuildCmdBatchCommandLine(`C:\Windows\System32\cmd.exe`, `C:\tools\npm.cmd`, []string{"run", "100%PATH%"})
	if err != nil {
		t.Fatalf("BuildCmdBatchCommandLine failed: %v", err)
	}
	if !strings.Contains(batch, ` /d /s /c "`) || !strings.Contains(batch, `%%cd:~,%`) {
		t.Fatalf("unexpected batch command line: %q", batch)
	}

	raw, err := BuildCmdRawCommandLine(`C:\Windows\System32\cmd.exe`, `echo hi && dir`)
	if err != nil {
		t.Fatalf("BuildCmdRawCommandLine failed: %v", err)
	}
	if raw != `C:\Windows\System32\cmd.exe /d /s /c "echo hi && dir"` {
		t.Fatalf("unexpected raw cmd line: %q", raw)
	}
}

func TestInjectPythonUTF8Env(t *testing.T) {
	out := InjectPythonUTF8Env([]string{"PATH=/usr/bin"})
	if !hasKV(out, "PYTHONUTF8=1") || !hasKV(out, "PYTHONIOENCODING=utf-8") {
		t.Fatalf("missing injected Python UTF-8 vars: %v", out)
	}
	custom := InjectPythonUTF8Env([]string{"pythonutf8=0", "PythonIOEncoding=latin-1"})
	if len(custom) != 2 || hasKV(custom, "PYTHONUTF8=1") {
		t.Fatalf("must preserve explicit Python encoding vars: %v", custom)
	}
	if !IsPythonExecutable(`C:\Python312\python.exe`) || !IsPythonExecutable("py") || IsPythonExecutable("pytest.exe") {
		t.Fatal("IsPythonExecutable classification mismatch")
	}
}

func TestBuildWindowsEnvBlockSortedAndDeduped(t *testing.T) {
	block := BuildWindowsEnvBlock([]string{"b=1", "A=old", "a=new", "=C:=C:\\work"})
	decoded := string(utf16.Decode(block))
	parts := strings.Split(strings.TrimRight(decoded, "\x00"), "\x00")
	want := []string{"=C:=C:\\work", "a=new", "b=1"}
	if !reflect.DeepEqual(parts, want) {
		t.Fatalf("BuildWindowsEnvBlock parts = %v, want %v", parts, want)
	}
}

func TestWindowsPathCacheResolveAndShadowInvalidation(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	cwd := t.TempDir()

	// Create tool in dir2 first.
	tool2 := filepath.Join(dir2, "mytool.exe")
	if err := os.WriteFile(tool2, []byte("exe2"), 0644); err != nil {
		t.Fatal(err)
	}

	cache := NewWindowsPathCache()
	env := []string{
		"PATH=" + dir1 + ";" + dir2,
		"PATHEXT=.COM;.EXE;.BAT;.CMD",
	}

	got, err := cache.Resolve("mytool", cwd, env, ';')
	if err != nil || got != tool2 {
		t.Fatalf("Resolve(initial) = (%q, %v), want %q", got, err, tool2)
	}
	// Warm cache hit.
	got2, err := cache.Resolve("mytool", cwd, env, ';')
	if err != nil || got2 != tool2 {
		t.Fatalf("Resolve(cached) = (%q, %v), want %q", got2, err, tool2)
	}

	// Add shadowing binary into earlier PATH dir1 and bump dir1 mtime to guarantee
	// visibility even on filesystems with coarse mtime resolution.
	tool1 := filepath.Join(dir1, "mytool.exe")
	if err := os.WriteFile(tool1, []byte("exe1"), 0644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(dir1, future, future)

	got3, err := cache.Resolve("mytool", cwd, env, ';')
	if err != nil || got3 != tool1 {
		t.Fatalf("Resolve(after shadow) = (%q, %v), want %q", got3, err, tool1)
	}

	// Extensionless .cmd shim resolution.
	shim := filepath.Join(dir1, "npm.cmd")
	if err := os.WriteFile(shim, []byte("@echo off\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gotShim, err := cache.Resolve("npm", cwd, env, ';')
	if err != nil || gotShim != shim {
		t.Fatalf("Resolve(npm.cmd) = (%q, %v), want %q", gotShim, err, shim)
	}
}

func hasKV(env []string, want string) bool {
	for _, kv := range env {
		if kv == want {
			return true
		}
	}
	return false
}
