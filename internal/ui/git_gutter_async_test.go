package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

type spyGitBaseBackend struct {
	workspace.Backend
	onReadBase func(ctx context.Context, root, relPath string) (string, bool, error)
}

func (s *spyGitBaseBackend) GitReadBaseContent(ctx context.Context, root, relPath string) (string, bool, error) {
	if s.onReadBase != nil {
		return s.onReadBase(ctx, root, relPath)
	}
	return s.Backend.GitReadBaseContent(ctx, root, relPath)
}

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

func assertNoPendingUpdates(t *testing.T, a *App) {
	t.Helper()
	select {
	case fn := <-a.updates:
		t.Fatalf("unexpected extra background update queued: %p", fn)
	default:
	}
}

func refreshGitAndWait(t *testing.T, a *App) {
	t.Helper()
	a.refreshGit()
	waitUpdates(t, a, func() bool {
		return !a.gitReading && !a.gitLogReading && a.git.Root != ""
	})
}

func waitGutterDiffSettled(t *testing.T, a *App, doc *editor.Document) *gitGutterDoc {
	t.Helper()
	waitUpdates(t, a, func() bool {
		if a.gitUX == nil {
			return false
		}
		st := a.gitUX.gutterDocs[doc]
		return st != nil && !st.computing && st.isDiffCurrent(doc)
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

func commitGutterFileUpdate(t *testing.T, a *App, name, content string) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(a.root, name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := gitservice.Stage(ctx, a.root, name); err != nil {
		t.Fatal(err)
	}
	if err := gitservice.Commit(ctx, a.root, "update "+name); err != nil {
		t.Fatal(err)
	}
	head, err := gitservice.Run(ctx, a.root, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(head)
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
	refreshGitAndWait(t, a)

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
	due, scheduled := a.gitUX.gutterDue[doc]
	if !scheduled {
		t.Fatal("expected edit + render to have debounced async diff scheduled")
	}
	if st.computing {
		t.Fatal("expected small edit to stay debounced before deadline")
	}

	// Drive scheduler using the saved debounce deadline (deterministic even under slow CI).
	a.runScheduledGitUX(due.Add(-time.Nanosecond))
	if st.computing {
		t.Fatal("async diff started before saved debounce deadline")
	}

	// Advance to the saved debounce deadline and wait for background diff to complete.
	a.runScheduledGitUX(due)
	if !st.computing {
		t.Fatal("expected async diff to start at saved debounce deadline")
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
		refreshGitAndWait(t, a)
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)
		v0 := doc.Buffer.Version

		// Edit 1 (v1): modify line 0, kick off async diff at saved deadline, hold callback.
		v1Text := "line 0 v1\nline 1\nline 2\nline 3\nline 4\nline 5\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v1Text}})
		v1 := doc.Buffer.Version
		due1, ok := a.gitUX.gutterDue[doc]
		if !ok {
			t.Fatal("expected debounce deadline for v1")
		}
		a.runScheduledGitUX(due1)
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
		due2, scheduled := a.gitUX.gutterDue[doc]
		if !scheduled {
			t.Fatal("expected v2 recompute to remain scheduled after discarding v1")
		}

		// Now run v2's scheduled async diff at its saved deadline and verify only v2's diff is applied.
		a.runScheduledGitUX(due2)
		waitGutterDiffSettled(t, a, doc)
		if st.diffVersion != v2 {
			t.Fatalf("diffVersion = %d, want %d", st.diffVersion, v2)
		}
		if st.diff.LineKind(0) != gitservice.GutterNone || st.diff.LineKind(3) != gitservice.GutterModified {
			t.Fatalf("unexpected final diff for v2: %+v", st.diff)
		}
	})

	t.Run("bounded_in_flight_coalesces_edits_and_navigations", func(t *testing.T) {
		a := gitTestWorkspace(t)
		bigBase := "row 0\nrow 1\nrow 2\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7\nrow 8\nrow 9\n"
		path := setupCommittedGutterFile(t, a, "coalesce.txt", bigBase)
		refreshGitAndWait(t, a)
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		// First edit + navigate launches the single allowed in-flight goroutine (hunk at row 2).
		v1Text := "row 0\nrow 1\nrow 2 v1\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7\nrow 8\nrow 9\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v1Text}})
		v1 := doc.Buffer.Version
		a.view().Set(doc.Buffer.LineStart(0), false)
		a.navigateGitChange(1)
		if !st.computing {
			t.Fatal("expected first navigateGitChange to launch in-flight diff")
		}
		if a.message != "Computing Git changes… try again in a moment" {
			t.Fatalf("message = %q, want %q", a.message, "Computing Git changes… try again in a moment")
		}
		cb1 := nextUpdate(t, a)
		assertNoPendingUpdates(t, a)

		// Alternate edits and navigations many times while cb1 is still in-flight:
		// no additional goroutines may be spawned.
		for i := 0; i < 8; i++ {
			targetRow := 1 + (i % 6)
			lines := strings.Split(strings.TrimSuffix(bigBase, "\n"), "\n")
			lines[targetRow] = fmt.Sprintf("row %d iter %d", targetRow, i)
			a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: strings.Join(lines, "\n") + "\n"}})
			a.view().Set(doc.Buffer.LineStart(0), false)
			a.navigateGitChange(1)
			if !st.computing || !st.rerunImmediate {
				t.Fatalf("iter %d: expected single in-flight + rerunImmediate, got computing=%v rerunImmediate=%v", i, st.computing, st.rerunImmediate)
			}
			assertNoPendingUpdates(t, a)
		}

		// Final edit + navigation targets row 8 only.
		finalText := "row 0\nrow 1\nrow 2\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7\nrow 8 final\nrow 9\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: finalText}})
		vFinal := doc.Buffer.Version
		a.view().Set(doc.Buffer.LineStart(0), false)
		a.navigateGitChange(1)
		assertNoPendingUpdates(t, a)

		// Deliver stale cb1: must discard v1, keep cursor at row 0, and immediately launch the single coalesced rerun for vFinal.
		cb1()
		if st.diffVersion == v1 {
			t.Fatalf("stale v1 diff was committed: diffVersion=%d", st.diffVersion)
		}
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("stale cb1 unexpectedly moved cursor to row %d", row)
		}
		if !st.computing || st.computingVersion != vFinal {
			t.Fatalf("expected immediate coalesced rerun for vFinal=%d, got computing=%v computingVersion=%d", vFinal, st.computing, st.computingVersion)
		}

		// Deliver the single coalesced rerun: commits vFinal without jumping; subsequent navigateGitChange jumps immediately.
		waitGutterDiffSettled(t, a, doc)
		assertNoPendingUpdates(t, a)
		if st.computing || !st.isDiffCurrent(doc) || st.diffVersion != vFinal {
			t.Fatalf("final diff not current: computing=%v diffVersion=%d want %d", st.computing, st.diffVersion, vFinal)
		}
		if st.diff.LineKind(2) != gitservice.GutterNone || st.diff.LineKind(8) != gitservice.GutterModified {
			t.Fatalf("unexpected final diff: %+v", st.diff)
		}
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("background diff completion unexpectedly moved cursor to row %d", row)
		}
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 8 {
			t.Fatalf("follow-up navigateGitChange landed on row %d, want 8", row)
		}
	})

	t.Run("closed_document_discards_diff_callback", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "closed_discard.txt", base)
		refreshGitAndWait(t, a)
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		waitGutterDiffSettled(t, a, doc)

		edited := "line 0 edited\nline 1\nline 2\nline 3\nline 4\nline 5\n"
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: edited}})
		due, ok := a.gitUX.gutterDue[doc]
		if !ok {
			t.Fatal("expected debounce deadline")
		}
		a.runScheduledGitUX(due)
		cb := nextUpdate(t, a)

		// Close document (discarding unsaved changes) before diff callback runs.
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
	})
}

