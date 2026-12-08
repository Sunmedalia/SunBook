package lsp

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
)

// FileChangeType constants from the LSP 3.17 specification.
const (
	FileChangeCreated = 1
	FileChangeChanged = 2
	FileChangeDeleted = 3
)

// WatchKind bitmask constants from the LSP 3.17 specification.
const (
	WatchKindCreate = 1
	WatchKindChange = 2
	WatchKindDelete = 4
	WatchKindAll    = WatchKindCreate | WatchKindChange | WatchKindDelete
)

// FileEvent describes one filesystem change sent via workspace/didChangeWatchedFiles.
type FileEvent struct {
	URI  string `json:"uri"`
	Type int    `json:"type"`
}

// FileSystemWatcher represents a dynamically registered LSP watched-files glob.
type FileSystemWatcher struct {
	BaseDir string
	Pattern string
	Kind    int
}

// DocumentFilter matches documents for dynamic LSP capability registrations.
type DocumentFilter struct {
	Language string `json:"language,omitempty"`
	Scheme   string `json:"scheme,omitempty"`
	Pattern  string `json:"pattern,omitempty"`
}

func (f *DocumentFilter) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var lang string
		if err := json.Unmarshal(data, &lang); err != nil {
			return err
		}
		*f = DocumentFilter{Language: lang}
		return nil
	}
	type alias DocumentFilter
	var obj alias
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	*f = DocumentFilter(obj)
	return nil
}

type completionProviderOptions struct {
	DocumentSelector  []DocumentFilter `json:"documentSelector,omitempty"`
	TriggerCharacters []string         `json:"triggerCharacters"`
	ResolveProvider   bool             `json:"resolveProvider"`
}

func matchesDocumentSelector(filters []DocumentFilter, root, path, langID string) bool {
	if len(filters) == 0 {
		return true
	}
	cleanPath := ""
	if path != "" {
		cleanPath = filepath.Clean(path)
	}
	for _, f := range filters {
		if f.Scheme != "" && f.Scheme != "*" && f.Scheme != "file" {
			continue
		}
		if f.Language != "" && f.Language != "*" {
			if langID == "" || langID != f.Language {
				continue
			}
		}
		if f.Pattern != "" {
			if cleanPath == "" || !matchLSPWatcher(FileSystemWatcher{
				BaseDir: root,
				Pattern: f.Pattern,
				Kind:    WatchKindAll,
			}, cleanPath) {
				continue
			}
		}
		return true
	}
	return false
}

func (c *Client) sortedDynamicCompletionLocked() []completionProviderOptions {
	if len(c.dynamicCompletion) == 0 {
		return nil
	}
	ids := make([]string, 0, len(c.dynamicCompletion))
	for id := range c.dynamicCompletion {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]completionProviderOptions, 0, len(ids))
	for _, id := range ids {
		out = append(out, c.dynamicCompletion[id])
	}
	return out
}

func (c *Client) registerCapability(params json.RawMessage) {
	var payload struct {
		Registrations []struct {
			ID              string          `json:"id"`
			Method          string          `json:"method"`
			RegisterOptions json.RawMessage `json:"registerOptions"`
		} `json:"registrations"`
	}
	if len(params) == 0 || json.Unmarshal(params, &payload) != nil {
		return
	}
	compChanged := false
	for _, reg := range payload.Registrations {
		if reg.ID == "" {
			continue
		}
		switch reg.Method {
		case "workspace/didChangeWatchedFiles":
			watchers := parseFileSystemWatchers(reg.RegisterOptions, c.root)
			c.handlerMu.Lock()
			if c.watchedFiles == nil {
				c.watchedFiles = make(map[string][]FileSystemWatcher)
			}
			c.watchedFiles[reg.ID] = watchers
			c.handlerMu.Unlock()
		case "textDocument/completion":
			var opts completionProviderOptions
			if len(reg.RegisterOptions) > 0 {
				_ = json.Unmarshal(reg.RegisterOptions, &opts)
			}
			c.handlerMu.Lock()
			if c.dynamicCompletion == nil {
				c.dynamicCompletion = make(map[string]completionProviderOptions)
			}
			c.dynamicCompletion[reg.ID] = opts
			compChanged = true
			c.handlerMu.Unlock()
		}
	}
	if compChanged {
		c.handlerMu.RLock()
		cb := c.onCapabilityChange
		c.handlerMu.RUnlock()
		if cb != nil {
			cb()
		}
	}
}

