package server

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"sunbook/internal/remote/protocol"
	"sunbook/internal/workspace"
)

const (
	maxWatchSyncInputDirs   = 4096
	remoteWatchDebounce     = 150 * time.Millisecond
	remoteWatchMinFlushGap  = 200 * time.Millisecond
	remoteWatchMaxBatchSize = 256
	remoteWatchMaxBytesSec  = 128 * 1024
)

func serverDefaultMaxWatchedDirs() int {
	if runtime.GOOS == "darwin" {
		return 512
	}
	return 2048
}

type watchOptions struct {
	maxDirs     int
	debounce    time.Duration
	minFlushGap time.Duration
	maxBatch    int
	maxBytesSec int
}

func defaultWatchOptions() watchOptions {
	return watchOptions{
		maxDirs:     serverDefaultMaxWatchedDirs(),
		debounce:    remoteWatchDebounce,
		minFlushGap: remoteWatchMinFlushGap,
		maxBatch:    remoteWatchMaxBatchSize,
		maxBytesSec: remoteWatchMaxBytesSec,
	}
}

type managedWatcher struct {
	session *clientSession
	opts    watchOptions
	local   *workspace.LocalWatcher

	mu       sync.Mutex
	closed   bool
	degraded bool
	seq      atomic.Uint64

	done chan struct{}
	wg   sync.WaitGroup
}

func newManagedWatcher(session *clientSession, opts watchOptions) (*managedWatcher, error) {
	if opts.maxDirs <= 0 {
		opts.maxDirs = serverDefaultMaxWatchedDirs()
	}
	if opts.debounce <= 0 {
		opts.debounce = remoteWatchDebounce
	}
	if opts.minFlushGap <= 0 {
		opts.minFlushGap = remoteWatchMinFlushGap
	}
	if opts.maxBatch <= 0 {
		opts.maxBatch = remoteWatchMaxBatchSize
	}
	if opts.maxBytesSec <= 0 {
		opts.maxBytesSec = remoteWatchMaxBytesSec
	}
	lw, err := workspace.NewLocalWatcherWithOptions(opts.maxDirs, opts.debounce)
	if err != nil {
		return nil, err
	}
	mw := &managedWatcher{
		session: session,
		opts:    opts,
		local:   lw,
		done:    make(chan struct{}),
	}
	mw.wg.Add(1)
	go mw.pump()
	return mw, nil
}

func sanitizeWatchPath(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" || len(p) > 4096 || !utf8.ValidString(p) {
		return "", false
	}
	if strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return "", false
	}
	if !filepath.IsAbs(p) {
		return "", false
	}
	return filepath.Clean(p), true
}

func (mw *managedWatcher) sync(p protocol.WatchSyncParams) (protocol.WatchSyncResult, error) {
	mw.mu.Lock()
	if mw.closed {
		mw.mu.Unlock()
		return protocol.WatchSyncResult{}, errors.New("watcher closed")
	}
	mw.mu.Unlock()

	var gitDirs []string
	if gr, ok := sanitizeWatchPath(p.GitRoot); ok {
		gitDirs = workspace.ResolveGitWatchDirs(gr)
	}

	merged := make([]string, 0, min(maxWatchSyncInputDirs, len(p.PriorityDirs)+len(gitDirs)+len(p.Dirs)))
	seen := make(map[string]struct{}, 64)
	truncated := false
	appendList := func(list []string) {
		for _, raw := range list {
			clean, ok := sanitizeWatchPath(raw)
			if !ok {
				continue
			}
			if _, dup := seen[clean]; dup {
				continue
			}
			if len(merged) >= maxWatchSyncInputDirs {
				truncated = true
				return
			}
			seen[clean] = struct{}{}
			merged = append(merged, clean)
		}
	}

	// Preserve strict 3-tier priority ordering:
	// Tier 1: open document parents & .editorconfig ancestors
	// Tier 2: host-resolved Git metadata dirs (.git / linked worktree commondir)
	// Tier 3: workspace root & expanded Explorer directories
	appendList(p.PriorityDirs)
	appendList(gitDirs)
	appendList(p.Dirs)

	watched, degraded := mw.local.SyncDirs(merged)
	if truncated {
		degraded = true
	}

	mw.mu.Lock()
	mw.degraded = degraded
	mw.mu.Unlock()

	return protocol.WatchSyncResult{
		SyncID:   p.SyncID,
		Watched:  watched,
		Degraded: degraded,
		MaxDirs:  mw.opts.maxDirs,
		GitDirs:  gitDirs,
	}, nil
}

func (mw *managedWatcher) isDegraded() bool {
	mw.mu.Lock()
	defer mw.mu.Unlock()
	return mw.degraded
}

