package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

func gitScreenRowText(a *App, x0, x1, y int) string {
	var b strings.Builder
	for x := x0; x < x1; x++ {
		ch, _, _ := a.screen.Get(x, y)
		if ch == "" {
			b.WriteByte(' ')
		} else {
			b.WriteString(ch)
		}
	}
	return b.String()
}

func TestEditorGitGutterLiveEditsDiagnosticsAndNavigation(t *testing.T) {
	a := gitTestWorkspace(t)
	ctx := context.Background()
	path := filepath.Join(a.root, "demo.go")
	base := "package main\n\nfunc alpha() {\n\ta := 1\n\tb := 2\n\tc := 3\n}\n\nfunc beta() {\n\td := 4\n\te := 5\n}\n"
	if err := os.WriteFile(path, []byte(base), 0644); err != nil {
		t.Fatal(err)
	}
	if err := gitservice.Stage(ctx, a.root, "demo.go"); err != nil {
		t.Fatal(err)
	}
	if err := gitservice.Commit(ctx, a.root, "base commit"); err != nil {
		t.Fatal(err)
	}
	a.refreshGit()
	waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })
	if err := a.open(path); err != nil {
		t.Fatal(err)
	}
	doc := a.view().Doc
	waitUpdates(t, a, func() bool {
		if a.gitUX == nil {
			return false
		}
		st := a.gitUX.gutterDocs[doc]
		return st != nil && st.baseLoaded && !st.computing && st.diffBuffer == doc.Buffer && st.diffVersion == doc.Buffer.Version
	})
	fetchSeq := a.gitUX.gutterDocs[doc].fetchSeq

	// Clean file renders no gutter diff markers.
	a.draw()
	r := a.rects[0]
	gutter := a.gutter(a.view())
	for row := 0; row < 10; row++ {
		ch, _, _ := a.screen.Get(r.X+gutter-1, r.Y+row)
		if ch != " " && ch != "" {
			t.Fatalf("clean row %d unexpectedly rendered gutter glyph %q", row, ch)
		}
	}

	// Edit buffer in memory (without saving or spawning git):
	// - Row 0 modified ("package demo")
	// - Row 4 inserted ("\tx := 99")
	// - Row 9 ("d := 4") deleted -> row 8 ("func beta() {") gets deleted marker
	edited := "package demo\n\nfunc alpha() {\n\ta := 1\n\tx := 99\n\tb := 2\n\tc := 3\n}\n\nfunc beta() {\n\te := 5\n}\n"
	a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: edited}})
	a.view().Set(0, false)
	a.runScheduledGitUX(time.Now().Add(gutterDebounce + time.Millisecond))
	waitUpdates(t, a, func() bool {
		st := a.gitUX.gutterDocs[doc]
		return st != nil && !st.computing && st.diffBuffer == doc.Buffer && st.diffVersion == doc.Buffer.Version
	})
	a.draw()

	if a.gitUX.gutterDocs[doc].fetchSeq != fetchSeq {
		t.Fatalf("buffer edit unexpectedly spawned a new git base fetch: %d != %d", a.gitUX.gutterDocs[doc].fetchSeq, fetchSeq)
	}

	gutter = a.gutter(a.view())
	// Row 0: modified -> blue ▎
	ch0, st0, _ := a.screen.Get(r.X+gutter-1, r.Y+0)
	if ch0 != "▎" || st0.GetForeground() != a.colors.info {
		t.Fatalf("modified row 0 gutter = %q fg=%v, want '▎' %v", ch0, st0.GetForeground(), a.colors.info)
	}
	// Line number digits stay intact at r.X..r.X+gutter-3.
	if num := strings.TrimSpace(gitScreenRowText(a, r.X, r.X+gutter-2, r.Y+0)); num != "1" {
		t.Fatalf("line number 1 corrupted: %q", num)
	}
	// Row 4: added -> green ▎
	ch4, st4, _ := a.screen.Get(r.X+gutter-1, r.Y+4)
	if ch4 != "▎" || st4.GetForeground() != a.colors.success {
		t.Fatalf("added row 4 gutter = %q fg=%v, want '▎' %v", ch4, st4.GetForeground(), a.colors.success)
	}
	// Row 9 ("func beta() {"): deletion immediately below -> red ▁
	ch9, st9, _ := a.screen.Get(r.X+gutter-1, r.Y+9)
	if ch9 != "▁" || st9.GetForeground() != a.colors.danger {
		t.Fatalf("deleted anchor row 9 gutter = %q fg=%v, want '▁' %v", ch9, st9.GetForeground(), a.colors.danger)
	}

	// Diagnostic markers must still take precedence over git gutter markers.
	a.diagnostics[lsp.URI(doc.Path)] = lsp.Diagnostics{Diagnostics: []lsp.Diagnostic{
		{Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 7}}, Severity: 1, Message: "err"},
	}}
	a.draw()
	chDiag, stDiag, _ := a.screen.Get(r.X+gutter-1, r.Y+0)
	if chDiag != "!" || stDiag.GetForeground() != a.colors.danger {
		t.Fatalf("diagnostic marker displaced by git gutter: got %q %v", chDiag, stDiag.GetForeground())
	}
	delete(a.diagnostics, lsp.URI(doc.Path))
	delete(a.diagnosticCache, doc)

	// Next/Previous change navigation across the 3 hunks (rows 0, 4, 9) with wrap-around.
	a.view().Set(doc.Buffer.LineStart(0), false)
	a.execute("git.nextChange")
	if row, _ := doc.Buffer.Position(a.view().Head()); row != 4 {
		t.Fatalf("nextChange from row 0 landed on %d, want 4", row)
	}
	a.execute("git.nextChange")
	if row, _ := doc.Buffer.Position(a.view().Head()); row != 9 {
		t.Fatalf("nextChange from row 4 landed on %d, want 9", row)
	}
	a.execute("git.nextChange")
	if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
		t.Fatalf("nextChange wrap from row 9 landed on %d, want 0", row)
	}
	a.execute("git.prevChange")
	if row, _ := doc.Buffer.Position(a.view().Head()); row != 9 {
		t.Fatalf("prevChange wrap from row 0 landed on %d, want 9", row)
	}
	a.execute("git.prevChange")
	if row, _ := doc.Buffer.Position(a.view().Head()); row != 4 {
		t.Fatalf("prevChange from row 9 landed on %d, want 4", row)
	}

	// Keybinding alt+] / alt+[ also drives hunk navigation.
	a.key(tcell.NewEventKey(tcell.KeyRune, "]", tcell.ModAlt))
	if row, _ := doc.Buffer.Position(a.view().Head()); row != 9 {
		t.Fatalf("alt+] landed on %d, want 9", row)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "[", tcell.ModAlt))
	if row, _ := doc.Buffer.Position(a.view().Head()); row != 4 {
		t.Fatalf("alt+[ landed on %d, want 4", row)
	}

	// Word wrap display-map path also renders gutter markers cleanly.
	a.cfg.WordWrap = "on"
	a.draw()
	chWrap, stWrap, _ := a.screen.Get(r.X+gutter-1, r.Y+4)
	if chWrap != "▎" || stWrap.GetForeground() != a.colors.success {
		t.Fatalf("wrapped row 4 gutter = %q fg=%v, want '▎' %v", chWrap, stWrap.GetForeground(), a.colors.success)
	}
	a.cfg.WordWrap = "off"

	// Terminal Default theme keeps non-RGB ANSI colors and default backgrounds.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)
}

