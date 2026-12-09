package editor

import (
	"slices"
	"testing"
	"time"
)

func TestParseSnippetPlaceholdersMirrorsNestedAndChoices(t *testing.T) {
	p := ParseSnippet("for ${1:i} := 0; $1 < ${2:n}; $1++ {\n\t$0\n}", SnippetContext{
		Indent: "    ",
		TabPad: "  ",
	})
	wantText := "for i := 0; i < n; i++ {\n      \n    }"
	if p.Text != wantText {
		t.Fatalf("Text = %q, want %q", p.Text, wantText)
	}
	if !slices.Equal(p.StopOrder, []int{1, 2, 0}) {
		t.Fatalf("StopOrder = %v, want [1 2 0]", p.StopOrder)
	}
	// All 3 occurrences of $1 must have initial text "i".
	var stop1 []SnippetStopSpec
	for _, st := range p.Stops {
		if st.Index == 1 {
			stop1 = append(stop1, st)
			if p.Text[st.Start:st.End] != "i" {
				t.Fatalf("mirror $1 slice = %q, want \"i\"", p.Text[st.Start:st.End])
			}
		}
	}
	if len(stop1) != 3 {
		t.Fatalf("expected 3 mirror stops for $1, got %d", len(stop1))
	}

	// Reverse mirror: bare $1 appears before ${1:value} -> both get "value".
	rev := ParseSnippet("$1 = ${1:value}$0", SnippetContext{})
	if rev.Text != "value = value" {
		t.Fatalf("reverse mirror text = %q, want %q", rev.Text, "value = value")
	}

	// Nested placeholder records parent index accurately.
	nested := ParseSnippet("outer(${1:inner(${2:x})})$0", SnippetContext{})
	if nested.Text != "outer(inner(x))" {
		t.Fatalf("nested text = %q", nested.Text)
	}
	if len(nested.Stops) != 3 || nested.Stops[1].Index != 2 || nested.Stops[1].Parent != 0 {
		t.Fatalf("nested parent link wrong: %+v", nested.Stops)
	}
	if nested.Text[nested.Stops[0].Start:nested.Stops[0].End] != "inner(x)" || nested.Text[nested.Stops[1].Start:nested.Stops[1].End] != "x" {
		t.Fatalf("nested stop spans wrong: %+v", nested.Stops)
	}

	// Choices with escaped comma and pipe.
	ch := ParseSnippet(`mode(${1|fast,a\,b,x\|y|})$0`, SnippetContext{})
	if ch.Text != "mode(fast)" {
		t.Fatalf("choice text = %q", ch.Text)
	}
	wantChoices := []string{"fast", "a,b", "x|y"}
	if !slices.Equal(ch.Stops[0].Choices, wantChoices) {
		t.Fatalf("choices = %#v, want %#v", ch.Stops[0].Choices, wantChoices)
	}
}

func TestParseSnippetVariablesEscapesMalformedAndCJK(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 5, 3, 0, time.UTC)
	p := ParseSnippet(`// ${TM_FILENAME_BASE} (${CURRENT_YEAR}) ${UNKNOWN_VAR:fb} $SHELL_VAR \$1 \\ 中文 ${1:参数}`, SnippetContext{
		Filename: "demo.go",
		Now:      now,
	})
	want := `// demo (2026) fb $SHELL_VAR $1 \ 中文 参数`
	if p.Text != want {
		t.Fatalf("Text = %q, want %q", p.Text, want)
	}
	if !p.HasInteractiveStops() {
		t.Fatal("expected interactive stop $1")
	}
	// Implicit $0 appended at end of text.
	last := p.Stops[len(p.Stops)-1]
	if last.Index != 0 || last.Start != len(p.Text) || last.End != len(p.Text) {
		t.Fatalf("implicit $0 wrong: %+v len=%d", last, len(p.Text))
	}
	// $1 covers "参数" at exact UTF-8 byte offsets.
	s1 := p.Stops[0]
	if p.Text[s1.Start:s1.End] != "参数" {
		t.Fatalf("CJK stop1 = %q", p.Text[s1.Start:s1.End])
	}

	// Only $0 snippet is non-interactive and returns $0 offset.
	onlyZero := ParseSnippet("vec![$0]", SnippetContext{})
	if onlyZero.HasInteractiveStops() || onlyZero.InitialCursor() != 5 {
		t.Fatalf("onlyZero = %+v", onlyZero)
	}

	// Malformed unclosed braces must not panic.
	mal := ParseSnippet("foo(${1:unclosed", SnippetContext{})
	if mal.Text != "foo(unclosed" {
		t.Fatalf("malformed text = %q", mal.Text)
	}
}
