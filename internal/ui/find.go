package ui

import (
	"context"
	"fmt"
	"regexp"
	resyntax "regexp/syntax"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/search"
	"sunbook/internal/text"
)

const (
	editorFindScopeNamespace  = "find.scope"
	maxEditorFindMatches      = 10000
	maxEditorFindMultiCursors = 2000
	editorFindAsyncThreshold  = 256 * 1024
	editorFindAsyncDebounce   = 40 * time.Millisecond
	maxReplacePreviewWidth    = 40
)

type editorFindField uint8

const (
	findFieldNone editorFindField = iota
	findFieldQuery
	findFieldReplace
)

type editorFindMatch struct {
	Start      int
	End        int
	Submatches []int
}

type editorFindState struct {
	Doc     *editor.Document
	Buffer  *text.Buffer
	Version int
	PaneID  int

	FocusedField editorFindField
	ReplaceMode  bool

	Query         string
	QueryCursor   int
	QueryOffset   int
	Replace       string
	ReplaceCursor int
	ReplaceOffset int

	CaseSensitive bool
	WholeWord     bool
	Regex         bool
	InSelection   bool

	TypingAnchor    int
	HasTypingAnchor bool

	Matches     []editorFindMatch
	Truncated   bool
	Current     int
	ActiveMatch editorFindMatch
	HasActive   bool
	RegexErr    string
	Compiled    *regexp.Regexp

	// Query generation guards rendering/preview against stale results while
	// an asynchronous search for a newer query/options is in flight.
	QuerySeq  uint64
	ResultSeq uint64

	// Cached live replacement expansion for the active match.
	PreviewVersion int
	PreviewStart   int
	PreviewEnd     int
	PreviewQuery   string
	PreviewReplace string
	PreviewRegex   bool
	PreviewText    string
	PreviewValid   bool

	// Async large-file search state.
	SearchSeq    uint64
	SearchCancel context.CancelFunc
	SearchDue    time.Time
	Searching    bool

	// Hit-test rectangles updated on every draw.
	Rect          rect
	ToggleRepRect rect
	QueryRect     rect
	ReplaceRect   rect
	CaseRect      rect
	WordRect      rect
	RegexRect     rect
	ScopeRect     rect
	PrevRect      rect
	NextRect      rect
	RepOneRect    rect
	RepAllRect    rect
	CloseRect     rect
}

type editorFindOverlay struct{}

func (editorFindOverlay) Active(a *App) bool {
	return a.editorFind != nil && a.modal == nil && !a.comparing() && !a.reviewingAgent() && !a.settingsTabActive()
}

func (editorFindOverlay) Render(a *App) {
	a.drawEditorFind()
}

func (editorFindOverlay) HandleKey(a *App, e *tcell.EventKey, name string) bool {
	return a.editorFindKey(e, name)
}

func (editorFindOverlay) HandleMouse(a *App, x, y int, fresh bool, wheel int) bool {
	return a.editorFindMouse(x, y, fresh, wheel)
}

type findZeroWidthState struct {
	Doc     *editor.Document
	Version int
	Offset  int
	Query   string
	Regex   bool
	Valid   bool
}

type findRegexMatchCache struct {
	Buffer        *text.Buffer
	Version       int
	Query         string
	CaseSensitive bool
	WholeWord     bool
	Regex         bool
	InSelection   bool
	Scopes        []editorFindMatch
	HasLineSpan   bool
	LineStart     int
	LineEnd       int
	Matches       []editorFindMatch
}

func buildEditorFindPattern(query string, caseSensitive, regex bool) string {
	if query == "" {
		return ""
	}
	pat := query
	if !regex {
		pat = regexp.QuoteMeta(pat)
	}
	switch {
	case regex && !caseSensitive:
		pat = "(?im)" + pat
	case regex:
		pat = "(?m)" + pat
	case !caseSensitive:
		pat = "(?i)" + pat
	}
	return pat
}

func compileEditorFindPattern(query string, caseSensitive, regex bool) (*regexp.Regexp, error) {
	pat := buildEditorFindPattern(query, caseSensitive, regex)
	if pat == "" {
		return nil, nil
	}
	return regexp.Compile(pat)
}

func analyzeEditorFindRegex(query string, caseSensitive, regex bool) (canScanByLine bool) {
	pat := buildEditorFindPattern(query, caseSensitive, regex)
	if pat == "" {
		return false
	}
	ast, err := resyntax.Parse(pat, resyntax.Perl)
	if err != nil {
		return false
	}
	var hasDocAnchor, canMatchNL bool
	var walk func(r *resyntax.Regexp)
	walk = func(r *resyntax.Regexp) {
		if r == nil {
			return
		}
		switch r.Op {
		case resyntax.OpBeginText, resyntax.OpEndText:
			hasDocAnchor = true
		case resyntax.OpAnyChar:
			canMatchNL = true
		case resyntax.OpLiteral:
			for _, ch := range r.Rune {
				if ch == '\n' {
					canMatchNL = true
					break
				}
			}
		case resyntax.OpCharClass:
			for i := 0; i+1 < len(r.Rune); i += 2 {
				if r.Rune[i] <= '\n' && '\n' <= r.Rune[i+1] {
					canMatchNL = true
					break
				}
			}
		}
		for _, sub := range r.Sub {
			walk(sub)
		}
	}
	walk(ast)
	return !hasDocAnchor && !canMatchNL
}

// unescapeRegexReplacement expands \n, \t, and \\ in regex replacement strings
// while keeping $0/$1/${1}/$name/$$ untouched for regexp.ExpandString.
func unescapeRegexReplacement(tpl string) string {
	if !strings.ContainsRune(tpl, '\\') {
		return tpl
	}
	var b strings.Builder
	b.Grow(len(tpl))
	for i := 0; i < len(tpl); i++ {
		if tpl[i] == '\\' && i+1 < len(tpl) {
			switch tpl[i+1] {
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case 't':
				b.WriteByte('\t')
				i++
				continue
			case 'r':
				b.WriteByte('\n')
				i++
				continue
			case '\\':
				b.WriteByte('\\')
				i++
				continue
			}
		}
		b.WriteByte(tpl[i])
	}
	return b.String()
}

func matchInsideScopes(start, end int, scopes []editorFindMatch, inSelection bool) bool {
	if !inSelection {
		return true
	}
	if len(scopes) == 0 {
		return false
	}
	var i int
	if end > start {
		i = sort.Search(len(scopes), func(i int) bool { return scopes[i].End > start })
	} else {
		i = sort.Search(len(scopes), func(i int) bool { return scopes[i].End >= start })
	}
	return i < len(scopes) && start >= scopes[i].Start && end <= scopes[i].End
}

func computeEditorFindMatches(source, query string, caseSensitive, wholeWord, regex, inSelection bool, scopes []editorFindMatch) ([]editorFindMatch, bool, *regexp.Regexp, string) {
	return computeEditorFindMatchesWithLimit(source, query, caseSensitive, wholeWord, regex, inSelection, scopes, maxEditorFindMatches)
}

func (f *editorFindState) resultsFresh(b *text.Buffer) bool {
	return f != nil && b != nil && f.Buffer == b && f.Version == b.Version && f.ResultSeq == f.QuerySeq
}

func (f *editorFindState) setActiveMatch(idx int, m editorFindMatch) {
	if f == nil {
		return
	}
	f.Current = idx
	f.ActiveMatch = m
	f.HasActive = true
	f.PreviewValid = false
}

func (f *editorFindState) clearActiveMatch() {
	if f == nil {
		return
	}
	f.Current = -1
	f.ActiveMatch = editorFindMatch{}
	f.HasActive = false
	f.PreviewValid = false
}

func (f *editorFindState) activeMatch() (editorFindMatch, bool) {
	if f == nil {
		return editorFindMatch{}, false
	}
	if f.Current >= 0 && f.Current < len(f.Matches) {
		return f.Matches[f.Current], true
	}
	if f.HasActive {
		return f.ActiveMatch, true
	}
	return editorFindMatch{}, false
}

func (f *editorFindState) hasActiveMatch() bool {
	_, ok := f.activeMatch()
	return ok
}

func indexInCachedMatches(matches []editorFindMatch, target editorFindMatch) int {
	if len(matches) == 0 {
		return -1
	}
	idx := sort.Search(len(matches), func(i int) bool {
		return matches[i].Start >= target.Start
	})
	for idx < len(matches) && matches[idx].Start == target.Start {
		if matches[idx].End == target.End {
			return idx
		}
		idx++
	}
	return -1
}

func selectionsEqual(a, b []text.Selection) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func computeEditorFindMatchesWithLimit(source, query string, caseSensitive, wholeWord, regex, inSelection bool, scopes []editorFindMatch, maxMatches int) ([]editorFindMatch, bool, *regexp.Regexp, string) {
	if query == "" {
		return nil, false, nil, ""
	}
	if inSelection && len(scopes) == 0 {
		if regex {
			compiled, err := compileEditorFindPattern(query, caseSensitive, regex)
			if err != nil {
				return nil, false, nil, err.Error()
			}
			return nil, false, compiled, ""
		}
		return nil, false, nil, ""
	}
	if !regex && caseSensitive {
		var matches []editorFindMatch
		truncated := false
		for pos := 0; pos <= len(source)-len(query); {
			i := strings.Index(source[pos:], query)
			if i < 0 {
				break
			}
			start := pos + i
			end := start + len(query)
			if (!wholeWord || search.WholeWord(source, start, end)) && matchInsideScopes(start, end, scopes, inSelection) {
				if maxMatches > 0 && len(matches) >= maxMatches {
					truncated = true
					break
				}
				matches = append(matches, editorFindMatch{Start: start, End: end})
			}
			pos = start + max(1, len(query))
		}
		return matches, truncated, nil, ""
	}
	if !regex && !caseSensitive && isASCIIString(query) && isASCIIString(source) {
		lowerNeedle := strings.ToLower(query)
		hay := []byte(source)
		var matches []editorFindMatch
		truncated := false
		for pos := indexFoldASCII(hay, 0, lowerNeedle); pos >= 0 && pos <= len(hay)-len(lowerNeedle); {
			start := pos
			end := start + len(lowerNeedle)
			if (!wholeWord || search.WholeWord(source, start, end)) && matchInsideScopes(start, end, scopes, inSelection) {
				if maxMatches > 0 && len(matches) >= maxMatches {
					truncated = true
					break
				}
				matches = append(matches, editorFindMatch{Start: start, End: end})
			}
			pos = indexFoldASCII(hay, start+max(1, len(lowerNeedle)), lowerNeedle)
		}
		return matches, truncated, nil, ""
	}

	compiled, err := compileEditorFindPattern(query, caseSensitive, regex)
	if err != nil {
		return nil, false, nil, err.Error()
	}

	var matches []editorFindMatch
	truncated := false
	emit := func(start, end int, sub []int) bool {
		if wholeWord && (end <= start || !search.WholeWord(source, start, end)) {
			return true
		}
		if !matchInsideScopes(start, end, scopes, inSelection) {
			return true
		}
		if maxMatches > 0 && len(matches) >= maxMatches {
			truncated = true
			return false
		}
		matches = append(matches, editorFindMatch{Start: start, End: end, Submatches: sub})
		return true
	}

	// Always match against the full document context so document-level anchors
	// (\A, \z) and alternation capture groups remain exact even with Find in Selection.
	limit := -1
	if maxMatches > 0 && !wholeWord && !inSelection {
		limit = maxMatches + 1
	}
	if regex {
		raw := compiled.FindAllStringSubmatchIndex(source, limit)
		for _, m := range raw {
			if !emit(m[0], m[1], m) {
				break
			}
		}
		return matches, truncated, compiled, ""
	}
	raw := compiled.FindAllStringIndex(source, limit)
	for _, m := range raw {
		if !emit(m[0], m[1], nil) {
			break
		}
	}
	return matches, truncated, compiled, ""
}

