package ui

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"sunbook/internal/editor"
	"sunbook/internal/lsp"
)

func isPathOrChild(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	cleanPath := filepath.Clean(path)
	cleanRoot := filepath.Clean(root)
	if cleanPath == cleanRoot {
		return true
	}
	prefix := cleanRoot
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(cleanPath, prefix)
}

func remapSubpath(path, oldRoot, newRoot string, isDir bool) (string, bool) {
	if path == "" || oldRoot == "" {
		return path, false
	}
	cleanPath := filepath.Clean(path)
	cleanOld := filepath.Clean(oldRoot)
	if !isDir {
		if cleanPath == cleanOld {
			return newRoot, true
		}
		return path, false
	}
	if cleanPath == cleanOld {
		return newRoot, true
	}
	if !isPathOrChild(cleanPath, cleanOld) {
		return path, false
	}
	rel, err := filepath.Rel(cleanOld, cleanPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path, false
	}
	return filepath.Join(newRoot, rel), true
}

func (a *App) remapOpenPaths(oldPath, newPath string, isDir bool) {
	for _, d := range a.docs {
		updated, ok := remapSubpath(d.Path, oldPath, newPath, isDir)
		if !ok || updated == d.Path {
			continue
		}
		prev := d.Path
		if c := a.opened[d]; c != nil {
			c.CloseDocument(prev)
			delete(a.opened, d)
		}
		delete(a.diagnostics, lsp.URI(prev))
		delete(a.diagnosticCache, d)
		delete(a.fileStates, d)
		delete(a.highlightPending, d)
		a.onGitDocumentClosed(d)
		d.Path = updated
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
		if updated, ok := remapSubpath(recent, oldPath, newPath, isDir); ok {
			a.recentFiles[i] = updated
		}
	}
	if isDir {
		if len(a.expanded) > 0 {
			next := make(map[string]bool, len(a.expanded))
			for p, open := range a.expanded {
				if updated, ok := remapSubpath(p, oldPath, newPath, true); ok {
					next[updated] = open
				} else {
					next[p] = open
				}
			}
			a.expanded = next
		}
		for doc, dir := range a.newFileDirs {
			if updated, ok := remapSubpath(dir, oldPath, newPath, true); ok {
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
	info, err := os.Lstat(src)
	if err != nil {
		a.showError(err)
		return
	}
	isDir := info.IsDir()
	const defaultHint = "Enter renames · Ctrl+U clears · Esc cancels"
	m := &modal{
		Title:        "Rename " + filepath.Base(src),
		Input:        filepath.Base(src),
		Placeholder:  "New name for " + filepath.Base(src),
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
		dst := resolveTargetPath(filepath.Dir(src), raw)
		if dst == src {
			a.modal = nil
			return
		}
		if !a.withinRoot(dst) || dst == a.root {
			m.Hint = "Destination must stay inside the workspace"
			return
		}
		if isDir && isPathOrChild(dst, src) {
			m.Hint = "Cannot rename a folder into itself"
			return
		}
		if dstInfo, err := os.Lstat(dst); err == nil {
			caseOnly := filepath.Dir(src) == filepath.Dir(dst) &&
				strings.EqualFold(filepath.Base(src), filepath.Base(dst)) &&
				filepath.Base(src) != filepath.Base(dst) &&
				os.SameFile(info, dstInfo)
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
			inDst := d.Path == dst || (isDir && isPathOrChild(d.Path, dst))
			inSrc := d.Path == src || (isDir && isPathOrChild(d.Path, src))
			if inDst && !inSrc {
				m.Hint = "Destination matches an already open tab"
				return
			}
		}
		current, err := os.Lstat(src)
		if err != nil {
			a.showError(err)
			return
		}
		if !os.SameFile(info, current) {
			m.Hint = "Selected item changed on disk; reopen rename"
			return
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			m.Hint = "Could not create parent folder"
			a.showError(err)
			return
		}
		if err := os.Rename(src, dst); err != nil {
			m.Hint = "Rename failed; check path and permissions"
			a.showError(err)
			return
		}
		if info.Mode()&os.ModeSymlink == 0 {
			if resolved, err := filepath.EvalSymlinks(dst); err == nil {
				dst = resolved
			}
		}
		a.modal = nil
		a.remapOpenPaths(src, dst, isDir)
		a.expandAncestors(filepath.Dir(dst))
		a.treePath = dst
		if isDir {
			a.newFileDir = dst
		} else {
			a.newFileDir = filepath.Dir(dst)
		}
		a.fileClick = fileClick{}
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
	info, err := os.Lstat(src)
	if err != nil {
		a.showError(err)
		return
	}
	isDir := info.IsDir()
	initial := filepath.Base(src)
	if rel, err := filepath.Rel(a.root, src); err == nil {
		initial = filepath.ToSlash(rel)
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
			m.Title = "Copy " + filepath.Base(src)
			m.Hint = copyHint
		} else {
			m.Title = "Move " + filepath.Base(src)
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
		trailingSep := hasTrailingPathSeparator(raw)
		dst := resolveTargetPath(a.root, raw)
		if trailingSep {
			dst = filepath.Join(dst, filepath.Base(src))
		} else if st, err := os.Stat(dst); err == nil && st.IsDir() && dst != src {
			dst = filepath.Join(dst, filepath.Base(src))
		}
		if !a.withinRoot(dst) || dst == a.root {
			m.Hint = "Destination must stay inside the workspace"
			return
		}
		if dst == src {
			m.Hint = "Choose a different destination path"
			return
		}
		if isDir && isPathOrChild(dst, src) {
			m.Hint = "Cannot move or copy a folder into itself"
			return
		}
		if _, err := os.Lstat(dst); err == nil {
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
			inDst := d.Path == dst || (isDir && isPathOrChild(d.Path, dst))
			inSrc := !copyMode && (d.Path == src || (isDir && isPathOrChild(d.Path, src)))
			if inDst && !inSrc {
				m.Hint = "Destination matches an already open tab"
				return
			}
		}
		current, err := os.Lstat(src)
		if err != nil {
			a.showError(err)
			return
		}
		if !os.SameFile(info, current) {
			m.Hint = "Selected item changed on disk; try again"
			return
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			m.Hint = "Could not create destination folder"
			a.showError(err)
			return
		}
		if copyMode {
			if err := copyPathExclusive(src, dst); err != nil {
				m.Hint = "Copy failed; check destination and permissions"
				a.showError(err)
				return
			}
		} else {
			if err := os.Rename(src, dst); err != nil {
				m.Hint = "Move failed; check destination and permissions"
				a.showError(err)
				return
			}
		}
		if info.Mode()&os.ModeSymlink == 0 {
			if resolved, err := filepath.EvalSymlinks(dst); err == nil {
				dst = resolved
			}
		}
		a.modal = nil
		if !copyMode {
			a.remapOpenPaths(src, dst, isDir)
		}
		a.expandAncestors(filepath.Dir(dst))
		a.treePath = dst
		if isDir {
			a.newFileDir = dst
		} else {
			a.newFileDir = filepath.Dir(dst)
		}
		a.fileClick = fileClick{}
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
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if info.IsDir() {
		if err := os.Mkdir(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			_ = os.RemoveAll(dst)
			return err
		}
		for _, entry := range entries {
			if err := copyPathExclusive(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())); err != nil {
				_ = os.RemoveAll(dst)
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cannot copy special file %s", filepath.Base(src))
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

func countFolderEntries(root string, limit int) (int, bool) {
	count := 0
	capped := false
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		count++
		if count >= limit {
			capped = true
			return filepath.SkipAll
		}
		return nil
	})
	return count, capped
}

func (a *App) confirmDeleteFolder(path string, info os.FileInfo) {
	if a.requireWritable() {
		return
	}
	if path == "" || path == a.root || !a.withinRoot(path) {
		a.notify("Cannot delete workspace root")
		return
	}
	count, capped := countFolderEntries(path, 1000)
	dirtyCount := 0
	for _, d := range a.docs {
		if isPathOrChild(d.Path, path) && d.Dirty() {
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
				current, err := os.Lstat(path)
				if err != nil {
					a.showError(err)
					return
				}
				if !current.IsDir() || !os.SameFile(info, current) {
					a.notify("Folder was replaced; select it again before deleting")
					return
				}
				if err := os.RemoveAll(path); err != nil {
					a.showError(err)
					return
				}
				kept := false
				for _, d := range append([]*editor.Document(nil), a.docs...) {
					if !isPathOrChild(d.Path, path) {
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
					if isPathOrChild(a.recentFiles[i], path) {
						a.recentFiles = append(a.recentFiles[:i], a.recentFiles[i+1:]...)
					}
				}
				for p := range a.expanded {
					if isPathOrChild(p, path) {
						delete(a.expanded, p)
					}
				}
				if isPathOrChild(a.newFileDir, path) {
					parent := filepath.Dir(path)
					if a.withinRoot(parent) {
						a.newFileDir = parent
					} else {
						a.newFileDir = a.root
					}
				}
				for doc, dir := range a.newFileDirs {
					if isPathOrChild(dir, path) {
						a.newFileDirs[doc] = a.root
					}
				}
				a.treePath = ""
				a.fileClick = fileClick{}
				a.scanTree()
				a.refreshGit()
				if a.searchQuery != "" {
					a.startWorkspaceSearch()
				}
				if a.sidebar && a.sidebarView == "Explorer" {
					a.focus = "tree"
				}
				message := "Deleted folder " + filepath.Base(path)
				if kept {
					message += " · unsaved edits kept open"
				}
				a.notify(message)
			}},
			{Label: "Cancel"},
		},
	})
}
