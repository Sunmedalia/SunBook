package harness

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Semantic loop guardrail thresholds. With no hard per-turn step cap (Pi-style
// unbounded loop), these detectors are what stop a model from spinning.
const (
	doomWindow       = 24 // sliding window of recent calls / failures
	doomNudgeAt      = 3  // inject a strategy-shift hint
	doomHaltAt       = 5  // halt the turn and escalate to the user
	doomMinPeriod    = 2
	doomMaxPeriod    = 4
	doomCycleNudgeAt = 3 // consecutive repetitions of an exact call cycle
	doomCycleHaltAt  = 5

	// Single-turn full (Stage-2 / emergency) compaction thrash guard.
	compactThrashNudgeAt = 3
	compactThrashHaltAt  = 5
)

// DoomLoopDetector tracks semantic no-progress patterns so the harness can
// inject strategy-shift nudges or halt runaway loops. It runs three
// low-false-positive tracks:
//
//   - A: the same failure pattern on the same tool target keeps recurring, even
//     when unrelated calls in between succeed (e.g. edit OK → same test failure).
//     Only a success on the same tool+target clears it.
//   - B: the exact same call repeats within one mutation epoch, i.e. with no
//     successful workspace mutation in between (pure read-only spinning).
//   - C: an exact short cycle of calls (period 2–4, e.g. A,B,A,B,…) repeats.
type DoomLoopDetector struct {
	failures []doomFailure // track A
	epoch    int           // track B: bumped on every successful mutation
	calls    []doomCall    // tracks B and C
	nudged   map[string]bool
}

type doomFailure struct {
	target string
	sig    string
}

type doomCall struct {
	sig   string
	epoch int
}

// Reset clears all state (e.g. after the user steers the agent in a new direction).
func (d *DoomLoopDetector) Reset() {
	*d = DoomLoopDetector{}
}

// NoteContextChanged starts a new epoch after context compaction: tool outputs
// the model saw earlier may have been pruned, so re-reading is legitimate.
func (d *DoomLoopDetector) NoteContextChanged() {
	d.epoch++
}

// Observe records one tool outcome using conservative defaults (treated as a
// non-read-only call that did not mutate the workspace). Prefer ObserveCall.
func (d *DoomLoopDetector) Observe(toolName string, rawArgs json.RawMessage, isError bool, errText string) (nudge string, halt bool) {
	return d.ObserveCall(toolName, rawArgs, true, false, isError, errText)
}

// ObserveCall records one tool outcome and returns:
//   - nudge: non-empty guidance to append to the tool result
//   - halt:  true when the pattern persisted long enough to escalate to the user
//
// readOnly reports whether the tool is read-only; mutated reports whether the
// call changed workspace files (diffs). A successful non-read-only or mutating
// call advances the mutation epoch.
func (d *DoomLoopDetector) ObserveCall(toolName string, rawArgs json.RawMessage, readOnly, mutated, isError bool, errText string) (nudge string, halt bool) {
	if d.nudged == nil {
		d.nudged = map[string]bool{}
	}
	target := toolName + "|" + extractTarget(rawArgs)
	callSig := toolName + "|" + canonicalArgs(rawArgs)

	if !isError && (!readOnly || mutated) {
		d.epoch++
	}

	// Track B/C bookkeeping.
	d.calls = append(d.calls, doomCall{sig: callSig, epoch: d.epoch})
	if len(d.calls) > doomWindow {
		d.calls = d.calls[len(d.calls)-doomWindow:]
	}

	var best struct {
		msg   string
		halt  bool
		key   string
		score int
	}
	consider := func(key, msg string, h bool, score int) {
		if h && !best.halt || score > best.score && h == best.halt {
			best.msg, best.halt, best.key, best.score = msg, h, key, score
		}
	}

	// Track A: persistent failure pattern on this target.
	if isError {
		sig := failureSignature(toolName, rawArgs, errText)
		d.failures = append(d.failures, doomFailure{target: target, sig: sig})
		if len(d.failures) > doomWindow {
			d.failures = d.failures[len(d.failures)-doomWindow:]
		}
		count := 0
		for _, f := range d.failures {
			if f.sig == sig {
				count++
			}
		}
		if count >= doomHaltAt {
			consider("A:"+sig, fmt.Sprintf("Harness guardrail: tool %q failed %d times with the same error pattern; halting turn for user guidance.", toolName, count), true, count)
		} else if count >= doomNudgeAt {
			consider("A:"+sig, fmt.Sprintf("Harness hint: %q has failed %d times with the same error. Stop repeating the same approach; re-read the target file or inspect diagnostics/context before trying something different.", toolName, count), false, count)
		}
	} else {
		// Success on the same tool+target clears its failure history.
		kept := d.failures[:0]
		for _, f := range d.failures {
			if f.target != target {
				kept = append(kept, f)
			}
		}
		d.failures = kept
	}

	// Track B: identical read-only call repeated within the same mutation epoch.
	// Non-read-only calls may have side effects (and repeated failures are
	// already covered by track A), so only pure reads count here.
	same := 0
	if readOnly {
		for _, c := range d.calls {
			if c.sig == callSig && c.epoch == d.epoch {
				same++
			}
		}
	}
	if same >= doomHaltAt {
		consider("B:"+callSig, fmt.Sprintf("Harness guardrail: %q was called %d times with identical arguments and no workspace change in between; halting turn for user guidance.", toolName, same), true, same)
	} else if same >= doomNudgeAt {
		consider("B:"+callSig, fmt.Sprintf("Harness hint: you have called %q %d times with identical arguments and nothing changed in between. You already have this result; use it, or try a different approach.", toolName, same), false, same)
	}

	// Track C: exact short cycle (A,B,A,B,…) repeating at the tail.
	if period, reps := detectCycle(d.calls); period > 0 {
		key := fmt.Sprintf("C:%d:%s", period, cycleKey(d.calls, period))
		if reps >= doomCycleHaltAt {
			consider(key, fmt.Sprintf("Harness guardrail: the same sequence of %d tool calls has repeated %d times without progress; halting turn for user guidance.", period, reps), true, reps)
		} else if reps >= doomCycleNudgeAt {
			consider(key, fmt.Sprintf("Harness hint: the same sequence of %d tool calls has repeated %d times. You appear to be going in circles; step back, summarize what you learned, and change strategy.", period, reps), false, reps)
		}
	}

	if best.msg == "" {
		return "", false
	}
	if best.halt {
		return best.msg, true
	}
	// Throttle soft nudges: emit each distinct pattern's hint only once.
	if d.nudged[best.key] {
		return "", false
	}
	d.nudged[best.key] = true
	return best.msg, false
}

// detectCycle returns the smallest period p in [doomMinPeriod, doomMaxPeriod]
// whose exact call sequence repeats consecutively at the tail of calls (at
// least doomCycleNudgeAt times), together with the repetition count.
func detectCycle(calls []doomCall) (period, reps int) {
	n := len(calls)
	for p := doomMinPeriod; p <= doomMaxPeriod; p++ {
		if n < p*doomCycleNudgeAt {
			continue
		}
		// A "cycle" made of one repeated call is track B's job.
		distinct := false
		for i := n - p + 1; i < n; i++ {
			if calls[i].sig != calls[n-p].sig {
				distinct = true
				break
			}
		}
		if !distinct {
			continue
		}
		r := 1
		for start := n - 2*p; start >= 0; start -= p {
			match := true
			for k := 0; k < p; k++ {
				if calls[start+k].sig != calls[n-p+k].sig {
					match = false
					break
				}
			}
			if !match {
				break
			}
			r++
		}
		if r >= doomCycleNudgeAt {
			return p, r
		}
	}
	return 0, 0
}

// cycleKey identifies a cycle independent of rotation (A,B and B,A are the same
// loop) so its soft nudge is emitted once rather than once per phase.
func cycleKey(calls []doomCall, p int) string {
	parts := make([]string, 0, p)
	for _, c := range calls[len(calls)-p:] {
		parts = append(parts, c.sig)
	}
	sort.Strings(parts)
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:8])
}

