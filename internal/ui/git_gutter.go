package ui

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/text"
)

const (
	gutterDebounce = 80 * time.Millisecond
)

type gitGutterDoc struct {
	root             string
	relPath          string
	head             string
	indexStatus      string
	baseLoaded       bool
	tracked          bool
	loading          bool
	computing        bool
	computingBuffer  *text.Buffer
	computingVersion int
	fetchSeq         uint64
	diffSeq          uint64
	baseLines        []string
	diffBuffer       *text.Buffer
	diffVersion      int
	diff             gitservice.GutterDiff
}

type pendingGitNav struct {
	doc     *editor.Document
	view    *editor.View
	buf     *text.Buffer
	version int
	diffSeq uint64
	dir     int
}

type gitBlameDoc struct {
	root          string
	relPath       string
	head          string
	saveGen       uint64
	bufferVersion int
	loaded        bool
	loading       bool
	unavailable   bool
	fetchSeq      uint64
	lines         []gitservice.BlameLine
}

type explorerGitBadge struct {
	Code     string // "M", "U", "A", "D", "C"
	Priority int
}

type explorerGitStatus struct {
	files map[string]explorerGitBadge
	dirs  map[string]explorerGitBadge
}

type gitUXState struct {
	rawRoot      string
	resolvedRoot string

	gutterDocs map[*editor.Document]*gitGutterDoc
	gutterDue  map[*editor.Document]time.Time
	gutterSeq  uint64
	pendingNav *pendingGitNav

	blameEnabled bool
	blameDocs    map[*editor.Document]*gitBlameDoc
	blameSeq     uint64

	explorerRoot  string
	explorerFiles []gitservice.File
	explorerCache explorerGitStatus
}

func (a *App) ensureGitUX() *gitUXState {
	if a.gitUX == nil {
		a.gitUX = &gitUXState{
			gutterDocs: map[*editor.Document]*gitGutterDoc{},
			gutterDue:  map[*editor.Document]time.Time{},
			blameDocs:  map[*editor.Document]*gitBlameDoc{},
		}
	}
	return a.gitUX
}

func (a *App) resetGitUX() {
	if a.gitUX == nil {
		return
	}
	blameEnabled := a.gitUX.blameEnabled
	a.gitUX = &gitUXState{
		blameEnabled: blameEnabled,
		gutterDocs:   map[*editor.Document]*gitGutterDoc{},
		gutterDue:    map[*editor.Document]time.Time{},
		blameDocs:    map[*editor.Document]*gitBlameDoc{},
	}
}

func (a *App) hasOpenDoc(d *editor.Document) bool {
	for _, open := range a.docs {
		if open == d {
			return true
		}
	}
	return false
}

func (a *App) resolvedGitRoot() string {
	if a.git.Root == "" {
		return ""
	}
	ux := a.ensureGitUX()
	if ux.rawRoot == a.git.Root && ux.resolvedRoot != "" {
		return ux.resolvedRoot
	}
	root := filepath.Clean(filepath.FromSlash(a.git.Root))
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	ux.rawRoot = a.git.Root
	ux.resolvedRoot = root
	return root
}

func (a *App) repoRelPath(docPath string) (string, bool) {
	if docPath == "" || a.git.Root == "" {
		return "", false
	}
	root := a.resolvedGitRoot()
	if root == "" {
		return "", false
	}
	clean := filepath.Clean(docPath)
	rel, err := filepath.Rel(root, clean)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		if real, e := filepath.EvalSymlinks(clean); e == nil && real != clean {
			rel, err = filepath.Rel(root, real)
		}
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", false
		}
	}
	return filepath.ToSlash(rel), true
}

func (a *App) gitFileIndexStatus(relPath string) string {
	for _, f := range a.git.Files {
		if f.Path == relPath {
			return f.Index
		}
	}
	return ""
}

