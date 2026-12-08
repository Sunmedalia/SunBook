package ui

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
)

func TestSearchOptionsUseLiteralCaseWordsAndGlobs(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep unavailable")
	}
	a, _ := testApp(t)
	writeOpenFixture(t, filepath.Join(a.root, "src", "code.txt"), "cat CAT cats [x]\n")
	writeOpenFixture(t, filepath.Join(a.root, "src", "skip.txt"), "cat\n")
	writeOpenFixture(t, filepath.Join(a.root, "other.md"), "cat\n")
	for _, tc := range []struct {
		name, query string
		opts        searchOptions
		count       int
	}{
		{"smart case", "cat", searchOptions{Regex: true}, 5},
		{"match case", "cat", searchOptions{Case: true}, 4},
		{"whole word", "cat", searchOptions{Word: true}, 4},
		{"literal", "[x]", searchOptions{}, 1},
		{"include and exclude", "cat", searchOptions{Include: "src/**", Exclude: "**/skip.txt"}, 3},
		{"multiple includes", "cat", searchOptions{Word: true, Include: "*.md,**/skip.txt"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.search.options = tc.opts
			a.setSearchQuery(tc.query)
			a.startWorkspaceSearch()
			waitUpdates(t, a, func() bool { return !a.search.running })
			if a.search.errMsg != "" || len(a.search.results) != tc.count {
				t.Fatal("search", a.search.errMsg, len(a.search.results), a.search.results)
			}
		})
	}
}
func TestSearchHighlightsLateMatchCollapsesGroupAndSelectsRange(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep unavailable")
	}
	a, _ := testApp(t)
	path := filepath.Join(a.root, "中文.txt")
	prefix := strings.Repeat("context ", 30) + "中 "
	writeOpenFixture(t, path, prefix+"needle\n")
	a.workspaceSearch()
	a.setSearchQuery("needle")
	a.startWorkspaceSearch()
	waitUpdates(t, a, func() bool { return !a.search.running })
	a.draw()
	if len(a.search.results) != 1 || a.search.results[0].End != len(prefix)+len("needle") {
		t.Fatal("match end missing")
	}
	h := a.sideHits[0]
	found := false
	for x := h.X; x < h.X+h.W; x++ {
		s, style, _ := a.screen.Get(x, h.Y)
		if s == "n" && style.GetForeground() == a.accent.GetForeground() {
			found = true
		}
	}
	if !found {
		t.Fatal("late match not visible or highlighted")
	}
	group := a.search.groupHits[0]
	click(a, group.X+1, group.Y)
	a.draw()
	if len(a.sideHits) != 0 || !a.search.collapsed[path] {
		t.Fatal("group did not collapse")
	}
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.draw()
	if len(a.sideHits) != 1 || a.search.collapsed[path] {
		t.Fatal("keyboard navigation did not reveal result")
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	lo, hi := a.view().Selections[0].Range()
	if a.view().Head() != len(prefix) || a.view().Doc.Buffer.String()[lo:hi] != "needle" {
		t.Fatal("match not selected")
	}
}
func TestSearchPathFieldsMousePasteAndOptions(t *testing.T) {
	a, _ := testApp(t)
	a.workspaceSearch()
	a.setSearchQuery("needle")
	clickCommand(t, a, "search.paths")
	a.draw()
	click(a, a.search.includeRect.X+1, a.search.includeRect.Y)
	a.paste("*.go")
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	a.paste("vendor/**")
	if a.search.options.Include != "*.go" || a.search.options.Exclude != "vendor/**" || a.search.due.IsZero() {
		t.Fatal("path fields", a.search.options)
	}
	a.key(tcell.NewEventKey(tcell.KeyCtrlU, "", 0))
	if a.search.options.Exclude != "" || a.search.excludeCursor != 0 {
		t.Fatal("exclude clear")
	}
	if a.search.options.Regex {
		t.Fatal("regex should default to false")
	}
	clickCommand(t, a, "search.case")
	clickCommand(t, a, "search.word")
	clickCommand(t, a, "search.regex")
	if !a.search.options.Case || !a.search.options.Word || !a.search.options.Regex {
		t.Fatal("toggle actions not wired")
	}
	clickCommand(t, a, "search.paths")
	if a.focus != "searchInput" {
		t.Fatal("hidden input retained focus")
	}
	a.stopWorkspaceSearch()
}
func TestSearchLimitAndStaleStreamingResults(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep unavailable")
	}
	a, _ := testApp(t)
	writeOpenFixture(t, filepath.Join(a.root, "many.txt"), strings.Repeat("needle\n", 2100))
	a.setSearchQuery("needle")
	a.startWorkspaceSearch()
	waitUpdates(t, a, func() bool { return !a.search.running })
	if len(a.search.results) != 2000 || !a.search.truncated || a.search.errMsg != "" {
		t.Fatal("limit not reported", len(a.search.results), a.search.truncated, a.search.errMsg)
	}
	seq := a.search.seq
	a.clearWorkspaceSearch()
	a.publishSearch(seq, a.root, []searchHit{{Path: "stale"}}, "", false, false)
	waitUpdates(t, a, func() bool { return len(a.updates) == 0 })
	if a.search.running || len(a.search.results) != 0 {
		t.Fatal("stale streaming update revived search")
	}
}

func TestSearchSelectionIncludesWholeCombiningGrapheme(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep unavailable")
	}
	a, _ := testApp(t)
	writeOpenFixture(t, filepath.Join(a.root, "accent.txt"), "é")
	for _, query := range []string{"e", "́"} {
		a.setSearchQuery(query)
		a.startWorkspaceSearch()
		waitUpdates(t, a, func() bool { return !a.search.running })
		a.openSearchResult()
		lo, hi := a.view().Selections[0].Range()
		if a.view().Doc.Buffer.String()[lo:hi] != "é" {
			t.Fatal("match selection split combining grapheme", query, lo, hi)
		}
	}
}
