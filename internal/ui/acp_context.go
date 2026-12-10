package ui

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"sunbook/internal/acp"
	"sunbook/internal/agent/skills"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

const (
	acpMaxContextFileBytes  = 128 * 1024
	acpMaxContextDiags      = 50
	acpTruncatedWindowLines = 200
)

// activeACPChips returns the live list of transparent context chips that will be
// attached to the next prompt sent from the ACP composer.
func (a *App) activeACPChips() []acpContextChip {
	st := a.ensureACP()
	var chips []acpContextChip
	v := a.view()
	if st.attachActiveFile && v != nil && v.Doc != nil && v.Doc.Path != "" {
		lbl := filepath.Base(v.Doc.Path)
		if v.Doc.Dirty() {
			lbl += "*"
		}
		chips = append(chips, acpContextChip{
			Kind:  "file",
			Path:  v.Doc.Path,
			Label: "file:" + lbl,
		})
	}
	if st.attachSelection && v != nil && v.Doc != nil && v.Doc.Buffer != nil {
		if selLabel := selectionChipLabel(v); selLabel != "" {
			chips = append(chips, acpContextChip{
				Kind:  "selection",
				Path:  v.Doc.Path,
				Label: selLabel,
			})
		}
	}
	if st.attachDiagnostics {
		errs, warns := a.diagnosticCounts()
		total := a.totalDiagnosticCount()
		if total > 0 {
			lbl := fmt.Sprintf("diag:%dE/%dW", errs, warns)
			if errs+warns == 0 {
				lbl = fmt.Sprintf("diag:%d", total)
			}
			chips = append(chips, acpContextChip{
				Kind:  "diagnostics",
				Label: lbl,
			})
		}
	}
	for _, pinned := range st.pinnedChips {
		dup := false
		for _, c := range chips {
			if c.Kind == pinned.Kind && c.Path == pinned.Path && c.SkillID == pinned.SkillID && c.ServerID == pinned.ServerID {
				dup = true
				break
			}
		}
		if !dup {
			chips = append(chips, pinned)
		}
	}
	return chips
}

func selectionChipLabel(v *editor.View) string {
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return ""
	}
	for _, s := range v.Selections {
		if s.Anchor != s.Head {
			lo, hi := min(s.Anchor, s.Head), max(s.Anchor, s.Head)
			r1, _ := v.Doc.Buffer.Position(lo)
			r2, _ := v.Doc.Buffer.Position(hi)
			if r1 == r2 {
				return fmt.Sprintf("sel:L%d", r1+1)
			}
			return fmt.Sprintf("sel:L%d-%d", r1+1, r2+1)
		}
	}
	return ""
}

// collectACPContextBlocks builds MCP/ACP-compatible ContentBlock payloads from
// the user prompt and active editor context (active file, multi-selections,
// diagnostics, workspace root, and pinned @file chips).
func (a *App) collectACPContextBlocks(userPrompt string, embeddedContextSupported bool) ([]acp.ContentBlock, []string) {
	chips := a.activeACPChips()
	var blocks []acp.ContentBlock
	var labels []string

	// Workspace header context so the agent always knows root, OS, & remote host context.
	ws := a.workspace()
	effRoot := a.root
	if lane := a.laneForACPState(a.acp); lane != nil {
		effRoot = lane.effectiveRoot(a.root)
	}
	var meta strings.Builder
	meta.WriteString("Workspace root: ")
	meta.WriteString(effRoot)
	if t := ws.Target(); t.IsRemote {
		meta.WriteString(" (Remote SSH: " + t.Authority())
		if t.OS != "" {
			meta.WriteString(", OS: " + t.OS)
		}
		meta.WriteString(")")
	} else {
		meta.WriteString(" (OS: " + runtime.GOOS + ")")
	}
	blocks = append(blocks, acp.ContentBlock{Type: "text", Text: meta.String()})

	v := a.view()
	for _, chip := range chips {
		labels = append(labels, chip.Label)
		switch chip.Kind {
		case "file":
			if blk, ok := a.buildFileContextBlock(chip.Path, embeddedContextSupported, chip.Pinned); ok {
				blocks = append(blocks, blk)
			}
		case "selection":
			if v != nil && v.Doc != nil && v.Doc.Buffer != nil {
				if blk, ok := a.buildSelectionContextBlock(v); ok {
					blocks = append(blocks, blk)
				}
			}
		case "diagnostics":
			if blk, ok := a.buildDiagnosticsContextBlock(); ok {
				blocks = append(blocks, blk)
			}
		case "skill":
			if blk, ok := a.buildSkillContextBlock(chip.SkillID); ok {
				blocks = append(blocks, blk)
			}
		case "mcp_resource":
			if blk, ok := a.buildMCPResourceContextBlock(chip.ServerID, chip.Path); ok {
				blocks = append(blocks, blk)
			}
		}
	}

	blocks = append(blocks, acp.ContentBlock{
		Type: "text",
		Text: userPrompt,
	})
	return blocks, labels
}