func (a *App) onGitDocumentActivated(d *editor.Document) {
	if a.gitUX != nil && a.gitUX.pendingNav != nil && a.gitUX.pendingNav.doc != d {
		a.gitUX.pendingNav = nil
	}
	if d == nil || d.Path == "" || a.git.Root == "" {
		return
	}
	a.ensureGitGutter(d)
	if a.gitUX != nil && a.gitUX.blameEnabled {
		a.ensureGitBlame(d)
	}
}

func (a *App) onGitDocumentChanged(d *editor.Document) {
	if a.gitUX == nil || d == nil || d.Buffer == nil {
		return
	}
	if a.gitUX.pendingNav != nil && a.gitUX.pendingNav.doc == d {
		a.gitUX.pendingNav = nil
	}
	st := a.gitUX.gutterDocs[d]
	if st == nil || !st.baseLoaded || !st.tracked {
		return
	}
	if d.Buffer.Len() > gitservice.MaxGutterBytes || d.Buffer.LineCount() > gitservice.MaxGutterLines {
		a.clearOversizedGutterDiff(d, st)
		return
	}
	a.gitUX.gutterDue[d] = time.Now().Add(gutterDebounce)
}

func (a *App) onGitDocumentSaved(d *editor.Document) {
	if d == nil || a.git.Root == "" {
		return
	}
	if a.gitUX != nil {
		delete(a.gitUX.blameDocs, d)
	}
	a.ensureGitGutter(d)
	if a.gitUX != nil && a.gitUX.blameEnabled {
		a.ensureGitBlame(d)
	}
}

func (a *App) onGitDocumentClosed(d *editor.Document) {
	if a.gitUX == nil || d == nil {
		return
	}
	delete(a.gitUX.gutterDocs, d)
	delete(a.gitUX.gutterDue, d)
	delete(a.gitUX.blameDocs, d)
	if a.gitUX.pendingNav != nil && a.gitUX.pendingNav.doc == d {
		a.gitUX.pendingNav = nil
	}
}

func (a *App) onGitStatusUpdated(headChanged bool) {
	if a.git.Root == "" {
		a.resetGitUX()
		return
	}
	if headChanged && a.gitUX != nil {
		clear(a.gitUX.blameDocs)
	}
	for _, d := range a.docs {
		if d.Path != "" {
			a.ensureGitGutter(d)
		}
	}
	if a.gitUX != nil && a.gitUX.blameEnabled {
		if v := a.view(); v != nil && v.Doc != nil && v.Doc.Path != "" {
			a.ensureGitBlame(v.Doc)
		}
	}
}

func (a *App) nextGitUXWake(now time.Time) time.Time {
	if a.gitUX == nil || len(a.gitUX.gutterDue) == 0 {
		return zeroTime
	}
	var due time.Time
	for d, t := range a.gitUX.gutterDue {
		st := a.gitUX.gutterDocs[d]
		if st != nil && st.computing {
			continue
		}
		if !t.IsZero() && (due.IsZero() || t.Before(due)) {
			due = t
		}
	}
	return due
}

func (a *App) runScheduledGitUX(now time.Time) {
	if a.gitUX == nil || len(a.gitUX.gutterDue) == 0 {
		return
	}
	for d, due := range a.gitUX.gutterDue {
		if now.Before(due) {
			continue
		}
		st := a.gitUX.gutterDocs[d]
		if st == nil || !st.baseLoaded || !st.tracked {
			delete(a.gitUX.gutterDue, d)
			continue
		}
		if st.computing {
			continue
		}
		delete(a.gitUX.gutterDue, d)
		a.startAsyncGutterDiff(d, st)
	}
}

