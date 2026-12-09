package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/review"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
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

func TestAgentReviewOpenDocACPWriteOptionAAndDirtyReject(t *testing.T) {
	root := t.TempDir()
	fClean := filepath.Join(root, "clean_open.go")
	orig := "package demo\nfunc val() int { return 1 }\n"
	mod := "package demo\nfunc val() int { return 2 }\n"
	if err := os.WriteFile(fClean, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	if err := app.open(fClean); err != nil {
		t.Fatal(err)
	}
	openDoc := app.view().Doc
	if openDoc.Dirty() {
		t.Fatal("expected freshly opened doc to be clean")
	}

	// Simulate ACP fs/write_text_file writing mod to disk then posting onACPFileWritten.
	if err := os.WriteFile(fClean, []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(fClean, orig, true, mod, "Claude")
	if openDoc.Dirty() {
		t.Fatal("expected clean open document to remain Clean after ACP write sync")
	}

	// Option A: Rejecting hunk on a Clean open doc immediately auto-saves back to disk.
	app.openAgentReview()
	app.reviewRejectCurrentHunk()
	diskRaw, err := os.ReadFile(fClean)
	if err != nil {
		t.Fatal(err)
	}
	if string(diskRaw) != orig {
		t.Fatalf("expected Option A auto-save to revert clean open file on disk, got %q", string(diskRaw))
	}
	if !openDoc.Buffer.CanUndo() {
		t.Fatal("expected undo stack preserved on clean open doc after Reject")
	}

	// Option A negative case: Clean doc receives ACP write, then user edits it (making it dirty),
	// then Reject hunk leaves buffer dirty for explicit Ctrl+S without overwriting user edits on disk.
	fDirty := filepath.Join(root, "dirty_open.go")
	if err := os.WriteFile(fDirty, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}
	if err := app.open(fDirty); err != nil {
		t.Fatal(err)
	}
	dirtyDoc := app.view().Doc
	if err := os.WriteFile(fDirty, []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(fDirty, orig, true, mod, "Claude")
	// Now user adds an unsaved edit on top, making the document dirty.
	dirtyDoc.Buffer.Apply([]text.Edit{{Start: dirtyDoc.Buffer.Len(), End: dirtyDoc.Buffer.Len(), Text: "// user dirty\n"}}, nil, nil)
	app.openAgentReview()
	app.reviewRejectCurrentHunk()
	if !dirtyDoc.Dirty() {
		t.Fatal("expected Reject on dirty open doc to leave buffer dirty for explicit Ctrl+S")
	}
}

func TestReviewFix1_ACPWritePreservesDirtyOpenBufferAsConflict(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "editing.go")
	orig := "package demo\nvar v = 1\n"
	if err := os.WriteFile(f, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}
	app, _ := testAppAt(t, root, "")
	if err := app.open(f); err != nil {
		t.Fatal(err)
	}
	doc := app.view().Doc
	// User continues editing after sending prompt (dirty unsaved buffer).
	doc.Buffer.Apply([]text.Edit{{Start: doc.Buffer.Len(), End: doc.Buffer.Len(), Text: "// user unsaved line\n"}}, nil, nil)
	if !doc.Dirty() {
		t.Fatal("expected doc dirty")
	}
	// Agent writes its version to disk and invokes onACPFileWrittenWithState.
	agentText := "package demo\nvar v = 2\n"
	if err := os.WriteFile(f, []byte(agentText), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(f, orig, true, agentText, "Claude")

	// User's unsaved line MUST still be in the buffer and ExternalConflict MUST be set.
	if !strings.Contains(doc.Buffer.String(), "// user unsaved line") {
		t.Fatalf("ACP write clobbered user's dirty buffer: %q", doc.Buffer.String())
	}
	if !doc.Dirty() {
		t.Fatal("expected doc to remain dirty")
	}
	rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(f))
	if rf == nil || !rf.ExternalConflict {
		t.Fatalf("expected ExternalConflict=true on dirty open buffer, got %+v", rf)
	}
	// Resolving with [l] Load Disk puts user's buffer as diff base and loads agent text.
	app.openAgentReview()
	app.reviewResolveConflict(true)
	if rf.ExternalConflict {
		t.Fatal("expected conflict cleared after Load Disk")
	}
	if !strings.Contains(rf.BaseText, "// user unsaved line") || doc.Buffer.String() != agentText {
		t.Fatalf("unexpected post-Load-Disk state: base=%q buf=%q", rf.BaseText, doc.Buffer.String())
	}
}

func TestReviewFix2_InlineEditAndUnsavedRejectEnterDocLifecycle(t *testing.T) {
	root := t.TempDir()
	fInline := filepath.Join(root, "unopened_inline.go")
	fReject := filepath.Join(root, "unopened_reject.go")
	orig := "package demo\nvar x = 1\n"
	mod := "package demo\nvar x = 2\n"
	if err := os.WriteFile(fInline, []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fReject, []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.cfg.AgentReview.AutoSaveOnReject = config.BoolPtr(false)
	app.onACPFileWritten(fInline, orig, true, mod, "Claude")
	app.onACPFileWritten(fReject, orig, true, mod, "Claude")

	// Neither file is in a.docs yet.
	if snap := app.daemonSnapshot(); snap.DirtyDocs != 0 {
		t.Fatalf("expected 0 dirty docs initially, got %d", snap.DirtyDocs)
	}

	// Inline-edit unopened_inline.go and close review without saving.
	app.openAgentReview()
	app.enterReviewInlineEdit(-1)
	editedDoc := app.agentReview.EditDoc
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyRune, "Z", 0), "Z")
	app.closeAgentReview()

	// Daemon DirtyDocs AND a.docs MUST see the dirty inline-edited doc!
	if snap := app.daemonSnapshot(); snap.DirtyDocs < 1 {
		t.Fatalf("expected DirtyDocs >= 1 after inline editing unopened file, got %d", snap.DirtyDocs)
	}
	// Normal app.open(fInline) MUST reuse the exact same *editor.Document instance!
	if err := app.open(fInline); err != nil {
		t.Fatal(err)
	}
	if app.view().Doc != editedDoc {
		t.Fatal("expected normal app.open to reuse the exact inline-edited *editor.Document")
	}

	// Rejecting unopened_reject.go with AutoSaveOnReject=false also enters a.docs as dirty.
	app.openAgentReview()
	for i, f := range app.agentReview.Session.Files {
		if strings.HasSuffix(f.RelPath, "unopened_reject.go") {
			app.jumpReviewToFile(i)
			break
		}
	}
	app.reviewRejectCurrentHunk()
	if snap := app.daemonSnapshot(); snap.DirtyDocs < 2 {
		t.Fatalf("expected DirtyDocs >= 2 after unsaved reject of unopened file, got %d", snap.DirtyDocs)
	}
}

func TestReviewFix3_NextTurnRejectPreservesAcceptedPreviousTurn(t *testing.T) {
	root := t.TempDir()
	fAccepted := filepath.Join(root, "accepted.go")
	fPending := filepath.Join(root, "pending.go")
	v0 := "package demo\nvar a = 0\n"
	v1 := "package demo\nvar a = 1\n"
	v2 := "package demo\nvar a = 2\n"
	p0 := "package demo\nvar p = 0\n"
	p1 := "package demo\nvar p = 1\n"
	p2 := "package demo\nvar p = 2\n"

	if err := os.WriteFile(fAccepted, []byte(v0), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fPending, []byte(p0), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	if err := app.open(fAccepted); err != nil {
		t.Fatal(err)
	}

	// Turn 1: agent edits accepted.go (v0 -> v1) and pending.go (p0 -> p1).
	app.onACPTurnStarted("Claude", "turn-1")
	if err := os.WriteFile(fAccepted, []byte(v1), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(fAccepted, v0, true, v1, "Claude")
	if err := os.WriteFile(fPending, []byte(p1), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(fPending, p0, true, p1, "Claude")

	// User accepts accepted.go (pruned from pending session), leaving pending.go unaccepted.
	app.openAgentReview()
	app.jumpReviewToFile(0) // accepted.go sorts before pending.go
	app.reviewAcceptCurrentFile()
	if app.agentReview.Session.FileByPath(app.canonicalReviewPath(fAccepted)) != nil {
		t.Fatal("expected accepted.go pruned after Accept File")
	}

	// Turn 2: agent edits accepted.go (v1 -> v2) and pending.go (p1 -> p2).
	app.onACPTurnStarted("Claude", "turn-2")
	if err := os.WriteFile(fAccepted, []byte(v2), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(fAccepted, v1, true, v2, "Claude")
	if err := os.WriteFile(fPending, []byte(p2), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(fPending, p1, true, p2, "Claude")

	// Rejecting Turn 2 on accepted.go MUST revert to v1 (preserving Turn 1's accepted edit), NOT v0!
	app.openAgentReview()
	app.jumpReviewToFile(0) // accepted.go
	app.reviewRejectCurrentHunk()
	gotAccepted, err := os.ReadFile(fAccepted)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotAccepted) != v1 {
		t.Fatalf("Turn 2 Reject undid accepted Turn 1! got=%q want=%q", string(gotAccepted), v1)
	}

	// Meanwhile pending.go (never accepted in Turn 1) MUST still have p0 as its BaseText!
	rfPend := app.agentReview.Session.FileByPath(app.canonicalReviewPath(fPending))
	if rfPend == nil || rfPend.BaseText != p0 {
		t.Fatalf("expected still-pending file to retain original Turn 1 base p0, got %+v", rfPend)
	}
}

func TestReviewFix4_InlineEditTracksTargetAcrossListResort(t *testing.T) {
	root := t.TempDir()
	fB := filepath.Join(root, "b.txt")
	fA := filepath.Join(root, "a.txt")
	if err := os.WriteFile(fB, []byte("b-new\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fA, []byte("a-new\n"), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(fB, "b-old\n", true, "b-new\n", "Claude")
	app.openAgentReview()
	app.enterReviewInlineEdit(-1)

	// Incoming ACP edit for a.txt sorts ahead of b.txt in st.Session.Files!
	app.onACPFileWritten(fA, "a-old\n", true, "a-new\n", "Claude")

	// Type while still editing b.txt and force debounced recompute.
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyRune, "!", 0), "!")
	app.flushReviewEditRecompute(true)

	rfA := app.agentReview.Session.FileByPath(app.canonicalReviewPath(fA))
	rfB := app.agentReview.Session.FileByPath(app.canonicalReviewPath(fB))
	if rfA == nil || rfA.CurrText != "a-new\n" {
		t.Fatalf("inline edit on b.txt corrupted a.txt snapshot: got %q", rfA.CurrText)
	}
	if rfB == nil || !strings.Contains(rfB.CurrText, "!") {
		t.Fatalf("expected inline edit applied to b.txt after resort, got %q", rfB.CurrText)
	}
}

func TestReviewFix5_DeleteFailureRetainsEntryAndRejectAllReportsFailure(t *testing.T) {
	root := t.TempDir()
	// Non-empty directory at target path causes os.Remove to fail.
	nonEmptyDir := filepath.Join(root, "blocked_entry")
	if err := os.MkdirAll(nonEmptyDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonEmptyDir, "child.txt"), []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	goodNew := filepath.Join(root, "good_new.txt")
	if err := os.WriteFile(goodNew, []byte("new\n"), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.ensureAgentReview().Session.UpsertFile(app.canonicalReviewPath(nonEmptyDir), "blocked_entry", "", false, "placeholder\n", true, review.SourceACP, "Claude")
	app.onACPFileWritten(goodNew, "", false, "new\n", "Claude")
	app.openAgentReview()

	// Whole-file Reject on undeletable entry MUST return error and retain entry.
	rfBlocked := app.agentReview.Session.FileByPath(app.canonicalReviewPath(nonEmptyDir))
	if err := app.doRejectReviewFile(rfBlocked); err == nil {
		t.Fatal("expected error when deleting non-empty directory")
	}
	if app.agentReview.Session.FileByPath(app.canonicalReviewPath(nonEmptyDir)) == nil {
		t.Fatal("failed delete must NOT remove pending review entry")
	}

	// Reject All deletes good_new.txt, retains blocked_entry, keeps review open, and reports failure.
	app.reviewRejectAll()
	if app.modal == nil || len(app.modal.Items) == 0 {
		t.Fatal("expected Reject All confirmation modal")
	}
	app.modal.Items[0].Action()
	if _, err := os.Stat(goodNew); !os.IsNotExist(err) {
		t.Fatalf("expected good_new.txt deleted by Reject All, err=%v", err)
	}
	if app.agentReview.Session.FileByPath(app.canonicalReviewPath(nonEmptyDir)) == nil {
		t.Fatal("expected failed entry retained after Reject All")
	}
	if !app.reviewingAgent() {
		t.Fatal("expected review to remain open when Reject All has failures")
	}
	if !strings.Contains(app.message, "failure") {
		t.Fatalf("expected Reject All failure notification, got %q", app.message)
	}
}

func TestReviewFix7_LargeGitTrackedFileRejectNeverDeletesFile(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")

	largePath := filepath.Join(root, "large.txt")
	// Slightly over 1 MiB (exceeds git.MaxGutterBytes = 1<<20).
	baseBody := strings.Repeat("0123456789abcdef\n", 66_000) // ~1.12 MiB
	if err := os.WriteFile(largePath, []byte(baseBody), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "large.txt")
	runGit("commit", "-m", "add large tracked file")

	// Modify one line on disk.
	if err := os.WriteFile(largePath, []byte("MODIFIED LINE\n"+baseBody), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.openWorkspaceChangesReview()

	// Drain async syncGitAgentChangesAsync callback.
	deadline := time.Now().Add(5 * time.Second)
	for !app.reviewingAgent() && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	if !app.reviewingAgent() {
		t.Fatal("expected review opened for modified large tracked file")
	}
	rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(largePath))
	if rf == nil {
		t.Fatal("expected large.txt in review session")
	}
	if !rf.BaseExists || !rf.BaseUnavailable {
		t.Fatalf("expected BaseExists=true and BaseUnavailable=true for >1MiB tracked file, got BaseExists=%v BaseUnavailable=%v", rf.BaseExists, rf.BaseUnavailable)
	}

	// Attempt Reject File -> MUST refuse and MUST NOT delete large.txt!
	if err := app.doRejectReviewFile(rf); err == nil {
		t.Fatal("expected doRejectReviewFile to refuse when BaseUnavailable=true")
	}
	if _, err := os.Stat(largePath); err != nil {
		t.Fatalf("tracked >1MiB file was DELETED by Reject File: %v", err)
	}
	if app.agentReview.Session.FileByPath(app.canonicalReviewPath(largePath)) == nil {
		t.Fatal("expected large.txt review item retained when reject is disabled")
	}
}

func TestAgentReviewNavFileActionsLastHunkUndoOpenAndReadOnly(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "one.go")
	f2 := filepath.Join(root, "two.go")
	if err := os.WriteFile(f1, []byte("package demo\nvar a = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("package demo\nvar b = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(f1, "package demo\nvar a = 1\n", true, "package demo\nvar a = 2\n", "Claude")
	app.onACPFileWritten(f2, "package demo\nvar b = 1\n", true, "package demo\nvar b = 2\n", "Claude")

	// Read-Only blocks review.open & setReadOnly resets review.
	app.setReadOnly(true)
	app.execute("review.open")
	if app.reviewingAgent() {
		t.Fatal("review must not open in Read-Only mode")
	}
	app.setReadOnly(false)
	app.onACPFileWritten(f1, "package demo\nvar a = 1\n", true, "package demo\nvar a = 2\n", "Claude")
	app.onACPFileWritten(f2, "package demo\nvar b = 1\n", true, "package demo\nvar b = 2\n", "Claude")

	app.openAgentReview()
	app.draw()

	// Keyboard navigation: ] / [ / n / p / b.
	app.agentReviewKey(tcell.NewEventKey(tcell.KeyRune, "]", 0), "]")
	if app.agentReview.SelectedFile != 1 {
		t.Fatalf("expected ] to advance to file 1, got %d", app.agentReview.SelectedFile)
	}
	app.agentReviewKey(tcell.NewEventKey(tcell.KeyRune, "[", 0), "[")
	if app.agentReview.SelectedFile != 0 {
		t.Fatalf("expected [ to move back to file 0, got %d", app.agentReview.SelectedFile)
	}

	// Accept entire file 0 via 'a' (its only hunk -> pruned from Session), then undo via 'u'!
	app.agentReviewKey(tcell.NewEventKey(tcell.KeyRune, "a", 0), "a")
	if got := len(app.agentReview.Session.Files); got != 1 {
		t.Fatalf("expected 1 file left after accepting file 0, got %d", got)
	}
	app.agentReviewKey(tcell.NewEventKey(tcell.KeyRune, "u", 0), "u")
	if got := len(app.agentReview.Session.Files); got != 2 {
		t.Fatalf("expected session-level u undo to restore pruned file 0, got %d files", got)
	}

	// In-place edit: type + auto-pair + Ctrl+Z undo + press 'o' to verify Single Source of Truth!
	app.agentReviewKey(tcell.NewEventKey(tcell.KeyRune, "i", 0), "i")
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyRune, "X", 0), "X")
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyCtrlZ, "", tcell.ModCtrl), "ctrl+z")
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyRune, "Y", 0), "Y")
	app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyEsc, "", 0), "escape")

	// Open in normal editor tab ('o'): MUST preserve unsaved in-place edit 'Y'!
	app.agentReviewKey(tcell.NewEventKey(tcell.KeyRune, "o", 0), "o")
	if app.reviewingAgent() {
		t.Fatal("expected review closed after opening file")
	}
	if !strings.Contains(app.view().Doc.Buffer.String(), "Y") {
		t.Fatalf("expected 'o' to promote managed review document preserving unsaved edit, got %q", app.view().Doc.Buffer.String())
	}

	// Conflict [c] Compare side-by-side check.
	app.onExternalDirtyDocConflict(app.view().Doc)
	app.openAgentReview()
	app.agentReviewKey(tcell.NewEventKey(tcell.KeyRune, "c", 0), "c")
	if !app.comparing() || app.comparison.Pair.OldLabel != "YOUR UNSAVED BUFFER" {
		t.Fatalf("expected [c] Compare to open side-by-side comparison")
	}
}

