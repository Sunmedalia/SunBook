package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// DoomLoopDetector tracks repeated identical failing tool invocations so the
// harness can inject strategy-shift nudges or halt runaway retry loops.
type DoomLoopDetector struct {
	recent []string
}

// Observe records one tool outcome and returns:
//   - nudge: non-empty guidance to append when 3 repeated failures occur
//   - halt:  true when 5 repeated failures occur (escalate to user)
func (d *DoomLoopDetector) Observe(toolName string, rawArgs json.RawMessage, isError bool, errText string) (nudge string, halt bool) {
	if !isError {
		// Any successful mutation or progress resets streak pressure.
		d.recent = d.recent[:0]
		return "", false
	}
	sig := failureSignature(toolName, rawArgs, errText)
	d.recent = append(d.recent, sig)
	if len(d.recent) > 12 {
		d.recent = d.recent[len(d.recent)-12:]
	}
	count := 0
	for _, s := range d.recent {
		if s == sig {
			count++
		}
	}
	if count >= 5 {
		return fmt.Sprintf("Harness guardrail: tool %q failed %d times with the same error pattern; halting turn for user guidance.", toolName, count), true
	}
	if count == 3 {
		return fmt.Sprintf("Harness hint: %q has failed %d times with the same error. Stop repeating the same call; re-read the target file or inspect diagnostics/context before trying a different approach.", toolName, count), false
	}
	return "", false
}

func failureSignature(toolName string, rawArgs json.RawMessage, errText string) string {
	// Hash toolName + normalized target path/command + first 120 chars of error.
	target := ""
	if len(rawArgs) > 0 {
		var obj map[string]any
		if json.Unmarshal(rawArgs, &obj) == nil {
			for _, k := range []string{"path", "command", "query", "action"} {
				if v, ok := obj[k].(string); ok && v != "" {
					target = v
					break
				}
			}
		}
	}
	firstLine, _, _ := strings.Cut(strings.TrimSpace(errText), "\n")
	if len(firstLine) > 120 {
		firstLine = firstLine[:120]
	}
	h := sha256.Sum256([]byte(toolName + "|" + target + "|" + firstLine))
	return hex.EncodeToString(h[:8])
}
