package ui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"
	"sunbook/internal/text"
)

type searchGroupHit struct {
	rect
	Path string
}

func (a *App) searchBodyStart() int {
	y := a.sideRect.Y + 5
	if a.search.pathsVisible && a.sideRect.H >= 12 {
		y += 2
	}
	return y
}
func (a *App) searchRows() []sidebarRow {
	counts := map[string]int{}
	for _, h := range a.search.results {
		counts[h.Path]++
	}
	var rows []sidebarRow
	last := ""
	for i, h := range a.search.results {
		if h.Path != last {
			rel, _ := filepath.Rel(a.root, h.Path)
			rows = append(rows, sidebarRow{Label: filepath.ToSlash(rel), Group: h.Path, Heading: true, Index: counts[h.Path]})
			last = h.Path
		}
		if !a.search.collapsed[h.Path] {
			rows = append(rows, sidebarRow{Index: i})
		}
	}
	return rows
}
func (a *App) drawSearchSidebar() {
	r := a.sideRect
	a.drawSidebarHeader("SEARCH", 4)
	if a.search.errMsg != "" {
		a.drawButton(r.X+r.W-4, r.Y, a.actionLabel("search.error", "Error", true), "search.error", "Show search error", false)
	}
	a.search.inputRect = rect{r.X + 1, r.Y + 1, r.W - 2, 1}
	a.search.offset = a.drawSidebarInput(a.search.inputRect, a.search.query, a.search.cursor, "Search workspace…", "searchInput")
	x := r.X + 1
	for _, b := range []struct {
		label, id, hint string
		active          bool
	}{{"Aa", "search.case", "Match case; off uses smart case", a.search.options.Case}, {"W", "search.word", "Match whole words", a.search.options.Word}, {".*", "search.regex", "Use regular expressions", a.search.options.Regex}, {"...", "search.paths", "Include / exclude file globs", a.search.pathsVisible}} {
		if x+len(b.label)+2 > r.X+r.W {
			continue
		}
		x += a.drawButton(x, r.Y+2, b.label, b.id, b.hint, b.active) + 1
	}
	x = r.X + 1
	for _, b := range []struct{ label, id string }{{"Go", "search.run"}, {"Clear", "search.clear"}, {"Stop", "search.stop"}, {"Replace", "search.workspaceReplace"}} {
		label := a.actionLabel(b.id, b.label, b.id != "search.run")
		if x+text.Width(label, 4)+2 > r.X+r.W {
			continue
		}
		x += a.drawButton(x, r.Y+3, label, b.id, b.label+" workspace search", false) + 1
	}
	statusY := r.Y + 4
	if a.search.pathsVisible && r.H >= 12 {
		a.search.includeRect = rect{r.X + 2, statusY, r.W - 3, 1}
		a.search.excludeRect = rect{r.X + 2, statusY + 1, r.W - 3, 1}
		a.put(r.X, statusY, 2, "+ ", a.chrome.Foreground(a.colors.folder))
		a.put(r.X, statusY+1, 2, "− ", a.chrome.Foreground(a.colors.muted))
		a.search.includeOffset = a.drawSidebarInput(a.search.includeRect, a.search.options.Include, a.search.includeCursor, "Include: src/**, *.go", "searchInclude")
		a.search.excludeOffset = a.drawSidebarInput(a.search.excludeRect, a.search.options.Exclude, a.search.excludeCursor, "Exclude: vendor/**", "searchExclude")
		statusY += 2
	}
	files := map[string]bool{}
	for _, h := range a.search.results {
		files[h.Path] = true
	}
	label := fmt.Sprintf("%d results · %d files", len(a.search.results), len(files))
	if a.search.truncated {
		label = fmt.Sprintf("%d results · limit reached", len(a.search.results))
	}
	if a.search.query == "" {
		label = "Type to search"
	} else if a.search.errMsg != "" {
		label = "Search failed · click !"
	} else if a.search.running || !a.search.due.IsZero() {
		if len(a.search.results) == 0 {
			label = "Searching…"
		} else {
			label += " …"
		}
	} else if len(a.search.results) == 0 {
		label = "No matches"
	}
	summaryStyle := a.sidebarBand(statusY).Foreground(a.colors.muted)
	a.put(r.X+1, statusY, r.W-2, fitLabel(label, r.W-2), summaryStyle)
	if len(a.search.results) == 0 && a.search.query == "" && r.Y+r.H-a.searchBodyStart() >= 3 {
		a.put(r.X+2, a.searchBodyStart()+1, r.W-4, "Search your workspace", a.chrome.Foreground(a.colors.muted))
		a.put(r.X+2, a.searchBodyStart()+2, r.W-4, "Use ... for file filters", a.chrome.Foreground(a.colors.disabled))
	}
	rows := a.searchRows()
	if len(rows) > 0 {
		a.search.top = max(0, min(a.search.top, len(rows)-max(1, r.Y+r.H-a.searchBodyStart())))
	}
	for y, i := a.searchBodyStart(), a.search.top; y < r.Y+r.H && i < len(rows); y, i = y+1, i+1 {
		row := rows[i]
		if row.Heading {
			prefix := "▾ "
			if a.search.collapsed[row.Group] {
				prefix = "▸ "
			}
			name := filepath.Base(row.Group)
			style := a.sidebarBand(y).Bold(true)
			countX := a.sidebarCount(r.X+r.W-1, y, fmt.Sprint(row.Index), style)
			a.put(r.X+1, y, 2, prefix, style)
			n := a.drawFileIcon(r.X+3, y, r.W-4, row.Group, false, false, style)
			a.put(r.X+3+n, y, countX-r.X-4-n, fitLabel(name, countX-r.X-4-n), style)
			a.search.groupHits = append(a.search.groupHits, searchGroupHit{rect{r.X, y, r.W, 1}, row.Group})
			continue
		}
		hit := a.search.results[row.Index]
		style := a.chrome
		if row.Index == a.search.selected {
			style = a.drawFileSelection(rect{r.X, y, r.W, 1}, a.focus == "search")
		}
		line := strings.TrimRight(hit.Text, "\r\n")
		prefix := fmt.Sprintf("%d:%d ", hit.Line+1, text.Column(line, min(hit.Column, len(line)), a.cfg.TabSize)+1)
		pw := min(text.Width(prefix, 4), max(1, (r.W-2)/2))
		a.put(r.X+1, y, pw, prefix, style.Foreground(a.colors.muted))
		a.drawSearchSnippet(r.X+1+pw, y, r.W-2-pw, hit, style)
		a.sideHits = append(a.sideHits, sideHit{rect{r.X, y, r.W, 1}, row.Index})
	}
	a.drawContentScrollbar(rect{r.X, a.searchBodyStart(), r.W, max(0, r.Y+r.H-a.searchBodyStart())}, &a.search.top, len(rows), "search", 0)
}
func (a *App) drawSearchSnippet(x, y, width int, h searchHit, style tcell.Style) {
	if width <= 0 {
		return
	}
	line := strings.TrimRight(h.Text, "\r\n")
	start := min(len(line), h.Column)
	col := text.Column(line, start, a.cfg.TabSize)
	offset := text.Offset(line, max(0, col-width/3), a.cfg.TabSize)
	pos := 0
	if offset > 0 {
		a.put(x, y, 1, "…", style.Foreground(a.colors.muted))
		pos = 1
	}
	column := text.Column(line, offset, a.cfg.TabSize)
	g := uniseg.NewGraphemes(line[offset:])
	for g.Next() {
		lo, hi := g.Positions()
		s := g.Str()
		w := max(1, g.Width())
		if s == "\t" {
			w = a.cfg.TabSize - column%a.cfg.TabSize
			s = strings.Repeat(" ", w)
		}
		if pos+w > width {
			break
		}
		st := style
		if offset+lo < h.End && offset+hi > h.Column {
			st = st.Foreground(a.accent.GetForeground()).Bold(true).Underline(true)
		}
		a.put(x+pos, y, w, s, st)
		pos += w
		column += w
	}
}
func (a *App) moveSearchSelection(delta int) {
	a.search.selected = max(0, min(a.search.selected+delta, len(a.search.results)-1))
	if len(a.search.results) > 0 {
		delete(a.search.collapsed, a.search.results[a.search.selected].Path)
	}
	revealList(&a.search.top, a.searchRows(), a.search.selected, max(1, a.sideRect.Y+a.sideRect.H-a.searchBodyStart()))
}
func (a *App) openSearchResult() {
	a.openSearchResultMode(false)
}
func (a *App) openSearchResultMode(preview bool) {
	if a.search.selected < 0 || a.search.selected >= len(a.search.results) {
		return
	}
	h := a.search.results[a.search.selected]
	a.openSearchResultResolved(a.resolveOpenDocPath(h.Path), preview)
}
func (a *App) openSearchResultResolved(resolved string, preview bool) {
	if a.search.selected < 0 || a.search.selected >= len(a.search.results) {
		return
	}
	h := a.search.results[a.search.selected]
	if err := a.openResolvedFile(resolved, preview); err != nil {
		a.showError(err)
		return
	}
	b := a.view().Doc.Buffer
	row := max(0, min(h.Line, b.LineCount()-1))
	start := b.LineStart(row) + min(len(b.Line(row)), h.Column)
	end := b.LineStart(row) + min(len(b.Line(row)), max(h.Column, h.End))
	source := b.String()
	selectionEnd := text.Snap(source, end)
	if selectionEnd < end {
		selectionEnd = text.Next(source, selectionEnd)
	}
	a.view().Selections = []text.Selection{{Anchor: selectionEnd, Head: text.Snap(source, start)}}
	a.reveal()
}
func (a *App) toggleSearchGroup(path string) {
	if a.search.collapsed == nil {
		a.search.collapsed = map[string]bool{}
	}
	a.search.collapsed[path] = !a.search.collapsed[path]
	a.focus = "search"
}
func (a *App) rerunSearchOptions() {
	a.stopWorkspaceSearch()
	a.search.results = nil
	a.search.selected = 0
	a.search.top = 0
	a.search.errMsg = ""
	a.search.truncated = false
	if a.search.query != "" {
		a.search.due = time.Now().Add(250 * time.Millisecond)
	}
}
func (a *App) toggleSearchPaths() {
	if a.sideRect.H < 12 {
		a.prompt("Search Include Globs", a.search.options.Include, func(s string) {
			a.search.options.Include = s
			a.search.includeCursor = len(s)
			a.prompt("Search Exclude Globs", a.search.options.Exclude, func(s string) { a.search.options.Exclude = s; a.search.excludeCursor = len(s); a.rerunSearchOptions() })
		})
		return
	}
	a.search.pathsVisible = !a.search.pathsVisible
	if !a.search.pathsVisible && (a.focus == "searchInclude" || a.focus == "searchExclude") {
		a.focus = "searchInput"
	}
}
func (a *App) searchOptionsMouse(x, y int, fresh bool) bool {
	if !fresh {
		return false
	}
	for _, f := range []struct {
		r           rect
		name, value string
		offset      int
		cursor      *int
	}{{a.search.includeRect, "searchInclude", a.search.options.Include, a.search.includeOffset, &a.search.includeCursor}, {a.search.excludeRect, "searchExclude", a.search.options.Exclude, a.search.excludeOffset, &a.search.excludeCursor}} {
		if f.r.contains(x, y) {
			a.focus = f.name
			*f.cursor = f.offset + text.Offset(f.value[f.offset:], x-f.r.X, a.cfg.TabSize)
			return true
		}
	}
	return false
}
func (a *App) insertSearchPath(s string) {
	value, cursor := &a.search.options.Include, &a.search.includeCursor
	if a.focus == "searchExclude" {
		value, cursor = &a.search.options.Exclude, &a.search.excludeCursor
	}
	s = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(s)
	*value = (*value)[:*cursor] + s + (*value)[*cursor:]
	*cursor += len(s)
	a.rerunSearchOptions()
}
func (a *App) searchPathKey(e *tcell.EventKey, name string) {
	value, cursor := &a.search.options.Include, &a.search.includeCursor
	if a.focus == "searchExclude" {
		value, cursor = &a.search.options.Exclude, &a.search.excludeCursor
	}
	changed := false
	switch name {
	case "escape":
		a.focus = "searchInput"
	case "enter":
		a.startWorkspaceSearch()
		a.focus = "search"
	case "tab":
		if a.focus == "searchInclude" {
			a.focus = "searchExclude"
		} else {
			a.focus = "searchInput"
		}
	case "left":
		*cursor = text.Prev(*value, *cursor)
	case "right":
		*cursor = text.Next(*value, *cursor)
	case "home", "ctrl+a":
		*cursor = 0
	case "end", "ctrl+e":
		*cursor = len(*value)
	case "ctrl+u":
		*value = ""
		*cursor = 0
		changed = true
	case "ctrl+v":
		a.readClipboard()
	case "backspace", "backspace2":
		p := text.Prev(*value, *cursor)
		*value = (*value)[:p] + (*value)[*cursor:]
		*cursor = p
		changed = true
	case "delete":
		p := text.Next(*value, *cursor)
		*value = (*value)[:*cursor] + (*value)[p:]
		changed = true
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.insertSearchPath(e.Str())
		}
	}
	if changed {
		a.rerunSearchOptions()
	}
}
