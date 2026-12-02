package syntax

import (
	"path/filepath"
	"strings"
	"sync"

	"github.com/odvcencio/gotreesitter"
	tsbash "github.com/odvcencio/gotreesitter/grammars/bash"
	tsc "github.com/odvcencio/gotreesitter/grammars/c"
	tsgo "github.com/odvcencio/gotreesitter/grammars/go"
	tsjs "github.com/odvcencio/gotreesitter/grammars/javascript"
	tsjson "github.com/odvcencio/gotreesitter/grammars/json"
	tspython "github.com/odvcencio/gotreesitter/grammars/python"
	tsrust "github.com/odvcencio/gotreesitter/grammars/rust"
	tstoml "github.com/odvcencio/gotreesitter/grammars/toml"
	tstsx "github.com/odvcencio/gotreesitter/grammars/tsx"
	tsts "github.com/odvcencio/gotreesitter/grammars/typescript"
	tsyaml "github.com/odvcencio/gotreesitter/grammars/yaml"
)

type langSpec struct {
	name     string
	load     func() *gotreesitter.Language
	querySrc string

	once  sync.Once
	lang  *gotreesitter.Language
	query *gotreesitter.Query
}

func (s *langSpec) compiled() (*gotreesitter.Language, *gotreesitter.Query) {
	s.once.Do(func() {
		s.lang = s.load()
		if s.lang == nil || s.querySrc == "" {
			return
		}
		if q, err := gotreesitter.NewQuery(s.querySrc, s.lang); err == nil {
			s.query = q
		}
	})
	return s.lang, s.query
}

var (
	goSpec     = &langSpec{name: "go", load: tsgo.Language, querySrc: highlightQueries["go"]}
	pythonSpec = &langSpec{name: "python", load: tspython.Language, querySrc: highlightQueries["python"]}
	jsSpec     = &langSpec{name: "javascript", load: tsjs.Language, querySrc: highlightQueries["javascript"]}
	tsSpec     = &langSpec{name: "typescript", load: tsts.Language, querySrc: highlightQueries["javascript"] + "\n" + highlightQueries["typescript"]}
	tsxSpec    = &langSpec{name: "tsx", load: tstsx.Language, querySrc: highlightQueries["javascript"] + "\n" + highlightQueries["tsx"]}
	jsonSpec   = &langSpec{name: "json", load: tsjson.Language, querySrc: highlightQueries["json"]}
	rustSpec   = &langSpec{name: "rust", load: tsrust.Language, querySrc: highlightQueries["rust"]}
	bashSpec   = &langSpec{name: "bash", load: tsbash.Language, querySrc: highlightQueries["bash"]}
	yamlSpec   = &langSpec{name: "yaml", load: tsyaml.Language, querySrc: highlightQueries["yaml"]}
	cSpec      = &langSpec{name: "c", load: tsc.Language, querySrc: highlightQueries["c"]}
	tomlSpec   = &langSpec{name: "toml", load: tstoml.Language, querySrc: highlightQueries["toml"]}
)

var allSpecs = []*langSpec{
	goSpec, pythonSpec, jsSpec, tsSpec, tsxSpec,
	jsonSpec, rustSpec, bashSpec, yamlSpec, cSpec, tomlSpec,
}

func lookupSpec(path string) *langSpec {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go":
		return goSpec
	case ".py", ".pyi":
		return pythonSpec
	case ".js", ".mjs", ".cjs", ".jsx":
		return jsSpec
	case ".ts", ".mts", ".cts":
		return tsSpec
	case ".tsx":
		return tsxSpec
	case ".json":
		return jsonSpec
	case ".rs":
		return rustSpec
	case ".sh", ".bash", ".zsh":
		return bashSpec
	case ".yaml", ".yml":
		return yamlSpec
	case ".c", ".h":
		return cSpec
	case ".toml":
		return tomlSpec
	}
	base := strings.ToLower(filepath.Base(path))
	switch base {
	case ".bashrc", ".zshrc", ".profile":
		return bashSpec
	}
	return nil
}

// Supported reports whether path is handled by the incremental pure-Go
// Tree-sitter syntax engine (unsupported extensions fall back to Chroma).
func Supported(path string) bool {
	return lookupSpec(path) != nil
}