func TestGitGutterBaseRefreshInvalidationAndCallbackOrder(t *testing.T) {
	baseV1 := "row 0\nrow 1\nrow 2\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7\nrow 8\nrow 9\n"
	bufContent := "row 0\nrow 1\nrow 2 edited\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7\nrow 8\nrow 9\n"
	// New committed base B2 agrees with bufContent on row 2, but differs on row 7.
	baseV2 := "row 0\nrow 1\nrow 2 edited\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7 upstream\nrow 8\nrow 9\n"

	t.Run("old_diff_arrives_before_new_base", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "refresh1.txt", baseV1)
		refreshGitAndWait(t, a)
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		// First produce a completed B1 diff (row 2 modified) so rendering has completed markers.
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: bufContent}})
		due, ok := a.gitUX.gutterDue[doc]
		if !ok {
			t.Fatal("expected debounce deadline")
		}
		a.runScheduledGitUX(due)
		waitGutterDiffSettled(t, a, doc)
		if st.diffVersion != doc.Buffer.Version || st.diff.LineKind(2) != gitservice.GutterModified {
			t.Fatalf("expected settled B1 diff on row 2, got diffVersion=%d diff=%+v", st.diffVersion, st.diff)
		}

		// Start an in-flight old-base diff and hold its callback.
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: bufContent}})
		a.view().Set(doc.Buffer.LineStart(0), false)
		a.navigateGitChange(1)
		cbOldDiff := nextUpdate(t, a)
		assertNoPendingUpdates(t, a)

		// Gate B2's GitReadBaseContent explicitly via spy backend so B2 cannot complete until released.
		baseEntered := make(chan struct{}, 1)
		releaseBase := make(chan struct{})
		realWS := a.workspace()
		a.ws = &spyGitBaseBackend{
			Backend: realWS,
			onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
				select {
				case baseEntered <- struct{}{}:
				default:
				}
				<-releaseBase
				return realWS.GitReadBaseContent(ctx, root, relPath)
			},
		}

		// Commit new base B2 and notify git status update (HEAD changed -> starts new base refresh).
		newHead := commitGutterFileUpdate(t, a, "refresh1.txt", baseV2)
		a.git.Head = newHead
		a.onGitStatusUpdated(true)
		select {
		case <-baseEntered:
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for B2 GitReadBaseContent to start")
		}

		// Starting base refresh marks loading with newer baseGen while keeping last diff for rendering.
		if !st.loading || st.loadedBaseGen == st.baseGen {
			t.Fatalf("expected loading with newer baseGen: loading=%v loadedBaseGen=%d baseGen=%d", st.loading, st.loadedBaseGen, st.baseGen)
		}
		if rendered := a.editorGitGutter(doc); rendered.LineKind(2) != gitservice.GutterModified {
			t.Fatalf("expected render to keep last completed markers during base refresh, got %+v", rendered)
		}

		// Request navigation during base refresh: must NOT jump to stale B1 row 2 and must prompt to retry.
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("navigateGitChange jumped to stale B1 row %d during base refresh", row)
		}
		if a.message != "Loading Git changes… try again in a moment" {
			t.Fatalf("message = %q, want %q", a.message, "Loading Git changes… try again in a moment")
		}

		// Deliver stale old-base diff BEFORE B2 base loads: must be discarded and must not move cursor.
		cbOldDiff()
		if st.computing {
			t.Fatal("expected old-base in-flight slot released")
		}
		if !st.loading {
			t.Fatal("expected B2 base fetch still loading while gated")
		}
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("stale old-base diff unexpectedly moved cursor to row %d", row)
		}
		assertNoPendingUpdates(t, a)

		// Release B2 base fetch and wait explicitly for B2 base load callback.
		close(releaseBase)
		waitUpdates(t, a, func() bool {
			return !st.loading && st.loadedBaseGen == st.baseGen
		})
		if !st.computing {
			t.Fatalf("expected B2 base load to start diff immediately: computing=%v", st.computing)
		}

		// Wait for B2 diff callback: commits B2 diff (row 7 modified, row 2 clean) without jumping.
		waitGutterDiffSettled(t, a, doc)
		if !st.isDiffCurrent(doc) || st.diffBaseGen != st.baseGen {
			t.Fatalf("B2 diff not committed: diffBaseGen=%d baseGen=%d", st.diffBaseGen, st.baseGen)
		}
		if st.diff.LineKind(2) != gitservice.GutterNone || st.diff.LineKind(7) != gitservice.GutterModified {
			t.Fatalf("expected B2 diff on row 7 only, got %+v", st.diff)
		}
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("B2 diff completion unexpectedly moved cursor to row %d", row)
		}
		// Subsequent navigateGitChange now jumps immediately to B2 row 7.
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 7 {
			t.Fatalf("follow-up navigateGitChange landed on row %d, want new-base row 7", row)
		}
	})

	t.Run("new_base_arrives_before_old_diff", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "refresh2.txt", baseV1)
		refreshGitAndWait(t, a)
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		// Start an old-base diff for bufContent and hold cbOldDiff.
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: bufContent}})
		due, ok := a.gitUX.gutterDue[doc]
		if !ok {
			t.Fatal("expected debounce deadline")
		}
		a.runScheduledGitUX(due)
		cbOldDiff := nextUpdate(t, a)
		assertNoPendingUpdates(t, a)

		// Gate B2 base fetch explicitly via spy backend.
		baseEntered := make(chan struct{}, 1)
		releaseBase := make(chan struct{})
		realWS := a.workspace()
		a.ws = &spyGitBaseBackend{
			Backend: realWS,
			onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
				select {
				case baseEntered <- struct{}{}:
				default:
				}
				<-releaseBase
				return realWS.GitReadBaseContent(ctx, root, relPath)
			},
		}

		// Start base refresh for B2.
		newHead := commitGutterFileUpdate(t, a, "refresh2.txt", baseV2)
		a.git.Head = newHead
		a.onGitStatusUpdated(true)
		select {
		case <-baseEntered:
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for B2 GitReadBaseContent to start")
		}

		a.view().Set(doc.Buffer.LineStart(0), false)
		a.navigateGitChange(1)
		if a.message != "Loading Git changes… try again in a moment" {
			t.Fatalf("message = %q, want %q", a.message, "Loading Git changes… try again in a moment")
		}

		// Release and deliver B2 base callback FIRST while cbOldDiff is still held (in-flight):
		// must obey 1-in-flight bound (set rerunImmediate, spawn zero extra diff goroutines yet).
		close(releaseBase)
		waitUpdates(t, a, func() bool {
			return !st.loading && st.loadedBaseGen == st.baseGen
		})
		if !st.computing || !st.rerunImmediate {
			t.Fatalf("expected single in-flight + rerunImmediate while old diff still active: computing=%v rerun=%v", st.computing, st.rerunImmediate)
		}
		assertNoPendingUpdates(t, a)

		// Deliver cbOldDiff SECOND: must discard B1 diff, not jump, and immediately start the single B2 diff.
		cbOldDiff()
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("stale old-base diff moved cursor to row %d", row)
		}
		if !st.computing || st.computingBaseGen != st.baseGen {
			t.Fatalf("expected immediate B2 diff rerun: computing=%v computingBaseGen=%d want %d", st.computing, st.computingBaseGen, st.baseGen)
		}

		// Wait for B2 diff: commits B2 diff without moving cursor; follow-up navigateGitChange jumps to row 7.
		waitGutterDiffSettled(t, a, doc)
		if st.diff.LineKind(2) != gitservice.GutterNone || st.diff.LineKind(7) != gitservice.GutterModified {
			t.Fatalf("expected B2 diff on row 7 only, got %+v", st.diff)
		}
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("B2 diff completion unexpectedly moved cursor to row %d", row)
		}
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 7 {
			t.Fatalf("follow-up navigateGitChange landed on row %d, want new-base row 7", row)
		}
	})

	t.Run("fresh_buffer_nav_during_base_refresh_does_not_jump_to_stale_base", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "refresh3.txt", baseV1)
		refreshGitAndWait(t, a)
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		// Settle B1 diff for bufContent (buffer version now matches st.diffVersion, hunk at row 2).
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: bufContent}})
		due, ok := a.gitUX.gutterDue[doc]
		if !ok {
			t.Fatal("expected debounce deadline")
		}
		a.runScheduledGitUX(due)
		waitGutterDiffSettled(t, a, doc)
		if st.diffVersion != doc.Buffer.Version || st.diff.LineKind(2) != gitservice.GutterModified {
			t.Fatalf("expected settled B1 diff on row 2, got diffVersion=%d diff=%+v", st.diffVersion, st.diff)
		}

		// Gate B2 base fetch via spy backend so st.loading is guaranteed true during navigateGitChange.
		baseEntered := make(chan struct{}, 1)
		releaseBase := make(chan struct{})
		realWS := a.workspace()
		a.ws = &spyGitBaseBackend{
			Backend: realWS,
			onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
				select {
				case baseEntered <- struct{}{}:
				default:
				}
				<-releaseBase
				return realWS.GitReadBaseContent(ctx, root, relPath)
			},
		}

		// Trigger B2 refresh without modifying the buffer.
		newHead := commitGutterFileUpdate(t, a, "refresh3.txt", baseV2)
		a.git.Head = newHead
		a.onGitStatusUpdated(true)
		select {
		case <-baseEntered:
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for B2 GitReadBaseContent to start")
		}

		// Even though st.diffVersion == doc.Buffer.Version, navigateGitChange must NOT jump to stale B1 row 2.
		a.view().Set(doc.Buffer.LineStart(0), false)
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("navigateGitChange jumped to stale B1 row %d despite active base refresh", row)
		}
		if a.message != "Loading Git changes… try again in a moment" {
			t.Fatalf("message = %q, want %q", a.message, "Loading Git changes… try again in a moment")
		}

		close(releaseBase)
		waitGutterDiffSettled(t, a, doc)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("B2 diff completion unexpectedly moved cursor to row %d", row)
		}
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 7 {
			t.Fatalf("follow-up navigateGitChange landed on row %d, want B2 row 7", row)
		}
	})
}

