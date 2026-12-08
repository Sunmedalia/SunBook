package syntax

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/odvcencio/gotreesitter"
)

// CompletionSymbol describes a declared or member symbol extracted from a
// Tree-sitter AST (or lightweight code declaration scan) for fast,
// LSP-independent code completion.
// Kind follows LSP CompletionItemKind numbering.
type CompletionSymbol struct {
	Name     string
	Kind     int
	Detail   string
	Owner    string   // Declared owning type or primary receiver (e.g. "ServerConfig", "App")
	Owners   []string // Observed owning types / receiver variable names for member boosting
	IsMember bool     // True for fields, properties, methods, interface/trait methods, enum variants, and member accesses
	IsLocal  bool     // True when only declared in function/method body or parameter scope
	Offset   int
}

const (
	maxCompletionWalkNodes = 60000
	maxCompletionSymbols   = 2500
	maxSymbolOwners        = 6
)

// HasOwner reports whether this symbol is associated with receiver/type owner.
func (s CompletionSymbol) HasOwner(owner string) bool {
	if owner == "" {
		return false
	}
	if s.Owner == owner {
		return true
	}
	for _, o := range s.Owners {
		if o == owner {
			return true
		}
	}
	return false
}

func (s *CompletionSymbol) addOwner(owner string) {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return
	}
	if s.Owner == "" {
		s.Owner = owner
	}
	for _, existing := range s.Owners {
		if existing == owner {
			return
		}
	}
	if len(s.Owners) < maxSymbolOwners {
		s.Owners = append(s.Owners, owner)
	}
}

