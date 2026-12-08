package ui

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

const (
	completionMaxVisibleItems  = 200
	completionTriggerDelay     = 30 * time.Millisecond
	completionLSPDelay         = 120 * time.Millisecond
	completionLocalDelay       = 80 * time.Millisecond
	completionIncompleteDelay  = 80 * time.Millisecond
	completionResolveDelay     = 60 * time.Millisecond
	completionAcceptResolveMax = 400 * time.Millisecond
	completionActiveWinRadius  = 128 * 1024
	completionOtherDocMaxBytes = 64 * 1024
	completionOtherDocMaxCount = 8
	completionOtherDocMaxWords = 512
	completionLocalMinPrefix   = 2
)

type completionSource uint8

const (
	completionSrcLSP completionSource = iota
	completionSrcSyntax
	completionSrcBuffer
	completionSrcKeyword
	completionSrcOtherBuffer
)

type completionCandidate struct {
	Item            lsp.Completion
	Source          completionSource
	ServerKey       string
	Client          *lsp.Client
	Distance        int
	Resolved        bool
	ItemResolved    bool
	HasMainEdit     bool
	MainEdit        text.Edit
	AdditionalEdits []text.Edit
	InvalidEdit     bool
}

type completionRequestState struct {
	Doc        *editor.Document
	Version    int
	Anchor     int
	Head       int
	Snapshot   *text.Buffer
	Txns       [][]text.Edit
	Unmappable bool
}

type completionState struct {
	Doc               *editor.Document
	Version           int
	Head              int
	Selected          int
	Items             []lsp.Completion
	VisibleCandidates []completionCandidate
	VisibleAllIdx     []int
	Anchor            int
	HasAnchor         bool
	FetchHead         int
	Top               int
	Matches           [][]int
	AllItems          []completionCandidate
	Incomplete        bool
	FromLSP           bool
	TriggerChar       string
	Rect              rect
	ResolveDue        time.Time
	ResolveCancel     context.CancelFunc
}

func (a *App) cancelCompletionAccept() {
	a.completionAcceptSeq++
	if a.completionAcceptCancel != nil {
		a.completionAcceptCancel()
		a.completionAcceptCancel = nil
	}
}

func (a *App) cancelCompletion() {
	a.cancelCompletionAccept()
	if a.completionCancel != nil {
		a.completionCancel()
		a.completionCancel = nil
	}
	a.completionReq = nil
}

func (a *App) dismissCompletion() {
	a.cancelCompletion()
	if a.completion != nil && a.completion.ResolveCancel != nil {
		a.completion.ResolveCancel()
		a.completion.ResolveCancel = nil
	}
	a.completion = nil
	a.completionDue = zeroTime
	a.completionTriggerKind = 0
	a.completionTriggerChar = ""
}

func (a *App) scheduleCompletion(delay time.Duration, triggerKind int, triggerChar string) {
	if a.focus != "editor" || a.modal != nil || a.isActiveDocReadOnly() {
		return
	}
	a.completionDue = time.Now().Add(delay)
	a.completionTriggerKind = triggerKind
	a.completionTriggerChar = triggerChar
}

func (a *App) runScheduledCompletion() {
	kind := a.completionTriggerKind
	trig := a.completionTriggerChar
	if kind == 0 {
		kind = 1
	}
	a.completionDue = zeroTime
	a.completionTriggerKind = 0
	a.completionTriggerChar = ""
	a.requestCompletionWithTrigger(false, kind, trig)
}

func (a *App) requestCompletion(manual bool) {
	a.requestCompletionWithTrigger(manual, 1, "")
}