func TestGitGutterResetRejectsPreResetCallbacks(t *testing.T) {
	a := gitTestWorkspace(t)
	base := "row 0\nrow 1\nrow 2\nrow 3\nrow 4\nrow 5\n"
	path := setupCommittedGutterFile(t, a, "reset.txt", base)
	refreshGitAndWait(t, a)
	if err := a.open(path); err != nil {
		t.Fatal(err)
	}
	doc := a.view().Doc
	waitGutterDiffSettled(t, a, doc)

	// Edit to v1 (row 4 modified) and hold a pre-reset diff callback for (doc, doc.Buffer, v1).
	v1Text := "row 0\nrow 1\nrow 2\nrow 3\nrow 4 changed\nrow 5\n"
	a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: v1Text}})
	v1 := doc.Buffer.Version
	due1, ok := a.gitUX.gutterDue[doc]
	if !ok {
		t.Fatal("expected debounce deadline for v1")
	}
	a.runScheduledGitUX(due1)
	cbOldDiff := nextUpdate(t, a)

	// Also hold a pre-reset base-fetch callback.
	savedGit := a.git
	a.git.Head = "synthetic-pre-reset-head"
	a.ensureGitGutter(doc)
	cbOldBase := nextUpdate(t, a)
	assertNoPendingUpdates(t, a)

	oldUX := a.gitUX
	oldSeq := oldUX.gutterSeq

	// Simulate transient git status failure (resetGitUX) followed by recovery while doc stays open at the SAME buffer/version v1.
	a.git = gitservice.Status{}
	a.onGitStatusUpdated(false)
	if a.gitUX == oldUX {
		t.Fatal("expected resetGitUX to allocate a new gitUXState instance")
	}
	if a.gitUX.gutterSeq < oldSeq {
		t.Fatalf("expected monotonic gutterSeq across reset: got %d < %d", a.gitUX.gutterSeq, oldSeq)
	}

	// Gate the rebuilt state's base read so we can deterministically deliver cbOldBase while rebuilt base is loading.
	baseEntered := make(chan struct{}, 1)
	releaseBase := make(chan struct{})
	realWS := a.workspace()
	a.ws = &spyGitBaseBackend{
		Backend: realWS,
		onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
			select {
			case baseEntered <- struct{}{}:
			default:
			}
			<-releaseBase
			return realWS.GitReadBaseContent(ctx, root, relPath)
		},
	}

	// Recover git status: starts fresh base load on the rebuilt gitUXState.
	a.git = savedGit
	a.onGitStatusUpdated(false)
	select {
	case <-baseEntered:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for rebuilt base fetch to start")
	}
	stNew := a.gitUX.gutterDocs[doc]
	if stNew == nil || !stNew.loading {
		t.Fatalf("expected fresh base load after recovery, got %+v", stNew)
	}

	// Deliver pre-reset base callback while rebuilt base is loading: must be ignored.
	cbOldBase()
	if !stNew.loading || stNew.baseLoaded {
		t.Fatalf("pre-reset base callback corrupted rebuilt state: loading=%v baseLoaded=%v", stNew.loading, stNew.baseLoaded)
	}

	// Complete rebuilt base load -> immediately launches rebuilt diff for v1; hold cbNewDiff.
	close(releaseBase)
	waitUpdates(t, a, func() bool {
		return !stNew.loading && stNew.baseLoaded && stNew.loadedBaseGen == stNew.baseGen
	})
	cbNewDiff := nextUpdate(t, a)
	assertNoPendingUpdates(t, a)
	if !stNew.computing || stNew.diffVersion != -1 {
		t.Fatalf("expected rebuilt diff in-flight before cbNewDiff: computing=%v diffVersion=%d", stNew.computing, stNew.diffVersion)
	}

	// Deliver pre-reset diff callback for the EXACT same (doc, buf, v1):
	// must NOT commit diff or clear computing on the rebuilt state.
	a.view().Set(doc.Buffer.LineStart(0), false)
	cbOldDiff()
	if !stNew.computing {
		t.Fatal("pre-reset diff callback cleared computing on rebuilt gitUXState")
	}
	if stNew.diffVersion != -1 || len(stNew.diff.Hunks) != 0 {
		t.Fatalf("pre-reset diff callback committed diff on rebuilt state: diffVersion=%d diff=%+v", stNew.diffVersion, stNew.diff)
	}

	// Deliver rebuilt diff callback: commits v1 diff cleanly without moving cursor; navigateGitChange then jumps to row 4.
	cbNewDiff()
	if stNew.computing || !stNew.isDiffCurrent(doc) || stNew.diffVersion != v1 {
		t.Fatalf("rebuilt diff did not complete cleanly: computing=%v diffVersion=%d want %d", stNew.computing, stNew.diffVersion, v1)
	}
	if stNew.diff.LineKind(4) != gitservice.GutterModified {
		t.Fatalf("unexpected rebuilt diff: %+v", stNew.diff)
	}
	if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
		t.Fatalf("rebuilt diff completion unexpectedly moved cursor to row %d", row)
	}
	a.navigateGitChange(1)
	if row, _ := doc.Buffer.Position(a.view().Head()); row != 4 {
		t.Fatalf("rebuilt navigateGitChange landed on row %d, want 4", row)
	}
}

