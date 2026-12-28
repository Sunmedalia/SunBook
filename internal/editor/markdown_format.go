package editor

import (
	"errors"
	"regexp"
	"strings"

	"sunbook/internal/text"
)

// MaxMarkdownFormatBytes bounds built-in synchronous Markdown formatting.
const MaxMarkdownFormatBytes = 4 * 1024 * 1024

const (
	mdTOCBegin = "<!-- sunbook:toc -->"
	mdTOCEnd   = "<!-- /sunbook:toc -->"
)

var (
	reMDATX           = regexp.MustCompile(`^( {0,3})(#{1,6})[ \t]+(.*)$`)
	reMDBullet        = regexp.MustCompile(`^( {0,3})[+*]([ \t]+)(\S.*)$`)
	reMDTaskUpper     = regexp.MustCompile(`^(\s*(?:[-+*]|[0-9]+[.)])[ \t]+)\[X\]([ \t]|$)`)
	reMDRule          = regexp.MustCompile(`^(?: {0,3}(?:\*[ \t]*){3,}| {0,3}(?:-[ \t]*){3,}| {0,3}(?:_[ \t]*){3,})$`)
	reMDTableDiv      = regexp.MustCompile(`^:?-{3,}:?$`)
	reMDClosingHashes = regexp.MustCompile(`[ \t]+#+[ \t]*$`)
	reMDFence         = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})(.*)$")
	reMDList          = regexp.MustCompile(`^([ \t]*)(?:[-+*]|[0-9]+[.)])[ \t]+`)
	reMDRawHTML       = regexp.MustCompile(`(?i)^ {0,3}<(pre|script|style|textarea)(?:\s|>|$)`)
	reMDBlockHTML     = regexp.MustCompile(`(?i)^ {0,3}</?(?:div|table|details|summary|section|article|blockquote|ul|ol|li|p|h[1-6]|figure|aside|dl|dt|dd)(?:\s|>|/)`)
)

type mdRow struct {
	Text      string
	Visible   string
	Protected bool
}

type mdListLevel struct {
	indent  int
	content int
}

type mdFenceState struct {
	ch     byte
	length int
}

// FormatMarkdown performs conservative pure-Go formatting on Markdown source,
// aligning GFM pipe tables, normalizing ATX headings, list bullets, task
// checkboxes, blank lines, and trailing spaces while preserving code blocks,
// YAML front matter, HTML blocks/comments, and hard line breaks verbatim.
func FormatMarkdown(source string) (string, error) {
	if source == "" {
		return "", nil
	}
	if len(source) > MaxMarkdownFormatBytes {
		return "", errors.New("Markdown formatter supports documents up to 4 MiB.")
	}
	useCRLF := strings.Contains(source, "\r\n")
	normalized := source
	if useCRLF {
		normalized = strings.ReplaceAll(source, "\r\n", "\n")
	}

	rows, err := scanMarkdownRows(normalized)
	if err != nil {
		return "", err
	}
	formatted := formatMarkdownRows(normalized, rows)
	if useCRLF && formatted != "" {
		formatted = strings.ReplaceAll(formatted, "\n", "\r\n")
	}
	return formatted, nil
}

func expandMDTabsLen(s string, tabSize int) int {
	col := 0
	for _, r := range s {
		if r == '\t' {
			col += tabSize - (col % tabSize)
		} else {
			col++
		}
	}
	return col
}

func maskMarkdownComments(line string, inside bool) (string, bool) {
	var visible []byte
	cursor := 0
	for cursor < len(line) {
		var start int
		if inside {
			start = cursor
		} else {
			idx := strings.Index(line[cursor:], "<!--")
			if idx < 0 {
				break
			}
			start = cursor + idx
		}
		if visible == nil {
			visible = []byte(line)
		}
		searchFrom := start
		if !inside {
			searchFrom = start + 4
		}
		end := -1
		if searchFrom <= len(line) {
			if idx := strings.Index(line[searchFrom:], "-->"); idx >= 0 {
				end = searchFrom + idx
			}
		}
		stop := len(line)
		if end >= 0 {
			stop = end + 3
		}
		for i := start; i < stop; i++ {
			visible[i] = ' '
		}
		inside = end < 0
		cursor = stop
	}
	if visible == nil {
		return line, inside
	}
	return string(visible), inside
}

