package ui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/plugin"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

const (
	inlineCompletionPollInterval = 150 * time.Millisecond
	inlineCompletionMaxWait      = 12 * time.Second
	inlineCompletionMaxWaitLimit = 62 * time.Second
)

// inlineCompletionWaitBudget returns the host polling budget for a single
// inline completion request. By convention (documented in docs/plugins.md), if
// the provider's manifest explicitly declares an integer "timeout-seconds"
// setting, the host aligns its wait budget to (timeout-seconds + 2s), clamped
// to [12s, 62s]. Plugins that do not declare that setting always use 12s.
func inlineCompletionWaitBudget(manifest plugin.Manifest, settings map[string]any) time.Duration {
	var field *plugin.Setting
	for i := range manifest.Settings {
		if manifest.Settings[i].ID == "timeout-seconds" && manifest.Settings[i].Type == "integer" {
			field = &manifest.Settings[i]
			break
		}
	}
	if field == nil {
		return inlineCompletionMaxWait
	}
	raw := field.Default
	if settings != nil {
		if v, ok := settings[field.ID]; ok {
			raw = v
		}
	}
	checked, err := field.Validate(raw)
	if err != nil {
		checked, err = field.Validate(field.Default)
		if err != nil {
			return inlineCompletionMaxWait
		}
	}
	sec, ok := checked.(int)
	if !ok || sec <= 0 {
		return inlineCompletionMaxWait
	}
	budget := time.Duration(sec)*time.Second + 2*time.Second
	if budget < inlineCompletionMaxWait {
		return inlineCompletionMaxWait
	}
	if budget > inlineCompletionMaxWaitLimit {
		return inlineCompletionMaxWaitLimit
	}
	return budget
}

var defaultInlineCompletionExcludes = []string{
	".env",
	".env.*",
	"*.pem",
	"*.key",
	"id_rsa",
	"id_rsa.*",
	"id_ed25519",
	"id_ed25519.*",
	"*secret*",
	"*credentials*",
	"*.plugin-settings.json",
}

type ghostVirtualSpan struct {
	Active             bool
	CursorDY           int
	CursorOffset       int
	CursorRowCols      []int
	CursorRowEndOffset int
	StartDY            int
	Count              int
	LastVirtualDY      int
	LastRowCols        []int
	LastRowEndOffset   int
}

type inlineCompletionState struct {
	Doc       *editor.Document
	Version   int
	Head      int
	PluginID  string
	RequestID uint64
	Items     []string
	Index     int
}

func (s *inlineCompletionState) currentText() string {
	if s == nil || len(s.Items) == 0 {
		return ""
	}
	idx := s.Index
	if idx < 0 || idx >= len(s.Items) {
		idx = 0
	}
	return s.Items[idx]
}

type inlineCompletionPending struct {
	PluginID   string
	Command    string
	Doc        *editor.Document
	Version    int
	Head       int
	RequestID  uint64
	Context    plugin.InlineCompletionContext
	StartedAt  time.Time
	WaitBudget time.Duration
	Manual     bool
}

func (a *App) inlineCompletionActive() bool {
	if a.modal != nil || a.focus != "editor" || a.completion != nil || a.snippetActive() || a.isActiveDocReadOnly() {
		return false
	}
	s := a.inlineCompletion
	v := a.view()
	if s == nil || v == nil || v.Doc != s.Doc || v.Doc.Buffer.Version != s.Version {
		return false
	}
	if len(v.Selections) != 1 || !v.Selections[0].Empty() || v.Head() != s.Head {
		return false
	}
	return s.currentText() != ""
}

func (a *App) inlineCompletionPendingActive() bool {
	if a.modal != nil || a.focus != "editor" || a.completion != nil || a.snippetActive() || a.isActiveDocReadOnly() {
		return false
	}
	p := a.inlineCompletionPending
	v := a.view()
	if p == nil || v == nil || v.Doc != p.Doc || v.Doc.Buffer.Version != p.Version {
		return false
	}
	return len(v.Selections) == 1 && v.Selections[0].Empty() && v.Head() == p.Head
}

