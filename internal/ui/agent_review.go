package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	stdpath "path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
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

type reviewUndoEntry struct {
	AbsPath                string
	RelPath                string
	PrevBaseText           string
	PrevBaseExists         bool
	PrevBaseUnavailable    bool
	PrevBaseUnavailableMsg string
	PrevBinary             bool
	PrevTooLarge           bool
	PrevExternalConflict   bool
	Source                 review.Source
	AgentName              string
	LaneID                 int
	LaneTitle              string
	Owner                  *agentReviewState
}

type reviewFileRef struct {
	File  *review.File
	Owner *agentReviewState
}

type acceptedTurnState struct {
	exists     bool
	isText     bool
	hash       [32]byte
	rawHash    [32]byte
	hasRawHash bool
}

func newTextSnapshotHash(text string, rawHash [32]byte, hasRawHash bool) acceptedTurnState {
	return acceptedTurnState{
		exists:     true,
		isText:     true,
		hash:       sha256.Sum256([]byte(text)),
		rawHash:    rawHash,
		hasRawHash: hasRawHash,
	}
}

func (acc acceptedTurnState) matches(exists, isBinary, hasText bool, currText string, rawHash [32]byte, hasRawHash bool) bool {
	if acc.exists != exists {
		return false
	}
	if !exists {
		return true
	}
	if acc.isText {
		if isBinary || !hasText {
			return false
		}
		return acc.hash == sha256.Sum256([]byte(currText))
	}
	return hasRawHash && acc.hash == rawHash
}

type agentReviewState struct {
	Active             bool
	ResetGen           uint64
	TurnGen            uint64
	seqMu              sync.Mutex
	NextFileSeq        uint64
	AppliedFileSeqs    map[string]uint64
	GitTrackedPaths    map[string]bool
	Session            *review.Session
	SelfWrites         *review.SelfWriteTracker
	Baselines          *review.BaselineCache
	AcceptedTurnHashes map[string]acceptedTurnState
	SnapshotHashes     map[string]acceptedTurnState
	WatchHints         map[string]struct{}
	PreTurnGit         map[string]string
	BaselineMode       string // "turn" (default) | "head" | "index"
	ViewMode           string // "unified" | "split"
	LaneFilterID       int    // 0 = all lanes, >0 = show only files tagged with LaneID
	UndoStack          []reviewUndoEntry

	Docs         map[string]*editor.Document
	Highlights   map[string]*reviewFileHighlight
	DisplayFiles []reviewFileRef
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

	// In-place editing state (bound by stable canonical path so list re-sorting
	// on incoming ACP edits never targets another file).
	Editing          bool
	EditPath         string
	EditDoc          *editor.Document
	EditView         *editor.View
	EditRecomputeDue time.Time

	// External terminal agent probe cache.
	ActiveTerminalAgent string
	AgentProbeRunning   bool
	LastAgentProbe      time.Time
}

func (st *agentReviewState) nextFileSeq() uint64 {
	if st == nil {
		return 0
	}
	st.seqMu.Lock()
	st.NextFileSeq++
	seq := st.NextFileSeq
	st.seqMu.Unlock()
	return seq
}

func (st *agentReviewState) markFileApplied(key string, seq uint64) {
	if st == nil || key == "" || seq == 0 {
		return
	}
	st.seqMu.Lock()
	if st.AppliedFileSeqs == nil {
		st.AppliedFileSeqs = make(map[string]uint64)
	}
	if seq > st.AppliedFileSeqs[key] {
		st.AppliedFileSeqs[key] = seq
	}
	st.seqMu.Unlock()
}

func (st *agentReviewState) advanceFileSeq(key string) uint64 {
	if st == nil {
		return 0
	}
	st.seqMu.Lock()
	st.NextFileSeq++
	seq := st.NextFileSeq
	if key != "" {
		if st.AppliedFileSeqs == nil {
			st.AppliedFileSeqs = make(map[string]uint64)
		}
		if seq > st.AppliedFileSeqs[key] {
			st.AppliedFileSeqs[key] = seq
		}
	}
	st.seqMu.Unlock()
	return seq
}

func (st *agentReviewState) isStaleFileSeq(key string, seq uint64) bool {
	if st == nil || key == "" || seq == 0 {
		return false
	}
	st.seqMu.Lock()
	stale := seq < st.AppliedFileSeqs[key]
	st.seqMu.Unlock()
	return stale
}

func (st *agentReviewState) clearFileSeqs() {
	if st == nil {
		return
	}
	st.seqMu.Lock()
	clear(st.AppliedFileSeqs)
	st.seqMu.Unlock()
}

// selfWriteTracker returns the App-wide thread-safe SelfWriteTracker without
// touching UI-loop-only agentReviewState fields.
func (a *App) selfWriteTracker() *review.SelfWriteTracker {
	a.selfWritesMu.Lock()
	if a.selfWrites == nil {
		a.selfWrites = review.NewSelfWriteTracker(4 * time.Second)
	}
	tracker := a.selfWrites
	a.selfWritesMu.Unlock()
	return tracker
}

func (a *App) newAgentReviewState() *agentReviewState {
	return &agentReviewState{
		AppliedFileSeqs:    make(map[string]uint64),
		GitTrackedPaths:    make(map[string]bool),
		Session:            review.NewSession("default", review.SourceACP, ""),
		SelfWrites:         a.selfWriteTracker(),
		Baselines:          review.NewBaselineCache(32 << 20),
		AcceptedTurnHashes: make(map[string]acceptedTurnState),
		SnapshotHashes:     make(map[string]acceptedTurnState),
		WatchHints:         make(map[string]struct{}),
		PreTurnGit:         make(map[string]string),
		BaselineMode:       "turn",
		ViewMode:           a.cfg.AgentReview.EffectiveViewMode(),
		Docs:               make(map[string]*editor.Document),
		Highlights:         make(map[string]*reviewFileHighlight),
	}
}

func (a *App) ensureAgentReview() *agentReviewState {
	if a.agentReview == nil {
		a.agentReview = a.newAgentReviewState()
	}
	return a.agentReview
}

// allReviewStates returns the main workspace review state (if initialized) plus
// every Worktree lane's dedicated *agentReviewState.
func (a *App) allReviewStates() []*agentReviewState {
	var states []*agentReviewState
	seen := make(map[*agentReviewState]bool, 4)
	if a.agentReview != nil {
		states = append(states, a.agentReview)
		seen[a.agentReview] = true
	}
	if a.adeMux != nil {
		for _, l := range a.adeMux.lanes {
			if l != nil && l.Isolation == adeLaneWorktree && l.Review != nil && !seen[l.Review] {
				states = append(states, l.Review)
				seen[l.Review] = true
			}
		}
	}
	return states
}

// reviewTargetForCurrentACP resolves the originating ADE lane (if any), its
// dedicated *agentReviewState (lane.Review for Worktree lanes, a.agentReview
// otherwise), and its effective workspace root.
func (a *App) reviewTargetForCurrentACP() (*adeLane, *agentReviewState, string) {
	var lane *adeLane
	if a.acp != nil {
		lane = a.laneForACPState(a.acp)
	}
	if lane != nil && lane.Isolation == adeLaneWorktree && strings.TrimSpace(lane.WorkRoot) != "" {
		if lane.Review == nil {
			lane.Review = a.newAgentReviewState()
			if lane.Review.Session != nil {
				lane.Review.Session.ID = lane.WorkRoot
			}
		}
		return lane, lane.Review, lane.WorkRoot
	}
	return lane, a.ensureAgentReview(), a.root
}

func (a *App) reviewOwnerForFile(rf *review.File) *agentReviewState {
	if rf != nil {
		if rf.LaneID > 0 {
			if l := a.findADELane(rf.LaneID); l != nil && l.Isolation == adeLaneWorktree && l.Review != nil {
				return l.Review
			}
		}
		for _, s := range a.allReviewStates() {
			if s != nil && s.Session != nil && s.Session.FileByPath(rf.AbsPath) == rf {
				return s
			}
		}
	}
	return a.ensureAgentReview()
}

func (a *App) reviewRelPathForRoot(absPath, baseRoot string) string {
	if baseRoot == "" || sameCanonicalPath(baseRoot, a.root) {
		return a.workspaceRelPath(absPath)
	}
	canonBase := a.canonicalReviewPath(baseRoot)
	canonAbs := a.canonicalReviewPath(absPath)
	if a.usesRemotePOSIXPaths() {
		if rel, err := posixRel(canonBase, canonAbs); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
			return rel
		}
	} else {
		if rel, err := filepath.Rel(canonBase, canonAbs); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return a.workspaceRelPath(absPath)
}

func (a *App) pathWithinRoot(absPath, baseRoot string) bool {
	if absPath == "" || baseRoot == "" {
		return false
	}
	canonBase := a.canonicalReviewPath(baseRoot)
	canonAbs := a.canonicalReviewPath(absPath)
	if sameCanonicalPath(canonAbs, canonBase) {
		return true
	}
	if a.usesRemotePOSIXPaths() {
		rel, err := posixRel(canonBase, canonAbs)
		return err == nil && rel != "" && rel != ".." && !strings.HasPrefix(rel, "../")
	}
	rel, err := filepath.Rel(canonBase, canonAbs)
	return err == nil && rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// syncReviewDisplayFiles builds the deterministic aggregated list of all review
// files across the main workspace and every Worktree lane.
func (a *App) syncReviewDisplayFiles() []reviewFileRef {
	st := a.ensureAgentReview()
	var refs []reviewFileRef
	for _, owner := range a.allReviewStates() {
		if owner == nil || owner.Session == nil {
			continue
		}
		for _, rf := range owner.Session.Files {
			if rf != nil {
				refs = append(refs, reviewFileRef{File: rf, Owner: owner})
			}
		}
	}
	sort.SliceStable(refs, func(i, j int) bool {
		li := strings.ToLower(refs[i].File.RelPath)
		lj := strings.ToLower(refs[j].File.RelPath)
		if li != lj {
			return li < lj
		}
		if refs[i].File.LaneID != refs[j].File.LaneID {
			return refs[i].File.LaneID < refs[j].File.LaneID
		}
		return refs[i].File.AbsPath < refs[j].File.AbsPath
	})
	st.DisplayFiles = refs
	return refs
}

func (a *App) reviewDisplayFiles() []reviewFileRef {
	if a.agentReview == nil {
		return nil
	}
	return a.syncReviewDisplayFiles()
}

func (a *App) reviewFileAt(idx int) (*review.File, *agentReviewState) {
	if a.agentReview == nil {
		return nil, nil
	}
	files := a.agentReview.DisplayFiles
	if idx < 0 || idx >= len(files) {
		files = a.syncReviewDisplayFiles()
	}
	if idx < 0 || idx >= len(files) {
		return nil, nil
	}
	ref := files[idx]
	owner := ref.Owner
	if owner == nil {
		owner = a.reviewOwnerForFile(ref.File)
	}
	return ref.File, owner
}

func (a *App) reviewPruneAllClean() {
	for _, s := range a.allReviewStates() {
		if s != nil && s.Session != nil {
			s.Session.PruneClean()
		}
	}
	if a.agentReview != nil {
		a.syncReviewDisplayFiles()
	}
}

func (a *App) stampReviewFileLane(rf *review.File) {
	if rf == nil || a.acp == nil {
		return
	}
	a.stampReviewFileForLane(rf, a.laneForACPState(a.acp))
}

func (a *App) stampReviewFileForLane(rf *review.File, lane *adeLane) {
	if rf == nil || lane == nil {
		return
	}
	rf.LaneID = lane.ID
	rf.LaneTitle = a.laneDisplayName(lane)
}

func (a *App) toggleReviewLaneFilter() {
	st := a.ensureAgentReview()
	if st.LaneFilterID != 0 {
		st.LaneFilterID = 0
		a.notify("Agent Review: showing all lanes")
	} else {
		al := a.activeADELane()
		if al == nil {
			a.notify("No active ADE lane to filter by")
			return
		}
		st.LaneFilterID = al.ID
		a.notify("Agent Review: showing " + a.laneDisplayName(al))
	}
	a.rebuildReviewRows()
	a.clampReviewSelection()
	a.invalidate()
}

func (st *agentReviewState) editFileTarget() (int, *review.File) {
	if st == nil || !st.Editing || st.EditPath == "" {
		return -1, nil
	}
	key := canonicalReviewKey(st.EditPath)
	if len(st.DisplayFiles) > 0 {
		for i, ref := range st.DisplayFiles {
			if ref.File != nil && canonicalReviewKey(ref.File.AbsPath) == key {
				return i, ref.File
			}
		}
	}
	if st.Session != nil {
		for i, rf := range st.Session.Files {
			if canonicalReviewKey(rf.AbsPath) == key {
				return i, rf
			}
		}
	}
	return -1, nil
}

// cachedReviewDocForPath returns an existing review-managed *editor.Document so
// normal file open/navigation reuses the exact same buffer & undo history.
func (a *App) cachedReviewDocForPath(path string) *editor.Document {
	if path == "" {
		return nil
	}
	key := canonicalReviewKey(a.canonicalReviewPath(path))
	for _, st := range a.allReviewStates() {
		if st == nil || len(st.Docs) == 0 {
			continue
		}
		doc := st.Docs[key]
		if doc == nil || doc.Buffer == nil {
			continue
		}
		if !doc.Dirty() && doc.DiskChanged() {
			delete(st.Docs, key)
			continue
		}
		return doc
	}
	return nil
}

// attachReviewDocToLifecycle ensures a document mutated inside Agent Review
// (inline edit or unsaved Reject) enters a.docs and editor tabs so normal quit,
// Save All, and Daemon DirtyDocs checks never miss unsaved edits.
func (a *App) attachReviewDocToLifecycle(doc *editor.Document) {
	if doc == nil || doc.Buffer == nil {
		return
	}
	a.ensureDocInMasterList(doc)
	if !a.docVisibleInAnyPane(doc) {
		p := a.ensurePaneTree()
		if !p.hasDoc(doc) {
			p.Tabs = append(p.Tabs, doc)
		}
	}
	a.scheduleHighlight(doc)
	a.syncDaemonState(false)
}

func (a *App) docVisibleInAnyPane(doc *editor.Document) bool {
	for _, p := range a.editorPanes() {
		if p != nil && p.hasDoc(doc) {
			return true
		}
	}
	return false
}

// onAgentReviewDocumentClosed evicts a closed *editor.Document from the review
// cache so discarding unsaved changes never revives the closed buffer on reopen,
// and refreshes the review file entry from disk when a dirty buffer was discarded.
func (a *App) onAgentReviewDocumentClosed(d *editor.Document) {
	if d == nil {
		return
	}
	if a.agentReview != nil {
		st := a.agentReview
		if st.Editing && st.EditDoc == d {
			st.EditRecomputeDue = zeroTime
			if st.EditView != nil {
				st.EditView.Close()
			}
			st.Editing = false
			st.EditPath = ""
			st.EditDoc = nil
			st.EditView = nil
			if a.focus == "agentReviewEdit" {
				if st.Active {
					a.focus = "agentReview"
				} else {
					a.focus = "editor"
				}
			}
		}
	}
	var canon, key string
	if d.Path != "" {
		canon = a.canonicalReviewPath(d.Path)
		key = canonicalReviewKey(canon)
	}
	changedAny := false
	for _, st := range a.allReviewStates() {
		if st == nil {
			continue
		}
		if key != "" && st.Docs[key] == d {
			delete(st.Docs, key)
		}
		for k, v := range st.Docs {
			if v == d {
				delete(st.Docs, k)
			}
		}
		if d.Path == "" || st.Session == nil || !d.Dirty() {
			continue
		}
		rf := st.Session.FileByPath(canon)
		if rf == nil || rf.Binary || rf.BaseUnavailable {
			continue
		}
		if _, data, exists, _, err := a.workspace().FileStore().OpenData(rf.AbsPath); err == nil {
			if !exists {
				rf.ExternalConflict = false
				rf.Recompute("", false)
			} else if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
				rf.Binary = true
				rf.ExternalConflict = false
				rf.Recompute("", true)
			} else {
				diskText, _, _ := editor.DecodeText(data)
				rf.ExternalConflict = false
				rf.Recompute(diskText, true)
			}
			st.advanceFileSeq(key)
			delete(st.Highlights, key)
			st.Session.PruneClean()
			changedAny = true
		}
	}
	if changedAny && a.reviewingAgent() {
		a.rebuildReviewRows()
		a.clampReviewSelection()
	}
}