// LSP CompletionItemKind subset used by AST and keyword completion.
const (
	kindMethod     = 2
	kindFunction   = 3
	kindField      = 5
	kindVariable   = 6
	kindClass      = 7
	kindInterface  = 8
	kindModule     = 9
	kindProperty   = 10
	kindEnum       = 13
	kindEnumMember = 20
	kindConstant   = 21
	kindStruct     = 22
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

type astWalkFrame struct {
	node   *gotreesitter.Node
	owner  string
	inBody bool
}

type symbolAdder func(name string, kind int, detail, owner string, isMember bool, offset int, extraOwners ...string)

// CompletionSymbols extracts declared identifiers (functions, methods, types,
// structs, classes, interfaces, traits, enums, constants, variables, parameters,
// fields, enum variants) and member accesses from the parsed Tree-sitter AST.
// Pass 1 walks declarations across the entire file first so large files never
// drop trailing types, fields, or methods; Pass 2 walks function/method bodies
// for locals and member usages while pruning comments and string literals.
func (d *Document) CompletionSymbols() []CompletionSymbol {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tree == nil || d.tree.RootNode() == nil || len(d.source) == 0 {
		return nil
	}
	seen := make(map[string]int, 128)
	out := make([]CompletionSymbol, 0, 128)
	// Map Go receiver/parameter variable names (e.g. "a" -> "App") so struct
	// fields can inherit the receiver variable as a secondary owner hint.
	typeReceivers := make(map[string][]string, 16)
	recordTypeReceiver := func(typeName, recvVar string) {
		if typeName == "" || recvVar == "" || typeName == recvVar {
			return
		}
		for _, r := range typeReceivers[typeName] {
			if r == recvVar {
				return
			}
		}
		if len(typeReceivers[typeName]) < 4 {
			typeReceivers[typeName] = append(typeReceivers[typeName], recvVar)
		}
	}

	curInBody := false
	add := func(name string, kind int, detail, owner string, isMember bool, offset int, extraOwners ...string) {
		name = strings.TrimSpace(name)
		if !isCompletionIdent(name) {
			return
		}
		isLocal := !isMember && (detail == "param" || curInBody)
		if idx, ok := seen[name]; ok {
			if isMember {
				out[idx].IsMember = true
			}
			if !isLocal {
				out[idx].IsLocal = false
			}
			if owner != "" {
				out[idx].addOwner(owner)
			}
			for _, eo := range extraOwners {
				out[idx].addOwner(eo)
			}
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
		sym := CompletionSymbol{
			Name:     name,
			Kind:     kind,
			Detail:   detail,
			IsMember: isMember,
			IsLocal:  isLocal,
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

	langName := ""
	if d.spec != nil {
		langName = d.spec.name
	}

	var deferredBodies []astWalkFrame
	visited := 0

	// Pass 1: Walk declaration tree across the entire file, deferring function
	// and method bodies so large files never starve top-level types/fields/methods.
	stack := []astWalkFrame{{node: d.tree.RootNode()}}
	for len(stack) > 0 && visited < maxCompletionWalkNodes && len(out) < maxCompletionSymbols {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n := f.node
		if n == nil {
			continue
		}
		nodeType := n.Type(d.lang)
		if isIgnoredASTSubtree(nodeType) {
			continue
		}
		visited++
		nextOwner := collectNodeCompletionSymbols(n, nodeType, langName, f.owner, f.inBody, d.lang, d.source, add, recordTypeReceiver)
		if nextOwner == "" {
			nextOwner = f.owner
		}
		count := n.NamedChildCount()
		for i := count - 1; i >= 0; i-- {
			ch := n.NamedChild(i)
			if ch == nil {
				continue
			}
			chType := ch.Type(d.lang)
			if isIgnoredASTSubtree(chType) {
				continue
			}
			if isDeferredBodyNode(nodeType, chType, langName) {
				deferredBodies = append(deferredBodies, astWalkFrame{
					node:   ch,
					owner:  nextOwner,
					inBody: true,
				})
				continue
			}
			stack = append(stack, astWalkFrame{
				node:   ch,
				owner:  nextOwner,
				inBody: f.inBody,
			})
		}
	}

	// Pass 2: Walk deferred function/method bodies for locals, self/this fields,
	// and receiver.Field / receiver.Method() member usages.
	curInBody = true
	bodyStack := make([]astWalkFrame, len(deferredBodies))
	for i := range deferredBodies {
		bodyStack[len(deferredBodies)-1-i] = deferredBodies[i]
	}
	for len(bodyStack) > 0 && visited < maxCompletionWalkNodes && len(out) < maxCompletionSymbols {
		f := bodyStack[len(bodyStack)-1]
		bodyStack = bodyStack[:len(bodyStack)-1]
		n := f.node
		if n == nil {
			continue
		}
		nodeType := n.Type(d.lang)
		if isIgnoredASTSubtree(nodeType) {
			continue
		}
		visited++
		nextOwner := collectNodeCompletionSymbols(n, nodeType, langName, f.owner, true, d.lang, d.source, add, recordTypeReceiver)
		if nextOwner == "" {
			nextOwner = f.owner
		}
		count := n.NamedChildCount()
		for i := count - 1; i >= 0; i-- {
			ch := n.NamedChild(i)
			if ch == nil {
				continue
			}
			chType := ch.Type(d.lang)
			if isIgnoredASTSubtree(chType) {
				continue
			}
			bodyStack = append(bodyStack, astWalkFrame{
				node:   ch,
				owner:  nextOwner,
				inBody: true,
			})
		}
	}

	// Propagate observed receiver variable names (e.g. App -> "a") onto struct
	// fields belonging to the same type so typing `a.` boosts App's fields too.
	if len(typeReceivers) > 0 {
		for i := range out {
			if !out[i].IsMember {
				continue
			}
			// Iterate over a snapshot of all recorded owners (not just out[i].Owner)
			// so fields sharing a name across multiple types inherit each type's receivers.
			origOwners := append([]string(nil), out[i].Owners...)
			if len(origOwners) == 0 && out[i].Owner != "" {
				origOwners = []string{out[i].Owner}
			}
			for _, owner := range origOwners {
				if recvs := typeReceivers[owner]; len(recvs) > 0 {
					for _, rv := range recvs {
						out[i].addOwner(rv)
					}
				}
			}
		}
	}

	return out
}

func isIgnoredASTSubtree(nodeType string) bool {
	switch nodeType {
	case "comment", "line_comment", "block_comment",
		"string", "string_literal", "raw_string_literal", "interpreted_string_literal",
		"template_string", "heredoc_body", "char_literal", "rune_literal",
		"system_lib_string", "regex", "jsx_text", "number", "number_literal",
		"int_literal", "float_literal", "imaginary_literal", "integer", "float",
		"integer_literal", "float_literal_value":
		return true
	}
	return false
}

func isDeferredBodyNode(parentType, childType, langName string) bool {
	switch childType {
	case "block", "statement_block", "compound_statement":
		switch parentType {
		case "function_declaration", "generator_function_declaration",
			"method_declaration", "method_definition",
			"function_definition", "function_item",
			"arrow_function", "function_expression", "function",
			"func_literal", "closure_expression":
			return true
		}
		if langName == "python" && parentType == "function_definition" {
			return true
		}
	}
	return false
}

func kindPriority(kind int) int {
	switch kind {
	case kindClass, kindStruct, kindInterface, kindEnum, kindModule:
		return 5
	case kindFunction, kindMethod:
		return 4
	case kindConstant, kindEnumMember:
		return 3
	case kindField, kindProperty:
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

func collectNodeCompletionSymbols(
	n *gotreesitter.Node,
	nodeType, langName, enclosingOwner string,
	inBody bool,
	lang *gotreesitter.Language,
	source []byte,
	add symbolAdder,
	recordTypeReceiver func(typeName, recvVar string),
) string {
	off := int(n.StartByte())
	switch nodeType {
	case "function_declaration", "generator_function_declaration":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindFunction, "func", "", false, off)
		}
	case "function_item":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			if enclosingOwner != "" && !inBody {
				extra := []string(nil)
				if rustFnHasSelf(n, lang, source) {
					extra = append(extra, "self")
				}
				add(name, kindMethod, ownerDetail(enclosingOwner, "method"), enclosingOwner, true, off, extra...)
			} else {
				add(name, kindFunction, "func", "", false, off)
			}
		}
	case "function_signature_item":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			extra := []string(nil)
			if rustFnHasSelf(n, lang, source) {
				extra = append(extra, "self")
			}
			add(name, kindMethod, ownerDetail(enclosingOwner, "method"), enclosingOwner, true, off, extra...)
		}
	case "method_declaration":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			recvNode := n.ChildByFieldName("receiver", lang)
			recvType := extractGoReceiverType(recvNode, lang, source)
			recvVar := extractGoReceiverVar(recvNode, lang, source)
			if recvType != "" && recvVar != "" {
				recordTypeReceiver(recvType, recvVar)
			}
			owner := recvType
			if owner == "" {
				owner = enclosingOwner
			}
			var extra []string
			if recvVar != "" {
				extra = append(extra, recvVar)
			}
			add(name, kindMethod, ownerDetail(owner, "method"), owner, true, off, extra...)
			if owner != "" {
				return owner
			}
		}
	case "method_elem", "method_spec":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindMethod, ownerDetail(enclosingOwner, "method"), enclosingOwner, true, off)
		}
	case "method_definition", "method_signature", "abstract_method_signature":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			var extra []string
			if enclosingOwner != "" {
				extra = append(extra, "this")
			}
			add(name, kindMethod, ownerDetail(enclosingOwner, "method"), enclosingOwner, true, off, extra...)
		}
	case "function_definition":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			if langName == "python" && enclosingOwner != "" && !inBody {
				extra := []string(nil)
				if first := pythonFirstParamName(n, lang, source); first == "self" || first == "cls" {
					extra = append(extra, first)
				}
				add(name, kindMethod, ownerDetail(enclosingOwner, "method"), enclosingOwner, true, off, extra...)
			} else {
				add(name, kindFunction, "func", "", false, off)
			}
		} else if decl := n.ChildByFieldName("declarator", lang); decl != nil {
			if name := extractCDeclaratorName(decl, lang, source); name != "" {
				add(name, kindFunction, "func", "", false, off)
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
			add(name, kind, detail, "", false, off)
			return name
		}
	case "class_definition", "class_declaration":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindClass, "class", "", false, off)
			return name
		}
	case "struct_item", "struct_specifier":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindStruct, "struct", "", false, off)
			return name
		}
	case "union_specifier":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindStruct, "union", "", false, off)
			return name
		}
	case "interface_declaration", "trait_item":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindInterface, "interface", "", false, off)
			return name
		}
	case "impl_item":
		if ty := extractRustImplType(n, lang, source); ty != "" {
			return ty
		}
	case "enum_item", "enum_declaration", "enum_specifier":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindEnum, "enum", "", false, off)
			return name
		}
	case "enum_variant", "enumerator":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindEnumMember, ownerDetail(enclosingOwner, "enum"), enclosingOwner, true, off)
		}
	case "enum_assignment":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindEnumMember, ownerDetail(enclosingOwner, "enum"), enclosingOwner, true, off)
		}
	case "associated_type":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindClass, ownerDetail(enclosingOwner, "type"), enclosingOwner, true, off)
		}
	case "type_alias_declaration", "type_item", "type_definition":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindClass, "type", "", false, off)
			return name
		} else if decl := n.ChildByFieldName("declarator", lang); decl != nil {
			if name := extractCDeclaratorName(decl, lang, source); name != "" {
				add(name, kindClass, "type", "", false, off)
				return name
			}
		}
	case "mod_item", "module", "internal_module", "namespace_declaration", "package_clause":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindModule, "module", "", false, off)
		}
	case "import_spec":
		if alias := nodeFieldText(n, "name", lang, source); alias != "" && alias != "_" && alias != "." {
			add(alias, kindModule, "import", "", false, off)
		} else if pathNode := n.ChildByFieldName("path", lang); pathNode != nil {
			imp := strings.Trim(pathNode.Text(source), `"'`+"`")
			if slash := strings.LastIndexByte(imp, '/'); slash >= 0 {
				imp = imp[slash+1:]
			}
			add(imp, kindModule, "import", "", false, off)
		}
	case "import_specifier", "aliased_import":
		if alias := nodeFieldText(n, "alias", lang, source); alias != "" {
			add(alias, kindModule, "import", "", false, off)
		} else if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindModule, "import", "", false, off)
		}
	case "namespace_import":
		addDirectIdentifiers(n, "name", lang, source, kindModule, "import", "", false, add)
	case "const_spec":
		addAllDirectIdentifiers(n, lang, source, kindConstant, "const", "", false, add)
	case "const_item":
		addDirectIdentifiers(n, "name", lang, source, kindConstant, "const", "", false, add)
	case "var_spec":
		addAllDirectIdentifiers(n, lang, source, kindVariable, "var", "", false, add)
	case "static_item":
		addDirectIdentifiers(n, "name", lang, source, kindVariable, "var", "", false, add)
	case "short_var_declaration":
		if left := n.ChildByFieldName("left", lang); left != nil {
			addIdentifierList(left, lang, source, kindVariable, "var", "", false, add)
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
			add(name, kind, detail, "", false, off)
		} else if pat := n.ChildByFieldName("pattern", lang); pat != nil && pat.Type(lang) == "identifier" {
			add(pat.Text(source), kindVariable, "let", "", false, off)
		}
	case "assignment", "augmented_assignment":
		if left := n.ChildByFieldName("left", lang); left != nil {
			switch left.Type(lang) {
			case "identifier":
				if langName == "python" && enclosingOwner != "" && !inBody {
					add(left.Text(source), kindField, ownerDetail(enclosingOwner, "field"), enclosingOwner, true, int(left.StartByte()), "self", "cls")
				} else {
					add(left.Text(source), kindVariable, "var", "", false, int(left.StartByte()))
				}
			case "attribute":
				if attr := left.ChildByFieldName("attribute", lang); attr != nil && attr.Type(lang) == "identifier" {
					obj := trailingIdent(left.ChildByFieldName("object", lang), lang, source)
					owner := obj
					var extra []string
					if (obj == "self" || obj == "cls") && enclosingOwner != "" {
						owner = enclosingOwner
						extra = append(extra, obj)
					}
					add(attr.Text(source), kindField, ownerDetail(owner, "field"), owner, true, int(attr.StartByte()), extra...)
				}
			}
		}
	case "assignment_expression":
		if left := n.ChildByFieldName("left", lang); left != nil && left.Type(lang) == "member_expression" {
			if prop := left.ChildByFieldName("property", lang); prop != nil && prop.Type(lang) == "property_identifier" {
				obj := trailingIdent(left.ChildByFieldName("object", lang), lang, source)
				owner := obj
				var extra []string
				if obj == "this" && enclosingOwner != "" {
					owner = enclosingOwner
					extra = append(extra, "this")
				}
				kind, detail := kindField, ownerDetail(owner, "field")
				if right := n.ChildByFieldName("right", lang); right != nil {
					rk := right.Type(lang)
					if rk == "arrow_function" || rk == "function_expression" || rk == "function" {
						kind, detail = kindMethod, ownerDetail(owner, "method")
					}
				}
				add(prop.Text(source), kind, detail, owner, true, int(prop.StartByte()), extra...)
			}
		}
	case "variable_assignment":
		if name := nodeFieldText(n, "name", lang, source); name != "" {
			add(name, kindVariable, "var", "", false, off)
		}
	case "parameter_declaration", "typed_parameter", "default_parameter", "typed_default_parameter", "required_parameter", "optional_parameter", "parameter":
		addDirectIdentifiers(n, "name", lang, source, kindVariable, "param", "", false, add)
		if pat := n.ChildByFieldName("pattern", lang); pat != nil && pat.Type(lang) == "identifier" {
			add(pat.Text(source), kindVariable, "param", "", false, int(pat.StartByte()))
		}
	case "formal_parameters", "parameters":
		count := n.NamedChildCount()
		for i := 0; i < count; i++ {
			ch := n.NamedChild(i)
			if ch != nil && ch.Type(lang) == "identifier" {
				add(ch.Text(source), kindVariable, "param", "", false, int(ch.StartByte()))
			}
		}
	case "field_declaration":
		var extra []string
		if langName == "rust" && enclosingOwner != "" {
			extra = append(extra, "self")
		}
		foundField := addAllFieldIdentifiers(n, lang, source, kindField, ownerDetail(enclosingOwner, "field"), enclosingOwner, true, add, extra...)
		if langName == "c" {
			count := n.NamedChildCount()
			for i := 0; i < count; i++ {
				ch := n.NamedChild(i)
				if ch == nil {
					continue
				}
				switch ch.Type(lang) {
				case "pointer_declarator", "array_declarator", "function_declarator", "parenthesized_declarator":
					if name := extractCFieldDeclaratorName(ch, lang, source); name != "" {
						add(name, kindField, ownerDetail(enclosingOwner, "field"), enclosingOwner, true, int(ch.StartByte()))
						foundField = true
					}
				}
			}
			if !foundField {
				if decl := n.ChildByFieldName("declarator", lang); decl != nil {
					if name := extractCFieldDeclaratorName(decl, lang, source); name != "" {
						add(name, kindField, ownerDetail(enclosingOwner, "field"), enclosingOwner, true, int(decl.StartByte()))
						foundField = true
					}
				}
			}
		}
		if !foundField && langName == "go" {
			// Embedded struct field (e.g. `sync.Mutex` -> `Mutex`).
			if ty := n.ChildByFieldName("type", lang); ty != nil {
				if emb := extractGoReceiverType(ty, lang, source); emb != "" {
					add(emb, kindField, ownerDetail(enclosingOwner, "field"), enclosingOwner, true, int(ty.StartByte()))
				}
			}
		}
	case "public_field_definition", "field_definition", "property_signature":
		var extra []string
		if enclosingOwner != "" {
			extra = append(extra, "this")
		}
		addDirectIdentifiers(n, "name", lang, source, kindField, ownerDetail(enclosingOwner, "field"), enclosingOwner, true, add, extra...)
	case "declaration":
		if decl := n.ChildByFieldName("declarator", lang); decl != nil {
			kind, detail := kindVariable, "var"
			if decl.Type(lang) == "function_declarator" {
				kind, detail = kindFunction, "func"
			}
			if name := extractCDeclaratorName(decl, lang, source); name != "" {
				add(name, kind, detail, "", false, off)
			}
		}
	case "selector_expression":
		// Go: operand.field
		if field := n.ChildByFieldName("field", lang); field != nil && field.Type(lang) == "field_identifier" {
			owner := trailingIdent(n.ChildByFieldName("operand", lang), lang, source)
			kind, detail := kindField, ownerDetail(owner, "field")
			if isCallCallee(n, lang) {
				kind, detail = kindMethod, ownerDetail(owner, "method")
			}
			add(field.Text(source), kind, detail, owner, true, int(field.StartByte()))
		}
	case "attribute":
		// Python: object.attribute
		if attr := n.ChildByFieldName("attribute", lang); attr != nil && attr.Type(lang) == "identifier" {
			obj := trailingIdent(n.ChildByFieldName("object", lang), lang, source)
			owner := obj
			var extra []string
			if (obj == "self" || obj == "cls") && enclosingOwner != "" {
				owner = enclosingOwner
				extra = append(extra, obj)
			}
			kind, detail := kindField, ownerDetail(owner, "field")
			if isCallCallee(n, lang) {
				kind, detail = kindMethod, ownerDetail(owner, "method")
			}
			add(attr.Text(source), kind, detail, owner, true, int(attr.StartByte()), extra...)
		}
	case "member_expression":
		// JS/TS: object.property
		if prop := n.ChildByFieldName("property", lang); prop != nil && prop.Type(lang) == "property_identifier" {
			obj := trailingIdent(n.ChildByFieldName("object", lang), lang, source)
			owner := obj
			var extra []string
			if obj == "this" && enclosingOwner != "" {
				owner = enclosingOwner
				extra = append(extra, "this")
			}
			kind, detail := kindField, ownerDetail(owner, "field")
			if isCallCallee(n, lang) {
				kind, detail = kindMethod, ownerDetail(owner, "method")
			}
			add(prop.Text(source), kind, detail, owner, true, int(prop.StartByte()), extra...)
		}
	case "field_expression":
		// Rust / C: value.field or ptr->field
		if field := n.ChildByFieldName("field", lang); field != nil && field.Type(lang) == "field_identifier" {
			valNode := n.ChildByFieldName("value", lang)
			if valNode == nil {
				valNode = n.ChildByFieldName("argument", lang)
			}
			owner := trailingIdent(valNode, lang, source)
			var extra []string
			if owner == "self" && enclosingOwner != "" {
				extra = append(extra, "self")
				owner = enclosingOwner
			}
			kind, detail := kindField, ownerDetail(owner, "field")
			if isCallCallee(n, lang) {
				kind, detail = kindMethod, ownerDetail(owner, "method")
			}
			add(field.Text(source), kind, detail, owner, true, int(field.StartByte()), extra...)
		}
	case "scoped_identifier":
		// Rust: Type::assoc
		if name := n.ChildByFieldName("name", lang); name != nil && name.Type(lang) == "identifier" {
			owner := trailingIdent(n.ChildByFieldName("path", lang), lang, source)
			kind, detail := kindField, ownerDetail(owner, "member")
			if isCallCallee(n, lang) {
				kind, detail = kindMethod, ownerDetail(owner, "method")
			}
			add(name.Text(source), kind, detail, owner, true, int(name.StartByte()))
		}
	case "pair", "block_mapping_pair":
		keyNode := n.ChildByFieldName("key", lang)
		if keyNode == nil && n.NamedChildCount() > 0 {
			keyNode = n.NamedChild(0)
		}
		if keyNode != nil {
			key := strings.Trim(keyNode.Text(source), `"'`)
			kind, detail := kindField, "key"
			isMem := langName == "javascript" || langName == "typescript" || langName == "tsx"
			if val := n.ChildByFieldName("value", lang); val != nil {
				vk := val.Type(lang)
				if vk == "arrow_function" || vk == "function_expression" || vk == "function" {
					kind, detail = kindMethod, "method"
				}
			}
			add(key, kind, detail, "", isMem, off)
		}
	case "bare_key":
		if langName == "toml" {
			add(n.Text(source), kindField, "key", "", false, off)
		}
	}
	return ""
}

