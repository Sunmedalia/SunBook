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
	commentCStyleLine   commentStyle = 1 << iota // // line comments
	commentCStyleBlock                           // /* ... */ block comments
	commentHash                                  // # line comments
	commentDashDash                              // -- line comments
	commentLuaBlock                              // --[[ ... ]] block comments
	commentTripleDouble                          // """...""" multi-line strings/text blocks
	commentTripleSingle                          // '''...''' multi-line strings
	commentBacktick                              // `...` raw/template strings

	commentCStyle = commentCStyleLine | commentCStyleBlock
)

func commentStyleForPath(path string) commentStyle {
	switch LanguageID(path) {
	case "python", "toml":
		return commentHash | commentTripleDouble | commentTripleSingle
	case "bash", "ruby", "yaml", "makefile", "dockerfile":
		return commentHash
	case "sql":
		return commentDashDash | commentCStyleBlock
	case "lua":
		return commentDashDash | commentLuaBlock
	case "go", "javascript", "typescript", "tsx":
		return commentCStyle | commentBacktick
	case "java", "kotlin", "swift":
		return commentCStyle | commentTripleDouble
	case "rust", "c", "cpp", "zig", "protobuf", "css":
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
	LexStateLuaBlockComment
	LexStateBacktickString
	LexStateTripleDoubleString
	LexStateTripleSingleString
	LexStateDoubleString
	LexStateSingleString
)

const maxTemplateNestDepth = 8

// LexState captures the multi-line lexical context (such as an open block
// comment, raw/triple-quoted string, continued quoted string, or nested JS/TS
// template interpolation) entering a bounded scan window.
type LexState struct {
	Kind              LexStateKind
	BlockCommentDepth int
	TemplateDepth     int
	TemplateBraces    [maxTemplateNestDepth]int
}

// ScanCodeLexState scans prefix for path's language and returns the multi-line
// lexical state active at len(prefix), so a subsequent windowed scan starting
// at len(prefix) never mistakes block comment or multi-line string contents
// for executable code.
func ScanCodeLexState(path, prefix string) LexState {
	return scanCodeCore(path, prefix, LexState{}, 0, -1, -1, nil, nil)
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
	scanCodeCore(path, src, initState, baseOffset, excludeStart, excludeEnd, emit, nil)
}

func scanCodeCore(
	path, src string,
	state LexState,
	baseOffset, excludeStart, excludeEnd int,
	emit func(word string, offset int, isMember, isCall bool, owner string),
	onPunct func(ch byte, offset int),
) LexState {
	style := commentStyleForPath(path)
	lang := LanguageID(path)
	isRust := lang == "rust"
	isGo := lang == "go"
	isTemplateBacktick := lang == "javascript" || lang == "typescript" || lang == "tsx"
	n := len(src)
	i := 0
	lastIdent := ""
	pendingMember := false
	pendingOwner := ""

	resetMember := func() {
		lastIdent = ""
		pendingMember = false
		pendingOwner = ""
	}

	for i < n {
		switch state.Kind {
		case LexStateBlockComment:
			if isRust && src[i] == '/' && i+1 < n && src[i+1] == '*' {
				state.BlockCommentDepth++
				i += 2
				continue
			}
			if src[i] == '*' && i+1 < n && src[i+1] == '/' {
				i += 2
				if isRust && state.BlockCommentDepth > 1 {
					state.BlockCommentDepth--
				} else {
					state.Kind = LexStateCode
					state.BlockCommentDepth = 0
				}
				continue
			}
			i++
			continue
		case LexStateLuaBlockComment:
			if src[i] == ']' && i+1 < n && src[i+1] == ']' {
				i += 2
				state.Kind = LexStateCode
				continue
			}
			i++
			continue
		case LexStateBacktickString:
			if !isGo && src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if isTemplateBacktick && src[i] == '$' && i+1 < n && src[i+1] == '{' {
				if state.TemplateDepth < maxTemplateNestDepth {
					state.TemplateBraces[state.TemplateDepth] = 0
					state.TemplateDepth++
					state.Kind = LexStateCode
					resetMember()
					i += 2
					continue
				}
			}
			if src[i] == '`' {
				state.Kind = LexStateCode
				resetMember()
			}
			i++
			continue
		case LexStateTripleDoubleString:
			if src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if i+2 < n && src[i] == '"' && src[i+1] == '"' && src[i+2] == '"' {
				state.Kind = LexStateCode
				resetMember()
				i += 3
				continue
			}
			i++
			continue
		case LexStateTripleSingleString:
			if src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if i+2 < n && src[i] == '\'' && src[i+1] == '\'' && src[i+2] == '\'' {
				state.Kind = LexStateCode
				resetMember()
				i += 3
				continue
			}
			i++
			continue
		case LexStateDoubleString:
			if src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if src[i] == '"' {
				state.Kind = LexStateCode
				resetMember()
				i++
				continue
			}
			if src[i] == '\n' {
				state.Kind = LexStateCode
				resetMember()
				i++
				continue
			}
			i++
			continue
		case LexStateSingleString:
			if src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if src[i] == '\'' {
				state.Kind = LexStateCode
				resetMember()
				i++
				continue
			}
			if src[i] == '\n' {
				state.Kind = LexStateCode
				resetMember()
				i++
				continue
			}
			i++
			continue
		}

		ch := src[i]

		// Line comments: //
		if style&commentCStyleLine != 0 && ch == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			pendingMember = false
			pendingOwner = ""
			continue
		}
		// Block comments: /* ... */ (supports Rust nested block comments)
		if style&commentCStyleBlock != 0 && ch == '/' && i+1 < n && src[i+1] == '*' {
			state.Kind = LexStateBlockComment
			state.BlockCommentDepth = 1
			i += 2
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
		// Lua block comments: --[[ ... ]] (must precede -- line comment check)
		if style&commentLuaBlock != 0 && ch == '-' && i+3 < n && src[i+1] == '-' && src[i+2] == '[' && src[i+3] == '[' {
			state.Kind = LexStateLuaBlockComment
			i += 4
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
		// Triple-quoted strings / text blocks (Python, Java, Kotlin, Swift, TOML)
		if style&commentTripleDouble != 0 && ch == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"' {
			state.Kind = LexStateTripleDoubleString
			resetMember()
			i += 3
			continue
		}
		if style&commentTripleSingle != 0 && ch == '\'' && i+2 < n && src[i+1] == '\'' && src[i+2] == '\'' {
			state.Kind = LexStateTripleSingleString
			resetMember()
			i += 3
			continue
		}
		// Double-quoted strings (supports trailing '\' + '\n' continuation across window boundary)
		if ch == '"' {
			state.Kind = LexStateDoubleString
			resetMember()
			i++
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
			state.Kind = LexStateSingleString
			resetMember()
			i++
			continue
		}
		// Backtick raw/template strings
		if style&commentBacktick != 0 && ch == '`' {
			state.Kind = LexStateBacktickString
			resetMember()
			i++
			continue
		}

		// Track nested braces inside JS/TS template string interpolations `${...}`.
		if isTemplateBacktick && state.TemplateDepth > 0 {
			if ch == '{' {
				state.TemplateBraces[state.TemplateDepth-1]++
				if onPunct != nil {
					onPunct(ch, baseOffset+i)
				}
				resetMember()
				i++
				continue
			}
			if ch == '}' {
				if state.TemplateBraces[state.TemplateDepth-1] > 0 {
					state.TemplateBraces[state.TemplateDepth-1]--
					if onPunct != nil {
						onPunct(ch, baseOffset+i)
					}
				} else {
					state.TemplateDepth--
					state.Kind = LexStateBacktickString
				}
				resetMember()
				i++
				continue
			}
		}

		// Fast path when only tracking multi-line lexical state.
		if emit == nil && onPunct == nil {
			i++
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
			if onPunct != nil && sz == 1 {
				onPunct(ch, baseOffset+i)
			}
			resetMember()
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

		if emit == nil {
			continue
		}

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
	return state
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
	add := func(name string, kind int, detail, owner string, isMember bool, offset int, extraOwners ...string) {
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
			for _, eo := range extraOwners {
				out[idx].addOwner(eo)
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
			IsMember: isMember,
			Offset:   offset,
		}
		if owner != "" {
			sym.addOwner(owner)
		}
		for _, eo := range extraOwners {
			sym.addOwner(eo)
		}
		seen[name] = len(out)
		out = append(out, sym)
	}

	type typeScope struct {
		name string
		kind int
		depth int
	}
	var (
		prevWord        string
		prevPunct       byte
		braceDepth      int
		parenDepth      int
		inFieldInit     bool
		pendingType     string
		pendingTypeKind int
		typeStack       []typeScope
	)

	inTypeBody := func() (typeScope, bool) {
		if len(typeStack) == 0 {
			return typeScope{}, false
		}
		top := typeStack[len(typeStack)-1]
		return top, braceDepth == top.depth
	}
	enclosingType := func() string {
		if len(typeStack) == 0 {
			return ""
		}
		return typeStack[len(typeStack)-1].name
	}

	onPunct := func(ch byte, _ int) {
		prevPunct = ch
		switch ch {
		case '{':
			braceDepth++
			if pendingType != "" {
				typeStack = append(typeStack, typeScope{name: pendingType, kind: pendingTypeKind, depth: braceDepth})
				pendingType = ""
				pendingTypeKind = 0
			}
			inFieldInit = false
			prevWord = ""
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
			for len(typeStack) > 0 && braceDepth < typeStack[len(typeStack)-1].depth {
				typeStack = typeStack[:len(typeStack)-1]
			}
			pendingType = ""
			pendingTypeKind = 0
			inFieldInit = false
			prevWord = ""
		case '(':
			parenDepth++
			prevWord = ""
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
		case ';':
			pendingType = ""
			pendingTypeKind = 0
			inFieldInit = false
			prevWord = ""
		case '=':
			if _, ok := inTypeBody(); ok && parenDepth == 0 {
				inFieldInit = true
			}
		}
	}

	scanCodeCore(path, text, LexState{}, 0, -1, -1, func(word string, off int, isMember, isCall bool, owner string) {
		curPrevWord := prevWord
		curPrevPunct := prevPunct
		defer func() {
			prevWord = word
			prevPunct = 0
		}()
		if kwSet[word] {
			return
		}
		switch curPrevWord {
		case "class", "record":
			add(word, kindClass, "class", "", false, off)
			pendingType = word
			pendingTypeKind = kindClass
			return
		case "struct":
			add(word, kindStruct, "struct", "", false, off)
			pendingType = word
			pendingTypeKind = kindStruct
			return
		case "interface", "protocol", "trait":
			add(word, kindInterface, "interface", "", false, off)
			pendingType = word
			pendingTypeKind = kindInterface
			return
		case "enum":
			add(word, kindEnum, "enum", "", false, off)
			pendingType = word
			pendingTypeKind = kindEnum
			return
		case "def", "fun", "func", "function", "fn":
			if scope, ok := inTypeBody(); ok {
				add(word, kindMethod, ownerDetail(scope.name, "method"), scope.name, true, off, "this", "self")
			} else {
				add(word, kindFunction, "func", "", false, off)
			}
			return
		case "package", "namespace", "module":
			add(word, kindModule, "module", "", false, off)
			return
		}
		if isMember {
			effOwner := owner
			var extra []string
			if (owner == "this" || owner == "self" || owner == "cls") && enclosingType() != "" {
				effOwner = enclosingType()
				extra = append(extra, owner)
			}
			if isCall {
				add(word, kindMethod, ownerDetail(effOwner, "method"), effOwner, true, off, extra...)
			} else {
				add(word, kindField, ownerDetail(effOwner, "field"), effOwner, true, off, extra...)
			}
			return
		}
		if isCall {
			if parenDepth > 0 || inFieldInit || curPrevWord == "" || isControlKeyword(curPrevWord) || curPrevPunct == '=' || curPrevPunct == '(' {
				return
			}
			if scope, ok := inTypeBody(); ok {
				add(word, kindMethod, ownerDetail(scope.name, "method"), scope.name, true, off, "this", "self")
			} else if braceDepth == 0 {
				add(word, kindFunction, "func", "", false, off)
			}
			return
		}
		// Field/member or enum constant declaration inside a type body.
		scope, ok := inTypeBody()
		if !ok || parenDepth > 0 || inFieldInit {
			return
		}
		if scope.kind == kindEnum && (curPrevWord == "" || curPrevPunct == ',' || curPrevPunct == '{') {
			add(word, kindEnumMember, ownerDetail(scope.name, "enum"), scope.name, true, off)
			return
		}
		if curPrevWord == "" || isControlKeyword(curPrevWord) || curPrevPunct == '=' || curPrevPunct == '(' {
			return
		}
		end := off + len(word)
		j := end
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		if j < len(text) && (text[j] == ';' || text[j] == '=' || text[j] == ',' || text[j] == ':') {
			add(word, kindField, ownerDetail(scope.name, "field"), scope.name, true, off, "this", "self")
		}
	}, onPunct)
	return out
}

func isControlKeyword(w string) bool {
	switch w {
	case "return", "new", "throw", "if", "else", "for", "while", "switch", "case", "do", "try", "catch", "break", "continue", "goto", "delete", "yield", "await":
		return true
	}
	return false
}
