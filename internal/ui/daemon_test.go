package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
)

type stubClientHandle struct {
	mu       sync.Mutex
	reason   string
	message  string
	exitCode int
	deadline time.Time
}

func (h *stubClientHandle) SetDetachNotice(reason, message string, exitCode int) {
	h.mu.Lock()
	h.reason = reason
	h.message = message
	h.exitCode = exitCode
	h.mu.Unlock()
}

func (h *stubClientHandle) SetWriteDeadline(t time.Time) error {
	h.mu.Lock()
	h.deadline = t
	h.mu.Unlock()
	return nil
}

func (h *stubClientHandle) Disconnected() <-chan struct{} { return nil }

func (h *stubClientHandle) snapshot() (string, string, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reason, h.message, h.exitCode
}

func newMockScreen(t testing.TB, w, h int) tcell.Screen {
	t.Helper()
	mt := vt.NewMockTerm(vt.MockOptSize{X: vt.Col(w), Y: vt.Row(h)})
	sc, err := tcell.NewTerminfoScreenFromTty(mt)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sc.Fini() })
	return sc
}

func drainUpdates(a *App, timeout time.Duration, pred func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return true
		}
		select {
		case f := <-a.updates:
			f()
		case <-a.termWake:
			a.drainPendingTerminals()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return pred()
}

func TestDaemonExitModalKeepAndQuit(t *testing.T) {
	root := t.TempDir()
	var states []DaemonSnapshot
	host := &DaemonHost{
		SelfID:        "self0001",
		AttachCh:      make(chan AttachEvent, 2),
		ShutdownCh:    make(chan struct{}),
		OnStateChange: func(s DaemonSnapshot) { states = append(states, s) },
	}
	a, err := NewDaemon(config.Default(), root, host)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	h1 := &stubClientHandle{}
	s1 := newMockScreen(t, 110, 32)
	a.attachClient(AttachEvent{Screen: s1, Handle: h1, TargetDir: a.root})
	if !a.attached {
		t.Fatal("expected attached state")
	}

	// Make an unsaved edit.
	a.view().Insert("unsaved draft")
	a.changed(a.view().Doc)
	if !a.view().Doc.Dirty() {
		t.Fatal("expected dirty document")
	}

	// Ctrl+Q opens Exit SunBook modal with Keep in background selected by default.
	a.confirmExit()
	if modalKindOf(a.modal) != modalKindExitPrompt || a.modal.Title != "Exit SunBook" {
		t.Fatalf("expected Exit SunBook modal, got %+v", a.modal)
	}
	if len(a.modal.Items) != 3 || a.modal.Items[0].Label != "Keep in background" || a.modal.Selected != 0 {
		t.Fatalf("unexpected exit modal items/selection: selected=%d items=%+v", a.modal.Selected, a.modal.Items)
	}
	bodyText := strings.Join(a.modal.Body, "\n")
	if !strings.Contains(bodyText, a.root) || !strings.Contains(bodyText, "1 unsaved") {
		t.Fatalf("expected root and unsaved count in modal body, got:\n%s", bodyText)
	}

	// Accepting default item detaches cleanly while preserving unsaved buffer.
	a.modalAccept()
	if a.attached {
		t.Fatal("expected detached state after Keep in background")
	}
	if a.quit {
		t.Fatal("Keep in background must not quit daemon")
	}
	reason, msg, code := h1.snapshot()
	if reason != "background" || code != 0 || !strings.Contains(msg, a.root) {
		t.Fatalf("unexpected detach notice: reason=%q msg=%q code=%d", reason, msg, code)
	}
	if got := a.view().Doc.Buffer.String(); got != "unsaved draft" {
		t.Fatalf("expected unsaved buffer preserved in background, got %q", got)
	}

	// Re-attach and choose Quit completely -> chains into dirty document confirmation.
	h2 := &stubClientHandle{}
	s2 := newMockScreen(t, 110, 32)
	a.attachClient(AttachEvent{Screen: s2, Handle: h2, TargetDir: a.root})
	a.confirmExit()
	a.modal.Selected = 1 // Quit completely
	a.modalAccept()
	if a.quit {
		t.Fatal("expected dirty file confirmation before quitting")
	}
	if a.modal == nil || !strings.Contains(a.modal.Title, "Save changes") {
		t.Fatalf("expected Save changes confirmation modal, got %+v", a.modal)
	}
	// Choose Discard (index 1).
	a.modal.Selected = 1
	a.modalAccept()
	if !a.quit {
		t.Fatal("expected a.quit after confirming Discard")
	}
	if len(states) == 0 || states[len(states)-1].Root != a.root {
		t.Fatalf("expected state notifications with root %s, got %+v", a.root, states)
	}
}

