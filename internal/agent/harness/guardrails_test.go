package harness

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func args(t *testing.T, v map[string]any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDoomTrackAFailurePersistsAcrossUnrelatedSuccess(t *testing.T) {
	d := &DoomLoopDetector{}
	testArgs := args(t, map[string]any{"command": "go test ./..."})
	var nudges, halts int
	for i := 1; i <= 5; i++ {
		// A successful, distinct edit in between must not clear the test failure history.
		if n, h := d.ObserveCall("edit_file", args(t, map[string]any{"path": "a.go", "new": fmt.Sprint(i)}), false, true, false, ""); n != "" || h {
			t.Fatalf("edit %d unexpectedly flagged: %q %v", i, n, h)
		}
		n, h := d.ObserveCall("run_command", testArgs, false, false, true, fmt.Sprintf("--- FAIL: TestMul (0.0%ds)\nexpected 6 got 5", i))
		if n != "" {
			nudges++
		}
		if h {
			halts++
			if i != 5 {
				t.Fatalf("halted too early at failure %d", i)
			}
		}
		if i == 3 && n == "" {
			t.Fatalf("expected nudge at 3rd identical failure (durations must be normalized)")
		}
	}
	if nudges != 2 || halts != 1 { // one soft nudge at 3, halt at 5 (4th is throttled)
		t.Fatalf("nudges=%d halts=%d, want 2/1", nudges, halts)
	}

	// Success on the same tool+target clears its failure history.
	d2 := &DoomLoopDetector{}
	for i := 0; i < 2; i++ {
		d2.ObserveCall("run_command", testArgs, false, false, true, "FAIL")
	}
	d2.ObserveCall("run_command", testArgs, false, false, false, "ok")
	for i := 0; i < 2; i++ {
		if n, h := d2.ObserveCall("run_command", testArgs, false, false, true, "FAIL"); n != "" || h {
			t.Fatalf("failure history should reset after same-target success: %q %v", n, h)
		}
	}
}

func TestDoomTrackBReadOnlySpinAndMutationEpochReset(t *testing.T) {
	read := args(t, map[string]any{"path": "a.go"})
	d := &DoomLoopDetector{}
	var gotNudge, gotHalt bool
	for i := 1; i <= 5; i++ {
		n, h := d.ObserveCall("read_file", read, true, false, false, "")
		if i < 3 && n != "" {
			t.Fatalf("premature nudge at call %d", i)
		}
		if i == 3 && n != "" {
			gotNudge = true
		}
		if h {
			gotHalt = i == 5
		}
	}
	if !gotNudge || !gotHalt {
		t.Fatalf("expected nudge at 3 and halt at 5 (nudge=%v halt=%v)", gotNudge, gotHalt)
	}

	// Re-reading after a successful edit is new information: never flagged.
	d2 := &DoomLoopDetector{}
	for round := 0; round < 6; round++ {
		for i := 0; i < 2; i++ {
			if n, h := d2.ObserveCall("read_file", read, true, false, false, ""); n != "" || h {
				t.Fatalf("round %d: read after edit flagged: %q", round, n)
			}
		}
		d2.ObserveCall("edit_file", args(t, map[string]any{"path": "a.go", "n": round}), false, true, false, "")
	}

	// Key order / whitespace differences are the same call.
	d3 := &DoomLoopDetector{}
	d3.ObserveCall("search_files", json.RawMessage(`{"query":"x","path":"."}`), true, false, false, "")
	d3.ObserveCall("search_files", json.RawMessage(`{ "path": ".", "query": "x" }`), true, false, false, "")
	if n, _ := d3.ObserveCall("search_files", json.RawMessage(`{"path":".","query":"x"}`), true, false, false, ""); n == "" {
		t.Fatalf("canonicalized identical calls should be detected")
	}
}

func TestDoomTrackCExactCycleAndNoFalsePositiveForTDD(t *testing.T) {
	e1 := args(t, map[string]any{"path": "a.go", "old_string": "a+b", "new_string": "a*b"})
	e2 := args(t, map[string]any{"path": "a.go", "old_string": "a*b", "new_string": "a+b"})
	test := args(t, map[string]any{"command": "go test ./..."})
	d := &DoomLoopDetector{}
	var nudgeAt, haltAt int
	call := 0
	for rep := 1; rep <= 5 && haltAt == 0; rep++ {
		for _, c := range []json.RawMessage{e1, test, e2, test} {
			call++
			name := "run_command"
			if strings.Contains(string(c), "old_string") {
				name = "edit_file"
			}
			n, h := d.ObserveCall(name, c, false, name == "edit_file", false, "")
			if n != "" && nudgeAt == 0 && !h {
				nudgeAt = call
			}
			if h {
				haltAt = call
				break
			}
		}
	}
	if nudgeAt != 12 || haltAt != 20 {
		t.Fatalf("cycle nudge/halt at calls %d/%d, want 12/20", nudgeAt, haltAt)
	}

	// Normal TDD: distinct edits between test runs never form an exact cycle.
	d2 := &DoomLoopDetector{}
	for i := 0; i < 15; i++ {
		if n, h := d2.ObserveCall("edit_file", args(t, map[string]any{"path": "a.go", "try": i}), false, true, false, ""); n != "" || h {
			t.Fatalf("TDD edit %d flagged: %q", i, n)
		}
		if n, h := d2.ObserveCall("run_command", test, false, false, false, ""); n != "" || h {
			t.Fatalf("TDD test %d flagged: %q", i, n)
		}
	}
}

func TestDoomResetAndLegacyObserve(t *testing.T) {
	d := &DoomLoopDetector{}
	a := args(t, map[string]any{"path": "missing.go"})
	for i := 0; i < 4; i++ {
		d.Observe("read_file", a, true, "no such file")
	}
	d.Reset()
	if n, h := d.Observe("read_file", a, true, "no such file"); n != "" || h {
		t.Fatalf("Reset should clear state, got %q %v", n, h)
	}
}

func TestNormalizeErrLineKeepsSubstance(t *testing.T) {
	a := normalizeErrLine("--- FAIL: TestX (0.01s) at 2026-12-10T08:00:01Z main_test.go:42")
	b := normalizeErrLine("--- FAIL: TestX (0.37s) at 2026-12-10T09:13:44Z main_test.go:42")
	if a != b {
		t.Fatalf("volatile fragments not normalized:\n%q\n%q", a, b)
	}
	if !strings.Contains(a, "main_test.go:42") || !strings.Contains(a, "TestX") {
		t.Fatalf("substantive content lost: %q", a)
	}
	if normalizeErrLine("main_test.go:42") == normalizeErrLine("main_test.go:43") {
		t.Fatalf("line numbers must remain significant")
	}
}