func scopesEqual(a, b []editorFindMatch) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Start != b[i].Start || a[i].End != b[i].End {
			return false
		}
	}
	return true
}

func offsetSubmatches(sub []int, base int) []int {
	if len(sub) == 0 {
		return nil
	}
	out := make([]int, len(sub))
	for i, v := range sub {
		if v >= 0 {
			out[i] = v + base
		} else {
			out[i] = -1
		}
	}
	return out
}

func lineBoundsAt(source string, offset int) (int, int) {
	offset = max(0, min(offset, len(source)))
	lineStart := strings.LastIndexByte(source[:offset], '\n') + 1
	lineEnd := len(source)
	if nl := strings.IndexByte(source[offset:], '\n'); nl >= 0 {
		lineEnd = offset + nl
	}
	return lineStart, lineEnd
}

const editorFindLargeLineThreshold = 64 * 1024

func (a *App) cachedRegexMatchesForLine(
	b *text.Buffer,
	source, query string,
	re *regexp.Regexp,
	caseSensitive, wholeWord, regex, inSelection bool,
	scopes []editorFindMatch,
	ls, le int,
	accept func(start, end int, sub []int) (editorFindMatch, bool),
) []editorFindMatch {
	if a != nil && b != nil && a.findRegexCache != nil &&
		a.findRegexCache.HasLineSpan &&
		a.findRegexCache.LineStart == ls &&
		a.findRegexCache.LineEnd == le &&
		a.findRegexCache.Buffer == b &&
		a.findRegexCache.Version == b.Version &&
		a.findRegexCache.Query == query &&
		a.findRegexCache.CaseSensitive == caseSensitive &&
		a.findRegexCache.WholeWord == wholeWord &&
		a.findRegexCache.Regex == regex &&
		a.findRegexCache.InSelection == inSelection &&
		scopesEqual(a.findRegexCache.Scopes, scopes) {
		return a.findRegexCache.Matches
	}
	line := source[ls:le]
	var out []editorFindMatch
	if regex {
		for _, raw := range re.FindAllStringSubmatchIndex(line, -1) {
			if m, ok := accept(ls+raw[0], ls+raw[1], offsetSubmatches(raw, ls)); ok {
				out = append(out, m)
			}
		}
	} else {
		for _, raw := range re.FindAllStringIndex(line, -1) {
			if m, ok := accept(ls+raw[0], ls+raw[1], nil); ok {
				out = append(out, m)
			}
		}
	}
	if a != nil && b != nil {
		a.findRegexCache = &findRegexMatchCache{
			Buffer:        b,
			Version:       b.Version,
			Query:         query,
			CaseSensitive: caseSensitive,
			WholeWord:     wholeWord,
			Regex:         regex,
			InSelection:   inSelection,
			Scopes:        append([]editorFindMatch(nil), scopes...),
			HasLineSpan:   true,
			LineStart:     ls,
			LineEnd:       le,
			Matches:       out,
		}
	}
	return out
}

// findRegexMatchByLine performs early-stopping forward or backward regex
// navigation for patterns without \A/\z that cannot span '\n', avoiding
// full-document FindAll allocations on huge files while always preserving
// full-line non-overlapping match boundaries.
func (a *App) findRegexMatchByLine(b *text.Buffer, source, query string, re *regexp.Regexp, caseSensitive, wholeWord, regex, inSelection bool, scopes []editorFindMatch, pos int, previous, strictAfter bool) (editorFindMatch, bool) {
	pos = max(0, min(pos, len(source)))
	accept := func(start, end int, sub []int) (editorFindMatch, bool) {
		if wholeWord && (end <= start || !search.WholeWord(source, start, end)) {
			return editorFindMatch{}, false
		}
		if !matchInsideScopes(start, end, scopes, inSelection) {
			return editorFindMatch{}, false
		}
		return editorFindMatch{Start: start, End: end, Submatches: sub}, true
	}

	// Scan one line [ls, le] forward from minStart (inclusive/strict).
	findForwardInLine := func(ls, le, minStart int, strict bool) (editorFindMatch, bool) {
		if le-ls > editorFindLargeLineThreshold {
			matches := a.cachedRegexMatchesForLine(b, source, query, re, caseSensitive, wholeWord, regex, inSelection, scopes, ls, le, accept)
			idx := sort.Search(len(matches), func(i int) bool {
				if strict {
					return matches[i].Start > minStart
				}
				return matches[i].Start >= minStart
			})
			if idx < len(matches) {
				return matches[idx], true
			}
			return editorFindMatch{}, false
		}
		line := source[ls:le]
		if regex {
			for _, raw := range re.FindAllStringSubmatchIndex(line, -1) {
				start, end := ls+raw[0], ls+raw[1]
				if strict {
					if start <= minStart {
						continue
					}
				} else if start < minStart {
					continue
				}
				if m, ok := accept(start, end, offsetSubmatches(raw, ls)); ok {
					return m, true
				}
			}
		} else {
			for _, raw := range re.FindAllStringIndex(line, -1) {
				start, end := ls+raw[0], ls+raw[1]
				if strict {
					if start <= minStart {
						continue
					}
				} else if start < minStart {
					continue
				}
				if m, ok := accept(start, end, nil); ok {
					return m, true
				}
			}
		}
		return editorFindMatch{}, false
	}

	// Scan one line [ls, le] backward for the last match starting before maxStart.
	findBackwardInLine := func(ls, le, maxStart int) (editorFindMatch, bool) {
		if le-ls > editorFindLargeLineThreshold {
			matches := a.cachedRegexMatchesForLine(b, source, query, re, caseSensitive, wholeWord, regex, inSelection, scopes, ls, le, accept)
			idx := sort.Search(len(matches), func(i int) bool {
				return matches[i].Start >= maxStart
			}) - 1
			if idx >= 0 {
				return matches[idx], true
			}
			return editorFindMatch{}, false
		}
		line := source[ls:le]
		if regex {
			raws := re.FindAllStringSubmatchIndex(line, -1)
			for i := len(raws) - 1; i >= 0; i-- {
				start, end := ls+raws[i][0], ls+raws[i][1]
				if start >= maxStart {
					continue
				}
				if m, ok := accept(start, end, offsetSubmatches(raws[i], ls)); ok {
					return m, true
				}
			}
		} else {
			raws := re.FindAllStringIndex(line, -1)
			for i := len(raws) - 1; i >= 0; i-- {
				start, end := ls+raws[i][0], ls+raws[i][1]
				if start >= maxStart {
					continue
				}
				if m, ok := accept(start, end, nil); ok {
					return m, true
				}
			}
		}
		return editorFindMatch{}, false
	}

	curLS, curLE := lineBoundsAt(source, pos)
	if !previous {
		// Pass 1: from current line forward to EOF (including trailing empty line after '\n').
		ls, le := curLS, curLE
		firstLine := true
		for {
			minStart, strict := ls, false
			if firstLine {
				minStart, strict = pos, strictAfter
				firstLine = false
			}
			if m, ok := findForwardInLine(ls, le, minStart, strict); ok {
				return m, true
			}
			if le >= len(source) {
				break
			}
			ls = le + 1
			if ls == len(source) {
				le = len(source)
			} else if nl := strings.IndexByte(source[ls:], '\n'); nl >= 0 {
				le = ls + nl
			} else {
				le = len(source)
			}
		}
		// Pass 2: wrap from BOF up through curLS (to catch matches before pos on curLS too).
		ls = 0
		for {
			le := len(source)
			if nl := strings.IndexByte(source[ls:], '\n'); nl >= 0 {
				le = ls + nl
			}
			if m, ok := findForwardInLine(ls, le, ls, false); ok {
				return m, true
			}
			if ls >= curLS || le >= len(source) {
				break
			}
			ls = le + 1
		}
		return editorFindMatch{}, false
	}

	// Backward pass 1: from current line back to BOF.
	ls, le := curLS, curLE
	firstLine := true
	for {
		maxStart := le + 1
		if firstLine {
			maxStart = pos
			firstLine = false
		}
		if m, ok := findBackwardInLine(ls, le, maxStart); ok {
			return m, true
		}
		if ls == 0 {
			break
		}
		le = ls - 1
		ls = strings.LastIndexByte(source[:le], '\n') + 1
	}
	// Backward pass 2: wrap from EOF (last line) back down to curLS.
	le = len(source)
	ls = strings.LastIndexByte(source, '\n') + 1
	for {
		if m, ok := findBackwardInLine(ls, le, le+1); ok {
			return m, true
		}
		if ls <= curLS || ls == 0 {
			break
		}
		le = ls - 1
		ls = strings.LastIndexByte(source[:le], '\n') + 1
	}
	return editorFindMatch{}, false
}

