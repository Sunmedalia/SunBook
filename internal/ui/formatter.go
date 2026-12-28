package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/syntax"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

type resolvedExternalFormatter struct {
	id             string
	req            workspace.FormatRequest
	conditionFiles []string
}

func isMarkdownDocument(path, langID string) bool {
	if strings.EqualFold(strings.TrimSpace(langID), "markdown") {
		return true
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown":
		return true
	}
	return false
}

func (a *App) formatMarkdownNative(d *editor.Document) {
	if d == nil || d.Buffer == nil || a.view() == nil || a.view().Doc != d || a.requireDocumentWritable(d) {
		return
	}
	a.cancelFormatting()
	orig := d.Buffer.String()
	formatted, err := editor.FormatMarkdown(orig)
	if err != nil {
		a.notify(err.Error())
		return
	}
	if formatted == orig {
		a.notify("Markdown is already formatted")
		return
	}
	if edit, changed := minimalWholeDocEdit(orig, formatted); changed {
		a.apply([]text.Edit{edit})
	}
}

func (a *App) formatDocument(d *editor.Document) {
	if a.requireEditorWritable() {
		return
	}
	if d == nil || d.Buffer == nil {
		return
	}

	langID := ""
	if rl, ok := a.resolveLanguage(d.Path); ok {
		langID = rl.LanguageID
	}
	if langID == "" {
		langID = syntax.LanguageID(d.Path)
	}
	isMarkdown := isMarkdownDocument(d.Path, langID)

	rule, hasRule := config.ResolveFormatRule(a.cfg, d.Path, langID)
	lspFallback := rule.EffectiveLSPFallback()

	// Built-in pure-Go Markdown formatting executes in-process with no
	// external subprocesses and works immediately unless overridden or disabled.
	if isMarkdown && !hasRule && !a.hasFormattingLSP(d) {
		a.formatMarkdownNative(d)
		return
	}
	if hasRule && len(rule.Formatters) == 0 && lspFallback == "never" {
		a.notify("Formatting disabled for this language")
		return
	}

	// Explicit workspace trust gate: never execute external formatters in an
	// untrusted folder, even if readOnly was bypassed by a caller.
	if a.readOnly || !a.isFolderTrusted(a.root) {
		a.notify("Workspace is not trusted; trust folder before running formatters")
		return
	}

	if hasRule && lspFallback == "prefer" && a.hasFormattingLSP(d) {
		a.formatViaLSP(d)
		return
	}

	if !hasRule || len(rule.Formatters) == 0 {
		if a.hasFormattingLSP(d) {
			a.formatViaLSP(d)
			return
		}
		if isMarkdown {
			a.formatMarkdownNative(d)
			return
		}
		a.formatViaLSP(d)
		return
	}

	ws := a.workspace()
	vars := config.FormatterTemplateVars{
		File:          d.Path,
		FileDir:       a.pathDir(d.Path),
		FileBase:      a.pathBase(d.Path),
		WorkspaceRoot: a.root,
		TabSize:       a.docTabSize(d),
		IndentSize:    a.docIndentSize(d),
		InsertSpaces:  a.docInsertSpaces(d),
	}

	execOpts := a.currentToolExecOptions()
	var candidates []resolvedExternalFormatter
	var unknown []string
	for _, id := range rule.Formatters {
		fc, ok := a.cfg.Formatters[id]
		if !ok || strings.TrimSpace(fc.Command) == "" {
			unknown = append(unknown, id)
			continue
		}
		if !fc.UsesStdin() {
			a.notify(fmt.Sprintf("Formatter %s: only stdin formatters are supported", id))
			return
		}
		args := config.ExpandFormatterArgs(fc.Args, vars)
		timeoutSec, err := config.ValidateFormatterSpec(fc.Command, args, fc.Env, fc.TimeoutSec)
		if err != nil {
			a.notify(fmt.Sprintf("Formatter %s: %v", id, err))
			return
		}
		candidates = append(candidates, resolvedExternalFormatter{
			id: id,
			req: workspace.FormatRequest{
				Root:       a.root,
				Filename:   d.Path,
				Command:    fc.Command,
				Args:       args,
				Env:        fc.Env,
				TimeoutSec: timeoutSec,
				ExitCodes:  fc.ExitCodes,
				Options:    execOpts,
			},
			conditionFiles: fc.ConditionFiles,
		})
	}

	if len(candidates) == 0 {
		if lspFallback != "never" && a.hasFormattingLSP(d) {
			a.formatViaLSP(d)
			return
		}
		if len(unknown) > 0 {
			a.notify("Unknown formatter(s): " + strings.Join(unknown, ", "))
		} else if isMarkdown && lspFallback != "never" {
			a.formatMarkdownNative(d)
		} else {
			a.notify("No formatter configured for this file")
		}
		return
	}

	orig := d.Buffer.String()
	version := d.Buffer.Version
	root := a.root
	filePath := d.Path
	mode := rule.EffectiveMode()
	wsGen := a.workspaceGen
	a.cancelFormatting()
	seq := a.formatSeq
	fmtCtx, fmtCancel := context.WithCancel(a.ctx)
	a.formatCancel = fmtCancel
	a.notify("Formatting…")

	go func() {
		out, ranAny, missing, err := runExternalFormatterPipeline(fmtCtx, ws, root, filePath, orig, mode, candidates)
		wasCanceled := fmtCtx.Err() != nil
		fmtCancel()
		a.post(func() {
			if seq != a.formatSeq || wasCanceled {
				return
			}
			a.formatCancel = nil
			if a.workspaceGen != wsGen || a.readOnly || !a.isFolderTrusted(a.root) {
				return
			}
			if err != nil {
				a.notify(err.Error())
				return
			}
			if a.view() == nil || a.view().Doc != d || d.Buffer.Version != version {
				a.notify("Document changed; formatting ignored")
				return
			}
			if !ranAny {
				if lspFallback != "never" && a.hasFormattingLSP(d) {
					a.formatViaLSP(d)
					return
				}
				if isMarkdown && lspFallback != "never" {
					a.formatMarkdownNative(d)
					return
				}
				if len(missing) > 0 {
					a.notify("Formatter unavailable: " + strings.Join(missing, ", ") + " not found on PATH")
				} else {
					a.notify("No matching formatter available for this workspace")
				}
				return
			}
			if out != orig {
				if a.requireDocumentWritable(d) {
					return
				}
				if edit, changed := minimalWholeDocEdit(orig, out); changed {
					a.apply([]text.Edit{edit})
				}
			}
		})
	}()
}

