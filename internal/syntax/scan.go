package syntax

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// LanguageFamily maps a file path to a normalized language family suitable for
// cross-file completion grouping (for example ".ts"/".tsx"/".js" share "js" and
// ".c"/".h"/".cpp"/".hpp" share "c"). Prose and data formats return "".
func LanguageFamily(path string) string {
	lang := LanguageID(path)
	switch lang {
	case "go":
		return "go"
	case "python":
		return "python"
	case "javascript", "typescript", "tsx":
		return "js"
	case "rust":
		return "rust"
	case "c", "cpp":
		return "c"
	case "java":
		return "java"
	case "kotlin":
		return "kotlin"
	case "swift":
		return "swift"
	case "ruby":
		return "ruby"
	case "php":
		return "php"
	case "lua":
		return "lua"
	case "zig":
		return "zig"
	case "bash":
		return "bash"
	case "sql":
		return "sql"
	case "protobuf":
		return "protobuf"
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".cs":
		return "csharp"
	case ".scala":
		return "scala"
	case ".dart":
		return "dart"
	}
	return ""
}

// IsCodeLanguage reports whether path belongs to a programming language family
// that should participate in same-language cross-file AST/declaration indexing.
// Markdown, plain text, JSON, YAML, TOML, XML, logs, and unknown files return false.
func IsCodeLanguage(path string) bool {
	return LanguageFamily(path) != ""
}

// SameLanguageFamily reports whether pathA and pathB belong to the same
// programming language family (and neither is a prose/data/unknown file).
func SameLanguageFamily(pathA, pathB string) bool {
	fa := LanguageFamily(pathA)
	if fa == "" {
		return false
	}
	return fa == LanguageFamily(pathB)
}

type commentStyle uint8

const (
	commentCStyle   commentStyle = 1 << iota // // and /* ... */
	commentHash                              // # line comments
	commentDashDash                          // -- line comments
	commentPyTriple                          // """...""" and '''...'''
	commentBacktick                          // `...` strings/templates
)

func commentStyleForPath(path string) commentStyle {
	switch LanguageID(path) {
	case "python":
		return commentHash | commentPyTriple
	case "bash", "ruby", "yaml", "toml", "makefile", "dockerfile":
		return commentHash | commentBacktick
	case "sql", "lua":
		return commentDashDash | commentCStyle
	case "go", "javascript", "typescript", "tsx":
		return commentCStyle | commentBacktick
	case "rust", "c", "cpp", "java", "kotlin", "swift", "zig", "protobuf", "css":
		return commentCStyle
	case "php":
		return commentCStyle | commentHash
	default:
		return commentCStyle | commentHash
	}
}

// isCodeIdentStartRune accepts programming identifier starts while excluding
// CJK/natural-language prose scripts so comments or prose in unknown files
// never leak into code completion.
func isCodeIdentStartRune(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' {
		return true
	}
	if r < 0x80 {
		return false
	}
	if !unicode.IsLetter(r) {
		return false
	}
	return !isProseScriptRune(r)
}

func isCodeIdentContinueRune(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
		return true
	}
	if r < 0x80 {
		return false
	}
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
		return false
	}
	return !isProseScriptRune(r)
}

func isProseScriptRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r)
}

// LexStateKind identifies a multi-line lexical construct active at a byte boundary.
type LexStateKind uint8

const (
	LexStateCode LexStateKind = iota
	LexStateBlockComment
	LexStateBacktickString
	LexStateTripleDoubleString
	LexStateTripleSingleString
)

// LexState captures the multi-line lexical context (such as an open block
// comment or raw/triple-quoted string) entering a bounded scan window.
type LexState struct {
	Kind              LexStateKind
	BlockCommentDepth int
}

