package ui

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/search"
	"sunbook/internal/text"
)

type searchOptions = search.Options

type searchHit = search.Hit

func (a *App) workspaceSearch()      { a.showSidebar("Search") }
func (a *App) stopWorkspaceSearch()  { a.search.stop() }
func (a *App) clearWorkspaceSearch() { a.search.clear() }
func (a *App) setSearchQuery(query string) {
	a.stopWorkspaceSearch()
	a.search.query = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(query)
	a.search.cursor = len(a.search.query)
	a.search.results = nil
	a.search.selected = 0
	a.search.top = 0
	a.search.errMsg = ""
	a.search.truncated = false
	a.search.collapsed = nil
	if a.search.query != "" {
		a.search.due = time.Now().Add(250 * time.Millisecond)
	}
}
func (a *App) insertSearchQuery(s string) {
	p := a.search.cursor
	tail := len(a.search.query) - p
	a.setSearchQuery(a.search.query[:p] + s + a.search.query[p:])
	a.search.cursor = text.Snap(a.search.query, len(a.search.query)-tail)
}
func (a *App) startWorkspaceSearch() {
	a.stopWorkspaceSearch()
	if a.search.query == "" {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.search.cancel = cancel
	a.search.running = true
	a.search.truncated = false
	a.search.errMsg = ""
	seq := a.search.seq
	root, query := a.root, a.search.query
	options := a.search.options
	ws := a.workspace()
	go func() {
		defer cancel()
		results, truncated, err := ws.Search(ctx, root, query, options, func(partial []searchHit) {
			a.publishSearch(seq, root, partial, "", false, false)
		})
		message := ""
		if err != nil && ctx.Err() == nil {
			message = err.Error()
		}
		a.publishSearch(seq, root, results, message, true, truncated)
	}()
}
func (a *App) finishSearch(seq int, root string, results []searchHit, message string) {
	a.publishSearch(seq, root, results, message, true, false)
}
func searchHitsLess(a, b searchHit) bool {
	if a.Path != b.Path {
		return a.Path < b.Path
	}
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Column < b.Column
}

func (a *App) publishSearch(seq int, root string, results []searchHit, message string, done, truncated bool) {
	snapshot := append([]searchHit(nil), results...)
	sorted := true
	for i := 1; i < len(snapshot); i++ {
		if searchHitsLess(snapshot[i], snapshot[i-1]) {
			sorted = false
			break
		}
	}
	if !sorted {
		sort.SliceStable(snapshot, func(i, j int) bool {
			return searchHitsLess(snapshot[i], snapshot[j])
		})
	}
	a.post(func() {
		if seq != a.search.seq || root != a.root {
			return
		}
		var selected searchHit
		had := a.search.selected >= 0 && a.search.selected < len(a.search.results)
		if had {
			selected = a.search.results[a.search.selected]
		}
		a.search.results = snapshot
		a.search.running = !done
		a.search.truncated = truncated
		a.search.errMsg = message
		a.search.selected = max(0, min(a.search.selected, len(snapshot)-1))
		if had {
			for i, h := range snapshot {
				if h.Path == selected.Path && h.Line == selected.Line && h.Column == selected.Column {
					a.search.selected = i
					break
				}
			}
		}
		if message != "" {
			a.notify("Search: " + message)
		}
	})
}
func (a *App) searchInputKey(e *tcell.EventKey, name string) {
	switch name {
	case "escape":
		a.focus = a.activeEditorPaneFocus()
	case "enter":
		a.startWorkspaceSearch()
		a.focus = "search"
	case "down":
		a.focus = "search"
		a.moveSearchSelection(0)
	case "left":
		a.search.cursor = text.Prev(a.search.query, a.search.cursor)
	case "right":
		a.search.cursor = text.Next(a.search.query, a.search.cursor)
	case "home", "ctrl+a":
		a.search.cursor = 0
	case "end", "ctrl+e":
		a.search.cursor = len(a.search.query)
	case "ctrl+u":
		a.clearWorkspaceSearch()
	case "ctrl+v":
		a.readClipboard()
	case "backspace", "backspace2":
		p := text.Prev(a.search.query, a.search.cursor)
		head := a.search.cursor
		a.setSearchQuery(a.search.query[:p] + a.search.query[head:])
		a.search.cursor = p
	case "delete":
		head := a.search.cursor
		p := text.Next(a.search.query, head)
		a.setSearchQuery(a.search.query[:head] + a.search.query[p:])
		a.search.cursor = head
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.insertSearchQuery(e.Str())
		}
	}
}
func (a *App) searchResultsKey(e *tcell.EventKey, name string) {
	switch name {
	case "up":
		a.moveSearchSelection(-1)
	case "down":
		a.moveSearchSelection(1)
	case "pageup":
		a.moveSearchSelection(-max(1, a.sideRect.Y+a.sideRect.H-a.searchBodyStart()))
	case "pagedown":
		a.moveSearchSelection(max(1, a.sideRect.Y+a.sideRect.H-a.searchBodyStart()))
	case "enter":
		a.openSearchResult()
	case "home":
		a.search.selected = 0
		a.moveSearchSelection(0)
	case "end":
		a.search.selected = len(a.search.results) - 1
		a.moveSearchSelection(0)
	case "tab", "ctrl+f":
		a.focus = "searchInput"
		a.search.cursor = len(a.search.query)
	case "escape":
		a.focus = a.activeEditorPaneFocus()
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.focus = "searchInput"
			a.insertSearchQuery(e.Str())
		}
	}
}
