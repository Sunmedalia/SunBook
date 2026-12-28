package ui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
)

type resolvedLanguage struct {
	ServerKey            string
	LanguageID           string
	Server               config.Server
	CommentPrefix        string
	ConfigDigest         string
	Priority             int
	Exclusive            bool
	DisabledCapabilities []string
}

func serverConfigDigest(s config.Server) string {
	raw, _ := json.Marshal(s)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// resolveLanguages returns all active LSP server configurations matching path,
// ordered deterministically by descending priority (built-in/config servers
// ahead on ties, then lexicographically by server key). If any matching server
// declares Exclusive, matching stops after the highest-priority exclusive server.
func (a *App) resolveLanguages(path string) []resolvedLanguage {
	if path == "" {
		return nil
	}
	type candidate struct {
		rl        resolvedLanguage
		isBuiltin bool
	}
	var matches []candidate
	seenKeys := map[string]bool{}

	builtinKey, builtinLang := config.Language(path)
	if builtinKey != "" {
		srv := a.cfg.Servers[builtinKey]
		if !srv.HasPathMatchers() && !seenKeys[builtinKey] {
			seenKeys[builtinKey] = true
			lang := builtinLang
			if srv.LanguageID != "" {
				lang = srv.LanguageID
			}
			commentPrefix := srv.CommentPrefix
			if commentPrefix == "" {
				commentPrefix = "//"
				if builtinKey == "python" {
					commentPrefix = "#"
				}
			}
			matches = append(matches, candidate{
				rl: resolvedLanguage{
					ServerKey:            builtinKey,
					LanguageID:           lang,
					Server:               srv,
					CommentPrefix:        commentPrefix,
					ConfigDigest:         serverConfigDigest(srv),
					Priority:             srv.Priority,
					Exclusive:            srv.Exclusive,
					DisabledCapabilities: append([]string(nil), srv.DisabledCapabilities...),
				},
				isBuiltin: true,
			})
		}
	}

	if len(a.cfg.Servers) > 0 {
		cfgKeys := make([]string, 0, len(a.cfg.Servers))
		for key := range a.cfg.Servers {
			cfgKeys = append(cfgKeys, key)
		}
		sort.Strings(cfgKeys)
		for _, key := range cfgKeys {
			if seenKeys[key] {
				continue
			}
			srv := a.cfg.Servers[key]
			if !srv.HasPathMatchers() {
				continue
			}
			lang, ok := srv.MatchesPath(path)
			if !ok {
				continue
			}
			seenKeys[key] = true
			commentPrefix := srv.CommentPrefix
			if commentPrefix == "" && (lang == "python" || key == "python") {
				commentPrefix = "#"
			}
			matches = append(matches, candidate{
				rl: resolvedLanguage{
					ServerKey:            key,
					LanguageID:           lang,
					Server:               srv,
					CommentPrefix:        commentPrefix,
					ConfigDigest:         serverConfigDigest(srv),
					Priority:             srv.Priority,
					Exclusive:            srv.Exclusive,
					DisabledCapabilities: append([]string(nil), srv.DisabledCapabilities...),
				},
				isBuiltin: key == builtinKey,
			})
		}
	}

	if len(matches) == 0 {
		return nil
	}

	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].rl.Priority != matches[j].rl.Priority {
			return matches[i].rl.Priority > matches[j].rl.Priority
		}
		if matches[i].isBuiltin != matches[j].isBuiltin {
			return matches[i].isBuiltin
		}
		return matches[i].rl.ServerKey < matches[j].rl.ServerKey
	})

	for i, m := range matches {
		if m.rl.Exclusive {
			matches = matches[:i+1]
			break
		}
	}

	out := make([]resolvedLanguage, 0, len(matches))
	if len(matches) > 1 {
		for _, m := range matches {
			if m.rl.Server.Disabled || strings.TrimSpace(m.rl.Server.Command) == "" {
				continue
			}
			out = append(out, m.rl)
		}
	}
	if len(out) == 0 {
		for _, m := range matches {
			out = append(out, m.rl)
		}
	}
	return out
}

// resolveLanguage finds the primary active LSP server configuration for path.
func (a *App) resolveLanguage(path string) (resolvedLanguage, bool) {
	all := a.resolveLanguages(path)
	if len(all) == 0 {
		return resolvedLanguage{}, false
	}
	return all[0], true
}

func (a *App) ensureLSPStateMaps() {
	if a.clients == nil {
		a.clients = map[string]*lsp.Client{}
	}
	if a.starting == nil {
		a.starting = map[string]bool{}
	}
	if a.startCancels == nil {
		a.startCancels = map[string]context.CancelFunc{}
	}
	if a.startDones == nil {
		a.startDones = map[string]chan struct{}{}
	}
	if a.stopping == nil {
		a.stopping = map[string]chan struct{}{}
	}
	if a.serverErrors == nil {
		a.serverErrors = map[string]string{}
	}
	if a.serverMissing == nil {
		a.serverMissing = map[string]bool{}
	}
	if a.docBindings == nil {
		a.docBindings = map[*editor.Document][]*docLSPBinding{}
	}
	if a.diagnostics == nil {
		a.diagnostics = map[string]lsp.Diagnostics{}
	}
	if a.diagnosticsByServer == nil {
		a.diagnosticsByServer = map[string]map[string]lsp.Diagnostics{}
	}
	if a.diagnosticServerRev == nil {
		a.diagnosticServerRev = map[string]map[string]uint64{}
	}
	if a.clientConfigs == nil {
		a.clientConfigs = map[string]string{}
	}
	if a.clientStderrs == nil {
		a.clientStderrs = map[string]string{}
	}
	if a.languageKeySeq == nil {
		a.languageKeySeq = map[string]int{}
	}
}

