package skills

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	stdpath "path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"sunbook/internal/config"
	"sunbook/internal/workspace"
)

const (
	maxSkillHeaderBytes = 8 * 1024
	maxSkillBodyBytes   = 64 * 1024
	maxBundledEntries   = 24
)

// Scope identifies where a skill was discovered and determines override precedence.
type Scope string

const (
	ScopeWorkspace       Scope = "workspace"        // <root>/.sunbook/skills
	ScopeCompatWorkspace Scope = "compat-workspace" // <root>/.agents/skills, <root>/.claude/skills
	ScopeUser            Scope = "user"             // <configDir>/skills
	ScopeCompatUser      Scope = "compat-user"      // ~/.agents/skills, ~/.claude/skills
	ScopeExtra           Scope = "extra"            // nativeAgent.skills.extraDirs
)

// Skill describes one discovered SKILL.md entry.
type Skill struct {
	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	Description            string   `json:"description"`
	Scope                  Scope    `json:"scope"`
	SourceLabel            string   `json:"sourceLabel"`
	DirPath                string   `json:"dirPath"`
	FilePath               string   `json:"filePath"`
	IsRemote               bool     `json:"isRemote"`
	Triggers               []string `json:"triggers,omitempty"`
	Tags                   []string `json:"tags,omitempty"`
	AllowedTools           []string `json:"allowedTools,omitempty"`
	UserInvocable          bool     `json:"userInvocable"`
	DisableModelInvocation bool     `json:"disableModelInvocation"`
	Disabled               bool     `json:"disabled"`
	ShadowedBy             string   `json:"shadowedBy,omitempty"`
}

// ScopeTag returns a short UI badge label for the skill's scope.
func (s Skill) ScopeTag() string {
	switch s.Scope {
	case ScopeWorkspace:
		return "WS"
	case ScopeCompatWorkspace:
		return "WS·COMPAT"
	case ScopeUser:
		return "USER"
	case ScopeCompatUser:
		return "COMPAT"
	case ScopeExtra:
		return "EXTRA"
	default:
		return "SKILL"
	}
}

// LoadedSkill contains the parsed body and bundled resource listing of a Skill.
type LoadedSkill struct {
	Skill        Skill
	Body         string
	Truncated    bool
	BundledFiles []string
}

// DiscoverOptions controls multi-scope skill discovery.
type DiscoverOptions struct {
	WorkspaceRoot string
	IsRemote      bool
	Backend       workspace.Backend
	ConfigDir     string
	HomeDir       string // optional override for tests
	Config        config.NativeSkillsConfig
}

// Catalog holds the resolved set of skills discovered for a workspace.
type Catalog struct {
	skills    []Skill
	allRaw    []Skill
	byID      map[string]Skill
	byNameLow map[string]Skill
}