func TestReviewFix9_WatcherLargeTrackedFileFromCleanGitNeverDeleted(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")

	largePath := filepath.Join(root, "large.txt")
	baseBody := strings.Repeat("0123456789abcdef\n", 66_000) // ~1.12 MiB > git.MaxGutterBytes (1 MiB)
	if err := os.WriteFile(largePath, []byte(baseBody), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "large.txt")
	runGit("commit", "-m", "add large tracked file")

	// Start app from a CLEAN Git working tree (app.git.Files is empty) with an active external agent.
	app, _ := testAppAt(t, root, "")
	app.ensureAgentReview().ActiveTerminalAgent = "Codex"
	if len(app.git.Files) != 0 {
		t.Fatalf("expected clean initial git state, got %d files", len(app.git.Files))
	}

	// Simulate an external edit to the >1 MiB tracked file AND a genuinely new untracked file.
	modBody := "EXTERNAL EDIT\n" + baseBody
	if err := os.WriteFile(largePath, []byte(modBody), 0644); err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(root, "brand_new.go")
	if err := os.WriteFile(newPath, []byte("package demo\nfunc added() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	app.onExternalWatchEvents([]workspace.WatchEvent{
		{Path: largePath},
		{Path: newPath},
	})

	largeCanon := app.canonicalReviewPath(largePath)
	newCanon := app.canonicalReviewPath(newPath)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if app.agentReview != nil &&
			app.agentReview.Session.FileByPath(largeCanon) != nil &&
			app.agentReview.Session.FileByPath(newCanon) != nil {
			break
		}
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}

	rfLarge := app.agentReview.Session.FileByPath(largeCanon)
	if rfLarge == nil {
		t.Fatal("expected large.txt ingested via watcher")
	}
	if !rfLarge.BaseExists || !rfLarge.BaseUnavailable {
		t.Fatalf("expected large tracked file BaseExists=true BaseUnavailable=true, got BaseExists=%v BaseUnavailable=%v", rfLarge.BaseExists, rfLarge.BaseUnavailable)
	}
	if _, _, cached := app.agentReview.Baselines.Get(largeCanon); cached {
		t.Fatal("must not cache false-untracked baseline for BaseUnavailable tracked file")
	}
	if err := app.doRejectReviewFile(rfLarge); err == nil {
		t.Fatal("expected doRejectReviewFile to refuse when BaseUnavailable=true")
	}
	data, err := os.ReadFile(largePath)
	if err != nil {
		t.Fatalf("large tracked file must not be deleted on reject: %v", err)
	}
	if len(data) != len(modBody) {
		t.Fatalf("expected large tracked file content preserved (%d bytes), got %d bytes", len(modBody), len(data))
	}

	// Untracked file WITHOUT a pre-edit baseline cannot be distinguished from a
	// pre-existing untracked user draft, so watcher fails closed (BaseUnavailable=true).
	rfNew := app.agentReview.Session.FileByPath(newCanon)
	if rfNew == nil {
		t.Fatal("expected brand_new.go ingested via watcher")
	}
	if !rfNew.BaseExists || !rfNew.BaseUnavailable {
		t.Fatalf("expected untracked brand_new.go without pre-edit snapshot to set BaseExists=true BaseUnavailable=true, got BaseExists=%v BaseUnavailable=%v", rfNew.BaseExists, rfNew.BaseUnavailable)
	}
	if err := app.doRejectReviewFile(rfNew); err == nil {
		t.Fatal("expected doRejectReviewFile to refuse for untracked file without pre-edit snapshot")
	}

	// Even if a stale false-untracked ("", false) baseline were injected, syncGitAgentChangesAsync must purge it.
	app.agentReview.Baselines.Set(largeCanon, "", false)
	app.syncGitAgentChangesAsync(review.SourceWorkspaceGit, "Workspace", false)
	purgeDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(purgeDeadline) {
		if _, _, cached := app.agentReview.Baselines.Get(largeCanon); !cached {
			break
		}
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	rfLarge = app.agentReview.Session.FileByPath(largeCanon)
	if rfLarge == nil || !rfLarge.BaseExists || !rfLarge.BaseUnavailable {
		t.Fatalf("expected syncGitAgentChangesAsync to keep BaseExists=true BaseUnavailable=true, got %+v", rfLarge)
	}
	if _, _, cached := app.agentReview.Baselines.Get(largeCanon); cached {
		t.Fatal("expected stale false-untracked baseline deleted by syncGitAgentChangesAsync")
	}
}

