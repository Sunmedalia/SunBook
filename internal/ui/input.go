package ui

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

var zeroTime time.Time

// LF in a paste is reported as Ctrl+J by traditional terminal parsers. It
// must be restored as data instead of being discarded or dispatched as a key.
func pasteText(e *tcell.EventKey) string {
	switch e.Key() {
	case tcell.KeyEnter:
		return "\r"
	case tcell.KeyTab:
		return "\t"
	case tcell.KeyEsc:
		return "\x1b"
	}
	name := keyName(e)
	if len(name) == 6 && strings.HasPrefix(name, "ctrl+") && name[5] >= 'a' && name[5] <= 'z' {
		return string([]byte{name[5] - 'a' + 1})
	}
	return e.Str()
}

func keyName(e *tcell.EventKey) string {
	k := e.Key()
	m := e.Modifiers()
	name := ""
	if k >= tcell.KeyCtrlA && k <= tcell.KeyCtrlZ {
		name = string(rune('a' + k - tcell.KeyCtrlA))
		if m&tcell.ModAlt == 0 || m&tcell.ModCtrl != 0 {
			m |= tcell.ModCtrl
		}
	} else if k == tcell.KeyRune {
		s := e.Str()
		// Legacy terminals encode Alt+Shift+<letter> as ESC + uppercase ASCII
		// without setting ModShift; normalize so bindings like alt+shift+m work
		// identically across legacy and Kitty/extended keyboard protocols.
		if len(s) == 1 && s[0] >= 'A' && s[0] <= 'Z' && m&(tcell.ModCtrl|tcell.ModAlt) != 0 {
			m |= tcell.ModShift
		}
		name = strings.ToLower(s)
	} else if k >= 32 && k < 127 {
		if k >= 'A' && k <= 'Z' && m&(tcell.ModCtrl|tcell.ModAlt) != 0 {
			m |= tcell.ModShift
		}
		name = strings.ToLower(string(rune(k)))
	} else {
		switch k {
		case tcell.KeyNUL:
			name = "space"
			m |= tcell.ModCtrl
		case tcell.KeyBacktab:
			name = "tab"
			m |= tcell.ModShift
		case tcell.KeyPgUp:
			name = "pageup"
		case tcell.KeyPgDn:
			name = "pagedown"
		case tcell.KeyEsc:
			name = "escape"
		default:
			name = strings.ToLower(tcell.KeyNames[k])
		}
	}
	if name == " " {
		name = "space"
	}
	prefix := ""
	if m&tcell.ModCtrl != 0 {
		prefix += "ctrl+"
	}
	if m&tcell.ModAlt != 0 {
		prefix += "alt+"
	}
	if m&tcell.ModShift != 0 {
		prefix += "shift+"
	}
	return prefix + name
}
func (a *App) key(e *tcell.EventKey) {
	keepInFlight := a.focus == "editor" && a.modal == nil && e.Str() != "" &&
		e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 &&
		isCompletionIdentRuneString(e.Str())
	if !keepInFlight {
		a.cancelCompletion()
	}
	a.scrollDrag = nil
	name := keyName(e)
	if a.tabDrag != nil && name == "escape" {
		a.cancelTabDrag()
		return
	}
	if a.mouseCaptureShortcut(e, name) {
		return
	}
	if a.handleCopySheetKey(e, name) {
		a.prefix = ""
		a.termPrefix = ""
		return
	}
	if a.copyModeShortcut(e, name) {
		return
	}
	if a.overlays.HandleKey(a, e, name) {
		a.termPrefix = ""
		return
	}
	if a.copySheetShortcut(e, name) {
		return
	}
	if a.handleCopyModeKey(e, name) {
		a.termPrefix = ""
		return
	}
	if a.focus != "terminal" {
		a.termPrefix = ""
	} else if a.matchTerminalToggleShortcut(name) {
		return
	}
	if a.focus == "terminal" && a.activeTerminalSelectMode() {
		if a.handleTerminalSelectKey(e, name) {
			return
		}
	}
	if a.focus == "terminal" && a.activeTerminalShortcutsDisabled() {
		a.handleTerminalKey(e, name)
		return
	}
	if name == "f1" || name == "f4" || name == "f6" {
		if id := a.bindings[name]; id != "" {
			a.execute(id)
			return
		}
	}
	if (a.focus == "gitMessage" || a.focus == "acpInput") && name == "ctrl+j" {
		if a.focus == "acpInput" {
			a.acpInputKey(e, name)
		} else {
			a.gitInputKey(e, name)
		}
		return
	}
	if id := a.bindings[name]; id == "view.panel" || id == "view.hidePanel" || id == "view.sidebar" || id == "view.explorer" || id == "view.git" || id == "search.workspace" || id == "plugins.manage" || id == "remote.sidebar" || id == "acp.toggle" || id == "view.toggleADE" {
		a.execute(id)
		return
	}
	if a.inADEMode() {
		if id := a.bindings[name]; id == "ade.cycleLayout" ||
			id == "ade.switchLane1" || id == "ade.switchLane2" || id == "ade.switchLane3" ||
			id == "ade.switchLane4" || id == "ade.switchLane5" || id == "ade.switchLane6" {
			a.execute(id)
			return
		}
	}
	if a.focus == "terminal" {
		a.handleTerminalKey(e, name)
		return
	}
	if id := a.bindings[name]; id == "file.open" || id == "file.quickOpen" {
		a.execute(id)
		return
	}
	if a.focus == "searchInput" {
		a.searchInputKey(e, name)
		return
	}
	if a.focus == "searchInclude" || a.focus == "searchExclude" {
		a.searchPathKey(e, name)
		return
	}
	if a.focus == "search" {
		a.searchResultsKey(e, name)
		return
	}
	if a.focus == "gitMessage" || a.focus == "gitFilter" {
		a.gitInputKey(e, name)
		return
	}
	if a.focus == "gitLog" {
		a.gitLogKey(e, name)
		return
	}
	if a.focus == "acpInput" || a.focus == "acp" {
		if a.prefix != "" {
			id := a.bindings[a.prefix+" "+name]
			a.prefix = ""
			if id != "" {
				a.execute(id)
				return
			}
		}
		if a.bindings[name] == "app.quit" {
			a.execute("app.quit")
			return
		}
		if name == "ctrl+k" {
			a.prefix = name
			a.notify(name + " …")
			return
		}
		if a.focus == "acpInput" {
			a.acpInputKey(e, name)
		} else {
			a.acpTranscriptKey(name)
		}
		return
	}
	if a.focus == "adeOverview" {
		a.adeOverviewKey(name)
		return
	}
	if a.focus == "markdown" {
		a.pluginSplitKey(e, name)
		return
	}
	if a.comparing() && (a.focus == "diff" || a.focus == "editor") {
		a.comparisonKey(e, name)
		return
	}
	if a.reviewingAgent() && (a.focus == "agentReview" || a.focus == "agentReviewEdit" || a.focus == "editor") {
		if a.focus != "agentReviewEdit" {
			if a.prefix != "" {
				id := a.bindings[a.prefix+" "+name]
				a.prefix = ""
				if id != "" {
					a.execute(id)
					return
				}
			}
			if name == "ctrl+k" {
				a.prefix = name
				a.notify(name + " …")
				return
			}
		}
		a.agentReviewKey(e, name)
		return
	}
	if a.focus == "settingsSearch" {
		a.settingsSearchKey(e, name)
		return
	}
	if a.focus == "settings" || (a.focus == "editor" && a.settingsTabActiveInPane(a.activeEditorPane())) {
		a.focus = "settings"
		a.settingsTabKey(e, name)
		return
	}
	if a.focus == "git" && (name == "ctrl+f" || name == "/") {
		a.focusGitFilter()
		return
	}
	if a.focus == "filter" {
		a.treeFilterKey(e, name)
		return
	}
	if a.focus == "pluginFilter" {
		a.pluginFilterKey(e, name)
		return
	}
	if a.focus == "remoteFilter" {
		a.remoteFilterKey(e, name)
		return
	}
	if a.focus == "adeSessionsFilter" {
		a.adeSessionsFilterKey(e, name)
		return
	}
	if a.focus == "plugins" && (name == "ctrl+f" || name == "/") {
		a.focusPluginFilter()
		return
	}
	if a.focus == "remote" && (name == "ctrl+f" || name == "/") {
		a.focusRemoteFilter()
		return
	}
	if a.focus == "adeSessions" && (name == "ctrl+f" || name == "/") {
		a.focusADESessionsFilter()
		return
	}
	if a.focus == "tree" && (name == "ctrl+f" || name == "/") {
		a.focusTreeFilter()
		return
	}
	if a.focus == "tree" && name == "f2" {
		a.renameExplorerSelected()
		return
	}
	preserveCompletion := false
	if a.completion != nil {
		handled, preserve := a.handleCompletionKey(e, name)
		if handled {
			return
		}
		preserveCompletion = preserve
	} else if a.handleInlineCompletionKey(name) {
		return
	}
	if a.handleSnippetKey(e, name) {
		return
	}
	if a.prefix != "" {
		id := a.bindings[a.prefix+" "+name]
		a.prefix = ""
		if id != "" {
			a.execute(id)
			a.onSnippetCursorMoved()
			return
		}
	}
	if id := a.bindings[name]; id != "" {
		a.execute(id)
		a.onSnippetCursorMoved()
		return
	}
	for key, id := range a.bindings {
		if id != "" && strings.HasPrefix(key, name+" ") {
			a.prefix = name
			a.notify(name + " …")
			return
		}
	}
	if a.focus == "plugins" {
		a.pluginKey(e, name)
		return
	}
	if a.focus == "remote" {
		a.remoteKey(e, name)
		return
	}
	if a.focus == "adeSessions" {
		a.adeSessionsKey(e, name)
		return
	}
	if a.focus == "tree" {
		switch name {
		case "up":
			a.selectTree(max(-1, a.treeSelected-1))
		case "down":
			a.selectTree(min(len(a.tree)-1, a.treeSelected+1))
		case "delete":
			a.deleteExplorerFile()
		case "enter", "right":
			a.toggleTree()
		case "left":
			if a.treeSelected >= 0 && a.treeSelected < len(a.tree) {
				p := a.tree[a.treeSelected].Path
				a.expanded[p] = false
				a.rescanTreeLayout()
			}
		case "escape":
			if a.treeQuery != "" {
				a.setTreeQuery("")
			} else {
				a.focus = a.activeEditorPaneFocus()
			}
		default:
			if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
				a.focusTreeFilter()
				a.insertTreeQuery(e.Str())
			}
		}
		return
	}
	if a.focus == "git" {
		switch name {
		case "up":
			a.moveGitSelection(-1)
		case "down":
			a.moveGitSelection(1)
		case "pageup":
			a.moveGitSelection(-max(1, a.gitChangesRect.H))
		case "pagedown":
			a.moveGitSelection(max(1, a.gitChangesRect.H))
		case "home":
			a.moveGitSelection(-len(a.gitRows()))
		case "end":
			a.moveGitSelection(len(a.gitRows()))
		case "left":
			a.gitFoldSelection(false)
		case "right":
			a.gitFoldSelection(true)
		case "space":
			if a.gitGroupFocus != "" {
				a.toggleGitGroup(a.gitGroupFocus)
			}
		case "s", "shift+s":
			if a.requireWritable() {
				return
			}
			if e.Str() == "S" || name == "shift+s" {
				a.gitAllAction(true)
			} else {
				a.gitAction(true)
			}
		case "u", "shift+u":
			if a.requireWritable() {
				return
			}
			if e.Str() == "U" || name == "shift+u" {
				a.gitAllAction(false)
			} else {
				a.gitAction(false)
			}
		case "d", "shift+d", "enter":
			if name == "enter" && a.gitGroupFocus != "" {
				a.toggleGitGroup(a.gitGroupFocus)
				return
			}
			if e.Str() == "D" || name == "shift+d" {
				a.gitDiff(true)
			} else {
				a.selectedGitDiff()
			}
		case "o":
			a.openGitFile()
		case "c":
			a.focusGitMessage()
		case "r":
			a.refreshGit()
		case "h":
			a.gitHistory(false)
		case "tab":
			a.focus = "gitLog"
			a.moveGitLog(0)
		case "b":
			a.branchManager()
		case "m":
			a.gitMore()
		case "escape":
			a.gitViewSeq++
			if a.gitFilter != "" {
				a.setGitFilter("")
			} else {
				a.focus = a.activeEditorPaneFocus()
			}
		}
		return
	}
	if a.focus == "problems" {
		switch name {
		case "up":
			a.problemSelected = max(0, a.problemSelected-1)
		case "down":
			a.problemSelected = min(len(a.problems())-1, a.problemSelected+1)
		case "enter":
			p := a.problems()
			if a.problemSelected >= 0 && a.problemSelected < len(p) {
				p[a.problemSelected].Action()
			}
		case "escape":
			a.focus = a.activeEditorPaneFocus()
		}
		return
	}
	v := a.view()
	selecting := e.Modifiers()&tcell.ModShift != 0
	word := e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) != 0
	changed := false
	switch e.Key() {
	case tcell.KeyLeft:
		a.clearInlineCompletion()
		a.pendingLocalComp = nil
		v.Move(-1, 0, selecting, word, a.docTabSize(v.Doc))
	case tcell.KeyRight:
		a.clearInlineCompletion()
		a.pendingLocalComp = nil
		v.Move(1, 0, selecting, word, a.docTabSize(v.Doc))
	case tcell.KeyUp:
		a.clearInlineCompletion()
		a.pendingLocalComp = nil
		if a.cfg.WordWrap == "on" || a.inlayProviderForDoc(v.Doc) != nil {
			v.MoveDisplay(-1, selecting, a.displayConfigForPane(a.activeEditorPane(), v))
		} else {
			v.Move(0, -1, selecting, false, a.docTabSize(v.Doc))
		}
	case tcell.KeyDown:
		a.clearInlineCompletion()
		a.pendingLocalComp = nil
		if a.cfg.WordWrap == "on" || a.inlayProviderForDoc(v.Doc) != nil {
			v.MoveDisplay(1, selecting, a.displayConfigForPane(a.activeEditorPane(), v))
		} else {
			v.Move(0, 1, selecting, false, a.docTabSize(v.Doc))
		}
	case tcell.KeyPgUp:
		a.clearInlineCompletion()
		a.pendingLocalComp = nil
		pageH := a.rects[a.active].H
		if ed := a.activeEditorPane(); ed != nil && ed.BodyRect.H > 0 {
			pageH = ed.BodyRect.H
		}
		if a.cfg.WordWrap == "on" || a.inlayProviderForDoc(v.Doc) != nil {
			v.MoveDisplay(-max(1, pageH-2), selecting, a.displayConfigForPane(a.activeEditorPane(), v))
		} else {
			v.Move(0, -max(1, pageH-2), selecting, false, a.docTabSize(v.Doc))
		}
	case tcell.KeyPgDn:
		a.clearInlineCompletion()
		a.pendingLocalComp = nil
		pageH := a.rects[a.active].H
		if ed := a.activeEditorPane(); ed != nil && ed.BodyRect.H > 0 {
			pageH = ed.BodyRect.H
		}
		if a.cfg.WordWrap == "on" || a.inlayProviderForDoc(v.Doc) != nil {
			v.MoveDisplay(max(1, pageH-2), selecting, a.displayConfigForPane(a.activeEditorPane(), v))
		} else {
			v.Move(0, max(1, pageH-2), selecting, false, a.docTabSize(v.Doc))
		}
	case tcell.KeyHome:
		a.clearInlineCompletion()
		a.pendingLocalComp = nil
		r, _ := v.Doc.Buffer.Position(v.Head())
		p := v.Doc.Buffer.LineStart(r)
		if e.Modifiers()&tcell.ModCtrl != 0 {
			p = 0
		}
		v.Set(p, selecting)
	case tcell.KeyEnd:
		a.clearInlineCompletion()
		a.pendingLocalComp = nil
		r, _ := v.Doc.Buffer.Position(v.Head())
		p := v.Doc.Buffer.LineEnd(r)
		if e.Modifiers()&tcell.ModCtrl != 0 {
			p = v.Doc.Buffer.Len()
		}
		v.Set(p, selecting)
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if a.requireEditorWritable() {
			return
		}
		a.completionPreserving = preserveCompletion && !word
		changed = a.deleteBackspace(word)
		if changed {
			a.changed(v.Doc)
		}
		a.completionPreserving = false
		if changed && !word {
			a.handleCompletionAfterBackspace()
		} else {
			a.dismissCompletion()
		}
		a.reveal()
		return
	case tcell.KeyDelete:
		if a.requireEditorWritable() {
			return
		}
		changed = v.DeleteCoalesced(false, word, time.Now())
	case tcell.KeyEnter:
		if a.requireEditorWritable() {
			return
		}
		a.typeInput("\n")
		a.reveal()
		return
	case tcell.KeyTab:
		if a.requireEditorWritable() {
			return
		}
		hasSelection := false
		for _, s := range v.Selections {
			if !s.Empty() {
				hasSelection = true
			}
		}
		if hasSelection {
			a.indent(selecting)
		} else {
			pad := "\t"
			if a.docInsertSpaces(v.Doc) {
				pad = strings.Repeat(" ", a.docIndentSize(v.Doc))
			}
			changed = v.Insert(pad)
		}
	case tcell.KeyBacktab:
		if a.requireEditorWritable() {
			return
		}
		a.indent(true)
	case tcell.KeyEsc:
		a.pendingLocalComp = nil
		if len(v.Selections) == 1 && v.Selections[0].Empty() && a.editorFind != nil && a.editorFind.FocusedField == findFieldNone {
			a.closeEditorFind()
		} else {
			v.Selections = []text.Selection{{Anchor: v.Head(), Head: v.Head()}}
		}
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			if a.requireEditorWritable() {
				return
			}
			a.completionPreserving = preserveCompletion
			a.typeInput(e.Str())
			a.completionPreserving = false
			a.reveal()
			return
		}
	}
	if changed {
		a.changed(v.Doc)
	}
	a.onSnippetCursorMoved()
	a.scheduleDocHighlight()
	a.reveal()
}
func (a *App) typeInput(s string) {
	if a.requireEditorWritable() {
		return
	}
	v := a.view()
	b := v.Doc.Buffer
	v.Selections = text.NormalizeSelections(v.Selections)
	before := append([]text.Selection(nil), v.Selections...)
	var edits []text.Edit
	var after []text.Selection
	delta := 0
	autoPairs := a.autoPairsEnabled()
	pad := "\t"
	if a.docInsertSpaces(v.Doc) {
		pad = strings.Repeat(" ", a.docIndentSize(v.Doc))
	}
	plainInsert := s != "\n" && len(s) > 0 && !strings.ContainsRune(s, '\n')
	for _, sel := range before {
		lo, hi := sel.Range()
		insert := s
		caret := len(s)
		if autoPairs && len(s) == 1 {
			ch := s[0]
			if !sel.Empty() {
				if closeCh, ok := autoPairClosing(ch); ok {
					plainInsert = false
					selected := b.Slice(lo, hi)
					wrapped := string(ch) + selected + string(closeCh)
					edits = append(edits, text.Edit{Start: lo, End: hi, Text: wrapped})
					start := lo + delta + 1
					end := start + len(selected)
					if sel.Anchor <= sel.Head {
						after = append(after, text.Selection{Anchor: start, Head: end})
					} else {
						after = append(after, text.Selection{Anchor: end, Head: start})
					}
					delta += len(wrapped) - (hi - lo)
					continue
				}
			} else if shouldSkipClosingDelimiter(b, lo, ch) {
				plainInsert = false
				after = append(after, text.Selection{Anchor: lo + delta + 1, Head: lo + delta + 1})
				continue
			} else if closeCh, ok := autoPairClosing(ch); ok && shouldAutoPair(b, lo, ch) {
				plainInsert = false
				insert = string(ch) + string(closeCh)
			}
		}
		if s == "\n" {
			row, _ := b.Position(lo)
			line := b.Line(row)
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			if lo < b.LineStart(row)+len(indent) {
				indent = line[:lo-b.LineStart(row)]
			}
			insert = "\n" + indent
			beforePart := strings.TrimSpace(line[:lo-b.LineStart(row)])
			if strings.HasSuffix(beforePart, "{") || strings.HasSuffix(beforePart, "[") || strings.HasSuffix(beforePart, "(") {
				insert += pad
			}
			caret = len(insert)
			if lo < b.Len() && strings.ContainsRune("}])", rune(b.ByteAt(lo))) && len(insert) > 1 && strings.HasSuffix(insert, pad) {
				insert += "\n" + indent
			}
		}
		edits = append(edits, text.Edit{Start: lo, End: hi, Text: insert})
		p := lo + delta + caret
		after = append(after, text.Selection{Anchor: p, Head: p})
		delta += len(insert) - (hi - lo)
	}
	var applyOpts text.ApplyOptions
	if plainInsert && len(edits) == len(before) {
		applyOpts = text.ApplyOptions{Coalesce: text.CoalesceInsert, Now: time.Now()}
	}
	if len(edits) > 0 && b.ApplyWith(edits, before, after, applyOpts) {
		v.Selections = after
		a.inlineCompletionPreserving = true
		a.changed(v.Doc)
		a.inlineCompletionPreserving = false
	} else if len(edits) == 0 {
		v.Selections = after
		b.BreakUndoGroup()
	}
	a.handleSignatureAfterType(s)
	a.handleCompletionAfterType(s)
	inlineTyped := s
	if len(edits) == 1 && edits[0].Text != s {
		inlineTyped = ""
	}
	a.handleInlineCompletionAfterType(inlineTyped)
}
func (a *App) cycleFocus() {
	if a.inADEMode() {
		if a.focus == "acpInput" || a.focus == "acp" {
			if a.ade.stageOpen {
				a.focusADEStage()
				return
			}
			if a.sidebar && a.sideRect.W > 0 {
				a.focusSidebar()
				return
			}
			a.focus = "acpInput"
			return
		}
		if sidebarFocus(a.focus) {
			a.focus = "acpInput"
			return
		}
		// Currently inside Right Context Stage -> Sidebar (if visible) -> acpInput.
		if a.focus == "agentReviewEdit" {
			a.exitReviewInlineEdit()
		}
		if a.sidebar && a.sideRect.W > 0 {
			a.focusSidebar()
			return
		}
		a.focus = "acpInput"
		a.syncTerminalFocus()
		return
	}
	if a.focus == "editor" || a.focus == "diff" {
		if a.sidebar && a.sideRect.W > 0 {
			a.focusSidebar()
			return
		}
		if a.panelVisible {
			if pp := a.activePanelPane(); pp != nil && !pp.Hidden {
				a.setActivePane(pp)
				if pp.Kind == paneTerminal {
					a.startTerminalInPane(pp)
				}
				return
			}
			a.focus = strings.ToLower(a.panel)
			if a.focus == "terminal" {
				a.startTerminal()
			}
		} else if len(a.visiblePanes()) > 1 {
			a.cycleVisiblePane(1)
		}
		return
	}
	if sidebarFocus(a.focus) && a.panelVisible {
		if pp := a.activePanelPane(); pp != nil && !pp.Hidden {
			a.setActivePane(pp)
			if pp.Kind == paneTerminal {
				a.startTerminalInPane(pp)
			}
			return
		}
		a.focus = strings.ToLower(a.panel)
		if a.focus == "terminal" {
			a.startTerminal()
		}
		return
	}
	if ed := a.activeEditorPane(); ed != nil {
		a.setActivePane(ed)
	} else {
		a.focus = a.activeEditorPaneFocus()
	}
}
func terminalKeyCtrlL() uv.Key {
	return uv.Key{Code: 'l', Mod: uv.ModCtrl}
}