// Discover scans workspace, compat, user, and extra skill directories in precedence order.
func Discover(ctx context.Context, opts DiscoverOptions) *Catalog {
	if ctx == nil {
		ctx = context.Background()
	}
	cat := &Catalog{
		byID:      make(map[string]Skill),
		byNameLow: make(map[string]Skill),
	}

	type scanSpec struct {
		dir      string
		scope    Scope
		label    string
		isRemote bool
		useWS    bool
	}
	var specs []scanSpec

	wsRoot := strings.TrimSpace(opts.WorkspaceRoot)
	if wsRoot != "" {
		joinWS := func(rel string) string {
			if opts.IsRemote {
				return strings.TrimRight(wsRoot, "/") + "/" + strings.TrimLeft(rel, "/")
			}
			return filepath.Join(wsRoot, filepath.FromSlash(rel))
		}
		specs = append(specs, scanSpec{
			dir:      joinWS(".sunbook/skills"),
			scope:    ScopeWorkspace,
			label:    ".sunbook/skills",
			isRemote: opts.IsRemote,
			useWS:    opts.Backend != nil,
		})
		if !opts.Config.DisableCompatDirs {
			specs = append(specs,
				scanSpec{
					dir:      joinWS(".agents/skills"),
					scope:    ScopeCompatWorkspace,
					label:    ".agents/skills",
					isRemote: opts.IsRemote,
					useWS:    opts.Backend != nil,
				},
				scanSpec{
					dir:      joinWS(".claude/skills"),
					scope:    ScopeCompatWorkspace,
					label:    ".claude/skills",
					isRemote: opts.IsRemote,
					useWS:    opts.Backend != nil,
				},
			)
		}
	}

	cfgDir := strings.TrimSpace(opts.ConfigDir)
	if cfgDir != "" {
		specs = append(specs, scanSpec{
			dir:   filepath.Join(cfgDir, "skills"),
			scope: ScopeUser,
			label: "user:skills",
		})
	}

	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			homeDir = h
		}
	}
	if homeDir != "" && !opts.Config.DisableCompatDirs {
		specs = append(specs,
			scanSpec{
				dir:   filepath.Join(homeDir, ".agents", "skills"),
				scope: ScopeCompatUser,
				label: "~/.agents/skills",
			},
			scanSpec{
				dir:   filepath.Join(homeDir, ".claude", "skills"),
				scope: ScopeCompatUser,
				label: "~/.claude/skills",
			},
		)
	}

	for _, extra := range opts.Config.ExtraDirs {
		extra = expandHomePath(strings.TrimSpace(extra), homeDir)
		if extra == "" {
			continue
		}
		specs = append(specs, scanSpec{
			dir:   extra,
			scope: ScopeExtra,
			label: "extra:" + filepath.Base(extra),
		})
	}

	seenDirs := make(map[string]bool)
	for _, sp := range specs {
		dirKey := sp.dir
		if !sp.isRemote {
			dirKey = filepath.Clean(sp.dir)
		}
		if seenDirs[dirKey] {
			continue
		}
		seenDirs[dirKey] = true

		found := scanSkillDir(ctx, opts.Backend, sp.dir, sp.scope, sp.label, sp.isRemote, sp.useWS)
		for _, sk := range found {
			sk.Disabled = opts.Config.IsDisabled(sk.ID) || opts.Config.IsDisabled(sk.Name)
			if existing, exists := cat.byID[sk.ID]; exists {
				sk.ShadowedBy = existing.SourceLabel
				cat.allRaw = append(cat.allRaw, sk)
				continue
			}
			cat.byID[sk.ID] = sk
			if lowName := strings.ToLower(strings.TrimSpace(sk.Name)); lowName != "" {
				if _, exists := cat.byNameLow[lowName]; !exists {
					cat.byNameLow[lowName] = sk
				}
			}
			cat.skills = append(cat.skills, sk)
			cat.allRaw = append(cat.allRaw, sk)
		}
	}

	sort.SliceStable(cat.skills, func(i, j int) bool {
		pi, pj := scopeRank(cat.skills[i].Scope), scopeRank(cat.skills[j].Scope)
		if pi != pj {
			return pi < pj
		}
		return cat.skills[i].ID < cat.skills[j].ID
	})
	return cat
}

func scopeRank(s Scope) int {
	switch s {
	case ScopeWorkspace:
		return 0
	case ScopeCompatWorkspace:
		return 1
	case ScopeUser:
		return 2
	case ScopeCompatUser:
		return 3
	default:
		return 4
	}
}

func scanSkillDir(ctx context.Context, backend workspace.Backend, dir string, scope Scope, label string, isRemote, useWS bool) []Skill {
	var childNames []string
	if useWS && backend != nil {
		entries, err := backend.ReadDir(ctx, dir)
		if err != nil {
			return nil
		}
		for _, e := range entries {
			if e.IsDir && e.Name != "" && !strings.HasPrefix(e.Name, ".") {
				childNames = append(childNames, e.Name)
			}
		}
	} else {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil
		}
		for _, e := range entries {
			name := e.Name()
			if name == "" || strings.HasPrefix(name, ".") {
				continue
			}
			if e.IsDir() {
				childNames = append(childNames, name)
				continue
			}
			// Follow symlinks to directories (common for installed agent skills).
			if e.Type()&os.ModeSymlink != 0 {
				if st, serr := os.Stat(filepath.Join(dir, name)); serr == nil && st.IsDir() {
					childNames = append(childNames, name)
				}
			}
		}
	}
	sort.Strings(childNames)

	var out []Skill
	for _, folder := range childNames {
		var skillDir, skillFile string
		if isRemote {
			skillDir = strings.TrimRight(dir, "/") + "/" + folder
			skillFile = skillDir + "/SKILL.md"
		} else {
			skillDir = filepath.Join(dir, folder)
			skillFile = filepath.Join(skillDir, "SKILL.md")
		}
		raw, ok := readBoundedFile(ctx, backend, skillFile, maxSkillHeaderBytes, isRemote && useWS)
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		meta, body := ParseSkillMarkdown(raw)
		name := strings.TrimSpace(meta.Name)
		if name == "" {
			name = folder
		}
		id := NormalizeSlug(name)
		if id == "" {
			id = NormalizeSlug(folder)
		}
		if id == "" {
			continue
		}
		desc := strings.TrimSpace(meta.Description)
		if desc == "" {
			desc = firstSummaryLine(body)
		}
		if desc == "" {
			desc = "Skill instructions"
		}
		out = append(out, Skill{
			ID:                     id,
			Name:                   name,
			Description:            desc,
			Scope:                  scope,
			SourceLabel:            label,
			DirPath:                skillDir,
			FilePath:               skillFile,
			IsRemote:               isRemote,
			Triggers:               meta.Triggers,
			Tags:                   meta.Tags,
			AllowedTools:           meta.AllowedTools,
			UserInvocable:          meta.UserInvocable,
			DisableModelInvocation: meta.DisableModelInvocation,
		})
	}
	return out
}

