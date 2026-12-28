package syntax

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alecthomas/chroma/v2"
	"sunbook/internal/text"
)

func TestAllRegisteredGrammarsAndQueriesCompile(t *testing.T) {
	for _, spec := range allSpecs {
		t.Run(spec.name, func(t *testing.T) {
			lang, q := spec.compiled()
			if lang == nil {
				t.Fatalf("grammar %s failed to load", spec.name)
			}
			if q == nil {
				t.Fatalf("highlight query for %s failed to compile", spec.name)
			}
		})
	}
}

func TestIncrementalParseViewportQueryAndFolds(t *testing.T) {
	src := "package main\n\n// greeting\nfunc hello(name string) string {\n\treturn \"hi\\n\" + name\n}\n"
	b := text.New(src)
	doc := Open("main.go", []byte(src))
	if doc == nil {
		t.Fatal("Open returned nil for main.go")
	}
	defer doc.Close()

	spans := doc.HighlightAll()
	if len(spans) == 0 {
		t.Fatal("expected non-empty spans")
	}
	// Verify strictly sorted and non-overlapping.
	for i := 1; i < len(spans); i++ {
		if spans[i].Start < spans[i-1].End {
			t.Fatalf("overlapping spans: %+v vs %+v", spans[i-1], spans[i])
		}
	}
	// Verify "package" is Keyword and comment is Comment and "\n" escape inside string wins over string.
	foundPkg, foundComment, foundEscape := false, false, false
	for _, sp := range spans {
		tok := src[sp.Start:sp.End]
		if tok == "package" && sp.Token == chroma.Keyword {
			foundPkg = true
		}
		if tok == "// greeting" && sp.Token == chroma.Comment {
			foundComment = true
		}
		if tok == `\n` && sp.Token == chroma.LiteralStringEscape {
			foundEscape = true
		}
	}
	if !foundPkg || !foundComment || !foundEscape {
		t.Fatalf("missing expected tokens: pkg=%v comment=%v escape=%v spans=%+v", foundPkg, foundComment, foundEscape, spans)
	}

	// Incremental edit: insert a new line comment at top.
	if !b.Apply([]text.Edit{{Start: 0, End: 0, Text: "// top\n"}}, nil, nil) {
		t.Fatal("apply edit")
	}
	edits, ok := InputEdits(b)
	if !ok {
		t.Fatal("InputEdits failed")
	}
	nextSrc := b.String()
	if !doc.Update(edits, []byte(nextSrc)) {
		t.Fatal("incremental Update failed")
	}
	// Viewport-only query covering line 0..1.
	vp := doc.HighlightRange(0, b.LineEnd(1))
	if len(vp) == 0 || nextSrc[vp[0].Start:vp[0].End] != "// top" || vp[0].Token != chroma.Comment {
		t.Fatalf("unexpected viewport spans after incremental edit: %+v", vp)
	}

	// Fold extraction must find func hello block (lines 4..6 after insert).
	folds := doc.FoldRanges()
	foundFold := false
	for _, f := range folds {
		if f.StartLine == 4 && f.EndLine == 6 {
			foundFold = true
		}
	}
	if !foundFold {
		t.Fatalf("expected fold range (4..6), got %+v", folds)
	}
}