func (a *App) ensureGitGutter(d *editor.Document) *gitGutterDoc {
	if d == nil || d.Path == "" || a.git.Root == "" {
		if a.gitUX != nil && d != nil {
			delete(a.gitUX.gutterDocs, d)
			delete(a.gitUX.gutterDue, d)
			if a.gitUX.pendingNav != nil && a.gitUX.pendingNav.doc == d {
				a.gitUX.pendingNav = nil
			}
		}
		return nil
	}
	relPath, ok := a.repoRelPath(d.Path)
	if !ok {
		if a.gitUX != nil {
			delete(a.gitUX.gutterDocs, d)
			delete(a.gitUX.gutterDue, d)
			if a.gitUX.pendingNav != nil && a.gitUX.pendingNav.doc == d {
				a.gitUX.pendingNav = nil
			}
		}
		return nil
	}
	ux := a.ensureGitUX()
	idxStatus := a.gitFileIndexStatus(relPath)
	st := ux.gutterDocs[d]

	// Untracked files have no HEAD/Index base; skip spawning git.
	if idxStatus == "?" {
		if st == nil || st.root != a.git.Root || st.relPath != relPath || st.indexStatus != "?" || !st.baseLoaded {
			ux.gutterDocs[d] = &gitGutterDoc{
				root:             a.git.Root,
				relPath:          relPath,
				head:             a.git.Head,
				indexStatus:      "?",
				baseLoaded:       true,
				tracked:          false,
				computingVersion: -1,
				diffVersion:      -1,
			}
			delete(ux.gutterDue, d)
			if ux.pendingNav != nil && ux.pendingNav.doc == d {
				ux.pendingNav = nil
			}
		}
		return ux.gutterDocs[d]
	}

	needsFetch := st == nil || st.root != a.git.Root || st.relPath != relPath || st.head != a.git.Head || st.indexStatus != idxStatus
	if !needsFetch {
		return st
	}

	if st == nil || st.root != a.git.Root || st.relPath != relPath {
		st = &gitGutterDoc{diffVersion: -1, computingVersion: -1}
		ux.gutterDocs[d] = st
	}
	ux.gutterSeq++
	seq := ux.gutterSeq
	st.root = a.git.Root
	st.relPath = relPath
	st.head = a.git.Head
	st.indexStatus = idxStatus
	st.loading = true
	st.fetchSeq = seq

	root := a.git.Root
	ws := a.workspace()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
		defer cancel()
		base, tracked, err := ws.GitReadBaseContent(ctx, root, relPath)
		var baseLines []string
		if err == nil && tracked {
			baseLines = gitservice.SplitGutterLines(base)
		}
		a.postQuiet(func() {
			if a.gitUX == nil || !a.hasOpenDoc(d) {
				return
			}
			cur := a.gitUX.gutterDocs[d]
			if cur == nil || cur.fetchSeq != seq || a.git.Root != root {
				return
			}
			cur.loading = false
			if err != nil {
				return
			}
			cur.baseLoaded = true
			cur.tracked = tracked
			cur.baseLines = baseLines
			cur.diffBuffer = nil
			cur.diffVersion = -1
			if a.gitUX.pendingNav != nil && a.gitUX.pendingNav.doc == d {
				a.gitUX.pendingNav = nil
			}
			if !tracked {
				a.gitUX.gutterSeq++
				cur.diffSeq = a.gitUX.gutterSeq
				cur.computing = false
				cur.computingBuffer = nil
				cur.computingVersion = -1
				delete(a.gitUX.gutterDue, d)
				if len(cur.diff.Lines) > 0 || len(cur.diff.Hunks) > 0 {
					cur.diff = gitservice.GutterDiff{}
					a.invalidate()
				}
				return
			}
			a.recomputeGitGutter(d, cur, true)
			a.invalidate()
		})
	}()
	return st
}

func (a *App) clearOversizedGutterDiff(d *editor.Document, st *gitGutterDoc) {
	ux := a.ensureGitUX()
	ux.gutterSeq++
	st.diffSeq = ux.gutterSeq
	st.computing = false
	st.computingBuffer = nil
	st.computingVersion = -1
	st.diff = gitservice.GutterDiff{}
	st.diffBuffer = d.Buffer
	st.diffVersion = d.Buffer.Version
	delete(ux.gutterDue, d)
	if ux.pendingNav != nil && ux.pendingNav.doc == d {
		ux.pendingNav = nil
	}
}

