package ui

import (
	"fmt"
	"os"
	"strings"

	"sunbook/internal/editor"
)

func (a *App) newFile() {
	a.openNewModal(false)
}

func (a *App) newFolder() {
	a.openNewModal(true)
}

func (a *App) openNewModal(folder bool) {
	if a.requireWritable() {
		return
	}
	dir := a.newFileDirectory()
	dirLabel := a.directoryLabel(dir)
	const fileHint = "Enter creates · Tab Folder · blank = Untitled"
	const folderHint = "Enter creates folder · Tab File · Esc cancels"
	m := &modal{InputEnabled: true, Compact: true}
	applyMode := func() {
		if folder {
			m.Title = "New Folder"
			m.Placeholder = "Folder name in " + dirLabel
			m.Hint = folderHint
		} else {
			m.Title = "New File"
			m.Placeholder = "Filename in " + dirLabel + " (optional)"
			m.Hint = fileHint
		}
	}
	applyMode()
	m.Changed = func(string) { applyMode() }
	m.Complete = func() {
		folder = !folder
		applyMode()
	}
	m.Accept = func(bool) {
		if folder {
			a.createFolder(m, dir, m.Input)
			return
		}
		raw := m.Input
		if strings.TrimSpace(raw) == "" {
			a.closeModal(true)
			a.newUntitled(dir)
			return
		}
		if a.hasTrailingPathSep(raw) {
			a.createFolder(m, dir, raw)
			return
		}
		path := a.resolveTargetPath(dir, raw)
		for _, d := range a.docs {
			if d.Path == path {
				m.Hint = "That file is already open; choose another name"
				return
			}
		}
		// Exclusive creation keeps existing files and symlinks intact.
		err := a.workspace().CreateFile(a.ctx, path)
		if err != nil {
			if os.IsExist(err) {
				m.Hint = "File already exists; choose another name or use Open"
			} else {
				m.Hint = "Could not create file; check the path and permissions"
				a.showError(fmt.Errorf("create file: %w", err))
			}
			return
		}
		if err = a.open(path); err != nil {
			a.showError(err)
			return
		}
		a.closeModal(true)
		a.expandAncestors(a.pathDir(path))
		a.scanTree()
		a.refreshGit()
		a.notify("Created " + a.pathBase(path))
	}
	a.setModal(m)
}

func (a *App) createFolder(m *modal, dir, raw string) {
	if strings.TrimSpace(raw) == "" {
		m.Hint = "Enter a folder name"
		return
	}
	path := a.resolveTargetPath(dir, raw)
	ws := a.workspace()
	if info, err := ws.Lstat(a.ctx, path); err == nil {
		if info.IsDir {
			m.Hint = "Folder already exists; choose another name"
		} else {
			m.Hint = "A file with that name already exists; choose another name"
		}
		return
	}
	if err := ws.MkdirAll(a.ctx, path, 0755); err != nil {
		m.Hint = "Could not create folder; check the path and permissions"
		a.showError(fmt.Errorf("create folder: %w", err))
		return
	}
	if resolved, err := ws.EvalSymlinks(a.ctx, path); err == nil {
		path = resolved
	}
	a.closeModal(true)
	if a.withinRoot(path) {
		a.expandAncestors(path)
		a.treePath = path
		a.newFileDir = path
	}
	a.scanTree()
	a.notify("Created folder " + a.pathBase(path))
}

func hasTrailingPathSeparator(path string) bool {
	if strings.HasSuffix(path, "/") {
		return true
	}
	return os.PathSeparator != '/' && strings.HasSuffix(path, string(os.PathSeparator))
}

func (a *App) resolveTargetPath(dir, raw string) string {
	path := raw
	if !a.pathIsAbs(path) {
		path = a.pathJoin(dir, path)
	}
	clean := a.pathClean(path)
	if clean == a.pathDir(clean) {
		return clean
	}
	ws := a.workspace()
	cur := a.pathDir(clean)
	tail := []string{a.pathBase(clean)}
	for {
		if resolved, err := ws.EvalSymlinks(a.ctx, cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = a.pathJoin(resolved, tail[i])
			}
			return resolved
		}
		parent := a.pathDir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, a.pathBase(cur))
		cur = parent
	}
}

func (a *App) withinRoot(path string) bool {
	rel, err := a.pathRel(a.root, path)
	if err != nil {
		return false
	}
	slashed := a.pathToSlash(rel)
	return slashed != ".." && !strings.HasPrefix(slashed, "../")
}

func (a *App) expandAncestors(path string) {
	for parent := path; parent != a.root && parent != a.pathDir(parent); parent = a.pathDir(parent) {
		if !a.withinRoot(parent) {
			break
		}
		a.expanded[parent] = true
	}
}

func (a *App) newUntitled(dir string) {
	if a.requireWritable() {
		return
	}
	d := editor.New()
	d.SetStore(a.workspace().FileStore())
	if a.newFileDirs == nil {
		a.newFileDirs = map[*editor.Document]string{}
	}
	a.newFileDirs[d] = dir
	a.addDocument(d)
}

func (a *App) newFileDirectory() string {
	if a.newFileDir != "" {
		if info, err := a.workspace().Stat(a.ctx, a.newFileDir); err == nil && info.IsDir {
			return a.newFileDir
		}
	}
	return a.root
}

func (a *App) directoryLabel(dir string) string {
	if dir == a.root {
		return "workspace"
	}
	if rel, err := a.pathRel(a.root, dir); err == nil {
		return a.pathToSlash(rel)
	}
	return dir
}