// ScanCodeLexState scans prefix for path's language and returns the multi-line
// lexical state active at len(prefix), so a subsequent windowed scan starting
// at len(prefix) never mistakes block comment or multi-line string contents
// for executable code.
func ScanCodeLexState(path, prefix string) LexState {
	style := commentStyleForPath(path)
	lang := LanguageID(path)
	isRust := lang == "rust"
	isGo := lang == "go"
	n := len(prefix)
	i := 0
	state := LexState{}

	for i < n {
		switch state.Kind {
		case LexStateBlockComment:
			if isRust && prefix[i] == '/' && i+1 < n && prefix[i+1] == '*' {
				state.BlockCommentDepth++
				i += 2
				continue
			}
			if prefix[i] == '*' && i+1 < n && prefix[i+1] == '/' {
				i += 2
				if isRust && state.BlockCommentDepth > 1 {
					state.BlockCommentDepth--
				} else {
					state = LexState{}
				}
				continue
			}
			i++
			continue
		case LexStateBacktickString:
			if !isGo && prefix[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if prefix[i] == '`' {
				state = LexState{}
			}
			i++
			continue
		case LexStateTripleDoubleString:
			if prefix[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if i+2 < n && prefix[i] == '"' && prefix[i+1] == '"' && prefix[i+2] == '"' {
				state = LexState{}
				i += 3
				continue
			}
			i++
			continue
		case LexStateTripleSingleString:
			if prefix[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if i+2 < n && prefix[i] == '\'' && prefix[i+1] == '\'' && prefix[i+2] == '\'' {
				state = LexState{}
				i += 3
				continue
			}
			i++
			continue
		}

		ch := prefix[i]
		// Line comments: //
		if style&commentCStyle != 0 && ch == '/' && i+1 < n && prefix[i+1] == '/' {
			i += 2
			for i < n && prefix[i] != '\n' {
				i++
			}
			continue
		}
		// Block comments: /* ... */
		if style&commentCStyle != 0 && ch == '/' && i+1 < n && prefix[i+1] == '*' {
			state = LexState{Kind: LexStateBlockComment, BlockCommentDepth: 1}
			i += 2
			continue
		}
		// Hash line comments: #
		if style&commentHash != 0 && ch == '#' {
			i++
			for i < n && prefix[i] != '\n' {
				i++
			}
			continue
		}
		// Double-dash line comments: --
		if style&commentDashDash != 0 && ch == '-' && i+1 < n && prefix[i+1] == '-' {
			i += 2
			for i < n && prefix[i] != '\n' {
				i++
			}
			continue
		}
		// Python triple-quoted strings/docstrings
		if style&commentPyTriple != 0 && (ch == '"' || ch == '\'') && i+2 < n && prefix[i+1] == ch && prefix[i+2] == ch {
			if ch == '"' {
				state = LexState{Kind: LexStateTripleDoubleString}
			} else {
				state = LexState{Kind: LexStateTripleSingleString}
			}
			i += 3
			continue
		}
		// Single-line double-quoted strings
		if ch == '"' {
			i++
			for i < n {
				if prefix[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if prefix[i] == '"' {
					i++
					break
				}
				if prefix[i] == '\n' {
					break
				}
				i++
			}
			continue
		}
		// Single-line single-quoted strings/chars (skip Rust lifetimes)
		if ch == '\'' {
			if isRust && i+1 < n && (prefix[i+1] == '_' || (prefix[i+1] >= 'a' && prefix[i+1] <= 'z') || (prefix[i+1] >= 'A' && prefix[i+1] <= 'Z')) {
				if i+2 >= n || prefix[i+2] != '\'' {
					i++
					continue
				}
			}
			i++
			for i < n {
				if prefix[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if prefix[i] == '\'' {
					i++
					break
				}
				if prefix[i] == '\n' {
					break
				}
				i++
			}
			continue
		}
		// Multi-line backtick strings/templates
		if style&commentBacktick != 0 && ch == '`' {
			state = LexState{Kind: LexStateBacktickString}
			i++
			continue
		}
		i++
	}
	return state
}

// ScanCodeIdentifiers scans src for code identifiers while skipping line/block
// comments and string/char literals according to path's language syntax.
// For each identifier outside [excludeStart, excludeEnd], emit receives its
// offset, whether it immediately follows a member operator (. / -> / ::),
// whether it is followed by '(', and the preceding receiver identifier if any.
func ScanCodeIdentifiers(path, src string, baseOffset, excludeStart, excludeEnd int, emit func(word string, offset int, isMember, isCall bool, owner string)) {
	ScanCodeIdentifiersWithState(path, src, LexState{}, baseOffset, excludeStart, excludeEnd, emit)
}

// ScanCodeIdentifiersWithState scans src starting from initState (computed for
// text preceding a bounded window via ScanCodeLexState), skipping comments and
// string literals even when they opened before the window started.
func ScanCodeIdentifiersWithState(path, src string, initState LexState, baseOffset, excludeStart, excludeEnd int, emit func(word string, offset int, isMember, isCall bool, owner string)) {
	style := commentStyleForPath(path)
	lang := LanguageID(path)
	isRust := lang == "rust"
	isGo := lang == "go"
	n := len(src)
	i := 0
	lastIdent := ""
	pendingMember := false
	pendingOwner := ""

	// Consume any multi-line construct already open at the start of src.
	switch initState.Kind {
	case LexStateBlockComment:
		depth := max(1, initState.BlockCommentDepth)
		for i < n && depth > 0 {
			if isRust && src[i] == '/' && i+1 < n && src[i+1] == '*' {
				depth++
				i += 2
				continue
			}
			if src[i] == '*' && i+1 < n && src[i+1] == '/' {
				depth--
				i += 2
				continue
			}
			i++
		}
	case LexStateBacktickString:
		for i < n {
			if !isGo && src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if src[i] == '`' {
				i++
				break
			}
			i++
		}
	case LexStateTripleDoubleString:
		for i < n {
			if src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if i+2 < n && src[i] == '"' && src[i+1] == '"' && src[i+2] == '"' {
				i += 3
				break
			}
			i++
		}
	case LexStateTripleSingleString:
		for i < n {
			if src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if i+2 < n && src[i] == '\'' && src[i+1] == '\'' && src[i+2] == '\'' {
				i += 3
				break
			}
			i++
		}
	}

	for i < n {
		ch := src[i]

		// Line comments: //
		if style&commentCStyle != 0 && ch == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			pendingMember = false
			pendingOwner = ""
			continue
		}
		// Block comments: /* ... */ (supports Rust nested block comments)
		if style&commentCStyle != 0 && ch == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			depth := 1
			for i < n && depth > 0 {
				if isRust && src[i] == '/' && i+1 < n && src[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				i++
			}
			continue
		}
		// Hash line comments: #
		if style&commentHash != 0 && ch == '#' {
			i++
			for i < n && src[i] != '\n' {
				i++
			}
			pendingMember = false
			pendingOwner = ""
			continue
		}
		// Double-dash line comments: --
		if style&commentDashDash != 0 && ch == '-' && i+1 < n && src[i+1] == '-' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			pendingMember = false
			pendingOwner = ""
			continue
		}
		// Python triple-quoted strings/docstrings
		if style&commentPyTriple != 0 && (ch == '"' || ch == '\'') && i+2 < n && src[i+1] == ch && src[i+2] == ch {
			q := ch
			i += 3
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if i+2 < n && src[i] == q && src[i+1] == q && src[i+2] == q {
					i += 3
					break
				}
				i++
			}
			lastIdent = ""
			pendingMember = false
			pendingOwner = ""
			continue
		}
		// Double-quoted strings
		if ch == '"' {
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if src[i] == '"' {
					i++
					break
				}
				if src[i] == '\n' {
					break
				}
				i++
			}
			lastIdent = ""
			pendingMember = false
			pendingOwner = ""
			continue
		}
		// Single-quoted strings/chars (skip Rust lifetimes like 'a / 'static)
		if ch == '\'' {
			if isRust && i+1 < n && (src[i+1] == '_' || (src[i+1] >= 'a' && src[i+1] <= 'z') || (src[i+1] >= 'A' && src[i+1] <= 'Z')) {
				if i+2 >= n || src[i+2] != '\'' {
					i++
					continue
				}
			}
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if src[i] == '\'' {
					i++
					break
				}
				if src[i] == '\n' {
					break
				}
				i++
			}
			lastIdent = ""
			pendingMember = false
			pendingOwner = ""
			continue
		}
		// Backtick raw/template strings
		if style&commentBacktick != 0 && ch == '`' {
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n && LanguageID(path) != "go" {
					i += 2
					continue
				}
				if src[i] == '`' {
					i++
					break
				}
				i++
			}
			lastIdent = ""
			pendingMember = false
			pendingOwner = ""
			continue
		}

		// Member operators: ., ->, ::
		if ch == '.' {
			pendingMember = true
			pendingOwner = lastIdent
			i++
			continue
		}
		if ch == '-' && i+1 < n && src[i+1] == '>' {
			pendingMember = true
			pendingOwner = lastIdent
			i += 2
			continue
		}
		if ch == ':' && i+1 < n && src[i+1] == ':' {
			pendingMember = true
			pendingOwner = lastIdent
			i += 2
			continue
		}

		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			if ch == '\n' {
				lastIdent = ""
			}
			i++
			continue
		}

		r, sz := utf8.DecodeRuneInString(src[i:])
		if !isCodeIdentStartRune(r) {
			lastIdent = ""
			pendingMember = false
			pendingOwner = ""
			i += sz
			continue
		}

		start := i
		i += sz
		for i < n {
			r2, sz2 := utf8.DecodeRuneInString(src[i:])
			if !isCodeIdentContinueRune(r2) {
				break
			}
			i += sz2
		}
		word := src[start:i]
		isMem := pendingMember
		owner := pendingOwner
		pendingMember = false
		pendingOwner = ""
		lastIdent = word

		// Check whether this identifier is immediately followed by '(' (call / method).
		j := i
		for j < n && (src[j] == ' ' || src[j] == '\t') {
			j++
		}
		isCall := j < n && src[j] == '('

		wordLen := i - start
		if wordLen < 2 || wordLen > 80 {
			continue
		}
		absStart := baseOffset + start
		absEnd := baseOffset + i
		if excludeStart >= 0 && absStart <= excludeEnd && absEnd >= excludeStart {
			continue
		}
		emit(word, absStart, isMem, isCall, owner)
	}
}

