package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/text"
)

func nextUpdate(t *testing.T, a *App) func() {
	t.Helper()
	select {
	case fn := <-a.updates:
		return fn
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for background update")
		return nil
	}
}

func waitGutterDiffSettled(t *testing.T, a *App, doc *editor.Document) *gitGutterDoc {
	t.Helper()
	waitUpdates(t, a, func() bool {
		if a.gitUX == nil {
			return false
		}
		st := a.gitUX.gutterDocs[doc]
		return st != nil && st.baseLoaded && !st.computing && st.diffBuffer == doc.Buffer && st.diffVersion == doc.Buffer.Version
	})
	return a.gitUX.gutterDocs[doc]
}

func setupCommittedGutterFile(t *testing.T, a *App, name, baseContent string) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(a.root, name)
	if err := os.WriteFile(path, []byte(baseContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := gitservice.Stage(ctx, a.root, name); err != nil {
		t.Fatal(err)
	}
	if err := gitservice.Commit(ctx, a.root, "commit "+name); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGitGutterRenderDoesNotComputeSynchronouslyAndBaseLoadRunsImmediately(t *testing.T) {
	a := gitTestWorkspace(t)
	base := "line 0\nline 1\nline 2\nline 3\nline 4\nline 5\n"
	path := setupCommittedGutterFile(t, a, "demo.txt", base)

	// Modify on disk before opening so the initial diff after base load is non-empty.
	diskModified := "line 0 modified\nline 1\nline 2\nline 3\nline 4\nline 5\n"
	if err := os.WriteFile(path, []byte(diskModified), 0644); err != nil {
		t.Fatal(err)
	}
	a.refreshGit()
	waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })

	if err := a.open(path); err != nil {
		t.Fatal(err)
	}
	doc := a.view().Doc

	// Wait only until baseLoaded flips true; base load must immediately launch async diff without debounce.
	waitUpdates(t, a, func() bool {
		return a.gitUX != nil && a.gitUX.gutterDocs[doc] != nil && a.gitUX.gutterDocs[doc].baseLoaded
	})
	st := a.gitUX.gutterDocs[doc]
	if !st.computing {
		t.Fatalf("expected base load to start async diff immediately, got computing=false")
	}
	if _, debounced := a.gitUX.gutterDue[doc]; debounced {
		t.Fatalf("expected base load to skip debounce, but gutterDue was scheduled")
	}
	// Render path while initial async diff is in-flight must return the previous (empty) diff.
	if inFlight := a.editorGitGutter(doc); len(inFlight.Hunks) != 0 {
		t.Fatalf("editorGitGutter computed synchronously during base load: %+v", inFlight)
	}

	// Wait for the immediate async diff to complete (without advancing debounce timer).
	waitGutterDiffSettled(t, a, doc)
	initialDiff := a.editorGitGutter(doc)
	if initialDiff.LineKind(0) != gitservice.GutterModified || initialDiff.LineKind(3) != gitservice.GutterNone {
		t.Fatalf("unexpected initial async diff after base load: %+v", initialDiff)
	}

	// Small-file edit: render path must NOT compute synchronously; it returns the previous completed diff
	// and ensures a debounced async recompute is scheduled.
	prevVersion := st.diffVersion
	edited := "line 0 modified\nline 1\nline 2\nline 3 edited\nline 4\nline 5\n"
	a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: edited}})
	if doc.Buffer.Version == prevVersion {
		t.Fatal("expected edit to advance buffer version")
	}

	gotDuringRender := a.editorGitGutter(doc)
	a.draw()
	if st.diffVersion != prevVersion {
		t.Fatalf("render path updated diff synchronously: diffVersion=%d, want old %d", st.diffVersion, prevVersion)
	}
	if gotDuringRender.LineKind(0) != gitservice.GutterModified || gotDuringRender.LineKind(3) != gitservice.GutterNone {
		t.Fatalf("render path did not return previous completed diff: %+v", gotDuringRender)
	}
	if _, scheduled := a.gitUX.gutterDue[doc]; !scheduled {
		t.Fatal("expected edit + render to have debounced async diff scheduled")
	}
	if st.computing {
		t.Fatal("expected small edit to stay debounced before deadline")
	}

	// Running scheduler before debounce deadline must not start the diff yet.
	a.runScheduledGitUX(time.Now())
	if st.computing {
		t.Fatal("async diff started before debounce deadline")
	}

	// Advance past debounce deadline and wait for background diff to complete.
	a.runScheduledGitUX(time.Now().Add(gutterDebounce + time.Millisecond))
	if !st.computing {
		t.Fatal("expected async diff to start after debounce deadline")
	}
	waitGutterDiffSettled(t, a, doc)

	updatedDiff := a.editorGitGutter(doc)
	if updatedDiff.LineKind(0) != gitservice.GutterModified || updatedDiff.LineKind(3) != gitservice.GutterModified {
		t.Fatalf("expected updated async diff on rows 0 and 3, got %+v", updatedDiff)
	}
}

