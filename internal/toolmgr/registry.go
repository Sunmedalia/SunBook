// Package toolmgr provides a configurable, isolated managed tool catalog and
// installer (inspired by Zed and Mason) for SunBook. Tools are installed into
// <toolsRoot>/packages/<id> and exposed via atomic symlinks in <toolsRoot>/bin
// without modifying the user's system $PATH.
package toolmgr

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// StrategyKind defines a safe, shell-free installation method.
type StrategyKind string

const (
	StrategyUVVenv        StrategyKind = "uv-venv"
	StrategyPythonVenv    StrategyKind = "python-venv"
	StrategyNPMPrefix     StrategyKind = "npm-prefix"
	StrategyGoInstall     StrategyKind = "go-install"
	StrategyGitHubRelease StrategyKind = "github-release"
)

// Strategy describes one way to install a managed tool.
type Strategy struct {
	Kind          StrategyKind      `json:"kind"`
	Packages      []string          `json:"packages,omitempty"`
	Repo          string            `json:"repo,omitempty"`
	Tag           string            `json:"tag,omitempty"`
	AssetPatterns map[string]string `json:"assetPatterns,omitempty"`
	BinaryPaths   map[string]string `json:"binaryPaths,omitempty"`
	SHA256        map[string]string `json:"sha256,omitempty"`
}

// Recipe defines a single installable tool in SunBook's managed catalog.
type Recipe struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Category    string     `json:"category,omitempty"` // "lsp" | "formatter" | "search" | "tool"
	ServerKey   string     `json:"serverKey,omitempty"`
	Binaries    []string   `json:"binaries"`
	Description string     `json:"description,omitempty"`
	Strategies  []Strategy `json:"strategies"`
	Builtin     bool       `json:"builtin,omitempty"`
	Disabled    bool       `json:"disabled,omitempty"`
}

// RecipeConfig is the optional user-facing configuration entry in config.json
// ("toolRecipes") allowing users to add new recipes, override strategies or
// pinned package versions, or disable built-in catalog items.
type RecipeConfig struct {
	Disabled    *bool      `json:"disabled,omitempty"`
	Name        string     `json:"name,omitempty"`
	Category    string     `json:"category,omitempty"`
	ServerKey   string     `json:"serverKey,omitempty"`
	Binaries    []string   `json:"binaries,omitempty"`
	Description string     `json:"description,omitempty"`
	Strategies  []Strategy `json:"strategies,omitempty"`
}

