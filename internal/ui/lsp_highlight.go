package ui

import (
	"context"
	"sort"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

const docHighlightDebounce = 150 * time.Millisecond

type docHighlightState struct {
	Doc     *editor.Document
	Buffer  *text.Buffer
	Client  *lsp.Client
	Version int
	Head    int
	Spans   []docHighlightSpan
}

func (a *App) clearDocHighlights() {
	if a.docHighlightCancel != nil {
		a.docHighlightCancel()
		a.docHighlightCancel = nil
	}
	a.docHighlightReqDoc = nil
	a.docHighlightReqClient = nil
	a.docHighlightDue = zeroTime
	a.docHighlightSeq++
	if a.docHighlight != nil {
		a.docHighlight = nil
		a.invalidate()
	}
}

func (a *App) clearDocHighlightsForClient(c *lsp.Client) {
	if c == nil {
		return
	}
	if a.docHighlightReqClient == c || (a.docHighlight != nil && a.docHighlight.Client == c) {
		a.clearDocHighlights()
	}
}

func (a *App) clearDocHighlightsForDocClient(d *editor.Document, c *lsp.Client) bool {
	if d == nil || c == nil {
		return false
	}
	matchedReq := a.docHighlightReqClient == c && (a.docHighlightReqDoc == nil || a.docHighlightReqDoc == d)
	matchedState := a.docHighlight != nil && a.docHighlight.Doc == d && a.docHighlight.Client == c
	if !matchedReq && !matchedState {
		return false
	}
	if matchedReq && matchedState {
		a.clearDocHighlights()
		return true
	}
	if matchedReq {
		if a.docHighlightCancel != nil {
			a.docHighlightCancel()
			a.docHighlightCancel = nil
		}
		a.docHighlightReqDoc = nil
		a.docHighlightReqClient = nil
		a.docHighlightDue = zeroTime
		a.docHighlightSeq++
	}
	if matchedState {
		a.docHighlight = nil
		a.invalidate()
	}
	return true
}

func (a *App) onDocHighlightBufferChanged(d *editor.Document) {
	if d == nil {
		return
	}
	if (a.docHighlight != nil && a.docHighlight.Doc == d) || a.docHighlightReqDoc == d {
		a.clearDocHighlights()
		return
	}
	if a.view() != nil && a.view().Doc == d {
		if a.docHighlightCancel != nil {
			a.docHighlightCancel()
			a.docHighlightCancel = nil
		}
		a.docHighlightReqDoc = nil
		a.docHighlightReqClient = nil
		a.docHighlightDue = zeroTime
		a.docHighlightSeq++
	}
}

func (a *App) onDocHighlightDocumentClosed(d *editor.Document) {
	if d == nil {
		return
	}
	if (a.docHighlight != nil && a.docHighlight.Doc == d) || a.docHighlightReqDoc == d {
		a.clearDocHighlights()
	}
}

func (a *App) scheduleDocHighlight() {
	if a.focus != "editor" || a.modal != nil || a.comparing() {
		return
	}
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		a.clearDocHighlights()
		return
	}
	if len(v.Selections) != 1 || !v.Selections[0].Empty() {
		a.clearDocHighlights()
		return
	}
	d := v.Doc
	binding := a.primaryLSPBinding(d, "documentHighlightProvider")
	if binding == nil {
		a.clearDocHighlights()
		return
	}
	c := binding.Client
	head := v.Head()
	// Avoid flicker while the caret moves inside an already-highlighted symbol span.
	if st := a.docHighlight; st != nil && st.Doc == d && st.Buffer == d.Buffer && st.Version == d.Buffer.Version {
		for _, sp := range st.Spans {
			if head >= sp.Start && head <= sp.End {
				st.Head = head
				return
			}
		}
		a.clearDocHighlights()
	}
	if a.docHighlightCancel != nil {
		a.docHighlightCancel()
		a.docHighlightCancel = nil
	}
	a.docHighlightReqDoc = d
	a.docHighlightReqClient = c
	a.docHighlightSeq++
	a.docHighlightDue = time.Now().Add(docHighlightDebounce)
}

