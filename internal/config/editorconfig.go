package config

import (
	"bytes"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// EditorConfigProps holds the resolved EditorConfig properties for a single file path.
type EditorConfigProps struct {
	IndentStyle            string // "space" | "tab" | ""
	IndentSize             int    // 1..16 (0 = unset)
	IndentSizeIsTab        bool
	TabWidth               int    // 1..16 (0 = unset)
	EndOfLine              string // "lf" | "crlf" | ""
	Charset                string // "utf-8" | "utf-8-bom" | ""
	TrimTrailingWhitespace *bool
	InsertFinalNewline     *bool
	MaxLineLength          int // >0 or 0 (unset/off)
	Matched                bool
}

// EditorConfigReadFunc reads raw bytes of an .editorconfig file at path.
// Return (data, true) when the file exists and was read, or (nil, false) otherwise.
type EditorConfigReadFunc func(path string) ([]byte, bool)

// EditorConfigFile is a parsed single .editorconfig file suitable for caching.
type EditorConfigFile struct {
	Root     bool
	Sections []editorConfigSection
}

type editorConfigSection struct {
	Pattern string
	re      *regexp.Regexp
	Props   map[string]string
}

// ParseEditorConfig parses raw .editorconfig bytes according to the EditorConfig INI specification.
func ParseEditorConfig(data []byte) *EditorConfigFile {
	// Strip UTF-8 BOM if present.
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	file := &EditorConfigFile{}
	var cur *editorConfigSection

	for _, rawLine := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || trimmed[0] == '#' || trimmed[0] == ';' {
			continue
		}
		if trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']' {
			pat := trimmed[1 : len(trimmed)-1]
			if pat == "" {
				cur = nil
				continue
			}
			sec := editorConfigSection{
				Pattern: pat,
				re:      compileEditorConfigGlob(pat),
				Props:   make(map[string]string),
			}
			file.Sections = append(file.Sections, sec)
			cur = &file.Sections[len(file.Sections)-1]
			continue
		}
		sep := strings.IndexAny(trimmed, "=:")
		if sep <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:sep]))
		val := strings.TrimSpace(trimmed[sep+1:])
		if key == "" {
			continue
		}
		if cur == nil {
			if key == "root" && strings.EqualFold(val, "true") {
				file.Root = true
			}
			continue
		}
		cur.Props[key] = strings.ToLower(val)
	}
	return file
}

// ResolveEditorConfig discovers and merges .editorconfig files from targetPath's
// directory upward until a `root = true` file, stopDir (if non-empty and reached),
// or the filesystem root is encountered.
func ResolveEditorConfig(targetPath, stopDir string, read EditorConfigReadFunc) EditorConfigProps {
	if targetPath == "" || read == nil {
		return EditorConfigProps{}
	}
	cleanTarget := filepath.Clean(targetPath)
	cleanStop := ""
	if stopDir != "" {
		cleanStop = filepath.Clean(stopDir)
	}

	type layer struct {
		dir  string
		file *EditorConfigFile
	}
	var layers []layer
	dir := filepath.Dir(cleanTarget)
	for depth := 0; depth < 64; depth++ {
		ecPath := filepath.Join(dir, ".editorconfig")
		if data, ok := read(ecPath); ok {
			parsed := ParseEditorConfig(data)
			layers = append(layers, layer{dir: dir, file: parsed})
			if parsed.Root {
				break
			}
		}
		if cleanStop != "" && dir == cleanStop {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if len(layers) == 0 {
		return EditorConfigProps{}
	}

	raw := make(map[string]string)
	matched := false
	// Merge outermost (lowest precedence) to innermost (highest precedence).
	for i := len(layers) - 1; i >= 0; i-- {
		l := layers[i]
		rel, err := filepath.Rel(l.dir, cleanTarget)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		for _, sec := range l.file.Sections {
			if sec.re != nil && sec.re.MatchString(relSlash) {
				matched = true
				for k, v := range sec.Props {
					if v == "unset" {
						delete(raw, k)
					} else {
						raw[k] = v
					}
				}
			}
		}
	}
	if !matched {
		return EditorConfigProps{}
	}
	return normalizeEditorConfigProps(raw)
}

func normalizeEditorConfigProps(raw map[string]string) EditorConfigProps {
	props := EditorConfigProps{Matched: true}
	if v := raw["indent_style"]; v == "space" || v == "tab" {
		props.IndentStyle = v
	}
	if v := raw["tab_width"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 16 {
			props.TabWidth = n
		}
	}
	if v := raw["indent_size"]; v == "tab" {
		props.IndentSizeIsTab = true
	} else if v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 16 {
			props.IndentSize = n
		}
	}
	// Spec derivation rules between indent_size and tab_width:
	if props.IndentSize > 0 && props.TabWidth == 0 {
		props.TabWidth = props.IndentSize
	}
	if props.IndentSizeIsTab && props.TabWidth > 0 {
		props.IndentSize = props.TabWidth
	}
	if props.IndentStyle == "tab" && props.IndentSize == 0 && props.TabWidth > 0 {
		props.IndentSize = props.TabWidth
	}

	if v := raw["end_of_line"]; v == "lf" || v == "crlf" {
		props.EndOfLine = v
	}
	if v := raw["charset"]; v == "utf-8" || v == "utf-8-bom" {
		props.Charset = v
	}
	if v := raw["trim_trailing_whitespace"]; v == "true" || v == "false" {
		b := v == "true"
		props.TrimTrailingWhitespace = &b
	}
	if v := raw["insert_final_newline"]; v == "true" || v == "false" {
		b := v == "true"
		props.InsertFinalNewline = &b
	}
	if v := raw["max_line_length"]; v != "" && v != "off" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 10000 {
			props.MaxLineLength = n
		}
	}
	return props
}