func isTerminalAllowedBinding(id string) bool {
	switch id {
	case "terminal.find", "terminal.new", "terminal.newInFileDir", "terminal.next", "terminal.previous",
		"terminal.clear", "terminal.rename", "terminal.restart", "terminal.copy", "terminal.copyScreen",
		"terminal.selectMode", "terminal.paste", "terminal.scrollToBottom", "terminal.toggleShortcuts",
		"terminal.splitRight", "terminal.splitDown", "view.panelMaximize", "view.paneMaximize":
		return true
	}
	return false
}

func (a *App) hasTerminalToggleShortcutPrefix(prefix string) bool {
	if prefix == "" {
		return false
	}
	want := prefix + " "
	for key, id := range a.bindings {
		if id == "terminal.toggleShortcuts" && strings.HasPrefix(key, want) {
			return true
		}
	}
	return false
}

func (a *App) matchTerminalToggleShortcut(name string) bool {
	if name == "" {
		a.termPrefix = ""
		return false
	}
	if a.termPrefix != "" {
		seq := a.termPrefix + " " + name
		if a.bindings[seq] == "terminal.toggleShortcuts" {
			a.termPrefix = ""
			a.execute("terminal.toggleShortcuts")
			return true
		}
		if a.hasTerminalToggleShortcutPrefix(seq) {
			a.termPrefix = seq
			a.notify(seq + " …")
			return true
		}
		a.termPrefix = ""
	}
	if a.bindings[name] == "terminal.toggleShortcuts" {
		a.execute("terminal.toggleShortcuts")
		return true
	}
	if a.hasTerminalToggleShortcutPrefix(name) {
		a.termPrefix = name
		a.notify(name + " …")
		return true
	}
	return false
}

