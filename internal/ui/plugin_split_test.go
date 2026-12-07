package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/plugin"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
)

func TestPluginSplitRejectsTextThatDiffersFromProposedEdits(t *testing.T) {
	a := examplePluginApp(t, "markdown-tools")
	directory := a.pluginStatuses[0].Entry.Directory
	source := "from sunbook_plugin import Plugin\nPlugin({'format-preview': lambda doc: {'preview': {'kind':'markdown','text':'shown'},'edits':[{'start':0,'end':len(doc['text'].encode('utf-8')),'text':'different'}]}}).run()\n"
	if err := os.WriteFile(filepath.Join(directory, "main.py"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := plugin.ReadManifest(directory)
	if err != nil {
		t.Fatal(err)
	}
	a.setPluginEnabled(plugin.Status{Entry: entry}, true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })
	a.view().Doc.Buffer = text.New("Original 中文")
	a.execute("plugin.markdown-tools/format-preview")
	waitPluginUI(t, a, func() bool { return strings.Contains(a.message, "does not match") })
	if a.comparing() || a.modal != nil || a.view().Doc.Buffer.String() != "Original 中文" {
		t.Fatal("misleading preview was displayed or applied")
	}
}

func renderLivePreview(t *testing.T, a *App) {
	t.Helper()
	p := a.pluginPreview()
	p.Due = zeroTime
	a.draw()
	waitPluginUI(t, a, func() bool {
		a.draw()
		return !p.Rendering && p.RenderedBuffer == p.Outcome.doc.Buffer && p.RenderedVersion == p.Outcome.doc.Buffer.Version
	})
	a.draw()
}

func renderedMarkdown(p *pluginSplitPreview) string {
	var b strings.Builder
	for _, line := range p.Rendered {
		for _, run := range line {
			b.WriteString(run.Text)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func TestMarkdownFormattingLiveEditorAndUndo(t *testing.T) {
	a := examplePluginApp(t, "markdown-tools")
	a.setPluginEnabled(a.pluginStatuses[0], true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })
	source := "#   中文 👩‍💻   ###\n正文\n\n##   Tasks\n+ [X] 测试\n"
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "notes.md")
	d.Buffer = text.New(source)
	a.splitEditor() // Opening from the second group must preserve both real views.
	views, split, active, docs := a.views, a.split, a.active, len(a.docs)
	a.execute("plugin.markdown-tools/format-preview")
	waitPluginUI(t, a, func() bool { return a.pluginPreview() != nil })
	renderLivePreview(t, a)
	p := a.pluginPreview()
	if a.comparison != nil || len(a.docs) != docs || a.views != views || a.split != split || a.active != active || a.focus != "editor" || d.Buffer.String() != source {
		t.Fatal("preview replaced the editor, created a tab or modified source")
	}
	for _, tab := range a.tabs {
		if tab.Doc == nil {
			t.Fatal("preview created a comparison tab")
		}
	}
	if !strings.Contains(renderedMarkdown(p), "☑") || strings.Contains(renderedMarkdown(p), "## ") {
		t.Fatal("Markdown was not rendered", renderedMarkdown(p))
	}
	// Source input remains ordinary editable input, including former preview hotkeys.
	a.view().Set(d.Buffer.Len(), false)
	a.key(tcell.NewEventKey(tcell.KeyRune, "a", 0))
	a.key(tcell.NewEventKey(tcell.KeyRune, "v", 0))
	a.paste("\n## 实时标题\n未保存内容\n```go\nunfinished")
	if !strings.Contains(d.Buffer.String(), "av\n## 实时标题") {
		t.Fatal("source typing was intercepted")
	}
	renderLivePreview(t, a)
	if !strings.Contains(renderedMarkdown(p), "实时标题") || !strings.Contains(renderedMarkdown(p), "未保存内容") || !strings.Contains(renderedMarkdown(p), "unfinished") {
		t.Fatal("unsaved edits did not render", renderedMarkdown(p))
	}
	a.execute("edit.undo")
	a.execute("edit.undo")
	a.execute("edit.undo")
	if d.Buffer.String() != source {
		t.Fatal("source undo stopped working", d.Buffer.String())
	}
	// Format stays in this editor and is a single undo step.
	a.execute("plugins.previewApply")
	waitPluginUI(t, a, func() bool { return !p.ApplyWhenReady })
	formatted := d.Buffer.String()
	if !strings.Contains(formatted, "# 中文 👩‍💻\n\n正文") || !strings.Contains(formatted, "- [x] 测试") || a.pluginPreview() != p {
		t.Fatal("format did not apply in place", formatted)
	}
	a.execute("edit.undo")
	if d.Buffer.String() != source || a.pluginPreview() != p {
		t.Fatal("format undo lost source or preview")
	}
	// After editing, explicit Format obtains a fresh plugin result.
	a.view().Set(d.Buffer.Len(), false)
	a.paste("\n##   Fresh\n")
	a.execute("plugins.previewApply")
	waitPluginUI(t, a, func() bool { return !p.ApplyWhenReady })
	if !strings.Contains(d.Buffer.String(), "## Fresh\n") {
		t.Fatal("format used an old snapshot", d.Buffer.String())
	}
	// A response arriving after another edit cannot overwrite that edit.
	a.view().Set(d.Buffer.Len(), false)
	a.paste("\n##   Race\n")
	a.execute("plugins.previewApply")
	a.paste("typing while plugin runs")
	during := d.Buffer.String()
	waitPluginUI(t, a, func() bool { return !p.ApplyWhenReady })
	if d.Buffer.String() != during || !strings.Contains(a.message, "formatting cancelled") {
		t.Fatal("late formatting overwrote typing", d.Buffer.String(), a.message)
	}
	a.execute("view.other")
	if a.focus != "markdown" || a.active != active {
		t.Fatal("preview focus changed editor group")
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "v", 0))
	if p.Reading {
		t.Fatal("right source mode did not toggle")
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.markdownPreview != nil || a.views != views || a.split != split || a.active != active {
		t.Fatal("closing preview changed existing split")
	}

	// Incomplete Markdown still opens, even if input changes while it is opening.
	d.Buffer = text.New("# Incomplete\n```go\ncode")
	a.view().Set(d.Buffer.Len(), false)
	a.execute("plugin.markdown-tools/format-preview")
	a.paste("more")
	waitPluginUI(t, a, func() bool { return a.pluginPreview() != nil })
	renderLivePreview(t, a)
	p = a.pluginPreview()
	if !strings.Contains(renderedMarkdown(p), "codemore") {
		t.Fatal("opening lost edits made during request")
	}
	incomplete := d.Buffer.String()
	a.applyPluginSplit()
	waitPluginUI(t, a, func() bool { return !p.ApplyWhenReady })
	if d.Buffer.String() != incomplete || !strings.Contains(a.message, "Close the fenced") {
		t.Fatal("incomplete code was formatted", a.message)
	}
	// Closing while a formatting request runs must not reopen a preview.
	a.paste("\n```\n")
	a.applyPluginSplit()
	a.closePluginSplit()
	waitPluginUI(t, a, func() bool { return !p.ApplyWhenReady })
	if a.markdownPreview != nil {
		t.Fatal("late result reopened a closed preview")
	}
}

func TestMarkdownLivePreviewLayoutAndStaleResults(t *testing.T) {
	a, mt := testApp(t)
	source := "#   Source\n" + strings.Repeat("line\n", 80)
	d := a.view().Doc
	d.Buffer = text.New(source)
	out := &pluginOutcome{name: "Markdown Tools", path: "notes.md", doc: d, buffer: d.Buffer, version: d.Buffer.Version, result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Text: source}}, edits: []text.Edit{{Start: 0, End: len(source), Text: "# Source\n"}}}
	a.openPluginSplit(out)
	for _, theme := range []string{"sunbook", "github-light"} {
		preset, _ := config.FindTheme(theme)
		a.applyTheme(preset.Theme)
		for _, size := range []vt.Coord{{X: 110, Y: 32}, {X: 60, Y: 20}, {X: 45, Y: 12}, {X: 24, Y: 7}} {
			mt.SetSize(size)
			a.screen.Sync()
			a.draw()
			for _, b := range a.buttons {
				if b.Y == 3 && (b.X < 0 || b.X+b.W > int(size.X)) {
					t.Fatal("button outside terminal", size, b)
				}
			}
			left, right := a.rects[a.active], a.pluginPreview().Rect
			closeVisible := false
			for _, button := range a.buttons {
				if button.Command == "plugins.previewClose" {
					closeVisible = true
				}
			}
			if right.W >= 7 && !closeVisible {
				t.Fatal("narrow preview hides Close", size, right)
			}
			if left.X+left.W >= right.X || right.X+right.W > int(size.X) {
				t.Fatal("panes overlap", size, left, right)
			}
		}
	}
	mt.SetSize(vt.Coord{X: 110, Y: 32})
	a.screen.Sync()
	renderLivePreview(t, a)
	p := a.pluginPreview()
	a.pluginSplitMouse(p.Rect.X+2, 5, 0, true, 0)
	if a.focus != "markdown" {
		t.Fatal("cannot focus preview")
	}
	a.togglePluginSplitMode()
	a.draw()
	// With sync scroll disabled, preview scroll must leave source untouched.
	a.cfg.MarkdownPreviewSyncScroll = config.BoolPtr(false)
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyEnd, "", 0), "end")
	if p.Top == 0 || a.view().Top != 0 {
		t.Fatal("preview scroll changed source when sync scroll disabled", p.Top, a.view().Top)
	}
	// Enabling sync scroll aligns preview and syncs bidirectional movement.
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyHome, "", 0), "home")
	a.cfg.MarkdownPreviewSyncScroll = config.BoolPtr(true)
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyEnd, "", 0), "end")
	if p.Top == 0 || a.view().Top == 0 {
		t.Fatal("preview scroll did not sync source when sync scroll enabled", p.Top, a.view().Top)
	}
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyHome, "", 0), "home")
	if p.Top != 0 || a.view().Top != 0 {
		t.Fatal("home in preview did not sync source back to top", p.Top, a.view().Top)
	}
	d.Buffer.Apply([]text.Edit{{Start: d.Buffer.Len(), End: d.Buffer.Len(), Text: "new text"}}, nil, nil)
	changed := d.Buffer.String()
	a.applyPluginSplit()
	if d.Buffer.String() != changed || !strings.Contains(a.message, "Document changed") {
		t.Fatal("stale candidate applied")
	}
	a.focus = "editor"
	a.changed(d)
	due := p.Due
	p.Reading = true
	p.Rendering = false
	p.RenderWidth = -1
	a.draw()
	if p.Rendering || due.IsZero() {
		t.Fatal("typing was not debounced")
	}
	a.repaint = false
	a.runScheduled(due)
	if !p.Due.IsZero() || !a.repaint {
		t.Fatal("preview deadline did not request a paint")
	}
	// A worker result for a replaced buffer must never overwrite a newer preview.
	p.Reading = true
	p.Due = zeroTime
	p.RenderWidth = -1
	a.draw()
	d.Buffer = text.New("# Replacement\n")
	waitPluginUI(t, a, func() bool { return !p.Rendering })
	renderLivePreview(t, a)
	if !strings.Contains(renderedMarkdown(p), "Replacement") || strings.Contains(renderedMarkdown(p), "Source") {
		t.Fatal("stale render displayed", renderedMarkdown(p))
	}
	other := editor.New()
	a.addDocument(other)
	a.draw()
	if a.pluginPreview() != nil {
		t.Fatal("preview leaked onto another document")
	}
	a.activate(d)
	renderLivePreview(t, a)
	if a.pluginPreview() != p {
		t.Fatal("returning to source lost preview")
	}
}

