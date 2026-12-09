package ui

import (
	"context"
	stdpath "path"
	"path/filepath"
	"sort"
	"strings"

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
	a.dismissCompletion()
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
					rel, _ := a.pathRel(a.root, e.Path)
					slashRel := a.pathToSlash(rel)
					if fuzzy(slashRel, query) {
						e.Name = slashRel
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
		a.newFileDir = a.pathDir(entry.Path)
	}
}

type treeIndexRequest struct {
	ctx  context.Context
	seq  int
	root string
	ws   workspace.Backend
}

func (a *App) loadTreeIndex() {
	if a.treeIndexReady || a.treeIndexLoading {
		return
	}
	a.startTreeIndexLoad()
}

// startTreeIndexLoad cancels any build in flight and starts a new one. While
// a ready index is being refreshed it keeps serving until the new one lands.
// A canceled build stops before sorting, between indexing chunks and while
// waiting to publish; reads blocked in the OS and server-side enumeration on
// Remote-SSH are not interruptible, as before this change.
func (a *App) startTreeIndexLoad() {
	if a.treeIndexCancel != nil {
		a.treeIndexCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.treeIndexCancel = cancel
	a.treeIndexLoading = true
	a.treeIndexSeq++
	req := &treeIndexRequest{ctx: ctx, seq: a.treeIndexSeq, root: a.root, ws: a.workspace()}
	go func() {
		defer cancel()
		a.executeTreeIndexRequest(req)
	}()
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
		index, ok = buildFileIndexFor(req.ctx, req.root, files, usesRemotePOSIXTarget(req.ws.Target()))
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
			if s := a.modal.openPicker(); s != nil && s.Quick && !a.treeIndexReady {
				s.Loading = false
				s.Index = index
				s.Error = err.Error()
				a.updateOpenModal(a.modal)
			}
			a.showError(err)
			return
		}
		wasReady := a.treeIndexReady
		a.setTreeIndex(index)
		a.applyTreeFilter()
		if a.acp != nil && a.acp.open && a.focus == "acpInput" {
			a.updateACPMentionState()
			a.invalidate()
		}
		if s := a.modal.openPicker(); s != nil && s.Quick {
			s.Loading = false
			s.Error = ""
			s.Index = index
			if wasReady {
				a.refreshOpenModalKeepingSelection(a.modal)
			} else {
				a.updateOpenModal(a.modal)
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
	s := m.openPicker()
	var preview *pickerPreview
	if s != nil {
		preview = s.Preview
		s.Preview = nil
	}
	a.updateOpenModal(m)
	if s != nil {
		s.Preview = preview
	}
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
	return newFileIndexFor(root, paths, false)
}

func newFileIndexFor(root string, paths []string, remote bool) fileIndex {
	n := len(paths)
	index := fileIndex{Paths: paths, Rel: make([]string, n), Keys: make([]string, n), Names: make([]string, n), Bases: make([]string, n)}
	for i, path := range paths {
		if remote {
			if rel, err := posixRel(root, path); err == nil {
				index.Rel[i] = rel
				index.Keys[i] = strings.ToLower(rel)
			}
			index.Names[i] = stdpath.Base(path)
			index.Bases[i] = stdpath.Base(index.Keys[i])
			continue
		}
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
	return buildFileIndexFor(ctx, root, paths, false)
}

func buildFileIndexFor(ctx context.Context, root string, paths []string, remote bool) (fileIndex, bool) {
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
		if remote {
			if rel, err := posixRel(root, path); err == nil {
				index.Rel[i] = rel
				index.Keys[i] = strings.ToLower(rel)
			}
			index.Names[i] = stdpath.Base(path)
			index.Bases[i] = stdpath.Base(index.Keys[i])
			continue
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
	remotePOSIX := a.usesRemotePOSIXPaths()
	for _, i := range matches {
		name := index.Rel[i]
		if !remotePOSIX {
			name = filepath.ToSlash(name)
		}
		tree = append(tree, treeEntry{Path: index.Paths[i], Name: name})
	}
	return tree
}
func (a *App) refreshTreeIndex() {
	if a.treeIndexReady {
		a.startTreeIndexLoad()
		return
	}
	a.invalidateTreeIndex()
}
func (a *App) invalidateTreeIndex() {
	wasLoading := a.treeIndexLoading
	if a.treeIndexCancel != nil {
		a.treeIndexCancel()
		a.treeIndexCancel = nil
	}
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