func (a *App) clearInlineCompletion() {
	changed := a.inlineCompletion != nil || a.inlineCompletionPending != nil
	a.inlineCompletion = nil
	a.inlineCompletionDue = zeroTime
	a.inlineCompletionPollDue = zeroTime
	a.inlineCompletionPending = nil
	a.inlineCompletionInFlight = false
	a.inlineCompletionInFlightReqID = 0
	a.ghostVirtual = [2]ghostVirtualSpan{}
	for _, p := range a.editorPanes() {
		p.GhostVirtual = ghostVirtualSpan{}
	}
	if changed {
		a.invalidate()
	}
}

func (a *App) inlineCompletionProviderFor(lang string) (plugin.Status, bool) {
	if a.plugins == nil && len(a.pluginStatuses) == 0 {
		return plugin.Status{}, false
	}
	preferred := a.cfg.InlineCompletionPlugin
	var fallback plugin.Status
	hasFallback := false
	for _, s := range a.pluginStatuses {
		if s.State != plugin.Ready && s.State != plugin.Busy {
			continue
		}
		m := s.Entry.Manifest
		if m.InlineCompletion == nil || !m.Allows(plugin.InlineCompletion) {
			continue
		}
		if !m.InlineCompletion.SupportsLanguage(lang) {
			continue
		}
		if preferred != "" && m.ID == preferred {
			return s, true
		}
		if !hasFallback {
			fallback = s
			hasFallback = true
		}
	}
	return fallback, hasFallback
}

func (a *App) inlineCompletionProviders() []plugin.Status {
	var out []plugin.Status
	for _, s := range a.pluginStatuses {
		if s.State != plugin.Ready && s.State != plugin.Busy {
			continue
		}
		m := s.Entry.Manifest
		if m.InlineCompletion != nil && m.Allows(plugin.InlineCompletion) {
			out = append(out, s)
		}
	}
	return out
}

func isInlineCompletionExcluded(path string, extraPatterns []string) bool {
	if path == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(path))
	slash := strings.ToLower(filepath.ToSlash(path))
	matchPattern := func(pat string) bool {
		pat = strings.ToLower(strings.TrimSpace(pat))
		if pat == "" {
			return false
		}
		if ok, _ := filepath.Match(pat, base); ok {
			return true
		}
		if strings.Contains(pat, "/") {
			if ok, _ := filepath.Match(pat, slash); ok {
				return true
			}
		}
		return false
	}
	for _, pat := range defaultInlineCompletionExcludes {
		if matchPattern(pat) {
			return true
		}
	}
	for _, pat := range extraPatterns {
		if matchPattern(pat) {
			return true
		}
	}
	return false
}

func buildInlineCompletionContext(d *editor.Document, head int, cfg *plugin.InlineCompletionConfig, triggerKind string, reqID uint64) plugin.InlineCompletionContext {
	b := d.Buffer
	maxPrefix := cfg.EffectiveMaxPrefix()
	maxSuffix := cfg.EffectiveMaxSuffix()
	prefixStart := max(0, head-maxPrefix)
	if prefixStart > 0 {
		prefixStart = b.Next(prefixStart)
	}
	if prefixStart > head {
		prefixStart = head
	}
	suffixEnd := min(b.Len(), head+maxSuffix)
	if suffixEnd < b.Len() {
		suffixEnd = b.Prev(suffixEnd)
	}
	if suffixEnd < head {
		suffixEnd = head
	}
	row, col := b.Position(head)
	return plugin.InlineCompletionContext{
		Path:        d.Path,
		Language:    syntax.LanguageID(d.Path),
		Version:     b.Version,
		Line:        row,
		Column:      col,
		Prefix:      b.Slice(prefixStart, head),
		Suffix:      b.Slice(head, suffixEnd),
		TriggerKind: triggerKind,
		RequestID:   reqID,
	}
}

func (a *App) effectiveInlineDebounce(cfg *plugin.InlineCompletionConfig) time.Duration {
	if a.cfg.InlineCompletionDebounceMs >= 150 && a.cfg.InlineCompletionDebounceMs <= 3000 {
		return time.Duration(a.cfg.InlineCompletionDebounceMs) * time.Millisecond
	}
	return cfg.EffectiveDebounce()
}