func TestMarkdownRendererStylesWrappingAndUntrustedHTML(t *testing.T) {
	source := "---\ntitle: hidden metadata\n---\n\n# Heading\n\nA **bold** and *italic* [link](https://example.invalid).\n\n- [x] done\n- [ ] pending\n\n> quoted\n\n```go\nfmt.Println(\"code\")\n```\n\n| Name | Value |\n| --- | --- |\n| 中文 | 1 |\n\n<script>alert('never run')</script>\n\n![alt text](https://example.invalid/pixel.png)\n\n👩‍💻e\u0301" + strings.Repeat(" word", 20)
	for _, width := range []int{1, 12, 35, 70} {
		lines := markdownLines(source, width)
		roles := markdownRole(0)
		var rendered strings.Builder
		for _, line := range lines {
			var plain strings.Builder
			for _, run := range line {
				plain.WriteString(run.Text)
				roles |= run.Role
			}
			if text.Width(plain.String(), 4) > width {
				t.Fatal("rendered line exceeds width", width, plain.String())
			}
			rendered.WriteString(plain.String())
			rendered.WriteByte('\n')
		}
		if width >= 35 {
			for _, expected := range []string{"Heading", "bold", "italic", "link", "☑ done", "☐ pending", "quoted", "fmt.Println", "中文", "[Image: alt text]", "👩‍💻e\u0301"} {
				if !strings.Contains(rendered.String(), expected) {
					t.Fatal("missing rendered content", expected, rendered.String())
				}
			}
		}
		if strings.Contains(rendered.String(), "hidden metadata") || strings.Contains(rendered.String(), "never run") || strings.Contains(rendered.String(), "pixel.png") {
			t.Fatal("HTML/remote asset was included in reading output")
		}
		if roles&(mdBold|mdItalic|mdHeading|mdCode|mdLink) != (mdBold | mdItalic | mdHeading | mdCode | mdLink) {
			t.Fatal("semantic styles lost", roles)
		}
	}
}

func TestMarkdownTableWrapsFullContentWithinColumns(t *testing.T) {
	description := "Explorer 支持目录展开、文件名/路径过滤和语言图标；完整保留中文 👩‍💻 e\u0301，以及粗体、链接和 Ctrl+P 这些代码。"
	source := "| 功能 | 使用方式 |\n| :--- | ---: |\n| 文件浏览 | Explorer 支持目录展开、文件名/路径过滤和语言图标；完整保留中文 👩‍💻 e\u0301，以及**粗体**、[链接](https://example.invalid)和 `Ctrl+P` 这些代码。 |\n"
	compact := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, s)
	}
	for _, width := range []int{12, 24, 44, 80, 120} {
		lines := markdownLines(source, width)
		var label, body strings.Builder
		afterHeader := false
		roles := markdownRole(0)
		for _, line := range lines {
			var plain strings.Builder
			for _, run := range line {
				plain.WriteString(run.Text)
				roles |= run.Role
			}
			value := plain.String()
			if text.Width(value, 4) > width {
				t.Fatal("table exceeds pane width", width, value)
			}
			if strings.Contains(value, "…") {
				t.Fatal("table content was truncated", width, value)
			}
			if strings.HasPrefix(value, "─") {
				afterHeader = true
				continue
			}
			if !afterHeader || strings.TrimSpace(value) == "" {
				continue
			}
			columns := strings.SplitN(value, " │ ", 2)
			if len(columns) != 2 {
				t.Fatal("wrapped table lost column boundaries", width, value)
			}
			label.WriteString(columns[0])
			body.WriteString(columns[1])
		}
		if compact(label.String()) != "文件浏览" || compact(body.String()) != compact(description) {
			t.Fatal("wrapped table lost content", width, label.String(), body.String())
		}
		if roles&(mdBold|mdCode|mdLink) != (mdBold | mdCode | mdLink) {
			t.Fatal("table lost inline formatting", roles)
		}
	}
	// A short name column leaves the rest of the pane for the long description.
	lines := markdownLines("| Key | Description |\n| --- | --- |\n| A | "+strings.Repeat("word ", 30)+"|\n", 80)
	for _, line := range lines {
		var value strings.Builder
		for _, run := range line {
			value.WriteString(run.Text)
		}
		if index := strings.Index(value.String(), "│"); index >= 0 && text.Width(value.String()[:index], 4) != 4 {
			t.Fatal("short column wasted description space", value.String())
		}
	}
}

