package ui

import (
	"bytes"
	"context"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

const (
	pickerPreviewMinWidth   = 100
	pickerPreviewMaxBytes   = 256 * 1024
	pickerPreviewCacheLimit = 32
)

type pickerPreviewData struct {
	Path        string
	ModTime     time.Time
	Size        int64
	DocVersion  int
	FromDoc     bool
	ThemeSeq    int
	ThemeSyntax string
	Lines       []string
	LineStarts  []int
	Spans       []tokenSpan
	Truncated   bool
	Err         string
	LastUsed    uint64
}

type pickerPreview struct {
	baseModalContent
	Enabled      bool
	Rect         rect
	Seq          int
	TargetPath   string
	TargetLine   int // 1-based line highlight, 0 means none
	Loading      bool
	LoadingPath  string
	LoadingTheme int
	LoadingSyntx string
	// LoadingBuf and LoadingDocVer identify the document version an in-flight
	// open-document highlight was started for (nil for file loads).
	LoadingBuf    *text.Buffer
	LoadingDocVer int
	Data          *pickerPreviewData
	ManualTop     int
	HasManual     bool
}

type pickerPreviewCache struct {
	entries map[string]*pickerPreviewData
	clock   uint64
}

func newPickerPreview() *pickerPreview {
	return &pickerPreview{
		baseModalContent: baseModalContent{kind: modalKindPickerPreview},
		Enabled:          true,
	}
}

func (p *pickerPreview) ResetFrameGeometry() { p.Rect = rect{} }

func (p *pickerPreview) Layout(_ *App, m *modal, w, h int) modalLayout {
	if !p.Enabled || m.Compact || w < pickerPreviewMinWidth {
		return modalLayout{}
	}
	l := computeSplitModalLayout(w, h, 36, 42, 6)
	p.Rect = l.RightRect
	return l
}

func (p *pickerPreview) RenderRightPane(a *App, m *modal, area rect) {
	a.syncPickerPreview(m)
	a.drawPickerPreview(m, area)
}

func (p *pickerPreview) HandleMouse(a *App, m *modal, x, y int, _ bool, wheel int) bool {
	if wheel != 0 && p.Rect.contains(x, y) {
		a.scrollPickerPreview(m, wheel)
		return true
	}
	return false
}

func (p *pickerPreview) OnSelectionChanged(a *App, m *modal, _ bool) {
	a.syncPickerPreview(m)
}

func (p *pickerPreview) ScrollSecondary(a *App, m *modal, delta int) bool {
	if p.Rect.H > 0 {
		return a.scrollPickerPreview(m, delta)
	}
	return false
}

func (c *pickerPreviewCache) get(path string, themeSeq int, themeSyntax string) *pickerPreviewData {
	if c == nil || c.entries == nil {
		return nil
	}
	entry := c.entries[path]
	if entry == nil || entry.ThemeSeq != themeSeq || entry.ThemeSyntax != themeSyntax {
		return nil
	}
	c.clock++
	entry.LastUsed = c.clock
	return entry
}

func (c *pickerPreviewCache) put(entry *pickerPreviewData) {
	if c == nil || entry == nil || entry.Path == "" {
		return
	}
	if c.entries == nil {
		c.entries = map[string]*pickerPreviewData{}
	}
	c.clock++
	entry.LastUsed = c.clock
	c.entries[entry.Path] = entry
	if len(c.entries) <= pickerPreviewCacheLimit {
		return
	}
	var oldestKey string
	var oldestClock uint64
	for k, v := range c.entries {
		if oldestKey == "" || v.LastUsed < oldestClock {
			oldestKey = k
			oldestClock = v.LastUsed
		}
	}
	delete(c.entries, oldestKey)
}

func (c *pickerPreviewCache) invalidate(path string) {
	if c == nil || c.entries == nil {
		return
	}
	if path == "" {
		clear(c.entries)
		return
	}
	delete(c.entries, path)
}

func (a *App) invalidatePickerPreview(path string) {
	if a.pickerCache != nil {
		a.pickerCache.invalidate(path)
	}
}

func (a *App) pickerPreviewActive(m *modal, w int) bool {
	p := m.pickerPreview()
	return p != nil && p.Enabled && !m.Compact && w >= pickerPreviewMinWidth
}

func pickerPreviewTarget(m *modal) (string, int, bool) {
	p := m.pickerPreview()
	if p == nil || !p.Enabled {
		return "", 0, false
	}
	if m.Selected < 0 || m.Selected >= len(m.Visible) {
		return "", 0, false
	}
	it := m.Visible[m.Selected]
	if it.Dir || it.Path == "" {
		return "", 0, false
	}
	line := it.Line
	if line == 0 {
		if o := m.openPicker(); o != nil && o.Quick {
			if _, qLine, _ := splitOpenLocation(strings.TrimSpace(m.Input)); qLine > 0 {
				line = qLine
			}
		}
	}
	return it.Path, line, true
}

func splitPreviewLines(source string) ([]string, []int) {
	lines := strings.Split(source, "\n")
	starts := make([]int, len(lines))
	off := 0
	for i, line := range lines {
		starts[i] = off
		off += len(line) + 1
	}
	return lines, starts
}

func trimUTF8Boundary(raw []byte) []byte {
	for n := 0; n < utf8.UTFMax && len(raw) > 0 && !utf8.Valid(raw); n++ {
		raw = raw[:len(raw)-1]
	}
	return raw
}

func loadPickerPreviewFile(ctx context.Context, ws workspace.Backend, path string, base tcell.Style, syntaxName string, themeSeq int, font config.FontDisplayStyle) *pickerPreviewData {
	data := &pickerPreviewData{Path: path, ThemeSeq: themeSeq, ThemeSyntax: syntaxName}
	preview, err := ws.ReadPreview(ctx, path, pickerPreviewMaxBytes)
	if err != nil {
		data.Err = err.Error()
		return data
	}
	data.ModTime = time.Unix(0, preview.ModTimeUnixNano)
	data.Size = preview.Size
	raw := preview.Data
	if preview.Truncated {
		raw = trimUTF8Boundary(raw)
		data.Truncated = true
	}
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	if bytes.IndexByte(raw[:min(len(raw), 8192)], 0) >= 0 || !utf8.Valid(raw) {
		data.Err = "Binary or non-UTF-8 file"
		return data
	}
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	source = strings.ReplaceAll(source, "\r", "\n")
	data.Lines, data.LineStarts = splitPreviewLines(source)
	data.Spans = syntaxSpansWithFont(path, source, base, syntaxName, font)
	return data
}

func (a *App) openDocByPath(path string) *editor.Document {
	for _, d := range a.docs {
		if d.Path == path {
			return d
		}
	}
	return nil
}

func (a *App) syncPickerPreview(m *modal) {
	p := m.pickerPreview()
	if p == nil || !p.Enabled {
		return
	}
	w, _ := a.screen.Size()
	if w < pickerPreviewMinWidth {
		return
	}
	path, line, ok := pickerPreviewTarget(m)
	if !ok {
		p.TargetPath = ""
		p.TargetLine = 0
		p.Loading = false
		p.Data = nil
		return
	}
	if path != p.TargetPath || line != p.TargetLine {
		p.HasManual = false
		p.ManualTop = 0
	}
	p.TargetPath = path
	p.TargetLine = line

	// Prefer live open document buffers so unsaved edits appear immediately.
	if doc := a.openDocByPath(path); doc != nil {
		if p.Data != nil && p.Data.FromDoc && p.Data.Path == path && p.Data.DocVersion == doc.Buffer.Version && p.Data.ThemeSeq == a.themeSeq && p.Data.ThemeSyntax == a.themeSyntax {
			p.Loading = false
			return
		}
		truncated := doc.Buffer.Len() > pickerPreviewMaxBytes
		source := doc.Buffer.Slice(0, min(doc.Buffer.Len(), pickerPreviewMaxBytes))
		if truncated {
			source = string(trimUTF8Boundary([]byte(source)))
		}
		lines, starts := splitPreviewLines(source)
		data := &pickerPreviewData{
			Path:        path,
			DocVersion:  doc.Buffer.Version,
			FromDoc:     true,
			ThemeSeq:    a.themeSeq,
			ThemeSyntax: a.themeSyntax,
			Lines:       lines,
			LineStarts:  starts,
			Truncated:   truncated,
		}
		// The editor highlights only its viewport ranges; reuse them only when
		// they cover the whole document, not just a truncated preview prefix.
		if hl := a.highlight[doc]; hl.Version == doc.Buffer.Version && len(hl.Spans) > 0 && byteRangesContainAll(hl.Ranges, []syntax.ByteRange{{Start: 0, End: doc.Buffer.Len()}}) && (!a.usesTerminalPalette() || a.themeSyntax == "terminal-dark" || a.themeSyntax == "terminal-light") {
			// Verify spans match current theme background before reusing.
			if hl.Spans[0].Style.GetBackground() == a.base.GetBackground() && (!a.usesTerminalPalette() || !hl.Spans[0].Style.GetForeground().IsRGB()) {
				data.Spans = hl.Spans
				p.Data = data
				p.Loading = false
				return
			}
		}
		p.Data = data
		if p.Loading && p.LoadingPath == path && p.LoadingTheme == a.themeSeq && p.LoadingSyntx == a.themeSyntax && p.LoadingBuf == doc.Buffer && p.LoadingDocVer == doc.Buffer.Version {
			return
		}
		p.Seq++
		seq := p.Seq
		p.Loading = true
		p.LoadingPath = path
		p.LoadingTheme = a.themeSeq
		p.LoadingSyntx = a.themeSyntax
		p.LoadingBuf = doc.Buffer
		p.LoadingDocVer = doc.Buffer.Version
		base, syntaxName, themeSeq, docVer, font := a.base, a.themeSyntax, a.themeSeq, doc.Buffer.Version, a.fontDisplay()
		go func() {
			spans := syntaxSpansWithFont(path, source, base, syntaxName, font)
			a.post(func() {
				if a.modal != m || m.pickerPreview() != p || p.Seq != seq || a.themeSeq != themeSeq || a.themeSyntax != syntaxName {
					return
				}
				if p.Data != nil && p.Data.FromDoc && p.Data.Path == path && p.Data.DocVersion == docVer {
					p.Data.Spans = spans
				}
				p.Loading = false
			})
		}()
		return
	}

	if a.pickerCache == nil {
		a.pickerCache = &pickerPreviewCache{}
	}
	if cached := a.pickerCache.get(path, a.themeSeq, a.themeSyntax); cached != nil {
		p.Data = cached
		p.Loading = false
		return
	}
	if p.Loading && p.LoadingPath == path && p.LoadingTheme == a.themeSeq && p.LoadingSyntx == a.themeSyntax && p.LoadingBuf == nil {
		return
	}
	p.Seq++
	seq := p.Seq
	p.Loading = true
	p.LoadingPath = path
	p.LoadingTheme = a.themeSeq
	p.LoadingSyntx = a.themeSyntax
	p.LoadingBuf = nil
	p.LoadingDocVer = 0
	if p.Data != nil && (p.Data.Path != path || p.Data.ThemeSeq != a.themeSeq || p.Data.ThemeSyntax != a.themeSyntax) {
		p.Data = nil
	}
	base, syntaxName, themeSeq, font := a.base, a.themeSyntax, a.themeSeq, a.fontDisplay()
	ws := a.workspace()
	go func() {
		loaded := loadPickerPreviewFile(a.ctx, ws, path, base, syntaxName, themeSeq, font)
		a.post(func() {
			if a.pickerCache == nil {
				a.pickerCache = &pickerPreviewCache{}
			}
			if a.themeSeq == themeSeq && a.themeSyntax == syntaxName {
				a.pickerCache.put(loaded)
			}
			if a.modal != m || m.pickerPreview() != p || p.Seq != seq || p.TargetPath != path || a.themeSeq != themeSeq || a.themeSyntax != syntaxName {
				return
			}
			p.Data = loaded
			p.Loading = false
		})
	}()
}

func (a *App) scrollPickerPreview(m *modal, delta int) bool {
	p := m.pickerPreview()
	if p == nil || p.Data == nil || p.Rect.H <= 1 {
		return false
	}
	bodyH := max(1, p.Rect.H-1)
	maxTop := max(0, len(p.Data.Lines)-bodyH)
	if !p.HasManual {
		p.ManualTop = pickerPreviewTop(p.Data.Lines, p.TargetLine, bodyH)
		p.HasManual = true
	}
	p.ManualTop = max(0, min(maxTop, p.ManualTop+delta))
	return true
}

func pickerPreviewTop(lines []string, targetLine, bodyH int) int {
	if len(lines) == 0 || bodyH <= 0 {
		return 0
	}
	if targetLine <= 0 {
		return 0
	}
	row := max(0, min(targetLine-1, len(lines)-1))
	top := max(0, row-bodyH/3)
	return max(0, min(top, max(0, len(lines)-bodyH)))
}

func (a *App) drawPickerPreview(m *modal, r rect) {
	p := m.pickerPreview()
	if p == nil || r.W <= 0 || r.H <= 0 {
		return
	}
	a.fill(r, a.base)

	header := "Preview"
	if p.TargetPath != "" {
		header = a.directoryLabel(p.TargetPath)
		if p.TargetLine > 0 {
			header += ":" + strings.TrimSpace(lineNumber(p.TargetLine, 0))
		}
		if p.Data != nil && p.Data.Truncated {
			header += " (256 KiB)"
		}
	}
	font := a.fontDisplay()
	a.fill(rect{r.X, r.Y, r.W, 1}, a.chrome)
	a.put(r.X+1, r.Y, max(0, r.W-2), tailLabel(header, max(0, r.W-2)), styleChromeHeading(a.chrome.Foreground(a.colors.muted), font))

	bodyY := r.Y + 1
	bodyH := r.H - 1
	if bodyH <= 0 {
		return
	}
	if p.TargetPath == "" {
		a.put(r.X+1, bodyY, max(0, r.W-2), "Select a file to preview", a.muted)
		return
	}
	data := p.Data
	if data == nil || data.Path != p.TargetPath || data.ThemeSeq != a.themeSeq || data.ThemeSyntax != a.themeSyntax {
		msg := "Loading preview…"
		if !p.Loading {
			msg = "Preview unavailable"
		}
		a.put(r.X+1, bodyY, max(0, r.W-2), fitLabel(msg, max(0, r.W-2)), a.muted)
		return
	}
	if data.Err != "" {
		a.put(r.X+1, bodyY, max(0, r.W-2), fitLabel(data.Err, max(0, r.W-2)), a.muted)
		return
	}
	if len(data.Lines) == 0 {
		a.put(r.X+1, bodyY, max(0, r.W-2), "(empty file)", a.muted)
		return
	}

	top := pickerPreviewTop(data.Lines, p.TargetLine, bodyH)
	if p.HasManual {
		top = max(0, min(p.ManualTop, max(0, len(data.Lines)-bodyH)))
	}
	maxLineNum := min(len(data.Lines), top+bodyH)
	gutter := max(4, len(strings.TrimSpace(lineNumber(maxLineNum, 0)))+2)
	textX := r.X + gutter
	textW := r.W - gutter
	if textW <= 0 {
		return
	}
	spans := data.Spans
	targetRow := p.TargetLine - 1

	for dy := 0; dy < bodyH; dy++ {
		row := top + dy
		y := bodyY + dy
		if row >= len(data.Lines) {
			break
		}
		isTarget := p.TargetLine > 0 && row == targetRow
		lineStyle := a.base
		numStyle := styleLineNumber(a.muted, false, font)
		if isTarget {
			if a.usesTerminalPalette() {
				if font.AllowBold {
					lineStyle = a.base.Bold(true)
				}
				numStyle = styleLineNumber(a.accent, true, font)
				if font.AllowBold && !font.CurrentLineNumBold {
					numStyle = numStyle.Bold(true)
				}
			} else {
				lineStyle = a.base.Background(a.colors.line)
				a.fill(rect{r.X, y, r.W, 1}, lineStyle)
				numStyle = styleLineNumber(a.accent.Background(a.colors.line), true, font)
				if font.AllowBold && !font.CurrentLineNumBold {
					numStyle = numStyle.Bold(true)
				}
			}
		}
		a.put(r.X, y, gutter-1, lineNumber(row+1, gutter-2), numStyle)
		if isTarget {
			a.put(r.X+gutter-1, y, 1, "▸", numStyle)
		}

		line := data.Lines[row]
		lineStart := data.LineStarts[row]
		spanIdx := sort.Search(len(spans), func(i int) bool { return spans[i].End > lineStart })
		col := 0
		g := uniseg.NewGraphemes(line)
		for g.Next() {
			lo, _ := g.Positions()
			off := lineStart + lo
			str := g.Str()
			gw := max(1, g.Width())
			tab := str == "\t"
			if tab {
				gw = a.cfg.TabSize - col%a.cfg.TabSize
			}
			if col >= textW {
				break
			}
			st := lineStyle
			for spanIdx < len(spans) && spans[spanIdx].End <= off {
				spanIdx++
			}
			if spanIdx < len(spans) && spans[spanIdx].Start <= off {
				st = spans[spanIdx].Style
				if isTarget && !a.usesTerminalPalette() {
					st = st.Background(a.colors.line)
				}
			}
			if tab {
				for dx := 0; dx < gw && col+dx < textW; dx++ {
					a.put(textX+col+dx, y, 1, " ", st)
				}
			} else if col+gw <= textW {
				a.put(textX+col, y, gw, str, st)
			}
			col += gw
		}
	}
}
