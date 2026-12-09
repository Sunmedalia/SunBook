package sshclient

import (
	"context"
	"encoding/json"
	"errors"
	stdpath "path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/workspace"
)

const defaultRemoteWatchSyncDebounce = 50 * time.Millisecond

// RemoteWatcher implements workspace.Watcher and workspace.SpecWatcher over a
// RemoteBackend's Stream 0 JSON-RPC channel (watch.sync / watch.close / watch.events).
//
// SyncDirs and SyncSpec are strictly non-blocking so the UI event loop never
// stalls on SSH RTTs. Across automatic or manual reconnects, RemoteWatcher
// automatically re-pushes the latest watch set and emits a synthetic Overflow
// batch to reconcile changes that occurred while disconnected.
type RemoteWatcher struct {
	rb           *RemoteBackend
	watcherID    uint64
	syncDebounce time.Duration
	ctx          context.Context
	cancel       context.CancelFunc

	events   chan workspace.WatchBatch
	syncWake chan struct{}
	done     chan struct{}
	wg       sync.WaitGroup

	sendMu       sync.Mutex
	eventsClosed bool

	mu             sync.Mutex
	closed         bool
	unsupported    bool
	conn           *jsonrpc2.Conn
	connGen        uint64
	hasDesired     bool
	desired        workspace.WatchSyncSpec
	immediate      bool
	hasSynced      bool
	syncedGen      uint64
	syncedSpec     workspace.WatchSyncSpec
	syncSeq        uint64
	sentSyncConn   *jsonrpc2.Conn
	sentSyncID     uint64
	watched        int
	degraded       bool
	gitDirs        []string
	statusListener func(workspace.WatcherStatus)
}

func newRemoteWatcher(rb *RemoteBackend, watcherID uint64, conn *jsonrpc2.Conn, connGen uint64, debounce time.Duration) *RemoteWatcher {
	if debounce <= 0 {
		debounce = defaultRemoteWatchSyncDebounce
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &RemoteWatcher{
		rb:           rb,
		watcherID:    watcherID,
		syncDebounce: debounce,
		ctx:          ctx,
		cancel:       cancel,
		events:       make(chan workspace.WatchBatch, 32),
		syncWake:     make(chan struct{}, 1),
		done:         make(chan struct{}),
		conn:         conn,
		connGen:      connGen,
		degraded:     true, // Remains degraded until the initial watch.sync succeeds.
	}
	w.wg.Add(1)
	go w.syncLoop()
	return w
}

// Events returns the debounced remote WatchBatch stream.
func (w *RemoteWatcher) Events() <-chan workspace.WatchBatch {
	if w == nil {
		return nil
	}
	return w.events
}

// SetStatusListener installs a callback invoked whenever remote watch health,
// support status, or host-resolved Git metadata directories change.
func (w *RemoteWatcher) SetStatusListener(fn func(workspace.WatcherStatus)) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.statusListener = fn
	w.mu.Unlock()
}

// SyncDirs schedules an asynchronous watch.sync for a flat directory list.
func (w *RemoteWatcher) SyncDirs(dirs []string) (int, bool) {
	return w.SyncSpec(workspace.WatchSyncSpec{Dirs: dirs})
}

// SyncSpec schedules a non-blocking, coalesced watch.sync preserving Tier 1/2/3
// priority ordering and server-side Git metadata directory resolution.
func (w *RemoteWatcher) SyncSpec(spec workspace.WatchSyncSpec) (int, bool) {
	if w == nil {
		return 0, true
	}
	norm := normalizeWatchSpec(spec)

	w.mu.Lock()
	if w.closed || w.unsupported {
		w.mu.Unlock()
		return 0, true
	}
	w.desired = norm
	w.hasDesired = true
	watched := w.watched
	degraded := w.degraded
	w.mu.Unlock()

	w.wakeSync()
	return watched, degraded
}

// Close tears down the remote watcher, sends a best-effort watch.close RPC to
// free remote OS handles immediately (including when an initial watch.sync was
// already dispatched but not yet acknowledged), and closes the Events channel.
func (w *RemoteWatcher) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	close(w.done)
	w.cancel()
	w.mu.Unlock()

	w.rb.detachWatcher(w)
	w.wg.Wait()
	w.closeEvents()

	w.mu.Lock()
	closeConn := w.sentSyncConn
	closeSyncID := w.sentSyncID
	if closeConn == nil && w.hasSynced {
		closeConn = w.conn
		closeSyncID = w.syncSeq
	}
	watcherID := w.watcherID
	unsupported := w.unsupported
	w.mu.Unlock()

	if closeConn != nil && !unsupported {
		select {
		case <-closeConn.DisconnectNotify():
		default:
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			_ = rpcOnConn(ctx, closeConn, protocol.MethodWatchClose, protocol.WatchCloseParams{
				WatcherID: watcherID,
				SyncID:    closeSyncID,
			}, nil)
			cancel()
		}
	}
	return nil
}

