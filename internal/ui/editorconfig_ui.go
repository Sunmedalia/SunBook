package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

const maxEditorConfigBytes = 64 * 1024

type editorConfigCacheEntry struct {
	exists bool
	data   []byte
}

func (a *App) invalidateEditorConfigCache() {
	if a.editorConfigCache != nil {
		clear(a.editorConfigCache)
	}
}

func (a *App) readEditorConfigCached(ecPath string) ([]byte, bool) {
	clean := filepath.Clean(ecPath)
	if a.editorConfigCache == nil {
		a.editorConfigCache = make(map[string]editorConfigCacheEntry)
	}
	if ent, ok := a.editorConfigCache[clean]; ok {
		return ent.data, ent.exists
	}
	var data []byte
	var exists bool
	ws := a.workspace()
	if ws != nil && ws.Target().IsRemote {
		ctx, cancel := context.WithTimeout(a.ctx, 1500*time.Millisecond)
		prev, err := ws.ReadPreview(ctx, clean, maxEditorConfigBytes)
		cancel()
		if err == nil && len(prev.Data) > 0 {
			data = prev.Data
			exists = true
		}
	} else {
		raw, err := os.ReadFile(clean)
		if err == nil {
			if len(raw) > maxEditorConfigBytes {
				raw = raw[:maxEditorConfigBytes]
			}
			data = raw
			exists = true
		}
	}
	a.editorConfigCache[clean] = editorConfigCacheEntry{exists: exists, data: data}
	return data, exists
}

// resolveEditorConfigForDoc resolves effective formatting settings for d from
// .editorconfig (falling back to global config.Config defaults) and applies
// end_of_line / charset to clean or newly created documents. Returns true if
// any effective setting, line ending, or BOM changed.
func (a *App) resolveEditorConfigForDoc(d *editor.Document) bool {
	if d == nil {
		return false
	}
	oldSettings, oldCRLF, oldBOM := d.Settings, d.CRLF, d.BOM
	defaultTab := a.cfg.TabSize
	if defaultTab <= 0 {
		defaultTab = 4
	}
	settings := editor.DocSettings{
		TabSize:      defaultTab,
		IndentSize:   defaultTab,
		InsertSpaces: a.cfg.InsertSpaces,
	}
	if d.Path != "" {
		stopDir := ""
		if a.isRemote() && a.root != "" {
			// On Remote-SSH, cap traversal at the workspace root to avoid needless SSH RTTs.
			stopDir = a.root
		}
		props := config.ResolveEditorConfig(d.Path, stopDir, a.readEditorConfigCached)
		if props.Matched {
			settings.FromEditorConfig = true
			if props.IndentStyle == "space" {
				settings.InsertSpaces = true
			} else if props.IndentStyle == "tab" {
				settings.InsertSpaces = false
			}
			if props.TabWidth > 0 {
				settings.TabSize = props.TabWidth
			}
			if props.IndentSize > 0 {
				settings.IndentSize = props.IndentSize
				if props.TabWidth == 0 {
					settings.TabSize = props.IndentSize
				}
			} else if props.IndentSizeIsTab {
				settings.IndentSize = settings.TabSize
			}
			if props.TrimTrailingWhitespace != nil {
				settings.TrimTrailingWhitespace = *props.TrimTrailingWhitespace
			}
			if props.InsertFinalNewline != nil {
				settings.InsertFinalNewline = *props.InsertFinalNewline
			}
			if props.MaxLineLength > 0 {
				settings.MaxLineLength = props.MaxLineLength
			}
			if !d.Exists || !d.Dirty() {
				if props.EndOfLine == "crlf" {
					d.CRLF = true
				} else if props.EndOfLine == "lf" {
					d.CRLF = false
				}
				if props.Charset == "utf-8-bom" {
					d.BOM = true
				} else if props.Charset == "utf-8" {
					d.BOM = false
				}
			}
		}
	}
	d.Settings = settings
	return d.Settings != oldSettings || d.CRLF != oldCRLF || d.BOM != oldBOM
}

// planEditorConfigSave computes the normalized text to write to disk and the
// corresponding buffer edits for trim_trailing_whitespace / insert_final_newline
// without mutating d.Buffer. Call commitEditorConfigSaveEdits only after the
// disk write succeeds so failed or conflicting saves leave buffer/undo intact.
func planEditorConfigSave(d *editor.Document, settings editor.DocSettings) (string, []text.Edit) {
	if d == nil || d.Buffer == nil {
		return "", nil
	}
	b := d.Buffer
	if !settings.TrimTrailingWhitespace && !settings.InsertFinalNewline {
		return b.String(), nil
	}
	var edits []text.Edit

	if settings.TrimTrailingWhitespace {
		n := b.LineCount()
		for row := 0; row < n; row++ {
			line := b.Line(row)
			trimmed := strings.TrimRight(line, " \t")
			if len(trimmed) < len(line) {
				start := b.LineStart(row) + len(trimmed)
				end := b.LineStart(row) + len(line)
				edits = append(edits, text.Edit{Start: start, End: end, Text: ""})
			}
		}
	}

	if settings.InsertFinalNewline && b.Len() > 0 {
		lastByte := b.ByteAt(b.Len() - 1)
		if lastByte != '\n' {
			// If the last edit already ends at EOF (trimmed trailing whitespace on last line),
			// coalesce the appended newline into it so edits stay strictly non-overlapping.
			if n := len(edits); n > 0 && edits[n-1].End == b.Len() {
				edits[n-1].Text = "\n"
			} else {
				edits = append(edits, text.Edit{Start: b.Len(), End: b.Len(), Text: "\n"})
			}
		}
	}

	raw := b.String()
	if len(edits) == 0 {
		return raw, nil
	}
	var sb strings.Builder
	sb.Grow(len(raw) + 1)
	pos := 0
	for _, e := range edits {
		sb.WriteString(raw[pos:e.Start])
		sb.WriteString(e.Text)
		pos = e.End
	}
	sb.WriteString(raw[pos:])
	return sb.String(), edits
}

// commitEditorConfigSaveEdits applies previously planned save normalization
// edits to d.Buffer after a successful disk write so in-memory content matches
// disk and undo reverts the normalization cleanly.
func (a *App) commitEditorConfigSaveEdits(d *editor.Document, edits []text.Edit) {
	if d == nil || d.Buffer == nil || len(edits) == 0 {
		return
	}
	b := d.Buffer
	var activeView *editor.View
	if v := a.view(); v != nil && v.Doc == d {
		activeView = v
	}
	var before, after []text.Selection
	if activeView != nil {
		before = append([]text.Selection(nil), activeView.Selections...)
		after = append([]text.Selection(nil), before...)
		for i, s := range after {
			after[i] = text.Selection{Anchor: mapOffset(s.Anchor, edits), Head: mapOffset(s.Head, edits)}
		}
	}
	if b.Apply(edits, before, after) {
		b.BreakUndoGroup()
		if activeView != nil {
			activeView.Selections = after
		}
		a.syncDocumentChange(d, false)
	}
}
