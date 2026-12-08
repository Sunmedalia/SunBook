package ui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/plugin"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

type resolvedLanguage struct {
	ServerKey            string
	LanguageID           string
	Server               config.Server
	CommentPrefix        string
	PluginID             string
	PluginName           string
	IsPluginRelativeCmd  bool
	ConfigDigest         string
	Priority             int
	Exclusive            bool
	DisabledCapabilities []string
	ResolveErr           error
}

type pluginLSPEntry struct {
	PluginID     string
	PluginName   string
	PluginDir    string
	ServerKey    string
	RawConfig    plugin.LanguageServerConfig
	Resolved     plugin.ResolvedLanguageServer
	Server       config.Server
	ConfigDigest string
	ResolveErr   error
}

func pluginLSPServerKey(pluginID, serverID string) string {
	return "plugin:" + pluginID + "/" + serverID
}

func isPluginLSPKey(key string) bool {
	return strings.HasPrefix(key, "plugin:")
}

func serverConfigDigest(s config.Server, isRel bool) string {
	raw, _ := json.Marshal(struct {
		Server config.Server `json:"server"`
		IsRel  bool          `json:"isRel"`
	}{Server: s, IsRel: isRel})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (a *App) activePluginLanguageServers() []pluginLSPEntry {
	if len(a.pluginStatuses) == 0 {
		return nil
	}
	statuses := append([]plugin.Status(nil), a.pluginStatuses...)
	sort.SliceStable(statuses, func(i, j int) bool {
		return statuses[i].Entry.Manifest.ID < statuses[j].Entry.Manifest.ID
	})
	var out []pluginLSPEntry
	for _, s := range statuses {
		if s.State != plugin.Ready && s.State != plugin.Busy {
			continue
		}
		m := s.Entry.Manifest
		if !m.Allows(plugin.LSPServer) || !m.HasLanguageServers() {
			continue
		}
		userSettings := a.effectivePluginSettings(m.ID)
		for _, ls := range m.LanguageServers {
			entry := pluginLSPEntry{
				PluginID:   m.ID,
				PluginName: m.Name,
				PluginDir:  s.Entry.Directory,
				ServerKey:  pluginLSPServerKey(m.ID, ls.ID),
				RawConfig:  ls,
			}
			resolved, err := ls.Resolve(s.Entry.Directory, userSettings, m)
			if err != nil {
				entry.ResolveErr = err
			} else {
				entry.Resolved = resolved
				srv := config.Server{
					Command:               resolved.Command,
					Args:                  resolved.Args,
					Settings:              resolved.Settings,
					InitializationOptions: resolved.InitializationOptions,
					InitTimeoutSec:        resolved.InitTimeoutSeconds,
					CacheKey:              m.ID + "-" + resolved.ID,
					Priority:              resolved.Priority,
					Exclusive:             resolved.Exclusive,
					DisabledCapabilities:  append([]string(nil), resolved.DisabledCapabilities...),
				}
				entry.Server = srv
				entry.ConfigDigest = serverConfigDigest(srv, resolved.IsPluginRelativeCmd)
			}
			out = append(out, entry)
		}
	}
	return out
}

func matchesRawLanguageServer(ls plugin.LanguageServerConfig, path string) (string, bool) {
	if path == "" {
		return "", false
	}
	base := filepath.Base(path)
	lowerBase := strings.ToLower(base)
	for _, fn := range ls.FileNames {
		if base == fn || lowerBase == strings.ToLower(fn) {
			if id := ls.LanguageIDs[fn]; id != "" {
				return id, true
			}
			return ls.LanguageID, ls.LanguageID != ""
		}
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext != "" {
		for _, allowed := range ls.Extensions {
			if ext == allowed {
				if id := ls.LanguageIDs[allowed]; id != "" {
					return id, true
				}
				return ls.LanguageID, ls.LanguageID != ""
			}
		}
	}
	return "", false
}

// resolveLanguages returns all active LSP server configurations matching path,
// ordered deterministically by descending priority (with plugin servers ahead
// of built-in/config servers on ties, and lexicographical plugin/server key
// ordering). If any matching server declares Exclusive, matching stops after
// the highest-priority exclusive server.
func (a *App) resolveLanguages(path string) []resolvedLanguage {
	if path == "" {
		return nil
	}
	type candidate struct {
		rl        resolvedLanguage
		isPlugin  bool
		isBuiltin bool
		origOrder int
	}
	var matches []candidate
	seenKeys := map[string]bool{}
	order := 0

	for _, entry := range a.activePluginLanguageServers() {
		var (
			langID string
			ok     bool
		)
		if entry.ResolveErr == nil {
			langID, ok = entry.Resolved.MatchesPath(path)
		} else {
			langID, ok = matchesRawLanguageServer(entry.RawConfig, path)
		}
		if !ok || seenKeys[entry.ServerKey] {
			continue
		}
		seenKeys[entry.ServerKey] = true
		priority := entry.RawConfig.Priority
		exclusive := entry.RawConfig.Exclusive
		disabled := entry.RawConfig.DisabledCapabilities
		if entry.ResolveErr == nil {
			priority = entry.Resolved.Priority
			exclusive = entry.Resolved.Exclusive
			disabled = entry.Resolved.DisabledCapabilities
		}
		matches = append(matches, candidate{
			rl: resolvedLanguage{
				ServerKey:            entry.ServerKey,
				LanguageID:           langID,
				Server:               entry.Server,
				CommentPrefix:        entry.RawConfig.CommentPrefix,
				PluginID:             entry.PluginID,
				PluginName:           entry.PluginName,
				IsPluginRelativeCmd:  entry.Resolved.IsPluginRelativeCmd,
				ConfigDigest:         entry.ConfigDigest,
				Priority:             priority,
				Exclusive:            exclusive,
				DisabledCapabilities: append([]string(nil), disabled...),
				ResolveErr:           entry.ResolveErr,
			},
			isPlugin:  true,
			origOrder: order,
		})
		order++
	}

	hostKey := a.workspace().Target().HostKey()
	builtinKey, builtinLang := config.Language(path)
	if builtinKey != "" {
		srv := a.cfg.EffectiveServerForHost(hostKey, builtinKey)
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
					ConfigDigest:         serverConfigDigest(srv, false),
					Priority:             srv.Priority,
					Exclusive:            srv.Exclusive,
					DisabledCapabilities: append([]string(nil), srv.DisabledCapabilities...),
				},
				isBuiltin: true,
				origOrder: order,
			})
			order++
		}
	}

	cfgKeySet := map[string]bool{}
	for key := range a.cfg.Servers {
		cfgKeySet[key] = true
	}
	if hostKey != "" {
		if hc, ok := a.cfg.SSH.Hosts[hostKey]; ok {
			for key := range hc.Servers {
				cfgKeySet[key] = true
			}
		}
	}
	if len(cfgKeySet) > 0 {
		cfgKeys := make([]string, 0, len(cfgKeySet))
		for key := range cfgKeySet {
			cfgKeys = append(cfgKeys, key)
		}
		sort.Strings(cfgKeys)
		for _, key := range cfgKeys {
			if seenKeys[key] {
				continue
			}
			srv := a.cfg.EffectiveServerForHost(hostKey, key)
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
					ConfigDigest:         serverConfigDigest(srv, false),
					Priority:             srv.Priority,
					Exclusive:            srv.Exclusive,
					DisabledCapabilities: append([]string(nil), srv.DisabledCapabilities...),
				},
				isBuiltin: key == builtinKey,
				origOrder: order,
			})
			order++
		}
	}

	if len(matches) == 0 {
		return nil
	}

	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].rl.Priority != matches[j].rl.Priority {
			return matches[i].rl.Priority > matches[j].rl.Priority
		}
		if matches[i].isPlugin != matches[j].isPlugin {
			return matches[i].isPlugin
		}
		if matches[i].isPlugin {
			return matches[i].origOrder < matches[j].origOrder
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
			if m.rl.ResolveErr == nil && (m.rl.Server.Disabled || strings.TrimSpace(m.rl.Server.Command) == "") {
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
		a.clearDocHighlightsForClient(c)
		for _, doc := range a.unbindLSPClientFromAllDocs(c) {
			a.onLSPClientDetachedFromDoc(doc, key, c)
		}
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
	// Clear any remaining diagnostic partitions attributed to key even if no
	// document remained bound (e.g., after a prior detach or crash).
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

// syncPluginLanguageServers reconciles running plugin-contributed LSP clients
// with the current set of enabled LSP plugins and their settings.
func (a *App) syncPluginLanguageServers() {
	a.ensureLSPStateMaps()
	entries := a.activePluginLanguageServers()
	desired := make(map[string]pluginLSPEntry, len(entries))
	for _, entry := range entries {
		desired[entry.ServerKey] = entry
	}

	tracked := map[string]bool{}
	for key := range a.clients {
		if isPluginLSPKey(key) {
			tracked[key] = true
		}
	}
	for key := range a.starting {
		if isPluginLSPKey(key) {
			tracked[key] = true
		}
	}
	for key := range a.startCancels {
		if isPluginLSPKey(key) {
			tracked[key] = true
		}
	}
	for key := range a.serverErrors {
		if isPluginLSPKey(key) {
			tracked[key] = true
		}
	}
	for key := range a.clientConfigs {
		if isPluginLSPKey(key) {
			tracked[key] = true
		}
	}

	for key := range tracked {
		entry, ok := desired[key]
		if !ok {
			a.stopLanguageServer(key)
			continue
		}
		if entry.ResolveErr != nil {
			if a.clients[key] != nil || a.starting[key] || a.serverErrors[key] != entry.ResolveErr.Error() {
				a.stopLanguageServer(key)
				a.serverErrors[key] = entry.ResolveErr.Error()
			}
			continue
		}
		prevDigest, hasDigest := a.clientConfigs[key]
		if !hasDigest || prevDigest != entry.ConfigDigest {
			a.stopLanguageServer(key)
		}
	}

	a.syncOpenDocLSPBindings()
	a.invalidate()
}

// syncOpenDocLSPBindings reconciles every open document's LSP bindings against
// its current resolveLanguages() result: unbinding and cleaning up servers that
// no longer match (for example after an exclusive/priority/matcher reload or
// plugin toggle), re-ordering surviving bindings, and binding/starting newly
// matched servers when the workspace is writable.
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

func (a *App) restartPluginLanguageServers(pluginID string) {
	prefix := "plugin:" + pluginID + "/"
	keys := map[string]bool{}
	for k := range a.clients {
		if strings.HasPrefix(k, prefix) {
			keys[k] = true
		}
	}
	for k := range a.starting {
		if strings.HasPrefix(k, prefix) {
			keys[k] = true
		}
	}
	for k := range a.startCancels {
		if strings.HasPrefix(k, prefix) {
			keys[k] = true
		}
	}
	for k := range a.serverErrors {
		if strings.HasPrefix(k, prefix) {
			keys[k] = true
		}
	}
	for k := range a.clientConfigs {
		if strings.HasPrefix(k, prefix) {
			keys[k] = true
		}
	}
	for k := range keys {
		a.stopLanguageServer(k)
	}
	if !a.readOnly {
		for _, d := range a.docs {
			if d != nil && d.Path != "" {
				a.startLanguage(d)
			}
		}
	}
	a.invalidate()
}

func (a *App) pluginLanguageServerConflicts() map[string][]string {
	entries := a.activePluginLanguageServers()
	if len(entries) < 2 {
		return nil
	}
	sort.SliceStable(entries, func(i, j int) bool {
		pi := entries[i].RawConfig.Priority
		if entries[i].ResolveErr == nil {
			pi = entries[i].Resolved.Priority
		}
		pj := entries[j].RawConfig.Priority
		if entries[j].ResolveErr == nil {
			pj = entries[j].Resolved.Priority
		}
		return pi > pj
	})
	type patternOwner struct {
		pluginID  string
		exclusive bool
	}
	ownerByPattern := map[string]patternOwner{}
	conflicts := map[string][]string{}
	record := func(pattern, pluginID string, exclusive bool) {
		if owner, exists := ownerByPattern[pattern]; exists && owner.pluginID != pluginID {
			if owner.exclusive {
				conflicts[pluginID] = append(conflicts[pluginID], fmt.Sprintf("%s overridden by %s (exclusive)", pattern, owner.pluginID))
				conflicts[owner.pluginID] = append(conflicts[owner.pluginID], fmt.Sprintf("%s overrides %s (exclusive)", pattern, pluginID))
			} else {
				conflicts[pluginID] = append(conflicts[pluginID], fmt.Sprintf("%s shared with %s (multi-LSP; %s primary)", pattern, owner.pluginID, owner.pluginID))
				conflicts[owner.pluginID] = append(conflicts[owner.pluginID], fmt.Sprintf("%s shared with %s (multi-LSP; primary)", pattern, pluginID))
			}
			return
		}
		ownerByPattern[pattern] = patternOwner{pluginID: pluginID, exclusive: exclusive}
	}
	for _, entry := range entries {
		excl := entry.RawConfig.Exclusive
		if entry.ResolveErr == nil {
			excl = entry.Resolved.Exclusive
		}
		for _, ext := range entry.RawConfig.Extensions {
			record(ext, entry.PluginID, excl)
		}
		for _, fn := range entry.RawConfig.FileNames {
			record(fn, entry.PluginID, excl)
		}
	}
	return conflicts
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

func formatLSPTargetPatterns(ls plugin.LanguageServerConfig) string {
	parts := make([]string, 0, len(ls.Extensions)+len(ls.FileNames))
	parts = append(parts, ls.Extensions...)
	parts = append(parts, ls.FileNames...)
	return strings.Join(parts, ", ")
}

func (a *App) pluginLanguageServerLogSection(s plugin.Status) string {
	if !s.Entry.Manifest.HasLanguageServers() {
		return ""
	}
	var b strings.Builder
	b.WriteString("Language Servers:\n")
	m := s.Entry.Manifest
	conflicts := a.pluginLanguageServerConflicts()[m.ID]
	for _, ls := range m.LanguageServers {
		key := pluginLSPServerKey(m.ID, ls.ID)
		st, detail, _ := a.languageServerStateText(key)
		resolved, err := ls.Resolve(s.Entry.Directory, a.effectivePluginSettings(m.ID), m)
		cmdLine := ls.Command
		if err == nil {
			cmdLine = resolved.Command
			if len(resolved.Args) > 0 {
				cmdLine += " " + strings.Join(resolved.Args, " ")
			}
		} else {
			st = "config error"
			detail = err.Error()
		}
		fmt.Fprintf(&b, "  [%s] %s (%s)\n", ls.ID, st, formatLSPTargetPatterns(ls))
		fmt.Fprintf(&b, "    Command: %s\n", cmdLine)
		if detail != "" {
			fmt.Fprintf(&b, "    Status:  %s\n", detail)
		}
		if stderr := a.languageServerRecentStderr(key); stderr != "" {
			b.WriteString("    Recent LSP stderr:\n")
			for _, line := range strings.Split(stderr, "\n") {
				b.WriteString("      " + line + "\n")
			}
		}
	}
	if len(conflicts) > 0 {
		b.WriteString("  Conflicts:\n")
		for _, c := range conflicts {
			b.WriteString("    - " + c + "\n")
		}
	}
	return b.String()
}

type remoteLookPathResult struct {
	Path        string
	Tag         string
	Err         error
	Pending     bool
	Unsupported bool
	Interrupted bool
	Stale       bool
}

func samePluginSettingMap(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func (a *App) formatPluginLanguageServerCheck(entry plugin.Entry, isRemote bool, authority string, editGlobal bool, settings map[string]any, remoteLookups map[string]remoteLookPathResult) string {
	m := entry.Manifest
	conflicts := a.pluginLanguageServerConflicts()[m.ID]
	var b strings.Builder
	fmt.Fprintf(&b, "Plugin: %s v%s\n", m.Name, m.Version)
	if isRemote {
		fmt.Fprintf(&b, "Target: Remote-SSH (%s)\n", authority)
		if editGlobal {
			b.WriteString("Scope:  Global defaults\n\n")
		} else {
			fmt.Fprintf(&b, "Scope:  SSH %s (effective)\n\n", authority)
		}
	} else {
		b.WriteString("Target: Local workspace\n\n")
	}
	for _, ls := range m.LanguageServers {
		key := pluginLSPServerKey(m.ID, ls.ID)
		resolved, err := ls.Resolve(entry.Directory, settings, m)
		fmt.Fprintf(&b, "Server: %s (%s)\n", ls.ID, formatLSPTargetPatterns(ls))
		if err != nil {
			fmt.Fprintf(&b, "  Config error: %v\n\n", err)
			continue
		}
		cmdDisplay := resolved.Command
		if len(resolved.Args) > 0 {
			cmdDisplay += " " + strings.Join(resolved.Args, " ")
		}
		fmt.Fprintf(&b, "  Command: %s\n", cmdDisplay)
		fmt.Fprintf(&b, "  Init timeout: %ds\n", resolved.InitTimeoutSeconds)
		if isRemote {
			if resolved.IsPluginRelativeCmd {
				b.WriteString("  Binary:  UNSUPPORTED on Remote-SSH (configure a remote binary path)\n")
			} else if res, ok := remoteLookups[ls.ID]; ok {
				switch {
				case res.Pending:
					b.WriteString("  Binary:  Checking on remote host…\n")
				case res.Interrupted:
					b.WriteString("  Binary:  INTERRUPTED (workspace connection changed; choose Check Again to retry)\n")
				case res.Stale:
					b.WriteString("  Binary:  OUTDATED (settings changed while checking; choose Check Again to retry)\n")
				case res.Unsupported:
					b.WriteString("  Binary:  Resolved on remote host PATH when opened\n")
				case res.Err == nil:
					if res.Tag != "" {
						fmt.Fprintf(&b, "  Binary:  OK (%s %s)\n", res.Path, res.Tag)
					} else {
						fmt.Fprintf(&b, "  Binary:  OK (%s)\n", res.Path)
					}
				default:
					fmt.Fprintf(&b, "  Binary:  MISSING (%v)\n", res.Err)
				}
			} else {
				b.WriteString("  Binary:  Resolved on remote host PATH when opened\n")
			}
		} else {
			execOpts := a.currentToolExecOptions()
			if res, lookErr := a.workspace().ResolveTool(a.ctx, toolpath.ResolveRequest{
				Primary:           toolpath.Candidate{Command: resolved.Command},
				WorkspaceRoot:     a.root,
				Trusted:           execOpts.Trusted,
				AllowProjectLocal: true,
				PythonPath:        execOpts.PythonPath,
				ExtraPaths:        execOpts.ExtraPaths,
				ToolOverrides:     execOpts.ToolOverrides,
			}); lookErr == nil {
				fmt.Fprintf(&b, "  Binary:  OK (%s %s)\n", res.Path, res.Tag())
			} else {
				fmt.Fprintf(&b, "  Binary:  MISSING (%v)\n", lookErr)
			}
		}
		st, detail, _ := a.languageServerStateText(key)
		fmt.Fprintf(&b, "  Runtime: %s · %s\n", st, detail)
		if stderr := a.languageServerRecentStderr(key); stderr != "" {
			b.WriteString("  Recent stderr:\n")
			for _, line := range strings.Split(stderr, "\n") {
				b.WriteString("    " + line + "\n")
			}
		}
		b.WriteString("\n")
	}
	if len(conflicts) > 0 {
		b.WriteString("Extension conflicts:\n")
		for _, c := range conflicts {
			b.WriteString("  - " + c + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func (a *App) checkPluginLanguageServers(entry plugin.Entry) {
	a.checkPluginLanguageServersWithScope(entry, false, false)
}

func (a *App) checkPluginLanguageServersWithScope(entry plugin.Entry, editGlobal bool, fromConfigure bool) {
	m := entry.Manifest
	if !m.HasLanguageServers() {
		a.notify(m.Name + " declares no language servers")
		return
	}
	ws := a.workspace()
	target := ws.Target()
	isRemote := target.IsRemote
	authority := target.Authority()
	if !isRemote {
		editGlobal = true
	}
	var baseItems []item
	if fromConfigure {
		baseItems = []item{
			{Label: "Check Again", Action: func() { a.checkPluginLanguageServersWithScope(entry, editGlobal, true) }},
			{Label: "Back to Configure", Action: func() { a.configurePluginWithScope(m, editGlobal) }},
		}
	}
	openDialog := func(body string, items []item) *modal {
		if len(items) == 0 {
			a.showText(m.Name+" · Language Server Check", body)
			return a.modal
		}
		dlg := &modal{
			Title:      m.Name + " · Language Server Check",
			AutoHeight: true,
			Body:       strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n"),
			Items:      items,
			Hint:       "↑/↓ choose · Enter opens · Esc closes",
		}
		a.setModal(dlg)
		return dlg
	}
	settings := a.pluginSettingsForScope(m.ID, editGlobal)
	if !isRemote {
		openDialog(a.formatPluginLanguageServerCheck(entry, false, "", true, settings, nil), baseItems)
		return
	}

	pendingLookups := make(map[string]remoteLookPathResult)
	type probeTarget struct {
		serverID string
		command  string
	}
	var toProbe []probeTarget
	for _, ls := range m.LanguageServers {
		resolved, err := ls.Resolve(entry.Directory, settings, m)
		if err != nil || resolved.IsPluginRelativeCmd || strings.TrimSpace(resolved.Command) == "" {
			continue
		}
		pendingLookups[ls.ID] = remoteLookPathResult{Pending: true}
		toProbe = append(toProbe, probeTarget{serverID: ls.ID, command: resolved.Command})
	}

	dlg := openDialog(a.formatPluginLanguageServerCheck(entry, true, authority, editGlobal, settings, pendingLookups), baseItems)
	if len(toProbe) == 0 {
		return
	}
	wsGen := a.workspaceGen
	execOpts := a.currentToolExecOptions()
	root := a.root
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
		defer cancel()
		results := make(map[string]remoteLookPathResult, len(toProbe))
		for _, pt := range toProbe {
			res, err := ws.ResolveTool(ctx, toolpath.ResolveRequest{
				Primary:           toolpath.Candidate{Command: pt.command},
				WorkspaceRoot:     root,
				Trusted:           execOpts.Trusted,
				AllowProjectLocal: true,
				PythonPath:        execOpts.PythonPath,
				ExtraPaths:        execOpts.ExtraPaths,
				ToolOverrides:     execOpts.ToolOverrides,
			})
			if errors.Is(err, workspace.ErrUnsupported) {
				found, lookErr := ws.LookPath(ctx, pt.command)
				if errors.Is(lookErr, workspace.ErrUnsupported) {
					results[pt.serverID] = remoteLookPathResult{Unsupported: true}
				} else {
					results[pt.serverID] = remoteLookPathResult{Path: found, Err: lookErr}
				}
			} else if err != nil {
				results[pt.serverID] = remoteLookPathResult{Err: err}
			} else {
				results[pt.serverID] = remoteLookPathResult{Path: res.Path, Tag: res.Tag()}
			}
		}
		a.post(func() {
			if a.modal != dlg {
				return
			}
			setRetryItems := func(body string) {
				dlg.Body = strings.Split(body, "\n")
				dlg.AutoHeight = true
				dlg.BodyTop, dlg.Top = 0, 0
				items := []item{{Label: "Check Again", Action: func() { a.checkPluginLanguageServersWithScope(entry, editGlobal, fromConfigure) }}}
				if fromConfigure {
					items = append(items, item{Label: "Back to Configure", Action: func() { a.configurePluginWithScope(m, editGlobal) }})
				}
				dlg.Items = items
				dlg.Hint = "↑/↓ choose · Enter retries · Esc closes"
				a.filterModal()
				a.invalidate()
			}
			if a.workspaceGen != wsGen {
				interrupted := make(map[string]remoteLookPathResult, len(toProbe))
				for _, pt := range toProbe {
					interrupted[pt.serverID] = remoteLookPathResult{Interrupted: true}
				}
				setRetryItems(a.formatPluginLanguageServerCheck(entry, true, authority, editGlobal, settings, interrupted))
				return
			}
			curSettings := a.pluginSettingsForScope(m.ID, editGlobal)
			if !samePluginSettingMap(curSettings, settings) {
				stale := make(map[string]remoteLookPathResult, len(m.LanguageServers))
				for _, ls := range m.LanguageServers {
					stale[ls.ID] = remoteLookPathResult{Stale: true}
				}
				setRetryItems(a.formatPluginLanguageServerCheck(entry, true, authority, editGlobal, curSettings, stale))
				return
			}
			body := a.formatPluginLanguageServerCheck(entry, true, authority, editGlobal, settings, results)
			dlg.Body = strings.Split(body, "\n")
			a.invalidate()
		})
	}()
}