func (a *App) recomputeGitGutter(d *editor.Document, st *gitGutterDoc, immediate bool) {
	if st == nil || !st.baseLoaded || !st.tracked || d == nil || d.Buffer == nil {
		return
	}
	if st.diffBuffer == d.Buffer && st.diffVersion == d.Buffer.Version {
		return
	}
	if d.Buffer.Len() > gitservice.MaxGutterBytes || d.Buffer.LineCount() > gitservice.MaxGutterLines {
		a.clearOversizedGutterDiff(d, st)
		return
	}
	if immediate {
		a.startAsyncGutterDiff(d, st)
		return
	}
	ux := a.ensureGitUX()
	if _, scheduled := ux.gutterDue[d]; !scheduled && !(st.computing && st.computingBuffer == d.Buffer && st.computingVersion == d.Buffer.Version) {
		ux.gutterDue[d] = time.Now().Add(gutterDebounce)
	}
}

func (a *App) startAsyncGutterDiff(d *editor.Document, st *gitGutterDoc) {
	if st == nil || !st.baseLoaded || !st.tracked || d == nil || d.Buffer == nil {
		return
	}
	if st.diffBuffer == d.Buffer && st.diffVersion == d.Buffer.Version {
		return
	}
	if d.Buffer.Len() > gitservice.MaxGutterBytes || d.Buffer.LineCount() > gitservice.MaxGutterLines {
		a.clearOversizedGutterDiff(d, st)
		return
	}
	ux := a.ensureGitUX()
	delete(ux.gutterDue, d)
	ux.gutterSeq++
	seq := ux.gutterSeq
	buf := d.Buffer
	version := buf.Version
	st.computing = true
	st.computingBuffer = buf
	st.computingVersion = version
	st.diffSeq = seq
	baseLines := st.baseLines
	snapshot := buf.String()
	go func() {
		diff := gitservice.ComputeGutterDiffLines(baseLines, gitservice.SplitGutterLines(snapshot))
		a.postQuiet(func() {
			if a.gitUX == nil || !a.hasOpenDoc(d) {
				return
			}
			cur := a.gitUX.gutterDocs[d]
			if cur == nil || cur.diffSeq != seq || !cur.baseLoaded || !cur.tracked {
				return
			}
			cur.computing = false
			cur.computingBuffer = nil
			cur.computingVersion = -1
			if d.Buffer != buf || d.Buffer.Version != version {
				if a.gitUX.pendingNav != nil && a.gitUX.pendingNav.doc == d && a.gitUX.pendingNav.diffSeq == seq {
					a.gitUX.pendingNav = nil
				}
				if _, scheduled := a.gitUX.gutterDue[d]; !scheduled {
					a.gitUX.gutterDue[d] = time.Now()
				}
				return
			}
			cur.diff = diff
			cur.diffBuffer = buf
			cur.diffVersion = version
			a.invalidate()
			if nav := a.gitUX.pendingNav; nav != nil && nav.doc == d && nav.diffSeq == seq {
				a.gitUX.pendingNav = nil
				if !a.comparing() && nav.buf == d.Buffer && nav.version == d.Buffer.Version {
					if v := a.view(); v != nil && v == nav.view && v.Doc == d {
						a.jumpToGitChange(v, d, cur.diff.Hunks, nav.dir)
					}
				}
			}
		})
	}()
}

func (a *App) editorGitGutter(d *editor.Document) gitservice.GutterDiff {
	st := a.ensureGitGutter(d)
	if st == nil || !st.baseLoaded || !st.tracked {
		return gitservice.GutterDiff{}
	}
	if st.diffBuffer != d.Buffer || st.diffVersion != d.Buffer.Version {
		a.recomputeGitGutter(d, st, false)
	}
	return st.diff
}

func (a *App) gitGutterSymbol(kind gitservice.GutterKind) (string, tcell.Color, bool) {
	switch kind {
	case gitservice.GutterAdded:
		return "▎", a.colors.success, true
	case gitservice.GutterModified:
		return "▎", a.colors.info, true
	case gitservice.GutterDeleted:
		return "▁", a.colors.danger, true
	default:
		return "", tcell.ColorDefault, false
	}
}

