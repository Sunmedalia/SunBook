package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/color"
	"sunbook/internal/clipboard"
	"sunbook/internal/config"
	"sunbook/internal/terminal"
)

// DaemonShutdownTimeoutError indicates a shutdown check timed out before the
// UI loop started shutting down; the daemon remains alive.
type DaemonShutdownTimeoutError struct{}

func (e *DaemonShutdownTimeoutError) Error() string {
	return "timed out waiting for workspace shutdown check"
}

// DaemonShutdownInProgressError indicates shutdown already committed on the UI
// loop and is actively finishing teardown.
type DaemonShutdownInProgressError struct{}

func (e *DaemonShutdownInProgressError) Error() string {
	return "workspace daemon shutdown already in progress"
}

// DaemonForceRequiredError indicates an explicit force stop is required (e.g.
// an older daemon that lacks unsaved-change checks).
type DaemonForceRequiredError struct {
	Root    string
	Message string
}

func (e *DaemonForceRequiredError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "explicit force stop required"
}

// DaemonBusyError is returned when an idle-only daemon shutdown is refused
// because a client terminal is attached or shell terminals are still running.
type DaemonBusyError struct {
	Root               string
	Attached           bool
	Terminals          int
	ActiveAgents       int
	PendingPermissions int
}

func (e *DaemonBusyError) Error() string {
	var reasons []string
	if e.Attached {
		reasons = append(reasons, "client terminal is currently attached")
	}
	if e.Terminals > 0 {
		unit := "terminals"
		if e.Terminals == 1 {
			unit = "terminal"
		}
		reasons = append(reasons, fmt.Sprintf("%d running %s", e.Terminals, unit))
	}
	if e.ActiveAgents > 0 {
		reasons = append(reasons, fmt.Sprintf("%d active ACP agent(s)", e.ActiveAgents))
	}
	if e.PendingPermissions > 0 {
		reasons = append(reasons, fmt.Sprintf("%d pending ACP permission(s)", e.PendingPermissions))
	}
	detail := strings.Join(reasons, " and ")
	if detail == "" {
		detail = "session is active"
	}
	if e.Root != "" {
		return fmt.Sprintf("cannot stop active daemon for %s: %s", e.Root, detail)
	}
	return "cannot stop active daemon: " + detail
}

// DaemonUnsavedError is returned when a daemon shutdown is refused because
// one or more open documents have unsaved edits.
type DaemonUnsavedError struct {
	Root      string
	DirtyDocs int
	Files     []string
}

func (e *DaemonUnsavedError) Error() string {
	unit := "files"
	if e.DirtyDocs == 1 {
		unit = "file"
	}
	detail := ""
	if len(e.Files) > 0 {
		shown := e.Files
		more := 0
		if len(shown) > 3 {
			more = len(shown) - 3
			shown = shown[:3]
		}
		detail = " (" + strings.Join(shown, ", ")
		if more > 0 {
			detail += fmt.Sprintf(" +%d more", more)
		}
		detail += ")"
	}
	if e.Root != "" {
		return fmt.Sprintf("cannot stop daemon for %s: %d unsaved %s%s; reattach to save or retry with --force", e.Root, e.DirtyDocs, unit, detail)
	}
	return fmt.Sprintf("cannot stop daemon: %d unsaved %s%s; reattach to save or retry with --force", e.DirtyDocs, unit, detail)
}

func canonicalFSPath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	path = filepath.Clean(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(real)
	}
	cur := path
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return path
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return filepath.Clean(real)
		}
	}
}

// DaemonClientHandle allows App to configure detach notices and write deadlines
// on an attached remote client without importing internal/daemon.
type DaemonClientHandle interface {
	SetDetachNotice(reason, message string, exitCode int)
	SetWriteDeadline(t time.Time) error
	Disconnected() <-chan struct{}
}

// AttachEvent delivers a newly initialized remote screen to App's event loop.
type AttachEvent struct {
	Screen        tcell.Screen
	RequestColors func()
	Handle        DaemonClientHandle
	TargetDir     string
	TargetFile    string
	ToolEnv       map[string]string
	Multiplexer   string
}