func TestPatternPrecedenceAcrossGoPythonAndRust(t *testing.T) {
	tokenAt := func(t *testing.T, path, src, needle string) chroma.TokenType {
		t.Helper()
		spans, handled := HighlightSource(path, []byte(src))
		if !handled {
			t.Fatalf("HighlightSource did not handle %s", path)
		}
		idx := strings.Index(src, needle)
		if idx < 0 {
			t.Fatalf("needle %q not found in %s", needle, src)
		}
		for _, sp := range spans {
			if sp.Start <= idx && idx < sp.End {
				return sp.Token
			}
		}
		t.Fatalf("no span covers %q in %s (spans=%+v)", needle, path, spans)
		return chroma.None
	}

	// Go: function & method captures beat @variable / @property, and brackets are Punctuation.
	goSrc := "package main\ntype T struct{ F int }\nfunc Render(v T) int { return v.Run() + v.F }\n"
	if tok := tokenAt(t, "a.go", goSrc, "Render"); tok != chroma.NameFunction {
		t.Fatalf("Go func Render token = %v, want NameFunction", tok)
	}
	if tok := tokenAt(t, "a.go", goSrc, "Run"); tok != chroma.NameFunction {
		t.Fatalf("Go method call Run token = %v, want NameFunction", tok)
	}
	if tok := tokenAt(t, "a.go", goSrc, "{"); tok != chroma.Punctuation {
		t.Fatalf("Go '{' token = %v, want Punctuation", tok)
	}

	// Python: method calls beat @property, plain attributes stay @property, word operators map to OperatorWord.
	pySrc := "def check(obj, items):\n    val = obj.bar\n    return obj.foo() and val in items\n"
	if tok := tokenAt(t, "a.py", pySrc, "foo"); tok != chroma.NameFunction {
		t.Fatalf("Python method call foo() token = %v, want NameFunction", tok)
	}
	if tok := tokenAt(t, "a.py", pySrc, "bar"); tok != chroma.NameAttribute {
		t.Fatalf("Python attribute bar token = %v, want NameAttribute", tok)
	}
	if tok := tokenAt(t, "a.py", pySrc, "and"); tok != chroma.OperatorWord {
		t.Fatalf("Python word operator 'and' token = %v, want OperatorWord", tok)
	}
	if tok := tokenAt(t, "a.py", pySrc, "in items"); tok != chroma.OperatorWord {
		t.Fatalf("Python word operator 'in' token = %v, want OperatorWord", tok)
	}

	// Rust: use-list/path self beats @variable.builtin and stays Keyword; value self stays Name.
	rsSrc := "use foo::{self, Bar};\nimpl Bar {\n    fn get(&self) -> i32 { self.val }\n}\n"
	if tok := tokenAt(t, "a.rs", rsSrc, "self,"); tok != chroma.Keyword {
		t.Fatalf("Rust use_list self token = %v, want Keyword", tok)
	}
	if tok := tokenAt(t, "a.rs", rsSrc, "self.val"); tok != chroma.Name {
		t.Fatalf("Rust value self token = %v, want Name", tok)
	}
}

func TestHighlightRangeBoundariesAndClipping(t *testing.T) {
	src := strings.Join([]string{
		"package main",
		"/* block",
		"   comment",
		"   end */",
		"func demo() string {",
		"\treturn \"hello\\nworld\"",
		"}",
	}, "\n") + "\n"
	doc := Open("main.go", []byte(src))
	if doc == nil {
		t.Fatal("Open returned nil")
	}
	defer doc.Close()

	// Empty / inverted / out-of-range queries must safely return nil.
	var nilDoc *Document
	if spans := nilDoc.HighlightRange(0, 10); len(spans) != 0 {
		t.Fatalf("nil doc returned spans: %+v", spans)
	}
	for _, tc := range [][2]int{
		{0, 0},
		{10, 10},
		{20, 10},
		{-5, 0},
		{-10, -2},
		{len(src), len(src) + 10},
		{len(src) + 5, len(src) + 20},
	} {
		if spans := doc.HighlightRange(tc[0], tc[1]); len(spans) != 0 {
			t.Fatalf("HighlightRange(%d, %d) = %+v, want nil", tc[0], tc[1], spans)
		}
	}

	// Negative start and past-EOF end clamp to [0, len(src)).
	all := doc.HighlightAll()
	clamped := doc.HighlightRange(-50, len(src)+100)
	if len(clamped) != len(all) {
		t.Fatalf("clamped HighlightRange len=%d, want %d", len(clamped), len(all))
	}
	for i := range all {
		if clamped[i] != all[i] {
			t.Fatalf("clamped span[%d]=%+v, want %+v", i, clamped[i], all[i])
		}
	}

	// Query slicing straight through the middle of the multi-line block comment.
	commentStart := strings.Index(src, "comment")
	commentEnd := commentStart + len("comment")
	midComment := doc.HighlightRange(commentStart, commentEnd)
	if len(midComment) != 1 || midComment[0] != (Span{Start: commentStart, End: commentEnd, Token: chroma.Comment}) {
		t.Fatalf("mid-comment range = %+v, want single clipped Comment [%d,%d)", midComment, commentStart, commentEnd)
	}

	// Query slicing into the string right at the escape sequence "\n":
	// clipping the outer string must not make it beat the narrower escape capture.
	escStart := strings.Index(src, `\n`)
	escMid := doc.HighlightRange(escStart+1, escStart+2)
	if len(escMid) != 1 || escMid[0] != (Span{Start: escStart + 1, End: escStart + 2, Token: chroma.LiteralStringEscape}) {
		t.Fatalf("mid-escape range = %+v, want LiteralStringEscape [%d,%d)", escMid, escStart+1, escStart+2)
	}

	// Subrange results must match the clipped restriction of HighlightAll.
	checkSubrange := func(start, end int) {
		t.Helper()
		got := doc.HighlightRange(start, end)
		var want []Span
		for _, sp := range all {
			if sp.End <= start || sp.Start >= end {
				continue
			}
			want = append(want, Span{Start: max(sp.Start, start), End: min(sp.End, end), Token: sp.Token})
		}
		if len(got) != len(want) {
			t.Fatalf("HighlightRange(%d,%d) len=%d want=%d\ngot:  %+v\nwant: %+v", start, end, len(got), len(want), got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("HighlightRange(%d,%d)[%d]=%+v want=%+v", start, end, i, got[i], want[i])
			}
		}
	}
	for _, rng := range [][2]int{
		{0, commentStart},
		{commentStart, escStart + 1},
		{escStart, len(src)},
		{strings.Index(src, "func"), strings.Index(src, "world")},
	} {
		checkSubrange(rng[0], rng[1])
	}
}

