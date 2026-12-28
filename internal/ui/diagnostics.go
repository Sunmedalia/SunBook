package ui

import (
	"sort"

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
	buffer          *text.Buffer
	version         int
	source          []lsp.Diagnostic
	anchored        bool
	serverRevs      map[string]uint64
	spans           []diagnosticSpan
	spansByFirst    []diagnosticSpan
	maxSpanRowDelta int
	rows            map[int]diagnosticRow
}

func (c *diagnosticCache) indexSpans() {
	if len(c.spans) == 0 {
		c.spansByFirst = nil
		c.maxSpanRowDelta = 0
		return
	}
	maxDelta := 0
	sorted := true
	for i, sp := range c.spans {
		if d := sp.last - sp.first; d > maxDelta {
			maxDelta = d
		}
		if i > 0 && c.spans[i-1].first > sp.first {
			sorted = false
		}
	}
	c.maxSpanRowDelta = maxDelta
	if sorted {
		c.spansByFirst = c.spans
		return
	}
	byFirst := make([]diagnosticSpan, len(c.spans))
	copy(byFirst, c.spans)
	sort.SliceStable(byFirst, func(i, j int) bool {
		return byFirst[i].first < byFirst[j].first
	})
	c.spansByFirst = byFirst
}

type diagMarkPayload struct {
	diag     lsp.Diagnostic
	severity int
}

func sameServerRevs(a, b map[string]uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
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
	uri := a.lspURI(d.Path)
	if byServer := a.diagnosticsByServer[uri]; len(byServer) > 0 {
		return a.cachedPartitionedDiagnostics(d, uri, byServer)
	}
	c := a.diagnosticCache[d]
	if c != nil && len(c.serverRevs) > 0 && d.Buffer != nil && d.Buffer.Marks().HasMarks() {
		for key := range c.serverRevs {
			d.Buffer.Marks().ClearNamespace(diagnosticServerMarkNamespace(key))
		}
	}
	source := a.diagnostics[uri].Diagnostics
	sameSource := c != nil && len(c.serverRevs) == 0 && c.buffer == d.Buffer && len(c.source) == len(source)
	if sameSource && len(source) > 0 {
		sameSource = &c.source[0] == &source[0]
	}
	if sameSource && c.version == d.Buffer.Version {
		return c
	}
	if sameSource && len(source) == 0 && len(c.spans) == 0 {
		c.version = d.Buffer.Version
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
		next.indexSpans()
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
	next.indexSpans()
	a.diagnosticCache[d] = next
	return next
}

func (a *App) cachedPartitionedDiagnostics(d *editor.Document, uri string, byServer map[string]lsp.Diagnostics) *diagnosticCache {
	b := d.Buffer
	c := a.diagnosticCache[d]
	curRevs := a.diagnosticServerRev[uri]
	if c != nil && c.buffer == b && c.version == b.Version && len(c.serverRevs) > 0 && sameServerRevs(c.serverRevs, curRevs) {
		return c
	}

	if b != nil && b.Marks().HasMarks() {
		if c == nil || len(c.serverRevs) == 0 {
			b.Marks().ClearNamespace(diagnosticMarkNamespace)
		} else if c.buffer == b {
			for oldKey := range c.serverRevs {
				if _, stillPresent := byServer[oldKey]; !stillPresent {
					b.Marks().ClearNamespace(diagnosticServerMarkNamespace(oldKey))
				}
			}
		}
	}

	keys := make([]string, 0, len(byServer))
	for k := range byServer {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	next := &diagnosticCache{
		buffer:     b,
		version:    b.Version,
		anchored:   b != nil,
		serverRevs: make(map[string]uint64, len(keys)),
	}

	for _, key := range keys {
		rev := curRevs[key]
		next.serverRevs[key] = rev
		ns := diagnosticServerMarkNamespace(key)
		reuseMarks := c != nil && c.buffer == b && c.anchored && b != nil && rev != 0 && c.serverRevs[key] == rev
		if reuseMarks {
			for _, m := range b.Marks().All(ns) {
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
			continue
		}

		batch := byServer[key].Diagnostics
		var marks []text.Mark
		if len(batch) > 0 {
			marks = make([]text.Mark, 0, len(batch))
		}
		for _, diag := range batch {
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
				Namespace:       ns,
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
				b.Marks().ReplaceNamespace(ns, marks)
			} else if b.Marks().HasMarks() {
				b.Marks().ClearNamespace(ns)
			}
		}
	}

	sort.SliceStable(next.spans, func(i, j int) bool {
		if next.spans[i].start != next.spans[j].start {
			return next.spans[i].start < next.spans[j].start
		}
		if next.spans[i].end != next.spans[j].end {
			return next.spans[i].end < next.spans[j].end
		}
		return next.spans[i].severity < next.spans[j].severity
	})
	next.indexSpans()
	a.diagnosticCache[d] = next
	return next
}

func (c *diagnosticCache) row(row int) diagnosticRow {
	if c == nil || len(c.spansByFirst) == 0 {
		return diagnosticRow{}
	}
	if r, ok := c.rows[row]; ok {
		return r
	}
	minFirst := row - c.maxSpanRowDelta
	startIdx := sort.Search(len(c.spansByFirst), func(i int) bool {
		return c.spansByFirst[i].first >= minFirst
	})
	var r diagnosticRow
	for i := startIdx; i < len(c.spansByFirst); i++ {
		span := c.spansByFirst[i]
		if span.first > row {
			break
		}
		if span.first == row {
			r.marker = true
			r.markerSeverity = moreSevere(r.markerSeverity, span.severity)
		}
		if span.last >= row {
			r.spans = append(r.spans, span)
		}
	}
	if c.rows == nil {
		c.rows = make(map[int]diagnosticRow, 32)
	} else if len(c.rows) >= 256 {
		clear(c.rows)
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
