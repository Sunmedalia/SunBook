package ui

import (
	"math"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

const (
	previewSyncNone     = ""
	previewSyncViewport = "viewport"
	previewSyncCursor   = "cursor"
	previewSyncRestore  = "restore"
)

// A preview belongs to the original document, independently of editor groups
// and Git comparisons. The source always uses its real editor.View.
type pluginSplitPreview struct {
	Outcome                    *pluginOutcome
	StaticBuffer               *text.Buffer
	Reading                    bool
	Top                        int
	Left                       int
	Rect                       rect
	HostRect                   rect
	SourceRect                 rect
	RenderWidth, RenderVersion int
	RenderThemeSeq             int
	RenderBuffer               *text.Buffer
	RenderSeq                  uint64
	RenderedBuffer             *text.Buffer
	RenderedVersion            int
	Rendered                   []markdownLine
	RenderedRoles              []markdownRole
	Anchors                    []markdownAnchor
	Rendering                  bool
	Due                        time.Time
	ApplyWhenReady             bool
	SyncPending                string
	RestoreSourcePos           float64
	RestoreAtBottom            bool
	RestoreSyncEditor          bool
	LastCursorRow              int
	LastCursorSubRow           int
}

func pluginEditedText(source string, edits []text.Edit) string {
	var b strings.Builder
	start := 0
	for _, edit := range edits {
		b.WriteString(source[start:edit.Start])
		b.WriteString(edit.Text)
		start = edit.End
	}
	b.WriteString(source[start:])
	return b.String()
}

func (a *App) openPluginSplit(out *pluginOutcome) {
	p := a.markdownPreview
	if p == nil || p.Outcome.doc != out.doc {
		p = &pluginSplitPreview{Reading: true, RenderWidth: -1, RenderThemeSeq: -1, LastCursorRow: -1, LastCursorSubRow: -1}
		a.markdownPreview = p
	}
	p.Outcome = out
	p.StaticBuffer = nil
	if out.result.Preview.Mode == "static" {
		p.StaticBuffer = text.New(out.result.Preview.Text)
		p.RenderWidth = -1
		p.RenderedBuffer = nil
		p.RenderedVersion = 0
		p.Top, p.Left = 0, 0
		p.SyncPending = previewSyncNone
		p.RestoreAtBottom = false
		p.RestoreSyncEditor = false
	} else if a.markdownPreviewSyncScrollEnabled() {
		if v := a.view(); v != nil && v.Doc == out.doc && v.Doc.Buffer != nil {
			p.LastCursorRow, p.LastCursorSubRow = a.editorCursorDisplayPos(v)
		}
		if p.Reading {
			p.SyncPending = previewSyncViewport
			if p.anchorsFresh(out.doc.Buffer) {
				a.syncMarkdownPreviewFromEditor(p, false)
			}
		} else {
			a.syncMarkdownPreviewFromEditor(p, false)
		}
	}
	a.clearPreviewCopySelection()
	a.keepDocument(out.doc)
	a.focus = "editor"
	a.completion, a.completionDue = nil, zeroTime
	if p.StaticBuffer != nil {
		a.schedulePluginSplitPoll(p, out)
		if out.docIndependent {
			if out.result.Message != "" {
				a.notify(out.result.Message)
			} else {
				a.notify("Read-only plugin panel · click Refresh (a) to update · source remains editable")
			}
			return
		}
		a.notify("Read-only explanation · AI results update automatically · source remains editable")
		return
	}
	a.notify("Live Markdown preview · edit on the left · Format applies one undo step")
}

// Queries retain the original invocation, including selections and settings.
// Editing or switching files must never submit another snapshot as a new AI job.
func (a *App) schedulePluginSplitPoll(p *pluginSplitPreview, out *pluginOutcome) {
	if !out.result.Pending || out.invocation == nil || out.polling || a.markdownPreview != p || p.Outcome != out {
		return
	}
	out.polling = true
	time.AfterFunc(250*time.Millisecond, func() {
		a.post(func() {
			if a.markdownPreview != p || p.Outcome != out {
				out.polling = false
				return
			}
			var manifest plugin.Manifest
			for _, s := range a.pluginStatuses {
				if s.Entry.Manifest.ID == out.id {
					manifest = s.Entry.Manifest
					break
				}
			}
			liveMetrics := manifest.Allows(plugin.SystemMetrics) && out.docIndependent
			if out.workspaceGen != a.workspaceGen {
				if !liveMetrics {
					out.polling = false
					a.failPluginSplitPoll(p, out, "Workspace connection changed during refresh. Click Refresh to retry.")
					return
				}
				out.workspaceGen = a.workspaceGen
			}
			if time.Now().After(out.pollDeadline) {
				out.polling = false
				if out.docIndependent {
					a.failPluginSplitPoll(p, out, "Live refresh reached the 130-second limit. Click Refresh to resume.")
				} else {
					a.failPluginSplitPoll(p, out, "AI request exceeded 130 seconds. Restart the plugin or adjust the timeout, then retry.")
				}
				return
			}
			invocation := *out.invocation
			ws := a.workspace()
			wsGen := a.workspaceGen
			wsCtx := a.workspaceContextForPlugin()
			go func() {
				if manifest.Allows(plugin.SystemMetrics) {
					hm, hmErr := a.fetchHostMetricsForPluginWithOptions(a.ctx, ws, wsGen, manifest, invocation.Settings, false, true)
					invocation.Workspace = wsCtx
					invocation.HostMetrics = hm
					invocation.HostMetricsError = hmErr
				}
				result, err := a.plugins.Invoke(a.ctx, out.id, invocation)
				a.post(func() {
					out.polling = false
					if a.markdownPreview != p || p.Outcome != out {
						return
					}
					if a.workspaceGen != wsGen {
						if liveMetrics {
							out.workspaceGen = a.workspaceGen
							a.schedulePluginSplitPoll(p, out)
							return
						}
						a.failPluginSplitPoll(p, out, "Workspace connection changed during refresh. Click Refresh to retry.")
						return
					}
					if err != nil {
						a.failPluginSplitPoll(p, out, err.Error())
						return
					}
					if result.Preview == nil || result.Preview.Mode != "static" || len(result.Edits) > 0 {
						a.failPluginSplitPoll(p, out, "Preview update must be a read-only static Markdown preview.")
						return
					}
					if result.StatusBar != nil {
						a.applyPluginStatusBarResult(out.id, out.command, out.settingsGen, result.StatusBar)
					}
					out.result = result
					if p.StaticBuffer.String() != result.Preview.Text {
						p.StaticBuffer = text.New(result.Preview.Text)
						p.RenderWidth = -1
						p.Due = zeroTime
						a.clearPreviewCopySelection()
					}
					if !result.Pending {
						out.invocation = nil
					}
					a.schedulePluginSplitPoll(p, out)
				})
			}()
		})
	})
}

func (a *App) failPluginSplitPoll(p *pluginSplitPreview, out *pluginOutcome, message string) {
	out.result.Pending = false
	heading := "# AI 解释失败\n\n"
	footer := "\n\n修正配置后点击 Refresh 重试。"
	if out.docIndependent {
		title := out.result.Title
		if title == "" {
			title = out.name
		}
		if title == "" {
			title = "Plugin Preview"
		}
		heading = "# " + title + " — Refresh Failed\n\n"
		footer = "\n\nClick Refresh (a) to retry."
	}
	out.result.Preview = &plugin.Preview{Kind: "markdown", Mode: "static", Text: heading + message + footer}
	out.invocation = nil
	p.StaticBuffer = text.New(out.result.Preview.Text)
	p.RenderWidth = -1
	p.Due = zeroTime
	a.clearPreviewCopySelection()
}

func (a *App) pluginPreview() *pluginSplitPreview {
	p := a.markdownPreview
	if p != nil && !a.comparing() && p.Outcome.doc == a.view().Doc {
		return p
	}
	return nil
}

func (a *App) closePluginSplit() {
	a.clearPreviewCopySelection()
	a.markdownPreview = nil
	if a.focus == "markdown" {
		a.focus = "editor"
	}
}

func (a *App) applyPluginSplit() {
	p := a.pluginPreview()
	if p == nil || p.ApplyWhenReady {
		return
	}
	out := p.Outcome
	if p.StaticBuffer != nil {
		if out.result.Pending {
			a.schedulePluginSplitPoll(p, out)
			if out.docIndependent {
				a.notify("Live refresh is already running")
			} else {
				a.notify("AI explanation is running; result will appear automatically")
			}
			return
		}
		if out.id != "" && out.command != "" {
			p.ApplyWhenReady = true
			a.invokePluginCommand(out.id, out.command, p)
		}
		return
	}
	if a.requireDocumentWritable(out.doc) {
		return
	}
	if out.doc.Buffer != out.buffer || out.doc.Buffer.Version != out.version {
		// Formatting is explicit; obtain a fresh proposal after edits. The renderer
		// does not invoke plugin processes for every keystroke.
		if out.id != "" && out.command != "" {
			p.ApplyWhenReady = true
			a.invokePluginCommand(out.id, out.command, p)
		} else {
			a.notify("Document changed; run the formatting command again")
		}
		return
	}
	if len(out.edits) == 0 {
		if out.result.Message != "" {
			a.notify(out.result.Message)
		} else {
			a.notify("Markdown is already formatted")
		}
		return
	}
	if a.apply(out.edits) {
		a.notify("Markdown formatted · Ctrl+Z Undo · Ctrl+S Save")
	}
}

func (a *App) togglePluginSplitMode() {
	if p := a.pluginPreview(); p != nil {
		a.clearPreviewCopySelection()
		p.Reading = !p.Reading
		p.Top, p.Left = 0, 0
		p.SyncPending = previewSyncNone
		p.RestoreAtBottom = false
		p.RestoreSyncEditor = false
		if p.StaticBuffer == nil && a.markdownPreviewSyncScrollEnabled() {
			if p.Reading {
				p.SyncPending = previewSyncViewport
				a.syncMarkdownPreviewFromEditor(p, false)
			} else {
				a.syncMarkdownPreviewFromEditor(p, false)
			}
		}
	}
}

func (a *App) markdownPreviewSyncScrollEnabled() bool {
	return a.cfg.MarkdownPreviewSyncScrollEnabled()
}

func (a *App) toggleMarkdownPreviewSyncScroll() {
	next := !a.markdownPreviewSyncScrollEnabled()
	a.cfg.MarkdownPreviewSyncScroll = config.BoolPtr(next)
	a.invalidate()
	state := "on"
	if !next {
		state = "off"
		if p := a.pluginPreview(); p != nil {
			p.RestoreSyncEditor = false
			if p.SyncPending != previewSyncRestore {
				p.SyncPending = previewSyncNone
			}
		}
	} else if p := a.pluginPreview(); p != nil && p.StaticBuffer == nil {
		a.syncMarkdownPreviewFromEditor(p, false)
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveMarkdownPreviewSyncScroll(a.cfg.FilePath, next); err != nil {
			a.notify("Markdown preview sync scroll " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Markdown preview sync scroll: " + state)
}

func (a *App) editorLineWrapSegments(v *editor.View, row int) []editor.WrapSegment {
	if a.cfg.WordWrap != "on" || v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return nil
	}
	b := v.Doc.Buffer
	if row < 0 || row >= b.LineCount() {
		return nil
	}
	cfg := a.displayConfigForPane(a.activeEditorPane(), v)
	if !cfg.Wrap || cfg.WrapWidth <= 0 {
		return nil
	}
	return editor.WrapLineWithInlays(b.Line(row), cfg.InlaysAt(row), cfg.WrapWidth, a.docTabSize(v.Doc))
}

func (a *App) editorLineSubRowCount(v *editor.View, row int) int {
	return max(1, len(a.editorLineWrapSegments(v, row)))
}

func (a *App) editorCursorDisplayPos(v *editor.View) (int, int) {
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return 0, 0
	}
	row, col := v.Doc.Buffer.Position(v.Head())
	segs := a.editorLineWrapSegments(v, row)
	if len(segs) <= 1 {
		return row, 0
	}
	for i, seg := range segs {
		isLast := i == len(segs)-1
		if col >= seg.StartByte && (col < seg.EndByte || (isLast && col <= seg.EndByte)) {
			return row, i
		}
	}
	return row, len(segs) - 1
}

func (a *App) editorCursorSourcePos(v *editor.View) (int, int, float64) {
	row, sub := a.editorCursorDisplayPos(v)
	subCount := a.editorLineSubRowCount(v, row)
	return row, sub, float64(row) + float64(sub)/float64(subCount)
}

func (p *pluginSplitPreview) anchorsFresh(b *text.Buffer) bool {
	return p != nil && b != nil && !p.Rendering &&
		p.RenderedBuffer == b && p.RenderedVersion == b.Version &&
		len(p.Rendered) > 0 && len(p.Anchors) > 0
}

func (a *App) syncMarkdownPreviewFromEditor(p *pluginSplitPreview, followCursor bool) {
	if p == nil || p.StaticBuffer != nil || !a.markdownPreviewSyncScrollEnabled() {
		return
	}
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil || p.Outcome == nil || p.Outcome.doc != v.Doc {
		return
	}
	b := v.Doc.Buffer
	lineCount := b.LineCount()
	viewH := max(1, p.Rect.H)
	if !p.Reading {
		maxTop := max(0, lineCount-viewH)
		p.Top = max(0, min(v.Top, maxTop))
		if a.cfg.WordWrap != "on" {
			p.Left = max(0, v.Left)
		} else {
			p.Left = 0
		}
		p.SyncPending = previewSyncNone
		return
	}
	if !p.anchorsFresh(b) {
		if followCursor {
			p.SyncPending = previewSyncCursor
		} else {
			p.SyncPending = previewSyncViewport
		}
		return
	}
	maxTop := max(0, len(p.Rendered)-viewH)
	subCount := a.editorLineSubRowCount(v, v.Top)
	topSub := max(0, min(v.TopSubRow, subCount-1))
	var target int
	if v.Top <= 0 && topSub == 0 {
		target = 0
	} else if lineCount > 0 && v.Top >= lineCount-1 && topSub >= subCount-1 {
		target = maxTop
	} else {
		srcPos := float64(v.Top) + float64(topSub)/float64(subCount)
		target = mapSourcePosToRender(p.Anchors, srcPos)
	}
	if followCursor {
		cursorRow, cursorSub, cursorPos := a.editorCursorSourcePos(v)
		p.LastCursorRow, p.LastCursorSubRow = cursorRow, cursorSub
		cursorRender := mapSourcePosToRender(p.Anchors, cursorPos)
		if cursorRender < target {
			target = cursorRender
		} else if cursorRender >= target+viewH {
			target = cursorRender - viewH + 1
		}
	}
	p.Top = max(0, min(target, maxTop))
	p.SyncPending = previewSyncNone
}

func (a *App) syncMarkdownPreviewCursor(p *pluginSplitPreview) {
	if p == nil || p.StaticBuffer != nil || !a.markdownPreviewSyncScrollEnabled() {
		return
	}
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil || p.Outcome == nil || p.Outcome.doc != v.Doc {
		return
	}
	b := v.Doc.Buffer
	cursorRow, cursorSub, cursorPos := a.editorCursorSourcePos(v)
	if cursorRow == p.LastCursorRow && cursorSub == p.LastCursorSubRow {
		return
	}
	p.LastCursorRow, p.LastCursorSubRow = cursorRow, cursorSub
	viewH := max(1, p.Rect.H)
	if !p.Reading {
		maxTop := max(0, b.LineCount()-viewH)
		if cursorRow < p.Top {
			p.Top = max(0, min(cursorRow, maxTop))
		} else if cursorRow >= p.Top+viewH {
			p.Top = max(0, min(cursorRow-viewH+1, maxTop))
		}
		return
	}
	if !p.anchorsFresh(b) {
		p.SyncPending = previewSyncCursor
		return
	}
	maxTop := max(0, len(p.Rendered)-viewH)
	cursorRender := mapSourcePosToRender(p.Anchors, cursorPos)
	if cursorRender < p.Top {
		p.Top = max(0, min(cursorRender, maxTop))
	} else if cursorRender >= p.Top+viewH {
		p.Top = max(0, min(cursorRender-viewH+1, maxTop))
	}
}

func (a *App) onPluginPreviewScrolled(p *pluginSplitPreview) {
	if p == nil {
		return
	}
	b := p.contentBuffer()
	if p.Reading && p.Rendering && b != nil && p.RenderedBuffer == b && p.RenderedVersion == b.Version && len(p.Rendered) > 0 && len(p.Anchors) > 0 {
		// Re-layout (e.g., width resize) is in-flight for the same buffer snapshot.
		// Record the scrolled target in logical source coordinates via the still-valid
		// previous anchors so the finished layout restores this view and syncs the editor.
		oldMaxTop := max(0, len(p.Rendered)-max(1, p.Rect.H))
		p.RestoreAtBottom = oldMaxTop > 0 && p.Top >= oldMaxTop
		if p.Top <= 0 {
			p.RestoreSourcePos = 0
		} else {
			p.RestoreSourcePos = mapRenderLineToSourcePos(p.Anchors, p.Top)
		}
		p.RestoreSyncEditor = p.StaticBuffer == nil && a.markdownPreviewSyncScrollEnabled()
		p.SyncPending = previewSyncRestore
		return
	}
	p.SyncPending = previewSyncNone
	p.RestoreAtBottom = false
	p.RestoreSyncEditor = false
	a.syncEditorFromMarkdownPreview(p)
}

func (a *App) syncEditorFromMarkdownPreview(p *pluginSplitPreview) {
	if p == nil || p.StaticBuffer != nil || !a.markdownPreviewSyncScrollEnabled() {
		return
	}
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil || p.Outcome == nil || p.Outcome.doc != v.Doc {
		return
	}
	b := v.Doc.Buffer
	lineCount := b.LineCount()
	if lineCount <= 0 {
		return
	}
	p.SyncPending = previewSyncNone
	if !p.Reading {
		v.Folds.Sync(b)
		target := max(0, min(p.Top, lineCount-1))
		v.Top = v.Folds.NextVisibleLine(target, lineCount)
		v.TopSubRow = 0
		if a.cfg.WordWrap != "on" {
			v.Left = max(0, p.Left)
		}
		return
	}
	// Pause reverse sync while a re-render is pending or in-flight so stale
	// anchors from an older buffer snapshot never jump the updated editor view.
	if !p.anchorsFresh(b) {
		return
	}
	viewH := max(1, p.Rect.H)
	maxRenderTop := max(0, len(p.Rendered)-viewH)
	var srcPos float64
	atBottom := maxRenderTop > 0 && p.Top >= maxRenderTop
	if p.Top <= 0 {
		srcPos = 0
	} else {
		srcPos = mapRenderLineToSourcePos(p.Anchors, p.Top)
		if atBottom {
			srcH := max(1, p.SourceRect.H)
			bottomTop := max(0, lineCount-srcH)
			if srcPos < float64(bottomTop) {
				srcPos = float64(bottomTop)
			}
		}
	}
	v.Folds.Sync(b)
	if srcPos <= 0 {
		v.Top = v.Folds.NextVisibleLine(0, lineCount)
		v.TopSubRow = 0
		return
	}
	if srcPos >= float64(lineCount) {
		lastLine := v.Folds.PrevVisibleLine(lineCount - 1)
		v.Top = lastLine
		v.TopSubRow = max(0, a.editorLineSubRowCount(v, lastLine)-1)
		return
	}
	rawLine := max(0, min(int(math.Floor(srcPos)), lineCount-1))
	frac := srcPos - float64(rawLine)
	targetLine := v.Folds.NextVisibleLine(rawLine, lineCount)
	v.Top = targetLine
	if a.cfg.WordWrap == "on" && targetLine == rawLine {
		subCount := a.editorLineSubRowCount(v, targetLine)
		subRow := int(math.Round(frac * float64(subCount)))
		if atBottom && targetLine == lineCount-1 {
			srcH := max(1, p.SourceRect.H)
			if bottomSub := subCount - srcH; bottomSub > subRow {
				subRow = bottomSub
			}
		}
		v.TopSubRow = max(0, min(subRow, subCount-1))
	} else {
		v.TopSubRow = 0
	}
}

func (a *App) copyPluginSplit() {
	p := a.pluginPreview()
	if p == nil {
		return
	}
	if a.copyMode && a.validateCopySurfaceSelection() && a.copySel.Kind == copyBoxPreview && a.copySel.Preview == p {
		if a.copySurfaceSelectionNow() {
			return
		}
	}
	a.writeClipboard(p.contentBuffer().String(), false)
}

func (a *App) pluginPreviewManifest() (plugin.Manifest, bool) {
	p := a.pluginPreview()
	if p == nil || p.Outcome == nil || p.Outcome.id == "" {
		return plugin.Manifest{}, false
	}
	for _, s := range a.pluginStatuses {
		if s.Entry.Manifest.ID == p.Outcome.id && s.Entry.Error == "" {
			return s.Entry.Manifest, true
		}
	}
	return plugin.Manifest{}, false
}

func (a *App) pluginPreviewHasSettings() bool {
	m, ok := a.pluginPreviewManifest()
	return ok && len(m.Settings) > 0
}

func (a *App) configurePluginSplit() {
	m, ok := a.pluginPreviewManifest()
	if !ok || len(m.Settings) == 0 {
		a.notify("This preview plugin declares no configurable settings")
		return
	}
	a.configurePlugin(m)
}

func (p *pluginSplitPreview) contentBuffer() *text.Buffer {
	if p.StaticBuffer != nil {
		return p.StaticBuffer
	}
	return p.Outcome.doc.Buffer
}

func (a *App) prepareMarkdownLayout(p *pluginSplitPreview, width int) {
	b := p.contentBuffer()
	if p.Rendering || (p.RenderWidth == width && p.RenderBuffer == b && p.RenderVersion == b.Version && p.RenderThemeSeq == a.themeSeq) {
		return
	}
	if !p.Due.IsZero() && time.Now().Before(p.Due) {
		return
	}
	p.Due = zeroTime
	if p.RenderWidth >= 0 && p.RenderWidth != width && p.SyncPending == previewSyncNone {
		if p.StaticBuffer == nil && a.markdownPreviewSyncScrollEnabled() && a.focus == "editor" {
			p.SyncPending = previewSyncViewport
		} else if p.Top > 0 && p.anchorsFresh(b) {
			p.RestoreSourcePos = mapRenderLineToSourcePos(p.Anchors, p.Top)
			p.RestoreAtBottom = false
			p.RestoreSyncEditor = false
			p.SyncPending = previewSyncRestore
		}
	}
	p.RenderWidth, p.RenderBuffer, p.RenderVersion, p.RenderThemeSeq = width, b, b.Version, a.themeSeq
	if b.Len() > 1<<20 {
		p.Rendered = []markdownLine{{{Text: "Preview limit: 1 MiB", Role: mdMuted}}}
		p.RenderSeq++
		if a.copySel.Kind == copyBoxPreview && a.copySel.Reading {
			a.clearPreviewCopySelection()
		}
		p.RenderedRoles = []markdownRole{0}
		p.Anchors = nil
		p.RenderedBuffer = nil
		p.RenderedVersion = 0
		return
	}
	version, source, themeSeq := b.Version, b.String(), a.themeSeq
	opts := markdownRenderOptions{
		Base:            a.base,
		Colors:          a.colors,
		Accent:          a.accent.GetForeground(),
		Syntax:          a.themeSyntax,
		Font:            a.fontDisplay(),
		TerminalPalette: a.usesTerminalPalette(),
		HighlightCode:   true,
	}
	p.Rendering = true
	go func() {
		doc := renderMarkdownDocument(source, width, opts)
		a.post(func() {
			if a.markdownPreview != p {
				return
			}
			p.Rendering = false
			if p.contentBuffer() == b && b.Version == version && a.themeSeq == themeSeq {
				p.Rendered = doc.Lines
				p.RenderSeq++
				if a.copySel.Kind == copyBoxPreview && a.copySel.Reading {
					a.clearPreviewCopySelection()
				}
				p.RenderedRoles = doc.LineRoles
				p.Anchors = doc.Anchors
				p.RenderedBuffer = b
				p.RenderedVersion = version
				if p.SyncPending == previewSyncRestore {
					viewH := max(1, p.Rect.H)
					maxTop := max(0, len(p.Rendered)-viewH)
					if p.RestoreAtBottom {
						p.Top = maxTop
					} else {
						target := mapSourcePosToRender(p.Anchors, p.RestoreSourcePos)
						p.Top = max(0, min(target, maxTop))
					}
					shouldSyncEditor := p.RestoreSyncEditor
					p.SyncPending = previewSyncNone
					p.RestoreAtBottom = false
					p.RestoreSyncEditor = false
					if shouldSyncEditor && p.StaticBuffer == nil && a.markdownPreviewSyncScrollEnabled() {
						a.syncEditorFromMarkdownPreview(p)
					}
				} else if p.StaticBuffer == nil && a.markdownPreviewSyncScrollEnabled() {
					switch p.SyncPending {
					case previewSyncViewport:
						a.syncMarkdownPreviewFromEditor(p, false)
					case previewSyncCursor:
						a.syncMarkdownPreviewFromEditor(p, true)
					}
				}
				a.invalidate()
			} else {
				p.RenderWidth = -1
			}
		})
	}()
}

func (a *App) drawPluginSplit() {
	a.drawPluginSplitForPane(a.activeEditorPane())
}

func (a *App) drawPluginSplitForPane(ed *pane) {
	p := a.pluginPreview()
	if p == nil {
		return
	}
	r := p.Rect
	headerY := max(0, r.Y-2)
	btnY := max(0, r.Y-1)
	if ed != nil {
		a.drawEditorPane(ed)
	} else {
		a.drawEditor(a.active)
	}
	source := p.SourceRect
	if source.W == 0 {
		source = a.rects[a.active]
	}
	if a.focus == "editor" && source.W > 0 {
		a.put(source.X, headerY, 1, "▎", a.accent.Background(a.base.GetBackground()).Bold(true))
	}
	a.put(source.X+1, headerY, source.W-2, a.view().Doc.Name(), a.muted)
	for y := headerY; y < r.Y+r.H; y++ {
		a.put(r.X-1, y, 1, "│", a.base.Foreground(a.colors.border))
	}
	a.fill(rect{r.X, headerY, r.W, 2}, a.chrome)
	if a.focus == "markdown" && r.W > 0 {
		a.put(r.X, headerY, 1, "▎", a.accent.Background(a.chrome.GetBackground()).Bold(true))
	}
	label := "Markdown source"
	badge, badgeColor := "SOURCE", a.colors.muted
	if p.Reading {
		label = "Live preview"
		badge, badgeColor = "LIVE", a.colors.success
	}
	if p.StaticBuffer == nil && a.markdownPreviewSyncScrollEnabled() {
		syncBadge := badge + " · SYNC"
		if r.W >= text.Width(label, 4)+text.Width(" "+syncBadge+" ", 4)+4 {
			badge = syncBadge
		}
	}
	if p.StaticBuffer != nil {
		label = p.Outcome.result.Title
		if label == "" {
			label = "Explanation"
		}
		badge, badgeColor = "READY", a.colors.success
		if p.Outcome.result.Pending || p.ApplyWhenReady {
			badge, badgeColor = "WORKING…", a.accent.GetForeground()
		} else if !p.Outcome.docIndependent && (p.Outcome.doc.Buffer != p.Outcome.buffer || p.Outcome.doc.Buffer.Version != p.Outcome.version) {
			label += " · source changed"
			badge, badgeColor = "OUTDATED", a.colors.warning
		}
	}
	font := a.fontDisplay()
	titleMax := max(0, r.W-2)
	badgeText := " " + badge + " "
	badgeW := text.Width(badgeText, 4)
	if r.W >= text.Width(label, 4)+badgeW+4 && badgeW < r.W-4 {
		badgeStyle := styleChromeHeading(a.chrome.Background(a.colors.raised).Foreground(badgeColor), font)
		a.put(r.X+r.W-1-badgeW, headerY, badgeW, badgeText, badgeStyle)
		titleMax = max(0, r.W-3-badgeW)
	}
	a.put(r.X+1, headerY, titleMax, fitLabel(label, titleMax), styleChromeHeading(a.accent.Background(a.chrome.GetBackground()), font))

	x := r.X + 1
	if r.W < 10 {
		x = r.X
	}
	applyLabel, applyHint := "Format", "Format current document · one undo step (a)"
	if p.ApplyWhenReady && p.StaticBuffer == nil {
		applyLabel = "Formatting…"
	}
	if p.StaticBuffer != nil {
		applyLabel, applyHint = "Refresh", "Refresh panel (a)"
		if !p.Outcome.docIndependent {
			applyHint = "Run explanation command on current source / check AI result (a)"
		}
		if p.ApplyWhenReady || p.Outcome.result.Pending {
			applyLabel = "Working…"
		}
	}
	toggleLabel := "Source"
	if !p.Reading {
		toggleLabel = "Read"
	}
	hasConfig := a.pluginPreviewHasSettings()
	closeLabel := "Close"
	if r.W >= 54 || (!hasConfig && r.W >= 38) {
		closeLabel = a.actionLabel("plugins.previewClose", "Close", false)
	}
	closeW := text.Width(closeLabel, 4) + 2
	compactCopy := r.W < 44 || (hasConfig && r.W < 54)
	compactSync := r.W < 46
	compactConfig := r.W < 50
	type splitAction struct {
		label, plain, id, hint string
		active, compactOnly    bool
	}
	actions := []splitAction{
		{a.actionLabel("plugins.previewApply", applyLabel, false), applyLabel, "plugins.previewApply", applyHint, false, false},
	}
	if p.StaticBuffer == nil {
		syncOn := a.markdownPreviewSyncScrollEnabled()
		syncHint := "Sync scroll between source and preview · Off (s)"
		if syncOn {
			syncHint = "Sync scroll between source and preview · On (s)"
		}
		actions = append(actions, splitAction{
			a.actionLabel("plugins.previewSyncScroll", "Sync", compactSync), "Sync", "plugins.previewSyncScroll", syncHint, syncOn, compactSync,
		})
	}
	actions = append(actions,
		splitAction{a.actionLabel("plugins.previewToggle", toggleLabel, false), toggleLabel, "plugins.previewToggle", "Toggle preview Markdown source and reading view (v)", !p.Reading, false},
		splitAction{a.actionLabel("plugins.previewCopy", "Copy", compactCopy), "Copy", "plugins.previewCopy", "Copy preview text to clipboard (c)", false, compactCopy},
	)
	if hasConfig {
		actions = append(actions, splitAction{
			a.actionLabel("plugins.previewConfigure", "Config", compactConfig), "Config", "plugins.previewConfigure", "Configure plugin settings (g)", false, compactConfig,
		})
	}
	for _, act := range actions {
		chosen := act.label
		w := text.Width(chosen, 4) + 2
		if x+w+closeW+1 > r.X+r.W && act.plain != "" && !act.compactOnly {
			chosen = act.plain
			w = text.Width(chosen, 4) + 2
		}
		if x+w+closeW+1 > r.X+r.W {
			chosen = a.actionLabel(act.id, act.plain, true)
			w = text.Width(chosen, 4) + 2
		}
		if chosen != "" && x+w+closeW+1 <= r.X+r.W {
			x += a.drawButton(x, btnY, chosen, act.id, act.hint, act.active) + 1
		}
	}
	if x+closeW <= r.X+r.W {
		closeX := x
		if r.X+r.W-1-closeW >= x {
			closeX = r.X + r.W - 1 - closeW
		}
		a.drawButton(closeX, btnY, closeLabel, "plugins.previewClose", "Close right preview (Esc)", false)
	}
	if p.Reading {
		a.prepareMarkdownLayout(p, max(1, r.W-3))
	}
	total := a.pluginSplitTotal()
	p.Top = max(0, min(p.Top, max(0, total-r.H)))
	accentFg := a.accent.GetForeground()
	termPalette := a.usesTerminalPalette()
	contentW := max(0, r.W-1)
	if total > r.H {
		contentW = max(0, r.W-2)
	}
	for y, index := r.Y, p.Top; y < r.Y+r.H && index < total; y, index = y+1, index+1 {
		if !p.Reading {
			b := p.contentBuffer()
			gutter := min(6, max(2, r.W/4))
			a.put(r.X, y, gutter-1, lineNumber(index+1, gutter-1), a.muted)
			a.drawComparisonLine(r.X+gutter, y, r.W-gutter-1, b.Line(index), b.LineStart(index), p.Left, nil, a.base)
			continue
		}
		var rowRole markdownRole
		if index < len(p.RenderedRoles) {
			rowRole = p.RenderedRoles[index]
		}
		rowBgStyle := a.base
		if !termPalette && contentW > 0 {
			switch {
			case rowRole&(mdCodeBlock|mdCodeBorder) != 0:
				rowBgStyle = a.base.Background(a.colors.inset)
				a.fill(rect{r.X + 1, y, contentW, 1}, rowBgStyle)
			case rowRole&mdTableHeader != 0:
				rowBgStyle = a.base.Background(mix(a.base.GetBackground(), accentFg, 10))
				a.fill(rect{r.X + 1, y, contentW, 1}, rowBgStyle)
			case rowRole&mdTableAltRow != 0:
				rowBgStyle = a.base.Background(a.colors.line)
				a.fill(rect{r.X + 1, y, contentW, 1}, rowBgStyle)
			}
		}
		x := r.X + 1
		for _, run := range p.Rendered[index] {
			var style tcell.Style
			if run.Style != nil {
				style = *run.Style
			} else {
				style = styleMarkdownRunWithPalette(rowBgStyle, run.Role, a.colors, accentFg, font, termPalette)
			}
			a.put(x, y, max(0, r.X+r.W-1-x), run.Text, style)
			x += text.Width(run.Text, 4)
		}
	}
	a.highlightPreviewSelection(p)
	a.drawContentScrollbar(r, &p.Top, total, "pluginPreview", 1)
}

func (a *App) pluginSplitTotal() int {
	p := a.pluginPreview()
	if p == nil {
		return 0
	}
	if p.Reading {
		return len(p.Rendered)
	}
	return p.contentBuffer().LineCount()
}

func (a *App) pluginSplitKey(e *tcell.EventKey, name string) {
	p := a.pluginPreview()
	if p == nil {
		a.focus = "editor"
		return
	}
	height := max(1, p.Rect.H)
	oldTop, oldLeft := p.Top, p.Left
	scrolled := false
	switch name {
	case "a", "ctrl+enter":
		a.applyPluginSplit()
	case "s":
		if p.StaticBuffer == nil {
			a.toggleMarkdownPreviewSyncScroll()
		}
	case "v":
		a.togglePluginSplitMode()
	case "c":
		a.copyPluginSplit()
	case "g":
		a.configurePluginSplit()
	case "escape", "ctrl+w":
		a.closePluginSplit()
	case "up":
		p.Top = max(0, p.Top-1)
		scrolled = true
	case "down":
		p.Top = min(max(0, a.pluginSplitTotal()-height), p.Top+1)
		scrolled = true
	case "pageup":
		p.Top = max(0, p.Top-height+1)
		scrolled = true
	case "pagedown":
		p.Top = min(max(0, a.pluginSplitTotal()-height), p.Top+height-1)
		scrolled = true
	case "home":
		p.Top, p.Left = 0, 0
		scrolled = true
	case "end":
		p.Top = max(0, a.pluginSplitTotal()-height)
		scrolled = true
	case "tab", "shift+tab":
		a.focus = "editor"
	case "left":
		p.Left = max(0, p.Left-8)
		scrolled = true
	case "right":
		if !p.Reading {
			p.Left += 8
			scrolled = true
		}
	default:
		if id := a.bindings[name]; id != "" {
			a.execute(id)
		}
	}
	if scrolled && p == a.pluginPreview() && (p.Top != oldTop || p.Left != oldLeft) {
		a.onPluginPreviewScrolled(p)
	}
}

func (a *App) pluginSplitMouse(x, y, wheel int, fresh bool, mod tcell.ModMask) bool {
	p := a.pluginPreview()
	if p == nil {
		return false
	}
	r := p.Rect
	headerY := max(0, r.Y-2)
	if !r.contains(x, y) && !(y >= headerY && y < r.Y && x >= r.X && x < r.X+r.W) {
		return false
	}
	if fresh {
		a.focus = "markdown"
		if a.copyMode && a.previewContentRect(p).contains(x, y) {
			a.startSurfaceSelect(copyBoxPreview, 0, p, nil, 0, x, y, mod)
		}
	}
	if wheel != 0 {
		oldTop, oldLeft := p.Top, p.Left
		if mod&tcell.ModShift != 0 && !p.Reading {
			p.Left = max(0, p.Left+wheel*4)
		} else {
			p.Top = max(0, min(max(0, a.pluginSplitTotal()-max(1, r.H)), p.Top+wheel))
		}
		if p.Top != oldTop || p.Left != oldLeft {
			a.onPluginPreviewScrolled(p)
		}
	}
	return true
}