func TestGitGutterBaseReadFailureBackoffAndRecovery(t *testing.T) {
	base := "row 0\nrow 1\nrow 2\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7\n"
	editedRow4 := "row 0\nrow 1\nrow 2\nrow 3\nrow 4 changed\nrow 5\nrow 6\nrow 7\n"

	t.Run("backoff_suppresses_per_frame_retry_and_recovers_after_deadline", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "fail_backoff.txt", base)
		if err := os.WriteFile(path, []byte(editedRow4), 0644); err != nil {
			t.Fatal(err)
		}
		refreshGitAndWait(t, a)

		realWS := a.workspace()
		var failReads atomic.Bool
		var readCalls atomic.Int32
		failReads.Store(true)
		a.ws = &spyGitBaseBackend{
			Backend: realWS,
			onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
				readCalls.Add(1)
				if failReads.Load() {
					return "", false, errors.New("transient git read failure")
				}
				return realWS.GitReadBaseContent(ctx, root, relPath)
			},
		}

		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		waitUpdates(t, a, func() bool {
			if a.gitUX == nil {
				return false
			}
			st := a.gitUX.gutterDocs[doc]
			return st != nil && !st.loading && !st.baseRetryAt.IsZero()
		})
		st := a.gitUX.gutterDocs[doc]
		if st.baseLoaded || readCalls.Load() != 1 {
			t.Fatalf("expected initial failure with 1 call, got baseLoaded=%v calls=%d", st.baseLoaded, readCalls.Load())
		}

		// Repeated render frames inside the backoff window must NOT re-spawn GitReadBaseContent.
		for i := 0; i < 5; i++ {
			_ = a.editorGitGutter(doc)
			a.draw()
		}
		if readCalls.Load() != 1 || st.loading {
			t.Fatalf("render retried base fetch during backoff: calls=%d loading=%v", readCalls.Load(), st.loading)
		}

		// After backoff expires under the EXACT same HEAD and indexStatus, render triggers a retry and recovers.
		failReads.Store(false)
		st.baseRetryAt = time.Now().Add(-time.Millisecond)
		_ = a.editorGitGutter(doc)
		if !st.loading {
			t.Fatal("expected base fetch retry after backoff deadline")
		}
		waitGutterDiffSettled(t, a, doc)
		if readCalls.Load() != 2 || !st.baseRetryAt.IsZero() {
			t.Fatalf("unexpected retry state: calls=%d baseRetryAt=%v", readCalls.Load(), st.baseRetryAt)
		}
		if got := a.editorGitGutter(doc); got.LineKind(4) != gitservice.GutterModified {
			t.Fatalf("expected recovered gutter diff on row 4, got %+v", got)
		}
		a.view().Set(doc.Buffer.LineStart(0), false)
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 4 {
			t.Fatalf("recovered navigateGitChange landed on row %d, want 4", row)
		}
	})

	t.Run("explicit_navigation_retries_under_same_git_state", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "fail_nav.txt", base)
		if err := os.WriteFile(path, []byte(editedRow4), 0644); err != nil {
			t.Fatal(err)
		}
		refreshGitAndWait(t, a)

		realWS := a.workspace()
		var failReads atomic.Bool
		var readCalls atomic.Int32
		failReads.Store(true)
		a.ws = &spyGitBaseBackend{
			Backend: realWS,
			onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
				readCalls.Add(1)
				if failReads.Load() {
					return "", false, errors.New("transient git read failure")
				}
				return realWS.GitReadBaseContent(ctx, root, relPath)
			},
		}

		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		waitUpdates(t, a, func() bool {
			if a.gitUX == nil {
				return false
			}
			st := a.gitUX.gutterDocs[doc]
			return st != nil && !st.loading && !st.baseRetryAt.IsZero()
		})
		st := a.gitUX.gutterDocs[doc]
		if readCalls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", readCalls.Load())
		}

		// Explicit navigation retries even inside backoff and prompts to try again without moving cursor.
		a.view().Set(doc.Buffer.LineStart(0), false)
		a.navigateGitChange(1)
		if !st.loading {
			t.Fatal("expected navigateGitChange to retry failed base fetch")
		}
		if a.message != "Loading Git changes… try again in a moment" {
			t.Fatalf("message = %q, want %q", a.message, "Loading Git changes… try again in a moment")
		}
		waitUpdates(t, a, func() bool { return !st.loading && !st.baseRetryAt.IsZero() })
		if readCalls.Load() != 2 {
			t.Fatalf("calls = %d, want 2", readCalls.Load())
		}
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("failed retry moved cursor to row %d", row)
		}

		// Render during backoff still does not trigger another fetch.
		_ = a.editorGitGutter(doc)
		if readCalls.Load() != 2 {
			t.Fatalf("render unexpectedly retried during backoff: calls=%d", readCalls.Load())
		}

		// Now transient failure clears under the EXACT same HEAD and indexStatus:
		// explicit navigation retries immediately, loads base and computes diff without jumping;
		// calling navigateGitChange again then jumps immediately to row 4.
		failReads.Store(false)
		a.navigateGitChange(1)
		if !st.loading {
			t.Fatal("expected second navigateGitChange to retry failed base fetch")
		}
		waitGutterDiffSettled(t, a, doc)
		if readCalls.Load() != 3 || !st.baseRetryAt.IsZero() {
			t.Fatalf("unexpected recovery state: calls=%d baseRetryAt=%v", readCalls.Load(), st.baseRetryAt)
		}
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("recovery completion unexpectedly moved cursor to row %d", row)
		}
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 4 {
			t.Fatalf("navigateGitChange after recovery landed on row %d, want 4", row)
		}
	})

	t.Run("base_refresh_failure_recovers_under_same_head", func(t *testing.T) {
		a := gitTestWorkspace(t)
		baseV2 := "row 0\nrow 1\nrow 2\nrow 3\nrow 4 changed\nrow 5\nrow 6 upstream\nrow 7\n"
		path := setupCommittedGutterFile(t, a, "fail_refresh.txt", base)
		refreshGitAndWait(t, a)
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		// Settle B1 diff (row 4 modified).
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: editedRow4}})
		due, ok := a.gitUX.gutterDue[doc]
		if !ok {
			t.Fatal("expected debounce deadline")
		}
		a.runScheduledGitUX(due)
		waitGutterDiffSettled(t, a, doc)

		// Commit B2 (agrees on row 4, differs on row 6), but fail the first B2 base read.
		realWS := a.workspace()
		var failReads atomic.Bool
		var readCalls atomic.Int32
		failReads.Store(true)
		a.ws = &spyGitBaseBackend{
			Backend: realWS,
			onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
				readCalls.Add(1)
				if failReads.Load() {
					return "", false, errors.New("transient refresh failure")
				}
				return realWS.GitReadBaseContent(ctx, root, relPath)
			},
		}

		newHead := commitGutterFileUpdate(t, a, "fail_refresh.txt", baseV2)
		a.git.Head = newHead
		a.onGitStatusUpdated(true)
		waitUpdates(t, a, func() bool { return !st.loading && !st.baseRetryAt.IsZero() })

		// Render keeps last completed markers without spamming retries during backoff.
		if got := a.editorGitGutter(doc); got.LineKind(4) != gitservice.GutterModified {
			t.Fatalf("expected last completed markers preserved after refresh failure, got %+v", got)
		}
		if readCalls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", readCalls.Load())
		}

		// Recovery under the same HEAD via explicit navigation retries B2 without jumping to stale B1 row 4;
		// once B2 diff settles, calling navigateGitChange again jumps to B2 row 6.
		failReads.Store(false)
		a.view().Set(doc.Buffer.LineStart(0), false)
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("navigateGitChange jumped to stale B1 row %d before B2 retry completed", row)
		}
		if a.message != "Loading Git changes… try again in a moment" {
			t.Fatalf("message = %q, want %q", a.message, "Loading Git changes… try again in a moment")
		}
		waitGutterDiffSettled(t, a, doc)
		if readCalls.Load() != 2 || st.diff.LineKind(4) != gitservice.GutterNone || st.diff.LineKind(6) != gitservice.GutterModified {
			t.Fatalf("unexpected B2 recovery diff: calls=%d diff=%+v", readCalls.Load(), st.diff)
		}
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("B2 recovery completion unexpectedly moved cursor to row %d", row)
		}
		a.navigateGitChange(1)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 6 {
			t.Fatalf("follow-up navigateGitChange landed on row %d, want B2 row 6", row)
		}
	})
}

