package harness

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/syntax"
)

// BuildRepoMap generates a token-budgeted Tree-sitter / declaration skeleton
// of the workspace (inspired by Aider's RepoMap), ranking focus files and
// primary source files highest so the model grasps architecture at low token cost.
func BuildRepoMap(ctx context.Context, host agent.HostEnv, focusPaths []string, maxTokens int) (string, error) {
	if maxTokens <= 0 {
		maxTokens = 2400
	}
	ws := host.Backend()
	root := host.WorkspaceRoot()
	files, err := ws.ListFiles(ctx, root)
	if err != nil {
		return "", err
	}
	focusSet := make(map[string]bool, len(focusPaths))
	focusDirs := make(map[string]bool, len(focusPaths))
	for _, fp := range focusPaths {
		norm := normalizeRelPath(root, fp, host.IsRemote())
		if norm != "" {
			focusSet[norm] = true
			focusDirs[filepath.ToSlash(filepath.Dir(norm))] = true
		}
	}

	type candidate struct {
		abs   string
		rel   string
		score int
	}
	var cands []candidate
	for _, abs := range files {
		rel := normalizeRelPath(root, abs, host.IsRemote())
		if !isCodeFileForRepoMap(rel) {
			continue
		}
		score := 10
		if focusSet[rel] {
			score += 100
		}
		if focusDirs[filepath.ToSlash(filepath.Dir(rel))] {
			score += 35
		}
		if strings.HasSuffix(rel, "_test.go") || strings.Contains(rel, "/testdata/") {
			score -= 6
		}
		depth := strings.Count(rel, "/")
		if depth <= 2 {
			score += 12 - depth*3
		}
		cands = append(cands, candidate{abs: abs, rel: rel, score: score})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].rel < cands[j].rel
	})

	var sb strings.Builder
	sb.WriteString("Repository Symbol Map (top files & declarations):\n")
	usedTokens := llm.EstimateTokens(sb.String())
	maxFiles := min(len(cands), 80)

	for i := 0; i < maxFiles; i++ {
		if ctx.Err() != nil {
			break
		}
		c := cands[i]
		prev, err := ws.ReadPreview(ctx, c.abs, 48*1024)
		if err != nil || len(prev.Data) == 0 {
			continue
		}
		syms := syntax.ScanCodeDeclarations(c.abs, prev.Data)
		var entry strings.Builder
		entry.WriteString(c.rel)
		entry.WriteString(":\n")
		written := 0
		seen := map[string]bool{}
		for _, s := range syms {
			if s.IsLocal || s.Name == "" {
				continue
			}
			label := s.Name
			if s.Owner != "" {
				label = s.Owner + "." + s.Name
			}
			if seen[label] {
				continue
			}
			seen[label] = true
			if s.Detail != "" && len(s.Detail) <= 72 {
				fmt.Fprintf(&entry, "  - %s %s\n", label, s.Detail)
			} else {
				fmt.Fprintf(&entry, "  - %s\n", label)
			}
			written++
			if written >= 18 {
				break
			}
		}
		if written == 0 {
			continue
		}
		tok := llm.EstimateTokens(entry.String())
		if usedTokens+tok > maxTokens {
			break
		}
		sb.WriteString(entry.String())
		usedTokens += tok
	}
	if usedTokens <= 20 {
		return "Repository Symbol Map: (no source declarations indexed)", nil
	}
	return sb.String(), nil
}

func isCodeFileForRepoMap(rel string) bool {
	ext := strings.ToLower(filepath.Ext(rel))
	switch ext {
	case ".go", ".py", ".ts", ".tsx", ".js", ".jsx", ".rs", ".c", ".cc", ".cpp", ".h", ".hpp", ".java", ".kt", ".rb", ".swift", ".cs", ".php":
		return true
	}
	return false
}

func normalizeRelPath(root, p string, isRemote bool) string {
	if isRemote {
		trimmed := strings.TrimPrefix(p, strings.TrimSuffix(root, "/")+"/")
		return strings.TrimPrefix(trimmed, "/")
	}
	if rel, err := filepath.Rel(root, p); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(p)
}
