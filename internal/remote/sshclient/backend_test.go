//go:build unix

package sshclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/remote/server"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/search"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
	"sunbook/internal/toolmgr"
	"sunbook/internal/toolpath"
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

type fakeLSPStdio struct {
	io.Reader
	io.Writer
}

func (fakeLSPStdio) Close() error { return nil }

// TestFakeLSPHelper acts as a minimal stdio LSP server subprocess when
// SUNBOOK_TEST_REMOTE_LSP=1 is set.
func TestFakeLSPHelper(t *testing.T) {
	if os.Getenv("SUNBOOK_TEST_REMOTE_LSP") != "1" {
		return
	}
	stream := jsonrpc2.NewBufferedStream(fakeLSPStdio{os.Stdin, os.Stdout}, jsonrpc2.VSCodeObjectCodec{})
	handler := jsonrpc2.HandlerWithError(func(ctx context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			return map[string]any{
				"capabilities": map[string]any{
					"completionProvider": map[string]any{},
					"textDocumentSync":   1,
				},
			}, nil
		case "textDocument/completion":
			return []lsp.Completion{{Label: "RemoteAlive"}}, nil
		case "shutdown":
			return nil, nil
		case "exit":
			os.Exit(0)
		}
		return nil, nil
	})
	conn := jsonrpc2.NewConn(context.Background(), stream, handler)
	<-conn.DisconnectNotify()
	os.Exit(0)
}

