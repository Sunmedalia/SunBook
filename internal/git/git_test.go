package git

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestGitLifecycle(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "SunBook Test"}, {"config", "user.email", "test@example.invalid"}, {"config", "commit.gpgsign", "false"}} {
		if _, e := Run(ctx, dir, args...); e != nil {
			t.Fatal(e)
		}
	}
	name := "space 中文.txt"
	os.WriteFile(filepath.Join(dir, name), []byte("hello\n"), 0644)
	s, e := ReadStatus(ctx, dir)
	if e != nil || s.Branch == "" || len(s.Files) != 1 || s.Files[0].Path != name {
		t.Fatal(s, e)
	}
	diff, e := Diff(ctx, s.Root, s.Files[0], false)
	if e != nil || !strings.Contains(diff, "+hello") {
		t.Fatal(diff, e)
	}
	if e = Stage(ctx, dir, name); e != nil {
		t.Fatal(e)
	}
	if e = Unstage(ctx, dir, name); e != nil {
		t.Fatal("unborn unstage", e)
	}
	Stage(ctx, dir, name)
	if Commit(ctx, dir, "") == nil {
		t.Fatal("empty message")
	}
	if e = Commit(ctx, dir, "initial"); e != nil {
		t.Fatal(e)
	}
	s, e = ReadStatus(ctx, dir)
	if e != nil || len(s.Files) != 0 {
		t.Fatal(s, e)
	}
	os.WriteFile(filepath.Join(dir, name), []byte("changed\n"), 0644)
	Stage(ctx, dir, name)
	s, _ = ReadStatus(ctx, dir)
	diff, e = Diff(ctx, dir, s.Files[0], true)
	if e != nil || !strings.Contains(diff, "+changed") {
		t.Fatal(diff, e)
	}
	if e = Unstage(ctx, dir, name); e != nil {
		t.Fatal(e)
	}
	if Commit(ctx, dir, "no staged changes") == nil {
		t.Fatal("committed unstaged changes")
	}
	newName := "renamed\n中文.txt"
	if runtime.GOOS == "windows" {
		newName = "renamed 中文.txt"
	}
	if err := os.Rename(filepath.Join(dir, name), filepath.Join(dir, newName)); err != nil {
		t.Fatal(err)
	}
	Run(ctx, dir, "add", "-A")
	s, e = ReadStatus(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, f := range s.Files {
		if f.Path == newName {
			found = true
		}
	}
	if !found {
		t.Fatal("NUL parsing lost special path", s.Files)
	}
}

// Changing any single field, or nil versus empty files, must make Equal
// disagree, exactly as reflect.DeepEqual does.
func TestEqualCoversEveryField(t *testing.T) {
	check := func(base any, equal func(a, b any) bool) {
		t.Helper()
		v := reflect.ValueOf(base)
		if !equal(base, base) {
			t.Fatal("value differs from itself")
		}
		for i := range v.NumField() {
			changed := reflect.New(v.Type()).Elem()
			changed.Set(v)
			f := changed.Field(i)
			switch f.Kind() {
			case reflect.String:
				f.SetString(f.String() + "x")
			case reflect.Int:
				f.SetInt(f.Int() + 1)
			case reflect.Bool:
				f.SetBool(!f.Bool())
			case reflect.Slice:
				f.Set(reflect.MakeSlice(f.Type(), 0, 0)) // nil versus empty
			default:
				t.Fatal("unhandled field kind", v.Type().Field(i).Name)
			}
			if equal(base, changed.Interface()) || reflect.DeepEqual(base, changed.Interface()) {
				t.Fatal("Equal ignores field", v.Type().Field(i).Name)
			}
		}
	}
	check(Status{}, func(a, b any) bool { return a.(Status).Equal(b.(Status)) })
	check(Revision{}, func(a, b any) bool { return a.(Revision).Equal(b.(Revision)) })
	files := []File{{Path: "a", Index: "M"}}
	if !(Status{Files: files}).Equal(Status{Files: []File{{Path: "a", Index: "M"}}}) || (Status{Files: files}).Equal(Status{Files: []File{{Path: "a", Index: "A"}}}) {
		t.Fatal("file list comparison")
	}
}