func (a *App) requestCompletionWithTrigger(manual bool, triggerKind int, triggerChar string) {
	if a.focus != "editor" || a.modal != nil || a.view() == nil {
		return
	}
	if a.isActiveDocReadOnly() {
		if manual {
			a.requireEditorWritable()
		}
		return
	}
	v := a.view()
	d := v.Doc
	head := v.Head()
	if len(v.Selections) != 1 || !v.Selections[0].Empty() {
		return
	}
	anchor := completionPrefixAnchor(d.Buffer, head)
	prefix := d.Buffer.Slice(anchor, head)
	bindings := a.capableLSPBindings(d, "completionProvider")
	hasLSP := len(bindings) > 0

	if !hasLSP {
		if !a.cfg.LocalCompletionFallback() {
			if manual {
				a.notify("Completion unavailable; check language server")
			}
			return
		}
		if !manual && utf8.RuneCountInString(prefix) < completionLocalMinPrefix {
			return
		}
		a.applyLocalCompletion(d, head, anchor, manual)
		return
	}

	triggerChars := allCompletionTriggerChars(bindings)
	if !manual && triggerKind == 1 {
		if head == 0 {
			return
		}
		prevStart := d.Buffer.Prev(head)
		prevStr := d.Buffer.Slice(prevStart, head)
		isTrig := matchesTriggerChar(triggerChars, prevStr)
		if !isTrig && !isCompletionIdentRuneString(prevStr) {
			return
		}
		if isTrig {
			triggerKind = 2
			triggerChar = prevStr
		}
	}

	version := d.Buffer.Version
	a.cancelCompletion()
	ctx, cancel := context.WithCancel(a.ctx)
	a.completionCancel = cancel
	reqState := &completionRequestState{
		Doc:      d,
		Version:  version,
		Anchor:   anchor,
		Head:     head,
		Snapshot: d.Buffer.Snapshot(),
	}
	a.completionReq = reqState
	memberCtx := isMemberTriggerContext(d.Buffer, head, triggerChar)
	pos := lsp.At(d.Buffer, head)

	type compResp struct {
		serverKey string
		client    *lsp.Client
		list      lsp.CompletionList
		err       error
	}
	resps := make([]compResp, len(bindings))
	var remaining atomic.Int32
	remaining.Store(int32(len(bindings)))
	for i, b := range bindings {
		i, b := i, b
		b.Client.Completion(ctx, d.Path, pos, triggerKind, triggerChar, func(list lsp.CompletionList, err error) {
			resps[i] = compResp{serverKey: b.ServerKey, client: b.Client, list: list, err: err}
			if remaining.Add(-1) == 0 {
				a.post(func() {
					if a.completionReq == reqState {
						a.completionReq = nil
					}
					if ctx.Err() != nil {
						return
					}
					var firstErr error
					succeeded := 0
					anyIncomplete := false
					for _, r := range resps {
						if r.err != nil {
							if firstErr == nil {
								firstErr = r.err
							}
							continue
						}
						succeeded++
						if r.list.IsIncomplete {
							anyIncomplete = true
						}
					}
					if succeeded == 0 && firstErr != nil {
						if manual {
							if a.cfg.LocalCompletionFallback() && !memberCtx {
								a.applyLocalCompletion(d, head, anchor, true)
								return
							}
							a.showError(firstErr)
						}
						return
					}
					if a.view() == nil || a.view().Doc != d || a.modal != nil || a.focus != "editor" {
						return
					}
					curHead := a.view().Head()
					if len(a.view().Selections) != 1 || !a.view().Selections[0].Empty() {
						return
					}
					// Allow results to apply smoothly if the user kept typing identifier chars
					// after the request started, as long as edits since the request version
					// can be reliably mapped.
					curAnchor := completionPrefixAnchor(d.Buffer, curHead)
					if d.Buffer.Version != version {
						if reqState.Unmappable || curAnchor != anchor || curHead < anchor {
							if a.cfg.AutoTriggerCompletion() {
								a.scheduleCompletion(completionTriggerDelay, 1, "")
							}
							return
						}
						curRow, _ := d.Buffer.Position(curHead)
						anchorRow, _ := d.Buffer.Position(anchor)
						if curRow != anchorRow {
							return
						}
					} else if curHead != head {
						return
					}

					type compKey struct {
						label      string
						kind       int
						insertText string
					}
					seenFromPrev := map[compKey]bool{}
					var candidates []completionCandidate
					anyUnmappable := false
					multiServer := len(resps) > 1
					for _, r := range resps {
						if r.err != nil {
							continue
						}
						var serverKeys []compKey
						for _, it := range r.list.Items {
							if it.Label == "" {
								continue
							}
							if multiServer {
								ins := it.InsertText
								if it.TextEdit != nil {
									ins = it.TextEdit.NewText
								}
								if ins == "" {
									ins = it.Label
								}
								k := compKey{label: it.Label, kind: it.Kind, insertText: ins}
								if seenFromPrev[k] {
									continue
								}
								serverKeys = append(serverKeys, k)
							}
							cand := completionCandidate{
								Item:      it,
								Source:    completionSrcLSP,
								ServerKey: r.serverKey,
								Client:    r.client,
							}
							resolveCompletionCandidate(&cand, reqState.Snapshot, anchor, head)
							mappedOK := true
							for _, txn := range reqState.Txns {
								if !mapCandidateThroughEdits(&cand, txn) {
									mappedOK = false
									break
								}
							}
							if !mappedOK {
								anyUnmappable = true
								continue
							}
							candidates = append(candidates, cand)
						}
						for _, k := range serverKeys {
							seenFromPrev[k] = true
						}
					}
					if anyUnmappable && len(candidates) == 0 {
						a.completion = nil
						if a.cfg.AutoTriggerCompletion() {
							a.scheduleCompletion(completionTriggerDelay, 1, "")
						}
						return
					}
					if len(candidates) == 0 && a.cfg.LocalCompletionFallback() && !memberCtx {
						a.applyLocalCompletion(d, curHead, curAnchor, manual)
						return
					}
					if len(candidates) == 0 {
						a.completion = nil
						if manual {
							a.notify("No completions")
						}
						return
					}
					st := &completionState{
						Doc:         d,
						Version:     d.Buffer.Version,
						Head:        curHead,
						Anchor:      curAnchor,
						HasAnchor:   true,
						FetchHead:   head,
						AllItems:    candidates,
						Incomplete:  anyIncomplete || anyUnmappable,
						FromLSP:     true,
						TriggerChar: triggerChar,
					}
					a.completion = st
					a.refilterCompletion()
					if a.completion == nil && manual {
						a.notify("No completions")
					}
					if a.completion != nil {
						a.clearInlineCompletion()
					}
				})
			}
		})
	}
}

func resolveCompletionCandidate(cand *completionCandidate, b *text.Buffer, anchor, head int) {
	if cand == nil || b == nil {
		return
	}
	cand.Resolved = true
	it := cand.Item
	if it.TextEdit != nil {
		rng := it.TextEdit.Range
		if rng == nil {
			rng = it.TextEdit.Replace
		}
		if rng == nil {
			rng = it.TextEdit.Insert
		}
		if rng != nil {
			edits, err := lsp.Edits(b, []lsp.TextEdit{{Range: *rng, NewText: it.TextEdit.NewText}})
			if err != nil || len(edits) != 1 {
				cand.InvalidEdit = true
				return
			}
			cand.HasMainEdit = true
			cand.MainEdit = edits[0]
		} else {
			cand.HasMainEdit = true
			cand.MainEdit = text.Edit{Start: anchor, End: head, Text: it.TextEdit.NewText}
		}
	}
	if len(it.AdditionalTextEdits) > 0 {
		edits, err := lsp.Edits(b, it.AdditionalTextEdits)
		if err != nil {
			cand.InvalidEdit = true
			return
		}
		cand.AdditionalEdits = edits
	}
}

func mapCandidateThroughEdits(cand *completionCandidate, userEdits []text.Edit) bool {
	if cand == nil || !cand.Resolved || cand.InvalidEdit || len(userEdits) == 0 {
		return cand != nil && !cand.InvalidEdit
	}
	delta := 0
	for _, raw := range userEdits {
		uStart := raw.Start + delta
		uEnd := raw.End + delta
		uDelta := len(raw.Text) - (uEnd - uStart)
		origMStart, origMEnd := -1, -1
		if cand.HasMainEdit {
			origMStart, origMEnd = cand.MainEdit.Start, cand.MainEdit.End
			if uStart < origMStart || uEnd > origMEnd {
				return false
			}
			newEnd := origMEnd + uDelta
			if newEnd < origMStart {
				return false
			}
			cand.MainEdit.End = newEnd
		}
		for i := range cand.AdditionalEdits {
			ae := &cand.AdditionalEdits[i]
			switch {
			case ae.End < uStart || (ae.End == uStart && (!cand.HasMainEdit || ae.End <= origMStart)):
				// Strictly before user edit: unchanged.
			case ae.Start > uEnd || (ae.Start == uEnd && (!cand.HasMainEdit || ae.Start >= origMEnd)):
				// Strictly after user edit: shift by delta.
				ae.Start += uDelta
				ae.End += uDelta
			default:
				// Overlaps user edit: cannot reliably map.
				return false
			}
		}
		delta += uDelta
	}
	return true
}

