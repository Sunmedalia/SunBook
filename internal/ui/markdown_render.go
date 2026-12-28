package ui

import (
	"fmt"
	"html"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/gdamore/tcell/v3"
	"github.com/rivo/uniseg"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	mdtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"sunbook/internal/config"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
)

type markdownRole uint32

const (
	mdBold markdownRole = 1 << iota
	mdItalic
	mdCode
	mdHeading
	mdLink
	mdStrike
	mdMuted

	// Extended semantic roles for richer Markdown typography.
	mdH1
	mdH2
	mdH3
	mdH4
	mdCodeBlock
	mdCodeBorder
	mdCodeLang
	mdQuoteBar
	mdQuoteText
	mdCalloutNote
	mdCalloutTip
	mdCalloutImportant
	mdCalloutWarning
	mdCalloutCaution
	mdListMarker
	mdTaskChecked
	mdTaskUnchecked
	mdTaskDoneText
	mdTableHeader
	mdTableBorder
	mdTableAltRow
	mdRule
	mdImage
)

type markdownRun struct {
	Text  string
	Role  markdownRole
	Style *tcell.Style
}
type markdownLine []markdownRun

type markdownAnchor struct {
	SourcePos  float64 // continuous 0-based source position; line L spans [L, L+1)
	RenderLine int     // 0-based line in rendered output
}

type markdownRenderOptions struct {
	Base            tcell.Style
	Colors          palette
	Accent          tcell.Color
	Syntax          string
	Font            config.FontDisplayStyle
	TerminalPalette bool
	HighlightCode   bool
}

type markdownDocument struct {
	Lines     []markdownLine
	LineRoles []markdownRole
	Anchors   []markdownAnchor
}

type markdownLogicalLine struct {
	Runs         markdownLine
	Continuation markdownLine
	LineRole     markdownRole
	SourceStart  int
	SourceEnd    int
	NoWrap       bool
}

type markdownCallout struct {
	Label      string
	Role       markdownRole
	SkipPrefix int
}

const (
	maxMarkdownHighlightBlockBytes = 256 * 1024
	maxMarkdownHighlightTotalBytes = 512 * 1024
)

var mdLangLexerCache struct {
	sync.Mutex
	byLang map[string]chroma.Lexer
}

func markdownCodeVirtualPath(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "go", "golang":
		return "snippet.go"
	case "py", "python", "python3":
		return "snippet.py"
	case "js", "javascript", "mjs", "cjs", "jsx":
		return "snippet.js"
	case "ts", "typescript", "mts", "cts":
		return "snippet.ts"
	case "tsx":
		return "snippet.tsx"
	case "json", "jsonc":
		return "snippet.json"
	case "rs", "rust":
		return "snippet.rs"
	case "sh", "bash", "zsh", "shell":
		return "snippet.sh"
	case "yaml", "yml":
		return "snippet.yaml"
	case "c", "h":
		return "snippet.c"
	case "toml":
		return "snippet.toml"
	default:
		return ""
	}
}

func matchMarkdownCodeLexer(lang string) chroma.Lexer {
	key := strings.ToLower(strings.TrimSpace(lang))
	if key == "" {
		return nil
	}
	mdLangLexerCache.Lock()
	lex, ok := mdLangLexerCache.byLang[key]
	mdLangLexerCache.Unlock()
	if ok {
		return lex
	}
	lex = lexers.Get(key)
	mdLangLexerCache.Lock()
	if mdLangLexerCache.byLang == nil || len(mdLangLexerCache.byLang) >= 256 {
		mdLangLexerCache.byLang = map[string]chroma.Lexer{}
	}
	mdLangLexerCache.byLang[key] = lex
	mdLangLexerCache.Unlock()
	return lex
}

func highlightMarkdownCode(lang, code string, codeBase tcell.Style, syntaxName string, font config.FontDisplayStyle) []tokenSpan {
	if len(code) == 0 || len(code) > maxMarkdownHighlightBlockBytes {
		return nil
	}
	if vpath := markdownCodeVirtualPath(lang); vpath != "" {
		if spans, handled := syntax.HighlightSource(vpath, []byte(code)); handled {
			return styleSyntaxSpansWithFont(spans, codeBase, syntaxName, font)
		}
	}
	lex := matchMarkdownCodeLexer(lang)
	if lex == nil {
		return nil
	}
	iterator, err := chroma.Coalesce(lex).Tokenise(nil, code)
	if err != nil {
		return nil
	}
	tokenStyle := resolveTokenStyleFuncWithFont(codeBase, syntaxName, font)
	var spans []tokenSpan
	offset := 0
	for token := iterator(); token != chroma.EOF; token = iterator() {
		if len(token.Value) > 0 {
			spans = append(spans, tokenSpan{Start: offset, End: offset + len(token.Value), Style: tokenStyle(token.Type)})
			offset += len(token.Value)
		}
	}
	return spans
}

func stripMarkdownFrontMatter(source string) ([]byte, int) {
	if !strings.HasPrefix(source, "---\n") {
		return []byte(source), 0
	}
	rest := source[4:]
	cut := -1
	for _, marker := range []string{"\n---\n", "\n...\n"} {
		if idx := strings.Index(rest, marker); idx >= 0 {
			pos := 4 + idx + len(marker)
			if cut < 0 || pos < cut {
				cut = pos
			}
		}
	}
	if cut >= 0 {
		return []byte(source[cut:]), strings.Count(source[:cut], "\n")
	}
	if strings.HasSuffix(rest, "\n---") || strings.HasSuffix(rest, "\n...") {
		return nil, strings.Count(source, "\n") + 1
	}
	return []byte(source), 0
}