func isClosingMarkdownFence(line string, f mdFenceState) bool {
	trimmed := strings.Trim(line, " \t")
	if len(trimmed) < f.length {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != f.ch {
			return false
		}
	}
	return true
}

func scanMarkdownRows(src string) ([]mdRow, error) {
	lines := strings.Split(src, "\n")
	rows := make([]mdRow, len(lines))
	frontmatter := len(lines) > 0 && strings.TrimPrefix(lines[0], "\ufeff") == "---"
	var fence *mdFenceState
	comment := false
	var listStack []mdListLevel
	htmlEnd := ""
	htmlBlock := false

	for index, line := range lines {
		rows[index] = mdRow{
			Text:      line,
			Protected: true,
		}
		if frontmatter {
			if index > 0 && (line == "---" || line == "...") {
				frontmatter = false
			}
			continue
		}
		if fence != nil {
			if isClosingMarkdownFence(line, *fence) {
				fence = nil
			}
			continue
		}
		if !comment {
			if htmlEnd != "" {
				if strings.Contains(strings.ToLower(line), htmlEnd) {
					htmlEnd = ""
				}
				continue
			}
			if htmlBlock {
				if strings.TrimSpace(line) == "" {
					htmlBlock = false
				}
				continue
			}
			if raw := reMDRawHTML.FindStringSubmatch(line); raw != nil {
				ending := "</" + strings.ToLower(raw[1]) + ">"
				if !strings.Contains(strings.ToLower(line), ending) {
					htmlEnd = ending
				}
				continue
			}
			if reMDBlockHTML.MatchString(line) {
				htmlBlock = true
				continue
			}
		}

		prefixLen := len(line) - len(strings.TrimLeft(line, " \t"))
		indent := expandMDTabsLen(line[:prefixLen], 4)
		trimmed := strings.TrimSpace(line)
		if !comment && indent <= 3 && (trimmed == mdTOCBegin || trimmed == mdTOCEnd) {
			continue
		}

		parents := append([]mdListLevel(nil), listStack...)
		if reMDList.MatchString(line) {
			for len(parents) > 0 && indent <= parents[len(parents)-1].indent {
				parents = parents[:len(parents)-1]
			}
		} else {
			for len(parents) > 0 && indent < parents[len(parents)-1].content {
				parents = parents[:len(parents)-1]
			}
		}
		if !comment && indent >= 4 && (len(parents) == 0 || indent >= parents[len(parents)-1].content+4) {
			continue
		}

		visible, nextComment := maskMarkdownComments(line, comment)
		comment = nextComment
		if opening := reMDFence.FindStringSubmatch(visible); opening != nil && (indent <= 3 || len(parents) > 0) {
			marker, info := opening[1], opening[2]
			if marker[0] != '`' || !strings.Contains(info, "`") {
				listStack = parents
				fence = &mdFenceState{ch: marker[0], length: len(marker)}
				continue
			}
		}
		itemLoc := reMDList.FindStringIndex(visible)
		if strings.TrimSpace(visible) != "" {
			listStack = parents
			if itemLoc != nil {
				listStack = append(listStack, mdListLevel{
					indent:  indent,
					content: expandMDTabsLen(visible[:itemLoc[1]], 4),
				})
			}
		}
		rows[index].Visible = visible
		rows[index].Protected = comment || visible != line
	}

	if frontmatter {
		return nil, errors.New("YAML front matter is not closed; add its closing --- first.")
	}
	if fence != nil {
		return nil, errors.New("Close the fenced code block before formatting Markdown.")
	}
	return rows, nil
}

