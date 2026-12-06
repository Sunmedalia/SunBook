package config

import (
	"path/filepath"
	"testing"
)

func TestResolveEditorConfigHierarchyGlobsAndUnset(t *testing.T) {
	files := map[string]string{
		"/repo/.editorconfig": "\xef\xbb\xbfroot = true\r\n" +
			"[*]\r\n" +
			"indent_style = space\r\n" +
			"indent_size = 4\r\n" +
			"end_of_line = lf\r\n" +
			"charset = utf-8\r\n" +
			"trim_trailing_whitespace = true\r\n" +
			"insert_final_newline = true\r\n" +
			"[*.{ts,tsx}]\r\n" +
			"indent_size = 2\r\n" +
			"[Makefile]\r\n" +
			"indent_style = tab\r\n" +
			"indent_size = tab\r\n" +
			"tab_width = 8\r\n" +
			"[*.md]\r\n" +
			"trim_trailing_whitespace = false\r\n" +
			"[src/**/gen-{1..3}.go]\r\n" +
			"indent_style = tab\r\n" +
			"tab_width = 4\r\n",
		"/repo/sub/.editorconfig": "[*.ts]\n" +
			"indent_size = 3\n" +
			"end_of_line = crlf\n" +
			"insert_final_newline = unset\n",
		// Above root = true: must NOT be read!
		"/.editorconfig": "[*]\nindent_size = 9\n",
	}
	read := func(p string) ([]byte, bool) {
		v, ok := files[filepath.ToSlash(filepath.Clean(p))]
		return []byte(v), ok
	}

	// Regular Go file inherits root [*].
	pGo := ResolveEditorConfig("/repo/main.go", "", read)
	if !pGo.Matched || pGo.IndentStyle != "space" || pGo.IndentSize != 4 || pGo.TabWidth != 4 || pGo.EndOfLine != "lf" ||
		pGo.TrimTrailingWhitespace == nil || !*pGo.TrimTrailingWhitespace ||
		pGo.InsertFinalNewline == nil || !*pGo.InsertFinalNewline {
		t.Fatalf("unexpected Go props: %+v", pGo)
	}

	// Nested sub/app.ts merges root [*], root [*.{ts,tsx}], and sub [*.ts] including unset.
	pTS := ResolveEditorConfig("/repo/sub/app.ts", "", read)
	if !pTS.Matched || pTS.IndentSize != 3 || pTS.TabWidth != 3 || pTS.EndOfLine != "crlf" || pTS.InsertFinalNewline != nil {
		t.Fatalf("unexpected sub TS props: %+v", pTS)
	}

	// Makefile uses indent_style=tab, indent_size=tab -> inherits tab_width=8.
	pMake := ResolveEditorConfig("/repo/sub/Makefile", "", read)
	if pMake.IndentStyle != "tab" || pMake.TabWidth != 8 || pMake.IndentSize != 8 {
		t.Fatalf("unexpected Makefile props: %+v", pMake)
	}

	// Markdown overrides trim_trailing_whitespace=false.
	pMD := ResolveEditorConfig("/repo/README.md", "", read)
	if pMD.TrimTrailingWhitespace == nil || *pMD.TrimTrailingWhitespace {
		t.Fatalf("expected trim_trailing_whitespace=false for md: %+v", pMD)
	}

	// Double-star + numeric brace range `{1..3}`.
	pGen2 := ResolveEditorConfig("/repo/src/pkg/gen-2.go", "", read)
	if pGen2.IndentStyle != "tab" || pGen2.TabWidth != 4 {
		t.Fatalf("expected ** + {1..3} match for gen-2.go: %+v", pGen2)
	}
	pGen5 := ResolveEditorConfig("/repo/src/pkg/gen-5.go", "", read)
	if pGen5.IndentStyle != "space" {
		t.Fatalf("gen-5.go should not match {1..3}, got %+v", pGen5)
	}
}