func TestMarkdownTableNarrowFlowPreservesAllColumns(t *testing.T) {
	var headers, separator, values []string
	for i := 0; i < 40; i++ {
		headers = append(headers, fmt.Sprintf("H%d", i))
		separator = append(separator, "---")
		values = append(values, fmt.Sprintf("value%d", i))
	}
	source := "|" + strings.Join(headers, "|") + "|\n|" + strings.Join(separator, "|") + "|\n|" + strings.Join(values, "|") + "|\n"
	for _, width := range []int{12, 45, 120} {
		var body strings.Builder
		for _, line := range markdownLines(source, width) {
			var plain strings.Builder
			for _, run := range line {
				plain.WriteString(run.Text)
			}
			if text.Width(plain.String(), 4) > width {
				t.Fatal("flowed row exceeds width", width, plain.String())
			}
			body.WriteString(plain.String())
			body.WriteByte('\n')
		}
		for _, value := range values {
			if !strings.Contains(body.String(), value) {
				t.Fatal("table dropped a column", width, value)
			}
		}
	}
}

func TestStaticExplanationNeverRendersOrAppliesSource(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	source := "package main\n\nfunc main() {}\n// 中文 👩‍💻 é\n"
	d.Buffer = text.New(source)
	originalBuffer, version := d.Buffer, d.Buffer.Version
	explanation := "# AI 解释\n\nmain 是入口函数。"
	out := &pluginOutcome{name: "AI Explain", doc: d, buffer: d.Buffer, version: version,
		result: plugin.Result{Title: "AI Explanation", Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: explanation}}}
	a.openPluginSplit(out)
	p := a.pluginPreview()
	render := func() {
		a.draw()
		waitPluginUI(t, a, func() bool { a.draw(); return !p.Rendering && p.RenderBuffer == p.StaticBuffer })
	}
	render()
	if !strings.Contains(renderedMarkdown(p), "入口函数") || strings.Contains(renderedMarkdown(p), "package main") {
		t.Fatal("explanation replaced with source", renderedMarkdown(p))
	}
	for _, b := range a.buttons {
		if b.Command == "plugins.previewApply" && !strings.Contains(b.Hint, "AI result") {
			t.Fatal("static pane has a format button", b)
		}
	}
	a.applyPluginSplit()
	a.togglePluginSplitMode()
	if p.contentBuffer().String() != explanation {
		t.Fatal("source mode exposes wrong text")
	}
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModCtrl), "ctrl+enter")
	if d.Buffer != originalBuffer || d.Buffer.Version != version || d.Buffer.String() != source {
		t.Fatal("explanation changed document")
	}
	a.focus = "editor"
	a.view().Set(d.Buffer.Len(), false)
	a.paste("// user edit\n")
	a.togglePluginSplitMode()
	render()
	if !strings.Contains(renderedMarkdown(p), "入口函数") || strings.Contains(renderedMarkdown(p), "user edit") {
		t.Fatal("editing replaced explanation")
	}
	a.execute("edit.undo")
	if d.Buffer.String() != source {
		t.Fatal("source undo failed")
	}
	other := editor.New()
	a.addDocument(other)
	if a.pluginPreview() != nil {
		t.Fatal("explanation leaked across files")
	}
	a.activate(d)
	if a.pluginPreview() != p {
		t.Fatal("explanation lost on return")
	}
	out2 := *out
	out2.result.Preview = &plugin.Preview{Kind: "markdown", Mode: "static", Text: "# New explanation"}
	a.openPluginSplit(&out2)
	render()
	if !strings.Contains(renderedMarkdown(p), "New explanation") {
		t.Fatal("refresh kept old explanation")
	}
	a.closePluginSplit()
	if d.Buffer.String() != source {
		t.Fatal("close changed source")
	}
}

func TestAIExplainInstalledPluginHTTPAndSplit(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("missing configured API key")
		}
		var payload struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload.Messages) != 2 {
			t.Error("invalid AI request", err)
			http.Error(w, "invalid", 400)
			return
		}
		if payload.Messages[1].Content != "package main\nfunc main() {}\n" {
			t.Error("wrong snapshot", payload.Messages[1].Content)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"# AI 解释\n\nmain 是程序入口。"}}]}`)
	}))
	defer server.Close()
	a := examplePluginApp(t, "ai-explain")
	status := a.pluginStatuses[0]
	if status.Entry.Manifest.Allows(plugin.EditDocument) || !status.Entry.Manifest.Allows(plugin.Network) {
		t.Fatal("AI plugin has wrong permissions")
	}
	if err := a.savePluginSetting(status.Entry.Manifest, "endpoint", server.URL+"/v1/chat/completions"); err != nil {
		t.Fatal(err)
	}
	if err := a.savePluginSetting(status.Entry.Manifest, "model", "test-model"); err != nil {
		t.Fatal(err)
	}
	if err := a.savePluginSetting(status.Entry.Manifest, "api-key", "test-key"); err != nil {
		t.Fatal(err)
	}
	entry := status.Entry
	a.setPluginEnabled(plugin.Status{Entry: entry}, true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })
	d := a.view().Doc
	source := "package main\nfunc main() {}\n"
	d.Buffer = text.New(source)
	b, version := d.Buffer, d.Buffer.Version
	a.execute("plugin.ai-explain/explain-file")
	waitPluginUI(t, a, func() bool { return a.pluginPreview() != nil })
	p := a.pluginPreview()
	waitPluginUI(t, a, func() bool { return strings.Contains(p.StaticBuffer.String(), "程序入口") })
	if !strings.Contains(p.StaticBuffer.String(), "程序入口") || calls.Load() != 1 {
		t.Fatal("HTTP explanation did not reach split", p.StaticBuffer.String(), calls.Load())
	}
	a.togglePluginSplitMode()
	a.applyPluginSplit()
	waitPluginUI(t, a, func() bool { return !p.ApplyWhenReady })
	if d.Buffer != b || d.Buffer.Version != version || d.Buffer.String() != source {
		t.Fatal("AI explanation modified code")
	}
	// A refresh result must not reopen a pane closed during the request.
	a.applyPluginSplit()
	a.closePluginSplit()
	waitPluginUI(t, a, func() bool { return !p.ApplyWhenReady })
	if a.pluginPreview() != nil {
		t.Fatal("late refresh reopened explanation")
	}
}

func TestStaticRefreshCannotApplyLiveEdits(t *testing.T) {
	a := examplePluginApp(t, "markdown-tools")
	directory := a.pluginStatuses[0].Entry.Directory
	source := `from sunbook_plugin import Plugin
count = 0
def run(doc):
    global count
    count += 1
    if count == 1:
        return {'preview': {'kind': 'markdown', 'mode': 'static', 'text': 'Explanation'}}
    return {'preview': {'kind': 'markdown', 'text': 'replacement'}, 'edits': [{'start': 0, 'end': len(doc['text'].encode()), 'text': 'replacement'}]}