func TestNavigateGitChangeAsyncAndCancellation(t *testing.T) {
	base := "row 0\nrow 1\nrow 2\nrow 3\nrow 4\nrow 5\nrow 6\nrow 7\nrow 8\nrow 9\n"
	editedTwoHunks := "row 0\nrow 1\nrow 2\nrow 3\nrow 4 changed\nrow 5\nrow 6\nrow 7\nrow 8 changed\nrow 9\n"

	t.Run("stale_diff_computes_async_without_jumping_and_fresh_diff_jumps_immediately", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "nav.txt", base)
		refreshGitAndWait(t, a)
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: editedTwoHunks}})
		a.view().Set(doc.Buffer.LineStart(0), false)

		// Diff is stale: navigateGitChange starts async diff and prompts to try again without jumping.
		a.execute("git.nextChange")
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("navigateGitChange jumped synchronously on stale diff to row %d, want 0", row)
		}
		if a.message != "Computing Git changes… try again in a moment" {
			t.Fatalf("message = %q, want %q", a.message, "Computing Git changes… try again in a moment")
		}
		if !st.computing {
			t.Fatal("expected stale navigateGitChange to launch async diff")
		}

		// Background diff completion updates state but does NOT move the cursor.
		waitGutterDiffSettled(t, a, doc)
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 0 {
			t.Fatalf("background diff completion unexpectedly moved cursor to row %d, want 0", row)
		}

		// Now diff is current: calling navigateGitChange jumps immediately without spawning a new diff.
		seqBefore := st.diffSeq
		a.execute("git.nextChange")
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 4 {
			t.Fatalf("first fresh navigateGitChange landed on row %d, want 4", row)
		}
		if st.diffSeq != seqBefore || st.computing {
			t.Fatalf("fresh navigateGitChange unexpectedly spawned async diff: seq %d->%d computing=%v", seqBefore, st.diffSeq, st.computing)
		}
		if !strings.Contains(a.message, "Git change 1/2") {
			t.Fatalf("unexpected jump notification: %q", a.message)
		}

		a.execute("git.nextChange")
		if row, _ := doc.Buffer.Position(a.view().Head()); row != 8 {
			t.Fatalf("second fresh navigateGitChange landed on row %d, want 8", row)
		}
		if !strings.Contains(a.message, "Git change 2/2") {
			t.Fatalf("unexpected second jump notification: %q", a.message)
		}
	})

	t.Run("switched_document_while_computing_does_not_jump", func(t *testing.T) {
		a := gitTestWorkspace(t)
		pathA := setupCommittedGutterFile(t, a, "a.txt", base)
		pathB := setupCommittedGutterFile(t, a, "b.txt", base)
		refreshGitAndWait(t, a)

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
		if stA := a.gitUX.gutterDocs[docA]; stA == nil || !stA.isDiffCurrent(docA) {
			t.Fatalf("expected open docA diff to still update in background, got %+v", stA)
		}
	})

	t.Run("oversized_file_clears_diff_without_computing", func(t *testing.T) {
		a := gitTestWorkspace(t)
		path := setupCommittedGutterFile(t, a, "huge.txt", base)
		refreshGitAndWait(t, a)
		if err := a.open(path); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		st := waitGutterDiffSettled(t, a, doc)

		// First produce a non-empty diff using the saved debounce deadline.
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: editedTwoHunks}})
		due, ok := a.gitUX.gutterDue[doc]
		if !ok {
			t.Fatal("expected debounce deadline")
		}
		a.runScheduledGitUX(due)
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
		if st.computing {
			t.Fatal("oversized navigateGitChange should not schedule async diff")
		}
	})
}

