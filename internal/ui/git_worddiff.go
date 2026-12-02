package ui

import (
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"
)

const (
	maxWordDiffBytes = 2048
	maxWordDiffCells = 65536
)

// byteSpan marks a half-open [Start, End) byte range within a single line.
type byteSpan struct {
	Start, End int
}

type wordDiffToken struct {
	start, end int
	text       string
	ws         bool
}

func populateComparisonWordDiffs(rows []comparisonRow) {
	for i := range rows {
		if rows[i].Removed && rows[i].Added {
			rows[i].OldDiff, rows[i].NewDiff = computeWordDiffSpans(rows[i].Old, rows[i].New)
		}
	}
}

// computeWordDiffSpans computes bounded intra-line changed byte spans for a
// paired removed/added comparison row. Unrelated lines below the similarity
// threshold return nil spans to avoid noisy highlights.
func computeWordDiffSpans(oldLine, newLine string) ([]byteSpan, []byteSpan) {
	if oldLine == newLine || oldLine == "" || newLine == "" {
		return nil, nil
	}
	if len(oldLine) > maxWordDiffBytes || len(newLine) > maxWordDiffBytes {
		return nil, nil
	}
	oldToks := tokenizeWordDiff(oldLine)
	newToks := tokenizeWordDiff(newLine)
	if len(oldToks) == 0 || len(newToks) == 0 {
		return nil, nil
	}

	prefix := 0
	for prefix < len(oldToks) && prefix < len(newToks) && oldToks[prefix].text == newToks[prefix].text {
		prefix++
	}
	suffix := 0
	for suffix < len(oldToks)-prefix && suffix < len(newToks)-prefix &&
		oldToks[len(oldToks)-1-suffix].text == newToks[len(newToks)-1-suffix].text {
		suffix++
	}

	// Single-token lines (e.g. long identifiers or URLs without punctuation)
	// fall back to grapheme-level LCS so substring edits still highlight cleanly.
	if prefix == 0 && suffix == 0 && len(oldToks) == 1 && len(newToks) == 1 {
		return computeGraphemeDiffSpans(oldLine, newLine)
	}

	midOld := oldToks[prefix : len(oldToks)-suffix]
	midNew := newToks[prefix : len(newToks)-suffix]
	if len(midOld) == 0 && len(midNew) == 0 {
		return nil, nil
	}

	oldMatched := make([]bool, len(oldToks))
	newMatched := make([]bool, len(newToks))
	for i := 0; i < prefix; i++ {
		oldMatched[i] = true
		newMatched[i] = true
	}
	for i := 0; i < suffix; i++ {
		oldMatched[len(oldToks)-1-i] = true
		newMatched[len(newToks)-1-i] = true
	}

	if len(midOld) > 0 && len(midNew) > 0 && len(midOld)*len(midNew) <= maxWordDiffCells {
		markTokenLCS(midOld, midNew, oldMatched[prefix:len(oldToks)-suffix], newMatched[prefix:len(newToks)-suffix])
	}

	if !wordDiffPassesSimilarity(oldToks, newToks, oldMatched) {
		return nil, nil
	}
	return collectUnmatchedSpans(oldToks, oldMatched), collectUnmatchedSpans(newToks, newMatched)
}

func computeGraphemeDiffSpans(oldLine, newLine string) ([]byteSpan, []byteSpan) {
	oldToks := tokenizeGraphemes(oldLine)
	newToks := tokenizeGraphemes(newLine)
	if len(oldToks) == 0 || len(newToks) == 0 || len(oldToks)*len(newToks) > maxWordDiffCells {
		return nil, nil
	}
	oldMatched := make([]bool, len(oldToks))
	newMatched := make([]bool, len(newToks))
	markTokenLCS(oldToks, newToks, oldMatched, newMatched)
	if !wordDiffPassesSimilarity(oldToks, newToks, oldMatched) {
		return nil, nil
	}
	return collectUnmatchedSpans(oldToks, oldMatched), collectUnmatchedSpans(newToks, newMatched)
}