func (c *Client) unregisterCapability(params json.RawMessage) {
	var payload struct {
		Unregistrations []struct {
			ID     string `json:"id"`
			Method string `json:"method"`
		} `json:"unregisterations"`
	}
	if len(params) == 0 || json.Unmarshal(params, &payload) != nil {
		return
	}
	compChanged := false
	var cb func()
	c.handlerMu.Lock()
	for _, unreg := range payload.Unregistrations {
		if unreg.Method == "workspace/didChangeWatchedFiles" || unreg.Method == "" {
			delete(c.watchedFiles, unreg.ID)
		}
		if unreg.Method == "textDocument/completion" || unreg.Method == "" {
			if _, exists := c.dynamicCompletion[unreg.ID]; exists {
				delete(c.dynamicCompletion, unreg.ID)
				compChanged = true
			}
		}
	}
	if compChanged {
		cb = c.onCapabilityChange
	}
	c.handlerMu.Unlock()
	if cb != nil {
		cb()
	}
}

func parseFileSystemWatchers(raw json.RawMessage, defaultRoot string) []FileSystemWatcher {
	if len(raw) == 0 {
		return nil
	}
	var opts struct {
		Watchers []struct {
			GlobPattern json.RawMessage `json:"globPattern"`
			Kind        *int            `json:"kind,omitempty"`
		} `json:"watchers"`
	}
	if json.Unmarshal(raw, &opts) != nil {
		return nil
	}
	out := make([]FileSystemWatcher, 0, len(opts.Watchers))
	for _, w := range opts.Watchers {
		base, pat := parseGlobPattern(w.GlobPattern, defaultRoot)
		if pat == "" {
			continue
		}
		kind := WatchKindAll
		if w.Kind != nil && *w.Kind > 0 {
			kind = *w.Kind
		}
		out = append(out, FileSystemWatcher{
			BaseDir: base,
			Pattern: pat,
			Kind:    kind,
		})
	}
	return out
}

func parseGlobPattern(raw json.RawMessage, defaultRoot string) (string, string) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", ""
	}
	if trimmed[0] == '"' {
		var pat string
		if json.Unmarshal(raw, &pat) == nil {
			return defaultRoot, pat
		}
		return "", ""
	}
	if trimmed[0] == '{' {
		var rel struct {
			BaseURI json.RawMessage `json:"baseUri"`
			Pattern string          `json:"pattern"`
		}
		if json.Unmarshal(raw, &rel) != nil || rel.Pattern == "" {
			return "", ""
		}
		base := defaultRoot
		baseRaw := strings.TrimSpace(string(rel.BaseURI))
		if len(baseRaw) > 0 {
			if baseRaw[0] == '"' {
				var u string
				if json.Unmarshal(rel.BaseURI, &u) == nil {
					if p := Path(u); p != "" {
						base = p
					}
				}
			} else if baseRaw[0] == '{' {
				var wf struct {
					URI string `json:"uri"`
				}
				if json.Unmarshal(rel.BaseURI, &wf) == nil {
					if p := Path(wf.URI); p != "" {
						base = p
					}
				}
			}
		}
		return base, rel.Pattern
	}
	return "", ""
}

// HasWatchedFiles reports whether the server registered at least one
// workspace/didChangeWatchedFiles watcher.
func (c *Client) HasWatchedFiles() bool {
	if c == nil {
		return false
	}
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	for _, ws := range c.watchedFiles {
		if len(ws) > 0 {
			return true
		}
	}
	return false
}

// MatchesWatchedFile reports whether path and changeType (FileChangeCreated/Changed/Deleted)
// match any watcher dynamically registered by this language server.
func (c *Client) MatchesWatchedFile(path string, changeType int) bool {
	if c == nil || path == "" {
		return false
	}
	var wantKind int
	switch changeType {
	case FileChangeCreated:
		wantKind = WatchKindCreate
	case FileChangeChanged:
		wantKind = WatchKindChange
	case FileChangeDeleted:
		wantKind = WatchKindDelete
	default:
		return false
	}
	clean := filepath.Clean(path)
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	for _, ws := range c.watchedFiles {
		for _, w := range ws {
			if w.Kind&wantKind == 0 {
				continue
			}
			if matchLSPWatcher(w, clean) {
				return true
			}
		}
	}
	return false
}

// NotifyWatchedFiles filters events against this client's registered watchers
// and sends workspace/didChangeWatchedFiles when at least one matches.
func (c *Client) NotifyWatchedFiles(events []FileEvent) {
	if c == nil || len(events) == 0 || !c.HasWatchedFiles() {
		return
	}
	matched := make([]FileEvent, 0, len(events))
	for _, ev := range events {
		p := Path(ev.URI)
		if p == "" {
			continue
		}
		if c.MatchesWatchedFile(p, ev.Type) {
			matched = append(matched, ev)
		}
	}
	if len(matched) == 0 {
		return
	}
	c.Notify("workspace/didChangeWatchedFiles", map[string]any{
		"changes": matched,
	})
}

