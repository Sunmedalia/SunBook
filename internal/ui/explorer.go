package ui

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/search"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

// File indexing is lazy and independent of expanded directories. Filtering must
// find a file even if none of its ancestor directories have been expanded.
func workspaceFiles(ctx context.Context, root string) ([]string, error) {
	return search.ListFiles(ctx, root)
}
func (a *App) focusTreeFilter() {
	a.showSidebar("Explorer")
	a.focus = "filter"
	a.treeQueryCursor = len(a.treeQuery)
	a.completion = nil
}
func (a *App) setTreeQuery(s string) {
	a.treeQuery = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s)
	a.treeQueryCursor = len(a.treeQuery)
	a.treeSelected = 0
	a.treePath = ""
	a.treeTop = 0
	a.applyTreeFilter()
	if strings.TrimSpace(a.treeQuery) != "" && !a.treeIndexReady {
		a.loadTreeIndex()
	}
}
func (a *App) insertTreeQuery(s string) {
	p := a.treeQueryCursor
	tail := len(a.treeQuery) - p
	a.setTreeQuery(a.treeQuery[:p] + s + a.treeQuery[p:])
	a.treeQueryCursor = text.Snap(a.treeQuery, len(a.treeQuery)-tail)
}
func (a *App) applyTreeFilter() {
	query := strings.TrimSpace(a.treeQuery)
	if query == "" {
		a.tree = a.treeAll
	} else {
		a.tree = nil
		if a.treeIndexReady {
			a.tree = a.filterTreeIndex(strings.ToLower(query))
		} else {
			for _, e := range a.treeAll {
				if !e.Dir {
					rel, _ := filepath.Rel(a.root, e.Path)
					if fuzzy(filepath.ToSlash(rel), query) {
						e.Name = filepath.ToSlash(rel)
						e.Depth = 0
						a.tree = append(a.tree, e)
					}
				}
			}
		}
	}
	if a.treePath == a.root {
		a.treeSelected = -1
	} else {
		found := false
		for i, entry := range a.tree {
			if entry.Path == a.treePath {
				a.treeSelected, found = i, true
				break
			}
		}
		if !found {
			a.treePath = ""
			a.treeSelected = max(0, min(a.treeSelected, len(a.tree)-1))
		}
	}
	a.treeTop = max(0, min(a.treeTop, max(0, len(a.tree)-1)))
}

func (a *App) selectTree(index int) {
	if index < 0 {
		a.treeSelected, a.treePath, a.newFileDir = -1, a.root, a.root
		return
	}
	if index >= len(a.tree) {
		return
	}
	entry := a.tree[index]
	a.treeSelected, a.treePath = index, entry.Path
	a.newFileDir = entry.Path
	if !entry.Dir {
		a.newFileDir = filepath.Dir(entry.Path)
	}
}

type treeIndexRequest struct {
	ctx    context.Context
	cancel context.CancelFunc
	seq    int
	root   string
	ws     workspace.Backend
}

type treeIndexRunner struct {
	current *treeIndexRequest
	pending *treeIndexRequest
	running bool
	// armed is the running request whose supersede deadline has been set.
	armed     *treeIndexRequest
	abandoned bool
}

// treeIndexSupersedeAfter bounds how long a newer refresh waits behind a
// running enumeration before canceling it. Waiting avoids stacking remote
// server enumerations (they continue after a client-side cancel); the bound
// keeps a hung enumeration (e.g. an unresponsive mount) from blocking the
// latest refresh forever.
var treeIndexSupersedeAfter = 5 * time.Second

var (
	treeIndexRunnersMu sync.Mutex
	treeIndexRunners   = map[*App]*treeIndexRunner{}
	// treeIndexAbandoned counts detached workers still blocked in ListFiles.
	treeIndexAbandoned = map[*App]int{}
)

// maxAbandonedTreeIndexWorkers caps detached workers per App, so a read
// that never returns cannot accumulate goroutines; past the cap the latest
// refresh waits behind the running one and the stale index keeps serving.
const maxAbandonedTreeIndexWorkers = 2

