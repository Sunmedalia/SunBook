package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/workspace"
)

func startWatchTestServer(t *testing.T, wopts watchOptions) (*Server, *jsonrpc2.Conn, chan protocol.WatchEventsNotification, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)

	sockBase := ""
	if runtime.GOOS != "windows" {
		sockBase = "/tmp"
	}
	sockDir, err := os.MkdirTemp(sockBase, "sb-watch-srv-")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	sockPath := filepath.Join(sockDir, "s.sock")
	srv, err := Start(ctx, Options{
		SocketPath:   sockPath,
		Version:      "0.5.8",
		BuildID:      "0.5.8-watch-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		cancel()
		_ = os.RemoveAll(sockDir)
		t.Fatal(err)
	}
	srv.watchOpts = wopts

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		srv.Close()
		cancel()
		_ = os.RemoveAll(sockDir)
		t.Fatal(err)
	}
	m := mux.NewClient(conn)
	notes := make(chan protocol.WatchEventsNotification, 64)
	handler := jsonrpc2.HandlerWithError(func(_ context.Context, _ *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		if req.Method == protocol.NotifyWatchEvents && req.Params != nil {
			var n protocol.WatchEventsNotification
			if json.Unmarshal(*req.Params, &n) == nil {
				select {
				case notes <- n:
				default:
				}
			}
		}
		return nil, nil
	})
	rpcStream := jsonrpc2.NewBufferedStream(m.ControlStream(), jsonrpc2.VSCodeObjectCodec{})
	rpcConn := jsonrpc2.NewConn(ctx, rpcStream, handler)

	var hello protocol.AuthHelloResult
	if err := rpcConn.Call(ctx, protocol.MethodAuthHello, protocol.AuthHelloParams{
		ProtocolVersion: protocol.ProtocolVersion,
		ClientBuildID:   "0.5.8-watch-test",
		Token:           srv.Token(),
		Capabilities:    []string{protocol.CapWatchV1},
	}, &hello); err != nil {
		_ = m.Close()
		srv.Close()
		cancel()
		_ = os.RemoveAll(sockDir)
		t.Fatalf("auth.hello failed: %v", err)
	}
	hasWatch := false
	for _, capName := range hello.Capabilities {
		if capName == protocol.CapWatchV1 {
			hasWatch = true
		}
	}
	if !hasWatch {
		t.Fatalf("expected server to advertise %q, got %+v", protocol.CapWatchV1, hello.Capabilities)
	}

	cleanup := func() {
		_ = m.Close()
		srv.Close()
		cancel()
		_ = os.RemoveAll(sockDir)
	}
	return srv, rpcConn, notes, cleanup
}