func TestGitGutterContinuousEditsDiscardStaleResults(t *testing.T) {
	base := "line 0\nline 1\nline 2\nline 3\nline 4\nline 5\n"

	t.Run("version_stale_discarded", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "edits.txt", base)
		a.refreshGit()
		waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)
		v0 := doc.Buffer.Version

		// Edit 1 (v1): modify line 0, kick off async diff, capture callback without running it.
		v1Text := "line 0 v1\nline 1\nline 2\nline 3\nline 4\nline 5\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v1Text}})
		v1 := doc.Buffer.Version
		a.runScheduledGitUX(time.Now().Add(gutterDebounce + time.Millisecond))
		cbV1 := nextUpdate(t, a)

		// Edit 2 (v2) arrives before v1's callback runs on the UI thread: restore line 0, modify line 3.
		v2Text := "line 0\nline 1\nline 2\nline 3 v2\nline 4\nline 5\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v2Text}})
		v2 := doc.Buffer.Version

		// Delivering stale v1 callback must discard v1's diff and keep v2 scheduled.
		cbV1()
		if st.computing {
			t.Fatal("expected computing=false after v1 callback")
		}
		if st.diffVersion != v0 || st.diffVersion == v1 {
			t.Fatalf("stale v1 result was applied: diffVersion=%d (v0=%d, v1=%d)", st.diffVersion, v0, v1)
		}
		if st.diff.LineKind(0) != gitservice.GutterNone {
			t.Fatalf("stale v1 marker leaked onto row 0: %+v", st.diff)
		}
		if _, scheduled := a.gitUX.gutterDue[doc]; !scheduled {
			t.Fatal("expected v2 recompute to remain scheduled after discarding v1")
		}

		// Now run v2's scheduled async diff and verify only v2's diff is applied.
		a.runScheduledGitUX(time.Now().Add(gutterDebounce + time.Millisecond))
		waitGutterDiffSettled(t, a, doc)
		if st.diffVersion != v2 {
			t.Fatalf("diffVersion = %d, want %d", st.diffVersion, v2)
		}
		if st.diff.LineKind(0) != gitservice.GutterNone || st.diff.LineKind(3) != gitservice.GutterModified {
			t.Fatalf("unexpected final diff for v2: %+v", st.diff)
		}
	})

	t.Run("seq_stale_out_of_order_discarded", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "seq.txt", base)
		a.refreshGit()
		waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		// Launch seq1 for v1 (row 0 modified) and hold its completion callback.
		v1Text := "line 0 v1\nline 1\nline 2\nline 3\nline 4\nline 5\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v1Text}})
		a.startAsyncGutterDiff(doc, st)
		cb1 := nextUpdate(t, a)

		// Launch seq2 for v2 (row 3 modified) and hold its completion callback.
		v2Text := "line 0\nline 1\nline 2\nline 3 v2\nline 4\nline 5\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v2Text}})
		v2 := doc.Buffer.Version
		a.startAsyncGutterDiff(doc, st)
		cb2 := nextUpdate(t, a)

		// Newer seq2 arrives first and updates state.
		cb2()
		if st.computing || st.diffVersion != v2 {
			t.Fatalf("seq2 did not apply cleanly: computing=%v diffVersion=%d want %d", st.computing, st.diffVersion, v2)
		}
		if st.diff.LineKind(0) != gitservice.GutterNone || st.diff.LineKind(3) != gitservice.GutterModified {
			t.Fatalf("unexpected diff after seq2: %+v", st.diff)
		}

		// Stale seq1 arrives afterwards and must be completely ignored.
		cb1()
		if st.diffVersion != v2 {
			t.Fatalf("stale seq1 overwrote diffVersion: got %d, want %d", st.diffVersion, v2)
		}
		if st.diff.LineKind(0) != gitservice.GutterNone || st.diff.LineKind(3) != gitservice.GutterModified {
			t.Fatalf("stale seq1 corrupted diff: %+v", st.diff)
		}

		// Also verify stale seq arriving BEFORE newer in-flight seq neither clears computing nor applies.
		v3Text := "line 0\nline 1 v3\nline 2\nline 3\nline 4\nline 5\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v3Text}})
		a.startAsyncGutterDiff(doc, st)
		cb3 := nextUpdate(t, a)

		v4Text := "line 0\nline 1\nline 2 v4\nline 3\nline 4\nline 5\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v4Text}})
		v4 := doc.Buffer.Version
		a.startAsyncGutterDiff(doc, st)
		cb4 := nextUpdate(t, a)

		cb3()
		if !st.computing {
			t.Fatal("stale seq3 unexpectedly cleared computing flag for in-flight seq4")
		}
		if st.diffVersion != v2 {
			t.Fatalf("stale seq3 unexpectedly changed diffVersion to %d, want %d", st.diffVersion, v2)
		}

		cb4()
		if st.computing || st.diffVersion != v4 {
			t.Fatalf("seq4 did not apply cleanly: computing=%v diffVersion=%d want %d", st.computing, st.diffVersion, v4)
		}
		if st.diff.LineKind(1) != gitservice.GutterNone || st.diff.LineKind(2) != gitservice.GutterModified {
			t.Fatalf("unexpected diff after seq4: %+v", st.diff)
		}
	})
}