Plugin({'format-preview': run}).run()
`
	if err := os.WriteFile(filepath.Join(directory, "main.py"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := plugin.ReadManifest(directory)
	if err != nil {
		t.Fatal(err)
	}
	a.setPluginEnabled(plugin.Status{Entry: entry}, true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })
	d := a.view().Doc
	d.Buffer = text.New("Original 中文")
	a.execute("plugin.markdown-tools/format-preview")
	waitPluginUI(t, a, func() bool { return a.pluginPreview() != nil })
	p := a.pluginPreview()
	a.applyPluginSplit()
	waitPluginUI(t, a, func() bool { return !p.ApplyWhenReady })
	if d.Buffer.String() != "Original 中文" || !strings.Contains(a.message, "requires a read-only") || p.StaticBuffer.String() != "Explanation" {
		t.Fatal("static refresh allowed document edits", d.Buffer.String(), a.message)
	}
}

func TestAIExplanationAutomaticallySettlesOriginalSnapshot(t *testing.T) {
	for _, scenario := range []string{"edited-and-hidden", "error", "closed"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			gate := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(gate) }) }
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var payload struct {
					Model    string `json:"model"`
					Messages []struct {
						Content string `json:"content"`
					} `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if payload.Model != "original-model" || len(payload.Messages) != 2 || payload.Messages[1].Content != "original code 中文" {
					t.Error("AI request did not preserve original snapshot/config")
				}
				<-gate
				if scenario == "error" {
					w.WriteHeader(401)
					fmt.Fprint(w, "private-service-error")
					return
				}
				fmt.Fprint(w, `{"choices":[{"message":{"content":"# 自动解释\nOriginal snapshot explained"}}]}`)
			}))
			defer server.Close()
			defer release()
			a := examplePluginApp(t, "ai-explain")
			status := a.pluginStatuses[0]
			a.savePluginSetting(status.Entry.Manifest, "endpoint", server.URL+"/v1/chat/completions")
			a.savePluginSetting(status.Entry.Manifest, "model", "original-model")
			a.setPluginEnabled(status, true)
			waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })
			d := a.view().Doc
			d.Buffer = text.New("original code 中文")
			a.execute("plugin.ai-explain/explain-file")
			waitPluginUI(t, a, func() bool { return a.pluginPreview() != nil && calls.Load() == 1 })
			p := a.pluginPreview()
			out := p.Outcome
			if !out.result.Pending || out.invocation == nil {
				t.Fatal("pending preview lacks polling snapshot")
			}
			if scenario == "closed" {
				a.closePluginSplit()
				a.showText("Other dialog", "Keep this dialog")
				current := a.modal
				release()
				waitPluginUI(t, a, func() bool { return !out.polling })
				if a.markdownPreview != nil || a.modal != current {
					t.Fatal("late explanation reopened or replaced UI")
				}
				return
			}
			if scenario == "edited-and-hidden" {
				a.view().Set(d.Buffer.Len(), false)
				a.paste(" user input")
				a.savePluginSetting(status.Entry.Manifest, "model", "new-model")
				// Refresh while pending must retain the original task.
				a.applyPluginSplit()
				other := editor.New()
				a.addDocument(other)
			}
			focus := a.focus
			release()
			waitPluginUI(t, a, func() bool { return !out.result.Pending })
			if a.focus != focus {
				t.Fatal("automatic result stole focus")
			}
			if calls.Load() != 1 {
				t.Fatal("polling started multiple network requests", calls.Load())
			}
			if scenario == "error" {
				if !strings.Contains(p.StaticBuffer.String(), "HTTP 401") || strings.Contains(p.StaticBuffer.String(), "private-service-error") {
					t.Fatal("error did not appear automatically", p.StaticBuffer.String())
				}
			} else {
				if !strings.Contains(p.StaticBuffer.String(), "Original snapshot explained") || d.Buffer.String() != "original code 中文 user input" {
					t.Fatal("automatic result lost source edits or explanation")
				}
				if a.pluginPreview() != nil {
					t.Fatal("hidden explanation appeared on another file")
				}
				a.activate(d)
				if a.pluginPreview() != p {
					t.Fatal("returning to file lost completed explanation")
				}
			}
		})
	}
}

func TestMarkdownPreviewSyncScrollBidirectionalAndConfigurable(t *testing.T) {
	a, mt := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a.cfg.FilePath = cfgPath
	mt.SetSize(vt.Coord{X: 120, Y: 30})
	a.screen.Sync()

	var sb strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&sb, "## Section %d\n\nParagraph %d with **Markdown** content and `inline_code_%d`.\n\n", i, i, i)
		if i%5 == 0 {
			fmt.Fprintf(&sb, "```go\nfunc section%d() int {\n\treturn %d\n}\n```\n\n", i, i)
		}
	}
	source := sb.String()
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "guide.md")
	d.Buffer = text.New(source)

	// Scroll editor to mid-document BEFORE opening preview; opening must align right pane.
	a.view().Top = 80
	a.view().Set(d.Buffer.LineStart(80), false)
	out := &pluginOutcome{
		name: "Markdown Tools", path: d.Path, doc: d, buffer: d.Buffer, version: d.Buffer.Version,
		result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Text: source}},
	}
	a.openPluginSplit(out)
	renderLivePreview(t, a)
	p := a.pluginPreview()
	if p == nil || p.Top <= 0 {
		t.Fatalf("opening preview on scrolled document did not align preview: p.Top=%d", p.Top)
	}
	initialPreviewTop := p.Top

	// Verify Sync button is present and no buttons overlap across responsive sizes.
	hasSyncBtn := false
	for _, btn := range a.buttons {
		if btn.Command == "plugins.previewSyncScroll" {
			hasSyncBtn = true
			break
		}
	}
	if !hasSyncBtn {
		t.Fatal("live Markdown preview header missing Sync toggle button")
	}
	assertButtonsValid(t, a, "markdown-sync-120x30")

	// Left editor mouse wheel down syncs preview downward in the same direction.
	a.mouse(tcell.NewEventMouse(p.SourceRect.X+2, p.SourceRect.Y+2, tcell.WheelDown, 0))
	a.draw()
	if p.Top <= initialPreviewTop {
		t.Fatalf("left wheel down did not sync preview down: before=%d after=%d", initialPreviewTop, p.Top)
	}
	afterWheelDown := p.Top

	// Left editor wheel up syncs preview upward.
	a.mouse(tcell.NewEventMouse(p.SourceRect.X+2, p.SourceRect.Y+2, tcell.WheelUp, 0))
	a.mouse(tcell.NewEventMouse(p.SourceRect.X+2, p.SourceRect.Y+2, tcell.WheelUp, 0))
	a.draw()
	if p.Top >= afterWheelDown {
		t.Fatalf("left wheel up did not sync preview up: before=%d after=%d", afterWheelDown, p.Top)
	}

	// Right preview scroll (keyboard & wheel) syncs left editor Top without moving cursor.
	headBefore := a.view().Head()
	editorTopBefore := a.view().Top
	a.focus = "markdown"
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyPgDn, "", 0), "pagedown")
	if a.view().Top <= editorTopBefore {
		t.Fatalf("right pagedown did not sync left editor down: before=%d after=%d", editorTopBefore, a.view().Top)
	}
	if a.view().Head() != headBefore {
		t.Fatalf("right scroll moved left editor cursor: before=%d after=%d", headBefore, a.view().Head())
	}
	afterRightPgDn := a.view().Top
	rightTopAfterPgDn := p.Top

	// Drawing must not bounce/revert right preview top after right-initiated scroll.
	a.draw()
	if p.Top != rightTopAfterPgDn {
		t.Fatalf("draw reverted right preview scroll: want=%d got=%d", rightTopAfterPgDn, p.Top)
	}

	// Right mouse wheel up syncs left editor up.
	a.pluginSplitMouse(p.Rect.X+2, p.Rect.Y+2, -6, false, 0)
	if a.view().Top >= afterRightPgDn {
		t.Fatalf("right wheel up did not sync left editor up: before=%d after=%d", afterRightPgDn, a.view().Top)
	}

	// Right scrollbar drag syncs left editor.
	a.draw()
	var previewBar contentScrollbar
	foundPreviewBar := false
	for _, bar := range a.scrollbars {
		if bar.Kind == "pluginPreview" {
			previewBar = bar
			foundPreviewBar = true
			break
		}
	}
	if !foundPreviewBar {
		t.Fatal("missing pluginPreview scrollbar")
	}
	a.moveScrollbar(previewBar, previewBar.Y+previewBar.H-1, 0)
	if a.view().Top < d.Buffer.LineCount()-p.SourceRect.H-5 {
		t.Fatalf("dragging preview scrollbar to bottom did not sync editor: v.Top=%d lines=%d", a.view().Top, d.Buffer.LineCount())
	}

	// Left scrollbar drag syncs preview back to top.
	var editorBar contentScrollbar
	foundEditorBar := false
	for _, bar := range a.scrollbars {
		if bar.Kind == "editor" {
			editorBar = bar
			foundEditorBar = true
			break
		}
	}
	if !foundEditorBar {
		t.Fatal("missing editor scrollbar")
	}
	a.moveScrollbar(editorBar, editorBar.Y, 0)
	if p.Top != 0 || a.view().Top != 0 {
		t.Fatalf("dragging editor scrollbar to top did not sync preview: v.Top=%d p.Top=%d", a.view().Top, p.Top)
	}

	// Keyboard navigation on left (Ctrl+End / reveal) syncs preview to bottom.
	a.focus = "editor"
	a.key(tcell.NewEventKey(tcell.KeyEnd, "", tcell.ModCtrl))
	if p.Top == 0 {
		t.Fatalf("Ctrl+End in left editor did not sync preview down: v.Top=%d p.Top=%d", a.view().Top, p.Top)
	}

	// Switching Read -> Source keeps both sides aligned when sync is on.
	curEditorTop := a.view().Top
	a.togglePluginSplitMode()
	if p.Reading || p.Top == 0 || p.Top > curEditorTop {
		t.Fatalf("switching to source mode lost alignment: editorTop=%d p.Top=%d", curEditorTop, p.Top)
	}
	a.togglePluginSplitMode()
	renderLivePreview(t, a)
	if !p.Reading || p.Top == 0 {
		t.Fatalf("switching back to reading mode lost alignment: p.Top=%d", p.Top)
	}

	// Pressing 's' in preview disables sync scroll and persists to config.json.
	a.focus = "markdown"
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyRune, "s", 0), "s")
	if a.markdownPreviewSyncScrollEnabled() {
		t.Fatal("'s' key did not disable sync scroll")
	}
	loaded, err := config.Load(cfgPath)
	if err != nil || loaded.MarkdownPreviewSyncScrollEnabled() {
		t.Fatalf("sync scroll off was not persisted: enabled=%v err=%v", loaded.MarkdownPreviewSyncScrollEnabled(), err)
	}
	editorTopWhileOff := a.view().Top
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyHome, "", 0), "home")
	if p.Top != 0 || a.view().Top != editorTopWhileOff {
		t.Fatalf("preview scroll affected source while sync disabled: p.Top=%d v.Top=%d want=%d", p.Top, a.view().Top, editorTopWhileOff)
	}

	// Re-enabling sync scroll immediately re-aligns preview to editor and persists true.
	a.execute("plugins.previewSyncScroll")
	if !a.markdownPreviewSyncScrollEnabled() || p.Top == 0 {
		t.Fatalf("re-enabling sync scroll did not re-align preview: enabled=%v p.Top=%d", a.markdownPreviewSyncScrollEnabled(), p.Top)
	}
	loaded, err = config.Load(cfgPath)
	if err != nil || !loaded.MarkdownPreviewSyncScrollEnabled() {
		t.Fatalf("sync scroll on was not persisted: enabled=%v err=%v", loaded.MarkdownPreviewSyncScrollEnabled(), err)
	}

	// Static explanation split panel must NEVER show Sync button or sync scroll.
	a.view().Top = 0
	staticOut := &pluginOutcome{
		name: "AI Explain", path: d.Path, doc: d, buffer: d.Buffer, version: d.Buffer.Version,
		result: plugin.Result{Title: "AI Explanation", Preview: &plugin.Preview{Kind: "markdown", Mode: "static", Text: strings.Repeat("Static paragraph.\n\n", 40)}},
	}
	a.openPluginSplit(staticOut)
	a.draw()
	waitPluginUI(t, a, func() bool { a.draw(); return !a.pluginPreview().Rendering })
	for _, btn := range a.buttons {
		if btn.Command == "plugins.previewSyncScroll" {
			t.Fatal("static explanation panel must not display Sync scroll button")
		}
	}
	a.focus = "markdown"
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyEnd, "", 0), "end")
	if a.view().Top != 0 {
		t.Fatalf("static panel scroll unexpectedly moved editor: v.Top=%d", a.view().Top)
	}
}