func TestGitGutterRejectsResultsAfterRename(t *testing.T) {
	t.Run("diff_callback_rejected_after_in_place_rename", func(t *testing.T) {
		a := gitTestWorkspace(t)
		oldPath := setupCommittedGutterFile(t, a, "old_name.txt", "a\nb\nc\n")
		newPath := setupCommittedGutterFile(t, a, "new_name.txt", "x\ny\nz\n")
		refreshGitAndWait(t, a)

		if err := a.open(oldPath); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		stOld := waitGutterDiffSettled(t, a, doc)
		v0 := stOld.diffVersion

		// Edit doc and launch background diff for old_name.txt, holding its callback.
		a.apply([]text.Edit{{Start: 0, End: doc.Buffer.Len(), Text: "a modified\nb\nc\n"}})
		due, ok := a.gitUX.gutterDue[doc]
		if !ok {
			t.Fatal("expected debounce deadline")
		}
		a.runScheduledGitUX(due)
		cbOldDiff := nextUpdate(t, a)
		assertNoPendingUpdates(t, a)

		// Simulate File: Rename… rewriting doc.Path in place to another path in the same repo.
		doc.Path = newPath

		// Delivering old path's diff callback must reject it without committing diffVersion/diff.
		cbOldDiff()
		if stOld.computing {
			t.Fatal("expected computing cleared after rejected diff callback")
		}
		if stOld.diffVersion != v0 || len(stOld.diff.Hunks) != 0 {
			t.Fatalf("renamed doc unexpectedly committed old-path diff: diffVersion=%d (want %d) diff=%+v", stOld.diffVersion, v0, stOld.diff)
		}

		// Subsequent ensureGitGutter detects the new path and starts a fresh base load for new_name.txt.
		stNew := a.ensureGitGutter(doc)
		if stNew == nil || stNew == stOld {
			t.Fatalf("expected ensureGitGutter to allocate fresh state for renamed path, got %v", stNew)
		}
		if stNew.relPath != "new_name.txt" || !stNew.loading {
			t.Fatalf("expected base load for new_name.txt, got relPath=%q loading=%v", stNew.relPath, stNew.loading)
		}
		waitGutterDiffSettled(t, a, doc)
		if stNew.relPath != "new_name.txt" || !stNew.baseLoaded || stNew.diff.LineKind(0) != gitservice.GutterModified || stNew.diff.LineKind(2) != gitservice.GutterModified {
			t.Fatalf("expected diff against new_name.txt base, got relPath=%q diff=%+v", stNew.relPath, stNew.diff)
		}
	})

	t.Run("base_callback_rejected_after_in_place_rename", func(t *testing.T) {
		a := gitTestWorkspace(t)
		oldPath := setupCommittedGutterFile(t, a, "old_base.txt", "a\nb\nc\n")
		newPath := setupCommittedGutterFile(t, a, "new_base.txt", "x\ny\nz\n")
		refreshGitAndWait(t, a)

		baseEntered := make(chan struct{}, 1)
		releaseBase := make(chan struct{})
		realWS := a.workspace()
		a.ws = &spyGitBaseBackend{
			Backend: realWS,
			onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
				if relPath == "old_base.txt" {
					select {
					case baseEntered <- struct{}{}:
					default:
					}
					<-releaseBase
				}
				return realWS.GitReadBaseContent(ctx, root, relPath)
			},
		}

		if err := a.open(oldPath); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		select {
		case <-baseEntered:
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for old_base.txt GitReadBaseContent")
		}
		stOld := a.gitUX.gutterDocs[doc]
		if stOld == nil || stOld.relPath != "old_base.txt" || !stOld.loading {
			t.Fatalf("expected loading state for old_base.txt, got %+v", stOld)
		}

		// Release old_base.txt read and hold its callback before running it.
		close(releaseBase)
		cbOldBase := nextUpdate(t, a)
		assertNoPendingUpdates(t, a)

		// Rename doc.Path in place to new_base.txt before cbOldBase runs.
		doc.Path = newPath

		// Delivering old_base.txt callback must reject it without marking baseLoaded.
		cbOldBase()
		if stOld.baseLoaded || stOld.loadedBaseGen != 0 || len(stOld.baseLines) != 0 {
			t.Fatalf("renamed doc unexpectedly committed old-path base: baseLoaded=%v loadedBaseGen=%d baseLines=%v", stOld.baseLoaded, stOld.loadedBaseGen, stOld.baseLines)
		}

		// ensureGitGutter now starts a fresh base load for new_base.txt and settles cleanly.
		stNew := a.ensureGitGutter(doc)
		if stNew == nil || stNew == stOld || stNew.relPath != "new_base.txt" || !stNew.loading {
			t.Fatalf("expected fresh base load for new_base.txt, got %+v", stNew)
		}
		waitGutterDiffSettled(t, a, doc)
		if stNew.relPath != "new_base.txt" || !stNew.baseLoaded || stNew.diff.LineKind(0) != gitservice.GutterModified {
			t.Fatalf("expected diff against new_base.txt base, got relPath=%q baseLoaded=%v diff=%+v", stNew.relPath, stNew.baseLoaded, stNew.diff)
		}
	})

	t.Run("rename_away_and_back_while_loading_reloads", func(t *testing.T) {
		a := gitTestWorkspace(t)
		pathA := setupCommittedGutterFile(t, a, "a.txt", "a\nb\nc\n")
		pathB := setupCommittedGutterFile(t, a, "b.txt", "x\ny\nz\n")
		refreshGitAndWait(t, a)
		entered := make(chan struct{}, 4)
		release := make(chan struct{})
		var holdFirst atomic.Bool
		holdFirst.Store(true)
		realWS := a.workspace()
		a.ws = &spyGitBaseBackend{
			Backend: realWS,
			onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
				if holdFirst.CompareAndSwap(true, false) {
					entered <- struct{}{}
					<-release
				}
				return realWS.GitReadBaseContent(ctx, root, relPath)
			},
		}
		if err := a.open(pathA); err != nil {
			t.Fatal(err)
		}
		doc := a.view().Doc
		select {
		case <-entered:
		case <-time.After(4 * time.Second):
			t.Fatal("base read did not start")
		}
		close(release)
		cb := nextUpdate(t, a)
		// Rename A -> B, deliver A's base callback, then rename back to A before
		// any ensureGitGutter rebuilds the state.
		doc.Path = pathB
		cb()
		doc.Path = pathA
		st := a.ensureGitGutter(doc)
		if st == nil || !st.loading {
			t.Fatalf("expected a fresh base load after renaming back, got %+v", st)
		}
		waitGutterDiffSettled(t, a, doc)
		if st = a.gitUX.gutterDocs[doc]; st == nil || !st.baseLoaded || st.relPath != "a.txt" {
			t.Fatalf("gutter stuck after renaming back: %+v", st)
		}
	})
}