func ownerDetail(owner, fallback string) string {
	if owner == "" {
		return fallback
	}
	return owner + "." + fallback
}

func isCallCallee(n *gotreesitter.Node, lang *gotreesitter.Language) bool {
	p := n.Parent()
	if p == nil {
		return false
	}
	pt := p.Type(lang)
	if pt != "call_expression" && pt != "call" {
		return false
	}
	fn := p.ChildByFieldName("function", lang)
	return fn != nil && fn.StartByte() == n.StartByte() && fn.EndByte() == n.EndByte()
}

func trailingIdent(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) string {
	if n == nil {
		return ""
	}
	switch n.Type(lang) {
	case "identifier", "type_identifier", "field_identifier", "property_identifier", "this", "self", "super":
		return strings.TrimSpace(n.Text(source))
	case "selector_expression", "field_expression":
		if f := n.ChildByFieldName("field", lang); f != nil {
			return strings.TrimSpace(f.Text(source))
		}
	case "attribute":
		if a := n.ChildByFieldName("attribute", lang); a != nil {
			return strings.TrimSpace(a.Text(source))
		}
	case "member_expression":
		if p := n.ChildByFieldName("property", lang); p != nil {
			return strings.TrimSpace(p.Text(source))
		}
	case "scoped_identifier":
		if name := n.ChildByFieldName("name", lang); name != nil {
			return strings.TrimSpace(name.Text(source))
		}
	case "call_expression", "call":
		return trailingIdent(n.ChildByFieldName("function", lang), lang, source)
	case "parenthesized_expression":
		if n.NamedChildCount() > 0 {
			return trailingIdent(n.NamedChild(0), lang, source)
		}
	}
	return ""
}

