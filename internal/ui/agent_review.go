package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"sunbook/internal/editor"
	"sunbook/internal/review"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

const reviewEditRecomputeDelay = 120 * time.Millisecond

type reviewRowKind uint8

const (
	reviewRowFileHeader reviewRowKind = iota
	reviewRowConflictBanner
	reviewRowHunkHeader
	reviewRowContext
	reviewRowDeleted
	reviewRowAdded
	reviewRowSplit
	reviewRowExpandGap
)

type reviewDisplayRow struct {
	Kind      reviewRowKind
	FileIdx   int
	HunkIdx   int
	OldNum    int // 1-based line number in BaseText (0 if none)
	NewNum    int // 1-based line number in CurrText / Document.Buffer (0 if none)
	OldText   string
	NewText   string
	OldSpans  []review.ByteSpan
	NewSpans  []review.ByteSpan
	HiddenCnt int
	Collapsed bool
}

type reviewHunkAnchor struct {
	FileIdx int
	HunkIdx int
	RowIdx  int
}

type reviewFileHighlight struct {
	baseVersion string
	currVersion int
	themeSeq    int
	baseSpans   []tokenSpan
	currSpans   []tokenSpan
	baseOffs    []int
	currOffs    []int
}

type agentReviewState struct {
	Active     bool
	Session    *review.Session
	SelfWrites *review.SelfWriteTracker
	Baselines  *review.BaselineCache
	WatchHints map[string]struct{}
	PreTurnGit map[string]string
	ViewMode   string // "unified" | "split"

	Docs         map[string]*editor.Document
	Highlights   map[string]*reviewFileHighlight
	Rows         []reviewDisplayRow
	HunkAnchors  []reviewHunkAnchor
	SelectedFile int
	SelectedHunk int // index into HunkAnchors
	Top          int
	Left         int
	SidebarTop   int

	// Layout rects computed per frame.
	HeaderRect   rect
	FileListRect rect
	ContentRect  rect

	// In-place editing state.
	Editing          bool
	EditFileIdx      int
	EditDoc          *editor.Document
	EditView         *editor.View
	EditRecomputeDue time.Time

	// External terminal agent probe cache.
	ActiveTerminalAgent string
	AgentProbeRunning   bool
	LastAgentProbe      time.Time
}

func (a *App) ensureAgentReview() *agentReviewState {
	if a.agentReview == nil {
		a.agentReview = &agentReviewState{
			Session:    review.NewSession("default", review.SourceACP, ""),
			SelfWrites: review.NewSelfWriteTracker(4 * time.Second),
			Baselines:  review.NewBaselineCache(32 << 20),
			WatchHints: make(map[string]struct{}),
			PreTurnGit: make(map[string]string),
			ViewMode:   a.cfg.AgentReview.EffectiveViewMode(),
			Docs:       make(map[string]*editor.Document),
			Highlights: make(map[string]*reviewFileHighlight),
		}
	}
	return a.agentReview
}

func (a *App) reviewingAgent() bool {
	return a.agentReview != nil && a.agentReview.Active
}

func (a *App) reviewSummary() review.SessionSummary {
	if a.agentReview == nil || a.agentReview.Session == nil {
		return review.SessionSummary{}
	}
	return a.agentReview.Session.Summary()
}

func (a *App) recordSelfWrite(path string, content []byte) {
	if path == "" {
		return
	}
	st := a.ensureAgentReview()
	st.SelfWrites.Record(path, content)
}

func (a *App) recordSelfWriteDoc(d *editor.Document) {
	if d == nil || d.Path == "" || d.Buffer == nil {
		return
	}
	a.recordSelfWrite(d.Path, []byte(d.Buffer.String()))
	a.ensureAgentReview().SelfWrites.RecordHash(d.Path, d.DiskState().Hash)
}

func (a *App) addReviewWatchHint(path string) {
	if path == "" || a.isRemote() {
		return
	}
	st := a.ensureAgentReview()
	dir := filepath.Dir(filepath.Clean(path))
	if dir == "" || dir == "." {
		return
	}
	if _, ok := st.WatchHints[dir]; ok {
		return
	}
	if len(st.WatchHints) >= 64 {
		return
	}
	st.WatchHints[dir] = struct{}{}
	a.syncWatchDirs()
}

