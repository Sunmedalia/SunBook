package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"sunbook/internal/text"
)

const MaxReplaceFileBytes = 16 << 20

// ReplaceFile describes planned replacements for one workspace file.
type ReplaceFile struct {
	Path       string      `json:"path"`
	Rel        string      `json:"rel"`
	Hash       [32]byte    `json:"hash"`
	Mode       uint32      `json:"mode"`
	BOM        bool        `json:"bom"`
	CRLF       bool        `json:"crlf"`
	Matches    int         `json:"matches"`
	NewContent string      `json:"newContent"`
	Edits      []text.Edit `json:"edits"`
	Samples    []string    `json:"samples"`
	Dirty      bool        `json:"dirty"`
}

// ComputeReplacements finds and applies replacements across normalized LF text.
func ComputeReplacements(source string, pattern *regexp.Regexp, replacement string, opts Options) (string, []text.Edit, []string, int) {
	lines := strings.Split(source, "\n")
	var out strings.Builder
	out.Grow(len(source))
	var edits []text.Edit
	var samples []string
	matches := 0
	lineStart := 0
	for row, line := range lines {
		if row > 0 {
			out.WriteByte('\n')
		}
		found := pattern.FindAllStringSubmatchIndex(line, -1)
		if len(found) == 0 {
			out.WriteString(line)
			lineStart += len(line) + 1
			continue
		}
		pos := 0
		for _, m := range found {
			start, end := m[0], m[1]
			if opts.Word && !WholeWord(line, start, end) {
				continue
			}
			rep := replacement
			if opts.Regex {
				rep = string(pattern.ExpandString(nil, replacement, line, m))
			}
			out.WriteString(line[pos:start])
			out.WriteString(rep)
			edits = append(edits, text.Edit{
				Start: lineStart + start,
				End:   lineStart + end,
				Text:  rep,
			})
			if len(samples) < 3 {
				samples = append(samples, fmt.Sprintf("  L%d: %q → %q", row+1, line[start:end], rep))
			}
			matches++
			pos = end
		}
		out.WriteString(line[pos:])
		lineStart += len(line) + 1
	}
	return out.String(), edits, samples, matches
}

// BuildReplacePlan walks root applying ignore rules and globs, computing
// replacement plans for disk files and dirty open buffers.
func BuildReplacePlan(ctx context.Context, root, query, replacement string, opts Options, dirtyOpen map[string]string) ([]ReplaceFile, error) {
	pattern, err := CompilePattern(query, opts)
	if err != nil {
		return nil, err
	}
	var files []ReplaceFile
	var walk func(dir string, inherited []ignoreRule) error
	walk = func(dir string, inherited []ignoreRule) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		rules := readIgnores(dir, inherited)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			filename := filepath.Join(dir, name)
			if isIgnored(filename, name, entry.IsDir(), rules) {
				continue
			}
			if entry.IsDir() {
				if err := walk(filename, rules); err != nil {
					return err
				}
				continue
			}
			if !entry.Type().IsRegular() {
				continue
			}
			rel, err := filepath.Rel(root, filename)
			if err != nil {
				continue
			}
			relSlash := filepath.ToSlash(rel)
			if !PathAllowed(relSlash, opts) {
				continue
			}
			if dirtyContent, isDirty := dirtyOpen[filename]; isDirty {
				updated, edits, samples, count := ComputeReplacements(dirtyContent, pattern, replacement, opts)
				if count > 0 {
					files = append(files, ReplaceFile{
						Path:       filename,
						Rel:        relSlash,
						Matches:    count,
						NewContent: updated,
						Edits:      edits,
						Samples:    samples,
						Dirty:      true,
					})
				}
				continue
			}
			info, err := entry.Info()
			if err != nil || info.Size() > MaxReplaceFileBytes {
				continue
			}
			raw, err := os.ReadFile(filename)
			if err != nil {
				continue
			}
			if bytes.IndexByte(raw[:min(len(raw), 8192)], 0) >= 0 || !utf8.Valid(raw) {
				continue
			}
			hash := sha256.Sum256(raw)
			bom := bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf})
			body := raw
			if bom {
				body = body[3:]
			}
			crlf := bytes.Contains(body, []byte("\r\n"))
			normalized := strings.ReplaceAll(string(body), "\r\n", "\n")
			updated, edits, samples, count := ComputeReplacements(normalized, pattern, replacement, opts)
			if count == 0 {
				continue
			}
			files = append(files, ReplaceFile{
				Path:       filename,
				Rel:        relSlash,
				Hash:       hash,
				Mode:       uint32(info.Mode().Perm()),
				BOM:        bom,
				CRLF:       crlf,
				Matches:    count,
				NewContent: updated,
				Edits:      edits,
				Samples:    samples,
			})
		}
		return nil
	}
	if err := walk(root, nil); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	return files, nil
}
