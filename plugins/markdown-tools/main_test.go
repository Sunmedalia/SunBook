package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

func runMD(t *testing.T, p *sunbookplugin.Plugin, cmd string, doc *sunbookplugin.Document) (sunbookplugin.Result, *sunbookplugin.Error) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"command": cmd, "document": doc})
	res, err := p.Dispatch("execute", raw)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	return res.(sunbookplugin.Result), nil
}

func applyEdits(src string, edits []sunbookplugin.Edit) string {
	out := src
	for i := len(edits) - 1; i >= 0; i-- {
		e := edits[i]
		out = out[:e.Start] + e.Text + out[e.End:]
	}
	return out
}

func TestMarkdownFormatPreviewTablesAndProtection(t *testing.T) {
	p := newPlugin()
	initRaw, _ := json.Marshal(map[string]any{"protocolVersion": 1, "capabilities": []string{"preview.markdown"}})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatal(err)
	}

	src := "# Title ###\nBody  \n* item\n- [X] done\n\n| Name | 备注 |\n| --- | ---: |\n| a\\|b | 中文 |\n\n```go\n*   keep_code\n```\n"
	res, err := runMD(t, p, "format-preview", &sunbookplugin.Document{Text: src})
	if err != nil {
		t.Fatalf("format-preview failed: %v", err)
	}
	if res.Preview == nil || res.Preview.Kind != "markdown" || len(res.Edits) != 1 {
		t.Fatalf("unexpected format result: %+v", res)
	}
	got := res.Preview.Text
	for _, want := range []string{"# Title\n\nBody  \n", "- item\n", "- [x] done\n", "*   keep_code", `| a\|b | 中文 |`} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatted output missing %q:\n%s", want, got)
		}
	}

	// Unclosed fence should still return live preview without edits.
	unclosed := "# Draft\n```go\nfunc main() {}\n"
	res, err = runMD(t, p, "format-preview", &sunbookplugin.Document{Text: unclosed})
	if err != nil || res.Preview == nil || len(res.Edits) != 0 || !strings.Contains(res.Message, "Close the fenced code block") {
		t.Fatalf("unexpected unclosed-fence result: %+v err=%v", res, err)
	}
}

func TestMarkdownTOCAndTasksWithUnicodeOffsets(t *testing.T) {
	p := newPlugin()
	initRaw, _ := json.Marshal(map[string]any{"protocolVersion": 1, "capabilities": []string{"preview.markdown"}})
	_, _ = p.Dispatch("initialize", initRaw)

	docText := "# 主标题\n\n## 第一节\n- [ ] 写代码\n- [X] 写测试\n<!-- 注释 -->\n## 第一节\n"
	tocRes, err := runMD(t, p, "update-toc", &sunbookplugin.Document{Text: docText})
	if err != nil || len(tocRes.Edits) != 1 {
		t.Fatalf("update-toc failed: %+v err=%v", tocRes, err)
	}
	updated := applyEdits(docText, tocRes.Edits)
	if !strings.Contains(updated, "- [第一节](#第一节)") || !strings.Contains(updated, "- [第一节](#第一节-1)") {
		t.Fatalf("unexpected TOC content:\n%s", updated)
	}

	// Second run on updated doc should report already up to date.
	again, err := runMD(t, p, "update-toc", &sunbookplugin.Document{Text: updated})
	if err != nil || len(again.Edits) != 0 || !strings.Contains(again.Message, "already up to date") {
		t.Fatalf("expected idempotent TOC update, got %+v err=%v", again, err)
	}

	sumRes, err := runMD(t, p, "task-summary", &sunbookplugin.Document{Text: docText})
	if err != nil || !strings.Contains(sumRes.Body, "Completed: 1/2 (50%)") || !strings.Contains(sumRes.Body, "写代码") {
		t.Fatalf("unexpected task-summary: %+v err=%v", sumRes, err)
	}

	// Toggle both task lines via UTF-8 byte selection.
	taskStart := strings.Index(docText, "- [ ]")
	taskEnd := strings.Index(docText, "写测试") + len("写测试")
	togRes, err := runMD(t, p, "toggle-tasks", &sunbookplugin.Document{
		Text:       docText,
		Selections: []sunbookplugin.Position{{Anchor: taskEnd, Head: taskStart}},
	})
	if err != nil || len(togRes.Edits) != 2 {
		t.Fatalf("toggle-tasks failed: %+v err=%v", togRes, err)
	}
	toggled := applyEdits(docText, togRes.Edits)
	if !strings.Contains(toggled, "- [x] 写代码") || !strings.Contains(toggled, "- [ ] 写测试") {
		t.Fatalf("unexpected toggled tasks:\n%s", toggled)
	}
}