func (a *App) reviewExtraWatchDirs() []string {
	if a.agentReview == nil || len(a.agentReview.WatchHints) == 0 {
		return nil
	}
	out := make([]string, 0, len(a.agentReview.WatchHints))
	for d := range a.agentReview.WatchHints {
		out = append(out, d)
	}
	return out
}

func (a *App) resetAgentReview() {
	if a.agentReview == nil {
		return
	}
	st := a.agentReview
	st.Active = false
	st.Editing = false
	st.EditDoc = nil
	st.EditView = nil
	st.EditRecomputeDue = zeroTime
	st.Session = review.NewSession("default", review.SourceACP, "")
	st.Baselines.Clear()
	clear(st.WatchHints)
	clear(st.PreTurnGit)
	clear(st.Docs)
	clear(st.Highlights)
	st.Rows = nil
	st.HunkAnchors = nil
	st.SelectedFile = 0
	st.SelectedHunk = 0
	st.Top = 0
	st.Left = 0
	if a.focus == "agentReview" || a.focus == "agentReviewEdit" {
		a.focus = "editor"
	}
}

// --- Multi-source ingestion hooks ---

func (a *App) onACPTurnStarted(agentName, turnID string) {
	st := a.ensureAgentReview()
	if st.Session == nil {
		st.Session = review.NewSession(turnID, review.SourceACP, agentName)
	} else {
		st.Session.AgentName = agentName
		st.Session.TurnID = turnID
	}
	// Capture pre-turn baselines of all currently open documents so we isolate
	// the agent's delta from user edits made before the turn.
	for _, d := range a.docs {
		if d != nil && d.Path != "" && d.Buffer != nil {
			st.Baselines.Capture(d.Path, d.Buffer.String(), d.Exists)
		}
	}
	clear(st.PreTurnGit)
	for _, f := range a.git.Files {
		st.PreTurnGit[f.Path] = f.Index + f.Worktree
	}
}

func (a *App) onACPTurnFinished(agentName string) {
	a.syncGitAgentChangesAsync(review.SourceACP, agentName, false)
}

func (a *App) canonicalReviewPath(p string) string {
	if p == "" {
		return ""
	}
	if a.isRemote() {
		return filepath.ToSlash(filepath.Clean(p))
	}
	return canonicalFSPath(p)
}

// onACPFileWritten handles exact pre-edit baseline capture from ACP fs/write_text_file.
func (a *App) onACPFileWritten(absPath, diskBase string, diskExists bool, newContent, agentName string) {
	absPath = a.canonicalReviewPath(absPath)
	st := a.ensureAgentReview()
	rel := a.workspaceRelPath(absPath)

	// Check if file is open in SunBook right now.
	var openDoc *editor.Document
	for _, d := range a.docs {
		if d != nil && sameCanonicalPath(d.Path, absPath) {
			openDoc = d
			break
		}
	}

	baseText, baseExists := diskBase, diskExists
	if cached, cExists, ok := st.Baselines.Get(absPath); ok {
		baseText, baseExists = cached, cExists
	} else if openDoc != nil && openDoc.Buffer != nil {
		baseText, baseExists = openDoc.Buffer.String(), openDoc.Exists
		st.Baselines.Capture(absPath, baseText, baseExists)
	} else {
		st.Baselines.Capture(absPath, baseText, baseExists)
	}

	if openDoc != nil && openDoc.Buffer != nil {
		// Apply edit onto the open document's undo stack so Ctrl+Z always works.
		cur := openDoc.Buffer.String()
		if cur != newContent {
			a.applyEditsToDoc(openDoc, []text.Edit{{Start: 0, End: len(cur), Text: newContent}})
		}
		if !openDoc.Dirty() {
			// Refresh disk state metadata so file_poll doesn't flag a stale mismatch.
			if fresh, err := editor.OpenWith(a.workspace().FileStore(), absPath); err == nil {
				openDoc.Exists = fresh.Exists
			}
		}
		st.Docs[canonicalReviewKey(absPath)] = openDoc
	}

	rf := st.Session.UpsertFile(absPath, rel, baseText, baseExists, newContent, true, review.SourceACP, agentName)
	if rf != nil {
		rf.ExternalConflict = false
		delete(st.Highlights, canonicalReviewKey(absPath))
	}
	a.addReviewWatchHint(absPath)
	if st.Active {
		a.rebuildReviewRows()
	}
	a.refreshGit()
	a.invalidate()
	a.syncDaemonState(false)
}