// DaemonSnapshot summarizes live workspace state reported to the daemon server.
type DaemonSnapshot struct {
	Root               string
	Attached           bool
	OpenDocs           int
	DirtyDocs          int
	Terminals          int
	ActiveAgents       int
	PendingPermissions int
	PendingReviews     int
}

// DaemonInfo describes a running background daemon for UI management dialogs.
type DaemonInfo struct {
	ID                 string
	PID                int
	Root               string
	Version            string
	Attached           bool
	OpenDocs           int
	DirtyDocs          int
	Terminals          int
	ActiveAgents       int
	PendingPermissions int
	PendingReviews     int
	StartedAt          time.Time
	SafeShutdown       bool
	IdleShutdown       bool
}

// DaemonHost connects App to a background daemon server. When nil, App runs in
// standalone foreground mode.
type DaemonHost struct {
	SelfID              string
	AttachCh            <-chan AttachEvent
	ReloadConfigCh      <-chan struct{}
	ShutdownCh          <-chan struct{}
	OnStateChange       func(DaemonSnapshot)
	OnShutdownBegin     func()
	NotifyConfigChanged func(context.Context)
	ListDaemons         func() ([]DaemonInfo, error)
	KillDaemon          func(id string, force bool) error
	StopIdleDaemon      func(id string) error
}

// NewDaemon constructs an App backed by a lightweight detached screen, ready to
// accept remote client attachments over host.
func NewDaemon(cfg config.Config, path string, host *DaemonHost) (*App, error) {
	ds := newDetachedScreen(110, 32)
	a, err := New(ds, cfg, path)
	if err != nil {
		return nil, err
	}
	a.detachedScreen = ds
	a.daemon = host
	a.attached = false
	a.syncDaemonState(true)
	return a, nil
}

func (a *App) isDetached() bool {
	return a.daemon != nil && !a.attached
}

func (a *App) daemonSnapshot() DaemonSnapshot {
	dirty := 0
	for _, d := range a.docs {
		if d != nil && d.Dirty() {
			dirty++
		}
	}
	terms := 0
	for _, t := range a.terminals {
		if t != nil && !t.closed && !t.exited {
			terms++
		}
	}
	root := a.root
	if a.isRemote() {
		root = a.localRoot
	}
	return DaemonSnapshot{
		Root:               root,
		Attached:           a.attached,
		OpenDocs:           len(a.docs),
		DirtyDocs:          dirty,
		Terminals:          terms,
		ActiveAgents:       a.acpActiveCount(),
		PendingPermissions: a.acpPendingPermissionCount(),
		PendingReviews:     a.reviewSummary().PendingFiles,
	}
}

func (a *App) syncDaemonState(force bool) {
	if a.daemon == nil || a.daemon.OnStateChange == nil {
		return
	}
	snap := a.daemonSnapshot()
	if !force && snap == a.lastDaemonSnap {
		return
	}
	a.lastDaemonSnap = snap
	a.daemon.OnStateChange(snap)
}