func TestDaemonAttachFromSubdirectoryRevealsExplorer(t *testing.T) {
	root := t.TempDir()
	for i := range 20 {
		if err := os.MkdirAll(filepath.Join(root, fmt.Sprintf("aa-%02d", i)), 0755); err != nil {
			t.Fatal(err)
		}
	}
	deep := filepath.Join(root, "zz-parent", "mid", "target")
	if err := os.MkdirAll(deep, 0755); err != nil {
		t.Fatal(err)
	}
	childFile := filepath.Join(deep, "hello.txt")
	if err := os.WriteFile(childFile, []byte("hello from sub\n"), 0644); err != nil {
		t.Fatal(err)
	}

	host := &DaemonHost{
		SelfID:     "sub00001",
		AttachCh:   make(chan AttachEvent, 2),
		ShutdownCh: make(chan struct{}),
	}
	a, err := NewDaemon(config.Default(), root, host)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	// Put app into Zen + Git sidebar + stale Explorer filter before attaching from subdir.
	a.zen = true
	a.sidebar = false
	a.sidebarView = "Git"
	a.treeQuery = "stale"

	s1 := newMockScreen(t, 110, 24)
	a.attachClient(AttachEvent{Screen: s1, Handle: &stubClientHandle{}, TargetDir: deep})

	canonDeep := canonicalFolderPath(deep)
	ok := drainUpdates(a, 2*time.Second, func() bool {
		return a.treeRevealPath == "" && a.treeSelected >= 0 && a.treeSelected < len(a.tree) && a.tree[a.treeSelected].Path == canonDeep
	})
	if !ok {
		t.Fatalf("Explorer did not reveal %s (selected=%d treePath=%q len=%d)", canonDeep, a.treeSelected, a.treePath, len(a.tree))
	}
	if a.zen || !a.sidebar || a.sidebarView != "Explorer" || a.treeQuery != "" {
		t.Fatalf("unexpected UI state after subdir attach: zen=%v sidebar=%v view=%q query=%q", a.zen, a.sidebar, a.sidebarView, a.treeQuery)
	}
	if a.focus != "tree" {
		t.Fatalf("expected Explorer tree focus when attaching to subdirectory without file, got %q", a.focus)
	}
	if !a.expanded[canonicalFolderPath(filepath.Join(root, "zz-parent"))] ||
		!a.expanded[canonicalFolderPath(filepath.Join(root, "zz-parent", "mid"))] ||
		!a.expanded[canonDeep] {
		t.Fatalf("expected full ancestor chain and target subdirectory expanded, got %+v", a.expanded)
	}
	if a.newFileDir != canonDeep {
		t.Fatalf("expected newFileDir=%s, got %s", canonDeep, a.newFileDir)
	}
	// Verify child file inside expanded subdirectory is present right below target in tree.
	if a.treeSelected+1 >= len(a.tree) || a.tree[a.treeSelected+1].Name != "hello.txt" {
		t.Fatalf("expected hello.txt listed beneath expanded target folder, tree=%+v", a.tree[a.treeSelected:])
	}
	// Verify treeTop scrolled so target folder is visible inside the viewport.
	available := max(1, a.sideRect.H-3)
	if a.treeSelected < a.treeTop || a.treeSelected >= a.treeTop+available {
		t.Fatalf("target row %d not visible in viewport [%d, %d)", a.treeSelected, a.treeTop, a.treeTop+available)
	}

	// Attaching with both subdirectory and file opens file in editor while keeping Explorer revealed.
	s2 := newMockScreen(t, 110, 24)
	a.attachClient(AttachEvent{Screen: s2, Handle: &stubClientHandle{}, TargetDir: deep, TargetFile: childFile})
	if a.focus != "editor" {
		t.Fatalf("expected editor focus when attaching with a file argument, got %q", a.focus)
	}
	if a.view().Doc.Path != canonicalFolderPath(childFile) {
		t.Fatalf("expected %s opened, got %s", childFile, a.view().Doc.Path)
	}
}

