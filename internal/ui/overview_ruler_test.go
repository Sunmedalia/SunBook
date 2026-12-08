package ui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

func TestOverviewRulerPriorityAndBucketMapping(t *testing.T) {
	a, _ := testApp(t)
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		if i == 50 || i == 150 {
			sb.WriteString("target needle here\n")
		} else {
			sb.WriteString("ordinary code line\n")
		}
	}
	insertSource(a, sb.String())
	v := a.view()
	d := v.Doc
	d.Path = filepath.Join(a.root, "main.go")
	v.Set(d.Buffer.LineStart(10), false)
	v.Top = 0

	// Diagnostics: warning on line 50, error on line 150 (error must beat find match & warning).
	a.diagnostics[lsp.URI(d.Path)] = lsp.Diagnostics{
		URI: lsp.URI(d.Path),
		Diagnostics: []lsp.Diagnostic{
			{Range: lsp.Range{Start: lsp.Position{Line: 50, Character: 0}, End: lsp.Position{Line: 50, Character: 6}}, Severity: 2, Message: "warn"},
			{Range: lsp.Range{Start: lsp.Position{Line: 150, Character: 0}, End: lsp.Position{Line: 150, Character: 6}}, Severity: 1, Message: "err"},
		},
	}

	// Open find for "needle" (matches on lines 50 and 150); keep bar visible while moving cursor.
	a.find(false)
	a.paste("needle")
	a.editorFind.FocusedField = findFieldNone
	v.Set(d.Buffer.LineStart(10), false)

	gutter := gitservice.GutterDiff{
		Hunks: []gitservice.GutterHunk{
			{StartLine: 100, EndLine: 105, Kind: gitservice.GutterAdded, Added: 6},
		},
	}

	slots := computeOverviewRuler(v, 20, a.cachedDiagnostics(d), gutter, a.editorFindForDoc(d), nil)
	if len(slots) != 20 {
		t.Fatalf("expected 20 overview slots, got %d", len(slots))
	}
	bCursor := overviewBucket(10, d.Buffer.LineCount(), 20)
	if slots[bCursor].Counts[overviewCursor] == 0 {
		t.Fatalf("expected cursor marker in bucket %d", bCursor)
	}
	bWarn := overviewBucket(50, d.Buffer.LineCount(), 20)
	if slots[bWarn].TopKind != overviewDiagWarning {
		t.Fatalf("expected warning to beat find match in bucket %d, got %v", bWarn, slots[bWarn].TopKind)
	}
	if slots[bWarn].Counts[overviewFindMatch] == 0 {
		t.Fatalf("expected find match count recorded alongside warning in bucket %d", bWarn)
	}
	bGit := overviewBucket(100, d.Buffer.LineCount(), 20)
	if slots[bGit].TopKind != overviewGitAdded {
		t.Fatalf("expected git added marker in bucket %d, got %v", bGit, slots[bGit].TopKind)
	}
	bErr := overviewBucket(150, d.Buffer.LineCount(), 20)
	if slots[bErr].TopKind != overviewDiagError {
		t.Fatalf("expected error to be highest priority in bucket %d, got %v", bErr, slots[bErr].TopKind)
	}
	if sum := formatOverviewSlotSummary(slots[bErr]); !strings.Contains(sum, "1 error") || !strings.Contains(sum, "1 match") {
		t.Fatalf("unexpected overview hover summary: %q", sum)
	}
}

