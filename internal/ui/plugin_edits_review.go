package ui

import (
	"fmt"
	"strings"

	"sunbook/internal/editor"
	"sunbook/internal/text"
)

// reviewablePluginEdits decomposes a single whole-file replacement edit into
// independent line-level hunks when possible so users can accept/reject changes
// selectively, while preserving multi-edit proposals directly.
func reviewablePluginEdits(source string, edits []text.Edit) []text.Edit {
	if len(edits) != 1 {
		return edits
	}
	e := edits[0]
	if e.Start != 0 || e.End != len(source) || e.Text == source {
		return edits
	}
	hunks := diffLineEdits(source, e.Text)
	if len(hunks) <= 1 {
		return edits
	}
	// Safety check: applying all decomposed hunks must reconstruct e.Text byte-for-byte.
	if pluginEditedText(source, hunks) != e.Text {
		return edits
	}
	return hunks
}

// diffLineEdits computes non-overlapping line-level text.Edits transforming oldText into newText.
// Uses standard Myers/DP LCS over lines for bounded inputs (<= 4000 lines); falls back to a
// single full edit for huge files so review opening stays instantaneous.
func diffLineEdits(oldText, newText string) []text.Edit {
	oldLines := splitLinesKeepLF(oldText)
	newLines := splitLinesKeepLF(newText)
	// Strip common prefix and suffix first to shrink the DP window.
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd, newEnd := len(oldLines), len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}
	n := oldEnd - prefix
	m := newEnd - prefix
	if n == 0 && m == 0 {
		return nil
	}
	// Bound DP table to ~4M cells to guarantee instant UI response.
	if n*m > 4_000_000 {
		return []text.Edit{{Start: 0, End: len(oldText), Text: newText}}
	}
	oldOffs := make([]int, len(oldLines)+1)
	for i, l := range oldLines {
		oldOffs[i+1] = oldOffs[i] + len(l)
	}
	if n == 0 {
		return []text.Edit{{Start: oldOffs[prefix], End: oldOffs[prefix], Text: strings.Join(newLines[prefix:newEnd], "")}}
	}
	if m == 0 {
		return []text.Edit{{Start: oldOffs[prefix], End: oldOffs[oldEnd], Text: ""}}
	}

	// Build LCS table on trimmed windows oldLines[prefix:oldEnd] vs newLines[prefix:newEnd].
	cols := m + 1
	dp := make([]int32, (n+1)*cols)
	for i := n - 1; i >= 0; i-- {
		row := i * cols
		nextRow := (i + 1) * cols
		ol := oldLines[prefix+i]
		for j := m - 1; j >= 0; j-- {
			if ol == newLines[prefix+j] {
				dp[row+j] = dp[nextRow+j+1] + 1
			} else if dp[nextRow+j] >= dp[row+j+1] {
				dp[row+j] = dp[nextRow+j]
			} else {
				dp[row+j] = dp[row+j+1]
			}
		}
	}

	// Walk LCS to extract contiguous differing hunks.
	var edits []text.Edit
	i, j := 0, 0
	for i < n || j < m {
		if i < n && j < m && oldLines[prefix+i] == newLines[prefix+j] {
			i++
			j++
			continue
		}
		oiStart, njStart := i, j
		for i < n || j < m {
			if i < n && j < m && oldLines[prefix+i] == newLines[prefix+j] {
				break
			}
			if i < n && (j == m || dp[(i+1)*cols+j] >= dp[i*cols+j+1]) {
				i++
			} else {
				j++
			}
		}
		edits = append(edits, text.Edit{
			Start: oldOffs[prefix+oiStart],
			End:   oldOffs[prefix+i],
			Text:  strings.Join(newLines[prefix+njStart:prefix+j], ""),
		})
	}
	return edits
}

func splitLinesKeepLF(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func (a *App) reviewPluginEditsCommand() {
	out := a.lastPluginResult
	if out == nil || len(out.edits) == 0 {
		a.notify("No proposed plugin edits to review")
		return
	}
	a.openPluginEditReview(out)
}

func (a *App) openPluginEditReview(out *pluginOutcome) {
	d, buffer, version := out.doc, out.buffer, out.version
	if a.requireDocumentWritable(d) {
		return
	}
	if d == nil || a.comparing() || a.view().Doc != d || d.Buffer != buffer || d.Buffer.Version != version {
		a.notify("Plugin edits are stale; run the command again")
		return
	}
	source := d.Buffer.String()
	hunks := reviewablePluginEdits(source, out.edits)
	selected := make([]bool, len(hunks))
	for i := range selected {
		selected[i] = true
	}

	var show func(cursor int)
	show = func(cursor int) {
		count := 0
		for _, on := range selected {
			if on {
				count++
			}
		}
		items := make([]item, 0, len(hunks)+3)
		items = append(items, item{
			Label:  fmt.Sprintf("Apply selected (%d/%d hunk(s))", count, len(hunks)),
			Detail: "one undo step · remains unsaved",
			Action: func() {
				if a.requireDocumentWritable(d) {
					return
				}
				if d == nil || a.comparing() || a.view().Doc != d || d.Buffer != buffer || d.Buffer.Version != version {
					a.notify("Document changed; plugin edits cancelled")
					return
				}
				var chosen []text.Edit
				for i, on := range selected {
					if on {
						chosen = append(chosen, hunks[i])
					}
				}
				if len(chosen) == 0 {
					a.notify("No hunks selected")
					return
				}
				if !a.apply(chosen) {
					a.notify("Selected plugin edits could not be applied")
					return
				}
				a.notify(fmt.Sprintf("Applied %d/%d plugin hunk(s); Ctrl+Z undoes them", len(chosen), len(hunks)))
			},
		})
		for i, e := range hunks {
			idx := i
			row, _ := d.Buffer.Position(e.Start)
			mark := "[ ]"
			if selected[idx] {
				mark = "[x]"
			}
			before := strings.ReplaceAll(source[e.Start:e.End], "\n", "↵")
			after := strings.ReplaceAll(e.Text, "\n", "↵")
			if len(before) > 36 {
				before = before[:text.Snap(before, 36)] + "…"
			}
			if len(after) > 36 {
				after = after[:text.Snap(after, 36)] + "…"
			}
			items = append(items, item{
				Label:  fmt.Sprintf("%s Hunk %d · L%d", mark, idx+1, row+1),
				Detail: fmt.Sprintf("%q → %q", before, after),
				Action: func() {
					selected[idx] = !selected[idx]
					show(idx + 1)
				},
			})
		}
		items = append(items, item{
			Label:  "Toggle all hunks",
			Detail: "select all / none",
			Action: func() {
				next := count < len(hunks)
				for i := range selected {
					selected[i] = next
				}
				show(len(hunks) + 1)
			},
		})
		items = append(items, item{Label: "Cancel"})

		a.setModal(&modal{
			Title:      fmt.Sprintf("Review %s Edits (%d/%d selected)", out.name, count, len(hunks)),
			Compact:    true,
			AutoHeight: true,
			Items:      items,
			Selected:   max(0, min(cursor, len(items)-1)),
			Body:       pluginEditPreview(d, hunks),
			Hint:       "Enter toggles hunk or applies · Esc cancels",
		})
	}
	show(0)
}

func canReviewPluginHunks(d *editor.Document, changes []text.Edit) bool {
	if d == nil || len(changes) == 0 {
		return false
	}
	if len(changes) > 1 {
		return true
	}
	return len(reviewablePluginEdits(d.Buffer.String(), changes)) > 1
}
