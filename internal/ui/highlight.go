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

func resolveTokenStyleFunc(base tcell.Style, syntaxName string) func(chroma.TokenType) tcell.Style {
	return resolveTokenStyleFuncWithFont(base, syntaxName, config.DefaultFontDisplay().Style)
}

func resolveTokenStyleFuncWithFont(base tcell.Style, syntaxName string, font config.FontDisplayStyle) func(chroma.TokenType) tcell.Style {
	if syntaxName == "" {
		syntaxName = "github-dark"
	}
	terminalPalette := syntaxName == "terminal-dark" || syntaxName == "terminal-light"
	if terminalPalette {
		light := syntaxName == "terminal-light"
		syntaxName = "github-dark"
		if light {
			syntaxName = "github"
		}
	}
	theme := styles.Get(syntaxName)
	if theme == nil {
		theme = styles.Fallback
	}
	resolved := map[chroma.TokenType]tcell.Style{}
	return func(token chroma.TokenType) tcell.Style {
		if style, ok := resolved[token]; ok {
			return style
		}
		style := base
		entry := theme.Get(token)
		if entry.Colour.IsSet() {
			style = style.Foreground(tcell.NewRGBColor(int32(entry.Colour.Red()), int32(entry.Colour.Green()), int32(entry.Colour.Blue())))
		}
		if terminalPalette {
			style = base.Foreground(terminalTokenColor(token))
		}
		bold := entry.Bold == chroma.Yes
		italic := entry.Italic == chroma.Yes
		dim := false
		underline := false
		switch {
		case token.InCategory(chroma.Comment):
			italic = applyFontAttr(font.CommentItalic, italic)
			dim = font.CommentDim
		case token == chroma.KeywordType || token == chroma.NameClass || token == chroma.NameNamespace || token == chroma.NameBuiltinPseudo:
			bold = applyFontAttr(font.TypeBold, bold)
			italic = applyFontAttr(font.TypeItalic, italic)
			underline = font.TypeUnderline
		case token == chroma.NameFunction || token == chroma.NameFunctionMagic || token == chroma.NameBuiltin:
			bold = applyFontAttr(font.FunctionBold, bold)
		case token.InCategory(chroma.Keyword):
			bold = applyFontAttr(font.KeywordBold, bold)
			italic = applyFontAttr(font.KeywordItalic, italic)
		case token == chroma.OperatorWord:
			italic = applyFontAttr(font.OperatorItalic, italic)
		case token.InCategory(chroma.Punctuation) || token.InCategory(chroma.Operator):
			dim = font.PunctuationDim
		}
		if !font.AllowBold {
			bold = false
		}
		if !font.AllowItalic {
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
		resolved[token] = style
		return style
	}
}

func styleSyntaxSpans(spans []syntax.Span, base tcell.Style, syntaxName string) []tokenSpan {
	return styleSyntaxSpansWithFont(spans, base, syntaxName, config.DefaultFontDisplay().Style)
}

func styleSyntaxSpansWithFont(spans []syntax.Span, base tcell.Style, syntaxName string, font config.FontDisplayStyle) []tokenSpan {
	if len(spans) == 0 {
		return nil
	}
	tokenStyle := resolveTokenStyleFuncWithFont(base, syntaxName, font)
	out := make([]tokenSpan, len(spans))
	for i, sp := range spans {
		out[i] = tokenSpan{Start: sp.Start, End: sp.End, Style: tokenStyle(sp.Token)}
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
	tokenStyle := resolveTokenStyleFuncWithFont(base, syntaxName, font)
	var spans []tokenSpan
	offset := 0
	for token := iterator(); token != chroma.EOF; token = iterator() {
		spans = append(spans, tokenSpan{offset, offset + len(token.Value), tokenStyle(token.Type)})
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