func runExternalFormatterPipeline(
	ctx context.Context,
	ws workspace.Backend,
	root, filePath, content, mode string,
	candidates []resolvedExternalFormatter,
) (output string, ranAny bool, missing []string, err error) {
	current := content
	for _, cand := range candidates {
		if len(cand.conditionFiles) > 0 {
			matched := formatterConditionMatched(ctx, ws, root, filePath, cand.conditionFiles)
			if !matched {
				continue
			}
		}
		req := cand.req
		req.Content = current
		res, runErr := ws.FormatExternal(ctx, req)
		if runErr != nil {
			return "", ranAny, missing, runErr
		}
		if res.NotFound {
			missing = append(missing, cand.req.Command)
			continue
		}
		ranAny = true
		current = res.Output
		if mode != "chain" {
			break
		}
	}
	return current, ranAny, missing, nil
}

func formatterConditionMatched(ctx context.Context, ws workspace.Backend, root, filePath string, markers []string) bool {
	if len(markers) == 0 {
		return true
	}
	statCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	cleanRoot := filepath.Clean(root)
	dir := cleanRoot
	if filePath != "" {
		candidate := filepath.Clean(filepath.Dir(filePath))
		if isSubPathOrEqual(cleanRoot, candidate) {
			dir = candidate
		}
	}
	for depth := 0; depth < 32; depth++ {
		for _, marker := range markers {
			target := filepath.Join(dir, marker)
			if _, err := ws.Stat(statCtx, target); err == nil {
				return true
			}
		}
		if dir == cleanRoot || !isSubPathOrEqual(cleanRoot, dir) {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return false
}

func isSubPathOrEqual(base, target string) bool {
	if base == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	sep := string(filepath.Separator)
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+sep))
}

func isUTF8Boundary(s string, idx int) bool {
	return idx == 0 || idx == len(s) || utf8.RuneStart(s[idx])
}

// minimalWholeDocEdit trims identical UTF-8-aligned prefix and suffix bytes so
// whole-document external formatting disturbs minimal selections and marks while
// still applying as a single atomic Undo step.
func minimalWholeDocEdit(oldText, newText string) (text.Edit, bool) {
	if oldText == newText {
		return text.Edit{}, false
	}
	minLen := min(len(oldText), len(newText))
	prefix := 0
	for prefix < minLen && oldText[prefix] == newText[prefix] {
		prefix++
	}
	for prefix > 0 && (!isUTF8Boundary(oldText, prefix) || !isUTF8Boundary(newText, prefix)) {
		prefix--
	}

	oldEnd := len(oldText)
	newEnd := len(newText)
	for oldEnd > prefix && newEnd > prefix && oldText[oldEnd-1] == newText[newEnd-1] {
		oldEnd--
		newEnd--
	}
	for oldEnd < len(oldText) && newEnd < len(newText) && (!isUTF8Boundary(oldText, oldEnd) || !isUTF8Boundary(newText, newEnd)) {
		oldEnd++
		newEnd++
	}
	return text.Edit{
		Start: prefix,
		End:   oldEnd,
		Text:  newText[prefix:newEnd],
	}, true
}

func (a *App) hasFormattingLSP(d *editor.Document) bool {
	if d == nil {
		return false
	}
	return a.primaryLSPBinding(d, "documentFormattingProvider") != nil
}

func (a *App) formatViaLSP(d *editor.Document) {
	a.requestPrimary("textDocument/formatting", "documentFormattingProvider", map[string]any{
		"options": map[string]any{
			"tabSize":      a.docIndentSize(d),
			"insertSpaces": a.docInsertSpaces(d),
		},
	}, func(d *editor.Document, raw json.RawMessage) {
		var edits []lsp.TextEdit
		if e := json.Unmarshal(raw, &edits); e != nil {
			a.showError(e)
			return
		}
		changes, e := lsp.Edits(d.Buffer, edits)
		if e != nil {
			a.showError(e)
			return
		}
		sort.Slice(changes, func(i, j int) bool { return changes[i].Start < changes[j].Start })
		if len(changes) > 0 {
			if a.requireDocumentWritable(d) {
				return
			}
			if !a.apply(changes) {
				a.notify("Formatting returned overlapping edits")
			}
		}
	})
}