func TestDaemonTakeoverAndWorkspaceSwitchMetadata(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	var mu sync.Mutex
	var lastSnap DaemonSnapshot
	host := &DaemonHost{
		SelfID:     "tk000001",
		AttachCh:   make(chan AttachEvent, 2),
		ShutdownCh: make(chan struct{}),
		OnStateChange: func(s DaemonSnapshot) {
			mu.Lock()
			lastSnap = s
			mu.Unlock()
		},
	}
	a, err := NewDaemon(config.Default(), rootA, host)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	h1 := &stubClientHandle{}
	s1 := newMockScreen(t, 100, 30)
	a.attachClient(AttachEvent{Screen: s1, Handle: h1, TargetDir: rootA})

	// Second client takes over while first is attached.
	h2 := &stubClientHandle{}
	s2 := newMockScreen(t, 120, 36)
	a.attachClient(AttachEvent{Screen: s2, Handle: h2, TargetDir: rootA})

	reason, msg, _ := h1.snapshot()
	if reason != "takeover" || !strings.Contains(msg, "another terminal") {
		t.Fatalf("expected takeover notice on first client, got reason=%q msg=%q", reason, msg)
	}
	if a.screen != s2 || !a.attached {
		t.Fatal("expected second client screen installed")
	}

	// Switching workspace inside daemon updates metadata root.
	a.applySwitchWorkspace(canonicalFolderPath(rootB), false, nil)
	mu.Lock()
	gotRoot := lastSnap.Root
	mu.Unlock()
	if gotRoot != canonicalFolderPath(rootB) {
		t.Fatalf("expected metadata root updated to %s, got %s", canonicalFolderPath(rootB), gotRoot)
	}
}

func TestStandaloneConfirmExitUnchanged(t *testing.T) {
	a, _ := testApp(t)
	a.confirmExit()
	if !a.quit || a.modal != nil {
		t.Fatalf("expected standalone clean confirmExit to quit without modal, quit=%v modal=%+v", a.quit, a.modal)
	}
}

func TestDaemonRequestShutdownProtectsDirtyBuffers(t *testing.T) {
	root := t.TempDir()
	host := &DaemonHost{
		SelfID:     "prot0001",
		AttachCh:   make(chan AttachEvent, 2),
		ShutdownCh: make(chan struct{}),
	}
	a, err := NewDaemon(config.Default(), root, host)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	a.view().Insert("unsaved draft")
	a.changed(a.view().Doc)

	stopPump := make(chan struct{})
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		for {
			select {
			case <-stopPump:
				return
			case f := <-a.updates:
				f()
			}
		}
	}()

	err = a.RequestDaemonShutdown(false, time.Second)
	var ue *DaemonUnsavedError
	if !errors.As(err, &ue) || ue.DirtyDocs != 1 {
		close(stopPump)
		<-pumpDone
		t.Fatalf("expected DaemonUnsavedError(DirtyDocs=1), got %v", err)
	}
	if a.shuttingDown.Load() {
		close(stopPump)
		<-pumpDone
		t.Fatal("daemon must not start shutting down when RequestDaemonShutdown(false) is refused")
	}

	if err := a.RequestDaemonShutdown(true, time.Second); err != nil {
		close(stopPump)
		<-pumpDone
		t.Fatalf("expected forced shutdown to succeed, got %v", err)
	}
	close(stopPump)
	<-pumpDone
	if !a.quit {
		t.Fatal("expected a.quit=true after forced shutdown")
	}
}

