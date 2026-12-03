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

func (a *App) workspaceSearch() { a.showSidebar("Search") }
func (a *App) stopWorkspaceSearch() {
	if a.searchCancel != nil {
		a.searchCancel()
		a.searchCancel = nil
	}
	a.searchSeq++
	a.searchRunning = false
	a.searchDue = zeroTime
}
func (a *App) clearWorkspaceSearch() {
	a.stopWorkspaceSearch()
	a.searchQuery = ""
	a.searchCursor = 0
	a.searchOffset = 0
	a.searchResults = nil
	a.searchSelected = 0
	a.searchTop = 0
	a.searchError = ""
	a.searchTruncated = false
	a.searchCollapsed = nil
}
func (a *App) setSearchQuery(query string) {
	a.stopWorkspaceSearch()
	a.searchQuery = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(query)
	a.searchCursor = len(a.searchQuery)
	a.searchResults = nil
	a.searchSelected = 0
	a.searchTop = 0
	a.searchError = ""
	a.searchTruncated = false
	a.searchCollapsed = nil
	if a.searchQuery != "" {
		a.searchDue = time.Now().Add(250 * time.Millisecond)
	}
}
func (a *App) insertSearchQuery(s string) {
	p := a.searchCursor
	tail := len(a.searchQuery) - p
	a.setSearchQuery(a.searchQuery[:p] + s + a.searchQuery[p:])
	a.searchCursor = text.Snap(a.searchQuery, len(a.searchQuery)-tail)
}
func (a *App) startWorkspaceSearch() {
	a.stopWorkspaceSearch()
	if a.searchQuery == "" {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.searchCancel = cancel
	a.searchRunning = true
	a.searchTruncated = false
	a.searchError = ""
	seq := a.searchSeq
	root, query := a.root, a.searchQuery
	options := a.searchOptions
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
func (a *App) publishSearch(seq int, root string, results []searchHit, message string, done, truncated bool) {
	snapshot := append([]searchHit(nil), results...)
	sort.SliceStable(snapshot, func(i, j int) bool {
		a, b := snapshot[i], snapshot[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})
	a.post(func() {
		if seq != a.searchSeq || root != a.root {
			return
		}
		var selected searchHit
		had := a.searchSelected >= 0 && a.searchSelected < len(a.searchResults)
		if had {
			selected = a.searchResults[a.searchSelected]
		}
		a.searchResults = snapshot
		a.searchRunning = !done
		a.searchTruncated = truncated
		a.searchError = message
		a.searchSelected = max(0, min(a.searchSelected, len(snapshot)-1))
		if had {
			for i, h := range snapshot {
				if h.Path == selected.Path && h.Line == selected.Line && h.Column == selected.Column {
					a.searchSelected = i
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
		a.focus = "editor"
	case "enter":
		a.startWorkspaceSearch()
		a.focus = "search"
	case "down":
		a.focus = "search"
		a.moveSearchSelection(0)
	case "left":
		a.searchCursor = text.Prev(a.searchQuery, a.searchCursor)
	case "right":
		a.searchCursor = text.Next(a.searchQuery, a.searchCursor)
	case "home", "ctrl+a":
		a.searchCursor = 0
	case "end", "ctrl+e":
		a.searchCursor = len(a.searchQuery)
	case "ctrl+u":
		a.clearWorkspaceSearch()
	case "ctrl+v":
		a.readClipboard()
	case "backspace", "backspace2":
		p := text.Prev(a.searchQuery, a.searchCursor)
		head := a.searchCursor
		a.setSearchQuery(a.searchQuery[:p] + a.searchQuery[head:])
		a.searchCursor = p
	case "delete":
		head := a.searchCursor
		p := text.Next(a.searchQuery, head)
		a.setSearchQuery(a.searchQuery[:head] + a.searchQuery[p:])
		a.searchCursor = head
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
		a.searchSelected = 0
		a.moveSearchSelection(0)
	case "end":
		a.searchSelected = len(a.searchResults) - 1
		a.moveSearchSelection(0)
	case "tab", "ctrl+f":
		a.focus = "searchInput"
		a.searchCursor = len(a.searchQuery)
	case "escape":
		a.focus = "editor"
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.focus = "searchInput"
			a.insertSearchQuery(e.Str())
		}
	}
}