func TestReviewFix10_UndoAcceptPreservesBaseUnavailableProtection(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")

	largePath := filepath.Join(root, "large.txt")
	otherPath := filepath.Join(root, "other.go")
	baseBody := strings.Repeat("0123456789abcdef\n", 66_000) // ~1.12 MiB
	if err := os.WriteFile(largePath, []byte(baseBody), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, []byte("package demo\nvar x = 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "large.txt", "other.go")
	runGit("commit", "-m", "initial")

	modLarge := "MODIFIED\n" + baseBody
	if err := os.WriteFile(largePath, []byte(modLarge), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, []byte("package demo\nvar x = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.openWorkspaceChangesReview()
	deadline := time.Now().Add(5 * time.Second)
	for !app.reviewingAgent() && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	if !app.reviewingAgent() {
		t.Fatal("expected workspace review opened")
	}

	largeCanon := app.canonicalReviewPath(largePath)
	largeIdx := -1
	for i, f := range app.agentReview.Session.Files {
		if app.canonicalReviewPath(f.AbsPath) == largeCanon {
			largeIdx = i
			break
		}
	}
	if largeIdx < 0 {
		t.Fatal("expected large.txt in review session")
	}
	app.jumpReviewToFile(largeIdx)

	// Accept File on large.txt -> pruned from session while other.go keeps review open.
	app.reviewAcceptCurrentFile()
	if app.agentReview.Session.FileByPath(largeCanon) != nil {
		t.Fatal("expected large.txt pruned after Accept File")
	}
	if !app.reviewingAgent() {
		t.Fatal("expected review still open because other.go remains pending")
	}

	// Undo Accept ('u') -> large.txt MUST return with BaseUnavailable=true and clean Baselines!
	app.reviewUndoAccept()
	rf := app.agentReview.Session.FileByPath(largeCanon)
	if rf == nil {
		t.Fatal("expected large.txt restored by Undo Accept")
	}
	if !rf.BaseExists || !rf.BaseUnavailable {
		t.Fatalf("expected BaseExists=true BaseUnavailable=true after Undo Accept, got BaseExists=%v BaseUnavailable=%v", rf.BaseExists, rf.BaseUnavailable)
	}
	if _, _, cached := app.agentReview.Baselines.Get(largeCanon); cached {
		t.Fatal("Undo Accept must not populate Baselines with empty base for BaseUnavailable file")
	}

	// Reject File after Undo Accept MUST refuse and MUST NOT truncate large.txt to 0 bytes!
	if err := app.doRejectReviewFile(rf); err == nil {
		t.Fatal("expected doRejectReviewFile to refuse after Undo Accept on BaseUnavailable file")
	}
	data, err := os.ReadFile(largePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != len(modLarge) {
		t.Fatalf("large.txt was truncated/corrupted after Undo Accept + Reject: got %d bytes, want %d", len(data), len(modLarge))
	}

	// Also verify model-level File.UndoAccept preserves BaseUnavailable.
	mf := review.NewFile("/tmp/big.txt", "big.txt", "", true, "content\n", true, review.SourceWorkspaceGit, "Workspace")
	mf.BaseUnavailable = true
	mf.BaseUnavailableMsg = "too big"
	mf.Recompute("content\n", true)
	if !mf.AcceptAll() || mf.BaseUnavailable {
		t.Fatal("expected AcceptAll to clear BaseUnavailable")
	}
	if !mf.UndoAccept() || !mf.BaseUnavailable || mf.BaseUnavailableMsg != "too big" {
		t.Fatalf("expected model UndoAccept to restore BaseUnavailable, got %+v", mf)
	}
}

func TestReviewFix11_RejectNewFileKeepEmptyTracksDirtyDoc(t *testing.T) {
	root := t.TempDir()
	createdPath := filepath.Join(root, "created.go")
	deletedPath := filepath.Join(root, "deleted.go")
	if err := os.WriteFile(createdPath, []byte("package demo\nfunc keepEmpty() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deletedPath, []byte("package demo\nfunc removeMe() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.cfg.AgentReview.AutoSaveOnReject = config.BoolPtr(false)
	app.onACPFileWritten(createdPath, "", false, "package demo\nfunc keepEmpty() {}\n", "Claude")
	app.onACPFileWritten(deletedPath, "", false, "package demo\nfunc removeMe() {}\n", "Claude")

	if snap := app.daemonSnapshot(); snap.DirtyDocs != 0 {
		t.Fatalf("expected 0 dirty docs initially, got %d", snap.DirtyDocs)
	}

	// Reject the only hunk of created.go and pick "Keep empty file".
	app.openAgentReview()
	for i, f := range app.agentReview.Session.Files {
		if strings.HasSuffix(f.RelPath, "created.go") {
			app.jumpReviewToFile(i)
			break
		}
	}
	app.reviewRejectCurrentHunk()
	if app.modal == nil {
		t.Fatal("expected Delete/Keep empty file confirmation modal")
	}
	var keepAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Keep empty file" {
			keepAction = it.Action
			break
		}
	}
	if keepAction == nil {
		t.Fatal("expected 'Keep empty file' modal option")
	}
	app.modal = nil
	keepAction()
	app.closeAgentReview()

	if snap := app.daemonSnapshot(); snap.DirtyDocs < 1 {
		t.Fatalf("expected DirtyDocs >= 1 after Keep empty file with AutoSaveOnReject=false, got %d", snap.DirtyDocs)
	}
	var createdDocFound bool
	for _, d := range app.docs {
		if d != nil && sameCanonicalPath(d.Path, createdPath) && d.Dirty() && d.Buffer.String() == "" {
			createdDocFound = true
			break
		}
	}
	if !createdDocFound {
		t.Fatal("expected dirty emptied created.go document registered in app.docs")
	}

	// Now reject deleted.go and pick "Delete file": file removed cleanly without spawning a Save modal.
	app.openAgentReview()
	for i, f := range app.agentReview.Session.Files {
		if strings.HasSuffix(f.RelPath, "deleted.go") {
			app.jumpReviewToFile(i)
			break
		}
	}
	app.reviewRejectCurrentHunk()
	if app.modal == nil {
		t.Fatal("expected Delete/Keep modal for deleted.go")
	}
	var deleteAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Delete file" {
			deleteAction = it.Action
			break
		}
	}
	if deleteAction == nil {
		t.Fatal("expected 'Delete file' modal option")
	}
	app.modal = nil
	deleteAction()
	if app.modal != nil {
		t.Fatalf("unexpected secondary modal after confirming Delete file: %q", app.modal.Title)
	}
	if _, err := os.Stat(deletedPath); !os.IsNotExist(err) {
		t.Fatalf("expected deleted.go removed from disk, err=%v", err)
	}
	for _, d := range app.docs {
		if d != nil && sameCanonicalPath(d.Path, deletedPath) {
			t.Fatal("deleted.go must not remain open in app.docs after Delete file")
		}
	}
}

func TestReviewFix12_CloseDocumentDiscardClearsReviewCache(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "discard_me.go")
	orig := "package demo\nvar v = 1\n"
	disk := "package demo\nvar v = 2\n"
	if err := os.WriteFile(path, []byte(disk), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(path, orig, true, disk, "Claude")

	// Inline-edit the unopened file in Agent Review, then close review without saving.
	app.openAgentReview()
	app.enterReviewInlineEdit(-1)
	editedDoc := app.agentReview.EditDoc
	for _, ch := range "DISCARDED" {
		app.agentReviewEditKey(tcell.NewEventKey(tcell.KeyRune, string(ch), 0), string(ch))
	}
	app.closeAgentReview()

	if editedDoc == nil || !editedDoc.Dirty() || !strings.Contains(editedDoc.Buffer.String(), "DISCARDED") {
		t.Fatalf("expected dirty inline-edited doc containing DISCARDED")
	}

	// Close the document and choose "Discard".
	app.closeDocument(editedDoc)
	if app.modal == nil {
		t.Fatal("expected Save/Discard modal when closing dirty review-edited doc")
	}
	var discardAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Discard" {
			discardAction = it.Action
			break
		}
	}
	if discardAction == nil {
		t.Fatal("expected Discard option in close modal")
	}
	app.modal = nil
	discardAction()

	if snap := app.daemonSnapshot(); snap.DirtyDocs != 0 {
		t.Fatalf("expected 0 dirty docs after Discard, got %d", snap.DirtyDocs)
	}
	if cached := app.cachedReviewDocForPath(path); cached != nil {
		t.Fatal("expected discarded document evicted from agentReview.Docs cache")
	}

	// Reopen the file normally: discarded edits MUST NOT reappear!
	if err := app.open(path); err != nil {
		t.Fatal(err)
	}
	got := app.view().Doc.Buffer.String()
	if strings.Contains(got, "DISCARDED") || got != disk {
		t.Fatalf("discarded edit revived on reopen: got %q, want %q", got, disk)
	}
	rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(path))
	if rf == nil || rf.CurrText != disk {
		t.Fatalf("expected review file entry refreshed from disk after Discard, got %+v", rf)
	}
}