func (a *App) scheduleInlineCompletion() {
	if a.focus != "editor" || a.modal != nil || a.snippetActive() || a.isActiveDocReadOnly() || a.comparing() || a.view() == nil {
		return
	}
	if !a.cfg.InlineCompletionEnabled() {
		return
	}
	v := a.view()
	if len(v.Selections) != 1 || !v.Selections[0].Empty() {
		return
	}
	d := v.Doc
	if d == nil || d.Buffer == nil || d.Buffer.Len() == 0 {
		return
	}
	if isInlineCompletionExcluded(d.Path, a.cfg.InlineCompletionExclude) {
		return
	}
	lang := syntax.LanguageID(d.Path)
	provider, ok := a.inlineCompletionProviderFor(lang)
	if !ok {
		return
	}
	delay := a.effectiveInlineDebounce(provider.Entry.Manifest.InlineCompletion)
	a.inlineCompletionDue = time.Now().Add(delay)
}

func (a *App) triggerInlineCompletion(manual bool) {
	if a.focus != "editor" || a.modal != nil || a.comparing() || a.view() == nil {
		return
	}
	if a.isActiveDocReadOnly() {
		if manual {
			a.requireEditorWritable()
		}
		return
	}
	if !manual && !a.cfg.InlineCompletionEnabled() {
		return
	}
	if !manual && (a.completion != nil || a.snippetActive()) {
		return
	}
	v := a.view()
	if len(v.Selections) != 1 || !v.Selections[0].Empty() {
		return
	}
	d := v.Doc
	if d == nil || d.Buffer == nil {
		return
	}
	if isInlineCompletionExcluded(d.Path, a.cfg.InlineCompletionExclude) {
		if manual {
			a.notify("Inline completion skipped for excluded/sensitive file")
		}
		return
	}
	lang := syntax.LanguageID(d.Path)
	provider, ok := a.inlineCompletionProviderFor(lang)
	if !ok {
		if manual {
			a.notify("No enabled inline completion plugin for this file; install or enable one in Plugins")
		}
		return
	}
	if a.plugins == nil {
		return
	}
	head := v.Head()
	version := d.Buffer.Version
	a.inlineCompletionReqID++
	reqID := a.inlineCompletionReqID
	triggerKind := "auto"
	if manual {
		triggerKind = "manual"
	}
	icCfg := provider.Entry.Manifest.InlineCompletion
	ctxPayload := buildInlineCompletionContext(d, head, icCfg, triggerKind, reqID)
	pending := &inlineCompletionPending{
		PluginID:   provider.Entry.Manifest.ID,
		Command:    icCfg.Command,
		Doc:        d,
		Version:    version,
		Head:       head,
		RequestID:  reqID,
		Context:    ctxPayload,
		StartedAt:  time.Now(),
		WaitBudget: inlineCompletionWaitBudget(provider.Entry.Manifest, a.effectivePluginSettings(provider.Entry.Manifest.ID)),
		Manual:     manual,
	}
	a.inlineCompletionDue = zeroTime
	a.inlineCompletionPollDue = zeroTime
	a.inlineCompletionPending = pending
	a.invalidate()
	a.dispatchInlineCompletionPoll(pending)
}

