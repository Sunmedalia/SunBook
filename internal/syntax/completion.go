package syntax

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/odvcencio/gotreesitter"
)

// CompletionSymbol describes a declared symbol extracted from a Tree-sitter AST
// for fast, LSP-independent code completion.
// Kind follows LSP CompletionItemKind numbering.
type CompletionSymbol struct {
	Name   string
	Kind   int
	Detail string
	Offset int
}

const (
	maxCompletionWalkNodes = 6000
	maxCompletionSymbols   = 1000
)

// LSP CompletionItemKind subset used by AST and keyword completion.
const (
	kindMethod    = 2
	kindFunction  = 3
	kindField     = 5
	kindVariable  = 6
	kindClass     = 7
	kindInterface = 8
	kindModule    = 9
	kindEnum      = 13
	kindConstant  = 21
	kindStruct    = 22
)

// LanguageID returns a normalized lowercase language identifier for path,
// covering Tree-sitter languages plus common code/config extensions.
func LanguageID(path string) string {
	if spec := lookupSpec(path); spec != nil {
		return spec.name
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".md", ".markdown":
		return "markdown"
	case ".cpp", ".cc", ".cxx", ".hpp", ".hh", ".hxx":
		return "cpp"
	case ".java":
		return "java"
	case ".kt", ".kts":
		return "kotlin"
	case ".swift":
		return "swift"
	case ".rb":
		return "ruby"
	case ".php":
		return "php"
	case ".sql":
		return "sql"
	case ".html", ".htm":
		return "html"
	case ".css", ".scss", ".less":
		return "css"
	case ".xml", ".svg":
		return "xml"
	case ".lua":
		return "lua"
	case ".zig":
		return "zig"
	case ".proto":
		return "protobuf"
	case ".mk":
		return "makefile"
	}
	switch strings.ToLower(filepath.Base(path)) {
	case "dockerfile":
		return "dockerfile"
	case "makefile", "gnumakefile":
		return "makefile"
	}
	return ""
}