func (a *App) handleTerminalKey(e *tcell.EventKey, name string) {
	if a.activeTerminalShortcutsDisabled() {
		if a.termExited {
			if name == "enter" || name == "r" {
				a.restartTerminal(a.terminalActive)
			}
			return
		}
		if a.term != nil {
			a.clearTerminalSelection(a.terminalActive)
			a.scrollTerminalToBottom()
			a.term.Key(terminalKey(e))
		}
		return
	}
	if id := a.bindings[name]; isTerminalAllowedBinding(id) {
		a.execute(id)
		return
	}
	if name == "ctrl+shift+c" {
		a.copyTerminalCommand()
		return
	}
	if name == "ctrl+shift+v" {
		if a.term != nil && !a.termExited {
			a.readClipboard()
		}
		return
	}
	// Keyboard scrollback navigation outside AltScreen.
	if a.term != nil && !a.term.AltScreen {
		page := max(1, a.panelRect.H-1)
		switch name {
		case "shift+pageup":
			a.scrollTerminal(page)
			return
		case "shift+pagedown":
			a.scrollTerminal(-page)
			return
		case "shift+home":
			a.scrollTerminalToTop()
			return
		case "shift+end":
			a.scrollTerminalToBottom()
			return
		}
	}
	if a.termExited {
		if name == "enter" || name == "r" {
			a.restartTerminal(a.terminalActive)
		}
		return
	}
	if a.term != nil {
		a.clearTerminalSelection(a.terminalActive)
		a.scrollTerminalToBottom()
		a.term.Key(terminalKey(e))
	}
}

