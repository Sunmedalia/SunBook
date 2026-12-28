package syntax

import (
	"sort"
	"strings"
	"sync"

	"github.com/alecthomas/chroma/v2"
	"github.com/odvcencio/gotreesitter"
	"sunbook/internal/text"
)

// MaxFileBytes bounds incremental Tree-sitter parsing (higher than Chroma's 2 MiB limit).
const MaxFileBytes = 16 * 1024 * 1024

// Span is a non-overlapping syntax highlight range in UTF-8 byte offsets.
type Span struct {
	Start, End int
	Token      chroma.TokenType
}

// FoldRange describes a foldable multi-line region in 0-indexed logical rows.
type FoldRange struct {
	StartLine int
	EndLine   int
}

// ByteRange describes an inclusive-start, exclusive-end UTF-8 byte span.
type ByteRange struct {
	Start int
	End   int
}

// SymbolCrumb describes one enclosing named AST symbol (such as a type, class,
// method, or function) for structured editor breadcrumbs.
type SymbolCrumb struct {
	Name string
	Kind string
}

// StickyScope describes one enclosing multi-line semantic container (function,
// method, class, struct, interface, impl, module, etc.) for Sticky Scroll.
type StickyScope struct {
	StartLine int // 0-indexed logical line of container header
	EndLine   int // 0-indexed inclusive last line of container
	Name      string
	Kind      string
}

// Document owns a persistent Tree-sitter syntax tree for one buffer and
// supports incremental reparsing, viewport range highlighting, and AST fold extraction.
type Document struct {
	mu     sync.Mutex
	spec   *langSpec
	lang   *gotreesitter.Language
	query  *gotreesitter.Query
	parser *gotreesitter.Parser
	tree   *gotreesitter.Tree
	source []byte
}

// Open parses source for path if supported by the Tree-sitter engine.
// Returns nil when path is unsupported or exceeds MaxFileBytes.
func Open(path string, source []byte) *Document {
	if len(source) == 0 || len(source) > MaxFileBytes {
		return nil
	}
	return openOwned(path, append([]byte(nil), source...))
}

// OpenOwned parses source without copying it; the caller transfers ownership of
// source to the returned Document (and must not mutate source afterwards).
func OpenOwned(path string, source []byte) *Document {
	if len(source) == 0 || len(source) > MaxFileBytes {
		return nil
	}
	return openOwned(path, source)
}

func openOwned(path string, buf []byte) *Document {
	spec := lookupSpec(path)
	if spec == nil {
		return nil
	}
	lang, query := spec.compiled()
	if lang == nil || query == nil {
		return nil
	}
	parser := gotreesitter.NewParser(lang)
	parser.SetTimeoutMicros(5_000_000) // 5 s safety guard (avoids false timeouts on slow CPUs or -race)
	tree, err := parser.Parse(buf)
	if err != nil || tree == nil || tree.RootNode() == nil || tree.ParseStopReason() == gotreesitter.ParseStopTimeout {
		if tree != nil {
			tree.Release()
		}
		return nil
	}
	return &Document{
		spec:   spec,
		lang:   lang,
		query:  query,
		parser: parser,
		tree:   tree,
		source: buf,
	}
}

// Close releases arena resources held by the syntax tree.
func (d *Document) Close() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.tree != nil {
		d.tree.Release()
		d.tree = nil
	}
	d.source = nil
	d.mu.Unlock()
}