// CompletionSymbols extracts declared identifiers (functions, methods, types,
// structs, classes, constants, variables, parameters, fields) from the parsed
// Tree-sitter AST. Traversal is bounded to keep large files responsive.
func (d *Document) CompletionSymbols() []CompletionSymbol {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tree == nil || d.tree.RootNode() == nil || len(d.source) == 0 {
		return nil
	}
	seen := make(map[string]int, 64)
	out := make([]CompletionSymbol, 0, 64)
	add := func(name string, kind int, detail string, offset int) {
		name = strings.TrimSpace(name)
		if !isCompletionIdent(name) {
			return
		}
		if idx, ok := seen[name]; ok {
			// Prefer a more specific declaration kind over generic variable/field.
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
		seen[name] = len(out)
		out = append(out, CompletionSymbol{
			Name:   name,
			Kind:   kind,
			Detail: detail,
			Offset: offset,
		})
	}

	stack := []*gotreesitter.Node{d.tree.RootNode()}
	visited := 0
	for len(stack) > 0 && visited < maxCompletionWalkNodes && len(out) < maxCompletionSymbols {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n == nil {
			continue
		}
		visited++
		collectNodeCompletionSymbols(n, d.lang, d.source, add)
		count := n.NamedChildCount()
		for i := count - 1; i >= 0; i-- {
			if ch := n.NamedChild(i); ch != nil {
				stack = append(stack, ch)
			}
		}
	}
	return out
}

func kindPriority(kind int) int {
	switch kind {
	case kindClass, kindStruct, kindInterface, kindEnum, kindModule:
		return 5
	case kindFunction, kindMethod:
		return 4
	case kindConstant:
		return 3
	case kindField:
		return 2
	case kindVariable:
		return 1
	default:
		return 0
	}
}

func isCompletionIdent(s string) bool {
	if len(s) < 2 || len(s) > 80 {
		return false
	}
	first := true
	for _, r := range s {
		if first {
			first = false
			if !unicode.IsLetter(r) && r != '_' && r != '$' {
				return false
			}
			continue
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '$' && r != '-' {
			return false
		}
	}
	return utf8.ValidString(s)
}

func collectNodeCompletionSymbols(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, add func(string, int, string, int)) {
	nodeType := n.Type(lang)
	off := int(n.StartByte())
	switch nodeType {
	case "function_declaration", "generator_function_declaration", "function_item":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindFunction, "func", off)
		}
	case "method_declaration", "method_definition":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindMethod, "method", off)
		}
	case "function_definition":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindFunction, "func", off)
		} else if decl := n.ChildByFieldName("declarator", lang); decl != nil {
			if name := extractCDeclaratorName(decl, lang, source); name != "" {
				add(name, kindFunction, "func", off)
			}
		}
	case "type_spec":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			kind, detail := kindClass, "type"
			if tn := n.ChildByFieldName("type", lang); tn != nil {
				switch tn.Type(lang) {
				case "struct_type":
					kind, detail = kindStruct, "struct"
				case "interface_type":
					kind, detail = kindInterface, "interface"
				}
			}
			add(name, kind, detail, off)
		}
	case "class_definition", "class_declaration":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindClass, "class", off)
		}
	case "struct_item", "struct_specifier":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindStruct, "struct", off)
		}
	case "interface_declaration", "trait_item":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindInterface, "interface", off)
		}
	case "enum_item", "enum_declaration", "enum_specifier":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindEnum, "enum", off)
		}
	case "type_alias_declaration", "type_item", "type_definition":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindClass, "type", off)
		} else if decl := n.ChildByFieldName("declarator", lang); decl != nil {
			if name := extractCDeclaratorName(decl, lang, source); name != "" {
				add(name, kindClass, "type", off)
			}
		}
	case "mod_item", "module", "internal_module", "namespace_declaration", "package_clause":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindModule, "module", off)
		}
	case "const_spec", "const_item":
		addDirectIdentifiers(n, "name", lang, source, kindConstant, "const", add)
	case "var_spec", "static_item":
		addDirectIdentifiers(n, "name", lang, source, kindVariable, "var", add)
	case "short_var_declaration":
		if left := n.ChildByFieldName("left", lang); left != nil {
			addIdentifierList(left, lang, source, kindVariable, "var", add)
		}
	case "variable_declarator", "let_declaration":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			kind, detail := kindVariable, "var"
			if val := n.ChildByFieldName("value", lang); val != nil {
				vk := val.Type(lang)
				if vk == "arrow_function" || vk == "function_expression" || vk == "function" {
					kind, detail = kindFunction, "func"
				}
			}
			add(name, kind, detail, off)
		} else if pat := n.ChildByFieldName("pattern", lang); pat != nil && pat.Type(lang) == "identifier" {
			add(pat.Text(source), kindVariable, "let", off)
		}
	case "assignment":
		if left := n.ChildByFieldName("left", lang); left != nil && left.Type(lang) == "identifier" {
			add(left.Text(source), kindVariable, "var", off)
		}
	case "variable_assignment":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindVariable, "var", off)
		}
	case "parameter_declaration", "typed_parameter", "default_parameter", "required_parameter", "optional_parameter", "parameter":
		addDirectIdentifiers(n, "name", lang, source, kindVariable, "param", add)
		if pat := n.ChildByFieldName("pattern", lang); pat != nil && pat.Type(lang) == "identifier" {
			add(pat.Text(source), kindVariable, "param", off)
		}
	case "field_declaration", "public_field_definition", "property_signature":
		addDirectIdentifiers(n, "name", lang, source, kindField, "field", add)
	case "declaration":
		if decl := n.ChildByFieldName("declarator", lang); decl != nil {
			if name := extractCDeclaratorName(decl, lang, source); name != "" {
				add(name, kindVariable, "var", off)
			}
		}
	case "pair", "block_mapping_pair":
		keyNode := n.ChildByFieldName("key", lang)
		if keyNode == nil && n.NamedChildCount() > 0 {
			keyNode = n.NamedChild(0)
		}
		if keyNode != nil {
			key := strings.Trim(keyNode.Text(source), `"'`)
			add(key, kindField, "key", off)
		}
	}
}

func addDirectIdentifiers(n *gotreesitter.Node, field string, lang *gotreesitter.Language, source []byte, kind int, detail string, add func(string, int, string, int)) {
	if child := n.ChildByFieldName(field, lang); child != nil {
		if child.Type(lang) == "identifier" || child.Type(lang) == "field_identifier" || child.Type(lang) == "property_identifier" {
			add(child.Text(source), kind, detail, int(child.StartByte()))
			return
		}
		addIdentifierList(child, lang, source, kind, detail, add)
		return
	}
	count := n.NamedChildCount()
	for i := 0; i < count; i++ {
		ch := n.NamedChild(i)
		if ch == nil {
			continue
		}
		switch ch.Type(lang) {
		case "identifier", "field_identifier", "property_identifier":
			add(ch.Text(source), kind, detail, int(ch.StartByte()))
		}
	}
}

func addIdentifierList(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, kind int, detail string, add func(string, int, string, int)) {
	if n == nil {
		return
	}
	if n.Type(lang) == "identifier" {
		add(n.Text(source), kind, detail, int(n.StartByte()))
		return
	}
	count := n.NamedChildCount()
	for i := 0; i < count; i++ {
		ch := n.NamedChild(i)
		if ch != nil && ch.Type(lang) == "identifier" {
			add(ch.Text(source), kind, detail, int(ch.StartByte()))
		}
	}
}