// onACPToolDiff ingests structured diff content emitted in ACP tool_call / tool_call_update
// notifications (covers ACP v1 and ACP v2 agents that edit files directly on disk).
func (a *App) onACPToolDiff(rawPath, oldText string, oldExists bool, newText, agentName string) {
	if rawPath == "" {
		return
	}
	absPath := rawPath
	if !filepath.IsAbs(absPath) && a.root != "" {
		absPath = filepath.Join(a.root, rawPath)
	}
	absPath = a.canonicalReviewPath(absPath)
	st := a.ensureAgentReview()
	rel := a.workspaceRelPath(absPath)
	baseText, baseExists := oldText, oldExists
	if cached, cExists, ok := st.Baselines.Get(absPath); ok {
		baseText, baseExists = cached, cExists
	} else {
		st.Baselines.Capture(absPath, baseText, baseExists)
	}
	rf := st.Session.UpsertFile(absPath, rel, baseText, baseExists, newText, true, review.SourceACP, agentName)
	if rf != nil {
		delete(st.Highlights, canonicalReviewKey(absPath))
	}
	a.addReviewWatchHint(absPath)
	if st.Active {
		a.rebuildReviewRows()
	}
	a.invalidate()
	a.syncDaemonState(false)
}

// onExternalOpenDocReloaded is called by file_poll.go right before reloading a
// clean open document whose disk content changed externally.
func (a *App) onExternalOpenDocReloaded(d *editor.Document, prevText string, prevExists bool, newText string) {
	if d == nil || d.Path == "" || prevText == newText {
		return
	}
	st := a.ensureAgentReview()
	if st.SelfWrites.IsSelfWrite(d.Path, sha256.Sum256([]byte(newText))) {
		return
	}
	agentName, src, active := a.detectActiveExternalAgent()
	if !active && st.Session.FileByPath(d.Path) == nil {
		return
	}
	baseText, baseExists := prevText, prevExists
	if cached, cExists, ok := st.Baselines.Get(d.Path); ok {
		baseText, baseExists = cached, cExists
	} else {
		st.Baselines.Capture(d.Path, baseText, baseExists)
	}
	st.Docs[canonicalReviewKey(d.Path)] = d
	st.Session.UpsertFile(d.Path, a.workspaceRelPath(d.Path), baseText, baseExists, newText, true, src, agentName)
	delete(st.Highlights, canonicalReviewKey(d.Path))
	if st.Active {
		a.rebuildReviewRows()
	}
	a.syncDaemonState(false)
}

// onExternalDirtyDocConflict is called by file_poll.go when a dirty open document
// changes externally on disk so we flag an explicit review conflict without clobbering edits.
func (a *App) onExternalDirtyDocConflict(d *editor.Document) {
	if d == nil || d.Path == "" || d.Buffer == nil {
		return
	}
	canon := a.canonicalReviewPath(d.Path)
	st := a.ensureAgentReview()
	agentName, src, active := a.detectActiveExternalAgent()
	if !active && st.Session.FileByPath(canon) == nil {
		return
	}
	rf := st.Session.UpsertFile(canon, a.workspaceRelPath(canon), d.Buffer.String(), d.Exists, d.Buffer.String(), true, src, agentName)
	if rf != nil {
		rf.ExternalConflict = true
	}
	st.Docs[canonicalReviewKey(canon)] = d
	if st.Active {
		a.rebuildReviewRows()
	}
	a.invalidate()
}

