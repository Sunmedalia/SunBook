package ui

import (
	"context"
	"sort"
	"time"

	"sunbook/internal/editor"
	"sunbook/internal/lsp"
)

// docLSPBinding represents one active language server attached to an open document.
type docLSPBinding struct {
	ServerKey  string
	LanguageID string
	Client     *lsp.Client
	Priority   int
	Disabled   map[string]bool
}

// Supports reports whether this binding's server supports capability and has
// not explicitly disabled it in config or plugin manifest.
func (b *docLSPBinding) Supports(capability string) bool {
	if b == nil || b.Client == nil {
		return false
	}
	if b.Disabled[capability] {
		return false
	}
	return b.Client.Supports(capability)
}

// SupportsCompletion reports whether this binding's server supports completion
// for path (including dynamic capability registrations) and has not disabled
// completionProvider.
func (b *docLSPBinding) SupportsCompletion(path string) bool {
	if b == nil || b.Client == nil {
		return false
	}
	if b.Disabled["completionProvider"] {
		return false
	}
	return b.Client.SupportsCompletion(path)
}

func disabledCapabilitySet(caps []string) map[string]bool {
	if len(caps) == 0 {
		return nil
	}
	out := make(map[string]bool, len(caps))
	for _, c := range caps {
		if c != "" {
			out[c] = true
		}
	}
	return out
}

// lspState owns language server clients, document bindings, diagnostics,
// completion, inline completion, inlay hints, floats, jump history,
// semantic selection, and Problems panel cursor state.
type lspState struct {
	clients                       map[string]*lsp.Client
	clientConfigs                 map[string]string
	clientStderrs                 map[string]string
	starting                      map[string]bool
	startCancels                  map[string]context.CancelFunc
	startDones                    map[string]chan struct{}
	stopping                      map[string]chan struct{}
	languageSeq                   int
	languageKeySeq                map[string]int
	serverErrors                  map[string]string
	serverMissing                 map[string]bool
	docBindings                   map[*editor.Document][]*docLSPBinding
	diagnostics                   map[string]lsp.Diagnostics
	diagnosticsByServer           map[string]map[string]lsp.Diagnostics
	diagnosticServerRev           map[string]map[string]uint64
	diagnosticCache               map[*editor.Document]*diagnosticCache
	dirSymCache                   *dirSymbolCache
	pendingLocalComp              *pendingLocalCompletion
	completionCancel              context.CancelFunc
	completionAcceptSeq           uint64
	pendingAcceptResolves         []*pendingAcceptResolve
	applyingDeferredCompEdits     bool
	completionReq                 *completionRequestState
	completion                    *completionState
	completionDue                 time.Time
	completionTriggerKind         int
	completionTriggerChar         string
	completionRefetch             bool
	completionPreserving          bool
	snippetStack                  []*snippetSession
	nextSnippetID                 uint64
	snippetApplyingChoice         bool
	snippetSyncing                bool
	snippetInUndoRedo             bool
	inlineCompletion              *inlineCompletionState
	inlineCompletionDue           time.Time
	inlineCompletionPollDue       time.Time
	inlineCompletionPending       *inlineCompletionPending
	inlineCompletionInFlight      bool
	inlineCompletionInFlightReqID uint64
	inlineCompletionReqID         uint64
	inlineCompletionPreserving    bool
	ghostVirtual                  [2]ghostVirtualSpan
	inlineDiagnosticsDisabled     bool
	inlayHintsDisabled            bool
	inlayHints                    map[*editor.Document]*inlayHintDocState
	lspProgress                   map[lspProgressKey]*lspProgressItem
	lspProgressSeq                uint64
	lspProgressFrame              int
	lspProgressDue                time.Time
	docHighlight                  *docHighlightState
	docHighlightReqDoc            *editor.Document
	docHighlightReqClient         *lsp.Client
	docHighlightDue               time.Time
	docHighlightCancel            context.CancelFunc
	docHighlightSeq               uint64
	hoverFloat                    *hoverFloatState
	sigFloat                      *signatureFloatState
	sigCancel                     context.CancelFunc
	navReqCancels                 map[string]context.CancelFunc
	formatCancel                  context.CancelFunc
	formatSeq                     uint64
	wsSymbolCancel                context.CancelFunc
	wsSymbolSeq                   int
	jumpList                      jumpHistory
	semanticSel                   semanticSelectionState
	problemSelected, problemTop   int
}