func (a *App) drawGitGutterMarker(x, y, row int, lineStyle tcell.Style, diff gitservice.GutterDiff) {
	if glyph, color, ok := a.gitGutterSymbol(diff.LineKind(row)); ok {
		a.put(x, y, 1, glyph, lineStyle.Foreground(color))
	}
}

func (a *App) drawGitGutterContinuation(x, y, row int, lineStyle tcell.Style, diff gitservice.GutterDiff) {
	kind := diff.LineKind(row)
	if kind == gitservice.GutterAdded || kind == gitservice.GutterModified {
		if glyph, color, ok := a.gitGutterSymbol(kind); ok {
			a.put(x, y, 1, glyph, lineStyle.Foreground(color))
		}
	}
}

func findTargetGutterHunk(hunks []gitservice.GutterHunk, row, dir int) (int, bool) {
	if dir >= 0 {
		for i, h := range hunks {
			if h.StartLine > row {
				return i, false
			}
		}
		return 0, true
	}
	for i := len(hunks) - 1; i >= 0; i-- {
		if hunks[i].EndLine < row {
			return i, false
		}
	}
	return len(hunks) - 1, true
}

func gutterHunkLabel(h gitservice.GutterHunk) string {
	switch h.Kind {
	case gitservice.GutterAdded:
		return fmt.Sprintf("+%d", h.Added)
	case gitservice.GutterDeleted:
		return fmt.Sprintf("−%d", h.Removed)
	case gitservice.GutterModified:
		if h.Added > 0 && h.Removed > 0 {
			return fmt.Sprintf("+%d −%d", h.Added, h.Removed)
		}
		return "modified"
	default:
		return "change"
	}
}

func (a *App) jumpToGitChange(v *editor.View, d *editor.Document, hunks []gitservice.GutterHunk, dir int) {
	if len(hunks) == 0 {
		a.notify("No Git changes in this file")
		return
	}
	row, _ := d.Buffer.Position(v.Head())
	idx, wrapped := findTargetGutterHunk(hunks, row, dir)
	hunk := hunks[idx]
	targetRow := max(0, min(hunk.StartLine, d.Buffer.LineCount()-1))
	v.Set(d.Buffer.LineStart(targetRow), false)
	a.focus = "editor"
	a.reveal()
	label := gutterHunkLabel(hunk)
	if wrapped {
		a.notify(fmt.Sprintf("Git change %d/%d (%s · wrapped)", idx+1, len(hunks), label))
	} else {
		a.notify(fmt.Sprintf("Git change %d/%d (%s)", idx+1, len(hunks), label))
	}
}

func (a *App) navigateGitChange(dir int) {
	if a.comparing() {
		a.nextComparisonChange(dir)
		return
	}
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return
	}
	d := v.Doc
	if a.git.Root == "" || d.Path == "" {
		a.notify("No Git repository for current file")
		return
	}
	st := a.ensureGitGutter(d)
	if st == nil {
		a.notify("File is outside the Git repository")
		return
	}
	if !st.baseLoaded {
		a.notify("Loading Git changes…")
		return
	}
	ux := a.ensureGitUX()
	if !st.tracked {
		if ux.pendingNav != nil && ux.pendingNav.doc == d {
			ux.pendingNav = nil
		}
		a.notify("No Git changes in this file")
		return
	}
	if d.Buffer.Len() > gitservice.MaxGutterBytes || d.Buffer.LineCount() > gitservice.MaxGutterLines {
		a.clearOversizedGutterDiff(d, st)
		a.notify("No Git changes in this file")
		return
	}
	if st.diffBuffer == d.Buffer && st.diffVersion == d.Buffer.Version {
		ux.pendingNav = nil
		a.jumpToGitChange(v, d, st.diff.Hunks, dir)
		return
	}
	if !(st.computing && st.computingBuffer == d.Buffer && st.computingVersion == d.Buffer.Version) {
		a.startAsyncGutterDiff(d, st)
	} else {
		delete(ux.gutterDue, d)
	}
	ux.pendingNav = &pendingGitNav{
		doc:     d,
		view:    v,
		buf:     d.Buffer,
		version: d.Buffer.Version,
		diffSeq: st.diffSeq,
		dir:     dir,
	}
	a.notify("Computing Git changes…")
}

