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