// findMatchInSource locates the next or previous match relative to pos across
// the full document (without the highlight cache cap), wrapping around at EOF/BOF.
func (a *App) findMatchInSource(b *text.Buffer, source, query string, caseSensitive, wholeWord, regex, inSelection bool, compiled *regexp.Regexp, scopes []editorFindMatch, pos int, previous, strictAfter bool) (editorFindMatch, int, bool) {
	if query == "" || (inSelection && len(scopes) == 0) {
		return editorFindMatch{}, -1, false
	}

	if !regex && caseSensitive {
		var (
			count     int
			firstM    editorFindMatch
			firstIdx  = -1
			chosenM   editorFindMatch
			chosenIdx = -1
			lastM     editorFindMatch
			lastIdx   = -1
		)
		for p := 0; p <= len(source)-len(query); {
			i := strings.Index(source[p:], query)
			if i < 0 {
				break
			}
			start := p + i
			end := start + len(query)
			if (!wholeWord || search.WholeWord(source, start, end)) && matchInsideScopes(start, end, scopes, inSelection) {
				m := editorFindMatch{Start: start, End: end}
				idx := count
				count++
				if firstIdx < 0 {
					firstM, firstIdx = m, idx
				}
				lastM, lastIdx = m, idx
				if previous {
					if m.Start < pos {
						chosenM, chosenIdx = m, idx
					} else if chosenIdx >= 0 {
						break
					}
				} else if (strictAfter && m.Start > pos) || (!strictAfter && m.Start >= pos) {
					chosenM, chosenIdx = m, idx
					break
				}
			}
			p = start + max(1, len(query))
		}
		if chosenIdx >= 0 {
			return chosenM, chosenIdx, true
		}
		if previous && lastIdx >= 0 {
			return lastM, lastIdx, true
		}
		if !previous && firstIdx >= 0 {
			return firstM, firstIdx, true
		}
		return editorFindMatch{}, -1, false
	}

	if !regex && !caseSensitive && isASCIIString(query) && isASCIIString(source) {
		lowerNeedle := strings.ToLower(query)
		hay := []byte(source)
		var (
			count     int
			firstM    editorFindMatch
			firstIdx  = -1
			chosenM   editorFindMatch
			chosenIdx = -1
			lastM     editorFindMatch
			lastIdx   = -1
		)
		for p := indexFoldASCII(hay, 0, lowerNeedle); p >= 0 && p <= len(hay)-len(lowerNeedle); {
			start := p
			end := start + len(lowerNeedle)
			if (!wholeWord || search.WholeWord(source, start, end)) && matchInsideScopes(start, end, scopes, inSelection) {
				m := editorFindMatch{Start: start, End: end}
				idx := count
				count++
				if firstIdx < 0 {
					firstM, firstIdx = m, idx
				}
				lastM, lastIdx = m, idx
				if previous {
					if m.Start < pos {
						chosenM, chosenIdx = m, idx
					} else if chosenIdx >= 0 {
						break
					}
				} else if (strictAfter && m.Start > pos) || (!strictAfter && m.Start >= pos) {
					chosenM, chosenIdx = m, idx
					break
				}
			}
			p = indexFoldASCII(hay, start+max(1, len(lowerNeedle)), lowerNeedle)
		}
		if chosenIdx >= 0 {
			return chosenM, chosenIdx, true
		}
		if previous && lastIdx >= 0 {
			return lastM, lastIdx, true
		}
		if !previous && firstIdx >= 0 {
			return firstM, firstIdx, true
		}
		return editorFindMatch{}, -1, false
	}

	re := compiled
	if re == nil {
		var err error
		re, err = compileEditorFindPattern(query, caseSensitive, regex)
		if err != nil {
			return editorFindMatch{}, -1, false
		}
	}

	// Fast early-stopping line regex navigation when the pattern has no
	// document-level anchors (\A/\z) and cannot span newlines.
	if analyzeEditorFindRegex(query, caseSensitive, regex) {
		if m, ok := a.findRegexMatchByLine(b, source, query, re, caseSensitive, wholeWord, regex, inSelection, scopes, pos, previous, strictAfter); ok {
			return m, 0, true
		}
		return editorFindMatch{}, -1, false
	}

	// Multiline or document-anchored (\A/\z) regex: cache full-document matches
	// per (buffer, version, query, options, scopes) so repeated navigation is O(log M).
	var all []editorFindMatch
	if a != nil && b != nil && a.findRegexCache != nil &&
		!a.findRegexCache.HasLineSpan &&
		a.findRegexCache.Buffer == b &&
		a.findRegexCache.Version == b.Version &&
		a.findRegexCache.Query == query &&
		a.findRegexCache.CaseSensitive == caseSensitive &&
		a.findRegexCache.WholeWord == wholeWord &&
		a.findRegexCache.Regex == regex &&
		a.findRegexCache.InSelection == inSelection &&
		scopesEqual(a.findRegexCache.Scopes, scopes) {
		all = a.findRegexCache.Matches
	} else {
		all, _, _, _ = computeEditorFindMatchesWithLimit(source, query, caseSensitive, wholeWord, regex, inSelection, scopes, 0)
		if a != nil && b != nil {
			a.findRegexCache = &findRegexMatchCache{
				Buffer:        b,
				Version:       b.Version,
				Query:         query,
				CaseSensitive: caseSensitive,
				WholeWord:     wholeWord,
				Regex:         regex,
				InSelection:   inSelection,
				Scopes:        append([]editorFindMatch(nil), scopes...),
				Matches:       all,
			}
		}
	}
	if len(all) == 0 {
		return editorFindMatch{}, -1, false
	}
	var idx int
	if previous {
		idx = sort.Search(len(all), func(i int) bool { return all[i].Start >= pos }) - 1
		if idx < 0 {
			idx = len(all) - 1
		}
	} else {
		idx = sort.Search(len(all), func(i int) bool {
			if strictAfter {
				return all[i].Start > pos
			}
			return all[i].Start >= pos
		})
		if idx >= len(all) {
			idx = 0
		}
	}
	return all[idx], idx, true
}

func expandMatchReplacement(source string, m editorFindMatch, compiled *regexp.Regexp, replacement string, isRegex bool) string {
	if !isRegex || compiled == nil {
		return replacement
	}
	tpl := unescapeRegexReplacement(replacement)
	if m.Start < 0 || m.End < m.Start || m.End > len(source) {
		return tpl
	}
	if len(m.Submatches) >= 2 && m.Submatches[0] == m.Start && m.Submatches[1] == m.End {
		return string(compiled.ExpandString(nil, tpl, source, m.Submatches))
	}
	// Fallback against the full document context if submatch indices were not attached.
	for _, idx := range compiled.FindAllStringSubmatchIndex(source, -1) {
		if idx[0] == m.Start && idx[1] == m.End {
			return string(compiled.ExpandString(nil, tpl, source, idx))
		}
	}
	return tpl
}

func snapMatchSelection(source string, start, end int) text.Selection {
	anchor := text.Snap(source, start)
	head := text.Snap(source, end)
	if head < end {
		head = text.Next(source, head)
	}
	return text.Selection{Anchor: anchor, Head: head}
}

// File find helper retained for unit compatibility.
func fileMatches(source, query string) []int {
	ms, _, _, _ := computeEditorFindMatches(source, query, true, false, false, false, nil)
	if len(ms) == 0 {
		return nil
	}
	out := make([]int, len(ms))
	for i, m := range ms {
		out[i] = m.Start
	}
	return out
}

func (a *App) editorFindScopes(b *text.Buffer) []editorFindMatch {
	if b == nil || !b.Marks().HasMarks() {
		return nil
	}
	marks := b.Marks().All(editorFindScopeNamespace)
	if len(marks) == 0 {
		return nil
	}
	out := make([]editorFindMatch, 0, len(marks))
	for _, m := range marks {
		if m.End > m.Start {
			out = append(out, editorFindMatch{Start: m.Start, End: m.End})
		}
	}
	return out
}

func (a *App) clearEditorFindScopes(b *text.Buffer) {
	if b != nil && b.Marks().HasMarks() {
		b.Marks().ClearNamespace(editorFindScopeNamespace)
	}
}

func (a *App) captureEditorFindScopes(v *editor.View) bool {
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return false
	}
	b := v.Doc.Buffer
	var marks []text.Mark
	for _, sel := range text.NormalizeSelections(v.Selections) {
		lo, hi := sel.Range()
		if hi > lo {
			marks = append(marks, text.Mark{
				Namespace:       editorFindScopeNamespace,
				Start:           lo,
				End:             hi,
				RightGravity:    false,
				EndRightGravity: true,
				DropCollapsed:   true,
			})
		}
	}
	if len(marks) == 0 {
		a.clearEditorFindScopes(b)
		return false
	}
	b.Marks().ReplaceNamespace(editorFindScopeNamespace, marks)
	return true
}

func (a *App) openEditorFind(replaceMode bool) {
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return
	}
	d := v.Doc
	b := d.Buffer
	a.focus = "editor"
	a.dismissCompletion()
	a.hoverFloat = nil
	a.clearInlineCompletion()

	ed := a.activeEditorPane()
	paneID := 0
	if ed != nil {
		paneID = ed.ID
	}

	// Inspect current selection: single-line short selection prefills query;
	// multi-line selection auto-enables Find in Selection without overwriting query.
	prefillQuery := ""
	hasPrefill := false
	autoScope := false
	if len(v.Selections) > 1 {
		for _, sel := range v.Selections {
			if !sel.Empty() {
				autoScope = true
				break
			}
		}
	} else if len(v.Selections) == 1 && !v.Selections[0].Empty() {
		lo, hi := v.Selections[0].Range()
		selected := b.Slice(lo, hi)
		if strings.ContainsRune(selected, '\n') {
			autoScope = true
		} else if len(selected) <= 200 {
			prefillQuery = selected
			hasPrefill = true
		}
	}

	f := a.editorFind
	reusing := f != nil && f.Doc == d
	if !reusing {
		if f != nil {
			a.cancelEditorFindAsync(f)
			a.clearEditorFindScopes(f.Buffer)
		}
		f = &editorFindState{
			Doc:           d,
			Buffer:        b,
			Version:       -1,
			PaneID:        paneID,
			Query:         a.search.findQuery,
			QueryCursor:   len(a.search.findQuery),
			Replace:       a.findReplace,
			ReplaceCursor: len(a.findReplace),
			CaseSensitive: a.findCase,
			WholeWord:     a.findWord,
			Regex:         a.findRegex,
			Current:       -1,
		}
		a.editorFind = f
	} else {
		f.PaneID = paneID
	}

	if autoScope {
		if a.captureEditorFindScopes(v) {
			f.InSelection = true
		}
	} else if hasPrefill {
		if f.InSelection {
			// Clear stale selection scope when prefilling a brand-new single-line query.
			f.InSelection = false
			a.clearEditorFindScopes(b)
		}
		f.Query = prefillQuery
		f.QueryCursor = len(prefillQuery)
		f.QueryOffset = 0
		a.search.findQuery = prefillQuery
	}

	if replaceMode {
		f.ReplaceMode = true
	}
	if replaceMode && f.Query != "" {
		f.FocusedField = findFieldReplace
	} else {
		f.FocusedField = findFieldQuery
	}

	lo, _ := v.Selections[0].Range()
	f.TypingAnchor = lo
	f.HasTypingAnchor = true

	a.refreshEditorFind(true, true)
	a.invalidate()
}

