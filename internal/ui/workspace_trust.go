package ui

import (
	"fmt"
	stdpath "path"
	"path/filepath"
	"strings"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
)

func canonicalFolderPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "ssh://") {
		rest := strings.TrimPrefix(path, "ssh://")
		slash := strings.IndexByte(rest, '/')
		if slash < 0 {
			return "ssh://" + rest
		}
		return "ssh://" + rest[:slash] + stdpath.Clean(rest[slash:])
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	path = filepath.Clean(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = filepath.Clean(real)
	}
	return path
}

func (a *App) canonicalFolderPath(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if strings.HasPrefix(dir, "ssh://") {
		return canonicalFolderPath(dir)
	}
	if a.isRemote() {
		clean := stdpath.Clean(dir)
		if real, err := a.workspace().EvalSymlinks(a.ctx, clean); err == nil && real != "" {
			clean = stdpath.Clean(real)
		}
		return clean
	}
	return canonicalFolderPath(dir)
}

func (a *App) trustKey(dir string) string {
	if strings.HasPrefix(dir, "ssh://") {
		return canonicalFolderPath(dir)
	}
	canon := a.canonicalFolderPath(dir)
	if canon == "" {
		return ""
	}
	return a.workspace().TrustKey(canon)
}

func isPathWithin(base, target string) bool {
	base = canonicalFolderPath(base)
	target = canonicalFolderPath(target)
	if base == "" || target == "" {
		return false
	}
	baseRemote := strings.HasPrefix(base, "ssh://")
	targetRemote := strings.HasPrefix(target, "ssh://")
	if baseRemote != targetRemote {
		return false
	}
	if baseRemote {
		bRest := strings.TrimPrefix(base, "ssh://")
		tRest := strings.TrimPrefix(target, "ssh://")
		bSlash := strings.IndexByte(bRest, '/')
		tSlash := strings.IndexByte(tRest, '/')
		if bSlash < 0 || tSlash < 0 || bRest[:bSlash] != tRest[:tSlash] {
			return false
		}
		bPath := stdpath.Clean(bRest[bSlash:])
		tPath := stdpath.Clean(tRest[tSlash:])
		if bPath == tPath {
			return true
		}
		if bPath == "/" {
			return strings.HasPrefix(tPath, "/")
		}
		return strings.HasPrefix(tPath, bPath+"/")
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (a *App) isFolderTrusted(dir string) bool {
	target := a.trustKey(dir)
	if target == "" {
		return false
	}
	for _, trusted := range a.sessionTrusted {
		if isPathWithin(trusted, target) {
			return true
		}
	}
	for _, trusted := range a.cfg.TrustedFolders {
		if isPathWithin(trusted, target) {
			return true
		}
	}
	return false
}

func appendTrustedPath(list []string, dir string) ([]string, bool) {
	dir = canonicalFolderPath(dir)
	if dir == "" {
		return list, false
	}
	for _, existing := range list {
		if isPathWithin(existing, dir) {
			return list, false
		}
	}
	filtered := make([]string, 0, len(list)+1)
	for _, existing := range list {
		if !isPathWithin(dir, existing) {
			filtered = append(filtered, canonicalFolderPath(existing))
		}
	}
	filtered = append(filtered, dir)
	return filtered, true
}

func (a *App) trustFolder(dir string) error {
	dir = a.trustKey(dir)
	if dir == "" {
		return nil
	}
	a.sessionTrusted, _ = appendTrustedPath(a.sessionTrusted, dir)
	updated, changed := appendTrustedPath(a.cfg.TrustedFolders, dir)
	if changed {
		a.cfg.TrustedFolders = updated
		if a.cfg.FilePath != "" {
			if err := config.SaveTrustedFolders(a.cfg.FilePath, a.cfg.TrustedFolders); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) revokeTrustedFolder(target string) error {
	target = canonicalFolderPath(target)
	if target == "" {
		return nil
	}
	filter := func(in []string) ([]string, bool) {
		out := make([]string, 0, len(in))
		removed := false
		for _, p := range in {
			canon := canonicalFolderPath(p)
			if canon == target || isPathWithin(target, canon) {
				removed = true
				continue
			}
			out = append(out, p)
		}
		return out, removed
	}
	a.sessionTrusted, _ = filter(a.sessionTrusted)
	nextCfg, changed := filter(a.cfg.TrustedFolders)
	var saveErr error
	if changed {
		a.cfg.TrustedFolders = nextCfg
		if a.cfg.FilePath != "" {
			saveErr = config.SaveTrustedFolders(a.cfg.FilePath, a.cfg.TrustedFolders)
		}
	}
	if !a.isFolderTrusted(a.root) && !a.readOnly {
		a.setReadOnly(true)
	}
	return saveErr
}

const gitReadOnlyDisabledMessage = "Git is disabled in Read-Only mode · trust folder to enable"

func (a *App) setReadOnly(ro bool) {
	a.readOnly = ro
	if ro {
		a.replaceSeq++
		a.languageSeq++
		for _, c := range a.clients {
			go c.Close()
		}
		a.clients = map[string]*lsp.Client{}
		a.clientConfigs = map[string]string{}
		a.clientStderrs = map[string]string{}
		a.starting = map[string]bool{}
		a.languageKeySeq = map[string]int{}
		a.serverErrors = map[string]string{}
		a.opened = map[*editor.Document]*lsp.Client{}
		a.diagnostics = map[string]lsp.Diagnostics{}
		a.diagnosticCache = nil
		a.cancelCompletion()
		a.clearLSPFloats()
		a.cancelLSPNavigation()
		a.completion = nil
		a.completionDue = zeroTime
		a.clearInlineCompletion()
		a.gitSeq++
		a.git = gitservice.Status{}
		a.gitError = gitReadOnlyDisabledMessage
		a.gitReading = false
		a.gitViewSeq++
		a.comparison = nil
		a.gitLogSeq++
		a.gitLog = nil
		a.gitLogReading = false
		a.gitLogLoaded = false
		a.gitLogError = ""
		a.resetGitUX()
		if a.focus == "gitMessage" {
			a.focus = "git"
		} else if a.focus == "diff" {
			a.focus = "editor"
		}
	} else if a.gitError == gitReadOnlyDisabledMessage {
		a.gitError = ""
	}
	a.updateWindowTitle()
	a.invalidate()
}

func (a *App) updateWindowTitle() {
	if a.screen == nil {
		return
	}
	title := "SunBook — " + filepath.Base(a.root)
	if t := a.workspace().Target(); t.IsRemote {
		title += " [SSH: " + t.Authority() + "]"
	}
	if a.readOnly {
		title += " [Read-Only]"
	}
	a.screen.SetTitle(title)
}

func (a *App) requireWritable() bool {
	if !a.readOnly {
		return false
	}
	a.notify("Read-Only mode · click READ-ONLY or run Workspace: Trust Current Folder to edit")
	return true
}

func readOnlyBlockedCommand(id string) bool {
	switch id {
	case "file.new", "file.newFolder", "file.newUntitled",
		"file.save", "file.saveAs", "file.saveAll",
		"file.rename", "file.delete",
		"explorer.rename", "explorer.move", "explorer.delete",
		"edit.undo", "edit.redo", "edit.cut", "edit.paste",
		"edit.comment", "edit.indent", "edit.outdent", "edit.moveUp", "edit.moveDown",
		"search.replace", "search.workspaceReplace",
		"language.complete", "language.codeAction", "language.rename", "language.format", "language.restart",
		"inlineCompletion.trigger", "inlineCompletion.accept", "inlineCompletion.acceptWord",
		"git.stage", "git.unstage", "git.commit",
		"git.stageAll", "git.unstageAll",
		"git.stageCHANGES", "git.stageUNTRACKED", "git.stageCONFLICTS",
		"git.branches", "git.stash", "git.more",
		"plugins.reviewEdits":
		return true
	}
	return false
}

func (a *App) trustCurrentFolder() {
	if !a.readOnly && a.isFolderTrusted(a.root) {
		a.notify("Folder " + filepath.Base(a.root) + " is already trusted (Edit mode)")
		return
	}
	a.promptTrustFolder(a.root, true)
}

func (a *App) toggleReadOnlyMode() {
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	a.setReadOnly(true)
	a.notify("Switched to Read-Only mode · click READ-ONLY to return to Edit mode")
}

func (a *App) manageTrustedFolders() {
	seen := map[string]bool{}
	var items []item
	add := func(dir, source string) {
		canon := canonicalFolderPath(dir)
		if canon == "" || seen[canon] {
			return
		}
		seen[canon] = true
		items = append(items, item{
			Label:  filepath.Base(canon),
			Detail: source + " · " + canon,
			Action: func() {
				a.choose("Remove trust for "+filepath.Base(canon)+"?", []item{
					{Label: "Remove trust", Detail: canon, Action: func() {
						if err := a.revokeTrustedFolder(canon); err != nil {
							a.notify("Removed trust for " + filepath.Base(canon) + " (session only: " + err.Error() + ")")
							return
						}
						a.notify("Removed trust for " + filepath.Base(canon))
					}},
					{Label: "Cancel"},
				})
			},
		})
	}
	for _, p := range a.cfg.TrustedFolders {
		add(p, "saved")
	}
	for _, p := range a.sessionTrusted {
		add(p, "session")
	}
	if len(items) == 0 {
		a.notify("No trusted folders recorded")
		return
	}
	a.setModal(&modal{
		Title:        "Trusted Folders",
		AutoHeight:   true,
		InputEnabled: true,
		Filter:       true,
		Placeholder:  "Filter trusted folders…",
		Items:        items,
		Hint:         "Enter manages trust · Esc closes",
	})
}

func (a *App) openWorkspaceFolder(path string) error {
	resolved := a.resolveOpenPath(a.root, strings.TrimSpace(path))
	st, err := a.workspace().Stat(a.ctx, resolved)
	if err != nil {
		return err
	}
	if !st.IsDir {
		return fmt.Errorf("choose a folder")
	}
	resolved = a.canonicalFolderPath(resolved)
	if resolved == a.canonicalFolderPath(a.root) {
		if !a.readOnly {
			a.modal = nil
			a.notify("Already open: " + filepath.Base(resolved))
			return nil
		}
		a.promptTrustFolder(resolved, true)
		return nil
	}
	if a.isFolderTrusted(resolved) {
		a.modal = nil
		a.confirmAndSwitchWorkspace(resolved, false, false)
		return nil
	}
	a.promptTrustFolder(resolved, false)
	return nil
}

func (a *App) promptTrustFolder(dir string, current bool) {
	dir = a.canonicalFolderPath(dir)
	name := filepath.Base(dir)
	if name == "" || name == "." {
		name = dir
	}
	stayLabel := "Open Read-Only"
	stayDetail := "Browse safely · view only, no edits or file changes"
	if current {
		stayLabel = "Stay Read-Only"
		stayDetail = "Keep read-only protection in this folder"
	}
	items := []item{
		{
			Label:  "Trust & Edit",
			Detail: "Trust folder & subfolders · full editing, LSP, Git",
			Action: func() {
				if current {
					saveErr := a.trustFolder(dir)
					a.setReadOnly(false)
					a.refreshGit()
					for _, d := range a.docs {
						a.startLanguage(d)
					}
					if saveErr != nil {
						a.notify("Trusted " + name + " for this session (could not save config: " + saveErr.Error() + ")")
						return
					}
					a.notify("Trusted " + name + " · Edit mode enabled")
					return
				}
				a.confirmAndSwitchWorkspace(dir, false, true)
			},
		},
		{
			Label:  stayLabel,
			Detail: stayDetail,
			Action: func() {
				if current {
					a.notify("Staying in Read-Only mode")
					return
				}
				a.confirmAndSwitchWorkspace(dir, true, false)
			},
		},
	}
	if !current {
		items = append(items, item{
			Label:  "Cancel",
			Detail: "Stay in current workspace",
		})
	}
	a.setModal(&modal{
		Title:      "Trust folder " + name + "?",
		AutoHeight: true,
		Body: []string{
			dir,
			"Do you trust this folder and its subfolders?",
			"Trust & Edit: enables editing, saving, Git, and language servers.",
			"Read-Only: view files safely; skips Git and LSP and blocks file edits.",
		},
		Items: items,
		Hint:  "↑/↓ choose · Enter accepts · Esc cancels",
	})
}

func (a *App) confirmAndSwitchWorkspace(path string, readOnly, recordTrust bool) {
	path = a.canonicalFolderPath(path)
	var next func(int)
	next = func(i int) {
		if i < len(a.docs) {
			a.confirmDocument(a.docs[i], func() { next(i + 1) })
			return
		}
		var saveErr error
		if recordTrust {
			saveErr = a.trustFolder(path)
		}
		a.applySwitchWorkspace(path, readOnly, saveErr)
	}
	next(0)
}

func (a *App) applySwitchWorkspace(path string, readOnly bool, trustSaveErr error) {
	a.applySwitchWorkspaceInternal(path, readOnly, trustSaveErr, true)
}

func (a *App) applySwitchWorkspaceNoSave(path string, readOnly bool, trustSaveErr error) {
	a.applySwitchWorkspaceInternal(path, readOnly, trustSaveErr, false)
}

func (a *App) applySwitchWorkspaceInternal(path string, readOnly bool, trustSaveErr error, saveOutgoing bool) {
	if saveOutgoing {
		_ = a.saveSession()
	}
	for _, c := range a.clients {
		go c.Close()
	}
	a.languageSeq++
	a.replaceSeq++
	a.lastPluginResult = nil
	a.markdownPreview = nil
	a.clients = map[string]*lsp.Client{}
	a.clientConfigs = map[string]string{}
	a.clientStderrs = map[string]string{}
	a.starting = map[string]bool{}
	a.languageKeySeq = map[string]int{}
	a.serverErrors = map[string]string{}
	a.opened = map[*editor.Document]*lsp.Client{}
	a.diagnostics = map[string]lsp.Diagnostics{}
	a.diagnosticCache = nil
	a.fileStates = nil
	a.maintenanceDue = nil
	a.highlight = map[*editor.Document]highlights{}
	a.highlightPending = map[*editor.Document]int{}
	a.highlightDue = map[*editor.Document]time.Time{}
	a.highlightRunning = map[*editor.Document]bool{}
	for _, st := range a.syntaxDocs {
		st.closed = true
		if st.doc != nil {
			st.doc.Close()
			st.doc = nil
		}
	}
	a.syntaxDocs = map[*editor.Document]*docSyntaxState{}
	a.overlays = newOverlayCompositor()
	a.clearLSPFloats()
	a.cancelLSPNavigation()
	a.jumpList = jumpHistory{}
	a.semanticSel = semanticSelectionState{}
	a.closeTerminals()
	a.root = path
	a.readOnly = readOnly
	a.updateWindowTitle()
	a.clearWorkspaceSearch()
	a.git = gitservice.Status{}
	a.gitError = ""
	a.gitSelected = 0
	a.gitTop = 0
	a.gitGroupFocus = ""
	a.gitCollapsed = nil
	a.gitMessageTop = 0
	a.gitMessage, a.gitFilter, a.gitActionError = "", "", ""
	a.gitMessageCursor, a.gitFilterCursor = 0, 0
	a.gitViewSeq++
	a.comparison = nil
	a.gitLogSeq++
	a.gitLog = nil
	a.gitLogNode = ""
	a.gitLogOpen = nil
	a.gitLogCollapsed = nil
	a.gitLogPath = ""
	a.gitLogError = ""
	a.gitLogSelected = 0
	a.gitLogTop = 0
	a.gitLogReading = false
	a.gitLogLoaded = false
	a.gitLogRefreshed = zeroTime
	a.gitLogExpanded = false
	a.resetGitUX()
	if a.treeIndexCancel != nil {
		a.treeIndexCancel()
	}
	a.treeIndexSeq++
	a.treeIndexReady = false
	a.treeIndexLoading = false
	a.setTreeIndex(fileIndex{})
	a.treeIndexReady = false
	a.treeAll = nil
	a.tree = nil
	a.treeQuery = ""
	a.treeQueryCursor = 0
	a.treeTop = 0
	a.treeSelected = 0
	a.treePath, a.newFileDir = "", ""
	a.treeRevealPath = ""
	a.newFileDirs = nil
	a.docs = nil
	a.fileStates = nil
	a.clearPreviewState()
	a.views = [2]*editor.View{}
	for j := range a.viewCache {
		a.viewCache[j] = map[*editor.Document]*editor.View{}
	}
	a.split = false
	a.active = 0
	a.expanded = map[string]bool{path: true}
	if !a.restoreSession() {
		d := editor.New()
		d.SetStore(a.workspace().FileStore())
		a.addDocument(d)
	}
	if a.isRemote() {
		a.recordRecentRemote(a.workspace().Target(), path)
	} else {
		a.localRoot = path
	}
	a.scanTree()
	a.gitSeq++
	a.gitBusy = false
	a.gitReading = false
	a.refreshGit()
	a.syncDaemonState(true)
	if readOnly {
		a.notify("Opened folder " + filepath.Base(path) + " (Read-Only · click READ-ONLY to trust)")
	} else if trustSaveErr != nil {
		a.notify("Opened folder " + filepath.Base(path) + " (Edit mode · session trust only: " + trustSaveErr.Error() + ")")
	} else {
		a.notify("Opened folder " + filepath.Base(path) + " (Edit mode)")
	}
}
