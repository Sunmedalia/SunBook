package ui

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"sunbook/internal/editor"
	"sunbook/internal/workspace"
)

func (a *App) isPathOrChild(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	cleanPath := a.pathClean(path)
	cleanRoot := a.pathClean(root)
	if cleanPath == cleanRoot {
		return true
	}
	sep := a.pathSep()
	prefix := cleanRoot
	if !strings.HasSuffix(prefix, sep) {
		prefix += sep
	}
	return strings.HasPrefix(cleanPath, prefix)
}

func (a *App) remapSubpath(path, oldRoot, newRoot string, isDir bool) (string, bool) {
	if path == "" || oldRoot == "" {
		return path, false
	}
	cleanPath := a.pathClean(path)
	cleanOld := a.pathClean(oldRoot)
	if !isDir {
		if cleanPath == cleanOld {
			return newRoot, true
		}
		return path, false
	}
	if cleanPath == cleanOld {
		return newRoot, true
	}
	if !a.isPathOrChild(cleanPath, cleanOld) {
		return path, false
	}
	rel, err := a.pathRel(cleanOld, cleanPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+a.pathSep()) {
		return path, false
	}
	return a.pathJoin(newRoot, rel), true
}

func (a *App) remapOpenPaths(oldPath, newPath string, isDir bool) {
	for _, d := range a.docs {
		updated, ok := a.remapSubpath(d.Path, oldPath, newPath, isDir)
		if !ok || updated == d.Path {
			continue
		}
		prev := d.Path
		if c := a.opened[d]; c != nil {
			c.CloseDocument(prev)
			delete(a.opened, d)
		}
		delete(a.diagnostics, a.lspURI(prev))
		delete(a.diagnosticCache, d)
		delete(a.fileStates, d)
		delete(a.highlightPending, d)
		a.onGitDocumentClosed(d)
		d.Path = updated
		if a.isPreviewDoc(d) {
			a.previewSourcePath = updated
			a.previewSearch = previewSearchHit{}
		}
		if st := a.syntaxDocs[d]; st != nil {
			st.needsFull = true
			st.pendingEdits = nil
			st.path = updated
		}
		a.scheduleHighlight(d)
		a.startLanguage(d)
		a.onGitDocumentActivated(d)
	}
	for i, recent := range a.recentFiles {
		if updated, ok := a.remapSubpath(recent, oldPath, newPath, isDir); ok {
			a.recentFiles[i] = updated
		}
	}
	if isDir {
		if len(a.expanded) > 0 {
			next := make(map[string]bool, len(a.expanded))
			for p, open := range a.expanded {
				if updated, ok := a.remapSubpath(p, oldPath, newPath, true); ok {
					next[updated] = open
				} else {
					next[p] = open
				}
			}
			a.expanded = next
		}
		for doc, dir := range a.newFileDirs {
			if updated, ok := a.remapSubpath(dir, oldPath, newPath, true); ok {
				a.newFileDirs[doc] = updated
			}
		}
	}
}

func (a *App) renameExplorerSelected() {
	if a.requireWritable() {
		return
	}
	if a.treeSelected < 0 || a.treeSelected >= len(a.tree) {
		a.notify("Select a file or folder in Explorer to rename")
		return
	}
	src := a.tree[a.treeSelected].Path
	if src == "" || src == a.root {
		a.notify("Cannot rename workspace root")
		return
	}
	ws := a.workspace()
	info, err := ws.Lstat(a.ctx, src)
	if err != nil {
		a.showError(err)
		return
	}
	isDir := info.IsDir
	const defaultHint = "Enter renames · Ctrl+U clears · Esc cancels"
	srcBase := a.pathBase(src)
	m := &modal{
		Title:        "Rename " + srcBase,
		Input:        srcBase,
		Placeholder:  "New name for " + srcBase,
		Hint:         defaultHint,
		InputEnabled: true,
		Compact:      true,
	}
	m.Changed = func(string) { m.Hint = defaultHint }
	m.Accept = func(bool) {
		raw := strings.TrimSpace(m.Input)
		if raw == "" {
			m.Hint = "Enter a new name"
			return
		}
		dst := a.resolveTargetPath(a.pathDir(src), raw)
		if dst == src {
			a.modal = nil
			return
		}
		if !a.withinRoot(dst) || dst == a.root {
			m.Hint = "Destination must stay inside the workspace"
			return
		}
		if isDir && a.isPathOrChild(dst, src) {
			m.Hint = "Cannot rename a folder into itself"
			return
		}
		if dstInfo, err := ws.Lstat(a.ctx, dst); err == nil {
			caseOnly := a.pathDir(src) == a.pathDir(dst) &&
				strings.EqualFold(a.pathBase(src), a.pathBase(dst)) &&
				a.pathBase(src) != a.pathBase(dst) &&
				info.SameFile(dstInfo)
			if !caseOnly {
				m.Hint = "Destination already exists; choose another name"
				return
			}
		} else if !os.IsNotExist(err) {
			m.Hint = err.Error()
			return
		}
		for _, d := range a.docs {
			if d.Path == "" {
				continue
			}
			inDst := d.Path == dst || (isDir && a.isPathOrChild(d.Path, dst))
			inSrc := d.Path == src || (isDir && a.isPathOrChild(d.Path, src))
			if inDst && !inSrc {
				m.Hint = "Destination matches an already open tab"
				return
			}
		}
		if err := ws.Rename(a.ctx, src, dst, &info); err != nil {
			if errors.Is(err, workspace.ErrFileReplaced) {
				m.Hint = "Selected item changed on disk; reopen rename"
				return
			}
			m.Hint = "Rename failed; check path and permissions"
			a.showError(err)
			return
		}
		if !info.IsSymlink {
			if resolved, err := ws.EvalSymlinks(a.ctx, dst); err == nil {
				dst = resolved
			}
		}
		a.modal = nil
		a.remapOpenPaths(src, dst, isDir)
		a.expandAncestors(a.pathDir(dst))
		a.treePath = dst
		if isDir {
			a.newFileDir = dst
		} else {
			a.newFileDir = a.pathDir(dst)
		}
		a.scanTree()
		a.refreshGit()
		if a.searchQuery != "" {
			a.startWorkspaceSearch()
		}
		a.notify("Renamed to " + a.directoryLabel(dst))
	}
	a.setModal(m)
}