func newLSPState() lspState {
	return lspState{
		clients:             map[string]*lsp.Client{},
		clientConfigs:       map[string]string{},
		clientStderrs:       map[string]string{},
		starting:            map[string]bool{},
		startCancels:        map[string]context.CancelFunc{},
		startDones:          map[string]chan struct{}{},
		stopping:            map[string]chan struct{}{},
		languageKeySeq:      map[string]int{},
		serverErrors:        map[string]string{},
		serverMissing:       map[string]bool{},
		docBindings:         map[*editor.Document][]*docLSPBinding{},
		diagnostics:         map[string]lsp.Diagnostics{},
		diagnosticsByServer: map[string]map[string]lsp.Diagnostics{},
		diagnosticServerRev: map[string]map[string]uint64{},
		navReqCancels:       map[string]context.CancelFunc{},
	}
}

func (a *App) cancelLSPMethodRequests() {
	for k, cancel := range a.navReqCancels {
		if cancel != nil {
			cancel()
		}
		delete(a.navReqCancels, k)
	}
}

func (a *App) beginLSPMethodRequest(method string) (context.Context, context.CancelFunc) {
	if a.navReqCancels == nil {
		a.navReqCancels = map[string]context.CancelFunc{}
	}
	if prev := a.navReqCancels[method]; prev != nil {
		prev()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.navReqCancels[method] = cancel
	return ctx, cancel
}

func (a *App) cancelFormatting() {
	a.formatSeq++
	if a.formatCancel != nil {
		a.formatCancel()
		a.formatCancel = nil
	}
}

func (a *App) closeLSP() {
	a.cancelFormatting()
	a.cancelLSPNavigation()
	a.cancelCompletionAccept()
	a.clearDocHighlights()
	for _, c := range a.clients {
		c.Close()
	}
}

func (a *App) setLSPReadOnly() {
	a.cancelFormatting()
	a.stopAllLanguageServers()
	a.cancelCompletionAccept()
	a.dismissCompletion()
	a.clearLSPFloats()
	a.cancelLSPNavigation()
	a.clearAllSnippetSessions()
	a.clearDocHighlights()
	a.clearInlineCompletion()
}

func (a *App) resetLSPForWorkspaceSwitch() {
	a.cancelFormatting()
	a.stopAllLanguageServers()
	a.clearDirSymbols()
	a.cancelCompletionAccept()
	a.dismissCompletion()
	a.clearLSPFloats()
	a.cancelLSPNavigation()
	a.clearAllSnippetSessions()
	a.clearDocHighlights()
	a.clearInlineCompletion()
	a.jumpList = jumpHistory{}
	a.semanticSel = semanticSelectionState{}
	a.problemSelected, a.problemTop = 0, 0
}

func (a *App) onLSPClientDetachedFromDoc(doc *editor.Document, key string, client *lsp.Client) {
	a.clearServerDiagnosticsForDoc(doc, key)
	a.reconcileProblemsCopySelection()
	a.clearInlayHints(doc)
	hadHighlight := a.clearDocHighlightsForDocClient(doc, client)
	if hadHighlight && a.view() != nil && a.view().Doc == doc && a.primaryLSPBinding(doc, "documentHighlightProvider") != nil {
		a.scheduleDocHighlight()
	}
	if a.primaryLSPBinding(doc, "inlayHintProvider") != nil {
		a.scheduleInlayHints(doc, -1, -1, true, true)
	}
	a.cancelCompletionAcceptForClient(doc, client)
	if a.completionReq != nil && a.completionReq.Doc == doc && len(a.completionLSPBindings(doc)) == 0 {
		a.cancelCompletion()
	}
	if a.completionUsesClient(doc, client) {
		a.dismissCompletion()
	}
}

func (a *App) docLSPBindings(d *editor.Document) []*docLSPBinding {
	if d == nil {
		return nil
	}
	return a.docBindings[d]
}

func (a *App) docHasLSPClient(d *editor.Document, c *lsp.Client) bool {
	if d == nil || c == nil {
		return false
	}
	for _, b := range a.docBindings[d] {
		if b.Client == c {
			return true
		}
	}
	return false
}

func (a *App) docsBoundToLSPClient(c *lsp.Client) []*editor.Document {
	if c == nil {
		return nil
	}
	var out []*editor.Document
	for doc, bindings := range a.docBindings {
		for _, b := range bindings {
			if b.Client == c {
				out = append(out, doc)
				break
			}
		}
	}
	return out
}

func (a *App) completionLSPBindings(d *editor.Document) []*docLSPBinding {
	if d == nil {
		return nil
	}
	var out []*docLSPBinding
	for _, b := range a.docLSPBindings(d) {
		if b.SupportsCompletion(d.Path) {
			out = append(out, b)
		}
	}
	return out
}

func (a *App) docBindingForKey(d *editor.Document, key string) *docLSPBinding {
	if d == nil {
		return nil
	}
	for _, b := range a.docBindings[d] {
		if b.ServerKey == key {
			return b
		}
	}
	return nil
}

func (a *App) orderDocLSPBindings(d *editor.Document, bindings []*docLSPBinding) {
	if len(bindings) < 2 {
		return
	}
	order := map[string]int{}
	if d != nil && d.Path != "" {
		for idx, rl := range a.resolveLanguages(d.Path) {
			order[rl.ServerKey] = idx
		}
	}
	sort.SliceStable(bindings, func(i, j int) bool {
		oi, okI := order[bindings[i].ServerKey]
		oj, okJ := order[bindings[j].ServerKey]
		if okI && okJ {
			return oi < oj
		}
		if okI != okJ {
			return okI
		}
		if bindings[i].Priority != bindings[j].Priority {
			return bindings[i].Priority > bindings[j].Priority
		}
		return bindings[i].ServerKey < bindings[j].ServerKey
	})
}

func (a *App) bindDocLSP(d *editor.Document, rl resolvedLanguage, c *lsp.Client) {
	if d == nil || c == nil {
		return
	}
	a.ensureLSPStateMaps()
	binding := &docLSPBinding{
		ServerKey:  rl.ServerKey,
		LanguageID: rl.LanguageID,
		Client:     c,
		Priority:   rl.Priority,
		Disabled:   disabledCapabilitySet(rl.DisabledCapabilities),
	}
	bindings := a.docBindings[d]
	replaced := false
	for i, existing := range bindings {
		if existing.ServerKey == rl.ServerKey {
			bindings[i] = binding
			replaced = true
			break
		}
	}
	if !replaced {
		bindings = append(bindings, binding)
	}
	a.orderDocLSPBindings(d, bindings)
	a.docBindings[d] = bindings
}

func (a *App) unbindDocLSPKey(d *editor.Document, key string) *lsp.Client {
	if d == nil {
		return nil
	}
	bindings := a.docBindings[d]
	var removed *lsp.Client
	kept := bindings[:0]
	for _, b := range bindings {
		if b.ServerKey == key {
			removed = b.Client
			continue
		}
		kept = append(kept, b)
	}
	if len(kept) == 0 {
		delete(a.docBindings, d)
	} else {
		a.docBindings[d] = kept
	}
	return removed
}

func (a *App) unbindLSPClientFromAllDocs(c *lsp.Client) []*editor.Document {
	if c == nil {
		return nil
	}
	seen := map[*editor.Document]bool{}
	var affected []*editor.Document
	for doc, bindings := range a.docBindings {
		changed := false
		kept := bindings[:0]
		for _, b := range bindings {
			if b.Client == c {
				changed = true
				continue
			}
			kept = append(kept, b)
		}
		if changed {
			if len(kept) == 0 {
				delete(a.docBindings, doc)
			} else {
				a.docBindings[doc] = kept
			}
			if !seen[doc] {
				seen[doc] = true
				affected = append(affected, doc)
			}
		}
	}
	return affected
}

func (a *App) closeDocLSPBindings(d *editor.Document, path string) {
	if d == nil {
		return
	}
	seen := map[*lsp.Client]bool{}
	for _, b := range a.docBindings[d] {
		if b.Client != nil && !seen[b.Client] {
			seen[b.Client] = true
			b.Client.CloseDocument(path)
		}
	}
	delete(a.docBindings, d)
}

func (a *App) syncDocLSPBindings(d *editor.Document) {
	if d == nil {
		return
	}
	seen := map[*lsp.Client]bool{}
	for _, b := range a.docLSPBindings(d) {
		if b.Client != nil && !seen[b.Client] {
			seen[b.Client] = true
			b.Client.SyncBuffer(d.Path, d.Buffer)
		}
	}
}

func (a *App) notifyDocLSPSaved(d *editor.Document) bool {
	if d == nil || d.Path == "" {
		return false
	}
	bindings := a.docLSPBindings(d)
	if len(bindings) == 0 {
		return false
	}
	params := map[string]any{
		"textDocument": map[string]string{"uri": a.lspURI(d.Path)},
		"text":         d.Buffer.String(),
	}
	seen := map[*lsp.Client]bool{}
	for _, b := range bindings {
		if b.Client != nil && !seen[b.Client] {
			seen[b.Client] = true
			b.Client.Notify("textDocument/didSave", params)
		}
	}
	return true
}

func (a *App) primaryLSPBinding(d *editor.Document, capability string) *docLSPBinding {
	for _, b := range a.docLSPBindings(d) {
		if capability == "" || b.Supports(capability) {
			return b
		}
	}
	return nil
}

func (a *App) capableLSPBindings(d *editor.Document, capability string) []*docLSPBinding {
	bindings := a.docLSPBindings(d)
	if len(bindings) == 0 {
		return nil
	}
	var out []*docLSPBinding
	for _, b := range bindings {
		if capability == "" || b.Supports(capability) {
			out = append(out, b)
		}
	}
	return out
}

func diagnosticServerMarkNamespace(serverKey string) string {
	return diagnosticMarkNamespace + ":" + serverKey
}

func (a *App) setServerDiagnostics(d *editor.Document, serverKey string, diag lsp.Diagnostics) {
	a.ensureLSPStateMaps()
	uri := diag.URI
	if uri == "" && d != nil {
		uri = a.lspURI(d.Path)
	}
	if uri == "" {
		return
	}
	if len(diag.Diagnostics) == 0 {
		a.clearServerDiagnosticsForURI(uri, d, serverKey)
		return
	}
	if a.diagnosticsByServer[uri] == nil {
		a.diagnosticsByServer[uri] = map[string]lsp.Diagnostics{}
	}
	if a.diagnosticServerRev[uri] == nil {
		a.diagnosticServerRev[uri] = map[string]uint64{}
	}
	a.diagnosticsByServer[uri][serverKey] = diag
	a.diagnosticServerRev[uri][serverKey]++
	a.rebuildMergedDiagnostics(uri)
}

func (a *App) clearServerDiagnosticsForDoc(d *editor.Document, serverKey string) {
	if d == nil || d.Path == "" {
		return
	}
	a.clearServerDiagnosticsForURI(a.lspURI(d.Path), d, serverKey)
}

func (a *App) clearServerDiagnosticsForURI(uri string, d *editor.Document, serverKey string) {
	if uri == "" {
		return
	}
	if perServer := a.diagnosticsByServer[uri]; perServer != nil {
		delete(perServer, serverKey)
		if len(perServer) == 0 {
			delete(a.diagnosticsByServer, uri)
		}
	}
	if revs := a.diagnosticServerRev[uri]; revs != nil {
		delete(revs, serverKey)
		if len(revs) == 0 {
			delete(a.diagnosticServerRev, uri)
		}
	}
	if d != nil && d.Buffer != nil && d.Buffer.Marks().HasMarks() {
		d.Buffer.Marks().ClearNamespace(diagnosticServerMarkNamespace(serverKey))
	}
	a.rebuildMergedDiagnostics(uri)
}

func (a *App) clearDocDiagnostics(d *editor.Document, uri string) {
	if uri == "" && d != nil && d.Path != "" {
		uri = a.lspURI(d.Path)
	}
	if d != nil && d.Buffer != nil && d.Buffer.Marks().HasMarks() {
		d.Buffer.Marks().ClearNamespace(diagnosticMarkNamespace)
		for key := range a.diagnosticsByServer[uri] {
			d.Buffer.Marks().ClearNamespace(diagnosticServerMarkNamespace(key))
		}
		if c := a.diagnosticCache[d]; c != nil {
			for key := range c.serverRevs {
				d.Buffer.Marks().ClearNamespace(diagnosticServerMarkNamespace(key))
			}
		}
	}
	if uri != "" {
		delete(a.diagnostics, uri)
		delete(a.diagnosticsByServer, uri)
		delete(a.diagnosticServerRev, uri)
	}
	if d != nil {
		delete(a.diagnosticCache, d)
	}
}

func (a *App) rebuildMergedDiagnostics(uri string) {
	perServer := a.diagnosticsByServer[uri]
	if len(perServer) == 0 {
		delete(a.diagnostics, uri)
		return
	}
	keys := make([]string, 0, len(perServer))
	total := 0
	for k, batch := range perServer {
		keys = append(keys, k)
		total += len(batch.Diagnostics)
	}
	if total == 0 {
		delete(a.diagnostics, uri)
		return
	}
	sort.Strings(keys)
	merged := make([]lsp.Diagnostic, 0, total)
	for _, k := range keys {
		merged = append(merged, perServer[k].Diagnostics...)
	}
	sort.SliceStable(merged, func(i, j int) bool {
		di, dj := merged[i], merged[j]
		if di.Range.Start.Line != dj.Range.Start.Line {
			return di.Range.Start.Line < dj.Range.Start.Line
		}
		if di.Range.Start.Character != dj.Range.Start.Character {
			return di.Range.Start.Character < dj.Range.Start.Character
		}
		if di.Range.End.Line != dj.Range.End.Line {
			return di.Range.End.Line < dj.Range.End.Line
		}
		if di.Range.End.Character != dj.Range.End.Character {
			return di.Range.End.Character < dj.Range.End.Character
		}
		si, sj := normalizeSeverity(di.Severity), normalizeSeverity(dj.Severity)
		if si != sj {
			return si < sj
		}
		if di.Source != dj.Source {
			return di.Source < dj.Source
		}
		return di.Message < dj.Message
	})
	a.diagnostics[uri] = lsp.Diagnostics{URI: uri, Diagnostics: merged}
}

func (a *App) serverDiagnosticsForDoc(d *editor.Document, serverKey string) []lsp.Diagnostic {
	if d == nil || d.Path == "" {
		return nil
	}
	uri := a.lspURI(d.Path)
	if perServer := a.diagnosticsByServer[uri]; len(perServer) > 0 {
		return perServer[serverKey].Diagnostics
	}
	return a.diagnostics[uri].Diagnostics
}