func readBoundedFile(ctx context.Context, backend workspace.Backend, path string, maxBytes int64, useBackend bool) (string, bool) {
	if useBackend && backend != nil {
		prev, err := backend.ReadPreview(ctx, path, maxBytes)
		if err != nil {
			return "", false
		}
		return string(prev.Data), true
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return "", false
	}
	return string(data), true
}

// All returns all active (non-shadowed) skills, including disabled ones.
func (c *Catalog) All() []Skill {
	if c == nil {
		return nil
	}
	return append([]Skill(nil), c.skills...)
}

// Enabled returns all enabled, non-shadowed skills.
func (c *Catalog) Enabled() []Skill {
	if c == nil {
		return nil
	}
	var out []Skill
	for _, s := range c.skills {
		if !s.Disabled {
			out = append(out, s)
		}
	}
	return out
}

// UserInvocable returns enabled skills that can be invoked explicitly via / or @.
func (c *Catalog) UserInvocable() []Skill {
	if c == nil {
		return nil
	}
	var out []Skill
	for _, s := range c.skills {
		if !s.Disabled && s.UserInvocable {
			out = append(out, s)
		}
	}
	return out
}

// ModelVisible returns enabled skills eligible for automatic model discovery.
func (c *Catalog) ModelVisible() []Skill {
	if c == nil {
		return nil
	}
	var out []Skill
	for _, s := range c.skills {
		if !s.Disabled && !s.DisableModelInvocation {
			out = append(out, s)
		}
	}
	return out
}

// Find resolves an enabled skill by slug ID or case-insensitive name.
func (c *Catalog) Find(query string) (Skill, bool) {
	sk, ok := c.FindAny(query)
	if !ok || sk.Disabled {
		return Skill{}, false
	}
	return sk, true
}

// FindAny resolves any discovered skill (including disabled) by ID or name.
func (c *Catalog) FindAny(query string) (Skill, bool) {
	if c == nil {
		return Skill{}, false
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return Skill{}, false
	}
	slug := NormalizeSlug(q)
	if sk, ok := c.byID[slug]; ok {
		return sk, true
	}
	if sk, ok := c.byNameLow[strings.ToLower(q)]; ok {
		return sk, true
	}
	return Skill{}, false
}

// LoadBody reads the full SKILL.md body (bounded to 64 KiB) and lists bundled helper files.
func LoadBody(ctx context.Context, backend workspace.Backend, s Skill) (LoadedSkill, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(s.FilePath) == "" {
		return LoadedSkill{}, errors.New("skill has no file path")
	}
	raw, ok := readBoundedFile(ctx, backend, s.FilePath, maxSkillBodyBytes, s.IsRemote)
	if !ok {
		return LoadedSkill{}, fmt.Errorf("failed to read skill %q at %s", s.ID, s.FilePath)
	}
	truncated := len(raw) > maxSkillBodyBytes
	if truncated {
		raw = raw[:maxSkillBodyBytes]
	}
	_, body := ParseSkillMarkdown(raw)
	body = strings.TrimSpace(body)
	bundled := listBundledSkillFiles(ctx, backend, s)
	return LoadedSkill{
		Skill:        s,
		Body:         body,
		Truncated:    truncated,
		BundledFiles: bundled,
	}, nil
}