func (a *App) moveOrCopyExplorerSelected() {
	if a.requireWritable() {
		return
	}
	a.openExplorerMoveModal(false)
}

func (a *App) openExplorerMoveModal(copyMode bool) {
	if a.treeSelected < 0 || a.treeSelected >= len(a.tree) {
		a.notify("Select a file or folder in Explorer to move or copy")
		return
	}
	src := a.tree[a.treeSelected].Path
	if src == "" || src == a.root {
		a.notify("Cannot move or copy workspace root")
		return
	}
	ws := a.workspace()
	info, err := ws.Lstat(a.ctx, src)
	if err != nil {
		a.showError(err)
		return
	}
	isDir := info.IsDir
	srcBase := a.pathBase(src)
	initial := srcBase
	if rel, err := a.pathRel(a.root, src); err == nil {
		initial = a.pathToSlash(rel)
	}
	const moveHint = "Enter moves · Tab Copy · Esc cancels"
	const copyHint = "Enter copies · Tab Move · Esc cancels"
	m := &modal{
		Input:        initial,
		Placeholder:  "Destination path in workspace",
		InputEnabled: true,
		Compact:      true,
	}
	applyMode := func() {
		if copyMode {
			m.Title = "Copy " + srcBase
			m.Hint = copyHint
		} else {
			m.Title = "Move " + srcBase
			m.Hint = moveHint
		}
	}
	applyMode()
	m.Changed = func(string) { applyMode() }
	m.Complete = func() {
		copyMode = !copyMode
		applyMode()
	}
	m.Accept = func(bool) {
		raw := strings.TrimSpace(m.Input)
		if raw == "" {
			m.Hint = "Enter a destination path"
			return
		}
		trailingSep := a.hasTrailingPathSep(raw)
		dst := a.resolveTargetPath(a.root, raw)
		if trailingSep {
			dst = a.pathJoin(dst, srcBase)
		} else if st, err := ws.Stat(a.ctx, dst); err == nil && st.IsDir && dst != src {
			dst = a.pathJoin(dst, srcBase)
		}
		if !a.withinRoot(dst) || dst == a.root {
			m.Hint = "Destination must stay inside the workspace"
			return
		}
		if dst == src {
			m.Hint = "Choose a different destination path"
			return
		}
		if isDir && a.isPathOrChild(dst, src) {
			m.Hint = "Cannot move or copy a folder into itself"
			return
		}
		if _, err := ws.Lstat(a.ctx, dst); err == nil {
			m.Hint = "Destination already exists; choose another path"
			return
		} else if !os.IsNotExist(err) {
			m.Hint = err.Error()
			return
		}
		for _, d := range a.docs {
			if d.Path == "" {
				continue
			}
			inDst := d.Path == dst || (isDir && a.isPathOrChild(d.Path, dst))
			inSrc := !copyMode && (d.Path == src || (isDir && a.isPathOrChild(d.Path, src)))
			if inDst && !inSrc {
				m.Hint = "Destination matches an already open tab"
				return
			}
		}
		if copyMode {
			if err := ws.Copy(a.ctx, src, dst, &info); err != nil {
				if errors.Is(err, workspace.ErrFileReplaced) {
					m.Hint = "Selected item changed on disk; try again"
					return
				}
				m.Hint = "Copy failed; check destination and permissions"
				a.showError(err)
				return
			}
		} else {
			if err := ws.Rename(a.ctx, src, dst, &info); err != nil {
				if errors.Is(err, workspace.ErrFileReplaced) {
					m.Hint = "Selected item changed on disk; try again"
					return
				}
				m.Hint = "Move failed; check destination and permissions"
				a.showError(err)
				return
			}
		}
		if !info.IsSymlink {
			if resolved, err := ws.EvalSymlinks(a.ctx, dst); err == nil {
				dst = resolved
			}
		}
		a.modal = nil
		if !copyMode {
			a.remapOpenPaths(src, dst, isDir)
		}
		a.expandAncestors(a.pathDir(dst))
		a.treePath = dst
		if isDir {
			a.newFileDir = dst
		} else {
			a.newFileDir = a.pathDir(dst)
		}
		a.scanTree()
		a.refreshGit()
		if a.searchQuery != "" {
			a.startWorkspaceSearch()
		}
		if copyMode {
			a.notify("Copied " + a.directoryLabel(src) + " → " + a.directoryLabel(dst))
		} else {
			a.notify("Moved " + a.directoryLabel(src) + " → " + a.directoryLabel(dst))
		}
	}
	a.setModal(m)
}

