package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestComputeGutterDiffClassificationAndHunks(t *testing.T) {
	t.Run("identical", func(t *testing.T) {
		diff := ComputeGutterDiff("a\nb\nc\n", "a\nb\nc\n")
		if len(diff.Lines) != 0 || len(diff.Hunks) != 0 {
			t.Fatalf("expected empty diff, got %+v", diff)
		}
	})

	t.Run("crlf and bom normalized", func(t *testing.T) {
		diff := ComputeGutterDiff("\ufeffa\r\nb\r\n", "a\nb\n")
		if len(diff.Hunks) != 0 {
			t.Fatalf("expected identical after CRLF/BOM normalization, got %+v", diff)
		}
	})

	t.Run("pure additions", func(t *testing.T) {
		diff := ComputeGutterDiff("a\nb\n", "a\nx\ny\nb\n")
		wantLines := []GutterKind{GutterNone, GutterAdded, GutterAdded, GutterNone}
		assertGutterLines(t, diff.Lines, wantLines)
		if len(diff.Hunks) != 1 || diff.Hunks[0] != (GutterHunk{StartLine: 1, EndLine: 2, Kind: GutterAdded, Added: 2}) {
			t.Fatalf("unexpected hunks: %+v", diff.Hunks)
		}
	})

	t.Run("pure deletions middle top and bottom", func(t *testing.T) {
		// Middle deletion: line "b" removed -> anchor on line 0 ("a").
		mid := ComputeGutterDiff("a\nb\nc\n", "a\nc\n")
		assertGutterLines(t, mid.Lines, []GutterKind{GutterDeleted, GutterNone})
		if len(mid.Hunks) != 1 || mid.Hunks[0].Kind != GutterDeleted || mid.Hunks[0].StartLine != 0 || mid.Hunks[0].Removed != 1 {
			t.Fatalf("unexpected middle delete hunk: %+v", mid.Hunks)
		}

		// Top deletion: line "a" removed -> anchor clamped to line 0 ("b").
		top := ComputeGutterDiff("a\nb\nc\n", "b\nc\n")
		assertGutterLines(t, top.Lines, []GutterKind{GutterDeleted, GutterNone})
		if len(top.Hunks) != 1 || top.Hunks[0].StartLine != 0 || top.Hunks[0].Kind != GutterDeleted {
			t.Fatalf("unexpected top delete hunk: %+v", top.Hunks)
		}

		// Bottom deletion: line "c" removed -> anchor on line 1 ("b").
		bot := ComputeGutterDiff("a\nb\nc\n", "a\nb\n")
		assertGutterLines(t, bot.Lines, []GutterKind{GutterNone, GutterDeleted})
		if len(bot.Hunks) != 1 || bot.Hunks[0].StartLine != 1 || bot.Hunks[0].Kind != GutterDeleted {
			t.Fatalf("unexpected bottom delete hunk: %+v", bot.Hunks)
		}

		// All lines deleted -> empty file shows delete marker on row 0.
		all := ComputeGutterDiff("a\nb\n", "")
		assertGutterLines(t, all.Lines, []GutterKind{GutterDeleted})
		if len(all.Hunks) != 1 || all.Hunks[0].StartLine != 0 || all.Hunks[0].Removed != 2 {
			t.Fatalf("unexpected full delete hunk: %+v", all.Hunks)
		}
	})

	t.Run("modifications and expanded replacements", func(t *testing.T) {
		// 1-for-1 modification.
		one := ComputeGutterDiff("a\nb\nc\n", "a\nB\nc\n")
		assertGutterLines(t, one.Lines, []GutterKind{GutterNone, GutterModified, GutterNone})

		// 1-for-2 replacement: first line modified, extra line added.
		grow := ComputeGutterDiff("a\nb\nc\n", "a\nB1\nB2\nc\n")
		assertGutterLines(t, grow.Lines, []GutterKind{GutterNone, GutterModified, GutterAdded, GutterNone})
		if len(grow.Hunks) != 1 || grow.Hunks[0].StartLine != 1 || grow.Hunks[0].EndLine != 2 || grow.Hunks[0].Kind != GutterModified {
			t.Fatalf("unexpected grow hunk: %+v", grow.Hunks)
		}

		// 2-for-1 replacement: remaining line modified.
		shrink := ComputeGutterDiff("a\nb1\nb2\nc\n", "a\nB\nc\n")
		assertGutterLines(t, shrink.Lines, []GutterKind{GutterNone, GutterModified, GutterNone})
	})

	t.Run("multiple separated hunks", func(t *testing.T) {
		base := "1\n2\n3\n4\n5\n6\n7\n8\n"
		curr := "1-mod\n2\n3\n4\nadded\n5\n6\n8\n"
		diff := ComputeGutterDiff(base, curr)
		// Line 0: modified ("1-mod")
		// Line 4: added ("added")
		// Line 6 ("6"): deleted after it ("7" removed)
		want := []GutterKind{
			GutterModified, GutterNone, GutterNone, GutterNone,
			GutterAdded, GutterNone, GutterDeleted, GutterNone,
		}
		assertGutterLines(t, diff.Lines, want)
		if len(diff.Hunks) != 3 {
			t.Fatalf("expected 3 hunks, got %d: %+v", len(diff.Hunks), diff.Hunks)
		}
		if diff.Hunks[0].StartLine != 0 || diff.Hunks[1].StartLine != 4 || diff.Hunks[2].StartLine != 6 {
			t.Fatalf("unexpected hunk starts: %+v", diff.Hunks)
		}
	})

	t.Run("empty base to new content", func(t *testing.T) {
		diff := ComputeGutterDiff("", "first\nsecond\n")
		assertGutterLines(t, diff.Lines, []GutterKind{GutterAdded, GutterAdded})
		if len(diff.Hunks) != 1 || diff.Hunks[0].StartLine != 0 || diff.Hunks[0].EndLine != 1 {
			t.Fatalf("unexpected hunks: %+v", diff.Hunks)
		}
	})

	t.Run("large rewrite exceeds myers bound gracefully", func(t *testing.T) {
		var a, b []string
		for i := range 1200 {
			a = append(a, fmt.Sprintf("old-%d", i))
			b = append(b, fmt.Sprintf("new-%d", i))
		}
		diff := ComputeGutterDiffLines(a, b)
		if len(diff.Lines) != 1200 || diff.LineKind(0) != GutterModified || diff.LineKind(1199) != GutterModified {
			t.Fatalf("fallback diff failed: len=%d first=%v last=%v", len(diff.Lines), diff.LineKind(0), diff.LineKind(1199))
		}
		if len(diff.Hunks) != 1 {
			t.Fatalf("expected single fallback hunk, got %d", len(diff.Hunks))
		}
	})
}