var languageKeywords = map[string][]string{
	"go": {
		"break", "case", "chan", "const", "continue", "default", "defer", "else",
		"fallthrough", "for", "func", "go", "goto", "if", "import", "interface",
		"map", "package", "range", "return", "select", "struct", "switch", "type", "var",
		"true", "false", "nil", "iota", "any", "bool", "byte", "comparable",
		"error", "float32", "float64", "int", "int8", "int16", "int32", "int64",
		"rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
		"append", "cap", "clear", "close", "copy", "delete", "len", "make", "max", "min", "new", "panic", "recover",
	},
	"python": {
		"False", "None", "True", "and", "as", "assert", "async", "await", "break",
		"class", "continue", "def", "del", "elif", "else", "except", "finally",
		"for", "from", "global", "if", "import", "in", "is", "lambda", "match",
		"nonlocal", "not", "or", "pass", "raise", "return", "try", "while", "with", "yield",
		"dict", "list", "set", "tuple", "str", "int", "float", "bool", "bytes",
		"len", "range", "enumerate", "isinstance", "print", "super", "property", "staticmethod", "classmethod",
	},
	"javascript": {
		"async", "await", "break", "case", "catch", "class", "const", "continue",
		"debugger", "default", "delete", "do", "else", "export", "extends", "false",
		"finally", "for", "from", "function", "if", "import", "in", "instanceof",
		"let", "new", "null", "of", "return", "static", "super", "switch", "this",
		"throw", "true", "try", "typeof", "undefined", "var", "void", "while", "yield",
		"Promise", "Array", "Object", "Map", "Set", "console", "JSON",
	},
	"typescript": {
		"abstract", "any", "as", "async", "await", "boolean", "break", "case", "catch",
		"class", "const", "continue", "declare", "default", "delete", "do", "else",
		"enum", "export", "extends", "false", "finally", "for", "from", "function",
		"if", "implements", "import", "in", "infer", "instanceof", "interface", "is",
		"keyof", "let", "module", "namespace", "never", "new", "null", "number", "of",
		"override", "private", "protected", "public", "readonly", "return", "satisfies",
		"static", "string", "super", "switch", "symbol", "this", "throw", "true", "try",
		"type", "typeof", "undefined", "unknown", "var", "void", "while", "yield",
		"Promise", "Record", "Partial", "Required", "Readonly", "Pick", "Omit",
	},
	"rust": {
		"as", "async", "await", "break", "const", "continue", "crate", "dyn", "else",
		"enum", "extern", "false", "fn", "for", "if", "impl", "in", "let", "loop",
		"match", "mod", "move", "mut", "pub", "ref", "return", "Self", "self",
		"static", "struct", "super", "trait", "true", "type", "unsafe", "use", "where", "while",
		"Option", "Some", "None", "Result", "Ok", "Err", "String", "Vec", "Box", "Arc", "Mutex",
		"bool", "char", "str", "usize", "isize", "i32", "i64", "u32", "u64", "f32", "f64",
	},
	"bash": {
		"case", "do", "done", "elif", "else", "esac", "fi", "for", "function", "if",
		"in", "select", "then", "until", "while", "local", "export", "readonly",
		"return", "exit", "break", "continue", "shift", "trap", "unset", "source",
		"echo", "printf", "read", "test", "true", "false",
	},
	"c": {
		"auto", "break", "case", "char", "const", "continue", "default", "do",
		"double", "else", "enum", "extern", "float", "for", "goto", "if", "inline",
		"int", "long", "register", "restrict", "return", "short", "signed", "sizeof",
		"static", "struct", "switch", "typedef", "union", "unsigned", "void", "volatile", "while",
		"bool", "true", "false", "NULL", "size_t", "uint8_t", "uint16_t", "uint32_t", "uint64_t",
		"int8_t", "int16_t", "int32_t", "int64_t", "printf", "malloc", "calloc", "realloc", "free",
	},
	"cpp": {
		"alignas", "alignof", "auto", "bool", "break", "case", "catch", "char", "class",
		"const", "constexpr", "continue", "default", "delete", "do", "double", "else",
		"enum", "explicit", "extern", "false", "float", "for", "friend", "if", "inline",
		"int", "long", "mutable", "namespace", "new", "noexcept", "nullptr", "operator",
		"override", "private", "protected", "public", "return", "short", "signed", "sizeof",
		"static", "struct", "switch", "template", "this", "throw", "true", "try", "typedef",
		"typename", "union", "unsigned", "using", "virtual", "void", "volatile", "while",
	},
	"sql": {
		"SELECT", "FROM", "WHERE", "JOIN", "LEFT", "RIGHT", "INNER", "OUTER", "ON",
		"GROUP", "BY", "HAVING", "ORDER", "ASC", "DESC", "LIMIT", "OFFSET", "INSERT",
		"INTO", "VALUES", "UPDATE", "SET", "DELETE", "CREATE", "TABLE", "INDEX", "DROP",
		"ALTER", "ADD", "PRIMARY", "KEY", "FOREIGN", "REFERENCES", "NOT", "NULL",
		"DEFAULT", "UNIQUE", "AND", "OR", "IN", "EXISTS", "DISTINCT", "AS", "CASE", "WHEN", "THEN", "ELSE", "END",
	},
	"json": {"true", "false", "null"},
	"yaml": {"true", "false", "null"},
	"toml": {"true", "false"},
}

// KeywordsForPath returns the built-in language keywords for path's language.
func KeywordsForPath(path string) []string {
	lang := LanguageID(path)
	if lang == "tsx" {
		lang = "typescript"
	}
	return languageKeywords[lang]
}
