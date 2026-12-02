package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	gitservice "sunbook/internal/git"
)

func TestComparisonHunkStagingFromUI(t *testing.T) {
	a, _ := testApp(t)
	ctx := context.Background()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "SunBook"},
		{"config", "user.email", "sunbook@example.com"},
	} {
		if _, err := gitservice.Run(ctx, a.root, args...); err != nil {
			t.Fatal(err)
		}
	}
	var base []string
	for i := range 24 {
		base = append(base, "row-"+string(rune('A'+i)))
	}
	path := filepath.Join(a.root, "demo.txt")
	if err := os.WriteFile(path, []byte(strings.Join(base, "\n")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := gitservice.Run(ctx, a.root, "add", "demo.txt"); err != nil {
		t.Fatal(err)
	}
	if err := gitservice.Commit(ctx, a.root, "init"); err != nil {
		t.Fatal(err)
	}

	edited := append([]string(nil), base...)
	edited[0] = "row-A-EDITED"
	edited[23] = "row-X-EDITED"
	if err := os.WriteFile(path, []byte(strings.Join(edited, "\n")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	status, err := gitservice.ReadStatus(ctx, a.root)
	if err != nil {
		t.Fatal(err)
	}
	a.git = status
	pair, err := gitservice.Compare(ctx, a.root, status.Files[0], false)
	if err != nil {
		t.Fatal(err)
	}
	a.comparison = newGitComparison(pair)
	a.focus = "diff"
	a.draw()

	if len(a.comparison.Hunks) != 2 {
		t.Fatalf("expected 2 parsed comparison hunks, got %d", len(a.comparison.Hunks))
	}

	// Press 's' to stage only the first hunk.
	a.key(tcell.NewEventKey(tcell.KeyRune, "s", 0))
	waitUpdates(t, a, func() bool { return !a.gitBusy && len(a.comparison.Hunks) == 1 })

	stagedHunks, err := gitservice.FileHunks(ctx, a.root, "demo.txt", true)
	if err != nil || len(stagedHunks) != 1 {
		t.Fatalf("expected 1 staged hunk after pressing 's', got %d err=%v", len(stagedHunks), err)
	}
}