// The cached work tree root must follow repositories created, nested or
// removed after the first status read.
func TestReadStatusFollowsRepositoryChanges(t *testing.T) {
	ctx := context.Background()
	outer := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(outer); err == nil {
		outer = resolved
	}
	inner := filepath.Join(outer, "ws", "deep")
	if err := os.MkdirAll(inner, 0755); err != nil {
		t.Fatal(err)
	}
	same := func(a, b string) bool { return filepath.Clean(filepath.FromSlash(a)) == filepath.Clean(b) }
	if _, err := ReadStatus(ctx, inner); err == nil {
		t.Skip("temporary directory is inside a Git repository")
	}
	if _, err := Run(ctx, outer, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second read is served from the cache
		if s, err := ReadStatus(ctx, inner); err != nil || !same(s.Root, outer) {
			t.Fatal("outer repository", s.Root, err)
		}
	}
	ws := filepath.Join(outer, "ws")
	if _, err := Run(ctx, ws, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if s, err := ReadStatus(ctx, inner); err != nil || !same(s.Root, ws) {
		t.Fatal("nested repository not noticed", s.Root, err)
	}
	if err := os.RemoveAll(filepath.Join(ws, ".git")); err != nil {
		t.Fatal(err)
	}
	if s, err := ReadStatus(ctx, inner); err != nil || !same(s.Root, outer) {
		t.Fatal("removed repository still used", s.Root, err)
	}
	if err := os.RemoveAll(filepath.Join(outer, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadStatus(ctx, inner); err == nil {
		t.Fatal("status succeeded outside any repository")
	}
}

func TestSlowRepoStatusPreservesPerFileUntrackedEntriesAndAvoidsFlapping(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := Run(ctx, dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "new"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one.txt", "two.txt"} {
		if err := os.WriteFile(filepath.Join(dir, "new", name), []byte("content\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	initial, err := ReadStatus(ctx, dir)
	if err != nil || len(initial.Files) != 2 {
		t.Fatalf("initial=%+v err=%v", initial.Files, err)
	}

	// Marking the repo slow must NOT collapse untracked directories into "new/"
	// or break per-file Compare/Diff.
	markRepoSpeed(initial.Root, slowStatusThreshold)
	if !IsSlowRepo(initial.Root) {
		t.Fatal("expected IsSlowRepo true after slow status")
	}
	slow, err := ReadStatus(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(slow.Files) != 2 {
		t.Fatalf("per-file status rows collapsed on slow repo: %+v", slow.Files)
	}
	for _, f := range slow.Files {
		if strings.HasSuffix(f.Path, "/") {
			t.Fatalf("unexpected directory entry in ReadStatus: %q", f.Path)
		}
		if _, err := Compare(ctx, slow.Root, f, false); err != nil {
			t.Fatalf("visible status entry %q cannot be diffed: %v", f.Path, err)
		}
	}

	// Non-full fast timings must never clear slow status, and full recovery
	// requires consecutive fast runs to prevent flapping.
	markRepoSpeed(initial.Root, slowStatusThreshold)
	recordRepoSpeed(initial.Root, time.Millisecond, false)
	recordRepoSpeed(initial.Root, time.Millisecond, false)
	if !IsSlowRepo(initial.Root) {
		t.Fatal("non-full fast timings cleared slow repo state")
	}
	recordRepoSpeed(initial.Root, time.Millisecond, true)
	if !IsSlowRepo(initial.Root) {
		t.Fatal("single fast full run cleared slow repo state too eagerly")
	}
	recordRepoSpeed(initial.Root, time.Millisecond, true)
	if IsSlowRepo(initial.Root) {
		t.Fatal("expected consecutive fast full runs to recover slow repo state")
	}
}
