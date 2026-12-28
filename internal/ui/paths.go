package ui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"sunbook/internal/lsp"
)

func (a *App) workspaceOS() string {
	return runtime.GOOS
}

func (a *App) lspURI(path string) string {
	return lsp.URI(path)
}

func (a *App) lspPath(uri string) string {
	return lsp.Path(uri)
}

func (a *App) pathJoin(elem ...string) string {
	return filepath.Join(elem...)
}

func (a *App) pathDir(p string) string {
	return filepath.Dir(p)
}

func (a *App) pathBase(p string) string {
	return filepath.Base(p)
}

func (a *App) pathClean(p string) string {
	return filepath.Clean(p)
}

func (a *App) pathIsAbs(p string) bool {
	return filepath.IsAbs(p)
}

func (a *App) pathRel(base, target string) (string, error) {
	return filepath.Rel(base, target)
}

func (a *App) pathToSlash(p string) string {
	return filepath.ToSlash(p)
}

func (a *App) pathSep() string {
	return string(filepath.Separator)
}

func (a *App) hasTrailingPathSep(p string) bool {
	return strings.HasSuffix(p, "/") || (os.PathSeparator != '/' && strings.HasSuffix(p, string(os.PathSeparator)))
}

func (a *App) splitHomePrefix(p string) (rest string, ok bool) {
	return splitHomePrefix(p)
}

func splitHomePrefix(p string) (rest string, ok bool) {
	switch {
	case p == "~":
		return "", true
	case strings.HasPrefix(p, "~/"):
		return p[2:], true
	case strings.HasPrefix(p, `~\`):
		return p[2:], true
	default:
		return "", false
	}
}

func isWindowsDrivePrefix(s string) bool {
	if len(s) < 3 {
		return false
	}
	c := s[0]
	return ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/')
}