func (a *App) toggleGitBlame() {
	ux := a.ensureGitUX()
	ux.blameEnabled = !ux.blameEnabled
	a.invalidate()
	if !ux.blameEnabled {
		a.notify("Inline Git blame: off")
		return
	}
	if a.git.Root == "" {
		a.notify("Inline Git blame: on (no Git repository)")
		return
	}
	a.notify("Inline Git blame: on")
	if v := a.view(); v != nil && v.Doc != nil {
		a.ensureGitBlame(v.Doc)
	}
}

func (a *App) ensureGitBlame(d *editor.Document) *gitBlameDoc {
	if a.gitUX == nil || !a.gitUX.blameEnabled || d == nil || d.Path == "" || a.git.Root == "" {
		return nil
	}
	relPath, ok := a.repoRelPath(d.Path)
	if !ok {
		return nil
	}
	ux := a.gitUX
	saveGen := d.SaveGeneration()
	if a.gitFileIndexStatus(relPath) == "?" {
		st := &gitBlameDoc{
			root:        a.git.Root,
			relPath:     relPath,
			head:        a.git.Head,
			saveGen:     saveGen,
			loaded:      true,
			unavailable: true,
		}
		ux.blameDocs[d] = st
		return st
	}
	if st := ux.blameDocs[d]; st != nil && st.root == a.git.Root && st.relPath == relPath && st.head == a.git.Head && st.saveGen == saveGen {
		return st
	}
	ux.blameSeq++
	seq := ux.blameSeq
	st := &gitBlameDoc{
		root:          a.git.Root,
		relPath:       relPath,
		head:          a.git.Head,
		saveGen:       saveGen,
		bufferVersion: d.Buffer.Version,
		loading:       true,
		fetchSeq:      seq,
	}
	ux.blameDocs[d] = st
	root := a.git.Root
	ws := a.workspace()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		lines, err := ws.GitBlameFile(ctx, root, relPath)
		a.postQuiet(func() {
			if a.gitUX == nil || !a.hasOpenDoc(d) {
				return
			}
			cur := a.gitUX.blameDocs[d]
			if cur == nil || cur.fetchSeq != seq || a.git.Root != root {
				return
			}
			cur.loading = false
			cur.loaded = true
			if err != nil || len(lines) == 0 {
				cur.unavailable = true
				cur.lines = nil
				return
			}
			cur.unavailable = false
			cur.lines = lines
			a.invalidate()
		})
	}()
	return st
}

func (a *App) editorInlineBlameText(d *editor.Document, row int, gutterDiff gitservice.GutterDiff) string {
	if a.gitUX == nil || !a.gitUX.blameEnabled || d == nil {
		return ""
	}
	st := a.ensureGitBlame(d)
	if st == nil || !st.loaded || st.unavailable {
		return ""
	}
	if d.Dirty() && d.Buffer.Version != st.bufferVersion {
		kind := gutterDiff.LineKind(row)
		if kind == gitservice.GutterAdded || kind == gitservice.GutterModified {
			return "Uncommitted changes"
		}
	}
	if row < 0 || row >= len(st.lines) {
		return ""
	}
	return gitservice.FormatBlameVirtualText(st.lines[row], time.Now())
}

func (a *App) drawInlineBlame(textLeft, lineEndX, textRight, y int, lineStyle tcell.Style, blame string) {
	if blame == "" {
		return
	}
	vx := lineEndX + 3
	if vx < textLeft {
		return
	}
	avail := textRight - vx
	if avail < 6 {
		return
	}
	a.put(vx, y, avail, fitLabel(blame, avail), styleInlineBlame(lineStyle.Foreground(a.colors.muted), a.fontDisplay()))
}