func (a *App) buildFileContextBlock(absPath string, embedded, preferLink bool) (acp.ContentBlock, bool) {
	if absPath == "" {
		return acp.ContentBlock{}, false
	}
	var (
		content   string
		dirty     bool
		cursorRow int
		found     bool
	)
	for _, d := range a.docs {
		if d != nil && d.Buffer != nil && sameCanonicalPath(d.Path, absPath) {
			content = d.Buffer.String()
			dirty = d.Dirty()
			if v := a.view(); v != nil && v.Doc == d {
				cursorRow, _ = d.Buffer.Position(v.Head())
			}
			found = true
			break
		}
	}
	if !found {
		if _, data, exists, _, err := a.workspace().FileStore().OpenData(absPath); err == nil && exists {
			content = strings.ReplaceAll(string(data), "\r\n", "\n")
			found = true
		}
	}
	if !found {
		return acp.ContentBlock{}, false
	}

	rel := a.workspaceRelPath(absPath)
	truncated := false
	if len(content) > acpMaxContextFileBytes {
		lines := strings.Split(content, "\n")
		lo := max(0, cursorRow-acpTruncatedWindowLines)
		hi := min(len(lines), cursorRow+acpTruncatedWindowLines)
		content = fmt.Sprintf("// [truncated around line %d; showing lines %d-%d of %d]\n%s",
			cursorRow+1, lo+1, hi, len(lines), strings.Join(lines[lo:hi], "\n"))
		truncated = true
	}

	// For unmodified @mentioned files, prefer a lightweight resource_link when the
	// agent supports fs/read_text_file to conserve prompt tokens.
	if preferLink && !dirty && !truncated && a.acp != nil && a.acp.agentCfg.FSEnabled() {
		return acp.ContentBlock{
			Type:        "resource_link",
			URI:         lsp.URI(absPath),
			Name:        rel,
			Description: "Workspace file",
		}, true
	}
	if embedded {
		uri := lsp.URI(absPath)
		textPayload := content
		if dirty {
			textPayload = "// [unsaved buffer]\n" + content
		}
		return acp.ContentBlock{
			Type: "resource",
			Resource: &acp.EmbeddedResource{
				URI:      uri,
				MimeType: "text/plain",
				Text:     textPayload,
			},
		}, true
	}
	statusTag := ""
	if dirty {
		statusTag = " [unsaved buffer]"
	}
	return acp.ContentBlock{
		Type: "text",
		Text: fmt.Sprintf("File: %s%s\n```\n%s\n```", rel, statusTag, content),
	}, true
}