// onExternalWatchEvents is called from watcher_ui.go handleWatchBatch for workspace paths.
func (a *App) onExternalWatchEvents(events []workspace.WatchEvent) {
	if len(events) == 0 || a.readOnly {
		return
	}
	a.maybeProbeTerminalAgentAsync()
	st := a.ensureAgentReview()
	agentName, src, active := a.detectActiveExternalAgent()
	if !active && !st.Active {
		return
	}
	if !active {
		agentName = "External"
		src = review.SourceTerminalAgent
	}

	ws := a.workspace()
	gitRoot := a.resolvedGitRoot()
	root := a.root
	wsGen := a.workspaceGen
	var candidates []workspace.WatchEvent
	for _, ev := range events {
		if ev.Path == "" || hasIgnoredWatchSegment(root, ev.Path) {
			continue
		}
		if st.SelfWrites.HasRecentWrite(ev.Path) {
			// Verify content hash asynchronously below.
		}
		candidates = append(candidates, ev)
		if len(candidates) >= 64 {
			break
		}
	}
	if len(candidates) == 0 {
		return
	}

	type inspectedChange struct {
		absPath    string
		relPath    string
		currText   string
		currExists bool
		binary     bool
		gitBase    string
		gitTracked bool
		skip       bool
	}

	go func() {
		var changes []inspectedChange
		for _, ev := range candidates {
			info, err := os.Stat(ev.Path)
			if err == nil && info.IsDir() {
				continue
			}
			ic := inspectedChange{
				absPath: filepath.Clean(ev.Path),
			}
			if rel, err := filepath.Rel(root, ic.absPath); err == nil && !strings.HasPrefix(rel, "..") {
				ic.relPath = filepath.ToSlash(rel)
			} else {
				ic.relPath = ic.absPath
			}
			if err != nil {
				if os.IsNotExist(err) {
					ic.currExists = false
				} else {
					continue
				}
			} else if info.Mode().IsRegular() {
				if info.Size() > review.MaxDiffBytes {
					ic.currExists = true
					ic.binary = true
				} else {
					data, rerr := os.ReadFile(ic.absPath)
					if rerr != nil {
						continue
					}
					if st.SelfWrites.IsSelfWrite(ic.absPath, sha256.Sum256(data)) {
						continue
					}
					ic.currExists = true
					if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
						ic.binary = true
					} else {
						ic.currText = strings.ReplaceAll(string(data), "\r\n", "\n")
					}
				}
			} else {
				continue
			}

			if gitRoot != "" {
				if relGit, err := filepath.Rel(gitRoot, ic.absPath); err == nil && !strings.HasPrefix(relGit, "..") {
					if base, tracked, gerr := ws.GitReadBaseContent(a.ctx, gitRoot, filepath.ToSlash(relGit)); gerr == nil {
						ic.gitBase = strings.ReplaceAll(base, "\r\n", "\n")
						ic.gitTracked = tracked
					}
				}
			}
			if ic.gitTracked && ic.currExists && !ic.binary && ic.currText == ic.gitBase {
				// No diff relative to git baseline and not already in session.
				ic.skip = true
			}
			changes = append(changes, ic)
		}
		if len(changes) == 0 {
			return
		}
		a.post(func() {
			if a.workspaceGen != wsGen || a.agentReview == nil {
				return
			}
			updated := false
			for _, ic := range changes {
				canon := a.canonicalReviewPath(ic.absPath)
				existing := st.Session.FileByPath(canon)
				if ic.skip && existing == nil {
					continue
				}
				baseText, baseExists := ic.gitBase, ic.gitTracked
				if cached, cExists, ok := st.Baselines.Get(canon); ok {
					baseText, baseExists = cached, cExists
				} else if existing != nil {
					baseText, baseExists = existing.BaseText, existing.BaseExists
				} else {
					st.Baselines.Capture(canon, baseText, baseExists)
				}
				if !ic.binary && baseText == ic.currText && baseExists == ic.currExists && existing == nil {
					continue
				}
				rf := st.Session.UpsertFile(canon, ic.relPath, baseText, baseExists, ic.currText, ic.currExists, src, agentName)
				if rf != nil {
					rf.Binary = ic.binary
					delete(st.Highlights, canonicalReviewKey(canon))
					updated = true
				}
			}
			if updated {
				st.Session.PruneClean()
				if st.Active {
					a.rebuildReviewRows()
				}
				a.invalidate()
				a.syncDaemonState(false)
			}
		})
	}()
}

func (a *App) detectActiveExternalAgent() (agentName string, src review.Source, active bool) {
	if a.acp != nil && a.acp.state.Active() {
		return a.acp.agentName, review.SourceACP, true
	}
	if a.agentReview != nil && a.agentReview.ActiveTerminalAgent != "" {
		return a.agentReview.ActiveTerminalAgent, review.SourceTerminalAgent, true
	}
	return "", "", false
}

