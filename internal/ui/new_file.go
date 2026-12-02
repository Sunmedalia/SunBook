package ui

import (
	"fmt"
	"os"
	"path/filepath"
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
			a.modal = nil
			a.newUntitled(dir)
			return
		}
		if hasTrailingPathSeparator(raw) {
			a.createFolder(m, dir, raw)
			return
		}
		path := resolveTargetPath(dir, raw)
		for _, d := range a.docs {
			if d.Path == path {
				m.Hint = "That file is already open; choose another name"
				return
			}
		}
		// Exclusive creation keeps existing files and symlinks intact.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err == nil {
			err = f.Close()
		}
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
		a.modal = nil
		a.expandAncestors(filepath.Dir(path))
		a.scanTree()
		a.refreshGit()
		a.notify("Created " + filepath.Base(path))
	}
	a.setModal(m)
}

func (a *App) createFolder(m *modal, dir, raw string) {
	if strings.TrimSpace(raw) == "" {
		m.Hint = "Enter a folder name"
		return
	}
	path := resolveTargetPath(dir, raw)
	if info, err := os.Lstat(path); err == nil {
		if info.IsDir() {
			m.Hint = "Folder already exists; choose another name"
		} else {
			m.Hint = "A file with that name already exists; choose another name"
		}
		return
	}
	if err := os.MkdirAll(path, 0755); err != nil {
		m.Hint = "Could not create folder; check the path and permissions"
		a.showError(fmt.Errorf("create folder: %w", err))
		return
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	a.modal = nil
	if a.withinRoot(path) {
		a.expandAncestors(path)
		a.treePath = path
		a.newFileDir = path
	}
	a.scanTree()
	a.notify("Created folder " + filepath.Base(path))
}

func hasTrailingPathSeparator(path string) bool {
	if strings.HasSuffix(path, "/") {
		return true
	}
	return os.PathSeparator != '/' && strings.HasSuffix(path, string(os.PathSeparator))
}

func resolveTargetPath(dir, raw string) string {
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	clean := filepath.Clean(path)
	if clean == filepath.Dir(clean) {
		return clean
	}
	cur := filepath.Dir(clean)
	tail := []string{filepath.Base(clean)}
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func (a *App) withinRoot(path string) bool {
	rel, err := filepath.Rel(a.root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (a *App) expandAncestors(path string) {
	for parent := path; parent != a.root && parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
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
	if a.newFileDirs == nil {
		a.newFileDirs = map[*editor.Document]string{}
	}
	a.newFileDirs[d] = dir
	a.addDocument(d)
}

func (a *App) newFileDirectory() string {
	if a.newFileDir != "" {
		if info, err := os.Stat(a.newFileDir); err == nil && info.IsDir() {
			return a.newFileDir
		}
	}
	return a.root
}

func (a *App) directoryLabel(dir string) string {
	if dir == a.root {
		return "workspace"
	}
	if rel, err := filepath.Rel(a.root, dir); err == nil {
		return filepath.ToSlash(rel)
	}
	return dir
}
