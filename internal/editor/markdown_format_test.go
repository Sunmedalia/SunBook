package editor

import (
	"strings"
	"testing"
)

func TestFormatMarkdownHeadingsListsTasksAndHardBreaks(t *testing.T) {
	src := "\n\n#   Title  ###\nBody  \nMore   \t \n\n\n* item 1\n  + nested item\n- [X] done task\n1. [X] ordered done\n***\n---\n___\n\n\n"
	want := strings.Join([]string{
		"# Title",
		"",
		"Body  ",
		"More",
		"",
		"- item 1",
		"  - nested item",
		"- [x] done task",
		"1. [x] ordered done",
		"***",
		"---",
		"___",
	}, "\n") + "\n"

	got, err := FormatMarkdown(src)
	if err != nil {
		t.Fatalf("FormatMarkdown failed: %v", err)
	}
	if got != want {
		t.Fatalf("FormatMarkdown mismatch:\ngot:\n%q\nwant:\n%q", got, want)
	}

	// Formatting is strictly idempotent.
	again, err := FormatMarkdown(got)
	if err != nil {
		t.Fatalf("second FormatMarkdown failed: %v", err)
	}
	if again != got {
		t.Fatalf("FormatMarkdown not idempotent:\nfirst:\n%q\nsecond:\n%q", got, again)
	}

	// Empty ATX heading drops trailing whitespace cleanly.
	emptyHeading, err := FormatMarkdown("#   \n")
	if err != nil {
		t.Fatalf("empty heading FormatMarkdown failed: %v", err)
	}
	if emptyHeading != "#\n" {
		t.Fatalf("empty heading = %q, want %q", emptyHeading, "#\n")
	}
	if emptyAgain, err := FormatMarkdown(emptyHeading); err != nil || emptyAgain != emptyHeading {
		t.Fatalf("empty heading not idempotent: (%q, %v)", emptyAgain, err)
	}
}

func TestFormatMarkdownTablesUnicodeAndEscapedPipes(t *testing.T) {
	src := strings.Join([]string{
		"| Name | 备注 | Align | Badge |",
		"| :--- | :---: | ---: | --- |",
		`| a\|b | 中文 | 12 | 👩‍💻 |`,
		"| longname | ok | 99 | x |",
		"",
		"  | Indented | V |",
		"  | --- | --- |",
		"  | a | b |",
		"",
		"| " + strings.Repeat("wide_", 30) + " | B |",
		"| --- | --- |",
		"| val | 1 |",
	}, "\n") + "\n"

	got, err := FormatMarkdown(src)
	if err != nil {
		t.Fatalf("FormatMarkdown failed: %v", err)
	}
	wantRows := []string{
		"| Name     | 备注  | Align | Badge |",
		"| :------- | :---: | ----: | ----- |",
		`| a\|b     | 中文  | 12    | 👩‍💻    |`,
		"| longname | ok    | 99    | x     |",
		"  | Indented | V   |",
		"  | -------- | --- |",
		"  | a        | b   |",
	}
	for _, want := range wantRows {
		if !strings.Contains(got, want) {
			t.Fatalf("formatted table missing %q in:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "| "+strings.Repeat("wide_", 30)+" | B |") {
		t.Fatalf("expected >120 col table to be preserved verbatim:\n%s", got)
	}
}

func TestFormatMarkdownProtectedBlocksAndErrors(t *testing.T) {
	// Valid empty string -> empty string.
	if got, err := FormatMarkdown(""); err != nil || got != "" {
		t.Fatalf("empty input = (%q, %v), want (%q, nil)", got, err, "")
	}

	// Protected constructs: BOM YAML front matter, fenced code blocks (including inside lists),
	// indented code blocks, raw HTML, block HTML, single & multiline HTML comments, TOC markers.
	src := strings.Join([]string{
		"\ufeff---",
		"title:   Keep  ",
		"...",
		"",
		"<!-- sunbook:toc -->",
		"- [Keep](#keep)",
		"<!-- /sunbook:toc -->",
		"",
		"```go",
		"*   keep_code   ",
		"```",
		"",
		"- list item",
		"  ~~~bash",
		"  + keep_nested_fence",
		"  ~~~",
		"",
		"    + indented_code_verbatim",
		"",
		"<pre>",
		"*   raw_html_keep",
		"</PRE>",
		"",
		"<div class=\"note\">",
		"*   block_html_keep",
		"",
		"<!-- inline comment  * keep -->",
		"<!--",
		"*   multiline_comment_keep",
		"-->",
		"* normalized bullet",
	}, "\n") + "\n"

	got, err := FormatMarkdown(src)
	if err != nil {
		t.Fatalf("FormatMarkdown protected doc failed: %v", err)
	}
	for _, preserved := range []string{
		"\ufeff---\ntitle:   Keep  \n...",
		"*   keep_code   ",
		"  + keep_nested_fence",
		"    + indented_code_verbatim",
		"*   raw_html_keep",
		"*   block_html_keep",
		"<!-- inline comment  * keep -->",
		"*   multiline_comment_keep",
		"- normalized bullet",
	} {
		if !strings.Contains(got, preserved) {
			t.Fatalf("expected %q to be preserved/formatted in:\n%s", preserved, got)
		}
	}

	// CRLF roundtrip preservation.
	crlfSrc := "# Title ###\r\n* item\r\n"
	crlfGot, err := FormatMarkdown(crlfSrc)
	if err != nil {
		t.Fatalf("CRLF FormatMarkdown failed: %v", err)
	}
	if crlfGot != "# Title\r\n\r\n- item\r\n" {
		t.Fatalf("CRLF output = %q", crlfGot)
	}

	// Error cases.
	if _, err := FormatMarkdown("---\ntitle: unclosed\n"); err == nil || !strings.Contains(err.Error(), "YAML front matter") {
		t.Fatalf("expected unclosed YAML front matter error, got %v", err)
	}
	if _, err := FormatMarkdown("# Draft\n```go\nfunc main() {}\n"); err == nil || !strings.Contains(err.Error(), "fenced code block") {
		t.Fatalf("expected unclosed fence error, got %v", err)
	}
	if _, err := FormatMarkdown(strings.Repeat("a", MaxMarkdownFormatBytes+1)); err == nil {
		t.Fatalf("expected error above %d bytes", MaxMarkdownFormatBytes)
	}
}

func BenchmarkFormatMarkdown(b *testing.B) {
	unit := strings.Join([]string{
		"## Heading ###",
		"* bullet one",
		"- [X] task item",
		"| Name | Value | Note |",
		"| --- | ---: | :---: |",
		"| alpha | 123 | 中文 |",
		"```go",
		"func f() {}",
		"```",
		"",
	}, "\n") + "\n"
	src := strings.Repeat(unit, 150) // ~20 KiB
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out, err := FormatMarkdown(src)
		if err != nil || len(out) == 0 {
			b.Fatal(err)
		}
	}
}