func (a *App) attachClient(ev AttachEvent) {
	if ev.Screen == nil {
		return
	}
	if a.attached && a.screen != nil && a.screen != a.detachedScreen {
		a.releaseAttachedScreen("takeover", "SunBook detached: session opened in another terminal", 0, true)
	}
	wasAttachedBefore := a.hasEverAttached
	a.hasEverAttached = true
	a.screen = ev.Screen
	a.windowFocused = true
	a.attached = true
	a.clientGen++
	a.clientHandle = ev.Handle
	a.clientMultiplexer = clipboard.ParseMultiplexer(ev.Multiplexer)
	a.inPaste = false
	a.pasteBuf.Reset()
	a.tabDrag = nil
	a.scrollDrag = nil
	a.dragDivider = nil
	a.hoverDivider = nil
	a.copySheet = nil
	a.copySheetAutoSeq++
	a.copySheetNeedSync = false

	a.iconCaps = terminal.DetectCurrentIconCapabilities()
	a.themeColorCache = nil
	a.initTheme()

	if a.reloadConfigFromDiskWith(true, false, false) {
		a.refreshSettingsMouseCapture()
	} else if a.reloadMouseCaptureFromDisk(true) {
		a.refreshSettingsMouseCapture()
	}
	a.applyMouseCapture()
	a.screen.EnablePaste()
	a.screen.EnableFocus()
	a.lastCursorStyle = tcell.CursorStyleSteadyBar
	a.screen.SetCursorStyle(a.lastCursorStyle)
	a.screen.SetStyle(a.base)
	a.updateWindowTitle()
	if ev.RequestColors != nil {
		ev.RequestColors()
	}

	// Dismiss a stale exit confirmation modal if the previous client disconnected while it was open.
	if a.modal != nil && a.modal.ExitPrompt {
		a.modal = nil
	}

	targetDir := canonicalFSPath(ev.TargetDir)
	targetFile := canonicalFSPath(ev.TargetFile)
	if a.isRemote() {
		if targetFile != "" || (targetDir != "" && targetDir != a.localRoot) {
			a.notify("SSH workspace is active. Disconnect to open local paths.")
		} else if wasAttachedBefore {
			a.notify("Reattached to " + filepath.Base(a.root))
		}
	} else {
		revealedSubdir := targetDir != "" && targetDir != a.root && a.revealSubdirectory(targetDir, targetFile == "")
		if targetFile != "" {
			a.showError(a.open(targetFile))
		}
		if revealedSubdir {
			a.notify("Attached to " + filepath.Base(a.root) + " · Explorer: " + a.directoryLabel(targetDir))
		} else if wasAttachedBefore {
			a.notify("Reattached to " + filepath.Base(a.root))
		}
	}

	a.nextDisk = time.Now().Add(2 * time.Second)
	if len(ev.ToolEnv) > 0 {
		if a.localToolResolver().SetClientEnv(ev.ToolEnv) && !a.isRemote() {
			a.retryMissingLanguageServers()
		}
	}
	a.checkFiles()
	a.refreshGit()
	a.refreshTerminalTheme()
	a.layout()
	a.resizeAllVisibleTerminals()
	a.screen.Sync()
	a.draw()
	a.repaint = false
	a.lastDraw = time.Now()
	a.syncDaemonState(true)
}

func (a *App) releaseAttachedScreen(reason, message string, exitCode int, async bool) {
	oldScreen := a.screen
	oldHandle := a.clientHandle
	if oldHandle != nil {
		oldHandle.SetDetachNotice(reason, message, exitCode)
		if async {
			_ = oldHandle.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
		} else {
			_ = oldHandle.SetWriteDeadline(time.Now().Add(1500 * time.Millisecond))
		}
	}
	if oldScreen != nil && oldScreen != a.detachedScreen {
		w, h := oldScreen.Size()
		if a.detachedScreen != nil && w > 0 && h > 0 {
			a.detachedScreen.SetSize(w, h)
		}
	}
	if a.detachedScreen != nil {
		a.screen = a.detachedScreen
	}
	a.attached = false
	a.clientGen++
	// Invalidate viewport snapshots from the last attached draw.
	a.highlightDrawFrame++
	a.windowFocused = false
	a.syncTerminalFocus()
	a.clientHandle = nil
	a.clientMultiplexer = clipboard.MultiplexerNone
	a.repaint = false
	a.inPaste = false
	a.pasteBuf.Reset()
	a.tabDrag = nil
	a.scrollDrag = nil
	a.dragDivider = nil
	a.hoverDivider = nil
	a.copySheet = nil
	a.copySheetAutoSeq++
	a.copySheetNeedSync = false
	if a.modal != nil && a.modal.ExitPrompt {
		a.modal = nil
	}
	if oldScreen == nil || oldScreen == a.detachedScreen {
		return
	}
	if async {
		go oldScreen.Fini()
	} else {
		oldScreen.Fini()
	}
}

func (a *App) detachClient(reason, message string, exitCode int, async bool) {
	a.releaseAttachedScreen(reason, message, exitCode, async)
	a.syncDaemonState(true)
}

func (a *App) detachIfClientDisconnected() bool {
	if a.daemon == nil || !a.attached || a.clientHandle == nil {
		return false
	}
	dis := a.clientHandle.Disconnected()
	if dis == nil {
		return false
	}
	select {
	case <-dis:
		a.detachClient("disconnect", "", 0, true)
		return true
	default:
		return false
	}
}

