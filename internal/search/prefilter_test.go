package search

import (
	"bufio"
	"bytes"
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRegexPrefilterCases(t *testing.T) {
	cases := []struct {
		name        string
		query       string
		options     Options
		wantEnabled bool
		exactMatch  bool
		mustAccept  []string
		mustReject  []string
	}{
		{
			name:        "literal concat picks longest literal",
			query:       `foo.*\d+target`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"foo123target", "xx foo target yy", "target"},
			mustReject:  []string{"", "foo only", "baz qux", "FOO TARGET"},
		},
		{
			name:        "smart case concat uses case-insensitive prefilter",
			query:       `^pre\s+needle$`,
			options:     Options{Regex: true},
			wantEnabled: true,
			mustAccept:  []string{"pre needle", "PRE NEEDLE", "line1\nPRE\tNEEDLE\nline3"},
			mustReject:  []string{"", "pre only", "other text"},
		},
		{
			name:        "explicit (?i) with Case=true",
			query:       `(?i)foo\d+target`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"FOO9TARGET", "foo0target", "TaRgEt"},
			mustReject:  []string{"", "foo only", "baz qux"},
		},
		{
			name:        "explicit (?-i) overrides smart case",
			query:       `(?-i)needle`,
			options:     Options{Regex: true},
			wantEnabled: true,
			mustAccept:  []string{"needle"},
			mustReject:  []string{"NEEDLE", "Needle"},
		},
		{
			name:        "inline (?i:...) mixed with case-sensitive literal",
			query:       `(?i:ab).*NEEDLE`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"AB NEEDLE", "ab_NEEDLE"},
			mustReject:  []string{"ab needle", "other"},
		},
		{
			name:        "exotic ASCII case folds k and s",
			query:       `task\d+`,
			options:     Options{Regex: true},
			wantEnabled: true,
			mustAccept:  []string{"task1", "TASK2", "taſk3", "tasK4", "K", "ſ"},
			mustReject:  []string{"", "other line", "t a s k"},
		},
		{
			name:        "capture and plus and repeat min>=1",
			query:       `(needle)+`,
			options:     Options{Regex: true},
			wantEnabled: true,
			mustAccept:  []string{"needle", "NEEDLE"},
			mustReject:  []string{"", "haystack"},
		},
		{
			name:        "repeat min>=1",
			query:       `(abc){2,4}`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"abcabc", "abc"},
			mustReject:  []string{"", "def", "ABCABC"},
		},
		{
			name:        "optional prefix with required literal",
			query:       `a?needle`,
			options:     Options{Regex: true},
			wantEnabled: true,
			mustAccept:  []string{"needle", "aneedle", "NEEDLE"},
			mustReject:  []string{"", "a", "haystack"},
		},
		{
			name:        "alternation inside concat with required literal",
			query:       `(foo|bar)_target`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"foo_target", "bar_target"},
			mustReject:  []string{"foo", "bar", "FOO_TARGET"},
		},
		{
			name:        "bracket single char inside concat",
			query:       `zzz[n]eedle`,
			options:     Options{Regex: true},
			wantEnabled: true,
			mustAccept:  []string{"zzzneedle", "ZZZNEEDLE"},
			mustReject:  []string{"", "zzz", "haystack"},
		},
		{
			name:        "anchors ^ and $ across multiline file",
			query:       `^needle$`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"needle", "first\nneedle\nlast\n", "first\r\nneedle\r\n"},
			mustReject:  []string{"", "first\nother\nlast\n", "NEEDLE"},
		},
		{
			name:        "dotall (?s) with required literal",
			query:       `(?s)alpha.*omega`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"alpha\nomega", "alpha omega"},
			mustReject:  []string{"beta\ngamma"},
		},
		{
			name:        "multiline (?m) with anchors",
			query:       `(?m)^hello\s+world$`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"x\nhello world\ny"},
			mustReject:  []string{"x\ngoodbye\ny"},
		},
		{
			name:        "literal newline in regex",
			query:       `foo\nbar`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"foo\nbar"},
			mustReject:  []string{"foo\r\nbar", "foobar"},
		},
		{
			name:        "Unicode case-sensitive literal",
			query:       `café\d+`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"café123"},
			mustReject:  []string{"CAFÉ123", "cafe123"},
		},
		{
			name:        "Unicode non-folding literal under smart case",
			query:       `中文\d+`,
			options:     Options{Regex: true},
			wantEnabled: true,
			mustAccept:  []string{"中文123", "前缀中文后缀"},
			mustReject:  []string{"", "english", "中"},
		},
		{
			name:        "mixed non-folding CJK and ASCII literal under (?i)",
			query:       `(?i)中文abc`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			exactMatch:  true,
			mustAccept:  []string{"中文ABC", "xx中文aBc yy", "中文abc"},
			mustReject:  []string{"中文ab", "中abc", "中文 abc", ""},
		},
		{
			name:        "mixed folding Unicode and ASCII literal (?i)éabc returns nil",
			query:       `(?i)éabc`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: false,
		},
		{
			name:        "ASCII k literal (?i)kabc accepts Kelvin sign variant",
			query:       `(?i)kabc`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			exactMatch:  true,
			mustAccept:  []string{"kabc", "KABC", "\u212aabc", "xx\u212aaBc yy"},
			mustReject:  []string{"", "abc", "kab"},
		},
		{
			name:        "Unicode folding literal under (?i) falls back to nil",
			query:       `café\d+`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "Unicode folding literal (?i)αβ falls back to nil",
			query:       `(?i)αβ`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: false,
		},
		{
			name:        "Kelvin sign under (?i) folds cleanly with k and K",
			query:       `(?i)K`,
			options:     Options{Regex: true, Case: true},
			wantEnabled: true,
			mustAccept:  []string{"k", "K", "K"},
			mustReject:  []string{"", "xyz"},
		},
		{
			name:        "Unicode folding literal paired with ASCII literal picks ASCII literal",
			query:       `café.*handler`,
			options:     Options{Regex: true},
			wantEnabled: true,
			mustAccept:  []string{"CAFÉ_HANDLER", "café handler"},
			mustReject:  []string{"café only", "CAFÉ"},
		},
		{
			name:        "top-level alternation returns nil",
			query:       `foo|bar`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "star returns nil",
			query:       `a*`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "optional returns nil",
			query:       `a?`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "optional group returns nil",
			query:       `(foo)?`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "repeat min 0 returns nil",
			query:       `foo{0,3}`,
			options:     Options{Regex: true},
			wantEnabled: true, // "fo" is still required because {0,3} applies only to 'o'
			mustAccept:  []string{"fo", "fooo", "FO"},
			mustReject:  []string{"", "bar"},
		},
		{
			name:        "grouped repeat min 0 returns nil",
			query:       `(foo){0,3}`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "character class returns nil",
			query:       `[a-z]+`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "digit class returns nil",
			query:       `\d+`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "empty query returns nil",
			query:       ``,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "empty non-capturing group returns nil",
			query:       `(?:)`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "anchors only returns nil",
			query:       `^$`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "dotall star returns nil",
			query:       `(?s).*`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
		{
			name:        "invalid regex returns nil without panic",
			query:       `[unclosed`,
			options:     Options{Regex: true},
			wantEnabled: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pat, err := CompilePattern(tc.query, tc.options)
			if err != nil {
				if pf := newPrefilter(tc.query, tc.options, nil); pf != nil {
					t.Fatalf("invalid regex produced non-nil prefilter")
				}
				return
			}
			pf := newPrefilter(tc.query, tc.options, pat)
			if (pf != nil) != tc.wantEnabled {
				t.Fatalf("newPrefilter(%q, %+v) != nil is %v, want %v", tc.query, tc.options, pf != nil, tc.wantEnabled)
			}
			if pf == nil {
				return
			}
			for _, in := range tc.mustAccept {
				if !pf([]byte(in)) {
					t.Fatalf("prefilter(%q) rejected %q", tc.query, in)
				}
			}
			for _, in := range tc.mustReject {
				if pf([]byte(in)) {
					t.Fatalf("prefilter(%q) unexpectedly accepted %q", tc.query, in)
				}
				if pat.MatchString(in) {
					t.Fatalf("prefilter(%q) false negative on %q: regexp matched", tc.query, in)
				}
			}
			if tc.exactMatch {
				for _, in := range tc.mustAccept {
					if !pat.MatchString(in) {
						t.Fatalf("regexp(%q) did not match expected %q", tc.query, in)
					}
				}
			}
		})
	}
}