func BenchmarkTreeSitter120KBGoIncremental(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("package big\n\n")
	for i := range 2000 {
		fmt.Fprintf(&sb, "func fn%d(x int) int { return x + %d }\n", i, i)
	}
	src := sb.String()
	doc := Open("big.go", []byte(src))
	if doc == nil {
		b.Fatal("Open nil")
	}
	defer doc.Close()
	buf := text.New(src)
	b.ResetTimer()
	for i := range b.N {
		ch := "a"
		if i%2 == 1 {
			ch = "b"
		}
		buf.Apply([]text.Edit{{Start: 12, End: 12, Text: "// " + ch + "\n"}}, nil, nil)
		edits, _ := InputEdits(buf)
		doc.Update(edits, []byte(buf.String()))
		// Query visible 40 lines (~2 KB viewport)
		_ = doc.HighlightRange(0, min(2048, buf.Len()))
		buf.Undo()
		edits2, _ := InputEdits(buf)
		doc.Update(edits2, []byte(buf.String()))
	}
}

func TestStickyScopesAtRowAcrossLanguages(t *testing.T) {
	// Go: struct, method, and nested func literal stick; if/for do NOT stick.
	goSrc := `package main

type Service struct {
	name string
}

func (s *Service) Run(items []int) {
	for _, x := range items {
		if x > 0 {
			cb := func() {
				println(x)
			}
			cb()
		}
	}
}
`
	doc := Open("svc.go", []byte(goSrc))
	if doc == nil {
		t.Fatal("failed to parse Go file")
	}
	defer doc.Close()

	// Inside `if x > 0` (row 9 = `cb := func() {` or row 10 = `println(x)`):
	// row 8 is `if x > 0 {` -> only method Run should be enclosing (NOT for/if).
	scopes := doc.StickyScopesAtRow(8)
	if len(scopes) != 1 || scopes[0].StartLine != 6 || scopes[0].Kind != "method" {
		t.Fatalf("Go row 8 scopes = %+v, want only method at line 6", scopes)
	}
	// row 10 is `println(x)` inside func_literal (line 9) inside Run (line 6).
	scopes = doc.StickyScopesAtRow(10)
	if len(scopes) != 2 || scopes[0].StartLine != 6 || scopes[1].StartLine != 9 {
		t.Fatalf("Go row 10 scopes = %+v, want [line 6, line 9]", scopes)
	}

	// Python: class -> def nesting, excluding if block.
	pySrc := `class Worker:
    def run(self):
        if True:
            x = 1
            return x
`
	pyDoc := Open("worker.py", []byte(pySrc))
	if pyDoc == nil {
		t.Fatal("failed to parse Python file")
	}
	defer pyDoc.Close()
	pyScopes := pyDoc.StickyScopesAtRow(3)
	if len(pyScopes) != 2 || pyScopes[0].StartLine != 0 || pyScopes[1].StartLine != 1 {
		t.Fatalf("Python row 3 scopes = %+v, want [class@0, def@1]", pyScopes)
	}

	// TypeScript: class -> method nesting.
	tsSrc := `export class Controller {
  handle(req: string) {
    if (req) {
      return req.trim();
    }
  }
}
`
	tsDoc := Open("ctrl.ts", []byte(tsSrc))
	if tsDoc == nil {
		t.Fatal("failed to parse TS file")
	}
	defer tsDoc.Close()
	tsScopes := tsDoc.StickyScopesAtRow(3)
	if len(tsScopes) != 2 || tsScopes[0].StartLine != 0 || tsScopes[1].StartLine != 1 {
		t.Fatalf("TS row 3 scopes = %+v, want [class@0, method@1]", tsScopes)
	}

	// Rust: impl -> fn nesting.
	rsSrc := `impl Engine {
    fn step(&mut self) {
        let a = 1;
        let b = a + 1;
    }
}
`
	rsDoc := Open("engine.rs", []byte(rsSrc))
	if rsDoc == nil {
		t.Fatal("failed to parse Rust file")
	}
	defer rsDoc.Close()
	rsScopes := rsDoc.StickyScopesAtRow(3)
	if len(rsScopes) != 2 || rsScopes[0].StartLine != 0 || rsScopes[1].StartLine != 1 {
		t.Fatalf("Rust row 3 scopes = %+v, want [impl@0, fn@1]", rsScopes)
	}

	// Sibling boundary check (Python): consecutive defs must NOT leak previous def onto next def's line.
	pySib := "def first():\n    return 1\n\ndef second():\n    return 2\n"
	pySibDoc := Open("sib.py", []byte(pySib))
	if pySibDoc == nil {
		t.Fatal("failed to parse Python sibling file")
	}
	defer pySibDoc.Close()
	if got := pySibDoc.StickyScopesAtRow(3); len(got) != 1 || got[0].StartLine != 3 {
		t.Fatalf("Python sibling def line 3 leaked previous scope: %+v", got)
	}
	if got := pySibDoc.StickyScopesAtRow(4); len(got) != 1 || got[0].StartLine != 3 {
		t.Fatalf("Python sibling def body line 4 = %+v, want [second@3]", got)
	}

	// JavaScript: class -> method + arrow function.
	jsSrc := "class Store {\n  init() {\n    const load = () => {\n      return 1;\n    };\n  }\n}\n"
	jsDoc := Open("store.js", []byte(jsSrc))
	if jsDoc == nil {
		t.Fatal("failed to parse JS file")
	}
	defer jsDoc.Close()
	if got := jsDoc.StickyScopesAtRow(3); len(got) != 3 || got[0].StartLine != 0 || got[1].StartLine != 1 || got[2].StartLine != 2 {
		t.Fatalf("JS row 3 scopes = %+v, want [0, 1, 2]", got)
	}

	// TSX: function component.
	tsxSrc := "export function App() {\n  const title = 'hi';\n  return <div>{title}</div>;\n}\n"
	tsxDoc := Open("app.tsx", []byte(tsxSrc))
	if tsxDoc == nil {
		t.Fatal("failed to parse TSX file")
	}
	defer tsxDoc.Close()
	if got := tsxDoc.StickyScopesAtRow(2); len(got) != 1 || got[0].StartLine != 0 {
		t.Fatalf("TSX row 2 scopes = %+v, want [App@0]", got)
	}

	// C: struct and function_definition.
	cSrc := "struct Point {\n  int x;\n  int y;\n};\nint sum(int a, int b) {\n  return a + b;\n}\n"
	cDoc := Open("pt.c", []byte(cSrc))
	if cDoc == nil {
		t.Fatal("failed to parse C file")
	}
	defer cDoc.Close()
	if got := cDoc.StickyScopesAtRow(2); len(got) != 1 || got[0].StartLine != 0 {
		t.Fatalf("C struct row 2 scopes = %+v, want [Point@0]", got)
	}
	if got := cDoc.StickyScopesAtRow(5); len(got) != 1 || got[0].StartLine != 4 {
		t.Fatalf("C func row 5 scopes = %+v, want [sum@4]", got)
	}

	// Bash: function_definition.
	shSrc := "deploy() {\n  echo start\n  echo done\n}\n"
	shDoc := Open("deploy.sh", []byte(shSrc))
	if shDoc == nil {
		t.Fatal("failed to parse Bash file")
	}
	defer shDoc.Close()
	if got := shDoc.StickyScopesAtRow(2); len(got) != 1 || got[0].StartLine != 0 {
		t.Fatalf("Bash row 2 scopes = %+v, want [deploy@0]", got)
	}

	// JSON: nested multi-line object pairs, single-line pair excluded.
	jsonSrc := "{\n  \"server\": {\n    \"tls\": {\n      \"enabled\": true\n    }\n  }\n}\n"
	jsonDoc := Open("cfg.json", []byte(jsonSrc))
	if jsonDoc == nil {
		t.Fatal("failed to parse JSON file")
	}
	defer jsonDoc.Close()
	if got := jsonDoc.StickyScopesAtRow(3); len(got) != 2 || got[0].StartLine != 1 || got[1].StartLine != 2 {
		t.Fatalf("JSON row 3 scopes = %+v, want [server@1, tls@2]", got)
	}

	// YAML: nested mappings + sibling key boundary (EndPoint.Column == 0 check!).
	yamlSrc := "service:\n  env:\n    port: 8080\ndatabase:\n  host: localhost\n"
	yamlDoc := Open("cfg.yaml", []byte(yamlSrc))
	if yamlDoc == nil {
		t.Fatal("failed to parse YAML file")
	}
	defer yamlDoc.Close()
	if got := yamlDoc.StickyScopesAtRow(2); len(got) != 2 || got[0].StartLine != 0 || got[1].StartLine != 1 {
		t.Fatalf("YAML row 2 scopes = %+v, want [service@0, env@1]", got)
	}
	if got := yamlDoc.StickyScopesAtRow(3); len(got) != 1 || got[0].StartLine != 3 {
		t.Fatalf("YAML sibling key line 3 leaked previous scope: %+v", got)
	}
	if got := yamlDoc.StickyScopesAtRow(4); len(got) != 1 || got[0].StartLine != 3 {
		t.Fatalf("YAML sibling body line 4 = %+v, want [database@3]", got)
	}

	// TOML: consecutive tables boundary check!
	tomlSrc := "[server]\nhost = \"127.0.0.1\"\nport = 8080\n\n[db]\nurl = \"postgres://\"\n"
	tomlDoc := Open("cfg.toml", []byte(tomlSrc))
	if tomlDoc == nil {
		t.Fatal("failed to parse TOML file")
	}
	defer tomlDoc.Close()
	if got := tomlDoc.StickyScopesAtRow(2); len(got) != 1 || got[0].StartLine != 0 {
		t.Fatalf("TOML row 2 scopes = %+v, want [[server]@0]", got)
	}
	if got := tomlDoc.StickyScopesAtRow(5); len(got) != 1 || got[0].StartLine != 4 {
		t.Fatalf("TOML row 5 scopes = %+v, want [[db]@4]", got)
	}

	// Incremental Update shifts StickyScopesAtRow accurately.
	incBuf := text.New(goSrc)
	incDoc := Open("inc.go", []byte(goSrc))
	if incDoc == nil {
		t.Fatal("failed to open incremental Go doc")
	}
	defer incDoc.Close()
	incBuf.Apply([]text.Edit{{Start: 0, End: 0, Text: "// line 1\n// line 2\n"}}, nil, nil)
	edits, ok := InputEdits(incBuf)
	if !ok || !incDoc.Update(edits, []byte(incBuf.String())) {
		t.Fatal("incremental Tree-sitter update failed")
	}
	// Run method moved from row 6 -> row 8, func_literal from row 9 -> row 11.
	if got := incDoc.StickyScopesAtRow(12); len(got) != 2 || got[0].StartLine != 8 || got[1].StartLine != 11 {
		t.Fatalf("post-edit Go row 12 scopes = %+v, want [8, 11]", got)
	}
}

func BenchmarkIncrementalUpdate(b *testing.B) {
	unit := "func benchFn(x int) int {\n\tif x > 10 {\n\t\treturn x * 2\n\t}\n\treturn x + 1\n}\n\n"
	src := "package bench\n\n" + strings.Repeat(unit, 1500)
	buf := text.New(src)
	doc := OpenOwned("bench.go", buf.Bytes())
	if doc == nil {
		b.Fatal("failed to open Go syntax doc")
	}
	defer doc.Close()
	mid := buf.Len() / 2
	vpStart := max(0, mid-4096)
	vpEnd := min(buf.Len(), mid+4096)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		if i%2 == 0 {
			buf.Apply([]text.Edit{{Start: mid, End: mid, Text: "a"}}, nil, nil)
		} else {
			buf.Apply([]text.Edit{{Start: mid, End: mid + 1, Text: ""}}, nil, nil)
		}
		edits, ok := InputEdits(buf)
		if !ok || !doc.UpdateOwned(edits, buf.Bytes()) {
			b.Fatal("incremental update failed")
		}
		_ = doc.HighlightRange(vpStart, vpEnd)
	}
}
