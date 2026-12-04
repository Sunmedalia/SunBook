package main

import (
	"errors"
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

const (
	tocBegin = "<!-- sunbook:toc -->"
	tocEnd   = "<!-- /sunbook:toc -->"
)

var (
	reATX         = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*)|$)`)
	reSetext      = regexp.MustCompile(`^ {0,3}(?:=+|-+)[ \t]*$`)
	reFence       = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})(.*)$")
	reList        = regexp.MustCompile(`^([ \t]*)(?:[-+*]|[0-9]+[.)])[ \t]+`)
	reTask        = regexp.MustCompile(`^[ \t]*(?:[-+*]|[0-9]+[.)])[ \t]+\[([ xX])\](?:[ \t]+(.*)|[ \t]*$)`)
	reRawHTML     = regexp.MustCompile(`(?i)^ {0,3}<(pre|script|style|textarea)(?:\s|>|$)`)
	reBlockHTML   = regexp.MustCompile(`(?i)^ {0,3}</?(?:div|table|details|summary|section|article|blockquote|ul|ol|li|p|h[1-6]|figure|aside|dl|dt|dd)(?:\s|>|/)`)
	reLinkStrip   = regexp.MustCompile(`\[([^]\n]*)\]\([^\n)]*\)`)
	reTagStrip    = regexp.MustCompile(`</?[A-Za-z][^>\n]*>`)
	reAllHashes   = regexp.MustCompile(`^#+$`)
	reWhitespace1 = regexp.MustCompile(`\s`)
)

type incompleteMarkdownError struct {
	msg string
}

func (e *incompleteMarkdownError) Error() string { return e.msg }

type docRow struct {
	Text      string
	Visible   string
	ByteStart int
	ByteEnd   int
	Line      int
	Protected bool
}

type listLevel struct {
	indent  int
	content int
}

type tocBlock struct {
	startByte int
	endByte   int
}

type fenceState struct {
	ch     byte
	length int
}

type tocMarker struct {
	index int
	kind  string
}

