package ui

import (
	"context"
	stdpath "path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sunbook/internal/editor"
	"sunbook/internal/syntax"
)

const (
	dirSymbolCacheMaxDirs      = 8
	dirSymbolCacheMaxFiles     = 24
	dirSymbolCacheMaxFileBytes = 128 * 1024
	dirSymbolCacheMaxFileSize  = 256 * 1024
	dirSymbolCacheMaxSymbols   = 2000
	dirSymbolCacheTTL          = 30 * time.Second
)

type dirCompletionSymbol struct {
	Symbol   syntax.CompletionSymbol
	FileBase string
}

type dirSymbolCacheKey struct {
	dir        string
	langFamily string
}

type dirSymbolCacheEntry struct {
	symbols   []dirCompletionSymbol
	fetchedAt time.Time
	lastUsed  time.Time
	loading   bool
	gen       int
}

type dirSymbolCache struct {
	entries map[dirSymbolCacheKey]*dirSymbolCacheEntry
	gen     int
}

func (a *App) ensureDirSymbolCache() *dirSymbolCache {
	if a.dirSymCache == nil {
		a.dirSymCache = &dirSymbolCache{
			entries: make(map[dirSymbolCacheKey]*dirSymbolCacheEntry),
		}
	}
	return a.dirSymCache
}

func (a *App) clearDirSymbols() {
	a.pendingLocalComp = nil
	if a.dirSymCache == nil {
		return
	}
	a.dirSymCache.gen++
	clear(a.dirSymCache.entries)
}

func (a *App) dirSymbolsLoading(d *editor.Document) bool {
	if a.dirSymCache == nil || d == nil || d.Path == "" || !syntax.IsCodeLanguage(d.Path) {
		return false
	}
	dir := a.pathClean(a.pathDir(d.Path))
	langFamily := syntax.LanguageFamily(d.Path)
	if dir == "" || dir == "." || langFamily == "" {
		return false
	}
	entry := a.dirSymCache.entries[dirSymbolCacheKey{dir: dir, langFamily: langFamily}]
	return entry != nil && entry.loading
}

func (a *App) invalidateDirSymbols(dir string) {
	if a.dirSymCache == nil || dir == "" {
		return
	}
	dir = a.pathClean(dir)
	for key, entry := range a.dirSymCache.entries {
		if key.dir == dir {
			entry.gen++
			delete(a.dirSymCache.entries, key)
		}
	}
}

// dirSymbolsFor returns cached AST declaration/member symbols for same-language
// sibling files in d's directory. If the cache is missing or stale it triggers
// a bounded background refresh (compatible with both local and Remote-SSH).
func (a *App) dirSymbolsFor(d *editor.Document) []dirCompletionSymbol {
	if d == nil || d.Path == "" || !syntax.IsCodeLanguage(d.Path) {
		return nil
	}
	dir := a.pathClean(a.pathDir(d.Path))
	langFamily := syntax.LanguageFamily(d.Path)
	if dir == "" || dir == "." || langFamily == "" {
		return nil
	}
	cache := a.ensureDirSymbolCache()
	key := dirSymbolCacheKey{dir: dir, langFamily: langFamily}
	entry := cache.entries[key]
	if entry != nil && !entry.loading && !entry.fetchedAt.IsZero() && time.Since(entry.fetchedAt) < dirSymbolCacheTTL {
		entry.lastUsed = time.Now()
		return entry.symbols
	}
	if entry == nil || !entry.loading {
		a.warmDirSymbols(dir, langFamily)
	}
	if entry != nil {
		entry.lastUsed = time.Now()
		return entry.symbols
	}
	return nil
}