func (a *App) dispatchInlineCompletionPoll(pending *inlineCompletionPending) {
	if pending == nil || a.plugins == nil || a.inlineCompletionInFlight {
		return
	}
	waitBudget := pending.WaitBudget
	if waitBudget <= 0 {
		waitBudget = inlineCompletionMaxWait
	}
	if time.Since(pending.StartedAt) > waitBudget {
		if pending.Manual {
			a.notify("Inline completion timed out")
		}
		a.inlineCompletionPending = nil
		a.inlineCompletionPollDue = zeroTime
		a.invalidate()
		return
	}
	settings := a.effectivePluginSettings(pending.PluginID)
	var manifest plugin.Manifest
	for _, s := range a.pluginStatuses {
		if s.Entry.Manifest.ID == pending.PluginID {
			manifest = s.Entry.Manifest
			break
		}
	}
	a.inlineCompletionInFlight = true
	reqID := pending.RequestID
	a.inlineCompletionInFlightReqID = reqID
	pluginID := pending.PluginID
	cmd := pending.Command
	reqCtx := pending.Context
	ws := a.workspace()
	wsGen := a.workspaceGen
	wsCtx := a.workspaceContextForPlugin()
	go func() {
		resolvedSettings := settings
		if len(manifest.Settings) > 0 {
			if r, rErr := manifest.ResolveSettings(settings); rErr == nil {
				resolvedSettings = r
			}
		}
		proxyURL := a.resolvePluginNetworkProxy(a.ctx, ws, manifest, resolvedSettings)
		res, err := a.plugins.InvokeInlineCompletionWithContext(a.ctx, pluginID, plugin.Invocation{
			Command:          cmd,
			Settings:         settings,
			Workspace:        wsCtx,
			InlineCompletion: &reqCtx,
			NetworkProxy:     proxyURL,
		})
		a.postQuiet(func() {
			if a.inlineCompletionInFlightReqID == reqID {
				a.inlineCompletionInFlight = false
				a.inlineCompletionInFlightReqID = 0
			}
			cur := a.inlineCompletionPending
			if cur == nil || cur.RequestID != reqID {
				return
			}
			if a.workspaceGen != wsGen {
				a.inlineCompletionPending = nil
				a.inlineCompletionPollDue = zeroTime
				a.invalidate()
				return
			}
			v := a.view()
			if v == nil || v.Doc != cur.Doc || v.Doc.Buffer.Version != cur.Version || v.Head() != cur.Head || a.focus != "editor" || a.modal != nil || a.isActiveDocReadOnly() {
				a.inlineCompletionPending = nil
				a.inlineCompletionPollDue = zeroTime
				a.invalidate()
				return
			}
			if errors.Is(err, plugin.ErrPluginBusy) {
				a.inlineCompletionPollDue = time.Now().Add(inlineCompletionPollInterval)
				return
			}
			if err != nil {
				a.inlineCompletionPending = nil
				a.inlineCompletionPollDue = zeroTime
				a.invalidate()
				if cur.Manual {
					a.notify("Inline completion: " + err.Error())
				}
				return
			}
			if res.Pending {
				a.inlineCompletionPollDue = time.Now().Add(inlineCompletionPollInterval)
				return
			}
			a.inlineCompletionPending = nil
			a.inlineCompletionPollDue = zeroTime
			if res.InlineCompletion == nil || len(res.InlineCompletion.Items) == 0 {
				a.invalidate()
				if cur.Manual {
					a.notify("No inline completion suggested")
				}
				return
			}
			items := make([]string, 0, len(res.InlineCompletion.Items))
			for _, it := range res.InlineCompletion.Items {
				if it.Text != "" {
					items = append(items, it.Text)
				}
			}
			if len(items) == 0 {
				a.invalidate()
				if cur.Manual {
					a.notify("No inline completion suggested")
				}
				return
			}
			a.inlineCompletion = &inlineCompletionState{
				Doc:       cur.Doc,
				Version:   cur.Version,
				Head:      cur.Head,
				PluginID:  cur.PluginID,
				RequestID: cur.RequestID,
				Items:     items,
				Index:     0,
			}
			a.invalidate()
		})
	}()
}

func (a *App) nextInlineCompletionWake() time.Time {
	var due time.Time
	add := func(t time.Time) {
		if !t.IsZero() && (due.IsZero() || t.Before(due)) {
			due = t
		}
	}
	add(a.inlineCompletionDue)
	if a.inlineCompletionPending != nil && !a.inlineCompletionInFlight {
		add(a.inlineCompletionPollDue)
	}
	return due
}