// InputEdits converts a Buffer's LastEdits/LastRemoved into Tree-sitter InputEdits
// using the current (post-edit) buffer coordinates.
func InputEdits(b *text.Buffer) ([]gotreesitter.InputEdit, bool) {
	if len(b.LastEdits) == 0 || len(b.LastRemoved) != len(b.LastEdits) {
		return nil, false
	}
	out := make([]gotreesitter.InputEdit, len(b.LastEdits))
	delta := 0
	for i, e := range b.LastEdits {
		startByte := e.Start + delta
		startRow, startCol := b.Position(startByte)
		removed := b.LastRemoved[i]
		oldEndByte := startByte + len(removed)
		oldEndRow, oldEndCol := advancePoint(startRow, startCol, removed)
		newEndByte := startByte + len(e.Text)
		newEndRow, newEndCol := advancePoint(startRow, startCol, e.Text)
		out[i] = gotreesitter.InputEdit{
			StartByte:   uint32(startByte),
			OldEndByte:  uint32(oldEndByte),
			NewEndByte:  uint32(newEndByte),
			StartPoint:  gotreesitter.Point{Row: uint32(startRow), Column: uint32(startCol)},
			OldEndPoint: gotreesitter.Point{Row: uint32(oldEndRow), Column: uint32(oldEndCol)},
			NewEndPoint: gotreesitter.Point{Row: uint32(newEndRow), Column: uint32(newEndCol)},
		}
		delta += len(e.Text) - (e.End - e.Start)
	}
	return out, true
}

func advancePoint(row, col int, s string) (int, int) {
	if n := strings.LastIndexByte(s, '\n'); n >= 0 {
		return row + strings.Count(s, "\n"), len(s) - n - 1
	}
	return row, col + len(s)
}

// Update incrementally reparses the document after applying edits.
// When edits is empty, it performs a full reparse of newSource.
func (d *Document) Update(edits []gotreesitter.InputEdit, newSource []byte) bool {
	if d == nil || len(newSource) > MaxFileBytes {
		return false
	}
	var owned []byte
	if len(newSource) > 0 {
		owned = append([]byte(nil), newSource...)
	}
	return d.UpdateOwned(edits, owned)
}