func matchLSPWatcher(w FileSystemWatcher, cleanPath string) bool {
	pat := filepath.ToSlash(w.Pattern)
	if pat == "" {
		return false
	}
	expanded := expandGlobBraces(pat)
	slashPath := filepath.ToSlash(cleanPath)
	relPath := ""
	if w.BaseDir != "" {
		if rel, err := filepath.Rel(filepath.Clean(w.BaseDir), cleanPath); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			relPath = filepath.ToSlash(rel)
		}
	}
	baseName := filepath.Base(cleanPath)
	for _, p := range expanded {
		if strings.HasPrefix(p, "/") {
			if matchDoubleStar(p, slashPath) {
				return true
			}
			continue
		}
		if strings.Contains(p, "/") {
			if relPath != "" && matchDoubleStar(p, relPath) {
				return true
			}
			if matchDoubleStar(p, slashPath) {
				return true
			}
		} else {
			if matchLSPGlobSegment(p, baseName) {
				return true
			}
		}
	}
	return false
}

// expandGlobBraces expands one level of `{a,b,c}` brace groups (common in LSP globs like `**/*.{go,mod,sum}`).
func expandGlobBraces(pat string) []string {
	open := strings.IndexByte(pat, '{')
	if open < 0 {
		return []string{pat}
	}
	close := strings.IndexByte(pat[open:], '}')
	if close < 0 {
		return []string{pat}
	}
	close += open
	prefix := pat[:open]
	suffix := pat[close+1:]
	alts := strings.Split(pat[open+1:close], ",")
	var out []string
	for _, alt := range alts {
		out = append(out, expandGlobBraces(prefix+alt+suffix)...)
		if len(out) >= 64 {
			break
		}
	}
	return out
}

// matchDoubleStar matches slash-separated path against glob pat supporting `**`.
func matchDoubleStar(pat, path string) bool {
	pSegs := strings.Split(strings.TrimPrefix(pat, "/"), "/")
	sSegs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	return matchSegments(pSegs, sSegs)
}

func matchSegments(pSegs, sSegs []string) bool {
	for len(pSegs) > 0 {
		if pSegs[0] == "**" {
			// Collapse consecutive "**".
			for len(pSegs) > 1 && pSegs[1] == "**" {
				pSegs = pSegs[1:]
			}
			if len(pSegs) == 1 {
				return true
			}
			for i := 0; i <= len(sSegs); i++ {
				if matchSegments(pSegs[1:], sSegs[i:]) {
					return true
				}
			}
			return false
		}
		if len(sSegs) == 0 {
			return false
		}
		if !matchLSPGlobSegment(pSegs[0], sSegs[0]) {
			return false
		}
		pSegs = pSegs[1:]
		sSegs = sSegs[1:]
	}
	return len(sSegs) == 0
}

// matchLSPGlobSegment matches a single path segment against an LSP 3.17 glob
// segment supporting '*', '?', backslash escapes, and character classes with
// both LSP '[!...]' and '[^...]' negation syntax.
func matchLSPGlobSegment(pattern, name string) bool {
	p := []rune(pattern)
	s := []rune(name)
	pi, si := 0, 0
	starP, starS := -1, -1

	for si < len(s) {
		if pi < len(p) {
			switch p[pi] {
			case '*':
				starP = pi
				starS = si
				pi++
				continue
			case '?':
				pi++
				si++
				continue
			case '[':
				matched, nextP, ok := matchLSPCharClass(p, pi, s[si])
				if !ok {
					return false
				}
				if matched {
					pi = nextP
					si++
					continue
				}
			case '\\':
				if pi+1 >= len(p) {
					return false
				}
				if p[pi+1] == s[si] {
					pi += 2
					si++
					continue
				}
			default:
				if p[pi] == s[si] {
					pi++
					si++
					continue
				}
			}
		}
		if starP >= 0 {
			starS++
			si = starS
			pi = starP + 1
			continue
		}
		return false
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

func matchLSPCharClass(p []rune, start int, ch rune) (matched bool, next int, ok bool) {
	i := start + 1
	if i >= len(p) {
		return false, 0, false
	}
	negate := false
	if p[i] == '!' || p[i] == '^' {
		negate = true
		i++
	}
	if i >= len(p) {
		return false, 0, false
	}
	inClass := false
	first := true
	for i < len(p) {
		if p[i] == ']' && !first {
			if negate {
				inClass = !inClass
			}
			return inClass, i + 1, true
		}
		first = false
		lo := p[i]
		if lo == '\\' {
			i++
			if i >= len(p) {
				return false, 0, false
			}
			lo = p[i]
		}
		i++
		if i+1 < len(p) && p[i] == '-' && p[i+1] != ']' {
			i++ // skip '-'
			hi := p[i]
			if hi == '\\' {
				i++
				if i >= len(p) {
					return false, 0, false
				}
				hi = p[i]
			}
			i++
			if lo <= hi && ch >= lo && ch <= hi {
				inClass = true
			}
		} else if ch == lo {
			inClass = true
		}
	}
	return false, 0, false
}