func TestInlineGitBlameToggleRenderClippingAndThemes(t *testing.T) {
	a := gitTestWorkspace(t)
	ctx := context.Background()
	path := filepath.Join(a.root, "blame.go")
	if err := os.WriteFile(path, []byte("package main\nfunc keep() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := gitservice.Stage(ctx, a.root, "blame.go"); err != nil {
		t.Fatal(err)
	}
	if err := gitservice.Commit(ctx, a.root, "implement blame virtual text summary that is fairly long"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("package main\nfunc keep() {}\nfunc fresh() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	a.refreshGit()
	waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })
	if err := a.open(path); err != nil {
		t.Fatal(err)
	}
	doc := a.view().Doc

	// Off by default.
	a.draw()
	r := a.rects[0]
	if row0 := gitScreenRowText(a, r.X, r.X+r.W, r.Y); strings.Contains(row0, "SunBook Test") {
		t.Fatalf("inline blame rendered while disabled: %q", row0)
	}

	// Toggle on via command id git.blame.
	a.execute("git.blame")
	waitUpdates(t, a, func() bool {
		return a.gitUX != nil && a.gitUX.blameDocs[doc] != nil && a.gitUX.blameDocs[doc].loaded
	})
	a.view().Set(0, false)
	a.draw()

	row0 := gitScreenRowText(a, r.X, r.X+r.W, r.Y)
	row1 := gitScreenRowText(a, r.X, r.X+r.W, r.Y+1)
	if !strings.Contains(row0, "SunBook Test") || !strings.Contains(row0, "implement blame") {
		t.Fatalf("expected inline blame virtual text on cursor line 0, got %q", row0)
	}
	if strings.Contains(row1, "SunBook Test") {
		t.Fatalf("non-cursor line 1 should not render inline blame: %q", row1)
	}

	// Verify muted italic styling on virtual text cell.
	idx := strings.Index(row0, "SunBook Test")
	_, blameStyle, _ := a.screen.Get(r.X+idx, r.Y)
	if blameStyle.GetForeground() != a.colors.muted || blameStyle.GetAttributes()&tcell.AttrItalic == 0 {
		t.Fatalf("blame style fg=%v attrs=%v, want muted italic", blameStyle.GetForeground(), blameStyle.GetAttributes())
	}

	// Moving cursor to uncommitted line 2 renders "Uncommitted changes".
	a.view().Set(doc.Buffer.LineStart(2), false)
	a.draw()
	row2 := gitScreenRowText(a, r.X, r.X+r.W, r.Y+2)
	if !strings.Contains(row2, "Uncommitted changes") {
		t.Fatalf("expected uncommitted blame text on line 2, got %q", row2)
	}

	// Narrow split clips long blame summary cleanly without spilling into split border.
	a.splitEditor()
	a.active = 0
	a.view().Set(0, false)
	a.draw()
	borderCh, _, _ := a.screen.Get(a.rects[1].X-1, a.rects[0].Y)
	if borderCh != "│" {
		t.Fatalf("inline blame overflowed into split border: got %q", borderCh)
	}
	leftRow := gitScreenRowText(a, a.rects[0].X, a.rects[0].X+a.rects[0].W, a.rects[0].Y)
	if !strings.Contains(leftRow, "…") {
		t.Fatalf("expected long blame virtual text to clip with ellipsis in narrow split: %q", leftRow)
	}

	// Terminal Default theme obeys no-RGB / default-background invariant with blame enabled.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)

	// Toggling off hides virtual text immediately.
	a.execute("git.blame")
	a.draw()
	if after := gitScreenRowText(a, a.rects[0].X, a.rects[0].X+a.rects[0].W, a.rects[0].Y); strings.Contains(after, "SunBook Test") {
		t.Fatalf("inline blame remained visible after toggle off: %q", after)
	}
}

func TestWordLevelDiffSpansAndComparisonRendering(t *testing.T) {
	// Direct span tests: ASCII words, Unicode/CJK/emoji, single-token fallback, dissimilarity filter, size cap.
	oldSpans, newSpans := computeWordDiffSpans(`var hidden = "old"`, `var hidden = "index"`)
	if len(oldSpans) != 1 || `var hidden = "old"`[oldSpans[0].Start:oldSpans[0].End] != "old" {
		t.Fatalf("unexpected old word spans: %+v", oldSpans)
	}
	if len(newSpans) != 1 || `var hidden = "index"`[newSpans[0].Start:newSpans[0].End] != "index" {
		t.Fatalf("unexpected new word spans: %+v", newSpans)
	}

	uOld, uNew := "你好世界 👩‍💻 end", "你好地球 🦀 end"
	uOldSpans, uNewSpans := computeWordDiffSpans(uOld, uNew)
	if len(uOldSpans) == 0 || len(uNewSpans) == 0 {
		t.Fatalf("expected Unicode word diff spans, got %+v / %+v", uOldSpans, uNewSpans)
	}
	for _, sp := range uOldSpans {
		if !utf8.ValidString(uOld[sp.Start:sp.End]) {
			t.Fatalf("old Unicode span split UTF-8: %+v", sp)
		}
	}
	for _, sp := range uNewSpans {
		if !utf8.ValidString(uNew[sp.Start:sp.End]) {
			t.Fatalf("new Unicode span split UTF-8: %+v", sp)
		}
	}
	if !strings.Contains(uOld[uOldSpans[0].Start:uOldSpans[0].End], "世界") || !strings.Contains(uNew[uNewSpans[0].Start:uNewSpans[0].End], "地球") {
		t.Fatalf("unexpected CJK diff spans: %q vs %q", uOld[uOldSpans[0].Start:uOldSpans[0].End], uNew[uNewSpans[0].Start:uNewSpans[0].End])
	}

	// Single-token fallback highlights changed substring cleanly.
	sOld, sNew := computeWordDiffSpans("fooBarBaz", "fooQuxBaz")
	if len(sOld) != 1 || "fooBarBaz"[sOld[0].Start:sOld[0].End] != "Bar" || len(sNew) != 1 || "fooQuxBaz"[sNew[0].Start:sNew[0].End] != "Qux" {
		t.Fatalf("single-token grapheme fallback failed: %+v / %+v", sOld, sNew)
	}

	// Dissimilar lines suppress intra-line highlight noise.
	if dOld, dNew := computeWordDiffSpans(`var message = "中 old"`, `var inserted = 123`); len(dOld) != 0 || len(dNew) != 0 {
		t.Fatalf("dissimilar lines should not emit word diff spans: %+v / %+v", dOld, dNew)
	}

	// Oversized line returns cleanly without hanging.
	hugeA := strings.Repeat("a ", 1500)
	hugeB := strings.Repeat("b ", 1500)
	if hOld, hNew := computeWordDiffSpans(hugeA, hugeB); len(hOld) != 0 || len(hNew) != 0 {
		t.Fatalf("oversized line should skip word diff: %d / %d", len(hOld), len(hNew))
	}

	// End-to-end rendered dual-pane comparison across dark, light, and terminal-default themes.
	a, _ := testApp(t)
	patch := "@@ -1,2 +1,2 @@\n package main\n-var count = oldVal\n+var count = newVal\n"
	pair := gitservice.Comparison{
		Root:     a.root,
		Path:     "sample.go",
		Old:      "package main\nvar count = oldVal\n",
		New:      "package main\nvar count = newVal\n",
		OldLabel: "INDEX",
		NewLabel: "WORKTREE",
		Patch:    patch,
	}
	c := newGitComparison(pair)
	c.highlight(a.base, a.themeSyntax)
	a.comparison = c

	for _, themeName := range []string{"sunbook", "github-light", "terminal-default"} {
		preset, _ := config.FindTheme(themeName)
		a.applyTheme(preset.Theme)
		c.highlight(a.base, a.themeSyntax)
		c.Top = 0
		a.draw()

		_, unchangedOld := comparisonToken(t, a, 0, "var count", "var")
		_, changedOld := comparisonToken(t, a, 0, "var count", "oldVal")
		_, unchangedNew := comparisonToken(t, a, 1, "var count", "var")
		_, changedNew := comparisonToken(t, a, 1, "var count", "newVal")

		if themeName == "terminal-default" {
			assertTerminalBackgrounds(t, a)
			if changedOld.GetAttributes()&tcell.AttrReverse == 0 || changedNew.GetAttributes()&tcell.AttrReverse == 0 {
				t.Fatalf("terminal-default word diff should use reverse video on changed tokens")
			}
			if unchangedOld.GetAttributes()&tcell.AttrReverse != 0 || unchangedNew.GetAttributes()&tcell.AttrReverse != 0 {
				t.Fatalf("terminal-default word diff should not reverse unchanged tokens")
			}
			continue
		}

		wantRowOld := mix(a.base.GetBackground(), a.colors.danger, 12)
		wantRowNew := mix(a.base.GetBackground(), a.colors.success, 12)
		if unchangedOld.GetBackground() != wantRowOld || unchangedNew.GetBackground() != wantRowNew {
			t.Fatalf("%s: unchanged token lost row background", themeName)
		}
		if changedOld.GetBackground() == unchangedOld.GetBackground() || changedNew.GetBackground() == unchangedNew.GetBackground() {
			t.Fatalf("%s: changed token did not get stronger contrast background", themeName)
		}
		if unchangedOld.GetForeground() == a.base.GetForeground() {
			t.Fatalf("%s: syntax foreground was lost on keyword", themeName)
		}
	}
}

func TestExplorerGitStatusBadgesAndCollapsedDirectoryAggregation(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 110, Y: 32})
	a.screen.Sync()

	// Create workspace tree fixtures without spawning git.
	for _, rel := range []string{
		"mod.go",
		"untracked.txt",
		"added.go",
		"deleted.go",
		"conflict.go",
		"clean.go",
		"dirmod/sub/nested.go",
		"diruntracked/new.txt",
		"dirconflict/a.go",
		"dirconflict/b.go",
	} {
		full := filepath.Join(a.root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	a.scanTree()
	waitUpdates(t, a, func() bool { return len(a.treeAll) >= 9 })

	// Populate a.git.Files directly (zero git processes!).
	a.git = gitservice.Status{
		Root:   a.root,
		Branch: "main",
		Files: []gitservice.File{
			{Path: "mod.go", Index: " ", Worktree: "M"},
			{Path: "untracked.txt", Index: "?", Worktree: "?"},
			{Path: "added.go", Index: "A", Worktree: " "},
			{Path: "deleted.go", Index: "D", Worktree: " "},
			{Path: "conflict.go", Index: "U", Worktree: "U"},
			{Path: "dirmod/sub/nested.go", Index: " ", Worktree: "M"},
			{Path: "diruntracked/new.txt", Index: "?", Worktree: "?"},
			{Path: "dirconflict/a.go", Index: " ", Worktree: "M"},
			{Path: "dirconflict/b.go", Index: "U", Worktree: "U"},
		},
	}

	a.sidebar = true
	a.sidebarView = "Explorer"
	a.treeSelected = -1
	a.draw()

	findRow := func(name string) int {
		for i, e := range a.tree {
			if e.Name == name {
				return a.sideRect.Y + 3 + i - a.treeTop
			}
		}
		t.Fatalf("entry %q not found in Explorer tree: %+v", name, a.tree)
		return -1
	}

	badgeX := a.sideRect.X + a.sideRect.W - 2

	// Verify file badges (M, U, A, D, C) and colors.
	fileExpect := []struct {
		name  string
		badge string
		color tcell.Color
	}{
		{"mod.go", "M", a.colors.warning},
		{"untracked.txt", "U", a.colors.success},
		{"added.go", "A", a.colors.success},
		{"deleted.go", "D", a.colors.danger},
		{"conflict.go", "C", a.colors.danger},
	}
	for _, tc := range fileExpect {
		y := findRow(tc.name)
		ch, st, _ := a.screen.Get(badgeX, y)
		if ch != tc.badge || st.GetForeground() != tc.color {
			t.Fatalf("%s badge = %q fg=%v, want %q %v", tc.name, ch, st.GetForeground(), tc.badge, tc.color)
		}
	}

	// Clean file has no badge.
	cleanY := findRow("clean.go")
	if ch, _, _ := a.screen.Get(badgeX, cleanY); ch != " " && ch != "" {
		t.Fatalf("clean.go unexpectedly showed badge %q", ch)
	}

	// Collapsed parent directories show aggregated indicator "•" with highest-priority status color.
	dirExpect := []struct {
		name  string
		color tcell.Color
	}{
		{"dirmod", a.colors.warning},
		{"diruntracked", a.colors.success},
		{"dirconflict", a.colors.danger}, // conflict overrides modified
	}
	for _, tc := range dirExpect {
		y := findRow(tc.name)
		ch, st, _ := a.screen.Get(badgeX, y)
		if ch != "•" || st.GetForeground() != tc.color {
			t.Fatalf("collapsed dir %s indicator = %q fg=%v, want '•' %v", tc.name, ch, st.GetForeground(), tc.color)
		}
	}

	// Expanding dirmod hides "•" on dirmod and propagates "•" onto collapsed child "sub".
	dirModPath := filepath.Join(a.root, "dirmod")
	a.expanded[dirModPath] = true
	a.scanTree()
	waitUpdates(t, a, func() bool {
		for _, e := range a.treeAll {
			if e.Name == "sub" {
				return true
			}
		}
		return false
	})
	a.draw()
	if ch, _, _ := a.screen.Get(badgeX, findRow("dirmod")); ch != " " && ch != "" {
		t.Fatalf("expanded dirmod should not show collapsed indicator, got %q", ch)
	}
	if ch, st, _ := a.screen.Get(badgeX, findRow("sub")); ch != "•" || st.GetForeground() != a.colors.warning {
		t.Fatalf("collapsed child dir sub = %q fg=%v, want '•' %v", ch, st.GetForeground(), a.colors.warning)
	}

	// Terminal Default theme keeps Explorer badges ANSI-safe.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)
}

func TestCommandAndSettingsOrderingInvariants(t *testing.T) {
	a, _ := testApp(t)
	if len(a.commands) == 0 || a.commands[0].ID != "file.new" {
		t.Fatalf("first command = %+v, want file.new", a.commands[0])
	}
	for _, want := range []string{"git.nextChange", "git.prevChange", "git.blame"} {
		found := false
		for _, c := range a.commands {
			if c.ID == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing registered command %q", want)
		}
	}
	a.settings()
	wantSettings := []string{
		"Theme…",
		"File Icons…",
		"Button & Sidebar Icons…",
		"Plugin Settings…",
		"Plugins…",
		"Word Wrap…",
	}
	if a.modal == nil || len(a.modal.Items) < len(wantSettings) {
		t.Fatalf("unexpected settings modal items: %+v", a.modal)
	}
	for i, label := range wantSettings {
		if a.modal.Items[i].Label != label {
			t.Fatalf("settings[%d] = %q, want %q", i, a.modal.Items[i].Label, label)
		}
	}
}
