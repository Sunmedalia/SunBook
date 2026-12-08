package ui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sunbook/internal/config"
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
	if ws == nil || ws.Target().IsRemote {
		return
	}
	w, err := ws.NewWatcher()
	if err != nil || w == nil {
		return
	}
	a.watcher = w
	a.watcherDegraded = false
	a.syncWatchDirs()
}

func (a *App) closeWorkspaceWatcher() {
	if a.watcher != nil {
		_ = a.watcher.Close()
		a.watcher = nil
	}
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
	return a.watcher != nil && !a.watcherDegraded && !a.isRemote()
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
	for _, hintDir := range a.reviewExtraWatchDirs() {
		addDir(hintDir)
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
	gitRoot := a.resolvedGitRoot()
	if gitRoot == "" && a.root != "" {
		gitRoot = a.root
	}
	for _, gd := range workspace.ResolveGitWatchDirs(gitRoot) {
		addDir(gd)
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

func (a *App) handleWatchBatch(batch workspace.WatchBatch) {
	if a.isRemote() {
		return
	}
	if batch.Overflow {
		a.reloadConfigFromDisk(false, true)
		a.invalidateEditorConfigCache()
		if a.refreshAllDocSettings() {
			a.invalidate()
		}
		a.pollFiles(false)
		a.scheduleWatchGitRefresh()
		a.scheduleWatchTreeRefresh()
		if name, src, active := a.detectActiveExternalAgent(); active {
			a.syncGitAgentChangesAsync(src, name, false)
		}
		return
	}
	if len(batch.Events) == 0 {
		return
	}

	cfgPath := ""
	pluginSettingsPath := ""
	if a.cfg.FilePath != "" {
		cfgPath = canonicalFSPath(a.cfg.FilePath)
		pluginSettingsPath = canonicalFSPath(config.PluginSettingsPath(a.cfg.FilePath))
	}

	gitRoot := a.resolvedGitRoot()
	gitDirs := workspace.ResolveGitWatchDirs(gitRoot)
	rootPrefix := ""
	if a.root != "" {
		rootPrefix = filepath.Clean(a.root) + string(filepath.Separator)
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
		reviewEvents []workspace.WatchEvent
	)

	for _, ev := range batch.Events {
		clean := filepath.Clean(ev.Path)
		canon := canonicalFSPath(clean)

		if cfgPath != "" && (clean == cfgPath || canon == cfgPath || clean == pluginSettingsPath || canon == pluginSettingsPath) {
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
			refreshGit = true
			continue
		}

		inWorkspace := rootPrefix != "" && (clean == filepath.Clean(a.root) || strings.HasPrefix(clean, rootPrefix))
		if inWorkspace && !hasIgnoredWatchSegment(a.root, clean) {
			refreshGit = true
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
				a.invalidateDirSymbols(a.pathDir(clean))
			}
			reviewEvents = append(reviewEvents, workspace.WatchEvent{Path: clean, Op: ev.Op})
		}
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
	if refreshGit {
		a.scheduleWatchGitRefresh()
	}
	if refreshTree {
		a.applyIncrementalTreeIndex(createdPaths, removedPaths)
		a.scheduleWatchTreeRefresh()
	}
	if len(lspEvents) > 0 {
		a.dispatchLSPWatchedFiles(lspEvents)
	}
	if len(reviewEvents) > 0 {
		a.onExternalWatchEvents(reviewEvents)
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
	a.dispatchLSPWatchedFiles([]lsp.FileEvent{{URI: a.lspURI(a.pathClean(path)), Type: changeType}})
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
