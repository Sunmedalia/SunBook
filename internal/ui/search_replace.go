package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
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
	pattern, err := searchPattern(query, opts)
	if err != nil {
		a.notify("Replace: " + err.Error())
		return
	}
	a.replaceSeq++
	seq := a.replaceSeq
	root := a.root
	openSnaps := make(map[string]openReplaceSnapshot, len(a.docs))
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
		}
		openSnaps[d.Path] = snap
	}
	a.notify("Scanning workspace for replacements…")
	go func() {
		plan, err := buildWorkspaceReplacePlan(a.ctx, root, query, replacement, opts, pattern, openSnaps)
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

func computeContentReplacements(source string, pattern *regexp.Regexp, replacement string, opts searchOptions) (string, []text.Edit, []string, int) {
	lines := strings.Split(source, "\n")
	var out strings.Builder
	out.Grow(len(source))
	var edits []text.Edit
	var samples []string
	matches := 0
	lineStart := 0
	for row, line := range lines {
		if row > 0 {
			out.WriteByte('\n')
		}
		found := pattern.FindAllStringSubmatchIndex(line, -1)
		if len(found) == 0 {
			out.WriteString(line)
			lineStart += len(line) + 1
			continue
		}
		pos := 0
		for _, m := range found {
			start, end := m[0], m[1]
			if opts.Word && !searchWholeWord(line, start, end) {
				continue
			}
			rep := replacement
			if opts.Regex {
				rep = string(pattern.ExpandString(nil, replacement, line, m))
			}
			out.WriteString(line[pos:start])
			out.WriteString(rep)
			edits = append(edits, text.Edit{
				Start: lineStart + start,
				End:   lineStart + end,
				Text:  rep,
			})
			if len(samples) < 3 {
				samples = append(samples, fmt.Sprintf("  L%d: %q → %q", row+1, line[start:end], rep))
			}
			matches++
			pos = end
		}
		out.WriteString(line[pos:])
		lineStart += len(line) + 1
	}
	return out.String(), edits, samples, matches
}

func buildWorkspaceReplacePlan(
	ctx context.Context,
	root, query, replacement string,
	opts searchOptions,
	pattern *regexp.Regexp,
	openSnaps map[string]openReplaceSnapshot,
) (workspaceReplacePlan, error) {
	plan := workspaceReplacePlan{
		Query:       query,
		Replacement: replacement,
		Options:     opts,
	}
	var walk func(dir string, inherited []searchIgnore) error
	walk = func(dir string, inherited []searchIgnore) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		rules := readSearchIgnores(dir, inherited)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			filename := filepath.Join(dir, name)
			if searchIgnored(filename, name, entry.IsDir(), rules) {
				continue
			}
			if entry.IsDir() {
				if err := walk(filename, rules); err != nil {
					return err
				}
				continue
			}
			if !entry.Type().IsRegular() {
				continue
			}
			rel, err := filepath.Rel(root, filename)
			if err != nil {
				continue
			}
			relSlash := filepath.ToSlash(rel)
			if !searchPathAllowed(relSlash, opts) {
				continue
			}
			snap, isOpen := openSnaps[filename]
			if isOpen && snap.Dirty {
				updated, edits, samples, count := computeContentReplacements(snap.Content, pattern, replacement, opts)
				if count > 0 {
					plan.Files = append(plan.Files, workspaceReplaceFile{
						Path:       filename,
						Rel:        relSlash,
						Matches:    count,
						NewContent: updated,
						Edits:      edits,
						Samples:    samples,
						Dirty:      true,
						Doc:        snap.Doc,
						DocVersion: snap.Version,
					})
				}
				continue
			}
			info, err := entry.Info()
			if err != nil || info.Size() > workspaceReplaceMaxFileBytes {
				continue
			}
			raw, err := os.ReadFile(filename)
			if err != nil {
				continue
			}
			if bytes.IndexByte(raw[:min(len(raw), 8192)], 0) >= 0 || !utf8.Valid(raw) {
				continue
			}
			hash := sha256.Sum256(raw)
			bom := bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf})
			body := raw
			if bom {
				body = body[3:]
			}
			crlf := bytes.Contains(body, []byte("\r\n"))
			normalized := strings.ReplaceAll(string(body), "\r\n", "\n")
			updated, edits, samples, count := computeContentReplacements(normalized, pattern, replacement, opts)
			if count == 0 {
				continue
			}
			f := workspaceReplaceFile{
				Path:       filename,
				Rel:        relSlash,
				Hash:       hash,
				Mode:       info.Mode().Perm(),
				BOM:        bom,
				CRLF:       crlf,
				Matches:    count,
				NewContent: updated,
				Edits:      edits,
				Samples:    samples,
			}
			if isOpen {
				f.Doc = snap.Doc
				f.DocVersion = snap.Version
			}
			plan.Files = append(plan.Files, f)
		}
		return nil
	}
	if err := walk(root, nil); err != nil {
		return plan, err
	}
	sort.Slice(plan.Files, func(i, j int) bool { return plan.Files[i].Rel < plan.Files[j].Rel })
	return plan, nil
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
		for _, cache := range a.viewCache {
			if v := cache[doc]; v != nil {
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
	if mode == 0 {
		mode = 0644
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".sunbook-replace-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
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
			if err := doc.Save(false); err != nil {
				failed++
				continue
			}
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
		st, err := os.Lstat(f.Path)
		if err != nil || !st.Mode().IsRegular() {
			skippedStale++
			continue
		}
		currentRaw, err := os.ReadFile(f.Path)
		if err != nil {
			failed++
			continue
		}
		if sha256.Sum256(currentRaw) != f.Hash {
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
		if err := writeFileAtomic(f.Path, []byte(out), st.Mode().Perm()); err != nil {
			failed++
			continue
		}
		a.invalidatePickerPreview(f.Path)
		appliedFiles++
		appliedMatches += f.Matches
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