func TestParseBlamePorcelainAndFormatting(t *testing.T) {
	hash1 := "1111111111111111111111111111111111111111"
	hash2 := "0000000000000000000000000000000000000000"
	now := time.Unix(1700003600, 0) // 1 hour after 1700000000
	raw := strings.Join([]string{
		hash1 + " 1 1 2",
		"author Alice Chen",
		"author-mail <alice@example.com>",
		"author-time 1700000000",
		"author-tz +0000",
		"committer Alice Chen",
		"committer-mail <alice@example.com>",
		"committer-time 1700000000",
		"committer-tz +0000",
		"summary Initial commit\twith tab",
		"filename main.go",
		"\tpackage main",
		hash1 + " 2 2",
		"\t",
		hash2 + " 3 3 1",
		"author Not Committed Yet",
		"author-mail <not.committed.yet>",
		"author-time 1700003590",
		"author-tz +0000",
		"summary Version of main.go from worktree",
		"filename main.go",
		"\tfmt.Println(\"hi\")",
		"",
	}, "\n")

	lines := ParseBlamePorcelain(raw)
	if len(lines) != 3 {
		t.Fatalf("expected 3 blame lines, got %d: %+v", len(lines), lines)
	}
	// Line 2 reuses cached commit metadata from line 1.
	for _, idx := range []int{0, 1} {
		if lines[idx].Hash != hash1 || lines[idx].Author != "Alice Chen" || lines[idx].Summary != "Initial commit with tab" || lines[idx].Uncommitted {
			t.Fatalf("unexpected line %d blame: %+v", idx, lines[idx])
		}
	}
	if !lines[2].Uncommitted {
		t.Fatalf("expected line 3 uncommitted, got %+v", lines[2])
	}

	got1 := FormatBlameVirtualText(lines[0], now)
	if got1 != "Alice Chen, 1h ago · Initial commit with tab" {
		t.Fatalf("FormatBlameVirtualText(committed) = %q", got1)
	}
	got3 := FormatBlameVirtualText(lines[2], now)
	if got3 != "Uncommitted changes" {
		t.Fatalf("FormatBlameVirtualText(uncommitted) = %q", got3)
	}

	// Relative time buckets.
	cases := []struct {
		delta time.Duration
		want  string
	}{
		{10 * time.Second, "just now"},
		{5 * time.Minute, "5m ago"},
		{3 * time.Hour, "3h ago"},
		{4 * 24 * time.Hour, "4d ago"},
		{65 * 24 * time.Hour, "2mo ago"},
		{400 * 24 * time.Hour, "1y ago"},
	}
	for _, tc := range cases {
		if got := FormatRelativeTime(now.Add(-tc.delta), now); got != tc.want {
			t.Fatalf("FormatRelativeTime(-%v) = %q, want %q", tc.delta, got, tc.want)
		}
	}
}