func classifyExplorerGitFile(f gitservice.File) (explorerGitBadge, bool) {
	switch {
	case f.Conflicted():
		return explorerGitBadge{Code: "C", Priority: 5}, true
	case f.Worktree == "D" || f.Index == "D":
		return explorerGitBadge{Code: "D", Priority: 4}, true
	case f.Worktree == "M" || f.Index == "M" || f.Worktree == "R" || f.Index == "R" || f.Worktree == "C" || f.Index == "C" || f.Worktree == "T" || f.Index == "T":
		return explorerGitBadge{Code: "M", Priority: 3}, true
	case f.Index == "A":
		return explorerGitBadge{Code: "A", Priority: 2}, true
	case f.Untracked():
		return explorerGitBadge{Code: "U", Priority: 1}, true
	default:
		return explorerGitBadge{}, false
	}
}

func (a *App) explorerGitBadgeColor(code string) tcell.Color {
	switch code {
	case "C", "D":
		return a.colors.danger
	case "M":
		return a.colors.warning
	case "A", "U":
		return a.colors.success
	default:
		return a.colors.muted
	}
}

// explorerGitBadges derives per-file and parent-directory Git status badges
// solely from the existing a.git.Files slice (spawning zero Git processes).
func (a *App) explorerGitBadges() explorerGitStatus {
	if a.git.Root == "" || len(a.git.Files) == 0 {
		return explorerGitStatus{}
	}
	ux := a.ensureGitUX()
	if ux.explorerRoot == a.git.Root && slices.Equal(ux.explorerFiles, a.git.Files) {
		return ux.explorerCache
	}
	root := a.resolvedGitRoot()
	files := make(map[string]explorerGitBadge, len(a.git.Files))
	dirs := make(map[string]explorerGitBadge)
	rootPrefix := root + string(filepath.Separator)
	for _, f := range a.git.Files {
		badge, ok := classifyExplorerGitFile(f)
		if !ok || f.Path == "" {
			continue
		}
		absPath := filepath.Clean(filepath.Join(root, filepath.FromSlash(f.Path)))
		if prev, exists := files[absPath]; !exists || badge.Priority > prev.Priority {
			files[absPath] = badge
		}
		for dir := filepath.Dir(absPath); dir != "" && dir != root; {
			if prev, exists := dirs[dir]; !exists || badge.Priority > prev.Priority {
				dirs[dir] = badge
			}
			if !strings.HasPrefix(dir, rootPrefix) {
				break
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	ux.explorerRoot = a.git.Root
	ux.explorerFiles = append([]gitservice.File(nil), a.git.Files...)
	ux.explorerCache = explorerGitStatus{files: files, dirs: dirs}
	return ux.explorerCache
}

func (a *App) explorerGitBadgeFor(e treeEntry, status explorerGitStatus) (explorerGitBadge, bool) {
	if e.Dir {
		if a.expanded[e.Path] || len(status.dirs) == 0 {
			return explorerGitBadge{}, false
		}
		badge, ok := status.dirs[e.Path]
		return badge, ok
	}
	if len(status.files) == 0 {
		return explorerGitBadge{}, false
	}
	badge, ok := status.files[e.Path]
	return badge, ok
}

func (a *App) drawExplorerGitBadge(x, y, end int, e treeEntry, style tcell.Style, badge explorerGitBadge) (tcell.Style, int) {
	color := a.explorerGitBadgeColor(badge.Code)
	rowStyle := style
	if !e.Dir {
		rowStyle = rowStyle.Foreground(color)
	}
	nameEnd := end
	if end-x >= 4 {
		badgeX := end - 1
		mark := badge.Code
		if e.Dir {
			mark = "•"
		}
		a.put(badgeX, y, 1, mark, style.Foreground(color).Bold(true))
		nameEnd = badgeX - 1
	}
	return rowStyle, nameEnd
}
