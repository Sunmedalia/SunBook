// Package search implements workspace text search (preferring ripgrep with a
// pure-Go fallback) and workspace file indexing. It is shared by both local
// workspaces and the remote SunBook server.
package search

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"sunbook/internal/toolpath"
)

const Limit = 2000

// Options configures workspace search and replace matching.
type Options struct {
	Regex   bool   `json:"regex"`
	Case    bool   `json:"case"`
	Word    bool   `json:"word"`
	Include string `json:"include,omitempty"`
	Exclude string `json:"exclude,omitempty"`
}

// Hit represents one workspace search match.
type Hit struct {
	Path   string `json:"path"`
	Text   string `json:"text"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	End    int    `json:"end"`
}

// Run executes a workspace search rooted at root using ripgrep when available
// and falling back to the built-in pure-Go search engine otherwise.
// When onBatch is non-nil, intermediate snapshots may be delivered before Run
// returns the final results.
func Run(ctx context.Context, root, query string, options Options, onBatch func([]Hit)) ([]Hit, bool, error) {
	if query == "" {
		return nil, false, nil
	}
	// When an active recursive OS directory watcher backs root (e.g. Windows
	// ReadDirectoryChangesW), serve RE2-compatible queries directly from the
	// in-memory workspace cache to avoid per-search rg.exe process spawn and
	// NTFS stat/open overhead. Huge repos (> maxCachedTreeEntries) fall through
	// transparently to external ripgrep.
	if cache := CacheFromContext(ctx); cache != nil && cache.Enabled() && cache.HasActiveWatcher(root) {
		if pattern, err := CompilePattern(query, options); err == nil {
			files, werr := cache.GetOrBuildTree(ctx, root, false, walkSearchFilesBounded)
			if werr == nil {
				prefilter := newPrefilter(query, options, pattern)
				return searchFileListWithCache(ctx, root, files, pattern, prefilter, options, cache, onBatch)
			}
			if !errors.Is(werr, errTreeTooLarge) {
				return nil, false, werr
			}
		}
	}
	resolver := toolpath.FromContext(ctx)
	rgRes, err := resolver.Resolve(toolpath.ResolveRequest{
		ToolID:            "rg",
		Primary:           toolpath.Candidate{Command: "rg"},
		AllowProjectLocal: false,
		DisallowBatch:     true,
	})
	if err != nil {
		return Builtin(ctx, root, query, options, onBatch)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	args := []string{"--no-config", "--json"}
	if options.Case {
		args = append(args, "--case-sensitive")
	} else {
		args = append(args, "--smart-case")
	}
	if !options.Regex {
		args = append(args, "--fixed-strings")
	}
	if options.Word {
		args = append(args, "--word-regexp")
	}
	for _, g := range strings.Split(options.Include, ",") {
		if g = strings.TrimSpace(g); g != "" {
			args = append(args, "--glob", g)
		}
	}
	for _, g := range strings.Split(options.Exclude, ",") {
		if g = strings.TrimSpace(g); g != "" {
			args = append(args, "--glob", "!"+g)
		}
	}
	args = append(args, "--", query, ".")
	cmd := exec.CommandContext(ctx, rgRes.Path, args...)
	cmd.Dir = root
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Env = toolpath.ApplyEnv(os.Environ(), rgRes.EnvPATH, resolver.ClientEnv(), nil)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err = cmd.Start(); err != nil {
		return nil, false, &ExecError{Msg: "ripgrep unavailable: " + err.Error()}
	}
	scanner := bufio.NewScanner(pipe)
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	var results []Hit
	truncated := false
	lastPublish := time.Now()
	for scanner.Scan() {
		var row struct {
			Type string `json:"type"`
			Data struct {
				Path struct {
					Text string `json:"text"`
				} `json:"path"`
				Lines struct {
					Text string `json:"text"`
				} `json:"lines"`
				Line       int `json:"line_number"`
				Submatches []struct {
					Start int `json:"start"`
					End   int `json:"end"`
				} `json:"submatches"`
			} `json:"data"`
		}
		if json.Unmarshal(scanner.Bytes(), &row) != nil || row.Type != "match" || row.Data.Path.Text == "" {
			continue
		}
		for _, match := range row.Data.Submatches {
			results = append(results, Hit{
				Path:   filepath.Join(root, row.Data.Path.Text),
				Text:   row.Data.Lines.Text,
				Line:   row.Data.Line - 1,
				Column: match.Start,
				End:    match.End,
			})
			if len(results) >= Limit {
				break
			}
		}
		if onBatch != nil && (len(results)%64 == 0 || time.Since(lastPublish) > 100*time.Millisecond) {
			onBatch(append([]Hit(nil), results...))
			lastPublish = time.Now()
		}
		if len(results) >= Limit {
			truncated = true
			cancel()
			_ = pipe.Close()
			break
		}
	}
	scanErr := scanner.Err()
	if scanErr != nil {
		cancel()
		_ = pipe.Close()
	}
	err = cmd.Wait()
	if scanErr != nil {
		return results, truncated, scanErr
	}
	if err != nil && ctx.Err() == nil {
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = err.Error()
			}
			return results, truncated, &ExecError{Msg: msg}
		}
	}
	return results, truncated, nil
}

// ExecError preserves human-readable search backend diagnostics.
type ExecError struct{ Msg string }

func (e *ExecError) Error() string { return e.Msg }

// ListFiles enumerates searchable workspace files under root using ripgrep
// when available, falling back to a bounded WalkDir. When ctx carries a
// WorkspaceCache with an active recursive watcher, warm results are returned
// directly from RAM.
func ListFiles(ctx context.Context, root string) ([]string, error) {
	if cache := CacheFromContext(ctx); cache != nil && cache.Enabled() {
		return cache.GetOrBuildTree(ctx, root, true, listFilesUncached)
	}
	return listFilesUncached(ctx, root)
}

func listFilesUncached(ctx context.Context, root string) ([]string, error) {
	resolver := toolpath.FromContext(ctx)
	var out []byte
	var err error
	if rgRes, lookErr := resolver.Resolve(toolpath.ResolveRequest{
		ToolID:            "rg",
		Primary:           toolpath.Candidate{Command: "rg"},
		AllowProjectLocal: false,
		DisallowBatch:     true,
	}); lookErr == nil {
		cmd := exec.CommandContext(ctx, rgRes.Path, "--no-config", "--files", "--null", "--hidden", "-g", "!.git", root)
		cmd.Env = toolpath.ApplyEnv(os.Environ(), rgRes.EnvPATH, resolver.ClientEnv(), nil)
		out, err = cmd.Output()
	} else {
		err = lookErr
	}
	// Exit 1 means no visible files, not failure; falling back would leak ignored files.
	exit, noFiles := err.(*exec.ExitError)
	if err == nil || (noFiles && exit.ExitCode() == 1) {
		var paths []string
		for _, p := range strings.Split(string(out), "\x00") {
			if p != "" {
				paths = append(paths, p)
			}
		}
		return paths, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var paths []string
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() || d.Type()&os.ModeSymlink != 0 {
			paths = append(paths, p)
		}
		if len(paths) >= 20000 {
			return filepath.SkipAll
		}
		return nil
	})
	return paths, err
}