func TestGitGutterBaseRetryRunsFromSchedulerWhileIdle(t *testing.T) {
	base := "row 0\nrow 1\nrow 2\nrow 3\nrow 4\n"
	edited := "row 0\nrow 1\nrow 2\nrow 3 changed\nrow 4\n"
	a := gitTestWorkspace(t)
	path := setupCommittedGutterFile(t, a, "idle_retry.txt", base)
	if err := os.WriteFile(path, []byte(edited), 0644); err != nil {
		t.Fatal(err)
	}
	refreshGitAndWait(t, a)
	realWS := a.workspace()
	var fail atomic.Bool
	var calls atomic.Int32
	fail.Store(true)
	a.ws = &spyGitBaseBackend{
		Backend: realWS,
		onReadBase: func(ctx context.Context, root, relPath string) (string, bool, error) {
			calls.Add(1)
			if fail.Load() {
				return "", false, errors.New("transient git read failure")
			}
			return realWS.GitReadBaseContent(ctx, root, relPath)
		},
	}
	if err := a.open(path); err != nil {
		t.Fatal(err)
	}
	doc := a.view().Doc
	waitUpdates(t, a, func() bool {
		if a.gitUX == nil {
			return false
		}
		st := a.gitUX.gutterDocs[doc]
		return st != nil && !st.loading && !st.baseRetryAt.IsZero()
	})
	st := a.gitUX.gutterDocs[doc]
	retryAt := st.baseRetryAt
	// The scheduler must wake for the retry even when nothing redraws.
	if wake := a.nextGitUXWake(time.Now()); wake.IsZero() || wake.After(retryAt) {
		t.Fatalf("nextGitUXWake = %v, want <= retry deadline %v", wake, retryAt)
	}
	a.runScheduledGitUX(retryAt.Add(-time.Millisecond))
	if calls.Load() != 1 || st.loading {
		t.Fatalf("scheduler retried before the deadline: calls=%d", calls.Load())
	}
	fail.Store(false)
	// Fire at the deadline without calling editorGitGutter or draw.
	for time.Now().Before(retryAt) {
		time.Sleep(10 * time.Millisecond)
	}
	a.runScheduledGitUX(time.Now())
	if cur := a.gitUX.gutterDocs[doc]; cur == nil || !cur.loading {
		t.Fatal("scheduler did not start a base read retry")
	}
	waitGutterDiffSettled(t, a, doc)
	st = a.gitUX.gutterDocs[doc]
	if calls.Load() != 2 {
		t.Fatalf("base read calls = %d, want 2", calls.Load())
	}
	if !st.baseLoaded || !st.baseRetryAt.IsZero() {
		t.Fatalf("base not recovered: loaded=%v retryAt=%v", st.baseLoaded, st.baseRetryAt)
	}
}