func TestRegexPrefilterNoFalseNegativesDifferential(t *testing.T) {
	patterns := []string{
		"",
		"(?:)",
		"^",
		"$",
		"^$",
		"a",
		"foo",
		"FOO",
		"^foo$",
		"(?m)^foo$",
		"(?i)foo",
		"(?-i)foo",
		"(?i:foo)bar",
		"foo.*bar",
		"(?s)foo.*bar",
		"foo.*?bar",
		"(foo)+",
		"(foo)*",
		"(foo)?",
		"(foo){0,2}",
		"(foo){1,3}",
		"a?needle",
		"(a|b)needle",
		"foo|bar",
		"foo|foobar",
		"[a-z]+",
		`\d+`,
		`\bks\b`,
		`k.*s`,
		`task\d*`,
		`(?i)task\d*`,
		`zzz[n]eedle`,
		`中文\d*`,
		`(?i)中文abc`,
		`中文abc\d*`,
		`(?i)éabc`,
		`(?i)kabc`,
		`kabc\d*`,
		`café`,
		`(?i)café`,
		`café.*bar`,
		`(?i)K`,
		`(?i)ſ`,
		`straße`,
		`foo\nbar`,
		`foo\r`,
		`\x{FFFD}`,
	}

	tokens := []string{
		"foo", "FOO", "Foo", "bar", "BAR", "needle", "NEEDLE", "zzzneedle", "ZZZNEEDLE",
		"a", "b", "c", "A", "B", "C", "abc", "ABC", "aBc",
		"k", "K", "\u212a", "s", "S", "ſ", "ks", "KS", "task", "TASK", "taſk", "tas\u212a",
		"kabc", "KABC", "\u212aabc", "\u212aaBc",
		"中文", "中", "文", "中文abc", "中文ABC", "中文aBc",
		"é", "É", "éabc", "ÉABC", "café", "CAFÉ", "Café", "straße", "STRAẞE", "123", " ", "\t",
		"\n", "\r\n", "\r", "\xff", "\xfe", "\uFFFD",
	}

	fixedInputs := [][]byte{
		{},
		[]byte("foo"),
		[]byte("FOO"),
		[]byte("bar"),
		[]byte("foo\nbar"),
		[]byte("foo\r\nbar"),
		[]byte("prefix\nfoo\nsuffix"),
		[]byte("prefix\r\nfoo\r\nsuffix"),
		[]byte("a\r\nfoo\r\r\n"),
		[]byte("Kſ"),
		[]byte("taſk9"),
		[]byte("tasK9"),
		[]byte("kabc"),
		[]byte("KABC"),
		[]byte("\u212aabc"),
		[]byte("xx\u212aaBc yy"),
		[]byte("中文123"),
		[]byte("中文ABC"),
		[]byte("xx中文aBc yy"),
		[]byte("中文ab"),
		[]byte("中abc"),
		[]byte("中文 abc"),
		[]byte("éabc"),
		[]byte("ÉABC"),
		[]byte("CAFÉ"),
		[]byte("café bar"),
		[]byte("CAFÉ BAR"),
		[]byte("STRAẞE"),
		[]byte("zzzneedle"),
		[]byte("ZZZNEEDLE"),
		[]byte{0xff, 0xfe},
		[]byte("foo\xffbar"),
	}

	rng := rand.New(rand.NewPCG(42, 99))
	inputs := append([][]byte(nil), fixedInputs...)
	for range 300 {
		var buf bytes.Buffer
		n := rng.IntN(10)
		for range n {
			buf.WriteString(tokens[rng.IntN(len(tokens))])
		}
		inputs = append(inputs, buf.Bytes())
	}

	// Also generate random composite regexes to broaden differential coverage.
	atoms := []string{"foo", "BAR", "abc", "k", "s", "\u212a", "ſ", "中", "文", "中文", "中文abc", "é", "É", "café", "[a-z]", `\d`, `.`, `^`, `$`, `\b`}
	quants := []string{"", "*", "?", "+", "{0,2}", "{1,2}"}
	for range 60 {
		var sb strings.Builder
		switch rng.IntN(4) {
		case 0:
			sb.WriteString("(?i)")
		case 1:
			sb.WriteString("(?m)")
		case 2:
			sb.WriteString("(?s)")
		}
		parts := 1 + rng.IntN(4)
		for i := range parts {
			if i > 0 && rng.IntN(4) == 0 {
				sb.WriteByte('|')
			}
			atom := atoms[rng.IntN(len(atoms))]
			q := quants[rng.IntN(len(quants))]
			if atom == "^" || atom == "$" || atom == `\b` {
				sb.WriteString(atom)
				continue
			}
			if len(atom) > 1 && atom[0] != '[' && atom[0] != '\\' && q != "" {
				sb.WriteString("(" + atom + ")" + q)
			} else {
				sb.WriteString(atom + q)
			}
		}
		patterns = append(patterns, sb.String())
	}

	checkedPrefilters := 0
	for _, query := range patterns {
		for _, matchCase := range []bool{false, true} {
			opts := Options{Regex: true, Case: matchCase}
			pat, err := CompilePattern(query, opts)
			if err != nil {
				continue
			}
			pf := newPrefilter(query, opts, pat)
			if pf == nil {
				continue
			}
			checkedPrefilters++
			for _, data := range inputs {
				allowed := pf(data)
				if allowed {
					continue
				}
				// Whole-buffer invariant: prefilter returning false must imply pattern does not match whole data.
				if pat.Match(data) {
					t.Fatalf("FALSE NEGATIVE (whole): query=%q opts=%+v data=%q", query, opts, data)
				}
				// Line-by-line invariant matching scanFile: no valid UTF-8 line may match pattern.
				scanner := bufio.NewScanner(bytes.NewReader(data))
				for scanner.Scan() {
					line := scanner.Text()
					if !utf8.ValidString(line) {
						continue
					}
					if pat.MatchString(line) {
						t.Fatalf("FALSE NEGATIVE (line): query=%q opts=%+v line=%q data=%q", query, opts, line, data)
					}
				}
			}
		}
	}
	if checkedPrefilters == 0 {
		t.Fatal("differential test did not exercise any enabled regex prefilters")
	}
}