func TestMarkdownRendererEnhancedTypographyCodeHighlightAndCJKWrapping(t *testing.T) {
	source := strings.Join([]string{
		"# 一级标题 H1",
		"",
		"## 二级标题 H2",
		"",
		"### 三级标题 H3",
		"",
		"#### 四级标题 H4",
		"",
		"> [!NOTE]",
		"> 这是一段重要提示，用来验证 GitHub Callout 与折行时竖条是否保留。",
		"",
		"> 普通引用段落，包含较长内容以触发自动换行，确保第二行仍然保留左侧引用竖线。",
		"",
		"- 一级列表项，包含足够长的中英文混排说明文字 Hello 这是紧随其后的中文段落，验证不会提前断行。",
		"  - 二级嵌套列表项",
		"    - 三级嵌套列表项",
		"",
		"- [x] 已完成任务，且折行后对齐任务文本开头",
		"- [ ] 待办任务项",
		"",
		"```go",
		"package main",
		"func greet(name string) string { return \"hi \" + name }",
		"```",
		"",
		"```sql",
		"SELECT id, name FROM users WHERE active = 1;",
		"```",
		"",
		"| 列名 | 说明 |",
		"| :--- | ---: |",
		"| Alpha | 第一行说明 |",
		"| Beta | 第二行说明 |",
		"",
		"---",
	}, "\n") + "\n"

	preset, _ := config.FindTheme("sunbook")
	resolved := resolveThemeStyle(preset.Theme, terminal.DefaultColors{})
	opts := markdownRenderOptions{
		Base:            resolved.base,
		Colors:          resolved.colors,
		Accent:          resolved.accent.GetForeground(),
		Syntax:          resolved.syntax,
		Font:            config.DefaultFontDisplay().Style,
		TerminalPalette: false,
		HighlightCode:   true,
	}

	doc := renderMarkdownDocument(source, 44, opts)
	var plainLines []string
	var allRoles markdownRole
	hasStyledGoCode := false
	hasStyledSQLCode := false
	hasTableHeaderRow := false
	hasTableAltRow := false
	hasCodeBlockRow := false
	for i, line := range doc.Lines {
		var sb strings.Builder
		for _, run := range line {
			sb.WriteString(run.Text)
			allRoles |= run.Role
			if run.Style != nil && run.Role&mdCodeBlock != 0 {
				if strings.Contains(run.Text, "package") || strings.Contains(run.Text, "func") {
					hasStyledGoCode = true
				}
				if strings.Contains(run.Text, "SELECT") || strings.Contains(run.Text, "FROM") {
					hasStyledSQLCode = true
				}
			}
		}
		textLine := sb.String()
		if text.Width(textLine, 4) > 44 {
			t.Fatalf("rendered line %d exceeds width 44 (%d): %q", i, text.Width(textLine, 4), textLine)
		}
		plainLines = append(plainLines, textLine)
		if i < len(doc.LineRoles) {
			if doc.LineRoles[i]&mdTableHeader != 0 {
				hasTableHeaderRow = true
			}
			if doc.LineRoles[i]&mdTableAltRow != 0 {
				hasTableAltRow = true
			}
			if doc.LineRoles[i]&mdCodeBlock != 0 {
				hasCodeBlockRow = true
			}
		}
	}
	joined := strings.Join(plainLines, "\n")

	// Heading hierarchy roles and full-width H1 heavy / H2 light rules.
	for _, wantRole := range []markdownRole{mdH1, mdH2, mdH3, mdH4, mdCalloutNote, mdQuoteBar, mdListMarker, mdTaskChecked, mdTaskUnchecked, mdCodeBorder, mdCodeLang, mdTableHeader, mdTableBorder, mdRule} {
		if allRoles&wantRole == 0 {
			t.Fatalf("missing expected semantic role %d in rendered markdown:\n%s", wantRole, joined)
		}
	}
	if !strings.Contains(joined, strings.Repeat("━", 44)) {
		t.Fatalf("H1 underline did not span full width:\n%s", joined)
	}
	if !strings.Contains(joined, "ℹ Note") {
		t.Fatalf("GitHub [!NOTE] callout header missing:\n%s", joined)
	}

	// Code blocks: framed card + Tree-sitter (Go) & Chroma (SQL) syntax highlighting.
	if !strings.Contains(joined, "╭─ go ") || !strings.Contains(joined, "╰───") {
		t.Fatalf("code block border frame missing:\n%s", joined)
	}
	if !hasCodeBlockRow || !hasStyledGoCode || !hasStyledSQLCode {
		t.Fatalf("syntax highlighting missing: codeRow=%v go=%v sql=%v", hasCodeBlockRow, hasStyledGoCode, hasStyledSQLCode)
	}

	// Nested bullets and deduplicated task checkboxes (never "• ☑" or "• ☐").
	if strings.Contains(joined, "• ☑") || strings.Contains(joined, "• ☐") {
		t.Fatalf("task checkbox rendered with redundant bullet:\n%s", joined)
	}
	for _, want := range []string{"• ", "◦ ", "▪ ", "☑ 已完成任务", "☐ 待办任务项"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing expected list/task marker %q:\n%s", want, joined)
		}
	}

	// Table header & column-aligned ─┼─ divider.
	if !hasTableHeaderRow || !hasTableAltRow || !strings.Contains(joined, "─┼─") {
		t.Fatalf("table header/alt/divider missing: header=%v alt=%v\n%s", hasTableHeaderRow, hasTableAltRow, joined)
	}

	// Blockquote wrapped continuation lines must retain the left bar "▎ ".
	quoteLines := 0
	for _, line := range plainLines {
		if strings.Contains(line, "普通引用") || strings.Contains(line, "第二行仍然") {
			quoteLines++
			if !strings.HasPrefix(line, "▎ ") {
				t.Fatalf("wrapped blockquote line lost left bar: %q", line)
			}
		}
	}
	if quoteLines < 2 {
		t.Fatalf("expected blockquote to wrap across >=2 lines, got %d:\n%s", quoteLines, joined)
	}

	// CJK kinsoku: wrapped lines should not start with a stray Chinese comma/period.
	for _, line := range plainLines {
		trimmed := strings.TrimLeft(line, " ▎│")
		if strings.HasPrefix(trimmed, "，") || strings.HasPrefix(trimmed, "。") {
			t.Fatalf("CJK kinsoku violation (punctuation at line start): %q", line)
		}
	}

	// Anchors must be strictly monotonic in SourcePos and non-decreasing in RenderLine.
	if len(doc.Anchors) < 5 {
		t.Fatalf("expected multiple AST anchors, got %d", len(doc.Anchors))
	}
	for i := 1; i < len(doc.Anchors); i++ {
		if doc.Anchors[i].SourcePos <= doc.Anchors[i-1].SourcePos || doc.Anchors[i].RenderLine < doc.Anchors[i-1].RenderLine {
			t.Fatalf("non-monotonic anchors at %d: %+v -> %+v", i, doc.Anchors[i-1], doc.Anchors[i])
		}
	}

	// Extreme narrow width=1 must never exceed width or panic even with code/callouts/tables.
	for _, w := range []int{1, 4, 8} {
		narrow := renderMarkdownDocument(source, w, opts)
		for i, line := range narrow.Lines {
			var sb strings.Builder
			for _, run := range line {
				sb.WriteString(run.Text)
			}
			if text.Width(sb.String(), 4) > w {
				t.Fatalf("narrow width %d exceeded on line %d: %q", w, i, sb.String())
			}
		}
	}

	// Theme switch must trigger re-render in split preview and terminal-default stays background-free.
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 110, Y: 30})
	a.screen.Sync()
	d := a.view().Doc
	d.Buffer = text.New(source)
	out := &pluginOutcome{name: "Markdown Tools", path: "demo.md", doc: d, buffer: d.Buffer, version: d.Buffer.Version,
		result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Text: source}}}
	a.openPluginSplit(out)
	renderLivePreview(t, a)
	p := a.pluginPreview()
	seqBefore := p.RenderThemeSeq
	termPreset, _ := config.FindTheme("terminal-default")
	a.applyTheme(termPreset.Theme)
	a.draw()
	waitPluginUI(t, a, func() bool { a.draw(); return !p.Rendering && p.RenderThemeSeq == a.themeSeq })
	if p.RenderThemeSeq == seqBefore {
		t.Fatal("switching theme did not trigger Markdown preview re-render")
	}
	for y := p.Rect.Y; y < p.Rect.Y+p.Rect.H; y++ {
		for x := p.Rect.X; x < p.Rect.X+p.Rect.W; x++ {
			_, st, _ := a.screen.Get(x, y)
			if st.GetBackground() != tcell.ColorDefault {
				t.Fatalf("terminal-default leaked background color at (%d,%d): %v", x, y, st.GetBackground())
			}
		}
	}
}