func (w *RemoteWatcher) wakeSync() {
	select {
	case w.syncWake <- struct{}{}:
	default:
	}
}

func (w *RemoteWatcher) closeEvents() {
	w.sendMu.Lock()
	if !w.eventsClosed {
		w.eventsClosed = true
		close(w.events)
	}
	w.sendMu.Unlock()
}

func (w *RemoteWatcher) pushBatch(batch workspace.WatchBatch) {
	w.sendMu.Lock()
	defer w.sendMu.Unlock()
	if w.eventsClosed {
		return
	}
	select {
	case w.events <- batch:
		return
	default:
	}
	// Channel full: drop an older queued batch and enqueue an Overflow signal so
	// the UI always performs a full reconciliation without stalling the RPC reader.
	select {
	case <-w.events:
	default:
	}
	select {
	case w.events <- workspace.WatchBatch{Overflow: true}:
	default:
	}
}

func (w *RemoteWatcher) onTransportLost(lostGen uint64) {
	w.mu.Lock()
	if w.closed || w.connGen != lostGen {
		w.mu.Unlock()
		return
	}
	w.conn = nil
	wasDegraded := w.degraded
	w.degraded = true
	status := workspace.WatcherStatus{
		Watched:     w.watched,
		Degraded:    true,
		Unsupported: w.unsupported,
		GitDirs:     append([]string(nil), w.gitDirs...),
	}
	listener := w.statusListener
	w.mu.Unlock()

	if !wasDegraded && listener != nil {
		listener(status)
	}
}

func (w *RemoteWatcher) onTransportConnected(connGen uint64, conn *jsonrpc2.Conn, caps map[string]bool) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.conn = conn
	w.connGen = connGen
	if !caps[protocol.CapWatchV1] {
		w.unsupported = true
		w.degraded = true
		listener := w.statusListener
		w.mu.Unlock()
		if listener != nil {
			listener(workspace.WatcherStatus{Degraded: true, Unsupported: true})
		}
		w.wakeSync()
		return
	}
	w.unsupported = false
	needSync := w.hasDesired
	if needSync {
		w.immediate = true
	}
	w.mu.Unlock()

	if needSync {
		w.wakeSync()
	}
}