func (a *App) reviewingAgent() bool {
	return a.agentReview != nil && a.agentReview.Active
}

func (a *App) reviewSummary() review.SessionSummary {
	var total review.SessionSummary
	for _, st := range a.allReviewStates() {
		if st == nil || st.Session == nil {
			continue
		}
		sum := st.Session.Summary()
		total.TotalFiles += sum.TotalFiles
		total.PendingFiles += sum.PendingFiles
		total.PendingHunks += sum.PendingHunks
		total.Added += sum.Added
		total.Removed += sum.Removed
	}
	return total
}

func (a *App) reviewSummaryForUI(st *agentReviewState) review.SessionSummary {
	if st == nil || st.LaneFilterID == 0 {
		return a.reviewSummary()
	}
	var sum review.SessionSummary
	for _, ref := range a.reviewDisplayFiles() {
		rf := ref.File
		if rf == nil || !reviewFileVisible(st, rf) {
			continue
		}
		sum.TotalFiles++
		if rf.Pending() || rf.ExternalConflict {
			sum.PendingFiles++
		}
		sum.PendingHunks += len(rf.Hunks)
		sum.Added += rf.Added
		sum.Removed += rf.Removed
	}
	return sum
}

// recordSelfWriteFingerprint records a self-write hash in the synchronized
// SelfWriteTracker. Safe to call from background goroutines (e.g., concurrent
// ACP WriteTextFile handlers) without touching UI-loop-only review state.
func (a *App) recordSelfWriteFingerprint(path string, content []byte) {
	if path == "" {
		return
	}
	a.selfWriteTracker().Record(path, content)
}

func (a *App) recordSelfWrite(path string, content []byte) {
	if path == "" {
		return
	}
	a.recordSelfWriteFingerprint(path, content)
	key := canonicalReviewKey(a.canonicalReviewPath(path))
	st := a.ensureAgentReview()
	st.advanceFileSeq(key)
	for _, s := range a.allReviewStates() {
		if s != nil && s != st {
			s.advanceFileSeq(key)
		}
	}
}

func (a *App) recordSelfWriteDoc(d *editor.Document) {
	if d == nil || d.Path == "" || d.Buffer == nil {
		return
	}
	a.recordSelfWrite(d.Path, []byte(d.Buffer.String()))
	a.selfWriteTracker().RecordHash(d.Path, d.DiskState().Hash)
}

func (a *App) addReviewWatchHint(path string) {
	if path == "" || a.isRemote() {
		return
	}
	if !filepath.IsAbs(path) && a.root != "" {
		path = filepath.Join(a.root, path)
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
	st.ResetGen++
	st.clearFileSeqs()
	clear(st.GitTrackedPaths)
	st.Active = false
	st.Editing = false
	st.EditPath = ""
	if st.EditView != nil {
		st.EditView.Close()
	}
	st.EditDoc = nil
	st.EditView = nil
	st.EditRecomputeDue = zeroTime
	st.Session = review.NewSession("default", review.SourceACP, "")
	st.Baselines.Clear()
	clear(st.AcceptedTurnHashes)
	clear(st.SnapshotHashes)
	st.UndoStack = nil
	st.BaselineMode = "turn"
	st.LaneFilterID = 0
	clear(st.WatchHints)
	clear(st.PreTurnGit)
	clear(st.Docs)
	clear(st.Highlights)
	st.DisplayFiles = nil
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
	_, st, laneRoot := a.reviewTargetForCurrentACP()
	st.TurnGen++
	if st.Session == nil {
		st.Session = review.NewSession(turnID, review.SourceACP, agentName)
	} else {
		st.Session.AgentName = agentName
		st.Session.TurnID = turnID
	}
	// Refresh baselines each turn while keeping already-advanced BaseText for
	// files that are still pending review, so accepted previous turns are never
	// reverted by a later turn's Reject.
	a.capturePreTurnBaselinesFor(st, laneRoot, true)
}

// snapshotReviewBaseline lets users manually lock a clean baseline snapshot
// before running an external terminal agent or multi-file edit pass.
func (a *App) snapshotReviewBaseline() {
	if a.requireWritable() {
		return
	}
	_, st, laneRoot := a.reviewTargetForCurrentACP()
	a.capturePreTurnBaselinesFor(st, laneRoot, true)
	a.notify("Captured pre-edit review baseline snapshot for open & modified files")
}

func (a *App) capturePreTurnBaselines(resetExisting bool) {
	a.capturePreTurnBaselinesFor(a.ensureAgentReview(), a.root, resetExisting)
}

func (a *App) capturePreTurnBaselinesFor(st *agentReviewState, baseRoot string, resetExisting bool) {
	if st == nil {
		st = a.ensureAgentReview()
	}
	if baseRoot == "" {
		baseRoot = a.root
	}
	isWorktreeRoot := baseRoot != "" && !sameCanonicalPath(baseRoot, a.root)
	if resetExisting {
		type pendingBase struct {
			text   string
			exists bool
		}
		var preserved map[string]pendingBase
		if st.Session != nil && len(st.Session.Files) > 0 {
			preserved = make(map[string]pendingBase, len(st.Session.Files))
			for _, rf := range st.Session.Files {
				if rf != nil && rf.Pending() && !rf.BaseUnavailable {
					preserved[a.canonicalReviewPath(rf.AbsPath)] = pendingBase{
						text:   rf.BaseText,
						exists: rf.BaseExists,
					}
				}
			}
		}
		st.Baselines.Clear()
		for canon, pb := range preserved {
			st.Baselines.Set(canon, pb.text, pb.exists)
		}
	}
	// Capture pre-turn baselines of all currently open documents belonging to baseRoot
	// so we isolate the agent's delta from user edits made before the turn.
	openPaths := make(map[string]bool, len(a.docs))
	for _, d := range a.docs {
		if d != nil && d.Path != "" && d.Buffer != nil {
			canon := a.canonicalReviewPath(d.Path)
			if isWorktreeRoot && !a.pathWithinRoot(canon, baseRoot) {
				continue
			}
			openPaths[canon] = true
			st.Baselines.Capture(canon, d.Buffer.String(), d.Exists)
		}
	}
	clear(st.PreTurnGit)
	ws := a.workspace()
	wsGen := a.workspaceGen
	reviewGen := st.ResetGen
	turnGen := st.TurnGen
	snapSeq := st.nextFileSeq()
	if isWorktreeRoot {
		remotePOSIX := a.usesRemotePOSIXPaths()
		go func() {
			const maxPreSnapBytes = 1 << 20
			ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
			defer cancel()
			status, err := ws.GitReadStatus(ctx, baseRoot)
			if err != nil || status.Root == "" {
				return
			}
			preGit := make(map[string]string, len(status.Files))
			type snap struct {
				path   string
				text   string
				exists bool
			}
			var snaps []snap
			for _, f := range status.Files {
				preGit[f.Path] = f.Index + f.Worktree
				if len(snaps) >= 64 {
					continue
				}
				var abs string
				if remotePOSIX {
					abs = stdpath.Join(stdpath.Clean(status.Root), f.Path)
				} else {
					abs = canonicalFSPath(filepath.Join(status.Root, filepath.FromSlash(f.Path)))
				}
				if openPaths[abs] {
					continue
				}
				if info, serr := ws.Stat(ctx, abs); serr == nil && info.Size > maxPreSnapBytes {
					continue
				}
				_, data, exists, _, oerr := ws.FileStore().OpenData(abs)
				if oerr != nil {
					continue
				}
				if !exists {
					snaps = append(snaps, snap{path: abs, exists: false})
					continue
				}
				if len(data) <= maxPreSnapBytes && bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
					decoded, _, _ := editor.DecodeText(data)
					snaps = append(snaps, snap{path: abs, text: decoded, exists: true})
				}
			}
			a.post(func() {
				if a.workspaceGen != wsGen || st.ResetGen != reviewGen || st.TurnGen != turnGen {
					return
				}
				for k, v := range preGit {
					if _, exists := st.PreTurnGit[k]; !exists {
						st.PreTurnGit[k] = v
					}
				}
				for _, s := range snaps {
					if st.isStaleFileSeq(canonicalReviewKey(s.path), snapSeq) {
						continue
					}
					st.Baselines.Capture(s.path, s.text, s.exists)
				}
			})
		}()
		return
	}
	var dirtyUnopened []string
	gitRoot := a.resolvedGitRoot()
	for _, f := range a.git.Files {
		st.PreTurnGit[f.Path] = f.Index + f.Worktree
		if gitRoot != "" && len(dirtyUnopened) < 64 {
			abs := a.canonicalReviewPath(filepath.Join(gitRoot, filepath.FromSlash(f.Path)))
			if !openPaths[abs] {
				dirtyUnopened = append(dirtyUnopened, abs)
			}
		}
	}
	// Pre-snapshot unopened pre-existing Git dirty files (< 1 MiB) so subsequent
	// agent edits on those files only show the agent's incremental diff.
	if len(dirtyUnopened) > 0 {
		go func() {
			const maxPreSnapBytes = 1 << 20
			type snap struct {
				path   string
				text   string
				exists bool
			}
			var snaps []snap
			for _, abs := range dirtyUnopened {
				if info, err := ws.Stat(a.ctx, abs); err == nil && info.Size > maxPreSnapBytes {
					continue
				}
				_, data, exists, _, err := ws.FileStore().OpenData(abs)
				if err != nil {
					continue
				}
				if !exists {
					snaps = append(snaps, snap{path: abs, exists: false})
					continue
				}
				if len(data) <= maxPreSnapBytes && bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
					decoded, _, _ := editor.DecodeText(data)
					snaps = append(snaps, snap{
						path:   abs,
						text:   decoded,
						exists: true,
					})
				}
			}
			if len(snaps) == 0 {
				return
			}
			a.post(func() {
				if a.workspaceGen != wsGen || st.ResetGen != reviewGen || st.TurnGen != turnGen {
					return
				}
				for _, s := range snaps {
					if st.isStaleFileSeq(canonicalReviewKey(s.path), snapSeq) {
						continue
					}
					st.Baselines.Capture(s.path, s.text, s.exists)
				}
			})
		}()
	}
}

func (a *App) onACPTurnFinished(agentName string) {
	lane, st, laneRoot := a.reviewTargetForCurrentACP()
	st.TurnGen++
	a.syncGitAgentChangesForTargetAsync(lane, st, laneRoot, review.SourceACP, agentName, false)
}

func (a *App) canonicalReviewPath(p string) string {
	if p == "" {
		return ""
	}
	if a.isRemote() {
		return a.pathClean(p)
	}
	return canonicalFSPath(p)
}

// resolveUnavailableReviewBaseline lifts BaseUnavailable protection ONLY when
// a confirmed valid baseline is supplied, updating BaseText/BaseExists and
// recomputing the diff so Reject can never revert against an empty placeholder.
func resolveUnavailableReviewBaseline(rf *review.File, baseText string, baseExists, validBase bool, currText string, currExists bool) {
	if rf == nil || !rf.BaseUnavailable {
		return
	}
	if !validBase || (baseExists && baseText == "" && (rf.CurrText != "" || rf.TooLarge || rf.Binary)) {
		rf.Recompute(currText, currExists)
		return
	}
	rf.BaseText = baseText
	rf.BaseExists = baseExists
	rf.BaseUnavailable = false
	rf.BaseUnavailableMsg = ""
	rf.Recompute(currText, currExists)
}