func (a *App) buildSelectionContextBlock(v *editor.View) (acp.ContentBlock, bool) {
	b := v.Doc.Buffer
	rel := a.workspaceRelPath(v.Doc.Path)
	var sb strings.Builder
	count := 0
	for _, sel := range v.Selections {
		if sel.Anchor == sel.Head {
			continue
		}
		lo, hi := min(sel.Anchor, sel.Head), max(sel.Anchor, sel.Head)
		r1, c1 := b.Position(lo)
		r2, c2 := b.Position(hi)
		snippet := b.Slice(lo, hi)
		if len(snippet) > 32*1024 {
			snippet = snippet[:text.Snap(snippet, 32*1024)] + "\n// [selection truncated]"
		}
		if count > 0 {
			sb.WriteByte('\n')
		}
		fmt.Fprintf(&sb, "Selection in %s (L%d:%d-L%d:%d):\n```\n%s\n```", rel, r1+1, c1+1, r2+1, c2+1, snippet)
		count++
	}
	if count == 0 {
		return acp.ContentBlock{}, false
	}
	return acp.ContentBlock{Type: "text", Text: sb.String()}, true
}

func (a *App) totalDiagnosticCount() int {
	total := 0
	for _, batch := range a.diagnostics {
		total += len(batch.Diagnostics)
	}
	return total
}

func (a *App) buildDiagnosticsContextBlock() (acp.ContentBlock, bool) {
	type diagEntry struct {
		path string
		diag lsp.Diagnostic
		sev  int
	}
	openByURI := make(map[string]*editor.Document, len(a.docs))
	for _, d := range a.docs {
		if d != nil && d.Path != "" {
			openByURI[lsp.URI(d.Path)] = d
		}
	}
	var all []diagEntry
	for uri, batch := range a.diagnostics {
		p := lsp.Path(uri)
		if p == "" {
			continue
		}
		rel := a.workspaceRelPath(p)
		if doc := openByURI[uri]; doc != nil && doc.Buffer != nil {
			if cached := a.cachedDiagnostics(doc); cached != nil && len(cached.spans) > 0 {
				for _, cd := range cached.spans {
					d := cd.diag
					r, c := doc.Buffer.Position(cd.start)
					d.Range.Start.Line = r
					d.Range.Start.Character = c
					all = append(all, diagEntry{
						path: rel,
						diag: d,
						sev:  normalizeSeverity(d.Severity),
					})
				}
				continue
			}
		}
		for _, d := range batch.Diagnostics {
			all = append(all, diagEntry{
				path: rel,
				diag: d,
				sev:  normalizeSeverity(d.Severity),
			})
		}
	}
	if len(all) == 0 {
		return acp.ContentBlock{}, false
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].sev != all[j].sev {
			return all[i].sev < all[j].sev
		}
		if all[i].path != all[j].path {
			return all[i].path < all[j].path
		}
		return all[i].diag.Range.Start.Line < all[j].diag.Range.Start.Line
	})
	if len(all) > acpMaxContextDiags {
		all = all[:acpMaxContextDiags]
	}
	sevName := func(s int) string {
		switch s {
		case 1:
			return "error"
		case 2:
			return "warning"
		case 3:
			return "info"
		default:
			return "hint"
		}
	}
	var sb strings.Builder
	sb.WriteString("Active LSP diagnostics:\n")
	for _, e := range all {
		src := e.diag.Source
		if src != "" {
			src = "[" + src + "] "
		}
		fmt.Fprintf(&sb, "- %s:%d:%d [%s] %s%s\n",
			e.path,
			e.diag.Range.Start.Line+1,
			e.diag.Range.Start.Character+1,
			sevName(e.sev),
			src,
			strings.TrimSpace(e.diag.Message),
		)
	}
	return acp.ContentBlock{Type: "text", Text: sb.String()}, true
}

func (a *App) buildSkillContextBlock(skillID string) (acp.ContentBlock, bool) {
	skillID = strings.TrimSpace(skillID)
	if skillID == "" {
		return acp.ContentBlock{}, false
	}
	if a.acp != nil && a.acp.nativeSession != nil {
		if loaded, err := a.acp.nativeSession.LoadSkillBody(a.ctx, skillID); err == nil {
			return acp.ContentBlock{
				Type: "text",
				Text: formatLoadedSkillContext(loaded.Skill.ID, string(loaded.Skill.Scope), loaded.Skill.SourceLabel, loaded.Skill.FilePath, loaded.Body),
			}, true
		}
	}
	for _, sk := range a.agentSkills() {
		if strings.EqualFold(sk.ID, skillID) && !sk.Disabled {
			if loaded, err := loadSkillForUI(a, sk); err == nil {
				return acp.ContentBlock{
					Type: "text",
					Text: formatLoadedSkillContext(loaded.Skill.ID, string(loaded.Skill.Scope), loaded.Skill.SourceLabel, loaded.Skill.FilePath, loaded.Body),
				}, true
			}
		}
	}
	return acp.ContentBlock{}, false
}