func TestReviewFix13_MidTurnAcceptNotRelistedOnTurnFinishGitSync(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")

	aPath := filepath.Join(root, "a.go")
	v0 := "package demo\nvar a = 0\n"
	v1 := "package demo\nvar a = 1\n"
	v2 := "package demo\nvar a = 2\n"
	if err := os.WriteFile(aPath, []byte(v0), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "a.go")
	runGit("commit", "-m", "initial")

	app, _ := testAppAt(t, root, "")
	app.onACPTurnStarted("Claude", "turn-1")

	// Agent edits a.go mid-turn.
	if err := os.WriteFile(aPath, []byte(v1), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(aPath, v0, true, v1, "Claude")

	// User opens review and accepts a.go while the turn is still running.
	app.openAgentReview()
	app.reviewAcceptCurrentFile()
	if len(app.agentReview.Session.Files) != 0 {
		t.Fatalf("expected 0 pending files after mid-turn accept, got %d", len(app.agentReview.Session.Files))
	}

	// Drain any pending refreshGit callbacks from onACPFileWritten before testing turn finish.
	for {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(80 * time.Millisecond):
			goto drained
		}
	}
drained:

	// Turn finishes -> triggers syncGitAgentChangesAsync(review.SourceACP, "Claude", false).
	app.onACPTurnFinished("Claude")
	// Drain the turn-finish Git sync callback and any follow-up updates.
	gotUpdate := false
	finishDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(finishDeadline) {
		select {
		case fn := <-app.updates:
			fn()
			gotUpdate = true
		case <-time.After(120 * time.Millisecond):
			if gotUpdate {
				goto checkedFinish
			}
		}
	}
checkedFinish:
	if !gotUpdate {
		t.Fatal("timed out waiting for onACPTurnFinished Git sync")
	}

	canon := app.canonicalReviewPath(aPath)
	if rf := app.agentReview.Session.FileByPath(canon); rf != nil {
		t.Fatalf("mid-turn accepted file was re-listed by turn-end Git auto-sync: %+v", rf)
	}

	// Subsequent edit after acceptance (v1 -> v2) MUST be listed with BaseText == v1 (preserving accepted v1)!
	if err := os.WriteFile(aPath, []byte(v2), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPTurnFinished("Claude")
	secondDeadline := time.Now().Add(5 * time.Second)
	for app.agentReview.Session.FileByPath(canon) == nil && time.Now().Before(secondDeadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	rf := app.agentReview.Session.FileByPath(canon)
	if rf == nil {
		t.Fatal("expected post-accept edit (v1 -> v2) to be surfaced in review")
	}
	if rf.BaseText != v1 || rf.CurrText != v2 {
		t.Fatalf("expected incremental diff v1->v2 after prior accept, got base=%q curr=%q", rf.BaseText, rf.CurrText)
	}
}

func TestReviewFix14_ACPWriteOverUnavailableLargeBaselineNeverTruncatesOnReject(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")

	largePath := filepath.Join(root, "large.txt")
	baseBody := strings.Repeat("0123456789abcdef\n", 66_000) // ~1.12 MiB > git.MaxGutterBytes
	if err := os.WriteFile(largePath, []byte(baseBody), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "large.txt")
	runGit("commit", "-m", "add large tracked file")

	v1 := "PRE_ACP_EDIT\n" + baseBody
	if err := os.WriteFile(largePath, []byte(v1), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.openWorkspaceChangesReview()
	deadline := time.Now().Add(5 * time.Second)
	for !app.reviewingAgent() && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	largeCanon := app.canonicalReviewPath(largePath)
	rf := app.agentReview.Session.FileByPath(largeCanon)
	if rf == nil || !rf.BaseExists || !rf.BaseUnavailable || rf.BaseText != "" {
		t.Fatalf("expected initial Workspace Review BaseUnavailable entry with empty placeholder BaseText, got %+v", rf)
	}

	// Sub-case A: ACP writes over large.txt in turn mode with real pre-write baseline v1.
	// BaseText MUST be updated to v1 before lifting BaseUnavailable, so Reject restores v1 (never 0 bytes).
	v2 := "ACP_LINE\n" + v1
	if err := os.WriteFile(largePath, []byte(v2), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(largePath, v1, true, v2, "Claude")

	rf = app.agentReview.Session.FileByPath(largeCanon)
	if rf == nil || rf.BaseUnavailable {
		t.Fatalf("expected BaseUnavailable lifted after valid pre-ACP baseline capture, got %+v", rf)
	}
	if rf.BaseText != v1 {
		t.Fatalf("expected BaseText updated to pre-ACP content (%d bytes), got %d bytes", len(v1), len(rf.BaseText))
	}
	if err := app.doRejectReviewFile(rf); err != nil {
		t.Fatalf("doRejectReviewFile failed: %v", err)
	}
	gotBytes, err := os.ReadFile(largePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != v1 {
		t.Fatalf("expected Reject File to restore pre-ACP v1 (%d bytes), got %d bytes", len(v1), len(gotBytes))
	}

	// Sub-case B: In Git HEAD baseline mode, ACP's diskBase is NOT HEAD; BaseUnavailable MUST remain set
	// and Reject File MUST refuse rather than truncating large.txt to 0 bytes.
	app.resetAgentReview()
	app.ensureAgentReview().BaselineMode = "head"
	app.openWorkspaceChangesReview()
	deadline = time.Now().Add(5 * time.Second)
	for !app.reviewingAgent() && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	rf = app.agentReview.Session.FileByPath(largeCanon)
	if rf == nil || !rf.BaseUnavailable {
		t.Fatalf("expected BaseUnavailable entry in HEAD mode, got %+v", rf)
	}
	v3 := "ACP_HEAD_MODE\n" + v1
	if err := os.WriteFile(largePath, []byte(v3), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(largePath, v1, true, v3, "Claude")
	rf = app.agentReview.Session.FileByPath(largeCanon)
	if rf == nil || !rf.BaseUnavailable {
		t.Fatalf("expected BaseUnavailable preserved in HEAD mode when Git HEAD base is missing, got %+v", rf)
	}
	if err := app.doRejectReviewFile(rf); err == nil {
		t.Fatal("expected doRejectReviewFile to refuse while BaseUnavailable=true")
	}
	gotBytes, err = os.ReadFile(largePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != v3 {
		t.Fatalf("large.txt must remain intact (%d bytes), got %d bytes", len(v3), len(gotBytes))
	}
}

func TestReviewFix15_RejectNewFileVerifiesDiskSnapshotBeforeDelete(t *testing.T) {
	root := t.TempDir()

	// Sub-case A: Whole-file Reject confirmation modal must not delete content written after modal opened.
	createdPath := filepath.Join(root, "created.go")
	v1 := "package demo\nvar a = 1\n"
	v1WithUser := "package demo\nvar a = 1\n// user added while modal open\n"
	if err := os.WriteFile(createdPath, []byte(v1), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(createdPath, "", false, v1, "Claude")
	app.openAgentReview()
	app.reviewRejectCurrentFile()
	if app.modal == nil {
		t.Fatal("expected Reject File confirmation modal")
	}
	var rejectFileAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Reject file" {
			rejectFileAction = it.Action
			break
		}
	}
	if rejectFileAction == nil {
		t.Fatal("expected Reject file modal action")
	}

	// User appends a line on disk while the confirmation modal is open.
	if err := os.WriteFile(createdPath, []byte(v1WithUser), 0644); err != nil {
		t.Fatal(err)
	}
	app.modal = nil
	rejectFileAction()

	data, err := os.ReadFile(createdPath)
	if err != nil {
		t.Fatalf("created.go was deleted despite post-modal disk write: %v", err)
	}
	if string(data) != v1WithUser {
		t.Fatalf("expected user-modified created.go preserved, got %q", string(data))
	}
	rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(createdPath))
	if rf == nil || rf.CurrText != v1WithUser {
		t.Fatalf("expected review entry refreshed with new disk content, got %+v", rf)
	}

	// After inspecting refreshed content, confirming Reject File with no further edits deletes cleanly.
	app.reviewRejectCurrentFile()
	rejectFileAction = nil
	for _, it := range app.modal.Items {
		if it.Label == "Reject file" {
			rejectFileAction = it.Action
			break
		}
	}
	app.modal = nil
	rejectFileAction()
	if _, err := os.Stat(createdPath); !os.IsNotExist(err) {
		t.Fatalf("expected created.go deleted after re-confirming refreshed snapshot, err=%v", err)
	}

	// Sub-case B: Single-hunk Reject -> "Delete file" confirmation modal must also verify disk version.
	hunkPath := filepath.Join(root, "hunk_new.go")
	hv1 := "package demo\nvar b = 1\n"
	hv1WithUser := "package demo\nvar b = 1\n// user edit before delete\n"
	if err := os.WriteFile(hunkPath, []byte(hv1), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(hunkPath, "", false, hv1, "Claude")
	app.openAgentReview()
	app.reviewRejectCurrentHunk()
	if app.modal == nil {
		t.Fatal("expected Delete agent-created file confirmation modal")
	}
	var deleteAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Delete file" {
			deleteAction = it.Action
			break
		}
	}
	if deleteAction == nil {
		t.Fatal("expected Delete file modal option")
	}

	// Write new user content to disk while Delete modal is open.
	if err := os.WriteFile(hunkPath, []byte(hv1WithUser), 0644); err != nil {
		t.Fatal(err)
	}
	app.modal = nil
	deleteAction()

	data, err = os.ReadFile(hunkPath)
	if err != nil {
		t.Fatalf("hunk_new.go was deleted despite post-modal disk write: %v", err)
	}
	if string(data) != hv1WithUser {
		t.Fatalf("expected user-modified hunk_new.go preserved, got %q", string(data))
	}
	rfHunk := app.agentReview.Session.FileByPath(app.canonicalReviewPath(hunkPath))
	if rfHunk == nil || rfHunk.CurrText != hv1WithUser {
		t.Fatalf("expected hunk_new.go review entry refreshed to disk content, got %+v", rfHunk)
	}
	for _, d := range app.docs {
		if d != nil && sameCanonicalPath(d.Path, hunkPath) {
			if d.Dirty() || d.Buffer.String() != hv1WithUser {
				t.Fatalf("expected document buffer synced cleanly to disk content, dirty=%v buf=%q", d.Dirty(), d.Buffer.String())
			}
		}
	}
}

func TestReviewFix16_AcceptFileDoesNotMarkUnseenDiskVersionAccepted(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")

	aPath := filepath.Join(root, "a.go")
	v0 := "package demo\nvar a = 0\n"
	vA := "package demo\nvar a = 1\n"
	vB := "package demo\nvar a = 2\n"
	if err := os.WriteFile(aPath, []byte(v0), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "a.go")
	runGit("commit", "-m", "initial")

	app, _ := testAppAt(t, root, "")
	app.onACPTurnStarted("Claude", "turn-1")

	// Review shows version A.
	if err := os.WriteFile(aPath, []byte(vA), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(aPath, v0, true, vA, "Claude")
	app.openAgentReview()

	// Drain any earlier refreshGit callbacks.
	for {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(80 * time.Millisecond):
			goto ready
		}
	}
ready:

	// Another process writes unseen version B to disk BEFORE the user clicks Accept File
	// (watcher has not updated UI yet).
	if err := os.WriteFile(aPath, []byte(vB), 0644); err != nil {
		t.Fatal(err)
	}

	// User clicks Accept File while UI still shows version A.
	app.reviewAcceptCurrentFile()

	// Turn ends -> syncGitAgentChangesAsync MUST NOT skip unseen version B!
	app.onACPTurnFinished("Claude")
	canon := app.canonicalReviewPath(aPath)
	deadline := time.Now().Add(5 * time.Second)
	for app.agentReview.Session.FileByPath(canon) == nil && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	rf := app.agentReview.Session.FileByPath(canon)
	if rf == nil {
		t.Fatal("unseen disk version B was erroneously marked accepted and skipped by turn-end sync")
	}
	if rf.BaseText != vA || rf.CurrText != vB {
		t.Fatalf("expected review to surface unseen delta A->B, got base=%q curr=%q", rf.BaseText, rf.CurrText)
	}
}

func TestReviewFix17_RejectExistingClosedFilePreservesPostModalDiskWrite(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "existing.go")
	base := "package demo\nvar a = 1\n"
	v1 := "package demo\nvar a = 2\n"
	v1WithUser := "package demo\nvar a = 2\n// user appended after modal opened\n"
	if err := os.WriteFile(path, []byte(v1), 0644); err != nil {
		t.Fatal(err)
	}

	// File is NOT open in app.docs (closed tab).
	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(path, base, true, v1, "Claude")
	app.openAgentReview()
	app.reviewRejectCurrentFile()
	if app.modal == nil {
		t.Fatal("expected Reject File confirmation modal")
	}
	var rejectAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Reject file" {
			rejectAction = it.Action
			break
		}
	}
	if rejectAction == nil {
		t.Fatal("expected Reject file modal action")
	}

	// User appends a line to disk AFTER opening Reject File confirmation modal.
	if err := os.WriteFile(path, []byte(v1WithUser), 0644); err != nil {
		t.Fatal(err)
	}
	app.modal = nil
	rejectAction()

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != v1WithUser {
		t.Fatalf("existing.go post-modal user edit was overwritten by Reject File: got %q, want %q", string(got), v1WithUser)
	}
	canon := app.canonicalReviewPath(path)
	rf := app.agentReview.Session.FileByPath(canon)
	if rf == nil || rf.CurrText != v1WithUser {
		t.Fatalf("expected existing.go review entry kept and refreshed to %q, got %+v", v1WithUser, rf)
	}

	// After inspecting the refreshed version, confirming Reject File with no further edits reverts to base.
	app.reviewRejectCurrentFile()
	rejectAction = nil
	for _, it := range app.modal.Items {
		if it.Label == "Reject file" {
			rejectAction = it.Action
			break
		}
	}
	app.modal = nil
	rejectAction()

	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != base {
		t.Fatalf("expected second confirmed Reject File to revert to base %q, got %q", base, string(got))
	}
}

func TestReviewFix18_RejectAllIgnoresFilesAddedAfterModalOpened(t *testing.T) {
	root := t.TempDir()
	firstPath := filepath.Join(root, "first.go")
	secondPath := filepath.Join(root, "second.go")
	firstBody := "package demo\nfunc first() {}\n"
	secondBody := "package demo\nfunc second() {}\n"
	if err := os.WriteFile(firstPath, []byte(firstBody), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(firstPath, "", false, firstBody, "Claude")
	app.openAgentReview()

	// Open Reject All confirmation modal when only first.go is in review.
	app.reviewRejectAll()
	if app.modal == nil {
		t.Fatal("expected Reject All confirmation modal")
	}
	var rejectAllAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Reject all changes" {
			rejectAllAction = it.Action
			break
		}
	}
	if rejectAllAction == nil {
		t.Fatal("expected Reject all changes modal action")
	}

	// While confirmation modal is open, agent creates a second file and adds it to review.
	if err := os.WriteFile(secondPath, []byte(secondBody), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(secondPath, "", false, secondBody, "Claude")

	// Confirm the earlier Reject All modal.
	app.modal = nil
	rejectAllAction()

	// first.go (which was in the confirmed snapshot) must be deleted.
	if _, err := os.Stat(firstPath); !os.IsNotExist(err) {
		t.Fatalf("expected first.go deleted by confirmed Reject All, err=%v", err)
	}
	// second.go (added AFTER modal opened) must NOT be deleted and must remain pending in review!
	gotSecond, err := os.ReadFile(secondPath)
	if err != nil {
		t.Fatalf("second.go added after Reject All modal opened was deleted: %v", err)
	}
	if string(gotSecond) != secondBody {
		t.Fatalf("second.go content changed unexpectedly: %q", string(gotSecond))
	}
	if rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(secondPath)); rf == nil {
		t.Fatal("expected second.go to remain in Agent Review after confirming earlier Reject All modal")
	}
	if !app.reviewingAgent() {
		t.Fatal("expected Agent Review to remain open while second.go is still pending")
	}
}

type concurrentWriteOnRemoveBackend struct {
	workspace.Backend
	t           *testing.T
	targetPath  string
	writeBody   string
	sawExpected bool
	triggered   bool
}

func (b *concurrentWriteOnRemoveBackend) Remove(ctx context.Context, path string, expected *workspace.FileInfo) error {
	if sameCanonicalPath(path, b.targetPath) && !b.triggered {
		b.triggered = true
		if expected != nil && expected.Meta.Present {
			b.sawExpected = true
		}
		// Simulate a concurrent write right after review verification and right before backend Remove.
		if err := os.WriteFile(path, []byte(b.writeBody), 0644); err != nil {
			b.t.Fatalf("simulate concurrent write failed: %v", err)
		}
	}
	return b.Backend.Remove(ctx, path, expected)
}