func (a *App) onCompletionBufferChanged(d *editor.Document) {
	if d == nil || d.Buffer == nil {
		return
	}
	a.cancelCompletionAccept()
	lastEdits := d.Buffer.LastEdits
	if req := a.completionReq; req != nil {
		if req.Doc != d || len(lastEdits) != 1 || strings.Contains(lastEdits[0].Text, "\n") {
			req.Unmappable = true
			a.cancelCompletion()
		} else {
			e := lastEdits[0]
			if e.Start < req.Anchor || e.End > req.Head {
				req.Unmappable = true
				a.cancelCompletion()
			} else {
				req.Txns = append(req.Txns, append([]text.Edit(nil), lastEdits...))
				req.Head += len(e.Text) - (e.End - e.Start)
			}
		}
	}
	c := a.completion
	if c == nil || c.Doc != d {
		return
	}
	if !a.completionPreserving {
		a.completion = nil
		return
	}
	if len(lastEdits) == 0 {
		return
	}
	if !c.FromLSP {
		return
	}
	// Map every resolved LSP candidate's primary & additional edits through the
	// buffer transaction. If any candidate cannot be reliably mapped, drop it; if
	// none remain (or edits became unmappable), discard stale popup and refetch.
	mapped := c.AllItems[:0]
	dropped := false
	for _, cand := range c.AllItems {
		if !cand.Resolved {
			// Directly injected test state without a request snapshot: resolve now if still unedited.
			mapped = append(mapped, cand)
			continue
		}
		cp := cand
		if len(cand.AdditionalEdits) > 0 {
			cp.AdditionalEdits = append([]text.Edit(nil), cand.AdditionalEdits...)
		}
		if mapCandidateThroughEdits(&cp, lastEdits) {
			mapped = append(mapped, cp)
		} else {
			dropped = true
		}
	}
	c.AllItems = mapped
	if dropped {
		c.Incomplete = true
	}
	if len(c.AllItems) == 0 {
		a.completion = nil
		if a.cfg.AutoTriggerCompletion() {
			a.scheduleCompletion(completionTriggerDelay, 1, "")
		}
	}
}

func (a *App) applyLocalCompletion(d *editor.Document, head, anchor int, manual bool) {
	candidates := a.collectLocalCompletions(d, head, anchor)
	if len(candidates) == 0 {
		a.completion = nil
		if manual {
			a.notify("No completions")
		}
		return
	}
	st := &completionState{
		Doc:       d,
		Version:   d.Buffer.Version,
		Head:      head,
		Anchor:    anchor,
		HasAnchor: true,
		FetchHead: head,
		AllItems:  candidates,
		FromLSP:   false,
	}
	a.completion = st
	a.refilterCompletion()
	if a.completion == nil && manual {
		a.notify("No completions")
	}
	if a.completion != nil {
		a.clearInlineCompletion()
	}
}

// collectLocalCompletions gathers LSP-free completions from:
//  1. Tree-sitter AST symbols of the current document (pre-extracted off UI thread)
//  2. Bounded ±128 KiB word scan around the cursor in the current buffer
//  3. Built-in language keywords for the file type
//  4. Bounded identifier scan of other open buffers (same extension first)
func (a *App) collectLocalCompletions(d *editor.Document, head, anchor int) []completionCandidate {
	b := d.Buffer
	prefix := b.Slice(anchor, head)
	seen := make(map[string]int, 128)
	out := make([]completionCandidate, 0, 128)

	add := func(cand completionCandidate) {
		label := cand.Item.Label
		if label == "" {
			return
		}
		if idx, ok := seen[label]; ok {
			// Keep higher-priority source or closer occurrence.
			if cand.Source < out[idx].Source || (cand.Source == out[idx].Source && cand.Distance < out[idx].Distance) {
				out[idx] = cand
			}
			return
		}
		seen[label] = len(out)
		out = append(out, cand)
	}

	// 1. Tree-sitter AST symbols (already parsed asynchronously in runHighlight).
	if st := a.syntaxDocs[d]; st != nil && len(st.symbols) > 0 {
		for _, sym := range st.symbols {
			if sym.Name == prefix && sym.Offset >= anchor && sym.Offset <= head {
				continue
			}
			add(completionCandidate{
				Item: lsp.Completion{
					Label:  sym.Name,
					Kind:   sym.Kind,
					Detail: sym.Detail,
				},
				Source:   completionSrcSyntax,
				Distance: abs(sym.Offset - head),
			})
		}
	}

	// 2. Bounded window word scan around cursor in active buffer.
	winStart := max(0, head-completionActiveWinRadius)
	winEnd := min(b.Len(), head+completionActiveWinRadius)
	if winStart > 0 {
		winStart = b.Next(winStart)
	}
	if winEnd < b.Len() {
		winEnd = b.Prev(winEnd)
	}
	if winStart < winEnd {
		window := b.Slice(winStart, winEnd)
		scanBufferIdentifiers(window, winStart, anchor, head, func(word string, off int) {
			add(completionCandidate{
				Item: lsp.Completion{
					Label:  word,
					Kind:   1, // Text
					Detail: "word",
				},
				Source:   completionSrcBuffer,
				Distance: abs(off - head),
			})
		})
	}

	// 3. Language keywords.
	for _, kw := range syntax.KeywordsForPath(d.Path) {
		add(completionCandidate{
			Item: lsp.Completion{
				Label:  kw,
				Kind:   14, // Keyword
				Detail: "keyword",
			},
			Source:   completionSrcKeyword,
			Distance: 1 << 29,
		})
	}

	// 4. Other open documents (same extension prioritized, strictly bounded).
	curExt := strings.ToLower(filepath.Ext(d.Path))
	others := make([]*editor.Document, 0, len(a.docs))
	for _, od := range a.docs {
		if od == nil || od == d || od.Buffer == nil {
			continue
		}
		others = append(others, od)
	}
	sort.SliceStable(others, func(i, j int) bool {
		sameI := curExt != "" && strings.ToLower(filepath.Ext(others[i].Path)) == curExt
		sameJ := curExt != "" && strings.ToLower(filepath.Ext(others[j].Path)) == curExt
		return sameI && !sameJ
	})
	addedOther := 0
	for i, od := range others {
		if i >= completionOtherDocMaxCount || addedOther >= completionOtherDocMaxWords {
			break
		}
		detail := filepath.Base(od.Path)
		if detail == "" || detail == "." {
			detail = "buffer"
		}
		if st := a.syntaxDocs[od]; st != nil && len(st.symbols) > 0 {
			for _, sym := range st.symbols {
				if addedOther >= completionOtherDocMaxWords {
					break
				}
				if _, exists := seen[sym.Name]; exists {
					continue
				}
				add(completionCandidate{
					Item: lsp.Completion{
						Label:  sym.Name,
						Kind:   sym.Kind,
						Detail: detail,
					},
					Source:   completionSrcOtherBuffer,
					Distance: 1 << 30,
				})
				addedOther++
			}
		}
		limit := min(od.Buffer.Len(), completionOtherDocMaxBytes)
		if limit > 0 {
			if limit < od.Buffer.Len() {
				limit = od.Buffer.Prev(limit)
			}
			scanBufferIdentifiers(od.Buffer.Slice(0, limit), 0, -1, -1, func(word string, _ int) {
				if addedOther >= completionOtherDocMaxWords {
					return
				}
				if _, exists := seen[word]; exists {
					return
				}
				add(completionCandidate{
					Item: lsp.Completion{
						Label:  word,
						Kind:   1,
						Detail: detail,
					},
					Source:   completionSrcOtherBuffer,
					Distance: 1 << 30,
				})
				addedOther++
			})
		}
	}

	return out
}

