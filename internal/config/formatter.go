package config

import (
	"errors"
	"fmt"
	stdpath "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxFormatterArgs           = 64
	MaxFormatterCommandBytes   = 4096
	MaxFormatterEnvVars        = 64
	MinFormatterTimeoutSec     = 1
	MaxFormatterTimeoutSec     = 60
	DefaultFormatterTimeoutSec = 8
	MaxFormatterIOBytes        = 16 * 1024 * 1024
	MaxFormatterStderrBytes    = 16 * 1024
)

// FormatterConfig declares an external stdin->stdout formatter executed
// directly (without a shell) in trusted workspaces.
type FormatterConfig struct {
	Command        string            `json:"command"`
	Args           []string          `json:"args,omitempty"`
	Stdin          *bool             `json:"stdin,omitempty"`
	TimeoutSec     int               `json:"timeoutSec,omitempty"`
	ExitCodes      []int             `json:"exitCodes,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	ConditionFiles []string          `json:"conditionFiles,omitempty"`
}

func (f FormatterConfig) UsesStdin() bool {
	return f.Stdin == nil || *f.Stdin
}

func (f FormatterConfig) EffectiveTimeoutSec() int {
	return ClampFormatterTimeout(f.TimeoutSec)
}

func ClampFormatterTimeout(sec int) int {
	if sec <= 0 {
		return DefaultFormatterTimeoutSec
	}
	if sec < MinFormatterTimeoutSec {
		return MinFormatterTimeoutSec
	}
	if sec > MaxFormatterTimeoutSec {
		return MaxFormatterTimeoutSec
	}
	return sec
}

// FormatRule binds a language ID or file extension to an ordered list of
// external formatters and an LSP fallback policy (conform.nvim style).
type FormatRule struct {
	Formatters  []string `json:"formatters,omitempty"`
	Mode        string   `json:"mode,omitempty"`        // "first_available" (default) | "chain"
	LSPFallback string   `json:"lspFallback,omitempty"` // "fallback" (default) | "prefer" | "never"
}

func (r FormatRule) EffectiveMode() string {
	if r.Mode == "" {
		return "first_available"
	}
	return r.Mode
}

func (r FormatRule) EffectiveLSPFallback() string {
	if r.LSPFallback == "" {
		return "fallback"
	}
	return r.LSPFallback
}

// FormatterTemplateVars holds safe literal values substituted into formatter
// argument templates without shell parsing.
type FormatterTemplateVars struct {
	File          string
	FileDir       string
	FileBase      string
	WorkspaceRoot string
	TabSize       int
	IndentSize    int
	InsertSpaces  bool
}

func ExpandFormatterArgs(args []string, vars FormatterTemplateVars) []string {
	if len(args) == 0 {
		return nil
	}
	basename := vars.FileBase
	dirname := vars.FileDir
	if vars.File != "" && (basename == "" || dirname == "") {
		usePOSIX := strings.HasPrefix(vars.File, "/") || (strings.Contains(vars.File, "/") && !strings.Contains(vars.File, `\`))
		if basename == "" {
			if usePOSIX {
				basename = stdpath.Base(vars.File)
			} else {
				basename = filepath.Base(vars.File)
			}
		}
		if dirname == "" {
			if usePOSIX {
				dirname = stdpath.Dir(vars.File)
			} else {
				dirname = filepath.Dir(vars.File)
			}
		}
	}
	replacer := strings.NewReplacer(
		"${file}", vars.File,
		"${fileBasename}", basename,
		"${fileDirname}", dirname,
		"${workspaceRoot}", vars.WorkspaceRoot,
		"${tabSize}", strconv.Itoa(max(1, vars.TabSize)),
		"${indentSize}", strconv.Itoa(max(1, vars.IndentSize)),
		"${insertSpaces}", strconv.FormatBool(vars.InsertSpaces),
	)
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = replacer.Replace(arg)
	}
	return out
}

func DefaultFormatters() map[string]FormatterConfig {
	return map[string]FormatterConfig{
		"ruff": {
			Command:    "ruff",
			Args:       []string{"format", "--stdin-filename", "${file}", "-"},
			Stdin:      BoolPtr(true),
			TimeoutSec: DefaultFormatterTimeoutSec,
		},
	}
}

func DefaultFormatByLang() map[string]FormatRule {
	return map[string]FormatRule{
		"python": {
			Formatters:  []string{"ruff"},
			Mode:        "first_available",
			LSPFallback: "fallback",
		},
	}
}

// ResolveFormatRule resolves the effective FormatRule for a document by
// checking exact lower-cased extension (e.g. ".py") first, then language ID
// (e.g. "python").
func ResolveFormatRule(c Config, path, langID string) (FormatRule, bool) {
	if len(c.FormatByLang) == 0 {
		return FormatRule{}, false
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext != "" {
		if rule, ok := c.FormatByLang[ext]; ok {
			return rule, true
		}
	}
	if id := strings.ToLower(strings.TrimSpace(langID)); id != "" {
		if rule, ok := c.FormatByLang[id]; ok {
			return rule, true
		}
	}
	return FormatRule{}, false
}

// ValidateFormatterSpec validates a concrete formatter execution request and
// returns the clamped timeout in seconds.
func ValidateFormatterSpec(command string, args []string, env map[string]string, timeoutSec int) (int, error) {
	if err := validateFormatterString("formatter command", command, MaxFormatterCommandBytes, true); err != nil {
		return 0, err
	}
	if len(args) > MaxFormatterArgs {
		return 0, fmt.Errorf("formatter args exceed limit (%d > %d)", len(args), MaxFormatterArgs)
	}
	for i, arg := range args {
		if err := validateFormatterString(fmt.Sprintf("formatter arg[%d]", i), arg, MaxFormatterCommandBytes, false); err != nil {
			return 0, err
		}
	}
	if len(env) > MaxFormatterEnvVars {
		return 0, fmt.Errorf("formatter env exceeds limit (%d > %d)", len(env), MaxFormatterEnvVars)
	}
	for k, v := range env {
		if k == "" || strings.Contains(k, "=") {
			return 0, fmt.Errorf("invalid formatter env key %q", k)
		}
		if err := validateFormatterString("formatter env key", k, 256, true); err != nil {
			return 0, err
		}
		if err := validateFormatterString("formatter env value", v, MaxFormatterCommandBytes, false); err != nil {
			return 0, err
		}
	}
	return ClampFormatterTimeout(timeoutSec), nil
}

func validateFormatterString(label, s string, maxBytes int, requireNonEmpty bool) error {
	if requireNonEmpty && strings.TrimSpace(s) == "" {
		return fmt.Errorf("%s cannot be empty", label)
	}
	if len(s) > maxBytes {
		return fmt.Errorf("%s exceeds %d bytes", label, maxBytes)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("%s must be valid UTF-8", label)
	}
	for _, r := range s {
		if r == 0 || (unicode.IsControl(r) && r != '\t') {
			return fmt.Errorf("%s cannot contain control characters", label)
		}
	}
	return nil
}

func validateFormatterConfigs(formatters map[string]FormatterConfig, byLang map[string]FormatRule) error {
	for id, fc := range formatters {
		if strings.TrimSpace(id) == "" {
			return errors.New("formatter ID cannot be empty")
		}
		if !fc.UsesStdin() {
			return fmt.Errorf("formatter %q: only stdin formatters are currently supported", id)
		}
		if _, err := ValidateFormatterSpec(fc.Command, fc.Args, fc.Env, fc.TimeoutSec); err != nil {
			return fmt.Errorf("formatter %q: %w", id, err)
		}
		for _, cond := range fc.ConditionFiles {
			if err := validateFormatterString("conditionFile", cond, 256, true); err != nil {
				return fmt.Errorf("formatter %q: %w", id, err)
			}
		}
	}
	for key, rule := range byLang {
		if strings.TrimSpace(key) == "" {
			return errors.New("formatByLanguage key cannot be empty")
		}
		switch rule.Mode {
		case "", "first_available", "chain":
		default:
			return fmt.Errorf("formatByLanguage[%q]: mode must be first_available or chain", key)
		}
		switch rule.LSPFallback {
		case "", "fallback", "prefer", "never":
		default:
			return fmt.Errorf("formatByLanguage[%q]: lspFallback must be fallback, prefer, or never", key)
		}
	}
	return nil
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