func TestOverviewRulerRenderHoverToggleAndThemes(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	insertSource(a, strings.Repeat("alpha needle beta\n", 140))
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "app.go")
	a.diagnostics[lsp.URI(d.Path)] = lsp.Diagnostics{
		URI: lsp.URI(d.Path),
		Diagnostics: []lsp.Diagnostic{
			{Range: lsp.Range{Start: lsp.Position{Line: 120, Character: 0}, End: lsp.Position{Line: 120, Character: 5}}, Severity: 1, Message: "boom"},
		},
	}

	bar := findContentBar(t, a, "editor", 0)
	if bar.W != 1 {
		t.Fatalf("overview ruler changed scrollbar width to %d, want 1", bar.W)
	}
	if len(bar.Overview) != bar.H {
		t.Fatalf("expected overview slots matching bar height %d, got %d", bar.H, len(bar.Overview))
	}

	// Hovering error bucket sets hoverHint.
	errBucket := overviewBucket(120, d.Buffer.LineCount(), bar.H)
	a.mouse(tcell.NewEventMouse(bar.X, bar.Y+errBucket, tcell.ButtonNone, 0))
	if !strings.Contains(a.hoverHint, "1 error") {
		t.Fatalf("expected hoverHint to mention error on overview hover, got %q", a.hoverHint)
	}

	// Render cleanly under terminal-default and ASCII icon mode.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.cfg.ActivityIcons = "ascii"
	a.draw()
	ch, _, _ := a.screen.Get(bar.X, bar.Y+errBucket)
	if ch != "!" {
		t.Fatalf("expected ASCII error glyph '!' on overview ruler, got %q", ch)
	}

	// Toggling overview ruler off persists to config.json and clears slots.
	a.toggleOverviewRuler()
	if a.cfg.OverviewRulerEnabled() {
		t.Fatal("expected overview ruler disabled after toggle")
	}
	bar = findContentBar(t, a, "editor", 0)
	if len(bar.Overview) != 0 {
		t.Fatalf("expected no overview slots when disabled, got %d", len(bar.Overview))
	}
	loaded, err := config.Load(a.cfg.FilePath)
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if loaded.OverviewRulerEnabled() {
		t.Fatal("expected persisted overviewRuler=false in config.json")
	}
}

func TestOverviewRulerMultilineDiagnosticAndMultiCursorSampling(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, strings.Repeat("line content here\n", 200))
	v := a.view()
	d := v.Doc
	d.Path = filepath.Join(a.root, "multi.go")

	// Multi-line error spanning lines 20..120 must mark intermediate buckets too.
	a.diagnostics[lsp.URI(d.Path)] = lsp.Diagnostics{
		URI: lsp.URI(d.Path),
		Diagnostics: []lsp.Diagnostic{{
			Range:    lsp.Range{Start: lsp.Position{Line: 20, Character: 0}, End: lsp.Position{Line: 120, Character: 4}},
			Severity: 1,
			Message:  "multiline error",
		}},
	}
	// Populate 600 cursors (> 256 sampling threshold) across the document.
	sels := make([]text.Selection, 0, 600)
	for i := 0; i < 600; i++ {
		off := d.Buffer.LineStart(i%199) + (i % 5)
		sels = append(sels, text.Selection{Anchor: off, Head: off})
	}
	v.Selections = sels

	slots := computeOverviewRuler(v, 20, a.cachedDiagnostics(d), gitservice.GutterDiff{}, nil, nil)
	bStart := overviewBucket(20, d.Buffer.LineCount(), 20)
	bMid := overviewBucket(70, d.Buffer.LineCount(), 20)
	bEnd := overviewBucket(120, d.Buffer.LineCount(), 20)
	if slots[bStart].TopKind != overviewDiagError || slots[bMid].TopKind != overviewDiagError || slots[bEnd].TopKind != overviewDiagError {
		t.Fatalf("multi-line diagnostic did not span buckets %d..%d: start=%v mid=%v end=%v",
			bStart, bEnd, slots[bStart].TopKind, slots[bMid].TopKind, slots[bEnd].TopKind)
	}
	bLast := overviewBucket(198, d.Buffer.LineCount(), 20)
	if slots[bLast].Counts[overviewCursor] == 0 {
		t.Fatalf("sampled multi-cursors missed tail bucket %d", bLast)
	}
}

func TestOverviewRuler257CursorsCountsLastCursorOnce(t *testing.T) {
	a, _ := testApp(t)
	const nLines = 257
	insertSource(a, strings.Repeat("line\n", nLines-1)+"last")
	v := a.view()
	b := v.Doc.Buffer
	sels := make([]text.Selection, nLines)
	for i := 0; i < nLines; i++ {
		off := b.LineStart(i)
		sels[i] = text.Selection{Anchor: off, Head: off}
	}
	v.Selections = sels

	slots := computeOverviewRuler(v, nLines, nil, gitservice.GutterDiff{}, nil, nil)
	if got := slots[nLines-1].Counts[overviewCursor]; got != 1 {
		t.Fatalf("last bucket cursor count for 257 cursors = %d, want 1", got)
	}
	if got := slots[0].Counts[overviewCursor]; got != 1 {
		t.Fatalf("first bucket cursor count for 257 cursors = %d, want 1", got)
	}
	total := 0
	for _, sl := range slots {
		total += sl.Counts[overviewCursor]
	}
	if total != 256 {
		t.Fatalf("total sampled cursors = %d, want 256", total)
	}
}
