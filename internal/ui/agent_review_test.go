package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/review"
	"sunbook/internal/text"
)

func TestAgentReviewMultiFileAcceptRejectAndUndo(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "alpha.go")
	orig1 := "package demo\n\nfunc one() int { return 1 }\n\n\n\n\n\n\n\nfunc two() int { return 2 }\n"
	mod1 := "package demo\n\nfunc one() int { return 10 }\n\n\n\n\n\n\n\nfunc two() int { return 20 }\n"
	if err := os.WriteFile(f1, []byte(mod1), 0644); err != nil {
		t.Fatal(err)
	}
	f2 := filepath.Join(root, "beta.go")
	mod2 := "package demo\nfunc added() {}\n"
	if err := os.WriteFile(f2, []byte(mod2), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(f1, orig1, true, mod1, "Claude")
	app.onACPFileWritten(f2, "", false, mod2, "Claude")

	sum := app.reviewSummary()
	if sum.PendingFiles != 2 || sum.PendingHunks != 3 {
		t.Fatalf("expected 2 files and 3 hunks, got %+v", sum)
	}

	app.openAgentReview()
	if !app.reviewingAgent() || app.focus != "agentReview" {
		t.Fatalf("expected active agentReview focus, got active=%v focus=%q", app.reviewingAgent(), app.focus)
	}
	app.draw()

	// Toggle split mode and draw without panic, then back to unified.
	app.reviewToggleViewMode()
	if app.agentReview.ViewMode != "split" {
		t.Fatalf("expected split view mode")
	}
	app.draw()
	app.reviewToggleViewMode()

	// Accept hunk 0 in alpha.go -> 2 total hunks left, then undo accept -> back to 3.
	app.reviewAcceptCurrentHunk()
	if got := app.reviewSummary().PendingHunks; got != 2 {
		t.Fatalf("expected 2 pending hunks after accept, got %d", got)
	}
	app.reviewUndoAccept()
	if got := app.reviewSummary().PendingHunks; got != 3 {
		t.Fatalf("expected 3 pending hunks after undo accept, got %d", got)
	}

	// Reject hunk 0 in alpha.go -> reverts func one() back to return 1 and auto-saves disk!
	app.reviewRejectCurrentHunk()
	diskRaw, err := os.ReadFile(f1)
	if err != nil {
		t.Fatal(err)
	}
	diskStr := string(diskRaw)
	if !strings.Contains(diskStr, "return 1 }") || !strings.Contains(diskStr, "return 20 }") {
		t.Fatalf("expected partial hunk reject auto-saved to disk, got:\n%s", diskStr)
	}
	// Verify Ctrl+Z undo is preserved on the backing document.
	doc, err := app.reviewDocForFile(app.agentReview.Session.FileByPath(app.canonicalReviewPath(f1)))
	if err != nil {
		t.Fatal(err)
	}
	if !doc.Buffer.CanUndo() {
		t.Fatalf("expected backing document to retain undo history after hunk reject")
	}
}

func TestAgentReviewInPlaceEditingAndSave(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "edit_me.go")
	orig := "package demo\nfunc greet() string { return \"old\" }\n"
	mod := "package demo\nfunc greet() string { return \"new\" }\n"
	if err := os.WriteFile(f1, []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(f1, orig, true, mod, "Claude")
	app.openAgentReview()
	app.draw()

	// Enter in-place edit on the added line and insert a comment prefix.
	app.enterReviewInlineEdit(-1)
	if !app.agentReview.Editing || app.focus != "agentReviewEdit" {
		t.Fatalf("expected inline edit mode active, editing=%v focus=%q", app.agentReview.Editing, app.focus)
	}
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyRune, "/", 0), "/")
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyRune, "/", 0), "/")
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyRune, " ", 0), "space")
	app.draw()

	// Save directly from inline edit mode and exit back to review.
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyCtrlS, "", tcell.ModCtrl), "ctrl+s")
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyEsc, "", 0), "escape")

	if app.agentReview.Editing || app.focus != "agentReview" {
		t.Fatalf("expected inline edit exited cleanly")
	}
	diskRaw, err := os.ReadFile(f1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(diskRaw), "// func greet()") {
		t.Fatalf("expected in-place edited text persisted to disk, got:\n%s", string(diskRaw))
	}
}

func TestAgentReviewDirtyConflictAndSelfWriteFilter(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "conflict.go")
	if err := os.WriteFile(f1, []byte("package demo\nvar x = 1\n"), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	if err := app.open(f1); err != nil {
		t.Fatal(err)
	}
	doc := app.view().Doc

	// Self-save must NOT create a review entry.
	app.save(doc, nil)
	app.onExternalOpenDocReloaded(doc, "package demo\nvar x = 0\n", true, doc.Buffer.String())
	if app.reviewSummary().TotalFiles != 0 {
		t.Fatalf("expected self-write ignored by review tracker, got %+v", app.reviewSummary())
	}

	// Dirty open buffer + external modification flags ExternalConflict without losing user text.
	doc.Buffer.Apply([]text.Edit{{Start: doc.Buffer.Len(), End: doc.Buffer.Len(), Text: "// user unsaved\n"}}, nil, nil)
	if err := os.WriteFile(f1, []byte("package demo\nvar x = 999\n"), 0644); err != nil {
		t.Fatal(err)
	}
	app.ensureAgentReview().ActiveTerminalAgent = "Claude Code"
	app.onExternalDirtyDocConflict(doc)

	rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(f1))
	if rf == nil || !rf.ExternalConflict {
		t.Fatalf("expected ExternalConflict flagged on dirty file")
	}
	if !strings.Contains(doc.Buffer.String(), "// user unsaved") {
		t.Fatalf("user unsaved buffer must not be overwritten on conflict")
	}

	// Open review and choose [l] Load Disk to Review -> user's buffer becomes BaseText!
	app.openAgentReview()
	app.reviewResolveConflict(true)
	if rf.ExternalConflict {
		t.Fatalf("expected conflict cleared after resolving")
	}
	if !strings.Contains(rf.BaseText, "// user unsaved") || !strings.Contains(doc.Buffer.String(), "var x = 999") {
		t.Fatalf("expected user buffer preserved as diff base and disk loaded as current; base=%q curr=%q", rf.BaseText, doc.Buffer.String())
	}
	_ = review.SourceACP
}
