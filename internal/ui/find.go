package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/text"
)

// File find searches the current buffer, including unsaved edits.
func fileMatches(source, query string) []int {
	if query == "" {
		return nil
	}
	var matches []int
	for start := 0; start <= len(source)-len(query); {
		i := strings.Index(source[start:], query)
		if i < 0 {
			break
		}
		start += i
		matches = append(matches, start)
		start += len(query)
	}
	return matches
}

// inclusive is used while typing so a match at the original cursor is included.
func (a *App) selectFileMatch(query string, previous, inclusive bool) int {
	v := a.view()
	source := v.Doc.Buffer.String()
	matches := fileMatches(source, query)
	if len(matches) == 0 {
		return -1
	}
	lo, hi := v.Selections[0].Range()
	position := hi
	if inclusive || previous {
		position = lo
	}
	index := sort.SearchInts(matches, position)
	if previous {
		index--
		if index < 0 {
			index = len(matches) - 1
		}
	} else if index == len(matches) {
		index = 0
	}
	start, end := matches[index], matches[index]+len(query)
	// A substring of a combining grapheme must still select the entire grapheme.
	anchor := text.Snap(source, start)
	head := text.Snap(source, end)
	if head < end {
		head = text.Next(source, head)
	}
	v.Selections = []text.Selection{{Anchor: anchor, Head: head}}
	a.reveal()
	return index
}

func (a *App) repeatFind(previous bool) {
	if a.search.findQuery == "" {
		a.find(false)
		return
	}
	a.focus = "editor"
	if a.selectFileMatch(a.search.findQuery, previous, false) < 0 {
		a.notify("No match")
	}
}

type findModalContent struct {
	baseModalContent
	navigate func(bool)
}

func (f *findModalContent) Layout(a *App, m *modal, w, h int) modalLayout {
	width := max(1, min(64, w-4))
	height := min(h-2, 4)
	if height < 3 {
		height = h
	}
	// Anchor to the active pane, moving below a match near the top so
	// the live result remains visible instead of hiding behind the field.
	area := a.rects[a.active]
	if ed := a.activeEditorPane(); ed != nil && ed.BodyRect.W > 0 {
		area = ed.BodyRect
	}
	width = max(1, min(width, area.W-2))
	x := max(0, area.X+area.W-width-1)
	y := max(1, area.Y)
	row, _ := a.view().Doc.Buffer.Position(a.view().Head())
	matchY := area.Y + row - a.view().Top
	if matchY >= y && matchY < y+height && matchY+height < h-2 {
		y = matchY + 1
	}
	y = min(y, max(1, h-height-1))
	return modalLayout{Box: rect{X: x, Y: y, W: width, H: height}}
}

func (f *findModalContent) HandleKey(_ *App, _ *modal, _ *tcell.EventKey, name string) bool {
	if f.navigate == nil {
		return false
	}
	switch name {
	case "enter", "f3", "down":
		f.navigate(false)
		return true
	case "shift+enter", "shift+f3", "up":
		f.navigate(true)
		return true
	}
	return false
}

func (a *App) showFind(initial string) {
	original := append([]text.Selection(nil), a.view().Selections...)
	m := &modal{Title: "Find in File", Input: initial, InputEnabled: true, Compact: true, Placeholder: "Find text in this file…"}
	update := func(previous, typing bool) {
		a.search.findQuery = m.Input
		if typing {
			a.view().Selections = append([]text.Selection(nil), original...)
		}
		index := a.selectFileMatch(m.Input, previous, typing)
		status := "Type to find"
		if m.Input != "" {
			count := len(fileMatches(a.view().Doc.Buffer.String(), m.Input))
			if index < 0 {
				status = "No matches"
			} else {
				status = fmt.Sprintf("%d/%d", index+1, count)
			}
		}
		m.Hint = status + " · Enter/⇧Enter next/prev · Esc closes"
	}
	m.Changed = func(string) { update(false, true) }
	m.Content = &findModalContent{
		baseModalContent: baseModalContent{kind: modalKindFindInFile},
		navigate:         func(previous bool) { update(previous, false) },
	}
	a.setModal(m)
}