func (a *App) detachToBackground() {
	if a.daemon == nil {
		a.notify("Background daemon mode is disabled (started with --no-daemon)")
		return
	}
	msg := "SunBook kept running in background for " + a.root
	a.detachClient("background", msg, 0, false)
}

func (a *App) shutdownFromDaemon(message string) {
	a.shuttingDown.Store(true)
	a.quit = true
	if a.daemon != nil && a.daemon.OnShutdownBegin != nil {
		a.daemon.OnShutdownBegin()
	}
	_ = a.saveSession()
	if a.attached {
		a.detachClient("shutdown", message, 0, false)
	}
}

const (
	shutdownStatePending    int32 = 0
	shutdownStateExpired    int32 = 1
	shutdownStateRefused    int32 = 2
	shutdownStateCommitting int32 = 3
)

// RequestDaemonShutdown atomically checks for unsaved buffers on the UI event
// loop using a single deadline covering both enqueue and wait. Once shutdown
// commits, it marks shuttingDown, replies immediately (before any slow screen
// teardown runs), and lets the client wait for daemon process exit. If the
// deadline expires before commit, the queued callback is invalidated so it
// will never shut down the daemon later.
func (a *App) RequestDaemonShutdown(force bool, timeout time.Duration) error {
	return a.RequestDaemonShutdownWithOptions(force, false, timeout)
}

// RequestDaemonShutdownWithOptions atomically verifies shutdown preconditions
// on the UI event loop before committing exit. When idleOnly is true (and
// force is false), shutdown is also refused if a client terminal is attached
// or any embedded terminal session is still running.
func (a *App) RequestDaemonShutdownWithOptions(force, idleOnly bool, timeout time.Duration) error {
	if a.shuttingDown.Load() {
		return &DaemonShutdownInProgressError{}
	}
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var state atomic.Int32
	respCh := make(chan error, 1)
	check := func() {
		if state.Load() != shutdownStatePending {
			return
		}
		if a.quit || a.shuttingDown.Load() {
			if state.CompareAndSwap(shutdownStatePending, shutdownStateCommitting) {
				respCh <- &DaemonShutdownInProgressError{}
			}
			return
		}
		if !force {
			var dirty []string
			for _, d := range a.docs {
				if d != nil && d.Dirty() {
					dirty = append(dirty, d.Name())
				}
			}
			if len(dirty) > 0 {
				if state.CompareAndSwap(shutdownStatePending, shutdownStateRefused) {
					respCh <- &DaemonUnsavedError{
						Root:      a.root,
						DirtyDocs: len(dirty),
						Files:     dirty,
					}
				}
				return
			}
			if idleOnly {
				runningTerms := 0
				for _, t := range a.terminals {
					if t != nil && !t.closed && !t.exited {
						runningTerms++
					}
				}
				activeAgents := a.acpActiveCount()
				pendingPerms := a.acpPendingPermissionCount()
				if a.attached || runningTerms > 0 || activeAgents > 0 || pendingPerms > 0 {
					if state.CompareAndSwap(shutdownStatePending, shutdownStateRefused) {
						respCh <- &DaemonBusyError{
							Root:               a.root,
							Attached:           a.attached,
							Terminals:          runningTerms,
							ActiveAgents:       activeAgents,
							PendingPermissions: pendingPerms,
						}
					}
					return
				}
			}
		}
		if !state.CompareAndSwap(shutdownStatePending, shutdownStateCommitting) {
			return
		}
		// Mark shutdown committed and reply immediately before running slow
		// session save / screen teardown so the shutdown RPC never times out
		// while detaching a slow or stalled terminal.
		a.shuttingDown.Store(true)
		a.quit = true
		respCh <- nil
		a.shutdownFromDaemon("SunBook daemon stopped")
	}

	select {
	case a.updates <- check:
	case <-a.ctx.Done():
		return &DaemonShutdownInProgressError{}
	case <-timer.C:
		if a.shuttingDown.Load() {
			return &DaemonShutdownInProgressError{}
		}
		return &DaemonShutdownTimeoutError{}
	}

	select {
	case err := <-respCh:
		return err
	case <-a.ctx.Done():
		return &DaemonShutdownInProgressError{}
	case <-timer.C:
		if state.CompareAndSwap(shutdownStatePending, shutdownStateExpired) {
			if a.shuttingDown.Load() {
				return &DaemonShutdownInProgressError{}
			}
			return &DaemonShutdownTimeoutError{}
		}
		switch state.Load() {
		case shutdownStateRefused:
			return <-respCh
		case shutdownStateCommitting:
			select {
			case err := <-respCh:
				return err
			default:
				return &DaemonShutdownInProgressError{}
			}
		default:
			return &DaemonShutdownTimeoutError{}
		}
	}
}