func (a *App) nextDocHighlightWake() time.Time {
	return a.docHighlightDue
}

func (a *App) runScheduledDocHighlight(now time.Time) {
	if a.docHighlightDue.IsZero() || now.Before(a.docHighlightDue) {
		return
	}
	a.docHighlightDue = zeroTime
	if a.focus != "editor" || a.modal != nil || a.comparing() {
		return
	}
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return
	}
	if len(v.Selections) != 1 || !v.Selections[0].Empty() {
		a.clearDocHighlights()
		return
	}
	d := v.Doc
	b := d.Buffer
	binding := a.primaryLSPBinding(d, "documentHighlightProvider")
	if binding == nil {
		a.clearDocHighlights()
		return
	}
	c := binding.Client
	head := v.Head()
	version := b.Version
	if a.docHighlightCancel != nil {
		a.docHighlightCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.docHighlightCancel = cancel
	a.docHighlightReqDoc = d
	a.docHighlightReqClient = c
	a.docHighlightSeq++
	seq := a.docHighlightSeq
	c.DocumentHighlight(ctx, d.Path, lsp.At(b, head), func(items []lsp.DocumentHighlight, err error) {
		a.postQuiet(func() {
			if a.docHighlightSeq != seq {
				return
			}
			a.docHighlightCancel = nil
			a.docHighlightReqDoc = nil
			a.docHighlightReqClient = nil
			cancel()
			if err != nil {
				return
			}
			if !a.docHasLSPClient(d, c) {
				return
			}
			curView := a.view()
			if curView == nil || curView.Doc != d || d.Buffer != b || d.Buffer.Version != version {
				return
			}
			if len(curView.Selections) != 1 || !curView.Selections[0].Empty() || curView.Head() != head {
				return
			}
			if len(items) == 0 {
				if a.docHighlight != nil {
					a.docHighlight = nil
					a.invalidate()
				}
				return
			}
			spans := make([]docHighlightSpan, 0, len(items))
			for _, it := range items {
				s := lsp.Offset(b, it.Range.Start)
				e := lsp.Offset(b, it.Range.End)
				if e <= s {
					continue
				}
				kind := it.Kind
				if kind < lsp.HighlightText || kind > lsp.HighlightWrite {
					kind = lsp.HighlightText
				}
				spans = append(spans, docHighlightSpan{Start: s, End: e, Kind: kind})
			}
			if len(spans) == 0 {
				if a.docHighlight != nil {
					a.docHighlight = nil
					a.invalidate()
				}
				return
			}
			sort.Slice(spans, func(i, j int) bool {
				if spans[i].Start != spans[j].Start {
					return spans[i].Start < spans[j].Start
				}
				return spans[i].End < spans[j].End
			})
			a.docHighlight = &docHighlightState{
				Doc:     d,
				Buffer:  b,
				Client:  c,
				Version: version,
				Head:    head,
				Spans:   spans,
			}
			a.invalidate()
		})
	})
}

func (a *App) activeDocHighlightSpans(d *editor.Document) []docHighlightSpan {
	st := a.docHighlight
	if st == nil || d == nil || st.Doc != d || st.Buffer != d.Buffer || st.Version != d.Buffer.Version {
		return nil
	}
	return st.Spans
}

func docHighlightKindAt(spans []docHighlightSpan, pos, end int, idx *int) int {
	for *idx < len(spans) && spans[*idx].End <= pos {
		*idx++
	}
	if *idx < len(spans) && spans[*idx].Start < end && spans[*idx].End > pos {
		return spans[*idx].Kind
	}
	return 0
}

func (a *App) applyDocHighlightStyle(style tcell.Style, kind int) tcell.Style {
	if a.usesTerminalPalette() {
		if kind == lsp.HighlightWrite {
			return style.Underline(tcell.UnderlineStyleSolid, a.colors.warning)
		}
		return style.Underline(tcell.UnderlineStyleDotted, a.colors.info)
	}
	if kind == lsp.HighlightWrite {
		return style.Background(mix(style.GetBackground(), a.colors.warning, 20))
	}
	return style.Background(mix(style.GetBackground(), a.colors.info, 14))
}
