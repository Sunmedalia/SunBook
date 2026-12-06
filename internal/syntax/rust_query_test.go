package syntax

import (
	"strings"
	"testing"

	"github.com/alecthomas/chroma/v2"
)

func TestRustConstantHighlight(t *testing.T) {
	src := "const MAX_SIZE: usize = 1; let x = MAX_SIZE;"
	spans, handled := HighlightSource("x.rs", []byte(src))
	if !handled {
		t.Fatal("HighlightSource did not handle x.rs")
	}

	tokenForRange := func(start, end int) (chroma.TokenType, bool) {
		for _, sp := range spans {
			if sp.Start == start && sp.End == end {
				return sp.Token, true
			}
		}
		return chroma.None, false
	}

	firstIdx := strings.Index(src, "MAX_SIZE")
	secondIdx := strings.LastIndex(src, "MAX_SIZE")
	if firstIdx < 0 || secondIdx <= firstIdx {
		t.Fatalf("expected two occurrences of MAX_SIZE in %q", src)
	}

	for _, idx := range []int{firstIdx, secondIdx} {
		tok, ok := tokenForRange(idx, idx+len("MAX_SIZE"))
		if !ok {
			t.Fatalf("no exact span for MAX_SIZE at [%d,%d); spans=%+v", idx, idx+len("MAX_SIZE"), spans)
		}
		if tok != chroma.NameConstant {
			t.Fatalf("MAX_SIZE at [%d,%d) token = %v, want %v (spans=%+v)", idx, idx+len("MAX_SIZE"), tok, chroma.NameConstant, spans)
		}
	}

	xIdx := strings.Index(src, "let x") + len("let ")
	for _, sp := range spans {
		if sp.Start < xIdx+1 && sp.End > xIdx && sp.Token == chroma.NameConstant {
			t.Fatalf("lowercase identifier x unexpectedly highlighted as NameConstant: %+v", sp)
		}
	}
}

func TestRustConstantPrecedenceOverConstructor(t *testing.T) {
	src := "let y = Some(HTTP_2);"
	spans, handled := HighlightSource("x.rs", []byte(src))
	if !handled {
		t.Fatal("HighlightSource did not handle x.rs")
	}

	tokenFor := func(needle string) chroma.TokenType {
		t.Helper()
		idx := strings.Index(src, needle)
		if idx < 0 {
			t.Fatalf("needle %q not found in %q", needle, src)
		}
		for _, sp := range spans {
			if sp.Start == idx && sp.End == idx+len(needle) {
				return sp.Token
			}
		}
		t.Fatalf("no exact span for %q in %q (spans=%+v)", needle, src, spans)
		return chroma.None
	}

	if got := tokenFor("Some"); got != chroma.NameFunction {
		t.Fatalf("Some token = %v, want %v", got, chroma.NameFunction)
	}
	if got := tokenFor("HTTP_2"); got != chroma.NameConstant {
		t.Fatalf("HTTP_2 token = %v, want %v", got, chroma.NameConstant)
	}
}