func TestDaemonRequestShutdownTimeoutInvalidatesQueuedCallback(t *testing.T) {
	root := t.TempDir()
	host := &DaemonHost{
		SelfID:     "tmo00001",
		AttachCh:   make(chan AttachEvent, 2),
		ShutdownCh: make(chan struct{}),
	}
	a, err := NewDaemon(config.Default(), root, host)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	// Case 1: Callback enqueued while UI loop is delayed; deadline expires before UI drains a.updates.
	err = a.RequestDaemonShutdown(false, 40*time.Millisecond)
	var tmo *DaemonShutdownTimeoutError
	if !errors.As(err, &tmo) {
		t.Fatalf("expected DaemonShutdownTimeoutError while UI delayed, got %v", err)
	}

	// Now drain all queued callbacks on the UI loop; expired shutdown request MUST be a no-op.
	drained := 0
	for {
		select {
		case f := <-a.updates:
			f()
			drained++
		default:
			goto checked
		}
	}
checked:
	if drained == 0 {
		t.Fatal("expected queued shutdown callback to have been enqueued and drained")
	}
	if a.quit || a.ctx.Err() != nil {
		t.Fatalf("expired queued shutdown callback must not quit daemon (quit=%v ctxErr=%v)", a.quit, a.ctx.Err())
	}

	// Case 2: Enqueue itself shares the same deadline when a.updates is completely full.
	for range cap(a.updates) {
		a.updates <- func() {}
	}
	start := time.Now()
	err = a.RequestDaemonShutdown(false, 40*time.Millisecond)
	elapsed := time.Since(start)
	if !errors.As(err, &tmo) {
		t.Fatalf("expected DaemonShutdownTimeoutError when updates queue is full, got %v", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("enqueue timeout blocked too long: %v", elapsed)
	}
	for range cap(a.updates) {
		f := <-a.updates
		f()
	}
	if a.quit {
		t.Fatal("full-queue timed-out shutdown must not quit daemon")
	}
}

type blockingFiniScreen struct {
	tcell.Screen
	entered chan struct{}
	release chan struct{}
}

func (s *blockingFiniScreen) Fini() {
	close(s.entered)
	<-s.release
	s.Screen.Fini()
}

func TestDaemonRequestShutdownInProgressDistinctFromTimeout(t *testing.T) {
	root := t.TempDir()
	host := &DaemonHost{
		SelfID:     "inp00001",
		AttachCh:   make(chan AttachEvent, 2),
		ShutdownCh: make(chan struct{}),
	}
	a, err := NewDaemon(config.Default(), root, host)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	baseScreen := newMockScreen(t, 100, 30)
	entered := make(chan struct{})
	release := make(chan struct{})
	slow := &blockingFiniScreen{Screen: baseScreen, entered: entered, release: release}
	a.attachClient(AttachEvent{Screen: slow, Handle: &stubClientHandle{}, TargetDir: root})

	stopPump := make(chan struct{})
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		for {
			select {
			case <-stopPump:
				return
			case f := <-a.updates:
				f()
			}
		}
	}()
	defer func() {
		close(stopPump)
		<-pumpDone
	}()

	errCh := make(chan error, 1)
	go func() {
		errCh <- a.RequestDaemonShutdown(false, 50*time.Millisecond)
	}()

	// Wait until shutdownFromDaemon has committed and entered slow Fini().
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for shutdown to commit")
	}

	// First request MUST return nil immediately upon commit, BEFORE slow Fini() unblocks.
	select {
	case reqErr := <-errCh:
		if reqErr != nil {
			t.Fatalf("expected committed shutdown to reply nil immediately before slow Fini finishes, got %v", reqErr)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for committed RequestDaemonShutdown to return")
	}

	// While slow Fini() is STILL blocked, a concurrent shutdown request must report
	// DaemonShutdownInProgressError immediately (NOT timeout and NOT refusal).
	var inProg *DaemonShutdownInProgressError
	if err := a.RequestDaemonShutdown(false, 50*time.Millisecond); !errors.As(err, &inProg) {
		t.Fatalf("expected DaemonShutdownInProgressError while slow teardown is in progress, got %v", err)
	}

	close(release)
}