func listBundledSkillFiles(ctx context.Context, backend workspace.Backend, s Skill) []string {
	var out []string
	for _, sub := range []string{"scripts", "references", "assets"} {
		if len(out) >= maxBundledEntries {
			break
		}
		if s.IsRemote && backend != nil {
			subDir := strings.TrimRight(s.DirPath, "/") + "/" + sub
			entries, err := backend.ReadDir(ctx, subDir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir || e.Name == "" || strings.HasPrefix(e.Name, ".") {
					continue
				}
				out = append(out, stdpath.Join(sub, e.Name))
				if len(out) >= maxBundledEntries {
					break
				}
			}
			continue
		}
		subDir := filepath.Join(s.DirPath, sub)
		entries, err := os.ReadDir(subDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || e.Name() == "" || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			out = append(out, filepath.ToSlash(filepath.Join(sub, e.Name())))
			if len(out) >= maxBundledEntries {
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// FormatPromptCatalog builds the progressive-disclosure skill index injected into
// the project-static system prompt section.
func (c *Catalog) FormatPromptCatalog() string {
	visible := c.ModelVisible()
	if len(visible) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("### Available Skills (call `load_skill(name=...)` before following a relevant skill)\n")
	for _, s := range visible {
		fmt.Fprintf(&sb, "- **%s** [%s]: %s", s.ID, s.ScopeTag(), s.Description)
		if len(s.Triggers) > 0 {
			fmt.Fprintf(&sb, " (triggers: %s)", strings.Join(s.Triggers, ", "))
		}
		sb.WriteByte('\n')
	}
	return strings.TrimSpace(sb.String())
}

// FormatLoadedSkill renders a loaded skill into a structured block for tool output or turn injection.
func FormatLoadedSkill(ls LoadedSkill) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "<active_skill name=%q scope=%q source=%q path=%q>\n",
		ls.Skill.ID, string(ls.Skill.Scope), ls.Skill.SourceLabel, ls.Skill.FilePath)
	if ls.Skill.Description != "" {
		fmt.Fprintf(&sb, "Description: %s\n", ls.Skill.Description)
	}
	if len(ls.Skill.AllowedTools) > 0 {
		fmt.Fprintf(&sb, "Preferred tools: %s\n", strings.Join(ls.Skill.AllowedTools, ", "))
	}
	if len(ls.BundledFiles) > 0 {
		fmt.Fprintf(&sb, "Bundled files under %s: %s\n", ls.Skill.DirPath, strings.Join(ls.BundledFiles, ", "))
	}
	sb.WriteByte('\n')
	sb.WriteString(ls.Body)
	if ls.Truncated {
		sb.WriteString("\n\n[skill body truncated at 64 KiB]")
	}
	sb.WriteString("\n</active_skill>")
	return sb.String()
}

// CreateTemplate writes a starter SKILL.md under baseDir/<slug>/SKILL.md and returns its Skill descriptor.
func CreateTemplate(baseDir, name, description string, scope Scope, sourceLabel string) (Skill, error) {
	slug := NormalizeSlug(name)
	if slug == "" {
		return Skill{}, errors.New("skill name must contain at least one letter or digit")
	}
	desc := strings.TrimSpace(description)
	if desc == "" {
		desc = "Describe when and how SunBook Agent should use this skill."
	}
	displayName := strings.TrimSpace(name)
	if displayName == "" {
		displayName = slug
	}
	dir := filepath.Join(baseDir, slug)
	filePath := filepath.Join(dir, "SKILL.md")
	if _, err := os.Stat(filePath); err == nil {
		return Skill{}, fmt.Errorf("skill %q already exists at %s", slug, filePath)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Skill{}, fmt.Errorf("create skill dir: %w", err)
	}
	content := fmt.Sprintf(`---
name: %s
description: %s
user-invocable: true
---

# %s

## When to Use
- %s

## Instructions
1. Inspect the relevant files before making changes.
2. Follow repository conventions and verify changes with tests.
`, slug, yamlSafeScalar(desc), displayName, desc)
	if err := os.WriteFile(filePath, []byte(content), 0o644); err != nil {
		return Skill{}, fmt.Errorf("write SKILL.md: %w", err)
	}
	return Skill{
		ID:            slug,
		Name:          slug,
		Description:   desc,
		Scope:         scope,
		SourceLabel:   sourceLabel,
		DirPath:       dir,
		FilePath:      filePath,
		UserInvocable: true,
	}, nil
}

// Frontmatter represents parsed YAML frontmatter metadata from a SKILL.md document.
type Frontmatter struct {
	Name                   string
	Description            string
	Triggers               []string
	Tags                   []string
	AllowedTools           []string
	UserInvocable          bool
	DisableModelInvocation bool
}

// ParseSkillMarkdown splits optional YAML frontmatter (--- ... ---) from the Markdown body.
func ParseSkillMarkdown(raw string) (Frontmatter, string) {
	fm := Frontmatter{UserInvocable: true}
	text := strings.TrimPrefix(raw, "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return fm, text
	}
	rest := text[4:]
	endIdx := strings.Index(rest, "\n---\n")
	bodyOffset := 5
	if endIdx < 0 {
		if strings.HasSuffix(rest, "\n---") {
			endIdx = len(rest) - 4
			bodyOffset = 4
		} else {
			return fm, text
		}
	}
	header := rest[:endIdx]
	body := ""
	if endIdx+bodyOffset <= len(rest) {
		body = rest[endIdx+bodyOffset:]
	}
	lines := strings.Split(header, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:colon]))
		val := strings.TrimSpace(line[colon+1:])

		// Handle YAML block scalar (> or |) or multi-line list items (- foo).
		if val == "|" || val == ">" || val == "|-" || val == ">-" {
			var blockLines []string
			for i+1 < len(lines) {
				next := lines[i+1]
				if len(next) > 0 && (next[0] == ' ' || next[0] == '\t') {
					blockLines = append(blockLines, strings.TrimSpace(next))
					i++
				} else if strings.TrimSpace(next) == "" {
					blockLines = append(blockLines, "")
					i++
				} else {
					break
				}
			}
			sep := " "
			if strings.HasPrefix(val, "|") {
				sep = "\n"
			}
			val = strings.TrimSpace(strings.Join(blockLines, sep))
		} else if val == "" {
			var listItems []string
			for i+1 < len(lines) {
				nextTrim := strings.TrimSpace(lines[i+1])
				if strings.HasPrefix(nextTrim, "- ") {
					listItems = append(listItems, unquoteYAML(strings.TrimSpace(nextTrim[2:])))
					i++
				} else {
					break
				}
			}
			if len(listItems) > 0 {
				applyFrontmatterList(&fm, key, listItems)
				continue
			}
		}

		val = unquoteYAML(val)
		switch key {
		case "name":
			fm.Name = val
		case "description":
			fm.Description = val
		case "triggers", "globs", "paths":
			fm.Triggers = append(fm.Triggers, parseInlineList(val)...)
		case "tags":
			fm.Tags = append(fm.Tags, parseInlineList(val)...)
		case "allowed-tools", "allowedtools", "allowed_tools":
			fm.AllowedTools = append(fm.AllowedTools, parseInlineList(val)...)
		case "user-invocable", "userinvocable", "user_invocable":
			if b, ok := parseYAMLBool(val); ok {
				fm.UserInvocable = b
			}
		case "disable-model-invocation", "disablemodelinvocation", "disable_model_invocation":
			if b, ok := parseYAMLBool(val); ok {
				fm.DisableModelInvocation = b
			}
		}
	}
	return fm, body
}