func scanBufferIdentifiers(src string, baseOffset, excludeStart, excludeEnd int, emit func(word string, offset int)) {
	i := 0
	n := len(src)
	for i < n {
		r, sz := utf8.DecodeRuneInString(src[i:])
		if !isIdentStartRune(r) {
			i += sz
			continue
		}
		start := i
		i += sz
		for i < n {
			r2, sz2 := utf8.DecodeRuneInString(src[i:])
			if !isIdentContinueRune(r2) {
				break
			}
			i += sz2
		}
		wordLen := i - start
		if wordLen < 2 || wordLen > 80 {
			continue
		}
		absStart := baseOffset + start
		absEnd := baseOffset + i
		// Skip the exact token currently being edited at the cursor.
		if excludeStart >= 0 && absStart <= excludeEnd && absEnd >= excludeStart {
			continue
		}
		emit(src[start:i], absStart)
	}
}

func isIdentStartRune(r rune) bool {
	return unicode.IsLetter(r) || r == '_'
}

func isIdentContinueRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

func isCompletionIdentRuneString(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !isIdentContinueRune(r) {
			return false
		}
	}
	return true
}

func completionPrefixAnchor(b *text.Buffer, head int) int {
	lo := head
	for lo > 0 {
		p := b.Prev(lo)
		r, _ := utf8.DecodeRuneInString(b.Slice(p, lo))
		if !isIdentContinueRune(r) {
			break
		}
		lo = p
	}
	return lo
}

func matchesTriggerChar(triggers []string, typed string) bool {
	if typed == "" {
		return false
	}
	for _, t := range triggers {
		if t == typed {
			return true
		}
	}
	return false
}

func isMemberTriggerContext(b *text.Buffer, head int, triggerChar string) bool {
	if triggerChar == "." || triggerChar == ":" || triggerChar == ">" {
		return true
	}
	anchor := completionPrefixAnchor(b, head)
	if anchor <= 0 {
		return false
	}
	prev := b.ByteAt(anchor - 1)
	if prev == '.' {
		return true
	}
	if prev == ':' && anchor >= 2 && b.ByteAt(anchor-2) == ':' {
		return true
	}
	if prev == '>' && anchor >= 2 && b.ByteAt(anchor-2) == '-' {
		return true
	}
	return false
}

type scoredCompletion struct {
	cand  completionCandidate
	score int
	order int
}

// scoreCompletionCandidate scores candidate against prefix (empty prefix matches all).
func scoreCompletionCandidate(cand completionCandidate, prefix, lowerPrefix string, prefixRunes []rune) (int, bool) {
	target := cand.Item.FilterText
	if target == "" {
		target = cand.Item.Label
	}
	if prefix == "" {
		score := sourceBaseScore(cand.Source)
		if cand.Item.Preselect {
			score += 500
		}
		if cand.Item.Deprecated {
			score -= 500
		}
		return score, true
	}
	lowerTarget := strings.ToLower(target)
	var score int
	switch {
	case target == prefix:
		score = 12000
	case lowerTarget == lowerPrefix:
		score = 11000
	case strings.HasPrefix(target, prefix):
		score = 9500 - min(400, len(target)*2)
	case strings.HasPrefix(lowerTarget, lowerPrefix):
		score = 8500 - min(400, len(target)*2)
	default:
		if camelBonus, ok := camelPrefixScore(target, prefix); ok {
			score = 7200 + camelBonus - min(300, len(target))
		} else if idx := strings.Index(lowerTarget, lowerPrefix); idx >= 0 {
			bonus := 0
			if idx > 0 && isCompletionBoundary(target, idx) {
				bonus = 350
			}
			score = 5800 + bonus - min(300, idx*4+len(target))
		} else if isASCII(lowerPrefix) && isASCII(lowerTarget) {
			part, ok := fzfScoreASCII(lowerTarget, lowerPrefix)
			if !ok {
				return 0, false
			}
			score = 3200 + part
		} else {
			part, ok := fzfScoreRunes(lowerTarget, prefixRunes)
			if !ok {
				return 0, false
			}
			score = 3200 + part
		}
	}
	score += sourceBaseScore(cand.Source)
	if cand.Item.Preselect {
		score += 400
	}
	if cand.Item.Deprecated {
		score -= 800
	}
	if cand.Source == completionSrcBuffer || cand.Source == completionSrcSyntax {
		// Closer occurrences in the active buffer get a gentle proximity boost.
		prox := max(0, 120-cand.Distance/128)
		score += prox
	}
	return score, true
}

