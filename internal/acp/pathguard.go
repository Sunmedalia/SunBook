package acp

import (
	"context"
	"errors"
	"fmt"
	stdpath "path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	MaxReadFileBytes  = 4 << 20 // 4 MiB
	MaxWriteFileBytes = 8 << 20 // 8 MiB
)

var (
	ErrPathOutsideWorkspace = errors.New("path escapes trusted workspace root")
	ErrProtectedPath        = errors.New("modifying protected repository metadata is not allowed")
	ErrInvalidTextContent   = errors.New("file content must be valid UTF-8 without NUL bytes")
	ErrFileTooLarge         = errors.New("file content exceeds size limit")
)

// PathGuard enforces workspace root containment and symlink-escape protection
// for ACP fs/read_text_file, fs/write_text_file, and terminal cwd arguments.
// It supports both local OS paths and remote POSIX paths via EvalSymlinks.
type PathGuard struct {
	Root         string
	IsRemote     bool
	EvalSymlinks func(ctx context.Context, p string) (string, error)
}

// ResolveRead validates and canonicalizes a path for read access within Root.
func (g PathGuard) ResolveRead(ctx context.Context, baseCWD, requested string) (string, error) {
	return g.resolve(ctx, baseCWD, requested, false)
}

// ResolveWrite validates and canonicalizes a path for write access within Root,
// additionally blocking writes into .git internal metadata.
func (g PathGuard) ResolveWrite(ctx context.Context, baseCWD, requested string) (string, error) {
	return g.resolve(ctx, baseCWD, requested, true)
}

// ResolveDir validates a working directory (e.g. terminal/create cwd) within Root.
func (g PathGuard) ResolveDir(ctx context.Context, requested string) (string, error) {
	if strings.TrimSpace(requested) == "" {
		rootCanon, err := g.canonical(ctx, g.Root)
		if err != nil || rootCanon == "" {
			return "", ErrPathOutsideWorkspace
		}
		return rootCanon, nil
	}
	return g.resolve(ctx, g.Root, requested, false)
}

func (g PathGuard) resolve(ctx context.Context, baseCWD, requested string, forWrite bool) (string, error) {
	if strings.TrimSpace(g.Root) == "" {
		return "", ErrPathOutsideWorkspace
	}
	requested = strings.TrimSpace(requested)
	if requested == "" || strings.ContainsRune(requested, 0) {
		return "", fmt.Errorf("invalid path")
	}

	rootCanon, err := g.canonical(ctx, g.Root)
	if err != nil || rootCanon == "" {
		return "", ErrPathOutsideWorkspace
	}

	base := baseCWD
	if strings.TrimSpace(base) == "" {
		base = rootCanon
	}

	var candidate string
	if g.IsRemote {
		if stdpath.IsAbs(requested) {
			candidate = stdpath.Clean(requested)
		} else {
			candidate = stdpath.Clean(stdpath.Join(base, requested))
		}
	} else {
		if filepath.IsAbs(requested) {
			candidate = filepath.Clean(requested)
		} else {
			candidate = filepath.Clean(filepath.Join(base, requested))
		}
	}

	targetCanon, err := g.canonical(ctx, candidate)
	if err != nil || !g.isWithin(rootCanon, targetCanon) {
		return "", fmt.Errorf("%w: %s", ErrPathOutsideWorkspace, requested)
	}

	if forWrite {
		rel := g.relative(rootCanon, targetCanon)
		if isProtectedGitInternalPath(rel) {
			return "", fmt.Errorf("%w: %s", ErrProtectedPath, rel)
		}
	}
	return targetCanon, nil
}

func (g PathGuard) evalSymlinks(ctx context.Context, p string) (string, error) {
	if g.EvalSymlinks != nil {
		return g.EvalSymlinks(ctx, p)
	}
	if g.IsRemote {
		return stdpath.Clean(p), nil
	}
	return filepath.EvalSymlinks(p)
}

