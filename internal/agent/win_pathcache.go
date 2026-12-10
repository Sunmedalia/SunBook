package agent

import (
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const maxWindowsPathCacheEntries = 256

type dirStamp struct {
	dir     string
	exists  bool
	mtimeNs int64
}

type winPathCacheKey struct {
	pathHash uint64
	pathext  string
	cwdKey   string
	cmdLower string
}

type winPathCacheEntry struct {
	resolved   string
	prefixDirs []dirStamp
}

// WindowsPathCache caches executable resolution across PATH and PATHEXT while
// checking directory modification times of all searched prefix directories so
// newly added binaries that shadow earlier PATH entries or cwd tools invalidate
// cached entries immediately.
type WindowsPathCache struct {
	mu      sync.Mutex
	entries map[winPathCacheKey]winPathCacheEntry
}

var defaultWindowsPathCache = NewWindowsPathCache()

// NewWindowsPathCache constructs an empty WindowsPathCache.
func NewWindowsPathCache() *WindowsPathCache {
	return &WindowsPathCache{
		entries: make(map[winPathCacheKey]winPathCacheEntry, 32),
	}
}

func isWin32RunnableExt(extLower string) bool {
	switch extLower {
	case ".com", ".exe", ".bat", ".cmd":
		return true
	}
	return false
}

func parsePathExtList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	seen := make(map[string]bool, 4)
	var exts []string
	for _, part := range strings.Split(raw, ";") {
		t := strings.TrimSpace(part)
		if t == "" {
			continue
		}
		if !strings.HasPrefix(t, ".") {
			t = "." + t
		}
		t = strings.ToLower(t)
		if isWin32RunnableExt(t) && !seen[t] {
			seen[t] = true
			exts = append(exts, t)
		}
	}
	if len(exts) == 0 {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	return exts
}

func lookupEnvCI(env []string, name string) (string, bool) {
	var found string
	ok := false
	for _, kv := range env {
		k, v, has := strings.Cut(kv, "=")
		if has && strings.EqualFold(k, name) {
			found = v
			ok = true
		}
	}
	return found, ok
}

func statDirStamp(dir string) dirStamp {
	info, err := os.Stat(dir)
	if err != nil {
		return dirStamp{dir: dir, exists: false}
	}
	return dirStamp{dir: dir, exists: true, mtimeNs: info.ModTime().UnixNano()}
}

func isRegularFilePath(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func resolveCandidateInDir(candidate string, exts []string) (string, bool) {
	extLower := strings.ToLower(filepath.Ext(candidate))
	if isWin32RunnableExt(extLower) {
		if isRegularFilePath(candidate) {
			return candidate, true
		}
		for _, pe := range exts {
			withExt := candidate + pe
			if isRegularFilePath(withExt) {
				return withExt, true
			}
		}
		return "", false
	}
	for _, pe := range exts {
		withExt := candidate + pe
		if isRegularFilePath(withExt) {
			return withExt, true
		}
	}
	if extLower == "" && isRegularFilePath(candidate) {
		return candidate, true
	}
	return "", false
}

func hashStringFNV64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func splitWindowsPathList(pathVal string, listSep rune) []string {
	if pathVal == "" {
		return nil
	}
	sepStr := string(listSep)
	rawParts := strings.Split(pathVal, sepStr)
	out := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		p = strings.TrimSpace(strings.Trim(p, `"`))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Resolve resolves cmdName against cwd and env's PATH/PATHEXT using the
// provided path list separator (';' on Windows).
func (c *WindowsPathCache) Resolve(cmdName, cwd string, env []string, listSep rune) (string, error) {
	if cmdName == "" || strings.ContainsRune(cmdName, 0) {
		return "", fmt.Errorf("%s: command not found", cmdName)
	}
	pathExtRaw, _ := lookupEnvCI(env, "PATHEXT")
	exts := parsePathExtList(pathExtRaw)

	if strings.ContainsAny(cmdName, `/\:`) {
		p := filepath.FromSlash(strings.ReplaceAll(cmdName, `\`, "/"))
		cand := p
		if !filepath.IsAbs(cand) && cwd != "" {
			cand = filepath.Join(cwd, cand)
		}
		if hit, ok := resolveCandidateInDir(cand, exts); ok {
			return hit, nil
		}
		return "", fmt.Errorf("%s: command not found", cmdName)
	}

	pathVar, _ := lookupEnvCI(env, "PATH")
	pathHash := hashStringFNV64(pathVar)
	pathextKey := strings.Join(exts, ";")
	segments := splitWindowsPathList(pathVar, listSep)
	pathHasRelative := false
	for _, seg := range segments {
		if !filepath.IsAbs(seg) {
			pathHasRelative = true
			break
		}
	}
	cwdKey := strings.ToLower(filepath.Clean(cwd))
	cmdLower := strings.ToLower(cmdName)

	// Fast-path cache check: check cwd-specific entry before global entry so
	// project-local executables shadow PATH.
	c.mu.Lock()
	var hitKey winPathCacheKey
	var hitEntry winPathCacheEntry
	var hasHit bool
	cwdCacheKey := winPathCacheKey{pathHash: pathHash, pathext: pathextKey, cwdKey: cwdKey, cmdLower: cmdLower}
	if entry, ok := c.entries[cwdCacheKey]; ok {
		hitKey, hitEntry, hasHit = cwdCacheKey, entry, true
	} else if !pathHasRelative {
		globalKey := winPathCacheKey{pathHash: pathHash, pathext: pathextKey, cwdKey: "", cmdLower: cmdLower}
		if entry, ok := c.entries[globalKey]; ok {
			hitKey, hitEntry, hasHit = globalKey, entry, true
		}
	}
	c.mu.Unlock()

	if hasHit {
		fresh := true
		for _, stamp := range hitEntry.prefixDirs {
			cur := statDirStamp(stamp.dir)
			if cur.exists != stamp.exists || cur.mtimeNs != stamp.mtimeNs {
				fresh = false
				break
			}
		}
		if fresh && isRegularFilePath(hitEntry.resolved) {
			return hitEntry.resolved, nil
		}
		c.mu.Lock()
		delete(c.entries, hitKey)
		c.mu.Unlock()
	}

	// Build deduplicated search directory list (cwd first, then PATH).
	searchDirs := make([]string, 0, len(segments)+1)
	seenDir := make(map[string]bool, len(segments)+1)
	addDir := func(d string) {
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		low := strings.ToLower(clean)
		if !seenDir[low] {
			seenDir[low] = true
			searchDirs = append(searchDirs, clean)
		}
	}
	if cwd != "" {
		addDir(cwd)
	}
	for _, seg := range segments {
		if !filepath.IsAbs(seg) && cwd != "" {
			addDir(filepath.Join(cwd, seg))
		} else {
			addDir(seg)
		}
	}

	prefixDirs := make([]dirStamp, 0, len(searchDirs))
	var resolved string
	for _, dir := range searchDirs {
		prefixDirs = append(prefixDirs, statDirStamp(dir))
		if hit, ok := resolveCandidateInDir(filepath.Join(dir, cmdName), exts); ok {
			resolved = hit
			break
		}
	}
	if resolved == "" {
		return "", fmt.Errorf("%s: command not found", cmdName)
	}

	storeCWD := ""
	if pathHasRelative || (cwd != "" && strings.EqualFold(filepath.Clean(filepath.Dir(resolved)), filepath.Clean(cwd))) {
		storeCWD = cwdKey
	}
	storeKey := winPathCacheKey{
		pathHash: pathHash,
		pathext:  pathextKey,
		cwdKey:   storeCWD,
		cmdLower: cmdLower,
	}
	c.mu.Lock()
	if len(c.entries) >= maxWindowsPathCacheEntries {
		clear(c.entries)
	}
	c.entries[storeKey] = winPathCacheEntry{
		resolved:   resolved,
		prefixDirs: prefixDirs,
	}
	c.mu.Unlock()
	return resolved, nil
}
