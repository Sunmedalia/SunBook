package ui

import (
	stdpath "path"
	"path/filepath"
	"strings"
)

func (a *App) pathJoin(elem ...string) string {
	if a != nil && a.isRemote() {
		return stdpath.Join(elem...)
	}
	return filepath.Join(elem...)
}

func (a *App) pathDir(p string) string {
	if a != nil && a.isRemote() {
		return stdpath.Dir(p)
	}
	return filepath.Dir(p)
}

func (a *App) pathBase(p string) string {
	if a != nil && a.isRemote() {
		return stdpath.Base(p)
	}
	return filepath.Base(p)
}

func (a *App) pathClean(p string) string {
	if a != nil && a.isRemote() {
		return stdpath.Clean(p)
	}
	return filepath.Clean(p)
}

func (a *App) pathIsAbs(p string) bool {
	if a != nil && a.isRemote() {
		return stdpath.IsAbs(p)
	}
	return filepath.IsAbs(p)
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