func TestNavigateGitChangeAsyncAndCancellation(t *testing.T) {
	base := "row 0\nrow 1\nrow 2\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7\nrow 8\nrow 9\n"
	editedTwoHunks := "row 0\nrow 1\nrow 2\nrow 3\nrow 4 changed\nrow 5\nrow 6\nrow 7\nrow 8 changed\nrow 9\n"

	t.Run("stale_diff_jumps_async_and_fresh_diff_jumps_immediately", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "nav.txt", base)
		a.refreshGit()
		waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: editedTwoHunks}})
		a.view().Set(doc.Buffer.LineStart(0), false)

		// Diff is stale: navigateGitChange starts async diff and notifies immediately without jumping yet.
		a.execute("git.nextChange")
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("navigateGitChange jumped synchronously on stale diff to row %d, want 0", row)
		}
		if a.message != "Computing Git changes…" {
			t.Fatalf("message = %q, want %q", a.message, "Computing Git changes…")
		}
		if !st.computing || a.gitUX.pendingNav == nil {
			t.Fatalf("expected async compute + pendingNav, got computing=%v pendingNav=%+v", st.computing, a.gitUX.pendingNav)
		}

		// Once background diff completes, pending navigation executes automatically.
		waitGutterDiffSettled(t, a, doc)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 4 {
			t.Fatalf("async navigateGitChange landed on row %d, want 4", row)
		}
		if !strings.Contains(a.message, "Git change 1/2") {
			t.Fatalf("unexpected jump notification: %q", a.message)
		}
		if a.gitUX.pendingNav != nil {
			t.Fatalf("expected pendingNav cleared after jump, got %+v", a.gitUX.pendingNav)
		}

		// Now diff is up to date: navigateGitChange jumps immediately without spawning a new diff.
		seqBefore := st.diffSeq
		a.execute("git.nextChange")
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 8 {
			t.Fatalf("fresh navigateGitChange landed on row %d, want 8", row)
		}
		if st.diffSeq != seqBefore || st.computing {
			t.Fatalf("fresh navigateGitChange unexpectedly spawned async diff: seq %d->%d computing=%v", seqBefore, st.diffSeq, st.computing)
		}
		if !strings.Contains(a.message, "Git change 2/2") {
			t.Fatalf("unexpected second jump notification: %q", a.message)
		}
	})

	t.Run("document_closed_while_computing_does_not_jump", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "close.txt", base)
		a.refreshGit()
		waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		viewClosed := a.view()
		waitGutterDiffSettled(t, a, doc)

		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: editedTwoHunks}})
		viewClosed.Set(doc.Buffer.LineStart(0), false)

		a.navigateGitChange(1)
		if a.message != "Computing Git changes…" {
			t.Fatalf("message = %q, want Computing Git changes…", a.message)
		}
		cb := nextUpdate(t, a)

		// Close document (discarding unsaved changes) before async diff callback runs.
		a.closeDocument(doc)
		if a.modal != nil {
			for _, it := range a.modal.Items {
				if it.Label == "Discard" && it.Action != nil {
					a.modal = nil
					it.Action()
					break
				}
			}
		}
		if a.hasOpenDoc(doc) {
			t.Fatal("expected document to be closed before callback runs")
		}
		cb()

		if a.gitUX.gutterDocs[doc] != nil {
			t.Fatal("closed document re-entered gutterDocs")
		}
		if a.gitUX.pendingNav != nil {
			t.Fatalf("expected pendingNav cleared on close, got %+v", a.gitUX.pendingNav)
		}
		if row, _ := doc.Buffer.Position(viewClosed.Head()); row != 0 {
			t.Fatalf("closed document view unexpectedly jumped to row %d", row)
		}
	})

	t.Run("switched_document_while_computing_does_not_jump", func(t *testing.T) {
		a := gitTestWorkspace(t)
		pathA := setupCommittedGutterFile(t, a, "a.txt", base)
		pathB := setupCommittedGutterFile(t, a, "b.txt", base)
		a.refreshGit()
		waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })

		if err := a.open(pathA); err != nil {
			t.Fatal(err)
		}
		docA := a.view().Doc
		viewA := a.view()
		waitGutterDiffSettled(t, a, docA)

		if err := a.open(pathB); err != nil {
			t.Fatal(err)
		}
		docB := a.view().Doc
		viewB := a.view()
		waitGutterDiffSettled(t, a, docB)

		// Switch back to docA, edit it, trigger async navigateGitChange, then switch to docB before callback runs.
		a.activate(docA)
		a.apply([]text.Edit{{Start: 0, End: docA.Buffer.Len(), Text: editedTwoHunks}})
		viewA.Set(docA.Buffer.LineStart(0), false)

		a.navigateGitChange(1)
		cb := nextUpdate(t, a)

		a.activate(docB)
		viewB.Set(docB.Buffer.LineStart(1), false)

		cb()

		if a.view().Doc != docB {
			t.Fatalf("active doc changed unexpectedly to %v", a.view().Doc.Path)
		}
		if row, _ := docA.Buffer.Position(viewA.Head()); row != 0 {
			t.Fatalf("inactive docA view unexpectedly jumped to row %d", row)
		}
		if row, _ := docB.Buffer.Position(viewB.Head()); row != 1 {
			t.Fatalf("active docB view cursor unexpectedly moved to row %d", row)
		}
		// Background diff for open docA still updated cleanly without jumping.
		if stA := a.gitUX.gutterDocs[docA]; stA == nil || stA.diffVersion != docA.Buffer.Version {
			t.Fatalf("expected open docA diff to still update in background, got %+v", stA)
		}
	})

	t.Run("switched_active_pane_while_computing_does_not_jump", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "split.txt", base)
		a.refreshGit()
		waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		waitGutterDiffSettled(t, a, doc)

		a.splitEditor()
		panes := a.editorPanes()
		if len(panes) != 2 {
			t.Fatalf("expected 2 editor panes, got %d", len(panes))
		}
		a.activateDocInPane(panes[0], doc)
		view0 := a.view()

		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: editedTwoHunks}})
		view0.Set(doc.Buffer.LineStart(0), false)

		a.navigateGitChange(1)
		cb := nextUpdate(t, a)

		// Switch active view to pane 1 (even viewing the same document, active view changed).
		a.activateDocInPane(panes[1], doc)
		view1 := a.view()
		if view1 == view0 {
			t.Fatal("expected distinct editor views across split panes")
		}
		view1.Set(doc.Buffer.LineStart(2), false)

		cb()

		if row, _ := doc.Buffer.Position(view0.Head()); row != 0 {
			t.Fatalf("pane 0 view unexpectedly jumped to row %d", row)
		}
		if row, _ := doc.Buffer.Position(view1.Head()); row != 2 {
			t.Fatalf("pane 1 view unexpectedly moved to row %d", row)
		}
	})

	t.Run("edited_while_computing_discards_and_does_not_jump", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "stale_nav.txt", base)
		a.refreshGit()
		waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: editedTwoHunks}})
		v1 := doc.Buffer.Version
		a.view().Set(doc.Buffer.LineStart(0), false)

		a.navigateGitChange(1)
		cb1 := nextUpdate(t, a)

		// Edit document again before cb1 runs and keep cursor at row 0.
		v2Text := "row 0\nrow 1\nrow 2\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7\nrow 8 only\nrow 9\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v2Text}})
		a.view().Set(doc.Buffer.LineStart(0), false)

		cb1()

		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("stale nav result unexpectedly jumped to row %d", row)
		}
		if st.diffVersion == v1 {
			t.Fatalf("stale v1 diff unexpectedly applied: diffVersion=%d", st.diffVersion)
		}
		if a.gitUX.pendingNav != nil {
			t.Fatalf("expected pendingNav cleared on edit, got %+v", a.gitUX.pendingNav)
		}
	})

	t.Run("oversized_file_clears_diff_without_computing", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "huge.txt", base)
		a.refreshGit()
		waitUpdates(t, a, func() bool { return !a.gitReading && a.git.Root != "" })
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		// First produce a non-empty diff.
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: editedTwoHunks}})
		a.runScheduledGitUX(time.Now().Add(gutterDebounce + time.Millisecond))
		waitGutterDiffSettled(t, a, doc)
		if len(st.diff.Hunks) == 0 {
			t.Fatal("expected non-empty hunks before oversized edit")
		}

		// Exceed MaxGutterLines: diff must be cleared immediately and navigation reports no changes.
		huge := strings.Repeat("x\n", gitservice.MaxGutterLines+5)
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: huge}})
		if len(st.diff.Hunks) != 0 || len(st.diff.Lines) != 0 {
			t.Fatalf("expected oversized edit to clear diff, got %+v", st.diff)
		}
		if st.diffVersion != doc.Buffer.Version || st.computing {
			t.Fatalf("unexpected oversized state: diffVersion=%d want %d computing=%v", st.diffVersion, doc.Buffer.Version, st.computing)
		}
		if _, scheduled := a.gitUX.gutterDue[doc]; scheduled {
			t.Fatal("expected oversized edit to remove gutterDue")
		}

		a.navigateGitChange(1)
		if a.message != "No Git changes in this file" {
			t.Fatalf("message = %q, want %q", a.message, "No Git changes in this file")
		}
		if st.computing || a.gitUX.pendingNav != nil {
			t.Fatalf("oversized navigateGitChange should not schedule async diff: computing=%v pendingNav=%+v", st.computing, a.gitUX.pendingNav)
		}
	})
}