var (
	recipeIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	githubRepoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	sha256HexPattern  = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
	platformPattern   = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9]+$`)
)

// BuiltinRecipes returns SunBook's default curated installation catalog.
func BuiltinRecipes() []Recipe {
	return []Recipe{
		{
			ID:          "pyright",
			Name:        "Pyright (Python LSP)",
			Category:    "lsp",
			ServerKey:   "python",
			Binaries:    []string{"pyright-langserver"},
			Description: "Static type checker and language server for Python",
			Builtin:     true,
			Strategies: []Strategy{
				{Kind: StrategyNPMPrefix, Packages: []string{"pyright"}},
				{Kind: StrategyUVVenv, Packages: []string{"pyright"}},
				{Kind: StrategyPythonVenv, Packages: []string{"pyright"}},
			},
		},
		{
			ID:          "basedpyright",
			Name:        "Basedpyright (Python LSP)",
			Category:    "lsp",
			ServerKey:   "python",
			Binaries:    []string{"basedpyright-langserver"},
			Description: "Community fork of Pyright with inlay hints and strict Python analysis",
			Builtin:     true,
			Strategies: []Strategy{
				{Kind: StrategyUVVenv, Packages: []string{"basedpyright"}},
				{Kind: StrategyPythonVenv, Packages: []string{"basedpyright"}},
				{Kind: StrategyNPMPrefix, Packages: []string{"basedpyright"}},
			},
		},
		{
			ID:          "pylsp",
			Name:        "Python LSP Server (pylsp)",
			Category:    "lsp",
			ServerKey:   "python",
			Binaries:    []string{"pylsp"},
			Description: "Python implementation of the Language Server Protocol",
			Builtin:     true,
			Strategies: []Strategy{
				{Kind: StrategyUVVenv, Packages: []string{"python-lsp-server"}},
				{Kind: StrategyPythonVenv, Packages: []string{"python-lsp-server"}},
			},
		},
		{
			ID:          "ruff",
			Name:        "Ruff (Python Formatter & Linter)",
			Category:    "formatter",
			Binaries:    []string{"ruff"},
			Description: "Fast Python formatter and linter written in Rust",
			Builtin:     true,
			Strategies: []Strategy{
				{Kind: StrategyUVVenv, Packages: []string{"ruff"}},
				{Kind: StrategyPythonVenv, Packages: []string{"ruff"}},
				{
					Kind: StrategyGitHubRelease,
					Repo: "astral-sh/ruff",
					AssetPatterns: map[string]string{
						"darwin/arm64": "ruff-aarch64-apple-darwin.tar.gz",
						"darwin/amd64": "ruff-x86_64-apple-darwin.tar.gz",
						"linux/amd64":  "ruff-x86_64-unknown-linux-gnu.tar.gz",
						"linux/arm64":  "ruff-aarch64-unknown-linux-gnu.tar.gz",
					},
				},
			},
		},
		{
			ID:          "gopls",
			Name:        "gopls (Go LSP)",
			Category:    "lsp",
			ServerKey:   "go",
			Binaries:    []string{"gopls"},
			Description: "Official Go language server",
			Builtin:     true,
			Strategies: []Strategy{
				{Kind: StrategyGoInstall, Packages: []string{"golang.org/x/tools/gopls@latest"}},
			},
		},
		{
			ID:          "typescript-language-server",
			Name:        "TypeScript Language Server",
			Category:    "lsp",
			ServerKey:   "typescript",
			Binaries:    []string{"typescript-language-server"},
			Description: "Language server for JavaScript and TypeScript",
			Builtin:     true,
			Strategies: []Strategy{
				{Kind: StrategyNPMPrefix, Packages: []string{"typescript-language-server", "typescript"}},
			},
		},
		{
			ID:          "rust-analyzer",
			Name:        "rust-analyzer (Rust LSP)",
			Category:    "lsp",
			ServerKey:   "rust",
			Binaries:    []string{"rust-analyzer"},
			Description: "Official Rust language server",
			Builtin:     true,
			Strategies: []Strategy{
				{
					Kind: StrategyGitHubRelease,
					Repo: "rust-lang/rust-analyzer",
					AssetPatterns: map[string]string{
						"darwin/arm64": "rust-analyzer-aarch64-apple-darwin.gz",
						"darwin/amd64": "rust-analyzer-x86_64-apple-darwin.gz",
						"linux/amd64":  "rust-analyzer-x86_64-unknown-linux-gnu.gz",
						"linux/arm64":  "rust-analyzer-aarch64-unknown-linux-gnu.gz",
					},
				},
			},
		},
		{
			ID:          "clangd",
			Name:        "clangd (C/C++ LSP)",
			Category:    "lsp",
			ServerKey:   "clangd",
			Binaries:    []string{"clangd"},
			Description: "LLVM C/C++ language server",
			Builtin:     true,
			Strategies: []Strategy{
				{
					Kind: StrategyGitHubRelease,
					Repo: "clangd/clangd",
					AssetPatterns: map[string]string{
						"darwin/arm64": "clangd-mac-*.zip",
						"darwin/amd64": "clangd-mac-*.zip",
						"linux/amd64":  "clangd-linux-*.zip",
					},
				},
			},
		},
		{
			ID:          "ripgrep",
			Name:        "ripgrep (rg)",
			Category:    "search",
			Binaries:    []string{"rg"},
			Description: "Fast recursive workspace search engine",
			Builtin:     true,
			Strategies: []Strategy{
				{
					Kind: StrategyGitHubRelease,
					Repo: "BurntSushi/ripgrep",
					AssetPatterns: map[string]string{
						"darwin/arm64": "ripgrep-*-aarch64-apple-darwin.tar.gz",
						"darwin/amd64": "ripgrep-*-x86_64-apple-darwin.tar.gz",
						"linux/amd64":  "ripgrep-*-x86_64-unknown-linux-musl.tar.gz",
						"linux/arm64":  "ripgrep-*-aarch64-unknown-linux-gnu.tar.gz",
					},
				},
			},
		},
	}
}

// MergeRecipes merges user-configured RecipeConfig overrides onto BuiltinRecipes
// (unless disableBuiltin is true). Disabled recipes are omitted from the active
// returned list unless includeDisabled is true.
func MergeRecipes(overrides map[string]RecipeConfig, disableBuiltin, includeDisabled bool) ([]Recipe, error) {
	byID := make(map[string]Recipe)
	var order []string

	if !disableBuiltin {
		for _, r := range BuiltinRecipes() {
			byID[r.ID] = cloneRecipe(r)
			order = append(order, r.ID)
		}
	}

	customIDs := make([]string, 0, len(overrides))
	for id := range overrides {
		customIDs = append(customIDs, id)
	}
	sort.Strings(customIDs)

	for _, id := range customIDs {
		ov := overrides[id]
		base, exists := byID[id]
		if err := ValidateRecipeConfig(id, ov, exists); err != nil {
			return nil, err
		}
		if !exists {
			base = Recipe{ID: id, Name: id, Category: "tool"}
			order = append(order, id)
		}
		if ov.Disabled != nil {
			base.Disabled = *ov.Disabled
		}
		if strings.TrimSpace(ov.Name) != "" {
			base.Name = strings.TrimSpace(ov.Name)
		}
		if strings.TrimSpace(ov.Category) != "" {
			base.Category = strings.TrimSpace(ov.Category)
		}
		if strings.TrimSpace(ov.ServerKey) != "" {
			base.ServerKey = strings.TrimSpace(ov.ServerKey)
		}
		if strings.TrimSpace(ov.Description) != "" {
			base.Description = strings.TrimSpace(ov.Description)
		}
		if len(ov.Binaries) > 0 {
			base.Binaries = append([]string(nil), ov.Binaries...)
		}
		if len(ov.Strategies) > 0 {
			base.Strategies = cloneStrategies(ov.Strategies)
		}
		byID[id] = base
	}

	out := make([]Recipe, 0, len(order))
	for _, id := range order {
		r := byID[id]
		if r.Disabled && !includeDisabled {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// ValidateRecipeConfig validates a single user recipe override or custom recipe.
func ValidateRecipeConfig(id string, cfg RecipeConfig, overridesBuiltin bool) error {
	if !recipeIDPattern.MatchString(id) {
		return fmt.Errorf("toolRecipes.%q: invalid recipe id (use lowercase letters, digits, ., _, -)", id)
	}
	if cfg.Category != "" {
		switch cfg.Category {
		case "lsp", "formatter", "search", "tool":
		default:
			return fmt.Errorf("toolRecipes.%s: category must be lsp, formatter, search, or tool", id)
		}
	}
	for _, b := range cfg.Binaries {
		if err := validateBinaryName(b); err != nil {
			return fmt.Errorf("toolRecipes.%s: %w", id, err)
		}
	}
	for i, st := range cfg.Strategies {
		if err := validateStrategy(st); err != nil {
			return fmt.Errorf("toolRecipes.%s.strategies[%d]: %w", id, i, err)
		}
	}
	disabled := cfg.Disabled != nil && *cfg.Disabled
	if !overridesBuiltin && !disabled {
		if len(cfg.Binaries) == 0 {
			return fmt.Errorf("toolRecipes.%s: custom recipe must declare at least one binary", id)
		}
		if len(cfg.Strategies) == 0 {
			return fmt.Errorf("toolRecipes.%s: custom recipe must declare at least one install strategy", id)
		}
	}
	return nil
}

func validateBinaryName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || len(name) > 128 {
		return fmt.Errorf("invalid binary name %q", name)
	}
	if strings.ContainsAny(name, `/\`) || filepath.Base(name) != name || path.Base(name) != name {
		return fmt.Errorf("binary name %q must not contain path separators", name)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("binary name %q contains control characters", name)
		}
	}
	return nil
}

func validateStrategy(st Strategy) error {
	switch st.Kind {
	case StrategyUVVenv, StrategyPythonVenv, StrategyNPMPrefix, StrategyGoInstall:
		if len(st.Packages) == 0 {
			return fmt.Errorf("%s requires at least one package", st.Kind)
		}
		for _, pkg := range st.Packages {
			pkg = strings.TrimSpace(pkg)
			if pkg == "" || strings.HasPrefix(pkg, "-") {
				return fmt.Errorf("invalid package spec %q", pkg)
			}
			for _, r := range pkg {
				if r < 0x20 || r == 0x7f {
					return fmt.Errorf("package spec %q contains control characters", pkg)
				}
			}
		}
		if st.Kind == StrategyGoInstall && len(st.Packages) != 1 {
			return errors.New("go-install supports exactly one package spec")
		}
	case StrategyGitHubRelease:
		if !githubRepoPattern.MatchString(st.Repo) {
			return fmt.Errorf("invalid GitHub repository %q (expected owner/repo)", st.Repo)
		}
		if len(st.AssetPatterns) == 0 {
			return errors.New("github-release requires assetPatterns keyed by goos/goarch")
		}
		for plat, pat := range st.AssetPatterns {
			if !platformPattern.MatchString(plat) {
				return fmt.Errorf("invalid platform key %q", plat)
			}
			if strings.TrimSpace(pat) == "" {
				return fmt.Errorf("empty asset pattern for %s", plat)
			}
		}
		for plat, digest := range st.SHA256 {
			if !platformPattern.MatchString(plat) {
				return fmt.Errorf("invalid sha256 platform key %q", plat)
			}
			if !sha256HexPattern.MatchString(strings.TrimSpace(digest)) {
				return fmt.Errorf("invalid sha256 digest for %s", plat)
			}
		}
	default:
		return fmt.Errorf("unsupported strategy kind %q", st.Kind)
	}
	return nil
}

func cloneRecipe(r Recipe) Recipe {
	r.Binaries = append([]string(nil), r.Binaries...)
	r.Strategies = cloneStrategies(r.Strategies)
	return r
}

func cloneStrategies(in []Strategy) []Strategy {
	if len(in) == 0 {
		return nil
	}
	out := make([]Strategy, len(in))
	for i, s := range in {
		s.Packages = append([]string(nil), s.Packages...)
		if s.AssetPatterns != nil {
			m := make(map[string]string, len(s.AssetPatterns))
			for k, v := range s.AssetPatterns {
				m[k] = v
			}
			s.AssetPatterns = m
		}
		if s.BinaryPaths != nil {
			m := make(map[string]string, len(s.BinaryPaths))
			for k, v := range s.BinaryPaths {
				m[k] = v
			}
			s.BinaryPaths = m
		}
		if s.SHA256 != nil {
			m := make(map[string]string, len(s.SHA256))
			for k, v := range s.SHA256 {
				m[k] = v
			}
			s.SHA256 = m
		}
		out[i] = s
	}
	return out
}

// FindRecipeForBinary returns the first enabled recipe in recipes that provides
// binaryName.
func FindRecipeForBinary(recipes []Recipe, binaryName string) (Recipe, bool) {
	base := filepath.Base(strings.TrimSpace(binaryName))
	if base == "" {
		return Recipe{}, false
	}
	for _, r := range recipes {
		if r.Disabled {
			continue
		}
		for _, b := range r.Binaries {
			if b == base {
				return r, true
			}
		}
	}
	return Recipe{}, false
}