// detachTreeIndexRunnerLocked removes r from the table if the abandoned cap
// allows it. Callers hold treeIndexRunnersMu.
func (a *App) detachTreeIndexRunnerLocked(r *treeIndexRunner) bool {
	if r.running && treeIndexAbandoned[a] >= maxAbandonedTreeIndexWorkers {
		return false
	}
	if r.running {
		r.abandoned = true
		treeIndexAbandoned[a]++
	}
	if treeIndexRunners[a] == r {
		delete(treeIndexRunners, a)
	}
	return true
}

func (a *App) loadTreeIndex() {
	if a.treeIndexReady || a.treeIndexLoading {
		return
	}
	a.startTreeIndexLoad(true)
}

// startTreeIndexLoad queues an index build. A background refresh of a ready
// index passes cancelInFlight=false: a running enumeration gets up to
// treeIndexSupersedeAfter to finish (its result is dropped by the seq check)
// before it is canceled, and the refresh runs after it. Replaced pending
// requests are still canceled before they start.
func (a *App) startTreeIndexLoad(cancelInFlight bool) {
	if cancelInFlight {
		a.cancelTreeIndexWork()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	// Callers outside this file (workspace switch, shutdown) cancel through
	// treeIndexCancel, so it must also stop a running build left in flight.
	a.treeIndexCancel = func() {
		cancel()
		a.cancelTreeIndexRunner()
	}
	a.treeIndexLoading = true
	a.treeIndexSeq++
	req := &treeIndexRequest{
		ctx:    ctx,
		cancel: cancel,
		seq:    a.treeIndexSeq,
		root:   a.root,
		ws:     a.workspace(),
	}
	a.enqueueTreeIndex(req)
}
func (a *App) enqueueTreeIndex(req *treeIndexRequest) {
	treeIndexRunnersMu.Lock()
	r := treeIndexRunners[a]
	if r == nil {
		r = &treeIndexRunner{}
		treeIndexRunners[a] = r
	}
	if r.running {
		prev := r.pending
		r.pending = req
		if cur := r.current; cur != nil && r.armed != cur {
			r.armed = cur
			time.AfterFunc(treeIndexSupersedeAfter, func() {
				treeIndexRunnersMu.Lock()
				var next *treeIndexRequest
				var fresh *treeIndexRunner
				if r.current == cur && r.pending != nil && treeIndexRunners[a] == r && a.detachTreeIndexRunnerLocked(r) {
					// Cancellation cannot interrupt a read blocked in the OS, so
					// abandon this worker and run the latest request on a new one.
					next, r.pending = r.pending, nil
					fresh = &treeIndexRunner{running: true, current: next}
					treeIndexRunners[a] = fresh
				}
				treeIndexRunnersMu.Unlock()
				if fresh != nil {
					cur.cancel()
					go a.runTreeIndexWorker(fresh, next)
				}
			})
		}
		treeIndexRunnersMu.Unlock()
		if prev != nil {
			prev.cancel()
		}
		return
	}
	r.running = true
	r.current = req
	treeIndexRunnersMu.Unlock()

	go a.runTreeIndexWorker(r, req)
}
func (a *App) runTreeIndexWorker(r *treeIndexRunner, req *treeIndexRequest) {
	for {
		a.executeTreeIndexRequest(req)
		req.cancel()

		treeIndexRunnersMu.Lock()
		if r.abandoned {
			if treeIndexAbandoned[a]--; treeIndexAbandoned[a] <= 0 {
				delete(treeIndexAbandoned, a)
			}
		}
		if treeIndexRunners[a] != r {
			// Abandoned after being superseded or canceled; its pending work
			// (if any) was handed to a newer worker or canceled.
			r.running, r.current, r.pending = false, nil, nil
			treeIndexRunnersMu.Unlock()
			return
		}
		next := r.pending
		r.pending = nil
		r.current = next
		if next == nil {
			r.running = false
			if treeIndexRunners[a] == r {
				delete(treeIndexRunners, a)
			}
			treeIndexRunnersMu.Unlock()
			return
		}
		treeIndexRunnersMu.Unlock()
		req = next
	}
}
func (a *App) executeTreeIndexRequest(req *treeIndexRequest) {
	if req.ctx.Err() != nil {
		return
	}
	files, err := req.ws.ListFiles(req.ctx, req.root)
	if req.ctx.Err() != nil {
		return
	}
	var index fileIndex
	if err == nil {
		var ok bool
		index, ok = buildFileIndex(req.ctx, req.root, files)
		if !ok {
			return
		}
	}
	seq, root := req.seq, req.root
	a.postTreeIndex(req.ctx, func() {
		if seq != a.treeIndexSeq || root != a.root {
			return
		}
		a.treeIndexLoading = false
		if err != nil {
			// A failed background refresh keeps serving the ready index, so
			// leave an open Quick Open (and its selection) untouched.
			if m := a.modal; m != nil && m.Open != nil && m.Open.Quick && !a.treeIndexReady {
				m.Open.Loading = false
				m.Open.Index = index
				m.Open.Error = err.Error()
				a.updateOpenModal(m)
			}
			a.showError(err)
			return
		}
		wasReady := a.treeIndexReady
		a.setTreeIndex(index)
		a.applyTreeFilter()
		if m := a.modal; m != nil && m.Open != nil && m.Open.Quick {
			m.Open.Loading = false
			m.Open.Error = ""
			m.Open.Index = index
			if wasReady {
				a.refreshOpenModalKeepingSelection(m)
			} else {
				a.updateOpenModal(m)
			}
		}
	})
}

// refreshOpenModalKeepingSelection re-ranks Quick Open after a background
// index refresh without moving the user's selection: updateOpenModal resets the
// selection for typing, which must not happen when only the index changed.
func (a *App) refreshOpenModalKeepingSelection(m *modal) {
	selectedPath, top := "", m.Top
	if m.Selected >= 0 && m.Selected < len(m.Visible) {
		selectedPath = m.Visible[m.Selected].Path
	}
	// Detach the preview while re-ranking so it is not retargeted at the first
	// row (dropping its manual scroll) before the selection is restored.
	preview := m.Preview
	m.Preview = nil
	a.updateOpenModal(m)
	m.Preview = preview
	if a.modal != m {
		return
	}
	for i, it := range m.Visible {
		if selectedPath != "" && it.Path == selectedPath {
			m.Selected = i
			m.Top = max(0, min(top, i))
			break
		}
	}
	a.syncPickerPreview(m)
}

// cancelTreeIndexWork cancels the running and pending index builds.
func (a *App) cancelTreeIndexWork() {
	if a.treeIndexCancel != nil {
		a.treeIndexCancel()
		a.treeIndexCancel = nil
	}
	a.cancelTreeIndexRunner()
}

// cancelTreeIndexRunner cancels the running and pending builds and detaches
// the worker, so the next request starts at once on a new worker instead of
// waiting for a canceled read that may be blocked in the OS.
func (a *App) cancelTreeIndexRunner() {
	treeIndexRunnersMu.Lock()
	var cancels []context.CancelFunc
	if r := treeIndexRunners[a]; r != nil {
		for _, req := range []*treeIndexRequest{r.current, r.pending} {
			if req != nil {
				cancels = append(cancels, req.cancel)
			}
		}
		r.pending = nil
		// Past the abandoned cap the canceled worker stays attached and the
		// next request queues behind it.
		a.detachTreeIndexRunnerLocked(r)
	}
	treeIndexRunnersMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}
func (a *App) postTreeIndex(ctx context.Context, f func()) {
	if ctx.Err() != nil {
		return
	}
	select {
	case a.updates <- func() { f(); a.invalidate() }:
	case <-ctx.Done():
	case <-a.ctx.Done():
	}
}

// fileIndex holds the workspace files with their relative forms computed once,
// off the UI thread, for Explorer filtering and Quick Open ranking.
type fileIndex struct {
	Paths []string // absolute and sorted
	Rel   []string // filepath.Rel from the root; empty if that failed
	Keys  []string // Rel lower-cased with forward slashes
	Names []string // filepath.Base of Paths
	Bases []string // filepath.Base of Keys
}

func newFileIndex(root string, paths []string) fileIndex {
	n := len(paths)
	index := fileIndex{Paths: paths, Rel: make([]string, n), Keys: make([]string, n), Names: make([]string, n), Bases: make([]string, n)}
	for i, path := range paths {
		if rel, err := filepath.Rel(root, path); err == nil {
			index.Rel[i] = rel
			index.Keys[i] = strings.ToLower(filepath.ToSlash(rel))
		}
		index.Names[i] = filepath.Base(path)
		index.Bases[i] = filepath.Base(index.Keys[i])
	}
	return index
}

func buildFileIndex(ctx context.Context, root string, paths []string) (fileIndex, bool) {
	if ctx.Err() != nil {
		return fileIndex{}, false
	}
	sort.Strings(paths)
	if ctx.Err() != nil {
		return fileIndex{}, false
	}
	n := len(paths)
	index := fileIndex{Paths: paths, Rel: make([]string, n), Keys: make([]string, n), Names: make([]string, n), Bases: make([]string, n)}
	for i, path := range paths {
		if i&255 == 0 && ctx.Err() != nil {
			return fileIndex{}, false
		}
		if rel, err := filepath.Rel(root, path); err == nil {
			index.Rel[i] = rel
			index.Keys[i] = strings.ToLower(filepath.ToSlash(rel))
		}
		index.Names[i] = filepath.Base(path)
		index.Bases[i] = filepath.Base(index.Keys[i])
	}
	if ctx.Err() != nil {
		return fileIndex{}, false
	}
	return index, true
}

func (a *App) setTreeIndex(index fileIndex) {
	a.treeFiles = index
	a.treeIndexReady = true
	a.treeMatchQuery, a.treeMatches = "", nil
}

// filterTreeIndex matches a lower-case query against the index. Extending the
// previous query can only remove matches (a fuzzy match of the longer query
// is a subsequence match of its prefix), so typing narrows the last result.
func (a *App) filterTreeIndex(needle string) []treeEntry {
	index := a.treeFiles
	candidates := a.treeMatches
	full := a.treeMatchQuery == "" || !strings.HasPrefix(needle, a.treeMatchQuery)
	if full {
		candidates = nil
	}
	var matches []int
	check := func(i int) {
		if index.Rel[i] != "" && fuzzyLower(index.Keys[i], needle) {
			matches = append(matches, i)
		}
	}
	if full {
		for i := range index.Paths {
			check(i)
		}
	} else {
		for _, i := range candidates {
			check(i)
		}
	}
	a.treeMatchQuery, a.treeMatches = needle, matches
	if len(matches) == 0 {
		return nil
	}
	tree := make([]treeEntry, 0, len(matches))
	for _, i := range matches {
		tree = append(tree, treeEntry{Path: index.Paths[i], Name: filepath.ToSlash(index.Rel[i])})
	}
	return tree
}
func (a *App) refreshTreeIndex() {
	if a.treeIndexReady {
		a.startTreeIndexLoad(false)
		return
	}
	a.invalidateTreeIndex()
}
func (a *App) invalidateTreeIndex() {
	wasLoading := a.treeIndexLoading
	a.cancelTreeIndexWork()
	a.treeIndexSeq++
	a.treeIndexLoading = false
	a.treeIndexReady = false
	if wasLoading || strings.TrimSpace(a.treeQuery) != "" {
		a.loadTreeIndex()
	}
}
func (a *App) treeFilterKey(e *tcell.EventKey, name string) {
	switch name {
	case "escape":
		a.setTreeQuery("")
		a.focus = "tree"
	case "enter":
		a.focus = "tree"
		a.toggleTree()
	case "down", "up":
		a.focus = "tree"
		a.selectTree(a.treeSelected)
	case "left":
		a.treeQueryCursor = text.Prev(a.treeQuery, a.treeQueryCursor)
	case "right":
		a.treeQueryCursor = text.Next(a.treeQuery, a.treeQueryCursor)
	case "home", "ctrl+a":
		a.treeQueryCursor = 0
	case "end", "ctrl+e":
		a.treeQueryCursor = len(a.treeQuery)
	case "ctrl+u":
		a.setTreeQuery("")
	case "ctrl+v":
		a.readClipboard()
	case "backspace", "backspace2":
		p := text.Prev(a.treeQuery, a.treeQueryCursor)
		head := a.treeQueryCursor
		a.setTreeQuery(a.treeQuery[:p] + a.treeQuery[head:])
		a.treeQueryCursor = p
	case "delete":
		head := a.treeQueryCursor
		p := text.Next(a.treeQuery, head)
		a.setTreeQuery(a.treeQuery[:head] + a.treeQuery[p:])
		a.treeQueryCursor = head
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.insertTreeQuery(e.Str())
		}
	}
}
