package ui

import (
	"os"
	stdpath "path"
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
	if ws == nil {
		return
	}
	if ws.Target().IsRemote && !a.cfg.EffectiveSSHRemoteWatcher() {
		return
	}
	w, err := ws.NewWatcher()
	if err != nil || w == nil {
		return
	}
	a.watcher = w
	a.watcherBackend = ws
	a.remoteGitWatchDirs = nil
	if sw, ok := w.(workspace.SpecWatcher); ok {
		a.watcherDegraded = true
		sw.SetStatusListener(func(st workspace.WatcherStatus) {
			a.postQuiet(func() {
				if a.watcher != w {
					return
				}
				if st.Unsupported {
					a.watcher = nil
					a.watcherBackend = nil
					a.watcherDegraded = false
					a.remoteGitWatchDirs = nil
					a.tightenFallbackPollDeadline()
					return
				}
				wasHealthy := a.watcherActiveHealthy()
				a.watcherDegraded = st.Degraded
				a.remoteGitWatchDirs = append([]string(nil), st.GitDirs...)
				if wasHealthy && !a.watcherActiveHealthy() {
					a.tightenFallbackPollDeadline()
				}
			})
		})
	} else {
		a.watcherDegraded = false
	}
	a.syncWatchDirs()
}

func (a *App) closeWorkspaceWatcher() {
	if a.watcher != nil {
		_ = a.watcher.Close()
		a.watcher = nil
	}
	a.watcherBackend = nil
	a.watcherDegraded = false
	a.remoteGitWatchDirs = nil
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
	if a.watcher == nil || a.watcherDegraded {
		return false
	}
	if a.isRemote() {
		return a.workspace().ConnState() == workspace.StateConnected
	}
	return true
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

func cleanWatchPath(p string, posix bool) string {
	if p == "" {
		return ""
	}
	if posix {
		return stdpath.Clean(p)
	}
	return filepath.Clean(p)
}

func isPathInRemoteDir(dir, target string) bool {
	dir = stdpath.Clean(dir)
	target = stdpath.Clean(target)
	if dir == "" || target == "" {
		return false
	}
	if target == dir {
		return true
	}
	if dir == "/" {
		return strings.HasPrefix(target, "/")
	}
	return strings.HasPrefix(target, dir+"/")
}

func hasIgnoredWatchSegmentRemote(root, target string) bool {
	root = stdpath.Clean(root)
	target = stdpath.Clean(target)
	if root == "" || target == "" || target == root {
		return false
	}
	var rel string
	if root == "/" {
		if !strings.HasPrefix(target, "/") {
			return false
		}
		rel = strings.TrimPrefix(target, "/")
	} else if strings.HasPrefix(target, root+"/") {
		rel = strings.TrimPrefix(target, root+"/")
	} else {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if isIgnoredWatchDirName(part) {
			return true
		}
	}
	return false
}

// syncWatchDirs pushes the priority-ordered directory watch list to a.watcher:
//  1. Config dir (local only), open document parent dirs, and .editorconfig ancestor dirs
//  2. Git metadata dirs (.git, refs/heads, refs/remotes; resolved host-side on Remote-SSH)
//  3. Workspace root and expanded Explorer directories (filtering high-noise dirs)
func (a *App) syncWatchDirs() {
	if a.watcher == nil {
		return
	}
	if a.isRemote() {
		a.syncRemoteWatchDirs()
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
	if !a.readOnly {
		gitRoot := a.resolvedGitRoot()
		if gitRoot == "" && a.root != "" {
			gitRoot = a.root
		}
		for _, gd := range workspace.ResolveGitWatchDirs(gitRoot) {
			addDir(gd)
		}
	}

	// Tier 3: workspace root, .sunbook config directory (if present), and expanded Explorer directories.
	addDir(a.root)
	if a.root != "" {
		addDir(filepath.Join(a.root, ".sunbook"))
	}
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

func (a *App) syncRemoteWatchDirs() {
	posix := a.usesRemotePOSIXPaths()
	rootClean := cleanWatchPath(a.root, posix)
	rootPrefix := ""
	if !posix && rootClean != "" {
		rootPrefix = rootClean + string(filepath.Separator)
	}
	inRoot := func(target string) bool {
		if rootClean == "" || target == "" {
			return false
		}
		if posix {
			return isPathInRemoteDir(rootClean, target)
		}
		return target == rootClean || strings.HasPrefix(target, rootPrefix)
	}

	priority := make([]string, 0, 8+len(a.docs)*2)
	addPrio := func(d string) {
		if d != "" {
			priority = append(priority, cleanWatchPath(d, posix))
		}
	}
	// Tier 1 (Remote): open document parent dirs and .editorconfig ancestors
	// bounded at workspace root (never send local a.cfg.FilePath to remote host).
	for _, d := range a.docs {
		if d == nil || d.Path == "" {
			continue
		}
		docDir := a.pathDir(cleanWatchPath(d.Path, posix))
		addPrio(docDir)
		if inRoot(docDir) {
			for cur := docDir; cur != "" && cur != rootClean; {
				parent := a.pathDir(cur)
				if parent == cur {
					break
				}
				addPrio(parent)
				cur = parent
			}
		}
	}
	if rootClean != "" {
		addPrio(rootClean)
	}

	// Tier 2 (Remote): pass cleaned GitRoot so the remote server resolves
	// symlinks and .git/worktree metadata directories on its own filesystem.
	gitRoot := ""
	if !a.readOnly {
		if raw := strings.TrimSpace(a.git.Root); raw != "" {
			gitRoot = cleanWatchPath(raw, posix)
		} else {
			gitRoot = rootClean
		}
	}

	// Tier 3 (Remote): workspace root, .sunbook config directory, and expanded Explorer directories.
	dirs := make([]string, 0, 2+len(a.expanded))
	if rootClean != "" {
		dirs = append(dirs, rootClean)
		dirs = append(dirs, cleanWatchPath(a.pathJoin(rootClean, ".sunbook"), posix))
	}
	if len(a.expanded) > 0 {
		expDirs := make([]string, 0, len(a.expanded))
		for dir, open := range a.expanded {
			if !open || dir == "" {
				continue
			}
			clean := cleanWatchPath(dir, posix)
			if rootClean != "" {
				if posix && hasIgnoredWatchSegmentRemote(rootClean, clean) {
					continue
				}
				if !posix && hasIgnoredWatchSegment(rootClean, clean) {
					continue
				}
			}
			expDirs = append(expDirs, clean)
		}
		sort.Strings(expDirs)
		dirs = append(dirs, expDirs...)
	}

	spec := workspace.WatchSyncSpec{
		PriorityDirs: priority,
		GitRoot:      gitRoot,
		Dirs:         dirs,
	}
	if sw, ok := a.watcher.(workspace.SpecWatcher); ok {
		_, degraded := sw.SyncSpec(spec)
		a.watcherDegraded = degraded
		return
	}
	flat := make([]string, 0, len(priority)+len(dirs))
	flat = append(flat, priority...)
	flat = append(flat, dirs...)
	_, degraded := a.watcher.SyncDirs(flat)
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
	remote := a.isRemote()
	posix := a.usesRemotePOSIXPaths()
	if batch.Overflow {
		if !remote {
			a.reloadConfigFromDisk(false, true)
		}
		a.invalidateEditorConfigCache()
		if !remote || a.workspace().ConnState() == workspace.StateConnected {
			if a.refreshAllDocSettings() {
				a.invalidate()
			}
		}
		a.pollFiles(false)
		if !a.readOnly {
			a.scheduleWatchGitRefresh()
		}
		a.scheduleWatchTreeRefresh()
		if a.acp != nil {
			a.acp.skillsCacheLoaded = false
		}
		a.onWorkspaceMCPFilesChanged()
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
	if !remote && a.cfg.FilePath != "" {
		cfgPath = canonicalFSPath(a.cfg.FilePath)
		pluginSettingsPath = canonicalFSPath(config.PluginSettingsPath(a.cfg.FilePath))
	}

	var gitDirs []string
	if remote {
		gitDirs = a.remoteGitWatchDirs
	} else {
		gitRoot := a.resolvedGitRoot()
		gitDirs = workspace.ResolveGitWatchDirs(gitRoot)
	}

	rootClean := cleanWatchPath(a.root, posix)
	rootPrefix := ""
	if !posix && rootClean != "" {
		rootPrefix = rootClean + string(filepath.Separator)
	}

	var (
		wsRootMCP         string
		wsRootMCPCanon    string
		wsSunbookDir      string
		wsSunbookDirCanon string
		wsSunbookMCP      string
		wsSunbookMCPCanon string
	)
	if rootClean != "" {
		if posix {
			wsRootMCP = stdpath.Join(rootClean, ".mcp.json")
			wsSunbookDir = stdpath.Join(rootClean, ".sunbook")
			wsSunbookMCP = stdpath.Join(wsSunbookDir, "mcp.json")
		} else {
			wsRootMCP = filepath.Join(rootClean, ".mcp.json")
			wsSunbookDir = filepath.Join(rootClean, ".sunbook")
			wsSunbookMCP = filepath.Join(wsSunbookDir, "mcp.json")
			if !remote {
				wsRootMCPCanon = canonicalFSPath(wsRootMCP)
				wsSunbookDirCanon = canonicalFSPath(wsSunbookDir)
				wsSunbookMCPCanon = canonicalFSPath(wsSunbookMCP)
			}
		}
	}
	matchesWatchTarget := func(clean, canon, rawTarget, canonTarget string) bool {
		if rawTarget != "" && (clean == rawTarget || canon == rawTarget) {
			return true
		}
		if canonTarget != "" && (clean == canonTarget || canon == canonTarget) {
			return true
		}
		return false
	}

	openByPath := make(map[string]*editor.Document, len(a.docs))
	for _, d := range a.docs {
		if d != nil && d.Path != "" {
			cleanDoc := cleanWatchPath(d.Path, posix)
			openByPath[cleanDoc] = d
			if !remote {
				openByPath[canonicalFSPath(d.Path)] = d
			}
		}
	}

	var (
		reloadConfig        bool
		reloadEC            bool
		refreshGit          bool
		refreshTree         bool
		refreshWorkspaceMCP bool
		resyncWatchDirs     bool
		targetedDocs        []*editor.Document
		seenDocs            = make(map[*editor.Document]bool)
		createdPaths        []string
		removedPaths        []string
		lspEvents           []lsp.FileEvent
		reviewEvents        []workspace.WatchEvent
	)

	for _, ev := range batch.Events {
		clean := cleanWatchPath(ev.Path, posix)
		if clean == "" {
			continue
		}
		canon := clean
		if !remote {
			canon = canonicalFSPath(clean)
		}

		if !remote && cfgPath != "" && (clean == cfgPath || canon == cfgPath || clean == pluginSettingsPath || canon == pluginSettingsPath) {
			reloadConfig = true
		}
		baseName := filepath.Base(clean)
		if posix {
			baseName = stdpath.Base(clean)
		}
		if baseName == ".editorconfig" {
			reloadEC = true
		}
		if ev.Op&(workspace.WatchCreate|workspace.WatchWrite|workspace.WatchRemove|workspace.WatchRename) != 0 {
			if matchesWatchTarget(clean, canon, wsRootMCP, wsRootMCPCanon) ||
				matchesWatchTarget(clean, canon, wsSunbookMCP, wsSunbookMCPCanon) {
				refreshWorkspaceMCP = true
			} else if matchesWatchTarget(clean, canon, wsSunbookDir, wsSunbookDirCanon) {
				refreshWorkspaceMCP = true
				resyncWatchDirs = true
			}
		}
		if d := openByPath[clean]; d != nil && !seenDocs[d] {
			seenDocs[d] = true
			targetedDocs = append(targetedDocs, d)
		} else if !remote {
			if d := openByPath[canon]; d != nil && !seenDocs[d] {
				seenDocs[d] = true
				targetedDocs = append(targetedDocs, d)
			}
		}

		isGitMeta := false
		for _, gd := range gitDirs {
			if posix {
				if isPathInRemoteDir(gd, clean) {
					isGitMeta = true
					break
				}
			} else if clean == gd || strings.HasPrefix(clean, gd+string(filepath.Separator)) {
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

		var inWorkspace bool
		var ignored bool
		if posix {
			inWorkspace = rootClean != "" && isPathInRemoteDir(rootClean, clean)
			if inWorkspace {
				ignored = hasIgnoredWatchSegmentRemote(rootClean, clean)
			}
		} else {
			inWorkspace = rootPrefix != "" && (clean == rootClean || strings.HasPrefix(clean, rootPrefix))
			if inWorkspace {
				ignored = hasIgnoredWatchSegment(rootClean, clean)
			}
		}

		if inWorkspace && !ignored {
			if !a.readOnly {
				refreshGit = true
			}
			if ev.Op&(workspace.WatchCreate|workspace.WatchRemove|workspace.WatchRename) != 0 {
				refreshTree = true
				if ev.Op&workspace.WatchCreate != 0 {
					switch ev.Kind {
					case workspace.WatchEntryRegular:
						createdPaths = append(createdPaths, clean)
					case workspace.WatchEntryUnknown:
						if !remote {
							if st, err := os.Stat(clean); err == nil && st.Mode().IsRegular() {
								createdPaths = append(createdPaths, clean)
							}
						}
					}
				}
				if ev.Op&(workspace.WatchRemove|workspace.WatchRename) != 0 {
					switch ev.Kind {
					case workspace.WatchEntryMissing:
						removedPaths = append(removedPaths, clean)
					case workspace.WatchEntryUnknown:
						if !remote {
							if _, err := os.Stat(clean); os.IsNotExist(err) {
								removedPaths = append(removedPaths, clean)
							}
						}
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

	if !remote {
		if inv, ok := a.workspace().(workspace.SearchCacheInvalidator); ok {
			if batch.Overflow {
				inv.InvalidateSearchCacheAll()
			} else if len(batch.Events) > 0 {
				var changed []string
				treeDirty := false
				for _, ev := range batch.Events {
					if clean := cleanWatchPath(ev.Path, false); clean != "" {
						changed = append(changed, clean)
					}
					if ev.Op&(workspace.WatchCreate|workspace.WatchRemove|workspace.WatchRename) != 0 {
						treeDirty = true
					}
				}
				if len(changed) > 0 {
					inv.InvalidateSearchCache(changed, treeDirty)
				}
			}
		}
	}

	if reloadConfig && !remote {
		a.reloadConfigFromDisk(false, true)
	}
	if reloadEC {
		a.invalidateEditorConfigCache()
		if !remote || a.workspace().ConnState() == workspace.StateConnected {
			if a.refreshAllDocSettings() {
				a.invalidate()
			}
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
	if resyncWatchDirs {
		a.syncWatchDirs()
	}
	if refreshWorkspaceMCP {
		a.onWorkspaceMCPFilesChanged()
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
	posix := a.usesRemotePOSIXPaths()
	changed := false
	paths := a.treeFiles.Paths
	if len(removed) > 0 && len(paths) > 0 {
		drop := make(map[string]struct{}, len(removed))
		for _, p := range removed {
			drop[cleanWatchPath(p, posix)] = struct{}{}
		}
		kept := make([]string, 0, len(paths))
		for _, p := range paths {
			if _, rm := drop[cleanWatchPath(p, posix)]; rm {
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
			existing[cleanWatchPath(p, posix)] = struct{}{}
		}
		for _, p := range created {
			clean := cleanWatchPath(p, posix)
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