func (a *App) maybeProbeTerminalAgentAsync() {
	st := a.ensureAgentReview()
	if st.AgentProbeRunning || time.Since(st.LastAgentProbe) < 1500*time.Millisecond {
		return
	}
	snaps := a.snapshotTerminalsForPlugin()
	if len(snaps) == 0 {
		st.ActiveTerminalAgent = ""
		return
	}
	st.AgentProbeRunning = true
	st.LastAgentProbe = time.Now()
	go func() {
		detected := ""
		for _, s := range snaps {
			if s.exited {
				continue
			}
			insp := terminal.InspectSnapshot(s.meta)
			if insp.Agent != "" {
				detected = insp.AgentName
				if detected == "" {
					detected = insp.Agent
				}
				break
			}
		}
		a.post(func() {
			if a.agentReview != nil {
				a.agentReview.AgentProbeRunning = false
				a.agentReview.ActiveTerminalAgent = detected
			}
		})
	}()
}

// syncGitAgentChangesAsync scans Git working tree changes (essential for Remote-SSH
// where fsnotify is unavailable, and for unwatched subdirectories on local hosts).
func (a *App) syncGitAgentChangesAsync(src review.Source, agentName string, openAfter bool) {
	if a.readOnly {
		if openAfter {
			a.promptTrustFolder(a.root, true)
		}
		return
	}
	ws := a.workspace()
	root := a.root
	gitRoot := a.resolvedGitRoot()
	if gitRoot == "" {
		gitRoot = root
	}
	wsGen := a.workspaceGen
	st := a.ensureAgentReview()

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		status, err := ws.GitReadStatus(ctx, gitRoot)
		if err != nil || status.Root == "" {
			if openAfter {
				a.post(func() {
					if a.reviewSummary().TotalFiles > 0 {
						a.openAgentReview()
					} else {
						a.notify("No pending agent or workspace changes to review")
					}
				})
			}
			return
		}
		type gitLoadedFile struct {
			absPath    string
			relPath    string
			baseText   string
			baseExists bool
			currText   string
			currExists bool
			binary     bool
		}
		var loaded []gitLoadedFile
		for _, f := range status.Files {
			if len(loaded) >= 64 {
				break
			}
			absPath := filepath.Join(status.Root, filepath.FromSlash(f.Path))
			relPath := f.Path
			baseText, tracked, _ := ws.GitReadBaseContent(ctx, status.Root, f.Path)
			baseText = strings.ReplaceAll(baseText, "\r\n", "\n")

			var currText string
			var currExists, binary bool
			_, data, exists, _, oerr := ws.FileStore().OpenData(absPath)
			if oerr == nil && exists {
				currExists = true
				if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) || len(data) > review.MaxDiffBytes {
					binary = true
				} else {
					currText = strings.ReplaceAll(string(data), "\r\n", "\n")
				}
			}
			if !binary && baseText == currText && tracked == currExists {
				continue
			}
			loaded = append(loaded, gitLoadedFile{
				absPath:    absPath,
				relPath:    relPath,
				baseText:   baseText,
				baseExists: tracked,
				currText:   currText,
				currExists: currExists,
				binary:     binary,
			})
		}

		a.post(func() {
			if a.workspaceGen != wsGen {
				return
			}
			for _, lf := range loaded {
				// Respect already-captured Turn baseline if present.
				baseText, baseExists := lf.baseText, lf.baseExists
				if cached, cExists, ok := st.Baselines.Get(lf.absPath); ok {
					baseText, baseExists = cached, cExists
				}
				rf := st.Session.UpsertFile(lf.absPath, lf.relPath, baseText, baseExists, lf.currText, lf.currExists, src, agentName)
				if rf != nil {
					rf.Binary = lf.binary
					delete(st.Highlights, canonicalReviewKey(lf.absPath))
				}
			}
			st.Session.PruneClean()
			if openAfter {
				if len(st.Session.Files) == 0 {
					a.notify("No pending changes to review")
					return
				}
				a.openAgentReview()
			} else if st.Active {
				a.rebuildReviewRows()
			}
			a.invalidate()
			a.syncDaemonState(false)
		})
	}()
}

// --- Review View lifecycle & Hunk operations ---

func (a *App) openAgentReview() {
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	st := a.ensureAgentReview()
	st.Session.PruneClean()
	if len(st.Session.Files) == 0 {
		a.syncGitAgentChangesAsync(review.SourceWorkspaceGit, "Workspace", true)
		return
	}
	if a.comparison != nil {
		a.comparison.Active = false
	}
	st.Active = true
	st.Editing = false
	a.syncReviewDocsWithOpenBuffers()
	a.rebuildReviewRows()
	a.focus = "agentReview"
	if len(st.HunkAnchors) > 0 && st.SelectedHunk >= len(st.HunkAnchors) {
		st.SelectedHunk = 0
	}
	a.scrollToSelectedReviewHunk()
	a.invalidate()
}

