package ui

import (
	"strings"

	"sunbook/internal/editor"
)

const previewReadOnlyNotice = "Read-only preview · click the file or tab again to edit"

type previewSearchHit struct {
	Path   string
	Line   int
	Column int
	Valid  bool
}

// Tabs are shared between editor groups, so there is one reusable read-only
// preview tab. Opening it in another visible group, dragging it, or clicking
// the already-open preview file/tab again promotes it to an editable tab.
func (a *App) keepDocument(d *editor.Document) {
	if a.preview == d {
		a.clearPreviewState()
	}
}

func (a *App) clearPreviewState() {
	a.preview = nil
	a.previewSourcePath = ""
	a.previewSearch = previewSearchHit{}
}

func (a *App) isPreviewDoc(d *editor.Document) bool {
	return d != nil && a.preview == d
}

func (a *App) isActivePreview() bool {
	v := a.view()
	return v != nil && a.isPreviewDoc(v.Doc)
}

func (a *App) isDocumentReadOnly(d *editor.Document) bool {
	return a.readOnly || a.isPreviewDoc(d)
}

func (a *App) isActiveDocReadOnly() bool {
	return a.readOnly || a.isActivePreview()
}

func (a *App) requireDocumentWritable(d *editor.Document) bool {
	if a.requireWritable() {
		return true
	}
	if a.isPreviewDoc(d) {
		a.notify(previewReadOnlyNotice)
		return true
	}
	return false
}

func (a *App) requireEditorWritable() bool {
	v := a.view()
	if v == nil {
		return a.requireWritable()
	}
	return a.requireDocumentWritable(v.Doc)
}

func previewReadOnlyCommand(id string) bool {
	switch id {
	case "file.save",
		"edit.undo", "edit.redo", "edit.cut", "edit.paste",
		"edit.comment", "edit.indent", "edit.outdent", "edit.moveUp", "edit.moveDown",
		"search.replace",
		"language.complete", "language.codeAction", "language.rename", "language.format",
		"inlineCompletion.trigger", "inlineCompletion.accept", "inlineCompletion.acceptWord",
		"plugins.reviewEdits":
		return true
	}
	return false
}

func (a *App) isPreviewCommandBlocked(id string) bool {
	if !a.isActivePreview() || !previewReadOnlyCommand(id) {
		return false
	}
	return id != "edit.paste" || a.focus == "editor"
}

func (a *App) notifyPreviewPromoted(d *editor.Document) {
	if d == nil {
		return
	}
	if a.readOnly {
		a.notify("Kept " + d.Name() + " open · workspace is Read-Only (click READ-ONLY to trust)")
		return
	}
	a.notify("Editing " + d.Name())
}

func (a *App) promotePreview(d *editor.Document) bool {
	if !a.isPreviewDoc(d) {
		return false
	}
	a.keepDocument(d)
	a.notifyPreviewPromoted(d)
	return true
}

func (a *App) editPreviewDocument() {
	if a.isActivePreview() {
		d := a.view().Doc
		a.promotePreview(d)
		a.focus = "editor"
		return
	}
	if a.readOnly {
		a.requireWritable()
		return
	}
	a.notify("Current tab is already editable")
}

func (a *App) resolveOpenDocPath(path string) string {
	if !a.pathIsAbs(path) {
		path = a.pathJoin(a.root, path)
	}
	path = a.pathClean(path)
	if real, err := a.workspace().EvalSymlinks(a.ctx, path); err == nil {
		path = real
	}
	return path
}

func (a *App) isActivePreviewDocPath(resolved string) bool {
	return !a.comparing() && a.isActivePreview() && a.preview.Path == resolved
}

func (a *App) isActivePreviewDisplayPath(raw string) bool {
	if a.comparing() || !a.isActivePreview() {
		return false
	}
	if a.preview.Path == raw || (a.previewSourcePath != "" && a.previewSourcePath == raw) {
		return true
	}
	return a.pathClean(raw) == a.preview.Path
}

func (a *App) fileHintLabel(path string) string {
	if path == "" {
		return ""
	}
	if a.root != "" {
		if rel, err := a.pathRel(a.root, path); err == nil && rel != "" && rel != "." && rel != ".." {
			slashed := a.pathToSlash(rel)
			if !strings.HasPrefix(slashed, "../") {
				return slashed
			}
		}
	}
	return path
}

func (a *App) isOpenPermanentDisplayPath(raw string) bool {
	clean := a.pathClean(raw)
	for _, d := range a.docs {
		if d == nil || a.isPreviewDoc(d) || d.Path == "" {
			continue
		}
		if d.Path == raw || d.Path == clean {
			return true
		}
	}
	return false
}

// openExplorerFile handles clicking a file in Explorer: the first click opens
// a read-only preview page; clicking that active preview file again promotes
// it into an editable permanent tab.
func (a *App) openExplorerFile(raw string) error {
	resolved := a.resolveOpenDocPath(raw)
	if a.isActivePreviewDocPath(resolved) {
		d := a.preview
		a.promotePreview(d)
		a.activate(d)
		if a.inADEMode() {
			a.adeEnsureStage(adeStageCode)
		}
		return nil
	}
	if err := a.openResolvedFile(resolved, true); err != nil {
		return err
	}
	if a.inADEMode() {
		a.adeEnsureStage(adeStageCode)
	}
	if a.isPreviewDoc(a.view().Doc) && a.preview.Path == resolved {
		a.previewSourcePath = raw
		a.previewSearch = previewSearchHit{}
	}
	return nil
}

// openSearchClick handles clicking a Search result: the first click on a match
// opens or reuses a read-only preview at that match; clicking that same active
// preview match again promotes the page into an editable permanent tab.
func (a *App) openSearchClick(index int) {
	if index < 0 || index >= len(a.search.results) {
		return
	}
	a.search.selected = index
	h := a.search.results[index]
	resolved := a.resolveOpenDocPath(h.Path)
	key := previewSearchHit{Path: resolved, Line: h.Line, Column: h.Column, Valid: true}
	if a.isActivePreviewDocPath(resolved) && a.previewSearch == key {
		a.openSearchResultResolved(resolved, false)
		if a.inADEMode() {
			a.adeEnsureStage(adeStageCode)
		}
		return
	}
	a.openSearchResultResolved(resolved, true)
	if a.inADEMode() {
		a.adeEnsureStage(adeStageCode)
	}
	if a.isPreviewDoc(a.view().Doc) && a.preview.Path == resolved {
		a.previewSourcePath = h.Path
		a.previewSearch = key
	}
}
