package ui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/workspace"
)

const (
	watchGitDebounce         = 200 * time.Millisecond
	watchGitSlowRepoDebounce = 2 * time.Second
	watchTreeDebounce        = 150 * time.Millisecond
	watcherDiskPollInterval  = 30 * time.Second
	watcherDetachedPollDelay = 60 * time.Second
)

func (a *App) initWorkspaceWatcher() {
	a.closeWorkspaceWatcher()
	ws := a.workspace()
	if ws == nil {
		return
	}
	w, err := ws.NewWatcher()
	if err != nil || w == nil {
		return
	}
	a.watcher = w
	a.watcherBackend = ws
	a.watcherDegraded = false
	a.syncWatchDirs()
}

func (a *App) closeWorkspaceWatcher() {
	if a.watcher != nil {
		_ = a.watcher.Close()
		a.watcher = nil
	}
	a.watcherBackend = nil
	a.watcherDegraded = false
	a.watchGitDue = zeroTime
	a.watchTreeDue = zeroTime
}

func (a *App) watcherEvents() <-chan workspace.WatchBatch {
	if a.watcher == nil {
		return nil
	}
	return a.watcher.Events()
}

func (a *App) watcherActiveHealthy() bool {
	return a.watcher != nil && !a.watcherDegraded
}

func (a *App) tightenFallbackPollDeadline() {
	if a.nextDisk.IsZero() {
		return
	}
	delay := 2 * time.Second
	if a.isDetached() {
		delay = 15 * time.Second
	}
	earliest := time.Now().Add(delay)
	if a.nextDisk.After(earliest) {
		a.nextDisk = earliest
	}
}

func isIgnoredWatchDirName(name string) bool {
	switch name {
	case ".git", "node_modules", "vendor", ".worktrees", "target", "dist", "__pycache__", ".venv", "venv", ".next", ".nuxt", ".cache":
		return true
	}
	return false
}

// syncWatchDirs pushes the priority-ordered directory watch list to a.watcher:
//  1. Config dir, open document parent dirs, and .editorconfig ancestor dirs
//  2. Git metadata dirs (.git, refs/heads, refs/remotes)
//  3. Workspace root and expanded Explorer directories (filtering high-noise dirs)
func (a *App) syncWatchDirs() {
	if a.watcher == nil {
		return
	}
	dirs := make([]string, 0, 16+len(a.docs)+len(a.expanded))
	addDir := func(d string) {
		if d != "" {
			dirs = append(dirs, filepath.Clean(d))
		}
	}

	// Tier 1: config directory, open document parents, and .editorconfig ancestors.
	if a.cfg.FilePath != "" {
		addDir(filepath.Dir(canonicalFSPath(a.cfg.FilePath)))
		addDir(filepath.Dir(a.cfg.FilePath))
	}
	for _, d := range a.docs {
		if d != nil && d.Path != "" {
			addDir(filepath.Dir(d.Path))
		}
	}
	if a.root != "" {
		for cur := filepath.Clean(a.root); ; {
			addDir(cur)
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}

	// Tier 2: Git metadata directories (handles both standard repos and linked worktrees).
	if !a.readOnly {
		gitRoot := a.resolvedGitRoot()
		if gitRoot == "" && a.root != "" {
			gitRoot = a.root
		}
		for _, gd := range a.gitWatchDirs(gitRoot) {
			addDir(gd)
		}
	}

	// Tier 3: workspace root and expanded Explorer directories.
	addDir(a.root)
	if len(a.expanded) > 0 {
		expDirs := make([]string, 0, len(a.expanded))
		for dir, open := range a.expanded {
			if !open || dir == "" {
				continue
			}
			if hasIgnoredWatchSegment(a.root, dir) {
				continue
			}
			expDirs = append(expDirs, dir)
		}
		sort.Strings(expDirs)
		for _, dir := range expDirs {
			addDir(dir)
		}
	}

	_, degraded := a.watcher.SyncDirs(dirs)
	a.watcherDegraded = degraded
}

func hasIgnoredWatchSegment(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if isIgnoredWatchDirName(part) {
			return true
		}
	}
	return false
}