func loadSkillForUI(a *App, sk skills.Skill) (skills.LoadedSkill, error) {
	return skills.LoadBody(a.ctx, a.workspace(), sk)
}

func formatLoadedSkillContext(id, scope, source, path, body string) string {
	return fmt.Sprintf("<active_skill name=%q scope=%q source=%q path=%q>\n%s\n</active_skill>", id, scope, source, path, strings.TrimSpace(body))
}

func (a *App) buildMCPResourceContextBlock(serverID, uri string) (acp.ContentBlock, bool) {
	if a.acp == nil || a.acp.nativeSession == nil || serverID == "" || uri == "" {
		return acp.ContentBlock{}, false
	}
	content, mime, err := a.acp.nativeSession.ReadMCPResource(a.ctx, serverID, uri)
	if err != nil || strings.TrimSpace(content) == "" {
		return acp.ContentBlock{}, false
	}
	if len(content) > acpMaxContextFileBytes {
		content = content[:text.Snap(content, acpMaxContextFileBytes)] + "\n// [MCP resource truncated]"
	}
	return acp.ContentBlock{
		Type: "text",
		Text: fmt.Sprintf("<mcp_resource server=%q uri=%q mime=%q>\n%s\n</mcp_resource>", serverID, uri, mime, content),
	}, true
}