func extractGoReceiverVar(recv *gotreesitter.Node, lang *gotreesitter.Language, source []byte) string {
	if recv == nil {
		return ""
	}
	count := recv.NamedChildCount()
	for i := 0; i < count; i++ {
		param := recv.NamedChild(i)
		if param == nil || param.Type(lang) != "parameter_declaration" {
			continue
		}
		if name := param.ChildByFieldName("name", lang); name != nil && name.Type(lang) == "identifier" {
			return strings.TrimSpace(name.Text(source))
		}
	}
	return ""
}

func extractRustImplType(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) string {
	ty := n.ChildByFieldName("type", lang)
	if ty == nil {
		return ""
	}
	var walk func(*gotreesitter.Node) string
	walk = func(cur *gotreesitter.Node) string {
		if cur == nil {
			return ""
		}
		if cur.Type(lang) == "type_identifier" {
			return strings.TrimSpace(cur.Text(source))
		}
		if name := cur.ChildByFieldName("name", lang); name != nil {
			if got := walk(name); got != "" {
				return got
			}
		}
		for i := 0; i < cur.NamedChildCount(); i++ {
			if got := walk(cur.NamedChild(i)); got != "" {
				return got
			}
		}
		return ""
	}
	return walk(ty)
}

func rustFnHasSelf(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) bool {
	params := n.ChildByFieldName("parameters", lang)
	if params == nil {
		return false
	}
	for i := 0; i < params.NamedChildCount(); i++ {
		ch := params.NamedChild(i)
		if ch != nil && ch.Type(lang) == "self_parameter" {
			return true
		}
	}
	return false
}