func tokenizeWordDiff(s string) []wordDiffToken {
	var toks []wordDiffToken
	g := uniseg.NewGraphemes(s)
	const (
		catNone = iota
		catWord
		catSpace
	)
	curCat := catNone
	curStart, curEnd := 0, 0
	flush := func() {
		if curCat != catNone {
			toks = append(toks, wordDiffToken{
				start: curStart,
				end:   curEnd,
				text:  s[curStart:curEnd],
				ws:    curCat == catSpace,
			})
			curCat = catNone
		}
	}
	for g.Next() {
		lo, hi := g.Positions()
		str := g.Str()
		r, _ := utf8.DecodeRuneInString(str)
		switch {
		case unicode.IsSpace(r):
			if curCat == catSpace {
				curEnd = hi
			} else {
				flush()
				curCat, curStart, curEnd = catSpace, lo, hi
			}
		case isWordDiffRune(r):
			if curCat == catWord {
				curEnd = hi
			} else {
				flush()
				curCat, curStart, curEnd = catWord, lo, hi
			}
		default:
			flush()
			toks = append(toks, wordDiffToken{start: lo, end: hi, text: str})
		}
	}
	flush()
	return toks
}

func tokenizeGraphemes(s string) []wordDiffToken {
	var toks []wordDiffToken
	g := uniseg.NewGraphemes(s)
	for g.Next() {
		lo, hi := g.Positions()
		str := g.Str()
		r, _ := utf8.DecodeRuneInString(str)
		toks = append(toks, wordDiffToken{
			start: lo,
			end:   hi,
			text:  str,
			ws:    unicode.IsSpace(r),
		})
	}
	return toks
}

func isWordDiffRune(r rune) bool {
	return r == '_' || (r < 0x3000 && (unicode.IsLetter(r) || unicode.IsDigit(r)))
}

func markTokenLCS(a, b []wordDiffToken, matchA, matchB []bool) {
	n, m := len(a), len(b)
	cols := m + 1
	dp := make([]uint16, (n+1)*cols)
	for i := n - 1; i >= 0; i-- {
		row := i * cols
		nextRow := (i + 1) * cols
		for j := m - 1; j >= 0; j-- {
			if a[i].text == b[j].text {
				dp[row+j] = dp[nextRow+j+1] + 1
			} else {
				down := dp[nextRow+j]
				right := dp[row+j+1]
				if down >= right {
					dp[row+j] = down
				} else {
					dp[row+j] = right
				}
			}
		}
	}
	i, j := 0, 0
	for i < n && j < m {
		if a[i].text == b[j].text {
			matchA[i] = true
			matchB[j] = true
			i++
			j++
		} else if dp[(i+1)*cols+j] >= dp[i*cols+j+1] {
			i++
		} else {
			j++
		}
	}
}

func wordDiffPassesSimilarity(oldToks, newToks []wordDiffToken, oldMatched []bool) bool {
	var oldNonWS, newNonWS, commonNonWS int
	var oldTotal, newTotal, commonTotal int
	for i, tok := range oldToks {
		n := tok.end - tok.start
		oldTotal += n
		if oldMatched[i] {
			commonTotal += n
		}
		if !tok.ws {
			oldNonWS += n
			if oldMatched[i] {
				commonNonWS += n
			}
		}
	}
	for _, tok := range newToks {
		n := tok.end - tok.start
		newTotal += n
		if !tok.ws {
			newNonWS += n
		}
	}
	if oldNonWS+newNonWS > 0 {
		return commonNonWS*200 >= (oldNonWS+newNonWS)*40
	}
	return commonTotal*200 >= (oldTotal+newTotal)*40
}

func collectUnmatchedSpans(toks []wordDiffToken, matched []bool) []byteSpan {
	var spans []byteSpan
	for i, tok := range toks {
		if matched[i] {
			continue
		}
		if len(spans) > 0 && spans[len(spans)-1].End == tok.start {
			spans[len(spans)-1].End = tok.end
		} else {
			spans = append(spans, byteSpan{Start: tok.start, End: tok.end})
		}
	}
	return spans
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