func extractTarget(rawArgs json.RawMessage) string {
	if len(rawArgs) == 0 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(rawArgs, &obj) != nil {
		return ""
	}
	for _, k := range []string{"path", "command", "query", "action"} {
		if v, ok := obj[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// canonicalArgs normalizes JSON arguments (key order, whitespace) so formatting
// differences do not hide identical calls.
func canonicalArgs(rawArgs json.RawMessage) string {
	trimmed := bytes.TrimSpace(rawArgs)
	if len(trimmed) == 0 {
		return ""
	}
	var v any
	if json.Unmarshal(trimmed, &v) != nil {
		return string(trimmed)
	}
	out, err := json.Marshal(v) // encoding/json sorts map keys
	if err != nil {
		return string(trimmed)
	}
	return string(out)
}

var (
	volatileDurationRe  = regexp.MustCompile(`\b\d+(\.\d+)?\s?(ns|µs|us|ms|s|m)\b`)
	volatileTimestampRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?`)
	volatileClockRe     = regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}(\.\d+)?\b`)
	volatileAddrRe      = regexp.MustCompile(`0x[0-9a-fA-F]{6,}`)
	// Random temp-dir / build-dir suffixes (go-build1234567890, TestFoo1370851592).
	volatileLongNumRe = regexp.MustCompile(`\d{8,}`)
	commandExitRe     = regexp.MustCompile(`^Exit code: (-?\d+)`)
)

// normalizeErrLine strips volatile fragments (durations, timestamps, addresses,
// temp-dir suffixes, pids) so the same failure is recognized across runs,
// while keeping paths, line numbers, test names, and assertion text intact.
func normalizeErrLine(s string) string {
	s = volatileTimestampRe.ReplaceAllString(s, "<ts>")
	s = volatileClockRe.ReplaceAllString(s, "<ts>")
	s = volatileDurationRe.ReplaceAllString(s, "<dur>")
	s = volatileAddrRe.ReplaceAllString(s, "<addr>")
	s = volatileLongNumRe.ReplaceAllString(s, "<n>")
	return s
}

// maxFailureBodyBytes bounds how much normalized diagnostic text is hashed.
const maxFailureBodyBytes = 8 * 1024

// failureDiagnostic extracts the substance of a failed tool result: the exit
// status and the actual diagnostic output. Tool wrappers put metadata first
// (run_command starts with "Command: …" / "Exit code: …"), so hashing only the
// first line would make every failure of the same command look identical even
// while the agent is fixing different tests.
func failureDiagnostic(errText string) string {
	text := strings.ReplaceAll(errText, "\r\n", "\n")
	var exit string
	var body []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "Command: "), trimmed == "Output:", trimmed == "":
			continue
		case commandExitRe.MatchString(trimmed):
			exit = "exit " + commandExitRe.FindStringSubmatch(trimmed)[1]
			if strings.Contains(trimmed, "TIMED OUT") {
				exit += " timeout"
			}
			continue
		}
		body = append(body, normalizeErrLine(trimmed))
	}
	joined := strings.Join(body, "\n")
	if len(joined) > maxFailureBodyBytes {
		// Failures are usually reported at the end of the output.
		joined = joined[len(joined)-maxFailureBodyBytes:]
	}
	return exit + "\n" + joined
}

func failureSignature(toolName string, rawArgs json.RawMessage, errText string) string {
	// Hash toolName + target + exit status + normalized diagnostic body.
	target := extractTarget(rawArgs)
	h := sha256.Sum256([]byte(toolName + "|" + target + "|" + failureDiagnostic(errText)))
	return hex.EncodeToString(h[:8])
}