// ScanCodeDeclarations performs a lightweight comment- and string-stripped
// declaration & member symbol extraction for code languages that do not have a
// bundled Tree-sitter grammar (such as Java, C++, Kotlin, Swift, PHP, Ruby).
func ScanCodeDeclarations(path string, src []byte) []CompletionSymbol {
	if len(src) == 0 || !IsCodeLanguage(path) {
		return nil
	}
	text := string(src)
	kwSet := make(map[string]bool, 64)
	for _, kw := range KeywordsForPath(path) {
		kwSet[kw] = true
	}

	seen := make(map[string]int, 64)
	out := make([]CompletionSymbol, 0, 64)
	add := func(name string, kind int, detail, owner string, isMember bool, offset int) {
		if !isCompletionIdent(name) || kwSet[name] {
			return
		}
		if idx, ok := seen[name]; ok {
			if isMember {
				out[idx].IsMember = true
			}
			if owner != "" {
				out[idx].addOwner(owner)
			}
			if kindPriority(kind) > kindPriority(out[idx].Kind) {
				out[idx].Kind = kind
				out[idx].Detail = detail
				out[idx].Offset = offset
			}
			return
		}
		if len(out) >= maxCompletionSymbols {
			return
		}
		sym := CompletionSymbol{
			Name:     name,
			Kind:     kind,
			Detail:   detail,
			Owner:    owner,
			IsMember: isMember,
			Offset:   offset,
		}
		if owner != "" {
			sym.Owners = []string{owner}
		}
		seen[name] = len(out)
		out = append(out, sym)
	}

	var prevWord string
	ScanCodeIdentifiers(path, text, 0, -1, -1, func(word string, off int, isMember, isCall bool, owner string) {
		defer func() { prevWord = word }()
		if kwSet[word] {
			return
		}
		switch prevWord {
		case "class":
			add(word, kindClass, "class", "", false, off)
			return
		case "struct":
			add(word, kindStruct, "struct", "", false, off)
			return
		case "interface", "protocol", "trait":
			add(word, kindInterface, "interface", "", false, off)
			return
		case "enum":
			add(word, kindEnum, "enum", "", false, off)
			return
		case "def", "fun", "func", "function", "fn":
			add(word, kindFunction, "func", "", false, off)
			return
		case "package", "namespace", "module":
			add(word, kindModule, "module", "", false, off)
			return
		}
		if isMember {
			if isCall {
				add(word, kindMethod, "method", owner, true, off)
			} else {
				add(word, kindField, "field", owner, true, off)
			}
			return
		}
		if isCall {
			// Method/function declaration or call (e.g. Java `public String getName(` or C++ `void init(`).
			if prevWord != "" && prevWord != "return" && prevWord != "new" && prevWord != "throw" && prevWord != "if" && prevWord != "while" && prevWord != "for" && prevWord != "switch" && prevWord != "catch" {
				add(word, kindMethod, "method", "", true, off)
			}
			return
		}
		// Field/member declaration hint in Java/C++/Kotlin/Swift: `<type> <ident>;` or `<type> <ident> =`
		end := off + len(word)
		j := end
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		if j < len(text) && (text[j] == ';' || text[j] == '=') && prevWord != "" && prevWord != "return" && prevWord != "case" && prevWord != "throw" {
			// Skip control keywords as type prefix.
			switch prevWord {
			case "if", "else", "for", "while", "switch", "do", "try", "catch", "break", "continue", "goto", "delete", "new":
			default:
				add(word, kindField, "field", "", true, off)
			}
		}
	})
	return out
}