func sourceBaseScore(src completionSource) int {
	switch src {
	case completionSrcLSP:
		return 300
	case completionSrcSyntax:
		return 180
	case completionSrcBuffer:
		return 120
	case completionSrcKeyword:
		return 80
	default:
		return 40
	}
}

func isCompletionBoundary(s string, idx int) bool {
	if idx <= 0 || idx >= len(s) {
		return false
	}
	prev := s[idx-1]
	cur := s[idx]
	if prev == '_' || prev == '-' || prev == '.' || prev == '/' || prev == ':' {
		return true
	}
	return prev >= 'a' && prev <= 'z' && cur >= 'A' && cur <= 'Z'
}

// camelPrefixScore checks whether prefix matches word boundary initials (e.g. "rfC" -> "refilterCompletion").
func camelPrefixScore(target, prefix string) (int, bool) {
	if len(prefix) < 2 || !isASCII(target) || !isASCII(prefix) {
		return 0, false
	}
	lowerPrefix := strings.ToLower(prefix)
	j := 0
	score := 0
	for i := 0; i < len(target) && j < len(lowerPrefix); i++ {
		if i > 0 && !isCompletionBoundary(target, i) {
			continue
		}
		ch := target[i]
		if ch >= 'A' && ch <= 'Z' {
			ch += 'a' - 'A'
		}
		if ch == lowerPrefix[j] {
			score += 60
			if target[i] == prefix[j] {
				score += 20
			}
			j++
		}
	}
	if j != len(lowerPrefix) {
		return 0, false
	}
	return score, true
}

// refilterCompletion updates c.Items and c.Matches in-place from c.AllItems
// against the current prefix [c.Anchor, head), preserving selection when possible.
func (a *App) refilterCompletion() {
	c := a.completion
	if c == nil || a.view() == nil || a.view().Doc != c.Doc {
		a.completion = nil
		return
	}
	b := c.Doc.Buffer
	head := a.view().Head()
	if !c.HasAnchor {
		c.Anchor = completionPrefixAnchor(b, c.Head)
		c.HasAnchor = true
	}
	if len(c.AllItems) == 0 && len(c.Items) > 0 {
		c.AllItems = make([]completionCandidate, len(c.Items))
		for i, it := range c.Items {
			c.AllItems[i] = completionCandidate{Item: it, Source: completionSrcLSP}
		}
	}
	if c.FromLSP && c.Version == b.Version {
		for i := range c.AllItems {
			if !c.AllItems[i].Resolved {
				resolveCompletionCandidate(&c.AllItems[i], b, c.Anchor, c.Head)
			}
		}
	}
	if head < c.Anchor || head > b.Len() {
		a.completion = nil
		return
	}
	anchorRow, _ := b.Position(c.Anchor)
	headRow, _ := b.Position(head)
	if anchorRow != headRow {
		a.completion = nil
		return
	}

	prevSelectedLabel := ""
	if c.Selected >= 0 && c.Selected < len(c.Items) {
		prevSelectedLabel = c.Items[c.Selected].Label
	}

	prefix := b.Slice(c.Anchor, head)
	lowerPrefix := strings.ToLower(prefix)
	var prefixRunes []rune
	if !isASCII(lowerPrefix) {
		prefixRunes = []rune(lowerPrefix)
	}

	scored := make([]scoredCompletion, 0, len(c.AllItems))
	for i, cand := range c.AllItems {
		score, ok := scoreCompletionCandidate(cand, prefix, lowerPrefix, prefixRunes)
		if !ok {
			continue
		}
		scored = append(scored, scoredCompletion{cand: cand, score: score, order: i})
	}
	if len(scored) == 0 {
		a.completion = nil
		return
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		si := scored[i].cand.Item.SortText
		if si == "" {
			si = scored[i].cand.Item.Label
		}
		sj := scored[j].cand.Item.SortText
		if sj == "" {
			sj = scored[j].cand.Item.Label
		}
		if si != sj {
			return si < sj
		}
		if len(scored[i].cand.Item.Label) != len(scored[j].cand.Item.Label) {
			return len(scored[i].cand.Item.Label) < len(scored[j].cand.Item.Label)
		}
		return scored[i].order < scored[j].order
	})

	if len(scored) > completionMaxVisibleItems {
		scored = scored[:completionMaxVisibleItems]
	}

	items := make([]lsp.Completion, len(scored))
	visibleCands := make([]completionCandidate, len(scored))
	visibleAllIdx := make([]int, len(scored))
	matches := make([][]int, len(scored))
	newSelected := 0
	for i, sc := range scored {
		items[i] = sc.cand.Item
		visibleCands[i] = sc.cand
		visibleAllIdx[i] = sc.order
		if prefix != "" {
			matches[i] = fuzzyMatchPositions(sc.cand.Item.Label, prefix)
		}
		if prevSelectedLabel != "" && sc.cand.Item.Label == prevSelectedLabel && newSelected == 0 && i > 0 {
			// Only preserve previous non-first selection when prefix is unchanged or
			// the selected item is still a strong match near the top.
			if prefix == "" || scored[i].score == scored[0].score {
				newSelected = i
			}
		}
	}

	c.Version = b.Version
	c.Head = head
	c.Items = items
	c.VisibleCandidates = visibleCands
	c.VisibleAllIdx = visibleAllIdx
	c.Matches = matches
	c.Selected = newSelected
	if c.Selected < c.Top {
		c.Top = c.Selected
	}
	a.scheduleCompletionResolve()
	a.invalidate()
}