// compileEditorConfigGlob compiles an EditorConfig section glob to an anchored
// Go RE2 regex matching slash-separated paths relative to the .editorconfig dir.
func compileEditorConfigGlob(pattern string) *regexp.Regexp {
	hasSlash := containsUnescapedSlash(pattern)
	var b strings.Builder
	b.WriteByte('^')
	if !hasSlash {
		// Patterns without '/' match filenames at any depth.
		b.WriteString(`(?:.*/)?`)
	} else if strings.HasPrefix(pattern, "/") {
		pattern = pattern[1:]
	}
	writeGlobRegex(&b, pattern)
	b.WriteByte('$')
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}

func containsUnescapedSlash(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '/' {
			return true
		}
	}
	return false
}

func writeGlobRegex(b *strings.Builder, pat string) {
	for i := 0; i < len(pat); {
		ch := pat[i]
		switch ch {
		case '\\':
			if i+1 < len(pat) {
				b.WriteString(regexp.QuoteMeta(pat[i+1 : i+2]))
				i += 2
			} else {
				b.WriteString(`\\`)
				i++
			}
		case '*':
			if i+1 < len(pat) && pat[i+1] == '*' {
				// Collapse consecutive stars.
				j := i + 2
				for j < len(pat) && pat[j] == '*' {
					j++
				}
				// Handle `**/` matching zero or more directories cleanly.
				if j < len(pat) && pat[j] == '/' {
					b.WriteString(`(?:.*/)?`)
					i = j + 1
				} else {
					b.WriteString(`.*`)
					i = j
				}
			} else {
				b.WriteString(`[^/]*`)
				i++
			}
		case '?':
			b.WriteString(`[^/]`)
			i++
		case '[':
			end := findCharClassEnd(pat, i)
			if end < 0 {
				b.WriteString(`\[`)
				i++
				continue
			}
			inner := pat[i+1 : end]
			if strings.ContainsRune(inner, '/') {
				// Per EditorConfig spec, character classes containing '/' are literal.
				b.WriteString(regexp.QuoteMeta(pat[i : end+1]))
				i = end + 1
				continue
			}
			b.WriteByte('[')
			if strings.HasPrefix(inner, "!") {
				b.WriteByte('^')
				inner = inner[1:]
			}
			for k := 0; k < len(inner); k++ {
				if inner[k] == '\\' && k+1 < len(inner) {
					b.WriteString(regexp.QuoteMeta(inner[k+1 : k+2]))
					k++
					continue
				}
				if inner[k] == '^' && k == 0 {
					b.WriteString(`\^`)
					continue
				}
				b.WriteByte(inner[k])
			}
			b.WriteByte(']')
			i = end + 1
		case '{':
			end := findMatchingBrace(pat, i)
			if end < 0 {
				b.WriteString(`\{`)
				i++
				continue
			}
			inner := pat[i+1 : end]
			if lo, hi, ok := parseNumericBraceRange(inner); ok {
				writeNumericRangeRegex(b, lo, hi)
				i = end + 1
				continue
			}
			parts := splitTopLevelCommas(inner)
			if len(parts) <= 1 {
				// Single-item `{foo}` without comma or range is literal per EditorConfig spec.
				b.WriteString(`\{`)
				writeGlobRegex(b, inner)
				b.WriteString(`\}`)
				i = end + 1
				continue
			}
			b.WriteString(`(?:`)
			for idx, part := range parts {
				if idx > 0 {
					b.WriteByte('|')
				}
				writeGlobRegex(b, part)
			}
			b.WriteByte(')')
			i = end + 1
		default:
			b.WriteString(regexp.QuoteMeta(pat[i : i+1]))
			i++
		}
	}
}

func findCharClassEnd(s string, start int) int {
	i := start + 1
	if i < len(s) && (s[i] == '!' || s[i] == '^') {
		i++
	}
	if i < len(s) && s[i] == ']' {
		i++
	}
	for ; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == ']' {
			return i
		}
	}
	return -1
}

func findMatchingBrace(s string, start int) int {
	depth := 0
	for i := start; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '{' {
			depth++
		} else if s[i] == '}' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func splitTopLevelCommas(s string) []string {
	var parts []string
	depth := 0
	segStart := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		switch s[i] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, s[segStart:i])
				segStart = i + 1
			}
		}
	}
	parts = append(parts, s[segStart:])
	return parts
}

func parseNumericBraceRange(s string) (int, int, bool) {
	a, b, ok := strings.Cut(s, "..")
	if !ok || a == "" || b == "" || strings.Contains(b, "..") {
		return 0, 0, false
	}
	// Leading zeros (other than "0" / "-0") are not valid numeric ranges in EditorConfig spec.
	if hasLeadingZero(a) || hasLeadingZero(b) {
		return 0, 0, false
	}
	lo, err1 := strconv.Atoi(a)
	hi, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	if lo > hi {
		lo, hi = hi, lo
	}
	if hi-lo > 1000 {
		return 0, 0, false
	}
	return lo, hi, true
}

func hasLeadingZero(s string) bool {
	s = strings.TrimPrefix(s, "-")
	return len(s) > 1 && s[0] == '0'
}

func writeNumericRangeRegex(b *strings.Builder, lo, hi int) {
	b.WriteString(`(?:`)
	for n := lo; n <= hi; n++ {
		if n > lo {
			b.WriteByte('|')
		}
		b.WriteString(strconv.Itoa(n))
	}
	b.WriteByte(')')
}