func TestReviewFix19_RemovePassesExpectedFileInfoAndKeepsFileOnConcurrentWrite(t *testing.T) {
	root := t.TempDir()

	// Sub-case A: Whole-file Reject on newly-created file passes expected FileInfo to Remove.
	raceFile := filepath.Join(root, "race_file.go")
	v1 := "package demo\nfunc raceA() {}\n"
	concurrentBody := "package demo\nfunc raceA() {}\n// concurrent write right before Remove\n"
	if err := os.WriteFile(raceFile, []byte(v1), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	baseWS := app.ws
	hookA := &concurrentWriteOnRemoveBackend{
		Backend:    baseWS,
		t:          t,
		targetPath: raceFile,
		writeBody:  concurrentBody,
	}
	app.ws = hookA

	app.onACPFileWritten(raceFile, "", false, v1, "Claude")
	app.openAgentReview()
	rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(raceFile))
	if rf == nil {
		t.Fatal("expected race_file.go in review")
	}
	if err := app.doRejectReviewFile(rf); err == nil {
		t.Fatal("expected doRejectReviewFile to return conflict error when concurrent write lands before Remove")
	}
	if !hookA.sawExpected {
		t.Fatal("expected whole-file Reject Remove to pass non-nil verified workspace.FileInfo")
	}
	got, err := os.ReadFile(raceFile)
	if err != nil {
		t.Fatalf("race_file.go was deleted despite concurrent write before Remove: %v", err)
	}
	if string(got) != concurrentBody {
		t.Fatalf("expected concurrent write preserved on disk, got %q", string(got))
	}
	if rfAfter := app.agentReview.Session.FileByPath(app.canonicalReviewPath(raceFile)); rfAfter == nil || rfAfter.CurrText != concurrentBody {
		t.Fatalf("expected race_file.go review entry retained and refreshed, got %+v", rfAfter)
	}

	// Sub-case B: Single-hunk Reject -> "Delete file" also passes expected FileInfo to Remove.
	raceHunk := filepath.Join(root, "race_hunk.go")
	hv1 := "package demo\nfunc raceB() {}\n"
	concurrentHunkBody := "package demo\nfunc raceB() {}\n// concurrent write before single-hunk Delete\n"
	if err := os.WriteFile(raceHunk, []byte(hv1), 0644); err != nil {
		t.Fatal(err)
	}
	hookB := &concurrentWriteOnRemoveBackend{
		Backend:    baseWS,
		t:          t,
		targetPath: raceHunk,
		writeBody:  concurrentHunkBody,
	}
	app.ws = hookB

	app.onACPFileWritten(raceHunk, "", false, hv1, "Claude")
	app.openAgentReview()
	for i, f := range app.agentReview.Session.Files {
		if sameCanonicalPath(f.AbsPath, raceHunk) {
			app.jumpReviewToFile(i)
			break
		}
	}
	app.reviewRejectCurrentHunk()
	if app.modal == nil {
		t.Fatal("expected Delete agent-created file confirmation modal")
	}
	var deleteAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Delete file" {
			deleteAction = it.Action
			break
		}
	}
	if deleteAction == nil {
		t.Fatal("expected Delete file modal option")
	}
	app.modal = nil
	deleteAction()

	if !hookB.sawExpected {
		t.Fatal("expected single-hunk Delete file Remove to pass non-nil verified workspace.FileInfo")
	}
	gotHunk, err := os.ReadFile(raceHunk)
	if err != nil {
		t.Fatalf("race_hunk.go was deleted despite concurrent write before Remove: %v", err)
	}
	if string(gotHunk) != concurrentHunkBody {
		t.Fatalf("expected concurrent write preserved on disk, got %q", string(gotHunk))
	}
	if rfHunk := app.agentReview.Session.FileByPath(app.canonicalReviewPath(raceHunk)); rfHunk == nil || rfHunk.CurrText != concurrentHunkBody {
		t.Fatalf("expected race_hunk.go review entry retained and refreshed, got %+v", rfHunk)
	}
}

type writeOnNthOpenFileStore struct {
	editor.FileStore
	t          *testing.T
	targetPath string
	triggerOn  int
	writeBody  string
	calls      int
}

func (s *writeOnNthOpenFileStore) OpenData(path string) (string, []byte, bool, editor.DiskState, error) {
	if sameCanonicalPath(path, s.targetPath) {
		s.calls++
		if s.calls == s.triggerOn {
			if err := os.WriteFile(path, []byte(s.writeBody), 0644); err != nil {
				s.t.Fatalf("simulate concurrent write before open failed: %v", err)
			}
		}
	}
	return s.FileStore.OpenData(path)
}

type customFileStoreBackend struct {
	workspace.Backend
	store editor.FileStore
}

func (b *customFileStoreBackend) FileStore() editor.FileStore { return b.store }

func TestReviewFix20_RejectHunkDetectsConcurrentWriteBetweenVerifyAndOpen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "hunk_race.go")
	base := "package demo\nvar a = 1\n"
	v1 := "package demo\nvar a = 2\n"
	v1WithUser := "package demo\nvar a = 2\n// concurrent write between verify and open\n"
	if err := os.WriteFile(path, []byte(v1), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(path, base, true, v1, "Claude")
	app.openAgentReview()

	// Intercept the 2nd OpenData call (reviewDocForFile -> editor.OpenWith) right
	// after the 1st OpenData call (verifyDiskSnapshotForReject) succeeds.
	storeHook := &writeOnNthOpenFileStore{
		FileStore:  app.ws.FileStore(),
		t:          t,
		targetPath: path,
		triggerOn:  2,
		writeBody:  v1WithUser,
	}
	app.ws = &customFileStoreBackend{Backend: app.ws, store: storeHook}

	app.reviewRejectCurrentHunk()

	if storeHook.calls < 2 {
		t.Fatalf("expected at least 2 OpenData calls (verify + open), got %d", storeHook.calls)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != v1WithUser {
		t.Fatalf("hunk_race.go concurrent write between verify and open was overwritten: got %q, want %q", string(got), v1WithUser)
	}
	rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(path))
	if rf == nil || rf.CurrText != v1WithUser {
		t.Fatalf("expected hunk_race.go review entry refreshed to %q, got %+v", v1WithUser, rf)
	}
}

func TestReviewFix21_RejectDeletedFileRefusesIfRecreatedAsEmptyFile(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")

	delPath := filepath.Join(root, "deleted.go")
	base := "package demo\nvar old = 1\n"
	if err := os.WriteFile(delPath, []byte(base), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "deleted.go")
	runGit("commit", "-m", "initial")

	// Delete tracked file on disk.
	if err := os.Remove(delPath); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.openWorkspaceChangesReview()
	deadline := time.Now().Add(5 * time.Second)
	for !app.reviewingAgent() && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	canon := app.canonicalReviewPath(delPath)
	rf := app.agentReview.Session.FileByPath(canon)
	if rf == nil || !rf.BaseExists || rf.CurrExists {
		t.Fatalf("expected deleted tracked file in review (BaseExists=true CurrExists=false), got %+v", rf)
	}

	// Open Reject File confirmation modal while file is deleted.
	app.reviewRejectCurrentFile()
	if app.modal == nil {
		t.Fatal("expected Reject File confirmation modal")
	}
	var rejectAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Reject file" {
			rejectAction = it.Action
			break
		}
	}
	if rejectAction == nil {
		t.Fatal("expected Reject file modal action")
	}

	// User recreates an empty 0-byte file at the same path before confirming Reject File.
	if err := os.WriteFile(delPath, nil, 0644); err != nil {
		t.Fatal(err)
	}
	app.modal = nil
	rejectAction()

	// The newly created 0-byte file MUST NOT be overwritten with historical base content!
	got, err := os.ReadFile(delPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("recreated empty file was overwritten on Reject File: got %q (%d bytes), want empty", string(got), len(got))
	}
	rf = app.agentReview.Session.FileByPath(canon)
	if rf == nil || !rf.CurrExists || rf.CurrText != "" {
		t.Fatalf("expected review entry refreshed to CurrExists=true CurrText=\"\", got %+v", rf)
	}
}

func TestReviewFix22_BOMFileRejectHunkNoFalseConflictAndNoDoubleBOM(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "bom.go")
	bom := []byte{0xef, 0xbb, 0xbf}
	baseText := "package demo\nvar x = 1\n"
	modText := "package demo\nvar x = 2\n"
	extText := "package demo\nvar x = 3\n"
	if err := os.WriteFile(path, append(append([]byte(nil), bom...), []byte(baseText)...), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	if err := app.open(path); err != nil {
		t.Fatal(err)
	}
	doc := app.view().Doc
	if !doc.BOM || doc.Buffer.String() != baseText {
		t.Fatalf("expected opened doc with BOM=true and BOM-free buffer, got BOM=%v buf=%q", doc.BOM, doc.Buffer.String())
	}

	// Agent updates bom.go preserving its UTF-8 BOM on disk.
	if err := os.WriteFile(path, append(append([]byte(nil), bom...), []byte(modText)...), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(path, baseText, true, modText, "Claude")
	app.openAgentReview()
	if got := len(app.agentReview.HunkAnchors); got != 1 {
		t.Fatalf("expected 1 hunk in review for bom.go, got %d", got)
	}

	// Part 1: Disk has NOT changed. Reject Hunk MUST succeed (no false conflict) and preserve a single BOM!
	app.reviewRejectCurrentHunk()
	if !doc.BOM {
		t.Fatal("expected doc.BOM preserved after Reject Hunk")
	}
	if strings.HasPrefix(doc.Buffer.String(), "\ufeff") {
		t.Fatalf("UTF-8 BOM leaked into doc.Buffer: %q", doc.Buffer.String())
	}
	if doc.Buffer.String() != baseText {
		t.Fatalf("expected Reject Hunk to revert BOM file to %q (no false conflict), got %q", baseText, doc.Buffer.String())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantReverted := append(append([]byte(nil), bom...), []byte(baseText)...)
	if !bytes.Equal(raw, wantReverted) {
		t.Fatalf("expected single BOM on disk after Reject Hunk, got %x (want %x)", raw, wantReverted)
	}

	// Part 2: Disk genuinely changes externally (single BOM + extText). Reject Hunk refreshes doc cleanly
	// WITHOUT leaking BOM into doc.Buffer, so a subsequent normal Save writes a single BOM (never double BOM).
	if err := os.WriteFile(path, append(append([]byte(nil), bom...), []byte(modText)...), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(path, baseText, true, modText, "Claude")
	app.openAgentReview()
	if err := os.WriteFile(path, append(append([]byte(nil), bom...), []byte(extText)...), 0644); err != nil {
		t.Fatal(err)
	}
	app.reviewRejectCurrentHunk()

	if !doc.BOM {
		t.Fatal("expected doc.BOM=true after refresh from BOM file")
	}
	if strings.HasPrefix(doc.Buffer.String(), "\ufeff") || doc.Buffer.String() != extText {
		t.Fatalf("expected BOM-free refreshed buffer %q, got %q", extText, doc.Buffer.String())
	}
	if err := doc.Save(false); err != nil {
		t.Fatalf("normal doc.Save failed after BOM refresh: %v", err)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantSaved := append(append([]byte(nil), bom...), []byte(extText)...)
	if !bytes.Equal(raw, wantSaved) {
		t.Fatalf("double BOM or corrupted bytes on Save after refresh: got %x, want %x", raw, wantSaved)
	}
}

func TestReviewFix23_ACPWriteTextFileWithBOMOnOpenBOMDocNeverWritesDoubleBOM(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "bom_acp.go")
	bom := []byte{0xef, 0xbb, 0xbf}
	v1 := "package demo\nvar a = 1\n"
	v2 := "package demo\nvar a = 2\n"
	v3 := "package demo\nvar a = 3\n"
	if err := os.WriteFile(path, append(append([]byte(nil), bom...), []byte(v1)...), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	if err := app.open(path); err != nil {
		t.Fatal(err)
	}
	doc := app.view().Doc
	if !doc.BOM || doc.Buffer.String() != v1 {
		t.Fatalf("expected opened BOM doc, got BOM=%v buf=%q", doc.BOM, doc.Buffer.String())
	}

	bridge := &acpHostBridge{
		app:       app,
		root:      app.root,
		agentName: "Claude",
		agentCfg:  config.DefaultAgents()["claude"],
	}
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- bridge.WriteTextFile(context.Background(), acp.WriteTextFileParams{
			Path:    path,
			Content: "\ufeff" + v2,
		})
	}()

	// Pump app.updates so WriteTextFile's UI sync callback executes.
	var writeErr error
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case writeErr = <-writeDone:
			goto writeFinished
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for WriteTextFile")
			}
		}
	}
writeFinished:
	if writeErr != nil {
		t.Fatalf("WriteTextFile failed: %v", writeErr)
	}
	if !doc.BOM {
		t.Fatal("expected doc.BOM=true after BOM ACP write")
	}
	if doc.Dirty() {
		t.Fatal("expected clean doc after synced ACP write")
	}
	if strings.HasPrefix(doc.Buffer.String(), "\ufeff") || doc.Buffer.String() != v2 {
		t.Fatalf("expected BOM-free doc buffer %q after WriteTextFile, got %q", v2, doc.Buffer.String())
	}
	rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(path))
	if rf == nil || strings.HasPrefix(rf.CurrText, "\ufeff") || rf.CurrText != v2 {
		t.Fatalf("expected BOM-free review CurrText %q, got %+v", v2, rf)
	}

	// Subsequent normal user edit + Save MUST write exactly ONE BOM (never double BOM).
	app.applyEditsToDoc(doc, []text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v3}})
	if err := doc.Save(false); err != nil {
		t.Fatalf("normal doc.Save after BOM WriteTextFile failed: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]byte(nil), bom...), []byte(v3)...)
	if !bytes.Equal(raw, want) {
		t.Fatalf("double BOM or wrong bytes after normal Save: got %x, want %x", raw, want)
	}
}

func TestReviewFix24_LoadDiskSyncsDocumentHashSoNextSaveHasNoConflict(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "conflict_load.go")
	v0 := "package demo\nvar x = 1\n"
	userBuf := "package demo\nvar x = 1\n// user unsaved edit\n"
	bom := []byte{0xef, 0xbb, 0xbf}
	agentRaw := append(append([]byte(nil), bom...), []byte("package demo\r\nvar x = 2\r\n")...)
	agentDecoded := "package demo\nvar x = 2\n"
	if err := os.WriteFile(path, []byte(v0), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	if err := app.open(path); err != nil {
		t.Fatal(err)
	}
	doc := app.view().Doc
	app.applyEditsToDoc(doc, []text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: userBuf}})
	if !doc.Dirty() {
		t.Fatal("expected dirty user document")
	}

	// ACP writes BOM+CRLF content to disk while doc has unsaved user edits -> triggers conflict.
	if err := os.WriteFile(path, agentRaw, 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(path, v0, true, agentDecoded, "Claude")
	canon := app.canonicalReviewPath(path)
	rf := app.agentReview.Session.FileByPath(canon)
	if rf == nil || !rf.ExternalConflict {
		t.Fatalf("expected ExternalConflict=true for dirty doc, got %+v", rf)
	}

	// User resolves conflict by selecting Load Disk ([l]).
	app.openAgentReview()
	app.reviewResolveConflict(true)

	if rf.ExternalConflict {
		t.Fatal("expected ExternalConflict cleared after Load Disk")
	}
	if rf.BaseText != userBuf {
		t.Fatalf("expected user's previous unsaved buffer preserved as diff base %q, got %q", userBuf, rf.BaseText)
	}
	if doc.Dirty() || doc.Buffer.String() != agentDecoded {
		t.Fatalf("expected clean doc synced to disk text %q, dirty=%v buf=%q", agentDecoded, doc.Dirty(), doc.Buffer.String())
	}
	if !doc.BOM || !doc.CRLF {
		t.Fatalf("expected Load Disk to sync BOM=true CRLF=true metadata, got BOM=%v CRLF=%v", doc.BOM, doc.CRLF)
	}

	// Immediate normal Save AND post-edit normal Save MUST succeed without ErrConflict!
	if err := doc.Save(false); err != nil {
		t.Fatalf("normal Save right after Load Disk failed with spurious conflict: %v", err)
	}
	nextBuf := agentDecoded + "// follow-up edit\n"
	app.applyEditsToDoc(doc, []text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: nextBuf}})
	if err := doc.Save(false); err != nil {
		t.Fatalf("normal Save after editing post-Load-Disk doc failed: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantRaw := append(append([]byte(nil), bom...), []byte("package demo\r\nvar x = 2\r\n// follow-up edit\r\n")...)
	if !bytes.Equal(raw, wantRaw) {
		t.Fatalf("expected single BOM + CRLF preserved on Save, got %x (want %x)", raw, wantRaw)
	}
}

func TestReviewFix25_RejectUnopenedNewFileDetectsBOMOrCRLFRewriteBeforeDelete(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "new_lf.go")
	lfText := "package demo\nline1\nline2\n"
	bomCRLF := append([]byte{0xef, 0xbb, 0xbf}, []byte("package demo\r\nline1\r\nline2\r\n")...)
	if err := os.WriteFile(path, []byte(lfText), 0644); err != nil {
		t.Fatal(err)
	}

	// File is NOT open in editor tabs.
	app, _ := testAppAt(t, root, "")
	app.onACPFileWritten(path, "", false, lfText, "Claude")
	app.openAgentReview()

	// Open Reject File confirmation modal while disk holds the original LF bytes.
	app.reviewRejectCurrentFile()
	if app.modal == nil {
		t.Fatal("expected Reject File confirmation modal")
	}
	var rejectAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Reject file" {
			rejectAction = it.Action
			break
		}
	}
	if rejectAction == nil {
		t.Fatal("expected Reject file modal action")
	}

	// Rewrite disk file from LF to UTF-8 BOM + CRLF while confirmation modal is open.
	if err := os.WriteFile(path, bomCRLF, 0644); err != nil {
		t.Fatal(err)
	}
	app.modal = nil
	rejectAction()

	// File MUST NOT be deleted because raw disk bytes changed to BOM+CRLF!
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("unopened agent-created file rewritten to BOM+CRLF was deleted: %v", err)
	}
	if !bytes.Equal(raw, bomCRLF) {
		t.Fatalf("expected BOM+CRLF file preserved verbatim, got %x", raw)
	}
	if rf := app.agentReview.Session.FileByPath(app.canonicalReviewPath(path)); rf == nil {
		t.Fatal("expected review entry retained after BOM+CRLF conflict")
	}

	// Re-opening Reject File modal now captures the updated BOM+CRLF hash and deletes cleanly.
	app.reviewRejectCurrentFile()
	rejectAction = nil
	for _, it := range app.modal.Items {
		if it.Label == "Reject file" {
			rejectAction = it.Action
			break
		}
	}
	app.modal = nil
	rejectAction()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected file deleted after re-confirming updated BOM+CRLF snapshot, err=%v", err)
	}
}