func (a *App) closeEditorFind() {
	f := a.editorFind
	if f == nil {
		return
	}
	a.cancelEditorFindAsync(f)
	a.clearEditorFindScopes(f.Buffer)
	a.editorFind = nil
	a.findRegexCache = nil
	a.invalidate()
}

func (a *App) cancelEditorFindAsync(f *editorFindState) {
	if f == nil {
		return
	}
	if f.SearchCancel != nil {
		f.SearchCancel()
		f.SearchCancel = nil
	}
	// Bump SearchSeq so any already-queued UI callback from a cancelled or
	// superseded background search is discarded without mutating state.
	f.SearchSeq++
	f.SearchDue = zeroTime
	f.Searching = false
}

func (a *App) recordFindMatchLanding(d *editor.Document, m editorFindMatch, query string, regex bool) {
	if d == nil || d.Buffer == nil {
		a.findZeroWidth = findZeroWidthState{}
		return
	}
	if m.Start == m.End {
		a.findZeroWidth = findZeroWidthState{
			Doc:     d,
			Version: d.Buffer.Version,
			Offset:  m.Start,
			Query:   query,
			Regex:   regex,
			Valid:   true,
		}
		return
	}
	a.findZeroWidth = findZeroWidthState{}
}

func (a *App) nextEditorFindWake() time.Time {
	if a.editorFind != nil && !a.editorFind.SearchDue.IsZero() {
		return a.editorFind.SearchDue
	}
	return zeroTime
}

func (a *App) runScheduledEditorFind(now time.Time) {
	f := a.editorFind
	if f == nil || f.SearchDue.IsZero() || now.Before(f.SearchDue) {
		return
	}
	f.SearchDue = zeroTime
	a.startAsyncEditorFind(f, false)
}

func (a *App) onEditorFindDocumentChanged(d *editor.Document) {
	f := a.editorFind
	if f == nil || f.Doc != d {
		return
	}
	f.PreviewValid = false
	if d == nil || d.Buffer == nil {
		a.closeEditorFind()
		return
	}
	if f.Buffer != d.Buffer {
		a.clearEditorFindScopes(f.Buffer)
		f.Buffer = d.Buffer
		f.InSelection = false
	}
	// Do not forcibly hijack cursor while user edits text non-blockingly, and keep
	// InSelection enabled (yielding 0 matches) if the selected scope was deleted empty.
	a.refreshEditorFind(false, false)
}

func (a *App) onEditorFindDocumentClosed(d *editor.Document) {
	if a.editorFind != nil && a.editorFind.Doc == d {
		a.closeEditorFind()
	}
}

func (a *App) syncEditorFindToActiveDoc() *editorFindState {
	f := a.editorFind
	if f == nil {
		return nil
	}
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return nil
	}
	if f.Doc != v.Doc || f.Buffer != v.Doc.Buffer {
		a.cancelEditorFindAsync(f)
		a.clearEditorFindScopes(f.Buffer)
		f.Doc = v.Doc
		f.Buffer = v.Doc.Buffer
		f.Version = -1
		f.Matches = nil
		f.Truncated = false
		f.clearActiveMatch()
		f.InSelection = false
		f.HasTypingAnchor = false
		f.PreviewValid = false
		if ed := a.activeEditorPane(); ed != nil {
			f.PaneID = ed.ID
		}
		a.refreshEditorFind(false, false)
		a.invalidate()
	}
	return f
}

func (a *App) refreshEditorFind(jump, inclusive bool) {
	f := a.editorFind
	if f == nil || f.Doc == nil || f.Doc.Buffer == nil {
		return
	}
	b := f.Doc.Buffer
	f.Buffer = b
	f.PreviewValid = false
	f.QuerySeq++
	a.search.findQuery = f.Query
	a.findReplace = f.Replace
	a.findCase = f.CaseSensitive
	a.findWord = f.WholeWord
	a.findRegex = f.Regex

	if f.Query == "" {
		a.cancelEditorFindAsync(f)
		f.Version = b.Version
		f.ResultSeq = f.QuerySeq
		f.Matches = nil
		f.Truncated = false
		f.clearActiveMatch()
		f.RegexErr = ""
		f.Compiled = nil
		return
	}

	if b.Len() > editorFindAsyncThreshold {
		a.cancelEditorFindAsync(f)
		f.Searching = true
		if jump {
			a.startAsyncEditorFind(f, true)
		} else {
			f.SearchDue = time.Now().Add(editorFindAsyncDebounce)
		}
		return
	}

	a.cancelEditorFindAsync(f)
	scopes := a.editorFindScopes(b)
	source := b.String()
	matches, truncated, compiled, regexErr := computeEditorFindMatches(source, f.Query, f.CaseSensitive, f.WholeWord, f.Regex, f.InSelection, scopes)
	f.Version = b.Version
	f.ResultSeq = f.QuerySeq
	f.Matches = matches
	f.Truncated = truncated
	f.Compiled = compiled
	f.RegexErr = regexErr
	a.reconcileEditorFindCurrent(f, source, jump, inclusive)
}

