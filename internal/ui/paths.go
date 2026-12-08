package ui

import (
	"errors"
	"os"
	stdpath "path"
	"path/filepath"
	"runtime"
	"strings"

	"sunbook/internal/lsp"
	"sunbook/internal/workspace"
)

func (a *App) workspaceOS() string {
	if a != nil {
		if t := a.workspace().Target(); t.IsRemote {
			if t.OS != "" {
				return t.OS
			}
			return "linux"
		}
	}
	return runtime.GOOS
}

func usesRemotePOSIXTarget(t workspace.Target) bool {
	return t.IsRemote && t.OS != "windows"
}

func (a *App) usesRemotePOSIXPaths() bool {
	if a == nil {
		return false
	}
	return usesRemotePOSIXTarget(a.workspace().Target())
}

func (a *App) lspURI(path string) string {
	return lsp.URIForOS(path, a.workspaceOS())
}

func (a *App) lspPath(uri string) string {
	return lsp.PathForOS(uri, a.workspaceOS())
}

func (a *App) pathJoin(elem ...string) string {
	if a.usesRemotePOSIXPaths() {
		return stdpath.Join(elem...)
	}
	return filepath.Join(elem...)
}

func (a *App) pathDir(p string) string {
	if a.usesRemotePOSIXPaths() {
		return stdpath.Dir(p)
	}
	return filepath.Dir(p)
}

func (a *App) pathBase(p string) string {
	if a.usesRemotePOSIXPaths() {
		return stdpath.Base(p)
	}
	return filepath.Base(p)
}

func (a *App) pathClean(p string) string {
	if a.usesRemotePOSIXPaths() {
		return stdpath.Clean(p)
	}
	return filepath.Clean(p)
}

func (a *App) pathIsAbs(p string) bool {
	if a.usesRemotePOSIXPaths() {
		return stdpath.IsAbs(p)
	}
	return filepath.IsAbs(p)
}

func (a *App) pathRel(base, target string) (string, error) {
	if a.usesRemotePOSIXPaths() {
		return posixRel(base, target)
	}
	return filepath.Rel(base, target)
}

func (a *App) pathToSlash(p string) string {
	if a.usesRemotePOSIXPaths() {
		// Remote POSIX paths already use '/'; preserve literal backslashes in filenames.
		return p
	}
	return filepath.ToSlash(p)
}

func (a *App) pathSep() string {
	if a.usesRemotePOSIXPaths() {
		return "/"
	}
	return string(filepath.Separator)
}

func (a *App) hasTrailingPathSep(p string) bool {
	if a.usesRemotePOSIXPaths() {
		return strings.HasSuffix(p, "/")
	}
	return strings.HasSuffix(p, "/") || (os.PathSeparator != '/' && strings.HasSuffix(p, string(os.PathSeparator)))
}

func (a *App) splitHomePrefix(p string) (rest string, ok bool) {
	return splitHomePrefixFor(p, a.usesRemotePOSIXPaths())
}

func splitHomePrefix(p string) (rest string, ok bool) {
	return splitHomePrefixFor(p, false)
}

func splitHomePrefixFor(p string, remote bool) (rest string, ok bool) {
	switch {
	case p == "~":
		return "", true
	case strings.HasPrefix(p, "~/"):
		return p[2:], true
	case !remote && strings.HasPrefix(p, `~\`):
		return p[2:], true
	default:
		return "", false
	}
}

func posixRel(base, target string) (string, error) {
	base = stdpath.Clean(base)
	target = stdpath.Clean(target)
	if stdpath.IsAbs(base) != stdpath.IsAbs(target) {
		return "", errors.New("Rel: can't make target relative to base")
	}
	if base == target {
		return ".", nil
	}
	split := func(p string) []string {
		p = strings.TrimPrefix(p, "/")
		if p == "" || p == "." {
			return nil
		}
		return strings.Split(p, "/")
	}
	bParts := split(base)
	tParts := split(target)
	i := 0
	for i < len(bParts) && i < len(tParts) && bParts[i] == tParts[i] {
		i++
	}
	if i < len(bParts) && bParts[i] == ".." {
		return "", errors.New("Rel: can't make target relative to base")
	}
	var out []string
	for j := i; j < len(bParts); j++ {
		out = append(out, "..")
	}
	out = append(out, tParts[i:]...)
	if len(out) == 0 {
		return ".", nil
	}
	return strings.Join(out, "/"), nil
}

func isWindowsDrivePrefix(s string) bool {
	if len(s) < 3 {
		return false
	}
	c := s[0]
	return ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/')
}