// onACPFileWritten handles exact pre-edit baseline capture from ACP fs/write_text_file.
func (a *App) onACPFileWritten(absPath, diskBase string, diskExists bool, newContent, agentName string) {
	var state editor.DiskState
	decoded, bom, crlf := editor.DecodeText([]byte(newContent))
	if _, data, exists, st, err := a.workspace().FileStore().OpenData(absPath); err == nil && exists {
		state = st
		if bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
			diskDecoded, diskBOM, diskCRLF := editor.DecodeText(data)
			if diskDecoded == decoded {
				bom = diskBOM
				crlf = diskCRLF
			}
		}
	}
	a.onACPFileWrittenWithState(absPath, diskBase, diskExists, true, decoded, bom, crlf, agentName, state)
}

func (a *App) onACPFileWrittenWithState(absPath, diskBase string, diskExists, diskBaseValid bool, newContent string, savedBOM, savedCRLF bool, agentName string, savedState editor.DiskState) {
	lane, st, laneRoot := a.reviewTargetForCurrentACP()
	if !a.pathIsAbs(absPath) && laneRoot != "" {
		absPath = a.pathJoin(laneRoot, absPath)
	}
	absPath = a.canonicalReviewPath(absPath)
	rel := a.reviewRelPathForRoot(absPath, laneRoot)
	key := canonicalReviewKey(absPath)
	existing := st.Session.FileByPath(absPath)
	wasPending := existing != nil && (existing.Pending() || existing.ExternalConflict)
	rawHash := savedState.Hash
	hasRawHash := rawHash != ([32]byte{})

	// Check if file is open in SunBook right now.
	var openDoc *editor.Document
	for _, d := range a.docs {
		if d != nil && sameCanonicalPath(d.Path, absPath) {
			openDoc = d
			break
		}
	}

	baseText, baseExists := diskBase, diskExists
	validBase := diskBaseValid
	if cached, cExists, ok := st.Baselines.Get(absPath); ok {
		baseText, baseExists = cached, cExists
		validBase = true
	} else if openDoc != nil && openDoc.Buffer != nil {
		baseText, baseExists = openDoc.Buffer.String(), openDoc.Exists
		validBase = true
		st.Baselines.Capture(absPath, baseText, baseExists)
	} else if validBase && !(existing != nil && existing.BaseUnavailable && baseExists && baseText == "" && (existing.CurrText != "" || existing.TooLarge || existing.Binary)) {
		st.Baselines.Capture(absPath, baseText, baseExists)
	}

	if openDoc != nil && openDoc.Buffer != nil {
		if openDoc.Dirty() {
			// NEVER overwrite an open document that already has unsaved user edits.
			// Preserve the dirty buffer intact and surface the agent's disk write
			// through the explicit Load Disk / Keep Mine / Compare conflict flow.
			userBuf := openDoc.Buffer.String()
			st.Docs[key] = openDoc
			rf := st.Session.UpsertFile(absPath, rel, userBuf, openDoc.Exists, newContent, true, review.SourceACP, agentName)
			if rf != nil {
				rf.ExternalConflict = true
				a.stampReviewFileForLane(rf, lane)
				delete(st.Highlights, key)
			}
			if st.SnapshotHashes == nil {
				st.SnapshotHashes = make(map[string]acceptedTurnState)
			}
			st.SnapshotHashes[key] = newTextSnapshotHash(newContent, rawHash, hasRawHash)
			st.advanceFileSeq(key)
			a.addReviewWatchHint(absPath)
			if a.reviewingAgent() {
				a.rebuildReviewRows()
			}
			if !wasPending && rf != nil && (rf.Pending() || rf.ExternalConflict) {
				a.handleADENewPendingReview(lane)
			}
			a.notify("Unsaved edits in " + rel + " conflict with ACP write · resolve in Agent Review")
			a.refreshGit()
			a.invalidate()
			a.syncDaemonState(false)
			return
		}
		// Clean open document: sync BOM/CRLF metadata and decoded buffer onto Undo
		// stack while preserving disk state so subsequent saves never emit double BOM
		// or false conflicts.
		openDoc.BOM = savedBOM
		openDoc.CRLF = savedCRLF
		cur := openDoc.Buffer.String()
		if cur != newContent {
			a.applyEditsToDoc(openDoc, []text.Edit{{Start: 0, End: len(cur), Text: newContent}})
		}
		openDoc.SyncCleanDiskState(newContent, savedState, true)
		delete(a.fileStates, openDoc)
		st.Docs[key] = openDoc
	}

	rf := st.Session.UpsertFile(absPath, rel, baseText, baseExists, newContent, true, review.SourceACP, agentName)
	if rf != nil {
		rf.ExternalConflict = false
		a.stampReviewFileForLane(rf, lane)
		if existing != nil && existing.BaseUnavailable {
			// Only lift BaseUnavailable when in turn baseline mode and we have a
			// confirmed non-placeholder baseline, updating BaseText/BaseExists first.
			canResolve := validBase && (st.BaselineMode == "" || st.BaselineMode == "turn")
			resolveUnavailableReviewBaseline(rf, baseText, baseExists, canResolve, newContent, true)
		} else if !validBase {
			rf.BaseUnavailable = true
			rf.BaseUnavailableMsg = "previous file content was binary or unavailable; use Git to revert"
			rf.Recompute(newContent, true)
		} else {
			rf.BaseUnavailable = false
			rf.BaseUnavailableMsg = ""
		}
		if st.SnapshotHashes == nil {
			st.SnapshotHashes = make(map[string]acceptedTurnState)
		}
		st.SnapshotHashes[key] = newTextSnapshotHash(newContent, rawHash, hasRawHash)
		st.advanceFileSeq(key)
		delete(st.AcceptedTurnHashes, key)
		delete(st.Highlights, key)
	}
	a.addReviewWatchHint(absPath)
	if a.reviewingAgent() {
		a.rebuildReviewRows()
	}
	if !wasPending && rf != nil && (rf.Pending() || rf.ExternalConflict) {
		a.handleADENewPendingReview(lane)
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
	lane, st, laneRoot := a.reviewTargetForCurrentACP()
	absPath := rawPath
	if !a.pathIsAbs(absPath) && laneRoot != "" {
		absPath = a.pathJoin(laneRoot, rawPath)
	}
	absPath = a.canonicalReviewPath(absPath)
	rel := a.reviewRelPathForRoot(absPath, laneRoot)
	key := canonicalReviewKey(absPath)
	existing := st.Session.FileByPath(absPath)
	wasPending := existing != nil && (existing.Pending() || existing.ExternalConflict)
	decodedOld, _, _ := editor.DecodeText([]byte(oldText))
	decodedNew, _, _ := editor.DecodeText([]byte(newText))
	baseText, baseExists := decodedOld, oldExists
	if cached, cExists, ok := st.Baselines.Get(absPath); ok {
		baseText, baseExists = cached, cExists
	} else if existing != nil && !existing.BaseUnavailable {
		baseText, baseExists = existing.BaseText, existing.BaseExists
		st.Baselines.Capture(absPath, baseText, baseExists)
	}
	rf := st.Session.UpsertFile(absPath, rel, baseText, baseExists, decodedNew, true, review.SourceACP, agentName)
	if rf != nil {
		a.stampReviewFileForLane(rf, lane)
		if existing != nil && existing.BaseUnavailable {
			// When a watcher/Git scan created a BaseUnavailable placeholder before
			// ACP's structured tool diff arrived, recover the baseline in turn mode
			// once confirmed applicable (never allowing a non-existent base to override
			// a Git-confirmed tracked file or an empty placeholder on non-empty content).
			canResolve := (st.BaselineMode == "" || st.BaselineMode == "turn") &&
				!(st.GitTrackedPaths[key] && !baseExists)
			resolveUnavailableReviewBaseline(rf, baseText, baseExists, canResolve, decodedNew, true)
			if !rf.BaseUnavailable {
				st.Baselines.Capture(absPath, rf.BaseText, rf.BaseExists)
			}
		} else if existing == nil {
			st.Baselines.Capture(absPath, baseText, baseExists)
		}
		toolSeq := st.advanceFileSeq(key)
		reviewGen := st.ResetGen
		if st.SnapshotHashes == nil {
			st.SnapshotHashes = make(map[string]acceptedTurnState)
		}
		newTextHash := sha256.Sum256([]byte(decodedNew))
		prev, hasPrev := st.SnapshotHashes[key]
		if hasPrev && prev.exists && prev.isText && prev.hash == newTextHash && prev.hasRawHash {
			// Same logical snapshot already has a verified raw disk hash (e.g., from
			// preceding fs/write_text_file); preserve it so Reject detects BOM/CRLF changes.
			st.SnapshotHashes[key] = prev
		} else {
			snap := acceptedTurnState{exists: true, isText: true, hash: newTextHash}
			if !a.isRemote() {
				if _, data, exists, dstate, err := a.workspace().FileStore().OpenData(absPath); err == nil && exists && bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
					if diskDecoded, _, _ := editor.DecodeText(data); diskDecoded == decodedNew && dstate.Hash != ([32]byte{}) {
						snap.rawHash = dstate.Hash
						snap.hasRawHash = true
					}
				}
			} else {
				ws := a.workspace()
				wsGen := a.workspaceGen
				go func() {
					_, data, exists, dstate, err := ws.FileStore().OpenData(absPath)
					if err != nil || !exists || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) || dstate.Hash == ([32]byte{}) {
						return
					}
					if diskDecoded, _, _ := editor.DecodeText(data); diskDecoded != decodedNew {
						return
					}
					a.post(func() {
						if a.workspaceGen != wsGen || st.ResetGen != reviewGen || st.isStaleFileSeq(key, toolSeq) {
							return
						}
						if cur, ok := st.SnapshotHashes[key]; ok && cur.exists && cur.isText && cur.hash == newTextHash && !cur.hasRawHash {
							cur.rawHash = dstate.Hash
							cur.hasRawHash = true
							st.SnapshotHashes[key] = cur
						}
					})
				}()
			}
			st.SnapshotHashes[key] = snap
		}
		delete(st.AcceptedTurnHashes, key)
		delete(st.Highlights, key)
	}
	a.addReviewWatchHint(absPath)
	if a.reviewingAgent() {
		a.rebuildReviewRows()
	}
	if !wasPending && rf != nil && (rf.Pending() || rf.ExternalConflict) {
		a.handleADENewPendingReview(lane)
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
	canon := a.canonicalReviewPath(d.Path)
	key := canonicalReviewKey(canon)
	baseText, baseExists := prevText, prevExists
	if cached, cExists, ok := st.Baselines.Get(canon); ok {
		baseText, baseExists = cached, cExists
	} else {
		st.Baselines.Capture(canon, baseText, baseExists)
	}
	st.Docs[key] = d
	st.Session.UpsertFile(canon, a.workspaceRelPath(canon), baseText, baseExists, newText, true, src, agentName)
	st.advanceFileSeq(key)
	delete(st.Highlights, key)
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
	key := canonicalReviewKey(canon)
	rf := st.Session.UpsertFile(canon, a.workspaceRelPath(canon), d.Buffer.String(), d.Exists, d.Buffer.String(), true, src, agentName)
	if rf != nil {
		rf.ExternalConflict = true
	}
	st.Docs[key] = d
	st.advanceFileSeq(key)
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
	st := a.ensureAgentReview()
	agentName, src, active := a.detectActiveExternalAgent()
	if !active && !st.Active {
		// Cold-start probe: if a terminal is running an external CLI agent that
		// hasn't been cached yet, probe now and replay this batch if detected.
		eventsCopy := append([]workspace.WatchEvent(nil), events...)
		a.maybeProbeTerminalAgentWithCallback(func(detected string) {
			if detected != "" {
				a.onExternalWatchEvents(eventsCopy)
			}
		})
		return
	}
	a.maybeProbeTerminalAgentAsync()
	if !active {
		agentName = "External"
		src = review.SourceTerminalAgent
	}

	ws := a.workspace()
	isRemote := a.isRemote()
	remotePOSIX := a.usesRemotePOSIXPaths()
	gitRoot := a.resolvedGitRoot()
	root := a.root
	if !isRemote {
		if root != "" {
			root = canonicalFSPath(root)
		}
		if gitRoot != "" {
			gitRoot = canonicalFSPath(gitRoot)
		}
	} else {
		if root != "" {
			root = a.pathClean(root)
		}
		if gitRoot != "" {
			gitRoot = a.pathClean(gitRoot)
		}
	}
	wsGen := a.workspaceGen
	reviewGen := st.ResetGen
	var candidates []workspace.WatchEvent
	seenCandidate := make(map[string]int, len(events))
	for _, ev := range events {
		if ev.Path == "" {
			continue
		}
		if remotePOSIX {
			if hasIgnoredWatchSegmentRemote(root, ev.Path) {
				continue
			}
		} else if hasIgnoredWatchSegment(a.root, ev.Path) {
			continue
		}
		var dedupKey string
		if remotePOSIX {
			dedupKey = stdpath.Clean(ev.Path)
		} else {
			dedupKey = canonicalReviewKey(ev.Path)
		}
		if idx, exists := seenCandidate[dedupKey]; exists {
			candidates[idx] = ev
			continue
		}
		seenCandidate[dedupKey] = len(candidates)
		candidates = append(candidates, ev)
		if len(candidates) >= 64 {
			break
		}
	}
	if len(candidates) == 0 {
		return
	}
	batchSeq := st.nextFileSeq()

	type inspectedChange struct {
		absPath             string
		relPath             string
		currText            string
		currExists          bool
		currHash            [32]byte
		hasCurrHash         bool
		binary              bool
		tooLarge            bool
		gitBase             string
		gitTracked          bool
		gitConfirmedTracked bool
		baseUnavailable     bool
		baseUnavailableMsg  string
		skip                bool
	}
	knownTrackedGit := make(map[string]bool, len(a.git.Files))
	for _, gf := range a.git.Files {
		if !gf.Untracked() {
			knownTrackedGit[gf.Path] = true
		}
	}

	relForPath := func(base, target string) (string, error) {
		if remotePOSIX {
			return posixRel(base, target)
		}
		rel, err := filepath.Rel(base, target)
		if err != nil {
			return "", err
		}
		return filepath.ToSlash(rel), nil
	}

	go func() {
		batchCtx, batchCancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer batchCancel()

		var (
			liveStatusQueried bool
			liveStatusErr     error
			liveStatusRoot    string
			liveStatusFiles   map[string]gitservice.File
		)
		queryLiveGitStatus := func(dir string) (map[string]gitservice.File, error) {
			if liveStatusQueried {
				return liveStatusFiles, liveStatusErr
			}
			liveStatusQueried = true
			ctx, cancel := context.WithTimeout(batchCtx, 3*time.Second)
			defer cancel()
			status, err := ws.GitReadStatus(ctx, dir)
			if err != nil {
				liveStatusErr = err
				return nil, err
			}
			liveStatusRoot = status.Root
			liveStatusFiles = make(map[string]gitservice.File, len(status.Files))
			for _, f := range status.Files {
				liveStatusFiles[f.Path] = f
			}
			return liveStatusFiles, nil
		}

		resolvedGitRoot := gitRoot
		if resolvedGitRoot == "" && root != "" {
			if _, serr := queryLiveGitStatus(root); serr == nil && liveStatusRoot != "" {
				resolvedGitRoot = liveStatusRoot
				if !isRemote {
					resolvedGitRoot = canonicalFSPath(resolvedGitRoot)
				} else if remotePOSIX {
					resolvedGitRoot = stdpath.Clean(resolvedGitRoot)
				} else {
					resolvedGitRoot = filepath.Clean(resolvedGitRoot)
				}
			}
		}

		var changes []inspectedChange
		for _, ev := range candidates {
			var absPath string
			if !isRemote {
				absPath = canonicalFSPath(filepath.Clean(ev.Path))
			} else if remotePOSIX {
				absPath = stdpath.Clean(ev.Path)
			} else {
				absPath = filepath.Clean(ev.Path)
			}
			ic := inspectedChange{
				absPath: absPath,
			}
			if root != "" {
				if rel, err := relForPath(root, ic.absPath); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
					ic.relPath = rel
				} else {
					ic.relPath = ic.absPath
				}
			} else {
				ic.relPath = ic.absPath
			}

			if isRemote {
				fi, serr := ws.Stat(batchCtx, ic.absPath)
				if serr == nil && fi.IsDir {
					continue
				}
				if serr != nil {
					if os.IsNotExist(serr) || errors.Is(serr, os.ErrNotExist) {
						ic.currExists = false
						ic.currHash = sha256.Sum256(nil)
						ic.hasCurrHash = true
					} else {
						continue
					}
				} else if fi.IsRegular {
					if fi.Size > 16<<20 {
						ic.currExists = true
						ic.tooLarge = true
					} else {
						_, data, exists, dstate, oerr := ws.FileStore().OpenData(ic.absPath)
						if oerr != nil {
							continue
						}
						if !exists {
							ic.currExists = false
							ic.currHash = sha256.Sum256(nil)
							ic.hasCurrHash = true
						} else {
							sum := dstate.Hash
							if sum == ([32]byte{}) {
								sum = sha256.Sum256(data)
							}
							if st.SelfWrites.IsSelfWrite(ic.absPath, sum) {
								continue
							}
							ic.currExists = true
							ic.currHash = sum
							ic.hasCurrHash = true
							if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
								ic.binary = true
							} else {
								ic.currText, _, _ = editor.DecodeText(data)
								if len(data) > review.MaxDiffBytes {
									ic.tooLarge = true
								}
							}
						}
					}
				} else {
					continue
				}
			} else {
				info, err := os.Stat(ev.Path)
				if err == nil && info.IsDir() {
					continue
				}
				if err != nil {
					if os.IsNotExist(err) {
						ic.currExists = false
						ic.currHash = sha256.Sum256(nil)
						ic.hasCurrHash = true
					} else {
						continue
					}
				} else if info.Mode().IsRegular() {
					if info.Size() > review.MaxDiffBytes {
						ic.currExists = true
						// Distinguish large UTF-8 text from true binary using an 8 KiB prefix sniff.
						if isFileBinaryPrefix(ic.absPath) {
							ic.binary = true
						} else if info.Size() <= 16<<20 {
							if data, rerr := os.ReadFile(ic.absPath); rerr == nil {
								sum := sha256.Sum256(data)
								if st.SelfWrites.IsSelfWrite(ic.absPath, sum) {
									continue
								}
								ic.currHash = sum
								ic.hasCurrHash = true
								ic.currText, _, _ = editor.DecodeText(data)
								ic.tooLarge = true
							}
						} else {
							ic.tooLarge = true
						}
					} else {
						data, rerr := os.ReadFile(ic.absPath)
						if rerr != nil {
							continue
						}
						sum := sha256.Sum256(data)
						if st.SelfWrites.IsSelfWrite(ic.absPath, sum) {
							continue
						}
						ic.currExists = true
						ic.currHash = sum
						ic.hasCurrHash = true
						if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
							ic.binary = true
						} else {
							ic.currText, _, _ = editor.DecodeText(data)
						}
					}
				} else {
					continue
				}
			}

			gitChecked := false
			if resolvedGitRoot != "" {
				if slashRel, err := relForPath(resolvedGitRoot, ic.absPath); err == nil && slashRel != "" && !strings.HasPrefix(slashRel, "..") {
					gitChecked = true
					if base, ok, gerr := ws.GitReadBaseContent(batchCtx, resolvedGitRoot, slashRel); gerr == nil && ok {
						ic.gitBase = decodeGitText(base)
						ic.gitTracked = true
						ic.gitConfirmedTracked = true
					} else if knownTrackedGit[slashRel] {
						// File is tracked in Git but its base exceeded MaxGutterBytes (1 MiB) or failed to read.
						ic.gitTracked = true
						ic.gitConfirmedTracked = true
						ic.baseUnavailable = true
						ic.baseUnavailableMsg = "Git baseline exceeds 1 MiB limit or could not be read; use Git to revert"
					} else {
						// Never assume a file is untracked from a stale a.git.Files snapshot
						// (clean repos have empty a.git.Files on first edit). Query live
						// git status and fail closed unless positively confirmed untracked.
						files, serr := queryLiveGitStatus(resolvedGitRoot)
						if serr != nil {
							ic.gitTracked = true
							ic.gitConfirmedTracked = true
							ic.baseUnavailable = true
							ic.baseUnavailableMsg = "Git baseline could not be verified; use Git to revert"
						} else if f, found := files[slashRel]; found {
							if !f.Untracked() {
								ic.gitTracked = true
								ic.gitConfirmedTracked = true
								ic.baseUnavailable = true
								ic.baseUnavailableMsg = "Git baseline exceeds 1 MiB limit or could not be read; use Git to revert"
							} else if ic.currExists {
								// Git "??" only indicates an untracked path, NOT that the file
								// was absent before the agent edited it (it may be a pre-existing
								// untracked user draft). Leave gitConfirmedTracked=false so a
								// pre-captured ("", false) baseline (e.g., ACP WriteTextFile) is
								// honored while unknown untracked files fail closed with Reject disabled.
								ic.gitTracked = true
								ic.baseUnavailable = true
								ic.baseUnavailableMsg = "Untracked file has no Git baseline or pre-edit snapshot; destructive Reject disabled"
							}
						} else if ic.currExists {
							// Existing file not reported as untracked (e.g., clean tracked >1 MiB
							// or ignored): fail closed so Reject File can never delete it.
							ic.gitTracked = true
							ic.gitConfirmedTracked = true
							ic.baseUnavailable = true
							ic.baseUnavailableMsg = "Git baseline exceeds 1 MiB limit or file is ignored; use Git to revert"
						}
					}
				}
			}
			if !gitChecked {
				// Outside a Git repository (local or Remote-SSH), a watch event alone
				// does NOT prove whether the file existed before the edit. Fail closed
				// as BaseUnavailable unless a pre-captured baseline exists in st.Baselines.
				ic.gitTracked = true
				ic.baseUnavailable = true
				ic.baseUnavailableMsg = "No Git baseline or pre-edit snapshot available; destructive Reject disabled"
			}
			if ic.gitTracked && !ic.baseUnavailable && ic.currExists && !ic.binary && !ic.tooLarge && ic.currText == ic.gitBase {
				ic.skip = true
			}
			changes = append(changes, ic)
		}
		if len(changes) == 0 {
			return
		}
		a.post(func() {
			if a.workspaceGen != wsGen || a.agentReview == nil || a.agentReview.ResetGen != reviewGen {
				return
			}
			updated := false
			for _, ic := range changes {
				canon := a.canonicalReviewPath(ic.absPath)
				key := canonicalReviewKey(canon)
				if st.isStaleFileSeq(key, batchSeq) {
					continue
				}
				// Never clobber an open dirty document with external disk content.
				var dirtyDoc *editor.Document
				for _, d := range a.docs {
					if d != nil && d.Buffer != nil && sameCanonicalPath(d.Path, canon) && d.Dirty() {
						dirtyDoc = d
						break
					}
				}
				if dirtyDoc != nil {
					a.onExternalDirtyDocConflict(dirtyDoc)
					st.markFileApplied(key, batchSeq)
					updated = true
					continue
				}
				existing := st.Session.FileByPath(canon)
				if ic.skip && existing == nil {
					st.markFileApplied(key, batchSeq)
					continue
				}
				if existing == nil {
					hasText := !ic.binary && (!ic.tooLarge || ic.currText != "")
					if acc, ok := st.AcceptedTurnHashes[key]; ok && acc.matches(ic.currExists, ic.binary, hasText, ic.currText, ic.currHash, ic.hasCurrHash) {
						st.markFileApplied(key, batchSeq)
						continue
					}
				}
				baseText, baseExists := ic.gitBase, ic.gitTracked
				baseUnavailable := ic.baseUnavailable
				baseUnavailableMsg := ic.baseUnavailableMsg
				if cached, cExists, ok := st.Baselines.Get(canon); ok {
					// Never let a stale false-untracked ("", false) override a positively Git-tracked file.
					if ic.gitConfirmedTracked && baseUnavailable && baseExists && !cExists && cached == "" {
						st.Baselines.Delete(canon)
					} else {
						baseText, baseExists = cached, cExists
						baseUnavailable = false
						baseUnavailableMsg = ""
					}
				} else if existing != nil {
					if !(ic.gitConfirmedTracked && baseUnavailable && !existing.BaseExists && existing.BaseText == "") {
						baseText, baseExists = existing.BaseText, existing.BaseExists
						baseUnavailable = existing.BaseUnavailable
						if existing.BaseUnavailableMsg != "" {
							baseUnavailableMsg = existing.BaseUnavailableMsg
						}
					}
				} else if !baseUnavailable {
					st.Baselines.Capture(canon, baseText, baseExists)
				}
				if !ic.binary && !ic.tooLarge && !baseUnavailable && baseText == ic.currText && baseExists == ic.currExists && existing == nil {
					st.markFileApplied(key, batchSeq)
					continue
				}
				rf := st.Session.UpsertFile(canon, ic.relPath, baseText, baseExists, ic.currText, ic.currExists, src, agentName)
				if rf != nil {
					if ic.gitConfirmedTracked {
						if st.GitTrackedPaths == nil {
							st.GitTrackedPaths = make(map[string]bool)
						}
						st.GitTrackedPaths[key] = true
					}
					rf.Binary = ic.binary
					if ic.tooLarge {
						rf.TooLarge = true
					}
					if baseUnavailable {
						rf.BaseUnavailable = true
						if baseUnavailableMsg == "" {
							baseUnavailableMsg = "Baseline unavailable; destructive Reject disabled"
						}
						rf.BaseUnavailableMsg = baseUnavailableMsg
						rf.Recompute(ic.currText, ic.currExists)
					} else if rf.BaseUnavailable {
						resolveUnavailableReviewBaseline(rf, baseText, baseExists, true, ic.currText, ic.currExists)
					}
					if st.SnapshotHashes == nil {
						st.SnapshotHashes = make(map[string]acceptedTurnState)
					}
					if !ic.currExists {
						st.SnapshotHashes[key] = acceptedTurnState{exists: false, isText: true, hash: sha256.Sum256(nil)}
					} else if !ic.binary && (!ic.tooLarge || ic.currText != "") {
						st.SnapshotHashes[key] = newTextSnapshotHash(ic.currText, ic.currHash, ic.hasCurrHash)
					} else if ic.hasCurrHash {
						st.SnapshotHashes[key] = acceptedTurnState{exists: true, isText: false, hash: ic.currHash, rawHash: ic.currHash, hasRawHash: true}
					}
					st.markFileApplied(key, batchSeq)
					delete(st.AcceptedTurnHashes, key)
					delete(st.Highlights, key)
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

func isFileBinaryPrefix(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	buf := make([]byte, 8192)
	n, err := io.ReadFull(f, buf)
	if err != nil && !os.IsNotExist(err) && err != io.EOF && err != io.ErrUnexpectedEOF {
		return true
	}
	sample := buf[:n]
	return bytes.IndexByte(sample, 0) >= 0 || !utf8.Valid(sample)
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
	a.maybeProbeTerminalAgentWithCallback(nil)
}

func (a *App) maybeProbeTerminalAgentWithCallback(onDetected func(detected string)) {
	st := a.ensureAgentReview()
	if st.AgentProbeRunning {
		return
	}
	if onDetected == nil && time.Since(st.LastAgentProbe) < 1500*time.Millisecond {
		return
	}
	snaps := a.snapshotTerminalsForPlugin()
	if len(snaps) == 0 {
		prev := st.ActiveTerminalAgent
		st.ActiveTerminalAgent = ""
		if prev != "" {
			a.syncGitAgentChangesAsync(review.SourceTerminalAgent, prev, false)
		}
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
			if a.agentReview == nil {
				return
			}
			prev := a.agentReview.ActiveTerminalAgent
			a.agentReview.AgentProbeRunning = false
			a.agentReview.ActiveTerminalAgent = detected
			if prev != "" && detected == "" {
				// Terminal agent returned to shell idle: sweep unexpanded directories via Git.
				a.syncGitAgentChangesAsync(review.SourceTerminalAgent, prev, false)
			}
			if onDetected != nil {
				onDetected(detected)
			}
		})
	}()
}

// syncGitAgentChangesAsync scans Git working tree changes (essential for Remote-SSH
// where fsnotify is unavailable, and for unwatched subdirectories on local hosts).
func (a *App) syncGitAgentChangesAsync(src review.Source, agentName string, openAfter bool) {
	lane, st, targetRoot := a.reviewTargetForCurrentACP()
	if src == review.SourceWorkspaceGit {
		// Workspace-wide review request uses the main workspace unless the active
		// ADE lane is a Worktree lane.
		if lane == nil || lane.Isolation != adeLaneWorktree {
			st = a.ensureAgentReview()
			targetRoot = a.root
		}
	}
	a.syncGitAgentChangesForTargetAsync(lane, st, targetRoot, src, agentName, openAfter)
}

func (a *App) syncGitAgentChangesForTargetAsync(lane *adeLane, st *agentReviewState, targetRoot string, src review.Source, agentName string, openAfter bool) {
	if a.readOnly {
		if openAfter {
			a.promptTrustFolder(a.root, true)
		}
		return
	}
	if st == nil {
		st = a.ensureAgentReview()
	}
	ws := a.workspace()
	remotePOSIX := a.usesRemotePOSIXPaths()
	isWorktreeTarget := lane != nil && lane.Isolation == adeLaneWorktree && strings.TrimSpace(targetRoot) != ""
	var gitRoot string
	if isWorktreeTarget {
		gitRoot = targetRoot
	} else {
		gitRoot = a.resolvedGitRoot()
		if gitRoot == "" {
			gitRoot = a.root
		}
	}
	wsGen := a.workspaceGen
	reviewGen := st.ResetGen
	batchSeq := st.nextFileSeq()
	baselineMode := st.BaselineMode
	if baselineMode == "" && a.agentReview != nil && a.agentReview.BaselineMode != "" {
		baselineMode = a.agentReview.BaselineMode
	}
	if baselineMode == "" {
		baselineMode = "turn"
	}
	preTurnCopy := make(map[string]string, len(st.PreTurnGit))
	for k, v := range st.PreTurnGit {
		preTurnCopy[k] = v
	}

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
			absPath             string
			relPath             string
			baseText            string
			baseExists          bool
			gitConfirmedTracked bool
			baseUnavailable     bool
			baseUnavailableMsg  string
			currText            string
			currExists          bool
			currHash            [32]byte
			binary              bool
			tooLarge            bool
			preExisted          bool
		}
		var loaded []gitLoadedFile
		for _, f := range status.Files {
			if len(loaded) >= 64 {
				break
			}
			var absPath string
			if remotePOSIX {
				absPath = stdpath.Join(stdpath.Clean(status.Root), f.Path)
			} else {
				absPath = filepath.Join(status.Root, filepath.FromSlash(f.Path))
			}
			relPath := f.Path
			// Separate "untracked in Git (??)" from "proven absent before agent edit",
			// and determine tracked baseline existence independently of ReadBaseContent's
			// 1 MiB gutter cap so neither pre-existing untracked drafts nor large tracked
			// files can be deleted by Reject File.
			var baseExists bool
			var gitConfirmedTracked bool
			var baseText string
			var baseUnavailable bool
			var baseUnavailableMsg string
			switch {
			case f.Untracked():
				baseExists = true
				baseUnavailable = true
				baseUnavailableMsg = "Untracked file has no Git baseline or pre-edit snapshot; destructive Reject disabled"
			case baselineMode == "index":
				gitConfirmedTracked = true
				baseExists = f.Index != "D"
			case baselineMode == "head":
				gitConfirmedTracked = true
				baseExists = f.Index != "A"
			default: // "turn": HEAD or staged index
				gitConfirmedTracked = true
				baseExists = true
			}

			if baseExists && !baseUnavailable {
				switch baselineMode {
				case "index":
					cmp, cerr := ws.GitCompare(ctx, status.Root, f, false)
					if cerr != nil {
						baseUnavailable = true
						baseUnavailableMsg = "Git index baseline could not be read (" + cerr.Error() + "); revert via Git"
					} else if cmp.Binary {
						baseUnavailable = true
						baseUnavailableMsg = "Git index baseline is binary; revert via Git"
					} else {
						baseText = decodeGitText(cmp.Old)
					}
				default:
					txt, ok, gerr := ws.GitReadBaseContent(ctx, status.Root, f.Path)
					if gerr != nil || !ok {
						baseUnavailable = true
						baseUnavailableMsg = "Git baseline exceeds 1 MiB cap or could not be read; revert via Git"
					} else {
						baseText = decodeGitText(txt)
					}
				}
			}

			var currText string
			var currExists, binary, tooLarge bool
			currHash := sha256.Sum256(nil)
			_, data, exists, _, oerr := ws.FileStore().OpenData(absPath)
			if oerr == nil && exists {
				currExists = true
				currHash = sha256.Sum256(data)
				if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
					binary = true
				} else {
					currText, _, _ = editor.DecodeText(data)
					if len(data) > review.MaxDiffBytes {
						tooLarge = true
					}
				}
			}
			if f.Untracked() && !currExists {
				continue
			}
			if !binary && !tooLarge && !baseUnavailable && baseText == currText && baseExists == currExists {
				continue
			}
			_, preExisted := preTurnCopy[f.Path]
			loaded = append(loaded, gitLoadedFile{
				absPath:             absPath,
				relPath:             relPath,
				baseText:            baseText,
				baseExists:          baseExists,
				gitConfirmedTracked: gitConfirmedTracked,
				baseUnavailable:     baseUnavailable,
				baseUnavailableMsg:  baseUnavailableMsg,
				currText:            currText,
				currExists:          currExists,
				currHash:            currHash,
				binary:              binary,
				tooLarge:            tooLarge,
				preExisted:          preExisted,
			})
		}

		a.post(func() {
			if a.workspaceGen != wsGen || st.ResetGen != reviewGen {
				return
			}
			addedNewPending := false
			for _, lf := range loaded {
				canon := a.canonicalReviewPath(lf.absPath)
				key := canonicalReviewKey(canon)
				if st.isStaleFileSeq(key, batchSeq) {
					continue
				}
				existingBefore := st.Session.FileByPath(canon)
				wasPending := existingBefore != nil && (existingBefore.Pending() || existingBefore.ExternalConflict)
				baseText, baseExists := lf.baseText, lf.baseExists
				baseUnavailable, baseUnavailableMsg := lf.baseUnavailable, lf.baseUnavailableMsg
				if baselineMode == "turn" {
					if !openAfter {
						hasText := !lf.binary && (!lf.tooLarge || lf.currText != "")
						if acc, ok := st.AcceptedTurnHashes[key]; ok && acc.matches(lf.currExists, lf.binary, hasText, lf.currText, lf.currHash, true) {
							// File was already accepted and has not changed on disk since acceptance.
							st.markFileApplied(key, batchSeq)
							continue
						}
					}
					if cached, cExists, ok := st.Baselines.Get(canon); ok {
						// Never let a stale false-untracked ("", false) override a Git-tracked file.
						if lf.gitConfirmedTracked && baseUnavailable && baseExists && !cExists && cached == "" {
							st.Baselines.Delete(canon)
						} else {
							baseText, baseExists = cached, cExists
							baseUnavailable, baseUnavailableMsg = false, ""
							// If content already matches the captured/accepted turn baseline,
							// skip re-listing it during auto-sync.
							if !openAfter && !lf.binary && !lf.tooLarge && baseText == lf.currText && baseExists == lf.currExists {
								st.markFileApplied(key, batchSeq)
								continue
							}
						}
					} else if existing := existingBefore; existing != nil && !existing.BaseUnavailable &&
						!(lf.gitConfirmedTracked && baseUnavailable && baseExists && !existing.BaseExists && existing.BaseText == "") {
						baseText, baseExists = existing.BaseText, existing.BaseExists
						baseUnavailable, baseUnavailableMsg = false, ""
						if !openAfter && !lf.binary && !lf.tooLarge && baseText == lf.currText && baseExists == lf.currExists {
							st.markFileApplied(key, batchSeq)
							continue
						}
					} else if !openAfter && len(preTurnCopy) > 0 && lf.preExisted && existingBefore == nil {
						// Pre-existing dirty file not touched by this turn.
						st.markFileApplied(key, batchSeq)
						continue
					}
				}
				rf := st.Session.UpsertFile(canon, lf.relPath, baseText, baseExists, lf.currText, lf.currExists, src, agentName)
				if rf != nil {
					if lane != nil {
						a.stampReviewFileForLane(rf, lane)
					}
					if lf.gitConfirmedTracked {
						if st.GitTrackedPaths == nil {
							st.GitTrackedPaths = make(map[string]bool)
						}
						st.GitTrackedPaths[key] = true
					}
					rf.Binary = lf.binary
					if lf.tooLarge {
						rf.TooLarge = true
					}
					if baseUnavailable {
						rf.BaseUnavailable = true
						rf.BaseUnavailableMsg = baseUnavailableMsg
						rf.Recompute(lf.currText, lf.currExists)
					} else if rf.BaseUnavailable {
						resolveUnavailableReviewBaseline(rf, baseText, baseExists, true, lf.currText, lf.currExists)
					} else if baselineMode == "head" || baselineMode == "index" {
						rf.BaseText = baseText
						rf.BaseExists = baseExists
						rf.BaseUnavailable = false
						rf.BaseUnavailableMsg = ""
						rf.Recompute(lf.currText, lf.currExists)
					}
					if st.SnapshotHashes == nil {
						st.SnapshotHashes = make(map[string]acceptedTurnState)
					}
					if !lf.currExists {
						st.SnapshotHashes[key] = acceptedTurnState{exists: false, isText: true, hash: sha256.Sum256(nil)}
					} else if !lf.binary && (!lf.tooLarge || lf.currText != "") {
						st.SnapshotHashes[key] = newTextSnapshotHash(lf.currText, lf.currHash, true)
					} else {
						st.SnapshotHashes[key] = acceptedTurnState{exists: true, isText: false, hash: lf.currHash, rawHash: lf.currHash, hasRawHash: true}
					}
					st.markFileApplied(key, batchSeq)
					delete(st.Highlights, key)
					if !wasPending && (rf.Pending() || rf.ExternalConflict) {
						addedNewPending = true
					}
				}
			}
			st.Session.PruneClean()
			if openAfter {
				if a.reviewSummary().TotalFiles == 0 {
					a.notify("No pending changes to review")
					return
				}
				a.openAgentReview()
			} else if a.reviewingAgent() {
				a.rebuildReviewRows()
			} else if addedNewPending {
				a.handleADENewPendingReview(lane)
			}
			a.invalidate()
			a.syncDaemonState(false)
		})
	}()
}