func TestServerWatchSyncPriorityGitWorktreeAndKinds(t *testing.T) {
	opts := watchOptions{
		maxDirs:     8,
		debounce:    20 * time.Millisecond,
		minFlushGap: 30 * time.Millisecond,
		maxBatch:    64,
		maxBytesSec: 64 * 1024,
	}
	_, rpcConn, notes, cleanup := startWatchTestServer(t, opts)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	// Simulate a linked git worktree: .git file pointing to a separate gitdir with commondir.
	commonGit := filepath.Join(root, "common-git")
	wtGit := filepath.Join(commonGit, "worktrees", "wt1")
	wtRoot := filepath.Join(root, "wt1")
	subDir := filepath.Join(wtRoot, "sub")
	for _, d := range []string{
		filepath.Join(commonGit, "refs", "heads"),
		wtGit,
		subDir,
	} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wtRoot, ".git"), []byte("gitdir: "+wtGit+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGit, "commondir"), []byte("../..\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var syncRes protocol.WatchSyncResult
	if err := rpcConn.Call(ctx, protocol.MethodWatchSync, protocol.WatchSyncParams{
		SyncID:       1,
		PriorityDirs: []string{wtRoot, "relative/must/ignore", "/bad\x00path"},
		GitRoot:      wtRoot,
		Dirs:         []string{subDir},
	}, &syncRes); err != nil {
		t.Fatalf("watch.sync failed: %v", err)
	}
	if syncRes.Degraded || syncRes.Watched < 4 || len(syncRes.GitDirs) < 3 {
		t.Fatalf("unexpected sync result: %+v", syncRes)
	}

	// Create a regular file, create a nested dir, then delete the regular file.
	regFile := filepath.Join(subDir, "hello.txt")
	newDir := filepath.Join(subDir, "nested")
	if err := os.WriteFile(regFile, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(newDir, 0755); err != nil {
		t.Fatal(err)
	}

	wantKinds := map[string]workspace.WatchEntryKind{
		regFile: workspace.WatchEntryRegular,
		newDir:  workspace.WatchEntryDir,
	}
	seenKinds := map[string]workspace.WatchEntryKind{}
	deadline := time.Now().Add(4 * time.Second)
	for len(seenKinds) < len(wantKinds) && time.Now().Before(deadline) {
		select {
		case n := <-notes:
			for _, ev := range n.Events {
				if want, ok := wantKinds[ev.Path]; ok && ev.Kind == want {
					seenKinds[ev.Path] = ev.Kind
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if len(seenKinds) != len(wantKinds) {
		t.Fatalf("did not observe annotated create kinds: got=%+v want=%+v", seenKinds, wantKinds)
	}

	// Remove the file and verify WatchEntryMissing annotation.
	if err := os.Remove(regFile); err != nil {
		t.Fatal(err)
	}
	gotMissing := false
	deadline = time.Now().Add(4 * time.Second)
	for !gotMissing && time.Now().Before(deadline) {
		select {
		case n := <-notes:
			for _, ev := range n.Events {
				if ev.Path == regFile && ev.Kind == workspace.WatchEntryMissing {
					gotMissing = true
				}
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !gotMissing {
		t.Fatalf("expected WatchEntryMissing event for removed %s", regFile)
	}

	// Verify watch.close cleanly stops the watcher.
	var closedRes protocol.BoolResult
	if err := rpcConn.Call(ctx, protocol.MethodWatchClose, nil, &closedRes); err != nil || !closedRes.Value {
		t.Fatalf("watch.close failed: res=%+v err=%v", closedRes, err)
	}
}

func TestServerWatchRateLimitAndOverflowCollapse(t *testing.T) {
	opts := watchOptions{
		maxDirs:     16,
		debounce:    15 * time.Millisecond,
		minFlushGap: 40 * time.Millisecond,
		maxBatch:    8, // Low cap to trigger deterministic overflow collapse.
		maxBytesSec: 32 * 1024,
	}
	_, rpcConn, notes, cleanup := startWatchTestServer(t, opts)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dir := t.TempDir()
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	var syncRes protocol.WatchSyncResult
	if err := rpcConn.Call(ctx, protocol.MethodWatchSync, protocol.WatchSyncParams{
		SyncID: 1,
		Dirs:   []string{dir},
	}, &syncRes); err != nil {
		t.Fatalf("watch.sync failed: %v", err)
	}

	// Burst-create 30 distinct files and simultaneously assert Stream 0 ping stays responsive.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 30 {
			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("f-%02d.txt", i)), []byte("burst"), 0644)
		}
	}()
	var pingRes protocol.BoolResult
	if err := rpcConn.Call(ctx, protocol.MethodServerPing, nil, &pingRes); err != nil || !pingRes.Value {
		t.Fatalf("server.ping blocked during watch burst: %+v err=%v", pingRes, err)
	}
	wg.Wait()

	gotOverflow := false
	deadline := time.Now().Add(4 * time.Second)
	for !gotOverflow && time.Now().Before(deadline) {
		select {
		case n := <-notes:
			if n.Overflow {
				gotOverflow = true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !gotOverflow {
		t.Fatal("expected watch burst exceeding maxBatch to collapse into Overflow notification")
	}
}

func TestServerWatchGenerationPreventsLateSyncAndResolvesSymlinkGitRoot(t *testing.T) {
	opts := watchOptions{
		maxDirs:     16,
		debounce:    20 * time.Millisecond,
		minFlushGap: 30 * time.Millisecond,
		maxBatch:    64,
		maxBytesSec: 64 * 1024,
	}
	srv, rpcConn, _, cleanup := startWatchTestServer(t, opts)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. watch.close for WatcherID 1 arrives BEFORE delayed watch.sync for WatcherID 1:
	//    the late sync must NOT create an active watcher.
	var closedRes protocol.BoolResult
	if err := rpcConn.Call(ctx, protocol.MethodWatchClose, protocol.WatchCloseParams{
		WatcherID: 1,
		SyncID:    1,
	}, &closedRes); err != nil || !closedRes.Value {
		t.Fatalf("watch.close(1) failed: res=%+v err=%v", closedRes, err)
	}

	base := t.TempDir()
	realRepo := filepath.Join(base, "real-repo")
	linkRepo := filepath.Join(base, "link-repo")
	if err := os.MkdirAll(filepath.Join(realRepo, ".git", "refs", "heads"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realRepo, linkRepo); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable on Windows: %v", err)
		}
		t.Fatal(err)
	}

	var staleRes protocol.WatchSyncResult
	if err := rpcConn.Call(ctx, protocol.MethodWatchSync, protocol.WatchSyncParams{
		WatcherID: 1,
		SyncID:    1,
		GitRoot:   linkRepo,
		Dirs:      []string{linkRepo},
	}, &staleRes); err != nil {
		t.Fatalf("stale watch.sync(1) returned error: %v", err)
	}
	if srv.ActiveWatchers() != 0 {
		t.Fatalf("expected 0 active watchers after late sync for closed WatcherID 1, got %d", srv.ActiveWatchers())
	}

	// 2. A newer watcher generation (WatcherID 2) succeeds and resolves symlinked GitRoot on server.
	var gen2Res protocol.WatchSyncResult
	if err := rpcConn.Call(ctx, protocol.MethodWatchSync, protocol.WatchSyncParams{
		WatcherID: 2,
		SyncID:    1,
		GitRoot:   linkRepo,
		Dirs:      []string{linkRepo},
	}, &gen2Res); err != nil {
		t.Fatalf("watch.sync(2) failed: %v", err)
	}
	if srv.ActiveWatchers() != 1 {
		t.Fatalf("expected 1 active watcher for WatcherID 2, got %d", srv.ActiveWatchers())
	}
	realEval, _ := filepath.EvalSymlinks(realRepo)
	wantGitDir := filepath.Join(realEval, ".git")
	foundResolvedGit := false
	for _, gd := range gen2Res.GitDirs {
		if gd == wantGitDir {
			foundResolvedGit = true
			break
		}
	}
	if !foundResolvedGit {
		t.Fatalf("expected server to resolve symlinked GitRoot to %q, got GitDirs=%v", wantGitDir, gen2Res.GitDirs)
	}

	// 3. A stale watch.close(WatcherID 1) must NOT close active WatcherID 2.
	if err := rpcConn.Call(ctx, protocol.MethodWatchClose, protocol.WatchCloseParams{
		WatcherID: 1,
		SyncID:    1,
	}, &closedRes); err != nil {
		t.Fatal(err)
	}
	if srv.ActiveWatchers() != 1 {
		t.Fatalf("stale watch.close(1) closed newer WatcherID 2 (active=%d)", srv.ActiveWatchers())
	}

	// 4. Matching watch.close(WatcherID 2) frees the server watcher cleanly.
	if err := rpcConn.Call(ctx, protocol.MethodWatchClose, protocol.WatchCloseParams{
		WatcherID: 2,
		SyncID:    1,
	}, &closedRes); err != nil {
		t.Fatal(err)
	}
	if srv.ActiveWatchers() != 0 {
		t.Fatalf("expected 0 active watchers after watch.close(2), got %d", srv.ActiveWatchers())
	}
}