func (a *App) openWorkspaceChangesReview() {
	a.syncGitAgentChangesAsync(review.SourceWorkspaceGit, "Workspace", true)
}

func (a *App) closeAgentReview() {
	if a.agentReview == nil {
		return
	}
	a.exitReviewInlineEdit()
	a.agentReview.Active = false
	if a.focus == "agentReview" || a.focus == "agentReviewEdit" {
		a.focus = "editor"
	}
	a.invalidate()
}

// reviewDocForFile resolves the single authoritative *editor.Document backing rf's Current side.
func (a *App) reviewDocForFile(rf *review.File) (*editor.Document, error) {
	if rf == nil {
		return nil, fmt.Errorf("no review file selected")
	}
	st := a.ensureAgentReview()
	key := canonicalReviewKey(rf.AbsPath)
	// Always prefer a live open document from a.docs to avoid dual-buffer divergence.
	for _, d := range a.docs {
		if d != nil && sameCanonicalPath(d.Path, rf.AbsPath) {
			st.Docs[key] = d
			return d, nil
		}
	}
	if cached := st.Docs[key]; cached != nil && cached.Buffer != nil {
		return cached, nil
	}
	doc, err := editor.OpenWith(a.workspace().FileStore(), rf.AbsPath)
	if err != nil {
		return nil, err
	}
	a.applyDocSettings(doc)
	st.Docs[key] = doc
	return doc, nil
}

func (a *App) syncReviewDocsWithOpenBuffers() {
	if a.agentReview == nil || a.agentReview.Session == nil {
		return
	}
	st := a.agentReview
	for _, rf := range st.Session.Files {
		for _, d := range a.docs {
			if d != nil && d.Buffer != nil && sameCanonicalPath(d.Path, rf.AbsPath) {
				st.Docs[canonicalReviewKey(rf.AbsPath)] = d
				cur := d.Buffer.String()
				if !rf.Binary && !rf.ExternalConflict && cur != rf.CurrText {
					rf.Recompute(cur, true)
					delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
				}
				break
			}
		}
	}
}

func (a *App) reviewAcceptCurrentHunk() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	if len(st.HunkAnchors) == 0 || st.SelectedHunk < 0 || st.SelectedHunk >= len(st.HunkAnchors) {
		a.reviewAcceptCurrentFile()
		return
	}
	anc := st.HunkAnchors[st.SelectedHunk]
	if anc.FileIdx < 0 || anc.FileIdx >= len(st.Session.Files) {
		return
	}
	rf := st.Session.Files[anc.FileIdx]
	if !rf.AcceptHunk(anc.HunkIdx) {
		return
	}
	delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
	st.Session.PruneClean()
	a.rebuildReviewRows()
	a.clampReviewSelection()
	a.scrollToSelectedReviewHunk()
	if len(st.Session.Files) == 0 {
		a.notify("All agent changes reviewed!")
		a.closeAgentReview()
	} else {
		a.notify("Accepted hunk · u to undo accept")
	}
	a.syncDaemonState(false)
}

func (a *App) reviewUndoAccept() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	if st.SelectedFile < 0 || st.SelectedFile >= len(st.Session.Files) {
		return
	}
	rf := st.Session.Files[st.SelectedFile]
	if rf.UndoAccept() {
		delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
		a.rebuildReviewRows()
		a.clampReviewSelection()
		a.notify("Undid hunk accept in " + rf.RelPath)
		a.invalidate()
	}
}