func (g PathGuard) canonical(ctx context.Context, p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", ErrPathOutsideWorkspace
	}
	if g.IsRemote {
		p = stdpath.Clean(p)
		real, err := g.evalSymlinks(ctx, p)
		if err == nil && real != "" {
			return stdpath.Clean(real), nil
		}
		cur := p
		var tail []string
		for {
			parent := stdpath.Dir(cur)
			if parent == cur {
				return "", fmt.Errorf("%w: unable to canonicalize %s (%v)", ErrPathOutsideWorkspace, p, err)
			}
			tail = append(tail, stdpath.Base(cur))
			cur = parent
			if real, aerr := g.evalSymlinks(ctx, cur); aerr == nil && real != "" {
				for i := len(tail) - 1; i >= 0; i-- {
					real = stdpath.Join(real, tail[i])
				}
				return stdpath.Clean(real), nil
			}
		}
	}

	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	real, err := g.evalSymlinks(ctx, p)
	if err == nil && real != "" {
		return filepath.Clean(real), nil
	}
	cur := p
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("%w: unable to canonicalize %s (%v)", ErrPathOutsideWorkspace, p, err)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if real, aerr := g.evalSymlinks(ctx, cur); aerr == nil && real != "" {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return filepath.Clean(real), nil
		}
	}
}

func (g PathGuard) isWithin(root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	if g.IsRemote {
		if root == target {
			return true
		}
		if root == "/" {
			return strings.HasPrefix(target, "/")
		}
		return strings.HasPrefix(target, root+"/")
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (g PathGuard) relative(root, target string) string {
	if g.IsRemote {
		if target == root {
			return "."
		}
		trimmed := strings.TrimPrefix(target, strings.TrimSuffix(root, "/")+"/")
		return strings.TrimPrefix(trimmed, "/")
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return target
	}
	return filepath.ToSlash(rel)
}

func isProtectedGitInternalPath(slashRel string) bool {
	slashRel = strings.TrimPrefix(slashRel, "./")
	if strings.EqualFold(slashRel, ".git") {
		return true
	}
	for _, seg := range strings.Split(slashRel, "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

// IsSensitiveReadPath flags common secret/credential filenames so the UI host
// can surface extra awareness or require explicit confirmation before exposing them.
func IsSensitiveReadPath(slashRel string) bool {
	base := strings.ToLower(stdpath.Base(strings.ReplaceAll(slashRel, "\\", "/")))
	if base == ".env" || (strings.HasPrefix(base, ".env.") && base != ".env.example" && base != ".env.sample" && base != ".env.template") {
		return true
	}
	for _, prefix := range []string{"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa"} {
		if strings.HasPrefix(base, prefix) && !strings.HasSuffix(base, ".pub") {
			return true
		}
	}
	switch base {
	case ".npmrc", ".netrc", ".pypirc", "credentials.json", ".htpasswd":
		return true
	}
	for _, suffix := range []string{".pem", ".key", ".p12", ".pfx", ".jks"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return false
}

// ValidateTextPayload verifies that text content written by an agent is valid
// UTF-8, free of NUL bytes, and within maxBytes.
func ValidateTextPayload(content string, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = MaxWriteFileBytes
	}
	if len(content) > maxBytes {
		return fmt.Errorf("%w (%d > %d bytes)", ErrFileTooLarge, len(content), maxBytes)
	}
	if strings.ContainsRune(content, 0) || !utf8.ValidString(content) {
		return ErrInvalidTextContent
	}
	return nil
}

// SliceLines applies ACP's 1-based line and limit slicing semantics to text content.
func SliceLines(content string, line, limit *int) string {
	if line == nil && limit == nil {
		return content
	}
	startIdx := 0
	if line != nil && *line > 1 {
		startIdx = *line - 1
	}
	lines := strings.SplitAfter(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if startIdx >= len(lines) {
		return ""
	}
	endIdx := len(lines)
	if limit != nil && *limit >= 0 && startIdx+*limit < endIdx {
		endIdx = startIdx + *limit
	}
	return strings.Join(lines[startIdx:endIdx], "")
}