func (a *App) reviewCycleBaseline() {
	if !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	switch st.BaselineMode {
	case "turn", "":
		st.BaselineMode = "head"
	case "head":
		st.BaselineMode = "index"
	default:
		st.BaselineMode = "turn"
	}
	for _, s := range a.allReviewStates() {
		if s != nil {
			s.BaselineMode = st.BaselineMode
		}
	}
	a.notify("Review baseline: " + reviewBaselineLabel(st.BaselineMode))
	a.syncGitAgentChangesForTargetAsync(nil, st, a.root, st.Session.Source, st.Session.AgentName, false)
	if a.adeMux != nil {
		for _, l := range a.adeMux.lanes {
			if l != nil && l.Isolation == adeLaneWorktree && l.Review != nil && strings.TrimSpace(l.WorkRoot) != "" {
				a.syncGitAgentChangesForTargetAsync(l, l.Review, l.WorkRoot, l.Review.Session.Source, l.Review.Session.AgentName, false)
			}
		}
	}
	a.invalidate()
}

func reviewBaselineLabel(mode string) string {
	switch mode {
	case "head":
		return "Git HEAD"
	case "index":
		return "Git INDEX"
	default:
		return "Agent Turn"
	}
}

// --- Review View lifecycle & Hunk operations ---

func (a *App) openAgentReview() {
	if a.readOnly {
		a.promptTrustFolder(a.root, true)
		return
	}
	if a.inADEMode() {
		a.adeEnsureStage(adeStageReview)
	}
	st := a.ensureAgentReview()
	a.reviewPruneAllClean()
	if len(st.DisplayFiles) == 0 {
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
	if a.inADEMode() {
		if a.ade.stageTab == adeStageReview {
			a.ade.stageTab = adeStageOverview
		}
		if a.focus == "agentReview" || a.focus == "agentReviewEdit" {
			a.focus = "acpInput"
		}
		a.invalidate()
		return
	}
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
	owner := a.reviewOwnerForFile(rf)
	key := canonicalReviewKey(rf.AbsPath)
	// Always prefer a live open document from a.docs to avoid dual-buffer divergence.
	for _, d := range a.docs {
		if d != nil && sameCanonicalPath(d.Path, rf.AbsPath) {
			owner.Docs[key] = d
			return d, nil
		}
	}
	if cached := owner.Docs[key]; cached != nil && cached.Buffer != nil {
		return cached, nil
	}
	doc, err := editor.OpenWith(a.workspace().FileStore(), rf.AbsPath)
	if err != nil {
		return nil, err
	}
	a.applyDocSettings(doc)
	owner.Docs[key] = doc
	return doc, nil
}

func (a *App) syncReviewDocsWithOpenBuffers() {
	for _, st := range a.allReviewStates() {
		if st == nil || st.Session == nil {
			continue
		}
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
}

func (a *App) pushReviewUndo(rf *review.File, owner *agentReviewState) {
	if rf == nil || a.agentReview == nil {
		return
	}
	if owner == nil {
		owner = a.reviewOwnerForFile(rf)
	}
	a.agentReview.UndoStack = append(a.agentReview.UndoStack, reviewUndoEntry{
		AbsPath:                rf.AbsPath,
		RelPath:                rf.RelPath,
		PrevBaseText:           rf.BaseText,
		PrevBaseExists:         rf.BaseExists,
		PrevBaseUnavailable:    rf.BaseUnavailable,
		PrevBaseUnavailableMsg: rf.BaseUnavailableMsg,
		PrevBinary:             rf.Binary,
		PrevTooLarge:           rf.TooLarge,
		PrevExternalConflict:   rf.ExternalConflict,
		Source:                 rf.Source,
		AgentName:              rf.AgentName,
		LaneID:                 rf.LaneID,
		LaneTitle:              rf.LaneTitle,
		Owner:                  owner,
	})
	if len(a.agentReview.UndoStack) > 64 {
		a.agentReview.UndoStack = a.agentReview.UndoStack[len(a.agentReview.UndoStack)-64:]
	}
}

// recordAcceptedReviewFile advances the turn baseline and records the hash of
// the reviewed snapshot (NEVER re-reading unseen bytes from disk) so turn-end
// Git auto-sync skips the accepted snapshot while surfacing any newer disk edits.
func (a *App) recordAcceptedReviewFile(rf *review.File, wasBinary, wasBaseUnavailable bool) {
	if rf == nil {
		return
	}
	st := a.reviewOwnerForFile(rf)
	if st == nil {
		return
	}
	canon := a.canonicalReviewPath(rf.AbsPath)
	key := canonicalReviewKey(canon)
	st.advanceFileSeq(key)
	if !wasBinary && !wasBaseUnavailable && !rf.TooLarge {
		st.Baselines.Set(canon, rf.BaseText, rf.BaseExists)
	} else {
		st.Baselines.Delete(canon)
	}
	if st.AcceptedTurnHashes == nil {
		st.AcceptedTurnHashes = make(map[string]acceptedTurnState)
	}
	if !rf.CurrExists {
		st.AcceptedTurnHashes[key] = acceptedTurnState{exists: false, isText: true, hash: sha256.Sum256(nil)}
		return
	}
	if !wasBinary && (!rf.TooLarge || rf.CurrText != "") {
		st.AcceptedTurnHashes[key] = acceptedTurnState{
			exists: true,
			isText: true,
			hash:   sha256.Sum256([]byte(rf.CurrText)),
		}
		return
	}
	if snap, ok := st.SnapshotHashes[key]; ok {
		st.AcceptedTurnHashes[key] = snap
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
	rf, owner := a.reviewFileAt(anc.FileIdx)
	if rf == nil || owner == nil {
		return
	}
	a.pushReviewUndo(rf, owner)
	wasBinary := rf.Binary
	wasBaseUnavailable := rf.BaseUnavailable
	if !rf.AcceptHunk(anc.HunkIdx) {
		st.UndoStack = st.UndoStack[:len(st.UndoStack)-1]
		return
	}
	if rf.Pending() {
		owner.Baselines.Set(rf.AbsPath, rf.BaseText, rf.BaseExists)
	} else {
		a.recordAcceptedReviewFile(rf, wasBinary, wasBaseUnavailable)
	}
	delete(owner.Highlights, canonicalReviewKey(rf.AbsPath))
	delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
	a.reviewPruneAllClean()
	a.rebuildReviewRows()
	a.clampReviewSelection()
	a.scrollToSelectedReviewHunk()
	if len(st.DisplayFiles) == 0 {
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
	if len(st.UndoStack) > 0 {
		entry := st.UndoStack[len(st.UndoStack)-1]
		st.UndoStack = st.UndoStack[:len(st.UndoStack)-1]
		owner := entry.Owner
		if owner == nil || owner.Session == nil {
			owner = st
		}
		rf := owner.Session.FileByPath(entry.AbsPath)
		if rf != nil {
			rf.BaseText = entry.PrevBaseText
			rf.BaseExists = entry.PrevBaseExists
			rf.BaseUnavailable = entry.PrevBaseUnavailable
			rf.BaseUnavailableMsg = entry.PrevBaseUnavailableMsg
			rf.Binary = entry.PrevBinary
			rf.TooLarge = entry.PrevTooLarge
			rf.ExternalConflict = entry.PrevExternalConflict
			rf.Recompute(rf.CurrText, rf.CurrExists)
		} else {
			currText := ""
			currExists := false
			key := canonicalReviewKey(entry.AbsPath)
			if entry.PrevBinary {
				if _, _, exists, _, err := a.workspace().FileStore().OpenData(entry.AbsPath); err == nil {
					currExists = exists
				}
			} else if doc := owner.Docs[key]; doc != nil && doc.Buffer != nil {
				currText = doc.Buffer.String()
				currExists = doc.Exists
			} else if _, data, exists, _, err := a.workspace().FileStore().OpenData(entry.AbsPath); err == nil && exists {
				currExists = true
				if bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
					currText, _, _ = editor.DecodeText(data)
				}
			}
			initCurr := currText
			if entry.PrevBaseUnavailable || entry.PrevBinary {
				initCurr = ""
			}
			rf = owner.Session.UpsertFile(entry.AbsPath, entry.RelPath, entry.PrevBaseText, entry.PrevBaseExists, initCurr, currExists, entry.Source, entry.AgentName)
			if rf != nil {
				rf.LaneID = entry.LaneID
				rf.LaneTitle = entry.LaneTitle
				rf.BaseUnavailable = entry.PrevBaseUnavailable
				rf.BaseUnavailableMsg = entry.PrevBaseUnavailableMsg
				rf.Binary = entry.PrevBinary
				rf.TooLarge = entry.PrevTooLarge
				rf.ExternalConflict = entry.PrevExternalConflict
				rf.Recompute(currText, currExists)
			}
		}
		if rf != nil {
			if entry.PrevBaseUnavailable || entry.PrevBinary {
				owner.Baselines.Delete(rf.AbsPath)
			} else {
				owner.Baselines.Set(rf.AbsPath, entry.PrevBaseText, entry.PrevBaseExists)
			}
			key := canonicalReviewKey(rf.AbsPath)
			owner.advanceFileSeq(key)
			delete(owner.AcceptedTurnHashes, key)
			delete(owner.Highlights, key)
			delete(st.Highlights, key)
			a.rebuildReviewRows()
			for i, ref := range st.DisplayFiles {
				if ref.File == rf {
					a.jumpReviewToFile(i)
					break
				}
			}
			a.clampReviewSelection()
			a.notify("Undid accept in " + entry.RelPath)
			a.invalidate()
			a.syncDaemonState(false)
		}
		return
	}
	rf, owner := a.reviewFileAt(st.SelectedFile)
	if rf == nil || owner == nil {
		return
	}
	if rf.UndoAccept() {
		if rf.BaseUnavailable || rf.Binary {
			owner.Baselines.Delete(rf.AbsPath)
		} else {
			owner.Baselines.Set(rf.AbsPath, rf.BaseText, rf.BaseExists)
		}
		key := canonicalReviewKey(rf.AbsPath)
		owner.advanceFileSeq(key)
		delete(owner.AcceptedTurnHashes, key)
		delete(owner.Highlights, key)
		delete(st.Highlights, key)
		a.rebuildReviewRows()
		a.clampReviewSelection()
		a.notify("Undid hunk accept in " + rf.RelPath)
		a.invalidate()
	}
}

func (a *App) closeCleanTabByPath(absPath string) {
	for _, d := range append([]*editor.Document(nil), a.docs...) {
		if d != nil && sameCanonicalPath(d.Path, absPath) && !d.Dirty() {
			a.closeDocument(d)
		}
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
	rf, owner := a.reviewFileAt(anc.FileIdx)
	if rf == nil || owner == nil {
		return
	}
	if rf.Binary {
		a.notify("Binary file cannot be rejected per-hunk; open or handle via Git")
		return
	}
	if rf.BaseUnavailable {
		msg := rf.BaseUnavailableMsg
		if msg == "" {
			msg = "baseline unavailable; use Git to revert"
		}
		a.notify("Cannot safely reject " + rf.RelPath + ": " + msg)
		return
	}
	if rf.ExternalConflict {
		a.notify("Resolve external conflict in " + rf.RelPath + " ([l] Load Disk / [m] Keep Mine) before rejecting")
		return
	}
	key := canonicalReviewKey(rf.AbsPath)
	var existingDoc *editor.Document
	for _, d := range a.docs {
		if d != nil && sameCanonicalPath(d.Path, rf.AbsPath) {
			existingDoc = d
			break
		}
	}
	if existingDoc == nil {
		existingDoc = owner.Docs[key]
	}
	var (
		verifiedDisk       bool
		verifiedDiskExists bool
		verifiedDiskState  editor.DiskState
	)
	if existingDoc == nil || !existingDoc.Dirty() {
		expectedDiskHash := a.expectedRawDiskHashForReview(rf, existingDoc)
		changed, diskExists, diskText, diskState, diskBinary, diskBOM, diskCRLF, verr := a.verifyDiskSnapshotForReject(rf, rf.CurrText, rf.CurrExists, false, false, expectedDiskHash)
		if verr != nil {
			a.showError(verr)
			return
		}
		if changed {
			if diskExists {
				a.refreshReviewFileAfterDiskChange(rf, diskText, diskState, diskBinary, diskBOM, diskCRLF, existingDoc, true)
			} else {
				rf.Recompute("", false)
				delete(owner.Highlights, key)
				delete(st.Highlights, key)
			}
			a.rebuildReviewRows()
			a.clampReviewSelection()
			a.invalidate()
			a.notify(rf.RelPath + " changed on disk since review snapshot; refreshed review")
			return
		}
		verifiedDisk = true
		verifiedDiskExists = diskExists
		verifiedDiskState = diskState
	}
	doc, err := a.reviewDocForFile(rf)
	if err != nil {
		a.showError(err)
		return
	}
	// If disk changed between verification and opening an unopened document,
	// refresh the review and abort rather than applying the stale hunk index.
	if verifiedDisk && !doc.Dirty() && (doc.Exists != verifiedDiskExists || (verifiedDiskExists && doc.DiskState().Hash != verifiedDiskState.Hash)) {
		if existingDoc == nil {
			delete(owner.Docs, key)
		}
		a.refreshReviewFileFromLiveDisk(rf, existingDoc, true)
		a.rebuildReviewRows()
		a.clampReviewSelection()
		a.invalidate()
		a.notify(rf.RelPath + " changed on disk before rejecting; refreshed review")
		return
	}
	// Never apply a previously selected hunk index if the buffer drifted from rf.
	if doc.Buffer.String() != rf.CurrText || doc.Exists != rf.CurrExists {
		rf.Recompute(doc.Buffer.String(), doc.Exists)
		delete(owner.Highlights, key)
		delete(st.Highlights, key)
		a.rebuildReviewRows()
		a.clampReviewSelection()
		a.invalidate()
		a.notify(rf.RelPath + " changed before rejecting; refreshed review")
		return
	}
	edit, ok := rf.RejectHunkEdit(anc.HunkIdx)
	if !ok {
		return
	}
	expectedText := rf.CurrText
	expectedExists := rf.CurrExists
	expectedDiskHash := doc.DiskState().Hash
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
		// doc is already modified in memory; attach to lifecycle immediately so
		// "Keep empty file" (with autoSaveOnReject=false or a failed Save) and
		// dismissing the modal via Esc never leave an orphaned dirty buffer.
		a.attachReviewDocToLifecycle(doc)
		a.choose("Delete agent-created file "+rel+"?", []item{
			{Label: "Delete file", Detail: path, Action: func() {
				changed, diskExists, diskText, diskState, diskBinary, diskBOM, diskCRLF, verr := a.verifyDiskSnapshotForReject(rf, expectedText, expectedExists, true, !wasClean, expectedDiskHash)
				if verr != nil {
					a.showError(verr)
					return
				}
				if changed {
					a.refreshReviewFileAfterDiskChange(rf, diskText, diskState, diskBinary, diskBOM, diskCRLF, doc, wasClean)
					a.rebuildReviewRows()
					a.clampReviewSelection()
					a.invalidate()
					a.syncDaemonState(false)
					a.notify(rel + " changed on disk since review snapshot; kept file and refreshed review")
					return
				}
				if diskExists {
					expectedInfo := fileInfoFromDiskState(diskState)
					if err := a.workspace().Remove(a.ctx, path, expectedInfo); err != nil && !os.IsNotExist(err) {
						if errors.Is(err, workspace.ErrFileReplaced) || errors.Is(err, editor.ErrConflict) {
							a.refreshReviewFileFromLiveDisk(rf, doc, wasClean)
							a.rebuildReviewRows()
							a.clampReviewSelection()
							a.invalidate()
							a.syncDaemonState(false)
							a.notify(rel + " changed on disk before delete; kept file and refreshed review")
							return
						}
						a.showError(err)
						return
					}
				}
				if doc.Buffer != nil && doc.Buffer.String() == "" {
					doc.SyncCleanDiskState("", editor.DiskState{}, false)
				}
				a.closeCleanTabByPath(path)
				owner.Session.RemoveFile(path)
				key := canonicalReviewKey(path)
				delete(owner.Docs, key)
				owner.Baselines.Delete(path)
				delete(owner.AcceptedTurnHashes, key)
				delete(owner.SnapshotHashes, key)
				owner.advanceFileSeq(key)
				a.reviewPruneAllClean()
				a.rebuildReviewRows()
				a.clampReviewSelection()
				a.refreshGit()
				a.scanTree()
				if len(st.DisplayFiles) == 0 {
					a.closeAgentReview()
				}
				a.notify("Deleted " + rel)
				a.syncDaemonState(false)
			}},
			{Label: "Keep empty file", Action: func() {
				if wasClean && a.cfg.AgentReview.EffectiveAutoSaveOnReject() {
					a.recordSelfWrite(doc.Path, nil)
					if err := doc.Save(false); err != nil {
						a.attachReviewDocToLifecycle(doc)
						a.showError(err)
					} else {
						a.recordSelfWriteDoc(doc)
						a.saved(doc)
						a.notify("Kept empty file " + rel + " (saved)")
					}
				} else {
					a.attachReviewDocToLifecycle(doc)
					a.notify("Kept empty file " + rel + " in buffer (unsaved · Ctrl+S to save, Ctrl+Z to undo)")
				}
				a.syncDaemonState(false)
			}},
		})
		rf.Recompute(nextText, true)
		owner.advanceFileSeq(key)
		delete(owner.Highlights, key)
		delete(st.Highlights, key)
		a.rebuildReviewRows()
		a.syncDaemonState(false)
		return
	}

	if wasClean && a.cfg.AgentReview.EffectiveAutoSaveOnReject() {
		a.recordSelfWrite(doc.Path, []byte(nextText))
		if err := doc.Save(false); err != nil {
			if errors.Is(err, editor.ErrConflict) {
				if existingDoc == nil {
					delete(owner.Docs, key)
					a.refreshReviewFileFromLiveDisk(rf, nil, true)
				} else {
					a.refreshReviewFileFromLiveDisk(rf, existingDoc, true)
				}
				a.rebuildReviewRows()
				a.clampReviewSelection()
				a.invalidate()
				a.notify(rf.RelPath + " changed on disk before revert; kept disk file and refreshed review")
				return
			}
			a.attachReviewDocToLifecycle(doc)
			a.notify("Rejected hunk in buffer (unsaved: " + err.Error() + ")")
		} else {
			a.recordSelfWriteDoc(doc)
			a.saved(doc)
			a.notify("Rejected hunk (saved · Ctrl+Z in file or Edit mode undoes)")
		}
	} else {
		a.attachReviewDocToLifecycle(doc)
		a.notify("Rejected hunk in buffer (unsaved · Ctrl+S to save, Ctrl+Z to undo)")
	}
	rf.Recompute(nextText, true)
	owner.advanceFileSeq(key)
	delete(owner.Highlights, key)
	delete(st.Highlights, key)
	a.reviewPruneAllClean()
	a.rebuildReviewRows()
	a.clampReviewSelection()
	a.scrollToSelectedReviewHunk()
	a.refreshGit()
	if len(st.DisplayFiles) == 0 {
		a.closeAgentReview()
	}
	a.syncDaemonState(false)
}

func (a *App) reviewAcceptCurrentFile() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	rf, owner := a.reviewFileAt(st.SelectedFile)
	if rf == nil || owner == nil {
		return
	}
	a.pushReviewUndo(rf, owner)
	wasBinary := rf.Binary
	wasBaseUnavailable := rf.BaseUnavailable
	rf.AcceptAll()
	rf.ExternalConflict = false
	a.recordAcceptedReviewFile(rf, wasBinary, wasBaseUnavailable)
	delete(owner.Highlights, canonicalReviewKey(rf.AbsPath))
	delete(st.Highlights, canonicalReviewKey(rf.AbsPath))
	a.reviewPruneAllClean()
	a.rebuildReviewRows()
	a.clampReviewSelection()
	a.scrollToSelectedReviewHunk()
	if len(st.DisplayFiles) == 0 {
		a.notify("All agent changes accepted")
		a.closeAgentReview()
	} else {
		a.notify("Accepted all hunks in " + rf.RelPath + " · u to undo")
	}
	a.syncDaemonState(false)
}

func (a *App) reviewRejectCurrentFile() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	rf, _ := a.reviewFileAt(st.SelectedFile)
	if rf == nil {
		return
	}
	if rf.BaseUnavailable {
		msg := rf.BaseUnavailableMsg
		if msg == "" {
			msg = "baseline unavailable; use Git to revert"
		}
		a.notify("Cannot safely reject " + rf.RelPath + ": " + msg)
		return
	}
	if rf.ExternalConflict {
		a.notify("Resolve external conflict in " + rf.RelPath + " ([l] Load Disk / [m] Keep Mine) before rejecting")
		return
	}
	expectedText := rf.CurrText
	expectedExists := rf.CurrExists
	expectedRawHash := a.expectedRawDiskHashForReview(rf, nil)
	a.choose("Reject all changes in "+rf.RelPath+"?", []item{
		{Label: "Reject file", Detail: fmt.Sprintf("revert +%d -%d lines", rf.Added, rf.Removed), Action: func() {
			if err := a.doRejectReviewFileExpected(rf, expectedText, expectedExists, expectedRawHash); err != nil {
				a.showError(err)
			}
			a.reviewPruneAllClean()
			a.rebuildReviewRows()
			a.clampReviewSelection()
			a.refreshGit()
			if len(st.DisplayFiles) == 0 {
				a.closeAgentReview()
			}
			a.syncDaemonState(false)
		}},
		{Label: "Cancel"},
	})
}

func (a *App) expectedRawDiskHashForReview(rf *review.File, doc *editor.Document) [32]byte {
	if rf == nil {
		return [32]byte{}
	}
	owner := a.reviewOwnerForFile(rf)
	if doc == nil {
		for _, d := range a.docs {
			if d != nil && sameCanonicalPath(d.Path, rf.AbsPath) {
				doc = d
				break
			}
		}
		if doc == nil && owner != nil {
			doc = owner.Docs[canonicalReviewKey(rf.AbsPath)]
		}
	}
	if doc != nil && doc.DiskState().Hash != ([32]byte{}) {
		return doc.DiskState().Hash
	}
	if owner != nil {
		if snap, ok := owner.SnapshotHashes[canonicalReviewKey(rf.AbsPath)]; ok && snap.hasRawHash {
			return snap.rawHash
		}
	}
	return [32]byte{}
}

func decodeGitText(s string) string {
	s = strings.TrimPrefix(s, "\ufeff")
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func fileInfoFromDiskState(dstate editor.DiskState) *workspace.FileInfo {
	if !dstate.Meta.Present {
		return nil
	}
	mode := os.FileMode(dstate.Meta.Mode)
	return &workspace.FileInfo{
		Size:            dstate.Meta.Size,
		Mode:            mode,
		ModTimeUnixNano: dstate.Meta.ModTimeUnixNano,
		IsDir:           mode.IsDir(),
		IsSymlink:       mode&os.ModeSymlink != 0,
		IsRegular:       mode.IsRegular(),
		Meta:            dstate.Meta,
	}
}

func (a *App) verifyDiskSnapshotForReject(rf *review.File, expectedText string, expectedExists, allowAlreadyDeleted, useDiskHash bool, expectedDiskHash [32]byte) (changed bool, diskExists bool, diskText string, diskState editor.DiskState, diskBinary, diskBOM, diskCRLF bool, err error) {
	_, data, exists, dstate, oerr := a.workspace().FileStore().OpenData(rf.AbsPath)
	if oerr != nil {
		return false, false, "", editor.DiskState{}, false, false, false, fmt.Errorf("verify %s before reject: %w", rf.RelPath, oerr)
	}
	if !exists {
		if allowAlreadyDeleted {
			return false, false, "", editor.DiskState{}, false, false, false, nil
		}
		return expectedExists, false, "", editor.DiskState{}, false, false, false, nil
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return true, true, "", dstate, true, false, false, nil
	}
	decoded, bom, crlf := editor.DecodeText(data)
	if !expectedExists {
		// Snapshot expected the file to be absent (e.g., reviewing a deletion),
		// but a file now exists on disk (even if 0 bytes).
		return true, true, decoded, dstate, false, bom, crlf, nil
	}
	if useDiskHash && expectedDiskHash != ([32]byte{}) {
		if dstate.Hash != expectedDiskHash {
			return true, true, decoded, dstate, false, bom, crlf, nil
		}
		return false, true, decoded, dstate, false, bom, crlf, nil
	}
	if expectedDiskHash != ([32]byte{}) && dstate.Hash != expectedDiskHash {
		return true, true, decoded, dstate, false, bom, crlf, nil
	}
	if decoded != expectedText {
		return true, true, decoded, dstate, false, bom, crlf, nil
	}
	return false, true, decoded, dstate, false, bom, crlf, nil
}

func (a *App) refreshReviewFileFromLiveDisk(rf *review.File, doc *editor.Document, wasClean bool) {
	if rf == nil {
		return
	}
	_, data, exists, curState, err := a.workspace().FileStore().OpenData(rf.AbsPath)
	if err != nil {
		return
	}
	if !exists {
		rf.Recompute("", false)
		owner := a.reviewOwnerForFile(rf)
		key := canonicalReviewKey(rf.AbsPath)
		if owner != nil {
			owner.advanceFileSeq(key)
			delete(owner.Highlights, key)
		}
		if a.agentReview != nil {
			delete(a.agentReview.Highlights, key)
		}
		return
	}
	curBinary := bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data)
	var curText string
	var curBOM, curCRLF bool
	if !curBinary {
		curText, curBOM, curCRLF = editor.DecodeText(data)
	}
	a.refreshReviewFileAfterDiskChange(rf, curText, curState, curBinary, curBOM, curCRLF, doc, wasClean)
}

func (a *App) refreshReviewFileAfterDiskChange(rf *review.File, diskText string, diskState editor.DiskState, diskBinary, diskBOM, diskCRLF bool, doc *editor.Document, wasClean bool) {
	if rf == nil {
		return
	}
	st := a.reviewOwnerForFile(rf)
	if st == nil {
		return
	}
	key := canonicalReviewKey(rf.AbsPath)
	rf.Binary = diskBinary
	if doc != nil && doc.Buffer != nil && !diskBinary {
		if wasClean {
			doc.BOM = diskBOM
			doc.CRLF = diskCRLF
			cur := doc.Buffer.String()
			if cur != diskText {
				a.applyEditsToDoc(doc, []text.Edit{{Start: 0, End: len(cur), Text: diskText}})
			}
			doc.SyncCleanDiskState(diskText, diskState, true)
			delete(a.fileStates, doc)
			rf.ExternalConflict = false
		} else {
			rf.ExternalConflict = true
		}
	} else if doc == nil {
		if cached := st.Docs[key]; cached != nil && !cached.Dirty() {
			inOpen := false
			for _, d := range a.docs {
				if d == cached {
					inOpen = true
					break
				}
			}
			if inOpen && !diskBinary && cached.Buffer != nil {
				cached.BOM = diskBOM
				cached.CRLF = diskCRLF
				cur := cached.Buffer.String()
				if cur != diskText {
					a.applyEditsToDoc(cached, []text.Edit{{Start: 0, End: len(cur), Text: diskText}})
				}
				cached.SyncCleanDiskState(diskText, diskState, true)
				delete(a.fileStates, cached)
			} else if !inOpen {
				delete(st.Docs, key)
			}
		}
	}
	rf.Recompute(diskText, true)
	if st.SnapshotHashes == nil {
		st.SnapshotHashes = make(map[string]acceptedTurnState)
	}
	if diskBinary {
		st.SnapshotHashes[key] = acceptedTurnState{exists: true, isText: false, hash: diskState.Hash, rawHash: diskState.Hash, hasRawHash: diskState.Hash != ([32]byte{})}
	} else {
		st.SnapshotHashes[key] = newTextSnapshotHash(diskText, diskState.Hash, diskState.Hash != ([32]byte{}))
	}
	st.advanceFileSeq(key)
	delete(st.Highlights, key)
	if a.agentReview != nil {
		delete(a.agentReview.Highlights, key)
	}
}

func (a *App) doRejectReviewFile(rf *review.File) error {
	if rf == nil {
		return nil
	}
	return a.doRejectReviewFileExpected(rf, rf.CurrText, rf.CurrExists, a.expectedRawDiskHashForReview(rf, nil))
}

func (a *App) doRejectReviewFileExpected(rf *review.File, expectedText string, expectedExists bool, expectedRawHash [32]byte) error {
	if rf == nil {
		return nil
	}
	if rf.Binary {
		return fmt.Errorf("cannot reject binary file %s; handle via Git", rf.RelPath)
	}
	if rf.BaseUnavailable {
		msg := rf.BaseUnavailableMsg
		if msg == "" {
			msg = "baseline unavailable; use Git to revert"
		}
		return fmt.Errorf("cannot safely reject %s: %s", rf.RelPath, msg)
	}
	if rf.ExternalConflict {
		return fmt.Errorf("resolve external conflict in %s ([l] Load Disk / [m] Keep Mine) before rejecting", rf.RelPath)
	}
	st := a.reviewOwnerForFile(rf)
	key := canonicalReviewKey(rf.AbsPath)
	var existingDoc *editor.Document
	for _, d := range a.docs {
		if d != nil && sameCanonicalPath(d.Path, rf.AbsPath) {
			existingDoc = d
			break
		}
	}
	if existingDoc == nil {
		existingDoc = st.Docs[key]
	}
	if !rf.BaseExists {
		useDiskHash := existingDoc != nil && existingDoc.Dirty()
		expectedDiskHash := expectedRawHash
		if expectedDiskHash == ([32]byte{}) {
			expectedDiskHash = a.expectedRawDiskHashForReview(rf, existingDoc)
		}
		changed, diskExists, diskText, diskState, diskBinary, diskBOM, diskCRLF, verr := a.verifyDiskSnapshotForReject(rf, expectedText, expectedExists, true, useDiskHash, expectedDiskHash)
		if verr != nil {
			return verr
		}
		if changed {
			a.refreshReviewFileAfterDiskChange(rf, diskText, diskState, diskBinary, diskBOM, diskCRLF, existingDoc, existingDoc == nil || !existingDoc.Dirty())
			return fmt.Errorf("%s changed on disk since review snapshot; kept file and refreshed review", rf.RelPath)
		}
		if diskExists {
			expectedInfo := fileInfoFromDiskState(diskState)
			if err := a.workspace().Remove(a.ctx, rf.AbsPath, expectedInfo); err != nil && !os.IsNotExist(err) {
				if errors.Is(err, workspace.ErrFileReplaced) || errors.Is(err, editor.ErrConflict) {
					a.refreshReviewFileFromLiveDisk(rf, existingDoc, existingDoc == nil || !existingDoc.Dirty())
					return fmt.Errorf("%s changed on disk before delete; kept file and refreshed review", rf.RelPath)
				}
				return fmt.Errorf("delete %s: %w", rf.RelPath, err)
			}
		}
		a.closeCleanTabByPath(rf.AbsPath)
		st.Session.RemoveFile(rf.AbsPath)
		delete(st.Docs, key)
		st.Baselines.Delete(rf.AbsPath)
		delete(st.AcceptedTurnHashes, key)
		delete(st.SnapshotHashes, key)
		st.advanceFileSeq(key)
		a.scanTree()
		return nil
	}

	// Verify existing file matches the confirmed review snapshot before reverting.
	useDiskHash := existingDoc != nil && existingDoc.Dirty()
	expectedDiskHash := expectedRawHash
	if useDiskHash {
		if existingDoc.Buffer.String() != expectedText {
			rf.Recompute(existingDoc.Buffer.String(), existingDoc.Exists)
			delete(st.Highlights, key)
			return fmt.Errorf("%s buffer changed since confirmation opened; refreshed review", rf.RelPath)
		}
		if existingDoc.DiskState().Hash != ([32]byte{}) {
			expectedDiskHash = existingDoc.DiskState().Hash
		}
	} else if expectedDiskHash == ([32]byte{}) {
		expectedDiskHash = a.expectedRawDiskHashForReview(rf, existingDoc)
	}
	changed, diskExists, diskText, diskState, diskBinary, diskBOM, diskCRLF, verr := a.verifyDiskSnapshotForReject(rf, expectedText, expectedExists, false, useDiskHash, expectedDiskHash)
	if verr != nil {
		return verr
	}
	if changed {
		if diskExists {
			a.refreshReviewFileAfterDiskChange(rf, diskText, diskState, diskBinary, diskBOM, diskCRLF, existingDoc, existingDoc == nil || !existingDoc.Dirty())
		} else {
			rf.Recompute("", false)
			delete(st.Highlights, key)
		}
		return fmt.Errorf("%s changed on disk since review snapshot; kept file and refreshed review", rf.RelPath)
	}

	doc, err := a.reviewDocForFile(rf)
	if err != nil {
		return err
	}
	wasClean := !doc.Dirty()
	// Ensure doc's loaded existence & disk hash match the exact snapshot we just
	// verified so Save(false) cannot overwrite a concurrent write that landed during open.
	if wasClean && (doc.Exists != diskExists || (diskExists && doc.DiskState().Hash != diskState.Hash)) {
		if existingDoc == nil {
			delete(st.Docs, key)
		}
		a.refreshReviewFileFromLiveDisk(rf, existingDoc, true)
		return fmt.Errorf("%s changed on disk before revert; kept file and refreshed review", rf.RelPath)
	}
	cur := doc.Buffer.String()
	if cur != rf.BaseText {
		a.applyEditsToDoc(doc, []text.Edit{{Start: 0, End: len(cur), Text: rf.BaseText}})
	}
	var saveErr error
	if wasClean && a.cfg.AgentReview.EffectiveAutoSaveOnReject() {
		a.recordSelfWrite(doc.Path, []byte(rf.BaseText))
		if err := doc.Save(false); err != nil {
			if errors.Is(err, editor.ErrConflict) {
				// Concurrent write landed right before Save(false): keep disk intact,
				// restore clean buffer/review entry to live disk, and surface conflict.
				if existingDoc == nil {
					delete(st.Docs, key)
					a.refreshReviewFileFromLiveDisk(rf, nil, true)
				} else {
					a.refreshReviewFileFromLiveDisk(rf, existingDoc, true)
				}
				return fmt.Errorf("%s changed on disk before revert; kept file and refreshed review", rf.RelPath)
			}
			saveErr = fmt.Errorf("save %s: %w", rf.RelPath, err)
			a.attachReviewDocToLifecycle(doc)
		} else {
			a.recordSelfWriteDoc(doc)
			a.saved(doc)
		}
	} else if doc.Dirty() {
		a.attachReviewDocToLifecycle(doc)
	}
	rf.ExternalConflict = false
	rf.Recompute(doc.Buffer.String(), true)
	st.advanceFileSeq(key)
	delete(st.Highlights, key)
	if a.agentReview != nil {
		delete(a.agentReview.Highlights, key)
	}
	return saveErr
}

func (a *App) reviewAcceptAll() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	for _, ref := range a.reviewDisplayFiles() {
		rf := ref.File
		if rf == nil || !reviewFileVisible(st, rf) {
			continue
		}
		wasBinary := rf.Binary
		wasBaseUnavailable := rf.BaseUnavailable
		rf.AcceptAll()
		rf.ExternalConflict = false
		a.recordAcceptedReviewFile(rf, wasBinary, wasBaseUnavailable)
	}
	a.reviewPruneAllClean()
	a.rebuildReviewRows()
	a.clampReviewSelection()
	if len(st.DisplayFiles) == 0 {
		a.notify("Accepted all agent changes")
		a.closeAgentReview()
	} else {
		a.notify("Accepted visible lane changes")
	}
	a.syncDaemonState(false)
}

