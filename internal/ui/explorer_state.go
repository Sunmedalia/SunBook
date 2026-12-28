package ui

import (
	"context"
	"os"

	"sunbook/internal/editor"
)

// explorerState owns Explorer tree rows, filtering, fuzzy file indexing,
// directory expansion, and pending new-file/reveal paths.
type explorerState struct {
	tree                             []treeEntry
	treeAll                          []treeEntry
	treeQuery                        string
	treeQueryCursor, treeQueryOffset int
	treeFilterRect                   rect
	treeFiles                        fileIndex
	treeMatchQuery                   string
	treeMatches                      []int
	treeFilterBuf                    []treeEntry
	treeIndexReady, treeIndexLoading bool
	treeIndexSeq                     int
	treeIndexCancel                  context.CancelFunc
	treeSelected, treeTop            int
	treePath, newFileDir             string
	newFileDirs                      map[*editor.Document]string
	expanded                         map[string]bool
	treeSeq                          int
	treeCancel                       context.CancelFunc
	treeRevealPath                   string
}

func newExplorerState(root string) explorerState {
	return explorerState{
		expanded: map[string]bool{root: true},
	}
}

func (e *explorerState) closeExplorer() {
	if e.treeCancel != nil {
		e.treeCancel()
		e.treeCancel = nil
	}
	if e.treeIndexCancel != nil {
		e.treeIndexCancel()
		e.treeIndexCancel = nil
	}
}

func (a *App) resetExplorerForWorkspaceSwitch(root string) {
	if a.treeIndexCancel != nil {
		a.treeIndexCancel()
		a.treeIndexCancel = nil
	}
	if a.treeCancel != nil {
		a.treeCancel()
		a.treeCancel = nil
	}
	a.treeIndexSeq++
	a.treeSeq++
	a.treeIndexReady = false
	a.treeIndexLoading = false
	a.setTreeIndex(fileIndex{})
	a.treeIndexReady = false
	a.treeAll = nil
	a.tree = nil
	a.treeQuery = ""
	a.treeQueryCursor = 0
	a.treeQueryOffset = 0
	a.treeTop = 0
	a.treeSelected = 0
	a.treePath, a.newFileDir = "", ""
	a.treeRevealPath = ""
	a.newFileDirs = nil
	a.expanded = map[string]bool{root: true}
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
	a.dismissCompletion()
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
