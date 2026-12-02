package ui

import (
	"github.com/gdamore/tcell/v3"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
)

type diagnosticSpan struct {
	start, end, first, last int
	severity                int
}
type diagnosticRow struct {
	spans          []diagnosticSpan
	marker         bool
	markerSeverity int
}
type diagnosticCache struct {
	version int
	source  []lsp.Diagnostic
	spans   []diagnosticSpan
	rows    map[int]diagnosticRow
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
	source := a.diagnostics[lsp.URI(d.Path)].Diagnostics
	c := a.diagnosticCache[d]
	same := c != nil && c.version == d.Buffer.Version && len(c.source) == len(source)
	if same && len(source) > 0 {
		same = &c.source[0] == &source[0]
	}
	if same {
		return c
	}
	c = &diagnosticCache{version: d.Buffer.Version, source: source, rows: make(map[int]diagnosticRow)}
	for _, diag := range source {
		c.spans = append(c.spans, diagnosticSpan{
			start:    lsp.Offset(d.Buffer, diag.Range.Start),
			end:      lsp.Offset(d.Buffer, diag.Range.End),
			first:    diag.Range.Start.Line,
			last:     diag.Range.End.Line,
			severity: normalizeSeverity(diag.Severity),
		})
	}
	a.diagnosticCache[d] = c
	return c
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