func (a *App) workspaceRelPath(absPath string) string {
	if absPath == "" {
		return ""
	}
	if a.root != "" {
		if rel, err := filepath.Rel(a.root, absPath); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return absPath
}

// --- @mention and /slash autocomplete inside ACP composer ---

func (a *App) updateACPMentionState() {
	st := a.ensureACP()
	if st.inputCursor < 0 || st.inputCursor > len(st.input) {
		st.mentionOpen = false
		return
	}
	prefix := st.input[:st.inputCursor]
	// Find the start of the active token after whitespace.
	tokenStart := strings.LastIndexAny(prefix, " \t\n") + 1
	token := prefix[tokenStart:]
	if len(token) == 0 || (token[0] != '@' && token[0] != '/') {
		st.mentionOpen = false
		return
	}
	if token[0] == '/' && tokenStart != 0 {
		// Slash commands only trigger at the start of the prompt.
		st.mentionOpen = false
		return
	}
	st.mentionTrigger = token[0]
	st.mentionStart = tokenStart
	st.mentionQuery = strings.ToLower(token[1:])
	st.mentionItems = a.buildACPMentionItems(st.mentionTrigger, st.mentionQuery)
	st.mentionOpen = len(st.mentionItems) > 0
	if st.mentionSelected >= len(st.mentionItems) {
		st.mentionSelected = max(0, len(st.mentionItems)-1)
	}
	if st.mentionTop > st.mentionSelected {
		st.mentionTop = st.mentionSelected
	}
}

func (a *App) buildACPMentionItems(trigger byte, query string) []acpMentionItem {
	st := a.ensureACP()
	var items []acpMentionItem
	if trigger == '/' {
		// 1. Agent / Harness slash commands + local UI shortcuts.
		seenCmd := make(map[string]bool)
		addCmd := func(name, desc string) {
			low := strings.ToLower(name)
			if seenCmd[low] {
				return
			}
			seenCmd[low] = true
			if query == "" || fuzzy(low, query) || fuzzy(strings.ToLower(desc), query) {
				items = append(items, acpMentionItem{
					Kind:   "slash",
					Badge:  "CMD",
					Label:  "/" + name,
					Detail: desc,
					Value:  "/" + name + " ",
				})
			}
		}
		for _, cmd := range st.availableCommands {
			addCmd(cmd.Name, cmd.Description)
		}
		if isNativeAgentID(st.agentID) {
			addCmd("history", "Open split-pane Session History browser")
			addCmd("config", "Open Native Agent Control Center")
			addCmd("skills", "Open or list workspace & user skills")
			addCmd("mcp", "Open or inspect MCP servers & tools")
		}
		// 2. Direct user-invocable skills (/<skill-id>).
		for _, sk := range a.agentSkills() {
			if sk.Disabled || !sk.UserInvocable || seenCmd[strings.ToLower(sk.ID)] {
				continue
			}
			if query == "" || fuzzy(strings.ToLower(sk.ID), query) || fuzzy(strings.ToLower(sk.Description), query) {
				items = append(items, acpMentionItem{
					Kind:   "slash",
					Badge:  "SKILL",
					Label:  "/" + sk.ID,
					Detail: "[" + sk.ScopeTag() + "] " + sk.Description,
					Value:  "/" + sk.ID + " ",
				})
			}
		}
		// 3. Connected MCP prompt templates (/mcp:<server>:<prompt>).
		if st.nativeSession != nil {
			for _, prm := range st.nativeSession.MCPPrompts() {
				key := "mcp:" + prm.ServerID + ":" + prm.Name
				if query == "" || fuzzy(strings.ToLower(key), query) || fuzzy(strings.ToLower(prm.Description), query) {
					detail := prm.Description
					if detail == "" {
						detail = "MCP prompt from " + prm.ServerID
					}
					items = append(items, acpMentionItem{
						Kind:     "mcp_prompt",
						Badge:    "PROMPT",
						Label:    "/" + key,
						Detail:   detail,
						Value:    "/" + key + " ",
						ServerID: prm.ServerID,
					})
				}
			}
		}
		if query != "" && len(items) > 1 {
			slashRank := func(it acpMentionItem) int {
				low := strings.ToLower(strings.TrimPrefix(it.Label, "/"))
				switch {
				case low == query:
					return 0
				case strings.HasPrefix(low, query):
					return 1
				case strings.Contains(low, query):
					return 2
				case fuzzy(low, query):
					return 3
				default:
					return 4
				}
			}
			sort.SliceStable(items, func(i, j int) bool {
				return slashRank(items[i]) < slashRank(items[j])
			})
		}
		if len(items) > 40 {
			items = items[:40]
		}
		return items
	}
	// '@' context mentions: built-ins first, then prioritize explicit prefix (@skill / @mcp),
	// otherwise open buffers & workspace files before skills and MCP resources.
	builtins := []acpMentionItem{
		{Kind: "selection", Badge: "CTX", Label: "@selection", Detail: "Attach active editor selection"},
		{Kind: "diagnostics", Badge: "CTX", Label: "@diagnostics", Detail: "Attach current LSP diagnostics"},
	}
	for _, b := range builtins {
		if query == "" || fuzzy(strings.ToLower(b.Label[1:]), query) {
			items = append(items, b)
		}
	}
	appendSkills := func() {
		for _, sk := range a.agentSkills() {
			if sk.Disabled || !sk.UserInvocable {
				continue
			}
			searchKey := "skill:" + strings.ToLower(sk.ID)
			if query == "" || fuzzy(searchKey, query) || fuzzy(strings.ToLower(sk.ID), query) || fuzzy(strings.ToLower(sk.Name), query) {
				items = append(items, acpMentionItem{
					Kind:   "skill",
					Badge:  "SKILL",
					Label:  "@skill:" + sk.ID,
					Detail: "[" + sk.ScopeTag() + "] " + sk.Description,
					Value:  sk.ID,
				})
			}
			if len(items) >= 32 {
				return
			}
		}
	}
	appendMCPResources := func() {
		if st.nativeSession == nil {
			return
		}
		for _, res := range st.nativeSession.MCPResources() {
			lbl := "@mcp:" + res.ServerID + "/" + res.URI
			if query == "" || fuzzy(strings.ToLower(lbl[1:]), query) || fuzzy(strings.ToLower(res.Name), query) {
				detail := res.Name
				if res.Description != "" {
					if detail != "" {
						detail += " — "
					}
					detail += res.Description
				}
				items = append(items, acpMentionItem{
					Kind:     "mcp_resource",
					Badge:    "MCP",
					Label:    lbl,
					Detail:   detail,
					Value:    res.URI,
					ServerID: res.ServerID,
				})
			}
			if len(items) >= 32 {
				return
			}
		}
	}
	appendFiles := func() {
		seen := make(map[string]bool)
		for _, d := range a.docs {
			if d == nil || d.Path == "" {
				continue
			}
			rel := a.workspaceRelPath(d.Path)
			if query == "" || fuzzy(strings.ToLower(rel), query) {
				seen[d.Path] = true
				items = append(items, acpMentionItem{
					Kind:   "file",
					Badge:  "FILE",
					Label:  "@" + filepath.Base(d.Path),
					Detail: rel + " (open)",
					Value:  d.Path,
				})
			}
			if len(items) >= 32 {
				return
			}
		}
		if !a.treeIndexReady {
			a.loadTreeIndex()
		}
		for _, p := range a.treeFiles.Paths {
			if seen[p] {
				continue
			}
			rel := a.workspaceRelPath(p)
			if query == "" || fuzzy(strings.ToLower(rel), query) {
				items = append(items, acpMentionItem{
					Kind:   "file",
					Badge:  "FILE",
					Label:  "@" + filepath.Base(p),
					Detail: rel,
					Value:  p,
				})
			}
			if len(items) >= 32 {
				return
			}
		}
	}
	switch {
	case strings.HasPrefix(query, "skill"):
		appendSkills()
		appendFiles()
		appendMCPResources()
	case strings.HasPrefix(query, "mcp"):
		appendMCPResources()
		appendFiles()
		appendSkills()
	default:
		appendFiles()
		appendSkills()
		appendMCPResources()
	}
	return items
}

func (a *App) acceptACPMention() bool {
	st := a.ensureACP()
	if !st.mentionOpen || st.mentionSelected < 0 || st.mentionSelected >= len(st.mentionItems) {
		return false
	}
	chosen := st.mentionItems[st.mentionSelected]
	before := st.input[:st.mentionStart]
	after := st.input[st.inputCursor:]
	switch chosen.Kind {
	case "slash", "mcp_prompt":
		st.input = before + chosen.Value + after
		st.inputCursor = len(before) + len(chosen.Value)
	case "selection":
		st.attachSelection = true
		st.input = before + after
		st.inputCursor = len(before)
	case "diagnostics":
		st.attachDiagnostics = true
		st.input = before + after
		st.inputCursor = len(before)
	case "skill":
		st.pinnedChips = append(st.pinnedChips, acpContextChip{
			Kind:    "skill",
			SkillID: chosen.Value,
			Label:   "skill:" + chosen.Value,
			Pinned:  true,
		})
		st.input = before + after
		st.inputCursor = len(before)
	case "mcp_resource":
		shortURI := chosen.Value
		if len(shortURI) > 22 {
			shortURI = shortURI[:21] + "…"
		}
		st.pinnedChips = append(st.pinnedChips, acpContextChip{
			Kind:     "mcp_resource",
			ServerID: chosen.ServerID,
			Path:     chosen.Value,
			Label:    "mcp:" + chosen.ServerID + ":" + shortURI,
			Pinned:   true,
		})
		st.input = before + after
		st.inputCursor = len(before)
	case "file":
		st.pinnedChips = append(st.pinnedChips, acpContextChip{
			Kind:   "file",
			Path:   chosen.Value,
			Label:  "file:" + filepath.Base(chosen.Value),
			Pinned: true,
		})
		st.input = before + after
		st.inputCursor = len(before)
	}
	st.mentionOpen = false
	a.invalidate()
	return true
}