func (a *App) runScheduledInlineCompletion(now time.Time) {
	if !a.inlineCompletionDue.IsZero() && !now.Before(a.inlineCompletionDue) {
		a.inlineCompletionDue = zeroTime
		a.triggerInlineCompletion(false)
	}
	if a.inlineCompletionPending != nil && !a.inlineCompletionInFlight && !a.inlineCompletionPollDue.IsZero() && !now.Before(a.inlineCompletionPollDue) {
		a.inlineCompletionPollDue = zeroTime
		a.dispatchInlineCompletionPoll(a.inlineCompletionPending)
	}
}

func trimInlineCandidatesByPrefix(items []string, selectedIdx int, prefix string) ([]string, int, bool) {
	if prefix == "" || len(items) == 0 {
		return nil, 0, false
	}
	if selectedIdx < 0 || selectedIdx >= len(items) {
		selectedIdx = 0
	}
	kept := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	nextIndex := 0
	foundSelected := false
	for i, item := range items {
		if !strings.HasPrefix(item, prefix) {
			continue
		}
		rest := item[len(prefix):]
		if rest == "" {
			if i == selectedIdx {
				return nil, 0, true
			}
			continue
		}
		if seen[rest] {
			continue
		}
		seen[rest] = true
		if i == selectedIdx {
			nextIndex = len(kept)
			foundSelected = true
		}
		kept = append(kept, rest)
	}
	if !foundSelected {
		nextIndex = 0
	}
	return kept, nextIndex, false
}

// handleInlineCompletionAfterType advances active ghost text in-place when the
// user types a matching prefix (zero flicker, zero re-request), trimming all
// matching candidates, dropping non-matching ones, and preserving selection.
func (a *App) handleInlineCompletionAfterType(typed string) {
	if a.focus != "editor" || a.modal != nil || a.view() == nil || a.isActiveDocReadOnly() {
		a.clearInlineCompletion()
		return
	}
	v := a.view()
	if len(v.Selections) != 1 || !v.Selections[0].Empty() {
		a.clearInlineCompletion()
		return
	}
	s := a.inlineCompletion
	if s != nil && s.Doc == v.Doc && typed != "" && v.Head() == s.Head+len(typed) {
		kept, nextIdx, completedSelected := trimInlineCandidatesByPrefix(s.Items, s.Index, typed)
		if completedSelected {
			a.clearInlineCompletion()
		} else if len(kept) > 0 {
			s.Items = kept
			s.Index = nextIdx
			s.Version = v.Doc.Buffer.Version
			s.Head = v.Head()
			a.invalidate()
			return
		} else {
			a.clearInlineCompletion()
		}
	} else {
		a.clearInlineCompletion()
	}
	if a.completion == nil {
		a.scheduleInlineCompletion()
	}
}

func (a *App) handleInlineCompletionKey(name string) bool {
	if !a.inlineCompletionActive() {
		return false
	}
	switch name {
	case "tab":
		return a.acceptInlineCompletion()
	case "ctrl+right", "alt+right":
		return a.acceptInlineCompletionWord()
	case "escape":
		a.clearInlineCompletion()
		return true
	case "alt+n":
		if len(a.inlineCompletion.Items) > 1 {
			a.cycleInlineCompletion(1)
			return true
		}
	case "alt+p":
		if len(a.inlineCompletion.Items) > 1 {
			a.cycleInlineCompletion(-1)
			return true
		}
	}
	return false
}

func (a *App) acceptInlineCompletion() bool {
	if !a.inlineCompletionActive() {
		return false
	}
	if a.requireEditorWritable() {
		return true
	}
	s := a.inlineCompletion
	txt := s.currentText()
	head := s.Head
	a.clearInlineCompletion()
	if !a.apply([]text.Edit{{Start: head, End: head, Text: txt}}) {
		return false
	}
	a.view().Set(head+len(txt), false)
	a.reveal()
	return true
}