func TestBuiltinRegexSearchWithPrefilterMatchesUnprefiltered(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"a.txt":     "first line\n^target$ needle\nTASK99\n",
		"b.txt":     "prefix\r\nneedle\r\nsuffix\r\n",
		"c.txt":     "taſk1 and tasK2\n中文42\nCAFÉ_handler\n",
		"d.txt":     "completely unrelated content\nno matches here\n",
		"sub/e.txt": "alpha\nomega\nzzzNeedle\n",
	}
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	queries := []struct {
		query string
		opts  Options
	}{
		{`^needle$`, Options{Regex: true}},
		{`^needle$`, Options{Regex: true, Case: true}},
		{`task\d+`, Options{Regex: true}},
		{`中文\d+`, Options{Regex: true}},
		{`café.*handler`, Options{Regex: true}},
		{`zzz[n]eedle`, Options{Regex: true}},
		{`alpha|omega`, Options{Regex: true}},
	}

	for _, tc := range queries {
		got, gotTrunc, err := Builtin(context.Background(), root, tc.query, tc.opts, nil)
		if err != nil {
			t.Fatalf("Builtin(%q, %+v): %v", tc.query, tc.opts, err)
		}
		pat, err := CompilePattern(tc.query, tc.opts)
		if err != nil {
			t.Fatal(err)
		}
		var want []Hit
		for _, rel := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "sub/e.txt"} {
			full := filepath.Join(root, filepath.FromSlash(rel))
			if err := scanFile(context.Background(), full, pat, nil, tc.opts.Word, func(h Hit) bool {
				want = append(want, h)
				return len(want) < Limit
			}); err != nil {
				t.Fatal(err)
			}
		}
		if gotTrunc || !reflect.DeepEqual(got, want) {
			t.Fatalf("query=%q opts=%+v:\ngot  = %+v\nwant = %+v", tc.query, tc.opts, got, want)
		}
	}
}