func (a *App) warmDirSymbols(dir, langFamily string) {
	cache := a.ensureDirSymbolCache()
	key := dirSymbolCacheKey{dir: dir, langFamily: langFamily}
	entry := cache.entries[key]
	if entry != nil && entry.loading {
		return
	}
	if entry == nil {
		if len(cache.entries) >= dirSymbolCacheMaxDirs {
			var oldestKey dirSymbolCacheKey
			var oldestAt time.Time
			hasOldest := false
			for k, e := range cache.entries {
				if e.loading {
					continue
				}
				usedAt := e.lastUsed
				if usedAt.IsZero() {
					usedAt = e.fetchedAt
				}
				if !hasOldest || usedAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = usedAt
					hasOldest = true
				}
			}
			if hasOldest {
				cache.entries[oldestKey].gen++
				delete(cache.entries, oldestKey)
			}
		}
		entry = &dirSymbolCacheEntry{}
		cache.entries[key] = entry
	}
	entry.lastUsed = time.Now()
	entry.loading = true
	entry.gen++
	entryGen := entry.gen
	cacheGen := cache.gen
	wsGen := a.workspaceGen
	ws := a.workspace()
	remotePOSIX := usesRemotePOSIXTarget(ws.Target())

	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 3*time.Second)
		defer cancel()

		entries, err := ws.ReadDir(ctx, dir)
		var out []dirCompletionSymbol
		if err == nil && len(entries) > 0 {
			type candidateFile struct {
				name   string
				isTest bool
			}
			files := make([]candidateFile, 0, len(entries))
			for _, e := range entries {
				if e.IsDir || e.IsSymlink || e.Name == "" || strings.HasPrefix(e.Name, ".") {
					continue
				}
				if isSkippedGeneratedFile(e.Name) {
					continue
				}
				if syntax.LanguageFamily(e.Name) != langFamily {
					continue
				}
				files = append(files, candidateFile{
					name:   e.Name,
					isTest: isTestSourceFileName(e.Name),
				})
			}
			// Prioritize non-test source files first, deterministically sorted.
			sort.SliceStable(files, func(i, j int) bool {
				if files[i].isTest != files[j].isTest {
					return !files[i].isTest
				}
				return files[i].name < files[j].name
			})
			if len(files) > dirSymbolCacheMaxFiles {
				files = files[:dirSymbolCacheMaxFiles]
			}
			for _, f := range files {
				if ctx.Err() != nil || len(out) >= dirSymbolCacheMaxSymbols {
					break
				}
				var fullPath string
				if remotePOSIX {
					fullPath = stdpath.Join(dir, f.name)
				} else {
					fullPath = filepath.Join(dir, f.name)
				}
				prev, readErr := ws.ReadPreview(ctx, fullPath, dirSymbolCacheMaxFileBytes)
				if readErr != nil || len(prev.Data) == 0 || prev.Size > dirSymbolCacheMaxFileSize {
					continue
				}
				var syms []syntax.CompletionSymbol
				if syntax.Supported(fullPath) {
					if sdoc := syntax.Open(fullPath, prev.Data); sdoc != nil {
						syms = sdoc.CompletionSymbols()
						sdoc.Close()
					}
				} else {
					syms = syntax.ScanCodeDeclarations(fullPath, prev.Data)
				}
				for _, sym := range syms {
					if len(out) >= dirSymbolCacheMaxSymbols {
						break
					}
					if !isShareableCrossFileSymbol(sym) {
						continue
					}
					out = append(out, dirCompletionSymbol{
						Symbol:   sym,
						FileBase: f.name,
					})
				}
			}
		}

		readFailed := err != nil || ctx.Err() != nil

		a.postQuiet(func() {
			if a.workspaceGen != wsGen || a.dirSymCache == nil || a.dirSymCache.gen != cacheGen {
				return
			}
			cur, ok := a.dirSymCache.entries[key]
			if !ok || cur != entry || cur.gen != entryGen {
				return
			}
			cur.loading = false
			if readFailed {
				// Avoid caching transient ReadDir/timeout errors as empty for the full TTL.
				if cur.fetchedAt.IsZero() {
					delete(a.dirSymCache.entries, key)
				}
				if p := a.pendingLocalComp; p != nil && p.Dir == dir && p.LangFamily == langFamily {
					a.pendingLocalComp = nil
				}
				return
			}
			cur.symbols = out
			now := time.Now()
			cur.fetchedAt = now
			cur.lastUsed = now

			// If a local completion popup is already open on a document in this
			// directory, refresh it in-place with the newly indexed sibling symbols
			// so the user's current selection and scroll position are preserved.
			if c := a.completion; c != nil && !c.FromLSP && c.Doc != nil && c.Doc.Path != "" {
				if a.pathClean(a.pathDir(c.Doc.Path)) == dir && syntax.LanguageFamily(c.Doc.Path) == langFamily {
					if a.focus == "editor" && a.modal == nil && !a.isActiveDocReadOnly() &&
						a.view() != nil && a.view().Doc == c.Doc && c.Doc.Buffer.Version == c.Version &&
						len(a.view().Selections) == 1 && a.view().Selections[0].Empty() && a.view().Head() == c.Head {
						if client := a.opened[c.Doc]; client == nil || !client.SupportsCompletion(c.Doc.Path) {
							c.AllItems = a.collectLocalCompletions(c.Doc, c.Head, c.Anchor, c.MemberCtx, c.Receiver)
							c.SourceLabel = a.localCompletionSourceLabel(c.Doc)
							a.refilterCompletion()
						}
					}
				}
				return
			}

			// Otherwise, if a cold-cache local completion found no immediate match
			// while waiting on this directory index, re-evaluate it once indexed
			// after verifying document, cursor, buffer version, and cancellation state.
			if p := a.pendingLocalComp; p != nil && p.Dir == dir && p.LangFamily == langFamily {
				a.pendingLocalComp = nil
				if a.focus != "editor" || a.modal != nil || a.isActiveDocReadOnly() {
					return
				}
				v := a.view()
				if v == nil || v.Doc != p.Doc || p.Doc.Buffer == nil || p.Doc.Buffer.Version != p.Version {
					return
				}
				if len(v.Selections) != 1 || !v.Selections[0].Empty() || v.Head() != p.Head {
					return
				}
				if client := a.opened[p.Doc]; client != nil && client.SupportsCompletion(p.Doc.Path) {
					return
				}
				a.applyLocalCompletion(p.Doc, p.Head, p.Anchor, p.MemberCtx, p.Receiver, p.Manual)
			}
		})
	}()
}

// isShareableCrossFileSymbol keeps package/module-level declarations (including
// package-level variables) and member fields/methods from sibling files while
// excluding function-local parameters and function-body local variables.
func isShareableCrossFileSymbol(sym syntax.CompletionSymbol) bool {
	if sym.Name == "" {
		return false
	}
	if sym.IsMember {
		return true
	}
	if sym.Detail == "param" || sym.IsLocal {
		return false
	}
	return true
}

func isSkippedGeneratedFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".min.js") ||
		strings.HasSuffix(lower, ".min.css") ||
		strings.HasSuffix(lower, ".pb.go") ||
		strings.HasSuffix(lower, ".gen.go") ||
		strings.HasSuffix(lower, ".d.ts")
}

func isTestSourceFileName(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, "_test.go") ||
		strings.HasPrefix(lower, "test_") ||
		strings.Contains(lower, ".test.") ||
		strings.Contains(lower, ".spec.") ||
		strings.HasSuffix(lower, "test.java")
}