func pythonFirstParamName(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) string {
	params := n.ChildByFieldName("parameters", lang)
	if params == nil || params.NamedChildCount() == 0 {
		return ""
	}
	first := params.NamedChild(0)
	if first == nil {
		return ""
	}
	if first.Type(lang) == "identifier" {
		return strings.TrimSpace(first.Text(source))
	}
	if name := first.ChildByFieldName("name", lang); name != nil {
		return strings.TrimSpace(name.Text(source))
	}
	return ""
}

func extractCFieldDeclaratorName(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) string {
	if n == nil {
		return ""
	}
	t := n.Type(lang)
	if t == "field_identifier" || t == "identifier" {
		return n.Text(source)
	}
	if inner := n.ChildByFieldName("declarator", lang); inner != nil {
		if got := extractCFieldDeclaratorName(inner, lang, source); got != "" {
			return got
		}
	}
	count := n.NamedChildCount()
	for i := 0; i < count; i++ {
		if got := extractCFieldDeclaratorName(n.NamedChild(i), lang, source); got != "" {
			return got
		}
	}
	return ""
}

func addAllFieldIdentifiers(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, kind int, detail, owner string, isMember bool, add symbolAdder, extraOwners ...string) bool {
	found := false
	count := n.NamedChildCount()
	for i := 0; i < count; i++ {
		ch := n.NamedChild(i)
		if ch == nil {
			continue
		}
		switch ch.Type(lang) {
		case "field_identifier", "property_identifier":
			add(ch.Text(source), kind, detail, owner, isMember, int(ch.StartByte()), extraOwners...)
			found = true
		}
	}
	if !found {
		if child := n.ChildByFieldName("name", lang); child != nil {
			switch child.Type(lang) {
			case "identifier", "field_identifier", "property_identifier":
				add(child.Text(source), kind, detail, owner, isMember, int(child.StartByte()), extraOwners...)
				found = true
			}
		}
	}
	return found
}

