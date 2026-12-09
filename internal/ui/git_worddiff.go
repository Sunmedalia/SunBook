package ui

import (
	"github.com/gdamore/tcell/v3"
	"sunbook/internal/review"
)

// byteSpan aliases review.ByteSpan so git_compare and agent_review share the exact
// same intra-line word-diff engine and span representation.
type byteSpan = review.ByteSpan

func populateComparisonWordDiffs(rows []comparisonRow) {
	for i := range rows {
		if rows[i].Removed && rows[i].Added {
			rows[i].OldDiff, rows[i].NewDiff = computeWordDiffSpans(rows[i].Old, rows[i].New)
		}
	}
}

func computeWordDiffSpans(oldLine, newLine string) ([]byteSpan, []byteSpan) {
	return review.ComputeWordDiffSpans(oldLine, newLine)
}

// comparisonWordDiffStyle intensifies changed substrings inside a paired diff
// line while keeping syntax foreground legible and obeying terminal-default mode.
func (a *App) comparisonWordDiffStyle(style tcell.Style, changeColor tcell.Color) tcell.Style {
	if a.usesTerminalPalette() {
		return style.Reverse(true)
	}
	strength := int32(34)
	if lightBackground(a.base.GetBackground()) {
		strength = 28
	}
	return style.Background(mix(a.base.GetBackground(), changeColor, strength))
}
