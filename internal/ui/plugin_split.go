package ui

import (
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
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
	RenderBuffer               *text.Buffer
	RenderSeq                  uint64
	Rendered                   []markdownLine
	Rendering                  bool
	Due                        time.Time
	ApplyWhenReady             bool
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
		p = &pluginSplitPreview{Reading: true, RenderWidth: -1}
		a.markdownPreview = p
	}
	p.Outcome = out
	p.StaticBuffer = nil
	if out.result.Preview.Mode == "static" {
		p.StaticBuffer = text.New(out.result.Preview.Text)
		p.RenderWidth = -1
		p.Top, p.Left = 0, 0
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
					hm, hmErr := a.fetchHostMetricsForPlugin(a.ctx, ws, wsGen, manifest, invocation.Settings, false)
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
	if p.Rendering || (p.RenderWidth == width && p.RenderBuffer == b && p.RenderVersion == b.Version) {
		return
	}
	if !p.Due.IsZero() && time.Now().Before(p.Due) {
		return
	}
	p.Due = zeroTime
	p.RenderWidth, p.RenderBuffer, p.RenderVersion = width, b, b.Version
	if b.Len() > 1<<20 {
		p.Rendered = []markdownLine{{{Text: "Preview limit: 1 MiB", Role: mdMuted}}}
		p.RenderSeq++
		if a.copySel.Kind == copyBoxPreview && a.copySel.Reading {
			a.clearPreviewCopySelection()
		}
		return
	}
	version, source := b.Version, b.String()
	p.Rendering = true
	go func() {
		lines := markdownLines(source, width)
		a.post(func() {
			if a.markdownPreview != p {
				return
			}
			p.Rendering = false
			if p.contentBuffer() == b && b.Version == version {
				p.Rendered = lines
				p.RenderSeq++
				if a.copySel.Kind == copyBoxPreview && a.copySel.Reading {
					a.clearPreviewCopySelection()
				}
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
	compactCopy := r.W < 40 || (hasConfig && r.W < 50)
	compactConfig := r.W < 50
	type splitAction struct {
		label, plain, id, hint string
		active, compactOnly    bool
	}
	actions := []splitAction{
		{a.actionLabel("plugins.previewApply", applyLabel, false), applyLabel, "plugins.previewApply", applyHint, false, false},
		{a.actionLabel("plugins.previewToggle", toggleLabel, false), toggleLabel, "plugins.previewToggle", "Toggle preview Markdown source and reading view (v)", !p.Reading, false},
		{a.actionLabel("plugins.previewCopy", "Copy", compactCopy), "Copy", "plugins.previewCopy", "Copy preview text to clipboard (c)", false, compactCopy},
	}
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
	for y, index := r.Y, p.Top; y < r.Y+r.H && index < total; y, index = y+1, index+1 {
		if !p.Reading {
			b := p.contentBuffer()
			gutter := min(6, max(2, r.W/4))
			a.put(r.X, y, gutter-1, lineNumber(index+1, gutter-1), a.muted)
			a.drawComparisonLine(r.X+gutter, y, r.W-gutter-1, b.Line(index), b.LineStart(index), p.Left, nil, a.base)
			continue
		}
		x := r.X + 1
		accentFg := a.accent.GetForeground()
		for _, run := range p.Rendered[index] {
			style := styleMarkdownRun(a.base, run.Role, a.colors.muted, accentFg, a.colors.inset, font)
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
	switch name {
	case "a", "ctrl+enter":
		a.applyPluginSplit()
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
	case "down":
		p.Top = min(max(0, a.pluginSplitTotal()-height), p.Top+1)
	case "pageup":
		p.Top = max(0, p.Top-height+1)
	case "pagedown":
		p.Top = min(max(0, a.pluginSplitTotal()-height), p.Top+height-1)
	case "home":
		p.Top, p.Left = 0, 0
	case "end":
		p.Top = max(0, a.pluginSplitTotal()-height)
	case "tab", "shift+tab":
		a.focus = "editor"
	case "left":
		p.Left = max(0, p.Left-8)
	case "right":
		if !p.Reading {
			p.Left += 8
		}
	default:
		if id := a.bindings[name]; id != "" {
			a.execute(id)
		}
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
		if mod&tcell.ModShift != 0 && !p.Reading {
			p.Left = max(0, p.Left+wheel*4)
		} else {
			p.Top = max(0, min(max(0, a.pluginSplitTotal()-max(1, r.H)), p.Top+wheel))
		}
	}
	return true
}