func TestMarkdownPreviewSyncScrollOpenAlignsViewportWhenCursorAtTop(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 30})
	a.screen.Sync()

	var sb strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&sb, "## Section %d\n\nBody paragraph for section %d.\n\n", i, i)
	}
	source := sb.String()
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "viewport.md")
	d.Buffer = text.New(source)

	// Scroll editor viewport to line 80 while keeping cursor at byte 0 (line 0).
	a.view().Set(0, false)
	a.view().Top = 80
	out := &pluginOutcome{
		name: "Markdown Tools", path: d.Path, doc: d, buffer: d.Buffer, version: d.Buffer.Version,
		result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Text: source}},
	}
	a.openPluginSplit(out)
	renderLivePreview(t, a)
	p := a.pluginPreview()
	if p == nil {
		t.Fatal("preview failed to open")
	}
	expectedTop := mapSourcePosToRender(p.Anchors, 80)
	maxTop := max(0, len(p.Rendered)-max(1, p.Rect.H))
	expectedTop = max(0, min(expectedTop, maxTop))
	if p.Top == 0 || p.Top != expectedTop {
		t.Fatalf("opening preview did not align to editor viewport when cursor was at top: got p.Top=%d want=%d (cursor head=%d)", p.Top, expectedTop, a.view().Head())
	}

	// Resizing the terminal while cursor is still off-screen at line 0 must keep viewport alignment.
	mt.SetSize(vt.Coord{X: 100, Y: 28})
	a.screen.Sync()
	renderLivePreview(t, a)
	expectedAfterResize := max(0, min(mapSourcePosToRender(p.Anchors, 80), max(0, len(p.Rendered)-max(1, p.Rect.H))))
	if p.Top == 0 || p.Top != expectedAfterResize {
		t.Fatalf("resize snapped preview to off-screen cursor: got p.Top=%d want=%d", p.Top, expectedAfterResize)
	}

	// Keyboard movement (Down -> reveal line 1) SHOULD follow the cursor back near the top.
	a.focus = "editor"
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	if p.Top > 3 || p.Top >= expectedAfterResize {
		t.Fatalf("keyboard cursor move did not follow cursor near top: got p.Top=%d (was %d)", p.Top, expectedAfterResize)
	}
	a.key(tcell.NewEventKey(tcell.KeyUp, "", 0))
	if p.Top != 0 {
		t.Fatalf("keyboard cursor move to line 0 did not follow cursor to top: got p.Top=%d", p.Top)
	}
}

