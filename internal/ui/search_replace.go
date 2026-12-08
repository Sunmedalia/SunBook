package ui

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

const workspaceReplaceMaxFileBytes = 16 << 20

type openReplaceSnapshot struct {
	Doc     *editor.Document
	Version int
	Dirty   bool
	Content string
}

type workspaceReplaceFile struct {
	Path       string
	Rel        string
	Hash       [32]byte
	Mode       os.FileMode
	BOM        bool
	CRLF       bool
	Matches    int
	NewContent string
	Edits      []text.Edit
	Samples    []string
	Dirty      bool
	Doc        *editor.Document
	DocVersion int
}

type workspaceReplacePlan struct {
	Query       string
	Replacement string
	Options     searchOptions
	Files       []workspaceReplaceFile
}

func formatSearchOptionsSummary(opts searchOptions) string {
	var parts []string
	if opts.Regex {
		parts = append(parts, "regex")
	} else {
		parts = append(parts, "literal")
	}
	if opts.Case {
		parts = append(parts, "case")
	} else {
		parts = append(parts, "smart-case")
	}
	if opts.Word {
		parts = append(parts, "whole-word")
	}
	if strings.TrimSpace(opts.Include) != "" {
		parts = append(parts, "in:"+strings.TrimSpace(opts.Include))
	}
	if strings.TrimSpace(opts.Exclude) != "" {
		parts = append(parts, "ex:"+strings.TrimSpace(opts.Exclude))
	}
	return strings.Join(parts, ", ")
}

func (a *App) workspaceReplace() {
	if a.requireWritable() {
		return
	}
	query := a.searchQuery
	if query != "" {
		a.promptWorkspaceReplace(query)
		return
	}
	initial := ""
	if v := a.view(); v != nil && len(v.Selections) > 0 && !v.Selections[0].Empty() {
		lo, hi := v.Selections[0].Range()
		sel := v.Doc.Buffer.Slice(lo, hi)
		if !strings.ContainsAny(sel, "\r\n") && len(sel) <= 200 {
			initial = sel
		}
	}
	optsLabel := formatSearchOptionsSummary(a.searchOptions)
	m := &modal{
		Title:        "Replace in Workspace: Search",
		Input:        initial,
		Placeholder:  "Search pattern (" + optsLabel + ")",
		Hint:         "Enter next · Ctrl+U clears · Esc cancels",
		InputEnabled: true,
		Compact:      true,
	}
	m.Accept = func(bool) {
		if m.Input == "" {
			m.Hint = "Enter a search query, or Esc to cancel"
			return
		}
		if _, err := searchPattern(m.Input, a.searchOptions); err != nil {
			m.Hint = err.Error()
			return
		}
		a.setSearchQuery(m.Input)
		a.stopWorkspaceSearch()
		a.modal = nil
		a.promptWorkspaceReplace(m.Input)
	}
	a.setModal(m)
}

func (a *App) promptWorkspaceReplace(query string) {
	if query == "" {
		a.notify("Enter a search query first")
		return
	}
	if _, err := searchPattern(query, a.searchOptions); err != nil {
		a.notify("Replace: " + err.Error())
		return
	}
	optsLabel := formatSearchOptionsSummary(a.searchOptions)
	m := &modal{
		Title:        fmt.Sprintf("Replace %q in Workspace", query),
		Placeholder:  "Replacement (" + optsLabel + "; empty deletes)",
		Hint:         "Enter previews matches · Ctrl+U clears · Esc cancels",
		InputEnabled: true,
		Compact:      true,
	}
	m.Accept = func(bool) {
		replacement := m.Input
		a.modal = nil
		a.startWorkspaceReplacePreview(query, replacement, a.searchOptions)
	}
	a.setModal(m)
}