// handleCompletionAfterType updates or schedules popup completion after typing s.
func (a *App) handleCompletionAfterType(typed string) {
	if a.focus != "editor" || a.modal != nil || a.view() == nil || a.isActiveDocReadOnly() {
		return
	}
	v := a.view()
	if len(v.Selections) != 1 || !v.Selections[0].Empty() {
		a.dismissCompletion()
		return
	}
	d := v.Doc
	head := v.Head()
	bindings := a.capableLSPBindings(d, "completionProvider")
	hasLSP := len(bindings) > 0

	// Check LSP-advertised trigger characters first (e.g. '.', ':', '>', '/', '@').
	if hasLSP && matchesTriggerChar(allCompletionTriggerChars(bindings), typed) {
		a.dismissCompletion()
		if a.cfg.AutoTriggerCompletion() {
			a.scheduleCompletion(completionTriggerDelay, 2, typed)
		}
		return
	}
	// Fallback '.' trigger for LSP servers that omit explicit triggerCharacters.
	if hasLSP && typed == "." {
		a.dismissCompletion()
		if a.cfg.AutoTriggerCompletion() {
			a.scheduleCompletion(completionTriggerDelay, 2, ".")
		}
		return
	}

	if isCompletionIdentRuneString(typed) {
		if a.completion != nil && a.completion.Doc == d {
			incomplete := a.completion.Incomplete
			a.refilterCompletion()
			if incomplete && a.cfg.AutoTriggerCompletion() {
				a.scheduleCompletion(completionIncompleteDelay, 3, "")
			}
			return
		}
		if !a.cfg.AutoTriggerCompletion() {
			return
		}
		anchor := completionPrefixAnchor(d.Buffer, head)
		prefixRunes := utf8.RuneCountInString(d.Buffer.Slice(anchor, head))
		if hasLSP {
			if prefixRunes >= 1 {
				a.scheduleCompletion(completionLSPDelay, 1, "")
			}
		} else if a.cfg.LocalCompletionFallback() {
			if prefixRunes >= completionLocalMinPrefix {
				a.scheduleCompletion(completionLocalDelay, 1, "")
			}
		}
		return
	}

	// Non-identifier, non-trigger character (whitespace, punctuation, newline): close popup.
	a.dismissCompletion()
}

// handleCompletionAfterBackspace keeps the popup open and widens matches while
// still inside the active prefix, closing cleanly once backspaced past Anchor.
func (a *App) handleCompletionAfterBackspace() {
	c := a.completion
	if c == nil {
		return
	}
	v := a.view()
	if v == nil || v.Doc != c.Doc || len(v.Selections) != 1 || !v.Selections[0].Empty() {
		a.dismissCompletion()
		return
	}
	head := v.Head()
	if !c.HasAnchor {
		a.dismissCompletion()
		return
	}
	if head < c.Anchor {
		a.dismissCompletion()
		return
	}
	if head == c.Anchor && c.TriggerChar == "" && !c.FromLSP {
		a.dismissCompletion()
		return
	}
	a.refilterCompletion()
}

// handleCompletionKey handles popup navigation/accept/dismiss keys.
// Returns (handled, preservePopupThroughEdit).
func (a *App) handleCompletionKey(e *tcell.EventKey, name string) (bool, bool) {
	c := a.completion
	if c == nil || len(c.Items) == 0 {
		return false, false
	}
	switch name {
	case "escape":
		a.dismissCompletion()
		return true, false
	case "up":
		c.Selected = (c.Selected - 1 + len(c.Items)) % len(c.Items)
		a.scheduleCompletionResolve()
		return true, false
	case "down":
		c.Selected = (c.Selected + 1) % len(c.Items)
		a.scheduleCompletionResolve()
		return true, false
	case "pageup":
		step := max(1, min(8, len(c.Items))-1)
		c.Selected = max(0, c.Selected-step)
		a.scheduleCompletionResolve()
		return true, false
	case "pagedown":
		step := max(1, min(8, len(c.Items))-1)
		c.Selected = min(len(c.Items)-1, c.Selected+step)
		a.scheduleCompletionResolve()
		return true, false
	case "enter", "tab":
		a.acceptCompletion()
		a.reveal()
		return true, false
	}
	// Preserve the active popup across identifier typing and single-char backspace
	// so refilterCompletion can update it without flickering.
	if (e.Key() == tcell.KeyBackspace || e.Key() == tcell.KeyBackspace2) && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
		return false, true
	}
	if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 && isCompletionIdentRuneString(e.Str()) {
		return false, true
	}
	a.dismissCompletion()
	return false, false
}

func (a *App) handleCompletionMouse(x, y int, fresh bool, wheel int) bool {
	c := a.completion
	if c == nil || len(c.Items) == 0 {
		return false
	}
	if c.Rect.W > 0 && c.Rect.contains(x, y) {
		if wheel != 0 {
			delta := 1
			if wheel < 0 {
				delta = -1
			}
			c.Selected = max(0, min(len(c.Items)-1, c.Selected+delta))
			a.scheduleCompletionResolve()
			return true
		}
		if fresh {
			if y > c.Rect.Y && y < c.Rect.Y+c.Rect.H-1 {
				idx := c.Top + (y - (c.Rect.Y + 1))
				if idx >= 0 && idx < len(c.Items) {
					c.Selected = idx
					a.acceptCompletion()
					a.reveal()
				}
			}
			return true
		}
		return false
	}
	if fresh {
		a.dismissCompletion()
	}
	return false
}

func (a *App) completionResolveClient(d *editor.Document, cand completionCandidate) *lsp.Client {
	client := cand.Client
	if client == nil {
		if b := a.primaryLSPBinding(d, "completionProvider"); b != nil {
			client = b.Client
		} else if b := a.primaryLSPBinding(d, ""); b != nil {
			client = b.Client
		}
	}
	if client == nil || !client.SupportsCompletionResolve() {
		return nil
	}
	if !a.docHasLSPClient(d, client) {
		return nil
	}
	return client
}

func (a *App) scheduleCompletionResolve() {
	c := a.completion
	if c == nil {
		return
	}
	if c.ResolveCancel != nil {
		c.ResolveCancel()
		c.ResolveCancel = nil
	}
	c.ResolveDue = zeroTime
	if !c.FromLSP || c.Selected < 0 || c.Selected >= len(c.VisibleCandidates) {
		return
	}
	cand := c.VisibleCandidates[c.Selected]
	if cand.ItemResolved || len(cand.Item.Data) == 0 {
		return
	}
	if a.completionResolveClient(c.Doc, cand) == nil {
		return
	}
	c.ResolveDue = time.Now().Add(completionResolveDelay)
}

