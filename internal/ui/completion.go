package ui

import (
	"context"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

const (
	completionMaxVisibleItems   = 200
	completionTriggerDelay      = 30 * time.Millisecond
	completionLSPDelay          = 120 * time.Millisecond
	completionLocalDelay        = 80 * time.Millisecond
	completionIncompleteDelay   = 80 * time.Millisecond
	completionResolveDelay      = 60 * time.Millisecond
	completionAcceptResolveMax  = 400 * time.Millisecond
	completionActiveWinRadius   = 128 * 1024
	completionLexStateMaxPrefix = 4 * 1024 * 1024
	completionOtherDocMaxBytes  = 64 * 1024
	completionOtherDocMaxCount  = 8
	completionOtherDocMaxSyms   = 1000
	completionLocalMinPrefix    = 2
)

type completionSource uint8

const (
	completionSrcLSP completionSource = iota
	completionSrcSyntax
	completionSrcOtherSyntax
	completionSrcDirSyntax
	completionSrcBuffer
	completionSrcKeyword
)

type completionCandidate struct {
	Item            lsp.Completion
	Source          completionSource
	ServerKey       string
	Client          *lsp.Client
	Distance        int
	IsMember        bool
	OwnerMatch      bool
	Resolved        bool
	ItemResolved    bool
	HasMainEdit     bool
	MainEdit        text.Edit
	AdditionalEdits []text.Edit
	InvalidEdit     bool

	normReady   bool
	normTarget  string
	normBare    string
	lowerTarget string
	lowerBare   string
	sortKey     string
}

func (cand *completionCandidate) ensureNormalized() {
	if cand.normReady {
		return
	}
	target, bare := normalizeCompletionTarget(*cand)
	cand.normTarget = target
	cand.normBare = bare
	cand.lowerTarget = strings.ToLower(target)
	cand.lowerBare = strings.ToLower(bare)
	if cand.Item.SortText != "" {
		cand.sortKey = cand.Item.SortText
	} else {
		cand.sortKey = cand.Item.Label
	}
	cand.normReady = true
}

type completionRangeCache struct {
	has   bool
	rng   lsp.Range
	start int
	end   int
	valid bool
}

type completionRequestState struct {
	Doc         *editor.Document
	Version     int
	Anchor      int
	Head        int
	Manual      bool
	TriggerKind int
	TriggerChar string
	Snapshot    *text.Buffer
	Txns        [][]text.Edit
	Unmappable  bool
}

type pendingLocalCompletion struct {
	Doc        *editor.Document
	Version    int
	Head       int
	Anchor     int
	MemberCtx  bool
	Receiver   string
	Dir        string
	LangFamily string
	Manual     bool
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
	NeedsRefetch      bool
	FromLSP           bool
	MemberCtx         bool
	Receiver          string
	SourceLabel       string
	TriggerChar       string
	RequestSnapshot   *text.Buffer
	RequestAnchor     int
	RequestHead       int
	PostTxns          [][]text.Edit
	PostUnmappable    bool
	Rect              rect
	ResolveDue        time.Time
	ResolveCancel     context.CancelFunc
}

type pendingAcceptResolve struct {
	Seq             uint64
	Doc             *editor.Document
	Buffer          *text.Buffer
	Client          *lsp.Client
	BaseSnap        *text.Buffer
	PostMainVersion int
	Txns            [][]text.Edit
	Unmappable      bool
	Cancel          context.CancelFunc
}

func (a *App) cancelCompletionAccept() {
	a.completionAcceptSeq++
	for _, p := range a.pendingAcceptResolves {
		if p.Cancel != nil {
			p.Cancel()
		}
	}
	a.pendingAcceptResolves = nil
}

func (a *App) cancelCompletionAcceptForDoc(d *editor.Document) {
	if d == nil || len(a.pendingAcceptResolves) == 0 {
		return
	}
	keep := a.pendingAcceptResolves[:0]
	for _, p := range a.pendingAcceptResolves {
		if p.Doc == d {
			if p.Cancel != nil {
				p.Cancel()
			}
			continue
		}
		keep = append(keep, p)
	}
	a.pendingAcceptResolves = keep
}

func (a *App) cancelCompletionAcceptForClient(d *editor.Document, c *lsp.Client) {
	if d == nil || c == nil || len(a.pendingAcceptResolves) == 0 {
		return
	}
	keep := a.pendingAcceptResolves[:0]
	for _, p := range a.pendingAcceptResolves {
		if p.Doc == d && p.Client == c {
			if p.Cancel != nil {
				p.Cancel()
			}
			continue
		}
		keep = append(keep, p)
	}
	a.pendingAcceptResolves = keep
}

func (a *App) completionUsesClient(d *editor.Document, c *lsp.Client) bool {
	if a.completion == nil || a.completion.Doc != d || !a.completion.FromLSP {
		return false
	}
	if len(a.completionLSPBindings(d)) == 0 {
		return true
	}
	for _, cand := range a.completion.AllItems {
		if cand.Client == c {
			return true
		}
	}
	return false
}

func (a *App) removePendingAcceptResolve(seq uint64) (*pendingAcceptResolve, bool) {
	for i, p := range a.pendingAcceptResolves {
		if p.Seq == seq {
			a.pendingAcceptResolves = append(a.pendingAcceptResolves[:i], a.pendingAcceptResolves[i+1:]...)
			return p, true
		}
	}
	return nil, false
}

func (a *App) cancelCompletion() {
	a.pendingLocalComp = nil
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
	a.completionRefetch = false
}

func (a *App) scheduleCompletion(delay time.Duration, triggerKind int, triggerChar string) {
	if a.focus != "editor" || a.modal != nil || a.isActiveDocReadOnly() {
		return
	}
	a.completionDue = time.Now().Add(delay)
	a.completionTriggerKind = triggerKind
	a.completionTriggerChar = triggerChar
	a.completionRefetch = false
}

func (a *App) scheduleCompletionRefetch(delay time.Duration, triggerKind int, triggerChar string) {
	if a.focus != "editor" || a.modal != nil || a.isActiveDocReadOnly() {
		return
	}
	a.completionDue = time.Now().Add(delay)
	a.completionTriggerKind = triggerKind
	a.completionTriggerChar = triggerChar
	a.completionRefetch = true
}

func (a *App) runScheduledCompletion() {
	kind := a.completionTriggerKind
	trig := a.completionTriggerChar
	refetch := a.completionRefetch
	if kind == 0 {
		kind = 1
	}
	a.completionDue = zeroTime
	a.completionTriggerKind = 0
	a.completionTriggerChar = ""
	a.completionRefetch = false
	a.requestCompletionInternal(false, kind, trig, refetch)
}

// syncCompletionForLSPClient reconciles active/pending completion state when an
// LSP client attaches to d or updates dynamic textDocument/completion capabilities.
func (a *App) syncCompletionForLSPClient(d *editor.Document, c *lsp.Client) {
	if d == nil || c == nil {
		return
	}
	if !c.SupportsCompletion(d.Path) {
		a.cancelCompletionAcceptForDoc(d)
		if a.completionReq != nil && a.completionReq.Doc == d {
			a.cancelCompletion()
		}
		if a.completion != nil && a.completion.FromLSP && a.completion.Doc == d {
			a.dismissCompletion()
		}
		if a.view() != nil && a.view().Doc == d {
			a.completionDue = zeroTime
			a.completionTriggerKind = 0
			a.completionTriggerChar = ""
			a.completionRefetch = false
		}
		return
	}
	if a.pendingLocalComp != nil && a.pendingLocalComp.Doc == d {
		a.pendingLocalComp = nil
		if a.focus == "editor" && a.modal == nil && !a.isActiveDocReadOnly() &&
			a.view() != nil && a.view().Doc == d && a.cfg.AutoTriggerCompletion() {
			a.scheduleCompletionRefetch(completionTriggerDelay, 1, "")
		}
	}
	if a.completion != nil && !a.completion.FromLSP && a.completion.Doc == d {
		a.dismissCompletion()
		if a.focus == "editor" && a.modal == nil && !a.isActiveDocReadOnly() &&
			a.view() != nil && a.view().Doc == d && a.cfg.AutoTriggerCompletion() {
			a.scheduleCompletionRefetch(completionTriggerDelay, 1, "")
		}
	}
}

func (a *App) requestCompletion(manual bool) {
	a.requestCompletionInternal(manual, 1, "", false)
}

func (a *App) requestCompletionWithTrigger(manual bool, triggerKind int, triggerChar string) {
	a.requestCompletionInternal(manual, triggerKind, triggerChar, false)
}

func (a *App) requestCompletionInternal(manual bool, triggerKind int, triggerChar string, refetch bool) {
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
	receiver, memberCtx := memberContextBeforeAnchor(d.Buffer, anchor, triggerChar)
	bindings := a.completionLSPBindings(d)
	hasLSP := len(bindings) > 0

	if !hasLSP {
		if !a.cfg.LocalCompletionFallback() {
			if manual {
				a.notify("Completion unavailable; check language server")
			}
			return
		}
		if !manual {
			minPrefix := completionLocalMinPrefix
			if memberCtx {
				if triggerKind == 2 {
					minPrefix = 0
				} else {
					minPrefix = 1
				}
			}
			if utf8.RuneCountInString(prefix) < minPrefix {
				return
			}
		}
		a.applyLocalCompletion(d, head, anchor, memberCtx, receiver, manual)
		return
	}

	triggerChars := allCompletionTriggerChars(bindings, d.Path)
	if !manual && triggerKind == 1 {
		if head == 0 {
			if !refetch {
				return
			}
		} else {
			prevStart := d.Buffer.Prev(head)
			prevStr := d.Buffer.Slice(prevStart, head)
			isTrig := matchesTriggerChar(triggerChars, prevStr)
			if !refetch && !isTrig && !isCompletionIdentRuneString(prevStr) {
				return
			}
			if isTrig {
				triggerKind = 2
				triggerChar = prevStr
				receiver, memberCtx = memberContextBeforeAnchor(d.Buffer, anchor, triggerChar)
			}
		}
	}

	version := d.Buffer.Version
	a.cancelCompletion()
	ctx, cancel := context.WithCancel(a.ctx)
	a.completionCancel = cancel
	reqState := &completionRequestState{
		Doc:         d,
		Version:     version,
		Anchor:      anchor,
		Head:        head,
		Manual:      manual,
		TriggerKind: triggerKind,
		TriggerChar: triggerChar,
		Snapshot:    d.Buffer.Snapshot(),
	}
	a.completionReq = reqState
	pos := lsp.At(d.Buffer, head)
	type compResp struct {
		serverKey string
		client    *lsp.Client
		list      lsp.CompletionList
		err       error
	}
	reqCtx, reqCancel := context.WithCancel(ctx)
	collector := newFanOutCollector(len(bindings), multiLSPCompletionGrace, reqCancel, func(resps []compResp, arrived []bool, timedOut bool) {
		a.post(func() {
			if a.completionReq != reqState {
				return
			}
			a.completionReq = nil
			if ctx.Err() != nil {
				return
			}
			var firstErr error
			activeServers := 0
			succeeded := 0
			anyIncomplete := timedOut
			for i, r := range resps {
				if !arrived[i] {
					continue
				}
				if !a.docHasLSPClient(d, r.client) || !r.client.SupportsCompletion(d.Path) {
					continue
				}
				activeServers++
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
			if activeServers == 0 {
				return
			}
			if succeeded == 0 && firstErr != nil {
				if manual {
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
						a.scheduleCompletionRefetch(completionTriggerDelay, 1, "")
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
			multiServer := activeServers > 1
			var rngCache completionRangeCache
			for i, r := range resps {
				if !arrived[i] || r.err != nil || !a.docHasLSPClient(d, r.client) || !r.client.SupportsCompletion(d.Path) {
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
					resolveCompletionCandidateCached(&cand, reqState.Snapshot, anchor, head, &rngCache)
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
			staleAfterTyping := curHead != head && (anyIncomplete || anyUnmappable || curHead < head)
			if anyUnmappable && len(candidates) == 0 {
				a.completion = nil
				if a.cfg.AutoTriggerCompletion() {
					a.scheduleCompletionRefetch(completionTriggerDelay, 1, "")
				}
				return
			}
			// Strict LSP isolation: when LSP is active, do NOT fall back to local
			// buffer/cross-file scanning on empty results.
			if len(candidates) == 0 {
				a.completion = nil
				if staleAfterTyping && a.cfg.AutoTriggerCompletion() {
					a.scheduleCompletionRefetch(completionIncompleteDelay, 1, "")
					return
				}
				if manual {
					a.notify("No completions")
				}
				return
			}
			curRecv, curMember := memberContextBeforeAnchor(d.Buffer, curAnchor, triggerChar)
			st := &completionState{
				Doc:             d,
				Version:         d.Buffer.Version,
				Head:            curHead,
				Anchor:          curAnchor,
				HasAnchor:       true,
				FetchHead:       head,
				AllItems:        candidates,
				Incomplete:      anyIncomplete || anyUnmappable,
				NeedsRefetch:    staleAfterTyping,
				FromLSP:         true,
				MemberCtx:       curMember,
				Receiver:        curRecv,
				SourceLabel:     "LSP",
				TriggerChar:     triggerChar,
				RequestSnapshot: reqState.Snapshot,
				RequestAnchor:   anchor,
				RequestHead:     head,
				PostTxns:        cloneEditTxns(reqState.Txns),
			}
			a.completion = st
			a.refilterCompletion()
			if staleAfterTyping && a.cfg.AutoTriggerCompletion() {
				nextKind := 1
				if anyIncomplete && a.completion != nil && curHead > head {
					nextKind = 3
				}
				a.scheduleCompletionRefetch(completionIncompleteDelay, nextKind, "")
			} else if curHead == head && !anyIncomplete && !anyUnmappable {
				// Current response is complete and matches exact cursor position;
				// cancel any redundant debounced refetch scheduled while in-flight.
				a.completionDue = zeroTime
				a.completionTriggerKind = 0
				a.completionTriggerChar = ""
				a.completionRefetch = false
			}
			if a.completion == nil && manual && !staleAfterTyping {
				a.notify("No completions")
			}
		})
	})
	for i, b := range bindings {
		i, b := i, b
		b.Client.Completion(reqCtx, d.Path, pos, triggerKind, triggerChar, func(list lsp.CompletionList, err error) {
			collector.Record(i, compResp{
				serverKey: b.ServerKey,
				client:    b.Client,
				list:      list,
				err:       err,
			}, err == nil && len(list.Items) > 0)
		})
	}
}

func resolveCompletionCandidate(cand *completionCandidate, b *text.Buffer, anchor, head int) {
	resolveCompletionCandidateCached(cand, b, anchor, head, nil)
}

func resolveCompletionCandidateCached(cand *completionCandidate, b *text.Buffer, anchor, head int, cache *completionRangeCache) {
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
			if cache != nil && cache.has && cache.rng == *rng {
				if !cache.valid {
					cand.InvalidEdit = true
					return
				}
				cand.HasMainEdit = true
				cand.MainEdit = text.Edit{Start: cache.start, End: cache.end, Text: it.TextEdit.NewText}
			} else {
				edits, err := lsp.Edits(b, []lsp.TextEdit{{Range: *rng, NewText: it.TextEdit.NewText}})
				if err != nil || len(edits) != 1 {
					if cache != nil {
						*cache = completionRangeCache{has: true, rng: *rng, valid: false}
					}
					cand.InvalidEdit = true
					return
				}
				if cache != nil {
					*cache = completionRangeCache{has: true, rng: *rng, start: edits[0].Start, end: edits[0].End, valid: true}
				}
				cand.HasMainEdit = true
				cand.MainEdit = edits[0]
			}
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
	a.pendingLocalComp = nil
	lastEdits := d.Buffer.LastEdits
	if len(a.pendingAcceptResolves) > 0 {
		keep := a.pendingAcceptResolves[:0]
		for _, p := range a.pendingAcceptResolves {
			if p.Doc != d {
				keep = append(keep, p)
				continue
			}
			if d.Buffer != p.Buffer || len(lastEdits) == 0 {
				p.Unmappable = true
				if p.Cancel != nil {
					p.Cancel()
				}
				continue
			}
			p.Txns = append(p.Txns, append([]text.Edit(nil), lastEdits...))
			keep = append(keep, p)
		}
		a.pendingAcceptResolves = keep
	}
	if a.applyingDeferredCompEdits {
		// Deferred additionalTextEdits (such as top-of-file auto-imports) were
		// just applied; shift any active completion popup/request cleanly if the
		// edits sit strictly before the active anchor, otherwise dismiss.
		if req := a.completionReq; req != nil && req.Doc == d {
			a.cancelCompletion()
		}
		if c := a.completion; c != nil && c.Doc == d {
			if !shiftCompletionStateBeforeAnchor(c, lastEdits, d.Buffer.Version) {
				a.completion = nil
			}
		}
		return
	}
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
	if len(lastEdits) != 1 || strings.Contains(lastEdits[0].Text, "\n") {
		c.PostUnmappable = true
	} else {
		c.PostTxns = append(c.PostTxns, append([]text.Edit(nil), lastEdits...))
	}
	// Map every resolved LSP candidate's primary & additional edits through the
	// buffer transaction. If any candidate cannot be reliably mapped, drop it; if
	// none remain (or edits became unmappable), discard stale popup and refetch.
	mapped := c.AllItems[:0]
	dropped := false
	for _, cand := range c.AllItems {
		if !cand.Resolved {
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
			a.scheduleCompletionRefetch(completionTriggerDelay, 1, "")
		}
	}
}

func (a *App) localCompletionSourceLabel(d *editor.Document) string {
	if d != nil && d.Path != "" && !a.readOnly {
		if rl, ok := a.resolveLanguage(d.Path); ok && a.starting[rl.ServerKey] {
			return "Local · LSP…"
		}
	}
	return "Local"
}

func (a *App) applyLocalCompletion(d *editor.Document, head, anchor int, memberCtx bool, receiver string, manual bool) {
	a.pendingLocalComp = nil
	candidates := a.collectLocalCompletions(d, head, anchor, memberCtx, receiver)
	dirLoading := a.dirSymbolsLoading(d)
	recordPending := func() {
		if !dirLoading || d == nil || d.Path == "" || !syntax.IsCodeLanguage(d.Path) {
			return
		}
		a.pendingLocalComp = &pendingLocalCompletion{
			Doc:        d,
			Version:    d.Buffer.Version,
			Head:       head,
			Anchor:     anchor,
			MemberCtx:  memberCtx,
			Receiver:   receiver,
			Dir:        a.pathClean(a.pathDir(d.Path)),
			LangFamily: syntax.LanguageFamily(d.Path),
			Manual:     manual,
		}
	}
	if len(candidates) == 0 {
		a.completion = nil
		if dirLoading {
			recordPending()
			return
		}
		if manual {
			a.notify("No completions")
		}
		return
	}
	st := &completionState{
		Doc:         d,
		Version:     d.Buffer.Version,
		Head:        head,
		Anchor:      anchor,
		HasAnchor:   true,
		FetchHead:   head,
		AllItems:    candidates,
		FromLSP:     false,
		MemberCtx:   memberCtx,
		Receiver:    receiver,
		SourceLabel: a.localCompletionSourceLabel(d),
	}
	a.completion = st
	a.refilterCompletion()
	if a.completion == nil {
		if dirLoading {
			recordPending()
			return
		}
		if manual {
			a.notify("No completions")
		}
		return
	}
}

// collectLocalCompletions gathers purified LSP-free completions from:
//  1. Active document Tree-sitter AST declarations & member usages
//  2. Other open documents of the SAME language family (AST declarations only — no raw word/comment/string scan)
//  3. Same-directory sibling same-language source files via bounded async AST cache
//  4. Active document code-only (comment/string-stripped) identifiers in a ±128 KiB window
//  5. Built-in language keywords (omitted in member-access contexts)
func (a *App) collectLocalCompletions(d *editor.Document, head, anchor int, memberCtx bool, receiver string) []completionCandidate {
	b := d.Buffer
	prefix := b.Slice(anchor, head)
	seen := make(map[string]int, 128)
	out := make([]completionCandidate, 0, 128)

	add := func(cand completionCandidate) {
		label := cand.Item.Label
		if label == "" {
			return
		}
		if memberCtx && !cand.IsMember {
			return
		}
		if idx, ok := seen[label]; ok {
			prev := out[idx]
			betterOwner := cand.OwnerMatch && !prev.OwnerMatch
			sameOwner := cand.OwnerMatch == prev.OwnerMatch
			if betterOwner ||
				(sameOwner && cand.Source < prev.Source) ||
				(sameOwner && cand.Source == prev.Source && completionKindRank(cand.Item.Kind) > completionKindRank(prev.Item.Kind)) ||
				(sameOwner && cand.Source == prev.Source && completionKindRank(cand.Item.Kind) == completionKindRank(prev.Item.Kind) && cand.Distance < prev.Distance) {
				out[idx] = cand
			}
			return
		}
		seen[label] = len(out)
		out = append(out, cand)
	}

	// 1. Active document Tree-sitter AST symbols (already parsed asynchronously in runHighlight).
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
				Source:     completionSrcSyntax,
				Distance:   abs(sym.Offset - head),
				IsMember:   sym.IsMember,
				OwnerMatch: memberCtx && receiver != "" && sym.HasOwner(receiver),
			})
		}
	}

	// 2. Other open documents of the SAME code language family (AST declarations only).
	openPaths := make(map[string]bool, len(a.docs))
	if d.Path != "" {
		openPaths[a.pathClean(d.Path)] = true
	}
	if syntax.IsCodeLanguage(d.Path) {
		sameDir := a.pathClean(a.pathDir(d.Path))
		others := make([]*editor.Document, 0, len(a.docs))
		for _, od := range a.docs {
			if od == nil || od == d || od.Buffer == nil || od.Path == "" {
				continue
			}
			if !syntax.SameLanguageFamily(d.Path, od.Path) {
				continue
			}
			openPaths[a.pathClean(od.Path)] = true
			others = append(others, od)
		}
		// Prioritize open files in the same directory first.
		sort.SliceStable(others, func(i, j int) bool {
			di := a.pathClean(a.pathDir(others[i].Path)) == sameDir
			dj := a.pathClean(a.pathDir(others[j].Path)) == sameDir
			return di && !dj
		})
		addedOther := 0
		for i, od := range others {
			if i >= completionOtherDocMaxCount || addedOther >= completionOtherDocMaxSyms {
				break
			}
			detail := a.pathBase(od.Path)
			if detail == "" || detail == "." {
				detail = "buffer"
			}
			syms := a.openDocCompletionSymbols(od)
			for _, sym := range syms {
				if addedOther >= completionOtherDocMaxSyms {
					break
				}
				if !isShareableCrossFileSymbol(sym) {
					continue
				}
				if memberCtx && !sym.IsMember {
					continue
				}
				ownerMatch := memberCtx && receiver != "" && sym.HasOwner(receiver)
				if _, exists := seen[sym.Name]; exists && !ownerMatch {
					continue
				}
				add(completionCandidate{
					Item: lsp.Completion{
						Label:  sym.Name,
						Kind:   sym.Kind,
						Detail: detail,
					},
					Source:     completionSrcOtherSyntax,
					Distance:   1 << 29,
					IsMember:   sym.IsMember,
					OwnerMatch: ownerMatch,
				})
				addedOther++
			}
		}

		// 3. Same-directory sibling same-language source files (async cached AST declarations).
		for _, ds := range a.dirSymbolsFor(d) {
			if openPaths[a.pathClean(a.pathJoin(sameDir, ds.FileBase))] {
				continue
			}
			sym := ds.Symbol
			if memberCtx && !sym.IsMember {
				continue
			}
			ownerMatch := memberCtx && receiver != "" && sym.HasOwner(receiver)
			if _, exists := seen[sym.Name]; exists && !ownerMatch {
				continue
			}
			add(completionCandidate{
				Item: lsp.Completion{
					Label:  sym.Name,
					Kind:   sym.Kind,
					Detail: ds.FileBase,
				},
				Source:     completionSrcDirSyntax,
				Distance:   1 << 30,
				IsMember:   sym.IsMember,
				OwnerMatch: ownerMatch,
			})
		}
	}

	// 4. Active buffer code-only (comment/string-stripped) window scan.
	// Snap window edges to full line boundaries and carry the multi-line
	// lexical state (plus exact Tree-sitter non-code ranges when synced) so
	// block comments or raw/triple-quoted strings opening before winStart
	// never leak identifiers into completion.
	winStart := max(0, head-completionActiveWinRadius)
	winEnd := min(b.Len(), head+completionActiveWinRadius)
	if winStart > 0 {
		r, _ := b.Position(winStart)
		winStart = b.LineStart(r)
	}
	if winEnd < b.Len() {
		r, _ := b.Position(winEnd)
		winEnd = b.LineEnd(r)
	}
	if winStart < winEnd {
		var astNonCode []syntax.ByteRange
		hasSyncedAST := false
		if st := a.syntaxDocs[d]; st != nil && st.doc != nil && st.docBuffer == b && st.docVersion == b.Version {
			astNonCode = st.doc.NonCodeRanges(winStart, winEnd)
			hasSyncedAST = true
		}
		var initState syntax.LexState
		lexStateKnown := winStart == 0 || winStart <= completionLexStateMaxPrefix
		if winStart > 0 && lexStateKnown {
			initState = a.cachedCodeLexState(d, b, winStart)
		}
		// Only run the lexical window scan when either the starting multi-line
		// lexical state is known or a synced Tree-sitter AST supplies exact
		// non-code ranges; otherwise skip to avoid leaking comments/strings
		// opened before winStart in >4 MiB non-Tree-sitter files.
		if lexStateKnown || hasSyncedAST {
			window := b.Slice(winStart, winEnd)
			syntax.ScanCodeIdentifiersWithState(d.Path, window, initState, winStart, anchor, head, func(word string, off int, isMem, isCall bool, owner string) {
				if offsetInByteRanges(off, astNonCode) {
					return
				}
				if memberCtx && !isMem {
					return
				}
				kind, detail := 1, "word"
				if isMem {
					if isCall {
						kind, detail = 2, "method"
					} else {
						kind, detail = 5, "field"
					}
				} else if isCall {
					kind, detail = 3, "func"
				}
				add(completionCandidate{
					Item: lsp.Completion{
						Label:  word,
						Kind:   kind,
						Detail: detail,
					},
					Source:     completionSrcBuffer,
					Distance:   abs(off - head),
					IsMember:   isMem,
					OwnerMatch: memberCtx && receiver != "" && owner != "" && owner == receiver,
				})
			})
		}
	}

	// 5. Built-in language keywords (omitted in member-access contexts like `obj.`).
	if !memberCtx {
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
	}

	return out
}

func allEditsAtOrAfter(edits []text.Edit, offset int) bool {
	if len(edits) == 0 {
		return false
	}
	for _, e := range edits {
		if e.Start < offset {
			return false
		}
	}
	return true
}

func (a *App) cachedCodeLexState(d *editor.Document, b *text.Buffer, winStart int) syntax.LexState {
	if a.lexStateCache == nil {
		a.lexStateCache = map[*editor.Document]lexStateCacheEntry{}
	}
	if entry, ok := a.lexStateCache[d]; ok && entry.buffer == b && entry.path == d.Path && entry.winStart == winStart {
		if entry.version == b.Version {
			return entry.state
		}
		if entry.version == b.Version-1 && allEditsAtOrAfter(b.LastEdits, winStart) {
			entry.version = b.Version
			a.lexStateCache[d] = entry
			return entry.state
		}
	}
	state := syntax.ScanCodeLexState(d.Path, b.Slice(0, winStart))
	if len(a.lexStateCache) >= 32 {
		clear(a.lexStateCache)
	}
	a.lexStateCache[d] = lexStateCacheEntry{
		path:     d.Path,
		buffer:   b,
		version:  b.Version,
		winStart: winStart,
		state:    state,
	}
	return state
}

// openDocCompletionSymbols returns AST/declaration symbols for another open
// same-language buffer without falling back to raw word scanning.
func (a *App) openDocCompletionSymbols(od *editor.Document) []syntax.CompletionSymbol {
	if od == nil || od.Buffer == nil {
		return nil
	}
	if st := a.syntaxDocs[od]; st != nil && len(st.symbols) > 0 {
		return st.symbols
	}
	if a.openDocSymCache != nil {
		if entry, ok := a.openDocSymCache[od]; ok && entry.buffer == od.Buffer && entry.version == od.Buffer.Version && entry.path == od.Path {
			return entry.syms
		}
	}
	limit := min(od.Buffer.Len(), completionOtherDocMaxBytes)
	if limit <= 0 {
		return nil
	}
	if limit < od.Buffer.Len() {
		limit = od.Buffer.Prev(limit)
	}
	raw := []byte(od.Buffer.Slice(0, limit))
	var syms []syntax.CompletionSymbol
	if syntax.Supported(od.Path) {
		if sdoc := syntax.OpenOwned(od.Path, raw); sdoc != nil {
			syms = sdoc.CompletionSymbols()
			sdoc.Close()
		}
	}
	if syms == nil {
		syms = syntax.ScanCodeDeclarations(od.Path, raw)
	}
	if a.openDocSymCache == nil {
		a.openDocSymCache = map[*editor.Document]openDocSymCacheEntry{}
	}
	if len(a.openDocSymCache) >= 32 {
		clear(a.openDocSymCache)
	}
	a.openDocSymCache[od] = openDocSymCacheEntry{
		path:    od.Path,
		buffer:  od.Buffer,
		version: od.Buffer.Version,
		syms:    syms,
	}
	return syms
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

func isLocalMemberTrigger(b *text.Buffer, head int, typed string) bool {
	switch typed {
	case ".":
		return true
	case ":":
		return head >= 2 && b.ByteAt(head-2) == ':'
	case ">":
		return head >= 2 && b.ByteAt(head-2) == '-'
	}
	return false
}

// memberContextBeforeAnchor reports whether anchor sits directly after a member
// access operator (`.`, `::`, `->`) and returns the preceding receiver
// identifier if present (e.g. `a` in `a.view` or `Buffer` in `d.Buffer.Len`).
func memberContextBeforeAnchor(b *text.Buffer, anchor int, triggerChar string) (string, bool) {
	opStart := -1
	if anchor > 0 {
		prev := b.ByteAt(anchor - 1)
		switch {
		case prev == '.':
			opStart = anchor - 1
		case prev == ':' && anchor >= 2 && b.ByteAt(anchor-2) == ':':
			opStart = anchor - 2
		case prev == '>' && anchor >= 2 && b.ByteAt(anchor-2) == '-':
			opStart = anchor - 2
		}
	}
	if opStart < 0 {
		if triggerChar == "." || triggerChar == ":" || triggerChar == ">" {
			return "", true
		}
		return "", false
	}
	// Skip optional spaces/tabs or simple `)` after a chained call before operator.
	pos := opStart
	for pos > 0 && (b.ByteAt(pos-1) == ' ' || b.ByteAt(pos-1) == '\t') {
		pos--
	}
	end := pos
	for pos > 0 {
		p := b.Prev(pos)
		r, _ := utf8.DecodeRuneInString(b.Slice(p, pos))
		if !isIdentContinueRune(r) {
			break
		}
		pos = p
	}
	if pos < end {
		return b.Slice(pos, end), true
	}
	return "", true
}

func isMemberTriggerContext(b *text.Buffer, head int, triggerChar string) bool {
	anchor := completionPrefixAnchor(b, head)
	_, ok := memberContextBeforeAnchor(b, anchor, triggerChar)
	return ok
}

const (
	matchTierAnchoredFuzzy = 0
	matchTierSubstring     = 1
	matchTierBoundary      = 2
	matchTierPrefixCI      = 3
	matchTierPrefix        = 4
	matchTierExactCI       = 5
	matchTierExact         = 6
)

func offsetInByteRanges(off int, ranges []syntax.ByteRange) bool {
	if len(ranges) == 0 {
		return false
	}
	i := sort.Search(len(ranges), func(i int) bool { return ranges[i].End > off })
	return i < len(ranges) && off >= ranges[i].Start && off < ranges[i].End
}

type rankedCompletion struct {
	order      int
	tier       int
	subScore   int
	kindRank   int
	identLen   int
	deprecated bool
}

func normalizeCompletionTarget(cand completionCandidate) (string, string) {
	target := cand.Item.FilterText
	if target == "" {
		target = cand.Item.Label
		// Strip leading decorative spaces / bullets used by servers like clangd.
		target = strings.TrimLeft(target, " \t•")
	}
	bare := bareIdentPart(target)
	return target, bare
}

func bareIdentPart(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '(' || s[i] == ' ' || s[i] == '<' || s[i] == ':' {
			if i > 0 {
				return s[:i]
			}
			break
		}
	}
	return s
}

func completionKindRank(kind int) int {
	switch kind {
	case 5, 10: // Field, Property
		return 60
	case 2: // Method
		return 58
	case 6: // Variable
		return 54
	case 3, 4: // Function, Constructor
		return 52
	case 21, 20, 12: // Constant, EnumMember, Value
		return 48
	case 22, 7, 8, 13, 25: // Struct, Class, Interface, Enum, TypeParameter
		return 44
	case 9: // Module
		return 36
	case 14: // Keyword
		return 28
	case 15: // Snippet
		return 24
	case 1: // Text
		return 10
	default:
		return 30
	}
}

// matchCompletionCandidate evaluates whether cand matches prefix and classifies
// it into a coarse match tier + intra-tier subScore so LSP SortText is preserved
// within each tier and noisy mid-word / unanchored subsequence matches are rejected.
func matchCompletionCandidate(cand *completionCandidate, prefix, lowerPrefix string, prefixRunes []rune) (tier int, subScore int, identLen int, ok bool) {
	cand.ensureNormalized()
	target, bare := cand.normTarget, cand.normBare
	if target == "" {
		return 0, 0, 0, false
	}
	identLen = len(bare)
	if identLen == 0 {
		identLen = len(target)
	}
	if prefix == "" {
		sub := 0
		if cand.Source == completionSrcBuffer || cand.Source == completionSrcSyntax {
			sub += max(0, 120-cand.Distance/128)
		}
		return matchTierPrefix, sub, identLen, true
	}

	lowerTarget := cand.lowerTarget
	lowerBare := cand.lowerBare

	switch {
	case target == prefix || bare == prefix:
		tier = matchTierExact
		subScore = 1000
	case lowerTarget == lowerPrefix || lowerBare == lowerPrefix:
		tier = matchTierExactCI
		subScore = 900
	case strings.HasPrefix(target, prefix):
		tier = matchTierPrefix
		subScore = 800
	case strings.HasPrefix(lowerTarget, lowerPrefix):
		tier = matchTierPrefixCI
		subScore = 700
	default:
		prefixLen := len(lowerPrefix)
		if !isASCII(lowerPrefix) {
			prefixLen = len(prefixRunes)
		}
		// Single-character prefixes only match at the beginning of the identifier
		// to eliminate mid-word noise across files.
		if prefixLen < 2 {
			return 0, 0, identLen, false
		}
		if camelBonus, matched := camelPrefixScore(bare, prefix, lowerPrefix); matched {
			tier = matchTierBoundary
			subScore = 600 + camelBonus
		} else if idx := findBoundarySubstring(target, lowerTarget, lowerPrefix); idx >= 0 {
			tier = matchTierBoundary
			subScore = 550 - min(200, idx*4)
		} else if prefixLen >= 3 && strings.Contains(lowerTarget, lowerPrefix) {
			idx := strings.Index(lowerTarget, lowerPrefix)
			tier = matchTierSubstring
			subScore = 400 - min(200, idx*4)
		} else if allowsAnchoredFuzzy(cand.Source) {
			part, matched := anchoredFuzzyScore(bare, lowerBare, lowerPrefix, prefixRunes)
			if !matched {
				return 0, 0, identLen, false
			}
			tier = matchTierAnchoredFuzzy
			subScore = part
		} else {
			return 0, 0, identLen, false
		}
	}

	if cand.Source == completionSrcBuffer || cand.Source == completionSrcSyntax {
		subScore += max(0, 120-cand.Distance/128)
	}
	return tier, subScore, identLen, true
}

func allowsAnchoredFuzzy(src completionSource) bool {
	return src == completionSrcLSP ||
		src == completionSrcSyntax ||
		src == completionSrcOtherSyntax ||
		src == completionSrcDirSyntax
}

// findBoundarySubstring returns the earliest index where lowerPrefix occurs as
// a contiguous substring starting at a word boundary in target, or -1.
func findBoundarySubstring(target, lowerTarget, lowerPrefix string) int {
	if lowerPrefix == "" || len(lowerTarget) != len(target) {
		return -1
	}
	offset := 0
	for offset < len(lowerTarget) {
		rel := strings.Index(lowerTarget[offset:], lowerPrefix)
		if rel < 0 {
			return -1
		}
		idx := offset + rel
		if idx == 0 || isCompletionBoundary(target, idx) {
			return idx
		}
		offset = idx + 1
	}
	return -1
}

// anchoredFuzzyScore performs a bounded subsequence match where the first
// character MUST anchor at index 0 or a word boundary in target, preventing
// arbitrary mid-word scatter matches like "st" -> "assistant" or "id" -> "build".
func anchoredFuzzyScore(target, lowerTarget, lowerPrefix string, prefixRunes []rune) (int, bool) {
	if isASCII(lowerTarget) && isASCII(lowerPrefix) {
		n := len(lowerPrefix)
		if n < 2 || len(lowerTarget) < n {
			return 0, false
		}
		maxSpan := max(n*4, n+8)
		best := 0
		found := false
		for start := 0; start < len(lowerTarget); start++ {
			if start > 0 && !isCompletionBoundary(target, start) {
				continue
			}
			if lowerTarget[start] != lowerPrefix[0] {
				continue
			}
			// Forward scan from anchored start.
			j := 1
			end := -1
			for i := start + 1; i < len(lowerTarget); i++ {
				if lowerTarget[i] == lowerPrefix[j] {
					j++
					if j == n {
						end = i
						break
					}
				}
			}
			if end < 0 {
				break
			}
			if end-start > maxSpan {
				continue
			}
			// Score the anchored subsequence in [start, end].
			score := 200
			if start == 0 {
				score += 80
			} else {
				score += 40 - min(40, start*2)
			}
			prev := start
			consec := 0
			j = 1
			for i := start + 1; i <= end && j < n; i++ {
				if lowerTarget[i] == lowerPrefix[j] {
					score += 20
					if i == prev+1 {
						consec++
						score += 30 + consec*5
					} else {
						consec = 0
						if isCompletionBoundary(target, i) {
							score += 40
						} else {
							score -= min(18, (i-prev-1)*3)
						}
					}
					prev = i
					j++
				}
			}
			score -= (end - start) * 2
			if !found || score > best {
				best = score
				found = true
			}
		}
		return best, found
	}

	if len(prefixRunes) < 2 {
		return 0, false
	}
	targetRunes := []rune(lowerTarget)
	if len(targetRunes) < len(prefixRunes) || targetRunes[0] != prefixRunes[0] {
		return 0, false
	}
	part, ok := fzfScoreRunes(lowerTarget, prefixRunes)
	if !ok {
		return 0, false
	}
	return part, true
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
	if prev >= 'a' && prev <= 'z' && cur >= 'A' && cur <= 'Z' {
		return true
	}
	// Acronym boundary: e.g. 'S' in "HTTPServer" or 'P' in "JSONParser".
	if prev >= 'A' && prev <= 'Z' && cur >= 'A' && cur <= 'Z' && idx+1 < len(s) && s[idx+1] >= 'a' && s[idx+1] <= 'z' {
		return true
	}
	// Digit-to-letter boundary: e.g. 'D' in "utf8Decode".
	if prev >= '0' && prev <= '9' && ((cur >= 'A' && cur <= 'Z') || (cur >= 'a' && cur <= 'z')) {
		return true
	}
	return false
}

// camelPrefixScore checks whether prefix matches word boundary initials (e.g. "rfC" -> "refilterCompletion").
func camelPrefixScore(target, prefix, lowerPrefix string) (int, bool) {
	if len(prefix) < 2 || !isASCII(target) || !isASCII(prefix) {
		return 0, false
	}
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
		var rngCache completionRangeCache
		for i := range c.AllItems {
			if !c.AllItems[i].Resolved {
				resolveCompletionCandidateCached(&c.AllItems[i], b, c.Anchor, c.Head, &rngCache)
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

	allItems := c.AllItems
	ranked := make([]rankedCompletion, 0, min(len(allItems), completionMaxVisibleItems*2))
	for i := range allItems {
		cand := &allItems[i]
		tier, subScore, identLen, ok := matchCompletionCandidate(cand, prefix, lowerPrefix, prefixRunes)
		if !ok {
			continue
		}
		ranked = append(ranked, rankedCompletion{
			order:      i,
			tier:       tier,
			subScore:   subScore,
			kindRank:   completionKindRank(cand.Item.Kind),
			identLen:   identLen,
			deprecated: cand.Item.IsDeprecated(),
		})
	}
	if len(ranked) == 0 {
		a.completion = nil
		return
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		ri, rj := ranked[i], ranked[j]
		ci, cj := &allItems[ri.order], &allItems[rj.order]

		// Demote deprecated items below non-deprecated items (except exact match).
		depI := ri.deprecated && ri.tier < matchTierExact
		depJ := rj.deprecated && rj.tier < matchTierExact
		if depI != depJ {
			return !depI
		}

		// Coarse match tier always separates exact / prefix / boundary / substring / fuzzy.
		if prefix != "" && ri.tier != rj.tier {
			return ri.tier > rj.tier
		}

		// LSP items: strict weak ordering preserving Preselect and LSP 3.17
		// SortText (defaulting to Label when omitted) within each match tier.
		if ci.Source == completionSrcLSP && cj.Source == completionSrcLSP {
			if ci.Item.Preselect != cj.Item.Preselect {
				return ci.Item.Preselect
			}
			if ci.sortKey != cj.sortKey {
				return ci.sortKey < cj.sortKey
			}
			if ri.subScore != rj.subScore {
				return ri.subScore > rj.subScore
			}
			if ri.kindRank != rj.kindRank {
				return ri.kindRank > rj.kindRank
			}
			if ri.identLen != rj.identLen {
				return ri.identLen < rj.identLen
			}
			return ri.order < rj.order
		}

		// Local items: boost receiver-owner matches in member access, then source priority.
		if ci.OwnerMatch != cj.OwnerMatch {
			return ci.OwnerMatch
		}
		if ci.Source != cj.Source {
			return ci.Source < cj.Source
		}
		if ri.kindRank != rj.kindRank {
			return ri.kindRank > rj.kindRank
		}
		if ri.subScore != rj.subScore {
			return ri.subScore > rj.subScore
		}
		if ri.identLen != rj.identLen {
			return ri.identLen < rj.identLen
		}
		if ci.Item.Label != cj.Item.Label {
			return ci.Item.Label < cj.Item.Label
		}
		return ri.order < rj.order
	})

	if len(ranked) > completionMaxVisibleItems {
		ranked = ranked[:completionMaxVisibleItems]
	}

	items := make([]lsp.Completion, len(ranked))
	visibleCands := make([]completionCandidate, len(ranked))
	visibleAllIdx := make([]int, len(ranked))
	matches := make([][]int, len(ranked))
	newSelected := 0
	topCand := &allItems[ranked[0].order]
	for i, rc := range ranked {
		cand := &allItems[rc.order]
		items[i] = cand.Item
		visibleCands[i] = *cand
		visibleAllIdx[i] = rc.order
		if prefix != "" {
			matches[i] = fuzzyMatchPositions(cand.Item.Label, prefix)
		}
		if prevSelectedLabel != "" && cand.Item.Label == prevSelectedLabel && newSelected == 0 && i > 0 {
			if !rc.deprecated && (!topCand.Item.Preselect || cand.Item.Preselect) &&
				(prefix == "" || (rc.tier == ranked[0].tier && rc.subScore == ranked[0].subScore)) {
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
	bindings := a.completionLSPBindings(d)
	hasLSP := len(bindings) > 0

	// Check LSP-advertised trigger characters first (e.g. '.', ':', '>', '/', '@').
	if hasLSP && matchesTriggerChar(allCompletionTriggerChars(bindings, d.Path), typed) {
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
	// Member-access trigger for local completion when LSP is unavailable/starting.
	if !hasLSP && a.cfg.LocalCompletionFallback() && a.cfg.AutoTriggerCompletion() && isLocalMemberTrigger(d.Buffer, head, typed) {
		a.dismissCompletion()
		a.scheduleCompletion(completionLocalDelay, 2, typed)
		return
	}

	if isCompletionIdentRuneString(typed) {
		if a.completion != nil && a.completion.Doc == d {
			// If LSP became active while an old local fallback popup was showing,
			// immediately transition to semantic LSP completion.
			if hasLSP && !a.completion.FromLSP {
				a.dismissCompletion()
				if a.cfg.AutoTriggerCompletion() {
					a.scheduleCompletionRefetch(completionTriggerDelay, 1, "")
				}
				return
			}
			incomplete := a.completion.Incomplete
			needsRefetch := a.completion.NeedsRefetch
			fromLSP := a.completion.FromLSP
			a.refilterCompletion()
			if fromLSP && (incomplete || needsRefetch) && a.cfg.AutoTriggerCompletion() {
				trigKind := 3
				if a.completion == nil || needsRefetch {
					trigKind = 1
				}
				a.scheduleCompletionRefetch(completionIncompleteDelay, trigKind, "")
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
				// Preserve snappy scheduling if user typed an identifier right after
				// a pending trigger character like '.' before its 30ms timer fired.
				delay := completionLSPDelay
				if !a.completionDue.IsZero() && a.completionTriggerKind == 2 {
					delay = completionTriggerDelay
				}
				a.scheduleCompletion(delay, 1, "")
			}
		} else if a.cfg.LocalCompletionFallback() {
			_, memberCtx := memberContextBeforeAnchor(d.Buffer, anchor, "")
			minPrefix := completionLocalMinPrefix
			if memberCtx {
				minPrefix = 1
			}
			if prefixRunes >= minPrefix {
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
// When backspacing before FetchHead or on an incomplete LSP list, schedules a
// non-blocking refetch so server-filtered fields/methods reappear.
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
	if head == c.Anchor && c.TriggerChar == "" && !c.FromLSP && !c.MemberCtx {
		a.dismissCompletion()
		return
	}
	shouldRefetch := c.FromLSP && (head < c.FetchHead || c.Incomplete)
	if shouldRefetch {
		c.NeedsRefetch = true
	}
	a.refilterCompletion()
	if shouldRefetch && a.cfg.AutoTriggerCompletion() {
		if len(a.completionLSPBindings(v.Doc)) > 0 {
			a.scheduleCompletionRefetch(completionIncompleteDelay, 1, "")
		}
	}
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
		if bindings := a.completionLSPBindings(d); len(bindings) > 0 {
			client = bindings[0].Client
		} else if b := a.primaryLSPBinding(d, ""); b != nil {
			client = b.Client
		}
	}
	if client == nil || !client.SupportsCompletionResolveFor(d.Path) {
		return nil
	}
	if !a.docHasLSPClient(d, client) {
		return nil
	}
	return client
}

func shouldResolveCompletionForDisplay(cand completionCandidate) bool {
	return !cand.ItemResolved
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
	if !shouldResolveCompletionForDisplay(cand) {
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
	if !shouldResolveCompletionForDisplay(cand) {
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
			updated := c.AllItems[allIdx]
			applyResolvedCompletionToCandidate(&updated, resolved, c, d.Buffer, anchor, head)
			c.AllItems[allIdx] = updated
			for i, idx := range c.VisibleAllIdx {
				if idx == allIdx && i < len(c.Items) && i < len(c.VisibleCandidates) {
					c.Items[i] = updated.Item
					c.VisibleCandidates[i] = updated
				}
			}
			a.invalidate()
		})
	})
}

func cloneEditTxns(txns [][]text.Edit) [][]text.Edit {
	if len(txns) == 0 {
		return nil
	}
	out := make([][]text.Edit, len(txns))
	for i, txn := range txns {
		out[i] = append([]text.Edit(nil), txn...)
	}
	return out
}

func rangePtrEqual(a, b *lsp.Range) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func completionTextEditRangeEqual(a, b *lsp.CompletionTextEdit) bool {
	if a == nil || b == nil {
		return a == b
	}
	return rangePtrEqual(a.Range, b.Range) &&
		rangePtrEqual(a.Insert, b.Insert) &&
		rangePtrEqual(a.Replace, b.Replace)
}

func completionTextEditEqual(a, b *lsp.CompletionTextEdit) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.NewText == b.NewText && completionTextEditRangeEqual(a, b)
}

func lspTextEditsEqual(a, b []lsp.TextEdit) bool {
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

// applyResolvedCompletionToCandidate merges a completionItem/resolve response
// into cand while preserving any primary/additional edits already mapped
// through user typing since the initial completion request.
func applyResolvedCompletionToCandidate(cand *completionCandidate, resolved lsp.Completion, c *completionState, curBuf *text.Buffer, anchor, head int) {
	if cand == nil {
		return
	}
	orig := *cand
	origItem := orig.Item
	merged := mergeResolvedCompletion(origItem, resolved)
	cand.Item = merged
	cand.ItemResolved = true

	// 1. Primary edit: preserve already-mapped MainEdit when resolve did not
	// change TextEdit (including when servers omit inherited itemDefaults.editRange
	// or echo back the original textEdit verbatim).
	textEditChanged := resolved.TextEdit != nil && !completionTextEditEqual(origItem.TextEdit, resolved.TextEdit)
	if orig.Resolved && !orig.InvalidEdit && !textEditChanged {
		cand.Resolved = true
		cand.HasMainEdit = orig.HasMainEdit
		cand.MainEdit = orig.MainEdit
		cand.InvalidEdit = false
	} else if orig.Resolved && !orig.InvalidEdit && orig.HasMainEdit &&
		resolved.TextEdit != nil && completionTextEditRangeEqual(origItem.TextEdit, resolved.TextEdit) {
		// Same range, updated NewText only: keep mapped [Start, End) and update Text.
		cand.Resolved = true
		cand.HasMainEdit = true
		cand.MainEdit = orig.MainEdit
		cand.MainEdit.Text = resolved.TextEdit.NewText
		cand.InvalidEdit = false
	} else {
		cand.Resolved = false
		cand.HasMainEdit = false
		cand.InvalidEdit = false
		if c != nil && c.RequestSnapshot != nil && !c.PostUnmappable {
			tmp := completionCandidate{Item: lsp.Completion{Label: merged.Label, TextEdit: merged.TextEdit}}
			resolveCompletionCandidate(&tmp, c.RequestSnapshot, c.RequestAnchor, c.RequestHead)
			mappedOK := !tmp.InvalidEdit
			for _, txn := range c.PostTxns {
				if !mappedOK || !mapCandidateThroughEdits(&tmp, txn) {
					mappedOK = false
					break
				}
			}
			if mappedOK {
				cand.Resolved = true
				cand.HasMainEdit = tmp.HasMainEdit
				cand.MainEdit = tmp.MainEdit
			} else {
				cand.Resolved = true
				cand.InvalidEdit = true
			}
		} else {
			tmp := completionCandidate{Item: lsp.Completion{Label: merged.Label, TextEdit: merged.TextEdit}}
			resolveCompletionCandidate(&tmp, curBuf, anchor, head)
			cand.Resolved = tmp.Resolved
			cand.HasMainEdit = tmp.HasMainEdit
			cand.MainEdit = tmp.MainEdit
			cand.InvalidEdit = tmp.InvalidEdit
		}
	}

	if cand.InvalidEdit {
		cand.AdditionalEdits = nil
		return
	}

	// 2. Additional text edits: keep already-mapped edits if unchanged. When
	// completionItem/resolve returns new additionalTextEdits, the server
	// computed them against the document version already synced via didChange
	// before resolve was issued (which matches curBuf), so parse them directly
	// against curBuf rather than replaying pre-resolve typing transactions.
	addChanged := len(resolved.AdditionalTextEdits) > 0 && (!orig.Resolved || !lspTextEditsEqual(origItem.AdditionalTextEdits, resolved.AdditionalTextEdits))
	if !addChanged && orig.Resolved && !orig.InvalidEdit {
		if len(orig.AdditionalEdits) > 0 {
			cand.AdditionalEdits = append([]text.Edit(nil), orig.AdditionalEdits...)
		} else {
			cand.AdditionalEdits = nil
		}
		return
	}
	if len(merged.AdditionalTextEdits) == 0 {
		cand.AdditionalEdits = nil
		return
	}

	if !addChanged && c != nil && c.RequestSnapshot != nil && !c.PostUnmappable && len(c.PostTxns) > 0 {
		// Unresolved edits inherited from the initial completion response:
		// resolve on the request snapshot together with the original main edit
		// anchor and map through PostTxns.
		tmp := completionCandidate{Item: lsp.Completion{
			Label:               merged.Label,
			TextEdit:            origItem.TextEdit,
			AdditionalTextEdits: merged.AdditionalTextEdits,
		}}
		resolveCompletionCandidate(&tmp, c.RequestSnapshot, c.RequestAnchor, c.RequestHead)
		if !tmp.HasMainEdit {
			tmp.HasMainEdit = true
			tmp.MainEdit = text.Edit{Start: c.RequestAnchor, End: c.RequestHead}
		}
		mappedOK := !tmp.InvalidEdit
		for _, txn := range c.PostTxns {
			if !mappedOK || !mapCandidateThroughEdits(&tmp, txn) {
				mappedOK = false
				break
			}
		}
		if mappedOK {
			cand.AdditionalEdits = tmp.AdditionalEdits
			return
		}
		cand.InvalidEdit = true
		cand.AdditionalEdits = nil
		return
	}

	edits, err := lsp.Edits(curBuf, merged.AdditionalTextEdits)
	if err != nil {
		cand.InvalidEdit = true
		cand.AdditionalEdits = nil
		return
	}
	cand.AdditionalEdits = edits
}

func mergeResolvedCompletion(orig, resolved lsp.Completion) lsp.Completion {
	out := orig
	if resolved.Detail != "" {
		out.Detail = resolved.Detail
	}
	if resolved.LabelDetails != nil {
		out.LabelDetails = resolved.LabelDetails
	}
	if resolved.Documentation != "" {
		out.Documentation = resolved.Documentation
	}
	if len(resolved.RawDocumentation) > 0 {
		out.RawDocumentation = resolved.RawDocumentation
	}
	if len(resolved.Tags) > 0 {
		out.Tags = resolved.Tags
	}
	if resolved.IsDeprecated() {
		out.Deprecated = true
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
	a.completionRefetch = false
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
	anchor := c.Anchor
	hasAnchor := c.HasAnchor

	client := a.completionResolveClient(d, cand)
	needsDeferredResolve := c.FromLSP && !cand.ItemResolved && len(cand.Item.AdditionalTextEdits) == 0 && client != nil

	// Commit the primary completion edit synchronously so subsequent keystrokes
	// (e.g. Tab -> 'X' or Tab -> '.') always land in order and never swallow the
	// confirmed completion while waiting on completionItem/resolve.
	if !a.applyAcceptedCompletion(d, version, anchor, head, hasAnchor, cand) {
		return
	}

	if needsDeferredResolve {
		// applyAcceptedCompletion already synced the post-primary buffer via
		// textDocument/didChange ahead of this completionItem/resolve request
		// on the client's FIFO queue. Snapshot the post-primary buffer so
		// resolved additionalTextEdits are parsed against the exact server
		// document version, and only replay transactions after that snapshot.
		baseSnap := d.Buffer.Snapshot()
		a.completionAcceptSeq++
		acceptSeq := a.completionAcceptSeq
		ctx, cancel := context.WithTimeout(a.ctx, completionAcceptResolveMax)
		pending := &pendingAcceptResolve{
			Seq:             acceptSeq,
			Doc:             d,
			Buffer:          d.Buffer,
			Client:          client,
			BaseSnap:        baseSnap,
			PostMainVersion: d.Buffer.Version,
			Cancel:          cancel,
		}
		a.pendingAcceptResolves = append(a.pendingAcceptResolves, pending)
		client.ResolveCompletion(ctx, cand.Item, func(resolved lsp.Completion, err error) {
			a.post(func() {
				cancel()
				p, ok := a.removePendingAcceptResolve(acceptSeq)
				if !ok || err != nil || p.Unmappable || len(resolved.AdditionalTextEdits) == 0 {
					return
				}
				if (!a.isDocumentOpen(d) && (a.view() == nil || a.view().Doc != d)) || d.Buffer != p.Buffer || a.readOnly || a.isPreviewDoc(d) {
					return
				}
				if !a.docHasLSPClient(d, p.Client) || !p.Client.SupportsCompletion(d.Path) {
					return
				}
				rawEdits, parseErr := lsp.Edits(p.BaseSnap, resolved.AdditionalTextEdits)
				if parseErr != nil || len(rawEdits) == 0 {
					return
				}
				mappedEdits, mappedOK := mapAdditionalEditsThroughTxns(rawEdits, p.Txns)
				if !mappedOK || len(mappedEdits) == 0 {
					return
				}
				mergeUndo := d.Buffer.Version == p.PostMainVersion
				a.applyDeferredCompletionEdits(d, mappedEdits, mergeUndo)
			})
		})
	}
}

func mapAdditionalEditsThroughTxns(edits []text.Edit, txns [][]text.Edit) ([]text.Edit, bool) {
	mapped := append([]text.Edit(nil), edits...)
	for _, txn := range txns {
		delta := 0
		for _, raw := range txn {
			uStart := raw.Start + delta
			uEnd := raw.End + delta
			uDelta := len(raw.Text) - (uEnd - uStart)
			for i := range mapped {
				ae := &mapped[i]
				switch {
				case ae.End < uStart:
					// Strictly before edit: unchanged.
				case ae.End == uStart && ae.Start == ae.End && uStart == uEnd:
					// Zero-width insert at the exact same offset: ambiguous ordering.
					return nil, false
				case ae.End <= uStart:
					// Adjacent before non-empty replacement: unchanged.
				case ae.Start >= uEnd:
					// At or after edit end: shift by delta.
					ae.Start += uDelta
					ae.End += uDelta
				default:
					// Overlaps edit: abort safely.
					return nil, false
				}
			}
			delta += uDelta
		}
	}
	return mapped, true
}

func mapOffsetForDeferredEdit(p int, edits []text.Edit) int {
	delta := 0
	for _, e := range edits {
		if p < e.Start {
			continue
		}
		if e.Start == e.End && p == e.Start {
			// Keep a caret placed directly at a zero-width deferred insert stationary.
			continue
		}
		if p <= e.End {
			return e.Start + delta + len(e.Text)
		}
		delta += len(e.Text) - (e.End - e.Start)
	}
	return p + delta
}

func shiftCompletionStateBeforeAnchor(c *completionState, edits []text.Edit, newVersion int) bool {
	if c == nil || len(edits) == 0 {
		return true
	}
	delta := 0
	for _, e := range edits {
		if e.End > c.Anchor || (e.Start == e.End && e.End == c.Anchor) {
			return false
		}
		delta += len(e.Text) - (e.End - e.Start)
	}
	c.Version = newVersion
	c.Anchor += delta
	c.Head += delta
	c.FetchHead += delta
	c.RequestAnchor += delta
	c.RequestHead += delta
	if c.RequestSnapshot != nil {
		c.PostUnmappable = true
	}
	shiftCand := func(cand *completionCandidate) {
		if !cand.Resolved {
			return
		}
		if cand.HasMainEdit {
			cand.MainEdit.Start += delta
			cand.MainEdit.End += delta
		}
		if len(cand.AdditionalEdits) > 0 {
			if mapped, ok := mapAdditionalEditsThroughTxns(cand.AdditionalEdits, [][]text.Edit{edits}); ok {
				cand.AdditionalEdits = mapped
			} else {
				cand.InvalidEdit = true
				cand.AdditionalEdits = nil
			}
		}
	}
	for i := range c.AllItems {
		shiftCand(&c.AllItems[i])
	}
	for i := range c.VisibleCandidates {
		shiftCand(&c.VisibleCandidates[i])
	}
	return true
}

func (a *App) applyDeferredCompletionEdits(d *editor.Document, edits []text.Edit, mergeUndo bool) bool {
	if d == nil || d.Buffer == nil || len(edits) == 0 {
		return false
	}
	b := d.Buffer
	edits = append([]text.Edit(nil), edits...)
	for _, ed := range edits {
		if ed.Start < 0 || ed.End < ed.Start || ed.End > b.Len() {
			return false
		}
	}
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	for i := 1; i < len(edits); i++ {
		if edits[i].Start < edits[i-1].End {
			return false
		}
	}

	var curView *editor.View
	if v := a.view(); v != nil && v.Doc == d {
		curView = v
	}
	primary := curView
	if primary == nil {
		for _, p := range a.editorPanes() {
			if v := p.ViewCache[d]; v != nil {
				primary = v
				break
			}
		}
	}

	before := []text.Selection{{}}
	if primary != nil {
		before = append([]text.Selection(nil), primary.Selections...)
	}
	after := make([]text.Selection, len(before))
	for i, s := range before {
		after[i] = text.Selection{
			Anchor: mapOffsetForDeferredEdit(s.Anchor, edits),
			Head:   mapOffsetForDeferredEdit(s.Head, edits),
		}
	}
	var applied bool
	if mergeUndo {
		applied = b.ApplyMergeIntoPrevious(edits, before, after)
	} else {
		applied = b.Apply(edits, before, after)
	}
	if !applied {
		return false
	}
	// Only update the active view here; syncDocumentChange maps every inactive
	// split pane's view once using mapOffsetForDeferredEdit.
	if curView != nil {
		curView.Selections = after
	}

	var canceledReq *completionRequestState
	if a.completionReq != nil && a.completionReq.Doc == d {
		canceledReq = a.completionReq
	}

	a.applyingDeferredCompEdits = true
	a.changed(d)
	a.applyingDeferredCompEdits = false

	// If this deferred edit invalidated an in-flight completion request on the
	// same document (e.g. user accepted Buffer then typed '.' before the
	// top-of-file import arrived), immediately re-issue the request at the
	// shifted cursor position so member completions are never lost.
	if canceledReq != nil && a.completionReq == nil && a.completion == nil {
		if a.focus == "editor" && a.modal == nil && !a.isActiveDocReadOnly() {
			if v := a.view(); v != nil && v.Doc == d && len(v.Selections) == 1 && v.Selections[0].Empty() {
				if bindings := a.completionLSPBindings(d); len(bindings) > 0 {
					head := v.Head()
					prevStr := ""
					if head > 0 {
						prevStr = d.Buffer.Slice(d.Buffer.Prev(head), head)
					}
					nextKind := 1
					nextTrig := ""
					trigs := allCompletionTriggerChars(bindings, d.Path)
					if canceledReq.TriggerKind == 2 && canceledReq.TriggerChar != "" && prevStr == canceledReq.TriggerChar &&
						(matchesTriggerChar(trigs, prevStr) || prevStr == ".") {
						nextKind = 2
						nextTrig = prevStr
					} else if matchesTriggerChar(trigs, prevStr) {
						nextKind = 2
						nextTrig = prevStr
					}
					if canceledReq.Manual || (a.cfg.AutoTriggerCompletion() && (nextKind == 2 || isCompletionIdentRuneString(prevStr) || isMemberTriggerContext(d.Buffer, head, ""))) {
						a.requestCompletionInternal(canceledReq.Manual, nextKind, nextTrig, true)
					}
				}
			}
		}
	}

	a.invalidate()
	return true
}

func (a *App) applyAcceptedCompletion(d *editor.Document, version, anchor, head int, hasAnchor bool, cand completionCandidate) bool {
	if a.view() == nil || d != a.view().Doc || version != d.Buffer.Version || a.isActiveDocReadOnly() {
		return false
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
			return false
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
					return false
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
			return false
		}
	}
	cursorRel := len(edit.Text)
	var parsedSnippet editor.ParsedSnippet
	isSnippet := false
	if it.InsertTextFormat == 2 {
		parsedSnippet = editor.ParseSnippet(edit.Text, a.buildSnippetContext(d, edit.Start))
		edit.Text = parsedSnippet.Text
		cursorRel = parsedSnippet.InitialCursor()
		isSnippet = true
	}
	edits = append(edits, edit)
	for _, ed := range edits {
		if ed.Start < 0 || ed.End < ed.Start || ed.End > b.Len() {
			a.notify("Completion edit range is out of date")
			return false
		}
	}
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	if !a.apply(edits) {
		a.notify("Completion contained conflicting edits")
		return false
	}
	baseOffset := edit.Start
	for _, e := range edits {
		if e.Start < edit.Start {
			baseOffset += len(e.Text) - (e.End - e.Start)
		}
	}
	if isSnippet && parsedSnippet.HasInteractiveStops() {
		a.startSnippetSession(a.view(), parsedSnippet, baseOffset)
		return true
	}
	a.view().Set(baseOffset+cursorRel, false)
	return true
}

func (a *App) toggleAutoTriggerCompletion() {
	next := !a.cfg.AutoTriggerCompletion()
	a.cfg.CompletionAutoTrigger = config.BoolPtr(next)
	if !next {
		a.dismissCompletion()
	}
	state := "off"
	if next {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveCompletionAutoTrigger(a.cfg.FilePath, next); err != nil {
			a.notify("Auto Completion " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Auto Completion: " + state)
}

func (a *App) toggleLocalCompletionFallback() {
	next := !a.cfg.LocalCompletionFallback()
	a.cfg.CompletionLocalFallback = config.BoolPtr(next)
	state := "off"
	if next {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveCompletionLocalFallback(a.cfg.FilePath, next); err != nil {
			a.notify("Local Completion Fallback " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Local Completion Fallback: " + state)
}

func (a *App) completionSettingsMenu() {
	autoLabel := "Off"
	if a.cfg.AutoTriggerCompletion() {
		autoLabel = "On"
	}
	localLabel := "Off"
	if a.cfg.LocalCompletionFallback() {
		localLabel = "On"
	}
	items := []item{
		{Label: "Auto-Trigger Popup Completion", Detail: autoLabel, Action: a.toggleAutoTriggerCompletion},
		{Label: "Local Fallback (AST / Buffer / Keywords)", Detail: localLabel, Action: a.toggleLocalCompletionFallback},
	}
	a.setModal(&modal{
		Title:      "Code Completion Settings",
		Compact:    true,
		AutoHeight: true,
		Hint:       "↑/↓ choose · Enter toggles · Esc closes",
		Items:      items,
	})
}