func TestRemoteTerminalAndLSPRPCsScopedToCreatingTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	sockDir, err := os.MkdirTemp("/tmp", "sb-scope-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.4.0",
		BuildID:      "0.4.0-scope-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	dial := func() net.Conn {
		t.Helper()
		c, err := net.Dial("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	rb, err := NewRemoteBackendFromConn(ctx, dial(), srv.Token(), "0.4.0-scope-test", workspace.Target{Host: "testhost", DisplayHost: "testhost"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	root := t.TempDir()
	testFile := filepath.Join(root, "main.go")
	if err := os.WriteFile(testFile, []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Build a small wrapper script that launches this test binary as the fake LSP helper.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	lspWrapper := filepath.Join(root, "fake-lsp.sh")
	lspScript := "#!/bin/sh\nexport SUNBOOK_TEST_REMOTE_LSP=1\nexec " + shellQuote(exe) + " -test.run=^TestFakeLSPHelper$\n"
	if err := os.WriteFile(lspWrapper, []byte(lspScript), 0755); err != nil {
		t.Fatal(err)
	}
	lspCfg := config.Server{Command: lspWrapper}

	// 1. Open PTY #1 and LSP #1 on transport 1.
	var mu1 sync.Mutex
	var out1 bytes.Buffer
	got1 := make(chan struct{}, 1)
	exit1 := make(chan struct{}, 1)
	term1, err := rb.StartTerminal(ctx, "/bin/sh", root, 80, 24, func(data []byte) {
		mu1.Lock()
		out1.Write(data)
		ok := strings.Contains(out1.String(), "TERM1_READY")
		mu1.Unlock()
		if ok {
			select {
			case got1 <- struct{}{}:
			default:
			}
		}
	}, func(error) {
		select {
		case exit1 <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatalf("StartTerminal #1 failed: %v", err)
	}
	if err := term1.SendInput("echo TERM1_READY", terminal.InputOptions{Submit: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got1:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for term1 output")
	}

	lsp1, err := rb.StartLSP(ctx, root, lspCfg, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartLSP #1 failed: %v", err)
	}

	// 2. Simulate reconnect by installing a fresh authenticated transport on rb.
	// The server creates a new clientSession whose PTY and LSP IDs start at 1 again.
	if err := rb.attachTransport(ctx, dial(), nil, srv.Token(), "0.4.0-scope-test", nil); err != nil {
		t.Fatalf("attachTransport replacement failed: %v", err)
	}
	select {
	case <-exit1:
	case <-time.After(5 * time.Second):
		t.Fatal("expected stale term1 to observe exit when transport 1 was retired")
	}

	// 3. Open PTY #2 and LSP #2 on transport 2 (both receive session-local ID 1).
	var mu2 sync.Mutex
	var out2 bytes.Buffer
	got2Before := make(chan struct{}, 1)
	got2After := make(chan struct{}, 1)
	exit2 := make(chan struct{}, 1)
	term2, err := rb.StartTerminal(ctx, "/bin/sh", root, 80, 24, func(data []byte) {
		mu2.Lock()
		out2.Write(data)
		s := out2.String()
		mu2.Unlock()
		if strings.Contains(s, "TERM2_BEFORE") {
			select {
			case got2Before <- struct{}{}:
			default:
			}
		}
		if strings.Contains(s, "TERM2_AFTER_STALE_CLOSE") {
			select {
			case got2After <- struct{}{}:
			default:
			}
		}
	}, func(error) {
		select {
		case exit2 <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatalf("StartTerminal #2 failed: %v", err)
	}
	defer term2.Close()

	if err := term2.SendInput("echo TERM2_BEFORE", terminal.InputOptions{Submit: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got2Before:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for term2 initial output")
	}

	lsp2, err := rb.StartLSP(ctx, root, lspCfg, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartLSP #2 failed: %v", err)
	}
	defer lsp2.Close()

	// 4. Close (and resize) the stale handles from transport 1. Neither may affect
	// transport 2's active PTY or LSP that happen to share session-local ID 1.
	_ = term1.Resize(40, 10)
	term1.Close()
	lsp1.Close()

	// Give any erroneously forwarded close RPC time to take effect if regression existed.
	select {
	case <-exit2:
		t.Fatal("closing stale term1 killed active term2 on replacement transport")
	case <-time.After(200 * time.Millisecond):
	}

	if err := term2.Resize(100, 30); err != nil {
		t.Fatalf("term2 Resize failed after closing stale term1: %v", err)
	}
	if err := term2.SendInput("echo TERM2_AFTER_STALE_CLOSE", terminal.InputOptions{Submit: true}); err != nil {
		t.Fatalf("term2 SendInput failed after closing stale term1: %v", err)
	}
	select {
	case <-got2After:
	case <-exit2:
		t.Fatal("term2 exited unexpectedly after closing stale term1")
	case <-time.After(5 * time.Second):
		mu2.Lock()
		got := out2.String()
		mu2.Unlock()
		t.Fatalf("timed out waiting for term2 output after closing stale term1; got %q", got)
	}

	// Verify lsp2 is still responsive (and its Done channel hasn't closed) after closing stale lsp1.
	select {
	case <-lsp2.Done():
		t.Fatal("closing stale lsp1 killed active lsp2 on replacement transport")
	default:
	}
	lspResCh := make(chan []lsp.Completion, 1)
	lspErrCh := make(chan error, 1)
	lsp2.Request(ctx, "textDocument/completion", map[string]any{
		"textDocument": map[string]any{"uri": "file://" + testFile},
	}, func(raw json.RawMessage, err error) {
		if err != nil {
			lspErrCh <- err
			return
		}
		var items []lsp.Completion
		if uerr := json.Unmarshal(raw, &items); uerr != nil {
			lspErrCh <- uerr
			return
		}
		lspResCh <- items
	})
	select {
	case err := <-lspErrCh:
		t.Fatalf("lsp2 completion request failed after closing stale lsp1: %v", err)
	case items := <-lspResCh:
		if len(items) != 1 || items[0].Label != "RemoteAlive" {
			t.Fatalf("unexpected lsp2 completion items: %+v", items)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for lsp2 completion response after closing stale lsp1")
	}
}

func TestRemoteSearchUnblocksOnTransportReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	startMockSearchServer := func(sendDone bool, matchFile string) (net.Conn, func()) {
		t.Helper()
		clientConn, serverConn := net.Pipe()
		srvMux := mux.NewServer(serverConn)
		handler := jsonrpc2.HandlerWithError(func(hctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
			switch req.Method {
			case protocol.MethodAuthHello:
				return protocol.AuthHelloResult{
					ProtocolVersion: protocol.ProtocolVersion,
					ServerVersion:   "0.4.0",
					ServerBuildID:   "0.4.0-search-test",
					OS:              "linux",
					Arch:            "amd64",
					Home:            "/remote",
					PID:             42,
				}, nil
			case protocol.MethodSearchStart:
				var p protocol.SearchStartParams
				if req.Params != nil {
					_ = json.Unmarshal(*req.Params, &p)
				}
				hit := search.Hit{Path: matchFile, Line: 1, Column: 1, Text: "needle"}
				go func() {
					_ = conn.Notify(hctx, protocol.NotifySearchBatch, protocol.SearchBatchNotification{
						SearchID: p.SearchID,
						Hits:     []search.Hit{hit},
					})
					if sendDone {
						_ = conn.Notify(hctx, protocol.NotifySearchDone, protocol.SearchDoneNotification{
							SearchID: p.SearchID,
							Hits:     []search.Hit{hit},
						})
					}
				}()
				return protocol.BoolResult{Value: true}, nil
			}
			return nil, nil
		})
		rpcStream := jsonrpc2.NewBufferedStream(srvMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{})
		_ = jsonrpc2.NewConn(context.Background(), rpcStream, jsonrpc2.AsyncHandler(handler))
		cleanup := func() {
			_ = srvMux.Close()
		}
		return clientConn, cleanup
	}

	// Transport 1 sends a first search batch and intentionally stays open without search.done.
	c1, cleanup1 := startMockSearchServer(false, "/remote/first.txt")
	defer cleanup1()

	rb, err := NewRemoteBackendFromConn(ctx, c1, "tok", "0.4.0-search-test", workspace.Target{Host: "testhost", DisplayHost: "testhost"})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	gotBatch := make(chan struct{}, 1)
	searchDone := make(chan error, 1)
	go func() {
		// Use context.Background() (no deadline), matching the UI caller.
		_, _, err := rb.Search(context.Background(), "/remote", "needle", search.Options{}, func(hits []search.Hit) {
			if len(hits) > 0 {
				select {
				case gotBatch <- struct{}{}:
				default:
				}
			}
		})
		searchDone <- err
	}()

	select {
	case <-gotBatch:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first search batch")
	}

	// Replace the transport via attachTransport (simulating a healthy manual reconnect
	// where r.muxSess is swapped before retiring the old mux, so onTransportLost is skipped).
	c2, cleanup2 := startMockSearchServer(true, "/remote/second.txt")
	defer cleanup2()
	if err := rb.attachTransport(ctx, c2, nil, "tok", "0.4.0-search-test", nil); err != nil {
		t.Fatalf("attachTransport replacement failed: %v", err)
	}

	select {
	case err := <-searchDone:
		if !errors.Is(err, ErrRemoteDisconnected) {
			t.Fatalf("expected ErrRemoteDisconnected after transport reconnect, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight Search remained pending after creating transport was replaced and closed")
	}

	// Verify a fresh search on the replacement transport completes normally.
	hits, _, err := rb.Search(ctx, "/remote", "needle", search.Options{}, nil)
	if err != nil {
		t.Fatalf("Search on replacement transport failed: %v", err)
	}
	if len(hits) != 1 || hits[0].Path != "/remote/second.txt" {
		t.Fatalf("unexpected replacement search hits: %+v", hits)
	}
}

// delayLSPOpenReplyConn wraps a raw transport connection between a RemoteBackend
// client and a real remote Server, delaying the first server->client mux FrameData
// on Stream 0 that carries a JSON-RPC lsp.open result until releaseCh is closed.
// All other frames (including FrameClose, lsp.close, and subsequent lsp.open calls)
// pass straight through untouched.
type delayLSPOpenReplyConn struct {
	net.Conn
	releaseCh  <-chan struct{}
	delayedCh  chan struct{}
	readBuf    bytes.Buffer
	delayOnce  sync.Once
	pendingFrm []byte
}

func (d *delayLSPOpenReplyConn) Read(p []byte) (int, error) {
	if d.readBuf.Len() > 0 {
		return d.readBuf.Read(p)
	}
	if len(d.pendingFrm) > 0 {
		select {
		case <-d.releaseCh:
			d.readBuf.Write(d.pendingFrm)
			d.pendingFrm = nil
			return d.readBuf.Read(p)
		default:
		}
	}
	for {
		var hdr [10]byte
		if _, err := io.ReadFull(d.Conn, hdr[:]); err != nil {
			return 0, err
		}
		typ := hdr[0]
		streamID := uint32(hdr[2])<<24 | uint32(hdr[3])<<16 | uint32(hdr[4])<<8 | uint32(hdr[5])
		n := uint32(hdr[6])<<24 | uint32(hdr[7])<<16 | uint32(hdr[8])<<8 | uint32(hdr[9])
		payload := make([]byte, n)
		if n > 0 {
			if _, err := io.ReadFull(d.Conn, payload); err != nil {
				return 0, err
			}
		}
		full := append(append([]byte(nil), hdr[:]...), payload...)
		shouldHold := false
		if typ == mux.FrameData && streamID == 0 && bytes.Contains(payload, []byte(`"result":{"id":`)) {
			d.delayOnce.Do(func() {
				shouldHold = true
				d.pendingFrm = full
				if d.delayedCh != nil {
					close(d.delayedCh)
				}
			})
		}
		if shouldHold {
			continue
		}
		d.readBuf.Write(full)
		return d.readBuf.Read(p)
	}
}

func TestRemoteStartLSPCancelBeforeOpenReplyAndHotReconfigure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	sockDir, err := os.MkdirTemp("", "sb-lsp-cancel-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")
	tokPath := filepath.Join(sockDir, "s.token")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		TokenFile:    tokPath,
		Version:      "0.5.3",
		BuildID:      "0.5.3-cancel-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	rawConn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	releaseReply := make(chan struct{})
	defer close(releaseReply)
	delayedReply := make(chan struct{})
	wrappedConn := &delayLSPOpenReplyConn{
		Conn:      rawConn,
		releaseCh: releaseReply,
		delayedCh: delayedReply,
	}

	rb, err := NewRemoteBackendFromConn(ctx, wrappedConn, srv.Token(), "0.5.3-cancel-test", workspace.Target{Host: "devbox"})
	if err != nil {
		t.Fatalf("NewRemoteBackendFromConn failed: %v", err)
	}
	defer rb.Close()

	root := t.TempDir()
	pidFile := filepath.Join(root, "old-lsp.pid")
	overlapFile := filepath.Join(root, "overlap.err")

	// StartLSP #1 launches a real remote process that ignores stdin EOF and writes its PID.
	// Its lsp.open reply frame is held by delayLSPOpenReplyConn.
	start1Ctx, start1Cancel := context.WithCancel(ctx)
	start1ErrCh := make(chan error, 1)
	go func() {
		_, startErr := rb.StartLSP(start1Ctx, root, config.Server{
			Command: "/bin/sh",
			Args:    []string{"-c", `echo $$ > "$1"; exec sleep 30`, "_", pidFile},
		}, func(lsp.Diagnostics) {}, func(string) {})
		start1ErrCh <- startErr
	}()

	var oldPID int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				oldPID = pid
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if oldPID == 0 {
		t.Fatal("timed out waiting for remote LSP #1 pid")
	}
	select {
	case <-delayedReply:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server lsp.open reply to be intercepted")
	}

	// Simulate disabling or hot-reconfiguring the plugin BEFORE lsp.open reply arrives.
	start1Cancel()
	if err := <-start1ErrCh; err == nil {
		t.Fatal("expected StartLSP #1 to return cancellation error")
	}

	// By the time StartLSP #1 returns, remote process #1 must ALREADY be dead and reaped.
	if err := syscall.Kill(oldPID, 0); err == nil {
		_ = syscall.Kill(-oldPID, syscall.SIGKILL)
		_ = syscall.Kill(oldPID, syscall.SIGKILL)
		t.Fatalf("remote LSP #1 (pid=%d) was still alive after StartLSP returned", oldPID)
	}

	// Immediately launch replacement StartLSP #2 (simulating hot reconfigure).
	// It verifies oldPID is no longer alive (no cache overlap) before handing off
	// to the in-binary fake LSP server.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script2 := filepath.Join(root, "fake-lsp2.sh")
	scriptBody := "#!/bin/sh\nif kill -0 \"$(cat \"$1\")\" 2>/dev/null; then\n  echo OVERLAP > \"$2\"\nfi\nexport SUNBOOK_TEST_REMOTE_LSP=1\nexec " + shellQuote(exe) + " -test.run=^TestFakeLSPHelper$\n"
	if err := os.WriteFile(script2, []byte(scriptBody), 0755); err != nil {
		t.Fatal(err)
	}

	client2, err := rb.StartLSP(ctx, root, config.Server{
		Command: script2,
		Args:    []string{pidFile, overlapFile},
	}, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("replacement StartLSP #2 failed: %v", err)
	}
	client2.Close()

	if _, err := os.Stat(overlapFile); !os.IsNotExist(err) {
		t.Fatal("replacement LSP #2 observed old remote LSP #1 still running (cache overlap)")
	}
}

func TestRemoteSystemMetricsLookPathLSPStderrAndNetworkProxy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	sockDir, err := os.MkdirTemp("/tmp", "sb-phase-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.5",
		BuildID:      "0.5.5-phase-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, conn, srv.Token(), "0.5.5-phase-test", workspace.Target{
		IsRemote:    true,
		User:        "dev",
		Host:        "gpu-host",
		DisplayHost: "dev@gpu-host",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	// 1. sys.metrics RPC returns remote host metrics and rejects relative paths.
	snap, err := rb.SystemMetrics(ctx, []string{"/"})
	if err != nil {
		t.Fatalf("SystemMetrics failed: %v", err)
	}
	if !snap.Remote || snap.Target != "dev@gpu-host" || snap.CPU.LogicalCores < 1 || snap.Memory.TotalBytes == 0 || len(snap.Disks) != 1 {
		t.Fatalf("unexpected remote metrics snapshot: %+v", snap)
	}
	if _, err := rb.SystemMetrics(ctx, []string{"relative/path"}); err == nil {
		t.Fatal("expected relative disk path rejection")
	}

	// 2. host.lookPath RPC resolves existing commands and rejects missing ones.
	shPath, err := rb.LookPath(ctx, "sh")
	if err != nil || shPath == "" {
		t.Fatalf("LookPath(sh) = (%q, %v)", shPath, err)
	}
	if _, err := rb.LookPath(ctx, "nonexistent-sunbook-binary-xyz"); err == nil {
		t.Fatal("expected LookPath error for missing binary")
	}

	// 3. Remote LSP stderr streaming: startup failure captures remote stderr line in error.
	root := t.TempDir()
	_, err = rb.StartLSP(ctx, root, config.Server{
		Command: "/bin/sh",
		Args:    []string{"-c", `echo "remote lsp startup boom" >&2; exit 1`},
	}, func(lsp.Diagnostics) {}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "remote lsp startup boom") {
		t.Fatalf("expected remote startup stderr in StartLSP error, got: %v", err)
	}

	// 4. Remote LSP stderr streaming: running LSP streams stderr into client.RecentStderr().
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	lspScript := filepath.Join(root, "stderr-lsp.sh")
	body := "#!/bin/sh\necho \"live remote lsp stderr marker\" >&2\nexport SUNBOOK_TEST_REMOTE_LSP=1\nexec " + shellQuote(exe) + " -test.run=^TestFakeLSPHelper$\n"
	if err := os.WriteFile(lspScript, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
	client, err := rb.StartLSP(ctx, root, config.Server{Command: lspScript}, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartLSP(stderr-lsp) failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(client.RecentStderr(), "live remote lsp stderr marker") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(client.RecentStderr(), "live remote lsp stderr marker") {
		t.Fatalf("missing streamed remote LSP stderr, got %q", client.RecentStderr())
	}
	client.Close()

	// 5. RemoteProxyURL: HTTP proxy, HTTPS CONNECT tunnel, and 407 auth rejection.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello-via-ssh-http"))
	}))
	defer httpSrv.Close()

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello-via-ssh-connect"))
	}))
	defer tlsSrv.Close()

	proxyURLStr, err := rb.RemoteProxyURL(ctx)
	if err != nil {
		t.Fatalf("RemoteProxyURL failed: %v", err)
	}
	proxyURL, err := url.Parse(proxyURLStr)
	if err != nil {
		t.Fatal(err)
	}

	// Authenticated plain HTTP request through SSH proxy.
	httpClient := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	resp, err := httpClient.Get(httpSrv.URL)
	if err != nil {
		t.Fatalf("proxied HTTP GET failed: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "hello-via-ssh-http" {
		t.Fatalf("proxied HTTP response = (%d, %q)", resp.StatusCode, string(b))
	}

	// Authenticated HTTPS CONNECT tunnel through SSH proxy.
	tlsTransport := tlsSrv.Client().Transport.(*http.Transport).Clone()
	tlsTransport.Proxy = http.ProxyURL(proxyURL)
	tlsClient := &http.Client{Transport: tlsTransport, Timeout: 5 * time.Second}
	respTLS, err := tlsClient.Get(tlsSrv.URL)
	if err != nil {
		t.Fatalf("proxied HTTPS GET failed: %v", err)
	}
	bTLS, _ := io.ReadAll(respTLS.Body)
	respTLS.Body.Close()
	if respTLS.StatusCode != 200 || string(bTLS) != "hello-via-ssh-connect" {
		t.Fatalf("proxied HTTPS response = (%d, %q)", respTLS.StatusCode, string(bTLS))
	}

	// Unauthenticated request to the proxy must be rejected with 407.
	unauthProxy := &url.URL{Scheme: "http", Host: proxyURL.Host}
	unauthClient := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(unauthProxy)},
		Timeout:   5 * time.Second,
	}
	resp407, err := unauthClient.Get(httpSrv.URL)
	if err != nil {
		t.Fatalf("unauthenticated proxy request error: %v", err)
	}
	resp407.Body.Close()
	if resp407.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("expected 407 for unauthenticated proxy request, got %d", resp407.StatusCode)
	}
}

func TestRemoteLSPStderrOrderedChunksAndConnIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	sockDir, err := os.MkdirTemp("/tmp", "sb-stderr-order-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.5",
		BuildID:      "0.5.5-stderr-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, conn, srv.Token(), "0.5.5-stderr-test", workspace.Target{
		IsRemote:    true,
		Host:        "stderr-box",
		DisplayHost: "stderr-box",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	// 1. Multi-chunk ordered delivery: 40 numbered lines emitted by remote LSP must arrive in strict order.
	root := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	lspScript := filepath.Join(root, "ordered-stderr-lsp.sh")
	scriptBody := "#!/bin/sh\ni=0\nwhile [ $i -lt 40 ]; do\n  printf 'chunk-%02d\\n' \"$i\" >&2\n  i=$((i+1))\ndone\nexport SUNBOOK_TEST_REMOTE_LSP=1\nexec " + shellQuote(exe) + " -test.run=^TestFakeLSPHelper$\n"
	if err := os.WriteFile(lspScript, []byte(scriptBody), 0755); err != nil {
		t.Fatal(err)
	}
	client, err := rb.StartLSP(ctx, root, config.Server{Command: lspScript}, func(lsp.Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartLSP failed: %v", err)
	}
	var expected strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&expected, "chunk-%02d\n", i)
	}
	want := expected.String()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(client.RecentStderr(), "chunk-39\n") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	got := client.RecentStderr()
	if got != want {
		t.Fatalf("multi-chunk LSP stderr out of order or truncated:\ngot:\n%s\nwant:\n%s", got, want)
	}
	client.Close()

	// 2. Connection scoping: stale lsp.stderr notifications on an old *jsonrpc2.Conn
	// reusing the same StreamID must NOT write into a new connection's TailBuffer.
	oldConn := &jsonrpc2.Conn{}
	newConn := &jsonrpc2.Conn{}
	oldBuf := lsp.NewTailBuffer(1024)
	newBuf := lsp.NewTailBuffer(1024)
	const sharedStreamID uint32 = 3

	rb.lspStderrMu.Lock()
	rb.lspStderr[lspStderrKey{conn: oldConn, streamID: sharedStreamID}] = oldBuf
	rb.lspStderr[lspStderrKey{conn: newConn, streamID: sharedStreamID}] = newBuf
	rb.lspStderrMu.Unlock()

	h := clientRPCHandler{rb: rb}
	sendNote := func(c *jsonrpc2.Conn, data string) {
		raw, _ := json.Marshal(protocol.LSPStderrNotification{StreamID: sharedStreamID, Data: data})
		msg := json.RawMessage(raw)
		h.Handle(ctx, c, &jsonrpc2.Request{Method: protocol.NotifyLSPStderr, Params: &msg})
	}
	sendNote(oldConn, "stale-old-conn-chunk\n")
	sendNote(newConn, "new-conn-part-1\n")
	sendNote(newConn, "new-conn-part-2\n")
	sendNote(oldConn, "stale-old-conn-chunk-2\n")

	if gotNew := newBuf.String(); gotNew != "new-conn-part-1\nnew-conn-part-2\n" {
		t.Fatalf("new connection TailBuffer contaminated or out of order: %q", gotNew)
	}
	if gotOld := oldBuf.String(); gotOld != "stale-old-conn-chunk\nstale-old-conn-chunk-2\n" {
		t.Fatalf("old connection TailBuffer unexpected: %q", gotOld)
	}
}

func TestRemoteLayeredResolveToolAndManagedCatalogRPCs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dir, err := os.MkdirTemp("", "sb-tools-rpc-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sockPath := filepath.Join(dir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Token:        "tools-rpc-tok",
		Version:      "0.5.6",
		BuildID:      "0.5.6-tools-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := NewRemoteBackendFromConn(ctx, conn, srv.Token(), "0.5.6-tools-test", workspace.Target{
		IsRemote:    true,
		Host:        "tools-box",
		DisplayHost: "tools-box",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rb.Close()

	extraDir := filepath.Join(dir, "extra-bin")
	if err := os.MkdirAll(extraDir, 0755); err != nil {
		t.Fatal(err)
	}
	fallbackBin := filepath.Join(extraDir, "basedpyright-langserver")
	if err := os.WriteFile(fallbackBin, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}

	res, err := rb.ResolveTool(ctx, toolpath.ResolveRequest{
		Primary:    toolpath.Candidate{Command: "definitely-missing-pyright-xyz", Args: []string{"--stdio"}},
		Fallbacks:  []toolpath.Candidate{{Command: "basedpyright-langserver", Args: []string{"--stdio"}}},
		ExtraPaths: []string{extraDir},
	})
	if err != nil {
		t.Fatalf("Remote ResolveTool failed: %v", err)
	}
	if res.Path != fallbackBin || !res.UsedFallback || res.Source != toolpath.SourceExtraPath {
		t.Fatalf("unexpected remote resolution: %+v", res)
	}

	customRecipes := []toolmgr.Recipe{{
		ID:       "custom-test-tool",
		Name:     "Custom Test Tool",
		Category: "tool",
		Binaries: []string{"custom-test-bin"},
		Strategies: []toolmgr.Strategy{
			{Kind: toolmgr.StrategyNPMPrefix, Packages: []string{"custom-test-pkg"}},
		},
	}}
	infos, err := rb.ListManagedTools(ctx, customRecipes)
	if err != nil {
		t.Fatalf("Remote ListManagedTools failed: %v", err)
	}
	if len(infos) != 1 || infos[0].Recipe.ID != "custom-test-tool" {
		t.Fatalf("unexpected remote ListManagedTools result: %+v", infos)
	}

	if err := rb.RefreshToolEnv(ctx); err != nil {
		t.Fatalf("Remote RefreshToolEnv failed: %v", err)
	}

	// Verify explicit empty catalog is preserved (not reset to 9 built-in recipes).
	emptyInfos, err := rb.ListManagedTools(ctx, []toolmgr.Recipe{})
	if err != nil {
		t.Fatalf("Remote ListManagedTools(empty) failed: %v", err)
	}
	if len(emptyInfos) != 0 {
		t.Fatalf("expected explicit empty catalog to return 0 tools, got %d", len(emptyInfos))
	}
	if _, err := rb.InstallManagedTool(ctx, "pyright", []toolmgr.Recipe{}, false, nil); err == nil || !strings.Contains(err.Error(), "unknown tool recipe") {
		t.Fatalf("expected InstallManagedTool with explicit empty catalog to reject pyright, got %v", err)
	}

	// Verify ConfigureTools propagates rg and git overrides to actual execution RPCs
	// (fs.listFiles, search.start, git.readStatus), not just host.resolveTool.
	overrideDir := filepath.Join(dir, "tool-overrides")
	if err := os.MkdirAll(overrideDir, 0755); err != nil {
		t.Fatal(err)
	}
	rgMarker := filepath.Join(dir, "rg-invoked")
	rgSearchMarker := filepath.Join(dir, "rg-search-invoked")
	gitMarker := filepath.Join(dir, "git-invoked")
	customRG := filepath.Join(overrideDir, "custom-rg")
	customGit := filepath.Join(overrideDir, "custom-git")
	rgScript := "#!/bin/sh\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = \"--json\" ]; then\n" +
		"    echo search > " + shellQuote(rgSearchMarker) + "\n" +
		"    printf '%s\\n' '{\"type\":\"match\",\"data\":{\"path\":{\"text\":\"via-custom-rg.txt\"},\"lines\":{\"text\":\"needle\\n\"},\"line_number\":1,\"submatches\":[{\"start\":0,\"end\":6}]}}'\n" +
		"    exit 0\n" +
		"  fi\n" +
		"done\n" +
		"echo invoked > " + shellQuote(rgMarker) + "\n" +
		"printf '%s\\0' " + shellQuote(filepath.Join(dir, "via-custom-rg.txt")) + "\n"
	if err := os.WriteFile(customRG, []byte(rgScript), 0755); err != nil {
		t.Fatal(err)
	}
	gitScript := "#!/bin/sh\necho invoked > " + shellQuote(gitMarker) + "\nexit 128\n"
	if err := os.WriteFile(customGit, []byte(gitScript), 0755); err != nil {
		t.Fatal(err)
	}

	rb.ConfigureTools(toolpath.ResolverConfig{
		ToolOverrides: map[string]string{
			"rg":  customRG,
			"git": customGit,
		},
	}, "")

	files, err := rb.ListFiles(ctx, dir)
	if err != nil {
		t.Fatalf("Remote ListFiles failed: %v", err)
	}
	if _, err := os.Stat(rgMarker); err != nil {
		t.Fatalf("expected ListFiles to execute configured custom rg override: %v", err)
	}
	if len(files) != 1 || filepath.Base(files[0]) != "via-custom-rg.txt" {
		t.Fatalf("expected ListFiles output from custom rg, got %v", files)
	}
	hits, _, err := rb.Search(ctx, dir, "needle", search.Options{}, nil)
	if err != nil {
		t.Fatalf("Remote Search failed: %v", err)
	}
	if _, err := os.Stat(rgSearchMarker); err != nil {
		t.Fatalf("expected Search to execute configured custom rg override: %v", err)
	}
	if len(hits) != 1 || filepath.Base(hits[0].Path) != "via-custom-rg.txt" {
		t.Fatalf("expected Search hit from custom rg, got %+v", hits)
	}
	_, _ = rb.GitReadStatus(ctx, dir)
	if _, err := os.Stat(gitMarker); err != nil {
		t.Fatalf("expected GitReadStatus to execute configured custom git override: %v", err)
	}

	// Verify client cancellation propagates to the remote server and aborts an
	// in-flight managed tool installation before activation.
	installStarted := filepath.Join(dir, "install-started")
	installCompleted := filepath.Join(dir, "install-completed")
	fakeNPM := filepath.Join(overrideDir, "npm")
	fakeNPMScript := "#!/bin/sh\n" +
		"echo started > " + shellQuote(installStarted) + "\n" +
		"sleep 20\n" +
		"echo completed > " + shellQuote(installCompleted) + "\n"
	if err := os.WriteFile(fakeNPM, []byte(fakeNPMScript), 0755); err != nil {
		t.Fatal(err)
	}
	rb.ConfigureTools(toolpath.ResolverConfig{
		ExtraPaths:    []string{overrideDir},
		ToolOverrides: map[string]string{"npm": fakeNPM},
	}, "")

	cancelRecipe := []toolmgr.Recipe{{
		ID:       "cancel-remote-test",
		Name:     "Cancel Remote Test",
		Category: "tool",
		Binaries: []string{"cancel-bin"},
		Strategies: []toolmgr.Strategy{
			{Kind: toolmgr.StrategyNPMPrefix, Packages: []string{"cancel-pkg"}},
		},
	}}

	installCtx, cancelInstall := context.WithCancel(ctx)
	installDone := make(chan error, 1)
	go func() {
		_, err := rb.InstallManagedTool(installCtx, "cancel-remote-test", cancelRecipe, false, nil)
		installDone <- err
	}()

	waitDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(waitDeadline) {
		if _, err := os.Stat(installStarted); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Stat(installStarted); err != nil {
		t.Fatalf("remote install command never started: %v", err)
	}

	cancelInstall()
	select {
	case err := <-installDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from aborted remote install, got %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for canceled remote InstallManagedTool to return")
	}

	// Verify server aborted the child process cleanly and did not activate the tool.
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(installCompleted); err == nil {
		t.Fatal("canceled remote install unexpectedly ran to completion on server")
	}
	postInfos, err := rb.ListManagedTools(ctx, cancelRecipe)
	if err != nil {
		t.Fatalf("ListManagedTools after cancel failed: %v", err)
	}
	if len(postInfos) != 1 || postInfos[0].Installed {
		t.Fatalf("expected canceled tool not to be installed, got %+v", postInfos)
	}

	// Verify deadline/timeout also propagates tools.cancel to the server.
	_ = os.Remove(installStarted)
	timeoutCtx, cancelTimeout := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancelTimeout()
	if _, err := rb.InstallManagedTool(timeoutCtx, "cancel-remote-test", cancelRecipe, false, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded on timed-out remote install, got %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(installCompleted); err == nil {
		t.Fatal("timed-out remote install unexpectedly ran to completion on server")
	}
}

func TestInstallManagedToolAlwaysSendsToolsCancelOnCancel(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	var (
		mu          sync.Mutex
		canceledIDs = map[uint64]int{}
		cancelChs   = map[uint64]chan struct{}{}
	)

	// Keep track of the currently armed cancelFunc triggered inside tools.install.
	var activeCancelMu sync.Mutex
	var activeCancel context.CancelFunc

	serverHandler := jsonrpc2.HandlerWithError(func(ctx context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case protocol.MethodToolsInstall:
			var p protocol.ToolsInstallParams
			if err := json.Unmarshal(*req.Params, &p); err != nil {
				return nil, err
			}
			ch := make(chan struct{}, 1)
			mu.Lock()
			cancelChs[p.InstallID] = ch
			mu.Unlock()

			// Cancel the client context immediately on the server side to maximize
			// the race where rpcOnConn returns context.Canceled right as callDone closes.
			activeCancelMu.Lock()
			fn := activeCancel
			activeCancelMu.Unlock()
			if fn != nil {
				fn()
			}

			select {
			case <-ch:
			case <-time.After(2 * time.Second):
			}
			return nil, context.Canceled
		case protocol.MethodToolsCancel:
			var p protocol.ToolsCancelParams
			if err := json.Unmarshal(*req.Params, &p); err != nil {
				return nil, err
			}
			mu.Lock()
			canceledIDs[p.InstallID]++
			ch := cancelChs[p.InstallID]
			mu.Unlock()
			if ch != nil {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
			return struct{}{}, nil
		}
		return nil, nil
	})

	srvStream := jsonrpc2.NewBufferedStream(c2, jsonrpc2.VSCodeObjectCodec{})
	_ = jsonrpc2.NewConn(context.Background(), srvStream, jsonrpc2.AsyncHandler(serverHandler))

	cliStream := jsonrpc2.NewBufferedStream(c1, jsonrpc2.VSCodeObjectCodec{})
	cliConn := jsonrpc2.NewConn(context.Background(), cliStream, jsonrpc2.AsyncHandler(jsonrpc2.HandlerWithError(func(context.Context, *jsonrpc2.Conn, *jsonrpc2.Request) (any, error) {
		return nil, nil
	})))

	rb := &RemoteBackend{
		rpcConn: cliConn,
		state:   workspace.StateConnected,
	}

	const iterations = 25
	for i := 0; i < iterations; i++ {
		callCtx, cancel := context.WithCancel(context.Background())
		activeCancelMu.Lock()
		activeCancel = cancel
		activeCancelMu.Unlock()

		_, err := rb.InstallManagedTool(callCtx, "pyright", nil, false, nil)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("iteration %d: expected context.Canceled, got %v", i+1, err)
		}

		installID := uint64(i + 1)
		mu.Lock()
		got := canceledIDs[installID]
		mu.Unlock()
		if got != 1 {
			t.Fatalf("iteration %d: expected tools.cancel sent exactly once for installID=%d, got %d", i+1, installID, got)
		}
	}
}

func TestSSHRunnerResolvesSSHBinaryViaToolResolver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable stub test")
	}
	tmp := t.TempDir()
	pathDir := filepath.Join(tmp, "path-bin")
	extraDir := filepath.Join(tmp, "extra-bin")
	customDir := filepath.Join(tmp, "custom-bin")
	for _, d := range []string{pathDir, extraDir, customDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(tmp, "invoked.txt")
	writeStub := func(path, label string) {
		t.Helper()
		script := "#!/bin/sh\necho " + label + " > " + shellQuote(marker) + "\nexit 0\n"
		if err := os.WriteFile(path, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeStub(filepath.Join(pathDir, "ssh"), "path-ssh")
	extraSSH := filepath.Join(extraDir, "ssh")
	writeStub(extraSSH, "extra-ssh")
	toolsSSH := filepath.Join(customDir, "tools-ssh")
	writeStub(toolsSSH, "tools-ssh")
	explicitSSH := filepath.Join(customDir, "explicit-ssh")
	writeStub(explicitSSH, "explicit-ssh")

	t.Setenv("PATH", pathDir)

	// 1. tools.ssh overrides default ssh.binary ("ssh") and $PATH across execSSH,
	// openAttachTunnel, and KillRemoteServer.
	cfg := config.Default()
	cfg.SSH.UseControlMaster = config.BoolPtr(false)
	cfg.Tools = map[string]string{"ssh": toolsSSH}
	resolver := toolpath.NewResolver(cfg.ToolResolverConfig("", true))
	opts := ConnectOptions{
		Target:       sshcfg.Target{Host: "demo"},
		Config:       cfg,
		ToolResolver: resolver,
	}
	runner := newSSHRunner(opts, NewLogBuffer(20, nil))
	if runner.binary() != toolsSSH {
		t.Fatalf("expected runner.binary()=%q from tools.ssh, got %q", toolsSSH, runner.binary())
	}
	if _, _, err := runner.execSSH(context.Background(), []string{"-V"}, "", nil, nil); err != nil {
		t.Fatalf("execSSH failed: %v", err)
	}
	if got, _ := os.ReadFile(marker); strings.TrimSpace(string(got)) != "tools-ssh" {
		t.Fatalf("expected execSSH to run tools.ssh, got %q", strings.TrimSpace(string(got)))
	}

	_ = os.Remove(marker)
	tun, err := runner.openAttachTunnel(context.Background(), "/remote/bin", "/remote/sock", nil)
	if err != nil {
		t.Fatalf("openAttachTunnel failed: %v", err)
	}
	<-tun.done
	_ = tun.Close()
	if got, _ := os.ReadFile(marker); strings.TrimSpace(string(got)) != "tools-ssh" {
		t.Fatalf("expected openAttachTunnel to run tools.ssh, got %q", strings.TrimSpace(string(got)))
	}

	_ = os.Remove(marker)
	if err := KillRemoteServer(context.Background(), opts); err != nil {
		t.Fatalf("KillRemoteServer failed: %v", err)
	}
	if got, _ := os.ReadFile(marker); strings.TrimSpace(string(got)) != "tools-ssh" {
		t.Fatalf("expected KillRemoteServer to run tools.ssh, got %q", strings.TrimSpace(string(got)))
	}

	// 2. extraPaths beats $PATH when tools.ssh is unset.
	cfgExtra := config.Default()
	cfgExtra.SSH.UseControlMaster = config.BoolPtr(false)
	cfgExtra.ExtraPaths = []string{extraDir}
	rExtra := newSSHRunner(ConnectOptions{
		Target:       sshcfg.Target{Host: "demo"},
		Config:       cfgExtra,
		ToolResolver: toolpath.NewResolver(cfgExtra.ToolResolverConfig("", true)),
	}, nil)
	if rExtra.binary() != extraSSH {
		t.Fatalf("expected extraPaths ssh %q, got %q", extraSSH, rExtra.binary())
	}

	// 3. Explicit ssh.binary continues to work when tools.ssh is unset.
	cfgExplicit := config.Default()
	cfgExplicit.SSH.UseControlMaster = config.BoolPtr(false)
	cfgExplicit.SSH.Binary = explicitSSH
	rExplicit := newSSHRunner(ConnectOptions{
		Target:       sshcfg.Target{Host: "demo"},
		Config:       cfgExplicit,
		ToolResolver: toolpath.NewResolver(cfgExplicit.ToolResolverConfig("", true)),
	}, nil)
	if rExplicit.binary() != explicitSSH {
		t.Fatalf("expected explicit ssh.binary %q, got %q", explicitSSH, rExplicit.binary())
	}

	// 4. Broken tools.ssh override fails cleanly with NotFoundError instead of falling back to $PATH.
	cfgMissing := config.Default()
	cfgMissing.Tools = map[string]string{"ssh": filepath.Join(tmp, "does-not-exist-ssh")}
	rMissing := newSSHRunner(ConnectOptions{
		Target:       sshcfg.Target{Host: "demo"},
		Config:       cfgMissing,
		ToolResolver: toolpath.NewResolver(cfgMissing.ToolResolverConfig("", true)),
	}, nil)
	if _, _, err := rMissing.execSSH(context.Background(), []string{"-V"}, "", nil, nil); !errors.Is(err, toolpath.ErrNotFound) {
		t.Fatalf("expected toolpath.ErrNotFound for missing tools.ssh, got %v", err)
	}
}

// TestAttachBridgeHelper bridges stdin/stdout to a local server Unix socket
// when SUNBOOK_TEST_ATTACH_SOCK is set (exercising real openAttachTunnel + Reconnect
// without building a full sunbook binary).
func TestAttachBridgeHelper(t *testing.T) {
	sock := os.Getenv("SUNBOOK_TEST_ATTACH_SOCK")
	if sock == "" {
		return
	}
	if err := server.Attach(sock); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestReconnectReResolvesSSHBinaryWhenOldPathRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix executable stub test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	sockDir, err := os.MkdirTemp("", "sb-reconn-ssh-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.5.7",
		BuildID:      "0.5.7-reconn-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	sshDir1 := filepath.Join(tmp, "ssh-v1")
	sshDir2 := filepath.Join(tmp, "ssh-v2")
	sshDir3 := filepath.Join(tmp, "ssh-v3")
	for _, d := range []string{sshDir1, sshDir2, sshDir3} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(tmp, "ssh-used.log")
	writeAttachSSH := func(dir, label string) string {
		t.Helper()
		p := filepath.Join(dir, "ssh")
		script := "#!/bin/sh\n" +
			"printf '%s\\n' " + shellQuote(label) + " >> " + shellQuote(marker) + "\n" +
			"export SUNBOOK_TEST_ATTACH_SOCK=" + shellQuote(sockPath) + "\n" +
			"exec " + shellQuote(exe) + " -test.run=^TestAttachBridgeHelper$\n"
		if err := os.WriteFile(p, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ssh1 := writeAttachSSH(sshDir1, "ssh-v1")
	ssh2 := writeAttachSSH(sshDir2, "ssh-v2")
	ssh3 := writeAttachSSH(sshDir3, "ssh-v3")

	// 1. Initial connection resolves ssh-v1 from PATH.
	t.Setenv("PATH", sshDir1)
	cfg := config.Default()
	cfg.SSH.UseControlMaster = config.BoolPtr(false)
	resolver := toolpath.NewResolver(cfg.ToolResolverConfig("", true))
	opts := ConnectOptions{
		Target:        sshcfg.Target{Host: "mockbox"},
		Config:        cfg,
		ToolResolver:  resolver,
		ServerBuildID: "0.5.7-reconn-test",
	}
	logs := NewLogBuffer(100, nil)
	runner := newSSHRunner(opts, logs)
	if runner.binary() != ssh1 {
		t.Fatalf("expected initial ssh binary %q, got %q", ssh1, runner.binary())
	}
	boot := bootstrapResult{
		Status: "READY",
		Bin:    "/remote/sunbook",
		Socket: sockPath,
		Token:  srv.Token(),
		PID:    os.Getpid(),
	}
	tunCtx, tunCancel := context.WithCancel(context.Background())
	tun, err := runner.openAttachTunnel(tunCtx, boot.Bin, boot.Socket, nil)
	if err != nil {
		tunCancel()
		t.Fatalf("initial openAttachTunnel failed: %v", err)
	}
	rb, err := newRemoteBackend(ctx, tun, tunCancel, boot, runner, logs)
	if err != nil {
		_ = tun.Close()
		tunCancel()
		t.Fatalf("newRemoteBackend failed: %v", err)
	}
	defer rb.Close()
	if _, err := rb.Stat(ctx, tmp); err != nil {
		t.Fatalf("initial Stat RPC failed: %v", err)
	}

	// 2. Remove ssh-v1 and point PATH to ssh-v2, then call Reconnect on the same RemoteBackend.
	if err := os.Remove(ssh1); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", sshDir2)
	if err := rb.Reconnect(ctx); err != nil {
		t.Fatalf("Reconnect after removing old ssh binary failed: %v\nlogs:\n%s", err, rb.Logs())
	}
	if runner.binary() != ssh2 {
		t.Fatalf("expected runner to re-resolve to %q, got %q", ssh2, runner.binary())
	}
	if _, err := rb.Stat(ctx, tmp); err != nil {
		t.Fatalf("Stat RPC after reconnect to ssh-v2 failed: %v", err)
	}

	// 3. Remove ssh-v2 and deliver ssh-v3 via daemon client ToolEnv on the shared resolver.
	if err := os.Remove(ssh2); err != nil {
		t.Fatal(err)
	}
	resolver.SetClientEnv(map[string]string{"PATH": sshDir3})
	if err := rb.Reconnect(ctx); err != nil {
		t.Fatalf("Reconnect after daemon ToolEnv PATH update failed: %v\nlogs:\n%s", err, rb.Logs())
	}
	if runner.binary() != ssh3 {
		t.Fatalf("expected runner to re-resolve to %q via client ToolEnv, got %q", ssh3, runner.binary())
	}
	if _, err := rb.Stat(ctx, tmp); err != nil {
		t.Fatalf("Stat RPC after reconnect to ssh-v3 failed: %v", err)
	}

	rawLog, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	if len(lines) != 3 || lines[0] != "ssh-v1" || lines[1] != "ssh-v2" || lines[2] != "ssh-v3" {
		t.Fatalf("expected ssh invocations [ssh-v1 ssh-v2 ssh-v3], got %v", lines)
	}
}