// UpdateOwned incrementally reparses the document taking ownership of newSource
// without making a defensive copy.
func (d *Document) UpdateOwned(edits []gotreesitter.InputEdit, newSource []byte) bool {
	if d == nil || len(newSource) > MaxFileBytes {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(newSource) == 0 {
		if d.tree != nil {
			d.tree.Release()
			d.tree = nil
		}
		d.source = nil
		return true
	}
	buf := newSource
	var next *gotreesitter.Tree
	var err error
	if d.tree != nil && len(edits) > 0 {
		for _, ed := range edits {
			d.tree.Edit(ed)
		}
		next, err = d.parser.ParseIncremental(buf, d.tree)
	} else {
		next, err = d.parser.Parse(buf)
	}
	if err != nil || next == nil || next.RootNode() == nil || next.ParseStopReason() == gotreesitter.ParseStopTimeout {
		if next != nil {
			next.Release()
		}
		return false
	}
	if d.tree != nil {
		d.tree.Release()
	}
	d.tree = next
	d.source = buf
	return true
}

// HighlightRange returns sorted, non-overlapping highlight spans intersecting [startByte, endByte).
func (d *Document) HighlightRange(startByte, endByte int) []Span {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tree == nil || d.tree.RootNode() == nil || len(d.source) == 0 {
		return nil
	}
	if startByte < 0 {
		startByte = 0
	}
	if endByte > len(d.source) {
		endByte = len(d.source)
	}
	if startByte >= endByte {
		return nil
	}
	cursor := d.query.Exec(d.tree.RootNode(), d.lang, d.source)
	cursor.SetByteRange(uint32(startByte), uint32(endByte))
	return collectSpans(cursor, startByte, endByte)
}

// NonCodeRanges returns sorted, non-overlapping comment and string literal byte
// ranges intersecting [startByte, endByte) from the parsed Tree-sitter AST.
// Embedded code interpolations (such as JS/TS template_substitution or Python
// interpolation) are excluded from the returned ranges so expressions inside
// template strings remain visible as code.
func (d *Document) NonCodeRanges(startByte, endByte int) []ByteRange {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tree == nil || d.tree.RootNode() == nil || len(d.source) == 0 {
		return nil
	}
	if startByte < 0 {
		startByte = 0
	}
	if endByte > len(d.source) {
		endByte = len(d.source)
	}
	if startByte >= endByte {
		return nil
	}
	var out []ByteRange
	appendClipped := func(s, e int) {
		s = max(s, startByte)
		e = min(e, endByte)
		if s >= e {
			return
		}
		if n := len(out); n > 0 && s <= out[n-1].End {
			if e > out[n-1].End {
				out[n-1].End = e
			}
			return
		}
		out = append(out, ByteRange{Start: s, End: e})
	}
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		ns, ne := int(n.StartByte()), int(n.EndByte())
		if ne <= startByte || ns >= endByte || ne <= ns {
			return
		}
		nt := n.Type(d.lang)
		switch nt {
		case "comment", "line_comment", "block_comment",
			"string_literal", "raw_string_literal", "interpreted_string_literal",
			"heredoc_body", "char_literal", "rune_literal", "system_lib_string", "regex", "jsx_text":
			appendClipped(ns, ne)
			return
		case "string", "template_string":
			// Exclude literal segments while leaving interpolation expressions as code.
			cur := ns
			count := n.NamedChildCount()
			for i := 0; i < count; i++ {
				ch := n.NamedChild(i)
				if ch == nil {
					continue
				}
				ct := ch.Type(d.lang)
				if ct == "template_substitution" || ct == "interpolation" {
					cs, ce := int(ch.StartByte()), int(ch.EndByte())
					if cs > cur {
						appendClipped(cur, cs)
					}
					walk(ch)
					if ce > cur {
						cur = ce
					}
				}
			}
			if cur < ne {
				appendClipped(cur, ne)
			}
			return
		}
		count := n.NamedChildCount()
		for i := 0; i < count; i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(d.tree.RootNode())
	return out
}

// HighlightAll highlights the entire parsed tree.
func (d *Document) HighlightAll() []Span {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	n := len(d.source)
	d.mu.Unlock()
	return d.HighlightRange(0, n)
}

// HighlightSource parses and highlights source in one call for stateless callers
// (such as Git comparison panes or one-shot tests).
func HighlightSource(path string, source []byte) ([]Span, bool) {
	if !Supported(path) {
		return nil, false
	}
	if len(source) == 0 || len(source) > MaxFileBytes {
		return nil, true
	}
	doc := openOwned(path, source)
	if doc == nil {
		return nil, true
	}
	defer doc.Close()
	return doc.HighlightAll(), true
}

type rawCapture struct {
	start, end int
	origLen    int
	token      chroma.TokenType
	pattern    int
	order      int
}

func collectSpans(cursor *gotreesitter.QueryCursor, minByte, maxByte int) []Span {
	var raw []rawCapture
	order := 0
	for {
		m, ok := cursor.NextMatch()
		if !ok {
			break
		}
		for _, cap := range m.Captures {
			tok, keep := captureToken(cap.Name)
			if !keep {
				continue
			}
			s, e := int(cap.Node.StartByte()), int(cap.Node.EndByte())
			if e <= minByte || s >= maxByte || e <= s {
				continue
			}
			raw = append(raw, rawCapture{start: max(s, minByte), end: min(e, maxByte), origLen: e - s, token: tok, pattern: m.PatternIndex, order: order})
			order++
		}
	}
	if len(raw) == 0 {
		return nil
	}
	// Resolve overlapping captures: narrower spans take precedence over enclosing
	// spans (e.g. escape_sequence inside string); equal spans prefer later rules.
	sort.Slice(raw, func(i, j int) bool {
		if raw[i].start != raw[j].start {
			return raw[i].start < raw[j].start
		}
		li, lj := raw[i].origLen, raw[j].origLen
		if li != lj {
			return li < lj // narrower first
		}
		if raw[i].pattern != raw[j].pattern {
			return raw[i].pattern > raw[j].pattern // later query rule wins
		}
		return raw[i].order > raw[j].order
	})

	// Sweep line splitting overlapping spans cleanly so output is strictly sorted
	// and non-overlapping.
	type boundary struct {
		pos int
	}
	// Fast path when no overlaps remain after sorting: most tokens are leaf nodes.
	overlaps := false
	for i := 1; i < len(raw); i++ {
		if raw[i].start < raw[i-1].end {
			overlaps = true
			break
		}
	}
	if !overlaps {
		out := make([]Span, len(raw))
		for i, r := range raw {
			out[i] = Span{Start: r.start, End: r.end, Token: r.token}
		}
		return out
	}

	// Collect unique sorted split points and pick winning capture per elementary interval.
	points := make([]int, 0, len(raw)*2)
	for _, r := range raw {
		points = append(points, r.start, r.end)
	}
	sort.Ints(points)
	uniq := points[:0]
	for _, p := range points {
		if len(uniq) == 0 || uniq[len(uniq)-1] != p {
			uniq = append(uniq, p)
		}
	}

	var out []Span
	var active []rawCapture
	ri := 0
	for pi := 0; pi+1 < len(uniq); pi++ {
		segStart, segEnd := uniq[pi], uniq[pi+1]
		for ri < len(raw) && raw[ri].start <= segStart {
			if raw[ri].end > segStart {
				active = append(active, raw[ri])
			}
			ri++
		}
		// Prune ended captures.
		kept := active[:0]
		for _, a := range active {
			if a.end > segStart {
				kept = append(kept, a)
			}
		}
		active = kept
		if len(active) == 0 {
			continue
		}
		best := active[0]
		for _, a := range active[1:] {
			al, bl := a.origLen, best.origLen
			if al < bl || (al == bl && (a.pattern > best.pattern || (a.pattern == best.pattern && a.order > best.order))) {
				best = a
			}
		}
		if n := len(out); n > 0 && out[n-1].End == segStart && out[n-1].Token == best.token {
			out[n-1].End = segEnd
		} else {
			out = append(out, Span{Start: segStart, End: segEnd, Token: best.token})
		}
	}
	return out
}

// FoldRanges extracts multi-line foldable AST regions (0-indexed logical rows).
func (d *Document) FoldRanges() []FoldRange {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tree == nil || d.tree.RootNode() == nil {
		return nil
	}
	seen := map[int]int{}
	var walk func(n *gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		if n == nil {
			return
		}
		startRow := int(n.StartPoint().Row)
		endRow := int(n.EndPoint().Row)
		// Single-line nodes cannot contain any multi-line foldable descendants.
		if endRow <= startRow {
			return
		}
		if isFoldableNode(n.Type(d.lang)) {
			if prev, ok := seen[startRow]; !ok || endRow > prev {
				seen[startRow] = endRow
			}
		}
		count := n.NamedChildCount()
		for i := 0; i < count; i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(d.tree.RootNode())
	if len(seen) == 0 {
		return nil
	}
	out := make([]FoldRange, 0, len(seen))
	for start, end := range seen {
		out = append(out, FoldRange{StartLine: start, EndLine: end})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartLine < out[j].StartLine })
	return out
}

// EnclosingRanges returns strictly expanding AST node byte spans enclosing
// [startByte, endByte), ordered from innermost to outermost without duplicate spans.
func (d *Document) EnclosingRanges(startByte, endByte int) []ByteRange {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tree == nil || d.tree.RootNode() == nil || len(d.source) == 0 {
		return nil
	}
	nBytes := len(d.source)
	if startByte < 0 {
		startByte = 0
	}
	if endByte < 0 {
		endByte = 0
	}
	if startByte > nBytes {
		startByte = nBytes
	}
	if endByte > nBytes {
		endByte = nBytes
	}
	if endByte < startByte {
		startByte, endByte = endByte, startByte
	}
	root := d.tree.RootNode()
	var node *gotreesitter.Node
	if startByte == endByte {
		atCur := root.NamedNodeAtByte(uint32(startByte))
		node = atCur
		if startByte > 0 {
			atPrev := root.NamedNodeAtByte(uint32(startByte - 1))
			if atPrev != nil {
				if atCur == nil {
					node = atPrev
				} else if int(atCur.StartByte()) < startByte && int(atPrev.EndByte()) == startByte &&
					(atPrev.EndByte()-atPrev.StartByte()) < (atCur.EndByte()-atCur.StartByte()) {
					node = atPrev
				}
			}
		}
		if node == nil {
			node = root.NamedDescendantForByteRange(uint32(startByte), uint32(startByte))
		}
	} else {
		node = root.NamedDescendantForByteRange(uint32(startByte), uint32(endByte))
	}
	var out []ByteRange
	for ; node != nil; node = node.Parent() {
		s := max(0, min(int(node.StartByte()), nBytes))
		e := max(0, min(int(node.EndByte()), nBytes))
		if e <= s || s > startByte || e < endByte {
			continue
		}
		if s == startByte && e == endByte {
			continue
		}
		rng := ByteRange{Start: s, End: e}
		if len(out) > 0 && out[len(out)-1] == rng {
			continue
		}
		out = append(out, rng)
	}
	return out
}

// InnerRange returns the largest named AST child strictly contained inside
// [startByte, endByte), used when shrinking a selection without prior expand history.
func (d *Document) InnerRange(startByte, endByte int) (ByteRange, bool) {
	if d == nil {
		return ByteRange{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tree == nil || d.tree.RootNode() == nil || len(d.source) == 0 {
		return ByteRange{}, false
	}
	nBytes := len(d.source)
	startByte = max(0, min(startByte, nBytes))
	endByte = max(0, min(endByte, nBytes))
	if endByte <= startByte {
		return ByteRange{}, false
	}
	node := d.tree.RootNode().NamedDescendantForByteRange(uint32(startByte), uint32(endByte))
	for node != nil {
		var best *gotreesitter.Node
		bestLen := -1
		var same *gotreesitter.Node
		for i := 0; i < node.NamedChildCount(); i++ {
			ch := node.NamedChild(i)
			if ch == nil {
				continue
			}
			s := max(0, min(int(ch.StartByte()), nBytes))
			e := max(0, min(int(ch.EndByte()), nBytes))
			if e <= s || s < startByte || e > endByte {
				continue
			}
			if s == startByte && e == endByte {
				same = ch
				continue
			}
			if e-s > bestLen {
				bestLen = e - s
				best = ch
			}
		}
		if best != nil {
			return ByteRange{Start: max(0, min(int(best.StartByte()), nBytes)), End: max(0, min(int(best.EndByte()), nBytes))}, true
		}
		node = same
	}
	return ByteRange{}, false
}

func isFoldableNode(kind string) bool {
	switch kind {
	case "block", "statement_block", "compound_statement",
		"function_declaration", "method_declaration", "function_definition", "function_item",
		"class_definition", "class_declaration", "struct_type", "interface_type",
		"struct_item", "enum_item", "trait_item", "impl_item",
		"composite_literal", "object", "array", "dictionary", "list",
		"import_declaration", "const_declaration", "var_declaration",
		"switch_statement", "select_statement", "if_statement", "for_statement",
		"block_mapping", "block_sequence", "table":
		return true
	}
	return false
}

// EnclosingSymbols returns the chain of enclosing named AST symbols from
// outermost to innermost containing byteOffset (0-indexed UTF-8 byte offset).
func (d *Document) EnclosingSymbols(byteOffset int) []SymbolCrumb {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tree == nil || d.tree.RootNode() == nil || len(d.source) == 0 {
		return nil
	}
	if byteOffset < 0 {
		byteOffset = 0
	}
	if byteOffset > len(d.source) {
		byteOffset = len(d.source)
	}
	root := d.tree.RootNode()
	pos := uint32(byteOffset)
	if pos >= root.EndByte() && root.EndByte() > root.StartByte() {
		pos = root.EndByte() - 1
	}
	var chain []SymbolCrumb
	cur := root
	for cur != nil {
		if crumb, ok := symbolCrumbForNode(cur, d.lang, d.source); ok {
			chain = append(chain, crumb)
		}
		var next *gotreesitter.Node
		count := cur.ChildCount()
		for i := 0; i < count; i++ {
			ch := cur.Child(i)
			if ch == nil {
				continue
			}
			if pos >= ch.StartByte() && pos < ch.EndByte() {
				next = ch
				break
			}
			if next == nil && pos == ch.EndByte() && ch.EndByte() > ch.StartByte() && ch.IsNamed() {
				next = ch
			}
		}
		cur = next
	}
	return chain
}

// nodeInclusiveEndRow converts Tree-sitter's exclusive EndPoint into an
// inclusive 0-based logical line index. When a block/function node ends at
// column 0 of the following line (trailing newline included by grammar),
// the inclusive last line is EndPoint.Row - 1.
func nodeInclusiveEndRow(n *gotreesitter.Node) int {
	if n == nil {
		return -1
	}
	sp := n.StartPoint()
	ep := n.EndPoint()
	endRow := int(ep.Row)
	if ep.Column == 0 && endRow > int(sp.Row) {
		endRow--
	}
	return endRow
}

// StickyScopesAtRow returns enclosing multi-line semantic containers covering
// logical line row (0-indexed), ordered outermost to innermost and deduplicated
// by StartLine. Control-flow blocks (if/for/switch/while) are excluded.
func (d *Document) StickyScopesAtRow(row int) []StickyScope {
	if d == nil || row < 0 {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tree == nil || d.tree.RootNode() == nil || len(d.source) == 0 {
		return nil
	}
	root := d.tree.RootNode()
	if row > nodeInclusiveEndRow(root) {
		return nil
	}
	var scopes []StickyScope
	cur := root
	for cur != nil {
		startRow := int(cur.StartPoint().Row)
		endRow := nodeInclusiveEndRow(cur)
		if endRow > startRow && startRow <= row && row <= endRow {
			if sc, ok := stickyScopeForNode(cur, d.lang, d.source); ok {
				if len(scopes) == 0 || scopes[len(scopes)-1].StartLine != sc.StartLine {
					scopes = append(scopes, sc)
				}
			}
		}
		var next *gotreesitter.Node
		nextEnd := -1
		count := cur.ChildCount()
		for i := 0; i < count; i++ {
			ch := cur.Child(i)
			if ch == nil {
				continue
			}
			cs := int(ch.StartPoint().Row)
			ce := nodeInclusiveEndRow(ch)
			if cs <= row && row <= ce {
				if next == nil || (ce > cs && nextEnd == int(next.StartPoint().Row)) || (ch.IsNamed() && !next.IsNamed()) {
					next = ch
					nextEnd = ce
					if ch.IsNamed() && ce > cs {
						break
					}
				}
			}
		}
		cur = next
	}
	return scopes
}

func stickyScopeForNode(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (StickyScope, bool) {
	if n == nil {
		return StickyScope{}, false
	}
	startRow := int(n.StartPoint().Row)
	endRow := nodeInclusiveEndRow(n)
	if endRow <= startRow {
		return StickyScope{}, false
	}
	if crumb, ok := symbolCrumbForNode(n, lang, source); ok {
		return StickyScope{
			StartLine: startRow,
			EndLine:   endRow,
			Name:      crumb.Name,
			Kind:      crumb.Kind,
		}, true
	}
	switch n.Type(lang) {
	case "abstract_class_declaration", "class":
		name := cleanSymbolName(nodeFieldText(n, "name", lang, source))
		return StickyScope{StartLine: startRow, EndLine: endRow, Name: name, Kind: "class"}, true
	case "func_literal":
		return StickyScope{StartLine: startRow, EndLine: endRow, Name: "func()", Kind: "func"}, true
	case "function_definition":
		// Covers Bash/C/Python definitions even when name lookup differs.
		name := cleanSymbolName(nodeFieldText(n, "name", lang, source))
		return StickyScope{StartLine: startRow, EndLine: endRow, Name: name, Kind: "func"}, true
	}
	return StickyScope{}, false
}

func symbolCrumbForNode(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) (SymbolCrumb, bool) {
	if n == nil {
		return SymbolCrumb{}, false
	}
	kind := n.Type(lang)
	switch kind {
	case "function_declaration", "generator_function_declaration", "function_item":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name + "()", Kind: "func"}, true
		}
	case "method_declaration":
		name := cleanSymbolName(nodeFieldText(n, "name", lang, source))
		if name == "" {
			return SymbolCrumb{}, false
		}
		if recv := extractGoReceiverType(n.ChildByFieldName("receiver", lang), lang, source); recv != "" {
			return SymbolCrumb{Name: recv + "." + name + "()", Kind: "method"}, true
		}
		return SymbolCrumb{Name: name + "()", Kind: "method"}, true
	case "method_definition":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name + "()", Kind: "method"}, true
		}
	case "function_definition":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name + "()", Kind: "func"}, true
		}
		if decl := n.ChildByFieldName("declarator", lang); decl != nil {
			if name := cleanSymbolName(extractCDeclaratorName(decl, lang, source)); name != "" {
				return SymbolCrumb{Name: name + "()", Kind: "func"}, true
			}
		}
	case "type_spec":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			symKind := "type"
			if tn := n.ChildByFieldName("type", lang); tn != nil {
				switch tn.Type(lang) {
				case "struct_type":
					symKind = "struct"
				case "interface_type":
					symKind = "interface"
				}
			}
			return SymbolCrumb{Name: name, Kind: symKind}, true
		}
	case "class_definition", "class_declaration":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name, Kind: "class"}, true
		}
	case "struct_item", "struct_specifier":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name, Kind: "struct"}, true
		}
	case "interface_declaration":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name, Kind: "interface"}, true
		}
	case "enum_item", "enum_declaration", "enum_specifier":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name, Kind: "enum"}, true
		}
	case "union_specifier":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name, Kind: "union"}, true
		}
	case "trait_item":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name, Kind: "trait"}, true
		}
	case "type_alias_declaration":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name, Kind: "type"}, true
		}
	case "mod_item", "module", "internal_module", "namespace_declaration":
		if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
			return SymbolCrumb{Name: name, Kind: "module"}, true
		}
	case "impl_item":
		ty := cleanSymbolName(nodeFieldText(n, "type", lang, source))
		tr := cleanSymbolName(nodeFieldText(n, "trait", lang, source))
		if ty != "" {
			if tr != "" {
				return SymbolCrumb{Name: "impl " + tr + " for " + ty, Kind: "impl"}, true
			}
			return SymbolCrumb{Name: "impl " + ty, Kind: "impl"}, true
		}
	case "variable_declarator":
		val := n.ChildByFieldName("value", lang)
		if val != nil {
			vk := val.Type(lang)
			if vk == "arrow_function" || vk == "function_expression" || vk == "function" {
				if name := cleanSymbolName(nodeFieldText(n, "name", lang, source)); name != "" {
					return SymbolCrumb{Name: name + "()", Kind: "func"}, true
				}
			}
		}
	case "pair":
		keyNode := n.ChildByFieldName("key", lang)
		if keyNode == nil && n.NamedChildCount() > 0 {
			keyNode = n.NamedChild(0)
		}
		if keyNode != nil {
			name := cleanSymbolName(strings.Trim(keyNode.Text(source), `"'`))
			if name != "" {
				if val := n.ChildByFieldName("value", lang); val != nil {
					vk := val.Type(lang)
					if vk == "arrow_function" || vk == "function_expression" || vk == "function" {
						return SymbolCrumb{Name: name + "()", Kind: "method"}, true
					}
				}
				return SymbolCrumb{Name: name, Kind: "key"}, true
			}
		}
	case "block_mapping_pair":
		if key := n.ChildByFieldName("key", lang); key != nil {
			if name := cleanSymbolName(strings.Trim(key.Text(source), `"'`)); name != "" {
				return SymbolCrumb{Name: name, Kind: "key"}, true
			}
		}
	case "table", "table_array_element":
		if n.NamedChildCount() > 0 {
			if name := cleanSymbolName(strings.Trim(n.NamedChild(0).Text(source), `"'`)); name != "" {
				return SymbolCrumb{Name: name, Kind: "section"}, true
			}
		}
	}
	return SymbolCrumb{}, false
}