func buildByteLineStarts(data []byte) []int {
	starts := []int{0}
	for i, b := range data {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func byteOffsetToLine(starts []int, offset int) int {
	if len(starts) == 0 || offset <= 0 {
		return 0
	}
	idx := sort.Search(len(starts), func(i int) bool { return starts[i] > offset }) - 1
	if idx < 0 {
		return 0
	}
	return idx
}

func nodeSourceLines(n ast.Node, starts []int, lineOffset int) (int, int, bool) {
	minPos, maxPos := -1, -1
	addSeg := func(seg mdtext.Segment) {
		if seg.Start < 0 {
			return
		}
		if minPos < 0 || seg.Start < minPos {
			minPos = seg.Start
		}
		stop := seg.Stop
		if stop > seg.Start {
			stop--
		}
		if maxPos < 0 || stop > maxPos {
			maxPos = stop
		}
	}
	if n.Type() == ast.TypeBlock {
		lines := n.Lines()
		for i := 0; i < lines.Len(); i++ {
			addSeg(lines.At(i))
		}
	}
	if minPos < 0 {
		_ = ast.Walk(n, func(child ast.Node, entering bool) (ast.WalkStatus, error) {
			if !entering {
				return ast.WalkContinue, nil
			}
			switch node := child.(type) {
			case *ast.Text:
				addSeg(node.Segment)
			case *ast.FencedCodeBlock:
				if node.Info != nil {
					addSeg(node.Info.Segment)
				}
			}
			if child.Type() == ast.TypeBlock {
				lines := child.Lines()
				for i := 0; i < lines.Len(); i++ {
					addSeg(lines.At(i))
				}
			}
			return ast.WalkContinue, nil
		})
	}
	if minPos < 0 {
		return 0, 0, false
	}
	return lineOffset + byteOffsetToLine(starts, minPos), lineOffset + byteOffsetToLine(starts, maxPos), true
}

func cloneMarkdownLine(line markdownLine) markdownLine {
	if len(line) == 0 {
		return nil
	}
	out := make(markdownLine, len(line))
	copy(out, line)
	return out
}

func listItemTaskState(item ast.Node) (isTask bool, checked bool, checkbox *extast.TaskCheckBox) {
	first := item.FirstChild()
	if first == nil {
		return false, false, nil
	}
	switch first.(type) {
	case *ast.TextBlock, *ast.Paragraph:
		if cb, ok := first.FirstChild().(*extast.TaskCheckBox); ok {
			return true, cb.IsChecked, cb
		}
	}
	return false, false, nil
}

func detectMarkdownCallout(bq *ast.Blockquote, data []byte) (markdownCallout, *ast.Paragraph, bool) {
	firstPara, ok := bq.FirstChild().(*ast.Paragraph)
	if !ok {
		return markdownCallout{}, nil, false
	}
	var rawBuf strings.Builder
	for child := firstPara.FirstChild(); child != nil; child = child.NextSibling() {
		txt, ok := child.(*ast.Text)
		if !ok {
			break
		}
		rawBuf.Write(txt.Segment.Value(data))
		if txt.SoftLineBreak() || txt.HardLineBreak() {
			break
		}
	}
	raw := rawBuf.String()
	trimmed := strings.TrimLeft(raw, " \t")
	leadSpaces := len(raw) - len(trimmed)
	upper := strings.ToUpper(trimmed)
	specs := []struct {
		tag   string
		label string
		role  markdownRole
	}{
		{"[!NOTE]", "ℹ Note", mdCalloutNote},
		{"[!TIP]", "✦ Tip", mdCalloutTip},
		{"[!IMPORTANT]", "◆ Important", mdCalloutImportant},
		{"[!WARNING]", "▲ Warning", mdCalloutWarning},
		{"[!CAUTION]", "✖ Caution", mdCalloutCaution},
	}
	for _, spec := range specs {
		if !strings.HasPrefix(upper, spec.tag) {
			continue
		}
		rest := trimmed[len(spec.tag):]
		if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
			continue
		}
		skip := leadSpaces + len(spec.tag)
		for skip < len(raw) && (raw[skip] == ' ' || raw[skip] == '\t') {
			skip++
		}
		return markdownCallout{Label: spec.label, Role: spec.role, SkipPrefix: skip}, firstPara, true
	}
	return markdownCallout{}, nil, false
}

func headingLevelRole(level int) markdownRole {
	switch level {
	case 1:
		return mdH1
	case 2:
		return mdH2
	case 3:
		return mdH3
	default:
		return mdH4
	}
}

// Parse and lay out entirely in a background worker. No HTML execution, image
// loading, URL fetching, shell commands or terminal escape interpretation.
func markdownLines(source string, width int) []markdownLine {
	return renderMarkdownDocument(source, width, markdownRenderOptions{}).Lines
}

var sharedMarkdownParser = goldmark.New(goldmark.WithExtensions(extension.GFM))

func renderMarkdownDocument(source string, width int, opts markdownRenderOptions) markdownDocument {
	width = max(1, width)
	totalSrcLines := strings.Count(source, "\n") + 1
	data, lineOffset := stripMarkdownFrontMatter(source)
	lineStarts := buildByteLineStarts(data)

	doc := sharedMarkdownParser.Parser().Parse(mdtext.NewReader(data))

	var logical []markdownLogicalLine
	blank := func() {
		if len(logical) > 0 && len(logical[len(logical)-1].Runs) > 0 {
			logical = append(logical, markdownLogicalLine{SourceStart: -1, SourceEnd: -1})
		}
	}

	var skipCheckbox *extast.TaskCheckBox
	var calloutSkipPara *ast.Paragraph
	calloutSkipBytes := 0
	highlightedBytes := 0

	var inline func(ast.Node, markdownRole, int) markdownLine
	inline = func(n ast.Node, role markdownRole, depth int) markdownLine {
		if depth > 64 {
			return markdownLine{{Text: "… nesting limit", Role: mdMuted}}
		}
		skippingCallout := calloutSkipPara != nil && n == calloutSkipPara && calloutSkipBytes > 0
		var runs markdownLine
		for child := n.FirstChild(); child != nil; child = child.NextSibling() {
			switch node := child.(type) {
			case *ast.Text:
				value := string(node.Segment.Value(data))
				skipBreak := false
				if skippingCallout && calloutSkipBytes > 0 {
					consumed := min(len(value), calloutSkipBytes)
					value = value[consumed:]
					calloutSkipBytes -= consumed
					if calloutSkipBytes == 0 {
						skippingCallout = false
						calloutSkipPara = nil
						if value == "" {
							skipBreak = true
						}
					} else {
						skipBreak = true
					}
				}
				if value != "" {
					if !node.IsRaw() {
						value = html.UnescapeString(string(util.UnescapePunctuations([]byte(value))))
					}
					runs = append(runs, markdownRun{Text: value, Role: role})
				}
				if !skipBreak {
					if node.HardLineBreak() {
						runs = append(runs, markdownRun{Text: "\n", Role: role})
					} else if node.SoftLineBreak() {
						runs = append(runs, markdownRun{Text: " ", Role: role})
					}
				}
			case *ast.String:
				runs = append(runs, markdownRun{Text: string(node.Value), Role: role})
			case *ast.Emphasis:
				flag := mdItalic
				if node.Level == 2 {
					flag = mdBold
				}
				runs = append(runs, inline(child, role|flag, depth+1)...)
			case *ast.CodeSpan:
				runs = append(runs, inline(child, role|mdCode, depth+1)...)
			case *ast.Link:
				runs = append(runs, inline(child, role|mdLink, depth+1)...)
			case *ast.Image:
				runs = append(runs, markdownRun{Text: "[Image: ", Role: role | mdImage | mdMuted})
				runs = append(runs, inline(child, role|mdImage|mdMuted, depth+1)...)
				runs = append(runs, markdownRun{Text: "]", Role: role | mdImage | mdMuted})
			case *ast.AutoLink:
				runs = append(runs, markdownRun{Text: string(node.Label(data)), Role: role | mdLink})
			case *extast.Strikethrough:
				runs = append(runs, inline(child, role|mdStrike, depth+1)...)
			case *extast.TaskCheckBox:
				if node == skipCheckbox {
					skipCheckbox = nil
					continue
				}
				if node.IsChecked {
					runs = append(runs, markdownRun{Text: "☑ ", Role: mdTaskChecked})
				} else {
					runs = append(runs, markdownRun{Text: "☐ ", Role: mdTaskUnchecked})
				}
			case *ast.RawHTML:
				// Render text around tags; never execute or display raw HTML.
			default:
				runs = append(runs, inline(child, role, depth+1)...)
			}
		}
		return runs
	}

	var block func(ast.Node, markdownLine, markdownRole, int, int)
	block = func(n ast.Node, prefix markdownLine, textRole markdownRole, listDepth, depth int) {
		if depth > 64 {
			runs := append(cloneMarkdownLine(prefix), markdownRun{Text: "… nesting limit", Role: mdMuted})
			logical = append(logical, markdownLogicalLine{Runs: runs, Continuation: cloneMarkdownLine(prefix), SourceStart: -1, SourceEnd: -1})
			return
		}
		prefixW := markdownLineWidth(prefix)
		for child := n.FirstChild(); child != nil; child = child.NextSibling() {
			srcStart, srcEnd, hasSrc := nodeSourceLines(child, lineStarts, lineOffset)
			if !hasSrc {
				srcStart, srcEnd = -1, -1
			}
			switch node := child.(type) {
			case *ast.Heading:
				blank()
				levelRole := headingLevelRole(node.Level)
				runs := cloneMarkdownLine(prefix)
				cont := cloneMarkdownLine(prefix)
				if node.Level == 3 && width-prefixW >= 6 {
					runs = append(runs, markdownRun{Text: "▎ ", Role: mdHeading | mdH3})
					cont = append(cont, markdownRun{Text: "  ", Role: 0})
				} else if node.Level >= 4 && width-prefixW >= node.Level+4 {
					hashes := strings.Repeat("#", node.Level) + " "
					runs = append(runs, markdownRun{Text: hashes, Role: mdMuted})
					cont = append(cont, markdownRun{Text: strings.Repeat(" ", len(hashes)), Role: 0})
				}
				runs = append(runs, inline(child, mdBold|mdHeading|levelRole, 0)...)
				logical = append(logical, markdownLogicalLine{
					Runs:         runs,
					Continuation: cont,
					SourceStart:  srcStart,
					SourceEnd:    srcEnd,
				})
				if node.Level <= 2 {
					ruleW := max(1, width-prefixW)
					ruleCh := "─"
					if node.Level == 1 {
						ruleCh = "━"
					}
					ruleRuns := append(cloneMarkdownLine(prefix), markdownRun{Text: strings.Repeat(ruleCh, ruleW), Role: mdRule | levelRole | mdMuted})
					logical = append(logical, markdownLogicalLine{
						Runs:        ruleRuns,
						SourceStart: -1,
						SourceEnd:   -1,
						NoWrap:      true,
					})
				}
				blank()

			case *ast.Paragraph, *ast.TextBlock:
				inlined := inline(child, textRole, 0)
				if len(inlined) == 0 {
					continue
				}
				runs := append(cloneMarkdownLine(prefix), inlined...)
				logical = append(logical, markdownLogicalLine{
					Runs:         runs,
					Continuation: cloneMarkdownLine(prefix),
					SourceStart:  srcStart,
					SourceEnd:    srcEnd,
				})
				if _, ok := node.(*ast.Paragraph); ok {
					blank()
				}

			case *ast.List:
				index := node.Start
				for item := child.FirstChild(); item != nil; item = item.NextSibling() {
					start := len(logical)
					isTask, checked, cb := listItemTaskState(item)
					var marker markdownRun
					itemTextRole := textRole
					if isTask {
						skipCheckbox = cb
						if checked {
							marker = markdownRun{Text: "☑ ", Role: mdTaskChecked}
							itemTextRole |= mdTaskDoneText
						} else {
							marker = markdownRun{Text: "☐ ", Role: mdTaskUnchecked}
						}
					} else if node.IsOrdered() {
						marker = markdownRun{Text: fmt.Sprintf("%d. ", index), Role: mdListMarker}
						index++
					} else {
						bullet := "• "
						switch listDepth {
						case 1:
							bullet = "◦ "
						case 0:
							bullet = "• "
						default:
							bullet = "▪ "
						}
						marker = markdownRun{Text: bullet, Role: mdListMarker}
					}
					markerW := text.Width(marker.Text, 4)
					childPrefix := append(cloneMarkdownLine(prefix), markdownRun{Text: strings.Repeat(" ", markerW), Role: 0})
					markerIdx := len(prefix)
					block(item, childPrefix, itemTextRole, listDepth+1, depth+1)
					skipCheckbox = nil
					if len(logical) > start {
						if len(logical[start].Runs) > markerIdx {
							logical[start].Runs[markerIdx] = marker
						}
					} else {
						itemStart, itemEnd, itemHasSrc := nodeSourceLines(item, lineStarts, lineOffset)
						if !itemHasSrc {
							itemStart, itemEnd = -1, -1
						}
						runs := append(cloneMarkdownLine(prefix), marker)
						logical = append(logical, markdownLogicalLine{
							Runs:         runs,
							Continuation: childPrefix,
							SourceStart:  itemStart,
							SourceEnd:    itemEnd,
						})
					}
				}
				blank()

			case *ast.Blockquote:
				callout, skipNode, isCallout := detectMarkdownCallout(node, data)
				barRole := mdQuoteBar
				quoteTextRole := textRole | mdQuoteText
				if isCallout {
					barRole = callout.Role
					quoteTextRole = textRole
				}
				barPrefix := cloneMarkdownLine(prefix)
				if width-prefixW >= 6 {
					barPrefix = append(barPrefix, markdownRun{Text: "▎ ", Role: barRole})
				} else if width-prefixW >= 4 {
					barPrefix = append(barPrefix, markdownRun{Text: "│ ", Role: barRole})
				}
				if isCallout {
					titleRuns := append(cloneMarkdownLine(barPrefix), markdownRun{Text: callout.Label, Role: callout.Role | mdBold})
					logical = append(logical, markdownLogicalLine{
						Runs:         titleRuns,
						Continuation: cloneMarkdownLine(barPrefix),
						SourceStart:  srcStart,
						SourceEnd:    srcStart,
					})
					calloutSkipPara = skipNode
					calloutSkipBytes = callout.SkipPrefix
				}
				block(child, barPrefix, quoteTextRole, listDepth, depth+1)
				calloutSkipPara = nil
				calloutSkipBytes = 0
				blank()

			case *ast.FencedCodeBlock, *ast.CodeBlock:
				blank()
				lang := ""
				fenceOpenLine := srcStart
				if code, ok := node.(*ast.FencedCodeBlock); ok {
					lang = strings.TrimSpace(string(code.Language(data)))
					if code.Info != nil && code.Info.Segment.Start >= 0 {
						fenceOpenLine = lineOffset + byteOffsetToLine(lineStarts, code.Info.Segment.Start)
					} else if child.Lines().Len() > 0 {
						firstLine := lineOffset + byteOffsetToLine(lineStarts, child.Lines().At(0).Start)
						fenceOpenLine = max(lineOffset, firstLine-1)
					}
				}
				lineCount := child.Lines().Len()
				expanded := make([]string, lineCount)
				lineSrc := make([]int, lineCount)
				codeLineStarts := make([]int, lineCount)
				var joined strings.Builder
				for i := 0; i < lineCount; i++ {
					seg := child.Lines().At(i)
					raw := strings.TrimSuffix(string(seg.Value(data)), "\n")
					exp := expandTabs(raw, 4)
					expanded[i] = exp
					lineSrc[i] = lineOffset + byteOffsetToLine(lineStarts, seg.Start)
					codeLineStarts[i] = joined.Len()
					joined.WriteString(exp)
					if i+1 < lineCount {
						joined.WriteByte('\n')
					}
				}
				var spans []tokenSpan
				if opts.HighlightCode && lang != "" && joined.Len() > 0 && highlightedBytes+joined.Len() <= maxMarkdownHighlightTotalBytes {
					codeBase := opts.Base
					if !opts.TerminalPalette {
						codeBase = codeBase.Background(opts.Colors.inset)
					}
					spans = highlightMarkdownCode(lang, joined.String(), codeBase, opts.Syntax, opts.Font)
					highlightedBytes += joined.Len()
				}
				availW := width - prefixW
				framed := availW >= 8
				if framed {
					topRuns := cloneMarkdownLine(prefix)
					if lang != "" {
						badge := " " + fitLabel(lang, max(1, availW-4)) + " "
						badgeW := text.Width(badge, 4)
						rem := max(0, availW-2-badgeW)
						topRuns = append(topRuns,
							markdownRun{Text: "╭─", Role: mdCodeBorder},
							markdownRun{Text: badge, Role: mdCodeLang | mdBold},
						)
						if rem > 0 {
							topRuns = append(topRuns, markdownRun{Text: strings.Repeat("─", rem), Role: mdCodeBorder})
						}
					} else {
						topRuns = append(topRuns, markdownRun{Text: "╭" + strings.Repeat("─", max(0, availW-1)), Role: mdCodeBorder})
					}
					logical = append(logical, markdownLogicalLine{
						Runs:        topRuns,
						LineRole:    mdCodeBorder,
						SourceStart: fenceOpenLine,
						SourceEnd:   fenceOpenLine,
						NoWrap:      true,
					})
				}
				codePrefix := cloneMarkdownLine(prefix)
				if framed {
					codePrefix = append(codePrefix, markdownRun{Text: "│ ", Role: mdCodeBorder})
				} else if prefixW >= width {
					codePrefix = nil
				}
				spanIdx := 0
				for i, line := range expanded {
					lineStartByte := codeLineStarts[i]
					lineEndByte := lineStartByte + len(line)
					runs := cloneMarkdownLine(codePrefix)
					if len(spans) == 0 || len(line) == 0 {
						runs = append(runs, markdownRun{Text: line, Role: mdCode | mdCodeBlock})
					} else {
						for spanIdx < len(spans) && spans[spanIdx].End <= lineStartByte {
							spanIdx++
						}
						cursor := lineStartByte
						j := spanIdx
						for j < len(spans) && spans[j].Start < lineEndByte {
							sp := spans[j]
							s := max(cursor, sp.Start)
							e := min(lineEndByte, sp.End)
							if s > cursor {
								runs = append(runs, markdownRun{Text: line[cursor-lineStartByte : s-lineStartByte], Role: mdCode | mdCodeBlock})
							}
							if e > s {
								st := sp.Style
								runs = append(runs, markdownRun{Text: line[s-lineStartByte : e-lineStartByte], Role: mdCode | mdCodeBlock, Style: &st})
							}
							cursor = max(cursor, e)
							if sp.End <= lineEndByte {
								j++
							} else {
								break
							}
						}
						if cursor < lineEndByte {
							runs = append(runs, markdownRun{Text: line[cursor-lineStartByte:], Role: mdCode | mdCodeBlock})
						}
						spanIdx = j
					}
					logical = append(logical, markdownLogicalLine{
						Runs:         runs,
						Continuation: cloneMarkdownLine(codePrefix),
						LineRole:     mdCodeBlock,
						SourceStart:  lineSrc[i],
						SourceEnd:    lineSrc[i],
					})
				}
				if framed {
					fenceCloseLine := -1
					if len(lineSrc) > 0 {
						fenceCloseLine = min(totalSrcLines-1, lineSrc[len(lineSrc)-1]+1)
					} else if fenceOpenLine >= 0 {
						fenceCloseLine = min(totalSrcLines-1, fenceOpenLine+1)
					}
					botRuns := append(cloneMarkdownLine(prefix), markdownRun{Text: "╰" + strings.Repeat("─", max(0, availW-1)), Role: mdCodeBorder})
					logical = append(logical, markdownLogicalLine{
						Runs:        botRuns,
						LineRole:    mdCodeBorder,
						SourceStart: fenceCloseLine,
						SourceEnd:   fenceCloseLine,
						NoWrap:      true,
					})
				}
				blank()

			case *ast.ThematicBreak:
				ruleW := max(1, width-prefixW)
				runs := append(cloneMarkdownLine(prefix), markdownRun{Text: strings.Repeat("─", ruleW), Role: mdRule | mdMuted})
				logical = append(logical, markdownLogicalLine{
					Runs:        runs,
					SourceStart: -1,
					SourceEnd:   -1,
					NoWrap:      true,
				})
				blank()

			case *ast.HTMLBlock:
				// HTML and comments are intentionally omitted from terminal preview.

			case *extast.Table:
				blank()
				var rows []markdownTableRow
				for row := child.FirstChild(); row != nil; row = row.NextSibling() {
					_, header := row.(*extast.TableHeader)
					rowStart, _, rowHasSrc := nodeSourceLines(row, lineStarts, lineOffset)
					if !rowHasSrc {
						rowStart = srcStart
					}
					entry := markdownTableRow{Header: header, SourceLine: rowStart}
					role := markdownRole(0)
					if header {
						role = mdBold | mdTableHeader
					}
					for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
						entry.Cells = append(entry.Cells, inline(cell, role, 0))
					}
					rows = append(rows, entry)
				}
				logical = append(logical, layoutMarkdownTableLogical(rows, node.Alignments, prefix, width)...)
				blank()

			default:
				block(child, prefix, textRole, listDepth, depth+1)
			}
		}
	}

	block(doc, nil, 0, 0, 0)
	return wrapMarkdownDocument(logical, width, totalSrcLines)
}

