package main

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	reFmtHeading    = regexp.MustCompile(`^( {0,3})(#{1,6})[ \t]+(.*)$`)
	reFmtBullet     = regexp.MustCompile(`^( {0,3})[+*]([ \t]+)(\S.*)$`)
	reFmtTaskUpper  = regexp.MustCompile(`^(\s*(?:[-+*]|[0-9]+[.)])[ \t]+)\[X\]([ \t]|$)`)
	reFmtRule       = regexp.MustCompile(`^(?: {0,3}(?:\*[ \t]*){3,}| {0,3}(?:-[ \t]*){3,}| {0,3}(?:_[ \t]*){3,})$`)
	reFmtTableDiv   = regexp.MustCompile(`^:?-{3,}:?$`)
	reClosingHashes = regexp.MustCompile(`[ \t]+#+[ \t]*$`)
)

func splitTableCells(line string) []string {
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

func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r == '\u200d' || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
			continue
		}
		if isEastAsianWide(r) {
			w += 2
		} else {
			w++
		}
	}
	return w
}

func isEastAsianWide(r rune) bool {
	return (r >= 0x1100 && r <= 0x115F) ||
		r == 0x2329 || r == 0x232A ||
		(r >= 0x2E80 && r <= 0x303E) ||
		(r >= 0x3040 && r <= 0xA4CF) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE10 && r <= 0xFE19) ||
		(r >= 0xFE30 && r <= 0xFE6F) ||
		(r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) ||
		(r >= 0x1F300 && r <= 0x1FAFF) ||
		(r >= 0x20000 && r <= 0x3FFFD)
}

func formatTables(rows []docRow) map[int]string {
	replacements := make(map[int]string)
	index := 0
	for index+1 < len(rows) {
		heading, delimiter := rows[index], rows[index+1]
		cells := splitTableCells(heading.Text)
		dividers := splitTableCells(delimiter.Text)
		if heading.Protected || delimiter.Protected || len(cells) == 0 || len(dividers) == 0 || len(cells) != len(dividers) || len(cells) > 32 {
			index++
			continue
		}
		validDiv := true
		for _, div := range dividers {
			if !reFmtTableDiv.MatchString(div) {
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
			data := splitTableCells(rows[end].Text)
			if len(data) == 0 || len(data) != len(cells) {
				break
			}
			table = append(table, data)
			end++
		}
		widths := make([]int, len(cells))
		maxW := 0
		for col := range cells {
			w := 3
			if len(dividers[col]) > w {
				w = len(dividers[col])
			}
			for _, row := range table {
				if cw := displayWidth(row[col]); cw > w {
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
		for offset, data := range table {
			target := index
			if offset > 0 {
				target = index + offset + 1
			}
			padded := make([]string, len(data))
			for i, cell := range data {
				pad := widths[i] - displayWidth(cell)
				if pad < 0 {
					pad = 0
				}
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

func formatDocument(source string, rows []docRow) string {
	if source == "" {
		return ""
	}
	var out []string
	tables := formatTables(rows)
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
		heading := reFmtHeading.FindStringSubmatch(line)
		if strings.TrimSpace(line) == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			previousHeading = false
			continue
		}
		if heading != nil {
			title := strings.TrimSpace(reClosingHashes.ReplaceAllString(heading[3], ""))
			line = heading[1] + heading[2] + " " + title
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
		} else {
			if previousHeading && len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			if !reFmtRule.MatchString(line) {
				line = reFmtBullet.ReplaceAllString(line, "${1}-${2}${3}")
			}
			line = reFmtTaskUpper.ReplaceAllString(line, "${1}[x]${2}")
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