func (mw *managedWatcher) stop() {
	mw.mu.Lock()
	if mw.closed {
		mw.mu.Unlock()
		return
	}
	mw.closed = true
	close(mw.done)
	mw.mu.Unlock()

	_ = mw.local.Close()
	mw.wg.Wait()
}

func annotateWatchEntryKind(path string, op workspace.WatchOp) workspace.WatchEntryKind {
	if op&(workspace.WatchCreate|workspace.WatchRemove|workspace.WatchRename) == 0 {
		return workspace.WatchEntryUnknown
	}
	st, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return workspace.WatchEntryMissing
		}
		return workspace.WatchEntryUnknown
	}
	if st.IsDir() {
		return workspace.WatchEntryDir
	}
	if st.Mode().IsRegular() {
		return workspace.WatchEntryRegular
	}
	return workspace.WatchEntryUnknown
}

func (mw *managedWatcher) pump() {
	defer mw.wg.Done()

	pending := make(map[string]workspace.WatchOp)
	overflow := false
	var lastFlush time.Time
	var winStart time.Time
	var winBytes int

	var timer *time.Timer
	var timerC <-chan time.Time
	armTimer := func(d time.Duration) {
		if d < 0 {
			d = 0
		}
		if timer == nil {
			timer = time.NewTimer(d)
			timerC = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d)
		timerC = timer.C
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	flush := func() {
		timerC = nil
		if len(pending) == 0 && !overflow {
			return
		}
		now := time.Now()
		if !lastFlush.IsZero() && now.Sub(lastFlush) < mw.opts.minFlushGap {
			armTimer(mw.opts.minFlushGap - now.Sub(lastFlush))
			return
		}
		if winStart.IsZero() || now.Sub(winStart) >= time.Second {
			winStart = now
			winBytes = 0
		}

		note := protocol.WatchEventsNotification{
			Seq:      mw.seq.Add(1),
			Overflow: overflow,
			Degraded: mw.isDegraded(),
		}

		if !overflow {
			paths := make([]string, 0, len(pending))
			for p := range pending {
				paths = append(paths, p)
			}
			sort.Strings(paths)

			estBytes := 64
			events := make([]protocol.WatchWireEvent, 0, len(paths))
			for _, p := range paths {
				estBytes += len(p) + 32
				if winBytes+estBytes > mw.opts.maxBytesSec {
					note.Overflow = true
					events = nil
					break
				}
				op := pending[p]
				events = append(events, protocol.WatchWireEvent{
					Path: p,
					Op:   op,
					Kind: annotateWatchEntryKind(p, op),
				})
			}
			note.Events = events
			if note.Overflow {
				winBytes += 64
			} else {
				winBytes += estBytes
			}
		} else {
			winBytes += 64
		}

		clear(pending)
		overflow = false
		lastFlush = now

		mw.session.notify(protocol.NotifyWatchEvents, note)
	}

	evCh := mw.local.Events()
	for {
		select {
		case <-mw.done:
			return
		case <-mw.session.ctx.Done():
			return
		case batch, ok := <-evCh:
			if !ok {
				return
			}
			if batch.Overflow {
				overflow = true
				clear(pending)
			} else if !overflow {
				for _, ev := range batch.Events {
					if ev.Path == "" || ev.Op == 0 {
						continue
					}
					if _, exists := pending[ev.Path]; !exists && len(pending) >= mw.opts.maxBatch {
						overflow = true
						clear(pending)
						break
					}
					pending[ev.Path] |= ev.Op
				}
			}
			now := time.Now()
			if lastFlush.IsZero() || now.Sub(lastFlush) >= mw.opts.minFlushGap {
				flush()
			} else if timerC == nil {
				armTimer(mw.opts.minFlushGap - now.Sub(lastFlush))
			}
		case <-timerC:
			flush()
		}
	}
}

func (c *clientSession) syncWatch(p protocol.WatchSyncParams) (protocol.WatchSyncResult, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return protocol.WatchSyncResult{}, errors.New("session closed")
	}
	mw := c.watcher
	c.mu.Unlock()

	if mw == nil {
		opts := c.srv.watchOpts
		created, err := newManagedWatcher(c, opts)
		if err != nil {
			return protocol.WatchSyncResult{
				SyncID:   p.SyncID,
				Degraded: true,
				MaxDirs:  opts.maxDirs,
			}, nil
		}
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			created.stop()
			return protocol.WatchSyncResult{}, errors.New("session closed")
		}
		if c.watcher == nil {
			c.watcher = created
			mw = created
		} else {
			mw = c.watcher
			c.mu.Unlock()
			created.stop()
			return mw.sync(p)
		}
		c.mu.Unlock()
	}
	return mw.sync(p)
}

func (c *clientSession) closeWatch() {
	c.mu.Lock()
	mw := c.watcher
	c.watcher = nil
	c.mu.Unlock()
	if mw != nil {
		mw.stop()
	}
}
