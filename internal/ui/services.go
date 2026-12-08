package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

// readTree checks cancellation and the limit for every entry, including flat directories.
func readTree(ctx context.Context, root string, expanded map[string]bool, limit int) ([]treeEntry, bool) {
	return readTreeBackend(ctx, workspace.NewLocalBackend(), root, expanded, limit)
}

func readTreeBackend(ctx context.Context, ws workspace.Backend, root string, expanded map[string]bool, limit int) ([]treeEntry, bool) {
	raw, truncated, err := ws.ReadTree(ctx, root, expanded, limit)
	if err != nil {
		return nil, false
	}
	entries := make([]treeEntry, len(raw))
	for i, e := range raw {
		entries[i] = treeEntry{Path: e.Path, Name: e.Name, Depth: e.Depth, Dir: e.Dir}
	}
	return entries, truncated
}
func (a *App) scanTree() {
	a.refreshTreeIndex()
	a.invalidatePickerPreview("")
	a.rescanTreeLayout()
}
func (a *App) rescanTreeLayout() {
	a.syncWatchDirs()
	if a.treeCancel != nil {
		a.treeCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.treeCancel = cancel
	a.treeSeq++
	seq, root := a.treeSeq, a.root
	ws := a.workspace()
	expanded := map[string]bool{}
	for p, v := range a.expanded {
		expanded[p] = v
	}
	go func() {
		defer cancel()
		entries, truncated := readTreeBackend(ctx, ws, root, expanded, 10000)
		if ctx.Err() != nil {
			return
		}
		a.post(func() {
			if seq != a.treeSeq || root != a.root {
				return
			}
			if a.treeRevealPath != "" {
				a.treePath = a.treeRevealPath
			}
			a.treeAll = entries
			a.applyTreeFilter()
			if a.treeRevealPath != "" {
				a.scrollTreeToSelected()
				a.treeRevealPath = ""
			}
			if truncated {
				a.notify("Explorer limited to 10000 entries; use Quick Open to find other files")
			}
		})
	}()
}
func (a *App) toggleTree() {
	if a.treeSelected < 0 || a.treeSelected >= len(a.tree) {
		return
	}
	e := a.tree[a.treeSelected]
	a.selectTree(a.treeSelected)
	if e.Dir {
		a.expanded[e.Path] = !a.expanded[e.Path]
		a.rescanTreeLayout()
	} else {
		a.showError(a.open(e.Path))
	}
}
func (a *App) jump(path string, line, col int) {
	if e := a.openNavigate(path); e != nil {
		a.showError(e)
		return
	}
	b := a.view().Doc.Buffer
	line = max(0, min(line, b.LineCount()-1))
	a.view().Set(b.LineStart(line)+min(col, len(b.Line(line))), false)
	a.reveal()
}

func (a *App) scheduleHighlight(d *editor.Document) {
	version := d.Buffer.Version
	if a.highlightPending[d] == version {
		return
	}
	a.highlightPending[d] = version
	a.highlightDue[d] = time.Now().Add(120 * time.Millisecond)
}
func (a *App) flushHighlights() {
	for d, due := range a.highlightDue {
		if time.Now().Before(due) || a.highlightRunning[d] {
			continue
		}
		delete(a.highlightDue, d)
		a.runHighlight(d)
	}
}
func (a *App) runHighlight(d *editor.Document) {
	if d == nil || d.Buffer == nil || a.highlightRunning[d] {
		return
	}
	buf := d.Buffer
	version := buf.Version
	path := d.Path
	bg := a.base
	syntaxName, themeSeq := a.themeSyntax, a.themeSeq
	font := a.fontDisplay()
	if syntax.Supported(path) {
		if buf.Len() > syntax.MaxFileBytes {
			delete(a.highlight, d)
			return
		}
		if a.syntaxDocs == nil {
			a.syntaxDocs = map[*editor.Document]*docSyntaxState{}
		}
		st := a.syntaxDocs[d]
		if st == nil {
			st = &docSyntaxState{path: path, buffer: buf, needsFull: true}
			a.syntaxDocs[d] = st
		}
		edits := st.pendingEdits
		st.pendingEdits = nil
		st.rangePending = false
		queryOnly := st.doc != nil &&
			!st.needsFull &&
			len(edits) == 0 &&
			st.path == path &&
			st.buffer == buf &&
			st.docBuffer == buf &&
			st.docVersion == version
		full := !queryOnly && (st.needsFull || st.doc == nil || st.path != path || st.buffer != buf || st.docBuffer != buf)
		st.needsFull = false
		st.path = path
		st.buffer = buf
		ranges := a.highlightViewportRanges(d)
		// Transfer exclusive tree ownership to the worker while highlightRunning[d] is true.
		treeDoc := st.doc
		st.doc = nil
		a.highlightRunning[d] = true
		var s string
		if !queryOnly {
			s = buf.String()
		}
		go func() {
			var doc *syntax.Document
			var folds []syntax.FoldRange
			var symbols []syntax.CompletionSymbol
			if queryOnly {
				doc = treeDoc
			} else if full || treeDoc == nil {
				if treeDoc != nil {
					treeDoc.Close()
				}
				doc = syntax.Open(path, []byte(s))
			} else {
				if !treeDoc.Update(edits, []byte(s)) {
					treeDoc.Close()
					doc = syntax.Open(path, []byte(s))
				} else {
					doc = treeDoc
				}
			}
			var rawSpans []syntax.Span
			if doc != nil {
				for _, r := range ranges {
					rawSpans = append(rawSpans, doc.HighlightRange(r.Start, r.End)...)
				}
				if !queryOnly {
					folds = doc.FoldRanges()
					symbols = doc.CompletionSymbols()
				}
			}
			spans := styleSyntaxSpansWithFont(rawSpans, bg, syntaxName, font)
			a.post(func() {
				delete(a.highlightRunning, d)
				if st.closed || a.syntaxDocs[d] != st {
					if doc != nil {
						doc.Close()
					}
					return
				}
				st.doc = doc
				st.rangePending = false
				if !queryOnly {
					st.docVersion = version
					st.docBuffer = buf
					st.folds = folds
					st.symbols = symbols
					st.parseCount++
				}
				if themeSeq != a.themeSeq {
					return
				}
				if !a.isDocumentOpen(d) {
					return
				}
				if d.Buffer != buf || d.Buffer.Version != version || d.Path != path {
					a.highlightDue[d] = time.Now()
					return
				}
				rangeStart, rangeEnd := byteRangesBounds(ranges)
				a.highlight[d] = highlights{
					Version: version,
					Spans:   spans,
					Start:   rangeStart,
					End:     rangeEnd,
					Ranges:  ranges,
				}
				if len(ranges) > 0 {
					st.queryCount++
				}
				st.lastQueryVersion = version
				st.lastQueryBuffer = buf
				st.lastQueryPath = path
				st.lastQueryThemeSeq = themeSeq
				st.lastQueryRanges = ranges
				if doc != nil && a.highlightViewportNeedsRequery(d) && !a.highlightQueryMatchesLast(d, st) {
					a.highlightDue[d] = time.Now()
				}
			})
		}()
		return
	}
	if buf.Len() > 2*1024*1024 {
		delete(a.highlight, d)
		return
	}
	a.highlightRunning[d] = true
	s := buf.String()
	go func() {
		spans := syntaxSpansWithFont(path, s, bg, syntaxName, font)
		a.post(func() {
			delete(a.highlightRunning, d)
			if themeSeq != a.themeSeq {
				return
			}
			if !a.isDocumentOpen(d) {
				return
			}
			if d.Buffer != buf || d.Buffer.Version != version || d.Path != path {
				return
			}
			var fullRanges []syntax.ByteRange
			if len(s) > 0 {
				fullRanges = []syntax.ByteRange{{Start: 0, End: len(s)}}
			}
			a.highlight[d] = highlights{
				Version: version,
				Spans:   spans,
				Start:   0,
				End:     len(s),
				Ranges:  fullRanges,
			}
		})
	}()
}
func (a *App) startLanguage(d *editor.Document) {
	if a.readOnly {
		return
	}
	if d == nil || d.Path == "" {
		return
	}
	rl, ok := a.resolveLanguage(d.Path)
	if !ok {
		return
	}
	key, lang := rl.ServerKey, rl.LanguageID
	a.ensureLSPStateMaps()
	if rl.ResolveErr != nil {
		a.serverErrors[key] = rl.ResolveErr.Error()
		return
	}
	if c := a.clients[key]; c != nil {
		if a.opened[d] != c {
			c.OpenBuffer(d.Path, lang, d.Buffer)
			a.opened[d] = c
			a.scheduleInlayHints(d, -1, -1, true, true)
			if v := a.view(); v != nil && v.Doc == d {
				a.scheduleDocHighlight()
			}
			a.syncCompletionForLSPClient(d, c)
		}
		return
	}
	if a.starting[key] || a.serverErrors[key] != "" {
		return
	}
	ws := a.workspace()
	if rl.IsPluginRelativeCmd && ws.Target().IsRemote {
		a.clientConfigs[key] = rl.ConfigDigest
		a.serverErrors[key] = "Plugin-bundled relative LSP command is not supported on Remote-SSH; configure a remote binary path in Plugin Settings"
		a.notify("LSP: " + a.serverErrors[key])
		return
	}
	server := rl.Server
	if server.Disabled {
		a.clientConfigs[key] = rl.ConfigDigest
		a.serverErrors[key] = "Disabled in configuration"
		return
	}
	if server.Command == "" {
		a.clientConfigs[key] = rl.ConfigDigest
		a.serverErrors[key] = "No language server configured"
		return
	}
	if key == "python" && a.cfg.PythonPath != "" {
		settings := map[string]any{}
		for k, v := range server.Settings {
			settings[k] = v
		}
		python := map[string]any{}
		if old, ok := settings["python"].(map[string]any); ok {
			for k, v := range old {
				python[k] = v
			}
		}
		python["pythonPath"] = a.cfg.PythonPath
		settings["python"] = python
		server.Settings = settings
	}
	startCtx, startCancel := context.WithCancel(a.ctx)
	startDone := make(chan struct{})
	prevDone := a.stopping[key]
	a.starting[key] = true
	a.clientConfigs[key] = rl.ConfigDigest
	a.startCancels[key] = startCancel
	a.startDones[key] = startDone
	root := a.root
	seq := a.languageSeq
	keySeq := a.languageKeySeq[key]
	execOpts := a.currentToolExecOptions()
	go func() {
		defer func() {
			if prevDone != nil {
				select {
				case <-prevDone:
				case <-a.ctx.Done():
				}
			}
			close(startDone)
		}()
		if prevDone != nil {
			select {
			case <-prevDone:
			case <-startCtx.Done():
				return
			}
		}
		client, err := ws.StartLSPWithOptions(startCtx, root, server, execOpts, func(diag lsp.Diagnostics) {
			a.post(func() {
				if a.root != root || a.languageSeq != seq || a.languageKeySeq[key] != keySeq {
					return
				}
				for _, d := range a.docs {
					if a.lspURI(d.Path) == diag.URI && (diag.Version == nil || *diag.Version == d.Buffer.Version) {
						a.diagnostics[diag.URI] = diag
						a.reconcileProblemsCopySelection()
						a.cachedDiagnostics(d)
						break
					}
				}
			})
		}, func(msg string) {
			a.post(func() {
				if a.root == root && a.languageSeq == seq && a.languageKeySeq[key] == keySeq {
					a.notify(msg)
				}
			})
		})
		if startCtx.Err() != nil {
			if client != nil {
				client.Close()
			}
			return
		}
		if err != nil {
			startCancel()
		}
		accepted := make(chan bool, 1)
		a.post(func() {
			if a.root != root || a.languageSeq != seq || a.languageKeySeq[key] != keySeq {
				accepted <- false
				return
			}
			a.starting[key] = false
			delete(a.startDones, key)
			if a.stopping[key] == prevDone {
				delete(a.stopping, key)
			}
			if err != nil {
				delete(a.startCancels, key)
				a.serverErrors[key] = err.Error()
				if errors.Is(err, toolpath.ErrNotFound) {
					a.serverMissing[key] = true
					a.notify(fmt.Sprintf("LSP: %s (%s) not found · F1 → Tools: Manage Language Servers & Tools · editing remains available", key, server.Command))
				} else {
					delete(a.serverMissing, key)
					a.notify("LSP: " + err.Error() + " · editing remains available")
				}
				accepted <- true
				return
			}
			delete(a.serverMissing, key)
			a.clients[key] = client
			delete(a.clientStderrs, key)
			client.SetInlayRefreshHandler(func() {
				a.postQuiet(func() {
					if a.languageSeq != seq || a.languageKeySeq[key] != keySeq || a.clients[key] != client {
						return
					}
					a.refreshAllInlayHints()
				})
			})
			client.SetProgressEventHandler(func(ev lsp.ProgressEvent) {
				a.postQuiet(func() {
					if a.languageSeq != seq || a.languageKeySeq[key] != keySeq || a.clients[key] != client {
						return
					}
					a.handleLSPProgress(key, ev)
				})
			})
			client.SetCapabilityChangeHandler(func() {
				a.postQuiet(func() {
					if a.languageSeq != seq || a.languageKeySeq[key] != keySeq || a.clients[key] != client {
						return
					}
					for doc, openedClient := range a.opened {
						if openedClient == client {
							a.syncCompletionForLSPClient(doc, client)
						}
					}
				})
			})
			accepted <- true
			go func() {
				select {
				case <-client.Done():
					stderrTail := client.RecentStderr()
					a.post(func() {
						if a.languageSeq != seq || a.languageKeySeq[key] != keySeq || a.clients[key] != client {
							return
						}
						delete(a.clients, key)
						delete(a.startCancels, key)
						startCancel()
						if stderrTail != "" {
							a.clientStderrs[key] = stderrTail
						}
						a.serverErrors[key] = "Language server exited; use Restart Language Servers"
						a.clearLSPProgressForServer(key)
						a.clearDocHighlightsForClient(client)
						for doc, c := range a.opened {
							if c == client {
								delete(a.opened, doc)
								delete(a.diagnostics, a.lspURI(doc.Path))
								delete(a.diagnosticCache, doc)
								a.clearInlayHints(doc)
								a.onDocHighlightDocumentClosed(doc)
								a.cancelCompletionAcceptForDoc(doc)
								if a.completionReq != nil && a.completionReq.Doc == doc {
									a.cancelCompletion()
								}
								if a.completion != nil && a.completion.Doc == doc && a.completion.FromLSP {
									a.dismissCompletion()
								}
							}
						}
						a.notify(a.serverErrors[key])
					})
				case <-a.ctx.Done():
				}
			}()
			delete(a.serverErrors, key)
			for _, doc := range a.docs {
				if docRL, ok := a.resolveLanguage(doc.Path); ok && docRL.ServerKey == key {
					a.startLanguage(doc)
				}
			}
		})
		select {
		case ok := <-accepted:
			if !ok {
				startCancel()
				if client != nil {
					client.Close()
				}
			}
		case <-startCtx.Done():
			if client != nil {
				client.Close()
			}
		}
	}()
}
func (a *App) request(method, capability string, extra map[string]any, done func(*editor.Document, json.RawMessage)) {
	d := a.view().Doc
	c := a.opened[d]
	if c == nil {
		a.notify("Language server unavailable. Run sunbook --doctor or Restart Language Servers.")
		return
	}
	if !c.Supports(capability) {
		a.notify("Language server does not support " + method)
		return
	}
	params := map[string]any{"textDocument": map[string]any{"uri": a.lspURI(d.Path)}, "position": lsp.At(d.Buffer, a.view().Head())}
	for k, v := range extra {
		params[k] = v
	}
	version := d.Buffer.Version
	c.Request(a.ctx, method, params, func(raw json.RawMessage, err error) {
		a.post(func() {
			if err != nil {
				a.showError(err)
				return
			}
			if a.view().Doc != d || d.Buffer.Version != version {
				a.notify("Document changed; request result ignored")
				return
			}
			done(d, raw)
		})
	})
}
func (a *App) definition(references bool) {
	if references {
		a.navigateLocations("textDocument/references", "referencesProvider", "Locations", map[string]any{
			"context": map[string]bool{"includeDeclaration": true},
		})
		return
	}
	a.navigateLocations("textDocument/definition", "definitionProvider", "Locations", nil)
}

func (a *App) implementation() {
	a.navigateLocations("textDocument/implementation", "implementationProvider", "Implementations", nil)
}

func (a *App) typeDefinition() {
	a.navigateLocations("textDocument/typeDefinition", "typeDefinitionProvider", "Type Definitions", nil)
}

func (a *App) navigateLocations(method, capability, title string, extra map[string]any) {
	if extra == nil {
		extra = map[string]any{}
	}
	a.request(method, capability, extra, func(_ *editor.Document, raw json.RawMessage) {
		locs, e := lsp.ParseLocations(raw)
		if e != nil {
			a.showError(e)
			return
		}
		if len(locs) == 0 {
			a.notify("No locations found")
			return
		}
		open := func(l lsp.Location) {
			p := a.lspPath(l.URI)
			if p == "" {
				a.notify("Only local file locations are supported")
				return
			}
			origin, hasOrigin := a.currentJumpLocation()
			if e := a.openNavigate(p); e != nil {
				a.showError(e)
				return
			}
			a.view().Set(lsp.Offset(a.view().Doc.Buffer, l.Range.Start), false)
			a.reveal()
			a.recordJumpFrom(origin, hasOrigin)
			a.scheduleDocHighlight()
		}
		if len(locs) == 1 {
			open(locs[0])
			return
		}
		if title == "" {
			title = "Locations"
		}
		var items []item
		for _, loc := range locs {
			loc := loc
			p := a.lspPath(loc.URI)
			rel, _ := a.pathRel(a.root, p)
			items = append(items, item{
				Label:  fmt.Sprintf("%s:%d:%d", rel, loc.Range.Start.Line+1, loc.Range.Start.Character+1),
				Path:   p,
				Line:   loc.Range.Start.Line + 1,
				Action: func() { open(loc) },
			})
		}
		a.setModal(&modal{
			Title:   title,
			Items:   items,
			Preview: newPickerPreview(),
			Hint:    "↑/↓ choose · Enter accepts · Esc cancels",
		})
	})
}
func (a *App) format() {
	if a.requireEditorWritable() {
		return
	}
	d := a.view().Doc
	rl, _ := a.resolveLanguage(d.Path)
	if rl.ServerKey == "python" {
		s := d.Buffer.String()
		version := d.Buffer.Version
		path := d.Path
		root := a.root
		ws := a.workspace()
		execOpts := a.currentToolExecOptions()
		a.notify("Formatting…")
		go func() {
			ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
			defer cancel()
			out, e := ws.FormatRuffWithOptions(ctx, root, path, s, execOpts)
			a.post(func() {
				if e != nil {
					a.notify(e.Error())
					return
				}
				if a.view().Doc != d || d.Buffer.Version != version {
					a.notify("Document changed; formatting ignored")
					return
				}
				if out != s {
					if a.requireDocumentWritable(d) {
						return
					}
					a.apply([]text.Edit{{Start: 0, End: d.Buffer.Len(), Text: out}})
				}
			})
		}()
		return
	}
	a.request("textDocument/formatting", "documentFormattingProvider", map[string]any{"options": map[string]any{"tabSize": a.docIndentSize(d), "insertSpaces": a.docInsertSpaces(d)}}, func(d *editor.Document, raw json.RawMessage) {
		var edits []lsp.TextEdit
		if e := json.Unmarshal(raw, &edits); e != nil {
			a.showError(e)
			return
		}
		changes, e := lsp.Edits(d.Buffer, edits)
		if e != nil {
			a.showError(e)
			return
		}
		sort.Slice(changes, func(i, j int) bool { return changes[i].Start < changes[j].Start })
		if len(changes) > 0 {
			if a.requireDocumentWritable(d) {
				return
			}
			if !a.apply(changes) {
				a.notify("Formatting returned overlapping edits")
			}
		}
	})
}
func (a *App) renameSymbol() {
	if a.requireEditorWritable() {
		return
	}
	a.prompt("Rename Symbol", "", func(name string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		a.request("textDocument/rename", "renameProvider", map[string]any{"newName": name}, func(_ *editor.Document, raw json.RawMessage) {
			var ws lsp.WorkspaceEdit
			if e := json.Unmarshal(raw, &ws); e != nil {
				a.showError(e)
				return
			}
			a.previewWorkspaceEdit(ws)
		})
	})
}

func (a *App) codeActions() {
	if a.requireEditorWritable() {
		return
	}
	d := a.view().Doc
	c := a.opened[d]
	if c == nil {
		a.notify("Language server unavailable. Run sunbook --doctor or Restart Language Servers.")
		return
	}
	if !c.Supports("codeActionProvider") {
		a.notify("Language server does not support textDocument/codeAction")
		return
	}
	lo, hi := a.view().Selections[0].Range()
	rng := lsp.Range{Start: lsp.At(d.Buffer, lo), End: lsp.At(d.Buffer, hi)}
	uri := a.lspURI(d.Path)
	diags := make([]lsp.Diagnostic, 0)
	for _, diag := range a.diagnostics[uri].Diagnostics {
		dLo := lsp.Offset(d.Buffer, diag.Range.Start)
		dHi := lsp.Offset(d.Buffer, diag.Range.End)
		if dHi >= lo && dLo <= hi {
			diags = append(diags, diag)
		}
	}
	params := map[string]any{
		"textDocument": map[string]string{"uri": uri},
		"range":        rng,
		"context":      map[string]any{"diagnostics": diags},
	}
	version := d.Buffer.Version
	c.Request(a.ctx, "textDocument/codeAction", params, func(raw json.RawMessage, err error) {
		a.post(func() {
			if err != nil {
				a.showError(err)
				return
			}
			if a.view().Doc != d || d.Buffer.Version != version {
				a.notify("Document changed; code actions ignored")
				return
			}
			actions, err := lsp.ParseCodeActions(raw)
			if err != nil {
				a.showError(err)
				return
			}
			if len(actions) == 0 {
				a.notify("No code actions available")
				return
			}
			sort.SliceStable(actions, func(i, j int) bool { return actions[i].IsPreferred && !actions[j].IsPreferred })
			items := make([]item, 0, len(actions))
			for _, act := range actions {
				act := act
				detail := act.Kind
				if act.IsPreferred {
					if detail != "" {
						detail += " · preferred"
					} else {
						detail = "preferred"
					}
				}
				items = append(items, item{
					Label:  act.Title,
					Detail: detail,
					Action: func() { a.runCodeAction(d, c, version, act) },
				})
			}
			a.setModal(&modal{
				Title:        "Code Actions",
				InputEnabled: true,
				Filter:       true,
				Compact:      true,
				AutoHeight:   true,
				Items:        items,
				Hint:         "Type to filter · Enter applies · Esc cancels",
			})
		})
	})
}

func (a *App) runCodeAction(d *editor.Document, c *lsp.Client, version int, act lsp.CodeAction) {
	if a.requireDocumentWritable(d) {
		return
	}
	if a.view().Doc != d || d.Buffer.Version != version {
		a.notify("Document changed; code action cancelled")
		return
	}
	if act.Edit != nil {
		a.applyCodeActionEdit(d, act.Title, *act.Edit)
		return
	}
	if len(act.Data) > 0 && c.SupportsCodeActionResolve() {
		c.Request(a.ctx, "codeAction/resolve", act, func(raw json.RawMessage, err error) {
			a.post(func() {
				if err != nil {
					a.showError(err)
					return
				}
				if a.view().Doc != d || d.Buffer.Version != version {
					a.notify("Document changed; code action cancelled")
					return
				}
				var resolved lsp.CodeAction
				if err := json.Unmarshal(raw, &resolved); err != nil {
					a.showError(err)
					return
				}
				if resolved.Edit == nil {
					a.notify("Code action returned no editable changes")
					return
				}
				a.applyCodeActionEdit(d, act.Title, *resolved.Edit)
			})
		})
		return
	}
	a.notify("Server command code actions without explicit edits are not supported")
}

func (a *App) applyCodeActionEdit(d *editor.Document, title string, ws lsp.WorkspaceEdit) {
	uri := a.lspURI(d.Path)
	singleFile := true
	var docEdits []lsp.TextEdit
	for target, edits := range ws.Changes {
		if target != uri {
			singleFile = false
			break
		}
		docEdits = append(docEdits, edits...)
	}
	for _, dc := range ws.DocumentChanges {
		if dc.Kind != "" || dc.TextDocument.URI != uri {
			singleFile = false
			break
		}
		if dc.TextDocument.Version != nil && *dc.TextDocument.Version != d.Buffer.Version {
			a.notify("Code action edit is stale")
			return
		}
		docEdits = append(docEdits, dc.Edits...)
	}
	if singleFile && len(docEdits) > 0 {
		edits, err := lsp.Edits(d.Buffer, docEdits)
		if err != nil {
			a.showError(err)
			return
		}
		sort.Slice(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
		for i := 1; i < len(edits); i++ {
			if edits[i-1].End > edits[i].Start || edits[i-1].Start == edits[i].Start {
				a.notify("Code action contains overlapping edits")
				return
			}
		}
		if a.requireDocumentWritable(d) {
			return
		}
		if !a.apply(edits) {
			a.notify("Code action contains conflicting edits")
			return
		}
		a.notify("Applied: " + title)
		return
	}
	a.previewWorkspaceEditTitled(title, ws)
}

func (a *App) documentSymbols() {
	d := a.view().Doc
	c := a.opened[d]
	if c == nil {
		a.notify("Language server unavailable. Run sunbook --doctor or Restart Language Servers.")
		return
	}
	if !c.Supports("documentSymbolProvider") {
		a.notify("Language server does not support textDocument/documentSymbol")
		return
	}
	version := d.Buffer.Version
	params := map[string]any{"textDocument": map[string]string{"uri": a.lspURI(d.Path)}}
	c.Request(a.ctx, "textDocument/documentSymbol", params, func(raw json.RawMessage, err error) {
		a.post(func() {
			if err != nil {
				a.showError(err)
				return
			}
			if a.view().Doc != d || d.Buffer.Version != version {
				a.notify("Document changed; symbols ignored")
				return
			}
			symbols, err := lsp.ParseDocumentSymbols(raw)
			if err != nil {
				a.showError(err)
				return
			}
			if len(symbols) == 0 {
				a.notify("No symbols found in file")
				return
			}
			items := make([]item, 0, len(symbols))
			for _, sym := range symbols {
				sym := sym
				label := sym.Name
				if sym.Container != "" {
					label = sym.Container + "." + sym.Name
				}
				detail := fmt.Sprintf("%s · L%d", lsp.SymbolKindName(sym.Kind), sym.Range.Start.Line+1)
				if sym.Detail != "" {
					detail = sym.Detail + " · " + detail
				}
				items = append(items, item{
					Label:  label,
					Detail: detail,
					Path:   d.Path,
					Line:   sym.Range.Start.Line + 1,
					Action: func() {
						origin, hasOrigin := a.currentJumpLocation()
						if a.view().Doc != d {
							a.activate(d)
						}
						a.view().Set(lsp.Offset(d.Buffer, sym.Range.Start), false)
						a.reveal()
						a.recordJumpFrom(origin, hasOrigin)
						a.scheduleDocHighlight()
					},
				})
			}
			a.setModal(&modal{
				Title:        "Go to Symbol",
				InputEnabled: true,
				Filter:       true,
				Placeholder:  "Symbol name…",
				Items:        items,
				Preview:      newPickerPreview(),
				Hint:         "Type to filter · Enter jumps · Esc closes",
			})
		})
	})
}

func (a *App) previewWorkspaceEdit(ws lsp.WorkspaceEdit) {
	a.previewWorkspaceEditTitled("Rename", ws)
}

func (a *App) previewWorkspaceEditTitled(title string, ws lsp.WorkspaceEdit) {
	if a.requireWritable() {
		return
	}
	if title == "" {
		title = "Edit"
	}
	changes := map[string][]lsp.TextEdit{}
	for uri, edits := range ws.Changes {
		changes[uri] = edits
	}
	for _, dc := range ws.DocumentChanges {
		if dc.Kind != "" {
			a.notify(title + " requires unsupported file operations")
			return
		}
		if dc.TextDocument.Version != nil {
			for _, d := range a.docs {
				if a.lspURI(d.Path) == dc.TextDocument.URI && d.Buffer.Version != *dc.TextDocument.Version {
					a.notify(title + " result is stale")
					return
				}
			}
		}
		changes[dc.TextDocument.URI] = append(changes[dc.TextDocument.URI], dc.Edits...)
	}
	type pending struct {
		doc     *editor.Document
		version int
		edits   []text.Edit
		opened  bool
	}
	var all []pending
	var body []string
	for uri, edits := range changes {
		path := a.lspPath(uri)
		if path == "" {
			a.notify(title + " contains a non-local path")
			return
		}
		var d *editor.Document
		opened := false
		for _, doc := range a.docs {
			if doc.Path == path {
				d = doc
				opened = true
				break
			}
		}
		if d == nil {
			var e error
			d, e = editor.OpenWith(a.workspace().FileStore(), path)
			if e != nil {
				a.showError(e)
				return
			}
		}
		es, e := lsp.Edits(d.Buffer, edits)
		if e != nil {
			a.showError(e)
			return
		}
		sort.Slice(es, func(i, j int) bool { return es[i].Start < es[j].Start })
		for i, e := range es {
			if i > 0 && (es[i-1].End > e.Start || es[i-1].Start == e.Start) {
				a.notify(title + " contains overlapping edits")
				return
			}
		}
		all = append(all, pending{d, d.Buffer.Version, es, opened})
		rel, _ := a.pathRel(a.root, path)
		body = append(body, fmt.Sprintf("%s — %d edit(s)", rel, len(es)))
		for _, e := range es {
			r, _ := d.Buffer.Position(e.Start)
			body = append(body, fmt.Sprintf("  L%d: %q → %q", r+1, d.Buffer.String()[e.Start:e.End], e.Text))
		}
	}
	if len(all) == 0 {
		a.notify("No edits to apply")
		return
	}
	a.choose(fmt.Sprintf("Apply %s? (buffers remain unsaved)", title), []item{{Label: "Apply edits", Action: func() {
		for _, p := range all {
			if p.doc.Buffer.Version != p.version || p.doc.DiskChanged() {
				a.notify("A file changed since preview; " + strings.ToLower(title) + " cancelled")
				return
			}
		}
		oldEditor := a.activeEditorPane()
		oldDoc := a.view().Doc
		for _, p := range all {
			if !p.opened {
				a.addDocument(p.doc)
				a.startLanguage(p.doc)
			} else {
				a.keepDocument(p.doc)
			}
			a.activate(p.doc)
			a.apply(p.edits)
		}
		if oldEditor != nil {
			a.activateDocInPane(oldEditor, oldDoc)
		} else {
			a.activate(oldDoc)
		}
		a.notify(title + " applied. Use Save All to write changes.")
	}}, {Label: "Cancel"}})
	a.modal.Body = body
}
