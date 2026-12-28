package ui

import (
	"path/filepath"
	"sync"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

func applyFontAttr(attr config.FontAttr, base bool) bool {
	switch attr {
	case config.FontAttrOn:
		return true
	case config.FontAttrOff:
		return false
	default:
		return base
	}
}

type tokenStyleCacheKey struct {
	base       tcell.Style
	syntaxName string
	font       config.FontDisplayStyle
}

type cachedTokenStyleTable struct {
	mu              sync.RWMutex
	base            tcell.Style
	theme           *chroma.Style
	terminalPalette bool
	font            config.FontDisplayStyle
	resolved        map[chroma.TokenType]tcell.Style
}

func (t *cachedTokenStyleTable) get(token chroma.TokenType) tcell.Style {
	t.mu.RLock()
	style, ok := t.resolved[token]
	t.mu.RUnlock()
	if ok {
		return style
	}
	style = t.compute(token)
	t.mu.Lock()
	t.resolved[token] = style
	t.mu.Unlock()
	return style
}

func (t *cachedTokenStyleTable) compute(token chroma.TokenType) tcell.Style {
	style := t.base
	entry := t.theme.Get(token)
	if entry.Colour.IsSet() {
		style = style.Foreground(tcell.NewRGBColor(int32(entry.Colour.Red()), int32(entry.Colour.Green()), int32(entry.Colour.Blue())))
	}
	if t.terminalPalette {
		style = t.base.Foreground(terminalTokenColor(token))
	}
	bold := entry.Bold == chroma.Yes
	italic := entry.Italic == chroma.Yes
	dim := false
	underline := false
	switch {
	case token.InCategory(chroma.Comment):
		italic = applyFontAttr(t.font.CommentItalic, italic)
		dim = t.font.CommentDim
	case token == chroma.KeywordType || token == chroma.NameClass || token == chroma.NameNamespace || token == chroma.NameBuiltinPseudo:
		bold = applyFontAttr(t.font.TypeBold, bold)
		italic = applyFontAttr(t.font.TypeItalic, italic)
		underline = t.font.TypeUnderline
	case token == chroma.NameFunction || token == chroma.NameFunctionMagic || token == chroma.NameBuiltin:
		bold = applyFontAttr(t.font.FunctionBold, bold)
	case token.InCategory(chroma.Keyword):
		bold = applyFontAttr(t.font.KeywordBold, bold)
		italic = applyFontAttr(t.font.KeywordItalic, italic)
	case token == chroma.OperatorWord:
		italic = applyFontAttr(t.font.OperatorItalic, italic)
	case token.InCategory(chroma.Punctuation) || token.InCategory(chroma.Operator):
		dim = t.font.PunctuationDim
	}
	if !t.font.AllowBold {
		bold = false
	}
	if !t.font.AllowItalic {
		italic = false
	}
	if bold {
		style = style.Bold(true)
	}
	if italic {
		style = style.Italic(true)
	}
	if dim {
		style = style.Dim(true)
	}
	if underline {
		style = style.Underline(tcell.UnderlineStyleDotted)
	}
	return style
}

var tokenStyleCache struct {
	mu      sync.RWMutex
	entries map[tokenStyleCacheKey]*cachedTokenStyleTable
}

func getTokenStyleTable(base tcell.Style, syntaxName string, font config.FontDisplayStyle) *cachedTokenStyleTable {
	if syntaxName == "" {
		syntaxName = "github-dark"
	}
	key := tokenStyleCacheKey{base: base, syntaxName: syntaxName, font: font}
	tokenStyleCache.mu.RLock()
	tbl := tokenStyleCache.entries[key]
	tokenStyleCache.mu.RUnlock()
	if tbl != nil {
		return tbl
	}
	terminalPalette := syntaxName == "terminal-dark" || syntaxName == "terminal-light"
	lookupName := syntaxName
	if terminalPalette {
		lookupName = "github-dark"
		if syntaxName == "terminal-light" {
			lookupName = "github"
		}
	}
	theme := styles.Get(lookupName)
	if theme == nil {
		theme = styles.Fallback
	}
	tbl = &cachedTokenStyleTable{
		base:            base,
		theme:           theme,
		terminalPalette: terminalPalette,
		font:            font,
		resolved:        make(map[chroma.TokenType]tcell.Style, 32),
	}
	tokenStyleCache.mu.Lock()
	if tokenStyleCache.entries == nil || len(tokenStyleCache.entries) >= 32 {
		tokenStyleCache.entries = make(map[tokenStyleCacheKey]*cachedTokenStyleTable, 8)
	}
	if existing := tokenStyleCache.entries[key]; existing != nil {
		tbl = existing
	} else {
		tokenStyleCache.entries[key] = tbl
	}
	tokenStyleCache.mu.Unlock()
	return tbl
}

func resolveTokenStyleFunc(base tcell.Style, syntaxName string) func(chroma.TokenType) tcell.Style {
	return resolveTokenStyleFuncWithFont(base, syntaxName, config.DefaultFontDisplay().Style)
}

func resolveTokenStyleFuncWithFont(base tcell.Style, syntaxName string, font config.FontDisplayStyle) func(chroma.TokenType) tcell.Style {
	tbl := getTokenStyleTable(base, syntaxName, font)
	return tbl.get
}

func styleSyntaxSpans(spans []syntax.Span, base tcell.Style, syntaxName string) []tokenSpan {
	return styleSyntaxSpansWithFont(spans, base, syntaxName, config.DefaultFontDisplay().Style)
}

func styleSyntaxSpansWithFont(spans []syntax.Span, base tcell.Style, syntaxName string, font config.FontDisplayStyle) []tokenSpan {
	if len(spans) == 0 {
		return nil
	}
	tbl := getTokenStyleTable(base, syntaxName, font)
	out := make([]tokenSpan, len(spans))
	for i, sp := range spans {
		out[i] = tokenSpan{Start: sp.Start, End: sp.End, Style: tbl.get(sp.Token)}
	}
	return out
}

// Tokenize a complete snapshot so multiline comments and strings retain their
// context. Supported languages use the pure-Go Tree-sitter engine; other
// languages fall back to Chroma. Stateless snapshots stay bounded at 2 MiB
// (persistent incremental editor trees allow up to syntax.MaxFileBytes).
func syntaxSpans(path, source string, base tcell.Style, syntaxName string) []tokenSpan {
	return syntaxSpansWithFont(path, source, base, syntaxName, config.DefaultFontDisplay().Style)
}

func syntaxSpansWithFont(path, source string, base tcell.Style, syntaxName string, font config.FontDisplayStyle) []tokenSpan {
	if len(source) == 0 || len(source) > 2*1024*1024 {
		return nil
	}
	if spans, handled := syntax.HighlightSource(path, []byte(source)); handled {
		return styleSyntaxSpansWithFont(spans, base, syntaxName, font)
	}
	iterator, err := chroma.Coalesce(matchLexer(path)).Tokenise(nil, source)
	if err != nil {
		return nil
	}
	tbl := getTokenStyleTable(base, syntaxName, font)
	var spans []tokenSpan
	offset := 0
	for token := iterator(); token != chroma.EOF; token = iterator() {
		spans = append(spans, tokenSpan{offset, offset + len(token.Value), tbl.get(token.Type)})
		offset += len(token.Value)
	}
	return spans
}

// lexers.Match tests every registered filename glob, which costs milliseconds;
// its result depends only on the base name.
var lexerCache struct {
	sync.Mutex
	byName map[string]chroma.Lexer
}

func matchLexer(path string) chroma.Lexer {
	name := filepath.Base(path)
	lexerCache.Lock()
	lex, ok := lexerCache.byName[name]
	lexerCache.Unlock()
	if ok {
		return lex
	}
	lex = lexers.Match(name)
	if lex == nil {
		lex = lexers.Fallback
	}
	lexerCache.Lock()
	if lexerCache.byName == nil || len(lexerCache.byName) >= 512 {
		lexerCache.byName = map[string]chroma.Lexer{}
	}
	lexerCache.byName[name] = lex
	lexerCache.Unlock()
	return lex
}

// shiftSpans moves highlight spans through one transaction's edits so the
// previous colours stay visible until the new snapshot is tokenized. Offsets
// map like mapOffset; spans removed entirely by an edit are dropped.
func shiftSpans(spans []tokenSpan, edits []text.Edit) []tokenSpan {
	m := offsetMapper{edits: edits}
	out := spans[:0]
	for _, span := range spans {
		span.Start, span.End = m.at(span.Start), m.at(span.End)
		if span.End > span.Start {
			out = append(out, span)
		}
	}
	return out
}

// offsetMapper maps non-decreasing offsets through sorted edits in one pass.
type offsetMapper struct {
	edits    []text.Edit
	i, delta int
}

func (m *offsetMapper) at(p int) int {
	for m.i < len(m.edits) && m.edits[m.i].End < p {
		e := m.edits[m.i]
		m.delta += len(e.Text) - (e.End - e.Start)
		m.i++
	}
	if m.i < len(m.edits) && p >= m.edits[m.i].Start {
		e := m.edits[m.i]
		return e.Start + m.delta + len(e.Text)
	}
	return p + m.delta
}

func terminalTokenColor(token chroma.TokenType) tcell.Color {
	switch {
	case token.InCategory(chroma.Comment):
		return tcell.ColorGray
	case token.InCategory(chroma.Keyword):
		return tcell.ColorPurple
	case token.InSubCategory(chroma.LiteralString):
		return tcell.ColorGreen
	case token.InSubCategory(chroma.LiteralNumber):
		return tcell.ColorTeal
	case token == chroma.NameFunction || token == chroma.NameBuiltin:
		return tcell.ColorBlue
	case token == chroma.NameClass || token == chroma.NameNamespace:
		return tcell.ColorOlive
	case token.InCategory(chroma.Operator):
		return tcell.ColorTeal
	case token.InCategory(chroma.Error):
		return tcell.ColorRed
	default:
		return tcell.ColorDefault
	}
}
