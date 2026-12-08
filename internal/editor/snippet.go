package editor

import (
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SnippetStopSpec describes one tabstop occurrence inside a ParsedSnippet.
type SnippetStopSpec struct {
	Index   int      // 0 is the final exit stop; positive numbers advance in ascending order
	Order   int      // Preorder parse index used for boundary gravity disambiguation
	Parent  int      // Index of enclosing stop in ParsedSnippet.Stops, or -1 if top-level
	Start   int      // Inclusive UTF-8 byte offset within ParsedSnippet.Text
	End     int      // Exclusive UTF-8 byte offset within ParsedSnippet.Text
	Choices []string // Non-empty for choice placeholders (${n|a,b,c|})
}

// ParsedSnippet is an expanded LSP / TextMate snippet ready for buffer insertion
// and MarkSet anchoring.
type ParsedSnippet struct {
	Text      string
	Stops     []SnippetStopSpec
	StopOrder []int // Distinct tabstop indices in visit order (positive ascending, ending with 0)
}

// HasInteractiveStops reports whether the snippet contains at least one positive
// tabstop requiring an active Tab/Shift+Tab editing session.
func (p ParsedSnippet) HasInteractiveStops() bool {
	for _, idx := range p.StopOrder {
		if idx > 0 {
			return true
		}
	}
	return false
}

// InitialCursor returns the preferred cursor offset for non-interactive snippets
// (explicit $0 if present, otherwise end of text).
func (p ParsedSnippet) InitialCursor() int {
	for _, st := range p.Stops {
		if st.Index == 0 {
			return st.Start
		}
	}
	return len(p.Text)
}

// SnippetContext supplies document indentation and standard LSP variable values.
type SnippetContext struct {
	Indent        string
	TabPad        string
	Filename      string
	Filepath      string
	Directory     string
	CurrentLine   string
	LineNumber    int // 1-based
	SelectedText  string
	ClipboardText string
	Now           time.Time
}

type snipNodeKind uint8

const (
	snipNodeText snipNodeKind = iota
	snipNodeTabstop
	snipNodePlaceholder
	snipNodeChoice
	snipNodeVariable
)

type snipNode struct {
	kind     snipNodeKind
	text     string
	index    int
	varName  string
	choices  []string
	children []snipNode
}

// ParseSnippet parses an LSP 3.17 / TextMate snippet string into expanded text
// and byte-offset tabstop specifications. Malformed syntax degrades safely to
// literal text without panicking.
func ParseSnippet(raw string, ctx SnippetContext) ParsedSnippet {
	nodes, _ := parseSnippetNodes(raw, false)

	// Pass 1: gather canonical default text and choices per tabstop index so
	// mirrored occurrences (even those appearing before ${1:default}) initialize
	// with matching text.
	defaultText := map[int]string{}
	defaultChoices := map[int][]string{}
	var collectDefaults func([]snipNode)
	collectDefaults = func(list []snipNode) {
		for _, n := range list {
			switch n.kind {
			case snipNodePlaceholder:
				if _, exists := defaultText[n.index]; !exists {
					var sb strings.Builder
					renderPlainNodes(n.children, ctx, &sb)
					if sb.Len() > 0 {
						defaultText[n.index] = sb.String()
					}
				}
				collectDefaults(n.children)
			case snipNodeChoice:
				if len(n.choices) > 0 {
					if _, exists := defaultText[n.index]; !exists {
						defaultText[n.index] = n.choices[0]
					}
					if _, exists := defaultChoices[n.index]; !exists {
						defaultChoices[n.index] = append([]string(nil), n.choices...)
					}
				}
			case snipNodeVariable:
				collectDefaults(n.children)
			}
		}
	}
	collectDefaults(nodes)

	// Pass 2: render expanded text and capture byte ranges for every stop.
	var out strings.Builder
	var stops []SnippetStopSpec
	hasZero := false

	writeFormatted := func(s string) {
		if s == "" {
			return
		}
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\r", "\n")
		for i := 0; i < len(s); i++ {
			ch := s[i]
			switch ch {
			case '\n':
				out.WriteByte('\n')
				out.WriteString(ctx.Indent)
			case '\t':
				if ctx.TabPad != "" {
					out.WriteString(ctx.TabPad)
				} else {
					out.WriteByte('\t')
				}
			default:
				out.WriteByte(ch)
			}
		}
	}

	var expand func(list []snipNode, parentStop int)
	expand = func(list []snipNode, parentStop int) {
		for _, n := range list {
			switch n.kind {
			case snipNodeText:
				writeFormatted(n.text)

			case snipNodeTabstop:
				if n.index == 0 {
					hasZero = true
				}
				start := out.Len()
				stopIdx := len(stops)
				stops = append(stops, SnippetStopSpec{
					Index:   n.index,
					Order:   stopIdx,
					Parent:  parentStop,
					Start:   start,
					End:     start,
					Choices: append([]string(nil), defaultChoices[n.index]...),
				})
				if n.index > 0 {
					if def := defaultText[n.index]; def != "" {
						writeFormatted(def)
					}
				}
				stops[stopIdx].End = out.Len()

			case snipNodePlaceholder:
				if n.index == 0 {
					hasZero = true
				}
				start := out.Len()
				stopIdx := len(stops)
				stops = append(stops, SnippetStopSpec{
					Index:   n.index,
					Order:   stopIdx,
					Parent:  parentStop,
					Start:   start,
					End:     start,
					Choices: append([]string(nil), defaultChoices[n.index]...),
				})
				expand(n.children, stopIdx)
				stops[stopIdx].End = out.Len()

			case snipNodeChoice:
				if n.index == 0 {
					hasZero = true
				}
				start := out.Len()
				stopIdx := len(stops)
				choices := append([]string(nil), n.choices...)
				stops = append(stops, SnippetStopSpec{
					Index:   n.index,
					Order:   stopIdx,
					Parent:  parentStop,
					Start:   start,
					End:     start,
					Choices: choices,
				})
				if len(choices) > 0 {
					writeFormatted(choices[0])
				}
				stops[stopIdx].End = out.Len()

			case snipNodeVariable:
				val, known := resolveSnippetVariable(n.varName, ctx)
				if known && val != "" {
					writeFormatted(val)
				} else if len(n.children) > 0 {
					expand(n.children, parentStop)
				} else if !known && n.text != "" {
					// Bare unknown $VAR (without braces) stays literal (e.g. $SHELL_VAR).
					writeFormatted(n.text)
				}
			}
		}
	}
	expand(nodes, -1)

	textStr := out.String()
	if !hasZero {
		idx := len(stops)
		stops = append(stops, SnippetStopSpec{
			Index:  0,
			Order:  idx,
			Parent: -1,
			Start:  len(textStr),
			End:    len(textStr),
		})
	}

	seenIdx := map[int]bool{}
	var posIndices []int
	hasZeroStop := false
	for _, st := range stops {
		if seenIdx[st.Index] {
			continue
		}
		seenIdx[st.Index] = true
		if st.Index == 0 {
			hasZeroStop = true
		} else if st.Index > 0 {
			posIndices = append(posIndices, st.Index)
		}
	}
	sort.Ints(posIndices)
	if hasZeroStop {
		posIndices = append(posIndices, 0)
	}

	return ParsedSnippet{
		Text:      textStr,
		Stops:     stops,
		StopOrder: posIndices,
	}
}

func renderPlainNodes(list []snipNode, ctx SnippetContext, out *strings.Builder) {
	for _, n := range list {
		switch n.kind {
		case snipNodeText:
			out.WriteString(n.text)
		case snipNodePlaceholder:
			renderPlainNodes(n.children, ctx, out)
		case snipNodeChoice:
			if len(n.choices) > 0 {
				out.WriteString(n.choices[0])
			}
		case snipNodeVariable:
			if val, known := resolveSnippetVariable(n.varName, ctx); known && val != "" {
				out.WriteString(val)
			} else if len(n.children) > 0 {
				renderPlainNodes(n.children, ctx, out)
			} else if !known && n.text != "" {
				out.WriteString(n.text)
			}
		}
	}
}

func resolveSnippetVariable(name string, ctx SnippetContext) (string, bool) {
	now := ctx.Now
	if now.IsZero() {
		now = time.Now()
	}
	switch name {
	case "TM_SELECTED_TEXT":
		return ctx.SelectedText, true
	case "TM_CURRENT_LINE":
		return ctx.CurrentLine, true
	case "TM_LINE_INDEX":
		if ctx.LineNumber <= 0 {
			return "0", true
		}
		return strconv.Itoa(ctx.LineNumber - 1), true
	case "TM_LINE_NUMBER":
		if ctx.LineNumber <= 0 {
			return "1", true
		}
		return strconv.Itoa(ctx.LineNumber), true
	case "TM_FILENAME":
		return ctx.Filename, true
	case "TM_FILENAME_BASE":
		ext := filepath.Ext(ctx.Filename)
		return strings.TrimSuffix(ctx.Filename, ext), true
	case "TM_DIRECTORY":
		return ctx.Directory, true
	case "TM_FILEPATH":
		return ctx.Filepath, true
	case "CLIPBOARD":
		return ctx.ClipboardText, true
	case "CURRENT_YEAR":
		return now.Format("2006"), true
	case "CURRENT_YEAR_SHORT":
		return now.Format("06"), true
	case "CURRENT_MONTH":
		return now.Format("01"), true
	case "CURRENT_DATE":
		return now.Format("02"), true
	case "CURRENT_HOUR":
		return now.Format("15"), true
	case "CURRENT_MINUTE":
		return now.Format("04"), true
	case "CURRENT_SECOND":
		return now.Format("05"), true
	default:
		return "", false
	}
}

func isSnippetVarStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func isSnippetVarContinue(b byte) bool {
	return isSnippetVarStart(b) || (b >= '0' && b <= '9')
}

func parseSnippetNodes(s string, inBrace bool) ([]snipNode, int) {
	var nodes []snipNode
	var lit strings.Builder
	flushLit := func() {
		if lit.Len() > 0 {
			nodes = append(nodes, snipNode{kind: snipNodeText, text: lit.String()})
			lit.Reset()
		}
	}

	i := 0
	for i < len(s) {
		ch := s[i]
		if ch == '\\' && i+1 < len(s) {
			next := s[i+1]
			if next == '$' || next == '}' || next == '\\' {
				lit.WriteByte(next)
				i += 2
				continue
			}
		}
		if inBrace && ch == '}' {
			flushLit()
			return nodes, i + 1
		}
		if ch == '$' && i+1 < len(s) {
			next := s[i+1]
			// Bare tabstop: $0, $1, $12
			if next >= '0' && next <= '9' {
				j := i + 1
				num := 0
				for j < len(s) && s[j] >= '0' && s[j] <= '9' {
					num = num*10 + int(s[j]-'0')
					j++
				}
				flushLit()
				nodes = append(nodes, snipNode{kind: snipNodeTabstop, index: num})
				i = j
				continue
			}
			// Bare variable: $TM_FILENAME, $SHELL_VAR
			if isSnippetVarStart(next) {
				j := i + 1
				for j < len(s) && isSnippetVarContinue(s[j]) {
					j++
				}
				flushLit()
				nodes = append(nodes, snipNode{
					kind:    snipNodeVariable,
					varName: s[i+1 : j],
					text:    s[i:j], // preserved literally if unknown
				})
				i = j
				continue
			}
			// Braced expression: ${...}
			if next == '{' {
				if node, consumed, ok := parseBracedSnippet(s[i+2:]); ok {
					flushLit()
					nodes = append(nodes, node)
					i += 2 + consumed
					continue
				}
			}
		}
		lit.WriteByte(ch)
		i++
	}
	flushLit()
	return nodes, i
}

func parseBracedSnippet(s string) (snipNode, int, bool) {
	if len(s) == 0 {
		return snipNode{}, 0, false
	}
	// Numeric tabstop / placeholder / choice: ${1}, ${1:default}, ${1|a,b,c|}
	if s[0] >= '0' && s[0] <= '9' {
		j := 0
		num := 0
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			num = num*10 + int(s[j]-'0')
			j++
		}
		if j < len(s) && s[j] == '}' {
			return snipNode{kind: snipNodeTabstop, index: num}, j + 1, true
		}
		if j < len(s) && s[j] == ':' {
			children, consumed := parseSnippetNodes(s[j+1:], true)
			return snipNode{kind: snipNodePlaceholder, index: num, children: children}, j + 1 + consumed, true
		}
		if j < len(s) && s[j] == '|' {
			choices, consumed, ok := parseSnippetChoices(s[j+1:])
			if ok {
				return snipNode{kind: snipNodeChoice, index: num, choices: choices}, j + 1 + consumed, true
			}
		}
		return snipNode{}, 0, false
	}

	// Variable: ${VAR} or ${VAR:default}
	if isSnippetVarStart(s[0]) {
		j := 0
		for j < len(s) && isSnippetVarContinue(s[j]) {
			j++
		}
		name := s[:j]
		if j < len(s) && s[j] == '}' {
			return snipNode{kind: snipNodeVariable, varName: name}, j + 1, true
		}
		if j < len(s) && s[j] == ':' {
			children, consumed := parseSnippetNodes(s[j+1:], true)
			return snipNode{kind: snipNodeVariable, varName: name, children: children}, j + 1 + consumed, true
		}
	}
	return snipNode{}, 0, false
}

func parseSnippetChoices(s string) ([]string, int, bool) {
	var choices []string
	var cur strings.Builder
	i := 0
	for i < len(s) {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == ',' || s[i+1] == '|' || s[i+1] == '\\') {
			cur.WriteByte(s[i+1])
			i += 2
			continue
		}
		if s[i] == ',' {
			choices = append(choices, cur.String())
			cur.Reset()
			i++
			continue
		}
		if s[i] == '|' && i+1 < len(s) && s[i+1] == '}' {
			choices = append(choices, cur.String())
			return choices, i + 2, true
		}
		cur.WriteByte(s[i])
		i++
	}
	return nil, 0, false
}