func (a *App) daemonSessionSummary() string {
	snap := a.daemonSnapshot()
	filePart := fmt.Sprintf("%d open file", snap.OpenDocs)
	if snap.OpenDocs != 1 {
		filePart += "s"
	}
	if snap.DirtyDocs > 0 {
		filePart += fmt.Sprintf(" (%d unsaved)", snap.DirtyDocs)
	}
	parts := []string{filePart}
	if snap.Terminals > 0 {
		termPart := fmt.Sprintf("%d running terminal", snap.Terminals)
		if snap.Terminals != 1 {
			termPart += "s"
		}
		parts = append(parts, termPart)
	}
	if snap.ActiveAgents > 0 {
		agentPart := fmt.Sprintf("%d active ACP agent", snap.ActiveAgents)
		if snap.ActiveAgents != 1 {
			agentPart += "s"
		}
		parts = append(parts, agentPart)
	}
	if snap.PendingPermissions > 0 {
		parts = append(parts, fmt.Sprintf("%d pending permission(s)", snap.PendingPermissions))
	}
	if snap.PendingReviews > 0 {
		parts = append(parts, fmt.Sprintf("%d file(s) pending review", snap.PendingReviews))
	}
	return strings.Join(parts, " · ")
}

func (a *App) promptDaemonExit() {
	name := filepath.Base(a.root)
	if name == "" || name == "." {
		name = a.root
	}
	a.setModal(&modal{
		Title:      "Exit SunBook",
		AutoHeight: true,
		ExitPrompt: true,
		Body: []string{
			"Project: " + a.root,
			"Session: " + a.daemonSessionSummary(),
			"Keeping " + name + " in the background preserves open tabs, terminals, LSP, and active ACP agents.",
		},
		Items: []item{
			{
				Label:  "Keep in background",
				Detail: "Detach and keep session running for this project",
				Action: a.detachToBackground,
			},
			{
				Label:  "Quit completely",
				Detail: "Close session and stop background daemon",
				Action: a.confirmQuitDocuments,
			},
			{
				Label:  "Cancel",
				Detail: "Return to SunBook",
			},
		},
		Hint: "↑/↓ choose · Enter accepts · Esc cancels",
	})
}

func (a *App) revealSubdirectory(dir string, focusTree bool) bool {
	dir = canonicalFSPath(dir)
	if dir == "" || dir == a.root || !a.withinRoot(dir) {
		return false
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return false
	}
	if a.zen {
		a.zen = false
	}
	a.sidebar = true
	a.sidebarView = "Explorer"
	a.completion = nil
	a.treeQuery = ""
	a.treeQueryCursor = 0
	a.treeQueryOffset = 0
	a.expandAncestors(dir)
	a.treePath = dir
	a.newFileDir = dir
	a.treeRevealPath = dir
	if focusTree {
		a.focus = "tree"
	}
	a.scanTree()
	return true
}

func (a *App) scrollTreeToSelected() {
	if a.treeSelected < 0 || len(a.tree) == 0 {
		return
	}
	a.layout()
	available := max(1, a.sideRect.H-3)
	maxTop := max(0, len(a.tree)-available)
	a.treeTop = max(0, min(a.treeSelected-2, maxTop))
}