func addAllDirectIdentifiers(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, kind int, detail, owner string, isMember bool, add symbolAdder, extraOwners ...string) {
	found := false
	count := n.NamedChildCount()
	for i := 0; i < count; i++ {
		ch := n.NamedChild(i)
		if ch == nil {
			continue
		}
		if ch.Type(lang) == "identifier" {
			add(ch.Text(source), kind, detail, owner, isMember, int(ch.StartByte()), extraOwners...)
			found = true
		}
	}
	if !found {
		addDirectIdentifiers(n, "name", lang, source, kind, detail, owner, isMember, add, extraOwners...)
	}
}

func addDirectIdentifiers(n *gotreesitter.Node, field string, lang *gotreesitter.Language, source []byte, kind int, detail, owner string, isMember bool, add symbolAdder, extraOwners ...string) {
	if child := n.ChildByFieldName(field, lang); child != nil {
		if child.Type(lang) == "identifier" || child.Type(lang) == "field_identifier" || child.Type(lang) == "property_identifier" {
			add(child.Text(source), kind, detail, owner, isMember, int(child.StartByte()), extraOwners...)
			return
		}
		addIdentifierList(child, lang, source, kind, detail, owner, isMember, add, extraOwners...)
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
			add(ch.Text(source), kind, detail, owner, isMember, int(ch.StartByte()), extraOwners...)
		}
	}
}