func nextInlineWordChunk(s string) string {
	if s == "" {
		return ""
	}
	i := 0
	// Consume leading spaces/tabs on the current line.
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i >= len(s) {
		return s
	}
	// If the next rune is a newline, take leading spaces + newline (and indent of next line).
	if s[i] == '\n' {
		i++
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		return s[:i]
	}
	r, sz := utf8.DecodeRuneInString(s[i:])
	if isIdentContinueRune(r) {
		i += sz
		for i < len(s) {
			r2, sz2 := utf8.DecodeRuneInString(s[i:])
			if !isIdentContinueRune(r2) {
				break
			}
			i += sz2
		}
		return s[:i]
	}
	// Non-identifier punctuation/operator run (e.g. "==", ":=", "(", ".").
	i += sz
	for i < len(s) {
		r2, sz2 := utf8.DecodeRuneInString(s[i:])
		if r2 == '\n' || unicode.IsSpace(r2) || isIdentContinueRune(r2) {
			break
		}
		i += sz2
	}
	return s[:i]
}

func (a *App) acceptInlineCompletionWord() bool {
	if !a.inlineCompletionActive() {
		return false
	}
	if a.requireEditorWritable() {
		return true
	}
	s := a.inlineCompletion
	cur := s.currentText()
	chunk := nextInlineWordChunk(cur)
	if chunk == "" {
		return false
	}
	if chunk == cur {
		return a.acceptInlineCompletion()
	}
	head := s.Head
	kept, nextIdx, _ := trimInlineCandidatesByPrefix(s.Items, s.Index, chunk)
	doc := s.Doc
	pluginID := s.PluginID
	reqID := s.RequestID
	a.clearInlineCompletion()
	if !a.apply([]text.Edit{{Start: head, End: head, Text: chunk}}) {
		return false
	}
	newHead := head + len(chunk)
	a.view().Set(newHead, false)
	if len(kept) > 0 {
		a.inlineCompletion = &inlineCompletionState{
			Doc:       doc,
			Version:   doc.Buffer.Version,
			Head:      newHead,
			PluginID:  pluginID,
			RequestID: reqID,
			Items:     kept,
			Index:     nextIdx,
		}
	}
	a.reveal()
	a.invalidate()
	return true
}

func (a *App) cycleInlineCompletion(delta int) {
	if !a.inlineCompletionActive() || len(a.inlineCompletion.Items) <= 1 {
		return
	}
	n := len(a.inlineCompletion.Items)
	a.inlineCompletion.Index = (a.inlineCompletion.Index + delta%n + n) % n
	a.invalidate()
}

func (a *App) activeGhostLinesFor(group int) ([]string, bool) {
	if group != a.active || !a.inlineCompletionActive() {
		return nil, false
	}
	txt := a.inlineCompletion.currentText()
	if txt == "" {
		return nil, false
	}
	return strings.Split(txt, "\n"), true
}

func (a *App) activeGhostLinesForPane(p *pane) ([]string, bool) {
	if p == nil || p.ID != a.activeEditorID || !a.inlineCompletionActive() {
		return nil, false
	}
	txt := a.inlineCompletion.currentText()
	if txt == "" {
		return nil, false
	}
	return strings.Split(txt, "\n"), true
}

func (a *App) inlineGhostStyle(base tcell.Style) tcell.Style {
	fg := a.colors.muted
	if !a.usesTerminalPalette() {
		fg = mix(a.colors.muted, a.base.GetBackground(), 20)
	}
	return styleInlineGhostText(base.Foreground(fg), a.fontDisplay())
}

func (a *App) inlineCompletionStatusHint() string {
	if a.inlineCompletionActive() {
		if len(a.inlineCompletion.Items) > 1 {
			return fmt.Sprintf("Ghost %d/%d · Tab accept · Ctrl+→ word · Alt+N/P · Esc", a.inlineCompletion.Index+1, len(a.inlineCompletion.Items))
		}
		return "Tab accept · Ctrl+→ word · Esc"
	}
	if a.inlineCompletionPendingActive() {
		return "Completing…"
	}
	return ""
}