func (a *App) manageBackgroundDaemons() {
	if a.daemon == nil || a.daemon.ListDaemons == nil {
		a.notify("Background daemon mode is disabled (started with --no-daemon)")
		return
	}
	list, err := a.daemon.ListDaemons()
	if err != nil {
		a.showError(err)
		return
	}
	if len(list) == 0 {
		a.notify("No background daemons running")
		return
	}
	items := make([]item, 0, len(list))
	for _, info := range list {
		info := info
		state := "background"
		if info.ID == a.daemon.SelfID {
			state = "current"
		} else if info.Attached {
			state = "attached"
		}
		label := filepath.Base(info.Root)
		if label == "" || label == "." {
			label = info.Root
		}
		docsDetail := fmt.Sprintf("%d files", info.OpenDocs)
		if info.DirtyDocs > 0 {
			docsDetail = fmt.Sprintf("%d files (%d unsaved)", info.OpenDocs, info.DirtyDocs)
		}
		extra := ""
		if info.ActiveAgents > 0 {
			extra += fmt.Sprintf(" · %d agents", info.ActiveAgents)
		}
		if info.PendingPermissions > 0 {
			extra += fmt.Sprintf(" · %d perms", info.PendingPermissions)
		}
		if info.PendingReviews > 0 {
			extra += fmt.Sprintf(" · %d reviews", info.PendingReviews)
		}
		detail := fmt.Sprintf("%s · pid %d · %s · %d terms%s · %s", state, info.PID, docsDetail, info.Terminals, extra, info.Root)
		items = append(items, item{
			Label:  label,
			Detail: detail,
			Search: info.Root + " " + info.ID + " " + state,
			Action: func() {
				if info.ID == a.daemon.SelfID {
					a.promptDaemonExit()
					return
				}
				a.promptStopOtherDaemon(info, info.DirtyDocs > 0 || !info.SafeShutdown)
			},
		})
	}
	a.setModal(&modal{
		Title:        "Background Daemons",
		AutoHeight:   true,
		InputEnabled: true,
		Filter:       true,
		Placeholder:  "Filter running project daemons…",
		Items:        items,
		Hint:         "Enter manages daemon · Esc closes",
	})
}

func (a *App) promptStopOtherDaemon(info DaemonInfo, forcePrompt bool) {
	label := filepath.Base(info.Root)
	if label == "" || label == "." {
		label = info.Root
	}
	runStop := func(force bool) {
		if a.daemon == nil || a.daemon.KillDaemon == nil {
			return
		}
		go func() {
			killErr := a.daemon.KillDaemon(info.ID, force)
			a.post(func() {
				if killErr != nil {
					var ue *DaemonUnsavedError
					if !force && errors.As(killErr, &ue) {
						updated := info
						if ue.DirtyDocs > 0 {
							updated.DirtyDocs = ue.DirtyDocs
						}
						a.promptStopOtherDaemon(updated, true)
						return
					}
					var fe *DaemonForceRequiredError
					if !force && errors.As(killErr, &fe) {
						updated := info
						updated.SafeShutdown = false
						a.promptStopOtherDaemon(updated, true)
						return
					}
					a.showError(killErr)
					return
				}
				a.notify("Stopped background daemon for " + label)
			})
		}()
	}
	if forcePrompt {
		title := "Unsaved changes in " + label
		body := []string{"Project: " + info.Root}
		if !info.SafeShutdown {
			title = "Force stop older daemon " + label + "?"
			if info.DirtyDocs > 0 {
				unit := "files"
				if info.DirtyDocs == 1 {
					unit = "file"
				}
				body = append(body, fmt.Sprintf("This older daemon has %d unsaved %s and lacks safe-shutdown checks.", info.DirtyDocs, unit))
			} else {
				body = append(body, "This older daemon does not support unsaved-change checks on stop.")
			}
			body = append(body, "Reattach to this project to save drafts safely, or force stop to discard them.")
		} else {
			dirty := max(1, info.DirtyDocs)
			unit := "files"
			if dirty == 1 {
				unit = "file"
			}
			body = append(body,
				fmt.Sprintf("This background daemon has %d unsaved %s.", dirty, unit),
				"Force stopping will permanently discard those unsaved changes.",
			)
		}
		a.setModal(&modal{
			Title:      title,
			AutoHeight: true,
			Body:       body,
			Items: []item{
				{Label: "Cancel", Detail: "Keep daemon running in background"},
				{
					Label:  "Force stop (discard unsaved changes)",
					Detail: info.Root,
					Action: func() { runStop(true) },
				},
			},
			Hint: "↑/↓ choose · Enter accepts · Esc cancels",
		})
		return
	}
	a.choose("Stop background daemon for "+label+"?", []item{
		{
			Label:  "Stop daemon",
			Detail: info.Root,
			Action: func() { runStop(false) },
		},
		{Label: "Cancel"},
	})
}