func expandTabsLen(s string, tabSize int) int {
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

// maskComments replaces HTML comment bytes with ASCII spaces so every remaining
// byte offset stays identical to the original line.
func maskComments(line string, inside bool) (string, bool) {
	visible := []byte(line)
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
		searchFrom := start
		if !inside {
			searchFrom = start + 4
		}
		var end int
		if searchFrom <= len(line) {
			if idx := strings.Index(line[searchFrom:], "-->"); idx >= 0 {
				end = searchFrom + idx
			} else {
				end = -1
			}
		} else {
			end = -1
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
	return string(visible), inside
}

func isClosingFence(line string, f fenceState) bool {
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

func scanDocument(doc *sunbookplugin.Document, strictTOC, strictFormat bool) (string, []docRow, *tocBlock, error) {
	if doc == nil {
		return "", nil, nil, sunbookplugin.NewError("Open a Markdown document first.")
	}
	text := doc.Text
	if len(text) > 1024*1024 {
		return "", nil, nil, sunbookplugin.NewError("Markdown Tools supports documents up to 1 MiB.")
	}
	lines := strings.Split(text, "\n")
	rows := make([]docRow, 0, len(lines))
	var markers []tocMarker
	byteOffset := 0
	frontmatter := len(lines) > 0 && strings.TrimPrefix(lines[0], "\ufeff") == "---"
	var fence *fenceState
	comment := false
	var listStack []listLevel
	htmlEnd := ""
	htmlBlock := false

	for index, line := range lines {
		row := docRow{
			Text:      line,
			Visible:   "",
			ByteStart: byteOffset,
			ByteEnd:   byteOffset + len(line),
			Line:      index + 1,
			Protected: true,
		}
		rows = append(rows, row)
		byteOffset += len(line)
		if index < len(lines)-1 {
			byteOffset++
		}
		if frontmatter {
			if index > 0 && (line == "---" || line == "...") {
				frontmatter = false
			}
			continue
		}
		if fence != nil {
			if isClosingFence(line, *fence) {
				fence = nil
			}
			continue
		}
		if strictFormat && !comment {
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
			if raw := reRawHTML.FindStringSubmatch(line); raw != nil {
				ending := "</" + strings.ToLower(raw[1]) + ">"
				if !strings.Contains(strings.ToLower(line), ending) {
					htmlEnd = ending
				}
				continue
			}
			if reBlockHTML.MatchString(line) {
				htmlBlock = true
				continue
			}
		}

		prefixLen := len(line) - len(strings.TrimLeft(line, " \t"))
		indent := expandTabsLen(line[:prefixLen], 4)
		trimmed := strings.TrimSpace(line)
		if !comment && indent <= 3 && (trimmed == tocBegin || trimmed == tocEnd) {
			markers = append(markers, tocMarker{index: index, kind: trimmed})
			continue
		}

		parents := append([]listLevel(nil), listStack...)
		if reList.MatchString(line) {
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

		visible, nextComment := maskComments(line, comment)
		comment = nextComment
		if opening := reFence.FindStringSubmatch(visible); opening != nil && (indent <= 3 || len(parents) > 0) {
			marker, info := opening[1], opening[2]
			if marker[0] != '`' || !strings.Contains(info, "`") {
				listStack = parents
				fence = &fenceState{ch: marker[0], length: len(marker)}
				continue
			}
		}
		itemLoc := reList.FindStringIndex(visible)
		if strings.TrimSpace(visible) != "" {
			listStack = parents
			if itemLoc != nil {
				listStack = append(listStack, listLevel{
					indent:  indent,
					content: expandTabsLen(visible[:itemLoc[1]], 4),
				})
			}
		}
		rows[index].Visible = visible
		rows[index].Protected = comment || visible != line
	}

	if frontmatter {
		return "", nil, nil, &incompleteMarkdownError{msg: "YAML front matter is not closed; add its closing --- first."}
	}
	if strictFormat && fence != nil {
		return "", nil, nil, &incompleteMarkdownError{msg: "Close the fenced code block before formatting Markdown."}
	}

	var block *tocBlock
	if len(markers) > 0 {
		if len(markers) == 2 && markers[0].kind == tocBegin && markers[1].kind == tocEnd {
			first, last := markers[0].index, markers[1].index
			block = &tocBlock{startByte: rows[first].ByteStart, endByte: rows[last].ByteEnd}
			for i := first; i <= last; i++ {
				rows[i].Visible = ""
			}
		} else if strictTOC {
			return "", nil, nil, sunbookplugin.NewError("Contents markers must contain exactly one matching start/end pair.")
		}
	}
	return text, rows, block, nil
}

type headingEntry struct {
	index int
	level int
	title string
}

func plainHeading(title string) string {
	title = reLinkStrip.ReplaceAllString(title, "$1")
	title = reTagStrip.ReplaceAllString(title, "")
	title = strings.ReplaceAll(title, "`", "")
	title = strings.ReplaceAll(title, "*", "")
	return strings.TrimSpace(html.UnescapeString(title))
}

func extractHeadings(rows []docRow) ([]headingEntry, error) {
	var headings []headingEntry
	for index, row := range rows {
		line := row.Visible
		var level int
		var title string
		if atx := reATX.FindStringSubmatch(line); atx != nil {
			level = len(atx[1])
			title = strings.TrimSpace(reClosingHashes.ReplaceAllString(atx[2], ""))
			if reAllHashes.MatchString(title) {
				title = ""
			}
		} else if strings.TrimSpace(line) != "" &&
			!reList.MatchString(line) &&
			len(line)-len(strings.TrimLeft(line, " ")) <= 3 &&
			index+1 < len(rows) &&
			reSetext.MatchString(rows[index+1].Visible) &&
			(index == 0 || strings.TrimSpace(rows[index-1].Visible) == "") {
			if strings.HasPrefix(strings.TrimLeft(rows[index+1].Visible, " \t"), "=") {
				level = 1
			} else {
				level = 2
			}
			title = strings.TrimSpace(line)
		} else {
			continue
		}
		title = plainHeading(title)
		if title != "" {
			if utf8.RuneCountInString(title) > 500 {
				return nil, sunbookplugin.NewError("A heading exceeds 500 characters; shorten it before updating contents.")
			}
			headings = append(headings, headingEntry{index: index, level: level, title: title})
		}
	}
	return headings, nil
}

func makeSlug(title string, used map[string]bool, suffixes map[string]int) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(title) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || r == '_' || r == '-' || unicode.IsSpace(r) {
			sb.WriteRune(r)
		}
	}
	base := reWhitespace1.ReplaceAllString(sb.String(), "-")
	if base == "" {
		base = "section"
	}
	suffix := suffixes[base]
	slug := base
	if suffix > 0 {
		slug = fmt.Sprintf("%s-%d", base, suffix)
	}
	for used[slug] {
		suffix++
		slug = fmt.Sprintf("%s-%d", base, suffix)
	}
	used[slug] = true
	suffixes[base] = suffix + 1
	return slug
}

func escapeTOCLabel(title string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`\`, `\\`,
		"[", `\[`,
		"]", `\]`,
	)
	return replacer.Replace(title)
}

func updateTOC(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	text, rows, block, err := scanDocument(ctx.Document, true, false)
	if err != nil {
		return sunbookplugin.Result{}, sunbookplugin.NewError(err.Error())
	}
	headings, err := extractHeadings(rows)
	if err != nil {
		return sunbookplugin.Result{}, err
	}
	used := make(map[string]bool)
	suffixes := make(map[string]int)
	var entries []string
	for _, h := range headings {
		slug := makeSlug(h.title, used, suffixes)
		if h.level == 1 {
			continue
		}
		label := escapeTOCLabel(h.title)
		entries = append(entries, strings.Repeat("  ", h.level-2)+fmt.Sprintf("- [%s](#%s)", label, slug))
	}
	if len(entries) == 0 && block == nil {
		return sunbookplugin.Result{
			Message: "No level 2–6 headings found. Add ## headings, then update contents.",
		}, nil
	}
	if len(entries) > 500 {
		return sunbookplugin.Result{}, sunbookplugin.NewError("A contents block supports up to 500 headings.")
	}
	contents := tocBegin + "\n"
	if len(entries) > 0 {
		contents += strings.Join(entries, "\n") + "\n"
	}
	contents += tocEnd

	var start, end int
	var replacement string
	if block != nil {
		start, end = block.startByte, block.endByte
		replacement = contents
	} else {
		titleIdx := -1
		for _, h := range headings {
			if h.level == 1 {
				titleIdx = h.index
				break
			}
		}
		if titleIdx >= 0 {
			last := titleIdx
			if !reATX.MatchString(rows[titleIdx].Visible) {
				last = titleIdx + 1
			}
			start, end = rows[last].ByteEnd, rows[last].ByteEnd
			suffix := "\n\n"
			if strings.HasPrefix(text[end:], "\n\n") {
				suffix = ""
			} else if strings.HasPrefix(text[end:], "\n") {
				suffix = "\n"
			}
			replacement = "\n\n" + contents + suffix
		} else {
			start, end = 0, 0
			if len(rows) > 0 && strings.TrimPrefix(rows[0].Text, "\ufeff") == "---" {
				for i := 1; i < len(rows); i++ {
					if rows[i].Text == "---" || rows[i].Text == "..." {
						start, end = rows[i].ByteEnd, rows[i].ByteEnd
						break
					}
				}
			}
			suffix := "\n\n"
			if strings.HasPrefix(text[end:], "\n\n") {
				suffix = ""
			} else if strings.HasPrefix(text[end:], "\n") {
				suffix = "\n"
			}
			lead := ""
			if start > 0 {
				lead = "\n\n"
			}
			replacement = lead + contents + suffix
		}
	}
	if text[start:end] == replacement {
		return sunbookplugin.Result{Message: "Table of contents is already up to date."}, nil
	}
	return sunbookplugin.Result{
		Title: "Update Markdown table of contents",
		Edits: []sunbookplugin.Edit{{Start: start, End: end, Text: replacement}},
	}, nil
}

type taskMatch struct {
	row        docRow
	state      string
	label      string
	flagOffset int // byte offset of state char within row.Text
}

func extractTasks(rows []docRow) []taskMatch {
	var tasks []taskMatch
	for _, row := range rows {
		loc := reTask.FindStringSubmatchIndex(row.Visible)
		if loc == nil {
			continue
		}
		state := row.Visible[loc[2]:loc[3]]
		label := ""
		if loc[4] >= 0 && loc[5] >= 0 {
			label = row.Visible[loc[4]:loc[5]]
		}
		tasks = append(tasks, taskMatch{
			row:        row,
			state:      state,
			label:      label,
			flagOffset: loc[2],
		})
	}
	return tasks
}

func truncateRunes(s string, max int) (string, bool) {
	runes := []rune(s)
	if len(runes) <= max {
		return s, false
	}
	return string(runes[:max]), true
}

func taskSummary(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	_, rows, _, err := scanDocument(ctx.Document, false, false)
	if err != nil {
		return sunbookplugin.Result{}, sunbookplugin.NewError(err.Error())
	}
	tasks := extractTasks(rows)
	if len(tasks) == 0 {
		return sunbookplugin.Result{
			Message: "No Markdown tasks found. Use - [ ] for pending tasks and - [x] for completed tasks.",
		}, nil
	}
	var pending []taskMatch
	for _, t := range tasks {
		if t.state == " " {
			pending = append(pending, t)
		}
	}
	done := len(tasks) - len(pending)
	body := []string{
		fmt.Sprintf("Completed: %d/%d (%d%%)", done, len(tasks), done*100/len(tasks)),
		fmt.Sprintf("Remaining: %d", len(pending)),
		"",
		"Pending tasks:",
	}
	limit := len(pending)
	if limit > 100 {
		limit = 100
	}
	for _, t := range pending[:limit] {
		label := strings.TrimSpace(t.label)
		if label == "" {
			label = "(untitled task)"
		}
		short, cut := truncateRunes(label, 240)
		if cut {
			short += "…"
		}
		body = append(body, fmt.Sprintf("Line %d: %s", t.row.Line, short))
	}
	if len(pending) > 100 {
		body = append(body, fmt.Sprintf("… %d more pending tasks", len(pending)-100))
	}
	if len(pending) == 0 {
		body = append(body, "All tasks are complete.")
	}
	return sunbookplugin.Result{
		Title: "Markdown task progress",
		Body:  strings.Join(body, "\n"),
	}, nil
}

func toggleTasks(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	_, rows, _, err := scanDocument(ctx.Document, false, false)
	if err != nil {
		return sunbookplugin.Result{}, sunbookplugin.NewError(err.Error())
	}
	if len(ctx.Document.Selections) > 256 {
		return sunbookplugin.Result{}, sunbookplugin.NewError("Toggle Selected Tasks supports up to 256 selections at a time.")
	}
	type byteRange struct{ lo, hi int }
	ranges := make([]byteRange, 0, len(ctx.Document.Selections))
	for _, sel := range ctx.Document.Selections {
		_, start, end, selErr := sunbookplugin.SelectedText(ctx.Document, sel)
		if selErr != nil {
			return sunbookplugin.Result{}, selErr
		}
		ranges = append(ranges, byteRange{lo: start, hi: end})
	}
	var edits []sunbookplugin.Edit
	for _, tm := range extractTasks(rows) {
		start := tm.row.ByteStart
		end := tm.row.ByteEnd
		matched := false
		for _, r := range ranges {
			if r.lo == r.hi {
				if start <= r.lo && r.lo <= end {
					matched = true
					break
				}
			} else if start < r.hi && end > r.lo {
				matched = true
				break
			}
		}
		if matched {
			flag := start + tm.flagOffset
			next := " "
			if tm.state == " " {
				next = "x"
			}
			edits = append(edits, sunbookplugin.Edit{Start: flag, End: flag + 1, Text: next})
		}
	}
	if len(edits) == 0 {
		return sunbookplugin.Result{
			Message: "Place the cursor on a task, or select task lines, then run Toggle Selected Tasks.",
		}, nil
	}
	return sunbookplugin.Result{
		Title: fmt.Sprintf("Toggle %d Markdown tasks", len(edits)),
		Edits: edits,
	}, nil
}

func formatPreview(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	source, rows, _, err := scanDocument(ctx.Document, false, true)
	if err != nil {
		var inc *incompleteMarkdownError
		if errors.As(err, &inc) {
			return sunbookplugin.Result{
				Title:   "Markdown preview",
				Preview: &sunbookplugin.Preview{Kind: "markdown", Text: ctx.Document.Text},
				Message: inc.Error(),
			}, nil
		}
		return sunbookplugin.Result{}, err
	}
	formatted := formatDocument(source, rows)
	var edits []sunbookplugin.Edit
	if source != formatted {
		edits = []sunbookplugin.Edit{{Start: 0, End: len(source), Text: formatted}}
	}
	return sunbookplugin.Result{
		Title:   "Markdown formatting",
		Preview: &sunbookplugin.Preview{Kind: "markdown", Text: formatted},
		Edits:   edits,
	}, nil
}

func newPlugin() *sunbookplugin.Plugin {
	return sunbookplugin.New(map[string]sunbookplugin.Handler{
		"format-preview": formatPreview,
		"update-toc":     updateTOC,
		"task-summary":   taskSummary,
		"toggle-tasks":   toggleTasks,
	})
}

func main() {
	newPlugin().Run()
}
