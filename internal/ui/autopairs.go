package ui

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"sunbook/internal/config"
	"sunbook/internal/text"
)

func (a *App) autoPairsEnabled() bool {
	return a.cfg.AutoPairs
}

func (a *App) toggleAutoPairs() {
	a.cfg.AutoPairs = !a.cfg.AutoPairs
	state := "off"
	if a.cfg.AutoPairs {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveAutoPairs(a.cfg.FilePath, a.cfg.AutoPairs); err != nil {
			a.notify("Auto-Pairs " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Auto-Pairs: " + state)
}

func autoPairClosing(open byte) (byte, bool) {
	switch open {
	case '(':
		return ')', true
	case '[':
		return ']', true
	case '{':
		return '}', true
	case '"':
		return '"', true
	case '\'':
		return '\'', true
	default:
		return 0, false
	}
}

func isAutoPairCloser(ch byte) bool {
	return ch == ')' || ch == ']' || ch == '}' || ch == '"' || ch == '\''
}

func isQuoteDelimiter(ch byte) bool {
	return ch == '"' || ch == '\''
}

func isEscapedAt(b *text.Buffer, offset int) bool {
	if offset <= 0 {
		return false
	}
	slashes := 0
	for p := offset - 1; p >= 0 && b.ByteAt(p) == '\\'; p-- {
		slashes++
	}
	return slashes%2 == 1
}

func unescapedQuotesBefore(b *text.Buffer, offset int, quote byte) int {
	row, col := b.Position(offset)
	line := b.Line(row)
	if col > len(line) {
		col = len(line)
	}
	count := 0
	escaped := false
	for i := 0; i < col; i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == quote {
			count++
		}
	}
	return count
}

func shouldSkipClosingDelimiter(b *text.Buffer, offset int, ch byte) bool {
	if !isAutoPairCloser(ch) || offset < 0 || offset >= b.Len() || b.ByteAt(offset) != ch {
		return false
	}
	if isQuoteDelimiter(ch) && isEscapedAt(b, offset) {
		return false
	}
	return true
}

func shouldAutoPair(b *text.Buffer, offset int, open byte) bool {
	if _, ok := autoPairClosing(open); !ok {
		return false
	}
	if isEscapedAt(b, offset) {
		return false
	}
	if offset < b.Len() {
		r, _ := utf8.DecodeRuneInString(b.Slice(offset, min(b.Len(), offset+utf8.UTFMax)))
		if !unicode.IsSpace(r) && !strings.ContainsRune(")]},;:", r) {
			return false
		}
	}
	if isQuoteDelimiter(open) {
		if offset > 0 {
			prevStart := b.Prev(offset)
			prevRune, _ := utf8.DecodeRuneInString(b.Slice(prevStart, offset))
			if unicode.IsLetter(prevRune) || unicode.IsDigit(prevRune) || prevRune == '_' || prevRune == rune(open) {
				return false
			}
			if open == '\'' && prevRune == '"' {
				return false
			}
		}
		if unescapedQuotesBefore(b, offset, open)%2 == 1 {
			return false
		}
	}
	return true
}

func (a *App) deleteBackspace(word bool) bool {
	v := a.view()
	now := time.Now()
	if word || a.autoPairsEnabled() {
		return v.DeleteCoalesced(true, word, now)
	}
	b := v.Doc.Buffer
	ranges := append([]text.Selection(nil), v.Selections...)
	opts := text.ApplyOptions{Coalesce: text.CoalesceBackspace, Now: now}
	for i, sel := range ranges {
		if !sel.Empty() {
			opts.Coalesce = text.CoalesceNone
			continue
		}
		p := sel.Head
		ranges[i] = text.Selection{Anchor: p, Head: b.Prev(p)}
	}
	return v.ReplaceRangesWith(ranges, "", opts)
}
