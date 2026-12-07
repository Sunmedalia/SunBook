package ui

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sunbook/internal/terminal"
	"sunbook/internal/text"
)

type terminalFileRef struct {
	Path string
	Line int // 1-based; 0 means unspecified
	Col  int // 1-based; 0 means unspecified
}

var (
	pythonTraceRe = regexp.MustCompile(`File "([^"]+)", line (\d+)`)
	parenLocRe    = regexp.MustCompile(`^(.+?)\((\d+)(?:,(\d+))?\)$`)
	colonLocRe    = regexp.MustCompile(`^(.+?):(\d+)(?::(\d+))?$`)
)

func (a *App) tryOpenTerminalLink(tab *terminalTab, absRow, col int) bool {
	if tab == nil || tab.session == nil || tab.session.VT == nil {
		return false
	}
	// 1. Check explicit OSC 8 hyperlink on the clicked cell first.
	if cell := terminalCellAt(tab.session, absRow, col); cell != nil && cell.Link.URL != "" {
		urlStr := cell.Link.URL
		if strings.HasPrefix(urlStr, "file:") {
			if p := terminal.ParseOSC7Path(urlStr); p != "" {
				if a.openResolvedTerminalFile(p, 0, 0) {
					return true
				}
			}
		} else if strings.HasPrefix(urlStr, "http://") || strings.HasPrefix(urlStr, "https://") {
			a.writeClipboard(urlStr, false)
			a.notify("Copied link: " + urlStr)
			return true
		}
	}

	snap := snapshotTerminalLine(tab.session, absRow)
	if snap.Text == "" || col < 0 || col >= len(snap.ColByte) {
		return false
	}
	byteIdx := snap.ColByte[col]

	// 2. Python traceback: File "/path/to/file.py", line 42
	if ref, ok := parsePythonTraceAt(snap.Text, byteIdx); ok {
		if resolved := a.resolveTerminalPath(tab, ref.Path); resolved != "" {
			return a.openResolvedTerminalFile(resolved, ref.Line, ref.Col)
		}
	}

	// 3. Token around the clicked byte offset.
	token := tokenAtByte(snap.Text, byteIdx)
	if token == "" {
		return false
	}
	if strings.HasPrefix(token, "http://") || strings.HasPrefix(token, "https://") {
		urlStr := strings.TrimRight(token, ".,;:!?)]}>'\"")
		a.writeClipboard(urlStr, false)
		a.notify("Copied link: " + urlStr)
		return true
	}

	if ref, ok := parseTerminalFileRef(token); ok {
		if resolved := a.resolveTerminalPath(tab, ref.Path); resolved != "" {
			return a.openResolvedTerminalFile(resolved, ref.Line, ref.Col)
		}
	}
	return false
}

func parsePythonTraceAt(line string, byteIdx int) (terminalFileRef, bool) {
	for _, loc := range pythonTraceRe.FindAllStringSubmatchIndex(line, -1) {
		if byteIdx >= loc[0] && byteIdx <= loc[1] {
			p := line[loc[2]:loc[3]]
			ln, _ := strconv.Atoi(line[loc[4]:loc[5]])
			return terminalFileRef{Path: p, Line: ln}, true
		}
	}
	return terminalFileRef{}, false
}

func tokenAtByte(line string, byteIdx int) string {
	if len(line) == 0 {
		return ""
	}
	if byteIdx >= len(line) {
		byteIdx = len(line) - 1
	}
	isDelim := func(b byte) bool {
		switch b {
		case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', '`', '[', ']', '{', '}':
			return true
		}
		return false
	}
	if isDelim(line[byteIdx]) {
		return ""
	}
	lo := byteIdx
	for lo > 0 && !isDelim(line[lo-1]) {
		lo--
	}
	hi := byteIdx + 1
	for hi < len(line) && !isDelim(line[hi]) {
		hi++
	}
	return line[lo:hi]
}

func parseTerminalFileRef(raw string) (terminalFileRef, bool) {
	token := strings.Trim(raw, " \t\"'<>`[]{}*")
	// Preserve trailing ')' if it closes a path(line,col) pattern.
	if m := parenLocRe.FindStringSubmatch(strings.TrimRight(token, ".,;:!?")); m != nil {
		ln, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		return terminalFileRef{Path: m[1], Line: ln, Col: col}, true
	}
	token = strings.TrimRight(token, ".,;:!?()")
	token = strings.TrimLeft(token, "(")
	if token == "" {
		return terminalFileRef{}, false
	}
	if m := colonLocRe.FindStringSubmatch(token); m != nil {
		ln, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		return terminalFileRef{Path: m[1], Line: ln, Col: col}, true
	}
	return terminalFileRef{Path: token}, true
}

func (a *App) resolveTerminalPath(tab *terminalTab, candidate string) string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return ""
	}
	remote := a.isRemote()
	if rest, ok := splitHomePrefixFor(candidate, remote); ok {
		var home string
		if remote {
			home = a.workspace().Target().Home
		} else if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
		if home != "" {
			candidate = a.pathJoin(home, rest)
		}
	}
	checkFile := func(p string) string {
		if p == "" {
			return ""
		}
		clean := a.pathClean(p)
		if remote {
			ctx, cancel := context.WithTimeout(a.ctx, 1500*time.Millisecond)
			st, err := a.workspace().Stat(ctx, clean)
			cancel()
			if err != nil || !st.IsRegular {
				return ""
			}
			return clean
		}
		st, err := os.Stat(clean)
		if err != nil || !st.Mode().IsRegular() {
			return ""
		}
		return clean
	}
	if a.pathIsAbs(candidate) {
		return checkFile(candidate)
	}
	bases := []string{}
	if tab != nil && tab.cwd != "" {
		bases = append(bases, tab.cwd)
	}
	if a.root != "" && (len(bases) == 0 || a.pathClean(bases[0]) != a.pathClean(a.root)) {
		bases = append(bases, a.root)
	}
	for _, base := range bases {
		if hit := checkFile(a.pathJoin(base, candidate)); hit != "" {
			return hit
		}
	}
	// Strip git diff a/ or b/ prefixes as a fallback.
	hasGitPrefix := strings.HasPrefix(candidate, "a/") || strings.HasPrefix(candidate, "b/") ||
		(!remote && (strings.HasPrefix(candidate, `a\`) || strings.HasPrefix(candidate, `b\`)))
	if hasGitPrefix {
		trimmed := candidate[2:]
		for _, base := range bases {
			if hit := checkFile(a.pathJoin(base, trimmed)); hit != "" {
				return hit
			}
		}
	}
	return ""
}

func (a *App) openResolvedTerminalFile(path string, line, col int) bool {
	if err := a.openNavigate(path); err != nil {
		a.showError(err)
		return true
	}
	a.panelMaximized = false
	a.focus = "editor"
	if line > 0 {
		v := a.view()
		b := v.Doc.Buffer
		r := max(0, min(line-1, b.LineCount()-1))
		c := max(0, col-1)
		v.Set(b.LineStart(r)+text.Offset(b.Line(r), c, a.cfg.TabSize), false)
		a.reveal()
	}
	rel := path
	if r, err := a.pathRel(a.root, path); err == nil && r != ".." && !strings.HasPrefix(a.pathToSlash(r), "../") {
		rel = r
	}
	if line > 0 {
		a.notify(fmt.Sprintf("Opened %s:%d", rel, line))
	} else {
		a.notify("Opened " + rel)
	}
	return true
}
