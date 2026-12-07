package ui

import (
	"context"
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
	if a.dirSymCache == nil {
		return
	}
	a.dirSymCache.gen++
	clear(a.dirSymCache.entries)
}

func (a *App) invalidateDirSymbols(dir string) {
	if a.dirSymCache == nil || dir == "" {
		return
	}
	dir = filepath.Clean(dir)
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
	dir := filepath.Clean(filepath.Dir(d.Path))
	langFamily := syntax.LanguageFamily(d.Path)
	if dir == "" || dir == "." || langFamily == "" {
		return nil
	}
	cache := a.ensureDirSymbolCache()
	key := dirSymbolCacheKey{dir: dir, langFamily: langFamily}
	entry := cache.entries[key]
	if entry != nil && !entry.loading && !entry.fetchedAt.IsZero() && time.Since(entry.fetchedAt) < dirSymbolCacheTTL {
		return entry.symbols
	}
	if entry == nil || !entry.loading {
		a.warmDirSymbols(dir, langFamily)
	}
	if entry != nil {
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
				if !hasOldest || e.fetchedAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = e.fetchedAt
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
	entry.loading = true
	entry.gen++
	entryGen := entry.gen
	cacheGen := cache.gen
	wsGen := a.workspaceGen
	ws := a.workspace()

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
				fullPath := filepath.Join(dir, f.name)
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

		a.postQuiet(func() {
			if a.workspaceGen != wsGen || a.dirSymCache == nil || a.dirSymCache.gen != cacheGen {
				return
			}
			cur, ok := a.dirSymCache.entries[key]
			if !ok || cur != entry || cur.gen != entryGen {
				return
			}
			cur.symbols = out
			cur.fetchedAt = time.Now()
			cur.loading = false

			// If a local completion popup is still open on a document in this
			// directory, refresh it smoothly with the newly indexed sibling symbols.
			if c := a.completion; c != nil && !c.FromLSP && c.Doc != nil && c.Doc.Path != "" {
				if filepath.Clean(filepath.Dir(c.Doc.Path)) == dir && syntax.LanguageFamily(c.Doc.Path) == langFamily {
					if a.view() != nil && a.view().Doc == c.Doc && c.Doc.Buffer.Version == c.Version {
						a.applyLocalCompletion(c.Doc, a.view().Head(), c.Anchor, c.MemberCtx, c.Receiver, false)
					}
				}
			}
		})
	}()
}

// isShareableCrossFileSymbol keeps declarations and member fields/methods from
// sibling files while excluding function-local parameters and local variables.
func isShareableCrossFileSymbol(sym syntax.CompletionSymbol) bool {
	if sym.Name == "" {
		return false
	}
	if sym.Detail == "param" {
		return false
	}
	if sym.IsMember {
		return true
	}
	// Kind 6 is Variable; exclude local variables from cross-file sharing while
	// keeping functions (3), methods (2), fields (5), types (7/8/13/22), consts (21),
	// enum members (20), and modules (9).
	return sym.Kind != 6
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