func TestMarkdownPreviewSyncScrollWordWrapIntraLineBidirectional(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 100, Y: 22})
	a.screen.Sync()
	a.cfg.WordWrap = "on"

	var para strings.Builder
	for i := 1; i <= 240; i++ {
		fmt.Fprintf(&para, "segment%03d ", i)
	}
	source := strings.TrimSpace(para.String())
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "single_long_line.md")
	d.Buffer = text.New(source)
	out := &pluginOutcome{
		name: "Markdown Tools", path: d.Path, doc: d, buffer: d.Buffer, version: d.Buffer.Version,
		result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Text: source}},
	}
	a.openPluginSplit(out)
	renderLivePreview(t, a)
	p := a.pluginPreview()
	if p == nil {
		t.Fatal("preview failed to open")
	}
	subCount := a.editorLineSubRowCount(a.view(), 0)
	maxRenderTop := max(0, len(p.Rendered)-max(1, p.Rect.H))
	if subCount < 40 || maxRenderTop < 30 {
		t.Fatalf("expected long wrapped single line, got subCount=%d maxRenderTop=%d", subCount, maxRenderTop)
	}

	// Scroll left editor down 7 visual rows on the single wrapped paragraph:
	// right preview must move proportionally rather than jumping to the bottom.
	cfg := a.displayConfigForPane(a.activeEditorPane(), a.view())
	a.view().Top, a.view().TopSubRow = editor.ScrollByDisplayRows(d.Buffer, a.view().Top, a.view().TopSubRow, 7, cfg)
	a.syncMarkdownPreviewFromEditor(p, false)
	a.draw()
	if a.view().Top != 0 || a.view().TopSubRow != 7 {
		t.Fatalf("expected editor at (0,7), got (%d,%d)", a.view().Top, a.view().TopSubRow)
	}
	if p.Top <= 0 || p.Top >= maxRenderTop/2 {
		t.Fatalf("scrolling 7 wrapped visual rows jumped preview out of proportional range: p.Top=%d maxRenderTop=%d", p.Top, maxRenderTop)
	}
	midPreviewTop := p.Top

	// Also verify left mouse wheel advances smoothly without jumping to bottom.
	a.mouse(tcell.NewEventMouse(p.SourceRect.X+2, p.SourceRect.Y+2, tcell.WheelDown, 0))
	a.draw()
	if a.view().Top != 0 || a.view().TopSubRow <= 7 || p.Top <= midPreviewTop || p.Top >= maxRenderTop {
		t.Fatalf("left wheel on wrapped line failed proportional sync: editor=(%d,%d) p.Top=%d prev=%d max=%d",
			a.view().Top, a.view().TopSubRow, p.Top, midPreviewTop, maxRenderTop)
	}
	afterWheelSub := a.view().TopSubRow
	afterWheelPreview := p.Top

	// Pressing PgDn on right preview must advance left TopSubRow rather than resetting to 0.
	a.focus = "markdown"
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyPgDn, "", 0), "pagedown")
	if p.Top <= afterWheelPreview {
		t.Fatalf("right PgDn did not scroll preview: before=%d after=%d", afterWheelPreview, p.Top)
	}
	if a.view().Top != 0 || a.view().TopSubRow <= afterWheelSub {
		t.Fatalf("right PgDn reset or failed to advance wrapped TopSubRow: got (%d,%d) want sub>%d", a.view().Top, a.view().TopSubRow, afterWheelSub)
	}
	afterPgDnSub := a.view().TopSubRow

	// Pressing PgUp on right preview smoothly restores an earlier TopSubRow.
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyPgUp, "", 0), "pageup")
	if a.view().Top != 0 || a.view().TopSubRow >= afterPgDnSub || a.view().TopSubRow == 0 {
		t.Fatalf("right PgUp did not scroll wrapped TopSubRow smoothly upward: before=%d after=%d", afterPgDnSub, a.view().TopSubRow)
	}
}

func TestMarkdownPreviewSyncScrollPausesReverseSyncOnStaleRender(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 30})
	a.screen.Sync()

	var sb strings.Builder
	for i := 1; i <= 250; i++ {
		fmt.Fprintf(&sb, "## Heading %d\n\nParagraph %d body text.\n\n", i, i)
	}
	source := sb.String()
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "large.md")
	d.Buffer = text.New(source)
	out := &pluginOutcome{
		name: "Markdown Tools", path: d.Path, doc: d, buffer: d.Buffer, version: d.Buffer.Version,
		result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Text: source}},
	}
	a.openPluginSplit(out)
	renderLivePreview(t, a)
	p := a.pluginPreview()
	if p == nil {
		t.Fatal("preview failed to open")
	}

	// Simulate inserting lines at the top of the document while the editor viewport
	// is at line 650 and the preview has not re-rendered the new version yet.
	prefix := strings.Repeat("Inserted line at top\n", 40)
	d.Buffer.Apply([]text.Edit{{Start: 0, End: 0, Text: prefix}}, nil, nil)
	a.changed(d) // schedules 100ms debounce so p.RenderedVersion != d.Buffer.Version
	a.view().Top = 650
	a.view().TopSubRow = 0

	// Pressing PgDn on the stale preview must NOT jump the editor away from line 650.
	a.focus = "markdown"
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyPgDn, "", 0), "pagedown")
	if a.view().Top != 650 {
		t.Fatalf("reverse sync used stale anchors during debounce: editor jumped from 650 to %d", a.view().Top)
	}

	// Also verify reverse sync stays paused while a re-render is actively in-flight.
	p.Rendering = true
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyPgDn, "", 0), "pagedown")
	if a.view().Top != 650 {
		t.Fatalf("reverse sync ran while render was in-flight: editor jumped from 650 to %d", a.view().Top)
	}
	p.Rendering = false

	// Once the fresh render completes for the updated buffer, reverse sync resumes normally.
	renderLivePreview(t, a)
	if a.view().Top != 650 {
		t.Fatalf("completing render after right scroll unexpectedly moved editor: got %d", a.view().Top)
	}
	beforeTop := a.view().Top
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyPgDn, "", 0), "pagedown")
	if a.view().Top == beforeTop {
		t.Fatalf("reverse sync did not resume after fresh anchors settled: p.Top=%d v.Top=%d", p.Top, a.view().Top)
	}
}

func TestMarkdownPreviewSyncScrollSkipsOmittedFrontMatterOnReverseScroll(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 120, Y: 30})
	a.screen.Sync()

	var sb strings.Builder
	sb.WriteString("---\n")
	for i := 1; i <= 61; i++ {
		fmt.Fprintf(&sb, "meta_%02d: value_%02d\n", i, i)
	}
	sb.WriteString("---\n")
	// 0-based line 63 is the first visible body line ("# Body Start").
	sb.WriteString("# Body Start\n\nFirst body paragraph.\n\n")
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&sb, "## Section %d\n\nParagraph %d text.\n\n", i, i)
	}
	source := sb.String()
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "frontmatter.md")
	d.Buffer = text.New(source)
	if got := d.Buffer.Line(63); got != "# Body Start" {
		t.Fatalf("expected body heading at 0-based line 63, got %q", got)
	}

	out := &pluginOutcome{
		name: "Markdown Tools", path: d.Path, doc: d, buffer: d.Buffer, version: d.Buffer.Version,
		result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Text: source}},
	}
	a.openPluginSplit(out)
	renderLivePreview(t, a)
	p := a.pluginPreview()
	if p == nil || p.Top != 0 || a.view().Top != 0 {
		t.Fatalf("unexpected initial state: p=%v v.Top=%d", p, a.view().Top)
	}

	// Pressing Down once in preview must skip the 63-line omitted YAML front matter
	// instead of interpolating into line ~21.
	a.focus = "markdown"
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyDown, "", 0), "down")
	if p.Top != 1 {
		t.Fatalf("expected preview top 1 after single Down, got %d", p.Top)
	}
	if a.view().Top < 63 {
		t.Fatalf("reverse scroll fell into omitted YAML front matter: v.Top=%d (body starts at 63)", a.view().Top)
	}

	// Pressing Up back to preview line 0 returns editor cleanly to line 0.
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyUp, "", 0), "up")
	if p.Top != 0 || a.view().Top != 0 {
		t.Fatalf("scrolling back to preview top did not restore editor top: p.Top=%d v.Top=%d", p.Top, a.view().Top)
	}

	// Direct anchor plateau check: mid-document omitted HTML block plateau must
	// also interpolate from the last source anchor on the plateau when stepping past it.
	plateauAnchors := []markdownAnchor{
		{SourcePos: 0, RenderLine: 0},
		{SourcePos: 10, RenderLine: 5},
		{SourcePos: 50, RenderLine: 5},
		{SourcePos: 52, RenderLine: 8},
	}
	if got := mapRenderLineToSourcePos(plateauAnchors, 6); got < 50 || got > 52 {
		t.Fatalf("mid-doc plateau reverse interpolation fell into omitted range: got %.2f want in [50,52]", got)
	}
}