func (a *App) reviewRejectCurrentHunk() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	if len(st.HunkAnchors) == 0 || st.SelectedHunk < 0 || st.SelectedHunk >= len(st.HunkAnchors) {
		a.reviewRejectCurrentFile()
		return
	}
	anc := st.HunkAnchors[st.SelectedHunk]
	if anc.FileIdx < 0 || anc.FileIdx >= len(st.Session.Files) {
		return
	}
	rf := st.Session.Files[anc.FileIdx]
	if rf.Binary {
		a.notify("Binary file cannot be rejected per-hunk; open or handle via Git")
		return
	}
	doc, err := a.reviewDocForFile(rf)
	if err != nil {
		a.showError(err)
		return
	}
	// Ensure rf is synchronized with doc.Buffer before computing byte ranges.
	if doc.Buffer.String() != rf.CurrText {
		rf.Recompute(doc.Buffer.String(), doc.Exists)
		if anc.HunkIdx >= len(rf.Hunks) {
			a.rebuildReviewRows()
			return
		}
	}
	edit, ok := rf.RejectHunkEdit(anc.HunkIdx)
	if !ok {
		return
	}
	wasClean := !doc.Dirty()
	if !a.applyEditsToDoc(doc, []text.Edit{{Start: edit.Start, End: edit.End, Text: edit.Text}}) {
		a.notify("Could not apply reject edit")
		return
	}
	nextText := doc.Buffer.String()

	// If the file was newly created by the agent and rejecting empties it, offer deletion.
	if !rf.BaseExists && nextText == "" {
		path := rf.AbsPath
		rel := rf.RelPath
		a.choose("Delete agent-created file "+rel+"?", []item{
			{Label: "Delete file", Detail: path, Action: func() {
				if err := a.workspace().Remove(a.ctx, path, nil); err != nil && !os.IsNotExist(err) {
					a.showError(err)
					return
				}
				st.Session.RemoveFile(path)
				delete(st.Docs, canonicalReviewKey(path))
				a.rebuildReviewRows()
				a.clampReviewSelection()
				a.refreshGit()
				a.scanTree()
				a.notify("Deleted " + rel)
			}},
			{Label: "Keep empty file"},
		})
		rf.Recompute(nextText, true)
		a.rebuildReviewRows()
		return
	}

	if wasClean && a.cfg.AgentReview.EffectiveAutoSaveOnReject() {
		a.recordSelfWrite(doc.Path, []byte(nextText))
		if err := doc.Save(false); err != nil {
			a.notify("Rejected hunk in buffer (unsaved: " + err.Error() + ")")
		} else {
			a.recordSelfWriteDoc(doc)
			a.notify("Rejected hunk (saved · Ctrl+Z in file or Edit mode undoes)")
		}
	} else {
		a.notify("Rejected hunk in buffer (unsaved · Ctrl+S to save, Ctrl+Z to undo)")
	}
	rf.Recompute(nextText, true)
	delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
	st.Session.PruneClean()
	a.rebuildReviewRows()
	a.clampReviewSelection()
	a.scrollToSelectedReviewHunk()
	a.refreshGit()
	if len(st.Session.Files) == 0 {
		a.closeAgentReview()
	}
	a.syncDaemonState(false)
}

func (a *App) reviewAcceptCurrentFile() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	if st.SelectedFile < 0 || st.SelectedFile >= len(st.Session.Files) {
		return
	}
	rf := st.Session.Files[st.SelectedFile]
	rf.AcceptAll()
	rf.ExternalConflict = false
	delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
	st.Session.PruneClean()
	a.rebuildReviewRows()
	a.clampReviewSelection()
	a.scrollToSelectedReviewHunk()
	if len(st.Session.Files) == 0 {
		a.notify("All agent changes accepted")
		a.closeAgentReview()
	} else {
		a.notify("Accepted all hunks in " + rf.RelPath)
	}
	a.syncDaemonState(false)
}

func (a *App) reviewRejectCurrentFile() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	if st.SelectedFile < 0 || st.SelectedFile >= len(st.Session.Files) {
		return
	}
	rf := st.Session.Files[st.SelectedFile]
	a.choose("Reject all changes in "+rf.RelPath+"?", []item{
		{Label: "Reject file", Detail: fmt.Sprintf("revert +%d -%d lines", rf.Added, rf.Removed), Action: func() {
			a.doRejectReviewFile(rf)
			st.Session.PruneClean()
			a.rebuildReviewRows()
			a.clampReviewSelection()
			a.refreshGit()
			if len(st.Session.Files) == 0 {
				a.closeAgentReview()
			}
			a.syncDaemonState(false)
		}},
		{Label: "Cancel"},
	})
}

