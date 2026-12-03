package sshclient

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/remote/server"
	"sunbook/internal/search"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

func TestRemoteBackendEndToEndWithRealServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	sockDir, err := os.MkdirTemp("", "sb-srv-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")
	tokPath := filepath.Join(sockDir, "s.token")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		TokenFile:    tokPath,
		Version:      "0.4.0",
		BuildID:      "0.4.0-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Verify server.Ping works.
	if err := server.Ping(sockPath); err != nil {
		t.Fatalf("server.Ping failed: %v", err)
	}

	// Wrong token must fail auth.hello.
	badConn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewRemoteBackendFromConn(ctx, badConn, "bad-token", "0.4.0-test", workspace.Target{Host: "testhost"}); err == nil {
		t.Fatal("expected auth error with wrong token")
	}
	_ = badConn.Close()

	// Valid connection.
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, conn, srv.Token(), "0.4.0-test", workspace.Target{Host: "testhost", DisplayHost: "testhost"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	if !rb.Target().IsRemote || rb.Target().ServerVersion != "0.4.0" || rb.Target().ServerPID <= 0 {
		t.Fatalf("unexpected remote target metadata: %+v", rb.Target())
	}

	// Prepare temp workspace directory with files & git repo.
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	helloPath := filepath.Join(root, "hello.txt")
	if err := os.WriteFile(helloPath, []byte("hello remote world\nsecond line\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Open, edit, save, and conflict detection via Remote FileStore.
	doc, err := editor.OpenWith(rb.FileStore(), helloPath)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Buffer.String() != "hello remote world\nsecond line\n" {
		t.Fatalf("unexpected open content: %q", doc.Buffer.String())
	}
	doc.Buffer.Apply([]text.Edit{{Start: 0, End: 5, Text: "HELLO"}}, nil, nil)
	if err := doc.Save(false); err != nil {
		t.Fatalf("remote save failed: %v", err)
	}
	onDisk, _ := os.ReadFile(helloPath)
	if string(onDisk) != "HELLO remote world\nsecond line\n" {
		t.Fatalf("remote disk mismatch: %q", string(onDisk))
	}

	// External disk change must trigger ErrConflict on next save.
	if err := os.WriteFile(helloPath, []byte("external change\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := doc.Save(false); !errors.Is(err, editor.ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}

	// 2. BatchInspectDisk detects external change.
	insp, err := rb.BatchInspectDisk(ctx, []workspace.DiskInspectRequest{{Path: helloPath, Previous: doc.DiskState(), Full: true}})
	if err != nil || len(insp) != 1 || insp[0].Error != "" {
		t.Fatalf("BatchInspectDisk failed: %v %+v", err, insp)
	}
	if doc.MatchesDisk(insp[0].State) {
		t.Fatal("expected BatchInspectDisk to report hash change")
	}

	// 3. FS operations: CreateFile, MkdirAll, ReadTree, Copy, Rename, Remove, CountEntries.
	subDir := filepath.Join(root, "sub")
	if err := rb.MkdirAll(ctx, subDir, 0755); err != nil {
		t.Fatal(err)
	}
	created := filepath.Join(subDir, "new.txt")
	if err := rb.CreateFile(ctx, created); err != nil {
		t.Fatal(err)
	}
	if err := rb.CreateFile(ctx, created); !os.IsExist(err) {
		t.Fatalf("expected os.IsExist error on duplicate CreateFile, got %v", err)
	}
	entries, truncated, err := rb.ReadTree(ctx, root, map[string]bool{root: true, subDir: true}, 100)
	if err != nil || truncated || len(entries) < 3 {
		t.Fatalf("ReadTree unexpected: len=%d trunc=%v err=%v", len(entries), truncated, err)
	}
	copied := filepath.Join(subDir, "copied.txt")
	if err := rb.Copy(ctx, helloPath, copied, nil); err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(subDir, "renamed.txt")
	info, err := rb.Lstat(ctx, copied)
	if err != nil {
		t.Fatal(err)
	}
	if err := rb.Rename(ctx, copied, renamed, &info); err != nil {
		t.Fatal(err)
	}
	cnt, capped, err := rb.CountEntries(ctx, subDir, 100)
	if err != nil || capped || cnt != 2 {
		t.Fatalf("CountEntries = %d, %v, %v; want 2", cnt, capped, err)
	}

	// 4. Search & Replace over RPC.
	hits, _, err := rb.Search(ctx, root, "external", search.Options{Regex: false}, nil)
	if err != nil || len(hits) < 2 {
		t.Fatalf("Search unexpected: hits=%+v err=%v", hits, err)
	}
	plan, err := rb.BuildReplacePlan(ctx, root, "external", "REPLACED", search.Options{Regex: false}, nil)
	if err != nil || len(plan) < 2 {
		t.Fatalf("BuildReplacePlan unexpected: len=%d err=%v", len(plan), err)
	}
	outcomes, err := rb.BatchReplaceWrite(ctx, []workspace.ReplaceWriteFile{{
		Path:    plan[0].Path,
		Hash:    plan[0].Hash,
		Content: []byte(plan[0].NewContent),
		Mode:    os.FileMode(plan[0].Mode),
	}})
	if err != nil || len(outcomes) != 1 || outcomes[0].Status != "applied" {
		t.Fatalf("BatchReplaceWrite unexpected: %+v err=%v", outcomes, err)
	}

	// 5. Git over RPC (if git is installed).
	if _, err := exec.LookPath("git"); err == nil {
		runGit := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %s (%v)", args, string(out), err)
			}
		}
		runGit("init")
		runGit("config", "user.email", "test@example.com")
		runGit("config", "user.name", "Test")
		st, err := rb.GitReadStatus(ctx, root)
		if err != nil || st.Root == "" || len(st.Files) == 0 {
			t.Fatalf("GitReadStatus unexpected: %+v err=%v", st, err)
		}
		if err := rb.GitStageAll(ctx, st.Root); err != nil {
			t.Fatal(err)
		}
		if err := rb.GitCommit(ctx, st.Root, "initial commit"); err != nil {
			t.Fatal(err)
		}
		logEntries, err := rb.GitLog(ctx, st.Root, "")
		if err != nil || len(logEntries) != 1 || logEntries[0].Subject != "initial commit" {
			t.Fatalf("GitLog unexpected: %+v err=%v", logEntries, err)
		}
	}

	// 6. Remote PTY terminal over mux stream.
	var ptyOut bytes.Buffer
	gotMarker := make(chan struct{}, 1)
	sess, err := rb.StartTerminal(ctx, "/bin/sh", root, 80, 24, func(data []byte) {
		ptyOut.Write(data)
		if strings.Contains(ptyOut.String(), "SUNBOOK_REMOTE_PTY_OK") {
			select {
			case gotMarker <- struct{}{}:
			default:
			}
		}
	}, func(error) {})
	if err != nil {
		t.Fatalf("StartTerminal failed: %v", err)
	}
	if err := sess.SendInput("echo SUNBOOK_REMOTE_PTY_OK", terminal.InputOptions{Submit: true}); err != nil {
		t.Fatalf("PTY SendInput failed: %v", err)
	}
	select {
	case <-gotMarker:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for remote PTY output, got %q", ptyOut.String())
	}
	if err := sess.Resize(100, 30); err != nil {
		t.Fatalf("PTY resize failed: %v", err)
	}
	sess.Close()

	// 7. Doctor over RPC.
	docOut, err := rb.Doctor(ctx, config.Default())
	if err != nil || !strings.Contains(docOut, "Remote SunBook Server") {
		t.Fatalf("Doctor unexpected: %q err=%v", docOut, err)
	}
}
