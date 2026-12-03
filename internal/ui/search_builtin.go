package ui

import (
	"context"
	"regexp"

	"sunbook/internal/search"
)

const searchLimit = search.Limit

func searchGlob(pattern, name string) bool {
	return search.MatchGlob(pattern, name)
}

func searchPathAllowed(rel string, options searchOptions) bool {
	return search.PathAllowed(rel, options)
}

func searchPattern(query string, options searchOptions) (*regexp.Regexp, error) {
	return search.CompilePattern(query, options)
}

func searchWholeWord(line string, start, end int) bool {
	return search.WholeWord(line, start, end)
}

func (a *App) builtinWorkspaceSearch(ctx context.Context, seq int, root, query string, options searchOptions) {
	results, truncated, err := builtinSearch(ctx, root, query, options, func(partial []searchHit) {
		a.publishSearch(seq, root, partial, "", false, false)
	})
	message := ""
	if err != nil && ctx.Err() == nil {
		message = err.Error()
	}
	a.publishSearch(seq, root, results, message, true, truncated)
}

func builtinSearch(ctx context.Context, root, query string, options searchOptions, publish func([]searchHit)) ([]searchHit, bool, error) {
	return search.Builtin(ctx, root, query, options, publish)
}