func (a *App) doRejectReviewFile(rf *review.File) {
	if rf == nil || rf.Binary {
		return
	}
	st := a.ensureAgentReview()
	if !rf.BaseExists {
		_ = a.workspace().Remove(a.ctx, rf.AbsPath, nil)
		st.Session.RemoveFile(rf.AbsPath)
		delete(st.Docs, canonicalReviewKey(rf.AbsPath))
		a.scanTree()
		return
	}
	doc, err := a.reviewDocForFile(rf)
	if err != nil {
		a.showError(err)
		return
	}
	wasClean := !doc.Dirty()
	cur := doc.Buffer.String()
	if cur != rf.BaseText {
		a.applyEditsToDoc(doc, []text.Edit{{Start: 0, End: len(cur), Text: rf.BaseText}})
	}
	if wasClean && a.cfg.AgentReview.EffectiveAutoSaveOnReject() {
		a.recordSelfWrite(doc.Path, []byte(rf.BaseText))
		if err := doc.Save(false); err == nil {
			a.recordSelfWriteDoc(doc)
		}
	}
	rf.ExternalConflict = false
	rf.Recompute(doc.Buffer.String(), true)
	delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
}

func (a *App) reviewAcceptAll() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	for _, rf := range st.Session.Files {
		rf.AcceptAll()
		rf.ExternalConflict = false
	}
	st.Session.PruneClean()
	a.notify("Accepted all agent changes")
	a.closeAgentReview()
	a.syncDaemonState(false)
}

func (a *App) reviewRejectAll() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	sum := st.Session.Summary()
	a.choose(fmt.Sprintf("Reject all changes across %d file(s)?", sum.PendingFiles), []item{
		{Label: "Reject all changes", Detail: fmt.Sprintf("revert +%d -%d lines", sum.Added, sum.Removed), Action: func() {
			files := append([]*review.File(nil), st.Session.Files...)
			for _, rf := range files {
				a.doRejectReviewFile(rf)
			}
			st.Session.PruneClean()
			a.refreshGit()
			a.notify("Rejected all agent changes")
			a.closeAgentReview()
			a.syncDaemonState(false)
		}},
		{Label: "Cancel"},
	})
}

func (a *App) reviewResolveConflict(loadDisk bool) {
	if !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	if st.SelectedFile < 0 || st.SelectedFile >= len(st.Session.Files) {
		return
	}
	rf := st.Session.Files[st.SelectedFile]
	if !rf.ExternalConflict {
		return
	}
	doc, err := a.reviewDocForFile(rf)
	if err != nil {
		a.showError(err)
		return
	}
	if loadDisk {
		fresh, err := editor.OpenWith(a.workspace().FileStore(), rf.AbsPath)
		if err != nil {
			a.showError(err)
			return
		}
		rf.BaseText = doc.Buffer.String()
		rf.BaseExists = true
		diskText := fresh.Buffer.String()
		a.applyEditsToDoc(doc, []text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: diskText}})
		rf.ExternalConflict = false
		rf.Recompute(diskText, true)
		a.notify("Loaded disk changes into review · your previous buffer is the diff base")
	} else {
		rf.ExternalConflict = false
		rf.Recompute(doc.Buffer.String(), true)
		a.notify("Kept your unsaved editor buffer for " + rf.RelPath)
	}
	delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
	a.rebuildReviewRows()
	a.invalidate()
}

func (a *App) reviewToggleViewMode() {
	if !a.reviewingAgent() {
		return
	}
	if a.agentReview.ViewMode == "split" {
		a.agentReview.ViewMode = "unified"
	} else {
		a.exitReviewInlineEdit()
		a.agentReview.ViewMode = "split"
	}
	a.rebuildReviewRows()
	a.invalidate()
}

func (a *App) reviewOpenCurrentFile() {
	if !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	if st.SelectedFile < 0 || st.SelectedFile >= len(st.Session.Files) {
		return
	}
	rf := st.Session.Files[st.SelectedFile]
	line := 0
	if st.SelectedHunk >= 0 && st.SelectedHunk < len(st.HunkAnchors) {
		anc := st.HunkAnchors[st.SelectedHunk]
		if anc.FileIdx == st.SelectedFile && anc.HunkIdx < len(rf.Hunks) {
			line = rf.Hunks[anc.HunkIdx].CurrStartLine
		}
	}
	a.closeAgentReview()
	a.jump(rf.AbsPath, line, 0)
}

func canonicalReviewKey(p string) string {
	return filepath.ToSlash(filepath.Clean(p))
}