func TestDaemonManageModalProtectsUnsavedChanges(t *testing.T) {
	root := t.TempDir()
	otherDirty := t.TempDir()
	otherRacy := t.TempDir()
	otherLegacy := t.TempDir()
	var killCalls []struct {
		id    string
		force bool
	}
	var mu sync.Mutex
	host := &DaemonHost{
		SelfID:     "self0001",
		AttachCh:   make(chan AttachEvent, 2),
		ShutdownCh: make(chan struct{}),
		ListDaemons: func() ([]DaemonInfo, error) {
			return []DaemonInfo{
				{ID: "dirty001", PID: 1001, Root: otherDirty, OpenDocs: 1, DirtyDocs: 2, SafeShutdown: true},
				{ID: "racy0001", PID: 1002, Root: otherRacy, OpenDocs: 1, DirtyDocs: 0, SafeShutdown: true},
				{ID: "old00001", PID: 1003, Root: otherLegacy, OpenDocs: 1, DirtyDocs: 1, SafeShutdown: false},
			}, nil
		},
		KillDaemon: func(id string, force bool) error {
			mu.Lock()
			killCalls = append(killCalls, struct {
				id    string
				force bool
			}{id: id, force: force})
			mu.Unlock()
			if id == "racy0001" && !force {
				return &DaemonUnsavedError{Root: otherRacy, DirtyDocs: 1}
			}
			return nil
		},
	}
	a, err := NewDaemon(config.Default(), root, host)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	// Dirty daemon immediately opens warning modal with Cancel as safe default.
	a.manageBackgroundDaemons()
	if a.modal == nil || a.modal.Title != "Background Daemons" {
		t.Fatalf("expected Background Daemons modal, got %+v", a.modal)
	}
	a.modal.Selected = 0
	a.modalAccept()
	if a.modal == nil || !strings.HasPrefix(a.modal.Title, "Unsaved changes in ") {
		t.Fatalf("expected unsaved warning modal for dirty daemon, got %+v", a.modal)
	}
	if len(a.modal.Items) != 2 || a.modal.Items[0].Label != "Cancel" || a.modal.Selected != 0 {
		t.Fatalf("expected Cancel selected by default, got selected=%d items=%+v", a.modal.Selected, a.modal.Items)
	}
	// Choosing Force stop invokes KillDaemon(dirty001, true).
	a.modal.Selected = 1
	a.modalAccept()
	ok := drainUpdates(a, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(killCalls) == 1
	})
	if !ok || killCalls[0].id != "dirty001" || !killCalls[0].force {
		t.Fatalf("expected forced kill for dirty001, got %+v", killCalls)
	}

	// Clean-looking daemon that gained unsaved changes escalates to force confirmation instead of force killing.
	a.manageBackgroundDaemons()
	a.modal.Selected = 1
	a.modalAccept()
	if a.modal == nil || !strings.HasPrefix(a.modal.Title, "Stop background daemon") {
		t.Fatalf("expected standard stop modal for clean daemon, got %+v", a.modal)
	}
	a.modal.Selected = 0 // Stop daemon (force=false)
	a.modalAccept()
	ok = drainUpdates(a, time.Second, func() bool {
		return a.modal != nil && strings.HasPrefix(a.modal.Title, "Unsaved changes in ")
	})
	if !ok {
		t.Fatalf("expected refused non-force stop to escalate to unsaved warning modal, got %+v", a.modal)
	}
	mu.Lock()
	gotRacy := killCalls[1]
	mu.Unlock()
	if gotRacy.id != "racy0001" || gotRacy.force {
		t.Fatalf("expected initial non-force stop attempt for racy0001, got %+v", gotRacy)
	}

	// Older daemon lacking SafeShutdown immediately prompts explicit force stop with Cancel default.
	a.manageBackgroundDaemons()
	a.modal.Selected = 2
	a.modalAccept()
	if a.modal == nil || !strings.HasPrefix(a.modal.Title, "Force stop older daemon ") || a.modal.Selected != 0 || a.modal.Items[0].Label != "Cancel" {
		t.Fatalf("expected explicit force-stop warning modal for legacy daemon, got %+v", a.modal)
	}
}

func TestDaemonAttachPreservesTrailingSpaceFilename(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows Win32 paths strip trailing spaces from filenames")
	}
	root := t.TempDir()
	plain := filepath.Join(root, "trailing.txt")
	spaced := filepath.Join(root, "trailing.txt ")
	if err := os.WriteFile(plain, []byte("plain content\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spaced, []byte("spaced content\n"), 0644); err != nil {
		t.Fatal(err)
	}

	host := &DaemonHost{
		SelfID:     "spc00001",
		AttachCh:   make(chan AttachEvent, 2),
		ShutdownCh: make(chan struct{}),
	}
	a, err := NewDaemon(config.Default(), root, host)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	s1 := newMockScreen(t, 110, 24)
	a.attachClient(AttachEvent{
		Screen:     s1,
		Handle:     &stubClientHandle{},
		TargetDir:  root,
		TargetFile: spaced,
	})
	wantSpaced := canonicalFSPath(spaced)
	if a.view().Doc.Path != wantSpaced {
		t.Fatalf("opened wrong file: got %q want %q", a.view().Doc.Path, wantSpaced)
	}
	if got := a.view().Doc.Buffer.String(); got != "spaced content\n" {
		t.Fatalf("expected spaced content, got %q", got)
	}

	a.view().Insert("updated ")
	a.changed(a.view().Doc)
	a.save(a.view().Doc, nil)

	spacedDisk, err := os.ReadFile(spaced)
	if err != nil {
		t.Fatal(err)
	}
	plainDisk, err := os.ReadFile(plain)
	if err != nil {
		t.Fatal(err)
	}
	if string(spacedDisk) != "updated spaced content\n" {
		t.Fatalf("expected trailing-space file saved, got %q", string(spacedDisk))
	}
	if string(plainDisk) != "plain content\n" {
		t.Fatalf("plain file was clobbered: got %q", string(plainDisk))
	}
}