func (a *App) nextCompletionResolveWake() time.Time {
	if a.completion != nil && !a.completion.ResolveDue.IsZero() {
		return a.completion.ResolveDue
	}
	return zeroTime
}

func (a *App) runScheduledCompletionResolve(now time.Time) {
	c := a.completion
	if c == nil || c.ResolveDue.IsZero() || now.Before(c.ResolveDue) {
		return
	}
	c.ResolveDue = zeroTime
	if !c.FromLSP || c.Selected < 0 || c.Selected >= len(c.VisibleCandidates) || c.Selected >= len(c.VisibleAllIdx) {
		return
	}
	d := c.Doc
	if d == nil || d.Buffer == nil {
		return
	}
	sel := c.Selected
	allIdx := c.VisibleAllIdx[sel]
	if allIdx < 0 || allIdx >= len(c.AllItems) {
		return
	}
	cand := c.AllItems[allIdx]
	if cand.ItemResolved || len(cand.Item.Data) == 0 {
		return
	}
	client := a.completionResolveClient(d, cand)
	if client == nil {
		return
	}
	version := d.Buffer.Version
	anchor := c.Anchor
	head := c.Head
	if !c.HasAnchor {
		anchor = completionPrefixAnchor(d.Buffer, head)
	}
	if c.ResolveCancel != nil {
		c.ResolveCancel()
	}
	ctx, cancel := context.WithTimeout(a.ctx, 2*time.Second)
	c.ResolveCancel = cancel
	client.ResolveCompletion(ctx, cand.Item, func(resolved lsp.Completion, err error) {
		a.postQuiet(func() {
			cancel()
			if a.completion != c || c.Doc != d || d.Buffer.Version != version {
				return
			}
			if err != nil {
				return
			}
			if allIdx < 0 || allIdx >= len(c.AllItems) {
				return
			}
			merged := mergeResolvedCompletion(c.AllItems[allIdx].Item, resolved)
			updated := c.AllItems[allIdx]
			updated.Item = merged
			updated.ItemResolved = true
			updated.Resolved = false
			updated.HasMainEdit = false
			updated.AdditionalEdits = nil
			updated.InvalidEdit = false
			resolveCompletionCandidate(&updated, d.Buffer, anchor, head)
			c.AllItems[allIdx] = updated
			for i, idx := range c.VisibleAllIdx {
				if idx == allIdx && i < len(c.Items) && i < len(c.VisibleCandidates) {
					c.Items[i] = merged
					c.VisibleCandidates[i] = updated
				}
			}
			a.invalidate()
		})
	})
}

func mergeResolvedCompletion(orig, resolved lsp.Completion) lsp.Completion {
	out := orig
	if resolved.Detail != "" {
		out.Detail = resolved.Detail
	}
	if resolved.InsertText != "" {
		out.InsertText = resolved.InsertText
	}
	if resolved.InsertTextFormat != 0 {
		out.InsertTextFormat = resolved.InsertTextFormat
	}
	if resolved.TextEdit != nil {
		out.TextEdit = resolved.TextEdit
	}
	if len(resolved.AdditionalTextEdits) > 0 {
		out.AdditionalTextEdits = resolved.AdditionalTextEdits
	}
	if len(resolved.Data) > 0 {
		out.Data = resolved.Data
	}
	if len(resolved.Raw) > 0 {
		out.Raw = resolved.Raw
	}
	return out
}

// stripLSPSnippet converts an LSP snippet string (insertTextFormat=2) into
// plain text and returns the preferred byte offset for the cursor ($1 if
// present, else $0, else end of plain text).
func stripLSPSnippet(raw string) (string, int) {
	var (
		out        strings.Builder
		bestStop   = -1 // lowest positive tabstop > 0 seen
		bestPos    = -1
		zeroPos    = -1
		recordStop func(num, pos int)
		parse      func(s string, inBrace bool) int
	)
	recordStop = func(num, pos int) {
		if num == 0 {
			zeroPos = pos
			return
		}
		if num > 0 && (bestStop < 0 || num < bestStop) {
			bestStop = num
			bestPos = pos
		}
	}
	parse = func(s string, inBrace bool) int {
		i := 0
		for i < len(s) {
			ch := s[i]
			if ch == '\\' && i+1 < len(s) {
				next := s[i+1]
				if next == '$' || next == '}' || next == '\\' {
					out.WriteByte(next)
					i += 2
					continue
				}
			}
			if inBrace && ch == '}' {
				return i + 1
			}
			if ch == '$' && i+1 < len(s) {
				next := s[i+1]
				// $0, $1, $2 ...
				if next >= '0' && next <= '9' {
					j := i + 1
					num := 0
					for j < len(s) && s[j] >= '0' && s[j] <= '9' {
						num = num*10 + int(s[j]-'0')
						j++
					}
					recordStop(num, out.Len())
					i = j
					continue
				}
				// ${...}
				if next == '{' {
					j := i + 2
					if j < len(s) && s[j] >= '0' && s[j] <= '9' {
						num := 0
						for j < len(s) && s[j] >= '0' && s[j] <= '9' {
							num = num*10 + int(s[j]-'0')
							j++
						}
						if j < len(s) && s[j] == '}' {
							recordStop(num, out.Len())
							i = j + 1
							continue
						}
						if j < len(s) && s[j] == ':' {
							consumed := parse(s[j+1:], true)
							recordStop(num, out.Len())
							i = j + 1 + consumed
							continue
						}
						if j < len(s) && s[j] == '|' {
							// Choice: ${1|one,two,three|} -> pick first option.
							k := j + 1
							var first strings.Builder
							pickingFirst := true
							closed := false
							for k < len(s) {
								if s[k] == '\\' && k+1 < len(s) && (s[k+1] == ',' || s[k+1] == '|' || s[k+1] == '\\') {
									if pickingFirst {
										first.WriteByte(s[k+1])
									}
									k += 2
									continue
								}
								if s[k] == ',' && pickingFirst {
									pickingFirst = false
									k++
									continue
								}
								if s[k] == '|' && k+1 < len(s) && s[k+1] == '}' {
									k += 2
									closed = true
									break
								}
								if pickingFirst {
									first.WriteByte(s[k])
								}
								k++
							}
							if closed {
								out.WriteString(first.String())
								recordStop(num, out.Len())
								i = k
								continue
							}
						}
					} else if j < len(s) && ((s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= 'a' && s[j] <= 'z') || s[j] == '_') {
						// Variable: ${VAR} or ${VAR:default}
						k := j
						for k < len(s) && ((s[k] >= 'A' && s[k] <= 'Z') || (s[k] >= 'a' && s[k] <= 'z') || (s[k] >= '0' && s[k] <= '9') || s[k] == '_') {
							k++
						}
						if k < len(s) && s[k] == '}' {
							i = k + 1
							continue
						}
						if k < len(s) && s[k] == ':' {
							consumed := parse(s[k+1:], true)
							i = k + 1 + consumed
							continue
						}
					}
				}
			}
			out.WriteByte(ch)
			i++
		}
		return i
	}
	parse(raw, false)
	plain := out.String()
	cursor := len(plain)
	if bestPos >= 0 && bestPos <= len(plain) {
		cursor = bestPos
	} else if zeroPos >= 0 && zeroPos <= len(plain) {
		cursor = zeroPos
	}
	return plain, cursor
}

