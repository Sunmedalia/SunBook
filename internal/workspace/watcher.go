package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	defaultWatcherDebounce = 100 * time.Millisecond
	maxBatchUniquePaths    = 512
)

func defaultMaxWatchedDirs() int {
	if runtime.GOOS == "darwin" {
		// macOS kqueue holds one file descriptor per watched directory.
		return 512
	}
	return 2048
}

// LocalWatcher wraps fsnotify with a strict directory watch cap, priority-ordered
// sync, debounced event coalescing, and non-blocking overflow handling.
type LocalWatcher struct {
	fsw      *fsnotify.Watcher
	maxDirs  int
	debounce time.Duration

	mu      sync.Mutex
	watched map[string]struct{}
	closed  bool

	events chan WatchBatch
	done   chan struct{}
	wg     sync.WaitGroup
}

// NewLocalWatcher constructs a bounded fsnotify watcher for local workspaces.
func NewLocalWatcher() (*LocalWatcher, error) {
	return NewLocalWatcherWithOptions(defaultMaxWatchedDirs(), defaultWatcherDebounce)
}

// NewLocalWatcherWithOptions allows tests to configure watch limits and debounce.
func NewLocalWatcherWithOptions(maxDirs int, debounce time.Duration) (*LocalWatcher, error) {
	if maxDirs <= 0 {
		maxDirs = defaultMaxWatchedDirs()
	}
	if debounce <= 0 {
		debounce = defaultWatcherDebounce
	}
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &LocalWatcher{
		fsw:      fsw,
		maxDirs:  maxDirs,
		debounce: debounce,
		watched:  make(map[string]struct{}),
		events:   make(chan WatchBatch, 32),
		done:     make(chan struct{}),
	}
	w.wg.Add(1)
	go w.run()
	return w, nil
}

// Events returns the debounced WatchBatch stream.
func (w *LocalWatcher) Events() <-chan WatchBatch {
	if w == nil {
		return nil
	}
	return w.events
}

// SyncDirs updates the watched directory set to match dirs in priority order
// (earlier entries take precedence when hitting maxDirs or OS FD/watch limits).
func (w *LocalWatcher) SyncDirs(dirs []string) (int, bool) {
	if w == nil {
		return 0, true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, true
	}

	desiredOrder := make([]string, 0, min(len(dirs), w.maxDirs))
	desiredSet := make(map[string]struct{}, min(len(dirs), w.maxDirs))
	degraded := false

	for _, raw := range dirs {
		if raw == "" {
			continue
		}
		dir := filepath.Clean(raw)
		if _, dup := desiredSet[dir]; dup {
			continue
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			continue
		}
		if len(desiredOrder) >= w.maxDirs {
			degraded = true
			break
		}
		desiredSet[dir] = struct{}{}
		desiredOrder = append(desiredOrder, dir)
	}

	// Remove directories no longer desired first to free FDs before adding new ones.
	for existing := range w.watched {
		if _, keep := desiredSet[existing]; !keep {
			_ = w.fsw.Remove(existing)
			delete(w.watched, existing)
		}
	}

	// Add newly desired directories in priority order.
	for _, dir := range desiredOrder {
		if _, ok := w.watched[dir]; ok {
			continue
		}
		if err := w.fsw.Add(dir); err != nil {
			degraded = true
			continue
		}
		w.watched[dir] = struct{}{}
	}
	return len(w.watched), degraded
}

// Close stops the watcher goroutine and releases underlying OS handles.
func (w *LocalWatcher) Close() error {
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
	err := w.fsw.Close()
	w.mu.Unlock()
	w.wg.Wait()
	return err
}

func (w *LocalWatcher) run() {
	defer w.wg.Done()
	defer close(w.events)

	pending := make(map[string]WatchOp)
	overflow := false
	var timer *time.Timer
	var timerC <-chan time.Time

	armTimer := func() {
		if timer == nil {
			timer = time.NewTimer(w.debounce)
			timerC = timer.C
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(w.debounce)
			timerC = timer.C
		}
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
		batch := WatchBatch{Overflow: overflow}
		if !overflow {
			paths := make([]string, 0, len(pending))
			for p := range pending {
				paths = append(paths, p)
			}
			sort.Strings(paths)
			batch.Events = make([]WatchEvent, 0, len(paths))
			for _, p := range paths {
				batch.Events = append(batch.Events, WatchEvent{Path: p, Op: pending[p]})
			}
		}
		clear(pending)
		overflow = false

		select {
		case w.events <- batch:
		case <-w.done:
		default:
			// Channel full: collapse future delivery into an overflow rescan signal.
			overflow = true
			armTimer()
		}
	}

	for {
		select {
		case <-w.done:
			return
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			op := convertWatchOp(ev.Op)
			if op == 0 || ev.Name == "" {
				continue
			}
			path := filepath.Clean(ev.Name)
			if !overflow {
				if _, exists := pending[path]; !exists && len(pending) >= maxBatchUniquePaths {
					overflow = true
					clear(pending)
				} else {
					pending[path] |= op
				}
			}
			armTimer()
		case _, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			overflow = true
			armTimer()
		case <-timerC:
			flush()
		}
	}
}

func convertWatchOp(op fsnotify.Op) WatchOp {
	var out WatchOp
	if op.Has(fsnotify.Create) {
		out |= WatchCreate
	}
	if op.Has(fsnotify.Write) {
		out |= WatchWrite
	}
	if op.Has(fsnotify.Remove) {
		out |= WatchRemove
	}
	if op.Has(fsnotify.Rename) {
		out |= WatchRename
	}
	return out
}

// ResolveGitWatchDirs returns existing Git metadata directories (.git, refs/heads,
// refs/remotes) to watch for branch/commit/index changes, supporting both standard
// repositories and linked Git worktrees.
func ResolveGitWatchDirs(gitRoot string) []string {
	if gitRoot == "" {
		return nil
	}
	dotGit := filepath.Join(gitRoot, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return nil
	}
	gitDir := dotGit
	if !info.IsDir() {
		// Linked worktree: `.git` is a text file containing `gitdir: <path>`.
		data, err := os.ReadFile(dotGit)
		if err != nil {
			return nil
		}
		line := strings.TrimSpace(string(data))
		target, ok := strings.CutPrefix(line, "gitdir:")
		if !ok {
			return nil
		}
		target = strings.TrimSpace(target)
		if !filepath.IsAbs(target) {
			target = filepath.Join(gitRoot, target)
		}
		gitDir = filepath.Clean(target)
	}
	candidates := []string{
		gitDir,
		filepath.Join(gitDir, "refs"),
		filepath.Join(gitDir, "refs", "heads"),
		filepath.Join(gitDir, "refs", "remotes"),
	}
	// Linked worktrees store shared refs in commondir.
	if commonRaw, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common := strings.TrimSpace(string(commonRaw))
		if common != "" {
			if !filepath.IsAbs(common) {
				common = filepath.Join(gitDir, common)
			}
			common = filepath.Clean(common)
			candidates = append(candidates,
				common,
				filepath.Join(common, "refs"),
				filepath.Join(common, "refs", "heads"),
				filepath.Join(common, "refs", "remotes"),
			)
		}
	}
	var dirs []string
	seen := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		c = filepath.Clean(c)
		if _, dup := seen[c]; dup {
			continue
		}
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			seen[c] = struct{}{}
			dirs = append(dirs, c)
		}
	}
	return dirs
}