func (a *App) startAsyncEditorFind(f *editorFindState, jump bool) {
	if f == nil || f.Doc == nil || f.Doc.Buffer == nil {
		return
	}
	b := f.Doc.Buffer
	if f.SearchCancel != nil {
		f.SearchCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	f.SearchCancel = cancel
	f.SearchSeq++
	f.Searching = true
	seq := f.SearchSeq
	querySeq := f.QuerySeq
	doc := f.Doc
	version := b.Version
	query := f.Query
	caseSensitive := f.CaseSensitive
	wholeWord := f.WholeWord
	regex := f.Regex
	inSelection := f.InSelection
	scopes := a.editorFindScopes(b)
	snap := b.Snapshot()

	reqView := a.view()
	reqFocus := a.focus
	reqField := f.FocusedField
	var reqSelections []text.Selection
	if reqView != nil && reqView.Doc == doc {
		reqSelections = append([]text.Selection(nil), reqView.Selections...)
	}

	go func() {
		source := snap.String()
		if ctx.Err() != nil {
			return
		}
		matches, truncated, compiled, regexErr := computeEditorFindMatches(source, query, caseSensitive, wholeWord, regex, inSelection, scopes)
		if ctx.Err() != nil {
			return
		}
		a.post(func() {
			cur := a.editorFind
			if cur != f || cur.SearchSeq != seq || cur.QuerySeq != querySeq || cur.Doc != doc || doc.Buffer != b || b.Version != version {
				return
			}
			cur.Searching = false
			cur.SearchCancel = nil
			cur.Version = version
			cur.ResultSeq = querySeq
			cur.Matches = matches
			cur.Truncated = truncated
			cur.Compiled = compiled
			cur.RegexErr = regexErr
			cur.PreviewValid = false
			shouldJump := jump &&
				reqView != nil &&
				a.view() == reqView &&
				reqView.Doc == doc &&
				a.focus == "editor" &&
				reqFocus == "editor" &&
				a.modal == nil &&
				!a.comparing() &&
				reqField != findFieldNone &&
				cur.FocusedField == reqField &&
				selectionsEqual(reqView.Selections, reqSelections)
			a.reconcileEditorFindCurrent(cur, source, shouldJump, shouldJump)
			a.invalidate()
		})
	}()
}

func (a *App) reconcileEditorFindCurrent(f *editorFindState, source string, jump, inclusive bool) {
	if len(f.Matches) == 0 {
		f.clearActiveMatch()
		return
	}
	v := a.view()
	pos := 0
	if v != nil && v.Doc == f.Doc && len(v.Selections) > 0 {
		lo, hi := v.Selections[0].Range()
		pos = lo
		if !inclusive {
			pos = hi
		}
		if inclusive && f.HasTypingAnchor {
			pos = f.TypingAnchor
		}
	}
	idx := sort.Search(len(f.Matches), func(i int) bool {
		return f.Matches[i].Start >= pos
	})
	var chosen editorFindMatch
	if idx < len(f.Matches) {
		chosen = f.Matches[idx]
		f.setActiveMatch(idx, chosen)
	} else if f.Truncated {
		var scopes []editorFindMatch
		var b *text.Buffer
		if f.Doc != nil && f.Doc.Buffer != nil {
			b = f.Doc.Buffer
			scopes = a.editorFindScopes(b)
		}
		if m, _, ok := a.findMatchInSource(b, source, f.Query, f.CaseSensitive, f.WholeWord, f.Regex, f.InSelection, f.Compiled, scopes, pos, false, false); ok {
			chosen = m
			f.setActiveMatch(indexInCachedMatches(f.Matches, m), m)
		} else {
			chosen = f.Matches[0]
			f.setActiveMatch(0, chosen)
		}
	} else {
		chosen = f.Matches[0]
		f.setActiveMatch(0, chosen)
	}
	if jump && v != nil && v.Doc == f.Doc {
		v.Selections = []text.Selection{snapMatchSelection(source, chosen.Start, chosen.End)}
		a.recordFindMatchLanding(v.Doc, chosen, f.Query, f.Regex)
		a.reveal()
	}
}

func (a *App) ensureEditorFindSync() bool {
	f := a.syncEditorFindToActiveDoc()
	if f == nil || f.Doc == nil || f.Doc.Buffer == nil {
		return false
	}
	b := f.Doc.Buffer
	if f.resultsFresh(b) && !f.Searching && f.SearchDue.IsZero() {
		return true
	}
	a.cancelEditorFindAsync(f)
	scopes := a.editorFindScopes(b)
	source := b.String()
	matches, truncated, compiled, regexErr := computeEditorFindMatches(source, f.Query, f.CaseSensitive, f.WholeWord, f.Regex, f.InSelection, scopes)
	f.Version = b.Version
	f.ResultSeq = f.QuerySeq
	f.Matches = matches
	f.Truncated = truncated
	f.Compiled = compiled
	f.RegexErr = regexErr
	f.PreviewValid = false
	if len(f.Matches) == 0 {
		f.clearActiveMatch()
	} else if f.Current >= 0 && f.Current < len(f.Matches) {
		f.setActiveMatch(f.Current, f.Matches[f.Current])
	} else if f.HasActive {
		a.reconcileEditorFindCurrent(f, source, false, true)
	} else {
		f.setActiveMatch(0, f.Matches[0])
	}
	return true
}

func (a *App) stepEditorFind(previous bool) bool {
	if !a.ensureEditorFindSync() {
		return false
	}
	f := a.editorFind
	if len(f.Matches) == 0 {
		f.clearActiveMatch()
		return false
	}
	v := a.view()
	if v == nil || v.Doc != f.Doc {
		return false
	}
	source := v.Doc.Buffer.String()
	lo, hi := v.Selections[0].Range()
	var nextM editorFindMatch
	nextIdx := -1

	activeM, hasActive := f.activeMatch()
	onActive := false
	if hasActive {
		cur := snapMatchSelection(source, activeM.Start, activeM.End)
		curLo, curHi := cur.Range()
		onActive = curLo == lo && curHi == hi
	}

	if !f.Truncated {
		if onActive && f.Current >= 0 && f.Current < len(f.Matches) {
			if previous {
				nextIdx = (f.Current - 1 + len(f.Matches)) % len(f.Matches)
			} else {
				nextIdx = (f.Current + 1) % len(f.Matches)
			}
		} else if previous {
			nextIdx = sort.Search(len(f.Matches), func(i int) bool { return f.Matches[i].Start >= lo }) - 1
			if nextIdx < 0 {
				nextIdx = len(f.Matches) - 1
			}
		} else {
			nextIdx = sort.Search(len(f.Matches), func(i int) bool { return f.Matches[i].Start >= hi })
			if nextIdx >= len(f.Matches) {
				nextIdx = 0
			}
		}
		nextM = f.Matches[nextIdx]
	} else {
		// Truncated match cache (>maxEditorFindMatches): use O(1) stepping within
		// the cached prefix and fall back to full-document navigation at or past the boundary.
		fastHit := false
		if onActive && f.Current >= 0 && f.Current < len(f.Matches) {
			if !previous && f.Current+1 < len(f.Matches) {
				nextIdx = f.Current + 1
				nextM = f.Matches[nextIdx]
				fastHit = true
			} else if previous && f.Current > 0 {
				nextIdx = f.Current - 1
				nextM = f.Matches[nextIdx]
				fastHit = true
			}
		}
		if !fastHit {
			scopes := a.editorFindScopes(v.Doc.Buffer)
			pos := hi
			strictAfter := false
			if previous {
				pos = lo
				if onActive {
					pos = activeM.Start
				}
			} else if onActive {
				if activeM.Start == activeM.End {
					pos = activeM.Start
					strictAfter = true
				} else {
					pos = activeM.End
				}
			}
			m, _, ok := a.findMatchInSource(v.Doc.Buffer, source, f.Query, f.CaseSensitive, f.WholeWord, f.Regex, f.InSelection, f.Compiled, scopes, pos, previous, strictAfter)
			if !ok {
				f.clearActiveMatch()
				return false
			}
			nextM = m
			nextIdx = indexInCachedMatches(f.Matches, m)
		}
	}

	f.setActiveMatch(nextIdx, nextM)
	v.Selections = []text.Selection{snapMatchSelection(source, nextM.Start, nextM.End)}
	a.recordFindMatchLanding(v.Doc, nextM, f.Query, f.Regex)
	f.TypingAnchor = nextM.Start
	f.HasTypingAnchor = true
	a.reveal()
	return true
}

// selectFileMatch selects the next or previous match using the current find options.
func (a *App) selectFileMatch(query string, previous, inclusive bool) int {
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil || query == "" {
		return -1
	}
	b := v.Doc.Buffer
	source := b.String()
	lo, hi := v.Selections[0].Range()
	position := hi
	if inclusive || previous {
		position = lo
	}
	strictAfter := !previous && !inclusive && lo == hi &&
		a.findZeroWidth.Valid &&
		a.findZeroWidth.Doc == v.Doc &&
		a.findZeroWidth.Version == b.Version &&
		a.findZeroWidth.Offset == lo &&
		a.findZeroWidth.Query == query &&
		a.findZeroWidth.Regex == a.findRegex
	m, index, ok := a.findMatchInSource(b, source, query, a.findCase, a.findWord, a.findRegex, false, nil, nil, position, previous, strictAfter)
	if !ok {
		return -1
	}
	v.Selections = []text.Selection{snapMatchSelection(source, m.Start, m.End)}
	a.recordFindMatchLanding(v.Doc, m, query, a.findRegex)
	a.reveal()
	return index
}

func (a *App) repeatFind(previous bool) {
	if a.editorFind != nil && a.editorFind.Query != "" {
		a.focus = "editor"
		if !a.stepEditorFind(previous) {
			a.notify("No match")
		}
		return
	}
	if a.search.findQuery == "" {
		a.find(false)
		return
	}
	a.focus = "editor"
	if a.selectFileMatch(a.search.findQuery, previous, false) < 0 {
		a.notify("No match")
	}
}

func (a *App) selectAllEditorFindMatches() {
	if !a.ensureEditorFindSync() {
		return
	}
	f := a.editorFind
	if len(f.Matches) == 0 {
		a.notify("No matches")
		return
	}
	v := a.view()
	if v == nil || v.Doc != f.Doc {
		return
	}
	b := v.Doc.Buffer
	source := b.String()
	limit := min(len(f.Matches), maxEditorFindMultiCursors)
	sels := make([]text.Selection, 0, limit)
	for i := 0; i < limit; i++ {
		m := f.Matches[i]
		sels = append(sels, snapMatchSelection(source, m.Start, m.End))
		if len(v.Folds.Folds) > 0 {
			r0, _ := b.Position(m.Start)
			r1, _ := b.Position(m.End)
			v.Folds.UnfoldContaining(r0)
			if r1 != r0 {
				v.Folds.UnfoldContaining(r1)
			}
		}
	}
	v.Selections = text.NormalizeSelections(sels)
	b.BreakUndoGroup()
	f.FocusedField = findFieldNone
	a.focus = "editor"
	a.reveal()
	if len(f.Matches) > limit {
		a.notify(fmt.Sprintf("Selected first %d of %d matches as cursors", limit, len(f.Matches)))
	} else {
		a.notify(fmt.Sprintf("Selected %d match(es) as cursors", len(v.Selections)))
	}
}

func (a *App) replaceCurrentEditorFind() {
	if !a.ensureEditorFindSync() {
		return
	}
	f := a.editorFind
	if f.Doc == nil || a.requireDocumentWritable(f.Doc) {
		return
	}
	if f.RegexErr != "" {
		a.notify("Invalid regex: " + f.RegexErr)
		return
	}
	m, ok := f.activeMatch()
	if !ok {
		a.notify("No match to replace")
		return
	}
	v := a.view()
	if v == nil || v.Doc != f.Doc {
		return
	}
	b := f.Doc.Buffer
	source := b.String()
	rep := expandMatchReplacement(source, m, f.Compiled, f.Replace, f.Regex)
	caret := m.Start + len(rep)
	strictAdvance := m.Start == m.End && len(rep) == 0
	if !strictAdvance {
		before := append([]text.Selection(nil), v.Selections...)
		after := []text.Selection{{Anchor: caret, Head: caret}}
		if !b.Apply([]text.Edit{{Start: m.Start, End: m.End, Text: rep}}, before, after) {
			return
		}
		v.Selections = after
		f.TypingAnchor = caret
		f.HasTypingAnchor = true
		a.changed(f.Doc)
	}
	// Sync synchronously and advance to the next match after the replacement.
	if a.ensureEditorFindSync() && len(f.Matches) > 0 {
		newSource := b.String()
		idx := sort.Search(len(f.Matches), func(i int) bool {
			if strictAdvance {
				return f.Matches[i].Start > caret
			}
			return f.Matches[i].Start >= caret
		})
		var nextM editorFindMatch
		nextIdx := -1
		if idx < len(f.Matches) {
			nextM = f.Matches[idx]
			nextIdx = idx
		} else if f.Truncated {
			scopes := a.editorFindScopes(b)
			if found, _, foundOK := a.findMatchInSource(b, newSource, f.Query, f.CaseSensitive, f.WholeWord, f.Regex, f.InSelection, f.Compiled, scopes, caret, false, strictAdvance); foundOK {
				nextM = found
				nextIdx = indexInCachedMatches(f.Matches, found)
			} else {
				nextM = f.Matches[0]
				nextIdx = 0
			}
		} else {
			nextM = f.Matches[0]
			nextIdx = 0
		}
		f.setActiveMatch(nextIdx, nextM)
		v.Selections = []text.Selection{snapMatchSelection(newSource, nextM.Start, nextM.End)}
		a.recordFindMatchLanding(v.Doc, nextM, f.Query, f.Regex)
		f.TypingAnchor = nextM.Start
		f.HasTypingAnchor = true
		a.reveal()
		a.invalidate()
	}
}

func (a *App) replaceAllEditorFind() {
	if !a.ensureEditorFindSync() {
		return
	}
	f := a.editorFind
	if f.Doc == nil || a.requireDocumentWritable(f.Doc) {
		return
	}
	if f.RegexErr != "" {
		a.notify("Invalid regex: " + f.RegexErr)
		return
	}
	if len(f.Matches) == 0 {
		a.notify("No matches to replace")
		return
	}
	b := f.Doc.Buffer
	source := b.String()
	allMatches := f.Matches
	compiled := f.Compiled
	if f.Truncated {
		var regexErr string
		allMatches, _, compiled, regexErr = computeEditorFindMatchesWithLimit(source, f.Query, f.CaseSensitive, f.WholeWord, f.Regex, f.InSelection, a.editorFindScopes(b), 0)
		if regexErr != "" {
			a.notify("Invalid regex: " + regexErr)
			return
		}
	}
	edits := make([]text.Edit, 0, len(allMatches))
	for _, m := range allMatches {
		rep := expandMatchReplacement(source, m, compiled, f.Replace, f.Regex)
		edits = append(edits, text.Edit{Start: m.Start, End: m.End, Text: rep})
	}
	if len(edits) == 0 {
		a.notify("No matches to replace")
		return
	}
	// Deduplicate / drop overlapping edits (e.g. if zero-width edits collide).
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	clean := edits[:0]
	for _, ed := range edits {
		if len(clean) > 0 && (clean[len(clean)-1].End > ed.Start || clean[len(clean)-1].Start == ed.Start) {
			continue
		}
		clean = append(clean, ed)
	}
	if a.apply(clean) {
		a.ensureEditorFindSync()
		a.notify(fmt.Sprintf("Replaced %d occurrence(s)", len(clean)))
	}
}

func (a *App) editorFindActivePreview(f *editorFindState) (string, bool) {
	if f == nil || !f.ReplaceMode || f.Query == "" || f.RegexErr != "" || f.Doc == nil || f.Doc.Buffer == nil {
		return "", false
	}
	b := f.Doc.Buffer
	if !f.resultsFresh(b) {
		return "", false
	}
	m, ok := f.activeMatch()
	if !ok {
		return "", false
	}
	if f.PreviewValid &&
		f.PreviewVersion == b.Version &&
		f.PreviewStart == m.Start &&
		f.PreviewEnd == m.End &&
		f.PreviewQuery == f.Query &&
		f.PreviewReplace == f.Replace &&
		f.PreviewRegex == f.Regex {
		return f.PreviewText, true
	}
	expanded := expandMatchReplacement(b.String(), m, f.Compiled, f.Replace, f.Regex)
	f.PreviewVersion = b.Version
	f.PreviewStart = m.Start
	f.PreviewEnd = m.End
	f.PreviewQuery = f.Query
	f.PreviewReplace = f.Replace
	f.PreviewRegex = f.Regex
	f.PreviewText = expanded
	f.PreviewValid = true
	return expanded, true
}

func formatInlineReplacePreview(expanded string) string {
	if expanded == "" {
		return " → ∅"
	}
	sanitized := strings.NewReplacer("\r\n", "⏎", "\n", "⏎", "\r", "⏎", "\t", "⇥").Replace(expanded)
	return " → " + fitLabel(sanitized, maxReplacePreviewWidth)
}

// editorFindReplacePreviewForRow returns an InlineVirtualReplacePreview item for
// the active match when Replace mode is expanded and the active match ends on row.
func (a *App) editorFindReplacePreviewForRow(d *editor.Document, row int) (editor.InlineVirtual, bool) {
	f := a.editorFind
	if f == nil || f.Doc != d || !f.ReplaceMode || d == nil || d.Buffer == nil {
		return editor.InlineVirtual{}, false
	}
	if !f.resultsFresh(d.Buffer) || f.RegexErr != "" {
		return editor.InlineVirtual{}, false
	}
	m, ok := f.activeMatch()
	if !ok {
		return editor.InlineVirtual{}, false
	}
	b := d.Buffer
	endRow, endCol := b.Position(m.End)
	if endRow != row {
		return editor.InlineVirtual{}, false
	}
	expanded, ok := a.editorFindActivePreview(f)
	if !ok {
		return editor.InlineVirtual{}, false
	}
	return editor.InlineVirtual{
		ByteOffset: endCol,
		Text:       formatInlineReplacePreview(expanded),
		Kind:       editor.InlineVirtualReplacePreview,
	}, true
}

// editorFindForDoc returns the active editorFindState when its match slice matches d's current buffer and query generation.
func (a *App) editorFindForDoc(d *editor.Document) *editorFindState {
	f := a.editorFind
	if f == nil || d == nil || d.Buffer == nil || f.Doc != d || !f.resultsFresh(d.Buffer) {
		return nil
	}
	return f
}

func editorFindMatchAt(f *editorFindState, pos, end int, cursor *int) (matched, active bool) {
	if f == nil || (len(f.Matches) == 0 && !f.HasActive) {
		return false, false
	}
	if f.HasActive && f.Current < 0 {
		am := f.ActiveMatch
		if am.Start == am.End {
			if am.Start == pos {
				return true, true
			}
		} else if am.Start < end && am.End > pos {
			return true, true
		}
	}
	i := *cursor
	for i < len(f.Matches) && f.Matches[i].End <= pos && !(f.Matches[i].Start == f.Matches[i].End && f.Matches[i].Start == pos) {
		i++
	}
	*cursor = i
	if i >= len(f.Matches) {
		return false, false
	}
	m := f.Matches[i]
	if m.Start == m.End {
		if m.Start == pos {
			return true, i == f.Current
		}
		return false, false
	}
	if m.Start < end && m.End > pos {
		return true, i == f.Current
	}
	return false, false
}

func editorFindScopeAt(scopes []text.Mark, pos int, cursor *int) bool {
	if len(scopes) == 0 {
		return false
	}
	i := *cursor
	for i < len(scopes) && scopes[i].End <= pos {
		i++
	}
	*cursor = i
	return i < len(scopes) && pos >= scopes[i].Start && pos < scopes[i].End
}

func (a *App) toggleEditorFindScope() {
	f := a.editorFind
	if f == nil || f.Doc == nil || f.Doc.Buffer == nil {
		return
	}
	if f.InSelection {
		f.InSelection = false
		a.clearEditorFindScopes(f.Doc.Buffer)
		a.refreshEditorFind(true, true)
		return
	}
	v := a.view()
	if v == nil || v.Doc != f.Doc || !a.captureEditorFindScopes(v) {
		a.notify("Select text first to search in selection")
		return
	}
	f.InSelection = true
	a.refreshEditorFind(true, true)
}

func (a *App) insertEditorFind(s string) {
	f := a.editorFind
	if f == nil || f.FocusedField == findFieldNone {
		return
	}
	if f.FocusedField == findFieldQuery {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")
		if s == "" {
			return
		}
		f.QueryCursor = max(0, min(f.QueryCursor, len(f.Query)))
		f.Query = f.Query[:f.QueryCursor] + s + f.Query[f.QueryCursor:]
		f.QueryCursor += len(s)
		a.refreshEditorFind(true, true)
		return
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", `\n`)
	if s == "" {
		return
	}
	f.ReplaceCursor = max(0, min(f.ReplaceCursor, len(f.Replace)))
	f.Replace = f.Replace[:f.ReplaceCursor] + s + f.Replace[f.ReplaceCursor:]
	f.ReplaceCursor += len(s)
	f.PreviewValid = false
	a.findReplace = f.Replace
}

func isFindWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func editorFindPrevWord(s string, pos int) int {
	pos = max(0, min(pos, len(s)))
	for pos > 0 {
		prev := text.Prev(s, pos)
		r, _ := utf8.DecodeRuneInString(s[prev:pos])
		if !unicode.IsSpace(r) {
			break
		}
		pos = prev
	}
	if pos == 0 {
		return 0
	}
	prev := text.Prev(s, pos)
	firstRune, _ := utf8.DecodeRuneInString(s[prev:pos])
	wordClass := isFindWordRune(firstRune)
	pos = prev
	for pos > 0 {
		p := text.Prev(s, pos)
		r, _ := utf8.DecodeRuneInString(s[p:pos])
		if unicode.IsSpace(r) || isFindWordRune(r) != wordClass {
			break
		}
		pos = p
	}
	return pos
}

func editorFindNextWord(s string, pos int) int {
	pos = max(0, min(pos, len(s)))
	n := len(s)
	for pos < n {
		next := text.Next(s, pos)
		r, _ := utf8.DecodeRuneInString(s[pos:next])
		if !unicode.IsSpace(r) {
			break
		}
		pos = next
	}
	if pos >= n {
		return n
	}
	next := text.Next(s, pos)
	firstRune, _ := utf8.DecodeRuneInString(s[pos:next])
	wordClass := isFindWordRune(firstRune)
	pos = next
	for pos < n {
		nx := text.Next(s, pos)
		r, _ := utf8.DecodeRuneInString(s[pos:nx])
		if unicode.IsSpace(r) || isFindWordRune(r) != wordClass {
			break
		}
		pos = nx
	}
	return pos
}

func (a *App) editorFindKey(e *tcell.EventKey, name string) bool {
	f := a.editorFind
	if f == nil || a.modal != nil || a.terminalMenu != nil || a.pluginPopover != nil || a.comparing() {
		return false
	}
	if a.focus != "editor" || f.FocusedField == findFieldNone {
		return false
	}

	switch name {
	case "escape":
		a.closeEditorFind()
		return true
	case "ctrl+f":
		f.FocusedField = findFieldQuery
		return true
	case "ctrl+h":
		if !f.ReplaceMode {
			f.ReplaceMode = true
			f.FocusedField = findFieldReplace
		} else if f.FocusedField == findFieldQuery {
			f.FocusedField = findFieldReplace
		} else {
			f.ReplaceMode = false
			f.FocusedField = findFieldQuery
		}
		f.PreviewValid = false
		return true
	case "tab":
		if !f.ReplaceMode {
			f.ReplaceMode = true
			f.FocusedField = findFieldReplace
		} else if f.FocusedField == findFieldQuery {
			f.FocusedField = findFieldReplace
		} else {
			f.FocusedField = findFieldQuery
		}
		return true
	case "shift+tab":
		if f.ReplaceMode && f.FocusedField == findFieldReplace {
			f.FocusedField = findFieldQuery
		} else if f.ReplaceMode {
			f.FocusedField = findFieldReplace
		}
		return true
	case "alt+c":
		f.CaseSensitive = !f.CaseSensitive
		a.refreshEditorFind(true, true)
		return true
	case "alt+w":
		f.WholeWord = !f.WholeWord
		a.refreshEditorFind(true, true)
		return true
	case "alt+r":
		f.Regex = !f.Regex
		a.refreshEditorFind(true, true)
		return true
	case "alt+l":
		a.toggleEditorFindScope()
		return true
	case "alt+enter":
		a.selectAllEditorFindMatches()
		return true
	case "alt+a", "ctrl+alt+enter":
		if f.ReplaceMode {
			a.replaceAllEditorFind()
			return true
		}
		return true
	case "f3":
		a.stepEditorFind(false)
		return true
	case "shift+f3":
		a.stepEditorFind(true)
		return true
	case "enter":
		if f.FocusedField == findFieldReplace {
			a.replaceCurrentEditorFind()
		} else {
			a.stepEditorFind(false)
		}
		return true
	case "shift+enter":
		a.stepEditorFind(true)
		return true
	case "down":
		if f.FocusedField == findFieldQuery && f.ReplaceMode {
			f.FocusedField = findFieldReplace
		} else {
			a.stepEditorFind(false)
		}
		return true
	case "up":
		if f.FocusedField == findFieldReplace {
			f.FocusedField = findFieldQuery
		} else {
			a.stepEditorFind(true)
		}
		return true
	case "ctrl+v":
		a.readClipboard()
		return true
	case "ctrl+c":
		if f.FocusedField == findFieldQuery && f.Query != "" {
			a.writeClipboard(f.Query, false)
		} else if f.FocusedField == findFieldReplace && f.Replace != "" {
			a.writeClipboard(f.Replace, false)
		}
		return true
	case "ctrl+w", "alt+backspace", "alt+backspace2":
		if f.FocusedField == findFieldQuery {
			if f.QueryCursor > 0 {
				prev := editorFindPrevWord(f.Query, f.QueryCursor)
				f.Query = f.Query[:prev] + f.Query[f.QueryCursor:]
				f.QueryCursor = prev
				a.refreshEditorFind(true, true)
			}
		} else if f.ReplaceCursor > 0 {
			prev := editorFindPrevWord(f.Replace, f.ReplaceCursor)
			f.Replace = f.Replace[:prev] + f.Replace[f.ReplaceCursor:]
			f.ReplaceCursor = prev
			f.PreviewValid = false
			a.findReplace = f.Replace
		}
		return true
	case "ctrl+left", "alt+left":
		if f.FocusedField == findFieldQuery {
			f.QueryCursor = editorFindPrevWord(f.Query, f.QueryCursor)
		} else {
			f.ReplaceCursor = editorFindPrevWord(f.Replace, f.ReplaceCursor)
		}
		return true
	case "ctrl+right", "alt+right":
		if f.FocusedField == findFieldQuery {
			f.QueryCursor = editorFindNextWord(f.Query, f.QueryCursor)
		} else {
			f.ReplaceCursor = editorFindNextWord(f.Replace, f.ReplaceCursor)
		}
		return true
	case "ctrl+u":
		if f.FocusedField == findFieldQuery {
			f.Query, f.QueryCursor, f.QueryOffset = "", 0, 0
			if v := a.view(); v != nil && len(v.Selections) > 0 {
				lo, _ := v.Selections[0].Range()
				f.TypingAnchor = lo
				f.HasTypingAnchor = true
			}
			a.refreshEditorFind(false, true)
		} else {
			f.Replace, f.ReplaceCursor, f.ReplaceOffset = "", 0, 0
			f.PreviewValid = false
			a.findReplace = ""
		}
		return true
	case "backspace", "backspace2":
		if f.FocusedField == findFieldQuery {
			if f.QueryCursor > 0 {
				prev := text.Prev(f.Query, f.QueryCursor)
				f.Query = f.Query[:prev] + f.Query[f.QueryCursor:]
				f.QueryCursor = prev
				a.refreshEditorFind(true, true)
			}
		} else if f.ReplaceCursor > 0 {
			prev := text.Prev(f.Replace, f.ReplaceCursor)
			f.Replace = f.Replace[:prev] + f.Replace[f.ReplaceCursor:]
			f.ReplaceCursor = prev
			f.PreviewValid = false
			a.findReplace = f.Replace
		}
		return true
	case "delete":
		if f.FocusedField == findFieldQuery {
			if f.QueryCursor < len(f.Query) {
				next := text.Next(f.Query, f.QueryCursor)
				f.Query = f.Query[:f.QueryCursor] + f.Query[next:]
				a.refreshEditorFind(true, true)
			}
		} else if f.ReplaceCursor < len(f.Replace) {
			next := text.Next(f.Replace, f.ReplaceCursor)
			f.Replace = f.Replace[:f.ReplaceCursor] + f.Replace[next:]
			f.PreviewValid = false
			a.findReplace = f.Replace
		}
		return true
	case "left":
		if f.FocusedField == findFieldQuery {
			f.QueryCursor = text.Prev(f.Query, f.QueryCursor)
		} else {
			f.ReplaceCursor = text.Prev(f.Replace, f.ReplaceCursor)
		}
		return true
	case "right":
		if f.FocusedField == findFieldQuery {
			f.QueryCursor = text.Next(f.Query, f.QueryCursor)
		} else {
			f.ReplaceCursor = text.Next(f.Replace, f.ReplaceCursor)
		}
		return true
	case "home", "ctrl+a":
		if f.FocusedField == findFieldQuery {
			f.QueryCursor = 0
		} else {
			f.ReplaceCursor = 0
		}
		return true
	case "end", "ctrl+e":
		if f.FocusedField == findFieldQuery {
			f.QueryCursor = len(f.Query)
		} else {
			f.ReplaceCursor = len(f.Replace)
		}
		return true
	}

	// Let global workbench navigation keys pass through to App.key cleanly.
	if name == "f1" || name == "f4" || name == "f6" {
		return false
	}
	if id := a.bindings[name]; id == "app.quit" || id == "file.save" || id == "file.open" || id == "file.quickOpen" ||
		id == "view.panel" || id == "view.hidePanel" || id == "view.sidebar" || id == "search.workspace" {
		return false
	}
	if e.Key() == tcell.KeyRune && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 && e.Str() != "" {
		a.insertEditorFind(e.Str())
		return true
	}
	return true
}

func (a *App) editorFindMouse(x, y int, fresh bool, wheel int) bool {
	f := a.editorFind
	if f == nil || a.modal != nil || a.terminalMenu != nil || a.pluginPopover != nil || a.comparing() {
		return false
	}
	if !f.Rect.contains(x, y) {
		if fresh && f.FocusedField != findFieldNone {
			// Clicking outside the floating bar returns focus cleanly to the clicked target
			// without closing the find bar (non-blocking).
			f.FocusedField = findFieldNone
		}
		return false
	}
	if wheel != 0 {
		a.stepEditorFind(wheel < 0)
		return true
	}
	if !fresh {
		switch {
		case f.ToggleRepRect.contains(x, y):
			a.hoverHint = "Toggle Replace (Ctrl+H)"
		case f.CaseRect.contains(x, y):
			a.hoverHint = "Match Case (Alt+C)"
		case f.WordRect.contains(x, y):
			a.hoverHint = "Match Whole Word (Alt+W)"
		case f.RegexRect.contains(x, y):
			a.hoverHint = "Use Regular Expression (Alt+R)"
		case f.ScopeRect.contains(x, y):
			a.hoverHint = "Find in Selection (Alt+L)"
		case f.PrevRect.contains(x, y):
			a.hoverHint = "Previous Match (Shift+Enter / Shift+F3)"
		case f.NextRect.contains(x, y):
			a.hoverHint = "Next Match (Enter / F3)"
		case f.RepOneRect.contains(x, y):
			a.hoverHint = "Replace Current Match (Enter in Replace)"
		case f.RepAllRect.contains(x, y):
			a.hoverHint = "Replace All Matches (Alt+A)"
		case f.CloseRect.contains(x, y):
			a.hoverHint = "Close Find (Esc)"
		}
		return true
	}

	a.focus = "editor"
	switch {
	case f.CloseRect.contains(x, y):
		a.closeEditorFind()
	case f.ToggleRepRect.contains(x, y):
		f.ReplaceMode = !f.ReplaceMode
		if f.ReplaceMode {
			f.FocusedField = findFieldReplace
		} else {
			f.FocusedField = findFieldQuery
		}
		f.PreviewValid = false
	case f.CaseRect.contains(x, y):
		f.CaseSensitive = !f.CaseSensitive
		a.refreshEditorFind(true, true)
	case f.WordRect.contains(x, y):
		f.WholeWord = !f.WholeWord
		a.refreshEditorFind(true, true)
	case f.RegexRect.contains(x, y):
		f.Regex = !f.Regex
		a.refreshEditorFind(true, true)
	case f.ScopeRect.contains(x, y):
		a.toggleEditorFindScope()
	case f.PrevRect.contains(x, y):
		a.stepEditorFind(true)
	case f.NextRect.contains(x, y):
		a.stepEditorFind(false)
	case f.RepOneRect.contains(x, y):
		a.replaceCurrentEditorFind()
	case f.RepAllRect.contains(x, y):
		a.replaceAllEditorFind()
	case f.QueryRect.contains(x, y):
		f.FocusedField = findFieldQuery
		f.QueryCursor = text.Offset(f.Query, f.QueryOffset+max(0, x-f.QueryRect.X), 4)
	case f.ReplaceRect.contains(x, y):
		f.FocusedField = findFieldReplace
		f.ReplaceCursor = text.Offset(f.Replace, f.ReplaceOffset+max(0, x-f.ReplaceRect.X), 4)
	default:
		if f.FocusedField == findFieldNone {
			f.FocusedField = findFieldQuery
		}
	}
	return true
}

func (a *App) editorFindActiveMatchScreenPos(p *pane, v *editor.View, f *editorFindState) (matchX, matchEndX, matchY int, ok bool) {
	if p == nil || v == nil || f == nil || v.Doc != f.Doc || !f.resultsFresh(v.Doc.Buffer) {
		return 0, 0, 0, false
	}
	m, has := f.activeMatch()
	if !has {
		return 0, 0, 0, false
	}
	b := v.Doc.Buffer
	row, colByte := b.Position(m.Start)
	endRow, endColByte := b.Position(m.End)
	r := p.BodyRect
	gutter := a.gutter(v)
	tabSize := a.docTabSize(v.Doc)
	left := v.Left
	if a.cfg.WordWrap == "on" {
		left = 0
	}
	line := b.Line(row)
	for dy, dr := range p.EditorRows {
		if dr.Kind != editor.DisplayRowBuffer || dr.LogicalRow != row {
			continue
		}
		hasNextCont := dy+1 < len(p.EditorRows) && p.EditorRows[dy+1].Kind == editor.DisplayRowBuffer && p.EditorRows[dy+1].LogicalRow == row && p.EditorRows[dy+1].Continuation
		if colByte >= dr.StartByte && (colByte < dr.EndByte || (!hasNextCont && colByte <= dr.EndByte)) {
			startCol := editor.VisualColForOffset(line, dr, colByte, tabSize)
			eByte := dr.EndByte
			if endRow == row && endColByte < eByte {
				eByte = endColByte
			}
			endCol := editor.VisualColForOffset(line, dr, eByte, tabSize)
			if endCol <= startCol {
				endCol = startCol + 1
			}
			return r.X + gutter + startCol - left, r.X + gutter + endCol - left, r.Y + dy, true
		}
	}
	return 0, 0, 0, false
}

func (a *App) drawEditorFind() {
	f := a.syncEditorFindToActiveDoc()
	if f == nil || a.modal != nil || a.comparing() {
		return
	}
	p := a.findPane(f.PaneID)
	if p == nil || p.Kind != paneEditor || p.Hidden || p.Collapsed || p.BodyRect.W <= 0 || p.BodyRect.H <= 0 || p.ActiveDoc != f.Doc {
		p = a.activeEditorPane()
		if p != nil {
			f.PaneID = p.ID
		}
	}
	if p == nil || p.BodyRect.W < 20 || p.BodyRect.H < 3 {
		f.Rect = rect{}
		return
	}
	v := p.activeView()
	r := p.BodyRect
	sbW := a.editorScrollbarWidthForPane(p)
	availW := r.W - sbW
	if availW < 20 {
		f.Rect = rect{}
		return
	}

	narrow := availW < 46
	boxW := min(64, availW-2)
	if narrow {
		boxW = min(42, availW-1)
	}
	boxH := 3
	if narrow {
		boxH = 4
	}
	if f.ReplaceMode {
		boxH++
	}
	if boxH > r.H {
		boxH = r.H
	}
	if boxH < 3 {
		f.Rect = rect{}
		return
	}

	x := r.X + availW - boxW - 1
	if x < r.X {
		x = r.X
	}
	y := r.Y

	// Dynamic avoidance: shift below the active match when the box would cover it.
	if matchX, matchEndX, matchY, ok := a.editorFindActiveMatchScreenPos(p, v, f); ok {
		horzOverlap := matchEndX >= x && matchX < x+boxW
		// Also avoid covering a match anywhere on the same top rows when narrow or overlapping.
		if matchY >= y && matchY < y+boxH && (horzOverlap || matchY == r.Y) {
			if matchY+1+boxH <= r.Y+r.H {
				y = matchY + 1
			}
		}
	}

	f.Rect = rect{x, y, boxW, boxH}
	f.ToggleRepRect = rect{}
	f.QueryRect = rect{}
	f.ReplaceRect = rect{}
	f.CaseRect = rect{}
	f.WordRect = rect{}
	f.RegexRect = rect{}
	f.ScopeRect = rect{}
	f.PrevRect = rect{}
	f.NextRect = rect{}
	f.RepOneRect = rect{}
	f.RepAllRect = rect{}
	f.CloseRect = rect{}

	w, h := a.screen.Size()
	if !a.usesTerminalPalette() && x+1+boxW <= w && y+1+boxH <= h-1 {
		a.fill(rect{x + 1, y + 1, boxW, boxH}, a.base.Background(a.colors.shadow))
	}
	a.fill(f.Rect, a.chrome)
	borderStyle := a.chrome.Foreground(a.colors.border)
	if f.FocusedField != findFieldNone && a.focus == "editor" {
		borderStyle = a.chrome.Foreground(a.accent.GetForeground())
	}
	a.put(x, y, boxW, "╭"+strings.Repeat("─", max(0, boxW-2))+"╮", borderStyle)
	a.put(x, y+boxH-1, boxW, "╰"+strings.Repeat("─", max(0, boxW-2))+"╯", borderStyle)
	for rowY := y + 1; rowY < y+boxH-1; rowY++ {
		a.put(x, rowY, 1, "│", borderStyle)
		a.put(x+boxW-1, rowY, 1, "│", borderStyle)
	}

	// Title bar with live counter / status.
	modeLabel := "Find"
	if f.ReplaceMode {
		modeLabel = "Replace"
	}
	status := ""
	statusStyle := a.chrome.Foreground(a.accent.GetForeground())
	switch {
	case f.RegexErr != "":
		status = "invalid regex"
		statusStyle = a.chrome.Foreground(a.colors.danger).Bold(true)
	case f.Searching:
		status = "searching…"
		statusStyle = a.chrome.Foreground(a.colors.muted)
	case f.Query == "":
		status = ""
	case len(f.Matches) == 0:
		status = "0/0"
		statusStyle = a.chrome.Foreground(a.colors.danger).Bold(true)
	default:
		total := fmt.Sprintf("%d", len(f.Matches))
		if f.Truncated {
			total += "+"
		}
		if f.Current >= 0 {
			status = fmt.Sprintf("%d/%s", f.Current+1, total)
		} else if f.HasActive && f.Truncated {
			status = fmt.Sprintf(">%d/%s", len(f.Matches), total)
		} else {
			status = fmt.Sprintf("1/%s", total)
		}
	}
	if f.InSelection {
		if status != "" {
			status += " · sel"
		} else {
			status = "in sel"
		}
	}
	title := " " + modeLabel + " "
	if status != "" {
		title = " " + modeLabel + " · " + status + " "
	}
	tw := text.Width(title, 4)
	if tw < boxW-4 {
		a.put(x+2, y, tw, title, statusStyle)
	} else {
		fitted := fitLabel(title, max(1, boxW-4))
		a.put(x+2, y, max(1, boxW-4), fitted, statusStyle)
	}

	// Helper to render compact pill toggles.
	ascii := a.effectiveActivityIcons() == "ascii"
	chevClosed, chevOpen := "▸", "▾"
	prevGlyph, nextGlyph, closeGlyph, scopeGlyph := "↑", "↓", "×", "≡"
	if ascii {
		chevClosed, chevOpen = ">", "v"
		prevGlyph, nextGlyph, closeGlyph, scopeGlyph = "^", "v", "x", "S"
	}

	pillStyle := func(active bool) tcell.Style {
		if active {
			if a.usesTerminalPalette() {
				return a.chrome.Foreground(a.accent.GetForeground()).Bold(true).Reverse(true)
			}
			return a.selected.Foreground(a.accent.GetForeground()).Bold(true)
		}
		return a.chrome.Foreground(a.colors.muted)
	}

	chev := chevClosed
	if f.ReplaceMode {
		chev = chevOpen
	}
	f.ToggleRepRect = rect{x + 1, y + 1, 3, 1}
	a.put(f.ToggleRepRect.X, f.ToggleRepRect.Y, 3, " "+chev+" ", a.chrome.Foreground(a.colors.muted))

	drawControlRow := func(rowY, startX, endX int) int {
		// Place controls right-to-left: [×] [↓] [↑] [≡] [.*] [W] [Aa]
		rx := endX
		place := func(label string, st tcell.Style) rect {
			w := text.Width(label, 4)
			if rx-w < startX {
				return rect{}
			}
			rx -= w
			rr := rect{rx, rowY, w, 1}
			a.put(rr.X, rr.Y, rr.W, label, st)
			return rr
		}
		f.CloseRect = place(" "+closeGlyph+" ", a.chrome.Foreground(a.colors.muted))
		f.NextRect = place(" "+nextGlyph+" ", a.chrome)
		f.PrevRect = place(" "+prevGlyph+" ", a.chrome)
		f.ScopeRect = place(" "+scopeGlyph+" ", pillStyle(f.InSelection))
		f.RegexRect = place(" .* ", pillStyle(f.Regex))
		f.WordRect = place(" W ", pillStyle(f.WholeWord))
		f.CaseRect = place(" Aa ", pillStyle(f.CaseSensitive))
		return rx
	}

	queryFocused := f.FocusedField == findFieldQuery && a.focus == "editor" && a.modal == nil && a.terminalMenu == nil && a.pluginPopover == nil
	replaceFocused := f.FocusedField == findFieldReplace && a.focus == "editor" && a.modal == nil && a.terminalMenu == nil && a.pluginPopover == nil

	var queryRight int
	if !narrow {
		ctrlLeft := drawControlRow(y+1, x+14, x+boxW-1)
		queryRight = ctrlLeft - 1
	} else {
		queryRight = x + boxW - 2
		drawControlRow(y+2, x+1, x+boxW-1)
	}

	queryW := max(1, queryRight-(x+4))
	f.QueryRect = rect{x + 4, y + 1, queryW, 1}
	f.QueryCursor = max(0, min(f.QueryCursor, len(f.Query)))
	qCol := text.Column(f.Query, f.QueryCursor, 4)
	if qCol < f.QueryOffset {
		f.QueryOffset = qCol
	}
	if qCol >= f.QueryOffset+queryW {
		f.QueryOffset = qCol - queryW + 1
	}
	qStyle := a.inputStyle(queryFocused)
	if f.RegexErr != "" {
		qStyle = qStyle.Underline(tcell.UnderlineStyleCurly, a.colors.danger)
	}
	a.fill(f.QueryRect, qStyle)
	if f.Query == "" {
		a.put(f.QueryRect.X, f.QueryRect.Y, queryW, fitLabel("Find…", queryW), qStyle.Foreground(a.colors.muted))
	} else {
		start := text.Offset(f.Query, f.QueryOffset, 4)
		a.put(f.QueryRect.X, f.QueryRect.Y, queryW, f.Query[start:], qStyle)
	}

	if f.ReplaceMode && boxH >= 4 {
		repY := y + 2
		if narrow {
			repY = y + 3
		}
		if repY < y+boxH-1 {
			rx := x + boxW - 1
			placeRep := func(label string) rect {
				w := text.Width(label, 4)
				if rx-w < x+10 {
					return rect{}
				}
				rx -= w
				rr := rect{rx, repY, w, 1}
				st := a.chrome.Background(a.colors.raised)
				if a.usesTerminalPalette() {
					st = a.chrome
				}
				a.put(rr.X, rr.Y, rr.W, label, st)
				rx--
				return rr
			}
			f.RepAllRect = placeRep(" All ")
			f.RepOneRect = placeRep(" Rep ")
			repW := max(1, rx-(x+4))
			f.ReplaceRect = rect{x + 4, repY, repW, 1}
			f.ReplaceCursor = max(0, min(f.ReplaceCursor, len(f.Replace)))
			rCol := text.Column(f.Replace, f.ReplaceCursor, 4)
			if rCol < f.ReplaceOffset {
				f.ReplaceOffset = rCol
			}
			if rCol >= f.ReplaceOffset+repW {
				f.ReplaceOffset = rCol - repW + 1
			}
			rStyle := a.inputStyle(replaceFocused)
			a.fill(f.ReplaceRect, rStyle)
			if f.Replace == "" {
				placeholder := "Replace…"
				if f.Regex {
					placeholder = "Replace ($1, \\n)…"
				}
				a.put(f.ReplaceRect.X, f.ReplaceRect.Y, repW, fitLabel(placeholder, repW), rStyle.Foreground(a.colors.muted))
			} else {
				start := text.Offset(f.Replace, f.ReplaceOffset, 4)
				a.put(f.ReplaceRect.X, f.ReplaceRect.Y, repW, f.Replace[start:], rStyle)
			}
		}
	}

	// Bottom border: show live replace preview or concise keyboard hint.
	footer := ""
	footerStyle := a.chrome.Foreground(a.colors.muted)
	if f.RegexErr != "" {
		footer = " " + f.RegexErr + " "
		footerStyle = a.chrome.Foreground(a.colors.danger)
	} else if f.ReplaceMode {
		if expanded, ok := a.editorFindActivePreview(f); ok {
			footer = " Preview:" + formatInlineReplacePreview(expanded) + " "
			footerStyle = a.chrome.Foreground(a.colors.success)
		} else if boxW >= 34 {
			footer = " Enter replace · Alt+A all "
		}
	} else if boxW >= 42 {
		footer = " Alt+Enter multi-cursor · Ctrl+H replace "
	}
	if footer != "" && boxW >= 14 {
		fitted := fitLabel(footer, boxW-4)
		fw := text.Width(fitted, 4)
		a.put(x+2, y+boxH-1, fw, fitted, footerStyle)
	}

	if queryFocused {
		a.setCursorStyle(tcell.CursorStyleSteadyBar)
		a.screen.ShowCursor(f.QueryRect.X+max(0, min(queryW-1, qCol-f.QueryOffset)), f.QueryRect.Y)
	} else if replaceFocused && f.ReplaceRect.W > 0 {
		a.setCursorStyle(tcell.CursorStyleSteadyBar)
		a.screen.ShowCursor(f.ReplaceRect.X+max(0, min(f.ReplaceRect.W-1, text.Column(f.Replace, f.ReplaceCursor, 4)-f.ReplaceOffset)), f.ReplaceRect.Y)
	}
}