func TestReadBaseContentAndBlameFileIntegration(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "SunBook Author"},
		{"config", "user.email", "author@example.invalid"},
		{"config", "commit.gpgsign", "false"},
		{"config", "core.hooksPath", "/dev/null"},
	} {
		if _, err := Run(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}

	// Staged-only file (no commits yet) falls back to index :0:.
	stagedPath := filepath.Join(dir, "staged.txt")
	if err := os.WriteFile(stagedPath, []byte("index-line\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Stage(ctx, dir, "staged.txt"); err != nil {
		t.Fatal(err)
	}
	base, ok, err := ReadBaseContent(ctx, dir, "staged.txt")
	if err != nil || !ok || base != "index-line\n" {
		t.Fatalf("index fallback failed: base=%q ok=%v err=%v", base, ok, err)
	}

	// Untracked file returns ok=false without error.
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("new\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ReadBaseContent(ctx, dir, "untracked.txt"); err != nil || ok {
		t.Fatalf("expected untracked ok=false, got ok=%v err=%v", ok, err)
	}

	// Commit staged.txt and modify line 2 locally; verify HEAD base and porcelain blame.
	if err := Commit(ctx, dir, "add staged file"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stagedPath, []byte("index-line\nlocal-added\n"), 0644); err != nil {
		t.Fatal(err)
	}
	base, ok, err = ReadBaseContent(ctx, dir, "staged.txt")
	if err != nil || !ok || base != "index-line\n" {
		t.Fatalf("HEAD base failed: base=%q ok=%v err=%v", base, ok, err)
	}
	blame, err := BlameFile(ctx, dir, "staged.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(blame) != 2 {
		t.Fatalf("expected 2 blame lines, got %d: %+v", len(blame), blame)
	}
	if blame[0].Uncommitted || blame[0].Author != "SunBook Author" || blame[0].Summary != "add staged file" {
		t.Fatalf("unexpected committed blame line 0: %+v", blame[0])
	}
	if !blame[1].Uncommitted {
		t.Fatalf("expected line 1 uncommitted, got %+v", blame[1])
	}
}

func assertGutterLines(t *testing.T, got, want []GutterKind) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("gutter lines len=%d (%v), want len=%d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d = %v, want %v (full got=%v want=%v)", i, got[i], want[i], got, want)
		}
	}
}