func (a *App) gitWatchDirs(gitRoot string) []string {
	if gitRoot == "" {
		return nil
	}
	if a.cachedGitWatchRoot == gitRoot {
		return a.cachedGitWatchDirs
	}
	dirs := workspace.ResolveGitWatchDirs(gitRoot)
	a.cachedGitWatchRoot = gitRoot
	a.cachedGitWatchDirs = dirs
	return dirs
}

func (a *App) handleWatchBatch(batch workspace.WatchBatch) {
	if batch.Overflow {
		a.workspace().InvalidateSearchCacheAll()
		a.reloadConfigFromDisk(false, true)
		a.invalidateEditorConfigCache()
		if a.refreshAllDocSettings() {
			a.invalidate()
		}
		a.pollFiles(false)
		if !a.readOnly {
			a.scheduleWatchGitRefresh()
		}
		a.scheduleWatchTreeRefresh()
		return
	}
	if len(batch.Events) == 0 {
		return
	}

	cfgPath := ""
	if a.cfg.FilePath != "" {
		cfgPath = canonicalFSPath(a.cfg.FilePath)
	}

	gitRoot := a.resolvedGitRoot()
	gitDirs := a.gitWatchDirs(gitRoot)

	rootClean := filepath.Clean(a.root)
	rootPrefix := ""
	if rootClean != "" {
		rootPrefix = rootClean + string(filepath.Separator)
	}

	openByPath := make(map[string]*editor.Document, len(a.docs))
	for _, d := range a.docs {
		if d != nil && d.Path != "" {
			openByPath[filepath.Clean(d.Path)] = d
			openByPath[canonicalFSPath(d.Path)] = d
		}
	}

	var (
		reloadConfig bool
		reloadEC     bool
		refreshGit   bool
		refreshTree  bool
		targetedDocs []*editor.Document
		seenDocs     = make(map[*editor.Document]bool)
		createdPaths []string
		removedPaths []string
		lspEvents    []lsp.FileEvent
		changedCache []string
		treeDirty    bool
	)

	for _, ev := range batch.Events {
		if ev.Path == "" {
			continue
		}
		clean := filepath.Clean(ev.Path)
		changedCache = append(changedCache, clean)
		if ev.Op&(workspace.WatchCreate|workspace.WatchRemove|workspace.WatchRename) != 0 {
			treeDirty = true
		}
		canon := canonicalFSPath(clean)

		if cfgPath != "" && (clean == cfgPath || canon == cfgPath) {
			reloadConfig = true
		}
		if filepath.Base(clean) == ".editorconfig" {
			reloadEC = true
		}
		if d := openByPath[clean]; d != nil && !seenDocs[d] {
			seenDocs[d] = true
			targetedDocs = append(targetedDocs, d)
		} else if d := openByPath[canon]; d != nil && !seenDocs[d] {
			seenDocs[d] = true
			targetedDocs = append(targetedDocs, d)
		}

		isGitMeta := false
		for _, gd := range gitDirs {
			if clean == gd || strings.HasPrefix(clean, gd+string(filepath.Separator)) {
				isGitMeta = true
				break
			}
		}
		if isGitMeta {
			if !a.readOnly {
				refreshGit = true
			}
			continue
		}

		inWorkspace := rootPrefix != "" && (clean == rootClean || strings.HasPrefix(clean, rootPrefix))
		ignored := inWorkspace && hasIgnoredWatchSegment(rootClean, clean)

		if inWorkspace && !ignored {
			if !a.readOnly {
				refreshGit = true
			}
			if ev.Op&(workspace.WatchCreate|workspace.WatchRemove|workspace.WatchRename) != 0 {
				refreshTree = true
				if ev.Op&workspace.WatchCreate != 0 {
					if st, err := os.Stat(clean); err == nil && st.Mode().IsRegular() {
						createdPaths = append(createdPaths, clean)
					}
				}
				if ev.Op&(workspace.WatchRemove|workspace.WatchRename) != 0 {
					if _, err := os.Stat(clean); os.IsNotExist(err) {
						removedPaths = append(removedPaths, clean)
					}
				}
			}
			if ct := watchOpToLSPChangeType(ev.Op); ct != 0 {
				lspEvents = append(lspEvents, lsp.FileEvent{URI: a.lspURI(clean), Type: ct})
				a.invalidateDirSymbols(filepath.Dir(clean))
			}
		}
	}

	if len(changedCache) > 0 {
		a.workspace().InvalidateSearchCache(changedCache, treeDirty)
	}

	if reloadConfig {
		a.reloadConfigFromDisk(false, true)
	}
	if reloadEC {
		a.invalidateEditorConfigCache()
		if a.refreshAllDocSettings() {
			a.invalidate()
		}
	}
	if len(targetedDocs) > 0 {
		a.pollOpenDocs(targetedDocs, false)
	}
	if refreshGit && !a.readOnly {
		a.scheduleWatchGitRefresh()
	}
	if refreshTree {
		a.applyIncrementalTreeIndex(createdPaths, removedPaths)
		a.scheduleWatchTreeRefresh()
	}
	if len(lspEvents) > 0 {
		a.dispatchLSPWatchedFiles(lspEvents)
	}
}

