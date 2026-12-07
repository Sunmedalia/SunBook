package ui

import (
	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

const diagnosticMarkNamespace = "lsp.diag"

type diagnosticSpan struct {
	start, end, first, last int
	severity                int
	diag                    lsp.Diagnostic
}
type diagnosticRow struct {
	spans          []diagnosticSpan
	marker         bool
	markerSeverity int
}
type diagnosticCache struct {
	buffer   *text.Buffer
	version  int
	source   []lsp.Diagnostic
	anchored bool
	spans    []diagnosticSpan
	rows     map[int]diagnosticRow
}

type diagMarkPayload struct {
	diag     lsp.Diagnostic
	severity int
}

func normalizeSeverity(s int) int {
	if s < 1 || s > 4 {
		return 1
	}
	return s
}

func moreSevere(current, candidate int) int {
	if current == 0 || (candidate > 0 && candidate < current) {
		return candidate
	}
	return current
}

func (a *App) cachedDiagnostics(d *editor.Document) *diagnosticCache {
	if a.diagnosticCache == nil {
		a.diagnosticCache = make(map[*editor.Document]*diagnosticCache)
	}
	source := a.diagnostics[a.lspURI(d.Path)].Diagnostics
	c := a.diagnosticCache[d]
	sameSource := c != nil && c.buffer == d.Buffer && len(c.source) == len(source)
	if sameSource && len(source) > 0 {
		sameSource = &c.source[0] == &source[0]
	}
	if sameSource && c.version == d.Buffer.Version {
		return c
	}

	b := d.Buffer
	// If the same published diagnostic batch is still active on the same buffer
	// across an edit (version changed), reconstruct spans from MarkSet so
	// underlines and gutter markers shift smoothly without flickering, and
	// diagnostics collapsed by deletions stay gone instead of resurrecting.
	if sameSource && c.anchored && b != nil && len(source) > 0 {
		marks := b.Marks().All(diagnosticMarkNamespace)
		next := &diagnosticCache{
			buffer:   b,
			version:  b.Version,
			source:   source,
			anchored: true,
			spans:    make([]diagnosticSpan, 0, len(marks)),
			rows:     make(map[int]diagnosticRow),
		}
		for _, m := range marks {
			payload, ok := m.Data.(diagMarkPayload)
			if !ok {
				continue
			}
			first, _ := b.Position(m.Start)
			last, _ := b.Position(m.End)
			next.spans = append(next.spans, diagnosticSpan{
				start:    m.Start,
				end:      m.End,
				first:    first,
				last:     last,
				severity: payload.severity,
				diag:     payload.diag,
			})
		}
		a.diagnosticCache[d] = next
		return next
	}

	// Fresh diagnostic batch (or fresh buffer): compute UTF-16 byte spans once
	// and anchor them in Buffer.Marks() so future edits track them automatically.
	next := &diagnosticCache{
		buffer:   b,
		version:  b.Version,
		source:   source,
		anchored: b != nil && len(source) > 0,
		spans:    make([]diagnosticSpan, 0, len(source)),
		rows:     make(map[int]diagnosticRow),
	}
	var marks []text.Mark
	if len(source) > 0 {
		marks = make([]text.Mark, 0, len(source))
	}
	for _, diag := range source {
		start := lsp.Offset(b, diag.Range.Start)
		end := lsp.Offset(b, diag.Range.End)
		if end < start {
			end = start
		}
		sev := normalizeSeverity(diag.Severity)
		next.spans = append(next.spans, diagnosticSpan{
			start:    start,
			end:      end,
			first:    diag.Range.Start.Line,
			last:     diag.Range.End.Line,
			severity: sev,
			diag:     diag,
		})
		marks = append(marks, text.Mark{
			Namespace:       diagnosticMarkNamespace,
			Start:           start,
			End:             end,
			RightGravity:    false,
			EndRightGravity: true,
			DropCollapsed:   true,
			Data:            diagMarkPayload{diag: diag, severity: sev},
		})
	}
	if b != nil {
		if len(marks) > 0 {
			b.Marks().ReplaceNamespace(diagnosticMarkNamespace, marks)
		} else if b.Marks().HasMarks() {
			b.Marks().ClearNamespace(diagnosticMarkNamespace)
		}
	}
	a.diagnosticCache[d] = next
	return next
}

func (c *diagnosticCache) row(row int) diagnosticRow {
	if r, ok := c.rows[row]; ok {
		return r
	}
	// Bound the lazy row index, including documents with very long diagnostics.
	if len(c.rows) >= 256 {
		clear(c.rows)
	}
	var r diagnosticRow
	for _, span := range c.spans {
		if span.first == row {
			r.marker = true
			r.markerSeverity = moreSevere(r.markerSeverity, span.severity)
		}
		if span.first <= row && row <= span.last {
			r.spans = append(r.spans, span)
		}
	}
	c.rows[row] = r
	return r
}

func (r diagnosticRow) severityAt(offset int) int {
	best := 0
	for _, span := range r.spans {
		if offset >= span.start && offset < span.end {
			best = moreSevere(best, span.severity)
			if best == 1 {
				return 1
			}
		}
	}
	return best
}

func (a *App) diagnosticColor(severity int) tcell.Color {
	switch normalizeSeverity(severity) {
	case 2:
		return a.colors.warning
	case 3, 4:
		return a.colors.info
	default:
		return a.colors.danger
	}
}

func (a *App) diagnosticMarker(severity int) (string, tcell.Color) {
	switch normalizeSeverity(severity) {
	case 2:
		return "~", a.colors.warning
	case 3, 4:
		return "·", a.colors.info
	default:
		return "!", a.colors.danger
	}
}