func (a *App) reviewRejectAll() {
	if a.requireWritable() || !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	type rejectAllTarget struct {
		path            string
		owner           *agentReviewState
		expectedText    string
		expectedExists  bool
		expectedRawHash [32]byte
	}
	files := a.reviewDisplayFiles()
	targets := make([]rejectAllTarget, 0, len(files))
	for _, ref := range files {
		f := ref.File
		if f != nil && reviewFileVisible(st, f) {
			targets = append(targets, rejectAllTarget{
				path:            f.AbsPath,
				owner:           ref.Owner,
				expectedText:    f.CurrText,
				expectedExists:  f.CurrExists,
				expectedRawHash: a.expectedRawDiskHashForReview(f, nil),
			})
		}
	}
	sum := a.reviewSummaryForUI(st)
	a.choose(fmt.Sprintf("Reject all changes across %d file(s)?", sum.PendingFiles), []item{
		{Label: "Reject all changes", Detail: fmt.Sprintf("revert +%d -%d lines", sum.Added, sum.Removed), Action: func() {
			var failures []string
			for _, target := range targets {
				owner := target.owner
				if owner == nil || owner.Session == nil {
					owner = st
				}
				rf := owner.Session.FileByPath(target.path)
				if rf == nil {
					continue
				}
				if err := a.doRejectReviewFileExpected(rf, target.expectedText, target.expectedExists, target.expectedRawHash); err != nil {
					failures = append(failures, err.Error())
				}
			}
			a.reviewPruneAllClean()
			a.rebuildReviewRows()
			a.clampReviewSelection()
			a.refreshGit()
			if len(failures) > 0 {
				a.notify(fmt.Sprintf("Reject All had %d failure(s): %s", len(failures), strings.Join(failures, "; ")))
			} else if len(st.DisplayFiles) == 0 {
				a.notify("Rejected all agent changes")
				a.closeAgentReview()
			} else {
				a.notify(fmt.Sprintf("Rejected confirmed changes · %d file(s) still pending review", len(st.DisplayFiles)))
			}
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
	rf, owner := a.reviewFileAt(st.SelectedFile)
	if rf == nil || owner == nil || !rf.ExternalConflict {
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
		doc.BOM = fresh.BOM
		doc.CRLF = fresh.CRLF
		a.applyEditsToDoc(doc, []text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: diskText}})
		doc.SyncCleanDiskState(diskText, fresh.DiskState(), fresh.Exists)
		delete(a.fileStates, doc)
		rf.ExternalConflict = false
		rf.Recompute(diskText, fresh.Exists)
		key := canonicalReviewKey(rf.AbsPath)
		if owner.SnapshotHashes == nil {
			owner.SnapshotHashes = make(map[string]acceptedTurnState)
		}
		owner.SnapshotHashes[key] = newTextSnapshotHash(diskText, fresh.DiskState().Hash, fresh.DiskState().Hash != ([32]byte{}))
		a.notify("Loaded disk changes into review · your previous buffer is the diff base")
	} else {
		rf.ExternalConflict = false
		rf.Recompute(doc.Buffer.String(), true)
		a.reviewPruneAllClean()
		a.notify("Kept your unsaved editor buffer for " + rf.RelPath)
	}
	key := canonicalReviewKey(rf.AbsPath)
	owner.advanceFileSeq(key)
	delete(owner.Highlights, key)
	delete(st.Highlights, key)
	a.rebuildReviewRows()
	a.clampReviewSelection()
	if len(st.DisplayFiles) == 0 {
		a.closeAgentReview()
	}
	a.invalidate()
	a.syncDaemonState(false)
}

// reviewCompareConflict opens a side-by-side diff comparing the user's unsaved
// buffer (left) against the external agent's on-disk version (right).
func (a *App) reviewCompareConflict() {
	if !a.reviewingAgent() {
		return
	}
	st := a.agentReview
	rf, _ := a.reviewFileAt(st.SelectedFile)
	if rf == nil {
		return
	}
	doc, err := a.reviewDocForFile(rf)
	if err != nil {
		a.showError(err)
		return
	}
	fresh, err := editor.OpenWith(a.workspace().FileStore(), rf.AbsPath)
	if err != nil {
		a.showError(err)
		return
	}
	oldText := doc.Buffer.String()
	newText := fresh.Buffer.String()
	a.closeAgentReview()
	pair := gitservice.Comparison{
		Root:     a.root,
		Path:     rf.RelPath,
		Old:      oldText,
		New:      newText,
		OldLabel: "YOUR UNSAVED BUFFER",
		NewLabel: "DISK (AGENT CHANGE)",
	}
	// Build a lightweight unified patch so newGitComparison renders exact hunks.
	res := review.ComputeDiff(oldText, newText, 3)
	var patch strings.Builder
	for _, h := range res.Hunks {
		fmt.Fprintf(&patch, "@@ -%d,%d +%d,%d @@\n", h.BaseStartLine+1, h.BaseLineCount, h.CurrStartLine+1, h.CurrLineCount)
		for _, r := range h.Rows {
			switch {
			case !r.Removed && !r.Added:
				patch.WriteString(" " + r.OldLine + "\n")
			case r.Removed && r.Added:
				patch.WriteString("-" + r.OldLine + "\n")
				patch.WriteString("+" + r.NewLine + "\n")
			case r.Removed:
				patch.WriteString("-" + r.OldLine + "\n")
			case r.Added:
				patch.WriteString("+" + r.NewLine + "\n")
			}
		}
	}
	pair.Patch = patch.String()
	a.comparison = newGitComparison(pair)
	a.comparison.highlightWithFont(a.base, a.themeSyntax, a.fontDisplay())
	a.focus = "diff"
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
	rf, owner := a.reviewFileAt(st.SelectedFile)
	if rf == nil {
		return
	}
	line := 0
	if st.SelectedHunk >= 0 && st.SelectedHunk < len(st.HunkAnchors) {
		anc := st.HunkAnchors[st.SelectedHunk]
		if anc.FileIdx == st.SelectedFile && anc.HunkIdx < len(rf.Hunks) {
			line = rf.Hunks[anc.HunkIdx].CurrStartLine
		}
	}
	// Preserve Single Source of Truth: if this file already has a managed review
	// Document (holding in-place edits or Reject Undo history) not yet in a.docs,
	// promote that exact *editor.Document into the active editor pane.
	key := canonicalReviewKey(rf.AbsPath)
	var managedDoc *editor.Document
	if owner != nil {
		managedDoc = owner.Docs[key]
	}
	if managedDoc == nil {
		managedDoc = st.Docs[key]
	}
	a.closeAgentReview()
	if managedDoc != nil && managedDoc.Buffer != nil {
		inOpen := false
		for _, d := range a.docs {
			if d == managedDoc {
				inOpen = true
				break
			}
		}
		if !inOpen {
			a.ensureDocInMasterList(managedDoc)
			a.activateDocInPane(a.ensurePaneTree(), managedDoc)
			a.scheduleHighlight(managedDoc)
		} else {
			a.activate(managedDoc)
		}
		if v := a.view(); v != nil && v.Doc == managedDoc {
			target := max(0, min(line, managedDoc.Buffer.LineCount()-1))
			v.Set(managedDoc.Buffer.LineStart(target), false)
			a.reveal()
		}
		a.focus = "editor"
		a.invalidate()
		return
	}
	a.jump(rf.AbsPath, line, 0)
}

func canonicalReviewKey(p string) string {
	return filepath.ToSlash(filepath.Clean(p))
}