func watchOpToLSPChangeType(op workspace.WatchOp) int {
	switch {
	case op&workspace.WatchCreate != 0:
		return lsp.FileChangeCreated
	case op&(workspace.WatchRemove|workspace.WatchRename) != 0:
		return lsp.FileChangeDeleted
	case op&workspace.WatchWrite != 0:
		return lsp.FileChangeChanged
	default:
		return 0
	}
}

func (a *App) scheduleWatchGitRefresh() {
	delay := watchGitDebounce
	if root := a.resolvedGitRoot(); root != "" && gitservice.IsSlowRepo(root) {
		delay = watchGitSlowRepoDebounce
	}
	a.watchGitDue = time.Now().Add(delay)
}

func (a *App) scheduleWatchTreeRefresh() {
	a.watchTreeDue = time.Now().Add(watchTreeDebounce)
}

func (a *App) dispatchLSPWatchedFiles(events []lsp.FileEvent) {
	if len(events) == 0 || len(a.clients) == 0 {
		return
	}
	for _, c := range a.clients {
		if c != nil {
			c.NotifyWatchedFiles(events)
		}
	}
}

func (a *App) notifyLSPFileEvent(path string, changeType int) {
	if path == "" || len(a.clients) == 0 {
		return
	}
	a.dispatchLSPWatchedFiles([]lsp.FileEvent{{URI: a.lspURI(filepath.Clean(path)), Type: changeType}})
}

// applyIncrementalTreeIndex updates the cached flat file index in place for
// newly created or removed files so Quick Open stays up to date without a full re-walk.
func (a *App) applyIncrementalTreeIndex(created, removed []string) {
	if !a.treeIndexReady || (len(created) == 0 && len(removed) == 0) {
		return
	}
	changed := false
	paths := a.treeFiles.Paths
	if len(removed) > 0 && len(paths) > 0 {
		drop := make(map[string]struct{}, len(removed))
		for _, p := range removed {
			drop[filepath.Clean(p)] = struct{}{}
		}
		kept := make([]string, 0, len(paths))
		for _, p := range paths {
			if _, rm := drop[filepath.Clean(p)]; rm {
				changed = true
				continue
			}
			kept = append(kept, p)
		}
		paths = kept
	}
	if len(created) > 0 {
		existing := make(map[string]struct{}, len(paths))
		for _, p := range paths {
			existing[filepath.Clean(p)] = struct{}{}
		}
		for _, p := range created {
			clean := filepath.Clean(p)
			if _, ok := existing[clean]; ok {
				continue
			}
			existing[clean] = struct{}{}
			paths = append(paths, clean)
			changed = true
		}
	}
	if !changed {
		return
	}
	sort.Strings(paths)
	a.setTreeIndex(newFileIndex(a.root, paths))
}