func (a *App) toggleAutoTriggerCompletion() {
	next := !a.cfg.AutoTriggerCompletion()
	a.cfg.CompletionAutoTrigger = config.BoolPtr(next)
	if !next {
		a.dismissCompletion()
	}
	state := "off"
	if next {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveCompletionAutoTrigger(a.cfg.FilePath, next); err != nil {
			a.notify("Auto Completion " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Auto Completion: " + state)
}

func (a *App) toggleLocalCompletionFallback() {
	next := !a.cfg.LocalCompletionFallback()
	a.cfg.CompletionLocalFallback = config.BoolPtr(next)
	state := "off"
	if next {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveCompletionLocalFallback(a.cfg.FilePath, next); err != nil {
			a.notify("Local Completion Fallback " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Local Completion Fallback: " + state)
}

func (a *App) toggleInlineCompletion() {
	next := !a.cfg.InlineCompletionEnabled()
	a.cfg.InlineCompletion = config.BoolPtr(next)
	if !next {
		a.clearInlineCompletion()
	}
	state := "off"
	if next {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveInlineCompletion(a.cfg.FilePath, next); err != nil {
			a.notify("Inline Completion " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Inline Completion: " + state)
}

func (a *App) completionSettingsMenu() {
	autoLabel := "Off"
	if a.cfg.AutoTriggerCompletion() {
		autoLabel = "On"
	}
	localLabel := "Off"
	if a.cfg.LocalCompletionFallback() {
		localLabel = "On"
	}
	inlineLabel := "Off"
	if a.cfg.InlineCompletionEnabled() {
		inlineLabel = "On"
	}
	providers := a.inlineCompletionProviders()
	providerDetail := "None enabled (install in Plugins)"
	if len(providers) > 0 {
		active := providers[0]
		for _, p := range providers {
			if p.Entry.Manifest.ID == a.cfg.InlineCompletionPlugin {
				active = p
				break
			}
		}
		providerDetail = active.Entry.Manifest.Name
		if len(providers) > 1 {
			providerDetail += fmt.Sprintf(" (%d available)", len(providers))
		}
	}
	items := []item{
		{Label: "Auto-Trigger Popup Completion", Detail: autoLabel, Action: a.toggleAutoTriggerCompletion},
		{Label: "Local Fallback (AST / Buffer / Keywords)", Detail: localLabel, Action: a.toggleLocalCompletionFallback},
		{Label: "AI / Plugin Inline Completion (Ghost Text)", Detail: inlineLabel, Action: a.toggleInlineCompletion},
		{Label: "Inline Completion Provider…", Detail: providerDetail, Action: a.chooseInlineCompletionProvider},
	}
	a.setModal(&modal{
		Title:      "Code Completion Settings",
		Compact:    true,
		AutoHeight: true,
		Hint:       "↑/↓ choose · Enter toggles · Esc closes",
		Items:      items,
	})
}

func (a *App) chooseInlineCompletionProvider() {
	providers := a.inlineCompletionProviders()
	if len(providers) == 0 {
		a.notify("No enabled inline completion plugins; browse Plugins to install one")
		return
	}
	items := make([]item, 0, len(providers)+1)
	items = append(items, item{
		Label: "Auto (first ready provider)",
		Detail: func() string {
			if a.cfg.InlineCompletionPlugin == "" {
				return "active"
			}
			return ""
		}(),
		Action: func() {
			a.cfg.InlineCompletionPlugin = ""
			if a.cfg.FilePath != "" {
				_ = config.SaveInlineCompletionPlugin(a.cfg.FilePath, "")
			}
			a.notify("Inline Completion Provider: Auto")
		},
	})
	for _, p := range providers {
		st := p
		detail := st.Entry.Manifest.ID
		if a.cfg.InlineCompletionPlugin == st.Entry.Manifest.ID {
			detail += " · active"
		}
		items = append(items, item{
			Label:  st.Entry.Manifest.Name,
			Detail: detail,
			Action: func() {
				a.cfg.InlineCompletionPlugin = st.Entry.Manifest.ID
				if a.cfg.FilePath != "" {
					_ = config.SaveInlineCompletionPlugin(a.cfg.FilePath, st.Entry.Manifest.ID)
				}
				a.notify("Inline Completion Provider: " + st.Entry.Manifest.Name)
			},
		})
	}
	a.setModal(&modal{
		Title:      "Inline Completion Provider",
		Compact:    true,
		AutoHeight: true,
		Hint:       "↑/↓ choose · Enter saves · Esc cancels",
		Items:      items,
	})
}
