package search

import (
	"math/rand/v2"
	"path"
	"strings"
	"testing"
)

func TestContainsFoldASCII(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	alphabet := "abAB c\nC"
	for range 20000 {
		data := make([]byte, rng.IntN(20))
		for i := range data {
			data[i] = alphabet[rng.IntN(len(alphabet))]
		}
		needle := make([]byte, 1+rng.IntN(3))
		for i := range needle {
			needle[i] = lowerASCII(alphabet[rng.IntN(len(alphabet))])
		}
		want := strings.Contains(strings.ToLower(string(data)), string(needle))
		if got := containsFoldASCII(data, needle); got != want {
			t.Fatalf("containsFoldASCII(%q, %q) = %v", data, needle, got)
		}
	}
}

func TestCompiledGlobPartMatchesPathMatch(t *testing.T) {
	patterns := []string{"*", "**", "a", "*.go", "*.", "file*", "f*e", "*a*", "?", "[ab]", "\\*", "[", "a\\", "*.tm[p]", "中*", "*文"}
	names := []string{"", "a", "b", "x.go", "file.go", "file", "fe", ".go", "*", "aa", "中文", "abc", "[", "a\\"}
	for _, p := range patterns {
		g := compileGlobPart(p)
		for _, n := range names {
			want, _ := path.Match(p, n)
			if p == "**" {
				continue
			}
			if got := g.match(n); got != want {
				t.Fatalf("pattern %q name %q: got %v want %v", p, n, got, want)
			}
		}
	}
}