func (w *RemoteWatcher) handleNotification(conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req == nil || req.Params == nil {
		return
	}
	w.mu.Lock()
	if w.closed || w.unsupported || w.conn == nil || w.conn != conn {
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()

	var note protocol.WatchEventsNotification
	if err := json.Unmarshal(*req.Params, &note); err != nil {
		return
	}

	var notifyStatus *workspace.WatcherStatus
	var listener func(workspace.WatcherStatus)
	w.mu.Lock()
	if w.closed || w.conn != conn {
		w.mu.Unlock()
		return
	}
	if note.Degraded != w.degraded {
		w.degraded = note.Degraded
		st := workspace.WatcherStatus{
			Watched:     w.watched,
			Degraded:    w.degraded,
			Unsupported: w.unsupported,
			GitDirs:     append([]string(nil), w.gitDirs...),
		}
		notifyStatus = &st
		listener = w.statusListener
	}
	w.mu.Unlock()

	if notifyStatus != nil && listener != nil {
		listener(*notifyStatus)
	}

	batch := workspace.WatchBatch{Overflow: note.Overflow}
	if !note.Overflow && len(note.Events) > 0 {
		batch.Events = make([]workspace.WatchEvent, 0, len(note.Events))
		for _, ev := range note.Events {
			if ev.Path == "" || ev.Op == 0 {
				continue
			}
			batch.Events = append(batch.Events, workspace.WatchEvent{
				Path: stdpath.Clean(ev.Path),
				Op:   ev.Op,
				Kind: ev.Kind,
			})
		}
		if len(batch.Events) == 0 {
			return
		}
	}
	w.pushBatch(batch)
}

func (w *RemoteWatcher) syncLoop() {
	defer w.wg.Done()

	for {
		select {
		case <-w.done:
			return
		case <-w.syncWake:
		}

		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			return
		}
		if w.unsupported {
			w.mu.Unlock()
			w.closeEvents()
			return
		}
		immediate := w.immediate
		w.mu.Unlock()

		if !immediate && w.syncDebounce > 0 {
			timer := time.NewTimer(w.syncDebounce)
			select {
			case <-w.done:
				timer.Stop()
				return
			case <-timer.C:
			}
		}

		// Drain any coalesced wakeups received during the debounce window.
		select {
		case <-w.syncWake:
		default:
		}

		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			return
		}
		if w.unsupported {
			w.mu.Unlock()
			w.closeEvents()
			return
		}
		conn := w.conn
		connGen := w.connGen
		hasDesired := w.hasDesired
		desired := cloneWatchSpec(w.desired)
		w.immediate = false
		if !hasDesired || conn == nil {
			w.mu.Unlock()
			continue
		}
		if w.hasSynced && w.syncedGen == connGen && watchSpecsEqual(w.syncedSpec, desired) {
			w.mu.Unlock()
			continue
		}
		w.syncSeq++
		syncID := w.syncSeq
		watcherID := w.watcherID
		w.sentSyncConn = conn
		w.sentSyncID = syncID
		w.mu.Unlock()

		rpcCtx, cancel := context.WithTimeout(w.ctx, 10*time.Second)
		var res protocol.WatchSyncResult
		err := rpcOnConn(rpcCtx, conn, protocol.MethodWatchSync, protocol.WatchSyncParams{
			WatcherID:    watcherID,
			SyncID:       syncID,
			PriorityDirs: desired.PriorityDirs,
			GitRoot:      desired.GitRoot,
			Dirs:         desired.Dirs,
		}, &res)
		cancel()

		if err != nil {
			if errors.Is(err, workspace.ErrUnsupported) {
				if w.rb.logs != nil {
					w.rb.logs.Add("Remote server does not support watch.sync; falling back to remote polling")
				}
				w.mu.Lock()
				w.unsupported = true
				w.degraded = true
				listener := w.statusListener
				w.mu.Unlock()
				if listener != nil {
					listener(workspace.WatcherStatus{Degraded: true, Unsupported: true})
				}
				w.rb.detachWatcher(w)
				w.closeEvents()
				return
			}
			w.mu.Lock()
			if !w.closed && w.connGen == connGen {
				w.degraded = true
				st := workspace.WatcherStatus{
					Watched:  w.watched,
					Degraded: true,
					GitDirs:  append([]string(nil), w.gitDirs...),
				}
				listener := w.statusListener
				w.mu.Unlock()
				if listener != nil {
					listener(st)
				}
			} else {
				w.mu.Unlock()
			}
			continue
		}

		w.mu.Lock()
		if w.closed || w.connGen != connGen {
			w.mu.Unlock()
			continue
		}
		reconcile := w.hasSynced && w.syncedGen != 0 && w.syncedGen != connGen
		w.hasSynced = true
		w.syncedGen = connGen
		w.syncedSpec = desired
		w.watched = res.Watched
		w.degraded = res.Degraded
		w.gitDirs = normalizePOSIXList(res.GitDirs)
		status := workspace.WatcherStatus{
			Watched:  w.watched,
			Degraded: w.degraded,
			GitDirs:  append([]string(nil), w.gitDirs...),
		}
		listener := w.statusListener
		morePending := !watchSpecsEqual(w.desired, desired)
		w.mu.Unlock()

		if listener != nil {
			listener(status)
		}
		if reconcile {
			w.pushBatch(workspace.WatchBatch{Overflow: true})
		}
		if morePending {
			w.wakeSync()
		}
	}
}

func normalizePOSIXList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		clean := stdpath.Clean(s)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func normalizeWatchSpec(spec workspace.WatchSyncSpec) workspace.WatchSyncSpec {
	gitRoot := strings.TrimSpace(spec.GitRoot)
	if gitRoot != "" {
		gitRoot = stdpath.Clean(gitRoot)
	}
	return workspace.WatchSyncSpec{
		PriorityDirs: normalizePOSIXList(spec.PriorityDirs),
		GitRoot:      gitRoot,
		Dirs:         normalizePOSIXList(spec.Dirs),
	}
}

func cloneWatchSpec(spec workspace.WatchSyncSpec) workspace.WatchSyncSpec {
	return workspace.WatchSyncSpec{
		PriorityDirs: append([]string(nil), spec.PriorityDirs...),
		GitRoot:      spec.GitRoot,
		Dirs:         append([]string(nil), spec.Dirs...),
	}
}

func watchSpecsEqual(a, b workspace.WatchSyncSpec) bool {
	return a.GitRoot == b.GitRoot &&
		slices.Equal(a.PriorityDirs, b.PriorityDirs) &&
		slices.Equal(a.Dirs, b.Dirs)
}