type markdownTableRow struct {
	Cells      []markdownLine
	Header     bool
	SourceLine int
}

func markdownLineWidth(line markdownLine) int {
	width := 0
	for _, run := range line {
		width += text.Width(run.Text, 4)
	}
	return width
}

// Fit columns to the pane, then wrap each cell independently. Short label
// columns keep their natural width and leave the remaining space for prose.
func layoutMarkdownTableLogical(rows []markdownTableRow, alignments []extast.Alignment, prefix markdownLine, width int) []markdownLogicalLine {
	count := len(alignments)
	if count == 0 {
		return nil
	}
	widths := make([]int, count)
	for col := range widths {
		widths[col] = 1
	}
	for _, row := range rows {
		for col, cell := range row.Cells {
			if col < count {
				widths[col] = max(widths[col], markdownLineWidth(cell), 1)
			}
		}
	}
	prefixW := markdownLineWidth(prefix)
	available := width - prefixW - 3*(count-1)
	// Very narrow panes (or many columns) cannot retain the column grid. Flow
	// the complete row instead; never discard columns or replace text with “…”.
	if available < count*2 {
		var lines []markdownLogicalLine
		bodyIdx := 0
		for _, row := range rows {
			line := cloneMarkdownLine(prefix)
			for col, cell := range row.Cells {
				if col > 0 {
					line = append(line, markdownRun{Text: " │ ", Role: mdTableBorder | mdMuted})
				}
				line = append(line, cell...)
			}
			lineRole := markdownRole(0)
			if row.Header {
				lineRole = mdTableHeader
			} else {
				if bodyIdx%2 == 1 {
					lineRole = mdTableAltRow
				}
				bodyIdx++
			}
			lines = append(lines, markdownLogicalLine{
				Runs:         line,
				Continuation: cloneMarkdownLine(prefix),
				LineRole:     lineRole,
				SourceStart:  row.SourceLine,
				SourceEnd:    row.SourceLine,
			})
			if row.Header {
				divRuns := append(cloneMarkdownLine(prefix), markdownRun{Text: strings.Repeat("─", max(1, width-prefixW)), Role: mdTableBorder | mdMuted})
				lines = append(lines, markdownLogicalLine{
					Runs:        divRuns,
					SourceStart: -1,
					SourceEnd:   -1,
					NoWrap:      true,
				})
			}
		}
		return lines
	}
	order := make([]int, count)
	for col := range order {
		order[col] = col
	}
	sort.SliceStable(order, func(i, j int) bool { return widths[order[i]] < widths[order[j]] })
	for position, col := range order {
		widths[col] = min(widths[col], available/(count-position))
		available -= widths[col]
	}
	var lines []markdownLogicalLine
	bodyIdx := 0
	for _, row := range rows {
		wrapped := make([][]markdownLine, count)
		height := 1
		for col := range widths {
			var cell markdownLine
			if col < len(row.Cells) {
				cell = row.Cells[col]
			}
			wrapped[col] = wrapMarkdown([]markdownLine{cell}, widths[col])
			height = max(height, len(wrapped[col]))
		}
		lineRole := markdownRole(0)
		if row.Header {
			lineRole = mdTableHeader
		} else {
			if bodyIdx%2 == 1 {
				lineRole = mdTableAltRow
			}
			bodyIdx++
		}
		for y := 0; y < height; y++ {
			line := cloneMarkdownLine(prefix)
			for col, w := range widths {
				if col > 0 {
					line = append(line, markdownRun{Text: " │ ", Role: mdTableBorder | mdMuted})
				}
				var cell markdownLine
				if y < len(wrapped[col]) {
					cell = wrapped[col][y]
				}
				padding := max(0, w-markdownLineWidth(cell))
				left := 0
				switch alignments[col] {
				case extast.AlignRight:
					left = padding
				case extast.AlignCenter:
					left = padding / 2
				}
				if left > 0 {
					line = append(line, markdownRun{Text: strings.Repeat(" ", left), Role: lineRole})
				}
				line = append(line, cell...)
				if padding > left {
					line = append(line, markdownRun{Text: strings.Repeat(" ", padding-left), Role: lineRole})
				}
			}
			src := -1
			if y == 0 {
				src = row.SourceLine
			}
			lines = append(lines, markdownLogicalLine{
				Runs:        line,
				LineRole:    lineRole,
				SourceStart: src,
				SourceEnd:   src,
				NoWrap:      true,
			})
		}
		if row.Header {
			var div strings.Builder
			for col, w := range widths {
				if col > 0 {
					div.WriteString("─┼─")
				}
				div.WriteString(strings.Repeat("─", w))
			}
			divRuns := append(cloneMarkdownLine(prefix), markdownRun{Text: div.String(), Role: mdTableBorder | mdMuted})
			lines = append(lines, markdownLogicalLine{
				Runs:        divRuns,
				SourceStart: -1,
				SourceEnd:   -1,
				NoWrap:      true,
			})
		}
	}
	return lines
}