func (a *App) acceptCompletion() {
	if a.requireEditorWritable() {
		return
	}
	c := a.completion
	if c == nil {
		return
	}
	if c.ResolveCancel != nil {
		c.ResolveCancel()
		c.ResolveCancel = nil
	}
	a.completion = nil
	a.completionDue = zeroTime
	origView := a.view()
	if origView == nil || c.Doc != origView.Doc || c.Version != c.Doc.Buffer.Version {
		return
	}
	if len(origView.Selections) != 1 || !origView.Selections[0].Empty() {
		return
	}
	if c.Selected < 0 || c.Selected >= len(c.Items) {
		return
	}
	var cand completionCandidate
	if c.Selected < len(c.VisibleCandidates) {
		cand = c.VisibleCandidates[c.Selected]
	} else {
		cand = completionCandidate{Item: c.Items[c.Selected], Source: completionSrcLSP}
	}
	d := c.Doc
	version := c.Version
	head := c.Head
	origHead := origView.Head()
	anchor := c.Anchor
	hasAnchor := c.HasAnchor

	if c.FromLSP && !cand.ItemResolved && len(cand.Item.AdditionalTextEdits) == 0 && len(cand.Item.Data) > 0 {
		if client := a.completionResolveClient(d, cand); client != nil {
			a.cancelCompletionAccept()
			acceptSeq := a.completionAcceptSeq
			ctx, cancel := context.WithTimeout(a.ctx, completionAcceptResolveMax)
			a.completionAcceptCancel = cancel
			client.ResolveCompletion(ctx, cand.Item, func(resolved lsp.Completion, err error) {
				a.post(func() {
					cancel()
					if a.completionAcceptSeq != acceptSeq {
						return
					}
					a.completionAcceptCancel = nil
					curView := a.view()
					if curView == nil || curView != origView || curView.Doc != d || d.Buffer.Version != version {
						return
					}
					if a.focus != "editor" || a.modal != nil || a.isActiveDocReadOnly() {
						return
					}
					if len(curView.Selections) != 1 || !curView.Selections[0].Empty() || curView.Head() != origHead {
						return
					}
					finalCand := cand
					if err == nil {
						finalCand.Item = mergeResolvedCompletion(cand.Item, resolved)
						finalCand.ItemResolved = true
						finalCand.Resolved = false
						finalCand.HasMainEdit = false
						finalCand.AdditionalEdits = nil
						finalCand.InvalidEdit = false
					}
					a.applyAcceptedCompletion(d, version, anchor, head, hasAnchor, finalCand)
					a.reveal()
				})
			})
			return
		}
	}

	a.applyAcceptedCompletion(d, version, anchor, head, hasAnchor, cand)
}

func (a *App) applyAcceptedCompletion(d *editor.Document, version, anchor, head int, hasAnchor bool, cand completionCandidate) {
	if a.view() == nil || d != a.view().Doc || version != d.Buffer.Version || a.isActiveDocReadOnly() {
		return
	}
	it := cand.Item
	s := it.InsertText
	if s == "" {
		s = it.Label
	}
	b := d.Buffer
	hi := head
	lo := anchor
	if !hasAnchor {
		lo = completionPrefixAnchor(b, hi)
	}
	edit := text.Edit{Start: lo, End: hi, Text: s}
	var edits []text.Edit
	if cand.Resolved {
		if cand.InvalidEdit {
			a.notify("Completion contained an invalid edit range")
			return
		}
		if cand.HasMainEdit {
			edit = cand.MainEdit
		}
		if len(cand.AdditionalEdits) > 0 {
			edits = append(edits, cand.AdditionalEdits...)
		}
	} else {
		if it.TextEdit != nil {
			rng := it.TextEdit.Range
			if rng == nil {
				rng = it.TextEdit.Replace
			}
			if rng == nil {
				rng = it.TextEdit.Insert
			}
			if rng != nil {
				resolved, err := lsp.Edits(b, []lsp.TextEdit{{Range: *rng, NewText: it.TextEdit.NewText}})
				if err != nil {
					a.showError(err)
					return
				}
				edit = resolved[0]
			} else {
				edit.Text = it.TextEdit.NewText
			}
		}
		var e error
		edits, e = lsp.Edits(b, it.AdditionalTextEdits)
		if e != nil {
			a.showError(e)
			return
		}
	}
	cursorRel := len(edit.Text)
	if it.InsertTextFormat == 2 {
		edit.Text, cursorRel = stripLSPSnippet(edit.Text)
	}
	edits = append(edits, edit)
	for _, ed := range edits {
		if ed.Start < 0 || ed.End < ed.Start || ed.End > b.Len() {
			a.notify("Completion edit range is out of date")
			return
		}
	}
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	if !a.apply(edits) {
		a.notify("Completion contained conflicting edits")
		return
	}
	pos := edit.Start + cursorRel
	for _, e := range edits {
		if e.Start < edit.Start {
			pos += len(e.Text) - (e.End - e.Start)
		}
	}
	a.view().Set(pos, false)
}