func terminalKey(e *tcell.EventKey) uv.Key {
	k := uv.Key{Text: e.Str()}
	m := e.Modifiers()
	if m&tcell.ModCtrl != 0 {
		k.Mod |= uv.ModCtrl
	}
	if m&tcell.ModShift != 0 {
		k.Mod |= uv.ModShift
	}
	if m&tcell.ModAlt != 0 {
		k.Mod |= uv.ModAlt
	}
	switch e.Key() {
	case tcell.KeyShift, tcell.KeyCtrl, tcell.KeyAlt, tcell.KeyMeta, tcell.KeyHyper,
		tcell.KeyCapsLock, tcell.KeyNumLock, tcell.KeyScrollLock:
		return uv.Key{}
	}
	if e.Key() >= tcell.KeyCtrlA && e.Key() <= tcell.KeyCtrlZ {
		k.Code = rune('a' + e.Key() - tcell.KeyCtrlA)
		if m&tcell.ModAlt != 0 && m&tcell.ModCtrl == 0 {
			// Win32 input mode reports Alt+<letter> with Uc=0 as KeyCtrlA..Z + ModAlt (without ModCtrl).
			k.Text = string(k.Code)
			return k
		}
		k.Mod |= uv.ModCtrl
		k.Text = ""
		return k
	}
	keys := map[tcell.Key]rune{
		tcell.KeyEnter:      uv.KeyEnter,
		tcell.KeyTab:        uv.KeyTab,
		tcell.KeyBacktab:    uv.KeyTab,
		tcell.KeyBackspace:  uv.KeyBackspace,
		tcell.KeyBackspace2: uv.KeyBackspace,
		tcell.KeyEsc:        uv.KeyEscape,
		tcell.KeyUp:         uv.KeyUp,
		tcell.KeyDown:       uv.KeyDown,
		tcell.KeyLeft:       uv.KeyLeft,
		tcell.KeyRight:      uv.KeyRight,
		tcell.KeyHome:       uv.KeyHome,
		tcell.KeyEnd:        uv.KeyEnd,
		tcell.KeyPgUp:       uv.KeyPgUp,
		tcell.KeyPgDn:       uv.KeyPgDown,
		tcell.KeyDelete:     uv.KeyDelete,
		tcell.KeyInsert:     uv.KeyInsert,
	}
	if code, ok := keys[e.Key()]; ok {
		k.Code = code
		k.Text = ""
		if e.Key() == tcell.KeyBacktab {
			k.Mod |= uv.ModShift
		}
		return k
	}
	if e.Key() >= tcell.KeyF1 && e.Key() <= tcell.KeyF63 {
		k.Code = uv.KeyF1 + rune(e.Key()-tcell.KeyF1)
		k.Text = ""
		return k
	}
	switch e.Key() {
	case tcell.KeyNUL:
		k.Code = ' '
		k.Mod |= uv.ModCtrl
		k.Text = ""
		return k
	case tcell.KeyFS:
		k.Code = '\\'
		k.Mod |= uv.ModCtrl
		k.Text = ""
		return k
	case tcell.KeyGS:
		k.Code = ']'
		k.Mod |= uv.ModCtrl
		k.Text = ""
		return k
	case tcell.KeyRS:
		k.Code = '^'
		k.Mod |= uv.ModCtrl
		k.Text = ""
		return k
	case tcell.KeyUS:
		k.Code = '_'
		k.Mod |= uv.ModCtrl
		k.Text = ""
		return k
	}
	if e.Str() != "" {
		r, _ := utf8.DecodeRuneInString(e.Str())
		if r != utf8.RuneError {
			k.Code = r
		}
	} else if e.Key() >= 32 && e.Key() < 127 {
		k.Code = rune(e.Key())
	}
	if k.Mod&uv.ModCtrl != 0 {
		if k.Code >= 'A' && k.Code <= 'Z' {
			k.Code = k.Code - 'A' + 'a'
		}
		k.Text = ""
	}
	return k
}