// detachedScreen is a minimal no-op tcell.Screen used while the daemon has no
// client terminal attached. It preserves the last known viewport size so layout
// and embedded PTYs remain stable and never spin the event loop.
type detachedScreen struct {
	w, h int
}

func newDetachedScreen(w, h int) *detachedScreen {
	if w <= 0 {
		w = 110
	}
	if h <= 0 {
		h = 32
	}
	return &detachedScreen{w: w, h: h}
}

func (s *detachedScreen) Init() error                                      { return nil }
func (s *detachedScreen) Fini()                                            {}
func (s *detachedScreen) Clear()                                           {}
func (s *detachedScreen) Fill(rune, tcell.Style)                           {}
func (s *detachedScreen) FillArea(int, int, int, int, rune, tcell.Style)   {}
func (s *detachedScreen) Put(int, int, string, tcell.Style) (string, int)  { return "", 0 }
func (s *detachedScreen) PutStr(int, int, string)                          {}
func (s *detachedScreen) PutStrStyled(int, int, string, tcell.Style)       {}
func (s *detachedScreen) Get(int, int) (string, tcell.Style, int)          { return " ", tcell.StyleDefault, 1 }
func (s *detachedScreen) SetContent(int, int, rune, []rune, tcell.Style)   {}
func (s *detachedScreen) SetStyle(tcell.Style)                             {}
func (s *detachedScreen) ShowCursor(int, int)                              {}
func (s *detachedScreen) HideCursor()                                      {}
func (s *detachedScreen) SetCursorStyle(tcell.CursorStyle, ...color.Color) {}
func (s *detachedScreen) Size() (int, int)                                 { return s.w, s.h }
func (s *detachedScreen) EventQ() chan tcell.Event                         { return nil }
func (s *detachedScreen) EnableMouse(...tcell.MouseFlags)                  {}
func (s *detachedScreen) DisableMouse()                                    {}
func (s *detachedScreen) EnablePaste()                                     {}
func (s *detachedScreen) DisablePaste()                                    {}
func (s *detachedScreen) EnableFocus()                                     {}
func (s *detachedScreen) DisableFocus()                                    {}
func (s *detachedScreen) Colors() int                                      { return 256 }
func (s *detachedScreen) Show()                                            {}
func (s *detachedScreen) Sync()                                            {}
func (s *detachedScreen) CharacterSet() string                             { return "UTF-8" }
func (s *detachedScreen) RegisterRuneFallback(rune, string)                {}
func (s *detachedScreen) UnregisterRuneFallback(rune)                      {}
func (s *detachedScreen) Resize(int, int, int, int)                        {}
func (s *detachedScreen) Suspend() error                                   { return nil }
func (s *detachedScreen) Resume() error                                    { return nil }
func (s *detachedScreen) Beep() error                                      { return nil }
func (s *detachedScreen) SetSize(w, h int) {
	if w > 0 && h > 0 {
		s.w, s.h = w, h
	}
}
func (s *detachedScreen) LockRegion(int, int, int, int, bool) {}
func (s *detachedScreen) Tty() (tcell.Tty, bool)              { return nil, false }
func (s *detachedScreen) SetTitle(string)                     {}
func (s *detachedScreen) SetClipboard([]byte)                 {}
func (s *detachedScreen) GetClipboard()                       {}
func (s *detachedScreen) HasClipboard() bool                  { return false }
func (s *detachedScreen) ShowNotification(string, string)     {}
func (s *detachedScreen) KeyboardProtocol() tcell.KeyProtocol { return tcell.LegacyKeyboard }
func (s *detachedScreen) Terminal() (string, string)          { return "detached", "" }