func addIdentifierList(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte, kind int, detail, owner string, isMember bool, add symbolAdder, extraOwners ...string) {
	if n == nil {
		return
	}
	if n.Type(lang) == "identifier" {
		add(n.Text(source), kind, detail, owner, isMember, int(n.StartByte()), extraOwners...)
		return
	}
	count := n.NamedChildCount()
	for i := 0; i < count; i++ {
		ch := n.NamedChild(i)
		if ch != nil && ch.Type(lang) == "identifier" {
			add(ch.Text(source), kind, detail, owner, isMember, int(ch.StartByte()), extraOwners...)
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
	"java": {
		"abstract", "assert", "boolean", "break", "byte", "case", "catch", "char",
		"class", "continue", "default", "do", "double", "else", "enum", "extends",
		"final", "finally", "float", "for", "if", "implements", "import", "instanceof",
		"int", "interface", "long", "native", "new", "null", "package", "private",
		"protected", "public", "record", "return", "sealed", "short", "static", "strictfp",
		"super", "switch", "synchronized", "this", "throw", "throws", "transient", "true",
		"false", "try", "var", "void", "volatile", "while", "yield",
		"String", "Object", "Integer", "Long", "Boolean", "List", "Map", "Set", "Optional", "System",
	},
	"kotlin": {
		"abstract", "actual", "annotation", "as", "break", "by", "catch", "class",
		"companion", "const", "constructor", "continue", "crossinline", "data", "do",
		"else", "enum", "expect", "external", "false", "final", "finally", "for", "fun",
		"if", "import", "in", "infix", "init", "inline", "inner", "interface", "internal",
		"is", "lateinit", "noinline", "null", "object", "open", "operator", "out",
		"override", "package", "private", "protected", "public", "reified", "return",
		"sealed", "super", "suspend", "tailrec", "this", "throw", "true", "try",
		"typealias", "val", "var", "vararg", "when", "where", "while",
	},
	"swift": {
		"actor", "any", "as", "async", "await", "break", "case", "catch", "class",
		"continue", "default", "defer", "do", "else", "enum", "extension", "fallthrough",
		"false", "fileprivate", "for", "func", "guard", "if", "import", "in", "init",
		"inout", "internal", "is", "let", "nil", "open", "operator", "private", "protocol",
		"public", "repeat", "rethrows", "return", "self", "Self", "some", "static",
		"struct", "subscript", "super", "switch", "throw", "throws", "true", "try",
		"typealias", "var", "where", "while",
	},
	"php": {
		"abstract", "and", "array", "as", "break", "callable", "case", "catch", "class",
		"clone", "const", "continue", "declare", "default", "do", "echo", "else", "elseif",
		"empty", "enum", "extends", "false", "final", "finally", "fn", "for", "foreach",
		"function", "global", "if", "implements", "include", "instanceof", "interface",
		"isset", "match", "namespace", "new", "null", "or", "private", "protected", "public",
		"readonly", "require", "return", "static", "switch", "this", "throw", "trait",
		"true", "try", "unset", "use", "var", "while", "yield",
	},
	"ruby": {
		"BEGIN", "END", "alias", "and", "begin", "break", "case", "class", "def", "defined?",
		"do", "else", "elsif", "end", "ensure", "false", "for", "if", "in", "module",
		"next", "nil", "not", "or", "redo", "rescue", "retry", "return", "self", "super",
		"then", "true", "undef", "unless", "until", "when", "while", "yield",
		"attr_reader", "attr_writer", "attr_accessor", "require", "require_relative", "include", "extend",
	},
	"lua": {
		"and", "break", "do", "else", "elseif", "end", "false", "for", "function",
		"goto", "if", "in", "local", "nil", "not", "or", "repeat", "return", "then",
		"true", "until", "while", "pairs", "ipairs", "pcall", "xpcall", "require", "tostring", "tonumber",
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
