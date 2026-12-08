package ui

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/acp"
	"sunbook/internal/config"
)

func TestDaemonSnapshotAndIdleShutdownProtectsActiveACPAgent(t *testing.T) {
	root := t.TempDir()
	var snapMu sync.Mutex
	var lastSnap DaemonSnapshot
	host := &DaemonHost{
		SelfID: "d-acp-test",
		OnStateChange: func(s DaemonSnapshot) {
			snapMu.Lock()
			lastSnap = s
			snapMu.Unlock()
		},
	}
	cfg := config.Default()
	cfg.RestoreSession = false
	app, err := NewDaemon(cfg, root, host)
	if err != nil {
		t.Fatal(err)
	}

	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = app.Run()
	}()
	defer func() {
		_ = app.RequestDaemonShutdown(true, time.Second)
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
		}
	}()

	// Simulate an active ACP prompting turn + pending permission + pending review file while detached.
	done := make(chan string, 1)
	app.post(func() {
		st := app.ensureACP()
		st.state = acp.StateWaitingPermission
		st.turnActive = true
		st.permQueue.Enqueue("Claude", acp.RequestPermissionParams{
			SessionID: "s-detached",
			ToolCall:  acp.ToolCallSummary{ToolCallID: "tc-d", Title: "Run tests", Kind: "execute"},
			Options:   []acp.PermissionOption{{OptionID: "allow", Name: "Allow", Kind: acp.PermissionAllowOnce}},
		})
		app.onACPFileWritten(root+"/a.go", "old\n", true, "new\n", "Claude")
		app.syncDaemonState(true)
		done <- app.daemonSessionSummary()
	})
	summary := <-done

	snapMu.Lock()
	snap := lastSnap
	snapMu.Unlock()
	if snap.ActiveAgents != 1 || snap.PendingPermissions != 1 || snap.PendingReviews != 1 {
		t.Fatalf("expected daemon snapshot ActiveAgents=1 PendingPermissions=1 PendingReviews=1, got %+v", snap)
	}
	if !strings.Contains(summary, "1 active ACP agent") || !strings.Contains(summary, "1 pending permission") || !strings.Contains(summary, "1 file(s) pending review") {
		t.Fatalf("unexpected daemon summary: %q", summary)
	}

	// Idle-only shutdown MUST be refused while ACP turn or permission is pending.
	err = app.RequestDaemonShutdownWithOptions(false, true, time.Second)
	var busyErr *DaemonBusyError
	if !errors.As(err, &busyErr) || busyErr.ActiveAgents != 1 || busyErr.PendingPermissions != 1 {
		t.Fatalf("expected DaemonBusyError with ActiveAgents=1 PendingPermissions=1, got %v", err)
	}

	// Attach a mock terminal screen to verify immediate reattach redraw renders pending permission overlay.
	mt := vt.NewMockTerm(vt.MockOptSize{X: 100, Y: 30})
	sim, err := tcell.NewTerminfoScreenFromTty(mt)
	if err != nil {
		t.Fatal(err)
	}
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	reattachCh := make(chan bool, 1)
	app.post(func() {
		app.screen = sim
		app.attached = true
		app.draw()
		reattachCh <- (acpPermissionOverlay{}).Active(app)
		app.attached = false
		app.screen = newDetachedScreen(100, 30)
	})
	if !<-reattachCh {
		t.Fatal("expected pending permission overlay active on daemon reattach")
	}
	sim.Fini()

	// Stop ACP turn -> idle-only shutdown should now succeed cleanly.
	done2 := make(chan struct{})
	app.post(func() {
		app.stopACPSession(true)
		close(done2)
	})
	<-done2

	if err := app.RequestDaemonShutdownWithOptions(false, true, time.Second); err != nil {
		t.Fatalf("expected idle shutdown to succeed after ACP stopped, got %v", err)
	}
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("daemon Run loop did not exit after shutdown")
	}
}