func TestMarkdownPreviewSyncScrollPreservesAlignmentOnNarrowResizeWhenPreviewFocused(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 140, Y: 30})
	a.screen.Sync()

	var sb strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&sb, "## Section %d\n\nThis is a moderately long paragraph for section %d with enough prose to wrap across significantly more visual rows when the terminal narrows from 140 columns down to 75 columns.\n\n", i, i)
	}
	source := sb.String()
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "resize.md")
	d.Buffer = text.New(source)
	out := &pluginOutcome{
		name: "Markdown Tools", path: d.Path, doc: d, buffer: d.Buffer, version: d.Buffer.Version,
		result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Text: source}},
	}
	a.openPluginSplit(out)
	renderLivePreview(t, a)
	p := a.pluginPreview()
	if p == nil {
		t.Fatal("preview failed to open")
	}

	// Focus right preview and page down several times so both panes are mid-document.
	a.focus = "markdown"
	for range 4 {
		a.pluginSplitKey(tcell.NewEventKey(tcell.KeyPgDn, "", 0), "pagedown")
	}
	if p.Top == 0 || a.view().Top < 30 {
		t.Fatalf("expected mid-document scroll before resize: p.Top=%d v.Top=%d", p.Top, a.view().Top)
	}
	editorTopBefore := a.view().Top
	previewTopBefore := p.Top

	// Shrink terminal from 140 cols to 75 cols while preview still holds keyboard focus.
	mt.SetSize(vt.Coord{X: 75, Y: 30})
	a.screen.Sync()
	renderLivePreview(t, a)

	if a.view().Top != editorTopBefore {
		t.Fatalf("resize while preview focused unexpectedly moved editor: before=%d after=%d", editorTopBefore, a.view().Top)
	}
	if p.Top <= previewTopBefore {
		t.Fatalf("narrowing terminal did not advance preview visual line to preserve content: before=%d after=%d", previewTopBefore, p.Top)
	}
	mappedAfterNarrow := mapRenderLineToSourcePos(p.Anchors, p.Top)
	diff := mappedAfterNarrow - float64(editorTopBefore)
	if diff < -3 || diff > 3 {
		t.Fatalf("preview drifted away from editor after narrowing while preview focused: editorTop=%d mapped=%.2f p.Top=%d", editorTopBefore, mappedAfterNarrow, p.Top)
	}

	// Widening back from 75 cols to 140 cols while preview still holds focus restores alignment.
	previewTopNarrow := p.Top
	mt.SetSize(vt.Coord{X: 140, Y: 30})
	a.screen.Sync()
	renderLivePreview(t, a)
	if p.Top >= previewTopNarrow {
		t.Fatalf("widening terminal did not reduce preview visual line to preserve content: narrow=%d wide=%d", previewTopNarrow, p.Top)
	}
	mappedAfterWide := mapRenderLineToSourcePos(p.Anchors, p.Top)
	diffWide := mappedAfterWide - float64(editorTopBefore)
	if diffWide < -3 || diffWide > 3 {
		t.Fatalf("preview drifted away from editor after widening while preview focused: editorTop=%d mapped=%.2f p.Top=%d", editorTopBefore, mappedAfterWide, p.Top)
	}
}

func TestMarkdownPreviewSyncScrollPreservesPreviewScrollDuringResize(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 140, Y: 30})
	a.screen.Sync()

	var sb strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&sb, "## Section %d\n\nThis is a moderately long paragraph for section %d with enough prose to wrap across significantly more visual rows when the terminal narrows from 140 columns down to 75 columns.\n\n", i, i)
	}
	source := sb.String()
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "resize_scroll.md")
	d.Buffer = text.New(source)
	out := &pluginOutcome{
		name: "Markdown Tools", path: d.Path, doc: d, buffer: d.Buffer, version: d.Buffer.Version,
		result: plugin.Result{Preview: &plugin.Preview{Kind: "markdown", Text: source}},
	}
	a.openPluginSplit(out)
	renderLivePreview(t, a)
	p := a.pluginPreview()
	if p == nil {
		t.Fatal("preview failed to open")
	}

	// Focus right preview and page down to mid-document (~line 44).
	a.focus = "markdown"
	for range 4 {
		a.pluginSplitKey(tcell.NewEventKey(tcell.KeyPgDn, "", 0), "pagedown")
	}
	editorTopBefore := a.view().Top
	previewTopBefore := p.Top
	if editorTopBefore < 30 || previewTopBefore < 50 {
		t.Fatalf("expected mid-document position before resize: editorTop=%d p.Top=%d", editorTopBefore, previewTopBefore)
	}

	// Narrow terminal from 140 to 75 cols and kick off the background re-layout,
	// then inject preview scroll events BEFORE the new layout finishes.
	mt.SetSize(vt.Coord{X: 75, Y: 30})
	a.screen.Sync()
	a.draw() // initiates width-75 layout (p.Rendering == true while old anchors remain valid)
	if !p.Rendering {
		t.Fatal("expected width-75 re-layout to be in-flight after draw")
	}

	// Scroll down 3 rows in preview while re-layout is still in-flight (not yet settled).
	expectedSourceAfterScroll := mapRenderLineToSourcePos(p.Anchors, previewTopBefore+3)
	for range 3 {
		a.pluginSplitKey(tcell.NewEventKey(tcell.KeyDown, "", 0), "down")
	}
	if p.SyncPending != previewSyncRestore || !p.RestoreSyncEditor {
		t.Fatalf("in-flight preview scroll did not preserve restore state: pending=%q syncEditor=%v", p.SyncPending, p.RestoreSyncEditor)
	}

	// Now let the width-75 layout settle. Both preview AND editor must reflect the
	// scrolled target (~expectedSourceAfterScroll) rather than keeping old visual row ~22.
	waitPluginUI(t, a, func() bool {
		a.draw()
		return !p.Rendering && p.RenderWidth == max(1, p.Rect.W-3) && p.SyncPending == previewSyncNone
	})
	a.draw()

	if p.Top <= previewTopBefore+3 {
		t.Fatalf("narrowed preview kept old visual row instead of restoring scrolled source position: old=%d got=%d", previewTopBefore+3, p.Top)
	}
	mappedAfter := mapRenderLineToSourcePos(p.Anchors, p.Top)
	if diff := mappedAfter - expectedSourceAfterScroll; diff < -2.5 || diff > 2.5 {
		t.Fatalf("narrowed preview drifted from scrolled source position: want=%.2f got=%.2f (p.Top=%d)", expectedSourceAfterScroll, mappedAfter, p.Top)
	}
	if a.view().Top <= editorTopBefore {
		t.Fatalf("editor did not sync forward to the preview scroll made during resize: before=%d after=%d want~%.0f", editorTopBefore, a.view().Top, expectedSourceAfterScroll)
	}
	if diffEd := float64(a.view().Top) - expectedSourceAfterScroll; diffEd < -3 || diffEd > 3 {
		t.Fatalf("editor synced to wrong source line after resize scroll: v.Top=%d want~%.2f", a.view().Top, expectedSourceAfterScroll)
	}
}