func TestReviewFix26_NonGitExistingFileNotDeletedByReject(t *testing.T) {
	// Non-Git directory containing a pre-existing file notes.txt.
	root := t.TempDir()
	notesPath := filepath.Join(root, "notes.txt")
	orig := "original line\n"
	mod := "original line\nagent appended line\n"
	if err := os.WriteFile(notesPath, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.ensureAgentReview().ActiveTerminalAgent = "Codex"

	// External agent modifies unopened pre-existing notes.txt without a pre-captured baseline.
	if err := os.WriteFile(notesPath, []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}
	app.onExternalWatchEvents([]workspace.WatchEvent{{Path: notesPath, Op: workspace.WatchWrite}})

	notesCanon := app.canonicalReviewPath(notesPath)
	deadline := time.Now().Add(5 * time.Second)
	for app.agentReview.Session.FileByPath(notesCanon) == nil && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	rf := app.agentReview.Session.FileByPath(notesCanon)
	if rf == nil {
		t.Fatal("expected notes.txt ingested into review session")
	}
	if !rf.BaseExists || !rf.BaseUnavailable {
		t.Fatalf("expected non-Git file with unknown baseline to set BaseExists=true BaseUnavailable=true, got BaseExists=%v BaseUnavailable=%v", rf.BaseExists, rf.BaseUnavailable)
	}
	if _, _, cached := app.agentReview.Baselines.Get(notesCanon); cached {
		t.Fatal("must not cache false-untracked baseline for non-Git file with unknown baseline")
	}
	if err := app.doRejectReviewFile(rf); err == nil {
		t.Fatal("expected doRejectReviewFile to refuse when baseline is unknown in non-Git workspace")
	}
	got, err := os.ReadFile(notesPath)
	if err != nil {
		t.Fatalf("pre-existing non-Git file notes.txt was deleted on Reject File: %v", err)
	}
	if string(got) != mod {
		t.Fatalf("notes.txt content changed unexpectedly: %q", string(got))
	}

	// Contrast: a file genuinely created via ACP WriteTextFile in the same non-Git dir
	// still preserves its known ("", false) baseline even if a watcher event follows.
	acpNewPath := filepath.Join(root, "acp_created.txt")
	if err := os.WriteFile(acpNewPath, []byte("brand new\n"), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(acpNewPath, "", false, "brand new\n", "Claude")
	app.onExternalWatchEvents([]workspace.WatchEvent{{Path: acpNewPath, Op: workspace.WatchWrite}})
	// Drain watcher callback.
	drainDeadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(drainDeadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(20 * time.Millisecond):
		}
	}
	rfNew := app.agentReview.Session.FileByPath(app.canonicalReviewPath(acpNewPath))
	if rfNew == nil || rfNew.BaseExists || rfNew.BaseUnavailable {
		t.Fatalf("expected ACP-created file to retain BaseExists=false BaseUnavailable=false, got %+v", rfNew)
	}
}

func TestReviewFix27_ACPToolDiffAfterWriteTextFilePreservesRawDiskHash(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "new_tool.go")
	lfText := "package demo\nfunc hi() {}\n"
	bomCRLF := append([]byte{0xef, 0xbb, 0xbf}, []byte("package demo\r\nfunc hi() {}\r\n")...)
	if err := os.WriteFile(path, []byte(lfText), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	// First fs/write_text_file records the raw LF disk hash, then tool_call diff arrives with same text.
	app.onACPFileWritten(path, "", false, lfText, "Claude")
	app.onACPToolDiff(path, "", false, lfText, "Claude")

	app.openAgentReview()
	app.reviewRejectCurrentFile()
	if app.modal == nil {
		t.Fatal("expected Reject File confirmation modal")
	}
	var rejectAction func()
	for _, it := range app.modal.Items {
		if it.Label == "Reject file" {
			rejectAction = it.Action
			break
		}
	}
	if rejectAction == nil {
		t.Fatal("expected Reject file modal action")
	}

	// Rewrite disk file to UTF-8 BOM + CRLF before confirming Reject File.
	if err := os.WriteFile(path, bomCRLF, 0644); err != nil {
		t.Fatal(err)
	}
	app.modal = nil
	rejectAction()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("new_tool.go was deleted after tool_call diff dropped raw disk hash: %v", err)
	}
	if !bytes.Equal(raw, bomCRLF) {
		t.Fatalf("expected BOM+CRLF file preserved, got %x", raw)
	}

	// Also verify a direct-disk tool_call diff with updated text captures the matching disk raw hash.
	v2LF := "package demo\nfunc hi() { println(1) }\n"
	v2BOMCRLF := append([]byte{0xef, 0xbb, 0xbf}, []byte("package demo\r\nfunc hi() { println(1) }\r\n")...)
	if err := os.WriteFile(path, []byte(v2LF), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPToolDiff(path, "", false, v2LF, "Claude")
	app.reviewRejectCurrentFile()
	rejectAction = nil
	for _, it := range app.modal.Items {
		if it.Label == "Reject file" {
			rejectAction = it.Action
			break
		}
	}
	if err := os.WriteFile(path, v2BOMCRLF, 0644); err != nil {
		t.Fatal(err)
	}
	app.modal = nil
	rejectAction()
	if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, v2BOMCRLF) {
		t.Fatalf("expected v2 BOM+CRLF file preserved after direct tool_call diff, err=%v raw=%x", err, raw)
	}
}

type mappedRemoteFileStore struct {
	local   editor.FileStore
	pathMap map[string]string
}

func (s *mappedRemoteFileStore) mapPath(p string) string {
	if mapped, ok := s.pathMap[p]; ok {
		return mapped
	}
	return p
}

func (s *mappedRemoteFileStore) OpenData(path string) (string, []byte, bool, editor.DiskState, error) {
	_, data, exists, st, err := s.local.OpenData(s.mapPath(path))
	return path, data, exists, st, err
}

func (s *mappedRemoteFileStore) InspectDisk(path string, previous editor.DiskState, full bool) (editor.DiskState, error) {
	return s.local.InspectDisk(s.mapPath(path), previous, full)
}

func (s *mappedRemoteFileStore) SaveData(path string, content []byte, expectedHash [32]byte, existed bool, force bool) (editor.DiskState, error) {
	return s.local.SaveData(s.mapPath(path), content, expectedHash, existed, force)
}

type fakeRemoteNonGitBackend struct {
	workspace.Backend
	store   *mappedRemoteFileStore
	pathMap map[string]string
}

func (b *fakeRemoteNonGitBackend) Target() workspace.Target {
	return workspace.Target{IsRemote: true, Host: "devbox", OS: "linux"}
}

func (b *fakeRemoteNonGitBackend) FileStore() editor.FileStore { return b.store }

func (b *fakeRemoteNonGitBackend) Stat(ctx context.Context, path string) (workspace.FileInfo, error) {
	if mapped, ok := b.pathMap[path]; ok {
		return b.Backend.Stat(ctx, mapped)
	}
	return workspace.FileInfo{}, os.ErrNotExist
}

func (b *fakeRemoteNonGitBackend) GitReadStatus(context.Context, string) (gitservice.Status, error) {
	return gitservice.Status{}, errors.New("not a git repository")
}