func nodeFieldText(n *gotreesitter.Node, field string, lang *gotreesitter.Language, source []byte) string {
	if child := n.ChildByFieldName(field, lang); child != nil {
		return child.Text(source)
	}
	if field == "name" {
		count := n.NamedChildCount()
		for i := 0; i < count; i++ {
			ch := n.NamedChild(i)
			if ch == nil {
				continue
			}
			switch ch.Type(lang) {
			case "identifier", "type_identifier", "field_identifier", "property_identifier", "word":
				return ch.Text(source)
			}
		}
	}
	return ""
}

func extractGoReceiverType(recv *gotreesitter.Node, lang *gotreesitter.Language, source []byte) string {
	if recv == nil {
		return ""
	}
	var walk func(*gotreesitter.Node) string
	walk = func(n *gotreesitter.Node) string {
		if n == nil {
			return ""
		}
		if n.Type(lang) == "type_identifier" {
			return cleanSymbolName(n.Text(source))
		}
		count := n.NamedChildCount()
		for i := 0; i < count; i++ {
			if got := walk(n.NamedChild(i)); got != "" {
				return got
			}
		}
		return ""
	}
	return walk(recv)
}

func extractCDeclaratorName(n *gotreesitter.Node, lang *gotreesitter.Language, source []byte) string {
	if n == nil {
		return ""
	}
	if n.Type(lang) == "identifier" {
		return n.Text(source)
	}
	if inner := n.ChildByFieldName("declarator", lang); inner != nil {
		if got := extractCDeclaratorName(inner, lang, source); got != "" {
			return got
		}
	}
	count := n.NamedChildCount()
	for i := 0; i < count; i++ {
		if got := extractCDeclaratorName(n.NamedChild(i), lang, source); got != "" {
			return got
		}
	}
	return ""
}