func splitMarkdownTableCells(line string) []string {
	leadingSpaces := len(line) - len(strings.TrimLeft(line, " "))
	if leadingSpaces > 3 || !strings.Contains(line, "|") {
		return nil
	}
	trimmed := strings.TrimSpace(line)
	var parts []string
	var cur strings.Builder
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == '|' && (i == 0 || trimmed[i-1] != '\\') {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(trimmed[i])
	}
	parts = append(parts, cur.String())
	if len(parts) > 0 && parts[0] == "" {
		parts = parts[1:]
	}
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func formatMarkdownTables(rows []mdRow) map[int]string {
	var replacements map[int]string
	index := 0
	for index+1 < len(rows) {
		heading, delimiter := rows[index], rows[index+1]
		if heading.Protected || delimiter.Protected {
			index++
			continue
		}
		cells := splitMarkdownTableCells(heading.Text)
		dividers := splitMarkdownTableCells(delimiter.Text)
		if len(cells) == 0 || len(dividers) == 0 || len(cells) != len(dividers) || len(cells) > 32 {
			index++
			continue
		}
		validDiv := true
		for _, div := range dividers {
			if !reMDTableDiv.MatchString(div) {
				validDiv = false
				break
			}
		}
		if !validDiv {
			index++
			continue
		}
		table := [][]string{cells}
		prefixLen := len(heading.Text) - len(strings.TrimLeft(heading.Text, " "))
		prefix := heading.Text[:prefixLen]
		end := index + 2
		for end < len(rows) && !rows[end].Protected {
			data := splitMarkdownTableCells(rows[end].Text)
			if len(data) == 0 || len(data) != len(cells) {
				break
			}
			table = append(table, data)
			end++
		}
		widths := make([]int, len(cells))
		maxW := 0
		for col := range cells {
			w := max(3, len(dividers[col]))
			for _, row := range table {
				if cw := text.Width(row[col], 4); cw > w {
					w = cw
				}
			}
			widths[col] = w
			if w > maxW {
				maxW = w
			}
		}
		if maxW > 120 || len(table) > 1000 {
			index = end
			continue
		}
		if replacements == nil {
			replacements = make(map[int]string)
		}
		for offset, data := range table {
			target := index
			if offset > 0 {
				target = index + offset + 1
			}
			padded := make([]string, len(data))
			for i, cell := range data {
				pad := max(0, widths[i]-text.Width(cell, 4))
				padded[i] = cell + strings.Repeat(" ", pad)
			}
			replacements[target] = prefix + "| " + strings.Join(padded, " | ") + " |"
		}
		seps := make([]string, len(dividers))
		for i, cell := range dividers {
			left := strings.HasPrefix(cell, ":")
			right := strings.HasSuffix(cell, ":")
			dashes := widths[i]
			if left {
				dashes--
			}
			if right {
				dashes--
			}
			if dashes < 1 {
				dashes = 1
			}
			var sb strings.Builder
			if left {
				sb.WriteByte(':')
			}
			sb.WriteString(strings.Repeat("-", dashes))
			if right {
				sb.WriteByte(':')
			}
			seps[i] = sb.String()
		}
		replacements[index+1] = prefix + "| " + strings.Join(seps, " | ") + " |"
		index = end
	}
	return replacements
}

func formatMarkdownRows(source string, rows []mdRow) string {
	if source == "" {
		return ""
	}
	out := make([]string, 0, len(rows))
	tables := formatMarkdownTables(rows)
	previousHeading := false
	for index, row := range rows {
		line := row.Text
		if index == len(rows)-1 && line == "" {
			continue
		}
		if row.Protected {
			out = append(out, line)
			previousHeading = false
			continue
		}
		if repl, ok := tables[index]; ok {
			out = append(out, repl)
			previousHeading = false
			continue
		}
		heading := reMDATX.FindStringSubmatch(line)
		if strings.TrimSpace(line) == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			previousHeading = false
			continue
		}
		if heading != nil {
			title := strings.TrimSpace(reMDClosingHashes.ReplaceAllString(heading[3], ""))
			if title == "" {
				line = heading[1] + heading[2]
			} else {
				line = heading[1] + heading[2] + " " + title
			}
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
		} else {
			if previousHeading && len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			if !reMDRule.MatchString(line) {
				line = reMDBullet.ReplaceAllString(line, "${1}-${2}${3}")
			}
			line = reMDTaskUpper.ReplaceAllString(line, "${1}[x]${2}")
			trimmed := strings.TrimRight(line, " \t")
			if strings.HasSuffix(line, "  ") {
				line = trimmed + "  "
			} else {
				line = trimmed
			}
		}
		out = append(out, line)
		previousHeading = heading != nil
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}