func TestReviewFix28_RemoteNonGitWatcherIngestsUnopenedFileWithBaseUnavailable(t *testing.T) {
	backingDir := t.TempDir()
	backingFile := filepath.Join(backingDir, "agent_new.go")
	body := "package demo\nfunc remoteCreated() {}\n"
	if err := os.WriteFile(backingFile, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}

	remoteRoot := "/remote-virtual-non-git/proj"
	remoteFile := remoteRoot + "/agent_new.go"

	app, _ := testAppAt(t, backingDir, "")
	pathMap := map[string]string{remoteFile: backingFile}
	app.ws = &fakeRemoteNonGitBackend{
		Backend: app.ws,
		store:   &mappedRemoteFileStore{local: app.ws.FileStore(), pathMap: pathMap},
		pathMap: pathMap,
	}
	app.root = remoteRoot
	app.git = gitservice.Status{}
	app.ensureACP().state = acp.StatePrompting
	app.acp.agentName = "Claude"

	// Remote watcher delivers an event for an unopened file in a non-Git remote workspace.
	app.onExternalWatchEvents([]workspace.WatchEvent{{Path: remoteFile, Op: workspace.WatchCreate}})

	deadline := time.Now().Add(5 * time.Second)
	for app.agentReview.Session.FileByPath(remoteFile) == nil && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}

	rf := app.agentReview.Session.FileByPath(remoteFile)
	if rf == nil {
		t.Fatal("expected unopened file in Remote-SSH non-Git workspace to appear in Agent Review")
	}
	if rf.CurrText != body || rf.RelPath != "agent_new.go" {
		t.Fatalf("unexpected remote review entry: rel=%q curr=%q", rf.RelPath, rf.CurrText)
	}
	if !rf.BaseExists || !rf.BaseUnavailable {
		t.Fatalf("expected unknown baseline in remote non-Git workspace to set BaseExists=true BaseUnavailable=true, got BaseExists=%v BaseUnavailable=%v", rf.BaseExists, rf.BaseUnavailable)
	}
	if err := app.doRejectReviewFile(rf); err == nil {
		t.Fatal("expected doRejectReviewFile to refuse destructive reject when remote baseline is unknown")
	}
	if _, err := os.Stat(backingFile); err != nil {
		t.Fatalf("remote backing file must not be deleted: %v", err)
	}
}