func (a *App) setModal(m *modal) {
	a.invalidate()
	a.cancelCompletion()
	a.clearLSPFloats()
	a.clearPluginPopover()
	a.terminalMenu = nil
	a.scrollDrag = nil
	a.tabDrag = nil
	a.dragDivider = nil
	a.hoverDivider = nil
	a.gitViewSeq++
	a.dismissCompletion()
	a.clearInlineCompletion()
	a.modal = m
	m.Cursor = len(m.Input)
	a.filterModal()
}
func (a *App) prompt(title, initial string, submit func(string)) {
	a.setModal(&modal{Title: title, Input: initial, InputEnabled: true, Compact: true, Hint: "Enter confirms · Ctrl+U clears · Esc cancels", Submit: func(s string, _ int) { submit(s) }})
}
func (a *App) compactPrompt(title, initial, placeholder string, submit func(string)) {
	const hint = "Enter confirms · Ctrl+U clears · Esc cancels"
	m := &modal{Title: title, Input: initial, Placeholder: placeholder, InputEnabled: true, Compact: true, Hint: hint}
	m.Changed = func(string) { m.Hint = hint }
	m.Accept = func(bool) {
		if strings.TrimSpace(m.Input) == "" {
			m.Hint = "Enter a filename, or Esc to cancel"
			return
		}
		a.closeModal(true)
		submit(m.Input)
	}
	a.setModal(m)
}
func (a *App) choose(title string, items []item) {
	a.setModal(&modal{Title: title, Items: items, Hint: "↑/↓ choose · Enter accepts · Esc cancels"})
}
func (a *App) showText(title, body string) {
	a.setModal(&modal{Title: title, Body: strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n"), Hint: "↑/↓ or wheel scrolls · Ctrl+C/c copies · Esc closes"})
}
func fuzzy(hay, needle string) bool {
	return fuzzyLower(strings.ToLower(hay), strings.ToLower(needle))
}

// fuzzyLower is fuzzy for strings that are already lower-cased.
func fuzzyLower(hay, needle string) bool {
	if strings.Contains(hay, needle) {
		return true
	}
	for _, c := range hay {
		if needle == "" {
			break
		}
		if r, size := utf8.DecodeRuneInString(needle); c == r {
			needle = needle[size:]
		}
	}
	return needle == ""
}
func searchWordsMatch(hay, query string) bool {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(words) == 0 {
		return true
	}
	hay = strings.ToLower(hay)
	for _, w := range words {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

func (a *App) filterModal() {
	m := a.modal
	if m == nil {
		return
	}
	if m.Content != nil && m.Content.FilterItems(a, m) {
		return
	}
	m.Visible = nil
	for _, it := range m.Items {
		labelMatch := !m.Filter || fuzzy(it.Label, m.Input)
		searchMatch := m.Filter && it.Search != "" && searchWordsMatch(it.Label+" "+it.Search, m.Input)
		if labelMatch || searchMatch {
			if m.Filter && strings.TrimSpace(m.Input) != "" && labelMatch {
				it.Matches = fuzzyMatchPositions(it.Label, m.Input)
			} else {
				it.Matches = nil
			}
			m.Visible = append(m.Visible, it)
		}
	}
	m.Selected = max(0, min(m.Selected, len(m.Visible)-1))
	m.Top = 0
	if m.Changed != nil {
		m.Changed(m.Input)
	}
	if m.Content != nil {
		m.Content.OnSelectionChanged(a, m, true)
	}
}
func (a *App) modalInsert(s string) {
	m := a.modal
	if m == nil || !m.InputEnabled {
		return
	}
	if m.Content != nil && m.Content.InsertText(a, m, s) {
		return
	}
	m.Input = m.Input[:m.Cursor] + s + m.Input[m.Cursor:]
	m.Cursor += len(s)
	a.filterModal()
}
func (a *App) modalAccept() {
	m := a.modal
	if m == nil {
		return
	}
	if m.Accept != nil {
		m.Accept(false)
		return
	}
	s := m.Input
	idx := m.Selected
	a.closeModal(true)
	if m.Submit != nil {
		m.Submit(s, idx)
	} else if idx >= 0 && idx < len(m.Visible) && m.Visible[idx].Action != nil {
		m.Visible[idx].Action()
	}
	if a.settingsTabOpen() {
		a.refreshSettingsTab()
	}
	a.reveal()
}
func (a *App) modalKey(e *tcell.EventKey, name string) {
	m := a.modal
	if m.Secret && name == "ctrl+d" && m.ClearSecret != nil {
		m.ClearSecret()
		return
	}
	if m.Content != nil && m.Content.HandleKey(a, m, e, name) {
		return
	}
	switch name {
	case "ctrl+enter":
		if m.Accept != nil {
			m.Accept(true)
			return
		}
	case "tab":
		if m.Complete != nil {
			m.Complete()
			return
		}
	}
	if !m.InputEnabled && len(m.Body) > 0 {
		switch name {
		case "left":
			m.BodyLeft = max(0, m.BodyLeft-8)
			return
		case "right":
			maxWidth := 0
			for _, line := range m.Body {
				maxWidth = max(maxWidth, text.Width(line, a.cfg.TabSize))
			}
			m.BodyLeft = min(max(0, maxWidth-(a.modalRect.W-4)), m.BodyLeft+8)
			return
		case "home":
			m.Top = 0
			m.BodyLeft = 0
			return
		case "end":
			m.Top = max(0, len(m.Body)-max(1, m.ListH))
			return
		case "ctrl+c", "ctrl+shift+c", "c", "y":
			if len(m.Visible) == 0 {
				content := strings.Join(m.Body, "\n")
				if strings.TrimSpace(content) != "" {
					a.writeClipboard(content, false)
					a.notify("Copied text to clipboard")
				}
				return
			}
		}
	}
	switch name {
	case "ctrl+up":
		if m.Content != nil && m.Content.ScrollSecondary(a, m, -1) {
			return
		}
		m.BodyTop = max(0, m.BodyTop-1)
		return
	case "ctrl+down":
		if m.Content != nil && m.Content.ScrollSecondary(a, m, 1) {
			return
		}
		m.BodyTop = min(max(0, len(m.Body)-max(1, m.BodyH)), m.BodyTop+1)
		return
	case "escape":
		a.dismissModal()
		return
	case "enter":
		if len(m.Items) > 0 || m.Submit != nil || m.Accept != nil {
			a.modalAccept()
		} else {
			a.dismissModal()
		}
		return
	case "ctrl+v":
		a.readClipboard()
		return
	case "ctrl+u":
		if m.InputEnabled {
			m.Input = ""
			m.Cursor = 0
			a.filterModal()
		}
		return
	case "up":
		if len(m.Visible) > 0 {
			prev := m.Selected
			m.Selected = max(0, m.Selected-1)
			if m.Content != nil {
				m.Content.OnSelectionChanged(a, m, m.Selected != prev)
			}
		} else {
			m.Top = max(0, m.Top-1)
		}
		return
	case "down":
		if len(m.Visible) > 0 {
			prev := m.Selected
			m.Selected = min(len(m.Visible)-1, m.Selected+1)
			if m.Content != nil {
				m.Content.OnSelectionChanged(a, m, m.Selected != prev)
			}
		} else {
			m.Top = min(max(0, len(m.Body)-1), m.Top+1)
		}
		return
	case "pageup":
		if len(m.Visible) > 0 {
			prev := m.Selected
			m.Selected = max(0, m.Selected-10)
			if m.Content != nil {
				m.Content.OnSelectionChanged(a, m, m.Selected != prev)
			}
		} else {
			m.Top = max(0, m.Top-10)
		}
		return
	case "pagedown":
		if len(m.Visible) > 0 {
			prev := m.Selected
			m.Selected = min(len(m.Visible)-1, m.Selected+10)
			if m.Content != nil {
				m.Content.OnSelectionChanged(a, m, m.Selected != prev)
			}
		} else {
			m.Top = min(max(0, len(m.Body)-1), m.Top+10)
		}
		return
	}
	if !m.InputEnabled {
		return
	}
	switch name {
	case "left":
		m.Cursor = text.Prev(m.Input, m.Cursor)
	case "right":
		m.Cursor = text.Next(m.Input, m.Cursor)
	case "home", "ctrl+a":
		m.Cursor = 0
	case "end", "ctrl+e":
		m.Cursor = len(m.Input)
	case "backspace", "backspace2":
		p := text.Prev(m.Input, m.Cursor)
		m.Input = m.Input[:p] + m.Input[m.Cursor:]
		m.Cursor = p
		a.filterModal()
	case "delete":
		p := text.Next(m.Input, m.Cursor)
		m.Input = m.Input[:m.Cursor] + m.Input[p:]
		a.filterModal()
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 {
			a.modalInsert(e.Str())
		}
	}
}

func (a *App) mouse(e *tcell.EventMouse) {
	if !a.cfg.MouseCapture || a.copySheet != nil {
		// Events queued before reporting was disabled must not revive drag or
		// button state that applyMouseCapture just cleared.
		return
	}
	a.cancelCompletion()
	x, y := e.Position()
	buttons := e.Buttons()
	previous := a.lastButtons
	press := buttons&tcell.Button1 != 0
	fresh := press && a.lastButtons&tcell.Button1 == 0
	rightClick := buttons&tcell.ButtonSecondary != 0 && previous&tcell.ButtonSecondary == 0
	if fresh {
		a.mouseClicks++
		a.termPrefix = ""
	}
	wheel := 0
	if buttons&tcell.WheelUp != 0 {
		wheel = -3
	}
	if buttons&tcell.WheelDown != 0 {
		wheel = 3
	}
	a.lastButtons = buttons
	prevSuppressed := a.termMouseSuppressed
	a.termMouseSuppressed &= buttons & termMouseBtnMask
	if a.drag == "terminalMenu" || a.drag == "pluginPopover" || a.drag == "acpDropdown" {
		if !press {
			a.drag = ""
		}
		return
	}
	if a.drag == "termMouse" {
		a.continueTerminalMouseDrag(e, wheel)
		return
	}
	if a.drag == "" && wheel == 0 && buttons == 0 && prevSuppressed != 0 {
		return
	}
	if a.overlays.HandleTopMouse(a, x, y, fresh, wheel) {
		return
	}
	if a.scrollbarMouse(x, y, press, fresh) {
		return
	}
	if a.overlays.HandleModalMouse(a, x, y, fresh, wheel) {
		return
	}
	if a.tabDrag != nil && !fresh {
		a.moveTabDrag(x, y, press)
		return
	}
	a.clearWorkbenchHover()
	activeCopyDrag := press && !fresh && a.isCopyDrag()
	if !activeCopyDrag {
		a.updateScrollbarHoverHint(x, y)
		if hb, ok := a.hitboxes.HitTop(x, y, func(h Hitbox) bool {
			return h.Layer == hitLayerControl && (h.Kind == hitPaneAction || h.Kind == hitButton)
		}); ok {
			switch hb.Kind {
			case hitPaneAction:
				a.hoverPaneAction = strconv.Itoa(hb.PaneID) + ":" + hb.ID
				a.hoverHint = hb.Hint
				if fresh {
					a.drag = ""
					a.executePaneAction(hb.PaneID, hb.ID)
					return
				}
			case hitButton:
				a.hoverCommand = hb.ID
				a.hoverHint = hb.Hint
				if fresh {
					a.drag = ""
					if !hb.Disabled && a.buttonEnabled(hb.ID) {
						if hb.PaneID != 0 {
							if p := a.findPane(hb.PaneID); p != nil {
								if hb.ID == "terminal.switch" && p.Kind == paneTerminal && p.ActiveTerm != nil {
									a.setActivePane(p)
									a.tabDrag = &tabDragState{
										Kind:         dragTerminalTab,
										TermTab:      p.ActiveTerm,
										Label:        paneDisplayLabel(p, a.effectiveShell()),
										SourcePaneID: p.ID,
										StartX:       x,
										StartY:       y,
										CursorX:      x,
										CursorY:      y,
										Slot:         -1,
										Group:        -1,
									}
									return
								}
								if hb.ID != "view.hidePanel" && hb.ID != "view.problems" && hb.ID != "view.showTerminal" {
									a.setActivePane(p)
								} else {
									a.activePaneID = p.ID
								}
							}
						}
						a.pressedCommand = hb.ID
						a.pressedUntil = time.Now().Add(150 * time.Millisecond)
						a.execute(hb.ID)
					}
					return
				}
			}
			// Opaque hover barrier: prevent underlying tab/header/breadcrumb
			// regions from clobbering the control's hoverHint while allowing
			// wheel events (WheelPass) and active drag release/continuation through.
			if hb.Opaque && !press && a.drag == "" && wheel == 0 && !rightClick {
				return
			}
		}
	}
	if !press {
		endedDrag := a.drag
		switch endedDrag {
		case "copyEditor":
			if x != a.copyEditorDrag.LastX || y != a.copyEditorDrag.LastY {
				a.dragCopyEditorAt(x, y, false)
			}
		case "surfaceSelect":
			if x != a.copySurfaceDrag.LastX || y != a.copySurfaceDrag.LastY {
				a.dragSurfaceSelectionAt(x, y, false)
			}
		case "termSelect":
			if x != a.termSelectDrag.lastX || y != a.termSelectDrag.lastY {
				a.dragTerminalSelectionAt(x, y, false)
			}
		}
		endedTermTab := a.termSelectDrag.tab
		a.drag = ""
		a.dragDivider = nil
		a.clearTerminalSelectDrag()
		switch endedDrag {
		case "copyEditor":
			a.finishCopyEditorDrag()
			if wheel == 0 && !rightClick {
				return
			}
		case "surfaceSelect":
			a.finishSurfaceSelectDrag()
			if wheel == 0 && !rightClick {
				return
			}
		case "termSelect":
			if a.copyMode {
				a.finishCopyTerminalDrag(endedTermTab)
			}
			if wheel == 0 && !rightClick {
				return
			}
		}
	}
	if press && a.drag != "" && !fresh {
		switch a.drag {
		case "sidebar":
			a.sidebarWidth = max(20, x-a.sideRect.X)
		case "acpDivider":
			a.dragACPDivider(x)
		case "adeStageDivider":
			a.dragADEStageDivider(x)
		case "adeLaneDividerH":
			a.dragADELaneDivider(splitHorizontal, x, y)
		case "adeLaneDividerV":
			a.dragADELaneDivider(splitVertical, x, y)
		case "paneDivider":
			a.dragPaneDividerTo(x, y)
		case "markdownSplit":
			p := a.pluginPreview()
			baseX, baseW := a.editorArea.X, a.editorArea.W
			if p != nil && p.HostRect.W > 0 {
				baseX, baseW = p.HostRect.X, p.HostRect.W
			}
			a.splitRatio = max(.2, min(.8, float64(x-baseX)/float64(max(1, baseW))))
		case "diffSplit":
			start := a.editorArea.X
			if a.comparing() {
				a.comparison.Ratio = max(.2, min(.8, float64(x-start)/float64(max(1, a.editorArea.W))))
			}
		case "gitLogResize":
			a.resizeGitLog(y)
		case "termSelect":
			a.dragTerminalSelection(x, y)
		case "copyEditor":
			a.dragCopyEditor(x, y)
		case "surfaceSelect":
			a.dragSurfaceSelection(x, y)
		case "select":
			p := a.findPane(a.dragPaneID)
			if p == nil || p.Kind != paneEditor {
				p = a.activeEditorPane()
			}
			if p != nil {
				a.setActivePane(p)
				v := p.activeView()
				r := p.BodyRect
				oldTop := v.Top
				if y < r.Y {
					v.Top = max(0, v.Top-1)
				} else if y >= r.Y+r.H {
					v.Top = min(v.Doc.Buffer.LineCount()-1, v.Top+1)
				}
				v.Set(a.offsetAtPane(p, x, y), true)
				if v.Top != oldTop {
					if preview := a.pluginPreview(); preview != nil && p.ID == a.activeEditorID && preview.Outcome.doc == v.Doc {
						a.syncMarkdownPreviewFromEditor(preview, false)
					}
				}
			}
		}
		return
	}
	// Hover feedback for split dividers.
	if !press && a.inADEMode() {
		_ = a.adeHover(x, y)
	}
	if !press && !a.comparing() && a.pluginPreview() == nil {
		if div := a.dividerAt(x, y); div != nil {
			a.hoverDivider = div.Node
			a.hoverHint = "Drag divider to resize · Double-click to reset 50/50"
		}
	}
	if !press && a.copyMode && a.hoverCommand == "" && a.hoverPaneAction == "" && a.hoverDivider == nil {
		if ref, hint := a.copyBoxAt(x, y); ref.Kind != copyBoxNone {
			a.copyHoverBox = ref
			if a.hoverHint == "" {
				a.hoverHint = hint
			}
		}
	}
	if a.copyMode && rightClick && a.handleCopyModeRightClick(x, y) {
		return
	}
	if fresh {
		if a.sidebar && x == a.sideRect.X+a.sideRect.W && y >= a.sideRect.Y && y < a.sideRect.Y+a.sideRect.H {
			a.drag = "sidebar"
			return
		}
		if a.sidebar && a.sidebarView == "Git" && a.gitError == "" && a.sideRect.contains(x, y) && a.gitLogHeader.contains(x, y) {
			a.drag = "gitLogResize"
			a.hoverHint = "Drag up/down to resize Git log"
			return
		}
		if a.comparing() && x == a.comparison.Rects[1].X-1 && y >= a.editorArea.Y+1 && y < a.editorArea.Y+a.editorArea.H {
			a.drag = "diffSplit"
			return
		}
		if p := a.pluginPreview(); p != nil && x == p.Rect.X-1 && y >= max(0, p.Rect.Y-2) && y < p.Rect.Y+p.Rect.H {
			a.drag = "markdownSplit"
			return
		}
		if div := a.dividerAt(x, y); div != nil {
			if time.Since(a.dividerClickTime) < 400*time.Millisecond && a.dividerClickNode == div.Node {
				div.Node.Ratio = 0.5
				if div.Node.PanelSplit {
					if div.Axis == splitHorizontal {
						a.panelWidth = max(minRootRightPanelW, a.workArea.W/2)
					} else {
						a.panelHeight = max(4, a.workArea.H/2-1)
					}
				}
				a.dividerClickTime = zeroTime
				a.dividerClickNode = nil
				a.syncLegacyMirrors()
				a.notify("Reset split ratio to 50/50")
				return
			}
			a.dividerClickTime = time.Now()
			a.dividerClickNode = div.Node
			a.drag = "paneDivider"
			a.dragDivider = div.Node
			return
		}
	}
	if a.sidebar && a.sideRect.contains(x, y) {
		a.sidebarMouse(e, fresh, wheel)
		return
	}
	if rightClick {
		if laneID, st, _ := a.acpLaneAtContentPoint(x, y); st != nil && a.validateCopySurfaceSelection() && a.copySel.Kind == copyBoxACP && a.copySel.PaneID == laneID {
			if laneID > 0 && a.adeMux != nil && laneID != a.adeMux.activeLaneID {
				a.switchADELane(laneID)
			}
			a.focus = "acp"
			a.copySurfaceSelectionNow()
			return
		}
	}
	if a.adeMouse(x, y, wheel, press, fresh) {
		return
	}
	if a.acpMouse(x, y, wheel, press, fresh, e.Modifiers()) {
		return
	}
	if a.agentReviewMouse(x, y, wheel, fresh) {
		return
	}
	// Per-pane editor tab bar clicks, wheel scrolling, and tab/pane drag initiation.
	if !a.zen {
		if hb, ok := a.hitboxes.HitTop(x, y, func(h Hitbox) bool { return h.Kind == hitPaneTab }); ok {
			tab := paneTabHit{rect: hb.Rect, PaneID: hb.PaneID, Doc: hb.Doc, Special: hb.ID}
			if tab.Special == "settings" {
				a.hoverHint = "Settings · Manage SunBook preferences (click × or Ctrl+W to close)"
				if !fresh {
					return
				}
				if x >= tab.X+tab.W-2 {
					a.closeSettingsTab()
				} else {
					a.activateSettingsTab()
				}
				return
			}
			if tab.Doc != nil {
				a.hoverHint = a.fileHintLabel(tab.Doc.Path)
				if tab.Doc == a.preview {
					if !a.comparing() && a.focus == "editor" && a.view() != nil && a.view().Doc == tab.Doc {
						a.hoverHint += " · Read-only preview · click again to edit"
					} else {
						a.hoverHint += " · Read-only preview · click to focus, click again to edit"
					}
				}
			}
			if wheel != 0 && tab.PaneID != 0 {
				if p := a.findPane(tab.PaneID); p != nil && p.Kind == paneEditor && len(p.Tabs) > 1 {
					step := 1
					if wheel < 0 {
						step = -1
					}
					p.TabScroll = max(0, min(p.TabScroll+step, len(p.Tabs)-1))
				}
				return
			}
			if !fresh {
				return
			}
			if tab.Doc == nil {
				if x >= tab.X+tab.W-2 {
					a.closeComparison()
				} else {
					a.comparison.Active = true
					a.focus = "diff"
				}
				return
			}
			owner := a.findPane(tab.PaneID)
			if owner == nil || owner.Kind != paneEditor {
				owner = a.activeEditorPane()
			}
			if x >= tab.X+tab.W-2 {
				a.closeTabInPane(owner, tab.Doc)
			} else {
				wasComparing := a.comparing()
				wasEditorFocused := a.focus == "editor" && a.activeEditorID == owner.ID
				previousDoc := owner.ActiveDoc
				if !wasComparing && wasEditorFocused && previousDoc == tab.Doc && a.isPreviewDoc(tab.Doc) {
					a.promotePreview(tab.Doc)
				}
				a.activateDocInPane(owner, tab.Doc)
				a.hoverHint = a.fileHintLabel(tab.Doc.Path)
				if tab.Doc == a.preview {
					a.hoverHint += " · Read-only preview · click again to edit"
				}
				a.tabDrag = &tabDragState{
					Kind:         dragEditorTab,
					Doc:          tab.Doc,
					Previous:     previousDoc,
					Label:        tab.Doc.Name(),
					SourcePaneID: owner.ID,
					SourceGroup:  a.legacyGroupIndex(owner),
					StartX:       x,
					StartY:       y,
					CursorX:      x,
					CursorY:      y,
					Slot:         -1,
					Group:        -1,
				}
			}
			return
		}
		// Clicking or dragging the empty space of an editor pane's tab bar focuses / drags the whole pane.
		for _, p := range a.visiblePanes() {
			if p.Kind != paneEditor || p.TabBarRect.H == 0 || !p.TabBarRect.contains(x, y) {
				continue
			}
			if wheel != 0 && len(p.Tabs) > 1 {
				step := 1
				if wheel < 0 {
					step = -1
				}
				p.TabScroll = max(0, min(p.TabScroll+step, len(p.Tabs)-1))
				return
			}
			if !fresh {
				if len(a.visiblePanes()) > 1 {
					a.hoverHint = "Drag empty tab bar to move, swap, merge, or split pane"
				}
				return
			}
			a.setActivePane(p)
			if len(a.visiblePanes()) > 1 {
				a.tabDrag = &tabDragState{
					Kind:         dragPane,
					Label:        paneDisplayLabel(p, a.effectiveShell()),
					SourcePaneID: p.ID,
					SourceGroup:  a.legacyGroupIndex(p),
					StartX:       x,
					StartY:       y,
					CursorX:      x,
					CursorY:      y,
					Slot:         -1,
					Group:        -1,
				}
			}
			return
		}
	}
	// Terminal / Problems pane header drag (empty header space outside buttons).
	for _, p := range a.visiblePanes() {
		if !p.isPanel() || p.HeaderRect.H == 0 || !p.HeaderRect.contains(x, y) {
			continue
		}
		if !fresh {
			a.hoverHint = "Drag panel header to dock or split anywhere in the workspace"
			return
		}
		a.setActivePane(p)
		a.tabDrag = &tabDragState{
			Kind:         dragPane,
			Label:        paneDisplayLabel(p, a.effectiveShell()),
			SourcePaneID: p.ID,
			StartX:       x,
			StartY:       y,
			CursorX:      x,
			CursorY:      y,
			Slot:         -1,
			Group:        -1,
		}
		return
	}
	// Terminal / Problems pane body and scrollbar wheel routing.
	for _, p := range a.visiblePanes() {
		if !p.isPanel() {
			continue
		}
		if p.BodyRect.contains(x, y) || (wheel != 0 && p.ScrollRect.contains(x, y)) {
			a.panelPaneMouse(p, e, fresh, wheel, previous)
			return
		}
	}
	if a.pluginSplitMouse(x, y, wheel, fresh, e.Modifiers()) {
		return
	}
	if a.comparisonMouse(x, y, wheel, fresh, e.Modifiers()) {
		return
	}
	if a.settingsTabMouse(x, y, wheel, fresh) {
		return
	}
	if a.breadcrumbMouse(x, y, fresh) {
		return
	}
	for _, p := range a.visiblePanes() {
		if p.Kind != paneEditor || !p.BodyRect.contains(x, y) {
			continue
		}
		v := p.activeView()
		if v == nil {
			continue
		}
		if wheel != 0 {
			cfg := a.displayConfigForPane(p, v)
			oldTop, oldSub := v.Top, v.TopSubRow
			v.Top, v.TopSubRow = editor.ScrollByDisplayRows(v.Doc.Buffer, v.Top, v.TopSubRow, wheel, cfg)
			if v.Top != oldTop || v.TopSubRow != oldSub {
				if preview := a.pluginPreview(); preview != nil && p.ID == a.activeEditorID && preview.Outcome.doc == v.Doc {
					a.syncMarkdownPreviewFromEditor(preview, false)
				}
			}
			return
		}
		if a.stickyScrollMouse(p, x, y, fresh) {
			return
		}
		if !fresh {
			return
		}
		if a.copyMode {
			// Only clicks strictly inside the code content box (excluding gutter & scrollbar) start selection.
			if a.editorContentRect(p).contains(x, y) {
				a.startCopyEditorSelect(p, e)
			}
			return
		}
		a.setActivePane(p)
		a.dismissCompletion()
		pos := a.offsetAtPane(p, x, y)
		a.clearInlineCompletion()
		if time.Since(a.clickTime) < 400*time.Millisecond && abs(x-a.clickX) <= 1 && y == a.clickY {
			a.clickCount = a.clickCount%3 + 1
		} else {
			a.clickCount = 1
		}
		a.clickTime = time.Now()
		a.clickX = x
		a.clickY = y
		if e.Modifiers()&tcell.ModAlt != 0 {
			v.Selections = append(v.Selections, text.Selection{Anchor: pos, Head: pos})
			v.Selections = text.NormalizeSelections(v.Selections)
		} else if a.clickCount == 2 {
			lo, hi := v.Doc.Buffer.WordRange(pos)
			v.Selections = []text.Selection{{Anchor: lo, Head: hi}}
		} else if a.clickCount == 3 {
			row, _ := v.Doc.Buffer.Position(pos)
			lo, hi := v.Doc.Buffer.LineStart(row), v.Doc.Buffer.LineEnd(row)
			if hi < v.Doc.Buffer.Len() {
				hi++
			}
			v.Selections = []text.Selection{{Anchor: lo, Head: hi}}
		} else {
			v.Set(pos, e.Modifiers()&tcell.ModShift != 0)
			if preview := a.pluginPreview(); preview != nil && p.ID == a.activeEditorID && preview.Outcome.doc == v.Doc {
				a.syncMarkdownPreviewCursor(preview)
			}
			a.drag = "select"
			a.dragPaneID = p.ID
			a.dragGroup = max(0, a.legacyGroupIndex(p))
		}
		a.onSnippetCursorMoved()
		a.scheduleDocHighlight()
		return
	}
}
func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
func (a *App) offsetAt(group, x, y int) int {
	eds := a.editorPanes()
	if group >= 0 && group < len(eds) {
		return a.offsetAtPane(eds[group], x, y)
	}
	return a.offsetAtPane(a.activeEditorPane(), x, y)
}
func (a *App) offsetAtPane(p *pane, x, y int) int {
	if p == nil || p.Kind != paneEditor {
		return 0
	}
	v := p.activeView()
	if v == nil {
		return 0
	}
	r := p.BodyRect
	gutter := a.gutter(v)
	tabSize := a.docTabSize(v.Doc)
	dy := y - r.Y
	if rows := p.EditorRows; len(rows) > 0 {
		dy = max(0, min(dy, len(rows)-1))
		dr := rows[dy]
		left := v.Left
		if a.cfg.WordWrap == "on" {
			left = 0
		}
		col := max(0, x-r.X-gutter+left)
		if dr.Kind == editor.DisplayRowVirtualBlock {
			rel := editor.DisplayOffsetAtCol("", dr, col, tabSize)
			return v.Doc.Buffer.LineStart(dr.LogicalRow) + rel
		}
		line := v.Doc.Buffer.Line(dr.LogicalRow)
		return v.Doc.Buffer.LineStart(dr.LogicalRow) + editor.DisplayOffsetAtCol(line, dr, col, tabSize)
	}
	row := max(0, min(v.Top+dy, v.Doc.Buffer.LineCount()-1))
	col := max(0, x-r.X-gutter+v.Left)
	return v.Doc.Buffer.LineStart(row) + text.Offset(v.Doc.Buffer.Line(row), col, tabSize)
}
func (a *App) panelMouse(e *tcell.EventMouse, fresh bool, wheel int, previous tcell.ButtonMask) {
	a.panelPaneMouse(a.activePanelPane(), e, fresh, wheel, previous)
}
func (a *App) panelPaneMouse(p *pane, e *tcell.EventMouse, fresh bool, wheel int, previous tcell.ButtonMask) {
	_, y := e.Position()
	if p != nil && p.Kind == paneTerminal {
		a.terminalPaneMouse(p, e, fresh, wheel, previous)
		return
	}
	if p != nil && p.Kind == paneProblems {
		if wheel != 0 {
			a.problemTop = max(0, a.problemTop+wheel)
		}
		if fresh {
			a.setActivePane(p)
			i := y - p.BodyRect.Y + a.problemTop
			probs := a.problems()
			if i >= 0 && i < len(probs) {
				a.problemSelected = i
			}
			if a.copyMode {
				x, _ := e.Position()
				a.startSurfaceSelect(copyBoxProblems, p.ID, nil, nil, 0, x, y, e.Modifiers())
				return
			}
			if i >= 0 && i < len(probs) {
				probs[i].Action()
			}
		}
		return
	}
	switch a.panel {
	case "Terminal":
		a.terminalMouse(e, fresh, wheel, previous)
	case "Problems":
		if wheel != 0 {
			a.problemTop = max(0, a.problemTop+wheel)
		}
		if fresh {
			a.focus = "problems"
			i := y - a.panelRect.Y + a.problemTop
			probs := a.problems()
			if i >= 0 && i < len(probs) {
				a.problemSelected = i
				probs[i].Action()
			}
		}
	}
}
func (a *App) reveal() {
	if a.focus != "editor" || a.view() == nil {
		return
	}
	v := a.view()
	b := v.Doc.Buffer
	oldTop, oldSubRow, oldLeft := v.Top, v.TopSubRow, v.Left
	ed := a.activeEditorPane()
	area := a.rects[a.active]
	sbW := a.editorScrollbarWidth(a.active)
	if ed != nil && ed.BodyRect.W > 0 {
		area = ed.BodyRect
		sbW = a.editorScrollbarWidthForPane(ed)
	}
	h := max(1, area.H)
	wrapW := max(1, area.W-a.gutter(v)-sbW)
	w := max(4, wrapW)
	tabSize := a.docTabSize(v.Doc)
	dispCfg := editor.DisplayConfig{
		WrapWidth: wrapW,
		TabSize:   tabSize,
		Wrap:      a.cfg.WordWrap == "on",
		Folds:     &v.Folds,
		Inlays:    a.inlayProviderForDoc(v.Doc),
	}
	v.Top, v.TopSubRow = editor.RevealDisplayCursor(b, v.Head(), v.Top, v.TopSubRow, h, dispCfg)
	// Compensate top margin when Sticky Scroll headers overlay the cursor row.
	if ed != nil && a.cfg.StickyScrollEnabled() && area.H >= stickyScrollMinBodyHeight {
		curRow, curByte := b.Position(v.Head())
		for iter := 0; iter < 2; iter++ {
			stickyH := a.stickyLineCountAt(ed, v, dispCfg)
			if stickyH <= 0 {
				break
			}
			probeRows := editor.BuildVisibleRowsInto(nil, editor.ViewportRequest{
				Buffer:     b,
				TopLogical: v.Top,
				TopSubRow:  v.TopSubRow,
				Height:     stickyH + 1,
				Config:     dispCfg,
			})
			cursorDY := -1
			for dy, dr := range probeRows {
				if dr.Kind != editor.DisplayRowBuffer || dr.LogicalRow != curRow {
					continue
				}
				hasNextCont := dy+1 < len(probeRows) && probeRows[dy+1].Kind == editor.DisplayRowBuffer && probeRows[dy+1].LogicalRow == curRow && probeRows[dy+1].Continuation
				if curByte >= dr.StartByte && (curByte < dr.EndByte || (!hasNextCont && curByte <= dr.EndByte)) {
					cursorDY = dy
					break
				}
			}
			if cursorDY < 0 || cursorDY >= stickyH {
				break
			}
			nextTop, nextSub := editor.ScrollByDisplayRows(b, v.Top, v.TopSubRow, -(stickyH - cursorDY), dispCfg)
			if nextTop == v.Top && nextSub == v.TopSubRow {
				break
			}
			v.Top, v.TopSubRow = nextTop, nextSub
		}
	}
	if a.cfg.WordWrap == "on" {
		v.Left = 0
	} else {
		r, c := b.Position(v.Head())
		line := b.Line(r)
		dr := editor.DisplayRow{
			Kind:       editor.DisplayRowBuffer,
			LogicalRow: r,
			StartByte:  0,
			EndByte:    len(line),
			Inlays:     dispCfg.ClampedInlaysAt(line, r),
		}
		column := editor.VisualColForOffset(line, dr, c, tabSize)
		if column < v.Left {
			v.Left = column
		}
		if column >= v.Left+w {
			v.Left = column - w + 1
		}
	}
	v.Top = max(0, v.Top)
	v.TopSubRow = max(0, v.TopSubRow)
	v.Left = max(0, v.Left)
	if preview := a.pluginPreview(); preview != nil && preview.StaticBuffer == nil && preview.Outcome.doc == v.Doc {
		if v.Top != oldTop || v.TopSubRow != oldSubRow || (v.Left != oldLeft && !preview.Reading) {
			a.syncMarkdownPreviewFromEditor(preview, true)
		} else {
			a.syncMarkdownPreviewCursor(preview)
		}
	}
}
func (a *App) gutter(v *editor.View) int { return len(strconv.Itoa(v.Doc.Buffer.LineCount())) + 2 }
