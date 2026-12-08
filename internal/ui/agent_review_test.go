package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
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