func (a *App) startWorkspaceReplacePreview(query, replacement string, opts searchOptions) {
	if _, err := searchPattern(query, opts); err != nil {
		a.notify("Replace: " + err.Error())
		return
	}
	a.replaceSeq++
	seq := a.replaceSeq
	root := a.root
	ws := a.workspace()
	openSnaps := make(map[string]openReplaceSnapshot, len(a.docs))
	dirtyOpen := make(map[string]string)
	for _, d := range a.docs {
		if d.Path == "" {
			continue
		}
		snap := openReplaceSnapshot{
			Doc:     d,
			Version: d.Buffer.Version,
			Dirty:   d.Dirty(),
		}
		if snap.Dirty {
			snap.Content = d.Buffer.String()
			dirtyOpen[d.Path] = snap.Content
		}
		openSnaps[d.Path] = snap
	}
	a.notify("Scanning workspace for replacements…")
	go func() {
		rawFiles, err := ws.BuildReplacePlan(a.ctx, root, query, replacement, opts, dirtyOpen)
		plan := workspaceReplacePlan{
			Query:       query,
			Replacement: replacement,
			Options:     opts,
		}
		if err == nil {
			plan.Files = make([]workspaceReplaceFile, 0, len(rawFiles))
			for _, rf := range rawFiles {
				f := workspaceReplaceFile{
					Path:       rf.Path,
					Rel:        rf.Rel,
					Hash:       rf.Hash,
					Mode:       os.FileMode(rf.Mode),
					BOM:        rf.BOM,
					CRLF:       rf.CRLF,
					Matches:    rf.Matches,
					NewContent: rf.NewContent,
					Edits:      rf.Edits,
					Samples:    rf.Samples,
					Dirty:      rf.Dirty,
				}
				if snap, ok := openSnaps[rf.Path]; ok {
					f.Doc = snap.Doc
					f.DocVersion = snap.Version
				}
				plan.Files = append(plan.Files, f)
			}
		}
		a.post(func() {
			if seq != a.replaceSeq || root != a.root || a.readOnly {
				return
			}
			if err != nil {
				a.showError(err)
				return
			}
			a.showWorkspaceReplaceConfirm(plan)
		})
	}()
}

func (a *App) showWorkspaceReplaceConfirm(plan workspaceReplacePlan) {
	if a.requireWritable() {
		return
	}
	if len(plan.Files) == 0 {
		a.notify(fmt.Sprintf("No matches for %q in workspace", plan.Query))
		return
	}
	cleanFiles, cleanMatches := 0, 0
	dirtyFiles, dirtyMatches := 0, 0
	for _, f := range plan.Files {
		if f.Dirty {
			dirtyFiles++
			dirtyMatches += f.Matches
		} else {
			cleanFiles++
			cleanMatches += f.Matches
		}
	}
	totalMatches := cleanMatches + dirtyMatches
	body := []string{
		fmt.Sprintf("Find %q → %q (%s)", plan.Query, plan.Replacement, formatSearchOptionsSummary(plan.Options)),
		fmt.Sprintf("Matches: %d in %d file(s)", totalMatches, len(plan.Files)),
	}
	if dirtyFiles > 0 {
		body = append(body, fmt.Sprintf("Unsaved open buffers: %d file(s) (%d match(es)) kept safe by default", dirtyFiles, dirtyMatches))
	}
	for _, f := range plan.Files {
		if f.Dirty {
			body = append(body, fmt.Sprintf("! %s — %d match(es) [dirty open buffer]", f.Rel, f.Matches))
		} else {
			body = append(body, fmt.Sprintf("%s — %d match(es)", f.Rel, f.Matches))
		}
		body = append(body, f.Samples...)
	}

	var items []item
	if dirtyFiles == 0 {
		items = []item{
			{Label: fmt.Sprintf("Apply replacements (%d match(es) in %d file(s))", cleanMatches, cleanFiles), Action: func() {
				a.applyWorkspaceReplace(plan, false)
			}},
			{Label: "Cancel"},
		}
	} else if cleanFiles > 0 {
		items = []item{
			{Label: fmt.Sprintf("Apply to %d clean file(s) (keep %d dirty safe)", cleanFiles, dirtyFiles), Action: func() {
				a.applyWorkspaceReplace(plan, false)
			}},
			{Label: fmt.Sprintf("Apply all (%d dirty updated in-memory only)", dirtyFiles), Action: func() {
				a.applyWorkspaceReplace(plan, true)
			}},
			{Label: "Cancel"},
		}
	} else {
		items = []item{
			{Label: fmt.Sprintf("Keep %d dirty buffer(s) safe (skip)", dirtyFiles), Action: func() {
				a.notify(fmt.Sprintf("Kept %d dirty buffer(s) safe; no files changed", dirtyFiles))
			}},
			{Label: fmt.Sprintf("Update %d dirty buffer(s) in-memory only", dirtyFiles), Action: func() {
				a.applyWorkspaceReplace(plan, true)
			}},
			{Label: "Cancel"},
		}
	}
	a.choose(fmt.Sprintf("Replace %d match(es) in %d file(s)?", totalMatches, len(plan.Files)), items)
	a.modal.Body = body
}