func applyFrontmatterList(fm *Frontmatter, key string, items []string) {
	switch key {
	case "triggers", "globs", "paths":
		fm.Triggers = append(fm.Triggers, items...)
	case "tags":
		fm.Tags = append(fm.Tags, items...)
	case "allowed-tools", "allowedtools", "allowed_tools":
		fm.AllowedTools = append(fm.AllowedTools, items...)
	}
}

func parseInlineList(val string) []string {
	s := strings.TrimSpace(val)
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		p := unquoteYAML(strings.TrimSpace(part))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseYAMLBool(val string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "true", "yes", "on", "1":
		return true, true
	case "false", "no", "off", "0":
		return false, true
	default:
		return false, false
	}
}

func unquoteYAML(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func yamlSafeScalar(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if strings.ContainsAny(s, ":#[]{}&*!|>'\"%@`") {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return s
}

func firstSummaryLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "```") {
			continue
		}
		if len(t) > 160 {
			return t[:160] + "…"
		}
		return t
	}
	return ""
}

// NormalizeSlug turns a skill folder or frontmatter name into a safe lowercase slug.
func NormalizeSlug(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.TrimSpace(strings.ToLower(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			prevDash = false
		} else if r == '-' || unicode.IsSpace(r) || r == '.' || r == '/' {
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
		if b.Len() >= 64 {
			break
		}
	}
	return strings.Trim(b.String(), "-_")
}

func expandHomePath(p, homeDir string) string {
	if p == "" || homeDir == "" {
		return p
	}
	if p == "~" {
		return homeDir
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(homeDir, p[2:])
	}
	return p
}