func chainDone(first, second chan struct{}) chan struct{} {
	if first == nil {
		return second
	}
	if second == nil || first == second {
		return first
	}
	merged := make(chan struct{})
	go func() {
		<-first
		<-second
		close(merged)
	}()
	return merged
}

func (a *App) stopLanguageServer(key string) {
	a.ensureLSPStateMaps()
	a.languageKeySeq[key]++
	delete(a.starting, key)
	delete(a.serverErrors, key)
	delete(a.serverMissing, key)
	delete(a.clientConfigs, key)
	delete(a.clientStderrs, key)
	a.clearLSPProgressForServer(key)
	if cancel := a.startCancels[key]; cancel != nil {
		delete(a.startCancels, key)
		cancel()
	}
	prev := a.stopping[key]
	if inFlight := a.startDones[key]; inFlight != nil {
		delete(a.startDones, key)
		prev = chainDone(prev, inFlight)
	}
	c := a.clients[key]
	if c != nil {
		delete(a.clients, key)
		for _, doc := range a.unbindLSPClientFromAllDocs(c) {
			a.onLSPClientDetachedFromDoc(doc, key, c)
		}
		a.clearDocHighlightsForClient(c)
		closeDone := make(chan struct{})
		go func(waitPrev <-chan struct{}, client *lsp.Client, done chan struct{}) {
			defer close(done)
			client.Close()
			if waitPrev != nil {
				<-waitPrev
			}
		}(prev, c, closeDone)
		prev = closeDone
	}
	var staleURIs []string
	for uri, perServer := range a.diagnosticsByServer {
		if _, ok := perServer[key]; ok {
			staleURIs = append(staleURIs, uri)
		}
	}
	for _, uri := range staleURIs {
		var doc *editor.Document
		for _, d := range a.docs {
			if d != nil && a.lspURI(d.Path) == uri {
				doc = d
				break
			}
		}
		a.clearServerDiagnosticsForURI(uri, doc, key)
	}
	if prev != nil {
		a.stopping[key] = prev
	}
}

func (a *App) stopAllLanguageServers() {
	a.ensureLSPStateMaps()
	keys := map[string]bool{}
	for k := range a.clients {
		keys[k] = true
	}
	for k := range a.starting {
		keys[k] = true
	}
	for k := range a.startCancels {
		keys[k] = true
	}
	for k := range a.startDones {
		keys[k] = true
	}
	for k := range a.serverErrors {
		keys[k] = true
	}
	for k := range a.clientConfigs {
		keys[k] = true
	}
	for k := range a.clientStderrs {
		keys[k] = true
	}
	a.languageSeq++
	a.clearDocHighlights()
	for k := range keys {
		a.stopLanguageServer(k)
	}
	for _, d := range a.docs {
		if d != nil {
			a.clearDocDiagnostics(d, "")
			a.clearInlayHints(d)
		}
	}
	a.docBindings = map[*editor.Document][]*docLSPBinding{}
	a.serverMissing = map[string]bool{}
	a.diagnostics = map[string]lsp.Diagnostics{}
	a.diagnosticsByServer = map[string]map[string]lsp.Diagnostics{}
	a.diagnosticServerRev = map[string]map[string]uint64{}
	a.diagnosticCache = nil
}

// syncOpenDocLSPBindings reconciles every open document's LSP bindings against
// its current resolveLanguages() result: unbinding and cleaning up servers that
// no longer match (for example after an exclusive/priority/matcher reload),
// re-ordering surviving bindings, and binding/starting newly matched servers
// when the workspace is writable.
func (a *App) syncOpenDocLSPBindings() {
	for _, d := range a.docs {
		if d == nil || d.Path == "" {
			continue
		}
		rls := a.resolveLanguages(d.Path)
		desiredByKey := make(map[string]resolvedLanguage, len(rls))
		for _, rl := range rls {
			desiredByKey[rl.ServerKey] = rl
		}
		existing := append([]*docLSPBinding(nil), a.docBindings[d]...)
		for _, b := range existing {
			rl, wanted := desiredByKey[b.ServerKey]
			if !wanted || a.clients[rl.ServerKey] != b.Client {
				if b.Client != nil {
					b.Client.CloseDocument(d.Path)
				}
				a.unbindDocLSPKey(d, b.ServerKey)
				a.onLSPClientDetachedFromDoc(d, b.ServerKey, b.Client)
				continue
			}
			b.LanguageID = rl.LanguageID
			b.Priority = rl.Priority
			b.Disabled = disabledCapabilitySet(rl.DisabledCapabilities)
		}
		if len(a.docBindings[d]) > 1 {
			a.orderDocLSPBindings(d, a.docBindings[d])
		}
	}

	if !a.readOnly {
		for _, d := range a.docs {
			if d != nil && d.Path != "" {
				a.startLanguage(d)
			}
		}
	}
}

func (a *App) languageServerStateText(key string) (state string, detail string, isErr bool) {
	if a.readOnly {
		return "read-only", "workspace is read-only; trust folder to enable LSP", false
	}
	if c := a.clients[key]; c != nil {
		if rp := c.ResolvedPath(); rp != "" {
			if tag := c.ResolvedTag(); tag != "" {
				return "running", rp + " " + tag, false
			}
			return "running", rp, false
		}
		return "running", "connected", false
	}
	if a.starting[key] {
		return "starting", "initializing…", false
	}
	if errMsg := a.serverErrors[key]; errMsg != "" {
		return "error", errMsg, true
	}
	return "idle", "starts when a matching file is opened", false
}

func (a *App) languageServerRecentStderr(key string) string {
	if c := a.clients[key]; c != nil {
		if s := strings.TrimSpace(c.RecentStderr()); s != "" {
			return s
		}
	}
	return strings.TrimSpace(a.clientStderrs[key])
}