func TestReviewFix29_GitUntrackedExistingDraftNotDeletedByReject(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("init\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")

	// Pre-existing untracked user drafts in the Git repo.
	draft1 := filepath.Join(root, "user_draft.txt")
	draft2 := filepath.Join(root, "user_draft_sweep.txt")
	draft3 := filepath.Join(root, "user_draft_snap.txt")
	if err := os.WriteFile(draft1, []byte("important draft line 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(draft2, []byte("sweep draft line 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(draft3, []byte("snap draft v1\n"), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.ensureAgentReview().ActiveTerminalAgent = "Codex"

	// Sub-case A: External terminal agent appends to pre-existing untracked draft1; watcher fires WatchWrite.
	mod1 := "important draft line 1\nagent appended line\n"
	if err := os.WriteFile(draft1, []byte(mod1), 0644); err != nil {
		t.Fatal(err)
	}
	app.onExternalWatchEvents([]workspace.WatchEvent{{Path: draft1, Op: workspace.WatchWrite}})

	draft1Canon := app.canonicalReviewPath(draft1)
	deadline := time.Now().Add(5 * time.Second)
	for app.agentReview.Session.FileByPath(draft1Canon) == nil && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	rf1 := app.agentReview.Session.FileByPath(draft1Canon)
	if rf1 == nil {
		t.Fatal("expected untracked draft1 ingested via watcher")
	}
	if !rf1.BaseExists || !rf1.BaseUnavailable {
		t.Fatalf("expected untracked draft1 BaseExists=true BaseUnavailable=true, got BaseExists=%v BaseUnavailable=%v", rf1.BaseExists, rf1.BaseUnavailable)
	}
	if _, _, cached := app.agentReview.Baselines.Get(draft1Canon); cached {
		t.Fatal("must not cache false-new baseline for untracked draft without pre-edit snapshot")
	}
	if err := app.doRejectReviewFile(rf1); err == nil {
		t.Fatal("expected doRejectReviewFile to refuse deleting untracked draft1")
	}
	if got, err := os.ReadFile(draft1); err != nil || string(got) != mod1 {
		t.Fatalf("untracked user draft1 was deleted or altered: err=%v got=%q", err, string(got))
	}

	// Sub-case B: Agent-turn Git sweep (syncGitAgentChangesAsync) also refuses deleting untracked draft2.
	mod2 := "sweep draft line 1\nagent sweep line\n"
	if err := os.WriteFile(draft2, []byte(mod2), 0644); err != nil {
		t.Fatal(err)
	}
	// Sub-case D setup: draft3 has an explicit pre-captured baseline before edit.
	draft3Canon := app.canonicalReviewPath(draft3)
	app.agentReview.Baselines.Capture(draft3Canon, "snap draft v1\n", true)
	mod3 := "snap draft v1\nagent edit\n"
	if err := os.WriteFile(draft3, []byte(mod3), 0644); err != nil {
		t.Fatal(err)
	}
	// Sub-case C setup: ACP WriteTextFile creates a confirmed brand-new untracked file.
	acpNew := filepath.Join(root, "acp_brand_new.go")
	acpNewBody := "package demo\nfunc createdByACP() {}\n"
	if err := os.WriteFile(acpNew, []byte(acpNewBody), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWritten(acpNew, "", false, acpNewBody, "Claude")

	// Trigger watcher on acpNew and full Git sweep across all untracked files.
	app.onExternalWatchEvents([]workspace.WatchEvent{{Path: acpNew, Op: workspace.WatchWrite}})
	app.syncGitAgentChangesAsync(review.SourceTerminalAgent, "Codex", false)

	draft2Canon := app.canonicalReviewPath(draft2)
	acpNewCanon := app.canonicalReviewPath(acpNew)
	sweepDeadline := time.Now().Add(5 * time.Second)
	for (app.agentReview.Session.FileByPath(draft2Canon) == nil || app.agentReview.Session.FileByPath(draft3Canon) == nil) && time.Now().Before(sweepDeadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	// Drain any remaining posted callbacks.
	drainEnd := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(drainEnd) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}

	rf2 := app.agentReview.Session.FileByPath(draft2Canon)
	if rf2 == nil {
		t.Fatal("expected untracked draft2 ingested via syncGitAgentChangesAsync")
	}
	if !rf2.BaseExists || !rf2.BaseUnavailable {
		t.Fatalf("expected Git sweep untracked draft2 BaseExists=true BaseUnavailable=true, got BaseExists=%v BaseUnavailable=%v", rf2.BaseExists, rf2.BaseUnavailable)
	}
	if err := app.doRejectReviewFile(rf2); err == nil {
		t.Fatal("expected doRejectReviewFile to refuse deleting Git-sweep untracked draft2")
	}
	if got, err := os.ReadFile(draft2); err != nil || string(got) != mod2 {
		t.Fatalf("untracked user draft2 was deleted or altered: err=%v got=%q", err, string(got))
	}

	// Confirmed ACP-created untracked file MUST remain BaseExists=false, BaseUnavailable=false and deletable on Reject.
	rfNew := app.agentReview.Session.FileByPath(acpNewCanon)
	if rfNew == nil || rfNew.BaseExists || rfNew.BaseUnavailable {
		t.Fatalf("expected ACP-created untracked file to keep BaseExists=false BaseUnavailable=false after watcher+Git sweep, got %+v", rfNew)
	}
	if err := app.doRejectReviewFile(rfNew); err != nil {
		t.Fatalf("expected confirmed ACP-created file to be deletable on Reject: %v", err)
	}
	if _, err := os.Stat(acpNew); !os.IsNotExist(err) {
		t.Fatalf("expected confirmed ACP-created file deleted after Reject, err=%v", err)
	}

	// Pre-snapshotted untracked draft3 MUST revert to its captured baseline ("snap draft v1\n") without deleting it.
	rf3 := app.agentReview.Session.FileByPath(draft3Canon)
	if rf3 == nil || !rf3.BaseExists || rf3.BaseUnavailable || rf3.BaseText != "snap draft v1\n" {
		t.Fatalf("expected pre-snapshotted draft3 to use captured baseline, got %+v", rf3)
	}
	if err := app.doRejectReviewFile(rf3); err != nil {
		t.Fatalf("expected pre-snapshotted draft3 reject to revert cleanly: %v", err)
	}
	if got, err := os.ReadFile(draft3); err != nil || string(got) != "snap draft v1\n" {
		t.Fatalf("expected draft3 reverted to v1, err=%v got=%q", err, string(got))
	}
}

type gatedRemoteFileStore struct {
	*mappedRemoteFileStore
	mu       sync.Mutex
	gatePath string
	onRead   func(callNum int, path string)
	calls    map[string]int
}

func (s *gatedRemoteFileStore) OpenData(path string) (string, []byte, bool, editor.DiskState, error) {
	resolved, data, exists, st, err := s.mappedRemoteFileStore.OpenData(path)
	s.mu.Lock()
	if s.calls == nil {
		s.calls = make(map[string]int)
	}
	s.calls[path]++
	n := s.calls[path]
	cb := s.onRead
	gate := s.gatePath
	s.mu.Unlock()
	if cb != nil && (gate == "" || path == gate) {
		cb(n, path)
	}
	return resolved, data, exists, st, err
}

type fakeRemoteGatedBackend struct {
	*fakeRemoteNonGitBackend
	gated editor.FileStore
}

func (b *fakeRemoteGatedBackend) FileStore() editor.FileStore { return b.gated }

func TestReviewFix30_OutOfOrderRemoteWatchBatchesNeverOverwriteNewerSnapshot(t *testing.T) {
	backingDir := t.TempDir()
	backingApp := filepath.Join(backingDir, "app.go")
	backingOther := filepath.Join(backingDir, "other.go")
	v1 := "package demo\nfunc version() int { return 1 }\n"
	v2 := "package demo\nfunc version() int { return 2 }\n"
	v3 := "package demo\nfunc version() int { return 3 }\n"
	otherBody := "package demo\nfunc other() {}\n"
	if err := os.WriteFile(backingApp, []byte(v1), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backingOther, []byte(otherBody), 0644); err != nil {
		t.Fatal(err)
	}

	remoteRoot := "/remote-order/proj"
	remoteApp := remoteRoot + "/app.go"
	remoteOther := remoteRoot + "/other.go"
	pathMap := map[string]string{
		remoteApp:   backingApp,
		remoteOther: backingOther,
	}

	firstReadDone := make(chan struct{})
	releaseFirst := make(chan struct{})
	thirdReadDone := make(chan struct{})
	releaseThird := make(chan struct{})

	app, _ := testAppAt(t, backingDir, "")
	baseStore := &mappedRemoteFileStore{local: app.ws.FileStore(), pathMap: pathMap}
	gatedStore := &gatedRemoteFileStore{
		mappedRemoteFileStore: baseStore,
		gatePath:              remoteApp,
		onRead: func(callNum int, _ string) {
			switch callNum {
			case 1:
				close(firstReadDone)
				<-releaseFirst
			case 3:
				close(thirdReadDone)
				<-releaseThird
			}
		},
	}
	baseRemote := &fakeRemoteNonGitBackend{
		Backend: app.ws,
		store:   baseStore,
		pathMap: pathMap,
	}
	app.ws = &fakeRemoteGatedBackend{
		fakeRemoteNonGitBackend: baseRemote,
		gated:                   gatedStore,
	}
	app.root = remoteRoot
	app.git = gitservice.Status{}
	app.ensureACP().state = acp.StatePrompting
	app.acp.agentName = "Claude"

	// Batch 1 reads old v1 for app.go (plus independent other.go) and stalls before returning.
	app.onExternalWatchEvents([]workspace.WatchEvent{
		{Path: remoteApp, Op: workspace.WatchWrite},
		{Path: remoteOther, Op: workspace.WatchWrite},
	})
	select {
	case <-firstReadDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for batch 1 to read v1")
	}

	// Disk advances to v2 and Batch 2 arrives and completes first.
	if err := os.WriteFile(backingApp, []byte(v2), 0644); err != nil {
		t.Fatal(err)
	}
	app.onExternalWatchEvents([]workspace.WatchEvent{
		{Path: remoteApp, Op: workspace.WatchWrite},
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rf := app.agentReview.Session.FileByPath(remoteApp); rf != nil && rf.CurrText == v2 {
			break
		}
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	if rf := app.agentReview.Session.FileByPath(remoteApp); rf == nil || rf.CurrText != v2 {
		t.Fatalf("expected batch 2 to display v2 first, got %+v", rf)
	}

	// Release stalled Batch 1; wait until its independent other.go entry lands in review
	// (proving Batch 1's UI callback actually executed).
	close(releaseFirst)
	batch1Deadline := time.Now().Add(5 * time.Second)
	for app.agentReview.Session.FileByPath(remoteOther) == nil && time.Now().Before(batch1Deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	if rfOther := app.agentReview.Session.FileByPath(remoteOther); rfOther == nil || rfOther.CurrText != otherBody {
		t.Fatalf("expected unrelated other.go from batch 1 still applied, got %+v", rfOther)
	}
	rfApp := app.agentReview.Session.FileByPath(remoteApp)
	if rfApp == nil || rfApp.CurrText != v2 {
		t.Fatalf("stale batch 1 overwrote newer v2 snapshot on app.go: got %q, want %q", rfApp.CurrText, v2)
	}
	if snap, ok := app.agentReview.SnapshotHashes[canonicalReviewKey(remoteApp)]; !ok || snap.hash != sha256.Sum256([]byte(v2)) {
		t.Fatalf("expected SnapshotHashes for app.go to remain at v2, got ok=%v", ok)
	}

	// Sub-case B: Stalled watcher Batch 3 reading v2 must also not overwrite a newer synchronous ACP write v3.
	app.onExternalWatchEvents([]workspace.WatchEvent{
		{Path: remoteApp, Op: workspace.WatchWrite},
	})
	select {
	case <-thirdReadDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for batch 3 to read v2")
	}
	if err := os.WriteFile(backingApp, []byte(v3), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPFileWrittenWithState(remoteApp, v2, true, true, v3, false, false, "Claude", editor.DiskState{Hash: sha256.Sum256([]byte(v3))})
	close(releaseThird)
	drainDeadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(drainDeadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	rfApp = app.agentReview.Session.FileByPath(remoteApp)
	if rfApp == nil || rfApp.CurrText != v3 {
		t.Fatalf("stale batch 3 overwrote newer ACP write v3: got %q, want %q", rfApp.CurrText, v3)
	}
}

func TestReviewFix31_ConcurrentACPWriteTextFileHasNoReviewDataRace(t *testing.T) {
	root := t.TempDir()
	app, _ := testAppAt(t, root, "")
	// Deliberately start with app.agentReview == nil so concurrent WriteTextFile
	// goroutines also verify zero lazy-init races on App.
	if app.agentReview != nil {
		t.Fatalf("expected fresh testAppAt to start with nil agentReview")
	}

	bridge := &acpHostBridge{
		app:       app,
		seq:       1,
		root:      root,
		agentName: "Mock",
	}

	// Run a single simulated UI event loop draining app.updates while concurrent
	// ACP WriteTextFile handlers execute in parallel goroutines.
	stopLoop := make(chan struct{})
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		for {
			select {
			case fn := <-app.updates:
				fn()
			case <-stopLoop:
				for {
					select {
					case fn := <-app.updates:
						fn()
					default:
						return
					}
				}
			}
		}
	}()

	const nFiles = 8
	var wg sync.WaitGroup
	errs := make(chan error, nFiles)
	paths := make([]string, nFiles)
	contents := make([]string, nFiles)
	for i := 0; i < nFiles; i++ {
		paths[i] = filepath.Join(root, "concurrent_"+string(rune('a'+i))+".txt")
		contents[i] = "file " + string(rune('a'+i)) + " line 1\n"
	}

	start := make(chan struct{})
	for i := 0; i < nFiles; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			err := bridge.WriteTextFile(context.Background(), acp.WriteTextFileParams{
				Path:    paths[idx],
				Content: contents[idx],
			})
			if err != nil {
				errs <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	close(stopLoop)
	<-loopDone

	for err := range errs {
		t.Fatalf("concurrent WriteTextFile failed: %v", err)
	}
	if app.agentReview == nil || app.agentReview.Session == nil {
		t.Fatal("expected agentReview session populated after concurrent ACP writes")
	}
	for i := 0; i < nFiles; i++ {
		gotBytes, err := os.ReadFile(paths[i])
		if err != nil {
			t.Fatalf("read %s: %v", paths[i], err)
		}
		if string(gotBytes) != contents[i] {
			t.Fatalf("disk mismatch for %s: got %q, want %q", paths[i], string(gotBytes), contents[i])
		}
		canon := app.canonicalReviewPath(paths[i])
		rf := app.agentReview.Session.FileByPath(canon)
		if rf == nil {
			t.Fatalf("expected %s in review session", paths[i])
		}
		if rf.BaseExists || rf.BaseUnavailable || rf.CurrText != contents[i] {
			t.Fatalf("unexpected review entry for %s: %+v", paths[i], rf)
		}
		if !app.selfWriteTracker().IsSelfWrite(canon, sha256.Sum256(gotBytes)) {
			t.Fatalf("expected self-write fingerprint recorded for %s", canon)
		}
	}
}

func TestReviewFix32_ACPToolDiffRecoversWatcherBaseUnavailableAndProtectsValidBase(t *testing.T) {
	// Non-Git workspace with pre-existing notes.txt.
	root := t.TempDir()
	notesPath := filepath.Join(root, "notes.txt")
	orig := "line 1\n"
	mod := "line 1\nline 2\n"
	if err := os.WriteFile(notesPath, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}

	app, _ := testAppAt(t, root, "")
	app.ensureACP().state = acp.StatePrompting
	app.acp.agentName = "Claude"

	// Sub-case A: Agent edits notes.txt on disk and watcher arrives BEFORE tool_call diff.
	if err := os.WriteFile(notesPath, []byte(mod), 0644); err != nil {
		t.Fatal(err)
	}
	app.onExternalWatchEvents([]workspace.WatchEvent{{Path: notesPath, Op: workspace.WatchWrite}})

	notesCanon := app.canonicalReviewPath(notesPath)
	deadline := time.Now().Add(5 * time.Second)
	for app.agentReview.Session.FileByPath(notesCanon) == nil && time.Now().Before(deadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	rf := app.agentReview.Session.FileByPath(notesCanon)
	if rf == nil || !rf.BaseUnavailable || len(rf.Hunks) != 0 {
		t.Fatalf("expected watcher to create BaseUnavailable entry first, got %+v", rf)
	}
	if err := app.doRejectReviewFile(rf); err == nil {
		t.Fatal("expected Reject refused while BaseUnavailable=true")
	}

	// Structured ACP tool_call diff arrives with exact oldText/newText -> must recover baseline & hunks!
	app.onACPToolDiff(notesPath, orig, true, mod, "Claude")
	rf = app.agentReview.Session.FileByPath(notesCanon)
	if rf == nil || rf.BaseUnavailable || !rf.BaseExists || rf.BaseText != orig || rf.CurrText != mod {
		t.Fatalf("expected onACPToolDiff to recover baseline from BaseUnavailable, got %+v", rf)
	}
	if len(rf.Hunks) != 1 || rf.Added != 1 {
		t.Fatalf("expected 1 hunk (+1 line) after baseline recovery, got hunks=%d added=%d", len(rf.Hunks), rf.Added)
	}
	if cached, cExists, ok := app.agentReview.Baselines.Get(notesCanon); !ok || !cExists || cached != orig {
		t.Fatalf("expected recovered baseline cached in Baselines, got ok=%v exists=%v text=%q", ok, cExists, cached)
	}
	if snap, ok := app.agentReview.SnapshotHashes[canonicalReviewKey(notesCanon)]; !ok || !snap.hasRawHash {
		t.Fatalf("expected watcher raw disk hash preserved across tool_call diff recovery, got ok=%v snap=%+v", ok, snap)
	}
	if err := app.doRejectReviewFile(rf); err != nil {
		t.Fatalf("expected Reject File to succeed after tool_call diff recovery: %v", err)
	}
	if got, err := os.ReadFile(notesPath); err != nil || string(got) != orig {
		t.Fatalf("expected notes.txt reverted to original content, err=%v got=%q", err, string(got))
	}

	// Sub-case B: Existing valid baseline is protected across follow-up tool_call diffs even if Baselines evicted it.
	keepPath := filepath.Join(root, "keep_base.txt")
	if err := os.WriteFile(keepPath, []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPToolDiff(keepPath, "v0\n", true, "v1\n", "Claude")
	keepCanon := app.canonicalReviewPath(keepPath)
	app.agentReview.Baselines.Delete(keepCanon) // simulate LRU eviction
	if err := os.WriteFile(keepPath, []byte("v2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	app.onACPToolDiff(keepPath, "v1\n", true, "v2\n", "Claude")
	rfKeep := app.agentReview.Session.FileByPath(keepCanon)
	if rfKeep == nil || rfKeep.BaseUnavailable || rfKeep.BaseText != "v0\n" || rfKeep.CurrText != "v2\n" {
		t.Fatalf("expected existing valid baseline v0 preserved across follow-up tool diff, got %+v", rfKeep)
	}

	// Sub-case C: Non-Git brand-new file seen by watcher first -> tool_call diff with oldExists=false lifts BaseUnavailable to [NEW].
	newPath := filepath.Join(root, "tool_new.txt")
	if err := os.WriteFile(newPath, []byte("brand new\n"), 0644); err != nil {
		t.Fatal(err)
	}
	app.onExternalWatchEvents([]workspace.WatchEvent{{Path: newPath, Op: workspace.WatchCreate}})
	newCanon := app.canonicalReviewPath(newPath)
	newDeadline := time.Now().Add(5 * time.Second)
	for app.agentReview.Session.FileByPath(newCanon) == nil && time.Now().Before(newDeadline) {
		select {
		case fn := <-app.updates:
			fn()
		case <-time.After(15 * time.Millisecond):
		}
	}
	if rfNew := app.agentReview.Session.FileByPath(newCanon); rfNew == nil || !rfNew.BaseUnavailable {
		t.Fatalf("expected watcher-first new file to start BaseUnavailable, got %+v", rfNew)
	}
	app.onACPToolDiff(newPath, "", false, "brand new\n", "Claude")
	rfNew := app.agentReview.Session.FileByPath(newCanon)
	if rfNew == nil || rfNew.BaseUnavailable || rfNew.BaseExists || len(rfNew.Hunks) != 1 {
		t.Fatalf("expected onACPToolDiff(oldExists=false) to recover [NEW] entry, got %+v", rfNew)
	}
	if err := app.doRejectReviewFile(rfNew); err != nil {
		t.Fatalf("expected Reject File to delete recovered new file: %v", err)
	}
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatalf("expected tool_new.txt deleted, err=%v", err)
	}

	// Sub-case D: Empty placeholder (oldText="", oldExists=true), HEAD baseline mode, and
	// Git-confirmed tracked file with oldExists=false must NOT lift BaseUnavailable.
	guardPath := filepath.Join(root, "guarded.txt")
	if err := os.WriteFile(guardPath, []byte("real content\n"), 0644); err != nil {
		t.Fatal(err)
	}
	guardCanon := app.canonicalReviewPath(guardPath)
	guardKey := canonicalReviewKey(guardCanon)
	rfGuard := app.agentReview.Session.UpsertFile(guardCanon, "guarded.txt", "", true, "real content\n", true, review.SourceTerminalAgent, "Codex")
	rfGuard.BaseUnavailable = true
	rfGuard.Recompute("real content\n", true)

	// Empty placeholder must keep BaseUnavailable=true.
	app.onACPToolDiff(guardPath, "", true, "real content\n", "Claude")
	if !rfGuard.BaseUnavailable {
		t.Fatal("empty placeholder oldText must not lift BaseUnavailable on non-empty file")
	}

	// Git-confirmed tracked file must refuse oldExists=false.
	app.agentReview.GitTrackedPaths[guardKey] = true
	app.onACPToolDiff(guardPath, "", false, "real content\n", "Claude")
	if !rfGuard.BaseUnavailable || !rfGuard.BaseExists {
		t.Fatalf("Git-confirmed tracked file must not flip to BaseExists=false via tool diff, got %+v", rfGuard)
	}
	delete(app.agentReview.GitTrackedPaths, guardKey)

	// HEAD baseline mode must not lift BaseUnavailable with turn-scoped tool diff.
	app.agentReview.BaselineMode = "head"
	app.onACPToolDiff(guardPath, "old line\n", true, "real content\n", "Claude")
	if !rfGuard.BaseUnavailable {
		t.Fatal("HEAD baseline mode must not lift BaseUnavailable from turn-scoped tool diff")
	}
}