func copyPathExclusive(src, dst string) error {
	return workspace.CopyPathExclusive(src, dst)
}

func (a *App) confirmDeleteFolder(path string, info workspace.FileInfo) {
	if a.requireWritable() {
		return
	}
	if path == "" || path == a.root || !a.withinRoot(path) {
		a.notify("Cannot delete workspace root")
		return
	}
	ws := a.workspace()
	count, capped, _ := ws.CountEntries(a.ctx, path, 1000)
	dirtyCount := 0
	for _, d := range a.docs {
		if a.isPathOrChild(d.Path, path) && d.Dirty() {
			dirtyCount++
		}
	}
	actionLabel := "Delete empty folder from disk"
	hint := "Enter deletes folder · Esc cancels"
	if count > 0 {
		switch {
		case capped:
			actionLabel = "Delete folder and 1000+ items from disk"
		case count == 1:
			actionLabel = "Delete folder and 1 item from disk"
		default:
			actionLabel = fmt.Sprintf("Delete folder and %d items from disk", count)
		}
		hint = "Non-empty folder · Enter permanently deletes · Esc cancels"
	}
	if dirtyCount > 0 {
		hint = "Unsaved edits stay open · Enter deletes folder · Esc cancels"
	}
	a.setModal(&modal{
		Title:   "Delete folder " + a.directoryLabel(path) + "?",
		Compact: true,
		Hint:    hint,
		Items: []item{
			{Label: actionLabel, Action: func() {
				if err := ws.RemoveAll(a.ctx, path, &info); err != nil {
					if errors.Is(err, workspace.ErrFileReplaced) {
						a.notify("Folder was replaced; select it again before deleting")
						return
					}
					a.showError(err)
					return
				}
				kept := false
				for _, d := range append([]*editor.Document(nil), a.docs...) {
					if !a.isPathOrChild(d.Path, path) {
						continue
					}
					if d.Dirty() {
						d.Exists = false
						a.keepDocument(d)
						kept = true
					} else {
						a.closeDocument(d)
					}
				}
				for i := len(a.recentFiles) - 1; i >= 0; i-- {
					if a.isPathOrChild(a.recentFiles[i], path) {
						a.recentFiles = append(a.recentFiles[:i], a.recentFiles[i+1:]...)
					}
				}
				for p := range a.expanded {
					if a.isPathOrChild(p, path) {
						delete(a.expanded, p)
					}
				}
				if a.isPathOrChild(a.newFileDir, path) {
					parent := a.pathDir(path)
					if a.withinRoot(parent) {
						a.newFileDir = parent
					} else {
						a.newFileDir = a.root
					}
				}
				for doc, dir := range a.newFileDirs {
					if a.isPathOrChild(dir, path) {
						a.newFileDirs[doc] = a.root
					}
				}
				a.treePath = ""
				a.scanTree()
				a.refreshGit()
				if a.searchQuery != "" {
					a.startWorkspaceSearch()
				}
				if a.sidebar && a.sidebarView == "Explorer" {
					a.focus = "tree"
				}
				message := "Deleted folder " + a.pathBase(path)
				if kept {
					message += " · unsaved edits kept open"
				}
				a.notify(message)
			}},
			{Label: "Cancel"},
		},
	})
}
