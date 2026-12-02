package ui

import (
	"path/filepath"
	"testing"

	"github.com/gdamore/tcell/v3"
)

func TestFuzzyRankingPrefersBasenameBoundariesAndTightWindows(t *testing.T) {
	// 1. Basename subsequence must beat scattered path match.
	baseScore, ok1 := fileRank("pkg/other/render_doc.go", "rd")
	pathScore, ok2 := fileRank("src/runtime/data/other.go", "rd")
	if !ok1 || !ok2 || baseScore <= pathScore {
		t.Fatalf("expected basename fuzzy match (%d) > scattered path match (%d)", baseScore, pathScore)
	}

	// 2. Separator boundary substring in basename beats mid-word substring.
	boundScore, ok3 := fileRank("internal/ui/plugin_split.go", "split")
	midScore, ok4 := fileRank("internal/ui/unsplitfile.go", "split")
	if !ok3 || !ok4 || boundScore <= midScore {
		t.Fatalf("expected boundary match (%d) > mid-word match (%d)", boundScore, midScore)
	}

	// 3. Shorter prefix basename beats longer prefix basename.
	shortScore, _ := fileRank("internal/ui/app.go", "app")
	longScore, _ := fileRank("internal/ui/appearance_test.go", "app")
	if shortScore <= longScore {
		t.Fatalf("expected shorter prefix basename (%d) > longer (%d)", shortScore, longScore)
	}
}

func TestFuzzyMatchPositionsAndModalHighlighting(t *testing.T) {
	pos := fuzzyMatchPositions("plugin_split.go", "ps")
	if len(pos) != 2 || pos[0] != 0 || pos[1] != len("plugin_") {
		t.Fatalf("unexpected match positions for 'ps' in plugin_split.go: %v", pos)
	}

	a, _ := testApp(t)
	target := filepath.Join(a.root, "internal", "ui", "plugin_split.go")
	writeOpenFixture(t, target, "package ui\n")
	a.setTreeIndex(newFileIndex(a.root, []string{target}))
	a.quickOpen()
	openInput(a, "ps")
	if len(a.modal.Visible) != 1 || len(a.modal.Visible[0].Matches) != 2 {
		t.Fatalf("expected highlighted quick open item, got %+v", a.modal.Visible)
	}
	a.draw()
	// Verify at least one bold accent-colored cell is drawn on the first result row.
	foundBold := false
	for x := a.modalRect.X + 2; x < a.modalRect.X+a.modalRect.W-2; x++ {
		ch, st, _ := a.screen.Get(x, a.modal.ListY)
		if (ch == "p" || ch == "s") && st.HasBold() && st.GetForeground() == a.accent.GetForeground() {
			foundBold = true
			break
		}
	}
	if !foundBold {
		t.Fatal("expected matched characters in Quick Open to be highlighted bold with accent color")
	}

	// Ensure non-RGB constraint holds in terminal-default mode.
	a.cfg.Theme.Name = "terminal-default"
	a.initTheme()
	a.draw()
	for x := a.modalRect.X; x < a.modalRect.X+a.modalRect.W; x++ {
		_, st, _ := a.screen.Get(x, a.modal.ListY)
		if st.GetForeground().IsRGB() {
			t.Fatalf("highlight used RGB color in terminal-default: %+v", st)
		}
	}
	_ = tcell.ColorBlue
}