func (a *App) applyDocumentEdits(doc *editor.Document, edits []text.Edit) bool {
	if doc == nil || len(edits) == 0 {
		return false
	}
	edits = append([]text.Edit(nil), edits...)
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	var primary *editor.View
	if v := a.view(); v != nil && v.Doc == doc {
		primary = v
	} else {
		for _, p := range a.editorPanes() {
			if v := p.ViewCache[doc]; v != nil {
				primary = v
				break
			}
		}
	}
	before := []text.Selection{{}}
	if primary != nil {
		before = append([]text.Selection(nil), primary.Selections...)
	}
	after := make([]text.Selection, len(before))
	for i, s := range before {
		after[i] = text.Selection{Anchor: mapOffset(s.Anchor, edits), Head: mapOffset(s.Head, edits)}
	}
	if !doc.Buffer.Apply(edits, before, after) {
		return false
	}
	if primary != nil && primary == a.view() {
		primary.Selections = after
	}
	a.changed(doc)
	return true
}

func writeFileAtomic(path string, content []byte, mode os.FileMode) error {
	return workspace.WriteFileAtomic(path, content, mode)
}

func (a *App) applyWorkspaceReplace(plan workspaceReplacePlan, includeDirtyInMemory bool) {
	if a.requireWritable() {
		return
	}
	appliedFiles := 0
	appliedMatches := 0
	skippedDirty := 0
	skippedStale := 0
	failed := 0

	var closedBatch []workspace.ReplaceWriteFile
	var closedMeta []workspaceReplaceFile

	for _, f := range plan.Files {
		doc := a.openDocByPath(f.Path)
		if doc != nil && doc.Dirty() {
			if !includeDirtyInMemory {
				skippedDirty++
				continue
			}
			if !f.Dirty || doc != f.Doc || doc.Buffer.Version != f.DocVersion {
				skippedStale++
				continue
			}
			if !a.applyDocumentEdits(doc, f.Edits) {
				failed++
				continue
			}
			appliedFiles++
			appliedMatches += f.Matches
			continue
		}
		if doc != nil {
			if f.Dirty || doc != f.Doc || doc.Buffer.Version != f.DocVersion || doc.DiskChanged() {
				skippedStale++
				continue
			}
			if !a.applyDocumentEdits(doc, f.Edits) {
				failed++
				continue
			}
			a.recordSelfWrite(doc.Path, []byte(doc.Buffer.String()))
			if err := doc.Save(false); err != nil {
				failed++
				continue
			}
			a.recordSelfWriteDoc(doc)
			delete(a.fileStates, doc)
			a.invalidatePickerPreview(doc.Path)
			if c := a.opened[doc]; c != nil {
				c.Notify("textDocument/didSave", map[string]any{
					"textDocument": map[string]string{"uri": lsp.URI(doc.Path)},
					"text":         doc.Buffer.String(),
				})
			}
			appliedFiles++
			appliedMatches += f.Matches
			continue
		}
		if f.Dirty {
			skippedStale++
			continue
		}
		out := f.NewContent
		if f.CRLF {
			out = strings.ReplaceAll(out, "\n", "\r\n")
		}
		if f.BOM {
			out = "\ufeff" + out
		}
		closedBatch = append(closedBatch, workspace.ReplaceWriteFile{
			Path:    f.Path,
			Hash:    f.Hash,
			Content: []byte(out),
			Mode:    f.Mode,
		})
		closedMeta = append(closedMeta, f)
	}

	if len(closedBatch) > 0 {
		for _, bf := range closedBatch {
			a.recordSelfWrite(bf.Path, bf.Content)
		}
		outcomes, err := a.workspace().BatchReplaceWrite(a.ctx, closedBatch)
		if err != nil {
			failed += len(closedBatch)
		} else {
			for i, outcome := range outcomes {
				switch outcome.Status {
				case "applied":
					a.invalidatePickerPreview(closedMeta[i].Path)
					appliedFiles++
					appliedMatches += closedMeta[i].Matches
				case "stale":
					skippedStale++
				default:
					failed++
				}
			}
		}
	}

	a.refreshGit()
	if a.searchQuery != "" {
		a.startWorkspaceSearch()
	}
	a.invalidate()

	msg := fmt.Sprintf("Replaced %d match(es) in %d file(s)", appliedMatches, appliedFiles)
	var notes []string
	if skippedDirty > 0 {
		notes = append(notes, fmt.Sprintf("%d dirty buffer(s) kept safe", skippedDirty))
	}
	if skippedStale > 0 {
		notes = append(notes, fmt.Sprintf("%d modified since preview skipped", skippedStale))
	}
	if failed > 0 {
		notes = append(notes, fmt.Sprintf("%d failed", failed))
	}
	if len(notes) > 0 {
		msg += " · " + strings.Join(notes, ", ")
	}
	a.notify(msg)
}