func sameMarkdownStyle(a, b *tcell.Style) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func sanitizeMarkdownGrapheme(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return ' '
		}
		return r
	}, s)
}

func firstRuneOf(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}

func isLineStartForbiddenPunct(s string) bool {
	r := firstRuneOf(s)
	switch r {
	case '，', '。', '！', '？', '、', '；', '：', '）', '】', '》', '」', '』', '”', '’', '〉', '〕', '｝', '］', '·', '…', '—':
		return true
	}
	return false
}

func isLineEndForbiddenOpen(s string) bool {
	r := firstRuneOf(s)
	switch r {
	case '（', '【', '《', '「', '『', '“', '‘', '〈', '〔', '｛', '［':
		return true
	}
	return false
}

func isBreakableCJK(s string) bool {
	if isLineStartForbiddenPunct(s) || isLineEndForbiddenOpen(s) {
		return false
	}
	r := firstRuneOf(s)
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func clipMarkdownLine(line markdownLine, width int) markdownLine {
	if width <= 0 {
		return nil
	}
	var out markdownLine
	col := 0
	for _, run := range line {
		g := uniseg.NewGraphemes(run.Text)
		for g.Next() {
			s := sanitizeMarkdownGrapheme(g.Str())
			if s == "\n" {
				s = " "
			}
			w := max(1, uniseg.StringWidth(s))
			if col+w > width {
				return out
			}
			if len(out) > 0 && out[len(out)-1].Role == run.Role && sameMarkdownStyle(out[len(out)-1].Style, run.Style) {
				out[len(out)-1].Text += s
			} else {
				out = append(out, markdownRun{Text: s, Role: run.Role, Style: run.Style})
			}
			col += w
		}
	}
	return out
}

func wrapMarkdown(lines []markdownLine, width int) []markdownLine {
	logical := make([]markdownLogicalLine, len(lines))
	for i, line := range lines {
		logical[i] = markdownLogicalLine{Runs: line, SourceStart: -1, SourceEnd: -1}
	}
	return wrapMarkdownDocument(logical, max(1, width), 1).Lines
}

type rawMarkdownAnchor struct {
	pos        float64
	renderLine int
	isEnd      bool
}

func wrapMarkdownDocument(lines []markdownLogicalLine, width, totalSrcLines int) markdownDocument {
	type glyph struct {
		text  string
		role  markdownRole
		style *tcell.Style
		width int
	}
	width = max(1, width)
	var outLines []markdownLine
	var outRoles []markdownRole
	var rawAnchors []rawMarkdownAnchor

	for _, ll := range lines {
		firstVis := len(outLines)
		if ll.NoWrap {
			outLines = append(outLines, clipMarkdownLine(ll.Runs, width))
			outRoles = append(outRoles, ll.LineRole)
			if ll.SourceStart >= 0 {
				rawAnchors = append(rawAnchors, rawMarkdownAnchor{pos: float64(ll.SourceStart), renderLine: firstVis})
			}
			continue
		}
		cont := ll.Continuation
		contW := markdownLineWidth(cont)
		if contW > 0 && contW+4 > width {
			cont = nil
			contW = 0
		}

		var row markdownLine
		column := 0
		justWrapped := false
		var word []glyph
		wordWidth := 0

		appendText := func(s string, role markdownRole, style *tcell.Style) {
			if len(row) > 0 && row[len(row)-1].Role == role && sameMarkdownStyle(row[len(row)-1].Style, style) {
				row[len(row)-1].Text += s
			} else {
				row = append(row, markdownRun{Text: s, Role: role, Style: style})
			}
		}
		startContinuation := func() {
			for _, cr := range cont {
				appendText(cr.Text, cr.Role, cr.Style)
			}
			column = contW
		}
		flushRow := func(autoWrap bool) {
			outLines = append(outLines, row)
			outRoles = append(outRoles, ll.LineRole)
			row = nil
			column = 0
			if len(cont) > 0 {
				startContinuation()
			}
			justWrapped = autoWrap
		}
		appendGlyph := func(g glyph) {
			if column+g.width > width && column > contW {
				flushRow(true)
			} else if column+g.width > width && column > 0 {
				flushRow(true)
			}
			if g.width > width {
				g.text = "\ufffd"
				g.width = 1
			}
			appendText(g.text, g.role, g.style)
			column += g.width
			justWrapped = false
		}
		flushWord := func() {
			if len(word) == 0 {
				return
			}
			lineBudget := width - contW
			if column > contW && wordWidth <= lineBudget && column+wordWidth > width {
				flushRow(true)
			}
			for _, g := range word {
				appendGlyph(g)
			}
			word = word[:0]
			wordWidth = 0
		}

		for _, run := range ll.Runs {
			g := uniseg.NewGraphemes(run.Text)
			for g.Next() {
				s := g.Str()
				if s == "\n" {
					flushWord()
					flushRow(false)
					continue
				}
				if run.Role&mdCode != 0 {
					flushWord()
				}
				// Remove terminal controls, including OSC/CSI starts and bidi
				// overrides. Preserve combining and ZWJ graphemes unchanged.
				s = sanitizeMarkdownGrapheme(s)
				item := glyph{text: s, role: run.Role, style: run.Style, width: max(1, uniseg.StringWidth(s))}
				switch {
				case run.Role&mdCode != 0:
					appendGlyph(item)
				case strings.TrimSpace(s) == "":
					flushWord()
					if justWrapped {
						continue
					}
					if column < width {
						appendGlyph(item)
					}
				case isLineStartForbiddenPunct(s):
					word = append(word, item)
					wordWidth += item.width
					flushWord()
				case isLineEndForbiddenOpen(s):
					flushWord()
					word = append(word, item)
					wordWidth += item.width
				case isBreakableCJK(s):
					if len(word) > 0 && !isLineEndForbiddenOpen(word[len(word)-1].text) {
						flushWord()
					}
					word = append(word, item)
					wordWidth += item.width
				default:
					if len(word) > 0 && isBreakableCJK(word[len(word)-1].text) {
						flushWord()
					}
					word = append(word, item)
					wordWidth += item.width
				}
			}
		}
		flushWord()
		outLines = append(outLines, row)
		outRoles = append(outRoles, ll.LineRole)
		lastVis := len(outLines) - 1
		if ll.SourceStart >= 0 {
			rawAnchors = append(rawAnchors, rawMarkdownAnchor{pos: float64(ll.SourceStart), renderLine: firstVis})
			if ll.SourceEnd > ll.SourceStart || lastVis > firstVis {
				rawAnchors = append(rawAnchors, rawMarkdownAnchor{
					pos:        float64(ll.SourceEnd + 1),
					renderLine: lastVis + 1,
					isEnd:      true,
				})
			}
		}
	}

	anchors := normalizeMarkdownAnchors(rawAnchors, max(1, totalSrcLines), len(outLines))
	return markdownDocument{
		Lines:     outLines,
		LineRoles: outRoles,
		Anchors:   anchors,
	}
}

func normalizeMarkdownAnchors(raw []rawMarkdownAnchor, totalSrcLines, totalRenderLines int) []markdownAnchor {
	maxSrc := float64(max(1, totalSrcLines))
	maxRender := max(0, totalRenderLines)
	type entry struct {
		anchor markdownAnchor
		isEnd  bool
	}
	entries := make([]entry, 0, len(raw)+2)
	entries = append(entries, entry{anchor: markdownAnchor{SourcePos: 0, RenderLine: 0}})
	for _, a := range raw {
		s := max(0.0, min(a.pos, maxSrc))
		r := max(0, min(a.renderLine, maxRender))
		last := entries[len(entries)-1]
		if s < last.anchor.SourcePos {
			continue
		}
		if r < last.anchor.RenderLine {
			r = last.anchor.RenderLine
		}
		if s == last.anchor.SourcePos {
			// Replace a synthetic block-end anchor with an explicit start anchor
			// at the same source line so jumping to that line lands on its header.
			if last.isEnd && !a.isEnd {
				entries[len(entries)-1] = entry{anchor: markdownAnchor{SourcePos: s, RenderLine: r}, isEnd: false}
			}
			continue
		}
		entries = append(entries, entry{anchor: markdownAnchor{SourcePos: s, RenderLine: r}, isEnd: a.isEnd})
	}
	last := entries[len(entries)-1]
	if last.anchor.SourcePos < maxSrc {
		entries = append(entries, entry{anchor: markdownAnchor{SourcePos: maxSrc, RenderLine: max(last.anchor.RenderLine, maxRender)}, isEnd: true})
	} else if last.anchor.RenderLine < maxRender && len(entries) > 1 {
		entries[len(entries)-1].anchor.RenderLine = maxRender
	}
	anchors := make([]markdownAnchor, len(entries))
	for i, e := range entries {
		anchors[i] = e.anchor
	}
	return anchors
}

func mapSourcePosToRender(anchors []markdownAnchor, srcPos float64) int {
	if len(anchors) == 0 {
		return 0
	}
	if srcPos <= anchors[0].SourcePos {
		return anchors[0].RenderLine
	}
	last := anchors[len(anchors)-1]
	if srcPos >= last.SourcePos {
		return last.RenderLine
	}
	idx := sort.Search(len(anchors), func(i int) bool {
		return anchors[i].SourcePos > srcPos
	})
	if idx <= 0 {
		return anchors[0].RenderLine
	}
	lo := anchors[idx-1]
	hi := anchors[idx]
	span := hi.SourcePos - lo.SourcePos
	if span <= 0 {
		return lo.RenderLine
	}
	t := (srcPos - lo.SourcePos) / span
	return lo.RenderLine + int(t*float64(hi.RenderLine-lo.RenderLine)+0.5)
}

func mapRenderLineToSourcePos(anchors []markdownAnchor, renderLine int) float64 {
	if len(anchors) == 0 {
		return 0
	}
	if renderLine <= anchors[0].RenderLine {
		return anchors[0].SourcePos
	}
	last := anchors[len(anchors)-1]
	if renderLine >= last.RenderLine {
		loIdx := len(anchors) - 1
		for loIdx > 0 && anchors[loIdx-1].RenderLine == last.RenderLine {
			loIdx--
		}
		return anchors[loIdx].SourcePos
	}
	hiIdx := sort.Search(len(anchors), func(i int) bool {
		return anchors[i].RenderLine > renderLine
	})
	if hiIdx <= 0 {
		return anchors[0].SourcePos
	}
	// hiIdx-1 is the last source anchor mapped to its RenderLine (<= renderLine),
	// so stepping past a render line that absorbed omitted YAML front matter or
	// HTML comments interpolates from the real visible content rather than back
	// into the omitted lines.
	lo := anchors[hiIdx-1]
	hi := anchors[hiIdx]
	span := float64(hi.RenderLine - lo.RenderLine)
	if span <= 0 {
		return lo.SourcePos
	}
	t := float64(renderLine-lo.RenderLine) / span
	return lo.SourcePos + t*(hi.SourcePos-lo.SourcePos)
}