func cleanSymbolName(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > 48 {
		s = s[:48]
	}
	return s
}

// captureToken maps Tree-sitter capture names onto Chroma TokenTypes so all
// SunBook color themes and terminal-default palettes apply consistently.
func captureToken(name string) (chroma.TokenType, bool) {
	if name == "" || name[0] == '_' || name == "none" || name == "spell" || name == "nospell" {
		return chroma.Text, false
	}
	switch {
	case name == "comment" || strings.HasPrefix(name, "comment."):
		return chroma.Comment, true
	case name == "keyword" || strings.HasPrefix(name, "keyword.") ||
		name == "include" || name == "conditional" || name == "repeat" || name == "exception":
		return chroma.Keyword, true
	case name == "string.special.key" || name == "property" || strings.HasPrefix(name, "property.") ||
		name == "field" || strings.HasPrefix(name, "field."):
		return chroma.NameAttribute, true
	case name == "escape" || strings.HasPrefix(name, "string.escape"):
		return chroma.LiteralStringEscape, true
	case name == "string" || strings.HasPrefix(name, "string.") || name == "character":
		return chroma.LiteralString, true
	case name == "number" || strings.HasPrefix(name, "number.") || name == "float" || name == "integer":
		return chroma.LiteralNumber, true
	case name == "constant.builtin" || strings.HasPrefix(name, "constant.builtin.") || name == "boolean":
		return chroma.KeywordConstant, true
	case name == "constant" || strings.HasPrefix(name, "constant."):
		return chroma.NameConstant, true
	case name == "function.builtin" || strings.HasPrefix(name, "function.builtin."):
		return chroma.NameBuiltin, true
	case name == "function" || strings.HasPrefix(name, "function.") ||
		name == "method" || strings.HasPrefix(name, "method.") || name == "constructor":
		return chroma.NameFunction, true
	case name == "type.builtin" || strings.HasPrefix(name, "type.builtin."):
		return chroma.KeywordType, true
	case name == "type" || strings.HasPrefix(name, "type.") ||
		name == "namespace" || name == "module" || name == "class":
		return chroma.NameClass, true
	case name == "operator.word":
		return chroma.OperatorWord, true
	case name == "operator" || strings.HasPrefix(name, "operator."):
		return chroma.Operator, true
	case name == "tag" || strings.HasPrefix(name, "tag."):
		return chroma.NameTag, true
	case name == "attribute" || strings.HasPrefix(name, "attribute."):
		return chroma.NameAttribute, true
	case name == "error":
		return chroma.Error, true
	case name == "punctuation" || strings.HasPrefix(name, "punctuation."):
		return chroma.Punctuation, true
	case name == "variable" || strings.HasPrefix(name, "variable."):
		return chroma.Name, true
	default:
		return chroma.Text, false
	}
}
